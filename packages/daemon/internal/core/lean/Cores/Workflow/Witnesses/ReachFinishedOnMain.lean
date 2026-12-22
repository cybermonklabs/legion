import Cores.Workflow.ProgressStalls

/-!
# Reach `FinishedAttesterUncovered`'s on-main case (INFRA-6532, over #10082's core)

Lines are of this tree: `infra-6532/g1-plants`, the copy of cybermonklabs/legion #10082's workflow core. The stall
(`ProgressClose.lean:104-114`, `Close.FinishedAttesterUncovered`): an open attesting task `t`'s attestation reaches an
attester `u` that is finished, does not cover its inputs, and whose every input other than itself passed its steps.
`taskAttested t` (`Attest.lean:714-715`) stays false, so the finish (`finishPass`, `Attest.lean:873-874`) never makes `t`
done. #10082's core has no rerun of a done attester (b66fed97's `rerunsDone` does not exist here), so the predicate has
no `rerunsDone s u = false` term: it is wider than b66's, and holds of a finished attester off main too.

## The witness, on this core

`witness_stuck` (`ProgressCloseCx.testerOnMain`, `ProgressCloseCx.lean:147-151`, copied without `a`'s run: `a` passed
again at `h1`, the read of its own head standing; `b` tests `a`, is done, its last passed head on main, its evidence a
pass of `a` at `h0`) still stalls: the close changes nothing, `a` has no next move, and it is a control in
`ProgressStalls.Stalls`'s form. `WaitsFor.attester` needs `b` open and `WaitsFor.throughFinished` an input of `b` that
has not passed (`Progress.lean:151-162`).

`witness_off_main_stalls` restates b66's `witness_off_main`. On b66 the done-attester rerun rejoined `b` off main (M5).
On #10082 that SHARED fix is absent, so the same state with `b` off main stalls too: it is `ProgressStalls.testerDone`
(`finishedAttester_stalls`) without `a`'s run.

## Is it reached by the engine's own facts?

**Answer: REACHED, by five facts the engine can apply, from a state that keeps `Inv` and `Kept` where every open task
has a next move** (`route_stalls`, in `ProgressStalls.Stalls`'s form, from `r4` by fact 5). The end state differs from
`testerOnMain` in one way: `b` stands on main by its own pull request merged (`onMainByOwnPullRequest`,
`Attest.lean:53-54`), not by `passedHeadOnMain`.

**Facts re-chosen on this core.** b66's route left `b` passed (not done) and finished by standing on main
(`standsOnMain`, `Attest.lean:646-647`), because b66's settle passed over an attester on main. #10082's settle rejoins a
passed attester whose join is stale, on main or not (`Step.lean:477-486`, LEGION 2026-12-18 20:16Z). So when `a` passes
again at `h1`, `b` waits for its join (M5) and the stall is not reached (`control_passed_on_main_rejoined`). The route
therefore starts with `b` done: the close moves no done task (the settle's rejoins read a passed or running task,
`Step.lean:482-498`; `returnLacking` reads a passed task or one at the merge's gate, `Step.lean:961-977`), and no task
attests `b`, so no failure returns it (`returnInputs`, `Step.lean:343-353`). `a` must be done first for `b` to finish,
and `a` is done only once every attester of it covers it (`taskAttested`), so `c` has an earlier pass of `a` at `h0` in
the evidence and runs its test again. `c` needs `b` too, so `c` reads `b`. `b` neither implements nor merges, so its
attestation-head fence passes whatever `c` read (`AttestHeadScope.fence_scope`; `containsAttestationHeads`,
`Attest.lean:759-760`).

Fixture `r0` (three tasks): `a` implements and is done at `h0`, the read of its own head standing; `b` tests `a` (needs
`a`), is done at `hb` with a pass of `a` at `h0`, its own pull request open at `hb`; `c` tests `a` (needs `a` and `b`),
joined at `hc0` at its second join attempt, its earlier pass of `a` at `h0` in the evidence, its tester's run open and the
report owed (M3). `a` and `b` are finished.

* Fact 1 (`acts1`): `c`'s tester fails `a` at `hc0`. `returnAttested` (`Step.lean:365-382`) makes `c` wait for its
  attestation and returns `a` (`revocable`: done, not on main, `Attest.lean:77-78`) to its implementation step, its start
  owed, its passed head `h0` kept (`returnInput`, `Step.lean:323-337`).
* Fact 2 (`acts2`): a person merges `b`'s own pull request to main (`EngineWrite.gitHub`, `Fact.lean:297-299`). `b`
  stands on main.
* Fact 3 (`acts3`): `a`'s run starts, its start is delivered, its implementer passes it at `h1` (`passAttested`,
  `Attest.lean:932-963`). The close's settle rejoins `c` (its row failed, `Step.lean:495-498`) and passes over `b`, which
  is done. `a`'s read is due (M4).
* Fact 4 (`acts4`): the read's answer (main's E1, `EngineWrite.readAnswer`, `Fact.lean:262-264`, under `ReadAnswerOK`):
  `a`'s own head at `h1`, written in place of `a`'s joined inputs with the digest of the inputs the read compared
  (`answeredTask`, `Fact.lean:213-215`). `a` needs nothing, so its read compares no input and stands (`readStands`,
  `Attest.lean:797-798`). `a` waits for `c` (M6), which waits for its join (M5).
