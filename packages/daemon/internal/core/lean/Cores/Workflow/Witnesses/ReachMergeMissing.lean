import Cores.Workflow.ProgressStalls

/-!
# Reach `MergeMissingAttestationHead` (INFRA-6532, over #10082's core)

Lines are of this tree: `infra-6532/g1-plants`, the copy of cybermonklabs/legion #10082's workflow core. The stall
(`ProgressClose.lean:216-221`, `Close.MergeMissingAttestationHead`): an open attesting task that merges and implements
nothing, whose joins lack the head a tester that does not read it read its input at (`containsAttestationHeads s t =
false`, `Attest.lean:759-760`, its loop `heldAttestationHeads`, `:738-749`). The finish and the merge's gate wait for
that fence (`finishPass`, `Attest.lean:873-874`; `mergeAttested`, `:905-913`), and `returnLacking` returns only a task
that implements (`readLacksInput`, `Attest.lean:818-820`; `returnsLacking`, `Step.lean:961-964`) and rejoins one that
implements nothing only where no read of it can be asked (`rejoinsUnread`, `Step.lean:974-977`).

The read's answer is main's E1 (`EngineWrite.readAnswer`, `Fact.lean:262-264`). Its guard `ReadAnswerOK`
(`Fact.lean:200-204`) takes an answer each input of which is the task's own head at its joined head, or a head its read
compares (`readInputs`, `Attest.lean:781-788`: the inputs its join takes and the `attestation:` heads,
`neededAttestationHeads`, `:766-776`). The engine writes the answer in place of the task's joined inputs, with the digest
of the inputs the read compared (`answeredTask`, `Fact.lean:213-215`), so the read then stands (`readStands`,
`Attest.lean:797-798`: `readComparedKnown`, and `readCompared` the inputs the task needs now). The guard bounds the
answer from above. It asks for no input.

