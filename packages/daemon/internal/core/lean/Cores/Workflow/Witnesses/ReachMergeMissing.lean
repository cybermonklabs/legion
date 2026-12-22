import Cores.Workflow.ProgressStalls
import Cores.Workflow.GateUnreadRules
import Cores.Workflow.OwnHeadRead

/-!
# A missing attestation head at a merge gate

An ancestry read can omit an attestation head that is not an ancestor of the merge task's head.
The engine accepts that answer, and the task joins again so its next read can include the head.
The head fence applies to tasks that implement or merge; a task that does neither is not held
to it (`AttestHeadScope.fence_scope`).

The read's answer is `EngineWrite.readAnswer`. Its guard `ReadAnswerOK` takes an answer whose
inputs are the task's own joined head or heads its read compares. It does not require the
answer to contain every compared input. The engine writes the answer in place of the joined
inputs and records the compared inputs.

The fixture has three tasks: `w` implements at `hw`, `v` tests `w` at `r`, and `t` tests `w`
and merges. `t` needs `w` and `v`, and its read compares `attestation:w:v:1` at `r`. A tester
report and an answer missing `r` reach `r2`, where `t` waits for its new join
(`route_rejoins`); the former unchanged stall is negated by `route_stalls`.
The answer containing `r` opens the merge gate (`control_full`); an answer holding only `t`'s
own head also rejoins because the join is stale (`control_own_head_only`).

## Go's ancestry answer

At #10082's head 0d2156a2 (`packages/daemon/internal/`):

* The outbox (`daemon/outbox_task_attestations.go`) asks GitHub, for each input the read compares (`stored.ReadInputs`,
  `:71`: the join's inputs and the needed attestation heads), how it stands to the task's head. It puts the input in the
  answer where the input is the head itself, or GitHub answers `ahead` or `identical`; `behind` and `diverged` leave it
  out (`:89-105`). It adds the task's own head (`:106`), writes the answer (`:130-133`), and then waits: "the engine
  keeps this answer" (`:140-143`).
* The engine's guard (`workflow/attestation.go:634-690`, `attestationJoined`, as `ReadAnswerOK` reads it) refuses an
  answer whose inputs are not heads the read expects. It refuses none for an expected head it lacks, and writes the
  answer in place of the joined inputs (`:677-687`, `answeredTask`).
* At that head the core keeps the fence for the merge task and returns only a task that implements.

The outbox leaves `attestation:w:v:1` out when `r` is not an ancestor of `t`'s head `h`.
At daemon-cutover 1f57adef46e55, a tester's commit is held only to contain its completion inputs
(`api/attestation.go:55-104`, `ATTESTATION_OLD_HEAD`), not to be its branch's head (`api/handoff.go:42-48` holds only the
implementer to its pushed head); the copy's `attestationOf` takes such a commit with the API's read as proof
(`Attest.lean:513-521`). The merge task joins `v` at `v`'s joined head (`daemon/outbox_task_branch.go:125-141` at
1f57adef46e55), `hv` here, the auditor's head. So a tester may name a commit `r` that `v`'s later branch does not hold.
An answer holding every input the read compares opens the gate (`answer_closes`, `control_full`); an answer missing
the required head makes the waiting merge task rejoin (`route_rejoins`).
-/

open Workflow Workflow.Progress Workflow.Progress.Close

namespace Workflow.Witnesses.ReachMergeMissing

/-- A state of three tasks: each task of it is one of the three. -/
theorem three_tasks {s : State} {P : Task → Prop}
    (hl : s.tasks = [s.tasks.getD 0 default, s.tasks.getD 1 default, s.tasks.getD 2 default])
    (h0 : P (s.tasks.getD 0 default)) (h1 : P (s.tasks.getD 1 default)) (h2 : P (s.tasks.getD 2 default)) :
    ∀ t ∈ s.tasks, P t := by
  intro t ht
  rw [hl] at ht
  simp only [List.mem_cons, List.mem_nil_iff, or_false] at ht
  rcases ht with rfl | rfl | rfl <;> assumption

/-! ## The fixture -/

def implStep : LineStep :=
  { (default : LineStep) with
    phase := Implementing, role := Implementer, claim := "i", implements := true, type := TypeImplementation }
def testV : LineStep :=
  { (default : LineStep) with phase := Testing, role := Tester, claim := "q", attests := true, type := TypeTesting }
def xStep : LineStep := { (default : LineStep) with phase := StepPhase, role := "auditor", claim := "x" }
def testT : LineStep :=
  { (default : LineStep) with phase := Testing, role := Tester, claim := "qt", attests := true, type := TypeTesting }
def mergeStep : LineStep := { (default : LineStep) with phase := Merging, role := Merger, claim := "merger" }

/-- `w`: implements, done at `hw`, the read of its own head standing. -/
def wTask : Task :=
  { (default : Task) with
    id := "w", line := [implStep], «at» := 1, state := TaskDone, passedHead := "hw", joinedHead := "hw",
    joinedInputs := [{ key := "head:w", head := "hw" }], readComparedKnown := true }
/-- `v`: tests `w`, then an auditor's step; done at `hv`, the auditor's head, the read of its own head standing. -/
def vTask : Task :=
  { (default : Task) with
    id := "v", line := [testV, xStep], «at» := 2, state := TaskDone, needs := ["w"], passedHead := "hv",
    joinedHead := "hv", joinedInputs := [{ key := "head:v", head := "hv" }, { key := "w", head := "hw" }],
    readCompared := [{ key := "w", head := "hw" }], readComparedKnown := true }
/-- `t`: the merge task, the plan's one sink; implements nothing, needs `w` and `v`, joined at `h`, its own pull request
open at `h`; at its test. -/
def tTask : Task :=
  { (default : Task) with
    id := "t", line := [testT, mergeStep], «at» := 1, state := TaskRunning, needs := ["w", "v"], joinedHead := "h",
    joinedInputs := [{ key := "v", head := "hv" }, { key := "w", head := "hw" }], joinAttempt := 1,
    pullState := PullRequestOpen, pullHead := "h", pullRepo := "o/r", pullNumber := 13 }

/-- `v`'s tester's pass of `w` at `hw`, read at `r`. -/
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

