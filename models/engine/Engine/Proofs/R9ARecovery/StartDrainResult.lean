import Engine.Proofs.R9ARecovery.DrainOutcome

namespace Engine.V7.Contracts.Proofs.R9ARecovery

open Engine.V6 TimedFleet

private theorem ordinaryDrainWriterNoPending {s t : NativeDrain.State} {f g : TimedFleet.State} {p event issue address}
    (move : NativeDrain.Step s f p event t g)
    (selected : event = .cancel issue address ∨ ∃ id, event = .transfer issue address id) :
    NativeDrain.NoLiveStart f issue address := by
  rcases selected with rfl | ⟨id, rfl⟩ <;> cases move <;> assumption

/-- Other than exact daemon cancellation, a start disposition cannot be
recorded over an unresolved ticket. The completion branch uses the actual
durable result, not the send receipt. -/
theorem startDrainResultClearsExactPending {rules : Rules} (r : Runner rules) (n : Nat)
    (key : EscalationKey) (stamp : OpaqueModeDrain.Effect) (ticket : StartClock)
    (scope : ticket.key = key) (kind : stamp.kind = .start) (result : OpaqueModeDrain.Disposition)
    (recorded : NativeRecoveryDrainAt r n key stamp result) :
    (∃ issue, r.event n = .drain (.cancelStart issue stamp.id)) ∨
      ¬ (timed (r.state n)).pending stamp.id ticket := by
  let address := NativeDrain.address stamp
  cases result with
  | completed =>
    have saved : ((r.state n).native.drain.rows key.issue).effects address = some stamp := by
      obtain ⟨_, _, _, _, _, _, _, _, saved, _⟩ := recorded.2
      exact saved
    have result := completingStartReadsDurableResult r n key.issue stamp kind recorded.1.2 saved kind
    obtain ⟨_, exact, outcome, phase, found, _, real, _, _⟩ := result
    exact Or.inr fun pending => by rw [pending.2.1] at real; cases real
  | cancelled =>
    rcases recorded.1 with ⟨_, label⟩ | ⟨_, _, exact⟩
    · have move := (r.nativeStepAt n _ label (by intro _ impossible; cases impossible)).drainEffect
      have clear := ordinaryDrainWriterNoPending move (Or.inl rfl)
      exact Or.inr fun pending => clear (Or.inl kind) ticket pending (congrArg EscalationKey.issue scope)
    · exact Or.inl ⟨key.issue, exact⟩
  | transferred deadline =>
    obtain ⟨_, id, label, _⟩ := recorded.1
    have move := (r.nativeStepAt n _ label (by intro _ impossible; cases impossible)).drainEffect
    have clear := ordinaryDrainWriterNoPending move (Or.inr ⟨id, rfl⟩)
    exact Or.inr fun pending => clear (Or.inl kind) ticket pending (congrArg EscalationKey.issue scope)
  | grantHandedOver => exact (False.elim recorded.1)

#print axioms startDrainResultClearsExactPending

end Engine.V7.Contracts.Proofs.R9ARecovery
