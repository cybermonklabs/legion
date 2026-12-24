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

/-- DurableLife for every fair run of the Original engine, with the
published LiveDelivery certificate. -/
theorem certifiedDurableLife : CertifiedOriginal Temporal DurableLife :=
  durableLifeOfLiveDelivery Contracts.Proofs.R9ADelivery.certifiedLiveDelivery

theorem certifiedReportObligation : r12_19_sourceObligation :=
  reportObligationOfLiveDelivery Contracts.Proofs.R9ADelivery.certifiedLiveDelivery

theorem certifiedReportAfterEnd : r12_19_reportAfterArchitectEnd :=
  reportAfterEndOfLiveDelivery Contracts.Proofs.R9ADelivery.certifiedLiveDelivery

theorem certifiedRecoveredDecision :
    r12_19_obligationDecision RecoveredDecision.WorkArm.dropsDecision.rules :=
  recoveredDecisionOfLiveDelivery Contracts.Proofs.R9ADelivery.certifiedLiveDelivery

theorem certifiedRecoveredIntent :
    r12_19_decisionIntent RecoveredDecision.WorkArm.splitsIntent.rules :=
  recoveredIntentOfLiveDelivery Contracts.Proofs.R9ADelivery.certifiedLiveDelivery

theorem certifiedRecoveredTerminalReceipt :
    r12_19_intentReceipt (RecoveredDecision.terminalRules true) :=
  recoveredTerminalReceiptOfLiveDelivery Contracts.Proofs.R9ADelivery.certifiedLiveDelivery

#print axioms durableLifeOfLiveDelivery
#print axioms reportObligationOfLiveDelivery
#print axioms reportAfterEndOfLiveDelivery
#print axioms recoveredDecisionOfLiveDelivery
#print axioms recoveredIntentOfLiveDelivery
#print axioms recoveredTerminalReceiptOfLiveDelivery
#print axioms certifiedDurableLife
#print axioms certifiedReportObligation
#print axioms certifiedReportAfterEnd
#print axioms certifiedRecoveredDecision
#print axioms certifiedRecoveredIntent
#print axioms certifiedRecoveredTerminalReceipt

end Engine.V7.Proofs.R12b
