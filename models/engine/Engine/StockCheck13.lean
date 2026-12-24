import Engine.ActiveRules
import Engine.Proofs.R12a2.OwnerCertificates

namespace Engine.V7.RuleRunner.StockCheck13

open Engine.V7.Contracts

theorem counterexample : activeRules = { fleet := .skipsReleaseDrain } ∧
    r12_13_undrainedPause activeRules ∧ r12_13_repeatedRelease activeRules ∧ r12_13_staleCompletion :=
  ⟨rfl, Proofs.R12a2.row13.2⟩

#print axioms counterexample

end Engine.V7.RuleRunner.StockCheck13
