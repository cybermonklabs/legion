# Report: block mm-faults (INFRA-9512)

Current status: see "Second worker (MmFaultsB)" below (done at `1ec490976b`). The first worker's text follows unchanged.

Status: BLOCKED on a decision (sent to Main). The build of the hooked binaries fails at this base in INFRA-7052's `forced-order.sh` itself, for INFRA-7052's own `lastseqfault_binaries` as for mine; and main has replaced the part form the block names. See "Compile-only 3" and "Decision needed".

- Worktree: `/legion/scratch/tmp/mmfaults.NifV/wt` (git, from `1d720c5588e005f5f39269fa974cdb2a9f749eaf`).
- Push target: `refs/heads/scratch/INFRA-9512-faults` only. Heads: `d37bf9922e6d` (pushed), `e862a72f7ffe` (marks binaries' prepare script), `609732e407d0` (INFRA-7052's two binaries' prepare script).
- Scratch (run outputs): `/legion/scratch/tmp/mmfaults.NifV/`.

## Files

- `packages/envoy/internal/fanout/store/lastseqfault_marks_test.go` (new, `//go:build odatrace`, `package store`): one `lastseqfault.Case` and one `TestLastSeqFaultC<row>` for C7, C12–C25, C27.
- `packages/envoy/internal/fanout/store/BUILD.bazel`: `# gazelle:build_tags odatrace` beside `natslive`; `store_test` gets `visibility = ["//packages/envoy/scripts:__pkg__"],  # keep` (go_srcs needs it, as `listener_test` and `lastseqfault_test` have it).
- `packages/envoy/scripts/BUILD.bazel`: `lastseqfault_marks_binaries` (hooked_test_binaries, `./internal/fanout/store/`), `lastseqfault_marks_go_srcs` (from `store_test`), 16 parts `lastseqfault_marks_c<row>_test`.

## Case form (all rows)

- Shape `AfterLanding`, writer `asks.WriterFanOut`, owner `INFRA-9512`, 11 trials each.
- Contenders: partition 0's owners A (deposed) and B, each its own storage connection (`lastseqfault-owner-a|b`) and pinned connection (`…-pinned`), each with `store.Acquire` owner and `store.OpenMarks` adapter. A's write lands; B's takeover (Acquire + OpenMarks) runs inside the first contender's write after A's write is acknowledged, so the fault never meets the takeover's reads of envoy_fanout (which shares the block with the owner key). The second contender's name is B's pinned connection for envoy_session_marks keys, B's storage connection for envoy_fanout keys.
- Values of A and B differ so the run can tell whose value stands (see per-row).
- No Gate (no mark key is a holder's claim). Read: each owner's read through Envoy's read (Marks.Record, ReadLast on the pinned client, Marks.ReadFanoutKey).
- Planted change (PlantedNoGate, transient): B's write at expectation 0 with no guard read (`faultUnguardedOwnKey`: WriteOwnKey's batch via `commitOwnBatchLocked`; `faultUnguardedPut`: PublishIfLastSubjectSequence at 0 on the pinned client). PlantedSuccess: the harness's reading of B's error as success (C27 also plants its named hook there).
- Stores: made per trial through `internal/topology.Apply` from topology's fixed settings, each with a stream identity: both mark buckets, envoy_fanout, envoy_fanout_liveness, ENVOY_MAILBOXES, ENVOY_CONTROL, ENVOY_NOTIFICATIONS (bus.StreamCarriedSubjects + the copy fence prefix; nativeaccounts cannot be imported from package store: import cycle).

## Rows (writer function → store function called)

| Row | Key | Writer in scan | Store call (B's write) | Values A / B | Planted |
| --- | --- | --- | --- | --- | --- |
| C7 | `mark.<sid>` | marks_apply.go writeMark → put | Marks.Write (copy at the read revision, record at 0) with first put's answer dropped (Unknown), then Marks.PutRecordAgain at 0; settled as `put` does | mark N1 under term A / term B | resend skips the guard |
| C12 | `mark.<sid>` | marks_restore.go settleAct → put | same as C7, the record forwarded from the copy B reads | A's N1; copy holds A's raise N2 (record put lost) / N2 | resend skips the guard |
| C13 | `markcopy.<sid>` | writeMark → Marks.Write copy step | Marks.Write (CopyLast 0) → Owner.WriteOwnKey at 0 | copy of N1 term A / term B | copy batch at 0, no guard |
| C14 | `marks-identity` | marks_zero.go writeIdentity | Owner.WriteOwnKey at 0 | identity records, two ids | batch at 0, no guard |
| C15 | `fanout-identity` (marks) | writeIdentity → putMarksKey | Marks.PutMarksKey at 0 | two ids | put at 0, no guard |
| C16 | `marks-reconciled` | writeReconciled | Owner.WriteOwnKey at 0 | generation 0 / 1 | batch |
| C17 | `marks-repair` | repair report | Owner.WriteOwnKey at 0 | counts 3,1 / 5,2 | batch |
| C18 | `ends-identity` (fanout) | writeIdentity | Owner.WriteOwnKey at 0 | two ids | batch |
| C19 | `ends-identity` (marks) | writeIdentity → putMarksKey | Marks.PutMarksKey at 0 | two ids | put |
| C20 | `answered.legion.<sid>` | marks_ends.go | Owner.WriteOwnKey at 0 | answered_at T / T+1h | batch |
| C21 | `markheld.<sid>` | marks_restore.go hold | Owner.WriteOwnKey at 0 | two marks-identity changes | batch |
| C22 | `marks-repair.0` | repair window | Owner.WriteOwnKey at 0 | counts 2 / 3 | batch |
| C23 | `wake-key` | marks_zero.go wake-key create | Owner.WriteOwnKey at 0 | two random keys | batch |
| C24 | `reconcile-gen` | createGeneration → putMarksKey | Marks.PutMarksKey at 0 ({0,ended}) | A created {0,ended} then began {1,open} by CAS / {0,ended} | put |
| C25 | `held.<sid>` | marks_restore.go hold | Marks.CreateHeld | held_at T / T+1h (fixed clocks) | put |
| C27 | `mark.<sid>` | retire hook (scan/marks_moveback.go, still a stub `RetireEnd` returning true in the shared tree, MmMoveback's) — written against Marks.Record + Marks.Write | Marks.Record; unavailable → "retire reports not done"; found → R ended m by CAS at the revision; absent → view ended m at 0 through the guard | A: N2; B: A's N2 ended m (CAS, A owns it too) / view N1 ended m | hook takes absence from LastBySubject alone and puts at 0 unguarded (PlantedSuccess and PlantedNoGate); transient PlantedNoGate expects None |

## Runs

- Gazelle 1, run `20261225T015030Z-a240951d7d78-7c4a` at `a240951d7d78`: `--sh 'bazel run //:gazelle && git diff'` (the brief's form) exits 127, `bazel: command not found` on class `build` (log `/legion/scratch/tmp/mmfaults.NifV/gazelle-1.log`). Retried with `--class build-nosandbox-spot --mem 12Gi --sh '.github/scripts/fetch-ci-tool.sh bazelisk "$RUNNER_TEMP/bazelisk" && "$RUNNER_TEMP/bazelisk" run //:gazelle && git status --short && git diff'`.
- Gazelle 2, run `20261225T015830Z-a240951d7d78-5199` (log `gazelle-2.log`): exit 0. Its diff adds `lastseqfault_marks_test.go` to `store_test` with deps `bus/bustest`, `lastseqfault`, `lastseqfault/asks` (my lines), and also writes BUILD entries the base `1d720c55` lacks for other workers' files: `store` library `end_reader.go`, `store_test` `end_reader_live_test.go` and dep `fanout/marks`; `scan`'s new `marks_*` files and deps; and a new `internal/fanout/marksobject/BUILD.bazel` (untracked, so not printed; written by hand in Gazelle's form in the scratch branch). All applied in the scratch branch only, as commit `d37bf9922e6d` ("the BUILD files Gazelle writes at the scratch head"), so the remote build sees a consistent tree; none of the non-mine lines go to the shared workspace.
- Compile-only 1, run `20261225T021139Z-d37bf9922e6d-03fa` (log `compile-1.log`): `--bazel //packages/envoy/scripts:lastseqfault_marks_binaries` is refused by the tool before any build: "is no test rule … hooked_test_binaries rule" (exit 2, client 70). The route's `--bazel` takes test rules only, so the block's "exit 4 with the build passed" form cannot run there. Retried as `--class build-nosandbox-spot --mem 12Gi --sh '… bazelisk build --config=ci //packages/envoy/scripts:lastseqfault_marks_binaries'`.
- Pod checks: `.github/scripts/check-go-build-tags.sh` names no file of `internal/fanout/store` (it fails only on four pre-existing `packages/daemon/internal/daemon` files at the base); `go list -tags odatrace -test -deps ./internal/fanout/store/` reports no error (an import cycle through `internal/nativeaccounts` was found this way and removed); a type-check of the file under a scratch tag with a stub `lastseqfault.Rig`/`Run` (`go vet -tags lsfcheck ./internal/fanout/store/`, scratch files removed after) passes.
- Compile-only 2, run `20261225T022108Z-d37bf9922e6d-96b1` (log `compile-2.log`), `bazelisk build --config=ci //packages/envoy/scripts:lastseqfault_marks_binaries` on build-nosandbox-spot: exit 1. `hooked-binaries.sh` fails at once: `forced-order.sh: line 7: …/forced-order-prepare.sh: No such file or directory`. `forced-order.sh` sources `forced-order-prepare.sh`, and the `srcs` of `lastseqfault_marks_binaries` (copied from #11358's `lastseqfault_binaries` form) do not list it. The existing `lastseqfault_binaries` and `lastseqfault_listener_binaries` have the same `srcs` at this base, so they probably fail the same way [INFERENCE: not run]. Fix in the worktree: `"forced-order-prepare.sh"` added to `lastseqfault_marks_binaries`' `srcs`, commit `e862a72f7ffe`, not pushed. The Go code itself has not been compiled against the hooked server yet.
- Compile-only 3, run `20261225T023815Z-609732e407d0-1f40` (log `compile-3.log`), at `609732e407d0` (prepare script added to all three binaries targets), `bazelisk build --config=ci` of `lastseqfault_marks_binaries` and INFRA-7052's `lastseqfault_binaries`: exit 1, both targets the same way, before any Go file of mine is compiled: `go: -race requires cgo; enable cgo by setting CGO_ENABLED=1`, `forced-order.sh: go test -c could not build the test binaries`, `forced-order.sh: line 1: cleanup: command not found`. Cause: this base's `packages/envoy/scripts/forced-order.sh` is a bad merge (fan-out's stage-b merges of main, last `47c67c09f8`): it sources `forced-order-prepare.sh` (line 7), still runs the old inline prepare, then its build path (line 430) sets `flags=(… -tags odatrace -race)`, dropping the `-norace` that `hooked-binaries.sh` passes, and its `trap cleanup` names a function it no longer defines. origin/main (`a1e28d8b4f`) has a consistent `forced-order.sh`, no `forced-order-prepare.sh` (deleted), and since #13382 (INFRA-9347, "run the last-sequence fault campaign one small target per case") a `lastseqfault.bzl` macro `lastseqfault_tests` that makes one small target per trial slice (`-tests <case>/<fault>/<placement>/<variant>`, `-timeout $${TEST_TIMEOUT}s`) plus a census target, and runs the trials too long for a small target outside (`lastseqfault-outside.sh`, e.g. the role claim's every-copy before-reads trials). The `forced-order-prepare.sh` additions in `scripts/BUILD.bazel` are therefore only right for this broken base; on main they are not needed.

## Decision needed (sent to Main)

1. The hooked build cannot pass at base `1d720c55` until `packages/envoy/scripts` (and `internal/lastseqfault`, which #13382 also changed) come from main. Option (a), recommended: the caller merges main (#13382 at least) into the branch; I rebase the scratch branch on it and write the marks parts with `lastseqfault_tests(name = "lastseqfault_marks", binaries = ":lastseqfault_marks_binaries", cases = {each TestLastSeqFaultC<row>: the after-landing slices}, …)`, one small target per trial, plus the census. Option (b): keep #11358's form; I take main's scripts into the scratch branch only, to measure.
2. Under (b) the time limit cannot hold: with `-timeout 50s`, `testwait` ends every wait 20 s after the binary starts (`testwait.margin` is a fixed 30 s), the harness's own per-trial context is `testwait.Context`, and a part runs 11 trials, each starting three servers and seven streams. main's own move to one target per trial, and its outside list for every-copy before-reads trials, point the same way [INFERENCE: not measured here].

## Where I stopped

1. Pushed: `609732e407d0f3e9d27d279743b87aafb727f715` on `scratch/INFRA-9512-faults`; it adds `forced-order-prepare.sh` to the `srcs` of all three binaries targets, as Main asked. Each push takes 4 to 7 minutes in the leak check, so give it a 30-minute timeout.
2. Waiting on Main's decision above. Under (a), next: rebase the scratch branch on the merged base, rewrite the parts with `lastseqfault_tests`, run Gazelle and the compile-only build (`--class build-nosandbox-spot --mem 12Gi --sh '.github/scripts/fetch-ci-tool.sh bazelisk "$RUNNER_TEMP/bazelisk" && "$RUNNER_TEMP/bazelisk" build --config=ci <targets>'`, about 9 minutes each), then one C14 slice to measure, then the others one at a time.
3. Not run yet: `lastseqfault_test` once on the route (Main asked for it). Its build fails as compile-only 3 shows, so a run at this base would only repeat that failure.
4. Not done: no part has run; no planted control's harm has been seen; nothing is measured, so forced-order's setup time and the binary times the architect asked for are not recorded; the three files are not copied into the shared workspace. That copy is the brief's last step. In `store/BUILD.bazel` only my lines go: the `odatrace` build_tags line, the `store_test` visibility and its comment, the `lastseqfault_marks_test.go` src, and deps `bus/bustest`, `lastseqfault` and `lastseqfault/asks`.
5. Departures so far: the brief's Gazelle form (`bazel run` with `--sh` on the default class) and its compile-only form (`--bazel` on a non-test rule) do not run on the route; their working forms are given above. The parts take no `deadline`: with `forced-order.sh`'s 60 s dump margin, a deadline of 60 s fails the binary at start. So each part is `small` and `short` with no deadline (CONTRIBUTING allows no deadline), and its go test `-timeout` is `50s`. C27 is written against `store.Marks.Record` and `Marks.Write`, because `scan/marks_moveback.go`'s `RetireEnd` in the shared tree is still a stub that returns true. For C20, only `answered.<owner>.<sid>` is faulted, because a case has one subject; the `.op` key goes through the same `WriteOwnKey` call.

# Second worker (MmFaultsB)

Status: done. At `3b2e5f23c2`: 175 slice targets (each passed at `1ec490976b`, longest 9.7 s) and C27's every-copy before-reads planted-success trial outside (14.1 s, harm `lost`); the three censuses pass; compile-only passes; files copied into the shared workspace.

- Worktree: `/legion/scratch/tmp/mmfaults2.Dt0L/wt` (git, detached, from the merge `18ccf23c66e182a136425b72833bfa3be5e46643`). Scratch and run logs: `/legion/scratch/tmp/mmfaults2.Dt0L/`.
- Push target: `refs/heads/scratch/INFRA-9512-faults` only.
- Decision read: dispatch://INFRA-9512/comment/54b1b787-7a17-47c0-9bc9-9b8113db8319 (option (a), main's `lastseqfault_tests`; "The `-timeout` conditions apply where the macro leaves the value to the caller").

## Steps
1. Worktree made at `18ccf23c66e1`. Commit `508552a629` (scratch only, never for the branch): the shared workspace's `packages/envoy/internal/fanout/` copied in whole (rsync --delete, 315 paths; its BUILD files as the shared tree has them) and `internal/bus/subject_guard.go` (identical to the merge's: no change).
2. Commit `ff27a6e7c6` (my three files): the first worker's `lastseqfault_marks_test.go` byte for byte (`cmp` equal to `/legion/scratch/tmp/mmfaults.NifV/wt/...` at `609732e407d0`); `store/BUILD.bazel`: `# gazelle:build_tags odatrace`, `lastseqfault_marks_test.go` in `store_test`'s srcs, `store_test` visibility `//packages/envoy/scripts:__pkg__` (# keep, with the reason comment as main's `lastseqfault_test` has it), deps `bus/bustest`, `lastseqfault`, `lastseqfault/asks`; `scripts/BUILD.bazel`: `lastseqfault_marks_binaries` (`hooked_test_binaries`, `./internal/fanout/store/`, srcs as main's two: no `forced-order-prepare.sh`), `lastseqfault_tests(name = "lastseqfault_marks", ...)` with each of the 16 `TestLastSeqFaultC<row>` mapped to `_LASTSEQFAULT_AFTER_LANDING` (all 16 cases are `AfterLanding`, 11 trials each: 176 slice targets and `lastseqfault_marks_census_test`), data `internal/fanout/store:all_files` and `internal/lastseqfault:all_files`, no `outside` list yet; `lastseqfault_marks_go_srcs` (# keep, from `store_test`).
3. Pod type-check (no Bazel, no hooked server): the file compiled against the copied fan-out tree under a scratch tag with a stub `lastseqfault.Rig`/`Run` (`go vet -tags lsfcheck ./internal/fanout/store/`, exit 0, no output, 48 s); the stub file and the tag edits were removed after (`git status` shows only my three files).
4. `-timeout`: main's macro passes `-timeout $${TEST_TIMEOUT}s` itself (60 s for a short target) and takes no timeout argument, so by the architect's comment ("apply where the macro leaves the value to the caller") the slices take the macro's value; the merge's `testwait.Margin()` is a quarter of `-test.timeout` where that is under 30 s, so 15 s at 60 s. Times are recorded below for the handoff note.
5. Pushed `ff27a6e7c6` to `scratch/INFRA-9512-faults` (forced over `609732e407`; 428 s). Then Gazelle and the compile in one route run (`--class build-nosandbox-spot --mem 12Gi --sh 'fetch bazelisk && bazelisk run //:gazelle && git add --intent-to-add . && git status --short && git diff && bazelisk build --config=ci //packages/envoy/scripts:lastseqfault_marks_binaries'`), log `gazelle-1.log`.
- Gazelle 1, run `20261225T040141Z-ff27a6e7c622-a866` (log `gazelle-1.log`): exit 127, `.github/scripts/fetch-ci-tool.sh: No such file or directory`: the merge with main has no `fetch-ci-tool.sh`; main's fetch helper is `.github/scripts/ci-tools.sh`'s `ci_tools_fetch`, as `.github/actions/setup-bazel` calls it. Rerun as Gazelle 2 with `. .github/scripts/ci-tools.sh && ci_tools_fetch bazelisk "$RUNNER_TEMP/bazelisk" && chmod +x "$RUNNER_TEMP/bazelisk" && …`.
- Gazelle 2, run `20261225T040737Z-ff27a6e7c622-a8c4` (log `gazelle-2.log`, patch `gazelle-2.patch`): exit 0. Gazelle leaves `scripts/BUILD.bazel` and my store lines as written; it adds only lines for other workers' files of the copied fan-out tree (`fanouttest`, `marks`, a new `marksobject/BUILD.bazel`, `scan`, `service`, and in `store`: `end_reader.go`, `end_reader_live_test.go`, dep `fanout/marks`). Applied in the scratch branch only. In the same run, after Gazelle, `bazelisk build --config=ci //packages/envoy/scripts:lastseqfault_marks_binaries` passed: "Target //packages/envoy/scripts:lastseqfault_marks_binaries up-to-date", "INFO: Build completed successfully, 2266 total actions", 100.8 s, `forced-order.sh: the test binaries of 1 package(s) are in …/lastseqfault_marks_binaries`. This is the first compile of the file against the hooked nats-server.
6. Commit `1ec490976b` (scratch: Gazelle's BUILD lines for the copied fan-out tree), pushed (249 s).
7. C14 slice, run `20261225T042104Z-1ec490976be8-5cc1` (log `c14-1.log`, artifacts `art/c14-1/`), `--bazel //packages/envoy/scripts:lastseqfault_marks_c14_leader_copy_before_reads_envoy_test` at `1ec490976b`: exit 0, "PASSED in 2.5s". BEP attempt time 2,471 ms; the binary's own time `ok github.com/sjawhar/envoy/internal/fanout/store 2.342s` (`--- PASS: TestLastSeqFaultC14/leader-copy/before-reads/envoy (2.33s)`), so forced-order's setup before and after the binary is about 0.13 s. Outcome: A `success`; B refused by the guard's read ("the stream's leader lists the subject but cannot read its last message"), no harm, as expected for Envoy's code.
8. All slices and the census in one run at `1ec490976b` (177 `--bazel` labels, Bazel runs up to 7 at once in the 7-CPU container), log `all-1.log`.
- All slices 1, run `20261225T043146Z-1ec490976be8-2ac4` (log `all-1.log`, artifacts `art/all-1/`, run record `gs://theorem-build-io/out/legion/20261225T043146Z-1ec490976be8-2ac4/run-record.json`) at `1ec490976b`: exit 0, "Executed 177 out of 177 tests: 177 tests pass." Longest slice: `lastseqfault_marks_c27_every_copy_before_reads_planted_success_test` PASSED in 24.1s; every other slice 2.4–9.7 s; census PASSED in 0.1s. Per-slice table below.

### Slices at `1ec490976b`, run `20261225T043146Z-1ec490976be8-2ac4`

Bazel = the BEP attempt time; binary = go's own `ok … <s>` line; setup = Bazel less binary (forced-order.sh's work before and after the binary). Harm = the outcome's two_holders / skipped / lost; each `envoy` and `faulted-read` slice expects no harm, each planted slice harm, except C27's transient planted-no-gate, whose case gives `None`.

| Slice | Status | Bazel ms | Binary s | Setup s | Outcome |
| --- | --- | --- | --- | --- | --- |
| `lastseqfault_marks_c12_every_copy_after_reads_envoy_test` | PASSED | 2468 | 2.36 | 0.11 | two_holders=false skipped=false lost=false harm=false |
| `lastseqfault_marks_c12_every_copy_after_reads_planted_success_test` | PASSED | 2516 | 2.428 | 0.09 | two_holders=false skipped=false lost=true harm=true |
| `lastseqfault_marks_c12_every_copy_before_reads_envoy_test` | PASSED | 2744 | 2.629 | 0.12 | two_holders=false skipped=false lost=false harm=false |
| `lastseqfault_marks_c12_every_copy_before_reads_planted_success_test` | PASSED | 2462 | 2.376 | 0.09 | two_holders=false skipped=false lost=true harm=true |
| `lastseqfault_marks_c12_leader_copy_after_reads_envoy_test` | PASSED | 2535 | 2.42 | 0.12 | two_holders=false skipped=false lost=false harm=false |
| `lastseqfault_marks_c12_leader_copy_after_reads_planted_success_test` | PASSED | 2943 | 2.85 | 0.09 | two_holders=false skipped=false lost=true harm=true |
| `lastseqfault_marks_c12_leader_copy_before_reads_envoy_test` | PASSED | 2492 | 2.402 | 0.09 | two_holders=false skipped=false lost=false harm=false |
| `lastseqfault_marks_c12_leader_copy_before_reads_planted_success_test` | PASSED | 2834 | 2.693 | 0.14 | two_holders=false skipped=false lost=true harm=true |
| `lastseqfault_marks_c12_transient_envoy_test` | PASSED | 2532 | 2.437 | 0.10 | two_holders=false skipped=false lost=false harm=false |
| `lastseqfault_marks_c12_transient_faulted_read_test` | PASSED | 2554 | 2.461 | 0.09 | two_holders=false skipped=false lost=false harm=false |
| `lastseqfault_marks_c12_transient_planted_no_gate_test` | PASSED | 2483 | 2.365 | 0.12 | two_holders=false skipped=false lost=true harm=true |
| `lastseqfault_marks_c13_every_copy_after_reads_envoy_test` | PASSED | 2469 | 2.382 | 0.09 | two_holders=false skipped=false lost=false harm=false |
| `lastseqfault_marks_c13_every_copy_after_reads_planted_success_test` | PASSED | 2502 | 2.403 | 0.10 | two_holders=false skipped=false lost=true harm=true |
| `lastseqfault_marks_c13_every_copy_before_reads_envoy_test` | PASSED | 2546 | 2.451 | 0.09 | two_holders=false skipped=false lost=false harm=false |
| `lastseqfault_marks_c13_every_copy_before_reads_planted_success_test` | PASSED | 2526 | 2.411 | 0.11 | two_holders=false skipped=false lost=true harm=true |
| `lastseqfault_marks_c13_leader_copy_after_reads_envoy_test` | PASSED | 2588 | 2.493 | 0.10 | two_holders=false skipped=false lost=false harm=false |
| `lastseqfault_marks_c13_leader_copy_after_reads_planted_success_test` | PASSED | 2469 | 2.382 | 0.09 | two_holders=false skipped=false lost=true harm=true |
| `lastseqfault_marks_c13_leader_copy_before_reads_envoy_test` | PASSED | 2662 | 2.575 | 0.09 | two_holders=false skipped=false lost=false harm=false |
| `lastseqfault_marks_c13_leader_copy_before_reads_planted_success_test` | PASSED | 5330 | 5.24 | 0.09 | two_holders=false skipped=false lost=true harm=true |
| `lastseqfault_marks_c13_transient_envoy_test` | PASSED | 2649 | 2.555 | 0.09 | two_holders=false skipped=false lost=false harm=false |
| `lastseqfault_marks_c13_transient_faulted_read_test` | PASSED | 2543 | 2.425 | 0.12 | two_holders=false skipped=false lost=false harm=false |
| `lastseqfault_marks_c13_transient_planted_no_gate_test` | PASSED | 2513 | 2.421 | 0.09 | two_holders=false skipped=false lost=true harm=true |
| `lastseqfault_marks_c14_every_copy_after_reads_envoy_test` | PASSED | 2544 | 2.454 | 0.09 | two_holders=false skipped=false lost=false harm=false |
| `lastseqfault_marks_c14_every_copy_after_reads_planted_success_test` | PASSED | 2901 | 2.768 | 0.13 | two_holders=false skipped=false lost=true harm=true |
| `lastseqfault_marks_c14_every_copy_before_reads_envoy_test` | PASSED | 2455 | 2.367 | 0.09 | two_holders=false skipped=false lost=false harm=false |
| `lastseqfault_marks_c14_every_copy_before_reads_planted_success_test` | PASSED | 2520 | 2.414 | 0.11 | two_holders=false skipped=false lost=true harm=true |
| `lastseqfault_marks_c14_leader_copy_after_reads_envoy_test` | PASSED | 2538 | 2.439 | 0.10 | two_holders=false skipped=false lost=false harm=false |
| `lastseqfault_marks_c14_leader_copy_after_reads_planted_success_test` | PASSED | 2510 | 2.426 | 0.08 | two_holders=false skipped=false lost=true harm=true |
| `lastseqfault_marks_c14_leader_copy_before_reads_envoy_test` | PASSED | 2514 | 2.423 | 0.09 | two_holders=false skipped=false lost=false harm=false |
| `lastseqfault_marks_c14_leader_copy_before_reads_planted_success_test` | PASSED | 2516 | 2.43 | 0.09 | two_holders=false skipped=false lost=true harm=true |
| `lastseqfault_marks_c14_transient_envoy_test` | PASSED | 2584 | 2.4699999999999998 | 0.11 | two_holders=false skipped=false lost=false harm=false |
| `lastseqfault_marks_c14_transient_faulted_read_test` | PASSED | 2538 | 2.442 | 0.10 | two_holders=false skipped=false lost=false harm=false |
| `lastseqfault_marks_c14_transient_planted_no_gate_test` | PASSED | 2503 | 2.406 | 0.10 | two_holders=false skipped=false lost=true harm=true |
| `lastseqfault_marks_c15_every_copy_after_reads_envoy_test` | PASSED | 2556 | 2.471 | 0.08 | two_holders=false skipped=false lost=false harm=false |
| `lastseqfault_marks_c15_every_copy_after_reads_planted_success_test` | PASSED | 3363 | 3.201 | 0.16 | two_holders=false skipped=false lost=true harm=true |
| `lastseqfault_marks_c15_every_copy_before_reads_envoy_test` | PASSED | 2508 | 2.365 | 0.14 | two_holders=false skipped=false lost=false harm=false |
| `lastseqfault_marks_c15_every_copy_before_reads_planted_success_test` | PASSED | 2491 | 2.398 | 0.09 | two_holders=false skipped=false lost=true harm=true |
| `lastseqfault_marks_c15_leader_copy_after_reads_envoy_test` | PASSED | 3212 | 3.045 | 0.17 | two_holders=false skipped=false lost=false harm=false |
| `lastseqfault_marks_c15_leader_copy_after_reads_planted_success_test` | PASSED | 2563 | 2.454 | 0.11 | two_holders=false skipped=false lost=true harm=true |
| `lastseqfault_marks_c15_leader_copy_before_reads_envoy_test` | PASSED | 2555 | 2.448 | 0.11 | two_holders=false skipped=false lost=false harm=false |
| `lastseqfault_marks_c15_leader_copy_before_reads_planted_success_test` | PASSED | 2914 | 2.767 | 0.15 | two_holders=false skipped=false lost=true harm=true |
| `lastseqfault_marks_c15_transient_envoy_test` | PASSED | 3207 | 3.04 | 0.17 | two_holders=false skipped=false lost=false harm=false |
| `lastseqfault_marks_c15_transient_faulted_read_test` | PASSED | 2613 | 2.48 | 0.13 | two_holders=false skipped=false lost=false harm=false |
| `lastseqfault_marks_c15_transient_planted_no_gate_test` | PASSED | 2572 | 2.446 | 0.13 | two_holders=false skipped=false lost=true harm=true |
| `lastseqfault_marks_c16_every_copy_after_reads_envoy_test` | PASSED | 2940 | 2.81 | 0.13 | two_holders=false skipped=false lost=false harm=false |
| `lastseqfault_marks_c16_every_copy_after_reads_planted_success_test` | PASSED | 2941 | 2.82 | 0.12 | two_holders=false skipped=false lost=true harm=true |
| `lastseqfault_marks_c16_every_copy_before_reads_envoy_test` | PASSED | 2394 | 2.306 | 0.09 | two_holders=false skipped=false lost=false harm=false |
| `lastseqfault_marks_c16_every_copy_before_reads_planted_success_test` | PASSED | 2566 | 2.479 | 0.09 | two_holders=false skipped=false lost=true harm=true |
| `lastseqfault_marks_c16_leader_copy_after_reads_envoy_test` | PASSED | 2508 | 2.375 | 0.13 | two_holders=false skipped=false lost=false harm=false |
| `lastseqfault_marks_c16_leader_copy_after_reads_planted_success_test` | PASSED | 3314 | 3.215 | 0.10 | two_holders=false skipped=false lost=true harm=true |
| `lastseqfault_marks_c16_leader_copy_before_reads_envoy_test` | PASSED | 2465 | 2.375 | 0.09 | two_holders=false skipped=false lost=false harm=false |
| `lastseqfault_marks_c16_leader_copy_before_reads_planted_success_test` | PASSED | 2452 | 2.3529999999999998 | 0.10 | two_holders=false skipped=false lost=true harm=true |
| `lastseqfault_marks_c16_transient_envoy_test` | PASSED | 2679 | 2.582 | 0.10 | two_holders=false skipped=false lost=false harm=false |
| `lastseqfault_marks_c16_transient_faulted_read_test` | PASSED | 2455 | 2.366 | 0.09 | two_holders=false skipped=false lost=false harm=false |
| `lastseqfault_marks_c16_transient_planted_no_gate_test` | PASSED | 2977 | 2.81 | 0.17 | two_holders=false skipped=false lost=true harm=true |
| `lastseqfault_marks_c17_every_copy_after_reads_envoy_test` | PASSED | 3190 | 3.018 | 0.17 | two_holders=false skipped=false lost=false harm=false |
| `lastseqfault_marks_c17_every_copy_after_reads_planted_success_test` | PASSED | 2461 | 2.375 | 0.09 | two_holders=false skipped=false lost=true harm=true |
| `lastseqfault_marks_c17_every_copy_before_reads_envoy_test` | PASSED | 2574 | 2.441 | 0.13 | two_holders=false skipped=false lost=false harm=false |
| `lastseqfault_marks_c17_every_copy_before_reads_planted_success_test` | PASSED | 2553 | 2.463 | 0.09 | two_holders=false skipped=false lost=true harm=true |
| `lastseqfault_marks_c17_leader_copy_after_reads_envoy_test` | PASSED | 2879 | 2.745 | 0.13 | two_holders=false skipped=false lost=false harm=false |
| `lastseqfault_marks_c17_leader_copy_after_reads_planted_success_test` | PASSED | 2511 | 2.423 | 0.09 | two_holders=false skipped=false lost=true harm=true |
| `lastseqfault_marks_c17_leader_copy_before_reads_envoy_test` | PASSED | 2452 | 2.365 | 0.09 | two_holders=false skipped=false lost=false harm=false |
| `lastseqfault_marks_c17_leader_copy_before_reads_planted_success_test` | PASSED | 3414 | 3.31 | 0.10 | two_holders=false skipped=false lost=true harm=true |
| `lastseqfault_marks_c17_transient_envoy_test` | PASSED | 2754 | 2.613 | 0.14 | two_holders=false skipped=false lost=false harm=false |
| `lastseqfault_marks_c17_transient_faulted_read_test` | PASSED | 2585 | 2.451 | 0.13 | two_holders=false skipped=false lost=false harm=false |
| `lastseqfault_marks_c17_transient_planted_no_gate_test` | PASSED | 2461 | 2.377 | 0.08 | two_holders=false skipped=false lost=true harm=true |
| `lastseqfault_marks_c18_every_copy_after_reads_envoy_test` | PASSED | 2507 | 2.3810000000000002 | 0.13 | two_holders=false skipped=false lost=false harm=false |
| `lastseqfault_marks_c18_every_copy_after_reads_planted_success_test` | PASSED | 2437 | 2.344 | 0.09 | two_holders=false skipped=false lost=true harm=true |
| `lastseqfault_marks_c18_every_copy_before_reads_envoy_test` | PASSED | 2535 | 2.408 | 0.13 | two_holders=false skipped=false lost=false harm=false |
| `lastseqfault_marks_c18_every_copy_before_reads_planted_success_test` | PASSED | 2846 | 2.727 | 0.12 | two_holders=false skipped=false lost=true harm=true |
| `lastseqfault_marks_c18_leader_copy_after_reads_envoy_test` | PASSED | 2601 | 2.449 | 0.15 | two_holders=false skipped=false lost=false harm=false |
| `lastseqfault_marks_c18_leader_copy_after_reads_planted_success_test` | PASSED | 2532 | 2.422 | 0.11 | two_holders=false skipped=false lost=true harm=true |
| `lastseqfault_marks_c18_leader_copy_before_reads_envoy_test` | PASSED | 2509 | 2.419 | 0.09 | two_holders=false skipped=false lost=false harm=false |
| `lastseqfault_marks_c18_leader_copy_before_reads_planted_success_test` | PASSED | 2483 | 2.379 | 0.10 | two_holders=false skipped=false lost=true harm=true |
| `lastseqfault_marks_c18_transient_envoy_test` | PASSED | 2460 | 2.356 | 0.10 | two_holders=false skipped=false lost=false harm=false |
| `lastseqfault_marks_c18_transient_faulted_read_test` | PASSED | 2586 | 2.459 | 0.13 | two_holders=false skipped=false lost=false harm=false |
| `lastseqfault_marks_c18_transient_planted_no_gate_test` | PASSED | 3250 | 3.148 | 0.10 | two_holders=false skipped=false lost=true harm=true |
| `lastseqfault_marks_c19_every_copy_after_reads_envoy_test` | PASSED | 2670 | 2.574 | 0.10 | two_holders=false skipped=false lost=false harm=false |
| `lastseqfault_marks_c19_every_copy_after_reads_planted_success_test` | PASSED | 2455 | 2.358 | 0.10 | two_holders=false skipped=false lost=true harm=true |
| `lastseqfault_marks_c19_every_copy_before_reads_envoy_test` | PASSED | 2496 | 2.384 | 0.11 | two_holders=false skipped=false lost=false harm=false |
| `lastseqfault_marks_c19_every_copy_before_reads_planted_success_test` | PASSED | 2789 | 2.692 | 0.10 | two_holders=false skipped=false lost=true harm=true |
| `lastseqfault_marks_c19_leader_copy_after_reads_envoy_test` | PASSED | 2554 | 2.464 | 0.09 | two_holders=false skipped=false lost=false harm=false |
| `lastseqfault_marks_c19_leader_copy_after_reads_planted_success_test` | PASSED | 2821 | 2.689 | 0.13 | two_holders=false skipped=false lost=true harm=true |
| `lastseqfault_marks_c19_leader_copy_before_reads_envoy_test` | PASSED | 5289 | 5.1370000000000005 | 0.15 | two_holders=false skipped=false lost=false harm=false |
| `lastseqfault_marks_c19_leader_copy_before_reads_planted_success_test` | PASSED | 2510 | 2.3890000000000002 | 0.12 | two_holders=false skipped=false lost=true harm=true |
| `lastseqfault_marks_c19_transient_envoy_test` | PASSED | 2486 | 2.394 | 0.09 | two_holders=false skipped=false lost=false harm=false |
| `lastseqfault_marks_c19_transient_faulted_read_test` | PASSED | 3340 | 3.192 | 0.15 | two_holders=false skipped=false lost=false harm=false |
| `lastseqfault_marks_c19_transient_planted_no_gate_test` | PASSED | 5309 | 5.216 | 0.09 | two_holders=false skipped=false lost=true harm=true |
| `lastseqfault_marks_c20_every_copy_after_reads_envoy_test` | PASSED | 2474 | 2.385 | 0.09 | two_holders=false skipped=false lost=false harm=false |
| `lastseqfault_marks_c20_every_copy_after_reads_planted_success_test` | PASSED | 2539 | 2.413 | 0.13 | two_holders=false skipped=false lost=true harm=true |
| `lastseqfault_marks_c20_every_copy_before_reads_envoy_test` | PASSED | 2659 | 2.5620000000000003 | 0.10 | two_holders=false skipped=false lost=false harm=false |
| `lastseqfault_marks_c20_every_copy_before_reads_planted_success_test` | PASSED | 2405 | 2.316 | 0.09 | two_holders=false skipped=false lost=true harm=true |
| `lastseqfault_marks_c20_leader_copy_after_reads_envoy_test` | PASSED | 2518 | 2.427 | 0.09 | two_holders=false skipped=false lost=false harm=false |
| `lastseqfault_marks_c20_leader_copy_after_reads_planted_success_test` | PASSED | 6293 | 6.126 | 0.17 | two_holders=false skipped=false lost=true harm=true |
| `lastseqfault_marks_c20_leader_copy_before_reads_envoy_test` | PASSED | 2451 | 2.367 | 0.08 | two_holders=false skipped=false lost=false harm=false |
| `lastseqfault_marks_c20_leader_copy_before_reads_planted_success_test` | PASSED | 2490 | 2.402 | 0.09 | two_holders=false skipped=false lost=true harm=true |
| `lastseqfault_marks_c20_transient_envoy_test` | PASSED | 2602 | 2.472 | 0.13 | two_holders=false skipped=false lost=false harm=false |
| `lastseqfault_marks_c20_transient_faulted_read_test` | PASSED | 2872 | 2.754 | 0.12 | two_holders=false skipped=false lost=false harm=false |
| `lastseqfault_marks_c20_transient_planted_no_gate_test` | PASSED | 2701 | 2.5869999999999997 | 0.11 | two_holders=false skipped=false lost=true harm=true |
| `lastseqfault_marks_c21_every_copy_after_reads_envoy_test` | PASSED | 2476 | 2.3609999999999998 | 0.12 | two_holders=false skipped=false lost=false harm=false |
| `lastseqfault_marks_c21_every_copy_after_reads_planted_success_test` | PASSED | 2633 | 2.547 | 0.09 | two_holders=false skipped=false lost=true harm=true |
| `lastseqfault_marks_c21_every_copy_before_reads_envoy_test` | PASSED | 2915 | 2.823 | 0.09 | two_holders=false skipped=false lost=false harm=false |
| `lastseqfault_marks_c21_every_copy_before_reads_planted_success_test` | PASSED | 2582 | 2.466 | 0.12 | two_holders=false skipped=false lost=true harm=true |
| `lastseqfault_marks_c21_leader_copy_after_reads_envoy_test` | PASSED | 2592 | 2.427 | 0.17 | two_holders=false skipped=false lost=false harm=false |
| `lastseqfault_marks_c21_leader_copy_after_reads_planted_success_test` | PASSED | 2641 | 2.513 | 0.13 | two_holders=false skipped=false lost=true harm=true |
| `lastseqfault_marks_c21_leader_copy_before_reads_envoy_test` | PASSED | 2515 | 2.416 | 0.10 | two_holders=false skipped=false lost=false harm=false |
| `lastseqfault_marks_c21_leader_copy_before_reads_planted_success_test` | PASSED | 2419 | 2.336 | 0.08 | two_holders=false skipped=false lost=true harm=true |
| `lastseqfault_marks_c21_transient_envoy_test` | PASSED | 2604 | 2.503 | 0.10 | two_holders=false skipped=false lost=false harm=false |
| `lastseqfault_marks_c21_transient_faulted_read_test` | PASSED | 6388 | 6.299 | 0.09 | two_holders=false skipped=false lost=false harm=false |
| `lastseqfault_marks_c21_transient_planted_no_gate_test` | PASSED | 2516 | 2.422 | 0.09 | two_holders=false skipped=false lost=true harm=true |
| `lastseqfault_marks_c22_every_copy_after_reads_envoy_test` | PASSED | 7363 | 7.275 | 0.09 | two_holders=false skipped=false lost=false harm=false |
| `lastseqfault_marks_c22_every_copy_after_reads_planted_success_test` | PASSED | 6520 | 6.422 | 0.10 | two_holders=false skipped=false lost=true harm=true |
| `lastseqfault_marks_c22_every_copy_before_reads_envoy_test` | PASSED | 2492 | 2.406 | 0.09 | two_holders=false skipped=false lost=false harm=false |
| `lastseqfault_marks_c22_every_copy_before_reads_planted_success_test` | PASSED | 2937 | 2.811 | 0.13 | two_holders=false skipped=false lost=true harm=true |
| `lastseqfault_marks_c22_leader_copy_after_reads_envoy_test` | PASSED | 2941 | 2.848 | 0.09 | two_holders=false skipped=false lost=false harm=false |
| `lastseqfault_marks_c22_leader_copy_after_reads_planted_success_test` | PASSED | 2448 | 2.364 | 0.08 | two_holders=false skipped=false lost=true harm=true |
| `lastseqfault_marks_c22_leader_copy_before_reads_envoy_test` | PASSED | 2636 | 2.527 | 0.11 | two_holders=false skipped=false lost=false harm=false |
| `lastseqfault_marks_c22_leader_copy_before_reads_planted_success_test` | PASSED | 2571 | 2.481 | 0.09 | two_holders=false skipped=false lost=true harm=true |
| `lastseqfault_marks_c22_transient_envoy_test` | PASSED | 2607 | 2.474 | 0.13 | two_holders=false skipped=false lost=false harm=false |
| `lastseqfault_marks_c22_transient_faulted_read_test` | PASSED | 2505 | 2.404 | 0.10 | two_holders=false skipped=false lost=false harm=false |
| `lastseqfault_marks_c22_transient_planted_no_gate_test` | PASSED | 2573 | 2.459 | 0.11 | two_holders=false skipped=false lost=true harm=true |
| `lastseqfault_marks_c23_every_copy_after_reads_envoy_test` | PASSED | 2479 | 2.39 | 0.09 | two_holders=false skipped=false lost=false harm=false |
| `lastseqfault_marks_c23_every_copy_after_reads_planted_success_test` | PASSED | 2499 | 2.413 | 0.09 | two_holders=false skipped=false lost=true harm=true |
| `lastseqfault_marks_c23_every_copy_before_reads_envoy_test` | PASSED | 2418 | 2.31 | 0.11 | two_holders=false skipped=false lost=false harm=false |
| `lastseqfault_marks_c23_every_copy_before_reads_planted_success_test` | PASSED | 2574 | 2.468 | 0.11 | two_holders=false skipped=false lost=true harm=true |
| `lastseqfault_marks_c23_leader_copy_after_reads_envoy_test` | PASSED | 3185 | 3.01 | 0.18 | two_holders=false skipped=false lost=false harm=false |
| `lastseqfault_marks_c23_leader_copy_after_reads_planted_success_test` | PASSED | 2449 | 2.346 | 0.10 | two_holders=false skipped=false lost=true harm=true |
| `lastseqfault_marks_c23_leader_copy_before_reads_envoy_test` | PASSED | 2450 | 2.335 | 0.12 | two_holders=false skipped=false lost=false harm=false |
| `lastseqfault_marks_c23_leader_copy_before_reads_planted_success_test` | PASSED | 2569 | 2.464 | 0.10 | two_holders=false skipped=false lost=true harm=true |
| `lastseqfault_marks_c23_transient_envoy_test` | PASSED | 2452 | 2.363 | 0.09 | two_holders=false skipped=false lost=false harm=false |
| `lastseqfault_marks_c23_transient_faulted_read_test` | PASSED | 2433 | 2.348 | 0.08 | two_holders=false skipped=false lost=false harm=false |
| `lastseqfault_marks_c23_transient_planted_no_gate_test` | PASSED | 2447 | 2.355 | 0.09 | two_holders=false skipped=false lost=true harm=true |
| `lastseqfault_marks_c24_every_copy_after_reads_envoy_test` | PASSED | 2441 | 2.357 | 0.08 | two_holders=false skipped=false lost=false harm=false |
| `lastseqfault_marks_c24_every_copy_after_reads_planted_success_test` | PASSED | 2755 | 2.629 | 0.13 | two_holders=false skipped=false lost=true harm=true |
| `lastseqfault_marks_c24_every_copy_before_reads_envoy_test` | PASSED | 2462 | 2.376 | 0.09 | two_holders=false skipped=false lost=false harm=false |
| `lastseqfault_marks_c24_every_copy_before_reads_planted_success_test` | PASSED | 2467 | 2.347 | 0.12 | two_holders=false skipped=false lost=true harm=true |
| `lastseqfault_marks_c24_leader_copy_after_reads_envoy_test` | PASSED | 2478 | 2.383 | 0.10 | two_holders=false skipped=false lost=false harm=false |
| `lastseqfault_marks_c24_leader_copy_after_reads_planted_success_test` | PASSED | 2909 | 2.784 | 0.12 | two_holders=false skipped=false lost=true harm=true |
| `lastseqfault_marks_c24_leader_copy_before_reads_envoy_test` | PASSED | 2461 | 2.352 | 0.11 | two_holders=false skipped=false lost=false harm=false |
| `lastseqfault_marks_c24_leader_copy_before_reads_planted_success_test` | PASSED | 2538 | 2.446 | 0.09 | two_holders=false skipped=false lost=true harm=true |
| `lastseqfault_marks_c24_transient_envoy_test` | PASSED | 2511 | 2.347 | 0.16 | two_holders=false skipped=false lost=false harm=false |
| `lastseqfault_marks_c24_transient_faulted_read_test` | PASSED | 2904 | 2.7800000000000002 | 0.12 | two_holders=false skipped=false lost=false harm=false |
| `lastseqfault_marks_c24_transient_planted_no_gate_test` | PASSED | 2555 | 2.468 | 0.09 | two_holders=false skipped=false lost=true harm=true |
| `lastseqfault_marks_c25_every_copy_after_reads_envoy_test` | PASSED | 2569 | 2.479 | 0.09 | two_holders=false skipped=false lost=false harm=false |
| `lastseqfault_marks_c25_every_copy_after_reads_planted_success_test` | PASSED | 2487 | 2.388 | 0.10 | two_holders=false skipped=false lost=true harm=true |
| `lastseqfault_marks_c25_every_copy_before_reads_envoy_test` | PASSED | 2532 | 2.417 | 0.12 | two_holders=false skipped=false lost=false harm=false |
| `lastseqfault_marks_c25_every_copy_before_reads_planted_success_test` | PASSED | 2450 | 2.36 | 0.09 | two_holders=false skipped=false lost=true harm=true |
| `lastseqfault_marks_c25_leader_copy_after_reads_envoy_test` | PASSED | 2464 | 2.3689999999999998 | 0.10 | two_holders=false skipped=false lost=false harm=false |
| `lastseqfault_marks_c25_leader_copy_after_reads_planted_success_test` | PASSED | 2464 | 2.377 | 0.09 | two_holders=false skipped=false lost=true harm=true |
| `lastseqfault_marks_c25_leader_copy_before_reads_envoy_test` | PASSED | 3185 | 3.013 | 0.17 | two_holders=false skipped=false lost=false harm=false |
| `lastseqfault_marks_c25_leader_copy_before_reads_planted_success_test` | PASSED | 2491 | 2.406 | 0.08 | two_holders=false skipped=false lost=true harm=true |
| `lastseqfault_marks_c25_transient_envoy_test` | PASSED | 3208 | 3.04 | 0.17 | two_holders=false skipped=false lost=false harm=false |
| `lastseqfault_marks_c25_transient_faulted_read_test` | PASSED | 2893 | 2.797 | 0.10 | two_holders=false skipped=false lost=false harm=false |
| `lastseqfault_marks_c25_transient_planted_no_gate_test` | PASSED | 2531 | 2.433 | 0.10 | two_holders=false skipped=false lost=true harm=true |
| `lastseqfault_marks_c27_every_copy_after_reads_envoy_test` | PASSED | 5478 | 5.379 | 0.10 | two_holders=false skipped=false lost=false harm=false |
| `lastseqfault_marks_c27_every_copy_after_reads_planted_success_test` | PASSED | 2522 | 2.429 | 0.09 | two_holders=false skipped=false lost=true harm=true |
| `lastseqfault_marks_c27_every_copy_before_reads_envoy_test` | PASSED | 2462 | 2.376 | 0.09 | two_holders=false skipped=false lost=false harm=false |
| `lastseqfault_marks_c27_every_copy_before_reads_planted_success_test` | PASSED | 24072 | 23.977 | 0.09 | two_holders=false skipped=false lost=true harm=true |
| `lastseqfault_marks_c27_leader_copy_after_reads_envoy_test` | PASSED | 2638 | 2.516 | 0.12 | two_holders=false skipped=false lost=false harm=false |
| `lastseqfault_marks_c27_leader_copy_after_reads_planted_success_test` | PASSED | 6883 | 6.746 | 0.14 | two_holders=false skipped=false lost=true harm=true |
| `lastseqfault_marks_c27_leader_copy_before_reads_envoy_test` | PASSED | 2525 | 2.437 | 0.09 | two_holders=false skipped=false lost=false harm=false |
| `lastseqfault_marks_c27_leader_copy_before_reads_planted_success_test` | PASSED | 9665 | 9.534 | 0.13 | two_holders=false skipped=false lost=true harm=true |
| `lastseqfault_marks_c27_transient_envoy_test` | PASSED | 2526 | 2.434 | 0.09 | two_holders=false skipped=false lost=false harm=false |
| `lastseqfault_marks_c27_transient_faulted_read_test` | PASSED | 2511 | 2.426 | 0.08 | two_holders=false skipped=false lost=false harm=false |
| `lastseqfault_marks_c27_transient_planted_no_gate_test` | PASSED | 2489 | 2.368 | 0.12 | two_holders=false skipped=false lost=false harm=false |
| `lastseqfault_marks_c7_every_copy_after_reads_envoy_test` | PASSED | 2479 | 2.348 | 0.13 | two_holders=false skipped=false lost=false harm=false |
| `lastseqfault_marks_c7_every_copy_after_reads_planted_success_test` | PASSED | 5650 | 5.5649999999999995 | 0.09 | two_holders=false skipped=false lost=true harm=true |
| `lastseqfault_marks_c7_every_copy_before_reads_envoy_test` | PASSED | 2461 | 2.376 | 0.08 | two_holders=false skipped=false lost=false harm=false |
| `lastseqfault_marks_c7_every_copy_before_reads_planted_success_test` | PASSED | 6844 | 6.759 | 0.08 | two_holders=false skipped=false lost=true harm=true |
| `lastseqfault_marks_c7_leader_copy_after_reads_envoy_test` | PASSED | 2624 | 2.54 | 0.08 | two_holders=false skipped=false lost=false harm=false |
| `lastseqfault_marks_c7_leader_copy_after_reads_planted_success_test` | PASSED | 2675 | 2.545 | 0.13 | two_holders=false skipped=false lost=true harm=true |
| `lastseqfault_marks_c7_leader_copy_before_reads_envoy_test` | PASSED | 2517 | 2.428 | 0.09 | two_holders=false skipped=false lost=false harm=false |
| `lastseqfault_marks_c7_leader_copy_before_reads_planted_success_test` | PASSED | 2487 | 2.375 | 0.11 | two_holders=false skipped=false lost=true harm=true |
| `lastseqfault_marks_c7_transient_envoy_test` | PASSED | 2596 | 2.505 | 0.09 | two_holders=false skipped=false lost=false harm=false |
| `lastseqfault_marks_c7_transient_faulted_read_test` | PASSED | 2565 | 2.435 | 0.13 | two_holders=false skipped=false lost=false harm=false |
| `lastseqfault_marks_c7_transient_planted_no_gate_test` | PASSED | 2499 | 2.363 | 0.14 | two_holders=false skipped=false lost=true harm=true |
| `lastseqfault_marks_census_test` | PASSED | 126 | 0.028 | 0.10 |  |

### What the slices showed (run `20261225T043146Z-1ec490976be8-2ac4`)

- Envoy's code: all 80 `envoy` slices (16 rows × the 4 lasting trials and the transient) and all 16 `faulted-read` slices pass with no harm (`harm=false` in every outcome).
- Planted controls: 79 of the 80 planted slices (4 `planted-success` and 1 `planted-no-gate` per row) show harm `lost` ("told its write landed, and no member holds it"), so each control's harm is seen under the harness's own name. Examples: C14 transient planted-no-gate: A and B both answered `success`, every member holds only B's value at seq 13, `lost_why` "told its write landed, and no member holds it: lastseqfault-owner-a"; C7 transient planted-no-gate (the resend sent with no guard read): both `success`, every member holds only B's record, A's create lost; C14 leader-copy after-reads planted-success: B's refusal ("holds a value at sequence 7") read as success, B lost.
- The one planted slice without harm is `c27_transient_planted_no_gate`, which the case expects (`Expect` gives `None`: the transient fault fails only the check, so the planted hook's `LastBySubject` read finds A's record and its write is the compare-and-set at that revision). Its outcome: B "retire reports not done: the put answered store.Refused{Reason:store.Reason{Code:10071, Description:"wrong last sequence: 0"}}", every member holds A's record alone, no harm.
- C7 and C12 run the create's resend after a timed-out first put on every slice (`Marks.Write` with the first record put's answer dropped, then `Marks.PutRecordAgain` at 0 through the guard); their planted-no-gate slice sends that resend with no guard read and shows `lost`.
- Census: `lastseqfault_marks_census_test` passes: each of the 16 cases' 11 trials is held by exactly one slice target.

### Times for the handoff note

- forced-order's setup (Bazel attempt time less the binary's `ok` time): 0.08–0.18 s per slice (0.10 s for the census). The binaries are built once by `lastseqfault_marks_binaries` in its own cached action, outside each slice's time.
- Each slice's binary time: in the table above; all but one 2.3–7.3 s; the longest, `c27_every_copy_before_reads_planted_success`, 23.98 s binary / 24.07 s Bazel (the planted hook's put at 0 waits its 5 s `faultPlantedWait` while every copy is unreadable, and the clear restarts the members whose JetStream turned off). These were measured with Bazel running up to 7 slices at once in a 7-CPU container. No slice needs the `outside` list.
- `-timeout`: main's macro passes `-timeout $${TEST_TIMEOUT}s` (60 s for a short target); go's alarm would come at 60 s, with `testwait.Margin()` 15 s before it. The longest slice ends at 24 s, 36 s before Bazel's 60 s cap. No slice target sets a timeout of its own, since the macro takes none.

### Compile-only and copy

9. Compile-only, run `20261225T044548Z-1ec490976be8-4b97` (log `compile-1.log`) at `1ec490976b`, the `--sh` bazelisk build on `build-nosandbox-spot` (the route's `--bazel` refuses a non-test target): `. .github/scripts/ci-tools.sh && ci_tools_fetch bazelisk "$RUNNER_TEMP/bazelisk" && chmod +x "$RUNNER_TEMP/bazelisk" && "$RUNNER_TEMP/bazelisk" build --config=ci //packages/envoy/scripts:lastseqfault_marks_binaries`: exit 0, "Target //packages/envoy/scripts:lastseqfault_marks_binaries up-to-date", "INFO: Build completed successfully, 2275 total actions", 221.8 s.
10. Copied into the shared workspace (last step): both BUILD files there were re-read just before and were still byte-equal to the merge's, then my commit's diff (`git diff 508552a629 ff27a6e7c6` on the three files, `/legion/scratch/tmp/mmfaults2.Dt0L/mine.patch`) was applied with `patch -p1`: `packages/envoy/internal/fanout/store/lastseqfault_marks_test.go` (new, byte-equal to the worktree's), `packages/envoy/internal/fanout/store/BUILD.bazel` (only my 8 lines: the `odatrace` build_tags line, the src, the visibility with its comment, deps `bus/bustest`, `lastseqfault`, `lastseqfault/asks`), `packages/envoy/scripts/BUILD.bazel` (byte-equal to the worktree's: `lastseqfault_marks_binaries`, `lastseqfault_tests(name = "lastseqfault_marks", …)`, `lastseqfault_marks_go_srcs`). No jj or git write in the shared workspace.

### Commits and runs that passed

- Branch `scratch/INFRA-9512-faults` head `1ec490976be884712a78c99c4078272f0f8e327e` (pushed): `ff27a6e7c6` my three files; under it `508552a629` (the shared tree's `internal/fanout` as copied at about 03:50Z, scratch only) and over it `1ec490976b` (Gazelle's BUILD lines for that copy, scratch only). Neither scratch commit goes to the branch.
- Gazelle: `20261225T040737Z-ff27a6e7c622-a8c4` (exit 0; also built the binaries).
- Compile-only: `20261225T044548Z-1ec490976be8-4b97` (exit 0).
- One C14 slice: `20261225T042104Z-1ec490976be8-5cc1` (1/1 pass).
- Every slice and the census: `20261225T043146Z-1ec490976be8-2ac4` (177/177 pass).

### Departures and open points

- Targets: main's `lastseqfault_tests` slices (one target per trial, 176, plus the census) in place of the block's 16 `lastseqfault_marks_c<row>_test` parts in #11358's form, by the architect's decision. So the check row's label `//packages/envoy/scripts:lastseqfault_marks_c<row>_test` no longer exists: the row's targets are `lastseqfault_marks_c<row>_<fault>_<placement>_<variant>_test` (e.g. `lastseqfault_marks_c14_leader_copy_before_reads_envoy_test`). The rows-mm-faults check row needs that label form.
- No `deadline` attribute and no slice-specific `-timeout` (the macro sets both; see Times). No `outside` list: no trial needs one, and `lastseqfault-outside.sh` runs `./internal/lastseqfault/` only.
- Gazelle and compile-only forms: `bazel` is not on the route's `--sh` image and `fetch-ci-tool.sh` is not in the merged tree; the working form fetches bazelisk with `.github/scripts/ci-tools.sh`'s `ci_tools_fetch` (above).
- C27: `scan/marks_moveback.go`'s `RetireEnd` is no longer a stub in the shared tree (its job reads through `readMark` → `store.Marks.Record` and writes through `writeEnded` → `marksLoop.put` → `store.Marks.Write`, `RecordLast` the read revision, 0 where absent). The case keeps calling those same store functions with the hook's decision (found → compare-and-set at the revision; absent → the view at 0 through the guard); it cannot call the unexported hook from package `store`'s tests.
- C20 faults `answered.<owner>.<sid>` only (a case has one subject); the `.op` key is written by the same `WriteOwnKey` call.
- Not in my scope, for the caller: `packages/envoy/scripts/README.md` (around line 1124) names the `lastseqfault_tests` targets of `./internal/lastseqfault/` and `./cmd/listener/` only; a sentence for `lastseqfault_marks_<case>_<trial>_test` of `./internal/fanout/store/` belongs there (mm-docs or the caller).
- The slice runs exercise the shared tree's fan-out code as copied at about 03:50Z; later edits there are not covered by these runs. The scratch BUILD lines Gazelle wrote for other workers' files (`1ec490976b`) are not copied: the caller's own Gazelle run writes them.
- The longest slice (`c27_every_copy_before_reads_planted_success`, 24.1 s with 7 slices at once) is under the 25 s rule and the 35 s bound, with little room under the first.

## Second worker, round 2: the 24 s slice (architect via Main: every in-target slice under about 18 s)

Where `c27_every_copy_before_reads_planted_success`'s 24 s go (run `20261225T043146Z-1ec490976be8-2ac4`, its test.log and outcome):
- It is the only one of the 176 trials in which nats-server turned JetStream off: its outcome's outage reads "n1 turned JetStream off", "n2 turned JetStream off", "n3 turned JetStream off"; every other every-copy slice has none (a scan of all 32 every-copy outcomes).
- Cause: C27's planted hook (the block's control: a write at 0 after a not-found read alone) sends its put at expectation 0 unguarded, so the put reaches the leader's expected-last-subject-sequence check, which under every-copy cannot open the block on any member (`lastseq.check on n1 (block 1): … permission denied`), and each member turns JetStream off. The put gets no answer; the test waits its own `faultPlantedWait` (5 s) and reads that as Unknown, which the planted-success control reads as success.
- Timeline: the trial starts at about 04:41:37 (end 04:42:01 less 23.96 s); both pinned connections drop at 04:41:44 (+7 s: about 2.5 s of servers, stores and A's write, then the 5 s wait), when the harness's `clear` restarts the three members whose JetStream is off; it then waits about 17 s (`Cluster.AwaitReady`, `AwaitSettledStream`, `AwaitStreamStored`, then the reads) until the trial's cleanup at 04:42:01.
- So about 5 s of the 24 s is the test's own wait and about 17 s is INFRA-7052's harness recovering a cluster whose three members all turned JetStream off: the wait the trial needs once its control has done its harm (B's put lands on recovery and replaces A's record, harm `lost`). Cutting the test's 5 s would still leave about 19 s, over the 18 s bound, and the planted put has to reach the check to show the control's harm. This is the case main's README gives for its own outside trials ("wait out … the restart of each member whose JetStream the fault turned off").

Change: the trial goes to the macro's outside runner.
- `scripts/BUILD.bazel`: `outside = ["TestLastSeqFaultC27/every-copy/before-reads/planted-success"]` in `lastseqfault_marks`, so the macro makes no target for it (175 slice targets now).
- `scripts/lastseqfault-outside.txt`: that line added, so the census counts it.
- `scripts/lastseqfault-outside.sh` (INFRA-7052's runner; outside my first three files, needed so the runner can run a trial that is not `./internal/lastseqfault/`'s): it builds the test binaries of `./internal/lastseqfault/` and `./internal/fanout/store/` in one `-build-only`, and runs each listed trial in the package whose test binary declares the trial's test (`-test.list "^<test>$"` on each binary, by the manifest `-build-only` writes). Without it, the script would die on the C27 line ("no TestLastSeqFaultC27 test in ./internal/lastseqfault/").
- No change to the test file.
- Commit `3b2e5f23c2` (the three script-directory files above, on `1ec490976b`), pushed (626 s).
- Censuses, run `20261225T051359Z-3b2e5f23c2c9-b0c1` (log `census-2.log`) at `3b2e5f23c2`: `--bazel` `lastseqfault_marks_census_test`, `lastseqfault_census_test` and `lastseqfault_listener_census_test` (the other two read the same outside list): "Executed 3 out of 3 tests: 3 tests pass" (0.1 s, 0.1 s, 0.2 s). So the outside line holds C27's trial, every other C27 trial is held by one slice, and main's two packages' censuses are unaffected.
- Outside run at `3b2e5f23c2` (`--sh`, `build-nosandbox-spot`, as uid 1000): `LASTSEQFAULT_REPORT=$RUNNER_TEMP/lastseqfault-outside.jsonl packages/envoy/scripts/lastseqfault-outside.sh`, then the report's lines and ShellCheck 0.11.0 (the pinned row) over the script; log `outside-1.log`.
- Outside run, run `20261225T053600Z-3b2e5f23c2c9-38c8` (log `outside-1.log`): exit 0, "lastseqfault-outside.sh exit 0". The script built both packages and ran each listed trial in its own package: main's four role-claim trials in `./internal/lastseqfault/` (e.g. "--- PASS: TestLastSeqFaultTheRoleClaimBeforeLanding/every-copy/after-reads/planted-success (32.53s)") and "--- PASS: TestLastSeqFaultC27/every-copy/before-reads/planted-success (14.14s)", "ok github.com/sjawhar/envoy/internal/fanout/store 14.157s". Its report line: `{"row":"C27","fault":"every-copy","placement":"before-reads","variant":"planted-success","harm":true,"lost":true,"two_holders":false,"expected":"harm"}`, so the control's harm is still shown. ShellCheck 0.11.0 over `lastseqfault-outside.sh` (default severity, stricter than the repository's error-severity test): no finding, exit 0.
- The trial's new time: 14.1 s alone (outside, `--sh`, one trial at a time), against 24.0 s as an in-target slice with 7 slices running at once. In this run the members dropped the pinned connections at +7 s again (setup and the 5 s wait), and recovery took about 7 s, against about 17 s before: the recovery is raft elections after all three members restarted, with randomized timeouts and the machine's load, so it varies from run to run. Even the 14.1 s alone leaves little room under 18 s once CI's 1.6x applies (about 23 s), so the trial stays outside.
- Shared workspace updated (re-read just before: all three files were still as my first copy left them): `packages/envoy/scripts/BUILD.bazel` (the `outside` line), `packages/envoy/scripts/lastseqfault-outside.txt` (the C27 line), `packages/envoy/scripts/lastseqfault-outside.sh` (each trial in its package; mode 755 kept), each byte-equal to the worktree's at `3b2e5f23c2`, by `patch -p1` of `/legion/scratch/tmp/mmfaults2.Dt0L/outside.patch`.
- For the caller (outside my scope): `packages/envoy/scripts/README.md` line 1126 gives only the role claim's trials as outside ones; it now also needs C27's every-copy before-reads planted-success trial (its planted put turns JetStream off on all three members, and the trial waits out their restart: 14–24 s on the route), and line 1124's sentence on the targets needs `lastseqfault_marks_<case>_<trial>_test` of `./internal/fanout/store/`. The slice table above still lists `lastseqfault_marks_c27_every_copy_before_reads_planted_success_test` as run at `1ec490976b`; at `3b2e5f23c2` that target no longer exists (175 slice targets).
- The 175 remaining slice targets were not run again at `3b2e5f23c2`: that commit changes only the `outside` argument, the outside list (an input of the census alone) and the outside script, so no slice target's command or inputs changed; their passes and times are those of run `20261225T043146Z-1ec490976be8-2ac4`, the longest now 9.7 s (`c27_leader_copy_before_reads_planted_success`), under the 18 s bound.
