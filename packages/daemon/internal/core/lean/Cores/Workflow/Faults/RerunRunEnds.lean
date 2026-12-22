import Cores.Workflow.SettleRules
import Cores.Workflow.Faults.ResetReruns

/-!
# RerunRunEnds: the settle's end rule ends the run of a stale step that runs again at the merge

The planted fault of `runOver` before CoreDeletions-2's fa84a527 (Go `settle.go`'s `runOver`, `rerunsAt`; the engine's
end rule, tested by `workflow/rerun_end_rule_test.go` at bb6f83e0): a run is over wherever its task stands at another
place than the run's, so the run of the first stale step of a task that stands at its merge, which runs that step again
in place there (INFRA-3570 spec R13), ends at the next `Settle`, and the rerun's report is then refused as not current.

- `fires`: task `a` stands at its merge (4) with the reviewer's step (3) running again, its run open at 3 in the state's
  generation (`Faults/ResetReruns.lean`'s stepping); the old rule says that run is over.
- `refutes`: the old rule breaks `SettleRules.RerunRunKept`.
- `control`: the copy meets it (`SettleRules.rerun_run_kept`); `control_here`: the copy keeps that run on the same state,
  and `control_settle`: a `Settle` there leaves the run open.
- `control_left`: the copy still ends a run whose task stands at another place and runs no stale step there.
-/

namespace Workflow.Faults.RerunRunEnds

open Workflow Workflow.SettleRules Workflow.Faults.ResetReruns

/-- The copy's `runOver` before fa84a527: a run is over wherever its task stands at another place. -/
def runOverOld (s : State) (r : OpenRun) (starting : Option StartPlace) : Bool :=
  if starting.any (fun p => r.task == p.task && r.place == p.place) then true
  else if r.retroOpen then false
  else if r.generation != s.generation then true
  else
    let (ti, ok) := taskIndex s.tasks r.task
    if !ok then true
    else
      let t := s.tasks.getD ti default
      let (place, stands) := stepStanding t
      if !stands || place != r.place then true
      else s.lingers && ((stepAt t place).1.phase != Merging || s.mergeCannotLand)

/-- The reviewer's run at 3, in the state's generation. -/
def rerunRun : OpenRun :=
  { generation := 3, task := "a", place := 3, role := Reviewer, claim := "LEG-7/" ++ Reviewer, entry := 1,
    retroOpen := false }

/-- Task `a` at its merge, the reviewer's step at 3 running again, its run open. -/
def rerunOpen : State := { inFlight.s with openRuns := [rerunRun] }

/-- The run of the implementer's step at 1, which `a` left. -/
def leftRun : OpenRun := { rerunRun with place := 1, role := Implementer, claim := "LEG-7/" ++ Implementer }

/-- Task `a` at its merge, its implementer's run at 1 still open. -/
def leftOpen : State := { inFlight.s with openRuns := [leftRun] }

/-- The fault fires: `a` stands at its merge and runs its stale step at 3 again, and the old rule says that run is
over. -/
theorem fires :
    taskWithId rerunOpen rerunRun.task = some (rerunOpen.tasks.getD 0 default) ∧
      RerunsAt (rerunOpen.tasks.getD 0 default) rerunRun.place ∧ rerunOpen.lingers = false ∧
      runOverOld rerunOpen rerunRun none = true := by
  decide +kernel

theorem refutes : ¬ RerunRunKept runOverOld := fun h => by
  obtain ⟨h1, h2, h3, h4⟩ := fires
  have e := h rerunOpen rerunRun _ rfl rfl h3 h1 h2
  rw [h4] at e
  exact Bool.noConfusion e

theorem control : RerunRunKept runOver := rerun_run_kept

/-- The copy keeps the run on the same state. -/
theorem control_here : runOver rerunOpen rerunRun none = false := by
  decide +kernel

/-- A `Settle` on the same state leaves the rerun's run open. -/
theorem control_settle : (step rerunOpen (NewSettle 500)).1.openRuns = [rerunRun] := by
  decide +kernel

/-- The copy still ends a run its task left: `a`'s implementer's run at 1, where `a` runs no stale step. -/
theorem control_left : runOver leftOpen leftRun none = true := by
  decide +kernel

/-- info: 'Workflow.Faults.RerunRunEnds.fires' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms fires
/-- info: 'Workflow.Faults.RerunRunEnds.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes
/-- info: 'Workflow.Faults.RerunRunEnds.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control
/-- info: 'Workflow.Faults.RerunRunEnds.control_here' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control_here
/--
info: 'Workflow.Faults.RerunRunEnds.control_settle' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms control_settle
/-- info: 'Workflow.Faults.RerunRunEnds.control_left' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control_left

end Workflow.Faults.RerunRunEnds
