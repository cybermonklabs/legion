import Engine.Proofs.R9.WakeSelected

namespace Engine.V7.Contracts.Proofs.R9

open Engine.V6 TimedFleet

private theorem noModeAttachment {s : RuleRunner.State} (unattached : s.modeIssue = none)
    (f : TimedFleet.State) : s.keepsMode f := by
  intro i bound
  rw [unattached] at bound
  cases bound

noncomputable def drainResult (s : RuleRunner.State) (i : IssueId) (event : NativeDrain.Event)
    (d : NativeDrain.State) (f : TimedFleet.State) : RuleRunner.State :=
  { s with
    fleet := f
    native := { s.native with
      drain := d
      dutyDrain := Original.afterNativeDutyDrain s i f event
      choice := match event with
        | .transfer .. => s.native.captureChoice s.fleet f
        | _ => s.native.choice }
    gap := s.gap.map fun cursor => { cursor with published := cursor.published + 1 } }

noncomputable def fenceFrom (s : RuleRunner.State) (i : IssueId) (x : Issue) : RuleRunner.State :=
  drainResult s i (.fence i .a1)
    (s.native.drain.setControl i { phase := .draining .a2 .a1, epoch := x.modeEpoch + 1 })
    (NativeDrain.reflect s.fleet i x .a2 (x.modeEpoch + 1))

theorem fencesWhileOffline (s : RuleRunner.State) (i : IssueId) (x : Issue)
    (found : (world s).dispatch.issues i = some x) (unattached : s.modeIssue = none)
    (active : (s.native.drain.ledger s.fleet i).phase = .active .a2)
    (live : (s.native.drain.ledger s.fleet i).process ≠ .crashed)
    (mode : NativeDrain.issueMode x = .a2) (epoch : (s.native.drain.ledger s.fleet i).epoch = x.modeEpoch) :
    RuleRunner.Step Original s .dispatch (.drain (.fence i .a1)) (fenceFrom s i x) := by
  have edge := NativeDrain.Step.fence s.native.drain s.fleet i x .a2 .a1 found live active mode epoch (by decide)
  exact .drain s rfl edge (noModeAttachment unattached _) (Or.inr (Or.inr (by simp [unattached]))) trivial

def changesCursor (s : RuleRunner.State) (event : GapControls.Event) (g : GapControls.State) : RuleRunner.State :=
  { s with fleet := g.fleet, gap := some g.cursor, native := s.native.captureGap s.fleet event g.fleet }

def connectedAt (s : RuleRunner.State) (cursor : GapControls.Cursor) : RuleRunner.State :=
  changesCursor s (.reconnect cursor.published) (cursor.withFleet s.fleet).reconcile

theorem reconnectsInsideDrain (s : RuleRunner.State) (cursor : GapControls.Cursor)
    (tracked : s.gap = some cursor) (unattached : s.modeIssue = none) (offline : cursor.connected = false)
    (limits : Limits) (config : s.native.limits = some limits) :
    RuleRunner.Step Original s .daemon (.gap (.reconnect cursor.published)) (connectedAt s cursor) := by
  refine .gap s tracked (.reconnect (cursor.withFleet s.fleet) (Or.inl offline))
    (RuleRunner.State.keepsModeAtOfKeepsMode (noModeAttachment unattached _)) trivial ?_ ?_
  · simp [RuleRunner.Rules.permitsNativeGap, config]
  · simp [RuleRunner.Rules.permitsDrainGap, config]

def offlineAgain (s : RuleRunner.State) (cursor : GapControls.Cursor) : RuleRunner.State :=
  changesCursor s .disconnect { cursor.withFleet s.fleet with connected := false }

theorem disconnectsInsideDrain (s : RuleRunner.State) (cursor : GapControls.Cursor)
    (tracked : s.gap = some cursor) (unattached : s.modeIssue = none) (online : cursor.connected = true)
    (limits : Limits) (config : s.native.limits = some limits) :
    RuleRunner.Step Original s .daemon (.gap .disconnect) (offlineAgain s cursor) := by
  refine .gap s tracked (.disconnect (cursor.withFleet s.fleet) online)
    (RuleRunner.State.keepsModeAtOfKeepsMode (noModeAttachment unattached _)) trivial ?_ ?_
  · simp [RuleRunner.Rules.permitsNativeGap, config]
  · simp [RuleRunner.Rules.permitsDrainGap, config]

