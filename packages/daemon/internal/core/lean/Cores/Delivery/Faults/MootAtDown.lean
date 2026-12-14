import Cores.Delivery.Faults.C5Common

/-!
# Planted fault: a session's end drops its agent's deliver obligations

The faulted step moots every deliver obligation when an agent's session goes down, as a stop that
drops the waits it holds: a crash would withdraw work nobody withdrew. At the worker's `down` it
refutes `delivery_moot_at_withdrawing`; the unchanged copy keeps the obligation there and moots
nothing.
-/

namespace Delivery.Faults.MootAtDown

open Delivery Delivery.Witness Delivery.Faults.C5

def stepF : StepFn := rewrite fun _ e r =>
  if e.kind == EventDown then
    (r.1.owed.filter (·.kind == KindDeliver)).foldl
      (fun r o => appended r (mootEffect ⟨o.kind, o.subject, o.episode, Core.TaskStopped⟩))
      ({ r.1 with owed := r.1.owed.filter (·.kind != KindDeliver) }, r.2)
  else r

set_option maxRecDepth 100000 in
theorem refutes : ¬ MootAtWithdrawing stepF := by
  intro h
  have := h defaults (runOf stepF defaults default oneTask) downWorker (reach_runOf _ _ _ _ Reach.init)
  revert this
  decide +kernel

set_option maxRecDepth 100000 in
theorem valid :
    let r := step defaults (runOf step defaults default oneTask) downWorker
    r.1.owed.length = 1 ∧ ∀ x ∈ r.2, x.kind = EffectMoot → MootAt downWorker x.moot := by
  decide +kernel

/-- info: 'Delivery.Faults.MootAtDown.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes
/-- info: 'Delivery.Faults.MootAtDown.valid' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms valid

end Delivery.Faults.MootAtDown
