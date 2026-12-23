import Engine.ActiveRules
import Engine.Proofs.R12b2.WorkInputs

namespace Engine.V7.RuleRunner.Control

open Contracts Engine.V7.Proofs.R12b2.WorkTail

/-- The selected late-report fault violates the unchanged work property on
an actual booted, causally fitted, fair run. The full row additionally
needs the universal certificate for the original runner. -/
theorem counterexample :
    ∃ bad : Runner activeRules, ∃ input, Boots bad ∧ CausalInputs bad input ∧ Temporal bad ∧
      bad.originalUntil = 0 ∧ ¬ WorkRecord bad (project bad input) := by
  obtain ⟨pair, _, _, _, _, fails⟩ :=
    matchedLateReportEffects (OpaqueMerge.initial ⟨⟨0⟩, ⟨0⟩⟩ ⟨⟨0⟩, []⟩)
  exact ⟨pair.bad, workScript .report, pair.badBoot, pair.badInputs, pair.fairBad, pair.fixedFault, fails⟩

#print axioms counterexample

end Engine.V7.RuleRunner.Control