noncomputable def abortFrom (s : RuleRunner.State) (i : IssueId) (x : Issue) : RuleRunner.State :=
  let d := (s.native.drain.handoverGrants s.fleet i .a2 (x.modeEpoch + 1)).setControl i
    { phase := .active .a2, epoch := x.modeEpoch + 1 }
  drainResult s i (.abortSwitch i x.modeEpoch) d (NativeDrain.reflect s.fleet i x .a2 (x.modeEpoch + 1))

theorem abortsWhileOffline (s : RuleRunner.State) (i : IssueId) (x : Issue)
    (found : (world s).dispatch.issues i = some x) (unattached : s.modeIssue = none)
    (active : (s.native.drain.ledger s.fleet i).phase = .draining .a2 .a1)
    (live : (s.native.drain.ledger s.fleet i).process ≠ .crashed)
    (epoch : (s.native.drain.ledger s.fleet i).epoch = x.modeEpoch)
    (ordinary : s.native.drain.coveredAtSwitch s.fleet i (x.modeEpoch + 1))
    (typed : s.native.dutyDrain.covered s.fleet i .a2 (x.modeEpoch - 1)) :
    RuleRunner.Step Original s .dispatch (.drain (.abortSwitch i x.modeEpoch)) (abortFrom s i x) := by
  have edge := NativeDrain.Step.abortSwitch s.native.drain s.fleet i x .a2 .a1 x.modeEpoch
    found live active epoch rfl ordinary
  refine .drain s rfl edge (noModeAttachment unattached _) (Or.inr (Or.inr (by simp [unattached]))) ?_
  change Original.permitsDutyConclusion s i _ _
  rw [active, epoch]
  exact Or.inr (Or.inr typed)

/-- A real reconnect can be followed by disconnect while the same native
cutover is draining. Neither edge installs native mode. This is a local
cycle leg; it does not assert that a booted fair continuation follows it. -/
theorem actualDrainReplayLeg (s : RuleRunner.State) (cursor : GapControls.Cursor) (i epoch : Nat)
    (limits : Limits) (configured : s.native.limits = some limits) (noAttachment : s.modeIssue = none)
    (tracked : s.gap = some cursor) (offline : cursor.connected = false)
    (draining : DutyDrainAt s i epoch) :
    ∃ up down : RuleRunner.State,
      RuleRunner.Step Original s .daemon (.gap (.reconnect cursor.published)) up ∧ DutyDrainAt up i epoch ∧
      (∃ c, up.gap = some c ∧ c.connected = true) ∧ RuleRunner.Step Original up .daemon (.gap .disconnect) down ∧
      DutyDrainAt down i epoch ∧ ∃ c, down.gap = some c ∧ c.connected = false := by
  let up := connectedAt s cursor
  let online := (cursor.withFleet s.fleet).reconcile.cursor
  have upConfig : up.native.limits = some limits := by
    simp [up, connectedAt, changesCursor, RuleRunner.NativeState.captureGap, configured, RuleRunner.NativeState.afterFleet]
  have upLedger : up.native.drain = s.native.drain := by
    simp [up, connectedAt, changesCursor, RuleRunner.NativeState.captureGap, configured, RuleRunner.NativeState.afterFleet]
  have downLedger : (offlineAgain up online).native.drain = up.native.drain := by
    simp [offlineAgain, changesCursor, RuleRunner.NativeState.captureGap, upConfig, RuleRunner.NativeState.afterFleet]
  exact ⟨up, offlineAgain up online, reconnectsInsideDrain s cursor tracked noAttachment offline limits configured,
    (by unfold DutyDrainAt at draining ⊢; rw [upLedger]; exact draining), ⟨online, rfl, rfl⟩,
    disconnectsInsideDrain up online rfl noAttachment rfl limits upConfig,
    (by unfold DutyDrainAt at draining ⊢; rw [downLedger, upLedger]; exact draining), ⟨_, rfl, rfl⟩⟩

def recordCarry (s : RuleRunner.State) (i epoch : Nat) (duty : NativeDuties.Duty)
    (debt : NativeDutyDrain.Debt) : RuleRunner.State :=
  { s with native := { s.native with dutyDrain := s.native.dutyDrain.record i epoch duty ⟨debt, .carry⟩ } }

def tickReplay (s : RuleRunner.State) (cursor : GapControls.Cursor) : RuleRunner.State :=
  changesCursor s (.fleet .tick)
    ((cursor.withFleet s.fleet).afterFleet .daemon { s.fleet with now := s.fleet.now + 1 })

