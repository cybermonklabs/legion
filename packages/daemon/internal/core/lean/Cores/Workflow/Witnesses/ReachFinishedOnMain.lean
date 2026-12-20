import Cores.Workflow.ProgressClose

/-!
# The routes to `FinishedAttesterUncovered`'s on-main cases now move (INFRA-6532)

The exclusion as it stood at `infra-6532/progress-g2` f4610ac2: an open attesting task `t`'s attestation reaches an
attester `u` that is finished, does not cover its inputs, whose every input other than itself passed its steps, and
that the done-attester rerun did not take. This file built the two on-main cases the copy then left, and a route of
five facts the engine can apply to the second, from a state that keeps `Inv` where every open task has a next move.
On this copy both move, and the exclusion is narrowed to the cases neither the rerun nor the passed attester's rejoin
takes (`ProgressClose.FinishedAttesterUncovered`, `RejoinsPassed`).

## A done attester on main (`testerOnMain`): rerun now

`t = a` implements and passed again at `h1`, its own head read; `u = b` tests `a`, is done, its last passed head on
main, its evidence a pass of `a` at `h0`. The rerun of the done attesters takes `b` on main too (LEGION 2026-12-18
20:55Z, `OnMainRerun.rerun_on_main`): the close at 300 rejoins it (`witness_rerun`). The state is planted against the
rerun that skipped it in `Faults/FinishedOnMainRerun.lean`. Control (`witness_off_main`): the same with `b` off main.

## A passed attester on main: the route, which now moves

Fixture `r0` (three tasks): `a` implements, passed at `h0`, its own head read; `b` tests `a` (needs `a`), passed at
`hb` with a pass of `a` at `h0`, its own pull request (the one Legion opens for a task that implements nothing,
`daemon/outbox_task_branch.go:149-157`) open at `hb`; `c` tests `a` (needs `a`), joined at `hc0`, its tester's run open
and the report owed (M3). `a` is not done: `c` does not cover it yet.

* Fact 1 (`acts1`): `c`'s tester fails `a` at `hc0`. `returnAttested` makes `c` wait for its attestation and returns
  `a` (`revocable`: passed, not on main) to its implementation step, its start owed, its passed head `h0` kept.
* Fact 2 (`acts2`): a person merges `b`'s own pull request to main (`EngineWrite.gitHub`). `b` stands on main.
* Fact 3 (`acts3`): `a`'s run starts (`EngineWrite.startRun`), its start is delivered, its implementer passes it at
  `h1`. The close's settle rejoins `c` (its fail of `a` at `h0` is stale) and `b`: its join of `a` at `h0` is stale,
  and the rejoin of a stale join takes an attester whose own work is on main (LEGION 2026-12-18 20:16Z, Main's
  decision for both rejoin cases). `a`'s read is due (M4).
* Fact 4 (`acts4`): the read's answer (`EngineWrite.readAnswer`, under `ReadAnswerOK`): `a`'s own head read at `h1`.
* Fact 5 (`acts5`): the join's answer of `c`, the start of `c`'s run, and `c`'s tester's pass of `a` at `h1`. `b` runs
  waiting for its join (M5), `a` waits for `b` (M6) and `c` for its need `a` (M6): every open task has a next move
  (`r5_moves`). Before the rule the close passed over `b` at fact 3 and the route ended at the exclusion with `a` stuck.

Control (`control_not_on_main`): without fact 2, fact 3's close rejoins `b` too (M5).

## Go's side

At daemon-cutover 1f57adef46e55 Go has no `passedHeadOnMain`; `onMain` is the task's own pull request merged to main,
which is what this route uses, so the route reads as today's Go. The copy's `passedHeadOnMain` is model first (the
loader's planned read, `Fact.lean:165-169`: whether the task's *last passed* head is an ancestor of the base branch, at
every load). Under that read, fact 2 also puts `a`'s kept head `h0` on main (`b`'s read head `hb` holds `h0`: the
copy's `attestationOf` takes a tester's commit only with proof that it holds the input, `Attest.lean:487-495`, as Go's
API does, `api/attestation.go:55-104`), so the loader reads `a` on main while it runs again, and off main once it passed
at `h1`. Between facts 2 and 3, while `a` runs, no rule of the copy that the route applies reads `onMain a`: each reader
asks also that the task passed (`revocable`, `standsOnMain`, `Attest.lean:78, 621`; `Step.lean:585, 986, 999`), that it
implements nothing (`Step.lean:491, 509, 536`), merges (`Attest.lean:859`) or stands at a review (`Step.lean:517`;
`Review.lean:426, 463`), or reads a failure or late review naming it (`Attest.lean:426, 440, 528`), and none names `a`
there. So the route's end state is the one that loader reads. The order matters: `ProgressCloseCx.lean:350-352` names a
route where the ancestry read marks `b` first and a failure then returns `a`; under the planned loader that read marks
`a` (at `h0`) in the same load, and a task on main is not `revocable`, so that order is not Go's. This route returns `a`
first.

