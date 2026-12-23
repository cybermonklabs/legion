import Engine.Contracts

namespace Engine.V7.Proofs.R12b

open Engine.V6 Contracts

private theorem originalReconnectRead {s t : RuleRunner.State} {p : Part} {mark : Nat}
    (edge : RuleRunner.Step Original s p (.gap (.reconnect mark)) t) :
    ∃ before after, s.gap = some before ∧ t.gap = some after ∧ mark = before.published ∧
      after.acknowledged = mark ∧ after.observed = GapControls.Snapshot.read (timed s) := by
  cases edge with
  | gap s tracked move _ _ _ _ =>
    cases move <;> first
      | exact ⟨_, _, tracked, rfl, rfl, rfl, rfl⟩
      | contradiction

/-- A reconnect on an original run installs Dispatch's current snapshot at
its exact publication mark. A sender action cannot stand in for this edge. -/
theorem originalReplaySnapshot (r : Runner Original) : ReplaySnapshot r := by
  intro n mark reconnect
  have valid := r.valid n
  have rule : r.policy n = Original := by simp [Runner.policy]
  rw [rule] at valid
  cases h : r.senderEvent n with
  | none =>
    rw [h] at valid
    exact originalReconnectRead (reconnect ▸ valid.1)
  | some action =>
    rw [h] at valid
    exact RuleRunner.Event.noConfusion (reconnect.symm.trans valid.1)

#print axioms originalReplaySnapshot

end Engine.V7.Proofs.R12b
