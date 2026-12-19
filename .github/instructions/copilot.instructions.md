# Maintaining framer

Use the [message contracts](../../README.md) and [retry examples](../../example_test.go) to check caller-visible behavior.

## Review

Report only confirmed, reachable P1 or P2 defects affecting supported builds, memory safety, message boundaries, retry state, control signals, exported contracts or established allocation guarantees. Give the path and line, trigger, violated contract and smallest correction. Omit speculation, style suggestions, general summaries and requests for extra checks outside the caller contract.

- Preserve the [1/3/8-byte stream header](../../README.md#wire-format) and packet pass-through. Check both byte orders at 253/254 and 65535/65536. Stream options accept consistent delegating byte orders. The borrowed codec accepts nil and the three standard orders.
- Trace each [suspended operation](../../agents/retry.md) through completion. A stream can suspend after the last payload byte or an empty frame's header. Finish the read before a relay starts its write. Preserve the distinction between readiness and continuation.
- Check the count at each call. `WriteTo` counts destination bytes, `ReadFrom` counts admitted source bytes once, and `ForwardOnce` counts the active phase. Keep a source error pending across output suspension. Verify final packet delivery before EOF.
- Check byte suffixes for ordinary writers and whole messages for concrete framing destinations. Never split a partial packet into two writes. A packet read of `(0, nil)` delivers an empty message. The same result from a generic `ReadFrom` source yields `io.ErrNoProgress`.
- Check lengths before narrowing to `int`. Direct packet reads check limits after receipt. Transfers reserve an extra byte and reject oversized packets before output.
- Check [borrowed input](../../README.md#decoding-borrowed-input) across split headers, empty frames, truncation and reset. Verify that `EncodeHeader` leaves storage unchanged on error.
- Preserve allocation-free steady-state paths. Support regressions with measurements or a concrete escape. Separate setup, payload copies, borrowed decoding and transport scheduling in [benchmarks](../../BENCHMARKS.md).

Use black-box tests for public behavior. Run `go vet ./...`, `go test -timeout=120s -race -tags examples ./...` and `make bench`. Keep all five READMEs aligned with the API. Document reproducible measurements and leave machine-specific results out of the guide.
