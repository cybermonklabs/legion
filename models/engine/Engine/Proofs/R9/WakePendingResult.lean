import Engine.Proofs.R9A.FreshStart

namespace Engine.V7.Contracts.Proofs.R9

open Engine.V6 TimedFleet

private theorem nonPendingWriter {s t : TimedFleet.State} {written : SessionId}
    (prior : s.pendingUnanswered)
    (settled : ∀ a, (NativeDuties.world t).daemon.attempts written = some a → a.phase ≠ .pending)
    (other : ∀ j, j ≠ written → (NativeDuties.world t).daemon.attempts j = (NativeDuties.world s).daemon.attempts j ∧
      t.results j = s.results j) : t.pendingUnanswered := by
  intro id a found pending
  by_cases same : id = written
  · subst id
    exact (settled a found pending).elim
  · obtain ⟨attempts, results⟩ := other id same
    rw [attempts] at found
    rw [results]
    exact prior id a found pending

private theorem pendingResultWithPut {s t : TimedFleet.State} {id : SessionId} {a : Attempt}
    (prior : s.pendingUnanswered) (settled : a.phase ≠ .pending)
    (attempts : (NativeDuties.world t).daemon.attempts = put (NativeDuties.world s).daemon.attempts id (some a))
    (results : ∀ j, j ≠ id → t.results j = s.results j) : t.pendingUnanswered := by
  apply nonPendingWriter (written := id) prior
  · intro b found
    rw [attempts] at found
    have written : (some a : Option Attempt) = some b := by simpa [put] using found
    have same : a = b := Option.some.inj written
    subst b
    exact settled
  · intro j different
    rw [attempts, put, ite_eq_right different]
    exact ⟨rfl, results j different⟩

private theorem acceptReadyPreservesPending {f : TimedFleet.State} {w id ticket}
    (receive : Move (NativeDuties.world f) .daemon (.receiveRunning id) w)
    (prior : f.pendingUnanswered) : (NativeTiming.acceptReady f id ticket w).pendingUnanswered := by
  cases receive
  expose_names
  apply pendingResultWithPut (id := id) (a := { a with phase := .running }) prior (by intro impossible; cases impossible)
  · unfold NativeDuties.world NativeTiming.acceptReady
    split <;> rfl
  · intro j different
    simp [NativeTiming.acceptReady, put, different]

private theorem stopPreservesPending (f : TimedFleet.State) (stop : StopReceipt)
    (prior : f.pendingUnanswered) : (NativeTiming.applyStop f stop).pendingUnanswered := by
  intro id a wrote pending
  cases found : (NativeDuties.world f).daemon.attempts id with
  | none =>
    change ((NativeDuties.world f).daemon.attempts id).map _ = some a at wrote
    rw [found] at wrote
    cases wrote
  | some b =>
    rw [NativeTiming.applyStopExactly f stop id b found] at wrote
    by_cases retired : NativeTiming.retires stop b
    · rw [ite_eq_left retired] at wrote
      have eq := Option.some.inj wrote
      rw [← eq] at pending
      cases pending
    · rw [ite_eq_right retired] at wrote
      have eq := Option.some.inj wrote
      subst a
      exact (by simpa [NativeTiming.applyStop, found, retired] using prior id b found pending)

private theorem observedPreservesPending {s t : TimedFleet.State} {e}
    (edge : AdmissionControls.DispatchObservation s e t) (prior : s.pendingUnanswered) : t.pendingUnanswered := by
  cases edge <;> exact prior

private theorem finalizationPreservesPending {flag s t f g p e}
    (edge : NativeFinalization.StepWith flag s f p e t g) (prior : f.pendingUnanswered) : g.pendingUnanswered := by
  cases edge <;> try exact prior
  case observeOpen => unfold NativeFinalization.observeOpenFleet; split <;> exact prior
  case record => unfold NativeFinalization.recordFleet; split <;> exact prior

private theorem typedPreservesPending {s t f g z z' p e} (edge : NativeDuties.Step s f z p e t g z')
    (prior : f.pendingUnanswered) : g.pendingUnanswered := by
  cases edge <;> try exact prior
  case delivery => expose_names; cases duty <;> exact prior
  case finalized =>
    expose_names
    have frame := finalizationPreservesPending recorded prior
    exact frame

private theorem drainPreservesPending {s t f g p e issue} (edge : NativeDrain.Step s f p e t g)
    (identified : e.cutoverIssue = some issue) (prior : f.pendingUnanswered) : g.pendingUnanswered := by
  cases edge <;> try exact prior
  case fleet => cases identified
  case cancelStart =>
    apply pendingResultWithPut prior (by intro impossible; cases impossible) rfl
    intro j different
    simp [NativeDrain.retireStart, put, different]
  case cancelWorkerReservation =>
    unfold NativeDrain.writeWorkerRedecision
    split <;> exact prior

