import Cores.Workflow.LackingRules

/-!
# GateWaits: a task that merges waits at the merge's gate forever on a read that lacks an input

LEGION's decision of 2026-12-16 22:53Z: a task that merges and waits for attestation at the merge's gate, whose own
head's read lacks an input, has not merged; it returns to its last implementation step as a passed task does, and the
gate opens only after a read of its new head finds every input. Before it, the gate stayed shut on the read and the
task waited there forever: `passedOnlyPass` is the return pass that returns passed tasks alone. On `gateLacking` (`m`
merges, needs `a`, waits at the gate, the read of its head `h` lacking `a`) it leaves `m` waiting.

`refutes` reads `ReturnsLacking`; `control`: the copy's pass returns `m` to its implementation step, running, its count
of returns raised, waiting for nothing; the plant leaves `m` waiting for attestation at the gate.
-/

namespace Workflow.Faults.GateWaits

open Workflow Workflow.LackingRules Workflow.Rows Workflow.Witnesses.OwnHeadRead

/-- The return pass of passed tasks alone. -/
def passedOnlyPass (st : Stepping) : Stepping := Id.run do
  if !st.s.attests || st.s.lingers then
    return st
  let s0 := st.s
  let mut st := st
  for t in s0.tasks do
    let u := st.s.tasks.getD (taskIndex st.s.tasks t.id).1 default
    if returnsLacking s0 t && t.state == TaskPassed && lastImplementation u != 0 then
      st := returnInput st t.id (lastImplementation u) (lackingWhy s0 t u) default
  return st

def gateCase : Stepping := { s := gateLacking, effects := [], «at» := 100 }

theorem gateCase_contract : Contract gateCase.s := by
  unfold Contract ImplementsAtSteps
  decide +kernel

/-- The control: the pass returns `m`, which the copy's pass returns to its implementation step, running, its count of
returns raised and waiting for nothing; the plant leaves `m` waiting for attestation. -/
theorem control :
    returnsLacking gateCase.s (gateCase.s.tasks.getD 1 default) = true ∧
    ((returnLacking gateCase).s.tasks.getD 1 default).state = TaskRunning ∧
    ((returnLacking gateCase).s.tasks.getD 1 default).pass = 1 ∧
    ((returnLacking gateCase).s.tasks.getD 1 default).wait = "" ∧
    ((passedOnlyPass gateCase).s.tasks.getD 1 default).wait = WaitAttestation ∧
    ((passedOnlyPass gateCase).s.tasks.getD 1 default).pass = 0 := by
  decide +kernel

/-- `returnLacking_returns` refuses the plant: `m` is in the return's case and the plant leaves its count of returns as
it was. -/
theorem refutes : ¬ ReturnsLacking passedOnlyPass := by
  intro h
  obtain ⟨hr, -, -, -, -, hp⟩ := control
  obtain ⟨hk, -, -⟩ := (h gateCase gateCase_contract (by decide +kernel) 1 (by decide) hr).1 (by decide +kernel)
  have := congrArg (fun k : String × Int64 × Int64 × List LineStep => k.2.2.1) hk
  simp only [key] at this
  rw [hp] at this
  exact absurd this (by decide +kernel)

/-- info: 'Workflow.Faults.GateWaits.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control
/-- info: 'Workflow.Faults.GateWaits.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes

end Workflow.Faults.GateWaits
