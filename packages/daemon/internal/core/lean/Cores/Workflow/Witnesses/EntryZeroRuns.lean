import Cores.Workflow.EntryZeroRuns
import Cores.Workflow.Witnesses.UnreadReturn
import Cores.Workflow.Proofs
import Cores.Workflow.StartAgentStep

/-!
# The table of the loader's entry-0 runs (LEGION 2026-12-17 11:08Z and 12:11Z, R20)

Each case is read on the copy's `step`, on #9982's fixture (`Witnesses/OwnHeadRead.lean`): a plan that attests; `a`
implements and is done at `head-a`; `c` implements, needs `a`, and passed at `head-c`, its pull request open, with no
read of `head-c`; or on `Proofs.lean`'s `Witness` line, for a report.

- `entry_zero_only_run_is_read`: `c`'s only run in the generation has entry 0 (`cRun0`, a run whose start raised no
  entry), at the place `c` stands. Under the contract the loader reads it as `c`'s current run: the settle asks the
  read of `head-c`, naming entry 0, and `c` stays passed, not returned. This is also the state the loader gives where
  `cRun0` is later than a run of `c` at a positive entry (12:11Z: the later alone). A loader that dropped the run would
  give the state `UnreadReturn.noRun`, on which the settle returns `c` (`UnreadReturn.no_run_returns`).
- `entry_zero_later_run_is_current`: where a run of the same task, place and role at entry 2 (`cRun2`) is the later,
  the loader gives it alone: the contract holds, and the read names entry 2. `cRun0` beside it fails the contract, in
  either order, though the copy would read `cRun2` either way.
- `two_entry_zero_runs_excluded`: two entry-0 runs of one task, place and role, of two claims, fail the contract, and
  the copy's current run would turn on the list's order.
- `entry_zero_off_its_task_place`: on the `Witness` line, task `a` stands at testing and its implementer's only run, at
  implementing, has entry 0. That fails the contract at a `Settle` (12:11Z: an entry-0 run is read only at its task's
  place), and holds at a report of that run's own claim, which the loader reads (`RunOfClaim`): rule 9 then reads the
  late report as of implementing and refuses it, where with no run of its claim it would read as of testing.
- `settle_start_entry_zero_withdraws_nothing`: a settle before a start at `c`'s place, whose open run has entry 0 (a run
  no start counted), with a task owed there at entry 3. The run end withdraws an owed task only for a run of a positive
  entry, so it ends the run and withdraws nothing, whether the start runs the run's entry again (the engine's
  `startAgainAt`, `NewSettleStartAgain` at entry 0) or starts a new entry (`NewSettleStart`): the relaunch's rule
  (`restartsEntry`, entry above 0) reads no entry-0 run.
- `stale_entry_beside_entry_zero_taken`, the known limit LEGION kept at 13:10Z: rule 8 (`EntryDiffers`) compares
  entries only where both are above 0, as Go's `record.EntriesDiffer` does, so a report naming an entry older than an
  entry-0 current run is taken. On S2's stale-entry fixture (`StaleEntry.running`: `a` runs at place 2 and its
  implementer's run there is entry 2), the late report of entry 1 is refused `HANDOFF_STALE_ENTRY` and the entry owed
  again; where the later run there has entry 0 (a retro after a close), which the loader gives alone (12:11Z), the
  same report is taken and moves `a` on. It documents the limit; it is no fault, since the rule is decided.
-/

namespace Workflow.Witnesses.EntryZeroRuns

open Workflow Workflow.EntryZeroRuns Workflow.Witnesses.OwnHeadRead Workflow.Witnesses.UnreadReturn

/-- `c`'s run at place 1 whose start raised no entry: entry 0, no task given. -/
def cRun0 : Run :=
  { (default : Run) with task := "c", place := 1, role := Implementer, claim := "impl-c", entry := 0 }

/-- A run of `c` at place 1 and the same role, at entry 2. -/
def cRun2 : Run :=
  { (default : Run) with task := "c", place := 1, role := Implementer, claim := "impl-c2", entry := 2, given := true }

/-- `c` passed, its pull request open, no read of `head-c`; its only run in the generation has entry 0. -/
def onlyZero : State := { noRun PullRequestOpen with runs := [cRun0] }

def onlyZeroOut : State × List Effect := step onlyZero (NewSettle 100)

theorem entry_zero_only_run_is_read :
    EntryZeroCurrent onlyZero (NewSettle 100) ∧ entryRun onlyZero.runs "c" 1 Implementer = (cRun0, true) ∧
    latestRunAt onlyZero.runs "c" 1 = (cRun0, true) ∧
    onlyZeroOut.1.tasks.getD 1 default = cTask OwnHeadRead.carried PullRequestOpen ∧
    onlyZeroOut.2.map (·.kind) = [EffectReadInputs] ∧
    (onlyZeroOut.2.getD 0 default).inputs = { task := "c", attempt := 0, position := 1, entry := 0 } ∧
    (noRunOut.1.tasks.getD 1 default).state = TaskRunning ∧ (noRunOut.1.tasks.getD 1 default).pass = 1 := by
  decide +kernel

/-- The later run at entry 2, which the loader gives alone. -/
def laterAlone : State := { noRun PullRequestOpen with runs := [cRun2] }

