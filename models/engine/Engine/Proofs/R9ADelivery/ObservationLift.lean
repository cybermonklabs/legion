import Engine.Proofs.R9ADelivery.FenceLink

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
  refine ⟨cut, Nat.le_trans ordered after, exactDeparture, ?_, opened, sameClock.trans clock.symm, rest⟩
  intro k lower upper
  by_cases early : k < later
  · exact unread k lower early
  · exact unreadFrom k (Nat.le_of_not_gt early) upper

#print axioms dutyModeDispositionFromLaterObservation
#print axioms departedDutyFromLaterObservation

end Engine.V7.Contracts.Proofs.R9ADelivery
