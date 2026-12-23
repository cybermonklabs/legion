import Engine.Contracts

namespace Engine.V7.Contracts.Proofs.R9A

open Engine.V6 TimedFleet

private def KeepsEnded (before after : Table SessionId Attempt) : Prop :=
  ∀ id a, before id = some a → a.phase = .ended → after id = some a

private theorem overwriteLiveOnly {before : Table SessionId Attempt} {target : SessionId} {replacement : Attempt}
    (guard : ∀ a, before target = some a → a.phase ≠ .ended) :
    KeepsEnded before (put before target (some replacement)) := by
  intro id a known ended
  by_cases same : id = target
  · subst id
    exact (guard a known ended).elim
  · simpa [put, same] using known

private theorem overwriteFresh {before : Table SessionId Attempt} {target : SessionId} {replacement : Attempt}
    (fresh : before target = none) : KeepsEnded before (put before target (some replacement)) :=
  overwriteLiveOnly (fun _ known => by rw [fresh] at known; cases known)

private theorem overwriteExisting {before : Table SessionId Attempt} {target : SessionId} {old replacement : Attempt}
    (found : before target = some old) (live : old.phase ≠ .ended) :
    KeepsEnded before (put before target (some replacement)) :=
  overwriteLiveOnly (fun _ known => Option.some.inj (found.symm.trans known) ▸ live)

private theorem moveEnded {s t : World} {p e} (move : Move s p e t) :
    KeepsEnded s.daemon.attempts t.daemon.attempts := by
  cases move <;> try exact fun _ _ old _ => old
  case intent => exact overwriteFresh (by assumption)
  case intentWorker => exact overwriteFresh (by assumption)
  case receiveRunning =>
    expose_names
    exact overwriteExisting intent (fun ended => by rw [pending] at ended; cases ended)
  case endAttempt => exact overwriteExisting (by assumption) (by assumption)

private theorem fleetEnded {s t : Fleet.State} {p e} (step : Fleet.Step s p e t) :
    KeepsEnded s.engine.world.daemon.attempts t.engine.world.daemon.attempts := by
  cases step <;> try exact fun _ _ old _ => old
  case engine => exact moveEnded (Engine.V7.projectsWorldStep (by assumption))
  case admission =>
    cases ‹Admission.Step _ _ _ _› <;> try exact fun _ _ old _ => old
    case answer =>
      simp only [Fleet.State.applyAdmission, Admission.State.answer]
      split <;> try exact fun _ _ old _ => old
      split <;> try exact fun _ _ old _ => old
      split <;> exact fun _ _ old _ => old
    case worldEvent => exact moveEnded (by assumption)
    case external => contradiction
  case work =>
    cases ‹WorkStep _ _ _ _› <;> first
    | exact fun _ _ old _ => old
    | contradiction
    | exact moveEnded (Engine.V7.projectsWorldStep (by assumption))
    | exact moveEnded (by assumption)
  case terminal =>
    cases ‹TerminalStep _ _ _ _› <;> first
    | exact fun _ _ old _ => old
    | contradiction
    | exact moveEnded (Engine.V7.projectsWorldStep (by assumption))
    | exact moveEnded (TerminalCommit.worldMove (by assumption))

private theorem timedEnded {s t : TimedFleet.State} {p e} (step : TimedFleet.Step s p e t) :
    KeepsEnded (NativeDrain.world s).daemon.attempts (NativeDrain.world t).daemon.attempts :=
  fleetEnded (TimedFleet.projectsFleet step)

private theorem observedEnded {s t : TimedFleet.State} {e} (step : AdmissionControls.DispatchObservation s e t) :
    KeepsEnded (NativeDrain.world s).daemon.attempts (NativeDrain.world t).daemon.attempts := by
  cases step <;> exact fun _ _ old _ => old

private theorem finalizationEnded {flag s t f next p event}
    (step : NativeFinalization.StepWith flag s f p event t next) :
    KeepsEnded (NativeDrain.world f).daemon.attempts (NativeDrain.world next).daemon.attempts := by
  cases step <;> try exact fun _ _ old _ => old
  · unfold NativeFinalization.observeOpenFleet
    split <;> exact fun _ _ old _ => old
  · unfold NativeFinalization.recordFleet
    split <;> exact fun _ _ old _ => old

private theorem stoppedEnded (s : TimedFleet.State) (stop : StopReceipt) :
    KeepsEnded (NativeDrain.world s).daemon.attempts (NativeDrain.world (NativeTiming.applyStop s stop)).daemon.attempts := by
  intro id a old ended
  change (NativeTiming.applyStop s stop).fleet.engine.world.daemon.attempts id = _
  rw [NativeTiming.applyStopExactly s stop id a old]
  have same : { a with phase := .ended } = a := by cases a; simp_all
  simp [same]

