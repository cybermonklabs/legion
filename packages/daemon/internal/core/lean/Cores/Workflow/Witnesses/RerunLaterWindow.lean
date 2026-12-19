import Cores.Workflow.Witnesses.GateFixes

/-!
# RerunLater's window under Go's gate (INFRA-6532)

`Faults/RerunLater.gate_before_later_rerun` names a limit of guard (b): a done tester whose join turns ready in the pass
that opens the merge's gate is rerun only in a later pass, after the merge task moved on. Fix (B) of
`Witnesses/GateFixes.lean` keeps Go's gate (`goGate`), which is the copy's gate for a task off main, so the window is
open under (B). This module runs it to its end on the copy's step over Go's gate (`GateFixes.stepB`).

Fixture `w0`: `a` implements, passed at `a1`, on main by its own pull request; `b` implements, done at `b1`, off main;
`c` tests `a`, waits for its attestation with its work standing, on main by its own pull request; `k` tests `a` and
`b` (needs `b` and `c`), done, its evidence of `a` at `a0` (stale) and of `b` at `b1` (current), its join not ready
while `c` runs; `m` tests `a` and `b` (needs `k`), then merges; it waits at its gate, covered, its own pull request #12
open.

* Fact 1 (the close): `c` moves on to passed; `m`'s gate reads every other task finished (`a` and `c` on main, `b` and
  `k` done), so `m` moves on to its merge, the merger owed. The next pass reruns `k` (`window_opens`).
* Facts 2-3: `k`'s join is answered and its rerun fails `b` (off main, so the failure is kept); `b` goes back to its
  implementation, its start owed; `k` waits for its attestation; `m` stays at its merge (`input_returns`). `m` does not
  wait for `b` at its gate: it passed the gate in fact 1.
* Fact 4: the merge lands and the engine takes it (`mergedTake`: GitHub's write of #12 merged and the engine's move of
  `m` to verifying, `EngineWrite.gitHub` then `engineMove`'s verifying branch, `Fact.lean:765-792`, whose premises do
  not read the other tasks) while `b` runs (`merge_taken_while_input_runs`).
* Facts 5-7: `b`'s own pull request #13 opens at `b2` and its completion there passes it; its read is answered; `k`'s
  rerun passes `b` at `b2`. The end `w7` holds `FinishedAttesterUncovered` with `m`, verifying, as the attester of `b`;
  no task has a next move; the close leaves `w7` as it is (`window_stall`).

Control (`window_control_moves`): where `b` passes again before the merge lands, `m` is rejoined once `k` passes (its
join is stale) and never verifies.

Go at #10082's head b67fe176 does not open the window: its `settleAttestations` reruns no done attester
(`core/workflow/attest.go:1012-1043`: only a passed or running attester whose join is stale is rejoined), and after Go's
gate opens every other task is done or stands on main, and a task on main cannot fail anything (`ownOnMainFailure`,
`attest.go:257`, refused at `:595`). With the stale-evidence follow-up ported, Go's merge's move while `b` runs writes
no own state verifying (`workflow/line.go:592-604`), so its loader reads `m` as done (`corerun/workflowcore/line.go:213-217`)
and the done-attester rerun takes it.
-/

namespace Workflow.Witnesses.RerunLaterWindow

open Workflow Workflow.Progress Workflow.Progress.Close
open Workflow.Witnesses.GateFixes (stepB)
open Workflow.Witnesses.RerunUnmerged (owedOf)

def implA : LineStep :=
  { (default : LineStep) with phase := Implementing, role := Implementer, claim := "ia", implements := true }
def implB : LineStep :=
  { (default : LineStep) with phase := Implementing, role := Implementer, claim := "ib", implements := true }
def cStep : LineStep := { (default : LineStep) with phase := Testing, role := Tester, claim := "c", attests := true }
def kStep : LineStep := { (default : LineStep) with phase := Testing, role := Tester, claim := "q", attests := true }
def mStep : LineStep := { (default : LineStep) with phase := Testing, role := Tester, claim := "t", attests := true }
def mergeStep : LineStep := { (default : LineStep) with phase := Merging, role := Merger, claim := "merger" }

