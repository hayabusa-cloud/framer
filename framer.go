// ©Hayabusa Cloud Co., Ltd. 2025. All rights reserved.
// Use of this source code is governed by a MIT-style
// license that can be found in the LICENSE file.

// Package framer preserves message boundaries over [io.Reader] and [io.Writer].
//
// On a byte stream such as TCP, [Writer.Write] prefixes each message with
// its payload length. [Reader.Read] uses that length to deliver one message
// at a time, including empty messages. On transports that already deliver
// one packet per operation, [SeqPacket] and [Datagram] pass packets through.
//
// # Resuming a message
//
// Count the payload bytes returned by each call before handling [ErrWouldBlock]
// or [ErrMore]. A stream operation can span several calls. Retry with the same
// reader and full buffer or the same writer and complete message. The stream
// operation finishes on nil, even if the last call transferred zero bytes.
// A packet writer that accepted a nonempty packet in full has finished with it,
// even if it returned a control signal.
//
// Serialize access to each instance. The default [WithNonblock] policy
// leaves the underlying transport's blocking behavior unchanged.
//
// # Choosing an interface
//
// Use [NewReader] and [NewWriter] for whole messages. [WithReadLimit] bounds
// the payload size. For packets, [Reader.Read] checks the count after receipt,
// while [Reader.WriteTo] and [Forwarder] reject oversized packets before output.
//
// Use [Decoder] when the caller already has the wire bytes. It returns
// [Chunk] views into the input. [EncodeHeader] prepares a length prefix
// in caller-owned storage. Neither operation copies the payload or waits.
//
// # Stream format
//
// The header precedes the payload. Extended lengths use big endian by
// default. Both endpoints must agree on the byte order.
//
//	0 to 253          one byte holding the length
//	254 to 65535      0xFE followed by a 16-bit length
//	65536 to 2^56-1   0xFF followed by a 56-bit length
//
// Larger payloads produce [ErrTooLong].
package framer

import (
	"io"

	"code.hybscloud.com/iox"
)

// NewReader returns an io.Reader that reads framed messages from r.
//
// The returned dynamic type is *Reader. Callers that need [Reader.WriteTo] can
// type assert the result to *Reader.
func NewReader(r io.Reader, opts ...Option) io.Reader {
	return &Reader{fr: newFramer(r, nil, opts...)}
}

// NewWriter returns an io.Writer that writes framed messages to w.
//
// The returned dynamic type is *Writer. Callers that need [Writer.ReadFrom] can
// type assert the result to *Writer.
func NewWriter(w io.Writer, opts ...Option) io.Writer {
	return &Writer{fr: newFramer(nil, w, opts...)}
}

// NewReadWriter returns an io.ReadWriter that reads and writes framed messages.
//
// Finish an operation, including any retries, before switching directions.
// Use separate [NewReader] and [NewWriter] instances for independent directions.
func NewReadWriter(r io.Reader, w io.Writer, opts ...Option) io.ReadWriter {
	fr := newFramer(r, w, opts...)
	return &ReadWriter{Reader: &Reader{fr: fr}, Writer: &Writer{fr: fr}}
}

// NewPipe returns a synchronous in-memory framing pipe.
//
// The pipe is backed by [io.Pipe]. Both returned interfaces refer to the same
// state-bearing [ReadWriter], so callers coordinate reads and writes as one
// synchronous pipe rather than treating them as independent endpoints.
func NewPipe(opts ...Option) (reader io.Reader, writer io.Writer) {
	r, w := io.Pipe()
	pipe := NewReadWriter(r, w, opts...)
	return pipe, pipe
}

// Reader reads framed messages from a stream or packet-preserving transport.
//
// A Reader carries in-flight state after ErrWouldBlock or ErrMore. Retry the
// interrupted operation on the same Reader instance before switching between Read
// and WriteTo.
type Reader struct{ fr *framer }

