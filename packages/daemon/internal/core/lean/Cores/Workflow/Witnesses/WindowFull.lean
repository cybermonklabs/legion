import Cores.Workflow.Witnesses.WindowFullPlant
import Cores.Workflow.ProgressClose
import Cores.Workflow.GateRules

/-!
# The rerun-later window, on today's copy (INFRA-6532)

820d84dc's `Witnesses/RerunLaterWindow.lean` runs a window to its stall: a done tester `k` whose evidence of `a` is stale
cannot be rerun while its join waits on `c`; the pass that finishes `c` opens the gate of the merge task `m`; the next
pass reruns `k`, whose rerun fails `b`; the merge lands while `b` runs; `b` passes again, `k` passes it, and `m`
verifies with its evidence of `b` stale. This module holds that route's fixture (`w0`, as 820d84dc), its facts over any
step function, the writes those facts take with each guard they meet, and the control on today's copy (`step`): the
gate holds `m` while `k` is done and stale, and the route moves on without any task verifying. The stall itself, over
the two plants of `WindowFullPlant`, is `Faults/WindowFull.lean`.

Fixture `w0`: `a` implements, passed at `a1`, on main by its own pull request; `b` implements, done at `b1`, off main;
`c` tests `a`, waits for its attestation with its work standing, on main by its own pull request; `k` tests `a` and
`b` (needs `b` and `c`), done, its evidence of `a` at `a0` (stale) and of `b` at `b1`, its join not ready while `c`
runs; `m` tests `a` and `b` (needs `k`), then merges; it waits at its gate, its own pull request #12 open.

The facts (each closed by `closeFact`, the close of `Fact.lean`):
1. `r1`: the close of `w0`.
2. `r2`: `k`'s join answered (`EngineWrite.joinAnswer`) and its start handed off.
3. `r3`: `k`'s run starts (`EngineWrite.startRun`), its start is delivered, and its tester fails `b`.
4. `factMerge`: GitHub's write of #12 merged (`EngineWrite.gitHub`) and the engine's take of `m` to verifying
   (`EngineWrite.engineMove`). Only a route whose `m` stands at its merge takes it.
5. `factPR`: `b`'s own pull request #13 opens at `b2`.
6. `factB`: `b`'s run starts, its start is delivered, and its implementer completes at `b2`.
7. `factJoin3`: the read of `b`'s head answered (`EngineWrite.readAnswer`), `k`'s join answered, its start handed off.
8. `factPass`: `k`'s run starts, its start is delivered, and its tester passes `a` and `b` at `b2`.
-/

namespace Workflow.Witnesses.WindowFull

set_option maxRecDepth 100000
set_option maxHeartbeats 4000000

open Workflow Workflow.Progress Workflow.Progress.Close
open Workflow.Witnesses.WindowFullPlant

abbrev StepFn := State → Event → State × List Effect

/-! ## The fixture -/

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
    id := "a", line := [implA], «at» := 1, state := TaskPassed, passedHead := "a1", joinedHead := "a1",
    joinedInputs := [{ key := "head:a", head := "a1" }], readComparedKnown := true, pullState := PullRequestMerged,
    pullHead := "a1" }

def bT : Task :=
  { (default : Task) with
    id := "b", line := [implB], «at» := 1, state := TaskDone, passedHead := "b1", joinedHead := "b1",
    joinedInputs := [{ key := "head:b", head := "b1" }], readComparedKnown := true }

def cT : Task :=
  { (default : Task) with
    id := "c", line := [cStep], «at» := 1, state := TaskRunning, wait := WaitAttestation, needs := ["a"],
    passedHead := "hc", joinedHead := "hc", joinedInputs := [{ key := "a", head := "a1" }, { key := "head:c", head := "hc" }],
    readCompared := [{ key := "a", head := "a1" }], readComparedKnown := true, pullState := PullRequestMerged,
    pullHead := "hc" }

def kT : Task :=
  { (default : Task) with
    id := "k", line := [kStep], «at» := 1, state := TaskDone, needs := ["b", "c"], passedHead := "hk", joinedHead := "hk",
    joinedInputs := [{ key := "a", head := "a0" }, { key := "b", head := "b1" }, { key := "c", head := "" }],
    joinAttempt := 1 }

def mIns : List Input :=
  [{ key := "a", head := "a1" }, { key := "attestation:a:c:1", head := "hc" }, { key := "attestation:b:k:1", head := "hk" },
   { key := "b", head := "b1" }, { key := "k", head := "hk" }]