theorem tickReplayStep (s : RuleRunner.State) (cursor : GapControls.Cursor) (limits : Limits)
    (config : s.native.limits = some limits) (unattached : s.modeIssue = none)
    (tracked : s.gap = some cursor) (online : cursor.connected = true) (quiet : s.native.pendingInput = none) :
    RuleRunner.Step Original s .daemon (.gap (.fleet .tick)) (tickReplay s cursor) := by
  let f := { s.fleet with now := s.fleet.now + 1 }
  let g := (cursor.withFleet s.fleet).afterFleet .daemon f
  have native : Original.permitsNativeGap s (.fleet .tick) f := by
    unfold RuleRunner.Rules.permitsNativeGap
    rw [config]
    unfold RuleRunner.Rules.permitsNativeFleet
    rw [config]
    exact ⟨by simp [RuleRunner.Rules.allowsNormal, quiet], trivial⟩
  have drain : Original.permitsDrainGap s (.fleet .tick) f := by
    unfold RuleRunner.Rules.permitsDrainGap
    rw [config]
    unfold RuleRunner.Rules.permitsDrainFleet
    rw [config]
    refine ⟨fun _ row found => ⟨row, found, rfl, rfl⟩, ?_, ?_⟩
    · rintro _ ⟨kind, _⟩ _ queued
      cases kind <;> cases queued
    · rintro _ ⟨kind, _⟩ committed
      cases kind <;> cases committed
  have routed : GapControls.Step .original (cursor.withFleet s.fleet) .daemon (.fleet .tick) g :=
    .native _ (.tick _) (Or.inr online) (Or.inl trivial)
  exact .gap s tracked routed
    (RuleRunner.State.keepsModeAtOfKeepsMode (noModeAttachment unattached _)) (Or.inl rfl) native drain

