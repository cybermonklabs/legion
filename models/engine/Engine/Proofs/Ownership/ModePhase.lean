import Engine.Proofs.Ownership.Mode
import Engine.Proofs.Ownership.GrantHandover
import Engine.Proofs.Ownership.ControlHistory

namespace Engine.V7.Contracts.Ownership

open Engine.V6 TimedFleet

private def Stamps (f t : TimedFleet.State) (i : IssueId) : Prop :=
  ∀ x y, (NativeDrain.world f).dispatch.issues i = some x →
    (NativeDrain.world t).dispatch.issues i = some y → x.modeEpoch = y.modeEpoch ∧ x.stepless = y.stepless

private theorem unchangedStamp {f t : TimedFleet.State} {i : IssueId}
    (same : (NativeDrain.world t).dispatch.issues i = (NativeDrain.world f).dispatch.issues i) : Stamps f t i := by
  intro x y before after
  rw [same] at after
  cases Option.some.inj (before.symm.trans after)
  exact ⟨rfl, rfl⟩

private theorem putStamp {f t : TimedFleet.State} {i owner : IssueId} {x y : Issue}
    (known : (NativeDrain.world f).dispatch.issues owner = some x)
    (written : (NativeDrain.world t).dispatch.issues = put (NativeDrain.world f).dispatch.issues owner (some y))
    (stable : x.modeEpoch = y.modeEpoch ∧ x.stepless = y.stepless) : Stamps f t i := by
  intro prev next before after
  rw [written] at after
  by_cases atOwner : i = owner
  · subst i
    rw [put, ite_eq_left (rfl : owner = owner)] at after
    have isPrev := Option.some.inj (before.symm.trans known)
    have isNext := Option.some.inj after
    subst prev; subst next
    exact stable
  · rw [put, ite_eq_right atOwner] at after
    cases Option.some.inj (before.symm.trans after)
    exact ⟨rfl, rfl⟩

private theorem captureKeepsStamp {rules : Rules} {s : RuleRunner.State} {t : TimedFleet.State}
    {e limits} (configured : s.native.limits = some limits) (drain : rules.permitsDrainFleet s e t)
    (i : IssueId) : Stamps s.fleet t i := by
  have gate : s.native.drain.permitsFleet s.fleet e t rules.mode := by
    simpa only [RuleRunner.Rules.permitsDrainFleet, configured] using drain
  intro x y before after
  obtain ⟨new, stored, epoch, mode⟩ := gate.1 i x before
  have same := Option.some.inj (stored.symm.trans after)
  subst y
  exact ⟨epoch.symm, mode.symm⟩

private theorem trainKeepsStamp {s t : NativeFinalization.State} {f next p e selfPass}
    (move : NativeFinalization.StepWith selfPass s f p e t next) (i : IssueId) : Stamps f next i := by
  cases move <;> try exact unchangedStamp rfl
  case select => expose_names; exact putStamp found rfl ⟨rfl, rfl⟩
  case approve => expose_names; exact putStamp found rfl ⟨rfl, rfl⟩
  case observeOpen =>
    unfold NativeFinalization.observeOpenFleet
    split
    · expose_names; exact putStamp found rfl ⟨rfl, rfl⟩
    · exact unchangedStamp rfl
  case record =>
    unfold NativeFinalization.recordFleet
    split
    · expose_names; exact putStamp found rfl ⟨rfl, rfl⟩
    · exact unchangedStamp rfl

private def LocalPhaseMove (s t : RuleRunner.State) (e : RuleRunner.Event) (i : IssueId) : Prop :=
  (Stamps s.fleet t.fleet i ∧ ¬ (s.modeIssue = some i ∧ ∃ epoch target, e = .mode (.finishSwitch epoch target))) ∨
  (∃ old target,
    (e = .drain (.fence i target) ∨ (s.modeIssue = some i ∧ e = .mode (.fence target))) ∧
    (t.native.drain.ledger t.fleet i).phase = .draining old target ∧
    ∃ row, (world t).dispatch.issues i = some row ∧
      row.modeEpoch = (t.native.drain.ledger t.fleet i).epoch) ∨
  ∃ generation, Concludes s e i generation

private theorem noPhaseMove {s t : RuleRunner.State} {e : RuleRunner.Event} {i : IssueId}
    (frame : Stamps s.fleet t.fleet i) (plain : ∀ event, e ≠ .mode event) : LocalPhaseMove s t e i := by
  refine Or.inl ⟨frame, ?_⟩
  rintro ⟨_, epoch, target, impossible⟩
  exact plain _ impossible