/-- The plan's needs: `w` below `v`, both below `t`. -/
def rank (id : String) : Nat := if id == "t" then 2 else if id == "v" then 1 else 0

theorem r0_inv : Inv r0 ∧ Progress.Kept r0 := ⟨by inv_dec rank, by decide +kernel⟩

/-- `w` and `v` are finished; `t`'s tester's report is owed (M3). -/
theorem r0_progressing (reaches : Notice → Prop) : Progressing reaches r0 := by
  intro _ x ⟨hx, hF⟩
  exact three_tasks (P := fun x => Finished x = false → NextMove reaches r0 x) (by decide +kernel)
    (fun h => absurd h (by decide +kernel)) (fun h => absurd h (by decide +kernel))
    (fun _ => .report (by decide +kernel) (by decide +kernel)) x hx hF

/-! ## Fact 1: `t`'s tester passes `w` at `t`'s joined head `h` -/

def tReport : Report :=
  { (default : Report) with
    key := "test-t2", claim := "qt", role := Tester, task := "t", generation := 3, serving := 3, entry := 2,
    commit := "h", verdict := VerdictPass, summary := "t passes", body := "{\"test\":2}",
    record := "rec-t", version := 1, session := "s-t" }

def acts1 : List Act := [.event (NewReport 200 tReport)]
def r1 : State := factOf step r0 acts1 210 [] []

theorem acts1_ok : FactActs step 210 [] [] r0 [] acts1 := by
  refine ⟨trivial, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_⟩ <;> decide +kernel

/-- `t`'s pass of `w` at `hw`, read at `h`. -/
def tPassW : Attestation :=
  { (default : Attestation) with
    task := "w", attester := "t", position := 1, entry := 2, attempt := 1, sourceHead := "hw", readHead := "h",
    verdict := VerdictPass, report := "rec-t" }

/-- Fact 1 as the copy takes it: `t` passed its test at `h` and waits for its attestation at the merge's gate, its own
evidence a current pass; no read of `h` stands. -/
theorem fact1_route :
    (r1.tasks.getD 2 default).state = TaskRunning ∧ (r1.tasks.getD 2 default).wait = WaitAttestation ∧
      (r1.tasks.getD 2 default).«at» = 1 ∧ (r1.tasks.getD 2 default).passedHead = "h" ∧
      (r1.tasks.getD 2 default).joinedHead = "h" ∧ r1.evidence = [tPassW, vPassW] ∧
      readStands r1 (r1.tasks.getD 2 default) = false := by
  refine ⟨?_, ?_, ?_, ?_, ?_, ?_, ?_⟩ <;> decide +kernel

theorem r1_inv : Inv r1 ∧ Progress.Kept r1 := ⟨by inv_dec rank, by decide +kernel⟩

/-- `t`'s read is due (M4). -/
theorem r1_progressing (reaches : Notice → Prop) : Progressing reaches r1 := by
  intro _ x ⟨hx, hF⟩
  exact three_tasks (P := fun x => Finished x = false → NextMove reaches r1 x) (by decide +kernel)
    (fun h => absurd h (by decide +kernel)) (fun h => absurd h (by decide +kernel))
    (fun _ => .read (by decide +kernel) (by decide +kernel)) x hx hF

/-! ## Fact 2: the read of `h` answers without `attestation:w:v:1` -/

/-- The answer of Go's outbox where `r` is not an ancestor of `h` (`outbox_task_attestations.go:89-106` at 0d2156a2):
`v@hv` and `w@hw` are `t`'s joined inputs, which `h` holds, and `head:t` is `t`'s own head. -/
def answer : List Input := [{ key := "head:t", head := "h" }, { key := "v", head := "hv" }, { key := "w", head := "hw" }]

/-- The engine's write of the answer `inputs` (E1, `EngineWrite.readAnswer`), its digest `d-t`. -/
def readOf (s : State) (inputs : List Input) : State :=
  withTask s 2 (answeredTask s (s.tasks.getD 2 default) inputs "d-t" "c-t")

def acts2 (s : State) : List Act := [.write (readOf s answer)]
def r2 : State := factOf step r1 (acts2 r1) 300 [] []

/-- The answer that also holds `attestation:w:v:1` at `r`: every input `t`'s read compares. -/
def full : List Input :=
  [{ key := "attestation:w:v:1", head := "r" }, { key := "head:t", head := "h" }, { key := "v", head := "hv" },
   { key := "w", head := "hw" }]

/-- The answer that holds `t`'s own head alone (b66's answer). -/
def ownOnly : List Input := [{ key := "head:t", head := "h" }]

/-- The guard: `t`'s read compares `attestation:w:v:1` at `r`, `v` at `hv` and `w` at `hw`; the guard takes the answer
without the attestation head, the answer with it, and the answer of `t`'s own head alone. -/
theorem guard_takes :
    (readInputs r1 (r1.tasks.getD 2 default)).1 =
        [{ key := "attestation:w:v:1", head := "r" }, { key := "v", head := "hv" }, { key := "w", head := "hw" }] ∧
      ReadAnswerOK r1 2 answer ∧ ReadAnswerOK r1 2 full ∧ ReadAnswerOK r1 2 ownOnly := by
  refine ⟨?_, ?_, ?_, ?_⟩ <;> decide +kernel

theorem acts2_ok : FactActs step 300 [] [] r1 [] (acts2 r1) := by
  refine ⟨trivial, [], [], .readAnswer r1 2 answer "d-t" "c-t" (by decide +kernel) (by decide +kernel) (by decide +kernel)
    (by decide +kernel), by contract_dec rank, by decide +kernel, by decide +kernel, ?_⟩
  refine ⟨by decide +kernel, by decide +kernel, rfl, by decide +kernel, rfl, trivial⟩

/-- The old stall does not survive the partial answer: the merge task cannot remain unchanged at
its attestation wait with `MergeMissingAttestationHead`. -/
theorem route_stalls :
    ¬ ((r2.tasks.getD 2 default).wait = WaitAttestation ∧
      closeFact step r2 400 [] [] = r2 ∧ MergeMissingAttestationHead r2) := by
  decide +kernel

