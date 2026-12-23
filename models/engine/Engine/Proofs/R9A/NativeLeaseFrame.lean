import Engine.Contracts

namespace Engine.V7.Contracts.Proofs.R9A

open Engine.V6 TimedFleet

private def SameModeRows (f g : TimedFleet.State) : Prop :=
  ∀ i x y, (NativeDrain.world f).dispatch.issues i = some x → (NativeDrain.world g).dispatch.issues i = some y →
    y.modeEpoch = x.modeEpoch ∧ y.stepless = x.stepless

private def OwnsFrame (s t : NativeDrain.State) (f g : TimedFleet.State) : Prop :=
  ∀ i x y, (NativeDrain.world f).dispatch.issues i = some x → (NativeDrain.world g).dispatch.issues i = some y →
    y.modeEpoch = x.modeEpoch → x.stepless = true → (s.ledger f i).phase = .active .a2 →
    (s.ledger f i).epoch = x.modeEpoch →
    y.stepless = true ∧ (t.ledger g i).phase = .active .a2 ∧ (t.ledger g i).epoch = y.modeEpoch

private theorem sameModeRowsOfEquality {f g : TimedFleet.State}
    (same : (NativeDrain.world g).dispatch.issues = (NativeDrain.world f).dispatch.issues) : SameModeRows f g := by
  intro i x y one two
  rw [same] at two
  cases Option.some.inj (two.symm.trans one)
  exact ⟨rfl, rfl⟩

private theorem updateSameMode {f g : TimedFleet.State} {i : IssueId} {x y : Issue}
    (found : (NativeDrain.world f).dispatch.issues i = some x)
    (write : (NativeDrain.world g).dispatch.issues = put (NativeDrain.world f).dispatch.issues i (some y))
    (mode : y.modeEpoch = x.modeEpoch) (stepMode : y.stepless = x.stepless) : SameModeRows f g := by
  intro j old new before after
  rw [write] at after
  by_cases same : j = i
  · subst j
    have oldEq := Option.some.inj (found.symm.trans before)
    have newEq : y = new := Option.some.inj (by simpa [put] using after)
    subst old
    subst new
    exact ⟨mode, stepMode⟩
  · have exactRow : old = new := Option.some.inj (before.symm.trans (by simpa [put, same] using after))
    subst new
    exact ⟨rfl, rfl⟩

private theorem ledgerKnownRow (s : NativeDrain.State) (f : TimedFleet.State) (i : IssueId)
    (x : Issue) (found : (NativeDrain.world f).dispatch.issues i = some x) :
    (s.ledger f i).toControl =
      (s.control i).getD { phase := .active (NativeDrain.issueMode x), epoch := x.modeEpoch } := by
  unfold NativeDrain.State.ledger
  rw [found] <;> rfl

private theorem sameLeaseCoordinate {s t : NativeDrain.State} {f g : TimedFleet.State} {i : IssueId} {x y : Issue}
    (found : (NativeDrain.world f).dispatch.issues i = some x)
    (after : (NativeDrain.world g).dispatch.issues i = some y) (control : t.control i = s.control i)
    (epoch : y.modeEpoch = x.modeEpoch) (first : x.stepless = true) (next : y.stepless = true)
    (active : (s.ledger f i).phase = .active .a2) (seen : (s.ledger f i).epoch = x.modeEpoch) :
    y.stepless = true ∧ (t.ledger g i).phase = .active .a2 ∧ (t.ledger g i).epoch = y.modeEpoch := by
  have sameMode : NativeDrain.issueMode y = NativeDrain.issueMode x := by simp [NativeDrain.issueMode, first, next]
  have same : (t.ledger g i).toControl = (s.ledger f i).toControl := by
    rw [ledgerKnownRow t g i y after, ledgerKnownRow s f i x found, control, epoch, sameMode]
  exact ⟨next, (congrArg NativeDrain.Control.phase same).trans active,
    (congrArg NativeDrain.Control.epoch same).trans (seen.trans epoch.symm)⟩

private theorem ownsStableUnderControl {s t : NativeDrain.State} {f g : TimedFleet.State}
    (control : t.control = s.control) (sameMode : SameModeRows f g) : OwnsFrame s t f g := by
  intro i x y found after epoch stepless active seen
  exact sameLeaseCoordinate found after (congrFun control i) epoch stepless
    ((sameMode i x y found after).2.trans stepless) active seen

