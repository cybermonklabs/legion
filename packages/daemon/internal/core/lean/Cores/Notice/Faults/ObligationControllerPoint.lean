import Cores.Notice.Cases

/-!
# The obligation table's notice row: the controller is told at the controller point

The design LEGION decided against (INFRA-3570 R42, spec v107: "The daemon holds no obligation for
these waits, which changes R7 of dispatch://INFRA-6532/spec"; LEGION, 2026-12-17 22:36Z: "Notices
leave the obligation table"). Under INFRA-6532 R7's notice row (spec v52, 6532:186: work limit 0,
deadline 1 h 2 min 50 s), the table tells the controller at the controller point, the deadline minus
(s/2 + n + 3r): `point`, 1,880,000 ms (31 minutes 20 seconds) after the notice's creation under
`DefaultLimits` (`core/daemon/table.go:63-71`), while the notice may still wait at a recipient that
takes it, before Envoy's keep ends.

The plant: a notice still at its recipient moves on `point` after its creation, the table's
controller point. It breaks `ControllerOnlyWhenDue` under the default limits: at 1,880,000 the
recipient takes the notice, nothing refused it, no dead letter came, and its bound runs to
7,200,000 (the keep plus Envoy's expiry lag), where the model leaves it at its recipient. `refutes`
proves that the plant breaks the statement in this run, and `control` that the model meets the same
instance of it.

Restated for the owner's answer of 2026-12-19
(dispatch://INFRA-3570/ask/fb707f6b-8ac2-4358-a1b5-74b32d43ce39) and LEGION's rulings of 00:49Z
(no agent carries a notice, the controller included) and 00:52-00:59Z (R7's controller point is
removed): the plant is the point those rulings remove. A move now writes the notice on its issue
with one alert, so at the point the plant does that, where before it sent the notice to the
controller. Its guard `!x.escalated` (move only a notice not yet at the controller) is gone with the
controller stage: a move ends the notice, so the point fires once. `ControllerOnlyWhenDue` is now
one clause, the one this plant broke.
-/

namespace Notice.Faults.ObligationControllerPoint

open Notice Notice.Cases

/-- The table's controller point after creation, for a work limit of 0, under `DefaultLimits`. -/
def point : Time := 1_880_000

/-- The plant's settle: a notice moves on at the table's controller point, whatever its recipient
and its wait; the model's settle otherwise. -/
def rules : Rules :=
  { Rules.model with
    settle := fun l s x =>
      if decide (x.created + point ≤ s.now) then moveOn l s x else settle l s x }

def step : StepFn := rules.step

def evs : List Event := [ctlUp, role1 up, .raise 1 r1 .plain 0, .tick point]

/-- The statement fails for the plant in `evs` under the default limits: its first move of the
notice onto its issue page comes at event 3, at 1,880,000, after which the recipient still takes
the notice, with no refusal and no dead letter, and before the raise's time plus the bound,
7,200,000. -/
theorem refutes : ¬ ControllerOnlyWhenDue step := by
  intro h
  have first : ∀ m', 2 ≤ m' → m' < 3 →
      ¬ MovesOn 1 (effectsAt step Limits.default evs m') ∧
        ¬ ReachedAt step Limits.default evs m' 1 := by
    intro m' h2 h3
    obtain rfl : m' = 2 := by omega
    decide
  exact absurd (h Limits.default evs 2 1 r1 .plain 0 3 (.tick point)
    (monotone_of_pairwise (by decide)) (by decide) (by decide) (by decide) (by decide) (by decide)
    first) (by decide)

/--
info: 'Notice.Faults.ObligationControllerPoint.refutes' depends on axioms: [propext, Quot.sound]
-/
#guard_msgs in #print axioms refutes

/-- The model meets the same instance: it does not move the notice on at event 3, and the notice
still waits at its recipient after it. The plant writes it on its issue with one alert there,
though the recipient still takes it. -/
theorem control : ¬ MovesOn 1 (effectsAt Notice.step Limits.default evs 3) ∧
    MayWait (stateAt Notice.step Limits.default evs 4) r1 .plain ∧
    effectsAt Notice.step Limits.default evs 3 = [] ∧
    effectsAt step Limits.default evs 3 = [.issue 1, .alert 1] ∧
    MayWait (stateAt step Limits.default evs 4) r1 .plain := by
  decide

/--
info: 'Notice.Faults.ObligationControllerPoint.control' depends on axioms: [propext]
-/
#guard_msgs in #print axioms control

end Notice.Faults.ObligationControllerPoint
