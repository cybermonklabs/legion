import Cores.Workflow.GateLackRules
import Cores.Workflow.Faults.StaleEvidenceStalls
import Cores.Workflow.PullHeadRules

/-!
# MergeMissingWaits: a merge task whose read lacks an attestation head waits at its gate forever

LEGION's decision of 2026-12-18 19:40Z (#10082, `GateLackRules.lean`): a read whose answer lacks an attestation head the
merge task's gate needs makes the merge task rejoin. ProgressProof reached the stall on the combined copy
(`scratch/ReachCheck/MergeMissing.lean` on `infra-6532/progress-g2` b74c59b0, `r2_stuck`, from a state that keeps the
progress invariant by two facts whose acts meet `FactActs`). Its route, replayed here on this copy's own step, as
`Faults/StaleEvidenceStalls.lean` writes facts (the fact's acts, then its close: `Settle`, then `AgentAvailable`):

- `r0` (three tasks, the plan's one sink `t`): `w` implements, done at `hw`; `v` tests `w`, then an auditor's step, done
  at `hv`, its tester's pass of `w` read at `r`; `t` is the merge task (`[testT, mergeStep]`), implements nothing, needs
  `w` and `v`, joined at `h`, its tester's run open and its report owed. `v` does not read `t`, so `t`'s gate asks
  `attestation:w:v:1` at `r`.
- Fact 1: `t`'s tester passes `w` at `h`. `t` waits for its attestation at its merge's gate; the read of `h` is due.
- Fact 2: the read's answer holds `head:t` at `h` and not `attestation:w:v:1`: Go's outbox where `r` is not an ancestor
  of `h` (`daemon/outbox_task_attestations.go:88-106` at daemon-cutover 1f57adef), and the engine's guard takes it
  (`PullHeadRules.ReadAnswerOK`, `workflow/attestation.go:531-542`; `guard_takes`).

`lackBeforePass` (`GateLackRules.lean`) is the settle's last pass before the decision, the copy at
`infra-6532/pull-moved-after-pass` 9bee5662; `settleBefore` is the settle with it. Under it fact 2's close leaves `t`
waiting at its gate, its read standing and lacking the head, and the close is a fixpoint: no next move
(`route_before`, ProgressProof's `r2_stuck`). `refutes` reads `RejoinsIn LackGateAttesterCase`
(`GateLackRules.gate_lacking_rejoins`) there. `route`: under the copy fact 2's close rejoins `t` (M5), its join asked.
`control_full`: the answer that holds `attestation:w:v:1` at `r` too, which the guard also takes, opens the gate under
both: `t` moves on to its merge, so the one input the answer omits decides the state; and `control`: at the stalled
stepping the copy's pass rejoins `t` where the plant leaves it.
-/

namespace Workflow.Faults.MergeMissingWaits

open Workflow Workflow.SettleAttest Workflow.UnreadRules Workflow.GateUnreadRules Workflow.GateLackRules Workflow.Rows
open Workflow.Faults.StaleEvidenceStalls (Act runActs closeFact factOf)

/-! ## The planted settle -/

/-- Go's `settle` (`Step.lean`) with the last pass before the decision (`lackBeforePass`). -/
def settleBefore (s : State) (at_ : Core.Time) : State × List Effect :=
  let st : Stepping := { s, effects := [], «at» := at_ }
  let st := lackBeforePass (joinCarried (releaseHeldRetro (endOverRuns (settleAttestations st) none)))
  (st.s, st.effects)

/-- The copy's `step` with the settle before the decision. -/
def stepBefore (s : State) (e : Event) : State × List Effect :=
  if e.kind == EventSettle then settleBefore s e.«at» else step s e

/-- The close of a fact under the planted settle. -/
def closeBefore (s : State) («at» : Core.Time) : State :=
  let s1 := (stepBefore s (NewSettle «at»)).1
  (stepBefore s1 (NewAgentAvailable «at» s1.generation)).1

def factBefore (s : State) (acts : List Act) («at» : Core.Time) : State := closeBefore (runActs s acts) «at»

/-! ## ProgressProof's fixture (`MergeMissing.lean:116-162`) -/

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

/-! ## Fact 1: `t`'s tester passes `w` at `t`'s joined head `h` -/

def tReport : Report :=
  { (default : Report) with
    key := "test-t2", claim := "qt", role := Tester, task := "t", generation := 3, serving := 3, entry := 2,
    commit := "h", verdict := VerdictPass, summary := "t passes", body := "{\"test\":2}", write := WriteWritten,
    record := "rec-t", version := 1, session := "s-t" }

def acts1 : List Act := [.event (NewReport 200 tReport)]
def r1 : State := factOf r0 acts1 210

/-- `t`'s pass of `w` at `hw`, read at `h`. -/
def tPassW : Attestation :=
  { (default : Attestation) with
    task := "w", attester := "t", position := 1, entry := 2, attempt := 1, sourceHead := "hw", readHead := "h",
    verdict := VerdictPass, report := "rec-t" }

/-- Fact 1, under the copy and under the plant alike: `t` passed its test at `h` and waits for its attestation at the
merge's gate; no read of `h` stands. -/
theorem fact1_route :
    factBefore r0 acts1 210 = r1 ∧
      (r1.tasks.getD 2 default).state = TaskRunning ∧ (r1.tasks.getD 2 default).wait = WaitAttestation ∧
      (r1.tasks.getD 2 default).«at» = 1 ∧ (r1.tasks.getD 2 default).passedHead = "h" ∧
      (r1.tasks.getD 2 default).joinedHead = "h" ∧ r1.evidence = [tPassW, vPassW] ∧
      ownHeadCovered (r1.tasks.getD 2 default) = false := by
  refine ⟨?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_⟩ <;> decide +kernel

/-! ## Fact 2: the read of `h` answers with `t`'s own head and no `attestation:w:v:1` -/

/-- The answer of Go's outbox where `r` is not an ancestor of `h` (`outbox_task_attestations.go:88-106` at 1f57adef):
`v@hv` and `w@hw` are already `t`'s joined inputs, so `answered` adds `head:t` alone. -/
def answer : List Input := [{ key := "head:t", head := "h" }]
/-- The engine's write of the task at `i` (ProgressProof's `Fact.withTask`, `Fact.lean:95` on `infra-6532/progress-g2`). -/
def withTask (s : State) (i : Nat) (t : Task) : State := { s with tasks := s.tasks.set i t }

/-- The engine's write of the read's answer, with the digest of the inputs the read compared (main's `read:t`,
cybermonklabs/legion#9982 at 22fa0ba1), the inputs `t` needs now (`readInputs`). -/
def readOf (s : State) : State :=
  withTask s 2 { (s.tasks.getD 2 default) with
    joinedInputs := PullHeadRules.answered (s.tasks.getD 2 default) answer,
    readCompared := (readInputs s (s.tasks.getD 2 default)).1, readComparedKnown := true }

/-- The answer that holds every head the join expects. -/
def full : List Input := [{ key := "attestation:w:v:1", head := "r" }, { key := "head:t", head := "h" }]
def readFull (s : State) : State :=
  withTask s 2 { (s.tasks.getD 2 default) with
    joinedInputs := PullHeadRules.answered (s.tasks.getD 2 default) full,
    readCompared := (readInputs s (s.tasks.getD 2 default)).1, readComparedKnown := true }

/-- The engine's guard (`workflow/attestation.go:531-542`): the join expects `attestation:w:v:1` at `r`; the guard
takes the answer without it and the answer with it. -/
theorem guard_takes :
    PullHeadRules.readExpected r1 (r1.tasks.getD 2 default) =
        [{ key := "attestation:w:v:1", head := "r" }, { key := "v", head := "hv" }, { key := "w", head := "hw" }] ∧
      PullHeadRules.ReadAnswerOK r1 2 answer ∧ PullHeadRules.ReadAnswerOK r1 2 full := by
  refine ⟨?_, ?_, ?_⟩ <;> decide +kernel

/-- Fact 2 under the plant. -/
def r2before : State := factBefore r1 [.write (readOf r1)] 300
/-- Fact 2 under the copy. -/
def r2 : State := factOf r1 [.write (readOf r1)] 300

/-- **The stall, as the plant reaches it** (ProgressProof's `r2_stuck`): `t` waits for its attestation at its merge's
gate, the read of its own head standing, its joins without `attestation:w:v:1`, so the gate fails on that head alone;
the case of the decision holds of it; and the planted close is a fixpoint. -/
theorem route_before :
    (r2before.tasks.getD 2 default).state = TaskRunning ∧ (r2before.tasks.getD 2 default).wait = WaitAttestation ∧
      (r2before.tasks.getD 2 default).«at» = 1 ∧ ownHeadCovered (r2before.tasks.getD 2 default) = true ∧
      headOf (r2before.tasks.getD 2 default).joinedInputs "attestation:w:v:1" = "" ∧
      containsAttestationHeads r2before (r2before.tasks.getD 2 default) = false ∧
      passedHeadCurrent r2before (r2before.tasks.getD 2 default) = true ∧
      joinedCurrent r2before.tasks (r2before.tasks.getD 2 default) = true ∧
      taskAttested r2before "t" = true ∧ attesterCovered r2before (r2before.tasks.getD 2 default) = true ∧
      LackGateAttesterCase r2before (r2before.tasks.getD 2 default) ∧ closeBefore r2before 400 = r2before := by
  refine ⟨?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_⟩ <;> decide +kernel

/-- **The route under the copy**: fact 2's settle rejoins `t`, its join asked at attempt 2 at its test, and its close
leaves `t` running and waiting for that join (M5). -/
theorem route :
    (step (readOf r1) (NewSettle 300)).2.any (fun e => e.kind == EffectJoin && e.join.task == "t" &&
        e.join.attempt == 2 && e.join.place == 1) = true ∧
      (r2.tasks.getD 2 default).state = TaskRunning ∧ (r2.tasks.getD 2 default).wait = WaitJoin ∧
      (r2.tasks.getD 2 default).«at» = 1 ∧ (r2.tasks.getD 2 default).joinAttempt = 2 ∧
      (r2.tasks.getD 2 default) = Rejoined ((runActs r1 [.write (readOf r1)]).tasks.getD 2 default) := by
  refine ⟨?_, ?_, ?_, ?_, ?_, ?_⟩ <;> decide +kernel

/-- **Control**: the answer that holds `attestation:w:v:1` at `r` opens the gate under the plant and the copy alike: `t`
moves on to its merge. -/
theorem control_full :
    factBefore r1 [.write (readFull r1)] 300 = factOf r1 [.write (readFull r1)] 300 ∧
      ((factOf r1 [.write (readFull r1)] 300).tasks.getD 2 default).«at» = 2 ∧
      ((factOf r1 [.write (readFull r1)] 300).tasks.getD 2 default).wait = "" ∧
      containsAttestationHeads (factOf r1 [.write (readFull r1)] 300)
        ((factOf r1 [.write (readFull r1)] 300).tasks.getD 2 default) = true := by
  refine ⟨?_, ?_, ?_, ?_⟩ <;> decide +kernel

/-! ## The planted pass, refuted -/

/-- The stepping the stalled state is. -/
def stalled : Stepping := { s := r2before, effects := [], «at» := 400 }

theorem stalled_contract : Contract stalled.s := by
  unfold Contract ImplementsAtSteps
  decide +kernel

/-- The control: at the stalled stepping `t` is in the decided case, the copy's pass rejoins it, and the plant leaves
it as it was. -/
theorem control :
    LackGateAttesterCase stalled.s (stalled.s.tasks.getD 2 default) ∧
      (returnLacking stalled).s.tasks.getD 2 default = Rejoined (stalled.s.tasks.getD 2 default) ∧
      (lackBeforePass stalled).s.tasks.getD 2 default = stalled.s.tasks.getD 2 default ∧
      Rejoined (stalled.s.tasks.getD 2 default) ≠ stalled.s.tasks.getD 2 default := by
  refine ⟨?_, ?_, ?_, ?_⟩ <;> decide +kernel

/-- `gate_lacking_rejoins` refuses the plant: at the stall `t` is in the decided case and the plant leaves it. -/
theorem refutes : ¬ RejoinsIn LackGateAttesterCase lackBeforePass := by
  intro h
  obtain ⟨hu, -, hs, hne⟩ := control
  have hr := h stalled stalled_contract 2 (by decide +kernel) hu
  rw [hs] at hr
  exact hne hr.symm

/-- info: 'Workflow.Faults.MergeMissingWaits.fact1_route' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms fact1_route
/-- info: 'Workflow.Faults.MergeMissingWaits.guard_takes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms guard_takes
/-- info: 'Workflow.Faults.MergeMissingWaits.route_before' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms route_before
/-- info: 'Workflow.Faults.MergeMissingWaits.route' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms route
/-- info: 'Workflow.Faults.MergeMissingWaits.control_full' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control_full
/-- info: 'Workflow.Faults.MergeMissingWaits.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control
/-- info: 'Workflow.Faults.MergeMissingWaits.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes

end Workflow.Faults.MergeMissingWaits
