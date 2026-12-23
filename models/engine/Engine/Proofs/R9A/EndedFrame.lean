import Engine.Contracts

namespace Engine.V7.Contracts.Proofs.R9A

open Engine.V6 TimedFleet

private def AttemptTableFrame (before after : Table SessionId Attempt) : Prop :=
  ∀ id a, before id = some a →
    ∃ b, after id = some b ∧ b.key = a.key ∧ b.role = a.role ∧ (a.phase = .ended → b = a) ∧
      (a.phase ≠ .pending → b.phase ≠ .pending)

private theorem sameTable (table : Table SessionId Attempt) : AttemptTableFrame table table :=
  fun _ a found => ⟨a, found, rfl, rfl, (fun _ => rfl), id⟩

private theorem overwriteFresh {before : Table SessionId Attempt} {target : SessionId} {replacement : Attempt}
    (fresh : before target = none) : AttemptTableFrame before (put before target (some replacement)) := by
  intro id a known
  by_cases same : id = target
  · rw [same, fresh] at known
    cases known
  · exact ⟨a, by simpa [put, same] using known, rfl, rfl, (fun _ => rfl), fun h => h⟩

private theorem overwriteExisting {before : Table SessionId Attempt} {target : SessionId} {old : Attempt}
    {phase : AttemptPhase} (found : before target = some old) (live : old.phase ≠ .ended)
    (nextNonpending : phase ≠ .pending := by intro impossible; cases impossible) :
    AttemptTableFrame before (put before target (some { old with phase })) := by
  intro id a known
  by_cases same : id = target
  · subst id
    have exactRow := Option.some.inj (found.symm.trans known)
    subst a
    exact ⟨{ old with phase }, by simp [put], rfl, rfl, (fun ended => (live ended).elim), fun _ => nextNonpending⟩
  · exact ⟨a, by simpa [put, same] using known, rfl, rfl, (fun _ => rfl), fun h => h⟩

private theorem moveAttempts {s t : World} {p e} (move : Move s p e t) :
    AttemptTableFrame s.daemon.attempts t.daemon.attempts := by
  cases move <;> try exact sameTable _
  case intent => exact overwriteFresh (by assumption)
  case intentWorker => exact overwriteFresh (by assumption)
  case receiveRunning =>
    expose_names
    exact overwriteExisting intent (fun ended => by rw [pending] at ended; cases ended)
  case endAttempt => exact overwriteExisting (by assumption) (by assumption)

private theorem fleetAttempts {s t : Fleet.State} {p e} (step : Fleet.Step s p e t) :
    AttemptTableFrame s.engine.world.daemon.attempts t.engine.world.daemon.attempts := by
  cases step <;> try exact sameTable _
  case engine => exact moveAttempts (Engine.V7.projectsWorldStep (by assumption))
  case admission =>
    cases ‹Admission.Step _ _ _ _› <;> try exact sameTable _
    case answer =>
      simp only [Fleet.State.applyAdmission, Admission.State.answer]
      split <;> try exact sameTable _
      split <;> try exact sameTable _
      split <;> exact sameTable _
    case worldEvent => exact moveAttempts (by assumption)
    case external => contradiction
  case work =>
    cases ‹WorkStep _ _ _ _› <;> first
    | exact sameTable _
    | contradiction
    | exact moveAttempts (Engine.V7.projectsWorldStep (by assumption))
    | exact moveAttempts (by assumption)
  case terminal =>
    cases ‹TerminalStep _ _ _ _› <;> first
    | exact sameTable _
    | contradiction
    | exact moveAttempts (Engine.V7.projectsWorldStep (by assumption))
    | exact moveAttempts (TerminalCommit.worldMove (by assumption))

private theorem timedAttempts {s t : TimedFleet.State} {p e} (step : TimedFleet.Step s p e t) :
    AttemptTableFrame (NativeDrain.world s).daemon.attempts (NativeDrain.world t).daemon.attempts :=
  fleetAttempts (TimedFleet.projectsFleet step)

private theorem observedAttempts {s t : TimedFleet.State} {e} (step : AdmissionControls.DispatchObservation s e t) :
    AttemptTableFrame (NativeDrain.world s).daemon.attempts (NativeDrain.world t).daemon.attempts := by
  cases step <;> exact sameTable _

