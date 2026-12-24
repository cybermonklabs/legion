import Engine.Contracts

namespace Engine.V7.Contracts.Proofs.R9A

open Engine.V6 TimedFleet

private theorem notSentFromLabel {rules : Rules} {r : Runner rules} {n id key}
    (label : timedEvent (r.event n) = none) : ¬ StartSent r n id key := by
  intro sent
  have seen : timedEvent (r.event n) = some (.send id) := sent.1
  rw [label] at seen
  cases seen

private theorem queueExpiresExactly {rules : Rules} {s t : RuleRunner.State} {p id}
    (move : RuleRunner.Step rules s p (.queueExpired id) t) :
    ∃ ticket, PendingStart s id ticket ∧ s.fleet.fleet.startsOpen ∧ ticket.dueAt ≤ s.fleet.now ∧
      t.fleet.fleet.engine.failures id = some .queueExpired ∧
      (world t).daemon.attempts id = some ⟨ticket.key, ticket.role, .ended⟩ := by
  obtain ⟨_, ticket, pending, unsent, due, after⟩ := move.queueExpiry
  have openGate : s.fleet.fleet.startsOpen := by cases move; assumption
  refine ⟨ticket, ⟨pending.1, unsent, pending.2.1, pending.2.2⟩, openGate, due, ?_, ?_⟩
  · rw [after]
    simp [NativeTiming.expireQueue, TimedFleet.State.afterFailure, put]
  · change t.fleet.fleet.engine.world.daemon.attempts id = _
    rw [after]
    simp [NativeTiming.expireQueue, TimedFleet.State.afterFailure, put]

/-- Expiry before sending has a conclusive, distinct queue-failure result. -/
theorem observedQueueExpiryWritesExactOutcome (r : Runner Original) (input : InputTrace)
    (n id : Nat) (expired : (project r input).queueExpired n id) :
    ∃ ticket, PendingStart (r.state n) id ticket ∧ (fleet (r.state n)).startsOpen ∧
      ticket.dueAt ≤ (timed (r.state n)).now ∧ (fleet (r.state (n+1))).engine.failures id = some .queueExpired ∧
      (world (r.state (n+1))).daemon.attempts id = some ⟨ticket.key, ticket.role, .ended⟩ :=
  queueExpiresExactly ((projectedQueueExpiry r input n id).mp expired).2

#print axioms observedQueueExpiryWritesExactOutcome

theorem queueExpirySettlesUnsent (r : Runner Original) (input : InputTrace) (n id : Nat)
    (expired : (project r input).queueExpired n id) :
    ∃ ticket, PendingStart (r.state n) id ticket ∧ StartSettled r (project r input) n id ticket := by
  obtain ⟨label, move⟩ := (projectedQueueExpiry r input n id).mp expired
  obtain ⟨ticket, pending, openGate, due, failed, ended⟩ := queueExpiresExactly move
  have noSend : ¬ StartSent r n id ticket.key := notSentFromLabel (by rw [label]; rfl)
  exact ⟨ticket, pending, Or.inr (Or.inl ⟨Or.inr (Or.inr
    ⟨openGate, pending.2.1, due, expired, by rw [failed]; decide, ended⟩), noSend⟩)⟩

/-- An authorized cancellation settles the exact unsent ticket, not a runtime failure. -/
theorem cancellationSettlesUnsent (r : Runner Original) (input : InputTrace) (n id : Nat)
    (cancelled : (project r input).cancelledStart n id) :
    ∃ ticket, PendingStart (r.state n) id ticket ∧ StartSettled r (project r input) n id ticket := by
  obtain ⟨issue, event⟩ := cancelled
  have move := (r.nativeStepAt n _ event (by intro a impossible; cases impossible)).drainEffect
  obtain ⟨_, _, _, _, ⟨ticket, pending, _⟩, obsolete, _⟩ := move.cancelledStartExactly
  have noSend : ¬ StartSent r n id ticket.key := notSentFromLabel (by rw [event]; rfl)
  have noDebt : StartNoLongerOwed r (project r input) n id ticket.key := Or.inr (Or.inr ⟨issue, event⟩)
  exact ⟨ticket, ⟨pending.1, move.cancelledStartUnsent, pending.2.1, pending.2.2⟩,
    Or.inr (Or.inl ⟨Or.inr (Or.inl ⟨noDebt, obsolete⟩), noSend⟩)⟩

