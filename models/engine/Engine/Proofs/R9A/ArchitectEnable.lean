import Engine.Proofs.R9A.FreshNativeId
import Engine.Proofs.R9A.SlotFrame
import Engine.Proofs.R12a.WorkerLaunch

namespace Engine.V7.Contracts.Proofs.R9A

open Engine.V6 TimedFleet

private def architectClock (s : TimedFleet.State) (key : EscalationKey) : StartClock :=
  ⟨key, .architect, s.now + s.startLimit⟩

private def architectWritten (s : TimedFleet.State) (key : EscalationKey) (id : SessionId) : TimedFleet.State :=
  let w := s.fleet.engine.world
  { s with
    fleet := { s.fleet with engine := { s.fleet.engine with world := { w with daemon := {
      w.daemon with attempts := put w.daemon.attempts id (some ⟨key, .architect, .pending⟩) } } } }
    starts := put s.starts id (some (architectClock s key)) }

private theorem architectDrainPermit (s : RuleRunner.State) (key : EscalationKey) (id : SessionId) (row : Issue)
    (found : (world s).dispatch.issues key.issue = some row) (stepless : row.stepless = true)
    (fresh : s.fleet.starts id = none) (stampFresh : (s.native.drain.rows key.issue).effects (.start, id) = none)
    (active : (s.native.drain.ledger s.fleet key.issue).activeAt row ⟨id, .start, .a2, row.modeEpoch⟩) :
    s.native.drain.permitsFleet s.fleet (.start key id) (architectWritten s.fleet key id) .original := by
  refine ⟨fun i x known => ⟨x, known, rfl, rfl⟩, ?_, ?_⟩
  · rintro i ⟨kind, other⟩ effect queued
    cases kind <;> try cases queued
    change (if decide (id = other ∧ key.issue = i ∧ s.fleet.starts other = none) &&
      ((architectWritten s.fleet key id).starts other).any (fun ticket => decide (ticket.key = key)) then
      ((NativeDrain.world s.fleet).dispatch.issues i).map (fun x =>
        (⟨other, .start, NativeDrain.issueMode x, x.modeEpoch⟩ : OpaqueModeDrain.Effect)) else none) = _ at queued
    by_cases sameId : id = other
    · subst other
      by_cases sameIssue : key.issue = i
      · subst i
        have rowAt : (NativeDrain.world s.fleet).dispatch.issues key.issue = some row := found
        simp [architectWritten, architectClock, put, fresh, rowAt, NativeDrain.issueMode, stepless] at queued
        subst effect
        exact ⟨rfl, stampFresh, row, found, active⟩
      · simp [sameIssue] at queued
    · simp [sameId] at queued
  · rintro i ⟨kind, other⟩ impossible
    cases kind <;> cases impossible

