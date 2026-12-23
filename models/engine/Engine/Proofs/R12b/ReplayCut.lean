import Engine.Contracts
import Engine.FleetAdmissionWitness

namespace Engine.V7.Proofs.R12b

open Engine.V6 Contracts TimedFleet

private def withoutSnapshot (s : GapControls.State) : GapControls.State :=
  { s with connected := true, acknowledged := s.published }

private def liftGap (s : RuleRunner.State) (e : GapControls.Event) (next : GapControls.State) : RuleRunner.State :=
  { s with
    fleet := next.fleet
    gap := some next.cursor
    native := s.native.captureGap s.fleet e next.fleet }

/-- Both policies reconnect the same disconnected cursor. Acknowledgement
and the fleet stay identical; only the mutant keeps the older observation. -/
theorem exactReconnectFork {s : RuleRunner.State} {cursor : GapControls.Cursor} {issue : IssueId}
    (tracked : s.gap = some cursor) (offline : cursor.connected = false)
    (unattached : s.modeIssue = none)
    (older : cursor.observed.issues issue ≠ (GapControls.Snapshot.read s.fleet).issues issue) :
    ∃ good bad : RuleRunner.State, ∃ g b : GapControls.Cursor,
      RuleRunner.Step Original s .daemon (.gap (.reconnect cursor.published)) good ∧
      RuleRunner.Step { gap := .losesGapSnapshot } s .daemon (.gap (.reconnect cursor.published)) bad ∧
      good.gap = some g ∧ bad.gap = some b ∧ good.fleet = s.fleet ∧ bad.fleet = s.fleet ∧
      g.acknowledged = cursor.published ∧ b.acknowledged = cursor.published ∧
      g.observed.issues issue = (GapControls.Snapshot.read s.fleet).issues issue ∧
      b.observed.issues issue ≠ (GapControls.Snapshot.read s.fleet).issues issue := by
  let source := cursor.withFleet s.fleet
  let event : GapControls.Event := .reconnect cursor.published
  have keeps (f : TimedFleet.State) : s.keepsModeAt (.gap event) f := by
    intro i found
    rw [unattached] at found
    cases found
  have permits (rules : Rules) (f : TimedFleet.State) : rules.permitsNativeGap s event f := by
    cases configured : s.native.limits <;> simp [RuleRunner.Rules.permitsNativeGap, configured, event]
  have drain (rules : Rules) (f : TimedFleet.State) : rules.permitsDrainGap s event f := by
    cases configured : s.native.limits <;> simp [RuleRunner.Rules.permitsDrainGap, configured, event]
  have normal : GapControls.Step .original source .daemon event source.reconcile :=
    .reconnect _ (Or.inl offline)
  have skipped : GapControls.Step .losesGapSnapshot source .daemon event (withoutSnapshot source) :=
    .skipSnapshot _ rfl (Or.inl offline)
  have goodStep : RuleRunner.Step Original s .daemon (.gap event) (liftGap s event source.reconcile) :=
    .gap s tracked normal (keeps _) trivial (permits Original _) (drain Original _)
  let faulty : Rules := { gap := .losesGapSnapshot }
  have badStep : RuleRunner.Step faulty s .daemon (.gap event) (liftGap s event (withoutSnapshot source)) :=
    .gap s tracked skipped (keeps _) trivial (permits faulty _) (drain faulty _)
  exact ⟨_, _, _, _, goodStep, badStep,
    rfl, rfl, rfl, rfl, rfl, rfl, rfl, older⟩

/-- The observed wrong issue row contradicts the recovery rule for the
actual selected reconnect, not a replay at some different watermark. -/
theorem staleReconnectRefutesReplay {rules : Rules} {r : Runner rules} {b : Boundary} {n issue mark}
    {cursor : GapControls.Cursor} (taken : r.event n = .gap (.reconnect mark))
    (observed : (r.state (n + 1)).gap = some cursor)
    (stale : cursor.observed.issues issue ≠ (GapControls.Snapshot.read (timed (r.state n))).issues issue) :
    ¬ (r9B r b ∧ ReplaySnapshot r ∧ EpochSafe r ∧ Retirement r b) := by
  intro safe
  obtain ⟨_, after, _, found, _, _, reads⟩ := safe.2.1 n mark taken
  have same := Option.some.inj (found.symm.trans observed)
  subst cursor
  exact stale (congrArg (fun snapshot : GapControls.Snapshot => snapshot.issues issue) reads)

private def empty : TimedFleet.State := { fleet := Fleet.AdmissionFixture.empty }
private def snapshot := GapControls.initial empty
private def boot : RuleRunner.State := {
  fleet := empty
  merge := OpaqueMerge.initial ⟨⟨0⟩, ⟨0⟩⟩ ⟨⟨0⟩, []⟩
  mode := OpaqueModeDrain.initial .a2
  gap := some snapshot.cursor
  native := { limits := some {} } }

private def lostLink : GapControls.State := { snapshot with connected := false }
private def disconnected := liftGap boot .disconnect lostLink
private def createLabel : TimedFleet.Event := .base (.engine (.engine (.create 0)))
private def createdFleet : TimedFleet.State := { empty with fleet := Fleet.AdmissionFixture.created }
private def afterCreate := lostLink.afterFleet .dispatch createdFleet
private def heldView := liftGap disconnected (.fleet createLabel) afterCreate

