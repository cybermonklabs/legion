import Engine.Contracts
import Engine.NativeDrainControls
import Engine.Proofs.FairContinuation.Scheduler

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
          RuleRunner.Rules.permitsCompetingStart, RuleRunner.Rules.permitsReleaseBegin,
          RuleRunner.State.protectedReady, RuleRunner.State.validReady, tracked, cfg] using native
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

private structure OfflineWindow where
  state : RuleRunner.State
  cursor : GapControls.Cursor
  tracks : state.gap = some cursor
  down : cursor.connected = false
  unattached : state.modeIssue = none
  configured : state.native.limits.isSome = true
  quiet : state.native.pendingInput = none
  live : (state.native.drain.ledger state.fleet 0).process ≠ .crashed

private def offlineFromRelease (merge : OpaqueMerge.State) : OfflineWindow :=
  let cursor := { baseCursor merge with published := 3 }
  { state := disconnected (released merge) cursor
    cursor := { cursor with connected := false }
    tracks := rfl
    down := rfl
    unattached := rfl
    configured := rfl
    quiet := rfl
    live := (show OpaqueModeDrain.Process.running ≠ .crashed by decide) }

private def downCursor (w : OfflineWindow) : GapControls.Cursor := published w.cursor .dispatch
private def crashState (w : OfflineWindow) : RuleRunner.State := processState w.state .crashed
private def onlineState (w : OfflineWindow) : RuleRunner.State := reconnected (crashState w) (downCursor w)
private def onlineCursor (w : OfflineWindow) : GapControls.Cursor :=
  ((downCursor w).withFleet (crashState w).fleet).reconcile.cursor
private def tickState (w : OfflineWindow) : RuleRunner.State := tickedState (onlineState w) (onlineCursor w)
private def lostState (w : OfflineWindow) : RuleRunner.State := disconnected (tickState w) (onlineCursor w)
private def recoveredState (w : OfflineWindow) : RuleRunner.State := processState (lostState w) .recovered

private theorem crashTracked (w : OfflineWindow) : (crashState w).gap = some (downCursor w) := by
  simp [crashState, processState, downCursor, w.tracks]

private theorem recoveredTracked (w : OfflineWindow) :
    (recoveredState w).gap = some (published { onlineCursor w with connected := false } .dispatch) := rfl

private theorem gapKeepsQuiet (s : RuleRunner.State) (e : GapControls.Event) (f : TimedFleet.State) :
    (s.native.captureGap s.fleet e f).pendingInput = s.native.pendingInput := by
  cases h : s.native.limits <;> cases e <;>
    simp [RuleRunner.NativeState.captureGap, RuleRunner.NativeState.captureFleet, RuleRunner.NativeState.afterFleet, h]

private theorem onlineQuiet (w : OfflineWindow) : (onlineState w).native.pendingInput = none := by
  change ((crashState w).native.captureGap _ _ _).pendingInput = none
  rw [gapKeepsQuiet]
  exact w.quiet

private theorem recoveredQuiet (w : OfflineWindow) : (recoveredState w).native.pendingInput = none := by
  change ((tickState w).native.captureGap _ _ _).pendingInput = none
  rw [gapKeepsQuiet]
  exact onlineQuiet w

private theorem onlineLimits (w : OfflineWindow) : (onlineState w).native.limits = w.state.native.limits :=
  RuleRunner.NativeState.captureGapKeepsLimits _ _ _ _

private theorem gapKeepsControl (s : RuleRunner.State) (e : GapControls.Event) (f : TimedFleet.State) :
    (s.native.captureGap s.fleet e f).drain.control = s.native.drain.control := by
  cases h : s.native.limits <;> cases e <;>
    simp [RuleRunner.NativeState.captureGap, RuleRunner.NativeState.captureFleet, RuleRunner.NativeState.afterFleet,
      NativeDrain.State.afterFleet, h]

private theorem crashedControl (w : OfflineWindow) :
    (crashState w).native.drain.control 0 =
      some { (w.state.native.drain.ledger w.state.fleet 0).toControl with process := .crashed } :=
  rfl

