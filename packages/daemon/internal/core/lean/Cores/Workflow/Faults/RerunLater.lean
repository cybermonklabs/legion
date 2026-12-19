import Cores.Workflow.Faults.RerunGuard

/-!
# RerunLater: the rerun of a done attester in a later pass of the same settle

The bound (`SettleFixpoint.settle_bound`, one pass more than the tasks) covers the case where a later pass's rerun takes
a task an earlier pass of the same settle made rerunnable. Within a settle no pass returns an input or changes a passed
head or the evidence (the moves pass a task waiting for its attestation without writing its head, `passAttested`), so a
task's stale reading does not change; what can change is its join's readiness: an earlier pass moves a need of the
tester on to passed. This witness runs that case on the copy:

- `a` implements and passed at `h1`; `c`, which needs `a` and attests it, implements nothing and waits for its
  attestation at its last step with its work standing (its row a pass, its join current, its evidence a pass of `a` at
  `h1`, and its passed head `hc` from its earlier pass, which a rejoin keeps);
- `k`, done, needs `c` (and reads `a` through it); its evidence for `a` is at `h0`, so it is stale, but its join is not
  ready while `c` runs.

Pass 1's rerun takes nothing; pass 1's `settlePass` moves `c` on to passed (a move: it counts against the bound); pass
2's rerun takes `k` (`later_pass`); `k` then runs and waits for its join, and pass 3 changes nothing (`rerun_once`). The
settle is the third pass's input, within one more than the three tasks.

**A named limit of (b).** (b) holds per pass (`StaleEvidence.gate_shut_on_rerun`), not per settle: LEGION decided at
2026-12-18 16:28Z to keep it so. `gate_before_later_rerun` is the witness: with `a` and `c` on main by their own pull
requests, a merge `m` that reads `k` waits at its gate; pass 1 opens the gate and moves `m` on before pass 2's rerun
takes `k`. The limit sends no work back where `m`'s gate opens with every other task done or on main, as here: every
input with stale evidence stands on main and is not revocable (`StaleInputOnMain.stale_input_on_main`,
`stale_input_not_revocable`), and the issue cannot close while `k`'s rerun runs (the engine's standing, cited in
`StaleInputOnMain`). A gate of a task on main opens whatever the other tasks (LEGION 2026-12-18 15:49Z, `mainGate`),
and (b) reads the gate of a task off main.
-/

namespace Workflow.Faults.RerunLater

open Workflow Workflow.SettleAttest Workflow.Faults.StaleEvidenceStalls Workflow.Faults.FinishedAttesterUncovered
open Workflow.Faults.RerunGuard

def cStep : LineStep := { (default : LineStep) with phase := Testing, role := Tester, claim := "c", attests := true }

def laterState : State :=
  { (default : State) with
    attests := true, runningAgentsKnown := true, movedAt := 100,
    tasks := [
      { (default : Task) with
        id := "a", line := [implStep], «at» := 1, state := TaskPassed, passedHead := "h1", joinedHead := "h1",
        joinedInputs := [{ key := "head:a", head := "h1" }] },
      { (default : Task) with
        id := "c", line := [cStep], «at» := 1, state := TaskRunning, wait := WaitAttestation, needs := ["a"],
        passedHead := "hc", joinedHead := "hc", joinedInputs := [{ key := "a", head := "h1" }] },
      { (default : Task) with
        id := "k", line := [testStep], «at» := 1, state := TaskDone, needs := ["c"], passedHead := "hk",
        joinedHead := "hk", joinedInputs := [{ key := "a", head := "h0" }, { key := "c", head := "" }] }],
    rows := [{ (default : Row) with
      task := "c", place := 1, role := Tester, claim := "c", commit := "hc", completed := 200, verdict := VerdictPass,
      record := "rec-c", version := 1 }],
    evidence := [
      { (default : Attestation) with
        task := "a", attester := "c", position := 1, sourceHead := "h1", readHead := "hc", verdict := VerdictPass },
      { (default : Attestation) with
        task := "a", attester := "k", position := 1, sourceHead := "h0", readHead := "hk", verdict := VerdictPass }] }

def p0 : Stepping := at300 laterState
def p1 : Stepping := settlePassDone p0
def p2 : Stepping := settlePassDone p1

