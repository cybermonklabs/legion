import Cores.Workflow.ProgressClose

/-!
# Reach `FinishedAttesterUncovered`'s on-main case (INFRA-6532, over the copy at `infra-6532/progress-g2` b74c59b0)

Lines of `ProgressClose.lean` are of the workspace's file (CloseG2's port, `Close.Excluded` of seven fields); the rest at
b74c59b0. The exclusion (`ProgressClose.lean:76-92`): an open attesting task `t`'s attestation reaches an attester `u`
that is finished, does not cover its inputs, whose every input other than itself passed its steps, and that the
done-attester rerun does not take (`rerunsDone s u = false`). The case the copy
leaves (`ProgressCloseCx.cx_finishedAttesterOnMain`, state `testerOnMain`): `t = a` implements and passed again at `h1`,
its own head read; `u = b` tests `a`, is done, its last passed head on main, its evidence a pass of `a` at `h0`.

## Does the state still have no next move, with mainGate merged?

Yes (`witness_stuck`). mainGate (`mergeAttested` lets a task on main through its gate first, `Attest.lean:855-865`)
reads only the merge task's gate; `testerOnMain` has no merge task, and `a`'s finish (`finishPass`,
`Attest.lean:807-829`) needs `taskAttested a`, which walks to `b` and fails on its coverage. The settle's done-attester
rerun (`rerunsDone`, `Step.lean:535-538`, run first in each pass, `settlePassDone`, `:554`) and the pass's rejoins
(`Step.lean:491-494`, `:509-511`) skip `b` because it is on main (`onMain`). The close at 300 leaves the state as it is,
and `a` has no next move: `WaitsFor.attester` needs `b` open, `WaitsFor.throughFinished` needs an input of `b` that has
not passed (`Progress.lean:151-162`). Control (`witness_off_main`): the same state with `b` off main is rerun (`b` waits
for its join, M5).

## Is it reached by the engine's own facts?

**Answer: REACHED, by five facts the engine can apply, from a state that keeps `Inv` where every open task has a next
move.** The end state differs from `testerOnMain` in one way: `b` stands on main by its own pull request merged
(`onMainByOwnPullRequest`) and is passed, so it is finished by `standsOnMain` (`Attest.lean:620-626`), not done with
`passedHeadOnMain`. Both are a finished attester on main that no rerun takes.

Fixture `r0` (three tasks): `a` implements, passed at `h0`, its own head read; `b` tests `a` (needs `a`), passed at
`hb` with a pass of `a` at `h0`, its own pull request (the one Legion opens for a task that implements nothing,
`daemon/outbox_task_branch.go:149-157`) open at `hb`; `c` tests `a` (needs `a`), joined at `hc0`, its tester's run open
and the report owed (M3). `a` is not done: `c` does not cover it yet.

* Fact 1 (`acts1`): `c`'s tester fails `a` at `hc0`. `returnAttested` (`Step.lean:357-374`) makes `c` wait for its
  attestation and returns `a` (`revocable`: passed, not on main) to its implementation step, its start owed, its passed
  head `h0` kept (`returnInput`, `Step.lean:317-331`).
* Fact 2 (`acts2`): a person merges `b`'s own pull request to main (`EngineWrite.gitHub`). `b` stands on main.
* Fact 3 (`acts3`): `a`'s run starts, its start is delivered, its implementer passes it at `h1`. The close's settle
  rejoins `c` (its fail of `a` at `h0` is stale), and passes over `b`: its pass of `a` at `h0` is stale too, but it is
  on main (`Step.lean:491`; `rerunsDone` takes only a done task, and not one on main). `a`'s read is due (M4).
* Fact 4 (`acts4`): the read's answer (`EngineWrite.readAnswer`, under `ReadAnswerOK`): `a`'s own head read at `h1`.
  `a` waits for `c` (M6), which waits for its join (M5).
* Fact 5 (`acts5`): the join's answer, the start of `c`'s run, and `c`'s tester's pass of `a`
  at `h1`. `c` covers `a`; `b` does not and no rule reruns it: `taskAttested a` is false, so `a` is never made done, and
  `a` has no next move (`r5_stuck`). `c`, which needs `a`, waits on it. The state is a fixpoint of the close and is
  `FinishedAttesterUncovered`.

Control (`control_not_on_main`): without fact 2, fact 3's close rejoins `b` (M5): `onMain b` is what makes the state.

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

