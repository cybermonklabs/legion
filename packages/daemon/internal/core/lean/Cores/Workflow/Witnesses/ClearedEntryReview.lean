import Cores.Workflow.Witnesses.Round

/-!
# Only the given review entry moves the reviewed head

A generation clear keeps the run's entry number but removes its task. A completion of
that cleared entry is refused. After a return and promotion, the prior entry is stale.
The current given entry records both the reviewed head and the per-run read.
-/

namespace Workflow.Witnesses.ClearedEntryReview

open Workflow Workflow.Rows.Fixtures Workflow.Witnesses.Round

def reviewHead : String := "abcdef0123456789abcdef0123456789abcdef01"

/-- The reviewer's run at place 2 of entry `entry`, its entry's task given where `taskGiven`. -/
def reviewerRun (entry : Int64) (taskGiven : Bool) : Run :=
  { run "a" 2 Reviewer entry with given := taskGiven, reviewType := true }

/-- Task `a` at review with run `rr`, its own clean pull request at `reviewHead`, and no prior decision. -/
def atReview (rr : Run) : State :=
  let pr := { pull reviewHead MergeStateClean with task := "a" }
  let row := { Workflow.Witnesses.Round.reviewRow default with commit := reviewHead }
  { issue [task "a" line 2] [run "a" 1 Implementer 1, rr] with pullRequest := pr, rows := [row] }

/-- After the store's generation clear: the reviewer's run keeps entry 1, its entry's task emptied. -/
def cleared : State := atReview (reviewerRun 1 false)

/-- The minimal control: entry 1 stands with its task given. -/
def givenHere : State := atReview (reviewerRun 1 true)

/-- A return raises entry 2 for new work, so the previous entry cannot complete it. -/
def promoted : State := atReview { reviewerRun 2 true with movedBack := true }

/-- An App approval of the launch head, as used by the historical plant. -/
def ownApproval (entry : Int64) : Event :=
  let pr := { pull reviewHead MergeStateClean with task := "a" }
  let rv := { appReview DecisionApproved entry with head := reviewHead }
  NewPullRequest 300 { task := "a", pullRequest := pr, tells := false, cause := CauseReview, review := rv }

/-- The reviewer's completion of the named entry at the current head. -/
def approvalCompletion (entry : Int64) : Event :=
  NewReport 400 { reportOf ("review-a-" ++ toString entry) Reviewer "a" entry VerdictPass "approved" with
    commit := reviewHead, body := "ship it", record := "rec-a", version := 1, session := "s-review" }

/-- The reviewer's row at place 2 after the step `stepFn` takes `e` at `s`. -/
def reviewerRow (stepFn : State → Event → State × List Effect) (s : State) (e : Event) : Row :=
  rowAt (stepFn s e).1.rows "a" 2 Reviewer

/-- The current entry's read of the reported commit. -/
def readAt (entry : Int64) : ReviewRead := { claim := Workflow.Witnesses.Round.reviewerClaim, head := reviewHead, entry }

/-- A refusal emits its answer but spends no completion and makes no other write. -/
def ClearedRefused (out : State × List Effect) : Prop :=
  out.1 = { cleared with lastEffect := cleared.lastEffect + 1 } ∧
    out.2.map (fun e => (e.kind, e.refuse.status, e.refuse.code)) =
      [(EffectRefuse, 403, "VERDICT_CALLER_FORBIDDEN")]

theorem cleared_review_moves_nothing : ClearedRefused (step cleared (approvalCompletion 1)) := by
  exact And.intro (by decide +kernel) (by decide +kernel)

theorem given_review_moves_commit :
    (reviewerRow step givenHere (approvalCompletion 1)).reviewedHead = reviewHead ∧
      (reviewerRow step givenHere (approvalCompletion 1)).reviews = [readAt 1] := by
  decide +kernel

theorem promoted_review_moves_commit :
    (reviewerRow step promoted (approvalCompletion 2)).reviewedHead = reviewHead ∧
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
    (reviewerRow stepFn promoted (approvalCompletion 2)).reviewedHead = reviewHead ∧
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
