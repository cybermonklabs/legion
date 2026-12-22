import Cores.Workflow.Witnesses.Round

/-!
# ExpiryActsAsChange: the expiry of a deferred merge-state read settles the round as a new answer

The planted fault of `roundEvent` before c2101c3a, which had no case for the cause `deferred_review_expired`: the
expiry of a deferred merge-state read, which carries no new GitHub answer, went through `changeOn` and settled the
round as a change of the pull request, so a decision already recorded moved or returned the task at the expiry. Since
c2101c3a the expiry only tells the owner why a standing round is stuck, where the tree does not linger, and moves no
task (Go `core/workflow/approval.go:613-620` and `review.go:461-466` at c2101c3a).

Task `a` of `Witnesses/Round.lean` at its review (2), its own pull request `acme/app#7` open at `h2`, the reviewer's
row holding a person's request for changes at `h2`; the deferred read of its merge state expires.

- `ExpiryInert`: the event leaves the state as it was and emits nothing.
- `fires`: the old `roundEvent` returns the task to its implementation (1). `refutes`: it breaks `ExpiryInert`.
- `control`: the copy meets it; `control_here`: a read of the merge state on the same state settles the round and
  returns the task.
-/

namespace Workflow.Faults.ExpiryActsAsChange

open Workflow Workflow.Witnesses.Round

/-- The copy's `roundEvent` without the case for an expired deferred read. -/
def roundEventOld (s : State) («at» : Core.Time) (p : PullRequestEvent) : State × List Effect := Id.run do
  let (ti, found) := taskIndex s.tasks p.task
  if !found then return (s, [])
  let t := s.tasks.getD ti default
  if (p.cause == CauseReview || roundOnly p.cause) && !roundStands t && !roundHeld t then return (s, [])
  if standing t == Implementing && p.cause != CauseReview then
    return pullRequestEvent s «at» p
  let row := rowAt s.rows t.id (rolePlace t Reviewer) Reviewer
  let answered := p.cause == CauseReview && p.review.byApp && !s.pullRequest.commentReviews &&
    p.review.claim == Workflow.reviewerClaim s t && p.review.claim != "" && row.completed != 0 &&
    p.review.submitted > row.completed + answerSkew
  let st : Stepping := { s, effects := [], «at» }
  let st := if p.cause == CauseReview then reviewOn st ti p.review else changeOn st ti p
  let by_ := if p.cause == CauseReview then (if answered then byAnswer else byOtherReview) else p.cause
  let st := if onMain t && stepsPassed t then st else roundAfter st ti by_
  return (st.s, st.effects)

/-- The completion's request for changes at `h2`. -/
def rejectedH2 : ReviewDecision :=
  { (default : ReviewDecision) with state := DecisionChangesRequested, head := "h2", body := "rename the widget",
                                    entry := 1 }

/-- Task `a` at its review, the reviewer's row holding `rejectedH2`. -/
def rejectedAtReview : State :=
  { at_ 2 1 MergeStateClean with
    rows := [{ Workflow.Witnesses.Round.reviewRow rejectedH2 with completed := 200, verdict := VerdictFail }] }

/-- The expiry of the deferred merge-state read of `acme/app#7`. -/
def expiry : PullRequestEvent :=
  { task := "a", pullRequest := pull "h2" MergeStateClean, tells := false, cause := CauseDeferredReviewExpired }

/-- c2101c3a: an expiry at a round that is not stuck changes nothing. -/
def ExpiryInert (re : State → Core.Time → PullRequestEvent → State × List Effect) : Prop :=
  re rejectedAtReview 300 expiry = (rejectedAtReview, [])

/-- The fault fires: the old `roundEvent` settles the round at the expiry and returns the task. -/
theorem fires :
    (roundEventOld rejectedAtReview 300 expiry).1 ≠ rejectedAtReview ∧
      (roundEventOld rejectedAtReview 300 expiry).1.tasks.map (·.«at») = [1] := by
  decide +kernel

/-- CLOSED: `ExpiryInert` refuses the old `roundEvent`. -/
theorem refutes : ¬ ExpiryInert roundEventOld := fun h => fires.1 (congrArg Prod.fst h)

/-- The control: the copy meets `ExpiryInert`. -/
theorem control : ExpiryInert roundEvent := by
  unfold ExpiryInert
  decide +kernel

/-- The control: a read of the merge state on the same state settles the round and returns the task. -/
theorem control_here :
    (roundEvent rejectedAtReview 300 { expiry with cause := CauseMergeState }).1.tasks.map (·.«at») = [1] := by
  decide +kernel

/-- info: 'Workflow.Faults.ExpiryActsAsChange.fires' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms fires
/-- info: 'Workflow.Faults.ExpiryActsAsChange.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes
/-- info: 'Workflow.Faults.ExpiryActsAsChange.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control
/-- info: 'Workflow.Faults.ExpiryActsAsChange.control_here' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control_here

end Workflow.Faults.ExpiryActsAsChange
