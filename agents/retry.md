# What should I pass on retry?

Suppose `w.Write(msg)` returns `(2, iox.ErrWouldBlock)` after sending the length byte and `"pi"`. When the stream is writable, pass the original `"ping"` again. The writer sends only `"ng"`.

Count the new payload bytes first. Resume on readiness for `ErrWouldBlock`. With `ErrMore`, continue as input and your work budget allow.

| Operation | What to do after either signal |
|---|---|
| Stream `Read` | Add `n` to the running total. Pass the same full buffer again. On `nil`, deliver `buf[:total]` once, even if the last call added zero. |
| Stream `Write` | Pass the complete, unchanged message again, even if the transport accepted its last byte. |
| Packet `Read` | Handle a positive count as one packet. A zero count with a signal delivers none. |
| Packet `Write` | Retry the whole packet only on zero progress. A full positive count accepts it. A partial write fails with `io.ErrShortWrite`. Never send the suffix. |

On [stream input](../README.md#reading-into-a-small-buffer), enlarge the slice after `io.ErrShortBuffer` and retry on the same reader. Size a packet buffer before receiving because the transport can discard excess bytes. On `ErrTooLong`, discard the packet even if bytes were copied. In packet mode, `(0, nil)` completes an empty packet.

Compare the [stream](../README.md#a-write-across-four-calls) and [packet](../example_test.go) examples when the transport accepts the last byte of `"ping"` with `ErrWouldBlock`. The stream writer finishes on a retry with `(0, nil)`. The packet writer can send `"ok"` next. Both send `"ping"` exactly once.
