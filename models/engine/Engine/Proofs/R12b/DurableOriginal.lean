import Engine.Proofs.R9A.Certificate
import Engine.Proofs.R12b.ReportScript
import Engine.Proofs.R12b.RecoveryWorkScript
import Engine.Proofs.R12b.RecoveryTerminalScript

namespace Engine.V7.Proofs.R12b

open Contracts

/-- The exact original for the durable-life controls. The only remaining
original certificate is LiveDelivery, which is also the sole premise of R9A. -/
theorem durableLifeOfLiveDelivery (live : CertifiedOriginal Temporal LiveDelivery) :
    CertifiedOriginal Temporal DurableLife := by
  intro r input boot causal temporal
  have original := Contracts.Proofs.R9A.r9AOfLiveDelivery live r input boot causal temporal
  exact ⟨original.1, original.2.2⟩

theorem reportObligationOfLiveDelivery (live : CertifiedOriginal Temporal LiveDelivery) :
    r12_19_sourceObligation :=
  ReportTrace.sourceObligationOfDurableLife (durableLifeOfLiveDelivery live)

theorem reportAfterEndOfLiveDelivery (live : CertifiedOriginal Temporal LiveDelivery) :
    r12_19_reportAfterArchitectEnd :=
  ReportTrace.reportAfterArchitectEndOfDurableLife (durableLifeOfLiveDelivery live)

theorem recoveredDecisionOfLiveDelivery (live : CertifiedOriginal Temporal LiveDelivery) :
    r12_19_obligationDecision RecoveredDecision.WorkArm.dropsDecision.rules :=
  (RecoveredDecision.workRecoveryControlsOfDurableLife (durableLifeOfLiveDelivery live)).1

theorem recoveredIntentOfLiveDelivery (live : CertifiedOriginal Temporal LiveDelivery) :
    r12_19_decisionIntent RecoveredDecision.WorkArm.splitsIntent.rules :=
  (RecoveredDecision.workRecoveryControlsOfDurableLife (durableLifeOfLiveDelivery live)).2

theorem recoveredTerminalReceiptOfLiveDelivery (live : CertifiedOriginal Temporal LiveDelivery) :
    r12_19_intentReceipt (RecoveredDecision.terminalRules true) :=
  RecoveredDecision.terminalReceiptOfDurableLife (durableLifeOfLiveDelivery live)

#print axioms durableLifeOfLiveDelivery
#print axioms reportObligationOfLiveDelivery
#print axioms reportAfterEndOfLiveDelivery
#print axioms recoveredDecisionOfLiveDelivery
#print axioms recoveredIntentOfLiveDelivery
#print axioms recoveredTerminalReceiptOfLiveDelivery

end Engine.V7.Proofs.R12b
