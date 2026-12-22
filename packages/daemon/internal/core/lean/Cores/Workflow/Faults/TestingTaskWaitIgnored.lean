import Cores.Workflow.TestingLaws
import Cores.Workflow.Witnesses.Testing

/-!
# TestingTaskWaitIgnored: a testing decision that decides a report while its task waits for its agent

`plant` is the copy's `decideTesting` with every wait of a task but its attestation read as none. On
`Witnesses.Testing.agentPasses` `a`'s report stands while `a` waits for its agent, and its states pass: the copy moves
nothing and the plant moves `a` on (`controls`), so `task_wait_decides_nothing` stated over the plant is false
(`refutes`).
-/

namespace Workflow.Faults.TestingTaskWaitIgnored

open Workflow Workflow.TestingRules Workflow.Witnesses.Testing

def plant (st : Stepping) (ti : Nat) (cause : String) : Bool × Stepping :=
  decideTesting
    { st with s.tasks := st.s.tasks.map fun t => if t.wait = WaitAttestation then t else { t with wait := "" } } ti
    cause

/-- While `a` waits for its agent the copy moves nothing; the plant moves `a` on. -/
theorem controls : (decideTesting agentPasses 0 testingCauseReport).1 = false ∧
    (plant agentPasses 0 testingCauseReport).1 = true := by
  decide +kernel

theorem refutes : ¬ TaskWaitDecidesNothing plant := by
  intro h
  have := (h agentPasses 0 testingCauseReport (by decide +kernel) (by decide +kernel) (by decide +kernel)).1
  revert this
  decide +kernel

/-- info: 'Workflow.Faults.TestingTaskWaitIgnored.controls' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms controls
/-- info: 'Workflow.Faults.TestingTaskWaitIgnored.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes

end Workflow.Faults.TestingTaskWaitIgnored
