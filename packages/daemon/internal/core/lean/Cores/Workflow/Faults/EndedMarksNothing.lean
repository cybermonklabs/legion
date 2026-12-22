import Cores.Workflow.VersionRules

/-!
# EndedMarksNothing: the end of a next change names no task its verifying stands over

`endChange` (`workflow/next_change.go`) ends each task of the change's run where it stands, done, and the move that
leaves the issue's own state verifying names the change's merging task (`verifyingOver`,
`record.Store.MarkVerifyingOver`), which the loader reads as verifying while the issue's close waits. The plant ends every
task done and names none, so the issue stands in verifying with no task the loader reads as verifying, and every rule
that reads `aTaskVerifies` reads the issue as at its work.

- `RouteRule endFn`: each route into verifying, the end's write being `endFn`, leaves exactly one task verifying.
- `route_rule`: the copy's `endChange` meets it (`VersionRules.one_verifying`).
- `plant_unmarked`: the probe's run ended by the plant leaves no task verifying; ended by the copy, one. `refutes`:
  `route_rule`'s statement refuses the plant.
- `control`: the merge's route, a task moved into verifying at its merge, leaves one task verifying under both.
-/

namespace Workflow.Faults.EndedMarksNothing

open Workflow Workflow.VersionRules

/-- The end that names no task: every task of the run done where it stands. -/
def endChangeUnmarked (s : State) : State :=
  { s with tasks := s.tasks.map fun t => { t with state := TaskDone, wait := "" } }

/-- One task verifying after each route, over an end's write. -/
def RouteRule (endFn : State → State) : Prop :=
  ∀ e : Route, e.Runs → verifyingCount (e.entered endFn).tasks = 1

/-- The copy's end meets the rule. -/
theorem route_rule : RouteRule endChange := one_verifying

/-- **The plant names no task**: the probe's run, ended by the plant, leaves no task verifying; ended by the copy, one,
`a`. -/
theorem plant_unmarked :
    verifyingCount (endChangeUnmarked working).tasks = 0 ∧ verifyingCount (endChange working).tasks = 1 ∧
      ((endChange working).tasks.getD 0 default).state = TaskVerifying := by
  refine ⟨?_, ?_, ?_⟩ <;> decide +kernel

/-- `route_rule`'s statement refuses the plant. -/
theorem refutes : ¬ RouteRule endChangeUnmarked := fun h =>
  absurd (h (.ended working) (show working.tasks ≠ [] ∧ (working.tasks.map (·.id)).Nodup by decide +kernel))
    (by decide +kernel)

/-- `m`, the change's one task, running at its merge. -/
def mTask : Task := { (default : Task) with id := "m", line := [mergeStep], «at» := 1, state := TaskRunning }

/-- The merge's route: `m` taken into verifying at its merge. -/
def mergeStepping : Stepping := { s := { (default : State) with tasks := [mTask] }, effects := [], «at» := 0 }

/-- **Control**: the merge's route reads no end's write, and leaves one task verifying under both. -/
theorem control :
    (Route.merged mergeStepping mTask mergeStep "merge" default).entered endChange =
        (Route.merged mergeStepping mTask mergeStep "merge" default).entered endChangeUnmarked ∧
      (taskIndex mergeStepping.s.tasks mTask.id).2 = true ∧ aTaskVerifies mergeStepping.s.tasks = false ∧
      verifyingCount ((Route.merged mergeStepping mTask mergeStep "merge" default).entered endChangeUnmarked).tasks
        = 1 := by
  refine ⟨rfl, ?_, ?_, ?_⟩ <;> decide +kernel

/-- info: 'Workflow.Faults.EndedMarksNothing.route_rule' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms route_rule
/-- info: 'Workflow.Faults.EndedMarksNothing.plant_unmarked' depends on axioms: [propext] -/
#guard_msgs in #print axioms plant_unmarked
/-- info: 'Workflow.Faults.EndedMarksNothing.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes
/-- info: 'Workflow.Faults.EndedMarksNothing.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control

end Workflow.Faults.EndedMarksNothing
