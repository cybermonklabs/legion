import Cores.Acceptance.Settle.Common

/-!
# The known open case: at the merge's gate the identity meets the rule

`AttestRule`'s last clause (SettleAttest.lean:1097): where `T` moves on and the gate is read, `EndsStep` or `T` still
waits and is not passed. The identity keeps a waiting task waiting and running, so it meets the clause whether the
gate opens or not.

`openGateCase`: `m` waits for attestation at its implementing place, its last step before its merge, its pass
recorded at `h` and its head proved; it is the issue's one task, so the gate opens and the copy moves `m` to its merge
(place 2) with owe_task, open, the phase-finished notice and end_step. The identity meets `AttestationsSettled` there.
-/

namespace Workflow.Acceptance.Settle.GateIdentity

open Workflow SettleFrame SettleAttest SettlePasses Acceptance.Settle

def openGateCase : Stepping :=
  { s := { (default : State) with
      attests := true,
      tasks := [
        { (default : Task) with
          id := "m", «at» := 1, state := TaskRunning, wait := WaitAttestation,
          passedHead := "h", joinedHead := "h", joinedInputs := [{ key := "head:m", head := "h" }],
          line := [dupStep, { (default : LineStep) with phase := Merging, role := Merger }] }],
      rows := [{ (default : Row) with task := "m", place := 1, role := Implementer, commit := "h", completed := 1 }] },
    effects := [], «at» := 0 }

theorem gate_facts :
    SettleAttest.MovesOn openGateCase.s (openGateCase.s.tasks.getD 0 default) ∧
    GateRead (openGateCase.s.tasks.getD 0 default) ∧
    ((settleAttestations openGateCase).s.tasks.getD 0 default).«at» = 2 ∧
    (settleAttestations openGateCase).effects.map (·.kind) =
      [EffectOweTask, EffectOpen, EffectNotice, EffectEndStep] := by
  decide +kernel

theorem identity_settles_gate : AttestationsSettled openGateCase openGateCase :=
  settled_of openGateCase openGateCase [] (SettleKeeps.Kept.refl _) rfl rfl rfl rfl rfl rfl
    (by decide +kernel) (by decide +kernel)

theorem identity_gate_moves : SettleMovesFor (patched openGateCase openGateCase) :=
  patched_moves identity_settles_gate

theorem identity_gate_passes : SettlePassesFor (settleWith (patched openGateCase openGateCase)) :=
  patched_passes identity_settles_gate

#print axioms gate_facts
#print axioms identity_settles_gate
#print axioms identity_gate_moves
#print axioms identity_gate_passes

end Workflow.Acceptance.Settle.GateIdentity