`control_flag_cleared` reads the planned loader's mark beside the answer: where the ancestry write also marks `a` at
fact 2 (as the planned loader would), the copy now clears `a.passedHeadOnMain` when `a` passes at `h1`, so it reads
`a` off main as that loader does (at `infra-6532/progress-g2` ee3e8e5d the mark outlived the head:
`control_flag_outlives_head`).

Go at daemon-cutover 1f57adef46e55 rejoined no task whose own pull request merged to main (`core/workflow/attest.go:
967-971`, `:984-986`), so it left `b` as the copy once did; main's engine rejoins such a task on a stale join
(`workflow/attestation.go:672-677` at 3161ca6b), which is the rule this copy now has (LEGION 2026-12-18 20:16Z).
-/

open Workflow Workflow.Progress Workflow.Progress.Close

namespace Workflow.Witnesses.ReachFinishedOnMain

/-! Decidable instances, as `ProgressCloseCx.lean:43-68`. -/
instance (state : String) (b : Bool) : Decidable (MergedToMain state b) := by unfold MergedToMain; infer_instance
instance heldStartExists (s : State) (t : Task) : Decidable (∃ i, HeldStart s t i) :=
  decidable_of_iff (∃ i, i < s.agentWaiters.length ∧ HeldStart s t i)
    ⟨fun ⟨i, _, h⟩ => ⟨i, h⟩, fun ⟨i, h⟩ => ⟨i, h.1, h⟩⟩
instance (u : Task) : Decidable (Rows.ImplementsAtSteps u) := by unfold Rows.ImplementsAtSteps; infer_instance
instance (s : State) : Decidable (Rows.Contract s) := by unfold Rows.Contract; infer_instance
instance (s : State) : Decidable (OneMerge s) := by unfold OneMerge; infer_instance
instance (s : State) : Decidable (OwesApart s) := by unfold OwesApart; infer_instance
instance (s : State) : Decidable (EntriesBelow s) := by unfold EntriesBelow; infer_instance
instance (s : State) : Decidable (RunsApart s) := by unfold RunsApart; infer_instance
instance (s : State) (o : Owe) : Decidable (StartMatches s o) := by unfold StartMatches; infer_instance
instance (l : List Effect) : Decidable (IdsPositive l) := by unfold IdsPositive; infer_instance
instance (s : State) (t : Task) : Decidable (IdleCarried s t) := by unfold IdleCarried; infer_instance
instance (s : State) (t : Task) : Decidable (Carried s t) := by unfold Carried; infer_instance
instance (P : List (String × Int64)) (s : State) : Decidable (Ledger P s) := by unfold Ledger; infer_instance
instance (s : State) : Decidable (Occupants s) := by unfold Occupants; infer_instance
instance (s : State) : Decidable (NoHolds s) := by unfold NoHolds; infer_instance
instance (s : State) (t : Task) : Decidable (OpenTask s t) := by unfold OpenTask; infer_instance
instance (s : State) (t : Task) : Decidable (OpenAttesting s t) := by unfold OpenAttesting; infer_instance

syntax "contract_dec " term : tactic
macro_rules
  | `(tactic| contract_dec $r) =>
    `(tactic| (unfold Contract; refine ⟨?_, ?_, ?_, ⟨$r, ?_⟩, ?_⟩ <;> decide +kernel))

syntax "inv_dec " term : tactic
macro_rules
  | `(tactic| inv_dec $r) =>
    `(tactic| (unfold Workflow.Progress.Inv; exact ⟨by contract_dec $r, by decide +kernel, by decide +kernel, by decide +kernel⟩))

