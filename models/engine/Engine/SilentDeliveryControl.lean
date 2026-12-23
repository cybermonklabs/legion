import Engine.RuleRunner

namespace Engine.V7.RuleRunner.SilentDeliveryControl

open Engine.V6

private def key : EscalationKey := ⟨0, 0⟩
private def row : Issue := { row := ⟨.in_progress, true, ⟨0, 0⟩⟩ }
private def owed : OwedRecord := ⟨key, 1, 4⟩
private def limits : NativeTiming.Limits := { replace := fun _ => 3 }
private def before (merge : OpaqueMerge.State) : State := {
  merge
  mode := OpaqueModeDrain.initial .a2
  native := { limits := some limits, drain := { rows := fun issue => if issue = 0 then
    { effects := put (fun _ => none) (.start, 8) (some ⟨8, .start, .a2, 0⟩) }
    else {} } }
  fleet := { now := 9, fleet := { engine := { world := {
    dispatch := {
      issues := put (fun _ => none) 0 (some row)
      obligations := put (fun _ => none) 4 (some owed) }
    daemon := {
      slots := [0]
      architectAuthority := put (fun _ => none) key (some 8)
      attempts := put (fun _ => none) 8 (some ⟨key, .architect, .running⟩)
      nudged := put (fun _ => none) 4 (some 5) } } } } } }

private theorem current (merge : OpaqueMerge.State) : (before merge).fleet.current key :=
  ⟨row, rfl, rfl, Or.inl rfl⟩

private theorem waitingOnNoPerson (merge : OpaqueMerge.State) :
    ¬ (NativeDuties.world (before merge).fleet).openPersonWait key := by
  rintro ⟨id, ask, noWait, _⟩
  cases noWait

private theorem permission (rules : Rules) (merge : OpaqueMerge.State) :
    rules.permitsSilentReplacement (before merge) key 8 :=
  Or.inl ⟨⟨row, rfl, rfl, rfl, rfl, rfl⟩, rfl⟩

/-- The prior nudge is old enough, but this attempt never received duty 4. -/
theorem noReplacementBeforeDelivery (merge : OpaqueMerge.State) (out : State) :
    ¬ Step {} (before merge) .daemon (.replaceSilent 4 8) out := by
  intro moved
  cases moved with
  | replaceSilent _ _ _ _ _ _ _ _ _ _ _ _ due _ _ =>
    rcases due with ⟨_, receipt, _⟩ | ⟨fault, _⟩
    · cases receipt
    · cases fault

/-- Removing the delivery guard allows the same attempt to be replaced unread. -/
theorem removedGuardReplacesBeforeDelivery (merge : OpaqueMerge.State) :
    ∃ out, Step { replacesUnread := true } (before merge) .daemon (.replaceSilent 4 8) out ∧
      (before merge).native.duties.reads (.work 4, 8) = none ∧
      (NativeDuties.world out.fleet).daemon.attempts 8 = some ⟨key, .architect, .ended⟩ := by
  exact ⟨_, .replaceSilent _ 4 8 owed limits 5 rfl rfl rfl (current merge) ⟨rfl, rfl⟩ rfl
    (waitingOnNoPerson merge) (Or.inr ⟨rfl, by exact (show 5 + 3 ≤ 9 by decide)⟩) rfl
    (permission _ merge), rfl, rfl⟩

private def delivered (merge : OpaqueMerge.State) : State :=
  let s := before merge
  let next := { s.native.duties with reads := put s.native.duties.reads (.work 4, 8) (some key) }
  { s with native := s.native.captureDutyInput next s.native.finalization (.work 4) 8 s.fleet.now }

private theorem intake (merge : OpaqueMerge.State) :
    Step {} (before merge) .daemon (.dutyInput (.work 4) 8) (delivered merge) :=
  .dutyInput _ (.deliver (.delivery _ _ _ _ _ key ⟨owed, rfl, rfl, rfl⟩
    (current merge) ⟨rfl, rfl⟩ ⟨rfl, trivial⟩)) (by simp [before, State.keepsMode])
    ((before merge).intakeOfReader (.work 4) 8 key
      (Or.inl ⟨⟨row, rfl, rfl, rfl, rfl, rfl⟩, Or.inl rfl⟩))

private theorem tooEarlyAfterDelivery (merge : OpaqueMerge.State) (out : State) :
    ¬ Step {} (delivered merge) .daemon (.replaceSilent 4 8) out := by
  intro move
  cases move with
  | replaceSilent _ _ d limit nudge configured duty _ _ _ nudged _ due _ _ =>
    have sameOwed : owed = d := Option.some.inj duty
    have sameLimits : limits = limit := Option.some.inj configured
    have sameNudge : (5 : Nat) = nudge := Option.some.inj nudged
    subst d
    subst limit
    subst nudge
    rcases due with ⟨sample, _, clock, due⟩ | ⟨fault, _⟩
    · have exactClock : (9 : Nat) = sample := Option.some.inj clock
      subst sample
      exact (by decide : ¬ max 5 9 + 3 ≤ 9) due
    · cases fault

