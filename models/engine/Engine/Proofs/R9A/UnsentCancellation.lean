import Engine.Proofs.R9A.DrainBootService
import Engine.Proofs.R9A.StartSettlement

namespace Engine.V7.Contracts.Proofs.R9A

open Engine.V6 TimedFleet

private theorem authorizeEnabled (s : RuleRunner.State) (id : SessionId) (ticket : StartClock)
    (intent : OpaqueModeDrain.Effect) (pending : PendingStart s id ticket)
    (quiet : s.native.pendingInput = none) (keeps : s.keepsMode s.fleet)
    (drain : NativeDrain.InDrain s.native.drain s.fleet ticket.key.issue)
    (openRow : NativeDrain.Uncommitted s.native.drain ticket.key.issue (.start, id) intent)
    (notAuthorized : (s.native.drain.rows ticket.key.issue).startCancellation id = none) :
    ∃ t, RuleRunner.Step Original s .dispatch (.drain (.authorizeStartCancellation ticket.key.issue id)) t ∧
      RuleRunner.NativeUrgency.permits Original s (.drain (.authorizeStartCancellation ticket.key.issue id)) := by
  refine ⟨_, .drain s rfl (.authorizeStartCancellation _ _ _ id intent ticket drain openRow
    ⟨pending.1, pending.2.2⟩ rfl pending.2.1 notAuthorized) keeps (Or.inr (Or.inl rfl)), ?_⟩
  exact Or.inr (Or.inl (by simp [RuleRunner.Rules.allowsNormal, quiet]))

private theorem cancelEnabled (s : RuleRunner.State) (id : SessionId) (ticket : StartClock)
    (intent : OpaqueModeDrain.Effect) (pending : PendingStart s id ticket)
    (quiet : s.native.pendingInput = none) (keeps : s.keepsMode s.fleet)
    (drain : NativeDrain.InDrain s.native.drain s.fleet ticket.key.issue)
    (openRow : NativeDrain.Uncommitted s.native.drain ticket.key.issue (.start, id) intent)
    (authorized : (s.native.drain.rows ticket.key.issue).startCancellation id =
      some (s.native.drain.ledger s.fleet ticket.key.issue).epoch) :
    ∃ t, RuleRunner.Step Original s .daemon (.drain (.cancelStart ticket.key.issue id)) t ∧
      RuleRunner.NativeUrgency.permits Original s (.drain (.cancelStart ticket.key.issue id)) := by
  have keepsAfter : s.keepsMode (NativeDrain.retireStart s.fleet id ticket) := keeps
  refine ⟨_, .drain s rfl (.cancelStart _ _ _ id intent ticket drain openRow authorized
    ⟨pending.1, pending.2.2⟩ rfl pending.2.1) keepsAfter (Or.inr (Or.inl rfl)), ?_⟩
  exact Or.inr (Or.inl (by simp [RuleRunner.Rules.allowsNormal, quiet]))

private theorem authorizationWrites {rules : Rules} {s t : RuleRunner.State} {p e i id}
    (step : RuleRunner.Step rules s p e t) (seen : e = .drain (.authorizeStartCancellation i id)) :
    (t.native.drain.rows i).startCancellation id = some (s.native.drain.ledger s.fleet i).epoch := by
  subst e
  cases step
  cases ‹NativeDrain.Step _ _ _ _ _ _›
  simp [NativeDrain.State.setRows, put]