theorem not_progressing_at {reaches : Notice → Prop} {s : State} {t : Task} (hout : s.outOfWorkflow = false)
    (ho : OpenTask s t) (h : ¬ NextMove reaches s t) : ¬ Progressing reaches s :=
  fun hp => h (hp hout t ho)

/-- A state of three tasks: each task of it is one of the three. -/
theorem three_tasks {s : State} {P : Task → Prop}
    (hl : s.tasks = [s.tasks.getD 0 default, s.tasks.getD 1 default, s.tasks.getD 2 default])
    (h0 : P (s.tasks.getD 0 default)) (h1 : P (s.tasks.getD 1 default)) (h2 : P (s.tasks.getD 2 default)) :
    ∀ t ∈ s.tasks, P t := by
  intro t ht
  rw [hl] at ht
  simp only [List.mem_cons, List.mem_nil_iff, or_false] at ht
  rcases ht with rfl | rfl | rfl <;> assumption

def implStep : LineStep :=
  { (default : LineStep) with
    phase := Implementing, role := Implementer, claim := "i", implements := true, type := TypeImplementation }
def testStep : LineStep := { (default : LineStep) with phase := Testing, role := Tester, claim := "q", attests := true }

/-! ## The witness, with mainGate merged (`ProgressCloseCx.lean:319-337`, copied: that module's `.olean` is not built
on this branch) -/

def inputAgain : Task :=
  { (default : Task) with
    id := "a", line := [implStep], «at» := 1, state := TaskPassed, passedHead := "h1", joinedHead := "h1",
    joinedInputs := [{ key := "head:a", head := "h1" }] }
def mainTester : Task :=
  { (default : Task) with
    id := "b", line := [testStep], «at» := 1, state := TaskDone, needs := ["a"], passedHead := "hb", joinedHead := "hb",
    joinedInputs := [{ key := "a", head := "h0" }], passedHeadOnMain := true }
def testerOnMain : State :=
  { (default : State) with
    generation := 1, attests := true, tasks := [inputAgain, mainTester], runningAgentsKnown := true,
    evidence := [{ (default : Attestation) with
      task := "a", attester := "b", position := 1, sourceHead := "h0", readHead := "r0", verdict := VerdictPass }] }

def testerRank (x : String) : Nat := if x = "b" then 1 else 0

/-- **The done attester on main is rerun now** (LEGION 2026-12-18 20:55Z, `OnMainRerun.rerun_on_main`). The close at
300 rejoins `b`, done and on main, whose evidence of `a` is stale: it waits for its join (M5). Before the decision the
close left `testerOnMain` as it was and `a` had no next move (`witness_stuck` at `infra-6532/progress-g2` ee3e8e5d;
planted in `Faults/FinishedOnMainRerun.lean`). -/
theorem witness_rerun :
    Workflow.Progress.Inv testerOnMain ∧ rerunsDone testerOnMain mainTester = true ∧
      ((closeFact step testerOnMain 300 [] []).tasks.getD 1 default).wait = WaitJoin :=
  ⟨by inv_dec testerRank, by decide +kernel, by decide +kernel⟩

/-- The control: the same state with `b` off main is taken by the done-attester rerun: the close leaves `b` waiting for
its join (M5). -/
def offMain : State :=
  { testerOnMain with tasks := [inputAgain, { mainTester with passedHeadOnMain := false }] }

theorem witness_off_main :
    rerunsDone offMain (offMain.tasks.getD 1 default) = true ∧
      ((closeFact step offMain 300 [] []).tasks.getD 1 default).wait = WaitJoin := by
  refine ⟨?_, ?_⟩ <;> decide +kernel

/-! ## The route: the fixture -/

def testB : LineStep :=
  { (default : LineStep) with phase := Testing, role := Tester, claim := "q", attests := true, type := TypeTesting }
def testC : LineStep :=
  { (default : LineStep) with phase := Testing, role := Tester, claim := "qc", attests := true, type := TypeTesting }

/-- `a`: implements, passed at `h0`, its own head read. -/
def aTask : Task :=
  { (default : Task) with
    id := "a", line := [implStep], «at» := 1, state := TaskPassed, passedHead := "h0", joinedHead := "h0",
    joinedInputs := [{ key := "head:a", head := "h0" }] }
/-- `b`: tests `a`, passed at `hb`; its own pull request open at `hb`. -/
def bTask : Task :=
  { (default : Task) with
    id := "b", line := [testB], «at» := 1, state := TaskPassed, needs := ["a"], passedHead := "hb", joinedHead := "hb",
    joinedInputs := [{ key := "a", head := "h0" }], joinAttempt := 1, pullState := PullRequestOpen, pullHead := "hb" }
