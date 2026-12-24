import Engine.Contracts

namespace Engine.V7.Contracts.Proofs.R9A

open Engine.V6 TimedFleet

private theorem capturedKeepsIssued (s : RuleRunner.NativeState) (before after : TimedFleet.State)
    (event : TimedFleet.Event) (id : SessionId) (issued : s.releaseDebt.issued id) :
    (s.captureFleet before event after).releaseDebt.issued id := by
  cases s
  expose_names
  cases limits <;> cases event <;> first | exact issued | exact Or.inl issued

private theorem capturedGapKeepsIssued (s : RuleRunner.NativeState) (before after : TimedFleet.State)
    (event : GapControls.Event) (id : SessionId) (issued : s.releaseDebt.issued id) :
    (s.captureGap before event after).releaseDebt.issued id := by
  unfold RuleRunner.NativeState.captureGap
  split
  · exact issued
  · cases event <;> first | exact issued | exact capturedKeepsIssued _ _ _ _ _ issued

private theorem nativeKeepsIssued {s t : RuleRunner.State} {p e} (move : RuleRunner.Step Original s p e t)
    (id : SessionId) (issued : s.native.releaseDebt.issued id) : t.native.releaseDebt.issued id := by
  cases move <;> first
  | exact issued
  | exact capturedKeepsIssued _ _ _ _ id issued
  | exact capturedGapKeepsIssued _ _ _ _ id issued
  | skip
  case acceptReady =>
    expose_names
    exact capturedKeepsIssued s.native s.fleet (NativeTiming.acceptReady s.fleet id_1 ticket next)
      (.connected id_1) id issued
  case recoverReady =>
    expose_names
    exact capturedKeepsIssued s.native s.fleet (NativeTiming.acceptReady s.fleet id_1 frame.ticket next)
      (.connected id_1) id issued
  case ingress => cases ‹RuleRunner.Ingress› <;> exact issued
  case releaseEndInput => unfold RuleRunner.NativeState.recordReleaseEnd; split <;> exact issued
  case eligibility =>
    expose_names
    rcases applied with ⟨_, rfl⟩ | ⟨_, rfl⟩
    · exact capturedKeepsIssued s.native s.fleet next verdict.event id issued
    · exact capturedKeepsIssued s.native s.fleet s.fleet verdict.event id issued

/-- Once a release gap protects an issued ticket, a later edge does not
remove that protection from its durable ID. -/
theorem issuedReleaseDebtPersists (r : Runner Original) (n : Nat) (id : SessionId)
    (issued : (r.state n).native.releaseDebt.issued id) :
    ∀ m ≥ n, (r.state m).native.releaseDebt.issued id := by
  intro m after
  obtain ⟨d, rfl⟩ := Nat.exists_eq_add_of_le after
  clear after
  induction d with
  | zero => exact issued
  | succ d prior =>
    rw [← Nat.add_assoc]
    have valid := r.valid (n+d)
    cases sender : r.senderEvent (n+d) with
    | some action =>
      change (r.state (n+d+1)).native.releaseDebt.issued id
      rw [((r.senderMoveAt (n+d) action).mp sender).2.1]
      exact prior
    | none =>
      rw [sender] at valid
      exact nativeKeepsIssued (by simpa only [Runner.policy, ite_self] using valid.1) id prior

#print axioms issuedReleaseDebtPersists

end Engine.V7.Contracts.Proofs.R9A
