import Cores.Workflow.Witnesses.RoundMembers

/-!
# SharesOutsideRound: a review shares its head with pull requests outside the round

CoreDeletions' gap 8: the copy's same-head sharing read every open pull request at the decision's head, where the
engine reads the round's members alone (`mergesInRound`; the rule sheet's W2; the engine's `decideEach`,
`workflow/review.go:1203-1207` at 3e5132c7). Two readings are planted, each the copy's function with the old reading
alone:

- `decideEachShared` is the copy's `decideEach` whose `shares` reads neither whether the reviewed pull request is in the
  round nor whether the other one is (the lines `let inRound := …` and `inRound && member &&` gone). On
  `Witnesses.RoundMembers`' issue, a person's approval of the linked draft `o/r#9` writes the reviewer's row
  (`OutsiderDecidesItself` refuses it, `refutes_outsider`), and a person's approval of the own pull request writes the
  draft's decision (`NoOutsiderDecided` refuses it, `refutes_into_draft`).
- `reviewOnShared` is the copy's `reviewOn` whose approval starts at any review at the own pull request's head (the
  line `own || d.head != "" && …`, without `mergesInRound pr own`). The person's approval of the draft `o/r#9` sets the
  own pull request's approval to yes (`DraftReviewApprovesNothing` refuses it, `refutes_approves`).

The controls: the copy keeps each rule over every input (`control_outsider`, `control_into_draft`,
`control_approves`), and on the same inputs it writes no row, leaves the draft undecided and the approval no
(`control_here`).
-/

namespace Workflow.Faults.SharesOutsideRound

open Workflow Workflow.RoundMembers Workflow.Witnesses.Round Workflow.Witnesses.RoundMembers

/-- The copy's `decideEach` with the head shared with every open pull request at it, the round's membership unread. -/
def decideEachShared (st : Stepping) (t : Task) (rv : Review) (d : ReviewDecision) (own : Bool) (li : Nat)
    (linked : Bool) (entry : Run) : Stepping := Id.run do
  let mut st := st
  let shares := fun (other : PullRequest) (_member : Bool) =>
    d.head != "" && other.state == PullRequestOpen && other.head == d.head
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

/-- The copy's `reviewOn` with the approval started at any review at the own pull request's head. -/
def reviewOnShared (st : Stepping) (ti : Nat) (rv : Review) : Stepping := Id.run do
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

/-- The stepping of the draft's issue at 300. -/
def draftIssue : Stepping := stepping (withLinked true)

/-- Its task `a`. -/
def taskA : Task := draftIssue.s.tasks.getD 0 default

/-- The facts the refutations read: `o/r#9` is a draft, and the person's approval of it is of no own pull request and
finds `o/r#9`. -/
theorem facts :
    mergesInRound (draftIssue.s.linked.getD 0 default) false = false ∧
    (draftIssue.s.pullRequest.state != "" && (personApproval "o/r" 9).repo == draftIssue.s.pullRequest.repo &&
      (personApproval "o/r" 9).number == draftIssue.s.pullRequest.number) = false ∧
    (linkedIndex draftIssue.s.linked (personApproval "o/r" 9).repo (personApproval "o/r" 9).number).2 = true ∧
    mergesInRound (draftIssue.s.linked.getD
      (linkedIndex draftIssue.s.linked (personApproval "o/r" 9).repo (personApproval "o/r" 9).number).1 default)
      false = false := by
  decide +kernel

