import Cores.Acceptance.Settle.Common

/-!
# A settle that makes done a task whose attestation is not complete is no settle

doc.go "To settle the attestations" makes done "each task whose attestation is complete", and only those: a task is done
once its attestation (doc.go "The merge's gate opens") holds. At `e6eeae09` `settle_moves`' frame let the output of any
task be `{ T with state := TaskDone, wait := "" }` whatever `T` was, and `AttestRule` said only that a complete one is
made done, never that an incomplete one is not. The pass is now the chain of its tasks' steps
(`SettleAttest.SettleChain`): it starts from the tasks the rounds leave (`finishedTasks`), which make done only complete
tasks, and a task that neither rejoins nor moves on by the rule is left (`chain_left`).

`incompleteCase` is `completeCase` without the read that proves its own head (`joinedInputs` empty): its attestation
is not complete, and the copy leaves it passed. `runCase` has one task that runs and waits for nothing. The
`*_facts` theorems are the controls; `doneOut` and `runOut`, which make those tasks done, fail the pass.
-/

namespace Workflow.Acceptance.Settle.DoneUnattested

open Workflow SettleFrame SettleAttest SettlePasses Acceptance.Settle

/-- One passed task that implements, its head not proved by a read: its attestation is not complete. -/
def incompleteCase : Stepping :=
  { completeCase with s.tasks := [{ (default : Task) with
      id := "x", line := [dupStep], «at» := 1, state := TaskPassed, passedHead := "h", joinedHead := "h" }] }

/-- The planted output: the task made done. -/
def doneOut : Stepping :=
  { incompleteCase with s.tasks := [{ incompleteCase.s.tasks.getD 0 default with state := TaskDone, wait := "" }] }

/-- The attestation of `x` is not complete, and the copy leaves it passed with no effect. -/
theorem incomplete_facts :
    ¬ AttestationComplete incompleteCase.s (incompleteCase.s.tasks.getD 0 default) ∧
    ((settleAttestations incompleteCase).s.tasks.getD 0 default).state = TaskPassed ∧
    (settleAttestations incompleteCase).effects = [] ∧
    (doneOut.s.tasks.getD 0 default).state = TaskDone := by
  decide +kernel

/-- In `incompleteCase` no task rejoins or moves on, and the rounds leave `x` passed, so the pass leaves it passed. -/
theorem doneOut_is_not_a_settle :
    ¬ AttestationsSettled incompleteCase doneOut ∧ ¬ SettleMovesFor (patched incompleteCase doneOut) := by
  have hlen : (finishedTasks incompleteCase.s).length = 1 := by decide +kernel
  have hL : ∀ k, k < 1 →
      ¬ Rejoins incompleteCase.s (incompleteCase.s.tasks.getD k default) ∧
      ¬ SettleAttest.MovesOn incompleteCase.s (incompleteCase.s.tasks.getD k default) := by decide +kernel
  have hW : ∀ k, k < 1 →
      ¬ TellsUnreadStalled incompleteCase.s (incompleteCase.s.tasks.getD k default) ∧
        ¬ TellsWorkStalled incompleteCase.s (incompleteCase.s.tasks.getD k default) := by decide +kernel
  have hV : aTaskVerifies (finishedTasks incompleteCase.s) = false := by decide +kernel
  have hne : doneOut.s.tasks ≠ finishedTasks incompleteCase.s := by decide +kernel
  have key : SettleChain incompleteCase doneOut → False := fun hc =>
    hne (chain_left hc (fun k hk => hL k (by rw [hlen] at hk; exact hk))
      (fun k hk => hW k (by rw [hlen] at hk; exact hk)) (fun _ _ _ _ => hV)).1
  refine ⟨?_, fun h => ?_⟩
  · rintro ⟨-, -, -, -, -, m, -, -, hr⟩
    exact key (hr rfl rfl).2
  · have hb := h incompleteCase (by decide)
    rw [patched_bad] at hb
    obtain ⟨-, -, -, -, m, -, -, hr⟩ := hb
    exact key (hr rfl rfl).2

/-- The planted `settle` ends with `x` done; the copy's does not make it done: `x` passed and no run of it stands, so
the settle's last pass returns it to its implementation step, running, its count of returns raised (LEGION's decision
of 2026-12-17 06:33Z). -/
theorem doneOut_settle_differs :
    ((settleWith (patched incompleteCase doneOut) incompleteCase.s incompleteCase.«at»).1.tasks.getD 0 default).state =
      TaskDone ∧
    ((settle incompleteCase.s incompleteCase.«at»).1.tasks.getD 0 default).state = TaskRunning ∧
    ((settle incompleteCase.s incompleteCase.«at»).1.tasks.getD 0 default).pass = 1 := by
  rw [settleWith_patched_at incompleteCase doneOut rfl (releaseVerifying_of_none _ (by decide +kernel))]
  decide +kernel

/-- A task that runs and waits for nothing. -/
def runCase : Stepping := { soloCase with s.tasks := [dupTask] }

def runOut : Stepping := { runCase with s.tasks := [{ dupTask with state := TaskDone, wait := "" }] }

theorem run_facts :
    (settleAttestations runCase).s.tasks = runCase.s.tasks ∧ (settleAttestations runCase).effects = [] := by
  decide +kernel

/-- In `runCase` the running task neither rejoins nor moves on, and the rounds leave it running. -/
theorem runOut_is_not_a_settle :
    ¬ AttestationsSettled runCase runOut ∧ ¬ SettleMovesFor (patched runCase runOut) := by
  have hlen : (finishedTasks runCase.s).length = 1 := by decide +kernel
  have hL : ∀ k, k < 1 →
      ¬ Rejoins runCase.s (runCase.s.tasks.getD k default) ∧
      ¬ SettleAttest.MovesOn runCase.s (runCase.s.tasks.getD k default) := by decide +kernel
  have hW : ∀ k, k < 1 →
      ¬ TellsUnreadStalled runCase.s (runCase.s.tasks.getD k default) ∧
        ¬ TellsWorkStalled runCase.s (runCase.s.tasks.getD k default) := by decide +kernel
  have hV : aTaskVerifies (finishedTasks runCase.s) = false := by decide +kernel
  have hne : runOut.s.tasks ≠ finishedTasks runCase.s := by decide +kernel
  have key : SettleChain runCase runOut → False := fun hc =>
    hne (chain_left hc (fun k hk => hL k (by rw [hlen] at hk; exact hk))
      (fun k hk => hW k (by rw [hlen] at hk; exact hk)) (fun _ _ _ _ => hV)).1
  refine ⟨?_, fun h => ?_⟩
  · rintro ⟨-, -, -, -, -, m, -, -, hr⟩
    exact key (hr rfl rfl).2
  · have hb := h runCase (by decide)
    rw [patched_bad] at hb
    obtain ⟨-, -, -, -, m, -, -, hr⟩ := hb
    exact key (hr rfl rfl).2

/--
info: 'Workflow.Acceptance.Settle.DoneUnattested.doneOut_is_not_a_settle' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms doneOut_is_not_a_settle
/--
info: 'Workflow.Acceptance.Settle.DoneUnattested.runOut_is_not_a_settle' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms runOut_is_not_a_settle

end Workflow.Acceptance.Settle.DoneUnattested
