import Engine.Proofs.Outbox.IssueBasis
import Engine.Proofs.R9BSilent.SilentReaderWindow
import Engine.Proofs.R9BSilent.ParentQuiet

namespace Engine.V7.Contracts.Proofs.R9BSilent

open Engine.V6 TimedFleet

private theorem quietStopBufferNamesIngress {s t : RuleRunner.State} {p e receipt}
    (move : RuleRunner.Step Original s p e t) (quiet : s.native.pendingInput = none)
    (saved : t.native.pendingInput = some (.stopFeed receipt)) : e = .ingress (.stopFeed receipt) := by
  have impossible (clear : t.native.pendingInput = none) : False := by rw [clear] at saved; cases saved
  cases move <;> try solve | exact (impossible quiet).elim | exact (impossible rfl).elim
  case ingress =>
    expose_names
    cases event with
    | ready id => cases saved
    | stopFeed stop =>
      change some (RuleRunner.Ingress.stopFeed stop) = some (.stopFeed receipt) at saved
      cases saved
      rfl
  all_goals
    apply False.elim
    apply impossible
    first
    | unfold RuleRunner.NativeState.afterAttachedMode; split <;> exact quiet
    | unfold RuleRunner.NativeState.captureGap; split <;>
        first | exact quiet | cases ‹GapControls.Event› <;> exact quiet
    | unfold RuleRunner.NativeState.recordReleaseEnd; split <;> exact quiet

private theorem bufferedStopNamesIngress (r : Runner Original) (boot : Boots r) (limits : Limits)
    (configured : ∀ k, (r.state k).native.limits = some limits) (n : Nat) (receipt : StopReceipt)
    (saved : (r.state n).native.pendingInput = some (.stopFeed receipt)) :
    ∃ ingress < n, r.event ingress = .ingress (.stopFeed receipt) := by
  cases n with
  | zero =>
    obtain ⟨_, _, _, _, _, blank⟩ := boot
    rw [blank] at saved
    cases saved
  | succ k =>
    cases buffer : (r.state k).native.pendingInput with
    | some input =>
      have clear := bufferedSampleIsConsumed r k limits (configured k) input buffer
      rw [clear] at saved
      cases saved
    | none =>
      have actual := r.valid k
      cases sender : r.senderEvent k with
      | some action =>
        rw [((r.senderMoveAt k action).mp sender).2.1, buffer] at saved
        cases saved
      | none =>
        rw [sender] at actual
        exact ⟨k, Nat.lt_succ_self _, quietStopBufferNamesIngress
          (by simpa only [Runner.policy, ite_self] using actual.1) buffer saved⟩

/-- Applying a causal stop feed cannot end an architect still current for
this run key. Dispatch already wrote a strictly newer run before ingress. -/
theorem currentReaderCannotEndByCausalStop (r : Runner Original) (input : InputTrace) (boot : Boots r)
    (causal : CausalInputs r input) (limits : Limits) (configured : ∀ k, (r.state k).native.limits = some limits)
    (n : Nat) (key : EscalationKey) (reader : SessionId) (receipt : StopReceipt)
    (current : (timed (r.state n)).current key)
    (running : (world (r.state n)).currentArchitect key reader)
    (selected : r.event n = .applyStop receipt) : (world (r.state (n+1))).currentArchitect key reader := by
  apply Classical.byContradiction
  intro lost
  have ended := R9ADelivery.architectLossEndsExactAttempt r boot n key reader running lost
  have native := r.nativeStepAt n _ selected (by intro _ impossible; cases impossible)
  have pinned : r.policy n = Original := by simp [Runner.policy]
  rw [pinned] at native
  obtain ⟨_, saved, applied, _⟩ := native.appliesStopReceipt
  have effect := NativeTiming.applyStopExactly (r.state n).fleet receipt reader ⟨key, .architect, .running⟩ running.2
  change (r.state (n+1)).fleet.fleet.engine.world.daemon.attempts reader = _ at ended
  rw [applied] at ended
  rw [ended] at effect
  split at effect <;> rename_i retired
  · obtain ⟨ingress, before, observed⟩ := bufferedStopNamesIngress r boot limits configured n receipt saved
    obtain ⟨m, earlier, _, _, row, _, wrote, _, _, _, newer⟩ := causal.2.2.1 ingress receipt observed
    obtain ⟨last, found, order⟩ := Outbox.issueRunEpochAdvances r (m+1) receipt.stopped.issue row wrote n (by omega)
    obtain ⟨active, known, equal, _⟩ := current
    have scope : key.issue = receipt.stopped.issue := retired.1
    rw [scope] at known
    have same := Option.some.inj (known.symm.trans found)
    subst last
    have installed := congrArg EscalationKey.epoch equal
    change key.epoch = active.row.basis.epoch at installed
    have older : key.epoch < receipt.newEpoch := retired.2
    omega
  · cases effect

#print axioms currentReaderCannotEndByCausalStop

end Engine.V7.Contracts.Proofs.R9BSilent
