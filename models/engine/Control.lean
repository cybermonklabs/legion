import Engine.ActiveRules
import Engine.Proofs.R12b2.DeadlineActivity

namespace Engine.V7.RuleRunner.Control

open Contracts Engine.V7.Proofs.R12b2.DeadlineActivity

/-- The selected eligibility update moves an old obligation deadline in
an actual booted, causally fitted, fair run. -/
theorem counterexample :
    ∃ bad : Runner activeRules, ∃ input, Boots bad ∧ CausalInputs bad input ∧ Temporal bad ∧
      bad.originalUntil = 0 ∧ ¬ Deadlines bad (project bad input) := by
  obtain ⟨_, bad, _, boot, _, fitted, _, fair, fixed,
    _, _, _, _, _, _, _, _, _, _, _, _, _, fails⟩ :=
    matchedDeadlineActivity (OpaqueMerge.initial ⟨⟨0⟩, ⟨0⟩⟩ ⟨⟨0⟩, []⟩)
  exact ⟨bad, _, boot, fitted, fair, fixed, fails⟩

#print axioms counterexample

end Engine.V7.RuleRunner.Control
