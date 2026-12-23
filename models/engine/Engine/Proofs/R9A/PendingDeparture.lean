import Engine.Contracts

namespace Engine.V7.Contracts.Proofs.R9A

open Engine.V6 TimedFleet

private abbrev ordinaryEnd (id : SessionId) : TimedFleet.Event :=
  .base (.engine (.engine (.attemptEnded id)))

private theorem timedBlocksPendingEnd {s t : TimedFleet.State} {p id ticket}
    (pending : s.pending id ticket) (move : TimedFleet.Step s p (ordinaryEnd id) t) : False := by
  cases move
  obtain ⟨attempt, stored, running⟩ : ∃ a, s.fleet.engine.world.daemon.attempts id = some a ∧ a.phase = .running := by
    assumption
  have same : attempt = ⟨ticket.key, ticket.role, .pending⟩ :=
    Option.some.inj (stored.symm.trans pending.2.2)
  subst attempt
  cases running

/-- Ordinary end consumes a running session, not a pending ticket. A
tracked reconnect route cannot bypass that distinction. -/
theorem pendingRejectsOrdinaryEnd {s t : RuleRunner.State} {p id ticket}
    (pending : s.fleet.pending id ticket) :
    ¬ RuleRunner.Step Original s p (.fleet (ordinaryEnd id)) t ∧
    ¬ RuleRunner.Step Original s p (.gap (.fleet (ordinaryEnd id))) t := by
  constructor
  · intro move
    cases move with
    | fleet => exact timedBlocksPendingEnd pending (Audit.originalStep (by assumption))
    | admission =>
      cases ‹AdmissionControls.MoveWith _ _ _ _ _› with
      | native actual => exact timedBlocksPendingEnd pending actual
      | observed actual => cases actual
      | _ => contradiction
    | parent =>
      rcases ParentCapacityControls.originalMoves ‹ParentCapacityControls.MoveWith _ _ _ _ _› with actual | ⟨_, observed⟩
      · exact timedBlocksPendingEnd pending actual
      · cases observed
  · intro move
    cases move
    cases ‹GapControls.Step _ _ _ _ _›
    exact timedBlocksPendingEnd pending (by assumption)

#print axioms pendingRejectsOrdinaryEnd

end Engine.V7.Contracts.Proofs.R9A
