import Engine.Proofs.R9.WakeEndedReader
import Engine.Proofs.R9.WorkingMode

namespace Engine.V7.Contracts.Proofs.R9

open Engine.V6 TimedFleet

/-- After an observed ended-ticket edge, use the actual typed drain exit
for that exact reservation and answer, not a bare inactive mode marker. -/
theorem endedTicketContinuesThroughDrain (r : Runner Original) (boot : Boots r) (n k : Nat)
    (key : EscalationKey) (id ask owed : Nat) (ticket : StartClock) (record : OwedRecord)
    (res : Admission.Reservation) (held : res ∈ (fleet (r.state n)).occupied) (belongs : res.key = key)
    (paid : res.route = .alreadyWorking ∨ ∃ reply, (fleet (r.state n)).grantReplies res.id = some (.committed reply))
    (first : (timed (r.state n)).current key) (last : (timed (r.state (k + 1))).current key)
    (result : ObservedEndedTicket r k id ticket) (keyOfTicket : ticket.key = key) (architect : ticket.role = .architect)
    (source : (r.state (k + 1)).native.duties.sources owed = some (.answer ask, key))
    (stored : (world (r.state (k + 1))).dispatch.obligations owed = some record)
    (openDebt : DutyOpen (r.state (k + 1)) key (.work owed))
    (epoch : Nat) (continuation : WakeAnswerDrainExit r k epoch key res ask owed record) :
    WakePendingClockSettlement r n k key id ask owed ticket record := by
  obtain ⟨who, sameTicket, ended, recorded⟩ := result
  refine ⟨who, sameTicket, ?_, ?_, source, stored, openDebt, res, paid,
    sameCurrentKeepsExactReservation r boot n (k + 1) key res held belongs paid first last, Or.inl ⟨epoch, continuation⟩⟩
  · simpa only [keyOfTicket, architect] using ended
  · simpa only [keyOfTicket] using recorded

/-- Only the exact post-settlement continuation remains to be supplied by
mode recovery. The known runtime result, pending ticket, answer source,
and immutable answer clock are all linked independently of that proof. -/
theorem wakePendingStartOfRecordedContinuation (r : Runner Original) (input : InputTrace) (boot : Boots r)
    (causal : CausalInputs r input) (service : Temporal r) {limits : Limits}
    (configured : (r.state 0).native.limits = some limits) (n id owed ask : Nat) (key : EscalationKey)
    (ticket : StartClock) (record : OwedRecord) (pending : (timed (r.state n)).pending id ticket)
    (keyOfTicket : ticket.key = key) (architect : ticket.role = .architect)
    (source : (r.state n).native.duties.sources owed = some (.answer ask, key))
    (stored : (world (r.state n)).dispatch.obligations owed = some record) (keyOfDebt : record.key = key)
    (continues : ∀ k ≥ n, ObservedEndedTicket r k id ticket →
      (timed (r.state k)).pending id ticket → StartSettled r (project r input) k id ticket →
      ¬ IssueReplaced r (k + 1) key → DutyOpen (r.state (k + 1)) key (.work owed) →
      (r.state (k + 1)).native.duties.sources owed = some (.answer ask, key) →
      (world (r.state (k + 1))).dispatch.obligations owed = some record →
      (ArchitectOwed (r.state (k + 1)) key ∨ WakeCancellationCutover r n k key id ask owed record ∨
        ∃ wait, CurrentWait (r.state (k + 1)) key wait ∧
          (world (r.state (k + 1))).dispatch.personAnswers wait = none) ∨
        WakePendingClockSettlement r n k key id ask owed ticket record) : WakePendingStart r (project r input) n key ask := by
  refine ⟨id, ticket, owed, record, pending, keyOfTicket, architect, source, stored, keyOfDebt, ?_⟩
  intro due
  obtain ⟨k, later, before, settled, _, afterSource, afterRecord⟩ :=
    pendingWakeSettlesKeepingAnswer r input boot causal service configured n id owed ask ticket key record pending due source stored
  refine ⟨k, later, before, settled, ?_⟩
  rcases settledWakeTicketRecorded r input k id ticket before settled with connected | ended
  · exact Or.inl connected
  by_cases replaced : IssueReplaced r (k + 1) key
  · exact Or.inr (Or.inl replaced)
  by_cases decided : (world (r.state (k + 1))).dispatch.decided owed = none
  · have openDebt : DutyOpen (r.state (k + 1)) key (.work owed) := ⟨record, afterRecord, keyOfDebt, decided⟩
    rcases continues k later ended before settled replaced openDebt afterSource afterRecord with ordinary | cutover
    · exact Or.inr (Or.inr (Or.inl ⟨afterRecord, Or.inr ⟨openDebt, ordinary⟩⟩))
    · exact Or.inr (Or.inr (Or.inr cutover))
  · exact Or.inr (Or.inr (Or.inl ⟨afterRecord, Or.inl decided⟩))

#print axioms endedTicketContinuesThroughDrain
#print axioms wakePendingStartOfRecordedContinuation

end Engine.V7.Contracts.Proofs.R9
