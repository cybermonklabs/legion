import Engine.Contracts

namespace Engine.V7.Contracts.Proofs.R12a

open Engine.V6

private theorem clearsBuffered {rules : Rules} {before after : RuleRunner.State} {p event input}
    (edge : RuleRunner.Step rules before p event after)
    (handles : RuleRunner.NativeUrgency.handles input event) :
    after.native.pendingInput = none := by
  cases input with
  | ready id =>
    rcases handles with accepted | rejected
    · subst event
      cases edge
      rfl
    · subst event
      cases edge
      rfl
  | stopFeed stop =>
    change event = .applyStop stop at handles
    subst event
    cases edge
    rfl

theorem originalUnbufferedOpportunity (r : Runner Original) {limits : Limits}
    (configured : (r.state 0).native.limits = some limits) (n : Nat) :
    ∃ m ≥ n, m ≤ n + 1 ∧ (r.state m).native.pendingInput = none := by
  cases pending : (r.state n).native.pendingInput with
  | none => exact ⟨n, Nat.le_refl _, Nat.le_succ _, pending⟩
  | some buffered =>
    have selected := r.originalHandlesBuffered n ((r.configurationIsImmutable n).trans configured) pending
    have ordinary : ∀ a, r.event n ≠ .sender a := by
      intro a sender
      rw [sender] at selected
      cases buffered with
      | ready id => rcases selected with bad | bad <;> cases bad
      | stopFeed stop => cases selected
    exact ⟨n + 1, Nat.le_succ _, Nat.le_refl _, clearsBuffered (r.nativeStepAt n _ rfl ordinary) selected⟩

/-- A buffered input cannot hide a permanently executable handler from
recurring-enabled fairness. The premise still has to construct that actual
handler at every eligible pre-state; it does not assume a successful effect. -/
theorem originalServiceForPersistentHandler (r : Runner Original) {limits : Limits}
    (configured : (r.state 0).native.limits = some limits) (owner : Part)
    (selects : RuleRunner.Event → Prop) (fair : Services r owner selects) (n : Nat)
    (enabled : ∀ m ≥ n, (r.state m).native.pendingInput = none →
      ∃ event next, selects event ∧ RuleRunner.Step (r.policy m) (r.state m) owner event next) :
    ∃ m ≥ n, r.owner m = owner ∧ selects (r.event m) := by
  apply fair n
  intro k fromStart
  obtain ⟨m, afterK, _, empty⟩ := originalUnbufferedOpportunity r configured k
  obtain ⟨event, next, selected, move⟩ := enabled m (Nat.le_trans fromStart afterK) empty
  exact ⟨m, afterK, event, next, selected, move, Or.inr (Or.inl (by simp [RuleRunner.Rules.allowsNormal, empty]))⟩

#print axioms originalUnbufferedOpportunity
#print axioms originalServiceForPersistentHandler

end Engine.V7.Contracts.Proofs.R12a