/-- The actual runner permits a fence, reconnect, carry, tick, disconnect,
and abort in that order. Coverage is checked on the exact post-tick cut. -/
theorem wakeReplayCycleEdges (s : RuleRunner.State) (cursor : GapControls.Cursor) (i : IssueId) (x : Issue)
    (duty : NativeDuties.Duty) (debt : NativeDutyDrain.Debt) (limits : Limits)
    (config : s.native.limits = some limits) (unattached : s.modeIssue = none) (tracked : s.gap = some cursor)
    (found : (world s).dispatch.issues i = some x) (stamped : NativeDrain.issueMode x = .a2)
    (active : (s.native.drain.ledger s.fleet i).phase = .active .a2)
    (live : (s.native.drain.ledger s.fleet i).process ≠ .crashed)
    (epoch : (s.native.drain.ledger s.fleet i).epoch = x.modeEpoch)
    (offline : cursor.connected = false) (quiet : s.native.pendingInput = none) :
    let fence := fenceFrom s i x
    let advancedCursor := { cursor with published := cursor.published + 1 }
    let up := connectedAt fence advancedCursor
    let observed := (advancedCursor.withFleet fence.fleet).reconcile.cursor
    let carried := recordCarry up i x.modeEpoch duty debt
    let tick := tickReplay carried observed
    let down := offlineAgain tick observed
    let row : Issue := { x with modeEpoch := x.modeEpoch + 1, stepless := true }
    up.dutyDrainMayRecord i x.modeEpoch duty ⟨debt, .carry⟩ →
    down.native.drain.coveredAtSwitch down.fleet i (x.modeEpoch + 2) →
    down.native.dutyDrain.covered down.fleet i .a2 x.modeEpoch →
    RuleRunner.Step Original s .dispatch (.drain (.fence i .a1)) fence ∧
    RuleRunner.Step Original fence .daemon (.gap (.reconnect advancedCursor.published)) up ∧
    RuleRunner.Step Original up .dispatch (.dutyDrain i x.modeEpoch duty ⟨debt, .carry⟩) carried ∧
    RuleRunner.Step Original carried .daemon (.gap (.fleet .tick)) tick ∧
    RuleRunner.Step Original tick .daemon (.gap .disconnect) down ∧
    RuleRunner.Step Original down .dispatch (.drain (.abortSwitch i (x.modeEpoch + 1))) (abortFrom down i row) ∧
    (abortFrom down i row).fleet.now = s.fleet.now + 1 := by
  dsimp only
  let fence := fenceFrom s i x
  let advancedCursor := { cursor with published := cursor.published + 1 }
  let up := connectedAt fence advancedCursor
  let observed := (advancedCursor.withFleet fence.fleet).reconcile.cursor
  let carried := recordCarry up i x.modeEpoch duty debt
  let tick := tickReplay carried observed
  let down := offlineAgain tick observed
  let row : Issue := { x with modeEpoch := x.modeEpoch + 1, stepless := true }
  intro carry ordinary typed
  have gapAtFence : fence.gap = some advancedCursor := by
    change s.gap.map _ = some advancedCursor
    rw [tracked]
    rfl
  have carriedConfig : carried.native.limits = some limits := by
    change up.native.limits = some limits
    simp [up, connectedAt, changesCursor, RuleRunner.NativeState.captureGap,
      show fence.native.limits = some limits from config, RuleRunner.NativeState.afterFleet]
  have tickConfig : tick.native.limits = some limits :=
    (RuleRunner.NativeState.captureGapKeepsLimits _ _ _ _).trans carriedConfig
  have carriedQuiet : carried.native.pendingInput = none := by
    change up.native.pendingInput = none
    simp [up, connectedAt, changesCursor, RuleRunner.NativeState.captureGap,
      show fence.native.limits = some limits from config, RuleRunner.NativeState.afterFleet,
      show fence.native.pendingInput = none from quiet]
  have ledger : (down.native.drain.ledger down.fleet i).toControl =
      ⟨.draining .a2 .a1, x.modeEpoch + 1, .running⟩ := by
    have afterDisconnect : down.native.drain = tick.native.drain := by
      simp [down, offlineAgain, changesCursor, RuleRunner.NativeState.captureGap, tickConfig,
        RuleRunner.NativeState.afterFleet]
    have afterTick : tick.native.drain.control = carried.native.drain.control := by
      simp [tick, tickReplay, changesCursor, RuleRunner.NativeState.captureGap, carriedConfig,
        RuleRunner.NativeState.captureFleet, NativeDrain.State.afterFleet]
    have afterReconnect : carried.native.drain = fence.native.drain := by
      change up.native.drain = fence.native.drain
      simp [up, connectedAt, changesCursor, RuleRunner.NativeState.captureGap,
        show fence.native.limits = some limits from config, RuleRunner.NativeState.afterFleet]
    simp only [NativeDrain.State.ledger, afterDisconnect, afterTick, afterReconnect]
    simp [fence, fenceFrom, drainResult, NativeDrain.State.setControl, put]
  have exactRow : (world down).dispatch.issues i = some row := by
    change put (world s).dispatch.issues i (some row) i = some row
    simp [put]
  exact ⟨fencesWhileOffline s i x found unattached active live stamped epoch,
    reconnectsInsideDrain fence advancedCursor gapAtFence unattached offline limits config,
    .dutyDrain _ _ _ _ _ carry, tickReplayStep carried observed limits carriedConfig unattached rfl rfl carriedQuiet,
    disconnectsInsideDrain tick observed rfl unattached rfl limits tickConfig,
    abortsWhileOffline down i row exactRow unattached (congrArg NativeDrain.Control.phase ledger)
      (by change (down.native.drain.ledger down.fleet i).toControl.process ≠ .crashed
          rw [ledger]
          intro impossible
          cases impossible)
      (congrArg NativeDrain.Control.epoch ledger)
      ordinary (by simpa only [row, Nat.add_sub_cancel] using typed), rfl⟩

#print axioms wakeReplayCycleEdges

/-- Replay can advance the clock while connected and draining, without
enabling a native wake. This tick is a real tracked daemon move. -/
theorem trackedDrainingTick (s : RuleRunner.State) (i epoch : Nat) (cursor : GapControls.Cursor) (limits : Limits)
    (config : s.native.limits = some limits) (unattached : s.modeIssue = none)
    (tracked : s.gap = some cursor) (online : cursor.connected = true) (quiet : s.native.pendingInput = none)
    (draining : DutyDrainAt s i epoch) :
    ∃ t, RuleRunner.Step Original s .daemon (.gap (.fleet .tick)) t ∧
      t.fleet.now = s.fleet.now + 1 ∧ DutyDrainAt t i epoch := by
  let t := tickReplay s cursor
  refine ⟨t, tickReplayStep s cursor limits config unattached tracked online quiet, rfl, ?_⟩
  have control : t.native.drain.control = s.native.drain.control := by
    simp [t, tickReplay, changesCursor, RuleRunner.NativeState.captureGap, config,
      RuleRunner.NativeState.captureFleet, NativeDrain.State.afterFleet]
  unfold DutyDrainAt at draining ⊢
  have phase : (t.native.drain.ledger t.fleet i).toControl =
      (s.native.drain.ledger s.fleet i).toControl := by
    simp only [NativeDrain.State.ledger, control]
    rfl
  exact ⟨(congrArg NativeDrain.Control.epoch phase).trans draining.1,
    by obtain ⟨target, known⟩ := draining.2
       exact ⟨target, (congrArg NativeDrain.Control.phase phase).trans known⟩⟩

