import Cores.Workflow.Witnesses.Round

/-!
# The table of the approval's reset events (`resetBy`)

INFRA-3570 spec v117, R13, with the owner's answer to D7 (INFRA-3570 ask cb294037; LEGION 2026-12-19 00:52:59Z): the
approval of a task's own pull request is yes or no, and these events, and only these, set it to no when they happen:

1. a new commit that is no merge of main: a change of the task's work, a rebase, a force-push with new commits, or a
   commit of the reviewing agent (`new_work_resets`, with the testers' passes stale too);
2. a dismissal (`dismissal_resets`);
3. a request for changes (`request_for_changes_resets`).

A change of the base branch resets nothing (`base_change_keeps`, `base_change_with_work_flag_keeps`), and a merge of
main never resets, extra edits included (`merge_of_main_keeps`): the engine reads a merge commit with main among its
parents as a merge of main (`PullRequestEvent.newWork` false), with no comparison. An approving review and a comment
are no reset events (`approval_keeps`, `comment_keeps`), nor is an event that leaves the head where it was
(`same_head_keeps`). Each case is `decide` on the copy's one definition of the list, `resetBy` (`Step.lean`), so D7's
list changes only there and here.

The merger told to hold while the approval reads no hears why it last reset, in brackets, and no brackets where it
never reset (`hold_words_never_reset`, `hold_words_reset`; `holdWhy`, `Step.lean`).
-/

namespace Workflow.Witnesses.ApprovalBool

open Workflow Workflow.Witnesses.Round

/-- A review of task `a`'s own pull request in `state`. -/
def review (state : String) : Review := { appReview state 1 with id := 12 }

/-- Task `a`'s own pull request at `head` on `base`. -/
def at_head (head base : String) : PullRequest := { pull head MergeStateClean with base }

private def taskAtMerge : Task := { (default : Task) with id := "a", line, «at» := 3, state := TaskRunning }

/-- 1. A new commit that is no merge of main resets, and the testers' passes go stale with the reviewers'. -/
theorem new_work_resets :
    resetBy (.change (at_head "h2" "main") (at_head "h3" "main") true) =
      some ("a new commit that is no merge of main: a change of the task's work, a rebase or a force-push", true) := by
  decide

/-- 2. A dismissal resets; no tester's pass goes stale. -/
theorem dismissal_resets : resetBy (.review (review "dismissed")) = some ("a review was dismissed", false) := by
  decide

/-- 3. A request for changes resets; no tester's pass goes stale. -/
theorem request_for_changes_resets :
    resetBy (.review (review DecisionChangesRequested)) = some ("a request for changes", false) := by
  decide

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

/-- An approving review is no reset event. -/
theorem approval_keeps : resetBy (.review (review DecisionApproved)) = none := by
  decide

/-- A comment is no reset event. -/
theorem comment_keeps : resetBy (.review (review "commented")) = none := by
  decide

/-- The merger at a merge whose approval never read yes and never reset (`resetWhy` empty: a push before a first
approval) is told to hold with no empty brackets. -/
theorem hold_words_never_reset :
    mergeHoldWords (at_head "h2" "main") (holdWhy (at_head "h2" "main") taskAtMerge) =
      "Do not merge pull request acme/app#7 now: its approval reads no; a review that approves the head sets it " ++
        "to yes." := by
  decide

/-- The merger at a merge whose approval reset is told why, in brackets. -/
theorem hold_words_reset :
    mergeHoldWords (at_head "h2" "main")
        (holdWhy { at_head "h2" "main" with resetWhy := "a review was dismissed" } taskAtMerge) =
      "Do not merge pull request acme/app#7 now: its approval reads no (a review was dismissed); a review that " ++
        "approves the head sets it to yes." := by
  decide

/-- info: 'Workflow.Witnesses.ApprovalBool.new_work_resets' does not depend on any axioms -/
#guard_msgs in #print axioms new_work_resets

end Workflow.Witnesses.ApprovalBool
