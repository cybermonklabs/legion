import Engine.ActiveRules
import Engine.Proofs.R12a.OwnerCertificates

namespace Engine.V7.RuleRunner.Control

open Engine.V7.Contracts

theorem counterexample :
    activeRules = { fleet := .staleParentEffect } ∧ r12_06_oldReport ∧ r12_06_oldRelease ∧
      r12_06_oldParent activeRules :=
  ⟨rfl, Proofs.R12a.row06.2⟩

#print axioms counterexample

end Engine.V7.RuleRunner.Control
