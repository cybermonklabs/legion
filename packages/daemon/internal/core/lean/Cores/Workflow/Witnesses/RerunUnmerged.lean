import Cores.Workflow.Faults.ProgressMergedGateWaits
import Cores.Workflow.ProgressCloseCx
import Cores.Workflow.Witnesses.MainGateRoute

namespace Workflow.Witnesses.RerunUnmerged

open Workflow Workflow.Progress
open Workflow.Witnesses.MainGateRoute (exceptionGate)

private def implStep : LineStep :=
  { (default : LineStep) with
    phase := Implementing, role := Implementer, claim := "i", implements := true, type := TypeImplementation }
private def testStep : LineStep :=
  { (default : LineStep) with phase := Testing, role := Tester, claim := "q", attests := true }
private def reviewStep : LineStep :=
  { (default : LineStep) with phase := Reviewing, role := Reviewer, claim := "v", attests := true, type := TypeReview }
private def mergeStep : LineStep :=
  { (default : LineStep) with phase := Merging, role := Merger, claim := "merger" }

def aTask : Task :=
  { (default : Task) with
    id := "a", line := [implStep], «at» := 1, state := TaskPassed, passedHead := "a1",
    joinedHead := "a1", joinedInputs := [{ key := "head:a", head := "a1" }], readComparedKnown := true }
def zTask : Task :=
  { (default : Task) with
    id := "z", line := [testStep], «at» := 1, state := TaskPassed, needs := ["a"],
    passedHead := "hb", joinedHead := "hb", joinedInputs := [{ key := "a", head := "a0" }], joinAttempt := 1 }
def mTask : Task :=
  { (default : Task) with
    id := "m", line := [reviewStep, mergeStep], «at» := 1, state := TaskRunning,
    wait := WaitAttestation, needs := ["a", "z"], joinedHead := "hm",
    joinedInputs := [{ key := "a", head := "a1" }, { key := "head:m", head := "hm" }, { key := "z", head := "hb" }],
    joinAttempt := 1, pullState := PullRequestOpen, pullHead := "hm" }

def initial : State :=
  { (default : State) with
    issue := "L-7", tree := "L-1", generation := 3, owner := "L-1/architect",
    attests := true, movedAt := 200, runningAgentsKnown := true, lastEffect := 4,
    pullRequest := { (default : PullRequest) with
      state := PullRequestOpen, head := "hm", repo := "o/r", number := 12, task := "m", mergeState := "clean" },
    tasks := [aTask, mTask, zTask],
    runs := [{ (default : Run) with task := "a", place := 1, role := Implementer, claim := "i", entry := 1, given := true },
      { (default : Run) with task := "m", place := 1, role := Reviewer, claim := "v", entry := 1, given := true },
      { (default : Run) with task := "z", place := 1, role := Tester, claim := "q", entry := 1, given := true }],
    rows := [{ (default : Row) with
        task := "m", place := 1, role := Reviewer, claim := "v", commit := "hm",
        completed := 200, record := "rec-rev", version := 1, session := "s-rev", summary := "review", report := "{}",
        decision := { (default : ReviewDecision) with state := DecisionApproved, head := "hm", body := "lgtm" } },
      { (default : Row) with
        task := "z", place := 1, role := Tester, claim := "q", commit := "hb",
        verdict := VerdictPass, completed := 150, record := "rec-b", version := 1, session := "s-b",
        summary := "tested", report := "{}" }],
    entries := [{ role := Implementer, entry := 1 }, { role := Tester, entry := 1 }, { role := Reviewer, entry := 1 }],
    evidence := [
      { task := "a", attester := "m", position := 1, entry := 1, attempt := 1, sourceHead := "a1", readHead := "hm",
        verdict := VerdictPass, report := "rec-rev" },
      { task := "a", attester := "z", position := 1, entry := 1, attempt := 1, sourceHead := "a0", readHead := "hb",
        verdict := VerdictPass, report := "rec-b" }] }

def merged (s : State) : State :=
  { s with
    pullRequest := { s.pullRequest with state := PullRequestMerged },
    tasks := s.tasks.set 1 { (s.tasks.getD 1 default) with pullState := PullRequestMerged } }

def firstFact (stepFn : State → Event → State × List Effect) : State :=
  factOf stepFn initial [.write (merged initial)] 300 [] []

def exceptionStep : State → Event → State × List Effect := Faults.ProgressMergedGateWaits.stepGate exceptionGate

def owedOf (s : State) (task : String) : Core.EffectID :=
  ((s.owed.filter (·.task == task)).headD default).effect

def zRun (entry : Int64) : OpenRun :=
  { generation := 3, task := "z", place := 1, role := Tester, claim := "q", entry, retroOpen := false }

def aRun (entry : Int64) : OpenRun :=
  { generation := 3, task := "a", place := 1, role := Implementer, claim := "i", entry, retroOpen := false }

