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
breaks `ControllerOnlyWhenDue` clause 1 under the default keep: at 1,880,000 the recipient takes the
notice, nothing refused it, and its keep runs to 3,600,000, where the model leaves it at its
recipient.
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

example : effectsAt step Limits.default evs 3 = [.escalate 1 2] ∧
    effectsAt Notice.step Limits.default evs 3 = [] ∧
    MayWait (stateAt step Limits.default evs 4) r1 .plain := by decide

end Notice.Faults.ObligationControllerPoint
