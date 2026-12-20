import Cores.Workflow.Faults.HoldAgentChildren

/-! # A lingering tree holds a free agent

INFRA-3570 R41 removes the lingering tree's refusal to start held work. -/
namespace Workflow.Faults.HoldLinger
open Workflow Workflow.NoObsoleteHold Workflow.Faults.HoldsToday Workflow.Faults.HoldAgentChildren

def plant : State → Event → State × List Effect := stepToday { lingers := true }
def s0 : State :=
  { (default : State) with
    issue := "LEG-1", tree := "LEG-1", generation := 1, owner := "LEG-1/architect",
    tasks := [w0], lastEffect := 5, agentWaiters := [held] }

theorem s0_contract : HoldContract s0 := by
  refine ⟨?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_⟩ <;> decide +kernel

/-- The copy starts the task waiting for the free agent. -/
theorem control : NoObsoleteHold (fact1 step s0 (NewSettle 100)) ∧
    ((fact1 step s0 (NewSettle 100)).tasks.getD 0 default).wait = "" := by
  decide +kernel

/-- The plant leaves the task waiting for the free agent. -/
theorem fires : ((fact1 plant s0 (NewSettle 100)).tasks.getD 0 default).wait = WaitAgent ∧
    ¬ NoObsoleteHoldExcept (fact1 plant s0 (NewSettle 100)) := by
  decide +kernel

theorem refutes : ¬ FactKeepsNoObsoleteHoldExcept plant :=
  refutes_of s0_contract (by decide) (by decide +kernel) (by decide) (by decide +kernel) (by decide +kernel)
    (by decide +kernel) fires.2

/-- info: 'Workflow.Faults.HoldLinger.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control
/-- info: 'Workflow.Faults.HoldLinger.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes
end Workflow.Faults.HoldLinger
