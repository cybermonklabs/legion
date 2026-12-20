import Cores.Workflow.Witnesses.WindowFull

/-!
# The rerun-later window, planted (INFRA-6532)

820d84dc's `Witnesses/RerunLaterWindow.lean` ran this route over `GateFixes.stepB`: the copy of that commit, with Go's
gate. Over today's copy that step is two plants (`Witnesses/WindowFullPlant.lean`), each a copy of `step` that differs
from it in one function (`stepP_copy`):

* Plant G (`oldGate`): the merge's gate holds for another task only where it is not finished (`!inputDone`), so a done
  attester whose own evidence is stale does not hold it (today: `gateInputBlocked`).
* Plant R (`oldRejoin`): the rejoin of an attester runs while a task verifies (today: no rejoin while one does).

`stepOld` carries both; the route is the facts of `Witnesses/WindowFull.lean`, as 820d84dc ran them.

* `window_opens`: Plant G lets `m` through its gate in the pass that finishes `c`, while `k` is done and stale; the next
  pass reruns `k`.
* `input_returns`: `k`'s rerun fails `b`, off main; `b` runs again; `m` stays at its merge.
* `merge_taken_while_input_runs`: GitHub merges #12 and the engine takes `m`'s merge (the writes and their guards are
  `w3_merge_written`, `w3_merge_taken`); `b` still runs.
* `rejoined_while_verifying`: `b` passes at `b2`; Plant R rejoins `k`, whose row failed, though `m` verifies.
* `window_stall`: `k`'s join is answered (`w6_join_admitted`, its premise the rejoin's wait), `k` passes `b` at `b2`;
  `m` verifies with its evidence of `b` at `b1` (`FinishedAttesterUncovered`); the open tasks `b` and `k` have no next
  move, and the close leaves the state as it is.

Which plant the stall needs:

* Plant G alone (`stepOldGate`) takes the same route up to `b`'s pass (`gate_alone_same_opening`). Today's rejoin then
  refuses `k` while `m` verifies, so `k` keeps waiting on its failed row and no join of it is asked
  (`gate_alone_rejoin_refused`): the historical answer of `k`'s join is outside `EngineWrite.joinAnswer`, whose premise
  is a wait for the join. The read of `b`'s head is still answered (`g5_read_admitted`), and that state is a stall of its
  own (`gate_alone_stall`): `m` verifies uncovered, `b` waits on its attester `k`, `k` waits on `b`, and neither has a
  next move. Plant G alone suffices.
* Plant R alone (`stepOldRejoin`) never reaches a merge: today's gate holds `m` while `k` is done and stale
  (`Witnesses.WindowFull.control_gate_holds`), so no task verifies, the unguarded rejoin rejoins as the guarded one does,
  and the route is today's (`rejoin_alone_is_control`), which progresses (`Witnesses.WindowFull.control_progresses`).
-/

namespace Workflow.Faults.WindowFull

set_option maxRecDepth 100000
set_option maxHeartbeats 4000000

open Workflow Workflow.Progress Workflow.Progress.Close
open Workflow.Witnesses.WindowFullPlant Workflow.Witnesses.WindowFull

/-! ## Both plants -/

def w1 : State := r1 stepOld
def w2 : State := r2 stepOld
def w3e : State × List Effect := r3e stepOld
def w3 : State := r3 stepOld
def w4 : State := factMerge stepOld w3
def w4p : State := factPR stepOld w4
def w5 : State := factB stepOld w4p
def w6 : State := factJoin3 stepOld w5
def w7 : State := factPass stepOld w6

/-- **Plant G opens the window.** At `w0` the rerun does not take `k`: it is done and its evidence of `a` is stale, but
its join waits on `c`. Fact 1's first pass moves `c` on, which Plant G's gate finishes, and lets `m` through to its
merge, its merger's start owed; its next pass reruns `k`, which waits for its join. -/
theorem window_opens :
    rerunsDone w0 (w0.tasks.getD 3 default) = false ∧ (w0.tasks.getD 3 default).state = TaskDone ∧
      ownEvidenceStale w0 (w0.tasks.getD 3 default) = true ∧
      (w1.tasks.getD 4 default).«at» = 2 ∧ (w1.tasks.getD 4 default).state = TaskRunning ∧
      (w1.tasks.getD 4 default).wait = "" ∧ w1.owed.any (fun o => o.task == "m" && o.role == Merger) = true ∧
      (w1.tasks.getD 3 default).state = TaskRunning ∧ (w1.tasks.getD 3 default).wait = WaitJoin := by
  decide +kernel