`control_flag_outlives_head` is a copy finding beside the answer: where the ancestry write also marks `a` at fact 2 (as
the planned loader would), the copy keeps `a.passedHeadOnMain` true after `a` passes at `h1` (`AncestryWrite` is
monotone per task, `Fact.lean:170-176`, and no step clears the flag when the passed head changes), so the copy finishes
`a` as standing on main, while the planned loader reads `h1` off main. The copy then hides this stall.

No invariant over the copy's facts excludes the state (the route is from an `Inv` state by facts meeting `FactActs`),
and no Go contract closes it: Go's settle at 1f57adef46e55 rejoins no task whose own pull request merged to main
(`core/workflow/attest.go:967-971`, `:984-986`) and has no stale-evidence or done-attester rerun yet (the copy's are
LEGION's rules, model first), so Go leaves `b` as the copy does; and nothing stops a person merging a tester's own pull
request while its input is at work again.
-/

open Workflow Workflow.Progress Workflow.Progress.Close

namespace Workflow.Witnesses.ReachFinishedOnMain

/-! Decidable instances, as `ProgressCloseCx.lean:43-68`. -/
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
instance (s : State) (e : Event) : Decidable (EventOK s e) := by unfold EventOK; infer_instance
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
    attests := true, tasks := [inputAgain, mainTester], runningAgentsKnown := true,
    evidence := [{ (default : Attestation) with
      task := "a", attester := "b", position := 1, sourceHead := "h0", readHead := "r0", verdict := VerdictPass }] }

def testerRank (x : String) : Nat := if x = "b" then 1 else 0

/-- **The witness still stalls on this copy.** The close at 300 leaves `testerOnMain` as it is; it keeps `Inv`; `b` is
done, on main, uncovered, and no rerun takes it; `a` has no next move. -/
theorem witness_stuck :
    Workflow.Progress.Inv testerOnMain ∧ closeFact step testerOnMain 300 [] = testerOnMain ∧
      rerunsDone testerOnMain mainTester = false ∧ ownEvidenceStale testerOnMain mainTester = true ∧
      attesterCovered testerOnMain mainTester = false ∧ taskAttested testerOnMain "a" = false ∧
      FinishedAttesterUncovered testerOnMain ∧ ¬ Progressing (fun _ => True) testerOnMain :=
  ⟨by inv_dec testerRank, by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel,
    ⟨inputAgain, mainTester, "a", by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel,
      AttestReach.self, by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel⟩,
    not_progressing_at (t := inputAgain) (by decide +kernel) (by decide +kernel)
      (not_nextMove (by decide +kernel) (by decide +kernel) (by decide +kernel) (by decide +kernel)
        (by decide +kernel))⟩

/-- The control: the same state with `b` off main is taken by the done-attester rerun: the close leaves `b` waiting for
its join (M5). -/
def offMain : State :=
  { testerOnMain with tasks := [inputAgain, { mainTester with passedHeadOnMain := false }] }

theorem witness_off_main :
    rerunsDone offMain (offMain.tasks.getD 1 default) = true ∧
      ((closeFact step offMain 300 []).tasks.getD 1 default).wait = WaitJoin := by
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
  have hc : NextMove reaches r0 (r0.tasks.getD 2 default) := .report (by decide +kernel) (by decide +kernel)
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
def r1 : State := factOf step r0 acts1 210 []

theorem acts1_ok : FactActs step 210 [] r0 [] acts1 := by
  refine ⟨trivial, ?_, ?_, ?_, ?_, ?_, ?_⟩ <;> decide +kernel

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
def r2 : State := factOf step r1 (acts2 r1) 300 []

theorem gitHub_merge (s : State) (h : GitHubWrite s s.pullRequest s.rows
    (s.tasks.set 1 { (s.tasks.getD 1 default) with pullState := PullRequestMerged })) :
    EngineWrite s (mergedB s) (mergeTakes s s.pullRequest) [] :=
  EngineWrite.gitHub s _ s.linked s.rows _ h

set_option maxRecDepth 100000 in
theorem acts2_ok : FactActs step 300 [] r1 [] (acts2 r1) := by
  refine ⟨trivial, _, [], gitHub_merge r1 (by unfold GitHubWrite; decide +kernel), by contract_dec rank,
    by decide +kernel, by decide +kernel, ?_⟩
  refine ⟨by decide +kernel, by decide +kernel, rfl, by decide +kernel⟩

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

def aRun : OpenRun :=
  { (default : OpenRun) with generation := 3, task := "a", place := 1, role := Implementer, claim := "i", entry := 2 }
