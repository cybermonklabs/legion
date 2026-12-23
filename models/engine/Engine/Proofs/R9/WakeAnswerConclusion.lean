import Engine.Proofs.R9.WakeAbortResume
import Engine.Proofs.R9.WakeAnswerSnapshot
import Engine.Proofs.R9BSilent.TypedConclusion

namespace Engine.V7.Contracts.Proofs.R9

open Engine.V6 TimedFleet

/-- Only a final handled record or the exact installed successor can
settle the obsolete generation of the original answer. A carry proposal
by itself is not a disposition. -/
private theorem selectedWakeAnswerConclusionRecordsHandling (r : Runner Original) {limits : Limits}
    (config : (r.state 0).native.limits = some limits) (m epoch owed : Nat) (key : EscalationKey)
    (debt : NativeDutyDrain.Debt) (abort : Bool)
    (conclusion : CutoverConclusion r m key.issue (epoch + 1) .a2 .a1 abort)
    (handled : (r.state m).native.dutyDrain.resolve (timed (r.state m)) key.issue epoch (.work owed) =
      some ⟨debt, .handled⟩) :
    (r.state (m + 1)).native.dutyDrain.dispositions (key.issue, epoch, .work owed) =
      some ⟨debt, .handled⟩ := by
  have final := (R9BSilent.cutoverWritesTypedRows r m key.issue (epoch + 1) .a1 abort limits
    ((r.configurationIsImmutable m).trans config) conclusion).1
  dsimp only at final
  simp only [Nat.add_sub_cancel] at final
  rw [final]
  cases prior : (r.state m).native.dutyDrain.dispositions (key.issue, epoch, .work owed) with
  | none => simp [NativeDutyDrain.State.conclude, prior, handled]
  | some record =>
    have same : record = ⟨debt, .handled⟩ := by
      simpa [NativeDutyDrain.State.resolve, prior] using handled
    simp [NativeDutyDrain.State.conclude, prior, same]

private theorem selectedWakeAnswerConclusionRecordsCarry (r : Runner Original) {limits : Limits}
    (config : (r.state 0).native.limits = some limits) (m epoch owed : Nat) (key : EscalationKey)
    (debt : NativeDutyDrain.Debt) (abort : Bool)
    (conclusion : CutoverConclusion r m key.issue (epoch + 1) .a2 .a1 abort)
    (carry : (r.state m).native.dutyDrain.resolve (timed (r.state m)) key.issue epoch (.work owed) =
      some ⟨debt, .carry⟩)
    (noSuccessor : (r.state m).native.dutyDrain.successors (key.issue, epoch, .work owed) = none) :
    (r.state (m + 1)).native.dutyDrain.successors (key.issue, epoch, .work owed) =
      some ⟨debt, if abort then .a2 else .a1, if abort then epoch + 2 else epoch + 1⟩ := by
  rw [(R9BSilent.cutoverWritesTypedRows r m key.issue (epoch + 1) .a1 abort limits
    ((r.configurationIsImmutable m).trans config) conclusion).2]
  simp [NativeDutyDrain.State.conclude, noSuccessor, carry]


