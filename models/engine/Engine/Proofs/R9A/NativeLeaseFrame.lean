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
  | (expose_names; cases successor <;> exact ownsStableUnderControl rfl (sameModeRowsOfEquality rfl))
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

/-- A native decider keeps authority on a finite interval with the same run
and mode epoch. Nothing is assumed about the state after the last sample. -/
theorem boundedModeEpochKeepsNativeOwnership (r : Runner Original) {limits : Limits}
    (cfg : (r.state 0).native.limits = some limits) (n finish : Nat) (key : EscalationKey) (modeEpoch : Nat)
    (owns : RuleRunner.nativeDeciderOwns (r.state n).native.drain (timed (r.state n)) key)
    (current : ∀ m, n ≤ m → m ≤ finish → (timed (r.state m)).current key)
    (notChanged : ∀ m, n ≤ m → m ≤ finish → ∀ row, (world (r.state m)).dispatch.issues key.issue = some row →
      row.modeEpoch = modeEpoch) :
    ∀ m, n ≤ m → m ≤ finish → RuleRunner.nativeDeciderOwns (r.state m).native.drain (timed (r.state m)) key := by
  have holds (d : Nat) : n + d ≤ finish →
      RuleRunner.nativeDeciderOwns (r.state (n+d)).native.drain (timed (r.state (n+d))) key := by
    induction d with
    | zero => intro _; exact owns
    | succ d prior =>
      intro bound
      obtain ⟨old, found, _, stepless, phase, epoch⟩ := prior (by omega)
      obtain ⟨row, after, keyed, _⟩ := current (n+d+1) (by omega) bound
      have same := (notChanged (n+d+1) (by omega) bound row after).trans
        (notChanged (n+d) (by omega) (by omega) old found).symm
      obtain ⟨stepMode, samePhase, stamp⟩ := ownsFrameAt r (n+d) cfg key.issue old row found after same stepless phase epoch
      exact ⟨row, after, keyed, stepMode, samePhase, stamp⟩
  intro m later bound
  obtain ⟨d, rfl⟩ := Nat.exists_eq_add_of_le later
  exact holds d bound

#print axioms boundedModeEpochKeepsNativeOwnership

#print axioms stableModeEpochKeepsNativeOwnership

#print axioms attachedOwnsFrame

private def OpenPhaseFrame (s t : NativeDrain.State) (f g : TimedFleet.State) (i : Nat) : Prop :=
  ∀ x y, (NativeDrain.world f).dispatch.issues i = some x →
    (NativeDrain.world g).dispatch.issues i = some y →
    (y.modeEpoch = x.modeEpoch ∧ (t.ledger g i).phase = (s.ledger f i).phase ∧
      (t.ledger g i).epoch = (s.ledger f i).epoch) ∨
    ∃ old target, (s.ledger f i).phase = .active old ∧
      (t.ledger g i).phase = .draining old target ∧ (t.ledger g i).epoch = y.modeEpoch ∧
      y.modeEpoch = x.modeEpoch + 1

private theorem openPhaseHeld {s t : NativeDrain.State} {f g : TimedFleet.State} {i : Nat}
    (control : t.control i = s.control i) (rows : SameModeRows f g) : OpenPhaseFrame s t f g i := by
  intro x y found after
  obtain ⟨epoch, mode⟩ := rows i x y found after
  have matchMode : NativeDrain.issueMode y = NativeDrain.issueMode x := by simp [NativeDrain.issueMode, mode]
  have same : (t.ledger g i).toControl = (s.ledger f i).toControl := by
    rw [ledgerKnownRow t g i y after, ledgerKnownRow s f i x found, control, epoch, matchMode]
  exact Or.inl ⟨epoch, congrArg NativeDrain.Control.phase same, congrArg NativeDrain.Control.epoch same⟩

