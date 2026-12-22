import Cores.Workflow.Witnesses.HeldReview

/-!
# HeldReviewDropped: a review while the task stands held from its round decides nothing

`reviewOn` is the copy's with the guard it had before a hold from the round's place counted as standing there: the
line `if !roundStands t && !roundHeld t then` planted back as `if !roundStands t then`. `roundStands` is false at a hold
(`standing` is `Held`), so a decision that arrives while the task is held from its review step is dropped, unlike the
engine's (`TaskScope.reviewRoundStands`, `workflow/scope.go:158-161` at 3e5132c7, which counts that hold as standing
at the round). `roundEvent` and `step` route each widened pull request event through the planted `reviewOn`. Since
c2101c3a the copy's `reviewOn` has no branch for a review outside the round (`roundEvent` refuses such a review before
it), so the planted guard returns the consumed review with nothing decided; the rest is the copy's at c2101c3a.

On the table's case (`Witnesses/HeldReview.lean`, the engine's `hold_test.go:754-786`) the person's request for changes
at the hold records nothing, so the retry after the release finds no decision: the round is stuck undecided and task `a`
stays at its review (`fires`).

- `refutes`: `HeldReviewSettles` refuses the planted step; the copy meets it (`Witnesses.HeldReview.held_review_settles`).
- `control`: a person's review submitted more than ten seconds before the run's start (`answerSkew`) decides nothing in
  both the copy and the plant.
-/

namespace Workflow.Faults.HeldReviewDropped

open Workflow Workflow.Rows.Fixtures Workflow.Witnesses.Round Workflow.Witnesses.HeldReview

/-- The copy's `reviewOn` with the guard that reads a hold from the round's place as no round. -/
def reviewOn (st : Stepping) (ti : Nat) (rv : Review) : Stepping := Id.run do
  let t := st.s.tasks.getD ti default
  let own := st.s.pullRequest.state != "" && rv.repo == st.s.pullRequest.repo && rv.number == st.s.pullRequest.number
  let (li, linked) := linkedIndex st.s.linked rv.repo rv.number
  if !own && !linked then return st
  let place := rolePlace t Reviewer
  let (entry, ran) := entryRun st.s.runs t.id place Reviewer
  if rv.state == "dismissed" then
    if rv.id == 0 then return st
    let mut st := st
    let row := rowAt st.s.rows t.id place Reviewer
    if row.decision.review == rv.id then
      st := { st with s.rows := putRow st.s.rows { row with decision := takenBack row.decision } }
    let mut i := 0
    for other in st.s.linked do
      if other.decision.review == rv.id then
        st := { st with s.linked := st.s.linked.set i { other with decision := takenBack other.decision } }
      i := i + 1
    if own then
      st := resetOn st ti (.review rv)
    return st
  if rv.state != DecisionApproved && rv.state != DecisionChangesRequested then return st
  let pr := if own then st.s.pullRequest else st.s.linked.getD li default
  let consume := fun (st : Stepping) =>
    if own then { st with s.pullRequest := seenBy st.s.pullRequest rv }
    else { st with s.linked := st.s.linked.set li (seenBy pr rv) }
  if rv.byApp && t.wait == WaitAgent then return consume st
  if rv.byApp && rv.entry != 0 && ran && rv.entry != entry.entry then return st
  let rerunning := if t.state == TaskHeld then { t with state := TaskRunning } else t
  if rv.byApp && reviewRerun rerunning && (rv.entry == 0 || !ran || !rerunEntryRaised st.s t place entry) then
    return st
  if !rv.byApp && rv.submitted != 0 && entry.raisedAt != 0 && rv.submitted + answerSkew < entry.raisedAt then return st
  if !reviewFresh pr rv then return st
  if rv.byApp then
    if pr.commentReviews then return st
    let reviewer := Workflow.reviewerClaim st.s t
    if reviewer == "" || rv.claim != reviewer then return st
    if rv.head != pr.head then
      let st := consume st
      let why := s!"it was submitted at {rv.head}, not the head {pr.head}"
      if own then
        let row := rowAt st.s.rows t.id place Reviewer
        if row.decision.state == "" then
          return { st with s.rows := putRow st.s.rows { row with decision.refused := why } }
      else if pr.decision.state == "" then
        let cur := st.s.linked.getD li default
        return { st with s.linked := st.s.linked.set li { cur with decision.refused := why } }
      return st
  else if !rv.canWrite then return st
  let st := consume st
  if !roundStands t then
    return st
  if t.wait == WaitVerifying then return st
  let d : ReviewDecision := { (default : ReviewDecision) with
    state := rv.state, head := rv.head, body := rv.body, person := !rv.byApp, review := rv.id, entry := entry.entry,
    base := rv.base }
  let st := decideEach st t rv d own li linked entry
  let own' := own || mergesInRound pr own && d.head != "" && st.s.pullRequest.state == PullRequestOpen &&
    st.s.pullRequest.head == d.head
  if own' then return startApproval st d rv
  return st

/-- The copy's `roundEvent`, through the planted `reviewOn`. -/
def roundEvent (s : State) («at» : Core.Time) (p : PullRequestEvent) : State × List Effect := Id.run do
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
  let st := if p.cause == CauseReview then reviewOn st ti p.review else changeOn st ti p
  let by_ := if p.cause == CauseReview then (if answered then byAnswer else byOtherReview) else p.cause
  let st := if onMain t && stepsPassed t then st else roundAfter st ti by_
  return (st.s, st.effects)

/-- The copy's `step`, with each widened pull request event through the planted `roundEvent`. -/
def step (s : State) (e : Event) : State × List Effect :=
  if e.kind == EventPullRequest && e.pullRequest.cause != "" then
    let selected := taskIndex s.tasks e.pullRequest.task
    let st : Stepping := { s, effects := [], «at» := e.«at» }
    let st := if selected.2 then resetForReplacement st selected.1 else st
    let out := roundEvent st.s e.«at» e.pullRequest
    (out.1, st.effects ++ out.2)
  else Workflow.step s e

/-- The fault fires: the person's request for changes at the hold records nothing on the reviewer's row, and the retry
after the release, finding no decision, leaves task `a` at its review. -/
theorem fires :
    (rowAt (step held review).1.rows "a" 2 Reviewer).decision.state = "" ∧
      (step held review).1.tasks.map (·.state) = [TaskHeld] ∧
      (step (released (step held review).1) retry).1.tasks.map (·.«at») = [2] := by
  decide +kernel

/-- CLOSED: `HeldReviewSettles` refuses the planted step. -/
theorem refutes : ¬ HeldReviewSettles step := fun h => by
  have f := fires
  exact absurd (h.2.symm.trans f.2.2) (by decide)

/-- The control: a person's review submitted more than ten seconds before the run's start decides nothing at the hold,
in the copy and in the plant alike. -/
theorem control : Workflow.step held earlyReview = (held, []) ∧ step held earlyReview = (held, []) := by
  decide +kernel

/-- info: 'Workflow.Faults.HeldReviewDropped.fires' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms fires
/-- info: 'Workflow.Faults.HeldReviewDropped.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes
/-- info: 'Workflow.Faults.HeldReviewDropped.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control

end Workflow.Faults.HeldReviewDropped