/-- The faults fire: the planted `decideEachShared` writes the reviewer's row at the draft's approval and the draft's
decision at the own pull request's approval; the planted `reviewOnShared` sets the own pull request's approval to yes
at the draft's approval. Each changes what its rule keeps. -/
theorem fires :
    (decideEachShared draftIssue taskA (personApproval "o/r" 9) approvedBy false 0 true default).s.rows.map
        (·.decision) = [approvedBy] ∧
    (decideEachShared draftIssue taskA (personApproval "o/r" 9) approvedBy false 0 true default).s.rows ≠
      draftIssue.s.rows ∧
    (decideEachShared draftIssue taskA (personApproval "acme/app" 7) approvedBy true 0 false default).s.linked.map
        (·.decision) = [approvedBy] ∧
    (decideEachShared draftIssue taskA (personApproval "acme/app" 7) approvedBy true 0 false default).s.linked.getD 0
        default ≠ draftIssue.s.linked.getD 0 default ∧
    (reviewOnShared draftIssue 0 (personApproval "o/r" 9)).s.pullRequest.approval.yes = true ∧
    (reviewOnShared draftIssue 0 (personApproval "o/r" 9)).s.pullRequest ≠ draftIssue.s.pullRequest := by
  decide +kernel

/-- CLOSED: `OutsiderDecidesItself` refuses the planted `decideEachShared`. -/
theorem refutes_outsider : ¬ OutsiderDecidesItself decideEachShared := fun h =>
  fires.2.1 (h draftIssue taskA (personApproval "o/r" 9) approvedBy 0 default facts.1).1

/-- CLOSED: `NoOutsiderDecided` refuses the planted `decideEachShared`. -/
theorem refutes_into_draft : ¬ NoOutsiderDecided decideEachShared := fun h =>
  fires.2.2.2.1 (h draftIssue taskA (personApproval "acme/app" 7) approvedBy true 0 false default 0
    (fun hf => absurd hf (by decide)) facts.1)

/-- CLOSED: `DraftReviewApprovesNothing` refuses the planted `reviewOnShared`. -/
theorem refutes_approves : ¬ DraftReviewApprovesNothing reviewOnShared := fun h =>
  fires.2.2.2.2.2 (h draftIssue 0 (personApproval "o/r" 9) facts.2.1 facts.2.2.1 facts.2.2.2)

/-- The control: the copy keeps `OutsiderDecidesItself` over every input. -/
theorem control_outsider : OutsiderDecidesItself decideEach := decideEach_outsider

/-- The control: the copy keeps `NoOutsiderDecided` over every input. -/
theorem control_into_draft : NoOutsiderDecided decideEach := decideEach_no_outsider

/-- The control: the copy keeps `DraftReviewApprovesNothing` over every input. -/
theorem control_approves : DraftReviewApprovesNothing reviewOn := reviewOn_draft_approves_nothing

/-- The controls on the same inputs: the copy's `decideEach` writes no row at the draft's approval and leaves the draft
undecided at the own pull request's; its `reviewOn` leaves the approval no at the draft's approval. -/
theorem control_here :
    (decideEach draftIssue taskA (personApproval "o/r" 9) approvedBy false 0 true default).s.rows = [] ∧
    (decideEach draftIssue taskA (personApproval "acme/app" 7) approvedBy true 0 false default).s.linked.map
        (·.decision) = [default] ∧
    (reviewOn draftIssue 0 (personApproval "o/r" 9)).s.pullRequest.approval.yes = false := by
  decide +kernel

/-- info: 'Workflow.Faults.SharesOutsideRound.facts' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms facts
/-- info: 'Workflow.Faults.SharesOutsideRound.fires' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms fires
/-- info: 'Workflow.Faults.SharesOutsideRound.refutes_outsider' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes_outsider
/-- info: 'Workflow.Faults.SharesOutsideRound.refutes_into_draft' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes_into_draft
/-- info: 'Workflow.Faults.SharesOutsideRound.refutes_approves' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes_approves
/-- info: 'Workflow.Faults.SharesOutsideRound.control_outsider' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control_outsider
/-- info: 'Workflow.Faults.SharesOutsideRound.control_into_draft' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control_into_draft
/-- info: 'Workflow.Faults.SharesOutsideRound.control_approves' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control_approves
/-- info: 'Workflow.Faults.SharesOutsideRound.control_here' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control_here

end Workflow.Faults.SharesOutsideRound
