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

/-- Every stored read has a real matching delivery edge from the exact
reader and duty. This is raw uptake, not a claim that an old-mode read
satisfies the accountable delivery obligation. -/
theorem nativeReceiptHasExactOrigin (r : Runner Original) (input : InputTrace) (boot : Boots r)
    (n : Nat) (duty : DutyId) (attempt : SessionId) (key : EscalationKey)
    (found : (r.state n).native.duties.reads (duty.native, attempt) = some key) :
    ∃ m < n, DutyOpen (r.state m) key duty ∧ ReadDuty r (project r input) m duty key attempt := by
  induction n with
  | zero =>
    rw [boot.2.2.2.2.2] at found
    cases found
  | succ n ih =>
    rcases readsAt r n duty.native attempt with same | ⟨event, part, actual⟩
    · obtain ⟨m, before, owed, read⟩ := ih (same.symm.trans found)
      exact ⟨m, Nat.lt_succ_of_lt before, owed, read⟩
    · obtain ⟨_, _, observed, owed, current, reader, _, reads, _, receipt⟩ := actual.deliveryExactly
      have introduced : (r.state (n + 1)).native.duties.reads (duty.native, attempt) = some observed := by
        rw [reads]
        simp [put]
      have eq : observed = key := Option.some.inj (introduced.symm.trans found)
      subst observed
      have openExact : DutyOpen (r.state n) key duty := by cases duty <;> exact owed
      refine ⟨n, Nat.lt_succ_self n, openExact, reader, current, ?_⟩
      cases duty with
      | work id => exact ⟨event, receipt⟩
      | refusal id => exact ⟨event, receipt⟩
      | parent id => exact actual.parentDeliveryExactly

#print axioms nativeReceiptHasExactOrigin

end Engine.V7.Contracts.Proofs.R9ADelivery