private theorem permitsModeRows {s : NativeDrain.State} {f g : TimedFleet.State} {e : TimedFleet.Event}
    (allowed : s.permitsFleet f e g .original) : SameModeRows f g := by
  intro i x y found after
  obtain ⟨row, stored, epoch, stepMode⟩ := allowed.1 i x found
  cases Option.some.inj (after.symm.trans stored)
  exact ⟨epoch, stepMode⟩

private theorem fleetOwnsFrame {s : RuleRunner.State} {t : TimedFleet.State} {e : TimedFleet.Event} {limits : Limits}
    (cfg : s.native.limits = some limits) (allowed : Original.permitsDrainFleet s e t) :
    OwnsFrame s.native.drain (s.native.captureFleet s.fleet e t).drain s.fleet t := by
  have permits : s.native.drain.permitsFleet s.fleet e t .original := by simpa [RuleRunner.Rules.permitsDrainFleet, cfg] using allowed
  exact ownsStableUnderControl (by simp [RuleRunner.NativeState.captureFleet, cfg]; rfl) (permitsModeRows permits)

private theorem nativeReflectOwnsFrame (s : NativeDrain.State) (f : TimedFleet.State) (i : IssueId) (row : Issue)
    (ctrl : NativeDrain.Control) (mode : OpaqueModeDrain.Mode) (epoch : Nat)
    (found : (NativeDrain.world f).dispatch.issues i = some row)
    (transition : (s.ledger f i).phase = .active .a2 → epoch ≠ row.modeEpoch) :
    OwnsFrame s (s.setControl i ctrl) f (NativeDrain.reflect f i row mode epoch) := by
  intro j x y before after sameEpoch stepless phase stamp
  by_cases owns : j = i
  · subst j
    have old := Option.some.inj (before.symm.trans found)
    subst x
    have replaced : { row with stepless := decide (mode = .a2), modeEpoch := epoch } = y :=
      Option.some.inj (by simpa [NativeDrain.reflect, NativeDrain.world, put] using after)
    subst y
    exact (transition phase sameEpoch).elim
  · have store : (s.setControl i ctrl).control j = s.control j := by simp [NativeDrain.State.setControl, put, owns]
    have retained : (NativeDrain.world (NativeDrain.reflect f i row mode epoch)).dispatch.issues j =
        (NativeDrain.world f).dispatch.issues j := by simp [NativeDrain.reflect, NativeDrain.world, put, owns]
    have sameRow : x = y := Option.some.inj (before.symm.trans (retained ▸ after))
    subst y
    exact sameLeaseCoordinate before after store rfl stepless stepless phase stamp

private theorem processOnlyOwnsFrame (s : NativeDrain.State) (f : TimedFleet.State) (i : IssueId)
    (process : OpaqueModeDrain.Process) :
    OwnsFrame s (s.setControl i { (s.ledger f i).toControl with process }) f f := by
  intro j x y before after _ stepMode active stamp
  have same := Option.some.inj (before.symm.trans after)
  subst y
  by_cases atIssue : j = i
  · subst j
    exact ⟨stepMode, by simpa [NativeDrain.State.ledger, NativeDrain.State.setControl, put] using active,
      by simpa [NativeDrain.State.ledger, NativeDrain.State.setControl, put] using stamp⟩
  · have control : (s.setControl i { (s.ledger f i).toControl with process }).control j = s.control j := by
      simp [NativeDrain.State.setControl, put, atIssue]
    exact sameLeaseCoordinate before before control rfl stepMode stepMode active stamp

private theorem drainOwnsFrame {s t : NativeDrain.State} {f g p e}
    (move : NativeDrain.Step s f p e t g) (notFleet : e.cutoverIssue.isSome = true) : OwnsFrame s t f g := by
  cases move <;> first
  | exact ownsStableUnderControl rfl (sameModeRowsOfEquality rfl)
  | exact ownsStableUnderControl (by unfold NativeDrain.State.setRows; rfl) (sameModeRowsOfEquality rfl)
  | contradiction
  | skip
  case fence =>
    exact nativeReflectOwnsFrame _ _ _ _ _ _ _ (by assumption) (fun _ => Nat.succ_ne_self _)
  case finishSwitch =>
    expose_names
    have same : ((s.handoverGrants f i target epoch).setControl i { phase := .active target, epoch := epoch }).control =
        (s.setControl i { phase := .active target, epoch := epoch }).control := rfl
    have frame := nativeReflectOwnsFrame s f i x { phase := .active target, epoch := epoch } target epoch found
      (fun before => by rw [before] at draining; cases draining)
    intro j old next before after sameEpoch stepless active stamp
    have actual := frame j old next before after sameEpoch stepless active stamp
    simpa only [NativeDrain.State.ledger, same] using actual
  case abortSwitch =>
    expose_names
    have same : ((s.handoverGrants f i old (epoch + 1)).setControl i { phase := .active old, epoch := epoch + 1 }).control =
        (s.setControl i { phase := .active old, epoch := epoch + 1 }).control := rfl
    have frame := nativeReflectOwnsFrame s f i x { phase := .active old, epoch := epoch + 1 } old (epoch + 1) found
      (fun before => by rw [before] at draining; cases draining)
    intro j prior next before after sameMode stepless active stamp
    have actual := frame j prior next before after sameMode stepless active stamp
    simpa only [NativeDrain.State.ledger, same] using actual
  case crash => exact processOnlyOwnsFrame _ _ _ .crashed
  case boot => exact processOnlyOwnsFrame _ _ _ .recovered

