import Cores.Acceptance.Settle.Common

/-!
# A settle that makes done a task whose attestation is not complete meets `settle_moves` and `settle_passes`

doc.go:651-652 makes done "each task whose attestation is complete", and only those: a task is done once its
attestation (doc.go:565-569) holds. `settle_moves`' frame (SettleAttest.lean:1195) lets the output of any task be
`{ T with state := TaskDone, wait := "" }` whatever `T` was, and `AttestRule` (SettleAttest.lean:1092-1097) says only
that a complete one is made done, never that an incomplete one is not.

`incompleteCase` is `completeCase` without the read that proves its own head (`joinedInputs` empty): its attestation
is not complete, and the copy leaves it passed. `doneOut` makes it done anyway; `runOut` makes done a task that runs
and waits for nothing. Both meet `AttestationsSettled`, the first pass of the registered `settle_passes`, and the
planted passes meet `settle_moves`' and `settle_passes`' statements for every input.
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

theorem doneOut_settled : AttestationsSettled incompleteCase doneOut :=
  settled_of incompleteCase doneOut [] (SettleKeeps.Kept.refl _) rfl rfl rfl rfl rfl rfl
    (by decide +kernel) (by decide +kernel)

/-- The planted pass meets `settle_moves`' statement for every input. -/
theorem doneOut_moves : SettleMovesFor (patched incompleteCase doneOut) := patched_moves doneOut_settled

/-- `settle` with the planted first pass meets `settle_passes`' statement for every input. -/
theorem doneOut_passes : SettlePassesFor (settleWith (patched incompleteCase doneOut)) :=
  patched_passes doneOut_settled

/-- The planted `settle` ends with `x` done, the copy's with `x` passed. -/
theorem doneOut_settle_differs :
    ((settleWith (patched incompleteCase doneOut) incompleteCase.s incompleteCase.«at»).1.tasks.getD 0 default).state =
      TaskDone ∧
    ((settle incompleteCase.s incompleteCase.«at»).1.tasks.getD 0 default).state = TaskPassed := by
  rw [settleWith_patched_at _ _ rfl]
  decide +kernel

/-- A task that runs and waits for nothing. -/
def runCase : Stepping := { soloCase with s.tasks := [dupTask] }

def runOut : Stepping := { runCase with s.tasks := [{ dupTask with state := TaskDone, wait := "" }] }

theorem run_facts :
    (settleAttestations runCase).s.tasks = runCase.s.tasks ∧ (settleAttestations runCase).effects = [] := by
  decide +kernel

theorem runOut_settled : AttestationsSettled runCase runOut :=
  settled_of runCase runOut [] (SettleKeeps.Kept.refl _) rfl rfl rfl rfl rfl rfl
    (by decide +kernel) (by decide +kernel)

theorem runOut_moves : SettleMovesFor (patched runCase runOut) := patched_moves runOut_settled

theorem runOut_passes : SettlePassesFor (settleWith (patched runCase runOut)) := patched_passes runOut_settled

#print axioms incomplete_facts
#print axioms doneOut_settled
#print axioms doneOut_moves
#print axioms doneOut_passes
#print axioms doneOut_settle_differs
#print axioms run_facts
#print axioms runOut_settled
#print axioms runOut_moves
#print axioms runOut_passes

end Workflow.Acceptance.Settle.DoneUnattested
