## Outcome

A Go case is judged by its own work: the time it spends waiting for one of the Dispatch test harness's process slots no longer counts toward its 60 s case cap.

## Why

INFRA-9347. `//packages/envoy/cmd/dispatch:dispatch_multiprocess_test` runs up to eight Dispatch processes per shard on one Postgres. A case that waits for a free process slot was charged that wait, so its measured time swung 2–6x between runs (a room-sync case of #6931: 3 s of its own work, 100 s in run `20261224T092005Z-d8804fb346cd-b06e`), and every case of the target carries a 300 s row in `bazel/test-case-exceptions.tsv`.

## Change

- The process slot pool (`packages/envoy/cmd/dispatch/process_slots_test.go`) waits for a slot through `slotwait.ForSlot`, in the new `//packages/envoy/testwait/slotwait`. Its Bazel visibility is only `//packages/envoy/cmd/dispatch` and the case-cap fixture package `//bazel/go/testdata/wrapped`, so a new caller needs a reviewed visibility change. Under the case cap's framed output (`-test.v=test2json`), `ForSlot` writes a framed `=== WAIT  <test>` line before the wait and `=== WAKE  <test>` after it.
- The patched rules_go converter (`patches/rules_go-case-cap.patch`) reads those frames and also tracks each case's subtests. It adds to the case's record, as `wait`, the time in which every running test of that case was waiting. A paused test does no work. A running test that does not wait itself counts as waiting only through a parallel subtest of it that has had its `CONT`, which Go prints once the test's own function has returned; the parent is the longest running prefix of the subtest's name at `RUN`, because Go keeps `/` in subtest names. A sibling subtest that still runs keeps the clock going, and a wait inside a sequential subtest is not taken off.
- The checker (`//bazel/casecap:check`) judges `seconds - wait`. Its message names both parts, for example `["TestA"] took 111 s, 50 s of it waiting for a slot other tests share, 61 s of its own; cap 60 s (default)`.
- A case that never waits gets the same record and the same judgment as before: the converter writes no `wait` field for it.
- The checker refuses a negative wait or a wait longer than the case's time as an instrumentation fault (exit 2). The converter refuses a wait frame for a test that is not running, a wake without a wait, and a case or subtest that ends while it waits; such a record has no completion footer, and the checker refuses it.

## Proven by

- Converter: `go test -count=1 ./go/tools/bzltestutil` on rules_go v0.65.0 with this patch applied (`git apply --check` clean, also after `rules_go-action-memory.patch`) passes. `TestCaseClockLessSlotWaits` has 20 fixed-clock rows: 103 s with 100 s of wait records `"wait":100`; 61 s with no wait records no `wait` field; a wait beside a working sibling counts only after the sibling ends (`1.5 s, wait 0.5`); a wait in a nested parallel subtest counts; a sequential subtest's wait, a subtest run from a goroutine beside the parent's work and a sibling named `a/b` record no wait; unframed lookalikes are ignored; the six faults above are refused. Mutation controls: without the running-sibling rule, `sibling works` fails; without the frame hook in `test2json.go`, 15 rows fail; with `f200c730`'s prefix rule, `sequential subtest`, `subtest run from a goroutine beside the parent's work` and `sibling named a/b` fail.
- Checker: `TestGoCaseCap` passes. At #13329's head the same test fails the new pass rows (`103 s, wait 100` exits 2, `malformed Go record`), so the controls are red before this change.
- End to end, without Bazel, at this head: `bazel/go/testdata/wrapped/case-cap-clock.test.sh` driven through `wrapper.sh`, the native adapter (`caprunner`) built from the patched converter, the real checker and the fixture binary built with `go test -c -tags casecap_clock`, passes. At the 1 s cap it names `TestCaseCapLiveClock` (1.197 s), `TestCaseCapWorkBesideASlotWait` (1.197 s, no wait) and `TestCaseCapWorkAfterASlotWait` (1.697 s, 0.487 s of it waiting, 1.210 s of its own), and not `TestCaseCapSlotWait`. With #13329's converter and checker, the same script fails and names `TestCaseCapSlotWait` at 1.198 s.
- `go vet -tags multiprocess ./cmd/dispatch/`, `go vet ./testwait/...` and the envoy code rules (`go build ./cmd/code-rules`, run over `./testwait/...` and `-tags multiprocess ./cmd/dispatch/`) print nothing and exit 0. ShellCheck passes on the clock script.
- Bazel on the build cluster at `f200c730`, `--config=ci --nocache_test_results`, uncached: `//bazel/go/testdata/wrapped:case_cap_clock_test` PASSED in 1.765 s; its 1 s run named `TestCaseCapLiveClock` (1.2002 s), `TestCaseCapWorkBesideASlotWait` (1.2002 s) and `TestCaseCapWorkAfterASlotWait` (1.7007 s, 0.5005 s of it waiting, 1.2002 s of its own) and not `TestCaseCapSlotWait`, and its last line is `the cases passed under the 2 s cap, and the slot wait under the 1 s cap`. `//bazel/go/testdata/wrapped:case_cap_stream_test` PASSED (152 ms), `//bazel/casecap:check_test` PASSED (63 ms), `//packages/envoy/testwait:testwait_test` PASSED (62 ms) and `//bazel/go:wrapper_test` PASSED (114 ms).

## Head history

`f200c730` is the head the first cluster run used. This head, `090671f7`, is `f200c730` rebased onto main `ea856327` (#13329 merged as `b4d9d5740c9`) with these changes, the whole of `git range-diff bbb9c862..f200c730 origin/main..090671f7`:

- `ForSlot` moved from `//packages/envoy/testwait` (public) to `//packages/envoy/testwait/slotwait` (visible to the Dispatch command's package and the fixture package), from review: a public helper let any test wrap its own work in a "wait".
- `dispatch_test` gained the dep on that package. At `f200c730`, `dispatch_multiprocess_test` failed to build with `missing strict dependencies: packages/envoy/cmd/dispatch/process_slots_test.go: import of "github.com/sjawhar/envoy/testwait"`; `go vet` does not check Bazel's strict deps.
- The converter excuses a running test only through a released parallel subtest, with each subtest's parent taken at `RUN` as its longest running prefix, from the deep review: at `f200c730` a sibling named `a/b` read as a child of `a`, and a subtest run from a goroutine excused its working parent. Three converter rows are new and one changed.
- The docs say which test counts as waiting, and that work in goroutines or processes the test started is not counted during a wait.

The checker and the clock script are byte-for-byte the same; the fixture calls `slotwait.ForSlot`.

## Not proven

- `dispatch_multiprocess_test`'s own-work times (three trials, each running its 16 Bazel shards) and the clock and stream fixtures at this head: request `case-cap-slot-wait-mp-runs.md`; their results are not in this body yet. The fixture results above are from `f200c730`.
- Work in goroutines or processes that a case starts is not a framed test: it still runs during a wait the case is credited with. In the Dispatch pool a test waits only while it and the tests above it hold no process.
- This change lowers no row of `bazel/test-case-exceptions.tsv`.

## Contract change census

- The Go case record (`casecap/go-*.jsonl`): one producer, the converter's `caseCap.observe` in `patches/rules_go-case-cap.patch`; it gains an optional `wait` number of seconds. Readers: `bazel/casecap/check.go` `readGo` (updated; a record without `wait` reads as 0) and `bazel/go/testdata/wrapped/case-cap-check.sh` (reads field 4, the case name; unaffected). Search: `git grep -n 'casecap\|LEGION_GO_CASE_RECORD\|go-\*\.jsonl'` over the tree; `.github/scripts/families/ci_run.bzl` and `release.bzl` pass the checker and a fragment, and read no record.
- The framed lines `=== WAIT  <test>` and `=== WAKE  <test>`: one producer, `slotwait.ForSlot`, which writes them only under `-test.v=test2json`; one consumer, the converter's `caseCap.slot`. Without a case record the converter passes them through as test output, as any unknown line. The raw stream also reaches `test.log`; its frame readers, `bazel/tools/race_memory.py` (`RUN_ACTIONS`/`NOT_RUNNING_ACTIONS`) and `tools/bazelci/cmd/ci-test-results/pinned/go_legs_groups.py` (`PAUSE_LINE`, `RESULT_LINE`), match neither action and ignore them. Search: `git grep -l '=== RUN\|=== CONT\|=== PAUSE' -- .github tools bazel`.
- `slotwait.ForSlot`: one caller in the tree, `slotPool.take` in `packages/envoy/cmd/dispatch/process_slots_test.go`, plus the clock fixture.
- Rollout: producer, converter and checker land in this one change.
