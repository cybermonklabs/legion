import Engine.Contracts

namespace Engine.V7.Contracts.Proofs.R9A

open Engine.V6 TimedFleet

private theorem regularIgnoresPending {s : TimedFleet.State} {e : Fleet.Action} {id : SessionId} {ticket : StartClock}
    (allowed : TimedFleet.regular e) (guard : s.baseGuard e) (pending : s.pending id ticket) : ¬ fleetTouch id e := by
  cases e with
  | engine action =>
    cases action <;> try exact (fun h => h)
    case failedAttempt => exact False.elim (show False from allowed)
    case retryArchitect => exact False.elim (show False from allowed)
    case workerIntent => exact False.elim (show False from allowed)
    case engine e =>
      cases e <;> try exact (fun h => h)
      case intent => exact False.elim (show False from allowed)
      case receiveRunning => exact False.elim (show False from allowed)
      case attemptEnded other =>
        intro exactId
        change other = id at exactId
        subst other
        obtain ⟨attempt, found, running⟩ := guard
        have same := Option.some.inj (found.symm.trans pending.2.2)
        rw [same] at running
        cases running
  | _ => exact fun impossible => impossible

/-- The exact timed actions that may take a pending ticket out of the
queue. An ordinary attempt-end action is not one of them. -/
def TimedPendingExit (id : SessionId) (e : TimedFleet.Event) : Prop :=
  e = .connected id ∨ e = .timeout id ∨ e = .runtimeRefused id ∨ e = .retire id

private theorem updatedFailureKeepsOtherPending {s : TimedFleet.State} {used id : SessionId} {ticket other : StartClock}
    {why : FailureCause} {result : StartResult} (before : s.pending id ticket) (different : id ≠ used) :
    ({ s with fleet := s.afterFailure used other why, results := put s.results used (some result) } : TimedFleet.State).pending id ticket := by
  refine ⟨before.1, ?_, ?_⟩
  · simpa [put, different] using before.2.1
  · simpa [TimedFleet.State.afterFailure, put, different] using before.2.2

/-- Timed steps either retain the same pending ticket or carry the exact
settling label. This is an edge statement, not a fairness premise. -/
theorem timedPendingOrExit {s t : TimedFleet.State} {p e id ticket} (step : TimedFleet.Step s p e t)
    (before : s.pending id ticket) : t.pending id ticket ∨ TimedPendingExit id e := by
  have frames {next : Fleet.State} {event : Fleet.Action} {p : Part}
      (move : Fleet.Step s.fleet p event next) (untouched : ¬ fleetTouch id event) :
      next.engine.world.daemon.attempts id = some ⟨ticket.key, ticket.role, .pending⟩ :=
    (fleetFramesAttempt move untouched).trans before.2.2
  cases step <;> try exact Or.inl before
  case base =>
    expose_names
    simp only [TimedFleet.State.pending, TimedFleet.afterBaseFleet,
      (TimedFleet.afterBaseClockAndStarts _ _ _).2, TimedFleet.afterBaseResults]
    exact Or.inl ⟨before.1, before.2.1, frames move (regularIgnoresPending allowed guard before)⟩
  case start key target next move due unique fresh unanswered =>
    by_cases same : id = target
    · subst target; cases before.1.symm.trans fresh
    · exact Or.inl ⟨by simpa [put, same] using before.1, before.2.1, frames move (Ne.symm same)⟩
  case worker key target next move fresh unanswered =>
    by_cases same : id = target
    · subst target; cases before.1.symm.trans fresh
    · exact Or.inl ⟨by simpa [put, same] using before.1, before.2.1, frames move (Ne.symm same)⟩
  case send target clock next pending move =>
    exact Or.inl ⟨before.1, before.2.1, frames move (fun h => h)⟩
  case connected target clock next pending sent move =>
    by_cases same : id = target
    · subst target; exact Or.inr (Or.inl rfl)
    · exact Or.inl ⟨before.1, by simpa [put, same] using before.2.1, frames move (Ne.symm same)⟩
  case timeout target clock pending due =>
    by_cases same : id = target
    · subst target; exact Or.inr (Or.inr (Or.inl rfl))
    · exact Or.inl (updatedFailureKeepsOtherPending before same)
  case runtimeRefused target clock pending sent =>
    by_cases same : id = target
    · subst target; exact Or.inr (Or.inr (Or.inr (Or.inl rfl)))
    · exact Or.inl (updatedFailureKeepsOtherPending before same)
  case retire target clock next pending obsolete move =>
    by_cases same : id = target
    · subst target; exact Or.inr (Or.inr (Or.inr (Or.inr rfl)))
    · exact Or.inl ⟨before.1, by simpa [put, same] using before.2.1, frames move (Ne.symm same)⟩
  case beginRelease _ _ _ _ move => exact Or.inl ⟨before.1, before.2.1, frames move (fun h => h)⟩
  case finishRelease _ _ _ _ move => exact Or.inl ⟨before.1, before.2.1, frames move (fun h => h)⟩

#print axioms TimedPendingExit
#print axioms timedPendingOrExit

end Engine.V7.Contracts.Proofs.R9A
