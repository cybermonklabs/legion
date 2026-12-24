import Engine.Proofs.R9.NativeStampFrame

namespace Engine.V7.Contracts.Proofs.R9BSilent

open Engine.V6 TimedFleet

private theorem nativeAbortRestoresRow {d d' : NativeDrain.State} {f g : TimedFleet.State} {p epoch target}
    (key : EscalationKey) (before : f.current key)
    (phase : (d.ledger f key.issue).phase = .draining .a2 target)
    (move : NativeDrain.Step d f p (.abortSwitch key.issue epoch) d' g) :
    (∃ x, (NativeDrain.world g).dispatch.issues key.issue = some x ∧ key = x.key key.issue ∧
      x.stepless = true ∧ x.modeEpoch = epoch+1) ∧
    (NativeDrain.world g).daemon.attempts = (NativeDrain.world f).daemon.attempts ∧ g.starts = f.starts := by
  cases move
  expose_names
  have native := (OpaqueModeDrain.Phase.draining.inj (draining.symm.trans phase)).1
  subst old
  obtain ⟨row, visible, belongs, _⟩ := before
  have same := Option.some.inj (visible.symm.trans found)
  subst row
  refine ⟨⟨{ x with stepless := true, modeEpoch := epoch+1 }, ?_, belongs, rfl, rfl⟩, rfl, rfl⟩
  simp [NativeDrain.reflect, NativeDrain.world, put]

private theorem modeAbortReturnsA2 {s t : OpaqueModeDrain.State} {p epoch target}
    (before : s.phase = .draining .a2 target)
    (move : OpaqueModeDrain.Step Original.mode s p (.abortSwitch epoch) t) :
    RuleRunner.modeIsA2 t = true ∧ t.epoch = epoch+1 := by
  cases move
  have eq := OpaqueModeDrain.Phase.draining.inj ((by assumption : s.phase = .draining _ _).symm.trans before)
  obtain ⟨rfl, _⟩ := eq
  exact ⟨rfl, congrArg (· + 1) (by assumption : epoch = s.epoch).symm⟩

private theorem attachedAbortRestoresRow {s t : RuleRunner.State} {p epoch target limits}
    (key : EscalationKey) (current : s.fleet.current key)
    (configured : s.native.limits = some limits) (scope : s.modeIssue = some key.issue)
    (phase : (s.native.drain.ledger s.fleet key.issue).phase = .draining .a2 target)
    (move : RuleRunner.Step Original s p (.mode (.abortSwitch epoch)) t) :
    (∃ x, (world t).dispatch.issues key.issue = some x ∧ key = x.key key.issue ∧
      x.stepless = true ∧ x.modeEpoch = epoch+1) ∧
    (world t).daemon.attempts = (world s).daemon.attempts ∧ t.fleet.starts = s.fleet.starts ∧
    t.native.pendingInput = s.native.pendingInput := by
  have phaseEq := (move.attachedControlAgreesAtPhaseEdge configured scope rfl).1.symm.trans phase
  cases move
  expose_names
  have same := Option.some.inj (scope.symm.trans bound)
  rw [← same]
  obtain ⟨wasNative, generation⟩ := modeAbortReturnsA2 phaseEq (by assumption)
  obtain ⟨row, seen, current, _⟩ := current
  refine ⟨⟨{ row with stepless := RuleRunner.modeIsA2 _, modeEpoch := _ }, ?_, current, wasNative, generation⟩,
    rfl, rfl, ?_⟩
  · change put (world s).dispatch.issues key.issue (((world s).dispatch.issues key.issue).map _) _ = _
    simp [seen, put]
  · unfold RuleRunner.NativeState.afterAttachedMode
    split <;> rfl

private theorem nativeAbortKeepsBuffer {s t : RuleRunner.State} {p issue epoch}
    (step : RuleRunner.Step Original s p (.drain (.abortSwitch issue epoch)) t) :
    t.native.pendingInput = s.native.pendingInput := by cases step; rfl

/-- The selected abort reflects the same run as native at the restored epoch. -/
theorem actualAbortRestoresNativeOwnership (r : Runner Original) (m epoch : Nat) (key : EscalationKey)
    (target : OpaqueModeDrain.Mode) (limits : Limits) (configured : (r.state m).native.limits = some limits)
    (present : (timed (r.state m)).current key)
    (aborted : CutoverConclusion r m key.issue epoch .a2 target true) :
    RuleRunner.nativeDeciderOwns (r.state (m+1)).native.drain (timed (r.state (m+1))) key := by
  obtain ⟨_, route, phase, _, _, installed, newEpoch, _⟩ := aborted
  have pinned : r.policy m = Original := by simp [Runner.policy]
  have row : ∃ x, (world (r.state (m+1))).dispatch.issues key.issue = some x ∧
      key = x.key key.issue ∧ x.stepless = true ∧ x.modeEpoch = epoch+1 := by
    rcases route with native | ⟨bound, attached⟩
    · have move := r.nativeStepAt m _ native (by intro _ impossible; cases impossible)
      exact (nativeAbortRestoresRow key present phase move.drainEffect).1
    · have move := r.nativeStepAt m _ attached (by intro _ impossible; cases impossible)
      rw [pinned] at move
      exact (attachedAbortRestoresRow key present configured bound phase move).1
  obtain ⟨x, found, same, stepless, era⟩ := row
  exact ⟨x, found, same, stepless, installed, newEpoch.trans era.symm⟩

#print axioms actualAbortRestoresNativeOwnership

/-- At a real A2 abort, native ownership is restored in the successor
state without consuming the old reader, its ticket, or its start stamp.
The empty urgency buffer makes that exact stale reader immediately retireable. -/
theorem abortOffersStaleRetirement (r : Runner Original) (m epoch id old : Nat) (key : EscalationKey)
    (target : OpaqueModeDrain.Mode) (limits : Limits) (configured : (r.state m).native.limits = some limits)
    (present : (timed (r.state m)).current key) (reader : (world (r.state m)).currentArchitect key id)
    (ticket : StartClock) (stored : (timed (r.state m)).starts id = some ticket)
    (sameKey : ticket.key = key) (role : ticket.role = .architect)
    (stamped : ((r.state m).native.drain.rows key.issue).effects (.start, id) = some ⟨id, .start, .a2, old⟩)
    (older : old < epoch+1)
    (aborted : CutoverConclusion r m key.issue epoch .a2 target true) :
    ∃ t, RuleRunner.Step (r.policy (m+1)) (r.state (m+1)) .daemon (.retireOlder id) t ∧
      RuleRunner.NativeUrgency.permits (r.policy (m+1)) (r.state (m+1)) (.retireOlder id) := by
  have pinned (k : Nat) : r.policy k = Original := by simp [Runner.policy]
  have cut := aborted
  obtain ⟨_, route, phase, _, _, installed, newEpoch, _⟩ := cut
  have quiet : (r.state m).native.pendingInput = none := by
    cases buffer : (r.state m).native.pendingInput with
    | none => rfl
    | some item =>
      have urgent := r.originalHandlesBuffered m configured buffer
      rcases route with label | ⟨_, label⟩ <;> rw [label] at urgent <;> cases item <;>
        simp [RuleRunner.NativeUrgency.handles] at urgent
  have result : (∃ row, (world (r.state (m+1))).dispatch.issues key.issue = some row ∧
        key = row.key key.issue ∧ row.stepless = true ∧ row.modeEpoch = epoch+1) ∧
      (world (r.state (m+1))).daemon.attempts = (world (r.state m)).daemon.attempts ∧
      (timed (r.state (m+1))).starts = (timed (r.state m)).starts ∧
      (r.state (m+1)).native.pendingInput = (r.state m).native.pendingInput := by
    rcases route with native | ⟨bound, attached⟩
    · have move := r.nativeStepAt m _ native (by intro _ impossible; cases impossible)
      rw [pinned] at move
      have facts := nativeAbortRestoresRow key present phase move.drainEffect
      exact ⟨facts.1, facts.2.1, facts.2.2, nativeAbortKeepsBuffer move⟩
    · have move := r.nativeStepAt m _ attached (by intro _ impossible; cases impossible)
      rw [pinned] at move
      exact attachedAbortRestoresRow key present configured bound phase move
  obtain ⟨⟨row, found, keyEq, stepless, epochEq⟩, attempts, tickets, buffer⟩ := result
  have own : RuleRunner.nativeDeciderOwns (r.state (m+1)).native.drain (timed (r.state (m+1))) key :=
    ⟨row, found, keyEq, stepless, installed, newEpoch.trans epochEq.symm⟩
  have config := (r.configurationIsImmutable (m+1)).trans ((r.configurationIsImmutable m).symm.trans configured)
  have stamp := R9.queuedEffectPersists r m key.issue (.start, id) _ stamped (m+1) (Nat.le_succ _)
  have stale : (r.state (m+1)).staleNativeIncumbent id ⟨key, .architect, .running⟩ :=
    ⟨by rw [config]; rfl, rfl, own, ticket, old, tickets.symm ▸ stored, sameKey, role, stamp, newEpoch.symm ▸ older⟩
  rw [pinned]
  exact ⟨_, .retireOlder _ id _ row (attempts.symm ▸ reader.2) found (Or.inr stale)
      (show AttemptPhase.running ≠ .ended by decide),
    Or.inr (Or.inl (by simp [RuleRunner.Rules.allowsNormal, buffer.trans quiet]))⟩

#print axioms abortOffersStaleRetirement

/-- Even if every A2 abort is followed immediately by another fence,
each restore offers the same retirement label for the stale reader. -/
theorem repeatedAbortsRetireExactReader (r : Runner Original) (n id old : Nat)
    (key : EscalationKey) (limits : Limits) (daemon : DaemonService r)
    (config : ∀ k, (r.state k).native.limits = some limits)
    (aborts : ∀ j ≥ n, ∃ m ≥ j, ∃ epoch target ticket,
      CutoverConclusion r m key.issue epoch .a2 target true ∧
      (timed (r.state m)).current key ∧ (world (r.state m)).currentArchitect key id ∧
      (timed (r.state m)).starts id = some ticket ∧ ticket.key = key ∧ ticket.role = .architect ∧
      ((r.state m).native.drain.rows key.issue).effects (.start, id) = some ⟨id, .start, .a2, old⟩ ∧
      old < epoch+1) :
    ∃ k ≥ n, r.event k = .retireOlder id ∧ ∃ attempt,
      (world (r.state k)).daemon.attempts id = some attempt ∧
      (world (r.state (k+1))).daemon.attempts id = some { attempt with phase := .ended } := by
  apply r.retireWhenRecurring n id daemon
  intro j lower
  obtain ⟨m, later, epoch, target, ticket, abort, current, reader, saved, sameKey, role, stamp, older⟩ := aborts j lower
  obtain ⟨t, step, priority⟩ := abortOffersStaleRetirement r m epoch id old key target limits
    (config m) current reader ticket saved sameKey role stamp older abort
  exact ⟨m+1, Nat.le_trans later (Nat.le_succ _), t, step, priority⟩

#print axioms repeatedAbortsRetireExactReader

end Engine.V7.Contracts.Proofs.R9BSilent
