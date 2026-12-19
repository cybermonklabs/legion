import Cores.Workflow.Step

/-!
# Two sibling testers of one input: the route to `TesterMissingAttestationHead` (INFRA-6532, #10082)

ProgressProof's exclusion `MissingAttestationHead` (the sheet `progress-open-exclusions-2026-12-18`, item 5; the state
`sD`, `ProgressCloseCx2.lean:360-367` at `infra-6532/progress` 248b4b43), the stall `Close.TesterMissingAttestationHead`
of #10082's copy (`Stalls.attestHeadScope_stalls` reaches it on a static state), had no fact. The sheet names a route,
read from the code: two attesters of one input that do not read each other. This module builds it as facts on the
copy's own step, as `Fact.lean` writes its facts: a fact's acts, each a core event or an engine write, then its close
(`Settle`, then `AgentAvailable` at the issue's generation).

The plan attests. `w` implements. `t` and `v` test `w`: each needs only `w` and attests it. `m` needs `t` and `v`, and
merges. `p0`: `w` passed at `hw` and the read of its own head stands; `t` and `v` joined `w` at `hw` and run their
tests, each with its run open in generation 3, so each one's report is owed.

1. Fact 1: `t`'s tester completes at its own commit `rt`, with the ancestry read the completion route attaches (`w` at
   `hw`). The copy keeps `t`'s pass of `w` (read head `rt`) and moves `t` to passed. `w` is not done (`v`'s cover is
   missing), so `t`'s read is not due.
2. Fact 2: `v`'s tester completes at its own commit `r` in the same way. The close makes `w` done (both testers cover
   it) and asks the read of `t`'s and of `v`'s own head.
3. Fact 3: the engine answers both reads (`readAnswer`): each task's joined inputs, in key order as the loader gives
   them (`corerun/workflowcore/report.go:35-43` at daemon-cutover 3e5132c7), are its own head read and its join's input
   `w`. Neither holds the other's attestation key: the outbox writes an `attestation:` key only where the read head
   holds that commit (`daemon/outbox_task_attestations.go:88-106`), and `t`'s head `rt` does not hold `v`'s commit `r`,
   nor `r` hold `rt` (each tester commits on its own branch, `record/plan_tasks.go:24`).

`route_stalls`: after fact 3 `t` and `v` stay passed, every part of their finish holds but the attestation-head fence
(`containsAttestationHeads`: each one's head must hold the other's read head, as the other does not read it), and one
more close changes nothing, effects included. `m` waits on `t` and `v`, which nothing moves. This is `sD` with the merge
task the plan needs (`plan.Supported` refuses two sinks, `plan/validate.go:831-835`).
-/

namespace Workflow.Witnesses.SiblingTesters

open Workflow

def implStep : LineStep :=
  { (default : LineStep) with phase := Implementing, role := Implementer, claim := "i", implements := true }

def testStep : LineStep :=
  { (default : LineStep) with phase := Testing, role := Tester, claim := "q", attests := true }

def mergeStep : LineStep := { (default : LineStep) with phase := Merging, role := Merger, claim := "merger" }

/-- `w` implements, passed at `hw`; the read of its own head stands, having compared the inputs it needs now (none); its
own pull request open at `hw`. -/
def wTask : Task := { (default : Task) with
  id := "w", line := [implStep], «at» := 1, state := TaskPassed, passedHead := "hw", joinedHead := "hw",
  joinedInputs := [{ key := "head:w", head := "hw" }], pullState := PullRequestOpen, pullHead := "hw",
  readComparedKnown := true }

/-- A tester of `w`: needs `w`, runs its test at place 1, its join at `j` holding `w` at `hw`. -/
def tester (id j : String) : Task := { (default : Task) with
  id := id, line := [testStep], «at» := 1, state := TaskRunning, needs := ["w"], joinedHead := j,
  joinedInputs := [{ key := "w", head := "hw" }], joinAttempt := 1 }

/-- `m` needs `t` and `v`, and merges; it has not started. -/
def mTask : Task := { (default : Task) with id := "m", line := [mergeStep], needs := ["t", "v"] }

/-- Before the facts: each tester's run open in generation 3, its report owed. -/
def p0 : State := { (default : State) with
  issue := "L-7", tree := "L-7", generation := 3, owner := "L-7/architect", attests := true, movedAt := 100,
  runningAgentsKnown := true, tasks := [wTask, tester "t" "jt", tester "v" "jv", mTask],
  runs := [{ (default : Run) with task := "w", place := 1, role := Implementer, claim := "i", entry := 1, given := true },
           { (default : Run) with task := "t", place := 1, role := Tester, claim := "q", entry := 2, given := true },
           { (default : Run) with task := "v", place := 1, role := Tester, claim := "q", entry := 3, given := true }],
  openRuns := [{ generation := 3, task := "t", place := 1, role := Tester, claim := "q", entry := 2, retroOpen := false },
               { generation := 3, task := "v", place := 1, role := Tester, claim := "q", entry := 3, retroOpen := false }] }

/-- The close of a fact with no engine acts: `Settle`, then `AgentAvailable` at the generation the `Settle` left. -/
def closeFact (s : State) («at» : Core.Time) : State :=
  let s1 := (step s (NewSettle «at»)).1
  (step s1 (NewAgentAvailable «at» s1.generation)).1

