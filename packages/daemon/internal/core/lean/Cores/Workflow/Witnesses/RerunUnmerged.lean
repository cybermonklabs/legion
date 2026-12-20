import Cores.Workflow.Witnesses.MainGateRoute

/-!
# A rerun after an on-main merge returns an input: the copy now refuses its new head (INFRA-6532, SE-LIM's second shape)

LEGION's `mainGate` rule (2026-12-18 15:49Z, INFRA-3570) had two halves. The copy's gate let a task on main through
whatever the other tasks; LEGION's ruling (B) of 2026-12-19 21:37:45Z superseded that half with Go's gate as it is
(`MainGate.mergeAttested_on_main`: on main the gate opens where every other task is done or stands as on main). The
close is never made over a task's passed head that no merged head holds, and the next change carries that head
(`Close.Unmerged` on `infra-6532/close-unmerged-head`). This
module was written (b72451e3, 2026-12-18 19:35Z) as the workflow half of the second shape: a settle's rerun of an
attester, after a person merged the merge task's own pull request, fails an input, which is returned and passes at a new
head that the merged head does not hold. The facts run on the copy's own `step` as `Witnesses/MainGateRoute.lean` runs
them (a fact's acts, then its close: `Settle`, then `AgentAvailable` at the issue's generation), and the close's fact is
read off the end state by that module's `unmergedHeads`.

