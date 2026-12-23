import Engine.Proofs.R9A.ReadyService

namespace Engine.V7.Contracts.Proofs.R9AReady

open Engine.V6 TimedFleet

/-- The raw runtime event leaves the observed start clock unchanged and
installs this exact attempt in the urgent buffer. -/
theorem projectedReadyBuffers (r : Runner Original) (input : InputTrace) (arrival id : Nat)
    (ready : (project r input).runtimeReady arrival id) :
    (r.state (arrival + 1)).fleet = (r.state arrival).fleet ∧
      (r.state (arrival + 1)).native.pendingInput = some (.ready id) := by
  change r.event arrival = .ingress (.ready id) at ready
  have move := r.nativeStepAt arrival _ ready (by intro _ impossible; cases impossible)
  cases move
  exact ⟨rfl, rfl⟩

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
  exact ⟨frame.ticket, _, valid.1, valid.2.1, by assumption, timely,
    by assumption, by assumption, by assumption⟩

/-- A live, exact buffered frame cannot be discarded. A crashed drain is
allowed to keep it durably; a duplicate uses the already saved frame. -/
theorem validBufferedReadyCannotDiscard {s t : RuleRunner.State} {p : Part} {id : SessionId}
    {frame : RuleRunner.SavedReady} {limits : Limits}
    (configured : s.native.limits = some limits) (valid : s.validReady id frame)
    (fresh : s.native.savedReady id = none) (arrival : frame.arrival = s.fleet.now)
    (epoch : Original.permitsEpoch s.fleet frame.ticket.key) (keeps : s.keepsMode s.fleet) :
    ¬ RuleRunner.Step Original s p (.discardReady id) t := by
  intro move
  cases move with
  | discardReady buffered inactive notDeferred =>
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

#print axioms projectedReadyBuffers
#print axioms validReadyPermitsAcceptance
#print axioms validBufferedReadyCannotDiscard
#print axioms configuredReadyTakesUrgentHandler

end Engine.V7.Contracts.Proofs.R9AReady