/-- Convert the admitted drain's actual exit into this exact answer's
continuation, using its own recorded resolution at the compare-and-set.
The post-abort wait case is the accepted unanswered registration. -/
theorem wakeAnswerDrainExitOfRecordedResolution (r : Runner Original) (input : InputTrace)
    (boot : Boots r) {limits : Limits} (config : (r.state 0).native.limits = some limits)
    (start k id epoch ask owed : Nat) (key : EscalationKey) (ticket : StartClock)
    (res : Admission.Reservation) (record : OwedRecord) (debt : NativeDutyDrain.Debt)
    (startBefore : start ≤ k)
    (source : (r.state start).native.duties.sources owed = some (.answer ask, key))
    (stored : (world (r.state start)).dispatch.obligations owed = some record)
    (snapshot : (r.state (k + 1)).native.dutyDrain.snapshots (key.issue, epoch, .work owed) = some debt)
    (debtKey : debt.key = key) (since : debt.since = record.since) (due : debt.deadline = record.deadline)
    (atSettlement : CutoverRunAt (r.state k) key (epoch + 1) res ∧
      IssueDrainPhase (r.state k) key.issue .a2 .a1 ∧
      ((r.state k).native.drain.ledger (timed (r.state k)) key.issue).epoch = epoch + 1)
    (afterSettlement : CutoverRunAt (r.state (k + 1)) key (epoch + 1) res)
    (phase : IssueDrainPhase (r.state (k + 1)) key.issue .a2 .a1)
    (paid : res.route = .alreadyWorking ∨ ∃ reply, (fleet (r.state (k + 1))).grantReplies res.id = some (.committed reply))
    (pending : (timed (r.state k)).pending id ticket) (belongs : ticket.key = key) (role : ticket.role = .architect)
    (settled : StartSettled r (project r input) k id ticket) (result : ObservedEndedTicket r k id ticket)
    (drain : CutoverOwed r (k + 1) key)
    (resolution : ∀ m ≥ k + 1, ∀ abort, CutoverConclusion r m key.issue (epoch + 1) .a2 .a1 abort →
      (∀ j, k + 1 ≤ j → j ≤ m →
        CutoverRunAt (r.state j) key (epoch + 1) res ∧ IssueDrainPhase (r.state j) key.issue .a2 .a1) →
      ((r.state m).native.dutyDrain.resolve (timed (r.state m)) key.issue epoch (.work owed) = some ⟨debt, .handled⟩ ∧
        (world (r.state m)).dispatch.decided owed ≠ none) ∨
      ((r.state m).native.dutyDrain.resolve (timed (r.state m)) key.issue epoch (.work owed) = some ⟨debt, .carry⟩ ∧
        (r.state m).native.dutyDrain.successors (key.issue, epoch, .work owed) = none ∧
        DutyOpen (r.state (m + 1)) key (.work owed))) :
    WakeAnswerDrainExit r k epoch key res ask owed record := by
  obtain ⟨row, old, target, held, known, _, occupied, forKey, otherPhase, _, m, after, through, ends⟩ := drain
  obtain ⟨⟨actual, actualRow, _, stamp⟩, heldAt, heldKey⟩ := afterSettlement
  have rowEq := Option.some.inj (known.symm.trans actualRow)
  subst row
  have resEq := Outbox.occupiedReservationsAgree r boot (k + 1) held res occupied heldAt
    (congrArg EscalationKey.issue (forKey.trans heldKey.symm))
  subst held
  unfold IssueDrainPhase at phase otherPhase
  obtain ⟨rfl, rfl⟩ := OpaqueModeDrain.Phase.draining.inj (otherPhase.symm.trans phase)
  have interval (j : Nat) (lower : k ≤ j) (upper : j ≤ m) :
      CutoverRunAt (r.state j) key (epoch + 1) res ∧ IssueDrainPhase (r.state j) key.issue .a2 .a1 ∧
        ((r.state j).native.drain.ledger (timed (r.state j)) key.issue).epoch = epoch + 1 := by
    by_cases same : j = k
    · subst j
      exact atSettlement
    · simpa only [stamp] using through j (by omega) upper
  have window (j : Nat) (lo : k ≤ j) (hi : j ≤ m) :
      CutoverRunAt (r.state j) key (epoch + 1) res ∧ IssueDrainPhase (r.state j) key.issue .a2 .a1 ∧
      ((r.state j).native.drain.ledger (timed (r.state j)) key.issue).epoch = epoch + 1 ∧
      (r.state j).native.duties.sources owed = some (.answer ask, key) ∧
      (world (r.state j)).dispatch.obligations owed = some record := by
    obtain ⟨atCut, draining, generation⟩ := interval j lo hi
    have past := Nat.le_trans startBefore lo
    exact ⟨atCut, draining, generation, sourceRecordPersists r start owed (.answer ask, key) source j past,
      (recordedWakeRowsPersist r start j past).2.2 owed record stored⟩
  refine ⟨debt, snapshot, debtKey, since, due, m, by omega, window, ?_⟩
  rcases ends with ⟨abort, selected, installed⟩ | terminal
  · have edge : CutoverConclusion r m key.issue (epoch + 1) .a2 .a1 abort := by simpa only [stamp] using selected
    have slot : CutoverRunAt (r.state (m + 1)) key (if abort then epoch + 2 else epoch + 1) res := by
      simpa only [stamp] using installed
    have exactResolution := resolution m after abort edge (fun j lo hi => by
      have atCut := interval j (by omega) hi
      exact ⟨atCut.1, atCut.2.1⟩)
    refine Or.inr ⟨abort, edge, slot, ?_⟩
    rcases exactResolution with ⟨handled, decided⟩ | ⟨carry, noSuccessor, remainsOpen⟩
    · exact Or.inl ⟨⟨debt, .handled⟩,
        selectedWakeAnswerConclusionRecordsHandling r config m epoch owed key debt abort edge handled,
        rfl, rfl, decided⟩
    · have successor := selectedWakeAnswerConclusionRecordsCarry r config m epoch owed key debt abort edge carry noSuccessor
      have nextSource := sourceRecordPersists r start owed (.answer ask, key) source (m + 1) (by omega)
      have nextRecord := (recordedWakeRowsPersist r start (m + 1) (by omega)).2.2 owed record stored
      refine Or.inr ⟨successor, nextSource, nextRecord, ?_⟩
      intro aborted
      subst abort
      have resumed := wakeAbortRestoresNativeResponsibility r input boot config k m id epoch key ticket res
        (by omega) pending belongs role settled result (fun j lo hi => (interval j (by omega) hi).2.1)
        edge slot paid
      refine ⟨m + 1, Nat.lt_succ_self _, ?_, Or.inl ⟨slot, remainsOpen, edge.2.2.2.2.2.2.1,
        resumed.imp (fun owed => owed) Or.inr⟩⟩
      intro j lo hi
      have same : j = m + 1 := by omega
      subst j
      exact ⟨nextRecord, nextSource, slot.2.1⟩
  · exact Or.inl (by simpa only [stamp] using terminal)

#print axioms wakeAnswerDrainExitOfRecordedResolution

end Engine.V7.Contracts.Proofs.R9
