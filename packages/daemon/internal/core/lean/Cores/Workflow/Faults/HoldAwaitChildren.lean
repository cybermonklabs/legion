import Cores.Workflow.Faults.HoldsToday

/-! # A phase held for an open child

INFRA-3570 R29 removes the hold of a phase start on a one-task plan while Dispatch shows an open child. -/
namespace Workflow.Faults.HoldAwaitChildren
open Workflow Workflow.NoObsoleteHold Workflow.Faults.HoldsToday

def plant : State → Event → State × List Effect := stepToday { openChildren := ["LEG-4"] }
def t0 : Task :=
  { (default : Task) with id := "t", line := [implStep, testStep], «at» := 1, state := TaskRunning }
def s0 : State :=
  { (default : State) with
    issue := "LEG-1", tree := "LEG-1", generation := 1, owner := "LEG-1/architect", pullRequest := openPull,
    tasks := [t0], runs := [implRun "t"], rows := [implRow "t"] }

theorem s0_contract : HoldContract s0 := by
  refine ⟨?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_⟩ <;> decide +kernel

/-- The copy enters the testing step without an obsolete hold. -/
theorem control : NoObsoleteHold s0 ∧ NoObsoleteHold (fact1 step s0 (pullAt "t")) ∧
    ((fact1 step s0 (pullAt "t")).tasks.getD 0 default).state = TaskRunning ∧
    ((fact1 step s0 (pullAt "t")).tasks.getD 0 default).«at» = 2 := by
  decide +kernel

/-- The plant leaves the task awaiting its children. -/
theorem fires : ((fact1 plant s0 (pullAt "t")).tasks.getD 0 default).state = TaskAwaitingChildren ∧
    ¬ NoObsoleteHoldExcept (fact1 plant s0 (pullAt "t")) := by
  decide +kernel

theorem refutes : ¬ FactKeepsNoObsoleteHoldExcept plant :=
  refutes_of s0_contract (by decide) (by decide +kernel) (by decide) (by decide +kernel) (by decide +kernel)
    (by decide +kernel) fires.2

/-- info: 'Workflow.Faults.HoldAwaitChildren.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control
/-- info: 'Workflow.Faults.HoldAwaitChildren.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes
end Workflow.Faults.HoldAwaitChildren
