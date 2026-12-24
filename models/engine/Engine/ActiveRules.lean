import Engine.RuleRunner
import Engine.Proofs.R12b.DurableOriginal

namespace Engine.V7.RuleRunner

/-- The selected relation uses the approved rules on the model branch. Each
    control branch selects one fault; the explicit original stays available
    as a reference for comparing the same history. -/
def activeRules : Rules := { fleet := .dropsRecoveredDecision 5 }

abbrev ActiveStep := Step activeRules
abbrev ActivePath := Path activeRules
abbrev ActiveRun := Run activeRules

namespace Control

/-- The certified Original keeps DurableLife; the selected runner answers the recovered pending decision without its durable decision record. -/
theorem counterexample : Contracts.r12_19_obligationDecision activeRules :=
  Proofs.R12b.certifiedRecoveredDecision

#print axioms counterexample

end Control

end Engine.V7.RuleRunner
