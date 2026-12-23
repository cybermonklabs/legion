import Engine.Proofs.R12b2.Violations
import Engine.Proofs.FairContinuation.Prefix
import Engine.Proofs.R12b2.EmptyFleetServices
import Engine.Proofs.R12b2.ModeDutyFrame
import Engine.Proofs.Ownership.ModeFence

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
    native := { s.native.afterAttachedMode s.fleet 0 mode event with
      dutyDrain := Original.afterAttachedDutyDrain s 0 event } }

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
    (noOccupied : s.fleet.fleet.occupied = []) (workers : s.native.drain.workerCovered s.fleet 0) :
    s.native.drain.coveredAtSwitch s.fleet 0 1 := by
  refine NativeDrain.State.coveredAtSwitchOfNoneHeld _ _ _ _ ?_ ?_ workers
  · intro a e saved
    change (s.native.drain.rows 0).effects a = some e at saved
    rw [noRows] at saved
    cases saved
  · intro id held
    obtain ⟨res, present, _⟩ := held
    rw [noOccupied] at present
    cases present

private theorem attachedDutiesReady (rules : Rules) (s : RuleRunner.State)
    (phase : s.mode.phase = .draining .a2 .a1) (stamp : s.mode.epoch = 1)
    (clean : s.native.dutyDrain = {}) (noSource : ∀ duty, NativeDutyDrain.source s.fleet duty = none) :
    rules.permitsAttachedDutyDrain s 0 (.finishSwitch 1 .a1) := by
  unfold RuleRunner.Rules.permitsAttachedDutyDrain RuleRunner.Rules.permitsDutyConclusion
  rw [phase, stamp, clean]
  exact Or.inr (Or.inr (emptyDutyCoverage s.fleet 0 0 noSource))

private theorem opaqueFenceHasNoTypedDebt (merge : OpaqueMerge.State) :
    (fenced merge).native.dutyDrain = {} := by
  change ({} : NativeDutyDrain.State).fence (queued merge).fleet 0 .a2 0 = {}
  exact emptyDutyFence _ _ _ (by intro duty; cases duty <;> rfl)

private theorem finishStep (v : Variant) (merge : OpaqueMerge.State) :
    RuleRunner.Step { mode := v } (cancel (fenced merge)) .dispatch (.mode (.finishSwitch 1 .a1))
      (finish (cancel (fenced merge))) := by
  exact .mode _ (.finishSwitch _ .a2 .a1 1 (available (by decide : Process.running ≠ .crashed)) rfl rfl
    (Or.inl (covered rfl rfl))) rfl ⟨_, rfl, rfl, rfl⟩
    ⟨Or.inl (emptyNativeSwitch _ (fun _ => rfl) rfl (by intro _ h; cases h)), fun _ => ⟨rfl, rfl, rfl⟩⟩
    (attachedDutiesReady _ _ rfl rfl (opaqueFenceHasNoTypedDebt merge) (by intro duty; cases duty <;> rfl))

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
    ⟨Or.inl (emptyNativeSwitch _ (fun _ => rfl) rfl (by intro _ h; cases h)), fun _ => ⟨rfl, rfl, rfl⟩⟩
    (attachedDutiesReady _ _ rfl rfl (opaqueFenceHasNoTypedDebt merge) (by intro duty; cases duty <;> rfl))

private theorem skippedFinish (merge : OpaqueMerge.State) :
    RuleRunner.Step { mode := .uncheckedRecoveryDrain } (reboot (crash (fenced merge))) .dispatch
      (.mode (.finishSwitch 1 .a1)) (finish (reboot (crash (fenced merge)))) :=
  .mode _ (.finishSwitch _ .a2 .a1 1 (available (by decide : Process.recovered ≠ .crashed)) rfl rfl
      (Or.inr ⟨rfl, rfl⟩)) rfl ⟨_, rfl, rfl, rfl⟩ ⟨Or.inr ⟨rfl, rfl⟩, fun _ => ⟨rfl, rfl, rfl⟩⟩
    (attachedDutiesReady _ _ rfl rfl (opaqueFenceHasNoTypedDebt merge) (by intro duty; cases duty <;> rfl))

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

private theorem fenceNativeStep (v : Variant) (merge : OpaqueMerge.State) :
    RuleRunner.Step { mode := v } (nativeQueued merge) .dispatch (.mode (.fence .a1)) (nativeFence merge) :=
  .mode _ (.fence _ .a2 .a1 (available (by decide : Process.running ≠ .crashed)) rfl (by decide))
    rfl ⟨_, rfl, rfl, rfl⟩ ⟨⟨.a2, rfl⟩, fun _ => ⟨rfl, rfl, rfl⟩⟩

private theorem crashNativeStep (v : Variant) (merge : OpaqueMerge.State) :
    RuleRunner.Step { mode := v } (nativeFence merge) .dispatch (.mode .crash) (crash (nativeFence merge)) :=
  .mode _ (.crash _ (available (by decide : Process.running ≠ .crashed))) rfl ⟨_, rfl, rfl, rfl⟩
    ⟨trivial, fun _ => ⟨rfl, rfl, rfl⟩⟩

private theorem bootNativeStep (v : Variant) (merge : OpaqueMerge.State) :
    RuleRunner.Step { mode := v } (crash (nativeFence merge)) .dispatch (.mode .boot) (nativeRecovered merge) :=
  .mode _ (.boot _ rfl) rfl ⟨_, rfl, rfl, rfl⟩ ⟨trivial, fun _ => ⟨rfl, rfl, rfl⟩⟩

private theorem nativeRecoveryPrefix (v : Variant) (merge : OpaqueMerge.State) :
    RuleRunner.Path { mode := v } (bootState merge) (nativeRecovered merge) :=
  .next (.next (.next (.next (.next .initial (createStep v merge)) (submitNativeStep v merge))
    (fenceNativeStep v merge)) (crashNativeStep v merge)) (bootNativeStep v merge)

