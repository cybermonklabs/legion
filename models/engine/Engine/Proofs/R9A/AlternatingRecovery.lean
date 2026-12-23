import Engine.Contracts
import Engine.NativeDrainControls
import Engine.Proofs.FairContinuation.All
import Engine.Proofs.R9A.ReleaseGapGates
import Engine.Proofs.R9A.AuthoredStart
import Engine.Proofs.R12a.WorkerLaunch
import Engine.Proofs.R9A.WorkerEnable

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
      (keeps : s.keepsModeAt (.fleet e) next) (native : Original.permitsNativeFleet s e next)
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
        simp only [RuleRunner.Rules.permitsNativeGap, tracked, cfg]
        cases e <;> try exact native
        all_goals
          cases ‹Fleet.Action› <;> try exact native
          all_goals
            cases ‹Engine.V7.Action› <;> try exact native
            all_goals cases ‹Engine.V6.Event› <;> exact native
      have dd : Original.permitsDrainGap (tracked s cursor) (.fleet e) next := by
        simpa only [RuleRunner.Rules.permitsDrainGap, RuleRunner.Rules.permitsDrainFleet, tracked, cfg] using drain
      have mode : (tracked s cursor).keepsModeAt (.gap (.fleet e)) (gap.afterFleet p next).fleet := by
        cases e <;> exact keeps
      simpa [tracked, published, gap, GapControls.State.afterFleet, GapControls.State.cursor,
        GapControls.Cursor.withFleet, RuleRunner.NativeState.captureGap, cfg] using
        (RuleRunner.Step.gap (tracked s cursor) (e := .fleet e) (t := gap.afterFleet p next)
          rfl taken mode (Or.inl rfl) nn dd)
  cases step with
  | fleet => exact lift (Audit.originalStep (by assumption)) (by assumption) (by assumption) (by assumption)
  | admission =>
    cases ‹AdmissionControls.MoveWith _ _ _ _ _› with
    | native actual =>
      exact lift actual (RuleRunner.State.keepsModeAtOfKeepsMode (by assumption)) (by assumption) (by assumption)
    | observed o => exact (knownNative _ o).elim
    | _ => contradiction
  | parent =>
    rcases ParentCapacityControls.originalMoves ‹ParentCapacityControls.MoveWith _ _ _ _ _› with actual | ⟨_, o⟩
    · exact lift actual (RuleRunner.State.keepsModeAtOfKeepsMode (by assumption)) (by assumption) (by assumption)
    · exact (knownNative _ o).elim
  | dropChildFailureDuty =>
    cases (‹RuleRunner.ChildFailureDrop Original _ _ _ _›).fault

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
        tracks actual (RuleRunner.State.keepsModeAtOfKeepsMode keep) (Or.inl rfl) nn dd)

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
  exact ⟨.next (.next (.next (trackedGrantPrefix merge) on) raw) off, rfl, offered, noReader,
    _, rfl, rfl, rfl, rfl, rfl⟩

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
  exact .gap s found (.disconnect _ up)
    (RuleRunner.State.keepsModeAtOfKeepsMode (by simp [RuleRunner.State.keepsMode, unattached])) trivial native drain

private theorem reconnectEdge {s : RuleRunner.State} {c : GapControls.Cursor}
    (found : s.gap = some c) (unattached : s.modeIssue = none) (down : c.connected = false) :
    RuleRunner.Step Original s .daemon (.gap (.reconnect c.published)) (reconnected s c) := by
  obtain ⟨native, drain⟩ := gapRepairGuard (s := s) (Or.inr ⟨c.published, rfl⟩)
  exact .gap s found (.reconnect _ (Or.inl down))
    (RuleRunner.State.keepsModeAtOfKeepsMode (by simp [RuleRunner.State.keepsMode, unattached])) trivial native drain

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

private structure OfflineWindow where
  state : RuleRunner.State
  cursor : GapControls.Cursor
  tracks : state.gap = some cursor
  down : cursor.connected = false
  unattached : state.modeIssue = none
  configured : state.native.limits.isSome = true
  quiet : state.native.pendingInput = none
  live : (state.native.drain.ledger state.fleet 0).process ≠ .crashed
  active : (state.native.drain.ledger state.fleet 0).phase = .active .a2
  epoch : (state.native.drain.ledger state.fleet 0).epoch = 0
  others : ∀ issue, issue ≠ 0 → state.native.drain.control issue = none

private def offlineFromRelease (merge : OpaqueMerge.State) : OfflineWindow :=
  let cursor := { baseCursor merge with published := 3 }
  { state := disconnected (released merge) cursor
    cursor := { cursor with connected := false }
    tracks := rfl
    down := rfl
    unattached := rfl
    configured := rfl
    quiet := rfl
    live := (show OpaqueModeDrain.Process.running ≠ .crashed by decide)
    active := rfl
    epoch := rfl
    others := fun _ _ => rfl }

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

private theorem inheritsMode (s : RuleRunner.State) (w : OfflineWindow)
    (keeps : s.native.drain.control = (crashState w).native.drain.control) :
    (s.native.drain.ledger s.fleet 0).phase = .active .a2 ∧
    (s.native.drain.ledger s.fleet 0).epoch = 0 := by
  unfold NativeDrain.State.ledger
  rw [keeps, crashedControl]
  exact ⟨w.active, w.epoch⟩

private theorem crashMode (w : OfflineWindow) :
    ((crashState w).native.drain.ledger (crashState w).fleet 0).phase = .active .a2 ∧
    ((crashState w).native.drain.ledger (crashState w).fleet 0).epoch = 0 := inheritsMode _ w rfl

private theorem onlineMode (w : OfflineWindow) :
    ((onlineState w).native.drain.ledger (onlineState w).fleet 0).phase = .active .a2 ∧
    ((onlineState w).native.drain.ledger (onlineState w).fleet 0).epoch = 0 := inheritsMode _ w (onlineControl w)

private theorem tickMode (w : OfflineWindow) :
    ((tickState w).native.drain.ledger (tickState w).fleet 0).phase = .active .a2 ∧
    ((tickState w).native.drain.ledger (tickState w).fleet 0).epoch = 0 :=
  inheritsMode _ w ((tickControl w).trans (onlineControl w))

private theorem lostMode (w : OfflineWindow) :
    ((lostState w).native.drain.ledger (lostState w).fleet 0).phase = .active .a2 ∧
    ((lostState w).native.drain.ledger (lostState w).fleet 0).epoch = 0 :=
  inheritsMode _ w ((lostControl w).trans ((tickControl w).trans (onlineControl w)))

private theorem otherControlUnchanged (s : RuleRunner.State) (w : OfflineWindow)
    (same : s.native.drain.control = (crashState w).native.drain.control) (i : IssueId) (other : i ≠ 0) :
    s.native.drain.control i = none := by
  rw [same]
  change (put w.state.native.drain.control 0 _) i = none
  simpa [put, other] using w.others i other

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
  active := by
    change (((lostState w).native.drain.setControl 0 _).ledger _ 0).phase = .active .a2
    exact (lostMode w).1
  epoch := by
    change (((lostState w).native.drain.setControl 0 _).ledger _ 0).epoch = 0
    exact (lostMode w).2
  others := fun i other => by
    change (put (lostState w).native.drain.control 0 _) i = none
    simpa [put, other] using
      otherControlUnchanged _ w ((lostControl w).trans ((tickControl w).trans (onlineControl w))) i other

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

private theorem phaseMode (w : OfflineWindow) (phase : Nat) :
    let s := phaseState w phase
    (s.native.drain.ledger s.fleet 0).phase = .active .a2 ∧ (s.native.drain.ledger s.fleet 0).epoch = 0 := by
  rcases phase with _ | _ | _ | _ | rest
  · exact ⟨w.active, w.epoch⟩
  · exact crashMode w
  · exact onlineMode w
  · exact tickMode w
  · exact lostMode w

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
  obtain ⟨_, isReady, wanted, absent, _⟩ := trackedReleasePrefix merge
  refine ⟨?_, ?_⟩
  · intro n
    have same := (phaseKeepsFleet (windows merge (n / 5)) (n % 5)).trans (windowFacts merge (n / 5)).1
    refine ⟨phaseNoOverlap _ _, ?_, ?_⟩
    · have sameWorld : world (tail.state n) = world (released merge) :=
        congrArg (fun f : Fleet.State => f.engine.world) same
      let row : Issue := { row := ⟨.in_progress, true, ⟨2, 0⟩⟩ }
      have found : (world (tail.state n)).dispatch.issues root.issue = some row :=
        (congrArg (fun w => w.dispatch.issues root.issue) sameWorld).trans rfl
      have mode := phaseMode (windows merge (n / 5)) (n % 5)
      exact ⟨(congrArg (fun f : Fleet.State => f.admission.wanted root) same).mpr wanted,
        fun live => absent (sameWorld ▸ live), row, found, rfl, rfl, mode.1, mode.2⟩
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

private theorem phaseQuiet (w : OfflineWindow) (phase : Nat) : (phaseState w phase).native.pendingInput = none := by
  rcases phase with _ | _ | _ | _ | rest
  · exact w.quiet
  · exact w.quiet
  · exact onlineQuiet w
  · exact onlineQuiet w
  · exact recoveredQuiet w

/-- A real configured release gap admits alternating disconnect, reconnect,
crash and boot edges without any joint launch window. -/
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
  let w := offlineFromRelease merge
  let c := { baseCursor merge with published := 3 }
  obtain ⟨path, _, _⟩ := trackedReleasePrefix merge
  have first : RuleRunner.Step Original (released merge) .daemon (.gap .disconnect) w.state :=
    disconnectEdge (s := released merge) (c := c) rfl rfl rfl
  refine ⟨w.state, crashState w, onlineState w, tickState w, lostState w, (nextOffline w).state,
    (downCursor w).published, .next path first, first,
    (phaseValid w 0 (by decide)).1, (phaseValid w 1 (by decide)).1,
    (phaseValid w 2 (by decide)).1, (phaseValid w 3 (by decide)).1,
    (phaseValid w 4 (by decide)).1, ?_, rfl⟩
  have facts := (alternatingTailFacts merge).1
  have finite (j : Nat) (bound : j < 5) :
      ¬ jointlyUp (phaseState w j) ∧ ArchitectOwed (phaseState w j) root ∧
        (fleet (phaseState w j)).release = .ready 1 ∧ (phaseState w j).native.pendingInput = none := by
    have say := facts j
    change ¬ jointlyUp (phaseState (windows merge (j / 5)) (j % 5)) ∧
      ArchitectOwed (phaseState (windows merge (j / 5)) (j % 5)) root ∧
      (fleet (phaseState (windows merge (j / 5)) (j % 5))).release = .ready 1 at say
    rw [Nat.div_eq_of_lt bound, Nat.mod_eq_of_lt bound] at say
    exact ⟨say.1, say.2.1, say.2.2, phaseQuiet w j⟩
  intro s member
  simp only [List.mem_cons, List.not_mem_nil, or_false] at member
  rcases member with rfl | rfl | rfl | rfl | rfl | rfl
  · exact finite 0 (by decide)
  · exact finite 1 (by decide)
  · exact finite 2 (by decide)
  · exact finite 3 (by decide)
  · exact finite 4 (by decide)
  · have say := facts 5
    exact ⟨say.1, say.2.1, say.2.2, (nextOffline w).quiet⟩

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

private def grantRef : RuleRunner.RequestRef := .grant 3
private def grantAnswer : RuleRunner.ReplyPayload := .grant (.committed ⟨0, 2⟩)
private def offered : RuleRunner.SenderState := { offered := put (fun _ => none) grantRef (some ()) }
private def arrived : RuleRunner.SenderState := { offered with arrived := put offered.arrived grantRef (some ()) }
private def grantRead : RuleRunner.SenderState := { arrived with
  reply := put arrived.reply grantRef (some grantAnswer)
  offered := put arrived.offered grantRef none
  arrived := put arrived.arrived grantRef none
  expired := put arrived.expired grantRef none }

private theorem noWorkGrant (id : Nat) : grantRef ≠ .work id := by intro impossible; cases impossible

private theorem grantOffered (merge : OpaqueMerge.State) :
    RuleRunner.SenderStep (atGrant merge) {} .dispatch (.offer grantRef) offered :=
  .offer _ _ noWorkGrant (by intro impossible; cases impossible) (by intro impossible; cases impossible) rfl rfl

private theorem grantArrived (merge : OpaqueMerge.State) :
    RuleRunner.SenderStep (atGrant merge) offered .daemon (.arrive grantRef) arrived :=
  .arrive _ _ noWorkGrant rfl rfl rfl

private theorem grantReadEdge (merge : OpaqueMerge.State) :
    RuleRunner.SenderStep (atGrant merge) arrived .daemon (.receive grantRef) grantRead :=
  .receive _ _ _ noWorkGrant (by intro impossible; cases impossible) rfl rfl rfl rfl

private def prefixState (merge : OpaqueMerge.State) (n : Nat) : RuleRunner.State :=
  let c0 := baseCursor merge
  let c1 := published c0 .dispatch
  let c2 := published c1 .dispatch
  match n with
  | 0 => tracked (grantLaunchState merge 0) c0
  | 1 => tracked (grantLaunchState merge 1) c1
  | 2 => tracked (grantLaunchState merge 2) c2
  | 3 => tracked (grantLaunchState merge 3) c2
  | 4 | 5 | 6 | 7 => atGrant merge
  | 8 => paused merge
  | 9 => gotEnd merge
  | 10 => released merge
  | _ => (offlineFromRelease merge).state

private def prefixEvent (n : Nat) : RuleRunner.Event :=
  match n with
  | 0 | 2 | 3 => match grantLaunchEvent n with
    | .fleet e => .gap (.fleet e)
    | other => other
  | 1 => grantLaunchEvent n
  | 4 => .sender (.offer grantRef)
  | 5 => .sender (.arrive grantRef)
  | 6 => .sender (.receive grantRef)
  | 7 => .gap (.fleet (.beginRelease 1))
  | 8 => .releaseEndInput 1
  | 9 => .gap (.fleet (.finishRelease 1))
  | _ => .gap .disconnect

private def prefixSender (n : Nat) : RuleRunner.SenderState :=
  match n with
  | 0 | 1 | 2 | 3 | 4 => {}
  | 5 => offered
  | 6 => arrived
  | _ => grantRead

private def prefixSenderEvent : Nat → Option RuleRunner.SenderAction
  | 4 => some (.offer grantRef)
  | 5 => some (.arrive grantRef)
  | 6 => some (.receive grantRef)
  | _ => none

private theorem quietAllows {s : RuleRunner.State} {e : RuleRunner.Event} (quiet : s.native.pendingInput = none) :
    RuleRunner.NativeUrgency.permits Original s e :=
  Or.inr (Or.inl (by simp [RuleRunner.Rules.allowsNormal, quiet]))

/-- Drain/transport alternation starts after the real grant reply was
received. Otherwise the cycle would leave a separate Envoy service debt. -/
def alternatingPrefix (merge : OpaqueMerge.State) : FairContinuation.Prefix Original 11 where
  state := prefixState merge
  sender := prefixSender
  owner n := match n with | 0 | 1 | 3 | 4 => .dispatch | _ => .daemon
  event := prefixEvent
  senderEvent := prefixSenderEvent
  valid n within := by
    let c0 := baseCursor merge
    let c1 := published c0 .dispatch
    let c2 := published c1 .dispatch
    let c3 := published c2 .dispatch
    have create := addTracking (grantLaunchStep merge 0 (by decide)) c0 rfl trivial rfl (by intro _ obs; cases obs)
    have verified := addTrackingEligibility (grantLaunchStep merge 1 (by decide)) c1
    have reserve := addTracking (grantLaunchStep merge 2 (by decide)) c2 rfl trivial rfl (by intro _ obs; cases obs)
    have grant := addTracking (grantLaunchStep merge 3 (by decide)) c2 rfl trivial rfl (by intro _ obs; cases obs)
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
    have disconnect := disconnectEdge (s := released merge) (c := c3) rfl rfl rfl
    rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | rest
    · exact ⟨create, rfl, quietAllows rfl⟩
    · exact ⟨verified, rfl, quietAllows rfl⟩
    · exact ⟨reserve, rfl, quietAllows rfl⟩
    · exact ⟨grant, rfl, quietAllows rfl⟩
    · exact ⟨rfl, ⟨rfl, grantOffered merge⟩, quietAllows rfl⟩
    · exact ⟨rfl, ⟨rfl, grantArrived merge⟩, quietAllows rfl⟩
    · exact ⟨rfl, ⟨rfl, grantReadEdge merge⟩, quietAllows rfl⟩
    · exact ⟨on, rfl, quietAllows rfl⟩
    · exact ⟨raw, rfl, quietAllows rfl⟩
    · exact ⟨off, rfl, quietAllows rfl⟩
    · exact ⟨disconnect, rfl, quietAllows rfl⟩
    · omega

theorem alternatingPrefixCarriesRelease (merge : OpaqueMerge.State) :
    (alternatingPrefix merge).ReleaseCarry := by
  intro n within episode active waiting
  rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | rest
  · cases active
  · cases active
  · cases active
  · cases active
  · cases active
  · cases active
  · cases active
  · cases active
  · have same : (1 : Nat) = episode := Fleet.Release.active.inj active
    subst episode
    exact Or.inl ⟨8, Nat.le_refl _, by decide, rfl, rfl⟩
  · have same : (1 : Nat) = episode := Fleet.Release.active.inj active
    subst episode
    cases waiting
  · cases active
  · omega

/-- The timer and part-local service behavior of the cyclic tail is
unchanged when it retains the prefix's settled grant transport. -/
def alternatingSettledTail (merge : OpaqueMerge.State) : Runner Original :=
  let tail := alternatingRecoveryTail merge
  { tail with
    sender := fun _ => grantRead
    valid := fun n => by
      have step := tail.valid n
      exact ⟨step.1, rfl, step.2.2⟩ }

private def joinedAlternation (merge : OpaqueMerge.State) : Runner Original :=
  (alternatingPrefix merge).join (alternatingSettledTail merge) rfl rfl rfl

private inductive FixtureLabel : Part → RuleRunner.Event → Option RuleRunner.SenderAction → Prop where
  | create : FixtureLabel .dispatch (.gap (.fleet (.base (.engine (.engine (.create 0)))))) none
  | eligible verdict : FixtureLabel .dispatch (.eligibility verdict) none
  | reserve : FixtureLabel .daemon (.gap (.fleet (.base (.admission (.reserve 3))))) none
  | grant : FixtureLabel .dispatch (.gap (.fleet (.base (.admission (.reply 3))))) none
  | offer : FixtureLabel .dispatch (.sender (.offer grantRef)) (some (.offer grantRef))
  | arrive : FixtureLabel .daemon (.sender (.arrive grantRef)) (some (.arrive grantRef))
  | receive : FixtureLabel .daemon (.sender (.receive grantRef)) (some (.receive grantRef))
  | begin : FixtureLabel .daemon (.gap (.fleet (.beginRelease 1))) none
  | rawEnd : FixtureLabel .daemon (.releaseEndInput 1) none
  | finish : FixtureLabel .daemon (.gap (.fleet (.finishRelease 1))) none
  | disconnect : FixtureLabel .daemon (.gap .disconnect) none
  | crash : FixtureLabel .dispatch (.drain (.crash 0)) none
  | reconnect mark : FixtureLabel .daemon (.gap (.reconnect mark)) none
  | tick : FixtureLabel .daemon (.gap (.fleet .tick)) none
  | boot : FixtureLabel .dispatch (.drain (.boot 0)) none

private theorem joinedFixtureLabel (merge : OpaqueMerge.State) (n : Nat) :
    let r := joinedAlternation merge
    FixtureLabel (r.owner n) (r.event n) (r.senderEvent n) := by
  by_cases early : n < 11
  · have prefixData := ((alternatingPrefix merge).joinBefore (alternatingSettledTail merge) rfl rfl rfl).2 n early
    change FixtureLabel ((joinedAlternation merge).owner n) ((joinedAlternation merge).event n)
      ((joinedAlternation merge).senderEvent n)
    unfold joinedAlternation
    rw [prefixData.1, prefixData.2.1, prefixData.2.2]
    rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | rest
    · exact .create
    · exact .eligible _
    · exact .reserve
    · exact .grant
    · exact .offer
    · exact .arrive
    · exact .receive
    · exact .begin
    · exact .rawEnd
    · exact .finish
    · exact .disconnect
    · omega
  · obtain ⟨k, rfl⟩ := Nat.exists_eq_add_of_le (Nat.le_of_not_gt early)
    let p := alternatingPrefix merge
    let t := alternatingSettledTail merge
    change FixtureLabel ((p.join t rfl rfl rfl).owner (11 + k))
      ((p.join t rfl rfl rfl).event (11 + k)) ((p.join t rfl rfl rfl).senderEvent (11 + k))
    rw [p.joinOwnerAtTail t rfl rfl rfl k, p.joinEventAtTail t rfl rfl rfl k,
      p.joinSenderEventAtTail t rfl rfl rfl k]
    change FixtureLabel (phaseOwner (k % 5)) (phaseEvent (windows merge (k / 5)) (k % 5)) none
    have small : k % 5 < 5 := Nat.mod_lt k (by decide)
    generalize k % 5 = phase at small ⊢
    rcases phase with _ | _ | _ | _ | other
    · exact .crash
    · exact .reconnect _
    · exact .tick
    · exact .disconnect
    · cases other with
      | zero => exact .boot
      | succ n => omega

private def entryFor : RuleRunner.Event → Option Input
  | .gap (.fleet (.base (.engine (.engine (.create i))))) =>
    some (.dispatch (.base (.engine (.engine (.create i)))))
  | .gap (.fleet (.beginRelease n)) => some (.releaseBegin n)
  | .releaseEndInput n => some (.releaseEnd n)
  | .gap .disconnect => some .disconnect
  | .sender (.arrive request) => some (.senderAccepted request)
  | other => nativeInputAt other

private structure BoundaryFacts (p : Part) (event : RuleRunner.Event)
    (tag : Option RuleRunner.SenderAction) : Prop where
  nativeRead : ∀ i, nativeInputAt event = some i → entryFor event = some i
  nativeWrite : ∀ i, i.isNativeIntake → entryFor event = some i → nativeInputAt event = some i
  noReady : ∀ id, entryFor event ≠ some (.ready id) ∧ event ≠ .ingress (.ready id)
  noStopFeed : ∀ stop, entryFor event ≠ some (.stopFeed stop) ∧ event ≠ .ingress (.stopFeed stop)
  noConnected : ∀ id, timedEvent event ≠ some (.connected id)
  noPersonAnswer : ∀ id, timedEvent event ≠ some (.base (.engine (.engine (.answerAsk id))))
  beginRecorded : ∀ id, timedEvent event = some (.beginRelease id) → entryFor event = some (.releaseBegin id)
  endRecorded : ∀ id, entryFor event = some (.releaseEnd id) ↔ event = .releaseEndInput id
  noWireLoss : ∀ id, event ≠ .request (.lose id)
  disconnectRecorded : event = .gap .disconnect → entryFor event = some .disconnect
  notAgent : p ≠ .agent
  arrivedRecorded : ∀ ref, tag = some (.arrive ref) → entryFor event = some (.senderAccepted ref)
  arrivedOnly : ∀ ref, entryFor event = some (.senderAccepted ref) → tag = some (.arrive ref)
  noReplyLoss : ∀ ref, tag ≠ some (.lose ref)
  noSilence : ∀ ref, tag ≠ some (.silence ref)
  notController : p ≠ .controller
  dispatchRecorded : ∀ e, p = .dispatch → timedEvent event = some e → DispatchCommand e →
    entryFor event = some (.dispatch e)

private theorem fixtureBoundary {p event tag} (label : FixtureLabel p event tag) :
    BoundaryFacts p event tag := by
  cases label <;> constructor <;>
    simp [entryFor, nativeInputAt, Input.isNativeIntake, timedEvent, RuleRunner.Event.capturedFleet,
      RuleRunner.EligibilityVerdict.event, DispatchCommand]
  all_goals intro i native equal; cases equal; cases native

private theorem arrivedGrantAtFive (merge : OpaqueMerge.State) {n : Nat} {req : RuleRunner.RequestRef}
    (taken : (joinedAlternation merge).senderEvent n = some (.arrive req)) : n = 5 ∧ req = grantRef := by
  by_cases early : n < 11
  · have same := ((alternatingPrefix merge).joinBefore (alternatingSettledTail merge) rfl rfl rfl).2 n early
    change ((alternatingPrefix merge).join (alternatingSettledTail merge) rfl rfl rfl).senderEvent n = _ at taken
    rw [same.2.2] at taken
    rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | rest <;> try cases taken
    · exact ⟨rfl, rfl⟩
  · obtain ⟨k, rfl⟩ := Nat.exists_eq_add_of_le (Nat.le_of_not_gt early)
    change ((alternatingPrefix merge).join (alternatingSettledTail merge) rfl rfl rfl).senderEvent (11 + k) = _ at taken
    rw [(alternatingPrefix merge).joinSenderEventAtTail (alternatingSettledTail merge) rfl rfl rfl k] at taken
    cases taken

private def alternatingInputs (merge : OpaqueMerge.State) : InputTrace :=
  FairContinuation.sampleScript (fun n => entryFor ((joinedAlternation merge).event n)) (fun _ => true) {}

/-- The constructed tape consumes exactly its raw events, including each
disconnect in the tail and the grant arrival in the prefix. -/
theorem alternatingCausalInputs (merge : OpaqueMerge.State) :
    CausalInputs (joinedAlternation merge) (alternatingInputs merge) := by
  let r := joinedAlternation merge
  let input := alternatingInputs merge
  have atEntry (n : Nat) : input.at n = entryFor (r.event n) := by
    simp [input, alternatingInputs, r]
  have fact (n : Nat) := fixtureBoundary (joinedFixtureLabel merge n)
  refine ⟨⟨⟨?_, ?_⟩, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_,
    FairContinuation.sampleScriptDelivers (by intro _ _ _ _; rfl),
    FairContinuation.sampleScriptListed, FairContinuation.sampleScriptOrdered, ?_⟩, ?_, ?_, ?_⟩
  · intro n i seen
    rw [atEntry]
    exact (fact n).nativeRead i seen
  · intro n i native seen
    rw [atEntry] at seen
    exact (fact n).nativeWrite i native seen
  · intro n id
    rw [atEntry]
    exact ⟨fun seen => ((fact n).noReady id).1 seen |>.elim,
      fun seen => ((fact n).noReady id).2 seen |>.elim⟩
  · intro n stop
    rw [atEntry]
    exact ⟨fun seen => ((fact n).noStopFeed stop).1 seen |>.elim,
      fun seen => ((fact n).noStopFeed stop).2 seen |>.elim⟩
  · intro n id seen
    exact ((fact n).noConnected id seen).elim
  · intro n ask seen
    exact ((fact n).noPersonAnswer ask seen).elim
  · intro n id raw
    rw [atEntry]
    exact Or.inl ((fact n).beginRecorded id raw)
  · intro n id
    rw [atEntry]
    exact (fact n).endRecorded id
  · intro n id lost
    exact ((fact n).noWireLoss id lost).elim
  · intro n seen
    rw [atEntry]
    exact (fact n).disconnectRecorded seen
  · intro n _ _ byAgent _
    exact ((fact n).notAgent byAgent).elim
  · intro n req seen
    rw [atEntry]
    exact (fact n).arrivedRecorded req seen
  · intro n req seen
    exact ((fact n).noReplyLoss req seen).elim
  · intro n req seen
    exact ((fact n).noSilence req seen).elim
  · intro n _ byController _
    exact ((fact n).notController byController).elim
  · intro n e owner seen what
    rw [atEntry]
    exact (fact n).dispatchRecorded e owner seen what
  · rfl
  · intro n id ready
    exact ((fact n).noReady id).2 ready |>.elim
  · intro n stop raw
    exact ((fact n).noStopFeed stop).2 raw |>.elim
  · intro n req accepted
    rw [atEntry] at accepted
    obtain ⟨rfl, rfl⟩ := arrivedGrantAtFive merge ((fact n).arrivedOnly req accepted)
    exact ⟨5, Nat.le_refl _, by intro impossible; cases impossible⟩

