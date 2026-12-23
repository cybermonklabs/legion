import Engine.Contracts

namespace Engine.V7.Contracts.Ownership

open Engine.V6 TimedFleet

private abbrev askCommit (id : Nat) : TimedFleet.Event := .base (.engine (.engine (.commitAsk id)))

private theorem timedAskStep {s t : TimedFleet.State} {p id}
    (edge : TimedFleet.Step s p (askCommit id) t) :
    ∃ ask, (NativeDrain.world s).agents.personAskIntents id = some ask ∧
      (NativeDrain.world t).dispatch.personAsks id = some ask := by
  cases edge
  cases ‹Fleet.Step _ _ _ _›
  cases ‹V7.Step _ _ _ _›
  cases ‹Move _ _ _ _›
  refine ⟨_, by assumption, ?_⟩
  simp [TimedFleet.afterBaseFleet, NativeDrain.world, put]

private theorem observedAskImpossible {s t : TimedFleet.State} {id}
    (observed : AdmissionControls.DispatchObservation s (askCommit id) t) : False := by
  cases observed

private theorem fleetAskStep {s t : RuleRunner.State} {p id}
    (edge : RuleRunner.Step Original s p (.fleet (askCommit id)) t) :
    TimedFleet.Step s.fleet p (askCommit id) t.fleet := by
  cases edge
  case fleet => exact Audit.originalStep (by assumption)
  case admission =>
    cases ‹AdmissionControls.MoveWith _ _ _ _ _›
    · assumption
    · exact (observedAskImpossible (by assumption)).elim
    all_goals contradiction
  case parent =>
    rcases ParentCapacityControls.originalMoves (by assumption) with actual | ⟨_, observed⟩
    · exact actual
    · exact (observedAskImpossible observed).elim

private theorem capturedAskStep {s t : RuleRunner.State} {p e id}
    (move : RuleRunner.Step Original s p e t) (label : e.capturedFleet = some (askCommit id)) :
    TimedFleet.Step s.fleet p (askCommit id) t.fleet := by
  have tag : e = .fleet (askCommit id) ∨ e = .gap (.fleet (askCommit id)) := by
    cases e <;> try (solve | cases label)
    case fleet => exact Or.inl (congrArg RuleRunner.Event.fleet (Option.some.inj label))
    case gap =>
      cases ‹GapControls.Event› <;> try (solve | cases label)
      exact Or.inr (congrArg (fun a => RuleRunner.Event.gap (.fleet a)) (Option.some.inj label))
    all_goals cases ‹RuleRunner.EligibilityVerdict› <;> cases label
  rcases tag with rfl | rfl
  · exact fleetAskStep move
  · cases move
    cases ‹GapControls.Step _ _ _ _ _›
    assumption

theorem appliedAskHasAuthor (r : Runner Original) (n issue id : Nat)
    (applied : AppliedFleetEffect r n issue id .personAsk) :
    ∃ ask, (world (r.state n)).agents.personAskIntents id = some ask ∧ ask.key.issue = issue := by
  have h := applied
  simp only [AppliedFleetEffect, reduceCtorEq, false_and, true_and, false_or, or_false, exists_false] at h
  obtain ⟨ask, _, stored, belongs, label⟩ := h
  have edge := r.nativeStepAt n _ rfl (by intro a sender; rw [sender] at label; cases label)
  have original : r.policy n = Original := by simp [Runner.policy]
  rw [original] at edge
  obtain ⟨actual, intent, produced⟩ := timedAskStep (capturedAskStep edge label)
  have exactAsk := Option.some.inj (produced.symm.trans stored)
  subst actual
  exact ⟨ask, intent, belongs⟩

#print axioms appliedAskHasAuthor

end Engine.V7.Contracts.Ownership
