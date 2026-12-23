import Engine.Proofs.R9A.StartOrigin
import Engine.FleetNoStranding

namespace Engine.V7.Contracts.Proofs.R9A

open Engine.V6 TimedFleet

private def ResultsTrack (s : TimedFleet.State) : Prop :=
  ∀ id, s.starts id = none → s.results id = none

private def TracksStart (s : TimedFleet.State) : Prop := s.tracksAttempts ∧ ResultsTrack s

private theorem noAttempt {s : TimedFleet.State} (tracks : s.tracksAttempts) (id : SessionId)
    (none : s.starts id = none) : s.fleet.engine.world.daemon.attempts id = Option.none := by
  cases found : s.fleet.engine.world.daemon.attempts id with
  | none => rfl
  | some a =>
    obtain ⟨_, written, _⟩ := tracks id a found
    cases none.symm.trans written

private theorem changedPhaseTracks {s : TimedFleet.State} {id : SessionId} {a : Attempt}
    (tracks : s.tracksAttempts) (found : s.fleet.engine.world.daemon.attempts id = some a)
    (phase : AttemptPhase) :
    Tracks (put s.fleet.engine.world.daemon.attempts id (some { a with phase })) s.starts := by
  intro i b row
  by_cases eq : i = id
  · subst i
    change (put s.fleet.engine.world.daemon.attempts id (some { a with phase := phase })) id = some b at row
    have same : { a with phase := phase } = b := by simpa [put] using row
    subst b
    exact tracks id a found
  · exact tracks i b (by simpa [put, eq] using row)

private theorem resultAtKnownTicket {s : TimedFleet.State} {id : SessionId} {ticket : StartClock}
    (good : ResultsTrack s) (known : s.starts id = some ticket) (result : StartResult) :
    ∀ i, s.starts i = none → put s.results id (some result) i = none := by
  intro i absent
  by_cases same : i = id
  · subst i
    cases absent.symm.trans known
  · simpa [put, same] using good i absent

private theorem resultRespectsNewTicket {s : TimedFleet.State} (good : ResultsTrack s)
    (id : SessionId) (ticket : StartClock) :
    ∀ i, put s.starts id (some ticket) i = none → s.results i = none := by
  intro i absent
  by_cases same : i = id
  · subst i
    simp [put] at absent
  · exact good i (by simpa [put, same] using absent)

private theorem timedResultFrame {s t : TimedFleet.State} {p event} (move : TimedFleet.Step s p event t)
    (tracked : ResultsTrack s) : ResultsTrack t := by
  cases move <;> try exact tracked
  case base =>
    intro id none
    rw [afterBaseResults]
    exact tracked id ((congrFun (afterBaseClockAndStarts _ _ _).2 id).symm.trans none)
  case start => exact resultRespectsNewTicket tracked _ _
  case worker => exact resultRespectsNewTicket tracked _ _
  case connected =>
    expose_names
    exact resultAtKnownTicket tracked pending.1 _
  case timeout =>
    expose_names
    exact resultAtKnownTicket tracked pending.1 _
  case runtimeRefused =>
    expose_names
    exact resultAtKnownTicket tracked pending.1 _
  case retire =>
    expose_names
    exact resultAtKnownTicket tracked pending.1 _

private theorem timedTrack {s t : TimedFleet.State} {p event} (move : TimedFleet.Step s p event t)
    (tracked : TracksStart s) : TracksStart t :=
  ⟨tracksAttemptsPreserved move tracked.1, timedResultFrame move tracked.2⟩

private theorem tracksFromFields {s t : TimedFleet.State} (before : TracksStart s)
    (starts : t.starts = s.starts) (results : t.results = s.results)
    (attempts : t.fleet.engine.world.daemon.attempts = s.fleet.engine.world.daemon.attempts) : TracksStart t := by
  unfold TracksStart State.tracksAttempts ResultsTrack
  rw [starts, results, attempts]
  exact before

private theorem stopsKeepTracks {s : TimedFleet.State} (tracked : TracksStart s) (stop : StopReceipt) :
    TracksStart (NativeTiming.applyStop s stop) := by
  constructor
  · intro id a found
    cases old : s.fleet.engine.world.daemon.attempts id with
    | none => simp [NativeTiming.applyStop, NativeTiming.mapDaemon, old] at found
    | some b =>
      rw [NativeTiming.applyStopExactly s stop id b old] at found
      obtain ⟨ticket, clock, sameKey, sameRole⟩ := tracked.1 id b old
      have after : (if NativeTiming.retires stop b then { b with phase := .ended } else b) = a :=
        Option.some.inj found
      subst a
      by_cases retires : NativeTiming.retires stop b <;> simp [retires] <;> exact ⟨ticket, clock, sameKey, sameRole⟩
  · intro id absent
    have old := noAttempt tracked.1 id absent
    simpa [NativeTiming.applyStop, NativeTiming.mapDaemon, old] using tracked.2 id absent