/-- The partial answer makes the merge task rejoin, leaving it waiting for its join. -/
theorem route_rejoins :
    Inv r2 ∧ Progress.Kept r2 ∧
      (r2.tasks.getD 2 default).state = TaskRunning ∧
      (r2.tasks.getD 2 default).wait = WaitJoin ∧
      (r2.tasks.getD 2 default).«at» = 1 ∧
      (r2.tasks.getD 2 default).joinAttempt = 2 ∧
      Progressing (fun _ => True) r2 := by
  refine ⟨by inv_dec rank, by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel,
    by decide +kernel, ?_⟩
  intro _ x ⟨hx, hF⟩
  exact three_tasks (P := fun x => Finished x = false → NextMove (fun _ => True) r2 x) (by decide +kernel)
    (fun h => absurd h (by decide +kernel)) (fun h => absurd h (by decide +kernel))
    (fun _ => .join (by decide +kernel) (by decide +kernel)) x hx hF

def capturedR2 : State :=
  let t := r2.tasks.getD 2 default
  withTask r2 2 (capturedGateTask t t.joinedHead (gateSnapshot r2 t).gateSnapshot)

set_option maxRecDepth 100000 in
/-- Enqueuing before the carrier write drops the captured head; the write makes the join name it. -/
theorem control_capture_before_enqueue :
    headOf (joinInputs r2.tasks (r2.tasks.getD 2 default)).1 "attestation:w:v:1" = "" ∧
      headOf (joinInputs capturedR2.tasks (capturedR2.tasks.getD 2 default)).1 "attestation:w:v:1" = "r" ∧
      EngineWrite r2 capturedR2 [] [] ∧ CloseAct r2 (.write capturedR2) := by
  refine ⟨by decide +kernel, by decide +kernel, ?_, ?_⟩
  · exact EngineWrite.captureGateJoin r2 2 (r2.tasks.getD 2 default).joinedHead
      (gateSnapshot r2 (r2.tasks.getD 2 default)).gateSnapshot
      (by decide +kernel) rfl (Or.inl rfl) (by decide +kernel)
  · exact CloseAct.captureGateJoin r2 2 (r2.tasks.getD 2 default).joinedHead
      (gateSnapshot r2 (r2.tasks.getD 2 default)).gateSnapshot
      (by decide +kernel) rfl (Or.inl rfl) (by decide +kernel)

def changedGateTask : Task :=
  { (r2.tasks.getD 2 default) with
    wait := WaitAttestation,
    joinedInputs := [{ key := "attestation:w:v:1", head := "new" }, { key := "head:t", head := "h" },
      { key := "v", head := "hv" }, { key := "w", head := "hw" }],
    gateSnapshot := { needed := [{ key := "attestation:w:v:1", head := "old" }] },
    readCompared := [{ key := "attestation:w:v:1", head := "new" }, { key := "v", head := "hv" },
      { key := "w", head := "hw" }], readComparedKnown := true }

def changedGateState : State :=
  { r2 with tasks := [wTask, vTask, changedGateTask], evidence := [tPassW, { vPassW with readHead := "new" }] }

/-- A changed attestation makes the old captured head irrelevant to the current read, not to the captured join. -/
theorem changed_attestation_keeps_current_work :
    joinedCurrent changedGateState.tasks changedGateTask = true ∧
      OwnHeadRead.ReadFound changedGateState changedGateTask ∧
      headOf (joinInputs changedGateState.tasks changedGateTask).1 "attestation:w:v:1" = "old" := by
  refine ⟨by decide +kernel, ?_, by decide +kernel⟩
  exact OwnHeadRead.readFound_of_complete (by decide +kernel)

def noHeadTask : Task :=
  { tTask with
    wait := WaitAttestation, needs := ["w"], joinedInputs := [{ key := "w", head := "hw" }],
    gateSnapshot := { present := true, head := "h", generation := 3, compared := [{ key := "w", head := "hw" }] } }

def noHeadState : State :=
  { r0 with tasks := [wTask, noHeadTask], evidence := [], runs := [], rows := [] }

/-- A repeated unreadable gate with no captured attestation head names no missing head. -/
theorem no_head_gate_notice :
    unreadable noHeadState noHeadTask = true ∧ gateSnapshotSame noHeadState noHeadTask = true ∧
      (gateStalledNotice noHeadState noHeadTask).why =
        "task t of L-7 has no current ancestry read after its join. Check its inputs or stop the task." ∧
      (returnLacking { s := noHeadState, effects := [], «at» := 5 }).effects.any
        (fun e => e.kind == EffectNotice && e.notice.why ==
          "task t of L-7 has no current ancestry read after its join. Check its inputs or stop the task.") = true := by
  refine ⟨by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel⟩

def twoHeadTask : Task :=
  let snapshot : GateSnapshot := {
    present := true
    head := "h"
    generation := 3
    compared := [{ key := "attestation:w:v:1", head := "r" }, { key := "attestation:w:v:2", head := "r-extra" }]
    needed := [{ key := "attestation:w:v:1", head := "r" }, { key := "attestation:w:v:2", head := "r-extra" }]
  }
  { noHeadTask with gateSnapshot := snapshot }

theorem missing_heads_gate_notice :
    (gateStalledNotice noHeadState twoHeadTask).why =
      "task t of L-7 has no current ancestry read after its join. Check its inputs or stop the task." := by
  decide +kernel

def partialGateTask : Task :=
  let snapshot : GateSnapshot := {
    present := true
    head := "h"
    generation := 3
    compared := [{ key := "attestation:w:v:1", head := "r" }, { key := "attestation:w:v:2", head := "r-extra" },
      { key := "v", head := "hv" }, { key := "w", head := "hw" }]
    needed := [{ key := "attestation:w:v:1", head := "r" }, { key := "attestation:w:v:2", head := "r-extra" }]
  }
  { tTask with
    wait := WaitAttestation,
    joinedInputs := [{ key := "attestation:w:v:1", head := "r" }, { key := "head:t", head := "h" },
      { key := "v", head := "hv" }, { key := "w", head := "hw" }],
    readCompared := [{ key := "attestation:w:v:1", head := "r" }, { key := "attestation:w:v:2", head := "r-extra" },
      { key := "v", head := "hv" }, { key := "w", head := "hw" }], readComparedKnown := true,
    gateSnapshot := snapshot }

def partialGateState : State :=
  { r0 with
    tasks := [wTask, { vTask with line := [testV, testV] }, partialGateTask],
    evidence := [vPassW, { vPassW with position := 2, readHead := "r-extra" }] }

