import Cores.Workflow.ClarifyFailure
import Cores.Workflow.Witnesses.Round

/-!
# OnMainOutsideMoves: a rejection of work on main moves the task on at any fact, and the completion asks a clarification

The planted fault of `settleRound` and `tellRejection` before CoreDeletions-2's 8594292a (Go `review.go` at fa84a527,
`settleRound` and `tellRejection`): a request for changes on work that is on main passed the step at every fact the
round settled at, a review or the round's re-ask at a pull-request fact included, and the reviewer was told by a role
message whatever the fact, the engine's clarification of a rejection that names no failed input included at the
reviewer's completion. Main's engine applied no such rejection outside the completion (2b8147d7
`workflow/attestation.go:541-575`), and main's core tells no clarification at the completion (2b8147d7
`core/workflow/review.go:518-552`); Go at ee7c1f79 (`review.go:411-420`, `:749-767`) does both.

- `fires_moves`: task `a` at its review (2), its own pull request merged to main, its reviewer asking for changes; at a
  review that is not the reviewer's answer (`byOtherReview`) the old settle moves `a` on to its merge (3).
- `refutes_moves`: the old settle breaks `MergedRejectionRules.OnMainOutsideStays`.
- `control_moves`: the copy meets it (`settleRound_onMain_outside_stays`); `control_moves_here`: on the same rejection the
  copy leaves `a` at its review, and at the reviewer's completion it still moves `a` on (N4).
- `fires_clarify`: on `ClarifyFailure`'s integration task `c`, a request for changes naming no failed input, at the
  reviewer's completion the old tell writes the clarification's told record.
- `refutes_clarify`: the old tell breaks `MergedRejectionRules.CompletionAsksNoClarification`.
- `control_clarify`: the copy meets it (`tellRejection_completion_asks_no_clarification`); `control_clarify_here`: on
  the same rejection the copy tells nothing at the completion, and at a review prompts the reviewer (`EffectTell`).
-/

namespace Workflow.Faults.OnMainOutsideMoves

open Workflow Workflow.MergedRejectionRules Workflow.Witnesses.Round

/-- The copy's `tellClarification` before 8594292a: the clarification by a role message. -/
def tellClarificationOld (st : Stepping) (t : Task) (row : Row) (inputs : List String) : Stepping := Id.run do
  let told := clarificationTold st.s t row
  if st.s.told.contains told then
    return st
  let mut st := { st with s.told := putTold st.s.told told }
  let reviewer := Workflow.reviewerClaim st.s t
  if reviewer != "" && isIssueKey st.s.issue then
    st := (emit st { (default : Effect) with
      kind := EffectRoleMessage
      message := { «to» := reviewer, role := Reviewer, body := clarificationWords t.id row.decision.head inputs } }).2
  return st

/-- The copy's `tellRejection` before 8594292a: it reads no fact, and tells every kind by a role message, the
clarification included. -/
def tellRejectionOld (st : Stepping) (t : Task) (row : Row) (other : Nat) (_by : String) : Stepping :=
  match rejectionTell st.s t row other with
  | some (kind, failed) =>
    if kind == ToldFailureClarification then tellClarificationOld st t row failed
    else
      tellReviewerOnce st t row other kind false fun pull head =>
        if kind == ToldLinkedUndecided then linkedUndecidedWords pull head t.id else failureOnMainWords pull head t.id failed
  | none => st