def laterAloneOut : State × List Effect := step laterAlone (NewSettle 100)

/-- `cRun0` beside the later run, which the loader never gives. -/
def zeroAndLater : State := { noRun PullRequestOpen with runs := [cRun0, cRun2] }

theorem entry_zero_later_run_is_current :
    EntryZeroCurrent laterAlone (NewSettle 100) ∧ entryRun laterAlone.runs "c" 1 Implementer = (cRun2, true) ∧
    laterAloneOut.1.tasks.getD 1 default = cTask OwnHeadRead.carried PullRequestOpen ∧
    laterAloneOut.2.map (·.kind) = [EffectReadInputs] ∧
    (laterAloneOut.2.getD 0 default).inputs = { task := "c", attempt := 0, position := 1, entry := 2 } ∧
    ¬ EntryZeroCurrent zeroAndLater (NewSettle 100) ∧
    ¬ EntryZeroCurrent { zeroAndLater with runs := [cRun2, cRun0] } (NewSettle 100) ∧
    entryRun zeroAndLater.runs "c" 1 Implementer = (cRun2, true) ∧
    entryRun [cRun2, cRun0] "c" 1 Implementer = (cRun2, true) := by
  decide +kernel

/-- Two entry-0 runs of `c` at place 1 and the same role, of two claims. -/
def twoZero : State := { noRun PullRequestOpen with runs := [cRun0, { cRun0 with claim := "impl-c-old" }] }

theorem two_entry_zero_runs_excluded :
    ¬ EntryZeroCurrent twoZero (NewSettle 100) ∧ entryRun twoZero.runs "c" 1 Implementer = (cRun0, true) ∧
    entryRun twoZero.runs.reverse "c" 1 Implementer = ({ cRun0 with claim := "impl-c-old" }, true) := by
  decide +kernel

/-- On the `Witness` line, `a`'s implementer run at implementing (place 2) whose start raised no entry. -/
def implRun0 : Run := { Witness.run 2 Implementer "i" 0 with given := false }

/-- `a` stands at testing (place 3); its implementer's only run is `implRun0`. -/
def offPlace : State := { Witness.at_ 3 with runs := [Witness.run 1 Planner "p" 1, implRun0] }

/-- A late report of `implRun0`, naming no entry. -/
def lateImpl : Report := Witness.by_ Implementer "i" 0 "{}"

theorem entry_zero_off_its_task_place :
    ¬ EntryZeroCurrent offPlace (NewSettle 100) ∧ EntryZeroCurrent offPlace (NewReport 200 lateImpl) ∧
    reportedPhase offPlace lateImpl Testing = Implementing ∧
    (step offPlace (NewReport 200 lateImpl)).2.map (fun f => (f.kind, f.refuse.code)) =
      [(EffectRefuse, "HANDOFF_NOT_CURRENT_PHASE")] ∧
    reportedPhase { offPlace with runs := [Witness.run 1 Planner "p" 1] } lateImpl Testing = Testing := by
  decide +kernel

/-- `c` running at place 1, its open run of the generation at entry 0 (a run no start counted), and a task owed at
that place and role at entry 3. -/
def zeroOpen : State :=
  { (default : State) with
    generation := 1, tasks := [{ cTask OwnHeadRead.carried PullRequestOpen with state := TaskRunning }],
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

/-- `a`'s implementer run at place 2 whose start raised no entry, later than its entry-2 run there. -/
def aRun0 : Run := { (default : Run) with task := "a", place := 2, role := Implementer, claim := "i", entry := 0 }

/-- `StaleEntry.running` where the later run at `a`'s place and role has entry 0: the loader gives it alone. -/
def staleBeside : State :=
  { StaleEntry.running with
    runs := [Witness.run 1 Planner "p" 1, aRun0]
    pullRequest := { StaleEntry.running.pullRequest with head := StaleEntry.late.commit } }

theorem stale_entry_beside_entry_zero_taken :
    (step StaleEntry.running (NewReport 200 StaleEntry.late)).2.map (fun f => (f.kind, f.refuse.code)) =
      [(EffectOweEntry, ""), (EffectOpen, ""), (EffectRefuse, "HANDOFF_STALE_ENTRY")] ∧
    EntryZeroCurrent staleBeside (NewReport 200 StaleEntry.late) ∧
    entryRun staleBeside.runs "a" 2 Implementer = (aRun0, true) ∧
    (step staleBeside (NewReport 200 StaleEntry.late)).2.map (·.kind) =
      [EffectOweTask, EffectOpen, EffectNotice, EffectEndStep] ∧
    (step staleBeside (NewReport 200 StaleEntry.late)).1.tasks.map (·.«at») = [3] := by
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
info: 'Workflow.Witnesses.EntryZeroRuns.entry_zero_off_its_task_place' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms entry_zero_off_its_task_place
/--
info: 'Workflow.Witnesses.EntryZeroRuns.settle_start_entry_zero_withdraws_nothing' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms settle_start_entry_zero_withdraws_nothing
/--
info: 'Workflow.Witnesses.EntryZeroRuns.stale_entry_beside_entry_zero_taken' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms stale_entry_beside_entry_zero_taken

end Workflow.Witnesses.EntryZeroRuns
