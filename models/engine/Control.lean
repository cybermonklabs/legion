import Engine.ActiveRules
import Engine.Proofs.R9.LateDrainCausal

namespace Engine.V7.RuleRunner.Control

open Engine.V7.Contracts.Proofs.R9

theorem counterexample : FrozenLateDutyPair activeRules :=
  pairedFrozenLateDutyControl (OpaqueMerge.initial ⟨⟨0⟩, ⟨0⟩⟩ ⟨⟨0⟩, []⟩)

#print axioms counterexample

end Engine.V7.RuleRunner.Control
