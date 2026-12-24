import Engine.Proofs.R9.WorkerRetention

namespace Engine.V7.Contracts.Proofs.R9BSilent

/-- The existing retained row discharges the silence check only by its
actual prior writer on this very obligation and deadline. -/
theorem retainedDueDutyDischargesSilence (r : Runner Original) (input : InputTrace)
    (boot : Boots r) (n id : Nat) (d : Engine.V6.OwedRecord)
    (stored : (world (r.state n)).dispatch.obligations id = some d)
    (retained : (r.state n).native.workers.retained (id, d.deadline) ≠ none) :
    AlreadyRetained r (project r input) n id d := by
  cases found : (r.state n).native.workers.retained (id, d.deadline) with
  | none => exact (retained found).elim
  | some record =>
    obtain ⟨m, earlier, logged, _⟩ := R9.retainedRowHasWriter r input boot n id d.deadline record found
    obtain ⟨⟨other, retainedOn⟩, _⟩ := (R9.certifiedWorkerRetention r input boot).1 m id record logged
    have atWriter : (world (r.state m)).dispatch.obligations id = some other := by
      obtain ⟨_, _, _, _, _, _, _, storedEarlier, _⟩ := retainedOn
      exact storedEarlier
    have still := (R9.recordedWakeRowsPersist r m n (Nat.le_of_lt earlier)).2.2 id other atWriter
    have same := Option.some.inj (still.symm.trans stored)
    subst other
    exact ⟨m, earlier, record, logged, retainedOn, stored⟩

#print axioms retainedDueDutyDischargesSilence

end Engine.V7.Contracts.Proofs.R9BSilent
