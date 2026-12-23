import Engine.Proofs.Outbox.WorkReceipts

namespace Engine.V7.Contracts.Proofs.R9ARecovery

open Engine.V6 TimedFleet

/-- Native receipts have an actual captured consumer. A sender observation,
a disposition, or a later compare-and-set does not create one. -/
theorem capturedReceiptHasActualConsumer (r : Runner Original) (boot : Boots r) (limits : Limits)
    (configured : (r.state 0).native.limits = some limits) (n issue : Nat) (address : NativeDrain.Addr)
    (saved : ((r.state n).native.drain.rows issue).receipts address ≠ none) :
    ∃ m < n, ∃ event, (r.event m).capturedFleet = some event ∧
      NativeDrain.captureCommit (timed (r.state m)) (timed (r.state (m+1))) event issue address = true := by
  induction n with
  | zero =>
    obtain ⟨_, _, _, _, _, blank⟩ := boot
    exact (saved (congrArg (fun s : RuleRunner.NativeState => (s.drain.rows issue).receipts address) blank)).elim
  | succ n previous =>
    by_cases old : ((r.state n).native.drain.rows issue).receipts address ≠ none
    · obtain ⟨m, earlier, event, label, capture⟩ := previous old
      exact ⟨m, Nat.lt_succ_of_lt earlier, event, label, capture⟩
    · have absent : ((r.state n).native.drain.rows issue).receipts address = none := Classical.byContradiction old
      cases sender : r.senderEvent n with
      | some action => exact (saved (by rw [((r.senderMoveAt n action).mp sender).2.1]; exact absent)).elim
      | none =>
        have valid := r.valid n
        rw [sender] at valid
        have move : RuleRunner.Step Original (r.state n) (r.owner n) (r.event n) (r.state (n+1)) := by
          simpa [Runner.policy] using valid.1
        cases observed : (r.event n).capturedFleet with
        | none => exact (saved (by rw [Outbox.uncapturedKeepsReceipts move observed issue]; exact absent)).elim
        | some event =>
          have cfg : (r.state n).native.limits.isSome = true := by rw [r.configurationIsImmutable, configured]; rfl
          cases captured : NativeDrain.captureCommit (timed (r.state n)) (timed (r.state (n+1))) event issue address with
          | false =>
            apply False.elim
            apply saved
            rw [(move.captureEdge cfg observed).2.1]
            simpa [NativeDrain.State.afterFleet, captured] using absent
          | true => exact ⟨n, Nat.lt_succ_self _, event, observed, captured⟩

/-- A start's native receipt records the send of its very own ID. -/
theorem startReceiptHasActualSend (r : Runner Original) (boot : Boots r) (limits : Limits)
    (configured : (r.state 0).native.limits = some limits) (n issue id : Nat)
    (saved : ((r.state n).native.drain.rows issue).receipts (.start,id) ≠ none) :
    ∃ m < n, (r.event m).capturedFleet = some (.send id) ∧ (timed (r.state (m+1))).sent id = some () := by
  obtain ⟨m, earlier, event, label, consumer⟩ := capturedReceiptHasActualConsumer r boot limits configured n issue (.start,id) saved
  cases event <;> try contradiction
  case send actual =>
    have which : actual = id ∧ (timed (r.state (m+1))).sent id = some () := by
      change (decide (actual = id ∧ (timed (r.state (m+1))).sent id = some ()) && _) = true at consumer
      exact of_decide_eq_true (Bool.and_eq_true_iff.mp consumer).1
    subst actual
    exact ⟨m, earlier, label, which.2⟩

/-- An execution-grant receipt comes from the actual connection, unlike a
start receipt which records only sending the ticket. -/
theorem executionReceiptHasActualConnection (r : Runner Original) (boot : Boots r) (limits : Limits)
    (configured : (r.state 0).native.limits = some limits) (n issue id : Nat)
    (saved : ((r.state n).native.drain.rows issue).receipts (.executionGrant,id) ≠ none) :
    ∃ m < n, (r.event m).capturedFleet = some (.connected id) := by
  obtain ⟨m, earlier, event, label, consumer⟩ := capturedReceiptHasActualConsumer r boot limits configured n issue (.executionGrant,id) saved
  cases event <;> try contradiction
  case connected actual =>
    have which : actual = id ∧ (timed (r.state (m+1))).results id = some (.running (timed (r.state m)).now) := by
      change (decide (actual = id ∧ (timed (r.state (m+1))).results id = some (.running (timed (r.state m)).now)) && _) = true at consumer
      exact of_decide_eq_true (Bool.and_eq_true_iff.mp consumer).1
    obtain ⟨rfl, _⟩ := which
    exact ⟨m, earlier, label⟩

#print axioms capturedReceiptHasActualConsumer
#print axioms startReceiptHasActualSend
#print axioms executionReceiptHasActualConnection

end Engine.V7.Contracts.Proofs.R9ARecovery
