// ©Hayabusa Cloud Co., Ltd. 2025. All rights reserved.
// Use of this source code is governed by a MIT-style
// license that can be found in the LICENSE file.

package framer

import (
	"io"
)

// Forwarder relays one message at a time from src to dst. It reads a
// complete payload before writing it with the destination's framing.
// An empty frame or a packet read of (0, nil) forwards an empty message.
// A packet read of zero bytes with an error supplies no message.
//
// On [ErrWouldBlock] or [ErrMore], resume [Forwarder.ForwardOnce] on the
// same instance. It keeps the current read, write or pending source error.
// A stream write resumes the same frame, even after an empty frame's header
// has been written. A packet write retries a whole packet only after zero
// progress. Partial packet writes return [io.ErrShortWrite].
//
// [NewForwarder] allocates a reusable payload buffer sized by [WithReadLimit]
// or 64 KiB by default. Packet input reserves one extra byte. Forwarding
// allocates no heap storage in steady state. Set the limit before reading
// the stream. A new Forwarder cannot recover a header already consumed.
type Forwarder struct {
	// Read and write framers (directional state).
	rr *framer // read-side state machine (uses rr.rd, rr.rpr)
	ww *framer // write-side state machine (uses ww.wr, ww.wpr)

	// Internal payload buffer reused across messages to ensure zero-alloc steady state.
	buf []byte

	// Per-message state.
	need  int   // payload length for current message
	got   int   // bytes read into buf so far
	state uint8 // 0: parse header, 1: read payload, 2: write frame

	// Packet-source signal returned with n > 0. The packet is forwarded before
	// this signal is reported. io.EOF is normalized to nil for the forwarded packet
	// and reported on the next idle call.
	sourceAfter error
	eofPending  bool
}

// NewForwarder returns a Forwarder that relays messages from src to dst.
//
// Options apply to both directions unless a read-side or write-side option is
// used.
func NewForwarder(dst io.Writer, src io.Reader, opts ...Option) *Forwarder {
	rr := newFramer(src, nil, opts...)
	ww := newFramer(nil, dst, opts...)
	// Allocate internal buffer once to avoid allocations in steady state.
	capHint, _, err := rr.ensureForwardBufferCap()
	if err != nil {
		capHint = defaultPacketTransferMax
	}
	return &Forwarder{rr: rr, ww: ww, buf: make([]byte, capHint)}
}

