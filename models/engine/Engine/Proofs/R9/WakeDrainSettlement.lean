import Engine.Proofs.R9.WakePendingMode
import Engine.Proofs.R9.WakePendingContinuation
import Engine.Proofs.R9.WakeDrainOrigin

namespace Engine.V7.Contracts.Proofs.R9

open Engine.V6 TimedFleet

/-- The only wake-ticket settlement that still needs drain service is the
one that ends with the original answer open in the exact native drain.
The ticket cannot silently cross a completed installation of another mode. -/
theorem wakePendingStartOfNativeDrainService (r : Runner Original) (input : InputTrace) (boot : Boots r)
    (causal : CausalInputs r input) (service : Temporal r) {limits : Limits}
    (config : (r.state 0).native.limits = some limits) (initial wake id ask owed : Nat)
    (key : EscalationKey) (ticket : StartClock) (record : OwedRecord)
    (actual : ExactNativeWake r initial wake key ask)
    (atWake : (timed (r.state (wake + 1))).pending id ticket) (belongs : ticket.key = key)
    (role : ticket.role = .architect) (keyOfRecord : record.key = key)
    (source : (r.state (wake + 1)).native.duties.sources owed = some (.answer ask, key))
    (stored : (world (r.state (wake + 1))).dispatch.obligations owed = some record)
    (resolves : ∀ k ≥ wake + 1, ∀ fence epoch debt res,
      (timed (r.state k)).pending id ticket → StartSettled r (project r input) k id ticket →
      ObservedEndedTicket r k id ticket → ¬ IssueReplaced r (k + 1) key →
      DutyOpen (r.state (k + 1)) key (.work owed) →
      wake + 1 ≤ fence → fence < k → DutyFenceAt r key.issue epoch fence →
      (r.state (fence + 1)).native.dutyDrain.snapshots (key.issue, epoch, .work owed) = some debt →
      debt.key = key → debt.since = record.since → debt.deadline = record.deadline →
      (∀ j, fence < j → j ≤ k + 1 → IssueDrainPhase (r.state j) key.issue .a2 .a1 ∧
        ((r.state j).native.drain.ledger (timed (r.state j)) key.issue).epoch = epoch + 1) →
      SameWakeRegistration r initial wake key ask res →
      res ∈ (fleet (r.state (wake + 1))).occupied →
      (res.route = .alreadyWorking ∨ ∃ reply, (fleet (r.state (wake + 1))).grantReplies res.id = some (.committed reply)) →
      (∀ j, wake + 1 ≤ j → j ≤ k + 1 → ∃ epoch, CutoverRunAt (r.state j) key epoch res) →
      WakeAnswerDrainExit r k epoch key res ask owed record) :
    WakePendingStart r (project r input) (wake + 1) key ask := by
  apply wakePendingStartOfRecordedContinuation r input boot causal service config (wake + 1) id owed ask key
    ticket record atWake belongs role source stored keyOfRecord
  intro k later ended pending settled notReplaced openDebt sourceAfter storedAfter
  rcases pendingWakeEndsInNativeModeOrExactDrain r boot config initial wake k id ask key ticket
    actual later notReplaced atWake pending belongs with owns | draining
  · rcases endedWakeContinuesInNativeMode r input boot config initial wake k id ask key ticket actual later
      notReplaced atWake pending belongs role settled ended owns with architect | waiting
    · exact Or.inl (Or.inl architect)
    · exact Or.inl (Or.inr (Or.inr waiting))
  · have undecided : (world (r.state (k + 1))).dispatch.decided owed = none := by
      obtain ⟨_, _, _, noDecision⟩ := openDebt
      exact noDecision
    obtain ⟨fence, epoch, debt, afterWake, beforeSettlement, fenced, snapshot, keyOfDebt, since, due, phase⟩ :=
      endedWakeTicketHasExactDrainOrigin r boot config initial wake k id ask owed key ticket record actual later notReplaced
        stored keyOfRecord undecided ended draining
    obtain ⟨res, episode, held, paid, history⟩ :=
      exactWakeKeepsReservationThroughSettlement r boot initial wake (k + 1) key ask actual (by omega) notReplaced
    have continuation := resolves k later fence epoch debt res pending settled ended notReplaced openDebt afterWake beforeSettlement
      fenced snapshot keyOfDebt since due phase episode held paid history
    obtain ⟨who, sameTicket, final, recorded⟩ := ended
    exact Or.inr ⟨who, sameTicket, by simpa only [belongs, role] using final,
      by simpa only [belongs] using recorded, sourceAfter, storedAfter, openDebt, res, paid, history,
      Or.inl ⟨epoch, continuation⟩⟩

#print axioms wakePendingStartOfNativeDrainService

end Engine.V7.Contracts.Proofs.R9
