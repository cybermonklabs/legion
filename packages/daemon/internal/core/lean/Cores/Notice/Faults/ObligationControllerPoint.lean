import Cores.Notice.Cases

/-!
# The obligation table's notice row: the controller is told at the controller point

The disabled design would have moved a notice based on the obligation table's controller point.
Under the default limits with a work limit of zero, that point is 1,880,000 ms after creation,
before Envoy's keep ends. The recipient may still be able to take the notice then.

The plant: a notice still at its recipient moves on `point` after its creation, the table's
controller point. It breaks `ControllerOnlyWhenDue` under the default limits: at 1,880,000 the
recipient takes the notice, nothing refused it, no dead letter came, and its bound runs to
7,200,000 (the keep plus Envoy's expiry lag), where the model leaves it at its recipient. `refutes`
proves that the plant breaks the statement in this run, and `control` that the model meets the same
instance of it.

The plant emits an issue-page write and an alert at that point. The model does not use the
obligation table's point for notices.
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
        ¬ SilentEndAt step Limits.default evs m' 1 := by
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