private theorem startCannotBeCovered {s : NativeDrain.State} {f : TimedFleet.State} {i id gen : Nat} {effect}
    (saved : (s.rows i).effects (.start, id) = some effect)
    (openRow : (s.rows i).dispositions (.start, id) = none) (covered : s.coveredAtSwitch f i gen) : False := by
  rcases covered.2.1 (.start, id) effect saved with ⟨d, found⟩ | ⟨j, exactAddr, _⟩
  · cases openRow.symm.trans found
  · cases congrArg Prod.fst exactAddr

private theorem foreignReflectionPhase {s : NativeDrain.State} {f : TimedFleet.State} {i j : Nat}
    {x : Issue} {mode : OpaqueModeDrain.Mode} {epoch : Nat} {next : NativeDrain.State}
    (foreign : i ≠ j) (control : next.control i = s.control i) :
    OpenPhaseFrame s next f (NativeDrain.reflect f j x mode epoch) i := by
  intro row other read updated
  have same : (NativeDrain.world (NativeDrain.reflect f j x mode epoch)).dispatch.issues i =
      (NativeDrain.world f).dispatch.issues i := by simp [NativeDrain.reflect, NativeDrain.world, put, foreign]
  have rowEq := Option.some.inj (read.symm.trans (same ▸ updated))
  subst other
  have lease : (next.ledger (NativeDrain.reflect f j x mode epoch) i).toControl = (s.ledger f i).toControl := by
    rw [ledgerKnownRow _ _ _ row updated, ledgerKnownRow _ _ _ row read, control]
  exact Or.inl ⟨rfl, congrArg NativeDrain.Control.phase lease, congrArg NativeDrain.Control.epoch lease⟩

private theorem reflectedFencePhase (s : NativeDrain.State) (f : TimedFleet.State) (i : Nat) (x : Issue)
    (old target : OpaqueModeDrain.Mode) (found : (NativeDrain.world f).dispatch.issues i = some x)
    (active : (s.ledger f i).phase = .active old) :
    OpenPhaseFrame s (s.setControl i { phase := .draining old target, epoch := x.modeEpoch + 1 })
      f (NativeDrain.reflect f i x old (x.modeEpoch + 1)) i := by
  intro row next before after
  have same := Option.some.inj (found.symm.trans before)
  subst row
  have updated : ({ x with stepless := decide (old = .a2), modeEpoch := x.modeEpoch + 1 } : Issue) = next :=
    Option.some.inj (by simpa [NativeDrain.reflect, NativeDrain.world, put] using after)
  subst next
  have coordinate := ledgerKnownRow (s.setControl i { phase := .draining old target, epoch := x.modeEpoch + 1 })
    (NativeDrain.reflect f i x old (x.modeEpoch + 1)) i _ after
  simp [NativeDrain.State.setControl, put] at coordinate
  exact Or.inr ⟨old, target, active, congrArg NativeDrain.Control.phase coordinate,
    congrArg NativeDrain.Control.epoch coordinate, rfl⟩

private theorem keyedDrainPhase {s t : NativeDrain.State} {f g p e i id effect}
    (move : NativeDrain.Step s f p e t g) (notFleet : e.cutoverIssue.isSome = true)
    (saved : (s.rows i).effects (.start, id) = some effect)
    (openRow : (s.rows i).dispositions (.start, id) = none) : OpenPhaseFrame s t f g i := by
  cases move <;> first
  | exact openPhaseHeld rfl (sameModeRowsOfEquality rfl)
  | contradiction
  | skip
  case fence =>
    expose_names
    by_cases same : i = i_1
    · subst i_1; exact reflectedFencePhase _ _ _ _ _ _ found active
    · exact foreignReflectionPhase same (by simp [NativeDrain.State.setControl, NativeDrain.State.freezeWorkers, put, same])
  case finishSwitch =>
    expose_names
    by_cases same : i = i_1
    · subst i_1; exact (startCannotBeCovered saved openRow covered).elim
    · exact foreignReflectionPhase same (by simp [NativeDrain.State.setControl, put, same,
        NativeDrain.State.handoverGrantsKeepsControl])
  case abortSwitch =>
    expose_names
    by_cases same : i = i_1
    · subst i_1; exact (startCannotBeCovered saved openRow covered).elim
    · exact foreignReflectionPhase same (by simp [NativeDrain.State.setControl, put, same,
        NativeDrain.State.handoverGrantsKeepsControl])
  case cancelWorkerReservation =>
    expose_names
    cases successor <;> exact openPhaseHeld rfl (sameModeRowsOfEquality rfl)
  all_goals
    expose_names
    intro x y before after
    have sameRow := Option.some.inj (before.symm.trans after)
    subst y
    by_cases same : i = i_1
    · subst i_1
      refine Or.inl ⟨rfl, ?_, ?_⟩
      · simp [NativeDrain.State.ledger, NativeDrain.State.setControl, put]
      · simp [NativeDrain.State.ledger, NativeDrain.State.setControl, put]
    · exact (openPhaseHeld (by simp [NativeDrain.State.setControl, put, same])
        (sameModeRowsOfEquality rfl)) x x before after

