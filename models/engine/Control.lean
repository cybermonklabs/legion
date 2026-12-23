import Engine.ActiveRules
import Engine.Proofs.R12a2.Capacity
import Engine.Proofs.R12a2.StaleGrant

namespace Engine.V7.RuleRunner.Control

open Engine.V7.Contracts

/-- The active fault accepts the obsolete reservation. The last-slot
comparison separately removes the capacity check, with the same original. -/
theorem counterexample (original : CertifiedOriginal Temporal GrantProgress) :
    activeRules = { admission := .ignoresGrantRevision } ∧
    r12_09_staleGrant activeRules ∧ r12_09_lastSlot :=
  ⟨rfl, Proofs.R12a2.staleGrantOfOriginal original, Proofs.R12a2.lastSlotOfGrantProgress original⟩

#print axioms counterexample

end Engine.V7.RuleRunner.Control
