import Engine.Proofs.R9BSilent.PeripheralTypedSources
import Engine.Proofs.R9ADelivery.ParentClock

namespace Engine.V7.Contracts.Proofs.R9BSilent

open Engine.V6 TimedFleet

private theorem parentSourceReadsClock (s : RuleRunner.State) (id : ParentDutyKey) :
    NativeDutyDrain.source (timed s) (.parent id) = (DutyClock s (.parent id)).map
      (fun clock => (⟨id.parent, clock.1, clock.2, none⟩ : NativeDutyDrain.Debt)) := by
  change ((fleet s).engine.owed id).map _ = (((fleet s).engine.owed id).map _).map _
  cases (fleet s).engine.owed id <;> rfl

/-- Changing the child does not change the parent clock already captured
at the fence. This lets the same frozen row be handled, cancelled or carried. -/
theorem frozenParentSourceKeepsExactDebt (r : Runner Original) (boot : Boots r) (fence m issue : Nat)
    (id : ParentDutyKey) (debt : NativeDutyDrain.Debt)
    (eligible : NativeDutyDrain.eligible (timed (r.state fence)) issue (.parent id) = some debt)
    (later : fence ≤ m) : NativeDutyDrain.source (timed (r.state m)) (.parent id) = some debt := by
  obtain ⟨source, _, _, opened⟩ := NativeDutyDrain.eligibleSource eligible
  rw [parentSourceReadsClock, R9ADelivery.parentDutyClockPersists r boot fence m debt.key (.parent id) opened later]
  exact (parentSourceReadsClock (r.state fence) id).symm.trans source

/-- Once the stale child's exact cancellation is recorded (or the parent
operation stayed open or completed), the original parent row is dispositionable. -/
theorem frozenParentDutyAdmitsExactDisposition (r : Runner Original) (boot : Boots r) (fence m issue epoch : Nat)
    (id : ParentDutyKey) (debt : NativeDutyDrain.Debt)
    (eligible : NativeDutyDrain.eligible (timed (r.state fence)) issue (.parent id) = some debt)
    (later : fence ≤ m)
    (cut : (r.state m).native.dutyDrain.cut (timed (r.state m)) issue .a2 epoch (.parent id) = some debt)
    (current : (timed (r.state m)).current debt.key)
    (state : id.current (world (r.state m)) ∨ (fleet (r.state m)).engine.decisions id ≠ none ∨
      (fleet (r.state m)).engine.cancelledChoices id ≠ none) :
    (∃ record, NativeDutyDrain.CanRecord (r.state m).native.dutyDrain (timed (r.state m)) issue .a2 epoch (.parent id) record) ∧
    ∀ record, NativeDutyDrain.CanRecord (r.state m).native.dutyDrain (timed (r.state m)) issue .a2 epoch (.parent id) record →
      record.debt = debt :=
  exactParentDispositionAvailable _ _ issue epoch id debt cut
    (frozenParentSourceKeepsExactDebt r boot fence m issue id debt eligible later)
    (NativeDutyDrain.eligibleSource eligible).2.1 current state

#print axioms frozenParentSourceKeepsExactDebt
#print axioms frozenParentDutyAdmitsExactDisposition

end Engine.V7.Contracts.Proofs.R9BSilent
