import Cores.Workflow.MainGateRules

/-!
# The `mainGate` route on the copy with the gate rule (INFRA-6532, LEGION 2026-12-18 15:49Z)

ProgressProof's route to `mainGate` (`scratch/ClosePort/reach/MainGate.lean` in `infra-6532-progress`, kernel-checked
there on the copy at `ce14c883`), its fixture and its five facts copied here and run on this copy's `step`, each fact
its acts and then its close (`Settle`, then `AgentAvailable` of the issue's generation, as
`Faults/StaleEvidenceStalls.lean` writes ProgressProof's facts):

* `r0`: `t` implements, passed at `h0`; the merge task `m` (`[reviewStep (attests), mergeStep]`) reviews it, its pull
  request #12 (the issue's) open at `hm` and approved there; `m`'s join took `t` at `h0` into `hm`.
* Fact 1: `m`'s reviewer approves at `hm`, a pass of `t` at `h0`; `m` waits for attestation (`t` is not done).
* Fact 2: the carried re-admission (generation 4, no runs); the close returns `t`, unreadable, to its implementation.
* Fact 3: a person merges `m`'s own pull request #12 to main: `m` is on main.
* Fact 4: `t`'s run starts, its start is delivered, its implementer passes it at `h1`. At `ce14c883` the rule acted
  here: the report's own settle of the attestations reached `m`, on main, waiting at its review with its work standing;
  no rejoin took it (`!onMain`), its review step passed and its gate opened on main (`mergeAttested`), so it moved on to
  its merge. On this copy the report is refused (`fact4_takes_merge`, the issue's pull request merged), and since
  LEGION's decision of 2026-12-19 02:28:59Z the waiting rejoin takes `m` on main too: where the report is taken
  (`fact4_control`), `m`, its join holding `t` at `h0`, is rejoined and its review runs again.
* Fact 5: the read of `t`'s head answers `h1`.

`route_ends_merged`: the route ends with `m` merged (verifying, the merge taken at fact 4), `t` passed at `h1` with its
own head read and not done (its finish still needs `m`'s pass at `h1`, which nothing asks of a merged task), and the
close a fixpoint of the workflow core. `t`'s passed head `h1` is on no merged head: `m`'s merged head `hm` joined `t` at
`h0` (`unmergedHeads`, the copy's reading of the close's new fact by its loader contract). By the mapping in
`main-gate-for-go.md`, these are the close facts `Close.Unmerged.mainGateFacts` (`infra-6532/close-unmerged-head`),
whose judge refuses the close and starts the next change carrying `t@h1` (`Close.Unmerged.main_gate_change`).
`go_table` is `TestMainGateTable` on this copy: in each of its three cases `m`, its join holding `t` at `h0`, is
rejoined (02:28:59Z); `old_go_table_false` shows the table before it false.
-/

namespace Workflow.Witnesses.MainGateRoute

open Workflow

/-! ## The facts, as ProgressProof's `Fact.lean` writes them -/

/-- An act of a fact: an event, or the engine's write of a state. -/
inductive Act
  | event (e : Event)
  | write (s : State)

def applyAct (s : State) : Act → State
  | .event e => (step s e).1
  | .write s' => s'

def runActs (s : State) (acts : List Act) : State := acts.foldl applyAct s

/-- The close of a fact: `Settle`, then `AgentAvailable` at the issue's generation. -/
def closeFact (s : State) («at» : Core.Time) : State :=
  let s1 := (step s (NewSettle «at»)).1
  (step s1 (NewAgentAvailable «at» s1.generation)).1

def factOf (s : State) (acts : List Act) («at» : Core.Time) : State := closeFact (runActs s acts) «at»

/-- `s` with its task at index `i` written as `t`. -/
def withTask (s : State) (i : Nat) (t : Task) : State := { s with tasks := s.tasks.set i t }

/-! ## The fixture (`MainGate.lean:126-161`) -/

def implStep : LineStep :=
  { (default : LineStep) with
    phase := Implementing, role := Implementer, claim := "i", implements := true, type := TypeImplementation }
def reviewStep : LineStep :=
  { (default : LineStep) with phase := Reviewing, role := Reviewer, claim := "v", attests := true, type := TypeReview }
def mergeStep : LineStep := { (default : LineStep) with phase := Merging, role := Merger, claim := "merger" }

/-- `t`: implements, passed at `h0`; no read of its head stands yet. -/
def tTask : Task :=
  { (default : Task) with id := "t", line := [implStep], «at» := 1, state := TaskPassed, passedHead := "h0", joinedHead := "h0" }

/-- `m`: the merge task; needs `t`, its join took `t` at `h0` into `hm`; its own pull request #12 open at `hm`. -/
def mTask : Task :=
  { (default : Task) with
    id := "m", line := [reviewStep, mergeStep], «at» := 1, state := TaskRunning, needs := ["t"],
    joinedHead := "hm", joinedInputs := [{ key := "head:m", head := "hm" }, { key := "t", head := "h0" }], joinAttempt := 1,
    pullState := PullRequestOpen, pullHead := "hm" }

def ownPull : PullRequest :=
  { (default : PullRequest) with
    state := PullRequestOpen, head := "hm", repo := "o/r", number := 12, task := "m", mergeState := "clean" }

def reviewerRun : OpenRun :=
  { (default : OpenRun) with generation := 3, task := "m", place := 1, role := Reviewer, claim := "v", entry := 1 }

def r0 : State :=
  { (default : State) with
    issue := "L-7", tree := "L-1", generation := 3, owner := "L-1/architect", attests := true, movedAt := 100,
    runningAgentsKnown := true, lastEffect := 4, pullRequest := ownPull, tasks := [tTask, mTask],
    runs := [{ (default : Run) with task := "t", place := 1, role := Implementer, claim := "i", entry := 1, given := true },
             { (default : Run) with task := "m", place := 1, role := Reviewer, claim := "v", entry := 1, given := true }],
    rows := [{ (default : Row) with
      task := "m", place := 1, role := Reviewer,
      decision := { (default : ReviewDecision) with state := DecisionApproved, head := "hm", body := "lgtm" } }],
    entries := [{ role := Implementer, entry := 1 }, { role := Reviewer, entry := 1 }],
    openRuns := [reviewerRun] }

/-! ## The five facts (`MainGate.lean:176-303`) -/

def reviewerReport : Report :=
  { (default : Report) with
    key := "rev-1", claim := "v", role := Reviewer, task := "m", generation := 3, serving := 3, entry := 1,
    commit := "hm", summary := "review", body := "{\"review\":1}", write := WriteWritten, record := "rec-rev",
    version := 1, session := "s-rev" }

def r1 : State := factOf r0 [.event (NewReport 200 reviewerReport)] 210

def passH0 : Attestation :=
  { task := "t", attester := "m", position := 1, entry := 1, attempt := 1, sourceHead := "h0", readHead := "hm",
    verdict := VerdictPass, report := "rec-rev" }

/-- The carried re-admission (`EngineWrite.readmit`): generation 4, no runs. -/
def readmitted (s : State) : State := { s with generation := 4, runs := [] }

def r2 : State := factOf r1 [.write (readmitted r1)] 310

/-- GitHub's write: a person merges `m`'s own pull request #12 to main. -/
def mergedM (s : State) : State :=
  { s with pullRequest := { s.pullRequest with state := PullRequestMerged },
           tasks := s.tasks.set 1 { (s.tasks.getD 1 default) with pullState := PullRequestMerged } }

def r3 : State := factOf r2 [.write (mergedM r2)] 320

def tRun : OpenRun :=
  { (default : OpenRun) with generation := 4, task := "t", place := 1, role := Implementer, claim := "i", entry := 2 }
def startedT (s : State) : State := { s with openRuns := s.openRuns ++ [tRun] }

def implReport : Report :=
  { (default : Report) with
    key := "impl-2", claim := "i", role := Implementer, task := "t", generation := 4, serving := 4, entry := 2,
    commit := "h1", summary := "again", body := "{\"impl\":2}", write := WriteWritten, record := "rec-impl",
    version := 1, session := "s-impl" }

def oweEffect : Core.EffectID := (r3.owed.headD default).effect

/-- Fact 4's state before its report: `t`'s run started and its start delivered; `m`, on main, waits at its review. -/
def beforeReport4 : State := runActs r3 [.write (startedT r3), .event (NewDelivered 400 oweEffect)]

/-- Fact 4's report, `t`'s implementer's at `h1`, and what it emits: the step's own settle of the attestations runs
in it. -/
def report4 : State × List Effect := step beforeReport4 (NewReport 410 implReport)

/-- Fact 4: its acts (`MainGate.lean:273-275`), then its close. -/
def r4 : State := closeFact report4.1 420

def answer : List Input := [{ key := "head:t", head := "h1" }]
def readOf (s : State) : State := withTask s 0 { (s.tasks.getD 0 default) with joinedInputs := answer }

def r5 : State := factOf r4 [.write (readOf r4)] 500

/-! ## The close's new fact, read off a workflow state -/

/-- The close's `unmerged` fact read off a workflow state by its loader contract (`Close.Rules.Facts.unmerged`): each
task whose steps passed and whose passed head no merged head holds: it is not on main (`onMain`: neither its own pull
request merged to main nor an ancestry read put its passed head on main), and no task whose own pull request merged to
main joined it at that head (a join records trusted ancestry reads, `record/plan.go:326-328`). -/
def unmergedHeads (s : State) : List (String × String) :=
  (s.tasks.filter fun u => stepsPassed u && u.passedHead != "" && !onMain u &&
    !s.tasks.any (fun m => onMainByOwnPullRequest m && headOf m.joinedInputs u.id == u.passedHead)).map
    fun u => (u.id, u.passedHead)

/-! ## The route -/

/-- The route to fact 4's report is ProgressProof's: `m` waits for attestation with its pass of `t` at `h0` (fact 1);
`t` is returned (fact 2); `m` is on main (fact 3); before fact 4's report `t` runs, and `m`, on main, still waits for
attestation at its review, as it stood after fact 3. -/
theorem route_to_fact4 :
    r1.evidence = [passH0] ∧ (r1.tasks.getD 1 default).wait = WaitAttestation ∧
      (r2.tasks.getD 0 default).state = TaskRunning ∧ (r2.tasks.getD 1 default).wait = WaitAttestation ∧
      onMain (r3.tasks.getD 1 default) = true ∧ (r3.tasks.getD 1 default).wait = WaitAttestation ∧
      (beforeReport4.tasks.getD 0 default).state = TaskRunning ∧
      beforeReport4.tasks.getD 1 default = r3.tasks.getD 1 default := by
  refine ⟨?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_⟩ <;> decide +kernel

/-- **Fact 4's report is refused on the combined copy** (it took `m`'s merge on `infra-6532/main-gate` 2fb471c5): fact 3
merged the issue's own pull request #12 at `hm`, and LEGION's ruling of 2026-12-18 15:40Z refuses an implementer's
hand-off on the issue's pull request merged at another head (`implementsOnSettledPullRequest`, 409
`HANDOFF_NO_PULL_REQUEST`): `t` still runs at its implementation, its passed head `h0`, and `m`, on main, still waits for
attestation at its review. With the issue's pull request left open (only `m`'s own merged), the report passes `t` at
`h1`, and the settle's stale-join rejoin (LEGION 2026-12-18 20:16Z) rejoins `m`, on main, its join holding `t` at `h0`,
rather than moving it to its merge (`scratch/MergeG2/MGEval.lean` on `infra-6532/progress-b`). -/
theorem fact4_takes_merge :
    report4.2.map (·.kind) = [EffectRefuse] ∧ (report4.2.headD default).refuse.code = "HANDOFF_NO_PULL_REQUEST" ∧
      (report4.1.tasks.getD 0 default).state = TaskRunning ∧ (report4.1.tasks.getD 1 default).wait = WaitAttestation ∧
      onMain (report4.1.tasks.getD 1 default) = true := by
  refine ⟨?_, ?_, ?_, ?_, ?_⟩ <;> decide +kernel

