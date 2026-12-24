import Engine.Proofs.R9BSilent.WorkDutyCoverage
import Engine.Proofs.R9BSilent.RefusalDutyCoverage
import Engine.Proofs.R9BSilent.ParentDutyCoverage

namespace Engine.V7.Contracts.Proofs.R9BSilent

open Engine.V6 TimedFleet

/-- Work and refusal rows keep their exact captured debt throughout the
same live A2 drain. A parent row uses the same clock too, but may first
need Dispatch to cancel its stale child choice. -/
theorem survivingA2DrainGetsTypedCoverage (r : Runner Original) (boot : Boots r) (dispatch : DispatchService r)
    (limits : Limits) (config : ∀ m, (r.state m).native.limits = some limits)
    (fence issue epoch : Nat) (row : Issue)
    (seen : (world (r.state fence)).dispatch.issues issue = some row) (rowEpoch : row.modeEpoch = epoch)
    (active : ((r.state fence).native.drain.ledger (timed (r.state fence)) issue).phase = .active .a2)
    (stamped : ((r.state fence).native.drain.ledger (timed (r.state fence)) issue).epoch = epoch)
    (fenced : Outbox.FenceLabel (r.state fence) (r.event fence) issue .a1)
    (draining : ∀ m ≥ fence+1, IssueDrainPhase (r.state m) issue .a2 .a1 ∧
      ((r.state m).native.drain.ledger (timed (r.state m)) issue).epoch = epoch + 1)
    (present : ∀ m ≥ fence+1, (timed (r.state m)).current (row.key issue))
    (mode : ∀ m ≥ fence+1, (r.state m).keepsMode (timed (r.state m)))
    (parents : ∀ id debt, NativeDutyDrain.eligible (timed (r.state fence)) issue (.parent id) = some debt →
      ∃ ready ≥ fence+1, ∀ m ≥ ready,
        id.current (world (r.state m)) ∨ (fleet (r.state m)).engine.decisions id ≠ none ∨
          (fleet (r.state m)).engine.cancelledChoices id ≠ none) :
    ∃ k ≥ fence+1, ∀ m ≥ k, (r.state m).native.dutyDrain.covered (timed (r.state m)) issue .a2 epoch := by
  apply typedDrainGetsFiniteCoverage r boot dispatch limits config fence issue epoch row seen rowEpoch active stamped fenced draining mode
  intro duty debt snapshot
  have pendingSource : ∀ m ≥ fence+1, (r.state m).native.dutyDrain.snapshots (issue, epoch, duty) = some debt := by
    intro m after
    exact (typedSnapshotStaysInDrain r limits config (fence+1) issue epoch .a2 .a1
      (fun k h => (draining k h).1) m after duty).trans snapshot
  cases duty with
  | work id =>
    have facts (m : Nat) (after : fence+1 ≤ m) := frozenWorkDutyAdmitsExactDisposition r boot limits config
      fence issue epoch id row seen rowEpoch active stamped fenced (fun k h => (draining k h).1) present
      debt m after (pendingSource m after)
    exact ⟨fun m after => (facts m after).2, fence+1, Nat.le_refl _, fun m after => (facts m after).1⟩
  | refusal id =>
    have facts (m : Nat) (after : fence+1 ≤ m) := frozenRefusalDutyAdmitsExactDisposition r boot limits config
      fence issue epoch id row seen rowEpoch active stamped fenced (fun k h => (draining k h).1) m after debt
      (present m after) (pendingSource m after)
    exact ⟨fun m after => (facts m after).2, fence+1, Nat.le_refl _, fun m after => (facts m after).1⟩
  | parent id =>
    have first := typedSnapshotAtWorkFence r boot limits config fence issue epoch row seen rowEpoch active stamped fenced (.parent id)
    have eligible := first.symm.trans snapshot
    obtain ⟨_, scope, oldCurrent, _⟩ := NativeDutyDrain.eligibleSource eligible
    obtain ⟨oldRow, found, names, _⟩ := oldCurrent
    rw [scope] at found names
    have exactRow := Option.some.inj (found.symm.trans seen)
    subst oldRow
    have cut (m : Nat) (after : fence+1 ≤ m) :
        (r.state m).native.dutyDrain.cut (timed (r.state m)) issue .a2 epoch (.parent id) = some debt :=
      (NativeDutyDrain.State.frozenCut (bootedTypedCutIsFrozen r boot m issue epoch)).trans (pendingSource m after)
    refine ⟨?_, ?_⟩
    · intro m after record permitted
      have fixed := frozenParentSourceKeepsExactDebt r fence m issue id debt eligible (by omega)
      cases permitted with
      | handled _ found _ | cancelled _ found _ => exact Option.some.inj (found.symm.trans (cut m after))
      | carry _ _ _ available _ => exact Option.some.inj ((NativeDutyDrain.eligibleSource available).1.symm.trans fixed)
    · obtain ⟨ready, atReady, settled⟩ := parents id debt eligible
      refine ⟨ready, atReady, fun m later => ?_⟩
      have after := Nat.le_trans atReady later
      have current : (timed (r.state m)).current debt.key := by rw [names]; exact present m after
      exact (frozenParentDutyAdmitsExactDisposition r fence m issue epoch id debt eligible (by omega) (cut m after)
        current (settled m later)).1

#print axioms survivingA2DrainGetsTypedCoverage

end Engine.V7.Contracts.Proofs.R9BSilent