// Read reads one message payload into p.
//
// In SeqPacket and Datagram modes, Read passes through one transport read. In
// BinaryStream mode, p must fit the whole message payload or Read returns
// io.ErrShortBuffer without consuming the payload.
//
// In SeqPacket/Datagram mode, WithReadLimit is enforced after one transport
// read, so an oversized packet may return (n > limit, ErrTooLong); n reports
// bytes copied from that packet. A packet read returning (0, nil) completes
// an empty message.
//
// If Read returns ErrWouldBlock or ErrMore after partial stream progress, retry
// Read on the same Reader instance with the same buffer until the message
// completes or a terminal error is returned.
//
// The count is payload bytes copied during this call. On a stream retry, new
// bytes are placed after the previously copied prefix in p. Accumulate counts
// across retries to find the complete message length; a successful finishing
// call can return zero when an earlier call copied the final bytes with a
// control signal. A nil error completes one message, including an empty one.
func (r *Reader) Read(p []byte) (int, error) { return r.fr.read(p) }

// WriteTo writes message payloads to dst until EOF or another error.
// It returns the number of payload bytes written to dst in this call
// and treats source EOF as success.
//
// For an ordinary [io.Writer], WriteTo concatenates payloads and resumes
// at the unwritten suffix. A *[Writer] or *[ReadWriter] destination keeps
// message boundaries, including empty messages. A stream destination
// resumes the same frame. A packet destination retries a whole packet
// only after zero progress with [ErrWouldBlock] or [ErrMore].
//
// On either signal, retry WriteTo with the same Reader and destination.
// If a packet arrives with data and an error, WriteTo forwards the admitted
// packet before reporting the source error, even across a suspended write.
// A packet read of (0, nil) supplies an empty message. A zero count with
// an error supplies none.
//
// WriteTo reuses a buffer sized by [WithReadLimit], defaulting to 64 KiB.
// For packet input it reserves one extra byte to detect oversize packets.
// Oversized messages return [ErrTooLong] without adding to the count.
func (r *Reader) WriteTo(dst io.Writer) (int64, error) {
	fr := r.fr
	sink := classifyWriteToSink(dst)

	if fr.rpr.preserveBoundary() {
		return r.writeToPacketSource(sink)
	}

	return r.writeToStreamSource(sink)
}

func (r *Reader) writeToStreamSource(sink writeToSink) (int64, error) {
	fr := r.fr
	var total int64

	for {
		if fr.wtMode != writeToNone {
			wn, we, done := resumeWriteToPending(fr, sink)
			total += int64(wn)
			if done || we != nil {
				return total, we
			}
		}

		// Drive header parse with a zero-length read to establish fr.length.
		// This may return io.ErrShortBuffer once the header is fully parsed and
		// a non-zero payload length is known.
		_, err := fr.read(nil)
		if err != nil {
			if err == io.ErrShortBuffer {
				// Header parsed; payload length available in fr.length.
			} else {
				if err == io.EOF {
					return total, nil
				}
				// Propagate io.ErrUnexpectedEOF - stream ended mid-header.
				if err == ErrWouldBlock || err == ErrMore {
					return total, err
				}
				return total, err
			}
		} else {
			// Zero-length message completed.
			// (If no data was available, fr.read would have returned ErrWouldBlock.)
			// Fall through to next iteration.
		}

		// If length is zero, arbitrary byte destinations have nothing to receive.
		// Known framer destinations still receive an empty message.
		if fr.length == 0 {
			if sink.mode != writeToByte {
				wn, we, done := emitWriteToMessage(fr, sink, nil, nil)
				total += int64(wn)
				if done || we != nil {
					return total, we
				}
			}
			continue
		}

		// State-driven payload read loop. Pass the full buffer to readStream;
		// readStream uses fr.offset internally to write to p[payloadOff:] where
		// payloadOff = fr.offset - hdrSize. This ensures correct accumulation
		// across ErrWouldBlock boundaries without losing progress.
		buf := fr.ensureStreamReadBuffer()
		if fr.length > int64(cap(buf)) {
			// When ReadLimit==0, enforce a conservative cap for WriteTo.
			return total, ErrTooLong
		}
		need := int(fr.length)
		for {
			_, e := fr.read(buf[:need])
			if e != nil {
				if e == ErrWouldBlock || e == ErrMore {
					return total, e
				}
				if e == io.EOF {
					return total, io.ErrUnexpectedEOF
				}
				return total, e
			}
			// readStream calls fr.reset() on completion, so fr.offset becomes 0.
			// Check if message is complete.
			if fr.offset == 0 {
				// Message complete, fr.reset() was called
				break
			}
		}

		wn, we, done := emitWriteToMessage(fr, sink, buf[:need], nil)
		total += int64(wn)
		if done || we != nil {
			return total, we
		}
		// loop for next message
	}
}

