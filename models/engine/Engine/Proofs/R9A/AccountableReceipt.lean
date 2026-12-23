import Engine.Contracts

namespace Engine.V7.Contracts.Proofs.R9A

open Engine.V6 TimedFleet

private theorem enabledIntakeRecords {s next : NativeDuties.State} {f t : TimedFleet.State}
    {z z' : NativeFinalization.State} {p : Part} {duty : NativeDuties.Duty} {id : Nat}
    (intake : NativeDuties.DutyIntake false s f z p duty id next t z')
    (enabled : ∃ d u o, NativeDuties.Step s f z .daemon (.delivery duty id) d u o) :
    NativeDuties.Step s f z p (.delivery duty id) next t z' := by
  cases intake
  · assumption
  · exact (‹¬ ∃ d u o, NativeDuties.Step _ _ _ _ _ d u o› enabled).elim
  · contradiction

private theorem actualReceipt {rules : Rules} {s t : RuleRunner.State} {duty : NativeDuties.Duty} {id : Nat}
    (actual : RuleRunner.Step rules s .daemon (.dutyInput duty id) t)
    (enabled : ∃ next fleet z, NativeDuties.Step s.native.duties s.fleet s.native.finalization
      .daemon (.delivery duty id) next fleet z) (original : rules = Original) :
    NativeDuties.Step s.native.duties s.fleet s.native.finalization .daemon (.delivery duty id)
      t.native.duties t.fleet t.native.finalization := by
  subst rules
  exact enabledIntakeRecords actual.dutyInputEffect enabled

private theorem oneOpenKey (s : RuleRunner.State) (duty : DutyId) (left right : EscalationKey)
    (first : DutyOpen s left duty) (second : DutyOpen s right duty) : left = right := by
  cases duty with
  | work id =>
    obtain ⟨a, found, keyA, _⟩ := first
    obtain ⟨b, stored, keyB, _⟩ := second
    have same := Option.some.inj (found.symm.trans stored)
    subst b
    exact keyA.symm.trans keyB
  | refusal id =>
    obtain ⟨a, found, keyA, _⟩ := first
    obtain ⟨b, stored, keyB, _⟩ := second
    have same := Option.some.inj (found.symm.trans stored)
    subst b
    exact keyA.symm.trans keyB
  | parent id => exact first.1.symm.trans second.1

private theorem enabledDutyKey {s next : NativeDuties.State} {f t : TimedFleet.State} {z z'}
    {duty : NativeDuties.Duty} {id : SessionId}
    (edge : NativeDuties.Step s f z .daemon (.delivery duty id) next t z') :
    ∃ key, NativeDuties.Open f key duty ∧ next.reads (duty, id) = some key := by
  cases edge
  exact ⟨_, by assumption, by simp [put]⟩

/-- Only accountable (current-mode) opportunities contribute to this service.
Its selected edge writes the same exact duty and attempt, not merely a passive
old-mode observation. If the duty has closed, the closure is a separate arm. -/
theorem recurringAccountableDutyDelivered (r : Runner Original) (input : InputTrace) (n : Nat)
    (key : EscalationKey) (duty : DutyId) (attempt : SessionId)
    (fair : DutyService r duty.native attempt)
    (offered : ∀ k ≥ n, ∃ m ≥ k, DutyDeliveryEnabled r m duty.native attempt) :
    DeliveryOutcome r (project r input) n key duty := by
  obtain ⟨m, later, owner, label, ⟨d, f, z, enabled, _, authorized⟩, _⟩ := fair n offered
  refine Or.inr ⟨m, later, ?_⟩
  by_cases openAt : DutyOpen (r.state m) key duty
  · have raw := r.nativeStepAt m _ label (by intro _ impossible; cases impossible)
    rw [owner] at raw
    have actual := actualReceipt raw ⟨d, f, z, enabled⟩ (by simp [Runner.policy])
    obtain ⟨actualKey, opened, write⟩ := enabledDutyKey enabled
    have oldOpen : DutyOpen (r.state m) actualKey duty := by cases duty <;> exact opened
    have same := oneOpenKey (r.state m) duty actualKey key oldOpen openAt
    subst actualKey
    obtain ⟨_, _, realKey, realOpen, current, reader, _, _, _, receipt⟩ := actual.deliveryExactly
    have beforeRead : DutyOpen (r.state m) realKey duty := by cases duty <;> exact realOpen
    have same := oneOpenKey (r.state m) duty realKey key beforeRead openAt
    subst realKey
    have accountable : ActiveDeliveryReader (r.state m) key attempt := authorized key write
    apply Or.inl
    refine ⟨attempt, openAt, ⟨reader, current, ?_⟩, accountable⟩
    cases duty with
    | work id => exact ⟨label, receipt⟩
    | refusal id => exact ⟨label, receipt⟩
    | parent id => exact actual.parentDeliveryExactly
  · exact Or.inr (Or.inr openAt)

#print axioms recurringAccountableDutyDelivered

end Engine.V7.Contracts.Proofs.R9A
