import Cores.Workflow.ProgressStalls

/-!
# The done-attester rerun on `FinishedAttesterUncovered`'s on-main route (INFRA-6532, over #10082's core)

Lines are of this tree: `infra-6532/g1-plants`, the copy of cybermonklabs/legion #10082's workflow core. The
configuration (`Close.FinishedAttesterUncovered`, `ProgressClose.lean`): an open attesting task `t`'s attestation reaches
an attester `u` that is finished, does not cover its inputs, and whose every input other than itself passed its steps.
`taskAttested t` stays false, so the finish (`finishPass`, `Attest.lean`) never makes `t` done. The copy's settle reruns
such an attester first in each pass where it is done, implements nothing, its join is ready and its own evidence is
stale, on main or not (`rerunsDone`, `rerunDone`, `Step.lean`), so the predicate keeps only the residue the rerun and the
rejoin of a passed attester do not take (`ProgressCloseResidue.lean`).

## The witness, on this core

`witness_stuck` (`ProgressCloseCx.testerOnMain`, copied without `a`'s run: `a` passed again at `h1`, the read of its own
head standing; `b` tests `a`, is done, its last passed head on main, its evidence a pass of `a` at `h0`): the close
reruns `b`, which waits for its join (M5), and `a` waits for `b` (M6). The planted fault is the pass without the rerun
(`settlePass`), which leaves `b` done. `witness_off_main_stalls` restates b66's `witness_off_main`, where b66's
done-attester rerun rejoined `b` off main: the copy reruns it there too.

## The route: the engine's own facts reach the rerun

Five facts the engine can apply reached the configuration on main where nothing reruns a done attester: after the
third, `b` is done with stale evidence, the fourth answers `a`'s read, and the fifth passes `a` by `c`. On this copy the
third fact already reruns `b` (`route_stalls`, from `r2` by fact 3), so the route ends there with every open task moving.

**Facts chosen on this core.** b66's route left `b` passed (not done) and finished by standing on main
(`standsOnMain`, `Attest.lean`), because b66's settle passed over an attester on main. #10082's settle rejoins a passed
attester whose join is stale, on main or not (`Step.lean`, LEGION 2026-12-18 20:16Z), so when `a` passes again at `h1`,
`b` waits for its join (M5) (`control_passed_on_main_rejoined`). The route therefore starts with `b` done; no task attests
`b`, so no failure returns it (`returnInputs`, `Step.lean`). `c` has an earlier pass of `a` at `h0` in the evidence and
runs its test again; `c` needs `b` too, so `c` reads `b`.

Fixture `r0` (three tasks): `a` implements and is done at `h0`, the read of its own head standing; `b` tests `a` (needs
`a`), is done at `hb` with a pass of `a` at `h0`, its own pull request open at `hb`; `c` tests `a` (needs `a` and `b`),
joined at `hc0` at its second join attempt, its earlier pass of `a` at `h0` in the evidence, its tester's run open and the
report owed (M3). `a` and `b` are finished.

* Fact 1 (`acts1`): `c`'s tester fails `a` at `hc0`. `returnAttested` (`Step.lean`) makes `c` wait for its attestation
  and returns `a` (`revocable`: done, not on main, `Attest.lean`) to its implementation step, its start owed, its passed
  head `h0` kept (`returnInput`, `Step.lean`). `b`'s join is not ready while `a` runs, so nothing reruns it.
* Fact 2 (`acts2`): a person merges `b`'s own pull request to main (`EngineWrite.gitHub`, `Fact.lean`). `b` stands on
  main.
* Fact 3 (`acts3`): `a`'s run starts, its start is delivered, its implementer passes it at `h1` (`passAttested`,
  `Attest.lean`). `b`'s join is then ready and its own evidence, a pass of `a` at `h0`, stale, so the settle the report
  runs reruns `b` before it reads any other task (`rerunDone`): `b` runs at its test and waits for its join (M5). `c`
  needs `b`, so its join is not ready and the settle leaves it waiting for its attestation, on its need `b` (M6). `a`'s
  read is due (M4). The planted fault: in `r3` with `b` as the fact found it, done (`r3Done`), the rerun's test holds of
  `b`, and the pass without the rerun (`settlePass`) leaves `b` done, where no case of `NextMove` reads it.

Controls:
* `route_off_main_stalls` restates b66's `control_not_on_main`: the same facts without fact 2, where fact 3's settle
  reruns `b` off main, as b66's did.
