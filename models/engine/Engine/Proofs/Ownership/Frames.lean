import Engine.Contracts

namespace Engine.V7.Contracts.Ownership

open Engine.V6 TimedFleet

private theorem policyOriginal (r : Runner Original) (n : Nat) : r.policy n = Original := by
  simp [Runner.policy]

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

#print axioms retrySafe
#print axioms replaySnapshot

end Engine.V7.Contracts.Ownership