/-- **`k`'s rerun fails `b` while the merge is pending**: no refusal, `b` runs at its implementation with its start
owed, `k` waits for its attestation, and `m` stays at its merge. -/
theorem input_returns :
    w3e.2.any (fun e => e.kind == EffectRefuse) = false ∧
      (w3.tasks.getD 1 default).state = TaskRunning ∧ w3.owed.any (fun o => o.task == "b") = true ∧
      (w3.tasks.getD 3 default).wait = WaitAttestation ∧
      (w3.tasks.getD 4 default).«at» = 2 ∧ (w3.tasks.getD 4 default).state = TaskRunning := by
  decide +kernel

/-- **The merge is taken while `b` runs**: `m` verifies, `b` still at its implementation. -/
theorem merge_taken_while_input_runs :
    (w4.tasks.getD 4 default).state = TaskVerifying ∧ (w4.tasks.getD 1 default).state = TaskRunning := by
  decide +kernel

/-- **Plant R rejoins `k` while `m` verifies**: `b` passed at `b2`; `k`'s row failed, so the settle rejoins it, and the
unguarded rejoin runs though `m` verifies. -/
theorem rejoined_while_verifying :
    (w5.tasks.getD 1 default).state = TaskPassed ∧ (w5.tasks.getD 1 default).passedHead = "b2" ∧
      (w5.tasks.getD 4 default).state = TaskVerifying ∧ (w5.tasks.getD 3 default).state = TaskRunning ∧
      (w5.tasks.getD 3 default).wait = WaitJoin := by
  decide +kernel