* `control_passed_on_main_rejoined`: the fixture with `b` passed instead of done (b66's case: finished by standing on main
  after fact 2): fact 3's close rejoins `b` (`Step.lean`).
* `control_flag_drops` restates b66's `control_flag_outlives_head` (a copy finding there): where the ancestry write
  marks `a` on main at fact 2, the flag no longer outlives the head it was read for. `passAttested` drops it at a new
  passed head (WF-OM1), so `a`, passed at `h1`, is not finished.

## Go's side

At daemon-cutover 1f57adef46e55 Go has no `passedHeadOnMain`; `onMain` is the task's own pull request merged to main,
which is what this route uses. Go's settle has no done-attester rerun (the after-cutover pull request, stale evidence and
its done-attester rerun incl. on main, `infra-6532/reach-rules` 383d1656, adds it), so Go leaves `b` done where the copy
reruns it; and nothing stops a person merging a tester's own pull request while its input is at work again.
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

/-! ## The witness (`ProgressCloseCx.testerOnMain`, copied without `a`'s run) -/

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
    joinedInputs := [{ key := "a", head := "h0" }], passedHeadOnMain := true }
def testerOnMain : State :=
  { (default : State) with
    attests := true, tasks := [inputAgain, mainTester], runningAgentsKnown := true,
    evidence := [{ (default : Attestation) with
      task := "a", attester := "b", position := 1, sourceHead := "h0", readHead := "r0", verdict := VerdictPass }] }

def testerRank (x : String) : Nat := if x = "b" then 1 else 0

/-- **The witness, rerun on this core.** `testerOnMain` keeps `Inv` and `Kept`, and the fact with no acts meets its
contract. Its close reruns `b`, which is done, on main, its join ready and its own evidence of `a` stale: `b` runs at its
first attesting place and waits for its join (M5), and every open task has a next move (`a` waits for `b`, M6). The
planted fault: the rerun's test holds of `b`, and the pass without the rerun (`settlePass`) leaves `b` done. -/
theorem witness_stuck :
    Inv testerOnMain ∧ Progress.Kept testerOnMain ∧ FactActs step 300 [] [] testerOnMain [] [] ∧
      ((factOf step testerOnMain [] 300 [] []).tasks.getD 1 default).state = TaskRunning ∧
      ((factOf step testerOnMain [] 300 [] []).tasks.getD 1 default).wait = WaitJoin ∧
      ((factOf step testerOnMain [] 300 [] []).tasks.getD 1 default).«at» = firstAttesting mainTester ∧
      (∀ reaches, Progressing reaches (factOf step testerOnMain [] 300 [] [])) ∧ onMain mainTester = true ∧
      rerunsDone testerOnMain mainTester = true ∧
      ((settlePass { s := testerOnMain, effects := [], «at» := 300 }).s.tasks.getD 1 default).state = TaskDone :=
  ⟨by inv_dec testerRank, by decide +kernel, Stalls.factActs_nil (by decide +kernel) (by decide +kernel),
    by decide +kernel, by decide +kernel, by decide +kernel,
    fun _ => Stalls.rejoined_progressing (by decide +kernel) (by decide +kernel) (by decide +kernel)
      (by decide +kernel) (by decide +kernel) (by decide +kernel) (by decide +kernel) (by decide +kernel)
      (by decide +kernel) (by decide +kernel),
    by decide +kernel, by decide +kernel, by decide +kernel⟩

/-- `testerOnMain` with `b` off main. -/
def offMain : State :=
  { testerOnMain with tasks := [inputAgain, { mainTester with passedHeadOnMain := false }] }

/-- **Restated from b66's `witness_off_main`** (there the done-attester rerun rejoined `b`, M5). The copy's rerun does
not read where `b`'s work is, so with `b` off main the close reruns it as well: `b` waits for its join (M5), and every
open task has a next move. The planted fault: the rerun's test holds of `b`, and the pass without the rerun
(`settlePass`) leaves `b` done. -/
theorem witness_off_main_stalls :
    Inv offMain ∧ Progress.Kept offMain ∧ FactActs step 300 [] [] offMain [] [] ∧
      ((factOf step offMain [] 300 [] []).tasks.getD 1 default).state = TaskRunning ∧
      ((factOf step offMain [] 300 [] []).tasks.getD 1 default).wait = WaitJoin ∧
      (∀ reaches, Progressing reaches (factOf step offMain [] 300 [] [])) ∧
      onMain (offMain.tasks.getD 1 default) = false ∧ rerunsDone offMain (offMain.tasks.getD 1 default) = true ∧
      ((settlePass { s := offMain, effects := [], «at» := 300 }).s.tasks.getD 1 default).state = TaskDone :=
  ⟨by inv_dec testerRank, by decide +kernel, Stalls.factActs_nil (by decide +kernel) (by decide +kernel),
    by decide +kernel, by decide +kernel,
    fun _ => Stalls.rejoined_progressing (by decide +kernel) (by decide +kernel) (by decide +kernel)
      (by decide +kernel) (by decide +kernel) (by decide +kernel) (by decide +kernel) (by decide +kernel)
      (by decide +kernel) (by decide +kernel),
    by decide +kernel, by decide +kernel, by decide +kernel⟩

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

