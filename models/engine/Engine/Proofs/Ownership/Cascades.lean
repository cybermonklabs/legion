import Engine.Contracts

namespace Engine.V7.Contracts.Ownership

open Engine.V6 TimedFleet

private def Cascade (before : World) (after : World) : Prop :=
  ∀ p a stopped, before.dispatch.issues p = some a →
    after.dispatch.issues p = some stopped → stopped.stopped ≠ a.stopped →
    ∀ child row actor, child ≠ p → Descendant before.dispatch.parents child p →
      before.dispatch.issues child = some row → row.row.status ≠ .done →
      stopped.stopped = some ⟨a.key p, actor, (a.key p).epoch + 1⟩ →
      after.dispatch.issues child = some (row.withStop (row.key child) actor)

private theorem noNewStop {s t : World}
    (frame : ∀ i x y, s.dispatch.issues i = some x → t.dispatch.issues i = some y → y.stopped = x.stopped) :
    Cascade s t := by
  intro p old stopped found after changed
  exact (changed (frame p old stopped found after)).elim

private theorem unchangedIssues {s t : World} (frame : t.dispatch.issues = s.dispatch.issues) : Cascade s t := by
  apply noNewStop
  intro i x y prev now
  rw [frame] at now
  cases Option.some.inj (prev.symm.trans now)
  rfl

private theorem unrelatedUpdate {s t : World} {i : IssueId} {x y : Issue}
    (known : s.dispatch.issues i = some x)
    (updated : t.dispatch.issues = put s.dispatch.issues i (some y)) (stable : y.stopped = x.stopped) : Cascade s t := by
  apply noNewStop
  intro j before after old next
  rw [updated] at next
  by_cases same : j = i
  · subst j
    rw [put, ite_eq_left (rfl : i = i)] at next
    cases Option.some.inj (old.symm.trans known)
    cases Option.some.inj next
    exact stable
  · rw [put, ite_eq_right same] at next
    cases Option.some.inj (old.symm.trans next)
    rfl

private theorem stopCascade {s : World} {key : EscalationKey} {root : Issue} {who : StopActor}
    (rootAt : s.dispatch.issues key.issue = some root) (rootKey : key = root.key key.issue) :
    Cascade s (s.stopFamily key root who) := by
  intro p prior stopped priorAt stoppedAt changed child row actor different descendant childAt openChild receipt
  have covered : p = key.issue ∨ Descendant s.dispatch.parents p key.issue := by
    by_cases rootEq : p = key.issue
    · exact Or.inl rootEq
    · by_cases included : s.stopDescendant key.issue p = true
      · exact Or.inr ((s.stopDescendant_exact key.issue p).mp included)
      · have same : some prior = some stopped := by
          simpa [World.stopFamily, put, rootEq, included, priorAt] using stoppedAt
        exact (changed (congrArg Issue.stopped (Option.some.inj same).symm)).elim
  have sameActor : who = actor := by
    rcases covered with rootEq | below
    · subst p
      have exactOld := Option.some.inj (rootAt.symm.trans priorAt)
      subst prior
      have exactNew : (root.withStop key who) = stopped := Option.some.inj (by
        simpa [World.stopFamily, put] using stoppedAt)
      rw [← exactNew] at receipt
      exact congrArg StopReceipt.actor (Option.some.inj receipt)
    · by_cases rootEq : p = key.issue
      · subst p
        have exactOld := Option.some.inj (rootAt.symm.trans priorAt)
        subst prior
        have exactNew : (root.withStop key who) = stopped := Option.some.inj (by
          simpa [World.stopFamily, put] using stoppedAt)
        rw [← exactNew] at receipt
        exact congrArg StopReceipt.actor (Option.some.inj receipt)
      · by_cases closed : prior.row.status = .done
        · have included := (s.stopDescendant_exact key.issue p).mpr below
          have exactNew : prior = stopped := Option.some.inj (by
            simpa [World.stopFamily, put, rootEq, included, priorAt, closed] using stoppedAt)
          exact (changed (congrArg Issue.stopped exactNew.symm)).elim
        · have exactNew := Option.some.inj ((s.stopFamilyCommitsDescendant key root prior who p rootEq below
            priorAt closed).symm.trans stoppedAt)
          rw [← exactNew] at receipt
          exact congrArg StopReceipt.actor (Option.some.inj receipt)
  subst actor
  by_cases childIsRoot : child = key.issue
  · subst child
    have exactRow := Option.some.inj (rootAt.symm.trans childAt)
    subst row
    rw [← rootKey]
    simp [World.stopFamily, put]
  · have chain : Descendant s.dispatch.parents child key.issue := covered.elim
      (fun same => same ▸ descendant) (Descendant.trans descendant)
    exact s.stopFamilyCommitsDescendant key root row who child childIsRoot chain childAt openChild