/-- A standing read that found one captured head names only the other as missing. -/
theorem partial_read_gate_notice :
    readStands partialGateState partialGateTask = true ∧
      (gateStalledNotice partialGateState partialGateTask).why =
        "task t of L-7 still lacks required attestation heads after its join: inputs not contained: attestation:w:v:2=r-extra. Make the task's branch contain those heads or stop the task." := by
  exact ⟨by decide +kernel, by decide +kernel⟩

def movedGateTask : Task :=
  { partialGateTask with pullHead := "h-moved", forward := { «from» := "h", to := "h-moved", carries := false } }

def gatePassRow : Row :=
  { (default : Row) with
    task := "t", place := 1, role := Tester, commit := "h", verdict := VerdictPass, completed := 6 }

def movedGateState : State :=
  let v := { vTask with line := [testV, testV] }
  { partialGateState with tasks := [wTask, v, movedGateTask], rows := [gatePassRow] }

def stableGateState : State :=
  { partialGateState with rows := [gatePassRow] }

/-- A moved pass rejoins even when the gate snapshot is unchanged; an unchanged pass is told. -/
theorem gate_moved_pass_precedes_notice :
    gateSnapshotSame movedGateState movedGateTask = true ∧ passMoved movedGateState movedGateTask = true ∧
      (step movedGateState (NewSettle 300)).2.any (fun e => e.kind == EffectJoin && e.join.task == "t") = true ∧
      (step movedGateState (NewSettle 300)).2.any (fun e => e.kind == EffectNotice && e.notice.task == "t") = false ∧
      gateSnapshotSame stableGateState partialGateTask = true ∧ passMoved stableGateState partialGateTask = false ∧
      (step stableGateState (NewSettle 300)).2.any (fun e => e.kind == EffectNotice && e.notice.task == "t") = true ∧
      (step stableGateState (NewSettle 300)).2.any (fun e => e.kind == EffectJoin && e.join.task == "t") = false := by
  repeat' apply And.intro
  all_goals decide +kernel

def movedWorkGateTask : Task :=
  { movedGateTask with
    joinBlocked := true, joinedInputs := [{ key := "head:t", head := "h" }, { key := "v", head := "hv" }] }

def stableWorkGateTask : Task :=
  { partialGateTask with
    joinBlocked := true, joinedInputs := [{ key := "head:t", head := "h" }, { key := "v", head := "hv" }] }

def movedWorkGateState : State :=
  { movedGateState with tasks := [wTask, { vTask with line := [testV, testV] }, movedWorkGateTask] }

def stableWorkGateState : State :=
  { stableGateState with tasks := [wTask, { vTask with line := [testV, testV] }, stableWorkGateTask] }

/-- A moved pass rejoins without a work-stall notice; an unchanged blocked join is told. -/
theorem gate_moved_blocked_work_precedes_notice :
    gateSnapshotSame movedWorkGateState movedWorkGateTask = true ∧
      readStands movedWorkGateState movedWorkGateTask = true ∧
      joinedCurrent movedWorkGateState.tasks movedWorkGateTask = false ∧
      passMoved movedWorkGateState movedWorkGateTask = true ∧
      (step movedWorkGateState (NewSettle 300)).2.any (fun e => e.kind == EffectJoin && e.join.task == "t") = true ∧
      (step movedWorkGateState (NewSettle 300)).2.any (fun e => e.kind == EffectNotice && e.notice.task == "t") = false ∧
      passMoved stableWorkGateState stableWorkGateTask = false ∧
      (step stableWorkGateState (NewSettle 300)).2.any (fun e => e.kind == EffectNotice && e.notice.task == "t") = true ∧
      (step stableWorkGateState (NewSettle 300)).2.any (fun e => e.kind == EffectJoin && e.join.task == "t") = false := by
  repeat' apply And.intro
  all_goals decide +kernel

/-! ## Controls -/

def passedReadState : State := readOf r1 answer
def passedReadTask : Task := { (passedReadState.tasks.getD 2 default) with state := TaskPassed }

def withoutRunningGate (s : State) (t : Task) : Bool :=
  gateReadLacksHead s { t with state := TaskRunning }

def mutantRejoinsUnread (s : State) (t : Task) : Bool :=
  s.attests && !s.lingers && !onMain t &&
    (t.state == TaskPassed || (t.state == TaskRunning && t.wait == WaitAttestation && merges t)) &&
    !implements t && (unreadable s t || withoutRunningGate s t)

/-- Dropping the running-state test makes the original passed/gate split false. -/
theorem control_passed_split_breaks :
    gateReadLacksHead passedReadState passedReadTask = false ∧
      mutantRejoinsUnread passedReadState passedReadTask = true ∧
      (GateUnreadRules.passedRejoins passedReadState passedReadTask ||
        GateUnreadRules.gateRejoins passedReadState passedReadTask) = false := by
  decide +kernel

def r2full : State := factOf step r1 [.write (readOf r1 full)] 300 [] []

theorem full_ok : FactActs step 300 [] [] r1 [] [.write (readOf r1 full)] := by
  refine ⟨trivial, [], [], .readAnswer r1 2 full "d-t" "c-t" (by decide +kernel) (by decide +kernel) (by decide +kernel)
    (by decide +kernel), by contract_dec rank, by decide +kernel, by decide +kernel, ?_⟩
  refine ⟨by decide +kernel, by decide +kernel, rfl, by decide +kernel, rfl, trivial⟩

/-- The answer that holds every input the read compares (the Prop a Go contract would keep) opens the gate: `t` moves
to its merge, its own pull request open (M8), and every open task has a next move. -/
theorem control_full :
    (r2full.tasks.getD 2 default).«at» = 2 ∧ (r2full.tasks.getD 2 default).wait = "" ∧
      containsAttestationHeads r2full (r2full.tasks.getD 2 default) = true ∧ Progressing (fun _ => True) r2full := by
  refine ⟨by decide +kernel, by decide +kernel, by decide +kernel, ?_⟩
  intro _ x ⟨hx, hF⟩
  exact three_tasks (P := fun x => Finished x = false → NextMove (fun _ => True) r2full x) (by decide +kernel)
    (fun h => absurd h (by decide +kernel)) (fun h => absurd h (by decide +kernel))
    (fun _ => .mergeQueued (by decide +kernel)) x hx hF

