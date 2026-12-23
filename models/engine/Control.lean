import Engine.ActiveRules
import Engine.Proofs.R12b2.NoticeFair

namespace Engine.V7.RuleRunner.Control

open Contracts Contracts.Proofs.R12b2

/-- The selected notice reaches the controller rather than the parent
architect in an actual booted, causally fitted, fair run. -/
theorem counterexample :
    ∃ bad : Runner activeRules, ∃ input, Boots bad ∧ CausalInputs bad input ∧ Temporal bad ∧
      bad.originalUntil = 0 ∧ ¬ (r9B bad (project bad input) ∧ RouteNotice bad) := by
  obtain ⟨_, bad, _, _, fair, _, boot, fixed, _, fitted, _, _, _, _, _, _, _, _, fails⟩ :=
    matchedNoticeContinuation (OpaqueMerge.initial ⟨⟨0⟩, ⟨0⟩⟩ ⟨⟨0⟩, []⟩)
  exact ⟨bad, _, boot, fitted, fair, fixed, fails⟩

#print axioms counterexample

end Engine.V7.RuleRunner.Control
