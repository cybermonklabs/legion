import Cores.Workflow.Witnesses.Round

/-!
# Legion's own review of a cleared entry moves no commit

The store's generation clear empties a run's entry task and keeps its entry number until the promotion raises the next
entry (`record/store_generation.go:385-388` at 3e5132c7). The loader reads that run as given no task (`Run.given`, from
`Given: run.Entry.Task != ""`, `corerun/workflowcore/load.go:666` on `origin/infra-3570/s3-review-round` at 8ebab77c). So a
review from before a re-admission that names the cleared entry is of another run, and moves no commit (R27: "A review
of another run moves nothing"; the deleted engine's `reviewedCommitStays`, `workflow/review.go:1262-1265` at 3e5132c7).
`decideEach` moves the commit only for the entry that stands with its task given.

Issue `LEG-7` (`Witnesses/Round.lean`): task `a` on implement (1), review (2), merge (3), at its review, its own pull
request `acme/app#7` open at `h2`, the reviewer's row completed at `h2` with no reviewed commit.

- `cleared_review_moves_nothing`: the reviewer's run of entry 1 cleared (`given` false). Legion's own approval for the
  reviewer's claim and entry 1, at `h2`, still decides the round (who decides is not changed), and moves no commit: the
  reviewer's row keeps no reviewed head and no review read.
- Controls: `given_review_moves_commit`, the same review where entry 1 stands with its task given, moves the commit to
  `h2`; `promoted_review_moves_commit`, after the promotion raised entry 2 with its task given, Legion's own approval
  for entry 2 moves it; `promoted_old_review_moves_nothing`, after the promotion, the review of entry 1 is of an earlier
  run and decides nothing.

`ReviewMovesOnlyGiven` states the cleared case and the promoted control of a step; the copy meets it
(`review_moves_only_given`), and `Faults/ClearedEntryMoves.lean`, the guard without `given`, is refuted by it.
-/

namespace Workflow.Witnesses.ClearedEntryReview

open Workflow Workflow.Rows.Fixtures Workflow.Witnesses.Round

/-- The reviewer's run at place 2 of entry `entry`, its entry's task given where `taskGiven`. -/
def reviewerRun (entry : Int64) (taskGiven : Bool) : Run := { run "a" 2 Reviewer entry with given := taskGiven }

/-- Task `a` at its review, the implementer's run of entry 1 and the reviewer's run `rr`, its own pull request open at
`h2` with GitHub's merge state clean, the reviewer's row completed at `h2` with no decision and no reviewed commit. -/
def atReview (rr : Run) : State :=
  { issue [task "a" line 2] [run "a" 1 Implementer 1, rr] with
    pullRequest := pull "h2" MergeStateClean, rows := [reviewRow default] }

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

/-- The review of the cleared entry decides the round and moves no commit. -/
theorem cleared_review_moves_nothing :
    (reviewerRow step cleared (ownApproval 1)).decision.state = DecisionApproved ∧
      (reviewerRow step cleared (ownApproval 1)).reviewedHead = "" ∧
      (reviewerRow step cleared (ownApproval 1)).reviews = [] := by
  decide +kernel

/-- The control: the same review where entry 1 stands with its task given moves the commit to `h2`. -/
theorem given_review_moves_commit :
    (reviewerRow step givenHere (ownApproval 1)).reviewedHead = "h2" ∧
      (reviewerRow step givenHere (ownApproval 1)).reviews = [readAt 1] := by
  decide +kernel

/-- The control after the promotion: Legion's own approval of the promoted entry 2, its task given, moves the commit. -/
theorem promoted_review_moves_commit :
    (reviewerRow step promoted (ownApproval 2)).reviewedHead = "h2" ∧
      (reviewerRow step promoted (ownApproval 2)).reviews = [readAt 2] := by
  decide +kernel

/-- After the promotion, the review of entry 1 is of an earlier run: it decides nothing and moves no commit. -/
theorem promoted_old_review_moves_nothing :
    (reviewerRow step promoted (ownApproval 1)).decision.state = "" ∧
      (reviewerRow step promoted (ownApproval 1)).reviewedHead = "" ∧
      (reviewerRow step promoted (ownApproval 1)).reviews = [] := by
  decide +kernel

/-- A step moves the reviewed commit only for the entry that stands with its task given: on the table's case, Legion's
own review of the cleared entry moves none, and its review of the promoted entry moves it to `h2`. -/
def ReviewMovesOnlyGiven (stepFn : State → Event → State × List Effect) : Prop :=
  (reviewerRow stepFn cleared (ownApproval 1)).reviewedHead = "" ∧
    (reviewerRow stepFn cleared (ownApproval 1)).reviews = [] ∧
    (reviewerRow stepFn promoted (ownApproval 2)).reviewedHead = "h2"

/-- The copy meets `ReviewMovesOnlyGiven`. -/
theorem review_moves_only_given : ReviewMovesOnlyGiven step := by
  unfold ReviewMovesOnlyGiven
  decide +kernel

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