/-- Actual intake stamps the clock without moving the duty's deadline or nudge. -/
theorem deliveryStartsSilenceClock (merge : OpaqueMerge.State) :
    Step {} (before merge) .daemon (.dutyInput (.work 4) 8) (delivered merge) ∧
    (delivered merge).native.firstDeliveryAt (.work 4, 8) = some 9 ∧
    (NativeDuties.world (delivered merge).fleet).dispatch.obligations 4 = some owed ∧
    (NativeDuties.world (delivered merge).fleet).daemon.nudged 4 = some 5 ∧
    (∀ out, ¬ Step {} (delivered merge) .daemon (.replaceSilent 4 8) out) :=
  ⟨intake merge, rfl, rfl, rfl, tooEarlyAfterDelivery merge⟩

private def ticked (s : State) : State :=
  let f := { s.fleet with now := s.fleet.now + 1 }
  { s with fleet := f, native := s.native.captureFleet s.fleet .tick f }

private theorem tick (s : State) (gap : s.gap = none) (unattached : s.modeIssue = none)
    (quiet : s.native.pendingInput = none) : Step {} s .daemon (.fleet .tick) (ticked s) := by
  have mode : s.keepsMode (ticked s).fleet := by simp [State.keepsMode, unattached]
  have native : ({} : Rules).permitsNativeFleet s .tick (ticked s).fleet := by
    cases cfg : s.native.limits <;> simp [Rules.permitsNativeFleet, Rules.allowsNormal, cfg, quiet]
  have drain : ({} : Rules).permitsDrainFleet s .tick (ticked s).fleet := by
    unfold Rules.permitsDrainFleet
    split
    · trivial
    · refine ⟨fun i r h => ⟨r, h, rfl, rfl⟩, ?_, ?_⟩
      · rintro i ⟨kind, id⟩ effect impossible
        cases kind <;> cases impossible
      · rintro i ⟨kind, id⟩ impossible
        cases kind <;> cases impossible
  exact .fleet s (.native (.tick _)) (State.keepsModeAtOfKeepsMode mode) gap trivial (Or.inl rfl) native drain

/-- No new nudge is needed after late delivery. Three actual ticks exhaust
the three-sample grace and enable replacement of exactly the delivered attempt. -/
theorem deliveredSilenceCanReplace (merge : OpaqueMerge.State) :
    ∃ first second third out,
      Step {} (delivered merge) .daemon (.fleet .tick) first ∧
      Step {} first .daemon (.fleet .tick) second ∧
      Step {} second .daemon (.fleet .tick) third ∧
      third.fleet.now = 12 ∧ Step {} third .daemon (.replaceSilent 4 8) out ∧
      (NativeDuties.world out.fleet).dispatch.obligations 4 = some owed ∧
      (NativeDuties.world out.fleet).daemon.nudged 4 = some 5 ∧
      (NativeDuties.world out.fleet).daemon.attempts 8 = some ⟨key, .architect, .ended⟩ := by
  let first := ticked (delivered merge)
  let second := ticked first
  let third := ticked second
  have waiting : ¬ (NativeDuties.world third.fleet).openPersonWait key := waitingOnNoPerson merge
  have replaced : Step {} third .daemon (.replaceSilent 4 8) _ :=
    .replaceSilent _ 4 8 owed limits 5 rfl rfl rfl (current merge) ⟨rfl, rfl⟩ rfl waiting
      (Or.inl ⟨9, rfl, rfl, show max 5 9 + 3 ≤ 12 by decide⟩) rfl (permission _ merge)
  exact ⟨first, second, third, _, tick _ rfl rfl rfl, tick _ rfl rfl rfl, tick _ rfl rfl rfl,
    rfl, replaced, rfl, rfl, rfl⟩

