import Engine.Contracts

namespace Engine.V7.Contracts.Proofs.R9ADelivery

open Engine.V6

private theorem dutyRecordEdge {rules : Rules} {s t : RuleRunner.State} {p issue old native record}
    (step : RuleRunner.Step rules s p (.dutyDrain issue old native record) t) :
    s.dutyDrainMayRecord issue old native record ∧
    t.native.dutyDrain = s.native.dutyDrain.record issue old native record := by
  cases step
  exact ⟨by assumption, rfl⟩

/-- A non-carry record is a final disposition on the exact admitted old epoch and address.
It is not inferred from a fence, a proposal, or the installation of another owner. -/
theorem directDutySwitchExit {rules : Rules} {r : Runner rules} {n m fence old : Nat}
    {key : EscalationKey} {duty : DutyId} {record : NativeDutyDrain.Disposition}
    (fenced : DutyFenceAt r key.issue old fence) (late : n ≤ m) (during : fence < m)
    (taken : r.event m = .dutyDrain key.issue old duty.native record)
    (same : record.debt.key = key)
    (clock : DutyClock (r.state n) duty = some (record.debt.since, record.debt.deadline))
    (final : record.conclusion ≠ .carry)
    (noSuccessor : (r.state m).native.dutyDrain.successors (key.issue, old, duty.native) = none) :
    DutyModeDispositionAt r n key duty old fence := by
  obtain ⟨canRecord, recorded⟩ := dutyRecordEdge (r.nativeStepAt m _ taken (by intro _ h; cases h))
  obtain ⟨_, _, epoch, clean, target, draining, _⟩ := canRecord
  refine ⟨fenced, m, late, during, ⟨epoch, target, draining⟩, record, taken, same, clock,
    Or.inl ⟨final, ⟨clean, ?_⟩, ?_⟩⟩
  · rw [recorded]
    cases shape : record.conclusion <;> simp_all [NativeDutyDrain.State.record, put]
  · rw [recorded]
    cases shape : record.conclusion <;> simp_all [NativeDutyDrain.State.record]

/-- Writing a carry only records its proposal. The final disposition and installed successor
are still absent when they were absent before that edge. -/
theorem carryProposalIsNotInstallation {rules : Rules} {s t : RuleRunner.State} {p issue old native record}
    (step : RuleRunner.Step rules s p (.dutyDrain issue old native record) t)
    (carry : record.conclusion = .carry) :
    t.native.dutyDrain.proposals (issue, old, native) = some record ∧
    t.native.dutyDrain.dispositions = s.native.dutyDrain.dispositions ∧
    t.native.dutyDrain.successors = s.native.dutyDrain.successors := by
  rw [(dutyRecordEdge step).2]
  simp [NativeDutyDrain.State.record, carry, put]

#print axioms directDutySwitchExit
#print axioms carryProposalIsNotInstallation

end Engine.V7.Contracts.Proofs.R9ADelivery