/-- `c`: tests `a`, joined at `hc0`, at its test. -/
def cTask : Task :=
  { (default : Task) with
    id := "c", line := [testC], «at» := 1, state := TaskRunning, needs := ["a"], joinedHead := "hc0",
    joinedInputs := [{ key := "a", head := "h0" }], joinAttempt := 1 }

/-- `b`'s pass of `a` at `h0`, read at `hb`. -/
def bPassA : Attestation :=
  { (default : Attestation) with
    task := "a", attester := "b", position := 1, entry := 1, attempt := 1, sourceHead := "h0", readHead := "hb",
    verdict := VerdictPass, report := "rec-b" }

def cRun : OpenRun :=
  { (default : OpenRun) with generation := 3, task := "c", place := 1, role := Tester, claim := "qc", entry := 2 }

def r0 : State :=
  { (default : State) with
    issue := "L-7", tree := "L-1", generation := 3, owner := "L-1/architect", attests := true, movedAt := 100,
    runningAgentsKnown := true, lastEffect := 9, tasks := [aTask, bTask, cTask],
    pullRequest := { (default : PullRequest) with state := PullRequestOpen, head := "hp", repo := "o/r", number := 12 },
    evidence := [bPassA],
    runs := [{ (default : Run) with task := "a", place := 1, role := Implementer, claim := "i", entry := 1, given := true },
             { (default : Run) with task := "b", place := 1, role := Tester, claim := "q", entry := 1, given := true },
             { (default : Run) with task := "c", place := 1, role := Tester, claim := "qc", entry := 2, given := true }],
    entries := [{ role := Implementer, entry := 1 }, { role := Tester, entry := 2 }],
    openRuns := [cRun] }

/-- The plan's needs: `a` below `b` and `c`. -/
def rank (id : String) : Nat := if id == "a" then 0 else 1

theorem r0_inv : Workflow.Progress.Inv r0 := by inv_dec rank

/-- `c`'s report is owed (M3); `a` waits for `c`, an attester that reads it and does not cover it yet (M6); `b` waits
for its need `a` (M6). -/
theorem r0_progressing (reaches : Notice → Prop) : Progressing reaches r0 := by
  intro _ x ⟨hx, hF⟩
  have hc : NextMove reaches r0 (r0.tasks.getD 2 default) :=
    .report (by decide +kernel) (by decide +kernel) (Workflow.Progress.Close.reportOpen_of_by (by decide +kernel))
  have ha : NextMove reaches r0 (r0.tasks.getD 0 default) :=
    .waitsOn (by decide +kernel)
      (WaitsFor.attester (u := r0.tasks.getD 2 default) (x := (r0.tasks.getD 0 default).id) (by decide +kernel)
        (by decide +kernel) (by decide +kernel) AttestReach.self (by decide +kernel) (by decide +kernel)
        (by decide +kernel)) hc
  have hb : NextMove reaches r0 (r0.tasks.getD 1 default) :=
    .waitsOn (by decide +kernel) (WaitsFor.need (by decide +kernel) (by decide +kernel) (by decide +kernel)) ha
  exact three_tasks (P := fun x => Finished x = false → NextMove reaches r0 x) (by decide +kernel)
    (fun _ => ha) (fun _ => hb) (fun _ => hc) x hx hF

/-! ## Fact 1: `c`'s tester fails `a` -/

def cFail : Report :=
  { (default : Report) with
    key := "test-c2", claim := "qc", role := Tester, task := "c", generation := 3, serving := 3, entry := 2,
    commit := "hc0", verdict := VerdictFail, summary := "a fails", body := "{\"test\":2}", write := WriteWritten,
    record := "rec-c", version := 1, session := "s-c" }

def acts1 : List Act := [.event (NewReport 200 cFail)]
def r1 : State := factOf step r0 acts1 210 [] []

theorem acts1_ok : FactActs step 210 [] [] r0 [] acts1 := by
  refine ⟨trivial, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_⟩ <;> decide +kernel

def cFailA : Attestation :=
  { task := "a", attester := "c", position := 1, entry := 2, attempt := 1, sourceHead := "h0", readHead := "hc0",
    verdict := VerdictFail, report := "rec-c" }

