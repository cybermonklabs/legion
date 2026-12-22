import Cores.Workflow.Proofs

/-!
# AttestNamesOnly: rule 14c that refuses an approval only where it names failed tasks

`namesOnly` is the copy's `attestationOf` except where FAILED_TASKS_NEED_REJECTION refuses a report that names no
failed task: there it refuses nothing, as doc.go:501 read word for word ("an approval names failed tasks") would. On
`Witness.reviewHeadGap` the reviewer's approved round reports Verdict fail, names no task and attests its one input,
`a`; `attestCode` refuses it (`FailedHolds`), so `attestationOf_code` stated over `namesOnly` is false (`refutes`).
The same fixture with no verdict is refused by neither (`controls`).
-/

namespace Workflow.Faults.AttestNamesOnly

open Workflow Workflow.Witness Workflow.AttestRules

def namesOnly (s : State) (t : Task) (row : Row) (entry : Run) (r : Report) (current late : Bool) :
    List Attestation × String × String :=
  if r.failedTasks = [] ∧ (attestationOf s t row entry r current late).2.1 = "FAILED_TASKS_NEED_REJECTION" then
    ([], "", "")
  else attestationOf s t row entry r current late

def failApproval : Report := { reviewHeadGapReport with verdict := VerdictFail }

/-- The rule refuses the fail-verdict approval, and passes the same report with no verdict, as the copy does. -/
theorem controls :
    attestCode reviewHeadGap (Case.task reviewHeadGap failApproval) (Case.row reviewHeadGap failApproval)
      (Case.entry reviewHeadGap failApproval) failApproval (Case.current reviewHeadGap failApproval)
      (Case.late reviewHeadGap failApproval) = "FAILED_TASKS_NEED_REJECTION" ∧
    attestCode reviewHeadGap (Case.task reviewHeadGap reviewHeadGapReport) (Case.row reviewHeadGap reviewHeadGapReport)
      (Case.entry reviewHeadGap reviewHeadGapReport) reviewHeadGapReport
      (Case.current reviewHeadGap reviewHeadGapReport) (Case.late reviewHeadGap reviewHeadGapReport) = "" ∧
    failApproval.failedTasks = [] ∧ (Case.row reviewHeadGap failApproval).decision.state = DecisionApproved := by
  decide +kernel

theorem refutes : ¬ ∀ (s : State) (t : Task) (row : Row) (entry : Run) (r : Report) (current late : Bool),
    (namesOnly s t row entry r current late).2.1 = attestCode s t row entry r current late := by
  intro h
  have h1 := h reviewHeadGap (Case.task reviewHeadGap failApproval) (Case.row reviewHeadGap failApproval)
    (Case.entry reviewHeadGap failApproval) failApproval (Case.current reviewHeadGap failApproval)
    (Case.late reviewHeadGap failApproval)
  revert h1
  decide +kernel

/-- info: 'Workflow.Faults.AttestNamesOnly.controls' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms controls
/-- info: 'Workflow.Faults.AttestNamesOnly.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes

end Workflow.Faults.AttestNamesOnly
