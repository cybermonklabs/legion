import Cores.Workflow.Witnesses.Round

/-!
# ExpiryKeepsWait: the expiry of the wait for GitHub's merge state leaves that wait in place

The planted fault of `roundEvent`'s expiry branch and `tellDeferredReviewExpired` before S3's Go 08819779 (bdb21e18,
"(B)"; Go `deferredReviewExpired`, `core/workflow/review.go:461-480`, and `roundEvent`, `approval.go:718-722` at
08819779; the expiry sequences of `step_techread_test.go`): the expiry of the wait for a merge-state answer told the owner
why a standing round was stuck and left the reviewer's row holding the wait, so the round still read as deferred and
told nobody (`stuckRound` waits on a deferral the row holds), and an expiry of a wait the row no longer held, or held at
another head, was read as the wait's own. Since 08819779 the expiry ends the wait the row holds on the event's pull
request (`deferredFor`, `withoutDeferred`), wherever the task stands, and only then tells the owner where the round
stands stuck; an expiry of a wait the row does not hold decides nothing, and a lingering tree leaves the wait pending.

Task `a` of `Witnesses/Round.lean` at its review (2), its own pull request `acme/app#7` open at `h2`, the reviewer's row
completed at `h2` with no decision and holding the wait for GitHub's merge state of `h2`; the wait expires.

- `ExpiryEndsWait`: the expiry leaves the reviewer's row holding no wait.
- `fires`: the old `roundEvent` leaves the row holding the wait. `refutes`: it breaks `ExpiryEndsWait`.
- `control`: the copy meets it. `control_here`: the copy's expiry of a wait the row holds at another head, or in a
  lingering tree, changes nothing and emits nothing.
-/

namespace Workflow.Faults.ExpiryKeepsWait

open Workflow Workflow.Witnesses.Round

/-- The copy's `tellDeferredReviewExpired` before 08819779 (Go `core/workflow/review.go:461-466` at c2101c3a): the
expiry tells the owner why the round is stuck, where it is, and moves no task. -/
def tellDeferredReviewExpiredOld (st : Stepping) (t : Task) (row : Row) («at» : Core.Time) : Stepping :=
  let r := reviewRound st.s t row «at»
  if r.outcome == .roundStuck then tellStuck st t row r byDeferredReviewExpired else st

/-- The copy's `roundEvent` before 08819779: the expiry tells a standing round where the tree does not linger, and keeps
the wait. -/
def roundEventOld (s : State) («at» : Core.Time) (p : PullRequestEvent) : State × List Effect := Id.run do
  let (ti, found) := taskIndex s.tasks p.task
  if !found then return (s, [])
  let t := s.tasks.getD ti default
  if p.cause == CauseDeferredReviewExpired then
    if !s.lingers && roundStands t then
      let st := tellDeferredReviewExpiredOld { s, effects := [], «at» } t
        (rowAt s.rows t.id (rolePlace t Reviewer) Reviewer) «at»
      return (st.s, st.effects)
    return (s, [])
  if (p.cause == CauseReview || roundOnly p.cause) && !roundStands t && !roundHeld t then return (s, [])
  if standing t == Implementing && p.cause != CauseReview then
    return pullRequestEvent s «at» p
  let row := rowAt s.rows t.id (rolePlace t Reviewer) Reviewer
  let answered := p.cause == CauseReview && p.review.byApp && !s.pullRequest.commentReviews &&
    p.review.claim == Workflow.reviewerClaim s t && p.review.claim != "" && p.review.submitted != 0 &&
    (row.completed == 0 || p.review.submitted > row.completed + answerSkew)
  let st : Stepping := { s, effects := [], «at» }
  let st := if p.cause == CauseReview then reviewOn st ti p.review else changeOn st ti p
  let by_ := if p.cause == CauseReview then (if answered then byAnswer else byOtherReview) else p.cause
  let st := if onMain t && stepsPassed t then st else roundAfter st ti by_
  return (st.s, st.effects)

/-- The wait for GitHub's merge state of `acme/app#7` at `head`, of the reviewer's completion `rec`. -/
def waitAt (head : String) : DeferredStuck := { repo := "acme/app", number := 7, head, record := "rec", version := 0 }

/-- Task `a` at its review, the reviewer's row completed at `h2` with no decision, holding the wait at `head`. -/
def waiting (head : String) : State :=
  withRow (at_ 2 1 MergeStateClean) { (default : ReviewDecision) with deferred := waitAt head }

/-- The expiry of the wait for GitHub's merge state of `acme/app#7` at `h2`. -/
def expiry : PullRequestEvent :=
  { task := "a", pullRequest := pull "h2" MergeStateClean, tells := false, cause := CauseDeferredReviewExpired }

/-- 08819779: the expiry of the wait the reviewer's row holds ends it. -/
def ExpiryEndsWait (re : State → Core.Time → PullRequestEvent → State × List Effect) : Prop :=
  (re (waiting "h2") 300 expiry).1.rows.map (·.decision.deferred) = [default]

/-- The fault fires: the old `roundEvent` leaves the reviewer's row holding the wait. -/
theorem fires : (roundEventOld (waiting "h2") 300 expiry).1.rows.map (·.decision.deferred) = [waitAt "h2"] := by
  decide +kernel

/-- CLOSED: `ExpiryEndsWait` refuses the old `roundEvent`. -/
theorem refutes : ¬ ExpiryEndsWait roundEventOld := fun h => absurd (h.symm.trans fires) (by decide +kernel)

/-- The control: the copy meets `ExpiryEndsWait`. -/
theorem control : ExpiryEndsWait roundEvent := by
  unfold ExpiryEndsWait
  decide +kernel

/-- The control on the same event: an expiry of a wait the row holds at another head (`h1`), or in a lingering tree,
changes nothing and emits nothing. -/
theorem control_here :
    roundEvent (waiting "h1") 300 expiry = (waiting "h1", []) ∧
      roundEvent { waiting "h2" with lingers := true } 300 expiry = ({ waiting "h2" with lingers := true }, []) := by
  decide +kernel

/-- info: 'Workflow.Faults.ExpiryKeepsWait.fires' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms fires
/-- info: 'Workflow.Faults.ExpiryKeepsWait.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes
/-- info: 'Workflow.Faults.ExpiryKeepsWait.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control
/-- info: 'Workflow.Faults.ExpiryKeepsWait.control_here' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control_here

end Workflow.Faults.ExpiryKeepsWait
