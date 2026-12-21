import Cores.Workflow.Round
import Cores.Workflow.Witnesses.Round

/-!
# RoundMergedReturns: a request for changes sends work that is on main back

The rule before LEGION's decision of 2026-12-17 22:48Z (INFRA-3570): a rejected round returns the work whatever its
merge. `settleRound` is the copy's without its branch for work on main (`onMain`), and `rejectedAttestation` the copy's
without its guard on it, as at s2-on-cutover (`324e7d84`). The reviewer requests changes on task `a` after its own pull
request merged to main: the planted settle returns it to its implementation step, its count of returns raised, and
ends the review step's run failed.

- `refutes`: `SettleKeepsMergedWork` refuses this settle (G5; INFRA-3570 R7: "A task whose work is already on main does
  not return ... its step passes"; R27, "Work on main"; N4).
- `control`: the copy meets it (`settleRound_keeps_merged_work`); `control_here` reads it on the same rejection, where
  the copy passes the step: task `a` moves on to its merge, its count of returns kept.
-/

namespace Workflow.Faults.RoundMergedReturns

open Workflow Workflow.Round Workflow.Witnesses.Round

/-- The copy's `rejectedAttestation` without its guard on work that is on main. -/
def rejectedAttestation (st : Stepping) (t : Task) (row : Row) : Bool × Stepping := Id.run do
  if implements t then
    return (true, st)
  let inputs := attestedInputs st.s t t.«at»
  if inputs.length == 0 then
    return (true, st)
  let (entry, _) := entryRun st.s.runs t.id (rolePlace t Reviewer) Reviewer
  let decided := decisionHeld row.decision
  let failed := failedInputs st.s t t.«at» entry.entry
  if failed.length > 0 && decided then
    for id in failed do
      let (a, _) := evidenceOf st.s.evidence id t.id t.«at»
      let (input, _) := taskOf st.s.tasks id
      if a.readHead != row.decision.head || a.sourceHead != input.passedHead then
        return (false, st)
    return (!onMainFailure st.s failed, st)
  if inputs.length != 1 || !decided then
    return (false, st)
  let (input, _) := taskOf st.s.tasks (inputs.headD "")
  let head := row.decision.head
  if input.passedHead == "" ||
      !(head == input.passedHead || t.joinedHead == head && headOf t.joinedInputs input.id == input.passedHead) then
    return (false, st)
  if onMainFailure st.s [input.id] then
    return (false, st)
  let failedAt : Attestation := { task := input.id, attester := t.id, position := t.«at», entry := entry.entry,
                                  attempt := t.joinAttempt, sourceHead := input.passedHead, readHead := head,
                                  verdict := VerdictFail, report := row.record }
  return (true, { st with s.evidence := putAttestation st.s.evidence failedAt })

/-- The copy's `settleRound` without its branch for work on main. -/
def settleRound (st : Stepping) (ti : Nat) (row : Row) (by_ : String) («at» : Core.Time) (carried : Handoff)
    (ended : Notice) (worked : StepRecord) : Stepping := Id.run do
  let mut st := st
  let t := st.s.tasks.getD ti default
  let r := reviewRound st.s t row «at»
  if r.outcome == .roundRejected then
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

/-- The request for changes recorded by the reviewer's first completion at `h2`. -/
def rejected : ReviewDecision :=
  { (default : ReviewDecision) with state := DecisionChangesRequested, head := "h2", body := "fix the build",
                                  entry := 1 }

def row : Row := { Workflow.Witnesses.Round.reviewRow rejected with completed := 200, verdict := VerdictFail }

/-- Task `a` at its review, its own pull request merged to main, the reviewer completed asking for changes. -/
def merged : Stepping := stepping { mergedAtReview rejected with rows := [row] }

/-- A failed `end_step` among `effects`. -/
def EndsFailed (effects : List Effect) : Prop := ∃ f ∈ effects, f.kind = EffectEndStep ∧ f.step.result = ResultFailed

instance (effects : List Effect) : Decidable (EndsFailed effects) := by unfold EndsFailed; infer_instance

/-- The fault fires: the round rejects work that is on main, and the planted settle returns task `a`, its count of
returns raised to 1, and ends the run failed. -/
theorem fires :
    0 < merged.s.tasks.length ∧
    (reviewRound merged.s (merged.s.tasks.getD 0 default) row 300).outcome = .roundRejected ∧
    onMain (merged.s.tasks.getD 0 default) = true ∧ (merged.s.tasks.getD 0 default).pass = 0 ∧
    ((settleRound merged 0 row byCompletion 300 default default default).s.tasks.getD 0 default).pass = 1 ∧
    EndsFailed ((settleRound merged 0 row byCompletion 300 default default default).effects.drop
      merged.effects.length) := by
  decide +kernel

/-- CLOSED: `SettleKeepsMergedWork` refuses a settle that sends work on main back. -/
theorem refutes : ¬ SettleKeepsMergedWork settleRound := fun h => by
  obtain ⟨h1, h2, h3, h4, h5, h6⟩ := fires
  obtain ⟨hp, -⟩ := h merged 0 row byCompletion 300 default default default h1 h2 h3 (by decide)
  rw [h5, h4] at hp
  exact absurd hp (by decide)

theorem control :
    SettleKeepsMergedWork (fun st ti r by_ at_ c n w => Workflow.settleRound st ti r by_ at_ c n w 0) :=
  settleRound_keeps_merged_work

/-- The control on the same rejection: the copy passes the step, task `a` moves on to its merge, its count of returns
kept, and no run ends failed. -/
theorem control_here :
    ((Workflow.settleRound merged 0 row byCompletion 300 default default default 0).s.tasks.getD 0 default).pass = 0 ∧
    (Workflow.settleRound merged 0 row byCompletion 300 default default default 0).s.tasks.map (·.«at») = [3] ∧
    ¬ EndsFailed (Workflow.settleRound merged 0 row byCompletion 300 default default default 0).effects := by
  decide +kernel

/-- info: 'Workflow.Faults.RoundMergedReturns.fires' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms fires
/-- info: 'Workflow.Faults.RoundMergedReturns.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes
/-- info: 'Workflow.Faults.RoundMergedReturns.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control
/-- info: 'Workflow.Faults.RoundMergedReturns.control_here' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control_here

end Workflow.Faults.RoundMergedReturns
