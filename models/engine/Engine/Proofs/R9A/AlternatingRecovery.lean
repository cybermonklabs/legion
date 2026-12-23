import Engine.Contracts
import Engine.NativeDrainControls
import Engine.Proofs.FairContinuation.All
import Engine.Proofs.R9A.ReleaseGapGates
import Engine.Proofs.R9A.AuthoredStart
import Engine.Proofs.R12a.WorkerLaunch
import Engine.Proofs.R9A.WorkerEnable
import Engine.Proofs.R9A.StartStampOrigin
import Engine.Proofs.R9A.CurrentRunFrame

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
  | .gap (.fleet (.base (.terminal (.submit id)))) =>
    some (.agent (.base (.terminal (.submit id))))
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
  agentRecorded : ∀ e, tag = none → p = .agent → timedEvent event = some e → entryFor event = some (.agent e)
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

private theorem sampledCausalInputs (r : Runner Original)
    (fact : ∀ n, BoundaryFacts (r.owner n) (r.event n) (r.senderEvent n))
    (cfg : (r.state 0).native.limits = some {})
    (reply : ∀ n req, r.senderEvent n = some (.arrive req) → RuleRunner.DurableReply (r.state n) req ≠ none) :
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
  · intro n e tag byAgent actual
    rw [atEntry]
    exact (fact n).agentRecorded e tag byAgent actual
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
  · exact cfg
  · intro n id ready
    exact ((fact n).noReady id).2 ready |>.elim
  · intro n stop raw
    exact ((fact n).noStopFeed stop).2 raw |>.elim
  · intro n req accepted
    rw [atEntry] at accepted
    exact ⟨n, Nat.le_refl _, reply n req ((fact n).arrivedOnly req accepted)⟩

/-- The constructed tape consumes exactly its raw events, including each
disconnect in the tail and the grant arrival in the prefix. -/
theorem alternatingCausalInputs (merge : OpaqueMerge.State) :
    CausalInputs (joinedAlternation merge) (alternatingInputs merge) := by
  apply sampledCausalInputs _ (fun n => fixtureBoundary (joinedFixtureLabel merge n)) rfl
  intro n req accepted
  obtain ⟨rfl, rfl⟩ := arrivedGrantAtFive merge accepted
  intro impossible
  cases impossible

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
  workerCancellations : Table SessionId NativeDrain.WorkerCancellation

private def quietFiles (s : RuleRunner.State) : QuietFiles :=
  ⟨s.request, s.fleet.starts, s.native.savedReady, s.native.duties, s.native.finalization, s.native.choice,
    s.native.drain.workerCancellations⟩

private theorem quietGapFiles (s : RuleRunner.State) (e : GapControls.Event) (g : GapControls.State)
    (direct : e = .disconnect ∨ ∃ mark, e = .reconnect mark) (starts : g.fleet.starts = s.fleet.starts) :
    quietFiles (gapState s e g) = quietFiles s := by
  rcases direct with rfl | ⟨_, rfl⟩ <;> cases cfg : s.native.limits <;>
    simp [quietFiles, gapState, RuleRunner.NativeState.captureGap, RuleRunner.NativeState.afterFleet, cfg, starts]

private theorem quietTickFiles (s : RuleRunner.State) (c : GapControls.Cursor) :
    quietFiles (tickedState s c) = quietFiles s := by
  cases cfg : s.native.limits <;>
    simp [quietFiles, tickedState, trackedFleet, RuleRunner.NativeState.captureFleet,
      RuleRunner.NativeState.afterFleet, NativeChoice.observesFleet, NativeDuties.State.captureFleet,
      NativeDrain.State.afterFleet, cfg]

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

theorem alternatingNoWorkerCancellation (merge : OpaqueMerge.State) (n attempt : Nat) :
    ((alternatingSettledTail merge).state n).native.drain.workerCancellations attempt = none := by
  have files := (phaseFiles (windows merge (n / 5)) (n % 5)).trans (windowFiles merge (n / 5))
  exact (congrArg (fun f : QuietFiles => f.workerCancellations attempt) files).trans rfl

#print axioms alternatingNoWorkerCancellation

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
  | preTicketCancellation i attempt source =>
    obtain ⟨successor, _, enabled⟩ := selected
    obtain ⟨_, _, _, draining⟩ := enabled.1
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

private theorem pendingReleasePrefix (merge : OpaqueMerge.State) :
    RuleRunner.Path Original (tracked (grantLaunchState merge 0) (baseCursor merge)) (pendingReleased merge) := by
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
  let s := pendingBeforePause merge
  let t := pendingPaused merge
  have begins : TimedFleet.Step s.fleet .daemon (.beginRelease 1) t.fleet :=
    .beginRelease _ _ _ _ (Or.inr (Or.inl rfl)) (.releaseBegan _ 0 1 rfl (by decide))
  have on : RuleRunner.Step Original s .daemon (.gap (.fleet (.beginRelease 1))) t :=
    trackedDaemon rfl rfl rfl rfl begins trivial ⟨trivial, Or.inl ⟨rfl, Or.inl (by decide)⟩⟩
      (quietFleetDoesNotTouchDrain (Or.inr (Or.inl ⟨1, rfl⟩)) rfl)
  have offer : RuleRunner.Step Original t .daemon (.releaseEndInput 1) (pendingGotEnd merge) :=
    .releaseEndInput _ _
  have concludes : TimedFleet.Step (pendingGotEnd merge).fleet .daemon (.finishRelease 1) (pendingReleased merge).fleet :=
    .finishRelease _ _ (.operator 0) _ rfl (.releaseFinished _ _ rfl)
  have off : RuleRunner.Step Original (pendingGotEnd merge) .daemon (.gap (.fleet (.finishRelease 1))) (pendingReleased merge) :=
    trackedDaemon rfl rfl rfl rfl concludes trivial ⟨trivial, rfl⟩
      (quietFleetDoesNotTouchDrain (Or.inr (Or.inr ⟨1, rfl⟩)) rfl)
  exact .next (.next (.next (.next (.next (trackedGrantPrefix merge) caughtUp) write) on) offer) off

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
  apply NativeDrain.afterFleet_other
  rintro ⟨kind, id⟩
  rcases quiet with rfl | ⟨_, rfl⟩ | ⟨_, rfl⟩ <;> cases kind <;> exact ⟨rfl, rfl⟩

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
private def workerWindows (merge : OpaqueMerge.State) : Nat → OfflineWindow
  | 0 => workerOffline merge
  | n + 1 => nextOffline (workerWindows merge n)

/-- The worker's post-release trace uses the same five real recovery edges
as the architect's trace, starting from the committed worker request. -/
def workerAlternatingTail (merge : OpaqueMerge.State) (sender : RuleRunner.SenderState) : Runner Original where
  state n := phaseState (workerWindows merge (n / 5)) (n % 5)
  owner n := phaseOwner (n % 5)
  event n := phaseEvent (workerWindows merge (n / 5)) (n % 5)
  sender _ := sender
  senderEvent _ := none
  valid n := by
    simp only [Nat.not_lt_zero, ite_false]
    have step := phaseValid (workerWindows merge (n / 5)) (n % 5) (Nat.mod_lt _ (by decide))
    dsimp only at step
    by_cases boundary : n % 5 + 1 = 5
    · have div : (n + 1) / 5 = n / 5 + 1 := by omega
      have rem : (n + 1) % 5 = 0 := by omega
      exact ⟨by simpa [boundary, div, rem, phaseState, workerWindows] using step.1, rfl, step.2.2⟩
    · have div : (n + 1) / 5 = n / 5 := by omega
      have rem : (n + 1) % 5 = n % 5 + 1 := by omega
      exact ⟨by simpa [boundary, div, rem] using step.1, rfl, step.2.2⟩

private theorem workerWindowFacts (merge : OpaqueMerge.State) (k : Nat) :
    let s := (workerWindows merge k).state
    fleet s = fleet (workerReleased merge) ∧
      s.native.drain.rows = (Proofs.R12a.workerTapeState merge 13).native.drain.rows ∧
      (timed s).now = k := by
  induction k with
  | zero => exact ⟨rfl, (workerOfflineRows merge).trans (workerReleaseRows merge), rfl⟩
  | succ k prior =>
    have rows := phaseRows (workerWindows merge k) 4
    change (lostState (workerWindows merge k)).native.drain.rows = _ at rows
    refine ⟨prior.1, rows.trans prior.2.1, ?_⟩
    change (timed (workerWindows merge k).state).now + 1 = k + 1
    rw [prior.2.2]

theorem workerAlternatingFacts (merge : OpaqueMerge.State) (sender : RuleRunner.SenderState) :
    let r := workerAlternatingTail merge sender
    (∀ n, let s := r.state n
      fleet s = { fleet (Proofs.R12a.workerTapeState merge 13) with release := .ready 1 } ∧
      s.native.drain.rows = (Proofs.R12a.workerTapeState merge 13).native.drain.rows ∧
      (s.native.drain.ledger s.fleet 0).phase = .active .a2 ∧
      (s.native.drain.ledger s.fleet 0).epoch = 0 ∧
      ¬ ((∀ c, s.gap = some c → c.connected = true) ∧
        (s.native.drain.ledger s.fleet 0).process ≠ .crashed) ∧
      ∀ t, ¬ RuleRunner.Step Original s .daemon (.gap (.fleet (.worker ⟨0, 0⟩ 4))) t) ∧
    ClockRuns r := by
  refine ⟨?_, ?_⟩
  · intro n
    let w := workerWindows merge (n / 5)
    have stays := workerWindowFacts merge (n / 5)
    have mode := phaseMode w (n % 5)
    exact ⟨(phaseKeepsFleet w _).trans stays.1, (phaseRows w _).trans stays.2.1,
      mode.1, mode.2, phaseNoOverlap w _, workerPhaseRejectsLaunch w _ _ _ rfl⟩
  · intro n due
    refine ⟨5 * (n + due), by omega, ?_⟩
    change due ≤ (timed (phaseState (workerWindows merge (5 * (n + due) / 5)) ((5 * (n + due)) % 5))).now
    have div : 5 * (n + due) / 5 = n + due := by omega
    have rem : (5 * (n + due)) % 5 = 0 := by omega
    rw [div, rem]
    change due ≤ (timed (workerWindows merge (n + due)).state).now
    rw [(workerWindowFacts merge _).2.2]
    exact Nat.le_add_left _ _

