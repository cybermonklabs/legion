import Engine.Proofs.R9.WakeTicketResult
import Engine.Proofs.R9A.ArchitectUniqueness

namespace Engine.V7.Contracts.Proofs.R9

open Engine.V6 TimedFleet

/-- A run with a pending architect ticket does not simultaneously have
a current running architect. Both phases are for the same exact run. -/
theorem pendingArchitectExcludesReader (r : Runner Original) (input : InputTrace) (boot : Boots r)
    {limits : Limits} (config : (r.state 0).native.limits = some limits) (n id reader : Nat)
    (key : EscalationKey)
    (pending : (world (r.state n)).daemon.attempts id = some ⟨key, .architect, .pending⟩) :
    ¬ (world (r.state n)).currentArchitect key reader := by
  rintro ⟨_, live⟩
  have same := R9A.liveArchitectUnique r input boot config n id reader key
    ⟨key, .architect, .pending⟩ ⟨key, .architect, .running⟩ pending live rfl rfl rfl rfl
    (by intro impossible; cases impossible) (by intro impossible; cases impossible)
  subst reader
  cases congrArg Attempt.phase (Option.some.inj (pending.symm.trans live))

#print axioms pendingArchitectExcludesReader

/-- Settling the pending architect as ended leaves no other live architect
for that run unless the same edge actually wrote a new ticket. The old
attempt address cannot revive, and old running attempts cannot compete
with a live pending attempt for the same run. -/
theorem noArchitectAfterExactEnd (r : Runner Original) (input : InputTrace) (boot : Boots r)
    {limits : Limits} (config : (r.state 0).native.limits = some limits) (n id : Nat) (key : EscalationKey)
    (pending : (world (r.state n)).daemon.attempts id = some ⟨key, .architect, .pending⟩)
    (ended : (world (r.state (n + 1))).daemon.attempts id = some ⟨key, .architect, .ended⟩)
    (noLaunch : ∀ other, ¬ Seen r n (.start key other) ∧ ¬ Seen r n (.worker key other)) :
    ¬ LiveOrReplacing (world (r.state (n + 1))) key := by
  rintro ⟨other, b, live, belongs, role, livePhase⟩
  have notEnded : b.phase ≠ .ended := by
    intro e
    rcases livePhase with h | h <;> rw [e] at h <;> cases h
  obtain ⟨ticket, starts, sameKey, _⟩ := R9A.attemptTicketMatches r boot (n + 1) other b live
  obtain ⟨writer, before, wrote⟩ := R9A.startTicketOrigin r boot (n + 1) other ticket starts
  have ticketKey := sameKey.trans belongs
  by_cases last : writer = n
  · subst writer
    rcases R9A.startWrittenHasLabel r n other ticket wrote with start | worker
    · rw [ticketKey] at start
      exact (noLaunch other).1 start
    · rw [ticketKey] at worker
      exact (noLaunch other).2 worker
  have earlier : writer + 1 ≤ n := by omega
  obtain ⟨a, old, oldKey, oldRole⟩ := R9A.attemptIdentityPersists r (writer + 1) other _ wrote.2.2 n earlier
  have oldNotEnded : a.phase ≠ .ended := by
    intro terminal
    have kept := R9A.endedAttemptPersists r n other a old terminal (n + 1) (Nat.le_succ _)
    have same := Option.some.inj (kept.symm.trans live)
    exact notEnded (same ▸ terminal)
  have exactKey : a.key = key := oldKey.trans ticketKey
  have exactRole : a.role = .architect := by
    obtain ⟨next, found, _, sameRole⟩ := R9A.attemptIdentityPersists r n other a old (n + 1) (Nat.le_succ _)
    have same := Option.some.inj (found.symm.trans live)
    subst next
    exact sameRole.symm.trans role
  have same := R9A.liveArchitectUnique r input boot config n id other key
    ⟨key, .architect, .pending⟩ a pending old rfl exactKey rfl exactRole (by intro h; cases h) oldNotEnded
  subst other
  have exactPhase := congrArg Attempt.phase (Option.some.inj (ended.symm.trans live))
  exact notEnded exactPhase.symm

theorem pendingExitIsNotLaunch {r : Runner Original} {n id : Nat} {ticket : StartClock}
    (exit : R9A.PendingExit id ticket (r.event n)) (key : EscalationKey) (other : Nat) :
    ¬ Seen r n (.start key other) ∧ ¬ Seen r n (.worker key other) := by
  change (timedEvent (r.event n) ≠ some (.start key other)) ∧
    (timedEvent (r.event n) ≠ some (.worker key other))
  rcases exit with ⟨_, seen, h⟩ | expiry | retire | ⟨stop, applied, _⟩ | ⟨issue, cancellation⟩
  · rcases h with rfl | rfl | rfl | rfl <;> rw [seen] <;> constructor <;> intro impossible <;> cases impossible
  · rw [expiry]; constructor <;> intro impossible <;> cases impossible
  · rw [retire]; constructor <;> intro impossible <;> cases impossible
  · rw [applied]; constructor <;> intro impossible <;> cases impossible
  · rw [cancellation]; constructor <;> intro impossible <;> cases impossible

/-- At an ended settlement with the issue still admitted, active, and
native, either the successor has an actual unanswered wait or its
architect is owed again. A drain cut is not treated as active. -/
theorem endedWakeSettlementRestoresNativeOwed (r : Runner Original) (input : InputTrace)
    (boot : Boots r) {limits : Limits} (config : (r.state 0).native.limits = some limits)
    (n id : Nat) (key : EscalationKey) (ticket : StartClock)
    (pending : (timed (r.state n)).pending id ticket) (belongs : ticket.key = key) (role : ticket.role = .architect)
    (settled : StartSettled r (project r input) n id ticket)
    (ended : (world (r.state (n + 1))).daemon.attempts id = some ⟨key, .architect, .ended⟩)
    (current : (timed (r.state (n + 1))).current key)
    (held : (fleet (r.state (n + 1))).hasAdmittedSlot key)
    (owns : RuleRunner.nativeDeciderOwns (r.state (n + 1)).native.drain (timed (r.state (n + 1))) key) :
    ArchitectOwed (r.state (n + 1)) key ∨ (world (r.state (n + 1))).openPersonWait key := by
  have before : (world (r.state n)).daemon.attempts id = some ⟨key, .architect, .pending⟩ := by
    simpa only [belongs, role] using pending.2.2
  have noArchitect := noArchitectAfterExactEnd r input boot config n id key before ended
    (pendingExitIsNotLaunch (settledStartHasExactExit r input n id ticket pending settled) key)
  by_cases waiting : (world (r.state (n + 1))).openPersonWait key
  · exact Or.inr waiting
  · obtain ⟨row, known, epoch, active⟩ := current
    obtain ⟨res, occupied, same, paid⟩ := held
    exact Or.inl ⟨⟨row, res, occupied, same, known, epoch.symm, active, waiting, paid⟩, noArchitect, owns⟩

#print axioms endedWakeSettlementRestoresNativeOwed
#print axioms pendingExitIsNotLaunch
#print axioms noArchitectAfterExactEnd

end Engine.V7.Contracts.Proofs.R9