private theorem joinedCycleFleet (merge : OpaqueMerge.State) (k : Nat) :
    fleet ((joinedAlternation merge).state (11 + k)) = fleet (released merge) := by
  have joined : (joinedAlternation merge).state (11 + k) = (alternatingSettledTail merge).state k :=
    (alternatingPrefix merge).joinStateAtTail (alternatingSettledTail merge) rfl rfl rfl k
  rw [joined]
  exact (phaseKeepsFleet (windows merge (k / 5)) (k % 5)).trans (windowFacts merge (k / 5)).1

private theorem offeredThroughoutCycle (merge : OpaqueMerge.State) (k : Nat) :
    let r := joinedAlternation merge
    LaunchRunnable r (project r (alternatingInputs merge)) (11 + k) (.architect root) := by
  let r := joinedAlternation merge
  let n := 11 + k
  have same := joinedCycleFleet merge k
  obtain ⟨_, release, _⟩ := trackedReleasePrefix merge
  have stateEq : (joinedAlternation merge).state (11 + k) = (alternatingRecoveryTail merge).state k :=
    FairContinuation.Prefix.joinStateAtTail (alternatingPrefix merge) (alternatingSettledTail merge) rfl rfl rfl k
  have duringOwed : ArchitectOwed (r.state n) root := by
    change ArchitectOwed ((joinedAlternation merge).state (11 + k)) root
    rw [stateEq]
    exact ((alternatingTailFacts merge).1 k).2.1
  have duringRelease : (fleet (r.state n)).release = .ready 1 := (congrArg Fleet.State.release same).trans release
  have due : ((fleet (r.state n)).engine.retries root |>.getD {}).nextAt ≤ (timed (r.state n)).now := by
    change ((fleet ((joinedAlternation merge).state (11 + k))).engine.retries root |>.getD {}).nextAt ≤ _
    rw [same]
    exact Nat.zero_le _
  let row : Issue := { row := ⟨.in_progress, true, ⟨2, 0⟩⟩ }
  have found : (world (r.state n)).dispatch.issues root.issue = some row :=
    (congrArg (fun f : Fleet.State => f.engine.world.dispatch.issues root.issue) same).trans rfl
  refine ⟨⟨duringOwed, ⟨1, duringRelease⟩, due, row, found, rfl, ?_⟩, ?_⟩
  · intro id attempt present exactKey live _ architect
    apply duringOwed.2.1
    refine ⟨id, attempt, present, exactKey, architect, ?_⟩
    cases status : attempt.phase with
    | running => exact Or.inl rfl
    | pending => exact Or.inr rfl
    | ended => exact (live status).elim
  · obtain ⟨_, _, _, _, _, _, _, noWait, _⟩ := duringOwed.1
    exact noWait

/-- Individual current-view recovery and issue-drain boot do not imply
their overlap. The same due launch remains otherwise runnable from sample 11. -/
theorem alternatingRecoveryRefutesJointAvailability (merge : OpaqueMerge.State) :
    let r := joinedAlternation merge
    ¬ JointLaunchAvailability r (project r (alternatingInputs merge)) (.architect root) := by
  dsimp only
  intro joint
  obtain ⟨m, later, _, online, up⟩ := joint 11
    (fun k _ => ⟨11 + k, by omega, offeredThroughoutCycle merge k⟩) 11 (Nat.le_refl _)
  obtain ⟨k, rfl⟩ := Nat.exists_eq_add_of_le later
  have stateEq : (joinedAlternation merge).state (11 + k) = (alternatingRecoveryTail merge).state k :=
    FairContinuation.Prefix.joinStateAtTail (alternatingPrefix merge) (alternatingSettledTail merge) rfl rfl rfl k
  rw [stateEq] at online up
  exact ((alternatingTailFacts merge).1 k).1 ⟨online, up⟩

private theorem alternatingOwnerlessTransport (merge : OpaqueMerge.State) (n : Nat) :
    fleet ((alternatingSettledTail merge).state n) = fleet (released merge) :=
  (phaseKeepsFleet (windows merge (n / 5)) (n % 5)).trans (windowFacts merge (n / 5)).1

private theorem onlyRecordedGrant {s : RuleRunner.State} {merge : OpaqueMerge.State}
    (same : fleet s = fleet (released merge)) {req : RuleRunner.RequestRef}
    (recorded : RuleRunner.RequestRecorded s req) : req = grantRef := by
  cases req with
  | grant id =>
    change (fleet s).grants id ≠ none at recorded
    rw [same] at recorded
    by_cases exactId : id = 3
    · subst id; rfl
    · change put (fun _ => none) 3 _ id ≠ none at recorded
      exact (recorded (by simp [put, exactId])).elim
  | work id =>
    change (fleet s).workRequests id ≠ none at recorded
    rw [same] at recorded
    exact (recorded rfl).elim
  | terminal id =>
    change (fleet s).finalRequests id ≠ none at recorded
    rw [same] at recorded
    exact (recorded rfl).elim
  | parent id =>
    change (fleet s).engine.pending id ≠ none at recorded
    rw [same] at recorded
    exact (recorded rfl).elim

private theorem settledAtGrant (req : RuleRunner.RequestRef) : grantRead.offered req = none := by
  by_cases same : req = grantRef <;> simp [grantRead, arrived, offered, put, same]

theorem alternatingSenderServices (merge : OpaqueMerge.State) (p : Part) (action : RuleRunner.SenderAction) :
    SenderService (alternatingSettledTail merge) p action := by
  intro n recurring
  obtain ⟨m, _, next, step, _⟩ := recurring n (Nat.le_refl _)
  have same := alternatingOwnerlessTransport merge m
  change RuleRunner.SenderStep ((alternatingSettledTail merge).state m) grantRead p action next at step
  have blocked (req : RuleRunner.RequestRef) (recorded : RuleRunner.RequestRecorded ((alternatingSettledTail merge).state m) req)
      (fresh : grantRead.reply req = none) : False := by
    have exactGrant := onlyRecordedGrant same recorded
    subst req
    cases fresh
  cases step <;> first
  | exact (blocked _ (by assumption) (by assumption)).elim
  | (have absent := settledAtGrant ‹RuleRunner.RequestRef›
     have impossible : none = some () := absent.symm.trans ‹grantRead.offered _ = some ()›
     cases impossible)

theorem alternatingDutyServices (merge : OpaqueMerge.State) (duty : NativeDuties.Duty) (id : SessionId) :
    DutyService (alternatingSettledTail merge) duty id := by
  intro n recurring
  obtain ⟨m, _, ⟨_, _, _, step, _⟩, _⟩ := recurring n (Nat.le_refl _)
  obtain ⟨_, _, key, _, _, reader, _, _, after, _⟩ := step.deliveryExactly
  have same := alternatingOwnerlessTransport merge m
  have worldAfter := (congrArg NativeDuties.world after).trans
    (NativeDuties.deliver_current ((alternatingSettledTail merge).state m).fleet duty id)
  rw [worldAfter] at reader
  have worldBefore : NativeDuties.world ((alternatingSettledTail merge).state m).fleet = world (released merge) :=
    congrArg (fun f : Fleet.State => f.engine.world) same
  rw [worldBefore] at reader
  cases reader.2

private theorem phaseOtherProcess (w : OfflineWindow) (phase : Nat) (issue : IssueId) (other : issue ≠ 0) :
    let s := phaseState w phase
    (s.native.drain.ledger s.fleet issue).process = .running := by
  have present : (phaseState w phase).native.drain.control issue = none := by
    rcases phase with _ | _ | _ | _ | rest
    · exact w.others issue other
    · exact otherControlUnchanged _ w rfl issue other
    · exact otherControlUnchanged _ w (onlineControl w) issue other
    · exact otherControlUnchanged _ w ((tickControl w).trans (onlineControl w)) issue other
    · exact otherControlUnchanged _ w ((lostControl w).trans ((tickControl w).trans (onlineControl w))) issue other
  intro s
  unfold NativeDrain.State.ledger
  rw [present]
  cases (NativeDrain.world s.fleet).dispatch.issues issue <;> rfl

/-- The fair selectors for reconnect and boot take the next recurrence,
not a step at the first available sample. No unrelated issue goes down. -/
theorem alternatingRecoveryService (merge : OpaqueMerge.State) :
    let r := alternatingSettledTail merge
    (Services r .daemon fun e => ∃ mark, e = .gap (.reconnect mark)) ∧
    (∀ issue, Services r .dispatch (· = .drain (.boot issue))) := by
  constructor
  · intro n _
    refine ⟨5 * n + 1, by omega, ?_, ?_⟩
    · change phaseOwner ((5 * n + 1) % 5) = .daemon
      rw [show (5 * n + 1) % 5 = 1 by omega]
      rfl
    · refine ⟨(downCursor (windows merge n)).published, ?_⟩
      change phaseEvent (windows merge ((5 * n + 1) / 5)) ((5 * n + 1) % 5) = _
      rw [show (5 * n + 1) / 5 = n by omega, show (5 * n + 1) % 5 = 1 by omega]
      rfl
  · intro issue n recurring
    have exactIssue : issue = 0 := by
      apply Classical.byContradiction
      intro other
      obtain ⟨m, _, label, next, taken, step, _⟩ := recurring n (Nat.le_refl _)
      subst label
      have original : (alternatingSettledTail merge).policy m = Original := by simp [Runner.policy]
      rw [original] at step
      have down {s t : RuleRunner.State} (move : RuleRunner.Step Original s .dispatch (.drain (.boot issue)) t) :
          (s.native.drain.ledger s.fleet issue).process = .crashed := by
        cases move
        cases ‹NativeDrain.Step _ _ _ _ _ _›
        assumption
      have up := phaseOtherProcess (windows merge (m / 5)) (m % 5) issue other
      cases up.symm.trans (down step)
    subst issue
    refine ⟨5 * n + 4, by omega, ?_, ?_⟩
    · change phaseOwner ((5 * n + 4) % 5) = .dispatch
      rw [show (5 * n + 4) % 5 = 4 by omega]
      rfl
    · change phaseEvent (windows merge ((5 * n + 4) / 5)) ((5 * n + 4) % 5) = _
      rw [show (5 * n + 4) / 5 = n by omega, show (5 * n + 4) % 5 = 4 by omega]
      rfl

private structure QuietFiles where
  request : Option RequestTransport.Cursor
  starts : Table SessionId StartClock
  saved : Table SessionId RuleRunner.SavedReady
  duties : NativeDuties.State
  finalization : NativeFinalization.State
  choice : NativeChoice.State

private def quietFiles (s : RuleRunner.State) : QuietFiles :=
  ⟨s.request, s.fleet.starts, s.native.savedReady, s.native.duties, s.native.finalization, s.native.choice⟩

private theorem quietGapFiles (s : RuleRunner.State) (e : GapControls.Event) (g : GapControls.State)
    (direct : e = .disconnect ∨ ∃ mark, e = .reconnect mark) (starts : g.fleet.starts = s.fleet.starts) :
    quietFiles (gapState s e g) = quietFiles s := by
  rcases direct with rfl | ⟨_, rfl⟩ <;> cases cfg : s.native.limits <;>
    simp [quietFiles, gapState, RuleRunner.NativeState.captureGap, RuleRunner.NativeState.afterFleet, cfg, starts]

private theorem quietTickFiles (s : RuleRunner.State) (c : GapControls.Cursor) :
    quietFiles (tickedState s c) = quietFiles s := by
  cases cfg : s.native.limits <;>
    simp [quietFiles, tickedState, trackedFleet, RuleRunner.NativeState.captureFleet,
      RuleRunner.NativeState.afterFleet, NativeChoice.observesFleet, NativeDuties.State.captureFleet, cfg]

private theorem phaseFiles (w : OfflineWindow) (phase : Nat) : quietFiles (phaseState w phase) = quietFiles w.state := by
  have online : quietFiles (onlineState w) = quietFiles w.state :=
    quietGapFiles (crashState w) (.reconnect (downCursor w).published) _ (Or.inr ⟨_, rfl⟩) rfl
  have ticked : quietFiles (tickState w) = quietFiles w.state :=
    (quietTickFiles _ _).trans online
  rcases phase with _ | _ | _ | _ | rest
  · rfl
  · rfl
  · exact online
  · exact ticked
  · exact (quietGapFiles (tickState w) .disconnect _ (Or.inl rfl) rfl).trans ticked

private theorem windowFiles (merge : OpaqueMerge.State) (n : Nat) :
    quietFiles (windows merge n).state = quietFiles (released merge) := by
  induction n with
  | zero => exact quietGapFiles (released merge) .disconnect _ (Or.inl rfl) rfl
  | succ n earlier => exact (phaseFiles (windows merge n) 4).trans earlier

private theorem phaseGap (w : OfflineWindow) (phase : Nat) : ∃ cursor, (phaseState w phase).gap = some cursor := by
  rcases phase with _ | _ | _ | _ | rest
  · exact ⟨_, w.tracks⟩
  · exact ⟨_, crashTracked w⟩
  · exact ⟨_, rfl⟩
  · exact ⟨_, rfl⟩
  · exact ⟨_, rfl⟩

private theorem phaseAlwaysActive (w : OfflineWindow) (phase : Nat) (i : IssueId) :
    ∃ owner, ((phaseState w phase).native.drain.ledger (phaseState w phase).fleet i).phase = .active owner := by
  by_cases rootIssue : i = 0
  · subst i
    exact ⟨.a2, (phaseMode w phase).1⟩
  · have missing : (phaseState w phase).native.drain.control i = none := by
      rcases phase with _ | _ | _ | _ | rest
      · exact w.others i rootIssue
      · exact otherControlUnchanged _ w rfl i rootIssue
      · exact otherControlUnchanged _ w (onlineControl w) i rootIssue
      · exact otherControlUnchanged _ w ((tickControl w).trans (onlineControl w)) i rootIssue
      · exact otherControlUnchanged _ w ((lostControl w).trans ((tickControl w).trans (onlineControl w))) i rootIssue
    unfold NativeDrain.State.ledger
    rw [missing]
    cases (NativeDrain.world (phaseState w phase).fleet).dispatch.issues i <;> exact ⟨_, rfl⟩

private theorem releasedHasNoCandidate (merge : OpaqueMerge.State) (key : EscalationKey) (since : Nat) :
    ¬ (released merge).native.choice.candidate key since := by
  intro candidate
  rcases candidate with ⟨earlier, _⟩ | ⟨⟨_, _, _, impossible⟩, _, _, _⟩
  · rcases earlier with ⟨earlier, _⟩ | ⟨⟨_, _, _, impossible⟩, _, _, _⟩
    · rcases earlier with ⟨earlier, _⟩ | ⟨⟨_, _, _, impossible⟩, _, _, _⟩
      · rcases earlier with ⟨earlier, _⟩ | ⟨⟨_, _, _, impossible⟩, _, _, _⟩
        · exact earlier
        · cases impossible
      · cases impossible
    · cases impossible
  · cases impossible

def alternatingFleet (merge : OpaqueMerge.State) : Fleet.State := fleet (released merge)

/-- The tail changes time, cursor and the process bit of issue 0. It does not
create any unrelated transport, ticket or executable obligation. -/
structure AlternatingCutFacts (merge : OpaqueMerge.State) (s : RuleRunner.State) : Prop where
  sameFleet : fleet s = alternatingFleet merge
  noCursorRequest : s.request = none
  noStart : ∀ id, s.fleet.starts id = none
  noReady : ∀ id, s.native.savedReady id = none
  nativeDuties : s.native.duties = {}
  noTrain : s.native.finalization = {}
  noChoice : ∀ key since, ¬ s.native.choice.candidate key since
  noAttached : s.modeIssue = none
  anyGap : ∃ cursor, s.gap = some cursor
  limits : ∃ limits, s.native.limits = some limits
  noDraining : ∀ i, ∃ owner, (s.native.drain.ledger s.fleet i).phase = .active owner
  disjointRecovery : ¬ jointlyUp s

theorem alternatingCutFacts (merge : OpaqueMerge.State) (n : Nat) :
    AlternatingCutFacts merge ((alternatingSettledTail merge).state n) := by
  let w := windows merge (n / 5)
  let phase := n % 5
  let s := phaseState w phase
  have files := (phaseFiles w phase).trans (windowFiles merge (n / 5))
  have attached : s.modeIssue = none := by rcases phase with _ | _ | _ | _ | rest <;> exact w.unattached
  have cfg : s.native.limits.isSome = true := by
    rcases phase with _ | _ | _ | _ | rest
    · exact w.configured
    · exact w.configured
    · change (onlineState w).native.limits.isSome = true
      rw [onlineLimits]
      exact w.configured
    · change (onlineState w).native.limits.isSome = true
      rw [onlineLimits]
      exact w.configured
    · change (nextOffline w).state.native.limits.isSome = true
      exact (nextOffline w).configured
  have limits : ∃ limits, s.native.limits = some limits := by
    cases found : s.native.limits with
    | none => rw [found] at cfg; cases cfg
    | some lim => exact ⟨lim, rfl⟩
  refine ⟨alternatingOwnerlessTransport merge n, congrArg QuietFiles.request files,
    fun id => congrArg (fun f : QuietFiles => f.starts id) files,
    fun id => congrArg (fun f : QuietFiles => f.saved id) files,
    congrArg QuietFiles.duties files, congrArg QuietFiles.finalization files, ?_,
    attached, phaseGap w phase, limits, phaseAlwaysActive w phase, phaseNoOverlap w phase⟩
  intro key since candidate
  exact releasedHasNoCandidate merge key since ((congrArg (fun f : QuietFiles => f.choice.candidate key since) files).mp candidate)

private theorem noTrackedStartInCycle (merge : OpaqueMerge.State) (n : Nat) (key : EscalationKey)
    (id : SessionId) (same : key.issue = 0) (t : RuleRunner.State) :
    ¬ RuleRunner.Step Original ((alternatingSettledTail merge).state n) .daemon (.gap (.fleet (.start key id))) t := by
  intro move
  let s := (alternatingSettledTail merge).state n
  have facts := alternatingCutFacts merge n
  obtain ⟨cursor, tracks⟩ := facts.anyGap
  obtain ⟨limits, configured⟩ := facts.limits
  obtain ⟨online, live, _⟩ := trackedArchitectUsesJointWindow tracks configured move
  have allOnline : ∀ c, s.gap = some c → c.connected = true := by
    intro other attached
    have sameCursor := Option.some.inj (tracks.symm.trans attached)
    subst other
    exact online
  exact facts.disjointRecovery ⟨allOnline, by rw [← same]; exact live⟩

/-- No architect start can be selected anywhere in the actual alternating
tail, although its architect is runnable and neither service is lost forever. -/
theorem alternatingArchitectService (merge : OpaqueMerge.State) (key : EscalationKey) :
    Services (alternatingSettledTail merge) .daemon (fun label => ∃ id, timedEvent label = some (.start key id)) := by
  intro n recurring
  obtain ⟨m, _, event, next, ⟨id, seen⟩, action, _⟩ := recurring n (Nat.le_refl _)
  have policy : (alternatingSettledTail merge).policy m = Original := by simp [Runner.policy]
  rw [policy] at action
  let s := (alternatingSettledTail merge).state m
  have facts := alternatingCutFacts merge m
  obtain ⟨cursor, tracks⟩ := facts.anyGap
  have onlyRoute : event = .gap (.fleet (.start key id)) := by
    rcases architectStartRoute seen with rfl | gap
    · cases action <;>
        (have absent : s.gap = none := by assumption
         have impossible : none = some cursor := absent.symm.trans tracks
         cases impossible)
    · exact gap
  subst event
  obtain ⟨limits, configured⟩ := facts.limits
  obtain ⟨_, _, row, found⟩ := trackedArchitectUsesJointWindow tracks configured action
  have onlyRoot : key.issue = 0 := by
    change (fleet s).engine.world.dispatch.issues key.issue = some row at found
    rw [facts.sameFleet] at found
    by_cases exact : key.issue = 0
    · assumption
    · change (put (put (fun _ => none) 0 _) 0 _) key.issue = some row at found
      simp [put, exact] at found
  exact (noTrackedStartInCycle merge m key id onlyRoot next action).elim

private theorem noStepWithoutDrain {s t : RuleRunner.State} {i epoch : Nat} {event : RuleRunner.Event}
    (active : ∃ owner, (s.native.drain.ledger s.fleet i).phase = .active owner)
    (label : (∃ target, event = .drain (.finishSwitch i epoch target)) ∨ event = .drain (.abortSwitch i epoch))
    (move : RuleRunner.Step Original s .dispatch event t) : False := by
  obtain ⟨owner, ownerAt⟩ := active
  rcases label with ⟨_, rfl⟩ | rfl <;>
    cases move <;> cases ‹NativeDrain.Step _ _ _ _ _ _› <;>
    (have conflict := ownerAt.symm.trans (show (s.native.drain.ledger s.fleet i).phase = .draining _ _ from by assumption)
     cases conflict)

theorem alternatingScopedServices (merge : OpaqueMerge.State) {selects}
    (need : FairContinuation.ScopedNeed selects) : ServicesAt (alternatingSettledTail merge) .dispatch selects := by
  intro n recurring
  obtain ⟨m, _, event, next, selected, move, _⟩ := recurring n (Nat.le_refl _)
  let r := alternatingSettledTail merge
  let s := r.state m
  have facts := alternatingCutFacts merge m
  have policy : r.policy m = Original := by simp [Runner.policy]
  rw [policy] at move
  exfalso
  cases need with
  | conclusion i ep =>
    change (∃ target, event = .drain (.finishSwitch i ep target)) ∨ event = .drain (.abortSwitch i ep) ∨
      (s.modeIssue = some i ∧ _) at selected
    rcases selected with ⟨target, exact⟩ | exact | ⟨attached, _⟩
    · exact noStepWithoutDrain (facts.noDraining i) (Or.inl ⟨target, exact⟩) move
    · exact noStepWithoutDrain (facts.noDraining i) (Or.inr exact) move
    · cases facts.noAttached.symm.trans attached
  | nativeDisposition i ep addr source =>
    obtain ⟨⟨_, _, draining⟩, _⟩ := selected
    obtain ⟨_, active⟩ := facts.noDraining i
    cases active.symm.trans draining
  | attachedDisposition i ep source =>
    cases facts.noAttached.symm.trans selected.1
  | dutyDisposition i ep duty =>
    obtain ⟨record, _, allowed⟩ := selected
    obtain ⟨_, _, _, _, _, draining, _⟩ := allowed
    obtain ⟨_, active⟩ := facts.noDraining i
    cases active.symm.trans draining
  | rejectDecision obligation decision =>
    obtain ⟨guard, _⟩ := selected
    obtain ⟨owed, row, known, _⟩ := guard.1
    change (fleet s).engine.world.dispatch.obligations obligation = some owed at known
    rw [facts.sameFleet] at known
    cases known

theorem alternatingReleaseOperator (merge : OpaqueMerge.State) :
    ReleaseOperatorService (alternatingSettledTail merge) := by
  intro n ep active _
  have ready := (alternatingTailFacts merge).1 n
  have conflict : Fleet.Release.ready 1 = .active ep := ready.2.2.symm.trans active
  cases conflict

private def pendingTicket : StartClock := ⟨root, .architect, 1⟩
private def oldGrantCursor (merge : OpaqueMerge.State) : GapControls.Cursor := { baseCursor merge with published := 3 }
private def grantCursor (merge : OpaqueMerge.State) : GapControls.Cursor :=
  ((oldGrantCursor merge).withFleet (atGrant merge).fleet).reconcile.cursor
private def pendingBeforePause (merge : OpaqueMerge.State) : RuleRunner.State :=
  tracked (grantLaunchState merge 5) (grantCursor merge)

