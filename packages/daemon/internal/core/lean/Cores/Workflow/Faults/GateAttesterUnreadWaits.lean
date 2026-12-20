import Cores.Workflow.UnreadRules
import Cores.Workflow.Witnesses.Main9982

/-!
# GateAttesterUnreadWaits: a task at its merge's gate that implements nothing and cannot be read waits forever

Main's merged #9982 (22fa0ba1, `workflow/attestation.go:774` and `:800-804`; test
`TestATaskThatMergesWithNoImplementationAndNoStoredRunJoinsAgain`): a task that implements nothing and merges, waiting
for attestation at its gate, which no read can serve, is joined again (`rejoinAttester`). The copy before rejoined only
a passed task (`oldRejoinsUnread`, the pass `passedOnlyPass`): such a task had no implementation step to return to,
its read was never asked (no run), and its gate stayed shut, so the `Settle` left it waiting forever. On `gateCase`
(`Witnesses.Main9982.gateAttesterNoRun`: `m`, a tester that attests `a`, then its merge, waits at its gate with no read
and no run) the plant leaves `m` waiting.

`refutes` reads `RejoinsIn UnreadGateAttesterCase` (`UnreadRules.gate_attester_unread_rejoins`); `control`: `m` is in
the case, the copy's pass rejoins it, and the plant changes nothing.
-/

namespace Workflow.Faults.GateAttesterUnreadWaits

open Workflow Workflow.UnreadRules Workflow.LackingRules Workflow.Rows Workflow.SettleAttest
  Workflow.Witnesses.Main9982

/-- The copy's `rejoinsUnread` before main's 22fa0ba1: a passed task only. -/
def oldRejoinsUnread (s : State) (t : Task) : Bool :=
  s.attests && !s.lingers && !onMain t && t.state == TaskPassed && !implements t && unreadable s t

/-- The settle's last pass with that rejoin. -/
def passedOnlyPass (st : Stepping) : Stepping := Id.run do
  if !st.s.attests || st.s.lingers then
    return st
  let s0 := st.s
  let mut st := st
  for t in s0.tasks do
    let u := st.s.tasks.getD (taskIndex st.s.tasks t.id).1 default
    if returnsLacking s0 t && lastImplementation u != 0 then
      st := returnInput st t.id (lastImplementation u) (lackingWhy s0 t u) default
    else if oldRejoinsUnread s0 t then
      st := rejoinAttester st (taskIndex st.s.tasks t.id).1
  return st

def gateCase : Stepping := { s := gateAttesterNoRun, effects := [], «at» := 100 }

theorem gateCase_contract : Contract gateCase.s := by
  unfold Contract ImplementsAtSteps
  decide +kernel

/-- The control: `m` is in the case; the copy's pass rejoins it; the plant leaves the state as it was. -/
theorem control :
    UnreadGateAttesterCase gateCase.s (gateCase.s.tasks.getD 1 default) ∧
    (returnLacking gateCase).s.tasks.getD 1 default = Rejoined gateAttester ∧
    (passedOnlyPass gateCase).s = gateCase.s ∧ (passedOnlyPass gateCase).effects = [] ∧
    (passedOnlyPass gateCase).s.tasks.getD 1 default = gateAttester ∧ Rejoined gateAttester ≠ gateAttester := by
  decide +kernel

/-- `gate_attester_unread_rejoins` refuses the plant. -/
theorem refutes : ¬ RejoinsIn UnreadGateAttesterCase passedOnlyPass := by
  intro h
  obtain ⟨hu, -, -, -, hp, hne⟩ := control
  have hr := h gateCase gateCase_contract 1 (by decide) hu (by decide +kernel)
  rw [hp] at hr
  exact hne hr.symm

/-- info: 'Workflow.Faults.GateAttesterUnreadWaits.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control
/-- info: 'Workflow.Faults.GateAttesterUnreadWaits.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes

end Workflow.Faults.GateAttesterUnreadWaits
