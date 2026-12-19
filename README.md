# framer

[![Go Reference](https://pkg.go.dev/badge/code.hybscloud.com/framer.svg)](https://pkg.go.dev/code.hybscloud.com/framer)
[![Benchmarks](https://github.com/hayabusa-cloud/framer/actions/workflows/benchmarks.yml/badge.svg)](https://github.com/hayabusa-cloud/framer/actions/workflows/benchmarks.yml)
[![Codecov](https://codecov.io/gh/hayabusa-cloud/framer/graph/badge.svg)](https://codecov.io/gh/hayabusa-cloud/framer)
[![License: MIT](https://img.shields.io/badge/License-MIT-blue.svg)](LICENSE)

Message framing for Go streams and packet transports.

**English** | [简体中文](README.zh-CN.md) | [Español](README.es.md) | [日本語](README.ja.md) | [Français](README.fr.md)

## Overview

`framer` is a Go package that preserves message boundaries over `io.Reader` and `io.Writer`.

If you send `"ping"` and then `"ok"` over TCP, the receiver might read `"pi"` first and `"ngok"` next. TCP preserves the order of the bytes. The application still needs a way to find the end of each message.

On a stream, `framer` puts the payload length before each message. This prefix and the payload form a *frame*. The reader can now stop after `"ping"` and leave `"ok"` for the next read. If I/O pauses halfway through a frame, the reader or writer remembers where to resume.

For transports that already deliver one packet at a time, `framer` preserves that boundary without adding a prefix.

Use [`NewReader` and `NewWriter`](#stream-messages) to receive and send whole messages. If your application already holds the incoming bytes, [`Decoder`](#decoding-borrowed-input) lets you process a message in pieces. A [`Forwarder`](#forwarding) can relay messages between transports with different framing rules.

## Installation

Use Go 1.27 or later.

```sh
go get code.hybscloud.com/framer
```

Run `go test -timeout=120s -run '^Example' -v .` from the module root to try the [retry](example_test.go) and [codec](codec_example_test.go) examples.

## Stream messages

The default `BinaryStream` mode works with TCP, TLS over TCP, Unix streams and pipes. A `bytes.Buffer` lets you inspect the same wire format in memory.

```go
var wire bytes.Buffer
w := framer.NewWriter(&wire)
for _, msg := range []string{"ping", "ok"} {
	if _, err := w.Write([]byte(msg)); err != nil {
		panic(err)
	}
}
fmt.Printf("%q\n", wire.Bytes())
```

The buffer now holds `"\x04ping\x02ok"`. Each length counts only the payload. Read both messages with a buffer large enough to hold either one.

```go
r := framer.NewReader(&wire)
buf := make([]byte, 64)
for range 2 {
	n, err := r.Read(buf)
	if err != nil {
		panic(err)
	}
	fmt.Printf("%d %q\n", n, buf[:n])
}
```

This prints `4 "ping"` and `2 "ok"`. Even with 64 bytes available, each successful read stops at a message boundary. An empty message has a single zero byte on the wire and reads as `(0, nil)`.

### Reading into a small buffer

A stream reader checks the message length against two bounds. The read limit determines which messages you accept. The length of the slice you pass to `Read` determines what fits on this call.

Here the buffer has room for eight bytes, but the first call exposes only two.

```go
src := strings.NewReader("\x04ping\x02ok")
buf := make([]byte, 2, 8)
r := framer.NewReader(src, framer.WithReadLimit(cap(buf)))

n, err := r.Read(buf)
if err == io.ErrShortBuffer {
	buf = buf[:cap(buf)]
	n, err = r.Read(buf)
}
if err != nil {
	panic(err)
}
fmt.Printf("%d %q\n", n, buf[:n])
```

The first call reads the header and returns `(0, io.ErrShortBuffer)`. The reader remembers the length and leaves the payload in `src`. After the slice expands, the second call reads the whole message and leaves the next frame intact. The program prints `4 "ping"`.

Setting `WithReadLimit(3)` would make the first call return `ErrTooLong`. A larger buffer cannot change that limit.

### Reading and writing independently

If a write needs to proceed while a read is paused, create `NewReader(conn)` and `NewWriter(conn)` separately. Each direction keeps its own position.

The [pipe example](examples/pipe_test.go) pairs a reader and a writer over `net.Pipe`. For alternating requests and replies, [the echo example](examples/tcp_test.go) uses `NewReadWriter`. It shares framing state across directions, so finish one operation before switching. `NewPipe` also shares state between its two synchronous endpoints. Serialize access to each instance.

## Resuming a stream

A non-blocking operation may take several calls. Count `n` first, then check `err`. `framer.ErrWouldBlock` and `framer.ErrMore` are the same signals as in [`iox`](https://pkg.go.dev/code.hybscloud.com/iox).

| Result | Next action |
|---|---|
| `nil` | Finish the current message, even if this call added zero bytes. |
| `ErrWouldBlock` | Keep the operation and resume when the transport is ready. |
| `ErrMore` | Continue the same operation as input and your work budget allow. More input may have to arrive first. |

### Completing a read

Keep `r`, the full `buf` and a running count `received` with the connection. Each turn of the event loop makes one attempt. The loop handles any signal returned by this code.

```go
n, err := r.Read(buf)
received += n
if err != nil {
	return err
}
process(buf[:received])
received = 0
return nil
```

In the [read example](example_test.go), two calls each copy two bytes and return `ErrWouldBlock`. The third returns `(0, nil)`. The message is `buf[:4]`, or `"ping"`. Finish using those bytes before reusing the buffer.

### A write across four calls

On a stream, pass the **complete message** to the same writer on every retry. Suppose `msg` contains `"ping"` and the transport returns `ErrWouldBlock` each time its output buffer fills. Here is what four calls to `w.Write(msg)` send.

| Call | New bytes on the wire | Result | Payload total |
|---|---|---|---|
| 1 | `\x04` | `(0, ErrWouldBlock)` | 0 |
| 2 | `"pi"` | `(2, ErrWouldBlock)` | 2 |
| 3 | `"ng"` | `(2, ErrWouldBlock)` | 4 |
| 4 | None | `(0, nil)` | 4 |

The first call sends only the header. The writer remembers that progress even for an empty frame. Here the fourth call completes the message without writing another byte.

Keep the message unchanged until `nil`. The writer tracks the length and offset, so it cannot detect a different message of the same length. [Compare stream and packet retries](agents/retry.md).

## Packet transports

Choose `Datagram` for UDP or Unix datagrams and `SeqPacket` for a message-oriented SCTP or WebSocket adapter. The underlying interface must preserve one packet per operation. Both modes pass the payload through unchanged.

- A packet read of `(0, nil)` delivers an empty packet. Zero bytes with an error deliver none. Provide enough space for a whole packet because the transport may discard any excess.
- On `ErrWouldBlock` or `ErrMore` with zero bytes written, retry the whole packet, including an empty one. Empty output succeeds only with `nil`.
- With either signal, `n == len(p) && n > 0` means the packet was accepted. Move on to the next packet when ready. A partial packet write returns `io.ErrShortWrite`. Sending the suffix would create a second packet.

For example, with `WithReadLimit(4)`, a four-byte receive buffer can hide a truncated fifth byte. If the transport reports the number of bytes copied, pass a five-byte buffer to `Read`. A result of `(5, ErrTooLong)` tells you to discard the packet. The next read starts a new packet.

## Decoding borrowed input

Use `Decoder` when you already have the stream bytes. Each call returns at most one `Chunk` and stops at the current message boundary. The count `n` includes both header and payload bytes. Advance the input by `n` even when the chunk contains less data. The following loop prints the count, payload, `Begin` and `End` for each call.

```go
var d framer.Decoder
for _, input := range [][]byte{{4, 'p', 'i'}, {'n', 'g', 2, 'o', 'k'}} {
	for len(input) > 0 {
		n, chunk, err := d.Decode(input)
		input = input[n:]
		fmt.Printf("%d %q %t %t\n", n, chunk.Data, chunk.Begin, chunk.End)
		if err != nil && err != framer.ErrMore {
			panic(err)
		}
	}
}
if err := d.Finish(); err != nil {
	panic(err)
}
```

```text
3 "pi" true false
2 "ng" false true
3 "ok" true true
```

The first call consumes the length and `"pi"`. The second consumes just `"ng"`, leaving the next frame in the same slice. `Chunk.Length` gives the full payload length. `Begin` marks a validated header and `End` completes the message with `nil`. An empty message sets both flags.

- `Chunk.Data` is a read-only view of the input with capacity equal to its length. Keep the backing bytes unchanged while using the view. The decoder retains no input. Copy data you need beyond the buffer's lifetime.
- `ErrMore` means the decoder consumed bytes in an incomplete frame. A partial header can produce no chunk. Empty input on a live decoder returns `ErrWouldBlock`. Supply new bytes when available.
- At the end of the stream, call `Finish` after consuming the last input bytes. It returns `io.ErrUnexpectedEOF` for a partial frame. After a clean finish, `Decode` returns `io.EOF`. Failures persist until `Reset`, which preserves configuration. Restart only on a new stream or at a known boundary.

In the example, if the stream ends after `"pi"`, the decoder has already returned those two bytes. `Finish` then reports `io.ErrUnexpectedEOF`. If a change requires a complete message, wait for `End` before applying it.

## Wire format

`BinaryStream` uses the shortest header for a payload of `L` bytes. Extended lengths use big endian by default. Both peers must agree on the byte order.

| Payload bytes | Header | Size |
|---|---|---|
| 0 ≤ L ≤ 253 | `L` | 1 byte |
| 254 ≤ L ≤ 65535 | `0xFE` followed by `L` as an unsigned 16-bit integer | 3 bytes |
| 65536 ≤ L < 2⁵⁶ | `0xFF` followed by `L` as an unsigned 56-bit integer | 8 bytes |

For output in separate buffers, `EncodeHeader` writes just the prefix. For a 300-byte payload this prints `fe012c`.

```go
payload := make([]byte, 300)
var header [framer.MaxHeaderSize]byte
n, err := framer.EncodeHeader(header[:], uint64(len(payload)), nil)
if err != nil {
	panic(err)
}
fmt.Printf("%x\n", header[:n])
```

Send `header[:n]` followed by `payload`. Keep both buffers valid until I/O releases them. On error the header storage stays unchanged. `Decode` and `EncodeHeader` perform no I/O, heap allocation or payload copies.

To check that both peers agree on byte order, send a 300-byte message. Its header is `fe 01 2c` in big endian and `fe 2c 01` in little endian. A short message like `"ping"` has a one-byte header, so it cannot reveal a mismatch.

The zero value of `Decoder` uses big endian and the wire maximum of 2⁵⁶−1 bytes. `NewDecoder(order, limit)` and `EncodeHeader` accept only `nil` (big endian), `binary.BigEndian`, `binary.LittleEndian` or `binary.NativeEndian`. A zero decoder limit selects the wire maximum.

### A split header

Feed the frame with 300 payload bytes to a zero-value `Decoder` in pieces, followed by an empty frame. The decoder can announce the message length before any payload arrives.

| Input to `Decode` | Bytes consumed | Event | Result |
|---|---|---|---|
| `fe 01` | 2 | None | `ErrMore` |
| `2c` | 1 | `Begin`, `Length = 300` | `ErrMore` |
| 300 payload bytes, then `00` | 300 | `End` | `nil` |
| Remaining `00` | 1 | `Begin`, `End`, `Length = 0` | `nil` |

With `NewDecoder(nil, 256)`, the second call consumes `2c` and returns `ErrTooLong` without emitting `Begin`. The rejected payload still follows the header. Resetting the decoder at that position would interpret the first payload byte as a new header.

## Forwarding

Use `NewForwarder(dst, src, ...)` to read a complete message and write it with the destination's framing. Construct the relay once.

```go
src := strings.NewReader("\x04ping\x02ok")
var dst bytes.Buffer
fwd := framer.NewForwarder(&dst, src, framer.WithReadTCP(), framer.WithWriteTCP())
```

Call `ForwardOnce` on the same relay for each attempt.

```go
n, err := fwd.ForwardOnce()
fmt.Printf("%d %q\n", n, dst.Bytes())
return err
```

The first call prints `4 "\x04ping"` and returns `nil`. The second appends the frame for `"ok"`. The next returns `io.EOF`. If a call pauses during input, `n` counts payload bytes read in that call. Once it reaches output, `n` counts bytes written instead. Adding the two phases would count some bytes twice.

The two ends can use different transports. To relay this stream to a connected UDP socket, pass the socket as `dst` and replace `WithWriteTCP()` with `WithWriteUDP()`. The two messages become separate datagrams containing `"ping"` and `"ok"`. Pass the underlying endpoints directly so the relay handles the framing exactly once.

## Transfers

`NewReader` and `NewWriter` return standard Go interfaces. Their concrete types implement [`io.WriterTo` and `io.ReaderFrom`](https://pkg.go.dev/code.hybscloud.com/framer) for bulk transfers. Both treat source EOF as success. After either control signal, resume the same method with the same source and destination.

| Method | What it transfers | Count per call |
|---|---|---|
| `Reader.WriteTo(dst)` | Concatenates payloads for an ordinary `io.Writer` and resumes at the unwritten suffix. A `*framer.Writer` or `*framer.ReadWriter` destination preserves messages, including empty ones, and uses its own retry rules. | Payload bytes written to `dst` |
| `Writer.ReadFrom(src)` | Turns each nonempty source read into one message. The read sizes determine the boundaries, even on packet output. | Source bytes accepted into the writer. Draining pending output alone counts zero. |

If the source supplies `"pi"` and `"ng"` in separate reads, `Writer.ReadFrom` produces two messages. If those bytes belong to one message, call `Write` once with `"ping"` or use `ForwardOnce` with an already framed source.

### Preserving empty messages with `io.Copy`

Copy the same three messages twice, first to an ordinary buffer and then to a framed writer. The middle message is empty.

```go
const input = "\x04ping\x00\x02ok"
var plain, framed bytes.Buffer

n, err := io.Copy(&plain, framer.NewReader(strings.NewReader(input)))
if err != nil {
	panic(err)
}
fmt.Printf("%d %q\n", n, plain.Bytes())

dst := framer.NewWriter(&framed)
n, err = io.Copy(dst, framer.NewReader(strings.NewReader(input)))
if err != nil {
	panic(err)
}
fmt.Printf("%d %q\n", n, framed.Bytes())
```

```text
6 "pingok"
6 "\x04ping\x00\x02ok"
```

Both calls count six payload bytes. The first output has no trace of the empty message. In the second, `\x00` marks its position between the two other frames. Pass `dst` directly. A wrapper that hides the concrete `*framer.Writer` makes `WriteTo` treat it as an ordinary byte destination.

### Resuming a transfer

If a packet arrives with data and an error, `WriteTo` and `ForwardOnce` forward the accepted packet before reporting the source error, even if output pauses first. `ReadFrom` does the same for accepted chunks. A final packet accompanied by `io.EOF` completes successfully in `ForwardOnce`, which reports EOF on the next call.

`io.Copy` and `iox.CopyPolicy` prefer a source's `WriteTo` over a destination's `ReadFrom`. That method is responsible for retaining any pending data. In the generic byte-copy loop, returning a control signal after a partial write can lead to `iox.ErrNoSeeker` on a non-seekable source. To keep the unwritten suffix, start with `iox.CopyPolicy` and have the policy return `iox.PolicyRetry` for write-side signals.

## Limits and errors

`WithReadLimit(n)` sets a payload limit in bytes for positive `n`. Stream readers check the declared length before reading the payload. Packet readers check after receipt, so `Read` can return `n` above the limit with `ErrTooLong`.

`WriteTo` and `ForwardOnce` use a 64 KiB payload buffer by default or the configured limit. For packet input, one extra byte detects an oversized packet before output. `WriteTo` excludes rejected bytes from its count. `ForwardOnce` can report them as bytes read.

| Result | Meaning and recovery |
|---|---|
| `io.EOF` / `io.ErrUnexpectedEOF` | EOF between frames ends the stream cleanly. EOF inside a header or payload means the frame is truncated. |
| `io.ErrShortBuffer` | Retry a stream `Read` with a larger buffer on the same reader. For `ForwardOnce` this means the relay buffer is too small. Set the size before the relay reads a header. |
| `io.ErrShortWrite` | Check for a partial packet, a changed stream message length on retry or an invalid write count. |
| `io.ErrNoProgress` | A stream read into a nonempty slice or a generic `ReadFrom` source returned `(0, nil)`. Check the source before retrying. |
| `ErrTooLong` | Reject the message. It exceeds a configured limit, the wire maximum, or the default cap for `WriteTo` or packet forwarding. |
| `ErrInvalidArgument` | Check the endpoint, codec byte order and decoder limit. |

## Options

`WithProtocol` and `WithByteOrder` set both directions. Use `WithReadProtocol`, `WithWriteProtocol`, `WithReadByteOrder` or `WithWriteByteOrder` to set one direction. Later options override earlier settings for the same field.

| Transport | Read and write presets | Mode |
|---|---|---|
| TCP or Unix stream | `WithReadTCP` / `WithWriteTCP`, `WithReadUnix` / `WithWriteUnix` | `BinaryStream`, big endian |
| Local stream | `WithReadLocal` / `WithWriteLocal` | `BinaryStream`, native byte order |
| UDP or Unix packet socket | `WithReadUDP` / `WithWriteUDP`, `WithReadUnixPacket` / `WithWriteUnixPacket` | `Datagram` |
| WebSocket or SCTP | `WithReadWebSocket` / `WithWriteWebSocket`, `WithReadSCTP` / `WithWriteSCTP` | `SeqPacket` |

With the default policy, `WithNonblock()`, the framer returns `ErrWouldBlock` immediately. The underlying transport may still block. On `ErrWouldBlock` with zero progress, `WithBlock()` or `WithRetryDelay(0)` yields and retries. A positive delay sleeps before retrying and a negative delay returns immediately. Any underlying byte progress bypasses this wait, even if only header bytes moved and the payload count is zero.

`WriteTo`, `ReadFrom` and `ForwardOnce` reuse their buffers and allocate no heap storage per message in steady state. See the [benchmark guide](BENCHMARKS.md) to measure completed messages, payload throughput and allocations.

## Portability

For messages that cross machines or go into files, agree on a fixed byte order. The default big-endian format works across architectures. Use `WithReadLocal()` and `WithWriteLocal()` only when both endpoints share the same native byte order.

The [CI workflow](.github/workflows/ci.yml) runs tests on Linux, macOS and Windows and cross-compiles the tests for additional Linux architectures.

## License

MIT · [LICENSE](LICENSE)

©2025 [Hayabusa Cloud Co., Ltd.](https://code.hybscloud.com)
