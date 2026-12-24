import Engine.Proofs.R12b2.WorkInputs
import Engine.Proofs.R12b2.WorkOriginal
import Engine.Proofs.R9A.Certificate

namespace Engine.V7.Proofs.R12b2.WorkTail

open Engine.V6 Contracts

/-- Row 22's original: every booted, causally fitted, fair run of the
unchanged engine keeps the work record. R9A and R9C come from their owners. -/
theorem certifiedWorkRecord : CertifiedOriginal Temporal WorkRecord :=
  Engine.V7.Contracts.Proofs.R12b2.originalWorkRecordOfReceipts
    Engine.V7.Contracts.Proofs.R9A.certifiedR9A
    Engine.V7.Contracts.Proofs.R12b2.originalOncePerAction

theorem auditedLateUnapproved : r12_22_lateUnapproved :=
  exactLateUnapproved (OpaqueMerge.initial ⟨⟨0⟩, ⟨0⟩⟩ ⟨⟨0⟩, []⟩) certifiedWorkRecord

theorem auditedDoubleAction : r12_22_doubleAction (Case.duplicate.rules true) :=
  exactDoubleAction (OpaqueMerge.initial ⟨⟨0⟩, ⟨0⟩⟩ ⟨⟨0⟩, []⟩) certifiedWorkRecord

#print axioms certifiedWorkRecord
#print axioms auditedLateUnapproved
#print axioms auditedDoubleAction

end Engine.V7.Proofs.R12b2.WorkTail
