import Cores.Workflow.Step

/-! An own-task failure on main by the loader's passed-head ancestry fact stands even on a plan that does not attest. -/

namespace Workflow.Witnesses.OwnMainFailure

open Workflow

def testStep : LineStep :=
  { (default : LineStep) with phase := Testing, role := Tester, claim := "tester", type := TypeTesting }

def nextStep : LineStep :=
  { (default : LineStep) with phase := Implementing, role := Implementer, claim := "impl", type := TypeImplementation }

def state : State :=
  { (default : State) with
    issue := "L-7", generation := 3, attests := false,
    tasks := [{ (default : Task) with
      id := "a", line := [testStep, nextStep], «at» := 1, state := TaskRunning, passedHead := "a1",
      passedHeadOnMain := true }],
    runs := [{ (default : Run) with task := "a", place := 1, role := Tester, claim := "tester", entry := 1, given := true }] }

def failure : Report :=
  { (default : Report) with
    key := "fail-a", task := "a", role := Tester, claim := "tester", generation := 3, serving := 3, entry := 1,
    verdict := VerdictFail, commit := "a1", summary := "tests fail", record := "test-record", body := "failure report" }

def out : State × List Effect := step state (NewReport 200 failure)

/-- The failure is taken, the row retains it, one defect names `a`, and the task advances without a return.
No attestation evidence is created on this non-attesting plan. -/
theorem own_failure_stands :
    (rowAt out.1.rows "a" 1 Tester).verdict = VerdictFail ∧
    out.1.applied = putApplied state.applied { key := failure.key, report := failure.body } ∧
    (out.2.filter (fun e => e.kind == EffectRecordDefect)).map (fun e => e.defect.task) = ["a"] ∧
    (out.1.tasks.getD 0 default).«at» = 2 ∧ (out.1.tasks.getD 0 default).pass = 0 ∧
    out.1.evidence = [] ∧
    (out.2.filter (fun e => e.kind == EffectEndStep)).map (fun e => (e.step.result, e.step.returnedTo)) =
      [(ResultFailed, 0)] := by
  decide +kernel

/-- info: 'Workflow.Witnesses.OwnMainFailure.own_failure_stands' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms own_failure_stands

end Workflow.Witnesses.OwnMainFailure
