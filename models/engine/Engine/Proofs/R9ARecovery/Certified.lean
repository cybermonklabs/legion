import Engine.Proofs.R9ARecovery.Records
import Engine.Proofs.R9ARecovery.AdmittedCoverage

namespace Engine.V7.Contracts.Proofs.R9ARecovery

open Engine.V6 TimedFleet

/-- The certified original runner records each recovery action's own
outcome. The worker clause uses only its specified per-launch availability. -/
theorem certifiedRecoveryRecords : CertifiedOriginal Temporal RecoveryRecords := by
  intro r input boot causal temporal
  exact recoveryRecordsOfAdmittedFenceCoverage r input boot causal temporal
    (admittedFenceCoverage r input boot causal temporal)

#print axioms certifiedRecoveryRecords

end Engine.V7.Contracts.Proofs.R9ARecovery
