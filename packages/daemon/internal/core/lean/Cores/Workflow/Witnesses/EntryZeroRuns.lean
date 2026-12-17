import Cores.Workflow.EntryZeroRuns
import Cores.Workflow.Witnesses.UnreadReturn

/-!
# The table of the loader's entry-0 runs (LEGION 2026-12-17 11:08Z, R20)

Each case is read on the copy's `step`, on #9982's fixture (`Witnesses/OwnHeadRead.lean`): a plan that attests; `a`
implements and is done at `head-a`; `c` implements, needs `a`, and passed at `head-c`, its pass carrying `a@head-a` to
`head-c`, its pull request open, with no read of `head-c`.

- `entry_zero_only_run_is_read`: `c`'s only run in the generation has entry 0 (`cRun0`, a run whose start raised no
  entry). Under the contract the loader reads it as `c`'s current run: the settle asks the read of `head-c`, naming
  entry 0, and `c` stays passed, not returned. Today's loader drops the run (`load.go:489`), which is the state
  `UnreadReturn.noRun`, on which the settle returns `c` (`UnreadReturn.no_run_returns`).
- `entry_zero_later_run_is_current`: beside `cRun0` a later run of the same task, place and role at entry 2
  (`cRun2`): the later run is current, in either order of `State.runs`, and the read names entry 2.
- `two_entry_zero_runs_excluded`, the contract's control: two entry-0 runs of one task, place and role, of two claims.
  The contract fails, and the copy's current run turns on the list's order.
- `settle_start_entry_zero_withdraws_nothing`: a settle before a start at `c`'s place, whose open run has entry 0 (a run
  no start counted), with a task owed there at entry 3. The run end withdraws an owed task only for a run of a positive
  entry, so it ends the run and withdraws nothing, whether the start runs the run's entry again (the engine's
  `startAgainAt`, `NewSettleStartAgain` at entry 0) or starts a new entry (`NewSettleStart`): the relaunch's rule
  (`restartsEntry`, entry above 0) reads no entry-0 run.
-/

namespace Workflow.Witnesses.EntryZeroRuns

open Workflow Workflow.EntryZeroRuns Workflow.Witnesses.OwnHeadRead Workflow.Witnesses.UnreadReturn

/-- `c`'s run at place 1 whose start raised no entry: entry 0, no task given. -/
def cRun0 : Run :=
  { (default : Run) with task := "c", place := 1, role := Implementer, claim := "impl-c", entry := 0 }

/-- A later run of `c` at place 1 and the same role, at entry 2. -/
def cRun2 : Run :=
  { (default : Run) with task := "c", place := 1, role := Implementer, claim := "impl-c2", entry := 2, given := true }

/-- `c` passed, its pull request open, no read of `head-c`; its only run in the generation has entry 0. -/
def onlyZero : State := { noRun PullRequestOpen with runs := [cRun0] }

def onlyZeroOut : State × List Effect := step onlyZero (NewSettle 100)

theorem entry_zero_only_run_is_read :
    EntryZeroCurrent onlyZero ∧ entryRun onlyZero.runs "c" 1 Implementer = (cRun0, true) ∧
    latestRunAt onlyZero.runs "c" 1 = (cRun0, true) ∧
    onlyZeroOut.1.tasks.getD 1 default = cTask carried PullRequestOpen ∧
    onlyZeroOut.2.map (·.kind) = [EffectReadInputs] ∧
    (onlyZeroOut.2.getD 0 default).inputs = { task := "c", attempt := 0, position := 1, entry := 0 } ∧
    (noRunOut.1.tasks.getD 1 default).state = TaskRunning ∧ (noRunOut.1.tasks.getD 1 default).pass = 1 := by
  decide +kernel

/-- `cRun0` and a later run of the same task, place and role at entry 2. -/
def zeroAndLater : State := { noRun PullRequestOpen with runs := [cRun0, cRun2] }

def zeroAndLaterOut : State × List Effect := step zeroAndLater (NewSettle 100)

theorem entry_zero_later_run_is_current :
    EntryZeroCurrent zeroAndLater ∧ entryRun zeroAndLater.runs "c" 1 Implementer = (cRun2, true) ∧
    entryRun [cRun2, cRun0] "c" 1 Implementer = (cRun2, true) ∧
    latestRunAt zeroAndLater.runs "c" 1 = (cRun2, true) ∧
    zeroAndLaterOut.1.tasks.getD 1 default = cTask carried PullRequestOpen ∧
    zeroAndLaterOut.2.map (·.kind) = [EffectReadInputs] ∧
    (zeroAndLaterOut.2.getD 0 default).inputs = { task := "c", attempt := 0, position := 1, entry := 2 } := by
  decide +kernel

/-- Two entry-0 runs of `c` at place 1 and the same role, of two claims. -/
def twoZero : State := { noRun PullRequestOpen with runs := [cRun0, { cRun0 with claim := "impl-c-old" }] }

theorem two_entry_zero_runs_excluded :
    ¬ EntryZeroCurrent twoZero ∧ entryRun twoZero.runs "c" 1 Implementer = (cRun0, true) ∧
    entryRun twoZero.runs.reverse "c" 1 Implementer = ({ cRun0 with claim := "impl-c-old" }, true) := by
  decide +kernel

/-- `c` running at place 1, its open run of the generation at entry 0 (a run no start counted), and a task owed at
that place and role at entry 3. -/
def zeroOpen : State :=
  { (default : State) with
    generation := 1, tasks := [{ cTask carried PullRequestOpen with state := TaskRunning }],
    openRuns := [{ generation := 1, task := "c", place := 1, role := Implementer, claim := "impl-c", entry := 0,
                   retroOpen := false }],
    owed := [{ effect := 5, claim := "impl-c", task := "c", place := 1, role := Implementer, entry := 3 }],
    lastEffect := 5 }

def relaunchOut : State × List Effect := step zeroOpen (NewSettleStartAgain 200 "c" 1 0 Implementer)

def freshOut : State × List Effect := step zeroOpen (NewSettleStart 200 "c" 1)

theorem settle_start_entry_zero_withdraws_nothing :
    relaunchOut.1.owed = zeroOpen.owed ∧ relaunchOut.1.openRuns = [] ∧
    relaunchOut.2.map (·.kind) = [EffectEndStep] ∧ (relaunchOut.2.getD 0 default).step.entry = 0 ∧
    (relaunchOut.2.getD 0 default).step.result = ResultStopped ∧ freshOut = relaunchOut := by
  decide +kernel

/--
info: 'Workflow.Witnesses.EntryZeroRuns.entry_zero_only_run_is_read' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms entry_zero_only_run_is_read
/--
info: 'Workflow.Witnesses.EntryZeroRuns.entry_zero_later_run_is_current' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms entry_zero_later_run_is_current
/--
info: 'Workflow.Witnesses.EntryZeroRuns.two_entry_zero_runs_excluded' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms two_entry_zero_runs_excluded
/--
info: 'Workflow.Witnesses.EntryZeroRuns.settle_start_entry_zero_withdraws_nothing' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms settle_start_entry_zero_withdraws_nothing

end Workflow.Witnesses.EntryZeroRuns