private theorem cancelNativeStep (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (nativeRecovered merge) .dispatch (.drain (.cancel 0 nativeAddress))
      (cancelledNative (nativeRecovered merge)) := by
  let s := nativeRecovered merge
  have underlying : NativeDrain.Step s.native.drain s.fleet .dispatch (.cancel 0 nativeAddress)
      (cancelledNative s).native.drain s.fleet :=
    .cancel _ _ 0 nativeAddress nativeEffect
      ⟨(by decide : Process.recovered ≠ .crashed), .a2, .a1, rfl⟩
      ⟨⟨rfl, rfl, rfl, by decide⟩, rfl⟩ (by rintro (no | no) <;> cases no) (by intro gen no; cases no)
  exact .drain s rfl underlying (by intro i h; have same := Option.some.inj h; subst i; exact ⟨_, rfl, rfl, rfl⟩)
    (Or.inr (Or.inl rfl))

private theorem noneHeld {f : TimedFleet.State} (empty : f.fleet.occupied = []) :
    ∀ id, ¬ NativeDrain.HeldPendingGrant f 0 id := by
  intro id held
  obtain ⟨_, present, _⟩ := held
  rw [empty] at present
  cases present

private theorem nativeFenceHasNoTypedDebt (merge : OpaqueMerge.State) :
    (nativeFence merge).native.dutyDrain = {} := by
  change ({} : NativeDutyDrain.State).fence (nativeQueued merge).fleet 0 .a2 0 = {}
  exact emptyDutyFence _ _ _ (by intro duty; cases duty <;> rfl)

private theorem nativeCleanFinish (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (cancelledNative (nativeRecovered merge)) .dispatch (.mode (.finishSwitch 1 .a1))
      (finish (cancelledNative (nativeRecovered merge))) := by
  let s := cancelledNative (nativeRecovered merge)
  have cover : s.native.drain.coveredAtSwitch s.fleet 0 1 := by
    refine NativeDrain.State.coveredAtSwitchOfNoneHeld _ _ _ _ ?_ (noneHeld rfl) (by intro _ h; cases h)
    intro addr e found
    change (s.native.drain.rows 0).effects addr = some e at found
    obtain ⟨kind, id⟩ := addr
    cases kind <;> try cases found
    by_cases one : id = 6
    · subst id
      exact ⟨.cancelled, rfl⟩
    · let f := (created merge).fleet
      let t := (nativeQueued merge).fleet
      change ((if decide (6 = id ∧ f.fleet.finalRequests id = none) &&
        (t.fleet.finalRequests id).any (fun req => decide (req.key.issue = (0 : IssueId))) then _ else none).orElse
        (fun _ => none)) = some e at found
      have no : decide (6 = id ∧ f.fleet.finalRequests id = none) = false :=
        decide_eq_false (fun h => one h.1.symm)
      rw [no] at found
      cases found
  exact .mode _ (.finishSwitch _ .a2 .a1 1 (available (by decide : Process.recovered ≠ .crashed)) rfl rfl
    (Or.inl (by intro _ _ absent; cases absent))) rfl ⟨_, rfl, rfl, rfl⟩
    ⟨Or.inl cover, fun _ => ⟨rfl, rfl, rfl⟩⟩
    (attachedDutiesReady _ _ rfl rfl (nativeFenceHasNoTypedDebt merge) (by intro duty; cases duty <;> rfl))

private theorem skipsNativeFinish (merge : OpaqueMerge.State) :
    RuleRunner.Step recoveryFault (nativeRecovered merge) .dispatch (.mode (.finishSwitch 1 .a1))
      (finish (nativeRecovered merge)) :=
  .mode _ (.finishSwitch _ .a2 .a1 1 (available (by decide : Process.recovered ≠ .crashed)) rfl rfl
    (Or.inl (by intro _ _ absent; cases absent))) rfl ⟨_, rfl, rfl, rfl⟩
    ⟨Or.inr ⟨rfl, rfl⟩, fun _ => ⟨rfl, rfl, rfl⟩⟩
    (attachedDutiesReady _ _ rfl rfl (nativeFenceHasNoTypedDebt merge) (by intro duty; cases duty <;> rfl))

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
  change (((nativeRecovered merge).native.drain.handoverGrants (nativeRecovered merge).fleet 0 .a1 1).rows 0).dispositions
    nativeAddress = none
  rw [NativeDrain.State.handoverGrantsNoneHeld _ _ _ _ _ (noneHeld rfl)] <;> rfl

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


private def opaqueStaleSettled (fault : Bool) (merge : OpaqueMerge.State) (n : Nat) (recover : Bool := false) :
    RuleRunner.State :=
  let recovered := reboot (crash (fenced merge))
  let s := if recover then
    if fault then followingTick (finish recovered) else finish (cancel recovered)
    else opaqueStaleState fault merge 6
  { s with fleet := { s.fleet with now := s.fleet.now + n } }

private theorem quietTickNative (s : RuleRunner.State) (configured : s.native.limits = some {})
    (pending : s.native.pendingRelease = none)
    (idle : ∀ id, (world s).daemon.attempts id = none) :
    (followingTick s).native = s.native :=
  Engine.V7.Proofs.R12b2.clockNativeFrame s _ configured pending (fun id _ h => by rw [idle id] at h; cases h)

private theorem staleClockEdge (v : Variant) (fault : Bool) (merge : OpaqueMerge.State) (n : Nat) (recover : Bool) :
    RuleRunner.Step { mode := v } (opaqueStaleSettled fault merge n recover) .daemon (.fleet .tick)
      (opaqueStaleSettled fault merge (n + 1) recover) := by
  let s := opaqueStaleSettled fault merge n recover
  have hold : s.keepsMode s.fleet := by
    intro i linked
    have only : i = 0 := by cases recover <;> cases fault <;> exact (Option.some.inj linked).symm
    subst i
    cases recover <;> cases fault <;> exact ⟨_, rfl, rfl, rfl⟩
  have configured : s.native.limits = some {} := by cases recover <;> cases fault <;> rfl
  have buffered : s.native.pendingInput = none := by cases recover <;> cases fault <;> rfl
  have gap : s.gap = none := by cases recover <;> cases fault <;> rfl
  have move := attachedTick (v := v) s hold configured buffered gap
  have sameNative := quietTickNative s configured (by cases recover <;> cases fault <;> rfl)
    (by intro id; cases recover <;> cases fault <;> rfl)
  have same : followingTick s = opaqueStaleSettled fault merge (n + 1) recover := by
    change { s with fleet := (followingTick s).fleet, native := (followingTick s).native } =
      opaqueStaleSettled fault merge (n + 1) recover
    rw [sameNative]
    rfl
  exact same ▸ move

private theorem opaqueStaleInactiveReader (fault : Bool) (merge : OpaqueMerge.State) (n : Nat)
    (key : EscalationKey) (id : SessionId) (recover : Bool) :
    ¬ (world (opaqueStaleSettled fault merge n recover)).currentArchitect key id := by
  intro h
  have impossible : (none : Option Attempt) = some ⟨key, .architect, .running⟩ := by
    cases recover <;> cases fault <;> exact h.2
  cases impossible

private theorem opaqueStaleUnrecorded (fault : Bool) (merge : OpaqueMerge.State) (n : Nat)
    (req : RuleRunner.RequestRef) (recover : Bool) :
    ¬ RuleRunner.RequestRecorded (opaqueStaleSettled fault merge n recover) req := by
  cases recover <;> cases fault <;> cases req <;> intro impossible <;> exact impossible rfl

/-- The settled projections really advance the clock on both sides and
provide neither an Envoy reply nor a delivery to an architect. -/
theorem opaqueStaleSettledClock (v : Variant) (fault : Bool) (merge : OpaqueMerge.State) (n : Nat)
    (recover : Bool := false) :
    ComposedStep { mode := v } (opaqueStaleSettled fault merge n recover) {} .daemon (.fleet .tick) none
        (opaqueStaleSettled fault merge (n + 1) recover) {} ∧
    (opaqueStaleSettled fault merge n recover).fleet.now < (opaqueStaleSettled fault merge (n + 1) recover).fleet.now ∧
    (∀ {part action}, ¬ Contracts.FairContinuation.SenderOffer { mode := v }
      ⟨opaqueStaleSettled fault merge n recover, {}⟩ part action) ∧
    (∀ duty attempt, ¬ Contracts.FairContinuation.DutyOffer { mode := v }
      ⟨opaqueStaleSettled fault merge n recover, {}⟩ duty attempt) := by
  refine ⟨⟨staleClockEdge v fault merge n recover, rfl, ?_⟩, Nat.lt_succ_self _, ?_, ?_⟩
  · cases v <;> cases recover <;> cases fault <;> exact Or.inr (Or.inl trivial)
  · intro p action
    exact Contracts.Proofs.R12b2.noSenderWithoutRequests _ (fun req => opaqueStaleUnrecorded fault merge n req recover)
  · exact Contracts.Proofs.R12b2.noOfferingWithoutArchitect _
      (fun key id => opaqueStaleInactiveReader fault merge n key id recover) {}

#print axioms opaqueStaleSettledClock

set_option linter.unusedSimpArgs false in
private theorem opaqueOtherControl (fault : Bool) (merge : OpaqueMerge.State) (n : Nat)
    (i : IssueId) (recover : Bool) (h : i ≠ 0) :
    (opaqueStaleSettled fault merge n recover).native.drain.control i = none := by
      cases recover <;> cases fault <;>
        simp [opaqueStaleSettled, opaqueStaleState, reboot, crash, attach, finish, fenced,
          queued, cancel, commit, followingTick, RuleRunner.NativeState.captureFleet, RuleRunner.NativeState.afterAttachedMode,
          NativeDrain.State.switchAttachedGrantsKeepsControl, NativeDrain.State.handoverGrantsKeepsControl,
          NativeDrain.State.followAttached,
          NativeDrain.mirrorsControl, NativeDrain.State.setControl, NativeDrain.State.afterFleet,
          RuleRunner.NativeState.afterFleet, created, bootState, put, h]

private theorem settledNativeNotDrained (fault : Bool) (merge : OpaqueMerge.State) (n : Nat) (i : IssueId)
    (recover : Bool) :
    let s := opaqueStaleSettled fault merge n recover
    let l := s.native.drain.ledger s.fleet i
    l.process ≠ .crashed ∧ ∀ old target, l.phase ≠ .draining old target := by
  dsimp only
  by_cases h : i = 0
  · subst i
    cases recover <;> cases fault <;> exact ⟨(by intro h; cases h), (by intro _ _ no; cases no)⟩
  · have control := opaqueOtherControl fault merge n i recover h
    unfold NativeDrain.State.ledger
    rw [control]
    generalize (NativeDrain.world (opaqueStaleSettled fault merge n recover).fleet).dispatch.issues i = lookup
    cases lookup <;> exact ⟨(by intro h; cases h), (by intro _ _ no; cases no)⟩

private theorem settledNoChoice (fault : Bool) (merge : OpaqueMerge.State) (n : Nat) (key : EscalationKey)
    (since : Nat) (recover : Bool) : ¬ (opaqueStaleSettled fault merge n recover).native.choice.candidate key since := by
  have notReady : ¬ NativeChoice.ready (created merge).fleet key := by
    rintro ⟨_, id, _, live⟩
    have impossible : (none : Option Attempt) = some ⟨key, .architect, .running⟩ := live
    cases impossible
  have notCaptured : ¬ NativeChoice.State.candidate
      ((bootState merge).native.choice.capture (bootState merge).fleet (created merge).fleet) key since := by
    rintro (⟨impossible, _⟩ | ⟨nowReady, _⟩)
    · exact impossible
    · exact notReady nowReady
  cases recover <;> cases fault <;> exact notCaptured

private theorem opaqueSettlementFacts (fault : Bool) (merge : OpaqueMerge.State) (n : Nat) (recover : Bool) :
    Contracts.Proofs.R12b2.NoQueuedNativeWork (opaqueStaleSettled fault merge n recover) := by
  refine ⟨?_, ?_, ?_, ?_, ?_, ?_, ?_, fun key since => settledNoChoice fault merge n key since recover,
    fun i => (settledNativeNotDrained fault merge n i recover).1, ?_⟩
  · cases recover <;> cases fault <;> constructor <;>
      first | exact Contracts.Proofs.R12b2.noCandidateWithoutEligibility (fun _ => rfl)
            | exact Contracts.Proofs.R12b2.noWorkReadyWithoutSources _ (fun _ => rfl) (fun _ => rfl)
            | (unfold Contracts.Proofs.R12b2.AttemptsEnded; intro _ _ found; cases found)
            | (intros; first | rfl | contradiction)
  all_goals cases recover <;> cases fault <;> first | rfl | (intro _; rfl) | (intro _ _; rfl) | (intro h; cases h)

private def staleView (fault : Bool) (merge : OpaqueMerge.State) (recover : Bool) (n : Nat) :
    Contracts.FairContinuation.Cut :=
  ⟨opaqueStaleSettled fault merge n recover, {}⟩

private theorem settledStaleTail (v : Variant) (fault : Bool) (merge : OpaqueMerge.State) (recover : Bool := false) :
    Contracts.Proofs.R12b2.SettledCuts { mode := v } (staleView fault merge recover) := by
  refine ⟨fun n => (opaqueStaleSettledClock v fault merge n recover).1,
    fun n => (opaqueStaleSettledClock v fault merge n recover).2.1, ?_, ?_, ?_, ?_, ?_⟩
  · intro n p selects needed
    exact Contracts.Proofs.R12b2.noNeededNativeStep _ (opaqueSettlementFacts fault merge n recover)
      (Contracts.Proofs.R12b2.noLaunchWithNoSlot (by cases fault <;> cases recover <;> rfl))
      (by intro id; cases fault <;> cases recover <;> rfl) needed {}
  · intro n selects need
    exact Contracts.Proofs.R12b2.noScopedHandlerOutsideDrain _
      (fun i => (settledNativeNotDrained fault merge n i recover).2)
      (by intro old target; cases recover <;> cases fault <;> intro h <;> cases h)
      (Contracts.Proofs.R12b2.noRejectionWithoutDecision _
        (by intro id; cases recover <;> cases fault <;> rfl)) need
  · intro n part action _
    exact (opaqueStaleSettledClock v fault merge n recover).2.2.1
  · exact fun n => (opaqueStaleSettledClock v fault merge n recover).2.2.2
  · intro n ep
    cases recover <;> cases fault <;> intro active <;> cases active

def opaqueStaleTailPolicy (v : Variant) (fault : Bool) (merge : OpaqueMerge.State) :
    Contracts.FairContinuation.Policy { mode := v } Nat Unit :=
  Contracts.Proofs.R12b2.settledTickPolicy (settledStaleTail v fault merge)

#print axioms opaqueStaleTailPolicy

open Contracts.FairContinuation

private def originalOpaqueStalePrefix (merge : OpaqueMerge.State) : Prefix Original 6 :=
  ⟨opaqueStaleState false merge, fun _ => {}, opaqueStaleOwner, opaqueStaleEvent false, fun _ => none,
    fun n inside => (opaqueStaleEdges merge n inside).1⟩

private def mutantOpaqueStalePrefix (merge : OpaqueMerge.State) :
    Prefix { mode := .uncheckedEpoch } 6 :=
  ⟨opaqueStaleState true merge, fun _ => {}, opaqueStaleOwner, opaqueStaleEvent true, fun _ => none,
    fun n inside => (opaqueStaleEdges merge n inside).2⟩

private theorem noActiveReleaseBeforeOpaqueStale (fault : Bool) (merge : OpaqueMerge.State)
    (n : Nat) (early : n < 6) : (fleet (opaqueStaleState fault merge n)).release = .ready 0 := by
  rcases n with _ | _ | _ | _ | _ | _ | n <;> first | rfl | omega

private def opaqueEntries : Nat → Option Input
  | 0 => some (.dispatch create)
  | _ + 1 => none

private def opaqueInput : InputTrace := sampleScript opaqueEntries (fun _ => true) {}

private theorem opaqueAt {n input} (found : opaqueInput.at n = some input) : input = .dispatch create := by
  simp only [opaqueInput, atSampleScript, ite_true] at found
  cases n with
  | zero => exact (Option.some.inj found).symm
  | succ n => cases found

private def fullOpaqueEvent (fault : Bool) (n : Nat) : RuleRunner.Event :=
  if n < 6 then opaqueStaleEvent fault n else .fleet .tick

private def fullOpaqueOwner (n : Nat) : Part := if n < 6 then opaqueStaleOwner n else .daemon

private def OpaqueSample (n : Nat) (e : RuleRunner.Event) : Prop :=
  (n = 0 ∧ e = .fleet create) ∨ e = .fleet .tick ∨ ∃ mode, e = .mode mode

private theorem opaqueFitted {rules : Rules} (r : Runner rules)
    (events : ∀ n, OpaqueSample n (r.event n))
    (owners : ∀ n, r.owner n = .daemon ∨ r.owner n = .dispatch)
    (senders : ∀ n, r.senderEvent n = none)
    (configured : (r.state 0).native.limits = some {}) : CausalInputs r opaqueInput := by
  have notIngress (n : Nat) (e : RuleRunner.Ingress) : r.event n ≠ .ingress e := by
    rcases events n with ⟨_, label⟩ | label | ⟨_, label⟩ <;> rw [label] <;> intro h <;> cases h
  have noNative (n : Nat) : nativeInputAt (r.event n) = none := by
    rcases events n with ⟨_, label⟩ | label | ⟨_, label⟩ <;> rw [label] <;> rfl
  have noRequest (n : Nat) (e : RequestTransport.Event) : r.event n ≠ .request e := by
    rcases events n with ⟨_, label⟩ | label | ⟨_, label⟩ <;> rw [label] <;> intro h <;> cases h
  refine ⟨?_, fun n id h => (notIngress n (.ready id) h).elim,
    fun n stop h => (notIngress n (.stopFeed stop) h).elim, ?_⟩
  · refine ⟨⟨?_, ?_⟩, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_,
      sampleScriptDelivers (fun _ _ _ _ => rfl), sampleScriptListed, sampleScriptOrdered, configured⟩
    · intro n entry found
      rw [noNative n] at found
      cases found
    · intro n entry typed readInput
      rw [opaqueAt readInput] at typed
      cases typed
    · intro n id
      exact ⟨(by intro h; cases opaqueAt h), fun h => (notIngress n _ h).elim⟩
    · intro n stop
      exact ⟨(by intro h; cases opaqueAt h), fun h => (notIngress n _ h).elim⟩
    · intro n id h
      unfold Seen at h
      rcases events n with ⟨_, label⟩ | label | ⟨_, label⟩ <;> rw [label] at h <;> cases h
    · intro n id h
      unfold Seen at h
      rcases events n with ⟨_, label⟩ | label | ⟨_, label⟩ <;> rw [label] at h <;> cases h
    · intro n ep h
      unfold Seen at h
      rcases events n with ⟨_, label⟩ | label | ⟨_, label⟩ <;> rw [label] at h <;> cases h
    · intro n ep
      constructor
      · intro h; cases opaqueAt h
      · rcases events n with ⟨_, label⟩ | label | ⟨_, label⟩ <;> rw [label] <;> intro h <;> cases h
    · exact fun n id h => (noRequest n (.lose id) h).elim
    · intro n h
      rcases events n with ⟨_, label⟩ | label | ⟨_, label⟩ <;> rw [label] at h <;> cases h
    · intro n e _ part _
      rcases owners n with after | after <;> rw [after] at part <;> cases part
    · intro n id h; rw [senders] at h; cases h
    · intro n id h; rw [senders] at h; cases h
    · intro n id h; rw [senders] at h; cases h
    · intro n e part _
      rcases owners n with after | after <;> rw [after] at part <;> cases part
    · intro n e _ seen command
      unfold Seen at seen
      rcases events n with ⟨rfl, label⟩ | label | ⟨_, label⟩
      · rw [label] at seen
        cases Option.some.inj seen
        rfl
      · rw [label] at seen
        cases Option.some.inj seen
        cases command
      · rw [label] at seen
        cases seen
  · intro n req h
    cases opaqueAt h

private theorem opaqueStaleLabels {rules : Rules} (r : Runner rules) (fault : Bool)
    (events : ∀ n, r.event n = fullOpaqueEvent fault n) (owners : ∀ n, r.owner n = fullOpaqueOwner n) :
    (∀ n, OpaqueSample n (r.event n)) ∧ (∀ n, r.owner n = .daemon ∨ r.owner n = .dispatch) := by
  constructor
  · intro n
    rw [events]
    rcases n with _ | _ | _ | _ | _ | _ | n <;> cases fault <;>
      first | exact Or.inl ⟨rfl, rfl⟩ | exact Or.inr (Or.inl rfl) | exact Or.inr (Or.inr ⟨_, rfl⟩)
  · intro n
    rw [owners]
    rcases n with _ | _ | _ | _ | _ | _ | n <;> first | exact Or.inl rfl | exact Or.inr rfl

private theorem opaqueBooted {rules : Rules} (r : Runner rules) (merge : OpaqueMerge.State)
    (start : r.state 0 = bootState merge) (transport : r.sender 0 = {}) : Boots r := by
  unfold Boots
  rw [start, transport]
  exact ⟨⟨_, _, _, rfl⟩, ⟨.a2, rfl⟩, (by intro i h; cases h), (by intro i h; cases h), rfl, rfl⟩

/-- The old queued start case now runs from empty boot through one matched
fair schedule and its one actual Dispatch input. Only original universal
ModeFence certification is supplied by the owning proof lane. -/
theorem exactOpaqueStaleStart (merge : OpaqueMerge.State)
    (original : CertifiedOriginal Temporal ModeFence) : r12_26_oldQueuedStart := by
  let pa := originalOpaqueStalePrefix merge
  let pb := mutantOpaqueStalePrefix merge
  have carryA : pa.ReleaseCarry := by
    intro n early ep active _
    change (fleet (opaqueStaleState false merge n)).release = .active ep at active
    rw [noActiveReleaseBeforeOpaqueStale false merge n early] at active
    cases active
  have carryB : pb.ReleaseCarry := by
    intro n early ep active _
    change (fleet (opaqueStaleState true merge n)).release = .active ep at active
    rw [noActiveReleaseBeforeOpaqueStale true merge n early] at active
    cases active
  obtain ⟨a, b, fairA, fairB, _, mutantFixed, states, before, after, _⟩ :=
    Contracts.Proofs.R12b2.joinSettledPair pa pb
      (settledStaleTail .original false merge) (settledStaleTail .uncheckedEpoch true merge)
      ⟨rfl, rfl⟩ ⟨rfl, rfl⟩ carryA carryB
  have ownerA (n : Nat) : a.owner n = fullOpaqueOwner n := by
    unfold fullOpaqueOwner
    split
    · exact (before _ (by assumption)).2.2.1
    · have atTail : n = 6 + (n - 6) := by omega
      simpa only [← atTail] using (after (n - 6)).2.2.1
  have ownerB (n : Nat) : b.owner n = fullOpaqueOwner n := by
    unfold fullOpaqueOwner
    split
    · exact (before _ (by assumption)).2.2.2.1
    · have atTail : n = 6 + (n - 6) := by omega
      simpa only [← atTail] using (after (n - 6)).2.2.2.1
  have eventA (n : Nat) : a.event n = fullOpaqueEvent false n := by
    unfold fullOpaqueEvent
    split
    · exact (before _ (by assumption)).1
    · have atTail : n = 6 + (n - 6) := by omega
      simpa only [← atTail] using (after (n - 6)).1
  have eventB (n : Nat) : b.event n = fullOpaqueEvent true n := by
    unfold fullOpaqueEvent
    split
    · exact (before _ (by assumption)).2.1
    · have atTail : n = 6 + (n - 6) := by omega
      simpa only [← atTail] using (after (n - 6)).2.1
  have senderA (n : Nat) : a.senderEvent n = none := by
    by_cases early : n < 6
    · exact (before _ early).2.2.2.2.1
    · have atTail : n = 6 + (n - 6) := by omega
      simpa only [← atTail] using (after (n - 6)).2.2.2.2.1
  have senderB (n : Nat) : b.senderEvent n = none := by
    by_cases early : n < 6
    · exact (before _ early).2.2.2.2.2
    · have atTail : n = 6 + (n - 6) := by omega
      simpa only [← atTail] using (after (n - 6)).2.2.2.2.2
  have bootA := opaqueBooted a merge (states 0 (by decide)).1 (states 0 (by decide)).2.2.1
  have bootB := opaqueBooted b merge (states 0 (by decide)).2.1 (states 0 (by decide)).2.2.2
  have la := opaqueStaleLabels a false eventA ownerA
  have lb := opaqueStaleLabels b true eventB ownerB
  have fitA := opaqueFitted a la.1 la.2 senderA (by rw [(states 0 (by decide)).1]; rfl)
  have fitB := opaqueFitted b lb.1 lb.2 senderB (by rw [(states 0 (by decide)).2.1]; rfl)
  have triggerB : b.event 5 = .mode (.commit oldStart) := eventB 5
  have attachedB : (b.state 5).modeIssue = some 0 := by rw [(states 5 (by decide)).2.1]; rfl
  have rowB : ∃ x, (world (b.state 5)).dispatch.issues 0 = some x ∧ oldStart.epoch < x.modeEpoch := by
    rw [(states 5 (by decide)).2.1]
    exact ⟨_, rfl, Nat.lt_succ_self 0⟩
  have rejects : ¬ ModeFence b (project b opaqueInput) := by
    obtain ⟨x, found, past⟩ := rowB
    exact Engine.V7.Proofs.R12b2.staleOpaqueCommitRefutesModeFence attachedB triggerB found past (by decide)
  refine ⟨?_, original, a, b, opaqueInput, opaqueInput, 5, (0, oldStart), bootA, bootB, fitA, fitB,
    mutantFixed, sampleScriptMatches (fun _ _ => rfl) (fun _ _ _ _ => rfl), ?_, ?_, ?_, fairA, fairB,
    ?_, ?_, ?_, ?_, original a opaqueInput bootA fitA fairA, rejects⟩
  · unfold SingleFault
    refine Or.inr ⟨fun h => h rfl, Or.inr ⟨fun h => h rfl, Or.inl ⟨by decide, ?_⟩⟩⟩
    intro q member
    simp only [List.mem_cons, List.not_mem_nil, or_false] at member
    rcases member with rfl | rfl | rfl | rfl | rfl | rfl | rfl | rfl | rfl | rfl | rfl | rfl | rfl <;>
      exact fun differs => differs rfl
  · exact ⟨fun _ _ _ _ => rfl, fun _ _ _ _ => rfl, fun _ _ _ _ => rfl, fun _ _ _ _ => rfl,
      fun _ _ _ _ => rfl, fun _ _ _ _ => rfl, fun _ _ _ _ _ => rfl, fun _ _ _ _ _ => rfl⟩
  · intro n early
    have saved := states n (by omega)
    rcases n with _ | _ | _ | _ | _ | _ | n
    all_goals first | exact ⟨saved.1.trans saved.2.1.symm, saved.2.2.1.trans saved.2.2.2.symm⟩ | omega
  · intro n early
    have saved := before n (by omega)
    have sameLabel : fullOpaqueEvent false n = fullOpaqueEvent true n := by
      rcases n with _ | _ | _ | _ | _ | n <;> first | rfl | omega
    exact ⟨(ownerA n).trans (ownerB n).symm, (eventA n).trans (sameLabel.trans (eventB n).symm),
      (senderA n).trans (senderB n).symm⟩
  · dsimp only
    rw [(states 5 (by decide)).1]
    exact ⟨rfl, rfl, rfl, Nat.lt_succ_self 0⟩
  · dsimp only
    rw [(states 5 (by decide)).2.1]
    exact ⟨rfl, rfl, rfl, Nat.lt_succ_self 0⟩
  · dsimp only
    rw [eventA]
    intro h; cases h
  · refine ⟨triggerB, ?_⟩
    rw [(states 5 (by decide)).2.1, (states 6 (by decide)).2.1]
    rfl

#print axioms exactOpaqueStaleStart

theorem auditedOpaqueStaleStart (merge : OpaqueMerge.State) : r12_26_oldQueuedStart :=
  exactOpaqueStaleStart merge (by
    intro r input boot causal _
    obtain ⟨_, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, configured⟩ := causal.1
    exact Ownership.modeFence r input boot configured)

#print axioms auditedOpaqueStaleStart
#print axioms indexedOpaqueStaleStart

private def opaqueRecoveredCut (merge : OpaqueMerge.State) : RuleRunner.State := reboot (crash (fenced merge))

private def opaqueRecoveryState (fault : Bool) (merge : OpaqueMerge.State) : Nat → RuleRunner.State
  | 0 => bootState merge
  | 1 => created merge
  | 2 => queued merge
  | 3 => fenced merge
  | 4 => crash (fenced merge)
  | 5 => opaqueRecoveredCut merge
  | 6 => if fault then finish (opaqueRecoveredCut merge) else cancel (opaqueRecoveredCut merge)
  | _ => if fault then followingTick (finish (opaqueRecoveredCut merge)) else finish (cancel (opaqueRecoveredCut merge))

private def opaqueRecoveryEvent (fault : Bool) : Nat → RuleRunner.Event
  | 0 => .fleet create
  | 1 => .mode (.queue oldStart)
  | 2 => .mode (.fence .a1)
  | 3 => .mode .crash
  | 4 => .mode .boot
  | 5 => if fault then .mode (.finishSwitch 1 .a1) else .mode (.dispose 8 .cancelled)
  | _ => if fault then .fleet .tick else .mode (.finishSwitch 1 .a1)

private def opaqueRecoveryOwner (fault : Bool) : Nat → Part
  | 1 => .daemon
  | n => if fault && n == 6 then .daemon else .dispatch

private theorem recoveryEdges (merge : OpaqueMerge.State) (n : Nat) (inside : n < 7) :
    ComposedStep Original (opaqueRecoveryState false merge n) {} (opaqueRecoveryOwner false n)
        (opaqueRecoveryEvent false n) none (opaqueRecoveryState false merge (n + 1)) {} ∧
    ComposedStep recoveryFault (opaqueRecoveryState true merge n) {} (opaqueRecoveryOwner true n)
        (opaqueRecoveryEvent true n) none (opaqueRecoveryState true merge (n + 1)) {} := by
  rcases n with _ | _ | _ | _ | _ | _ | _ | n
  · exact ⟨⟨createStep .original merge, rfl, Or.inr (Or.inl trivial)⟩,
      ⟨createStep .uncheckedRecoveryDrain merge, rfl, Or.inr (Or.inl trivial)⟩⟩
  · exact ⟨⟨queueStep .original merge, rfl, Or.inr (Or.inl trivial)⟩,
      ⟨queueStep .uncheckedRecoveryDrain merge, rfl, Or.inr (Or.inl trivial)⟩⟩
  · exact ⟨⟨fenceStep .original merge, rfl, Or.inr (Or.inl trivial)⟩,
      ⟨fenceStep .uncheckedRecoveryDrain merge, rfl, Or.inr (Or.inl trivial)⟩⟩
  · exact ⟨⟨crashStep .original merge, rfl, Or.inr (Or.inl trivial)⟩,
      ⟨crashStep .uncheckedRecoveryDrain merge, rfl, Or.inr (Or.inl trivial)⟩⟩
  · exact ⟨⟨bootStep .original merge, rfl, Or.inr (Or.inl trivial)⟩,
      ⟨bootStep .uncheckedRecoveryDrain merge, rfl, Or.inr (Or.inl trivial)⟩⟩
  · exact ⟨⟨recoveredCancel merge, rfl, Or.inr (Or.inl trivial)⟩,
      ⟨skippedFinish merge, rfl, Or.inr (Or.inl trivial)⟩⟩
  · have keeps : (finish (opaqueRecoveredCut merge)).keepsMode (finish (opaqueRecoveredCut merge)).fleet := by
      intro issue attached
      have same := Option.some.inj attached
      subst issue
      exact ⟨_, rfl, rfl, rfl⟩
    exact ⟨⟨recoveredFinish merge, rfl, Or.inr (Or.inl trivial)⟩,
      ⟨attachedTick _ keeps rfl rfl rfl, rfl, Or.inr (Or.inl trivial)⟩⟩
  · omega

private def originalOpaqueRecoveryPrefix (merge : OpaqueMerge.State) : Prefix Original 7 :=
  ⟨opaqueRecoveryState false merge, fun _ => {}, opaqueRecoveryOwner false, opaqueRecoveryEvent false,
    fun _ => none, fun n inside => (recoveryEdges merge n inside).1⟩

private def mutantOpaqueRecoveryPrefix (merge : OpaqueMerge.State) : Prefix recoveryFault 7 :=
  ⟨opaqueRecoveryState true merge, fun _ => {}, opaqueRecoveryOwner true, opaqueRecoveryEvent true,
    fun _ => none, fun n inside => (recoveryEdges merge n inside).2⟩

/-- Both arms reach the same real crash and reboot at the cut. The original
needs a disposition at sample 5; the mutant finishes there without one. -/
theorem indexedOpaqueCrashDrain (merge : OpaqueMerge.State) :
    ∃ (good : Prefix Original 7) (bad : Prefix recoveryFault 7),
      (∀ n ≤ 5, good.state n = bad.state n ∧ good.sender n = bad.sender n) ∧
      (∀ n < 5, good.owner n = bad.owner n ∧ good.event n = bad.event n ∧ good.senderEvent n = bad.senderEvent n) ∧
      good.state 0 = bootState merge ∧
      bad.event 3 = .mode .crash ∧ bad.event 4 = .mode .boot ∧
      (bad.state 5).modeIssue = some 0 ∧ (bad.state 5).mode.process = .recovered ∧
      (bad.state 5).mode.effects 8 = some oldStart ∧ (bad.state 5).mode.dispositions 8 = none ∧
      good.event 6 = .mode (.finishSwitch 1 .a1) ∧ (good.state 6).mode.dispositions 8 = some .cancelled ∧
      bad.event 5 = .mode (.finishSwitch (bad.state 5).mode.epoch .a1) ∧ (bad.state 6).mode.dispositions 8 = none := by
  refine ⟨originalOpaqueRecoveryPrefix merge, mutantOpaqueRecoveryPrefix merge, ?_, ?_, rfl, rfl, rfl, rfl, rfl,
    rfl, rfl, rfl, rfl, rfl, rfl⟩
  · intro n early
    rcases n with _ | _ | _ | _ | _ | _ | n <;> first | exact ⟨rfl, rfl⟩ | omega
  · intro n early
    rcases n with _ | _ | _ | _ | _ | n <;> first | exact ⟨rfl, rfl, rfl⟩ | omega

#print axioms indexedOpaqueCrashDrain

theorem exactOpaqueCrashDrain (merge : OpaqueMerge.State) : r12_26_crashSkipsDrain := by
  let pa := originalOpaqueRecoveryPrefix merge
  let pb := mutantOpaqueRecoveryPrefix merge
  have inactive (fault : Bool) (n ep : Nat) (early : n < 7) :
      (fleet (opaqueRecoveryState fault merge n)).release ≠ .active ep := by
    rcases n with _ | _ | _ | _ | _ | _ | _ | n
    all_goals first | omega | (cases fault <;> intro h <;> cases h)
  have carryA : pa.ReleaseCarry := fun n early ep active _ => (inactive false n ep early active).elim
  have carryB : pb.ReleaseCarry := fun n early ep active _ => (inactive true n ep early active).elim
  obtain ⟨a, b, fairA, fairB, _, fixed, states, before, after, _⟩ :=
    Contracts.Proofs.R12b2.joinSettledPair pa pb
      (settledStaleTail .original false merge true) (settledStaleTail .uncheckedRecoveryDrain true merge true)
      ⟨rfl, rfl⟩ ⟨rfl, rfl⟩ carryA carryB
  have prefixFacts (fault : Bool) (n : Nat) (early : n < 7) :
      OpaqueSample n (opaqueRecoveryEvent fault n) ∧
      (opaqueRecoveryOwner fault n = .daemon ∨ opaqueRecoveryOwner fault n = .dispatch) := by
    rcases n with _ | _ | _ | _ | _ | _ | _ | n
    all_goals first | omega | (
      cases fault <;> constructor
      all_goals first | exact Or.inl ⟨rfl, rfl⟩ | exact Or.inr (Or.inl rfl) |
        exact Or.inr (Or.inr ⟨_, rfl⟩) | exact Or.inl rfl | exact Or.inr rfl)
  have factsA (n : Nat) : OpaqueSample n (a.event n) ∧ (a.owner n = .daemon ∨ a.owner n = .dispatch) ∧
      a.senderEvent n = none := by
    by_cases early : n < 7
    · obtain ⟨event, _, owner, _, sender, _⟩ := before n early
      rw [event, owner, sender]
      exact ⟨(prefixFacts false n early).1, (prefixFacts false n early).2, rfl⟩
    · have idx : n = 7 + (n - 7) := by omega
      obtain ⟨tick, _, daemon, _, sender, _⟩ := after (n - 7)
      rw [← idx] at tick daemon sender
      exact ⟨Or.inr (Or.inl tick), Or.inl daemon, sender⟩
  have factsB (n : Nat) : OpaqueSample n (b.event n) ∧ (b.owner n = .daemon ∨ b.owner n = .dispatch) ∧
      b.senderEvent n = none := by
    by_cases early : n < 7
    · obtain ⟨_, event, _, owner, _, sender⟩ := before n early
      rw [event, owner, sender]
      exact ⟨(prefixFacts true n early).1, (prefixFacts true n early).2, rfl⟩
    · have idx : n = 7 + (n - 7) := by omega
      obtain ⟨_, tick, _, daemon, _, sender⟩ := after (n - 7)
      rw [← idx] at tick daemon sender
      exact ⟨Or.inr (Or.inl tick), Or.inl daemon, sender⟩
  have bootA := opaqueBooted a merge (states 0 (by decide)).1 (states 0 (by decide)).2.2.1
  have bootB := opaqueBooted b merge (states 0 (by decide)).2.1 (states 0 (by decide)).2.2.2
  have configuredA : (a.state 0).native.limits = some {} := by rw [(states 0 (by decide)).1]; rfl
  have fitA := opaqueFitted a (fun n => (factsA n).1) (fun n => (factsA n).2.1)
    (fun n => (factsA n).2.2) configuredA
  have fitB := opaqueFitted b (fun n => (factsB n).1) (fun n => (factsB n).2.1)
    (fun n => (factsB n).2.2) (by rw [(states 0 (by decide)).2.1]; rfl)
  have doneA : a.event 6 = .mode (.finishSwitch 1 .a1) := (before 6 (by decide)).1
  have doneB : b.event 5 = .mode (.finishSwitch 1 .a1) := (before 5 (by decide)).2.1
  have refused : ¬ ModeFence b (project b opaqueInput) :=
    Engine.V7.Proofs.R12b2.unfinishedOpaqueDrainRefutesModeFence (effect := oldStart) doneB
      (by rw [(states 5 (by decide)).2.1]; rfl) (by decide)
      (by rw [(states 6 (by decide)).2.1]; rfl)
  have cert : CertifiedOriginal Temporal ModeFence := by
    intro r input boot causal _
    obtain ⟨_, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, configured⟩ := causal.1
    exact Ownership.modeFence r input boot configured
  refine ⟨?_, cert, a, b, opaqueInput, opaqueInput, 5, (0, oldStart, .a1), bootA, bootB, fitA, fitB,
    fixed, sampleScriptMatches (fun _ _ => rfl) (fun _ _ _ _ => rfl), ?_, ?_, ?_, fairA, fairB,
    ?_, ?_, ?_, ?_, Ownership.modeFence a opaqueInput bootA configuredA, refused⟩
  · unfold SingleFault
    refine Or.inr ⟨fun h => h rfl, Or.inr ⟨fun h => h rfl, Or.inl ⟨by decide, ?_⟩⟩⟩
    intro q member
    simp only [List.mem_cons, List.not_mem_nil, or_false] at member
    rcases member with rfl | rfl | rfl | rfl | rfl | rfl | rfl | rfl | rfl | rfl | rfl | rfl | rfl <;>
      exact fun differs => differs rfl
  · exact ⟨fun _ _ _ _ => rfl, fun _ _ _ _ => rfl, fun _ _ _ _ => rfl, fun _ _ _ _ => rfl,
      fun _ _ _ _ => rfl, fun _ _ _ _ => rfl, fun _ _ _ _ _ => rfl, fun _ _ _ _ _ => rfl⟩
  · intro n early
    have saved := states n (by omega)
    rcases n with _ | _ | _ | _ | _ | _ | n
    all_goals first | exact ⟨saved.1.trans saved.2.1.symm, saved.2.2.1.trans saved.2.2.2.symm⟩ | omega
  · intro n early
    have saved := before n (by omega)
    rcases n with _ | _ | _ | _ | _ | n
    all_goals first | exact ⟨saved.2.2.1.trans saved.2.2.2.1.symm, saved.1.trans saved.2.1.symm,
      saved.2.2.2.2.1.trans saved.2.2.2.2.2.symm⟩ | omega
  · dsimp only
    rw [(states 5 (by decide)).1]
    exact ⟨rfl, rfl, rfl, by decide, rfl, 3, 4, by decide, by decide, (before 3 (by decide)).1,
      (before 4 (by decide)).1⟩
  · dsimp only
    rw [(states 5 (by decide)).2.1]
    exact ⟨rfl, rfl, rfl, by decide, rfl, 3, 4, by decide, by decide, (before 3 (by decide)).2.1,
      (before 4 (by decide)).2.1⟩
  · refine ⟨6, by decide, 1, doneA, ?_⟩
    rw [(states 6 (by decide)).1]
    intro h; cases h
  · dsimp only
    rw [(states 5 (by decide)).2.1, (states 6 (by decide)).2.1]
    exact ⟨doneB, rfl⟩

#print axioms exactOpaqueCrashDrain

#print axioms bootedNativeRecoveryDrain

private def refuseNative : TimedFleet.Event := .base (.terminal (.answer 6))

private def nativeFinished (fault : Bool) (merge : OpaqueMerge.State) : RuleRunner.State :=
  if fault then finish (nativeRecovered merge) else finish (cancelledNative (nativeRecovered merge))

private def nativeAfterSwitch (fault : Bool) (merge : OpaqueMerge.State) : RuleRunner.State :=
  if fault then followingTick (nativeFinished true merge) else nativeFinished false merge

private def nativeRefused (fault : Bool) (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := nativeAfterSwitch fault merge
  let f := s.fleet
  let next := { f with
    fleet := { f.fleet with
      finalReplies := put f.fleet.finalReplies 6 (some .refused)
      refusalActs := put f.fleet.refusalActs 6 (some 0) }
    refusalDuties := put f.refusalDuties (.terminal 6) (some ⟨⟨0, 0⟩, f.now + f.startLimit⟩) }
  { s with fleet := next, native := s.native.captureFleet f refuseNative next }

private theorem nativeRefuseStep (v : Variant) (fault : Bool) (merge : OpaqueMerge.State) :
    RuleRunner.Step { mode := v } (nativeAfterSwitch fault merge) .dispatch (.fleet refuseNative)
      (nativeRefused fault merge) := by
  let s := nativeAfterSwitch fault merge
  let t := (nativeRefused fault merge).fleet
  have notReady : ¬ nativeRequest.ready (world s) := by
    rintro ⟨x, found, _, _, _, epoch, _⟩
    have changed : x.modeEpoch = 1 := by
      have xAt : (world s).dispatch.issues 0 = some { row := row, stepless := false, modeEpoch := 1 } := by
        cases fault <;> rfl
      cases Option.some.inj (found.symm.trans xAt)
      rfl
    change (0 : Nat) = x.modeEpoch at epoch
    omega
  have step : TimedFleet.Step s.fleet .dispatch refuseNative t := by
    cases fault <;>
      exact .base s.fleet .dispatch (.terminal (.answer 6)) _
        (.terminal _ .dispatch (.answer 6) _
          (.refuse s.fleet.fleet.terminal 6 nativeRequest rfl rfl notReady) trivial) trivial trivial
  have keep : s.keepsMode t := by
    intro i attached
    have same : i = 0 := by cases fault <;> exact (Option.some.inj attached).symm
    subst i
    cases fault <;> exact ⟨_, rfl, rfl, rfl⟩
  have guard : (show Rules from { mode := v }).permitsDrainFleet s refuseNative t := by
    have cfg : s.native.limits = some {} := by cases fault <;> rfl
    unfold RuleRunner.Rules.permitsDrainFleet
    rw [cfg]
    refine ⟨?_, ?_, ?_⟩
    · intro i x h
      cases fault <;> exact ⟨x, h, rfl, rfl⟩
    · rintro _ ⟨kind, _⟩ _ impossible
      cases kind <;> cases impossible
    · rintro i ⟨kind, id⟩ impossible
      cases kind <;> try cases impossible
      have atWrongAddress : ¬ (6 = id ∧ s.fleet.fleet.finalReplies id = none ∧ t.fleet.finalReplies id = some .committed) := by
        rintro ⟨rfl, _, wrote⟩
        cases fault <;> cases wrote
      change (decide (6 = id ∧ s.fleet.fleet.finalReplies id = none ∧ t.fleet.finalReplies id = some .committed) &&
        (s.fleet.fleet.finalRequests id).any (fun req => decide (req.key.issue = i))) = true at impossible
      rw [decide_eq_false atWrongAddress] at impossible
      cases impossible
  have gap : s.gap = none := by cases fault <;> rfl
  have timing : (show Rules from { mode := v }).permitsNativeFleet s refuseNative t := by cases fault <;> exact ⟨trivial, trivial⟩
  exact .fleet s (.native step) (RuleRunner.State.keepsModeAtOfKeepsMode keep) gap
    trivial (Or.inl rfl) timing guard

private def nativeRef : RuleRunner.RequestRef := .terminal 6
private def nativeRefusal : RuleRunner.ReplyPayload := .terminal .refused
private def senderOffered : RuleRunner.SenderState := { offered := put (fun _ => none) nativeRef (some ()) }
private def senderArrived : RuleRunner.SenderState :=
  { senderOffered with arrived := put senderOffered.arrived nativeRef (some ()) }
private def senderReceived : RuleRunner.SenderState :=
  { reply := put (fun _ => none) nativeRef (some nativeRefusal)
    offered := put senderArrived.offered nativeRef none
    arrived := put senderArrived.arrived nativeRef none
    expired := put senderArrived.expired nativeRef none }

private theorem nonWorkNativeRef (id : Nat) : nativeRef ≠ .work id := fun h => by cases h

/-- After either switch, the stale terminal request is refused by the actual
Dispatch handler and the matched Envoy reply is offered, delivered and received. -/
theorem nativeRecoverySettlesTerminal (v : Variant) (fault : Bool) (merge : OpaqueMerge.State) :
    RuleRunner.Step { mode := v } (nativeAfterSwitch fault merge) .dispatch (.fleet refuseNative)
      (nativeRefused fault merge) ∧
    RuleRunner.SenderStep (nativeRefused fault merge) {} .dispatch (.offer nativeRef) senderOffered ∧
    RuleRunner.SenderStep (nativeRefused fault merge) senderOffered .agent (.arrive nativeRef) senderArrived ∧
    RuleRunner.SenderStep (nativeRefused fault merge) senderArrived .agent (.receive nativeRef) senderReceived := by
  have recorded : RuleRunner.RequestRecorded (nativeRefused fault merge) nativeRef := by
    cases fault <;> intro impossible <;> cases impossible
  have durable : RuleRunner.DurableReply (nativeRefused fault merge) nativeRef = some nativeRefusal := by
    cases fault <;> rfl
  refine ⟨nativeRefuseStep v fault merge, .offer _ _ nonWorkNativeRef recorded ?_ rfl rfl,
    .arrive _ _ nonWorkNativeRef rfl rfl rfl, .receive _ _ _ nonWorkNativeRef recorded durable rfl rfl rfl⟩
  rw [durable]
  intro h; cases h

#print axioms nativeRecoverySettlesTerminal

private def nativeRecoveryState (fault : Bool) (merge : OpaqueMerge.State) : Nat → RuleRunner.State
  | 0 => bootState merge
  | 1 => created merge
  | 2 => nativeQueued merge
  | 3 => nativeFence merge
  | 4 => crash (nativeFence merge)
  | 5 => nativeRecovered merge
  | 6 => if fault then nativeFinished true merge else cancelledNative (nativeRecovered merge)
  | 7 => nativeAfterSwitch fault merge
  | _ => nativeRefused fault merge

private def nativeRecoveryLabel (fault : Bool) : Nat → RuleRunner.Event
  | 0 => .fleet create
  | 1 => .fleet submitNative
  | 2 => .mode (.fence .a1)
  | 3 => .mode .crash
  | 4 => .mode .boot
  | 5 => if fault then .mode (.finishSwitch 1 .a1) else .drain (.cancel 0 nativeAddress)
  | 6 => if fault then .fleet .tick else .mode (.finishSwitch 1 .a1)
  | 7 => .fleet refuseNative
  | 8 => .sender (.offer nativeRef)
  | 9 => .sender (.arrive nativeRef)
  | _ => .sender (.receive nativeRef)

private def nativeRecoveryOwner (fault : Bool) : Nat → Part
  | 1 | 9 | 10 => .agent
  | 6 => if fault then .daemon else .dispatch
  | _ => .dispatch

private def nativeRecoverySender : Nat → RuleRunner.SenderState
  | 9 => senderOffered
  | 10 => senderArrived
  | 11 => senderReceived
  | _ => {}

private def nativeRecoverySenderLabel : Nat → Option RuleRunner.SenderAction
  | 8 => some (.offer nativeRef)
  | 9 => some (.arrive nativeRef)
  | 10 => some (.receive nativeRef)
  | _ => none

private theorem nativeIndexedEdges (merge : OpaqueMerge.State) (n : Nat) (inside : n < 11) :
    ComposedStep Original (nativeRecoveryState false merge n) (nativeRecoverySender n) (nativeRecoveryOwner false n)
        (nativeRecoveryLabel false n) (nativeRecoverySenderLabel n) (nativeRecoveryState false merge (n + 1))
        (nativeRecoverySender (n + 1)) ∧
    ComposedStep recoveryFault (nativeRecoveryState true merge n) (nativeRecoverySender n) (nativeRecoveryOwner true n)
        (nativeRecoveryLabel true n) (nativeRecoverySenderLabel n) (nativeRecoveryState true merge (n + 1))
        (nativeRecoverySender (n + 1)) := by
  rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | n
  · exact ⟨⟨createStep .original merge, rfl, Or.inr (Or.inl trivial)⟩,
      ⟨createStep .uncheckedRecoveryDrain merge, rfl, Or.inr (Or.inl trivial)⟩⟩
  · exact ⟨⟨submitNativeStep .original merge, rfl, Or.inr (Or.inl trivial)⟩,
      ⟨submitNativeStep .uncheckedRecoveryDrain merge, rfl, Or.inr (Or.inl trivial)⟩⟩
  · exact ⟨⟨fenceNativeStep .original merge, rfl, Or.inr (Or.inl trivial)⟩,
      ⟨fenceNativeStep .uncheckedRecoveryDrain merge, rfl, Or.inr (Or.inl trivial)⟩⟩
  · exact ⟨⟨crashNativeStep .original merge, rfl, Or.inr (Or.inl trivial)⟩,
      ⟨crashNativeStep .uncheckedRecoveryDrain merge, rfl, Or.inr (Or.inl trivial)⟩⟩
  · exact ⟨⟨bootNativeStep .original merge, rfl, Or.inr (Or.inl trivial)⟩,
      ⟨bootNativeStep .uncheckedRecoveryDrain merge, rfl, Or.inr (Or.inl trivial)⟩⟩
  · exact ⟨⟨cancelNativeStep merge, rfl, Or.inr (Or.inl trivial)⟩,
      ⟨skipsNativeFinish merge, rfl, Or.inr (Or.inl trivial)⟩⟩
  · have keeps : (nativeFinished true merge).keepsMode (nativeFinished true merge).fleet := by
      intro issue attached
      have same := Option.some.inj attached
      subst issue
      exact ⟨_, rfl, rfl, rfl⟩
    exact ⟨⟨nativeCleanFinish merge, rfl, Or.inr (Or.inl trivial)⟩,
      ⟨attachedTick _ keeps rfl rfl rfl, rfl, Or.inr (Or.inl trivial)⟩⟩
  · exact ⟨⟨nativeRefuseStep .original false merge, rfl, Or.inr (Or.inl trivial)⟩,
      ⟨nativeRefuseStep .uncheckedRecoveryDrain true merge, rfl, Or.inr (Or.inl trivial)⟩⟩
  · exact ⟨⟨rfl, ⟨rfl, (nativeRecoverySettlesTerminal .original false merge).2.1⟩, Or.inr (Or.inl trivial)⟩,
      ⟨rfl, ⟨rfl, (nativeRecoverySettlesTerminal .uncheckedRecoveryDrain true merge).2.1⟩, Or.inr (Or.inl trivial)⟩⟩
  · exact ⟨⟨rfl, ⟨rfl, (nativeRecoverySettlesTerminal .original false merge).2.2.1⟩, Or.inr (Or.inl trivial)⟩,
      ⟨rfl, ⟨rfl, (nativeRecoverySettlesTerminal .uncheckedRecoveryDrain true merge).2.2.1⟩, Or.inr (Or.inl trivial)⟩⟩
  · exact ⟨⟨rfl, ⟨rfl, (nativeRecoverySettlesTerminal .original false merge).2.2.2⟩, Or.inr (Or.inl trivial)⟩,
      ⟨rfl, ⟨rfl, (nativeRecoverySettlesTerminal .uncheckedRecoveryDrain true merge).2.2.2⟩, Or.inr (Or.inl trivial)⟩⟩
  · omega

theorem indexedNativeCrashDrain (merge : OpaqueMerge.State) :
    ∃ (good : Prefix Original 11) (bad : Prefix recoveryFault 11),
      (∀ n ≤ 5, good.state n = bad.state n ∧ good.sender n = bad.sender n) ∧
      (∀ n < 5, good.owner n = bad.owner n ∧ good.event n = bad.event n ∧ good.senderEvent n = bad.senderEvent n) ∧
      good.state 0 = bootState merge ∧ (bad.state 5).modeIssue = some 0 ∧
      (bad.state 5).mode.effects 6 = none ∧
      ((bad.state 5).native.drain.rows 0).effects nativeAddress = some nativeEffect ∧
      ((bad.state 5).native.drain.rows 0).dispositions nativeAddress = none ∧
      good.event 6 = .mode (.finishSwitch 1 .a1) ∧
      ((good.state 6).native.drain.rows 0).dispositions nativeAddress = some .cancelled ∧
      bad.event 5 = .mode (.finishSwitch (bad.state 5).mode.epoch .a1) ∧
      ((bad.state 6).native.drain.rows 0).dispositions nativeAddress = none := by
  let a : Prefix Original 11 :=
    ⟨nativeRecoveryState false merge, nativeRecoverySender, nativeRecoveryOwner false, nativeRecoveryLabel false,
      nativeRecoverySenderLabel, fun n early => (nativeIndexedEdges merge n early).1⟩
  let b : Prefix recoveryFault 11 :=
    ⟨nativeRecoveryState true merge, nativeRecoverySender, nativeRecoveryOwner true, nativeRecoveryLabel true,
      nativeRecoverySenderLabel, fun n early => (nativeIndexedEdges merge n early).2⟩
  refine ⟨a, b, ?_, ?_, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, ?_⟩
  · intro n early
    rcases n with _ | _ | _ | _ | _ | _ | n <;> first | exact ⟨rfl, rfl⟩ | omega
  · intro n early
    rcases n with _ | _ | _ | _ | _ | n <;> first | exact ⟨rfl, rfl, rfl⟩ | omega
  · change (((nativeRecovered merge).native.drain.handoverGrants (nativeRecovered merge).fleet 0 .a1 1).rows 0).dispositions
      nativeAddress = none
    rw [NativeDrain.State.handoverGrantsNoneHeld _ _ _ _ _ (noneHeld rfl)] <;> rfl

#print axioms indexedNativeCrashDrain

private def terminalSettledState (fault : Bool) (merge : OpaqueMerge.State) (n : Nat) : RuleRunner.State :=
  let s := nativeRefused fault merge
  { s with fleet := { s.fleet with now := s.fleet.now + n } }

private theorem terminalSettledTick (v : Variant) (fault : Bool) (merge : OpaqueMerge.State) (n : Nat) :
    RuleRunner.Step { mode := v } (terminalSettledState fault merge n) .daemon (.fleet .tick)
      (terminalSettledState fault merge (n + 1)) := by
  let s := terminalSettledState fault merge n
  have kept : s.keepsMode s.fleet := by
    intro i linked
    have atZero : i = 0 := by cases fault <;> exact (Option.some.inj linked).symm
    subst i
    cases fault <;> exact ⟨_, rfl, rfl, rfl⟩
  have configured : s.native.limits = some {} := by cases fault <;> rfl
  have buffered : s.native.pendingInput = none := by cases fault <;> rfl
  have gap : s.gap = none := by cases fault <;> rfl
  have move := attachedTick (v := v) s kept configured buffered gap
  have sameNative := quietTickNative s configured (by cases fault <;> rfl)
    (by intro id; cases fault <;> rfl)
  have same : followingTick s = terminalSettledState fault merge (n + 1) := by
    change { s with fleet := (followingTick s).fleet, native := (followingTick s).native } =
      terminalSettledState fault merge (n + 1)
    rw [sameNative]
    rfl
  exact same ▸ move

private theorem terminalSettledControl (fault : Bool) (merge : OpaqueMerge.State) (n : Nat) (i : IssueId) :
    let s := terminalSettledState fault merge n
    let l := s.native.drain.ledger s.fleet i
    l.process ≠ .crashed ∧ ∀ old target, l.phase ≠ .draining old target := by
  let s := terminalSettledState fault merge n
  let a := opaqueStaleSettled fault merge n true
  have control : s.native.drain.control = a.native.drain.control := by cases fault <;> rfl
  change (s.native.drain.ledger s.fleet i).process ≠ .crashed ∧
    ∀ old target, (s.native.drain.ledger s.fleet i).phase ≠ .draining old target
  by_cases hit : i = 0
  · subst i
    cases fault <;> exact ⟨(by intro h; cases h), (by intro _ _ h; cases h)⟩
  · have absent : s.native.drain.control i = none := by
      rw [control]
      exact opaqueOtherControl fault merge n i true hit
    unfold NativeDrain.State.ledger
    rw [absent]
    generalize (NativeDrain.world s.fleet).dispatch.issues i = lookup
    cases lookup <;> exact ⟨(by intro h; cases h), (by intro _ _ h; cases h)⟩

private theorem emptyChoiceCapture (choice : NativeChoice.State) (before after : TimedFleet.State)
    (key : EscalationKey) (since : Nat) (notQueued : ¬ choice.candidate key since)
    (noAttempt : ∀ id, (NativeChoice.world after).daemon.attempts id = none) :
    ¬ (choice.capture before after).candidate key since := by
  rintro (⟨old, _⟩ | ⟨ready, _⟩)
  · exact notQueued old
  · obtain ⟨_, id, _, running⟩ := ready
    rw [noAttempt] at running
    cases running

private theorem terminalSettledChoice (fault : Bool) (merge : OpaqueMerge.State) (n : Nat) (key : EscalationKey)
    (since : Nat) : ¬ (terminalSettledState fault merge n).native.choice.candidate key since := by
  have q0 := emptyChoiceCapture (bootState merge).native.choice (bootState merge).fleet (created merge).fleet
    key since (fun h => h) (fun _ => rfl)
  have q1 := emptyChoiceCapture (created merge).native.choice (created merge).fleet (nativeQueued merge).fleet
    key since q0 (fun _ => rfl)
  have q2 := emptyChoiceCapture (nativeAfterSwitch fault merge).native.choice (nativeAfterSwitch fault merge).fleet
    (nativeRefused fault merge).fleet key since (by cases fault <;> exact q1) (by intro id; cases fault <;> rfl)
  cases fault <;> exact q2

private theorem terminalSettledWork (fault : Bool) (merge : OpaqueMerge.State) (n : Nat) :
    Contracts.Proofs.R12b2.NoQueuedNativeWork (terminalSettledState fault merge n) := by
  refine ⟨?_, ?_, ?_, ?_, ?_, ?_, ?_, terminalSettledChoice fault merge n,
    fun i => (terminalSettledControl fault merge n i).1, ?_⟩
  · constructor
    case attemptsEnded =>
      unfold Contracts.Proofs.R12b2.AttemptsEnded
      intro _ _ found
      cases fault <;> cases found
    all_goals try (cases fault <;>
      first | exact Contracts.Proofs.R12b2.noCandidateWithoutEligibility (fun _ => rfl)
            | exact Contracts.Proofs.R12b2.noWorkReadyWithoutSources _ (fun _ => rfl) (fun _ => rfl)
            | (intros; first | rfl | contradiction))
    intro id req stored
    by_cases this : id = 6
    · subst id
      cases fault <;> intro missing <;> cases missing
    · cases fault <;>
        change put (fun _ => none) 6 (some nativeRequest) id = some req at stored <;>
        rw [put, ite_eq_right this] at stored <;> cases stored
  all_goals cases fault <;> first | rfl | (intro _; rfl) | (intro _ _; rfl) | (intro h; cases h)

private def terminalSettledView (fault : Bool) (merge : OpaqueMerge.State) (n : Nat) : Cut :=
  ⟨terminalSettledState fault merge n, senderReceived⟩

private theorem terminalSettledTail (v : Variant) (fault : Bool) (merge : OpaqueMerge.State) :
    Contracts.Proofs.R12b2.SettledCuts { mode := v } (terminalSettledView fault merge) := by
  refine ⟨?_, fun n => Nat.lt_succ_self _, ?_, ?_, ?_, ?_, ?_⟩
  · intro n
    refine ⟨terminalSettledTick v fault merge n, rfl, ?_⟩
    cases v <;> cases fault <;> exact Or.inr (Or.inl trivial)
  · intro n p selects need
    exact Contracts.Proofs.R12b2.noNeededNativeStep _ (terminalSettledWork fault merge n)
      (Contracts.Proofs.R12b2.noLaunchWithNoSlot (by cases fault <;> rfl))
      (by intro id; cases fault <;> rfl) need senderReceived
  · intro n selects need
    exact Contracts.Proofs.R12b2.noScopedHandlerOutsideDrain _
      (fun i => (terminalSettledControl fault merge n i).2)
      (by intro old target; cases fault <;> intro h <;> cases h)
      (Contracts.Proofs.R12b2.noRejectionWithoutDecision _ (by intro id; cases fault <;> rfl)) need
  · intro n part action _
    apply Contracts.Proofs.R12b2.noSenderAfterSettlingRequests
    · intro req
      by_cases hit : req = nativeRef
      · subst req; rfl
      · simp [senderReceived, senderArrived, senderOffered, put, hit]
    · intro req recorded
      by_cases hit : req = nativeRef
      · subst req; intro h; cases h
      · cases req
        case terminal id =>
          have away : id ≠ 6 := fun eq => hit (congrArg RuleRunner.RequestRef.terminal eq)
          have missing : (terminalSettledState fault merge n).fleet.fleet.finalRequests id = none := by
            cases fault <;> change put (fun _ => none) 6 (some nativeRequest) id = none <;>
              rw [put, ite_eq_right away]
          exact (recorded missing).elim
        all_goals exact False.elim (recorded (by cases fault <;> rfl))
  · intro n
    exact Contracts.Proofs.R12b2.noOfferingWithoutArchitect _
      (by intro key id h; cases fault <;>
          have impossible : (none : Option Attempt) = some ⟨key, .architect, .running⟩ := h.2 <;>
          cases impossible) senderReceived
  · intro n ep
    cases fault <;> intro active <;> cases active

#print axioms terminalSettledTail

private def nativeScriptEntries : Nat → Option Input
  | 0 => some (.dispatch create)
  | 1 => some (.agent submitNative)
  | 9 => some (.senderAccepted nativeRef)
  | _ => none

private def nativeScript : InputTrace := sampleScript nativeScriptEntries (fun _ => true) {}

private def continuedNativeLabel (fault : Bool) (n : Nat) : RuleRunner.Event :=
  if n < 11 then nativeRecoveryLabel fault n else .fleet .tick

private def continuedNativeOwner (fault : Bool) (n : Nat) : Part :=
  if n < 11 then nativeRecoveryOwner fault n else .daemon

private theorem nativeInputCases {n input} (read : nativeScript.at n = some input) :
    input = .dispatch create ∨ input = .agent submitNative ∨ (n = 9 ∧ input = .senderAccepted nativeRef) := by
  simp only [nativeScript, atSampleScript, ite_true] at read
  rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | n
  all_goals cases read
  all_goals first | exact Or.inl rfl | exact Or.inr (Or.inl rfl) | exact Or.inr (Or.inr ⟨rfl, rfl⟩)

private theorem nativeFitted {rules : Rules} (r : Runner rules) (fault : Bool) (merge : OpaqueMerge.State)
    (events : ∀ n, r.event n = continuedNativeLabel fault n)
    (owners : ∀ n, r.owner n = continuedNativeOwner fault n)
    (senders : ∀ n, r.senderEvent n = nativeRecoverySenderLabel n)
    (refused : r.state 8 = nativeRefused fault merge)
    (configured : (r.state 0).native.limits = some {}) : CausalInputs r nativeScript := by
  have notIngress (n : Nat) (ingress : RuleRunner.Ingress) : r.event n ≠ .ingress ingress := by
    rw [events]
    rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | n <;> cases fault <;> intro eq <;> cases eq
  have noNative (n : Nat) : nativeInputAt (r.event n) = none := by
    rw [events]
    rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | n <;> cases fault <;> rfl
  have noRequest (n : Nat) (event : RequestTransport.Event) : r.event n ≠ .request event := by
    rw [events]
    rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | n <;> cases fault <;> intro eq <;> cases eq
  refine ⟨?_, fun n id h => (notIngress n (.ready id) h).elim,
    fun n stop h => (notIngress n (.stopFeed stop) h).elim, ?_⟩
  · refine ⟨⟨?_, ?_⟩, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_,
      sampleScriptDelivers (fun _ _ _ _ => rfl), sampleScriptListed, sampleScriptOrdered, configured⟩
    · intro n entry found
      rw [noNative n] at found
      cases found
    · intro n entry typed read
      rcases nativeInputCases read with rfl | rfl | ⟨_, rfl⟩ <;> cases typed
    · intro n id
      constructor
      · intro h
        rcases nativeInputCases h with impossible | impossible | ⟨_, impossible⟩ <;> cases impossible
      · exact fun h => (notIngress n _ h).elim
    · intro n stop
      constructor
      · intro h
        rcases nativeInputCases h with impossible | impossible | ⟨_, impossible⟩ <;> cases impossible
      · exact fun h => (notIngress n _ h).elim
    · intro n id h
      unfold Seen at h
      rw [events] at h
      rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | n <;> cases fault <;> cases h
    · intro n id h
      unfold Seen at h
      rw [events] at h
      rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | n <;> cases fault <;> cases h
    · intro n ep h
      unfold Seen at h
      rw [events] at h
      rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | n <;> cases fault <;> cases h
    · intro n ep
      constructor
      · intro h
        rcases nativeInputCases h with impossible | impossible | ⟨_, impossible⟩ <;> cases impossible
      · rw [events]
        rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | n <;> cases fault <;> intro eq <;> cases eq
    · exact fun n id h => (noRequest n (.lose id) h).elim
    · intro n h
      rw [events] at h
      rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | n <;> cases fault <;> cases h
    · intro n e sender agent seen
      rw [events] at seen
      rw [senders] at sender
      rw [owners] at agent
      rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | n <;> cases fault <;>
        try cases sender <;> try cases agent <;> cases seen <;> rfl
    · intro n req h
      rw [senders] at h
      rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | n <;> cases h <;> rfl
    · intro n id h
      rw [senders] at h
      rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | n <;> cases h
    · intro n id h
      rw [senders] at h
      rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | n <;> cases h
    · intro n e part _
      rw [owners] at part
      rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | n <;> cases fault <;> cases part
    · intro n e part seen command
      unfold Seen at seen
      rw [events] at seen
      rw [owners] at part
      rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | n <;> cases fault <;>
        try cases part <;> cases seen <;> first | rfl | cases command
  · intro n req read
    rcases nativeInputCases read with impossible | impossible | ⟨rfl, eq⟩
    · cases impossible
    · cases impossible
    · have eqReq : req = nativeRef := by cases eq; rfl
      subst req
      refine ⟨8, by decide, ?_⟩
      rw [refused]
      cases fault <;> intro impossible <;> cases impossible

/-- The original disposes the typed terminal effect before finishing; the
mutant commits the switch at the shared crash cut with that effect unresolved.
Both later process the same stale terminal request and transport reply. -/
theorem exactNativeCrashDrain (merge : OpaqueMerge.State) : r12_26_nativeDrain recoveryFault := by
  let pa : Prefix Original 11 :=
    ⟨nativeRecoveryState false merge, nativeRecoverySender, nativeRecoveryOwner false, nativeRecoveryLabel false,
      nativeRecoverySenderLabel, fun n early => (nativeIndexedEdges merge n early).1⟩
  let pb : Prefix recoveryFault 11 :=
    ⟨nativeRecoveryState true merge, nativeRecoverySender, nativeRecoveryOwner true, nativeRecoveryLabel true,
      nativeRecoverySenderLabel, fun n early => (nativeIndexedEdges merge n early).2⟩
  have inactive (fault : Bool) (n ep : Nat) (early : n < 11) :
      (fleet (nativeRecoveryState fault merge n)).release ≠ .active ep := by
    rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | n
    all_goals first | omega | (cases fault <;> intro h <;> cases h)
  have ca : pa.ReleaseCarry := fun n early ep active _ => (inactive false n ep early active).elim
  have cb : pb.ReleaseCarry := fun n early ep active _ => (inactive true n ep early active).elim
  obtain ⟨a, b, fairA, fairB, _, fixed, states, labels, tail, _⟩ :=
    Contracts.Proofs.R12b2.joinSettledPair pa pb
      (terminalSettledTail .original false merge) (terminalSettledTail .uncheckedRecoveryDrain true merge)
      ⟨rfl, rfl⟩ ⟨rfl, rfl⟩ ca cb
  have eventA (n : Nat) : a.event n = continuedNativeLabel false n := by
    unfold continuedNativeLabel
    split
    · exact (labels n (by assumption)).1
    · have idx : n = 11 + (n - 11) := by omega
      simpa only [← idx] using (tail (n - 11)).1
  have eventB (n : Nat) : b.event n = continuedNativeLabel true n := by
    unfold continuedNativeLabel
    split
    · exact (labels n (by assumption)).2.1
    · have idx : n = 11 + (n - 11) := by omega
      simpa only [← idx] using (tail (n - 11)).2.1
  have ownerA (n : Nat) : a.owner n = continuedNativeOwner false n := by
    unfold continuedNativeOwner
    split
    · exact (labels n (by assumption)).2.2.1
    · have idx : n = 11 + (n - 11) := by omega
      simpa only [← idx] using (tail (n - 11)).2.2.1
  have ownerB (n : Nat) : b.owner n = continuedNativeOwner true n := by
    unfold continuedNativeOwner
    split
    · exact (labels n (by assumption)).2.2.2.1
    · have idx : n = 11 + (n - 11) := by omega
      simpa only [← idx] using (tail (n - 11)).2.2.2.1
  have senderA (n : Nat) : a.senderEvent n = nativeRecoverySenderLabel n := by
    by_cases early : n < 11
    · exact (labels n early).2.2.2.2.1
    · have idx : n = 11 + (n - 11) := by omega
      have quiet : nativeRecoverySenderLabel n = none := by
        rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ <;> first | rfl | omega
      rw [quiet]
      simpa only [← idx] using (tail (n - 11)).2.2.2.2.1
  have senderB (n : Nat) : b.senderEvent n = nativeRecoverySenderLabel n := by
    by_cases early : n < 11
    · exact (labels n early).2.2.2.2.2
    · have idx : n = 11 + (n - 11) := by omega
      have quiet : nativeRecoverySenderLabel n = none := by
        rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ <;> first | rfl | omega
      rw [quiet]
      simpa only [← idx] using (tail (n - 11)).2.2.2.2.2
  have bootA := opaqueBooted a merge (states 0 (by decide)).1 (states 0 (by decide)).2.2.1
  have bootB := opaqueBooted b merge (states 0 (by decide)).2.1 (states 0 (by decide)).2.2.2
  have configA : (a.state 0).native.limits = some {} := by rw [(states 0 (by decide)).1]; rfl
  have fitA := nativeFitted a false merge eventA ownerA senderA (states 8 (by decide)).1 configA
  have fitB := nativeFitted b true merge eventB ownerB senderB (states 8 (by decide)).2.1
    (by rw [(states 0 (by decide)).2.1]; rfl)
  have fromB : b.state 5 = nativeRecovered merge := (states 5 (by decide)).2.1
  have toB : b.state 6 = nativeFinished true merge := (states 6 (by decide)).2.1
  have doneB : b.event 5 = .mode (.finishSwitch 1 .a1) := eventB 5
  have oldEffect : ((project b nativeScript).modeLedger 5 0).effects nativeAddress = some nativeEffect := by
    change (ProjectedModeLedger b 5 0).effects nativeAddress = some nativeEffect
    unfold ProjectedModeLedger
    rw [fromB]
    rfl
  have missing : ((project b nativeScript).modeLedger 6 0).nativeDispositions nativeAddress = none := by
    change (ProjectedModeLedger b 6 0).nativeDispositions nativeAddress = none
    unfold ProjectedModeLedger
    rw [toB]
    change (((nativeRecovered merge).native.drain.handoverGrants (nativeRecovered merge).fleet 0 .a1 1).rows 0).dispositions
      nativeAddress = none
    rw [NativeDrain.State.handoverGrantsNoneHeld _ _ _ _ _ (noneHeld rfl)] <;> rfl
  have rejects : ¬ ModeFence b (project b nativeScript) := by
    apply Engine.V7.Proofs.R12b2.unfinishedNativeAttachedDrainRefutesModeFence
      (addr := nativeAddress) (effect := nativeEffect) (n := 5)
      (issue := 0) (epoch := 1) (target := .a1)
      (before := { row := row, stepless := false, modeEpoch := 1 })
      (after := { row := row, stepless := false, modeEpoch := 1 })
      ?_ doneB ?_ ?_ ?_ oldEffect (by decide) (by intro _ impossible; cases impossible) missing
    · rw [fromB]; rfl
    · rw [fromB]; rfl
    · rw [toB]; rfl
    · change (ProjectedModeLedger b 6 0).phase = .active .a1
      unfold ProjectedModeLedger
      rw [toB]; rfl
  have cert : CertifiedOriginal Temporal ModeFence := by
    intro r i boot causal _
    obtain ⟨_, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, configured⟩ := causal.1
    exact Ownership.modeFence r i boot configured
  refine ⟨?_, cert, a, b, nativeScript, nativeScript, 5, (0, nativeEffect, .a1), bootA, bootB, fitA, fitB, fixed,
    sampleScriptMatches (fun _ _ => rfl) (fun _ _ _ _ => rfl), ?_, ?_, ?_, fairA, fairB,
    ?_, ?_, ?_, ?_, Ownership.modeFence a nativeScript bootA configA, rejects⟩
  · unfold SingleFault
    refine Or.inr ⟨fun h => h rfl, Or.inr ⟨fun h => h rfl, Or.inl ⟨by decide, ?_⟩⟩⟩
    intro q member
    simp only [List.mem_cons, List.not_mem_nil, or_false] at member
    rcases member with rfl | rfl | rfl | rfl | rfl | rfl | rfl | rfl | rfl | rfl | rfl | rfl | rfl <;>
      exact fun differs => differs rfl
  · exact ⟨fun _ _ _ _ => rfl, fun _ _ _ _ => rfl, fun _ _ _ _ => rfl, fun _ _ _ _ => rfl,
      fun _ _ _ _ => rfl, fun _ _ _ _ => rfl, fun _ _ _ _ _ => rfl, fun _ _ _ _ _ => rfl⟩
  · intro n early
    have saved := states n (by omega)
    rcases n with _ | _ | _ | _ | _ | _ | n
    all_goals first | exact ⟨saved.1.trans saved.2.1.symm, saved.2.2.1.trans saved.2.2.2.symm⟩ | omega
  · intro n early
    have saved := labels n (by omega)
    rcases n with _ | _ | _ | _ | _ | n
    all_goals first | exact ⟨saved.2.2.1.trans saved.2.2.2.1.symm, saved.1.trans saved.2.1.symm,
      saved.2.2.2.2.1.trans saved.2.2.2.2.2.symm⟩ | omega
  · refine ⟨?_, by decide, ?_, ?_, ?_⟩
    · rw [(states 5 (by decide)).1]; rfl
    · rw [(states 5 (by decide)).1]; rfl
    · change (ProjectedModeLedger a 5 0).effects nativeAddress = some nativeEffect
      unfold ProjectedModeLedger
      rw [(states 5 (by decide)).1]; rfl
    · change (ProjectedModeLedger a 5 0).nativeDispositions nativeAddress = none
      unfold ProjectedModeLedger
      rw [(states 5 (by decide)).1]; rfl
  · refine ⟨?_, by decide, ?_, oldEffect, ?_⟩
    · rw [fromB]; rfl
    · rw [fromB]; rfl
    · change (ProjectedModeLedger b 5 0).nativeDispositions nativeAddress = none
      unfold ProjectedModeLedger
      rw [fromB]; rfl
  · refine ⟨6, by decide, 1, eventA 6, ?_⟩
    change (ProjectedModeLedger a 6 0).nativeDispositions nativeAddress ≠ none
    unfold ProjectedModeLedger
    rw [(states 6 (by decide)).1]
    intro no; cases no
  · dsimp only
    exact ⟨(by rw [fromB]; exact doneB), missing⟩

#print axioms exactNativeCrashDrain

#print axioms bootedOpaqueStaleStart
#print axioms bootedOpaqueCrashDrain

end Engine.V7.Proofs.R12b2.AttachedCutover
