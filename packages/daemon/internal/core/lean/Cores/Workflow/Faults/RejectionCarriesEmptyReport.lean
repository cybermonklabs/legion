import Cores.Workflow.Witnesses.Round

/-!
# RejectionCarriesEmptyReport: a GitHub rejection before the reviewer's report carries a report nobody gave

The planted fault of `settleRound`'s return before c2101c3a (at 896d456b `st.returnWork(ti, 0, carried, r.body, ended,
worked)` whatever the row held): a request for changes on GitHub that rejected the round before the reviewer reported
returned the work carrying the handoff `roundAfter` built from the reviewer's empty row, a report the engine never
received and so cannot find. Since c2101c3a such a return carries no handoff where the reviewer's row holds neither a
commit nor a record (Go `core/workflow/review.go:429-432` at c2101c3a; the runner takes the no-report route,
`corerun/workflowcore/carry.go`'s `reportOf`).

Task `a` of `Witnesses/Round.lean` at its review (2), its own pull request `acme/app#7` open at `h2`, the reviewer's
row holding a person's request for changes at `h2` and no report; the round settles at another fact, the carried
handoff naming the reviewer's role alone.

- `CarriesNoReport`: the start owed at the implementation step carries no report.
- `fires`: the old `settleRound` carries the empty row's handoff. `refutes`: it breaks `CarriesNoReport`.
- `control`: the copy meets it; `control_here`: where the reviewer did report (its row holds a commit and a record),
  the copy carries the handoff.
-/

namespace Workflow.Faults.RejectionCarriesEmptyReport

open Workflow Workflow.Witnesses.Round

/-- The copy's `settleRound` with the return carrying whatever handoff it was given. -/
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
    return returnWork st ti 0 carried r.body ended worked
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

/-- A person's request for changes at `h2`. -/
def rejectedH2 : ReviewDecision :=
  { (default : ReviewDecision) with state := DecisionChangesRequested, head := "h2", body := "rename the widget",
                                    person := true }

/-- The reviewer's row holding `rejectedH2` and no report. -/
def unreportedRow : Row :=
  { (default : Row) with task := "a", place := 2, role := Reviewer, claim := "LEG-7/reviewer", decision := rejectedH2 }

/-- Task `a` at its review, the reviewer's row holding no report. -/
def unreportedAtReview : Stepping := stepping { at_ 2 1 MergeStateClean with rows := [unreportedRow] }

/-- The handoff `roundAfter` builds from the row with no report: the reviewer's role alone. -/
def emptyRowHandoff : Handoff := { (default : Handoff) with role := Reviewer }

/-- The reviewer's run that the move ends. -/
def worked : StepRecord := { (default : StepRecord) with task := "a", place := 2, role := Reviewer,
                                                          claim := "LEG-7/reviewer", entry := 1 }

/-- The reports the starts owed by `st`'s effects carry. -/
def owedReports (st : Stepping) : List Handoff :=
  (st.effects.filter (·.kind == EffectOweTask)).map (·.owe.report)

/-- c2101c3a: a return before the reviewer's report carries no report. -/
def CarriesNoReport (sr : Stepping → Nat → Row → String → Core.Time → Handoff → Notice → StepRecord → Stepping) :
    Prop :=
  owedReports (sr unreportedAtReview 0 unreportedRow byOtherReview 300 emptyRowHandoff default worked) = [default]

/-- The fault fires: the old return carries the empty row's handoff. -/
theorem fires :
    owedReports (settleRoundOld unreportedAtReview 0 unreportedRow byOtherReview 300 emptyRowHandoff default worked) ≠
        [default] ∧
      owedReports (settleRoundOld unreportedAtReview 0 unreportedRow byOtherReview 300 emptyRowHandoff default worked) =
        [emptyRowHandoff] := by
  decide +kernel

/-- CLOSED: `CarriesNoReport` refuses the old `settleRound`. -/
theorem refutes : ¬ CarriesNoReport settleRoundOld := fun h => fires.1 h

/-- The control: the copy meets `CarriesNoReport`. -/
theorem control : CarriesNoReport settleRound := by
  unfold CarriesNoReport
  decide +kernel

/-- The control: where the reviewer reported (`reviewRow`, a commit and a record), the copy carries the handoff. -/
theorem control_here :
    owedReports (settleRound (stepping (withRow (at_ 2 1 MergeStateClean) rejectedH2)) 0 (reviewRow rejectedH2)
      byOtherReview 300 emptyRowHandoff default worked) = [emptyRowHandoff] := by
  decide +kernel

/--
info: 'Workflow.Faults.RejectionCarriesEmptyReport.fires' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms fires
/--
info: 'Workflow.Faults.RejectionCarriesEmptyReport.refutes' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms refutes
/--
info: 'Workflow.Faults.RejectionCarriesEmptyReport.control' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms control
/--
info: 'Workflow.Faults.RejectionCarriesEmptyReport.control_here' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms control_here

end Workflow.Faults.RejectionCarriesEmptyReport