private theorem receivedAttempt {before after : World} {id : SessionId} {ticket : StartClock}
    (move : Move before .daemon (.receiveRunning id) after)
    (pending : before.daemon.attempts id = some ⟨ticket.key, ticket.role, .pending⟩) :
    after.daemon.attempts id = some ⟨ticket.key, ticket.role, .running⟩ := by
  cases move
  expose_names
  have exactAttempt := Option.some.inj (intent.symm.trans pending)
  subst_vars
  simp [put]

private theorem readySettlesExactly {rules : Rules} {s t : RuleRunner.State} {p id}
    (move : RuleRunner.Step rules s p (.acceptReady id) t) :
    ∃ ticket, (timed s).pending id ticket ∧ (timed s).sent id = some () ∧
      (world t).daemon.attempts id = some ⟨ticket.key, ticket.role, .running⟩ := by
  cases move
  expose_names
  refine ⟨ticket, pending, sent, ?_⟩
  have exactAttempt := receivedAttempt receives pending.2.2
  by_cases worker : ticket.role = .worker <;> simpa [NativeTiming.acceptReady, worker] using exactAttempt

/-- A ready handler settles the exact sent ticket as running, not merely buffered. -/
theorem readyReceiptSettlesSent (r : Runner Original) (input : InputTrace) (n id : Nat)
    (taken : r.event n = .acceptReady id) :
    ∃ ticket, (timed (r.state n)).pending id ticket ∧ StartSettled r (project r input) n id ticket := by
  obtain ⟨ticket, pending, sent, running⟩ :=
    readySettlesExactly (r.nativeStepAt n _ taken (by intro a impossible; cases impossible))
  have seen : Seen r n (.connected id) := by change timedEvent (r.event n) = _; rw [taken]; rfl
  exact ⟨ticket, pending, Or.inl ⟨seen, sent, pending.2.1, running⟩⟩

private theorem recoveredSettlesExactly {rules : Rules} {s t : RuleRunner.State} {p id}
    (move : RuleRunner.Step rules s p (.recoverReady id) t) :
    ∃ ticket, (timed s).pending id ticket ∧ (timed s).sent id = some () ∧
      (world t).daemon.attempts id = some ⟨ticket.key, ticket.role, .running⟩ := by
  cases move
  expose_names
  refine ⟨frame.ticket, live.1, live.2.1, ?_⟩
  have exactAttempt := receivedAttempt receives live.1.2.2
  by_cases worker : frame.ticket.role = .worker <;> simpa [NativeTiming.acceptReady, worker] using exactAttempt

/-- Boot recovery applies the original saved ready frame to its exact sent
ticket, even if the clock passed the first-turn deadline while crashed. -/
theorem recoveredReadySettlesSent (r : Runner Original) (input : InputTrace) (n id : Nat)
    (taken : r.event n = .recoverReady id) :
    ∃ ticket, (timed (r.state n)).pending id ticket ∧ StartSettled r (project r input) n id ticket := by
  obtain ⟨ticket, pending, sent, running⟩ :=
    recoveredSettlesExactly (r.nativeStepAt n _ taken (by intro a impossible; cases impossible))
  have seen : Seen r n (.connected id) := by change timedEvent (r.event n) = _; rw [taken]; rfl
  exact ⟨ticket, pending, Or.inl ⟨seen, sent, pending.2.1, running⟩⟩