/-- Removing replacement leaves that exact delivered, overdue attempt live;
the original still takes a replacement at the same cut. -/
theorem deliveredSilenceReplacementRemoved (merge : OpaqueMerge.State) :
    ∃ atLimit out,
      Step {} atLimit .daemon (.replaceSilent 4 8) out ∧
      (NativeDuties.world atLimit.fleet).daemon.attempts 8 = some ⟨key, .architect, .running⟩ ∧
      (NativeDuties.world atLimit.fleet).dispatch.obligations 4 = some owed ∧
      ∀ p next, ¬ Step { fleet := .dropsSilentReplacement } atLimit p (.replaceSilent 4 8) next := by
  let atLimit := ticked (ticked (ticked (delivered merge)))
  have original : Step {} atLimit .daemon (.replaceSilent 4 8) _ :=
    .replaceSilent _ 4 8 owed limits 5 rfl rfl rfl (current merge) ⟨rfl, rfl⟩ rfl (waitingOnNoPerson merge)
      (Or.inl ⟨9, rfl, rfl, show max 5 9 + 3 ≤ 12 by decide⟩) rfl (permission _ merge)
  refine ⟨atLimit, _, original, rfl, rfl, ?_⟩
  intro p next moved
  cases moved
  exact (by assumption : False)

private def elapsed (merge : OpaqueMerge.State) : State := ticked (ticked (ticked (delivered merge)))

private noncomputable def fenced (merge : OpaqueMerge.State) : State :=
  let s := elapsed merge
  let control : NativeDrain.Control := { phase := .draining .a2 .a1, epoch := 1 }
  let f := NativeDrain.reflect s.fleet 0 row .a2 1
  { s with
    fleet := f
    native := { s.native with
      drain := s.native.drain.setControl 0 control
      dutyDrain := ({} : Rules).afterNativeDutyDrain s 0 f (.fence 0 .a1) } }

private theorem fences (merge : OpaqueMerge.State) :
    Step {} (elapsed merge) .dispatch (.drain (.fence 0 .a1)) (fenced merge) :=
  .drain (elapsed merge) rfl
    (.fence _ _ 0 row .a2 .a1 rfl (show OpaqueModeDrain.Process.running ≠ .crashed by decide)
      rfl rfl rfl (by decide))
    (by intro _ absent; cases absent) (Or.inr (Or.inr (by intro absent; cases absent)))

private theorem fencedCurrent (merge : OpaqueMerge.State) : (fenced merge).fleet.current key :=
  ⟨{ row with modeEpoch := 1 }, rfl, rfl, Or.inl rfl⟩

/-- The old rule still ends the delivered reader after a real fence of that
issue's old mode epoch. The same obligation and nudge remain in Dispatch. -/
theorem oldRuleReplacesAfterFence (merge : OpaqueMerge.State) :
    ∃ first second out,
      Step {} (before merge) .daemon (.dutyInput (.work 4) 8) (delivered merge) ∧
      Step {} (delivered merge) .daemon (.fleet .tick) first ∧
      Step {} first .daemon (.fleet .tick) second ∧
      Step {} second .daemon (.fleet .tick) (elapsed merge) ∧
      Step {} (elapsed merge) .dispatch (.drain (.fence 0 .a1)) (fenced merge) ∧
      Step { replacesAfterFence := true } (fenced merge) .daemon (.replaceSilent 4 8) out ∧
      (NativeDuties.world out.fleet).dispatch.obligations 4 = some owed ∧
      (NativeDuties.world out.fleet).daemon.nudged 4 = some 5 ∧
      (NativeDuties.world out.fleet).daemon.attempts 8 = some ⟨key, .architect, .ended⟩ := by
  have replaced : Step { replacesAfterFence := true } (fenced merge) .daemon (.replaceSilent 4 8) _ :=
    .replaceSilent _ 4 8 owed limits 5 rfl rfl rfl (fencedCurrent merge) ⟨rfl, rfl⟩ rfl (waitingOnNoPerson merge)
      (Or.inl ⟨9, rfl, rfl, show max 5 9 + 3 ≤ 12 by decide⟩) rfl (Or.inr rfl)
  exact ⟨_, _, _, intake merge, tick _ rfl rfl rfl, tick _ rfl rfl rfl, tick _ rfl rfl rfl,
    fences merge, replaced, rfl, rfl, rfl⟩

theorem replacementRejectsFencedMode (merge : OpaqueMerge.State) (out : State) :
    ¬ Step {} (fenced merge) .daemon (.replaceSilent 4 8) out := by
  intro invalid
  obtain ⟨actual, found, owns, _⟩ := invalid.replacementKeepsNativeOwnership
  have equal : owed = actual := Option.some.inj found
  subst actual
  obtain ⟨_, _, _, _, phase, _⟩ := owns
  cases phase

#print axioms oldRuleReplacesAfterFence
#print axioms replacementRejectsFencedMode

#print axioms deliveredSilenceReplacementRemoved

#print axioms deliveredSilenceCanReplace
#print axioms noReplacementBeforeDelivery
#print axioms removedGuardReplacesBeforeDelivery
#print axioms deliveryStartsSilenceClock

end Engine.V7.RuleRunner.SilentDeliveryControl
