import Cores.Workflow.Round
import Cores.Workflow.Witnesses.Round

/-!
# RoundEarlierRun: Legion's own review of an earlier run of the review step decides the round

`reviewOn` is the copy's, without its fence on the entry of the review App's submission (the line
`if rv.byApp && rv.entry != 0 && ran && rv.entry != entry.entry then return st`), and `step` routes each widened pull
request event through it. On the reviewer's own approval at the head, given for entry 1 while the review step's run is
entry 2, the planted step writes the decision: the round approves, and task `a` moves on to its merge; a comment at the
same head moves nothing.

- `refutes`: `StepEarlierRunDecidesNothing` refuses this step (G1; INFRA-3570 spec v109, R27, "A review of an earlier
  run").
- `control`: the copy meets it over every state and event (`step_earlier_run_decides_nothing`); `control_here` reads
  it on the same approval, which leaves task `a` at its review.
-/

namespace Workflow.Faults.RoundEarlierRun

open Workflow Workflow.Round Workflow.Witnesses.Round

/-- The copy's `reviewOn` (merged: c2101c3a, 08819779's fence on a rerun's raised entry, a9cc8390's verifying guard)
without the fence on the submission's entry. -/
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

/-- Task `a` at its review, the review step's run entry 2, GitHub's merge state of its pull request clean. -/
def state : State := at_ 2 2 MergeStateClean

/-- The reviewer's own approval at `h2`, given for entry 1. -/
def event : Event := reviewEvent (appReview DecisionApproved 1) MergeStateClean

/-- The approval is of an earlier run of the review step. -/
theorem earlier : EarlierRunReview state event := by
  unfold EarlierRunReview
  decide +kernel

/-- The fault fires: the planted step moves task `a` on to its merge on the approval, and leaves it at its review on a
comment at the same head. -/
theorem fires :
    (step state event).1.tasks.map (·.«at») = [3] ∧ (step state (commentOf event)).1.tasks.map (·.«at») = [2] := by
  decide +kernel

/-- CLOSED: `StepEarlierRunDecidesNothing` refuses the planted step. -/
theorem refutes : ¬ StepEarlierRunDecidesNothing step := fun h => by
  have e := h state event earlier
  have f := fires
  rw [e] at f
  exact absurd (f.1.symm.trans f.2) (by decide)

/-- The control: the copy's review of an earlier run decides nothing, over every state and event. -/
theorem control : StepEarlierRunDecidesNothing Workflow.step := step_earlier_run_decides_nothing

/-- The control on the same approval: the copy leaves task `a` at its review. -/
theorem control_here : (Workflow.step state event).1.tasks.map (·.«at») = [2] := by
  decide +kernel

/-- info: 'Workflow.Faults.RoundEarlierRun.earlier' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms earlier
/-- info: 'Workflow.Faults.RoundEarlierRun.fires' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms fires
/-- info: 'Workflow.Faults.RoundEarlierRun.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes
/-- info: 'Workflow.Faults.RoundEarlierRun.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control
/-- info: 'Workflow.Faults.RoundEarlierRun.control_here' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control_here

end Workflow.Faults.RoundEarlierRun