* Fact 5 (`acts5`): the join's answer, the start of `c`'s run, and `c`'s tester's pass of `a` at `h1`. `c` covers `a`;
  `b` does not, and no rule moves it. `taskAttested a` is false, so `a` is never made done; `returnLacking` does not
  return `a` (its read stands and lacks nothing, `Step.lean:961-964`), and `a` has no next move. `c`, which needs `a`,
  waits on it. The state is a fixpoint of the close and is `FinishedAttesterUncovered`.

Controls:
* `route_off_main_stalls` restates b66's `control_not_on_main`. On b66, without fact 2, fact 3's close reran `b` (M5).
  On #10082, the same facts without fact 2 reach the same stall with `b` off main: the done-attester rerun is absent.
* `control_passed_on_main_rejoined`: the fixture with `b` passed instead of done (b66's case: finished by standing on main
  after fact 2) does not stall: fact 3's close rejoins `b` (`Step.lean:477-486`).
* `control_flag_drops` restates b66's `control_flag_outlives_head` (a copy finding there): where the ancestry write
  marks `a` on main at fact 2, the flag no longer outlives the head it was read for. `passAttested` drops it at a new
  passed head (`Attest.lean:946-949`, WF-OM1), so `a`, passed at `h1`, is not finished and the stall is not hidden.

## Go's side

At daemon-cutover 1f57adef46e55 Go has no `passedHeadOnMain`; `onMain` is the task's own pull request merged to main,
which is what this route uses. No Go contract closes the case: Go's settle has no done-attester rerun (the after-cutover
pull request, stale evidence and its done-attester rerun incl. on main, `infra-6532/reach-rules` 383d1656, adds it), so Go
leaves `b` as the copy does; and nothing stops a person merging a tester's own pull request while its input is at work
again.
-/

open Workflow Workflow.Progress Workflow.Progress.Close

namespace Workflow.Witnesses.ReachFinishedOnMain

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

/-! ## The witness (`ProgressCloseCx.lean:147-151`, copied without `a`'s run) -/

/-- `a` implements and passed again at `h1`; the read of its own head stands (it needs nothing, so it compares no
input). -/
def inputAgain : Task :=
  { (default : Task) with
    id := "a", line := [implStep], «at» := 1, state := TaskPassed, passedHead := "h1", joinedHead := "h1",
    joinedInputs := [{ key := "head:a", head := "h1" }], readComparedKnown := true }
/-- `b` tests `a` and is done; its last passed head is on main; it joined `a` at `h0`. -/
def mainTester : Task :=
  { (default : Task) with
    id := "b", line := [testStep], «at» := 1, state := TaskDone, needs := ["a"], passedHead := "hb", joinedHead := "hb",
    attestationTargets := some ["a"],
    joinedInputs := [{ key := "a", head := "h0" }], passedHeadOnMain := true }
def testerOnMain : State :=
  { (default : State) with
    attests := true, tasks := [inputAgain, mainTester], runningAgentsKnown := true,
    evidence := [{ (default : Attestation) with
      task := "a", attester := "b", position := 1, sourceHead := "h0", readHead := "r0", verdict := VerdictPass }] }

def testerRank (x : String) : Nat := if x = "b" then 1 else 0

