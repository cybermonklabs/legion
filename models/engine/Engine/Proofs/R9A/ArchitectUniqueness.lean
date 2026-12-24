import Engine.Proofs.R9A.AttemptDebt
import Engine.Proofs.R9A.AuthoredStart

namespace Engine.V7.Contracts.Proofs.R9A

open Engine.V6 TimedFleet

private theorem liveArchitectOrigin (r : Runner Original) (input : InputTrace) (boot : Boots r)
    {limits : Limits} (cfg : (r.state 0).native.limits = some limits) (m id : Nat) (key : EscalationKey) (a : Attempt)
    (found : (world (r.state m)).daemon.attempts id = some a) (keyed : a.key = key) (role : a.role = .architect) :
    ∃ j < m, ∃ ticket, ticket.key = key ∧ ticket.role = .architect ∧ StartWritten r j id ticket ∧
      Seen r j (.start key id) ∧ OfferedStart r (project r input) j key := by
  obtain ⟨ticket, stored, firstKey, firstRole⟩ := attemptTicketMatches r boot m id a found
  obtain ⟨j, earlier, written⟩ := startTicketOrigin r boot m id ticket stored
  have exactRole := firstRole.trans role
  have exactKey := firstKey.trans keyed
  have submitted := writtenStartWasSubmitted r (project r input) limits cfg j id ticket written
  have offered := (submitted.2.resolve_right (by intro bad; cases exactRole.symm.trans bad.1)).2
  rcases startWrittenHasLabel r j id ticket written with starts | worker
  · exact ⟨j, earlier, ticket, exactKey, exactRole, written, exactKey ▸ starts, exactKey ▸ offered⟩
  · have actual := workerLabelWritesExactTicket r j id ticket.key worker
    have other := congrArg StartClock.role (startWrittenUnique r j j id ticket _ written actual).2
    cases exactRole.symm.trans other

private theorem earlierArchitectBlocks (r : Runner Original) (input : InputTrace) {m first other id : Nat}
    {key : EscalationKey} {clock : StartClock} {attempt : Attempt}
    (old : StartWritten r first id clock) (kind : clock.role = .architect) (keyed : clock.key = key)
    (later : first < other) (before : other < m)
    (alive : (world (r.state m)).daemon.attempts id = some attempt) (phase : attempt.phase ≠ .ended)
    (offer : OfferedStart r (project r input) other key) : False := by
  obtain ⟨saved, read, sameKey, sameRole⟩ := attemptIdentityPersists r (first + 1) id
    ⟨clock.key, clock.role, .pending⟩ old.2.2 other later
  have stillLive : saved.phase ≠ .ended := by
    intro ended
    have persists := endedAttemptPersists r other id saved read ended m (Nat.le_of_lt before)
    have same := Option.some.inj (persists.symm.trans alive)
    subst attempt
    exact phase ended
  have live : saved.phase = .running ∨ saved.phase = .pending := by
    cases current : saved.phase with
    | pending => exact Or.inr rfl
    | running => exact Or.inl rfl
    | ended => exact (stillLive current).elim
  exact offer.1.2.1 ⟨id, saved, read, sameKey.trans keyed, sameRole.trans kind, live⟩

/-- Two live architects on the same exact run must be the same attempt.
The later intent would otherwise violate its real no-duplicate gate. -/
theorem liveArchitectUnique (r : Runner Original) (input : InputTrace) (boot : Boots r)
    {limits : Limits} (cfg : (r.state 0).native.limits = some limits) (n id other : Nat) (key : EscalationKey)
    (a b : Attempt) (first : (world (r.state n)).daemon.attempts id = some a)
    (second : (world (r.state n)).daemon.attempts other = some b) (aKey : a.key = key) (bKey : b.key = key)
    (aRole : a.role = .architect) (bRole : b.role = .architect) (aLive : a.phase ≠ .ended) (bLive : b.phase ≠ .ended) :
    id = other := by
  obtain ⟨j, jBound, clock, keyed, kind, old, label, offered⟩ := liveArchitectOrigin r input boot cfg n id key a first aKey aRole
  obtain ⟨k, kBound, clock', keyed', kind', newer, label', offered'⟩ := liveArchitectOrigin r input boot cfg n other key b second bKey bRole
  rcases Nat.lt_trichotomy j k with before | equal | after
  · exact (earlierArchitectBlocks r input old kind keyed before kBound first aLive offered').elim
  · subst k
    have same : TimedFleet.Event.start key id = .start key other :=
      Option.some.inj (label.symm.trans label')
    exact (TimedFleet.Event.start.inj same).2
  · exact (earlierArchitectBlocks r input newer kind' keyed' after jBound second bLive offered).elim

#print axioms liveArchitectUnique

end Engine.V7.Contracts.Proofs.R9A
