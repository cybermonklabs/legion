import Engine.Proofs.R9A.Reports
import Engine.Proofs.R9ARecovery.DecisionControl
import Engine.Proofs.R9ARecovery.DecisionEffect
import Engine.Proofs.R9ARecovery.FailureGate
import Engine.Proofs.R9ARecovery.FailureHistory

namespace Engine.V7.Contracts.Proofs.R9ARecovery

/-- Real Dispatch sources and reports create the exact corresponding duty
atomically, before any service or replay argument about that duty. -/
theorem recoverySourcesRecordAtomically (r : Runner Original) (input : InputTrace) :
    SourceAtomic r (project r input) ∧ ReportAtomic r :=
  ⟨R9A.sourceAtomic r input, R9A.reportAtomic r⟩

#print axioms recoverySourcesRecordAtomically

end Engine.V7.Contracts.Proofs.R9ARecovery
