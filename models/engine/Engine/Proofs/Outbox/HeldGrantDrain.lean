import Engine.Proofs.Outbox.GrantDrainOrigin
import Engine.Proofs.Outbox.QueueEpoch

namespace Engine.V7.Contracts.Proofs.Outbox

open Engine.V6 TimedFleet
open OpaqueModeDrain (Mode)

private theorem fenceNotExit {s : RuleRunner.State} {e : RuleRunner.Event} {issue : IssueId} {target : Mode}
    (fence : FenceLabel s e issue target) : ¬ DrainExitLabel s e issue := by
  intro exit
  rcases fence with label | ⟨_, label⟩ <;>
    rcases exit with ⟨_, _, ended⟩ | ⟨_, ended⟩ | ⟨_, ⟨_, _, ended⟩ | ⟨_, ended⟩⟩ <;>
    cases label.symm.trans ended

private theorem queuedAtFenceUnchanged (r : Runner Original) (n i : Nat) (target : Mode)
    (fence : FenceLabel (r.state n) (r.event n) i target) :
    ((r.state (n+1)).native.drain.rows i).effects = ((r.state n).native.drain.rows i).effects := by
  have notExit := fenceNotExit fence
  rcases fence with label | ⟨_, label⟩
  · have step := r.nativeStepAt n _ label (by intro _ impossible; cases impossible)
    have policy : r.policy n = Original := by simp [Runner.policy]
    rw [policy] at step
    exact withoutCaptureFreezesQueue step rfl (by rwa [label] at notExit)
  · have step := r.nativeStepAt n _ label (by intro _ impossible; cases impossible)
    have policy : r.policy n = Original := by simp [Runner.policy]
    rw [policy] at step
    exact withoutCaptureFreezesQueue step rfl (by rwa [label] at notExit)

theorem permanentDrainHasFrozenQueue (r : Runner Original) (limits : Limits)
    (configured : ∀ n, (r.state n).native.limits = some limits) (res : Admission.Reservation)
    {id fence epoch : Nat} {old target : Mode} (drain : PermanentGrantDrain r res id fence epoch old target) :
    ∀ m ≥ fence+1, ((r.state m).native.drain.rows res.key.issue).effects =
      ((r.state fence).native.drain.rows res.key.issue).effects := by
  intro m later
  exact (drainQueueStaysFrozen r limits configured (fence+1) res.key.issue
    (fun n after => ⟨old, target, drain.phase n after⟩) drain.noExit m later).trans
    (queuedAtFenceUnchanged r fence res.key.issue target drain.fenceLabel)

private theorem heldImpliesUnanswered {f : TimedFleet.State} {i id : Nat} (held : NativeDrain.HeldPendingGrant f i id) :
    f.fleet.grantReplies id = none := by
  obtain ⟨_, _, _, _, _, _, pending, _⟩ := held
  exact pending

private theorem heldDrainDispositionUnchanged (r : Runner Original) (boot : Boots r) (limits : Limits)
    (configured : (r.state 0).native.limits = some limits) (res : Admission.Reservation)
    {id fence epoch : Nat} {old target : Mode} (drain : PermanentGrantDrain r res id fence epoch old target) (generation : Nat) :
    ∀ m ≥ fence+1, ((r.state m).native.drain.rows res.key.issue).dispositions (.admissionGrant generation, id) =
      ((r.state fence).native.drain.rows res.key.issue).dispositions (.admissionGrant generation, id) := by
  intro m later
  obtain ⟨steps, rfl⟩ := Nat.exists_eq_add_of_le later
  clear later
  induction steps with
  | zero =>
    exact heldGrantKeepsDisposition r boot limits configured fence res.key.issue id generation drain.heldAtFence
      (heldImpliesUnanswered drain.heldAtFence) (fenceNotExit drain.fenceLabel)
  | succ k ih =>
    let n := fence+1+k
    have past : fence+1 ≤ n := by dsimp [n]; omega
    have held := drain.held n past
    exact (heldGrantKeepsDisposition r boot limits configured n res.key.issue id generation held
      (heldImpliesUnanswered held) (drain.noExit n past)).trans ih

