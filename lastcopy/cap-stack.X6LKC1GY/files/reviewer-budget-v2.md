# Re-review of #13379 at local candidate d2d45c8222550faf3ca6d2a5194b5b7eaa8e9c14

Scope: the delta `0a4601dd..d2d45c82` and F1 of the previous verdict (`reviewer-13379.md`, kept unchanged apart from its own corrections). Nothing posted to GitHub; the head is local.

Code verdict: **CHANGES at d2d45c8222550faf3ca6d2a5194b5b7eaa8e9c14**.

## What the delta changes

- `git diff 0a4601dd d2d45c82`: `patches/rules_go-case-cap.patch` and three guide lines. Commit `d2d45c82` has one parent, `0a4601dd`.
- Patch sha256 `1d9040c6…4cfd`. Applied to rules_go v0.65.0 after `rules_go-action-memory.patch` in my scratch, its `casecap.go`, `casecap_test.go` and `test2json.go` are byte-identical (`cmp`) to `/work/.tmp/cap-stack.X6LKC1GY/budget-v2/go/tools/bzltestutil/`.
- Source delta (`/work/.tmp/rev13379-0a4601dd.hEbWuL/v2-src.diff`): `caseTest` gains `slotSince` and `slotWait`; `slot()` adds each subtest's own `ForSlot` time on the open count's 0 → 1 → 0 edges; `PAUSE` resets it; `addDescendant` subtracts it from the bound. New test `TestCaseClockSubtestBudgetExcludesProcessWait`, five rows. No comment lines added.

## F1 (previous verdict): fixed for waits in the subtest's body

- Controls, run by me (`suite-*.log` in my scratch): at `d2d45c82` the whole `go test ./go/tools/bzltestutil` passes. With the bound subtraction removed, exactly four new rows fail, charged 71, 31, 81 and 71 s. With the `PAUSE` reset removed, only the pause row fails (`charged 51.12 s after 0 s wait; want 76 to 76.25 s`).
- Test independence: each row's `wait` (100 or 0) and work (1, 51 or 76 s) come from its frame times. The 0.25 s tolerance does not copy `reportResolution` or `frameLatencyAllowance`. The pause row's 76 s is 25 s of pre-pause `ForSlot` (charged by the documented rule: a parent outside `ForSlot` counts as waiting only after a parallel child starts) plus 50 s of work and the child's 1 s. No expected value copies what the code declares.

## N1 (blocking, correctness, new in this delta): a wait outside Go's measured time removes real work

- **Go's semantics.** `testing.tRunner` (GOROOT `src/testing/testing.go` lines 2131 to 2152): `t.duration += since(t.start)` when the test function returns; then it waits for the parallel subtests; then it adds only the cleanup time. So the reported seconds leave out the time between the function's return and its cleanup.
- **The defect.** `slotWait` counts every `ForSlot` interval on the subtest's `t`, including one from a goroutine that runs while the subtest's parallel children run. That interval is not in Go's seconds, but `addDescendant` still subtracts it. The subtest's real body work then drops out of its budget.
- **Evidence** (fixed clock; rows in `/work/.tmp/rev13379-0a4601dd.hEbWuL/v2probe/zz_v2probe_test.go`; logs `v2probe-v2.log`, `v2probe-green.log`):

  | Row | true framed work | `d2d45c82` | `0a4601dd` |
  | --- | --- | --- | --- |
  | G1: `a` works 0 to 31 s; RUN/PAUSE/CONT `a/b` at 31 s; `WAIT TestOne/a` 31 to 61 s (goroutine); `a/b` PASS 30.00s; `a` PASS 31.00s | 61 | **31.12** | 61 |
  | G1c: G1 without the goroutine wait (control) | 61 | 61 | 61 |
  | G2: as G1, `a/b` queued 31 to 40 s, wait 31 to 70 s | 61 | **30.11** (39.11 / 9) | 61 |

  A case with 61 s of work passes the 60 s cap at this head and fails at `0a4601dd`. This is the direction the ratchet must never allow.
- **Fix direction.** Subtract only wait that Go counted: overlap of the subtest's wait intervals with its body (up to the last frame by which the body started a child, its RUN/PAUSE) and with its cleanup (after all its children ended). A wait between the last child start and the children's end must not reduce the bound. Add G1 and G2 as rows (expected own 61 s from the frames); both fail at `d2d45c82`.
- My own earlier prototype (`fix2`) had the same flaw.

## F2 (previous verdict): still open

`runningParent` is unchanged, so a subtest named `a/b` created by the root's `t` inside a running `a` still makes `a`'s work count as waiting (rows R3, R3r: own 0 for 100 s of work). Prototype fix in `/work/.tmp/deeprev13379.AVLGPo/rg-fix` (parent only once the prefix's own parent has released a child). F2 was added to `reviewer-13379.md` after my first message to you.

## Guide delta

`docs/testing/running-tests-with-bazel.md` lines 107 to 108 at this head. Line 107 restates the existing rule more exactly and is true. Line 108 ("Time already spent in `slotwait.ForSlot` does not make a parallel child's later wait for a `-test.parallel` slot count as work") is true for waits in the body; N1 is the opposite error, which the line does not claim. Line 106 stays false in F2's shape. One sentence per line.

## Not done (stopped at the request budget)

- No real-binary reproduction of N1 yet (a native fixture like G1: `a` sleeps 1.2 s, starts a parallel child sleeping 1.25 s, a goroutine calls `ForSlot(t_a, 1.0 s)` and `t.Cleanup` waits for it, cap 2 s).
- I did not read the parent's native queue evidence (`budget-queue.SZEnjDoi`) beyond listing it.
- No fresh deep-review or structure subagent for this delta.

Scratch: `/work/.tmp/rev13379-0a4601dd.hEbWuL` (worktrees `v2`, `v2-red`, `v2-noreset` added under `trees/base`).