private def NativeExit (e : NativeDrain.Event) (i : IssueId) : Prop :=
  (∃ epoch target, e = .finishSwitch i epoch target) ∨ (∃ epoch, e = .abortSwitch i epoch)

private def NativePhase (t : NativeDrain.State) (f g : TimedFleet.State) (e : NativeDrain.Event) (j : IssueId) : Prop :=
  Stamps f g j ∨
    (∃ old target, e = .fence j target ∧ (t.ledger g j).phase = .draining old target ∧
      ∃ row, (NativeDrain.world g).dispatch.issues j = some row ∧ row.modeEpoch = (t.ledger g j).epoch) ∨ NativeExit e j

private theorem fencePhase (s : NativeDrain.State) (f : TimedFleet.State) (i j : IssueId)
    (x : Issue) (old target : OpaqueModeDrain.Mode) :
    NativePhase (s.setControl i { phase := .draining old target, epoch := x.modeEpoch + 1 })
      f (NativeDrain.reflect f i x old (x.modeEpoch + 1)) (.fence i target) j := by
  by_cases same : j = i
  · subst j
    refine Or.inr (Or.inl ⟨old, target, rfl, ?_,
      { x with stepless := decide (old = .a2), modeEpoch := x.modeEpoch + 1 }, ?_, ?_⟩)
    · simp [NativeDrain.State.ledger, NativeDrain.State.setControl, put]
    · simp [NativeDrain.reflect, NativeDrain.world, put]
    · simp [NativeDrain.State.ledger, NativeDrain.State.setControl, put]
  · exact Or.inl (unchangedStamp (by simp [NativeDrain.reflect, NativeDrain.world, put, same]))

private theorem exitPhase {t : NativeDrain.State} {e : NativeDrain.Event} (f : TimedFleet.State) (i j : IssueId)
    (x : Issue) (target : OpaqueModeDrain.Mode) (epoch : Nat) (ended : NativeExit e i) :
    NativePhase t f (NativeDrain.reflect f i x target epoch) e j := by
  by_cases same : j = i
  · subst j
    exact Or.inr (Or.inr ended)
  · exact Or.inl (unchangedStamp (by simp [NativeDrain.reflect, NativeDrain.world, put, same]))

private theorem nativeLedgerPhase {s t : NativeDrain.State} {f g p e i}
    (move : NativeDrain.Step s f p e t g) (addressed : e.cutoverIssue = some i) (j : IssueId) :
    NativePhase t f g e j := by
  cases move <;> try exact Or.inl (unchangedStamp rfl)
  case fleet => cases addressed
  case fence => exact fencePhase _ _ _ _ _ _ _
  case finishSwitch => exact exitPhase _ _ _ _ _ _ (Or.inl ⟨_, _, rfl⟩)
  case abortSwitch => exact exitPhase _ _ _ _ _ _ (Or.inr ⟨_, rfl⟩)
  case cancelWorkerReservation =>
    expose_names
    cases successor <;> exact Or.inl (unchangedStamp rfl)

private theorem attachedFenceRow {s : RuleRunner.State} {i : IssueId} {next : OpaqueModeDrain.State}
    (observes : RuleRunner.observeMode s.fleet i s.mode) (configured : s.native.limits = some limits)
    (target : OpaqueModeDrain.Mode) :
    ∃ row, (NativeDrain.world (RuleRunner.reflectMode s.fleet i next)).dispatch.issues i = some row ∧
      row.modeEpoch = ((s.native.afterAttachedMode s.fleet i next (.fence target)).drain.ledger
        (RuleRunner.reflectMode s.fleet i next) i).epoch := by
  obtain ⟨x, found, _, _⟩ := observes
  refine ⟨{ x with modeEpoch := next.epoch, stepless := RuleRunner.modeIsA2 next }, ?_, ?_⟩
  · change put (world s).dispatch.issues i ((world s).dispatch.issues i |>.map _) i = _
    simp [found, put]
  · simp [RuleRunner.NativeState.afterAttachedMode, NativeDrain.State.followAttached, NativeDrain.mirrorsControl,
      NativeDrain.State.ledger, NativeDrain.State.setControl, configured, put]