private theorem opaqueOpenPhase {s t : OpaqueModeDrain.State} {p e}
    (move : OpaqueModeDrain.Step .original s p e t)
    (noFinish : ∀ epoch target, e ≠ .finishSwitch epoch target)
    (noAbort : ∀ epoch, e ≠ .abortSwitch epoch) :
    (t.phase = s.phase ∧ t.epoch = s.epoch) ∨
      ∃ old target, s.phase = .active old ∧ t.phase = .draining old target ∧
        t.epoch = s.epoch + 1 ∧ e = .fence target := by
  cases move <;> try exact Or.inl ⟨rfl, rfl⟩
  case fence => exact Or.inr ⟨_, _, by assumption, rfl, rfl, rfl⟩
  case finishSwitch => exact (noFinish _ _ rfl).elim
  case abortSwitch => exact (noAbort _ rfl).elim

private theorem attachedOpenPhase {s : RuleRunner.State} {j i id : Nat} {l : Limits} {t : OpaqueModeDrain.State}
    {p e effect} (move : OpaqueModeDrain.Step .original s.mode p e t)
    (configured : s.native.limits = some l) (observes : RuleRunner.observeMode s.fleet j s.mode)
    (gate : Original.permitsAttachedMode s j e)
    (saved : (s.native.drain.rows i).effects (.start, id) = some effect)
    (openRow : (s.native.drain.rows i).dispositions (.start, id) = none) :
    OpenPhaseFrame s.native.drain (s.native.afterAttachedMode s.fleet j t e).drain s.fleet
      (RuleRunner.reflectMode s.fleet j t) i := by
  obtain ⟨source, known, sourceEpoch, sourceMode⟩ := observes
  let changed := { source with modeEpoch := t.epoch, stepless := RuleRunner.modeIsA2 t }
  have sourceAt : (NativeDrain.world s.fleet).dispatch.issues j = some source := known
  have rowWrite : (NativeDrain.world (RuleRunner.reflectMode s.fleet j t)).dispatch.issues =
      put (NativeDrain.world s.fleet).dispatch.issues j (some changed) := by
    change put _ _ (Option.map _ ((NativeDrain.world s.fleet).dispatch.issues j)) = _
    rw [sourceAt] <;> rfl
  have control : (s.native.afterAttachedMode s.fleet j t e).drain.control i =
      if NativeDrain.mirrorsControl e = true then put s.native.drain.control j (some ⟨t.phase, t.epoch, t.process⟩) i
      else s.native.drain.control i := by
    simp only [RuleRunner.NativeState.afterAttachedMode, configured, Option.isSome_some, ite_true, NativeDrain.State.followAttached]
    split
    · unfold NativeDrain.State.setControl
      rw [NativeDrain.State.switchAttachedGrantsKeepsControl]
    · exact congrFun (NativeDrain.State.switchAttachedGrantsKeepsControl _ _ _ _ _) i
  by_cases same : i = j
  · subst j
    have permits : s.native.drain.permitsAttached s.fleet i Original.mode e ∧
        (NativeDrain.mirrorsControl e = true → s.attachedControlAgrees i) := by
      simpa only [RuleRunner.Rules.permitsAttachedMode, configured] using gate
    have noFinish : ∀ epoch target, e ≠ .finishSwitch epoch target := by
      intro epoch target atFinish
      have pre : s.native.drain.coveredAtSwitch s.fleet i epoch ∨
          (Original.mode = .uncheckedRecoveryDrain ∧ (s.native.drain.ledger s.fleet i).process = .recovered) := by
        simpa only [atFinish, NativeDrain.State.permitsAttached] using permits.1
      exact startCannotBeCovered saved openRow (pre.resolve_right (fun h => by cases h.1))
    have noAbort : ∀ epoch, e ≠ .abortSwitch epoch := by
      intro epoch atAbort
      have covered : s.native.drain.coveredAtSwitch s.fleet i (epoch + 1) := by
        simpa only [atAbort, NativeDrain.State.permitsAttached] using permits.1
      exact startCannotBeCovered saved openRow covered
    intro row next found after
    have exactSource := Option.some.inj (sourceAt.symm.trans found)
    subst row
    have written : (NativeDrain.world (RuleRunner.reflectMode s.fleet i t)).dispatch.issues i = some changed := by
      rw [rowWrite]; simp [put]
    have exactTarget := Option.some.inj (written.symm.trans after)
    subst next
    have synced (mirrors : NativeDrain.mirrorsControl e = true) :
        ((s.native.afterAttachedMode s.fleet i t e).drain.ledger (RuleRunner.reflectMode s.fleet i t) i).toControl =
          ⟨t.phase, t.epoch, t.process⟩ := by
      rw [ledgerKnownRow _ _ _ changed written, control, ite_eq_left mirrors]
      simp [put]
    rcases opaqueOpenPhase move noFinish noAbort with ⟨samePhase, sameEpoch⟩ | ⟨old, target, oldPhase, fenced, epoch, label⟩
    · have sameRowEpoch : changed.modeEpoch = source.modeEpoch := sameEpoch.trans sourceEpoch.symm
      by_cases mirrors : NativeDrain.mirrorsControl e = true
      · obtain ⟨prevPhase, prevEpoch, _⟩ := permits.2 mirrors
        have now := synced mirrors
        exact Or.inl ⟨sameRowEpoch, (congrArg NativeDrain.Control.phase now).trans (samePhase.trans prevPhase.symm),
          (congrArg NativeDrain.Control.epoch now).trans (sameEpoch.trans prevEpoch.symm)⟩
      · have sameMode : changed.stepless = source.stepless := by
          simpa only [changed, RuleRunner.modeIsA2, samePhase] using sourceMode.symm
        have mode : NativeDrain.issueMode changed = NativeDrain.issueMode source := by simp [NativeDrain.issueMode, sameMode]
        have sameCtrl :
            ((s.native.afterAttachedMode s.fleet i t e).drain.ledger (RuleRunner.reflectMode s.fleet i t) i).toControl =
              (s.native.drain.ledger s.fleet i).toControl := by
          rw [ledgerKnownRow _ _ _ changed written, ledgerKnownRow _ _ _ source sourceAt,
            control, ite_eq_right mirrors, sameRowEpoch, mode]
        exact Or.inl ⟨sameRowEpoch, congrArg NativeDrain.Control.phase sameCtrl, congrArg NativeDrain.Control.epoch sameCtrl⟩
    · have mirrors : NativeDrain.mirrorsControl e = true := by rw [label]; rfl
      obtain ⟨prevPhase, _, _⟩ := permits.2 mirrors
      have now := synced mirrors
      exact Or.inr ⟨old, target, prevPhase.trans oldPhase, (congrArg NativeDrain.Control.phase now).trans fenced,
        congrArg NativeDrain.Control.epoch now, epoch.trans (congrArg (· + 1) sourceEpoch.symm)⟩
  · intro row next read after
    have retained : (NativeDrain.world (RuleRunner.reflectMode s.fleet j t)).dispatch.issues i =
        (NativeDrain.world s.fleet).dispatch.issues i := by rw [rowWrite]; simp [put, same]
    have rowEq := Option.some.inj (read.symm.trans (retained ▸ after))
    subst next
    have sameCtrl :
        ((s.native.afterAttachedMode s.fleet j t e).drain.ledger (RuleRunner.reflectMode s.fleet j t) i).toControl =
          (s.native.drain.ledger s.fleet i).toControl := by
      rw [ledgerKnownRow _ _ _ row after, ledgerKnownRow _ _ _ row read, control]
      split <;> simp [put, same]
    exact Or.inl ⟨rfl, congrArg NativeDrain.Control.phase sameCtrl, congrArg NativeDrain.Control.epoch sameCtrl⟩