def mT : Task :=
  { (default : Task) with
    id := "m", line := [mStep, mergeStep], «at» := 1, state := TaskRunning, wait := WaitAttestation, needs := ["k"],
    joinedHead := "hm",
    joinedInputs := [{ key := "a", head := "a1" }, { key := "attestation:a:c:1", head := "hc" },
      { key := "attestation:b:k:1", head := "hk" }, { key := "b", head := "b1" }, { key := "head:m", head := "hm" },
      { key := "k", head := "hk" }],
    readCompared := mIns, readComparedKnown := true, joinAttempt := 1, pullState := PullRequestOpen, pullHead := "hm" }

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

/-! ## The facts' acts -/

/-- The answer of `k`'s join (`EngineWrite.joinAnswer`). -/
def kJoin (s : State) (head : String) (inputs : List Input) : State :=
  withTask s 3 { (s.tasks.getD 3 default) with wait := "", joinedHead := head, joinedInputs := inputs }

def kStart : Owe := { (default : Owe) with claim := "q", role := Tester, task := "k", place := 1, phase := Testing }

/-- The engine's start of the run `r` (`EngineWrite.startRun`). -/
def started (s : State) (r : OpenRun) : State := { s with openRuns := s.openRuns ++ [r] }

/-- The effect of the first start owed to `task`, which its delivery closes. -/
def owedTo (s : State) (task : String) : Core.EffectID := ((s.owed.filter (·.task == task)).headD default).effect

def kRun (entry : Int64) : OpenRun :=
  { generation := 3, task := "k", place := 1, role := Tester, claim := "q", entry, retroOpen := false }

def bRun (entry : Int64) : OpenRun :=
  { generation := 3, task := "b", place := 1, role := Implementer, claim := "ib", entry, retroOpen := false }

def kReport (key : String) (entry attempt : Int64) (commit verdict : String) (failed : List String) (bHead : String) :
    Report :=
  { (default : Report) with
    key, claim := "q", role := Tester, task := "k", generation := 3, serving := 3, entry, commit, verdict,
    failedTasks := failed, summary := "tested", body := "{}", record := "rec-" ++ key, version := 1, session := "s-k",
    read := { task := "k", position := 1, entry, attempt, head := commit,
              inputs := [{ key := "a", head := "a1" }, { key := "b", head := bHead }, { key := "c", head := "hc" }] } }

def bReport : Report :=
  { (default : Report) with
    key := "impl-b2", claim := "ib", role := Implementer, task := "b", generation := 3, serving := 3, entry := 2,
    commit := "b2", summary := "fixed", body := "{\"impl\":2}", record := "rec-impl-b", version := 1,
    session := "s-impl-b" }

def prB : PullRequest :=
  { (default : PullRequest) with state := PullRequestOpen, head := "b2", repo := "o/r", number := 13, task := "b" }

/-- The engine's answer of the read of `b`'s head `b2` (`EngineWrite.readAnswer`), digest `d-b`, the value naming the
inputs it compared `c-b`. -/
def readB (s : State) : State :=
  withTask s 1 (answeredTask s (s.tasks.getD 1 default) [{ key := "head:b", head := "b2" }] "d-b" "c-b")

def mergedTasks (s : State) : List Task :=
  s.tasks.set 4 { (s.tasks.getD 4 default) with pullState := PullRequestMerged }

/-- GitHub's write of #12 merged (`EngineWrite.gitHub`). -/
def pullMerged (s : State) : State :=
  { s with pullRequest := { s.pullRequest with state := PullRequestMerged }, tasks := mergedTasks s }

def takenM (s : State) : Task := { (s.tasks.getD 4 default) with state := TaskVerifying, wait := "" }

/-- The engine's take of `m`'s merge after GitHub's write (`EngineWrite.engineMove` to verifying). -/
def mergeTaken (s : State) : State := withTask (pullMerged s) 4 (takenM (pullMerged s))

def ins2 : List Input := [{ key := "a", head := "a1" }, { key := "b", head := "b1" }, { key := "c", head := "hc" }]
def ins3 : List Input := [{ key := "a", head := "a1" }, { key := "b", head := "b2" }, { key := "c", head := "hc" }]

/-! ## The facts, over any step function -/

def r1 (F : StepFn) : State := closeFact F w0 300 [] []

def r2 (F : StepFn) : State :=
  factOf F (r1 F) [.write (kJoin (r1 F) "jk2" ins2), .event (NewAwaitAgent 310 kStart)] 320 [] []

