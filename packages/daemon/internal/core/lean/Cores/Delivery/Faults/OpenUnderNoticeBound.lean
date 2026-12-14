import Cores.Delivery.Faults.C5Common

/-!
# Planted fault: every obligation opens under the notice bound

The faulted step opens a task's deliver obligation under the notice bound, the bound of a notice: the
composed step would then give a task the notice's work limit. On the step that makes `T1` ready, it
refutes `delivery_opens_shaped`; the unchanged copy opens one obligation there, of its shape.
-/

namespace Delivery.Faults.OpenUnderNoticeBound

open Delivery Delivery.Witness Delivery.Faults.C5

def stepF : StepFn := rewrite fun _ _ r =>
  (r.1, r.2.map fun x =>
    if x.kind == EffectOpen then { x with «open» := { x.«open» with workLimit := Core.NoticeBound } } else x)

set_option maxRecDepth 100000 in
theorem refutes : ¬ OpensShaped stepF := by
  intro h
  have := (h defaults (runOf stepF defaults default upPrefix) readyT1 (reach_runOf _ _ _ _ Reach.init)).1
  revert this
  decide +kernel

set_option maxRecDepth 100000 in
theorem valid :
    let r := step defaults (runOf step defaults default upPrefix) readyT1
    (r.2.filter (·.kind == EffectOpen)).length = 1 ∧ ∀ x ∈ r.2, x.kind = EffectOpen → OpenShape x.«open» := by
  decide +kernel

/-- info: 'Delivery.Faults.OpenUnderNoticeBound.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes
/-- info: 'Delivery.Faults.OpenUnderNoticeBound.valid' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms valid

end Delivery.Faults.OpenUnderNoticeBound