#print axioms trackedDrainingTick

/-- Either side of the disjoint phase blocks the same-ask wake. This
applies to actual offers, not just labels a scheduler chooses. -/
theorem disconnectedOrDrainingRejectsWake (s : RuleRunner.State) (limits : Limits)
    (configured : s.native.limits = some limits) (key : EscalationKey) (ask : Nat)
    (waiting : CurrentWait s key ask)
    (phase : (∃ c, s.gap = some c ∧ c.connected = false) ∨ ∃ epoch, DutyDrainAt s key.issue epoch) :
    ∀ e t, timedEvent e = some (.base (.engine (.engine (.wakePersonWait key.issue)))) →
      ¬ RuleRunner.Step Original s .daemon e t := by
  intro e t label step
  obtain ⟨owns, online⟩ := offeredWakeNeedsJointCut limits configured key ask waiting step label
  rcases phase with ⟨cursor, tracked, offline⟩ | ⟨epoch, _, target, drained⟩
  · exact Bool.noConfusion (offline.symm.trans (online cursor tracked))
  · obtain ⟨_, _, _, _, active, _⟩ := owns
    cases active.symm.trans drained

#print axioms disconnectedOrDrainingRejectsWake

private theorem startRouting {event : RuleRunner.Event} {key : EscalationKey} {id : SessionId}
    (capture : timedEvent event = some (.start key id)) :
    event = .fleet (.start key id) ∨ event = .gap (.fleet (.start key id)) := by
  cases event <;> try contradiction
  case fleet e => exact Or.inl (congrArg RuleRunner.Event.fleet (Option.some.inj capture))
  case gap e =>
    cases e <;> try contradiction
    exact Or.inr (congrArg (fun a => RuleRunner.Event.gap (.fleet a)) (Option.some.inj capture))
  case duties e =>
    cases e with
    | delivery duty id => cases duty <;> cases capture
    | _ => cases capture
  case dutyInput duty _ => cases duty <;> cases capture
  all_goals cases capture

/-- The same phase split prevents a fresh architect start. Blocking wake
alone is not enough to account for the daemon's independent start service. -/
theorem disconnectedOrDrainingRejectsStart (s : RuleRunner.State) (limits : Limits)
    (configured : s.native.limits = some limits) (key : EscalationKey) (cursor : GapControls.Cursor)
    (trackedBefore : s.gap = some cursor)
    (phase : cursor.connected = false ∨ ∃ epoch, DutyDrainAt s key.issue epoch) :
    ∀ e t id, timedEvent e = some (.start key id) → ¬ RuleRunner.Step Original s .daemon e t := by
  intro e t id label step
  rcases startRouting label with rfl | rfl
  · have absent : s.gap = none := by cases step <;> assumption
    rw [absent] at trackedBefore
    cases trackedBefore
  · cases step
    expose_names
    have same := Option.some.inj (trackedBefore.symm.trans tracked)
    subst_vars
    rcases phase with offline | ⟨epoch, _, target, drained⟩
    · cases move
      exact Bool.noConfusion (offline.symm.trans
        ((show Part.daemon ≠ .daemon ∨ _ from by assumption).resolve_left (fun h => h rfl)))
    · unfold RuleRunner.Rules.permitsNativeGap at native
      rw [configured] at native
      unfold RuleRunner.Rules.permitsNativeFleet at native
      rw [configured] at native
      obtain ⟨_, _, _, _, active, _⟩ := native.2.2.2.resolve_right (by decide)
      cases active.symm.trans drained

#print axioms disconnectedOrDrainingRejectsStart

#print axioms actualDrainReplayLeg
#print axioms fenceFrom
#print axioms fencesWhileOffline
#print axioms connectedAt
#print axioms reconnectsInsideDrain
#print axioms offlineAgain
#print axioms disconnectsInsideDrain
#print axioms abortFrom
#print axioms abortsWhileOffline
#print axioms recordCarry
#print axioms tickReplay
#print axioms tickReplayStep
#print axioms drainResult
#print axioms changesCursor

end Engine.V7.Contracts.Proofs.R9
