import Engine.ActiveRules
import Engine.Proofs.R12a2.OwnerCertificates

namespace Engine.V7.RuleRunner.StockCheck11

open Engine.V7.Contracts

theorem counterexample :
    activeRules = { fleet := .skipsArchitectRecovery } ∧ r12_11_exhaustedArchitect ∧
      r12_11_childFailure { parent := .dropsChildFailureDuty } ∧
      r12_11_readyThenTimeout { fleet := .ignoresReadyPriority } :=
  ⟨rfl, Proofs.R12a2.row11.2⟩

#print axioms counterexample

end Engine.V7.RuleRunner.StockCheck11