func (r *Reader) writeToPacketSource(sink writeToSink) (int64, error) {
	fr := r.fr
	var total int64

	if fr.wtMode != writeToNone {
		wn, we, done := resumeWriteToPending(fr, sink)
		total += int64(wn)
		if done || we != nil {
			return total, we
		}
	}

	buf, acceptedMax, err := fr.ensurePacketReadBuffer()
	if err != nil {
		return 0, err
	}

	for {
		n, err := fr.read(buf)
		if n > acceptedMax {
			clearWriteToPending(fr)
			return total, ErrTooLong
		}
		if n > 0 || err == nil {
			wn, we, done := emitWriteToMessage(fr, sink, buf[:n], err)
			total += int64(wn)
			if done || we != nil {
				return total, we
			}
		}
		if err != nil {
			if err == io.EOF {
				return total, nil
			}
			return total, err
		}
	}
}

// Writer writes framed messages to a stream or packet-preserving transport.
//
// A Writer can carry in-flight state after ErrWouldBlock or ErrMore. Retry an
// interrupted BinaryStream Write or ReadFrom operation on the same Writer before
// switching operations. Direct packet-mode Write carries no hidden replay state
// after the whole packet has been accepted.
type Writer struct{ fr *framer }

// Write writes p as one message.
//
// In BinaryStream mode, Write emits a length prefix before p. In SeqPacket and
// Datagram modes, Write passes p through as one transport packet and reports
// io.ErrShortWrite if the destination accepts only a prefix.
//
// The count includes only bytes accepted from p during this call.
// It excludes any BinaryStream header bytes. A successful finishing call can return zero
// when an earlier call accepted the final payload bytes with a control signal.
// In BinaryStream mode, if Write returns ErrWouldBlock or ErrMore,
// pass the complete message to the same Writer again. It uses the original
// length and skips the bytes already accepted. Retrying an empty frame
// after its header was accepted finishes it without another header.
// In packet modes, n == len(p) && n > 0 with ErrWouldBlock or ErrMore means the
// packet was accepted; do not replay p. Empty packet output is accepted only
// with nil error. If packet-mode Write returns ErrWouldBlock or ErrMore with
// n == 0, retry with the same packet, including an empty one.
func (w *Writer) Write(p []byte) (int, error) { return w.fr.write(p) }

type writeToSink struct {
	mode writeToMode
	dst  io.Writer
	fr   *framer
}

func classifyWriteToSink(dst io.Writer) writeToSink {
	var dstFr *framer
	switch w := dst.(type) {
	case *Writer:
		if w != nil {
			dstFr = w.fr
		}
	case *ReadWriter:
		if w != nil && w.Writer != nil {
			dstFr = w.Writer.fr
		}
	}
	if dstFr != nil {
		if dstFr.wpr.preserveBoundary() {
			return writeToSink{mode: writeToPacket, fr: dstFr}
		}
		return writeToSink{mode: writeToFrame, fr: dstFr}
	}
	return writeToSink{mode: writeToByte, dst: dst}
}