private theorem opaqueSameEpochKeepsA2 {s t : OpaqueModeDrain.State} {p e}
    (step : OpaqueModeDrain.Step .original s p e t) (before : s.phase = .active .a2)
    (epoch : t.epoch = s.epoch) : t.phase = .active .a2 := by
  cases step <;> try exact before
  case fence =>
    change _ + 1 = _ at epoch
    omega
  case finishSwitch =>
    expose_names
    cases before.symm.trans draining
  case abortSwitch =>
    expose_names
    cases before.symm.trans draining

private theorem attachedOwnsFrame (s : RuleRunner.State) (i : IssueId) {mode : OpaqueModeDrain.State} {p e limits}
    (move : OpaqueModeDrain.Step .original s.mode p e mode) (cfg : s.native.limits = some limits)
    (observed : RuleRunner.observeMode s.fleet i s.mode) :
    OwnsFrame s.native.drain (s.native.afterAttachedMode s.fleet i mode e).drain s.fleet (RuleRunner.reflectMode s.fleet i mode) := by
  obtain ⟨row, found, epoch, stepMode⟩ := observed
  let changed := { row with modeEpoch := mode.epoch, stepless := RuleRunner.modeIsA2 mode }
  have rowWrite : (NativeDrain.world (RuleRunner.reflectMode s.fleet i mode)).dispatch.issues =
      put (NativeDrain.world s.fleet).dispatch.issues i (some changed) := by
    change put _ _ (Option.map _ ((NativeDrain.world s.fleet).dispatch.issues i)) = _
    have exactFound : (NativeDrain.world s.fleet).dispatch.issues i = some row := found
    rw [exactFound] <;> rfl
  intro j x y old current sameEpoch a2 running ledgerEpoch
  have control : (s.native.afterAttachedMode s.fleet i mode e).drain.control j =
      if NativeDrain.mirrorsControl e = true then put s.native.drain.control i (some ⟨mode.phase, mode.epoch, mode.process⟩) j
      else s.native.drain.control j := by
    simp only [RuleRunner.NativeState.afterAttachedMode, cfg, Option.isSome_some, ite_true,
      NativeDrain.State.followAttached]
    split
    · unfold NativeDrain.State.setControl
      rw [NativeDrain.State.switchAttachedGrantsKeepsControl]
    · exact congrFun (NativeDrain.State.switchAttachedGrantsKeepsControl _ _ _ _ _) j
  rw [rowWrite] at current
  by_cases same : j = i
  · subst j
    have source := Option.some.inj (old.symm.trans found)
    have target : changed = y := Option.some.inj (by simpa [put] using current)
    subst x
    subst y
    have modeActive : s.mode.phase = .active .a2 := by
      have marker : RuleRunner.modeIsA2 s.mode = true := stepMode.symm.trans a2
      unfold RuleRunner.modeIsA2 at marker
      split at marker
      · assumption
      · cases marker
    have remains := opaqueSameEpochKeepsA2 move modeActive (sameEpoch.trans epoch)
    have updated : changed.stepless = true := by simp [changed, RuleRunner.modeIsA2, remains]
    have written : (NativeDrain.world (RuleRunner.reflectMode s.fleet i mode)).dispatch.issues i = some changed := by
      rw [rowWrite]
      simp [put]
    by_cases mirrors : NativeDrain.mirrorsControl e = true
    · have stored : (s.native.afterAttachedMode s.fleet i mode e).drain.control i =
          some ⟨mode.phase, mode.epoch, mode.process⟩ := by
        rw [control, ite_eq_left mirrors]
        simp [put]
      have exactControl : ((s.native.afterAttachedMode s.fleet i mode e).drain.ledger
          (RuleRunner.reflectMode s.fleet i mode) i).toControl = ⟨mode.phase, mode.epoch, mode.process⟩ := by
        rw [ledgerKnownRow _ _ _ changed written, stored]
        rfl
      exact ⟨updated, (congrArg NativeDrain.Control.phase exactControl).trans remains,
        congrArg NativeDrain.Control.epoch exactControl⟩
    · have saved : (s.native.afterAttachedMode s.fleet i mode e).drain.control i = s.native.drain.control i := by
        rw [control, ite_eq_right mirrors]
      exact sameLeaseCoordinate found written saved sameEpoch a2 updated running ledgerEpoch
  · have rowSame : x = y := Option.some.inj (old.symm.trans (by simpa [put, same] using current))
    subst y
    have saved : (s.native.afterAttachedMode s.fleet i mode e).drain.control j = s.native.drain.control j := by
      rw [control]
      split <;> simp [put, same]
    have written : (NativeDrain.world (RuleRunner.reflectMode s.fleet i mode)).dispatch.issues j = some x := by
      rw [rowWrite]
      simpa [put, same] using old
    exact sameLeaseCoordinate old written saved rfl a2 a2 running ledgerEpoch

