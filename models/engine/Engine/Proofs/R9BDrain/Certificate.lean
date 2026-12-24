import Engine.Proofs.R9.AdmittedDrainService
import Engine.Proofs.R9.LateDrainCausal
import Engine.Proofs.R9BDrain.Continuation

namespace Engine.V7.Contracts.Proofs.R9BDrain

open Engine.V6 TimedFleet

/-- The exact unsettled native work debt survives the selected installation
and any number of actual restorations without changing its clock. -/
theorem certifiedSilentFenceContinuation (r : Runner Original) (input : InputTrace) (boot : Boots r)
    (causal : CausalInputs r input) (fair : Temporal r) : R9BSilent.SilentFenceContinuation r :=
  silentFenceContinuationOfAdmittedService r input boot causal fair
    (R9.admittedDrainService r input boot causal fair)

#print axioms certifiedSilentFenceContinuation

/-- The premises of the certificate hold on a concrete fair causal run
with an admitted issue actually in its native drain. -/
theorem certifiedSilentFenceContinuationWitness :
    ∃ r : Runner Original, Boots r ∧ CausalInputs r R9.frozenLateInputs ∧ Temporal r ∧
      (timed (r.state 11)).current ⟨0, 0⟩ ∧ (fleet (r.state 11)).hasAdmittedSlot ⟨0, 0⟩ ∧
      IssueDrainPhase (r.state 11) 0 .a2 .a1 ∧ R9BSilent.SilentFenceContinuation r := by
  obtain ⟨r, boot, causal, fair, live, admitted, draining⟩ := R9.fixedLateAdmittedDrainWitness
  exact ⟨r, boot, causal, fair, live, admitted, draining,
    certifiedSilentFenceContinuation r R9.frozenLateInputs boot causal fair⟩

#print axioms certifiedSilentFenceContinuationWitness

end Engine.V7.Contracts.Proofs.R9BDrain
