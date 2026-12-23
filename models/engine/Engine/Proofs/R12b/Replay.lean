import Engine.Contracts

namespace Engine.V7.Proofs.R12b

open Engine.V6 Contracts TimedFleet

/-- The retry checks the cursor whose durable request has not been acknowledged. -/
theorem originalRetrySafe (r : Runner Original) : RetrySafe r := by
  intro n id taken
  obtain ⟨before, _, existing, _, move⟩ := r.requestMoveAt n taken
  have policy : (r.policy n).request = .original := by simp [Runner.policy]
  rw [policy] at move
  obtain ⟨unseen, expired, same⟩ := RequestTransport.originalRetryUsesUnansweredSameId move
  exact ⟨before, existing, same.symm, unseen, expired⟩

private theorem nativeReconnect {s t : RuleRunner.State} {p mark}
    (step : RuleRunner.Step Original s p (.gap (.reconnect mark)) t) :
    ∃ before after, s.gap = some before ∧ t.gap = some after ∧ mark = before.published ∧
      after.acknowledged = mark ∧ after.observed = GapControls.Snapshot.read s.fleet := by
  cases step with
  | gap tracked move _ _ _ _ =>
    cases move with
    | reconnect => exact ⟨_, _, tracked, rfl, rfl, rfl, rfl⟩
    | skipSnapshot => contradiction

/-- A reconnect reads the current Dispatch snapshot, not the stale cached view. -/
theorem originalReplaySnapshot (r : Runner Original) : ReplaySnapshot r := by
  intro n mark taken
  have step := r.valid n
  change ComposedStep (r.policy n) _ _ _ _ _ _ _ at step
  have policy : r.policy n = Original := by simp [Runner.policy]
  rw [policy, taken] at step
  cases tag : r.senderEvent n with
  | none =>
    rw [tag] at step
    exact nativeReconnect step.1
  | some action =>
    rw [tag] at step
    cases step.1

#print axioms originalRetrySafe
#print axioms originalReplaySnapshot

end Engine.V7.Proofs.R12b
