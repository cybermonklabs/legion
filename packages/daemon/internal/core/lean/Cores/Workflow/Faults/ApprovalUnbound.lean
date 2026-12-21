import Cores.Workflow.Witnesses.Round

/-!
# ApprovalUnbound: a move on from an approved round binds no approval

The planted fault of `settleRound`'s approved arm before c2101c3a (at 896d456b `st.moveOn(ti, carried, ended,
worked)`): the core named no approval when it moved a task on from an approved round; the loader's `saveTasks` bound
the issue's slot to whatever head the reviewer's row held, from no pull request the run named. Since c2101c3a the core
binds the approval itself, after the merge's gate let the task move (`moveOnWithApproval`, Go
`core/workflow/step.go:332-359`, called at `review.go:443` at c2101c3a): an `EffectBindApproval` naming the task, the
decision's head, the review run's entry and the task's own pull request (`TestReviewBindsApprovalOnlyWhenTheGateLetsItMove`).

Task `a` of `Witnesses/Round.lean` at its review (2), its own pull request `acme/app#7` open at `h2`, the reviewer's
row approving `h2`, the reviewer's run of entry 1; the round settles at the reviewer's completion.

- `BindsApproval`: the settle emits the binding `{a, h2, 1, 7}`, before the run's end.
- `fires`: the old `settleRound` binds nothing. `refutes`: it breaks `BindsApproval`.
- `control`: the copy meets it; `control_here`: a rejected round binds nothing.
-/

namespace Workflow.Faults.ApprovalUnbound

open Workflow Workflow.Witnesses.Round

/-- The copy's `settleRound` with the approved arm before c2101c3a: it moves on and binds nothing. -/
def settleRoundOld (st : Stepping) (ti : Nat) (row : Row) (by_ : String) («at» : Core.Time) (carried : Handoff)
    (ended : Notice) (worked : StepRecord) : Stepping := Id.run do
  let mut st := st
  let t := st.s.tasks.getD ti default
  let r := reviewRound st.s t row «at»
  if r.outcome == .roundRejected then
    if onMain t then
      let told := tellRejection st t row r.other by_
      if by_ != byCompletion then
        return told
      if reviewRerun t then
        return rerunPassed told ti (rolePlace t Reviewer) worked
      return moveOn told ti carried ended worked
    let (returns, st') := rejectedAttestation st t row
    st := st'
    if !returns then
      return roundOpens (tellRejection st t row r.other by_) ti by_
    if reviewRerun t then
      st := clearReruns st ti
    let carried := if row.commit == "" && row.record == "" then (default : Handoff) else carried
    return returnWork st ti 0 carried r.body ended worked
  else if r.outcome == .roundApproved then
    if reviewRerun t then
      return rerunPassed st ti (rolePlace t Reviewer) worked
    let (approves, st') := approveAttestation st t row
    st := st'
    if !approves then
      return roundOpens st ti by_
    return moveOn st ti carried ended worked
  else if r.outcome == .roundStuck then
    return roundOpens (tellStuck st t row r by_) ti by_
  return roundOpens st ti by_

/-- A decision of `state` at `h2`, by the reviewer. -/
def decided (state : String) : ReviewDecision := { (default : ReviewDecision) with state, head := "h2" }

/-- Task `a` at its review, the reviewer's row holding `decided state`. -/
def atReview (state : String) : Stepping := stepping (withRow (at_ 2 1 MergeStateClean) (decided state))

/-- The reviewer's run of entry 1 that the move ends. -/
def worked : StepRecord := { (default : StepRecord) with task := "a", place := 2, role := Reviewer,
                                                          claim := reviewerClaim, entry := 1 }

/-- The approvals the settle of `st` binds. -/
def binds (st : Stepping) : List ApprovalBinding :=
  (st.effects.filter (·.kind == EffectBindApproval)).map (·.bind)

/-- c2101c3a: a move on from an approved round binds that approval to the task's own pull request and the run's entry,
before the run ends. -/
def BindsApproval (sr : Stepping → Nat → Row → String → Core.Time → Handoff → Notice → StepRecord → Stepping) : Prop :=
  binds (sr (atReview DecisionApproved) 0 (reviewRow (decided DecisionApproved)) byCompletion 300 default default worked)
      = [{ task := "a", head := "h2", entry := 1, pullRequest := 7 }] ∧
    ((sr (atReview DecisionApproved) 0 (reviewRow (decided DecisionApproved)) byCompletion 300 default default
      worked).effects.map (·.kind)).getLast? = some EffectEndStep

/-- The fault fires: the old `settleRound` binds nothing. -/
theorem fires :
    binds (settleRoundOld (atReview DecisionApproved) 0 (reviewRow (decided DecisionApproved)) byCompletion 300 default
      default worked) = [] := by
  decide +kernel

/-- CLOSED: `BindsApproval` refuses the old `settleRound`. -/
theorem refutes : ¬ BindsApproval settleRoundOld := fun h => by
  have := h.1
  rw [fires] at this
  exact List.noConfusion this

/-- The control: the copy meets `BindsApproval`. -/
theorem control : BindsApproval settleRound := by
  unfold BindsApproval
  decide +kernel

/-- The control: a rejected round binds nothing. -/
theorem control_here :
    binds (settleRound (atReview DecisionChangesRequested) 0 (reviewRow (decided DecisionChangesRequested)) byCompletion
      300 default default worked) = [] := by
  decide +kernel

/-- info: 'Workflow.Faults.ApprovalUnbound.fires' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms fires
/-- info: 'Workflow.Faults.ApprovalUnbound.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes
/-- info: 'Workflow.Faults.ApprovalUnbound.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control
/-- info: 'Workflow.Faults.ApprovalUnbound.control_here' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control_here

end Workflow.Faults.ApprovalUnbound
