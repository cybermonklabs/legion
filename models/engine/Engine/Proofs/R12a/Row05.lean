import Engine.Proofs.R12a.WrongCredit
import Engine.Proofs.R12a.LostRecord

namespace Engine.V7.Contracts.Proofs.R12a

/-- The original train property and each of the five distinct ways the
row requires a selected faulty run to break it. -/
theorem row05 :
    CertifiedOriginal Temporal OpaqueTrain ∧
    r12_05_selfPass { fleet := .acceptsSelfPass } ∧
    r12_05_falseDelivery { fleet := .creditsRejectedDelivery } ∧
    r12_05_wrongBase { fleet := .creditsOutsideDelivery } ∧
    r12_05_wrongRevision { fleet := .creditsOldDelivery } ∧
    r12_05_lostFinalization lostRecordRules :=
  ⟨originalOpaqueTrain, exactSelfPass, rejectedCreditControl, outsideCreditControl,
    olderCreditControl, lostFinalizationControl⟩

#print axioms row05

end Engine.V7.Contracts.Proofs.R12a
