import Cores.Workflow.C5Frames

namespace Workflow.Witnesses.SignOffReturnFallback

private def ownerTask : Task :=
  { (default : Task) with
    id := "a", «at» := 1, state := TaskRunning, needs := ["b"], groupTaken := [1, 2], line := [
      { (default : LineStep) with phase := Testing, role := Tester, claim := "t", attests := true },
      { (default : LineStep) with phase := StepPhase, role := "audit", claim := "x", together := true },
      { (default : LineStep) with phase := Accepting, role := Architect, owner := true, together := true }] }

private def inputTask : Task :=
  { (default : Task) with
    id := "b", «at» := 1, state := TaskDone, passedHead := "b1", line := [
      { (default : LineStep) with phase := Implementing, role := Implementer, claim := "i", implements := true }] }

private def input (verdict : String) : State :=
  { (default : State) with
    issue := "L-7", generation := 3, owner := "o", attests := true, runningAgentsKnown := true,
    tasks := [ownerTask, inputTask], rows := [
      { (default : Row) with task := "a", place := 1, role := Tester, completed := 100, verdict := VerdictPass },
      { (default : Row) with task := "a", place := 2, role := "audit", completed := 110, verdict := VerdictFail }],
    runs := [{ (default : Run) with task := "a", place := 1, role := Tester, claim := "t", entry := 1, given := true }],
    evidence := [{ (default : Attestation) with
      task := "b", attester := "a", position := 1, entry := 1, sourceHead := "b1", verdict }] }

private def ev := NewSignOff 200 "a"

private def afterSignOff (verdict : String) : Stepping := C5Frames.signOffGroupPrefix (input verdict) ev 0 ownerTask
private def rpts (z : Stepping) : List MemberReport :=
  let u := z.s.tasks.getD 0 default
  (groupOf u).map (readMember z u)

private def owesInput (f : Effect) : Bool :=
  f.kind == EffectOweTask && f.owe.task == "b" && f.owe.place == 1 && f.owe.role == Implementer

theorem witness :
    signOffJudged (input VerdictFail) ev.signOffTask = ("", "", 0) ∧
    (readMember (afterSignOff VerdictFail) ownerTask 1).passed = true ∧
    (readMember (afterSignOff VerdictFail) ownerTask 2).passed = false ∧
    (returnGroupAttested (afterSignOff VerdictFail) 0 (rpts (afterSignOff VerdictFail))).1 = false ∧
    (C5Frames.signOffHeldFailures (input VerdictFail) ev 0 ownerTask).2.2.isEmpty = true ∧
    failedInputs (afterSignOff VerdictFail).s ownerTask 1 1 = ["b"] ∧
    (returnGroup (afterSignOff VerdictFail) 0 (rpts (afterSignOff VerdictFail))).effects.any owesInput = true ∧
    (step (input VerdictFail) ev).2.any owesInput = true := by
  decide +kernel

theorem control :
    signOffJudged (input VerdictPass) ev.signOffTask = ("", "", 0) ∧
    (readMember (afterSignOff VerdictPass) ownerTask 1).passed = true ∧
    (readMember (afterSignOff VerdictPass) ownerTask 2).passed = false ∧
    (returnGroupAttested (afterSignOff VerdictPass) 0 (rpts (afterSignOff VerdictPass))).1 = false ∧
    failedInputs (afterSignOff VerdictPass).s ownerTask 1 1 = [] ∧
    (returnGroup (afterSignOff VerdictPass) 0 (rpts (afterSignOff VerdictPass))).effects.any owesInput = false ∧
    (step (input VerdictPass) ev).2.any owesInput = false := by
  decide +kernel

/-- info: 'Workflow.Witnesses.SignOffReturnFallback.witness' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms witness
/-- info: 'Workflow.Witnesses.SignOffReturnFallback.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control

end Workflow.Witnesses.SignOffReturnFallback