private theorem phaseOnFleet {s : RuleRunner.State} {f : TimedFleet.State} {e i limits}
    (cfg : s.native.limits = some limits) (allowed : Original.permitsDrainFleet s e f) :
    OpenPhaseFrame s.native.drain (s.native.captureFleet s.fleet e f).drain s.fleet f i := by
  have permits : s.native.drain.permitsFleet s.fleet e f .original := by
    simpa only [RuleRunner.Rules.permitsDrainFleet, cfg] using allowed
  exact openPhaseHeld (by simp [RuleRunner.NativeState.captureFleet, cfg] <;> rfl) (permitsModeRows permits)

private theorem phaseOnGap {s t : RuleRunner.State} {p e i limits}
    (step : RuleRunner.Step Original s p (.gap e) t) (cfg : s.native.limits = some limits) :
    OpenPhaseFrame s.native.drain t.native.drain s.fleet t.fleet i := by
  cases step
  case gap =>
    cases ‹GapControls.Step _ _ _ _ _›
    case native =>
      expose_names
      have gate : Original.permitsDrainFleet s e ((cursor.withFleet s.fleet).afterFleet p t).fleet := by
        simpa only [RuleRunner.Rules.permitsDrainGap, cfg] using drain
      simpa only [RuleRunner.NativeState.captureGap, cfg] using (phaseOnFleet (i := i) cfg gate)
    case disconnect => exact openPhaseHeld (by simp [RuleRunner.NativeState.captureGap, cfg] <;> rfl) (sameModeRowsOfEquality rfl)
    case receive => exact openPhaseHeld (by simp [RuleRunner.NativeState.captureGap, cfg] <;> rfl) (sameModeRowsOfEquality rfl)
    case reconnect => exact openPhaseHeld (by simp [RuleRunner.NativeState.captureGap, cfg] <;> rfl) (sameModeRowsOfEquality rfl)
    case skipSnapshot => contradiction
    case retire =>
      expose_names
      exact openPhaseHeld (by simp [RuleRunner.NativeState.captureGap, cfg] <;> rfl)
        (sameModeRowsOfEquality (writesOnlyOwnedFacts actual (.core .issue) (by decide)))
  case gapDropChildFailureDuty => cases (‹RuleRunner.ChildFailureDrop Original _ _ _ _›).fault

