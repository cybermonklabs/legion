import Engine.Proofs.Outbox.WorkReceipts
import Engine.Proofs.R9.NativeRowProvenance
import Engine.Proofs.R9.NativeStampFrame

namespace Engine.V7.Contracts.Proofs.Outbox

open Engine.V6 TimedFleet

private theorem effectAtNextWithReceipt {r : Runner Original} (boot : Boots r) (n issue : Nat)
    (addr : NativeDrain.Addr) (stamp : Nat)
    (receipt : ((r.state n).native.drain.rows issue).receipts addr = some stamp) :
    ∃ effect, ((r.state n).native.drain.rows issue).effects addr = some effect ∧
      ((r.state (n+1)).native.drain.rows issue).effects addr = some effect := by
  cases saved : ((r.state n).native.drain.rows issue).effects addr with
  | none =>
    have impossible := (R9.nativeRowsHaveProvenance r boot n issue addr saved).1.symm.trans receipt
    cases impossible
  | some effect => exact ⟨effect, rfl, R9.queuedEffectPersists r n issue addr effect saved (n+1) (Nat.le_succ n)⟩

theorem receiptReadsQueuedEpoch (r : Runner Original) (boot : Boots r) (limits : Limits)
    (config : (r.state 0).native.limits = some limits) (n issue : Nat) (addr : NativeDrain.Addr) :
    ∀ effect stamp, ((r.state n).native.drain.rows issue).effects addr = some effect →
      ((r.state n).native.drain.rows issue).receipts addr = some stamp → stamp = effect.epoch := by
  induction n with
  | zero =>
    obtain ⟨_, _, _, _, _, blank⟩ := boot
    intro effect stamp absent _
    rw [blank] at absent
    cases absent
  | succ n ih =>
    intro effect stamp queued receipt
    have prior (found : ((r.state n).native.drain.rows issue).receipts addr = some stamp) : stamp = effect.epoch := by
      obtain ⟨before, seen, persists⟩ := effectAtNextWithReceipt boot n issue addr stamp found
      have same := Option.some.inj (persists.symm.trans queued)
      subst before
      exact ih effect stamp seen found
    cases sender : r.senderEvent n with
    | some action =>
      rw [((r.senderMoveAt n action).mp sender).2.1] at receipt
      exact prior receipt
    | none =>
      have valid := r.valid n
      rw [sender] at valid
      have step : RuleRunner.Step Original (r.state n) (r.owner n) (r.event n) (r.state (n+1)) :=
        by simpa only [Runner.policy, ite_self] using valid.1
      cases tag : (r.event n).capturedFleet with
      | none =>
        rw [uncapturedKeepsReceipts step tag issue] at receipt
        exact prior receipt
      | some event =>
        have enabled : (r.state n).native.limits.isSome = true := by rw [r.configurationIsImmutable, config]; rfl
        rw [(step.captureEdge enabled tag).2.1] at receipt
        change (if NativeDrain.captureCommit (timed (r.state n)) (timed (r.state (n+1))) event issue addr then
          (((r.state n).native.drain.rows issue).effects addr).map OpaqueModeDrain.Effect.epoch
          else ((r.state n).native.drain.rows issue).receipts addr) = some stamp at receipt
        split at receipt
        · cases before : ((r.state n).native.drain.rows issue).effects addr with
          | none => rw [before] at receipt; cases receipt
          | some saved =>
            rw [before] at receipt
            have same := Option.some.inj ((R9.queuedEffectPersists r n issue addr saved before (n+1) (Nat.le_succ n)).symm.trans queued)
            subst saved
            exact (Option.some.inj receipt).symm
        · exact prior receipt

