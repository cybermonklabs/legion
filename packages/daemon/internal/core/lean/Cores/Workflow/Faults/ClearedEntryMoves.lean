import Cores.Workflow.Witnesses.ClearedEntryReview

/-!
# ClearedEntryMoves: Legion's own review of a cleared entry moves the reviewed commit

`decideEach` is the copy's with the guard it had before it read `Run.given`: the line
`if own && rv.byApp && rv.entry != 0 && rv.entry == entry.entry && entry.given then` planted back as
`if own && rv.byApp && rv.entry != 0 && rv.entry == entry.entry then`. `reviewOn`, `roundEvent` and `step` are the
copy's (at c2101c3a), through it. After the store's generation clear the reviewer's run keeps entry 1 with its entry's
task emptied (`record/store_generation.go:385-388` at 3e5132c7), so under the plant a review from before the
re-admission that names entry 1 moves the reviewed commit, where the deleted engine kept it (`reviewedCommitStays`,
`workflow/review.go:1262-1265` at 3e5132c7; R27: "A review of another run moves nothing").

On `Witnesses/ClearedEntryReview.lean`'s state, Legion's own approval of entry 1 at `h2` moves the reviewer's commit to
`h2` under the plant (`fires`).

- `refutes`: `ReviewMovesOnlyGiven` refuses the planted step; the copy meets it
  (`Witnesses.ClearedEntryReview.review_moves_only_given`).
- `control`: where the entry stands with its task given (entry 1 given, and entry 2 after the promotion), the plant and
  the copy answer the review alike: the plant changes only a review of a cleared entry.
-/

namespace Workflow.Faults.ClearedEntryMoves

open Workflow Workflow.Rows.Fixtures Workflow.Witnesses.Round Workflow.Witnesses.ClearedEntryReview

/-- The copy's `decideEach` with the guard that does not read `given`. -/
def decideEach (st : Stepping) (t : Task) (rv : Review) (d : ReviewDecision) (own : Bool) (li : Nat) (linked : Bool)
    (entry : Run) : Stepping := Id.run do
  let mut st := st
  let inRound := own || linked && mergesInRound (st.s.linked.getD li default) false
  let shares := fun (other : PullRequest) (member : Bool) =>
    inRound && member && d.head != "" && other.state == PullRequestOpen && other.head == d.head
  if own || shares st.s.pullRequest true then
    let place := rolePlace t Reviewer
    let row := rowAt st.s.rows t.id place Reviewer
    let mut row := { row with decision := { d with toldHead := row.decision.toldHead, toldState := row.decision.toldState,
                                                   told := row.decision.told, stuck := row.decision.stuck } }
    if own && rv.byApp && rv.entry != 0 && rv.entry == entry.entry then
      row := { row with reviewedHead := rv.head,
                        reviews := put row.reviews { claim := rv.claim, head := rv.head, entry := rv.entry }
                          fun x y => compare x.claim y.claim }
    st := { st with s.rows := putRow st.s.rows row }
  let mut i := 0
  for other in st.s.linked do
    if linked && i == li || shares other (mergesInRound other false) then
      let od := other.decision
      st := { st with s.linked := st.s.linked.set i { other with decision := { d with toldHead := od.toldHead,
                                                                                      toldState := od.toldState,
                                                                                      told := od.told, stuck := od.stuck } } }
    i := i + 1
  return st

/-- The copy's `reviewOn`, through the planted `decideEach`. -/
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

/-- The fault fires: under the plant, Legion's own approval of the cleared entry 1 moves the reviewer's commit to `h2`
and records its review read. -/
theorem fires :
    (reviewerRow step cleared (ownApproval 1)).reviewedHead = "h2" ∧
      (reviewerRow step cleared (ownApproval 1)).reviews = [readAt 1] := by
  decide +kernel

/-- CLOSED: `ReviewMovesOnlyGiven` refuses the planted step. -/
theorem refutes : ¬ ReviewMovesOnlyGiven step := fun h => by
  have f := fires
  exact absurd (h.1.symm.trans f.1) (by decide)

/-- The control: where the entry stands with its task given, entry 1 given and entry 2 after the promotion, the plant
answers Legion's own approval as the copy does. -/
theorem control :
    step givenHere (ownApproval 1) = Workflow.step givenHere (ownApproval 1) ∧
      step promoted (ownApproval 2) = Workflow.step promoted (ownApproval 2) := by
  decide +kernel

/-- info: 'Workflow.Faults.ClearedEntryMoves.fires' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms fires
/-- info: 'Workflow.Faults.ClearedEntryMoves.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes
/-- info: 'Workflow.Faults.ClearedEntryMoves.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control

end Workflow.Faults.ClearedEntryMoves
