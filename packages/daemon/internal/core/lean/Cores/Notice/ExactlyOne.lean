import Cores.Notice.Cases

/-!
# The two-clock case: R14's at-once move of a notice the core already published

LEGION's rule of 2026-12-18 04:39Z sends a notice on from its recipient on Envoy's dead letter, and at
Envoy's keep plus its longest expiry lag where none comes, and it keeps the move at once where the
recipient no longer takes the notice (R14: "When the owner is not eligible ..., the controller takes
the owner's place at once"; `settle`'s `!canSend`). LEGION decided at 2026-12-18 07:39Z that this
move stays, as a named two-clock case. Where the core had already published the notice, Envoy still
keeps the recipient's copy at that move, and hands a copy inside its keep window to the role's next
live holder (`packages/envoy/cmd/listener/role_keep.go:1-10`, `:41-46` on #10289's head `2d385593`:
"A role token names a tree role rather than one run, so the holder a later claim hands a kept message
to can be a generation the sender never addressed"). So a session of the recipient's role can take
the notice after the controller got it: the exactly-one pair holds for every move on the dead letter
or at the bound (`exactly_one_on_expiry`), and not for this move.

The run: role 1's session runs and the notice is published to it at 0; Envoy keeps it (`held`, at
1); the issue leaves the workflow at 2, so role 1 is not eligible and the core sends the notice to
the controller at once (attempt 2); the issue comes back at 3; and at 4, inside Envoy's keep, Envoy
hands the kept copy to role 1's new session, which takes attempt 1. Envoy's contract holds in full
(`EnvoyKeeps`, with the drop at 15, the raise's time plus the keep of 10 and the lag of 5). A holder
suspended, not admitted, not startable or absent at 2 gives the same case.

`two_clock_case` proves the run is exactly the case `exactly_one_on_expiry` leaves open: the move
at event 4 is the first from the recipient, is no dead letter, comes before the bound, and leaves a
recipient that does not take the notice; and a session takes the notice at event 6. `at_once_two_clock`
proves that the exactly-one pair with no exception, `RecipientNotAfterController`, fails there.
-/

namespace Notice.ExactlyOne

open Notice Notice.Cases

/-- The issue leaves the workflow: role 1's session runs, and its issue is not eligible. -/
def ineligible : Holder := ⟨.running, false⟩

def evs : List Event :=
  [ctlUp, role1 up, .raise 1 r1 .plain 0, .result 1 1 .held 1, .holder r1 ineligible 2,
    .holder r1 up 3, .result 1 1 .reached 4]

theorem facts : effectsAt step l evs 2 = [.deliver 1 1 1] ∧ effectsAt step l evs 3 = [] ∧
    effectsAt step l evs 4 = [.escalate 1 2] ∧ effectsAt step l evs 5 = [] ∧
    effectsAt step l evs 6 = [] ∧ (∀ e ∈ evs, e.time < 15) := by
  decide

/--
info: 'Notice.ExactlyOne.facts' depends on axioms: [propext]
-/
#guard_msgs in #print axioms facts

theorem keeps : EnvoyKeeps step l evs 2 1 0 15 := by
  refine ⟨fun j e _ _ he => facts.2.2.2.2.2 e (List.mem_of_getElem? he), fun j te _ he => ?_,
    fun j a w te _ he => ?_, by decide⟩
  · have := List.mem_of_getElem? he
    simp [evs, ctlUp, role1] at this
  · have := List.mem_of_getElem? he
    simp [evs, ctlUp, role1] at this

/--
info: 'Notice.ExactlyOne.keeps' depends on axioms: [propext]
-/
#guard_msgs in #print axioms keeps

/-- The case: under Envoy's contract, the first move of the notice on from its recipient comes at
event 4, at 2, at no dead letter and before the bound at 15, and after it role 1 does not take the
notice; at event 6 a session of role 1 takes attempt 1, which the core delivered at event 2. -/
theorem two_clock_case : EnvoyKeeps step l evs 2 1 0 15 ∧
    MovesOn 1 r1 .plain (effectsAt step l evs 4) ∧
    (∀ m', 2 ≤ m' → m' < 4 →
      ¬ MovesOn 1 r1 .plain (effectsAt step l evs m') ∧ ¬ ReachedAt step l evs m' 1) ∧
    ¬ ExpiredAt evs 4 1 ∧ 2 < 0 + l.bound r1 ∧ ¬ MayWait (stateAt step l evs 5) r1 .plain ∧
    RecipientTakeAt step l evs 2 6 1 := by
  refine ⟨keeps, by decide, fun m' h2 h4 => ?_, by decide, by decide, by decide,
    ⟨1, 4, 1, 2, by decide, by decide, by decide, by rw [facts.1]; simp⟩⟩
  obtain rfl | rfl : m' = 2 ∨ m' = 3 := by omega
  all_goals decide

/--
info: 'Notice.ExactlyOne.two_clock_case' depends on axioms: [propext, Quot.sound]
-/
#guard_msgs in #print axioms two_clock_case

theorem at_once_two_clock : ¬ RecipientNotAfterController step := by
  intro h
  have hfresh : ∀ i', 2 < i' → i' ≤ 6 → ¬ RaisedFresh step l evs i' 1 := by
    intro i' h1 h2
    obtain rfl | rfl | rfl | rfl : i' = 3 ∨ i' = 4 ∨ i' = 5 ∨ i' = 6 := by omega
    all_goals decide
  exact h l evs 2 1 1 .plain 0 15 4 6 (monotone_of_pairwise (by decide)) (by decide) (by decide)
    hfresh keeps (by decide) (by decide) (Or.inr ⟨.escalate 1 2, by rw [facts.2.2.1]; simp, by decide⟩)
    two_clock_case.2.2.2.2.2.2

/--
info: 'Notice.ExactlyOne.at_once_two_clock' depends on axioms: [propext, Quot.sound]
-/
#guard_msgs in #print axioms at_once_two_clock

end Notice.ExactlyOne
