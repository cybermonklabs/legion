import Cores.Workflow.Round
import Cores.Workflow.Witnesses.Round

/-!
# RoundEndedWaits: a wait at the merge with no time limit, and a program wait on GitHub

Two planted faults of G4 (INFRA-6532 R7, "Every wait has a time limit"; the owner's ask d5dc55fd):

- `resetApproval` resets the approval and owes nothing (#9524's B3): it drops the rerun of the first stale step
  (`oweRerun`). The task waits at its merge for a step nobody starts. `ResetOwesRerun` refuses it (`refutes_owes`;
  R13: "That step runs again at the new head while the task stays at its merge").
- `openRound` names a program wait on GitHub's merge state as the work limit of a waiting round's open (S3's removed
  `review_wait` bound). `RoundNamesNoLimit` refuses the settle that reaches it (`refutes_limit`; the owner's ask
  d5dc55fd, INFRA-6532 2026-12-19: no program wait on GitHub's merge state). Since INFRA-6532 spec R7, revised
  2026-12-19, the copy asks no round's open at all for a round that waits on GitHub, so its control on the same round
  reads no effect. Since c2101c3a the round's open is the generic `EffectOpen` of kind `round` (`roundEffect`), whose
  work limit is the start limit (`Core.StartBound`).

Each `control` is the copy's theorem; each `control_*_here` reads the copy on the same state.
-/

namespace Workflow.Faults.RoundEndedWaits

open Workflow Workflow.Round Workflow.Witnesses.Round

/-- The copy's `resetApproval`, owing no rerun of a stale step; its reset clears the whole approval, as the copy's does
since c2101c3a. -/
def resetApproval (st : Stepping) (ti : Nat) (why : String) (stale : List Int64) (_newCommit : Bool) : Stepping :=
  Id.run do
  if !st.s.pullRequest.approval.yes then return st
  let st := { st with s.pullRequest.approval := { yes := false, head := "" }, s.pullRequest.resetWhy := why }
  let t := st.s.tasks.getD ti default
  let st := { st with s.tasks := putTask st.s.tasks ti { t with reruns := joinReruns t stale } }
  return tellMerger st ti

/-- The copy's `openRound` before the owner's ask d5dc55fd and spec R7's revision of 2026-12-19: where the round waits
on GitHub it opens the round all the same, and its open names S3's removed `review_wait` bound as its work limit. The
rest follows the copy: the guard on a standing round, the generic open of kind `round` (c2101c3a) and the record of
the episode. -/
def openRound (st : Stepping) (ti : Nat) : Stepping :=
  let t := st.s.tasks.getD ti default
  if roundDue st ti && roundStands t then
    let f := roundEffect st.s t
    let (id, st) := emit st (if roundWaits st.s t then
      { f with «open» := { f.«open» with workLimit := "review_wait" } } else f)
    { st with s.tasks := putTask st.s.tasks ti { t with round := id } }
  else st

def roundOpens (st : Stepping) (ti : Nat) (by_ : String) : Stepping :=
  if by_ == byCompletion then openRound st ti else st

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

/-- The reviewer's approval at `h2`. -/
def approved : ReviewDecision := { (default : ReviewDecision) with state := DecisionApproved, head := "h2" }

/-- Task `a` at its review, the reviewer completed and approved `h2`, GitHub's merge state of it not read yet. -/
def waiting : Stepping := stepping (withRow (at_ 2 1 "") approved)

def row : Row := reviewRow approved

/-- A round's open (kind `EffectOpen`, of the obligation kind `round`) naming a work limit other than its own start
limit, a program wait on GitHub, among `effects`. Restated for c2101c3a (old form:
`f.kind = EffectRound ∧ f.«open».workLimit ≠ ""`): the core's round open is the generic `EffectOpen` and names the start
limit (`roundEffect`; `Faults/RoundOpenRouted.lean`), so "no work limit" reads "the start limit". -/
def Bounded (effects : List Effect) : Prop :=
  ∃ f ∈ effects, f.kind = EffectOpen ∧ f.«open».kind = ObligationRound ∧ f.«open».workLimit ≠ Core.StartBound

instance (effects : List Effect) : Decidable (Bounded effects) := by unfold Bounded; infer_instance

/-- What the planted settle leaves at the reviewer's completion. -/
def settled : Stepping := settleRound waiting 0 row byCompletion 300 default default default

/-- The fault fires: the round is open, it waits on GitHub after the settle, and the planted settle emits its round
effect naming a program wait on GitHub. -/
theorem fires_limit :
    (reviewRound waiting.s (waiting.s.tasks.getD 0 default) row 300).outcome = .roundOpen ∧
    roundWaits settled.s (settled.s.tasks.getD 0 default) = true ∧
    Bounded (settled.effects.drop waiting.effects.length) := by
  decide +kernel

/-- CLOSED: `RoundNamesNoLimit` refuses a round's open that names a program wait on GitHub. -/
theorem refutes_limit : ¬ RoundNamesNoLimit settleRound := fun h => by
  obtain ⟨h1, -, f, hf, hk, hko, hl⟩ := fires_limit
  exact hl (h waiting 0 row 300 default default default (by unfold MovesNothing; exact Or.inl h1) f hf hk hko)

theorem control_limit : RoundNamesNoLimit Workflow.settleRound := settleRound_round_names_no_limit

/-- The control on the same round, which waits on GitHub: the copy asks no round effect (spec R7, revised 2026-12-19),
so none names a program wait; the settle adds no effect. Restated from c2's control, where the copy's round effect named
no work limit (changed by the rule). -/
theorem control_limit_here :
    ¬ Bounded ((Workflow.settleRound waiting 0 row byCompletion 300 default default default).effects.drop
      waiting.effects.length) ∧
    (Workflow.settleRound waiting 0 row byCompletion 300 default default default).effects.drop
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
