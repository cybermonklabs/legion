import Engine.Contracts

namespace Engine.V7.Contracts.Proofs.R9ADelivery

open Engine.V6 TimedFleet

private def ReadFrame (s t : RuleRunner.State) (event : RuleRunner.Event) : Prop :=
  ∀ duty id, t.native.duties.reads (duty, id) = s.native.duties.reads (duty, id) ∨
    (event = .dutyInput duty id ∧ ∃ part,
      NativeDuties.Step s.native.duties s.fleet s.native.finalization part (.delivery duty id)
        t.native.duties t.fleet t.native.finalization)

private theorem unchanged {s t : RuleRunner.State} {event}
    (eq : t.native.duties.reads = s.native.duties.reads) : ReadFrame s t event :=
  fun duty id => Or.inl (congrFun eq (duty, id))

private theorem recordFailureKeepsReads (s : NativeDuties.State) (id : SessionId) (key : EscalationKey) :
    (s.recordWorkerFailure id key).reads = s.reads := by
  unfold NativeDuties.State.recordWorkerFailure
  split <;> rfl

private theorem failedWorkerKeepsReads (s : NativeDuties.State) (f t : TimedFleet.State) (id : SessionId)
    (reason : NativeDuties.FailureEdge) : (s.captureFailedWorker f t reason id).reads = s.reads := by
  unfold NativeDuties.State.captureFailedWorker
  cases NativeDuties.failedWorker f t reason id with
  | none => rfl
  | some key => exact recordFailureKeepsReads s id key

private theorem captureKeepsReads (s : RuleRunner.NativeState) (f t : TimedFleet.State) (event : TimedFleet.Event) :
    (s.captureFleet f event t).duties.reads = s.duties.reads := by
  change (if s.limits.isSome then s.duties.captureFleet f t event else s.duties).reads = s.duties.reads
  split <;> try rfl
  cases event <;> first | exact failedWorkerKeepsReads _ _ _ _ _ | rfl