/-- `a`: implements, passed at `a1`, its own head read, on main by its own pull request. -/
def aT : Task :=
  { (default : Task) with
    id := "a"
    line := [implA]
    «at» := 1
    state := TaskPassed
    passedHead := "a1"
    joinedHead := "a1"
    joinedInputs := [{ key := "head:a", head := "a1" }]
    readComparedKnown := true
    pullState := PullRequestMerged
    pullHead := "a1" }

/-- `b`: implements, done at `b1`, its own head read, off main. -/
def bT : Task :=
  { (default : Task) with
    id := "b"
    line := [implB]
    «at» := 1
    state := TaskDone
    passedHead := "b1"
    joinedHead := "b1"
    joinedInputs := [{ key := "head:b", head := "b1" }]
    readComparedKnown := true }

/-- `c`: tests `a`, waits for its attestation with its work standing, its own head read, on main by its own pull
request. -/
def cT : Task :=
  { (default : Task) with
    id := "c"
    line := [cStep]
    «at» := 1
    state := TaskRunning
    wait := WaitAttestation
    needs := ["a"]
    passedHead := "hc"
    joinedHead := "hc"
    joinedInputs := [{ key := "a", head := "a1" }, { key := "head:c", head := "hc" }]
    readCompared := [{ key := "a", head := "a1" }]
    readComparedKnown := true
    pullState := PullRequestMerged
    pullHead := "hc" }

/-- `k`: tests `a` and `b`, needs `b` and `c`, done; its join is not ready while `c` runs. -/
def kT : Task :=
  { (default : Task) with
    id := "k"
    line := [kStep]
    «at» := 1
    state := TaskDone
    needs := ["b", "c"]
    passedHead := "hk"
    joinedHead := "hk"
    joinedInputs := [{ key := "a", head := "a0" }, { key := "b", head := "b1" }, { key := "c", head := "" }]
    joinAttempt := 1 }

/-- What `m`'s read compared: its join's inputs and the attestation heads its gate needs. -/
def mIns : List Input :=
  [{ key := "a", head := "a1" }, { key := "attestation:a:c:1", head := "hc" }, { key := "attestation:b:k:1", head := "hk" },
   { key := "b", head := "b1" }, { key := "k", head := "hk" }]

/-- `m`: tests `a` and `b`, needs `k`, then merges; waits at its gate, its read standing, its own pull request open. -/
def mT : Task :=
  { (default : Task) with
    id := "m"
    line := [mStep, mergeStep]
    «at» := 1
    state := TaskRunning
    wait := WaitAttestation
    needs := ["k"]
    joinedHead := "hm"
    joinedInputs := [{ key := "a", head := "a1" }, { key := "attestation:a:c:1", head := "hc" },
      { key := "attestation:b:k:1", head := "hk" }, { key := "b", head := "b1" }, { key := "head:m", head := "hm" },
      { key := "k", head := "hk" }]
    readCompared := mIns
    readComparedKnown := true
    joinAttempt := 1
    pullState := PullRequestOpen
    pullHead := "hm" }

def mPull : PullRequest :=
  { (default : PullRequest) with state := PullRequestOpen, head := "hm", repo := "o/r", number := 12, task := "m" }

def ev (task attester src read verdict : String) : Attestation :=
  { task, attester, position := 1, entry := 1, attempt := 1, sourceHead := src, readHead := read, verdict,
    report := "rec-" ++ attester }

