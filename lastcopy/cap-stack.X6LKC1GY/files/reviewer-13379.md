# Review of #13379 at local candidate 0a4601dd2ebbf89c69ef628c6d7b8b1f5104494f

Verdict for the current local tree: **CHANGES at 0a4601dd2ebbf89c69ef628c6d7b8b1f5104494f**.
Two blocking correctness findings stand, both in the converter's slot-wait clock:
- **F1** (section 3a, from this round): the previous round's finding is only half fixed. A slot wait in a parallel subtest still inflates that subtest's budget, so its parallel child's queue time for a `-test.parallel` slot is charged as own work, up to the length of the wait (a false failure; no exception row can rescue it).
- **F2** (section 3b, present since the previous head, found now): the name-based parent guess can take a sibling named `a/b` for `a`'s child, and then `a`'s real work is recorded as slot wait and not charged (a slow case can pass).

Both have prototyped, tested fixes (F1 needs the reset at `PAUSE` that the deep reviewer's prototype lacks). The deep review (`thermonuclear-deep-review`) independently reached CHANGES with F1 as its blocking finding. Smaller findings are in section 8.
The train decision (section 6) and the required build-cluster proof (section 7) are separate from the code verdict. The cluster request for tree `831e41eb` times this head; the fixes change the tree, and the timing that gates the train must be of the fixed head's tree.

Status: DONE_WITH_CONCERNS. Commits: none. Nothing posted to GitHub, against either head.

## 1. The proposed PR body, read alone first (`/work/.tmp/cap-stack.X6LKC1GY/body-13379.md`)

- **What failed.** The body never names a failure on `main` that this change fixes: "Slot contention made some cases appear much slower than the work they did" cites no case, run or number. The only failure it quantifies is the previous head's own defect (101 s total, 0.06 s wait). Add the run or case that hit the cap because of a Dispatch process-slot wait, or say that none has been observed yet and that the change prevents a false failure.
- **What changed.** Clear: frames from `slotwait.ForSlot`, the converter's wait record, the checker's `seconds - wait`, the refusals. Two statements are inaccurate:
  - "The converter subtracts a wait only when ..." — the converter records the wait; the checker (`bazel/casecap/check.go`, `readGo` and `observe`) subtracts it.
  - "#13417's clock for the Go scheduler's own parallel slots" — the Go scheduler runs goroutines; these are the `go test -test.parallel` slots, which is the guide's own term.
- **Evidence that supports it.** The 101 s / 0.06 s to 101 s / 100 s row, the native nested case, and the two-run clock fixture are all real and I reproduced them (section 3). "Proven by" gives no command for any claim. "Two independent runs generated identical bytes" names neither the generator nor the digest (`65fcf4fa…ef31c`). "105 Python … tests" names no command.
- **Lines to cut.** "The [prior review](…) describes the defect." narrates history; the defect and its fix are already stated in "Change" and "Proven by".
- **Undefined terms.** "the Dispatch multiprocess test" (the pool is in every Dispatch command test binary, set up in `main_test.go` `TestMain`; `//packages/envoy/cmd/dispatch:dispatch_multiprocess_test` is one target), "a pool of eight processes" (at most `testlimits.MaxProcessesAtOnce` = 8, lower when the connection budget is short: `storetest.RunProcesses(testlimits.MaxProcessesAtOnce, testlimits.FewestProcesses, …)`), "observed time", "wait and wake frames" (say `\x16=== WAIT  <test>` / `\x16=== WAKE  <test>`), "the native nested case" (the reviewer's out-of-tree probe `TestWaitThenParallelChild`), "the two-run clock fixture" (`bazel/go/testdata/wrapped/case-cap-clock.test.sh`), "the framed stream checker" (`bazel/go/testdata/wrapped/case-cap-check.sh`, which reads only case names), "the race-memory reader" (`bazel/tools/race_memory.py` `framed_event`) and "the pinned Go-leg readers" (the census search finds none under `.github` or `tools`).
- **Not proven.** "The whole-target timeout still bounds it" is true but gives no figure. As the #13417 correction does, give it: 60 s for a new small target, 300 s for the 873 medium/moderate targets (`dispatch_multiprocess_test` is one: `timeout = "moderate"`, `deadline = 300`) and 900 s for the 303 medium/long targets (plan v45).

## 2. What this round changed

- Commit graph: `0a4601dd` = merge of old head `31010bc9` (parent 1) and #13417's resolved head `45959420` (parent 2). `45959420` merges main `39ea9d36` into `3d98dc47`. `39ea9d36` is an ancestor of current main `e34b3db9`.
- `git show --remerge-diff 0a4601dd` touches one file, `patches/rules_go-case-cap.patch`: the three index-line conflicts take #13417's short-index form, and the source gains the fix and its row. Every other file is as git merged it.
- At source level (each commit's patch applied to the BCR archive of rules_go v0.65.0, sha256 `d4a6e93d…f0e5` = `sha256-1KbpPcY5…`, after `rules_go-action-memory.patch`): `45959420` and `3d98dc47` give the same tree (`69f8b959`), so #13417's main merge changed no converter source. `31010bc9` → `0a4601dd` differs only by the fix in `caseClock.total()` (three lines: each wait span is added to the observed spans before `elapsed()`) and the new row "parallel subtest waits, then runs a parallel child". This is the prototype `/work/infra9347/reviews/rev13379-31010bc9/fix-prototype.diff` exactly.
- The PR's net change against #13417 (`git diff 45959420 0a4601dd`) equals its net change at the previous head (`git diff 3d98dc47 31010bc9`) in every file except the patch, apart from one hunk offset in `packages/envoy/cmd/dispatch/BUILD.bazel` (`@@ -635` → `@@ -637`).
- The checked-in patch (sha256 `65fcf4fa…ef31c`) is byte-identical to the generator's two outputs `dispatch.patch` and `dispatch.repeat.patch` (`/work/.tmp/cap-dispatch.HLROZbl7/generate-dispatch.sh`), and applies with `patch -p1` after `rules_go-action-memory.patch`.

## 3. Correctness of the fix

**The row that the previous round named is fixed.** In a copy of the patched sources:
- With the fix, `go test ./go/tools/bzltestutil` passes, all 21 rows of `TestCaseClockLessSlotWaits` included.
- With the three lines removed, only the new row fails: `got … "seconds":101,"wait":0.06 …, want … "seconds":101,"wait":100`.
- On the real route (this head's `bazel/go/wrapper.sh`, a `caprunner` built from the patched converter, this head's checker, 1 s cap), `TestWaitThenParallelChild` passes: `{"seconds":1.40096054,"wait":1.198874952}`. With the three lines removed it fails: `took 1.401195706 s, 0.059707391 s of it waiting …, 1.3414883149999999 s of its own; cap 1 s`.

**Can overlapping known work or uncertain cleanup be subtracted by this round's fix?** No: the three added lines subtract no framed work. They still leave one overcharge (F1, section 3a). Separately, the PR's parent guess can record work as waiting when names collide (F2, section 3b); that is not from this round. Reasoning, then evidence.
- A wait span is recorded only while `allWaiting()` holds: every running test of the case is inside `ForSlot`, or is a test whose function has returned (`released` child) above such a test. A parent's cleanup runs only after all its subtests end, so it cannot overlap a wait of its own descendant. A sibling with open count 0 that is not idle above a waiter ends the span. This holds only when the guessed parent is the real one; F2 is where it is not.
- Wait spans are disjoint by construction (`updateWait` closes one before opening the next), and `mergeCaseSpans` counts each instant once, so no time is subtracted twice.
- Let K be the observed spans, W the wait spans and B the budget spans. Before the fix, own time was |K \ W| + Σ min(limit, |b \ K|). After it, own time is |K \ W| + Σ min(limit, |b \ (K ∪ W)|). Without budgets the two are equal. With budgets, the fix removes only wait time from the `addDescendant` budget estimate, and the reported `seconds` grows by the uncovered wait time, which the checker subtracts again. So own time drops only by time in W, in which no framed test works.
- #13417's union is unaffected: the fix never adds time outside W to K. The #13417 union probe (`TestCase`, four 50 ms parallel leaves behind four 1 s neighbours, `-test.parallel 2`, real wrapper, 1 s cap) records `"seconds":0.161081874` and passes, as at `31010bc9` (0.160 s).

Probe rows (a scratch test with the existing `step` harness; true own time from the frames):

| Row | Record at `0a4601dd` | own | true own | without the fix |
| --- | --- | --- | --- | --- |
| work 50 s, then wait 50 s, then a parallel child 1 s | 101 / 50 | 51 | 51 | 101 / – (own 101) |
| wait 100 s, child 1 s, then parent cleanup 60 s | 161 / 100 | 61 | 61 | 161 / 0.06 |
| parent cleanup 61 s while a sibling waits | 71 / 10 | 61 | 61 | 71 / 10 |
| two waiting parents; one child works 61 s, the other 1 s | 151 / 89 | 62 | 62 | 151 / 0.06 |
| `ForSlot` in a parallel parent's cleanup after its child worked 61 s | 161 / 100 | 61 | 61 | 161 / – |
| sequential parent of a waiting parallel child | 100 / – | 100 | 0 (charged, as the guide says) | 100 / – |

Control for the probe: with a planted fault in a scratch copy that records waits beside working tests (`allWaiting` without its `idleAbove` check), the probe reports own 0 against 61 and own 1 against 62, and the repository's own `TestCaseClockLessSlotWaits` fails four rows (`sequential subtest`, `subtest run from a goroutine …`, `sibling named a/b`, `sibling works`). The probe could see an undercount and saw none at this head.

**The case ratchet still refuses a slow case.** Real route, default cap, this head: `TestOwnWorkAfterAWait` with a 5 s `ForSlot` wait and 61 s of work fails, exit 1: `took 66.065121628 s, 5.033885452 s of it waiting for a slot other tests share, 61.031236176 s of its own; cap 60 s (default)`. With a 10 s wait and 55 s of work it passes, exit 0: `{"seconds":65.070063935,"wait":10.011804625}`.

**Guide sentences.** The two sentences this PR adds and the one it changes in `docs/testing/running-tests-with-bazel.md` (lines 106 to 108 at this head) hold for the rows the previous round named. Line 106 ("the check subtracts the measured time in which every running test of the case was waiting in `slotwait.ForSlot`") is false in F1's shape (the wait returns as charged queue time) and in F2's shape (a working test is counted as waiting). One sentence per line.

## 3a. F1 (blocking, correctness): a slot wait still inflates a parallel subtest's budget

- **What happens.** In `addDescendant` (patched `casecap.go` lines 152 to 163), a parallel subtest with parallel descendants gets a budget whose limit is Go's reported seconds for it, plus allowances. Go's figure includes the time the subtest spent in `slotwait.ForSlot`. After the fix that same time is also in the observed spans and is subtracted as wait. So the wait is used twice: subtracted once, and still spendable from the budget on any other idle time in the subtest's span. When the subtest's parallel child then queues for a `-test.parallel` slot, that queue time is charged as the case's own work, up to the length of the wait.
- **Evidence** (fixed-clock converter rows, the deep reviewer's `/work/.tmp/deeprev13379.AVLGPo/zz_adversarial_test.go`, rerun by me in `probe` and `red`; logs `adv-probe.log`, `adv-red.log`):

  | Row | true own | at `0a4601dd` | at `31010bc9` (fix removed) |
  | --- | --- | --- | --- |
  | R1: `a` waits 0 to 100 s, child queued 100 to 170 s, child works 1 s | 1 | 171 / 100, own **71** | 101.12 / 0.06, own 101.06 |
  | R1c: R1 without the slot wait (control) | 1 | 1.12 / –, own 1.12 | 1.12 |
  | R1b: child queued 30 s | 1 | 131 / 100, own **31** | own 101.06 |
  | R2: child queued 30 s, then `a`'s cleanup works 50 s | 51 | 181 / 100, own **81** | own 151.06 |
  | R12: two such subtests | 1 | 171 / 100, own **71** | own 170.94 |

  R1c shows that #13417's clock excludes the same queue when there is no slot wait. So the slot wait is what makes the queue chargeable. With a queue of 60 s or more, a case of about 1 s of work fails the default 60 s cap, and the ratchet allows no exception row for it.

  Real route, one run each (this head's `wrapper.sh` and checker, `caprunner` from the patched converter, `-test.parallel 2`, cap 1 s; fixture `/work/.tmp/rev13379-0a4601dd.hEbWuL/f1-probe/f1_test.go`: `TestQueuedAfterSlotWait/holder` waits 1.2 s in `ForSlot`, then its parallel child sleeps 50 ms after queueing behind `TestHog`'s two 3 s parallel subtests). At this head it fails, exit 1: `took 2.516465338 s, 1.203471747 s of it waiting for a slot other tests share, 1.3129935910000001 s of its own; cap 1 s`. With the prototype below it passes, exit 0: `{"seconds":1.312969657,"wait":1.203530971}`, own 0.109 s. Logs `f1-green.log`, `f1-fix2.log`.
- **Class and cause.** Same class as the previous finding: a Dispatch slot wait counted as own work through the parallel-descendant budget. The fix removed the wait from the budget's uncovered region but not from the budget's limit.
- **Fix, prototyped and checked** (`/work/.tmp/rev13379-0a4601dd.hEbWuL/fix2-budget-limit.diff`, applied in the scratch tree `fix2`): add the test's own slot-wait time to `caseTest` (accumulated in `slot()` when its open count goes 0 → 1 → 0, reset at `PAUSE` because `beforePause` already removes pre-pause time), and subtract it from Go's seconds when `addDescendant` computes the bound. Results: R1 1.06, R1b 1.06, R2 51.06, R12 1.12; every other adversarial row unchanged; my probe rows still give exactly the frames' own work; the whole `go test ./go/tools/bzltestutil` passes, all existing rows included (`fix2.log`).
  - The reset at `PAUSE` is needed. The deep reviewer's prototype (`/work/.tmp/deeprev13379.AVLGPo/rg-fix`) has the same subtraction without it. On my row "wait before the parallel pause, work after CONT, then a parallel child" (`a` waits 10 s before `t.Parallel()`, works 5 s after `CONT`, child works 1 s) it records 11.11 where this head and `fix2` record 16.06 (`dr-fix.log`): the pre-pause wait is removed twice, once as `beforePause` and once as slot wait, so `a`'s 5 s of work after `CONT` drops out of its budget.
  - A top-level test needs no such change: its span is anchored at its start and its function time is contiguous. Row "top-level test waits, then its parallel child queues 70 s" records `101.06 / 100`, own 1.06, at this head and with `fix2` (`toplevel-probe.log`, `toplevel-fix2.log`).
- **Regression row to add.** R1 in `TestCaseClockLessSlotWaits`, asserting behaviour that does not copy the allowance constants: for example that own time (`seconds - wait`) equals own time of the same frames without the WAIT/WAKE pair (R1c), or that it is under the 60 s cap with a 70 s queue. It fails at this head (own 71) and passes with the fix. Do not write the expected record as `"seconds":101.06` (the deep reviewer's suggestion): its 0.06 is `reportResolution` plus `frameLatencyAllowance`, values the code declares. Also add the pre-pause row above, so the reset at `PAUSE` has a test that fails without it.
- **Scope today.** As for the previous finding, I found no Dispatch test of this shape today, so no current run fails. The fault is in the gate.
- **Also in the PR body.** "A parallel subtest that waits for a process and then starts a parallel child no longer gets charged for its wait" is false for R1: the wait is subtracted, but the same amount comes back as charged queue time.

## 3b. F2 (blocking, correctness): a working subtest can count as idle when a sibling's name extends its own

- **What happens.** Frames carry no parent, so `runningParent` (patched `casecap.go` lines 103 to 110) takes the nearest running test whose name prefixes the new one. When the root's `t` creates a subtest named `a/b` from inside a running subtest `a` (legal Go: such a `t.Run` must only return before the outer function does), the converter takes it for `a`'s child. Once both have continued, `idleAbove("TestOne/a")` is true while `a/b` waits, so `a`'s work is recorded as waiting.
- **Evidence.** Rows R3 and R3r (`adv-probe.log`): `{"seconds":100,"wait":100}`, own 0, while `a` worked 100 s; control R3c, the sibling named `b`, records own 100. The deep reviewer's real binary (`TestCollide`, R3r order, `-test.parallel=4`) records `{"seconds":1.201,"wait":1.2}` for 1.2 s of work. The same at `31010bc9`, so not from this round, but it is this PR's code (`runningParent`, `idleAbove` and `released` are absent from #13417's source) and it hides work from the cap, the direction the ratchet must never allow.
- **Fix, prototyped by the deep reviewer** (in `rg-fix`, same file as above): take a running prefix as the parent only once that prefix's own parent has released a child (an `opened` set filled at `CONT`); otherwise record no parent, so no idle credit. I copied its tree to `dr-fix` and ran the whole package with my probe rows and its adversarial rows: all pass (`dr-fix.log`); R3, R3r and R3c record own 100, 100 and 100; R1 records 1.06; every probe row gives the frames' own work except the pre-pause row named in F1 (11.11). Add R3 as a row whose expected own time (100 s) comes from its frames.

## 4. Tests that this PR adds, changes, moves or restores: do expected values copy what code declares?

None does. Each expected value derives from the test's own inputs:
- New converter row (patch line 946 to 950): 101 s and 100 s are the frame timestamps (WAIT 0, WAKE 100 000 ms, child until 101 000 ms).
- `bazel/casecap/check_test.go` lines 22 to 29: exit codes and the figures in the messages are the inputs (111 − 50 = 61 over a 60 s cap; 103/104 and −100 refused). The fixed wording "waiting for a slot other tests share" is the operator message the guide promises; the rows do not only read it back.
- `bazel/go/testdata/wrapped/case-cap-clock.test.sh`: the 1 s / 2 s caps against the fixture's 1.2 s and 0.5 s sleeps; the record regex `"seconds":1\.[0-9]+,"wait":1\.` follows from the 1.2 s sleep.
- `TestCaseClockUnlocatedCleanup` (changed by this PR at `31010bc9`): its `wait != 2*time.Second` is the overlap of the inputs (wait 35 to 87 s against spans 40 to 41 s and 86 to 87 s). It is derived, not copied, but after the fix it tests a state that production no longer builds: smaller finding S1.

## 5. Policy and coverage

- Against main parent `39ea9d36`, no `*.tsv`, `bazel/casecap/fragments`, exception list, `.bazelrc` or `.github` file changes. Control: the same pathspec over `31010bc9..0a4601dd` lists 8 such files (main's own changes).
- No `size`, `timeout`, `deadline`, `shard_count` or `case_caps` attribute changes in any `BUILD.bazel` or `.bzl` file (`git diff 39ea9d36 0a4601dd -- '*BUILD.bazel' '*.bzl'`, whose `+`/`-` lines are only `deps`).
- No test is removed. Against #13417's source, the converter tests lose only the old two-line body of `TestCaseClockUnlocatedCleanup`, which this PR rewrote; the round adds one row.
- No new comment line in the round; the PR's added Go and shell lines add no comment. `gofmt -l` is clean for the five changed repository Go files and the three patched rules_go files.

## 6. Train decision (separate from the code verdict)

`/work/.tmp/cap-stack.X6LKC1GY/train-check.sh e34b3db9 45959420 0a4601dd`, run with a private object directory (`GIT_OBJECT_DIRECTORY` in my scratch, the canonical store as alternate):
- #13417 at `45959420` merges clean onto main: tree `21b3786b`.
- This head merges clean onto main: tree `831e41eb3bfc8fc40b480a0f8998b6f495b4e4fc`.
- The plain sequential squash form (synthetic squash of #13417's tree onto main, then `git merge-tree` of this head) exits 1 with conflicts in `docs/testing/running-tests-with-bazel.md` and `patches/rules_go-case-cap.patch`.
- The explicit stacked form (`--merge-base=45959420`) exits 0 with the same tree `831e41eb`.
- The plain conflict resolves to this head's side of both files: those two blobs in `831e41eb` are the same as at `0a4601dd` (`6bd0b3a2…`, `06f2f1c7…`), and the conflicted tree differs from `831e41eb` in those two files only.

Decision: the plain form is decisive, so publish #13379 only after #13417 merges. Then merge main into this branch, take this head's version of both conflicted files, and review that merge with `git show --remerge-diff`; if main has not moved further, the tree is `831e41eb`. A conflict that a stacked pull request makes on a squash merge cannot be removed by any change to this head.

## 7. Required build-cluster proof (separate from the code verdict)

The generated clock code changed beyond the merge (the three-line fix), so a timing trial is required. The request `/work/infra9347/phase3/cap-stack-slot-wait-union-runs.md` times tree `831e41eb` with overlay `dispatch-cluster.patch` (sha256 `1993533f…9f3c`). I checked its input: `git apply --cached` of the overlay onto `e34b3db9` in a private index writes tree `831e41eb3bfc8fc40b480a0f8998b6f495b4e4fc`. No cluster result exists yet. That tree carries F1. The F1 fix changes the converter again, so the timing that gates the train must be of the fixed head's merged tree; a result for `831e41eb` shows only whether this head's Dispatch shards meet a slot wait at all.

## 8. Deep review, structure audit and smaller findings

- Structure audit (`thermonuclear-code-quality`, scratch `/work/.tmp/quality13379.ajnTQj`): no dependency-boundary or misplaced-responsibility finding. It labelled one item blocking; by kind it is smaller (S2).
- Deep review (`thermonuclear-deep-review`, scratch `/work/.tmp/deeprev13379.AVLGPo`): `Verdict: CHANGES at 0a4601dd`. Its finding 1 is F1, with a real-binary replay (`live/probe_test.go`, `-test.parallel=2`: this head own 1.361 s, the same as at `31010bc9`; its prototype 0.16 s). Its finding 2 (minor correctness) is F2, which I hold blocking because it hides work. Its finding 3 is S1, confirmed by its control: summing the wait spans in `elapsed()` fails only `TestCaseClockUnlocatedCleanup` (`wait 52s`). Its finding 4 is S4. On expected values (its Q3) it agrees with section 4. On security (its Q4): forged `WAIT`/`WAKE` frames give nothing that forged `PAUSE`/`CONT` frames do not already give on main, and `NaN`, `1e999`, text, objects, booleans and a footer `wait` are malformed (exit 2); negative or larger-than-seconds waits are refused; `null` reads as absent and is charged in full.

Smaller findings (they do not block alone; the F1/F2 fix round is the natural place for all of them):
- **S1. The fix leaves dead code and a test of an unreachable state.** `total()` now adds every wait span to the observed spans, so in `elapsed()` (patched `casecap.go` line 201, patch line 309) `uncoveredCaseTime(known, span)` is always 0 on the only production path. `TestCaseClockUnlocatedCleanup` (patched `casecap_test.go` lines 220 to 227) builds a clock with a wait outside the observed spans and expects 2 s of wait, the old covered-part semantics the previous finding rejected. Remedy, and the strongest alternative to this fix: sum the disjoint wait durations where `total()` adds them, drop the coverage subtraction for waits, and restore #13417's form of `TestCaseClockUnlocatedCleanup` (no `waits`). The new converter row then covers the production path alone. Results are the same; one concept less. F1's fix changes the patch anyway, so this costs no extra timing run.
- **S2. Per-case slot-wait state.** `patches/rules_go-case-cap.patch:383` makes three maps for every Go case, also for cases that never emit a wait frame, and `PAUSE` records a paused test both by deleting it from `running` and by `test.paused`. Code from `31010bc9`, not this round; a small allocation per case. Smaller.
- **S3. PR body** (section 1): name a concrete failure or say none is observed, fix the two inaccurate statements, give commands for each "Proven by" claim, cut the history line, define or replace the listed terms, and give the timeout figures in "Not proven".
- **S4. Float noise in the refusal message.** `bazel/casecap/check.go` prints `seconds - wait` with `FormatFloat(-1)`; this review's own real-route run printed `1.3129935910000001 s of its own`, and the deep reviewer saw `61.120000000000005 s`. Round both figures (for example to 1 ms) before printing.
- **S5. Wait frames leave no trace in the test output.** `test2json.go` (patch line 1028, `if framed && c.caseCap.slot(trim) { return }`) drops each `WAIT`/`WAKE` line from the converted output, so a wait, real or forged, leaves no line in `test.log` or the JSON events, while a forged `PAUSE`/`CONT` does. Passing the line through would keep an audit trail (deep reviewer's hardening note).

## 9. Ready-to-post GitHub comment

Do not post anything for `0a4601dd`. It is not #13379's head (the remote head is `31010bc96d683c8d563c4fd607051fa0ffd1dc0b`), and its verdict is CHANGES, so no approval text exists for it. Post only against a head that is #13379's current head, after a review of that head. The ratchet sentence below is evidence at `0a4601dd` only; F1 overcharges, so it can only make the case ratchet stricter, and the sentence must be measured again at the fixed head.

```
Ratchet: at 0a4601dd2ebbf89c69ef628c6d7b8b1f5104494f the size and case ratchets still refuse a new slow test: through this head's wrapper, converter and checker, a case with 61.031 s of its own work after a 5.034 s slot wait fails the default 60 s cap (`took 66.065121628 s, 5.033885452 s of it waiting for a slot other tests share, 61.031236176 s of its own; cap 60 s (default)`), while 55 s of work after a 10 s wait passes. Planted control: a new target `//packages/envoy/testwait/slotwait:slotwait_test` with `size = "medium"` fails `size_ratchet` with `unlisted test budget (medium, moderate, -)`, and an exception row for it fails with `exception added after the change base`; declared `small` it passes, and with the ratchet's unlisted-budget refusal disabled the planted check fails (0 findings, 1 expected).
```

## How I ran the checks

All work in my scratch `/work/.tmp/rev13379-0a4601dd.hEbWuL` (left in place). Go 1.27.3 with `GOTOOLCHAIN=local GOWORK=off GOTMPDIR=<scratch>/gotmp`, set per command; no Bazel; no CodeGraph.
- Patched rules_go source trees per commit: `trees/base` (tags `src-<sha8>`); worktrees `green` (this head), `red` (fix removed), `probe` (this head plus `probe_review_test.go`), `plant` (planted `allWaiting` fault).
- Converter: `go test -count=1 ./go/tools/bzltestutil/` in `green` (pass) and `red` (only the new row fails; `red-test.log`); probe logs `probe-probe.log`, `probe-red.log`, `probe-plant.log`, `suite-plant.log`.
- Checker: `GO111MODULE=off go test -count=1 -v .` in an archive of this head's `bazel/` (`tree/bazel/casecap`; the 20 rows of `TestGoCaseCap` and `TestBunCaseCap` pass; `checker-test.log`).
- Python: from `tree/bazel`, `python3 -m unittest size_ratchet_test planted_size_test casecap.graph_test casecap.seed_test` (92 tests, OK; `py-tests.log`); planted control at this head (`py-planted.log`) and against a disabled refusal in `tree-plant/bazel` (`py-plant-fault.log`, fails 0 != 1).
- Real route: `native.sh` (this head's `wrapper.sh` and checker from the read-only sparse checkout, `caprunner` from `green` or `red`, the previous reviewer's `gap_test.go`): `n-nested-green.log`, `n-nested-red.log`, `n-own61-green.log`, `n-wait65-green.log`; union probe in `native-union.tMPvpu`; F1 probe `native-f1.sh` with `f1-probe/f1_test.go`: `f1-green.log`, `f1-fix2.log`.
- F1 rows: the deep reviewer's `zz_adversarial_test.go` copied into `probe` and `red` (`adv-probe.log`, `adv-red.log`) and `fix2` (`fix2.log`).
- Train: `train-check.sh` and the overlay check with a private object directory (`objects/`) and index (`cluster.index`).
- Subagents: `thermonuclear-deep-review` and `thermonuclear-code-quality`, briefed with `subagent-context.md`.

## Writes outside my workspace

- `/work/.tmp/cap-stack.X6LKC1GY/reviewer-13379.md` (this report, the requested path).
- The two subagents wrote their own scratch: `/work/.tmp/quality13379.ajnTQj` and the deep reviewer's (named in section 8).
- Git: worktree registrations for `green`, `red`, `probe`, `plant`, `fix2`, `chain-e34b3db9`, `chain-0a4601dd` live in my scratch repository `trees/base/.git`, not in `/work/src/legion`. The merge-tree and overlay objects went to `<scratch>/objects`; nothing was written to `/work/src/legion/.git`.
- `GOCACHE` (the default user cache) received build artifacts.

## Not tested

- `casecap.bun_timeouts_test` (needs the pinned TypeScript); the PR's own `//bazel/go/testdata/wrapped:case_cap_clock_test` under Bazel; `//:gazelle_test`; any Bazel target. The cluster request covers these.
- The Dispatch command tests (`process_slots_test.go` and its callers) were neither built nor run; no Dispatch shard was observed to wait.
- CI: #13379's remote head is `31010bc9` and `CONFLICTING`; I read no checks.
