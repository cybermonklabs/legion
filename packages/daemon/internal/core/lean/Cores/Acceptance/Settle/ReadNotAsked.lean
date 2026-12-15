import Cores.Acceptance.Settle.Common

/-!
# A settle that never asks the ancestry read a passed task waits for meets `settle_moves` and `settle_passes`

The copy's `finishAttested` (Go `attest.go:890-894`, Lean `Attest.lean:609-613`) asks, for each passed task whose
needs are done and whose own head no read proves yet, the ancestry read its attestation waits for (read_attestations,
doc.go:320-322 and 569-570). Without it the task's attestation can never complete. `AttestRule`
(SettleAttest.lean:1092-1097) says nothing of a passed task whose attestation is not complete, and the frame lets it
stay as it was with no effect.

`readCase` is `DoneUnattested.incompleteCase`'s shape with a run of `x` at its place: the copy emits one
read_attestations (`read_inputs`) for `x`. The identity emits nothing and meets `AttestationsSettled`.
-/

namespace Workflow.Acceptance.Settle.ReadNotAsked

open Workflow SettleFrame SettleAttest SettlePasses Acceptance.Settle

def readCase : Stepping :=
  { completeCase with
    s.tasks := [{ (default : Task) with
      id := "x", line := [dupStep], «at» := 1, state := TaskPassed, passedHead := "h", joinedHead := "h" }],
    s.runs := [{ (default : Run) with task := "x", place := 1, role := Implementer, entry := 1 }] }

theorem read_facts :
    ¬ AttestationComplete readCase.s (readCase.s.tasks.getD 0 default) ∧
    (settleAttestations readCase).s.tasks = readCase.s.tasks ∧
    (settleAttestations readCase).effects.map (·.kind) = [EffectReadInputs] ∧
    ((settleAttestations readCase).effects.getD 0 default).inputs.task = "x" := by
  decide +kernel

theorem identity_settles_read : AttestationsSettled readCase readCase :=
  settled_of readCase readCase [] (SettleKeeps.Kept.refl _) rfl rfl rfl rfl rfl rfl
    (by decide +kernel) (by decide +kernel)

theorem identity_read_moves : SettleMovesFor (patched readCase readCase) := patched_moves identity_settles_read

theorem identity_read_passes : SettlePassesFor (settleWith (patched readCase readCase)) :=
  patched_passes identity_settles_read

#print axioms read_facts
#print axioms identity_settles_read
#print axioms identity_read_moves
#print axioms identity_read_passes

end Workflow.Acceptance.Settle.ReadNotAsked
