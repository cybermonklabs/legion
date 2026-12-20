import Cores.Workflow.ProgressStallsReview
import Cores.Workflow.Faults.UnstoodWaits

/-!
# ReviewRouteWaits: the review handler's route without the unstood rejoin (INFRA-6532, t-g1-rhb)

`Progress.Stalls.reviewHandler_rejoins` reads the review handler's route (`ProgressStallsReview.lean`) on the copy: after
fact 2, `m`, which implements nothing, waits ready for its attestation at its review, its row not completed and
requesting changes, and the settle rejoins it. On #10082's copy the same route stalled: its settle skipped a wait whose
work does not stand before any rejoin. This module plants that pass on the route and refutes it by the rule the copy
proves (`Faults.UnstoodWaits.rule`, `UnstoodMoves`).

- `rvPre`: the route's state at fact 2's settle, before any pass: `a` passed at `a1`, `m` waits for its attestation at
  its review, its reviewer's row as the handler wrote it (`rvHandled`).
- `review_case`: `m` is the rule's case there.
- `refutes_review`: #10082's pass (`Faults.UnstoodWaits.basePass`) leaves `m` waiting, so it breaks the rule.
- `review_controls`: the copy's pass rejoins `m` there. With `m`'s row completed (its work standing) the copy and the
  planted pass leave `m` alike, so they differ by the work's standing alone.
-/

namespace Workflow.Faults.ReviewRouteWaits

open Workflow Workflow.SettleAttest Workflow.Progress.Stalls Workflow.Faults.UnstoodWaits

/-- The route's state at fact 2's settle, before any pass: `a` passed at `a1`; `m` waits for its attestation at its
review, its reviewer's row the handler's write. -/
def rvPre : State :=
  { rvAfter2 with
    tasks := [rvAfter2.tasks.getD 0 default, { rvReviewer with wait := WaitAttestation }],
    rows := (rvAfter2.rows.filter (·.task != "m")) ++ rvHandled.rows }

def rvPreSt : Stepping := { s := rvPre, effects := [], «at» := 300 }

/-- `rvPre` with `m`'s reviewer's row completed, its work standing. -/
def rvStoodSt : Stepping :=
  { rvPreSt with
    s := { rvPre with
      rows := (rvAfter2.rows.filter (·.task != "m")) ++
        [{ rvHandled.rows.getD 0 default with completed := 270, commit := "m1", record := "rec-rev", decision := default }] } }

/-- `m` is the rule's case on `rvPreSt`: it implements nothing, waits ready for its attestation where its work does not
stand, and its line holds an attesting place. -/
theorem review_case :
    (rvPreSt.s.tasks.map (·.id)).Nodup ∧ rvPreSt.s.attests = true ∧ rvPreSt.s.lingers = false ∧
      1 < rvPreSt.s.tasks.length ∧ WaitsReady rvPreSt.s (rvPreSt.s.tasks.getD 1 default) ∧
      ¬ WorkStandsDoc rvPreSt.s (rvPreSt.s.tasks.getD 1 default) ∧
      (stepAt (rvPreSt.s.tasks.getD 1 default) (firstAttesting (rvPreSt.s.tasks.getD 1 default))).2 = true ∧
      (implements (rvPreSt.s.tasks.getD 1 default) = true →
        ¬ ReviewLets rvPreSt.s (rvPreSt.s.tasks.getD 1 default)) := by
  decide +kernel

/-- The controls: on `rvPreSt` the copy's pass rejoins `m` and #10082's pass leaves it waiting; with `m`'s row completed
both leave `m` alike, running at its review and waiting for nothing. -/
theorem review_controls :
    ((Workflow.settlePass rvPreSt).s.tasks.getD 1 default).wait = WaitJoin ∧
      ((basePass rvPreSt).s.tasks.getD 1 default).wait = WaitAttestation ∧
      ((Workflow.settlePass rvStoodSt).s.tasks.getD 1 default).wait = "" ∧
      ((basePass rvStoodSt).s.tasks.getD 1 default).wait = "" ∧
      ((Workflow.settlePass rvStoodSt).s.tasks.getD 1 default).«at» =
        ((basePass rvStoodSt).s.tasks.getD 1 default).«at» := by
  decide +kernel

/-- **#10082's pass breaks the rule on the review handler's route**: it leaves `m` waiting where its work does not
stand. -/
theorem refutes_review : ¬ UnstoodMoves basePass := by
  intro h
  obtain ⟨hN, ha, hl, hj, hw, hu, hok, hlets⟩ := review_case
  exact h rvPreSt hN ha hl 1 hj hw hu hok hlets review_controls.2.1

/-- info: 'Workflow.Faults.ReviewRouteWaits.review_case' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms review_case
/-- info: 'Workflow.Faults.ReviewRouteWaits.review_controls' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms review_controls
/-- info: 'Workflow.Faults.ReviewRouteWaits.refutes_review' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes_review

end Workflow.Faults.ReviewRouteWaits
