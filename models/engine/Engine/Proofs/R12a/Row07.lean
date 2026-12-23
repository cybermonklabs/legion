import Engine.Proofs.Ownership.Authority
import Engine.Proofs.Ownership.Release
import Engine.Proofs.R12a.Originals
import Engine.Proofs.R12a.ReadmissionFair
import Engine.Proofs.R12a.ReplayFair

namespace Engine.V7.Contracts.Proofs.R12a

theorem row07OfStart (start : R9A) :
    CertifiedOriginal Temporal identity ∧ r12_07_earlyNewAct ∧ r12_07_stopResume := by
  have epoch : CertifiedOriginal Temporal (fun r _ => EpochSafe r) := by
    intro r input _ causal _
    obtain ⟨_, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, configured⟩ := causal.1
    exact Ownership.epochSafe r input.limits (fun n => (r.configurationIsImmutable n).trans configured)
  have original := originalIdentityOfCertificates Ownership.r9Ownership start epoch
  exact ⟨original, ReadmissionFair.exactEarlyReadmissionOfIdentity original,
    TrackedStop.exactStaleReplayOfIdentity original⟩

#print axioms row07OfStart

end Engine.V7.Contracts.Proofs.R12a