private theorem nativeOpenPhase {s t : RuleRunner.State} {p e i id limits effect}
    (step : RuleRunner.Step Original s p e t) (cfg : s.native.limits = some limits)
    (saved : (s.native.drain.rows i).effects (.start, id) = some effect)
    (openRow : (s.native.drain.rows i).dispositions (.start, id) = none) :
    OpenPhaseFrame s.native.drain t.native.drain s.fleet t.fleet i := by
  cases step <;> first
  | exact openPhaseHeld rfl (sameModeRowsOfEquality rfl)
  | exact phaseOnFleet cfg (by assumption)
  | skip
  case gap =>
    expose_names
    exact phaseOnGap (.gap s tracked move keepsMode parent native drain) cfg
  case mode => exact attachedOpenPhase (by assumption) cfg (by assumption) (by assumption) saved openRow
  case drain =>
    expose_names
    exact keyedDrainPhase move (by rw [identified]; rfl) saved openRow
  case ingress => cases ‹RuleRunner.Ingress› <;> exact openPhaseHeld rfl (sameModeRowsOfEquality rfl)
  case releaseEndInput =>
    unfold RuleRunner.NativeState.recordReleaseEnd
    split <;> exact openPhaseHeld rfl (sameModeRowsOfEquality rfl)
  case workerClock =>
    cases ‹NativeWorker.Step _ _ _ _ _ _ _ _ _› <;>
      simp only [RuleRunner.Rules.afterWorkerClock] <;> exact openPhaseHeld rfl (sameModeRowsOfEquality rfl)
  case workerDueSource =>
    cases ‹WorkerDueSource.Step _ _ _ _ _ _ _› <;> exact openPhaseHeld rfl (sameModeRowsOfEquality rfl)
  case dutyInput =>
    cases ‹NativeDuties.DutyIntake _ _ _ _ _ _ _ _ _ _› <;> try exact openPhaseHeld rfl (sameModeRowsOfEquality rfl)
    cases ‹NativeDuties.Step _ _ _ _ _ _ _ _›
    cases ‹NativeDuties.Duty› <;> exact openPhaseHeld rfl (sameModeRowsOfEquality rfl)
  case trainInput =>
    rcases (‹NativeFinalization.Intake _ _ _ _ _ _›).effectOrUnchanged with handled | ⟨_, rfl⟩
    · exact openPhaseHeld rfl (finalizationModeRows handled)
    · exact openPhaseHeld rfl (sameModeRowsOfEquality rfl)
  case duties =>
    cases ‹NativeDuties.Step _ _ _ _ _ _ _ _› <;> try exact openPhaseHeld rfl (sameModeRowsOfEquality rfl)
    case delivery => contradiction
    case check => expose_names; exact openPhaseHeld rfl (updateSameMode found rfl rfl rfl)
    case finalized =>
      expose_names
      have rows := finalizationModeRows recorded
      exact openPhaseHeld rfl rows
  case finalization => exact openPhaseHeld rfl (finalizationModeRows (by assumption))
  case creditWrongDelivery => simp [RuleRunner.Rules.creditsWrongDelivery] at *
  all_goals cases (‹RuleRunner.ChildFailureDrop Original _ _ _ _›).fault