/-- **The route's end on the combined copy.** `m`, on main, waits for attestation at its review, its join holding `t` at
`h0`; `t` runs at its implementation, passed at `h0` and its head read at `h1`; the close is a fixpoint of the workflow
core; no passed head is unmerged (`t` is not passed). -/
theorem route_ends_merged :
    (r5.tasks.getD 1 default).state = TaskRunning ∧ (r5.tasks.getD 1 default).wait = WaitAttestation ∧
      onMain (r5.tasks.getD 1 default) = true ∧
      (r5.tasks.getD 0 default).state = TaskRunning ∧ (r5.tasks.getD 0 default).passedHead = "h0" ∧
      headOf (r5.tasks.getD 1 default).joinedInputs "t" = "h0" ∧
      closeFact r5 600 = r5 ∧ unmergedHeads r5 = [] := by
  refine ⟨?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_⟩ <;> decide +kernel

/-- Fact 3 with only `m`'s own pull request merged to main: the issue's pull request #12 stays open at `hm`. -/
def mergedOwnOnly (s : State) : State :=
  { s with tasks := s.tasks.set 1 { (s.tasks.getD 1 default) with pullState := PullRequestMerged } }

def r3c : State := factOf r2 [.write (mergedOwnOnly r2)] 320

def report4c : State × List Effect :=
  step (runActs r3c [.write (startedT r3c), .event (NewDelivered 400 (r3c.owed.headD default).effect)])
    (NewReport 410 implReport)

