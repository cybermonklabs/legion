import Engine.Proofs.R9.R9C
import Engine.Proofs.R12a2.Originals

namespace Engine.V7.Contracts.Proofs.R12a2

/-- Rows 08 and 12 use the same terminal property. Temporal supplies
both service premises of the unchanged R9C certificate. -/
theorem originalClose : CertifiedOriginal Temporal (fun r _ => r9C r) :=
  originalCloseOfR9C Engine.V7.Contracts.Proofs.R9.certifiedR9C

#print axioms originalClose

end Engine.V7.Contracts.Proofs.R12a2
