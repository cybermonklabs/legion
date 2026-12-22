import Cores.Workflow.ProgressClose

open Workflow Workflow.Progress Workflow.Progress.Close

namespace Workflow.Witnesses.ReachMergeMissing

def implStep : LineStep :=
  { (default : LineStep) with
    phase := Implementing, role := Implementer, claim := "i", implements := true, type := TypeImplementation }
def testV : LineStep :=
  { (default : LineStep) with phase := Testing, role := Tester, claim := "q", attests := true, type := TypeTesting }
def xStep : LineStep := { (default : LineStep) with phase := StepPhase, role := "auditor", claim := "x" }
def testT : LineStep :=
  { (default : LineStep) with phase := Testing, role := Tester, claim := "qt", attests := true, type := TypeTesting }
def mergeStep : LineStep := { (default : LineStep) with phase := Merging, role := Merger, claim := "merger" }

def wTask : Task :=
  { (default : Task) with
    id := "w", line := [implStep], «at» := 1, state := TaskDone, passedHead := "hw", joinedHead := "hw",
    joinedInputs := [{ key := "head:w", head := "hw" }], readComparedKnown := true }
def vTask : Task :=
  { (default : Task) with
    id := "v", line := [testV, xStep], «at» := 2, state := TaskDone, needs := ["w"], passedHead := "hv",
    joinedHead := "hv", joinedInputs := [{ key := "head:v", head := "hv" }, { key := "w", head := "hw" }],
    readCompared := [{ key := "w", head := "hw" }], readComparedKnown := true }
def tTask : Task :=
  { (default : Task) with
    id := "t", line := [testT, mergeStep], «at» := 1, state := TaskRunning, needs := ["w", "v"], joinedHead := "h",
    joinedInputs := [{ key := "v", head := "hv" }, { key := "w", head := "hw" }], joinAttempt := 1,
    pullState := PullRequestOpen, pullHead := "h", pullRepo := "o/r", pullNumber := 13 }
def vPassW : Attestation :=
  { (default : Attestation) with
    task := "w", attester := "v", position := 1, entry := 1, sourceHead := "hw", readHead := "r", verdict := VerdictPass,
    report := "rec-v" }
def tRun : OpenRun :=
  { (default : OpenRun) with generation := 3, task := "t", place := 1, role := Tester, claim := "qt", entry := 2 }
def r0 : State :=
  { (default : State) with
    issue := "L-7", tree := "L-1", generation := 3, owner := "L-1/architect", attests := true, movedAt := 100,
    runningAgentsKnown := true, lastEffect := 9, tasks := [wTask, vTask, tTask],
    pullRequest := { (default : PullRequest) with state := PullRequestOpen, head := "hp", repo := "o/r", number := 12 },
    evidence := [vPassW],
    runs := [{ (default : Run) with task := "w", place := 1, role := Implementer, claim := "i", entry := 1, given := true },
             { (default : Run) with task := "v", place := 1, role := Tester, claim := "q", entry := 1, given := true },
             { (default : Run) with task := "v", place := 2, role := "auditor", claim := "x", entry := 1, given := true },
             { (default : Run) with task := "t", place := 1, role := Tester, claim := "qt", entry := 2, given := true }],
    entries := [{ role := "auditor", entry := 1 }, { role := Implementer, entry := 1 }, { role := Tester, entry := 2 }],
    openRuns := [tRun] }
def tReport : Report :=
  { (default : Report) with
    key := "test-t2", claim := "qt", role := Tester, task := "t", generation := 3, serving := 3, entry := 2,
    commit := "h", verdict := VerdictPass, summary := "t passes", body := "{\"test\":2}",
    record := "rec-t", version := 1, session := "s-t" }
def acts1 : List Act := [.event (NewReport 200 tReport)]
def r1 : State := factOf step r0 acts1 210 [] []
def answer : List Input := [{ key := "head:t", head := "h" }, { key := "v", head := "hv" }, { key := "w", head := "hw" }]
def readOf (s : State) (inputs : List Input) : State :=
  withTask s 2 (answeredTask s (s.tasks.getD 2 default) inputs "d-t" "c-t")
def acts2 (s : State) : List Act := [.write (readOf s answer)]
def r2 : State := factOf step r1 (acts2 r1) 300 [] []
def full : List Input :=
  [{ key := "attestation:w:v:1", head := "r" }, { key := "head:t", head := "h" }, { key := "v", head := "hv" },
   { key := "w", head := "hw" }]
def r2full : State := factOf step r1 [.write (readOf r1 full)] 300 [] []

#eval if decide ((r2full.tasks.getD 2 default).«at» = 2 ∧ (r2full.tasks.getD 2 default).wait = "") then
  "CONTROL_FULL_PASS"
else
  "CONTROL_FULL_FAIL"

theorem route_stalls :
    ¬ ((r2.tasks.getD 2 default).wait = WaitAttestation ∧
      closeFact step r2 400 [] [] = r2 ∧ MergeMissingAttestationHead r2) := by
  decide +kernel

end Workflow.Witnesses.ReachMergeMissing
