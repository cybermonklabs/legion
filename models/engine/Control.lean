import Engine.ActiveRules
import Engine.Proofs.R12a2.DirectWorkingOriginal

namespace Engine.V7.RuleRunner.Control

open Engine.V7.Contracts

theorem counterexample : activeRules = { admission := .startsWithoutReservation } ∧ r12_10_directWorking :=
  ⟨rfl, Proofs.R12a2.certifiedDirectWorkingControl⟩

#print axioms counterexample

end Engine.V7.RuleRunner.Control
