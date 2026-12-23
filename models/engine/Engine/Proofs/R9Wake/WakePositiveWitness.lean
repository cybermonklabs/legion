import Engine.Proofs.R9Wake.WakeService
import Engine.Proofs.R9Wake.WakeFirstDrain

namespace Engine.V7.Contracts.Proofs.R9

open Engine.V6 TimedFleet

namespace WakePositive

private abbrev key := WakeFirstDrain.key
private abbrev label : TimedFleet.Event := .base (.engine (.engine (.wakePersonWait 0)))

private noncomputable def predecessor (merge : OpaqueMerge.State) := WakeFirstDrain.before merge
private noncomputable def offline (merge : OpaqueMerge.State) : GapControls.Cursor :=
  (predecessor merge).gap.getD (GapControls.initial (predecessor merge).fleet).cursor
private noncomputable def cursor (merge : OpaqueMerge.State) :=
  ((offline merge).withFleet (predecessor merge).fleet).reconcile.cursor
private noncomputable def online (merge : OpaqueMerge.State) := connectedAt (predecessor merge) (offline merge)

private theorem comesOnline (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (predecessor merge) .daemon (.gap (.reconnect (offline merge).published)) (online merge) :=
  reconnectsInsideDrain _ _ rfl rfl rfl {} rfl

private noncomputable def clearedFleet (merge : OpaqueMerge.State) :=
  let s := online merge
  let w := world s
  let nextWorld := { w with daemon := { w.daemon with personWaits := put w.daemon.personWaits 0 none } }
  let nextFleet := { fleet s with engine := { (fleet s).engine with world := nextWorld } }
  s.fleet.afterBase (.engine (.engine (.wakePersonWait 0))) nextFleet

private noncomputable def cleared (merge : OpaqueMerge.State) : RuleRunner.State :=
  changesCursor (online merge) (.fleet label)
    (((cursor merge).withFleet (online merge).fleet).afterFleet .daemon (clearedFleet merge))

private theorem exactWake (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (online merge) .daemon (.gap (.fleet label)) (cleared merge) := by
  let s := online merge
  let t := clearedFleet merge
  let w := world s
  have ⟨wait, answered, held, _, _⟩ := trackedAnsweredBootCut merge
  change CurrentWait s key 2 at wait
  change (world s).dispatch.personAnswers 2 = some () at answered
  change (fleet s).hasAdmittedSlot key at held
  obtain ⟨ask, stored, askKey, _, registration, _, row, found, rowKey, active⟩ := wait
  have native : TimedFleet.Step s.fleet .daemon label t :=
    .base _ _ _ _ (.engine _ _ _ _ (.engine _ _ _ _ (.wakePersonWait w 0 2 registration answered) rfl)
      trivial trivial) trivial ⟨2, ask, row, registration, answered, stored, found, askKey.trans rowKey, active⟩
  have drain : Original.permitsDrainGap s (.fleet label) t := by
    refine ⟨fun _ old present => ⟨old, present, rfl, rfl⟩, ?_, ?_⟩
    · rintro _ ⟨kind, _⟩ _ queued; cases kind <;> cases queued
    · rintro _ ⟨kind, _⟩ accepted; cases kind <;> cases accepted
  refine .gap s rfl (.native _ native (Or.inr rfl) (Or.inl trivial)) (by intro _ bad; cases bad)
    (Or.inl rfl) ⟨trivial, ?_⟩ drain
  exact ⟨2, ask, registration, stored, answered, congrArg EscalationKey.issue askKey,
    askKey.symm ▸ held, Or.inl (askKey.symm ▸ (show RuleRunner.nativeDeciderOwns s.native.drain s.fleet key from
      ⟨WakeFirstDrain.row, rfl, rfl, rfl, rfl, rfl⟩))⟩

private noncomputable def ticks (merge : OpaqueMerge.State) : Nat → RuleRunner.State
  | 0 => cleared merge
  | n + 1 => tickReplay (ticks merge n) (cursor merge)

private theorem ticksFrame (merge : OpaqueMerge.State) (n : Nat) :
    (ticks merge n).gap = some (cursor merge) ∧ (ticks merge n).modeIssue = none ∧
    (ticks merge n).native.limits = some {} ∧ (ticks merge n).native.pendingInput = none ∧
    (world (ticks merge n)).daemon.personWaits 0 = none := by
  induction n with
  | zero => exact ⟨rfl, rfl, rfl, rfl, rfl⟩
  | succ n ih =>
    obtain ⟨_, mode, configured, quiet, noWait⟩ := ih
    refine ⟨rfl, mode, ?_, ?_, noWait⟩
    · exact (RuleRunner.NativeState.captureGapKeepsLimits _ _ _ _).trans configured
    · simp [ticks, tickReplay, changesCursor, RuleRunner.NativeState.captureGap, configured,
        RuleRunner.NativeState.captureFleet, RuleRunner.NativeState.afterFleet, quiet]

private theorem emptyWaitCannotWake {s t : RuleRunner.State} {e : RuleRunner.Event}
    (tracked : s.gap ≠ none) (config : s.native.limits = some {}) (empty : (world s).daemon.personWaits 0 = none)
    (step : RuleRunner.Step Original s .daemon e t) (seen : timedEvent e = some label) : False := by
  cases step
  all_goals try exact tracked (by assumption)
  all_goals try cases seen
  case gap =>
    cases ‹GapControls.Step _ _ _ _ _› <;> try cases seen
    obtain ⟨next, native⟩ : ∃ next, Original.permitsNativeGap s (.fleet label) next := ⟨_, by assumption⟩
    unfold RuleRunner.Rules.permitsNativeGap at native
    rw [config] at native
    unfold RuleRunner.Rules.permitsNativeFleet at native
    rw [config] at native
    obtain ⟨_, id, _, registered, _⟩ := native
    change s.fleet.fleet.engine.world.daemon.personWaits 0 = none at empty
    rw [empty] at registered
    cases registered
  case duties =>
    cases ‹NativeDuties.Step _ _ _ _ _ _ _ _›
    all_goals cases ‹NativeDuties.Duty› <;> cases seen
  case dutyInput => cases ‹NativeDuties.Duty› <;> cases seen

private noncomputable def witness (merge : OpaqueMerge.State) : Runner Original where
  state
    | 0 => online merge
    | n + 1 => ticks merge n
  event
    | 0 => .gap (.fleet label)
    | _ => .gap (.fleet .tick)
  owner _ := .daemon
  sender _ := {}
  senderEvent _ := none
  valid n := by
    cases n with
    | zero => exact ⟨exactWake merge, rfl, Or.inr (Or.inl trivial)⟩
    | succ n =>
      obtain ⟨tracked, mode, config, quiet, _⟩ := ticksFrame merge n
      exact ⟨tickReplayStep _ _ {} config mode tracked rfl quiet, rfl,
        Or.inr (Or.inl (by simp [RuleRunner.Rules.allowsNormal, quiet]))⟩

private theorem wakeService (merge : OpaqueMerge.State) :
    Services (witness merge) .daemon fun e => timedEvent e = some label := by
  intro n recurrent
  cases n with
  | zero => exact ⟨0, Nat.le_refl _, rfl, rfl⟩
  | succ n =>
    obtain ⟨m, later, e, t, seen, actual, _⟩ := recurrent (n + 1) (Nat.le_refl _)
    cases m with
    | zero => omega
    | succ m =>
      have move : RuleRunner.Step Original (ticks merge m) .daemon e t := by
        simpa [Runner.policy, witness] using actual
      obtain ⟨tracked, _, config, _, empty⟩ := ticksFrame merge m
      exact (emptyWaitCannotWake (by rw [tracked]; intro bad; cases bad) config empty move seen).elim

end WakePositive

/-- The opposite cut is reachable: the exact same answered wait is exposed
by reconnect before fencing, then the selected native edge clears it. -/
theorem connectedAnsweredWaitActuallyWakes (merge : OpaqueMerge.State) :
    ∃ r : Runner Original, ∃ mark,
      RuleRunner.Step Original (WakeFirstDrain.before merge) .daemon (.gap (.reconnect mark)) (r.state 0) ∧
      RuleRunner.nativeDeciderOwns (r.state 0).native.drain (timed (r.state 0)) WakeFirstDrain.key ∧
      (∃ c, (r.state 0).gap = some c ∧ c.connected = true) ∧
      ∃ m, ExactNativeWake r 0 m WakeFirstDrain.key 2 := by
  let r := WakePositive.witness merge
  have owns : RuleRunner.nativeDeciderOwns (r.state 0).native.drain (timed (r.state 0)) WakeFirstDrain.key :=
    ⟨WakeFirstDrain.row, rfl, rfl, rfl, rfl, rfl⟩
  refine ⟨r, _, WakePositive.comesOnline merge, owns, ⟨_, rfl, rfl⟩, ?_⟩
  have retained (m : Nat) (_ : 0 ≤ m)
      (prior : ∀ j, 0 ≤ j → j < m → ¬ Seen r j (.base (.engine (.engine (.wakePersonWait 0))))) :
      RegisteredWait (r.state m) WakeFirstDrain.key 2 ∧
      (world (r.state m)).dispatch.personAnswers 2 = some () ∧
      (fleet (r.state m)).hasAdmittedSlot WakeFirstDrain.key ∧
      (fleet (r.state m)).occupied = (fleet (r.state 0)).occupied := by
    cases m with
    | zero =>
      obtain ⟨waiting, answered, held, _, _⟩ := trackedAnsweredBootCut merge
      exact ⟨CurrentWait.registered waiting, answered, held, rfl⟩
    | succ m => exact (prior 0 (Nat.le_refl _) (Nat.zero_lt_succ m) rfl).elim
  have source : ∃ owed record, record.key = WakeFirstDrain.key ∧
      ∀ m ≥ 0, (∀ j, 0 ≤ j → j < m → ¬ Seen r j (.base (.engine (.engine (.wakePersonWait 0))))) →
        (r.state m).native.duties.sources owed = some (.answer 2, WakeFirstDrain.key) ∧
        (world (r.state m)).dispatch.obligations owed = some record := by
    refine ⟨4, ⟨WakeFirstDrain.key, 0, 1⟩, rfl, ?_⟩
    intro m _ prior
    cases m with
    | zero => exact ⟨rfl, rfl⟩
    | succ m => exact (prior 0 (Nat.le_refl _) (Nat.zero_lt_succ m) rfl).elim
  obtain ⟨m, _, exactWake⟩ := recurringJointWakeSelects r 0 WakeFirstDrain.key 2
    (WakePositive.wakeService merge) retained source (by intro _ bad; cases bad)
    (fun never => (never 0 (Nat.le_refl _) rfl).elim)
  exact ⟨m, exactWake⟩

#print axioms connectedAnsweredWaitActuallyWakes

end Engine.V7.Contracts.Proofs.R9
