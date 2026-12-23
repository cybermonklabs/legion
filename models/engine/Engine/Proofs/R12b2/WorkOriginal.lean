import Engine.Proofs.R9.R9C
import Engine.Proofs.R12b2.Report

namespace Engine.V7.Contracts.Proofs.R12b2

/-- The original work record also needs the task-discharge and single-receipt
proofs. R9C and report provenance supply the other two components unchanged. -/
theorem originalWorkRecordOfReceipts (discharge : R9A)
    (receipts : CertifiedOriginal Temporal OncePerAction) : CertifiedOriginal Temporal WorkRecord := by
  intro r input boot causal temporal
  exact ⟨(discharge r input boot causal temporal).1,
    R9.certifiedR9C r input boot causal ⟨temporal.2.1, temporal.2.2.1⟩,
    receipts r input boot causal temporal,
    Engine.V7.Proofs.R12b2.originalReportCurrent r⟩

#print axioms originalWorkRecordOfReceipts

end Engine.V7.Contracts.Proofs.R12b2