private theorem offlineCreate (rules : Rules) :
    RuleRunner.Step rules boot .daemon (.gap .disconnect) disconnected ∧
    RuleRunner.Step rules disconnected .dispatch (.gap (.fleet createLabel)) heldView := by
  have create : TimedFleet.Step empty .dispatch createLabel createdFleet :=
    .base _ _ _ _ Fleet.AdmissionFixture.createStep trivial trivial
  have drain : rules.permitsDrainGap disconnected (.fleet createLabel) createdFleet := by
    refine ⟨(by intro _ _ absent; cases absent), ?_, ?_⟩
    · rintro i ⟨kind, id⟩ effect found
      cases kind <;> cases found
    · rintro i ⟨kind, id⟩ found
      cases kind <;> cases found
  have createStep : GapControls.Step rules.gap lostLink .dispatch (.fleet createLabel) afterCreate :=
    .native lostLink create (Or.inl (by decide)) (Or.inl trivial)
  have native : rules.permitsNativeGap disconnected (.fleet createLabel) createdFleet := ⟨trivial, trivial⟩
  exact ⟨.gap boot rfl (.disconnect snapshot rfl) (by intro _ found; cases found) trivial trivial trivial,
    .gap disconnected rfl createStep (by intro _ found; cases found)
      (Or.inr (by cases h : rules.parent <;> simp [createLabel, h, ParentCapacityControls.removedRule])) native drain⟩

/-- The stale-view premises occur after an actual Dispatch write while the
configured daemon is disconnected, not after injecting a snapshot value. -/
theorem configuredStaleReplayCut :
    RuleRunner.Path Original boot heldView ∧ RuleRunner.Path { gap := .losesGapSnapshot } boot heldView ∧
    heldView.native.limits.isSome = true ∧
    ∃ good bad, RuleRunner.Step Original heldView .daemon (.gap (.reconnect afterCreate.published)) good ∧
      RuleRunner.Step { gap := .losesGapSnapshot } heldView .daemon
        (.gap (.reconnect afterCreate.published)) bad ∧
      (good.gap.map fun cursor => cursor.observed.issues 0) ≠
        (bad.gap.map fun cursor => cursor.observed.issues 0) := by
  obtain ⟨good, bad, g, b, normal, skipped, gFound, bFound, _, _, _, _, read, stale⟩ :=
    exactReconnectFork (s := heldView) (cursor := afterCreate.cursor) (issue := 0)
      rfl rfl rfl (by intro impossible; cases impossible)
  have original := offlineCreate Original
  have mutant := offlineCreate { gap := .losesGapSnapshot }
  refine ⟨.next (.next .initial original.1) original.2, .next (.next .initial mutant.1) mutant.2,
    rfl, good, bad, normal, skipped, ?_⟩
  rw [gFound, bFound]
  intro equal
  exact stale ((Option.some.inj equal).symm.trans read)

#print axioms configuredStaleReplayCut

/-- Once an actual earlier stop and resume give the current epoch, a
disconnected observation from an older epoch is exactly the affected row. -/
theorem afterStopResumeReconnects {r : Runner Original} {n : Nat} {w : EpochProbe}
    (history : AfterStopResume r n w) (unattached : (r.state n).modeIssue = none)
    {cursor : GapControls.Cursor} (tracked : (r.state n).gap = some cursor)
    (offline : cursor.connected = false)
    (stale : ∃ status epoch, cursor.observed.issues w.current.issue = some (status, epoch) ∧
      epoch < w.current.epoch) :
    ∃ good bad g b,
      RuleRunner.Step Original (r.state n) .daemon (.gap (.reconnect cursor.published)) good ∧
      RuleRunner.Step { gap := .losesGapSnapshot } (r.state n) .daemon
        (.gap (.reconnect cursor.published)) bad ∧ good.gap = some g ∧ bad.gap = some b ∧
      g.observed.issues w.current.issue = (GapControls.Snapshot.read (timed (r.state n))).issues w.current.issue ∧
      b.observed.issues w.current.issue ≠ (GapControls.Snapshot.read (timed (r.state n))).issues w.current.issue := by
  obtain ⟨_, _, _, _, _, _, ⟨row, found, key⟩, _⟩ := history
  obtain ⟨status, epoch, oldView, older⟩ := stale
  have newEpoch : row.row.basis.epoch = w.current.epoch := congrArg EscalationKey.epoch key
  have currentView : (GapControls.Snapshot.read (timed (r.state n))).issues w.current.issue =
      some (row.row.status, w.current.epoch) := by
    change ((world (r.state n)).dispatch.issues w.current.issue).map _ = _
    rw [found]
    simp [newEpoch]
  have different : cursor.observed.issues w.current.issue ≠
      (GapControls.Snapshot.read (timed (r.state n))).issues w.current.issue := by
    rw [oldView, currentView]
    intro same
    exact (Nat.ne_of_lt older) (congrArg Prod.snd (Option.some.inj same))
  obtain ⟨good, bad, g, b, normal, skipped, gFound, bFound, _, _, _, _, read, wrong⟩ :=
    exactReconnectFork tracked offline unattached different
  exact ⟨good, bad, g, b, normal, skipped, gFound, bFound, read, wrong⟩

#print axioms afterStopResumeReconnects

#print axioms exactReconnectFork
#print axioms staleReconnectRefutesReplay

end Engine.V7.Proofs.R12b
