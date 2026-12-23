import Engine.Proofs.R9A.EndedFrame

namespace Engine.V7.Contracts.Proofs.R9A

open Engine.V6 TimedFleet

private abbrev failureRows (s : TimedFleet.State) := s.fleet.engine.failures

private def FailureEdge (s t : TimedFleet.State) : Prop :=
  failureRows t = failureRows s ∨
    ∃ (id : SessionId) (ticket : StartClock) (cause : FailureCause), failureRows t = put (failureRows s) id (some cause) ∧
      (∃ phase, s.fleet.engine.world.daemon.attempts id = some ⟨ticket.key, ticket.role, phase⟩) ∧
      t.fleet.engine.world.daemon.attempts =
        put s.fleet.engine.world.daemon.attempts id (some ⟨ticket.key, ticket.role, .ended⟩) ∧
      t.fleet.engine.retries = (s.afterFailure id ticket cause).engine.retries

private theorem coreBaseFailureFrame {s t : Fleet.State} {p e} (move : Fleet.Step s p e t)
    (regular : TimedFleet.regular e) : t.engine.failures = s.engine.failures := by
  cases move <;> try rfl
  case engine => cases ‹Engine.V7.Step _ _ _ _› <;> first | rfl | contradiction
  case work => cases ‹WorkStep _ _ _ _› <;> first | rfl | contradiction
  case terminal => cases ‹TerminalStep _ _ _ _› <;> first | rfl | contradiction

private theorem failureOnTimed {s t : TimedFleet.State} {p e} (step : TimedFleet.Step s p e t) : FailureEdge s t := by
  cases step <;> try exact Or.inl rfl
  case base =>
    expose_names
    exact Or.inl ((congrArg (fun f : Fleet.State => f.engine.failures)
      (TimedFleet.afterBaseFleet s e next)).trans (coreBaseFailureFrame move allowed))
  case start =>
    cases ‹Fleet.Step _ _ _ _›
    cases ‹Engine.V7.Step _ _ _ _›
    exact Or.inl rfl
  case worker =>
    cases ‹Fleet.Step _ _ _ _›
    cases ‹Engine.V7.Step _ _ _ _›
    exact Or.inl rfl
  case send =>
    cases ‹Fleet.Step _ _ _ _›
    cases ‹Engine.V7.Step _ _ _ _›
    exact Or.inl rfl
  case connected =>
    cases ‹Fleet.Step _ _ _ _›
    cases ‹Engine.V7.Step _ _ _ _›
    exact Or.inl rfl
  case timeout => expose_names; exact Or.inr ⟨_, _, _, rfl, ⟨.pending, pending.2.2⟩, rfl, rfl⟩
  case runtimeRefused => expose_names; exact Or.inr ⟨_, _, _, rfl, ⟨.pending, pending.2.2⟩, rfl, rfl⟩
  case retire =>
    cases ‹Fleet.Step _ _ _ _›
    cases ‹Engine.V7.Step _ _ _ _›
    exact Or.inl rfl
  case beginRelease => cases ‹Fleet.Step _ _ _ _›; exact Or.inl rfl
  case finishRelease => cases ‹Fleet.Step _ _ _ _›; exact Or.inl rfl

private theorem observedFailureFrame {s t : TimedFleet.State} {e}
    (step : AdmissionControls.DispatchObservation s e t) : FailureEdge s t := by
  cases step <;> exact Or.inl rfl

private theorem finalizationFailureFrame {flag s t f next p event}
    (step : NativeFinalization.StepWith flag s f p event t next) : failureRows next = failureRows f := by
  cases step <;> try rfl
  · unfold NativeFinalization.observeOpenFleet; split <;> rfl
  · unfold NativeFinalization.recordFleet; split <;> rfl