/-- At a quiet joint opportunity, a booted run has a fresh architect ID with
an unused exact start address, so the real launch edge is enabled. -/
theorem offeredArchitectCanAuthor (r : Runner Original) (b : Boundary) (boot : Boots r)
    {limits : Limits} (configured : (r.state 0).native.limits = some limits) (n : Nat) (key : EscalationKey)
    (offered : OfferedStart r b n key) (quiet : (r.state n).native.pendingInput = none)
    (keeps : (r.state n).keepsMode (timed (r.state n))) (olderRetired : Original.permitsEpoch (timed (r.state n)) key)
    (online : ∀ cursor, (r.state n).gap = some cursor → cursor.connected = true ∧
      (cursor.withFleet (timed (r.state n))).beforeNewAct key)
    (up : ((r.state n).native.drain.ledger (timed (r.state n)) key.issue).process ≠ .crashed) :
    ∃ id event next, timedEvent event = some (.start key id) ∧ RuleRunner.Step Original (r.state n) .daemon event next ∧
      RuleRunner.NativeUrgency.permits Original (r.state n) event := by
  let s := r.state n
  have quietHere : s.native.pendingInput = none := quiet
  have normal : Original.allowsNormal s.native := by simp [RuleRunner.Rules.allowsNormal, quietHere]
  obtain ⟨⟨wanted, unique, owns⟩, openRelease, due, _⟩ := offered
  obtain ⟨id, fresh, _, noAttempt, noResult, noEffect⟩ := freshNativeStartId r boot configured n key.issue
  obtain ⟨row, res, held, exactRes, found, current, active, noWait, grant⟩ := wanted
  obtain ⟨modeRow, modeFound, _, stepless, phase, epoch⟩ := owns
  have same := Option.some.inj (found.symm.trans modeFound)
  subst modeRow
  have slot : key.issue ∈ (world s).daemon.slots := by
    change key.issue ∈ s.fleet.fleet.engine.world.daemon.slots
    rw [show s.fleet.fleet.slotsAgree from bootedSlotsAgree r boot n]
    exact (List.mem_map).mpr ⟨res, held, congrArg EscalationKey.issue exactRes⟩
  let t := architectWritten s.fleet key id
  have inner : Engine.V7.Step s.fleet.fleet.engine .daemon (.retryArchitect key id) t.fleet.engine :=
    .retryArchitect _ _ _ row s.fleet.now found current.symm active slot noAttempt noWait due
  have edge : TimedFleet.Step s.fleet .daemon (.start key id) t :=
    .start _ _ _ _ (.engine _ _ _ _ inner trivial ⟨openRelease, res, held, exactRes, grant⟩) due unique fresh noResult
  have native : Original.permitsNativeFleet s (.start key id) t := by
    unfold RuleRunner.Rules.permitsNativeFleet
    split
    · trivial
    · exact ⟨normal, trivial, olderRetired, Or.inl ⟨row, found, current.symm, stepless, phase, epoch⟩⟩
  have live : (s.native.drain.ledger s.fleet key.issue).activeAt row ⟨id, .start, .a2, row.modeEpoch⟩ :=
    ⟨up, phase, epoch, rfl, by simp [NativeDrain.issueMode, stepless]⟩
  have drain : Original.permitsDrainFleet s (.start key id) t := by
    unfold RuleRunner.Rules.permitsDrainFleet
    split
    · trivial
    · exact architectDrainPermit s key id row found stepless fresh (noEffect .start) live
  have priority (event : RuleRunner.Event) : RuleRunner.NativeUrgency.permits Original s event :=
    Or.inr (Or.inl normal)
  have sameMode : s.keepsMode t := keeps
  cases route : s.gap with
  | none => exact ⟨id, .fleet _, _, rfl, .fleet s (.native edge) (RuleRunner.State.keepsModeAtOfKeepsMode sameMode)
      route trivial (Or.inl rfl) native drain, priority _⟩
  | some cursor =>
    let g := cursor.withFleet s.fleet
    have ready := online cursor route
    have move : GapControls.Step .original g .daemon (.fleet (.start key id)) (g.afterFleet .daemon t) :=
      .native g edge (Or.inr ready.1) (Or.inl ready.2)
    have nativeGap : Original.permitsNativeGap s (.fleet (.start key id)) t := by
      cases cfg : s.native.limits <;> simp [RuleRunner.Rules.permitsNativeGap, cfg, native]
    have drainGap : Original.permitsDrainGap s (.fleet (.start key id)) t := by
      cases cfg : s.native.limits <;> simp [RuleRunner.Rules.permitsDrainGap, cfg, drain]
    exact ⟨id, .gap (.fleet _), _, rfl, .gap s route move (RuleRunner.State.keepsModeAtOfKeepsMode sameMode)
      (Or.inl rfl) nativeGap drainGap, priority _⟩

private def claimedWorkerKey : EscalationKey := ⟨0, 0⟩
private def claimedWorkerRow : Issue := { row := ⟨.in_progress, true, ⟨2, 0⟩⟩ }
private def claimedWorkerBefore (merge : OpaqueMerge.State) := Proofs.R12a.workerTapeState merge 13
private def claimedWorkerEndLabel : TimedFleet.Event := .base (.engine (.engine (.attemptEnded 3)))

private def claimedWorkerEndedFleet (s : TimedFleet.State) : TimedFleet.State :=
  let w := s.fleet.engine.world
  s.afterBase claimedWorkerEndLabel.project { s.fleet with engine := { s.fleet.engine with world := {
    w with daemon := { w.daemon with attempts := put w.daemon.attempts 3 (some ⟨claimedWorkerKey, .architect, .ended⟩) } } } }

