import Cores.Workflow.Step

namespace Workflow.Witnesses.DoneRerunWindow

open Workflow

def implA : LineStep :=
  { (default : LineStep) with phase := Implementing, role := Implementer, claim := "ia", implements := true }
def implB : LineStep :=
  { (default : LineStep) with phase := Implementing, role := Implementer, claim := "ib", implements := true }
def cStep : LineStep := { (default : LineStep) with phase := Testing, role := Tester, claim := "c", attests := true }
def kStep : LineStep := { (default : LineStep) with phase := Testing, role := Tester, claim := "q", attests := true }
def mStep : LineStep := { (default : LineStep) with phase := Testing, role := Tester, claim := "t", attests := true }
def mergeStep : LineStep := { (default : LineStep) with phase := Merging, role := Merger, claim := "merger" }

def aT : Task :=
  { (default : Task) with
    id := "a", line := [implA], «at» := 1, state := TaskPassed,
    passedHead := "a1", joinedHead := "a1", joinedInputs := [{ key := "head:a", head := "a1" }],
    readComparedKnown := true, pullState := PullRequestMerged, pullHead := "a1" }

def bT : Task :=
  { (default : Task) with
    id := "b", line := [implB], «at» := 1, state := TaskDone,
    passedHead := "b1", joinedHead := "b1", joinedInputs := [{ key := "head:b", head := "b1" }],
    readComparedKnown := true }

def cT : Task :=
  { (default : Task) with
    id := "c", line := [cStep], «at» := 1, state := TaskRunning,
    wait := WaitAttestation, needs := ["a"], passedHead := "hc", joinedHead := "hc",
    joinedInputs := [{ key := "a", head := "a1" }, { key := "head:c", head := "hc" }],
    readCompared := [{ key := "a", head := "a1" }], readComparedKnown := true,
    pullState := PullRequestMerged, pullHead := "hc" }

def kT : Task :=
  { (default : Task) with
    id := "k", line := [kStep], «at» := 1, state := TaskDone, needs := ["b", "c"],
    passedHead := "hk", joinedHead := "hk",
    joinedInputs := [{ key := "a", head := "a0" }, { key := "b", head := "b1" }, { key := "c", head := "" }],
    joinAttempt := 1 }

def mIns : List Input :=
  [{ key := "a", head := "a1" }, { key := "attestation:a:c:1", head := "hc" },
   { key := "attestation:b:k:1", head := "hk" }, { key := "b", head := "b1" }, { key := "k", head := "hk" }]

def mT : Task :=
  { (default : Task) with
    id := "m", line := [mStep, mergeStep], «at» := 1, state := TaskRunning,
    wait := WaitAttestation, needs := ["k"], joinedHead := "hm",
    joinedInputs := [{ key := "a", head := "a1" }, { key := "attestation:a:c:1", head := "hc" },
      { key := "attestation:b:k:1", head := "hk" }, { key := "b", head := "b1" }, { key := "head:m", head := "hm" },
      { key := "k", head := "hk" }],
    readCompared := mIns, readComparedKnown := true, joinAttempt := 1,
    pullState := PullRequestOpen, pullHead := "hm" }

def ev (task attester src read verdict : String) : Attestation :=
  { task, attester, position := 1, entry := 1, attempt := 1, sourceHead := src, readHead := read, verdict,
    report := "rec-" ++ attester }

