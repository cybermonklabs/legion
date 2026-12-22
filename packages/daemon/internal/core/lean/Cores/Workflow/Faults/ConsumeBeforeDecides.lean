import Cores.Workflow.Witnesses.ConsumeDeciding

/-!
# ConsumeBeforeDecides: a review that decides nothing is consumed

The historical plant consumes a fresh raw review before checking whether its author can decide.
An outsider's first delivery writes submission time 200 and its review ID. The live core leaves
those fields unchanged and waits for the authorized reviewer's completion.

`fires` exercises that write; `refutes` rejects the sequence before it reaches the completion.
`control` contrasts the historical authorized human review with the live inert raw event.
-/

namespace Workflow.Faults.ConsumeBeforeDecides

open Workflow Workflow.Witnesses.ConsumeDeciding

/-- The copy's `reviewOn` with every fresh review consumed before the tests of who decides. -/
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
  if !roundStands t && !roundHeld t then
    if own && rv.state == DecisionChangesRequested && st.s.pullRequest.approval.yes then
      if standing t != Merging then
        return resetOn st ti (.review rv)
      if onMain t then
        return tellRejection (startApproval st default rv) t (rowAt st.s.rows t.id place Reviewer) 0 byOtherReview
      let st := startApproval st default rv
      let (merger, _) := entryRun st.s.runs t.id t.«at» Merger
      let st := clearReruns st ti
      return returnWork st ti 0 default rv.body default
        { (default : StepRecord) with task := t.id, place := t.«at», role := Merger, claim := merger.claim,
                                      entry := merger.entry }
    return st
  let d : ReviewDecision := { (default : ReviewDecision) with
    state := rv.state, head := rv.head, body := rv.body, person := !rv.byApp, review := rv.id, entry := entry.entry,
    base := rv.base }
  let st := decideEach st t rv d own li linked entry
  let own' := own || d.head != "" && st.s.pullRequest.state == PullRequestOpen && st.s.pullRequest.head == d.head
  if own' then return startApproval st d rv
  return st

/-- The copy's `roundEvent`, through the planted `reviewOn`. -/
def roundEvent (s : State) («at» : Core.Time) (p : PullRequestEvent) : State × List Effect := Id.run do
  let (ti, found) := taskIndex s.tasks p.task
  if !found then return (s, [])
  let t := s.tasks.getD ti default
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

/-- The copy's `step`, with each widened pull request event through the planted `roundEvent`. -/
def step (s : State) (e : Event) : State × List Effect :=
  if e.kind == EventPullRequest && e.pullRequest.cause != "" then roundEvent s e.«at» e.pullRequest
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
  have hRaw := (h (outsider DecisionApproved 21) (by simp [nonDeciding])).1
  have mark := congrArg (fun out : State × List Effect => out.1.pullRequest.seenAt) hRaw
  have f := (fires (outsider DecisionApproved 21) (by simp [nonDeciding])).1
  exact absurd (f.symm.trans mark) (by decide +kernel)

/-- The historical engine consumed the later human review; the live core ignores both raw deliveries. -/
theorem control :
    (afterFirst step writer).pullRequest.seenAt = 200 ∧ (afterFirst step writer).pullRequest.seenId = 31 ∧
      ConsumesNothing Workflow.step writer ∧
      (rowAt (thenApproval step writer).rows "a" 2 Reviewer).decision.review = 31 ∧
      (thenApproval step writer).tasks.map (·.«at») = [2] ∧
      Workflow.step state (Workflow.Witnesses.Round.reviewEvent appApproval MergeStateClean) = (state, []) := by
  unfold ConsumesNothing
  repeat' apply And.intro
  all_goals decide +kernel

/-- info: 'Workflow.Faults.ConsumeBeforeDecides.fires' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms fires
/-- info: 'Workflow.Faults.ConsumeBeforeDecides.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes
/-- info: 'Workflow.Faults.ConsumeBeforeDecides.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control

end Workflow.Faults.ConsumeBeforeDecides
