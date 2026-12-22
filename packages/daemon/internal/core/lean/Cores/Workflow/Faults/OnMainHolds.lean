import Cores.Workflow.LackingRules

/-!
# OnMainHolds: a task whose own pull request merged holds the tasks that need it

LEGION's decision of 2026-12-16 22:42Z: a task whose own pull request merged outside Legion cannot be returned, and it
must not hold its dependents: it stands as on main for them (`standsOnMain`, `inputDone`), so the issue reaches
verifying, where the checks raise the defect. Before it, `inputsDone` read only done or verifying inputs
(`oldInputsDone`): a passed task whose own head's read lacks an input is never done, so each task that needs it waited
forever. On `dependent` (`c` merged with a read lacking `a`; `e` needs `c` and its own read is complete) the old
reading holds `e`.

`refutes` reads `HoldsNoDependent`; `control`: the old reading answers `e`'s inputs not done and the copy's done, and the
copy's settle makes `e` done while `c` stays passed.
-/

namespace Workflow.Faults.OnMainHolds

open Workflow Workflow.LackingRules Workflow.Witnesses.OwnHeadRead

/-- `inputsDone` as it stood: each need done or verifying. -/
def oldInputsDone (tasks : List Task) (t : Task) : Bool :=
  t.needs.all fun id => (taskOf tasks id).2 && isDone (taskOf tasks id).1

/-- The control: on `dependent`, `c` stands as on main; the old reading holds `e`, the copy's does not; the copy's
settle makes `e` done and leaves `c` passed. -/
theorem control :
    standsOnMain (dependent.tasks.getD 1 default) = true ∧
    oldInputsDone dependent.tasks (dependent.tasks.getD 2 default) = false ∧
    inputsDone dependent.tasks (dependent.tasks.getD 2 default) = true ∧
    oldInputsDone (dependent.tasks.set 1 { dependent.tasks.getD 1 default with state := TaskDone })
      (dependent.tasks.getD 2 default) = true ∧
    ((step dependent (NewSettle 100)).1.tasks.getD 2 default).state = TaskDone ∧
    ((step dependent (NewSettle 100)).1.tasks.getD 1 default).state = TaskPassed := by
  decide +kernel

/-- `inputsDone_holds_no_dependent` refuses the old reading: `c` stands as on main, and `e` reads its inputs done only
where `c` is done. -/
theorem refutes : ¬ HoldsNoDependent oldInputsDone := by
  intro h
  obtain ⟨hs, hold, -, hdone, -, -⟩ := control
  have := h dependent.tasks 1 (dependent.tasks.getD 2 default) (by decide) hs
  rw [hdone, hold] at this
  exact absurd this (by decide)

/-- info: 'Workflow.Faults.OnMainHolds.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control
/-- info: 'Workflow.Faults.OnMainHolds.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes

end Workflow.Faults.OnMainHolds
