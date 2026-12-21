import Cores.ProgressLine.Workflow.Rows.Inputs

namespace ProgressLine
open _root_.Workflow

/-!
# The inputs a task reads

`implementationInputs` (`Attest.lean`) walks a task's needs to the tasks that implement. For a state whose
task ids are distinct, `implementationInputs_spec` says that its answer names distinct tasks of the
state, each of which implements.
-/

namespace Workflow.Rows

open Workflow

set_option linter.unusedSimpArgs false

/-- Every id `found` names is of a task that implements. -/
def FoundOK (tasks : List Task) (acc : List String × List String) : Prop :=
  ∀ x ∈ acc.2, implements (taskOf tasks x).1 = true

theorem visitInputs_ok (tasks : List Task) : ∀ (fuel : Nat) (id : String) (acc : List String × List String),
    FoundOK tasks acc → FoundOK tasks (visitInputs tasks fuel id acc)
  := by sorry

theorem taskOf_getD {l : List Task} (hnd : (l.map (·.id)).Nodup) {u : Task} (hu : u ∈ l) : (taskOf l u.id).1 = u := by sorry

/-- What `implementationInputs` answers, read as the rule. -/
theorem implementationInputs_spec (tasks : List Task) (t : Task) (hnd : (tasks.map (·.id)).Nodup) :
    (implementationInputs tasks t).Nodup ∧
    ∀ x ∈ implementationInputs tasks t, ∃ u ∈ tasks, u.id = x ∧ implements u = true := by sorry

end Workflow.Rows

end ProgressLine
