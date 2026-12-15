import Cores.Delivery.Faults.C5Common

/-!
# Planted fault: Envoy's acceptance of a publish carries the notice

The faulted step reports a notice carried when Envoy accepts its publish, before any turn of the
recipient showed it: the rule behind L19, where an accepted message counted as told. At an accepted
publish it refutes `delivery_carried_only_at_show`; the unchanged copy reports nothing carried there.
-/

namespace Delivery.Faults.CarriedAtAcceptance

open Delivery Delivery.Witness Delivery.Faults.C5

def stepF : StepFn := rewrite fun _ e r =>
  if e.kind == EventPublished && e.published.outcome == PublishAccepted then
    appended r (noticeCarriedEffect ⟨"N1", worker, 1, "", 0⟩)
  else r

set_option maxRecDepth 100000 in
theorem refutes : ¬ CarriedOnlyAtShow stepF := by
  intro h
  have := h defaults (runOf stepF defaults default oneTask) acceptedPublish (reach_runOf _ _ _ _ Reach.init)
  revert this
  decide +kernel

set_option maxRecDepth 100000 in
theorem valid :
    let r := step defaults (runOf step defaults default oneTask) acceptedPublish
    ∀ x ∈ r.2, x.kind ≠ EffectNoticeCarried := by
  decide +kernel

/-- info: 'Delivery.Faults.CarriedAtAcceptance.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes
/-- info: 'Delivery.Faults.CarriedAtAcceptance.valid' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms valid

end Delivery.Faults.CarriedAtAcceptance
