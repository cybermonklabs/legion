import Engine.Contracts

namespace Engine.V7.Contracts.Proofs.R9A

open Engine.V6 TimedFleet

private def auth (s : NativeDrain.State) (i id : Nat) := (s.rows i).startCancellation id

private theorem attachedAuth (s : RuleRunner.NativeState) (f : TimedFleet.State) (j i id : Nat)
    (t : OpaqueModeDrain.State) (e : OpaqueModeDrain.Event) :
    auth (s.afterAttachedMode f j t e).drain i id = auth s.drain i id := by
  have handover (target : OpaqueModeDrain.Mode) (epoch : Nat) :
      auth (s.drain.handoverGrants f j target epoch) i id = auth s.drain i id := by
    by_cases same : i = j <;> simp [auth, NativeDrain.State.handoverGrants, NativeDrain.State.setRows, same]
  have switched : auth (s.drain.switchAttachedGrants f j t e) i id = auth s.drain i id := by
    cases e <;> try rfl
    case finishSwitch => exact handover _ _
    case abortSwitch =>
      unfold NativeDrain.State.switchAttachedGrants
      cases t.phase <;> first | rfl | exact handover _ _
  unfold RuleRunner.NativeState.afterAttachedMode
  split
  · unfold NativeDrain.State.followAttached
    split <;> exact switched
  · rfl

private theorem timedCaptureAuth (s : RuleRunner.NativeState) (f t : TimedFleet.State) (e : TimedFleet.Event) (i id : Nat) :
    auth (s.captureFleet f e t).drain i id = auth s.drain i id := by
  unfold RuleRunner.NativeState.captureFleet
  split <;> rfl

private theorem gapCaptureAuth (s : RuleRunner.NativeState) (f t : TimedFleet.State) (e : GapControls.Event) (i id : Nat) :
    auth (s.captureGap f e t).drain i id = auth s.drain i id := by
  unfold RuleRunner.NativeState.captureGap
  split
  · rfl
  · cases e <;> first | rfl | exact timedCaptureAuth _ _ _ _ _ _

private theorem nativeDrainAuth {s t : NativeDrain.State} {f g p e} (move : NativeDrain.Step s f p e t g) (i id : Nat) :
    auth t i id = auth s i id ∨
      auth s i id = none ∧ auth t i id = some (s.ledger f i).epoch ∧
      e = .authorizeStartCancellation i id ∧
      (∃ old target, (s.ledger f i).phase = .draining old target) ∧
      ∃ ticket, f.pending id ticket ∧ ticket.key.issue = i ∧ f.sent id = none := by
  cases move <;> try exact Or.inl rfl
  case authorizeStartCancellation =>
    expose_names
    by_cases atIssue : i = i_1
    · subst i
      by_cases atId : id = id_1
      · subst id
        exact Or.inr ⟨fresh, by simp [auth, NativeDrain.State.setRows, put], rfl, draining.2,
          ticket, pending, sameIssue, unsent⟩
      · exact Or.inl (by simp [auth, NativeDrain.State.setRows, put, atId])
    · exact Or.inl (by simp [auth, NativeDrain.State.setRows, atIssue])
  all_goals
    expose_names
    apply Or.inl
    by_cases same : i = i_1 <;>
      simp [auth, NativeDrain.State.setRows, NativeDrain.State.setControl, NativeDrain.State.handoverGrants, same] <;> rfl

private def AuthStep (s t : RuleRunner.State) (e : RuleRunner.Event) (i id : Nat) : Prop :=
  auth t.native.drain i id = auth s.native.drain i id ∨
    auth s.native.drain i id = none ∧
    auth t.native.drain i id = some (s.native.drain.ledger s.fleet i).epoch ∧
    e = .drain (.authorizeStartCancellation i id) ∧
    (∃ old target, (s.native.drain.ledger s.fleet i).phase = .draining old target) ∧
    ∃ ticket, s.fleet.pending id ticket ∧ ticket.key.issue = i ∧ s.fleet.sent id = none

private theorem nativeAuthStep {s t : RuleRunner.State} {p e} (step : RuleRunner.Step Original s p e t) (i id : Nat) :
    AuthStep s t e i id := by
  cases step <;> first
  | exact Or.inl rfl
  | exact Or.inl (timedCaptureAuth _ _ _ _ i id)
  | exact Or.inl (gapCaptureAuth _ _ _ _ i id)
  | skip
  case mode => exact Or.inl (attachedAuth _ _ _ i id _ _)
  case drain =>
    rcases nativeDrainAuth (by assumption : NativeDrain.Step _ _ _ _ _ _) i id with same | ⟨unused, write, label, phase, ticket⟩
    · exact Or.inl same
    · exact Or.inr ⟨unused, write, congrArg RuleRunner.Event.drain label, phase, ticket⟩
  case ingress => cases ‹RuleRunner.Ingress› <;> exact Or.inl rfl
  case releaseEndInput => unfold RuleRunner.NativeState.recordReleaseEnd; split <;> exact Or.inl rfl

private theorem authStepAt (r : Runner Original) (m i id : Nat) : AuthStep (r.state m) (r.state (m+1)) (r.event m) i id := by
  cases tag : r.senderEvent m with
  | some action => rw [((r.senderMoveAt m action).mp tag).2.1]; exact Or.inl rfl
  | none =>
    have valid := r.valid m
    rw [tag] at valid
    exact nativeAuthStep (by simpa only [Runner.policy, ite_self] using valid.1) i id

theorem startCancellationAuthorizationPersists (r : Runner Original) (n m i id epoch : Nat) (later : n ≤ m)
    (known : ((r.state n).native.drain.rows i).startCancellation id = some epoch) :
    ((r.state m).native.drain.rows i).startCancellation id = some epoch := by
  obtain ⟨d, rfl⟩ := Nat.exists_eq_add_of_le later
  clear later
  induction d with
  | zero => exact known
  | succ d prior =>
    rcases authStepAt r (n+d) i id with same | ⟨unused, _⟩
    · exact same.trans prior
    · cases unused.symm.trans prior

theorem startCancellationAuthorizationOrigin (r : Runner Original) (boot : Boots r) (n i id epoch : Nat)
    (known : ((r.state n).native.drain.rows i).startCancellation id = some epoch) :
    ∃ m < n, r.event m = .drain (.authorizeStartCancellation i id) ∧
      ((r.state m).native.drain.ledger (timed (r.state m)) i).epoch = epoch ∧
      (∃ old target, ((r.state m).native.drain.ledger (timed (r.state m)) i).phase = .draining old target) ∧
      ∃ ticket, PendingStart (r.state m) id ticket ∧ ticket.key.issue = i := by
  induction n with
  | zero =>
    obtain ⟨_, _, _, _, _, blank⟩ := boot
    rw [blank] at known
    cases known
  | succ n prior =>
    rcases authStepAt r n i id with same | ⟨unused, write, label, phase, ticket, pending, belongs, unsent⟩
    · obtain ⟨m, before, origin⟩ := prior (same.symm.trans known)
      exact ⟨m, Nat.lt_trans before (Nat.lt_succ_self _), origin⟩
    · exact ⟨n, Nat.lt_succ_self _, label, Option.some.inj (write.symm.trans known), phase,
        ticket, ⟨pending.1, unsent, pending.2⟩, belongs⟩

#print axioms startCancellationAuthorizationPersists
#print axioms startCancellationAuthorizationOrigin

end Engine.V7.Contracts.Proofs.R9A
