import Engine.Proofs.R9A.ReadyService

namespace Engine.V7.Contracts.Proofs.R9AReady

open Engine.V6 TimedFleet

private theorem readyIngestFrame {rules : Rules} {s t : RuleRunner.State} {p id}
    (step : RuleRunner.Step rules s p (.ingress (.ready id)) t) :
    t.fleet = s.fleet ∧ t.native.pendingInput = some (.ready id) := by
  cases step
  exact ⟨rfl, rfl⟩

/-- The raw runtime event leaves the observed start clock unchanged and
installs this exact attempt in the urgent buffer. -/
theorem projectedReadyBuffers (r : Runner Original) (input : InputTrace) (arrival id : Nat)
    (ready : (project r input).runtimeReady arrival id) :
    (r.state (arrival + 1)).fleet = (r.state arrival).fleet ∧
      (r.state (arrival + 1)).native.pendingInput = some (.ready id) := by
  change r.event arrival = .ingress (.ready id) at ready
  exact readyIngestFrame (r.nativeStepAt arrival _ ready (by intro _ impossible; cases impossible))

/-- With a live issue drain, a timely valid frame can take the ordinary
handler. The recovery handler supplies the same receive and capture guards;
the hypothetical stored field does not participate in either guard. -/
theorem validReadyPermitsAcceptance (s : RuleRunner.State) (id : SessionId) (frame : RuleRunner.SavedReady)
    (valid : s.validReady id frame) (up : (s.native.drain.ledger s.fleet frame.ticket.key.issue).process ≠ .crashed)
    (epoch : Original.permitsEpoch s.fleet frame.ticket.key) (keeps : s.keepsMode s.fleet)
    (timely : s.fleet.now < frame.ticket.dueAt) : Original.readyPermitted s id := by
  let probe : RuleRunner.State := { s with native := { s.native with
    savedReady := put s.native.savedReady id (some frame), pendingInput := none } }
  have probeValid : probe.validReady id frame := valid
  obtain ⟨next, handler, _, _, _⟩ := R9A.savedReadyRecoveryEnabled probe id frame (by simp [probe, put])
    probeValid up epoch keeps rfl
  cases handler
  expose_names
  have same : frame_1 = frame := by simpa [probe, put] using saved.symm
  subst frame_1
  exact ⟨frame.ticket, _, valid.1, valid.2.1, current, timely, receives, keepsMode, drain⟩

/-- A live, exact buffered frame cannot be discarded. A crashed drain is
allowed to keep it durably; a duplicate uses the already saved frame. -/
theorem validBufferedReadyCannotDiscard {s t : RuleRunner.State} {p : Part} {id : SessionId}
    {frame : RuleRunner.SavedReady} {limits : Limits}
    (configured : s.native.limits = some limits) (valid : s.validReady id frame)
    (fresh : s.native.savedReady id = none) (arrival : frame.arrival = s.fleet.now)
    (epoch : Original.permitsEpoch s.fleet frame.ticket.key) (keeps : s.keepsMode s.fleet) :
    ¬ RuleRunner.Step Original s p (.discardReady id) t := by
  intro move
  cases move
  expose_names
  by_cases down : (s.native.drain.ledger s.fleet frame.ticket.key.issue).process = .crashed
  · exact notDeferred ⟨frame, rfl, by rw [configured]; rfl, fresh, arrival, valid, down⟩
  · exact inactive (validReadyPermitsAcceptance s id frame valid down epoch keeps (arrival ▸ valid.2.2.2.1))

/-- Once the urgent frame is buffered, the next configured edge has only
three possible labels; no normal fleet action or clock edge can intervene. -/
theorem configuredReadyTakesUrgentHandler (r : Runner Original) (input : InputTrace) {limits : Limits}
    (configured : (r.state 0).native.limits = some limits) (arrival id : Nat)
    (ready : (project r input).runtimeReady arrival id) :
    RuleRunner.NativeUrgency.handles (.ready id) (r.event (arrival + 1)) :=
  r.originalHandlesBuffered (arrival + 1) ((r.configurationIsImmutable _).trans configured)
    (projectedReadyBuffers r input arrival id ready).2

private theorem discardedSavedFrame {rules : Rules} {s t : RuleRunner.State} {p id frame}
    (step : RuleRunner.Step rules s p (.discardReady id) t)
    (saved : s.native.savedReady id = some frame) (valid : s.validReady id frame) :
    t.native.savedReady id = some frame ∧ t.validReady id frame := by
  cases step
  exact ⟨saved, valid⟩

private theorem retainedSavedFrame {rules : Rules} {s t : RuleRunner.State} {p id}
    (step : RuleRunner.Step rules s p (.retainReady id) t) :
    ∃ frame, t.native.savedReady id = some frame ∧ t.validReady id frame ∧
      s.validReady id frame ∧ frame.arrival = s.fleet.now := by
  cases step
  expose_names
  exact ⟨frame, by simp [put], retain.2.2.2.2.1, retain.2.2.2.2.1, retain.2.2.2.1⟩