def startedA (s : State) : State := { s with openRuns := s.openRuns ++ [aRun] }

def aReport : Report :=
  { (default : Report) with
    key := "impl-a2", claim := "i", role := Implementer, task := "a", generation := 3, serving := 3, entry := 2,
    commit := "h1", summary := "fixed", body := "{\"impl\":2}", write := WriteWritten, record := "rec-a2",
    version := 1, session := "s-a" }

def oweEffect : Core.EffectID := (r2.owed.headD default).effect

def acts3 (s : State) : List Act :=
  [.write (startedA s), .event (NewDelivered 400 oweEffect), .event (NewReport 410 aReport)]
def r3 : State := factOf step r2 (acts3 r2) 420 []

theorem acts3_ok : FactActs step 420 [] r2 [] (acts3 r2) := by
  refine ⟨trivial, [], [(aRun.task, aRun.place)], .startRun r2 aRun (by decide +kernel) (by decide +kernel),
    by contract_dec rank, by decide +kernel, by decide +kernel, ?_⟩
  refine ⟨trivial, ?_, ?_, trivial, ?_, ?_, ?_, ?_, ?_, ?_⟩ <;> decide +kernel

/-- Fact 3 as the copy takes it: `a` passed at `h1`, its read due; the close rejoined `c` (its fail of `a` at `h0` is
stale) and passed over `b`, whose pass of `a` at `h0` is stale too, because `b` is on main. -/
theorem fact3_route :
    (r3.tasks.getD 0 default).state = TaskPassed ∧ (r3.tasks.getD 0 default).passedHead = "h1" ∧
      ReadDue r3 (r3.tasks.getD 0 default) ∧ (r3.tasks.getD 2 default).wait = WaitJoin ∧
      (r3.tasks.getD 1 default).state = TaskPassed ∧ ownEvidenceStale r3 (r3.tasks.getD 1 default) = true ∧
      onMain (r3.tasks.getD 1 default) = true := by
  refine ⟨?_, ?_, ?_, ?_, ?_, ?_, ?_⟩ <;> decide +kernel

theorem r3_inv : Workflow.Progress.Inv r3 := by inv_dec rank

/-- `a`'s read is due (M4); `c` waits for its join (M5); `b` is finished. -/
theorem r3_progressing (reaches : Notice → Prop) : Progressing reaches r3 := by
  intro _ x ⟨hx, hF⟩
  exact three_tasks (P := fun x => Finished x = false → NextMove reaches r3 x) (by decide +kernel)
    (fun _ => .read (by decide +kernel) (by decide +kernel)) (fun h => absurd h (by decide +kernel))
    (fun _ => .join (by decide +kernel) (by decide +kernel)) x hx hF

/-! ## Fact 4: the read of `a`'s head answers -/

def answer : List Input := [{ key := "head:a", head := "h1" }]
def readOf (s : State) : State :=
  withTask s 0 { (s.tasks.getD 0 default) with joinedInputs := PullHeadRules.answered (s.tasks.getD 0 default) answer }

def acts4 (s : State) : List Act := [.write (readOf s)]
def r4 : State := factOf step r3 (acts4 r3) 500 []

theorem acts4_ok : FactActs step 500 [] r3 [] (acts4 r3) := by
  refine ⟨trivial, [], [], .readAnswer r3 0 answer (by decide +kernel) (by decide +kernel) (by decide +kernel)
    (by decide +kernel), by contract_dec rank, by decide +kernel, by decide +kernel, ?_⟩
  refine ⟨by decide +kernel, by decide +kernel, rfl, by decide +kernel⟩

theorem r4_inv : Workflow.Progress.Inv r4 := by inv_dec rank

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
    wait := "", joinedHead := "hc1", joinedInputs := [{ key := "a", head := "h1" }] }
def startedC (s : State) : State := { s with openRuns := s.openRuns ++ [cRun] }

def cPass : Report :=
  { (default : Report) with
    key := "test-c3", claim := "qc", role := Tester, task := "c", generation := 3, serving := 3, entry := 2,
    commit := "hc1", verdict := VerdictPass, summary := "a passes", body := "{\"test\":3}", write := WriteWritten,
    record := "rec-c3", version := 2, session := "s-c" }

def acts5 (s : State) : List Act :=
  [.write (joinedC s), .write (startedC (joinedC s)), .event (NewReport 600 cPass)]
def r5 : State := factOf step r4 (acts5 r4) 610 []