/-- **The witness still stalls on this core.** The close at 300 leaves `testerOnMain` as it is; it keeps `Inv` and
`Kept`; `b` is done, on main and uncovered, and no rule moves it; `a` has no next move. -/
theorem witness_stuck :
    Stalls.Stalls testerOnMain [] 300 [] [] inputAgain ∧ factOf step testerOnMain [] 300 [] [] = testerOnMain ∧
      Progress.Kept testerOnMain ∧ attesterCovered testerOnMain mainTester = false ∧
      taskAttested testerOnMain "a" = false ∧
      FinishedAttesterUncovered testerOnMain ∧ onMain mainTester = true := by
  have hc : factOf step testerOnMain [] 300 [] [] = testerOnMain := by decide +kernel
  exact ⟨Stalls.stalls_static hc (by inv_dec testerRank) (by decide +kernel) (by decide +kernel) (by decide +kernel) rfl
    (by decide +kernel) (by decide +kernel)
    (fun _ => not_nextMove (by decide +kernel) (by decide +kernel) (by decide +kernel) (by decide +kernel)
      (by decide +kernel)),
    hc, by decide +kernel, by decide +kernel, by decide +kernel,
    ⟨inputAgain, mainTester, "a", by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel,
      AttestReach.self, by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel⟩,
    by decide +kernel⟩

/-- `testerOnMain` with `b` off main. -/
def offMain : State :=
  { testerOnMain with tasks := [inputAgain, { mainTester with passedHeadOnMain := false }] }

/-- **Restated from b66's `witness_off_main`** (there the done-attester rerun rejoined `b`, M5). #10082 has no
done-attester rerun (the SHARED fix of the classification's row "Stale-evidence rerun", `infra-6532/reach-rules`
383d1656), so with `b` off main the close changes nothing and `a` has no next move: `FinishedAttesterUncovered` holds
off main too. -/
theorem witness_off_main_stalls :
    Stalls.Stalls offMain [] 300 [] [] inputAgain ∧ factOf step offMain [] 300 [] [] = offMain ∧
      FinishedAttesterUncovered offMain ∧ onMain (offMain.tasks.getD 1 default) = false := by
  have hc : factOf step offMain [] 300 [] [] = offMain := by decide +kernel
  exact ⟨Stalls.stalls_static hc (by inv_dec testerRank) (by decide +kernel) (by decide +kernel) (by decide +kernel) rfl
    (by decide +kernel) (by decide +kernel)
    (fun _ => not_nextMove (by decide +kernel) (by decide +kernel) (by decide +kernel) (by decide +kernel)
      (by decide +kernel)),
    hc,
    ⟨inputAgain, offMain.tasks.getD 1 default, "a", by decide +kernel, by decide +kernel, by decide +kernel,
      by decide +kernel, AttestReach.self, by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel⟩,
    by decide +kernel⟩

/-! ## The route: the fixture -/

def testB : LineStep :=
  { (default : LineStep) with phase := Testing, role := Tester, claim := "q", attests := true, type := TypeTesting }
def testC : LineStep :=
  { (default : LineStep) with phase := Testing, role := Tester, claim := "qc", attests := true, type := TypeTesting }

/-- `a`: implements, done at `h0`; the read of its own head stands. -/
def aTask : Task :=
  { (default : Task) with
    id := "a", line := [implStep], «at» := 1, state := TaskDone, passedHead := "h0", joinedHead := "h0",
    joinedInputs := [{ key := "head:a", head := "h0" }], readComparedKnown := true }
/-- `b`: tests `a`, done at `hb`, the read of its own head standing; its own pull request open at `hb`. -/
def bTask : Task :=
  { (default : Task) with
    id := "b", line := [testB], «at» := 1, state := TaskDone, needs := ["a"], passedHead := "hb", joinedHead := "hb",
    attestationTargets := some ["a"],
    joinedInputs := [{ key := "a", head := "h0" }, { key := "head:b", head := "hb" }], joinAttempt := 1,
    pullState := PullRequestOpen, pullHead := "hb", readCompared := [{ key := "a", head := "h0" }],
    readComparedKnown := true }
