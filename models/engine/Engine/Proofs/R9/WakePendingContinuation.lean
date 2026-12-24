import Engine.Proofs.R9.WakeEndedReader
import Engine.Proofs.R9.WorkingMode
import Engine.Proofs.R9.WakeSelected
import Engine.Proofs.R9.WakeAnswerSource
import Engine.Proofs.R9.WakeWaitAgreement
import Engine.Proofs.Outbox.GrantHeld

namespace Engine.V7.Contracts.Proofs.R9

open Engine.V6 TimedFleet

/-- The reservation carried by the wake itself is the same admitted
reservation available throughout an unreplaced settlement interval. -/
theorem exactWakeKeepsReservationThroughSettlement (r : Runner Original) (boot : Boots r)
    (initial wake settlement : Nat) (key : EscalationKey) (ask : Nat)
    (actual : ExactNativeWake r initial wake key ask) (later : wake + 1 ≤ settlement)
    (notReplaced : ¬ IssueReplaced r settlement key) :
    ∃ res, SameWakeRegistration r initial wake key ask res ∧ res ∈ (fleet (r.state (wake + 1))).occupied ∧
      (res.route = .alreadyWorking ∨ ∃ reply, (fleet (r.state (wake + 1))).grantReplies res.id = some (.committed reply)) ∧
      ∀ j, wake + 1 ≤ j → j ≤ settlement → ∃ epoch, CutoverRunAt (r.state j) key epoch res := by
  obtain ⟨selected, registered, answered, erased, admitted, ⟨res, episode, held⟩, _⟩ := actual
  obtain ⟨paidRes, paidHeld, paidKey, paid⟩ := admitted
  have sameIssue := congrArg EscalationKey.issue (paidKey.trans episode.1.symm)
  have sameRes := Outbox.occupiedReservationsAgree r boot (wake + 1) paidRes res paidHeld held sameIssue
  subst paidRes
  obtain ⟨_, _, _, _, _, row, before, exactKey, active⟩ := registered
  have frame := (selectedWakeKeepsDebtAndReader r wake key.issue selected).2.1
  have start : (timed (r.state (wake + 1))).current key := by
    refine ⟨row, ?_, exactKey, active⟩
    change (world (r.state (wake + 1))).dispatch.issues key.issue = some row
    rw [frame]
    exact before
  have current := currentAcrossUnreplacedRun r (wake + 1) settlement key later start notReplaced
  exact ⟨res, episode, held, paid, sameCurrentKeepsExactReservation r boot (wake + 1) settlement key
    res held episode.1 paid start (current settlement later (Nat.le_refl _))⟩

#print axioms exactWakeKeepsReservationThroughSettlement

/-- In native mode, ending the same wake ticket either restores the start
debt or leaves a registered unanswered ask whose intent still agrees.
The pending interval excludes an intervening architect writer. -/
theorem endedWakeContinuesInNativeMode (r : Runner Original) (input : InputTrace) (boot : Boots r)
    {limits : Limits} (config : (r.state 0).native.limits = some limits)
    (initial wake k id ask : Nat) (key : EscalationKey) (ticket : StartClock)
    (actual : ExactNativeWake r initial wake key ask) (later : wake + 1 ≤ k)
    (notReplaced : ¬ IssueReplaced r (k + 1) key)
    (atWake : (timed (r.state (wake + 1))).pending id ticket)
    (before : (timed (r.state k)).pending id ticket)
    (belongs : ticket.key = key) (role : ticket.role = .architect)
    (settled : StartSettled r (project r input) k id ticket)
    (result : ObservedEndedTicket r k id ticket)
    (owns : RuleRunner.nativeDeciderOwns (r.state (k + 1)).native.drain (timed (r.state (k + 1))) key) :
    ArchitectOwed (r.state (k + 1)) key ∨
      ∃ wait, CurrentWait (r.state (k + 1)) key wait ∧
        (world (r.state (k + 1))).dispatch.personAnswers wait = none := by
  obtain ⟨res, _, _, paid, history⟩ :=
    exactWakeKeepsReservationThroughSettlement r boot initial wake (k + 1) key ask actual (by omega) notReplaced
  obtain ⟨_, _, held, resKey⟩ := history (k + 1) (by omega) (Nat.le_refl _)
  have payment : res.route = .alreadyWorking ∨
      ∃ reply, (fleet (r.state (k + 1))).grantReplies res.id = some (.committed reply) :=
    paid.imp (fun direct => direct) (fun ⟨reply, recorded⟩ =>
      ⟨reply, Outbox.grantReplyPersists r (wake + 1) res.id (.committed reply) recorded (k + 1) (by omega)⟩)
  obtain ⟨seen, registered, _, cleared, _⟩ := actual
  obtain ⟨_, _, _, _, _, row, found, rowKey, active⟩ := registered
  have dispatch := (selectedWakeKeepsDebtAndReader r wake key.issue seen).2.1
  have current : (timed (r.state (wake + 1))).current key := by
    refine ⟨row, ?_, rowKey, active⟩
    change (world (r.state (wake + 1))).dispatch.issues key.issue = some row
    rwa [dispatch]
  have live := currentAcrossUnreplacedRun r (wake + 1) (k + 1) key (by omega) current notReplaced
  have ended : (world (r.state (k + 1))).daemon.attempts id = some ⟨key, .architect, .ended⟩ := by
    simpa only [belongs, role] using result.2.2.1
  rcases endedWakeSettlementRestoresNativeOwed r input boot config k id key ticket before belongs role settled ended
    (live (k + 1) (by omega) (Nat.le_refl _)) ⟨res, held, resKey, payment⟩ owns with owed | waiting
  · exact Or.inl owed
  · obtain ⟨birth, earlier, written⟩ := R9A.startTicketOrigin r boot (wake + 1) id ticket atWake.1
    refine Or.inr (pendingWakeWaitIsCurrent r input boot config wake k id key later cleared live ?_ waiting)
    intro j start finish
    have exactPending := pendingSinceWrite r boot birth k id ticket written before j (by omega) finish
    simpa only [belongs, role] using exactPending.2.2

