import Cores.Delivery.Faults.L14

/-!
# Planted fault: the Go comparison's old L14 rule

`TestStepAgreesWithLean_PlantedFault` planted L14's rule in Go as: before the step, while any agent
is in a turn, every other agent may not be sent to (`Facts.Sendable` false). `markHeld` is that rule
over the copy's state, and `stepF` the copy's step after it. It rewrites what the sessions core told,
so the first clause of `send_not_held_by_other_claim`, which reads `Free` from the facts, holds for
it. With the reviewer in a turn, the step that makes the worker's task ready changes the worker's
facts at an event that is not the worker's `facts`, so the fourth clause fails; the unchanged copy
keeps them at the same step (`valid`).
-/

namespace Delivery.Faults.GoHeld

open Delivery Delivery.Witness Delivery.Faults.L14

/-- While an agent is in a turn, every other agent may not be sent to. -/
def markHeld (s : State) : State :=
  { s with sessions := s.sessions.map fun y =>
      if s.sessions.any (fun x => x.activity == ActivityTurn && x.agent != y.agent) then
        { y with facts := { y.facts with sendable := false } }
      else y }

def stepF : StepFn := fun l s e => step l (markHeld s) e

set_option maxRecDepth 100000 in
/-- With the reviewer in a turn, the step that makes the worker's task ready changes the worker's
told facts. -/
theorem refutes : ¬ SendNotHeld stepF := by
  intro h
  have := (h defaults (runOf stepF defaults default (inTurn other)) firstTask
    (reach_runOf _ _ _ _ Reach.init)).2.2.2 worker (fun hk => absurd hk (by decide))
  revert this
  decide +kernel

set_option maxRecDepth 100000 in
/-- The unchanged copy at the same step, from the state the refutation starts from: the worker's and
the reviewer's told facts stay as they were, and the worker's task is sent. -/
theorem valid :
    runOf stepF defaults default (inTurn other) = runOf step defaults default (inTurn other) ∧
      (let s := runOf step defaults default (inTurn other)
       let r := step defaults s firstTask
       (r.1.sessOf worker).facts = (s.sessOf worker).facts ∧ (r.1.sessOf other).facts = (s.sessOf other).facts ∧
         InFlight r.1 worker) := by
  decide +kernel

/-- info: 'Delivery.Faults.GoHeld.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes
/-- info: 'Delivery.Faults.GoHeld.valid' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms valid

end Delivery.Faults.GoHeld
