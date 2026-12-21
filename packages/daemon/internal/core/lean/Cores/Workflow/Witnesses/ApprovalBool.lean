import Cores.Workflow.Witnesses.Round

/-!
# The table of the approval's reset events (`resetBy`)

A new commit that is no merge of main resets approval and stales the reviewers' and testers' passes.
Changes that keep the head, including a base change, and merges of main do not reset approval. A
GitHub review, including a dismissal or request for changes, is not a workflow verdict and does not
even reach the reset classifier. The reviewer's authorized completion can set or clear approval.

The merger told to hold while the approval reads no hears why it last reset, in brackets, and no brackets where it
never reset (`hold_words_never_reset`, `hold_words_reset`; `holdWhy`, `Step.lean`).
-/

namespace Workflow.Witnesses.ApprovalBool

open Workflow Workflow.Witnesses.Round

/-- A review of task `a`'s own pull request in `state`. -/
def review (state : String) : Review := { appReview state 1 with id := 12 }

/-- Task `a`'s own pull request at `head` on `base`. -/
def at_head (head base : String) : PullRequest := { pull head MergeStateClean with base }

/-- 1. A new commit that is no merge of main resets, and the testers' passes go stale with the reviewers'. -/
theorem new_work_resets :
    resetBy (.change (at_head "h2" "main") (at_head "h3" "main") true) =
      some ("a new commit that is no merge of main: a change of the task's work, a rebase or a force-push", true) := by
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

/-- A GitHub approval does not affect state or effects. -/
theorem approval_keeps :
    step approvedAtMerge (reviewEvent (review DecisionApproved) MergeStateClean) = (approvedAtMerge, []) := by
  decide +kernel

/-- A GitHub comment does not affect state or effects. -/
theorem comment_keeps :
    step approvedAtMerge (reviewEvent (review "commented") MergeStateClean) = (approvedAtMerge, []) := by
  decide +kernel

/-- The merger at a merge whose approval never read yes and never reset (`resetWhy` empty: a push before a first
approval) is told to hold with no empty brackets. -/
theorem hold_words_never_reset :
    mergeHoldWords (at_head "h2" "main") (holdWhy (at_head "h2" "main") default) =
      "Do not merge pull request acme/app#7 now: its approval reads no; a review that approves the head sets it " ++
        "to yes." := by
  decide

/-- The merger at a merge whose approval reset is told why, in brackets. -/
theorem hold_words_reset :
    mergeHoldWords (at_head "h2" "main")
        (holdWhy { at_head "h2" "main" with resetWhy := "a review was dismissed" } default) =
      "Do not merge pull request acme/app#7 now: its approval reads no (a review was dismissed); a review that " ++
        "approves the head sets it to yes." := by
  decide

/-- info: 'Workflow.Witnesses.ApprovalBool.new_work_resets' does not depend on any axioms -/
#guard_msgs in #print axioms new_work_resets

end Workflow.Witnesses.ApprovalBool