private def AttachedPhaseInput (s t : OpaqueModeDrain.State) (event : OpaqueModeDrain.Event) : Prop :=
  (s.phase = t.phase ∧ s.epoch = t.epoch ∧ ∀ epoch target, event ≠ .finishSwitch epoch target) ∨
  (∃ old target, event = .fence target ∧ t.phase = .draining old target) ∨
  ((∃ epoch target, event = .finishSwitch epoch target) ∨ (∃ epoch, event = .abortSwitch epoch))

private theorem attachedPhaseInput {s t : OpaqueModeDrain.State} {e p}
    (step : OpaqueModeDrain.Step .original s p e t) : AttachedPhaseInput s t e := by
  cases step <;> first
  | exact Or.inl ⟨rfl, rfl, fun _ _ bad => by cases bad⟩
  | exact Or.inr (Or.inl ⟨_, _, rfl, rfl⟩)
  | exact Or.inr (Or.inr (Or.inl ⟨_, _, rfl⟩))
  | exact Or.inr (Or.inr (Or.inr ⟨_, rfl⟩))

private theorem reflectSameStamp {f : TimedFleet.State} {i : Nat} {before after : OpaqueModeDrain.State}
    (old : RuleRunner.observeMode f i before) (phase : before.phase = after.phase)
    (epoch : before.epoch = after.epoch) : Stamps f (RuleRunner.reflectMode f i after) i := by
  obtain ⟨x, known, stamp, mode⟩ := old
  have reflect :
      (NativeDrain.world (RuleRunner.reflectMode f i after)).dispatch.issues =
        put (NativeDrain.world f).dispatch.issues i
          (some { x with modeEpoch := after.epoch, stepless := RuleRunner.modeIsA2 after }) := by
    change put (NativeDrain.world f).dispatch.issues i ((NativeDrain.world f).dispatch.issues i |>.map _) = _
    change (NativeDrain.world f).dispatch.issues i = some x at known
    rw [known]
    rfl
  exact putStamp known reflect ⟨stamp.trans epoch,
    mode.trans (by unfold RuleRunner.modeIsA2; rw [phase])⟩

private theorem attachedOther {s : RuleRunner.State} {j owner : IssueId} (next : OpaqueModeDrain.State)
    (different : j ≠ owner) : Stamps s.fleet (RuleRunner.reflectMode s.fleet owner next) j := by
  apply unchangedStamp
  change put (NativeDrain.world s.fleet).dispatch.issues owner ((NativeDrain.world s.fleet).dispatch.issues owner |>.map _) j = _
  exact ite_eq_right different