private theorem retireRoute {label : RuleRunner.Event} {id : SessionId}
    (seen : timedEvent label = some (.retire id)) :
    label = .fleet (.retire id) ∨ label = .gap (.fleet (.retire id)) := by
  cases label <;> try contradiction
  case fleet e => exact Or.inl (congrArg RuleRunner.Event.fleet (Option.some.inj seen))
  case gap e =>
    cases e <;> try contradiction
    exact Or.inr (congrArg (fun action => RuleRunner.Event.gap (.fleet action)) (Option.some.inj seen))
  case acceptReady => cases seen
  case recoverReady => cases seen
  case dutyInput duty attempt => cases duty <;> cases seen
  case duties event =>
    cases event <;> try cases seen
    cases ‹NativeDuties.Duty› <;> cases seen
  case eligibility =>
    simp [timedEvent, RuleRunner.Event.capturedFleet, RuleRunner.EligibilityVerdict.event] at seen

private theorem actualTimedRetires {s t : RuleRunner.State} {p e id}
    (move : RuleRunner.Step Original s p e t) (seen : timedEvent e = some (.retire id)) :
    TimedFleet.Step s.fleet p (.retire id) t.fleet := by
  rcases retireRoute seen with rfl | rfl
  · cases move with
    | fleet => exact Audit.originalStep (by assumption)
    | admission =>
      cases ‹AdmissionControls.MoveWith _ _ _ _ _› with
      | native actual => exact actual
      | observed actual => cases actual
      | _ => contradiction
    | parent =>
      rcases ParentCapacityControls.originalMoves ‹ParentCapacityControls.MoveWith _ _ _ _ _› with actual | ⟨_, o⟩
      · exact actual
      · cases o
  · cases move
    cases ‹GapControls.Step _ _ _ _ _›
    assumption

private theorem retireWritesExactResult {s t : TimedFleet.State} {p id} {ticket : StartClock}
    (move : TimedFleet.Step s p (.retire id) t) (known : s.starts id = some ticket) :
    ¬ s.current ticket.key ∧ t.results id = some (.obsolete s.now) := by
  cases move
  expose_names
  have same := Option.some.inj (pending.1.symm.trans known)
  subst_vars
  exact ⟨obsolete, by simp [put]⟩

theorem observedRetirementRequiresObsoleteRun (r : Runner Original) (n id : Nat) (ticket : StartClock)
    (known : (timed (r.state n)).starts id = some ticket) (seen : Seen r n (.retire id)) :
    ¬ (timed (r.state n)).current ticket.key := by
  have step := r.nativeStepAt n (r.event n) rfl (by
    intro action impossible
    change timedEvent (r.event n) = some (.retire id) at seen
    rw [impossible] at seen
    cases seen)
  have original : r.policy n = Original := by simp [Runner.policy]
  rw [original] at step
  exact (retireWritesExactResult (actualTimedRetires step seen) known).1

#print axioms observedRetirementRequiresObsoleteRun

/-- The ordinary, current-view retirement is distinct from receipt,
failure, and the older-attempt repair. It records exact obsolescence. -/
theorem ordinaryRetirementSettlesExactTicket (r : Runner Original) (input : InputTrace)
    (n id : Nat) (ticket : StartClock) (known : (timed (r.state n)).starts id = some ticket)
    (seen : Seen r n (.retire id)) : StartSettled r (project r input) n id ticket := by
  have step := r.nativeStepAt n (r.event n) rfl (by
    intro action impossible
    change timedEvent (r.event n) = some (.retire id) at seen
    rw [impossible] at seen
    cases seen)
  have plain : r.policy n = Original := by simp [Runner.policy]
  rw [plain] at step
  obtain ⟨obsolete, outcome⟩ := retireWritesExactResult (actualTimedRetires step seen) known
  have noSend : ¬ StartSent r n id ticket.key := by
    intro sent
    have almost : timedEvent (r.event n) = some (.send id) := sent.1
    change timedEvent (r.event n) = some (.retire id) at seen
    rw [seen] at almost
    cases almost
  exact Or.inr (Or.inl ⟨Or.inr (Or.inl ⟨Or.inl obsolete, outcome⟩), noSend⟩)

