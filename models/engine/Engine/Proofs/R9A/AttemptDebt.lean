import Engine.Proofs.R9A.FreshStart
import Engine.Proofs.R9A.EndedFrame

namespace Engine.V7.Contracts.Proofs.R9A

open Engine.V6 TimedFleet

/-- A durable issued ticket cannot be confused with an empty attempt
address, even when its attempt has already ended. -/
theorem storedStartHasExactAttempt (r : Runner Original) (boot : Boots r) (n id : Nat) (ticket : StartClock)
    (stored : (timed (r.state n)).starts id = some ticket) :
    ∃ a, (world (r.state n)).daemon.attempts id = some a ∧ a.key = ticket.key ∧ a.role = ticket.role := by
  obtain ⟨j, before, written⟩ := startTicketOrigin r boot n id ticket stored
  exact attemptIdentityPersists r (j + 1) id ⟨ticket.key, ticket.role, .pending⟩ written.2.2 n (by omega)

theorem vacantAttemptHasNoTicket (r : Runner Original) (boot : Boots r) (n id : Nat)
    (empty : (world (r.state n)).daemon.attempts id = none) : (timed (r.state n)).starts id = none := by
  cases known : (timed (r.state n)).starts id with
  | none => rfl
  | some ticket =>
    obtain ⟨a, found, _⟩ := storedStartHasExactAttempt r boot n id ticket known
    cases empty.symm.trans found

/-- An architect that is live or replacing after an idle sample must have
an exact, newly written architect intent after that sample. Old ended IDs
cannot reopen and readiness does not create a new intent. -/
theorem newLiveArchitectHasStart (r : Runner Original) (boot : Boots r) (n m : Nat) (key : EscalationKey)
    (later : n ≤ m)
    (idle : ¬ LiveOrReplacing (world (r.state n)) key)
    (live : LiveOrReplacing (world (r.state m)) key) :
    ∃ j ≥ n, ∃ id ticket, ticket.key = key ∧ ticket.role = .architect ∧ StartWritten r j id ticket := by
  obtain ⟨id, a, found, exactKey, role, phase⟩ := live
  obtain ⟨ticket, stored, tcKey, tcRole⟩ := attemptTicketMatches r boot m id a found
  obtain ⟨j, before, written⟩ := startTicketOrigin r boot m id ticket stored
  by_cases prior : j < n
  · have present := startTicketPersists r (j + 1) id ticket written.2.1 n (by omega)
    obtain ⟨old, known, oldKey, oldRole⟩ := storedStartHasExactAttempt r boot n id ticket present
    have oldPhase : old.phase = .ended := by
      cases ended : old.phase with
      | pending => exact (idle ⟨id, old, known, oldKey.trans (tcKey.trans exactKey),
          oldRole.trans (tcRole.trans role), Or.inr ended⟩).elim
      | running => exact (idle ⟨id, old, known, oldKey.trans (tcKey.trans exactKey),
          oldRole.trans (tcRole.trans role), Or.inl ended⟩).elim
      | ended => rfl
    have same := Option.some.inj ((endedAttemptPersists r n id old known oldPhase m later).symm.trans found)
    subst a
    rcases phase with running | pending
    · cases oldPhase.symm.trans running
    · cases oldPhase.symm.trans pending
  · exact ⟨j, Nat.le_of_not_gt prior, id, ticket, tcKey.trans exactKey, tcRole.trans role, written⟩

#print axioms storedStartHasExactAttempt
#print axioms vacantAttemptHasNoTicket
#print axioms newLiveArchitectHasStart

end Engine.V7.Contracts.Proofs.R9A
