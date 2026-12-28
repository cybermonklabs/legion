# Re-review of #13379 at local candidate 85be758d2e4e70a21959f679d960d6629a376a79

Scope: delta `d2d45c82..85be758d` and the three open findings (F1 and F2 from `reviewer-13379.md`, N1 from `reviewer-budget-v2.md`). The head is local; nothing posted.

**Code verdict: APPROVE at 85be758d2e4e70a21959f679d960d6629a376a79.** N1 and F2 are fixed. F1 is not fixed: it is now a documented overcharge kept by Main's decision. I do not hold it blocking at this head, because it charges too much, never too little, is no worse than at `0a4601dd`, and the guide now states it. The approval does not cover the train or timing (section 5). I did the deep and structure review myself this round; I started no subagent.

## 1. What the delta changes

- `git diff d2d45c82 85be758d`: `patches/rules_go-case-cap.patch` and two guide lines. One commit, parent `d2d45c82`. Against `0a4601dd` the only changed files are the same two, so `wrapper.sh`, `bazel/casecap/check.go`, `slotwait` and the size-ratchet inputs are byte-identical to the head of my first review.
- Patch sha256 `8ce18671…1047`. Applied after `rules_go-action-memory.patch` to rules_go v0.65.0, its `casecap.go`, `casecap_test.go` and `test2json.go` are byte-identical (`cmp`) to `/work/.tmp/cap-stack.X6LKC1GY/budget-safe/go/tools/bzltestutil/`. I did not rerun the generator.
- Source (`/work/.tmp/rev13379-0a4601dd.hEbWuL/v3-src.diff`): the per-subtest `slotWait` deduction is removed (budget bound back to `0a4601dd`'s). `runningParent` becomes `certainParent`: a new subtest gets a parent only when exactly one legal prefix exists. Legal means the root until its body is proven returned, and every subtest in `clock.subtests` (running or paused) whose body is not proven returned. A CONT of a child with a known parent marks that parent's body returned. No comment lines added.

## 2. Findings

- **N1 (wait on a parent's handle after its body returned): fixed.** No deduction remains. G1 records 61 / 0 (own 61) and G2 70 / 9 (own 61), as at `0a4601dd`; `d2d45c82` gave 31.12 and 30.11 (`v3-probes.log`). The new rows "wait on parent handle while child runs" and "… while child queues and runs" fail on `d2d45c82`'s converter (31.12 and 30.11; `ctl-v2.log`).
- **F2 (name-collision parent guess): fixed.** R3 and R3r record own 100 (were 0); control R3c 100 (`v3-probes.log`). `TestCaseClockSiblingNameDoesNotImplyParent` (`a/b`, both orders) fails on the `0a4601dd` and `d2d45c82` converters with own 0; the `b` control passes on both (`ctl-green.log`, `ctl-v2.log`). Why the rule is sound: Go requires a `t.Run` call to return before the outer function returns, so the true parent is always a legal prefix. A unique legal prefix is therefore the parent, and an ambiguous case only withholds idle credit (an overcharge).
- **F1 (slot wait, then the child queues for a `-test.parallel` slot): not fixed; documented overcharge.** R1 71, R1b 31, R2 81, R12 71 at this head, the same as at `0a4601dd` (`v3-probes.log`). The row of the previous review's finding (the child runs at once) still records 101 / 100. Guide line 108 now states the limit. My earlier proposal (subtract the subtest's own wait that overlaps the credited wait, once a later RUN of a definitely owned child proves the wait ended before the body returned) does not prove that the wait began after Go reset the test's timer. `testing.(*T).Parallel` prints `=== CONT` and only then sets `t.start` (`/opt/go/src/testing/testing.go` lines 1962 to 1968). So a wait from another goroutine that started in that gap is not all inside Go's measured time, and the deduction is not exactly sound. Main's narrower rule stands.

## 3. Smaller findings (no new round)

- **S6 (note, withdrawn as a change request).** The rows "CONT does not prove the timer has reset" (71 to 71.25) and "nested waits retain later work when timing is ambiguous" (100 to 100.25) pin today's conservative charge as an exact window. Main's reason to keep them: with these frames the clock cannot tell an early timer reset from a later reset with more real work, and lowering the bounds to the fixture's visible child work would let these red controls accept `d2d45c82` again. That holds. A future exact fix would need new evidence in the frames and new assertions. No source change.
- S1 from my first report stands: `uncoveredCaseTime` in the wait loop of `elapsed()` is dead on the production path, and `TestCaseClockUnlocatedCleanup` pins it.
- S4 stands: `check.go` prints `seconds - wait` unrounded (`1.3129935910000001 s`).

## 4. Guard evidence (all in `/work/.tmp/rev13379-0a4601dd.hEbWuL`, Go 1.27.3, `GOTOOLCHAIN=local GOWORK=off GOTMPDIR=<scratch>/gotmp`)

- Whole `go test ./go/tools/bzltestutil` at this head: pass (`v3-suite.log`).
- This head's `casecap_test.go` against older converters. On `d2d45c82` (`ctl-v2.log`) nine subtests fail:
  - the four F1-shape rows (1.06, 1.06, 51.06, 1.12), because d2's deduction undercharges the ambiguous budget;
  - the nested row (70.06);
  - the two parent-handle rows (31.12, 30.11);
  - the two `a/b` sibling rows (0).
  On `0a4601dd` (`ctl-green.log`) only the two `a/b` sibling rows fail. So every new row fails at least one earlier converter, and the F2 rows fail both.
- Real route at this head. The read-only sparse checkout reported `legion=85be758d…`, so `wrapper.sh` and the checker are this head's; `caprunner` was built from this head's converter. Logs `n3-*.log`:
  - `TestWaitThenParallelChild` (1.2 s wait, then a parallel child) passes at a 1 s cap: `{"seconds":1.401354238,"wait":1.199616102}`.
  - `TestOwnWorkAfterAWait` with a 5 s wait and 61 s of work fails the default cap, exit 1: `took 66.064825491 s, 5.022204473 s of it waiting for a slot other tests share, 61.04262101799999 s of its own; cap 60 s (default)`.
  - With a 10 s wait and 55 s of work it passes, exit 0: `{"seconds":65.016923678,"wait":10.009752642}`.
- My probe rows (work before a wait, cleanup after a child, cleanup beside a waiting sibling, two waiting parents, `ForSlot` in cleanup, pre-pause wait, top-level wait with a queued child): unchanged from `0a4601dd`, each at or above the frames' own work (`v3-probes.log`).
- Size ratchet: inputs unchanged since `0a4601dd`, where the planted control ran (section 3 of `reviewer-13379.md`): a new `size = "medium"` target fails with `unlisted test budget (medium, moderate, -)`; with the refusal disabled the planted check fails (0 findings, 1 expected).
- Not rerun by me: the 213-case preserved-frame replay and its positive control, the parent's native parent-handle run (`budget-handle-safe.wmIQIf5g`), and the generator's two runs.

## 5. Train and timing (separate from the code verdict)

- `train-check.sh e34b3db9 45959420 85be758d` (private object directory): this head merges clean onto `e34b3db9`, tree `3236153a9bc56fce1f876832363aa5c936da1262`. A plain squash of #13417 followed by this head conflicts in `docs/testing/running-tests-with-bazel.md` and the patch; the explicit stacked form is clean with the same tree. So publish only after #13417 merges, merge main, keep this head's two files, and review that merge with `git show --remerge-diff`.
- The local `origin/main` ref now reads `1ea46dc5`; I simulated against `e34b3db9`, the main named in the brief.
- The timing request must be of main after #13417 merges plus this head, as the brief says. No timing exists for this head.

## 6. Ready-to-post Ratchet sentence

Post only once #13417 has merged, the final main merge is reviewed, and the remote head of #13379 is that exact commit. Measure it again if that head's converter, wrapper or checker differ from `85be758d`'s.
```
Ratchet: at 85be758d2e4e70a21959f679d960d6629a376a79 the size and case ratchets still refuse a new slow test: through this head's wrapper, converter and checker, a case with 61.043 s of its own work after a 5.022 s slot wait fails the default 60 s cap (`took 66.064825491 s, 5.022204473 s of it waiting for a slot other tests share, 61.04262101799999 s of its own; cap 60 s (default)`), while 55 s of work after a 10 s wait passes. Planted control: a new target `//packages/envoy/testwait/slotwait:slotwait_test` with `size = "medium"` fails `size_ratchet` with `unlisted test budget (medium, moderate, -)`, and an exception row for it fails with `exception added after the change base`; declared `small` it passes, and with the ratchet's unlisted-budget refusal disabled the planted check fails (0 findings, 1 expected).
```

## Writes

Only my scratch `/work/.tmp/rev13379-0a4601dd.hEbWuL` (new worktrees `v3`, `ctl-v2`, `ctl-green` copies, logs) and this report. No repository, remote or GitHub writes.
