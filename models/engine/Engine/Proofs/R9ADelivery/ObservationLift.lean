import Engine.Proofs.R9ADelivery.ReceiptHistory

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
  · rcases rest with immediate | deferred | installed
    · exact Or.inl immediate
    · obtain ⟨accepted, waits, ask, res, label, empty, registered, unanswered, keyMatch, slots, debt, cleared, service⟩ := deferred
      refine Or.inr (Or.inl ⟨accepted, waits, ask, res, label, empty, registered, unanswered, keyMatch, slots, ?_, cleared, service⟩)
      intro k lower upper
      obtain ⟨current, openAt, originalClock⟩ := debt k lower upper
      exact ⟨current, openAt, originalClock.trans clock.symm⟩
    · obtain ⟨fence, settled, old, res, owner, target, abort, inside, before, fenced, slot, window,
        cutover, toNative, newRun, debt, owed⟩ := installed
      refine Or.inr (Or.inr ⟨fence, settled, old, res, owner, target, abort, inside, before, fenced, slot, window,
        cutover, toNative, newRun, ?_, owed⟩)
      intro k lower upper
      obtain ⟨openAt, originalClock⟩ := debt k lower upper
      exact ⟨openAt, originalClock.trans clock.symm⟩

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

/-- The exact reader guard also excludes the separate timed marker for
a parent receipt. A reverse drain has neither permitted reader mode. -/
theorem reverseDrainHasNoRead (r : Runner Original) (input : InputTrace) (boot : Boots r)
    {limits : Limits} (configured : (r.state 0).native.limits = some limits)
    {cut : Nat} {key : EscalationKey} {duty : DutyId} {id : SessionId}
    (phase : IssueDrainPhase (r.state cut) key.issue .a1 .a2) :
    ¬ ReadDuty r (project r input) cut duty key id := by
  intro read
  rcases configuredReadRequiresExactReader r input boot configured cut duty key id read with
    active | ⟨target, epoch, debt, draining, _⟩
  · obtain ⟨_, _, _, _, native, _⟩ := active.1
    cases phase.symm.trans native
  · cases (OpaqueModeDrain.Phase.draining.inj (phase.symm.trans draining)).1

#print axioms reverseDrainHasNoRead

/-- An untabled duty cannot use the passive reader exception in an A2 drain. -/
theorem nativeDrainWithoutSnapshotHasNoRead (r : Runner Original) (input : InputTrace) (boot : Boots r)
    {limits : Limits} (configured : (r.state 0).native.limits = some limits)
    {cut old : Nat} {key : EscalationKey} {duty : DutyId} {id : SessionId} {target : OpaqueModeDrain.Mode}
    (phase : IssueDrainPhase (r.state cut) key.issue .a2 target)
    (generation : ((r.state cut).native.drain.ledger (timed (r.state cut)) key.issue).epoch = old + 1)
    (empty : (r.state cut).native.dutyDrain.snapshots (key.issue, old, duty.native) = none) :
    ¬ ReadDuty r (project r input) cut duty key id := by
  intro read
  rcases configuredReadRequiresExactReader r input boot configured cut duty key id read with
    active | ⟨_, epoch, snapshot, _, stamped, _, stored, _⟩
  · obtain ⟨_, _, _, _, native, _⟩ := active.1
    cases phase.symm.trans native
  · have same := Nat.succ.inj (stamped.symm.trans generation)
    subst epoch
    cases empty.symm.trans stored

#print axioms nativeDrainWithoutSnapshotHasNoRead

#print axioms dutyModeDispositionFromLaterObservation
#print axioms departedDutyFromLaterObservation

/-- A terminal cutover discharges the original observation at its actual
poststate, where the closing or stopping marker is visible. -/
theorem cutoverTerminalExitDischargesEarlierDelivery {rules : Rules} (r : Runner rules) (b : Boundary)
    {n m epoch : Nat} {key : EscalationKey} {duty : DutyId} {res : Admission.Reservation}
    (after : n ≤ m) (exit : CutoverTerminalExit r m key epoch res) : DeliveryOutcome r b n key duty := by
  obtain ⟨row, found, _, stopped | closed⟩ := exit.2.1
  all_goals refine Or.inr ⟨m + 1, by omega, Or.inr (Or.inl ⟨row, found, ?_⟩)⟩
  · obtain ⟨_, stop, exactKey, _, saved, _⟩ := stopped
    exact Or.inr (Or.inl ⟨stop, saved, exactKey⟩)
  · exact Or.inl closed.2.1

/-- Native resumption either gives a real read, terminal exit, or an
onward typed disposition, or leaves one of the exact responsibility
outcomes that the caller must relate to the departing reader. -/
theorem installedNativeSettlementGivesDeliveryOrResponsibility {rules : Rules} (r : Runner rules) (b : Boundary)
    {n installed generation : Nat} {key : EscalationKey} {duty : DutyId}
    {res : Admission.Reservation} {debt : NativeDutyDrain.Debt}
    (observed : n ≤ installed) (clock : DutyClock (r.state n) duty = some (debt.since, debt.deadline))
    (settled : InstalledNativeDutySettlement r b installed key duty generation res debt) :
    DeliveryOutcome r b n key duty ∨ DutyModeDisposition r n key duty ∨
    ∃ next ≥ installed,
      (∃ attempt, ActiveDeliveryReader (r.state next) key attempt ∧ DepartedDutyAt r b installed next key duty attempt) ∨
      ArchitectOwed (r.state next) key ∨
      ∃ ask, RegisteredWait (r.state next) key ask ∧ (world (r.state next)).dispatch.personAnswers ask = none ∧
        (fleet (r.state next)).hasAdmittedSlot key ∧ WaitDeliveryDebt r b next key duty := by
  obtain ⟨next, later, tenure, resumed | terminal | onward⟩ := settled
  · rcases resumed.2 with ⟨_, read | departed⟩ | owed | waiting
    · obtain ⟨attempt, actual⟩ := read
      exact Or.inl (Or.inr ⟨next, Nat.le_trans observed later, Or.inl
        ⟨attempt, (tenure next later (Nat.le_refl _)).2.1, actual⟩⟩)
    · exact Or.inr (Or.inr ⟨next, later, Or.inl departed⟩)
    · exact Or.inr (Or.inr ⟨next, later, Or.inr (Or.inl owed)⟩)
    · exact Or.inr (Or.inr ⟨next, later, Or.inr (Or.inr waiting)⟩)
  · exact Or.inl (cutoverTerminalExitDischargesEarlierDelivery r b (Nat.le_trans observed later) terminal)
  · have finalClock := (tenure next later (Nat.le_refl _)).2.2
    obtain ⟨_, _, _, _, _, disposition⟩ := onward
    exact Or.inr (Or.inl (dutyModeDispositionFromLaterObservation r (Nat.le_trans observed later)
      (clock.trans finalClock.symm) ⟨generation, next, disposition⟩))

#print axioms cutoverTerminalExitDischargesEarlierDelivery
#print axioms installedNativeSettlementGivesDeliveryOrResponsibility

end Engine.V7.Contracts.Proofs.R9ADelivery