private theorem finalizationTracks {flag s t f next p event}
    (step : NativeFinalization.StepWith flag s f p event t next) (tracked : TracksStart f) : TracksStart next := by
  cases step <;> try exact tracksFromFields tracked rfl rfl rfl
  · unfold NativeFinalization.observeOpenFleet
    split <;> exact tracksFromFields tracked rfl rfl rfl
  · unfold NativeFinalization.recordFleet
    split <;> exact tracksFromFields tracked rfl rfl rfl

private theorem keepsReady {s : TimedFleet.State} {next : World} {id : SessionId} {ticket : StartClock}
    (received : Move s.fleet.engine.world .daemon (.receiveRunning id) next)
    (pending : s.pending id ticket) (tracked : TracksStart s) :
    TracksStart (NativeTiming.acceptReady s id ticket next) := by
  constructor
  · have frame {w next : World} (edge : Move w .daemon (.receiveRunning id) next)
        (tracks : Tracks w.daemon.attempts s.starts) : Tracks next.daemon.attempts s.starts := by
      cases edge
      expose_names
      intro other afterAttempt found
      by_cases same : other = id
      · subst other
        have exactRow : { a with phase := .running } = afterAttempt := by simpa [put] using found
        subst afterAttempt
        exact tracks id a intent
      · exact tracks other afterAttempt (by simpa [put, same] using found)
    have before := frame received tracked.1
    by_cases worker : ticket.role = .worker <;>
      simpa [TimedFleet.State.tracksAttempts, NativeTiming.acceptReady, worker] using before
  · exact resultAtKnownTicket tracked.2 pending.1 _

private theorem observationTracks {s t : TimedFleet.State} {e}
    (step : AdmissionControls.DispatchObservation s e t) (tracked : TracksStart s) : TracksStart t := by
  cases step <;> exact tracksFromFields tracked rfl rfl rfl

private theorem nativeTracks {s t : RuleRunner.State} {p e} (step : RuleRunner.Step Original s p e t)
    (tracked : TracksStart s.fleet) : TracksStart t.fleet := by
  cases step <;> try exact tracksFromFields tracked rfl rfl rfl
  case fleet => exact timedTrack (Audit.originalStep (by assumption)) tracked
  case admission =>
    cases ‹AdmissionControls.MoveWith _ _ _ _ _› <;> first
    | exact timedTrack (by assumption) tracked
    | exact observationTracks (by assumption) tracked
    | contradiction
  case gap =>
    cases ‹GapControls.Step _ _ _ _ _› <;> first
    | exact tracksFromFields tracked rfl rfl rfl
    | exact timedTrack (by assumption) tracked
    | contradiction
  case parent =>
    rcases ParentCapacityControls.originalMoves ‹ParentCapacityControls.MoveWith _ _ _ _ _› with m | ⟨_, o⟩
    · exact timedTrack m tracked
    · exact observationTracks o tracked
  case acceptReady => exact keepsReady (by assumption) (by assumption) tracked
  case recoverReady =>
    have ready := ‹RuleRunner.State.validReady s _ _›
    exact keepsReady (by assumption) ready.1 tracked
  case applyStop => exact stopsKeepTracks tracked _
  case expireQueue =>
    expose_names
    exact ⟨changedPhaseTracks tracked.1 pending.2.2 .ended, resultAtKnownTicket tracked.2 pending.1 _⟩
  case workerClock =>
    cases ‹NativeWorker.Step _ _ _ _ _ _ _ _ _› <;> simp only [RuleRunner.Rules.afterWorkerClock] <;>
      try exact tracksFromFields tracked rfl rfl rfl
    case exhaust =>
      expose_names
      exact ⟨changedPhaseTracks (id := id) (a := ⟨key, .worker, .running⟩) tracked.1 running .ended, tracked.2⟩
  case workerDueSource => cases ‹WorkerDueSource.Step _ _ _ _ _ _ _›; exact tracksFromFields tracked rfl rfl rfl
  case replaceSilent =>
    expose_names
    exact ⟨changedPhaseTracks tracked.1 architect.2 .ended, tracked.2⟩
  case drain =>
    cases ‹NativeDrain.Step _ _ _ _ _ _› <;> first
    | exact tracksFromFields tracked rfl rfl rfl
    | contradiction
    | (expose_names; cases successor <;> exact tracksFromFields tracked rfl rfl rfl)
    | skip
    case cancelStart =>
      expose_names
      exact ⟨changedPhaseTracks tracked.1 pending.2.2 .ended, resultAtKnownTicket tracked.2 pending.1 _⟩
  case dutyInput =>
    cases ‹NativeDuties.DutyIntake _ _ _ _ _ _ _ _ _ _› <;> try exact tracksFromFields tracked rfl rfl rfl
    cases ‹NativeDuties.Step _ _ _ _ _ _ _ _›
    cases ‹NativeDuties.Duty› <;> exact tracksFromFields tracked rfl rfl rfl
  case trainInput =>
    rcases (‹NativeFinalization.Intake _ _ _ _ _ _›).effectOrUnchanged with accepted | ⟨_, rfl⟩
    · exact finalizationTracks accepted tracked
    · exact tracked
  case duties =>
    cases ‹NativeDuties.Step _ _ _ _ _ _ _ _› <;> try exact tracksFromFields tracked rfl rfl rfl
    case delivery => contradiction
    case finalized =>
      have prev := finalizationTracks (‹NativeFinalization.Step _ _ _ _ _ _›) tracked
      exact tracksFromFields prev rfl rfl rfl
  case finalization => exact finalizationTracks (by assumption) tracked
  case eligibility =>
    rcases ‹(_ ∧ _) ∨ (_ ∧ _)› with ⟨_, rfl⟩ | ⟨_, rfl⟩
    · exact timedTrack (Audit.originalStep (by assumption)) tracked
    · exact tracked
  case creditWrongDelivery => simp [RuleRunner.Rules.creditsWrongDelivery] at *
  case retireOlder =>
    expose_names
    refine ⟨changedPhaseTracks tracked.1 found .ended, ?_⟩
    by_cases pending : attempt.phase = .pending
    · obtain ⟨ticket, known, _⟩ := tracked.1 id attempt found
      simpa [ResultsTrack, NativeTiming.retireOlder, NativeTiming.mapDaemon, pending] using
        resultAtKnownTicket tracked.2 known (.obsolete s.fleet.now)
    · simpa [ResultsTrack, NativeTiming.retireOlder, NativeTiming.mapDaemon, pending] using tracked.2