/-- The run's start, the delivery of `a`'s owed start, and the implementer's report. -/
def acts3 (s : State) : List Act :=
  [.write (startedA s), .event (NewDelivered 400 (s.owed.headD default).effect), .event (NewReport 410 aReport)]
def r3 : State := factOf step r2 (acts3 r2) 420 [] []

theorem acts3_ok : FactActs step 420 [] [] r2 [] (acts3 r2) := by
  refine ⟨trivial, [], [(aRun.task, aRun.place)], .startRun r2 aRun (by decide +kernel) (by decide +kernel),
    by contract_dec rank, by decide +kernel, by decide +kernel, ?_⟩
  refine ⟨trivial, ?_, ?_, trivial, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_⟩ <;> decide +kernel

/-- Fact 3 as the copy takes it: `a` passed at `h1`, its read due; the settle the report runs reran `b` (done, its join
ready, its evidence of `a` at `h0` stale), which waits for its join, on main; `c`, which needs `b`, still waits for its
attestation, its join not ready. -/
theorem fact3_route :
    (r3.tasks.getD 0 default).state = TaskPassed ∧ (r3.tasks.getD 0 default).passedHead = "h1" ∧
      ReadDue r3 (r3.tasks.getD 0 default) ∧ (r3.tasks.getD 1 default).state = TaskRunning ∧
      (r3.tasks.getD 1 default).wait = WaitJoin ∧ onMain (r3.tasks.getD 1 default) = true ∧
      (r3.tasks.getD 2 default).wait = WaitAttestation := by
  refine ⟨?_, ?_, ?_, ?_, ?_, ?_, ?_⟩ <;> decide +kernel

theorem r3_inv : Inv r3 := by inv_dec rank

/-- `a`'s read is due (M4); `b` waits for its join (M5); `c` waits for its need `b` (M6). -/
theorem r3_progressing (reaches : Notice → Prop) : Progressing reaches r3 := by
  intro _ x ⟨hx, hF⟩
  have hb : NextMove reaches r3 (r3.tasks.getD 1 default) := .join (by decide +kernel) (by decide +kernel)
  exact three_tasks (P := fun x => Finished x = false → NextMove reaches r3 x) (by decide +kernel)
    (fun _ => .read (by decide +kernel) (by decide +kernel)) (fun _ => hb)
    (fun _ => .waitsOn (by decide +kernel) (WaitsFor.need (by decide +kernel) (by decide +kernel) (by decide +kernel)) hb)
    x hx hF

/-- `r3` with `b` as fact 3 found it: done, on main, its evidence a pass of `a` at `h0`. -/
def r3Done : State := withTask r3 1 (r2.tasks.getD 1 default)

/-- **The route reaches the done-attester rerun on main.** From `r2`, which keeps `Inv` and `Kept` and where every open
task has a next move (`r2_progressing`; it is reached from `r0`, likewise, by facts 1 and 2), fact 3 meets its contract;
its result keeps `Inv`, `b` runs again and waits for its join, still on main, and every open task has a next move. The
planted fault: in `r3Done`, `r3` with `b` done as the fact found it, the rerun's test holds of `b`, and the pass without
the rerun (`settlePass`) leaves `b` done. -/
theorem route_stalls :
    Inv r2 ∧ Progress.Kept r2 ∧ FactActs step 420 [] [] r2 [] (acts3 r2) ∧ Inv r3 ∧
      (r3.tasks.getD 1 default).state = TaskRunning ∧ (r3.tasks.getD 1 default).wait = WaitJoin ∧
      onMain (r3.tasks.getD 1 default) = true ∧ (∀ reaches, Progressing reaches r3) ∧
      rerunsDone r3Done (r3Done.tasks.getD 1 default) = true ∧
      ((settlePass { s := r3Done, effects := [], «at» := 420 }).s.tasks.getD 1 default).state = TaskDone :=
  ⟨r2_inv, by decide +kernel, acts3_ok, r3_inv, by decide +kernel, by decide +kernel, by decide +kernel, r3_progressing,
    by decide +kernel, by decide +kernel⟩

