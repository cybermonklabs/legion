import Engine.Proofs.R12b.AdmissionReserve
import Engine.Proofs.R12b.AdmissionFirstTurn
import Engine.Proofs.R12b.AdmissionDischarge
import Engine.Proofs.R12b.BlockerPair
import Engine.Proofs.R12b.LostSlotPrefix

namespace Engine.V7.Proofs.R12b

open Engine.V6 Contracts

theorem certifiedAdmission : CertifiedOriginal Temporal admission := by
  intro r input boot causal temporal
  exact ⟨originalReserveSafe r boot input causal.1, originalGrantSafe r boot input causal.1,
    originalFirstTurnSafe r boot input causal.1, originalSlotRetention r boot,
    originalSlotDischarge r boot input causal.1 temporal⟩

private theorem onlyStaleBlockerFault : SingleFault (BlockerTrace.rules true) := by
  unfold SingleFault
  refine Or.inr ⟨fun h => h rfl, ?_⟩
  refine Or.inr ⟨fun h => h rfl, ?_⟩
  refine Or.inr ⟨fun h => h rfl, ?_⟩
  refine Or.inl ⟨by decide, ?_⟩
  intro q member
  simp [BlockerTrace.rules] at member
  exact member

theorem certifiedBlockerOnlyChange : r12_16_blockerOnlyChange (BlockerTrace.rules true) := by
  obtain ⟨good, bad, gBoot, bBoot, gFit, bFit, mode, script, causal, state, labels,
    gFair, bFair, gTrigger, bTrigger, goodNoReservation, badReservation, badFails⟩ := BlockerTrace.blockerMatchedRuns
  refine ⟨onlyStaleBlockerFault, certifiedAdmission, good, bad, BlockerTrace.input false, BlockerTrace.input true,
    3, BlockerTrace.probe, gBoot, bBoot, gFit, bFit, mode, script, causal, state, labels,
    gFair, bFair, gTrigger, bTrigger, ?_, badReservation, certifiedAdmission good _ gBoot gFit gFair, badFails⟩
  intro sample _ _ res _
  exact goodNoReservation sample res

theorem certifiedAdmissionWitness :
    ∃ (r : Runner Original) (i : InputTrace), Boots r ∧ CausalInputs r i ∧ Temporal r ∧ admission r (project r i) := by
  obtain ⟨good, _, boot, _, input, _, _, _, _, _, _, fair, _⟩ := BlockerTrace.blockerMatchedRuns
  exact ⟨good, BlockerTrace.input false, boot, input, fair, certifiedAdmission good _ boot input fair⟩

private theorem onlyLostReleaseFault : SingleFault (LostSlot.rules true) := by
  unfold SingleFault
  refine Or.inr ⟨fun h => h rfl, ?_⟩
  refine Or.inr ⟨fun h => h rfl, ?_⟩
  refine Or.inr ⟨fun h => h rfl, ?_⟩
  refine Or.inl ⟨by decide, ?_⟩
  intro q member
  simp [LostSlot.rules] at member
  exact member

theorem certifiedLostSlotRelease : r12_16_lostRelease (LostSlot.rules true) := by
  obtain ⟨good, bad, gBoot, bBoot, gFit, bFit, mode, script, causal, states, labels, gFair, bFair,
    gTrigger, bTrigger, gStop, bStop, gFreed, bHeld⟩ := LostSlot.stoppedSlotMatchedRuns
  refine ⟨onlyLostReleaseFault, certifiedAdmission, good, bad, LostSlot.input, LostSlot.input,
    3, (LostSlot.reservation, LostSlot.stop), gBoot, bBoot, gFit, bFit, mode, script, causal, states, labels, gFair, bFair,
    ⟨gTrigger.1, rfl, gTrigger.2⟩, ⟨bTrigger.1, rfl, bTrigger.2⟩, ⟨gStop, 9, (by decide), gFreed⟩,
    ⟨bStop, bHeld⟩, certifiedAdmission good _ gBoot gFit gFair, ?_⟩
  intro obeys
  exact stoppedSlotRetentionRefutesDischarge bad 3 LostSlot.reservation LostSlot.stop rfl bStop bHeld obeys.2.2.2.2

/-- The row-10 comparison and admission's no-reservation comparison use
the same runs. A bad first turn without a slot violates admission directly. -/
theorem admissionFromDirectWorkingControl (checked : r12_10_directWorking) : r12_16_noReservation := by
  unfold r12_10_directWorking UnreservedTurn ExactControl at checked
  unfold r12_16_noReservation UnreservedTurn ExactControl
  obtain ⟨single, _, good, bad, i, j, n, witness, gBoot, bBoot, gFit, bFit, selected, inputs, causes,
    states, labels, gFair, bFair, gTrigger, bTrigger, gOutcome, bOutcome, _, _⟩ := checked
  refine ⟨single, certifiedAdmission, good, bad, i, j, n, witness, gBoot, bBoot, gFit, bFit, selected,
    inputs, causes, states, labels, gFair, bFair, gTrigger, bTrigger, gOutcome, bOutcome,
    certifiedAdmission good i gBoot gFit gFair, ?_⟩
  intro admitted
  obtain ⟨m, _, first, missing⟩ := bOutcome
  exact missing (admitted.2.2.1 m witness.2 witness.1 .architect first.1 first.2).2

#print axioms admissionFromDirectWorkingControl

#print axioms certifiedLostSlotRelease

#print axioms certifiedAdmission
#print axioms certifiedBlockerOnlyChange
#print axioms certifiedAdmissionWitness

end Engine.V7.Proofs.R12b