private theorem worldCascade {s t : World} {p e} (step : Move s p e t) : Cascade s t := by
  cases step <;> try exact unchangedIssues rfl
  case create i _ _ fresh _ =>
    apply noNewStop
    intro j x y old new
    by_cases same : j = i
    · subst j
      rw [fresh] at old
      cases old
    · have sameRow := Option.some.inj (old.symm.trans
        (by simpa only [Dispatch.createIssue, put, ite_eq_right same] using new))
      exact congrArg Issue.stopped sameRow.symm
  case admit => expose_names; exact unrelatedUpdate current rfl rfl
  case resume => expose_names; exact unrelatedUpdate found rfl rfl
  case reparent => expose_names; exact unrelatedUpdate found rfl rfl
  case recordBasis => expose_names; exact unrelatedUpdate existing rfl rfl
  case close => expose_names; exact unrelatedUpdate current rfl rfl
  case stop =>
    expose_names
    have exactIssue := congrArg EscalationKey.issue epoch
    change key.issue = i at exactIssue
    exact stopCascade (by rwa [exactIssue]) (by rwa [exactIssue])
  case fenceMode => expose_names; exact unrelatedUpdate found rfl rfl

private theorem admissionAnswerCascade (s : Admission.State) (reservation : Admission.Reservation) :
    Cascade s.world (s.answer reservation).2 := by
  unfold Admission.State.answer
  split
  · exact unchangedIssues rfl
  · split <;> try exact unchangedIssues rfl
    split <;> try exact unchangedIssues rfl
    rename_i _ prev prevAt _ _ _ _ _
    exact unrelatedUpdate (x := prev) prevAt rfl rfl

private theorem admissionCascade {s t : Admission.State} {p e} (move : Admission.Step s p e t)
    (allowed : Fleet.allowAdmission e) : Cascade s.world t.world := by
  cases move <;> try exact unchangedIssues rfl
  case answer => exact admissionAnswerCascade _ _
  case stopWaiting => expose_names; exact stopCascade found rfl
  all_goals exact allowed.elim

private theorem workCascade {s t : WorkState} {p e} (move : WorkStep s p e t)
    (allowed : Fleet.allowWork e) : Cascade s.engine.world t.engine.world := by
  cases move <;> try exact unchangedIssues rfl
  case execute => expose_names; exact worldCascade commit
  all_goals exact allowed.elim

private theorem terminalCascade {s t : TerminalState} {p e} (move : TerminalStep s p e t)
    (allowed : Fleet.allowTerminal e) : Cascade s.engine.world t.engine.world := by
  cases move <;> try exact unchangedIssues rfl
  case accept => expose_names; exact worldCascade commit.worldMove
  all_goals exact allowed.elim

private theorem fleetCascade {s t : Fleet.State} {p e} (move : Fleet.Step s p e t) :
    Cascade s.engine.world t.engine.world := by
  cases move <;> try exact unchangedIssues rfl
  case engine => exact worldCascade (V7.projectsWorldStep (by assumption))
  case admission => exact admissionCascade (by assumption) (by assumption)
  case work => exact workCascade (by assumption) (by assumption)
  case terminal => exact terminalCascade (by assumption) (by assumption)

private theorem timedCascade {s t : TimedFleet.State} {p e} (move : TimedFleet.Step s p e t) :
    Cascade (NativeDrain.world s) (NativeDrain.world t) :=
  fleetCascade (TimedFleet.projectsFleet move)

private theorem observedCascade {s t : TimedFleet.State} {e}
    (move : AdmissionControls.DispatchObservation s e t) :
    Cascade (NativeDrain.world s) (NativeDrain.world t) := by
  cases move
  · expose_names; exact unrelatedUpdate found rfl rfl
  · exact unchangedIssues rfl

private theorem modeCascade (s : TimedFleet.State) (i : IssueId) (mode : OpaqueModeDrain.State) :
    Cascade (NativeDrain.world s) (NativeDrain.world (RuleRunner.reflectMode s i mode)) := by
  apply noNewStop
  intro j x y before after
  change put (NativeDrain.world s).dispatch.issues i
    (((NativeDrain.world s).dispatch.issues i).map fun row =>
      { row with modeEpoch := mode.epoch, stepless := RuleRunner.modeIsA2 mode }) j = some y at after
  by_cases same : j = i
  · subst j
    rw [put, ite_eq_left (rfl : i = i), before] at after
    cases Option.some.inj after
    rfl
  · rw [put, ite_eq_right same] at after
    cases Option.some.inj (before.symm.trans after)
    rfl

