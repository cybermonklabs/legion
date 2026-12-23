import Engine.ActiveRules
import Engine.Proofs.R12a2.DirectWorking

namespace Engine.V7.RuleRunner.Control

open Engine.V7.Contracts

/-- The same Ready frame starts the architect only after the original
reserves a slot. This control takes the unchanged original theorem. -/
theorem counterexample (original : CertifiedOriginal Temporal DirectWorking) :
    activeRules = { admission := .startsWithoutReservation } ∧ r12_10_directWorking :=
  ⟨rfl, Proofs.R12a2.directWorkingOfOriginal original⟩

#print axioms counterexample

end Engine.V7.RuleRunner.Control