private theorem onlineControl (w : OfflineWindow) :
    (onlineState w).native.drain.control = (crashState w).native.drain.control :=
  gapKeepsControl (crashState w) _ _

private theorem tickControl (w : OfflineWindow) :
    (tickState w).native.drain.control = (onlineState w).native.drain.control := by
  change ((onlineState w).native.captureFleet _ .tick _).drain.control = _
  cases h : (onlineState w).native.limits <;>
    simp [RuleRunner.NativeState.captureFleet, RuleRunner.NativeState.afterFleet, NativeDrain.State.afterFleet, h]

private theorem lostControl (w : OfflineWindow) :
    (lostState w).native.drain.control = (tickState w).native.drain.control :=
  gapKeepsControl (tickState w) _ _

private theorem ledgerCrashed (s : RuleRunner.State) (w : OfflineWindow)
    (keeps : s.native.drain.control = (crashState w).native.drain.control) :
    (s.native.drain.ledger s.fleet 0).process = .crashed := by
  unfold NativeDrain.State.ledger
  rw [keeps, crashedControl]
  rfl

private def nextOffline (w : OfflineWindow) : OfflineWindow where
  state := recoveredState w
  cursor := published { onlineCursor w with connected := false } .dispatch
  tracks := recoveredTracked w
  down := rfl
  unattached := w.unattached
  configured := by
    change ((tickState w).native.captureGap _ _ _).limits.isSome = true
    rw [RuleRunner.NativeState.captureGapKeepsLimits]
    change (onlineState w).native.limits.isSome = true
    rw [onlineLimits]
    exact w.configured
  quiet := recoveredQuiet w
  live := by
    change (((lostState w).native.drain.setControl 0 _).ledger _ 0).process ≠ .crashed
    simp [NativeDrain.State.ledger, NativeDrain.State.setControl, put]

private def windows (merge : OpaqueMerge.State) : Nat → OfflineWindow
  | 0 => offlineFromRelease merge
  | n + 1 => nextOffline (windows merge n)

private def phaseState (w : OfflineWindow) : Nat → RuleRunner.State
  | 0 => w.state
  | 1 => crashState w
  | 2 => onlineState w
  | 3 => tickState w
  | _ => lostState w

private def phaseEvent (w : OfflineWindow) : Nat → RuleRunner.Event
  | 0 => .drain (.crash 0)
  | 1 => .gap (.reconnect (downCursor w).published)
  | 2 => .gap (.fleet .tick)
  | 3 => .gap .disconnect
  | _ => .drain (.boot 0)

private def phaseOwner : Nat → Part
  | 0 | 4 => .dispatch
  | _ => .daemon

private theorem phaseValid (w : OfflineWindow) (phase : Nat) (bound : phase < 5) :
    let after := if phase + 1 = 5 then (nextOffline w).state else phaseState w (phase + 1)
    ComposedStep Original (phaseState w phase) {} (phaseOwner phase) (phaseEvent w phase) none after {} := by
  have quiet (p : Nat) : (phaseState w p).native.pendingInput = none := by
    rcases p with _ | _ | _ | _ | rest
    · exact w.quiet
    · exact w.quiet
    · exact onlineQuiet w
    · exact onlineQuiet w
    · exact recoveredQuiet w
  have ordinary (p : Nat) : RuleRunner.NativeUrgency.permits Original (phaseState w p) (phaseEvent w p) :=
    Or.inr (Or.inl (by simp [RuleRunner.Rules.allowsNormal, quiet]))
  rcases phase with _ | _ | _ | _ | _ | rest
  · exact ⟨crashEdge w.state w.unattached w.live, rfl, ordinary 0⟩
  · exact ⟨reconnectEdge (crashTracked w) w.unattached w.down, rfl, ordinary 1⟩
  · have cfg : (onlineState w).native.limits.isSome = true := by
      rw [onlineLimits]
      exact w.configured
    exact ⟨tickEdge rfl w.unattached cfg (onlineQuiet w) rfl, rfl, ordinary 2⟩
  · exact ⟨disconnectEdge rfl w.unattached rfl, rfl, ordinary 3⟩
  · have down := ledgerCrashed (lostState w) w ((lostControl w).trans ((tickControl w).trans (onlineControl w)))
    exact ⟨bootEdge (lostState w) w.unattached down, rfl, ordinary 4⟩
  · omega

