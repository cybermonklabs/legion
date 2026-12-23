import Engine.Contracts

namespace Engine.V7.Contracts.Proofs.R9A

open Engine.V6 TimedFleet

private def workerClock (s : TimedFleet.State) (key : EscalationKey) : StartClock :=
  ⟨key, .worker, s.now + s.startLimit⟩

private def workerWritten (s : TimedFleet.State) (key : EscalationKey) (id : SessionId)
    (row : Issue) (req : V3.RequestKey) (work : V3.WorkRequest) : TimedFleet.State :=
  let w := s.fleet.engine.world
  { s with
    fleet := { s.fleet with engine := { s.fleet.engine with world := { w with daemon := {
      w.daemon with
      attempts := put w.daemon.attempts id (some ⟨key, .worker, .pending⟩)
      workerTickets := put w.daemon.workerTickets id (some ⟨key, req, work, id, row.modeEpoch⟩) } } } }
    starts := put s.starts id (some (workerClock s key)) }

private theorem workerQueue {s : RuleRunner.State} {row : Issue} {key : EscalationKey} {id : SessionId}
    {req : V3.RequestKey} {work : V3.WorkRequest} (found : (world s).dispatch.issues key.issue = some row)
    (stepless : row.stepless = true) (fresh : s.fleet.starts id = none) :
    NativeDrain.captureQueue s.native.drain s.fleet (workerWritten s.fleet key id row req work)
      (.worker key id) key.issue (.start, id) = some ⟨id, .start, .a2, row.modeEpoch⟩ := by
  change (if decide (id = id ∧ key.issue = key.issue ∧ s.fleet.starts id = none) &&
      ((workerWritten s.fleet key id row req work).starts id).any (fun ticket => decide (ticket.key = key)) then
    ((NativeDrain.world s.fleet).dispatch.issues key.issue).map (fun issue =>
      (⟨id, .start, NativeDrain.issueMode issue, issue.modeEpoch⟩ : OpaqueModeDrain.Effect)) else none) = _
  simp [workerWritten, workerClock, put, fresh, NativeDrain.issueMode]
  exact ⟨row, found, stepless, rfl⟩

private theorem workerDrainPermit (s : RuleRunner.State) (key : EscalationKey) (id : SessionId)
    (row : Issue) (req : V3.RequestKey) (work : V3.WorkRequest)
    (found : (world s).dispatch.issues key.issue = some row) (stepless : row.stepless = true)
    (fresh : s.fleet.starts id = none) (stampFresh : (s.native.drain.rows key.issue).effects (.start, id) = none)
    (active : (s.native.drain.ledger s.fleet key.issue).activeAt row ⟨id, .start, .a2, row.modeEpoch⟩) :
    s.native.drain.permitsFleet s.fleet (.worker key id) (workerWritten s.fleet key id row req work) .original := by
  let t := workerWritten s.fleet key id row req work
  refine ⟨fun i issue stored => ⟨issue, stored, rfl, rfl⟩, ?_, ?_⟩
  · rintro i ⟨kind, other⟩ effect queued
    cases kind <;> try cases queued
    by_cases idMatch : other = id
    · subst other
      by_cases issueMatch : i = key.issue
      · subst i
        have identified := Option.some.inj ((workerQueue (req := req) (work := work) found stepless fresh).symm.trans queued)
        subst effect
        exact ⟨rfl, stampFresh, row, found, active⟩
      · change (if decide (id = id ∧ key.issue = i ∧ s.fleet.starts id = none) &&
            (t.starts id).any (fun ticket => decide (ticket.key = key)) then
          ((NativeDrain.world s.fleet).dispatch.issues i).map (fun issue =>
            (⟨id, .start, NativeDrain.issueMode issue, issue.modeEpoch⟩ : OpaqueModeDrain.Effect)) else none) = _ at queued
        simp [Ne.symm issueMatch] at queued
    · change (if decide (id = other ∧ key.issue = i ∧ s.fleet.starts other = none) &&
          (t.starts other).any (fun ticket => decide (ticket.key = key)) then
        ((NativeDrain.world s.fleet).dispatch.issues i).map (fun issue =>
          (⟨other, .start, NativeDrain.issueMode issue, issue.modeEpoch⟩ : OpaqueModeDrain.Effect)) else none) = _ at queued
      simp [Ne.symm idMatch] at queued
  · rintro i ⟨kind, other⟩ took
    cases kind <;> cases took

