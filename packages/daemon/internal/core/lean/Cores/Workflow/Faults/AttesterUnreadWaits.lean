import Cores.Workflow.UnreadRules
import Cores.Workflow.Witnesses.UnreadReturn

/-!
# AttesterUnreadWaits: a passed attester the settle cannot read waits forever

LEGION's decision of 2026-12-17 08:05Z: a passed task that implements nothing (an attester), with no run in the current
generation, is rejoined through `rejoinAttester` (a new join, its own step runs again), a second action of the settle's
last pass. Before it the pass only returned tasks (`returnsOnlyPass`): an attester has no implementation step to return
to, its read is never asked (`queueAttestationRead` finds no run), and it is not done (no read of its own head stands),
so the `Settle` leaves it passed forever. On `attesterCase` (`Witnesses.UnreadReturn.attesterNoRun`: `t` implements
nothing, attests at its one place, needs `a`, passed at `head-t`, no read of `head-t`, no run of `t`) the plant leaves
`t` passed.

`refutes` reads `RejoinsIn UnreadAttesterCase` (`attester_unread_rejoins`); `control`: `t` is in the decided case, the
copy's pass rejoins it, and the plant leaves it as it was.
-/

namespace Workflow.Faults.AttesterUnreadWaits

open Workflow Workflow.UnreadRules Workflow.LackingRules Workflow.Rows Workflow.SettleAttest
  Workflow.Witnesses.UnreadReturn

/-- The settle's last pass with its returns and no rejoin. -/
def returnsOnlyPass (st : Stepping) : Stepping := Id.run do
  if !st.s.attests || st.s.lingers then
    return st
  let s0 := st.s
  let mut st := st
  for t in s0.tasks do
    let u := st.s.tasks.getD (taskIndex st.s.tasks t.id).1 default
    if returnsLacking s0 t && lastImplementation u != 0 then
      st := returnInput st t.id (lastImplementation u) (lackingWhy s0 t u) default
  return st

def attesterCase : Stepping := { s := attesterNoRun, effects := [], «at» := 100 }

theorem attesterCase_contract : Contract attesterCase.s := by
  unfold Contract ImplementsAtSteps
  decide +kernel

/-- The control: `t` is in the decided case; the copy's pass rejoins it; the plant leaves it as it was and changes
nothing. -/
theorem control :
    UnreadAttesterCase attesterCase.s (attesterCase.s.tasks.getD 1 default) ∧
    (returnLacking attesterCase).s.tasks.getD 1 default = Rejoined tTask ∧
    (returnsOnlyPass attesterCase).s = attesterCase.s ∧ (returnsOnlyPass attesterCase).effects = [] ∧
    (returnsOnlyPass attesterCase).s.tasks.getD 1 default = tTask ∧ Rejoined tTask ≠ tTask := by
  decide +kernel

/-- `attester_unread_rejoins` refuses the plant: `t` is in the decided case and the plant leaves it as it was. -/
theorem refutes : ¬ RejoinsIn UnreadAttesterCase returnsOnlyPass := by
  intro h
  obtain ⟨hu, -, -, -, hp, hne⟩ := control
  have hr := h attesterCase attesterCase_contract 1 (by decide) hu (by decide +kernel)
  rw [hp] at hr
  exact hne hr.symm

/-- info: 'Workflow.Faults.AttesterUnreadWaits.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control
/-- info: 'Workflow.Faults.AttesterUnreadWaits.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes

end Workflow.Faults.AttesterUnreadWaits