private theorem intakeFrame {s next : NativeDuties.State} {f t : TimedFleet.State} {z z' : NativeFinalization.State}
    {p picked id} (step : NativeDuties.DutyIntake false s f z p picked id next t z') (duty other) :
    next.reads (duty, other) = s.reads (duty, other) ∨
      (picked = duty ∧ id = other ∧ NativeDuties.Step s f z p (.delivery duty other) next t z') := by
  cases step with
  | deliver move =>
    by_cases same : (duty, other) = (picked, id)
    · obtain ⟨exactDuty, exactId⟩ := Prod.mk.inj same
      subst duty
      subst other
      exact Or.inr ⟨rfl, rfl, move⟩
    · apply Or.inl
      obtain ⟨_, _, _, _, _, _, _, recorded, _, _⟩ := move.deliveryExactly
      rw [recorded]
      simp [put, same]
  | ignore => exact Or.inl rfl
  | drop => contradiction

private theorem readsAtComposedEdge {s t : RuleRunner.State} {p event}
    (edge : RuleRunner.Step Original s p event t) : ReadFrame s t event := by
  cases edge <;> try exact unchanged rfl
  case fleet => exact unchanged (captureKeepsReads _ _ _ _)
  case admission => exact unchanged (captureKeepsReads _ _ _ _)
  case parent => exact unchanged (captureKeepsReads _ _ _ _)
  case gap =>
    cases ‹GapControls.Event› <;>
      (apply unchanged
       unfold RuleRunner.NativeState.captureGap
       split <;> first | rfl | exact captureKeepsReads _ _ _ _)
  case acceptReady => exact unchanged (captureKeepsReads _ _ _ _)
  case recoverReady => exact unchanged (captureKeepsReads _ _ _ _)
  case eligibility => exact unchanged (captureKeepsReads _ _ _ _)
  case ingress =>
    cases ‹RuleRunner.Ingress› <;> exact unchanged rfl
  case expireQueue => exact unchanged (failedWorkerKeepsReads _ _ _ _ .queueExpiry)
  case releaseEndInput =>
    apply unchanged
    unfold RuleRunner.NativeState.recordReleaseEnd
    split <;> rfl
  case dutyInput =>
    intro duty id
    rcases intakeFrame (‹NativeDuties.DutyIntake _ _ _ _ _ _ _ _ _ _›) duty id with same | ⟨rfl, rfl, actual⟩
    · exact Or.inl same
    · exact Or.inr ⟨rfl, _, actual⟩
  case duties =>
    cases ‹NativeDuties.Step _ _ _ _ _ _ _ _› <;> first | exact unchanged rfl | contradiction
  case creditWrongDelivery => simp [RuleRunner.Rules.creditsWrongDelivery] at *

private theorem readsAt (r : Runner Original) (m : Nat) : ReadFrame (r.state m) (r.state (m + 1)) (r.event m) := by
  have valid := r.valid m
  cases tag : r.senderEvent m with
  | none =>
    rw [tag] at valid
    have step : RuleRunner.Step Original (r.state m) (r.owner m) (r.event m) (r.state (m + 1)) := by
      simpa [Runner.policy] using (valid.1 : RuleRunner.Step (r.policy m) _ _ _ _)
    exact readsAtComposedEdge step
  | some action =>
    have same := ((r.senderMoveAt m action).mp tag).2.1
    exact unchanged (congrArg (fun t : RuleRunner.State => t.native.duties.reads) same)

private theorem actualIntakeGuard {rules : Rules} {s t : RuleRunner.State} {p duty id}
    (step : RuleRunner.Step rules s p (.dutyInput duty id) t) :
    s.permitsDutyIntake duty id t.native.duties := by
  cases step
  assumption

/-- Every stored read has a real matching delivery edge from the exact
reader and duty. This is raw uptake, not a claim that an old-mode read
satisfies the accountable delivery obligation. -/
theorem nativeReceiptHasExactOrigin (r : Runner Original) (input : InputTrace) (boot : Boots r)
    (n : Nat) (duty : DutyId) (attempt : SessionId) (key : EscalationKey)
    (found : (r.state n).native.duties.reads (duty.native, attempt) = some key) :
    ∃ m < n, DutyOpen (r.state m) key duty ∧ ReadDuty r (project r input) m duty key attempt ∧
      ((r.state m).native.limits.isSome → (r.state m).nativeDutyReader key duty.native attempt) := by
  induction n with
  | zero =>
    rw [boot.2.2.2.2.2] at found
    cases found
  | succ n ih =>
    rcases readsAt r n duty.native attempt with same | ⟨event, part, actual⟩
    · obtain ⟨m, before, owed, read, reader⟩ := ih (same.symm.trans found)
      exact ⟨m, Nat.lt_succ_of_lt before, owed, read, reader⟩
    · obtain ⟨_, _, observed, owed, current, reader, _, reads, _, receipt⟩ := actual.deliveryExactly
      have introduced : (r.state (n + 1)).native.duties.reads (duty.native, attempt) = some observed := by
        rw [reads]
        simp [put]
      have eq : observed = key := Option.some.inj (introduced.symm.trans found)
      subst observed
      have openExact : DutyOpen (r.state n) key duty := by cases duty <;> exact owed
      refine ⟨n, Nat.lt_succ_self n, openExact, ?_, ?_⟩
      · refine ⟨reader, current, ?_⟩
        cases duty with
        | work id => exact ⟨event, receipt⟩
        | refusal id => exact ⟨event, receipt⟩
        | parent id => exact actual.parentDeliveryExactly
      · intro configured
        have write := r.nativeStepAt n _ event (by intro _ h; cases h)
        have allowed := actualIntakeGuard write
        rcases allowed with absent | authorized
        · simp [absent] at configured
        · exact authorized key found receipt.1

#print axioms nativeReceiptHasExactOrigin

private def ParentMarksMatch (duties : NativeDuties.State) (f : TimedFleet.State) : Prop :=
  ∀ parent id, (duties.reads (.parent parent, id)).isSome = (f.deliveries (parent, id)).isSome

private theorem marksFrame {d d' : NativeDuties.State} {f f' : TimedFleet.State}
    (before : ParentMarksMatch d f) (reads : d'.reads = d.reads) (delivered : f'.deliveries = f.deliveries) :
    ParentMarksMatch d' f' := by
  intro parent id
  rw [reads, delivered]
  exact before parent id

private theorem timedParentMarks {s t : TimedFleet.State} {p event}
    (step : TimedFleet.Step s p event t) (noReady : ∀ id, event ≠ .connected id)
    (noParent : ∀ parent id, event ≠ .parentDelivered parent id) :
    t.deliveries = s.deliveries := by
  cases step <;> try rfl
  case base =>
    unfold TimedFleet.State.afterBase
    split <;> rfl
  case connected => exact (noReady _ rfl).elim
  case parentDelivered => exact (noParent _ _ rfl).elim

private theorem configuredParentMarks {s : RuleRunner.State} {t : TimedFleet.State} {p event limits}
    (configured : s.native.limits = some limits) (gate : Original.permitsNativeFleet s event t)
    (step : TimedFleet.Step s.fleet p event t) : t.deliveries = s.fleet.deliveries := by
  apply timedParentMarks step
  · intro id label
    subst event
    simp [RuleRunner.Rules.permitsNativeFleet, configured] at gate
  · intro parent id label
    subst event
    simp [RuleRunner.Rules.permitsNativeFleet, configured] at gate

private theorem gapParentMarks {s : RuleRunner.State} {t : GapControls.State}
    {cursor : GapControls.Cursor} {p event limits}
    (configured : s.native.limits = some limits) (gate : Original.permitsNativeGap s event t.fleet)
    (step : GapControls.Step Original.gap (cursor.withFleet s.fleet) p event t) :
    t.fleet.deliveries = s.fleet.deliveries := by
  cases step <;> try rfl
  case native =>
    simp only [RuleRunner.Rules.permitsNativeGap, configured] at gate
    exact configuredParentMarks configured gate (by assumption)
  case retire =>
    exact timedParentMarks (by assumption) (by intro _ h; cases h) (by intro _ _ h; cases h)

private theorem drainParentMarks {d d' : NativeDrain.State} {s t : TimedFleet.State} {p event issue}
    (identified : event.cutoverIssue = some issue) (step : NativeDrain.Step d s p event d' t) :
    t.deliveries = s.deliveries := by
  cases step <;> first | rfl | cases identified
  case cancelWorkerReservation => cases ‹Option Nat› <;> rfl

private theorem intakeParentMarks {d d' : NativeDuties.State} {f f' : TimedFleet.State}
    {z z' : NativeFinalization.State} {p duty attempt}
    (before : ParentMarksMatch d f)
    (step : NativeDuties.DutyIntake false d f z p duty attempt d' f' z') :
    ParentMarksMatch d' f' := by
  cases step with
  | ignore => exact before
  | drop => contradiction
  | deliver move =>
    obtain ⟨_, _, key, _, _, _, _, reads, delivered, _⟩ := move.deliveryExactly
    rw [reads, delivered]
    intro parent id
    cases duty with
    | work work =>
      have different : (NativeDuties.Duty.parent parent, id) ≠ (.work work, attempt) := by
        intro equality
        cases equality
      simpa [NativeDuties.deliver, put, different] using before parent id
    | refusal refusal =>
      have different : (NativeDuties.Duty.parent parent, id) ≠ (.refusal refusal, attempt) := by
        intro equality
        cases equality
      simpa [NativeDuties.deliver, put, different] using before parent id
    | parent received =>
      by_cases same : (parent, id) = (received, attempt)
      · obtain ⟨rfl, rfl⟩ := Prod.mk.inj same
        simp [NativeDuties.deliver, put]
      · have other : (NativeDuties.Duty.parent parent, id) ≠ (.parent received, attempt) := by
          intro equality
          have ⟨exactParent, exactId⟩ := Prod.mk.inj equality
          have := NativeDuties.Duty.parent.inj exactParent
          exact same (Prod.ext this exactId)
        simpa [NativeDuties.deliver, put, same, other] using before parent id

private theorem finalizationKeepsParentMarks {s t : NativeFinalization.State} {f g p e allow}
    (step : NativeFinalization.StepWith allow s f p e t g) : g.deliveries = f.deliveries := by
  cases step <;> try rfl
  case observeOpen => unfold NativeFinalization.observeOpenFleet; split <;> rfl
  case record => unfold NativeFinalization.recordFleet; split <;> rfl

private theorem workerClockKeepsParentMarks (s : TimedFleet.State) (event : NativeWorker.Event) :
    (Original.afterWorkerClock s event).deliveries = s.deliveries := by
  cases event <;> rfl

private theorem composedParentMarks {s t : RuleRunner.State} {p event limits}
    (before : ParentMarksMatch s.native.duties s.fleet) (configured : s.native.limits = some limits)
    (step : RuleRunner.Step Original s p event t) : ParentMarksMatch t.native.duties t.fleet := by
  cases step <;> try exact before
  case fleet =>
    exact marksFrame before (captureKeepsReads _ _ _ _) (configuredParentMarks configured (by assumption)
      (Audit.originalStep (by assumption)))
  case admission =>
    apply marksFrame before (captureKeepsReads _ _ _ _)
    cases ‹AdmissionControls.MoveWith _ _ _ _ _› <;> first
    | exact configuredParentMarks configured (by assumption) (by assumption)
    | contradiction
    | cases ‹AdmissionControls.DispatchObservation _ _ _› <;> rfl
  case parent =>
    apply marksFrame before (captureKeepsReads _ _ _ _)
    rcases ParentCapacityControls.originalMoves ‹ParentCapacityControls.MoveWith _ _ _ _ _› with actual | ⟨_, observed⟩
    · exact configuredParentMarks configured (by assumption) actual
    · cases observed <;> rfl
  case gap =>
    apply marksFrame before
    · cases ‹GapControls.Event› <;>
        (simp only [RuleRunner.NativeState.captureGap, configured]
         first | exact captureKeepsReads _ _ _ _ | rfl)
    · exact gapParentMarks configured (by assumption) (by assumption)
  case ingress => cases ‹RuleRunner.Ingress› <;> exact before
  case acceptReady => exact marksFrame before (captureKeepsReads _ _ _ _) rfl
  case recoverReady => exact marksFrame before (captureKeepsReads _ _ _ _) rfl
  case expireQueue => exact marksFrame before (failedWorkerKeepsReads _ _ _ _ .queueExpiry) rfl
  case drain => exact marksFrame before rfl (drainParentMarks (by assumption) (by assumption))
  case workerClock =>
    apply marksFrame before rfl
    rw [workerClockKeepsParentMarks]
    cases ‹NativeWorker.Step _ _ _ _ _ _ _ _ _› <;> rfl
  case workerDueSource =>
    apply marksFrame before rfl
    cases ‹WorkerDueSource.Step _ _ _ _ _ _ _› <;> rfl
  case dutyInput => exact intakeParentMarks before (by assumption)
  case duties =>
    cases ‹NativeDuties.Step _ _ _ _ _ _ _ _› <;> try exact before <;> try contradiction
    case finalized =>
      expose_names
      have persists := finalizationKeepsParentMarks recorded
      exact marksFrame before rfl persists
    case delivery =>
      expose_names
      exact False.elim internal
  case finalization =>
    exact marksFrame before rfl (finalizationKeepsParentMarks (by assumption))
  case trainInput =>
    cases ‹NativeFinalization.Intake _ _ _ _ _ _› <;>
      first | exact before | exact marksFrame before rfl (finalizationKeepsParentMarks (by assumption))
  case releaseEndInput =>
    apply marksFrame before _ rfl
    unfold RuleRunner.NativeState.recordReleaseEnd
    split <;> rfl
  case eligibility =>
    apply marksFrame before (captureKeepsReads _ _ _ _)
    rcases ‹(_ ∧ _) ∨ (_ ∧ _)› with ⟨_, rfl⟩ | ⟨_, rfl⟩
    · exact timedParentMarks (Audit.originalStep (by assumption))
        (by intro _ h; cases h) (by intro _ _ h; cases h)
    · rfl
  case creditWrongDelivery => simp [RuleRunner.Rules.creditsWrongDelivery] at *

/-- On a configured run the timed parent marker and native read are
one receipt. A legacy ready label cannot create an unaccounted marker. -/
theorem configuredParentMarksMatch (r : Runner Original) (boot : Boots r) {limits : Limits}
    (configured : (r.state 0).native.limits = some limits) (n : Nat) :
    ∀ parent id, ((r.state n).native.duties.reads (.parent parent, id)).isSome =
      ((timed (r.state n)).deliveries (parent, id)).isSome := by
  change ParentMarksMatch (r.state n).native.duties (timed (r.state n))
  induction n with
  | zero =>
    rw [boot.2.2.2.2.2]
    obtain ⟨_, _, _, fleetEq⟩ := boot.1
    change ParentMarksMatch {} (r.state 0).fleet
    rw [fleetEq]
    exact fun _ _ => rfl
  | succ n ih =>
    have valid := r.valid n
    cases found : r.senderEvent n with
    | none =>
      rw [found] at valid
      have step : RuleRunner.Step Original (r.state n) (r.owner n) (r.event n) (r.state (n + 1)) := by
        simpa [Runner.policy] using (valid.1 : RuleRunner.Step (r.policy n) _ _ _ _)
      exact composedParentMarks ih ((r.configurationIsImmutable n).trans configured) step
    | some action =>
      have same := ((r.senderMoveAt n action).mp found).2.1
      rw [show timed (r.state (n + 1)) = _ from congrArg RuleRunner.State.fleet same, same]
      exact ih

#print axioms configuredParentMarksMatch

/-- A configured read passes the exact reader guard, including the
parent receipt whose boundary observation is the separate timed marker. -/
theorem configuredReadRequiresExactReader (r : Runner Original) (input : InputTrace) (boot : Boots r)
    {limits : Limits} (configuration : (r.state 0).native.limits = some limits)
    (m : Nat) (duty : DutyId) (key : EscalationKey) (id : SessionId)
    (read : ReadDuty r (project r input) m duty key id) :
    (r.state m).nativeDutyReader key duty.native id := by
  have receipt : NativeDuties.deliveryReceipt (r.state m).native.duties (r.state (m + 1)).native.duties duty.native id := by
    cases duty with
    | work work => exact read.2.2.2
    | refusal req => exact read.2.2.2
    | parent parent =>
      obtain ⟨absent, present⟩ := read.2.2
      have before := configuredParentMarksMatch r boot configuration m parent id
      have after := configuredParentMarksMatch r boot configuration (m + 1) parent id
      rw [absent] at before
      rw [present] at after
      refine ⟨?_, after⟩
      change (r.state m).native.duties.reads (.parent parent, id) = none
      cases stored : (r.state m).native.duties.reads (.parent parent, id) with
      | none => rfl
      | some value => rw [stored] at before; cases before
  rcases readsAt r m duty.native id with same | ⟨event, _, exactRead⟩
  · have introduced := receipt.2
    rw [same, receipt.1] at introduced
    cases introduced
  · obtain ⟨_, _, actual, _, _, reader, _, updated, _, _⟩ := exactRead.deliveryExactly
    have sameKey : actual = key := congrArg Attempt.key (Option.some.inj (reader.2.symm.trans read.1.2))
    subst actual
    have stored : (r.state (m + 1)).native.duties.reads (duty.native, id) = some key := by
      rw [updated]
      simp [put]
    rcases actualIntakeGuard (r.nativeStepAt m _ event (by intro _ h; cases h)) with unconfigured | allowed
    · rw [(r.configurationIsImmutable m).trans configuration] at unconfigured
      cases unconfigured
    · exact allowed key stored receipt.1

#print axioms configuredReadRequiresExactReader

end Engine.V7.Contracts.Proofs.R9ADelivery
