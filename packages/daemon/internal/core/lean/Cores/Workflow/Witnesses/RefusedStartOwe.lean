import Cores.Workflow.Progress
import Cores.Workflow.Witnesses.ReportRefusals

/-!
# A refused start leaves an owe of a later entry with no run (INFRA-6532)

The engine refuses the start of a step whose role or model the deployment no longer defines: it opens no run and
leaves the step's obligation open (`workflow/core_doors.go:26-65`, `Engine.StartStep` then `refuseLostStart`;
`corerun/workflowcore/carry.go:253-287`, which returns before `raised` when `StartStep` answers `!started`). The task
stands running at the step with its start still owed, nothing stopped or held
(`workflow/deployment_step_test.go:663-687`, `TestAStepWhoseRoleOrModelTheDeploymentLostStartsNothingAndTellsTheController`).

The state below carries the task's prior run of entry 1 open at its place while the role's entry is raised to 2 and its
start is owed, with no run of entry 2. It keeps `Inv`, and shows:

- (a) the task's start is owed (`StartOwed`), and M1 (`NextMove.owed`) gives its next move;
- (b) `OpenRunCurrent` (`RunsCurrent.lean`) holds, because the one open run is at a place whose task has a start owed,
  so the clause's `¬ StartOwed` premise fails and the obligation on that run is discharged;
- (c) a report event of that role meets the narrowed `EventOK` report clause (`Progress.lean`), while the clause before
  the narrowing (every owe of the role) fails: the refused owe is of the role but has no open run of its entry.
-/

namespace Workflow.Witnesses.RefusedStartOwe

open Workflow Workflow.Progress

/-- `a`'s implementation step. -/
def implStep : LineStep :=
  { (default : LineStep) with
    phase := Implementing, role := Implementer, claim := "i", implements := true, type := TypeImplementation }

/-- `a` stands idle at its implementation step. -/
def aTask : Task := { (default : Task) with id := "a", line := [implStep], «at» := 1, state := TaskRunning }

/-- The prior run of entry 1 the task still carries open at its place. -/
def openRun1 : OpenRun :=
  { (default : OpenRun) with generation := 3, task := "a", place := 1, role := Implementer, claim := "i", entry := 1 }

/-- The record's run of entry 1. -/
def run1 : Run :=
  { (default : Run) with task := "a", place := 1, role := Implementer, claim := "i", entry := 1, given := true }

/-- The refused start's owe: entry 2 at the same place and role, raised above the open run, with no run of its own. -/
def oweTwo : Owed :=
  { (default : Owed) with effect := 5, claim := "i", task := "a", place := 1, role := Implementer, entry := 2 }

/-- The task idle at its step with its entry-1 run open, the role's entry raised to 2 and its start owed, and no run of
entry 2 (`corerun/workflowcore/carry.go:253-287`; `workflow/core_doors.go:26-65`). -/
def s : State :=
  { (default : State) with
    issue := "L-7", tree := "L-1", generation := 3, owner := "L-1/architect", movedAt := 100, lastEffect := 9,
    runningAgentsKnown := true, tasks := [aTask], runs := [run1],
    entries := [{ role := Implementer, entry := 2 }], openRuns := [openRun1], owed := [oweTwo] }

/-- The plan has no needs. -/
def rank (_ : String) : Nat := 0

theorem inv : Inv s := by rr_inv rank

/-- info: 'Workflow.Witnesses.RefusedStartOwe.inv' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms inv

/-! ## (a) The owed start is the next move (M1) -/

theorem startOwed : StartOwed s aTask := by decide +kernel

/-- (a) `a` stands idle with its start owed, so M1 gives its next move. -/
theorem move (reaches : Notice → Prop) : NextMove reaches s aTask := .owed (by decide +kernel) startOwed

/-- info: 'Workflow.Witnesses.RefusedStartOwe.move' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms move

/-! ## (b) `OpenRunCurrent` holds through the owed-start exemption -/

/-- Every task of `s` has a start owed. -/
theorem startOwed_all : ∀ t ∈ s.tasks, StartOwed s t := by decide +kernel

/-- (b) The only open run is `a`'s at its place, where a start is owed, so `OpenRunCurrent`'s `¬ StartOwed` premise
fails and the clause holds. -/
theorem openRunCurrent : OpenRunCurrent s := by
  intro o _ _ t ht _ _ _ hS _
  exact absurd (startOwed_all t ht) hS

/-- info: 'Workflow.Witnesses.RefusedStartOwe.openRunCurrent' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms openRunCurrent

/-! ## (c) A report of the role meets the narrowed clause, not the old one -/

/-- The report event of the implementer role, naming a commit, as the completion route holds the implementer to
(`ReportCommits`, `api/handoff.go:351-353`). -/
def reportR : Report :=
  { (default : Report) with role := Implementer, task := "a", claim := "i", verdict := VerdictPass, commit := "c1" }

def reportE : Event := NewReport 300 reportR

/-- The refused start's owe has no open run of its entry. -/
theorem refusedOweNoRun : ¬ OweRunOpen s oweTwo := by decide +kernel

/-- (c) The report event meets `EventOK`: its narrowed report clause asks an open run only for the owes it closes
(`runMatch`), and the refused owe, of a later entry than the run the report reads, is not one. -/
theorem eventOK : EventOK s reportE := by decide +kernel

/-- info: 'Workflow.Witnesses.RefusedStartOwe.eventOK' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms eventOK

/-- The narrowed report clause holds where the clause before the narrowing (every owe of the role) fails: the refused
owe is of the role but has no open run of its entry. -/
theorem narrowed_not_old :
    (∀ o ∈ s.owed, runMatch s reportR o = true → OweRunOpen s o) ∧
      ¬ (∀ o ∈ s.owed, o.role = reportR.role → OweRunOpen s o) :=
  ⟨by decide +kernel, by decide +kernel⟩

/-- info: 'Workflow.Witnesses.RefusedStartOwe.narrowed_not_old' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms narrowed_not_old

end Workflow.Witnesses.RefusedStartOwe