/-- Fact 1 as the copy takes it: `a` runs again at its implementation step, its start owed, its passed head kept; `c`
waits for its attestation; `b` is passed with its pass of `a` at `h0`. -/
theorem fact1_route :
    (r1.tasks.getD 0 default).state = TaskRunning ∧ (r1.tasks.getD 0 default).passedHead = "h0" ∧
      StartOwed r1 (r1.tasks.getD 0 default) ∧ (r1.tasks.getD 2 default).wait = WaitAttestation ∧
      (r1.tasks.getD 1 default).state = TaskPassed ∧ r1.evidence = [bPassA, cFailA] := by
  refine ⟨?_, ?_, ?_, ?_, ?_, ?_⟩ <;> decide +kernel

theorem r1_inv : Workflow.Progress.Inv r1 := by inv_dec rank

/-- `a`'s start is owed (M1); `b` and `c` wait for their need `a` (M6). -/
theorem r1_progressing (reaches : Notice → Prop) : Progressing reaches r1 := by
  intro _ x ⟨hx, hF⟩
  have ha : NextMove reaches r1 (r1.tasks.getD 0 default) := .owed (by decide +kernel) (by decide +kernel)
  exact three_tasks (P := fun x => Finished x = false → NextMove reaches r1 x) (by decide +kernel) (fun _ => ha)
    (fun _ => .waitsOn (by decide +kernel) (WaitsFor.need (by decide +kernel) (by decide +kernel) (by decide +kernel)) ha)
    (fun _ => .waitsOn (by decide +kernel) (WaitsFor.need (by decide +kernel) (by decide +kernel) (by decide +kernel)) ha)
    x hx hF

/-! ## Fact 2: a person merges `b`'s own pull request to main -/

def mergedB (s : State) : State :=
  { s with tasks := s.tasks.set 1 { (s.tasks.getD 1 default) with pullState := PullRequestMerged } }

def acts2 (s : State) : List Act := [.write (mergedB s)]
def r2 : State := factOf step r1 (acts2 r1) 300 [] []

set_option maxRecDepth 100000 in
theorem acts2_ok : FactActs step 300 [] [] r1 [] (acts2 r1) := by
  refine ⟨trivial, _, [], EngineWrite.gitHub r1 (mergedB r1) (fun _ h _ => absurd h (by decide +kernel))
    ⟨fun h => h, fun _ _ _ => rfl, by decide +kernel, by decide +kernel, rfl⟩ (by decide +kernel), by contract_dec rank,
    by decide +kernel, by decide +kernel, ?_⟩
  refine ⟨by decide +kernel, by decide +kernel, rfl, by decide +kernel, rfl, trivial⟩

/-- `b` stands on main by its own pull request, so it is finished; `a`'s start is still owed. -/
theorem fact2_route :
    onMain (r2.tasks.getD 1 default) = true ∧ standsOnMain (r2.tasks.getD 1 default) = true ∧
      Finished (r2.tasks.getD 1 default) = true ∧ StartOwed r2 (r2.tasks.getD 0 default) := by
  refine ⟨?_, ?_, ?_, ?_⟩ <;> decide +kernel

theorem r2_inv : Workflow.Progress.Inv r2 := by inv_dec rank

/-- `a`'s start is owed (M1); `c` waits for its need `a` (M6); `b` is finished. -/
theorem r2_progressing (reaches : Notice → Prop) : Progressing reaches r2 := by
  intro _ x ⟨hx, hF⟩
  have ha : NextMove reaches r2 (r2.tasks.getD 0 default) := .owed (by decide +kernel) (by decide +kernel)
  exact three_tasks (P := fun x => Finished x = false → NextMove reaches r2 x) (by decide +kernel) (fun _ => ha)
    (fun h => absurd h (by decide +kernel))
    (fun _ => .waitsOn (by decide +kernel) (WaitsFor.need (by decide +kernel) (by decide +kernel) (by decide +kernel)) ha)
    x hx hF

/-! ## Fact 3: `a`'s run starts, its start is delivered, its implementer passes it at `h1` -/

/-- `a`'s implementer's run, entry 2: the open run and the run the loader reads. -/
def aRun : OpenRun :=
  { (default : OpenRun) with generation := 3, task := "a", place := 1, role := Implementer, claim := "i", entry := 2 }
