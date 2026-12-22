import Cores.Workflow.TestingLaws
import Cores.Workflow.Witnesses.Testing

/-!
# TestingKeepsPass: a tester's report on a serial record that keeps its pass

`plant` is the copy's `testerRecord` with the row keeping the report's verdict. A tester's report at testing on a
serial record with verdict pass writes no verdict in the copy and a pass in the plant (`controls`), so
`serial_report_keeps_no_verdict` stated over the plant is false (`refutes`).
-/

namespace Workflow.Faults.TestingKeepsPass

open Workflow Workflow.TestingRules Workflow.Witnesses.Testing

def plant (t : Task) (r : Report) (reported : Phase) (row : Row) (kept : List Attestation) : Row × List Attestation :=
  let recorded := testerRecord t r reported row kept
  ({ recorded.1 with verdict := r.verdict }, recorded.2)

def passReport : Report :=
  { (default : Report) with task := "a", role := Tester, verdict := VerdictPass, serial := 3, serialKnown := true }

/-- The copy's row holds no verdict; the plant's holds the pass. -/
theorem controls : (testerRecord taskA passReport Testing rowStarted []).1.verdict = "" ∧
    (plant taskA passReport Testing rowStarted []).1.verdict = VerdictPass := by
  decide +kernel

theorem refutes : ¬ SerialReportKeepsNoVerdict plant := by
  intro h
  have := (h taskA passReport rowStarted [] rfl rfl).1
  revert this
  decide +kernel

/-- info: 'Workflow.Faults.TestingKeepsPass.controls' does not depend on any axioms -/
#guard_msgs in #print axioms controls
/-- info: 'Workflow.Faults.TestingKeepsPass.refutes' does not depend on any axioms -/
#guard_msgs in #print axioms refutes

end Workflow.Faults.TestingKeepsPass
