import Engine.ActiveRules
import Engine.Proofs.R12a2.OlderCheck

namespace Engine.V7.RuleRunner.StockCheck12

open Engine.V7.Contracts

/-- A result for the old check subject cannot authorize the current close.
The original refuses the same authenticated request that this rule accepts. -/
theorem counterexample : activeRules = { fleet := .creditsOldCheck } ∧ r12_12_olderSubject :=
  ⟨rfl, Proofs.R12a2.olderCheckExactControl⟩

#print axioms counterexample

end Engine.V7.RuleRunner.StockCheck12
