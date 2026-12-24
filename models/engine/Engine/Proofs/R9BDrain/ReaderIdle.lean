import Engine.Proofs.R9ADelivery.AuthorityExit
import Engine.Proofs.R9BSilent.ArchitectUniqueness
import Engine.Proofs.R9A.AuthoredStart
import Engine.Proofs.R9A.AttemptDebt

namespace Engine.V7.Contracts.Proofs.R9BDrain

open Engine.V6 TimedFleet

/-- Ending an authoritative architect cannot also secretly launch the next
one. Any different live ID would have needed a start while the old one ran. -/
theorem readerLossMakesIdle (r : Runner Original) (input : InputTrace) (boot : Boots r)
    (limits : Limits) (config : (r.state 0).native.limits = some limits)
    (m reader : Nat) (key : EscalationKey) (read : (world (r.state m)).currentArchitect key reader)
    (lost : ¬ (world (r.state (m+1))).currentArchitect key reader) :
    ¬ LiveOrReplacing (world (r.state (m+1))) key := by
  have ended := R9ADelivery.architectLossEndsExactAttempt r boot m key reader read lost
  rintro ⟨id, attempt, found, keyed, architect, live⟩
  have notEnded : attempt.phase ≠ .ended := by
    intro settled
    rcases live with running | pending
    · cases running.symm.trans settled
    · cases pending.symm.trans settled
  by_cases same : id = reader
  · subst id
    have eq := Option.some.inj (ended.symm.trans found)
    exact notEnded (congrArg Attempt.phase eq.symm)
  obtain ⟨ticket, saved, ticketKey, ticketRole⟩ := R9A.attemptTicketMatches r boot (m+1) id attempt found
  have byKey := ticketKey.trans keyed
  have byRole := ticketRole.trans architect
  obtain ⟨launch, before, written⟩ := R9A.startTicketOrigin r boot (m+1) id ticket saved
  by_cases earlier : launch < m
  · have known := R9A.startTicketPersists r (launch+1) id ticket written.2.1 m (by omega)
    obtain ⟨prior, priorFound, priorKey, priorRole⟩ := R9A.storedStartHasExactAttempt r boot m id ticket known
    have priorLive : prior.phase ≠ .ended := by
      intro wasEnded
      have stays := R9A.endedAttemptPersists r m id prior priorFound wasEnded (m+1) (Nat.le_succ _)
      exact notEnded ((congrArg Attempt.phase (Option.some.inj (stays.symm.trans found))).symm.trans wasEnded)
    have identity : prior = ⟨key, .architect, prior.phase⟩ := by
      cases prior
      simp_all
    rw [identity] at priorFound
    exact same (R9BSilent.bootedArchitectAttemptsUnique r boot m key id reader _ .running priorFound priorLive read.2 (by decide))
  · have exactLaunch : launch = m := by omega
    subst launch
    obtain ⟨_, offer | worker⟩ := R9A.writtenStartWasSubmitted r (project r input) limits config m id ticket written
    · have idle := offer.2.1.2.1
      rw [byKey] at idle
      exact idle ⟨reader, ⟨key, .architect, .running⟩, read.2, rfl, rfl, Or.inl rfl⟩
    · exact (Role.noConfusion (byRole.symm.trans worker.1))

#print axioms readerLossMakesIdle

end Engine.V7.Contracts.Proofs.R9BDrain
