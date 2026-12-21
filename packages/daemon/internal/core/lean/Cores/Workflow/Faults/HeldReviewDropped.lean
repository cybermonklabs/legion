import Cores.Workflow.Witnesses.HeldReview

/-!
# HeldReviewDropped: a review while the task stands held from its round decides nothing

`reviewOn` is the copy's with the guard it had before a hold from the round's place counted as standing there: the
line `if !roundStands t && !roundHeld t then` planted back as `if !roundStands t then`. `roundStands` is false at a hold
(`standing` is `Held`), so a decision that arrives while the task is held from its review step is dropped, unlike the
engine's (`TaskScope.reviewRoundStands`, `workflow/scope.go:158-161` at 3e5132c7, which counts that hold as standing
at the round). `roundEvent` and `step` route each widened pull request event through the planted `reviewOn`.

The historical dropped-review plant did not write the held task's row. That alone is no longer wrong:
today no webhook may write it. The registered refutation therefore uses the former writer, which does
write the held task's row. The early-review control still distinguishes accepted historical reviews from
reviews of an earlier run.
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
  let own' := own || mergesInRound pr own && d.head != "" && st.s.pullRequest.state == PullRequestOpen &&
    st.s.pullRequest.head == d.head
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

/-- In the historical dropped-review plant, the webhook records nothing. -/
theorem historical_dropped :
    (rowAt (step held review).1.rows "a" 2 Reviewer).decision.state = "" ∧
      (step held review).1.tasks.map (·.state) = [TaskHeld] ∧
      (step (released (step held review).1) retry).1.tasks.map (·.«at») = [2] := by
  decide +kernel

/-- The former writer changes the held state, even though no webhook may write a verdict. -/
theorem fires : githubWrites held review ≠ (held, []) := by
  decide +kernel

theorem refutes : ¬ HeldReviewSettles githubWrites := fun h => fires h.1

/-- The early webhook leaves the held task unchanged under both historical routes and current execution. -/
theorem control :
    githubWrites held earlyReview = (held, []) ∧ step held earlyReview = (held, []) ∧
      Workflow.step held earlyReview = (held, []) := by
  decide +kernel

/-- info: 'Workflow.Faults.HeldReviewDropped.fires' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms fires
/-- info: 'Workflow.Faults.HeldReviewDropped.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes
/-- info: 'Workflow.Faults.HeldReviewDropped.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control

end Workflow.Faults.HeldReviewDropped
