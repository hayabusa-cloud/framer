# Which operation preserves message boundaries?

Use `NewForwarder(dst, src, ...)` with the underlying endpoints to [relay one message](../README.md#forwarding) at a time. For a bulk transfer, decide who supplies the boundaries.

| Operation | Message boundaries | Count per call |
|---|---|---|
| `ForwardOnce` | Read one complete message and apply the destination's framing. | Payload bytes read if the call stops on input, or written if it reaches output |
| `Reader.WriteTo` | Pass a `*framer.Writer` or `*framer.ReadWriter` directly to preserve empty messages. Ordinary writers receive concatenated payloads. | Payload bytes written to the destination |
| `Writer.ReadFrom` | Each nonempty source read makes a message. A source result of `(0, nil)` yields `io.ErrNoProgress`. | Source bytes accepted once. Draining pending output alone counts zero. |

[`io.Copy`](../README.md#preserving-empty-messages-with-iocopy) prefers the source's `WriteTo`. Wrapping the destination can hide its concrete type and lose empty messages. To select `ReadFrom` explicitly on a writer from `NewWriter`, use `dst.(io.ReaderFrom).ReadFrom(src)`.

The [relay and `WriteTo`](../README.md#limits-and-errors) accept up to 64 KiB per message by default. Set `WithReadLimit` before reading to change that limit.

On either [control signal](retry.md), resume the same method with the same endpoints. The relay forwards an accepted packet before reporting any accompanying source error. A final packet with `io.EOF` completes with `nil`. The next `ForwardOnce` reports EOF.

In the [relay test](../resume_test.go), `ForwardOnce` returns `(3, ErrWouldBlock)` with no output, then `(3, nil)`. The destination receives a single three-byte message. Adding the two counts would double the total.