/-- A cached frame is not needed by the live path. The crash path either
already has a frame or records one at the buffered sample's clock. -/
theorem validBufferedReadyHandled (r : Runner Original) (input : InputTrace) {limits : Limits}
    (configured : (r.state 0).native.limits = some limits) (arrival id : Nat)
    (ready : (project r input).runtimeReady arrival id) (frame : RuleRunner.SavedReady)
    (valid : (r.state (arrival + 1)).validReady id frame)
    (atSample : frame.arrival = (timed (r.state (arrival + 1))).now)
    (epoch : Original.permitsEpoch (timed (r.state (arrival + 1))) frame.ticket.key)
    (keeps : (r.state (arrival + 1)).keepsMode (timed (r.state (arrival + 1))))
    (previous : ∀ saved, (r.state (arrival + 1)).native.savedReady id = some saved →
      (r.state (arrival + 1)).validReady id saved ∧ saved.ticket = frame.ticket ∧
        saved.arrival ≤ (timed (r.state arrival)).now) :
    Seen r (arrival + 1) (.connected id) ∨
      ∃ saved, (r.state (arrival + 2)).native.savedReady id = some saved ∧
        (r.state (arrival + 2)).validReady id saved ∧ saved.ticket = frame.ticket ∧
        saved.arrival ≤ (timed (r.state arrival)).now := by
  have cfg := ((r.configurationIsImmutable (arrival + 1)).trans configured)
  have clock := congrArg TimedFleet.State.now (projectedReadyBuffers r input arrival id ready).1
  rcases configuredReadyTakesUrgentHandler r input configured arrival id ready with accepted | discarded | retained
  · exact Or.inl (by change timedEvent (r.event (arrival + 1)) = _; rw [accepted]; rfl)
  · have move := r.nativeStepAt (arrival + 1) _ discarded (by intro a impossible; cases impossible)
    have policy : r.policy (arrival + 1) = Original := by simp [Runner.policy]
    rw [policy] at move
    cases saved : (r.state (arrival + 1)).native.savedReady id with
    | none => exact (validBufferedReadyCannotDiscard cfg valid saved atSample epoch keeps move).elim
    | some actual =>
      obtain ⟨good, exactTicket, age⟩ := previous actual saved
      exact Or.inr ⟨actual, (discardedSavedFrame move saved good).1, (discardedSavedFrame move saved good).2, exactTicket, age⟩
  · have move := r.nativeStepAt (arrival + 1) _ retained (by intro a impossible; cases impossible)
    obtain ⟨actual, stored, remains, good, sampled⟩ := retainedSavedFrame move
    have ticket := Option.some.inj (good.1.1.symm.trans valid.1.1)
    exact Or.inr ⟨actual, stored, remains, ticket, Nat.le_of_eq (sampled.trans clock)⟩

theorem timelyReadyPrefixSafe (r : Runner Original) (input : InputTrace) {limits : Limits}
    (configured : (r.state 0).native.limits = some limits) (arrival id : Nat) (ticket : StartClock)
    (ready : (project r input).runtimeReady arrival id) (timely : (timed (r.state arrival)).now < ticket.dueAt) :
    ∀ n, arrival ≤ n → n ≤ arrival + 1 →
      (¬ Seen r n (.timeout id) ∧ ¬ Seen r n (.runtimeRefused id) ∧ ¬ (project r input).queueExpired n id) ∧
      (timed (r.state n)).now < ticket.dueAt := by
  intro n lo hi
  have verdict : n = arrival ∨ n = arrival + 1 := by omega
  rcases verdict with same | next
  · subst n
    change r.event arrival = .ingress (.ready id) at ready
    refine ⟨?_, timely⟩
    simp [Seen, timedEvent, ready, RuleRunner.Event.capturedFleet, projectedQueueExpiry]
  · subst n
    refine ⟨?_, ?_⟩
    · rcases configuredReadyTakesUrgentHandler r input configured arrival id ready with selected | selected | selected <;>
        simp [Seen, timedEvent, RuleRunner.Event.capturedFleet, projectedQueueExpiry, selected]
    · change (r.state (arrival + 1)).fleet.now < _
      rw [(projectedReadyBuffers r input arrival id ready).1]
      exact timely

#print axioms projectedReadyBuffers
#print axioms validReadyPermitsAcceptance
#print axioms validBufferedReadyCannotDiscard
#print axioms configuredReadyTakesUrgentHandler
#print axioms validBufferedReadyHandled
#print axioms timelyReadyPrefixSafe

end Engine.V7.Contracts.Proofs.R9AReady
