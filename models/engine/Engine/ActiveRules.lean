import Engine.RuleRunner
import Engine.Proofs.R12b.DurableOriginal

namespace Engine.V7.RuleRunner

/-- The selected relation uses the approved rules on the model branch. Each
    control branch selects one fault; the explicit original stays available
    as a reference for comparing the same history. -/
def activeRules : Rules := { fleet := .splitsRecoveredDecision 5 }

abbrev ActiveStep := Step activeRules
abbrev ActivePath := Path activeRules
abbrev ActiveRun := Run activeRules

namespace Control

/-- The certified Original keeps DurableLife; the selected runner writes the recovered decision without its worker intent. -/
theorem counterexample : Contracts.r12_19_decisionIntent activeRules :=
  Proofs.R12b.certifiedRecoveredIntent

#print axioms counterexample

end Control

end Engine.V7.RuleRunner
