import Cores.Workflow.Witnesses.Round

/-!
# The table of the approval's reset events (`resetBy`)

New work at a different head resets approval and stales the reviewers' and testers' passes,
unless it returns to the exact approved commit. Changes that keep the head and forward
merges do not reset approval. GitHub reviews do not reach the reset classifier; an
authorized review completion can set or clear approval.

The merger told to hold while the approval reads no hears why it last reset, in brackets, and no brackets where it
never reset (`hold_words_never_reset`, `hold_words_reset`; `holdWhy`, `Step.lean`).
-/

namespace Workflow.Witnesses.ApprovalBool

open Workflow Workflow.Witnesses.Round

/-- A review of task `a`'s own pull request in `state`. -/
def review (state : String) : Review := { appReview state 1 with id := 12 }

/-- Task `a`'s own pull request at `head` on `base`. -/
def at_head (head base : String) : PullRequest := { pull head MergeStateClean with base }

/-- 1. A head change without a forward merge of main resets, and the testers' passes go stale with the reviewers'
(c2101c3a's words, `core/workflow/approval.go:248`). -/
theorem new_work_resets :
    resetBy (.change (at_head "h2" "main") (at_head "h3" "main") true) =
      some ("the head changed without a forward merge of main", true) := by
  decide

/-- 1, its exception (c2101c3a, `core/workflow/approval.go:244-247`): new work back at the exact head the approval that
reads yes approved resets nothing; to any other head it still resets. -/
theorem return_to_approved_head_keeps :
    resetBy (.change { at_head "h3" "main" with approval := { yes := true, head := "h2" } } (at_head "h2" "main") true)
      = none ∧
    resetBy (.change { at_head "h3" "main" with approval := { yes := true, head := "h2" } } (at_head "h4" "main") true)
      = some ("the head changed without a forward merge of main", true) := by
  decide

/-- An approved own pull request at its merge. -/
def approvedAtMerge : State := atMerge (approval true)

/-- A GitHub dismissal is inert even when approval reads yes. -/
theorem dismissal_resets :
    step approvedAtMerge (reviewEvent (review "dismissed") MergeStateClean) = (approvedAtMerge, []) := by
  decide +kernel

/-- A GitHub request for changes is inert even when approval reads yes. -/
theorem request_for_changes_resets :
    step approvedAtMerge (reviewEvent (review DecisionChangesRequested) MergeStateClean) = (approvedAtMerge, []) := by
  decide +kernel

/-- The reviewer's authorized changes verdict clears approval and returns the task. -/
theorem completion_clears_approval :
    let s := { at_ 2 1 MergeStateClean with pullRequest.approval := { yes := true, head := "h2" } }
    let out := step s (NewReport 200 { completion VerdictFail with returnTo := 1 })
    out.1.pullRequest.approval = default ∧ out.1.pullRequest.resetWhy = "the reviewer requested changes" ∧
      (out.1.tasks.getD 0 default).«at» = 1 := by
  decide +kernel

/-- A merge of main moves the head and resets nothing, extra edits included. -/
theorem merge_of_main_keeps : resetBy (.change (at_head "h2" "main") (at_head "h3" "main") false) = none := by
  decide

/-- A change of the base branch, the head where it was, resets nothing. -/
theorem base_change_keeps : resetBy (.change (at_head "h2" "main") (at_head "h2" "release") false) = none := by
  decide

/-- A change of the base branch resets nothing even where the event's flag of new work is set: no new commit came. -/
theorem base_change_with_work_flag_keeps :
    resetBy (.change (at_head "h2" "main") (at_head "h2" "release") true) = none := by
  decide

/-- An event that leaves the head where it was resets nothing. -/
theorem same_head_keeps : resetBy (.change (at_head "h2" "main") (at_head "h2" "main") true) = none := by
  decide

/-- Even with the new-work flag, returning from `h3` to the exact approved commit `h2`
keeps the binding and the prior reset reason. -/
theorem return_to_approved_head_keeps :
    let old := { at_head "h3" "main" with approval := { yes := true, head := "h2" }, resetWhy := "prior reason" }
    let p : PullRequestEvent := { task := "a", tells := false, pullRequest := at_head "h2" "main", newWork := true }
    resetBy (.change old p.pullRequest p.newWork) = none ∧
      (gatePull old p).approval = old.approval ∧ (gatePull old p).resetWhy = old.resetWhy := by
  decide

/-- The yes bit alone is not an approval bound to the return destination. -/
theorem return_without_binding_resets :
    let old := { at_head "h3" "main" with approval := { yes := true } }
    let p : PullRequestEvent := { task := "a", tells := false, pullRequest := at_head "h2" "main", newWork := true }
    (gatePull old p).approval = default ∧
      (gatePull old p).resetWhy = "the head changed without a forward merge of main" := by
  decide

/-- An open pull request with no reviewer or reruns can get a merge mark without approval. -/
theorem reviewerless_merge_without_approval :
    let s := atMerge default
    let tasks := s.tasks.map fun t => { t with line := t.line.filter (·.role != Reviewer), «at» := 2 }
    let st := stepping { s with tasks }
    let out := tellMerger st 0
    out.s.pullRequest.mergerTold = "merge@h2" ∧ out.s.pullRequest.approval = st.s.pullRequest.approval := by
  decide +kernel

/-- At a merge that has a reviewer, an unchanged legacy no-approval record emits nothing. -/
theorem unbound_legacy_merge_is_noop :
    let st := stepping (atMerge default)
    tellMerger st 0 = st := by
  rfl

/-- An expiry when no round stands does not consume the incoming changed-head snapshot. -/
theorem expired_round_snapshot_is_noop :
    let p : PullRequestEvent := {
      task := "a", tells := false, cause := CauseDeferredReviewExpired
      pullRequest := at_head "h3" "main", newWork := true }
    step approvedAtMerge (NewPullRequest 300 p) = (approvedAtMerge, []) := by
  decide +kernel

/-- A GitHub approval does not affect state or effects. -/
theorem approval_keeps :
    step approvedAtMerge (reviewEvent (review DecisionApproved) MergeStateClean) = (approvedAtMerge, []) := by
  decide +kernel

/-- A GitHub comment does not affect state or effects. -/
theorem comment_keeps :
    step approvedAtMerge (reviewEvent (review "commented") MergeStateClean) = (approvedAtMerge, []) := by
  decide +kernel

/-- Task `a` at its merge on `Witnesses/Round.lean`'s line, which has a reviewer's step: since S3's Go c2101c3a
`holdWhy` names the approval only on such a line (`core/workflow/approval.go:129-142`). -/
def reviewedTask : Task := Workflow.Rows.Fixtures.task "a" line 3

/-- The merger at a merge whose approval never read yes and never reset (`resetWhy` empty: a push before a first
approval) is told to hold with no empty brackets. -/
theorem hold_words_never_reset :
    mergeHoldWords (at_head "h2" "main") (holdWhy (at_head "h2" "main") reviewedTask) =
      "Do not merge pull request acme/app#7 now: its approval reads no; a review that approves the head sets it " ++
        "to yes." := by
  decide

/-- The merger at a merge whose approval reset is told why, in brackets. -/
theorem hold_words_reset :
    mergeHoldWords (at_head "h2" "main")
        (holdWhy { at_head "h2" "main" with resetWhy := "a review was dismissed" } reviewedTask) =
      "Do not merge pull request acme/app#7 now: its approval reads no (a review was dismissed); a review that " ++
        "approves the head sets it to yes." := by
  decide

/-- info: 'Workflow.Witnesses.ApprovalBool.new_work_resets' does not depend on any axioms -/
#guard_msgs in #print axioms new_work_resets
/-- info: 'Workflow.Witnesses.ApprovalBool.return_to_approved_head_keeps' does not depend on any axioms -/
#guard_msgs in #print axioms return_to_approved_head_keeps

end Workflow.Witnesses.ApprovalBool