private theorem finalizationModeRows {flag s t f next p event}
    (step : NativeFinalization.StepWith flag s f p event t next) : SameModeRows f next := by
  cases step <;> try exact sameModeRowsOfEquality rfl
  case select => expose_names; exact updateSameMode found rfl rfl rfl
  case approve => expose_names; exact updateSameMode found rfl rfl rfl
  case observeOpen =>
    expose_names
    unfold NativeFinalization.observeOpenFleet
    split <;> first | exact sameModeRowsOfEquality rfl | exact updateSameMode found rfl rfl rfl
  case record =>
    expose_names
    unfold NativeFinalization.recordFleet
    split <;> first | exact sameModeRowsOfEquality rfl | exact updateSameMode found rfl rfl rfl

private theorem gapOwnsFrame {s t : RuleRunner.State} {p e limits}
    (step : RuleRunner.Step Original s p (.gap e) t) (cfg : s.native.limits = some limits) :
    OwnsFrame s.native.drain t.native.drain s.fleet t.fleet := by
  cases step
  cases ‹GapControls.Step _ _ _ _ _›
  case native =>
    expose_names
    have allowed : Original.permitsDrainFleet s e ((cursor.withFleet s.fleet).afterFleet p t).fleet := by
      simpa only [RuleRunner.Rules.permitsDrainGap, cfg] using drain
    simpa only [RuleRunner.NativeState.captureGap, cfg] using (fleetOwnsFrame cfg allowed)
  case disconnect => exact ownsStableUnderControl (by simp [RuleRunner.NativeState.captureGap, cfg]; rfl) (sameModeRowsOfEquality rfl)
  case receive => exact ownsStableUnderControl (by simp [RuleRunner.NativeState.captureGap, cfg]; rfl) (sameModeRowsOfEquality rfl)
  case reconnect => exact ownsStableUnderControl (by simp [RuleRunner.NativeState.captureGap, cfg]; rfl) (sameModeRowsOfEquality rfl)
  case skipSnapshot => contradiction
  case retire =>
    expose_names
    exact ownsStableUnderControl (by simp [RuleRunner.NativeState.captureGap, cfg]; rfl)
      (sameModeRowsOfEquality (writesOnlyOwnedFacts actual (.core .issue) (by decide)))
  case gapDropChildFailureDuty => cases (‹RuleRunner.ChildFailureDrop Original _ _ _ _›).fault