/-- The Prop that closes the case on this route: an answer holding each input `t`'s read compares. -/
theorem answer_closes :
    ∀ x ∈ (readInputs r1 (r1.tasks.getD 2 default)).1,
      headOf (answeredTask r1 (r1.tasks.getD 2 default) full "d-t" "c-t").joinedInputs x.key = x.head := by
  decide +kernel

def r2own : State := factOf step r1 [.write (readOf r1 ownOnly)] 300 [] []

/-- **Why fact 2's answer holds `v` and `w`.** b66's answer, `t`'s own head alone, which the guard takes, is written in
place of `t`'s joined inputs (E1, `answeredTask`): its join no longer holds `v` and `w`, so the close's settle rejoins `t`
(`Step.lean:496-498`), which waits for its join (M5). -/
theorem control_own_head_only :
    (r2own.tasks.getD 2 default).wait = WaitJoin ∧ (r2own.tasks.getD 2 default).«at» = 1 ∧
      NextMove (fun _ => True) r2own (r2own.tasks.getD 2 default) :=
  ⟨by decide +kernel, by decide +kernel, .join (by decide +kernel) (by decide +kernel)⟩

/-! ## A stale work input at the same gate snapshot -/

section WorkGateWitnesses

set_option maxRecDepth 100000

def staleWorkGateTask : Task :=
  { noHeadTask with passedHead := "h", joinedInputs := ownOnly }

def standingWorkGateTask : Task :=
  { staleWorkGateTask with readCompared := [{ key := "w", head := "hw" }], readComparedKnown := true }

def gateWorkRow : Row :=
  { (default : Row) with
    task := "t", place := 1, role := Tester, claim := "qt",
    completed := 200, verdict := VerdictPass, commit := "h", record := "rec-t" }

def gateWorkRun : Run :=
  { (default : Run) with
    task := "t", place := 1, role := Tester, claim := "qt",
    entry := 2, given := true, phase := Testing }

def workGateState (need waiting : Task) (runs : List Run) : State :=
  { noHeadState with tasks := [need, waiting], rows := [gateWorkRow], runs, openRuns := [] }

def passedWorkNeed : Task :=
  { wTask with state := TaskPassed, pullState := PullRequestOpen, pullHead := "pending-w" }

/-- A passed dependency makes the join ready, but does not let the gate ask for a read. Its own pull request open at
another head than its joined head, the last pass asks its forward read after the join. -/
theorem gate_rejoins_with_passed_need :
    let s := workGateState passedWorkNeed staleWorkGateTask [gateWorkRun]
    let out := step s (NewSettle 300)
    stepsPassed passedWorkNeed = true ∧ inputsDone s.tasks staleWorkGateTask = false ∧
      gateSnapshotSame s staleWorkGateTask = true ∧ joinedCurrent s.tasks staleWorkGateTask = false ∧
      readStands s staleWorkGateTask = false ∧
      (latestRunAt s.runs "t" 1).2 = true ∧
      (out.1.tasks.getD 0 default).state = TaskPassed ∧
      (out.1.tasks.getD 1 default).wait = WaitJoin ∧
      out.2.map (·.kind) = [EffectJoin, EffectReadForward] ∧
      (out.2.getD 0 default).join.task = "t" ∧ (out.2.getD 0 default).join.attempt = 2 ∧
      (out.2.getD 1 default).forward.task = "w" ∧ (out.2.getD 1 default).forward.«from» = "hw" ∧
      (out.2.getD 1 default).forward.to = "pending-w" := by
  repeat' apply And.intro
  all_goals decide +kernel

/-- A done dependency cannot make up for the missing run. The settle asks only for a join. -/
theorem gate_rejoins_without_current_run :
    let s := workGateState wTask staleWorkGateTask []
    let out := step s (NewSettle 300)
    inputsDone s.tasks staleWorkGateTask = true ∧
      gateSnapshotSame s staleWorkGateTask = true ∧ joinedCurrent s.tasks staleWorkGateTask = false ∧
      readStands s staleWorkGateTask = false ∧ (latestRunAt s.runs "t" 1).2 = false ∧
      (out.1.tasks.getD 1 default).wait = WaitJoin ∧ out.2.map (·.kind) = [EffectJoin] ∧
      (out.2.getD 0 default).join.task = "t" ∧ (out.2.getD 0 default).join.attempt = 2 := by
  repeat' apply And.intro
  all_goals decide +kernel

/-- Restoring the run lets the same gate ask only for a read of the current attempt. -/
theorem gate_reads_with_current_run :
    let s := workGateState wTask staleWorkGateTask [gateWorkRun]
    let out := step s (NewSettle 300)
    inputsDone s.tasks staleWorkGateTask = true ∧
      gateSnapshotSame s staleWorkGateTask = true ∧ joinedCurrent s.tasks staleWorkGateTask = false ∧
      readStands s staleWorkGateTask = false ∧ (latestRunAt s.runs "t" 1).2 = true ∧
      out.1.tasks.getD 1 default = staleWorkGateTask ∧ out.2.map (·.kind) = [EffectReadInputs] ∧
      (out.2.getD 0 default).inputs = { task := "t", attempt := 1, position := 1, entry := 2 } := by
  repeat' apply And.intro
  all_goals decide +kernel

/-- A read already asked by this step counts as queued and is not emitted twice. -/
theorem gate_already_queued_read_counts :
    let s := workGateState wTask staleWorkGateTask [gateWorkRun]
    let e : Effect := { (default : Effect) with
      kind := EffectReadInputs, inputs := { task := "t", attempt := 1, position := 1, entry := 2 } }
    let st : Stepping := { s := s, effects := [e], «at» := 300 }
    inputsDone s.tasks staleWorkGateTask = true ∧ readStands s staleWorkGateTask = false ∧
      (queueAttestationReadAtRun st s staleWorkGateTask).2 = true ∧
      (queueAttestationReadAtRun st s staleWorkGateTask).1.effects = [e] ∧
      (queueAttestationReadAtRun st s staleWorkGateTask).1.s.lastEffect = s.lastEffect := by
  decide +kernel

