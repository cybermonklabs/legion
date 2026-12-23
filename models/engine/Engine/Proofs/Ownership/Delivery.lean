import Engine.Proofs.Ownership.Train

namespace Engine.V7.Contracts.Ownership

open Engine.V6 TimedFleet

private def DeliveryFrame (before after : Table IssueId Issue) : Prop :=
  ∀ issue x y, before issue = some x → after issue = some y →
    y.closeBasis.deliveryResults = x.closeBasis.deliveryResults

private theorem deliveryRefl (rows : Table IssueId Issue) : DeliveryFrame rows rows := by
  intro i x y hx hy
  cases Option.some.inj (hx.symm.trans hy)
  rfl

private theorem updateDelivery {rows : Table IssueId Issue} {i : IssueId} {y : Issue}
    (atIssue : ∀ x, rows i = some x → y.closeBasis.deliveryResults = x.closeBasis.deliveryResults) :
    DeliveryFrame rows (put rows i (some y)) := by
  intro j before after old new
  by_cases same : j = i
  · subst j
    rw [put, ite_eq_left (rfl : i = i)] at new
    cases Option.some.inj new
    exact atIssue before old
  · exact deliveryRefl rows j before after old (by simpa only [put, ite_eq_right same] using new)

private theorem replaceDelivery {rows : Table IssueId Issue} {i : IssueId} {x y : Issue}
    (known : rows i = some x) (stable : y.closeBasis.deliveryResults = x.closeBasis.deliveryResults) :
    DeliveryFrame rows (put rows i (some y)) :=
  updateDelivery (fun _ other => by cases Option.some.inj (known.symm.trans other); exact stable)

private theorem stopFamilyDelivery {w : World} {key : EscalationKey} {root : Issue} {who : StopActor}
    (rootAt : w.dispatch.issues key.issue = some root) :
    DeliveryFrame w.dispatch.issues (w.stopFamily key root who).dispatch.issues := by
  intro i before after old new
  by_cases same : i = key.issue
  · subst i
    simp only [World.stopFamily, put] at new
    cases Option.some.inj new
    cases Option.some.inj (rootAt.symm.trans old)
    rfl
  · simp only [World.stopFamily, put, ite_eq_right same] at new
    split at new
    · rw [old, Option.map_some] at new
      split at new <;> cases Option.some.inj new <;> rfl
    · exact deliveryRefl _ i before after old new

private def BasisPermission (before after : Table IssueId Issue) (issue : IssueId) : Prop :=
  ∀ x y, before issue = some x → after issue = some y →
    y.closeBasis.deliveryResults = x.closeBasis.deliveryResults

private theorem moveDelivery {s t : World} {p e} (move : Move s p e t)
    (guard : ∀ issue, e = .basisRecorded issue → BasisPermission s.dispatch.issues t.dispatch.issues issue) :
    DeliveryFrame s.dispatch.issues t.dispatch.issues := by
  cases move <;> try exact deliveryRefl _
  case create i _ _ fresh _ => exact updateDelivery (fun x old => by rw [fresh] at old; cases old)
  case admit => expose_names; exact replaceDelivery current rfl
  case resume => expose_names; exact replaceDelivery found rfl
  case reparent => expose_names; exact replaceDelivery found rfl
  case recordBasis i x basis known _ =>
    intro j before after old new
    by_cases same : j = i
    · subst j
      exact guard i rfl before after old new
    · exact deliveryRefl _ j before after old (by simpa only [put, ite_eq_right same] using new)
  case close => expose_names; exact replaceDelivery current rfl
  case stop =>
    expose_names
    have issue := congrArg EscalationKey.issue epoch
    change key.issue = i at issue
    exact stopFamilyDelivery (by rwa [issue])
  case fenceMode => expose_names; exact replaceDelivery found rfl

private theorem parentDelivery {s t : V7.State} {p e} (move : V7.Step s p e t)
    (guard : ∀ issue, e = .engine (.basisRecorded issue) →
      BasisPermission s.world.dispatch.issues t.world.dispatch.issues issue) :
    DeliveryFrame s.world.dispatch.issues t.world.dispatch.issues := by
  have core := V7.projectsWorldStep move
  cases move <;> try exact deliveryRefl _
  case engine => exact moveDelivery core (fun i eq => guard i (congrArg V7.Action.engine eq))
  case stopForChild => exact moveDelivery core (by intro i bad; cases bad)

