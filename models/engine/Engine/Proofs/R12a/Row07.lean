import Engine.Proofs.R12a.Originals
import Engine.Proofs.R12a.ReadmissionFair
import Engine.Proofs.R12a.ReplayFair

namespace Engine.V7.Contracts.Proofs.R12a

theorem row07OfCertificates (ownership : R9Ownership) (start : R9A)
    (epoch : CertifiedOriginal Temporal (fun r _ => EpochSafe r)) :
    CertifiedOriginal Temporal identity ∧ r12_07_earlyNewAct ∧ r12_07_stopResume := by
  have original := originalIdentityOfCertificates ownership start epoch
  exact ⟨original, ReadmissionFair.exactEarlyReadmissionOfIdentity original,
    TrackedStop.exactStaleReplayOfIdentity original⟩

#print axioms row07OfCertificates

end Engine.V7.Contracts.Proofs.R12a
