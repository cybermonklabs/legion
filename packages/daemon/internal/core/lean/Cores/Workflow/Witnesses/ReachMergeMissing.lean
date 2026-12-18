import Cores.Workflow.ProgressClose

/-!
# Reach `MergeMissingAttestationHead` (INFRA-6532, over the copy at `infra-6532/progress-g2` b74c59b0)

Lines of `ProgressClose.lean` are of the workspace's file (CloseG2's port, `Close.Excluded` of seven fields); the rest at
b74c59b0. The exclusion (`ProgressClose.lean:157-169`): an open attesting task that merges and implements nothing, whose
joins lack the head a tester that does not read it read its input at (`containsAttestationHeads s t = false`,
`Attest.lean:733-753`). The copy's read answer now meets the engine's guard (`EngineWrite.readAnswer`, `Fact.lean:222-226`,
premise `PullHeadRules.ReadAnswerOK`, `PullHeadRules.lean:219-223`): each input of the answer is the task's own head at
its joined head, or a head the join expects (`readExpected`, `PullHeadRules.lean:203-204`, which holds the
`attestation:` heads, `neededAttestationHeads`, `:189-199`). The guard bounds the answer from above. It asks no input of
it: an answer that holds the own head alone meets it.

**Answer: REACHED, by two facts the engine can apply, from a state that keeps `Inv` where every open task has a next
move.**

