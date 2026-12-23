import Engine.Contracts
import Engine.NativeDrainControls

namespace Engine.V7.Contracts.Proofs.R9A

open Engine.V6 TimedFleet
open RuleRunner (grantLaunchState grantLaunchStep grantLaunchOwner grantLaunchEvent)

private def root : EscalationKey := ⟨0, 0⟩

private def tracked (s : RuleRunner.State) (cursor : GapControls.Cursor) : RuleRunner.State :=
  { s with gap := some cursor }

private def published (cursor : GapControls.Cursor) (p : Part) : GapControls.Cursor :=
  { cursor with published := if p = .dispatch then cursor.published + 1 else cursor.published }

private theorem addTracking {s t : RuleRunner.State} {p e}
    (step : RuleRunner.Step Original s p (.fleet e) t) (cursor : GapControls.Cursor)
    (connected : cursor.connected = true) (allows : (cursor.withFleet s.fleet).actGuard e)
    (configured : s.native.limits.isSome = true)
    (knownNative : ∀ u, AdmissionControls.DispatchObservation s.fleet e u → False) :
    RuleRunner.Step Original (tracked s cursor) p (.gap (.fleet e)) (tracked t (published cursor p)) := by
  have lift {next : TimedFleet.State} (took : TimedFleet.Step s.fleet p e next)
      (keeps : s.keepsMode next) (native : Original.permitsNativeFleet s e next)
      (drain : Original.permitsDrainFleet s e next) :
      RuleRunner.Step Original (tracked s cursor) p (.gap (.fleet e))
        (tracked { s with fleet := next, native := s.native.captureFleet s.fleet e next } (published cursor p)) := by
    let gap := cursor.withFleet s.fleet
    have taken : GapControls.Step .original gap p (.fleet e) (gap.afterFleet p next) :=
      .native gap took (Or.inr connected) (Or.inl allows)
    cases cfg : s.native.limits with
    | none => simp [cfg] at configured
    | some limits =>
      have nn : Original.permitsNativeGap (tracked s cursor) (.fleet e) next := by
        simpa only [RuleRunner.Rules.permitsNativeGap, RuleRunner.Rules.permitsNativeFleet,
          RuleRunner.Rules.permitsCompetingStart, RuleRunner.Rules.permitsReleaseBegin, tracked, cfg] using native
      have dd : Original.permitsDrainGap (tracked s cursor) (.fleet e) next := by
        simpa only [RuleRunner.Rules.permitsDrainGap, RuleRunner.Rules.permitsDrainFleet, tracked, cfg] using drain
      have mode : (tracked s cursor).keepsMode (gap.afterFleet p next).fleet := keeps
      simpa [tracked, published, gap, GapControls.State.afterFleet, GapControls.State.cursor,
        GapControls.Cursor.withFleet, RuleRunner.NativeState.captureGap, cfg] using
        (RuleRunner.Step.gap (tracked s cursor) (e := .fleet e) (t := gap.afterFleet p next)
          rfl taken mode (Or.inl rfl) nn dd)
  cases step with
  | fleet => exact lift (Audit.originalStep (by assumption)) (by assumption) (by assumption) (by assumption)
  | admission =>
    cases ‹AdmissionControls.MoveWith _ _ _ _ _› with
    | native actual => exact lift actual (by assumption) (by assumption) (by assumption)
    | observed o => exact (knownNative _ o).elim
    | _ => contradiction
  | parent =>
    rcases ParentCapacityControls.originalMoves ‹ParentCapacityControls.MoveWith _ _ _ _ _› with actual | ⟨_, o⟩
    · exact lift actual (by assumption) (by assumption) (by assumption)
    · exact (knownNative _ o).elim

private theorem addTrackingEligibility {s t : RuleRunner.State} {verdict}
    (step : RuleRunner.Step Original s .dispatch (.eligibility verdict) t) (cursor : GapControls.Cursor) :
    RuleRunner.Step Original (tracked s cursor) .dispatch (.eligibility verdict) (tracked t (published cursor .dispatch)) := by
  cases step
  apply RuleRunner.Step.eligibility
  · exact ‹verdict.authorized s›
  · assumption
  · assumption
  · assumption
  · assumption
  · assumption

