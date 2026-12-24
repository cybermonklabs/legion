import Engine.Proofs.Ownership.Authority
import Engine.Proofs.Ownership.Release
import Engine.Proofs.R9A.StartProgress
import Engine.Proofs.R12a.StopArrival
import Engine.Proofs.R12a.ReadmissionFair
import Engine.Proofs.R12a.ReplayFair

namespace Engine.V7.Contracts.Proofs.R12a

theorem row07OfStart (start : CertifiedOriginal Temporal (fun r b => StartProgress r b)) :
    CertifiedOriginal Temporal identity ∧ r12_07_earlyNewAct ∧ r12_07_stopResume := by
  have original : CertifiedOriginal Temporal identity := by
    intro r input boot causal fair
    obtain ⟨_, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, configured⟩ := causal.1
    exact ⟨Ownership.r9Ownership r input boot causal trivial, start r input boot causal fair,
      Ownership.epochSafe r input.limits (fun n => (r.configurationIsImmutable n).trans configured),
      originalRetirement r configured (project r input)⟩
  exact ⟨original, ReadmissionFair.exactEarlyReadmissionOfIdentity original,
    TrackedStop.exactStaleReplayOfIdentity original⟩

#print axioms row07OfStart

theorem row07 : CertifiedOriginal Temporal identity ∧ r12_07_earlyNewAct ∧ r12_07_stopResume := by
  apply row07OfStart
  intro r input boot causal temporal
  obtain ⟨_, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, configured⟩ := causal.1
  exact R9A.startProgress r input boot causal temporal configured

#print axioms row07

end Engine.V7.Contracts.Proofs.R12a
