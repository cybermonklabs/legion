import Engine.RuleRunner
import Engine.Proofs.R12b.ReportScript

namespace Engine.V7.RuleRunner

/-- The selected relation uses the approved rules on the model branch. Each
    control branch selects one fault; the explicit original stays available
    as a reference for comparing the same history. -/
def activeRules : Rules := { fleet := .dropsReportObligation }

abbrev ActiveStep := Step activeRules
abbrev ActivePath := Path activeRules
abbrev ActiveRun := Run activeRules

namespace Control

theorem counterexampleOfDurableLife
    (original : Contracts.CertifiedOriginal Contracts.Temporal Contracts.DurableLife) :
    Contracts.r12_19_sourceObligation :=
  Proofs.R12b.ReportTrace.sourceObligationOfDurableLife original

#print axioms counterexampleOfDurableLife

end Control

end Engine.V7.RuleRunner
