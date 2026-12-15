import Cores.Delivery.Witnesses

/-!
# Planted fault: a task past the queue with no render

The faulted step removes every render effect and keeps the copy's next state: a task goes from the
queue to rendering, and nothing renders it, so it waits for an effect no executor runs. Its state
after each step is the copy's, so the first clause of `send_not_held_by_other_claim` holds for it.
On the witness sequence, the step that makes the worker's task `T1` ready takes `T1` out of the
queue with no render, so the second clause fails; the unchanged copy emits `T1`'s render at the
same step (`valid`).
-/

namespace Delivery.Faults.DropRender

open Delivery Delivery.Witness

instance (fx : List Effect) (u : Task) : Decidable (SendBegun fx u) := by unfold SendBegun; infer_instance
instance (s : State) (u : Task) : Decidable (LeftQueue s u) := by unfold LeftQueue; infer_instance

/-- The copy's step with every render effect removed; the next state is the copy's. -/
def stepF : StepFn := fun l s e =>
  let r := step l s e
  (r.1, r.2.filter (·.kind != EffectRender))

set_option maxRecDepth 100000 in
/-- The step that makes `T1` ready takes it out of the queue, to rendering, and emits no render. -/
theorem refutes : ¬ SendNotHeld stepF := by
  intro h
  have := (h defaults (runOf stepF defaults default otherBusy) firstTask (reach_runOf _ _ _ _ Reach.init)).2.1
  revert this
  decide +kernel

set_option maxRecDepth 100000 in
/-- The unchanged copy at the same step: `T1` leaves the queue to rendering, the step emits its render
with the id `T1` waits for, and every task the step takes out of the queue has its send begun. -/
theorem valid :
    let r := step defaults busyState firstTask
    (∃ u ∈ r.1.tasks, u.id = "T1" ∧ u.phase = TaskRendering ∧ LeftQueue busyState u ∧
      ∃ x ∈ r.2, x.id = u.effect ∧ x.kind = EffectRender ∧ x.render = ⟨worker, "T1", u.inv.id⟩) ∧
    ∀ u ∈ r.1.tasks, LeftQueue busyState u → SendBegun r.2 u := by
  decide +kernel

/-- info: 'Delivery.Faults.DropRender.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes
/-- info: 'Delivery.Faults.DropRender.valid' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms valid

end Delivery.Faults.DropRender