private theorem phaseNoOverlap (w : OfflineWindow) (phase : Nat) : ¬ jointlyUp (phaseState w phase) := by
  rcases phase with _ | _ | _ | _ | rest
  · exact offlineNotJoint w.tracks w.down
  · exact offlineNotJoint (crashTracked w) w.down
  · exact fun up => up.2 (ledgerCrashed _ w (onlineControl w))
  · exact fun up => up.2 (ledgerCrashed _ w ((tickControl w).trans (onlineControl w)))
  · exact offlineNotJoint rfl rfl

private theorem phaseKeepsFleet (w : OfflineWindow) (phase : Nat) : (fleet (phaseState w phase)) = fleet w.state := by
  rcases phase with _ | _ | _ | _ | rest <;> rfl

private theorem windowFacts (merge : OpaqueMerge.State) (n : Nat) :
    fleet (windows merge n).state = fleet (released merge) ∧ (timed (windows merge n).state).now = n := by
  induction n with
  | zero => exact ⟨rfl, rfl⟩
  | succ n ih =>
    refine ⟨ih.1, ?_⟩
    change (timed (windows merge n).state).now + 1 = n + 1
    rw [ih.2]

/-- A repeatable actual tail from the reachable released state. Each round
takes a same-issue crash, reconnect, timer tick, disconnect, and boot. -/
def alternatingRecoveryTail (merge : OpaqueMerge.State) : Runner Original where
  state n := phaseState (windows merge (n / 5)) (n % 5)
  owner n := phaseOwner (n % 5)
  event n := phaseEvent (windows merge (n / 5)) (n % 5)
  sender _ := {}
  senderEvent _ := none
  valid n := by
    simp only [Nat.not_lt_zero, ite_false]
    change ComposedStep Original (phaseState (windows merge (n / 5)) (n % 5)) {}
      (phaseOwner (n % 5)) (phaseEvent (windows merge (n / 5)) (n % 5)) none
      (phaseState (windows merge ((n + 1) / 5)) ((n + 1) % 5)) {}
    have h : n % 5 < 5 := Nat.mod_lt _ (by decide)
    have step := phaseValid (windows merge (n / 5)) (n % 5) h
    dsimp only at step
    by_cases boundary : n % 5 + 1 = 5
    · have div : (n + 1) / 5 = n / 5 + 1 := by omega
      have rem : (n + 1) % 5 = 0 := by omega
      simpa [boundary, div, rem, phaseState, windows] using step
    · have div : (n + 1) / 5 = n / 5 := by omega
      have rem : (n + 1) % 5 = n % 5 + 1 := by omega
      simpa [boundary, div, rem] using step

theorem alternatingTailFacts (merge : OpaqueMerge.State) :
    let tail := alternatingRecoveryTail merge
    (∀ n, ¬ jointlyUp (tail.state n) ∧ ArchitectOwed (tail.state n) root ∧
      (fleet (tail.state n)).release = .ready 1) ∧ ClockRuns tail := by
  let tail := alternatingRecoveryTail merge
  obtain ⟨_, isReady, wanted, absent⟩ := trackedReleasePrefix merge
  refine ⟨?_, ?_⟩
  · intro n
    have same := (phaseKeepsFleet (windows merge (n / 5)) (n % 5)).trans (windowFacts merge (n / 5)).1
    refine ⟨phaseNoOverlap _ _, ?_, ?_⟩
    · change (fleet (tail.state n)).admission.wanted root ∧ ¬ LiveOrReplacing (world (tail.state n)) root
      change fleet (tail.state n) = fleet (released merge) at same
      rw [← same] at wanted
      have sameWorld : world (tail.state n) = world (released merge) :=
        congrArg (fun f : Fleet.State => f.engine.world) same
      exact ⟨wanted, fun live => absent (sameWorld ▸ live)⟩
    · exact (congrArg Fleet.State.release same).trans isReady
  · intro n due
    refine ⟨5 * (n + due), by omega, ?_⟩
    change due ≤ (timed (phaseState (windows merge (5 * (n + due) / 5)) ((5 * (n + due)) % 5))).now
    have div : 5 * (n + due) / 5 = n + due := by omega
    have rem : (5 * (n + due)) % 5 = 0 := by omega
    rw [div, rem]
    change due ≤ (timed (windows merge (n + due)).state).now
    rw [(windowFacts merge _).2]
    omega