/-- An unresolved start stamp keeps the old mode active or enters its
first fence. The switch and abort paths cannot leap over the open row. -/
theorem openStartKeepsPhaseOrFences (r : Runner Original) (n i id : Nat) {limits : Limits} {effect : OpaqueModeDrain.Effect}
    (cfg : (r.state 0).native.limits = some limits)
    (saved : ((r.state n).native.drain.rows i).effects (.start, id) = some effect)
    (openRow : ((r.state n).native.drain.rows i).dispositions (.start, id) = none)
    (x y : Issue) (found : (world (r.state n)).dispatch.issues i = some x)
    (after : (world (r.state (n+1))).dispatch.issues i = some y) :
    let before := (r.state n).native.drain.ledger (timed (r.state n)) i
    let next := (r.state (n+1)).native.drain.ledger (timed (r.state (n+1))) i
    (y.modeEpoch = x.modeEpoch ∧ next.phase = before.phase ∧ next.epoch = before.epoch) ∨
      ∃ old target, before.phase = .active old ∧ next.phase = .draining old target ∧
        next.epoch = y.modeEpoch ∧ y.modeEpoch = x.modeEpoch + 1 := by
  have frame : OpenPhaseFrame (r.state n).native.drain (r.state (n+1)).native.drain
      (timed (r.state n)) (timed (r.state (n+1))) i := by
    cases tag : r.senderEvent n with
    | some action =>
      rw [((r.senderMoveAt n action).mp tag).2.1]
      exact openPhaseHeld rfl (sameModeRowsOfEquality rfl)
    | none =>
      have valid := r.valid n
      rw [tag] at valid
      exact nativeOpenPhase (by simpa only [Runner.policy, ite_self] using valid.1)
        ((r.configurationIsImmutable n).trans cfg) saved openRow
  exact frame x y found after

#print axioms openStartKeepsPhaseOrFences

end Engine.V7.Contracts.Proofs.R9A