private theorem localPhaseMove {s t : RuleRunner.State} {p e limits}
    (step : RuleRunner.Step Original s p e t) (configured : s.native.limits = some limits)
    (i : IssueId) : LocalPhaseMove s t e i := by
  cases step <;> try exact noPhaseMove (unchangedStamp rfl) (by intro _ bad; cases bad)
  case fleet =>
    exact noPhaseMove (captureKeepsStamp configured (by assumption) i) (by intro _ bad; cases bad)
  case admission =>
    exact noPhaseMove (captureKeepsStamp configured (by assumption) i) (by intro _ bad; cases bad)
  case parent =>
    exact noPhaseMove (captureKeepsStamp configured (by assumption) i) (by intro _ bad; cases bad)
  case eligibility =>
    exact noPhaseMove (captureKeepsStamp configured (by assumption) i) (by intro _ bad; cases bad)
  case acceptReady =>
    exact noPhaseMove (captureKeepsStamp configured (by assumption) i) (by intro _ bad; cases bad)
  case gap =>
    apply noPhaseMove _ (by intro _ bad; cases bad)
    have permitted := ‹RuleRunner.Rules.permitsDrainGap _ _ _ _›
    cases ‹GapControls.Step _ _ _ _ _› <;> try exact unchangedStamp rfl
    case native =>
      exact captureKeepsStamp configured
        (by simpa only [RuleRunner.Rules.permitsDrainGap, configured] using permitted) i
    case retire =>
      exact unchangedStamp (congrFun (TimedFleet.writesOnlyOwnedFacts (by assumption)
        (.core .issue) (by decide : Part.daemon ≠ .dispatch)) i)
  case mode =>
    expose_names
    by_cases belongs : i = issue
    · subst i
      rcases attachedPhaseInput move with ⟨phase, epoch, stable⟩ | ⟨old, target, rfl, enters⟩ | exits
      · refine Or.inl ⟨reflectSameStamp observes phase epoch, ?_⟩
        rintro ⟨_, epoch, target, falseFinish⟩
        exact stable epoch target (RuleRunner.Event.mode.inj falseFinish)
      · refine Or.inr (Or.inl ⟨old, target, Or.inr ⟨bound, rfl⟩, ?_, attachedFenceRow observes configured target⟩)
        simp [RuleRunner.NativeState.afterAttachedMode, NativeDrain.State.followAttached, NativeDrain.mirrorsControl,
          NativeDrain.State.ledger, NativeDrain.State.setControl, configured, put, enters]
      · rcases exits with ⟨epoch, target, rfl⟩ | ⟨epoch, rfl⟩
        · exact Or.inr (Or.inr ⟨epoch, Or.inr (Or.inr ⟨bound, Or.inl ⟨_, _, rfl, rfl⟩⟩)⟩)
        · exact Or.inr (Or.inr ⟨epoch+1, Or.inr (Or.inr ⟨bound, Or.inr ⟨_, rfl, rfl⟩⟩)⟩)
    · refine Or.inl ⟨attachedOther (s := s) _ belongs, ?_⟩
      rintro ⟨other, _, _, _⟩
      exact belongs (Option.some.inj (other.symm.trans bound))
  case recoverReady =>
    exact noPhaseMove (captureKeepsStamp configured (by assumption) i) (by intro _ bad; cases bad)
  case workerClock =>
    cases ‹NativeWorker.Step _ _ _ _ _ _ _ _ _› <;>
      exact noPhaseMove (unchangedStamp rfl) (by intro _ bad; cases bad)
  case workerDueSource =>
    cases ‹WorkerDueSource.Step _ _ _ _ _ _ _› <;>
      exact noPhaseMove (unchangedStamp rfl) (by intro _ bad; cases bad)
  case drain =>
    have data := nativeLedgerPhase (‹NativeDrain.Step _ _ _ _ _ _›) (by assumption) i
    rcases data with stable | draining | finished
    · exact noPhaseMove stable (by intro _ bad; cases bad)
    · obtain ⟨old, target, label, phase, row⟩ := draining
      exact Or.inr (Or.inl ⟨old, target, Or.inl (congrArg RuleRunner.Event.drain label), phase, row⟩)
    · rcases finished with ⟨epoch, target, label⟩ | ⟨epoch, label⟩
      · exact Or.inr (Or.inr ⟨epoch, Or.inl ⟨_, _, congrArg RuleRunner.Event.drain label, rfl⟩⟩)
      · exact Or.inr (Or.inr ⟨epoch+1, Or.inr (Or.inl ⟨_, congrArg RuleRunner.Event.drain label, rfl⟩)⟩)
  case dutyInput =>
    apply noPhaseMove _ (by intro _ bad; cases bad)
    cases ‹NativeDuties.DutyIntake _ _ _ _ _ _ _ _ _ _› <;> try exact unchangedStamp rfl
    case deliver delivery =>
      obtain ⟨_, _, _, _, _, _, _, _, frame, _⟩ := delivery.deliveryExactly
      have worlds := (congrArg NativeDuties.world frame).trans (NativeDuties.deliver_current _ _ _)
      exact unchangedStamp (congrArg (fun w : World => w.dispatch.issues i) worlds)
  case trainInput =>
    apply noPhaseMove _ (by intro _ bad; cases bad)
    rcases (‹NativeFinalization.Intake _ _ _ _ _ _›).effectOrUnchanged with actual | ⟨_, frame⟩
    · exact trainKeepsStamp actual i
    · exact unchangedStamp (congrArg (fun f : TimedFleet.State => (NativeDrain.world f).dispatch.issues i) frame)
  case duties =>
    apply noPhaseMove _ (by intro _ bad; cases bad)
    cases ‹NativeDuties.Step _ _ _ _ _ _ _ _› <;> try exact unchangedStamp rfl
    case delivery => cases ‹False›
    case check => expose_names; exact putStamp (x := x) found rfl ⟨rfl, rfl⟩
    case finalized => expose_names; exact trainKeepsStamp recorded i
  case finalization =>
    exact noPhaseMove (trainKeepsStamp (by assumption) i) (by intro _ bad; cases bad)
  case creditWrongDelivery => expose_names; simp [RuleRunner.Rules.creditsWrongDelivery] at fault