def testerReport (key : String) (entry attempt : Int64) (commit verdict : String) (failed : List String)
    (aHead : String) : Report :=
  { (default : Report) with
    key, claim := "q", role := Tester, task := "z", generation := 3, serving := 3, entry, commit, verdict,
    failedTasks := failed, summary := "tested", body := "{}", record := "rec-" ++ key,
    version := 1, session := "s-b",
    read := { task := "z", position := 1, entry, attempt, head := commit, inputs := [{ key := "a", head := aHead }] } }

def implReport : Report :=
  { (default : Report) with
    key := "impl-2", claim := "i", role := Implementer, task := "a", generation := 3, serving := 3, entry := 2,
    commit := "a2", summary := "fixed", body := "{\"impl\":2}", record := "rec-impl",
    version := 1, session := "s-impl" }

def joinFact (stepFn : State → Event → State × List Effect) (s : State) (head inputHead : String)
    («at» : Core.Time) : State :=
  let z := { (s.tasks.getD 2 default) with
    wait := "", joinedHead := head, joinedInputs := [{ key := "a", head := inputHead }] }
  let s := { s with tasks := s.tasks.set 2 z }
  let start : Owe := { (default : Owe) with claim := "q", role := Tester, task := "z", place := 1, phase := Testing }
  closeFact stepFn (stepFn s (NewAwaitAgent «at» start)).1 («at» + 10) [] []

def secondPull : PullRequest :=
  { (default : PullRequest) with state := PullRequestOpen, head := "a2", repo := "o/r", number := 13, task := "a" }

def runRouteFrom (stepFn : State → Event → State × List Effect) (s0 : State) : List State :=
  let s1 := factOf stepFn s0 [.write (merged s0)] 300 [] []
  let s2 := joinFact stepFn s1 "jb2" "a1" 310
  let s3 := closeFact stepFn (stepFn (runActs stepFn s2
      [.write { s2 with openRuns := s2.openRuns ++ [zRun 2] }, .event (NewDelivered 320 (owedOf s2 "z"))])
    (NewReport 330 (testerReport "b-2" 2 2 "hb2" VerdictFail ["a"] "a1"))).1 340 [] []
  let s3p := (stepFn s3 (NewPullRequest 350 { task := "a", pullRequest := secondPull, own := true, tells := true })).1
  let s4 := closeFact stepFn (stepFn (runActs stepFn s3p
      [.write { s3p with openRuns := s3p.openRuns ++ [aRun 2] }, .event (NewDelivered 400 (owedOf s3p "a"))])
    (NewReport 410 implReport)).1 420 [] []
  let a := { (s4.tasks.getD 0 default) with
    joinedInputs := [{ key := "head:a", head := "a2" }],
    readCompared := (readInputs s4 (s4.tasks.getD 0 default)).1, readComparedKnown := true }
  let s5 := joinFact stepFn { s4 with tasks := s4.tasks.set 0 a } "jb3" "a2" 500
  let s6 := closeFact stepFn (stepFn (runActs stepFn s5
      [.write { s5 with openRuns := s5.openRuns ++ [zRun 3] }, .event (NewDelivered 520 (owedOf s5 "z"))])
    (NewReport 530 (testerReport "b-3" 3 3 "hb3" VerdictPass [] "a2"))).1 540 [] []
  [s1, s2, s3, s3p, s4, s5, s6]

def runRoute (stepFn : State → Event → State × List Effect) : List State := runRouteFrom stepFn initial

def doneTester : Task :=
  { (default : Task) with
    id := "zz", line := [{ testStep with claim := "q2" }], «at» := 1, state := TaskDone,
    needs := ["a"], passedHead := "hc", joinedHead := "hc", joinedInputs := [{ key := "a", head := "a1" }],
    joinAttempt := 1 }

def guardedInitial : State :=
  { initial with
    tasks := [aTask, { mTask with
      needs := ["a", "z", "zz"], joinedInputs := mTask.joinedInputs ++ [{ key := "zz", head := "hc" }] },
      zTask, doneTester],
    evidence := initial.evidence ++ [
      { task := "a", attester := "zz", position := 1, entry := 1, attempt := 1,
        sourceHead := "a1", readHead := "hc", verdict := VerdictPass, report := "rec-c" }] }

def onMainInitial : State :=
  { initial with tasks := [{ aTask with state := TaskDone }, mTask, { zTask with passedHeadOnMain := true }] }

def onMainFirst : State := factOf step onMainInitial [.write (merged onMainInitial)] 300 [] []
def onMainJoined : State := joinFact step onMainFirst "jb2" "a1" 310
def onMainFailure : State × List Effect :=
  step (runActs step onMainJoined
    [.write { onMainJoined with openRuns := onMainJoined.openRuns ++ [zRun 2] },
     .event (NewDelivered 320 (owedOf onMainJoined "z"))])
    (NewReport 330 (testerReport "b-2" 2 2 "hb2" VerdictFail ["a"] "a1"))