private theorem failureOnNative {s t : RuleRunner.State} {p e} (step : RuleRunner.Step Original s p e t) : FailureEdge s.fleet t.fleet := by
  cases step <;> try exact Or.inl rfl
  case fleet => exact failureOnTimed (Audit.originalStep (by assumption))
  case admission =>
    cases ‹AdmissionControls.MoveWith _ _ _ _ _› <;> first
    | exact failureOnTimed (by assumption)
    | exact observedFailureFrame (by assumption)
    | contradiction
  case gap =>
    cases ‹GapControls.Step _ _ _ _ _› <;> first
    | exact Or.inl rfl
    | exact failureOnTimed (by assumption)
    | contradiction
  case parent =>
    rcases ParentCapacityControls.originalMoves ‹ParentCapacityControls.MoveWith _ _ _ _ _› with actual | ⟨_, observed⟩
    · exact failureOnTimed actual
    · exact observedFailureFrame observed
  case expireQueue =>
    expose_names
    change FailureEdge s.fleet (NativeTiming.expireQueue s.fleet id ticket)
    exact Or.inr ⟨_, _, _, rfl, ⟨.pending, pending.2.2⟩, rfl, rfl⟩
  case workerClock => cases ‹NativeWorker.Step _ _ _ _ _ _ _ _ _› <;>
    simp only [RuleRunner.Rules.afterWorkerClock] <;> exact Or.inl rfl
  case workerDueSource => cases ‹WorkerDueSource.Step _ _ _ _ _ _ _›; exact Or.inl rfl
  case replaceSilent =>
    expose_names
    exact Or.inr ⟨_, _, _, rfl, ⟨.running, architect.2⟩, rfl, rfl⟩
  case drain =>
    cases ‹NativeDrain.Step _ _ _ _ _ _› <;> first
    | exact Or.inl rfl
    | exact failureOnTimed (by assumption)
    | contradiction
    | (expose_names; cases successor <;> exact Or.inl rfl)
  case dutyInput =>
    cases ‹NativeDuties.DutyIntake _ _ _ _ _ _ _ _ _ _› <;> try exact Or.inl rfl
    cases ‹NativeDuties.Step _ _ _ _ _ _ _ _›
    cases ‹NativeDuties.Duty› <;> exact Or.inl rfl
  case trainInput =>
    rcases (‹NativeFinalization.Intake _ _ _ _ _ _›).effectOrUnchanged with actual | ⟨_, rfl⟩
    · exact Or.inl (finalizationFailureFrame actual)
    · exact Or.inl rfl
  case duties =>
    cases ‹NativeDuties.Step _ _ _ _ _ _ _ _› <;> try exact Or.inl rfl
    case delivery => contradiction
    case finalized =>
      expose_names
      have kept := finalizationFailureFrame recorded
      exact Or.inl kept
  case finalization => exact Or.inl (finalizationFailureFrame (by assumption))
  case eligibility =>
    rcases ‹(_ ∧ _) ∨ (_ ∧ _)› with ⟨_, rfl⟩ | ⟨_, rfl⟩
    · exact failureOnTimed (Audit.originalStep (by assumption))
    · exact Or.inl rfl
  case creditWrongDelivery => simp [RuleRunner.Rules.creditsWrongDelivery] at *

private theorem failureAt (r : Runner Original) (n : Nat) : FailureEdge (timed (r.state n)) (timed (r.state (n+1))) := by
  cases tag : r.senderEvent n with
  | some action => rw [((r.senderMoveAt n action).mp tag).2.1]; exact Or.inl rfl
  | none =>
    have valid := r.valid n
    rw [tag] at valid
    exact failureOnNative (by simpa only [Runner.policy, ite_self] using valid.1)

