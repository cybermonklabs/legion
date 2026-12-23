import Engine.ActiveRules
import Engine.Proofs.R12a.GrantCrash

namespace Engine.V7.RuleRunner.Control

open Engine.V7.Contracts

theorem counterexample (original : R9A) :
    activeRules = { fleet := .skipsArchitectRecovery } ∧ r12_01_startOwed ∧ r12_01_grantCrash :=
  ⟨rfl, (Proofs.R12a.StartFork.row01OfR9A original).2⟩

#print axioms counterexample

end Engine.V7.RuleRunner.Control