private theorem trackedFromBoot (r : Runner Original) (boot : Boots r) (n : Nat) :
    TracksStart (timed (r.state n)) := by
  induction n with
  | zero =>
    obtain ⟨⟨_, _, _, empty⟩, _⟩ := boot
    change TracksStart (r.state 0).fleet
    rw [empty]
    constructor
    · intro _ _ impossible
      cases impossible
    · intro _ _
      rfl
  | succ n ih =>
    have valid := r.valid n
    cases tag : r.senderEvent n with
    | some action =>
      have same := ((r.senderMoveAt n action).mp tag).2.1
      rw [same]
      exact ih
    | none =>
      rw [tag] at valid
      have policy : r.policy n = Original := by simp [Runner.policy]
      have native : RuleRunner.Step (r.policy n) (r.state n) (r.owner n) (r.event n) (r.state (n + 1)) := valid.1
      rw [policy] at native
      exact nativeTracks native ih

/-- Absence of a start ticket rules out stale attempt and result rows at
that address. Thus a bounded ticket table leaves fresh launch IDs. -/
theorem unusedTicketHasNoAttemptOrResult (r : Runner Original) (boot : Boots r) (n id : Nat)
    (empty : (timed (r.state n)).starts id = none) :
    (world (r.state n)).daemon.attempts id = none ∧ (timed (r.state n)).results id = none := by
  have tracked := trackedFromBoot r boot n
  exact ⟨noAttempt tracked.1 id empty, tracked.2 id empty⟩

theorem freshStartId (r : Runner Original) (boot : Boots r) (n : Nat) :
    ∃ id, (timed (r.state n)).starts id = none ∧ (world (r.state n)).daemon.attempts id = none ∧
      (timed (r.state n)).results id = none := by
  obtain ⟨bound, fresh⟩ := startTicketsBounded r boot n
  have empty := fresh bound (Nat.le_refl _)
  exact ⟨bound, empty, unusedTicketHasNoAttemptOrResult r boot n bound empty⟩

/-- An attempt's key and role are those of the original ticket, even after retirement. -/
theorem attemptTicketMatches (r : Runner Original) (boot : Boots r) (n id : Nat) (attempt : Attempt)
    (found : (world (r.state n)).daemon.attempts id = some attempt) :
    ∃ ticket, (timed (r.state n)).starts id = some ticket ∧ ticket.key = attempt.key ∧ ticket.role = attempt.role :=
  (trackedFromBoot r boot n).1 id attempt found

#print axioms attemptTicketMatches
#print axioms unusedTicketHasNoAttemptOrResult
#print axioms freshStartId

end Engine.V7.Contracts.Proofs.R9A
