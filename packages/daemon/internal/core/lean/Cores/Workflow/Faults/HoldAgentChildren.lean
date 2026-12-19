import Cores.Workflow.Faults.HoldsToday

/-! # A held start held by children

INFRA-3570 R29 removes the loader's children-held mark that prevented a free agent's held start. -/
namespace Workflow.Faults.HoldAgentChildren
open Workflow Workflow.NoObsoleteHold Workflow.Faults.HoldsToday

def plant : State → Event → State × List Effect := stepToday { childrenHeld := ["w"] }
def b0 : Task := { (default : Task) with id := "b", line := [implStep], «at» := 1, state := TaskRunning }
def w0 : Task :=
  { (default : Task) with id := "w", line := [implStep], «at» := 1, state := TaskRunning, wait := WaitAgent }
def held : AgentWaiter :=
  { generation := 1, task := "w", place := 1, role := Implementer, claim := "LEG-1/implementer", agent := "ann",
    claimAgent := "LEG-1/implementer", since := 10, episode := 5,
    start := { (default : Owe) with claim := "LEG-1/implementer", role := Implementer, task := "w", place := 1,
      phase := Implementing } }
def s0 : State :=
  { (default : State) with issue := "LEG-1", tree := "LEG-1", generation := 1, owner := "LEG-1/architect",
    pullRequest := openPull, tasks := [b0, w0], runs := [implRun "b"], rows := [implRow "b"], lastEffect := 5,
    agentWaiters := [held] }

theorem s0_contract : HoldContract s0 := by
  refine ⟨?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_⟩ <;> decide +kernel

/-- The other task finishes and the copy starts the waiting task. -/
theorem control : NoObsoleteHold s0 ∧ NoObsoleteHold (fact1 step s0 (pullAt "b")) ∧
    ((fact1 step s0 (pullAt "b")).tasks.getD 1 default).wait = "" ∧
    ((fact1 step s0 (pullAt "b")).tasks.getD 0 default).state = TaskDone := by
  decide +kernel

/-- The plant leaves the waiting task held after its agent becomes free. -/
theorem fires : ((fact1 plant s0 (pullAt "b")).tasks.getD 1 default).wait = WaitAgent ∧
    ((fact1 plant s0 (pullAt "b")).tasks.getD 0 default).state = TaskDone ∧
    ¬ NoObsoleteHoldExcept (fact1 plant s0 (pullAt "b")) := by
  decide +kernel

theorem refutes : ¬ FactKeepsNoObsoleteHoldExcept plant :=
  refutes_of s0_contract (by decide) (by decide +kernel) (by decide) (by decide +kernel) (by decide +kernel)
    (by decide +kernel) fires.2.2

/-- info: 'Workflow.Faults.HoldAgentChildren.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control
/-- info: 'Workflow.Faults.HoldAgentChildren.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes
end Workflow.Faults.HoldAgentChildren
