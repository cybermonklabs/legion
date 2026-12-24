import Engine.Proofs.R9.WakeAnswerSource
import Engine.Proofs.R9BSilent.TypedConclusion

namespace Engine.V7.Contracts.Proofs.R9

open Engine.V6 TimedFleet

/-- If the exact answer is already recorded before a native fence, the
matching finish must install its actual carried row. The resulting
legacy lineage names the original answer writer and cannot select a
later same-key duty. -/
theorem carriedWakeAnswerHasLegacyOrigin (r : Runner Original) (boot : Boots r)
    (answerCut fence installed now old owed ask : Nat) (key : EscalationKey)
    (record : OwedRecord) (debt : NativeDutyDrain.Debt) (limits : Limits)
    (configured : (r.state installed).native.limits = some limits)
    (afterAnswer : answerCut ≤ fence) (afterFence : fence < installed) (afterInstall : installed < now)
    (source : (r.state answerCut).native.duties.sources owed = some (.answer ask, key))
    (stored : (world (r.state answerCut)).dispatch.obligations owed = some record)
    (fenceEvent : IssueFenceEvent r key.issue fence .a1)
    (fenceEpoch : ((r.state fence).native.drain.ledger (timed (r.state fence)) key.issue).epoch = old)
    (conclusion : CutoverConclusion r installed key.issue (old + 1) .a2 .a1 false)
    (snapshot : (r.state (fence + 1)).native.dutyDrain.snapshots (key.issue, old, .work owed) = some debt)
    (debtKey : debt.key = key) (debtSince : debt.since = record.since) (debtDue : debt.deadline = record.deadline)
    (noFinal : (r.state installed).native.dutyDrain.dispositions (key.issue, old, .work owed) = none)
    (noSuccessor : (r.state installed).native.dutyDrain.successors (key.issue, old, .work owed) = none)
    (proposal : (r.state installed).native.dutyDrain.proposals (key.issue, old, .work owed) = some ⟨debt, .carry⟩)
    (pending : (world (r.state installed)).dispatch.decided owed = none)
    (live : ∀ row, (world (r.state installed)).dispatch.issues debt.key.issue = some row →
      row.key debt.key.issue = debt.key ∧ row.closed ≠ some debt.key ∧
        ∀ stop, row.stopped = some stop → stop.stopped ≠ debt.key)
    (eligible : NativeDutyDrain.eligible (timed (r.state installed)) key.issue (.work owed) = some debt) :
    LegacyWakeAnswerOrigin r fence installed now key ask owed record := by
  obtain ⟨author, earlier, dispatch, answer, unanswered, exactSource, exactRecord⟩ :=
    wakeAnswerSourceHasWriter r boot answerCut owed ask key record source stored
  have authorBefore : author < now := by omega
  have installedDebt := R9BSilent.selectedCutoverInstallsWorkSuccessor r installed key.issue old owed .a1 false
    limits debt configured conclusion noFinal noSuccessor proposal pending live eligible
  refine ⟨afterFence, old, author, authorBefore, conclusion, fenceEvent, fenceEpoch,
    dispatch, answer, unanswered, exactSource, exactRecord, Or.inr (Or.inr ?_)⟩
  exact ⟨debt, snapshot, debtKey, debtSince, debtDue,
    Or.inl ⟨debt, installedDebt, debtKey, debtSince, debtDue⟩⟩

#print axioms carriedWakeAnswerHasLegacyOrigin

end Engine.V7.Contracts.Proofs.R9
