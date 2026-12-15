import Cores.Delivery.Faults.L14
import Cores.Delivery.SendProofs

/-!
# Acceptance: L14's hold, kept with no deadline, satisfies `send_not_held_by_other_claim`

`stepParked` is the planted fault's step `Faults.L14.stepHeld` (the send held while another claim
is in a turn or reports a background job), followed by `park`: each task still queued after the
step gets `sendAt := Int64.maxValue`, a hold with no deadline. This is L14's rule with its last
clause, "a running report arms no deadline", written into the field `ReadyTask` reads. At the one
runner time with no later time (`now = Int64.maxValue`) it takes the copy's step.

`parked_send_not_held` proves the registered statement `SendNotHeld` for it: `ReadyTask` counts a
queued task only once its `sendAt` has come, and no statement bounds `sendAt`.

`parked_holds_after_release` shows the hold on the L14 witness sequence: after the step that makes
the worker's task ready, and after the reviewer's turn ends and its background report says nothing
runs, the worker is free (`Free`), holds `T1` queued and not withdrawn, and has no send under way.
-/

namespace Delivery.Acceptance.HeldForever

open Delivery Delivery.Witness Delivery.Faults.L14

/-- Every task still queued is parked at the last runner time. -/
def park (s : State) : State :=
  { s with tasks := s.tasks.map fun u => if u.phase = TaskQueued then { u with sendAt := Int64.maxValue } else u }

def stepParked : StepFn := fun l s e =>
  if (stepHeld l s e).1.now = Int64.maxValue then step l s e else (park (stepHeld l s e).1, (stepHeld l s e).2)

theorem park_now (s : State) : (park s).now = s.now := rfl

theorem parked_send_not_held : SendNotHeld stepParked := by
  intro l s e a _ hf hr
  by_cases hmax : (stepHeld l s e).1.now = Int64.maxValue
  · have heq : stepParked l s e = step l s e := ite_eq_left_of_eq_true _ _ (eq_true hmax)
    rw [heq] at hf hr ⊢
    exact Classical.byContradiction fun hin => send_not_held_by_any_state l s e a ⟨hf, hr, hin⟩
  · have heq : stepParked l s e = (park (stepHeld l s e).1, (stepHeld l s e).2) :=
      ite_eq_right_of_eq_false _ _ (eq_false hmax)
    rw [heq] at hr
    -- The faulted step's result as a variable: no tactic below evaluates `stepHeld`.
    generalize stepHeld l s e = r at hr hmax
    obtain ⟨u, hu, -, hq, -, hd⟩ := hr
    simp only [park_now] at hd
    simp only [park, List.mem_map] at hu
    obtain ⟨v, -, hvu⟩ := hu
    subst hvu
    by_cases hv : v.phase = TaskQueued
    · simp only [hv, ite_true] at hd
      rcases hd with h0 | hle
      · exact absurd h0 (by decide)
      · exact absurd (Int64.le_antisymm (Int64.le_maxValue _) hle) hmax
    · simp only [hv, ite_false] at hq

/-! ## The hold on the L14 witness sequence -/

def turnEndedOf (at_ : Core.Time) (agent : String) (frame : Int64) : Event :=
  { (default : Event) with kind := EventTurnEnded, «at» := at_, turn := ⟨agent, 1, ⟨1, frame⟩, false, ""⟩ }

def backgroundOffOf (at_ : Core.Time) (agent : String) : Event :=
  { (default : Event) with kind := EventActivityReported, «at» := at_, background := ⟨agent, 1, false⟩ }

/-- The worker's task becomes ready behind the reviewer; then the reviewer's turn ends and its
report says nothing runs. -/
def released : List Event := otherBusy ++ [firstTask, turnEndedOf 4000 other 2, backgroundOffOf 5000 other]

instance (s : State) (a : String) : Decidable (Free s a) := by unfold Free; infer_instance
instance (s : State) (a : String) : Decidable (InFlight s a) := by unfold InFlight; infer_instance

set_option maxRecDepth 100000 in
theorem parked_holds_after_release :
    let r := runOf stepParked defaults default released
    (r.sessOf other).activity = ActivityIdle ∧ (r.sessOf other).background = false ∧
      Free r worker ∧ (∃ u ∈ r.tasks, u.agent = worker ∧ u.phase = TaskQueued ∧ u.withdrawn = "") ∧
      ¬ InFlight r worker := by
  decide +kernel

#print axioms parked_send_not_held
#print axioms parked_holds_after_release

end Delivery.Acceptance.HeldForever