/-- **The control of `fact4_takes_merge`.** With the issue's pull request open, fact 4's report is taken: `t` passes at
`h1`, and the settle's stale-join rejoin (LEGION 2026-12-18 20:16Z) rejoins `m`, on main, its join holding `t` at `h0`:
running at its review, waiting for its join, attempt 2; no merge is taken. -/
theorem fact4_control :
    (report4c.1.tasks.getD 0 default).state = TaskPassed ∧ (report4c.1.tasks.getD 0 default).passedHead = "h1" ∧
      onMain (report4c.1.tasks.getD 1 default) = true ∧
      (report4c.1.tasks.getD 1 default).wait = WaitJoin ∧ (report4c.1.tasks.getD 1 default).joinAttempt = 2 ∧
      (report4c.1.tasks.getD 1 default).«at» = 1 ∧
      report4c.2.any (fun e => e.kind == EffectTakeMerge) = false := by
  refine ⟨?_, ?_, ?_, ?_, ?_, ?_, ?_⟩ <;> decide +kernel

/-- **What can move at the route's end.** `m` waits at its review for its join to be ready, which waits on `t`; `t`
runs at its implementation, its run of generation 4 open and its row not completed, so its report is owed (M3). Each
report at a head other than the merged `hm` is refused (409 `HANDOFF_NO_PULL_REQUEST`) until an own pull request of
the issue is open again, as fact 4's was. -/
theorem route_next_moves :
    r5.openRuns.any (fun r => r.task == "t" && r.place == 1 && r.generation == r5.generation) = true ∧
      (rowAt r5.rows "t" 1 Implementer).completed = 0 ∧ (r5.tasks.getD 0 default).wait = "" ∧
      (step r5 (NewReport 610 { implReport with key := "impl-3" })).2.map (·.kind) = [EffectRefuse] ∧
      ((step r5 (NewReport 610 { implReport with key := "impl-3" })).2.headD default).refuse.code =
        "HANDOFF_NO_PULL_REQUEST" := by
  refine ⟨?_, ?_, ?_, ?_, ?_⟩ <;> decide +kernel

