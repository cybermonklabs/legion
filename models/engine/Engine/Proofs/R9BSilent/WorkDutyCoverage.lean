import Engine.Proofs.R9BSilent.TypedCoverage
import Engine.Proofs.R9BSilent.DrainNudgeFrame
import Engine.Proofs.R9.WakeLedgerFrame

namespace Engine.V7.Contracts.Proofs.R9BSilent

open Engine.V6 TimedFleet
open OpaqueModeDrain (Mode)
open NativeDutyDrain (Debt Disposition)

private theorem exactStoredWorkCanRecord (s : NativeDutyDrain.State) (f : TimedFleet.State)
    (issue epoch id : Nat) (debt : Debt) (belongs : debt.key.issue = issue)
    (frozen : s.cut f issue .a2 epoch (.work id) = some debt)
    (source : NativeDutyDrain.source f (.work id) = some debt) (active : f.current debt.key) :
    (∃ record, NativeDutyDrain.CanRecord s f issue .a2 epoch (.work id) record) ∧
    ∀ record, NativeDutyDrain.CanRecord s f issue .a2 epoch (.work id) record → record.debt = debt := by
  constructor
  · cases decision : (NativeDuties.world f).dispatch.decided id with
    | some _ =>
      refine ⟨_, .handled debt frozen ?_⟩
      change (NativeDuties.world f).dispatch.decided id ≠ none
      rw [decision]
      intro bad
      cases bad
    | none =>
      have opened : NativeDuties.Open f debt.key (.work id) := by
        cases known : (NativeDuties.world f).dispatch.obligations id with
        | none =>
          change ((NativeDuties.world f).dispatch.obligations id).map _ = some debt at source
          rw [known] at source
          cases source
        | some owed =>
          change ((NativeDuties.world f).dispatch.obligations id).map _ = some debt at source
          rw [known] at source
          have same : (⟨owed.key, owed.since, owed.deadline, (NativeDuties.world f).daemon.nudged id⟩ : Debt) = debt :=
            Option.some.inj source
          exact ⟨owed, known, congrArg Debt.key same, decision⟩
      exact ⟨_, .carry debt debt frozen (NativeDutyDrain.eligibleOfSource source belongs active opened)
        ⟨rfl, rfl, rfl, fun _ saved => saved⟩⟩
  · intro record valid
    cases valid with
    | handled previous found _ => exact Option.some.inj (found.symm.trans frozen)
    | cancelled previous found _ => exact Option.some.inj (found.symm.trans frozen)
    | carry previous actual _ eligible _ => exact Option.some.inj ((NativeDutyDrain.eligibleSource eligible).1.symm.trans source)

private theorem workNudgeUnchangedAtFence (r : Runner Original) (fence issue id : Nat) (target : Mode)
    (fenced : Outbox.FenceLabel (r.state fence) (r.event fence) issue target) :
    (world (r.state (fence+1))).daemon.nudged id = (world (r.state fence)).daemon.nudged id := by
  apply Classical.byContradiction
  intro changed
  rcases workNudgeChangeHasWriter r fence id changed with selected | ⟨_, selected⟩
  · change timedEvent (r.event fence) = some _ at selected
    rcases fenced with label | ⟨_, label⟩ <;> rw [label] at selected <;> cases selected
  · rcases fenced with label | ⟨_, label⟩ <;> rw [label] at selected <;> cases selected

/-- During the exact drain of a current A2 run, each frozen work row can
be recorded with precisely its frozen clock and nudge, even after decision. -/
theorem frozenWorkDutyAdmitsExactDisposition (r : Runner Original) (boot : Boots r) (limits : Limits)
    (config : ∀ k, (r.state k).native.limits = some limits) (fence issue epoch id : Nat)
    (row : Issue) (seen : (world (r.state fence)).dispatch.issues issue = some row) (rowEpoch : row.modeEpoch = epoch)
    (active : ((r.state fence).native.drain.ledger (timed (r.state fence)) issue).phase = .active .a2)
    (stamped : ((r.state fence).native.drain.ledger (timed (r.state fence)) issue).epoch = epoch)
    (fenced : Outbox.FenceLabel (r.state fence) (r.event fence) issue .a1)
    (draining : ∀ m ≥ fence+1, ((r.state m).native.drain.ledger (timed (r.state m)) issue).phase = .draining .a2 .a1)
    (current : ∀ m ≥ fence+1, (timed (r.state m)).current (row.key issue))
    (debt : Debt) (m : Nat) (later : fence + 1 ≤ m)
    (snapshot : (r.state m).native.dutyDrain.snapshots (issue, epoch, .work id) = some debt) :
    (∃ record, NativeDutyDrain.CanRecord (r.state m).native.dutyDrain (timed (r.state m)) issue .a2 epoch (.work id) record) ∧
    ∀ record, NativeDutyDrain.CanRecord (r.state m).native.dutyDrain (timed (r.state m)) issue .a2 epoch (.work id) record →
      record.debt = debt := by
  have before := typedSnapshotAtWorkFence r boot limits config fence issue epoch row seen rowEpoch active stamped fenced (.work id)
  have unchanged := typedSnapshotStaysInDrain r limits config (fence+1) issue epoch .a2 .a1 draining m later (.work id)
  have wasEligible := (unchanged.trans before).symm.trans snapshot
  obtain ⟨source, belongs, currentAtFence, owed, stored, keyEq, _⟩ := NativeDutyDrain.eligibleSource wasEligible
  obtain ⟨origin, visible, same, _⟩ := currentAtFence
  rw [belongs] at visible same
  have sameRow := Option.some.inj (visible.symm.trans seen)
  subst origin
  have sameNudge : ∀ k ≥ fence + 1, (world (r.state k)).daemon.nudged id = (world (r.state fence)).daemon.nudged id := by
    intro k after
    obtain ⟨j, rfl⟩ := Nat.exists_eq_add_of_le after
    clear after
    induction j with
    | zero => exact workNudgeUnchangedAtFence r fence issue id .a1 fenced
    | succ j ih =>
      let k := fence + 1 + j
      have still := (R9.recordedWakeRowsPersist r fence k (by dsimp [k]; omega)).2.2 id owed stored
      have phase : ((r.state k).native.drain.ledger (timed (r.state k)) owed.key.issue).phase = .draining .a2 .a1 := by
        rw [keyEq, belongs]
        exact draining k (Nat.le_add_right ..)
      exact (frozenWorkNudgeStays r k id owed .a2 .a1 limits (config k) still phase).trans ih
  have sameSource : NativeDutyDrain.source (timed (r.state m)) (.work id) = some debt := by
    have stays := (R9.recordedWakeRowsPersist r fence m (by omega)).2.2 id owed stored
    change ((world (r.state m)).dispatch.obligations id).map _ = some debt
    change ((world (r.state fence)).dispatch.obligations id).map _ = some debt at source
    rw [stays, sameNudge m later, ← stored]
    exact source
  have found : (r.state m).native.dutyDrain.cut (timed (r.state m)) issue .a2 epoch (.work id) = some debt :=
    (NativeDutyDrain.State.frozenCut (bootedTypedCutIsFrozen r boot limits m issue epoch)).trans snapshot
  exact exactStoredWorkCanRecord _ _ issue epoch id debt belongs found sameSource (same.symm ▸ current m later)

#print axioms frozenWorkDutyAdmitsExactDisposition

end Engine.V7.Contracts.Proofs.R9BSilent