#print axioms ordinaryRetirementSettlesExactTicket

/-- An actual older-epoch retirement settles the exact pending ticket,
whether it was sent or was still in the local queue. -/
theorem olderRetirementSettlesExactTicket (r : Runner Original) (input : InputTrace) (n id : Nat)
    (ticket : StartClock) (pending : (timed (r.state n)).pending id ticket)
    (taken : r.event n = .retireOlder id) : StartSettled r (project r input) n id ticket := by
  have move := r.nativeStepAt n _ taken (by intro a impossible; cases impossible)
  obtain ⟨_, attempt, row, read, rowAt, older, _, after⟩ := move.retireOlderEffect
  have same : attempt = ⟨ticket.key, ticket.role, .pending⟩ := Option.some.inj (read.symm.trans pending.2.2)
  subst attempt
  have oldRun : ticket.key.epoch < row.row.basis.epoch := by
    rcases older with earlier | stale
    · exact earlier
    · cases stale.2.1
  have noLonger : StartNoLongerOwed r (project r input) n id ticket.key := by
    apply Or.inl
    rintro ⟨x, found, key, _⟩
    have sameRow := Option.some.inj (found.symm.trans rowAt)
    subst x
    have sameEpoch : ticket.key.epoch = row.row.basis.epoch := congrArg EscalationKey.epoch key
    exact (Nat.ne_of_lt oldRun) sameEpoch
  have obsolete : (timed (r.state (n + 1))).results id = some (.obsolete (timed (r.state n)).now) := by
    change (r.state (n + 1)).fleet.results id = _
    rw [after]
    exact (NativeTiming.retireOlderExactly _ _ ⟨ticket.key, ticket.role, .pending⟩).2.1
  have noSend : ¬ StartSent r n id ticket.key := notSentFromLabel (by rw [taken]; rfl)
  exact Or.inr (Or.inl ⟨Or.inr (Or.inl ⟨noLonger, obsolete⟩), noSend⟩)

/-- Processing the exact authorized stop feed settles a pending older ticket
with an obsolete result, regardless of its previous sent bit. -/
theorem stopReceiptSettlesExactTicket (r : Runner Original) (input : InputTrace) (n id : Nat)
    (ticket : StartClock) (stop : StopReceipt) (pending : (timed (r.state n)).pending id ticket)
    (retires : NativeTiming.retires stop ⟨ticket.key, ticket.role, .pending⟩)
    (invalidated : StartNoLongerOwed r (project r input) n id ticket.key)
    (taken : r.event n = .applyStop stop) : StartSettled r (project r input) n id ticket := by
  have step := r.nativeStepAt n _ taken (by intro a impossible; cases impossible)
  have original : r.policy n = Original := by simp [Runner.policy]
  rw [original] at step
  obtain ⟨_, _, after, _⟩ := step.appliesStopReceipt
  have obsolete : (timed (r.state (n + 1))).results id = some (.obsolete (timed (r.state n)).now) := by
    change (r.state (n + 1)).fleet.results id = _
    rw [after]
    simp [NativeTiming.applyStop, pending.2.2, retires]
  have noSend : ¬ StartSent r n id ticket.key := notSentFromLabel (by rw [taken]; rfl)
  exact Or.inr (Or.inl ⟨Or.inr (Or.inl ⟨invalidated, obsolete⟩), noSend⟩)

#print axioms stopReceiptSettlesExactTicket

#print axioms olderRetirementSettlesExactTicket
#print axioms recoveredReadySettlesSent
#print axioms readyReceiptSettlesSent

#print axioms queueExpirySettlesUnsent
#print axioms cancellationSettlesUnsent

end Engine.V7.Contracts.Proofs.R9A