/-! ## Controls -/

/-- The route without fact 2: `b`'s own pull request stays open. -/
def r3o : State := factOf step r1 (acts3 r1) 420 [] []

theorem acts3o_ok : FactActs step 420 [] [] r1 [] (acts3 r1) := by
  refine ⟨trivial, [], [(aRun.task, aRun.place)], .startRun r1 aRun (by decide +kernel) (by decide +kernel),
    by contract_dec rank, by decide +kernel, by decide +kernel, ?_⟩
  refine ⟨trivial, ?_, ?_, trivial, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_⟩ <;> decide +kernel

/-- `a`'s read is due (M4); `b` waits for its join (M5); `c` waits for its need `b` (M6). -/
theorem r3o_progressing (reaches : Notice → Prop) : Progressing reaches r3o := by
  intro _ x ⟨hx, hF⟩
  have hb : NextMove reaches r3o (r3o.tasks.getD 1 default) := .join (by decide +kernel) (by decide +kernel)
  exact three_tasks (P := fun x => Finished x = false → NextMove reaches r3o x) (by decide +kernel)
    (fun _ => .read (by decide +kernel) (by decide +kernel)) (fun _ => hb)
    (fun _ => .waitsOn (by decide +kernel) (WaitsFor.need (by decide +kernel) (by decide +kernel) (by decide +kernel)) hb)
    x hx hF

/-- `r3o` with `b` as fact 3 found it: done, off main, its evidence a pass of `a` at `h0`. -/
def r3oDone : State := withTask r3o 1 (r1.tasks.getD 1 default)

/-- **Restated from b66's `control_not_on_main`** (there, without fact 2, fact 3's close reran `b`: M5). From `r1`, which
keeps `Inv` and `Kept`, fact 3 without fact 2 meets its contract, and its settle reruns `b` off main as well: `b` waits
for its join, and every open task has a next move. The planted fault: in `r3oDone` the rerun's test holds of `b`, and
the pass without the rerun (`settlePass`) leaves `b` done. -/
theorem route_off_main_stalls :
    Inv r1 ∧ Progress.Kept r1 ∧ FactActs step 420 [] [] r1 [] (acts3 r1) ∧
      (r3o.tasks.getD 1 default).state = TaskRunning ∧ (r3o.tasks.getD 1 default).wait = WaitJoin ∧
      onMain (r3o.tasks.getD 1 default) = false ∧ (∀ reaches, Progressing reaches r3o) ∧
      rerunsDone r3oDone (r3oDone.tasks.getD 1 default) = true ∧
      ((settlePass { s := r3oDone, effects := [], «at» := 420 }).s.tasks.getD 1 default).state = TaskDone :=
  ⟨r1_inv, by decide +kernel, acts3o_ok, by decide +kernel, by decide +kernel, by decide +kernel, r3o_progressing,
    by decide +kernel, by decide +kernel⟩

/-- The fixture with `b` passed instead of done (b66's case: after fact 2 it is finished by standing on main). -/
def r0p : State := { r0 with tasks := [aTask, { bTask with state := TaskPassed }, cTask] }
def r1p : State := factOf step r0p acts1 210 [] []
def r2p : State := factOf step r1p (acts2 r1p) 300 [] []
def r3p : State := factOf step r2p (acts3 r2p) 420 [] []

/-- **Why the route makes `b` done.** With `b` passed, fact 2 finishes it by standing on main, and fact 3's close
rejoins it all the same: its join of `a` at `h0` is stale once `a` passed at `h1`, and #10082's settle rejoins such an
attester on main too (`Step.lean`). `b` waits for its join (M5). -/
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
new passed head (WF-OM1): with `a` marked on main at `h0`, `a` passes at `h1` off main and is not finished. -/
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
/--
info: 'Workflow.Witnesses.ReachFinishedOnMain.route_off_main_stalls' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms route_off_main_stalls
/-- info: 'Workflow.Witnesses.ReachFinishedOnMain.acts3o_ok' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms acts3o_ok
/--
info: 'Workflow.Witnesses.ReachFinishedOnMain.control_passed_on_main_rejoined' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms control_passed_on_main_rejoined
/-- info: 'Workflow.Witnesses.ReachFinishedOnMain.control_flag_drops' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control_flag_drops

end Workflow.Witnesses.ReachFinishedOnMain