/-- Both recovery handlers run arbitrarily late, but no architect start is
selected in this tail. Its finite reachable prefix is `trackedReleaseAlternation`. -/
theorem alternatingTailServiceCadence (merge : OpaqueMerge.State) :
    let tail := alternatingRecoveryTail merge
    (∀ n, ∃ m ≥ n, ∃ mark, tail.event m = .gap (.reconnect mark)) ∧
    (∀ n, ∃ m ≥ n, tail.event m = .drain (.boot 0)) ∧
    (∀ n id, ¬ Seen tail n (.start root id)) := by
  refine ⟨?_, ?_, ?_⟩
  · intro n
    refine ⟨5 * n + 1, by omega, (downCursor (windows merge n)).published, ?_⟩
    change phaseEvent (windows merge ((5 * n + 1) / 5)) ((5 * n + 1) % 5) = _
    rw [show (5 * n + 1) / 5 = n by omega, show (5 * n + 1) % 5 = 1 by omega]
    rfl
  · intro n
    refine ⟨5 * n + 4, by omega, ?_⟩
    change phaseEvent (windows merge ((5 * n + 4) / 5)) ((5 * n + 4) % 5) = _
    rw [show (5 * n + 4) / 5 = n by omega, show (5 * n + 4) % 5 = 4 by omega]
    rfl
  · intro n id label
    change timedEvent (phaseEvent (windows merge (n / 5)) (n % 5)) = some (.start root id) at label
    generalize n % 5 = phase at label
    rcases phase with _ | _ | _ | _ | other <;> cases label

private def cycleSchedule : FairContinuation.Schedule Nat Nat where
  legal source label after := label = source % 5 ∧ after = source + 1
  serves selector _ label _ := label = selector
  next source := ⟨source % 5, source + 1, rfl, rfl⟩

/-- The exact phase stream is a projection of the shared recurrent fair
scheduler on this control's restricted transition relation. -/
theorem alternatingScheduleFair :
    ∀ first id, (∀ k ≥ first, ∃ n ≥ k, cycleSchedule.Enabled n id) →
      ∃ n ≥ first, n % 5 = id := by
  obtain ⟨states, labels, init, valid, fair⟩ := cycleSchedule.recurrentFairRun 0
  have stateIndex (n : Nat) : states n = n := by
    induction n with
    | zero => exact init
    | succ n prior => exact (valid n).2.trans (congrArg (· + 1) prior)
  intro first id recurring
  obtain ⟨n, later, picked⟩ := fair first id (by
    intro k after
    obtain ⟨n, hn, enabled⟩ := recurring k after
    exact ⟨n, hn, by rw [stateIndex]; exact enabled⟩)
  have label : labels n = n % 5 := (valid n).1.trans (congrArg (· % 5) (stateIndex n))
  exact ⟨n, later, label.symm.trans picked⟩

#print axioms alternatingScheduleFair
#print axioms alternatingTailServiceCadence
#print axioms alternatingRecoveryTail
#print axioms alternatingTailFacts

#print axioms trackedReleaseAlternation
#print axioms trackedGrantPrefix
#print axioms trackedReleasePrefix

end Engine.V7.Contracts.Proofs.R9A
