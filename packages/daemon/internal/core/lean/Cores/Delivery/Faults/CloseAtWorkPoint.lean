import Cores.Delivery.Faults.C5Common

/-!
# Planted fault: the work point ends its obligation

The faulted step closes an obligation at its work point, as a core that keeps a timer of its own and
ends the wait when it runs out: the owner would never be told. At `T1`'s work point it refutes
`delivery_work_point_keeps`; the unchanged copy keeps the obligation there and ends nothing.
-/

namespace Delivery.Faults.CloseAtWorkPoint

open Delivery Delivery.Witness Delivery.Faults.C5

def stepF : StepFn := rewrite fun _ e r =>
  if e.kind == EventWorkPoint then
    match r.1.owed.find? (fun o => o.kind == e.workPoint.kind && o.subject == e.workPoint.subject) with
    | some o =>
      appended ({ r.1 with owed := r.1.owed.filter (· != o) }, r.2) (closeEffect ⟨o.kind, o.subject, o.episode, "expired"⟩)
    | none => r
  else r

set_option maxRecDepth 100000 in
theorem refutes : ¬ WorkPointKeeps stepF := by
  intro h
  have := (h defaults (runOf stepF defaults default oneTask) workPointT1 (reach_runOf _ _ _ _ Reach.init) rfl).1
  revert this
  decide +kernel

set_option maxRecDepth 100000 in
theorem valid :
    let r := step defaults (runOf step defaults default oneTask) workPointT1
    r.1.owed.length = 1 ∧ ∀ x ∈ r.2, x.kind ≠ EffectClose ∧ x.kind ≠ EffectMoot := by
  decide +kernel

/-- info: 'Delivery.Faults.CloseAtWorkPoint.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes
/-- info: 'Delivery.Faults.CloseAtWorkPoint.valid' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms valid

end Delivery.Faults.CloseAtWorkPoint