private theorem answerDelivery (s : Admission.State) (res : Admission.Reservation) :
    DeliveryFrame s.world.dispatch.issues (s.answer res).2.dispatch.issues := by
  unfold Admission.State.answer
  split
  · exact deliveryRefl _
  · split <;> try exact deliveryRefl _
    split <;> try exact deliveryRefl _
    rename_i _ prev prevAt _ _ _ _ _
    exact replaceDelivery (x := prev) prevAt rfl

private theorem admissionDelivery {s t : Admission.State} {p e} (move : Admission.Step s p e t)
    (ordinary : Fleet.allowAdmission e) : DeliveryFrame s.world.dispatch.issues t.world.dispatch.issues := by
  cases move <;> try exact deliveryRefl _
  case answer => exact answerDelivery _ _
  case stopWaiting => expose_names; exact stopFamilyDelivery found
  all_goals exact ordinary.elim

private theorem workDelivery {s t : WorkState} {p e} (move : WorkStep s p e t)
    (ordinary : Fleet.allowWork e) : DeliveryFrame s.engine.world.dispatch.issues t.engine.world.dispatch.issues := by
  cases move <;> try exact deliveryRefl _
  case execute =>
    expose_names
    exact moveDelivery commit (by intro i bad; cases duty <;> cases bad)
  all_goals exact ordinary.elim

private theorem terminalDelivery {s t : TerminalState} {p e} (move : TerminalStep s p e t)
    (ordinary : Fleet.allowTerminal e) : DeliveryFrame s.engine.world.dispatch.issues t.engine.world.dispatch.issues := by
  cases move <;> try exact deliveryRefl _
  case accept =>
    expose_names
    exact moveDelivery commit.worldMove (by intro i bad; cases req <;> cases bad)
  all_goals exact ordinary.elim

private theorem fleetDelivery {s t : Fleet.State} {p e} (move : Fleet.Step s p e t)
    (guard : ∀ issue, e = .engine (.engine (.basisRecorded issue)) →
      BasisPermission s.engine.world.dispatch.issues t.engine.world.dispatch.issues issue) :
    DeliveryFrame s.engine.world.dispatch.issues t.engine.world.dispatch.issues := by
  cases move <;> try exact deliveryRefl _
  · exact parentDelivery (by assumption) (fun i eq => guard i (congrArg Fleet.Action.engine eq))
  · exact admissionDelivery (by assumption) (by assumption)
  · exact workDelivery (by assumption) (by assumption)
  · exact terminalDelivery (by assumption) (by assumption)

private theorem timedDelivery {s t : TimedFleet.State} {p e} (move : TimedFleet.Step s p e t)
    (guard : ∀ issue, e = .base (.engine (.engine (.basisRecorded issue))) →
      BasisPermission (NativeDrain.world s).dispatch.issues (NativeDrain.world t).dispatch.issues issue) :
    DeliveryFrame (NativeDrain.world s).dispatch.issues (NativeDrain.world t).dispatch.issues := by
  apply fleetDelivery (TimedFleet.projectsFleet move)
  intro i equal
  cases e <;> first | exact guard i (congrArg TimedFleet.Event.base equal) | cases equal

private theorem nativeBasisGuard {s : RuleRunner.State} {t : TimedFleet.State} {rules : Rules}
    {e : TimedFleet.Event} {limits : Limits} (config : s.native.limits = some limits)
    (permits : rules.permitsNativeFleet s e t) :
    ∀ issue, e = .base (.engine (.engine (.basisRecorded issue))) →
      BasisPermission (world s).dispatch.issues (NativeDrain.world t).dispatch.issues issue := by
  rintro issue rfl
  have shape := permits
  rw [RuleRunner.Rules.permitsNativeFleet, config] at shape
  exact fun x y old new => (shape.2 x y old new).2
  all_goals intro _ impossible; cases impossible

private theorem observedDelivery {s t : TimedFleet.State} {e}
    (move : AdmissionControls.DispatchObservation s e t) :
    DeliveryFrame (NativeDrain.world s).dispatch.issues (NativeDrain.world t).dispatch.issues := by
  cases move
  · expose_names; exact replaceDelivery found rfl
  · exact deliveryRefl _

