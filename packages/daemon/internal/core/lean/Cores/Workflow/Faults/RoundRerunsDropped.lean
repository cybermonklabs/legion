import Cores.Workflow.MergeKept
import Cores.Workflow.Witnesses.Round

/-!
# RoundRerunsDropped: a request for changes on work on main moves the task off its merge, its reruns dropped

The order before LEGION's decision of 2026-12-18 15:32Z: `settleRound` reads the work on main first and moves the task on
(`moveOn`) wherever its round stands. At a review step that runs again at the task's merge, the task leaves its merge
with its stale steps still owed: they never run again, and the merger is never told to hold for them. The reviewer
requests changes on task `a` at its review step's rerun at its merge (3), its own pull request merged to main: the
planted settle moves `a` off its merge, its reruns `[2]` kept.

- `refutes`: `SettleKeepsMerge` refuses this settle (LEGION 15:32Z: "its step passes" at a rerun is that run passing;
  R24's order; A8).
- `control`: the copy meets it (`settleRound_keeps_merge`); `control_here` reads it on the same rejection, where the
  copy passes the last rerun and takes the merge already made: task `a` verifies and owes no rerun.
-/

namespace Workflow.Faults.RoundRerunsDropped

open Workflow Workflow.MergeKept Workflow.Witnesses.Round

/-- The copy's `settleRound` with the order before 15:32Z: work on main moves on, whether or not its round is a rerun. -/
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

/-- The request for changes recorded by the reviewer's completion at `h2`. -/
def rejected : ReviewDecision :=
  { (default : ReviewDecision) with state := DecisionChangesRequested, head := "h2", body := "fix the build",
                                  entry := 2 }

def row : Row := { Workflow.Witnesses.Round.reviewRow rejected with completed := 200, verdict := VerdictFail }

/-- Task `a` at its merge (3), its review step (2) running again there, its own pull request merged to main, the
reviewer completed asking for changes. -/
def rerunAtMerge : State :=
  let s := { at_ 3 2 MergeStateClean with rows := [row] }
  { s with tasks := s.tasks.map fun t => { t with pullState := PullRequestMerged, reruns := [2] } }

def merged : Stepping := stepping rerunAtMerge

/-- The fault fires: the round at task `a`'s review rerun rejects work that is on main, and the planted settle moves
`a` off its merge with its rerun of place 2 still owed. -/
theorem fires :
    (merged.s.tasks.map (·.id)).Nodup ∧ 0 < merged.s.tasks.length ∧
    reviewRerun (merged.s.tasks.getD 0 default) = true ∧
    (reviewRound merged.s (merged.s.tasks.getD 0 default) row 300).outcome = .roundRejected ∧
    onMain (merged.s.tasks.getD 0 default) = true ∧
    standing ((settleRound merged 0 row byCompletion 300 default default default).s.tasks.getD 0 default) ≠ Merging ∧
    ((settleRound merged 0 row byCompletion 300 default default default).s.tasks.getD 0 default).reruns = [2] := by
  decide +kernel

/-- CLOSED: `SettleKeepsMerge` refuses a settle that moves a task off its merge while a rerun is owed. -/
theorem refutes : ¬ SettleKeepsMerge settleRound := fun h => by
  obtain ⟨_, h2, h3, -, -, h6, h7⟩ := fires
  have loaded : Rows.Contract merged.s := by
    unfold Rows.Contract Rows.ImplementsAtSteps
    decide +kernel
  rcases h merged 0 row byCompletion 300 default default default loaded h2 h3 with hm | hr
  · exact h6 hm
  · rw [h7] at hr
    exact absurd hr (by decide)

theorem control :
    SettleKeepsMerge (fun st ti r by_ at_ c n w => Workflow.settleRound st ti r by_ at_ c n w 0) :=
  settleRound_keeps_merge

/-- The control on the same rejection: the copy passes the rerun, the last one, and since the task's own pull request
merged to main, that pass takes the merge already made (CoreDeletions-2's bc1627a4): task `a` verifies, owing no rerun.
Restated from `a` staying at its merge, which the pass before bc1627a4 left. -/
theorem control_here :
    standing ((Workflow.settleRound merged 0 row byCompletion 300 default default default 0).s.tasks.getD 0 default) =
      Verifying ∧
    ((Workflow.settleRound merged 0 row byCompletion 300 default default default 0).s.tasks.getD 0 default).reruns =
      [] := by
  decide +kernel

/-- info: 'Workflow.Faults.RoundRerunsDropped.fires' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms fires
/-- info: 'Workflow.Faults.RoundRerunsDropped.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes
/-- info: 'Workflow.Faults.RoundRerunsDropped.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control
/-- info: 'Workflow.Faults.RoundRerunsDropped.control_here' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control_here

end Workflow.Faults.RoundRerunsDropped
