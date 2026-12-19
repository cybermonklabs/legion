import Cores.Notice.Cases

/-!
# The two-clock cases: the at-once move of a notice the core already published

LEGION's rule of 2026-12-18 04:39Z and 08:25Z sends a notice on from its recipient on Envoy's dead
letter of the recipient's copy, and at Envoy's keep plus its longest expiry lag where none comes,
and it keeps the move at once where the recipient no longer takes the notice (R14's at-once move,
`settle`'s `!canSend`). LEGION decided at 2026-12-18 07:39Z that this move stays, as a named
two-clock case. Since the owner's answer of 2026-12-19
(dispatch://INFRA-3570/ask/fb707f6b-8ac2-4358-a1b5-74b32d43ce39) the move writes the notice on its
issue page with one alert, at a role and at the controller alike, where it sent the notice to the
controller or into the outage item before. Where the core had already published the notice, Envoy
still keeps the recipient's copy at that move, and hands a copy inside its keep window to the role's
next live holder (`packages/envoy/cmd/listener/role_keep.go:1-10`, `:41-46` on #10289's head
`2d385593`: "A role token names a tree role rather than one run, so the holder a later claim hands a
kept message to can be a generation the sender never addressed"). So a session of the recipient can
take the notice after it went onto its issue page: the exactly-one pair holds for every move on the
dead letter or at the bound (`exactly_one_on_expiry`, over every recipient), and not for this move.

The recipient's run (`evs`): role 1's session runs and the notice is published to it at 0; Envoy
keeps it (`held`, at 1); the issue leaves the workflow at 2, so role 1 is not eligible and the core
writes the notice on its issue page with its alert at once, and holds it no more; the issue comes
back at 3; and at 4, inside Envoy's keep, Envoy hands the kept copy to role 1's new session, and its
receipt tells the core (`taken`). Envoy's contract holds in full (`EnvoyKeeps`, with the copy's end
at 15, the raise's time plus the keep of 10 and the lag of 5). A holder suspended, not admitted, not
startable or absent at 2 gives the same case.

The controller's run (`evsCtl`), restated for the owner's answer: before it, this run was the
controller stage of a notice raised to role 1, which an outage write then left. That stage is gone
(no notice raised to a role reaches the controller, `ControllerNeverCarries`), and
`ExactlyOneOnExpiry` now covers every recipient, so the controller's case is a notice addressed to
it. The controller runs and the notice is published to it at 0; Envoy keeps it (`held`, at 1); the
project is paused at 2, so the controller is not eligible and the core writes the notice on its
issue page with its alert at once, and holds it no more; the pause ends at 3; and at 4 Envoy hands
the controller's kept copy to a controller session, and its receipt tells the core (`taken`).
Envoy's contract for the controller's copy holds in full, with its end at 15.

`two_clock_case` and `controller_two_clock_case` prove each run is exactly the case
`ExactlyOneOnExpiry` leaves open: the move is the first of the notice onto its issue page, is no
dead letter of the recipient's copy, comes before the bound, and leaves a recipient that does not
take the notice; and a session of that recipient takes it later. `at_once_two_clock` and
`at_once_two_clock_ctl` prove that the exactly-one pair with no exception, `RecipientNotAfterMove`
(restated from `RecipientNotAfterController` over every recipient), fails in each run.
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
    effectsAt step l evs 4 = [.issue 1, .alert 1] ∧ effectsAt step l evs 5 = [] ∧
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

/-- The recipient's case: under Envoy's contract, the first move of the notice onto its issue page
comes at event 4, at 2, at no dead letter and before the bound at 15, and after it role 1 does not
take the notice; at event 6 Envoy's receipt tells that a session of role 1 took its kept copy. -/
theorem two_clock_case : EnvoyKeeps step l evs 2 1 r1 0 15 ∧
    MovesOn 1 (effectsAt step l evs 4) ∧
    (∀ m', 2 ≤ m' → m' < 4 →
      ¬ MovesOn 1 (effectsAt step l evs m') ∧ ¬ ReachedAt step l evs m' 1) ∧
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

/-- `RecipientNotAfterMove` fails in the recipient's run: the notice went onto its issue page at
event 4, and at event 6 a session of role 1 takes it, with no fresh raise between. -/
theorem at_once_two_clock : ¬ RecipientNotAfterMove step := by
  intro h
  have hfresh : ∀ i', 2 < i' → i' ≤ 6 → ¬ RaisedFresh step l evs i' 1 := by
    intro i' h1 h2
    obtain rfl | rfl | rfl | rfl : i' = 3 ∨ i' = 4 ∨ i' = 5 ∨ i' = 6 := by omega
    all_goals decide
  exact h l evs 2 1 r1 .plain 0 15 4 6 (monotone_of_pairwise (by decide)) (by decide) (by decide)
    hfresh keeps (by decide) (by decide) two_clock_case.2.1 two_clock_case.2.2.2.2.2.2

/--
info: 'Notice.ExactlyOne.at_once_two_clock' depends on axioms: [propext, Quot.sound]
-/
#guard_msgs in #print axioms at_once_two_clock

/-- The pause ends: the controller runs and is eligible again. -/
def ctlBack : Event := .holder .controller up 3

def evsCtl : List Event :=
  [ctlUp, .raise 1 .controller .plain 0, .result 1 1 .held 1, .holder .controller ineligible 2,
    ctlBack, .taken 1 .controller 4]

theorem factsCtl : effectsAt step l evsCtl 1 = [.escalate 1 1 10] ∧
    effectsAt step l evsCtl 2 = [] ∧ effectsAt step l evsCtl 3 = [.issue 1, .alert 1] ∧
    effectsAt step l evsCtl 4 = [] ∧ effectsAt step l evsCtl 5 = [] ∧
    (∀ e ∈ evsCtl, e.time < 15) := by
  decide

/--
info: 'Notice.ExactlyOne.factsCtl' depends on axioms: [propext]
-/
#guard_msgs in #print axioms factsCtl

theorem keepsCtl : EnvoyKeeps step l evsCtl 1 1 .controller 0 15 := by
  refine ⟨fun j e _ _ he => factsCtl.2.2.2.2.2 e (List.mem_of_getElem? he), fun j te _ he => ?_,
    fun j a w te _ he => ?_, Or.inl (by decide)⟩
  · have := List.mem_of_getElem? he
    simp [evsCtl, ctlBack, ctlUp] at this
  · have := List.mem_of_getElem? he
    simp [evsCtl, ctlBack, ctlUp] at this

/--
info: 'Notice.ExactlyOne.keepsCtl' depends on axioms: [propext]
-/
#guard_msgs in #print axioms keepsCtl

/-- The controller's case: under Envoy's contract for the controller's copy, the first move of a
notice addressed to the controller onto its issue page comes at event 3, at 2, at no dead letter of
the controller's copy and before the bound at 15, and after it the controller does not take the
notice; at event 5 Envoy's receipt tells that a controller session took its kept copy. -/
theorem controller_two_clock_case : EnvoyKeeps step l evsCtl 1 1 .controller 0 15 ∧
    MovesOn 1 (effectsAt step l evsCtl 3) ∧
    (∀ m', 1 ≤ m' → m' < 3 →
      ¬ MovesOn 1 (effectsAt step l evsCtl m') ∧ ¬ ReachedAt step l evsCtl m' 1) ∧
    ¬ ExpiredAt evsCtl 3 1 .controller ∧ 2 < 0 + l.bound .controller ∧
    ¬ MayWait (stateAt step l evsCtl 4) .controller .plain ∧
    TakeAt step l evsCtl 1 5 1 .controller := by
  refine ⟨keepsCtl, by decide, fun m' h1 h3 => ?_, by decide, by decide, by decide,
    Or.inr ⟨4, by decide⟩⟩
  obtain rfl | rfl : m' = 1 ∨ m' = 2 := by omega
  all_goals decide

/--
info: 'Notice.ExactlyOne.controller_two_clock_case' depends on axioms: [propext, Quot.sound]
-/
#guard_msgs in #print axioms controller_two_clock_case

/-- `RecipientNotAfterMove` fails in the controller's run too: the notice addressed to the
controller went onto its issue page at event 3, and at event 5 a controller session takes it, with
no fresh raise between. -/
theorem at_once_two_clock_ctl : ¬ RecipientNotAfterMove step := by
  intro h
  have hfresh : ∀ i', 1 < i' → i' ≤ 5 → ¬ RaisedFresh step l evsCtl i' 1 := by
    intro i' h1 h2
    obtain rfl | rfl | rfl | rfl : i' = 2 ∨ i' = 3 ∨ i' = 4 ∨ i' = 5 := by omega
    all_goals decide
  exact h l evsCtl 1 1 .controller .plain 0 15 3 5 (monotone_of_pairwise (by decide)) (by decide)
    (by decide) hfresh keepsCtl (by decide) (by decide) controller_two_clock_case.2.1
    controller_two_clock_case.2.2.2.2.2.2

/--
info: 'Notice.ExactlyOne.at_once_two_clock_ctl' depends on axioms: [propext, Quot.sound]
-/
#guard_msgs in #print axioms at_once_two_clock_ctl

end Notice.ExactlyOne