def w0 : State :=
  { (default : State) with
    issue := "L-7", tree := "L-1", generation := 3, owner := "L-1/architect", attests := true, movedAt := 100,
    runningAgentsKnown := true, lastEffect := 4, pullRequest := mPull,
    tasks := [aT, bT, cT, kT, mT],
    runs := [{ (default : Run) with task := "a", place := 1, role := Implementer, claim := "ia", entry := 1, given := true },
             { (default : Run) with task := "b", place := 1, role := Implementer, claim := "ib", entry := 1, given := true },
             { (default : Run) with task := "c", place := 1, role := Tester, claim := "c", entry := 1, given := true },
             { (default : Run) with task := "k", place := 1, role := Tester, claim := "q", entry := 1, given := true },
             { (default : Run) with task := "m", place := 1, role := Tester, claim := "t", entry := 1, given := true }],
    rows := [{ (default : Row) with
               task := "c", place := 1, role := Tester, claim := "c", commit := "hc", completed := 200,
               verdict := VerdictPass, record := "rec-c", version := 1 },
             { (default : Row) with
               task := "k", place := 1, role := Tester, claim := "q", commit := "hk", completed := 150,
               verdict := VerdictPass, record := "rec-k", version := 1 },
             { (default : Row) with
               task := "m", place := 1, role := Tester, claim := "t", commit := "hm", completed := 210,
               verdict := VerdictPass, record := "rec-m", version := 1 }],
    entries := [{ role := Implementer, entry := 1 }, { role := Tester, entry := 1 }],
    evidence := [ev "a" "c" "a1" "hc" VerdictPass, ev "a" "k" "a0" "hk" VerdictPass, ev "a" "m" "a1" "hm" VerdictPass,
                 ev "b" "k" "b1" "hk" VerdictPass, ev "b" "m" "b1" "hm" VerdictPass] }

/-! ## The facts -/

def kJoin (s : State) (head : String) (inputs : List Input) : State :=
  let k := { (s.tasks.getD 3 default) with wait := "", joinedHead := head, joinedInputs := inputs }
  { s with tasks := s.tasks.set 3 k }

def kStart : Owe := { (default : Owe) with claim := "q", role := Tester, task := "k", place := 1, phase := Testing }

/-- A fact that answers `k`'s join and starts its test; then its close. -/
def joinF (s : State) (head : String) (inputs : List Input) («at» : Core.Time) : State :=
  closeFact stepB (stepB (kJoin s head inputs) (NewAwaitAgent «at» kStart)).1 («at» + 10) []

def kRun (entry : Int64) : OpenRun :=
  { generation := 3, task := "k", place := 1, role := Tester, claim := "q", entry, retroOpen := false }

def bRun (entry : Int64) : OpenRun :=
  { generation := 3, task := "b", place := 1, role := Implementer, claim := "ib", entry, retroOpen := false }

def kReport (key : String) (entry attempt : Int64) (commit verdict : String) (failed : List String) (bHead : String) :
    Report :=
  { (default : Report) with
    key, claim := "q", role := Tester, task := "k", generation := 3, serving := 3, entry, commit, verdict,
    failedTasks := failed, summary := "tested", body := "{}", write := WriteWritten, record := "rec-" ++ key,
    version := 1, session := "s-k",
    read := { task := "k", position := 1, entry, attempt, head := commit,
              inputs := [{ key := "a", head := "a1" }, { key := "b", head := bHead }, { key := "c", head := "hc" }] } }

def bReport : Report :=
  { (default : Report) with
    key := "impl-b2", claim := "ib", role := Implementer, task := "b", generation := 3, serving := 3, entry := 2,
    commit := "b2", summary := "fixed", body := "{\"impl\":2}", write := WriteWritten, record := "rec-impl-b",
    version := 1, session := "s-impl-b" }

/-- `b`'s own pull request #13, open at `b2`. -/
def prB : PullRequest :=
  { (default : PullRequest) with state := PullRequestOpen, head := "b2", repo := "o/r", number := 13, task := "b" }

/-- The engine's answer of the read of `b`'s head `b2`. -/
def readB (s : State) : State :=
  let b := { (s.tasks.getD 1 default) with
    joinedInputs := [{ key := "head:b", head := "b2" }],
    readCompared := (readInputs s (s.tasks.getD 1 default)).1, readComparedKnown := true }
  { s with tasks := s.tasks.set 1 b }

/-- The merge lands: GitHub's write of #12 merged, and the engine's take of it, `m` verifying at its merge. -/
def mergedTake (s : State) : State :=
  let m := { (s.tasks.getD 4 default) with state := TaskVerifying, wait := "", pullState := PullRequestMerged }
  { s with pullRequest := { s.pullRequest with state := PullRequestMerged }, tasks := s.tasks.set 4 m }