private def baseCursor (merge : OpaqueMerge.State) : GapControls.Cursor :=
  (GapControls.initial (grantLaunchState merge 0).fleet).cursor

private def atGrant (merge : OpaqueMerge.State) : RuleRunner.State :=
  tracked (grantLaunchState merge 4) { baseCursor merge with published := 3 }

/-- Replay tracking starts at empty configured boot, not at a fabricated
admitted state. The real grant leaves the same architect owed and unsent. -/
theorem trackedGrantPrefix (merge : OpaqueMerge.State) :
    RuleRunner.Path Original (tracked (grantLaunchState merge 0) (baseCursor merge)) (atGrant merge) := by
  let c0 := baseCursor merge
  let c1 := published c0 .dispatch
  let c2 := published c1 .dispatch
  have create := addTracking (grantLaunchStep merge 0 (by decide)) c0 rfl trivial rfl (by intro _ obs; cases obs)
  have verified := addTrackingEligibility (grantLaunchStep merge 1 (by decide)) c1
  have reserve := addTracking (grantLaunchStep merge 2 (by decide)) c2 rfl trivial rfl (by intro _ obs; cases obs)
  have grant := addTracking (grantLaunchStep merge 3 (by decide)) c2 rfl trivial rfl (by intro _ obs; cases obs)
  exact .next (.next (.next (.next .initial create) verified) reserve) grant

private theorem quietFleetDoesNotTouchDrain {s : NativeDrain.State} {f t : TimedFleet.State} {e : TimedFleet.Event}
    (quiet : e = .tick ∨ (∃ n, e = .beginRelease n) ∨ ∃ n, e = .finishRelease n)
    (keeps : t.fleet.engine.world.dispatch.issues = f.fleet.engine.world.dispatch.issues) :
    s.permitsFleet f e t .original := by
  refine ⟨fun i row found => ⟨row, (congrFun keeps i).trans found, rfl, rfl⟩, ?_, ?_⟩
  · rintro i ⟨kind, id⟩ effect queued
    rcases quiet with rfl | ⟨_, rfl⟩ | ⟨_, rfl⟩ <;> cases kind <;> cases queued
  · rintro i ⟨kind, id⟩ committed
    rcases quiet with rfl | ⟨_, rfl⟩ | ⟨_, rfl⟩ <;> cases kind <;> cases committed

private def trackedFleet (s : RuleRunner.State) (cursor : GapControls.Cursor) (e : TimedFleet.Event)
    (next : TimedFleet.State) : RuleRunner.State :=
  { s with fleet := next, gap := some cursor, native := s.native.captureFleet s.fleet e next }

private theorem trackedDaemon {s : RuleRunner.State} {cursor e next}
    (tracks : s.gap = some cursor) (connected : cursor.connected = true)
    (mode : s.modeIssue = none) (cfg : s.native.limits.isSome = true)
    (edge : TimedFleet.Step s.fleet .daemon e next) (guard : (cursor.withFleet s.fleet).actGuard e)
    (native : Original.permitsNativeFleet s e next) (drain : Original.permitsDrainFleet s e next) :
    RuleRunner.Step Original s .daemon (.gap (.fleet e)) (trackedFleet s cursor e next) := by
  let gap := cursor.withFleet s.fleet
  have actual : GapControls.Step .original gap .daemon (.fleet e) (gap.afterFleet .daemon next) :=
    .native _ edge (Or.inr connected) (Or.inl guard)
  have keep : s.keepsMode next := by simp [RuleRunner.State.keepsMode, mode]
  cases limits : s.native.limits with
  | none => simp [limits] at cfg
  | some limits =>
    have nn : Original.permitsNativeGap s (.fleet e) next := by
      simpa only [RuleRunner.Rules.permitsNativeGap, limits] using native
    have dd : Original.permitsDrainGap s (.fleet e) next := by
      simpa only [RuleRunner.Rules.permitsDrainGap, limits] using drain
    simpa [trackedFleet, gap, GapControls.State.cursor, GapControls.Cursor.withFleet, GapControls.State.afterFleet,
      RuleRunner.NativeState.captureGap, limits] using
      (RuleRunner.Step.gap s (e := .fleet e) (t := gap.afterFleet .daemon next)
        tracks actual keep (Or.inl rfl) nn dd)

