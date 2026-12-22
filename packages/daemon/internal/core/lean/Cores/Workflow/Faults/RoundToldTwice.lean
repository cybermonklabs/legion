import Cores.Workflow.Round
import Cores.Workflow.Witnesses.Round

/-!
# RoundToldTwice: a stuck round tells the owner again at each fact

`stuckRound` is the copy's without its check of the told mark (the line
`if !answered && d.stuck.contains word then return st`), which is the rule before N2 for every cause but the merge
state, and `settleRound` reaches it. On an undecided round already told for its head and cause (`undecided@h2` on the
reviewer's row), settled at a review that is not the reviewer's answer, the planted settle tells the owner a second
review-stuck notice.

- `refutes`: `SettleTellsOnce` refuses this settle (G3; INFRA-3570 spec v109, R27, "A stuck round": "Legion tells the
  owner once for each head and cause"; N2).
- `control`: the copy meets it (`settleRound_tells_once`); `control_here` reads it on the same round, where the copy adds
  no effect.
-/

namespace Workflow.Faults.RoundToldTwice

open Workflow Workflow.Round Workflow.Witnesses.Round

/-- The copy's `stuckRound` without the check of the told mark. -/
def stuckRound (st : Stepping) (t : Task) (row : Row) (r : Round) (by_ : String) : Stepping := Id.run do
  let mut st := st
  let answered := by_ == byAnswer
  let mut stuck := st.s.pullRequest
  let mut has := st.s.pullRequest.state != ""
  if r.other > 0 then
    stuck := st.s.linked.getD (r.other - 1) default
    has := true
  if r.cause == .stuckUndecided && has && !answered then
    if row.decision.deferred != default then
      if deferredFor row stuck then
        return st
      st := { st with s.rows := putRow st.s.rows (withoutDeferred row) }
    if reviewedConflictingHead row stuck && owedMergeForward st.s stuck Reviewing then
      return st
  let word := stuckWord r
  let row := rowAt st.s.rows row.task row.place row.role
  let d := if r.other > 0 then (st.s.linked.getD (r.other - 1) default).decision else row.decision
  let d := if d.stuck.contains word then d else { d with stuck := d.stuck ++ [word] }
  if r.other > 0 then
    let linked := st.s.linked
    st := { st with s.linked := linked.set (r.other - 1) { linked.getD (r.other - 1) default with decision := d } }
  else
    st := { st with s.rows := putRow st.s.rows { row with decision := d } }
  let mut topic := ""
  let reviewer := Workflow.reviewerClaim st.s t
  if reviewer != "" && isIssueKey st.s.issue then
    topic := roleTopicPrefix ++ reviewer
  st := (emit st { (default : Effect) with
    kind := EffectNotice
    notice := { (default : Notice) with
      to := st.s.owner, kind := NoticeReviewStuck, task := t.id, place := t.«at», summary := by_,
      why := r.reason, topic } }).2
  return st

/-- The copy's `tellStuck` (c2101c3a), through the planted `stuckRound`. -/
def tellStuck (st : Stepping) (t : Task) (row : Row) (r : Round) (by_ : String) : Stepping :=
  if r.cause == .stuckMergeState then tellStuckMergeState st t row r by_ else stuckRound st t row r by_

/-- The copy's `settleRound`, through the planted `stuckRound` (`tellStuck`); the rest as at c2101c3a. -/
def settleRound (st : Stepping) (ti : Nat) (row : Row) (by_ : String) («at» : Core.Time) (carried : Handoff)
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
    st := returnWork st ti 0 carried r.body ended worked
    return if by_ != byCompletion && heldInput st.s ti then waitVerifying st ti else st
  else if r.outcome == .roundApproved then
    if reviewRerun t then
      return rerunPassed st ti (rolePlace t Reviewer) worked
    let (approves, st') := approveAttestation st t row
    st := st'
    if !approves then
      return roundOpens st ti by_
    return moveOnWithApproval st ti carried ended worked row.decision.head st.s.pullRequest.number
  else if r.outcome == .roundStuck then
    return roundOpens (tellStuck st t row r by_) ti by_
  return roundOpens st ti by_

/-- The reviewer's decision: none, the round already told undecided at `h2`. -/
def told : ReviewDecision := { (default : ReviewDecision) with stuck := ["undecided@h2"] }

/-- Task `a` at its review, the reviewer completed at `h2` with no decision, told undecided at `h2`. -/
def state : Stepping := stepping (withRow (at_ 2 1 MergeStateClean) told)

def row : Row := reviewRow told

/-- The round of `state` on `row`. -/
def round : Round := reviewRound state.s (state.s.tasks.getD 0 default) row 300

/-- The fault fires: the round is undecided at `h2` and told so on the row, and the planted settle tells the owner a
review-stuck notice again. -/
theorem fires :
    round.outcome = .roundStuck ∧ round.cause = .stuckUndecided ∧ row.decision.stuck.contains (stuckWord round) = true ∧
    (if round.other > 0 then (state.s.linked.getD (round.other - 1) default).decision.stuck
     else (rowAt state.s.rows row.task row.place row.role).decision.stuck).contains (stuckWord round) = true ∧
    ((settleRound state 0 row byOtherReview 300 default default default).effects.drop state.effects.length).any
      (fun f => f.kind == EffectNotice) = true := by
  decide +kernel

/-- CLOSED: `SettleTellsOnce` refuses a settle that tells a told round again. -/
theorem refutes : ¬ SettleTellsOnce settleRound := fun h => by
  obtain ⟨h1, h2, h3, h4, h5⟩ := fires
  obtain ⟨f, hf, hk⟩ := List.any_eq_true.mp h5
  exact h state 0 row byOtherReview 300 default default default h1
    (fun hc => absurd (h2.symm.trans hc : StuckCause.stuckUndecided = .stuckMergeState) (by decide))
    (by decide) h3 h4 f hf (by simpa using hk)

theorem control : SettleTellsOnce Workflow.settleRound := settleRound_tells_once

/-- The control on the same round: the copy adds no effect. -/
theorem control_here : (Workflow.settleRound state 0 row byOtherReview 300 default default default).effects = [] := by
  decide +kernel

/-- info: 'Workflow.Faults.RoundToldTwice.fires' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms fires
/-- info: 'Workflow.Faults.RoundToldTwice.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes
/-- info: 'Workflow.Faults.RoundToldTwice.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control
/-- info: 'Workflow.Faults.RoundToldTwice.control_here' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control_here

end Workflow.Faults.RoundToldTwice