theorem workerAlternatingLabels (merge : OpaqueMerge.State) (sender : RuleRunner.SenderState) (k : Nat) :
    let r := workerAlternatingTail merge sender
    r.owner (5*k) = .dispatch ∧ r.event (5*k) = .drain (.crash 0) ∧
    r.owner (5*k+1) = .daemon ∧ (∃ mark, r.event (5*k+1) = .gap (.reconnect mark)) ∧
    r.owner (5*k+2) = .daemon ∧ r.event (5*k+2) = .gap (.fleet .tick) ∧
    r.owner (5*k+3) = .daemon ∧ r.event (5*k+3) = .gap .disconnect ∧
    r.owner (5*k+4) = .dispatch ∧ r.event (5*k+4) = .drain (.boot 0) := by
  have h0 : (5*k) % 5 = 0 := by omega
  have h1 : (5*k+1) % 5 = 1 := by omega
  have h2 : (5*k+2) % 5 = 2 := by omega
  have h3 : (5*k+3) % 5 = 3 := by omega
  have h4 : (5*k+4) % 5 = 4 := by omega
  simp [workerAlternatingTail, phaseOwner, phaseEvent, h0, h1, h2, h3, h4]

#print axioms workerAlternatingTail
#print axioms workerAlternatingFacts
#print axioms workerAlternatingLabels

private def workerPrefixState (merge : OpaqueMerge.State) (n : Nat) : RuleRunner.State :=
  if n ≤ 7 then prefixState merge n else
  if n < 17 then tracked (Proofs.R12a.workerTapeState merge (n-4)) (grantCursor merge) else
  match n with
  | 17 => workerReadyGapBase merge
  | 18 => workerPaused merge
  | 19 => workerGotEnd merge
  | 20 => workerReleased merge
  | _ => (workerOffline merge).state

private def workerPrefixEvent (n : Nat) : RuleRunner.Event :=
  if n < 7 then prefixEvent n else
  match n with
  | 7 => .gap (.reconnect 3)
  | 8 | 9 | 14 | 15 | 16 => match Proofs.R12a.workerTapeEvent (n-4) with
    | .fleet event => .gap (.fleet event)
    | other => other
  | 17 => .gap (.fleet (.beginRelease 1))
  | 18 => .releaseEndInput 1
  | 19 => .gap (.fleet (.finishRelease 1))
  | 20 => .gap .disconnect
  | _ => Proofs.R12a.workerTapeEvent (n-4)

private def workerPrefixOwner (n : Nat) : Part :=
  if n < 7 then match n with | 0 | 1 | 3 | 4 => .dispatch | _ => .daemon
  else if 8 ≤ n ∧ n < 17 then Proofs.R12a.workerTapeOwner (n-4) else .daemon

/-- The worker trace shares the architect's grant transport and then follows
the actual worker tape through the matched work commit and release finish. -/
def workerAlternatingPrefix (merge : OpaqueMerge.State) : FairContinuation.Prefix Original 21 where
  state := workerPrefixState merge
  sender := prefixSender
  owner := workerPrefixOwner
  event := workerPrefixEvent
  senderEvent := prefixSenderEvent
  valid n within := by
    by_cases early : n < 7
    · have here : n ≤ 7 := by omega
      have next : n+1 ≤ 7 := by omega
      simpa [workerPrefixState, workerPrefixEvent, workerPrefixOwner, early, here, next, alternatingPrefix]
        using (alternatingPrefix merge).valid n (by omega)
    have caughtUp : RuleRunner.Step Original (atGrant merge) .daemon (.gap (.reconnect 3))
        (tracked (grantLaunchState merge 4) (grantCursor merge)) :=
      .gap (atGrant merge) rfl (.reconnect _ (Or.inr (show 1 < 3 by decide)))
        (RuleRunner.State.keepsModeAtOfKeepsMode (by intro _ impossible; cases impossible)) trivial trivial trivial
    let c := grantCursor merge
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
    let s := workerReadyGapBase merge
    let t := workerPaused merge
    have begins : TimedFleet.Step s.fleet .daemon (.beginRelease 1) t.fleet :=
      .beginRelease _ _ _ _ (Or.inr (Or.inl rfl)) (.releaseBegan _ 0 1 rfl (by decide))
    have on : RuleRunner.Step Original s .daemon (.gap (.fleet (.beginRelease 1))) t :=
      trackedDaemon rfl rfl rfl rfl begins trivial ⟨trivial, Or.inl ⟨rfl, Or.inl (by decide)⟩⟩
        (quietFleetDoesNotTouchDrain (Or.inr (Or.inl ⟨1, rfl⟩)) rfl)
    have concludes : TimedFleet.Step (workerGotEnd merge).fleet .daemon (.finishRelease 1) (workerReleased merge).fleet :=
      .finishRelease _ _ (.operator 0) _ rfl (.releaseFinished _ _ rfl)
    have off : RuleRunner.Step Original (workerGotEnd merge) .daemon (.gap (.fleet (.finishRelease 1))) (workerReleased merge) :=
      trackedDaemon rfl rfl rfl rfl concludes trivial ⟨trivial, rfl⟩
        (quietFleetDoesNotTouchDrain (Or.inr (Or.inr ⟨1, rfl⟩)) rfl)
    obtain ⟨k, rfl⟩ := Nat.exists_eq_add_of_le (show 7 ≤ n by omega)
    rcases k with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | rest
    · exact ⟨caughtUp, rfl, quietAllows rfl⟩
    · exact ⟨starts, rfl, quietAllows rfl⟩
    · exact ⟨sends, rfl, quietAllows rfl⟩
    · exact ⟨ready, rfl, (Proofs.R12a.workerTapeStep merge 6 (by decide)).2.2⟩
    · exact ⟨connects, rfl, (Proofs.R12a.workerTapeStep merge 7 (by decide)).2.2⟩
    · exact ⟨choice, rfl, quietAllows rfl⟩
    · exact ⟨reader, rfl, quietAllows rfl⟩
    · exact ⟨authored, rfl, quietAllows rfl⟩
    · exact ⟨enqueued, rfl, quietAllows rfl⟩
    · exact ⟨committed, rfl, quietAllows rfl⟩
    · exact ⟨on, rfl, quietAllows rfl⟩
    · exact ⟨.releaseEndInput _ _, rfl, quietAllows rfl⟩
    · exact ⟨off, rfl, quietAllows rfl⟩
    · exact ⟨workerDisconnected merge, rfl, quietAllows rfl⟩
    · omega

def workerJoinedAlternation (merge : OpaqueMerge.State) : Runner Original :=
  (workerAlternatingPrefix merge).join
    (workerAlternatingTail merge ((workerAlternatingPrefix merge).sender 21)) rfl rfl rfl

#print axioms workerAlternatingPrefix
#print axioms workerJoinedAlternation

#print axioms pendingReleaseSendNeedsJointRecovery
#print axioms alternatingScopedServices
#print axioms alternatingReleaseOperator
#print axioms alternatingArchitectService
#print axioms alternatingCutFacts
#print axioms alternatingSenderServices
#print axioms alternatingDutyServices
#print axioms alternatingRecoveryService
#print axioms alternatingRecoveryRefutesJointAvailability
#print axioms alternatingCausalInputs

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

private abbrev gapStopRow : Issue := { row := ⟨.in_progress, true, ⟨2, 0⟩⟩ }
private abbrev gapStopRequest : TerminalRequest := .stop root (.person 0) 0 3

private def gapStopAdvance (s : RuleRunner.State) (event : TerminalAction) (next : Fleet.State) : RuleRunner.State :=
  let f := s.fleet.afterBase (.terminal event) next
  { s with fleet := f, native := s.native.captureFleet s.fleet (.base (.terminal event)) f }

private def gapBeforeStop (merge : OpaqueMerge.State) : RuleRunner.State :=
  { pendingReleased merge with gap := none }

