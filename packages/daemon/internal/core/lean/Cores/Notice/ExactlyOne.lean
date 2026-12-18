import Cores.Notice.Cases

/-!
# The two-clock cases: the at-once move of a notice the core already published

LEGION's rule of 2026-12-18 04:39Z and 08:25Z sends a notice on from each target on Envoy's dead
letter of that target's copy, and at Envoy's keep plus its longest expiry lag where none comes, and
it keeps the move at once where the target no longer takes the notice (R14 at the recipient: "When
the owner is not eligible ..., the controller takes the owner's place at once"; R42 at the
controller: "A notice the controller itself cannot take goes to the project's outage item";
`settle`'s `!canSend`). LEGION decided at 2026-12-18 07:39Z that this move stays, as a named
two-clock case. Where the core had already published the notice, Envoy still keeps the target's copy
at that move, and hands a copy inside its keep window to the role's next live holder
(`packages/envoy/cmd/listener/role_keep.go:1-10`, `:41-46` on #10289's head `2d385593`: "A role token
names a tree role rather than one run, so the holder a later claim hands a kept message to can be a
generation the sender never addressed"). So a session of the target can take the notice after the
next stage got it: the exactly-one pair holds for every move on the dead letter or at the bound
(`exactly_one_on_expiry`, `exactly_one_at_controller`), and not for this move.

The recipient's run (`evs`): role 1's session runs and the notice is published to it at 0; Envoy
keeps it (`held`, at 1); the issue leaves the workflow at 2, so role 1 is not eligible and the core
sends the notice to the controller at once (attempt 2); the issue comes back at 3; and at 4, inside
Envoy's keep, Envoy hands the kept copy to role 1's new session, and its receipt tells the core
(`taken`). Envoy's contract holds in full (`EnvoyKeeps`, with the copy's end at 15, the raise's time
plus the keep of 10 and the lag of 5). A holder suspended, not admitted, not startable or absent at 2
gives the same case.

The controller's run (`evsCtl`): the notice goes to the controller on Envoy's dead letter of role 1's
copy at 12 (attempt 2), Envoy keeps it (`held`, at 13), the project is paused at 14, so the
controller is not eligible and the core writes the notice into the outage item at once, the pause
ends at 15, and at 16 Envoy hands the controller's kept copy to its session (`taken`). Envoy's
contract for the controller's copy holds in full, with its end at 27, the publish's time plus the
keep plus the lag.

`two_clock_case` and `controller_two_clock_case` prove each run is exactly the case the exactly-one
theorems leave open: the move is the first from its target, is no dead letter of that target's copy,
comes before the bound, and leaves a target that does not take the notice; and a session of that
target takes it later. `at_once_two_clock` proves that the exactly-one pair with no exception,
`RecipientNotAfterController`, fails in the recipient's run.
-/

namespace Notice.ExactlyOne

open Notice Notice.Cases

/-- The issue leaves the workflow, or the project is paused: the session runs, and it is not
eligible. -/
def ineligible : Holder := ⟨.running, false⟩

def evs : List Event :=
  [ctlUp, role1 up, .raise 1 r1 .plain 0, .result 1 1 .held 1, .holder r1 ineligible 2,
    .holder r1 up 3, .taken 1 r1 4]

theorem facts : effectsAt step l evs 2 = [.deliver 1 1 1 10] ∧ effectsAt step l evs 3 = [] ∧
    effectsAt step l evs 4 = [.escalate 1 2 10] ∧ effectsAt step l evs 5 = [] ∧
    effectsAt step l evs 6 = [] ∧ (∀ e ∈ evs, e.time < 15) := by
  decide

/--
info: 'Notice.ExactlyOne.facts' depends on axioms: [propext]
-/
#guard_msgs in #print axioms facts

theorem keeps : EnvoyKeeps step l evs 2 1 r1 0 15 := by
  refine ⟨fun j e _ _ he => facts.2.2.2.2.2 e (List.mem_of_getElem? he), fun j te _ he => ?_,
    fun j a w te _ he => ?_, Or.inl (by decide)⟩
  · have := List.mem_of_getElem? he
    simp [evs, ctlUp, role1] at this
  · have := List.mem_of_getElem? he
    simp [evs, ctlUp, role1] at this

/--
info: 'Notice.ExactlyOne.keeps' depends on axioms: [propext]
-/
#guard_msgs in #print axioms keeps

/-- The recipient's case: under Envoy's contract, the first move of the notice on from its recipient
comes at event 4, at 2, at no dead letter and before the bound at 15, and after it role 1 does not
take the notice; at event 6 Envoy's receipt tells that a session of role 1 took its kept copy. -/
theorem two_clock_case : EnvoyKeeps step l evs 2 1 r1 0 15 ∧
    MovesOn 1 r1 .plain (effectsAt step l evs 4) ∧
    (∀ m', 2 ≤ m' → m' < 4 →
      ¬ MovesOn 1 r1 .plain (effectsAt step l evs m') ∧ ¬ ReachedAt step l evs m' 1) ∧
    ¬ ExpiredAt evs 4 1 r1 ∧ 2 < 0 + l.bound r1 ∧ ¬ MayWait (stateAt step l evs 5) r1 .plain ∧
    TakeAt step l evs 2 6 1 r1 := by
  refine ⟨keeps, by decide, fun m' h2 h4 => ?_, by decide, by decide, by decide,
    Or.inr ⟨4, by decide⟩⟩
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
    hfresh keeps (by decide) (by decide)
    (Or.inr ⟨.escalate 1 2 10, by rw [facts.2.2.1]; simp, by decide⟩)
    two_clock_case.2.2.2.2.2.2

/--
info: 'Notice.ExactlyOne.at_once_two_clock' depends on axioms: [propext, Quot.sound]
-/
#guard_msgs in #print axioms at_once_two_clock

/-- The pause ends: the controller runs and is eligible again. -/
def ctlBack : Event := .holder .controller up 15

def evsCtl : List Event :=
  [ctlUp, role1 up, .raise 1 r1 .plain 0, .result 1 1 .held 1, .expired 1 r1 12,
    .result 1 2 .held 13, .holder .controller ineligible 14, ctlBack, .taken 1 .controller 16]

theorem factsCtl : effectsAt step l evsCtl 4 = [.escalate 1 2 10] ∧
    effectsAt step l evsCtl 6 = [.outage 1] ∧
    (∀ e ∈ evsCtl, e.time < 27) := by
  decide

/--
info: 'Notice.ExactlyOne.factsCtl' depends on axioms: [propext]
-/
#guard_msgs in #print axioms factsCtl

theorem keepsCtl : EnvoyKeeps step l evsCtl 4 1 .controller 12 27 := by
  refine ⟨fun j e _ _ he => factsCtl.2.2 e (List.mem_of_getElem? he), fun j te _ he => ?_,
    fun j a w te _ he => ?_, Or.inl (by decide)⟩
  · have := List.mem_of_getElem? he
    simp [evsCtl, ctlBack, ctlUp, role1, r1] at this
  · have := List.mem_of_getElem? he
    simp [evsCtl, ctlBack, ctlUp, role1, r1] at this

/--
info: 'Notice.ExactlyOne.keepsCtl' depends on axioms: [propext]
-/
#guard_msgs in #print axioms keepsCtl

/-- The controller's case: under Envoy's contract for the controller's copy, the first outage write
after the first publish to the controller comes at event 6, at 14, at no dead letter of the
controller's copy and before the bound at 27, and after it the controller does not take the notice;
at event 8 Envoy's receipt tells that a controller session took its kept copy. -/
theorem controller_two_clock_case : EnvoyKeeps step l evsCtl 4 1 .controller 12 27 ∧
    Effect.escalate 1 2 10 ∈ effectsAt step l evsCtl 4 ∧
    (∀ k', 2 ≤ k' → k' < 4 → ¬ (∃ f ∈ effectsAt step l evsCtl k', f.escalates 1 = true) ∧
      Effect.outage 1 ∉ effectsAt step l evsCtl k' ∧ ¬ ReachedAt step l evsCtl k' 1) ∧
    Effect.outage 1 ∈ effectsAt step l evsCtl 6 ∧
    (∀ m', 4 ≤ m' → m' < 6 → Effect.outage 1 ∉ effectsAt step l evsCtl m' ∧
      ¬ ReachedAt step l evsCtl m' 1) ∧
    ¬ ExpiredAt evsCtl 6 1 .controller ∧ 14 < 12 + l.bound .controller ∧
    ¬ Takes (stateAt step l evsCtl 7).controller ∧ TakeAt step l evsCtl 4 8 1 .controller := by
  refine ⟨keepsCtl, by rw [factsCtl.1]; simp, fun k' h2 h4 => ?_, by rw [factsCtl.2.1]; simp,
    fun m' h4 h6 => ?_, by decide, by decide, by decide, Or.inr ⟨16, by decide⟩⟩
  · obtain rfl | rfl : k' = 2 ∨ k' = 3 := by omega
    all_goals decide
  · obtain rfl | rfl : m' = 4 ∨ m' = 5 := by omega
    all_goals decide

/--
info: 'Notice.ExactlyOne.controller_two_clock_case' depends on axioms: [propext, Quot.sound]
-/
#guard_msgs in #print axioms controller_two_clock_case

end Notice.ExactlyOne
