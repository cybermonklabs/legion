import Engine.Proofs.R9A.FreshStart
import Engine.Proofs.R9A.SendOrigin
import Engine.Proofs.Outbox.DrainQueueSupport

namespace Engine.V7.Contracts.Proofs.R9A

open Engine.V6 TimedFleet

private theorem boundsAddresses (addresses : List NativeDrain.Addr) :
    ∃ cutoff, ∀ addr ∈ addresses, addr.2 < cutoff := by
  induction addresses with
  | nil => exact ⟨0, fun _ no => by cases no⟩
  | cons head tail preceding =>
    obtain ⟨bound, allBelow⟩ := preceding
    refine ⟨max (head.2 + 1) bound, fun addr listed => ?_⟩
    rcases List.mem_cons.mp listed with rfl | inTail
    · exact Nat.lt_of_lt_of_le (Nat.lt_succ_self _) (Nat.le_max_left _ _)
    · exact Nat.lt_of_lt_of_le (allBelow addr inTail) (Nat.le_max_right _ _)

/-- A finite configured run always leaves an ID unused by both the attempt
and send records and every address of this issue's native effect ledger. -/
theorem freshNativeStartId (r : Runner Original) (boot : Boots r) {limits : Limits}
    (configured : (r.state 0).native.limits = some limits) (n issue : Nat) :
    ∃ id, (timed (r.state n)).starts id = none ∧ (timed (r.state n)).sent id = none ∧
      (world (r.state n)).daemon.attempts id = none ∧ (timed (r.state n)).results id = none ∧
      ∀ kind, ((r.state n).native.drain.rows issue).effects (kind, id) = none := by
  obtain ⟨ticketBound, noTicket⟩ := startTicketsBounded r boot n
  obtain ⟨addresses, actual⟩ := Proofs.Outbox.bootedFiniteNativeQueue r boot limits configured n issue
  obtain ⟨addressBound, below⟩ := boundsAddresses addresses
  let id := max ticketBound addressBound
  have unused : (timed (r.state n)).starts id = none := noTicket id (Nat.le_max_left _ _)
  obtain ⟨noAttempt, noResult⟩ := unusedTicketHasNoAttemptOrResult r boot n id unused
  refine ⟨id, unused, unusedTicketNeverSent r boot n id unused, noAttempt, noResult, ?_⟩
  intro kind
  cases h : ((r.state n).native.drain.rows issue).effects (kind, id) with
  | none => rfl
  | some effect =>
    have tooSmall : id < addressBound := below (kind, id) (actual _ effect h)
    exact (Nat.not_lt_of_ge (Nat.le_max_right _ _) tooSmall).elim

#print axioms freshNativeStartId

end Engine.V7.Contracts.Proofs.R9A