/-- A tester's completion of `entry` at its own `commit`, passing, with the ancestry read the completion route attaches:
its own task, place 1, the entry, join attempt 1, the commit, and the input `w` at `hw`. -/
def testerReport (id : String) (entry : Int64) (commit : String) : Report :=
  { (default : Report) with
    key := id ++ "-1", claim := "q", role := Tester, task := id, generation := 3, serving := 3, entry := entry,
    commit := commit, verdict := VerdictPass, summary := "tested", body := "{}", record := "rec-" ++ id, version := 1,
    session := "s-" ++ id,
    read := { task := id, position := 1, entry := entry, attempt := 1, head := commit,
              inputs := [{ key := "w", head := "hw" }] } }

/-- The engine's answer of the read of task `i`'s own head `own` (`EngineWrite.readAnswer`, `Fact.lean`): its joined
inputs, in key order, are its own head read and its join's input `w`; no `attestation:` key, its head holding no
sibling's commit. Beside it the engine writes the digest of the inputs the read compared (main's `read:<task>`,
cybermonklabs/legion#9982 at 22fa0ba1), which the loader reads back as `readCompared`: the inputs `t` needs now
(`readInputs`). -/
def readAnswer (s : State) (i : Nat) (own : String) : State :=
  let t := s.tasks.getD i default
  let t' := { t with joinedInputs := [{ key := "head:" ++ t.id, head := own }, { key := "w", head := "hw" }],
                     readCompared := (readInputs s t).1, readComparedKnown := true }
  { s with tasks := s.tasks.set i t' }

/-- Fact 1: `t`'s report at `rt`, then its close. -/
def tOut : State × List Effect := step p0 (NewReport 200 (testerReport "t" 2 "rt"))
def p1 : State := closeFact tOut.1 210

/-- Fact 2: `v`'s report at `r`, then its close. -/
def vOut : State × List Effect := step p1 (NewReport 220 (testerReport "v" 3 "r"))
def p2 : State := closeFact vOut.1 230

/-- Fact 3: the engine's answers of both reads, then the close. -/
def p3 : State := closeFact (readAnswer (readAnswer p2 1 "rt") 2 "r") 300

/-- The part of the finish of `t` (`finishAttested`) other than the attestation-head fence. -/
def finishButFence (s : State) (t : Task) : Bool :=
  inputsDone s.tasks t && joinedCurrent s.tasks t && taskAttested s t.id && attesterCovered s t &&
    passedHeadCurrent s t

/-- **The route reaches `TesterMissingAttestationHead` on #10082's copy.** `p0`: each tester runs at its test, its run
open, its report owed. Fact 1 keeps `t`'s pass of `w` at `hw` (read head `rt`) and moves `t` to passed. Fact 2 keeps
`v`'s at `r`; its close makes `w` done and asks the read of both testers' heads. Fact 3 answers the reads; its close
leaves `t` and `v` passed: every part of their finish holds but the fence, which each fails on the other's read head.
One more close changes nothing and emits nothing. `m` has not started, and its needs `t` and `v` are not done. -/
theorem route_stalls :
    ((p0.tasks.getD 1 default).state = TaskRunning ∧ (p0.tasks.getD 1 default).wait = "" ∧
      (p0.tasks.getD 2 default).state = TaskRunning ∧ (p0.tasks.getD 2 default).wait = "") ∧
    (p1.tasks.getD 1 default).state = TaskPassed ∧ (p1.tasks.getD 0 default).state = TaskPassed ∧
    p1.evidence = [{ task := "w", attester := "t", position := 1, entry := 2, attempt := 1, sourceHead := "hw",
                     readHead := "rt", verdict := VerdictPass, report := "rec-t" }] ∧
    (p2.tasks.getD 0 default).state = TaskDone ∧ (p2.tasks.getD 1 default).state = TaskPassed ∧
    (p2.tasks.getD 2 default).state = TaskPassed ∧
    (step vOut.1 (NewSettle 230)).2.map (·.kind) = [EffectReadInputs, EffectReadInputs, EffectEndStep] ∧
    (p3.tasks.getD 1 default).state = TaskPassed ∧ (p3.tasks.getD 2 default).state = TaskPassed ∧
    finishButFence p3 (p3.tasks.getD 1 default) = true ∧ finishButFence p3 (p3.tasks.getD 2 default) = true ∧
    containsAttestationHeads p3 (p3.tasks.getD 1 default) = false ∧
    containsAttestationHeads p3 (p3.tasks.getD 2 default) = false ∧
    returnsLacking p3 (p3.tasks.getD 1 default) = false ∧ rejoinsUnread p3 (p3.tasks.getD 1 default) = false ∧
    closeFact p3 400 = p3 ∧ (step p3 (NewSettle 400)).2 = [] ∧
    (p3.tasks.getD 3 default).state = "" ∧ inputsDone p3.tasks (p3.tasks.getD 3 default) = false := by
  decide +kernel

/-- info: 'Workflow.Witnesses.SiblingTesters.route_stalls' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms route_stalls

end Workflow.Witnesses.SiblingTesters
