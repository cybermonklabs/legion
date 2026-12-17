import Cores.Workflow.Witnesses.OwnHeadRead

/-!
# The table of a passed task the settle cannot read (LEGION, 2026-12-17 06:33Z)

LEGION's decision of 2026-12-17 06:33Z (INFRA-3570, after cybermonklabs/legion#9982): a passed task that cannot be read
because its place has no run in the current generation returns to its implementation step through the ordinary start,
as a passed task whose own-head read lacks an input does. Each case is read on the copy's step at a `Settle`.

The fixture is #9982's (`Witnesses/OwnHeadRead.lean`): a plan that attests; `a` implements and is done at `head-a`; `c`
implements, needs `a`, and passed at `head-c`, its pass carrying `a@head-a` to `head-c`. A re-admission that carries
the plan copies `c` with its place and joined head into a new generation, which holds no run of `c` (`noRun`).

- `no_run_returns`: `c`'s pull request open, no read of `head-c`, no run of `c`: the settle returns `c` to its
  implementation step, running, its count of returns raised, its start owed carrying `head-c` as the head that failed.
  Before the decision the settle left the state as it was (`Faults/UnreadWaits.lean`).
- `run_complete_read_finishes`: a run of `c` in the current generation and a read of `head-c` that found `a`: `c` is
  done and nothing is emitted, as before the decision.
- `merged_no_run_stands`: `c`'s pull request merged to main, no read, no run: `c` stands as on main, neither returned
  nor done, and nothing is emitted (LEGION's decision of 2026-12-16 22:42Z).
- `no_run_input_running_waits`: as `no_run_returns`, but `a` runs: `c`'s read is not yet due (its needs are not done), so
  the settle leaves `c` as it was, as before the decision; it returns once `a` is done.
-/

namespace Workflow.Witnesses.UnreadReturn

open Workflow Workflow.Witnesses.OwnHeadRead

/-- #9982's state, `c`'s pull request in state `pull`, carried into a generation that holds no run of `c`. -/
def noRun (pull : String) : State := { withC carried pull with runs := [] }

def noRunOut : State × List Effect := step (noRun PullRequestOpen) (NewSettle 100)

theorem no_run_returns :
    (noRunOut.1.tasks.getD 1 default).state = TaskRunning ∧ (noRunOut.1.tasks.getD 1 default).«at» = 1 ∧
    (noRunOut.1.tasks.getD 1 default).pass = 1 ∧ (noRunOut.1.tasks.getD 1 default).wait = "" ∧
    noRunOut.2.map (·.kind) = [EffectOweTask, EffectOpen] ∧ (noRunOut.2.getD 0 default).owe.task = "c" ∧
    (noRunOut.2.getD 0 default).owe.place = 1 ∧ (noRunOut.2.getD 0 default).owe.movedBack = true ∧
    (noRunOut.2.getD 0 default).owe.failed = cFailed := by
  decide +kernel

def completeOut : State × List Effect := step (withC holding PullRequestOpen) (NewSettle 100)

theorem run_complete_read_finishes :
    (completeOut.1.tasks.getD 1 default).state = TaskDone ∧
    (completeOut.1.tasks.getD 1 default).joinedInputs = holding ∧ completeOut.2 = [] := by
  decide +kernel

def mergedNoRunOut : State × List Effect := step (noRun PullRequestMerged) (NewSettle 100)

theorem merged_no_run_stands :
    mergedNoRunOut.1.tasks.getD 1 default = cTask carried PullRequestMerged ∧ mergedNoRunOut.2 = [] := by
  decide +kernel

/-- `noRun` with `a` running at its place: `c`'s needs are not done. -/
def inputRunning : State :=
  { noRun PullRequestOpen with tasks := [{ aTask with state := TaskRunning }, cTask carried PullRequestOpen] }

def inputRunningOut : State × List Effect := step inputRunning (NewSettle 100)

theorem no_run_input_running_waits :
    inputRunningOut.1.tasks.getD 1 default = cTask carried PullRequestOpen ∧ inputRunningOut.2 = [] := by
  decide +kernel

/-- info: 'Workflow.Witnesses.UnreadReturn.no_run_returns' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms no_run_returns
/--
info: 'Workflow.Witnesses.UnreadReturn.run_complete_read_finishes' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms run_complete_read_finishes
/--
info: 'Workflow.Witnesses.UnreadReturn.merged_no_run_stands' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms merged_no_run_stands
/--
info: 'Workflow.Witnesses.UnreadReturn.no_run_input_running_waits' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms no_run_input_running_waits

end Workflow.Witnesses.UnreadReturn
