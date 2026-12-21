import Cores.Workflow.Witnesses.Round

/-!
# An authorized completion records its commit only for the current, given entry

The store's generation clear removes the run's given task without changing the run's entry number until promotion.
A completion of that cleared entry is refused. The same completion of a given entry records the reviewed commit,
as does a completion of the promoted entry. A completion of the old entry after promotion is refused.
The corresponding raw GitHub webhooks do not change workflow state or emit effects.
-/

namespace Workflow.Witnesses.ClearedEntryReview

open Workflow Workflow.Rows.Fixtures Workflow.Witnesses.Round

/-- The reviewer's run at place 2 of entry `entry`, its entry's task given where `taskGiven`. -/
def reviewerRun (entry : Int64) (taskGiven : Bool) : Run := { run "a" 2 Reviewer entry with given := taskGiven }

/-- Task `a` at its review, the implementer's run of entry 1 and the reviewer's run `rr`, its own pull request open at
`h2` with GitHub's merge state clean, the reviewer's row completed at `h2` with no decision and no reviewed commit. -/
def atReview (rr : Run) : State :=
  { issue [task "a" line 2] [run "a" 1 Implementer 1, rr] with
    pullRequest := pull "h2" MergeStateClean, rows := [Round.reviewRow default] }

/-- After the store's generation clear: the reviewer's run keeps entry 1, its entry's task emptied. -/
def cleared : State := atReview (reviewerRun 1 false)

/-- The minimal control: entry 1 stands with its task given. -/
def givenHere : State := atReview (reviewerRun 1 true)

/-- After the promotion: the reviewer's run raised to entry 2, its entry's task given. -/
def promoted : State := atReview (reviewerRun 2 true)

/-- Legion's own approval of `acme/app#7` at `h2`, the review App's for the reviewer's claim and `entry`. -/
def ownApproval (entry : Int64) : Event := reviewEvent (appReview DecisionApproved entry) MergeStateClean

/-- The reviewer's row at place 2 after the step `stepFn` takes `e` at `s`. -/
def reviewerRow (stepFn : State → Event → State × List Effect) (s : State) (e : Event) : Row :=
  rowAt (stepFn s e).1.rows "a" 2 Reviewer

/-- The review read Legion's own review of `entry` at `h2` records. -/
def readAt (entry : Int64) : ReviewRead := { claim := Workflow.Witnesses.Round.reviewerClaim, head := "h2", entry }

/-- The authorized report naming `entry`, at the same head as the webhooks. -/
def approvalReport (entry : Int64) : Event :=
  NewReport 300 { completion VerdictPass with entry }

theorem cleared_review_moves_nothing :
    let out := step cleared (approvalReport 1)
    step cleared (ownApproval 1) = (cleared, []) ∧
      out.2.map (·.refuse.code) = ["VERDICT_CALLER_FORBIDDEN"] ∧ out.1.rows = cleared.rows ∧
      out.1.pullRequest = cleared.pullRequest ∧ out.1.tasks = cleared.tasks := by
  decide +kernel

theorem given_review_moves_commit :
    step givenHere (ownApproval 1) = (givenHere, []) ∧
      (reviewerRow step givenHere (approvalReport 1)).reviewedHead = "h2" ∧
      (reviewerRow step givenHere (approvalReport 1)).reviews = [readAt 1] := by
  decide +kernel

theorem promoted_review_moves_commit :
    step promoted (ownApproval 2) = (promoted, []) ∧
      (reviewerRow step promoted (approvalReport 2)).reviewedHead = "h2" ∧
      (reviewerRow step promoted (approvalReport 2)).reviews = [readAt 2] := by
  decide +kernel

theorem promoted_old_review_moves_nothing :
    let out := step promoted (approvalReport 1)
    step promoted (ownApproval 1) = (promoted, []) ∧
      out.2.map (·.refuse.code) = ["HANDOFF_STALE_ENTRY"] ∧ out.1.rows = promoted.rows ∧
      out.1.pullRequest = promoted.pullRequest ∧ out.1.tasks = promoted.tasks := by
  decide +kernel

/-- A cleared or superseded entry cannot record a commit. The current, given entry can, only by completion. -/
def ReviewMovesOnlyGiven (stepFn : State → Event → State × List Effect) : Prop :=
  stepFn cleared (ownApproval 1) = (cleared, []) ∧
    (stepFn cleared (approvalReport 1)).1.rows = cleared.rows ∧
    (stepFn promoted (approvalReport 1)).1.rows = promoted.rows ∧
    (reviewerRow stepFn promoted (approvalReport 2)).reviewedHead = "h2"

theorem review_moves_only_given : ReviewMovesOnlyGiven step :=
  ⟨cleared_review_moves_nothing.1, cleared_review_moves_nothing.2.2.1,
    promoted_old_review_moves_nothing.2.2.1, promoted_review_moves_commit.2.1⟩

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
