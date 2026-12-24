import Engine.Proofs.R9A.Certificate
import Engine.Proofs.R12b.ReportScript

namespace Engine.V7.Proofs.R12b

open Contracts

/-- The exact original for the durable-life controls. The only remaining
original certificate is LiveDelivery, which is also the sole premise of R9A. -/
theorem durableLifeOfLiveDelivery (live : CertifiedOriginal Temporal LiveDelivery) :
    CertifiedOriginal Temporal DurableLife := by
  intro r input boot causal temporal
  exact ⟨Contracts.Proofs.R9A.r9AOfLiveDelivery live r input boot causal temporal,
    Contracts.Proofs.R9ARecovery.certifiedRecoveryRecords r input boot causal temporal⟩

theorem reportObligationOfLiveDelivery (live : CertifiedOriginal Temporal LiveDelivery) :
    r12_19_sourceObligation :=
  ReportTrace.sourceObligationOfDurableLife (durableLifeOfLiveDelivery live)

theorem reportAfterEndOfLiveDelivery (live : CertifiedOriginal Temporal LiveDelivery) :
    r12_19_reportAfterArchitectEnd :=
  ReportTrace.reportAfterArchitectEndOfDurableLife (durableLifeOfLiveDelivery live)

#print axioms durableLifeOfLiveDelivery
#print axioms reportObligationOfLiveDelivery
#print axioms reportAfterEndOfLiveDelivery

end Engine.V7.Proofs.R12b