private theorem reflectedDelivery (s : TimedFleet.State) (i : IssueId) (mode : OpaqueModeDrain.State) :
    DeliveryFrame (NativeDrain.world s).dispatch.issues
      (NativeDrain.world (RuleRunner.reflectMode s i mode)).dispatch.issues := by
  intro j x y before after
  change put (NativeDrain.world s).dispatch.issues i
    (((NativeDrain.world s).dispatch.issues i).map fun row =>
      { row with modeEpoch := mode.epoch, stepless := RuleRunner.modeIsA2 mode }) j = some y at after
  by_cases same : j = i
  · subst j
    rw [put, ite_eq_left (rfl : i = i), before] at after
    cases Option.some.inj after
    rfl
  · exact deliveryRefl _ j x y before (by simpa only [put, ite_eq_right same] using after)

private def FreshProtectedTrack (s t : RuleRunner.State) : Prop :=
  ∀ i pr before after, (world s).dispatch.issues i = some before →
    (world t).dispatch.issues i = some after →
    before.closeBasis.deliveryResults pr ≠ some .mergedIntoProtectedBase →
    after.closeBasis.deliveryResults pr = some .mergedIntoProtectedBase →
    ∃ key : NativeFinalization.DeliveryKey, key.issue = i ∧ key.pr = pr ∧
      t.native.finalization.Selected key ∧ t.native.finalization.recorded key = some .landedProtected

private theorem unchangedProtected {s t : RuleRunner.State}
    (frame : DeliveryFrame (world s).dispatch.issues (world t).dispatch.issues) : FreshProtectedTrack s t := by
  intro i pr x y old new uncounted counted
  have stable := congrFun (frame i x y old new) pr
  exact (uncounted (stable.symm.trans counted)).elim

private theorem finalizationCredit {s t : RuleRunner.State} {p e f}
    (move : NativeFinalization.Step s.native.finalization s.fleet p e t.native.finalization f)
    (frame : (NativeDrain.world f).dispatch.issues = (world t).dispatch.issues) :
    FreshProtectedTrack s t := by
  intro i pr x y old new uncounted counted
  have landed : NativeFinalization.issueAt f i = some y := (congrFun frame i).trans new
  obtain ⟨key, issue, pull, selected, recorded, _⟩ :=
    move.protectedDeliverySource old landed uncounted counted
  exact ⟨key, issue, pull, selected, recorded⟩

