import Engine.Proofs.R9A.CurrentRunFrame

namespace Engine.V7.Contracts.Proofs.R9A

open Engine.V6 TimedFleet

private theorem fleetPreservesInput (s : RuleRunner.NativeState) (f t : TimedFleet.State) (e : TimedFleet.Event) :
    (s.captureFleet f e t).pendingInput = s.pendingInput := by
  unfold RuleRunner.NativeState.captureFleet
  split <;> rfl

private theorem gapPreservesInput (s : RuleRunner.NativeState) (f t : TimedFleet.State) (e : GapControls.Event) :
    (s.captureGap f e t).pendingInput = s.pendingInput := by
  unfold RuleRunner.NativeState.captureGap
  split
  · rfl
  · cases e <;> first | rfl | exact fleetPreservesInput _ _ _ _

private theorem stopFeedFromEdge {s t : RuleRunner.State} {p e stop}
    (step : RuleRunner.Step Original s p e t) (seen : t.native.pendingInput = some (.stopFeed stop)) :
    s.native.pendingInput = some (.stopFeed stop) ∨ e = .ingress (.stopFeed stop) := by
  cases step <;> try exact Or.inl seen <;> try contradiction
  case ingress =>
    cases ‹RuleRunner.Ingress› <;> cases Option.some.inj seen
    exact Or.inr rfl
  case releaseEndInput =>
    unfold RuleRunner.NativeState.recordReleaseEnd at seen
    split at seen <;> exact Or.inl seen
  all_goals
    first
    | solve | cases seen
    | exact Or.inl ((fleetPreservesInput _ _ _ _).symm.trans seen)
    | exact Or.inl ((gapPreservesInput _ _ _ _).symm.trans seen)

private theorem stopFeedHasIngress (r : Runner Original) (boot : Boots r) (n : Nat) (stop : StopReceipt)
    (buffered : (r.state n).native.pendingInput = some (.stopFeed stop)) :
    ∃ j < n, r.event j = .ingress (.stopFeed stop) := by
  induction n with
  | zero =>
    obtain ⟨_, _, _, _, _, empty⟩ := boot
    rw [empty] at buffered
    cases buffered
  | succ n old =>
    cases tag : r.senderEvent n with
    | some action =>
      rw [((r.senderMoveAt n action).mp tag).2.1] at buffered
      obtain ⟨j, before, input⟩ := old buffered
      exact ⟨j, Nat.lt_trans before (Nat.lt_succ_self _), input⟩
    | none =>
      have valid := r.valid n
      rw [tag] at valid
      have move : RuleRunner.Step Original (r.state n) (r.owner n) (r.event n) (r.state (n + 1)) :=
        by simpa only [Runner.policy, ite_self] using valid.1
      rcases stopFeedFromEdge move buffered with carried | added
      · obtain ⟨j, before, input⟩ := old carried
        exact ⟨j, Nat.lt_trans before (Nat.lt_succ_self _), input⟩
      · exact ⟨n, Nat.lt_succ_self _, added⟩

/-- Only a real, earlier Dispatch stop can feed the original controller.
The exact affected attempt is already obsolete at the application edge. -/
theorem appliedStopAlreadyInvalidates (r : Runner Original) (input : InputTrace) (boot : Boots r)
    (causal : CausalInputs r input) (n : Nat) (stop : StopReceipt) (a : Attempt)
    (seen : r.event n = .applyStop stop) (retires : NativeTiming.retires stop a) :
    ¬ (timed (r.state n)).current a.key := by
  have step := r.nativeStepAt n _ seen (by intro a no; cases no)
  have original : r.policy n = Original := by simp [Runner.policy]
  rw [original] at step
  obtain ⟨_, buffered, _, _⟩ := step.appliesStopReceipt
  obtain ⟨j, before, ingress⟩ := stopFeedHasIngress r boot n stop buffered
  obtain ⟨m, earlier, source⟩ := causal.2.2.1 j stop ingress
  obtain ⟨_, _, row, _, known, _, _, _, epoch⟩ := source
  obtain ⟨laterRow, read, enough⟩ := issueRunEpochNeverDecreases r (m + 1) stop.stopped.issue row known n (by omega)
  intro current
  obtain ⟨x, found, keyed, _⟩ := current
  have same : x = laterRow := Option.some.inj (found.symm.trans (retires.1.symm ▸ read))
  subst x
  have exactEpoch : a.key.epoch = laterRow.row.basis.epoch := congrArg EscalationKey.epoch keyed
  have bound : stop.newEpoch ≤ a.key.epoch := by
    rw [← epoch, exactEpoch]
    exact enough
  exact (Nat.not_lt_of_ge bound) retires.2

#print axioms appliedStopAlreadyInvalidates

end Engine.V7.Contracts.Proofs.R9A