theorem acts5_ok : FactActs step 610 [] r4 [] (acts5 r4) := by
  refine ⟨trivial, _, [], .joinAnswer r4 2 "hc1" [{ key := "a", head := "h1" }] (by decide +kernel),
    by contract_dec rank, by decide +kernel, by decide +kernel, ?_⟩
  refine ⟨trivial, [], [(cRun.task, cRun.place)], .startRun _ cRun (by decide +kernel) (by decide +kernel),
    by contract_dec rank, by decide +kernel, by decide +kernel, ?_⟩
  refine ⟨trivial, ?_, ?_, ?_, ?_, ?_, ?_⟩ <;> decide +kernel

def cPassA : Attestation :=
  { task := "a", attester := "c", position := 1, entry := 2, attempt := 2, sourceHead := "h1", readHead := "hc1",
    verdict := VerdictPass, report := "rec-c3" }

/-- `a` has no next move in `r5`, whatever notices reach: it passed (not idle, no join or agent wait), its read of
`h1` stands, and it waits for no task (`WaitsForCases` false of each: `b` is finished, `c` covers `a`, and `b`'s one
input `a` passed). -/
theorem a_no_move (reaches : Notice → Prop) : ¬ NextMove reaches r5 (r5.tasks.getD 0 default) :=
  not_nextMove (by decide +kernel) (by decide +kernel) (by decide +kernel) (by decide +kernel) (by decide +kernel)

/-- **The route reaches `FinishedAttesterUncovered`'s on-main case.** `r5` keeps `Inv` and is a fixpoint of the close;
`b` is finished (on main by its own pull request) and does not cover `a` at `h1`, its evidence stale; `c` covers `a`;
`taskAttested a` is false; `a` has no next move. -/
theorem r5_stuck :
    Workflow.Progress.Inv r5 ∧ closeFact step r5 700 [] = r5 ∧ r5.evidence = [bPassA, cPassA] ∧
      (r5.tasks.getD 0 default).state = TaskPassed ∧ ownHeadCovered (r5.tasks.getD 0 default) = true ∧
      onMain (r5.tasks.getD 1 default) = true ∧ Finished (r5.tasks.getD 1 default) = true ∧
      attesterCovered r5 (r5.tasks.getD 1 default) = false ∧ ownEvidenceStale r5 (r5.tasks.getD 1 default) = true ∧
      attesterCovered r5 (r5.tasks.getD 2 default) = true ∧ taskAttested r5 "a" = false ∧
      rerunsDone r5 (r5.tasks.getD 1 default) = false ∧
      FinishedAttesterUncovered r5 ∧ ¬ Progressing (fun _ => True) r5 :=
  ⟨by inv_dec rank, by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel,
    by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel,
    ⟨r5.tasks.getD 0 default, r5.tasks.getD 1 default, (r5.tasks.getD 0 default).id, by decide +kernel,
      by decide +kernel, by decide +kernel, by decide +kernel, AttestReach.self, by decide +kernel, by decide +kernel,
      by decide +kernel, by decide +kernel⟩,
    not_progressing_at (t := r5.tasks.getD 0 default) (by decide +kernel) (by decide +kernel) (a_no_move _)⟩

/-! ## Controls -/

/-- Without fact 2 (`b`'s pull request still open), fact 3's close rejoins `b` (its pass of `a` at `h0` is stale,
`Step.lean:491-494`): `b` waits for its join (M5). -/
def r3Open : State := factOf step r1 (acts3 r1) 420 []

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

def r3Flag : State := factOf step (flagA r2) (acts3 (flagA r2)) 420 []

/-- **Copy finding**: the flag outlives the head it was read for. With `a` marked on main at `h0`, `a` passes at `h1`
and the copy still reads it on main, so it is finished (`standsOnMain`) where the planned loader reads `h1` off main. -/
theorem control_flag_outlives_head :
    (r3Flag.tasks.getD 0 default).passedHead = "h1" ∧ (r3Flag.tasks.getD 0 default).passedHeadOnMain = true ∧
      Finished (r3Flag.tasks.getD 0 default) = true := by
  refine ⟨?_, ?_, ?_⟩ <;> decide +kernel

/-- info: 'Workflow.Witnesses.ReachFinishedOnMain.witness_stuck' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms witness_stuck
/-- info: 'Workflow.Witnesses.ReachFinishedOnMain.r5_stuck' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms r5_stuck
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
/--
info: 'Workflow.Witnesses.ReachFinishedOnMain.control_flag_outlives_head' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms control_flag_outlives_head

end Workflow.Witnesses.ReachFinishedOnMain