def workGateTold : Told := { kind := ToldGateStalled, key := "L-7:3:t:1" }

def unreadBlockedWorkGateTask : Task := { staleWorkGateTask with joinBlocked := true }

def unreadBlockedWorkGate : State := workGateState wTask unreadBlockedWorkGateTask []

def unreadBlockedWorkOut : State × List Effect := step unreadBlockedWorkGate (NewSettle 300)

/-- With no run and a blocked join, one notice serves both settle passes and subsequent settles. -/
theorem gate_unread_blocked_notifies_once :
    let t := unreadBlockedWorkGateTask
    let s := unreadBlockedWorkGate
    let out := unreadBlockedWorkOut
    inputsDone s.tasks t = true ∧ gateSnapshotSame s t = true ∧ joinedCurrent s.tasks t = false ∧
      readStands s t = false ∧ (latestRunAt s.runs "t" 1).2 = false ∧
      out.1.tasks.getD 1 default = t ∧ out.2.map (·.kind) = [EffectNotice] ∧
      (out.2.getD 0 default).notice = gateStalledNotice s t ∧
      out.1.told = [workGateTold] ∧ (step out.1 (NewSettle 301)).2 = [] := by
  repeat' apply And.intro
  all_goals decide +kernel

/-- Changing only the waiting task's head allows a new join after the unread notice. -/
theorem gate_rejoins_after_unread_gate_head_changes :
    let t := { unreadBlockedWorkGateTask with joinedHead := "h-new" }
    let s := withTask unreadBlockedWorkOut.1 1 t
    let out := step s (NewSettle 301)
    s.told = [workGateTold] ∧ t.joinBlocked = true ∧ (latestRunAt s.runs "t" 1).2 = false ∧
      gateSnapshotSame s t = false ∧ (out.1.tasks.getD 1 default).wait = WaitJoin ∧
      out.2.map (·.kind) = [EffectJoin] ∧
      (out.2.getD 0 default).join.task = "t" ∧ (out.2.getD 0 default).join.attempt = 2 := by
  repeat' apply And.intro
  all_goals decide +kernel

/-- Changing only the dependency's head also allows a new join after the unread notice. -/
theorem gate_rejoins_after_unread_gate_input_changes :
    let w := { wTask with passedHead := "hw-new", joinedHead := "hw-new" }
    let s := withTask unreadBlockedWorkOut.1 0 w
    let t := s.tasks.getD 1 default
    let out := step s (NewSettle 301)
    s.told = [workGateTold] ∧ t.joinBlocked = true ∧ (latestRunAt s.runs "t" 1).2 = false ∧
      gateSnapshotSame s t = false ∧ (out.1.tasks.getD 1 default).wait = WaitJoin ∧
      out.2.map (·.kind) = [EffectJoin] ∧
      (out.2.getD 0 default).join.task = "t" ∧ (out.2.getD 0 default).join.attempt = 2 := by
  repeat' apply And.intro
  all_goals decide +kernel

/-- A standing read that omits `w=hw` is not an excuse to leave an unblocked task waiting. -/
theorem gate_rejoins_after_standing_work_read :
    let s := workGateState wTask standingWorkGateTask [gateWorkRun]
    let out := step s (NewSettle 300)
    gateSnapshotSame s standingWorkGateTask = true ∧ readStands s standingWorkGateTask = true ∧
      joinedCurrent s.tasks standingWorkGateTask = false ∧
      lackingInputs s standingWorkGateTask = [{ key := "w", head := "hw" }] ∧
      (out.1.tasks.getD 1 default).wait = WaitJoin ∧ out.2.map (·.kind) = [EffectJoin] ∧
      (out.2.getD 0 default).join.task = "t" ∧ (out.2.getD 0 default).join.attempt = 2 := by
  repeat' apply And.intro
  all_goals decide +kernel

def blockedWorkGateTask : Task := { standingWorkGateTask with joinBlocked := true }

def blockedWorkGate : State := workGateState wTask blockedWorkGateTask [gateWorkRun]

def blockedWorkOut : State × List Effect := step blockedWorkGate (NewSettle 300)

/-- The blocked task keeps its gate and the notice identifies the missing work, once per join attempt. -/
theorem gate_work_blocked_names_input_once :
    gateSnapshotSame blockedWorkGate blockedWorkGateTask = true ∧
      readStands blockedWorkGate blockedWorkGateTask = true ∧
      joinedCurrent blockedWorkGate.tasks blockedWorkGateTask = false ∧
      blockedWorkOut.1.tasks.getD 1 default = blockedWorkGateTask ∧
      blockedWorkOut.2.map (·.kind) = [EffectNotice] ∧
      (blockedWorkOut.2.getD 0 default).notice = gateWorkStalledNotice blockedWorkGate blockedWorkGateTask ∧
      (blockedWorkOut.2.getD 0 default).notice.why =
        "task t of L-7 still lacks required work after its join: inputs not contained: w=hw. Resolve the join conflict or stop the task." ∧
      blockedWorkOut.1.told = [workGateTold] ∧ (step blockedWorkOut.1 (NewSettle 301)).2 = [] := by
  repeat' apply And.intro
  all_goals decide +kernel

/-- When the standing read lacks both kinds of input, the work notice uses the key that the later
    attestation pass would use. Removing just that key lets the later pass send its notice. -/
theorem gate_work_and_attestation_stalls_share_notice_key :
    let unread := { blockedWorkGateTask with readCompared :=
      [{ key := "attestation:w:v:1", head := "r" }, { key := "w", head := "hw" }] }
    let base := { blockedWorkGate with tasks := [wTask, vTask, unread], evidence := [vPassW] }
    let t := gateSnapshot base unread
    let s := withTask base 2 t
    let out := step s (NewSettle 300)
    gateSnapshotSame s t = true ∧ readStands s t = true ∧
      lackingInputs s t = [{ key := "attestation:w:v:1", head := "r" }, { key := "w", head := "hw" }] ∧
      out.1.tasks.getD 2 default = t ∧ rejoinsUnread out.1 t = true ∧
      out.2.map (·.kind) = [EffectNotice] ∧
      (out.2.getD 0 default).notice.why =
        "task t of L-7 still lacks required work after its join: inputs not contained: w=hw. Resolve the join conflict or stop the task." ∧
      out.1.told = [workGateTold] ∧ (step out.1 (NewSettle 301)).2 = [] ∧
      (returnLacking { s := { out.1 with told := [] }, effects := [], «at» := 300 }).effects.map (·.notice) =
        [gateStalledNotice out.1 t] := by
  repeat' apply And.intro
  all_goals decide +kernel

