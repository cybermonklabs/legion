import Engine.Proofs.R9A.TimedPendingExit

namespace Engine.V7.Contracts.Proofs.R9A

open Engine.V6 TimedFleet

private def PendingAt (s : RuleRunner.State) (id : SessionId) (ticket : StartClock) : Prop := s.fleet.pending id ticket

/-- An exact local cause of departure from pending. Transport-only steps,
release transitions, and unrelated writes are not departures. -/
def PendingExit (id : SessionId) (ticket : StartClock) (e : RuleRunner.Event) : Prop :=
  (∃ timed, timedEvent e = some timed ∧ TimedPendingExit id timed) ∨
  e = .queueExpired id ∨ e = .retireOlder id ∨
  (∃ stop, e = .applyStop stop ∧ NativeTiming.retires stop ⟨ticket.key, ticket.role, .pending⟩) ∨
  ∃ issue, e = .drain (.cancelStart issue id)

private theorem viaTimed {s t : RuleRunner.State} {p e a id ticket}
    (move : TimedFleet.Step s.fleet p a t.fleet) (label : timedEvent e = some a)
    (before : PendingAt s id ticket) : PendingAt t id ticket ∨ PendingExit id ticket e := by
  rcases timedPendingOrExit move before with kept | exited
  · exact Or.inl kept
  · exact Or.inr (Or.inl ⟨a, label, exited⟩)

private theorem machineReceiveOther {s : TimedFleet.State} {w : World} {reader id : SessionId} {ticket other : StartClock}
    (receives : Move (NativeDrain.world s) .daemon (.receiveRunning reader) w) (before : s.pending id ticket)
    (distinct : id ≠ reader) : (NativeTiming.acceptReady s reader other w).pending id ticket := by
  have prior : (NativeDrain.world s).daemon.attempts id = some ⟨ticket.key, ticket.role, .pending⟩ := before.2.2
  have remains : w.daemon.attempts id = some ⟨ticket.key, ticket.role, .pending⟩ := by
    cases receives
    simpa [put, distinct] using prior
  unfold NativeTiming.acceptReady
  split <;> exact ⟨before.1, by simpa [put, distinct] using before.2.1, remains⟩

private theorem finalizationKeepsPending {flag s t f next p event id ticket}
    (move : NativeFinalization.StepWith flag s f p event t next) (before : f.pending id ticket) : next.pending id ticket := by
  cases move <;> try exact before
  · unfold NativeFinalization.observeOpenFleet
    split <;> exact before
  · unfold NativeFinalization.recordFleet
    split <;> exact before

private theorem stateStopPending {s : TimedFleet.State} {stop : StopReceipt} {id ticket}
    (before : s.pending id ticket) (unaffected : ¬ NativeTiming.retires stop ⟨ticket.key, ticket.role, .pending⟩) :
    (NativeTiming.applyStop s stop).pending id ticket := by
  refine ⟨before.1, ?_, ?_⟩
  · have found := before.2.2
    change (NativeTiming.applyStop s stop).results id = none
    simp [NativeTiming.applyStop, found, unaffected, before.2.1]
  · exact by simpa only [ite_eq_right unaffected] using
      (NativeTiming.applyStopExactly s stop id ⟨ticket.key, ticket.role, .pending⟩ before.2.2)

private theorem observesSamePending {s t : TimedFleet.State} {e id ticket}
    (move : AdmissionControls.DispatchObservation s e t) (before : s.pending id ticket) : t.pending id ticket := by
  cases move <;> exact before