def r3e (F : StepFn) : State × List Effect :=
  F (runActs F (r2 F) [.write (started (r2 F) (kRun 2)), .event (NewDelivered 320 (owedTo (r2 F) "k"))])
    (NewReport 330 (kReport "k-2" 2 2 "hk2" VerdictFail ["b"] "b1"))

def r3 (F : StepFn) : State := closeFact F (r3e F).1 340 [] []

def factMerge (F : StepFn) (s : State) : State := factOf F s [.write (pullMerged s), .write (mergeTaken s)] 350 [] []

def factPR (F : StepFn) (s : State) : State :=
  factOf F s [.event (NewPullRequest 360 { task := "b", pullRequest := prB, own := true, tells := true })] 370 [] []

def factB (F : StepFn) (s : State) : State :=
  closeFact F (F (runActs F s [.write (started s (bRun 2)), .event (NewDelivered 400 (owedTo s "b"))])
    (NewReport 410 bReport)).1 420 [] []

def factJoin3 (F : StepFn) (s : State) : State :=
  factOf F s [.write (readB s), .write (kJoin (readB s) "jk3" ins3), .event (NewAwaitAgent 500 kStart)] 510 [] []

def factPass (F : StepFn) (s : State) : State :=
  closeFact F (F (runActs F s [.write (started s (kRun 3)), .event (NewDelivered 520 (owedTo s "k"))])
    (NewReport 530 (kReport "k-3" 3 3 "hk3" VerdictPass [] "b2"))).1 540 [] []

/-- The route on which `m` never stands at its merge: every fact but the merge's. -/
def controlRoute (F : StepFn) : List State :=
  let s3 := r3 F
  let s4 := factPR F s3
  let s5 := factB F s4
  let s6 := factJoin3 F s5
  [r1 F, r2 F, s3, s4, s5, s6, factPass F s6]

/-! ## Reading no next move -/

/-- No task of `s` has a next move where none waits for nothing, for its agent, for a join or for a verifying,
verifies, or has its read due (`Stalls.no_move_all`, restated over `Progress.lean` alone). -/
theorem no_move {reaches : Notice → Prop} {s : State}
    (h : ∀ x ∈ s.tasks, ¬ Idle x ∧ ¬ (x.state = TaskRunning ∧ x.wait = WaitAgent) ∧
      ¬ (x.state = TaskRunning ∧ x.wait = WaitJoin) ∧ ¬ (Attesting x ∧ ReadDue s x) ∧
      ¬ (x.wait = WaitVerifying ∨ x.state = TaskVerifying)) :
    ∀ x, NextMove reaches s x → x ∉ s.tasks := by
  intro x hx
  induction hx with
  | owed hi _ => exact fun hm => (h _ hm).1 hi
  | held _ hs hw => exact fun hm => (h _ hm).2.1 ⟨hs, hw⟩
  | report hi _ => exact fun hm => (h _ hm).1 hi
  | read ha hr => exact fun hm => (h _ hm).2.2.2.1 ⟨ha, hr⟩
  | join hs hw => exact fun hm => (h _ hm).2.2.1 ⟨hs, hw⟩
  | waitsOn _ hw _ ih => exact fun _ => ih hw.mem
  | notice _ hn _ => exact fun hm => by cases hn <;> exact (h _ hm).1 ‹Idle _›
  | mergeQueued hq => exact fun hm => (h _ hm).1 hq.1
  | needsWait hu => exact fun hm => (h _ hm).1 hu.idle
  | startReady _ hu => exact fun hm => (h _ hm).1 hu.idle
  | heldByVerifying hw _ => exact fun hm => (h _ hm).2.2.2.2 hw

/-- An issue that wants agents with an open task that has no next move does not progress
(`Cx.not_progressing_of`). -/
theorem not_progressing_of {reaches : Notice → Prop} {s : State} {t : Task} (hout : s.outOfWorkflow = false)
    (ht : t ∈ s.tasks) (hF : Finished t = false) (h : ¬ NextMove reaches s t) : ¬ Progressing reaches s :=
  fun hp => h (hp hout t ⟨ht, hF⟩)

/-- No finished attester other than an open attesting task leaves its inputs uncovered
(`Cx.not_finishedAttesterUncovered`). -/
theorem not_uncovered {s : State}
    (h : ∀ t ∈ s.tasks, ∀ u ∈ s.tasks, OpenAttesting s t → u.id ≠ t.id →
      u.line.any (fun step => step.attests) = true → attesterCovered s u = false → Finished u = false) :
    ¬ FinishedAttesterUncovered s := by
  rintro ⟨t, u, x, ht, hu, hne, ha, -, -, hc, hf, -⟩
  have := h t ht.1 u hu ht hne ha hc
  rw [hf] at this
  exact absurd this (by decide)

