import Cores.Notice.Cases

/-!
# E3: a notice addressed to the controller published to it twice

LEGION's rule of 2026-12-18 04:39Z, and at 08:25Z the same at the controller: the core sends a
notice on from its recipient on Envoy's dead letter of the recipient's copy, or at its bound where no
dead letter comes, and "a dead letter that arrives after the bound's escalation, or a second dead
letter, changes nothing". So the controller gets each notice addressed to it once. A step that
publishes such a notice to the controller again at its dead letter or at its bound tells the
controller twice, and the notice never leaves for its issue page.

The plant: the model with its move of a notice addressed to the controller, while the controller
still takes it, replaced by a second publish to the controller (`bump` and `sendTo`, as `publish`
does), at Envoy's dead letter of the controller's copy and at the bound, instead of the move onto its
issue page. It breaks `EscalatedAtMostOnce` clause 2 at the dead letter (`refutes`: the publish at
the raise at 0, the dead letter at 12) and at the bound (`refutes_late`: the publish at the raise at
0, no dead letter by the bound at 15): each publishes the notice to the controller a second time, at
an event that is no answer that the publish there failed, and asks Envoy for the keep left, which is
none. `control` and `control_late` prove that the model meets the same instances: it moves the notice
onto its issue page with one alert at the dead letter and at the bound, and a second dead letter (at
13) or a late one (at 18) changes nothing. The late dead letter is no second publish in the plant
either: after the bound the plant's notice always awaits the answer to its last publish, so the
dead letter finds it awaiting, and the bound's own republish is the event that breaks clause 2.

Restated from a notice raised to role 1, published to the controller on its role's dead letter or at
its bound, which the plant published to the controller again at a second or late dead letter of the
role's copy. No notice raised to a role reaches the controller now (the owner's answer of 2026-12-19,
dispatch://INFRA-3570/ask/fb707f6b-8ac2-4358-a1b5-74b32d43ce39: no agent carries a notice, the
controller included; LEGION's rulings of 00:49Z and 00:52-00:59Z; `ControllerNeverCarries`), so the
one notice the controller gets is one addressed to it, and the double publish is the plant's at the
move of such a notice, where the model writes it on its issue page.
-/

namespace Notice.Faults.E3ExpiredTwice

open Notice Notice.Cases

/-- The plant's move: a notice addressed to the controller that the controller still takes is
published to the controller again, as `publish` does; every other notice moves on as the model's. -/
def moveOrRepublish (l : Limits) (s : State) (x : Notice) : Option Notice × List Effect :=
  if x.to = .controller ∧ canSend s x = true then (some (bump x), sendTo l s (bump x))
  else moveOn l s x

def rules : Rules :=
  { Rules.model with
    expire := fun l s x t =>
      if x.target = t ∧ x.awaiting = false then moveOrRepublish l s x else (some x, [])
    settle := fun l s x => if mustMove l s x then moveOrRepublish l s x else (some x, []) }

def step : StepFn := rules.step

/-- Addressed to the controller and published to it at 0, kept by Envoy at 1, Envoy's dead letter
of the controller's copy at 12, and a second one at 13. -/
def evs : List Event :=
  [ctlUp, .raise 1 .controller .plain 0, .result 1 1 .held 1, .expired 1 .controller 12,
    .expired 1 .controller 13]

/-- Addressed to the controller and published to it at 0, kept by Envoy at 1, no dead letter by the
bound at 15, and Envoy's dead letter of the controller's copy late, at 18. -/
def evsLate : List Event :=
  [ctlUp, .raise 1 .controller .plain 0, .result 1 1 .held 1, .tick 15, .expired 1 .controller 18]

