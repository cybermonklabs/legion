import Cores.Workflow.Witnesses.Round

/-!
# The table of the approval's reset events (`resetBy`)

INFRA-3570 spec v117, R13, with the owner's answer to D7 (INFRA-3570 ask cb294037; LEGION 2026-12-19 00:52:59Z): the
approval of a task's own pull request is yes or no, and these events, and only these, set it to no when they happen:

1. a head change without a forward merge of main: a change of the task's work, a rebase, a force-push with new commits,
   or a commit of the reviewing agent (`new_work_resets`, with the testers' passes stale too), except a return to the
   exact head the approval that reads yes approved (`return_to_approved_head_keeps`; S3's Go c2101c3a,
   `core/workflow/approval.go:244-247`);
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

/-- 1. A head change without a forward merge of main resets, and the testers' passes go stale with the reviewers'
(c2101c3a's words, `core/workflow/approval.go:248`). -/
theorem new_work_resets :
    resetBy (.change (at_head "h2" "main") (at_head "h3" "main") true) =
      some ("the head changed without a forward merge of main", true) := by
  decide

/-- The old text of `new_work_resets` is false on its case: the reset no longer gives the old words (c2101c3a,
`core/workflow/approval.go:248`), so `Faults/ResetReruns.lean`'s local words moved with it. -/
theorem new_work_resets_old_false :
    resetBy (.change (at_head "h2" "main") (at_head "h3" "main") true) ≠
      some ("a new commit that is no merge of main: a change of the task's work, a rebase or a force-push", true) := by
  decide

/-- 1, its exception (c2101c3a, `core/workflow/approval.go:244-247`): new work back at the exact head the approval that
reads yes approved resets nothing; to any other head it still resets. -/
theorem return_to_approved_head_keeps :
    resetBy (.change { at_head "h3" "main" with approval := { yes := true, head := "h2" } } (at_head "h2" "main") true)
      = none ∧
    resetBy (.change { at_head "h3" "main" with approval := { yes := true, head := "h2" } } (at_head "h4" "main") true)
      = some ("the head changed without a forward merge of main", true) := by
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

/-- The old text of `hold_words_never_reset`, on the task with no line (`default`), is false: since c2101c3a `holdWhy`
names the approval only on a line with a reviewer's step (`core/workflow/approval.go:129-142`), so that task's merger is
told no approval words. -/
theorem hold_words_old_false :
    mergeHoldWords (at_head "h2" "main") (holdWhy (at_head "h2" "main") default) ≠
      "Do not merge pull request acme/app#7 now: its approval reads no; a review that approves the head sets it " ++
        "to yes." := by
  decide

/-- info: 'Workflow.Witnesses.ApprovalBool.new_work_resets' does not depend on any axioms -/
#guard_msgs in #print axioms new_work_resets
/-- info: 'Workflow.Witnesses.ApprovalBool.return_to_approved_head_keeps' does not depend on any axioms -/
#guard_msgs in #print axioms return_to_approved_head_keeps
/-- info: 'Workflow.Witnesses.ApprovalBool.new_work_resets_old_false' does not depend on any axioms -/
#guard_msgs in #print axioms new_work_resets_old_false
/--
info: 'Workflow.Witnesses.ApprovalBool.hold_words_old_false' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms hold_words_old_false

end Workflow.Witnesses.ApprovalBool
