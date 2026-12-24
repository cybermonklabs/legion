import Engine.Proofs.R9.FrozenCutCertificate
import Engine.Proofs.R9.NoStrandingLocal
import Engine.Proofs.R9.R9BAssembly
import Engine.Proofs.R9BSilent.SilentWitness

namespace Engine.V7.Contracts.Proofs.R9

open Engine.V6 TimedFleet

/-- Every booted original run with causal inputs and fair handler service
satisfies the Working, wait, wake, parent, silence and retention clauses. -/
theorem certifiedR9BProgress : CertifiedOriginal Temporal r9B := by
  intro r input boot causal service
  exact r9BOfSilentReplacement r input boot causal service
    (R9BSilent.certifiedSilentReplacement r input boot causal service)

/-- R9B includes the safety of every recorded parent admission timer. -/
theorem certifiedR9B : R9B := by
  intro r input boot causal service
  obtain ⟨_, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, configured⟩ := causal.1
  exact ⟨certifiedR9BProgress r input boot causal service, certifiedParentTimerSafe r input configured⟩

/-- The frozen-cut mutation fails exactly where the original run continues. -/
theorem certifiedFrozenCutControl (merge : OpaqueMerge.State) :
    ExactControl growing @r9B true @FrozenCutTrigger @FrozenCutConclusion @FrozenCutStrands :=
  frozenCutExactControl merge certifiedR9BProgress

#print axioms certifiedR9BProgress
#print axioms certifiedR9B
#print axioms certifiedFrozenCutControl

end Engine.V7.Contracts.Proofs.R9
