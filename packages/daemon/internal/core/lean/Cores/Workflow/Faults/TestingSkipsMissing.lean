import Cores.Workflow.TestingJudgement
import Cores.Workflow.Witnesses.Testing

/-!
# TestingSkipsMissing: a judgement that passes a check with no state held

`plant` is the copy's `judgeStates` with the checks that have no state held dropped from the ones it waits for. On the
set `["unit"]` with no state held, the copy waits for `unit` and the plant waits for nothing (`controls`), so
`judge_waits_missing` stated over the plant is false (`refutes`).
-/

namespace Workflow.Faults.TestingSkipsMissing

open Workflow Workflow.TestingRules Workflow.Witnesses.Testing

def plant (ts : TestedStates) (leavesCI : Bool) (movedTo : String) : List String × List FailingCheck :=
  let r := judgeStates ts leavesCI movedTo
  (r.1.filter fun c => (stateAt ts.states c).isSome, r.2)

def missing : TestedStates := entry "h1" true ["unit"] []

/-- The copy waits for `unit`, whose state is not held; the plant waits for nothing. -/
theorem controls : (judgeStates missing false "").1 = ["unit"] ∧ (plant missing false "").1 = [] := by
  decide +kernel

theorem refutes : ¬ JudgeWaitsMissing plant := by
  intro h
  have := h missing false "" "unit" (by decide) (by decide +kernel)
  revert this
  decide +kernel

/-- info: 'Workflow.Faults.TestingSkipsMissing.controls' depends on axioms: [propext] -/
#guard_msgs in #print axioms controls
/-- info: 'Workflow.Faults.TestingSkipsMissing.refutes' depends on axioms: [propext] -/
#guard_msgs in #print axioms refutes

end Workflow.Faults.TestingSkipsMissing
