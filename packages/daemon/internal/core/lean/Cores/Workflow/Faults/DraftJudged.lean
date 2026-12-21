import Cores.Workflow.RoundRules
import Cores.Workflow.Witnesses.DraftLinked

/-!
# DraftJudged: the round judges a linked draft

The fault adds linked pull requests to the round's decision. The fixture's current reviewer has approved its own
head. The plant judges a linked request with no verdict and calls the round stuck, whether that request is a draft
or ready. The workflow round approves in both cases, as it approves with no linked pull request.
-/

namespace Workflow.Faults.DraftJudged

open Workflow Workflow.Witness Workflow.RoundRules Workflow.Witnesses.DraftLinked

/-- The copy's round before LEGION's ruling of 2026-12-17 23:05Z: every open linked pull request is judged, a draft
among them. -/
def judgedRound (s : State) (t : Task) (row : Row) («at» : Core.Time) : Round := Id.run do
  if standing t != Reviewing then
    return default
  let mut own : Option PullRequest := none
  if s.pullRequest.state != "" then
    own := some s.pullRequest
  let mut r := pullRound «at» row row.decision own true
  if r.outcome == .roundRejected || !worksLinks t then
    return r
  let mut i := 0
  for other in s.linked do
    if other.state != PullRequestOpen then
      i := i + 1
      continue
    let o := { pullRound «at» row other.decision (some other) false with other := i + 1 }
    if o.outcome == .roundRejected then
      return o
    else if o.outcome == .roundStuck && r.outcome != .roundStuck || o.outcome == .roundOpen && r.outcome == .roundApproved then
      r := o
    i := i + 1
  return r

/-- The state evaluated by the round, with the approval and row written by the actual report. -/
def approvedAtRound (s : State) : State :=
  let out := (completion s).1
  { s with pullRequest := out.pullRequest, rows := out.rows }

def noLinkedApproved : State := approvedAtRound noLinked
def linkedApproved (draft : Bool) : State := approvedAtRound (withLinked draft)
def runTask : Task := (linkedApproved true).tasks.getD 0 default
def runRow : Row := rowAt (linkedApproved true).rows "a" 4 Reviewer

/-- The linked request can block only the planted round, whether it is a draft or ready. -/
theorem control :
    (judgedRound (linkedApproved true) runTask runRow 200).outcome = .roundStuck ∧
      (judgedRound (linkedApproved true) runTask runRow 200).cause = .stuckUndecided ∧
      (judgedRound (linkedApproved true) runTask runRow 200).other = 1 ∧
      (reviewRound (linkedApproved true) runTask runRow 200).outcome = .roundApproved ∧
      (judgedRound noLinkedApproved runTask runRow 200).outcome = .roundApproved ∧
      (reviewRound noLinkedApproved runTask runRow 200).outcome = .roundApproved ∧
      (judgedRound (linkedApproved false) runTask runRow 200).outcome = .roundStuck ∧
      (reviewRound (linkedApproved false) runTask runRow 200).outcome = .roundApproved := by
  decide +kernel

/-- `drafts_alone_judge_nothing` refuses the plant: the run's only linked pull request is a draft, and the plant's
round on it is not its round on the control. -/
theorem refutes : ¬ DraftsAloneJudgeNothing judgedRound := by
  intro h
  have h1 := h (linkedApproved true) runTask runRow 200 (by decide)
  revert h1
  decide +kernel

/-- `drafts_decide_nothing` refuses the plant: o/r#9 closed, still a draft, changes the plant's round on the run. -/
theorem refutes_decides : ¬ DraftsDecideNothing judgedRound := by
  intro h
  have h1 := h (linkedApproved true) runTask runRow 200 [{ linked9 true with state := PullRequestClosed }]
    ⟨Or.inr ⟨rfl, rfl⟩, trivial⟩
  revert h1
  decide +kernel

/-- info: 'Workflow.Faults.DraftJudged.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control
/-- info: 'Workflow.Faults.DraftJudged.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes
/-- info: 'Workflow.Faults.DraftJudged.refutes_decides' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes_decides

end Workflow.Faults.DraftJudged