/-- `c`: tests `a`, needs `a` and `b`; joined at `hc0` at its second join attempt; at its test. -/
def cTask : Task :=
  { (default : Task) with
    id := "c", line := [testC], «at» := 1, state := TaskRunning, needs := ["a", "b"], joinedHead := "hc0",
    attestationTargets := some ["a"],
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

theorem r0_inv : Inv r0 ∧ Progress.Kept r0 := ⟨by inv_dec rank, by decide +kernel⟩

/-- `a` and `b` are finished; `c`'s report is owed (M3). -/
theorem r0_progressing (reaches : Notice → Prop) : Progressing reaches r0 := by
  intro _ x ⟨hx, hF⟩
  exact three_tasks (P := fun x => Finished x = false → NextMove reaches r0 x) (by decide +kernel)
    (fun h => absurd h (by decide +kernel)) (fun h => absurd h (by decide +kernel))
    (fun _ => .report (by decide +kernel) (by decide +kernel)) x hx hF

/-! ## Fact 1: `c`'s tester fails `a` -/

def cFail : Report :=
  { (default : Report) with
    key := "test-c3", claim := "qc", role := Tester, task := "c", generation := 3, serving := 3, entry := 3,
    commit := "hc0", verdict := VerdictFail, summary := "a fails", body := "{\"test\":3}",
    record := "rec-c3", version := 1, session := "s-c" }

def acts1 : List Act := [.event (NewReport 200 cFail)]
def r1 : State := factOf step r0 acts1 210 [] []

theorem acts1_ok : FactActs step 210 [] [] r0 [] acts1 := by
  refine ⟨trivial, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_⟩ <;> decide +kernel

/-- `c`'s fail of `a` at `h0`, at its second join attempt. -/
def cFailA : Attestation :=
  { task := "a", attester := "c", position := 1, entry := 3, attempt := 2, sourceHead := "h0", readHead := "hc0",
    verdict := VerdictFail, report := "rec-c3" }

/-- Fact 1 as the copy takes it: `a` runs again at its implementation step, its start owed, its passed head kept; `c`
waits for its attestation; `b` is done with its pass of `a` at `h0`. -/
theorem fact1_route :
    (r1.tasks.getD 0 default).state = TaskRunning ∧ (r1.tasks.getD 0 default).passedHead = "h0" ∧
      StartOwed r1 (r1.tasks.getD 0 default) ∧ (r1.tasks.getD 2 default).wait = WaitAttestation ∧
      (r1.tasks.getD 1 default).state = TaskDone ∧ r1.evidence = [bPassA, cFailA] := by
  refine ⟨?_, ?_, ?_, ?_, ?_, ?_⟩ <;> decide +kernel

theorem r1_inv : Inv r1 := by inv_dec rank

/-- `a`'s start is owed (M1); `c` waits for its need `a` (M6); `b` is finished. -/
theorem r1_progressing (reaches : Notice → Prop) : Progressing reaches r1 := by
  intro _ x ⟨hx, hF⟩
  have ha : NextMove reaches r1 (r1.tasks.getD 0 default) := .owed (by decide +kernel) (by decide +kernel)
  exact three_tasks (P := fun x => Finished x = false → NextMove reaches r1 x) (by decide +kernel) (fun _ => ha)
    (fun h => absurd h (by decide +kernel))
    (fun _ => .waitsOn (by decide +kernel) (WaitsFor.need (by decide +kernel) (by decide +kernel) (by decide +kernel)) ha)
    x hx hF

/-! ## Fact 2: a person merges `b`'s own pull request to main -/

def mergedTasks (s : State) : List Task :=
  s.tasks.set 1 { (s.tasks.getD 1 default) with pullState := PullRequestMerged }
def mergedB (s : State) : State := { s with tasks := mergedTasks s }

def acts2 (s : State) : List Act := [.write (mergedB s)]
def r2 : State := factOf step r1 (acts2 r1) 300 [] []

theorem gitHub_merge (s : State) (h : GitHubWrite s s.pullRequest s.rows (mergedTasks s)) :
    EngineWrite s (mergedB s) (mergeTakes s (mergedTasks s)) [] :=
  EngineWrite.gitHub s _ s.linked s.rows _ h

set_option maxRecDepth 100000 in
theorem acts2_ok : FactActs step 300 [] [] r1 [] (acts2 r1) := by
  refine ⟨trivial, _, [], gitHub_merge r1 (by unfold GitHubWrite; decide +kernel), by contract_dec rank,
    by decide +kernel, by decide +kernel, ?_⟩
  refine ⟨by decide +kernel, by decide +kernel, rfl, by decide +kernel, rfl, trivial⟩

/-- `b` stands on main by its own pull request and is done; `a`'s start is still owed. -/
theorem fact2_route :
    onMain (r2.tasks.getD 1 default) = true ∧ (r2.tasks.getD 1 default).state = TaskDone ∧
      Finished (r2.tasks.getD 1 default) = true ∧ StartOwed r2 (r2.tasks.getD 0 default) := by
  refine ⟨?_, ?_, ?_, ?_⟩ <;> decide +kernel

theorem r2_inv : Inv r2 := by inv_dec rank

/-- `a`'s start is owed (M1); `c` waits for its need `a` (M6); `b` is finished. -/
theorem r2_progressing (reaches : Notice → Prop) : Progressing reaches r2 := by
  intro _ x ⟨hx, hF⟩
  have ha : NextMove reaches r2 (r2.tasks.getD 0 default) := .owed (by decide +kernel) (by decide +kernel)
  exact three_tasks (P := fun x => Finished x = false → NextMove reaches r2 x) (by decide +kernel) (fun _ => ha)
    (fun h => absurd h (by decide +kernel))
    (fun _ => .waitsOn (by decide +kernel) (WaitsFor.need (by decide +kernel) (by decide +kernel) (by decide +kernel)) ha)
    x hx hF

/-! ## Fact 3: `a`'s run starts, its start is delivered, its implementer passes it at `h1` -/

def aRun : OpenRun :=
  { (default : OpenRun) with generation := 3, task := "a", place := 1, role := Implementer, claim := "i", entry := 2 }
def startedA (s : State) : State := { s with openRuns := s.openRuns ++ [aRun] }

def aReport : Report :=
  { (default : Report) with
    key := "impl-a2", claim := "i", role := Implementer, task := "a", generation := 3, serving := 3, entry := 2,
    commit := "h1", summary := "fixed", body := "{\"impl\":2}", record := "rec-a2",
    version := 1, session := "s-a" }

/-- Scope the stored pull request to `a`, start and deliver `a`'s run, and report at `h1`. -/
def acts3 (s : State) : List Act :=
  let loaded := loadReportHead s aReport.task aReport.commit
  [.write loaded, .write (startedA loaded), .event (NewDelivered 400 (s.owed.headD default).effect),
    .event (NewReport 410 aReport)]
def r3 : State := factOf step r2 (acts3 r2) 420 [] []

theorem acts3_ok : FactActs step 420 [] [] r2 [] (acts3 r2) := by
  let loaded := loadReportHead r2 aReport.task aReport.commit
  refine ⟨trivial, [], [], loadReportHead_write _ _ _ (by decide +kernel),
    by contract_dec rank, by decide +kernel, by decide +kernel, ?_⟩
  refine ⟨trivial, [], [(aRun.task, aRun.place)], .startRun loaded aRun (by decide +kernel) (by decide +kernel),
    by contract_dec rank, by decide +kernel, by decide +kernel, ?_⟩
  refine ⟨trivial, ?_, ?_, trivial, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_⟩ <;> decide +kernel

/-- Fact 3 as the copy takes it: `a` passed at `h1`, its read due; the close rejoined `c` (its row failed) and passed
over `b`, which is done. -/
theorem fact3_route :
    (r3.tasks.getD 0 default).state = TaskPassed ∧ (r3.tasks.getD 0 default).passedHead = "h1" ∧
      ReadDue r3 (r3.tasks.getD 0 default) ∧ (r3.tasks.getD 2 default).wait = WaitJoin ∧
      (r3.tasks.getD 1 default).state = TaskDone ∧ onMain (r3.tasks.getD 1 default) = true := by
  refine ⟨?_, ?_, ?_, ?_, ?_, ?_⟩ <;> decide +kernel

theorem r3_inv : Inv r3 := by inv_dec rank

/-- `a`'s read is due (M4); `c` waits for its join (M5); `b` is finished. -/
theorem r3_progressing (reaches : Notice → Prop) : Progressing reaches r3 := by
  intro _ x ⟨hx, hF⟩
  exact three_tasks (P := fun x => Finished x = false → NextMove reaches r3 x) (by decide +kernel)
    (fun _ => .read (by decide +kernel) (by decide +kernel)) (fun h => absurd h (by decide +kernel))
    (fun _ => .join (by decide +kernel) (by decide +kernel)) x hx hF

/-! ## Fact 4: the read of `a`'s head answers (main's E1) -/

def answer : List Input := [{ key := "head:a", head := "h1" }]
def readOf (s : State) : State := withTask s 0 (answeredTask s (s.tasks.getD 0 default) answer "d-a" "c-a")

def acts4 (s : State) : List Act := [.write (readOf s)]
def r4 : State := factOf step r3 (acts4 r3) 500 [] []

theorem acts4_ok : FactActs step 500 [] [] r3 [] (acts4 r3) := by
  refine ⟨trivial, [], [], .readAnswer r3 0 answer "d-a" "c-a" (by decide +kernel) (by decide +kernel) (by decide +kernel)
    (by decide +kernel), by contract_dec rank, by decide +kernel, by decide +kernel, ?_⟩
  refine ⟨by decide +kernel, by decide +kernel, rfl, by decide +kernel, rfl, trivial⟩

theorem r4_inv : Inv r4 ∧ Progress.Kept r4 := ⟨by inv_dec rank, by decide +kernel⟩

/-- `c` waits for its join (M5); `a` waits for `c`, an attester that reads it and does not cover it (M6). -/
theorem r4_progressing (reaches : Notice → Prop) : Progressing reaches r4 := by
  intro _ x ⟨hx, hF⟩
  have hc : NextMove reaches r4 (r4.tasks.getD 2 default) := .join (by decide +kernel) (by decide +kernel)
  have ha : NextMove reaches r4 (r4.tasks.getD 0 default) :=
    .waitsOn (by decide +kernel)
      (WaitsFor.attester (u := r4.tasks.getD 2 default) (x := (r4.tasks.getD 0 default).id) (by decide +kernel)
        (by decide +kernel) (by decide +kernel) AttestReach.self (by decide +kernel) (by decide +kernel)
        (by decide +kernel)) hc
  exact three_tasks (P := fun x => Finished x = false → NextMove reaches r4 x) (by decide +kernel)
    (fun _ => ha) (fun h => absurd h (by decide +kernel)) (fun _ => hc) x hx hF

/-! ## Fact 5: `c`'s join answers, its run starts, its tester passes `a` at `h1` -/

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
def r5 : State := factOf step r4 (acts5 r4) 610 [] []

theorem acts5_ok : FactActs step 610 [] [] r4 [] (acts5 r4) := by
  refine ⟨trivial, _, [], .joinAnswer r4 2 "hc1" [{ key := "a", head := "h1" }, { key := "b", head := "hb" }]
    (by decide +kernel), by contract_dec rank, by decide +kernel, by decide +kernel, ?_⟩
  refine ⟨trivial, [], [(cRun.task, cRun.place)], .startRun _ cRun (by decide +kernel) (by decide +kernel),
    by contract_dec rank, by decide +kernel, by decide +kernel, ?_⟩
  refine ⟨trivial, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_⟩ <;> decide +kernel

/-- `c`'s pass of `a` at `h1`, at its third join attempt. -/
def cPassA : Attestation :=
  { task := "a", attester := "c", position := 1, entry := 3, attempt := 3, sourceHead := "h1", readHead := "hc1",
    verdict := VerdictPass, report := "rec-c4" }

/-- `a` has no next move in `r5`, whatever notices reach: it passed (not idle, no join or agent wait), its read of `h1`
stands, and it waits for no task (`WaitsForCases` false of each: `b` is finished, `c` covers `a`, and `b`'s one input
`a` passed). -/
theorem a_no_move (reaches : Notice → Prop) : ¬ NextMove reaches r5 (r5.tasks.getD 0 default) :=
  not_nextMove (by decide +kernel) (by decide +kernel) (by decide +kernel) (by decide +kernel) (by decide +kernel)

/-- **The route reaches `FinishedAttesterUncovered`'s on-main case** (a reachability witness for the close's case split
on `Close.FinishedAttesterUncovered`). From `r4`, which keeps `Inv` and `Kept` (and is reached from `r0` by facts 1-4),
fact 5 meets its contract and leaves `a` open with no next move (`Stalls`). Its result `r5` keeps `Inv` and `Kept` and
is a fixpoint of the close; `b` is done, on main by its own pull request, and does not cover `a` at `h1`; `c` covers
`a`; `taskAttested a` is false. -/
theorem route_stalls :
    Stalls.Stalls r4 (acts5 r4) 610 [] [] (r5.tasks.getD 0 default) ∧ Inv r5 ∧ Progress.Kept r5 ∧
      closeFact step r5 700 [] [] = r5 ∧
      FinishedAttesterUncovered r5 ∧ r5.evidence = [bPassA, cPassA] ∧ (r5.tasks.getD 0 default).state = TaskPassed ∧
      readStands r5 (r5.tasks.getD 0 default) = true ∧ onMain (r5.tasks.getD 1 default) = true ∧
      (r5.tasks.getD 1 default).state = TaskDone ∧ attesterCovered r5 (r5.tasks.getD 1 default) = false ∧
      attesterCovered r5 (r5.tasks.getD 2 default) = true ∧ taskAttested r5 "a" = false :=
  ⟨⟨r4_inv.1, r4_inv.2, acts5_ok, by decide +kernel, by decide +kernel, by decide +kernel, a_no_move⟩,
    by inv_dec rank, by decide +kernel, by decide +kernel,
    ⟨r5.tasks.getD 0 default, r5.tasks.getD 1 default, (r5.tasks.getD 0 default).id, by decide +kernel,
      by decide +kernel, by decide +kernel, by decide +kernel, AttestReach.self, by decide +kernel, by decide +kernel,
      by decide +kernel, by decide +kernel⟩,
    by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel,
    by decide +kernel, by decide +kernel⟩