func resumeWriteToPending(fr *framer, sink writeToSink) (int, error, bool) {
	if fr.wtMode == writeToNone {
		return 0, nil, false
	}
	if fr.wtMode == writeToControl {
		err, done := finishWriteToAfter(fr)
		return 0, err, done
	}
	if fr.wtMode != sink.mode {
		clearWriteToPending(fr)
		return 0, io.ErrShortWrite, true
	}

	switch sink.mode {
	case writeToByte:
		after := fr.wtAfter
		cur := byteCursor{off: fr.wtOff, end: fr.wtLen}
		n, err := drainByteCursor(&cur, fr.rbuf, sink.dst)
		if err != nil {
			if isSemanticControl(err) && cur.off < cur.end {
				saveWriteToByteCursor(fr, cur.off, cur.end, after)
				return n, err, true
			}
			if isSemanticControl(err) && after != nil {
				saveWriteToControl(fr, after)
				return n, err, true
			}
			clearWriteToPending(fr)
			return n, err, true
		}
		clearWriteToPending(fr)
		afterErr, done := reportWriteToAfter(after)
		return n, afterErr, done
	case writeToPacket:
		after := fr.wtAfter
		n, err := sink.fr.writePacket(fr.rbuf[:fr.wtLen])
		if err != nil {
			if isSemanticControl(err) && n == 0 {
				saveWriteToPacket(fr, fr.wtLen, after)
				return n, err, true
			}
			if isSemanticControl(err) && n == fr.wtLen && after != nil {
				saveWriteToControl(fr, after)
				return n, err, true
			}
			clearWriteToPending(fr)
			return n, err, true
		}
		clearWriteToPending(fr)
		afterErr, done := reportWriteToAfter(after)
		return n, afterErr, done
	case writeToFrame:
		after := fr.wtAfter
		n, err := sink.fr.write(fr.rbuf[:fr.wtLen])
		if err != nil {
			if isSemanticControl(err) {
				saveWriteToFrame(fr, fr.wtLen, after)
				return n, err, true
			}
			clearWriteToPending(fr)
			return n, err, true
		}
		clearWriteToPending(fr)
		afterErr, done := reportWriteToAfter(after)
		return n, afterErr, done
	default:
		clearWriteToPending(fr)
		return 0, ErrInvalidArgument, true
	}
}

func emitWriteToMessage(fr *framer, sink writeToSink, msg []byte, sourceAfter error) (int, error, bool) {
	switch sink.mode {
	case writeToByte:
		cur := byteCursor{end: len(msg)}
		n, err := drainByteCursor(&cur, msg, sink.dst)
		if err != nil {
			if isSemanticControl(err) && cur.off < cur.end {
				saveWriteToByteCursor(fr, cur.off, cur.end, sourceAfter)
				return n, err, true
			}
			if isSemanticControl(err) && sourceAfter != nil {
				saveWriteToControl(fr, sourceAfter)
				return n, err, true
			}
			clearWriteToPending(fr)
			return n, err, true
		}
		clearWriteToPending(fr)
		afterErr, done := reportWriteToAfter(sourceAfter)
		return n, afterErr, done
	case writeToPacket:
		saveWriteToPacket(fr, len(msg), sourceAfter)
		n, err := sink.fr.writePacket(msg)
		if err != nil {
			if isSemanticControl(err) && n == 0 {
				return n, err, true
			}
			if isSemanticControl(err) && n == len(msg) && sourceAfter != nil {
				saveWriteToControl(fr, sourceAfter)
				return n, err, true
			}
			clearWriteToPending(fr)
			return n, err, true
		}
		clearWriteToPending(fr)
		afterErr, done := reportWriteToAfter(sourceAfter)
		return n, afterErr, done
	case writeToFrame:
		saveWriteToFrame(fr, len(msg), sourceAfter)
		n, err := sink.fr.write(msg)
		if err != nil {
			if isSemanticControl(err) {
				return n, err, true
			}
			clearWriteToPending(fr)
			return n, err, true
		}
		clearWriteToPending(fr)
		afterErr, done := reportWriteToAfter(sourceAfter)
		return n, afterErr, done
	default:
		clearWriteToPending(fr)
		return 0, ErrInvalidArgument, true
	}
}