def aRunRow : Run :=
  { (default : Run) with task := "a", place := 1, role := Implementer, claim := "i", entry := 2, given := true }

/-- The run's start (`EngineWrite.startRun`): the open run, the run, the role's entry raised, no sign-off to clear. -/
def startedA (s : State) : State := startWrite s aRun aRunRow (withoutSignOffAt s aRun.task aRun.place)

def aReport : Report :=
  { (default : Report) with
    key := "impl-a2", claim := "i", role := Implementer, task := "a", generation := 3, serving := 3, entry := 2,
    commit := "h1", summary := "fixed", body := "{\"impl\":2}", write := WriteWritten, record := "rec-a2",
    version := 1, session := "s-a" }

def oweEffect : Core.EffectID := (r2.owed.headD default).effect

def acts3 (s : State) : List Act :=
  [.write (startedA s), .event (NewDelivered 400 oweEffect), .event (NewReport 410 aReport)]
def r3 : State := factOf step r2 (acts3 r2) 420 [] []

theorem acts3_ok : FactActs step 420 [] [] r2 [] (acts3 r2) := by
  refine ⟨trivial, [], [(aRun.task, aRun.place)],
    .startRun r2 aRun aRunRow _ (by decide +kernel) (by decide +kernel) (by decide +kernel) (by decide +kernel)
      (by decide +kernel) (by decide +kernel) (by decide +kernel) (by decide +kernel) (Or.inl rfl)
      (by unfold StartsStep; decide +kernel) (by decide +kernel) (by decide +kernel),
    by contract_dec rank, by decide +kernel, by decide +kernel, ?_⟩
  refine ⟨trivial, ?_, ?_, trivial, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_⟩ <;> decide +kernel

/-- Fact 3 as the copy takes it: `a` passed at `h1`, its read due; the close rejoined `c` (its fail of `a` at `h0` is
stale) and `b`, on main, whose join of `a` at `h0` is stale too: the settle's rejoin of a stale join takes an attester
whose own work is on main (LEGION 2026-12-18 20:16Z). -/
theorem fact3_route :
    (r3.tasks.getD 0 default).state = TaskPassed ∧ (r3.tasks.getD 0 default).passedHead = "h1" ∧
      ReadDue r3 (r3.tasks.getD 0 default) ∧ (r3.tasks.getD 2 default).wait = WaitJoin ∧
      (r3.tasks.getD 1 default).state = TaskRunning ∧ (r3.tasks.getD 1 default).wait = WaitJoin ∧
      onMain (r3.tasks.getD 1 default) = true := by
  refine ⟨?_, ?_, ?_, ?_, ?_, ?_, ?_⟩ <;> decide +kernel

theorem r3_inv : Workflow.Progress.Inv r3 := by inv_dec rank

/-- `a`'s read is due (M4); `b` and `c` wait for their joins (M5). -/
theorem r3_progressing (reaches : Notice → Prop) : Progressing reaches r3 := by
  intro _ x ⟨hx, hF⟩
  exact three_tasks (P := fun x => Finished x = false → NextMove reaches r3 x) (by decide +kernel)
    (fun _ => .read (by decide +kernel) (by decide +kernel)) (fun _ => .join (by decide +kernel) (by decide +kernel))
    (fun _ => .join (by decide +kernel) (by decide +kernel)) x hx hF

/-! ## Fact 4: the read of `a`'s head answers -/

def answer : List Input := [{ key := "head:a", head := "h1" }]
def readOf (s : State) : State :=
  withTask s 0 { taskAt s 0 with joinedInputs := PullHeadRules.answered (taskAt s 0) answer,
                                 readCompared := (readInputs s (taskAt s 0)).1, readComparedKnown := true }

def acts4 (s : State) : List Act := [.write (readOf s)]
def r4 : State := factOf step r3 (acts4 r3) 500 [] []

theorem acts4_ok : FactActs step 500 [] [] r3 [] (acts4 r3) := by
  refine ⟨trivial, [], [], .readAnswer r3 0 answer (by decide +kernel) (by decide +kernel) (by decide +kernel)
    (by decide +kernel) (by decide +kernel), by contract_dec rank, by decide +kernel, by decide +kernel, ?_⟩
  refine ⟨by decide +kernel, by decide +kernel, rfl, by decide +kernel, rfl, trivial⟩

theorem r4_inv : Workflow.Progress.Inv r4 := by inv_dec rank