Fixture `r0` (three tasks, the plan's one sink `t`): `w` implements, done at `hw`; `v` tests `w` and then has an
auditor's step (`[testV, xStep]`), done at `hv`, its tester's pass of `w` read at `r` (`vPassW`); `t` is the merge task
(`[testT, mergeStep]`), implements nothing, needs `w` and `v`, joined at `h` (`v` at `hv`, `w` at `hw`), stands at its
test with its tester's run open and the report owed (M3). `v` does not read `t`, so `t`'s fence asks
`attestation:w:v:1` at `r`.

* Fact 1 (`acts1`): `t`'s tester passes `w` at `t`'s joined head `h`. `passAttested` (`Attest.lean:884-913`) records
  `h` (the test is `t`'s last step place: `isStepPlace` excludes the merge, `Stepping.lean:144-146`) and reads the
  merge's gate (`mergeAttested`, `Attest.lean:855-865`): no read of `h` stands (`passedHeadCurrent`), so `t` waits for
  its attestation and the read of `h` is due (M4).
* Fact 2 (`acts2`): the read's answer holds `head:t` at `h` and not `attestation:w:v:1`. It meets `ReadAnswerOK`
  (`acts2_ok`). The close's gate now finds every term true but the fence: `containsAttestationHeads` is false, since `t`'s
  joined head `h` is not `r` and its joins hold no `attestation:w:v:1`. `readLacksInput` returns only a task that
  implements (`Attest.lean:760-762`); the settle's rejoin needs a stale join or stale own evidence (`Step.lean:509-511`),
  both current here; the read of `h` stands, so no read is due. `t` has no next move (`r2_stuck`); the state is a
  fixpoint of the close and is `MergeMissingAttestationHead`.

Control (`control_full`): the same read answered with `attestation:w:v:1` at `r` too, which the guard also takes, opens
the gate: `t` moves to its merge and has a next move (M8). So the one input the answer omits decides the state.

## Go's side: no contract on the answer excludes it

At daemon-cutover 1f57adef46e55 (`daemon/outbox_task_attestations.go`, `record/attestations.go` and
`workflow/attestation.go` are the same at 3e5132c7):

* The outbox (`daemon/outbox_task_attestations.go:71`, `:85-106`) compares each expected input (`ReadInputs`:
  `JoinInputs` and `NeededAttestationHeads`, `record/attestations.go:169-176`, `:211-225`) with the task's head and puts
  it in the answer only where GitHub answers `ahead` or `identical`; `behind` and `diverged` leave it out (`:101`). It
  writes the answer (`:130-133`) and then waits (`:140-142`, "the engine keeps this answer").
* The engine (`workflow/attestation.go:531-542`) refuses an answer whose inputs are not expected heads; it refuses none
  for an expected head it lacks, and writes the answer over the joined inputs (`:551-556`). `ReadAnswerOK` is this guard.
* The core (`core/workflow/attest.go:1187-1214`) keeps the fence for the merge task and returns only a task that
  implements (`readLacksInput`).

So Go leaves `attestation:w:v:1` out exactly when `r` is not an ancestor of `t`'s head `h`, and Go keeps no contract
that it is one. A tester's commit is held only to contain its completion inputs (`api/attestation.go:55-104`,
`ATTESTATION_OLD_HEAD`), not to be its branch's head (`api/handoff.go:42-48` holds only the implementer to its pushed
head); the copy's `attestationOf` takes such a commit with the API's read as proof (`Attest.lean:487-495`). The merge
task joins `v` at `v`'s joined head (`daemon/outbox_task_branch.go:125-141`), `hv` here, the auditor's head. So with
`v`'s tester naming a commit `r` that `v`'s later branch does not hold (a commit pushed elsewhere, or `v`'s branch
rewritten after the test), Go's answer is this route's partial answer. The Prop a Go contract would have to keep to
close the case, for the merge task `t` at the read of its head `h`: every `attestation:` head of
`neededAttestationHeads s t` is an ancestor of `h`, equivalently the answer holds all of `readExpected s t`
(`answer_closes`: under it the gate opens on this route). Nothing in Go keeps it; the ordinary case (a tester naming
its branch's head, its branch only moving forward) satisfies it without a check.
-/

open Workflow Workflow.Progress Workflow.Progress.Close

namespace Workflow.Witnesses.ReachMergeMissing

/-! Decidable instances, as `ProgressCloseCx2.lean:41-60`. -/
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

/-- `w`: implements, done at `hw`, its own head read. -/
def wTask : Task :=
  { (default : Task) with
    id := "w", line := [implStep], «at» := 1, state := TaskDone, passedHead := "hw", joinedHead := "hw",
    joinedInputs := [{ key := "head:w", head := "hw" }] }
/-- `v`: tests `w`, then an auditor's step; done at `hv`, the auditor's head, its own head read. -/
def vTask : Task :=
  { (default : Task) with
    id := "v", line := [testV, xStep], «at» := 2, state := TaskDone, needs := ["w"], passedHead := "hv",
    joinedHead := "hv", joinedInputs := [{ key := "head:v", head := "hv" }, { key := "w", head := "hw" }] }
/-- `t`: the merge task, the plan's one sink; implements nothing, needs `w` and `v`, joined at `h`; at its test. -/
def tTask : Task :=
  { (default : Task) with
    id := "t", line := [testT, mergeStep], «at» := 1, state := TaskRunning, needs := ["w", "v"], joinedHead := "h",
    joinedInputs := [{ key := "v", head := "hv" }, { key := "w", head := "hw" }], joinAttempt := 1 }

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

theorem r0_inv : Workflow.Progress.Inv r0 := by inv_dec rank

/-- `w` and `v` are finished; `t`'s tester's report is owed (M3). -/
theorem r0_progressing (reaches : Notice → Prop) : Progressing reaches r0 := by
  intro _ x ⟨hx, hF⟩
  refine three_tasks (P := fun x => Finished x = false → NextMove reaches r0 x) (by decide +kernel)
    (fun h => absurd h (by decide +kernel)) (fun h => absurd h (by decide +kernel))
    (fun _ => .report (by decide +kernel) (by decide +kernel)) x hx hF

/-! ## Fact 1: `t`'s tester passes `w` at `t`'s joined head `h` -/

def tReport : Report :=
  { (default : Report) with
    key := "test-t2", claim := "qt", role := Tester, task := "t", generation := 3, serving := 3, entry := 2,
    commit := "h", verdict := VerdictPass, summary := "t passes", body := "{\"test\":2}", write := WriteWritten,
    record := "rec-t", version := 1, session := "s-t" }

def acts1 : List Act := [.event (NewReport 200 tReport)]
def r1 : State := factOf step r0 acts1 210 []

theorem acts1_ok : FactActs step 210 [] r0 [] acts1 := by
  refine ⟨trivial, ?_, ?_, ?_, ?_, ?_, ?_⟩ <;> decide +kernel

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
      ownHeadCovered (r1.tasks.getD 2 default) = false := by
  refine ⟨?_, ?_, ?_, ?_, ?_, ?_, ?_⟩ <;> decide +kernel

theorem r1_inv : Workflow.Progress.Inv r1 := by inv_dec rank

/-- `t`'s read is due (M4). -/
theorem r1_progressing (reaches : Notice → Prop) : Progressing reaches r1 := by
  intro _ x ⟨hx, hF⟩
  refine three_tasks (P := fun x => Finished x = false → NextMove reaches r1 x) (by decide +kernel)
    (fun h => absurd h (by decide +kernel)) (fun h => absurd h (by decide +kernel))
    (fun _ => .read (by decide +kernel) (by decide +kernel)) x hx hF

/-! ## Fact 2: the read of `h` answers with `t`'s own head and no `attestation:w:v:1` -/

/-- The answer of Go's outbox where `r` is not an ancestor of `h` (`outbox_task_attestations.go:88-106`): `v@hv` and
`w@hw` are already `t`'s joined inputs, so `answered` adds `head:t` alone. -/
def answer : List Input := [{ key := "head:t", head := "h" }]
def readOf (s : State) : State :=
  withTask s 2 { (s.tasks.getD 2 default) with joinedInputs := PullHeadRules.answered (s.tasks.getD 2 default) answer }

def acts2 (s : State) : List Act := [.write (readOf s)]
def r2 : State := factOf step r1 (acts2 r1) 300 []

/-- The guard: the join expects `attestation:w:v:1` at `r`; the guard takes the answer without it and the answer with
it. -/
theorem guard_takes :
    PullHeadRules.readExpected r1 (r1.tasks.getD 2 default) =
        [{ key := "attestation:w:v:1", head := "r" }, { key := "v", head := "hv" }, { key := "w", head := "hw" }] ∧
      PullHeadRules.ReadAnswerOK r1 2 answer ∧
      PullHeadRules.ReadAnswerOK r1 2 [{ key := "attestation:w:v:1", head := "r" }, { key := "head:t", head := "h" }] := by
  refine ⟨?_, ?_, ?_⟩ <;> decide +kernel

theorem acts2_ok : FactActs step 300 [] r1 [] (acts2 r1) := by
  refine ⟨trivial, [], [], .readAnswer r1 2 answer (by decide +kernel) (by decide +kernel) (by decide +kernel)
    (by decide +kernel), by contract_dec rank, by decide +kernel, by decide +kernel, ?_⟩
  refine ⟨by decide +kernel, by decide +kernel, rfl, by decide +kernel⟩

/-- `t` has no next move in `r2`, whatever notices reach: it waits for its attestation (not idle, no join or agent
wait), its read of `h` stands, and it waits for no task (`WaitsForCases` false of each: `w` and `v` are done, `v`'s
pass of `w` covers it). -/
theorem t_no_move (reaches : Notice → Prop) : ¬ NextMove reaches r2 (r2.tasks.getD 2 default) :=
  not_nextMove (by decide +kernel) (by decide +kernel) (by decide +kernel) (by decide +kernel) (by decide +kernel)

/-- **The route reaches `MergeMissingAttestationHead`.** `r2` keeps `Inv` and is a fixpoint of the close; `t` waits for
its attestation at the merge's gate, its own head read, its joins without `attestation:w:v:1`, so the fence is false;
`t` has no next move. -/
theorem r2_stuck :
    Workflow.Progress.Inv r2 ∧ closeFact step r2 400 [] = r2 ∧ MergeMissingAttestationHead r2 ∧
      (r2.tasks.getD 2 default).wait = WaitAttestation ∧ ownHeadCovered (r2.tasks.getD 2 default) = true ∧
      headOf (r2.tasks.getD 2 default).joinedInputs "attestation:w:v:1" = "" ∧
      containsAttestationHeads r2 (r2.tasks.getD 2 default) = false ∧
      passedHeadCurrent (r2.tasks.getD 2 default) = true ∧ joinedCurrent r2.tasks (r2.tasks.getD 2 default) = true ∧
      taskAttested r2 "t" = true ∧ attesterCovered r2 (r2.tasks.getD 2 default) = true ∧
      ¬ Progressing (fun _ => True) r2 :=
  ⟨by inv_dec rank, by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel,
    by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel,
    not_progressing_at (t := r2.tasks.getD 2 default) (by decide +kernel) (by decide +kernel) (t_no_move _)⟩

/-! ## Control: the answer with `attestation:w:v:1` opens the gate -/

def full : List Input := [{ key := "attestation:w:v:1", head := "r" }, { key := "head:t", head := "h" }]
def readFull (s : State) : State :=
  withTask s 2 { (s.tasks.getD 2 default) with joinedInputs := PullHeadRules.answered (s.tasks.getD 2 default) full }
def r2full : State := factOf step r1 [.write (readFull r1)] 300 []

theorem full_ok : FactActs step 300 [] r1 [] [.write (readFull r1)] := by
  refine ⟨trivial, [], [], .readAnswer r1 2 full (by decide +kernel) (by decide +kernel) (by decide +kernel)
    (by decide +kernel), by contract_dec rank, by decide +kernel, by decide +kernel, ?_⟩
  refine ⟨by decide +kernel, by decide +kernel, rfl, by decide +kernel⟩

/-- The answer that holds every expected head (the Prop a Go contract would keep) opens the gate: `t` moves to its
merge, its merge queued on the issue's open pull request (M8), and every open task has a next move. -/
theorem control_full :
    (r2full.tasks.getD 2 default).«at» = 2 ∧ (r2full.tasks.getD 2 default).wait = "" ∧
      containsAttestationHeads r2full (r2full.tasks.getD 2 default) = true ∧ Progressing (fun _ => True) r2full := by
  refine ⟨by decide +kernel, by decide +kernel, by decide +kernel, ?_⟩
  intro _ x ⟨hx, hF⟩
  refine three_tasks (P := fun x => Finished x = false → NextMove (fun _ => True) r2full x) (by decide +kernel)
    (fun h => absurd h (by decide +kernel)) (fun h => absurd h (by decide +kernel))
    (fun _ => .mergeQueued (by decide +kernel)) x hx hF

/-- The Prop that closes the case on this route: an answer holding each head the join expects. -/
theorem answer_closes :
    ∀ x ∈ PullHeadRules.readExpected r1 (r1.tasks.getD 2 default),
      headOf (PullHeadRules.answered (r1.tasks.getD 2 default) full) x.key = x.head := by
  decide +kernel

/-- info: 'Workflow.Witnesses.ReachMergeMissing.r2_stuck' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms r2_stuck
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

end Workflow.Witnesses.ReachMergeMissing
