import Engine.Contracts
import Engine.Proofs.R9.QuietReplay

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
    (noInherited : ¬ s.pendingInheritedWorkerNudge id)
    (current : s.fleet.current owed.key) (reader : NativeSilentArchitect s owed.key attempt)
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
      (.nudgeArchitect _ id s.fleet.now owed attempt stored pending due notNudged reader.1.2) rfl) trivial trivial)
      trivial trivial
  have regular : Original.allowsNormal s.native := by simp [RuleRunner.Rules.allowsNormal, quiet]
  have written : (NativeDrain.world t).daemon.nudged id = some s.fleet.now := by
    change put w.daemon.nudged id (some s.fleet.now) id = some s.fleet.now
    simp [put]
  have permitted : Original.permitsNativeFleet s event t := by
    unfold RuleRunner.Rules.permitsNativeFleet
    split
    · trivial
    · exact ⟨regular, ⟨owed, attempt, stored, pending, current, reader.1, reader.2⟩, written, noInherited, trivial⟩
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
  have noInherited : ¬ s.pendingInheritedWorkerNudge id := by
    rintro ⟨_, _, _, _, _, _, absent⟩
    change (world s).daemon.nudged id = none at absent
    rw [nudged] at absent
    cases absent
  refine ⟨t, .replaceSilent s id attempt owed limits nudge configured stored pending current live nudged noWait
    (Or.inl ⟨delivery, received, sampled, elapsed⟩) notRetained (Or.inl ⟨owner, stamp⟩) noInherited,
    Or.inr (Or.inl (by simp [RuleRunner.Rules.allowsNormal, quiet])), ?_, stored, nudged, rfl⟩
  change put (world s).daemon.attempts attempt (some ⟨owed.key, .architect, .ended⟩) attempt = _
  simp [put]

/-- The clocked nudge is selected if its original reader and exact open
duty persist. Reconnect and urgent service supply the admissible cuts. -/
theorem persistentDueNudgeSelected (r : Runner Original) (n id : Nat) (d : OwedRecord)
    (reader : SessionId) (limits : Limits) (daemon : DaemonService r) (envoy : EnvoyService r)
    (configured : ∀ k, (r.state k).native.limits = some limits)
    (mode : (r.state n).keepsMode (timed (r.state n)))
    (pending : ∀ k ≥ n, (∀ j ≥ n, ¬ (r.owner j = .daemon ∧ Nudged r j id)) →
      (world (r.state k)).dispatch.obligations id = some d ∧
      (world (r.state k)).dispatch.decided id = none ∧ d.deadline ≤ (timed (r.state k)).now ∧
      (world (r.state k)).daemon.nudged id = none ∧ (timed (r.state k)).current d.key ∧
      NativeSilentArchitect (r.state k) d.key reader ∧ ¬ (r.state k).pendingInheritedWorkerNudge id) :
    ∃ k ≥ n, r.owner k = .daemon ∧ Nudged r k id := by
  apply Classical.byContradiction
  intro missing
  apply missing
  apply daemon.1 (nudgeLabel id) trivial n
  intro k since
  obtain ⟨sample, enough, quiet, connected⟩ := nextQuietReplaySample r limits envoy configured n k since mode
  have later := Nat.le_trans since enough
  obtain ⟨stored, openDuty, due, notNudged, current, installed, noInherited⟩ :=
    pending sample later (fun j after picked => missing ⟨j, after, picked⟩)
  obtain ⟨event, t, label, edge, legal⟩ := dueNudgeOffered (r.state sample) id d reader stored openDuty
    due notNudged noInherited current installed quiet (modeFramePersists r n mode sample later) connected
  have fixed : r.policy sample = Original := by simp [Runner.policy]
  exact ⟨sample, enough, event, t, label, fixed.symm ▸ edge, fixed.symm ▸ legal⟩

#print axioms persistentDueNudgeSelected
#print axioms dueNudgeOffered
#print axioms deliveredSilentReplacementOffered

end Engine.V7.Contracts.Proofs.R9
