import Cores.Acceptance.Settle.Common

/-!
# At an open merge's gate the identity is no settle

At `e6eeae09` `AttestRule`'s last clause read: where `T` moves on and the gate is read, `EndsStep` or `T` still waits
and is not passed. The identity keeps a waiting task waiting and running, so it met the clause whether the gate opened
or not. The pass is now the chain of its tasks' steps (`SettleAttest.SettleChain`), whose move reads the gate on the
stepping at the move (`GateOpensAt`, read from doc.go:565-569 by `gateOpensAt_iff`): where it opens, the task moves on
and leaves its place (`MovesFrom`).

`openGateCase`: `m` waits for attestation at its implementing place, its last step before its merge, its pass
recorded at `h` and its head proved; it is the issue's one task, so the gate opens and the copy moves `m` to its merge
(place 2) with owe_task, open, the phase-finished notice and end_step (`gate_facts`, the control).
`identity_is_not_a_settle` states that the identity, which leaves `m` at place 1, fails the pass.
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

/-- Along any chain from `openGateCase`, the gate opens at `m`'s move and `m` moves on to place 2. -/
theorem chain_moves_through_gate (A : Stepping) (h : SettleChain openGateCase A) :
    (A.s.tasks.getD 0 default).«at» = 2 := by
  obtain ⟨X, hK, hAF, ht, hend, hs⟩ := h
  have hlen : (finishedTasks openGateCase.s).length = 1 := by decide +kernel
  rw [hlen] at hend hs
  have h0 := hs 0 (by decide)
  unfold SettleStep at h0
  dsimp only at h0
  have hm := h0.2.1 gate_facts.1
  unfold MovedStep at hm
  dsimp only at hm
  have hopen : GateOpensAt (X 0) 0 := by
    rw [gateOpensAt_iff hK, ht]
    decide +kernel
  obtain ⟨B, hBF, hB, hMF⟩ := hm.1 (Or.inr hopen)
  have hk : 0 < B.s.tasks.length := by
    rw [length_of_frame hBF, length_of_frame hAF]; decide
  have := (movesFrom_task hMF hB hk).2 (by decide +kernel) (by decide +kernel)
  rw [← hend, this]
  decide

/-- The identity leaves `m` at place 1, so it is no settle. -/
theorem identity_is_not_a_settle :
    ¬ AttestationsSettled openGateCase openGateCase ∧ ¬ SettleMovesFor (patched openGateCase openGateCase) := by
  have hat : (openGateCase.s.tasks.getD 0 default).«at» ≠ 2 := by decide
  refine ⟨?_, fun h => ?_⟩
  · rintro ⟨-, -, -, -, -, m, -, -, hr⟩
    exact hat (chain_moves_through_gate _ (hr rfl rfl).2)
  · have hb := h openGateCase (by decide)
    rw [patched_bad] at hb
    obtain ⟨-, -, -, -, m, -, -, hr⟩ := hb
    exact hat (chain_moves_through_gate _ (hr rfl rfl).2)

/--
info: 'Workflow.Acceptance.Settle.GateIdentity.identity_is_not_a_settle' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms identity_is_not_a_settle

end Workflow.Acceptance.Settle.GateIdentity
