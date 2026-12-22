import Cores.Workflow.Faults.ApprovalBool

/-!
# LegacyCarryNewWork: a move with new work carries the pre-upgrade approval

Since S3's Go c2101c3a a forward head move at the merge, with no new work, carries a pre-upgrade approval that the
reviewer's row recorded for the head the move starts from (`carryLegacyApproval`, Go `core/workflow/approval.go:531-550`,
called at `:512-514` only where `newWork` is false); a move with new work still resets (`resetOn`, `approval.go:510`).
`ApprovalBool.lean`'s restated (2b) admits a yes with no approving review only for that carry (`LegacyCarry`, whose
move has no new work). The planted fault is a `changeOn` that carries on any head move, new work or not.

The fault runs as the whole step on a widened pull-request event (`stepChange`, through the copy of `roundEvent` with
the planted `changeOn`, `roundEventChange`); `copy_is_roundEvent` shows the unbroken copy is the copy's own
`roundEvent`.

Task `a` of `Witnesses/Round.lean` at its merge with no saved approval, the reviewer's row approving `h2`
(`Faults/ApprovalBool.legacy`); its own pull request moves to `h3` with new work.

- `fires`: the planted step leaves the approval reading yes. `refutes`: it breaks `YesOnlyByApprovingReview`.
- `control`: the copy's step meets it; `control_here`: on the same state and event the copy's approval reads no.
-/

namespace Workflow.Faults.LegacyCarryNewWork

open Workflow Workflow.ApprovalBool Workflow.Faults.ApprovalBool Workflow.Witnesses.Round

/-- The copy's `roundEvent`, its change of a pull request `chg`. -/
def roundEventChange (chg : Stepping → Nat → PullRequestEvent → Stepping) (s : State) («at» : Core.Time)
    (p : PullRequestEvent) : State × List Effect := Id.run do
  let (ti, found) := taskIndex s.tasks p.task
  if !found then return (s, [])
  let t := s.tasks.getD ti default
  if p.cause == CauseDeferredReviewExpired then
    let st := deferredReviewExpired { s, effects := [], «at» } t p.pullRequest «at»
    return (st.s, st.effects)
  if (p.cause == CauseReview || roundOnly p.cause) && !roundStands t && !roundHeld t then return (s, [])
  if standing t == Implementing && p.cause != CauseReview then
    return pullRequestEvent s «at» p
  let row := rowAt s.rows t.id (rolePlace t Reviewer) Reviewer
  let answered := p.cause == CauseReview && p.review.byApp && !s.pullRequest.commentReviews &&
    p.review.claim == Workflow.reviewerClaim s t && p.review.claim != "" && p.review.submitted != 0 &&
    (row.completed == 0 || p.review.submitted > row.completed + answerSkew)
  let st : Stepping := { s, effects := [], «at» }
  let st := if p.cause == CauseReview then reviewOn st ti p.review else chg st ti p
  let by_ := if p.cause == CauseReview then (if answered then byAnswer else byOtherReview) else p.cause
  let st := if onMain t && stepsPassed t then st else roundAfter st ti by_
  return (st.s, st.effects)

/-- The unbroken copy is the copy's own `roundEvent`. -/
theorem copy_is_roundEvent : roundEventChange changeOn = roundEvent := by
  funext s at_ p
  rfl

/-- The step with the widened pull-request event `roundEventChange chg`; every other event is the copy's. The step
reads the replacement's reset first (`resetForReplacement`, Go `approval.go:752-772` at 08819779), as
`pullRequestStep` does. -/
def stepChange (chg : Stepping → Nat → PullRequestEvent → Stepping) (s : State) (e : Event) : State × List Effect :=
  if e.kind == EventPullRequest && e.pullRequest.cause != "" then
    let selected := taskIndex s.tasks e.pullRequest.task
    let st : Stepping := { s, effects := [], «at» := e.«at» }
    let st := if selected.2 then resetForReplacement st selected.1 else st
    let out := roundEventChange chg st.s e.«at» e.pullRequest
    (out.1, st.effects ++ out.2)
  else step s e

/-- The copy's `changeOn` whose head move carries the legacy approval whether or not the move carries new work. -/
def changeOnCarriesWork (st : Stepping) (ti : Nat) (p : PullRequestEvent) : Stepping := Id.run do
  let pr := p.pullRequest
  if st.s.ownsPullRequest pr then
    let old := st.s.pullRequest
    let st := { st with s.pullRequest := { pr with approval := old.approval, resetWhy := old.resetWhy,
                                                   mergerTold := old.mergerTold, seenAt := old.seenAt,
                                                   seenId := old.seenId } }
    let st :=
      if old.head != pr.head then carryLegacyApproval st ti old.head
      else if p.newWork then resetOn st ti (.change old st.s.pullRequest true)
      else st
    return tellMerger st ti
  let (li, found) := linkedIndex st.s.linked pr.repo pr.number
  if !found then return st
  let old := st.s.linked.getD li default
  let pr := { pr with decision := old.decision, seenAt := old.seenAt, seenId := old.seenId }
  let pr := if pr.decision.state != "" && !approvalStands pr false pr.decision.head then
    { pr with decision := takenBack pr.decision } else pr
  return { st with s.linked := st.s.linked.set li pr }

/-- A reopen of task `a`'s own pull request at `h3` with new work. -/
def newWorkMove : Event :=
  NewPullRequest 300 { task := "a", pullRequest := { pull "h3" MergeStateClean with base := "main" }, tells := false,
                       cause := "reopened", newWork := true }

/-- The fault fires: the planted step carries the legacy approval over new work. -/
theorem fires :
    legacy.pullRequest.approval.yes = false ∧
      (stepChange changeOnCarriesWork legacy newWorkMove).1.pullRequest.approval.yes = true := by
  decide +kernel

/-- CLOSED: the restated (2b) refuses the planted step: the move carries new work, so it is no legacy carry. -/
theorem refutes : ¬ YesOnlyByApprovingReview (stepChange changeOnCarriesWork) := fun h => by
  rcases h _ _ fires.1 fires.2 with ⟨-, e, -⟩ | ⟨-, -, -, -, -, -, -, e, -⟩
  · exact absurd e (by decide)
  · exact absurd e (by decide)

/-- The control: the copy's step meets the restated (2b). -/
theorem control : YesOnlyByApprovingReview step := control_yes

/-- The control on the same state and event: the copy resets, and the approval reads no. -/
theorem control_here : (step legacy newWorkMove).1.pullRequest.approval.yes = false := by
  decide +kernel

/-- info: 'Workflow.Faults.LegacyCarryNewWork.fires' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms fires
/-- info: 'Workflow.Faults.LegacyCarryNewWork.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes
/-- info: 'Workflow.Faults.LegacyCarryNewWork.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control
/-- info: 'Workflow.Faults.LegacyCarryNewWork.control_here' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control_here

end Workflow.Faults.LegacyCarryNewWork
