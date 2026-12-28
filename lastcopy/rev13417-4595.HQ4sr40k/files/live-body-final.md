## Outcome

The Go case cap excludes parallel subtests' waits for a `-test.parallel` slot when the converter can tell that no test in the case is running.

## Why

[INFRA-7828](https://dispatch.tail12ec1c.ts.net/issues/INFRA-7828) reported a cap failure in `TestLaunchProfileTracksActualRuns` even though the Go tests passed. [INFRA-7799](https://dispatch.tail12ec1c.ts.net/issues/INFRA-7799) traced it to parallel subtests waiting after their parent returned. This is part of [INFRA-9347](https://dispatch.tail12ec1c.ts.net/issues/INFRA-9347).

## Change

- The converter counts overlapping subtest work once, during the intervals when those subtests are running.
- Go reports when subtests start and finish, but not when the parent test function returns. The converter uses Go's reported duration to bound the parent's work and allows 50 ms for reading those lines. If the duration is unusable, it counts the full interval when the parent was not paused.
- The regenerated `patches/rules_go-case-cap.patch` keeps this clock and [#13380](https://github.com/cybermonklabs/legion/pull/13380)'s support for a `TestMain` that re-executes the binary. The merge changes no converter source, case record format, cap or exception.

## Verification

- Plain `git diff` from two independently merged source trees produced identical patch bytes. The patch applies after `rules_go-action-memory.patch` to pinned rules_go v0.65.0. The direct Go converter and checker suites and 67 distinct Python graph, seed, Bun timeout and size-ratchet tests passed.
- In the native wrapper, a case with four short parallel subtests charged 0.160 s and passed at a 1 s cap. Charging its subtests' slot waits increased the recorded time to 2.107 s and failed the same cap. Two 31 s subtests running in one slot still failed the default 60 s cap. A re-executed test binary produced three case records and a completion marker. Removing the request for Go's test-runner lines before re-execution, or leaving it set for a helper process, each blocked completion.

## Not proven

The clock cannot see goroutine or process work that a test starts while every test in that case waits for a parallel slot. Only the whole-target limit bounds that work. It is 60 s for a new small target. The [test plan's](https://dispatch.tail12ec1c.ts.net/issues/INFRA-9347/artifacts/plan-md) baseline counts 873 medium targets with a 300 s timeout and 303 medium targets with a 900 s timeout. Other existing targets can have a timeout up to 4,200 s, unless a shorter deadline applies.

A serial `Run` can still charge a wait while the top-level test function is blocked. The clock can overcount overlapping cleanup in nested tests or mismeasure time when the converter reads Go's output late. It does not protect against forged test-runner lines on standard output.