private theorem finalizationAttempts {flag s t f next p event}
    (step : NativeFinalization.StepWith flag s f p event t next) :
    AttemptTableFrame (NativeDrain.world f).daemon.attempts (NativeDrain.world next).daemon.attempts := by
  cases step <;> try exact sameTable _
  · unfold NativeFinalization.observeOpenFleet
    split <;> exact sameTable _
  · unfold NativeFinalization.recordFleet
    split <;> exact sameTable _

private theorem stoppedAttempts (s : TimedFleet.State) (stop : StopReceipt) :
    AttemptTableFrame (NativeDrain.world s).daemon.attempts (NativeDrain.world (NativeTiming.applyStop s stop)).daemon.attempts := by
  intro id a old
  have read : (NativeDrain.world (NativeTiming.applyStop s stop)).daemon.attempts id =
      some (if NativeTiming.retires stop a then { a with phase := .ended } else a) :=
    NativeTiming.applyStopExactly s stop id a old
  by_cases retires : NativeTiming.retires stop a
  · refine ⟨{ a with phase := .ended }, by simpa only [ite_eq_left retires] using read, rfl, rfl, ?_,
      fun _ impossible => by cases impossible⟩
    intro ended
    cases a
    simp_all
  · exact ⟨a, by simpa only [ite_eq_right retires] using read, rfl, rfl, (fun _ => rfl), fun h => h⟩

private theorem readyAttempts {s : TimedFleet.State} {w : World} {id : SessionId} {ticket : StartClock}
    (received : Move (NativeDrain.world s) .daemon (.receiveRunning id) w) :
    AttemptTableFrame (NativeDrain.world s).daemon.attempts (NativeDrain.world (NativeTiming.acceptReady s id ticket w)).daemon.attempts := by
  have stable := moveAttempts received
  unfold NativeTiming.acceptReady
  split <;> exact stable

private theorem nativeAttempts {s t : RuleRunner.State} {p e} (step : RuleRunner.Step Original s p e t) :
    AttemptTableFrame (world s).daemon.attempts (world t).daemon.attempts := by
  cases step <;> try exact sameTable _
  case fleet => exact timedAttempts (Audit.originalStep (by assumption))
  case admission =>
    cases ‹AdmissionControls.MoveWith _ _ _ _ _› <;> first
    | exact timedAttempts (by assumption)
    | exact observedAttempts (by assumption)
    | contradiction
  case gap =>
    cases ‹GapControls.Step _ _ _ _ _› <;> first
    | exact sameTable _
    | exact timedAttempts (by assumption)
    | contradiction
  case parent =>
    rcases ParentCapacityControls.originalMoves ‹ParentCapacityControls.MoveWith _ _ _ _ _› with actual | ⟨_, observed⟩
    · exact timedAttempts actual
    · exact observedAttempts observed
  case acceptReady => exact readyAttempts (by assumption)
  case recoverReady => exact readyAttempts (by assumption)
  case applyStop => exact stoppedAttempts _ _
  case expireQueue =>
    expose_names
    exact overwriteExisting pending.2.2 (fun ended => by cases ended)
  case workerClock =>
    cases ‹NativeWorker.Step _ _ _ _ _ _ _ _ _› <;> simp only [RuleRunner.Rules.afterWorkerClock] <;>
      try exact sameTable _
    case exhaust =>
      expose_names
      exact overwriteExisting running (fun ended => by cases ended)
  case workerDueSource => cases ‹WorkerDueSource.Step _ _ _ _ _ _ _›; exact sameTable _
  case replaceSilent =>
    expose_names
    exact overwriteExisting architect.2 (fun ended => by cases ended)
  case drain =>
    cases ‹NativeDrain.Step _ _ _ _ _ _› <;> first
    | exact sameTable _
    | exact timedAttempts (by assumption)
    | contradiction
    | skip
    case cancelStart =>
      expose_names
      exact overwriteExisting pending.2.2 (fun ended => by cases ended)
    case cancelWorkerReservation => expose_names; cases successor <;> exact sameTable _
  case dutyInput =>
    cases ‹NativeDuties.DutyIntake _ _ _ _ _ _ _ _ _ _› <;> try exact sameTable _
    cases ‹NativeDuties.Step _ _ _ _ _ _ _ _›
    cases ‹NativeDuties.Duty› <;> exact sameTable _
  case trainInput =>
    rcases (‹NativeFinalization.Intake _ _ _ _ _ _›).effectOrUnchanged with accepted | ⟨_, rfl⟩
    · exact finalizationAttempts accepted
    · exact sameTable _
  case duties =>
    cases ‹NativeDuties.Step _ _ _ _ _ _ _ _› <;> try exact sameTable _
    case delivery => contradiction
    case finalized =>
      expose_names
      have stable := finalizationAttempts recorded
      exact stable
  case finalization => exact finalizationAttempts (by assumption)
  case eligibility =>
    rcases ‹(_ ∧ _) ∨ (_ ∧ _)› with ⟨_, rfl⟩ | ⟨_, rfl⟩
    · exact timedAttempts (Audit.originalStep (by assumption))
    · exact sameTable _
  case creditWrongDelivery => simp [RuleRunner.Rules.creditsWrongDelivery] at *
  case retireOlder =>
    expose_names
    exact overwriteExisting found live

