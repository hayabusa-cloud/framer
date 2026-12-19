# When can I reuse the input buffer?

Reuse the buffer once all its bytes have been consumed and every reader of [`Chunk.Data`](../README.md#decoding-borrowed-input) has finished. The decoder retains no input. Each chunk borrows a read-only slice, so keep its bytes unchanged or copy them before handing them off.

Keep one decoder per stream. The zero value uses big endian and the wire maximum. Use `NewDecoder(order, limit)` for a different byte order or a smaller payload limit.

1. Make room for a chunk before calling `d.Decode(input)`. Bound work per turn by limiting the slice length and number of calls.
2. Keep `input[n:]` for the next call. The count includes header bytes. Handle `Begin` and `End` even with empty data. An empty frame sets both flags.
3. On `ErrMore`, supply more bytes. A [split header](../README.md#a-split-header) can consume input without emitting a chunk. A live decoder returns `ErrWouldBlock` on empty input.
4. At EOF, process remaining bytes before `Finish`. A partial frame yields `io.ErrUnexpectedEOF`. After `ErrTooLong`, the rejected payload still follows the header. Call `Reset` only at a known boundary or on a new stream.

For output, give `EncodeHeader` a `[framer.MaxHeaderSize]byte` array sliced as `header[:]`. On success, send `header[:n]` followed by the payload. Keep both valid until the transport releases them.

In the [decoder example](../codec_example_test.go), the second input completes `"abc"`. Check that decoding the remaining byte delivers an empty message.