/-! ## The writes the facts take, each under its guard -/

theorem join_admitted (s : State) (head : String) (inputs : List Input)
    (h : (s.tasks.getD 3 default).wait = WaitJoin) : ∃ P Q, EngineWrite s (kJoin s head inputs) P Q :=
  ⟨_, _, EngineWrite.joinAnswer s 3 head inputs h⟩

theorem started_admitted (s : State) (r : OpenRun) (hg : r.generation = s.generation)
    (h : ∀ t ∈ s.tasks, t.id = r.task → t.«at» = r.place →
      t.state = TaskRunning ∧ t.wait = "" ∧ (stepAt t t.«at»).2 = true ∧
        (phaseAt t = Merging → t.pullState = PullRequestMerged → t.pullMergedIntoIssueBase = true ∨ s.closeHeld = true)) :
    ∃ P Q, EngineWrite s (started s r) P Q :=
  ⟨_, _, EngineWrite.startRun s r hg h⟩

theorem read_admitted (s : State) (h1 : 1 < s.tasks.length) (hA : Attesting (s.tasks.getD 1 default))
    (hD : ReadDue s (s.tasks.getD 1 default)) (hok : ReadAnswerOK s 1 [{ key := "head:b", head := "b2" }]) :
    ∃ P Q, EngineWrite s (readB s) P Q :=
  ⟨_, _, EngineWrite.readAnswer s 1 _ "d-b" "c-b" h1 hA hD hok⟩

theorem merge_written (s : State)
    (h : GitHubWrite s { s.pullRequest with state := PullRequestMerged } s.rows (mergedTasks s)) :
    EngineWrite s (pullMerged s) (mergeTakes s (mergedTasks s)) [] :=
  EngineWrite.gitHub s _ s.linked s.rows _ h

theorem merge_taken (s : State) (h4 : 4 < (pullMerged s).tasks.length)
    (hd : isDone (takenM (pullMerged s)) = true) (hm : merges (takenM (pullMerged s)) = true) :
    ∃ P Q, EngineWrite (pullMerged s) (mergeTaken s) P Q :=
  ⟨_, _, EngineWrite.engineMove (pullMerged s) 4 (takenM (pullMerged s)) h4 rfl rfl (Or.inl ⟨hd, rfl⟩)
    (fun _ => hm)⟩

/-! ## The control: today's copy -/

def x1 : State := r1 step
def x2 : State := r2 step
def x3 : State := r3 step
def x4 : State := factPR step x3
def x5 : State := factB step x4
def x6 : State := factJoin3 step x5
def x7 : State := factPass step x6

