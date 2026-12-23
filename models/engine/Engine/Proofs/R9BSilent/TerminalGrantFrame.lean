import Engine.Proofs.Outbox.GrantStamp
import Engine.Proofs.Outbox.GrantHeld
import Engine.Proofs.Ownership.ReservationOrigin
import Engine.Proofs.R9.WakeLedgerFrame

namespace Engine.V7.Contracts.Proofs.R9BSilent

open Engine.V6 TimedFleet

private theorem occupiedBeforeIfAlreadyAllocated {s t : Fleet.State} (change : Outbox.SlotChange s t)
    (res : Admission.Reservation) (saved : s.grants res.id = some res) (held : res ∈ t.occupied) : res ∈ s.occupied := by
  cases change with
  | unchanged same _ _ | answer _ _ _ _ _ same _ _ _ => rwa [same] at held
  | release _ _ _ removed _ _ =>
    rw [removed] at held
    exact (List.mem_filter.mp held).1
  | reserve other _ _ _ _ _ _ fresh added _ _ =>
    rw [added] at held
    rcases List.mem_cons.mp held with same | original
    · subst other
      rw [saved] at fresh
      cases fresh
    · exact original

private theorem heldReservationWasStillOccupied (r : Runner Original) (start finish : Nat)
    (res : Admission.Reservation) (allocated : (fleet (r.state start)).grants res.id = some res)
    (past : start ≤ finish) (held : res ∈ (fleet (r.state finish)).occupied) :
    res ∈ (fleet (r.state start)).occupied := by
  obtain ⟨k, rfl⟩ := Nat.exists_eq_add_of_le past
  clear past
  induction k with
  | zero => exact held
  | succ k prior =>
    have canonical := (R9.canonicalRequestsPersist r start).1 res.id res allocated (start+k) (Nat.le_add_right ..)
    exact prior (occupiedBeforeIfAlreadyAllocated (Outbox.slotChangeAt r (start+k)) res canonical held)

/-- A terminal edge may remove the old run's slot, but it cannot replace it
with an unanswered grant inside the same uninterrupted issue drain. -/
theorem admittedTerminalDrainCannotGainHeldGrant (r : Runner Original) (boot : Boots r) (limits : Limits)
    (config : (r.state 0).native.limits = some limits) (start finish : Nat) (key : EscalationKey)
    (admitted : (fleet (r.state start)).hasAdmittedSlot key) (past : start ≤ finish)
    (draining : ∀ k, start ≤ k → k ≤ finish → ∃ old target,
      IssueDrainPhase (r.state k) key.issue old target) (id : Nat) :
    ¬ NativeDrain.HeldPendingGrant (timed (r.state finish)) key.issue id := by
  intro pending
  obtain ⟨res, held, sameId, scope, route, allocated, unanswered, _⟩ := pending
  obtain ⟨k, before, row, label, fresh, saved, seen⟩ := Ownership.reservationOrigin r boot finish id res allocated
  by_cases earlier : k < start
  · have canonical := (R9.canonicalRequestsPersist r (k+1)).1 id res saved start (by omega)
    have heldAt := heldReservationWasStillOccupied r start finish res (sameId.symm ▸ canonical) past held
    obtain ⟨old, occupied, belongs, working⟩ := admitted
    have identical := Outbox.occupiedReservationsAgree r boot start old res occupied heldAt
      ((congrArg EscalationKey.issue belongs).trans scope.symm)
    subst old
    rcases working with work | ⟨grant, received⟩
    · cases work.symm.trans route
    · have receivedLater := Outbox.grantReplyPersists r start res.id _ received finish past
      rw [sameId, unanswered] at receivedLater
      cases receivedLater
  · have lower : start ≤ k+1 := by omega
    have upper : k+1 ≤ finish := by omega
    obtain ⟨old, target, phase⟩ := draining (k+1) lower upper
    obtain ⟨_, _, window⟩ := Outbox.reserveOpensGrantWindow r boot limits config k key.issue id row res
      label (scope ▸ seen) fresh saved scope
    exact OpaqueModeDrain.Phase.noConfusion (phase.symm.trans window.active)

#print axioms admittedTerminalDrainCannotGainHeldGrant

end Engine.V7.Contracts.Proofs.R9BSilent