/-- A committed, exactly stamped worker request admits its own new worker
intent under the ordinary current-epoch and release gates. This writes a
ticket, never a running session or a purported first-turn receipt. -/
theorem owedWorkerCanAuthor (s : RuleRunner.State) (key : EscalationKey) (id : SessionId)
    (owed : WorkerOwed s key id) (openRelease : s.fleet.fleet.startsOpen)
    (slot : key.issue ∈ (world s).daemon.slots) (fresh : s.fleet.starts id = none)
    (noResult : s.fleet.results id = none) (unsent : s.fleet.sent id = none)
    (quiet : s.native.pendingInput = none) (keeps : s.keepsMode s.fleet)
    (olderRetired : Original.permitsEpoch s.fleet key)
    (online : ∀ cursor, s.gap = some cursor → cursor.connected = true ∧ (cursor.withFleet s.fleet).beforeNewAct key)
    (up : (s.native.drain.ledger s.fleet key.issue).process ≠ .crashed)
    (stampFresh : (s.native.drain.rows key.issue).effects (.start, id) = none) :
    ∃ event next, timedEvent event = some (.worker key id) ∧ RuleRunner.Step Original s .daemon event next ∧
      RuleRunner.NativeUrgency.permits Original s event ∧ PendingStart next id (workerClock s.fleet key) ∧
      next.fleet.fleet.release = s.fleet.fleet.release := by
  obtain ⟨current, admitted, unused, native, authorized⟩ := owed
  obtain ⟨row, found, sameRun, active⟩ := current
  obtain ⟨owner, ownerAt, _, stepless, phase, epoch⟩ := native
  have sameRow := Option.some.inj (found.symm.trans ownerAt)
  subst owner
  have authorization := authorized
  obtain ⟨request, work, recorded, requestEpoch, chosen, _⟩ := authorization
  let t := workerWritten s.fleet key id row request work
  have engine : Engine.V7.Step s.fleet.fleet.engine .daemon (.workerIntent key id) t.fleet.engine :=
    .workerIntent _ _ _ _ _ _ found sameRun active slot recorded requestEpoch chosen unused
  have edge : TimedFleet.Step s.fleet .daemon (.worker key id) t :=
    .worker _ _ _ _ (.engine _ _ _ _ engine trivial ⟨openRelease, admitted⟩) fresh noResult
  have alive : (s.native.drain.ledger s.fleet key.issue).activeAt row ⟨id, .start, .a2, row.modeEpoch⟩ :=
    ⟨up, phase, epoch, rfl, by simp [NativeDrain.issueMode, stepless]⟩
  have captures : s.native.drain.permitsFleet s.fleet (.worker key id) t .original :=
    workerDrainPermit s key id row request work found stepless fresh stampFresh alive
  have throughNative : Original.permitsNativeFleet s (.worker key id) t := by
    unfold RuleRunner.Rules.permitsNativeFleet
    split
    · trivial
    · exact ⟨by simp [RuleRunner.Rules.allowsNormal, quiet], trivial, olderRetired,
        Or.inl ⟨row, found, sameRun, stepless, phase, epoch⟩, Or.inl authorized⟩
  have throughDrain : Original.permitsDrainFleet s (.worker key id) t := by
    unfold RuleRunner.Rules.permitsDrainFleet
    split
    · trivial
    · exact captures
  have priority (event : RuleRunner.Event) : RuleRunner.NativeUrgency.permits Original s event :=
    Or.inr (Or.inl (by simp [RuleRunner.Rules.allowsNormal, quiet]))
  have pending {after : RuleRunner.State} (nextFleet : after.fleet = t) :
      PendingStart after id (workerClock s.fleet key) := by
    change after.fleet.starts id = _ ∧ after.fleet.sent id = _ ∧ after.fleet.results id = _ ∧
      after.fleet.fleet.engine.world.daemon.attempts id = _
    rw [nextFleet]
    exact ⟨by simp [t, workerWritten, put], unsent, noResult, by simp [t, workerWritten, workerClock, put]⟩
  cases route : s.gap with
  | none =>
    exact ⟨.fleet _, _, rfl, .fleet s (.native edge) (RuleRunner.State.keepsModeAtOfKeepsMode keeps)
      route trivial (Or.inl rfl) throughNative throughDrain, priority _, pending rfl, rfl⟩
  | some c =>
    let g := c.withFleet s.fleet
    have usable := online c route
    have viaGap : GapControls.Step .original g .daemon (.fleet (.worker key id)) (g.afterFleet .daemon t) :=
      .native g edge (Or.inr usable.1) (Or.inl usable.2)
    have nativeGap : Original.permitsNativeGap s (.fleet (.worker key id)) t := by
      cases configured : s.native.limits <;> simp [RuleRunner.Rules.permitsNativeGap, configured, throughNative]
    have drainGap : Original.permitsDrainGap s (.fleet (.worker key id)) t := by
      cases configured : s.native.limits <;> simp [RuleRunner.Rules.permitsDrainGap, configured, throughDrain]
    exact ⟨.gap (.fleet _), _, rfl, .gap s route viaGap (RuleRunner.State.keepsModeAtOfKeepsMode keeps)
      (Or.inl rfl) nativeGap drainGap, priority _, pending rfl, rfl⟩

#print axioms owedWorkerCanAuthor

end Engine.V7.Contracts.Proofs.R9A
