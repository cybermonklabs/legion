import Cores.Workflow.OwnPullChange
import Cores.Workflow.Progress

/-!
# LateCloseCleared: today a late close of a task's own pull request at its merge deletes the row and tells nobody

Before LEGION's ruling of 2026-12-19 05:29:34Z (INFRA-6532, `OwnPullChange`), `earlierRunChange` cleared any open row
whose close GitHub made before the run began (`workflow/pullrequest.go:1774-1809` on main e3ffe20c, the clear at
`:1790`), the own pull request of a task standing at its merge included. ProgressProof's `fact_mergeAtClosedPull`;
ClassifyB's `TestAMergeTaskWhoseOwnPullRequestClosesHasANextMove` (origin/infra-6532/classify-merge-at-closed-pull
c05e6cc7): its late subtest is red on #10082 0d2156a2 and main a2f6d822, M running at its merge, wait "", its merger's
row completed, #45 gone, nothing queued. The states here are that test's, by its names (LEGION-208, sjawhar/legion#45
of `m`, #44 of `x`).

- `earlierRunToday`, `handleToday`: the plant, today's `earlierRunChange` (no guard on the own row at its merge), in
  the same handlers (`OwnPullChange.handleWith`).
- `atRest`: `m` stands at its merge, the only step of its line, running with no wait; its merger's run of entry 1 open,
  its row completed at 200 (the merger's `handoff_complete`, before it merges); #45 open, `m`'s own.
- `lateClose`: GitHub closed #45 at 100, before the run's start at 150; #44 of `x` still open holds the close.
- `route_today`: the plant clears #45 and tells nobody; the close of the fact (guarantee 1's `Progress.closeFact`:
  `Settle`, `AgentAvailable`, no engine act) then changes nothing and no report is owed (M3's `Progress.ReportOwed`):
  the stall.
- `route`: the copy keeps #45 closed and tells the architect `pr-closed-others-open`, in Go's words, as the engine's
  timely close told ClassifyB's test; no task, row, run, open run or owed task changes, so no merger turn.
- `route_unmerged`, `route_read`: with no other open pull request, `pr-closed-unmerged` at once where no branch is to be
  read, else the branch read owed, whose end tells `pr-closed-unmerged`.
- `control_not_own`: a late close of `x`'s #44, which is not the own pull request of the task that merges, clears as
  today under both. `control_not_at_merge`: a late close of `m`'s own #45 while `m` still implements clears as today
  under both. `control_timely`: a timely close is the same under both, and tells.
- `refutes`, `refutes_kept`: the plant breaks `CloseRule` and `RowKept`.
-/

namespace Workflow.Faults.LateCloseCleared

open Workflow Workflow.OwnPullChange
open Workflow.Progress (ReportOwed closeFact)

/-! ## The plant: today's `earlierRunChange` -/

/-- `earlierRunChange` before LEGION's ruling: a row the record holds merged and a change of no known time are the
handler's; any other row whose change GitHub made before the run began is cleared, the own pull request of a task at
its merge included. -/
def earlierRunToday (s : State) (c : Change) : Bool :=
  s.pullRequest.state != PullRequestMerged && c.made != 0 && !changedInRun c

/-- Today's handlers. -/
def handleToday : State → Change → State × List Effect := handleWith earlierRunToday

/-! ## ClassifyB's state -/

def mergeStep : LineStep := { (default : LineStep) with phase := Merging, role := Merger, claim := "m" }

def implStep : LineStep := { (default : LineStep) with phase := Implementing, role := Implementer, claim := "i",
                                                       implements := true }

/-- `m` stands at its merge, the only step of its line, running with no wait. -/
def mergeTask : Task := { (default : Task) with id := "m", line := [mergeStep], «at» := 1, state := TaskRunning }

/-- `x` implements. -/
def xTask : Task := { (default : Task) with id := "x", line := [implStep], «at» := 1, state := TaskRunning }

def mergerRun : Run :=
  { (default : Run) with task := "m", place := 1, role := Merger, claim := "m", entry := 1, given := true,
                         phase := Merging }

def mergerOpenRun : OpenRun :=
  { (default : OpenRun) with generation := 3, task := "m", place := 1, role := Merger, claim := "m", entry := 1 }

def pr45 : PullRequest :=
  { (default : PullRequest) with state := PullRequestOpen, head := "h45", repo := "sjawhar/legion", number := 45,
                                 task := "m" }

/-- `m` at its merge, its merger's row completed at 200, #45 open. -/
def atRest : State :=
  { (default : State) with
    issue := "LEGION-208", generation := 3, owner := "LEGION-1/architect", tasks := [mergeTask, xTask],
    runningAgentsKnown := true, lastEffect := 2, pullRequest := pr45, runs := [mergerRun], openRuns := [mergerOpenRun],
    rows := [{ (default : Row) with task := "m", place := 1, role := Merger, completed := 200, commit := "h45" }] }

/-- GitHub closed #45 at 100, before the run's start at 150; the engine reads it the own pull request of the task that
merges; `x`'s #44 is still open and holds the close. -/
def lateClose : Change :=
  { (default : Change) with made := 100, head := "h45", ran := true, started := 150, own := true,
                            others := ["sjawhar/legion#44"], held := true }

/-- The same close made at 300, after the run's start. -/
def timelyClose : Change := { lateClose with made := 300 }

/-- The plant clears and the rule's case holds: #45 is `m`'s own pull request and `m` stands at its merge. -/
theorem case_holds : ownAtMerge atRest lateClose = true ∧ earlierRunToday atRest lateClose = true ∧
    earlierRun atRest lateClose = false := by
  refine ⟨?_, ?_, ?_⟩ <;> decide +kernel

/-! ## The routes -/

/-- **The stall, as the plant reaches it**: #45 cleared, nothing told; the close of the fact with no engine act changes
nothing, `m` runs at its merge with no wait and no report owed (`Progress.ReportOwed`, M3), and the record holds no
pull request. -/
theorem route_today :
    handleToday atRest lateClose = (cleared atRest, []) ∧
      closeFact step (cleared atRest) 300 [] [] = cleared atRest ∧ ¬ ReportOwed (cleared atRest) mergeTask ∧
      (cleared atRest).pullRequest.state = "" := by
  refine ⟨?_, ?_, ?_, ?_⟩ <;> decide +kernel

/-- **The route under the rule**: #45 kept, closed, and the architect told `pr-closed-others-open` in Go's words; the
tasks, rows, runs, open runs and owed tasks as they were. -/
theorem route :
    handle atRest lateClose =
        (closedState atRest lateClose, [othersOpen (closedState atRest lateClose) ["sjawhar/legion#44"]]) ∧
      (closedState atRest lateClose).pullRequest = { pr45 with state := PullRequestClosed } ∧
      (othersOpen (closedState atRest lateClose) ["sjawhar/legion#44"]).notice =
        { (default : Notice) with
          «to» := "LEGION-1/architect", kind := "pr-closed-others-open", role := Architect,
          why := "sjawhar/legion#45 of LEGION-208 was closed without a merge while its task \"m\" was in merging. These pull requests of LEGION-208 are still open: sjawhar/legion#44. So nothing of LEGION-208 moves, and a pull request left closed holds nothing of its close." } ∧
      (handle atRest lateClose).1.tasks = atRest.tasks ∧ (handle atRest lateClose).1.rows = atRest.rows ∧
      (handle atRest lateClose).1.runs = atRest.runs ∧ (handle atRest lateClose).1.openRuns = atRest.openRuns ∧
      (handle atRest lateClose).1.owed = atRest.owed := by
  refine ⟨?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_⟩ <;> decide +kernel

/-- With no other open pull request and no branch to read: `pr-closed-unmerged` at once, in Go's words. -/
def lateCloseAlone : Change := { lateClose with others := [], held := false }

theorem route_unmerged :
    handle atRest lateCloseAlone = (closedState atRest lateCloseAlone, [unmerged (closedState atRest lateCloseAlone)]) ∧
      (unmerged (closedState atRest lateCloseAlone)).notice =
        { (default : Notice) with
          «to» := "LEGION-1/architect", kind := "pr-closed-unmerged", role := Architect,
          why := "pull request sjawhar/legion#45 of LEGION-208 closed without merging while its task \"m\" was in merging" } ∧
      handleToday atRest lateCloseAlone = (cleared atRest, []) := by
  refine ⟨?_, ?_, ?_⟩ <;> decide +kernel

/-- With a branch to read: the branch read owed, and its end at generation 3 tells `pr-closed-unmerged`. -/
def lateCloseRead : Change := { lateCloseAlone with branches := true }

theorem route_read :
    handle atRest lateCloseRead = (closedState atRest lateCloseRead, [branchRead (closedState atRest lateCloseRead)]) ∧
      readDone (closedState atRest lateCloseRead) { generation := 3, others := [], held := false, judged := false } =
        (closedState atRest lateCloseRead, [unmerged (closedState atRest lateCloseRead)]) ∧
      handleToday atRest lateCloseRead = (cleared atRest, []) := by
  refine ⟨?_, ?_, ?_⟩ <;> decide +kernel

/-! ## The controls -/

/-- `x`'s #44 open, the state's pull request (an event of `x`). -/
def xPull : State :=
  { atRest with
    pullRequest := { (default : PullRequest) with state := PullRequestOpen, head := "h44", repo := "sjawhar/legion",
                                                  number := 44, task := "x" } }

/-- `m` still implements, its own #45 open. -/
def mImplementing : State :=
  { atRest with
    tasks := [{ mergeTask with line := [implStep, mergeStep] }, xTask], openRuns := [], runs := [], rows := [] }

/-- **Control, not the task's own**: a late close of `x`'s #44, not the own pull request of the task that merges, clears
as today under both. -/
theorem control_not_own :
    handleToday xPull { lateClose with own := false } = (cleared xPull, []) ∧
      handle xPull { lateClose with own := false } = (cleared xPull, []) := by
  refine ⟨?_, ?_⟩ <;> decide +kernel

/-- **Control, not at its merge**: a late close of `m`'s own #45 while `m` still implements clears as today under
both. -/
theorem control_not_at_merge :
    handleToday mImplementing lateClose = (cleared mImplementing, []) ∧
      handle mImplementing lateClose = (cleared mImplementing, []) := by
  refine ⟨?_, ?_⟩ <;> decide +kernel

/-- **Control, timely**: a close made after the run's start is the same under both: #45 closed, the architect told. -/
theorem control_timely :
    handleToday atRest timelyClose = handle atRest timelyClose ∧
      handle atRest timelyClose =
        (closedState atRest timelyClose, [othersOpen (closedState atRest timelyClose) ["sjawhar/legion#44"]]) := by
  refine ⟨?_, ?_⟩ <;> decide +kernel

/-- The control the fault entry names: each of the three. -/
theorem control :
    handleToday xPull { lateClose with own := false } = handle xPull { lateClose with own := false } ∧
      handleToday mImplementing lateClose = handle mImplementing lateClose ∧
      handleToday atRest timelyClose = handle atRest timelyClose := by
  refine ⟨?_, ?_, ?_⟩ <;> decide +kernel

/-! ## The plant, refuted -/

/-- The rule refuses the plant: at the late close the rule asks for #45 closed and the architect told, and the plant
clears #45 and tells nobody. -/
theorem refutes : ¬ CloseRule handleToday := by
  intro h
  have h1 := h atRest lateClose (by decide +kernel) rfl rfl rfl rfl rfl
  rw [route_today.1] at h1
  exact absurd (congrArg Prod.snd h1) (by decide +kernel)

/-- The plant does not keep the row. -/
theorem refutes_kept : ¬ RowKept handleToday := by
  intro h
  have h1 := (h atRest lateClose (by decide +kernel) (by decide +kernel)).2.2.2.1
  rw [route_today.1] at h1
  exact h1 rfl

/-- info: 'Workflow.Faults.LateCloseCleared.case_holds' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms case_holds
/-- info: 'Workflow.Faults.LateCloseCleared.route_today' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms route_today
/-- info: 'Workflow.Faults.LateCloseCleared.route' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms route
/-- info: 'Workflow.Faults.LateCloseCleared.route_unmerged' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms route_unmerged
/-- info: 'Workflow.Faults.LateCloseCleared.route_read' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms route_read
/-- info: 'Workflow.Faults.LateCloseCleared.control_not_own' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control_not_own
/-- info: 'Workflow.Faults.LateCloseCleared.control_not_at_merge' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control_not_at_merge
/-- info: 'Workflow.Faults.LateCloseCleared.control_timely' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control_timely
/-- info: 'Workflow.Faults.LateCloseCleared.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control
/-- info: 'Workflow.Faults.LateCloseCleared.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes
/-- info: 'Workflow.Faults.LateCloseCleared.refutes_kept' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes_kept

end Workflow.Faults.LateCloseCleared
