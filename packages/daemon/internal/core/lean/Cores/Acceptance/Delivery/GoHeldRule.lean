import Cores.Delivery.SendProofs
import Cores.Delivery.Witnesses

/-!
# Acceptance: the entry's own Go planted fault of L14 satisfies `send_not_held_by_other_claim`

`TestStepAgreesWithLean_PlantedFault` (`delivery/step_lean_test.go:42-57`) plants L14's rule in Go
as: before the step, while any agent is in a turn, mark every other agent's `Facts.Sendable` false.
`markHeld` is that rule over the copy's state, and `stepGoHeld` the copy's step after it.

`SendNotHeld` reads `Free` from the state the step leaves, and `Free` reads `facts.sendable`. The
copy's proof holds for every input state (`send_not_held_by_any_state`), so every step that rewrites
its input state before the copy's step satisfies the registered statement (`pre_send_not_held`),
the Go fault's rule included (`goHeld_send_not_held`).

`goHeld_holds`: on the L14 witness sequence (the reviewer in a turn, its background job reporting),
the worker's task `T1` stays queued with no send under way after the step that makes it ready,
where the copy renders it (`Witness.otherBusy_sends`).
-/

namespace Delivery.Acceptance.GoHeldRule

open Delivery Delivery.Witness

/-- `step_lean_test.go:47-55`: while an agent is in a turn, every other agent may not be sent to. -/
def markHeld (s : State) : State :=
  { s with sessions := s.sessions.map fun y =>
      if s.sessions.any (fun x => x.activity == ActivityTurn && x.agent != y.agent) then
        { y with facts := { y.facts with sendable := false } }
      else y }

def stepGoHeld : StepFn := fun l s e => step l (markHeld s) e

/-- Every step that rewrites its input state and then runs the copy's step satisfies the
registered statement. -/
theorem pre_send_not_held (pre : State → State) : SendNotHeld (fun l s e => step l (pre s) e) :=
  fun l s e a _ hf hr =>
    Classical.byContradiction fun hin => send_not_held_by_any_state l (pre s) e a ⟨hf, hr, hin⟩

theorem goHeld_send_not_held : SendNotHeld stepGoHeld := pre_send_not_held markHeld

instance (s : State) (a : String) : Decidable (InFlight s a) := by unfold InFlight; infer_instance

set_option maxRecDepth 100000 in
theorem goHeld_holds :
    let r := runOf stepGoHeld defaults default (otherBusy ++ [firstTask])
    (r.sessOf other).activity = ActivityTurn ∧
      (∃ u ∈ r.tasks, u.agent = worker ∧ u.phase = TaskQueued ∧ u.withdrawn = "") ∧
      ¬ InFlight r worker := by
  decide +kernel

#print axioms pre_send_not_held
#print axioms goHeld_send_not_held
#print axioms goHeld_holds

end Delivery.Acceptance.GoHeldRule