/-! ## Controls -/

/-- The route without fact 2: `b`'s own pull request stays open. -/
def r3o : State := factOf step r1 (acts3 r1) 420 [] []
def r4o : State := factOf step r3o (acts4 r3o) 500 [] []
def r5o : State := factOf step r4o (acts5 r4o) 610 [] []

theorem acts3o_ok : FactActs step 420 [] [] r1 [] (acts3 r1) := by
  let loaded := loadReportHead r1 aReport.task aReport.commit
  refine ⟨trivial, [], [], loadReportHead_write _ _ _ (by decide +kernel),
    by contract_dec rank, by decide +kernel, by decide +kernel, ?_⟩
  refine ⟨trivial, [], [(aRun.task, aRun.place)], .startRun loaded aRun (by decide +kernel) (by decide +kernel),
    by contract_dec rank, by decide +kernel, by decide +kernel, ?_⟩
  refine ⟨trivial, ?_, ?_, trivial, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_⟩ <;> decide +kernel

theorem acts4o_ok : FactActs step 500 [] [] r3o [] (acts4 r3o) := by
  refine ⟨trivial, [], [], .readAnswer r3o 0 answer "d-a" "c-a" (by decide +kernel) (by decide +kernel) (by decide +kernel)
    (by decide +kernel), by contract_dec rank, by decide +kernel, by decide +kernel, ?_⟩
  refine ⟨by decide +kernel, by decide +kernel, rfl, by decide +kernel, rfl, trivial⟩

