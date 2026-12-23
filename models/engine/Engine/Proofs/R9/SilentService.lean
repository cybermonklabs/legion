import Engine.Contracts

namespace Engine.V7.Contracts.Proofs.R9

open Engine.V6 TimedFleet

private abbrev nudgeLabel (id : Nat) : TimedFleet.Event :=
  .base (.engine (.engine (.nudgeArchitect id)))

/-- Every quiet, connected sample with an open due duty, its actual reader,
and no durable nudge offers the exact daemon handler. -/
theorem dueNudgeOffered (s : RuleRunner.State) (id : Nat) (owed : OwedRecord) (attempt : SessionId)
    (stored : (world s).dispatch.obligations id = some owed)
    (pending : (world s).dispatch.decided id = none) (due : owed.deadline ≤ s.fleet.now)
    (notNudged : (world s).daemon.nudged id = none)
    (running : (world s).daemon.attempts attempt = some ⟨owed.key, .architect, .running⟩)
    (quiet : s.native.pendingInput = none) (keeps : s.keepsMode s.fleet)
    (replay : ∀ cursor, s.gap = some cursor → cursor.connected = true) :
    ∃ e t, timedEvent e = some (nudgeLabel id) ∧ RuleRunner.Step Original s .daemon e t ∧
      RuleRunner.NativeUrgency.permits Original s e := by
  let w := world s
  let w' := { w with daemon := { w.daemon with nudged := put w.daemon.nudged id (some s.fleet.now) } }
  let f := { fleet s with engine := { (fleet s).engine with world := w' } }
  let event := nudgeLabel id
  let t := s.fleet.afterBase (.engine (.engine (.nudgeArchitect id))) f
  have core : TimedFleet.Step s.fleet .daemon event t :=
    .base _ _ _ _ (.engine _ _ _ _ (.engine _ _ _ _
      (.nudgeArchitect _ id s.fleet.now owed attempt stored pending due notNudged running) rfl) trivial trivial)
      trivial trivial
  have regular : Original.allowsNormal s.native := by simp [RuleRunner.Rules.allowsNormal, quiet]
  have permitted : Original.permitsNativeFleet s event t := by
    unfold RuleRunner.Rules.permitsNativeFleet
    split
    · trivial
    · exact ⟨regular, trivial⟩
  have drain : Original.permitsDrainFleet s event t := by
    unfold RuleRunner.Rules.permitsDrainFleet
    split
    · trivial
    · refine ⟨fun _ row atCut => ⟨row, atCut, rfl, rfl⟩, ?_, ?_⟩
      · rintro _ ⟨kind, _⟩ _ wrote
        cases kind <;> cases wrote
      · rintro _ ⟨kind, _⟩ wrote
        cases kind <;> cases wrote
  have retained : s.keepsMode t := keeps
  cases gap : s.gap with
  | none =>
    exact ⟨.fleet event, _, rfl, .fleet s (.native core) (RuleRunner.State.keepsModeAtOfKeepsMode retained)
      gap trivial (Or.inl rfl) permitted drain, Or.inr (Or.inl regular)⟩
  | some cursor =>
    have routed : GapControls.Step .original (cursor.withFleet s.fleet) .daemon (.fleet event)
        ((cursor.withFleet s.fleet).afterFleet .daemon t) :=
      .native _ core (Or.inr (replay cursor gap)) (Or.inl trivial)
    have nativeGap : Original.permitsNativeGap s (.fleet event) t := by
      unfold RuleRunner.Rules.permitsNativeGap
      split
      · trivial
      · exact permitted
    have drainGap : Original.permitsDrainGap s (.fleet event) t := by
      unfold RuleRunner.Rules.permitsDrainGap
      split
      · trivial
      · exact drain
    exact ⟨.gap (.fleet event), _, rfl, .gap s gap routed (RuleRunner.State.keepsModeAtOfKeepsMode retained)
      (Or.inl rfl) nativeGap drainGap, Or.inr (Or.inl regular)⟩

/-- Once the exact reader has its due-duty receipt, the daemon's replacement
handler needs neither replay nor a willing reader. It retires that attempt
and preserves the admitted slot, duty clock, and previously recorded nudge. -/
theorem deliveredSilentReplacementOffered (s : RuleRunner.State) (limits : Limits) (id : Nat)
    (owed : OwedRecord) (attempt : SessionId) (nudge delivery : Nat)
    (configured : s.native.limits = some limits) (quiet : s.native.pendingInput = none)
    (stored : (world s).dispatch.obligations id = some owed)
    (pending : (world s).dispatch.decided id = none) (current : s.fleet.current owed.key)
    (reader : NativeSilentArchitect s owed.key attempt)
    (nudged : (world s).daemon.nudged id = some nudge)
    (noWait : ¬ (world s).openPersonWait owed.key)
    (received : s.native.duties.reads (.work id, attempt) = some owed.key)
    (sampled : s.native.firstDeliveryAt (.work id, attempt) = some delivery)
    (elapsed : max nudge delivery + limits.replace owed.key.issue ≤ s.fleet.now)
    (notRetained : s.native.workers.retained (id, owed.deadline) = none) :
    ∃ t, RuleRunner.Step Original s .daemon (.replaceSilent id attempt) t ∧
      RuleRunner.NativeUrgency.permits Original s (.replaceSilent id attempt) ∧
      (world t).daemon.attempts attempt = some ⟨owed.key, .architect, .ended⟩ ∧
      (world t).dispatch.obligations id = some owed ∧ (world t).daemon.nudged id = some nudge ∧
      (fleet t).occupied = (fleet s).occupied := by
  obtain ⟨live, owner, stamp⟩ := reader
  let t := { s with fleet := { s.fleet with
    fleet := s.fleet.afterFailure attempt ⟨owed.key, .architect, s.fleet.now⟩ .endedWithoutAct } }
  refine ⟨t, .replaceSilent s id attempt owed limits nudge configured stored pending current live nudged noWait
    (Or.inl ⟨delivery, received, sampled, elapsed⟩) notRetained (Or.inl ⟨owner, stamp⟩),
    Or.inr (Or.inl (by simp [RuleRunner.Rules.allowsNormal, quiet])), ?_, stored, nudged, rfl⟩
  change put (world s).daemon.attempts attempt (some ⟨owed.key, .architect, .ended⟩) attempt = _
  simp [put]

#print axioms dueNudgeOffered
#print axioms deliveredSilentReplacementOffered

end Engine.V7.Contracts.Proofs.R9