/-- `b` and `c` wait for their joins (M5); `a` waits for `c`, an attester that reads it and does not cover it (M6). -/
theorem r4_progressing (reaches : Notice → Prop) : Progressing reaches r4 := by
  intro _ x ⟨hx, hF⟩
  have hc : NextMove reaches r4 (r4.tasks.getD 2 default) := .join (by decide +kernel) (by decide +kernel)
  have ha : NextMove reaches r4 (r4.tasks.getD 0 default) :=
    .waitsOn (by decide +kernel)
      (WaitsFor.attester (u := r4.tasks.getD 2 default) (x := (r4.tasks.getD 0 default).id) (by decide +kernel)
        (by decide +kernel) (by decide +kernel) AttestReach.self (by decide +kernel) (by decide +kernel)
        (by decide +kernel)) hc
  exact three_tasks (P := fun x => Finished x = false → NextMove reaches r4 x) (by decide +kernel)
    (fun _ => ha) (fun _ => .join (by decide +kernel) (by decide +kernel)) (fun _ => hc) x hx hF

/-! ## Fact 5: `c`'s join answers, its run starts, its tester passes `a` at `h1` -/

/-- The join's answer (`EngineWrite.joinAnswer`): `c` joined at `hc1`, `a` at `h1`, waiting for nothing. -/
def joinedC (s : State) : State :=
  withTask s 2 { taskAt s 2 with
    wait := "", joinedHead := "hc1", joinedInputs := [{ key := "a", head := "h1" }], joinBlocked := false }

/-- `c`'s tester's run, entry 2. -/
def cRunRow : Run :=
  { (default : Run) with task := "c", place := 1, role := Tester, claim := "qc", entry := 2, given := true }
def startedC (s : State) : State := startWrite s cRun cRunRow (withoutSignOffAt s cRun.task cRun.place)

def cPass : Report :=
  { (default : Report) with
    key := "test-c3", claim := "qc", role := Tester, task := "c", generation := 3, serving := 3, entry := 2,
    commit := "hc1", verdict := VerdictPass, summary := "a passes", body := "{\"test\":3}", write := WriteWritten,
    record := "rec-c3", version := 2, session := "s-c" }

def acts5 (s : State) : List Act :=
  [.write (joinedC s), .write (startedC (joinedC s)), .event (NewReport 600 cPass)]
def r5 : State := factOf step r4 (acts5 r4) 610 [] []

theorem acts5_ok : FactActs step 610 [] [] r4 [] (acts5 r4) := by
  refine ⟨trivial, _, [], .joinAnswer r4 2 "hc1" [{ key := "a", head := "h1" }] false (by decide +kernel)
      (by decide +kernel) (fun _ => by decide),
    by contract_dec rank, by decide +kernel, by decide +kernel, ?_⟩
  refine ⟨trivial, [], [(cRun.task, cRun.place)],
    .startRun _ cRun cRunRow _ (by decide +kernel) (by decide +kernel) (by decide +kernel) (by decide +kernel)
      (by decide +kernel) (by decide +kernel) (by decide +kernel) (by decide +kernel) (Or.inl rfl)
      (by unfold StartsStep; decide +kernel) (by decide +kernel) (by decide +kernel),
    by contract_dec rank, by decide +kernel, by decide +kernel, ?_⟩
  refine ⟨trivial, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_⟩ <;> decide +kernel

def cPassA : Attestation :=
  { task := "a", attester := "c", position := 1, entry := 2, attempt := 2, sourceHead := "h1", readHead := "hc1",
    verdict := VerdictPass, report := "rec-c3" }

