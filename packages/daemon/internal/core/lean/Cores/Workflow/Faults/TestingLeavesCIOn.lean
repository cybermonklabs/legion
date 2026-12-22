import Cores.Workflow.TestingJudgement
import Cores.Workflow.Witnesses.Testing

/-!
# TestingLeavesCIOn: a judgement that reads LeavesCI as on

`plant` is the copy's `judgeStates` with LeavesCI read as true. With LeavesCI off, a CI check whose state is `no` fails
in the copy and is not judged by the plant (`controls`), so `judge_pass_iff_yes` stated over the plant is false
(`refutes`).
-/

namespace Workflow.Faults.TestingLeavesCIOn

open Workflow Workflow.TestingRules Workflow.Witnesses.Testing

def plant (ts : TestedStates) (_leavesCI : Bool) (movedTo : String) : List String × List FailingCheck :=
  judgeStates ts true movedTo

def ciFails : CheckState := { check := "e2e", state := "no", reason := "failed", ciCase := "ci-e2e", ended := true }

def ciEntry : TestedStates := entry "h1" true ["e2e"] [ciFails]

/-- With LeavesCI off the copy fails `e2e`; the plant neither waits for it nor fails it. -/
theorem controls :
    (judgeStates ciEntry false "").2 = [{ check := "e2e", state := "no", reason := "failed", movedTo := "" }] ∧
    (plant ciEntry false "").1 = [] ∧ (plant ciEntry false "").2 = [] := by
  decide +kernel

theorem refutes : ¬ JudgePassIffYes plant := by
  intro h
  have := (h ciEntry false "" "e2e" ciFails (by decide) (by decide +kernel) (by decide)).mp (by decide +kernel)
  revert this
  decide

/-- info: 'Workflow.Faults.TestingLeavesCIOn.controls' depends on axioms: [propext] -/
#guard_msgs in #print axioms controls
/-- info: 'Workflow.Faults.TestingLeavesCIOn.refutes' depends on axioms: [propext] -/
#guard_msgs in #print axioms refutes

end Workflow.Faults.TestingLeavesCIOn