private def claimedWorkerEnded (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := claimedWorkerBefore merge
  let t := claimedWorkerEndedFleet s.fleet
  { s with fleet := t, native := s.native.captureFleet s.fleet claimedWorkerEndLabel t }

private theorem claimPrefix (merge : OpaqueMerge.State) (n : Nat) (within : n ≤ 13) :
    RuleRunner.Path Original (Proofs.R12a.workerTapeState merge 0) (Proofs.R12a.workerTapeState merge n) := by
  induction n with
  | zero => exact .initial
  | succ n old => exact .next (old (by omega)) (Proofs.R12a.workerTapeStep merge n (by omega)).1

private theorem claimedWorkerEnds (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (claimedWorkerBefore merge) .daemon (.fleet claimedWorkerEndLabel)
      (claimedWorkerEnded merge) := by
  let s := claimedWorkerBefore merge
  let t := claimedWorkerEndedFleet s.fleet
  have ending : Move (world s) .daemon (.attemptEnded 3) (NativeDrain.world t) :=
    .endAttempt _ 3 ⟨claimedWorkerKey, .architect, .running⟩ rfl (by decide)
  have core : Engine.V7.Step s.fleet.fleet.engine .daemon (.engine (.attemptEnded 3)) t.fleet.engine :=
    .engine _ _ _ _ ending rfl
  have fleetStep : TimedFleet.Step s.fleet .daemon claimedWorkerEndLabel t :=
    .base _ _ _ _ (.engine _ _ _ _ core trivial trivial) trivial ⟨⟨claimedWorkerKey, .architect, .running⟩, rfl, rfl⟩
  have drain : Original.permitsDrainFleet s claimedWorkerEndLabel t := by
    refine ⟨fun _ row found => ⟨row, found, rfl, rfl⟩, ?_, ?_⟩
    · rintro _ ⟨kind, _⟩ _ wrote
      cases kind <;> cases wrote
    · rintro _ ⟨kind, _⟩ took
      cases kind <;> cases took
  exact .fleet s (.native fleetStep) (RuleRunner.State.keepsModeAtOfKeepsMode (by intro _ no; cases no))
    rfl trivial (Or.inl rfl) ⟨trivial, trivial⟩ drain

private theorem claimedWorkerStillOwed (merge : OpaqueMerge.State) : WorkerOwed (claimedWorkerEnded merge) claimedWorkerKey 4 := by
  let s := claimedWorkerEnded merge
  have authorization : RuleRunner.currentWorkerAuthorization s.native.drain s.fleet claimedWorkerKey 4 := by
    exact ⟨⟨0, 0⟩, ⟨0, 4⟩, rfl, rfl, rfl, claimedWorkerRow, 4, ⟨0, 3, claimedWorkerKey, 0, ⟨0, 0⟩, ⟨0, 4⟩⟩,
      rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl⟩
  exact ⟨⟨claimedWorkerRow, rfl, rfl, Or.inl rfl⟩,
    ⟨⟨3, claimedWorkerKey, ⟨1, 0⟩, .needsGrant⟩, List.mem_cons_self .., rfl, Or.inr ⟨⟨0, 2⟩, rfl⟩⟩,
    rfl, ⟨claimedWorkerRow, rfl, rfl, rfl, rfl, rfl⟩, authorization⟩

private theorem claimedWorkerIdIsFreeForArchitect (merge : OpaqueMerge.State) :
    ∃ after, RuleRunner.Step Original (claimedWorkerEnded merge) .daemon (.fleet (.start claimedWorkerKey 4)) after ∧
      (world after).daemon.attempts 4 = some ⟨claimedWorkerKey, .architect, .pending⟩ ∧
      (timed after).current claimedWorkerKey ∧
      (world after).dispatch.work 0 ⟨0, 0⟩ = some ⟨0, 4⟩ := by
  let s := claimedWorkerEnded merge
  let t := architectWritten s.fleet claimedWorkerKey 4
  have idle : ¬ LiveOrReplacing (world s) claimedWorkerKey := by
    rintro ⟨id, a, found, _, _, phase⟩
    change put (put (put (fun _ : SessionId => (none : Option Attempt)) 3
      (some ⟨claimedWorkerKey, .architect, .pending⟩)) 3 (some ⟨claimedWorkerKey, .architect, .running⟩))
      3 (some ⟨claimedWorkerKey, .architect, .ended⟩) id = some a at found
    by_cases same : id = 3
    · subst id
      have actual : (⟨claimedWorkerKey, .architect, .ended⟩ : Attempt) = a :=
        Option.some.inj (by simpa [put] using found)
      subst a
      rcases phase with running | pending <;> contradiction
    · simp [put, same] at found
  have noWait : ¬ (world s).openPersonWait claimedWorkerKey := by rintro ⟨_, _, missing, _⟩; cases missing
  have localSlot : (fleet s).hasAdmittedSlot claimedWorkerKey := (claimedWorkerStillOwed merge).2.1
  have launch : TimedFleet.Step s.fleet .daemon (.start claimedWorkerKey 4) t :=
    .start _ _ _ _ (.engine _ _ _ _ (.retryArchitect _ _ _ claimedWorkerRow 0 rfl rfl (Or.inl rfl)
      (List.mem_cons_self ..) rfl noWait (Nat.le_refl 0)) trivial ⟨⟨0, rfl⟩, localSlot⟩)
      (Nat.le_refl 0) idle rfl rfl
  have native : Original.permitsNativeFleet s (.start claimedWorkerKey 4) t :=
    ⟨trivial, trivial, RuleRunner.Rules.permitsEpochZero _ _ _ rfl,
      Or.inl ⟨claimedWorkerRow, rfl, rfl, rfl, rfl, rfl⟩⟩
  have drain : Original.permitsDrainFleet s (.start claimedWorkerKey 4) t :=
    architectDrainPermit s claimedWorkerKey 4 claimedWorkerRow rfl rfl rfl rfl
      ⟨(by intro no; cases no), rfl, rfl, rfl, rfl⟩
  exact ⟨_, .fleet s (.native launch) (RuleRunner.State.keepsModeAtOfKeepsMode (by intro _ no; cases no))
    rfl trivial (Or.inl rfl) native drain, rfl, ⟨claimedWorkerRow, rfl, rfl, Or.inl rfl⟩, rfl⟩

/-- An exact committed worker debt does not reserve its own attempt ID.
The original architect allocator may legally occupy it with the wrong role
while the same issue run and work request remain current. -/
theorem architectCanConsumeExactWorkerId (merge : OpaqueMerge.State) :
    ∃ before ended after,
      RuleRunner.Path Original (Proofs.R12a.workerTapeState merge 0) before ∧
      WorkerOwed before claimedWorkerKey 4 ∧
      RuleRunner.Step Original before .daemon (.fleet claimedWorkerEndLabel) ended ∧
      WorkerOwed ended claimedWorkerKey 4 ∧
      RuleRunner.Step Original ended .daemon (.fleet (.start claimedWorkerKey 4)) after ∧
      (world after).daemon.attempts 4 = some ⟨claimedWorkerKey, .architect, .pending⟩ ∧
      (timed after).current claimedWorkerKey ∧
      (world after).dispatch.work 0 ⟨0, 0⟩ = some ⟨0, 4⟩ ∧
      ¬ WorkerOwed after claimedWorkerKey 4 := by
  let before := claimedWorkerBefore merge
  have owed : WorkerOwed before claimedWorkerKey 4 :=
    ⟨⟨claimedWorkerRow, rfl, rfl, Or.inl rfl⟩, (claimedWorkerStillOwed merge).2.1, rfl,
      ⟨claimedWorkerRow, rfl, rfl, rfl, rfl, rfl⟩, Proofs.R12a.workerTapeNativeAuthorization merge⟩
  obtain ⟨after, write, found, active, request⟩ := claimedWorkerIdIsFreeForArchitect merge
  exact ⟨before, _, after, claimPrefix merge 13 (by decide), owed, claimedWorkerEnds merge, claimedWorkerStillOwed merge,
    write, found, active, request, fun owed => by cases (owed.2.2.1.symm.trans found)⟩

#print axioms architectCanConsumeExactWorkerId

#print axioms offeredArchitectCanAuthor

end Engine.V7.Contracts.Proofs.R9A
