import Engine.Contracts

namespace Engine.V7.Contracts.Ownership

open Engine.V6 TimedFleet

private theorem replaceMerge {s t : RuleRunner.State} {p e}
    (move : RuleRunner.Step Original s p e t) (notMerge : ∀ m, e ≠ .merge m)
    (other : OpaqueMerge.State) :
    RuleRunner.Step Original { s with merge := other } p e { t with merge := other } := by
  cases move
  case fleet =>
    exact .fleet _ (by assumption) (by assumption) (by assumption)
      (RuleRunner.originalPermitsFleetEvent rfl _ _) (by assumption) (by assumption) (by assumption)
  case merge => exact (notMerge _ rfl).elim
  case mode => exact .mode _ (by assumption) (by assumption) (by assumption) (by assumption)
  case admission =>
    exact .admission _ (by assumption) (by assumption) (by assumption)
      (RuleRunner.originalPermitsFleetEvent rfl _ _) (by assumption) (by assumption) (by assumption)
  case gap =>
    refine .gap _ (by assumption) (by assumption) (by assumption) ?_ (by assumption) (by assumption)
    cases ‹GapControls.Event› <;> first | exact Or.inl rfl | trivial
  case request => exact .request _ (by assumption) (by assumption)
  case parent =>
    exact .parent _ (by assumption) (by assumption) (by assumption)
      (RuleRunner.originalPermitsFleetEvent rfl _ _) (by assumption) (by assumption)
  case ingress => exact .ingress _ _ (by assumption)
  case acceptReady =>
    exact .acceptReady _ _ _ _ (by assumption) (by assumption) (by assumption) (by assumption)
      (by assumption) (by assumption) (by assumption) (by assumption)
  case discardReady => exact .discardReady _ _ (by assumption) (by assumption)
  case applyStop => exact .applyStop _ _ (by assumption)
  case expireQueue =>
    exact .expireQueue { s with merge := other } _ _ (by assumption) (by assumption)
      (by assumption) (by assumption) (by assumption) (by assumption)
  case workerClock => exact .workerClock _ _ (by assumption) (by assumption) (by assumption)
  case workerDueSource => exact .workerDueSource _ (by assumption) (by assumption)
  case replaceSilent =>
    exact .replaceSilent { s with merge := other } _ _ _ _ _ (by assumption) (by assumption) (by assumption)
      (by assumption) (by assumption) (by assumption) (by assumption) (by assumption) (by assumption)
  case drain => exact .drain _ (by assumption) (by assumption) (by assumption)
  case dutyInput => exact .dutyInput _ (by assumption) (by assumption)
  case trainInput => exact .trainInput _ (by assumption) (by assumption)
  case duties => exact .duties _ (by assumption) (by assumption) (by assumption)
  case finalization => exact .finalization _ (by assumption) (by assumption) (by assumption)

private theorem policyOriginal (r : Runner Original) (n : Nat) : r.policy n = Original := by
  simp [Runner.policy]

theorem noGitRead (r : Runner Original) : NoGitRead r := by
  intro n _ notMerge other
  cases tag : r.senderEvent n with
  | some action => exact r.senderStepIgnoresGit n tag other
  | none =>
    have valid := r.valid n
    change ComposedStep (r.policy n) (r.state n) (r.sender n) (r.owner n)
      (r.event n) (r.senderEvent n) (r.state (n+1)) (r.sender (n+1)) at valid
    unfold Runner.stepWithMerge
    rw [tag] at valid ⊢
    change RuleRunner.Step (r.policy n) (r.state n) (r.owner n) (r.event n) (r.state (n+1)) ∧
      r.sender (n+1) = r.sender n ∧ _ at valid
    change RuleRunner.Step (r.policy n) { r.state n with merge := other } (r.owner n) (r.event n)
      { r.state (n+1) with merge := other } ∧ r.sender (n+1) = r.sender n ∧ _
    rw [policyOriginal] at valid ⊢
    exact ⟨replaceMerge valid.1 notMerge other, valid.2⟩

theorem retrySafe (r : Runner Original) : RetrySafe r := by
  intro n id label
  have step := r.nativeStepAt n _ label (by intro a bad; cases bad)
  rw [policyOriginal] at step
  obtain ⟨cursor, before, receipt, timeout, same⟩ := RuleRunner.requestRetryUsesUnansweredSameId step
  exact ⟨cursor, before, same.symm, receipt, timeout⟩

private theorem reconnectFrame {s t : RuleRunner.State} {p mark}
    (step : RuleRunner.Step Original s p (.gap (.reconnect mark)) t) :
    ∃ before after, s.gap = some before ∧ t.gap = some after ∧
      mark = before.published ∧ after.acknowledged = mark ∧ after.observed = GapControls.Snapshot.read s.fleet := by
  cases step
  cases ‹GapControls.Step _ _ _ _ _› with
  | reconnect _ => exact ⟨_, _, by assumption, rfl, rfl, rfl, rfl⟩
  | skipSnapshot mutant _ => cases mutant

theorem replaySnapshot (r : Runner Original) : ReplaySnapshot r := by
  intro n mark label
  have step := r.nativeStepAt n _ label (by intro a bad; cases bad)
  rw [policyOriginal] at step
  exact reconnectFrame step

#print axioms noGitRead
#print axioms retrySafe
#print axioms replaySnapshot

end Engine.V7.Contracts.Ownership
