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
- `refutes`: the old core breaks `CommentReviewsDecide`; `control`: the copy meets it.
- `control_here`: the copy leaves `a` at its review under comment reviews and moves it to its merge without them.
-/

namespace Workflow.Faults.CommentAppDecides

open Workflow Workflow.Witnesses.Round Workflow.Witnesses.ConsumeDeciding

/-- `s` with every pull request's comment-review flag set to `b`. -/
def withComments (b : Bool) (s : State) : State :=
  { s with pullRequest := { s.pullRequest with commentReviews := b },
           linked := s.linked.map fun pr => { pr with commentReviews := b } }

/-- The core before 3b21d9cd: the copy reading no comment-review flag. At a review event it steps the state with the
flag read as false, and gives the state back its flag. -/
def stepOld (s : State) (e : Event) : State × List Effect :=
  if e.kind == EventPullRequest && e.pullRequest.cause == CauseReview then
    let out := step (withComments false s) e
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
def CommentReviewsDecide (stepFn : State → Event → State × List Effect) : Prop :=
  decided stepFn true appApproval = (false, "") ∧
    decided stepFn false appApproval = (true, DecisionApproved) ∧
    decided stepFn true writer = (true, DecisionApproved)

/-- The fault fires: under comment reviews the old core lets the reviewer's own App approval decide. -/
theorem fires : decided stepOld true appApproval = (true, DecisionApproved) := by
  decide +kernel

/-- CLOSED: `CommentReviewsDecide` refuses the old core. -/
theorem refutes : ¬ CommentReviewsDecide stepOld := fun h =>
  absurd (h.1.symm.trans fires) (by decide)

/-- The control: the copy meets the table, its two controls included. -/
theorem control : CommentReviewsDecide step := by
  unfold CommentReviewsDecide
  decide +kernel

/-- The control on the same states: under comment reviews the copy leaves `a` at its review (2) after its reviewer's own
App approval; without them the approval moves `a` on to its merge (3). -/
theorem control_here :
    (step (atReview true) (reviewEvent appApproval MergeStateClean)).1.tasks.map (·.«at») = [2] ∧
      (step (atReview false) (reviewEvent appApproval MergeStateClean)).1.tasks.map (·.«at») = [3] := by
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
