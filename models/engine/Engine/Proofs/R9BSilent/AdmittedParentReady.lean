import Engine.Proofs.R9BSilent.ParentQuiet
import Engine.Proofs.R9BSilent.ParentSettlement
import Engine.Proofs.R9BSilent.ParentCancellation
import Engine.Proofs.R9BSilent.AdmittedTypedCoverage

namespace Engine.V7.Contracts.Proofs.R9BSilent

open Engine.V6 TimedFleet

/-- A frozen parent row is eventually always ready: the same choice either
stays current or has a lasting decision or the exact stale-choice cancellation. -/
theorem frozenParentEventuallyReady (r : Runner Original) (boot : Boots r) (dispatch : DispatchService r)
    (limits : Limits) (config : ∀ k, (r.state k).native.limits = some limits)
    (fence issue : Nat) (key : ParentDutyKey) (debt : NativeDutyDrain.Debt)
    (eligible : NativeDutyDrain.eligible (timed (r.state fence)) issue (.parent key) = some debt)
    (mode : ∀ m ≥ fence+1, (r.state m).keepsMode (timed (r.state m))) :
    ∃ ready ≥ fence+1, ∀ m ≥ ready, key.current (world (r.state m)) ∨
      (fleet (r.state m)).engine.decisions key ≠ none ∨ (fleet (r.state m)).engine.cancelledChoices key ≠ none := by
  classical
  by_cases settled : ∃ k ≥ fence+1, (fleet (r.state k)).engine.decisions key ≠ none ∨
      (fleet (r.state k)).engine.cancelledChoices key ≠ none
  · obtain ⟨k, later, resolved⟩ := settled
    exact ⟨k, later, fun m after => Or.inr (parentChoiceSettlementPersists r k m key after resolved)⟩
  by_cases alwaysCurrent : ∃ k ≥ fence+1, ∀ m ≥ k, key.current (world (r.state m))
  · obtain ⟨k, later, stays⟩ := alwaysCurrent
    exact ⟨k, later, fun m after => Or.inl (stays m after)⟩
  have stale : ∀ j ≥ fence+1, ∃ m ≥ j, ¬ key.current (world (r.state m)) := by
    intro j later
    apply Classical.byContradiction
    intro absent
    exact alwaysCurrent ⟨j, later, fun m after => Classical.byContradiction (fun invalid => absent ⟨m, after, invalid⟩)⟩
  have quiet := recurringParentStalenessHasQuietSamples r limits config (fence+1) key stale
  obtain ⟨m, later, _, selected⟩ := staleParentChoiceSelectsCancellation r dispatch (fence+1) key (by
    intro j after
    obtain ⟨k, lower, invalid, clear⟩ := quiet j after
    have past := Nat.le_trans after lower
    have source := frozenParentSourceKeepsExactDebt r fence k issue key debt eligible (by omega)
    have received : ((fleet (r.state k)).engine.owed key).isSome := by
      change ((fleet (r.state k)).engine.owed key).map _ = some debt at source
      cases row : (fleet (r.state k)).engine.owed key with
      | none => rw [row] at source; cases source
      | some found => rfl
    have undecided : (fleet (r.state k)).engine.decisions key = none :=
      Classical.byContradiction fun known => settled ⟨k, past, Or.inl known⟩
    have unapplied : (fleet (r.state k)).engine.parentEffects key = none :=
      Classical.byContradiction fun known => (appliedParentChoiceHasDecision r boot k key known) undecided
    have uncancelled : (fleet (r.state k)).engine.cancelledChoices key = none :=
      Classical.byContradiction fun known => settled ⟨k, past, Or.inr known⟩
    exact ⟨k, lower, .staleRun, received, invalid, invalid, unapplied, uncancelled, clear, mode k past⟩)
  obtain ⟨reason, _, saved⟩ := selectedParentCancellationRecordsReason r m key selected
  exact (settled ⟨m+1, Nat.le_trans later (Nat.le_succ _), Or.inr (by rw [saved]; intro bad; cases bad)⟩).elim

/-- A surviving A2 drain has finite typed coverage without a parent-availability
callback, even if the child of an old parent choice moves or takes a slot. -/
theorem survivingA2DrainEventuallyCoversTyped (r : Runner Original) (boot : Boots r) (dispatch : DispatchService r)
    (limits : Limits) (config : ∀ m, (r.state m).native.limits = some limits)
    (fence issue epoch : Nat) (row : Issue)
    (seen : (world (r.state fence)).dispatch.issues issue = some row) (rowEpoch : row.modeEpoch = epoch)
    (active : ((r.state fence).native.drain.ledger (timed (r.state fence)) issue).phase = .active .a2)
    (stamped : ((r.state fence).native.drain.ledger (timed (r.state fence)) issue).epoch = epoch)
    (fenced : Outbox.FenceLabel (r.state fence) (r.event fence) issue .a1)
    (draining : ∀ m ≥ fence+1, IssueDrainPhase (r.state m) issue .a2 .a1 ∧
      ((r.state m).native.drain.ledger (timed (r.state m)) issue).epoch = epoch + 1)
    (present : ∀ m ≥ fence+1, (timed (r.state m)).current (row.key issue))
    (mode : ∀ m ≥ fence+1, (r.state m).keepsMode (timed (r.state m))) :
    ∃ k ≥ fence+1, ∀ m ≥ k, (r.state m).native.dutyDrain.covered (timed (r.state m)) issue .a2 epoch := by
  apply survivingA2DrainGetsTypedCoverage r boot dispatch limits config fence issue epoch row seen rowEpoch
    active stamped fenced draining present mode
  exact fun key debt eligible => frozenParentEventuallyReady r boot dispatch limits config fence issue key debt eligible mode

#print axioms frozenParentEventuallyReady
#print axioms survivingA2DrainEventuallyCoversTyped

end Engine.V7.Contracts.Proofs.R9BSilent
