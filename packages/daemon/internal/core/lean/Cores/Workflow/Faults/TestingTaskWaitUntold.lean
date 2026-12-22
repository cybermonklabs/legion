import Cores.Workflow.TestingLaws
import Cores.Workflow.Witnesses.Testing

/-!
# TestingTaskWaitUntold: a wait-bound that leaves no mark while the report's task waits for its agent

`plant` is the copy's `testingEventStep` with the told records left as they were. On `Witnesses.Testing.agentPasses`
`a`'s report stands while `a` waits for its agent, and the bound of its wait arrives: the copy marks the report's tell
and the plant marks nothing (`controls`), so `task_wait_bound_marks` stated over the plant is false (`refutes`).
-/

namespace Workflow.Faults.TestingTaskWaitUntold

open Workflow Workflow.TestingRules Workflow.Witnesses.Testing

def plant (st : Stepping) (ti : Nat) (e : TestingEvent) : Bool × Stepping :=
  let r := testingEventStep st ti e
  (r.1, { r.2 with s.told := st.s.told })

/-- The report's key, under which the copy marks the tell. -/
def mark : Told := { kind := ToldTestingBound, key := testingReportKey agentPasses.s agentTask rowWaiting }

/-- At the bound of `a`'s wait the copy marks the tell; the plant marks nothing. -/
theorem controls : mark ∈ (testingEventStep agentPasses 0 { cause := CauseWaitBound, wait := waitA }).2.s.told ∧
    (plant agentPasses 0 { cause := CauseWaitBound, wait := waitA }).2.s.told = [] := by
  decide +kernel

theorem refutes : ¬ TaskWaitBoundMarks plant := by
  intro h
  have := (h agentPasses 0 waitA (by decide +kernel) (by decide +kernel) (by decide +kernel) (by decide +kernel)
    (by decide +kernel) (by decide +kernel)).2.2.1
  revert this
  decide +kernel

/-- info: 'Workflow.Faults.TestingTaskWaitUntold.controls' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms controls
/-- info: 'Workflow.Faults.TestingTaskWaitUntold.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes

end Workflow.Faults.TestingTaskWaitUntold