def w0 : State :=
  { (default : State) with
    issue := "L-7", tree := "L-1", generation := 3, owner := "L-1/architect", attests := true, movedAt := 100,
    runningAgentsKnown := true, lastEffect := 4,
    pullRequest := { (default : PullRequest) with
                     state := PullRequestOpen, head := "hm", repo := "o/r", number := 12, task := "m" },
    tasks := [aT, bT, cT, kT, mT],
    runs := [{ (default : Run) with task := "a", place := 1, role := Implementer, claim := "ia", entry := 1, given := true },
             { (default : Run) with task := "b", place := 1, role := Implementer, claim := "ib", entry := 1, given := true },
             { (default : Run) with task := "c", place := 1, role := Tester, claim := "c", entry := 1, given := true },
             { (default : Run) with task := "k", place := 1, role := Tester, claim := "q", entry := 1, given := true },
             { (default : Run) with task := "m", place := 1, role := Tester, claim := "t", entry := 1, given := true }],
    rows := [{ (default : Row) with task := "c", place := 1, role := Tester, claim := "c", commit := "hc", completed := 200, verdict := VerdictPass, record := "rec-c", version := 1 },
             { (default : Row) with task := "k", place := 1, role := Tester, claim := "q", commit := "hk", completed := 150, verdict := VerdictPass, record := "rec-k", version := 1 },
             { (default : Row) with task := "m", place := 1, role := Tester, claim := "t", commit := "hm", completed := 210, verdict := VerdictPass, record := "rec-m", version := 1 }],
    entries := [{ role := Implementer, entry := 1 }, { role := Tester, entry := 1 }],
    evidence := [ev "a" "c" "a1" "hc" VerdictPass, ev "a" "k" "a0" "hk" VerdictPass,
                 ev "a" "m" "a1" "hm" VerdictPass, ev "b" "k" "b1" "hk" VerdictPass,
                 ev "b" "m" "b1" "hm" VerdictPass] }

/-- The old done-rerun predicate, local because the base has not yet ported it. -/
def staleAt (s : State) (t : Task) (p : Int64) (id : String) : Bool :=
  !(evidenceOf s.evidence id t.id p).2 ||
    (evidenceOf s.evidence id t.id p).1.sourceHead != (taskOf s.tasks id).1.passedHead ||
    (evidenceOf s.evidence id t.id p).1.verdict != VerdictPass

def stale (s : State) (t : Task) : Bool :=
  (List.range t.line.length).any fun k =>
    isStepPlace t (Int64.ofNat (k + 1)) &&
      (attestedInputs s t (Int64.ofNat (k + 1))).any (staleAt s t (Int64.ofNat (k + 1)))

def rerunsDone (s : State) (t : Task) : Bool :=
  t.state == TaskDone && !implements t && (joinInputs s.tasks t).2 &&
    (stepAt t (firstAttesting t)).2 && stale s t &&
    !s.outOfWorkflow && !s.tasks.any (fun u => u.state == TaskVerifying)

def rerunStep (s0 : State) (st : Stepping) (t : Task) : Stepping :=
  if rerunsDone s0 t then rejoinAttester st (taskIndex st.s.tasks t.id).1 else st

def rerunDone (st : Stepping) : Stepping :=
  if (!st.s.attests || st.s.lingers) = true then st
  else st.s.tasks.foldl (rerunStep st.s) st

def start : Stepping := { s := w0, effects := [], «at» := 300 }
def firstPass : Stepping := settlePass (rerunDone start)
def secondPass : Stepping := settlePass (rerunDone firstPass)

def currentMIns : List Input :=
  [{ key := "a", head := "a1" }, { key := "attestation:a:c:1", head := "hc" },
   { key := "attestation:a:k:1", head := "hk" }, { key := "attestation:b:k:1", head := "hk" },
   { key := "b", head := "b1" }, { key := "k", head := "hk" }]

def currentM : Task :=
  { mT with
    joinedInputs := [{ key := "a", head := "a1" }, { key := "attestation:a:c:1", head := "hc" },
      { key := "attestation:a:k:1", head := "hk" }, { key := "attestation:b:k:1", head := "hk" },
      { key := "b", head := "b1" }, { key := "head:m", head := "hm" }, { key := "k", head := "hk" }],
    readCompared := currentMIns }

def current : State :=
  { w0 with
    tasks := w0.tasks.set 4 currentM,
    evidence := w0.evidence.set 1 (ev "a" "k" "a1" "hk" VerdictPass) }

def currentStart : Stepping := { s := current, effects := [], «at» := 300 }
def currentPass : Stepping := settlePass (rerunDone currentStart)

def outside : Stepping := { firstPass with s.outOfWorkflow := true }
def verifying : Stepping :=
  { firstPass with
    s.tasks := firstPass.s.tasks.set 4 { (firstPass.s.tasks.getD 4 default) with state := TaskVerifying } }


end Workflow.Witnesses.DoneRerunWindow
