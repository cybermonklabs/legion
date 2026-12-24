import Engine.RuleRunner
import Engine.Proofs.R12b.DurableOriginal

namespace Engine.V7.RuleRunner

/-- The selected relation uses the approved rules on the model branch. Each
    control branch selects one fault; the explicit original stays available
    as a reference for comparing the same history. -/
def activeRules : Rules := { fleet := .dropsRecoveredTerminalReceipt 4 }

abbrev ActiveStep := Step activeRules
abbrev ActivePath := Path activeRules
abbrev ActiveRun := Run activeRules

namespace Control

/-- The certified Original keeps DurableLife; the selected runner stutters on the recovered pending terminal answer. -/
theorem counterexample : Contracts.r12_19_intentReceipt activeRules :=
  Proofs.R12b.certifiedRecoveredTerminalReceipt

#print axioms counterexample

end Control

end Engine.V7.RuleRunner
