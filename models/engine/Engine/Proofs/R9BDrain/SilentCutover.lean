import Engine.Proofs.R9BDrain.SurvivingCarry
import Engine.Proofs.R9BDrain.RestoredClassifier

namespace Engine.V7.Contracts.Proofs.R9BDrain

open Engine.V6 TimedFleet

/-- Pack the actual covered carry. An abort must exhibit service at the
same installed generation rather than borrowing a reader from a later one. -/
theorem exactCarryAndRestorationGiveSilentCutover (r : Runner Original)
    (n fence m old id : Nat) (owed : OwedRecord) (res : Admission.Reservation) (debt : NativeDutyDrain.Debt)
    (abort : Bool) (later : n ≤ fence) (strict : fence < m)
    (fenced : IssueFenceAt r owed.key.issue old fence .a2 .a1)
    (before : CutoverRunAt (r.state fence) owed.key old res)
    (snapshot : (r.state (fence+1)).native.dutyDrain.snapshots (owed.key.issue, old, .work id) = some debt)
    (key : debt.key = owed.key) (since : debt.since = owed.since) (deadline : debt.deadline = owed.deadline)
    (nudged : debt.nudged = (world (r.state fence)).daemon.nudged id)
    (window : ∀ j, fence < j → j ≤ m → CutoverRunAt (r.state j) owed.key (old+1) res ∧
      IssueDrainPhase (r.state j) owed.key.issue .a2 .a1 ∧
      ((r.state j).native.drain.ledger (timed (r.state j)) owed.key.issue).epoch = old+1 ∧
      (world (r.state j)).dispatch.obligations id = some owed)
    (concluded : CutoverConclusion r m owed.key.issue (old+1) .a2 .a1 abort)
    (installed : CutoverRunAt (r.state (m+1)) owed.key (if abort then old+2 else old+1) res)
    (successor : (r.state (m+1)).native.dutyDrain.successors (owed.key.issue, old, .work id) =
      some ⟨debt, if abort then .a2 else .a1, if abort then old+2 else old+1⟩)
    (stored : (world (r.state (m+1))).dispatch.obligations id = some owed)
    (restore : abort = true → ∃ j > m,
      (∀ t, m < t → t ≤ j → CutoverRunAt (r.state t) owed.key (old+2) res ∧
        ((r.state t).native.drain.ledger (timed (r.state t)) owed.key.issue).epoch = old+2 ∧
        (world (r.state t)).dispatch.obligations id = some owed ∧
        (world (r.state t)).dispatch.decided id = none ∧
        (∀ stamp, debt.nudged = some stamp → (world (r.state t)).daemon.nudged id = some stamp)) ∧
      (DutyOpen (r.state j) owed.key (.work id) ∧
        (ArchitectOwed (r.state j) owed.key ∨ ∃ attempt, NativeSilentArchitect (r.state j) owed.key attempt))) :
    SilentDutyCutover r n owed.key id owed := by
  refine ⟨fence, later, old, res, debt, ⟨fenced.1, fenced.2.1, .a1, fenced.2.2⟩, before, snapshot,
    key, since, deadline, fun stamp stampAt => nudged.trans stampAt, m, strict, window,
    Or.inr ⟨abort, concluded, installed, Or.inr ⟨successor, stored, ?_⟩⟩⟩
  intro aborted
  subst abort
  obtain ⟨j, later, frame, recovered⟩ := restore rfl
  exact ⟨j, later, frame, Or.inl recovered⟩

#print axioms exactCarryAndRestorationGiveSilentCutover

end Engine.V7.Contracts.Proofs.R9BDrain