theorem acts5o_ok : FactActs step 610 [] [] r4o [] (acts5 r4o) := by
  refine ⟨trivial, _, [], .joinAnswer r4o 2 "hc1" [{ key := "a", head := "h1" }, { key := "b", head := "hb" }]
    (by decide +kernel), by contract_dec rank, by decide +kernel, by decide +kernel, ?_⟩
  refine ⟨trivial, [], [(cRun.task, cRun.place)], .startRun _ cRun (by decide +kernel) (by decide +kernel),
    by contract_dec rank, by decide +kernel, by decide +kernel, ?_⟩
  refine ⟨trivial, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_⟩ <;> decide +kernel

/-- **Restated from b66's `control_not_on_main`** (there, without fact 2, fact 3's close reran `b`: M5). #10082 has no
done-attester rerun (the SHARED fix of the classification's row "Stale-evidence rerun", `infra-6532/reach-rules`
383d1656): the same facts without fact 2 reach the same stall with `b` off main. From `r4o`, which keeps `Inv` and
`Kept`, fact 5 meets its contract and leaves `a` open with no next move; the result is `FinishedAttesterUncovered`. -/
theorem route_off_main_stalls :
    Stalls.Stalls r4o (acts5 r4o) 610 [] [] (r5o.tasks.getD 0 default) ∧ FinishedAttesterUncovered r5o ∧
      onMain (r5o.tasks.getD 1 default) = false ∧ (r5o.tasks.getD 1 default).state = TaskDone ∧
      closeFact step r5o 700 [] [] = r5o :=
  ⟨⟨by inv_dec rank, by decide +kernel, acts5o_ok, by decide +kernel, by decide +kernel, by decide +kernel,
      fun _ => not_nextMove (by decide +kernel) (by decide +kernel) (by decide +kernel) (by decide +kernel)
        (by decide +kernel)⟩,
    ⟨r5o.tasks.getD 0 default, r5o.tasks.getD 1 default, (r5o.tasks.getD 0 default).id, by decide +kernel,
      by decide +kernel, by decide +kernel, by decide +kernel, AttestReach.self, by decide +kernel, by decide +kernel,
      by decide +kernel, by decide +kernel⟩,
    by decide +kernel, by decide +kernel, by decide +kernel⟩

