import Cores.Workflow.VerifyingStill

/-!
# VerifyingStillReach: from the gate's opening to a verifier beside an open task

The gate (`mergeAttested`) counts a passed task on main as finished (`inputDone`), whatever its join. An attester
whose join is stale is rejoined by the settle (`settlePass`) whether or not its work is on main, and nothing verifies
yet, so the rejoin guard does not hold it. The move from the retro into the merge then reads no gate.

- `gateOpen`: `m` runs its implementation step; `i` is done at `i2`; `a`, an attester on main, passed on its join of
  `i` at `i1`, a join that is stale.
- `implDone`, a core step: `m`'s implementation completes; the gate opens on `m`'s own merged pull request with every
  other task finished, and `m` enters its retro; the same step's settle rejoins `a`, which waits for its join.
- `EngineWrite.startRun`: the engine opens the run of `m`'s retro.
- `retroDone`, a core step: `m`'s retro completes; `m` takes its merge and verifies, `a` open.

Each state between keeps `Inv`, each event meets `EventOK`, and no task verifies before the last step.
-/

namespace Workflow.VerifyingStillReach

open Workflow Workflow.Progress Workflow.VerifyingStill

set_option maxRecDepth 8192
set_option maxHeartbeats 4000000

/-- `a` passed with its work on main, on a join of `i` at `i1`; `i` passed again since, at `i2`. -/
def aOnMain : Task := { vsARejoined with state := TaskPassed, wait := "", pass := 0, joinAttempt := 1 }

def gateOpen : State := vsIssue true [vsI, vsM 1, aOnMain] [vsRun 1 1] [vsOpen 1 1]

def afterGate : State := (step gateOpen implDone).1

/-- The run of `m`'s retro, which the engine opens with the start the core owes. -/
def retroRun : OpenRun := vsOpen 2 2

def retroStarted : State := { afterGate with openRuns := afterGate.openRuns ++ [retroRun] }

def merged : State := (step retroStarted retroDone).1

theorem gateOpen_inv : Inv gateOpen := by
  refine ⟨⟨?_, ?_, ?_, ⟨vsRank, ?_⟩, ?_⟩, ?_⟩ <;> vs_inv_decide

theorem gateOpen_ok : EventOK gateOpen implDone := by decide +kernel

/-- `m`'s implementation completes: at that point `a` is finished, passed on main, and nothing verifies; the gate opens
and `m` stands at its retro waiting for nothing, and the same step rejoins `a`, which waits for its join. -/
theorem gate_opens :
    inputDone (gateOpen.tasks.getD 2 default) = true ∧ (gateOpen.tasks.getD 2 default).state = TaskPassed ∧
      VerifyingStill gateOpen ∧
      (afterGate.tasks.getD 1 default).id = "m" ∧ (afterGate.tasks.getD 1 default).«at» = 2 ∧
      (afterGate.tasks.getD 1 default).state = TaskRunning ∧ (afterGate.tasks.getD 1 default).wait = "" ∧
      (afterGate.tasks.getD 2 default).id = "a" ∧ (afterGate.tasks.getD 2 default).state = TaskRunning ∧
      (afterGate.tasks.getD 2 default).wait = WaitJoin ∧
      (step gateOpen implDone).2.any (fun f => f.kind == EffectJoin && f.join.task == "a") = true ∧
      VerifyingStill afterGate := by
  refine ⟨?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_⟩ <;> decide +kernel

theorem afterGate_inv : Inv afterGate := by
  refine ⟨⟨?_, ?_, ?_, ⟨vsRank, ?_⟩, ?_⟩, ?_⟩ <;> vs_inv_decide

/-- The engine's start of `m`'s retro run (`EngineWrite.startRun`). -/
theorem retroStarted_write : EngineWrite afterGate retroStarted [] [(retroRun.task, retroRun.place)] :=
  EngineWrite.startRun afterGate retroRun (by decide +kernel) (by decide +kernel)

theorem retroStarted_inv : Inv retroStarted := by
  refine ⟨⟨?_, ?_, ?_, ⟨vsRank, ?_⟩, ?_⟩, ?_⟩ <;> vs_inv_decide

theorem retroStarted_ok : EventOK retroStarted retroDone := by decide +kernel

/-- `m`'s retro completes: it takes its merge and verifies while `a` waits for its join. -/
theorem merges_open :
    VerifyingStill retroStarted ∧
      (merged.tasks.getD 1 default).id = "m" ∧ (merged.tasks.getD 1 default).state = TaskVerifying ∧
      (step retroStarted retroDone).2.any (fun f => f.kind == EffectTakeMerge && f.step.task == "m") = true ∧
      (merged.tasks.getD 2 default).id = "a" ∧ (merged.tasks.getD 2 default).state = TaskRunning ∧
      (merged.tasks.getD 2 default).wait = WaitJoin ∧
      OpenTask merged (merged.tasks.getD 2 default) ∧ ¬ VerifyingStill merged :=
  ⟨by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel,
    by decide +kernel, ⟨by decide +kernel, by decide +kernel⟩, by decide +kernel⟩

/-- The trace whole: two core steps with the engine's run start between, each from a state that keeps `Inv` and
meets `EventOK`, `VerifyingStill` holding at each state but the last. -/
theorem reached :
    Inv gateOpen ∧ EventOK gateOpen implDone ∧ VerifyingStill gateOpen ∧
      Inv afterGate ∧ VerifyingStill afterGate ∧
      EngineWrite afterGate retroStarted [] [(retroRun.task, retroRun.place)] ∧
      Inv retroStarted ∧ EventOK retroStarted retroDone ∧ VerifyingStill retroStarted ∧
      merged = (step retroStarted retroDone).1 ∧ ¬ VerifyingStill merged :=
  ⟨gateOpen_inv, gateOpen_ok, gate_opens.2.2.1, afterGate_inv, gate_opens.2.2.2.2.2.2.2.2.2.2.2,
    retroStarted_write, retroStarted_inv, retroStarted_ok, merges_open.1, rfl, merges_open.2.2.2.2.2.2.2.2⟩

/-- info: 'Workflow.VerifyingStillReach.reached' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms reached

end Workflow.VerifyingStillReach
