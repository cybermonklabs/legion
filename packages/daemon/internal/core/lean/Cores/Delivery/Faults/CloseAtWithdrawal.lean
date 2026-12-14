import Cores.Delivery.Faults.C5Common

/-!
# Planted fault: a withdrawal closes the obligation as if its work were done

The faulted step ends a withdrawn task's deliver obligation by a Close, not a Moot: the composed
step would count withdrawn work as delivered. At the withdrawal of `T1` it refutes
`delivery_close_at_outcome`; the unchanged copy moots the obligation there and closes nothing.
-/

namespace Delivery.Faults.CloseAtWithdrawal

open Delivery Delivery.Witness Delivery.Faults.C5

def stepF : StepFn := rewrite fun _ _ r =>
  (r.1, r.2.map fun x =>
    if x.kind == EffectMoot then
      { x with kind := EffectClose, close := ⟨x.moot.kind, x.moot.subject, x.moot.episode, "withdrawn"⟩ }
    else x)

set_option maxRecDepth 100000 in
theorem refutes : ¬ CloseAtOutcome stepF := by
  intro h
  have := h defaults (runOf stepF defaults default oneTask) withdrawT1 (reach_runOf _ _ _ _ Reach.init)
  revert this
  decide +kernel

set_option maxRecDepth 100000 in
theorem valid :
    let r := step defaults (runOf step defaults default oneTask) withdrawT1
    (r.2.filter (·.kind == EffectMoot)).length = 1 ∧ ∀ x ∈ r.2, x.kind = EffectClose → CloseAt withdrawT1 x.close := by
  decide +kernel

/-- info: 'Delivery.Faults.CloseAtWithdrawal.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes
/-- info: 'Delivery.Faults.CloseAtWithdrawal.valid' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms valid

end Delivery.Faults.CloseAtWithdrawal