/-- **A later pass reruns a done tester.** Pass 1's rerun takes nothing (`k`'s join waits on `c`), and pass 1 moves `c`
on to passed; pass 2's rerun takes `k`. -/
theorem later_pass :
    (laterState.tasks.map (·.id)).Nodup ∧
      (∀ u ∈ laterState.tasks, rerunsDone laterState u = false) ∧
      (p1.s.tasks.getD 1 default).state = TaskPassed ∧ (p1.s.tasks.getD 2 default).state = TaskDone ∧
      rerunsDone p1.s (p1.s.tasks.getD 2 default) = true ∧
      p2.s.tasks.getD 2 default = Rejoined (p1.s.tasks.getD 2 default) ∧
      (p2.effects.map (·.kind)).contains EffectJoin = true := by
  decide +kernel

/-- **Once.** The rerun task runs and waits for its join, and the next pass changes nothing: the settle stops there,
three passes for three tasks, and is the copy's. -/
theorem rerun_once :
    (settlePassDone p2).s.tasks = p2.s.tasks ∧ (settlePassDone p2).effects.length = p2.effects.length ∧
      (settleAttestations p0).s.tasks = p2.s.tasks ∧ (settleAttestations p0).effects = p2.effects ∧
      (p2.s.tasks.getD 2 default).state = TaskRunning ∧ (p2.s.tasks.getD 2 default).wait = WaitJoin := by
  decide +kernel

/-! ## The gate before a later rerun: what (b) does not cover -/

/-- A test step that attests nothing. -/
def plainTest' : LineStep := { (default : LineStep) with phase := Testing, role := Tester, claim := "t" }

/-- `laterState` with `a` and `c` on main by their own pull requests, and a merge `m` after `c`, at its gate with its join
current and the head `c`'s attestation was read at in its read, which compared the inputs `m` needs (main's `read:m`
digest, #9982). -/
def gateLater : State :=
  { laterState with
    tasks := [
      { (laterState.tasks.getD 0 default) with pullState := PullRequestMerged, pullHead := "h1" },
      { (laterState.tasks.getD 1 default) with pullState := PullRequestMerged, pullHead := "hc" },
      { (default : Task) with
        id := "m", line := [plainTest', mergeStep], «at» := 1, state := TaskRunning, wait := WaitAttestation,
        needs := ["k"], joinedHead := "hm",
        joinedInputs := [{ key := "a", head := "h1" }, { key := "attestation:a:c:1", head := "hc" },
          { key := "head:m", head := "hm" }, { key := "k", head := "hk" }],
        readCompared := [{ key := "a", head := "h1" }, { key := "attestation:a:c:1", head := "hc" },
          { key := "k", head := "hk" }], readComparedKnown := true },
      laterState.tasks.getD 2 default],
    rows := laterState.rows ++ [{ (default : Row) with
      task := "m", place := 1, role := Tester, claim := "t", commit := "hm", completed := 200, verdict := VerdictPass,
      record := "rec-m", version := 1 }] }

def g0 : Stepping := at300 gateLater
def g1 : Stepping := settlePassDone g0

/-- **Within one settle the gate can open on a tester a later pass reruns.** `k`'s own evidence is stale from the start,
but its join waits on `c`. Pass 1's rerun takes nothing; pass 1 moves `c` on to passed (on main by its own pull
request, so it stands as done for the gate) and then reads `m`'s gate: every other task is done or stands on main,
`k` included, so `m` moves on to its merge. Pass 2's rerun takes `k`. LEGION's (b) holds pass by pass
(`StaleEvidence.gate_shut_on_rerun`); this is the case it leaves to the settle. -/
theorem gate_before_later_rerun :
    (gateLater.tasks.map (·.id)).Nodup ∧ (∀ u ∈ gateLater.tasks, rerunsDone gateLater u = false) ∧
      ownEvidenceStale gateLater (gateLater.tasks.getD 3 default) = true ∧
      (g1.s.tasks.getD 2 default).«at» = 2 ∧ (g1.s.tasks.getD 2 default).wait = "" ∧
      (g1.s.tasks.getD 3 default).state = TaskDone ∧ rerunsDone g1.s (g1.s.tasks.getD 3 default) = true ∧
      (settleAttestations g0).s.tasks.getD 3 default = Rejoined (gateLater.tasks.getD 3 default) ∧
      ((settleAttestations g0).s.tasks.getD 2 default).«at» = 2 := by
  decide +kernel

/--
info: 'Workflow.Faults.RerunLater.gate_before_later_rerun' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms gate_before_later_rerun

/-- info: 'Workflow.Faults.RerunLater.later_pass' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms later_pass
/-- info: 'Workflow.Faults.RerunLater.rerun_once' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms rerun_once

end Workflow.Faults.RerunLater
