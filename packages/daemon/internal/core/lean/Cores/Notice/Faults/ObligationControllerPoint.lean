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

The plant: a notice still at its recipient goes to the controller `point` after its creation. It
breaks `ControllerOnlyWhenDue` clause 1 under the default limits: at 1,880,000 the recipient takes
the notice, nothing refused it, no dead letter came, and its bound runs to 7,200,000 (the keep plus
Envoy's expiry lag), where the model leaves it at its recipient. `refutes` proves that the plant
breaks clause 1 in this run, and `control` that the model meets the same instance of it.
-/

namespace Notice.Faults.ObligationControllerPoint

open Notice Notice.Cases

/-- The table's controller point after creation, for a work limit of 0, under `DefaultLimits`. -/
def point : Time := 1_880_000

def rules : Rules :=
  { Rules.model with
    settle := fun l s x =>
      if !x.escalated && decide (x.created + point ≤ s.now) then moveOn l s x else settle l s x }

def step : StepFn := rules.step

def evs : List Event := [ctlUp, role1 up, .raise 1 r1 .plain 0, .tick point]

/-- Clause 1 fails for the plant in `evs` under the default limits: its first move of the notice on
from its recipient comes at event 3, at 1,880,000, after which the recipient still takes the notice,
with no refusal and no dead letter, and before the raise's time plus the bound, 7,200,000. -/
theorem refutes : ¬ ControllerOnlyWhenDue step := by
  intro h
  have first : ∀ m', 2 ≤ m' → m' < 3 →
      ¬ MovesOn 1 r1 .plain (effectsAt step Limits.default evs m') ∧
        ¬ ReachedAt step Limits.default evs m' 1 := by
    intro m' h2 h3
    obtain rfl : m' = 2 := by omega
    decide
  exact absurd (h.1 Limits.default evs 2 1 r1 .plain 0 3 (.tick point)
    (monotone_of_pairwise (by decide)) (by decide) (by decide) (by decide) (by decide) (by decide)
    first) (by decide)

/--
info: 'Notice.Faults.ObligationControllerPoint.refutes' depends on axioms: [propext, Quot.sound]
-/
#guard_msgs in #print axioms refutes

/-- The model meets the same instance of clause 1: it does not move the notice on at event 3, and
the notice still waits at its recipient after it. The plant sends it to the controller there. -/
theorem control : ¬ MovesOn 1 r1 .plain (effectsAt Notice.step Limits.default evs 3) ∧
    MayWait (stateAt Notice.step Limits.default evs 4) r1 .plain ∧
    effectsAt Notice.step Limits.default evs 3 = [] ∧
    effectsAt step Limits.default evs 3 = [.escalate 1 2 3_600_000] ∧
    MayWait (stateAt step Limits.default evs 4) r1 .plain := by
  decide

/--
info: 'Notice.Faults.ObligationControllerPoint.control' depends on axioms: [propext]
-/
#guard_msgs in #print axioms control

end Notice.Faults.ObligationControllerPoint