The copy changed under the route by rules already decided (restated 2026-12-19, Main's ruling (A)): the returned
input's new completion is refused while the issue's pull request is merged at another head (rule 14c's settled pull
request, LEGION 2026-12-18 09:36Z and 15:40Z: `fact4_refused`), and the waiting rejoin takes an attester on main too
(LEGION 2026-12-19 02:28:59Z). So the route no longer reaches an unmerged head: it ends at fact 4's refusal with the
close's fact empty. Each restated theorem has its old statement's kernel counterexample beside it (`_old_false`).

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
4. `a`'s implementer completes at `a2`: refused (`HANDOFF_NO_PULL_REQUEST`), since #12 is merged at `hm`, not at `a2`;
   `a` stays running at `a1` and nothing is recorded.
5. The engine answers a read of `a`'s head (`a2`) and `b`'s join (`a` at `a2`, `jb3`), and starts `b`'s test.
6. `b`'s tester passes `a` at `a2`, at `hb3`: refused (`ATTESTATION_INPUT_RUNNING`), since `a` runs. `m` takes no
   merge.

- `rerun_returns_input`: facts 1-3, the done tester's rerun after the merge and its fail returning `a`.
- `fact4_refused`: fact 4's completion is refused by rule 14c's settled pull request, and nothing is recorded.
- `rerun_ends_unmerged` (restated): the route ends with `a` running at `a1`, `m` waiting for attestation on main with
  its join as fact 1 found it, the close a fixpoint of the workflow core, and the close's fact empty.
  `rerun_ends_unmerged_old_false`: the old end (`m` merged, `a@a2` and `b@hb3` unmerged) is not the copy's.
- The controls. `control_no_rerun`: with `b`'s join and evidence current at `a1`, fact 1's close makes `a` and `b` done
  and `m` takes its merge, and the close's fact is empty. `control_rerun_passes` (restated): where `b`'s rerun passes
  `a` at `a1` instead, `a` is done at `a1`, and `m`, on main, is rejoined (the waiting rejoin on main) and takes no
  merge; the close's fact is `b`'s new head, which `m`'s next join takes. `control_rerun_passes_old_false`: the old
  control (`m` takes its merge at fact 3) is not the copy's. `control_no_merge`: the same six facts with #12 open: after
  fact 6 `m` is rejoined and takes no merge, so its next join takes `a` at `a2`.
- `unmerged_after_second_pull_route` (restated to ruling (B)): a route the copy allows to an unmerged head after the
  on-main merge. With `b` passed (not done) and stale, fact 1's close rejoins `b`, which keeps `m`'s gate shut, so `m`
  never verifies on the route; `b`'s rerun fails `a`; a second own pull request #13 of `a` opens at `a2`, so `a`'s
  completion there passes; fact 6's close rejoins `m` (its join stale), and the close's fact is `a@a2`, `b@hb3`.
  `unmerged_after_second_pull_route_old_false`: the statement under the exception (`m` verifying from fact 1's close)
  is not the copy's. The route needs that second own pull request, which the copy's `pullRequestEvent` takes; whether
  Go opens one there is a Go question.

`r0` is a state, not the end of a route: any settle reruns its stale tester, merge or not (`control_no_merge`'s first
close rejoins `b` as fact 1's does). The route puts the person's merge before that settle, which is the shape.

The close half is `Close.Unmerged` at `infra-6532/close-unmerged-head` d9c54162, which this tree does not hold: there
`Close.Rules.Facts.unmerged` is the loader's input, which no Go fills yet (at d9c54162 `record.CloseFacts` has no such
field, `record/close_wait.go:25-75`, and `leancopy.PutFacts` ends at `Told`, `record/leancopy/codec.go:449-467`).
-/

namespace Workflow.Witnesses.RerunUnmerged

open Workflow
open Workflow.Witnesses.MainGateRoute (Act runActs closeFact factOf implStep reviewStep mergeStep unmergedHeads)

/-! ## The fixture -/

def testStep : LineStep := { (default : LineStep) with phase := Testing, role := Tester, claim := "q", attests := true }

/-- `a`: implements, passed at `a1`, the read of its own head standing: it covers `a1` and compared what `a` needs now,
nothing (`readComparedKnown`, the digest `read:a` of main's #9982 that `readStands` reads, `Attest.lean:813-814`). -/
def aTask : Task :=
  { (default : Task) with
    id := "a", line := [implStep], «at» := 1, state := TaskPassed, passedHead := "a1", joinedHead := "a1",
    joinedInputs := [{ key := "head:a", head := "a1" }], readComparedKnown := true }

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

/-- The engine's answer of the read of `a`'s own head `a2` (`EngineWrite.readAnswer`, `Fact.lean:592-598`): the answer
over `a`'s joined inputs, and the digest of what the read compared (`readCompared`, `readComparedKnown`). -/
def readA (s : State) : State :=
  { s with tasks := s.tasks.set 0 { (s.tasks.getD 0 default) with
      joinedInputs := [{ key := "head:a", head := "a2" }],
      readCompared := (readInputs s (s.tasks.getD 0 default)).1, readComparedKnown := true } }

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

/-- **Fact 4 is refused** (copy change by already-decided rules: fact 4's refusal). After fact 1 the issue's pull
request #12 is merged at `hm`, so `a`'s implementer's completion at `a2` is a completion on a pull request that can
change no more and does not hold its commit (`implementsOnSettledPullRequest`, `Attest.lean:465-468`, refused at
`:490-491`; rule 14c's code, `AttestRules.lean:115-116`): LEGION's rulings of 2026-12-18 09:36Z and 15:40Z on its
progress decision of 2026-12-17 23:07Z (merged at another head than the commit, 15:40Z;
`HeldCompletion.settled_refused_rule`). The answer is that one refusal, `a` stays running at its implementation with
its passed head `a1`, and nothing is recorded: the rows and the evidence are fact 3's. -/
theorem fact4_refused :
    r3.pullRequest.state = PullRequestMerged ∧ r3.pullRequest.head = "hm" ∧
      implementsOnSettledPullRequest r3 (r3.tasks.getD 0 default) implReport = true ∧
      (pass4.2.map fun f => (f.kind, f.refuse.code)) = [(EffectRefuse, "HANDOFF_NO_PULL_REQUEST")] ∧
      (pass4.1.tasks.getD 0 default).state = TaskRunning ∧ (pass4.1.tasks.getD 0 default).passedHead = "a1" ∧
      pass4.1.rows = r3.rows ∧ pass4.1.evidence = r3.evidence := by
  decide +kernel

/-- **The route ends at fact 4's refusal, on no unmerged head** (restated; copy change by already-decided rules: fact
4's refusal, `fact4_refused`; the old statement is `rerun_ends_unmerged_old_false`). `a` is never passed at `a2`: after
fact 4 it runs at its implementation at `a1`, `b` waits for attestation (attempt 2) and `m`, on main, waits for
attestation. Fact 6's pass by `b` is refused (`ATTESTATION_INPUT_RUNNING`: `a` runs) and takes no merge. At the end `m`
waits for attestation, on main, its join as fact 1 found it (`a` at `a1`, `b` at `hb`, attempt 1); `a` runs at `a1`, not
on main; `b` runs at its rerun's join `jb3`; the close is a fixpoint of the workflow core; and the close's fact read off
the state is empty. The person's merge left no head unmerged on this route: a new implementation after it is refused
until an own pull request of the issue is open again. -/
theorem rerun_ends_unmerged :
    (r4.tasks.getD 0 default).state = TaskRunning ∧ (r4.tasks.getD 0 default).passedHead = "a1" ∧
      (r4.tasks.getD 1 default).wait = WaitAttestation ∧ (r4.tasks.getD 1 default).joinAttempt = 2 ∧
      (pass6.2.map fun f => (f.kind, f.refuse.code)) = [(EffectRefuse, "ATTESTATION_INPUT_RUNNING")] ∧
      pass6.2.any (fun e => e.kind == EffectTakeMerge) = false ∧
      (r6.tasks.getD 2 default).state = TaskRunning ∧ (r6.tasks.getD 2 default).wait = WaitAttestation ∧
      onMain (r6.tasks.getD 2 default) = true ∧
      (r6.tasks.getD 2 default).joinedInputs = mTask.joinedInputs ∧ (r6.tasks.getD 2 default).joinAttempt = 1 ∧
      (r6.tasks.getD 0 default).state = TaskRunning ∧ (r6.tasks.getD 0 default).passedHead = "a1" ∧
      onMain (r6.tasks.getD 0 default) = false ∧
      (r6.tasks.getD 1 default).state = TaskRunning ∧ (r6.tasks.getD 1 default).joinedHead = "jb3" ∧
      closeFact r6 600 = r6 ∧ unmergedHeads r6 = [] := by
  decide +kernel

/-- **The old `rerun_ends_unmerged` is false on the copy** (copy change by already-decided rules: fact 4's refusal):
the route it stated, `m` merged and `a@a2`, `b@hb3` on no merged head, is not the copy's; `a` is not passed after fact
4 (`fact4_refused`). -/
theorem rerun_ends_unmerged_old_false :
    ¬ ((r4.tasks.getD 0 default).state = TaskPassed ∧ (r4.tasks.getD 0 default).passedHead = "a2" ∧
      (r4.tasks.getD 1 default).wait = WaitJoin ∧ (r4.tasks.getD 1 default).joinAttempt = 3 ∧
      pass6.2.any (fun e => e.kind == EffectTakeMerge && e.merge.number == 12 && e.step.task == "m") = true ∧
      (r6.tasks.getD 2 default).state = TaskVerifying ∧ onMain (r6.tasks.getD 2 default) = true ∧
      (r6.tasks.getD 2 default).joinedInputs = mTask.joinedInputs ∧ (r6.tasks.getD 2 default).joinAttempt = 1 ∧
      (r6.tasks.getD 0 default).state = TaskPassed ∧ (r6.tasks.getD 0 default).passedHead = "a2" ∧
      ownHeadCovered (r6.tasks.getD 0 default) = true ∧ onMain (r6.tasks.getD 0 default) = false ∧
      (r6.tasks.getD 1 default).state = TaskPassed ∧ (r6.tasks.getD 1 default).passedHead = "hb3" ∧
      closeFact r6 600 = r6 ∧ unmergedHeads r6 = [("a", "a2"), ("b", "hb3")]) := by
  intro h
  exact absurd h.1 (by decide +kernel)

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

/-- **Where the rerun passes, `m` is rejoined on main** (restated; copy change by already-decided rules: the waiting
rejoin on main, LEGION 2026-12-19 02:28:59Z, which takes an attester that implements nothing whether or not its work is
on main, `Step.lean`'s `settlePass`; the old statement is `control_rerun_passes_old_false`). `b`'s rerun passes `a` at
`a1` at fact 3; `a` is done at `a1`, which `m`'s join holds; `m`, on main, waiting for attestation with its join not
current (`b` passed again at `hb2`), is rejoined: running, its join asked (attempt 2), and it takes no merge. The
close's fact is `b`'s new head, which `m`'s next join takes. -/
theorem control_rerun_passes :
    pass3.2.any (fun e => e.kind == EffectTakeMerge) = false ∧
      pass3.2.any (fun e => e.kind == EffectJoin && e.join.task == "m") = true ∧
      (c2.tasks.getD 0 default).state = TaskDone ∧ (c2.tasks.getD 0 default).passedHead = "a1" ∧
      (c2.tasks.getD 2 default).state = TaskRunning ∧ (c2.tasks.getD 2 default).wait = WaitJoin ∧
      (c2.tasks.getD 2 default).joinAttempt = 2 ∧ onMain (c2.tasks.getD 2 default) = true ∧
      unmergedHeads c2 = [("b", "hb2")] := by
  decide +kernel

/-- **The old `control_rerun_passes` is false on the copy** (copy change by already-decided rules: the waiting rejoin on
main, LEGION 2026-12-19 02:28:59Z): `m` takes no merge at fact 3. -/
theorem control_rerun_passes_old_false :
    ¬ (pass3.2.any (fun e => e.kind == EffectTakeMerge && e.merge.number == 12 && e.step.task == "m") = true ∧
      (c2.tasks.getD 0 default).state = TaskDone ∧ (c2.tasks.getD 0 default).passedHead = "a1" ∧
      (c2.tasks.getD 2 default).state = TaskVerifying ∧ unmergedHeads c2 = [("b", "hb2")]) := by
  intro h
  exact absurd h.1 (by decide +kernel)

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

/-! ## A route the copy allows to an unmerged head: a second own pull request after the merged one -/

/-- `r0` with `b` passed (not done), its evidence still stale at `a0`. -/
def q0 : State := { r0 with tasks := [aTask, { bTask with state := TaskPassed }, mTask] }

def q1 : State := factOf q0 [.write (mergedM q0)] 300
def q2 : State := fact2 q1
def qfail : State × List Effect := fact3 VerdictFail ["a"] q2
def q3 : State := closeFact qfail.1 340

/-- A new own pull request of `a`, #13, open at `a2`. -/
def prA : PullRequest :=
  { (default : PullRequest) with state := PullRequestOpen, head := "a2", repo := "o/r", number := 13, task := "a" }

/-- The event of `a`'s new own pull request #13 (GitHub's `pull_request` webhook, the copy's `pullRequestEvent`). -/
def q3p : State := (step q3 (NewPullRequest 350 { task := "a", pullRequest := prA, own := true, tells := true })).1
def qpass4 : State × List Effect := fact4 q3p
def q4 : State := closeFact qpass4.1 420
def q5 : State := fact5 q4
def qpass6 : State × List Effect := fact6 q5
def q6 : State := closeFact qpass6.1 540

/-- **The second-pull route under Go's gate** (restated to LEGION's ruling (B) of 2026-12-19 21:37:45Z; t-g1-mg's
`second_pull_route` on `infra-6532/g1-mg` 765abbb5). From `r0` with `b` passed (not done) and its evidence stale: fact
1's close rejoins `b` (the stale-evidence rejoin of a passed attester, `Step.lean:505-508`, which the rerun's guard (a)
does not bound), and `b`, running, keeps the gate of `m`, on main, shut: `m` waits for attestation at its review and no
fact of the route moves it to verifying. Facts 2-3: `b`'s rerun fails `a`, which returns to its implementation. A new
own pull request #13 of `a` opens at `a2` (the copy's `pullRequestEvent` puts it in place of the issue's merged pull
request, `Step.lean:631-635`); `a`'s completion at `a2` is no longer refused and passes `a` at `a2`; facts 5-6 pass `b`
at `hb3`, and the close rejoins `m`, its join holding `a` at `a1` and `b` at `hb` (the waiting rejoin on main, LEGION
2026-12-19 02:28:59Z): it waits for its join. The close is a fixpoint of the workflow core and its fact is `a@a2`,
`b@hb3`, which `m`'s next join takes. The route needs a second own pull request after the issue's merged one: the
copy's `pullRequestEvent` takes any own event; whether Go opens one there is a Go question. -/
theorem unmerged_after_second_pull_route :
    [q1, q2, q3, q3p, q4, q5, q6].all (fun s => (s.tasks.getD 2 default).state != TaskVerifying) = true ∧
      (q1.tasks.getD 2 default).wait = WaitAttestation ∧ (q1.tasks.getD 1 default).wait = WaitJoin ∧
      (q3.tasks.getD 0 default).state = TaskRunning ∧ q3.pullRequest.state = PullRequestMerged ∧
      q3p.pullRequest.state = PullRequestOpen ∧ q3p.pullRequest.head = "a2" ∧
      (q4.tasks.getD 0 default).state = TaskPassed ∧ (q4.tasks.getD 0 default).passedHead = "a2" ∧
      (q6.tasks.getD 2 default).state = TaskRunning ∧ (q6.tasks.getD 2 default).wait = WaitJoin ∧
      onMain (q6.tasks.getD 2 default) = true ∧ (q6.tasks.getD 2 default).joinedInputs = mTask.joinedInputs ∧
      (q6.tasks.getD 1 default).state = TaskPassed ∧ (q6.tasks.getD 1 default).passedHead = "hb3" ∧
      closeFact q6 600 = q6 ∧ unmergedHeads q6 = [("a", "a2"), ("b", "hb3")] := by
  decide +kernel

/-- **The route's statement under the exception of 2026-12-18 15:49Z is false** (kind: restated to LEGION ruling (B)
2026-12-19 21:37:45Z): fact 1's close no longer moves `m`, on main, through its gate to verifying while `b` runs. -/
theorem unmerged_after_second_pull_route_old_false :
    ¬ ((q1.tasks.getD 2 default).state = TaskVerifying ∧ (q1.tasks.getD 1 default).wait = WaitJoin ∧
      (q3.tasks.getD 0 default).state = TaskRunning ∧ q3.pullRequest.state = PullRequestMerged ∧
      q3p.pullRequest.state = PullRequestOpen ∧ q3p.pullRequest.head = "a2" ∧
      (q4.tasks.getD 0 default).state = TaskPassed ∧ (q4.tasks.getD 0 default).passedHead = "a2" ∧
      (q6.tasks.getD 2 default).state = TaskVerifying ∧ onMain (q6.tasks.getD 2 default) = true ∧
      (q6.tasks.getD 2 default).joinedInputs = mTask.joinedInputs ∧
      (q6.tasks.getD 1 default).state = TaskPassed ∧ (q6.tasks.getD 1 default).passedHead = "hb3" ∧
      closeFact q6 600 = q6 ∧ unmergedHeads q6 = [("a", "a2"), ("b", "hb3")]) := by
  intro h
  exact absurd h.1 (by decide +kernel)

/--
info: 'Workflow.Witnesses.RerunUnmerged.rerun_returns_input' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms rerun_returns_input
/--
info: 'Workflow.Witnesses.RerunUnmerged.rerun_ends_unmerged' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms rerun_ends_unmerged
/--
info: 'Workflow.Witnesses.RerunUnmerged.fact4_refused' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms fact4_refused
/--
info: 'Workflow.Witnesses.RerunUnmerged.rerun_ends_unmerged_old_false' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms rerun_ends_unmerged_old_false
/--
info: 'Workflow.Witnesses.RerunUnmerged.control_no_rerun' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms control_no_rerun
/--
info: 'Workflow.Witnesses.RerunUnmerged.control_rerun_passes' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms control_rerun_passes
/--
info: 'Workflow.Witnesses.RerunUnmerged.control_rerun_passes_old_false' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms control_rerun_passes_old_false
/--
info: 'Workflow.Witnesses.RerunUnmerged.control_no_merge' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms control_no_merge
/--
info: 'Workflow.Witnesses.RerunUnmerged.unmerged_after_second_pull_route' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms unmerged_after_second_pull_route
/--
info: 'Workflow.Witnesses.RerunUnmerged.unmerged_after_second_pull_route_old_false' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms unmerged_after_second_pull_route_old_false

end Workflow.Witnesses.RerunUnmerged
