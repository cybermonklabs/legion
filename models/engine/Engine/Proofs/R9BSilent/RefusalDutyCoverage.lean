import Engine.Proofs.R9BSilent.PeripheralTypedSources
import Engine.Proofs.R9BSilent.TypedWindow
import Engine.Proofs.R9ADelivery.RefusalClock

namespace Engine.V7.Contracts.Proofs.R9BSilent

open Engine.V6 TimedFleet

/-- A frozen refusal duty uses the unchanged clock row of its own awaited
reply. A later response may handle it, but cannot change the carried clock. -/
theorem frozenRefusalDutyAdmitsExactDisposition (r : Runner Original) (boot : Boots r) (limits : Limits)
    (config : ∀ k, (r.state k).native.limits = some limits) (fence issue epoch : Nat) (id : RefusalAddress)
    (row : Issue) (seen : (world (r.state fence)).dispatch.issues issue = some row) (rowEpoch : row.modeEpoch = epoch)
    (active : ((r.state fence).native.drain.ledger (timed (r.state fence)) issue).phase = .active .a2)
    (stamped : ((r.state fence).native.drain.ledger (timed (r.state fence)) issue).epoch = epoch)
    (fenced : Outbox.FenceLabel (r.state fence) (r.event fence) issue .a1)
    (draining : ∀ k ≥ fence+1, IssueDrainPhase (r.state k) issue .a2 .a1)
    (m : Nat) (later : fence+1 ≤ m) (debt : NativeDutyDrain.Debt) (current : (timed (r.state m)).current (row.key issue))
    (snapshot : (r.state m).native.dutyDrain.snapshots (issue, epoch, .refusal id) = some debt) :
    (∃ record, NativeDutyDrain.CanRecord (r.state m).native.dutyDrain (timed (r.state m)) issue .a2 epoch (.refusal id) record) ∧
    ∀ record, NativeDutyDrain.CanRecord (r.state m).native.dutyDrain (timed (r.state m)) issue .a2 epoch (.refusal id) record → record.debt = debt := by
  have origin := typedSnapshotAtWorkFence r boot limits config fence issue epoch row seen rowEpoch active stamped fenced (.refusal id)
  have still := typedSnapshotStaysInDrain r limits config (fence+1) issue epoch .a2 .a1 draining m later (.refusal id)
  have eligible := (still.trans origin).symm.trans snapshot
  obtain ⟨source, scope, atFence, record, known, _, _⟩ := NativeDutyDrain.eligibleSource eligible
  obtain ⟨witness, visible, named, _⟩ := atFence
  rw [scope] at visible named
  have same := Option.some.inj (visible.symm.trans seen)
  subst witness
  have exactSource : NativeDutyDrain.source (timed (r.state m)) (.refusal id) = some debt := by
    have kept := R9ADelivery.refusalDutySourcePersists r boot fence m id record known (by omega)
    change ((timed (r.state m)).refusalDuties id).map _ = some debt
    change ((timed (r.state fence)).refusalDuties id).map _ = some debt at source
    rwa [kept, ← known]
  have cut : (r.state m).native.dutyDrain.cut (timed (r.state m)) issue .a2 epoch (.refusal id) = some debt :=
    (NativeDutyDrain.State.frozenCut (bootedTypedCutIsFrozen r boot m issue epoch)).trans snapshot
  exact exactRefusalDispositionAvailable _ _ issue epoch id debt cut exactSource scope (named.symm ▸ current)

#print axioms frozenRefusalDutyAdmitsExactDisposition

end Engine.V7.Contracts.Proofs.R9BSilent
