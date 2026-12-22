import Cores.Workflow.Witnesses.Round

/-!
# Only the given review entry moves the reviewed head

A generation clear keeps the run's entry number but removes its task. A completion of
that cleared entry is refused. After a return and promotion, the prior entry is stale.
The current given entry records both the reviewed head and the per-run read.
-/

namespace Workflow.Witnesses.ClearedEntryReview

open Workflow Workflow.Rows.Fixtures Workflow.Witnesses.Round

/-- The reviewer's run at place 2 of entry `entry`, its entry's task given where `taskGiven`. -/
def reviewerRun (entry : Int64) (taskGiven : Bool) : Run := { run "a" 2 Reviewer entry with given := taskGiven }

/-- Task `a` at its review, the implementer's run of entry 1 and the reviewer's run `rr`, its own pull request open at
`h2` with GitHub's merge state clean, the reviewer's row completed at `h2` with no decision and no reviewed commit. -/
def atReview (rr : Run) : State :=
  { issue [task "a" line 2] [run "a" 1 Implementer 1, rr] with
    pullRequest := { pull "h2" MergeStateClean with task := "a" }, rows := [Workflow.Witnesses.Round.reviewRow default] }

/-- After the store's generation clear: the reviewer's run keeps entry 1, its entry's task emptied. -/
def cleared : State := atReview (reviewerRun 1 false)

/-- The minimal control: entry 1 stands with its task given. -/
def givenHere : State := atReview (reviewerRun 1 true)

/-- A return raises entry 2 for new work, so the previous entry cannot complete it. -/
def promoted : State := atReview { reviewerRun 2 true with movedBack := true }

/-- Legion's own approval of `acme/app#7` at `h2`, the review App's for the reviewer's claim and `entry`. -/
def ownApproval (entry : Int64) : Event := reviewEvent (appReview DecisionApproved entry) MergeStateClean

/-- The reviewer's completion of the named entry at the current head. -/
def approvalCompletion (entry : Int64) : Event :=
  NewReport 400 { reportOf ("review-a-" ++ toString entry) Reviewer "a" entry VerdictPass "approved" with
    body := "ship it", record := "rec-a", version := 1, session := "s-review" }

/-- The reviewer's row at place 2 after the step `stepFn` takes `e` at `s`. -/
def reviewerRow (stepFn : State → Event → State × List Effect) (s : State) (e : Event) : Row :=
  rowAt (stepFn s e).1.rows "a" 2 Reviewer

/-- The review read Legion's own review of `entry` at `h2` records. -/
def readAt (entry : Int64) : ReviewRead := { claim := Workflow.Witnesses.Round.reviewerClaim, head := "h2", entry }

/-- A refusal emits its answer but spends no completion and makes no other write. -/
def ClearedRefused (out : State × List Effect) : Prop :=
  out.1 = { cleared with lastEffect := cleared.lastEffect + 1 } ∧
    out.2.map (fun e => (e.kind, e.refuse.status, e.refuse.code)) =
      [(EffectRefuse, 403, "VERDICT_CALLER_FORBIDDEN")]

theorem cleared_review_moves_nothing : ClearedRefused (step cleared (approvalCompletion 1)) := by
  exact And.intro (by decide +kernel) (by decide +kernel)

theorem given_review_moves_commit :
    (reviewerRow step givenHere (approvalCompletion 1)).reviewedHead = "h2" ∧
      (reviewerRow step givenHere (approvalCompletion 1)).reviews = [readAt 1] := by
  decide +kernel

theorem promoted_review_moves_commit :
    (reviewerRow step promoted (approvalCompletion 2)).reviewedHead = "h2" ∧
      (reviewerRow step promoted (approvalCompletion 2)).reviews = [readAt 2] := by
  decide +kernel

theorem promoted_old_review_moves_nothing :
    let out := step promoted (approvalCompletion 1)
    out.2.any (fun e => e.kind == EffectRefuse && e.refuse.code == "HANDOFF_STALE_ENTRY") = true ∧
      out.1.applied = promoted.applied ∧ out.1.rows = promoted.rows := by
  repeat' apply And.intro
  all_goals decide +kernel

/-- Only the current given entry can write the read; a raw approval does not write it. -/
def ReviewMovesOnlyGiven (stepFn : State → Event → State × List Effect) : Prop :=
  (reviewerRow stepFn cleared (ownApproval 1)).reviewedHead = "" ∧
    ClearedRefused (stepFn cleared (approvalCompletion 1)) ∧
    (reviewerRow stepFn promoted (approvalCompletion 2)).reviewedHead = "h2" ∧
    (reviewerRow stepFn promoted (approvalCompletion 2)).reviews = [readAt 2]

theorem review_moves_only_given : ReviewMovesOnlyGiven step := by
  exact ⟨by decide +kernel, cleared_review_moves_nothing, promoted_review_moves_commit⟩

/--
info: 'Workflow.Witnesses.ClearedEntryReview.cleared_review_moves_nothing' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms cleared_review_moves_nothing
/--
info: 'Workflow.Witnesses.ClearedEntryReview.given_review_moves_commit' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms given_review_moves_commit
/--
info: 'Workflow.Witnesses.ClearedEntryReview.promoted_review_moves_commit' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms promoted_review_moves_commit
/--
info: 'Workflow.Witnesses.ClearedEntryReview.promoted_old_review_moves_nothing' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms promoted_old_review_moves_nothing
/--
info: 'Workflow.Witnesses.ClearedEntryReview.review_moves_only_given' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms review_moves_only_given

end Workflow.Witnesses.ClearedEntryReview
