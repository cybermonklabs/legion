import Engine.Contracts

namespace Engine.V7.Contracts.Proofs.R9ARecovery

open Engine.V6 TimedFleet

private theorem uncapturedWithoutLimits {rules : Rules} {s t : RuleRunner.State} {p event e}
    (move : RuleRunner.Step rules s p event t) (unconfigured : s.native.limits = none)
    (label : event.capturedFleet = some e) : t.native.duties = s.native.duties := by
  cases move <;> simp [RuleRunner.Event.capturedFleet] at label
  case gap =>
    cases ‹GapControls.Event› <;> simp at label
    simp [RuleRunner.NativeState.captureGap, unconfigured]
  all_goals simp [RuleRunner.NativeState.captureFleet, unconfigured]

private theorem sameDutiesHasNoNewSequence (s : NativeDuties.State) (id : SessionId) :
    NativeDuties.failureSequenceAt s s id = none := by
  cases found : s.failures id <;> simp [NativeDuties.failureSequenceAt, found]

/-- The runner only captures a fresh worker-failure row on this fleet route
when native limits are installed. The failure's timed result is a different
record from its native recovery sequence. -/
theorem unconfiguredFleetEdgeHasNoFailureSequence {rules : Rules} (r : Runner rules)
    (input : InputTrace) (n id : Nat) {event : TimedFleet.Event}
    (unconfigured : (r.state n).native.limits = none) (label : (r.event n).capturedFleet = some event) :
    (project r input).failureSequence n id = none := by
  have move := r.nativeStepAt n _ rfl (by
    intro action bad
    rw [bad] at label
    cases label)
  change NativeDuties.failureSequenceAt (r.state n).native.duties (r.state (n + 1)).native.duties id = none
  rw [uncapturedWithoutLimits move unconfigured label]
  exact sameDutiesHasNoNewSequence _ _

/-- At an exact unconfigured observed worker failure, the session-source exit
in RecoveryRecords cannot apply, even if a later step captures another failure. -/
theorem unconfiguredWorkerFailureRequiresRunReplacement {rules : Rules} (r : Runner rules)
    (input : InputTrace) (n i m attempt : Nat) (req : V3.RequestKey) {event : TimedFleet.Event}
    (unconfigured : (r.state m).native.limits = none) (label : (r.event m).capturedFleet = some event)
    (intent : (project r input).actionIntent n i (.worker req)) (later : n ≤ m)
    (failed : WorkerFailureAt r (project r input) (n + 1) m i req attempt)
    (records : RecoveryRecords r (project r input)) :
    ∃ k ≥ m, IssueReplaced r k ⟨i, req.runEpoch⟩ := by
  obtain ⟨k, after, replaced | ⟨seq, _, _, found, _⟩⟩ :=
    records.2.2.2.2.2 n i req m attempt intent later failed
  · exact ⟨k, after, replaced⟩
  · rw [unconfiguredFleetEdgeHasNoFailureSequence r input m attempt unconfigured label] at found
    cases found

#print axioms unconfiguredFleetEdgeHasNoFailureSequence
#print axioms unconfiguredWorkerFailureRequiresRunReplacement

private def fixtureKey : EscalationKey := ⟨0, 0⟩
private def fixtureTicket : StartClock := ⟨fixtureKey, .worker, 1⟩

private def failureFixture (merge : OpaqueMerge.State) : RuleRunner.State :=
  { merge, mode := OpaqueModeDrain.initial .a2
    fleet := {
      now := 1
      starts := put (fun _ => none) 5 (some fixtureTicket)
      sent := put (fun _ => none) 5 (some ())
      fleet := { engine := { world := { daemon := {
        attempts := put (fun _ => none) 5 (some ⟨fixtureKey, .worker, .pending⟩) } } } } } }

/-- The timed failure is the same observed first worker failure in both arms.
Only the configured lane records its native recovery sequence. This tests the
edge, not a fair continuation from boot. -/
theorem timeoutWithAndWithoutNativeLimits (merge : OpaqueMerge.State) :
    ∃ s t : RuleRunner.State,
      RuleRunner.Step Original s .daemon (.fleet (.timeout 5)) t ∧
      s.native.limits = none ∧
      NativeDuties.failedWorker s.fleet t.fleet .timeout 5 = some ⟨0, 0⟩ ∧
      NativeDuties.failureSequenceAt s.native.duties t.native.duties 5 = none ∧
      let configured := { s.native with limits := some {} }
      NativeDuties.failureSequenceAt configured.duties
        (configured.captureFleet s.fleet (.timeout 5) t.fleet).duties 5 = some 0 := by
  let s := failureFixture merge
  let f := { s.fleet with
    fleet := s.fleet.afterFailure 5 fixtureTicket .firstTurnTimedOut
    results := put s.fleet.results 5 (some (.timedOut s.fleet.now)) }
  let t := { s with fleet := f, native := s.native.captureFleet s.fleet (.timeout 5) f }
  have native : TimedFleet.Step s.fleet .daemon (.timeout 5) f :=
    .timeout _ 5 fixtureTicket ⟨rfl, rfl, rfl⟩ (show 1 ≤ 1 from Nat.le_refl 1)
  have move : RuleRunner.Step Original s .daemon (.fleet (.timeout 5)) t :=
    .fleet s (.native native) (by intro _ impossible; cases impossible)
      rfl trivial (Or.inl rfl) trivial trivial
  exact ⟨s, t, move, rfl, rfl, rfl, rfl⟩

#print axioms timeoutWithAndWithoutNativeLimits

end Engine.V7.Contracts.Proofs.R9ARecovery