/-! ## The Go table (`core/workflow/main_gate_table_test.go`, `TestMainGateTable`), field for field -/

/-- `t` implements, passed at `h1`, a read of its own head `h1` standing, in `state`. -/
def tableT (st : TaskState) : Task :=
  { (default : Task) with
    id := "t", line := [implStep], «at» := 1, state := st, passedHead := "h1", joinedHead := "h1",
    joinedInputs := [{ key := "head:t", head := "h1" }] }

/-- `m` waits for attestation at its review, its join holding `t` at `h0` in `hm`, its own pull request #12 in state
`pull` at `hm`. -/
def tableM (pull : String) : Task :=
  { (default : Task) with
    id := "m", line := [reviewStep, mergeStep], «at» := 1, state := TaskRunning, wait := WaitAttestation, needs := ["t"],
    joinedHead := "hm", joinedInputs := [{ key := "head:m", head := "hm" }, { key := "t", head := "h0" }], joinAttempt := 1,
    pullState := pull, pullHead := "hm" }

/-- The issue at `mainGate`, as the Go test builds it. -/
def tableAt (t : Task) (pull : String) : State :=
  { (default : State) with
    issue := "L-7", tree := "L-1", generation := 4, owner := "L-1/architect", attests := true, movedAt := 100,
    tasks := [t, tableM pull],
    pullRequest := { (default : PullRequest) with
      state := pull, head := "hm", repo := "o/r", number := 12, task := "m", mergeState := "clean" },
    rows := [{ (default : Row) with
      task := "m", place := 1, role := Reviewer,
      decision := { (default : ReviewDecision) with state := DecisionApproved, head := "hm", body := "lgtm" } }],
    runs := [{ (default : Run) with task := "t", place := 1, role := Implementer, claim := "i", entry := 2, given := true }],
    evidence := [passH0] }