/-- **The window ends in the stall** (820d84dc's `window_stall`): `m` verifies, its evidence of `b` at `b1`, while `b`
passed at `b2` (`FinishedAttesterUncovered`); the open tasks `b` (passed, its read standing) and `k` (passed, its need
`b` not finished) have no next move; the close leaves `w7` as it is. -/
theorem window_stall :
    w7.outOfWorkflow = false ∧ (w7.tasks.getD 4 default).state = TaskVerifying ∧ FinishedAttesterUncovered w7 ∧
      Finished (w7.tasks.getD 1 default) = false ∧ (∀ reaches, ¬ NextMove reaches w7 (w7.tasks.getD 1 default)) ∧
      Finished (w7.tasks.getD 3 default) = false ∧ (∀ reaches, ¬ NextMove reaches w7 (w7.tasks.getD 3 default)) ∧
      ¬ Progressing (fun _ => True) w7 ∧ closeFact stepOld w7 600 [] [] = w7 := by
  have key : w7.outOfWorkflow = false ∧ (w7.tasks.getD 4 default).state = TaskVerifying ∧
      OpenAttesting w7 (w7.tasks.getD 1 default) ∧ w7.tasks.getD 4 default ∈ w7.tasks ∧
      (w7.tasks.getD 4 default).id ≠ (w7.tasks.getD 1 default).id ∧
      (w7.tasks.getD 4 default).line.any (fun step => step.attests) = true ∧
      (w7.tasks.getD 1 default).id ∈ attesterInputs w7 (w7.tasks.getD 4 default) ∧
      attesterCovered w7 (w7.tasks.getD 4 default) = false ∧ Finished (w7.tasks.getD 4 default) = true ∧
      (∀ w ∈ w7.tasks, w.id ∈ attesterInputs w7 (w7.tasks.getD 4 default) →
        w.id ≠ (w7.tasks.getD 4 default).id → stepsPassed w = true) ∧
      w7.tasks.getD 1 default ∈ w7.tasks ∧ Finished (w7.tasks.getD 1 default) = false ∧
      w7.tasks.getD 3 default ∈ w7.tasks ∧ Finished (w7.tasks.getD 3 default) = false ∧
      (∀ x ∈ w7.tasks, ¬ Idle x ∧ ¬ (x.state = TaskRunning ∧ x.wait = WaitAgent) ∧
        ¬ (x.state = TaskRunning ∧ x.wait = WaitJoin) ∧ ¬ (Attesting x ∧ ReadDue w7 x) ∧ x.wait ≠ WaitVerifying) ∧
      closeFact stepOld w7 600 [] [] = w7 := by
    decide +kernel
  obtain ⟨hout, hv, hOA, hu, hne, ha, hx, hc, hf, hall, hb, hbF, hk, hkF, hno, hclose⟩ := key
  refine ⟨hout, hv, ⟨w7.tasks.getD 1 default, w7.tasks.getD 4 default, (w7.tasks.getD 1 default).id, hOA, hu, hne,
    ha, AttestReach.self, hx, hc, hf, hall, Or.inr (Or.inr hv)⟩, hbF,
    fun reaches h => no_move hno _ h hb, hkF, fun reaches h => no_move hno _ h hk,
    not_progressing_of hout hb hbF (no_move hno _ · hb), hclose⟩

/-! ## The writes of the route, each under its guard -/

theorem w2_join_admitted : ∃ P Q, EngineWrite w1 (kJoin w1 "jk2" ins2) P Q := join_admitted _ _ _ (by decide +kernel)

set_option maxRecDepth 100000 in
/-- GitHub's write of #12 merged leaves `m`'s take owed to the fact: `m` stands at its merge, waiting for nothing. -/
theorem w3_merge_written :
    EngineWrite w3 (pullMerged w3) (mergeTakes w3 (mergedTasks w3)) [] ∧ mergeTakes w3 (mergedTasks w3) = [("m", 2)] :=
  ⟨merge_written w3 (by unfold GitHubWrite; decide +kernel), by decide +kernel⟩

theorem w3_merge_taken : ∃ P Q, EngineWrite (pullMerged w3) (mergeTaken w3) P Q :=
  merge_taken w3 (by decide +kernel) (by decide +kernel)

theorem w5_read_admitted : ∃ P Q, EngineWrite w5 (readB w5) P Q :=
  read_admitted _ (by decide +kernel) (by decide +kernel) (by decide +kernel) (by decide +kernel)

/-- The answer of `k`'s join after `b`'s pass meets `EngineWrite.joinAnswer`'s premise only because Plant R rejoined `k`
(`rejoined_while_verifying`). -/
theorem w6_join_admitted : ∃ P Q, EngineWrite (readB w5) (kJoin (readB w5) "jk3" ins3) P Q :=
  join_admitted _ _ _ (by decide +kernel)

theorem w_runs_admitted :
    (∃ P Q, EngineWrite w2 (started w2 (kRun 2)) P Q) ∧ (∃ P Q, EngineWrite w4p (started w4p (bRun 2)) P Q) ∧
      ∃ P Q, EngineWrite w6 (started w6 (kRun 3)) P Q :=
  ⟨started_admitted _ _ (by decide +kernel) (by decide +kernel),
    started_admitted _ _ (by decide +kernel) (by decide +kernel),
    started_admitted _ _ (by decide +kernel) (by decide +kernel)⟩

/-! ## Plant G alone -/

def g4 : State := factMerge stepOldGate (r3 stepOldGate)
def g4p : State := factPR stepOldGate g4
def g5 : State := factB stepOldGate g4p
def g6 : State := factOf stepOldGate g5 [.write (readB g5)] 500 [] []

/-- **Plant G alone takes the same route to the merge's verification**: no rejoin before `b`'s pass meets a task that
verifies, so today's rejoin acts as Plant R's. -/
theorem gate_alone_same_opening :
    r1 stepOldGate = w1 ∧ r2 stepOldGate = w2 ∧ r3 stepOldGate = w3 ∧ g4 = w4 ∧ g4p = w4p := by
  decide +kernel

/-- **Under Plant G alone the rejoin of `k` is refused while `m` verifies**: `b` passed at `b2`, `k`'s join is ready
and its row failed, but `k` keeps waiting for its attestation; so after the read of `b`'s head no wait for `k`'s join
stands, and the historical answer of that join is outside `EngineWrite.joinAnswer`. -/
theorem gate_alone_rejoin_refused :
    (g5.tasks.getD 4 default).state = TaskVerifying ∧ (g5.tasks.getD 1 default).state = TaskPassed ∧
      (g5.tasks.getD 3 default).state = TaskRunning ∧ (g5.tasks.getD 3 default).wait = WaitAttestation ∧
      (joinInputs g5.tasks (g5.tasks.getD 3 default)).2 = true ∧ (rowAt g5.rows "k" 1 Tester).verdict = VerdictFail ∧
      ((readB g5).tasks.getD 3 default).wait ≠ WaitJoin := by
  decide +kernel

theorem g5_read_admitted : ∃ P Q, EngineWrite g5 (readB g5) P Q :=
  read_admitted _ (by decide +kernel) (by decide +kernel) (by decide +kernel) (by decide +kernel)

/-- **Plant G alone stalls**, before the historical end: after the read of `b`'s head, `m` verifies uncovered (its
evidence of `b` at `b1`); `b` waits on its attester `k`, which has not covered it, and `k` waits on its need `b`; neither
has a next move, and the close leaves the state as it is. -/
theorem gate_alone_stall :
    g6.outOfWorkflow = false ∧ (g6.tasks.getD 4 default).state = TaskVerifying ∧ FinishedAttesterUncovered g6 ∧
      Finished (g6.tasks.getD 1 default) = false ∧ (∀ reaches, ¬ NextMove reaches g6 (g6.tasks.getD 1 default)) ∧
      Finished (g6.tasks.getD 3 default) = false ∧ (∀ reaches, ¬ NextMove reaches g6 (g6.tasks.getD 3 default)) ∧
      ¬ Progressing (fun _ => True) g6 ∧ closeFact stepOldGate g6 600 [] [] = g6 := by
  have key : g6.outOfWorkflow = false ∧ (g6.tasks.getD 4 default).state = TaskVerifying ∧
      OpenAttesting g6 (g6.tasks.getD 1 default) ∧ g6.tasks.getD 4 default ∈ g6.tasks ∧
      (g6.tasks.getD 4 default).id ≠ (g6.tasks.getD 1 default).id ∧
      (g6.tasks.getD 4 default).line.any (fun step => step.attests) = true ∧
      (g6.tasks.getD 1 default).id ∈ attesterInputs g6 (g6.tasks.getD 4 default) ∧
      attesterCovered g6 (g6.tasks.getD 4 default) = false ∧ Finished (g6.tasks.getD 4 default) = true ∧
      (∀ w ∈ g6.tasks, w.id ∈ attesterInputs g6 (g6.tasks.getD 4 default) →
        w.id ≠ (g6.tasks.getD 4 default).id → stepsPassed w = true) ∧
      g6.tasks.getD 1 default ∈ g6.tasks ∧ Finished (g6.tasks.getD 1 default) = false ∧
      g6.tasks.getD 3 default ∈ g6.tasks ∧ Finished (g6.tasks.getD 3 default) = false ∧
      (∀ x ∈ g6.tasks, ¬ Idle x ∧ ¬ (x.state = TaskRunning ∧ x.wait = WaitAgent) ∧
        ¬ (x.state = TaskRunning ∧ x.wait = WaitJoin) ∧ ¬ (Attesting x ∧ ReadDue g6 x) ∧ x.wait ≠ WaitVerifying) ∧
      closeFact stepOldGate g6 600 [] [] = g6 := by
    decide +kernel
  obtain ⟨hout, hv, hOA, hu, hne, ha, hx, hc, hf, hall, hb, hbF, hk, hkF, hno, hclose⟩ := key
  refine ⟨hout, hv, ⟨g6.tasks.getD 1 default, g6.tasks.getD 4 default, (g6.tasks.getD 1 default).id, hOA, hu, hne,
    ha, AttestReach.self, hx, hc, hf, hall, Or.inr (Or.inr hv)⟩, hbF,
    fun reaches h => no_move hno _ h hb, hkF, fun reaches h => no_move hno _ h hk,
    not_progressing_of hout hb hbF (no_move hno _ · hb), hclose⟩

/-! ## Plant R alone -/

/-- **Plant R alone is today's route**: today's gate holds `m` at its test, so GitHub's merge of #12 would owe no take
(`m` does not stand at its merge), no task verifies, and the unguarded rejoin acts as the guarded one on every fact. -/
theorem rejoin_alone_is_control :
    mergeTakes (r3 stepOldRejoin) (mergedTasks (r3 stepOldRejoin)) = [] ∧
      controlRoute stepOldRejoin = controlRoute step := by
  decide +kernel

end Workflow.Faults.WindowFull