private theorem composedPreservesPending {s t : RuleRunner.State} {p e} (edge : RuleRunner.Step Original s p e t)
    (prior : s.fleet.pendingUnanswered) : t.fleet.pendingUnanswered := by
  cases edge <;> try exact prior
  case fleet => exact pendingUnansweredPreserved (Audit.originalStep (by assumption)) prior
  case admission =>
    cases ‹AdmissionControls.MoveWith _ _ _ _ _› <;> first
      | exact pendingUnansweredPreserved (by assumption) prior
      | exact observedPreservesPending (by assumption) prior
      | (expose_names; cases mutant)
  case gap => expose_names; cases move <;> first | exact prior | exact pendingUnansweredPreserved (by assumption) prior
  case parent =>
    rcases ParentCapacityControls.originalMoves (by assumption) with actual | ⟨_, observed⟩
    · exact pendingUnansweredPreserved actual prior
    · exact observedPreservesPending observed prior
  case acceptReady | recoverReady => exact acceptReadyPreservesPending (by assumption) prior
  case applyStop => exact stopPreservesPending _ _ prior
  case expireQueue =>
    apply pendingResultWithPut prior (by intro impossible; cases impossible) rfl
    intro j different
    change (put s.fleet.results _ (some (.queueExpired s.fleet.now))) j = s.fleet.results j
    rw [put, ite_eq_right different]
  case workerClock =>
    expose_names
    cases move <;> try exact prior
    case exhaust =>
      exact pendingResultWithPut prior (by intro impossible; cases impossible) rfl (fun _ _ => rfl)
  case workerDueSource => expose_names; cases move <;> exact prior
  case replaceSilent => exact pendingResultWithPut prior (by intro impossible; cases impossible) rfl (fun _ _ => rfl)
  case drain => exact drainPreservesPending (by assumption) (by assumption) prior
  case dutyInput => expose_names; cases move <;> first | exact prior | exact typedPreservesPending (by assumption) prior
  case trainInput => expose_names; cases move <;> first | exact prior | exact finalizationPreservesPending (by assumption) prior
  case duties => exact typedPreservesPending (by assumption) prior
  case finalization => exact finalizationPreservesPending (by assumption) prior
  case eligibility =>
    expose_names
    rcases applied with ⟨_, rfl⟩ | ⟨_, rfl⟩
    · exact pendingUnansweredPreserved (Audit.originalStep publish) prior
    · exact prior
  case retireOlder =>
    apply pendingResultWithPut prior (by intro impossible; cases impossible) rfl
    intro j different
    unfold NativeTiming.retireOlder
    split <;> simp [put, different]
  case creditWrongDelivery => expose_names; simp [RuleRunner.Rules.creditsWrongDelivery] at fault

/-- The composed run cannot leave a pending attempt with a recorded
result, including on stop-feed, replay or mode-retirement routes. -/
theorem bootedPendingResultsEmpty (r : Runner Original) (boot : Boots r) (n : Nat) :
    (timed (r.state n)).pendingUnanswered := by
  induction n with
  | zero =>
    obtain ⟨⟨_, _, _, empty⟩, _⟩ := boot
    change (r.state 0).fleet.pendingUnanswered
    rw [empty]
    intro _ _ impossible
    cases impossible
  | succ n prior =>
    cases sender : r.senderEvent n with
    | some action => rw [((r.senderMoveAt n action).mp sender).2.1]; exact prior
    | none =>
      have actual := r.valid n
      rw [sender] at actual
      exact composedPreservesPending (by simpa only [Runner.policy, ite_self] using actual.1) prior

#print axioms bootedPendingResultsEmpty

/-- A raw pending attempt is backed by its own unanswered start ticket,
not the ticket of an earlier or newer reader. -/
theorem pendingAttemptHasTicket (r : Runner Original) (boot : Boots r) (n id : Nat)
    (key : EscalationKey) (role : Role)
    (pending : (world (r.state n)).daemon.attempts id = some ⟨key, role, .pending⟩) :
    ∃ ticket, (timed (r.state n)).pending id ticket ∧ ticket.key = key ∧ ticket.role = role := by
  obtain ⟨ticket, canonical, sameKey, sameRole⟩ :=
    R9A.attemptTicketMatches r boot n id ⟨key, role, .pending⟩ pending
  refine ⟨ticket, ⟨canonical, bootedPendingResultsEmpty r boot n id _ pending rfl, ?_⟩, sameKey, sameRole⟩
  simpa only [sameKey, sameRole] using pending

#print axioms pendingAttemptHasTicket

end Engine.V7.Contracts.Proofs.R9
