import Cores.Workflow.UnreadRules
import Cores.Workflow.Witnesses.UnreadReturn

/-!
# GateUnreadWaits: a task at its merge's gate the settle cannot read waits there forever

LEGION's decision of 2026-12-17 08:05Z: a task that merges, waiting for attestation at its merge's gate, its own pull
request not merged to main, with no run in the current generation, returns to its last implementation step through the
ordinary start, as a passed task the settle cannot read does (06:33Z). Before it, the pass returned only a passed task it
cannot read (`passedUnreadPass`, the copy at 258c61b6): the gate stays shut (no read of the task's head stands), the read
is never asked (`queueAttestationRead` finds no run), and the pass does not return the task, so the `Settle` leaves it
waiting at the gate forever. On `gateCase` (`Witnesses.UnreadReturn.gateNoRun`: `m` merges, needs `a`, waits at its
gate, its pull request open at `h`, no read of `h`, no run of `m`) the plant leaves `m` waiting.

`refutes` reads `ReturnsIn UnreadGateCase` (`gate_unread_returns`); `control`: `m` is in the decided case, the copy's
pass returns it, running and its count of returns raised, and the plant leaves it waiting for attestation, its count of
returns as it was.
-/

namespace Workflow.Faults.GateUnreadWaits

open Workflow Workflow.UnreadRules Workflow.LackingRules Workflow.Rows Workflow.Witnesses.UnreadReturn

/-- The pass's return case at 06:33Z: a task whose own head's read lacks an input, passed or at the merge's gate, or a
passed task that implements and that the settle cannot read. It no longer asks that the tree not linger: LEGION's
decision of 2026-12-17 22:45Z removed the lingering tree. -/
def passedUnreadReturns (s : State) (t : Task) : Bool :=
  s.attests && !onMain t &&
    (readLacksInput s t && (t.state == TaskPassed || t.state == TaskRunning && t.wait == WaitAttestation && merges t) ||
      implements t && unreadable s t && t.state == TaskPassed)

/-- The settle's last pass at 06:33Z: the returns of `passedUnreadReturns`, and no rejoin. -/
def passedUnreadPass (st : Stepping) : Stepping := Id.run do
  if !st.s.attests then
    return st
  let s0 := st.s
  let mut st := st
  for t in s0.tasks do
    let u := st.s.tasks.getD (taskIndex st.s.tasks t.id).1 default
    if passedUnreadReturns s0 t && lastImplementation u != 0 then
      st := returnInput st t.id (lastImplementation u) (lackingWhy s0 t u) default
  return st

def gateCase : Stepping := { s := gateNoRun, effects := [], «at» := 100 }

theorem gateCase_contract : Contract gateCase.s := by
  unfold Contract ImplementsAtSteps
  decide +kernel

/-- The control: `m` is in the decided case; the copy's pass returns it, running and its count of returns raised; the
plant leaves it waiting for attestation and changes nothing. -/
theorem control :
    UnreadGateCase gateCase.s (gateCase.s.tasks.getD 1 default) ∧
    ((returnLacking gateCase).s.tasks.getD 1 default).state = TaskRunning ∧
    ((returnLacking gateCase).s.tasks.getD 1 default).pass = 1 ∧
    (passedUnreadPass gateCase).s = gateCase.s ∧ (passedUnreadPass gateCase).effects = [] ∧
    ((passedUnreadPass gateCase).s.tasks.getD 1 default).wait = WaitAttestation ∧
    ((passedUnreadPass gateCase).s.tasks.getD 1 default).pass = 0 := by
  decide +kernel

/-- `gate_unread_returns` refuses the plant: `m` is in the decided case and the plant leaves its count of returns as
it was. -/
theorem refutes : ¬ ReturnsIn UnreadGateCase passedUnreadPass := by
  intro h
  obtain ⟨hu, -, -, -, -, -, hp⟩ := control
  obtain ⟨hk, -, -⟩ := h gateCase gateCase_contract 1 (by decide) hu
  have := congrArg (fun k : String × Int64 × Int64 × List LineStep => k.2.2.1) hk
  simp only [key] at this
  rw [hp] at this
  exact absurd this (by decide +kernel)

/-- info: 'Workflow.Faults.GateUnreadWaits.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control
/-- info: 'Workflow.Faults.GateUnreadWaits.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes

end Workflow.Faults.GateUnreadWaits