/-- The gate admits the passed on-main tester, whose subsequent failure is refused. -/
theorem b_on_main_attester_cannot_fail :
    ((merged onMainInitial).tasks.getD 2 default).state = TaskPassed ∧
      onMain ((merged onMainInitial).tasks.getD 2 default) = true ∧
      attesterCovered (merged onMainInitial) ((merged onMainInitial).tasks.getD 2 default) = false ∧
      (onMainFirst.tasks.getD 1 default).state = TaskVerifying ∧
      (onMainFirst.tasks.getD 2 default).wait = WaitJoin ∧
      (onMainFailure.2.map fun e => (e.kind, e.refuse.code)) = [(EffectRefuse, "FAILED_INPUTS_ON_MAIN")] := by
  decide +kernel

/-- The passed off-main input holds the merge before the tester rejoins. -/
theorem second_pull_gate_stays_shut :
    ((firstFact step).tasks.getD 1 default).state ≠ TaskVerifying := by
  decide +kernel

/-- The superseded on-main exception admits the merge on the same first fact. -/
theorem exception_takes_merge :
    ((firstFact exceptionStep).tasks.getD 1 default).state = TaskVerifying := by
  decide +kernel

/-- The merge does not verify along the second-pull route under the copy's gate. -/
theorem second_pull_route :
    (runRoute step).all (fun s => (s.tasks.getD 1 default).state != TaskVerifying) = true := by
  decide +kernel

/-- The exception reaches verifying and the input later passes at a new head. -/
theorem exception_second_pull_route :
    let last := (runRoute exceptionStep).getD 6 default
    (last.tasks.getD 1 default).state = TaskVerifying ∧
      (last.tasks.getD 0 default).state = TaskPassed ∧ (last.tasks.getD 0 default).passedHead = "a2" := by
  decide +kernel

/-- The additional done tester does not let the off-main input through the gate. -/
theorem guarded_route_gate_stays_shut :
    (runRouteFrom step guardedInitial).all (fun s => (s.tasks.getD 1 default).state != TaskVerifying) = true := by
  decide +kernel

/-- The exception admits the merge while the done tester's evidence becomes stale. -/
theorem guarded_exception_route :
    let last := (runRouteFrom exceptionStep guardedInitial).getD 6 default
    (last.tasks.getD 1 default).state = TaskVerifying ∧
      (last.tasks.getD 3 default).state = TaskDone ∧
      attesterCovered last (last.tasks.getD 3 default) = false := by
  decide +kernel

def stuck : State :=
  { Stalls.mainGate with
    tasks := [Stalls.gateInput, { Stalls.mainMerge with
      joinedInputs := [{ key := "head:m", head := "hm" }, { key := "t", head := "h0" }] }] }

/-- The waiting rejoin takes the on-main merge task when its join is stale. -/
theorem stuck_rejoins :
    onMain (stuck.tasks.getD 1 default) = true ∧
      ((closeFact step stuck 600 [] []).tasks.getD 1 default).wait = WaitJoin := by
  decide +kernel

/-- Waiting at a merge gate gives a next move through any unfinished task with a next move. -/
theorem wait_progresses {reaches : Notice → Prop} {s : State} {t u : Task}
    (ha : Attesting t) (hm : merges t = true) (hw : t.wait = WaitAttestation)
    (hu : u ∈ s.tasks) (hne : u.id ≠ t.id) (hfin : Finished u = false)
    (hmove : NextMove reaches s u) : NextMove reaches s t :=
  NextMove.waitsOn ha (WaitsFor.gate hm hw hu hne hfin) hmove

/-- The route with Go's gate ends without a finished uncovered attester. -/
theorem second_pull_no_uncovered :
    ¬ Close.FinishedAttesterUncovered ((runRoute step).getD 6 default) :=
  Close.Cx.not_finishedAttesterUncovered (by decide +kernel)

/--
info: 'Workflow.Witnesses.RerunUnmerged.second_pull_gate_stays_shut' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms second_pull_gate_stays_shut
/-- info: 'Workflow.Witnesses.RerunUnmerged.exception_takes_merge' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms exception_takes_merge
/-- info: 'Workflow.Witnesses.RerunUnmerged.second_pull_route' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms second_pull_route
/--
info: 'Workflow.Witnesses.RerunUnmerged.exception_second_pull_route' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms exception_second_pull_route
/-- info: 'Workflow.Witnesses.RerunUnmerged.stuck_rejoins' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms stuck_rejoins
/-- info: 'Workflow.Witnesses.RerunUnmerged.wait_progresses' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms wait_progresses
/-- info: 'Workflow.Witnesses.RerunUnmerged.second_pull_no_uncovered' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms second_pull_no_uncovered
/--
info: 'Workflow.Witnesses.RerunUnmerged.guarded_route_gate_stays_shut' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms guarded_route_gate_stays_shut
/-- info: 'Workflow.Witnesses.RerunUnmerged.guarded_exception_route' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms guarded_exception_route
/--
info: 'Workflow.Witnesses.RerunUnmerged.b_on_main_attester_cannot_fail' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms b_on_main_attester_cannot_fail

end Workflow.Witnesses.RerunUnmerged
