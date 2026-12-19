import Cores.Notice.Cases

/-!
# T1: a later holder takes the kept copy, and the core is not told

Today: Envoy hands a kept copy to the role's next live holder and tells its sender nothing ("no
holder answers a receipt", `packages/envoy/cmd/listener/role_keep.go:1631` on #10289's head
`2d385593`). So the core still holds the notice at the recipient, and its bound moves it on after a
session took it. LEGION decided at 2026-12-18 08:25Z that Envoy tells the sender when a later
holder takes a kept copy, and that the core treats that as reached (`taken`).

The plant: the model with Envoy's receipt changing nothing, as a core that is not told. It breaks
`NoEscalationAfterTake` clause 2 (`refutes`): Envoy keeps the notice at 1, a later holder of role 1
takes the kept copy at 5, and at the bound at 15 the plant writes the notice on its issue with one
alert, so a person hears of a notice a session already took, and the notice reaches both its
places. `control` proves that the model meets the same instance: the receipt ends the notice, and
the bound changes nothing.

Restated for the owner's answer of 2026-12-19
(dispatch://INFRA-3570/ask/fb707f6b-8ac2-4358-a1b5-74b32d43ce39, with LEGION's rulings of 00:49Z
and 00:52-00:59Z): the plant's move at the bound is now the issue write with its alert, where it
was a publish to the controller (a second copy there), and clause 2 now forbids that write and that
alert after the receipt, as it forbade the publish. `refutes` uses the issue write. The plant and
the run are as before.
-/

namespace Notice.Faults.T1TakeIgnored

open Notice Notice.Cases

def rules : Rules :=
  { Rules.model with taken := fun _ _ x => (some x, []) }

def step : StepFn := rules.step

def evs : List Event :=
  [ctlUp, role1 up, .raise 1 r1 .plain 0, .result 1 1 .held 1, .taken 1 r1 5, .tick 15]

/-- Clause 2 fails for the plant in `evs`: after Envoy's receipt at event 4, with no raise of the id
since, the plant writes the notice on its issue at event 5. -/
theorem refutes : ¬ NoEscalationAfterTake step := by
  intro h
  have hfresh : ∀ i', 4 < i' → i' ≤ 5 → ¬ RaisedFresh step l evs i' 1 := by
    intro i' h1 h2
    obtain rfl : i' = 5 := by omega
    decide
  have h5 : effectsAt step l evs 5 = [.issue 1, .alert 1] := by decide
  exact absurd (h.2 l evs 4 1 r1 5 5 (by decide) (by decide) hfresh (.issue 1)
    (by rw [h5]; simp)).2.1 (by decide)

/--
info: 'Notice.Faults.T1TakeIgnored.refutes' depends on axioms: [propext, Quot.sound]
-/
#guard_msgs in #print axioms refutes

/-- The model meets the same instance of clause 2: the receipt at event 4 ends the notice, and the
tick at 15 writes nothing. The plant still holds the notice after the receipt, and writes it on its
issue with one alert at 15. -/
theorem control : effectsAt Notice.step l evs 4 = [] ∧ (stateAt Notice.step l evs 5).notices = [] ∧
    effectsAt Notice.step l evs 5 = [] ∧ (stateAt step l evs 5).notices.map (·.id) = [1] ∧
    effectsAt step l evs 5 = [.issue 1, .alert 1] := by
  decide

/--
info: 'Notice.Faults.T1TakeIgnored.control' depends on axioms: [propext]
-/
#guard_msgs in #print axioms control

end Notice.Faults.T1TakeIgnored
