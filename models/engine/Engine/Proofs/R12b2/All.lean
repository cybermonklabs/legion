import Engine.Proofs.R12b2.DeadlineActivity
import Engine.Proofs.R12b2.WorkInputs
import Engine.Proofs.R12b2.NoticeFair
import Engine.Proofs.R12b2.Cascade
import Engine.Proofs.R12b2.ControlPreflight

namespace Engine.V7.RuleRunner.NumericPreflight

open Contracts Engine.V7.Proofs.R12b2.DeadlineActivity Engine.V7.Proofs.R12b2.WorkTail
open Contracts.Proofs.R12b2 Engine.V7.Proofs.R12b2.Cascade

private def rules21 : Rules := { fleet := .restartsDeadlineOnActivity }
private def rules22 : Rules := { fleet := .acceptsUnapprovedLateReport }
private def rules23 : Rules := { fleet := .sendsIssueNoticeToController }
private def rules25 : Rules := { fleet := .stopsParentOnly }

theorem row21 :
    ∃ bad : Runner rules21, ∃ input, Boots bad ∧ CausalInputs bad input ∧ Temporal bad ∧
      bad.originalUntil = 0 ∧ ¬ Deadlines bad (project bad input) := by
  obtain ⟨_, bad, _, boot, _, fitted, _, fair, fixed,
    _, _, _, _, _, _, _, _, _, _, _, _, _, fails⟩ :=
    matchedDeadlineActivity (OpaqueMerge.initial ⟨⟨0⟩, ⟨0⟩⟩ ⟨⟨0⟩, []⟩)
  exact ⟨bad, _, boot, fitted, fair, fixed, fails⟩

theorem row22 :
    ∃ bad : Runner rules22, ∃ input, Boots bad ∧ CausalInputs bad input ∧ Temporal bad ∧
      bad.originalUntil = 0 ∧ ¬ WorkRecord bad (project bad input) := by
  obtain ⟨pair, _, _, _, _, fails⟩ :=
    matchedLateReportEffects (OpaqueMerge.initial ⟨⟨0⟩, ⟨0⟩⟩ ⟨⟨0⟩, []⟩)
  exact ⟨pair.bad, workScript .report, pair.badBoot, pair.badInputs, pair.fairBad, pair.fixedFault, fails⟩

theorem row23 :
    ∃ bad : Runner rules23, ∃ input, Boots bad ∧ CausalInputs bad input ∧ Temporal bad ∧
      bad.originalUntil = 0 ∧ ¬ (r9B bad (project bad input) ∧ RouteNotice bad) := by
  obtain ⟨_, bad, _, _, fair, _, boot, fixed, _, fitted, _, _, _, _, _, _, _, _, fails⟩ :=
    matchedNoticeContinuation (OpaqueMerge.initial ⟨⟨0⟩, ⟨0⟩⟩ ⟨⟨0⟩, []⟩)
  exact ⟨bad, _, boot, fitted, fair, fixed, fails⟩

theorem row25 :
    ∃ bad : Runner rules25, ∃ input, Boots bad ∧ CausalInputs bad input ∧ Temporal bad ∧
      bad.originalUntil = 0 ∧
      ¬ (singleOwnership bad ∧ r9B bad (project bad input) ∧ ParentStop bad ∧ Retirement bad (project bad input)) := by
  obtain ⟨pair, _, _, _, _, _, _, _, _, _, _, _, fails⟩ :=
    matchedParentOnlyViolation (OpaqueMerge.initial ⟨⟨0⟩, ⟨0⟩⟩ ⟨⟨0⟩, []⟩)
  exact ⟨pair.bad, _, pair.badBoot, pair.badInputs, pair.badFair, pair.fixed, fails⟩

#print axioms row21
#print axioms row22
#print axioms row23
#print axioms row25

end Engine.V7.RuleRunner.NumericPreflight
