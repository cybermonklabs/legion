import Engine.Proofs.R9A.FreshStart
import Engine.Proofs.Ownership.Release

namespace Engine.V7.Contracts.Proofs.R9A

open Engine.V6 TimedFleet

/-- Once the exact run key stays current, no newly authored intent can be
an older attempt for that issue. All such addresses are in the finite
start-ticket support already present at that sample. -/
theorem olderAttemptsBoundedAtStableCurrent (r : Runner Original) (boot : Boots r)
    (n : Nat) (key : EscalationKey) (stable : ∀ k ≥ n, (timed (r.state k)).current key) :
    ∃ cutoff, ∀ m ≥ n, ∀ id attempt, (world (r.state m)).daemon.attempts id = some attempt →
      attempt.key.issue = key.issue → attempt.key.epoch < key.epoch → id < cutoff := by
  obtain ⟨cutoff, missing⟩ := startTicketsBounded r boot n
  refine ⟨cutoff, ?_⟩
  intro m _ id a known issue older
  obtain ⟨ticket, stored, exactKey, _⟩ := attemptTicketMatches r boot m id a known
  obtain ⟨j, _, written⟩ := startTicketOrigin r boot m id ticket stored
  by_cases before : j < n
  · apply Nat.lt_of_not_ge
    intro beyond
    have present := startTicketPersists r (j + 1) id ticket written.2.1 n (by omega)
    rw [missing id beyond] at present
    cases present
  · have current := Ownership.startIntentCurrent r j id ticket.key (startWrittenHasLabel r j id ticket written)
    obtain ⟨row, found, same, _⟩ := current
    obtain ⟨other, atKey, equal, _⟩ := stable j (Nat.le_of_not_gt before)
    have idSame : ticket.key.issue = key.issue := (congrArg EscalationKey.issue exactKey).trans issue
    rw [idSame, atKey] at found
    have rows := Option.some.inj found
    subst row
    have keys : ticket.key = key := same.trans (by rw [idSame]; exact equal.symm)
    have seq := congrArg EscalationKey.epoch (exactKey.symm.trans keys)
    exact (Nat.ne_of_lt older seq).elim

#print axioms olderAttemptsBoundedAtStableCurrent

end Engine.V7.Contracts.Proofs.R9A