theorem permanentDrainOffersGrantHandover (r : Runner Original) (boot : Boots r) (limits : Limits)
    (configured : ∀ n, (r.state n).native.limits = some limits) (res : Admission.Reservation)
    {id fence epoch : Nat} {old target : Mode} (drain : PermanentGrantDrain r res id fence epoch old target) :
    ∀ m ≥ fence+1, (r.state m).native.drain.canHandoverGrant (timed (r.state m)) res.key.issue (epoch+1) id := by
  intro m past
  obtain ⟨row, effect, found, fenceStamp, installed⟩ := drain.stampAtFence
  have current := drain.epochAt m past
  have frozen := permanentDrainHasFrozenQueue r limits configured res drain m past
  have addr : (r.state m).native.drain.oldGrantAddr (timed (r.state m)) res.key.issue id =
      (.admissionGrant row.modeEpoch, id) := by
    unfold NativeDrain.State.oldGrantAddr
    rw [current, ← fenceStamp, Nat.add_sub_cancel]
  have unused := grantReceiptAbsent r boot limits (configured 0) m res.key.issue id row.modeEpoch
    (heldImpliesUnanswered (drain.held m past))
  have preserved := heldDrainDispositionUnchanged r boot limits (configured 0) res drain row.modeEpoch m past
  have fresh : ((r.state m).native.drain.rows res.key.issue).effects (.admissionGrant (epoch+1), id) = none := by
    rw [frozen]
    cases saved : ((r.state fence).native.drain.rows res.key.issue).effects (.admissionGrant (epoch+1), id) with
    | none => rfl
    | some impossible =>
      obtain ⟨same, actual, rowFound, bounded⟩ := nativeQueueEpochBound r boot limits (configured 0) fence res.key.issue _ _ saved
      have equal := Option.some.inj (rowFound.symm.trans found)
      subst actual
      have impossibleEpoch := same.grantEpoch (epoch+1) rfl
      rw [impossibleEpoch] at bounded
      omega
  refine ⟨drain.held m past, ?_, ?_, ?_, fresh⟩
  · rw [addr, frozen, installed.queued]
    intro impossible
    cases impossible
  · exact addr.symm ▸ unused
  · exact addr.symm ▸ (preserved.trans installed.undisposed)

#print axioms permanentDrainHasFrozenQueue
#print axioms permanentDrainOffersGrantHandover

/-- The actual compare-and-set at the birth of a permanent held todo grant
drain uses the old row's mode and the exact next epoch. -/
theorem permanentTodoGrantFence (r : Runner Original) (limits : Limits)
    (config : ∀ n, (r.state n).native.limits = some limits) (res : Admission.Reservation)
    {id fence epoch : Nat} {old target : Mode} (drain : PermanentGrantDrain r res id fence epoch old target) :
    ∃ row, (world (r.state fence)).dispatch.issues res.key.issue = some row ∧
      row.row.status = .todo ∧ row.modeEpoch+1 = epoch ∧
      IssueFenceAt r res.key.issue row.modeEpoch fence old target := by
  obtain ⟨row, found, todo⟩ := drain.todoBefore
  obtain ⟨stampRow, _, visible, stamp, window⟩ := drain.stampAtFence
  have same := Option.some.inj (visible.symm.trans found)
  subst stampRow
  exact ⟨row, found, todo, stamp,
    fenceUsesExactOldMode r fence res.key.issue old target (config fence) drain.fenceLabel
      (drain.phase (fence+1) (Nat.le_refl _)),
    window.epoch.trans window.rowEpoch.symm, drain.fenceLabel⟩

#print axioms permanentTodoGrantFence

end Engine.V7.Contracts.Proofs.Outbox
