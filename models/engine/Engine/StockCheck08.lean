import Engine.ActiveRules
import Engine.Proofs.R12a2.DeliveryEvidence

namespace Engine.V7.RuleRunner.StockCheck08

open Engine.V7.Contracts

/-- Checks hold in both cases. An open pull request and an outside-base
merge are each insufficient for the original close but accepted by the fault. -/
theorem counterexample : activeRules = { fleet := .acceptsUndelivered } ∧
    r12_08_openPullRequest ∧ r12_08_intermediateOnly :=
  ⟨rfl, Proofs.R12a2.undeliveredOpenExactControl, Proofs.R12a2.undeliveredIntermediateExactControl⟩

#print axioms counterexample

end Engine.V7.RuleRunner.StockCheck08
