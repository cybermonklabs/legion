import Engine.Proofs.Outbox.DrainAlignment
import Engine.Proofs.R9.HeldWorkingSlot
import Engine.Proofs.R9.WakeCurrentFrame

namespace Engine.V7.Contracts.Proofs.R9BSilent

open Engine.V6 TimedFleet
open OpaqueModeDrain (Mode)

/-- While neither this run nor its drain has ended, the exact original
reservation and native drain generation stay together at every sample. -/
theorem admittedSlotStaysThroughDrain (r : Runner Original) (boot : Boots r)
    (n m : Nat) (key : EscalationKey) (epoch : Nat) (old target : Mode) (res : Admission.Reservation)
    (limits : Limits) (configured : (r.state 0).native.limits = some limits)
    (active : (timed (r.state n)).current key)
    (held : res ∈ (fleet (r.state n)).occupied) (belongs : res.key = key)
    (admitted : res.route = .alreadyWorking ∨ ∃ grant, (fleet (r.state n)).grantReplies res.id = some (.committed grant))
    (phase : ((r.state n).native.drain.ledger (timed (r.state n)) key.issue).phase = .draining old target)
    (stamp : ((r.state n).native.drain.ledger (timed (r.state n)) key.issue).epoch = epoch)
    (noReplacement : ∀ j, n ≤ j → j ≤ m → ¬ IssueReplaced r j key)
    (noExit : ∀ j, n ≤ j → j < m → ¬ Outbox.DrainExitLabel (r.state j) (r.event j) key.issue) :
    ∀ j, n ≤ j → j ≤ m →
      CutoverRunAt (r.state j) key epoch res ∧
      ((r.state j).native.drain.ledger (timed (r.state j)) key.issue).phase = .draining old target ∧
      ((r.state j).native.drain.ledger (timed (r.state j)) key.issue).epoch = epoch ∧
      (fleet (r.state j)).hasAdmittedSlot key := by
  have continuous : ∀ j, n ≤ j → j ≤ m →
      (timed (r.state j)).current key ∧ res ∈ (fleet (r.state j)).occupied ∧
      (res.route = .alreadyWorking ∨ ∃ grant, (fleet (r.state j)).grantReplies res.id = some (.committed grant)) := by
    intro j lower upper
    obtain ⟨k, rfl⟩ := Nat.exists_eq_add_of_le lower
    clear lower
    induction k with
    | zero => exact ⟨active, held, admitted⟩
    | succ k prior =>
      have earlier : n+k ≤ m := by omega
      obtain ⟨current, occupied, reply⟩ := prior earlier
      have keeps := R9.currentAdmittedReservationStays r boot (n+k) key res current belongs occupied reply
      have still := R9.currentPersistsUnlessReplaced r (n+k) key current
        (noReplacement (n+k+1) (by omega) (by omega))
      exact ⟨still, keeps⟩
  intro j lower upper
  obtain ⟨current, occupied, route⟩ := continuous j lower upper
  obtain ⟨phaseAt, epochAt⟩ := Outbox.keepsDrainingThrough r limits configured n key.issue epoch old target phase stamp j lower
    (fun k after before => noExit k after (Nat.lt_of_lt_of_le before upper))
  obtain ⟨row, visible, rowEpoch⟩ := Outbox.drainingUsesDispatchEpoch r boot limits configured j key.issue epoch
    ⟨⟨old, target, phaseAt⟩, epochAt⟩
  obtain ⟨before, found, identifies, _⟩ := current
  have same := Option.some.inj (found.symm.trans visible)
  subst before
  exact ⟨⟨⟨row, visible, identifies.symm, rowEpoch⟩, occupied, belongs⟩,
    phaseAt, epochAt, res, occupied, belongs, route⟩

#print axioms admittedSlotStaysThroughDrain

end Engine.V7.Contracts.Proofs.R9BSilent
