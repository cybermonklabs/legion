import Engine.Proofs.R9A.AuthoredStart
import Engine.Proofs.R9A.SendOrigin

namespace Engine.V7.Contracts.Proofs.R9A

open Engine.V6 TimedFleet

private theorem safetyAt {r : Runner Original} (input : InputTrace) {limits : Limits}
    (configured : (r.state 0).native.limits = some limits) (n id : Nat) (ticket : StartClock)
    (written : StartWritten r n id ticket) : SubmittedStart r (project r input) n id ticket :=
  writtenStartWasSubmitted r (project r input) limits configured n id ticket written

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

#print axioms recurringArchitectLaunchSubmits
#print axioms recurringWorkerLaunchSubmits

end Engine.V7.Contracts.Proofs.R9A
