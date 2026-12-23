import Engine.ActiveRules
import Engine.Proofs.R12b2.Cascade

namespace Engine.V7.RuleRunner.Control

open Contracts Engine.V7.Proofs.R12b2.Cascade

/-- The selected parent-only stop leaves the live child untouched at the
parent commit in the actual fair, causally matched history. -/
theorem counterexample :
    ∃ bad : Runner activeRules, ∃ input, Boots bad ∧ CausalInputs bad input ∧ Temporal bad ∧
      bad.originalUntil = 0 ∧
      ¬ (singleOwnership bad ∧ r9B bad (project bad input) ∧ ParentStop bad ∧ Retirement bad (project bad input)) := by
  obtain ⟨pair, _, _, _, _, _, _, _, _, _, _, _, fails⟩ :=
    matchedParentOnlyViolation (OpaqueMerge.initial ⟨⟨0⟩, ⟨0⟩⟩ ⟨⟨0⟩, []⟩)
  exact ⟨pair.bad, _, pair.badBoot, pair.badInputs, pair.badFair, pair.fixed, fails⟩

#print axioms counterexample

end Engine.V7.RuleRunner.Control
