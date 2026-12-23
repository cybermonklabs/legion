import Engine.Proofs.R9BDrain.SilentCutover
import Engine.Proofs.R9.WorkerNudgeFrame

namespace Engine.V7.Contracts.Proofs.R9BDrain

open Engine.V6 TimedFleet

/-- The data for one exact observed abort. Each field is tied to this
fence and its installed generation, so a later read cannot fill an old gap. -/
structure WorkAbortFrame (r : Runner Original) (origin id : Nat) (owed : OwedRecord)
    (res : Admission.Reservation) where
  fence : Nat
  old : Nat
  atAbort : Nat
  debt : NativeDutyDrain.Debt
  lower : origin ≤ fence
  later : fence < atAbort
  fenced : IssueFenceAt r owed.key.issue old fence .a2 .a1
  before : CutoverRunAt (r.state fence) owed.key old res
  snapshot : (r.state (fence+1)).native.dutyDrain.snapshots (owed.key.issue, old, .work id) = some debt
  debtKey : debt.key = owed.key
  since : debt.since = owed.since
  deadline : debt.deadline = owed.deadline
  nudged : debt.nudged = (world (r.state fence)).daemon.nudged id
  window : ∀ j, fence < j → j ≤ atAbort → CutoverRunAt (r.state j) owed.key (old+1) res ∧
    IssueDrainPhase (r.state j) owed.key.issue .a2 .a1 ∧
    ((r.state j).native.drain.ledger (timed (r.state j)) owed.key.issue).epoch = old+1 ∧
    (world (r.state j)).dispatch.obligations id = some owed
  selected : CutoverConclusion r atAbort owed.key.issue (old+1) .a2 .a1 true
  installed : CutoverRunAt (r.state (atAbort+1)) owed.key (old+2) res
  successor : (r.state (atAbort+1)).native.dutyDrain.successors (owed.key.issue, old, .work id) = some ⟨debt, .a2, old+2⟩
  stored : (world (r.state (atAbort+1))).dispatch.obligations id = some owed

/-- A recovered reader or newly owed architect is accepted only inside the
precise same-run, same-generation window after the selected abort. -/
theorem WorkAbortFrame.settlesAt {r : Runner Original} {origin id : Nat} {owed : OwedRecord}
    {res : Admission.Reservation} (a : WorkAbortFrame r origin id owed res) (j : Nat) (after : a.atAbort < j)
    (window : ∀ t, a.atAbort < t → t ≤ j → CutoverRunAt (r.state t) owed.key (a.old+2) res ∧
      ((r.state t).native.drain.ledger (timed (r.state t)) owed.key.issue).epoch = a.old+2)
    (work : ∀ t, a.atAbort < t → t ≤ j → (world (r.state t)).dispatch.obligations id = some owed ∧
      (world (r.state t)).dispatch.decided id = none)
    (selected : ArchitectOwed (r.state j) owed.key ∨ ∃ attempt, NativeSilentArchitect (r.state j) owed.key attempt) :
    SilentDutyCutover r origin owed.key id owed := by
  refine exactCarryAndRestorationGiveSilentCutover r origin a.fence a.atAbort a.old id owed res a.debt true
    a.lower a.later a.fenced a.before a.snapshot a.debtKey a.since a.deadline a.nudged a.window a.selected a.installed
    a.successor a.stored (fun _ => ⟨j, after, ?_, ?_⟩)
  · intro t lower upper
    obtain ⟨run, epoch⟩ := window t lower upper
    obtain ⟨saved, undecided⟩ := work t lower upper
    refine ⟨run, epoch, saved, undecided, ?_⟩
    intro stamp exactStamp
    exact R9.recordedNudgePersists r a.fence id stamp (a.nudged.symm.trans exactStamp) t (by have := a.later; omega)
  · obtain ⟨saved, unhandled⟩ := work j after (Nat.le_refl _)
    exact ⟨⟨owed, saved, rfl, unhandled⟩, selected⟩

#print axioms WorkAbortFrame.settlesAt

end Engine.V7.Contracts.Proofs.R9BDrain
