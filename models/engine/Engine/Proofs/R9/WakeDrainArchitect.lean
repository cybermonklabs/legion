import Engine.Proofs.R9.WakeEndedReader
import Engine.Proofs.R9.WakeTicketResult
import Engine.Proofs.Ownership.Mode

namespace Engine.V7.Contracts.Proofs.R9

open Engine.V6 TimedFleet
open OpaqueModeDrain (Mode)

private theorem launchCaptureLabel {event : RuleRunner.Event} {e : TimedFleet.Event} {key : EscalationKey} {id : Nat}
    (kind : e = .start key id ∨ e = .worker key id) (seen : timedEvent event = some e) :
    event.capturedFleet = some e := by
  rcases kind with rfl | rfl <;> cases event <;> try exact seen
  all_goals first
    | (cases ‹NativeDuties.Event› <;> simp [timedEvent, NativeDuties.Event.timedEvent] at seen
       cases ‹NativeDuties.Duty› <;> simp at seen)
    | (cases ‹NativeDuties.Duty› <;> simp [timedEvent, RuleRunner.Event.capturedFleet] at seen)

/-- An actual configured architect start needs the active stamped ledger
at its own issue. An actor cannot queue it while that ledger is draining. -/
theorem architectStartCannotWriteInDrain (r : Runner Original) {limits : Limits} (n id : Nat) (ticket : StartClock)
    (configured : (r.state n).native.limits = some limits) (written : StartWritten r n id ticket)
    (seen : Seen r n (.start ticket.key id) ∨ Seen r n (.worker ticket.key id)) (old target : Mode)
    (phase : IssueDrainPhase (r.state n) ticket.key.issue old target) : False := by
  obtain ⟨event, label, captured⟩ : ∃ event,
      (event = TimedFleet.Event.start ticket.key id ∨ event = .worker ticket.key id) ∧
      (r.event n).capturedFleet = some event := by
    rcases seen with start | worker
    · exact ⟨_, Or.inl rfl, launchCaptureLabel (Or.inl rfl) start⟩
    · exact ⟨_, Or.inr rfl, launchCaptureLabel (Or.inr rfl) worker⟩
  have move := r.nativeStepAt n _ rfl (by intro action sender; rw [sender] at captured; cases captured)
  have real : r.policy n = Original := by simp [Runner.policy]
  rw [real] at move
  obtain ⟨row, stored, _, _⟩ := Ownership.startIntentCurrent r n id ticket.key seen
  have queue : NativeDrain.captureQueue (r.state n).native.drain (timed (r.state n))
      (timed (r.state (n + 1))) event ticket.key.issue (.start, id) =
      some ⟨id, .start, NativeDrain.issueMode row, row.modeEpoch⟩ := by
    have fresh := written.1
    have actual := written.2.1
    change (NativeDrain.world (timed (r.state n))).dispatch.issues ticket.key.issue = some row at stored
    rcases label with rfl | rfl <;>
      change (if decide (id = id ∧ ticket.key.issue = ticket.key.issue ∧ (timed (r.state n)).starts id = none) &&
        ((timed (r.state (n + 1))).starts id).any (fun x => decide (x.key = ticket.key)) then
        ((NativeDrain.world (timed (r.state n))).dispatch.issues ticket.key.issue).map
          (fun x => (⟨id, .start, NativeDrain.issueMode x, x.modeEpoch⟩ : OpaqueModeDrain.Effect)) else none) = _
    all_goals simp [stored, fresh, actual]
  have c : (r.state n).native.limits.isSome = true := by simp [configured]
  obtain ⟨_, _, _, _, allowed⟩ := (move.captureEdge c captured).1.2.1 _ _ _ queue
  have active := (show ((r.state n).native.drain.ledger (timed (r.state n)) ticket.key.issue).activeAt _ _ from
    by simpa [Original] using allowed).2.1
  unfold IssueDrainPhase at phase
  cases phase.symm.trans active

/-- A real ended wake ticket leaves no competing live architect. If its
exact drain persists until the installed cut, no new one can have started
in the intervening (inclusive) draining interval. -/
theorem endedWakeStaysWithoutArchitectInDrain (r : Runner Original) (input : InputTrace) (boot : Boots r)
    {limits : Limits} (config : (r.state 0).native.limits = some limits)
    (k m id : Nat) (key : EscalationKey) (ticket : StartClock) (later : k < m)
    (pending : (timed (r.state k)).pending id ticket) (belongs : ticket.key = key)
    (role : ticket.role = .architect) (settled : StartSettled r (project r input) k id ticket)
    (result : ObservedEndedTicket r k id ticket)
    (through : ∀ j, k < j → j ≤ m → IssueDrainPhase (r.state j) key.issue .a2 .a1) :
    ¬ LiveOrReplacing (world (r.state (m + 1))) key := by
  intro live
  have before : (world (r.state k)).daemon.attempts id = some ⟨key, .architect, .pending⟩ := by
    simpa only [belongs, role] using pending.2.2
  have after : (world (r.state (k + 1))).daemon.attempts id = some ⟨key, .architect, .ended⟩ := by
    simpa only [belongs, role] using result.2.2.1
  have idle := noArchitectAfterExactEnd r input boot config k id key before after
    (pendingExitIsNotLaunch (settledStartHasExactExit r input k id ticket pending settled) key)
  obtain ⟨other, attempt, liveRow, keyOfAttempt, roleOfAttempt, livePhase⟩ := live
  obtain ⟨otherTicket, started, ticketKey, ticketRole⟩ :=
    R9A.attemptTicketMatches r boot (m + 1) other attempt liveRow
  obtain ⟨j, latest, written⟩ := R9A.startTicketOrigin r boot (m + 1) other otherTicket started
  have belongsHere := ticketKey.trans keyOfAttempt
  have afterSettlement : k < j := by
    apply Classical.byContradiction
    intro tooSoon
    have kept := R9A.startTicketPersists r (j + 1) other otherTicket written.2.1 (k + 1) (by omega)
    obtain ⟨previous, stored, sameKey, sameRole⟩ :=
      R9A.storedStartHasExactAttempt r boot (k + 1) other otherTicket kept
    have ended : previous.phase = .ended := by
      cases phase : previous.phase with
      | pending => exact (idle ⟨other, previous, stored, sameKey.trans belongsHere,
          sameRole.trans (ticketRole.trans roleOfAttempt), Or.inr phase⟩).elim
      | running => exact (idle ⟨other, previous, stored, sameKey.trans belongsHere,
          sameRole.trans (ticketRole.trans roleOfAttempt), Or.inl phase⟩).elim
      | ended => rfl
    have same := Option.some.inj ((R9A.endedAttemptPersists r (k + 1) other previous stored ended
      (m + 1) (by omega)).symm.trans liveRow)
    subst attempt
    rcases livePhase with running | pending
    · cases ended.symm.trans running
    · cases ended.symm.trans pending
  exact architectStartCannotWriteInDrain r j other otherTicket ((r.configurationIsImmutable j).trans config)
    written (R9A.startWrittenHasLabel r j other otherTicket written) .a2 .a1
    (by rw [belongsHere]; exact through j afterSettlement (by omega))
#print axioms architectStartCannotWriteInDrain
#print axioms endedWakeStaysWithoutArchitectInDrain

end Engine.V7.Contracts.Proofs.R9
