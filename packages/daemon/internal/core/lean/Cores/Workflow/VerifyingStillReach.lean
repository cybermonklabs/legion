import Cores.Workflow.VerifyingStill

/-!
# VerifyingStillReach: from the gate's opening to a verifier beside an open task

On a plan that attests the line of the task that merges is its steps and its merge (`VerifyingStill.lean`). The gate
(`mergeAttested`) counts a passed task on main as finished (`inputDone`), whatever its join. An attester whose join is
stale is rejoined by the settle (`settlePass`) whether or not its work is on main, and nothing verifies yet, so the
rejoin guard does not hold it. A person's merge of the merging task's own pull request is then taken by the engine,
which reads no gate.

- `gateOpen`: `m` runs its implementation step, its own pull request open, its attestation complete (its head's read
  stands); `i` is done at `i2`; `a`, an attester on main, passed on its join of `i` at `i1`, a join that is stale.
- `implDone`, a core step: `m`'s implementation completes; the gate opens with every other task finished, and `m`
  enters its merge, its own pull request not merged, so its merger's start is owed; the same step's settle rejoins
  `a`, which waits for its join.
- `EngineWrite.gitHub`: a person merges `m`'s own pull request; the take is owed to the fact (`mergeTakes`).
- `EngineWrite.engineMove`: the engine takes `m`'s merge; `m` verifies, `a` open.

Each state keeps `Inv`, or `InvAt` with the owed take between the two writes, the event meets `EventOK`, and no task
verifies before the take.
-/

namespace Workflow.VerifyingStillReach

open Workflow Workflow.Progress Workflow.VerifyingStill

set_option maxRecDepth 8192
set_option maxHeartbeats 4000000

/-- `a` passed with its work on main, on a join of `i` at `i1`; `i` passed again since, at `i2`. -/
def aOnMain : Task := { vsARejoined with state := TaskPassed, wait := "", pass := 0, joinAttempt := 1 }

/-- `m` at its implementation step, its own pull request open; the read of its head stands for its inputs `a` and `i`,
so its own attestation is complete at the gate. -/
def mGate : Task :=
  { vsMA 1 PullRequestOpen with
    joinedInputs := [{ key := "a", head := "a1" }, { key := "head:m", head := "m1" }, { key := "i", head := "i2" }],
    readComparedKnown := true, readCompared := [{ key := "a", head := "a1" }, { key := "i", head := "i2" }] }

def gateOpen : State :=
  { vsIssue true [vsI, mGate, aOnMain] [vsRun 1 1] [vsOpen 1 1] with pullRequest := vsPullAt PullRequestOpen }

def afterGate : State := (step gateOpen implDone).1

def mergedS : State := mergedPull afterGate

def merged : State := taken mergedS 1

theorem gateOpen_inv : Inv gateOpen := by
  refine ⟨⟨?_, ?_, ?_, ⟨vsRank, ?_⟩, ?_⟩, ?_⟩ <;> vs_inv_decide

theorem gateOpen_ok : EventOK gateOpen implDone := by decide +kernel

/-- `m`'s implementation completes: at that point `a` is finished, passed on main, and nothing verifies; the gate opens
and `m` stands at its merge, waiting for nothing, its merge not taken; the same step rejoins `a`, which waits for its
join. -/
theorem gate_opens :
    inputDone (gateOpen.tasks.getD 2 default) = true ∧ (gateOpen.tasks.getD 2 default).state = TaskPassed ∧
      VerifyingStill gateOpen ∧
      (afterGate.tasks.getD 1 default).id = "m" ∧ (afterGate.tasks.getD 1 default).«at» = 2 ∧
      (afterGate.tasks.getD 1 default).state = TaskRunning ∧ (afterGate.tasks.getD 1 default).wait = "" ∧
      (step gateOpen implDone).2.any (fun f => f.kind == EffectTakeMerge) = false ∧
      (afterGate.tasks.getD 2 default).id = "a" ∧ (afterGate.tasks.getD 2 default).state = TaskRunning ∧
      (afterGate.tasks.getD 2 default).wait = WaitJoin ∧
      (step gateOpen implDone).2.any (fun f => f.kind == EffectJoin && f.join.task == "a") = true ∧
      VerifyingStill afterGate := by
  refine ⟨?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_⟩ <;> decide +kernel

theorem afterGate_inv : Inv afterGate := by
  refine ⟨⟨?_, ?_, ?_, ⟨vsRank, ?_⟩, ?_⟩, ?_⟩ <;> vs_inv_decide

theorem afterGate_merge : EngineWrite afterGate mergedS [("m", 2)] [] := by
  have h := mergedPull_write afterGate (by unfold GitHubWrite; decide +kernel)
  rwa [show mergeTakes afterGate (mergedTasks afterGate) = [("m", 2)] by decide +kernel] at h

theorem mergedS_inv : InvAt [("m", 2)] mergedS := by
  refine ⟨⟨?_, ?_, ?_, ⟨vsRank, ?_⟩, ?_⟩, ?_⟩ <;> vs_inv_decide

/-- A person merges `m`'s own pull request, and the engine takes the merge: `m` verifies while `a` waits for its join. -/
theorem merges_open :
    EngineWrite afterGate mergedS [("m", 2)] [] ∧ InvAt [("m", 2)] mergedS ∧ VerifyingStill mergedS ∧
      EngineWrite mergedS merged [] [("m", 2)] ∧
      (merged.tasks.getD 1 default).id = "m" ∧ (merged.tasks.getD 1 default).state = TaskVerifying ∧
      (merged.tasks.getD 2 default).id = "a" ∧ (merged.tasks.getD 2 default).state = TaskRunning ∧
      (merged.tasks.getD 2 default).wait = WaitJoin ∧
      OpenTask merged (merged.tasks.getD 2 default) ∧ ¬ VerifyingStill merged :=
  ⟨afterGate_merge, mergedS_inv, by decide +kernel, taken_write mergedS 1 (by decide +kernel), by decide +kernel,
    by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel,
    ⟨by decide +kernel, by decide +kernel⟩, by decide +kernel⟩

/-- The trace whole: a core step, then a person's merge in two writes of the engine, each from a state that keeps the
invariant, `VerifyingStill` holding at each state but the last. -/
theorem reached :
    Inv gateOpen ∧ EventOK gateOpen implDone ∧ VerifyingStill gateOpen ∧
      Inv afterGate ∧ VerifyingStill afterGate ∧
      EngineWrite afterGate mergedS [("m", 2)] [] ∧ InvAt [("m", 2)] mergedS ∧ VerifyingStill mergedS ∧
      EngineWrite mergedS merged [] [("m", 2)] ∧ ¬ VerifyingStill merged :=
  ⟨gateOpen_inv, gateOpen_ok, gate_opens.2.2.1, afterGate_inv, gate_opens.2.2.2.2.2.2.2.2.2.2.2.2,
    afterGate_merge, mergedS_inv, merges_open.2.2.1, merges_open.2.2.2.1, merges_open.2.2.2.2.2.2.2.2.2.2⟩

/-- info: 'Workflow.VerifyingStillReach.reached' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms reached

end Workflow.VerifyingStillReach
