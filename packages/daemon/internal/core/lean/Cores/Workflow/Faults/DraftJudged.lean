import Cores.Workflow.RoundRules
import Cores.Workflow.Witnesses.DraftLinked

/-!
# DraftJudged: the round judges a linked draft

A core test run found it (LEGION's ruling of 2026-12-17 23:05Z, INFRA-3570): the copy's round judged every open linked
pull request, a draft among them, where the engine leaves a linked draft out of the round (`mergesInRound`,
`workflow/review.go`). So at the reviewer's completion a linked draft no review decided held a round the own pull
request approved stuck undecided, and the owner was told a false review-stuck notice.

`judgedRound` is the copy's `reviewRound` as it stood: every open linked pull request judged. The run is
`Witnesses.DraftLinked.withLinked true` (a person's approval of `h2` on the own pull request, clean; o/r#9 linked, open,
a draft, no review deciding it), and its control is `Witnesses.DraftLinked.noLinked`, the same with no linked pull
request. Each round is judged on the reviewer's row as the reviewer's completion leaves it (`completedRow`).

`control`: on the run the plant is stuck undecided on o/r#9 where the copy approves; on the control the plant and the
copy both approve; and where o/r#9 is no draft the plant is the copy, so the plant is today's rule, wrong only on a
draft. `refutes`: the run is all drafts, so `DraftsAloneJudgeNothing` would make the plant's round on it its round on
the control. `refutes_decides`: o/r#9 closed instead, still a draft, changes the plant's round, which
`DraftsDecideNothing` forbids.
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

/-- The run's task. -/
def runTask : Task := Case.task (withLinked true) reviewer

/-- The reviewer's row as the run's completion leaves it. -/
def runRow : Row := completedRow (withLinked true) 200 reviewer

/-- The control: on the run the plant is stuck undecided on o/r#9 (the first linked pull request) where the copy
approves; on the control, with no linked pull request, both approve; where o/r#9 is no draft the plant is the copy. -/
theorem control :
    (judgedRound (withLinked true) runTask runRow 200).outcome = .roundStuck ∧
      (judgedRound (withLinked true) runTask runRow 200).cause = .stuckUndecided ∧
      (judgedRound (withLinked true) runTask runRow 200).other = 1 ∧
      (reviewRound (withLinked true) runTask runRow 200).outcome = .roundApproved ∧
      (judgedRound noLinked runTask runRow 200).outcome = .roundApproved ∧
      (reviewRound noLinked runTask runRow 200).outcome = .roundApproved ∧
      judgedRound (withLinked false) runTask runRow 200 = reviewRound (withLinked false) runTask runRow 200 ∧
      (reviewRound (withLinked false) runTask runRow 200).cause = .stuckUndecided := by
  decide +kernel

/-- `drafts_alone_judge_nothing` refuses the plant: the run's only linked pull request is a draft, and the plant's
round on it is not its round on the control. -/
theorem refutes : ¬ DraftsAloneJudgeNothing judgedRound := by
  intro h
  have h1 := h (withLinked true) runTask runRow 200 (by decide)
  revert h1
  decide +kernel

/-- `drafts_decide_nothing` refuses the plant: o/r#9 closed, still a draft, changes the plant's round on the run. -/
theorem refutes_decides : ¬ DraftsDecideNothing judgedRound := by
  intro h
  have h1 := h (withLinked true) runTask runRow 200 [{ linked9 true with state := PullRequestClosed }]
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
