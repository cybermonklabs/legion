## Outcome

A Go case no longer fails its case cap just because its parallel subtests wait for another case to release a Go test slot.

## Why

[INFRA-7828](https://dispatch.tail12ec1c.ts.net/issues/INFRA-7828) reported a cap failure in `TestLaunchProfileTracksActualRuns` even though the Go tests passed. [INFRA-7799](https://dispatch.tail12ec1c.ts.net/issues/INFRA-7799) traced it to parallel subtests waiting after their parent returned. This is part of [INFRA-9347](https://dispatch.tail12ec1c.ts.net/issues/INFRA-9347).

## Change

- The converter counts the union of observed work intervals. It counts overlapping subtest work once and keeps the remaining work visible to the cap.
- When Go emits no frame for the end of the parent's body, the converter uses Go's reported duration and the intervals it can observe. It allows 50 ms for frame-reading latency and counts the full unpaused interval if the Go duration is unusable.
- Regenerate `patches/rules_go-case-cap.patch` with both this clock and [#13380](https://github.com/cybermonklabs/legion/pull/13380)'s framing for a `TestMain` that re-executes the binary. The merge does not change the clock's Go source, its output format, any cap or any exception.

## Verification

- Two independent runs generated identical patch bytes. The patch applies after `rules_go-action-memory.patch` to the Bazel Central Registry's pinned rules_go v0.65.0 archive. The converter's `go test -count=1 ./go/tools/bzltestutil`, the Go case checker and 105 Python graph, seed, Bun timeout and size-ratchet tests passed.
- The native wrapper rejected the planted parallel-clock fault at 2.104 s under a 1 s cap. With the clock intact, the same case took 0.081 s. The wrapper also rejected 62.030 s of the case's own work under the default 60 s cap. In the re-execution fixture the intact converter recorded three cases and a completion footer. Unsetting the framing flag too early and leaving it on for a helper process each blocked completion. The [previous review](https://github.com/cybermonklabs/legion/pull/13417#issuecomment-8058827780) records the original controls. The merge leaves the converter source unchanged, so there is no new cluster timing trial.

## Not proven

The clock cannot see goroutine or process work that a test starts while every test in that case waits for a parallel slot. Only the whole-target timeout bounds that work: 60 s for a new small target, 300 s for the 873 moderate targets and 900 s for the 303 long targets counted in the size-ratchet seed.

A synchronous serial `Run` can still charge a slot wait while the top-level body is blocked. The clock can overcount overlapping nested cleanup when Go does not emit enough frames to locate it. The converter does not protect against tests writing forged frames to standard output.

