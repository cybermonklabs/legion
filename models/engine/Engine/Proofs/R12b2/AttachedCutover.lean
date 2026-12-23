import Engine.Proofs.R12b2.Violations
import Engine.Proofs.FairContinuation.Prefix

noncomputable section

namespace Engine.V7.Proofs.R12b2.AttachedCutover

open Engine.V6 Contracts OpaqueModeDrain

private def row : V3.IssueRow := ⟨.todo, true, ⟨1, 0⟩⟩
private def oldStart : Effect := ⟨8, .start, .a2, 0⟩
private def bootState (merge : OpaqueMerge.State) : RuleRunner.State := {
  fleet := { fleet := { engine := { world := {}, capacity := 1 } } }
  merge
  mode := initial .a2
  modeIssue := some 0
  native := { limits := some {} } }

private def create : TimedFleet.Event := .base (.engine (.engine (.create 0)))
private def createdFleet (s : TimedFleet.State) : TimedFleet.State :=
  let w := NativeDrain.world s
  { s with fleet := { s.fleet with engine := { s.fleet.engine with world := {
    w with dispatch := w.dispatch.createIssue 0 none row } } } }

private def created (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := bootState merge
  let next := createdFleet s.fleet
  { s with fleet := next, native := s.native.captureFleet s.fleet create next }

private theorem createStep (variant : Variant) (merge : OpaqueMerge.State) :
    RuleRunner.Step { mode := variant } (bootState merge) .dispatch (.fleet create) (created merge) := by
  let s := bootState merge
  let t := (created merge).fleet
  have step : TimedFleet.Step s.fleet .dispatch create t :=
    .base _ _ _ _ (.engine _ _ _ _ (.engine _ _ _ _ (.create _ 0 none row rfl rfl) rfl) trivial trivial) trivial trivial
  have drain : (show Rules from { mode := variant }).permitsDrainFleet s create t := by
    refine ⟨?_, ?_, ?_⟩
    · intro i x found; cases found
    · rintro _ ⟨kind, _⟩ _ impossible; cases kind <;> cases impossible
    · rintro _ ⟨kind, _⟩ impossible; cases kind <;> cases impossible
  exact .fleet s (.native step) (by intro i h; have same := Option.some.inj h; subst i; exact ⟨_, rfl, rfl, rfl⟩)
    rfl trivial (Or.inl rfl) ⟨trivial, trivial⟩ drain

private def attach (s : RuleRunner.State) (event : OpaqueModeDrain.Event) (mode : OpaqueModeDrain.State) :
    RuleRunner.State :=
  { s with
    fleet := RuleRunner.reflectMode s.fleet 0 mode
    mode
    native := s.native.afterAttachedMode s.fleet 0 mode event }

private def queued (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := created merge
  attach s (.queue oldStart) (s.mode.enqueue oldStart)

private def fenced (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := queued merge
  attach s (.fence .a1) (s.mode.fence .a2 .a1)

private def cancel (s : RuleRunner.State) : RuleRunner.State :=
  attach s (.dispose oldStart.id .cancelled) (s.mode.recordDisposition oldStart.id .cancelled)

private def finish (s : RuleRunner.State) : RuleRunner.State :=
  attach s (.finishSwitch 1 .a1) { s.mode with phase := .active .a1 }

private def crash (s : RuleRunner.State) : RuleRunner.State :=
  attach s .crash { s.mode with process := .crashed }

private def reboot (s : RuleRunner.State) : RuleRunner.State :=
  attach s .boot { s.mode with process := .recovered }

private def commit (s : RuleRunner.State) : RuleRunner.State :=
  attach s (.commit oldStart) (s.mode.recordCommit oldStart)

private theorem available {s : OpaqueModeDrain.State} (h : s.process ≠ .crashed) : s.available := h

private theorem queueStep (v : Variant) (merge : OpaqueMerge.State) :
    RuleRunner.Step { mode := v } (created merge) .daemon (.mode (.queue oldStart)) (queued merge) :=
  .mode _ (.queue _ oldStart (available (by decide : Process.running ≠ .crashed)) rfl rfl rfl)
    rfl ⟨_, rfl, rfl, rfl⟩ ⟨trivial, fun h => by cases h⟩

private theorem fenceStep (v : Variant) (merge : OpaqueMerge.State) :
    RuleRunner.Step { mode := v } (queued merge) .dispatch (.mode (.fence .a1)) (fenced merge) :=
  .mode _ (.fence _ .a2 .a1 (available (by decide : Process.running ≠ .crashed)) rfl (by decide))
    rfl ⟨_, rfl, rfl, rfl⟩ ⟨⟨.a2, rfl⟩, fun _ => ⟨rfl, rfl, rfl⟩⟩

private theorem cancelStep (v : Variant) (merge : OpaqueMerge.State) :
    RuleRunner.Step { mode := v } (fenced merge) .dispatch (.mode (.dispose 8 .cancelled)) (cancel (fenced merge)) :=
  .mode _ (.dispose _ .a2 .a1 oldStart .cancelled (available (by decide : Process.running ≠ .crashed)) rfl rfl rfl rfl)
    rfl ⟨_, rfl, rfl, rfl⟩ ⟨trivial, fun h => by cases h⟩

private theorem covered {s : OpaqueModeDrain.State} (effects : s.effects = put (fun _ => none) 8 (some oldStart))
    (done : s.dispositions 8 = some .cancelled) : s.covered := by
  intro id effect found
  by_cases same : id = 8
  · subst id; exact ⟨.cancelled, done⟩
  · simp [effects, put, same] at found

private theorem emptyNativeSwitch (s : RuleRunner.State)
    (noRows : ∀ a, (s.native.drain.rows 0).effects a = none)
    (noOccupied : s.fleet.fleet.occupied = []) :
    s.native.drain.coveredAtSwitch s.fleet 0 1 := by
  apply NativeDrain.State.coveredAtSwitchOfNoneHeld
  · intro a e saved
    change (s.native.drain.rows 0).effects a = some e at saved
    rw [noRows] at saved
    cases saved
  · intro id held
    obtain ⟨res, present, _⟩ := held
    rw [noOccupied] at present
    cases present

private theorem finishStep (v : Variant) (merge : OpaqueMerge.State) :
    RuleRunner.Step { mode := v } (cancel (fenced merge)) .dispatch (.mode (.finishSwitch 1 .a1))
      (finish (cancel (fenced merge))) := by
  exact .mode _ (.finishSwitch _ .a2 .a1 1 (available (by decide : Process.running ≠ .crashed)) rfl rfl
    (Or.inl (covered rfl rfl))) rfl ⟨_, rfl, rfl, rfl⟩
    ⟨Or.inl (emptyNativeSwitch _ (fun _ => rfl) rfl), fun _ => ⟨rfl, rfl, rfl⟩⟩

private theorem crashStep (v : Variant) (merge : OpaqueMerge.State) :
    RuleRunner.Step { mode := v } (fenced merge) .dispatch (.mode .crash) (crash (fenced merge)) :=
  .mode _ (.crash _ (available (by decide : Process.running ≠ .crashed))) rfl ⟨_, rfl, rfl, rfl⟩
    ⟨trivial, fun _ => ⟨rfl, rfl, rfl⟩⟩

private theorem bootStep (v : Variant) (merge : OpaqueMerge.State) :
    RuleRunner.Step { mode := v } (crash (fenced merge)) .dispatch (.mode .boot) (reboot (crash (fenced merge))) :=
  .mode _ (.boot _ rfl) rfl ⟨_, rfl, rfl, rfl⟩ ⟨trivial, fun _ => ⟨rfl, rfl, rfl⟩⟩

private theorem recoveredCancel (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (reboot (crash (fenced merge))) .dispatch (.mode (.dispose 8 .cancelled))
      (cancel (reboot (crash (fenced merge)))) :=
  .mode _ (.dispose _ .a2 .a1 oldStart .cancelled (available (by decide : Process.recovered ≠ .crashed)) rfl rfl rfl rfl)
    rfl ⟨_, rfl, rfl, rfl⟩ ⟨trivial, fun h => by cases h⟩

private theorem recoveredFinish (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (cancel (reboot (crash (fenced merge)))) .dispatch (.mode (.finishSwitch 1 .a1))
      (finish (cancel (reboot (crash (fenced merge))))) :=
  .mode _ (.finishSwitch _ .a2 .a1 1 (available (by decide : Process.recovered ≠ .crashed)) rfl rfl
      (Or.inl (covered rfl rfl))) rfl ⟨_, rfl, rfl, rfl⟩
    ⟨Or.inl (emptyNativeSwitch _ (fun _ => rfl) rfl), fun _ => ⟨rfl, rfl, rfl⟩⟩

private theorem skippedFinish (merge : OpaqueMerge.State) :
    RuleRunner.Step { mode := .uncheckedRecoveryDrain } (reboot (crash (fenced merge))) .dispatch
      (.mode (.finishSwitch 1 .a1)) (finish (reboot (crash (fenced merge)))) :=
  .mode _ (.finishSwitch _ .a2 .a1 1 (available (by decide : Process.recovered ≠ .crashed)) rfl rfl
      (Or.inr ⟨rfl, rfl⟩)) rfl ⟨_, rfl, rfl, rfl⟩ ⟨Or.inr ⟨rfl, rfl⟩, fun _ => ⟨rfl, rfl, rfl⟩⟩

private theorem staleCommit (merge : OpaqueMerge.State) :
    RuleRunner.Step { mode := .uncheckedEpoch } (finish (cancel (fenced merge))) .daemon (.mode (.commit oldStart))
      (commit (finish (cancel (fenced merge)))) :=
  .mode _ (.commit _ oldStart (available (by decide : Process.running ≠ .crashed)) rfl rfl (Or.inr rfl))
    rfl ⟨_, rfl, rfl, rfl⟩ ⟨Or.inr (Or.inr rfl), fun h => by cases h⟩

private theorem commitEpoch {s t : RuleRunner.State} {p effect}
    (edge : RuleRunner.Step Original s p (.mode (.commit effect)) t) : effect.epoch = s.mode.epoch := by
  cases edge
  cases ‹OpaqueModeDrain.Step _ _ _ _ _›
  expose_names
  exact current.resolve_right (by intro h; cases h)

private theorem commonFence (v : Variant) (merge : OpaqueMerge.State) :
    RuleRunner.Path { mode := v } (bootState merge) (fenced merge) :=
  .next (.next (.next .initial (createStep v merge)) (queueStep v merge)) (fenceStep v merge)

/-- A queued start from before the fence is cancellable; the epoch fault still
accepts that exact old effect after the switch. -/
theorem bootedOpaqueStaleStart (merge : OpaqueMerge.State) :
    ∃ before after : RuleRunner.State, ∃ effect : Effect,
      RuleRunner.Path Original (bootState merge) before ∧
      RuleRunner.Path { mode := .uncheckedEpoch } (bootState merge) before ∧
      before.modeIssue = some 0 ∧ before.mode.effects effect.id = some effect ∧
      effect.kind = .start ∧ effect.epoch < before.mode.epoch ∧
      (∀ p next, ¬ RuleRunner.Step Original before p (.mode (.commit effect)) next) ∧
      RuleRunner.Step { mode := .uncheckedEpoch } before .daemon (.mode (.commit effect)) after ∧
      after.mode.receipts effect.id = some before.mode.epoch := by
  refine ⟨finish (cancel (fenced merge)), _, oldStart, ?_, ?_, rfl, rfl, rfl, Nat.lt_succ_self 0,
    ?_, staleCommit merge, rfl⟩
  · exact .next (.next (commonFence .original merge) (cancelStep .original merge)) (finishStep .original merge)
  · exact .next (.next (commonFence .uncheckedEpoch merge) (cancelStep .uncheckedEpoch merge))
      (finishStep .uncheckedEpoch merge)
  · intro p t edge
    have zeroEqualsOne : (0 : Nat) = 1 := commitEpoch edge
    cases zeroEqualsOne

/-- Both profiles reboot with the disposition still absent. Only the original
requires an actual disposition before finishing that switch. -/
theorem bootedOpaqueCrashDrain (merge : OpaqueMerge.State) :
    ∃ before goodDone badDone : RuleRunner.State, ∃ effect : Effect,
      RuleRunner.Path Original (bootState merge) before ∧
      RuleRunner.Path { mode := .uncheckedRecoveryDrain } (bootState merge) before ∧
      before.modeIssue = some 0 ∧ before.mode.process = .recovered ∧
      before.mode.effects effect.id = some effect ∧ before.mode.dispositions effect.id = none ∧
      RuleRunner.Step Original before .dispatch (.mode (.dispose effect.id .cancelled))
        (cancel before) ∧
      RuleRunner.Step Original (cancel before) .dispatch (.mode (.finishSwitch 1 .a1)) goodDone ∧
      RuleRunner.Step { mode := .uncheckedRecoveryDrain } before .dispatch (.mode (.finishSwitch 1 .a1)) badDone ∧
      goodDone.mode.dispositions effect.id = some .cancelled ∧ badDone.mode.dispositions effect.id = none := by
  refine ⟨reboot (crash (fenced merge)), _, _, oldStart, ?_, ?_, rfl, rfl, rfl, rfl,
    recoveredCancel merge, recoveredFinish merge, skippedFinish merge, rfl, rfl⟩
  · exact .next (.next (commonFence .original merge) (crashStep .original merge)) (bootStep .original merge)
  · exact .next (.next (commonFence .uncheckedRecoveryDrain merge) (crashStep .uncheckedRecoveryDrain merge))
      (bootStep .uncheckedRecoveryDrain merge)

private def nativeRequest : TerminalRequest := .stop ⟨0, 0⟩ (.person 0) 0 0
private def nativeEffect : Effect := ⟨6, .terminalRequest, .a2, 0⟩
private def nativeAddress : NativeDrain.Addr := (.terminalRequest, 6)
private def submitNative : TimedFleet.Event := .base (.terminal (.submit 6))
private def recoveryFault : Rules := { mode := .uncheckedRecoveryDrain }

private def nativeQueued (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := created merge
  let f := s.fleet
  let next := { f with fleet := { f.fleet with finalRequests := put f.fleet.finalRequests 6 (some nativeRequest) } }
  { s with fleet := next, native := s.native.captureFleet f submitNative next }

private def nativeFence (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := nativeQueued merge
  attach s (.fence .a1) (s.mode.fence .a2 .a1)

private def nativeRecovered (merge : OpaqueMerge.State) : RuleRunner.State := reboot (crash (nativeFence merge))

private def cancelledNative (s : RuleRunner.State) : RuleRunner.State :=
  let rows := (s.native.drain.rows 0).dispose nativeAddress .cancelled
  { s with native := { s.native with drain := s.native.drain.setRows 0 rows } }

private theorem submitNativeStep (v : Variant) (merge : OpaqueMerge.State) :
    RuleRunner.Step { mode := v } (created merge) .agent (.fleet submitNative) (nativeQueued merge) := by
  let s := created merge
  let t := (nativeQueued merge).fleet
  let x : Issue := { row := row }
  have allowed : nativeRequest.submittable (world s) := ⟨x, rfl, rfl, rfl, rfl, (by intro a h; cases h)⟩
  have step : TimedFleet.Step s.fleet .agent submitNative t :=
    .base s.fleet .agent (.terminal (.submit 6)) _
      (.terminal s.fleet.fleet .agent (.submit 6) _ (.submit s.fleet.fleet.terminal 6 nativeRequest rfl allowed)
        trivial) trivial trivial
  have guard : (show Rules from { mode := v }).permitsDrainFleet s submitNative t := by
    refine ⟨fun _ x h => ⟨x, h, rfl, rfl⟩, ?_, ?_⟩
    · rintro i ⟨kind, id⟩ effect queued
      cases kind <;> try cases queued
      change (if decide (6 = id ∧ s.fleet.fleet.finalRequests id = none) &&
        (t.fleet.finalRequests id).any (fun req => decide (req.key.issue = i)) then _ else none) = some effect at queued
      by_cases correctId : id = 6
      · subst id
        by_cases owner : i = 0
        · subst i
          have eq : nativeEffect = effect := Option.some.inj queued
          subst effect
          have active : (s.native.drain.ledger s.fleet 0).activeAt x nativeEffect :=
            ⟨(by decide : Process.running ≠ .crashed), rfl, rfl, rfl, rfl⟩
          cases v <;> first | exact ⟨rfl, rfl, x, rfl, active⟩ | exact ⟨rfl, rfl, x, rfl, Or.inl active⟩
        · change (if decide ((0 : IssueId) = i) then _ else none) = some effect at queued
          simp [Ne.symm owner] at queued
      · simp [Ne.symm correctId] at queued
    · rintro _ ⟨kind, _⟩ no; cases kind <;> cases no
  exact .fleet _ (.native step) (by intro i h; have same := Option.some.inj h; subst i; exact ⟨x, rfl, rfl, rfl⟩)
    rfl trivial (Or.inl rfl) ⟨trivial, trivial⟩ guard

private theorem nativeRecoveryPrefix (v : Variant) (merge : OpaqueMerge.State) :
    RuleRunner.Path { mode := v } (bootState merge) (nativeRecovered merge) := by
  have fenced : RuleRunner.Step { mode := v } (nativeQueued merge) .dispatch (.mode (.fence .a1)) (nativeFence merge) :=
    .mode _ (.fence _ .a2 .a1 (available (by decide : Process.running ≠ .crashed)) rfl (by decide))
      rfl ⟨_, rfl, rfl, rfl⟩ ⟨⟨.a2, rfl⟩, fun _ => ⟨rfl, rfl, rfl⟩⟩
  have crashed : RuleRunner.Step { mode := v } (nativeFence merge) .dispatch (.mode .crash) (crash (nativeFence merge)) :=
    .mode _ (.crash _ (available (by decide : Process.running ≠ .crashed))) rfl ⟨_, rfl, rfl, rfl⟩
      ⟨trivial, fun _ => ⟨rfl, rfl, rfl⟩⟩
  have booted : RuleRunner.Step { mode := v } (crash (nativeFence merge)) .dispatch (.mode .boot) (nativeRecovered merge) :=
    .mode _ (.boot _ rfl) rfl ⟨_, rfl, rfl, rfl⟩ ⟨trivial, fun _ => ⟨rfl, rfl, rfl⟩⟩
  exact .next (.next (.next (.next (.next .initial (createStep v merge)) (submitNativeStep v merge)) fenced) crashed) booted

private theorem cancelNativeStep (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (nativeRecovered merge) .dispatch (.drain (.cancel 0 nativeAddress))
      (cancelledNative (nativeRecovered merge)) := by
  let s := nativeRecovered merge
  have underlying : NativeDrain.Step s.native.drain s.fleet .dispatch (.cancel 0 nativeAddress)
      (cancelledNative s).native.drain s.fleet :=
    .cancel _ _ 0 nativeAddress nativeEffect
      ⟨(by decide : Process.recovered ≠ .crashed), .a2, .a1, rfl⟩
      ⟨⟨rfl, rfl, rfl, by decide⟩, rfl⟩ (by intro no; cases no) (by intro gen no; cases no)
  exact .drain s rfl underlying (by intro i h; have same := Option.some.inj h; subst i; exact ⟨_, rfl, rfl, rfl⟩)
    (Or.inr (Or.inr (by intro impossible; cases impossible)))

private theorem noneHeld {f : TimedFleet.State} (empty : f.fleet.occupied = []) :
    ∀ id, ¬ NativeDrain.HeldPendingGrant f 0 id := by
  intro id held
  obtain ⟨_, present, _⟩ := held
  rw [empty] at present
  cases present

private theorem nativeCleanFinish (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (cancelledNative (nativeRecovered merge)) .dispatch (.mode (.finishSwitch 1 .a1))
      (finish (cancelledNative (nativeRecovered merge))) := by
  let s := cancelledNative (nativeRecovered merge)
  have cover : s.native.drain.coveredAtSwitch s.fleet 0 1 := by
    apply NativeDrain.State.coveredAtSwitchOfNoneHeld _ _ _ _ _ (noneHeld rfl)
    intro addr e found
    change (s.native.drain.rows 0).effects addr = some e at found
    obtain ⟨kind, id⟩ := addr
    cases kind <;> try cases found
    by_cases one : id = 6
    · subst id
      exact ⟨.cancelled, rfl⟩
    · simp [s, cancelledNative, nativeRecovered, reboot, crash, nativeFence, attach,
        nativeQueued, RuleRunner.NativeState.afterAttachedMode, RuleRunner.NativeState.captureFleet,
        NativeDrain.State.switchAttachedGrants, NativeDrain.State.followAttached, NativeDrain.State.setControl,
        NativeDrain.State.setRows, NativeDrain.Rows.dispose, NativeDrain.State.afterFleet, NativeDrain.captureQueue,
        submitNative, nativeAddress, put, Ne.symm one] at found
  exact .mode _ (.finishSwitch _ .a2 .a1 1 (available (by decide : Process.recovered ≠ .crashed)) rfl rfl
    (Or.inl (by intro _ _ absent; cases absent))) rfl ⟨_, rfl, rfl, rfl⟩
    ⟨Or.inl cover, fun _ => ⟨rfl, rfl, rfl⟩⟩

private theorem skipsNativeFinish (merge : OpaqueMerge.State) :
    RuleRunner.Step recoveryFault (nativeRecovered merge) .dispatch (.mode (.finishSwitch 1 .a1))
      (finish (nativeRecovered merge)) :=
  .mode _ (.finishSwitch _ .a2 .a1 1 (available (by decide : Process.recovered ≠ .crashed)) rfl rfl
    (Or.inl (by intro _ _ absent; cases absent))) rfl ⟨_, rfl, rfl, rfl⟩
    ⟨Or.inr ⟨rfl, rfl⟩, fun _ => ⟨rfl, rfl, rfl⟩⟩

/-- A real terminal submission creates the unresolved row in the native
ledger while the attached issue's opaque queue remains empty. -/
theorem bootedNativeRecoveryDrain (merge : OpaqueMerge.State) :
    ∃ before disposed good bad : RuleRunner.State, ∃ effect : Effect,
      RuleRunner.Path Original (bootState merge) before ∧
      RuleRunner.Path recoveryFault (bootState merge) before ∧
      before.modeIssue = some 0 ∧ before.mode.effects effect.id = none ∧
      effect.kind ≠ .mergeAuthorization ∧
      (before.native.drain.rows 0).effects (NativeDrain.address effect) = some effect ∧
      (before.native.drain.rows 0).dispositions (NativeDrain.address effect) = none ∧
      RuleRunner.Step Original before .dispatch (.drain (.cancel 0 (NativeDrain.address effect))) disposed ∧
      RuleRunner.Step Original disposed .dispatch (.mode (.finishSwitch 1 .a1)) good ∧
      RuleRunner.Step recoveryFault before .dispatch (.mode (.finishSwitch 1 .a1)) bad ∧
      (disposed.native.drain.rows 0).dispositions (NativeDrain.address effect) = some .cancelled ∧
      (bad.native.drain.rows 0).dispositions (NativeDrain.address effect) = none := by
  refine ⟨nativeRecovered merge, _, _, _, nativeEffect, nativeRecoveryPrefix .original merge,
    nativeRecoveryPrefix .uncheckedRecoveryDrain merge, rfl, rfl, by decide, rfl, rfl,
    cancelNativeStep merge, nativeCleanFinish merge, skipsNativeFinish merge, rfl, ?_⟩
  change (((nativeRecovered merge).native.drain.handoverGrants (nativeRecovered merge).fleet 0 .a1 1).rows 0)
    .dispositions nativeAddress = none
  rw [NativeDrain.State.handoverGrantsNoneHeld _ _ _ _ (noneHeld rfl)]
  rfl

private def followingTick (s : RuleRunner.State) : RuleRunner.State :=
  let f := { s.fleet with now := s.fleet.now + 1 }
  { s with fleet := f, native := s.native.captureFleet s.fleet .tick f }

private theorem attachedTick {v : Variant} (s : RuleRunner.State) (kept : s.keepsMode s.fleet)
    (cfg : s.native.limits = some {}) (buffer : s.native.pendingInput = none) (gap : s.gap = none) :
    RuleRunner.Step { mode := v } s .daemon (.fleet .tick) (followingTick s) := by
  let rules : Rules := { mode := v }
  have drain : rules.permitsDrainFleet s .tick (followingTick s).fleet := by
    unfold RuleRunner.Rules.permitsDrainFleet
    rw [cfg]
    refine ⟨fun _ x h => ⟨x, h, rfl, rfl⟩, ?_, ?_⟩
    · rintro _ ⟨kind, _⟩ _ no; cases kind <;> cases no
    · rintro _ ⟨kind, _⟩ no; cases kind <;> cases no
  have timing : rules.permitsNativeFleet s .tick (followingTick s).fleet := by
    simp [RuleRunner.Rules.permitsNativeFleet, cfg, RuleRunner.Rules.allowsNormal, buffer]
  have frame : s.keepsMode (followingTick s).fleet := kept
  exact .fleet _ (.native (.tick _)) (RuleRunner.State.keepsModeAtOfKeepsMode frame) gap trivial
    (Or.inl rfl) timing drain

private def opaqueStaleState (fault : Bool) (merge : OpaqueMerge.State) : Nat → RuleRunner.State
  | 0 => bootState merge
  | 1 => created merge
  | 2 => queued merge
  | 3 => fenced merge
  | 4 => cancel (fenced merge)
  | 5 => finish (cancel (fenced merge))
  | _ =>
    let s := finish (cancel (fenced merge))
    if fault then commit s else followingTick s

private def opaqueStaleEvent (fault : Bool) : Nat → RuleRunner.Event
  | 0 => .fleet create
  | 1 => .mode (.queue oldStart)
  | 2 => .mode (.fence .a1)
  | 3 => .mode (.dispose 8 .cancelled)
  | 4 => .mode (.finishSwitch 1 .a1)
  | _ => if fault then .mode (.commit oldStart) else .fleet .tick

private def opaqueStaleOwner : Nat → Part
  | 0 | 2 | 3 | 4 => .dispatch
  | _ => .daemon

private theorem opaqueStaleEdges (merge : OpaqueMerge.State) (n : Nat) (inside : n < 6) :
    ComposedStep Original (opaqueStaleState false merge n) {} (opaqueStaleOwner n) (opaqueStaleEvent false n) none
      (opaqueStaleState false merge (n + 1)) {} ∧
    ComposedStep { mode := .uncheckedEpoch } (opaqueStaleState true merge n) {}
      (opaqueStaleOwner n) (opaqueStaleEvent true n) none (opaqueStaleState true merge (n + 1)) {} := by
  rcases n with _ | _ | _ | _ | _ | _ | n
  · exact ⟨⟨createStep .original merge, rfl, Or.inr (Or.inl trivial)⟩,
      ⟨createStep .uncheckedEpoch merge, rfl, Or.inr (Or.inl trivial)⟩⟩
  · exact ⟨⟨queueStep .original merge, rfl, Or.inr (Or.inl trivial)⟩,
      ⟨queueStep .uncheckedEpoch merge, rfl, Or.inr (Or.inl trivial)⟩⟩
  · exact ⟨⟨fenceStep .original merge, rfl, Or.inr (Or.inl trivial)⟩,
      ⟨fenceStep .uncheckedEpoch merge, rfl, Or.inr (Or.inl trivial)⟩⟩
  · exact ⟨⟨cancelStep .original merge, rfl, Or.inr (Or.inl trivial)⟩,
      ⟨cancelStep .uncheckedEpoch merge, rfl, Or.inr (Or.inl trivial)⟩⟩
  · exact ⟨⟨finishStep .original merge, rfl, Or.inr (Or.inl trivial)⟩,
      ⟨finishStep .uncheckedEpoch merge, rfl, Or.inr (Or.inl trivial)⟩⟩
  · have keep : (finish (cancel (fenced merge))).keepsMode (finish (cancel (fenced merge))).fleet := by
      intro i atIssue
      have same := Option.some.inj atIssue
      subst i
      exact ⟨_, rfl, rfl, rfl⟩
    exact ⟨⟨attachedTick _ keep rfl rfl rfl, rfl, Or.inr (Or.inl trivial)⟩,
      ⟨staleCommit merge, rfl, Or.inr (Or.inl trivial)⟩⟩
  · omega

theorem indexedOpaqueStaleStart (merge : OpaqueMerge.State) :
    ∃ (good : Contracts.FairContinuation.Prefix Original 6)
      (bad : Contracts.FairContinuation.Prefix { mode := .uncheckedEpoch } 6),
      (∀ n ≤ 5, good.state n = bad.state n ∧ good.sender n = bad.sender n) ∧
      (∀ n < 5, good.owner n = bad.owner n ∧ good.event n = bad.event n ∧ good.senderEvent n = bad.senderEvent n) ∧
      good.state 0 = bootState merge ∧ good.event 5 = .fleet .tick ∧
      bad.event 5 = .mode (.commit oldStart) ∧
      (bad.state 5).modeIssue = some 0 ∧ (bad.state 5).mode.effects 8 = some oldStart ∧
      oldStart.epoch < (bad.state 5).mode.epoch ∧ (bad.state 6).mode.receipts 8 = some (bad.state 5).mode.epoch := by
  let good : Contracts.FairContinuation.Prefix Original 6 :=
    ⟨opaqueStaleState false merge, fun _ => {}, opaqueStaleOwner, opaqueStaleEvent false, fun _ => none,
      fun n inside => (opaqueStaleEdges merge n inside).1⟩
  let bad : Contracts.FairContinuation.Prefix { mode := .uncheckedEpoch } 6 :=
    ⟨opaqueStaleState true merge, fun _ => {}, opaqueStaleOwner, opaqueStaleEvent true, fun _ => none,
      fun n inside => (opaqueStaleEdges merge n inside).2⟩
  refine ⟨good, bad, ?_, ?_, rfl, rfl, rfl, rfl, rfl, Nat.lt_succ_self 0, rfl⟩
  · intro n before
    rcases n with _ | _ | _ | _ | _ | _ | n <;> first | exact ⟨rfl, rfl⟩ | omega
  · intro n before
    rcases n with _ | _ | _ | _ | _ | n <;> first | exact ⟨rfl, rfl, rfl⟩ | omega

#print axioms indexedOpaqueStaleStart

#print axioms bootedNativeRecoveryDrain

#print axioms bootedOpaqueStaleStart
#print axioms bootedOpaqueCrashDrain

end Engine.V7.Proofs.R12b2.AttachedCutover
