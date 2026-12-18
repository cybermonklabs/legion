import Cores.Workflow.Witnesses.MainGateRoute

/-!
# A rerun after an on-main merge returns an input: its new head is on no merged head (INFRA-6532, SE-LIM's second shape)

LEGION's `mainGate` rule (2026-12-18 15:49Z, INFRA-3570) has two halves. The copy's gate lets a task on main through
whatever the other tasks (`MainGate.mergeAttested_on_main`); the close is never made over a task's passed head that no
merged head holds, and the next change carries that head (`Close.Unmerged` on `infra-6532/close-unmerged-head`). This
module is the workflow half of the second shape: a settle's rerun of an attester, after a person merged the merge task's
own pull request, fails an input, which is returned and passes at a new head that the merged head does not hold. The
facts run on the copy's own `step` as `Witnesses/MainGateRoute.lean` runs them (a fact's acts, then its close: `Settle`,
then `AgentAvailable` at the issue's generation), and the close's fact is read off the end state by that module's
`unmergedHeads`.

The plan attests. `a` implements, passed at `a1`, the read of its own head standing. `b` tests `a` (one test step that
attests, needs `a`) and is done, its join holding `a` at `a0` and its evidence a pass of `a` at `a0`: stale, as in
ProgressProof's `testerFinished` (`Faults/FinishedAttesterUncovered.lean`). `m` reviews, attesting `a`, then merges; it
needs `a` and `b`, so it is the plan's one sink (`plan.Supported` refuses two, `plan/validate.go:831-835`); its join
took `a` at `a1` and `b` at `hb` into `hm`; its reviewer approved at `hm` and its pass of `a` at `a1` stands; it waits
for attestation at its review (`a` is not done: `b`'s cover of `a` is at `a0`); its own pull request #12 is open at
`hm`.

1. A person merges #12 to main (GitHub's write): `m` is on main. The close's settle reruns the done tester `b`
   (`rerunsDone`; guard (a) holds, no task verifies), first in its pass (LEGION 15:08Z (b)): `b`'s join is asked,
   attempt 2. `m`'s join needs `b`, so it is not ready and the pass does not move `m`.
2. The engine answers `b`'s join (`a` at `a1`, joined head `jb2`) and starts `b`'s test.
3. `b`'s tester fails `a` at `hb2`, its read naming `a` at `a1`. The copy keeps the fail of `a` at `a1`; `a`, revocable
   and not on main, returns to its implementation (`returnAttested`, `returnInputs`); `b` waits for attestation.
4. `a`'s implementer passes at `a2`. The report's settle rejoins `b` again (attempt 3: its row failed and its evidence is
   stale), and the read of `a`'s own head is asked.
5. The engine answers that read (`a2`) and `b`'s join (`a` at `a2`, `jb3`), and starts `b`'s test.
6. `b`'s tester passes `a` at `a2`, at `hb3`: `b` passes. The report's settle reaches `m`, on main, waiting where its
   work stands with its join ready: it moves on and takes the merge already made (`take_merge` #12). No step rejoined
   `m`, which is on main (`!onMain`): its join still holds `a` at `a1` and `b` at `hb`.

- `rerun_returns_input`: facts 1-3, the done tester's rerun after the merge and its fail returning `a`.
- `rerun_ends_unmerged`: the route ends with `m` merged (verifying, its merge taken at fact 6, its join as before),
  `a` passed at `a2` with its own head read, not on main and not done (its finish needs `m`'s pass at `a2`, which no step
  asks of a merged task), `b` passed at `hb3`, and the close a fixpoint of the workflow core. The close's fact is
  `[("a", "a2"), ("b", "hb3")]`: `a`'s new head, and `b`'s, since the rerun ran `b`'s test again on a new join, whose
  head no merged head holds either.
- The controls. `control_no_rerun`: with `b`'s join and evidence current at `a1`, fact 1's close makes `a` and `b` done
  and `m` takes its merge, and the close's fact is empty. `control_rerun_passes`: where `b`'s rerun passes `a` at `a1`
  instead, `a` is done at `a1`, which `m`'s join holds, `m` takes its merge, and the close's fact holds `b`'s new head
  alone. `control_no_merge`: the same six facts with #12 open: after fact 6 `m` is rejoined and takes no merge, so its
  next join takes `a` at `a2`: the head left out is the on-main merge's.

`r0` is a state, not the end of a route: any settle reruns its stale tester, merge or not (`control_no_merge`'s first
close rejoins `b` as fact 1's does). The route puts the person's merge before that settle, which is the shape.

The close half is `Close.Unmerged` at `infra-6532/close-unmerged-head` d9c54162, which this tree does not hold: there
`Close.Rules.Facts.unmerged` is the loader's input, which no Go fills yet (at d9c54162 `record.CloseFacts` has no such
field, `record/close_wait.go:25-75`, and `leancopy.PutFacts` ends at `Told`, `record/leancopy/codec.go:449-467`). For
facts whose `unmerged` is this end state's list the judge's wait is not done (`ruled_no_close_unmerged`), no door but a
person's close writes done (`no_close_over_unmerged`), and the engine starts the next change carrying those heads
(`unmerged_starts_change`).
-/

namespace Workflow.Witnesses.RerunUnmerged

open Workflow
open Workflow.Witnesses.MainGateRoute (Act runActs closeFact factOf implStep reviewStep mergeStep unmergedHeads)

/-! ## The fixture -/

def testStep : LineStep := { (default : LineStep) with phase := Testing, role := Tester, claim := "q", attests := true }

/-- `a`: implements, passed at `a1`, the read of its own head standing. -/
def aTask : Task :=
  { (default : Task) with
    id := "a", line := [implStep], «at» := 1, state := TaskPassed, passedHead := "a1", joinedHead := "a1",
    joinedInputs := [{ key := "head:a", head := "a1" }] }

/-- `b`: tests `a`, done; its join holds `a` at `a0`. -/
def bTask : Task :=
  { (default : Task) with
    id := "b", line := [testStep], «at» := 1, state := TaskDone, needs := ["a"], passedHead := "hb", joinedHead := "hb",
    joinedInputs := [{ key := "a", head := "a0" }], joinAttempt := 1 }

/-- `m`: reviews (attesting `a`) then merges, needs `a` and `b`; its join took `a` at `a1` and `b` at `hb` into `hm`; it
waits for attestation at its review; its own pull request #12 open at `hm`. -/
def mTask : Task :=
  { (default : Task) with
    id := "m", line := [reviewStep, mergeStep], «at» := 1, state := TaskRunning, wait := WaitAttestation,
    needs := ["a", "b"], joinedHead := "hm",
    joinedInputs := [{ key := "a", head := "a1" }, { key := "b", head := "hb" }, { key := "head:m", head := "hm" }],
    joinAttempt := 1, pullState := PullRequestOpen, pullHead := "hm" }

/-- `b`'s evidence: a pass of `a` at `a0`. -/
def bOld : Attestation :=
  { task := "a", attester := "b", position := 1, entry := 1, attempt := 1, sourceHead := "a0", readHead := "hb",
    verdict := VerdictPass, report := "rec-b" }

/-- `m`'s evidence: its reviewer's pass of `a` at `a1`, read at `hm`. -/
def mPass : Attestation :=
  { task := "a", attester := "m", position := 1, entry := 1, attempt := 1, sourceHead := "a1", readHead := "hm",
    verdict := VerdictPass, report := "rec-rev" }

/-- Before the facts: `b`'s row passed at `hb`, `m`'s reviewer row approved at `hm` and completed; no run open. -/
def r0 : State :=
  { (default : State) with
    issue := "L-7", tree := "L-1", generation := 3, owner := "L-1/architect", attests := true, movedAt := 200,
    runningAgentsKnown := true, lastEffect := 4, pullRequest := MainGateRoute.ownPull,
    tasks := [aTask, bTask, mTask],
    runs := [{ (default : Run) with task := "a", place := 1, role := Implementer, claim := "i", entry := 1, given := true },
             { (default : Run) with task := "b", place := 1, role := Tester, claim := "q", entry := 1, given := true },
             { (default : Run) with task := "m", place := 1, role := Reviewer, claim := "v", entry := 1, given := true }],
    rows := [{ (default : Row) with
               task := "b", place := 1, role := Tester, claim := "q", commit := "hb", verdict := VerdictPass,
               completed := 150, record := "rec-b", version := 1, session := "s-b", summary := "tested", report := "{}" },
             { (default : Row) with
               task := "m", place := 1, role := Reviewer, claim := "v", commit := "hm", completed := 200,
               record := "rec-rev", version := 1, session := "s-rev", summary := "review", report := "{\"review\":1}",
               decision := { (default : ReviewDecision) with state := DecisionApproved, head := "hm", body := "lgtm" } }],
    entries := [{ role := Implementer, entry := 1 }, { role := Tester, entry := 1 }, { role := Reviewer, entry := 1 }],
    evidence := [bOld, mPass] }

/-! ## The facts -/

/-- GitHub's write: a person merges `m`'s own pull request #12 to main. -/
def mergedM (s : State) : State :=
  { s with pullRequest := { s.pullRequest with state := PullRequestMerged },
           tasks := s.tasks.set 2 { (s.tasks.getD 2 default) with pullState := PullRequestMerged } }

/-- The engine's answer to `b`'s join (`EngineWrite.joinAnswer`): its joined head and inputs, its wait for the join
ended. -/
def joinAnswer (s : State) (head : String) (inputs : List Input) : State :=
  { s with tasks := s.tasks.set 1 { (s.tasks.getD 1 default) with wait := "", joinedHead := head, joinedInputs := inputs } }

/-- The start of `b`'s test the join gives in the same fact: the core's `AwaitAgent` door. -/
def bStart : Owe := { (default : Owe) with claim := "q", role := Tester, task := "b", place := 1, phase := Testing }

/-- A fact that answers `b`'s join and starts its test; then its close. -/
def joinFact (s : State) (head : String) (inputs : List Input) («at» : Core.Time) : State :=
  closeFact (step (joinAnswer s head inputs) (NewAwaitAgent «at» bStart)).1 («at» + 10)

/-- The effect of the start owed to `task`. -/
def owedOf (s : State) (task : String) : Core.EffectID := ((s.owed.filter (·.task == task)).headD default).effect

def bRun (entry : Int64) : OpenRun :=
  { generation := 3, task := "b", place := 1, role := Tester, claim := "q", entry, retroOpen := false }

def aRun (entry : Int64) : OpenRun :=
  { generation := 3, task := "a", place := 1, role := Implementer, claim := "i", entry, retroOpen := false }

/-- `b`'s tester's completion of `entry` at its own `commit`, with the ancestry read the completion route attaches: its
own task, place 1, the entry, its join `attempt`, the commit, and the input `a` at `aHead`. -/
def testerReport (key : String) (entry attempt : Int64) (commit verdict : String) (failed : List String)
    (aHead : String) : Report :=
  { (default : Report) with
    key, claim := "q", role := Tester, task := "b", generation := 3, serving := 3, entry, commit, verdict,
    failedTasks := failed, summary := "tested", body := "{}", write := WriteWritten, record := "rec-" ++ key,
    version := 1, session := "s-b",
    read := { task := "b", position := 1, entry, attempt, head := commit, inputs := [{ key := "a", head := aHead }] } }

/-- `a`'s implementer's completion of entry 2 at `a2`. -/
def implReport : Report :=
  { (default : Report) with
    key := "impl-2", claim := "i", role := Implementer, task := "a", generation := 3, serving := 3, entry := 2,
    commit := "a2", summary := "fixed", body := "{\"impl\":2}", write := WriteWritten, record := "rec-impl",
    version := 1, session := "s-impl" }

/-- The engine's answer of the read of `a`'s own head `a2`. -/
def readA (s : State) : State :=
  { s with tasks := s.tasks.set 0 { (s.tasks.getD 0 default) with joinedInputs := [{ key := "head:a", head := "a2" }] } }

/-- Fact 2: the answer to `b`'s join at attempt 2 (`a` at `a1`) and the start of its test; then its close. -/
def fact2 (s : State) : State := joinFact s "jb2" [{ key := "a", head := "a1" }] 310

/-- Fact 3's acts and report: the start of `b`'s run (entry 2), its delivery, and `b`'s tester's report of `verdict` at
`hb2`, naming `failed`, its read at `a1`. -/
def fact3 (verdict : String) (failed : List String) (s : State) : State × List Effect :=
  step (runActs s [.write { s with openRuns := s.openRuns ++ [bRun 2] }, .event (NewDelivered 320 (owedOf s "b"))])
    (NewReport 330 (testerReport "b-2" 2 2 "hb2" verdict failed "a1"))

/-- Fact 4's acts and report: the start of `a`'s run (entry 2), its delivery, `a`'s implementer's report at `a2`. -/
def fact4 (s : State) : State × List Effect :=
  step (runActs s [.write { s with openRuns := s.openRuns ++ [aRun 2] }, .event (NewDelivered 400 (owedOf s "a"))])
    (NewReport 410 implReport)

/-- Fact 5: the answer to the read of `a`'s head and to `b`'s join at attempt 3 (`a` at `a2`), and the start of `b`'s
test; then its close. -/
def fact5 (s : State) : State := joinFact (readA s) "jb3" [{ key := "a", head := "a2" }] 500

/-- Fact 6's acts and report: the start of `b`'s run (entry 3), its delivery, `b`'s tester's pass of `a` at `a2`, at
`hb3`. -/
def fact6 (s : State) : State × List Effect :=
  step (runActs s [.write { s with openRuns := s.openRuns ++ [bRun 3] }, .event (NewDelivered 520 (owedOf s "b"))])
    (NewReport 530 (testerReport "b-3" 3 3 "hb3" VerdictPass [] "a2"))

/-! ## The route -/

def r1 : State := factOf r0 [.write (mergedM r0)] 300
def r2 : State := fact2 r1
def fail3 : State × List Effect := fact3 VerdictFail ["a"] r2
def r3 : State := closeFact fail3.1 340
def pass4 : State × List Effect := fact4 r3
def r4 : State := closeFact pass4.1 420
def r5 : State := fact5 r4
def pass6 : State × List Effect := fact6 r5
def r6 : State := closeFact pass6.1 540

/-- The fail of `a` at `a1` that fact 3 keeps: `b`'s rerun, entry 2, join attempt 2, read at `hb2`. -/
def bFail : Attestation :=
  { task := "a", attester := "b", position := 1, entry := 2, attempt := 2, sourceHead := "a1", readHead := "hb2",
    verdict := VerdictFail, report := "rec-b-2" }

/-- **The rerun after the merge returns `a`.** Fact 1's merge puts `m` on main; its close's rerun takes the done tester
`b` (`rerunsDone`), whose join is asked (attempt 2), and leaves `m` waiting for attestation (its join needs `b`).
Fact 3's fail of `a` by `b`'s rerun at `a1` is kept, `a` is returned to its implementation (running, its count of returns
raised, its implementer's start owed), and `b` waits for attestation; `m` still waits. -/
theorem rerun_returns_input :
    onMain ((mergedM r0).tasks.getD 2 default) = true ∧
      rerunsDone (mergedM r0) ((mergedM r0).tasks.getD 1 default) = true ∧
      (r1.tasks.getD 1 default).wait = WaitJoin ∧ (r1.tasks.getD 1 default).joinAttempt = 2 ∧
      (r1.tasks.getD 2 default).wait = WaitAttestation ∧
      fail3.1.evidence = [bFail, mPass] ∧
      (fail3.1.tasks.getD 0 default).state = TaskRunning ∧ (fail3.1.tasks.getD 0 default).pass = 1 ∧
      fail3.2.any (fun e => e.kind == EffectOweTask && e.owe.task == "a") = true ∧
      (fail3.1.tasks.getD 1 default).wait = WaitAttestation ∧ (r3.tasks.getD 2 default).wait = WaitAttestation := by
  decide +kernel

/-- **The route ends with `m` merged and `a@a2` on no merged head.** Fact 4 passes `a` at `a2` and rejoins `b` (attempt
3); fact 6's pass of `a` at `a2` by `b` lets `m`, on main, move on and take #12. At the end `m` is verifying, on main,
its join as fact 1 found it (`a` at `a1`, `b` at `hb`, attempt 1); `a` passed at `a2`, its own head read, not on main;
`b` passed at `hb3`; the close is a fixpoint of the workflow core; and the close's fact read off the state is `a@a2` and
`b@hb3`. -/
theorem rerun_ends_unmerged :
    (r4.tasks.getD 0 default).state = TaskPassed ∧ (r4.tasks.getD 0 default).passedHead = "a2" ∧
      (r4.tasks.getD 1 default).wait = WaitJoin ∧ (r4.tasks.getD 1 default).joinAttempt = 3 ∧
      pass6.2.any (fun e => e.kind == EffectTakeMerge && e.merge.number == 12 && e.step.task == "m") = true ∧
      (r6.tasks.getD 2 default).state = TaskVerifying ∧ onMain (r6.tasks.getD 2 default) = true ∧
      (r6.tasks.getD 2 default).joinedInputs = mTask.joinedInputs ∧ (r6.tasks.getD 2 default).joinAttempt = 1 ∧
      (r6.tasks.getD 0 default).state = TaskPassed ∧ (r6.tasks.getD 0 default).passedHead = "a2" ∧
      ownHeadCovered (r6.tasks.getD 0 default) = true ∧ onMain (r6.tasks.getD 0 default) = false ∧
      (r6.tasks.getD 1 default).state = TaskPassed ∧ (r6.tasks.getD 1 default).passedHead = "hb3" ∧
      closeFact r6 600 = r6 ∧ unmergedHeads r6 = [("a", "a2"), ("b", "hb3")] := by
  decide +kernel

/-! ## The controls -/

/-- `r0` with `b`'s join and evidence current at `a1`: no rerun is due. -/
def r0cur : State :=
  { r0 with
    tasks := [aTask, { bTask with joinedInputs := [{ key := "a", head := "a1" }] }, mTask],
    evidence := [{ bOld with sourceHead := "a1" }, mPass] }

def c1 : State := factOf r0cur [.write (mergedM r0cur)] 300

/-- **Without the rerun the close's fact is empty**: with `b`'s evidence a pass at `a1`, fact 1's close makes `a` and
`b` done and `m` takes its merge; `m`'s join holds both passed heads. -/
theorem control_no_rerun :
    ownEvidenceStale (mergedM r0cur) ((mergedM r0cur).tasks.getD 1 default) = false ∧
      (c1.tasks.getD 0 default).state = TaskDone ∧ (c1.tasks.getD 1 default).state = TaskDone ∧
      (c1.tasks.getD 2 default).state = TaskVerifying ∧ unmergedHeads c1 = [] := by
  decide +kernel

def pass3 : State × List Effect := fact3 VerdictPass [] r2
def c2 : State := closeFact pass3.1 340

/-- **Where the rerun passes, `a`'s head stays merged**: `b`'s rerun passes `a` at `a1` at fact 3; `a` is done at `a1`,
which `m`'s join holds, and `m` takes its merge; the close's fact is `b`'s new head alone. -/
theorem control_rerun_passes :
    pass3.2.any (fun e => e.kind == EffectTakeMerge && e.merge.number == 12 && e.step.task == "m") = true ∧
      (c2.tasks.getD 0 default).state = TaskDone ∧ (c2.tasks.getD 0 default).passedHead = "a1" ∧
      (c2.tasks.getD 2 default).state = TaskVerifying ∧ unmergedHeads c2 = [("b", "hb2")] := by
  decide +kernel

def n1 : State := factOf r0 [] 300
def n3 : State := closeFact (fact3 VerdictFail ["a"] (fact2 n1)).1 340
def n4 : State := closeFact (fact4 n3).1 420
def pass6Open : State × List Effect := fact6 (fact5 n4)
def n6 : State := closeFact pass6Open.1 540

/-- **Without the merge `m` takes `a2`**: the same six facts with #12 open. The first close reruns `b` as fact 1's does
(its join asked, attempt 2); after fact 6 `m` is rejoined (attempt 2, its join asked), running, and takes no merge: its
next join takes `a` at `a2`. -/
theorem control_no_merge :
    (n1.tasks.getD 1 default).wait = WaitJoin ∧ (n1.tasks.getD 1 default).joinAttempt = 2 ∧
      (n6.tasks.getD 2 default).state = TaskRunning ∧ (n6.tasks.getD 2 default).wait = WaitJoin ∧
      (n6.tasks.getD 2 default).joinAttempt = 2 ∧
      pass6Open.2.any (fun e => e.kind == EffectJoin && e.join.task == "m") = true ∧
      pass6Open.2.any (fun e => e.kind == EffectTakeMerge) = false := by
  decide +kernel

/--
info: 'Workflow.Witnesses.RerunUnmerged.rerun_returns_input' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms rerun_returns_input
/--
info: 'Workflow.Witnesses.RerunUnmerged.rerun_ends_unmerged' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms rerun_ends_unmerged
/--
info: 'Workflow.Witnesses.RerunUnmerged.control_no_rerun' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms control_no_rerun
/--
info: 'Workflow.Witnesses.RerunUnmerged.control_rerun_passes' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms control_rerun_passes
/--
info: 'Workflow.Witnesses.RerunUnmerged.control_no_merge' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms control_no_merge

end Workflow.Witnesses.RerunUnmerged