/-- The copy's `settleRound` before 8594292a: on work on main the run passes at every fact; the rest as at c2101c3a. -/
def settleRoundOld (st : Stepping) (ti : Nat) (row : Row) (by_ : String) («at» : Core.Time) (carried : Handoff)
    (ended : Notice) (worked : StepRecord) : Stepping := Id.run do
  let mut st := st
  let t := st.s.tasks.getD ti default
  let r := reviewRound st.s t row «at»
  if r.outcome == .roundRejected then
    if onMain t then
      let told := tellRejectionOld st t row r.other by_
      if reviewRerun t then
        return rerunPassed told ti (rolePlace t Reviewer) worked
      return moveOn told ti carried ended worked
    let (returns, st') := rejectedAttestation st t row
    st := st'
    if !returns then
      return roundOpens (tellRejectionOld st t row r.other by_) ti by_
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

/-- The reviewer's request for changes at `h2`. -/
def askChanges : ReviewDecision :=
  { (default : ReviewDecision) with state := DecisionChangesRequested, head := "h2", body := "fix the build" }

/-- Task `a` at its review (2), its own pull request merged to main, its reviewer asking for changes. -/
def onMainReview : Stepping := stepping (mergedAtReview askChanges)

def askRow : Row := reviewRow askChanges

/-- The old settle fires: the round of `a` rejects work that is on main, and at a review the old settle moves `a` on
from its review (2) to its merge (3). -/
theorem fires_moves :
    (reviewRound onMainReview.s (onMainReview.s.tasks.getD 0 default) askRow 300).outcome = .roundRejected ∧
    onMain (onMainReview.s.tasks.getD 0 default) = true ∧ onMainReview.s.tasks.map (·.«at») = [2] ∧
    (settleRoundOld onMainReview 0 askRow byOtherReview 300 default default default).s.tasks.map (·.«at») = [3] := by
  decide +kernel

/-- CLOSED: `OnMainOutsideStays` refuses the old settle. -/
theorem refutes_moves : ¬ OnMainOutsideStays settleRoundOld := fun h => by
  obtain ⟨h1, h2, h3, h4⟩ := fires_moves
  have e := h onMainReview 0 askRow byOtherReview 300 default default default (by decide) h1 h2
  rw [e, h3] at h4
  exact absurd h4 (by decide)

/-- The control: the copy moves no task outside the completion on a rejection of work on main. -/
theorem control_moves : OnMainOutsideStays settleRound := settleRound_onMain_outside_stays

/-- The control on the same rejection: at a review the copy leaves `a` at its review; at the reviewer's completion it
moves `a` on to its merge, its step passed (N4). -/
theorem control_moves_here :
    (settleRound onMainReview 0 askRow byOtherReview 300 default default default).s.tasks.map (·.«at») = [2] ∧
    (settleRound onMainReview 0 askRow byCompletion 300 default default default).s.tasks.map (·.«at») = [3] := by
  decide +kernel

open Workflow.ClarifyFailure.Witness in
/-- The old tell fires: on the rejection of `c` that names no failed input, at the reviewer's completion, it writes the
clarification's told record, which the state did not hold. -/
theorem fires_clarify :
    unnamed.s.told = [] ∧
    (tellRejectionOld unnamed cTask rejected 0 byCompletion).s.told =
      [{ kind := ToldFailureClarification, key := "L-7:3:c:1:1:c1" }] := by
  decide +kernel

open Workflow.ClarifyFailure.Witness in
/-- CLOSED: `CompletionAsksNoClarification` refuses the old tell. -/
theorem refutes_clarify : ¬ CompletionAsksNoClarification tellRejectionOld := fun h => by
  obtain ⟨h1, h2⟩ := fires_clarify
  have hm := h unnamed cTask rejected 0 { kind := ToldFailureClarification, key := "L-7:3:c:1:1:c1" }
    (by rw [h2]; exact List.mem_singleton_self _) rfl
  rw [h1] at hm
  exact absurd hm List.not_mem_nil

/-- The control: the copy's tell asks no clarification at the completion. -/
theorem control_clarify : CompletionAsksNoClarification tellRejection := tellRejection_completion_asks_no_clarification

open Workflow.ClarifyFailure.Witness in
/-- The control on the same rejection: at the completion the copy tells nothing; at a review it prompts the reviewer
`v` (`EffectTell`) and writes the told record. -/
theorem control_clarify_here :
    (tellRejection unnamed cTask rejected 0 byCompletion).s.told = [] ∧
    (tellRejection unnamed cTask rejected 0 byCompletion).effects = [] ∧
    (tellRejection unnamed cTask rejected 0 byOtherReview).effects.map (·.kind) = [EffectTell] ∧
    (tellRejection unnamed cTask rejected 0 byOtherReview).s.told =
      [{ kind := ToldFailureClarification, key := "L-7:3:c:1:1:c1" }] := by
  decide +kernel

/-- info: 'Workflow.Faults.OnMainOutsideMoves.fires_moves' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms fires_moves
/-- info: 'Workflow.Faults.OnMainOutsideMoves.refutes_moves' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes_moves
/-- info: 'Workflow.Faults.OnMainOutsideMoves.control_moves' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control_moves
/--
info: 'Workflow.Faults.OnMainOutsideMoves.control_moves_here' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms control_moves_here
/-- info: 'Workflow.Faults.OnMainOutsideMoves.fires_clarify' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms fires_clarify
/-- info: 'Workflow.Faults.OnMainOutsideMoves.refutes_clarify' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes_clarify
/-- info: 'Workflow.Faults.OnMainOutsideMoves.control_clarify' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control_clarify
/--
info: 'Workflow.Faults.OnMainOutsideMoves.control_clarify_here' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms control_clarify_here

end Workflow.Faults.OnMainOutsideMoves
