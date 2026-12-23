import Engine.Proofs.R12b2.Violations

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

#print axioms bootedOpaqueStaleStart
#print axioms bootedOpaqueCrashDrain

end Engine.V7.Proofs.R12b2.AttachedCutover
