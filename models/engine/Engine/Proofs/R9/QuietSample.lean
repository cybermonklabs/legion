import Engine.Contracts

namespace Engine.V7.Contracts.Proofs.R9

open Engine.V6 TimedFleet

private theorem urgentExit {rules : Rules} {s t : RuleRunner.State} {p e buffer}
    (step : RuleRunner.Step rules s p e t) (handles : RuleRunner.NativeUrgency.handles buffer e) :
    t.native.pendingInput = none := by
  cases buffer with
  | ready id =>
    rcases handles with rfl | rfl | rfl <;> cases step <;> rfl
  | stopFeed receipt =>
    change e = .applyStop receipt at handles
    subst e
    cases step
    rfl

theorem nextQuietSample (r : Runner Original) (limits : Limits) (k : Nat)
    (configured : ∀ n, (r.state n).native.limits = some limits) :
    ∃ m ≥ k, (r.state m).native.pendingInput = none := by
  cases seen : (r.state k).native.pendingInput with
  | none => exact ⟨k, Nat.le_refl k, seen⟩
  | some buffer =>
    have handling := r.originalHandlesBuffered k (configured k) seen
    have native := r.nativeStepAt k (r.event k) rfl (by
      intro action impossible
      rw [impossible] at handling
      cases buffer with
      | ready id => rcases handling with nope | nope | nope <;> cases nope
      | stopFeed receipt => cases handling)
    exact ⟨k + 1, Nat.le_succ k, urgentExit native handling⟩

#print axioms nextQuietSample

end Engine.V7.Contracts.Proofs.R9