theorem nativeReceiptPersists (r : Runner Original) (boot : Boots r) (limits : Limits)
    (config : (r.state 0).native.limits = some limits) (n issue : Nat) (addr : NativeDrain.Addr) (stamp : Nat)
    (saved : ((r.state n).native.drain.rows issue).receipts addr = some stamp) :
    ∀ m ≥ n, ((r.state m).native.drain.rows issue).receipts addr = some stamp := by
  intro m later
  obtain ⟨k, rfl⟩ := Nat.exists_eq_add_of_le later
  clear later
  induction k with
  | zero => exact saved
  | succ k ih =>
    let j := n+k
    change ((r.state (j+1)).native.drain.rows issue).receipts addr = some stamp
    cases sender : r.senderEvent j with
    | some a => rw [((r.senderMoveAt j a).mp sender).2.1]; exact ih
    | none =>
      have valid := r.valid j
      rw [sender] at valid
      have step : RuleRunner.Step Original (r.state j) (r.owner j) (r.event j) (r.state (j+1)) :=
        by simpa only [Runner.policy, ite_self] using valid.1
      cases captured : (r.event j).capturedFleet with
      | none => rwa [uncapturedKeepsReceipts step captured issue]
      | some e =>
        have enabled : (r.state j).native.limits.isSome = true := by rw [r.configurationIsImmutable, config]; rfl
        rw [(step.captureEdge enabled captured).2.1]
        change (if NativeDrain.captureCommit (timed (r.state j)) (timed (r.state (j+1))) e issue addr then
          (((r.state j).native.drain.rows issue).effects addr).map OpaqueModeDrain.Effect.epoch
          else ((r.state j).native.drain.rows issue).receipts addr) = some stamp
        split
        · obtain ⟨effect, known, _⟩ := effectAtNextWithReceipt boot j issue addr stamp ih
          have exactStamp := receiptReadsQueuedEpoch r boot limits config j issue addr effect stamp known ih
          simp [known, exactStamp]
        · exact ih

theorem nativeReceiptHasCapture (r : Runner Original) (boot : Boots r) (limits : Limits)
    (config : (r.state 0).native.limits = some limits) (n issue : Nat) (addr : NativeDrain.Addr)
    (stamp : Nat) (saved : ((r.state n).native.drain.rows issue).receipts addr = some stamp) :
    ∃ j < n, ∃ event effect,
      (r.event j).capturedFleet = some event ∧
      NativeDrain.captureCommit (timed (r.state j)) (timed (r.state (j+1))) event issue addr = true ∧
      ((r.state j).native.drain.rows issue).effects addr = some effect ∧ effect.epoch = stamp := by
  induction n with
  | zero =>
    obtain ⟨_, _, _, _, _, blank⟩ := boot
    rw [blank] at saved
    cases saved
  | succ n prior =>
    have earlier (found : ((r.state n).native.drain.rows issue).receipts addr = some stamp) := by
      obtain ⟨j, before, event, effect, label, taken, row, epoch⟩ := prior found
      exact (show ∃ j < n + 1, ∃ event effect,
          (r.event j).capturedFleet = some event ∧
          NativeDrain.captureCommit (timed (r.state j)) (timed (r.state (j+1))) event issue addr = true ∧
          ((r.state j).native.drain.rows issue).effects addr = some effect ∧ effect.epoch = stamp from
        ⟨j, Nat.lt_trans before (Nat.lt_succ_self _), event, effect, label, taken, row, epoch⟩)
    cases sender : r.senderEvent n with
    | some action =>
      rw [((r.senderMoveAt n action).mp sender).2.1] at saved
      exact earlier saved
    | none =>
      have valid := r.valid n
      rw [sender] at valid
      have step : RuleRunner.Step Original (r.state n) (r.owner n) (r.event n) (r.state (n+1)) :=
        by simpa only [Runner.policy, ite_self] using valid.1
      cases tag : (r.event n).capturedFleet with
      | none =>
        rw [uncapturedKeepsReceipts step tag issue] at saved
        exact earlier saved
      | some event =>
        have enabled : (r.state n).native.limits.isSome = true := by rw [r.configurationIsImmutable, config]; rfl
        rw [(step.captureEdge enabled tag).2.1] at saved
        change (if NativeDrain.captureCommit (timed (r.state n)) (timed (r.state (n+1))) event issue addr then
          (((r.state n).native.drain.rows issue).effects addr).map OpaqueModeDrain.Effect.epoch
          else ((r.state n).native.drain.rows issue).receipts addr) = some stamp at saved
        split at saved
        · rename_i taken
          cases row : ((r.state n).native.drain.rows issue).effects addr with
          | none => rw [row] at saved; cases saved
          | some effect =>
            rw [row] at saved
            exact ⟨n, Nat.lt_succ_self _, event, effect, tag, taken, row, Option.some.inj saved⟩
        · exact earlier saved

#print axioms nativeReceiptHasCapture
#print axioms nativeReceiptPersists
#print axioms receiptReadsQueuedEpoch

end Engine.V7.Contracts.Proofs.Outbox