private def paused (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := atGrant merge
  let f := { s.fleet with fleet := { s.fleet.fleet with release := .active 1 }, releaseActor := some (.operator 0) }
  trackedFleet s { baseCursor merge with published := 3 } (.beginRelease 1) f

private def gotEnd (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := paused merge
  { s with native := s.native.recordReleaseEnd s.fleet.fleet.release 1 }

private def released (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := gotEnd merge
  let f := { s.fleet with fleet := { s.fleet.fleet with release := .ready 1 }, releaseActor := none }
  trackedFleet s { baseCursor merge with published := 3 } (.finishRelease 1) f

/-- The alternating-service control begins in the gap opened by a genuine
operator end and daemon finish, with the admitted architect's due start still owed. -/
theorem trackedReleasePrefix (merge : OpaqueMerge.State) :
    RuleRunner.Path Original (tracked (grantLaunchState merge 0) (baseCursor merge)) (released merge) ∧
      (fleet (released merge)).release = .ready 1 ∧ ArchitectOwed (released merge) root := by
  let s := atGrant merge
  let f := (paused merge).fleet
  have begin : TimedFleet.Step s.fleet .daemon (.beginRelease 1) f :=
    .beginRelease _ _ _ _ (Or.inr (Or.inl rfl)) (.releaseBegan _ 0 1 rfl (by decide))
  have on : RuleRunner.Step Original s .daemon (.gap (.fleet (.beginRelease 1))) (paused merge) :=
    trackedDaemon rfl rfl rfl rfl begin trivial ⟨trivial, Or.inl ⟨rfl, Or.inl (by decide)⟩⟩
      (quietFleetDoesNotTouchDrain (Or.inr (Or.inl ⟨1, rfl⟩)) rfl)
  have raw : RuleRunner.Step Original (paused merge) .daemon (.releaseEndInput 1) (gotEnd merge) :=
    .releaseEndInput _ _
  have finish : TimedFleet.Step (gotEnd merge).fleet .daemon (.finishRelease 1) (released merge).fleet :=
    .finishRelease _ _ (.operator 0) _ rfl (.releaseFinished _ _ rfl)
  have off : RuleRunner.Step Original (gotEnd merge) .daemon (.gap (.fleet (.finishRelease 1))) (released merge) :=
    trackedDaemon rfl rfl rfl rfl finish trivial ⟨trivial, rfl⟩
      (quietFleetDoesNotTouchDrain (Or.inr (Or.inr ⟨1, rfl⟩)) rfl)
  have offered : (fleet (released merge)).admission.wanted root := by
    exact ⟨_, _, List.mem_cons_self .., rfl, rfl, rfl, Or.inl rfl,
      (by rintro ⟨_, _, impossible, _⟩; cases impossible), Or.inr ⟨_, rfl⟩⟩
  have noReader : ¬ LiveOrReplacing (world (released merge)) root := by
    rintro ⟨_, _, impossible, _⟩
    cases impossible
  exact ⟨.next (.next (.next (trackedGrantPrefix merge) on) raw) off, rfl, offered, noReader⟩

private def gapState (s : RuleRunner.State) (e : GapControls.Event) (g : GapControls.State) : RuleRunner.State :=
  { s with fleet := g.fleet, gap := some g.cursor, native := s.native.captureGap s.fleet e g.fleet }

private def disconnected (s : RuleRunner.State) (c : GapControls.Cursor) : RuleRunner.State :=
  gapState s .disconnect { c.withFleet s.fleet with connected := false }

private def reconnected (s : RuleRunner.State) (c : GapControls.Cursor) : RuleRunner.State :=
  gapState s (.reconnect c.published) (c.withFleet s.fleet).reconcile

private theorem gapRepairGuard {s : RuleRunner.State} {e : GapControls.Event}
    (repair : e = .disconnect ∨ ∃ mark, e = .reconnect mark) :
    Original.permitsNativeGap s e s.fleet ∧ Original.permitsDrainGap s e s.fleet := by
  rcases repair with rfl | ⟨_, rfl⟩ <;> cases h : s.native.limits <;>
    simp [RuleRunner.Rules.permitsNativeGap, RuleRunner.Rules.permitsDrainGap, h]

private theorem disconnectEdge {s : RuleRunner.State} {c : GapControls.Cursor}
    (found : s.gap = some c) (unattached : s.modeIssue = none) (up : c.connected = true) :
    RuleRunner.Step Original s .daemon (.gap .disconnect) (disconnected s c) := by
  obtain ⟨native, drain⟩ := gapRepairGuard (s := s) (Or.inl rfl)
  exact .gap s found (.disconnect _ up) (by simp [RuleRunner.State.keepsMode, unattached]) trivial native drain

private theorem reconnectEdge {s : RuleRunner.State} {c : GapControls.Cursor}
    (found : s.gap = some c) (unattached : s.modeIssue = none) (down : c.connected = false) :
    RuleRunner.Step Original s .daemon (.gap (.reconnect c.published)) (reconnected s c) := by
  obtain ⟨native, drain⟩ := gapRepairGuard (s := s) (Or.inr ⟨c.published, rfl⟩)
  exact .gap s found (.reconnect _ (Or.inl down)) (by simp [RuleRunner.State.keepsMode, unattached]) trivial native drain

private def processState (s : RuleRunner.State) (process : OpaqueModeDrain.Process) : RuleRunner.State :=
  let control := { (s.native.drain.ledger s.fleet 0).toControl with process }
  let drain := s.native.drain.setControl 0 control
  { s with
    native := { s.native with drain }
    gap := s.gap.map (fun c => published c .dispatch) }

private theorem crashEdge (s : RuleRunner.State) (unattached : s.modeIssue = none)
    (live : (s.native.drain.ledger s.fleet 0).process ≠ .crashed) :
    RuleRunner.Step Original s .dispatch (.drain (.crash 0)) (processState s .crashed) :=
  .drain s rfl (.crash _ _ _ live) (by simp [RuleRunner.State.keepsMode, unattached])
    (Or.inr (Or.inr (by simp [unattached])))

private theorem bootEdge (s : RuleRunner.State) (unattached : s.modeIssue = none)
    (down : (s.native.drain.ledger s.fleet 0).process = .crashed) :
    RuleRunner.Step Original s .dispatch (.drain (.boot 0)) (processState s .recovered) :=
  .drain s rfl (.boot _ _ _ down) (by simp [RuleRunner.State.keepsMode, unattached])
    (Or.inr (Or.inr (by simp [unattached])))

private def tickedState (s : RuleRunner.State) (c : GapControls.Cursor) : RuleRunner.State :=
  trackedFleet s c .tick { s.fleet with now := s.fleet.now + 1 }

private theorem tickEdge {s : RuleRunner.State} {c : GapControls.Cursor}
    (found : s.gap = some c) (unattached : s.modeIssue = none) (cfg : s.native.limits.isSome = true)
    (quiet : s.native.pendingInput = none) (up : c.connected = true) :
    RuleRunner.Step Original s .daemon (.gap (.fleet .tick)) (tickedState s c) := by
  have native : Original.permitsNativeFleet s .tick (tickedState s c).fleet := by
    cases h : s.native.limits <;>
      simp [RuleRunner.Rules.permitsNativeFleet, RuleRunner.Rules.allowsNormal, h, quiet]
  have drain : Original.permitsDrainFleet s .tick (tickedState s c).fleet := by
    cases h : s.native.limits with
    | none => simp [RuleRunner.Rules.permitsDrainFleet, h]
    | some limit =>
      simpa only [RuleRunner.Rules.permitsDrainFleet, h] using
        (quietFleetDoesNotTouchDrain (s := s.native.drain) (f := s.fleet) (t := (tickedState s c).fleet)
          (Or.inl rfl) rfl)
  exact trackedDaemon found up unattached cfg (.tick _) trivial native drain

private def jointlyUp (s : RuleRunner.State) : Prop :=
  (∀ c, s.gap = some c → c.connected = true) ∧ (s.native.drain.ledger s.fleet 0).process ≠ .crashed

private theorem offlineNotJoint {s : RuleRunner.State} {c : GapControls.Cursor}
    (found : s.gap = some c) (down : c.connected = false) : ¬ jointlyUp s :=
  fun up => Bool.noConfusion (down.symm.trans (up.1 c found))

/-- A real configured release gap admits production-shaped alternating
disconnect/reconnect/crash/boot edges without any joint launch window. -/
theorem trackedReleaseAlternation (merge : OpaqueMerge.State) :
    ∃ offline crashed online ticked gone recovered mark,
      RuleRunner.Path Original (tracked (grantLaunchState merge 0) (baseCursor merge)) offline ∧
      RuleRunner.Step Original (released merge) .daemon (.gap .disconnect) offline ∧
      RuleRunner.Step Original offline .dispatch (.drain (.crash 0)) crashed ∧
      RuleRunner.Step Original crashed .daemon (.gap (.reconnect mark)) online ∧
      RuleRunner.Step Original online .daemon (.gap (.fleet .tick)) ticked ∧
      RuleRunner.Step Original ticked .daemon (.gap .disconnect) gone ∧
      RuleRunner.Step Original gone .dispatch (.drain (.boot 0)) recovered ∧
      (∀ s ∈ [offline, crashed, online, ticked, gone, recovered],
        ¬ jointlyUp s ∧ ArchitectOwed s root ∧ (fleet s).release = .ready 1 ∧ s.native.pendingInput = none) ∧
      (timed recovered).now = (timed offline).now + 1 := by
  let c := { baseCursor merge with published := 3 }
  let offline := disconnected (released merge) c
  let crashed := processState offline .crashed
  let cDown := { c with connected := false, published := c.published + 1 }
  let online := reconnected crashed cDown
  let cUp := (cDown.withFleet crashed.fleet).reconcile.cursor
  let ticked := tickedState online cUp
  let gone := disconnected ticked cUp
  let recovered := processState gone .recovered
  obtain ⟨path, _, owed⟩ := trackedReleasePrefix merge
  have first := disconnectEdge (s := released merge) (c := c) rfl rfl rfl
  have down := crashEdge offline rfl (show OpaqueModeDrain.Process.running ≠ .crashed by decide)
  have up := reconnectEdge (s := crashed) (c := cDown) rfl rfl rfl
  have tick := tickEdge (s := online) (c := cUp) rfl rfl rfl rfl rfl
  have lose := disconnectEdge (s := ticked) (c := cUp) rfl rfl rfl
  have boot := bootEdge gone rfl rfl
  refine ⟨offline, crashed, online, ticked, gone, recovered, cDown.published,
    .next path first, first, down, up, tick, lose, boot, ?_, rfl⟩
  intro s member
  simp only [List.mem_cons, List.not_mem_nil, or_false] at member
  rcases member with rfl | rfl | rfl | rfl | rfl | rfl
  · exact ⟨offlineNotJoint rfl rfl, owed, rfl, rfl⟩
  · exact ⟨offlineNotJoint rfl rfl, owed, rfl, rfl⟩
  · exact ⟨fun overlap => overlap.2 rfl, owed, rfl, rfl⟩
  · exact ⟨fun overlap => overlap.2 rfl, owed, rfl, rfl⟩
  · exact ⟨offlineNotJoint rfl rfl, owed, rfl, rfl⟩
  · exact ⟨offlineNotJoint rfl rfl, owed, rfl, rfl⟩

#print axioms trackedReleaseAlternation
#print axioms trackedGrantPrefix
#print axioms trackedReleasePrefix

end Engine.V7.Contracts.Proofs.R9A
