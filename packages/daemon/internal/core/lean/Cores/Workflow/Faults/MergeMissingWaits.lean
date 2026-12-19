import Cores.Workflow.GateLackRules
import Cores.Workflow.Witnesses.ReachMergeMissing

namespace Workflow.Faults.MergeMissingWaits

open Workflow Workflow.Rows Workflow.SettleAttest Workflow.LackingRules Workflow.UnreadRules Workflow.GateLackRules
open Workflow.Witnesses.ReachMergeMissing

/-- The rejoin condition before missing attestation heads were handled. -/
def rejoinsBefore (s : State) (t : Task) : Bool :=
  s.attests && !s.lingers && !onMain t &&
    (t.state == TaskPassed || t.state == TaskRunning && t.wait == WaitAttestation && merges t) &&
    !implements t && unreadable s t

/-- The former last settle pass, used as the planted fault. -/
def lackBeforePass (st : Stepping) : Stepping := Id.run do
  if !st.s.attests || st.s.lingers then
    return st
  let s0 := st.s
  let mut st := st
  for t in s0.tasks do
    let u := st.s.tasks.getD (taskIndex st.s.tasks t.id).1 default
    if returnsLacking s0 t && lastImplementation u != 0 then
      st := returnInput st t.id (lastImplementation u) (lackingWhy s0 t u) default
    else if rejoinsBefore s0 t then
      st := rejoinAttester st (taskIndex st.s.tasks t.id).1
  return st

def stalled : Stepping := { s := readOf r1 answer, effects := [], «at» := 300 }

theorem stalled_contract : Contract stalled.s := by
  unfold Contract ImplementsAtSteps
  decide +kernel

/-- The real pass rejoins the task; the former pass leaves it waiting. -/
theorem control :
    LackGateAttesterCase stalled.s (stalled.s.tasks.getD 2 default) ∧
      (returnLacking stalled).s.tasks.getD 2 default = Rejoined (stalled.s.tasks.getD 2 default) ∧
      (lackBeforePass stalled).s.tasks.getD 2 default = stalled.s.tasks.getD 2 default ∧
      Rejoined (stalled.s.tasks.getD 2 default) ≠ stalled.s.tasks.getD 2 default := by
  refine ⟨?_, ?_, ?_, ?_⟩ <;> decide +kernel

theorem refutes : ¬ RejoinsIn LackGateAttesterCase lackBeforePass := by
  intro h
  obtain ⟨hu, -, hs, hne⟩ := control
  have hr := h stalled stalled_contract 2 (by decide +kernel) hu
  rw [hs] at hr
  exact hne hr.symm

/-- info: 'Workflow.Faults.MergeMissingWaits.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control
/-- info: 'Workflow.Faults.MergeMissingWaits.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes

end Workflow.Faults.MergeMissingWaits
