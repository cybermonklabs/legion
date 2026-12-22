import Cores.Workflow.Witnesses.UntimedReview

/-!
# UntimedReviewEarlier: a person's untimed review is read as of an earlier run

`reviewOn` is the copy's with the person's fence before commit A: the line
`if !rv.byApp && entry.raisedAt != 0 && rv.submitted + answerSkew < entry.raisedAt then return st`, without the copy's
`rv.submitted != 0`, so a person's review with no submission time (`submitted` 0) reads as submitted at 0, before every
run's start. `step` routes each widened pull request event through it. On `Witnesses/UntimedReview.lean`'s state (task
`a` at its review, the reviewer's run raised at 50 000), a person's untimed request for changes at the head decides
nothing under the plant: the reviewer's row holds no decision. The engine counts that review as of this run
(`workflow/review.go` `earlierRound`: `review.SubmittedAt.IsZero()` answers not earlier).

- `refutes`: `UntimedPersonDecides` refuses this step.
- `copy_decides`: the copy meets it (`untimed_person_decides`).
- `control`: the same review submitted at 100, more than 10 seconds before the run's start, decides nothing under the
  plant and under the copy: the plant changes only the untimed review.
-/

namespace Workflow.Faults.UntimedReviewEarlier

open Workflow Workflow.Witnesses.UntimedReview

/-- The copy's `reviewOn` (merged: c2101c3a, 08819779's fence on a rerun's raised entry, a9cc8390's verifying guard)
with the person's fence that reads an untimed review as submitted at 0. -/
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
  if !rv.byApp && entry.raisedAt != 0 && rv.submitted + answerSkew < entry.raisedAt then return st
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

/-- The fault fires: under the plant, the person's untimed request for changes decides nothing; the reviewer's row
holds no decision. -/
theorem fires : decidedBy step (personReview 0) = "" := by
  decide +kernel

/-- CLOSED: `UntimedPersonDecides` refuses the planted step. -/
theorem refutes : ¬ UntimedPersonDecides step := fun h => by
  have f := fires
  unfold UntimedPersonDecides at h
  rw [h] at f
  exact absurd f (by decide +kernel)

/-- The copy meets it: the person's untimed request for changes decides the round. -/
theorem copy_decides : UntimedPersonDecides Workflow.step := untimed_person_decides

/-- The control: submitted at 100, more than 10 seconds before the run's start at 50 000, the same review decides
nothing under the plant and under the copy. -/
theorem control : decidedBy step (personReview 100) = "" ∧ decidedBy Workflow.step (personReview 100) = "" := by
  decide +kernel

/-- info: 'Workflow.Faults.UntimedReviewEarlier.fires' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms fires
/-- info: 'Workflow.Faults.UntimedReviewEarlier.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes
/--
info: 'Workflow.Faults.UntimedReviewEarlier.copy_decides' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms copy_decides
/-- info: 'Workflow.Faults.UntimedReviewEarlier.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control

end Workflow.Faults.UntimedReviewEarlier
