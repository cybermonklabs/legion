import Engine.Proofs.R9ADelivery.CoveredTypedDuty
import Engine.Proofs.R9ADelivery.FinalOrigin
import Engine.Proofs.R9ADelivery.FrozenHistory
import Engine.Proofs.R9BSilent.TypedConclusion
import Engine.Proofs.R9BSilent.DrainNudgeFrame
import Engine.Proofs.R9.TerminalMarkerAge

namespace Engine.V7.Contracts.Proofs.R9BDrain

open Engine.V6 TimedFleet

private theorem workNudgeUnchangedAtFence (r : Runner Original) (fence issue id : Nat)
    (fenced : IssueFenceEvent r issue fence .a1) :
    (world (r.state (fence+1))).daemon.nudged id = (world (r.state fence)).daemon.nudged id := by
  apply Classical.byContradiction
  intro changed
  rcases R9BSilent.workNudgeChangeHasWriter r fence id changed with selected | ⟨_, selected⟩
  · change timedEvent (r.event fence) = some _ at selected
    rcases fenced with label | ⟨_, label⟩ <;> rw [label] at selected <;> cases selected
  · rcases fenced with label | ⟨_, label⟩ <;> rw [label] at selected <;> cases selected

/-- Follow the exact still-open work row from its fence snapshot through
its actual carry proposal to installation, preserving the original nudge. -/
theorem selectedOpenWorkInstallsExactCarry (r : Runner Original) (boot : Boots r) (limits : Limits)
    (config : ∀ k, (r.state k).native.limits = some limits)
    (fence settled old id : Nat) (owed : OwedRecord) (abort : Bool)
    (fenced : IssueFenceAt r owed.key.issue old fence .a2 .a1) (later : fence < settled)
    (current : (timed (r.state fence)).current owed.key)
    (stored : (world (r.state fence)).dispatch.obligations id = some owed)
    (unhandled : (world (r.state fence)).dispatch.decided id = none)
    (drains : ∀ k, fence < k → k ≤ settled → IssueDrainPhase (r.state k) owed.key.issue .a2 .a1)
    (stays : ∀ k, fence < k → k ≤ settled → (timed (r.state k)).current owed.key)
    (openThrough : ∀ k, fence < k → k ≤ settled → (world (r.state k)).dispatch.decided id = none)
    (cutover : CutoverConclusion r settled owed.key.issue (old+1) .a2 .a1 abort) :
    ∃ debt,
      (r.state (fence+1)).native.dutyDrain.snapshots (owed.key.issue, old, .work id) = some debt ∧
      debt.key = owed.key ∧ debt.since = owed.since ∧ debt.deadline = owed.deadline ∧
      debt.nudged = (world (r.state fence)).daemon.nudged id ∧
      (r.state (settled+1)).native.dutyDrain.successors (owed.key.issue, old, .work id) =
        some ⟨debt, if abort then .a2 else .a1, if abort then old+2 else old+1⟩ := by
  let debt : NativeDutyDrain.Debt := ⟨owed.key, owed.since, owed.deadline, (world (r.state fence)).daemon.nudged id⟩
  let duty : DutyId := .work id
  have saved (n : Nat) (after : fence ≤ n) : (world (r.state n)).dispatch.obligations id = some owed :=
    (R9.recordedWakeRowsPersist r fence n after).2.2 id owed stored
  have original : NativeDutyDrain.source (timed (r.state fence)) duty.native = some debt := by
    change ((world (r.state fence)).dispatch.obligations id).map _ = some debt
    rw [stored]
    rfl
  have firstSource : NativeDutyDrain.source (timed (r.state (fence+1))) duty.native = some debt := by
    change ((world (r.state (fence+1))).dispatch.obligations id).map _ = some debt
    rw [saved _ (Nat.le_succ _), workNudgeUnchangedAtFence r fence owed.key.issue id fenced.2.2]
    rfl
  have eligible := NativeDutyDrain.eligibleOfSource original (show debt.key.issue = owed.key.issue from rfl) current
    (show DutyOpen (r.state fence) owed.key duty from ⟨owed, stored, rfl, unhandled⟩)
  have snap (k : Nat) (after : fence < k) (through : k ≤ settled) :
      (r.state k).native.dutyDrain.snapshots (owed.key.issue, old, duty.native) = some debt := by
    exact (R9ADelivery.a2FenceSnapshotAtDrainCut r boot (config 0) fenced after
      (fun j lo hi => drains j lo (Nat.le_trans (Nat.le_of_lt hi) through)) duty.native).trans eligible
  have openAt (k : Nat) (after : fence < k) (through : k ≤ settled) : DutyOpen (r.state k) owed.key duty :=
    ⟨owed, saved k (Nat.le_of_lt after), rfl, openThrough k after through⟩
  have noEarly := R9ADelivery.stillOpenFrozenDutyHasNoEarlyFinal (duty := duty) r boot (config 0) fenced later drains snap rfl
    (fun k a b => ⟨openAt k a (Nat.le_of_lt b), R9.currentRunIsNotReplaced r boot k owed.key (stays k a (Nat.le_of_lt b))⟩)
  have noSuccessor := R9ADelivery.freshFenceHasNoEarlySuccessor r boot (config 0) fenced later drains duty.native
  have exactFence : DutyFenceAt r owed.key.issue old fence := ⟨fenced.1, fenced.2.1, .a1, fenced.2.2⟩
  obtain ⟨_, _, installed, _, _, _, _, _, _, _, _, _, resolution, exactSource, _⟩ :=
    R9ADelivery.coveredOpenDutyHasExactCarry (duty := duty) r boot (config 0) exactFence later
      (fun k a b => ⟨R9BSilent.bootedTypedCutIsFrozen r boot k owed.key.issue old, snap k a b⟩) rfl cutover noEarly
      (openAt settled later (Nat.le_refl _)) (R9.currentRunIsNotReplaced r boot settled owed.key (stays settled later (Nat.le_refl _)))
  have sameSource := R9ADelivery.sourceDebtStaysInsideDrain (duty := duty) r boot (config 0) firstSource rfl
    (show fence+1 ≤ settled by omega) (fun k after before => drains k (by omega) (by omega))
  have same := Option.some.inj (exactSource.symm.trans sameSource)
  subst installed
  have writes := (R9BSilent.cutoverWritesTypedRows r settled owed.key.issue (old+1) .a1 abort limits (config settled) cutover).2
  rw [Nat.add_sub_cancel] at writes
  refine ⟨debt, snap _ (Nat.lt_succ_self _) (by omega), rfl, rfl, rfl, rfl, ?_⟩
  rw [writes]
  exact (NativeDutyDrain.State.concludesTypedDuty noEarly noSuccessor resolution).2

#print axioms selectedOpenWorkInstallsExactCarry

end Engine.V7.Contracts.Proofs.R9BDrain