/-- A new task head permits a join even with the old notice key and the blocked flag still present. -/
theorem gate_rejoins_after_work_gate_head_changes :
    let t := { blockedWorkGateTask with joinedHead := "h-new" }
    let s := withTask blockedWorkOut.1 1 t
    let out := step s (NewSettle 301)
    s.told = [workGateTold] ∧ gateSnapshotSame s t = false ∧ readStands s t = false ∧
      (out.1.tasks.getD 1 default).wait = WaitJoin ∧ out.2.map (·.kind) = [EffectJoin] ∧
      (out.2.getD 0 default).join.task = "t" ∧ (out.2.getD 0 default).join.attempt = 2 := by
  repeat' apply And.intro
  all_goals decide +kernel

/-- A new dependency head also permits a join without clearing the blocked flag or the old notice key. -/
theorem gate_rejoins_after_work_gate_input_changes :
    let w := { wTask with passedHead := "hw-new", joinedHead := "hw-new" }
    let s := withTask blockedWorkOut.1 0 w
    let out := step s (NewSettle 301)
    s.told = [workGateTold] ∧ gateSnapshotSame s blockedWorkGateTask = false ∧
      readStands s blockedWorkGateTask = false ∧
      (out.1.tasks.getD 1 default).wait = WaitJoin ∧ out.2.map (·.kind) = [EffectJoin] ∧
      (out.2.getD 0 default).join.task = "t" ∧ (out.2.getD 0 default).join.attempt = 2 := by
  repeat' apply And.intro
  all_goals decide +kernel

/-- Covering `w=hw` silences the work notice even though the join is marked blocked.
    This fixture still has no attestation from the tester, so the merge gate remains closed. -/
theorem gate_covered_work_stays_quiet :
    let t := { blockedWorkGateTask with joinedInputs := ownOnly ++ [{ key := "w", head := "hw" }] }
    let s := workGateState wTask t [gateWorkRun]
    let out := step s (NewSettle 300)
    gateSnapshotSame s t = true ∧ readStands s t = true ∧ joinedCurrent s.tasks t = true ∧
      lackingInputs s t = [] ∧ out.1.tasks.getD 1 default = t ∧ out.1.told = [] ∧ out.2 = [] := by
  repeat' apply And.intro
  all_goals decide +kernel

end WorkGateWitnesses

/-! ## A verifying starts after the attestation pass has told the gate stall

`w` has finished; `t` is its non-merging tester, with a standing read missing `w`. The unique
merge task `m` was held at its merge beside the retro. The child hold's cause is now gone and
`m`'s own pull request has merged to main. The close settles attestations before releasing
the held start, so no additional engine write or hand-off is needed to reach the pending hold.
-/

section PendingHoldWitness

set_option maxRecDepth 100000
set_option maxHeartbeats 0

def pendingWaiter : Task := { blockedWorkGateTask with line := [testT] }

def pendingMerger : Task :=
  { (default : Task) with
    id := "m", line := [{ implStep with claim := "im" }, mergeStep], «at» := 2,
    state := TaskHeldForChildren, needs := ["t"], passedHead := "hm", joinedHead := "hm",
    pullState := PullRequestMerged, pullHead := "hm", pullRepo := "o/r", pullNumber := 17 }

def pendingStart : State :=
  { blockedWorkGate with
    tasks := [wTask, pendingWaiter, pendingMerger],
    pullRequest := { (default : PullRequest) with
      task := "m", state := PullRequestMerged, head := "hm", repo := "o/r", number := 17 } }

def pendingRank (id : String) : Nat := if id == "m" then 2 else if id == "t" then 1 else 0

def pendingAfterTell : Stepping :=
  settleAttestations { s := pendingStart, effects := [], «at» := 300 }

def pendingClose : State × List Effect := step pendingStart (NewSettle 300)

/-- The initial fixture meets `ContractL` and its fact meets `FactActsL`. Since `m` starts
held, `InvL`'s implication from `NoHolds` is vacuous. This is a model-contract check,
not a witness that the production loader yields this fixture. -/
theorem pending_hold_start_contract :
    InvL pendingStart ∧ ¬ NoHolds pendingStart ∧ FactActsL step 300 [] [] pendingStart [] [] := by
  have hn : ¬ NoHolds pendingStart := by decide +kernel
  refine ⟨⟨contractL_of (by contract_dec pendingRank), fun h => (hn h).elim⟩, hn, ?_⟩
  exact ⟨rfl, by decide +kernel, rfl, by decide +kernel, rfl, trivial⟩

/-- The attestation pass tells `t` while there is no verifier. The release later in the same
`NewSettle` takes `m`'s merge and leaves `t` at `WaitAttestation`. -/
theorem pending_hold_reached_by_close :
    SettleAttest.TellsWorkStalled pendingStart pendingWaiter ∧
      aTaskVerifies pendingAfterTell.s.tasks = false ∧
      pendingAfterTell.s.tasks = pendingStart.tasks ∧
      pendingAfterTell.effects.map (·.notice) = [gateWorkStalledNotice pendingStart pendingWaiter] ∧
      pendingClose.2.map (·.kind) = [EffectNotice, EffectTakeMerge] ∧
      (pendingClose.2.getD 1 default).step.task = "m" ∧
      (pendingClose.2.getD 1 default).merge.number = 17 ∧
      (pendingClose.1.tasks.getD 2 default).state = TaskVerifying ∧
      pendingClose.1.tasks.getD 1 default = pendingWaiter ∧
      pendingClose.1.told = [workGateTold] ∧
      closeFact step pendingStart 300 [] [] = pendingClose.1 := by
  repeat' apply And.intro
  all_goals decide +kernel

