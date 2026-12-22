import Cores.Workflow.Step

namespace Workflow.Witnesses.SignOffStaleSibling

private def tester : LineStep :=
  { (default : LineStep) with phase := Testing, role := Tester, claim := "t" }

private def owner : LineStep :=
  { (default : LineStep) with phase := Accepting, role := Architect, owner := true, together := true }

private def following : LineStep :=
  { (default : LineStep) with phase := StepPhase, role := "publisher", claim := "p" }

private def task : Task :=
  { (default : Task) with
    id := "a", «at» := 1, state := TaskRunning, line := [tester, owner, following], groupTaken := [1] }

private def oldRun : OpenRun :=
  { (default : OpenRun) with generation := 3, task := "a", place := 1, role := Tester, claim := "t", entry := 2 }

private def input (reportedHead : String) : State :=
  { (default : State) with
    issue := "L-7", owner := "o", generation := 3, lastEffect := 10, tasks := [task],
    pullRequest := { (default : PullRequest) with state := PullRequestOpen, head := "new" },
    rows := [{ (default : Row) with
      task := "a", place := 1, role := Tester, claim := "t", completed := 100, commit := reportedHead,
      verdict := VerdictPass }],
    runs := [{ (default : Run) with task := "a", place := 1, role := Tester, claim := "t", entry := 2, given := true }],
    openRuns := [oldRun], owed := [{ (default : Owed) with
      task := "a", place := 1, role := Tester, claim := "t", entry := 2, effect := 7 }] }

private def answer (reportedHead : String) : State × List Effect :=
  step (input reportedHead) (NewSignOff 200 "a")

private def stopsTester (e : Effect) : Bool :=
  e.kind == EffectEndStep && e.step.result == ResultStopped && namesRun e.step oldRun &&
    e.step.generation == oldRun.generation && e.step.claim == oldRun.claim

private def mootsTester (e : Effect) : Bool :=
  e.kind == EffectMoot && e.moot.by_ == Core.RunEnd && e.moot.kind == ObligationStep && e.moot.episode == 7 &&
    e.moot.subject == subjectOf "L-7" "a" 1 Tester 2

private def startsTester (e : Effect) : Bool :=
  e.kind == EffectOweTask && e.owe.task == "a" && e.owe.place == 1 && e.owe.role == Tester && e.owe.entry == 3

/-- The owner signs the current head; its sibling's stale report is taken back and that run ends before re-entry. -/
theorem witness :
    let out := answer "old"
    signOffJudged (input "old") "a" = ("", "", 0) ∧ signOffRerunMember (input "old") 200 0 task 1 = true ∧
    (out.1.tasks.getD 0 default).«at» = 1 ∧ (out.1.tasks.getD 0 default).groupTaken = [2] ∧
    ¬ oldRun ∈ out.1.openRuns ∧ out.2.any stopsTester = true ∧ out.2.any mootsTester = true ∧
    out.2.any startsTester = true ∧ out.2.findIdx mootsTester < out.2.findIdx stopsTester ∧
    out.2.findIdx stopsTester < out.2.findIdx startsTester := by
  decide +kernel

/-- Change only the tester's reported head: the same sign-off passes the group with no stopped-and-restarted tester. -/
theorem fresh_control :
    let out := answer "new"
    signOffJudged (input "new") "a" = ("", "", 0) ∧ signOffRerunMember (input "new") 200 0 task 1 = false ∧
    (out.1.tasks.getD 0 default).«at» = 3 ∧ (out.1.tasks.getD 0 default).groupTaken = [] ∧
    out.2.any stopsTester = false ∧ out.2.any mootsTester = false ∧ out.2.any startsTester = false := by
  decide +kernel

/-- info: 'Workflow.Witnesses.SignOffStaleSibling.witness' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms witness
/-- info: 'Workflow.Witnesses.SignOffStaleSibling.fresh_control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms fresh_control

end Workflow.Witnesses.SignOffStaleSibling
