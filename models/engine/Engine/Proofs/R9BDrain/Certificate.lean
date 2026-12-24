import Engine.Proofs.R9.AdmittedDrainService
import Engine.Proofs.R9.LateDrainCausal
import Engine.Proofs.R9BDrain.Continuation

namespace Engine.V7.Contracts.Proofs.R9BDrain

open Engine.V6 TimedFleet

/-- Both recovery arms use one admitted-drain theorem: an in-progress
reservation exits by installation or exact terminal release; an unsettled
native work debt carries through the actual installation and restoration. -/
theorem certifiedDrainRecovery (r : Runner Original) (input : InputTrace) (boot : Boots r)
    (causal : CausalInputs r input) (fair : Temporal r) :
    (∀ n key, (timed (r.state n)).current key → (fleet (r.state n)).hasAdmittedSlot key →
      ∀ old target, IssueDrainPhase (r.state n) key.issue old target → CutoverOwed r n key) ∧
    R9BSilent.SilentFenceContinuation r := by
  have drains := R9.admittedDrainService r input boot causal fair
  exact ⟨drains, silentFenceContinuationOfAdmittedService r input boot causal fair drains⟩

#print axioms certifiedDrainRecovery

/-- The premises of the certificate hold on a concrete fair causal run
with an admitted issue actually in its native drain. -/
theorem certifiedDrainRecoveryWitness :
    ∃ r : Runner Original, Boots r ∧ CausalInputs r R9.frozenLateInputs ∧ Temporal r ∧
      (timed (r.state 11)).current ⟨0, 0⟩ ∧ (fleet (r.state 11)).hasAdmittedSlot ⟨0, 0⟩ ∧
      IssueDrainPhase (r.state 11) 0 .a2 .a1 ∧ CutoverOwed r 11 ⟨0, 0⟩ ∧ R9BSilent.SilentFenceContinuation r := by
  obtain ⟨r, boot, causal, fair, live, admitted, draining⟩ := R9.fixedLateAdmittedDrainWitness
  obtain ⟨covers, silent⟩ := certifiedDrainRecovery r R9.frozenLateInputs boot causal fair
  exact ⟨r, boot, causal, fair, live, admitted, draining, covers 11 ⟨0, 0⟩ live admitted .a2 .a1 draining, silent⟩

#print axioms certifiedDrainRecoveryWitness

end Engine.V7.Contracts.Proofs.R9BDrain