/-- The fixture with `b` passed instead of done (b66's case: after fact 2 it is finished by standing on main). -/
def r0p : State := { r0 with tasks := [aTask, { bTask with state := TaskPassed }, cTask] }
def r1p : State := factOf step r0p acts1 210 [] []
def r2p : State := factOf step r1p (acts2 r1p) 300 [] []
def r3p : State := factOf step r2p (acts3 r2p) 420 [] []

/-- **Why the route makes `b` done.** With `b` passed, fact 2 finishes it by standing on main, and fact 3's close
rejoins it all the same: its join of `a` at `h0` is stale once `a` passed at `h1`, and #10082's settle rejoins such an
attester on main too (`Step.lean:477-486`). `b` waits for its join (M5), so b66's route does not reach the stall here. -/
theorem control_passed_on_main_rejoined :
    onMain (r2p.tasks.getD 1 default) = true ∧ (r2p.tasks.getD 1 default).state = TaskPassed ∧
      Finished (r2p.tasks.getD 1 default) = true ∧ (r3p.tasks.getD 1 default).wait = WaitJoin ∧
      onMain (r3p.tasks.getD 1 default) = true := by
  refine ⟨?_, ?_, ?_, ?_, ?_⟩ <;> decide +kernel

/-- The loader's ancestry read at fact 2 (`a`'s kept head `h0` on main, since `b`'s merged head holds it), written as
the engine's ancestry read (`EngineWrite.ancestry`). -/
def flagA (s : State) : State :=
  { s with tasks := s.tasks.set 0 { (s.tasks.getD 0 default) with passedHeadOnMain := true } }

theorem flagA_write : EngineWrite r2 (flagA r2) [] [] :=
  EngineWrite.ancestry r2 _ (by unfold AncestryWrite; decide +kernel)

def r3Flag : State := factOf step (flagA r2) (acts3 (flagA r2)) 420 [] []

/-- **Restated from b66's `control_flag_outlives_head`** (a copy finding there: the flag outlived the head it was read
for, so the copy finished `a` as standing on main and hid this stall). On this core `passAttested` drops the flag at a
new passed head (`Attest.lean:946-949`, WF-OM1): with `a` marked on main at `h0`, `a` passes at `h1` off main and is not
finished, so the route's stall is not hidden. -/
theorem control_flag_drops :
    (r3Flag.tasks.getD 0 default).passedHead = "h1" ∧ (r3Flag.tasks.getD 0 default).passedHeadOnMain = false ∧
      (r3Flag.tasks.getD 0 default).state = TaskPassed ∧ Finished (r3Flag.tasks.getD 0 default) = false := by
  refine ⟨?_, ?_, ?_, ?_⟩ <;> decide +kernel

