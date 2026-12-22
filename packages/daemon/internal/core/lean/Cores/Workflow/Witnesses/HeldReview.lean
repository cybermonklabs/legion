import Cores.Workflow.Witnesses.Round

/-!
# GitHub reviews do not affect a held review, and a completion after release can return the task

Task `a` is held at its review place with no decision. Neither a person's request for changes nor the review
App's can change the state or emit an effect. Retrying after release cannot settle a decision from GitHub.
The reviewer can return the task after release by completing its current entry with a changes verdict at `h2`.
-/

namespace Workflow.Witnesses.HeldReview

open Workflow Workflow.Rows.Fixtures Workflow.Witnesses.Round

/-- The reviewer's run of entry 1, its entry raised at 50000. -/
def reviewerRun : Run := { run "a" 2 Reviewer 1 with raisedAt := 50000 }

/-- The reviewer's row at place 2, completed at `h2` at 55000, with no decision. -/
def completedRow : Row := { Round.reviewRow default with completed := 55000 }

/-- Task `a` held from its review step (`TaskHeld` at place 2), its reviewer completed, its own pull request open at
`h2` with GitHub's merge state clean. -/
def held : State :=
  { issue [{ task "a" line 2 with state := TaskHeld }] [run "a" 1 Implementer 1, reviewerRun] with
    pullRequest := pull "h2" MergeStateClean, rows := [completedRow] }

/-- A person's request for changes of `acme/app#7` at `h2`, from an account with write access, submitted at
`submitted`. -/
def personReview (submitted : Core.Time) : Review :=
  { (default : Review) with repo := "acme/app", number := 7, id := 12, state := DecisionChangesRequested, head := "h2",
                            canWrite := true, submitted, body := "the tests fail" }

/-- The review event of `rv` on task `a`'s own pull request, at 70000. -/
def reviewOf (rv : Review) : Event :=
  NewPullRequest 70000 { task := "a", pullRequest := pull "h2" MergeStateClean, tells := false, cause := CauseReview,
                         review := rv }

/-- (a): the person's request for changes, submitted at 60000, after the reviewer's run started. -/
def review : Event := reviewOf (personReview 60000)

/-- Legion's own request for changes: the review App's for the reviewer's claim and entry 1, at `h2`, at 60000. -/
def ownReview : Event := reviewOf { appReview DecisionChangesRequested 1 with submitted := 60000 }

/-- The control: the person's request for changes submitted at 39000, more than ten seconds (`answerSkew`) before the
reviewer's run started at 50000. -/
def earlyReview : Event := reviewOf (personReview 39000)

/-- The engine's summary of the operator's retry of a reviewer's step (`byRetry`, `workflow/review.go:1093-1095` on
`origin/infra-3570/s3-review-round`). -/
def byRetry : String := "the operator's retry of the reviewer"

/-- (b): the retry the engine hands the core after the release: a `pull_request` event of `a`'s own pull request, its
cause `byRetry`, at 80000. -/
def retry : Event :=
  NewPullRequest 80000 { task := "a", pullRequest := pull "h2" MergeStateClean, tells := false, cause := byRetry }

/-- `s` as the loader reads it after the engine's `releaseTask`: task `a` running again at its place. -/
def released (s : State) : State :=
  { s with tasks := s.tasks.map fun t => if t.id == "a" then { t with state := TaskRunning } else t }

/-- The task `a` is held from its round's place, and its round does not stand while it is held. -/
theorem held_from_round :
    roundHeld (held.tasks.getD 0 default) = true ∧ roundStands (held.tasks.getD 0 default) = false := by
  decide +kernel

/-- A person's request for changes is inert while `a` is held. -/
theorem held_review_recorded : step held review = (held, []) := by
  decide +kernel

/-- A review from the App is inert while `a` is held. -/
theorem held_own_review_recorded : step held ownReview = (held, []) := by
  decide +kernel

/-- The reviewer's authorized request for changes of the current entry. -/
def completionAfterRelease : Event :=
  NewReport 80000 { completion VerdictFail with returnTo := 1, body := "the tests fail" }

/-- After release, an authorized completion records the request for changes and returns `a` to implementing. -/
theorem release_settles :
    let out := step (released held) completionAfterRelease
    let row := rowAt out.1.rows "a" 2 Reviewer
    (row.decision.state, row.decision.entry, row.decision.head, row.decision.body, row.decision.person) =
        (DecisionChangesRequested, 1, "h2", "the tests fail", false) ∧
      out.1.tasks.map (·.«at») = [1] ∧ out.1.tasks.map (·.state) = [TaskRunning] ∧
      standing (out.1.tasks.getD 0 default) = Implementing := by
  decide +kernel

/-- The control: at the same hold, a person's review submitted more than ten seconds before the run's start decides
nothing, and the release's retry, with no decision recorded, leaves `a` at its review. -/
theorem early_review_decides_nothing :
    step held earlyReview = (held, []) ∧
      (step (released held) retry).1.tasks.map (·.«at») = [2] ∧
      (rowAt (step (released held) retry).1.rows "a" 2 Reviewer).decision.state = "" := by
  decide +kernel

/-- No webhook, and no retry based on it after release, can settle the held review. -/
def HeldReviewSettles (stepFn : State → Event → State × List Effect) : Prop :=
  stepFn held review = (held, []) ∧ stepFn held ownReview = (held, []) ∧
    (stepFn (released (stepFn held review).1) retry).1.tasks.map (·.«at») = [2] ∧
    (stepFn (released (stepFn held ownReview).1) retry).1.tasks.map (·.«at») = [2]

theorem held_review_settles : HeldReviewSettles step := by
  unfold HeldReviewSettles
  decide +kernel

/-- info: 'Workflow.Witnesses.HeldReview.held_from_round' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms held_from_round
/-- info: 'Workflow.Witnesses.HeldReview.held_review_recorded' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms held_review_recorded
/-- info: 'Workflow.Witnesses.HeldReview.held_own_review_recorded' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms held_own_review_recorded
/-- info: 'Workflow.Witnesses.HeldReview.release_settles' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms release_settles
/-- info: 'Workflow.Witnesses.HeldReview.early_review_decides_nothing' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms early_review_decides_nothing
/-- info: 'Workflow.Witnesses.HeldReview.held_review_settles' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms held_review_settles

end Workflow.Witnesses.HeldReview