private theorem trainCascade {s t : NativeFinalization.State} {f next p e}
    (move : NativeFinalization.Step s f p e t next) :
    Cascade (NativeDrain.world f) (NativeDrain.world next) := by
  cases move <;> try exact unchangedIssues rfl
  case record =>
    unfold NativeFinalization.recordFleet
    split
    · expose_names; exact unrelatedUpdate found rfl rfl
    · exact unchangedIssues rfl
  case observeOpen =>
    unfold NativeFinalization.observeOpenFleet
    split
    · expose_names; exact unrelatedUpdate found rfl rfl
    · exact unchangedIssues rfl
  all_goals expose_names; exact unrelatedUpdate found rfl rfl

private theorem nativeCascade {s t : RuleRunner.State} {p e}
    (move : RuleRunner.Step Original s p e t) : Cascade (world s) (world t) := by
  cases move <;> try exact unchangedIssues rfl
  case fleet => exact timedCascade (Audit.originalStep (by assumption))
  case mode => exact modeCascade _ _ _
  case admission =>
    cases ‹AdmissionControls.MoveWith _ _ _ _ _› <;>
      first | exact timedCascade (by assumption) | exact observedCascade (by assumption) | contradiction
  case gap =>
    cases ‹GapControls.Step _ _ _ _ _› <;>
      first | exact unchangedIssues rfl | exact timedCascade (by assumption)
  case parent =>
    rcases ParentCapacityControls.originalMoves (by assumption) with actual | ⟨_, observed⟩
    · exact timedCascade actual
    · exact observedCascade observed
  case acceptReady =>
    have stable := worldCascade (‹Move _ _ _ _›)
    unfold world NativeTiming.acceptReady
    split <;> exact stable
  case recoverReady =>
    have stable := worldCascade (‹Move _ _ _ _›)
    unfold world NativeTiming.acceptReady
    split <;> exact stable
  case drain =>
    have addressed := ‹NativeDrain.Event.cutoverIssue _ = _›
    cases ‹NativeDrain.Step _ _ _ _ _ _› <;> try exact unchangedIssues rfl
    case cancelWorkerReservation =>
      expose_names
      cases successor <;> exact unchangedIssues rfl
    all_goals first | (cases addressed <;> done) | (expose_names; exact unrelatedUpdate found rfl rfl)
  case dutyInput =>
    cases ‹NativeDuties.DutyIntake _ _ _ _ _ _ _ _ _ _› <;> try exact unchangedIssues rfl
    case deliver delivery =>
      obtain ⟨_, _, _, _, _, _, _, _, frame, _⟩ := delivery.deliveryExactly
      have worlds := (congrArg NativeDuties.world frame).trans (NativeDuties.deliver_current _ _ _)
      exact unchangedIssues (congrArg (fun w : World => w.dispatch.issues) worlds)
  case trainInput =>
    rcases (‹NativeFinalization.Intake _ _ _ _ _ _›).effectOrUnchanged with effect | ⟨_, frame⟩
    · exact trainCascade effect
    · exact unchangedIssues (congrArg (fun f : TimedFleet.State => (NativeDrain.world f).dispatch.issues) frame)
  case duties =>
    cases ‹NativeDuties.Step _ _ _ _ _ _ _ _› <;> try exact unchangedIssues rfl
    case delivery => cases ‹False›
    case check => expose_names; exact unrelatedUpdate found rfl rfl
    case finalized =>
      expose_names
      have source := trainCascade recorded
      unfold Cascade at source ⊢
      exact source
  case finalization => exact trainCascade (by assumption)
  case eligibility =>
    expose_names
    rcases applied with ⟨_, rfl⟩ | ⟨_, rfl⟩
    · exact timedCascade (Audit.originalStep publish)
    · exact unchangedIssues rfl
  case creditWrongDelivery => expose_names; simp [RuleRunner.Rules.creditsWrongDelivery] at fault
  case workerClock =>
    cases ‹NativeWorker.Step _ _ _ _ _ _ _ _ _› <;> exact unchangedIssues rfl
  case workerDueSource =>
    cases ‹WorkerDueSource.Step _ _ _ _ _ _ _› <;> exact unchangedIssues rfl

theorem parentStop (r : Runner Original) : ParentStop r := by
  intro n
  have stable : Cascade (world (r.state n)) (world (r.state (n+1))) := by
    cases tag : r.senderEvent n with
    | some action =>
      rw [((r.senderMoveAt n action).mp tag).2.1]
      exact unchangedIssues rfl
    | none =>
      have valid := r.valid n
      rw [tag] at valid
      have actual : RuleRunner.Step Original (r.state n) (r.owner n) (r.event n) (r.state (n+1)) :=
        by simpa only [Runner.policy, ite_self] using (valid.1 : RuleRunner.Step (r.policy n) _ _ _ _)
      exact nativeCascade actual
  exact stable

#print axioms parentStop

end Engine.V7.Contracts.Ownership