// ForwardOnce forwards at most one message. A nil error completes a
// message. At the end of the input it returns [io.EOF].
//
// The count measures payload bytes read during this call if it stops in
// the read phase, or payload bytes written if it reaches the write phase.
// A retry can finish with (0, nil). On [ErrWouldBlock] or [ErrMore],
// call ForwardOnce again on the same Forwarder when ready.
//
// If a packet arrives with data and an error, ForwardOnce reports the
// source error after forwarding the admitted packet, even across a
// suspended write. A final packet with [io.EOF] completes with nil and
// the next call reports [io.EOF].
//
// Exceeding [WithReadLimit] returns [ErrTooLong] before output. With no
// configured limit, the same applies to packets over 64 KiB. The count
// can include bytes read from a rejected packet. A stream payload or
// required packet read size beyond the buffer returns [io.ErrShortBuffer].
func (f *Forwarder) ForwardOnce() (n int, err error) {
	if f.state == 0 && f.sourceAfter != nil {
		after := f.sourceAfter
		f.sourceAfter = nil
		if after == io.EOF {
			f.eofPending = true
			return 0, nil
		}
		return 0, after
	}

	// If the source signaled EOF together with the previous (final) message,
	// report EOF on the first idle call after that message was forwarded.
	if f.state == 0 && f.eofPending {
		return 0, io.EOF
	}

	// Phase 0: drive header parse to learn payload length.
	if f.state == 0 {
		// For packet-preserving protocols, there is no header parsing; we will
		// read directly into the payload buffer sized by need once we know it.
		// For streams, read(nil) drives header parsing and sets rr.length.
		if !f.rr.rpr.preserveBoundary() {
			_, e := f.rr.read(nil)
			if e != nil {
				if e == io.ErrShortBuffer {
					// Header parsed; rr.length holds the payload length.
					if f.rr.length > int64(cap(f.buf)) {
						return 0, io.ErrShortBuffer
					}
					f.need = int(f.rr.length)
					f.got = 0
					f.state = 1
				} else {
					// EOF => no next message.
					if e == io.EOF {
						return 0, io.EOF
					}
					// Propagate io.ErrUnexpectedEOF - stream ended mid-header.
					// Propagate non-blocking and other errors as-is.
					return 0, e
				}
			} else {
				// Zero-length message: proceed to write phase.
				f.need = 0
				f.got = 0
				f.state = 2
			}
		} else {
			// Packet-preserving: we don't know the size upfront; we will read a
			// whole packet into the buffer up to capacity. Enforce read limit.
			f.got = 0
			f.need = 0 // unknown; treat as up to cap(buf)
			f.state = 1
		}
	}

	// Phase 1: read payload into the internal buffer.
	if f.state == 1 {
		if f.rr.rpr.preserveBoundary() {
			// Read one packet into the buffer (bounded by capacity / ReadLimit).
			acceptedMax := packetTransferAcceptedMax(f.rr)
			readCap, capErr := packetTransferCap(f.rr)
			if capErr != nil {
				f.state = 0
				f.got = 0
				f.need = 0
				f.sourceAfter = nil
				return 0, capErr
			}
			if cap(f.buf) < readCap {
				return 0, io.ErrShortBuffer
			}
			// A positive count or zero/nil completes a packet read. Any source
			// signal accompanying bytes is deferred until the packet is emitted.
			rn, re := f.rr.read(f.buf[:readCap])
			f.got = rn
			if f.got > acceptedMax {
				f.state = 0
				f.need = 0
				f.got = 0
				f.sourceAfter = nil
				return rn, ErrTooLong
			}
			if re != nil {
				switch re {
				case ErrWouldBlock, ErrMore:
					if rn == 0 {
						return 0, re
					}
					f.sourceAfter = re
				case ErrTooLong:
					f.state = 0
					f.need = 0
					f.got = 0
					f.sourceAfter = nil
					return rn, re
				case io.EOF:
					if f.got == 0 {
						return 0, io.EOF
					}
					f.sourceAfter = io.EOF
				default:
					if rn == 0 {
						return 0, re
					}
					f.sourceAfter = re
				}
			}
			// Packet read complete in one call (best effort). Proceed to write.
			f.need = f.got
			f.state = 2
		} else {
			// Finish the same read even when got == need: the last payload byte
			// may have arrived with a control signal before the reader reset.
			rn, re := f.rr.read(f.buf[:f.need])
			f.got += rn
			if re != nil {
				if re == io.EOF {
					return f.got, io.ErrUnexpectedEOF
				}
				return rn, re
			}
			f.state = 2
		}
	}

	// Phase 2: write the payload as one framed message to destination.
	if f.state == 2 {
		wn, we := f.ww.write(f.buf[:f.need])
		if we != nil {
			if isSemanticControl(we) {
				if !f.ww.wpr.preserveBoundary() {
					return wn, we
				}
				if wn == 0 {
					return wn, we
				}
				if wn == f.need && f.sourceAfter != nil {
					f.state = 0
					f.need = 0
					f.got = 0
					return wn, we
				}
			}
			f.state = 0
			f.need = 0
			f.got = 0
			f.sourceAfter = nil
			return wn, we
		}
		after := f.sourceAfter
		// Message fully forwarded; reset for next call.
		f.sourceAfter = nil
		if after == io.EOF {
			f.eofPending = true
		}
		f.state = 0
		f.need = 0
		f.got = 0
		if after != nil && after != io.EOF {
			return wn, after
		}
		return wn, nil
	}

	// If we reached here, the call advanced state but produced no I/O.
	return 0, nil
}