/-- The stepping at which the first pass of `w0`'s close reads `m`'s gate: `a`, `b`, `c` and `k` settled, `c` moved
on (`SettleAttest.settleAt`, the settle's loop at index 4). -/
def atGate : Stepping := SettleAttest.settleAt (rerunDone { s := w0, effects := [], «at» := 300 }) 4

/-- **Today's gate holds the merge while the stale done attester is not rerun**: where `m`'s gate is read, `k` is done
and its own evidence stale (its join was not ready when the pass's rerun read it), so `gateInputBlocked` shuts today's
gate, while Plant G's gate (`oldGate`) opens on the same stepping. -/
theorem control_gate_holds :
    ((finishAttested atGate).s.tasks.getD 3 default).state = TaskDone ∧
      ownEvidenceStale (finishAttested atGate).s ((finishAttested atGate).s.tasks.getD 3 default) = true ∧
      gateInputBlocked (finishAttested atGate).s ((finishAttested atGate).s.tasks.getD 3 default) = true ∧
      (mergeAttested atGate 4).1 = false ∧ (oldGate atGate 4).1 = true := by
  decide +kernel

/-- **The route moves on today's copy** (`window_control_moves`). Fact 1 leaves `m` at its gate and its next pass
reruns `k` (`rerunDone`), which waits for its join; no task ever verifies, so no merge is taken; once `k` passes `b` at
`b2`, `m`'s join is stale and the settle rejoins it at its test; at the end no finished attester leaves its inputs
uncovered. -/
theorem window_control_moves :
    (x1.tasks.getD 4 default).«at» = 1 ∧ (x1.tasks.getD 4 default).wait = WaitAttestation ∧
      (x1.tasks.getD 3 default).state = TaskRunning ∧ (x1.tasks.getD 3 default).wait = WaitJoin ∧
      (controlRoute step).all (fun s => s.tasks.all (fun u => u.state != TaskVerifying)) = true ∧
      (x7.tasks.getD 3 default).state = TaskPassed ∧
      (x7.tasks.getD 4 default).wait = WaitJoin ∧ (x7.tasks.getD 4 default).«at» = 1 ∧
      ¬ FinishedAttesterUncovered x7 := by
  have h : (x1.tasks.getD 4 default).«at» = 1 ∧ (x1.tasks.getD 4 default).wait = WaitAttestation ∧
      (x1.tasks.getD 3 default).state = TaskRunning ∧ (x1.tasks.getD 3 default).wait = WaitJoin ∧
      (controlRoute step).all (fun s => s.tasks.all (fun u => u.state != TaskVerifying)) = true ∧
      (x7.tasks.getD 3 default).state = TaskPassed ∧
      (x7.tasks.getD 4 default).wait = WaitJoin ∧ (x7.tasks.getD 4 default).«at» = 1 := by
    decide +kernel
  exact ⟨h.1, h.2.1, h.2.2.1, h.2.2.2.1, h.2.2.2.2.1, h.2.2.2.2.2.1, h.2.2.2.2.2.2.1, h.2.2.2.2.2.2.2,
    not_uncovered (by decide +kernel)⟩

/-- **The control's end progresses**: `m` waits for its join (M5); `b` waits on its attester `m`, which has not
covered it (M6); `k` waits on its need `b` (M6); `a` and `c` are finished. -/
theorem control_progresses (reaches : Notice → Prop) : Progressing reaches x7 := by
  have hl : x7.tasks = [x7.tasks.getD 0 default, x7.tasks.getD 1 default, x7.tasks.getD 2 default,
      x7.tasks.getD 3 default, x7.tasks.getD 4 default] := by
    decide +kernel
  have hm : NextMove reaches x7 (x7.tasks.getD 4 default) := NextMove.join (by decide +kernel) (by decide +kernel)
  have hb : NextMove reaches x7 (x7.tasks.getD 1 default) :=
    NextMove.waitsOn (u := x7.tasks.getD 4 default) (Or.inl (by decide +kernel))
      (WaitsFor.attester (by decide +kernel) (by decide +kernel) (by decide +kernel) AttestReach.self
        (by decide +kernel) (by decide +kernel) (by decide +kernel)) hm
  have hk : NextMove reaches x7 (x7.tasks.getD 3 default) :=
    NextMove.waitsOn (u := x7.tasks.getD 1 default) (Or.inl (by decide +kernel))
      (WaitsFor.need (by decide +kernel) (by decide +kernel) (by decide +kernel)) hb
  intro _ x ⟨hx, hF⟩
  rw [hl, List.mem_cons, List.mem_cons, List.mem_cons, List.mem_cons, List.mem_singleton] at hx
  rcases hx with rfl | rfl | rfl | rfl | rfl
  · exact absurd hF (by decide +kernel)
  · exact hb
  · exact absurd hF (by decide +kernel)
  · exact hk
  · exact hm

/-! ## The control's writes -/

theorem x2_join_admitted : ∃ P Q, EngineWrite x1 (kJoin x1 "jk2" ins2) P Q := join_admitted _ _ _ (by decide +kernel)

theorem x6_join_admitted : ∃ P Q, EngineWrite (readB x5) (kJoin (readB x5) "jk3" ins3) P Q :=
  join_admitted _ _ _ (by decide +kernel)

theorem x5_read_admitted : ∃ P Q, EngineWrite x5 (readB x5) P Q :=
  read_admitted _ (by decide +kernel) (by decide +kernel) (by decide +kernel) (by decide +kernel)

theorem x_runs_admitted :
    (∃ P Q, EngineWrite x2 (started x2 (kRun 2)) P Q) ∧ (∃ P Q, EngineWrite x4 (started x4 (bRun 2)) P Q) ∧
      ∃ P Q, EngineWrite x6 (started x6 (kRun 3)) P Q :=
  ⟨started_admitted _ _ (by decide +kernel) (by decide +kernel),
    started_admitted _ _ (by decide +kernel) (by decide +kernel),
    started_admitted _ _ (by decide +kernel) (by decide +kernel)⟩

end Workflow.Witnesses.WindowFull
