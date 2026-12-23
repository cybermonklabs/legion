import Engine.ActiveRules
import Engine.Proofs.R12b2.StaleStart

namespace Engine.V7.RuleRunner.Control

open Contracts Engine.V7.Proofs.R12b2

/-- The selected epoch bypass admits the actual send of an old stamped intent. -/
theorem counterexample : r12_26_oldFleetEffect activeRules :=
  exactNativeStaleSend (OpaqueMerge.initial ⟨⟨0⟩, ⟨0⟩⟩ ⟨⟨0⟩, []⟩)

#print axioms counterexample

end Engine.V7.RuleRunner.Control
