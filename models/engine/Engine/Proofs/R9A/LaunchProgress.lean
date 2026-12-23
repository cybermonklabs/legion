import Engine.Proofs.R9A.AuthoredStart
import Engine.Proofs.R9A.SendOrigin
import Engine.Proofs.Ownership.Release
import Engine.Proofs.R9A.ReleaseService

namespace Engine.V7.Contracts.Proofs.R9A

open Engine.V6 TimedFleet

private theorem safetyAt {r : Runner Original} (input : InputTrace) {limits : Limits}
    (configured : (r.state 0).native.limits = some limits) (n id : Nat) (ticket : StartClock)
    (written : StartWritten r n id ticket) : SubmittedStart r (project r input) n id ticket :=
  writtenStartWasSubmitted r (project r input) limits configured n id ticket written

/-- With the retry due and release open, the absence of a live or replacing
architect supplies the exact no-duplicate part of the offer. -/
theorem dueArchitectIsOffered {r : Runner Original} {b : Boundary} {n : Nat} {key : EscalationKey}
    (owed : ArchitectOwed (r.state n) key) (openRelease : (fleet (r.state n)).startsOpen)
    (due : ((fleet (r.state n)).engine.retries key |>.getD {}).nextAt ≤ (timed (r.state n)).now) :
    OfferedStart r b n key := by
  obtain ⟨row, found, _, stepless, _⟩ := owed.2.2
  refine ⟨owed, openRelease, due, row, found, stepless, ?_⟩
  intro id a stored atKey live _ architect
  have phase : a.phase = .running ∨ a.phase = .pending := by
    cases phase : a.phase with
    | pending => exact Or.inr rfl
    | running => exact Or.inl rfl
    | ended => exact (live phase).elim
  exact owed.2.1 ⟨id, a, stored, atKey, architect, phase⟩

/-- A persistent due architect debt yields a recurring runnable offer:
operator service opens starts again even if a later release intervenes. -/
theorem stableDueArchitectRecurs (r : Runner Original) (b : Boundary)
    (boot : Boots r) (service : Temporal r) {limits : Limits} (configured : (r.state 0).native.limits = some limits)
    (n : Nat) (key : EscalationKey)
    (owed : ∀ m ≥ n, ArchitectOwed (r.state m) key ∧
      ((fleet (r.state m)).engine.retries key |>.getD {}).nextAt ≤ (timed (r.state m)).now) :
    ∀ k ≥ n, ∃ m ≥ k, LaunchRunnable r b m (.architect key) := by
  intro k later
  obtain ⟨m, after, openRelease⟩ := releaseOffersOpenSample r boot service configured k
  obtain ⟨debt, due⟩ := owed m (Nat.le_trans later after)
  obtain ⟨_, _, _, _, _, _, _, noWait, _⟩ := debt.1
  exact ⟨m, after, dueArchitectIsOffered debt openRelease due, noWait⟩

#print axioms dueArchitectIsOffered
#print axioms stableDueArchitectRecurs

/-- The scheduler serves the exact keyed architect opportunity, and the
actual fresh ticket is the one this edge wrote. -/
theorem recurringArchitectLaunchSubmits (r : Runner Original) (input : InputTrace)
    (daemon : DaemonService r) {limits : Limits} (configured : (r.state 0).native.limits = some limits)
    (n : Nat) (key : EscalationKey)
    (offers : ∀ k ≥ n, ∃ m ≥ k, ∃ event next, (∃ id, timedEvent event = some (.start key id)) ∧
      RuleRunner.Step Original (r.state m) .daemon event next ∧
      RuleRunner.NativeUrgency.permits Original (r.state m) event) :
    ∃ m ≥ n, ∃ id ticket, ticket.key = key ∧ ticket.role = .architect ∧
      SubmittedStart r (project r input) m id ticket := by
  obtain ⟨m, later, _, id, seen⟩ := daemon.2.1 key n (by
    intro k atLeast
    obtain ⟨m, later, event, next, exactKey, step, priority⟩ := offers k atLeast
    have original : r.policy m = Original := by simp [Runner.policy]
    exact ⟨m, later, event, next, exactKey, original.symm ▸ step, original.symm ▸ priority⟩)
  exact ⟨m, later, id, _, rfl, rfl, safetyAt input configured m id _
    (architectLabelWritesExactTicket r m id key seen)⟩

/-- Worker availability is served for the exact worker ID and key. It
cannot be credited by issuing another worker's ticket. -/
theorem recurringWorkerLaunchSubmits (r : Runner Original) (input : InputTrace)
    (daemon : DaemonService r) {limits : Limits} (configured : (r.state 0).native.limits = some limits)
    (n id : Nat) (key : EscalationKey)
    (offers : ∀ k ≥ n, ∃ m ≥ k, ∃ event next, timedEvent event = some (.worker key id) ∧
      RuleRunner.Step Original (r.state m) .daemon event next ∧
      RuleRunner.NativeUrgency.permits Original (r.state m) event) :
    ∃ m ≥ n, ∃ ticket, ticket.key = key ∧ ticket.role = .worker ∧
      SubmittedStart r (project r input) m id ticket := by
  obtain ⟨m, later, _, seen⟩ := daemon.1 (.worker key id) trivial n (by
    intro k atLeast
    obtain ⟨m, later, event, next, exactKey, step, priority⟩ := offers k atLeast
    have original : r.policy m = Original := by simp [Runner.policy]
    exact ⟨m, later, event, next, exactKey, original.symm ▸ step, original.symm ▸ priority⟩)
  exact ⟨m, later, _, rfl, rfl, safetyAt input configured m id _
    (workerLabelWritesExactTicket r m id key seen)⟩

/-- The selected send retains its original ticket identity and writes its
own runtime outbox entry. Selection alone is not a runtime receipt. -/
theorem recurringExactSendRecordsDisposition (r : Runner Original)
    (daemon : DaemonService r) (n id : Nat) (ticket : StartClock)
    (stored : (timed (r.state n)).starts id = some ticket)
    (offers : ∀ k ≥ n, ∃ m ≥ k, ∃ event next, timedEvent event = some (.send id) ∧
      RuleRunner.Step Original (r.state m) .daemon event next ∧
      RuleRunner.NativeUrgency.permits Original (r.state m) event) :
    ∃ m ≥ n, StartSent r m id ticket.key := by
  obtain ⟨m, later, _, seen⟩ := daemon.1 (.send id) trivial n (by
    intro k atLeast
    obtain ⟨m, later, event, next, exactId, step, priority⟩ := offers k atLeast
    have original : r.policy m = Original := by simp [Runner.policy]
    exact ⟨m, later, event, next, exactId, original.symm ▸ step, original.symm ▸ priority⟩)
  obtain ⟨actual, pending, sent, runtime⟩ := Ownership.sendWrites r m id seen
  have known := startTicketPersists r n id ticket stored m later
  have same : actual = ticket := Option.some.inj (pending.1.symm.trans known)
  subst actual
  exact ⟨m, later, seen, sent, runtime⟩

#print axioms recurringExactSendRecordsDisposition
#print axioms recurringArchitectLaunchSubmits
#print axioms recurringWorkerLaunchSubmits

end Engine.V7.Contracts.Proofs.R9A