def w1 : State := closeFact stepB w0 300 []
def w2 : State :=
  joinF w1 "jk2" [{ key := "a", head := "a1" }, { key := "b", head := "b1" }, { key := "c", head := "hc" }] 310
def w3e : State × List Effect :=
  stepB (runActs stepB w2 [.write { w2 with openRuns := w2.openRuns ++ [kRun 2] }, .event (NewDelivered 320 (owedOf w2 "k"))])
    (NewReport 330 (kReport "k-2" 2 2 "hk2" VerdictFail ["b"] "b1"))
def w3 : State := closeFact stepB w3e.1 340 []
def w4 : State := factOf stepB w3 [.write (mergedTake w3)] 350 []
def w4p : State := (stepB w4 (NewPullRequest 360 { task := "b", pullRequest := prB, own := true, tells := true })).1
def w5 : State :=
  closeFact stepB (stepB (runActs stepB w4p
    [.write { w4p with openRuns := w4p.openRuns ++ [bRun 2] }, .event (NewDelivered 400 (owedOf w4p "b"))])
    (NewReport 410 bReport)).1 420 []
def w6 : State :=
  joinF (readB w5) "jk3" [{ key := "a", head := "a1" }, { key := "b", head := "b2" }, { key := "c", head := "hc" }] 500
def w7 : State :=
  closeFact stepB (stepB (runActs stepB w6
    [.write { w6 with openRuns := w6.openRuns ++ [kRun 3] }, .event (NewDelivered 520 (owedOf w6 "k"))])
    (NewReport 530 (kReport "k-3" 3 3 "hk3" VerdictPass [] "b2"))).1 540 []

/-! ## The route -/

/-- **The window opens under Go's gate**: at `w0` the rerun does not take `k` (its join waits on `c`); fact 1's close
moves `m` on to its merge, running there with its merger owed, and reruns `k`, which waits for its join. -/
theorem window_opens :
    rerunsDone w0 (w0.tasks.getD 3 default) = false ∧ (w0.tasks.getD 3 default).state = TaskDone ∧
      (w1.tasks.getD 4 default).«at» = 2 ∧ (w1.tasks.getD 4 default).state = TaskRunning ∧
      (w1.tasks.getD 4 default).wait = "" ∧ (w1.tasks.getD 3 default).wait = WaitJoin := by
  decide +kernel

/-- **`k`'s rerun fails `b`, which goes back while the merge is pending**: the failure is kept (no refusal), `b` runs
at its implementation with its start owed, `k` waits for its attestation, and `m` stays at its merge. -/
theorem input_returns :
    w3e.2.any (fun e => e.kind == EffectRefuse) = false ∧
      (w3.tasks.getD 1 default).state = TaskRunning ∧ w3.owed.any (fun o => o.task == "b") = true ∧
      (w3.tasks.getD 3 default).wait = WaitAttestation ∧
      (w3.tasks.getD 4 default).«at» = 2 ∧ (w3.tasks.getD 4 default).state = TaskRunning := by
  decide +kernel

/-- **The merge is taken while `b` runs**: `m` verifies at its merge, `b` still at its implementation. -/
theorem merge_taken_while_input_runs :
    (w4.tasks.getD 4 default).state = TaskVerifying ∧ (w4.tasks.getD 1 default).state = TaskRunning := by
  decide +kernel

