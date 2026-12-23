import Engine.Proofs.R9A.ClaimSupport
import Engine.Proofs.R9A.SlotFrame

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
  obtain ⟨id, fresh, _, noAttempt, noResult, noEffect, unclaimed⟩ := freshArchitectIdOutsideWork r boot configured n key.issue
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
    · exact ⟨normal, trivial, olderRetired, Or.inl ⟨row, found, current.symm, stepless, phase, epoch⟩, unclaimed⟩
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

#print axioms offeredArchitectCanAuthor

end Engine.V7.Contracts.Proofs.R9A
