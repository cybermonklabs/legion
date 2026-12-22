import Cores.Workflow.Witnesses.ConsumeDeciding

/-!
# ConsumeBeforeDecides: a review that decides nothing is consumed

`reviewOn` is the copy's with the order it had before only a review that decides was consumed: the line
`let st := consume st` planted back right after `if !reviewFresh pr rv then return st`, before the tests of who
decides, in place of the two consumptions after them (Legion's own review at a head the pull request has left, and a
review that decides). `step` routes each widened pull request event through it.

On `Witnesses/ConsumeDeciding.lean`'s table, each review that decides nothing (a person without write access approving,
the same requesting changes, a review the review App posted for another claim), submitted at 200 and delivered first,
marks the pull request (`seenAt` 200); the review App's approval for the reviewer, submitted at 100 and delivered after
it, then reads as stale and decides nothing: task `a` stays at its review (`fires`). The engine refused such an author
before it consumed (`workflow/review.go:1111-1127` and `:1159` at 3e5132c7), and the S3 rule sheet's W1(c) counts only
a deciding review as consumed.

- `refutes`: `LaterDeliveredDecides` refuses the planted step; the copy meets it
  (`Witnesses.ConsumeDeciding.later_delivered_decides`).
- `control`: a review that decides (a person with write access approving, submitted at 200) is consumed in the plant
  and in the copy alike, and the approval submitted at 100 delivered after it decides nothing in both.
-/

namespace Workflow.Faults.ConsumeBeforeDecides

open Workflow Workflow.Witnesses.ConsumeDeciding

/-- The copy's `reviewOn` (at c2101c3a) with every fresh review consumed before the tests of who decides. -/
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
  let st := consume st
  if rv.byApp then
    if pr.commentReviews then return st
    let reviewer := Workflow.reviewerClaim st.s t
    if reviewer == "" || rv.claim != reviewer then return st
    if rv.head != pr.head then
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

/-- The fault fires: under the plant each review that decides nothing marks the pull request with its own submission
(200 and its id), and the earlier-submitted approval delivered after it decides nothing, task `a` staying at its
review. -/
theorem fires :
    ∀ first ∈ nonDeciding,
      (afterFirst step first).pullRequest.seenAt = 200 ∧ (afterFirst step first).pullRequest.seenId = first.id ∧
        (thenApproval step first).tasks.map (·.«at») = [2] := by
  decide +kernel

/-- CLOSED: `LaterDeliveredDecides` refuses the planted step. -/
theorem refutes : ¬ LaterDeliveredDecides step := fun h => by
  have d := (h (outsider DecisionApproved 21) (by simp [nonDeciding])).2
  have f := (fires (outsider DecisionApproved 21) (by simp [nonDeciding])).2.2
  exact absurd (d.symm.trans f) (by decide)

/-- The control: a person with write access approving at 200 decides, and is consumed in the plant and in the copy
alike; the approval submitted at 100 delivered after it decides nothing in both, the reviewer's row keeping review 31
and task `a` at its review. -/
theorem control :
    (afterFirst step writer).pullRequest.seenAt = 200 ∧ (afterFirst step writer).pullRequest.seenId = 31 ∧
      (afterFirst Workflow.step writer).pullRequest.seenAt = 200 ∧
      (afterFirst Workflow.step writer).pullRequest.seenId = 31 ∧
      (rowAt (thenApproval step writer).rows "a" 2 Reviewer).decision.review = 31 ∧
      (thenApproval step writer).tasks.map (·.«at») = [2] ∧
      (rowAt (thenApproval Workflow.step writer).rows "a" 2 Reviewer).decision.review = 31 ∧
      (thenApproval Workflow.step writer).tasks.map (·.«at») = [2] := by
  decide +kernel

/-- info: 'Workflow.Faults.ConsumeBeforeDecides.fires' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms fires
/-- info: 'Workflow.Faults.ConsumeBeforeDecides.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes
/-- info: 'Workflow.Faults.ConsumeBeforeDecides.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control

end Workflow.Faults.ConsumeBeforeDecides