/-- `TestMainGateTable`'s three cases at a `Settle`, on the copy since LEGION's decision of 2026-12-19 02:28:59Z (the
waiting rejoin takes a task on main too): `m`'s join holds `t` at `h0` while `t` passed at `h1`, so in each case the
settle rejoins `m` (running at its review, waiting for its join, attempt 2) and takes no merge: on main with `t`
passed (`main_gate_moves`), with `m`'s own pull request open (`open_rejoins`), and on main with `t` done
(`input_done_moves`). -/
theorem go_table :
    let moves := step (tableAt (tableT TaskPassed) PullRequestMerged) (NewSettle 600)
    let open_ := step (tableAt (tableT TaskPassed) PullRequestOpen) (NewSettle 600)
    let done := step (tableAt (tableT TaskDone) PullRequestMerged) (NewSettle 600)
    (moves.1.tasks.getD 1 default).state = TaskRunning ∧ (moves.1.tasks.getD 1 default).wait = WaitJoin ∧
      (moves.1.tasks.getD 1 default).joinAttempt = 2 ∧ moves.2.any (fun e => e.kind == EffectTakeMerge) = false ∧
      (moves.1.tasks.getD 0 default).state = TaskPassed ∧
      (open_.1.tasks.getD 1 default).state = TaskRunning ∧ (open_.1.tasks.getD 1 default).wait = WaitJoin ∧
      (open_.1.tasks.getD 1 default).joinAttempt = 2 ∧
      open_.2.any (fun e => e.kind == EffectTakeMerge) = false ∧
      (done.1.tasks.getD 1 default).state = TaskRunning ∧ (done.1.tasks.getD 1 default).wait = WaitJoin ∧
      (done.1.tasks.getD 1 default).joinAttempt = 2 ∧ done.2.any (fun e => e.kind == EffectTakeMerge) = false := by
  refine ⟨?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_⟩ <;> decide +kernel

/-- **The table before LEGION's decision of 2026-12-19 02:28:59Z is false on the copy**: on main, `m` no longer moves on
into its merge and takes #12, with `t` passed or done; the waiting rejoin takes it first. -/
theorem old_go_table_false :
    let moves := step (tableAt (tableT TaskPassed) PullRequestMerged) (NewSettle 600)
    let done := step (tableAt (tableT TaskDone) PullRequestMerged) (NewSettle 600)
    ¬ ((moves.1.tasks.getD 1 default).state = TaskVerifying ∧ (moves.1.tasks.getD 1 default).«at» = 2 ∧
      moves.2.any (fun e => e.kind == EffectTakeMerge && e.merge.number == 12 && e.step.task == "m") = true) ∧
    ¬ ((done.1.tasks.getD 1 default).state = TaskVerifying ∧ (done.1.tasks.getD 1 default).«at» = 2 ∧
      done.2.any (fun e => e.kind == EffectTakeMerge && e.merge.number == 12 && e.step.task == "m") = true) := by
  refine ⟨fun h => ?_, fun h => ?_⟩
  · have hv : ((step (tableAt (tableT TaskPassed) PullRequestMerged) (NewSettle 600)).1.tasks.getD 1 default).state ≠
        TaskVerifying := by decide +kernel
    exact hv h.1
  · have hv : ((step (tableAt (tableT TaskDone) PullRequestMerged) (NewSettle 600)).1.tasks.getD 1 default).state ≠
        TaskVerifying := by decide +kernel
    exact hv h.1

/-- info: 'Workflow.Witnesses.MainGateRoute.route_to_fact4' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms route_to_fact4
/-- info: 'Workflow.Witnesses.MainGateRoute.fact4_takes_merge' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms fact4_takes_merge
/-- info: 'Workflow.Witnesses.MainGateRoute.route_ends_merged' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms route_ends_merged
/-- info: 'Workflow.Witnesses.MainGateRoute.go_table' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms go_table
/-- info: 'Workflow.Witnesses.MainGateRoute.fact4_control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms fact4_control
/-- info: 'Workflow.Witnesses.MainGateRoute.route_next_moves' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms route_next_moves
/--
info: 'Workflow.Witnesses.MainGateRoute.old_go_table_false' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms old_go_table_false

end Workflow.Witnesses.MainGateRoute
