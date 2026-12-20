import Cores.Workflow.Witnesses.GateUnreadable
import Cores.Workflow.Witnesses.UnreadReturn

/-!
# GateUnreadableWaits: a merging task that implements nothing, unreadable at its gate, waits there forever

LEGION's decision of 2026-12-18 08:34Z (#10082): the settle's last pass rejoins a task that merges, implements nothing
and waits for attestation at its merge's gate, its needs done, no read of its own head standing and no run of it at its
place in the current generation (`GateUnreadRules.lean`). Before it, the pass rejoined only such a passed task
(`passedRejoinPass`, the copy at e35f4e35): the gate's read names the run's entry, so none is asked, the gate stays
shut, the pass returns only a task that implements, and the `Settle` leaves the task waiting at its gate forever. On
`gateCase` (the sheet's `unreadableGate`, `Witnesses/GateUnreadable.lean`) the plant leaves `m` waiting and changes
nothing. It is infra-6532/gate-unreadable's (6edb9578) plant `Faults/GateAttesterUnreadWaits.lean`, renamed here: that
name is main's #9982 plant of the same rule (`Faults/GateAttesterUnreadWaits.lean`, which refutes
`UnreadRules.gate_attester_unread_rejoins` with main's pass before 22fa0ba1).

`refutes` reads `RejoinsIn UnreadGateAttesterCase` (`gate_attester_unread_rejoins`). `control`: `m` is in the decided
case, the copy's pass rejoins it, and the plant leaves the stepping as it was; on the state of 2026-12-17 08:05Z
(`Witnesses.UnreadReturn.attesterNoRun`, a passed attester with no run) the plant is the copy's pass, state and effects,
so the plant differs from the copy only in the decided case.
-/

namespace Workflow.Faults.GateUnreadableWaits

open Workflow Workflow.SettleAttest Workflow.UnreadRules Workflow.GateUnreadRules Workflow.Rows
  Workflow.Witnesses.GateUnreadable

def gateCase : Stepping := { s := unreadableGate, effects := [], «at» := 300 }

theorem gateCase_contract : Contract gateCase.s := by
  unfold Contract ImplementsAtSteps
  decide +kernel

/-- The state of 2026-12-17 08:05Z: `a` done and the attester `t` passed, no run of `t`. -/
def attesterCase : Stepping := { s := Witnesses.UnreadReturn.attesterNoRun, effects := [], «at» := 100 }

/-- The control: `m` is in the decided case; the copy's pass rejoins it; the plant leaves the stepping as it was; and
on the passed attester of 08:05Z the plant is the copy's pass. -/
theorem control :
    GateUnreadRules.UnreadGateAttesterCase gateCase.s (gateCase.s.tasks.getD 0 default) ∧
    gateCase.s.tasks.getD 0 default = unreadMerge ∧
    (returnLacking gateCase).s.tasks.getD 0 default = Rejoined unreadMerge ∧
    (passedRejoinPass gateCase).s = gateCase.s ∧ (passedRejoinPass gateCase).effects = [] ∧
    Rejoined unreadMerge ≠ unreadMerge ∧
    (passedRejoinPass attesterCase).s = (returnLacking attesterCase).s ∧
    (passedRejoinPass attesterCase).effects = (returnLacking attesterCase).effects ∧
    (returnLacking attesterCase).s.tasks.getD 1 default = Rejoined Witnesses.UnreadReturn.tTask := by
  decide +kernel

/-- `gate_attester_unread_rejoins` refuses the plant: `m` is in the decided case and the plant leaves it as it was. -/
theorem refutes : ¬ RejoinsIn GateUnreadRules.UnreadGateAttesterCase passedRejoinPass := by
  intro h
  obtain ⟨hu, hget, -, hs, -, hne, -⟩ := control
  have hr := h gateCase gateCase_contract 0 (by decide +kernel) hu (by decide +kernel)
  rw [hs, hget] at hr
  exact hne hr.symm

/-- info: 'Workflow.Faults.GateUnreadableWaits.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control
/-- info: 'Workflow.Faults.GateUnreadableWaits.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes

end Workflow.Faults.GateUnreadableWaits
