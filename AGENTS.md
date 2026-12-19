# framer

Use `code.hybscloud.com/framer` with Go 1.27 or later to preserve message boundaries over `io.Reader` and `io.Writer`.

- [Send or receive a message](agents/retry.md) with `NewWriter` or `NewReader`. The default `BinaryStream` uses a [length prefix](README.md#wire-format). Choose [`Datagram` or `SeqPacket`](README.md#packet-transports) only when the transport preserves one packet per operation.
- [Work with buffers you own](agents/codec.md) using `Decoder` for incoming slices and `EncodeHeader` for a separate output header.
- [Relay or copy messages](agents/transfer.md) with `ForwardOnce`, `WriteTo` or `ReadFrom`. Choose which side determines the message boundaries.

Agree on the stream byte order. Use [`WithReadLimit(n)`](README.md#limits-and-errors) to bound incoming messages. Serialize each instance. Use separate readers and writers for [independent directions](README.md#reading-and-writing-independently). With `NewReadWriter`, finish each operation before switching directions.

Account for `n` before handling `iox.ErrWouldBlock` or `iox.ErrMore`. Keep the same operation and endpoints across a pause. [`WithNonblock()`](README.md#options) leaves the underlying transport's blocking behavior unchanged.

Run `go test -timeout=120s -run '^Example' -v .` from the module root for [retries](example_test.go) and [codec examples](codec_example_test.go). See [contributor guidance](.github/instructions/copilot.instructions.md) for package checks.
