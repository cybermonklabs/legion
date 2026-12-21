import Cores.Workflow.Fact

/-! The actual fact inputs shared by the finished-attester reachability witnesses. -/

namespace Workflow.Witnesses.ReachFinishedOnMain

open Workflow.Progress

private def staleTraceImpl : LineStep :=
  { (default : LineStep) with phase := Implementing, role := Implementer, claim := "i", implements := true }

def testB : LineStep :=
  { (default : LineStep) with phase := Testing, role := Tester, claim := "q", attests := true, type := TypeTesting }
def testC : LineStep :=
  { (default : LineStep) with phase := Testing, role := Tester, claim := "qc", attests := true, type := TypeTesting }

/-- `a`: implements, done at `h0`; the read of its own head stands. -/
def aTask : Task :=
  { (default : Task) with
    id := "a", line := [staleTraceImpl], «at» := 1, state := TaskDone, passedHead := "h0", joinedHead := "h0",
    joinedInputs := [{ key := "head:a", head := "h0" }], readComparedKnown := true }
/-- `b`: tests `a`, done at `hb`, the read of its own head standing; its own pull request open at `hb`. -/
def bTask : Task :=
  { (default : Task) with
    id := "b", line := [testB], «at» := 1, state := TaskDone, needs := ["a"], passedHead := "hb", joinedHead := "hb",
    joinedInputs := [{ key := "a", head := "h0" }, { key := "head:b", head := "hb" }], joinAttempt := 1,
    pullState := PullRequestOpen, pullHead := "hb", readCompared := [{ key := "a", head := "h0" }],
    readComparedKnown := true }
/-- `c`: tests `a`, needs `a` and `b`; joined at `hc0` at its second join attempt; at its test. -/
def cTask : Task :=
  { (default : Task) with
    id := "c", line := [testC], «at» := 1, state := TaskRunning, needs := ["a", "b"], joinedHead := "hc0",
    joinedInputs := [{ key := "a", head := "h0" }, { key := "b", head := "hb" }], joinAttempt := 2 }

/-- `b`'s pass of `a` at `h0`, read at `hb`. -/
def bPassA : Attestation :=
  { (default : Attestation) with
    task := "a", attester := "b", position := 1, entry := 1, attempt := 1, sourceHead := "h0", readHead := "hb",
    verdict := VerdictPass, report := "rec-b" }
/-- `c`'s earlier pass of `a` at `h0`, at its first join attempt, read at `hc`. -/
def cPassA0 : Attestation :=
  { (default : Attestation) with
    task := "a", attester := "c", position := 1, entry := 2, attempt := 1, sourceHead := "h0", readHead := "hc",
    verdict := VerdictPass, report := "rec-c1" }

def cRun : OpenRun :=
  { (default : OpenRun) with generation := 3, task := "c", place := 1, role := Tester, claim := "qc", entry := 3 }

def r0 : State :=
  { (default : State) with
    issue := "L-7", tree := "L-1", generation := 3, owner := "L-1/architect", attests := true, movedAt := 100,
    runningAgentsKnown := true, lastEffect := 9, tasks := [aTask, bTask, cTask],
    pullRequest := { (default : PullRequest) with state := PullRequestOpen, head := "hp", repo := "o/r", number := 12 },
    evidence := [bPassA, cPassA0],
    runs := [{ (default : Run) with task := "a", place := 1, role := Implementer, claim := "i", entry := 1, given := true },
             { (default : Run) with task := "b", place := 1, role := Tester, claim := "q", entry := 1, given := true },
             { (default : Run) with task := "c", place := 1, role := Tester, claim := "qc", entry := 3, given := true }],
    entries := [{ role := Implementer, entry := 1 }, { role := Tester, entry := 3 }],
    openRuns := [cRun] }

/-- The plan's needs: `a` below `b`, both below `c`. -/
def rank (id : String) : Nat := if id == "a" then 0 else if id == "b" then 1 else 2

def cFail : Report :=
  { (default : Report) with
    key := "test-c3", claim := "qc", role := Tester, task := "c", generation := 3, serving := 3, entry := 3,
    commit := "hc0", verdict := VerdictFail, summary := "a fails", body := "{\"test\":3}",
    record := "rec-c3", version := 1, session := "s-c" }

def acts1 : List Act := [.event (NewReport 200 cFail)]

def mergedTasks (s : State) : List Task :=
  s.tasks.set 1 { (s.tasks.getD 1 default) with pullState := PullRequestMerged }
def mergedB (s : State) : State := { s with tasks := mergedTasks s }

def acts2 (s : State) : List Act := [.write (mergedB s)]

def aRun : OpenRun :=
  { (default : OpenRun) with generation := 3, task := "a", place := 1, role := Implementer, claim := "i", entry := 2 }
def startedA (s : State) : State := { s with openRuns := s.openRuns ++ [aRun] }

def aReport : Report :=
  { (default : Report) with
    key := "impl-a2", claim := "i", role := Implementer, task := "a", generation := 3, serving := 3, entry := 2,
    commit := "h1", summary := "fixed", body := "{\"impl\":2}", record := "rec-a2",
    version := 1, session := "s-a" }

/-- The run's start, the delivery of `a`'s owed start, and the implementer's report. -/
def acts3 (s : State) : List Act :=
  [.write (startedA s), .event (NewDelivered 400 (s.owed.headD default).effect), .event (NewReport 410 aReport)]

def answer : List Input := [{ key := "head:a", head := "h1" }]
def readOf (s : State) : State := withTask s 0 (answeredTask s (s.tasks.getD 0 default) answer "d-a" "c-a")

def acts4 (s : State) : List Act := [.write (readOf s)]

def joinedC (s : State) : State :=
  withTask s 2 { (s.tasks.getD 2 default) with
    wait := "", joinedHead := "hc1", joinedInputs := [{ key := "a", head := "h1" }, { key := "b", head := "hb" }] }
def startedC (s : State) : State := { s with openRuns := s.openRuns ++ [cRun] }

def cPass : Report :=
  { (default : Report) with
    key := "test-c4", claim := "qc", role := Tester, task := "c", generation := 3, serving := 3, entry := 3,
    commit := "hc1", verdict := VerdictPass, summary := "a passes", body := "{\"test\":4}",
    record := "rec-c4", version := 2, session := "s-c" }

def acts5 (s : State) : List Act :=
  [.write (joinedC s), .write (startedC (joinedC s)), .event (NewReport 600 cPass)]

end Workflow.Witnesses.ReachFinishedOnMain