private theorem originalPending {s t : RuleRunner.State} {p e id ticket}
    (move : RuleRunner.Step Original s p e t) (before : PendingAt s id ticket) :
    PendingAt t id ticket ∨ PendingExit id ticket e := by
  cases move <;> try exact Or.inl before
  case fleet => exact viaTimed (Audit.originalStep (by assumption)) rfl before
  case admission =>
    cases ‹AdmissionControls.MoveWith _ _ _ _ _› <;> first
    | exact viaTimed (by assumption) rfl before
    | exact Or.inl (observesSamePending (by assumption) before)
    | contradiction
  case gap =>
    cases ‹GapControls.Step _ _ _ _ _› <;> try exact Or.inl before
    case native => exact viaTimed (by assumption) rfl before
    case retire =>
      expose_names
      exact Or.inl ((timedPendingOrExit actual before).resolve_right (by simp [TimedPendingExit]))
  case parent =>
    rcases ParentCapacityControls.originalMoves ‹ParentCapacityControls.MoveWith _ _ _ _ _› with actual | ⟨_, observed⟩
    · exact viaTimed actual rfl before
    · exact Or.inl (observesSamePending observed before)
  case acceptReady =>
    expose_names
    by_cases same : id = id_1
    · subst id_1; exact Or.inr (Or.inl ⟨.connected id, rfl, Or.inl rfl⟩)
    · exact Or.inl (machineReceiveOther receives before same)
  case recoverReady =>
    expose_names
    by_cases same : id = id_1
    · subst id_1; exact Or.inr (Or.inl ⟨.connected id, rfl, Or.inl rfl⟩)
    · exact Or.inl (machineReceiveOther receives before same)
  case applyStop =>
    expose_names
    by_cases retires : NativeTiming.retires stop ⟨ticket.key, ticket.role, .pending⟩
    · exact Or.inr (Or.inr (Or.inr (Or.inr (Or.inl ⟨stop, rfl, retires⟩))))
    · exact Or.inl (stateStopPending before retires)
  case expireQueue =>
    expose_names
    by_cases same : id = id_1
    · subst id_1; exact Or.inr (Or.inr (Or.inl rfl))
    · have kept : (NativeTiming.expireQueue s.fleet id_1 ticket_1).pending id ticket := by
        refine ⟨before.1, ?_, ?_⟩
        · simpa [NativeTiming.expireQueue, put, same] using before.2.1
        · simpa [NativeTiming.expireQueue, TimedFleet.State.afterFailure, put, same] using before.2.2
      exact Or.inl kept
  case workerClock =>
    cases ‹NativeWorker.Step _ _ _ _ _ _ _ _ _› <;>
      simp only [RuleRunner.Rules.afterWorkerClock] <;> try exact Or.inl before
    case exhaust =>
      expose_names
      by_cases same : id = id_1
      · subst id_1
        have phase := congrArg Attempt.phase (Option.some.inj (running.symm.trans before.2.2))
        cases phase
      · exact Or.inl ⟨before.1, before.2.1, by simpa [NativeWorker.endAttempt, NativeTiming.mapDaemon, put, same] using before.2.2⟩
  case workerDueSource => cases ‹WorkerDueSource.Step _ _ _ _ _ _ _›; exact Or.inl before
  case replaceSilent =>
    expose_names
    by_cases same : id = attempt
    · subst attempt
      have phase := congrArg Attempt.phase (Option.some.inj (architect.2.symm.trans before.2.2))
      cases phase
    · exact Or.inl ⟨before.1, before.2.1, by simpa [TimedFleet.State.afterFailure, put, same] using before.2.2⟩
  case drain =>
    cases ‹NativeDrain.Step _ _ _ _ _ _› <;> try exact Or.inl before
    case fleet => contradiction
    case cancelStart =>
      expose_names
      by_cases same : id = id_1
      · subst id_1; exact Or.inr (Or.inr (Or.inr (Or.inr (Or.inr ⟨i, rfl⟩))))
      · have prior : (NativeDrain.world s.fleet).daemon.attempts id = some ⟨ticket.key, ticket.role, .pending⟩ := before.2.2
        exact Or.inl ⟨before.1, by simpa [NativeDrain.retireStart, put, same] using before.2.1,
          by simpa [NativeDrain.retireStart, put, same] using prior⟩
    case cancelWorkerReservation => expose_names; cases successor <;> exact Or.inl before
  case dutyInput =>
    cases ‹NativeDuties.DutyIntake _ _ _ _ _ _ _ _ _ _› <;> try exact Or.inl before
    cases ‹NativeDuties.Step _ _ _ _ _ _ _ _›
    cases ‹NativeDuties.Duty› <;> exact Or.inl before
  case trainInput =>
    rcases (‹NativeFinalization.Intake _ _ _ _ _ _›).effectOrUnchanged with actual | ⟨_, rfl⟩
    · exact Or.inl (finalizationKeepsPending actual before)
    · exact Or.inl before
  case duties =>
    cases ‹NativeDuties.Step _ _ _ _ _ _ _ _› <;> try exact Or.inl before
    case delivery => contradiction
    case finalized =>
      expose_names
      have kept := finalizationKeepsPending recorded before
      exact Or.inl kept
  case finalization => exact Or.inl (finalizationKeepsPending (by assumption) before)
  case eligibility =>
    rcases ‹(_ ∧ _) ∨ (_ ∧ _)› with ⟨_, rfl⟩ | ⟨_, rfl⟩
    · cases ‹RuleRunner.EligibilityVerdict› <;> exact viaTimed (Audit.originalStep (by assumption)) rfl before
    · exact Or.inl before
  case creditWrongDelivery => simp [RuleRunner.Rules.creditsWrongDelivery] at *
  case retireOlder =>
    expose_names
    by_cases same : id = id_1
    · subst id_1; exact Or.inr (Or.inr (Or.inr (Or.inl rfl)))
    · refine Or.inl ⟨before.1, ?_, by simpa [NativeTiming.retireOlder, NativeTiming.mapDaemon, put, same] using before.2.2⟩
      by_cases phase : attempt.phase = .pending <;> simpa [NativeTiming.retireOlder, put, same, phase] using before.2.1

/-- The first departure from a durable pending ticket has an exact modeled
cause. A composed transport action cannot alter its pending state. -/
theorem pendingOrExactExit (r : Runner Original) (n : Nat) (id : SessionId) (ticket : StartClock)
    (before : (timed (r.state n)).pending id ticket) :
    (timed (r.state (n + 1))).pending id ticket ∨ PendingExit id ticket (r.event n) := by
  cases tag : r.senderEvent n with
  | some action => exact Or.inl (((r.senderMoveAt n action).mp tag).2.1.symm ▸ before)
  | none =>
    have valid := r.valid n
    rw [tag] at valid
    exact originalPending (by simpa only [Runner.policy, ite_self] using valid.1) before

#print axioms PendingExit
#print axioms pendingOrExactExit

end Engine.V7.Contracts.Proofs.R9A