private theorem readyEnded {s : TimedFleet.State} {w : World} {id : SessionId} {ticket : StartClock}
    (received : Move (NativeDrain.world s) .daemon (.receiveRunning id) w) :
    KeepsEnded (NativeDrain.world s).daemon.attempts (NativeDrain.world (NativeTiming.acceptReady s id ticket w)).daemon.attempts := by
  have stable := moveEnded received
  unfold NativeTiming.acceptReady
  split <;> exact stable

private theorem nativeEnded {s t : RuleRunner.State} {p e} (step : RuleRunner.Step Original s p e t) :
    KeepsEnded (world s).daemon.attempts (world t).daemon.attempts := by
  cases step <;> try exact fun _ _ old _ => old
  case fleet => exact timedEnded (Audit.originalStep (by assumption))
  case admission =>
    cases ‹AdmissionControls.MoveWith _ _ _ _ _› <;> first
    | exact timedEnded (by assumption)
    | exact observedEnded (by assumption)
    | contradiction
  case gap =>
    cases ‹GapControls.Step _ _ _ _ _› <;> first
    | exact fun _ _ old _ => old
    | exact timedEnded (by assumption)
    | contradiction
  case parent =>
    rcases ParentCapacityControls.originalMoves ‹ParentCapacityControls.MoveWith _ _ _ _ _› with actual | ⟨_, observed⟩
    · exact timedEnded actual
    · exact observedEnded observed
  case acceptReady => exact readyEnded (by assumption)
  case recoverReady => exact readyEnded (by assumption)
  case applyStop => exact stoppedEnded _ _
  case expireQueue =>
    expose_names
    exact overwriteExisting pending.2.2 (fun ended => by cases ended)
  case workerClock =>
    cases ‹NativeWorker.Step _ _ _ _ _ _ _ _ _› <;> simp only [RuleRunner.Rules.afterWorkerClock] <;>
      try exact fun _ _ old _ => old
    case exhaust =>
      expose_names
      exact overwriteExisting running (fun ended => by cases ended)
  case workerDueSource => cases ‹WorkerDueSource.Step _ _ _ _ _ _ _›; exact fun _ _ old _ => old
  case replaceSilent =>
    expose_names
    exact overwriteExisting architect.2 (fun ended => by cases ended)
  case drain =>
    cases ‹NativeDrain.Step _ _ _ _ _ _› <;> first
    | exact fun _ _ old _ => old
    | exact timedEnded (by assumption)
    | contradiction
    | skip
    case cancelStart =>
      expose_names
      exact overwriteExisting pending.2.2 (fun ended => by cases ended)
  case dutyInput =>
    cases ‹NativeDuties.DutyIntake _ _ _ _ _ _ _ _ _ _› <;> try exact fun _ _ old _ => old
    cases ‹NativeDuties.Step _ _ _ _ _ _ _ _›
    cases ‹NativeDuties.Duty› <;> exact fun _ _ old _ => old
  case trainInput =>
    rcases (‹NativeFinalization.Intake _ _ _ _ _ _›).effectOrUnchanged with accepted | ⟨_, rfl⟩
    · exact finalizationEnded accepted
    · exact fun _ _ old _ => old
  case duties =>
    cases ‹NativeDuties.Step _ _ _ _ _ _ _ _› <;> try exact fun _ _ old _ => old
    case delivery => contradiction
    case finalized =>
      expose_names
      have stable := finalizationEnded recorded
      exact stable
  case finalization => exact finalizationEnded (by assumption)
  case eligibility =>
    rcases ‹(_ ∧ _) ∨ (_ ∧ _)› with ⟨_, rfl⟩ | ⟨_, rfl⟩
    · exact timedEnded (Audit.originalStep (by assumption))
    · exact fun _ _ old _ => old
  case creditWrongDelivery => simp [RuleRunner.Rules.creditsWrongDelivery] at *
  case retireOlder =>
    expose_names
    exact overwriteExisting found live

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
    change (world (r.state (n + d + 1))).daemon.attempts id = some a
    cases tag : r.senderEvent (n + d) with
    | some action => rwa [((r.senderMoveAt (n + d) action).mp tag).2.1]
    | none =>
      have valid := r.valid (n + d)
      rw [tag] at valid
      have move : RuleRunner.Step Original (r.state (n + d)) (r.owner (n + d)) (r.event (n + d))
          (r.state (n + d + 1)) := by simpa only [Runner.policy, ite_self] using valid.1
      exact nativeEnded move id a old ended

#print axioms endedAttemptPersists

end Engine.V7.Contracts.Proofs.R9A
