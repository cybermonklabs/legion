import Cores.Workflow.MainGateRules

namespace Workflow.Witnesses.MainGateRoute

open Workflow

def exceptionGate (st : Stepping) (ti : Nat) : Bool × Stepping :=
  let finished := finishAttested st
  if onMain (finished.s.tasks.getD ti default) then (true, finished) else mergeAttested st ti

def passedOffMain : Task :=
  { (default : Task) with id := "a", state := TaskPassed }

def merged : Task :=
  { (default : Task) with id := "m", state := TaskRunning, pullState := PullRequestMerged }

def gateState : Stepping :=
  { s := { (default : State) with tasks := [passedOffMain, merged] }, effects := [], «at» := 0 }

/-- A passed off-main task holds the gate even when the merge task is on main. -/
theorem passed_off_main_holds : (mergeAttested gateState 1).1 = false := by
  decide +kernel

/-- The superseded exception opens the gate for the same state. -/
theorem exception_opens : (exceptionGate gateState 1).1 = true := by
  decide +kernel

/-- info: 'Workflow.Witnesses.MainGateRoute.passed_off_main_holds' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms passed_off_main_holds
/-- info: 'Workflow.Witnesses.MainGateRoute.exception_opens' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms exception_opens

end Workflow.Witnesses.MainGateRoute
