import Engine.Contracts

namespace Engine.V7.Contracts.Proofs.R9ADelivery

open Engine.V6 TimedFleet

/-- A later observation's typed disposition settles the earlier observation
of the same duty and clock, with the very same recording and install edges. -/
theorem dutyModeDispositionFromLaterObservation {rules : Rules} (r : Runner rules)
    {n later : Nat} {key : EscalationKey} {duty : DutyId} (ordered : n ≤ later)
    (clock : DutyClock (r.state n) duty = DutyClock (r.state later) duty)
    (disposition : DutyModeDisposition r later key duty) : DutyModeDisposition r n key duty := by
  obtain ⟨old, fence, fenced, recordedAt, inside, draining, record, wrote, sameKey, stamp, settlement⟩ := disposition
  refine ⟨old, fence, fenced, recordedAt, inside, draining, record, wrote, sameKey, clock.trans stamp, ?_⟩
  rcases settlement with ⟨after, final, recorded, noneInstalled⟩ | ⟨kind, empty, proposed, installed, after, afterLater, rest⟩
  · exact Or.inl ⟨Nat.le_trans ordered after, final, recorded, noneInstalled⟩
  · exact Or.inr ⟨kind, empty, proposed, installed, after, Nat.le_trans ordered afterLater, rest⟩

/-- A departure can discharge an earlier observation only if the same
reader also did not read this duty in the newly included prefix. -/
theorem departedDutyFromLaterObservation {rules : Rules} (r : Runner rules) (b : Boundary)
    {n later : Nat} {key : EscalationKey} {duty : DutyId} {id : SessionId} (ordered : n ≤ later)
    (clock : DutyClock (r.state n) duty = DutyClock (r.state later) duty)
    (unread : ∀ k, n ≤ k → k < later → ¬ ReadDuty r b k duty key id)
    (departure : DepartedDuty r b later key duty id) : DepartedDuty r b n key duty id := by
  obtain ⟨cut, after, exactDeparture, unreadFrom, opened, sameClock, rest⟩ := departure
  refine ⟨cut, Nat.le_trans ordered after, exactDeparture, ?_, opened, sameClock.trans clock.symm, ?_⟩
  · intro k lower upper
    by_cases early : k < later
    · exact unread k lower early
    · exact unreadFrom k (Nat.le_of_not_gt early) upper
  · rcases rest with immediate | deferred
    · exact Or.inl immediate
    · obtain ⟨accepted, waits, ask, res, label, empty, registered, unanswered, keyMatch, slots, debt, cleared, service⟩ := deferred
      refine Or.inr ⟨accepted, waits, ask, res, label, empty, registered, unanswered, keyMatch, slots, ?_, cleared, service⟩
      intro k lower upper
      obtain ⟨current, openAt, originalClock⟩ := debt k lower upper
      exact ⟨current, openAt, originalClock.trans clock.symm⟩

private theorem actualIntakeGuard {s t : RuleRunner.State} {p : Part} {duty : NativeDuties.Duty}
    {id : SessionId} (step : RuleRunner.Step Original s p (.dutyInput duty id) t) :
    s.permitsDutyIntake duty id t.native.duties := by
  cases step
  assumption

/-- A configured A1 drain cannot take an exact typed delivery receipt:
the passive reader exception is only for a frozen A2 duty. -/
theorem reverseDrainHasNoTypedReceipt (r : Runner Original) (input : InputTrace)
    {cut : Nat} {key : EscalationKey} {duty : DutyId} {id : SessionId} {limits : Limits}
    (configured : (r.state cut).native.limits = some limits)
    (phase : IssueDrainPhase (r.state cut) key.issue .a1 .a2)
    (reader : (world (r.state (cut + 1))).currentArchitect key id) :
    ¬ (project r input).deliveryReceipts cut duty id := by
  intro receipt
  obtain ⟨label, delivered⟩ := (projectedDutyIntake r input cut duty id).mp receipt
  obtain ⟨_, _, actual, _, _, actualReader, fresh, written, _, _⟩ := delivered.deliveryExactly
  have same : actual = key :=
    congrArg Attempt.key (Option.some.inj (actualReader.2.symm.trans reader.2))
  subst actual
  have allowed : (r.state cut).permitsDutyIntake duty.native id (r.state (cut + 1)).native.duties := by
    have step := r.nativeStepAt cut _ label (by intro _ bad; cases bad)
    have uniform : r.policy cut = Original := by simp [Runner.policy]
    exact actualIntakeGuard (uniform ▸ step)
  rcases allowed with missing | allowed
  · rw [configured] at missing
    cases missing
  have recorded : (r.state (cut + 1)).native.duties.reads (duty.native, id) = some key := by
    rw [written]
    simp [put]
  rcases allowed key recorded fresh.1 with active | ⟨_, _, _, draining, _⟩
  · obtain ⟨_, _, _, _, nowActive, _⟩ := active.1
    cases phase.symm.trans nowActive
  · have sameOwner := (OpaqueModeDrain.Phase.draining.inj (phase.symm.trans draining)).1
    cases sameOwner

theorem reverseDrainHasNoWorkOrRefusalRead (r : Runner Original) (input : InputTrace)
    {cut : Nat} {key : EscalationKey} {duty : DutyId} {id : SessionId} {limits : Limits}
    (configured : (r.state cut).native.limits = some limits)
    (phase : IssueDrainPhase (r.state cut) key.issue .a1 .a2)
    (nonParent : ∀ parent, duty ≠ .parent parent) :
    ¬ ReadDuty r (project r input) cut duty key id := by
  intro read
  apply reverseDrainHasNoTypedReceipt r input (duty := duty) configured phase read.1
  cases duty with
  | work owed => exact read.2.2
  | refusal refused => exact read.2.2
  | parent parent => exact (nonParent parent rfl).elim

#print axioms reverseDrainHasNoTypedReceipt
#print axioms reverseDrainHasNoWorkOrRefusalRead

#print axioms dutyModeDispositionFromLaterObservation
#print axioms departedDutyFromLaterObservation

end Engine.V7.Contracts.Proofs.R9ADelivery
