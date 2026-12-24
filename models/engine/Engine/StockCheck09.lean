import Engine.ActiveRules
import Engine.Proofs.R12a2.OwnerCertificates

namespace Engine.V7.RuleRunner.StockCheck09

open Engine.V7.Contracts

theorem counterexample :
    activeRules = { admission := .ignoresGrantRevision } ∧ r12_09_staleGrant activeRules ∧ r12_09_lastSlot :=
  ⟨rfl, Proofs.R12a2.row09.2⟩

#print axioms counterexample

end Engine.V7.RuleRunner.StockCheck09