/-- Clause 2 fails for the plant in `evs`: it publishes the notice to the controller at event 1, the
raise, and again at event 3, the dead letter of the controller's copy, which is no answer that a
publish failed. -/
theorem refutes : ¬ EscalatedAtMostOnce step := by
  intro h
  have hfresh : ∀ i', 1 < i' → i' ≤ 3 → ¬ RaisedFresh step l evs i' 1 := by
    intro i' h1 h2
    obtain rfl | rfl : i' = 2 ∨ i' = 3 := by omega
    all_goals decide
  have h1 : effectsAt step l evs 1 = [.escalate 1 1 10] := by decide
  have h3 : effectsAt step l evs 3 = [.escalate 1 2 0] := by decide
  exact absurd (h.2 l evs 1 1 .controller .plain 0 1 1 10 3 2 0 (by decide) (by decide) hfresh
    (by decide) (by decide) (by rw [h1]; simp) (by rw [h3]; simp)) (by decide)

/--
info: 'Notice.Faults.E3ExpiredTwice.refutes' depends on axioms: [propext, Quot.sound]
-/
#guard_msgs in #print axioms refutes

/-- The model meets the same instance of clause 2: it publishes the notice to the controller at the
raise, writes it on its issue with one alert at the dead letter and holds it no more, and the second
dead letter changes nothing. The plant publishes it to the controller again at the dead letter. -/
theorem control : effectsAt Notice.step l evs 1 = [.escalate 1 1 10] ∧
    effectsAt Notice.step l evs 3 = [.issue 1, .alert 1] ∧
    effectsAt Notice.step l evs 4 = [] ∧
    (stateAt Notice.step l evs 4).notices = [] ∧ (stateAt Notice.step l evs 5).notices = [] ∧
    effectsAt step l evs 3 = [.escalate 1 2 0] := by
  decide

/--
info: 'Notice.Faults.E3ExpiredTwice.control' depends on axioms: [propext]
-/
#guard_msgs in #print axioms control

/-- Clause 2 fails for the plant in `evsLate`: it publishes the notice to the controller at event 1,
the raise, and again at event 3, the bound, which is no answer that a publish failed. -/
theorem refutes_late : ¬ EscalatedAtMostOnce step := by
  intro h
  have hfresh : ∀ i', 1 < i' → i' ≤ 3 → ¬ RaisedFresh step l evsLate i' 1 := by
    intro i' h1 h2
    obtain rfl | rfl : i' = 2 ∨ i' = 3 := by omega
    all_goals decide
  have h1 : effectsAt step l evsLate 1 = [.escalate 1 1 10] := by decide
  have h3 : effectsAt step l evsLate 3 = [.escalate 1 2 0] := by decide
  exact absurd (h.2 l evsLate 1 1 .controller .plain 0 1 1 10 3 2 0 (by decide) (by decide) hfresh
    (by decide) (by decide) (by rw [h1]; simp) (by rw [h3]; simp)) (by decide)

/--
info: 'Notice.Faults.E3ExpiredTwice.refutes_late' depends on axioms: [propext, Quot.sound]
-/
#guard_msgs in #print axioms refutes_late

/-- The model meets the same instance of clause 2: it publishes the notice to the controller at the
raise, writes it on its issue with one alert at the bound and holds it no more, and the late dead
letter changes nothing. The plant publishes it to the controller again at the bound, and the late
dead letter finds it awaiting that publish's answer. -/
theorem control_late : effectsAt Notice.step l evsLate 1 = [.escalate 1 1 10] ∧
    effectsAt Notice.step l evsLate 3 = [.issue 1, .alert 1] ∧
    effectsAt Notice.step l evsLate 4 = [] ∧
    (stateAt Notice.step l evsLate 4).notices = [] ∧
    (stateAt Notice.step l evsLate 5).notices = [] ∧
    effectsAt step l evsLate 3 = [.escalate 1 2 0] ∧ effectsAt step l evsLate 4 = [] := by
  decide

/--
info: 'Notice.Faults.E3ExpiredTwice.control_late' depends on axioms: [propext]
-/
#guard_msgs in #print axioms control_late

end Notice.Faults.E3ExpiredTwice
