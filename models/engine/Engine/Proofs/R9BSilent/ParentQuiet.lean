import Engine.Proofs.R9.QuietSample

namespace Engine.V7.Contracts.Proofs.R9BSilent

open Engine.V6 TimedFleet

private theorem quietStepChangesWorld {s t : RuleRunner.State} {p e}
    (move : RuleRunner.Step Original s p e t) (quiet : s.native.pendingInput = none) :
    t.native.pendingInput = none ∨ world t = world s := by
  cases move <;> try exact Or.inl quiet <;> try exact Or.inl rfl <;> try exact Or.inr rfl
  case mode =>
    left
    unfold RuleRunner.NativeState.afterAttachedMode
    split <;> exact quiet
  case gap =>
    left
    unfold RuleRunner.NativeState.captureGap
    split <;> try exact quiet
    cases ‹GapControls.Event› <;> exact quiet
  case releaseEndInput =>
    left
    unfold RuleRunner.NativeState.recordReleaseEnd
    split <;> exact quiet

private theorem parentExpirySample (r : Runner Original) (limits : Limits)
    (configured : ∀ n, (r.state n).native.limits = some limits) (m : Nat)
    (key : ParentDutyKey) (present : key.current (world (r.state m)))
    (stale : ¬ key.current (world (r.state (m+1)))) :
    (r.state (m+1)).native.pendingInput = none := by
  cases buffered : (r.state m).native.pendingInput with
  | some input =>
    have handles := r.originalHandlesBuffered m (configured m) buffered
    have move := r.nativeStepAt m (r.event m) rfl (by
      intro action impossible
      rw [impossible] at handles
      cases input with
      | ready id => rcases handles with nope | nope | nope <;> cases nope
      | stopFeed receipt => cases handles)
    cases input with
    | ready id =>
      rcases handles with selected | selected | selected <;> rw [selected] at move <;> cases move <;> rfl
    | stopFeed receipt =>
      change r.event m = .applyStop receipt at handles
      rw [handles] at move
      cases move
      rfl
  | none =>
    have valid := r.valid m
    cases sender : r.senderEvent m with
    | some action => exact (stale (by rwa [((r.senderMoveAt m action).mp sender).2.1])).elim
    | none =>
      rw [sender] at valid
      rcases quietStepChangesWorld (by simpa only [Runner.policy, ite_self] using valid.1) buffered with quiet | same
      · exact quiet
      · exact (stale (same.symm ▸ present)).elim

private theorem firstStaleInInterval (r : Runner Original) (key : ParentDutyKey) (start length : Nat)
    (present : key.current (world (r.state start)))
    (lost : ¬ key.current (world (r.state (start + length)))) :
    ∃ j ≥ start, key.current (world (r.state j)) ∧ ¬ key.current (world (r.state (j+1))) := by
  induction length with
  | zero => exact (lost present).elim
  | succ len prior =>
    by_cases still : key.current (world (r.state (start + len)))
    · exact ⟨start + len, Nat.le_add_right .., still, lost⟩
    · exact prior still

/-- If a parent choice is stale arbitrarily far into a run, it is stale
on arbitrarily late quiet samples. Ingress alone cannot make it stale. -/
theorem recurringParentStalenessHasQuietSamples (r : Runner Original) (limits : Limits)
    (configured : ∀ n, (r.state n).native.limits = some limits) (n : Nat) (key : ParentDutyKey)
    (recurs : ∀ j ≥ n, ∃ m ≥ j, ¬ key.current (world (r.state m))) :
    ∀ j ≥ n, ∃ m ≥ j, ¬ key.current (world (r.state m)) ∧ (r.state m).native.pendingInput = none := by
  intro j past
  obtain ⟨k, since, quiet⟩ := R9.nextQuietSample r limits j configured
  by_cases present : key.current (world (r.state k))
  · obtain ⟨m, later, stale⟩ := recurs k (Nat.le_trans past since)
    obtain ⟨len, rfl⟩ := Nat.exists_eq_add_of_le later
    obtain ⟨edge, after, before, changed⟩ := firstStaleInInterval r key k len present stale
    exact ⟨edge+1, Nat.le_trans since (Nat.le_trans after (Nat.le_succ _)), changed,
      parentExpirySample r limits configured edge key before changed⟩
  · exact ⟨k, since, present, quiet⟩

#print axioms recurringParentStalenessHasQuietSamples

end Engine.V7.Contracts.Proofs.R9BSilent