/-- **The route now moves** (LEGION 2026-12-18 20:16Z: the settle's rejoin of a stale join takes an attester whose own
work is on main). `r5` keeps `Inv`; `b`, on main, rejoined at fact 3's close, runs waiting for its join (M5); `a` waits
for `b`, an attester that reads it and does not cover it (M6); `c` waits for its need `a` (M6). Before the rule the
route ended at a configuration of `FinishedAttesterUncovered` where `a` had no next move (`r5_stuck` at
`infra-6532/progress-b` 373dcb6b). -/
theorem r5_moves :
    Workflow.Progress.Inv r5 ∧ (r5.tasks.getD 1 default).state = TaskRunning ∧
      (r5.tasks.getD 1 default).wait = WaitJoin ∧ onMain (r5.tasks.getD 1 default) = true ∧
      Progressing (fun _ => True) r5 := by
  refine ⟨by inv_dec rank, by decide +kernel, by decide +kernel, by decide +kernel, ?_⟩
  intro _ x ⟨hx, hF⟩
  have hb : NextMove (fun _ => True) r5 (r5.tasks.getD 1 default) := .join (by decide +kernel) (by decide +kernel)
  have ha : NextMove (fun _ => True) r5 (r5.tasks.getD 0 default) :=
    .waitsOn (by decide +kernel)
      (WaitsFor.attester (u := r5.tasks.getD 1 default) (x := (r5.tasks.getD 0 default).id) (by decide +kernel)
        (by decide +kernel) (by decide +kernel) AttestReach.self (by decide +kernel) (by decide +kernel)
        (by decide +kernel)) hb
  exact three_tasks (P := fun x => Finished x = false → NextMove (fun _ => True) r5 x) (by decide +kernel)
    (fun _ => ha) (fun _ => hb)
    (fun _ => .waitsOn (by decide +kernel) (WaitsFor.need (by decide +kernel) (by decide +kernel) (by decide +kernel))
      ha) x hx hF

/-! ## Controls -/

/-- Without fact 2 (`b`'s pull request still open), fact 3's close rejoins `b` (its pass of `a` at `h0` is stale,
`Step.lean:491-494`): `b` waits for its join (M5). -/
def r3Open : State := factOf step r1 (acts3 r1) 420 [] []

theorem control_not_on_main :
    onMain (r3Open.tasks.getD 1 default) = false ∧ (r3Open.tasks.getD 1 default).wait = WaitJoin ∧
      (r3Open.tasks.getD 0 default).state = TaskPassed := by
  refine ⟨?_, ?_, ?_⟩ <;> decide +kernel

/-- The planned loader's read at fact 2 (`a`'s kept head `h0` on main, since `b`'s merged head holds it), written as
the engine's ancestry read (`EngineWrite.ancestry`). -/
def flagA (s : State) : State :=
  { s with tasks := s.tasks.set 0 { (s.tasks.getD 0 default) with passedHeadOnMain := true } }

theorem flagA_write : EngineWrite r2 (flagA r2) [] [] :=
  EngineWrite.ancestry r2 _ (by unfold AncestryWrite; decide +kernel)

def r3Flag : State := factOf step (flagA r2) (acts3 (flagA r2)) 420 [] []

/-- **The flag no longer outlives the head it was read for.** With `a` marked on main at `h0` (the ancestry read at fact
2), `a` passes at `h1` and the copy clears the mark: `a` is passed off main, not finished, as the planned loader reads
`h1`. At `infra-6532/progress-g2` ee3e8e5d the copy kept the mark and finished `a` as standing on main
(`control_flag_outlives_head`). -/
theorem control_flag_cleared :
    ((flagA r2).tasks.getD 0 default).passedHeadOnMain = true ∧
      (r3Flag.tasks.getD 0 default).passedHead = "h1" ∧ (r3Flag.tasks.getD 0 default).passedHeadOnMain = false ∧
      (r3Flag.tasks.getD 0 default).state = TaskPassed ∧ Finished (r3Flag.tasks.getD 0 default) = false := by
  refine ⟨?_, ?_, ?_, ?_, ?_⟩ <;> decide +kernel

/-- info: 'Workflow.Witnesses.ReachFinishedOnMain.witness_rerun' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms witness_rerun
/-- info: 'Workflow.Witnesses.ReachFinishedOnMain.r5_moves' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms r5_moves
/-- info: 'Workflow.Witnesses.ReachFinishedOnMain.acts2_ok' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms acts2_ok
/-- info: 'Workflow.Witnesses.ReachFinishedOnMain.acts3_ok' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms acts3_ok
/-- info: 'Workflow.Witnesses.ReachFinishedOnMain.acts5_ok' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms acts5_ok
/-- info: 'Workflow.Witnesses.ReachFinishedOnMain.witness_off_main' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms witness_off_main
/-- info: 'Workflow.Witnesses.ReachFinishedOnMain.control_not_on_main' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control_not_on_main
/-- info: 'Workflow.Witnesses.ReachFinishedOnMain.control_flag_cleared' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control_flag_cleared

end Workflow.Witnesses.ReachFinishedOnMain
