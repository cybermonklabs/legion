import Cores.Workflow.Step

/-! The pre-write row and the join flag are loader inputs, not fields of a GitHub event. -/
namespace Workflow.Witnesses.TechnicalRead

open Workflow

private def pr : PullRequest :=
  { (default : PullRequest) with state := PullRequestOpen, repo := "acme/widgets", number := 42, head := "h2" }

private def before : State := { (default : State) with pullRequest := pr }

private def observed (cause head : String) : PullRequestEvent :=
  { (default : PullRequestEvent) with cause, pullRequest := { pr with head } }

/-- Comparing with the already-written row misses a reopen at the same head. -/
theorem reopens_from_before_row :
    readPullRequestMergeState
      { before with pullRequestBefore := ⟨"h2", "closed"⟩ } 200 (observed CauseOpened "h2") = true ∧
    readPullRequestMergeState
      { before with pullRequestBefore := ⟨"h2", "open"⟩ } 200 (observed CauseOpened "h2") = false := by
  decide +kernel

/-- Comparing with the already-written head misses a new synchronization. -/
theorem synchronizes_from_before_row :
    readPullRequestMergeState
      { before with pullRequestBefore := ⟨"h1", "open"⟩ } 200 (observed CauseSynchronized "h2") = true ∧
    readPullRequestMergeState
      { before with pullRequestBefore := ⟨"h2", "open"⟩ } 200 (observed CauseSynchronized "h2") = false := by
  decide +kernel

/-- A settled head can be newer than the head the locked row holds. -/
theorem settled_head_not_yet_recorded :
    readPullRequestMergeState
      { before with pullRequestBefore := ⟨"h2", "open"⟩ } 200 (observed CauseChecks "h3") = true := by
  decide +kernel

private def serial : Task :=
  { (default : Task) with «at» := 1, state := TaskRunning, line :=
    [{ (default : LineStep) with phase := Reviewing, role := Reviewer },
     { (default : LineStep) with phase := Testing, role := Tester }] }

/-- Only a serial review stands here. Ignoring the stored join flag makes the second case stand too. -/
theorem joined_review_lead_does_not_stand :
    roundStands serial = true ∧
    roundStands { serial with line := serial.line.set 1 { serial.line.getD 1 default with together := true } } = false := by
  decide +kernel

/-- A dismissal does not erase same-head marks, and a decision on a newer head cannot inherit them. -/
theorem merge_wait_marks_follow_the_deciding_head :
    let kept : ReviewDecision := { (default : ReviewDecision) with toldHead := "h2", toldState := "blocked",
      told := [⟨"blocked", "checks"⟩], stuck := ["undecided@h2"] }
    let same := withToldOf { (default : ReviewDecision) with head := "h2" } kept
    let newer := withToldOf { (default : ReviewDecision) with head := "h3" } kept
    same.toldHead = "h2" ∧ same.toldState = "blocked" ∧ same.told = kept.told ∧
    newer.toldHead = "" ∧ newer.toldState = "" ∧ newer.told = [] ∧ newer.stuck = kept.stuck := by
  decide +kernel

end Workflow.Witnesses.TechnicalRead
