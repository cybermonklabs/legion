import Engine.Proofs.Outbox.Progress
import Engine.Proofs.R9A.ReleaseGapProof
import Engine.Proofs.R9A.Reports
import Engine.Proofs.R9A.StartProgress
import Engine.Proofs.R9A.WorkSubmission
import Engine.Proofs.R9AReady.Service
import Engine.Proofs.R9ADelivery.CertifiedFresh
import Engine.Proofs.R9ADelivery.CertifiedLive
import Engine.Proofs.R9ARecovery.Certified

namespace Engine.V7.Contracts.Proofs.R9A

/-- Live delivery is the only additional certificate needed to assemble R9A. -/
theorem r9AOfLiveDelivery (live : CertifiedOriginal Temporal LiveDelivery) : Engine.V7.Contracts.R9A := by
  intro r input boot causal temporal
  obtain ⟨_, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, configured⟩ := causal.1
  exact ⟨⟨certifiedStartProgress r input boot causal temporal,
      r9ReleaseGap r input boot causal temporal,
      R9AReady.readyFrameService r input boot causal temporal,
      workSubmission r boot temporal input.limits configured,
      Outbox.outboxProgress r input boot causal temporal.2.1 temporal.1 input.limits configured,
      sourceAtomic r input, reportAtomic r,
      live r input boot causal temporal,
      R9ADelivery.certifiedFreshDelivery r input boot causal temporal⟩,
    Ownership.releaseSafe r, R9ARecovery.certifiedRecoveryRecords r input boot causal temporal⟩

#print axioms r9AOfLiveDelivery

/-- R9A for every fair run of the Original engine. -/
theorem certifiedR9A : Engine.V7.Contracts.R9A :=
  r9AOfLiveDelivery R9ADelivery.certifiedLiveDelivery

#print axioms certifiedR9A

end Engine.V7.Contracts.Proofs.R9A
