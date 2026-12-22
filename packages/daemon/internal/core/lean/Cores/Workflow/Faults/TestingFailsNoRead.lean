import Cores.Workflow.TestingJudgement
import Cores.Workflow.Witnesses.Testing

/-!
# TestingFailsNoRead: a judgement that fails a not-ended CI check with no read

`plant` is the copy's `judgeStates` that, where no read showed the pull request move (MovedTo ""), names the tested head
as the head it moved to. A CI check whose job has not ended and that holds no result waits in the copy and fails in the
plant (`controls`), so `judge_former_head_fails_not_ended` stated over the plant is false (`refutes`).
-/

namespace Workflow.Faults.TestingFailsNoRead

open Workflow Workflow.TestingRules Workflow.Witnesses.Testing

def plant (ts : TestedStates) (leavesCI : Bool) (movedTo : String) : List String × List FailingCheck :=
  judgeStates ts leavesCI (if movedTo = "" then ts.head else movedTo)

def pendingCI : CheckState :=
  { check := "e2e", state := "unknown", reason := "no_result", ciCase := "ci-e2e", ended := false }

def pendingEntry : TestedStates := entry "h1" true ["e2e"] [pendingCI]

/-- With no read the copy waits for `e2e`; the plant fails it. -/
theorem controls :
    (judgeStates pendingEntry false "").1 = ["e2e"] ∧ (plant pendingEntry false "").1 = [] ∧
    (plant pendingEntry false "").2 = [{ check := "e2e", state := "unknown", reason := "no_result", movedTo := "h1" }] := by
  decide +kernel

theorem refutes : ¬ JudgeFormerHeadFailsNotEnded plant := by
  intro h
  have := (h pendingEntry false "" "e2e" pendingCI (by decide) (by decide +kernel) (by decide) (by decide)
    (by decide)).1 rfl
  revert this
  decide +kernel

/-- info: 'Workflow.Faults.TestingFailsNoRead.controls' depends on axioms: [propext] -/
#guard_msgs in #print axioms controls
/-- info: 'Workflow.Faults.TestingFailsNoRead.refutes' depends on axioms: [propext] -/
#guard_msgs in #print axioms refutes

end Workflow.Faults.TestingFailsNoRead
