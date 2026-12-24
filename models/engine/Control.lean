import Engine.ActiveRules
import Engine.Proofs.R12a.OwnerCertificates

namespace Engine.V7.RuleRunner.Control

open Engine.V7.Contracts

theorem counterexample :
    activeRules = { fleet := .skipsArchitectRecovery } ∧ r12_01_startOwed ∧ r12_01_grantCrash :=
  ⟨rfl, Proofs.R12a.row01.2⟩

#print axioms counterexample

end Engine.V7.RuleRunner.Control
