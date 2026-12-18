import Cores.Notice.Cases

/-!
# E3: a dead letter escalated twice

LEGION's rule of 2026-12-18 04:39Z: "a dead letter that arrives after the bound's escalation, or a
second dead letter, changes nothing". A dead letter of the recipient's copy that comes once the
notice went to the controller is late: the controller got the notice, and a step that publishes it
to the controller again at that dead letter tells the controller twice.

The plant: the model with its expire rule publishing a notice at the controller to the controller
again at a dead letter of the recipient's copy. It breaks `EscalatedAtMostOnce` clause 2 at a second
dead letter (`refutes`: dead letters at 12 and 13) and at a dead letter after the bound's escalation
(`refutes_late`: the bound at 15, the dead letter at 18): each publishes the notice to the controller
a second time at an event that is no answer that the publish there failed. `control` and
`control_late` prove that the model meets the same instances: the later dead letter changes nothing.
-/

namespace Notice.Faults.E3ExpiredTwice

open Notice Notice.Cases

def rules : Rules :=
  { Rules.model with
    expire := fun l s x t =>
      match x.target, t with
      | .controller, .role _ => (some (bump x), sendTo l s (bump x))
      | _, _ => expire l s x t }

def step : StepFn := rules.step

/-- Published to role 1 at 0, kept by Envoy at 1, Envoy's dead letter of role 1's copy at 12, and a
second one at 13. -/
def evs : List Event :=
  [ctlUp, role1 up, .raise 1 r1 .plain 0, .result 1 1 .held 1, .expired 1 r1 12, .expired 1 r1 13]

/-- Published to role 1 at 0, kept by Envoy at 1, no dead letter by the bound at 15, and Envoy's dead
letter of role 1's copy late, at 18. -/
def evsLate : List Event :=
  [ctlUp, role1 up, .raise 1 r1 .plain 0, .result 1 1 .held 1, .tick 15, .expired 1 r1 18]

/-- Clause 2 fails for the plant in `evs`: it publishes the notice to the controller at event 4, the
first dead letter, and again at event 5, the second, which is no answer that a publish failed. -/
theorem refutes : ¬ EscalatedAtMostOnce step := by
  intro h
  have hfresh : ∀ i', 2 < i' → i' ≤ 5 → ¬ RaisedFresh step l evs i' 1 := by
    intro i' h1 h2
    obtain rfl | rfl | rfl : i' = 3 ∨ i' = 4 ∨ i' = 5 := by omega
    all_goals decide
  have h4 : effectsAt step l evs 4 = [.escalate 1 2 10] := by decide
  have h5 : effectsAt step l evs 5 = [.escalate 1 3 9] := by decide
  exact absurd (h.2 l evs 2 1 r1 .plain 0 4 2 10 5 3 9 (by decide) (by decide) hfresh (by decide)
    (by decide) (by rw [h4]; simp) (by rw [h5]; simp)) (by decide)

/--
info: 'Notice.Faults.E3ExpiredTwice.refutes' depends on axioms: [propext, Quot.sound]
-/
#guard_msgs in #print axioms refutes

/-- The model meets the same instance of clause 2: it publishes the notice to the controller at the
first dead letter, and the second changes nothing. -/
theorem control : effectsAt Notice.step l evs 4 = [.escalate 1 2 10] ∧
    effectsAt Notice.step l evs 5 = [] ∧
    (stateAt Notice.step l evs 6).notices = (stateAt Notice.step l evs 5).notices := by
  decide

/--
info: 'Notice.Faults.E3ExpiredTwice.control' depends on axioms: [propext]
-/
#guard_msgs in #print axioms control

/-- Clause 2 fails for the plant in `evsLate`: it publishes the notice to the controller at event 4,
the bound, and again at event 5, the late dead letter, which is no answer that a publish failed. -/
theorem refutes_late : ¬ EscalatedAtMostOnce step := by
  intro h
  have hfresh : ∀ i', 2 < i' → i' ≤ 5 → ¬ RaisedFresh step l evsLate i' 1 := by
    intro i' h1 h2
    obtain rfl | rfl | rfl : i' = 3 ∨ i' = 4 ∨ i' = 5 := by omega
    all_goals decide
  have h4 : effectsAt step l evsLate 4 = [.escalate 1 2 10] := by decide
  have h5 : effectsAt step l evsLate 5 = [.escalate 1 3 7] := by decide
  exact absurd (h.2 l evsLate 2 1 r1 .plain 0 4 2 10 5 3 7 (by decide) (by decide) hfresh
    (by decide) (by decide) (by rw [h4]; simp) (by rw [h5]; simp)) (by decide)

/--
info: 'Notice.Faults.E3ExpiredTwice.refutes_late' depends on axioms: [propext, Quot.sound]
-/
#guard_msgs in #print axioms refutes_late

/-- The model meets the same instance of clause 2: it publishes the notice to the controller at the
bound, and the late dead letter changes nothing. -/
theorem control_late : effectsAt Notice.step l evsLate 4 = [.escalate 1 2 10] ∧
    effectsAt Notice.step l evsLate 5 = [] ∧
    (stateAt Notice.step l evsLate 6).notices = (stateAt Notice.step l evsLate 5).notices := by
  decide

/--
info: 'Notice.Faults.E3ExpiredTwice.control_late' depends on axioms: [propext]
-/
#guard_msgs in #print axioms control_late

end Notice.Faults.E3ExpiredTwice
