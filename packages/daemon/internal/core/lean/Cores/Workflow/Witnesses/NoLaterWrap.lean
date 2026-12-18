import Cores.Workflow.StaleEvidenceOnce
import Cores.Workflow.Faults.StaleEvidenceStalls

/-!
# NoLaterWrap: a core step that breaks `NoLaterRow`, by an `Int64` wrap

`StaleEvidenceOnce.rerun_once` assumes no row of the attester's at its place is of a later join attempt or run
(`NoLaterRow`): `putAttestation` keeps a later row, so the rerun's pass would not land. The copy writes each row at the
attester's attempt and run entry then (`attestationsKept`, `approveAttestation`, `rejectedAttestation`), raises an
attempt only by one (`rejoinAttester`, `Attest.lean:906`) and mints an entry one past the highest (`enter`,
`Step.lean:242`). An `Int64` raise wraps: where `c`'s attempt is the largest `Int64`, the settle's rejoin makes it the
smallest, and its own row is then of a later attempt (`wrap_breaks`). The same settle from an attempt below the largest
keeps the premise (`no_wrap_keeps`, the control). That no other core route breaks the premise is not proved here.

The engine's record cannot reach the wrap: a join attempt is a Postgres `integer` the record raises itself
(`record/plan_tasks.go:248-249` at `1f57adef`), which fails where it would pass 2^31 - 1, and the apply fails where the
core's raised attempt differs from the record's (`corerun/workflowcore/save.go:287-298`).
-/

namespace Workflow.Witnesses.NoLaterWrap

open Workflow.Faults.StaleEvidenceStalls StaleEvidenceOnce

/-- The route's settle input (`waiting`) with `c`'s join attempt, and its row's, the largest `Int64`. -/
def atMax (n : Int64) : State :=
  { waiting with
    tasks := [waiting.tasks.getD 0 default, { waiting.tasks.getD 1 default with joinAttempt := n }],
    evidence := waiting.evidence.map fun a => { a with attempt := n } }

/-- `c` after the settle of `atMax n`. -/
def cAfter (n : Int64) : Task := (settleAttestations (at300 (atMax n))).s.tasks.getD 1 default

/-- **The route.** Before the settle the premise holds of `c`'s row of `a`; the settle rejoins `c` (its evidence is the
fail of `a` at `a1`), its attempt wraps to the smallest `Int64`, and the premise fails. -/
theorem wrap_breaks :
    NoLaterRow (atMax Int64.maxValue).evidence ((atMax Int64.maxValue).tasks.getD 1 default) 1 ["a"] ∧
      (cAfter Int64.maxValue).joinAttempt = Int64.minValue ∧
      ¬ NoLaterRow (settleAttestations (at300 (atMax Int64.maxValue))).s.evidence (cAfter Int64.maxValue) 1 ["a"] := by
  unfold NoLaterRow
  decide +kernel

/-- **The control.** From an attempt below the largest the same settle raises it past the row's, and the premise holds
after it. -/
theorem no_wrap_keeps :
    (cAfter 7).joinAttempt = 8 ∧
      NoLaterRow (settleAttestations (at300 (atMax 7))).s.evidence (cAfter 7) 1 ["a"] := by
  unfold NoLaterRow
  decide +kernel

end Workflow.Witnesses.NoLaterWrap

/-- info: 'Workflow.Witnesses.NoLaterWrap.wrap_breaks' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.Witnesses.NoLaterWrap.wrap_breaks
