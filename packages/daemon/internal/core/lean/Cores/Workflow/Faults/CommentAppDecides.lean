import Cores.Workflow.Witnesses.ConsumeDeciding

/-!
# A raw App review cannot decide the round

Neither delivery mode lets a raw review write a verdict. The historical route
could let the reviewer's App write one when the comment-review flag was hidden.
The plant exercises that write; a current authorized completion is the control.
-/

namespace Workflow.Faults.CommentAppDecides

open Workflow Workflow.Witnesses.Round Workflow.Witnesses.ConsumeDeciding

/-- `s` with every pull request's comment-review flag set to `b`. -/
def withComments (b : Bool) (s : State) : State :=
  { s with pullRequest := { s.pullRequest with commentReviews := b },
           linked := s.linked.map fun pr => { pr with commentReviews := b } }

/-- The historical review route, with the flag hidden while it applies the raw review. -/
def stepOld (s : State) (e : Event) : State × List Effect :=
  if e.kind == EventPullRequest && e.pullRequest.cause == CauseReview then
    let st : Stepping := { s := withComments false s, effects := [], «at» := e.«at» }
    let ti := (taskIndex s.tasks e.pullRequest.task).1
    let out := reviewOn st ti e.pullRequest.review
    (withComments s.pullRequest.commentReviews out.s, out.effects)
  else step s e

/-- Task `a` at its review, its own pull request open at `h2`, the comment-review flag `comment`. -/
def atReview (comment : Bool) : State := withComments comment state

/-- A raw review never records a verdict, in either delivery mode. -/
def CommentReviewsDecide (stepFn : State → Event → State × List Effect) : Prop :=
  stepFn (atReview true) (reviewEvent appApproval MergeStateClean) = (atReview true, []) ∧
  stepFn (atReview false) (reviewEvent appApproval MergeStateClean) = (atReview false, []) ∧
  stepFn (atReview true) (reviewEvent writer MergeStateClean) = (atReview true, [])

private def decided (stepFn : State → Event → State × List Effect) (comment : Bool) (rv : Review) : Bool × String :=
  let out := (stepFn (atReview comment) (reviewEvent rv MergeStateClean)).1
  (out.pullRequest.approval.yes, (rowAt out.rows "a" 2 Reviewer).decision.state)

/-- The fault fires: under comment reviews the old core lets the reviewer's own App approval decide. -/
theorem fires : decided stepOld true appApproval = (true, DecisionApproved) := by
  decide +kernel

/-- CLOSED: `CommentReviewsDecide` refuses the old core. -/
theorem refutes : ¬ CommentReviewsDecide stepOld := fun h => by
  have observed := congrArg (fun out : State × List Effect => out.1.pullRequest.approval.yes) h.1
  have written := congrArg Prod.fst fires
  exact absurd (written.symm.trans observed) (by decide)

/-- The control: the copy meets the table, its two controls included. -/
theorem control : CommentReviewsDecide step := by
  unfold CommentReviewsDecide
  decide +kernel

/-- The authorized completion approves and advances in both delivery modes. -/
theorem control_here :
    let withComments := step (atReview true) (NewReport 400 approvalReport)
    let withoutComments := step (atReview false) (NewReport 400 approvalReport)
    withComments.1.tasks.map (·.«at») = [3] ∧ withoutComments.1.tasks.map (·.«at») = [3] ∧
    withComments.1.pullRequest.approval = { yes := true, head := "h2" } ∧
    withoutComments.1.pullRequest.approval = { yes := true, head := "h2" } := by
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