private theorem nativeCredits {s t : RuleRunner.State} {p e limits}
    (step : RuleRunner.Step Original s p e t) (config : s.native.limits = some limits) :
    FreshProtectedTrack s t := by
  cases step <;> try exact unchangedProtected (deliveryRefl _)
  case fleet =>
    exact unchangedProtected (timedDelivery (Audit.originalStep (by assumption)) (nativeBasisGuard config (by assumption)))
  case mode => exact unchangedProtected (reflectedDelivery _ _ _)
  case admission =>
    cases ‹AdmissionControls.MoveWith _ _ _ _ _›
    · exact unchangedProtected (timedDelivery (by assumption) (nativeBasisGuard config (by assumption)))
    · exact unchangedProtected (observedDelivery (by assumption))
    all_goals contradiction
  case gap =>
    have native := ‹RuleRunner.Rules.permitsNativeGap _ _ _ _›
    cases ‹GapControls.Step _ _ _ _ _› <;> try exact unchangedProtected (deliveryRefl _)
    case native =>
      exact unchangedProtected (timedDelivery (by assumption)
        (nativeBasisGuard config (by simpa only [RuleRunner.Rules.permitsNativeGap, config] using native)))
    case retire => exact unchangedProtected (timedDelivery (by assumption) (by intro i bad; cases bad))
  case parent =>
    rcases ParentCapacityControls.originalMoves (by assumption) with actual | ⟨_, observed⟩
    · exact unchangedProtected (timedDelivery actual (nativeBasisGuard config (by assumption)))
    · exact unchangedProtected (observedDelivery observed)
  case acceptReady =>
    have native := ‹Move _ _ _ _›
    apply unchangedProtected
    have frame := moveDelivery native (by intro i bad; cases bad)
    unfold world NativeTiming.acceptReady
    split <;> exact frame
  case recoverReady =>
    have native := ‹Move _ _ _ _›
    apply unchangedProtected
    have frame := moveDelivery native (by intro i bad; cases bad)
    unfold world NativeTiming.acceptReady
    split <;> exact frame
  case drain =>
    have addressed := ‹NativeDrain.Event.cutoverIssue _ = _›
    cases ‹NativeDrain.Step _ _ _ _ _ _› <;> try exact unchangedProtected (deliveryRefl _)
    case cancelWorkerReservation =>
      expose_names
      cases successor <;> exact unchangedProtected (deliveryRefl _)
    all_goals first
      | (cases addressed <;> done)
      | (expose_names; exact unchangedProtected (replaceDelivery (x := x) found rfl))
  case dutyInput =>
    cases ‹NativeDuties.DutyIntake _ _ _ _ _ _ _ _ _ _› <;> try exact unchangedProtected (deliveryRefl _)
    case deliver delivery =>
      obtain ⟨_, _, _, _, _, _, _, _, equal, _⟩ := delivery.deliveryExactly
      apply unchangedProtected
      change DeliveryFrame (NativeDuties.world _).dispatch.issues (NativeDuties.world _).dispatch.issues
      rw [equal, NativeDuties.deliver_current]
      exact deliveryRefl _
  case trainInput =>
    rcases (‹NativeFinalization.Intake _ _ _ _ _ _›).effectOrUnchanged with effect | ⟨_, f⟩
    · exact finalizationCredit effect rfl
    · exact unchangedProtected (by
        change DeliveryFrame (NativeDrain.world s.fleet).dispatch.issues (NativeDrain.world _).dispatch.issues
        rw [f]
        exact deliveryRefl _)
  case duties =>
    cases ‹NativeDuties.Step _ _ _ _ _ _ _ _› <;> try exact unchangedProtected (deliveryRefl _)
    case delivery => cases ‹False›
    case check => expose_names; exact unchangedProtected (replaceDelivery (x := x) found rfl)
    case finalized => expose_names; exact finalizationCredit recorded rfl
  case finalization => exact finalizationCredit (by assumption) rfl
  case eligibility =>
    expose_names
    rcases applied with ⟨_, rfl⟩ | ⟨_, rfl⟩
    · exact unchangedProtected (timedDelivery (Audit.originalStep publish) (by intro i mismatch; cases mismatch))
    · exact unchangedProtected (deliveryRefl _)
  case creditWrongDelivery => expose_names; simp [RuleRunner.Rules.creditsWrongDelivery] at fault
  case workerClock =>
    cases ‹NativeWorker.Step _ _ _ _ _ _ _ _ _› <;> exact unchangedProtected (deliveryRefl _)
  case workerDueSource =>
    cases ‹WorkerDueSource.Step _ _ _ _ _ _ _› <;> exact unchangedProtected (deliveryRefl _)

theorem finalizedDelivery (r : Runner Original) (input : InputTrace) (boot : Boots r)
    (fits : FitsInputs r input) : FinalizedDelivery r (project r input) := by
  intro n i before after pr old new uncounted counted
  have config : (r.state n).native.limits = some input.limits := by
    rw [r.configurationIsImmutable]
    obtain ⟨_, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, configured⟩ := fits
    exact configured
  have track : FreshProtectedTrack (r.state n) (r.state (n+1)) := by
    cases sender : r.senderEvent n with
    | some action =>
      rw [((r.senderMoveAt n action).mp sender).2.1]
      exact unchangedProtected (deliveryRefl _)
    | none =>
      have valid := r.valid n
      rw [sender] at valid
      have actual : RuleRunner.Step Original (r.state n) (r.owner n) (r.event n) (r.state (n+1)) :=
        by simpa only [Runner.policy, ite_self] using (valid.1 : RuleRunner.Step (r.policy n) _ _ _ _)
      exact nativeCredits actual config
  obtain ⟨key, issue, pull, selected, recorded⟩ := track i pr before after old new uncounted counted
  obtain ⟨m, earlier, durable, k, prior, outcome⟩ :=
    finalizationHistory r input boot (n+1) key .landedProtected recorded
  subst i
  subst pr
  exact ⟨m, by omega, key.revision, selected, durable, k, by omega, outcome⟩

#print axioms finalizedDelivery

end Engine.V7.Contracts.Ownership
