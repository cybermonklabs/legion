import Cores.Workflow.Round
import Cores.Workflow.Witnesses.Round

/-!
# RoundEndedWaits: a wait at the merge, or on GitHub, with no time limit

Two planted faults of G4 (INFRA-6532 R7, "Every wait has a time limit"):

- `endApproval` ends the approval and owes nothing (#9524's B3): it drops the rerun of the first stale step
  (`oweRerun`). The task waits at its merge for a step nobody starts. `EndedApprovalOwesRerun` refuses it
  (`refutes_owes`; R13: "That step runs again at the new head while the task stays at its merge").
- `openRound` emits the round effect with no work limit where the round waits on GitHub: the round's wait has no due
  time. `WaitingRoundHasLimit` refuses the settle that reaches it (`refutes_limit`; R7's row "a review round waits on
  GitHub's merge state", 30 minutes, LEGION 2026-12-18 07:39Z).

Each `control` is the copy's theorem; each `control_*_here` reads the copy on the same state.
-/

namespace Workflow.Faults.RoundEndedWaits

open Workflow Workflow.Round Workflow.Witnesses.Round

/-- The copy's `endApproval`, owing no rerun of a stale step. -/
def endApproval (st : Stepping) (ti : Nat) (why : String) (stale : List Int64) : Stepping := Id.run do
  let a := st.s.pullRequest.approval
  if a.head == "" || a.state == ApprovalEnded then return st
  let st := mootComparison st Core.NoLongerWanted
  let st := { st with s.pullRequest.approval := { st.s.pullRequest.approval with state := ApprovalEnded, why } }
  let t := st.s.tasks.getD ti default
  let st := { st with s.tasks := putTask st.s.tasks ti { t with reruns := joinReruns t stale } }
  return tellMerger st ti

/-- The copy's `openRound`, its round effect naming no work limit. -/
def openRound (st : Stepping) (ti : Nat) (worked : StepRecord) : Stepping :=
  if roundDue st ti then (emit st (roundEffect (st.s.tasks.getD ti default) worked)).2 else st

def roundOpens (st : Stepping) (ti : Nat) (by_ : String) (worked : StepRecord) : Stepping :=
  if by_ == byCompletion then openRound st ti worked else st

/-- The copy's `settleRound`, through the planted `roundOpens`. -/
def settleRound (st : Stepping) (ti : Nat) (row : Row) (by_ : String) («at» : Core.Time) (carried : Handoff)
    (ended : Notice) (worked : StepRecord) : Stepping := Id.run do
  let mut st := st
  let t := st.s.tasks.getD ti default
  let r := reviewRound st.s t row «at»
  if r.outcome == .roundRejected then
    if onMain t then
      let told := tellRejection st t row r.other
      if reviewRerun t then
        return rerunPassed told ti (rolePlace t Reviewer) worked
      return moveOn told ti carried ended worked
    let (returns, st') := rejectedAttestation st t row
    st := st'
    if !returns then
      return roundOpens (tellRejection st t row r.other) ti by_ worked
    if reviewRerun t then
      st := clearReruns st ti
    return returnWork st ti 0 carried r.body ended worked
  else if r.outcome == .roundApproved then
    if reviewRerun t then
      return rerunPassed st ti (rolePlace t Reviewer) worked
    let (approves, st') := approveAttestation st t row
    st := st'
    if !approves then
      return roundOpens st ti by_ worked
    return moveOn st ti carried ended worked
  else if r.outcome == .roundStuck then
    if r.cause == .stuckMergeState then
      return roundOpens (tellStuckMergeState st t row r by_) ti by_ worked
    return roundOpens (stuckRound st t row r by_) ti by_ worked
  return roundOpens st ti by_ worked

/-- Task `a` at its merge, the approval of `h1` standing at `h1`. -/
def atMergeApproved : Stepping := stepping (atMerge (approval "h1" "" "h1"))

/-- An owed start or held start of task `a`'s step at place 2, among `effects`. -/
def OwesReview (effects : List Effect) : Prop :=
  ∃ f ∈ effects, (f.kind = EffectOweTask ∨ f.kind = EffectAwaitAgent) ∧ f.owe.task = "a" ∧ f.owe.place = 2

instance (effects : List Effect) : Decidable (OwesReview effects) := by unfold OwesReview; infer_instance

/-- The fault fires: the approval ends on a dismissal with the review step at place 2 stale, and the planted
`endApproval` owes no start of it. -/
theorem fires_owes :
    0 < atMergeApproved.s.tasks.length ∧ standing (atMergeApproved.s.tasks.getD 0 default) = Merging ∧
    (atMergeApproved.s.tasks.getD 0 default).reruns = [] ∧ atMergeApproved.s.pullRequest.approval.head ≠ "" ∧
    atMergeApproved.s.pullRequest.approval.state ≠ ApprovalEnded ∧
    (joinReruns (atMergeApproved.s.tasks.getD 0 default) [2]).head? = some 2 ∧
    (stepAt (atMergeApproved.s.tasks.getD 0 default) 2).2 = true ∧
    (stepAt (atMergeApproved.s.tasks.getD 0 default) 2).1.phase ≠ Merging ∧
    (atMergeApproved.s.tasks.getD 0 default).id = "a" ∧
    ¬ OwesReview (endApproval atMergeApproved 0 "the approving review was dismissed" [2]).effects := by
  decide +kernel

/-- CLOSED: `EndedApprovalOwesRerun` refuses an ended approval that owes no rerun. -/
theorem refutes_owes : ¬ EndedApprovalOwesRerun endApproval := fun h => by
  obtain ⟨h1, h2, h3, h4, h5, h6, h7, h8, h9, h10⟩ := fires_owes
  have e := h atMergeApproved 0 "the approving review was dismissed" [2] 2 h1 h2 h3 h4 h5 h6 h7 h8
  rw [h9] at e
  exact h10 e

theorem control_owes : EndedApprovalOwesRerun Workflow.endApproval := endApproval_owes_rerun

/-- The control on the same state: the copy owes the start of the review step at place 2. -/
theorem control_owes_here :
    OwesReview (Workflow.endApproval atMergeApproved 0 "the approving review was dismissed" [2]).effects := by
  decide +kernel

/-- The reviewer's approval at `h2`. -/
def approved : ReviewDecision := { (default : ReviewDecision) with state := DecisionApproved, head := "h2" }

/-- Task `a` at its review, the reviewer completed and approved `h2`, GitHub's merge state of it not read yet. -/
def waiting : Stepping := stepping (withRow (at_ 2 1 "") approved)

def row : Row := reviewRow approved

/-- A round effect with R7's limit of a round that waits on GitHub, among `effects`. -/
def Bounded (effects : List Effect) : Prop :=
  ∃ f ∈ effects, f.kind = EffectRound ∧ f.«open».workLimit = Core.ReviewWaitBound

instance (effects : List Effect) : Decidable (Bounded effects) := by unfold Bounded; infer_instance

/-- A round effect that names no limit of R7's, among `effects`. -/
def Unbounded (effects : List Effect) : Prop :=
  ∃ f ∈ effects, f.kind = EffectRound ∧ f.«open».workLimit ≠ Core.ReviewWaitBound

instance (effects : List Effect) : Decidable (Unbounded effects) := by unfold Unbounded; infer_instance

/-- What the planted settle leaves at the reviewer's completion. -/
def settled : Stepping := settleRound waiting 0 row byCompletion 300 default default default

/-- The fault fires: the round is open, it waits on GitHub after the settle, and the planted settle emits its round
effect with no work limit. -/
theorem fires_limit :
    (reviewRound waiting.s (waiting.s.tasks.getD 0 default) row 300).outcome = .roundOpen ∧
    roundWaits settled.s (settled.s.tasks.getD 0 default) = true ∧
    Unbounded (settled.effects.drop waiting.effects.length) := by
  decide +kernel

/-- CLOSED: `WaitingRoundHasLimit` refuses a round effect with no limit where the round waits on GitHub. -/
theorem refutes_limit : ¬ WaitingRoundHasLimit settleRound := fun h => by
  obtain ⟨h1, h2, f, hf, hk, hl⟩ := fires_limit
  exact hl (h waiting 0 row 300 default default default (by unfold MovesNothing; exact Or.inl h1) f hf hk h2)

theorem control_limit : WaitingRoundHasLimit Workflow.settleRound := settleRound_waiting_round_has_limit

/-- The control on the same round: the copy's round effect names R7's limit. -/
theorem control_limit_here :
    Bounded ((Workflow.settleRound waiting 0 row byCompletion 300 default default default).effects.drop
      waiting.effects.length) := by
  decide +kernel

/-- info: 'Workflow.Faults.RoundEndedWaits.fires_owes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms fires_owes
/-- info: 'Workflow.Faults.RoundEndedWaits.refutes_owes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes_owes
/-- info: 'Workflow.Faults.RoundEndedWaits.control_owes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control_owes
/-- info: 'Workflow.Faults.RoundEndedWaits.control_owes_here' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control_owes_here
/-- info: 'Workflow.Faults.RoundEndedWaits.fires_limit' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms fires_limit
/-- info: 'Workflow.Faults.RoundEndedWaits.refutes_limit' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes_limit
/-- info: 'Workflow.Faults.RoundEndedWaits.control_limit' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control_limit
/-- info: 'Workflow.Faults.RoundEndedWaits.control_limit_here' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control_limit_here

end Workflow.Faults.RoundEndedWaits