private def gapStopRequested (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := gapBeforeStop merge
  gapStopAdvance s (.submit 2) (s.fleet.fleet.applyTerminal
    { s.fleet.fleet.terminal with outbox := put s.fleet.fleet.finalRequests 2 (some gapStopRequest) })

private noncomputable def gapStopped (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := gapStopRequested merge
  gapStopAdvance s (.answer 2) (s.fleet.fleet.applyTerminal
    { s.fleet.fleet.terminal with
      engine := { s.fleet.fleet.engine with world := (world s).stopFamily root gapStopRow (.person 0) }
      replies := put s.fleet.fleet.finalReplies 2 (some .committed) })

private theorem gapStopRequestedEdge (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (gapBeforeStop merge) .agent (.fleet (.base (.terminal (.submit 2)))) (gapStopRequested merge) := by
  let s := gapBeforeStop merge
  let t := gapStopRequested merge
  have submitted : Fleet.Step s.fleet.fleet .agent (.terminal (.submit 2)) t.fleet.fleet :=
    .terminal _ _ _ _ (.submit _ 2 gapStopRequest rfl
      ⟨gapStopRow, rfl, rfl, rfl, rfl, fun _ bad => by cases bad⟩) trivial
  have nativeDrain : Original.permitsDrainFleet s (.base (.terminal (.submit 2))) t.fleet := by
    change s.native.drain.permitsFleet s.fleet (.base (.terminal (.submit 2))) t.fleet .original
    refine ⟨fun _ row known => ⟨row, known, rfl, rfl⟩, ?_, ?_⟩
    · rintro issue ⟨kind, id⟩ effect queued
      cases kind <;> try cases queued
      have selected : (decide (2 = id ∧ s.fleet.fleet.finalRequests id = none) &&
          (t.fleet.fleet.finalRequests id).any (fun req => decide (req.key.issue = issue))) = true := by
        change (if (decide (2 = id ∧ s.fleet.fleet.finalRequests id = none) &&
          (t.fleet.fleet.finalRequests id).any (fun req => decide (req.key.issue = issue))) then _ else none) =
          some effect at queued
        split at queued
        · assumption
        · cases queued
      have sameId : 2 = id := by
        by_cases same : 2 = id
        · exact same
        · simp [same] at selected
      subst id
      have sameIssue : issue = 0 := by
        change decide (0 = issue) = true at selected
        exact (of_decide_eq_true selected).symm
      subst issue
      have sameEffect := Option.some.inj queued
      subst effect
      exact ⟨rfl, rfl, gapStopRow, rfl, ⟨(by intro bad; cases bad), rfl, rfl, rfl, rfl⟩⟩
    · rintro _ ⟨kind, _⟩ taken
      cases kind <;> cases taken
  exact .fleet _ (.native (.base _ _ _ _ submitted trivial trivial)) (by intro _ bad; cases bad)
    rfl trivial (Or.inl rfl) ⟨trivial, trivial⟩ nativeDrain

private theorem gapStoppedEdge (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (gapStopRequested merge) .dispatch (.fleet (.base (.terminal (.answer 2)))) (gapStopped merge) := by
  let s := gapStopRequested merge
  let t := gapStopped merge
  have stop : TerminalCommit gapStopRequest (world s) (world t) :=
    .stop _ root (.person 0) 0 3 gapStopRow rfl rfl (Or.inl rfl) rfl rfl (fun _ bad => by cases bad)
  have accepted : Fleet.Step s.fleet.fleet .dispatch (.terminal (.answer 2)) t.fleet.fleet :=
    .terminal _ _ _ _ (.accept _ 2 gapStopRequest _ rfl rfl stop) trivial
  have nativeDrain : Original.permitsDrainFleet s (.base (.terminal (.answer 2))) t.fleet := by
    change s.native.drain.permitsFleet s.fleet (.base (.terminal (.answer 2))) t.fleet .original
    refine ⟨?_, ?_, ?_⟩
    · intro i row known
      by_cases localRow : i = 0
      · subst i
        have same : gapStopRow = row := Option.some.inj known
        subst row
        exact ⟨gapStopRow.withStop root (.person 0), by
          change ((world s).stopFamily root gapStopRow (.person 0)).dispatch.issues 0 = _
          simp [World.stopFamily, root, put], rfl, rfl⟩
      · change (world s).dispatch.issues i = some row at known
        change ∃ y, ((world s).stopFamily root gapStopRow (.person 0)).dispatch.issues i = some y ∧
          y.modeEpoch = row.modeEpoch ∧ y.stepless = row.stepless
        by_cases descends : (world s).stopDescendant 0 i = true
        · by_cases done : row.row.status = .done
          · exact ⟨row, by simp [World.stopFamily, root, put, localRow, descends, known, done], rfl, rfl⟩
          · exact ⟨row.withStop (row.key i) (.person 0), by
              simp [World.stopFamily, root, put, localRow, descends, known, done], rfl, rfl⟩
        · exact ⟨row, by simp [World.stopFamily, root, put, localRow, descends, known], rfl, rfl⟩
    · rintro _ ⟨kind, _⟩ _ queued
      cases kind <;> cases queued
    · rintro issue ⟨kind, id⟩ taken
      cases kind <;> try cases taken
      have sameId : id = 2 := by
        by_cases same : id = 2
        · exact same
        · simp [NativeDrain.captureCommit, Ne.symm same] at taken
      subst id
      have sameIssue : issue = 0 := by
        change decide (0 = issue) = true at taken
        exact (of_decide_eq_true taken).symm
      subst issue
      refine ⟨?_, fun _ => rfl⟩
      intro effect queued
      have chosen := Option.some.inj queued
      subst effect
      exact ⟨gapStopRow, rfl, Or.inl ⟨(by intro bad; cases bad), rfl, rfl, rfl, rfl⟩, rfl, rfl, trivial⟩
  exact .fleet _ (.native (.base _ _ _ _ accepted trivial trivial)) (by intro _ bad; cases bad)
    rfl trivial (Or.inl rfl) ⟨trivial, trivial⟩ nativeDrain

private noncomputable def gapStoppedTracked (merge : OpaqueMerge.State) : RuleRunner.State :=
  tracked (gapStopped merge) (published (grantCursor merge) .dispatch)

private noncomputable def nextPauseWithObsoleteStart (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := gapStoppedTracked merge
  let f := { s.fleet with fleet := { s.fleet.fleet with release := .active 2 }, releaseActor := some (.operator 0) }
  trackedFleet s (published (grantCursor merge) .dispatch) (.beginRelease 2) f

private theorem gapStoppedNoCurrent (merge : OpaqueMerge.State) (key : EscalationKey) :
    ¬ (gapStoppedTracked merge).fleet.current key := by
  rintro ⟨row, known, _, active⟩
  have before : (world (gapStopRequested merge)).dispatch.issues key.issue =
      (put (put (fun _ => none) 0 _) 0 (some gapStopRow)) key.issue := rfl
  by_cases same : key.issue = 0
  · rw [same] at known
    have changed : (gapStopRow.withStop root (.person 0)) = row := Option.some.inj known
    subst row
    rcases active with stopped | stopped | stopped | stopped <;> cases stopped
  · have absent : (world (gapStopRequested merge)).dispatch.issues key.issue = none := by simp [before, put, same]
    change ((world (gapStopRequested merge)).stopFamily root gapStopRow (.person 0)).dispatch.issues key.issue =
      some row at known
    simp [World.stopFamily, root, put, same, absent] at known

private theorem gapStoppedCanPause (merge : OpaqueMerge.State) :
    (gapStoppedTracked merge).fleet.canPauseForRelease := by
  apply Or.inr
  apply Or.inr
  rintro (⟨_, ticket, _, _, current⟩ | ⟨key, _, wanted, _, _⟩ | ⟨key, _, _, _, current, _⟩)
  · exact gapStoppedNoCurrent merge ticket.key current
  · obtain ⟨row, _, _, _, known, exactKey, active, _⟩ := wanted
    exact gapStoppedNoCurrent merge key ⟨row, known, exactKey.symm, active⟩
  · exact gapStoppedNoCurrent merge key current

private theorem nextPauseBeforeRetirement (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (gapStoppedTracked merge) .daemon (.gap (.fleet (.beginRelease 2)))
      (nextPauseWithObsoleteStart merge) := by
  let s := gapStoppedTracked merge
  let t := nextPauseWithObsoleteStart merge
  have canPause := gapStoppedCanPause merge
  have edge : TimedFleet.Step s.fleet .daemon (.beginRelease 2) t.fleet :=
    .beginRelease _ 2 (.operator 0) _ canPause (.releaseBegan _ 1 2 rfl (by decide))
  exact trackedDaemon rfl rfl rfl rfl edge trivial ⟨trivial, Or.inl ⟨rfl, Or.inl (by decide)⟩⟩
    (quietFleetDoesNotTouchDrain (Or.inr (Or.inl ⟨2, rfl⟩)) rfl)

/-- A later pause can follow a recorded stop before the formerly owed
start is marked obsolete. This is a finite transition witness only. -/
theorem stopCanPauseBeforeObsoleteRetirement (merge : OpaqueMerge.State) :
    ∃ ready asked stopped paused retired,
      RuleRunner.Path Original (tracked (grantLaunchState merge 0) (baseCursor merge)) ready ∧
      (fleet ready).release = .ready 1 ∧ PendingStart ready 3 pendingTicket ∧
      RuleRunner.Step Original ready .agent (.gap (.fleet (.base (.terminal (.submit 2))))) asked ∧
      RuleRunner.Step Original asked .dispatch (.gap (.fleet (.base (.terminal (.answer 2))))) stopped ∧
      (fleet stopped).release = .ready 1 ∧ PendingStart stopped 3 pendingTicket ∧
      ¬ (timed stopped).current root ∧
      RuleRunner.Step Original stopped .daemon (.gap (.fleet (.beginRelease 2))) paused ∧
      PendingStart paused 3 pendingTicket ∧ (fleet paused).release = .active 2 ∧
      RuleRunner.Step Original paused .daemon (.retireOlder 3) retired ∧
      (timed retired).results 3 = some (.obsolete (timed paused).now) := by
  let paused := nextPauseWithObsoleteStart merge
  let attempt : Attempt := ⟨root, .architect, .pending⟩
  let row := gapStopRow.withStop root (.person 0)
  let retired := { paused with fleet := NativeTiming.retireOlder paused.fleet 3 attempt }
  have request : RuleRunner.Step Original (pendingReleased merge) .agent
      (.gap (.fleet (.base (.terminal (.submit 2))))) (tracked (gapStopRequested merge) (grantCursor merge)) :=
    addTracking (gapStopRequestedEdge merge) (grantCursor merge) rfl trivial rfl (by intro _ observed; cases observed)
  have stop : RuleRunner.Step Original (tracked (gapStopRequested merge) (grantCursor merge)) .dispatch
      (.gap (.fleet (.base (.terminal (.answer 2))))) (gapStoppedTracked merge) :=
    addTracking (gapStoppedEdge merge) (grantCursor merge) rfl trivial rfl (by intro _ observed; cases observed)
  have retirement : RuleRunner.Step Original paused .daemon (.retireOlder 3) retired :=
    .retireOlder _ _ attempt row rfl rfl (Or.inl (by decide)) (by intro bad; cases bad)
  exact ⟨pendingReleased merge, _, gapStoppedTracked merge, paused, retired,
    pendingReleasePrefix merge, rfl, ⟨rfl, rfl, rfl, rfl⟩, request, stop, rfl,
    ⟨rfl, rfl, rfl, rfl⟩, gapStoppedNoCurrent merge root, nextPauseBeforeRetirement merge,
    ⟨rfl, rfl, rfl, rfl⟩, rfl, retirement,
    (NativeTiming.retireOlderExactly paused.fleet 3 attempt).2.1⟩

#print axioms stopCanPauseBeforeObsoleteRetirement

private noncomputable def gapRetired (merge : OpaqueMerge.State) : RuleRunner.State :=
  let paused := nextPauseWithObsoleteStart merge
  { paused with fleet := NativeTiming.retireOlder paused.fleet 3 ⟨root, .architect, .pending⟩ }

private noncomputable def retirementPrefixState (merge : OpaqueMerge.State) (n : Nat) : RuleRunner.State :=
  if n < 7 then prefixState merge n else match n with
  | 7 => atGrant merge
  | 8 => tracked (grantLaunchState merge 4) (grantCursor merge)
  | 9 => pendingBeforePause merge
  | 10 => pendingPaused merge
  | 11 => pendingGotEnd merge
  | 12 => pendingReleased merge
  | 13 => tracked (gapStopRequested merge) (grantCursor merge)
  | 14 => gapStoppedTracked merge
  | 15 => nextPauseWithObsoleteStart merge
  | _ => gapRetired merge

private def retirementPrefixEvent (n : Nat) : RuleRunner.Event :=
  if n < 7 then prefixEvent n else match n with
  | 7 => .gap (.reconnect 3)
  | 8 => .gap (.fleet (.start root 3))
  | 9 => .gap (.fleet (.beginRelease 1))
  | 10 => .releaseEndInput 1
  | 11 => .gap (.fleet (.finishRelease 1))
  | 12 => .gap (.fleet (.base (.terminal (.submit 2))))
  | 13 => .gap (.fleet (.base (.terminal (.answer 2))))
  | 14 => .gap (.fleet (.beginRelease 2))
  | _ => .retireOlder 3

noncomputable def retirementPrefix (merge : OpaqueMerge.State) : FairContinuation.Prefix Original 16 where
  state := retirementPrefixState merge
  sender := prefixSender
  owner n := if n < 7 then (alternatingPrefix merge).owner n else
    match n with | 12 => .agent | 13 => .dispatch | _ => .daemon
  event := retirementPrefixEvent
  senderEvent := prefixSenderEvent
  valid n within := by
    by_cases early : n < 7
    · have same : retirementPrefixState merge (n+1) = prefixState merge (n+1) := by
        by_cases last : n = 6
        · subst n; rfl
        · simp [retirementPrefixState, show n+1 < 7 by omega]
      rw [same]
      simpa only [retirementPrefixState, retirementPrefixEvent, early, ite_true, alternatingPrefix] using
        (alternatingPrefix merge).valid n (by omega)
    · have caughtUp : RuleRunner.Step Original (atGrant merge) .daemon (.gap (.reconnect 3))
          (tracked (grantLaunchState merge 4) (grantCursor merge)) :=
        .gap (atGrant merge) rfl (.reconnect _ (Or.inr (show 1 < 3 by decide)))
          (RuleRunner.State.keepsModeAtOfKeepsMode (by intro _ bad; cases bad)) trivial trivial trivial
      have readCurrent : ((grantCursor merge).withFleet (atGrant merge).fleet).actGuard (.start root 3) := by
        refine ⟨⟨.in_progress, rfl⟩, ?_⟩
        rintro ⟨_, _, status, epoch, _, _, _, known, past⟩
        have exactEpoch : 0 = epoch :=
          congrArg Prod.snd (Option.some.inj (show some (.in_progress, 0) = some (status, epoch) from known))
        subst epoch
        exact (Nat.not_lt_zero _) past
      have write := addTracking (grantLaunchStep merge 4 (by decide)) (grantCursor merge) rfl
        readCurrent rfl (by intro _ observed; cases observed)
      have begin : TimedFleet.Step (pendingBeforePause merge).fleet .daemon (.beginRelease 1) (pendingPaused merge).fleet :=
        .beginRelease _ _ _ _ (Or.inr (Or.inl rfl)) (.releaseBegan _ 0 1 rfl (by decide))
      have on : RuleRunner.Step Original (pendingBeforePause merge) .daemon (.gap (.fleet (.beginRelease 1))) (pendingPaused merge) :=
        trackedDaemon rfl rfl rfl rfl begin trivial ⟨trivial, Or.inl ⟨rfl, Or.inl (by decide)⟩⟩
          (quietFleetDoesNotTouchDrain (Or.inr (Or.inl ⟨1, rfl⟩)) rfl)
      have finish : TimedFleet.Step (pendingGotEnd merge).fleet .daemon (.finishRelease 1) (pendingReleased merge).fleet :=
        .finishRelease _ _ _ _ rfl (.releaseFinished _ _ rfl)
      have off : RuleRunner.Step Original (pendingGotEnd merge) .daemon (.gap (.fleet (.finishRelease 1))) (pendingReleased merge) :=
        trackedDaemon rfl rfl rfl rfl finish trivial ⟨trivial, rfl⟩
          (quietFleetDoesNotTouchDrain (Or.inr (Or.inr ⟨1, rfl⟩)) rfl)
      have cuts : n = 7 ∨ n = 8 ∨ n = 9 ∨ n = 10 ∨ n = 11 ∨ n = 12 ∨ n = 13 ∨ n = 14 ∨ n = 15 := by omega
      rcases cuts with rfl | rfl | rfl | rfl | rfl | rfl | rfl | rfl | rfl
      · exact ⟨caughtUp, rfl, quietAllows rfl⟩
      · exact ⟨write, rfl, quietAllows rfl⟩
      · exact ⟨on, rfl, quietAllows rfl⟩
      · exact ⟨.releaseEndInput _ _, rfl, quietAllows rfl⟩
      · exact ⟨off, rfl, quietAllows rfl⟩
      · exact ⟨addTracking (gapStopRequestedEdge merge) (grantCursor merge) rfl trivial rfl
          (by intro _ observed; cases observed), rfl, quietAllows rfl⟩
      · exact ⟨addTracking (gapStoppedEdge merge) (grantCursor merge) rfl trivial rfl
          (by intro _ observed; cases observed), rfl, quietAllows rfl⟩
      · exact ⟨nextPauseBeforeRetirement merge, rfl, quietAllows rfl⟩
      · exact ⟨.retireOlder _ _ _ (gapStopRow.withStop root (.person 0)) rfl rfl (Or.inl (by decide))
          (by intro bad; cases bad), rfl, quietAllows rfl⟩

theorem retirementPrefixCarriesRelease (merge : OpaqueMerge.State) : (retirementPrefix merge).ReleaseCarry := by
  intro n within episode active waiting
  rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | rest
  all_goals first
    | solve | omega
    | solve | cases active
    | solve | cases active; cases waiting
    | solve | cases active; exact Or.inl ⟨10, by decide, by decide, rfl, rfl⟩
    | cases active; exact Or.inr ⟨rfl, rfl⟩

#print axioms retirementPrefix
#print axioms retirementPrefixCarriesRelease

private theorem retirementPrefixOldKeyNeverCurrent (r : Runner Original) (recorded :
    (world (r.state 14)).dispatch.issues 0 = some (gapStopRow.withStop root (.person 0))) :
    ∀ m ≥ 14, ¬ (timed (r.state m)).current root := by
  intro m later current
  obtain ⟨after, read, grows⟩ := issueRunEpochNeverDecreases r 14 0 _ recorded m later
  obtain ⟨actual, lookup, key, _⟩ := current
  have exactRow : actual = after := Option.some.inj (lookup.symm.trans read)
  subst actual
  have epoch : 0 = after.row.basis.epoch := congrArg EscalationKey.epoch key
  change 1 ≤ after.row.basis.epoch at grows
  omega

/-- The same fair control for the former clause now meets the corrected
pending-ticket arm: the stop is in the gap, and retirement is later. -/
theorem retirementPrefixMeetsPendingArm (merge : OpaqueMerge.State) (input : InputTrace)
    (tail : Runner Original) (uniform : tail.originalUntil = 0)
    (state : tail.state 0 = (retirementPrefix merge).state 16)
    (sender : tail.sender 0 = (retirementPrefix merge).sender 16) :
    let r := (retirementPrefix merge).join tail uniform state sender
    let b := project r input
    let inGap := fun m => 11 < m ∧ ∀ k, 11 < k → k ≤ m → (fleet (r.state k)).release = .ready 1
    Seen r 11 (.finishRelease 1) ∧ (fleet (r.state 12)).release = .ready 1 ∧
    PendingStart (r.state 12) 3 pendingTicket ∧ ¬ StartNoLongerOwed r b 12 3 root ∧
    JointLaunchAvailability r b (.send 3 pendingTicket) ∧
    ((∃ m, inGap m ∧ StartSent r m 3 root) ∨
      ∃ k, inGap k ∧ PendingStart (r.state k) 3 pendingTicket ∧
        ((¬ StartNoLongerOwed r b k 3 root ∧
          (¬ (timed (r.state (k+1))).current root ∨
            ∃ row, (world (r.state (k+1))).dispatch.issues 0 = some row ∧ row.modeEpoch ≠ b.attemptMode 3)) ∨
          r.event k = .drain (.cancelStart 0 3)) ∧
        ∃ m ≥ k, PendingStart (r.state m) 3 pendingTicket ∧
          (timed (r.state (m+1))).results 3 = some (.obsolete (timed (r.state m)).now)) := by
  let r := (retirementPrefix merge).join tail uniform state sender
  have written : StartWritten r 8 3 pendingTicket := ⟨rfl, rfl, rfl⟩
  obtain ⟨row, seen, _, mode, _⟩ := nativeStartStampWasWritten r input
    (show (r.state 0).native.limits = some ({} : Limits) by rfl) 8 3 pendingTicket written
  have rowIs : gapStopRow = row := Option.some.inj seen
  subst row
  have owes (cut : Nat) (found : (world (r.state cut)).dispatch.issues 0 = some gapStopRow)
      (active : (timed (r.state cut)).current root)
      (noCancel : ¬ (project r input).cancelledStart cut 3) :
      ¬ StartNoLongerOwed r (project r input) cut 3 root := by
    rintro (notCurrent | ⟨row, known, stale⟩ | cancelled)
    · exact notCurrent active
    · have same : gapStopRow = row := Option.some.inj (found.symm.trans known)
      subst row
      exact stale mode.symm
    · exact noCancel cancelled
  have owedAt12 := owes 12 rfl ⟨gapStopRow, rfl, rfl, Or.inl rfl⟩ (by rintro ⟨_, impossible⟩; cases impossible)
  have owedAt13 := owes 13 rfl ⟨gapStopRow, rfl, rfl, Or.inl rfl⟩ (by rintro ⟨_, impossible⟩; cases impossible)
  have stopped : (world (r.state 14)).dispatch.issues 0 = some (gapStopRow.withStop root (.person 0)) := rfl
  have noLonger := retirementPrefixOldKeyNeverCurrent r stopped 14 (Nat.le_refl _)
  have joint : JointLaunchAvailability r (project r input) (.send 3 pendingTicket) := by
    intro n recurrence
    obtain ⟨m, after, runnable⟩ := recurrence (max n 14) (Nat.le_max_left _ _)
    exact (runnable.2.2 (Or.inl (retirementPrefixOldKeyNeverCurrent r stopped m (by omega)))).elim
  have across : (r.state 16) = (retirementPrefix merge).state 16 :=
    ((retirementPrefix merge).joinBefore tail uniform state sender).1 16 (Nat.le_refl _)|>.1
  have obsolete : (timed (r.state 16)).results 3 = some (.obsolete (timed (r.state 15)).now) := by
    rw [across]
    rfl
  refine ⟨rfl, rfl, ⟨rfl, rfl, rfl, rfl⟩, owedAt12, joint,
    Or.inr ⟨13, ⟨by decide, ?_⟩, ⟨rfl, rfl, rfl, rfl⟩,
      Or.inl ⟨owedAt13, Or.inl noLonger⟩, 15, by decide, ⟨rfl, rfl, rfl, rfl⟩, obsolete⟩⟩
  intro k after before
  have exactCut : k = 12 ∨ k = 13 := by omega
  rcases exactCut with rfl | rfl <;> rfl

#print axioms retirementPrefixMeetsPendingArm

private noncomputable def retirementEndRecorded (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := gapRetired merge
  { s with native := s.native.recordReleaseEnd s.fleet.fleet.release 2 }

private noncomputable def retirementReady (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := retirementEndRecorded merge
  let f := { s.fleet with fleet := { s.fleet.fleet with release := .ready 2 }, releaseActor := none }
  trackedFleet s (published (grantCursor merge) .dispatch) (.finishRelease 2) f

private abbrev retirementGrant : Admission.Reservation := ⟨3, root, ⟨1, 0⟩, .needsGrant⟩

private noncomputable def retirementClean (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := retirementReady merge
  let next := s.fleet.fleet.applyAdmission
    { s.fleet.fleet.admission with
      world := { world s with daemon := { (world s).daemon with slots := [] } }
      occupied := [] }
  let e : TimedFleet.Event := .base (.admission (.release 3))
  trackedFleet s (published (grantCursor merge) .dispatch) e (s.fleet.afterBase (.admission (.release 3)) next)

private theorem retirementCleanEdge (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (retirementReady merge) .daemon (.gap (.fleet (.base (.admission (.release 3)))))
      (retirementClean merge) := by
  let s := retirementReady merge
  let t := retirementClean merge
  let row := gapStopRow.withStop root (.person 0)
  have release : Admission.Step s.fleet.fleet.admission .daemon (.release 3) t.fleet.fleet.admission :=
    .release _ retirementGrant (List.mem_cons_self ..) (Or.inr ⟨row, rfl, Or.inl (by decide)⟩)
  have fleetMove : Fleet.Step s.fleet.fleet .daemon (.admission (.release 3)) t.fleet.fleet :=
    .admission _ _ _ _ release trivial trivial
  have step : TimedFleet.Step s.fleet .daemon (.base (.admission (.release 3))) t.fleet :=
    .base _ _ _ _ fleetMove trivial trivial
  have drain : Original.permitsDrainFleet s (.base (.admission (.release 3))) t.fleet := by
    change s.native.drain.permitsFleet s.fleet (.base (.admission (.release 3))) t.fleet .original
    refine ⟨fun _ row found => ⟨row, found, rfl, rfl⟩, ?_, ?_⟩
    · rintro _ ⟨kind, _⟩ _ saved
      cases kind <;> cases saved
    · rintro _ ⟨kind, _⟩ saved
      cases kind <;> cases saved
  exact trackedDaemon rfl rfl rfl rfl step trivial ⟨trivial, trivial⟩ drain

private abbrev retirementReply : RuleRunner.RequestRef := .terminal 2
private def retirementOffered : RuleRunner.SenderState :=
  { grantRead with offered := put grantRead.offered retirementReply (some ()) }
private def retirementArrived : RuleRunner.SenderState :=
  { retirementOffered with arrived := put retirementOffered.arrived retirementReply (some ()) }
private def retirementRead : RuleRunner.SenderState :=
  { retirementArrived with
    reply := put retirementArrived.reply retirementReply (some (.terminal .committed))
    offered := put retirementArrived.offered retirementReply none
    arrived := put retirementArrived.arrived retirementReply none
    expired := put retirementArrived.expired retirementReply none }

private theorem retirementReplyNotWork (id : Nat) : retirementReply ≠ .work id := by
  intro impossible; cases impossible

private noncomputable def retirementCleanupState (merge : OpaqueMerge.State) : Nat → RuleRunner.State
  | 0 => gapRetired merge
  | 1 => retirementEndRecorded merge
  | 2 => retirementReady merge
  | _ => retirementClean merge

noncomputable def retirementCleanup (merge : OpaqueMerge.State) : FairContinuation.Prefix Original 6 where
  state := retirementCleanupState merge
  sender n := match n with | 4 => retirementOffered | 5 => retirementArrived | 6 => retirementRead | _ => grantRead
  owner n := match n with | 3 => .dispatch | 4 | 5 => .agent | _ => .daemon
  event n := match n with
    | 0 => .releaseEndInput 2
    | 1 => .gap (.fleet (.finishRelease 2))
    | 2 => .gap (.fleet (.base (.admission (.release 3))))
    | 3 => .sender (.offer retirementReply)
    | 4 => .sender (.arrive retirementReply)
    | _ => .sender (.receive retirementReply)
  senderEvent n := match n with
    | 3 => some (.offer retirementReply)
    | 4 => some (.arrive retirementReply)
    | 5 => some (.receive retirementReply)
    | _ => none
  valid n within := by
    have finish : TimedFleet.Step (retirementEndRecorded merge).fleet .daemon (.finishRelease 2)
        (retirementReady merge).fleet :=
      .finishRelease _ _ _ _ rfl (.releaseFinished _ _ rfl)
    have finishActual : RuleRunner.Step Original (retirementEndRecorded merge) .daemon (.gap (.fleet (.finishRelease 2)))
        (retirementReady merge) :=
      trackedDaemon rfl rfl rfl rfl finish trivial ⟨trivial, rfl⟩
        (quietFleetDoesNotTouchDrain (Or.inr (Or.inr ⟨2, rfl⟩)) rfl)
    rcases n with _ | _ | _ | _ | _ | _ | rest
    · exact ⟨.releaseEndInput _ _, rfl, quietAllows rfl⟩
    · exact ⟨finishActual, rfl, quietAllows rfl⟩
    · exact ⟨retirementCleanEdge merge, rfl, quietAllows rfl⟩
    · exact ⟨rfl, ⟨rfl, .offer _ _ retirementReplyNotWork (by intro bad; cases bad)
        (by intro bad; cases bad) rfl rfl⟩, quietAllows rfl⟩
    · exact ⟨rfl, ⟨rfl, .arrive _ _ retirementReplyNotWork rfl rfl rfl⟩, quietAllows rfl⟩
    · exact ⟨rfl, ⟨rfl, .receive _ _ _ retirementReplyNotWork (by intro bad; cases bad) rfl rfl rfl rfl⟩,
        quietAllows rfl⟩
    · omega

theorem retirementCleanupCarriesRelease (merge : OpaqueMerge.State) : (retirementCleanup merge).ReleaseCarry := by
  intro n within episode active waiting
  rcases n with _ | _ | _ | _ | _ | _ | rest
  all_goals first
    | solve | omega
    | solve | cases active
    | solve | cases active; cases waiting
    | cases active; exact Or.inl ⟨0, Nat.le_refl _, by decide, rfl, rfl⟩

#print axioms retirementCleanup
#print axioms retirementCleanupCarriesRelease

private abbrev retirementCursor (merge : OpaqueMerge.State) : GapControls.Cursor :=
  published (grantCursor merge) .dispatch

private noncomputable def retirementIdleState (merge : OpaqueMerge.State) : Nat → RuleRunner.State
  | 0 => retirementClean merge
  | n+1 => tickedState (retirementIdleState merge n) (retirementCursor merge)

private theorem retirementIdleControls (merge : OpaqueMerge.State) (n : Nat) :
    let s := retirementIdleState merge n
    s.gap = some (retirementCursor merge) ∧ s.modeIssue = none ∧
      s.native.limits = some ({} : Limits) ∧ s.native.pendingInput = none ∧
      s.native.drain.control = (fun _ => none) := by
  induction n with
  | zero => exact ⟨rfl, rfl, rfl, rfl, rfl⟩
  | succ n ih =>
    let s := retirementIdleState merge n
    let f := { s.fleet with now := s.fleet.now + 1 }
    obtain ⟨_, attached, configured, waiting, drain⟩ := ih
    change s.native.limits = some ({} : Limits) at configured
    have quiet : (s.native.captureFleet s.fleet .tick f).pendingInput = s.native.pendingInput := by
      have same := gapKeepsQuiet s (.fleet .tick) f
      simpa only [RuleRunner.NativeState.captureGap, configured] using same
    have keepLimits : (s.native.captureFleet s.fleet .tick f).limits = s.native.limits := by
      have same := RuleRunner.NativeState.captureGapKeepsLimits s.native s.fleet f (.fleet .tick)
      simpa only [RuleRunner.NativeState.captureGap, configured] using same
    have keepDrain : (s.native.captureFleet s.fleet .tick f).drain.control = s.native.drain.control := by
      have same := gapKeepsControl s (.fleet .tick) f
      simpa only [RuleRunner.NativeState.captureGap, configured] using same
    exact ⟨rfl, attached, keepLimits.trans configured, quiet.trans waiting, keepDrain.trans drain⟩

noncomputable def retirementIdleTail (merge : OpaqueMerge.State) : Runner Original where
  state := retirementIdleState merge
  sender := fun _ => retirementRead
  owner := fun _ => .daemon
  event := fun _ => .gap (.fleet .tick)
  senderEvent := fun _ => none
  valid n := by
    obtain ⟨tracked, mode, cfg, quiet, _⟩ := retirementIdleControls merge n
    have configured : (retirementIdleState merge n).native.limits.isSome = true := by rw [cfg]; rfl
    exact ⟨tickEdge tracked mode configured quiet rfl, rfl, quietAllows quiet⟩

private theorem retirementIdleFleetFrame (merge : OpaqueMerge.State) (n : Nat) :
    fleet ((retirementIdleTail merge).state n) = fleet (retirementClean merge) := by
  induction n with
  | zero => rfl
  | succ n ih => exact ih

private theorem retirementIdleFiles (merge : OpaqueMerge.State) (n : Nat) :
    quietFiles ((retirementIdleTail merge).state n) = quietFiles (retirementClean merge) := by
  induction n with
  | zero => rfl
  | succ n ih => exact (quietTickFiles (retirementIdleState merge n) (retirementCursor merge)).trans ih

private theorem retirementIdleClock (merge : OpaqueMerge.State) : ClockRuns (retirementIdleTail merge) := by
  have clock (n : Nat) : (timed ((retirementIdleTail merge).state n)).now = n := by
    induction n with
    | zero => rfl
    | succ n ih =>
      change (timed ((retirementIdleTail merge).state n)).now + 1 = n+1
      exact congrArg (· + 1) ih
  intro n due
  refine ⟨max n due, Nat.le_max_left _ _, ?_⟩
  rw [clock]
  exact Nat.le_max_right _ _

private theorem retirementIdleReleaseOperator (merge : OpaqueMerge.State) :
    ReleaseOperatorService (retirementIdleTail merge) := by
  intro n episode active _
  have ready : (fleet ((retirementIdleTail merge).state n)).release = .ready 2 := by
    rw [retirementIdleFleetFrame]
    rfl
  cases ready.symm.trans active

#print axioms retirementIdleTail

private theorem retirementIdleEnded (merge : OpaqueMerge.State) (n id : Nat) (attempt : Attempt)
    (known : (world ((retirementIdleTail merge).state n)).daemon.attempts id = some attempt) :
    attempt.phase = .ended := by
  change (fleet ((retirementIdleTail merge).state n)).engine.world.daemon.attempts id = _ at known
  rw [retirementIdleFleetFrame] at known
  by_cases exactId : id = 3
  · subst id
    have same : (⟨root, .architect, .ended⟩ : Attempt) = attempt := Option.some.inj known
    subst attempt
    rfl
  · change put (put (fun _ => none) 3 _) 3 _ id = _ at known
    simp [put, exactId] at known

theorem retirementIdleNoPending (merge : OpaqueMerge.State) (n id : Nat) (ticket : StartClock)
    (pending : ((retirementIdleTail merge).state n).fleet.pending id ticket) : False := by
  cases retirementIdleEnded merge n id _ pending.2.2

private theorem retirementIdleNoCurrent (merge : OpaqueMerge.State) (n : Nat) (key : EscalationKey)
    (current : ((retirementIdleTail merge).state n).fleet.current key) : False := by
  obtain ⟨row, found, keyed, active⟩ := current
  change (fleet ((retirementIdleTail merge).state n)).engine.world.dispatch.issues key.issue = _ at found
  rw [retirementIdleFleetFrame] at found
  exact gapStoppedNoCurrent merge key ⟨row, found, keyed, active⟩

private theorem retirementIdleOldMode (merge : OpaqueMerge.State) (n issue : Nat) :
    let s := (retirementIdleTail merge).state n
    (s.native.drain.ledger s.fleet issue).process = .running ∧
      ∃ mode, (s.native.drain.ledger s.fleet issue).phase = .active mode := by
  let s := (retirementIdleTail merge).state n
  have noControl : s.native.drain.control issue = none :=
    congrFun (retirementIdleControls merge n).2.2.2.2 issue
  unfold NativeDrain.State.ledger
  change ((s.native.drain.control issue).getD _).process = .running ∧
    ∃ mode, ((s.native.drain.control issue).getD _).phase = .active mode
  rw [noControl]
  cases (NativeDrain.world s.fleet).dispatch.issues issue <;> exact ⟨rfl, _, rfl⟩

private theorem retirementIdleNoDrain (merge : OpaqueMerge.State) (n i : Nat) :
    ¬ NativeDrain.InDrain ((retirementIdleTail merge).state n).native.drain ((retirementIdleTail merge).state n).fleet i := by
  obtain ⟨_, active⟩ := (retirementIdleOldMode merge n i).2
  rintro ⟨_, _, _, draining⟩
  cases active.symm.trans draining

private theorem retirementIdleAbsent {p selects} (merge : OpaqueMerge.State)
    (unavailable : ∀ n e t, selects e → RuleRunner.Step Original ((retirementIdleTail merge).state n) p e t → False) :
    Services (retirementIdleTail merge) p selects := by
  intro n recurring
  obtain ⟨m, _, e, t, selected, step, _⟩ := recurring n (Nat.le_refl _)
  have policy : (retirementIdleTail merge).policy m = Original := by simp [Runner.policy]
  rw [policy] at step
  exact (unavailable m e t selected step).elim

private theorem retirementIdleRequest (merge : OpaqueMerge.State) (p : Part) (event : RequestTransport.Event) :
    Services (retirementIdleTail merge) p (· = .request event) := by
  apply retirementIdleAbsent merge
  rintro n _ _ rfl step
  have absent : ((retirementIdleTail merge).state n).request = none :=
    congrArg QuietFiles.request (retirementIdleFiles merge n)
  cases step
  expose_names
  cases absent.symm.trans tracked

private theorem retirementIdleArchitect (merge : OpaqueMerge.State) (key : EscalationKey) :
    Services (retirementIdleTail merge) .daemon (fun label => ∃ id, timedEvent label = some (.start key id)) := by
  apply retirementIdleAbsent merge
  rintro n event t ⟨id, seen⟩ step
  let s := (retirementIdleTail merge).state n
  have tracked : s.gap = some (retirementCursor merge) := (retirementIdleControls merge n).1
  rcases architectStartRoute seen with rfl | rfl
  · cases step <;>
      (have absent : s.gap = none := by assumption
       cases tracked.symm.trans absent)
  · cases step
    cases ‹GapControls.Step _ _ _ _ _›
    cases ‹TimedFleet.Step _ _ _ _›
    cases ‹Fleet.Step _ _ _ _›
    have gate : s.fleet.fleet.engineGate (.retryArchitect key id) := by assumption
    obtain ⟨res, held, _⟩ := gate.2
    change res ∈ (fleet s).occupied at held
    rw [show fleet s = _ from retirementIdleFleetFrame merge n] at held
    cases held

theorem retirementIdleNativeServices (merge : OpaqueMerge.State)
    (timedService : ∀ {p selects}, (∀ label, selects label →
      ∃ e, timedEvent label = some e ∧
        (DaemonHandler e ∨ DispatchHandler e ∨ (∃ id, e = .base (.engine (.engine (.commitAsk id)))) ∨
          (∃ id duty, e = .base (.work (.enqueue id duty))))) →
      Services (retirementIdleTail merge) p selects)
    {p selects} (need : FairContinuation.NativeNeed p selects) : Services (retirementIdleTail merge) p selects := by
  cases need with
  | daemonTimed event tag => exact timedService (fun _ selected => ⟨event, selected, Or.inl tag⟩)
  | dispatchTimed event tag => exact timedService (fun _ selected => ⟨event, selected, Or.inr (Or.inl tag)⟩)
  | start key => exact retirementIdleArchitect merge key
  | enqueue duty => exact timedService (by rintro _ ⟨id, e⟩; exact ⟨_, e, Or.inr (Or.inr (Or.inr ⟨id, duty, rfl⟩))⟩)
  | commitAsk id => exact timedService (fun _ e => ⟨_, e, Or.inr (Or.inr (Or.inl ⟨id, rfl⟩))⟩)
  | retry id => exact retirementIdleRequest merge .daemon (.retry id)
  | receive id => exact retirementIdleRequest merge .daemon (.receive id)
  | publishReply id => exact retirementIdleRequest merge .dispatch (.publish id)
  | reconnect =>
    apply retirementIdleAbsent merge
    rintro n _ _ ⟨mark, rfl⟩ move
    have expected := (retirementIdleControls merge n).1
    cases move
    expose_names
    have same := Option.some.inj (tracked.symm.trans expected)
    subst cursor
    cases ‹GapControls.Step _ _ _ _ _›
    · have gap : (retirementCursor merge).connected = false ∨
          (retirementCursor merge).acknowledged + 1 < (retirementCursor merge).published := by assumption
      change true = false ∨ 4 < 4 at gap
      rcases gap with impossible | impossible
      · cases impossible
      · exact (Nat.lt_irrefl _) impossible
    · contradiction
  | drainBoot i =>
    apply retirementIdleAbsent merge
    rintro n _ _ rfl move
    have running := (retirementIdleOldMode merge n i).1
    cases move
    cases ‹NativeDrain.Step _ _ _ _ _ _›
    cases running.symm.trans (by assumption : _ = .crashed)
  | expire id =>
    apply retirementIdleAbsent merge
    rintro n _ _ rfl move
    obtain ⟨_, ticket, pending, _⟩ := move.queueExpiry
    exact retirementIdleNoPending merge n id ticket pending
  | attachedBoot =>
    apply retirementIdleAbsent merge
    rintro n _ _ rfl move
    have unattached := (retirementIdleControls merge n).2.1
    cases move
    cases unattached.symm.trans (by assumption : _ = some _)
  | recoverReady id | retireReady id =>
    apply retirementIdleAbsent merge
    rintro n _ _ rfl move
    have absent : ((retirementIdleTail merge).state n).native.savedReady id = none :=
      congrArg (fun f : QuietFiles => f.saved id) (retirementIdleFiles merge n)
    cases move
    cases absent.symm.trans (by assumption : _ = some _)
  | carriedWorkerNudge attempt owed =>
    apply retirementIdleAbsent merge
    rintro n _ _ rfl move
    have absent : ((retirementIdleTail merge).state n).native.drain.workerCancellations attempt = none :=
      (congrArg (fun files : QuietFiles => files.workerCancellations attempt) (retirementIdleFiles merge n)).trans rfl
    cases move
    expose_names
    obtain ⟨_, recorded, _⟩ := allowed
    cases absent.symm.trans recorded
  | cancel i id | authorizeCancel i id =>
    apply retirementIdleAbsent merge
    rintro n _ _ rfl move
    cases move
    cases ‹NativeDrain.Step _ _ _ _ _ _›
    exact retirementIdleNoDrain merge n i (by assumption)
  | choice key =>
    apply retirementIdleAbsent merge
    rintro n _ _ ⟨owed, rfl⟩ move
    cases move
    exact retirementIdleNoCurrent merge n key (‹NativeChoice.idleScope _ _›.1)
  | workerDue id since | workerExhaust id =>
    apply retirementIdleAbsent merge
    rintro n _ _ rfl move
    cases move
    cases ‹NativeWorker.Step _ _ _ _ _ _ _ _ _›
    cases retirementIdleEnded merge n id _ (by assumption : (world _).daemon.attempts id = some ⟨_, .worker, .running⟩)
  | workerSource id since =>
    apply retirementIdleAbsent merge
    rintro n _ _ ⟨owed, rfl⟩ move
    cases move
    cases ‹WorkerDueSource.Step _ _ _ _ _ _ _›
    cases retirementIdleEnded merge n id _ (by assumption : (world _).daemon.attempts id = some ⟨_, .worker, .running⟩)
  | retire id =>
    apply retirementIdleAbsent merge
    rintro n _ _ rfl move
    obtain ⟨_, attempt, _, known, _, _, live, _⟩ := move.retireOlderEffect
    exact live (retirementIdleEnded merge n id attempt known)
  | endObsolete id =>
    apply retirementIdleAbsent merge
    rintro n _ _ rfl move
    cases move
    cases ‹GapControls.Step _ _ _ _ _›
    obtain ⟨attempt, _, _, actual, _, running, _, _⟩ := ‹(GapControls.Cursor.withFleet _ _).olderAttempt _ id›
    cases (retirementIdleEnded merge n id attempt actual).symm.trans running
  | silent owed id =>
    apply retirementIdleAbsent merge
    rintro n _ _ rfl move
    cases move
    obtain ⟨_, known⟩ := ‹(world _).currentArchitect _ id›
    cases retirementIdleEnded merge n id _ known
  | finalized key outcome =>
    apply retirementIdleAbsent merge
    rintro n _ _ ⟨owed, rfl⟩ move
    have absent : ((retirementIdleTail merge).state n).native.finalization.outcomes key = none :=
      congrArg (fun f : QuietFiles => f.finalization.outcomes key) (retirementIdleFiles merge n)
    cases move
    · cases ‹NativeDuties.Step _ _ _ _ _ _ _ _›
      cases ‹NativeFinalization.Step _ _ _ _ _ _›
      cases absent.symm.trans (by assumption)
    · simp [RuleRunner.Rules.creditsWrongDelivery] at *
    · contradiction
  | publishFinal key outcome =>
    apply retirementIdleAbsent merge
    rintro n _ _ rfl move
    have absent : ((retirementIdleTail merge).state n).native.finalization.recorded key = none :=
      congrArg (fun f : QuietFiles => f.finalization.recorded key) (retirementIdleFiles merge n)
    cases move
    cases ‹NativeFinalization.StepWith _ _ _ _ _ _ _›
    cases absent.symm.trans (by assumption)
  | session id sequence =>
    apply retirementIdleAbsent merge
    rintro n _ _ ⟨owed, rfl⟩ move
    have absent : ((retirementIdleTail merge).state n).native.duties.failures id = none :=
      congrArg (fun f : QuietFiles => f.duties.failures id) (retirementIdleFiles merge n)
    cases move
    cases ‹NativeDuties.Step _ _ _ _ _ _ _ _›
    cases absent.symm.trans (by assumption)

#print axioms retirementIdleNoPending
#print axioms retirementIdleNativeServices

noncomputable def retirementIdleFleet (merge : OpaqueMerge.State) : Fleet.State := fleet (retirementClean merge)

theorem retirementFleetFrame (merge : OpaqueMerge.State) (n : Nat) :
    fleet ((retirementIdleTail merge).state n) = retirementIdleFleet merge := retirementIdleFleetFrame merge n

theorem retirementIdleHasGap (merge : OpaqueMerge.State) (n : Nat) :
    ∃ c, ((retirementIdleTail merge).state n).gap = some c :=
  ⟨_, (retirementIdleControls merge n).1⟩

theorem retirementIdleNoAttachment (merge : OpaqueMerge.State) (n : Nat) :
    ((retirementIdleTail merge).state n).modeIssue = none := (retirementIdleControls merge n).2.1

theorem retirementIdleClockRuns (merge : OpaqueMerge.State) : ClockRuns (retirementIdleTail merge) :=
  retirementIdleClock merge

theorem retirementIdleServicesReleaseOperator (merge : OpaqueMerge.State) :
    ReleaseOperatorService (retirementIdleTail merge) := retirementIdleReleaseOperator merge

theorem retirementIdleScopedServices (merge : OpaqueMerge.State) {selects}
    (need : FairContinuation.ScopedNeed selects) : ServicesAt (retirementIdleTail merge) .dispatch selects := by
  intro n recurring
  obtain ⟨m, _, event, _, selected, move, _⟩ := recurring n (Nat.le_refl _)
  let s := (retirementIdleTail merge).state m
  have policy : (retirementIdleTail merge).policy m = Original := by simp [Runner.policy]
  rw [policy] at move
  exfalso
  cases need with
  | conclusion i ep =>
    change (∃ target, event = .drain (.finishSwitch i ep target)) ∨
      event = .drain (.abortSwitch i ep) ∨ (s.modeIssue = some i ∧ _) at selected
    rcases selected with ⟨target, exactEvent⟩ | exactEvent | ⟨attached, _⟩
    · exact noStepWithoutDrain (retirementIdleOldMode merge m i).2 (Or.inl ⟨target, exactEvent⟩) move
    · exact noStepWithoutDrain (retirementIdleOldMode merge m i).2 (Or.inr exactEvent) move
    · cases (retirementIdleNoAttachment merge m).symm.trans attached
  | nativeDisposition i ep addr source =>
    obtain ⟨⟨_, _, draining⟩, _⟩ := selected
    obtain ⟨_, active⟩ := (retirementIdleOldMode merge m i).2
    cases active.symm.trans draining
  | attachedDisposition i ep source =>
    cases (retirementIdleNoAttachment merge m).symm.trans selected.1
  | dutyDisposition i ep duty =>
    obtain ⟨record, _, allowed⟩ := selected
    obtain ⟨_, _, _, _, _, draining, _⟩ := allowed
    obtain ⟨_, active⟩ := (retirementIdleOldMode merge m i).2
    cases active.symm.trans draining
  | preTicketCancellation i attempt source =>
    obtain ⟨_, _, enabled⟩ := selected
    exact retirementIdleNoDrain merge m i enabled.1
  | rejectDecision obligation decision =>
    obtain ⟨guard, _⟩ := selected
    obtain ⟨owed, row, known, _⟩ := guard.1
    change (fleet s).engine.world.dispatch.obligations obligation = some owed at known
    rw [retirementIdleFleetFrame] at known
    cases known

private theorem retirementReadNotOffered (req : RuleRunner.RequestRef) : retirementRead.offered req = none := by
  by_cases same : req = retirementReply
  · subst req; rfl
  · have noneAt := settledAtGrant req
    simpa [retirementRead, retirementArrived, retirementOffered, put, same] using noneAt

private theorem retirementIdleRecorded (merge : OpaqueMerge.State) (n : Nat) (req : RuleRunner.RequestRef)
    (known : RuleRunner.RequestRecorded ((retirementIdleTail merge).state n) req) :
    req = grantRef ∨ req = retirementReply := by
  let s := (retirementIdleTail merge).state n
  have frame : fleet s = fleet (retirementClean merge) := retirementIdleFleetFrame merge n
  cases req with
  | grant id =>
    change (fleet s).grants id ≠ none at known
    rw [frame] at known
    by_cases exactId : id = 3
    · subst id; exact Or.inl rfl
    · change put (fun _ => none) 3 _ id ≠ none at known
      exact (known (by simp [put, exactId])).elim
  | terminal id =>
    change (fleet s).finalRequests id ≠ none at known
    rw [frame] at known
    by_cases exactId : id = 2
    · subst id; exact Or.inr rfl
    · change put (fun _ => none) 2 _ id ≠ none at known
      exact (known (by simp [put, exactId])).elim
  | work id =>
    change (fleet s).workRequests id ≠ none at known
    rw [frame] at known
    exact (known rfl).elim
  | parent id =>
    change (fleet s).engine.pending id ≠ none at known
    rw [frame] at known
    exact (known rfl).elim

theorem retirementIdleSenderServices (merge : OpaqueMerge.State) (p : Part) (action : RuleRunner.SenderAction) :
    SenderService (retirementIdleTail merge) p action := by
  intro n recurring
  obtain ⟨m, _, next, step, _⟩ := recurring n (Nat.le_refl _)
  let s := (retirementIdleTail merge).state m
  change RuleRunner.SenderStep s retirementRead p action next at step
  have blocked (req : RuleRunner.RequestRef) (known : RuleRunner.RequestRecorded s req)
      (fresh : retirementRead.reply req = none) : False := by
    rcases retirementIdleRecorded merge m req known with rfl | rfl <;> cases fresh
  cases step <;> first
  | exact (blocked _ (by assumption) (by assumption)).elim
  | (have absent := retirementReadNotOffered ‹RuleRunner.RequestRef›
     have impossible : none = some () := absent.symm.trans ‹retirementRead.offered _ = some ()›
     cases impossible)

theorem retirementIdleDutyServices (merge : OpaqueMerge.State) (duty : NativeDuties.Duty) (id : SessionId) :
    DutyService (retirementIdleTail merge) duty id := by
  intro n recurring
  obtain ⟨m, _, ⟨_, _, _, step, _⟩, _⟩ := recurring n (Nat.le_refl _)
  obtain ⟨_, _, key, _, _, reader, _, _, after, _⟩ := step.deliveryExactly
  have worldAfter := (congrArg NativeDuties.world after).trans
    (NativeDuties.deliver_current ((retirementIdleTail merge).state m).fleet duty id)
  rw [worldAfter] at reader
  have ended := retirementIdleEnded merge m id ⟨key, .architect, .running⟩ reader.2
  cases ended

#print axioms retirementIdleFleet
#print axioms retirementFleetFrame
#print axioms retirementIdleHasGap
#print axioms retirementIdleNoAttachment
#print axioms retirementIdleClockRuns
#print axioms retirementIdleServicesReleaseOperator
#print axioms retirementIdleScopedServices
#print axioms retirementIdleSenderServices
#print axioms retirementIdleDutyServices

theorem retirementFleetCannotReserve (merge : OpaqueMerge.State) (i : IssueId) (row : Issue) (route : Admission.Route)
    (eligible : (retirementIdleFleet merge).admission.candidate i row route) : False := by
  have known := eligible.1.1
  by_cases exactIssue : i = 0
  · subst i
    have exactRow : (gapStopRow.withStop root (.person 0)) = row := Option.some.inj known
    subst row
    have slotRoute := eligible.2.1
    cases route
    · cases slotRoute
    · rcases slotRoute with bad | bad | bad | bad <;> cases bad
  · change ((world (gapStopRequested merge)).stopFamily root gapStopRow (.person 0)).dispatch.issues i =
      some row at known
    have absent : (world (gapStopRequested merge)).dispatch.issues i = none := by
      change put (put (fun _ => none) 0 _) 0 _ i = none
      simp [put, exactIssue]
    simp [World.stopFamily, root, put, exactIssue, absent] at known

#print axioms retirementFleetCannotReserve

private noncomputable def retirementSuffix (merge : OpaqueMerge.State) : Runner Original :=
  (retirementCleanup merge).join (retirementIdleTail merge) rfl rfl rfl

noncomputable def retirementCounterexampleRun (merge : OpaqueMerge.State) : Runner Original :=
  (retirementPrefix merge).join (retirementSuffix merge) rfl rfl rfl

private inductive RetirementLabel : Part → RuleRunner.Event → Option RuleRunner.SenderAction → Prop where
  | ordinary {p e tag} (known : FixtureLabel p e tag) : RetirementLabel p e tag
  | authored : RetirementLabel .daemon (.gap (.fleet (.start root 3))) none
  | submitted : RetirementLabel .agent (.gap (.fleet (.base (.terminal (.submit 2))))) none
  | answered : RetirementLabel .dispatch (.gap (.fleet (.base (.terminal (.answer 2))))) none
  | begin : RetirementLabel .daemon (.gap (.fleet (.beginRelease 2))) none
  | retire : RetirementLabel .daemon (.retireOlder 3) none
  | endRecorded : RetirementLabel .daemon (.releaseEndInput 2) none
  | finish : RetirementLabel .daemon (.gap (.fleet (.finishRelease 2))) none
  | free : RetirementLabel .daemon (.gap (.fleet (.base (.admission (.release 3))))) none
  | offer : RetirementLabel .dispatch (.sender (.offer retirementReply)) (some (.offer retirementReply))
  | arrive : RetirementLabel .agent (.sender (.arrive retirementReply)) (some (.arrive retirementReply))
  | receive : RetirementLabel .agent (.sender (.receive retirementReply)) (some (.receive retirementReply))

private theorem retirementSuffixLabel (merge : OpaqueMerge.State) (n : Nat) :
    let r := retirementSuffix merge
    RetirementLabel (r.owner n) (r.event n) (r.senderEvent n) := by
  let p := retirementCleanup merge
  let t := retirementIdleTail merge
  change RetirementLabel ((p.join t rfl rfl rfl).owner n) ((p.join t rfl rfl rfl).event n)
    ((p.join t rfl rfl rfl).senderEvent n)
  by_cases early : n < 6
  · have exactCut := ((p.joinBefore t rfl rfl rfl).2 n early)
    rw [exactCut.1, exactCut.2.1, exactCut.2.2]
    rcases n with _ | _ | _ | _ | _ | _ | rest
    · exact .endRecorded
    · exact .finish
    · exact .free
    · exact .offer
    · exact .arrive
    · exact .receive
    · omega
  · obtain ⟨k, rfl⟩ := Nat.exists_eq_add_of_le (Nat.le_of_not_gt early)
    rw [p.joinOwnerAtTail t rfl rfl rfl k, p.joinEventAtTail t rfl rfl rfl k,
      p.joinSenderEventAtTail t rfl rfl rfl k]
    exact .ordinary .tick

private theorem retirementLabel (merge : OpaqueMerge.State) (n : Nat) :
    let r := retirementCounterexampleRun merge
    RetirementLabel (r.owner n) (r.event n) (r.senderEvent n) := by
  let p := retirementPrefix merge
  let t := retirementSuffix merge
  change RetirementLabel ((p.join t rfl rfl rfl).owner n) ((p.join t rfl rfl rfl).event n)
    ((p.join t rfl rfl rfl).senderEvent n)
  by_cases early : n < 16
  · have exactCut := ((p.joinBefore t rfl rfl rfl).2 n early)
    rw [exactCut.1, exactCut.2.1, exactCut.2.2]
    rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | rest
    · exact .ordinary .create
    · exact .ordinary (.eligible _)
    · exact .ordinary .reserve
    · exact .ordinary .grant
    · exact .ordinary .offer
    · exact .ordinary .arrive
    · exact .ordinary .receive
    · exact .ordinary (.reconnect 3)
    · exact .authored
    · exact .ordinary .begin
    · exact .ordinary .rawEnd
    · exact .ordinary .finish
    · exact .submitted
    · exact .answered
    · exact .begin
    · exact .retire
    · omega
  · obtain ⟨k, rfl⟩ := Nat.exists_eq_add_of_le (Nat.le_of_not_gt early)
    rw [p.joinOwnerAtTail t rfl rfl rfl k, p.joinEventAtTail t rfl rfl rfl k,
      p.joinSenderEventAtTail t rfl rfl rfl k]
    exact retirementSuffixLabel merge k

private theorem retirementBoundary {p event tag} (label : RetirementLabel p event tag) :
    BoundaryFacts p event tag := by
  cases label <;> try exact fixtureBoundary (by assumption)
  all_goals constructor <;>
    simp [entryFor, nativeInputAt, Input.isNativeIntake, timedEvent, RuleRunner.Event.capturedFleet,
      DispatchCommand]
  all_goals intro i native equal; cases equal; cases native

private theorem retirementReplyArrived (merge : OpaqueMerge.State) (n : Nat) (req : RuleRunner.RequestRef)
    (taken : (retirementCounterexampleRun merge).senderEvent n = some (.arrive req)) :
    (n = 5 ∧ req = grantRef) ∨ (n = 20 ∧ req = retirementReply) := by
  let p := retirementPrefix merge
  let q := retirementCleanup merge
  let t := retirementIdleTail merge
  change (p.join (q.join t rfl rfl rfl) rfl rfl rfl).senderEvent n = _ at taken
  by_cases early : n < 16
  · rw [((p.joinBefore (q.join t rfl rfl rfl) rfl rfl rfl).2 n early).2.2] at taken
    change prefixSenderEvent n = _ at taken
    rcases n with _ | _ | _ | _ | _ | _ | _ | rest
    all_goals first | exact Or.inl ⟨rfl, (RuleRunner.SenderAction.arrive.inj (Option.some.inj taken)).symm⟩ | cases taken
  · obtain ⟨k, rfl⟩ := Nat.exists_eq_add_of_le (Nat.le_of_not_gt early)
    rw [p.joinSenderEventAtTail (q.join t rfl rfl rfl) rfl rfl rfl k] at taken
    by_cases cleanup : k < 6
    · rw [((q.joinBefore t rfl rfl rfl).2 k cleanup).2.2] at taken
      rcases k with _ | _ | _ | _ | _ | _ | rest
      all_goals first | omega | exact Or.inr ⟨rfl, (RuleRunner.SenderAction.arrive.inj (Option.some.inj taken)).symm⟩ | cases taken
    · obtain ⟨j, rfl⟩ := Nat.exists_eq_add_of_le (Nat.le_of_not_gt cleanup)
      rw [q.joinSenderEventAtTail t rfl rfl rfl j] at taken
      cases taken

noncomputable def retirementCounterexampleInputs (merge : OpaqueMerge.State) : InputTrace :=
  FairContinuation.sampleScript (fun n => entryFor ((retirementCounterexampleRun merge).event n)) (fun _ => true) {}

theorem retirementCounterexampleCausal (merge : OpaqueMerge.State) :
    CausalInputs (retirementCounterexampleRun merge) (retirementCounterexampleInputs merge) := by
  apply sampledCausalInputs _ (fun n => retirementBoundary (retirementLabel merge n)) rfl
  intro n req accepted
  rcases retirementReplyArrived merge n req accepted with ⟨rfl, rfl⟩ | ⟨rfl, rfl⟩ <;>
    intro impossible <;> cases impossible

theorem retirementCounterexampleBoot (merge : OpaqueMerge.State) : Boots (retirementCounterexampleRun merge) := by
  refine ⟨⟨1, 1, 1, rfl⟩, ⟨.a2, rfl⟩, ?_, ?_, rfl, rfl⟩
  · intro cursor tracked
    exact (Option.some.inj tracked).symm
  · intro cursor impossible
    cases impossible

#print axioms retirementCounterexampleRun
#print axioms retirementCounterexampleInputs
#print axioms retirementCounterexampleCausal
#print axioms retirementCounterexampleBoot

end Engine.V7.Contracts.Proofs.R9A