private theorem attemptTableAt (r : Runner Original) (n : Nat) :
    AttemptTableFrame (world (r.state n)).daemon.attempts (world (r.state (n + 1))).daemon.attempts := by
  cases tag : r.senderEvent n with
  | some action => rw [((r.senderMoveAt n action).mp tag).2.1]; exact sameTable _
  | none =>
    have valid := r.valid n
    rw [tag] at valid
    exact nativeAttempts (by simpa only [Runner.policy, ite_self] using valid.1)

/-- Once an attempt is written, later edges retain that exact ID, run key
and role. Only the phase may advance until the row is ended. -/
theorem attemptIdentityPersists (r : Runner Original) (n id : Nat) (a : Attempt)
    (known : (world (r.state n)).daemon.attempts id = some a) :
    ∀ m ≥ n, ∃ b, (world (r.state m)).daemon.attempts id = some b ∧ b.key = a.key ∧ b.role = a.role := by
  intro m later
  obtain ⟨d, rfl⟩ := Nat.exists_eq_add_of_le later
  clear later
  induction d with
  | zero => exact ⟨a, known, rfl, rfl⟩
  | succ d old =>
    obtain ⟨b, found, key, role⟩ := old
    obtain ⟨c, actual, exactKey, exactRole, _⟩ := attemptTableAt r (n + d) id b found
    exact ⟨c, actual, exactKey.trans key, exactRole.trans role⟩

#print axioms attemptIdentityPersists

/-- An ended attempt's durable row remains ended regardless of later ticks,
replay, other IDs' starts, or cutover work. -/
theorem endedAttemptPersists (r : Runner Original) (n id : Nat) (a : Attempt)
    (known : (world (r.state n)).daemon.attempts id = some a) (ended : a.phase = .ended) :
    ∀ m ≥ n, (world (r.state m)).daemon.attempts id = some a := by
  intro m later
  obtain ⟨d, rfl⟩ := Nat.exists_eq_add_of_le later
  clear later
  induction d with
  | zero => exact known
  | succ d old =>
    obtain ⟨b, found, _, _, endedStays, _⟩ := attemptTableAt r (n + d) id a old
    rw [endedStays ended] at found
    exact found

#print axioms endedAttemptPersists

/-- A live or ended attempt cannot return to the pending phase at the same
ticket address. Recovery can advance an attempt, not re-author it. -/
theorem nonpendingAttemptNeverPending (r : Runner Original) (n id : Nat) (a : Attempt)
    (known : (world (r.state n)).daemon.attempts id = some a) (nonpending : a.phase ≠ .pending) :
    ∀ m ≥ n, ∃ b, (world (r.state m)).daemon.attempts id = some b ∧ b.phase ≠ .pending := by
  intro m later
  obtain ⟨d, rfl⟩ := Nat.exists_eq_add_of_le later
  clear later
  induction d with
  | zero => exact ⟨a, known, nonpending⟩
  | succ d old =>
    obtain ⟨b, found, notPending⟩ := old
    obtain ⟨c, stored, _, _, _, laterPhase⟩ := attemptTableAt r (n + d) id b found
    exact ⟨c, stored, laterPhase notPending⟩

#print axioms nonpendingAttemptNeverPending

end Engine.V7.Contracts.Proofs.R9A
