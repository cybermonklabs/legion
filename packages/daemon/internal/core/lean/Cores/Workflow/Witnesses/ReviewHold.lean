import Cores.Workflow.ReviewHandler

/-!
# A request for changes while a different task verifies

Use the same passed input and reviewing attester as the review-stall fixture, but take them from
`ReviewHandler` so the witness builds without the progress proofs. As in the engine test,
`a` has passed, `c` reviews `a` and has filed its own report, and a person requests changes on
`c`'s open pull request. The distinct task `m`, which needs `c`, is at its merge.
-/

namespace Workflow.Witnesses.ReviewHold

private def inputA : Task := { ReviewHandler.inputA with readComparedKnown := true }

private def reviewerC : Task :=
  { ReviewHandler.reviewer with
    id := "c", line := [ReviewHandler.reviewStep], joinedHead := "c1", pullHead := "c1" }

private def mergerM (state : TaskState) : Task :=
  { (default : Task) with
    id := "m", line := [{ ReviewHandler.implStep with claim := "LEG-9/impl-m" }, ReviewHandler.mergeStep],
    «at» := 2, state, needs := ["c"], passedHead := "m1", joinedHead := "m1",
    pullState := PullRequestMerged, pullHead := "m1" }

private def reviewRow : Row :=
  { (default : Row) with
    task := "c", place := 1, role := Reviewer, claim := ReviewHandler.reviewStep.claim,
    completed := 100, verdict := VerdictPass, commit := "c1", record := "review-c-1" }

private def reviewing (mergeState : TaskState) (wait : String) : State :=
  let s := ReviewHandler.reviewing
  { s with
    pullRequest := { s.pullRequest with task := "c", head := "c1" },
    tasks := [inputA, { reviewerC with wait }, mergerM mergeState], rows := [reviewRow],
    runs := s.runs.map (fun r => if r.task == "m" then { r with task := "c" } else r),
    openRuns := s.openRuns.map (fun r => { r with task := "c" }) }

private def rejection : ReviewFact :=
  { ReviewHandler.changesRequested with
    task := "c", head := "c1", body := "A fails.", byApp := false, byReviewer := false, answered := false }

private def decidedRow : Row :=
  { reviewRow with decision := { (default : ReviewDecision) with
    state := DecisionChangesRequested, head := "c1", body := "A fails.", person := true } }

private def failedA : Attestation :=
  { task := "a", attester := "c", position := 1, entry := 1, attempt := 1,
    sourceHead := "a1", readHead := "c1", verdict := VerdictFail, report := "review-c-1" }

private def verifyingOut : State × List Effect := reviewHandler (reviewing TaskVerifying "") 200 rejection

/-- The rejection records `c`'s decision and failure of `a`; it only changes the waits of `a` and `c`.
In particular, the failed input keeps its place and pass count, and the merging task still verifies. -/
theorem rejection_holds_passed_input :
    verifyingOut.1.tasks =
      [{ inputA with wait := WaitVerifying }, { reviewerC with wait := WaitVerifying }, mergerM TaskVerifying] ∧
    verifyingOut.1.rows = [decidedRow] ∧ verifyingOut.1.evidence = [failedA] ∧ verifyingOut.2 = [] := by
  decide +kernel

/-- The same rejection returns the same failed input when `m` is done, not verifying. -/
theorem rejection_returns_without_verifier :
    let out := reviewHandler (reviewing TaskDone "") 200 rejection
    out.1.tasks =
      [{ inputA with state := TaskRunning, pass := 1 }, { reviewerC with wait := WaitAttestation }, mergerM TaskDone] ∧
    out.1.rows = [decidedRow] ∧ out.1.evidence = [failedA] := by
  decide +kernel

/-- With only `c`'s wait changed from `rejection_holds_passed_input`, the same review is consumed but
writes no decision, evidence, task change or effect. -/
theorem held_reviewer_does_not_decide :
    let s := reviewing TaskVerifying WaitVerifying
    reviewHandler s 200 rejection = ({ s with movedAt := 200 }, []) := by
  decide +kernel

/-- Settle can also see a decision already on the reviewer's row, without a new deciding fact. -/
private def settleRejected (wait : String) : Option (State × List Effect) :=
  let s := { reviewing TaskVerifying wait with rows := [decidedRow] }
  let st : Stepping := { s, effects := [], «at» := 200 }
  (engineSettleReview st 1 decidedRow default reviewByOther false).map (fun out => (out.s, out.effects))

/-- A held reviewer cannot settle a rejection already recorded on its row. -/
theorem held_reviewer_does_not_settle :
    let s := { reviewing TaskVerifying WaitVerifying with rows := [decidedRow] }
    settleRejected WaitVerifying = some (s, []) := by
  decide +kernel

/-- Without the reviewer's wait, settling that same decision records the input's failing attestation. -/
theorem unheld_reviewer_settles :
    (settleRejected "").map (fun out => out.1.evidence) = some [failedA] := by
  decide +kernel

/-- info: 'Workflow.Witnesses.ReviewHold.rejection_holds_passed_input' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms rejection_holds_passed_input
/--
info: 'Workflow.Witnesses.ReviewHold.rejection_returns_without_verifier' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms rejection_returns_without_verifier
/-- info: 'Workflow.Witnesses.ReviewHold.held_reviewer_does_not_decide' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms held_reviewer_does_not_decide
/-- info: 'Workflow.Witnesses.ReviewHold.held_reviewer_does_not_settle' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms held_reviewer_does_not_settle
/-- info: 'Workflow.Witnesses.ReviewHold.unheld_reviewer_settles' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms unheld_reviewer_settles

end Workflow.Witnesses.ReviewHold
