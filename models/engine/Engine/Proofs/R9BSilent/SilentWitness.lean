import Engine.Proofs.R9BSilent.SilentReplacement
import Engine.Proofs.R9.LateDrainCausal

namespace Engine.V7.Contracts.Proofs.R9BSilent

/-- A concrete booted run supplies the causal-input and fair-service
premises of the universal theorem, with a real admitted drain at sample 11. -/
theorem certifiedSilentReplacementHasFairWitness :
    ∃ r : Runner Original, Boots r ∧ CausalInputs r R9.frozenLateInputs ∧ Temporal r ∧
      IssueDrainPhase (r.state 11) 0 .a2 .a1 ∧ SilentReplacement r (project r R9.frozenLateInputs) := by
  obtain ⟨r, boot, causal, service, _, _, draining⟩ := R9.fixedLateAdmittedDrainWitness
  exact ⟨r, boot, causal, service, draining, certifiedSilentReplacement r R9.frozenLateInputs boot causal service⟩

#print axioms certifiedSilentReplacementHasFairWitness

end Engine.V7.Contracts.Proofs.R9BSilent
