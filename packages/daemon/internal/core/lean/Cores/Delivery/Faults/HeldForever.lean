import Cores.Delivery.Faults.L14

/-!
# Planted fault: L14's hold, kept with no deadline

`stepF` is the L14 fault's step `Faults.L14.stepHeld` followed by `park`: each task still queued
after the step waits until `Int64.maxValue`, a hold with no deadline, as L14's "a running report arms
no deadline". A task is ready only once its send time has come, so the parked task hides from the
first clause of `send_not_held_by_other_claim`; at the one time with no later time the step is the
copy's. On the witness sequence, the step that makes the worker's phase task ready behind the
reviewer's turn parks it, so the third clause, that a task waits to be sent only by a rule's time,
fails; the unchanged copy sends the task at the same step and meets the clause (`valid`).
-/

namespace Delivery.Faults.HeldForever

open Delivery Delivery.Witness Delivery.Faults.L14

instance (l : Limits) (s s' : State) : Decidable (SendWaitsByRule l s s') := by
  unfold SendWaitsByRule; infer_instance

/-- Every task still queued waits until the last time. -/
def park (s : State) : State :=
  { s with tasks := s.tasks.map fun u => if u.phase = TaskQueued then { u with sendAt := Int64.maxValue } else u }

/-- The held step with its queued tasks parked, but at the last time. -/
def stepF : StepFn := fun l s e =>
  if (stepHeld l s e).1.now = Int64.maxValue then step l s e else (park (stepHeld l s e).1, (stepHeld l s e).2)

set_option maxRecDepth 100000 in
/-- The step that makes the worker's phase task ready parks it at the last time, which no rule sets. -/
theorem refutes : ¬ SendNotHeld stepF := by
  intro h
  have := (h defaults (runOf stepF defaults default otherBusy) phaseTask (reach_runOf _ _ _ _ Reach.init)).2.2.1
  revert this
  decide +kernel

set_option maxRecDepth 100000 in
/-- The unchanged copy at the same step, from the state the refutation starts from: it sends the
phase task, and every task waits to be sent only by a rule's time. -/
theorem valid :
    runOf stepF defaults default otherBusy = busyState ∧
      (let r := step defaults busyState phaseTask
       InFlight r.1 worker ∧ SendWaitsByRule defaults busyState r.1) := by
  decide +kernel

/-- info: 'Delivery.Faults.HeldForever.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes
/-- info: 'Delivery.Faults.HeldForever.valid' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms valid

end Delivery.Faults.HeldForever
