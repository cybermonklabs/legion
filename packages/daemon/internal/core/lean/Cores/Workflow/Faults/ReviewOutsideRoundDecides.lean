import Cores.Workflow.Witnesses.Round

/-!
# ReviewOutsideRoundDecides: a review where no round stands changes the record

The planted fault of `roundEvent`'s gate before c2101c3a (at 896d456b `RoundOnly(p.Cause) && !roundStands(t) &&
!roundHeld(t)`): a review event reached `reviewOn` wherever the task stood, so a request for changes at the merge, with
no round standing or held, still wrote a decision, consumed the review and reset the approval (the copy's deleted
branch then returned the task from its merge). Since c2101c3a a review, like a change only the round reads, changes
nothing unless a round stands or is held from its place (Go `core/workflow/approval.go:621-623` at c2101c3a;
`TestARequestForChangesAtTheMergeWithoutARoundChangesNothing`).

Task `a` of `Witnesses/Round.lean` at its merge (3), the approval of its own pull request `acme/app#7` reading yes at
`h2`; a person with write access requests changes there.

- `ReviewOutsideRoundInert`: the event leaves the state as it was and emits nothing.
- `fires`: the old gate lets the review reset the approval. `refutes`: it breaks `ReviewOutsideRoundInert`.
- `control`: the copy meets it; `control_here`: the same review while the round stands at the review step resets the
  approval.
-/

namespace Workflow.Faults.ReviewOutsideRoundDecides

open Workflow Workflow.Witnesses.Round

/-- The copy's `roundEvent` with the gate before c2101c3a: only a change the round alone reads stops outside a round. -/
def roundEventOld (s : State) («at» : Core.Time) (p : PullRequestEvent) : State × List Effect := Id.run do
  let (ti, found) := taskIndex s.tasks p.task
  if !found then return (s, [])
  let t := s.tasks.getD ti default
  if p.cause == CauseDeferredReviewExpired then
    if !s.lingers && roundStands t then
      let st := tellDeferredReviewExpired { s, effects := [], «at» } t
        (rowAt s.rows t.id (rolePlace t Reviewer) Reviewer) «at»
      return (st.s, st.effects)
    return (s, [])
  if roundOnly p.cause && !roundStands t && !roundHeld t then return (s, [])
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

/-- Task `a`'s own pull request open at `h2`, approved at `h2`. -/
def approvedPull : PullRequest := { pull "h2" MergeStateClean with approval := { yes := true, head := "h2" } }

/-- Task `a` at its merge with `approvedPull`. -/
def approvedAtMerge : State := { at_ 3 1 MergeStateClean with pullRequest := approvedPull }

/-- A person with write access requests changes on `acme/app#7` at `h2`. -/
def writerChanges : Review :=
  { (default : Review) with repo := "acme/app", number := 7, id := 21, state := DecisionChangesRequested, head := "h2",
                            canWrite := true, submitted := 100, body := "fix it" }

/-- The review event of `writerChanges` on task `a`. -/
def requestChanges : PullRequestEvent :=
  { task := "a", pullRequest := pull "h2" MergeStateClean, tells := false, cause := CauseReview, review := writerChanges }

/-- c2101c3a: a review where no round stands or is held changes nothing. -/
def ReviewOutsideRoundInert (re : State → Core.Time → PullRequestEvent → State × List Effect) : Prop :=
  re approvedAtMerge 300 requestChanges = (approvedAtMerge, [])

/-- The fault fires: the old gate lets the review change the state, resetting the approval. -/
theorem fires :
    (roundEventOld approvedAtMerge 300 requestChanges).1 ≠ approvedAtMerge ∧
      (roundEventOld approvedAtMerge 300 requestChanges).1.pullRequest.approval.yes = false := by
  decide +kernel

/-- CLOSED: `ReviewOutsideRoundInert` refuses the old gate. -/
theorem refutes : ¬ ReviewOutsideRoundInert roundEventOld := fun h => fires.1 (congrArg Prod.fst h)

/-- The control: the copy meets `ReviewOutsideRoundInert`. -/
theorem control : ReviewOutsideRoundInert roundEvent := by
  unfold ReviewOutsideRoundInert
  decide +kernel

/-- A raw review is inert even at a standing round (`core/workflow/approval.go:533–535`).
An authorized completion still returns the task. -/
theorem control_here :
    let s := { at_ 2 1 MergeStateClean with pullRequest := approvedPull }
    roundEvent s 300 requestChanges = (s, []) ∧
      (step s (NewReport 400 (completion VerdictFail))).1.tasks.map (·.«at») = [1] := by
  decide +kernel

/-- info: 'Workflow.Faults.ReviewOutsideRoundDecides.fires' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms fires
/--
info: 'Workflow.Faults.ReviewOutsideRoundDecides.refutes' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms refutes
/--
info: 'Workflow.Faults.ReviewOutsideRoundDecides.control' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms control
/--
info: 'Workflow.Faults.ReviewOutsideRoundDecides.control_here' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms control_here

end Workflow.Faults.ReviewOutsideRoundDecides