/-- Dispatch authorizes the exact unsent ticket at its fence, and only the
subsequent daemon application ends it. Live drain samples are derived
from boot and dispatch service, not an overlap with Envoy. -/
theorem persistentUnsentFenceSettles (r : Runner Original) (input : InputTrace) (boot : Boots r)
    (service : Temporal r) {limits : Limits} (cfg : (r.state 0).native.limits = some limits)
    (n id epoch : Nat) (ticket : StartClock) (effect : OpaqueModeDrain.Effect)
    (pending : ∀ m ≥ n, PendingStart (r.state m) id ticket)
    (keeps : ∀ m ≥ n, (r.state m).keepsMode (timed (r.state m)))
    (drain : ∀ m ≥ n, (∃ old target, ((r.state m).native.drain.ledger (timed (r.state m)) ticket.key.issue).phase =
      .draining old target) ∧ ((r.state m).native.drain.ledger (timed (r.state m)) ticket.key.issue).epoch = epoch)
    (openRow : ∀ m ≥ n, NativeDrain.Uncommitted (r.state m).native.drain ticket.key.issue (.start, id) effect)
    (authorization : ∀ m ≥ n, ((r.state m).native.drain.rows ticket.key.issue).startCancellation id = none ∨
      ((r.state m).native.drain.rows ticket.key.issue).startCancellation id = some epoch)
    (retain : ∀ k m, n ≤ k → k ≤ m →
      ((r.state k).native.drain.rows ticket.key.issue).startCancellation id = some epoch →
      ((r.state m).native.drain.rows ticket.key.issue).startCancellation id = some epoch) :
    ∃ m ≥ n, StartSettled r (project r input) m id ticket := by
  let i := ticket.key.issue
  obtain ⟨_, _, _, _, _, _, _, _, _, dispatchAuth, _⟩ := service.2.1
  obtain ⟨_, _, _, _, _, _, _, _, _, _, _, _, _, daemonCancel, _⟩ := service.1
  have liveWindow (k : Nat) (lower : n ≤ k) : ∃ m ≥ k, (r.state m).native.pendingInput = none ∧
      NativeDrain.InDrain (r.state m).native.drain (timed (r.state m)) i := by
    obtain ⟨m, past, quiet, up⟩ := eventuallyQuietLiveDrain r boot service.2.1 cfg k i
      (fun j later => keeps j (Nat.le_trans lower later))
    exact ⟨m, past, quiet, up, (drain m (Nat.le_trans lower past)).1⟩
  have someAuth : ∃ m ≥ n, ((r.state m).native.drain.rows i).startCancellation id = some epoch := by
    apply Classical.byContradiction
    intro absent
    obtain ⟨m, after, _, seen⟩ := dispatchAuth i id n (by
      intro k lower
      obtain ⟨m, past, quiet, live⟩ := liveWindow k lower
      have atLeast := Nat.le_trans lower past
      have notAuthorized := (authorization m atLeast).resolve_right (fun yes => absent ⟨m, atLeast, yes⟩)
      obtain ⟨t, step, urgent⟩ := authorizeEnabled (r.state m) id ticket effect (pending m atLeast) quiet
        (keeps m atLeast) live (openRow m atLeast) notAuthorized
      have original : r.policy m = Original := by simp [Runner.policy]
      exact ⟨m, past, _, t, rfl, original.symm ▸ step, original.symm ▸ urgent⟩)
    have step := r.nativeStepAt m (r.event m) rfl (by intro _ impossible; rw [impossible] at seen; cases seen)
    have write := authorizationWrites step seen
    exact absent ⟨m+1, Nat.le_trans after (Nat.le_succ _), write.trans (congrArg some (drain m after).2)⟩
  obtain ⟨begin, after, stored⟩ := someAuth
  obtain ⟨m, served, _, seen⟩ := daemonCancel i id begin (by
    intro k lower
    obtain ⟨m, past, quiet, live⟩ := liveWindow k (Nat.le_trans after lower)
    have since := Nat.le_trans lower past
    have low := Nat.le_trans after since
    have authorized := (retain begin m after since stored).trans (congrArg some (drain m low).2.symm)
    obtain ⟨t, step, urgent⟩ := cancelEnabled (r.state m) id ticket effect (pending m low) quiet
      (keeps m low) live (openRow m low) authorized
    have original : r.policy m = Original := by simp [Runner.policy]
    exact ⟨m, past, _, t, rfl, original.symm ▸ step, original.symm ▸ urgent⟩)
  obtain ⟨actual, taken, settled⟩ := cancellationSettlesUnsent r input m id ⟨i, seen⟩
  have low := Nat.le_trans after served
  have same := Option.some.inj (taken.1.symm.trans (pending m low).1)
  subst actual
  exact ⟨m, low, settled⟩

#print axioms persistentUnsentFenceSettles

end Engine.V7.Contracts.Proofs.R9A