#print axioms endedWakeContinuesInNativeMode

/-- The observed terminal branch of an exact drain also closes its answer
debt. The reservation and its answer row are the ones from the wake; no
successor delivery or native restart is needed after terminal release. -/
theorem terminalDrainExitPreservesWakeAnswer (r : Runner Original) (start k m epoch : Nat)
    (key : EscalationKey) (res : Admission.Reservation) (ask owed : Nat) (record : OwedRecord)
    (debt : NativeDutyDrain.Debt) (owedFirst : start ≤ k) (later : k < m)
    (opened : (r.state start).native.duties.sources owed = some (.answer ask, key))
    (stored : (world (r.state start)).dispatch.obligations owed = some record)
    (snapshotted : (r.state (k + 1)).native.dutyDrain.snapshots (key.issue, epoch, .work owed) = some debt)
    (debtKey : debt.key = key) (debtSince : debt.since = record.since) (debtDue : debt.deadline = record.deadline)
    (through : ∀ j, k ≤ j → j ≤ m → CutoverRunAt (r.state j) key (epoch + 1) res ∧
      IssueDrainPhase (r.state j) key.issue .a2 .a1 ∧
      ((r.state j).native.drain.ledger (timed (r.state j)) key.issue).epoch = epoch + 1)
    (terminal : CutoverTerminalExit r m key (epoch + 1) res) :
    WakeAnswerDrainExit r k epoch key res ask owed record := by
  refine ⟨debt, snapshotted, debtKey, debtSince, debtDue, m, later, ?_, Or.inl terminal⟩
  intro j since before
  obtain ⟨slot, phase, generation⟩ := through j since before
  have past := Nat.le_trans owedFirst since
  exact ⟨slot, phase, generation, sourceRecordPersists r start owed (.answer ask, key) opened j past,
    (recordedWakeRowsPersist r start j past).2.2 owed record stored⟩

#print axioms terminalDrainExitPreservesWakeAnswer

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

/-- If the legacy decider is already installed when this ticket settles,
use that exact installation and the same answer lineage, with the original
reservation at every cut. An unrelated later legacy run cannot qualify. -/
theorem endedTicketContinuesThroughLegacy (r : Runner Original) (boot : Boots r) (n k : Nat)
    (key : EscalationKey) (id ask owed : Nat) (ticket : StartClock) (record : OwedRecord)
    (res : Admission.Reservation) (held : res ∈ (fleet (r.state n)).occupied) (belongs : res.key = key)
    (paid : res.route = .alreadyWorking ∨ ∃ reply, (fleet (r.state n)).grantReplies res.id = some (.committed reply))
    (first : (timed (r.state n)).current key) (last : (timed (r.state (k + 1))).current key)
    (result : ObservedEndedTicket r k id ticket) (keyOfTicket : ticket.key = key) (architect : ticket.role = .architect)
    (source : (r.state (k + 1)).native.duties.sources owed = some (.answer ask, key))
    (stored : (world (r.state (k + 1))).dispatch.obligations owed = some record)
    (openDebt : DutyOpen (r.state (k + 1)) key (.work owed))
    (fence installed epoch : Nat) (afterWake : n ≤ fence) (beforeSettlement : installed ≤ k)
    (cas : CutoverConclusion r installed key.issue epoch .a2 .a1 false)
    (lineage : LegacyWakeAnswerOrigin r fence installed (k + 1) key ask owed record)
    (phase : ∀ j, installed < j → j ≤ k + 1 →
      ((r.state j).native.drain.ledger (timed (r.state j)) key.issue).phase = .active .a1 ∧
      ((r.state j).native.drain.ledger (timed (r.state j)) key.issue).epoch = epoch)
    (rowEpoch : ∀ j, installed < j → j ≤ k + 1 → ∀ row,
      (world (r.state j)).dispatch.issues key.issue = some row → row.modeEpoch = epoch) :
    WakePendingClockSettlement r n k key id ask owed ticket record := by
  obtain ⟨who, sameTicket, ended, recorded⟩ := result
  have reservation := sameCurrentKeepsExactReservation r boot n (k + 1) key res held belongs paid first last
  refine ⟨who, sameTicket, ?_, ?_, source, stored, openDebt, res, paid, reservation,
    Or.inr ⟨fence, installed, epoch, afterWake, beforeSettlement, cas, lineage, ?_⟩⟩
  · simpa only [keyOfTicket, architect] using ended
  · simpa only [keyOfTicket] using recorded
  · intro j afterInstall upper
    have fromWake : n ≤ j := by
      have beforeInstall := lineage.1
      omega
    obtain ⟨_, ⟨row, found, same, _⟩, kept, resKey⟩ := reservation j fromWake upper
    have exactEpoch := rowEpoch j afterInstall upper row found
    exact ⟨⟨⟨row, found, same, exactEpoch⟩, kept, resKey⟩, phase j afterInstall upper⟩

#print axioms endedTicketContinuesThroughLegacy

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
