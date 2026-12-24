import Engine.Proofs.R9BSilent.TypedWindow

namespace Engine.V7.Contracts.Proofs.R9BSilent

open Engine.V6 TimedFleet

/-- The real fence records the exact native debt, with the original work
clock, old nudge, run, and admitted reservation required by SilentDutyCutover. -/
theorem workFenceRecordsExactDebt (r : Runner Original) (boot : Boots r) (limits : Limits)
    (config : ∀ m, (r.state m).native.limits = some limits) (fence id : Nat) (owed : OwedRecord)
    (stored : (world (r.state fence)).dispatch.obligations id = some owed)
    (pending : (world (r.state fence)).dispatch.decided id = none)
    (current : (timed (r.state fence)).current owed.key)
    (native : RuleRunner.nativeDeciderOwns (r.state fence).native.drain (timed (r.state fence)) owed.key)
    (held : (fleet (r.state fence)).hasAdmittedSlot owed.key)
    (fenced : Outbox.FenceLabel (r.state fence) (r.event fence) owed.key.issue .a1) :
    ∃ epoch res debt, DutyFenceAt r owed.key.issue epoch fence ∧
      CutoverRunAt (r.state fence) owed.key epoch res ∧
      (r.state (fence + 1)).native.dutyDrain.snapshots (owed.key.issue, epoch, .work id) = some debt ∧
      debt.key = owed.key ∧ debt.since = owed.since ∧ debt.deadline = owed.deadline ∧
      debt.nudged = (world (r.state fence)).daemon.nudged id := by
  obtain ⟨row, visible, sameRun, _, active, generation⟩ := native
  obtain ⟨res, occupied, belongs, _⟩ := held
  let debt : NativeDutyDrain.Debt := ⟨owed.key, owed.since, owed.deadline, (world (r.state fence)).daemon.nudged id⟩
  have source : NativeDutyDrain.source (timed (r.state fence)) (.work id) = some debt := by
    change ((world (r.state fence)).dispatch.obligations id).map _ = some debt
    rw [stored]
    rfl
  have eligible := NativeDutyDrain.eligibleOfSource source (show debt.key.issue = owed.key.issue from rfl)
    current (show NativeDuties.Open (timed (r.state fence)) debt.key (.work id) from ⟨owed, stored, rfl, pending⟩)
  refine ⟨row.modeEpoch, res, debt, ⟨active, generation, .a1, fenced⟩,
    ⟨⟨row, visible, sameRun.symm, rfl⟩, occupied, belongs⟩, ?_, rfl, rfl, rfl, rfl⟩
  exact (typedSnapshotAtWorkFence r boot limits config fence owed.key.issue row.modeEpoch row visible rfl
    active generation fenced (.work id)).trans eligible

#print axioms workFenceRecordsExactDebt

end Engine.V7.Contracts.Proofs.R9BSilent