/-- **The window ends in the stall**: `b` passed at `b2`, open and attesting; `m` verifying, its evidence of `b` at
`b1`; no task has a next move, and the close leaves `w7` as it is. -/
theorem window_stall :
    w7.outOfWorkflow = false ∧ (w7.tasks.getD 4 default).state = TaskVerifying ∧
      FinishedAttesterUncovered w7 ∧ ¬ Progressing (fun _ => True) w7 ∧ closeFact stepB w7 600 [] = w7 := by
  have key : w7.outOfWorkflow = false ∧ (w7.tasks.getD 4 default).state = TaskVerifying ∧
      OpenAttesting w7 (w7.tasks.getD 1 default) ∧ w7.tasks.getD 4 default ∈ w7.tasks ∧
      (w7.tasks.getD 4 default).id ≠ (w7.tasks.getD 1 default).id ∧
      (w7.tasks.getD 4 default).line.any (fun step => step.attests) = true ∧
      (w7.tasks.getD 1 default).id ∈ attesterInputs w7 (w7.tasks.getD 4 default) ∧
      attesterCovered w7 (w7.tasks.getD 4 default) = false ∧ Finished (w7.tasks.getD 4 default) = true ∧
      (∀ w ∈ w7.tasks, w.id ∈ attesterInputs w7 (w7.tasks.getD 4 default) →
        w.id ≠ (w7.tasks.getD 4 default).id → stepsPassed w = true) ∧
      rerunsDone w7 (w7.tasks.getD 4 default) = false ∧ (w7.tasks.getD 4 default).state ≠ TaskPassed ∧
      w7.tasks.getD 1 default ∈ w7.tasks ∧ Finished (w7.tasks.getD 1 default) = false ∧
      (∀ x ∈ w7.tasks, ¬ Idle x ∧ ¬ (x.state = TaskRunning ∧ x.wait = WaitAgent) ∧
        ¬ (x.state = TaskRunning ∧ x.wait = WaitJoin) ∧ ¬ (Attesting x ∧ ReadDue w7 x)) ∧
      closeFact stepB w7 600 [] = w7 := by
    decide +kernel
  obtain ⟨hout, hv, hOA, hu, hne, ha, hx, hc, hf, hall, hrd, hnp, ht, htF, hno, hclose⟩ := key
  refine ⟨hout, hv, ⟨w7.tasks.getD 1 default, w7.tasks.getD 4 default, (w7.tasks.getD 1 default).id, hOA, hu, hne,
    ha, AttestReach.self, hx, hc, hf, hall, hrd, fun h => hnp h.1⟩, ?_, hclose⟩
  exact Cx.not_progressing_of hout ht htF (Cx.no_move_all hno _ · ht)

/-! ## The control: `b` passes again before the merge lands -/

def v4p : State := (stepB w3 (NewPullRequest 360 { task := "b", pullRequest := prB, own := true, tells := true })).1
def v5 : State :=
  closeFact stepB (stepB (runActs stepB v4p
    [.write { v4p with openRuns := v4p.openRuns ++ [bRun 2] }, .event (NewDelivered 400 (owedOf v4p "b"))])
    (NewReport 410 bReport)).1 420 []
def v6 : State :=
  joinF (readB v5) "jk3" [{ key := "a", head := "a1" }, { key := "b", head := "b2" }, { key := "c", head := "hc" }] 500
def v7 : State :=
  closeFact stepB (stepB (runActs stepB v6
    [.write { v6 with openRuns := v6.openRuns ++ [kRun 3] }, .event (NewDelivered 520 (owedOf v6 "k"))])
    (NewReport 530 (kReport "k-3" 3 3 "hk3" VerdictPass [] "b2"))).1 540 []

/-- **Where `b` passes again before the merge lands, `m` is rejoined and never verifies**: once `k` passes, `m`'s join
is stale and the settle rejoins it at its test (`Step.lean:505-508`), and no such configuration holds. -/
theorem window_control_moves :
    [v4p, v5, v6, v7].all (fun s => (s.tasks.getD 4 default).state != TaskVerifying) = true ∧
      (v7.tasks.getD 4 default).wait = WaitJoin ∧ (v7.tasks.getD 4 default).«at» = 1 ∧
      ¬ FinishedAttesterUncovered v7 :=
  ⟨by decide +kernel, by decide +kernel, by decide +kernel, Cx.not_finishedAttesterUncovered (by decide +kernel)⟩

/-- info: 'Workflow.Witnesses.RerunLaterWindow.window_opens' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms window_opens
/-- info: 'Workflow.Witnesses.RerunLaterWindow.input_returns' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms input_returns
/--
info: 'Workflow.Witnesses.RerunLaterWindow.merge_taken_while_input_runs' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms merge_taken_while_input_runs
/-- info: 'Workflow.Witnesses.RerunLaterWindow.window_stall' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms window_stall
/-- info: 'Workflow.Witnesses.RerunLaterWindow.window_control_moves' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms window_control_moves

end Workflow.Witnesses.RerunLaterWindow
