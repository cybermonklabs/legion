import Cores.Workflow.Round
import Cores.Workflow.Witnesses.Round

/-!
# RoundEndedWaits: a wait at the merge with no time limit, and a program wait on GitHub

Two planted faults of G4 (INFRA-6532 R7, "Every wait has a time limit"; the owner's ask d5dc55fd):

- `resetApproval` resets the approval and owes nothing (#9524's B3): it drops the rerun of the first stale step
  (`oweRerun`). The task waits at its merge for a step nobody starts. `ResetOwesRerun` refuses it (`refutes_owes`;
  R13: "That step runs again at the new head while the task stays at its merge").
- `openRound` opens an obligation for a round waiting on GitHub and gives it the old `review_wait` limit.
  `RoundNamesNoLimit` refuses that limit (`refutes_limit`): a review-round obligation uses `Core.StartBound`.
  A round waiting on GitHub opens no obligation at all, as the control shows on the same round.

Each `control` is the copy's theorem; each `control_*_here` reads the copy on the same state.
-/

namespace Workflow.Faults.RoundEndedWaits

open Workflow Workflow.Round Workflow.Witnesses.Round

/-- The copy's `resetApproval`, owing no rerun of a stale step. -/
def resetApproval (st : Stepping) (ti : Nat) (why : String) (stale : List Int64) (_newCommit : Bool) : Stepping :=
  Id.run do
  if !st.s.pullRequest.approval.yes then return st
  let st := { st with s.pullRequest.approval.yes := false, s.pullRequest.resetWhy := why }
  let t := st.s.tasks.getD ti default
  let st := { st with s.tasks := putTask st.s.tasks ti { t with reruns := joinReruns t stale } }
  return tellMerger st ti

/-- Plant the old `review_wait` limit on a round waiting on GitHub, using the current obligation effect. -/
def openRound (st : Stepping) (ti : Nat) (_worked : StepRecord) : Stepping :=
  let t := st.s.tasks.getD ti default
  if roundDue st ti && roundStands t then
    let episode := st.s.lastEffect + 1
    let workLimit := if roundWaits st.s t then "review_wait" else Core.StartBound
    let (_, st) := emit st { (default : Effect) with kind := EffectOpen,
      «open» := { kind := ObligationRound, subject := roundSubject st.s.issue t.id, episode,
                   owner := st.s.owner, workLimit, «until» := 0 } }
    { st with s.tasks := putTask st.s.tasks ti { t with round := episode } }
  else st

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
      let told := tellRejection st t row r.other by_
      if by_ != byCompletion then
        return told
      if reviewRerun t then
        return rerunPassed told ti (rolePlace t Reviewer) worked
      return moveOn told ti carried ended worked
    let (returns, st') := rejectedAttestation st t row
    st := st'
    if !returns then
      return roundOpens (tellRejection st t row r.other by_) ti by_ worked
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

/-- Task `a` at its merge, the approval of its own pull request reading yes. -/
def atMergeApproved : Stepping := stepping (atMerge (approval true))

/-- An owed start or held start of task `a`'s step at place 2, among `effects`. -/
def OwesReview (effects : List Effect) : Prop :=
  ∃ f ∈ effects, (f.kind = EffectOweTask ∨ f.kind = EffectAwaitAgent) ∧ f.owe.task = "a" ∧ f.owe.place = 2

instance (effects : List Effect) : Decidable (OwesReview effects) := by unfold OwesReview; infer_instance

/-- The fault fires: the approval resets on a dismissal with the review step at place 2 stale, and the planted
`resetApproval` owes no start of it. -/
theorem fires_owes :
    0 < atMergeApproved.s.tasks.length ∧ standing (atMergeApproved.s.tasks.getD 0 default) = Merging ∧
    (atMergeApproved.s.tasks.getD 0 default).reruns = [] ∧ atMergeApproved.s.pullRequest.approval.yes = true ∧
    (joinReruns (atMergeApproved.s.tasks.getD 0 default) [2]).head? = some 2 ∧
    (stepAt (atMergeApproved.s.tasks.getD 0 default) 2).2 = true ∧
    (stepAt (atMergeApproved.s.tasks.getD 0 default) 2).1.phase ≠ Merging ∧
    (atMergeApproved.s.tasks.getD 0 default).id = "a" ∧
    ¬ OwesReview (resetApproval atMergeApproved 0 "a review was dismissed" [2] false).effects := by
  decide +kernel

/-- CLOSED: `ResetOwesRerun` refuses a reset that owes no rerun. -/
theorem refutes_owes : ¬ ResetOwesRerun resetApproval := fun h => by
  obtain ⟨h1, h2, h3, h4, h5, h6, h7, h8, h9⟩ := fires_owes
  have e := h atMergeApproved 0 "a review was dismissed" [2] false 2 h1 h2 h3 h4 h5 h6 h7
  rw [h8] at e
  exact h9 e

theorem control_owes : ResetOwesRerun Workflow.resetApproval := resetApproval_owes_rerun

/-- The control on the same state: the copy owes the start of the review step at place 2. -/
theorem control_owes_here :
    OwesReview (Workflow.resetApproval atMergeApproved 0 "a review was dismissed" [2] false).effects := by
  decide +kernel

/-- The approval recorded by the reviewer's first completion at `h2`. -/
def approved : ReviewDecision :=
  { (default : ReviewDecision) with state := DecisionApproved, head := "h2", entry := 1 }

def row : Row := { Workflow.Witnesses.Round.reviewRow approved with completed := 200, verdict := VerdictPass }

/-- Task `a` at its review, with approval standing at `h2` but GitHub's merge state not read yet. -/
def waiting : Stepping :=
  let s := at_ 2 1 ""
  stepping { s with rows := [row], pullRequest.approval := { yes := true, head := "h2" } }

/-- A review-round obligation with a work limit other than the start limit, among `effects`. -/
def Bounded (effects : List Effect) : Prop :=
  ∃ f ∈ effects, f.kind = EffectOpen ∧ f.«open».kind = ObligationRound ∧ f.«open».workLimit ≠ Core.StartBound

instance (effects : List Effect) : Decidable (Bounded effects) := by unfold Bounded; infer_instance

/-- What the planted settle leaves at the reviewer's completion. -/
def settled : Stepping := settleRound waiting 0 row byCompletion 300 default default default

/-- The fault fires: with a completed, standing approval, the round waits on GitHub and the planted settle opens an
obligation with the wrong limit. -/
theorem fires_limit :
    completionDecided row row.decision = true ∧
    approvalStands waiting.s.pullRequest true row.commit = true ∧
    (reviewRound waiting.s (waiting.s.tasks.getD 0 default) row 300).outcome = .roundOpen ∧
    roundWaits settled.s (settled.s.tasks.getD 0 default) = true ∧
    Bounded (settled.effects.drop waiting.effects.length) := by
  decide +kernel

/-- CLOSED: `RoundNamesNoLimit` refuses a review-round obligation with the wrong work limit. -/
theorem refutes_limit : ¬ RoundNamesNoLimit settleRound := fun h => by
  obtain ⟨-, -, hopen, -, f, hf, hk, hround, hlimit⟩ := fires_limit
  exact hlimit (h waiting 0 row 300 default default default (by unfold MovesNothing; exact Or.inl hopen) f hf hk hround)

theorem control_limit :
    RoundNamesNoLimit (fun st ti r by_ at_ c n w => Workflow.settleRound st ti r by_ at_ c n w 0) :=
  settleRound_round_names_no_limit

/-- The control on the same round: while it waits on GitHub, the settle adds no effect. -/
theorem control_limit_here :
    ¬ Bounded ((Workflow.settleRound waiting 0 row byCompletion 300 default default default 0).effects.drop
      waiting.effects.length) ∧
    (Workflow.settleRound waiting 0 row byCompletion 300 default default default 0).effects.drop
      waiting.effects.length = [] := by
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