private theorem nativeOwnsFrame {s t : RuleRunner.State} {p e limits}
    (step : RuleRunner.Step Original s p e t) (cfg : s.native.limits = some limits) :
    OwnsFrame s.native.drain t.native.drain s.fleet t.fleet := by
  cases step <;> first
  | exact ownsStableUnderControl rfl (sameModeRowsOfEquality rfl)
  | exact fleetOwnsFrame cfg (by assumption)
  | skip
  case gap =>
    expose_names
    exact gapOwnsFrame (.gap s tracked move keepsMode parent native drain) cfg
  case mode => exact attachedOwnsFrame _ _ (by assumption) cfg (by assumption)
  case drain =>
    expose_names
    exact drainOwnsFrame move (by rw [identified]; rfl)
  case ingress => cases ‹RuleRunner.Ingress› <;> exact ownsStableUnderControl rfl (sameModeRowsOfEquality rfl)
  case releaseEndInput =>
    unfold RuleRunner.NativeState.recordReleaseEnd
    split <;> exact ownsStableUnderControl rfl (sameModeRowsOfEquality rfl)
  case workerClock =>
    cases ‹NativeWorker.Step _ _ _ _ _ _ _ _ _› <;>
      simp only [RuleRunner.Rules.afterWorkerClock] <;> exact ownsStableUnderControl rfl (sameModeRowsOfEquality rfl)
  case workerDueSource =>
    cases ‹WorkerDueSource.Step _ _ _ _ _ _ _› <;> exact ownsStableUnderControl rfl (sameModeRowsOfEquality rfl)
  case dutyInput =>
    cases ‹NativeDuties.DutyIntake _ _ _ _ _ _ _ _ _ _› <;> try exact ownsStableUnderControl rfl (sameModeRowsOfEquality rfl)
    cases ‹NativeDuties.Step _ _ _ _ _ _ _ _›
    cases ‹NativeDuties.Duty› <;> exact ownsStableUnderControl rfl (sameModeRowsOfEquality rfl)
  case trainInput =>
    rcases (‹NativeFinalization.Intake _ _ _ _ _ _›).effectOrUnchanged with handled | ⟨_, rfl⟩
    · exact ownsStableUnderControl rfl (finalizationModeRows handled)
    · exact ownsStableUnderControl rfl (sameModeRowsOfEquality rfl)
  case duties =>
    cases ‹NativeDuties.Step _ _ _ _ _ _ _ _› <;> try exact ownsStableUnderControl rfl (sameModeRowsOfEquality rfl)
    case delivery => contradiction
    case check => expose_names; exact ownsStableUnderControl rfl (updateSameMode found rfl rfl rfl)
    case finalized =>
      expose_names
      have rows := finalizationModeRows recorded
      exact ownsStableUnderControl rfl rows
  case finalization => exact ownsStableUnderControl rfl (finalizationModeRows (by assumption))
  case creditWrongDelivery => simp [RuleRunner.Rules.creditsWrongDelivery] at *
  all_goals cases (‹RuleRunner.ChildFailureDrop Original _ _ _ _›).fault

private theorem ownsFrameAt (r : Runner Original) (n : Nat) {limits : Limits}
    (cfg : (r.state 0).native.limits = some limits) :
    OwnsFrame (r.state n).native.drain (r.state (n + 1)).native.drain (timed (r.state n)) (timed (r.state (n + 1))) := by
  cases tag : r.senderEvent n with
  | some action =>
    rw [((r.senderMoveAt n action).mp tag).2.1]
    exact ownsStableUnderControl rfl (sameModeRowsOfEquality rfl)
  | none =>
    have valid := r.valid n
    rw [tag] at valid
    exact nativeOwnsFrame (by simpa only [Runner.policy, ite_self] using valid.1) ((r.configurationIsImmutable n).trans cfg)

/-- If the live run still has the original mode epoch, its native decider
continues to own it. Process crashes are not ownership changes. -/
theorem stableModeEpochKeepsNativeOwnership (r : Runner Original) {limits : Limits}
    (cfg : (r.state 0).native.limits = some limits) (n : Nat) (key : EscalationKey) (initialRow : Issue)
    (owns : RuleRunner.nativeDeciderOwns (r.state n).native.drain (timed (r.state n)) key)
    (current : ∀ m ≥ n, (timed (r.state m)).current key)
    (notChanged : ∀ m ≥ n, ∀ row, (world (r.state m)).dispatch.issues key.issue = some row →
      row.modeEpoch = initialRow.modeEpoch) :
    ∀ m ≥ n, RuleRunner.nativeDeciderOwns (r.state m).native.drain (timed (r.state m)) key := by
  intro m later
  obtain ⟨d, rfl⟩ := Nat.exists_eq_add_of_le later
  clear later
  induction d with
  | zero => exact owns
  | succ d prior =>
    obtain ⟨old, found, _, stepless, phase, epoch⟩ := prior
    obtain ⟨row, after, keyed, _⟩ := current (n + d + 1) (by omega)
    have eq := (notChanged _ (by omega) row after).trans (notChanged _ (by omega) old found).symm
    obtain ⟨stepMode, samePhase, stamp⟩ := ownsFrameAt r (n + d) cfg key.issue old row found after eq stepless phase epoch
    exact ⟨row, after, keyed, stepMode, samePhase, stamp⟩

#print axioms stableModeEpochKeepsNativeOwnership

#print axioms attachedOwnsFrame

end Engine.V7.Contracts.Proofs.R9A
