import Cores.Workflow.Witnesses.Round

/-!
# A review while the task stands held from its review step, and the release that settles it

The engine's test `hold_test.go:754-786` ("the review that requests changes comes while the root is held, and the todo
settles it"): a request for changes given while the root is held from reviewing is recorded on the reviewer's row, the
root stays held and nothing returns; the release runs the root again at its place and settles the round on that
decision, so the root returns to implementing. The engine counts a hold from reviewing as standing at its round
(`TaskScope.reviewRoundStands`, `workflow/scope.go:158-161` at 3e5132c7; the review's guard,
`workflow/review.go:1170-1181`); the copy reads that hold as `roundHeld`.

Issue `LEG-7` (`Witnesses/Round.lean`): task `a` on implement (1), review (2), merge (3), its own pull request
`acme/app#7` open at `h2`. Here `a` is held at its review step (`TaskHeld`, place 2: the loader reads a held task as
`TaskHeld` at its place, `line.state`, `corerun/workflowcore/line.go:191-210`), the reviewer's run of entry 1 raised at
50000, and the reviewer's row completed at `h2` with no decision.

- (a) `held_review_recorded`: a person with write access requests changes at `h2`, submitted at 60000, after the run's
  start. The reviewer's row holds the decision; `a` is still held at its review, and the step emits nothing.
  `held_own_review_recorded`: Legion's own request for changes, the review App's for the reviewer's claim and entry 1 at
  `h2`, is recorded the same way.
- (b) `release_settles`: the state (a) leaves, with `a` running at its review place as the loader reads it after the
  engine's `releaseTask` (`workflow/scope.go:1225-1238` on `origin/infra-3570/s3-review-round`), and the retry the
  engine hands the core (`roundChanged(…, byRetry)`, `workflow/engine_retry.go:502-503` there): a `pull_request` event of
  `a`'s own pull request whose cause is `byRetry`, "the operator's retry of the reviewer" (`workflow/review.go:1093-1095`
  there). The round settles on the recorded request for changes, and `a` returns to implementing.
- Control (`early_review_decides_nothing`): at the same hold, a person's request for changes submitted more than ten
  seconds before the run's start (`answerSkew`) is of an earlier run: the step changes nothing, and the release's retry
  settles no decision: the round is stuck undecided and `a` stays at its review.

`HeldReviewSettles` is (a) then (b) as a property of a step; the copy meets it (`held_review_settles`), and
`Faults/HeldReviewDropped.lean` plants the guard before this change, which refuses it.
-/

namespace Workflow.Witnesses.HeldReview

open Workflow Workflow.Rows.Fixtures Workflow.Witnesses.Round

/-- The reviewer's run of entry 1, its entry raised at 50000. -/
def reviewerRun : Run := { run "a" 2 Reviewer 1 with raisedAt := 50000 }

/-- The reviewer's row at place 2, completed at `h2` at 55000, with no decision. -/
def completedRow : Row := { reviewRow default with completed := 55000 }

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

/-- (a): the person's request for changes at the hold is recorded on the reviewer's row; `a` is still held at its
review, and the step emits nothing. -/
theorem held_review_recorded :
    let out := step held review
    (rowAt out.1.rows "a" 2 Reviewer).decision.state = DecisionChangesRequested ∧
      (rowAt out.1.rows "a" 2 Reviewer).decision.person = true ∧
      out.1.tasks.map (·.state) = [TaskHeld] ∧ out.1.tasks.map (·.«at») = [2] ∧ out.2 = [] := by
  decide +kernel

/-- (a) for Legion's own request for changes at the hold: recorded on the reviewer's row as Legion's, `a` still held at
its review, and nothing emitted. -/
theorem held_own_review_recorded :
    let out := step held ownReview
    (rowAt out.1.rows "a" 2 Reviewer).decision.state = DecisionChangesRequested ∧
      (rowAt out.1.rows "a" 2 Reviewer).decision.person = false ∧
      out.1.tasks.map (·.state) = [TaskHeld] ∧ out.1.tasks.map (·.«at») = [2] ∧ out.2 = [] := by
  decide +kernel

/-- (b): after the release, the retry settles the round on the decision (a) recorded: `a` returns to implementing. -/
theorem release_settles :
    let out := step (released (step held review).1) retry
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

/-- A step meets the table's case: a person's request for changes given while `a` is held from its review is recorded,
and the retry after the release settles it, returning `a` to its implementation. -/
def HeldReviewSettles (stepFn : State → Event → State × List Effect) : Prop :=
  (rowAt (stepFn held review).1.rows "a" 2 Reviewer).decision.state = DecisionChangesRequested ∧
    (stepFn (released (stepFn held review).1) retry).1.tasks.map (·.«at») = [1]

/-- The copy meets `HeldReviewSettles`. -/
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
