import Engine.Proofs.R9A.AlternatingTimed
import Engine.Proofs.R9A.StartProgress

namespace Engine.V7.Contracts.Proofs.R9A

/-- The universal claim is exercised on a configured, causal fair run.
This witness does not smuggle global joint launch availability into the
service premises: the exact architect joint premise is false on this run. -/
theorem configuredFairStartProgressWitness (merge : OpaqueMerge.State) :
    ∃ (r : Runner Original) (input : InputTrace), Boots r ∧ CausalInputs r input ∧ Temporal r ∧
      StartProgress r (project r input) ∧
      ¬ JointLaunchAvailability r (project r input) (.architect ⟨0, 0⟩) := by
  obtain ⟨r, input, boot, causal, temporal, alternating⟩ := fairAlternationCanLackJointAvailability merge
  obtain ⟨_, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, configured⟩ := causal.1
  exact ⟨r, input, boot, causal, temporal, startProgress r input boot causal temporal configured, alternating⟩

#print axioms configuredFairStartProgressWitness

end Engine.V7.Contracts.Proofs.R9A