// ReadFrom writes each nonempty read from src as one message until EOF
// or another error. It returns the number of source bytes admitted in this
// call and treats source EOF as success. A read of (0, nil) returns
// [io.ErrNoProgress] without emitting a message.
//
// Read sizes determine the boundaries even for packet output. Use a packet
// [Reader] or [Forwarder] to preserve input packets, including empty ones.
//
// On [ErrWouldBlock] or [ErrMore], resume ReadFrom with the same Writer
// and source. The writer retains pending bytes in a reusable buffer and
// counts them only once. A call that only drains output returns a zero count.
// If src returns data and an error together, ReadFrom reports the source
// error after writing that data, even if output suspends first.
// The steady-state path allocates no heap storage.
func (w *Writer) ReadFrom(src io.Reader) (int64, error) {
	fr := w.fr
	if hasReadFromControl(fr) {
		if after, done := finishReadFromPending(fr); done || after != nil {
			return 0, after
		}
	}
	if fr.wpr.preserveBoundary() {
		return w.readFromPacket(src)
	}
	// Reuse a per-framer buffer to guarantee zero allocs/op.
	buf := fr.ensureReadFromBuffer()

	var total int64
	for {
		if fr.rfLen > 0 {
			if fr.rfLen > len(buf) {
				return total, io.ErrShortBuffer
			}
			_, we := fr.write(buf[:fr.rfLen])
			if we != nil {
				if isSemanticControl(we) {
					return total, we
				}
				clearReadFromPending(fr)
				return total, we
			}
			if after, done := finishReadFromPending(fr); done || after != nil {
				return total, after
			}
			continue
		}

		if fr.length > 0 {
			if int(fr.length) > len(buf) {
				return total, io.ErrShortBuffer
			}
			return total, io.ErrShortWrite
		}

		n, er := src.Read(buf)
		if n > 0 {
			saveReadFromPending(fr, n, er)
			total += int64(n)
			_, we := fr.write(buf[:n])
			if we != nil {
				if isSemanticControl(we) {
					return total, we
				}
				clearReadFromPending(fr)
				return total, we
			}
			if after, done := finishReadFromPending(fr); done || after != nil {
				return total, after
			}
		} else if er == nil {
			return total, io.ErrNoProgress
		}
		if er != nil {
			if er == io.EOF {
				return total, nil
			}
			if er == ErrWouldBlock || er == ErrMore {
				return total, er
			}
			return total, er
		}
	}
}

func (w *Writer) readFromPacket(src io.Reader) (int64, error) {
	fr := w.fr
	buf := fr.ensureReadFromBuffer()

	var total int64
	for {
		if fr.rfLen > 0 {
			n, err := fr.writePacket(buf[:fr.rfLen])
			if err != nil {
				if isSemanticControl(err) {
					if n == 0 {
						return total, err
					}
					if n == fr.rfLen && fr.rfAfter != nil {
						saveReadFromControl(fr, fr.rfAfter)
						return total, err
					}
				}
				clearReadFromPending(fr)
				return total, err
			}
			if after, done := finishReadFromPending(fr); done || after != nil {
				return total, after
			}
			continue
		}

		n, er := src.Read(buf)
		if n > 0 {
			saveReadFromPending(fr, n, er)
			total += int64(n)
			wn, we := fr.writePacket(buf[:n])
			if we != nil {
				if isSemanticControl(we) {
					if wn == 0 {
						return total, we
					}
					if wn == n && fr.rfAfter != nil {
						saveReadFromControl(fr, fr.rfAfter)
						return total, we
					}
				}
				clearReadFromPending(fr)
				return total, we
			}
			if after, done := finishReadFromPending(fr); done || after != nil {
				return total, after
			}
		} else if er == nil {
			return total, io.ErrNoProgress
		}
		if er != nil {
			if er == io.EOF {
				return total, nil
			}
			return total, er
		}
	}
}

// ReadWriter groups a Reader and Writer that share one framer state.
//
// ReadWriter is a convenience wrapper for coordinated use. Concurrent access
// requires caller synchronization.
type ReadWriter struct {
	*Reader
	*Writer
}

var (
	// ErrWouldBlock reports that the current non-blocking transport attempt cannot
	// progress without waiting.
	//
	// It is a control-flow signal, not a failure. Aggregate helpers may return a
	// positive count with ErrWouldBlock when earlier steps in the same call made
	// progress before the current attempt suspended.
	//
	// ErrWouldBlock is an alias for iox.ErrWouldBlock.
	ErrWouldBlock = iox.ErrWouldBlock

	// ErrMore reports that the same operation has additional progress to deliver.
	//
	// It is not io.EOF and does not establish input availability. Process any
	// returned progress, then resume under the operation's retry contract.
	// Decoder callers supply unconsumed or later input; they never replay bytes.
	//
	// ErrMore is an alias for iox.ErrMore.
	ErrMore = iox.ErrMore
)