/-- Any written failure belongs to an ended attempt. A later start or
readiness input cannot turn that row back into a pending attempt. -/
theorem storedFailureHasEndedAttempt (r : Runner Original) (boot : Boots r) (n : Nat) :
    ∀ id why, failureRows (timed (r.state n)) id = some why →
      ∃ a, (world (r.state n)).daemon.attempts id = some a ∧ a.phase = .ended := by
  induction n with
  | zero =>
    obtain ⟨⟨_, _, _, blank⟩, _⟩ := boot
    intro id why known
    change (r.state 0).fleet.fleet.engine.failures id = some why at known
    rw [blank] at known
    cases known
  | succ n old =>
    intro id why found
    have previous (known : failureRows (timed (r.state n)) id = some why) :
        ∃ a, (world (r.state (n+1))).daemon.attempts id = some a ∧ a.phase = .ended := by
      obtain ⟨a, read, ended⟩ := old id why known
      exact ⟨a, endedAttemptPersists r n id a read ended (n+1) (Nat.le_succ _), ended⟩
    rcases failureAt r n with same | ⟨other, ticket, cause, written, _, ended, _⟩
    · exact previous (by rw [← same]; exact found)
    · by_cases exactId : id = other
      · subst other
        refine ⟨⟨ticket.key, ticket.role, .ended⟩, ?_, rfl⟩
        change (r.state (n+1)).fleet.fleet.engine.world.daemon.attempts id = _
        exact (congrFun ended id).trans (by simp [put])
      · apply previous
        change failureRows (timed (r.state (n+1))) id = _ at found
        rw [written] at found
        simpa [put, exactId] using found

theorem pendingHasNoEarlierFailure (r : Runner Original) (boot : Boots r) (n id : Nat) (ticket : StartClock)
    (before : (timed (r.state n)).pending id ticket) : (fleet (r.state n)).engine.failures id = none := by
  cases actual : (fleet (r.state n)).engine.failures id with
  | none => rfl
  | some why =>
    obtain ⟨a, found, ended⟩ := storedFailureHasEndedAttempt r boot n id why actual
    cases Option.some.inj (found.symm.trans before.2.2)
    cases ended

/-- A first failure of this pending architect changes only its attempt
address and records exactly its capped retry. -/
theorem architectFailureWritesRetry (r : Runner Original) (n id : Nat) (key : EscalationKey)
    (fresh : (fleet (r.state n)).engine.failures id = none)
    (recorded : ∃ why, (fleet (r.state (n+1))).engine.failures id = some why)
    (pending : (world (r.state n)).daemon.attempts id = some ⟨key, .architect, .pending⟩) :
    (world (r.state (n+1))).daemon.attempts =
      put (world (r.state n)).daemon.attempts id (some ⟨key, .architect, .ended⟩) ∧
    ∃ retry, (fleet (r.state (n+1))).engine.retries key = some retry ∧
      retry.nextAt ≤ (timed (r.state n)).now + (timed (r.state n)).backoffCap := by
  obtain ⟨why, found⟩ := recorded
  have writes : failureRows (timed (r.state (n+1))) id = some why := found
  rcases failureAt r n with same | ⟨target, ticket, cause, frame, ⟨phase, before⟩, ended, backs⟩
  · rw [same] at writes
    cases fresh.symm.trans writes
  · have sameId : id = target := by
      by_cases equal : id = target
      · exact equal
      · rw [frame] at writes
        have old : (fleet (r.state n)).engine.failures id = some why := by simpa [put, equal] using writes
        cases fresh.symm.trans old
    subst target
    have sameRow := Option.some.inj (before.symm.trans pending)
    have atKey : ticket.key = key := congrArg Attempt.key sameRow
    have isArchitect : ticket.role = .architect := congrArg Attempt.role sameRow
    refine ⟨by simpa only [atKey, isArchitect] using ended, ?_⟩
    let retry := ((fleet (r.state n)).engine.retries key |>.getD {}).failed
      (timed (r.state n)).now (timed (r.state n)).backoffCap
    exact ⟨retry, by
      change (r.state (n+1)).fleet.fleet.engine.retries key = _
      rw [backs]
      simp [TimedFleet.State.afterFailure, put, atKey, isArchitect, retry], Engine.V7.backoffIsCapped _ _ _⟩

#print axioms architectFailureWritesRetry

#print axioms storedFailureHasEndedAttempt
#print axioms pendingHasNoEarlierFailure

end Engine.V7.Contracts.Proofs.R9A