theorem pending_hold_scoped :
    Inv pendingClose.1 ∧ Progress.Kept pendingClose.1 ∧
      pendingWaiter ∈ pendingClose.1.tasks ∧ merges pendingWaiter = false ∧
      pendingWaiter.wait = WaitAttestation ∧ pendingWaiter.wait ≠ WaitVerifying ∧
      (SettleAttest.TellsUnreadStalled pendingClose.1 pendingWaiter ∨
        SettleAttest.TellsWorkStalled pendingClose.1 pendingWaiter) ∧
      aTaskVerifies pendingClose.1.tasks = true := by
  refine ⟨by inv_dec pendingRank, ?_, ?_, ?_, ?_, ?_, ?_, ?_⟩ <;> decide +kernel

/-- The old next-move constructors all need one of these at their root: an idle task
(including an unstarted task or queued merge), an agent or join wait, a due read, a
dependency, an owed notice, or a recorded verifying wait. Even this disjunction,
which does not require the dependent task to move or a notice to arrive, is false. -/
theorem pending_hold_old_statement_false :
    ¬ (Idle pendingWaiter ∨
      pendingWaiter.wait = WaitAgent ∨ pendingWaiter.wait = WaitJoin ∨
      (Attesting pendingWaiter ∧ ReadDue pendingClose.1 pendingWaiter) ∨
      (∃ u ∈ pendingClose.1.tasks, WaitsForCases pendingClose.1 pendingWaiter u) ∨
      (∃ n, NoticeOwed pendingClose.1 pendingWaiter n) ∨ pendingWaiter.wait = WaitVerifying) := by
  have hIdle : ¬ Idle pendingWaiter := by decide +kernel
  have hGate : ¬ GateStalled pendingClose.1 pendingWaiter := by decide +kernel
  have hVerifies : aTaskVerifies pendingClose.1.tasks ≠ false := by decide +kernel
  rintro (h | h | h | h | h | ⟨n, h⟩ | h)
  · exact hIdle h
  · exact (by decide +kernel : pendingWaiter.wait ≠ WaitAgent) h
  · exact (by decide +kernel : pendingWaiter.wait ≠ WaitJoin) h
  · exact (by decide +kernel : ¬ (Attesting pendingWaiter ∧ ReadDue pendingClose.1 pendingWaiter)) h
  · exact (by decide +kernel : ¬ (∃ u ∈ pendingClose.1.tasks, WaitsForCases pendingClose.1 pendingWaiter u)) h
  · cases h <;> first
    | exact hIdle ‹Idle pendingWaiter›
    | exact hGate ‹GateStalled pendingClose.1 pendingWaiter›
    | exact hVerifies ‹aTaskVerifies pendingClose.1.tasks = false›
  · exact (by decide +kernel : pendingWaiter.wait ≠ WaitVerifying) h

theorem pending_hold_is_next_move (reaches : Notice → Prop) :
    NextMove reaches pendingClose.1 pendingWaiter :=
  .pendingHold (Or.inr (by decide +kernel)) (by decide +kernel)

def PendingHoldRecordsWait (stepFn : State → Event → State × List Effect) : Prop :=
  let out := stepFn pendingClose.1 (NewSettle 301)
  out.1.tasks.getD 1 default = { pendingWaiter with wait := WaitVerifying } ∧
    (out.1.tasks.getD 2 default).state = TaskVerifying ∧
    out.1.told = pendingClose.1.told ∧ out.2 = []

/-- On this actual core event the stale, blocked gate must record the hold, not do nothing
because the preceding settle already told it. A verifier branch that skips the write fails
the exact task equality even if its effects remain empty. -/
theorem pending_hold_next_settle_records_wait : PendingHoldRecordsWait step := by
  unfold PendingHoldRecordsWait
  repeat' apply And.intro
  all_goals decide +kernel

/-- An open pull request at the held merge is not taken. The same stale gate sends its first
notice and keeps its attestation wait, not a verifying hold or a duplicate notice. -/
theorem pending_hold_no_verifier_control :
    let m := { pendingMerger with pullState := PullRequestOpen }
    let s := { pendingStart with
      tasks := [wTask, pendingWaiter, m], pullRequest.state := PullRequestOpen }
    let out := step s (NewSettle 300)
    aTaskVerifies out.1.tasks = false ∧ out.1.tasks.getD 1 default = pendingWaiter ∧
      (out.2.filter (fun e => e.kind == EffectNotice)).map (·.notice) =
        [gateWorkStalledNotice s pendingWaiter] ∧
      (step out.1 (NewSettle 301)).1.tasks.getD 1 default = pendingWaiter ∧
      (step out.1 (NewSettle 301)).2 = [] := by
  repeat' apply And.intro
  all_goals decide +kernel

/-!
The pending state is the core's output before reloading the engine record. In
`workflow/line.go:619-630`, `ownStateAfter` retains the verifying state only if
`issuePhaseOfTasks` returns `Done`; the running task `t`, still waiting for attestation,
prevents that. Without the issue's own verifying state, the loader's `line.state`
(`corerun/workflowcore/line.go`) reads a done merge row as `TaskDone`, not `TaskVerifying`.
`judgeCloseNoting` returns without closing outside verifying (`workflow/close_wait.go:1293-1296`),
so checks finishing first is not an alternative transition from this fixture.

`TestTheHoldWhileATaskVerifiesStandsTheIssueInVerifyingAndCloses`
(`workflow/verifying_split_record_test.go`) covers the different persisted case: the
waiter already has the verifying hold, the issue stands in verifying, and a successful
checks close leaves no task waiting.
-/
end PendingHoldWitness

/-- info: 'Workflow.Witnesses.ReachMergeMissing.route_stalls' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms route_stalls
/-- info: 'Workflow.Witnesses.ReachMergeMissing.route_rejoins' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms route_rejoins
/-- info: 'Workflow.Witnesses.ReachMergeMissing.acts1_ok' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms acts1_ok
/-- info: 'Workflow.Witnesses.ReachMergeMissing.acts2_ok' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms acts2_ok
/-- info: 'Workflow.Witnesses.ReachMergeMissing.control_full' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control_full
/-- info: 'Workflow.Witnesses.ReachMergeMissing.guard_takes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms guard_takes
/-- info: 'Workflow.Witnesses.ReachMergeMissing.answer_closes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms answer_closes
/-- info: 'Workflow.Witnesses.ReachMergeMissing.control_own_head_only' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control_own_head_only

end Workflow.Witnesses.ReachMergeMissing
