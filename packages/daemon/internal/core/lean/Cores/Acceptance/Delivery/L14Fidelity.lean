import Cores.Delivery.Faults.L14

/-!
# Acceptance: the L14 fault's control state, and how wide its rule is

`valid_at_refuted_state`: the state `Faults.L14.valid` starts from (`busyState`, reached by the
copy's step) is the state `Faults.L14.refutes` starts from (reached by the faulted step), so
`valid`'s `InFlight` conjunct is the unchanged copy at the refuted state and event.

`held_behind_other_issue` and `held_behind_architect_turn`: `heldByOther` holds a send behind any
other agent's turn, whatever its issue or role. Today's `adoptionHeld`
(`supervise/adoption_background.go` before 9b74e457) holds only a phase task's send, only behind a
claim of the same issue, and never behind an architect's live turn (`ClaimView.TurnIn`). The
fault's rule is wider than today's rule; the refutation's own case (the reviewer of the same issue,
in a turn, its background job reporting) is one that today's rule also holds.
-/

namespace Delivery.Acceptance.L14Fidelity

open Delivery Delivery.Witness Delivery.Faults.L14

set_option maxRecDepth 100000 in
theorem valid_at_refuted_state : runOf stepHeld defaults default otherBusy = busyState := by
  decide +kernel

/-- The worker up and told; `x` up, told and in a turn of its own, with no background report. -/
def inTurn (x : String) : List Event :=
  [factsOf 1000 worker readyFacts, upOf 1000 worker, factsOf 1000 x readyFacts, upOf 1000 x,
   connectedOf 1000 x, turnStartedOf 2000 x 1]

set_option maxRecDepth 100000 in
theorem held_behind_other_issue :
    let r := runOf stepHeld defaults default (inTurn "LEG-8/reviewer" ++ [firstTask])
    Free r worker ∧ ReadyTask r worker ∧ ¬ InFlight r worker := by
  decide +kernel

set_option maxRecDepth 100000 in
theorem held_behind_architect_turn :
    let r := runOf stepHeld defaults default (inTurn "LEG-7/architect" ++ [firstTask])
    Free r worker ∧ ReadyTask r worker ∧ ¬ InFlight r worker := by
  decide +kernel

#print axioms valid_at_refuted_state
#print axioms held_behind_other_issue
#print axioms held_behind_architect_turn

end Delivery.Acceptance.L14Fidelity
