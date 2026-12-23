import Engine.ActiveRules
import Engine.Proofs.R12a.Row06

namespace Engine.V7.RuleRunner.Control

open Engine.V7.Contracts

theorem counterexample (start : R9A) (duties : R9B) :
    r12_06_oldParent activeRules := by
  have active : activeRules = Proofs.R12a.staleParentRules := rfl
  rw [active]
  exact (Proofs.R12a.row06OfR9 start duties).2.2.2

#print axioms counterexample

end Engine.V7.RuleRunner.Control
