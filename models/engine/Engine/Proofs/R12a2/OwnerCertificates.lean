import Engine.Proofs.R9.R9B
import Engine.Proofs.R9A.Certificate
import Engine.Proofs.R12b.AdmissionGrant
import Engine.Proofs.R12a2.Capacity
import Engine.Proofs.R12a2.StaleGrant
import Engine.Proofs.R12a2.ArchitectExhaustion
import Engine.Proofs.R12a2.ChildFailure
import Engine.Proofs.R12a2.ReadyFork
import Engine.Proofs.R12a2.QueuedRelease
import Engine.Proofs.R12a2.Originals

namespace Engine.V7.Contracts.Proofs.R12a2

theorem row09OfLiveDelivery (live : CertifiedOriginal Temporal LiveDelivery) :
    CertifiedOriginal Temporal GrantProgress ∧
      r12_09_staleGrant { admission := .ignoresGrantRevision } ∧ r12_09_lastSlot := by
  have safe : CertifiedOriginal Temporal GrantSafe :=
    fun r input boot causal _ => Engine.V7.Proofs.R12b.originalGrantSafe r boot input causal.1
  have original := originalGrantOfR9 (R9A.r9AOfLiveDelivery live) R9.certifiedR9B safe
  exact ⟨original, staleGrantOfOriginal original, lastSlotOfGrantProgress original⟩

theorem row11OfLiveDelivery (live : CertifiedOriginal Temporal LiveDelivery) :
    CertifiedOriginal Temporal SessionRecovery ∧ r12_11_exhaustedArchitect ∧
      r12_11_childFailure { parent := .dropsChildFailureDuty } ∧
      r12_11_readyThenTimeout { fleet := .ignoresReadyPriority } := by
  have original := originalRecoveryOfR9 (R9A.r9AOfLiveDelivery live) R9.certifiedR9B
  exact ⟨original, ArchitectExhaustion.exhaustedArchitectOfOriginal original,
    ChildFailure.childFailureOfOriginal original, readyThenTimeoutOfSessionRecovery original⟩

/-- Release progress uses the proved release and start clauses, not live delivery. -/
theorem certifiedReleaseProgress : CertifiedOriginal Temporal ReleaseProgress := by
  intro r input boot causal temporal
  exact ⟨(R9.certifiedR9B r input boot causal temporal).1, Ownership.releaseSafe r,
    R9A.r9ReleaseGap r input boot causal temporal, R9A.certifiedStartProgress r input boot causal temporal⟩

theorem row13 : CertifiedOriginal Temporal ReleaseProgress ∧
    r12_13_undrainedPause { fleet := .skipsReleaseDrain } ∧
    r12_13_repeatedRelease { fleet := .skipsReleaseDrain } ∧ r12_13_staleCompletion :=
  ⟨certifiedReleaseProgress, undrainedPauseOfReleaseProgress certifiedReleaseProgress,
    repeatedReleaseOfOriginal certifiedReleaseProgress, staleCompletionControlOfReleaseProgress certifiedReleaseProgress⟩

#print axioms row09OfLiveDelivery
#print axioms row11OfLiveDelivery
#print axioms certifiedReleaseProgress
#print axioms row13

end Engine.V7.Contracts.Proofs.R12a2