/-- info: 'Workflow.Witnesses.ReachFinishedOnMain.witness_stuck' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms witness_stuck
/--
info: 'Workflow.Witnesses.ReachFinishedOnMain.witness_off_main_stalls' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms witness_off_main_stalls
/-- info: 'Workflow.Witnesses.ReachFinishedOnMain.route_stalls' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms route_stalls
/-- info: 'Workflow.Witnesses.ReachFinishedOnMain.acts1_ok' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms acts1_ok
/-- info: 'Workflow.Witnesses.ReachFinishedOnMain.acts2_ok' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms acts2_ok
/-- info: 'Workflow.Witnesses.ReachFinishedOnMain.acts3_ok' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms acts3_ok
/-- info: 'Workflow.Witnesses.ReachFinishedOnMain.acts4_ok' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms acts4_ok
/-- info: 'Workflow.Witnesses.ReachFinishedOnMain.acts5_ok' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms acts5_ok
/--
info: 'Workflow.Witnesses.ReachFinishedOnMain.route_off_main_stalls' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms route_off_main_stalls
/-- info: 'Workflow.Witnesses.ReachFinishedOnMain.acts3o_ok' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms acts3o_ok
/-- info: 'Workflow.Witnesses.ReachFinishedOnMain.acts4o_ok' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms acts4o_ok
/-- info: 'Workflow.Witnesses.ReachFinishedOnMain.acts5o_ok' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms acts5o_ok
/--
info: 'Workflow.Witnesses.ReachFinishedOnMain.control_passed_on_main_rejoined' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms control_passed_on_main_rejoined
/-- info: 'Workflow.Witnesses.ReachFinishedOnMain.control_flag_drops' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control_flag_drops

end Workflow.Witnesses.ReachFinishedOnMain