private def pendingPaused (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := pendingBeforePause merge
  let f := { s.fleet with fleet := { s.fleet.fleet with release := .active 1 }, releaseActor := some (.operator 0) }
  trackedFleet s (grantCursor merge) (.beginRelease 1) f

private def pendingGotEnd (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := pendingPaused merge
  { s with native := s.native.recordReleaseEnd s.fleet.fleet.release 1 }

private def pendingReleased (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := pendingGotEnd merge
  let f := { s.fleet with fleet := { s.fleet.fleet with release := .ready 1 }, releaseActor := none }
  trackedFleet s (grantCursor merge) (.finishRelease 1) f

private theorem pendingIntentPrefix (merge : OpaqueMerge.State) :
    RuleRunner.Path Original (tracked (grantLaunchState merge 0) (baseCursor merge)) (pendingBeforePause merge) := by
  have caughtUp : RuleRunner.Step Original (atGrant merge) .daemon (.gap (.reconnect 3))
      (tracked (grantLaunchState merge 4) (grantCursor merge)) :=
    .gap (atGrant merge) rfl (.reconnect _ (Or.inr (show 1 < 3 by decide)))
      (RuleRunner.State.keepsModeAtOfKeepsMode (by intro _ impossible; cases impossible)) trivial trivial trivial
  have readCurrent : ((grantCursor merge).withFleet (atGrant merge).fleet).actGuard (.start root 3) := by
    refine ⟨⟨.in_progress, rfl⟩, ?_⟩
    rintro ⟨_, _, status, epoch, _, _, _, known, past⟩
    have same : 0 = epoch :=
      congrArg Prod.snd (Option.some.inj (show some (.in_progress, 0) = some (status, epoch) from known))
    subst epoch
    exact (Nat.not_lt_zero _) past
  have write := addTracking (grantLaunchStep merge 4 (by decide)) (grantCursor merge) rfl
    readCurrent rfl (by intro _ observed; cases observed)
  exact .next (.next (trackedGrantPrefix merge) caughtUp) write

private theorem pendingPauseEdge (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (pendingBeforePause merge) .daemon
      (.gap (.fleet (.beginRelease 1))) (pendingPaused merge) := by
  have begins : TimedFleet.Step (pendingBeforePause merge).fleet .daemon (.beginRelease 1) (pendingPaused merge).fleet :=
    .beginRelease _ _ _ _ (Or.inr (Or.inl rfl)) (.releaseBegan _ 0 1 rfl (by decide))
  exact trackedDaemon rfl rfl rfl rfl begins trivial ⟨trivial, Or.inl ⟨rfl, Or.inl (by decide)⟩⟩
    (quietFleetDoesNotTouchDrain (Or.inr (Or.inl ⟨1, rfl⟩)) rfl)

private theorem pendingReleasePrefix (merge : OpaqueMerge.State) :
    RuleRunner.Path Original (tracked (grantLaunchState merge 0) (baseCursor merge)) (pendingReleased merge) := by
  let t := pendingPaused merge
  have offer : RuleRunner.Step Original t .daemon (.releaseEndInput 1) (pendingGotEnd merge) :=
    .releaseEndInput _ _
  have concludes : TimedFleet.Step (pendingGotEnd merge).fleet .daemon (.finishRelease 1) (pendingReleased merge).fleet :=
    .finishRelease _ _ (.operator 0) _ rfl (.releaseFinished _ _ rfl)
  have off : RuleRunner.Step Original (pendingGotEnd merge) .daemon (.gap (.fleet (.finishRelease 1))) (pendingReleased merge) :=
    trackedDaemon rfl rfl rfl rfl concludes trivial ⟨trivial, rfl⟩
      (quietFleetDoesNotTouchDrain (Or.inr (Or.inr ⟨1, rfl⟩)) rfl)
  exact .next (.next (.next (pendingIntentPrefix merge) (pendingPauseEdge merge)) offer) off

theorem pausedTimedStepCurrentUnsentWitness (merge : OpaqueMerge.State) :
    ∃ (s : RuleRunner.State) (t : TimedFleet.State) (ticket : StartClock),
      RuleRunner.Path Original (tracked (grantLaunchState merge 0) (baseCursor merge)) s ∧
      TimedFleet.Step s.fleet .daemon .tick t ∧ s.fleet.fleet.release = .active 1 ∧
      s.fleet.pending 3 ticket ∧ s.fleet.sent 3 = none ∧ s.fleet.current ticket.key ∧
      s.native.limits = some ({} : Limits) ∧ Original.permitsNativeFleet s .tick t := by
  let s := pendingPaused merge
  refine ⟨s, { s.fleet with now := s.fleet.now + 1 }, pendingTicket, ?_, .tick _,
    rfl, ⟨rfl, rfl, rfl⟩, rfl, ?_, rfl, ⟨trivial, trivial⟩⟩
  · exact .next (pendingIntentPrefix merge) (pendingPauseEdge merge)
  · exact ⟨{ row := ⟨.in_progress, true, ⟨2, 0⟩⟩ }, rfl, rfl, Or.inl rfl⟩

#print axioms pausedTimedStepCurrentUnsentWitness

private def pendingOffline (merge : OpaqueMerge.State) : OfflineWindow where
  state := disconnected (pendingReleased merge) (grantCursor merge)
  cursor := { grantCursor merge with connected := false }
  tracks := rfl
  down := rfl
  unattached := rfl
  configured := rfl
  quiet := rfl
  live := by exact (show OpaqueModeDrain.Process.running ≠ .crashed by decide)
  active := rfl
  epoch := rfl
  others := fun _ _ => rfl

/-- The exact rooted pending ticket can reach an ordered release gap without
being sent. Each phase of the alternating recovery denies its send. -/
theorem pendingReleaseSendNeedsJointRecovery (merge : OpaqueMerge.State) :
    let w := pendingOffline merge
    RuleRunner.Path Original (tracked (grantLaunchState merge 0) (baseCursor merge)) w.state ∧
    (∀ phase, PendingStart (phaseState w phase) 3 pendingTicket ∧
      (fleet (phaseState w phase)).release = .ready 1) ∧
    ∀ phase t, ¬ RuleRunner.Step Original (phaseState w phase) .daemon (.gap (.fleet (.send 3))) t := by
  let w := pendingOffline merge
  have split : RuleRunner.Step Original (pendingReleased merge) .daemon (.gap .disconnect) w.state :=
    disconnectEdge (s := pendingReleased merge) (c := grantCursor merge) rfl rfl rfl
  refine ⟨.next (pendingReleasePrefix merge) split, ?_, ?_⟩
  · intro phase
    rcases phase with _ | _ | _ | _ | others <;> exact ⟨⟨rfl, rfl, rfl, rfl⟩, rfl⟩
  · intro phase t action
    obtain ⟨cursor, tracks⟩ := phaseGap w phase
    have stored : (phaseState w phase).fleet.starts 3 = some pendingTicket := by
      rcases phase with _ | _ | _ | _ | others <;> rfl
    have cfg : (phaseState w phase).native.limits = some ({} : Limits) := by
      rcases phase with _ | _ | _ | _ | others <;> rfl
    obtain ⟨online, live⟩ := trackedSendUsesJointWindow tracks cfg stored action
    refine phaseNoOverlap w phase ⟨?_, live⟩
    intro observed present
    have same := Option.some.inj (tracks.symm.trans present)
    subst observed
    exact online

private theorem absentService {p : Part} {selects : RuleRunner.Event → Prop} (merge : OpaqueMerge.State)
    (unavailable : ∀ n event next, selects event →
      RuleRunner.Step Original ((alternatingSettledTail merge).state n) p event next → False) :
    Services (alternatingSettledTail merge) p selects := by
  intro n recurring
  obtain ⟨m, _, event, next, selected, move, _⟩ := recurring n (Nat.le_refl _)
  have policy : (alternatingSettledTail merge).policy m = Original := by simp [Runner.policy]
  rw [policy] at move
  exact (unavailable m event next selected move).elim

private theorem noCurrentDrain (merge : OpaqueMerge.State) (n i : Nat) :
    ¬ NativeDrain.InDrain ((alternatingSettledTail merge).state n).native.drain
      ((alternatingSettledTail merge).state n).fleet i := by
  obtain ⟨_, active⟩ := (alternatingCutFacts merge n).noDraining i
  rintro ⟨_, _, _, draining⟩
  cases active.symm.trans draining

theorem alternatingRequestService (merge : OpaqueMerge.State) (owner : Part) (event : RequestTransport.Event) :
    Services (alternatingSettledTail merge) owner (· = .request event) := by
  apply absentService merge
  intro n label next chosen move
  subst label
  have absent := (alternatingCutFacts merge n).noCursorRequest
  have tracking {s t : RuleRunner.State} {p event}
      (actual : RuleRunner.Step Original s p (.request event) t) : s.request ≠ none := by
    cases actual
    rename_i cursor next tracked _
    intro missing
    rw [missing] at tracked
    cases tracked
  exact tracking move absent

theorem alternatingQueueService (merge : OpaqueMerge.State) (id : SessionId) :
    Services (alternatingSettledTail merge) .daemon (· = .queueExpired id) := by
  apply absentService merge
  intro n label next chosen move
  subst label
  have noStart := (alternatingCutFacts merge n).noStart id
  obtain ⟨_, ticket, pending, _⟩ := move.queueExpiry
  cases noStart.symm.trans pending.1

theorem alternatingSavedReadyServices (merge : OpaqueMerge.State) (id : SessionId) :
    Services (alternatingSettledTail merge) .daemon (· = .recoverReady id) ∧
    Services (alternatingSettledTail merge) .daemon (· = .retireReady id) := by
  constructor <;> apply absentService merge <;> intro n label next chosen move <;> subst label
  all_goals
    have noReady := (alternatingCutFacts merge n).noReady id
    cases move
    have impossible : none = some ‹RuleRunner.SavedReady› := noReady.symm.trans (by assumption)
    cases impossible

theorem alternatingDrainCancellationServices (merge : OpaqueMerge.State) (i id : Nat) :
    Services (alternatingSettledTail merge) .dispatch (· = .drain (.authorizeStartCancellation i id)) ∧
    Services (alternatingSettledTail merge) .daemon (· = .drain (.cancelStart i id)) := by
  constructor <;> apply absentService merge <;> intro n label next chosen move <;> subst label
  all_goals
    have noDrain := noCurrentDrain merge n i
    cases move
    cases ‹NativeDrain.Step _ _ _ _ _ _›
    exact noDrain (by assumption)

theorem alternatingChoiceService (merge : OpaqueMerge.State) (key : EscalationKey) :
    Services (alternatingSettledTail merge) .dispatch (fun event => ∃ owed, event = .openChoice key owed) := by
  apply absentService merge
  rintro n label next ⟨owed, rfl⟩ move
  have noChoice := (alternatingCutFacts merge n).noChoice key
  cases move
  exact noChoice _ (by assumption)

private theorem noTailAttempt (merge : OpaqueMerge.State) (n id : Nat) :
    (world ((alternatingSettledTail merge).state n)).daemon.attempts id = none := by
  change (fleet ((alternatingSettledTail merge).state n)).engine.world.daemon.attempts id = none
  rw [alternatingOwnerlessTransport]
  rfl

theorem alternatingWorkerServices (merge : OpaqueMerge.State) (id since : Nat) :
    Services (alternatingSettledTail merge) .daemon (· = .workerClock (.due id since)) ∧
    Services (alternatingSettledTail merge) .daemon (· = .workerClock (.exhaust id)) ∧
    Services (alternatingSettledTail merge) .dispatch
      (fun event => ∃ owed, event = .workerDueSource (.commit id since owed)) := by
  refine ⟨?_, ?_, ?_⟩
  · apply absentService merge
    intro n label next chosen move
    subst label
    have noAttempt := noTailAttempt merge n id
    cases move
    cases ‹NativeWorker.Step _ _ _ _ _ _ _ _ _›
    cases noAttempt.symm.trans (by assumption)
  · apply absentService merge
    intro n label next chosen move
    subst label
    have noAttempt := noTailAttempt merge n id
    cases move
    cases ‹NativeWorker.Step _ _ _ _ _ _ _ _ _›
    cases noAttempt.symm.trans (by assumption)
  · apply absentService merge
    rintro n label next ⟨owed, rfl⟩ move
    have noAttempt := noTailAttempt merge n id
    cases move
    cases ‹WorkerDueSource.Step _ _ _ _ _ _ _›
    cases noAttempt.symm.trans (by assumption)

theorem alternatingRetirementServices (merge : OpaqueMerge.State) (id owed : Nat) :
    Services (alternatingSettledTail merge) .daemon (· = .retireOlder id) ∧
    Services (alternatingSettledTail merge) .daemon (· = .gap (.endObsolete id)) ∧
    Services (alternatingSettledTail merge) .daemon (· = .replaceSilent owed id) := by
  refine ⟨?_, ?_, ?_⟩
  · apply absentService merge
    intro n label next chosen move
    subst label
    have noAttempt := noTailAttempt merge n id
    cases move
    cases noAttempt.symm.trans (by assumption)
  · apply absentService merge
    intro n label next chosen move
    subst label
    have noAttempt := noTailAttempt merge n id
    cases move
    cases ‹GapControls.Step _ _ _ _ _›
    obtain ⟨_, _, _, actual, _⟩ := ‹(GapControls.Cursor.withFleet _ _).olderAttempt _ id›
    cases noAttempt.symm.trans actual
  · apply absentService merge
    intro n label next chosen move
    subst label
    have noAttempt := noTailAttempt merge n id
    cases move
    obtain ⟨_, actual⟩ := ‹(world _).currentArchitect _ id›
    cases noAttempt.symm.trans actual

theorem alternatingFinalizationServices (merge : OpaqueMerge.State) (key : NativeFinalization.DeliveryKey)
    (outcome : NativeFinalization.Result) (attempt sequence : Nat) :
    Services (alternatingSettledTail merge) .dispatch
      (fun event => ∃ owed, event = .duties (.finalized key outcome owed)) ∧
    Services (alternatingSettledTail merge) .dispatch (· = .finalization (.publish key outcome)) ∧
    Services (alternatingSettledTail merge) .dispatch
      (fun event => ∃ owed, event = .duties (.session attempt sequence owed)) := by
  refine ⟨?_, ?_, ?_⟩
  · apply absentService merge
    rintro n label next ⟨owed, rfl⟩ move
    have noneResult := congrArg (fun s : NativeFinalization.State => s.outcomes key)
      (alternatingCutFacts merge n).noTrain
    cases move
    · cases ‹NativeDuties.Step _ _ _ _ _ _ _ _›
      cases ‹NativeFinalization.Step _ _ _ _ _ _›
      cases noneResult.symm.trans (by assumption)
    · simp [RuleRunner.Rules.creditsWrongDelivery] at *
    · contradiction
  · apply absentService merge
    intro n label next chosen move
    subst label
    have noneRecord := congrArg (fun s : NativeFinalization.State => s.recorded key)
      (alternatingCutFacts merge n).noTrain
    cases move
    cases ‹NativeFinalization.StepWith _ _ _ _ _ _ _›
    cases noneRecord.symm.trans (by assumption)
  · apply absentService merge
    rintro n label next ⟨owed, rfl⟩ move
    have noFailure := congrArg (fun s : NativeDuties.State => s.failures attempt)
      (alternatingCutFacts merge n).nativeDuties
    cases move
    cases ‹NativeDuties.Step _ _ _ _ _ _ _ _›
    cases noFailure.symm.trans (by assumption)

private def pendingSentFleet (merge : OpaqueMerge.State) : TimedFleet.State :=
  let s := pendingReleased merge
  let w := world s
  { s.fleet with
    fleet := { s.fleet.fleet with engine := { s.fleet.fleet.engine with world := {
      w with daemon := { w.daemon with runtimeOutbox := put w.daemon.runtimeOutbox 3 (some root) } } } }
    sent := put s.fleet.sent 3 (some ()) }

/-- When both services are available in the same ordered gap, the original
runner sends the exact ticket that was pending during the release. -/
theorem pendingReleaseSendWithJointRecovery (merge : OpaqueMerge.State) :
    ∃ after, RuleRunner.Path Original (tracked (grantLaunchState merge 0) (baseCursor merge)) (pendingReleased merge) ∧
      PendingStart (pendingReleased merge) 3 pendingTicket ∧
      (pendingReleased merge).native.releasePending 3 = some (1, pendingTicket) ∧
      RuleRunner.Step Original (pendingReleased merge) .daemon (.gap (.fleet (.send 3))) after ∧
      (fleet (pendingReleased merge)).release = .ready 1 ∧ (fleet after).release = .ready 1 ∧
      (timed after).sent 3 = some () ∧ (world after).daemon.runtimeOutbox 3 = some root := by
  let s := pendingReleased merge
  let t := pendingSentFleet merge
  let row : Issue := { row := ⟨.in_progress, true, ⟨2, 0⟩⟩ }
  let attempt : Attempt := ⟨root, .architect, .pending⟩
  have core : TimedFleet.Step s.fleet .daemon (.send 3) t :=
    .send _ _ pendingTicket _ ⟨rfl, rfl, rfl⟩ (.engine _ _ _ _ (.engine _ _ _ _
      (.sendStart _ 3 attempt row rfl rfl rfl rfl) rfl) trivial ⟨1, rfl⟩)
  have guard : ((grantCursor merge).withFleet s.fleet).actGuard (.send 3) := by
    intro recorded found
    have exactAttempt : attempt = recorded := Option.some.inj found
    subst recorded
    refine ⟨⟨.in_progress, rfl⟩, ?_⟩
    rintro ⟨_, _, status, epoch, _, _, _, known, past⟩
    have same : 0 = epoch :=
      congrArg Prod.snd (Option.some.inj (show some (.in_progress, 0) = some (status, epoch) from known))
    subst epoch
    exact (Nat.not_lt_zero _) past
  have permits : Original.permitsNativeFleet s (.send 3) t := by
    refine ⟨trivial, trivial, ?_⟩
    intro recorded found
    have exactAttempt : attempt = recorded := Option.some.inj found
    subst recorded
    exact ⟨Or.inl ⟨row, rfl, rfl, Or.inl rfl⟩, RuleRunner.Rules.permitsEpochZero _ _ _ rfl⟩
  have capture : Original.permitsDrainFleet s (.send 3) t := by
    refine ⟨fun i x found => ⟨x, found, rfl, rfl⟩, ?_, ?_⟩
    · rintro i ⟨kind, id⟩ effect queued
      cases kind <;> try cases queued
      by_cases exactId : id = 3
      · subst id
        by_cases exactIssue : i = 0
        · subst i
          have sameEffect := Option.some.inj queued
          subst effect
          exact ⟨rfl, rfl, row, rfl, show OpaqueModeDrain.Process.running ≠ .crashed by decide,
            rfl, rfl, rfl, rfl⟩
        · cases stored : (s.native.drain.rows i).effects (.start, 3) with
          | none => simp [NativeDrain.captureQueue, stored] at queued
          | some stamp =>
            have storedAttempt : (NativeDrain.world s.fleet).daemon.attempts 3 = some attempt := rfl
            simp only [NativeDrain.captureQueue, storedAttempt, stored] at queued
            have impossible : attempt.key.issue ≠ i := Ne.symm exactIssue
            simp [impossible] at queued
      · simp [NativeDrain.captureQueue, exactId] at queued
    · rintro i ⟨kind, id⟩ commit
      cases kind <;> try cases commit
      have exactId : id = 3 := by
        by_cases same : id = 3
        · exact same
        · simp [NativeDrain.captureCommit, Ne.symm same] at commit
      subst id
      have exactIssue : i = 0 := by
        change decide (0 = i ∧ some root = some root) = true at commit
        simpa [eq_comm] using commit
      subst i
      refine ⟨?_, fun _ => rfl⟩
      intro effect found
      have sameEffect := Option.some.inj (show some ⟨3, .start, .a2, 0⟩ = some effect from found)
      subst effect
      exact ⟨row, rfl, Or.inl ⟨show OpaqueModeDrain.Process.running ≠ .crashed by decide,
        rfl, rfl, rfl, rfl⟩, rfl, rfl, rfl⟩
  exact ⟨_, pendingReleasePrefix merge, ⟨rfl, rfl, rfl, rfl⟩, rfl,
    trackedDaemon rfl rfl rfl rfl core guard permits capture, rfl, rfl, rfl, rfl⟩

private theorem trackingRaw {s t : RuleRunner.State} {p e} (move : RuleRunner.Step Original s p e t)
    (raw : (∃ ingress, e = .ingress ingress) ∨ (∃ id, e = .acceptReady id) ∨
      (∃ key owed, e = .openChoice key owed) ∨ ∃ duty reader, e = .dutyInput duty reader)
    (cursor : GapControls.Cursor) : RuleRunner.Step Original (tracked s cursor) p e (tracked t cursor) := by
  rcases raw with ⟨_, rfl⟩ | ⟨_, rfl⟩ | ⟨_, _, rfl⟩ | ⟨_, _, rfl⟩
  · cases move
    exact .ingress _ _ (by assumption)
  · cases move
    exact .acceptReady _ _ _ _ (by assumption) (by assumption) (by assumption) (by assumption)
      (by assumption) (by assumption) (by assumption) (by assumption)
  · cases move
    exact .openChoice _ _ _ _ _ (by assumption) (by assumption) (by assumption) (by assumption) (by assumption)
  · cases move
    exact .dutyInput _ (by assumption) (by assumption) (by assumption)

private def workerCursor (merge : OpaqueMerge.State) : GapControls.Cursor :=
  published (grantCursor merge) .dispatch

private def workerReadyGapBase (merge : OpaqueMerge.State) : RuleRunner.State :=
  tracked (Proofs.R12a.workerTapeState merge 13) (workerCursor merge)

private theorem workerTapeTracked (merge : OpaqueMerge.State) :
    RuleRunner.Path Original (tracked (grantLaunchState merge 0) (baseCursor merge)) (workerReadyGapBase merge) := by
  let c := grantCursor merge
  have caughtUp : RuleRunner.Step Original (atGrant merge) .daemon (.gap (.reconnect 3))
      (tracked (grantLaunchState merge 4) c) :=
    .gap (atGrant merge) rfl (.reconnect _ (Or.inr (show 1 < 3 by decide)))
      (RuleRunner.State.keepsModeAtOfKeepsMode (by intro _ impossible; cases impossible)) trivial trivial trivial
  have observed {f : TimedFleet.State} : (c.withFleet f).beforeNewAct root := by
    refine ⟨⟨.in_progress, rfl⟩, ?_⟩
    rintro ⟨_, _, status, epoch, _, _, _, known, past⟩
    have same : 0 = epoch :=
      congrArg Prod.snd (Option.some.inj (show some (.in_progress, 0) = some (status, epoch) from known))
    subst epoch
    exact (Nat.not_lt_zero _) past
  have starts := addTracking (grantLaunchStep merge 4 (by decide)) c rfl observed rfl
    (by intro _ impossible; cases impossible)
  have sends := addTracking (grantLaunchStep merge 5 (by decide)) c rfl
    (by
      intro actual known
      have same : (⟨root, .architect, .pending⟩ : Attempt) = actual := Option.some.inj known
      subst actual
      exact observed) rfl (by intro _ impossible; cases impossible)
  have ready := trackingRaw (Proofs.R12a.workerTapeStep merge 6 (by decide)).1 (Or.inl ⟨_, rfl⟩) c
  have connects := trackingRaw (Proofs.R12a.workerTapeStep merge 7 (by decide)).1 (Or.inr (Or.inl ⟨_, rfl⟩)) c
  have choice := trackingRaw (Proofs.R12a.workerTapeStep merge 8 (by decide)).1 (Or.inr (Or.inr (Or.inl ⟨_, _, rfl⟩))) c
  have reader := trackingRaw (Proofs.R12a.workerTapeStep merge 9 (by decide)).1 (Or.inr (Or.inr (Or.inr ⟨_, _, rfl⟩))) c
  have authored := addTracking (Proofs.R12a.workerTapeStep merge 10 (by decide)).1 c rfl trivial rfl
    (by intro _ impossible; cases impossible)
  have enqueued := addTracking (Proofs.R12a.workerTapeStep merge 11 (by decide)).1 c rfl trivial rfl
    (by intro _ impossible; cases impossible)
  have committed := addTracking (Proofs.R12a.workerTapeStep merge 12 (by decide)).1 c rfl trivial rfl
    (by intro _ impossible; cases impossible)
  have fromBoot : RuleRunner.Path Original (tracked (grantLaunchState merge 0) (baseCursor merge))
      (tracked (grantLaunchState merge 4) c) := .next (trackedGrantPrefix merge) caughtUp
  have pastStart : RuleRunner.Path Original (tracked (grantLaunchState merge 0) (baseCursor merge))
      (tracked (grantLaunchState merge 6) c) := .next (.next fromBoot starts) sends
  have pastFirstTurn : RuleRunner.Path Original (tracked (grantLaunchState merge 0) (baseCursor merge))
      (tracked (Proofs.R12a.workerTapeState merge 8) c) := .next (.next pastStart ready) connects
  have pastChoice : RuleRunner.Path Original (tracked (grantLaunchState merge 0) (baseCursor merge))
      (tracked (Proofs.R12a.workerTapeState merge 10) c) := .next (.next pastFirstTurn choice) reader
  exact .next (.next (.next pastChoice authored) enqueued) committed

private def workerPaused (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := workerReadyGapBase merge
  let f := { s.fleet with fleet := { s.fleet.fleet with release := .active 1 }, releaseActor := some (.operator 0) }
  trackedFleet s (workerCursor merge) (.beginRelease 1) f

private def workerGotEnd (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := workerPaused merge
  { s with native := s.native.recordReleaseEnd s.fleet.fleet.release 1 }

private def workerReleased (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := workerGotEnd merge
  let f := { s.fleet with fleet := { s.fleet.fleet with release := .ready 1 }, releaseActor := none }
  trackedFleet s (workerCursor merge) (.finishRelease 1) f

private theorem trackedWorkerReleasePrefix (merge : OpaqueMerge.State) :
    RuleRunner.Path Original (tracked (grantLaunchState merge 0) (baseCursor merge)) (workerReleased merge) := by
  let s := workerReadyGapBase merge
  let t := workerPaused merge
  have begins : TimedFleet.Step s.fleet .daemon (.beginRelease 1) t.fleet :=
    .beginRelease _ _ _ _ (Or.inr (Or.inl rfl)) (.releaseBegan _ 0 1 rfl (by decide))
  have on : RuleRunner.Step Original s .daemon (.gap (.fleet (.beginRelease 1))) t :=
    trackedDaemon rfl rfl rfl rfl begins trivial ⟨trivial, Or.inl ⟨rfl, Or.inl (by decide)⟩⟩
      (quietFleetDoesNotTouchDrain (Or.inr (Or.inl ⟨1, rfl⟩)) rfl)
  have offer : RuleRunner.Step Original t .daemon (.releaseEndInput 1) (workerGotEnd merge) :=
    .releaseEndInput _ _
  have concludes : TimedFleet.Step (workerGotEnd merge).fleet .daemon (.finishRelease 1) (workerReleased merge).fleet :=
    .finishRelease _ _ (.operator 0) _ rfl (.releaseFinished _ _ rfl)
  have off : RuleRunner.Step Original (workerGotEnd merge) .daemon (.gap (.fleet (.finishRelease 1))) (workerReleased merge) :=
    trackedDaemon rfl rfl rfl rfl concludes trivial ⟨trivial, rfl⟩
      (quietFleetDoesNotTouchDrain (Or.inr (Or.inr ⟨1, rfl⟩)) rfl)
  exact .next (.next (.next (workerTapeTracked merge) on) offer) off

private def workerOffline (merge : OpaqueMerge.State) : OfflineWindow where
  state := disconnected (workerReleased merge) (workerCursor merge)
  cursor := { workerCursor merge with connected := false }
  tracks := rfl
  down := rfl
  unattached := rfl
  configured := rfl
  quiet := rfl
  live := (show OpaqueModeDrain.Process.running ≠ .crashed by decide)
  active := rfl
  epoch := rfl
  others := fun _ _ => rfl

private theorem quietDrainRows (s : NativeDrain.State) (f t : TimedFleet.State) (e : TimedFleet.Event)
    (quiet : e = .tick ∨ (∃ n, e = .beginRelease n) ∨ ∃ n, e = .finishRelease n) :
    (s.afterFleet f e t).rows = s.rows := by
  funext i
  unfold NativeDrain.State.afterFleet
  have effects : (fun a => (NativeDrain.captureQueue s f t e i a).orElse fun _ => (s.rows i).effects a) =
      (s.rows i).effects := by
    funext a
    obtain ⟨kind, id⟩ := a
    rcases quiet with rfl | ⟨_, rfl⟩ | ⟨_, rfl⟩ <;> cases kind <;> rfl
  have receipts : (fun a => if NativeDrain.captureCommit f t e i a then
      ((s.rows i).effects a).map OpaqueModeDrain.Effect.epoch else (s.rows i).receipts a) = (s.rows i).receipts := by
    funext a
    obtain ⟨kind, id⟩ := a
    rcases quiet with rfl | ⟨_, rfl⟩ | ⟨_, rfl⟩ <;> cases kind <;> rfl
  change { (s.rows i) with
    effects := fun a => (NativeDrain.captureQueue s f t e i a).orElse fun _ => (s.rows i).effects a
    receipts := fun a => if NativeDrain.captureCommit f t e i a then
      ((s.rows i).effects a).map OpaqueModeDrain.Effect.epoch else (s.rows i).receipts a } = s.rows i
  rw [effects, receipts]

private theorem quietNativeRows (s : RuleRunner.State) (t : TimedFleet.State) (e : TimedFleet.Event)
    (quiet : e = .tick ∨ (∃ n, e = .beginRelease n) ∨ ∃ n, e = .finishRelease n) :
    (s.native.captureFleet s.fleet e t).drain.rows = s.native.drain.rows := by
  cases cfg : s.native.limits
  · simp [RuleRunner.NativeState.captureFleet, cfg]
  · simpa only [RuleRunner.NativeState.captureFleet, RuleRunner.NativeState.afterFleet, cfg,
      Option.isSome_some, ite_true] using
      quietDrainRows s.native.drain s.fleet t e quiet

private theorem phaseRows (w : OfflineWindow) (phase : Nat) :
    (phaseState w phase).native.drain.rows = w.state.native.drain.rows := by
  have onlineRows : (onlineState w).native.drain.rows = w.state.native.drain.rows := by
    change ((crashState w).native.captureGap _ (.reconnect (downCursor w).published) _).drain.rows = _
    cases cfg : (crashState w).native.limits <;>
      simp [RuleRunner.NativeState.captureGap, RuleRunner.NativeState.afterFleet, cfg] <;> rfl
  have tickRows : (tickState w).native.drain.rows = w.state.native.drain.rows :=
    (quietNativeRows (onlineState w) _ .tick (Or.inl rfl)).trans onlineRows
  rcases phase with _ | _ | _ | _ | rest
  · rfl
  · rfl
  · exact onlineRows
  · exact tickRows
  · change ((tickState w).native.captureGap _ .disconnect _).drain.rows = _
    cases cfg : (tickState w).native.limits <;>
      simpa [RuleRunner.NativeState.captureGap, RuleRunner.NativeState.afterFleet, cfg] using tickRows

private theorem workerReleaseRows (merge : OpaqueMerge.State) :
    (workerReleased merge).native.drain.rows = (Proofs.R12a.workerTapeState merge 13).native.drain.rows := by
  have drains := quietNativeRows (workerReadyGapBase merge) (workerPaused merge).fleet (.beginRelease 1)
    (Or.inr (Or.inl ⟨1, rfl⟩))
  have finishes := quietNativeRows (workerGotEnd merge) (workerReleased merge).fleet (.finishRelease 1)
    (Or.inr (Or.inr ⟨1, rfl⟩))
  exact finishes.trans drains

private theorem workerReleaseCurrentAuthority (merge : OpaqueMerge.State) :
    RuleRunner.currentWorkerAuthorization (workerReleased merge).native.drain (workerReleased merge).fleet root 4 := by
  have worldFrame : NativeDrain.world (workerReleased merge).fleet =
      NativeDrain.world (Proofs.R12a.workerTapeState merge 13).fleet := rfl
  unfold RuleRunner.currentWorkerAuthorization
  rw [worldFrame, workerReleaseRows]
  exact Proofs.R12a.workerTapeNativeAuthorization merge

private theorem workerReleaseRoot (merge : OpaqueMerge.State) :
    (world (workerReleased merge)).dispatch.issues 0 = some { row := ⟨.in_progress, true, ⟨2, 0⟩⟩ } := rfl

private theorem workerReleaseSlot (merge : OpaqueMerge.State) : (fleet (workerReleased merge)).hasAdmittedSlot root :=
  ⟨⟨3, root, ⟨1, 0⟩, .needsGrant⟩, List.mem_cons_self .., rfl, Or.inr ⟨⟨0, 2⟩, rfl⟩⟩

private theorem releasedWorkerOwed (merge : OpaqueMerge.State) : WorkerOwed (workerReleased merge) root 4 := by
  let row : Issue := { row := ⟨.in_progress, true, ⟨2, 0⟩⟩ }
  have found := workerReleaseRoot merge
  exact ⟨⟨row, found, rfl, Or.inl rfl⟩, workerReleaseSlot merge, rfl,
    ⟨row, found, rfl, rfl, rfl, rfl⟩, workerReleaseCurrentAuthority merge⟩

private theorem workerOfflineRows (merge : OpaqueMerge.State) :
    (workerOffline merge).state.native.drain.rows = (workerReleased merge).native.drain.rows := rfl

private theorem workerOwedAcrossPhase (merge : OpaqueMerge.State) (phase : Nat) :
    WorkerOwed (phaseState (workerOffline merge) phase) root 4 ∧
      (fleet (phaseState (workerOffline merge) phase)).release = .ready 1 := by
  let w := workerOffline merge
  let s := phaseState w phase
  have keepFleet : fleet s = fleet (workerReleased merge) := phaseKeepsFleet w phase
  have keepRows : s.native.drain.rows = (workerReleased merge).native.drain.rows :=
    (phaseRows w phase).trans (workerOfflineRows merge)
  have keepWorld : NativeDrain.world s.fleet = NativeDrain.world (workerReleased merge).fleet :=
    congrArg (fun f : Fleet.State => f.engine.world) keepFleet
  have authority : RuleRunner.currentWorkerAuthorization s.native.drain s.fleet root 4 := by
    unfold RuleRunner.currentWorkerAuthorization
    rw [keepWorld, keepRows]
    exact workerReleaseCurrentAuthority merge
  have mode := phaseMode w phase
  obtain ⟨current, admitted, noAttempt, ⟨row, found, same, stepless, _, epoch⟩, _⟩ := releasedWorkerOwed merge
  have afterFound : (world s).dispatch.issues 0 = some row :=
    (congrArg (fun world => world.dispatch.issues 0) keepWorld).trans found
  have epochZero : row.modeEpoch = 0 := epoch.symm
  exact ⟨⟨(congrArg (fun f => ({ (workerReleased merge).fleet with fleet := f } : TimedFleet.State).current root)
      keepFleet).mpr current, (congrArg (fun f : Fleet.State => f.hasAdmittedSlot root) keepFleet).mpr admitted,
    (congrArg (fun w => w.daemon.attempts 4) keepWorld).trans noAttempt,
    ⟨row, afterFound, same, stepless, mode.1, mode.2.trans epochZero.symm⟩, authority⟩,
    (congrArg Fleet.State.release keepFleet).trans rfl⟩

private theorem phaseLimitsConfigured (w : OfflineWindow) (phase : Nat) :
    ∃ limits, (phaseState w phase).native.limits = some limits := by
  have cfg : (phaseState w phase).native.limits.isSome = true := by
    rcases phase with _ | _ | _ | _ | rest
    · exact w.configured
    · exact w.configured
    · change (onlineState w).native.limits.isSome = true
      rw [onlineLimits]
      exact w.configured
    · change (onlineState w).native.limits.isSome = true
      rw [onlineLimits]
      exact w.configured
    · exact (nextOffline w).configured
  cases eq : (phaseState w phase).native.limits with
  | none => rw [eq] at cfg; cases cfg
  | some limits => exact ⟨limits, rfl⟩

private theorem workerDisconnected (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (workerReleased merge) .daemon (.gap .disconnect) (workerOffline merge).state :=
  disconnectEdge (s := workerReleased merge) (c := workerCursor merge) rfl rfl rfl

private theorem workerPhaseRejectsLaunch (w : OfflineWindow) (phase : Nat) (key : EscalationKey)
    (id : SessionId) (rootIssue : key.issue = 0) (t : RuleRunner.State) :
    ¬ RuleRunner.Step Original (phaseState w phase) .daemon (.gap (.fleet (.worker key id))) t := by
  intro action
  obtain ⟨cursor, tracks⟩ := phaseGap w phase
  obtain ⟨limits, cfg⟩ := phaseLimitsConfigured w phase
  obtain ⟨online, live⟩ := trackedWorkerUsesJointWindow tracks cfg action
  rw [rootIssue] at live
  refine phaseNoOverlap w phase ⟨?_, live⟩
  intro observed present
  have same := Option.some.inj (tracks.symm.trans present)
  subst observed
  exact online

/-- Both separate recoveries can run in an ordered release gap while the
same committed, current-mode worker is owed and cannot get an intent. -/
theorem owedWorkerReleaseNeedsJointRecovery (merge : OpaqueMerge.State) :
    let w := workerOffline merge
    RuleRunner.Path Original (tracked (grantLaunchState merge 0) (baseCursor merge)) w.state ∧
    (∀ phase, WorkerOwed (phaseState w phase) root 4 ∧ (fleet (phaseState w phase)).release = .ready 1) ∧
    ∀ phase t, ¬ RuleRunner.Step Original (phaseState w phase) .daemon (.gap (.fleet (.worker root 4))) t := by
  exact ⟨.next (trackedWorkerReleasePrefix merge) (workerDisconnected merge), workerOwedAcrossPhase merge,
    fun phase t => workerPhaseRejectsLaunch (workerOffline merge) phase root 4 rfl t⟩

private theorem workerReleasedOnline (merge : OpaqueMerge.State) :
    ∀ cursor, (workerReleased merge).gap = some cursor →
      cursor.connected = true ∧ (cursor.withFleet (workerReleased merge).fleet).beforeNewAct root := by
  intro cursor trackedCursor
  have same := Option.some.inj (show some (workerCursor merge) = some cursor from trackedCursor)
  subst cursor
  refine ⟨rfl, ⟨.in_progress, rfl⟩, ?_⟩
  rintro ⟨_, _, status, epoch, _, _, _, known, past⟩
  have epochZero : 0 = epoch :=
    congrArg Prod.snd (Option.some.inj (show some (.in_progress, 0) = some (status, epoch) from known))
  subst epoch
  exact (Nat.not_lt_zero _) past

/-- In the matching original run, when the two services overlap, the
configured and committed worker receives its own pending ticket in that gap. -/
theorem owedWorkerReleaseWithJointRecovery (merge : OpaqueMerge.State) :
    ∃ event after ticket,
      RuleRunner.Path Original (tracked (grantLaunchState merge 0) (baseCursor merge)) (workerReleased merge) ∧
      timedEvent event = some (.worker root 4) ∧
      RuleRunner.Step Original (workerReleased merge) .daemon event after ∧
      ticket.key = root ∧ ticket.role = .worker ∧ PendingStart after 4 ticket ∧
      (fleet after).release = .ready 1 := by
  let s := workerReleased merge
  have authored := owedWorkerCanAuthor s root 4 (releasedWorkerOwed merge) ⟨1, rfl⟩
    (List.mem_cons_self ..) rfl rfl rfl rfl (by intro i absent; cases absent)
    (RuleRunner.Rules.permitsEpochZero _ _ _ rfl) (workerReleasedOnline merge)
    (show OpaqueModeDrain.Process.running ≠ .crashed by decide) rfl
  obtain ⟨event, after, seen, step, _, pending, release⟩ := authored
  exact ⟨event, after, _, trackedWorkerReleasePrefix merge, seen, step, rfl, rfl, pending, release⟩

#print axioms owedWorkerReleaseWithJointRecovery
#print axioms owedWorkerReleaseNeedsJointRecovery
#print axioms pendingReleaseSendWithJointRecovery
#print axioms alternatingWorkerServices
#print axioms alternatingRetirementServices
#print axioms alternatingFinalizationServices
#print axioms alternatingRequestService
#print axioms alternatingQueueService
#print axioms alternatingSavedReadyServices
#print axioms alternatingDrainCancellationServices
#print axioms alternatingChoiceService
#print axioms pendingReleaseSendNeedsJointRecovery
#print axioms alternatingScopedServices
#print axioms alternatingReleaseOperator
#print axioms alternatingArchitectService
#print axioms alternatingCutFacts
#print axioms alternatingSenderServices
#print axioms alternatingDutyServices
private def transferStartAddr : NativeDrain.Addr := (.start, 3)
private def transferStartEffect : OpaqueModeDrain.Effect := ⟨3, .start, .a2, 0⟩
private def transferStartRow : Issue := { row := ⟨.in_progress, true, ⟨2, 0⟩⟩ }

private noncomputable def protectedFenced (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := pendingReleased merge
  let f := NativeDrain.reflect s.fleet 0 transferStartRow .a2 1
  { s with
    fleet := f
    native := { s.native with
      drain := s.native.drain.setControl 0 { phase := .draining .a2 .a1, epoch := 1 }
      dutyDrain := Original.afterNativeDutyDrain s 0 f (.fence 0 .a1) }
    gap := s.gap.map (fun cursor => published cursor .dispatch) }

private theorem protectedFenceEdge (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (pendingReleased merge) .dispatch (.drain (.fence 0 .a1)) (protectedFenced merge) :=
  .drain _ rfl (.fence _ _ 0 transferStartRow .a2 .a1 rfl (by intro no; cases no) rfl rfl rfl (by decide))
    (by intro _ no; cases no) (Or.inr (Or.inr (by intro no; cases no)))

private theorem protectedStartOpen (merge : OpaqueMerge.State) :
    NativeDrain.Uncommitted (protectedFenced merge).native.drain 0 transferStartAddr transferStartEffect :=
  ⟨⟨rfl, rfl, rfl, by decide⟩, rfl⟩

private noncomputable def protectedAuthorized (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := protectedFenced merge
  let row := s.native.drain.rows 0
  { s with
    native := { s.native with drain := s.native.drain.setRows 0 {
      row with startCancellation := put row.startCancellation 3 (some 1) } }
    gap := s.gap.map (fun cursor => published cursor .dispatch) }

private noncomputable def protectedCancelled (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := protectedAuthorized merge
  { s with
    fleet := NativeDrain.retireStart s.fleet 3 pendingTicket
    native := { s.native with drain := s.native.drain.setRows 0 ((s.native.drain.rows 0).dispose transferStartAddr .cancelled) }
    gap := s.gap.map (fun cursor => published cursor .daemon) }

/-- The same protected ticket can take the lawful, two-owner cancellation
route. Only the daemon's application records the obsolete attempt result. -/
theorem protectedStartCancellationStillSettles (merge : OpaqueMerge.State) :
    RuleRunner.Path Original (tracked (grantLaunchState merge 0) (baseCursor merge)) (protectedFenced merge) ∧
    PendingStart (protectedFenced merge) 3 pendingTicket ∧
    (protectedFenced merge).native.releasePending 3 = some (1, pendingTicket) ∧
    RuleRunner.Step Original (protectedFenced merge) .dispatch (.drain (.authorizeStartCancellation 0 3))
      (protectedAuthorized merge) ∧
    RuleRunner.Step Original (protectedAuthorized merge) .daemon (.drain (.cancelStart 0 3))
      (protectedCancelled merge) ∧
    (timed (protectedAuthorized merge)).results 3 = none ∧
    (timed (protectedCancelled merge)).results 3 = some (.obsolete 0) ∧
    (world (protectedCancelled merge)).daemon.attempts 3 = some ⟨root, .architect, .ended⟩ := by
  have before := protectedStartOpen merge
  have after : NativeDrain.Uncommitted (protectedAuthorized merge).native.drain 0 transferStartAddr transferStartEffect := before
  have authorize : RuleRunner.Step Original (protectedFenced merge) .dispatch (.drain (.authorizeStartCancellation 0 3))
      (protectedAuthorized merge) :=
    .drain _ rfl (.authorizeStartCancellation _ _ 0 3 transferStartEffect pendingTicket
      ⟨(by intro no; cases no), .a2, .a1, rfl⟩ before ⟨rfl, rfl, rfl⟩ rfl rfl rfl)
      (by intro _ no; cases no) (Or.inr (Or.inl rfl))
  have applyCancel : RuleRunner.Step Original (protectedAuthorized merge) .daemon (.drain (.cancelStart 0 3))
      (protectedCancelled merge) :=
    .drain _ rfl (.cancelStart _ _ 0 3 transferStartEffect pendingTicket
      ⟨(by intro no; cases no), .a2, .a1, rfl⟩ after rfl ⟨rfl, rfl, rfl⟩ rfl rfl)
      (by intro _ no; cases no) (Or.inr (Or.inl rfl))
  exact ⟨.next (pendingReleasePrefix merge) (protectedFenceEdge merge), ⟨rfl, rfl, rfl, rfl⟩, rfl,
    authorize, applyCancel, rfl, rfl, rfl⟩

#print axioms protectedStartCancellationStillSettles

/-- The same fence and live start stamp from the cancellation control
reject generic transfer of the precise protected attempt. -/
theorem protectedStartRejectsTransfer (merge : OpaqueMerge.State) (after : RuleRunner.State) :
    ¬ RuleRunner.Step Original (protectedFenced merge) .dispatch (.drain (.transfer 0 (.start, 3) 4)) after := by
  intro move
  exact NativeDrain.Step.transferRejectsPendingStart (ticket := pendingTicket) ⟨rfl, rfl, rfl⟩ rfl move.drainEffect

#print axioms protectedStartRejectsTransfer

private def backoffSent (merge : OpaqueMerge.State) :=
  tracked (grantLaunchState merge 6) (grantCursor merge)

private def backoffPaused (merge : OpaqueMerge.State) :=
  let s := backoffSent merge
  let t := { s.fleet with fleet := { s.fleet.fleet with release := .active 1 }, releaseActor := some (.operator 0) }
  trackedFleet s (grantCursor merge) (.beginRelease 1) t

private def backoffTicked (merge : OpaqueMerge.State) :=
  tickedState (backoffPaused merge) (grantCursor merge)

private def backoffFailed (merge : OpaqueMerge.State) :=
  let s := backoffTicked merge
  let t := { s.fleet with
    fleet := s.fleet.afterFailure 3 pendingTicket .firstTurnTimedOut
    results := put s.fleet.results 3 (some (.timedOut s.fleet.now)) }
  trackedFleet s (grantCursor merge) (.timeout 3) t

private def backoffEndInput (merge : OpaqueMerge.State) :=
  let s := backoffFailed merge
  { s with native := s.native.recordReleaseEnd s.fleet.fleet.release 1 }

private def backoffReleased (merge : OpaqueMerge.State) :=
  let s := backoffEndInput merge
  let t := { s.fleet with fleet := { s.fleet.fleet with release := .ready 1 }, releaseActor := none }
  trackedFleet s (grantCursor merge) (.finishRelease 1) t

private theorem backoffSendEdge (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (pendingBeforePause merge) .daemon (.gap (.fleet (.send 3))) (backoffSent merge) := by
  have view : ((grantCursor merge).withFleet (grantLaunchState merge 5).fleet).beforeNewAct root := by
    refine ⟨⟨.in_progress, rfl⟩, ?_⟩
    rintro ⟨_, _, status, epoch, _, _, _, known, past⟩
    have same : 0 = epoch := congrArg Prod.snd (Option.some.inj
      (show some (.in_progress, 0) = some (status, epoch) from known))
    subst epoch
    exact (Nat.not_lt_zero _) past
  have guard : ((grantCursor merge).withFleet (grantLaunchState merge 5).fleet).actGuard (.send 3) := by
    intro attempt found
    have exactAttempt : (⟨root, .architect, .pending⟩ : Attempt) = attempt := Option.some.inj found
    subst attempt
    exact view
  exact addTracking (grantLaunchStep merge 5 (by decide)) (grantCursor merge) rfl guard rfl (by intro _ no; cases no)

private theorem backoffPauseEdge (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (backoffSent merge) .daemon (.gap (.fleet (.beginRelease 1))) (backoffPaused merge) := by
  have begins : TimedFleet.Step (backoffSent merge).fleet .daemon (.beginRelease 1) (backoffPaused merge).fleet :=
    .beginRelease _ _ _ _ (Or.inr (Or.inl rfl)) (.releaseBegan _ 0 1 rfl (by decide))
  exact trackedDaemon rfl rfl rfl rfl begins trivial ⟨trivial, Or.inl ⟨rfl, Or.inl (by decide)⟩⟩
    (quietFleetDoesNotTouchDrain (Or.inr (Or.inl ⟨1, rfl⟩)) rfl)

private theorem backoffTimeoutEdge (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (backoffTicked merge) .daemon (.gap (.fleet (.timeout 3))) (backoffFailed merge) := by
  let s := backoffTicked merge
  let t := (backoffFailed merge).fleet
  have timeout : TimedFleet.Step s.fleet .daemon (.timeout 3) t :=
    .timeout _ _ pendingTicket ⟨rfl, rfl, rfl⟩ (Nat.le_refl 1)
  have permits : Original.permitsNativeFleet s (.timeout 3) t :=
    ⟨trivial, rfl, RuleRunner.State.noProtectedReady rfl⟩
  have drain : Original.permitsDrainFleet s (.timeout 3) t := by
    refine ⟨fun _ row found => ⟨row, found, rfl, rfl⟩, ?_, ?_⟩
    · rintro _ ⟨kind, _⟩ _ authored
      cases kind <;> cases authored
    · rintro _ ⟨kind, _⟩ consumed
      cases kind <;> cases consumed
  exact trackedDaemon rfl rfl rfl rfl timeout trivial permits drain

private theorem backoffFinishEdge (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (backoffEndInput merge) .daemon (.gap (.fleet (.finishRelease 1))) (backoffReleased merge) := by
  have finishes : TimedFleet.Step (backoffEndInput merge).fleet .daemon (.finishRelease 1) (backoffReleased merge).fleet :=
    .finishRelease _ _ (.operator 0) _ rfl (.releaseFinished _ _ rfl)
  exact trackedDaemon rfl rfl rfl rfl finishes trivial ⟨trivial, rfl⟩
    (quietFleetDoesNotTouchDrain (Or.inr (Or.inr ⟨1, rfl⟩)) rfl)

/-- Real pre-send, timeout, and release completion can leave an admitted
architect in backoff at reopening. The due sample does not occur at the
release end itself. This is a finite control, not a fair continuation. -/
theorem releaseCanOpenBeforeActualBackoffIsDue (merge : OpaqueMerge.State) :
    ∃ before after, RuleRunner.Path Original (tracked (grantLaunchState merge 0) (baseCursor merge)) before ∧
      RuleRunner.Step Original before .daemon (.gap (.fleet (.finishRelease 1))) after ∧
      (fleet after).release = .ready 1 ∧ ArchitectOwed after root ∧
      (timed after).now < ((fleet after).engine.retries root |>.getD {}).nextAt := by
  have tick : RuleRunner.Step Original (backoffPaused merge) .daemon (.gap (.fleet .tick)) (backoffTicked merge) :=
    tickEdge rfl rfl rfl rfl rfl
  have endInput : RuleRunner.Step Original (backoffFailed merge) .daemon (.releaseEndInput 1) (backoffEndInput merge) :=
    .releaseEndInput _ _
  have begin : RuleRunner.Path Original (tracked (grantLaunchState merge 0) (baseCursor merge)) (backoffSent merge) :=
    .next (pendingIntentPrefix merge) (backoffSendEdge merge)
  have paused : RuleRunner.Path Original (tracked (grantLaunchState merge 0) (baseCursor merge)) (backoffPaused merge) :=
    .next begin (backoffPauseEdge merge)
  have failed : RuleRunner.Path Original (tracked (grantLaunchState merge 0) (baseCursor merge)) (backoffFailed merge) :=
    .next (.next paused tick) (backoffTimeoutEdge merge)
  let row : Issue := { row := ⟨.in_progress, true, ⟨2, 0⟩⟩ }
  refine ⟨_, _, .next failed endInput, backoffFinishEdge merge, rfl, ?_, by change 1 < 2; decide⟩
  refine ⟨?_, ?_, ⟨row, rfl, rfl, rfl, rfl, rfl⟩⟩
  · refine ⟨row, ⟨3, root, ⟨1, 0⟩, .needsGrant⟩, List.mem_cons_self .., rfl, rfl, rfl, Or.inl rfl,
      ?_, Or.inr ⟨⟨0, 2⟩, rfl⟩⟩
    rintro ⟨_, _, missing, _⟩
    cases missing
  · rintro ⟨id, attempt, stored, _, _, phase⟩
    change put (put (fun _ : SessionId => (none : Option Attempt)) 3 (some ⟨root, .architect, .pending⟩))
      3 (some ⟨root, .architect, .ended⟩) id = some attempt at stored
    by_cases same : id = 3
    · subst id
      have exactAttempt : (⟨root, .architect, .ended⟩ : Attempt) = attempt := Option.some.inj (by simpa [put] using stored)
      subst attempt
      rcases phase with running | pending <;> contradiction
    · simp [put, same] at stored

#print axioms releaseCanOpenBeforeActualBackoffIsDue

private def backoffOffline (merge : OpaqueMerge.State) : OfflineWindow where
  state := disconnected (backoffReleased merge) (grantCursor merge)
  cursor := { grantCursor merge with connected := false }
  tracks := rfl
  down := rfl
  unattached := rfl
  configured := rfl
  quiet := rfl
  live := by change OpaqueModeDrain.Process.running ≠ .crashed; decide
  active := rfl
  epoch := rfl
  others := fun _ _ => rfl

private def backoffWindows (merge : OpaqueMerge.State) : Nat → OfflineWindow
  | 0 => backoffOffline merge
  | n+1 => nextOffline (backoffWindows merge n)

def backoffTail (merge : OpaqueMerge.State) : Runner Original where
  state n := phaseState (backoffWindows merge (n / 5)) (n % 5)
  owner n := phaseOwner (n % 5)
  event n := phaseEvent (backoffWindows merge (n / 5)) (n % 5)
  sender _ := grantRead
  senderEvent _ := none
  valid n := by
    simp only [Nat.not_lt_zero, ite_false]
    change ComposedStep Original (phaseState (backoffWindows merge (n / 5)) (n % 5)) grantRead
      (phaseOwner (n % 5)) (phaseEvent (backoffWindows merge (n / 5)) (n % 5)) none
      (phaseState (backoffWindows merge ((n+1) / 5)) ((n+1) % 5)) grantRead
    have step := phaseValid (backoffWindows merge (n / 5)) (n % 5) (Nat.mod_lt _ (by decide))
    dsimp only at step
    by_cases boundary : n % 5 + 1 = 5
    · have div : (n+1) / 5 = n / 5 + 1 := by omega
      have rem : (n+1) % 5 = 0 := by omega
      rw [div, rem]
      exact ⟨by simpa [boundary, phaseState, backoffWindows] using step.1, rfl, step.2.2⟩
    · have div : (n+1) / 5 = n / 5 := by omega
      have rem : (n+1) % 5 = n % 5 + 1 := by omega
      rw [div, rem]
      exact ⟨by simpa [boundary] using step.1, rfl, step.2.2⟩

private def backoffPrefixState (merge : OpaqueMerge.State) (n : Nat) : RuleRunner.State :=
  match n with
  | 0 | 1 | 2 | 3 | 4 | 5 | 6 | 7 => prefixState merge n
  | 8 => tracked (grantLaunchState merge 4) (grantCursor merge)
  | 9 => pendingBeforePause merge
  | 10 => backoffSent merge
  | 11 => backoffPaused merge
  | 12 => backoffTicked merge
  | 13 => backoffFailed merge
  | 14 => backoffEndInput merge
  | 15 => backoffReleased merge
  | _ => (backoffOffline merge).state

private def backoffPrefixEvent (n : Nat) : RuleRunner.Event :=
  match n with
  | 0 | 1 | 2 | 3 | 4 | 5 | 6 => prefixEvent n
  | 7 => .gap (.reconnect 3)
  | 8 => .gap (.fleet (.start root 3))
  | 9 => .gap (.fleet (.send 3))
  | 10 => .gap (.fleet (.beginRelease 1))
  | 11 => .gap (.fleet .tick)
  | 12 => .gap (.fleet (.timeout 3))
  | 13 => .releaseEndInput 1
  | 14 => .gap (.fleet (.finishRelease 1))
  | _ => .gap .disconnect

private theorem backoffCatchUp (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (atGrant merge) .daemon (.gap (.reconnect 3))
      (tracked (grantLaunchState merge 4) (grantCursor merge)) :=
  .gap (atGrant merge) rfl (.reconnect _ (Or.inr (show 1 < 3 by decide)))
    (RuleRunner.State.keepsModeAtOfKeepsMode (by intro _ impossible; cases impossible)) trivial trivial trivial

private theorem backoffAuthor (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (tracked (grantLaunchState merge 4) (grantCursor merge)) .daemon
      (.gap (.fleet (.start root 3))) (pendingBeforePause merge) := by
  have readCurrent : ((grantCursor merge).withFleet (atGrant merge).fleet).actGuard (.start root 3) := by
    refine ⟨⟨.in_progress, rfl⟩, ?_⟩
    rintro ⟨_, _, status, epoch, _, _, _, known, past⟩
    have same : 0 = epoch :=
      congrArg Prod.snd (Option.some.inj (show some (.in_progress, 0) = some (status, epoch) from known))
    subst epoch
    exact (Nat.not_lt_zero _) past
  exact addTracking (grantLaunchStep merge 4 (by decide)) (grantCursor merge) rfl
    readCurrent rfl (by intro _ observed; cases observed)

def backoffPrefix (merge : OpaqueMerge.State) : FairContinuation.Prefix Original 16 where
  state := backoffPrefixState merge
  sender := prefixSender
  owner n := (alternatingPrefix merge).owner n
  event := backoffPrefixEvent
  senderEvent := prefixSenderEvent
  valid n within := by
    rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | rest
    · exact (alternatingPrefix merge).valid 0 (by decide)
    · exact (alternatingPrefix merge).valid 1 (by decide)
    · exact (alternatingPrefix merge).valid 2 (by decide)
    · exact (alternatingPrefix merge).valid 3 (by decide)
    · exact (alternatingPrefix merge).valid 4 (by decide)
    · exact (alternatingPrefix merge).valid 5 (by decide)
    · exact (alternatingPrefix merge).valid 6 (by decide)
    · exact ⟨backoffCatchUp merge, rfl, quietAllows rfl⟩
    · exact ⟨backoffAuthor merge, rfl, quietAllows rfl⟩
    · exact ⟨backoffSendEdge merge, rfl, quietAllows rfl⟩
    · exact ⟨backoffPauseEdge merge, rfl, quietAllows rfl⟩
    · exact ⟨tickEdge rfl rfl rfl rfl rfl, rfl, quietAllows rfl⟩
    · exact ⟨backoffTimeoutEdge merge, rfl, quietAllows rfl⟩
    · exact ⟨.releaseEndInput _ _, rfl, quietAllows rfl⟩
    · exact ⟨backoffFinishEdge merge, rfl, quietAllows rfl⟩
    · exact ⟨disconnectEdge rfl rfl rfl, rfl, quietAllows rfl⟩
    · omega

def delayedBackoffAlternation (merge : OpaqueMerge.State) : Runner Original :=
  (backoffPrefix merge).join (backoffTail merge) rfl rfl rfl

theorem backoffTailFleet (merge : OpaqueMerge.State) (n : Nat) :
    fleet ((backoffTail merge).state n) = fleet (backoffReleased merge) := by
  have window (k : Nat) : fleet (backoffWindows merge k).state = fleet (backoffReleased merge) := by
    induction k with
    | zero => rfl
    | succ k ih => exact ih
  exact (phaseKeepsFleet (backoffWindows merge (n/5)) (n%5)).trans (window _)

/-- This real run is already in backoff when release reopens. Its suffix
preserves the issue and release while reconnect and recovery never overlap.
Service fairness is checked separately from these transition facts. -/
theorem delayedBackoffAlternationCore (merge : OpaqueMerge.State) :
    let r := delayedBackoffAlternation merge
    Seen r 14 (.finishRelease 1) ∧
    (fleet (r.state 15)).release = .ready 1 ∧ ArchitectOwed (r.state 15) root ∧
    (timed (r.state 15)).now < ((fleet (r.state 15)).engine.retries root |>.getD {}).nextAt ∧
    (∀ n ≥ 16, ¬ jointlyUp (r.state n) ∧
      (fleet (r.state n)).release = .ready 1 ∧ (world (r.state n)) = world (r.state 15)) := by
  let r := delayedBackoffAlternation merge
  refine ⟨rfl, rfl, ?_, by change 1 < 2; decide, ?_⟩
  · let row : Issue := { row := ⟨.in_progress, true, ⟨2, 0⟩⟩ }
    change ArchitectOwed (backoffReleased merge) root
    refine ⟨?_, ?_, ⟨row, rfl, rfl, rfl, rfl, rfl⟩⟩
    · refine ⟨row, ⟨3, root, ⟨1, 0⟩, .needsGrant⟩, List.mem_cons_self .., rfl, rfl, rfl, Or.inl rfl,
        ?_, Or.inr ⟨⟨0, 2⟩, rfl⟩⟩
      rintro ⟨_, _, missing, _⟩
      cases missing
    · rintro ⟨id, attempt, stored, _, _, phase⟩
      change put (put (fun _ : SessionId => (none : Option Attempt)) 3 (some ⟨root, .architect, .pending⟩))
        3 (some ⟨root, .architect, .ended⟩) id = some attempt at stored
      by_cases same : id = 3
      · subst id
        have exactAttempt : (⟨root, .architect, .ended⟩ : Attempt) = attempt := Option.some.inj (by simpa [put] using stored)
        subst attempt
        rcases phase with running | pending <;> contradiction
      · simp [put, same] at stored
  · intro n later
    obtain ⟨k, rfl⟩ : ∃ k, n = 16+k := ⟨n-16, by omega⟩
    have cut : r.state (16+k) = (backoffTail merge).state k :=
      (backoffPrefix merge).joinStateAtTail (backoffTail merge) rfl rfl rfl k
    rw [cut]
    have same := backoffTailFleet merge k
    exact ⟨phaseNoOverlap _ _, (congrArg Fleet.State.release same).trans rfl,
      (congrArg (fun f : Fleet.State => f.engine.world) same).trans rfl⟩

private theorem delayedBackoffHasNoSend (merge : OpaqueMerge.State) (n id : Nat) (late : 16 ≤ n) :
    ¬ Seen (delayedBackoffAlternation merge) n (.send id) := by
  intro seen
  obtain ⟨k, rfl⟩ : ∃ k, n = 16+k := ⟨n-16, by omega⟩
  change timedEvent ((delayedBackoffAlternation merge).event (16+k)) = some (.send id) at seen
  have label : (delayedBackoffAlternation merge).event (16+k) = (backoffTail merge).event k :=
    (backoffPrefix merge).joinEventAtTail (backoffTail merge) rfl rfl rfl k
  rw [label] at seen
  change timedEvent (phaseEvent _ (k%5)) = some (.send id) at seen
  generalize k%5 = phase at seen
  rcases phase with _ | _ | _ | _ | tail <;> cases seen

private def delayedClear (r : Runner Original) (n : Nat) : Prop :=
  (IssueReplaced r n root ∨
    ∃ x y, (world (r.state 15)).dispatch.issues root.issue = some x ∧
      (world (r.state n)).dispatch.issues root.issue = some y ∧ x.modeEpoch ≠ y.modeEpoch) ∨
  (world (r.state n)).openPersonWait root

private theorem delayedBackoffNeverClears (merge : OpaqueMerge.State) (n : Nat) (late : 15 ≤ n) :
    ¬ delayedClear (delayedBackoffAlternation merge) n := by
  let r := delayedBackoffAlternation merge
  have stable : world (r.state n) = world (r.state 15) := by
    by_cases begins : n = 15
    · subst n; rfl
    · exact ((delayedBackoffAlternationCore merge).2.2.2.2 n (by omega)).2.2
  let row : Issue := { row := ⟨.in_progress, true, ⟨2, 0⟩⟩ }
  have known : (world (r.state 15)).dispatch.issues root.issue = some row := rfl
  intro cleared
  rcases cleared with (⟨x, found, replaced⟩ | ⟨x, y, start, found, changed⟩) | ⟨id, ask, intent, _⟩
  · rw [stable, known] at found
    have eq := Option.some.inj found
    subst x
    rcases replaced with closed | ⟨_, stopped, _⟩ | different
    · cases closed
    · cases stopped
    · exact different rfl
  · rw [known] at start
    rw [stable, known] at found
    have eqX := Option.some.inj start
    have eqY := Option.some.inj found
    subst x
    subst y
    exact changed rfl
  · rw [stable] at intent
    cases intent


private inductive DelayedExtraLabel : RuleRunner.Event → Prop where
  | start (id : SessionId) : DelayedExtraLabel (.gap (.fleet (.start root id)))
  | send : DelayedExtraLabel (.gap (.fleet (.send 3)))
  | timeout : DelayedExtraLabel (.gap (.fleet (.timeout 3)))

private theorem delayedExtraBoundary {event : RuleRunner.Event} (extra : DelayedExtraLabel event) :
    BoundaryFacts .daemon event none := by
  cases extra <;> constructor <;>
    simp [entryFor, nativeInputAt, Input.isNativeIntake, timedEvent, RuleRunner.Event.capturedFleet, DispatchCommand]
  all_goals intro i native equal; cases equal; cases native

private theorem delayedBoundary (merge : OpaqueMerge.State) (n : Nat) :
    let r := delayedBackoffAlternation merge
    BoundaryFacts (r.owner n) (r.event n) (r.senderEvent n) := by
  let p := backoffPrefix merge
  let t := backoffTail merge
  change BoundaryFacts ((p.join t rfl rfl rfl).owner n) ((p.join t rfl rfl rfl).event n)
    ((p.join t rfl rfl rfl).senderEvent n)
  by_cases early : n < 16
  · have before := (p.joinBefore t rfl rfl rfl).2 n early
    rw [before.1, before.2.1, before.2.2]
    rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | n
    · exact fixtureBoundary .create
    · exact fixtureBoundary (.eligible _)
    · exact fixtureBoundary .reserve
    · exact fixtureBoundary .grant
    · exact fixtureBoundary .offer
    · exact fixtureBoundary .arrive
    · exact fixtureBoundary .receive
    · exact fixtureBoundary (.reconnect 3)
    · exact delayedExtraBoundary (.start 3)
    · exact delayedExtraBoundary .send
    · exact fixtureBoundary .begin
    · exact fixtureBoundary .tick
    · exact delayedExtraBoundary .timeout
    · exact fixtureBoundary .rawEnd
    · exact fixtureBoundary .finish
    · exact fixtureBoundary .disconnect
    · omega
  · obtain ⟨k, rfl⟩ := Nat.exists_eq_add_of_le (Nat.le_of_not_gt early)
    rw [p.joinOwnerAtTail t rfl rfl rfl k, p.joinEventAtTail t rfl rfl rfl k,
      p.joinSenderEventAtTail t rfl rfl rfl k]
    change BoundaryFacts (phaseOwner (k%5)) (phaseEvent (backoffWindows merge (k/5)) (k%5)) none
    have small : k%5 < 5 := Nat.mod_lt k (by decide)
    generalize k%5 = phase at small ⊢
    rcases phase with _ | _ | _ | _ | rest
    · exact fixtureBoundary .crash
    · exact fixtureBoundary (.reconnect _)
    · exact fixtureBoundary .tick
    · exact fixtureBoundary .disconnect
    · cases rest with
      | zero => exact fixtureBoundary .boot
      | succ _ => omega

private theorem delayedArrivedGrantAtFive (merge : OpaqueMerge.State) {n : Nat} {req : RuleRunner.RequestRef}
    (taken : (delayedBackoffAlternation merge).senderEvent n = some (.arrive req)) : n = 5 ∧ req = grantRef := by
  let p := backoffPrefix merge
  let t := backoffTail merge
  change (p.join t rfl rfl rfl).senderEvent n = _ at taken
  by_cases early : n < 16
  · rw [((p.joinBefore t rfl rfl rfl).2 n early).2.2] at taken
    change prefixSenderEvent n = some (.arrive req) at taken
    rcases n with _ | _ | _ | _ | _ | _ | _ | n
    all_goals first | exact ⟨rfl, (RuleRunner.SenderAction.arrive.inj (Option.some.inj taken)).symm⟩ | cases taken
  · obtain ⟨k, rfl⟩ := Nat.exists_eq_add_of_le (Nat.le_of_not_gt early)
    rw [p.joinSenderEventAtTail t rfl rfl rfl k] at taken
    cases taken

def delayedBackoffInputs (merge : OpaqueMerge.State) : InputTrace :=
  FairContinuation.sampleScript (fun n => entryFor ((delayedBackoffAlternation merge).event n)) (fun _ => true) {}

private theorem sampleFixtureCausal (r : Runner Original)
    (fact : ∀ n, BoundaryFacts (r.owner n) (r.event n) (r.senderEvent n))
    (arrived : ∀ n req, r.senderEvent n = some (.arrive req) → n = 5 ∧ req = grantRef)
    (configured : (r.state 0).native.limits = some {})
    (reply : RuleRunner.DurableReply (r.state 5) grantRef ≠ none) :
    CausalInputs r (FairContinuation.sampleScript (fun n => entryFor (r.event n)) (fun _ => true) {}) := by
  let input := FairContinuation.sampleScript (fun n => entryFor (r.event n)) (fun _ => true) {}
  have atEntry (n : Nat) : input.at n = entryFor (r.event n) := by simp [input]
  refine ⟨⟨⟨?_, ?_⟩, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_,
    FairContinuation.sampleScriptDelivers (by intro _ _ _ _; rfl),
    FairContinuation.sampleScriptListed, FairContinuation.sampleScriptOrdered, ?_⟩, ?_, ?_, ?_⟩
  · intro n i seen
    rw [atEntry]
    exact (fact n).nativeRead i seen
  · intro n i native seen
    rw [atEntry] at seen
    exact (fact n).nativeWrite i native seen
  · intro n id
    rw [atEntry]
    exact ⟨fun seen => ((fact n).noReady id).1 seen |>.elim,
      fun seen => ((fact n).noReady id).2 seen |>.elim⟩
  · intro n stop
    rw [atEntry]
    exact ⟨fun seen => ((fact n).noStopFeed stop).1 seen |>.elim,
      fun seen => ((fact n).noStopFeed stop).2 seen |>.elim⟩
  · intro n id seen
    exact ((fact n).noConnected id seen).elim
  · intro n ask seen
    exact ((fact n).noPersonAnswer ask seen).elim
  · intro n id raw
    rw [atEntry]
    exact Or.inl ((fact n).beginRecorded id raw)
  · intro n id
    rw [atEntry]
    exact (fact n).endRecorded id
  · intro n id lost
    exact ((fact n).noWireLoss id lost).elim
  · intro n seen
    rw [atEntry]
    exact (fact n).disconnectRecorded seen
  · intro n _ _ byAgent _
    exact ((fact n).notAgent byAgent).elim
  · intro n req seen
    rw [atEntry]
    exact (fact n).arrivedRecorded req seen
  · intro n req seen
    exact ((fact n).noReplyLoss req seen).elim
  · intro n req seen
    exact ((fact n).noSilence req seen).elim
  · intro n _ byController _
    exact ((fact n).notController byController).elim
  · intro n e owner seen what
    rw [atEntry]
    exact (fact n).dispatchRecorded e owner seen what
  · exact configured
  · intro n id ready
    exact ((fact n).noReady id).2 ready |>.elim
  · intro n stop raw
    exact ((fact n).noStopFeed stop).2 raw |>.elim
  · intro n req accepted
    rw [atEntry] at accepted
    obtain ⟨rfl, rfl⟩ := arrived n req ((fact n).arrivedOnly req accepted)
    exact ⟨5, Nat.le_refl _, reply⟩

theorem delayedBackoffCausal (merge : OpaqueMerge.State) :
    CausalInputs (delayedBackoffAlternation merge) (delayedBackoffInputs merge) :=
  sampleFixtureCausal _ (delayedBoundary merge) (fun _ _ => delayedArrivedGrantAtFive merge) rfl
    (by intro impossible; cases impossible)

theorem delayedBackoffBoot (merge : OpaqueMerge.State) : Boots (delayedBackoffAlternation merge) := by
  refine ⟨⟨1, 1, 1, rfl⟩, ⟨.a2, rfl⟩, ?_, ?_, rfl, rfl⟩
  · intro cursor tracked
    exact (Option.some.inj tracked).symm
  · intro cursor impossible
    cases impossible

#print axioms delayedBackoffCausal
#print axioms delayedBackoffBoot

theorem delayedTailClockRuns (merge : OpaqueMerge.State) : ClockRuns (backoffTail merge) := by
  have atWindow (k : Nat) : (timed (backoffWindows merge k).state).now = 1 + k := by
    induction k with
    | zero => rfl
    | succ k ih =>
      change (timed (backoffWindows merge k).state).now + 1 = 1 + (k+1)
      rw [ih]
      omega
  intro n due
  refine ⟨5 * (n + due), by omega, ?_⟩
  change due ≤ (timed (phaseState (backoffWindows merge (5 * (n+due) / 5)) ((5 * (n+due)) % 5))).now
  rw [show 5 * (n+due) / 5 = n+due by omega, show (5 * (n+due)) % 5 = 0 by omega]
  change due ≤ (timed (backoffWindows merge (n+due)).state).now
  rw [atWindow]
  omega

theorem delayedTailRecoveryCadence (merge : OpaqueMerge.State) :
    (∀ n, ∃ m ≥ n, (backoffTail merge).owner m = .daemon ∧
      ∃ mark, (backoffTail merge).event m = .gap (.reconnect mark)) ∧
    (∀ n, ∃ m ≥ n, (backoffTail merge).owner m = .dispatch ∧
      (backoffTail merge).event m = .drain (.boot 0)) := by
  constructor
  · intro n
    refine ⟨5*n+1, by omega, ?_, (downCursor (backoffWindows merge n)).published, ?_⟩
    · change phaseOwner ((5*n+1)%5) = _
      rw [show (5*n+1)%5 = 1 by omega]
      rfl
    · change phaseEvent (backoffWindows merge ((5*n+1)/5)) ((5*n+1)%5) = _
      rw [show (5*n+1)/5 = n by omega, show (5*n+1)%5 = 1 by omega]
      rfl
  · intro n
    refine ⟨5*n+4, by omega, ?_, ?_⟩
    · change phaseOwner ((5*n+4)%5) = _
      rw [show (5*n+4)%5 = 4 by omega]
      rfl
    · change phaseEvent (backoffWindows merge ((5*n+4)/5)) ((5*n+4)%5) = _
      rw [show (5*n+4)/5 = n by omega, show (5*n+4)%5 = 4 by omega]
      rfl

private theorem backoffTailFiles (merge : OpaqueMerge.State) (n : Nat) :
    quietFiles ((backoffTail merge).state n) = quietFiles (backoffReleased merge) := by
  have window (k : Nat) : quietFiles (backoffWindows merge k).state = quietFiles (backoffReleased merge) := by
    induction k with
    | zero => exact quietGapFiles (backoffReleased merge) .disconnect _ (Or.inl rfl) rfl
    | succ k ih => exact (phaseFiles (backoffWindows merge k) 4).trans ih
  exact (phaseFiles (backoffWindows merge (n/5)) (n%5)).trans (window _)

private theorem backoffTailResults (merge : OpaqueMerge.State) (n : Nat) :
    ((backoffTail merge).state n).fleet.results = (backoffReleased merge).fleet.results := by
  have phase (w : OfflineWindow) (p : Nat) : (phaseState w p).fleet.results = w.state.fleet.results := by
    rcases p with _ | _ | _ | _ | _ <;> rfl
  have window (k : Nat) : (backoffWindows merge k).state.fleet.results = (backoffReleased merge).fleet.results := by
    induction k with
    | zero => rfl
    | succ k ih => exact ih
  exact (phase (backoffWindows merge (n/5)) (n%5)).trans (window _)

/-- The old architect ticket remains in the clock table after timeout.
Neither send nor queue expiry may treat it as pending again. -/
theorem delayedTailHasNoPendingTicket (merge : OpaqueMerge.State) (n id : Nat) (ticket : StartClock) :
    ¬ ((backoffTail merge).state n).fleet.pending id ticket := by
  intro pending
  have starts := congrArg (fun files : QuietFiles => files.starts id) (backoffTailFiles merge n)
  by_cases same : id = 3
  · subst id
    have settled := congrFun (backoffTailResults merge n) 3
    have clash : some (.timedOut 1) = (none : Option StartResult) := settled.symm.trans pending.2.1
    cases clash
  · have notWritten : (backoffReleased merge).fleet.starts id = none := by
      change put (fun _ => none) 3 (some pendingTicket) id = none
      simp only [put, ite_eq_right same]
    change ((backoffTail merge).state n).fleet.starts id = (backoffReleased merge).fleet.starts id at starts
    rw [notWritten] at starts
    cases starts.symm.trans pending.1

theorem delayedTailAttemptsAreEnded (merge : OpaqueMerge.State) (n id : Nat) (attempt : Attempt)
    (known : (world ((backoffTail merge).state n)).daemon.attempts id = some attempt) :
    attempt = ⟨root, .architect, .ended⟩ := by
  change (fleet ((backoffTail merge).state n)).engine.world.daemon.attempts id = some attempt at known
  rw [backoffTailFleet] at known
  change put (put (fun _ : SessionId => (none : Option Attempt)) 3 (some ⟨root, .architect, .pending⟩))
    3 (some ⟨root, .architect, .ended⟩) id = some attempt at known
  by_cases same : id = 3
  · subst id
    exact (Option.some.inj (by simpa only [put, ite_true] using known)).symm
  · simp [put, same] at known

def delayedFleet (merge : OpaqueMerge.State) : Fleet.State := fleet (backoffReleased merge)

theorem delayedTailHasGap (merge : OpaqueMerge.State) (n : Nat) :
    ∃ cursor, ((backoffTail merge).state n).gap = some cursor :=
  phaseGap (backoffWindows merge (n/5)) (n%5)

theorem delayedTailFleet (merge : OpaqueMerge.State) (n : Nat) :
    fleet ((backoffTail merge).state n) = delayedFleet merge := backoffTailFleet merge n

theorem delayedPrefixCarriesRelease (merge : OpaqueMerge.State) : (backoffPrefix merge).ReleaseCarry := by
  intro n within episode active waiting
  rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | rest
  all_goals first
    | solve | omega
    | solve | cases active
    | solve | cases active; cases waiting
    | cases active; exact Or.inl ⟨13, by decide, by decide, rfl, rfl⟩

#print axioms backoffTailFleet
#print axioms delayedTailHasGap
#print axioms delayedTailFleet
#print axioms delayedPrefixCarriesRelease

theorem delayedTailArchitectService (merge : OpaqueMerge.State) (key : EscalationKey) :
    Services (backoffTail merge) .daemon (fun label => ∃ id, timedEvent label = some (.start key id)) := by
  intro n recurring
  obtain ⟨m, _, label, after, ⟨id, seen⟩, offer, _⟩ := recurring n (Nat.le_refl _)
  have policy : (backoffTail merge).policy m = Original := by simp [Runner.policy]
  rw [policy] at offer
  let w := backoffWindows merge (m/5)
  let phase := m%5
  let s := (backoffTail merge).state m
  obtain ⟨cursor, tracked⟩ := phaseGap w phase
  have route : label = .gap (.fleet (.start key id)) := by
    rcases architectStartRoute seen with rfl | trackedLabel
    · cases offer <;>
        (have absent : s.gap = none := by assumption
         cases tracked.symm.trans absent)
    · exact trackedLabel
  subst label
  have configured : ∃ limits, s.native.limits = some limits := by
    have present : s.native.limits.isSome = true := by
      change (phaseState w phase).native.limits.isSome = true
      rcases phase with _ | _ | _ | _ | rest
      · exact w.configured
      · exact w.configured
      · change (onlineState w).native.limits.isSome = true
        rw [onlineLimits]
        exact w.configured
      · change (onlineState w).native.limits.isSome = true
        rw [onlineLimits]
        exact w.configured
      · exact (nextOffline w).configured
    cases known : s.native.limits with
    | none => rw [known] at present; cases present
    | some limits => exact ⟨limits, rfl⟩
  obtain ⟨limits, hasLimits⟩ := configured
  obtain ⟨online, live, row, found⟩ := trackedArchitectUsesJointWindow tracked hasLimits offer
  have onlyRoot : key.issue = 0 := by
    change (fleet s).engine.world.dispatch.issues key.issue = some row at found
    rw [show fleet s = fleet (backoffReleased merge) from backoffTailFleet merge m] at found
    by_cases rootIssue : key.issue = 0
    · exact rootIssue
    · change (put (put (fun _ => none) 0 _) 0 _) key.issue = some row at found
      simp [put, rootIssue] at found
  have allOnline : ∀ c, s.gap = some c → c.connected = true := by
    intro c exactCursor
    cases Option.some.inj (tracked.symm.trans exactCursor)
    exact online
  exact (phaseNoOverlap w phase ⟨allOnline, by rw [← onlyRoot]; exact live⟩).elim

#print axioms delayedTailArchitectService

#print axioms delayedTailHasNoPendingTicket
#print axioms delayedTailAttemptsAreEnded

#print axioms delayedTailClockRuns
#print axioms delayedTailRecoveryCadence

private theorem delayedActive (merge : OpaqueMerge.State) (n i : Nat) :
    ∃ mode, (((backoffTail merge).state n).native.drain.ledger ((backoffTail merge).state n).fleet i).phase = .active mode :=
  phaseAlwaysActive (backoffWindows merge (n/5)) (n%5) i

theorem delayedUnattached (merge : OpaqueMerge.State) (n : Nat) : ((backoffTail merge).state n).modeIssue = none := by
  let w := backoffWindows merge (n/5)
  let phase := n%5
  change (phaseState w phase).modeIssue = none
  rcases phase with _ | _ | _ | _ | _ <;> exact w.unattached

private theorem delayedNoDrain (merge : OpaqueMerge.State) (n i : Nat) :
    ¬ NativeDrain.InDrain ((backoffTail merge).state n).native.drain ((backoffTail merge).state n).fleet i := by
  obtain ⟨_, active⟩ := delayedActive merge n i
  rintro ⟨_, _, _, drain⟩
  cases active.symm.trans drain

private theorem delayedRequestAbsent (merge : OpaqueMerge.State) (n : Nat) :
    ((backoffTail merge).state n).request = none :=
  congrArg QuietFiles.request (backoffTailFiles merge n)

private theorem delayedSavedReadyAbsent (merge : OpaqueMerge.State) (n id : Nat) :
    ((backoffTail merge).state n).native.savedReady id = none :=
  congrArg (fun f : QuietFiles => f.saved id) (backoffTailFiles merge n)

private theorem delayedFinalizationEmpty (merge : OpaqueMerge.State) (n : Nat) :
    ((backoffTail merge).state n).native.finalization = {} :=
  congrArg QuietFiles.finalization (backoffTailFiles merge n)

private theorem delayedNoCandidate (merge : OpaqueMerge.State) (n : Nat) (key : EscalationKey) (owed : Nat) :
    ¬ ((backoffTail merge).state n).native.choice.candidate key owed := by
  have same := congrArg (fun f : QuietFiles => f.choice.candidate key owed) (backoffTailFiles merge n)
  change ((backoffTail merge).state n).native.choice.candidate key owed =
    (backoffReleased merge).native.choice.candidate key owed at same
  rw [same]
  intro candidate
  exact releasedHasNoCandidate merge key owed candidate

theorem delayedTailScopedServices (merge : OpaqueMerge.State) {selects}
    (need : FairContinuation.ScopedNeed selects) : ServicesAt (backoffTail merge) .dispatch selects := by
  intro n recurring
  obtain ⟨m, _, event, next, selected, move, _⟩ := recurring n (Nat.le_refl _)
  let s := (backoffTail merge).state m
  have policy : (backoffTail merge).policy m = Original := by simp [Runner.policy]
  rw [policy] at move
  exfalso
  cases need with
  | conclusion i ep =>
    change (∃ target, event = .drain (.finishSwitch i ep target)) ∨ event = .drain (.abortSwitch i ep) ∨
      (s.modeIssue = some i ∧ _) at selected
    rcases selected with ⟨target, exactEvent⟩ | exactEvent | ⟨bound, _⟩
    · exact noStepWithoutDrain (delayedActive merge m i) (Or.inl ⟨target, exactEvent⟩) move
    · exact noStepWithoutDrain (delayedActive merge m i) (Or.inr exactEvent) move
    · cases (delayedUnattached merge m).symm.trans bound
  | nativeDisposition i ep addr source =>
    obtain ⟨⟨_, _, draining⟩, _⟩ := selected
    obtain ⟨_, active⟩ := delayedActive merge m i
    cases active.symm.trans draining
  | attachedDisposition i ep source =>
    cases (delayedUnattached merge m).symm.trans selected.1
  | dutyDisposition i ep duty =>
    obtain ⟨record, _, allowed⟩ := selected
    obtain ⟨_, _, _, _, _, draining, _⟩ := allowed
    obtain ⟨_, active⟩ := delayedActive merge m i
    cases active.symm.trans draining
  | rejectDecision obligation decision =>
    obtain ⟨guard, _⟩ := selected
    obtain ⟨owed, row, known, _⟩ := guard.1
    change (fleet s).engine.world.dispatch.obligations obligation = some owed at known
    rw [delayedTailFleet] at known
    cases known

theorem delayedTailReleaseOperator (merge : OpaqueMerge.State) : ReleaseOperatorService (backoffTail merge) := by
  intro n ep active _
  have ready : (fleet ((backoffTail merge).state n)).release = .ready 1 := by rw [delayedTailFleet]; rfl
  cases ready.symm.trans active

theorem delayedTailSenderServices (merge : OpaqueMerge.State) (p : Part) (action : RuleRunner.SenderAction) :
    SenderService (backoffTail merge) p action := by
  intro n recurring
  obtain ⟨m, _, next, step, _⟩ := recurring n (Nat.le_refl _)
  let s := (backoffTail merge).state m
  change RuleRunner.SenderStep s grantRead p action next at step
  have recordedGrant (req : RuleRunner.RequestRef) (known : RuleRunner.RequestRecorded s req) : req = grantRef := by
    cases req with
    | grant id =>
      change (fleet s).grants id ≠ none at known
      rw [show fleet s = delayedFleet merge from delayedTailFleet merge m] at known
      by_cases exactId : id = 3
      · subst id; rfl
      · change put (fun _ => none) 3 _ id ≠ none at known
        exact (known (by simp [put, exactId])).elim
    | work id =>
      change (fleet s).workRequests id ≠ none at known
      rw [show fleet s = delayedFleet merge from delayedTailFleet merge m] at known
      exact (known rfl).elim
    | terminal id =>
      change (fleet s).finalRequests id ≠ none at known
      rw [show fleet s = delayedFleet merge from delayedTailFleet merge m] at known
      exact (known rfl).elim
    | parent id =>
      change (fleet s).engine.pending id ≠ none at known
      rw [show fleet s = delayedFleet merge from delayedTailFleet merge m] at known
      exact (known rfl).elim
  have blocked (req : RuleRunner.RequestRef) (known : RuleRunner.RequestRecorded s req)
      (blank : grantRead.reply req = none) : False := by
    have same := recordedGrant req known
    subst req
    cases blank
  cases step <;> first
  | exact (blocked _ (by assumption) (by assumption)).elim
  | (have absent := settledAtGrant ‹RuleRunner.RequestRef›
     have impossible : none = some () := absent.symm.trans ‹grantRead.offered _ = some ()›
     cases impossible)

theorem delayedTailDutyServices (merge : OpaqueMerge.State) (duty : NativeDuties.Duty) (id : SessionId) :
    DutyService (backoffTail merge) duty id := by
  intro n recurring
  obtain ⟨m, _, ⟨_, _, _, step, _⟩, _⟩ := recurring n (Nat.le_refl _)
  obtain ⟨_, _, key, _, _, reader, _, _, after, _⟩ := step.deliveryExactly
  have worldAfter := (congrArg NativeDuties.world after).trans
    (NativeDuties.deliver_current ((backoffTail merge).state m).fleet duty id)
  rw [worldAfter] at reader
  have before : NativeDuties.world ((backoffTail merge).state m).fleet = (delayedFleet merge).engine.world :=
    congrArg (fun f : Fleet.State => f.engine.world) (delayedTailFleet merge m)
  rw [before] at reader
  have ended : (⟨root, .architect, .ended⟩ : Attempt) = ⟨key, .architect, .running⟩ := by
    apply (delayedTailAttemptsAreEnded merge m id ⟨key, .architect, .running⟩ ?_).symm
    change (fleet ((backoffTail merge).state m)).engine.world.daemon.attempts id = _
    rw [delayedTailFleet]
    exact reader.2
  cases ended

private theorem delayedAbsentService {p selects} (merge : OpaqueMerge.State)
    (unavailable : ∀ n e t, selects e → RuleRunner.Step Original ((backoffTail merge).state n) p e t → False) :
    Services (backoffTail merge) p selects := by
  intro n recurring
  obtain ⟨m, _, e, t, selected, step, _⟩ := recurring n (Nat.le_refl _)
  have policy : (backoffTail merge).policy m = Original := by simp [Runner.policy]
  rw [policy] at step
  exact (unavailable m e t selected step).elim

private theorem delayedRequestService (merge : OpaqueMerge.State) (p : Part) (e : RequestTransport.Event) :
    Services (backoffTail merge) p (· = .request e) := by
  apply delayedAbsentService merge
  rintro n _ _ rfl step
  have absent := delayedRequestAbsent merge n
  cases step
  expose_names
  cases absent.symm.trans tracked

private theorem delayedDrainBoot (merge : OpaqueMerge.State) (issue : Nat) :
    Services (backoffTail merge) .dispatch (· = .drain (.boot issue)) := by
  intro n recurring
  by_cases rootIssue : issue = 0
  · subst issue
    exact (delayedTailRecoveryCadence merge).2 n
  · obtain ⟨m, _, e, t, label, step, _⟩ := recurring n (Nat.le_refl _)
    subst e
    have running := phaseOtherProcess (backoffWindows merge (m/5)) (m%5) issue rootIssue
    have crashed : (((backoffTail merge).state m).native.drain.ledger ((backoffTail merge).state m).fleet issue).process = .crashed := by
      cases step
      cases ‹NativeDrain.Step _ _ _ _ _ _›
      assumption
    exact False.elim (by have bad := running.symm.trans crashed; cases bad)

private theorem delayedNoLiveAttempt (merge : OpaqueMerge.State) (n id : Nat) (attempt : Attempt)
    (known : (world ((backoffTail merge).state n)).daemon.attempts id = some attempt) :
    attempt.phase = .ended := by rw [delayedTailAttemptsAreEnded merge n id attempt known]

private theorem delayedWorkerReaderAbsent (merge : OpaqueMerge.State) (n id : Nat) (key : EscalationKey)
    (known : (world ((backoffTail merge).state n)).daemon.attempts id = some ⟨key, .worker, .running⟩) : False := by
  have ended := delayedNoLiveAttempt merge n id _ known
  cases ended

theorem delayedTailNativeServices (merge : OpaqueMerge.State)
    (timedService : ∀ {p selects}, (∀ label, selects label →
      ∃ e, timedEvent label = some e ∧
        (DaemonHandler e ∨ DispatchHandler e ∨ (∃ id, e = .base (.engine (.engine (.commitAsk id)))) ∨
          (∃ id duty, e = .base (.work (.enqueue id duty))))) →
      Services (backoffTail merge) p selects)
    {p selects} (need : FairContinuation.NativeNeed p selects) : Services (backoffTail merge) p selects := by
  cases need with
  | daemonTimed event tag => exact timedService (fun _ selected => ⟨event, selected, Or.inl tag⟩)
  | dispatchTimed event tag => exact timedService (fun _ selected => ⟨event, selected, Or.inr (Or.inl tag)⟩)
  | start key => exact delayedTailArchitectService merge key
  | enqueue duty => exact timedService (by rintro _ ⟨id, e⟩; exact ⟨_, e, Or.inr (Or.inr (Or.inr ⟨id, duty, rfl⟩))⟩)
  | commitAsk id => exact timedService (fun _ e => ⟨_, e, Or.inr (Or.inr (Or.inl ⟨id, rfl⟩))⟩)
  | reconnect => exact fun n _ => (delayedTailRecoveryCadence merge).1 n
  | drainBoot i => exact delayedDrainBoot merge i
  | retry id => exact delayedRequestService merge .daemon (.retry id)
  | receive id => exact delayedRequestService merge .daemon (.receive id)
  | publishReply id => exact delayedRequestService merge .dispatch (.publish id)
  | expire id =>
    apply delayedAbsentService merge
    rintro n _ _ rfl move
    obtain ⟨_, ticket, pending, _⟩ := move.queueExpiry
    exact delayedTailHasNoPendingTicket merge n id ticket pending
  | attachedBoot =>
    apply delayedAbsentService merge
    rintro n _ _ rfl move
    cases move
    cases (delayedUnattached merge n).symm.trans (by assumption : _ = some _)
  | recoverReady id | retireReady id =>
    apply delayedAbsentService merge
    rintro n _ _ rfl move
    cases move
    cases (delayedSavedReadyAbsent merge n id).symm.trans (by assumption : _ = some _)
  | cancel i id | authorizeCancel i id =>
    apply delayedAbsentService merge
    rintro n _ _ rfl move
    cases move
    cases ‹NativeDrain.Step _ _ _ _ _ _›
    exact delayedNoDrain merge n i (by assumption)
  | choice key =>
    apply delayedAbsentService merge
    rintro n _ _ ⟨owed, rfl⟩ move
    cases move
    exact delayedNoCandidate merge n key _ (by assumption)
  | workerDue id since | workerExhaust id =>
    apply delayedAbsentService merge
    rintro n _ _ rfl move
    cases move
    cases ‹NativeWorker.Step _ _ _ _ _ _ _ _ _›
    exact delayedWorkerReaderAbsent merge n id _ (by assumption)
  | workerSource id since =>
    apply delayedAbsentService merge
    rintro n _ _ ⟨owed, rfl⟩ move
    cases move
    cases ‹WorkerDueSource.Step _ _ _ _ _ _ _›
    exact delayedWorkerReaderAbsent merge n id _ (by assumption)
  | retire id =>
    apply delayedAbsentService merge
    rintro n _ _ rfl move
    obtain ⟨_, attempt, _, known, _, _, live, _⟩ := move.retireOlderEffect
    exact live (delayedNoLiveAttempt merge n id attempt known)
  | endObsolete id =>
    apply delayedAbsentService merge
    rintro n _ _ rfl move
    cases move
    cases ‹GapControls.Step _ _ _ _ _›
    obtain ⟨attempt, _, _, actual, _, running, _, _⟩ := ‹(GapControls.Cursor.withFleet _ _).olderAttempt _ id›
    have ended := delayedNoLiveAttempt merge n id attempt actual
    cases ended.symm.trans running
  | silent owed id =>
    apply delayedAbsentService merge
    rintro n _ _ rfl move
    cases move
    obtain ⟨_, actual⟩ := ‹(world _).currentArchitect _ id›
    have ended := delayedNoLiveAttempt merge n id _ actual
    cases ended
  | finalized key outcome =>
    apply delayedAbsentService merge
    rintro n _ _ ⟨owed, rfl⟩ move
    have absent := congrArg (fun s : NativeFinalization.State => s.outcomes key) (delayedFinalizationEmpty merge n)
    cases move
    · cases ‹NativeDuties.Step _ _ _ _ _ _ _ _›
      cases ‹NativeFinalization.Step _ _ _ _ _ _›
      cases absent.symm.trans (by assumption)
    · simp [RuleRunner.Rules.creditsWrongDelivery] at *
    · contradiction
  | publishFinal key outcome =>
    apply delayedAbsentService merge
    rintro n _ _ rfl move
    have absent := congrArg (fun s : NativeFinalization.State => s.recorded key) (delayedFinalizationEmpty merge n)
    cases move
    cases ‹NativeFinalization.StepWith _ _ _ _ _ _ _›
    cases absent.symm.trans (by assumption)
  | session id sequence =>
    apply delayedAbsentService merge
    rintro n _ _ ⟨owed, rfl⟩ move
    have absent : (((backoffTail merge).state n).native.duties.failures id) = none :=
      congrArg (fun files : QuietFiles => files.duties.failures id) (backoffTailFiles merge n)
    cases move
    cases ‹NativeDuties.Step _ _ _ _ _ _ _ _›
    cases absent.symm.trans (by assumption)

#print axioms delayedTailNativeServices

#print axioms backoffPrefix
#print axioms delayedUnattached
#print axioms delayedTailScopedServices
#print axioms delayedTailReleaseOperator
#print axioms delayedTailSenderServices
#print axioms delayedTailDutyServices

#print axioms delayedBackoffAlternationCore

#print axioms alternatingRecoveryService
#print axioms alternatingRecoveryRefutesJointAvailability
#print axioms alternatingCausalInputs
/-- The failed schedule has recurring runnable retries, not just an absent send. -/
theorem delayedBackoffLacksArchitectAvailability (merge : OpaqueMerge.State) (b : Boundary) :
    ¬ JointLaunchAvailability (delayedBackoffAlternation merge) b (.architect root) := by
  let r := delayedBackoffAlternation merge
  have clock (j : Nat) : (backoffWindows merge j).state.fleet.now = 1+j := by
    induction j with
    | zero => rfl
    | succ j ih =>
      change (backoffWindows merge j).state.fleet.now + 1 = 1 + (j+1)
      omega
  have runnable (j : Nat) (positive : 0 < j) : LaunchRunnable r b (16+5*j) (.architect root) := by
    let w := backoffWindows merge j
    have same : r.state (16+5*j) = w.state := by
      have joined : r.state (16+5*j) = (backoffTail merge).state (5*j) :=
        (backoffPrefix merge).joinStateAtTail (backoffTail merge) rfl rfl rfl (5*j)
      rw [joined]
      change phaseState (backoffWindows merge (5*j/5)) (5*j%5) = _
      rw [show 5*j/5 = j by omega, show 5*j%5 = 0 by omega]
      rfl
    have sameFleet : fleet w.state = fleet (backoffReleased merge) := by
      have frame := backoffTailFleet merge (5*j)
      change fleet (phaseState (backoffWindows merge (5*j/5)) (5*j%5)) = _ at frame
      rw [show 5*j/5 = j by omega, show 5*j%5 = 0 by omega] at frame
      exact frame
    let row : Issue := { row := ⟨.in_progress, true, ⟨2, 0⟩⟩ }
    have found : (world w.state).dispatch.issues root.issue = some row := by
      change (fleet w.state).engine.world.dispatch.issues root.issue = _
      rw [sameFleet]
      rfl
    have owed := (delayedBackoffAlternationCore merge).2.2.1
    have absent : ¬ LiveOrReplacing (world w.state) root := by
      change ¬ LiveOrReplacing (fleet w.state).engine.world root
      rw [sameFleet]
      exact owed.2.1
    have noWait : ¬ (world w.state).openPersonWait root := by
      change ¬ (fleet w.state).engine.world.openPersonWait root
      rw [sameFleet]
      rintro ⟨_, _, impossible, _⟩
      cases impossible
    unfold LaunchRunnable OfferedStart
    rw [same]
    refine ⟨⟨⟨?_, absent, ⟨row, found, rfl, rfl, w.active, w.epoch⟩⟩, ?_, ?_, row, found, rfl, ?_⟩, noWait⟩
    · rw [sameFleet]
      exact owed.1
    · rw [sameFleet]
      exact ⟨1, rfl⟩
    · rw [sameFleet]
      change 2 ≤ (backoffWindows merge j).state.fleet.now
      rw [clock]
      omega
    · intro id attempt seen _ live _ _
      have never : (world ((backoffTail merge).state (5*j))).daemon.attempts id = some attempt := by
        change (world (phaseState (backoffWindows merge (5*j/5)) (5*j%5))).daemon.attempts id = _
        rw [show 5*j/5 = j by omega, show 5*j%5 = 0 by omega]
        exact seen
      exact live (congrArg Attempt.phase (delayedTailAttemptsAreEnded merge (5*j) id attempt never))
  intro availability
  obtain ⟨n, after, _, connected, live⟩ := availability 16
    (fun k _ => ⟨16+5*(k+1), by omega, runnable (k+1) (by omega)⟩) 16 (Nat.le_refl _)
  exact ((delayedBackoffAlternationCore merge).2.2.2.2 n after).1 ⟨connected, live⟩

#print axioms delayedBackoffLacksArchitectAvailability
private def retryDueCut (merge : OpaqueMerge.State) :=
  tickedState (backoffReleased merge) (grantCursor merge)

private def retryIntentFleet (merge : OpaqueMerge.State) : TimedFleet.State :=
  let f := (retryDueCut merge).fleet
  { f with
    fleet := { f.fleet with engine := { f.fleet.engine with world := { f.fleet.engine.world with
      daemon := { f.fleet.engine.world.daemon with
        attempts := put f.fleet.engine.world.daemon.attempts 4 (some ⟨root, .architect, .pending⟩) } } } }
    starts := put f.starts 4 (some ⟨root, .architect, f.now + f.startLimit⟩) }

private theorem dueRetryCore (merge : OpaqueMerge.State) :
    TimedFleet.Step (retryDueCut merge).fleet .daemon (.start root 4) (retryIntentFleet merge) := by
  let s := retryDueCut merge
  let row : Issue := { row := ⟨.in_progress, true, ⟨2, 0⟩⟩ }
  have owed := (delayedBackoffAlternationCore merge).2.2.1
  obtain ⟨_, res, held, exactKey, _, _, _, noWait, committed⟩ := owed.1
  have admitted : s.fleet.fleet.hasAdmittedSlot root := ⟨res, held, exactKey, committed⟩
  have noLive : ¬ LiveOrReplacing (world s) root := owed.2.1
  have core := V7.Step.retryArchitect s.fleet.fleet.engine root 4 row 2 rfl rfl
    (Or.inl rfl) (List.mem_cons_self ..) rfl noWait (Nat.le_refl 2)
  exact .start _ _ _ _ (.engine _ _ _ _ core trivial ⟨⟨1, rfl⟩, admitted⟩)
    (Nat.le_refl 2) noLive rfl rfl

private theorem retryIntentCapture (merge : OpaqueMerge.State) :
    Original.permitsDrainFleet (retryDueCut merge) (.start root 4) (retryIntentFleet merge) := by
  let f := (retryDueCut merge).fleet
  let g := retryIntentFleet merge
  let row : Issue := { row := ⟨.in_progress, true, ⟨2, 0⟩⟩ }
  refine ⟨fun _ x found => ⟨x, found, rfl, rfl⟩, ?_, ?_⟩
  · rintro i ⟨kind, id⟩ effect queued
    cases kind <;> try cases queued
    change (if decide (4 = id ∧ root.issue = i ∧ f.starts id = none) &&
        (g.starts id).any (fun ticket => decide (ticket.key = root)) then
      (NativeDrain.world f |>.dispatch.issues i).map
        (fun x => ⟨id, .start, NativeDrain.issueMode x, x.modeEpoch⟩) else none) = some effect at queued
    by_cases atId : id = 4
    · subst id
      by_cases atIssue : i = 0
      · subst i
        have exactEffect := Option.some.inj queued
        subst effect
        exact ⟨rfl, rfl, row, rfl, ⟨(show OpaqueModeDrain.Process.running ≠ .crashed by decide), rfl, rfl, rfl, rfl⟩⟩
      · simp [root, Ne.symm atIssue] at queued
    · simp [Ne.symm atId] at queued
  · rintro i ⟨kind, id⟩ received
    cases kind <;> cases received

private def retryIntentCut (merge : OpaqueMerge.State) : RuleRunner.State :=
  trackedFleet (retryDueCut merge) (grantCursor merge) (.start root 4) (retryIntentFleet merge)

private theorem dueRetryInView (merge : OpaqueMerge.State) :
    ((grantCursor merge).withFleet (retryDueCut merge).fleet).actGuard (.start root 4) := by
  refine ⟨⟨.in_progress, rfl⟩, ?_⟩
  rintro ⟨_, _, status, epoch, _, _, _, known, past⟩
  have same : 0 = epoch :=
    congrArg Prod.snd (Option.some.inj (show some (.in_progress, 0) = some (status, epoch) from known))
  subst epoch
  exact (Nat.not_lt_zero _) past

private theorem dueRetryOwns (merge : OpaqueMerge.State) :
    RuleRunner.nativeDeciderOwns (retryDueCut merge).native.drain (retryDueCut merge).fleet root :=
  ⟨{ row := ⟨.in_progress, true, ⟨2, 0⟩⟩ }, rfl, rfl, rfl, rfl, rfl⟩

private theorem dueRetryUnclaimed (merge : OpaqueMerge.State) :
    (world (retryDueCut merge)).workerIdUnclaimed 4 := by
  intro issue request work recorded
  cases recorded

private theorem dueRetryNativeAllowed (merge : OpaqueMerge.State) :
    Original.permitsNativeFleet (retryDueCut merge) (.start root 4) (retryIntentFleet merge) := by
  change True ∧ True ∧ _ ∧ _ ∧ _
  exact ⟨trivial, trivial, RuleRunner.Rules.permitsEpochZero Original _ _ rfl,
    Or.inl (dueRetryOwns merge), dueRetryUnclaimed merge⟩

private theorem dueRetryIntentEdge (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (retryDueCut merge) .daemon (.gap (.fleet (.start root 4))) (retryIntentCut merge) :=
  trackedDaemon rfl rfl rfl rfl (dueRetryCore merge) (dueRetryInView merge)
    (dueRetryNativeAllowed merge) (retryIntentCapture merge)

private theorem retryIntentProtected (merge : OpaqueMerge.State) :
    (retryIntentCut merge).native.releaseDebt.issued 4 := by
  refine Or.inr ⟨rfl, 1, rfl, rfl, rfl, ?_, ?_⟩
  · have wanted := (delayedBackoffAlternationCore merge).2.2.1.1
    change (fleet (backoffReleased merge)).admission.wanted root at wanted
    exact wanted
  · have idle := (delayedBackoffAlternationCore merge).2.2.1.2.1
    change ¬ LiveOrReplacing (world (backoffReleased merge)) root at idle
    exact ⟨idle, ⟨{ row := ⟨.in_progress, true, ⟨2, 0⟩⟩ }, rfl, rfl, rfl, rfl, rfl⟩⟩

/-- Author the retry at its first due, jointly live cut. -/
theorem reopenedRoomCanAuthorDelayedRetry (merge : OpaqueMerge.State) :
    ∃ due issued, RuleRunner.Step Original (backoffReleased merge) .daemon (.gap (.fleet .tick)) due ∧
      due.fleet.now = 2 ∧
      RuleRunner.Step Original due .daemon (.gap (.fleet (.start root 4))) issued ∧
      PendingStart issued 4 ⟨root, .architect, 3⟩ ∧ issued.native.releaseDebt.issued 4 := by
  exact ⟨retryDueCut merge, retryIntentCut merge, tickEdge rfl rfl rfl rfl rfl, rfl, dueRetryIntentEdge merge,
    ⟨rfl, rfl, rfl, rfl⟩, retryIntentProtected merge⟩

#print axioms reopenedRoomCanAuthorDelayedRetry


private def retryIntentOffline (merge : OpaqueMerge.State) : OfflineWindow where
  state := disconnected (retryIntentCut merge) (grantCursor merge)
  cursor := { grantCursor merge with connected := false }
  tracks := rfl
  down := rfl
  unattached := rfl
  configured := rfl
  quiet := rfl
  live := by change OpaqueModeDrain.Process.running ≠ .crashed; decide
  active := rfl
  epoch := rfl
  others := fun _ _ => rfl

private theorem authoredRetryOffline (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (retryIntentCut merge) .daemon (.gap .disconnect) (retryIntentOffline merge).state :=
  disconnectEdge rfl rfl rfl

private theorem offlineRetryPhaseBlocksSend (w : OfflineWindow) (phase : Nat)
    (known : (phaseState w phase).fleet.starts 4 = some ⟨root, .architect, 3⟩)
    (cfg : (phaseState w phase).native.limits = some ({} : Limits))
    (after : RuleRunner.State) :
    ¬ RuleRunner.Step Original (phaseState w phase) .daemon (.gap (.fleet (.send 4))) after := by
  intro send
  obtain ⟨c, tracked⟩ := phaseGap w phase
  obtain ⟨online, live⟩ := trackedSendUsesJointWindow tracked cfg known send
  refine phaseNoOverlap w phase ⟨?_, live⟩
  intro observed bound
  cases Option.some.inj (tracked.symm.trans bound)
  exact online

/-- The already authored exact ticket has no legal send in any phase. -/
theorem authoredDelayedRetryCannotSendInCycle (merge : OpaqueMerge.State) :
    let w := retryIntentOffline merge
    RuleRunner.Step Original (retryIntentCut merge) .daemon (.gap .disconnect) w.state ∧
      ∀ phase, PendingStart (phaseState w phase) 4 ⟨root, .architect, 3⟩ ∧
        ∀ after, ¬ RuleRunner.Step Original (phaseState w phase) .daemon (.gap (.fleet (.send 4))) after := by
  let w := retryIntentOffline merge
  refine ⟨authoredRetryOffline merge, ?_⟩
  intro phase
  have pending : PendingStart (phaseState w phase) 4 ⟨root, .architect, 3⟩ := by
    rcases phase with _ | _ | _ | _ | _ <;> exact ⟨rfl, rfl, rfl, rfl⟩
  exact ⟨pending, offlineRetryPhaseBlocksSend w phase pending.1 (by
    rcases phase with _ | _ | _ | _ | _ <;> rfl)⟩

#print axioms authoredDelayedRetryCannotSendInCycle

private def retryWindows (merge : OpaqueMerge.State) : Nat → OfflineWindow
  | 0 => retryIntentOffline merge
  | n+1 => nextOffline (retryWindows merge n)

def retryTail (merge : OpaqueMerge.State) : Runner Original where
  state n := phaseState (retryWindows merge (n / 5)) (n % 5)
  owner n := phaseOwner (n % 5)
  event n := phaseEvent (retryWindows merge (n / 5)) (n % 5)
  sender _ := grantRead
  senderEvent _ := none
  valid n := by
    simp only [Nat.not_lt_zero, ite_false]
    change ComposedStep Original (phaseState (retryWindows merge (n / 5)) (n % 5)) grantRead
      (phaseOwner (n % 5)) (phaseEvent (retryWindows merge (n / 5)) (n % 5)) none
      (phaseState (retryWindows merge ((n+1) / 5)) ((n+1) % 5)) grantRead
    have step := phaseValid (retryWindows merge (n / 5)) (n % 5) (Nat.mod_lt _ (by decide))
    dsimp only at step
    by_cases boundary : n % 5 + 1 = 5
    · have div : (n+1) / 5 = n / 5 + 1 := by omega
      have rem : (n+1) % 5 = 0 := by omega
      rw [div, rem]
      exact ⟨by simpa [boundary, phaseState, retryWindows] using step.1, rfl, step.2.2⟩
    · have div : (n+1) / 5 = n / 5 := by omega
      have rem : (n+1) % 5 = n % 5 + 1 := by omega
      rw [div, rem]
      exact ⟨by simpa [boundary] using step.1, rfl, step.2.2⟩

private def retryPrefixState (merge : OpaqueMerge.State) (n : Nat) : RuleRunner.State :=
  if n ≤ 15 then backoffPrefixState merge n else
  if n = 16 then retryDueCut merge else
  if n = 17 then retryIntentCut merge else (retryIntentOffline merge).state

private def retryPrefixEvent (n : Nat) : RuleRunner.Event :=
  if n < 15 then backoffPrefixEvent n else
  if n = 15 then .gap (.fleet .tick) else
  if n = 16 then .gap (.fleet (.start root 4)) else .gap .disconnect

def retryPrefix (merge : OpaqueMerge.State) : FairContinuation.Prefix Original 18 where
  state := retryPrefixState merge
  sender := prefixSender
  owner n := (backoffPrefix merge).owner n
  event := retryPrefixEvent
  senderEvent := prefixSenderEvent
  valid n within := by
    by_cases early : n < 15
    · have before : n ≤ 15 := by omega
      have after : n+1 ≤ 15 := by omega
      simpa only [retryPrefixState, retryPrefixEvent, before, after, early, ite_true, backoffPrefix] using
        (backoffPrefix merge).valid n (by omega)
    · have last : n = 15 ∨ n = 16 ∨ n = 17 := by omega
      rcases last with rfl | rfl | rfl
      · exact ⟨tickEdge rfl rfl rfl rfl rfl, rfl, quietAllows rfl⟩
      · exact ⟨dueRetryIntentEdge merge, rfl, quietAllows rfl⟩
      · exact ⟨authoredRetryOffline merge, rfl, quietAllows rfl⟩

def authoredRetryRun (merge : OpaqueMerge.State) : Runner Original :=
  (retryPrefix merge).join (retryTail merge) rfl rfl rfl

private theorem retryTailFleetFrame (merge : OpaqueMerge.State) (n : Nat) :
    fleet ((retryTail merge).state n) = fleet (retryIntentCut merge) := by
  have window (k : Nat) : fleet (retryWindows merge k).state = fleet (retryIntentCut merge) := by
    induction k with
    | zero => rfl
    | succ k ih => exact ih
  exact (phaseKeepsFleet (retryWindows merge (n/5)) (n%5)).trans (window _)

theorem authoredRetryArchAvailability (merge : OpaqueMerge.State) (b : Boundary) :
    JointLaunchAvailability (authoredRetryRun merge) b (.architect root) := by
  intro n recurrence
  obtain ⟨m, after, offered⟩ := recurrence (max n 18) (Nat.le_max_left _ _)
  have after18 := Nat.le_trans (Nat.le_max_right n 18) after
  obtain ⟨k, rfl⟩ : ∃ k, m = 18+k := ⟨m-18, by omega⟩
  have joined : (authoredRetryRun merge).state (18+k) = (retryTail merge).state k :=
    (retryPrefix merge).joinStateAtTail (retryTail merge) rfl rfl rfl k
  have impossible : ¬ LiveOrReplacing (world ((retryTail merge).state k)) root := by
    have idle := offered.1.1.2.1
    rw [joined] at idle
    exact idle
  exfalso
  apply impossible
  change LiveOrReplacing (fleet ((retryTail merge).state k)).engine.world root
  rw [retryTailFleetFrame]
  exact ⟨4, ⟨root, .architect, .pending⟩, rfl, rfl, rfl, Or.inr rfl⟩

#print axioms authoredRetryRun
#print axioms authoredRetryArchAvailability

private theorem retryBoundary (merge : OpaqueMerge.State) (n : Nat) :
    let r := authoredRetryRun merge
    BoundaryFacts (r.owner n) (r.event n) (r.senderEvent n) := by
  let p := retryPrefix merge
  let t := retryTail merge
  change BoundaryFacts ((p.join t rfl rfl rfl).owner n) ((p.join t rfl rfl rfl).event n)
    ((p.join t rfl rfl rfl).senderEvent n)
  by_cases early : n < 18
  · have captured := (p.joinBefore t rfl rfl rfl).2 n early
    rw [captured.1, captured.2.1, captured.2.2]
    by_cases same : n < 15
    · have original := ((backoffPrefix merge).joinBefore (backoffTail merge) rfl rfl rfl).2 n (by omega)
      have old := delayedBoundary merge n
      change BoundaryFacts (((backoffPrefix merge).join (backoffTail merge) rfl rfl rfl).owner n)
        (((backoffPrefix merge).join (backoffTail merge) rfl rfl rfl).event n)
        (((backoffPrefix merge).join (backoffTail merge) rfl rfl rfl).senderEvent n) at old
      rw [original.1, original.2.1, original.2.2] at old
      simpa only [p, retryPrefix, retryPrefixEvent, same, ite_true, backoffPrefix] using old
    · have last : n = 15 ∨ n = 16 ∨ n = 17 := by omega
      rcases last with rfl | rfl | rfl
      · exact fixtureBoundary .tick
      · exact delayedExtraBoundary (.start 4)
      · exact fixtureBoundary .disconnect
  · obtain ⟨k, rfl⟩ := Nat.exists_eq_add_of_le (Nat.le_of_not_gt early)
    rw [p.joinOwnerAtTail t rfl rfl rfl k, p.joinEventAtTail t rfl rfl rfl k,
      p.joinSenderEventAtTail t rfl rfl rfl k]
    change BoundaryFacts (phaseOwner (k%5)) (phaseEvent (retryWindows merge (k/5)) (k%5)) none
    have small : k%5 < 5 := Nat.mod_lt k (by decide)
    generalize k%5 = phase at small ⊢
    rcases phase with _ | _ | _ | _ | rest
    · exact fixtureBoundary .crash
    · exact fixtureBoundary (.reconnect _)
    · exact fixtureBoundary .tick
    · exact fixtureBoundary .disconnect
    · cases rest with
      | zero => exact fixtureBoundary .boot
      | succ _ => omega

def authoredRetryInputs (merge : OpaqueMerge.State) : InputTrace :=
  FairContinuation.sampleScript (fun n => entryFor ((authoredRetryRun merge).event n)) (fun _ => true) {}

theorem authoredRetryCausal (merge : OpaqueMerge.State) :
    CausalInputs (authoredRetryRun merge) (authoredRetryInputs merge) := by
  apply sampleFixtureCausal _ (retryBoundary merge) _ rfl (by intro impossible; cases impossible)
  intro n req taken
  let p := retryPrefix merge
  let t := retryTail merge
  change (p.join t rfl rfl rfl).senderEvent n = _ at taken
  by_cases early : n < 18
  · rw [((p.joinBefore t rfl rfl rfl).2 n early).2.2] at taken
    change prefixSenderEvent n = some (.arrive req) at taken
    rcases n with _ | _ | _ | _ | _ | _ | _ | n
    all_goals first | exact ⟨rfl, (RuleRunner.SenderAction.arrive.inj (Option.some.inj taken)).symm⟩ | cases taken
  · obtain ⟨k, rfl⟩ := Nat.exists_eq_add_of_le (Nat.le_of_not_gt early)
    rw [p.joinSenderEventAtTail t rfl rfl rfl k] at taken
    cases taken

theorem authoredRetryBoot (merge : OpaqueMerge.State) : Boots (authoredRetryRun merge) := by
  refine ⟨⟨1, 1, 1, rfl⟩, ⟨.a2, rfl⟩, ?_, ?_, rfl, rfl⟩
  · intro cursor tracked
    exact (Option.some.inj tracked).symm
  · intro cursor impossible
    cases impossible

#print axioms authoredRetryCausal
#print axioms authoredRetryBoot

private theorem repairReleaseDebt (s : RuleRunner.State) (e : GapControls.Event) (next : TimedFleet.State)
    (repair : e = .disconnect ∨ ∃ mark, e = .reconnect mark) :
    (s.native.captureGap s.fleet e next).releaseDebt = s.native.releaseDebt := by
  rcases repair with rfl | ⟨_, rfl⟩ <;>
    cases cfg : s.native.limits <;>
    simp only [RuleRunner.NativeState.captureGap, cfg, RuleRunner.NativeState.afterFleet]

private theorem tickReleaseDebt (s : RuleRunner.State) (cursor : GapControls.Cursor) :
    (tickedState s cursor).native.releaseDebt = s.native.releaseDebt := by
  change (s.native.captureFleet s.fleet .tick _).releaseDebt = _
  simp only [RuleRunner.NativeState.captureFleet, RuleRunner.NativeState.captureReleaseDebtTick]

private theorem phaseReleaseDebt (w : OfflineWindow) (p : Nat) :
    (phaseState w p).native.releaseDebt = w.state.native.releaseDebt := by
  have online : (onlineState w).native.releaseDebt = w.state.native.releaseDebt :=
    repairReleaseDebt (crashState w) _ _ (Or.inr ⟨_, rfl⟩)
  have tick : (tickState w).native.releaseDebt = w.state.native.releaseDebt :=
    (tickReleaseDebt (onlineState w) (onlineCursor w)).trans online
  have lost : (lostState w).native.releaseDebt = w.state.native.releaseDebt :=
    (repairReleaseDebt (tickState w) _ _ (Or.inl rfl)).trans tick
  rcases p with _ | _ | _ | _ | _
  · rfl
  · rfl
  · exact online
  · exact tick
  · exact lost

private theorem retryTailFrame {α : Type} (merge : OpaqueMerge.State) (n : Nat)
    (read : RuleRunner.State → α)
    (frame : ∀ w p, read (phaseState w p) = read w.state)
    (recovers : ∀ w, read (recoveredState w) = read (lostState w)) :
    read ((retryTail merge).state n) = read (retryWindows merge 0).state := by
  have windows (k : Nat) : read (retryWindows merge k).state = read (retryWindows merge 0).state := by
    induction k with
    | zero => rfl
    | succ k ih =>
      let w := retryWindows merge k
      exact (recovers w).trans ((frame w 4).trans ih)
  exact (frame (retryWindows merge (n/5)) (n%5)).trans (windows _)

private theorem retryTailStarts (merge : OpaqueMerge.State) (n : Nat) :
    ((retryTail merge).state n).fleet.starts = (retryIntentCut merge).fleet.starts :=
  retryTailFrame merge n (fun s => s.fleet.starts)
    (fun w p => congrArg QuietFiles.starts (phaseFiles w p)) (fun _ => rfl)

private theorem retryTailSent (merge : OpaqueMerge.State) (n : Nat) :
    ((retryTail merge).state n).fleet.sent = (retryIntentCut merge).fleet.sent := by
  apply retryTailFrame merge n (fun s => s.fleet.sent) _ (fun _ => rfl)
  intro w p
  rcases p with _ | _ | _ | _ | _ <;> rfl

private theorem retryTailResults (merge : OpaqueMerge.State) (n : Nat) :
    ((retryTail merge).state n).fleet.results = (retryIntentCut merge).fleet.results := by
  apply retryTailFrame merge n (fun s => s.fleet.results) _ (fun _ => rfl)
  intro w p
  rcases p with _ | _ | _ | _ | _ <;> rfl

private theorem retryTailDebt (merge : OpaqueMerge.State) (n : Nat) :
    ((retryTail merge).state n).native.releaseDebt = (retryIntentCut merge).native.releaseDebt := by
  have kept := retryTailFrame merge n (fun s => s.native.releaseDebt) phaseReleaseDebt (fun _ => rfl)
  have initial : (retryWindows merge 0).state.native.releaseDebt = (retryIntentCut merge).native.releaseDebt := by
    change (disconnected (retryIntentCut merge) (grantCursor merge)).native.releaseDebt = _
    exact repairReleaseDebt (retryIntentCut merge) .disconnect _ (Or.inl rfl)
  exact kept.trans initial

theorem retryTailPendingExact (merge : OpaqueMerge.State) (n : Nat) :
    PendingStart ((retryTail merge).state n) 4 ⟨root, .architect, 3⟩ := by
  have start := congrFun (retryTailStarts merge n) 4
  have noSend := congrFun (retryTailSent merge n) 4
  have noResult := congrFun (retryTailResults merge n) 4
  refine ⟨start, noSend, noResult, ?_⟩
  change (fleet ((retryTail merge).state n)).engine.world.daemon.attempts 4 = _
  rw [retryTailFleetFrame]
  rfl

theorem authoredRetryAtFirstDue (merge : OpaqueMerge.State) (b : Boundary) :
    let r := authoredRetryRun merge
    Seen r 16 (.start root 4) ∧
      LaunchRunnable r b 16 (.architect root) ∧
      SubmittedStart r b 16 4 ⟨root, .architect, 3⟩ := by
  let r := authoredRetryRun merge
  have atDue : r.state 16 = retryDueCut merge := rfl
  have idle : ¬ LiveOrReplacing (world (retryDueCut merge)) root := by
    have idle := (delayedBackoffAlternationCore merge).2.2.1.2.1
    change ¬ LiveOrReplacing (world (backoffReleased merge)) root at idle
    exact idle
  have owed : ArchitectOwed (retryDueCut merge) root := by
    have wanted := (delayedBackoffAlternationCore merge).2.2.1.1
    change (fleet (backoffReleased merge)).admission.wanted root at wanted
    exact ⟨wanted, idle, dueRetryOwns merge⟩
  have offered : OfferedStart r b 16 root := by
    refine ⟨?_, ?_, ?_, ?_⟩
    · rwa [atDue]
    · change (fleet (r.state 16)).startsOpen
      rw [atDue]
      exact ⟨1, rfl⟩
    · rw [atDue]
      exact Nat.le_refl 2
    · rw [atDue]
      refine ⟨{ row := ⟨.in_progress, true, ⟨2, 0⟩⟩ }, rfl, rfl, ?_⟩
      intro id attempt stored exactKey notEnded _ architect
      apply idle
      refine ⟨id, attempt, stored, exactKey, architect, ?_⟩
      cases phase : attempt.phase
      · exact Or.inr rfl
      · exact Or.inl rfl
      · exact (notEnded phase).elim
  have noWait : ¬ (world (r.state 16)).openPersonWait root := by
    rw [atDue]
    rintro ⟨_, _, absent, _⟩
    cases absent
  have written : StartWritten r 16 4 ⟨root, .architect, 3⟩ := ⟨rfl, rfl, rfl⟩
  exact ⟨rfl, ⟨offered, noWait⟩, written, Or.inl ⟨rfl, offered⟩⟩

#print axioms authoredRetryAtFirstDue

private theorem authoredRetryAtTail (merge : OpaqueMerge.State) (n : Nat) :
    (authoredRetryRun merge).state (18+n) = (retryTail merge).state n :=
  (retryPrefix merge).joinStateAtTail (retryTail merge) rfl rfl rfl n

private theorem authoredRetryWriteAt (merge : OpaqueMerge.State) (n : Nat) (ticket : StartClock)
    (written : StartWritten (authoredRetryRun merge) n 4 ticket) :
    n = 16 ∧ ticket = ⟨root, .architect, 3⟩ := by
  by_cases before : n < 16
  · have empty : (timed ((authoredRetryRun merge).state (n+1))).starts 4 = none := by
      rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | rest
      all_goals first | omega | rfl
    cases empty.symm.trans written.2.1
  · by_cases after : 18 ≤ n
    · obtain ⟨k, rfl⟩ := Nat.exists_eq_add_of_le after
      have blank := written.1
      rw [authoredRetryAtTail] at blank
      cases (retryTailPendingExact merge k).1.symm.trans blank
    · have cuts : n = 16 ∨ n = 17 := by omega
      rcases cuts with rfl | rfl
      · exact ⟨rfl, Option.some.inj (written.2.1.symm.trans (by rfl))⟩
      · cases written.1

private theorem authoredRetryMode (merge : OpaqueMerge.State) :
    (project (authoredRetryRun merge) (authoredRetryInputs merge)).attemptMode 4 = 0 := by
  classical
  let observed := fun epoch => ∃ n ticket x, StartWritten (authoredRetryRun merge) n 4 ticket ∧
    (world ((authoredRetryRun merge).state n)).dispatch.issues ticket.key.issue = some x ∧ x.modeEpoch = epoch
  have zeroOnly (epoch : Nat) (got : observed epoch) : epoch = 0 := by
    obtain ⟨n, ticket, row, written, found, stamp⟩ := got
    obtain ⟨rfl, rfl⟩ := authoredRetryWriteAt merge n ticket written
    have rowEq : ({ row := ⟨.in_progress, true, ⟨2, 0⟩⟩ } : Issue) = row := Option.some.inj found
    subst row
    exact stamp.symm
  change (if h : ∃ epoch, observed epoch then some (Classical.choose h) else none).getD 0 = 0
  split
  · rename_i h
    exact zeroOnly _ (Classical.choose_spec h)
  · rfl

theorem authoredRetryLacksExactSendAvailability (merge : OpaqueMerge.State) :
    let r := authoredRetryRun merge
    let b := project r (authoredRetryInputs merge)
    let exactSend : OwedLaunch := .send 4 ⟨root, .architect, 3⟩
    (∀ n ≥ 18, LaunchRunnable r b n exactSend) ∧ ¬ JointLaunchAvailability r b exactSend := by
  let r := authoredRetryRun merge
  let b := project r (authoredRetryInputs merge)
  have available (n : Nat) (after : 18 ≤ n) : LaunchRunnable r b n (.send 4 ⟨root, .architect, 3⟩) := by
    obtain ⟨k, rfl⟩ := Nat.exists_eq_add_of_le after
    have joined := authoredRetryAtTail merge k
    have rowAt : (world (r.state (18+k))).dispatch.issues root.issue =
        some ({ row := ⟨.in_progress, true, ⟨2, 0⟩⟩ } : Issue) := by
      change (fleet (r.state (18+k))).engine.world.dispatch.issues root.issue = _
      rw [show r.state (18+k) = _ from joined, retryTailFleetFrame]
      rfl
    refine ⟨?_, ?_, ?_⟩
    · change PendingStart (r.state (18+k)) 4 _
      rw [show r.state (18+k) = _ from joined]
      exact retryTailPendingExact merge k
    · change (fleet (r.state (18+k))).startsOpen
      rw [show r.state (18+k) = _ from joined, retryTailFleetFrame]
      exact ⟨1, rfl⟩
    · rintro (notCurrent | ⟨row, found, differs⟩ | ⟨issue, cancelled⟩)
      · exact notCurrent ⟨_, rowAt, rfl, Or.inl rfl⟩
      · rw [rowAt] at found
        cases Option.some.inj found
        exact differs (authoredRetryMode merge).symm
      · change r.event (18+k) = .drain (.cancelStart issue 4) at cancelled
        rw [show r.event (18+k) = _ from (retryPrefix merge).joinEventAtTail (retryTail merge) rfl rfl rfl k] at cancelled
        change phaseEvent _ (k%5) = _ at cancelled
        generalize k%5 = phase at cancelled
        rcases phase with _ | _ | _ | _ | _ <;> cases cancelled
  refine ⟨available, ?_⟩
  intro joint
  obtain ⟨m, after, _, connected, live⟩ :=
    joint 18 (fun k late => ⟨k, Nat.le_refl _, available k late⟩) 18 (Nat.le_refl _)
  obtain ⟨k, rfl⟩ := Nat.exists_eq_add_of_le after
  rw [authoredRetryAtTail] at connected live
  exact phaseNoOverlap (retryWindows merge (k/5)) (k%5) ⟨connected, live⟩

#print axioms authoredRetryLacksExactSendAvailability

theorem authoredRetryHasNoSend (merge : OpaqueMerge.State) (n id : Nat) (late : 15 ≤ n) :
    ¬ Seen (authoredRetryRun merge) n (.send id) := by
  intro seen
  let r := authoredRetryRun merge
  change timedEvent (r.event n) = _ at seen
  by_cases before : n < 18
  · have localEvent : r.event n = retryPrefixEvent n :=
      ((retryPrefix merge).joinBefore (retryTail merge) rfl rfl rfl).2 n before |>.2.1
    rw [localEvent] at seen
    have last : n = 15 ∨ n = 16 ∨ n = 17 := by omega
    rcases last with rfl | rfl | rfl <;> cases seen
  · obtain ⟨k, rfl⟩ := Nat.exists_eq_add_of_le (Nat.le_of_not_gt before)
    have event : r.event (18+k) = (retryTail merge).event k :=
      (retryPrefix merge).joinEventAtTail (retryTail merge) rfl rfl rfl k
    rw [event] at seen
    change timedEvent (phaseEvent _ (k%5)) = _ at seen
    generalize k%5 = phase at seen
    rcases phase with _ | _ | _ | _ | _ <;> cases seen

#print axioms retryTailPendingExact
#print axioms authoredRetryHasNoSend

private theorem authoredRetryNeverClears (merge : OpaqueMerge.State) (n : Nat) (late : 15 ≤ n) :
    ¬ delayedClear (authoredRetryRun merge) n := by
  let r := authoredRetryRun merge
  let row : Issue := { row := ⟨.in_progress, true, ⟨2, 0⟩⟩ }
  have initial : (world (r.state 15)).dispatch.issues root.issue = some row := rfl
  have present : (world (r.state n)).dispatch.issues root.issue = some row := by
    by_cases early : n < 18
    · have casesN : n = 15 ∨ n = 16 ∨ n = 17 := by omega
      rcases casesN with rfl | rfl | rfl <;> rfl
    · obtain ⟨k, rfl⟩ := Nat.exists_eq_add_of_le (Nat.le_of_not_gt early)
      have state : r.state (18+k) = (retryTail merge).state k :=
        (retryPrefix merge).joinStateAtTail (retryTail merge) rfl rfl rfl k
      rw [state]
      change (fleet ((retryTail merge).state k)).engine.world.dispatch.issues root.issue = _
      rw [retryTailFleetFrame]
      rfl
  have intents : ∀ id, (world (r.state n)).dispatch.personAsks id = none := by
    intro id
    by_cases early : n < 18
    · have casesN : n = 15 ∨ n = 16 ∨ n = 17 := by omega
      rcases casesN with rfl | rfl | rfl <;> rfl
    · obtain ⟨k, rfl⟩ := Nat.exists_eq_add_of_le (Nat.le_of_not_gt early)
      have state : r.state (18+k) = (retryTail merge).state k :=
        (retryPrefix merge).joinStateAtTail (retryTail merge) rfl rfl rfl k
      rw [state]
      change (fleet ((retryTail merge).state k)).engine.world.dispatch.personAsks id = _
      rw [retryTailFleetFrame]
      rfl
  intro cleared
  rcases cleared with (⟨x, found, replaced⟩ | ⟨x, y, start, found, changed⟩) | ⟨id, ask, _, intent, _⟩
  · rw [present] at found
    cases Option.some.inj found
    rcases replaced with closed | ⟨_, stopped, _⟩ | different
    · cases closed
    · cases stopped
    · exact different rfl
  · rw [initial] at start
    rw [present] at found
    cases Option.some.inj start
    cases Option.some.inj found
    exact changed rfl
  · rw [intents] at intent
    cases intent

private theorem authoredRetryStateAtRelease (merge : OpaqueMerge.State) :
    (authoredRetryRun merge).state 15 = backoffReleased merge := rfl

private theorem authoredRetrySawRelease (merge : OpaqueMerge.State) :
    Seen (authoredRetryRun merge) 14 (.finishRelease 1) := rfl

private theorem authoredRetryOwedAtRelease (merge : OpaqueMerge.State) :
    ArchitectOwed ((authoredRetryRun merge).state 15) root := by
  rw [authoredRetryStateAtRelease]
  have owed := (delayedBackoffAlternationCore merge).2.2.1
  change ArchitectOwed (backoffReleased merge) root at owed
  exact owed

private theorem authoredRetryLateAtRelease (merge : OpaqueMerge.State) :
    (timed ((authoredRetryRun merge).state 15)).now <
      ((fleet ((authoredRetryRun merge).state 15)).engine.retries root |>.getD {}).nextAt := by
  rw [authoredRetryStateAtRelease]
  change 1 < 2
  decide

/-- Even with availability for authoring, this exact release continuation
cannot clear the debt or send any architect ticket after reopening. -/
theorem authoredRetryViolatesDelayedContinuation (merge : OpaqueMerge.State) (b : Boundary) :
    let r := authoredRetryRun merge
    Seen r 14 (.finishRelease 1) ∧ (fleet (r.state 15)).release = .ready 1 ∧ ArchitectOwed (r.state 15) root ∧
    (timed (r.state 15)).now < ((fleet (r.state 15)).engine.retries root |>.getD {}).nextAt ∧
    JointLaunchAvailability r b (.architect root) ∧
    (∀ n ≥ 15, ¬ delayedClear r n) ∧ (∀ n ≥ 15, ∀ id, ¬ StartSent r n id root) := by
  exact ⟨authoredRetrySawRelease merge, (by rw [authoredRetryStateAtRelease]; rfl),
    authoredRetryOwedAtRelease merge, authoredRetryLateAtRelease merge,
    authoredRetryArchAvailability merge b, authoredRetryNeverClears merge,
    fun n late id sent => authoredRetryHasNoSend merge n id late sent.1⟩

#print axioms authoredRetryViolatesDelayedContinuation

theorem authoredRetryFailsReleaseGap (merge : OpaqueMerge.State) (b : Boundary) :
    ¬ ReleaseGap (authoredRetryRun merge) b := by
  obtain ⟨seen, ready, owed, late, available, noClear, noSend⟩ :=
    authoredRetryViolatesDelayedContinuation merge b
  intro claimed
  rcases ((claimed.2 14 1 seen ready).1 root owed).2 late with
    ⟨m, later, cleared, _⟩ | ⟨begin, later, _, _, _, continuation⟩
  · exact noClear m later cleared
  · obtain ⟨m, after, _, cleared | started⟩ := continuation available
    · exact noClear m (Nat.le_trans later after) cleared
    · obtain ⟨_, id, _, _, _, _, _, _, sent⟩ := started
      exact noSend m (Nat.le_trans later after) id sent

#print axioms authoredRetryFailsReleaseGap

theorem retryTailNoRunning (merge : OpaqueMerge.State) (n id : Nat) (attempt : Attempt)
    (known : (world ((retryTail merge).state n)).daemon.attempts id = some attempt) :
    attempt.key = root ∧ attempt.phase ≠ .running := by
  change (fleet ((retryTail merge).state n)).engine.world.daemon.attempts id = _ at known
  rw [retryTailFleetFrame] at known
  change put (put (put (fun _ : SessionId => (none : Option Attempt)) 3 (some ⟨root, .architect, .pending⟩))
    3 (some ⟨root, .architect, .ended⟩)) 4 (some ⟨root, .architect, .pending⟩) id = some attempt at known
  by_cases retry : id = 4
  · subst id
    have exactAttempt : (⟨root, .architect, .pending⟩ : Attempt) = attempt := Option.some.inj known
    subst attempt
    exact ⟨rfl, by intro impossible; cases impossible⟩
  · by_cases old : id = 3
    · subst id
      have exactAttempt : (⟨root, .architect, .ended⟩ : Attempt) = attempt := Option.some.inj known
      subst attempt
      exact ⟨rfl, by intro impossible; cases impossible⟩
    · simp [put, retry, old] at known

theorem retryTailPendingId (merge : OpaqueMerge.State) (n id : Nat) (ticket : StartClock)
    (pending : ((retryTail merge).state n).fleet.pending id ticket) : id = 4 := by
  have starts := retryTailStarts merge n
  have results := retryTailResults merge n
  by_cases retry : id = 4
  · exact retry
  · by_cases old : id = 3
    · subst id
      have result : ((retryTail merge).state n).fleet.results 3 = some (.timedOut 1) := congrFun results 3
      cases result.symm.trans pending.2.1
    · have missing : ((retryTail merge).state n).fleet.starts id = none := by
        rw [starts]
        change put (put (fun _ => none) 3 _) 4 _ id = none
        simp only [put, ite_eq_right retry, ite_eq_right old]
      cases missing.symm.trans pending.1

theorem retryTailProtected (merge : OpaqueMerge.State) (n : Nat) :
    ((retryTail merge).state n).native.releaseDebt.issued 4 := by
  rw [retryTailDebt]
  exact retryIntentProtected merge

theorem retryTailHasGap (merge : OpaqueMerge.State) (n : Nat) :
    ∃ c, ((retryTail merge).state n).gap = some c :=
  phaseGap (retryWindows merge (n/5)) (n%5)

theorem retryTailConfigured (merge : OpaqueMerge.State) (n : Nat) :
    ((retryTail merge).state n).native.limits = some ({} : Limits) := by
  let w := retryWindows merge (n/5)
  let phase := n%5
  change (phaseState w phase).native.limits = _
  have windows (k : Nat) : (retryWindows merge k).state.native.limits = some ({} : Limits) := by
    induction k with
    | zero => rfl
    | succ k ih =>
      change ((tickState (retryWindows merge k)).native.captureGap _ _ _).limits = _
      rw [RuleRunner.NativeState.captureGapKeepsLimits]
      change (onlineState (retryWindows merge k)).native.limits = _
      rw [onlineLimits]
      exact ih
  have core := windows (n/5)
  rcases phase with _ | _ | _ | _ | _
  · exact core
  · exact core
  · exact (onlineLimits w).trans core
  · exact (onlineLimits w).trans core
  · exact (RuleRunner.NativeState.captureGapKeepsLimits _ _ _ _).trans ((onlineLimits w).trans core)

theorem retryTailNoExactSend (merge : OpaqueMerge.State) (n : Nat) {p t}
    (actual : RuleRunner.Step Original ((retryTail merge).state n) p (.gap (.fleet (.send 4))) t) : False := by
  have daemon : p = .daemon := by
    cases actual
    cases ‹GapControls.Step _ _ _ _ _›
    cases ‹TimedFleet.Step _ _ _ _›
    rfl
  subst p
  exact offlineRetryPhaseBlocksSend (retryWindows merge (n/5)) (n%5)
    (retryTailPendingExact merge n).1 (retryTailConfigured merge n) t actual

#print axioms retryTailConfigured

#print axioms retryTailNoRunning
#print axioms retryTailPendingId
#print axioms retryTailProtected
#print axioms retryTailNoExactSend

private theorem retryTailFiles (merge : OpaqueMerge.State) (n : Nat) :
    quietFiles ((retryTail merge).state n) = quietFiles (retryIntentCut merge) := by
  have window (k : Nat) : quietFiles (retryWindows merge k).state = quietFiles (retryIntentCut merge) := by
    induction k with
    | zero => exact quietGapFiles (retryIntentCut merge) .disconnect _ (Or.inl rfl) rfl
    | succ k ih => exact (phaseFiles (retryWindows merge k) 4).trans ih
  exact (phaseFiles (retryWindows merge (n/5)) (n%5)).trans (window _)

theorem authoredRetryFleetFrame (merge : OpaqueMerge.State) (n : Nat) :
    fleet ((retryTail merge).state n) = fleet (retryIntentCut merge) := retryTailFleetFrame merge n

def retryFleet (merge : OpaqueMerge.State) : Fleet.State := fleet (retryIntentCut merge)

private theorem retryTailActive (merge : OpaqueMerge.State) (n i : Nat) :
    ∃ mode, (((retryTail merge).state n).native.drain.ledger ((retryTail merge).state n).fleet i).phase = .active mode :=
  phaseAlwaysActive (retryWindows merge (n/5)) (n%5) i

theorem retryTailUnattached (merge : OpaqueMerge.State) (n : Nat) : ((retryTail merge).state n).modeIssue = none := by
  let w := retryWindows merge (n/5)
  let phase := n%5
  change (phaseState w phase).modeIssue = none
  rcases phase with _ | _ | _ | _ | _ <;> exact w.unattached

private theorem retryTailNoDrain (merge : OpaqueMerge.State) (n i : Nat) :
    ¬ NativeDrain.InDrain ((retryTail merge).state n).native.drain ((retryTail merge).state n).fleet i := by
  obtain ⟨_, active⟩ := retryTailActive merge n i
  rintro ⟨_, _, _, drain⟩
  cases active.symm.trans drain

theorem retryTailClockRuns (merge : OpaqueMerge.State) : ClockRuns (retryTail merge) := by
  have atWindow (k : Nat) : (timed (retryWindows merge k).state).now = 2 + k := by
    induction k with
    | zero => rfl
    | succ k ih =>
      change (timed (retryWindows merge k).state).now + 1 = 2 + (k+1)
      omega
  intro n due
  refine ⟨5 * (n + due), by omega, ?_⟩
  change due ≤ (timed (phaseState (retryWindows merge (5 * (n+due) / 5)) ((5 * (n+due)) % 5))).now
  rw [show 5 * (n+due) / 5 = n+due by omega, show (5 * (n+due)) % 5 = 0 by omega]
  change due ≤ (timed (retryWindows merge (n+due)).state).now
  rw [atWindow]
  omega

private theorem retryTailRecoveryCadence (merge : OpaqueMerge.State) :
    (∀ n, ∃ m ≥ n, (retryTail merge).owner m = .daemon ∧
      ∃ mark, (retryTail merge).event m = .gap (.reconnect mark)) ∧
    (∀ n, ∃ m ≥ n, (retryTail merge).owner m = .dispatch ∧
      (retryTail merge).event m = .drain (.boot 0)) := by
  constructor
  · intro n
    refine ⟨5*n+1, by omega, ?_, (downCursor (retryWindows merge n)).published, ?_⟩
    · change phaseOwner ((5*n+1)%5) = _
      rw [show (5*n+1)%5 = 1 by omega]
      rfl
    · change phaseEvent (retryWindows merge ((5*n+1)/5)) ((5*n+1)%5) = _
      rw [show (5*n+1)/5 = n by omega, show (5*n+1)%5 = 1 by omega]
      rfl
  · intro n
    refine ⟨5*n+4, by omega, ?_, ?_⟩
    · change phaseOwner ((5*n+4)%5) = _
      rw [show (5*n+4)%5 = 4 by omega]
      rfl
    · change phaseEvent (retryWindows merge ((5*n+4)/5)) ((5*n+4)%5) = _
      rw [show (5*n+4)/5 = n by omega, show (5*n+4)%5 = 4 by omega]
      rfl

theorem retryTailScopedServices (merge : OpaqueMerge.State) {selects}
    (need : FairContinuation.ScopedNeed selects) : ServicesAt (retryTail merge) .dispatch selects := by
  intro n recurring
  obtain ⟨m, _, e, _, selected, move, _⟩ := recurring n (Nat.le_refl _)
  let s := (retryTail merge).state m
  have policy : (retryTail merge).policy m = Original := by simp [Runner.policy]
  rw [policy] at move
  exfalso
  cases need with
  | conclusion i ep =>
    change (∃ target, e = .drain (.finishSwitch i ep target)) ∨ e = .drain (.abortSwitch i ep) ∨
      (s.modeIssue = some i ∧ _) at selected
    rcases selected with ⟨target, exactEvent⟩ | exactEvent | ⟨bound, _⟩
    · exact noStepWithoutDrain (retryTailActive merge m i) (Or.inl ⟨target, exactEvent⟩) move
    · exact noStepWithoutDrain (retryTailActive merge m i) (Or.inr exactEvent) move
    · cases (retryTailUnattached merge m).symm.trans bound
  | nativeDisposition i ep addr source =>
    obtain ⟨⟨_, _, draining⟩, _⟩ := selected
    obtain ⟨_, active⟩ := retryTailActive merge m i
    cases active.symm.trans draining
  | attachedDisposition i ep source =>
    cases (retryTailUnattached merge m).symm.trans selected.1
  | dutyDisposition i ep duty =>
    obtain ⟨record, _, allowed⟩ := selected
    obtain ⟨_, _, _, _, _, draining, _⟩ := allowed
    obtain ⟨_, active⟩ := retryTailActive merge m i
    cases active.symm.trans draining
  | rejectDecision obligation decision =>
    obtain ⟨guard, _⟩ := selected
    obtain ⟨owed, row, known, _⟩ := guard.1
    change (fleet s).engine.world.dispatch.obligations obligation = some owed at known
    rw [retryTailFleetFrame] at known
    cases known

theorem retryTailReleaseOperator (merge : OpaqueMerge.State) : ReleaseOperatorService (retryTail merge) := by
  intro n ep active _
  have ready : (fleet ((retryTail merge).state n)).release = .ready 1 := by rw [retryTailFleetFrame]; rfl
  cases ready.symm.trans active

theorem retryPrefixCarriesRelease (merge : OpaqueMerge.State) : (retryPrefix merge).ReleaseCarry := by
  intro n within episode active waiting
  rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | rest
  all_goals first
    | solve | omega
    | solve | cases active
    | solve | cases active; cases waiting
    | cases active; exact Or.inl ⟨13, by decide, by decide, rfl, rfl⟩

#print axioms authoredRetryFleetFrame
#print axioms retryFleet
#print axioms retryTailClockRuns
#print axioms retryTailScopedServices
#print axioms retryTailReleaseOperator
#print axioms retryPrefixCarriesRelease

private theorem retryAbsentService {p selects} (merge : OpaqueMerge.State)
    (unavailable : ∀ n e t, selects e → RuleRunner.Step Original ((retryTail merge).state n) p e t → False) :
    Services (retryTail merge) p selects := by
  intro n recurring
  obtain ⟨m, _, e, t, selected, step, _⟩ := recurring n (Nat.le_refl _)
  have policy : (retryTail merge).policy m = Original := by simp [Runner.policy]
  rw [policy] at step
  exact (unavailable m e t selected step).elim

private theorem retryRequestService (merge : OpaqueMerge.State) (p : Part) (e : RequestTransport.Event) :
    Services (retryTail merge) p (· = .request e) := by
  apply retryAbsentService merge
  rintro n _ _ rfl step
  have absent : ((retryTail merge).state n).request = none :=
    congrArg QuietFiles.request (retryTailFiles merge n)
  cases step
  expose_names
  cases absent.symm.trans tracked

private theorem retryDrainBoot (merge : OpaqueMerge.State) (issue : Nat) :
    Services (retryTail merge) .dispatch (· = .drain (.boot issue)) := by
  intro n recurring
  by_cases rootIssue : issue = 0
  · subst issue
    exact (retryTailRecoveryCadence merge).2 n
  · obtain ⟨m, _, e, t, label, step, _⟩ := recurring n (Nat.le_refl _)
    subst e
    have running := phaseOtherProcess (retryWindows merge (m/5)) (m%5) issue rootIssue
    have crashed : (((retryTail merge).state m).native.drain.ledger ((retryTail merge).state m).fleet issue).process = .crashed := by
      cases step
      cases ‹NativeDrain.Step _ _ _ _ _ _›
      assumption
    exact False.elim (by have bad := running.symm.trans crashed; cases bad)

private theorem retryArchitectService (merge : OpaqueMerge.State) (key : EscalationKey) :
    Services (retryTail merge) .daemon (fun label => ∃ id, timedEvent label = some (.start key id)) := by
  apply retryAbsentService merge
  rintro n e t ⟨id, seen⟩ step
  let w := retryWindows merge (n/5)
  let phase := n%5
  let s := (retryTail merge).state n
  obtain ⟨cursor, tracked⟩ := phaseGap w phase
  have route : e = .gap (.fleet (.start key id)) := by
    rcases architectStartRoute seen with rfl | label
    · cases step <;>
        (have absent : s.gap = none := by assumption
         cases tracked.symm.trans absent)
    · exact label
  subst e
  obtain ⟨online, live, row, found⟩ :=
    trackedArchitectUsesJointWindow tracked (retryTailConfigured merge n) step
  have onlyRoot : key.issue = 0 := by
    change (fleet s).engine.world.dispatch.issues key.issue = some row at found
    rw [show fleet s = fleet (retryIntentCut merge) from retryTailFleetFrame merge n] at found
    by_cases rootIssue : key.issue = 0
    · exact rootIssue
    · change (put (put (fun _ => none) 0 _) 0 _) key.issue = some row at found
      simp [put, rootIssue] at found
  have allOnline : ∀ c, s.gap = some c → c.connected = true := by
    intro c exactCursor
    cases Option.some.inj (tracked.symm.trans exactCursor)
    exact online
  exact phaseNoOverlap w phase ⟨allOnline, by rw [← onlyRoot]; exact live⟩

theorem retryTailSenderServices (merge : OpaqueMerge.State) (p : Part) (action : RuleRunner.SenderAction) :
    SenderService (retryTail merge) p action := by
  intro n recurring
  obtain ⟨m, _, next, step, _⟩ := recurring n (Nat.le_refl _)
  let s := (retryTail merge).state m
  change RuleRunner.SenderStep s grantRead p action next at step
  have recordedGrant (req : RuleRunner.RequestRef) (known : RuleRunner.RequestRecorded s req) : req = grantRef := by
    cases req with
    | grant id =>
      change (fleet s).grants id ≠ none at known
      rw [show fleet s = fleet (retryIntentCut merge) from retryTailFleetFrame merge m] at known
      by_cases exactId : id = 3
      · subst id; rfl
      · change put (fun _ => none) 3 _ id ≠ none at known
        exact (known (by simp [put, exactId])).elim
    | work id =>
      change (fleet s).workRequests id ≠ none at known
      rw [show fleet s = fleet (retryIntentCut merge) from retryTailFleetFrame merge m] at known
      exact (known rfl).elim
    | terminal id =>
      change (fleet s).finalRequests id ≠ none at known
      rw [show fleet s = fleet (retryIntentCut merge) from retryTailFleetFrame merge m] at known
      exact (known rfl).elim
    | parent id =>
      change (fleet s).engine.pending id ≠ none at known
      rw [show fleet s = fleet (retryIntentCut merge) from retryTailFleetFrame merge m] at known
      exact (known rfl).elim
  have blocked (req : RuleRunner.RequestRef) (known : RuleRunner.RequestRecorded s req)
      (blank : grantRead.reply req = none) : False := by
    have same := recordedGrant req known
    subst req
    cases blank
  cases step <;> first
  | exact (blocked _ (by assumption) (by assumption)).elim
  | (have absent := settledAtGrant ‹RuleRunner.RequestRef›
     have impossible : none = some () := absent.symm.trans ‹grantRead.offered _ = some ()›
     cases impossible)

theorem retryTailDutyServices (merge : OpaqueMerge.State) (duty : NativeDuties.Duty) (id : SessionId) :
    DutyService (retryTail merge) duty id := by
  intro n recurring
  obtain ⟨m, _, ⟨_, _, _, step, _⟩, _⟩ := recurring n (Nat.le_refl _)
  obtain ⟨_, _, key, _, _, reader, _, _, after, _⟩ := step.deliveryExactly
  have worldAfter := (congrArg NativeDuties.world after).trans
    (NativeDuties.deliver_current ((retryTail merge).state m).fleet duty id)
  rw [worldAfter] at reader
  exact ((retryTailNoRunning merge m id ⟨key, .architect, .running⟩ reader.2).2 rfl).elim

private theorem retryTailCurrentEpoch (merge : OpaqueMerge.State) (n id : Nat) (attempt : Attempt) (row : Issue)
    (known : (world ((retryTail merge).state n)).daemon.attempts id = some attempt)
    (current : (world ((retryTail merge).state n)).dispatch.issues attempt.key.issue = some row) :
    attempt.key.epoch = row.row.basis.epoch := by
  have sameKey := (retryTailNoRunning merge n id attempt known).1
  change (fleet ((retryTail merge).state n)).engine.world.dispatch.issues attempt.key.issue = _ at current
  rw [sameKey, retryTailFleetFrame] at current
  have exactRow : ({ row := ⟨.in_progress, true, ⟨2, 0⟩⟩ } : Issue) = row := Option.some.inj current
  subst row
  rw [sameKey]
  rfl

private theorem quietChoiceFrame {s t : RuleRunner.State} (same : quietFiles s = quietFiles t) :
    s.native.choice = t.native.choice :=
  congrArg QuietFiles.choice same

private theorem retryTailNoCandidate (merge : OpaqueMerge.State) (n : Nat) (key : EscalationKey) (owed : Nat)
    (found : ((retryTail merge).state n).native.choice.candidate key owed) : False := by
  rw [quietChoiceFrame (retryTailFiles merge n)] at found
  exact releasedHasNoCandidate merge key owed found

private theorem retryWorkerReaderAbsent (merge : OpaqueMerge.State) (n id : Nat) (key : EscalationKey)
    (known : (world ((retryTail merge).state n)).daemon.attempts id = some ⟨key, .worker, .running⟩) : False :=
  (retryTailNoRunning merge n id _ known).2 rfl

theorem retryTailNativeServices (merge : OpaqueMerge.State)
    (timedService : ∀ {p selects}, (∀ label, selects label →
      ∃ e, timedEvent label = some e ∧
        (DaemonHandler e ∨ DispatchHandler e ∨ (∃ id, e = .base (.engine (.engine (.commitAsk id)))) ∨
          (∃ id duty, e = .base (.work (.enqueue id duty))))) →
      Services (retryTail merge) p selects)
    {p selects} (need : FairContinuation.NativeNeed p selects) : Services (retryTail merge) p selects := by
  cases need with
  | daemonTimed event tag => exact timedService (fun _ selected => ⟨event, selected, Or.inl tag⟩)
  | dispatchTimed event tag => exact timedService (fun _ selected => ⟨event, selected, Or.inr (Or.inl tag)⟩)
  | start key => exact retryArchitectService merge key
  | enqueue duty => exact timedService (by rintro _ ⟨id, e⟩; exact ⟨_, e, Or.inr (Or.inr (Or.inr ⟨id, duty, rfl⟩))⟩)
  | commitAsk id => exact timedService (fun _ e => ⟨_, e, Or.inr (Or.inr (Or.inl ⟨id, rfl⟩))⟩)
  | reconnect => exact fun n _ => (retryTailRecoveryCadence merge).1 n
  | drainBoot i => exact retryDrainBoot merge i
  | retry id => exact retryRequestService merge .daemon (.retry id)
  | receive id => exact retryRequestService merge .daemon (.receive id)
  | publishReply id => exact retryRequestService merge .dispatch (.publish id)
  | expire id =>
    apply retryAbsentService merge
    rintro n _ _ rfl move
    cases move
    have same := retryTailPendingId merge n id _ (by assumption)
    subst id
    exact (‹((retryTail merge).state n).native.releasePending 4 = none ∧ ¬ _›).2 (retryTailProtected merge n)
  | attachedBoot =>
    apply retryAbsentService merge
    rintro n _ _ rfl move
    cases move
    cases (retryTailUnattached merge n).symm.trans (by assumption : _ = some _)
  | recoverReady id | retireReady id =>
    apply retryAbsentService merge
    rintro n _ _ rfl move
    have absent : ((retryTail merge).state n).native.savedReady id = none :=
      congrArg (fun f : QuietFiles => f.saved id) (retryTailFiles merge n)
    cases move
    cases absent.symm.trans (by assumption : _ = some _)
  | cancel i id | authorizeCancel i id =>
    apply retryAbsentService merge
    rintro n _ _ rfl move
    cases move
    cases ‹NativeDrain.Step _ _ _ _ _ _›
    exact retryTailNoDrain merge n i (by assumption)
  | choice key =>
    apply retryAbsentService merge
    rintro n _ _ ⟨owed, rfl⟩ move
    have noCandidate := retryTailNoCandidate merge n key owed
    cases move
    exact noCandidate (by assumption)
  | workerDue id since | workerExhaust id =>
    apply retryAbsentService merge
    rintro n _ _ rfl move
    cases move
    cases ‹NativeWorker.Step _ _ _ _ _ _ _ _ _›
    exact retryWorkerReaderAbsent merge n id _ (by assumption)
  | workerSource id since =>
    apply retryAbsentService merge
    rintro n _ _ ⟨owed, rfl⟩ move
    cases move
    cases ‹WorkerDueSource.Step _ _ _ _ _ _ _›
    exact retryWorkerReaderAbsent merge n id _ (by assumption)
  | retire id =>
    apply retryAbsentService merge
    rintro n _ _ rfl move
    obtain ⟨_, attempt, row, known, current, older, _, _⟩ := move.retireOlderEffect
    rcases older with epoch | stale
    · exact Nat.lt_irrefl _ (retryTailCurrentEpoch merge n id attempt row known current ▸ epoch)
    · exact (retryTailNoRunning merge n id attempt known).2 stale.2.1
  | endObsolete id =>
    apply retryAbsentService merge
    rintro n _ _ rfl move
    cases move
    cases ‹GapControls.Step _ _ _ _ _›
    obtain ⟨attempt, _, _, actual, _, running, _, _⟩ := ‹(GapControls.Cursor.withFleet _ _).olderAttempt _ id›
    exact (retryTailNoRunning merge n id attempt actual).2 running
  | silent owed id =>
    apply retryAbsentService merge
    rintro n _ _ rfl move
    cases move
    obtain ⟨_, actual⟩ := ‹(world _).currentArchitect _ id›
    exact (retryTailNoRunning merge n id _ actual).2 rfl
  | finalized key outcome =>
    apply retryAbsentService merge
    rintro n _ _ ⟨owed, rfl⟩ move
    have absent : (((retryTail merge).state n).native.finalization.outcomes key) = none :=
      congrArg (fun f : QuietFiles => f.finalization.outcomes key) (retryTailFiles merge n)
    cases move
    · cases ‹NativeDuties.Step _ _ _ _ _ _ _ _›
      cases ‹NativeFinalization.Step _ _ _ _ _ _›
      cases absent.symm.trans (by assumption)
    · simp [RuleRunner.Rules.creditsWrongDelivery] at *
    · contradiction
  | publishFinal key outcome =>
    apply retryAbsentService merge
    rintro n _ _ rfl move
    have absent : (((retryTail merge).state n).native.finalization.recorded key) = none :=
      congrArg (fun f : QuietFiles => f.finalization.recorded key) (retryTailFiles merge n)
    cases move
    cases ‹NativeFinalization.StepWith _ _ _ _ _ _ _›
    cases absent.symm.trans (by assumption)
  | session id sequence =>
    apply retryAbsentService merge
    rintro n _ _ ⟨owed, rfl⟩ move
    have absent : (((retryTail merge).state n).native.duties.failures id) = none :=
      congrArg (fun files : QuietFiles => files.duties.failures id) (retryTailFiles merge n)
    cases move
    cases ‹NativeDuties.Step _ _ _ _ _ _ _ _›
    cases absent.symm.trans (by assumption)

#print axioms retryTailSenderServices
#print axioms retryTailDutyServices
#print axioms retryTailNativeServices




#print axioms alternatingPrefix
#print axioms alternatingPrefixCarriesRelease
#print axioms alternatingSettledTail

#print axioms alternatingScheduleFair
#print axioms alternatingTailServiceCadence
#print axioms alternatingRecoveryTail
#print axioms alternatingTailFacts

#print axioms trackedReleaseAlternation
#print axioms trackedGrantPrefix
#print axioms trackedReleasePrefix

end Engine.V7.Contracts.Proofs.R9A