theorem runPhaseMove (r : Runner Original) (n i : Nat)
    (configured : (r.state n).native.limits = some limits) :
    LocalPhaseMove (r.state n) (r.state (n+1)) (r.event n) i := by
  cases tag : r.senderEvent n with
  | some act =>
    obtain ⟨label, pure, _⟩ := (r.senderMoveAt n act).mp tag
    rw [pure, label]
    exact noPhaseMove (unchangedStamp rfl) (by intro _ bad; cases bad)
  | none =>
    have exactMove := r.valid n
    rw [tag] at exactMove
    have actual : RuleRunner.Step Original (r.state n) (r.owner n) (r.event n) (r.state (n+1)) :=
      by simpa only [Runner.policy, ite_self] using exactMove.1
    exact localPhaseMove actual configured i

theorem activeStampStepWithoutConclusion (r : Runner Original) (n i : Nat) (x y : Issue)
    (configured : (r.state n).native.limits = some limits)
    (before : (world (r.state n)).dispatch.issues i = some x)
    (after : (world (r.state (n+1))).dispatch.issues i = some y)
    (active : ((r.state (n+1)).native.drain.ledger (timed (r.state (n+1))) i).phase = .active mode)
    (notConcluded : ∀ generation, ¬ Concludes (r.state n) (r.event n) i generation) :
    x.modeEpoch = y.modeEpoch ∧ x.stepless = y.stepless := by
  rcases runPhaseMove r n i configured with stable | ⟨old, target, _, draining, _⟩ | ⟨generation, ended⟩
  · exact stable.1 x y before after
  · rw [active] at draining
    cases draining
  · exact (notConcluded generation ended).elim

#print axioms activeStampStepWithoutConclusion

theorem noControlStampStep (r : Runner Original) (n i : Nat) (x y : Issue)
    (configured : (r.state n).native.limits = some limits)
    (uncontrolled : (r.state (n+1)).native.drain.control i = none)
    (before : (world (r.state n)).dispatch.issues i = some x)
    (after : (world (r.state (n+1))).dispatch.issues i = some y) :
    x.modeEpoch = y.modeEpoch := by
  rcases runPhaseMove r n i configured with stable | ⟨old, target, _, draining, _⟩ | ⟨generation, ended⟩
  · exact (stable.1 x y before after).1
  · exact (noControlNoDraining (r.state (n+1)) i uncontrolled old target draining).elim
  · have written := conclusionStoresControl r n i generation configured ended
    simp [uncontrolled] at written

#print axioms noControlStampStep

theorem cutoverCoverage (r : Runner Original) (input : InputTrace) (n i : Nat) (x y : Issue)
    (boot : Boots r)
    (configured : (r.state n).native.limits = some limits)
    (before : (world (r.state n)).dispatch.issues i = some x)
    (after : (world (r.state (n+1))).dispatch.issues i = some y)
    (changed : x.modeEpoch ≠ y.modeEpoch ∨ x.stepless ≠ y.stepless ∨
      ((r.state n).modeIssue = some i ∧ ∃ epoch target, r.event n = .mode (.finishSwitch epoch target)))
    (outOfDrain : ∀ old target, ((project r input).modeLedger (n+1) i).phase ≠ .draining old target) :
    ∀ addr effect, ((project r input).modeLedger n i).effects addr = some effect →
      (∃ d, ((project r input).modeLedger n i).nativeDispositions addr = some d ∧
        ((project r input).modeLedger (n+1) i).nativeDispositions addr = some d) ∨
      ∃ old new, addr = (.admissionGrant old, effect.id) ∧ GrantHandoverAt r n i effect.id old new := by
  have track := runPhaseMove r n i configured
  have remains : (r.state (n+1)).native.limits = some limits := by
    rw [r.configurationIsImmutable, ← r.configurationIsImmutable n]
    exact configured
  rcases track with ⟨unchanged, noFinish⟩ | ⟨old, target, _, draining, _⟩ | ⟨generation, ended⟩
  · obtain ⟨sameEpoch, sameMode⟩ := unchanged x y before after
    rcases changed with bad | bad | forced
    · exact (bad sameEpoch).elim
    · exact (bad sameMode).elim
    · exact (noFinish forced).elim
  · exact (outOfDrain old target (by simpa [project, ProjectedModeLedger, remains] using draining)).elim
  · exact coveredDispositionAtConclusion r input boot n i generation configured ended

#print axioms runPhaseMove
#print axioms cutoverCoverage

end Engine.V7.Contracts.Ownership
