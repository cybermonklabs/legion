import Engine.Proofs.R9.WakeTicketResult
import Engine.Proofs.R9.WakeRegistrationOrigin
import Engine.Proofs.R9.WakeSelected
import Engine.Proofs.R9.WakeAnswerSnapshot
import Engine.Proofs.R9ADelivery.InitialDrain

namespace Engine.V7.Contracts.Proofs.R9

open Engine.V6 TimedFleet

/-- An ended wake ticket observed in a native drain belongs to a fence
that follows the wake. The actual fence froze this exact open answer. -/
theorem endedWakeTicketHasExactDrainOrigin (r : Runner Original) (boot : Boots r)
    {limits : Limits} (config : (r.state 0).native.limits = some limits)
    (initial wake k id ask owed : Nat) (key : EscalationKey) (ticket : StartClock) (record : OwedRecord)
    (actual : ExactNativeWake r initial wake key ask) (later : wake + 1 ≤ k)
    (notReplaced : ¬ IssueReplaced r (k + 1) key)
    (stored : (world (r.state (wake + 1))).dispatch.obligations owed = some record)
    (keyOfDebt : record.key = key) (unhandled : (world (r.state (k + 1))).dispatch.decided owed = none)
    (result : ObservedEndedTicket r k id ticket)
    (draining : IssueDrainPhase (r.state (k + 1)) key.issue .a2 .a1) :
    ∃ fence epoch debt, wake + 1 ≤ fence ∧ fence < k ∧ DutyFenceAt r key.issue epoch fence ∧
      (r.state (fence + 1)).native.dutyDrain.snapshots (key.issue, epoch, .work owed) = some debt ∧
      debt.key = key ∧ debt.since = record.since ∧ debt.deadline = record.deadline ∧
      ∀ j, fence < j → j ≤ k + 1 → IssueDrainPhase (r.state j) key.issue .a2 .a1 ∧
        ((r.state j).native.drain.ledger (timed (r.state j)) key.issue).epoch = epoch + 1 := by
  obtain ⟨before, generation⟩ := endedWakeTicketKeepsActiveDrain r k id key.issue ticket result .a2 .a1 draining
  obtain ⟨fence, epoch, earlier, fenced, window⟩ :=
    R9ADelivery.initialDrainingCutHasExactFence r boot config k key.issue .a2 .a1 before
  obtain ⟨seen, registered, _⟩ := actual
  have configured (j : Nat) := (r.configurationIsImmutable j).trans config
  have owned := selectedWakeKeepsOwnership r wake key ask seen limits (configured wake) registered
  obtain ⟨_, _, _, _, activeAtWake, _⟩ := owned
  have afterWake : wake + 1 ≤ fence := by
    apply Classical.byContradiction
    intro premature
    have drainedAtWake := (window (wake + 1) (by omega) later).1
    unfold IssueDrainPhase at drainedAtWake
    cases activeAtWake.symm.trans drainedAtWake
  obtain ⟨_, _, _, _, _, row, found, rowKey, active⟩ := registered
  have dispatch := (selectedWakeKeepsDebtAndReader r wake key.issue seen).2.1
  have current : (timed (r.state (wake + 1))).current key := by
    refine ⟨row, ?_, rowKey, active⟩
    change (world (r.state (wake + 1))).dispatch.issues key.issue = some row
    rwa [dispatch]
  have currentFence := currentAcrossUnreplacedRun r (wake + 1) (k + 1) key (by omega) current notReplaced
    fence afterWake (by omega)
  have beforeFence : DutyFenceAt r key.issue epoch fence := ⟨fenced.1, fenced.2.1, .a1, fenced.2.2⟩
  obtain ⟨_, _, _, unpaid⟩ :=
    wakeAnswerOpenEarlier r (wake + 1) fence (k + 1) owed key record afterWake (by omega) stored keyOfDebt unhandled
  have exactRecord := (recordedWakeRowsPersist r (wake + 1) fence afterWake).2.2 owed record stored
  obtain ⟨debt, snapshot, debtKey, debtSince, debtDue⟩ :=
    fenceRecordsWakeAnswer r fence epoch owed key limits (configured fence) beforeFence currentFence
      record exactRecord keyOfDebt unpaid
  refine ⟨fence, epoch, debt, afterWake, earlier, beforeFence, snapshot, debtKey, debtSince, debtDue, ?_⟩
  intro j afterFence last
  by_cases prior : j ≤ k
  · exact window j afterFence prior
  · have eq : j = k + 1 := by omega
    subst j
    exact ⟨draining, generation.symm.trans (window k earlier (Nat.le_refl _)).2⟩

#print axioms endedWakeTicketHasExactDrainOrigin

end Engine.V7.Contracts.Proofs.R9