**Answer: REACHED, by two facts the engine can apply, from a state that keeps `Inv` and `Kept` where every open task has
a next move** (`route_stalls`, in `ProgressStalls.Stalls`'s form, from `r1` by fact 2).

Fixture `r0` (three tasks, the plan's one sink `t`): `w` implements, done at `hw`; `v` tests `w` and then has an
auditor's step (`[testV, xStep]`), done at `hv`, its tester's pass of `w` read at `r` (`vPassW`); `t` is the merge task
(`[testT, mergeStep]`), implements nothing, needs `w` and `v`, joined at `h` (`v` at `hv`, `w` at `hw`), its own pull
request open at `h`, and stands at its test with its tester's run open and the report owed (M3). `v` does not read `t`,
so `t`'s fence asks for `attestation:w:v:1` at `r`.

* Fact 1 (`acts1`): `t`'s tester passes `w` at `t`'s joined head `h`. `passAttested` (`Attest.lean:932-963`) records
  `h` (the test is `t`'s last step place: `isStepPlace` excludes the merge) and reads the merge's gate (`mergeAttested`):
  no read of `h` stands, so `t` waits for its attestation and the read of `h` is due (M4).
* Fact 2 (`acts2`): the read's answer holds `head:t` at `h`, `v` at `hv` and `w` at `hw`, and not `attestation:w:v:1` at
  `r`. It meets `ReadAnswerOK` (`guard_takes`). The read stands, and the close's gate finds every term true but the fence:
  `containsAttestationHeads` is false, since `t`'s joined head `h` is not `r` and its joins hold no `attestation:w:v:1`.
  `returnLacking` neither returns `t` (it implements nothing) nor rejoins it (its read stands); the settle's rejoin of a
  waiting task needs a failed row or a stale join (`Step.lean:495-498`), and the join is current. No read is due. `t` has
  no next move; the state is a fixpoint of the close and is `MergeMissingAttestationHead`.

**Fact 2 re-chosen on this core.** b66's answer held `head:t` alone, which b66's `PullHeadRules.answered` added to the
joined inputs. E1 writes the answer in place of them, so that answer drops `v` and `w`: the join is stale and the settle
rejoins `t` (`Step.lean:496-498`), which then waits for its join (M5, `control_own_head_only`). Go's outbox puts in the
answer each input the head holds (below), so the answer here holds `v` and `w` too.

Control (`control_full`): the same read answered with `attestation:w:v:1` at `r` too, which the guard also takes, opens
the gate: `t` moves to its merge, its own pull request open (M8). So the one input the answer omits decides the state.

## Go's side: no contract on the answer excludes it

At #10082's head 0d2156a2 (`packages/daemon/internal/`):

* The outbox (`daemon/outbox_task_attestations.go`) asks GitHub, for each input the read compares (`stored.ReadInputs`,
  `:71`: the join's inputs and the needed attestation heads), how it stands to the task's head. It puts the input in the
  answer where the input is the head itself, or GitHub answers `ahead` or `identical`; `behind` and `diverged` leave it
  out (`:89-105`). It adds the task's own head (`:106`), writes the answer (`:130-133`), and then waits: "the engine
  keeps this answer" (`:140-143`).
* The engine's guard (`workflow/attestation.go:634-690`, `attestationJoined`, as `ReadAnswerOK` reads it) refuses an
  answer whose inputs are not heads the read expects. It refuses none for an expected head it lacks, and writes the
  answer in place of the joined inputs (`:677-687`, `answeredTask`).
* The core keeps the fence for the merge task and returns only a task that implements (`readLacksInput`, above).

So Go leaves `attestation:w:v:1` out exactly when `r` is not an ancestor of `t`'s head `h`, and Go has no contract that
it is one. At daemon-cutover 1f57adef46e55, a tester's commit is held only to contain its completion inputs
(`api/attestation.go:55-104`, `ATTESTATION_OLD_HEAD`), not to be its branch's head (`api/handoff.go:42-48` holds only the
implementer to its pushed head); the copy's `attestationOf` takes such a commit with the API's read as proof
(`Attest.lean:513-521`). The merge task joins `v` at `v`'s joined head (`daemon/outbox_task_branch.go:125-141` at
1f57adef46e55), `hv` here, the auditor's head. So with `v`'s tester naming a commit `r` that `v`'s later branch does not
hold (a commit pushed elsewhere, or `v`'s branch rewritten after the test), Go's answer is this route's answer. The Prop
a Go contract would have to keep to close the case, for the merge task `t` at the read of its head `h`: every
`attestation:` head of `neededAttestationHeads s t` is an ancestor of `h`, which means the answer holds all of
`readInputs s t` (`answer_closes`: under it the gate opens on this route). Nothing in Go keeps it; the ordinary case (a
tester naming its branch's head, its branch only moving forward) satisfies it without a check.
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
    attestationTargets := some ["w"],
    joinedHead := "hv", joinedInputs := [{ key := "head:v", head := "hv" }, { key := "w", head := "hw" }],
    readCompared := [{ key := "w", head := "hw" }], readComparedKnown := true }
/-- `t`: the merge task, the plan's one sink; implements nothing, needs `w` and `v`, joined at `h`, its own pull request
open at `h`; at its test. -/
def tTask : Task :=
  { (default : Task) with
    id := "t", line := [testT, mergeStep], «at» := 1, state := TaskRunning, needs := ["w", "v"], joinedHead := "h",
    attestationTargets := some ["w"],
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

/-- `t` has no next move in `r2`, whatever notices reach: it waits for its attestation (not idle, no join or agent
wait), its read of `h` stands, and it waits for no task (`WaitsForCases` false of each: `w` and `v` are done, `v`'s
pass of `w` covers it). -/
theorem t_no_move (reaches : Notice → Prop) : ¬ NextMove reaches r2 (r2.tasks.getD 2 default) :=
  not_nextMove (by decide +kernel) (by decide +kernel) (by decide +kernel) (by decide +kernel) (by decide +kernel)

/-- **The route reaches `MergeMissingAttestationHead`** (a reachability witness for the close's case split on
`Close.MergeMissingAttestationHead`). From `r1`, which keeps `Inv` and `Kept` (and is reached from `r0` by fact 1), fact
2 meets its contract and leaves `t` open with no next move (`Stalls`). Its result `r2` keeps `Inv` and `Kept` and is a
fixpoint of the close; `t` waits for its attestation at the merge's gate, its read standing, its joins without
`attestation:w:v:1`, so the fence is false while every other term of the gate holds. -/
theorem route_stalls :
    Stalls.Stalls r1 (acts2 r1) 300 [] [] (r2.tasks.getD 2 default) ∧ Inv r2 ∧ Progress.Kept r2 ∧
      closeFact step r2 400 [] [] = r2 ∧
      MergeMissingAttestationHead r2 ∧ (r2.tasks.getD 2 default).wait = WaitAttestation ∧
      readStands r2 (r2.tasks.getD 2 default) = true ∧
      headOf (r2.tasks.getD 2 default).joinedInputs "attestation:w:v:1" = "" ∧
      containsAttestationHeads r2 (r2.tasks.getD 2 default) = false ∧
      passedHeadCurrent r2 (r2.tasks.getD 2 default) = true ∧ joinedCurrent r2.tasks (r2.tasks.getD 2 default) = true ∧
      taskAttested r2 "t" = true ∧ attesterCovered r2 (r2.tasks.getD 2 default) = true :=
  ⟨⟨r1_inv.1, r1_inv.2, acts2_ok, by decide +kernel, by decide +kernel, by decide +kernel, t_no_move⟩,
    by inv_dec rank, by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel,
    by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel⟩

/-! ## Controls -/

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

/-- info: 'Workflow.Witnesses.ReachMergeMissing.route_stalls' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms route_stalls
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
