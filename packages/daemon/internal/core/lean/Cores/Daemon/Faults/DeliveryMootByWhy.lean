import Cores.Daemon.DeliveryC5
import Cores.Delivery.Faults.C5Common

/-!
# Planted fault: the delivery core moots by its producer's own words

The rule of the delivery Go before `core.Withdrawal` (044e1b57): a withdrawn task's deliver
obligation is mooted by the producer's reason, here "the plan changed", which the table does not
read as a withdrawal, so `StepDelivery` left its entry open (127 of 183 delivery moots on the fixed
seeds). At the withdrawal of `T1` it refutes `delivery_moots_withdraw`; the unchanged copy moots by
`task_withdrawn` there, which the table takes.
-/

namespace Daemon.Faults.DeliveryMootByWhy

open Delivery Delivery.Witness Delivery.Faults.C5

def stepF : Delivery.StepFn := rewrite fun _ e r =>
  (r.1, r.2.map fun x =>
    if x.kind == EffectMoot then { x with moot := { x.moot with by_ := e.withdrawn.why } } else x)

/-- `delivery_moots_withdraw`, stated for a step function. -/
def MootsWithdraw (f : Delivery.StepFn) : Prop :=
  ∀ l s e, ∀ x ∈ (f l s e).2, x.kind = EffectMoot → Daemon.withdrawing x.moot.by_ = true

theorem holds : MootsWithdraw Delivery.step := Daemon.delivery_moots_withdraw

set_option maxRecDepth 100000 in
theorem refutes : ¬ MootsWithdraw stepF := by
  intro h
  have := h defaults (Delivery.runOf stepF defaults default oneTask) withdrawT1
  revert this
  decide +kernel

set_option maxRecDepth 100000 in
theorem valid :
    let r := Delivery.step defaults (Delivery.runOf Delivery.step defaults default oneTask) withdrawT1
    (r.2.filter (·.kind == EffectMoot)).length = 1 ∧
      ∀ x ∈ r.2, x.kind = EffectMoot → Daemon.withdrawing x.moot.by_ = true := by
  decide +kernel

/-- info: 'Daemon.Faults.DeliveryMootByWhy.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes
/-- info: 'Daemon.Faults.DeliveryMootByWhy.valid' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms valid

end Daemon.Faults.DeliveryMootByWhy
