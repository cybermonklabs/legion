import Engine.Contracts

namespace Engine.V7.Contracts.Proofs.R9

open Engine.V6 TimedFleet

private theorem enabledIntakeDelivers {s next : NativeDuties.State} {f t : TimedFleet.State}
    {z z' : NativeFinalization.State} {p : Part} {duty : NativeDuties.Duty} {attempt : SessionId}
    (intake : NativeDuties.DutyIntake false s f z p duty attempt next t z')
    (enabled : ∃ d u o, NativeDuties.Step s f z .daemon (.delivery duty attempt) d u o) :
    NativeDuties.Step s f z p (.delivery duty attempt) next t z' := by
  cases intake
  · assumption
  · exact (‹¬ ∃ d u o, NativeDuties.Step _ _ _ _ _ d u o› enabled).elim
  · contradiction

/-- An original runner cannot acknowledge a legal live intake without recording
its receipt for the exact reading attempt. -/
theorem matchingDutyIntake (r : Runner Original) (input : InputTrace) (n : Nat)
    (duty : DutyId) (key : EscalationKey) (attempt : SessionId)
    (taken : r.event n = .dutyInput duty.native attempt)
    (openDuty : DutyOpen (r.state n) key duty) (current : (timed (r.state n)).current key)
    (reader : (world (r.state n)).currentArchitect key attempt)
    (fresh : NativeDuties.Intake (r.state n).native.duties (timed (r.state n)) duty.native attempt) :
    ReadDuty r (project r input) n duty key attempt := by
  have policy : r.policy n = Original := by simp [Runner.policy]
  have step := r.nativeStepAt n _ taken (by intro a bad; cases bad)
  rw [policy] at step
  have actual := step.dutyInputEffect
  have ready : NativeDuties.Open (timed (r.state n)) key duty.native := by
    cases duty <;> exact openDuty
  have enabled : ∃ next t z', NativeDuties.Step (r.state n).native.duties (timed (r.state n))
      (r.state n).native.finalization .daemon (.delivery duty.native attempt) next t z' :=
    ⟨_, _, _, .delivery _ _ _ _ _ key ready current reader fresh⟩
  have delivered : NativeDuties.Step (r.state n).native.duties (timed (r.state n))
      (r.state n).native.finalization (r.owner n) (.delivery duty.native attempt)
      (r.state (n + 1)).native.duties (timed (r.state (n + 1))) (r.state (n + 1)).native.finalization := by
    exact enabledIntakeDelivers actual enabled
  obtain ⟨_, _, actualKey, _, validKey, actualReader, _, _, deliveredFleet, receipt⟩ := delivered.deliveryExactly
  have asBefore : (world (r.state n)).currentArchitect actualKey attempt := by
    have frame := (congrArg NativeDuties.world deliveredFleet).trans
      (NativeDuties.deliver_current (timed (r.state n)) duty.native attempt)
    change (NativeDuties.world (timed (r.state (n + 1)))).currentArchitect actualKey attempt at actualReader
    rw [frame] at actualReader
    exact actualReader
  have same : actualKey = key := by
    have eq := Option.some.inj (reader.2.symm.trans asBefore.2)
    exact (congrArg Attempt.key eq).symm
  subst actualKey
  refine ⟨actualReader, validKey, ?_⟩
  cases duty with
  | work id => exact ⟨taken, receipt⟩
  | refusal id => exact ⟨taken, receipt⟩
  | parent id => exact delivered.parentDeliveryExactly

private theorem enabledDeliveryFields {s next : NativeDuties.State} {f t : TimedFleet.State}
    {z z' : NativeFinalization.State} {p : Part} {duty : NativeDuties.Duty} {attempt : SessionId}
    (delivery : NativeDuties.Step s f z p (.delivery duty attempt) next t z') :
    ∃ key, NativeDuties.Open f key duty ∧ f.current key ∧
      (NativeDuties.world f).currentArchitect key attempt ∧ NativeDuties.Intake s f duty attempt ∧
      next.reads (duty, attempt) = some key := by
  cases delivery
  exact ⟨_, by assumption, by assumption, by assumption, by assumption, by simp [put]⟩

private theorem openDutyHasOneKey (s : RuleRunner.State) (duty : DutyId) (k l : EscalationKey)
    (left : DutyOpen s k duty) (right : DutyOpen s l duty) : k = l := by
  cases duty with
  | work id =>
    obtain ⟨a, found, first, _⟩ := left
    obtain ⟨b, stored, second, _⟩ := right
    have eq := Option.some.inj (found.symm.trans stored)
    subst b
    exact first.symm.trans second
  | refusal id =>
    obtain ⟨a, found, first, _⟩ := left
    obtain ⟨b, stored, second, _⟩ := right
    have eq := Option.some.inj (found.symm.trans stored)
    subst b
    exact first.symm.trans second
  | parent id => exact left.1.symm.trans right.1

/-- Recurring lawful opportunities for a fixed attempt lead to the exact duty's
receipt, or that duty is already no longer open. Ignored intake cannot count. -/
theorem recurringDutyDelivered (r : Runner Original) (input : InputTrace) (n : Nat)
    (key : EscalationKey) (duty : DutyId) (attempt : SessionId)
    (fair : DutyService r duty.native attempt)
    (offered : ∀ k ≥ n, ∃ m ≥ k, DutyDeliveryEnabled r m duty.native attempt) :
    DeliveryOutcome r (project r input) n key duty := by
  obtain ⟨m, later, _, selected, ⟨next, fleetNext, finalizationNext, delivery, _, accountable⟩, _⟩ := fair n offered
  apply Or.inr
  refine ⟨m, later, ?_⟩
  by_cases openAt : DutyOpen (r.state m) key duty
  · obtain ⟨actualKey, openNative, live, reads, fresh, receipt⟩ := enabledDeliveryFields delivery
    have actualOpen : DutyOpen (r.state m) actualKey duty := by cases duty <;> exact openNative
    have equal := openDutyHasOneKey (r.state m) duty actualKey key actualOpen openAt
    subst actualKey
    exact Or.inl ⟨attempt, openAt,
      matchingDutyIntake r input m duty key attempt selected openAt live reads fresh, accountable key receipt⟩
  · exact Or.inr (Or.inr openAt)

#print axioms recurringDutyDelivered
#print axioms matchingDutyIntake

end Engine.V7.Contracts.Proofs.R9
