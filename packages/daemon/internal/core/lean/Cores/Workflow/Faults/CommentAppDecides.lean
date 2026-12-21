import Cores.Workflow.Witnesses.ConsumeDeciding

/-!
# CommentAppDecides: under comment reviews a review of the review App decides

The planted fault of the core before CoreDeletions-2's 3b21d9cd (Go `reviewOn` and `roundEvent`,
`core/workflow/approval.go` at c4ff4dda): the core read no `review_on_github: comment` flag, so the reviewer's own
review App review decided its round. Main's #9843 kept that rule in the engine (`DecidesRound`, `RefusesRound`), which S3
deletes; since 3b21d9cd the core holds it (`PullRequest.commentReviews`): no review of the review App decides, the
reviewer's own included, and the reviewer's verdict at its completion decides the round (`reviewOn`,
`approval.go:563-567` at 20f9ea3c; `roundEvent`'s answer check, `:738`). The old core is the copy with the flag read as
false, the only places that read it being `reviewOn`, `roundEvent` and the round's words.

The table is Go's `TestUnderCommentReviewsNoReviewOfTheAppDecides` (`comment_reviews_test.go` at 3b21d9cd) on task `a` at
its review (`Witnesses/ConsumeDeciding.lean`'s state): the reviewer's own App approval of `h2` for entry 1, and a writer's
approval of `h2`.

- `CommentReviewsDecide`: under comment reviews the reviewer's own App approval sets no approval and no decision on the
  reviewer's row; the control without comment reviews approves; a writer's approval under comment reviews decides.
- `fires`: the old core lets the reviewer's own App approval decide under comment reviews.
- `refutes`: the old writer violates webhook inertness; `control`: the historical writer with the flag respected
  meets the historical table. `control_here` checks full current webhook inertness and advancement from a completion.
-/

namespace Workflow.Faults.CommentAppDecides

open Workflow Workflow.Witnesses.Round Workflow.Witnesses.ConsumeDeciding

/-- `s` with every pull request's comment-review flag set to `b`. -/
def withComments (b : Bool) (s : State) : State :=
  { s with pullRequest := { s.pullRequest with commentReviews := b },
           linked := s.linked.map fun pr => { pr with commentReviews := b } }

/-- The historical writer with the comment-review flag ignored. -/
def stepOld (s : State) (e : Event) : State × List Effect :=
  if e.kind == EventPullRequest && e.pullRequest.cause == CauseReview then
    let out := githubWrites (withComments false s) e
    (withComments s.pullRequest.commentReviews out.1, out.2)
  else step s e

/-- Task `a` at its review, its own pull request open at `h2`, the comment-review flag `comment`. -/
def atReview (comment : Bool) : State := withComments comment state

/-- What `stepFn` leaves of the approval and of the reviewer's row at `atReview comment` after the review event of `rv`:
whether the approval reads yes, and the state of the decision on the reviewer's row. -/
def decided (stepFn : State → Event → State × List Effect) (comment : Bool) (rv : Review) : Bool × String :=
  let out := (stepFn (atReview comment) (reviewEvent rv MergeStateClean)).1
  (out.pullRequest.approval.yes, (rowAt out.rows "a" 2 Reviewer).decision.state)

/-- Go `TestUnderCommentReviewsNoReviewOfTheAppDecides`: under comment reviews the reviewer's own App approval sets no
approval and no decision; without them the same approval approves; under them a writer's approval decides. -/
def HistoricalCommentReviewsDecide (stepFn : State → Event → State × List Effect) : Prop :=
  decided stepFn true appApproval = (false, "") ∧
    decided stepFn false appApproval = (true, DecisionApproved) ∧
    decided stepFn true writer = (true, DecisionApproved)

/-- The fault fires: under comment reviews the old core lets the reviewer's own App approval decide. -/
theorem fires : decided stepOld true appApproval = (true, DecisionApproved) := by
  decide +kernel

/-- Neither kind of GitHub review may write workflow state or emit effects, regardless of the flag. -/
def CommentReviewsDecide (stepFn : State → Event → State × List Effect) : Prop :=
  stepFn (atReview true) (reviewEvent appApproval MergeStateClean) = (atReview true, []) ∧
    stepFn (atReview false) (reviewEvent appApproval MergeStateClean) = (atReview false, []) ∧
    stepFn (atReview true) (reviewEvent writer MergeStateClean) = (atReview true, []) ∧
    stepFn (atReview false) (reviewEvent writer MergeStateClean) = (atReview false, [])

theorem refutes : ¬ CommentReviewsDecide stepOld := by
  intro h
  have hn : stepOld (atReview true) (reviewEvent appApproval MergeStateClean) ≠ (atReview true, []) := by
    decide +kernel
  exact hn h.1

/-- The historical writer meets the old table when it respects the flag. -/
theorem historical_control : HistoricalCommentReviewsDecide githubWrites := by
  unfold HistoricalCommentReviewsDecide
  decide +kernel

theorem control : CommentReviewsDecide step := by
  unfold CommentReviewsDecide
  decide +kernel

/-- Both flag modes ignore the webhook; the authorized pass completes both reviews. -/
theorem control_here :
    let hook := reviewEvent appApproval MergeStateClean
    let done := NewReport 300 (completion VerdictPass)
    step (atReview true) hook = (atReview true, []) ∧
      step (atReview false) hook = (atReview false, []) ∧
      (step (atReview true) done).1.tasks.map (·.«at») = [3] ∧
      (step (atReview false) done).1.tasks.map (·.«at») = [3] := by
  decide +kernel

/-- info: 'Workflow.Faults.CommentAppDecides.fires' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms fires
/-- info: 'Workflow.Faults.CommentAppDecides.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes
/-- info: 'Workflow.Faults.CommentAppDecides.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control
/-- info: 'Workflow.Faults.CommentAppDecides.control_here' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control_here

end Workflow.Faults.CommentAppDecides
