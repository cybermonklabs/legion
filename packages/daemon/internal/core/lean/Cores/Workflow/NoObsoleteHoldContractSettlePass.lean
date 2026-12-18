import Cores.Workflow.NoObsoleteHoldContractEnter

/-!
# The loader's contract through the settle

`settleAttestations`, `returnLacking`, `settle` and `settleStart` keep `CK` (`NoObsoleteHoldContractWalk.lean`). The
settle of the attestations moves a task on only where the row of its step, read in the stepping it moves it in, says
its work stands. At each task's turn the task at its place is still the snapshot's task, or the snapshot's task made
done (`SettlePos`), so the work that stands for the snapshot's task stands for the task `moveOn` moves (`MoveStands`).
-/

namespace Workflow.NoObsoleteHold

open SettleAttest DoneOnly

set_option linter.unusedSimpArgs false

/-- The settle's loop after `n` passes over the tasks of `st0`: the contract, `st0`'s ids, and each task from place
`n` on still `st0`'s, or `st0`'s made done. -/
def SettlePos (st0 : Stepping) (n : Nat) (y : Stepping) : Prop :=
  CK y ∧ y.s.tasks.map (·.id) = st0.s.tasks.map (·.id) ∧
    ∀ k, n ≤ k → SettleFrame.DoneOrSame (st0.s.tasks.getD k default) (y.s.tasks.getD k default)

theorem SettlePos.skip {st0 y : Stepping} {n : Nat} (h : SettlePos st0 n y) : SettlePos st0 (n + 1) y :=
  ⟨h.1, h.2.1, fun k hk => h.2.2 k (by omega)⟩

theorem SettlePos.step {st0 y y' : Stepping} {n : Nat} (h : SettlePos st0 n y) (hF : SettleFrame.Frame n y y')
    (hC : CK y') : SettlePos st0 (n + 1) y' :=
  ⟨hC, hF.1.2.2.1.trans h.2.1, fun k hk => (h.2.2 k (by omega)).trans (hF.2 k (by omega))⟩

theorem SettlePos.rejoin {st0 y : Stepping} {n : Nat} (h : SettlePos st0 n y) :
    SettlePos st0 (n + 1) (Workflow.rejoinAttester y n) :=
  h.step (SettleFrame.rejoin_frame y n).1 (CK.rejoinAttester h.1)

/-- The snapshot's task at `n` runs and its work stands in `y`: `moveOn` moves the task at `n`, which is that task. -/
theorem SettlePos.move {st0 y : Stepping} {n : Nat} (h : SettlePos st0 n y) (hn : n < st0.s.tasks.length)
    (hr : (st0.s.tasks.getD n default).state = TaskRunning)
    (hs : WorkStandsDoc y.s (st0.s.tasks.getD n default)) (c : Handoff) (e : Notice) (w : StepRecord) :
    SettlePos st0 (n + 1) (Workflow.moveOn y n c e w) := by
  have hyl : n < y.s.tasks.length := by rw [SettleFrame.length_of_ids h.2.1]; exact hn
  have hyn : y.s.tasks.getD n default = st0.s.tasks.getD n default :=
    (h.2.2 n (Nat.le_refl n)).of_ne (by rw [hr]; exact SettleFrame.running_ne_passed)
  have hm : MoveStands y n := fun _ => by rw [hyn]; exact hs
  exact h.step (SettleFrame.moveOn_frame y n c e w hyl h.1.ids).1 (CK.moveOn h.1 hm hyl)

/-- One pass of the settle of the attestations keeps the contract. -/
theorem CK.settlePass {x : Stepping} (h : CK x) : CK (Workflow.settlePass x) := by
  unfold Workflow.settlePass
  dsimp only [Id.run, pure, bind]
  split
  · exact h
  · have hF : CK (Workflow.finishAttested x) := CK.finishAttested h
    have h0 : SettlePos (Workflow.finishAttested x) 0 (Workflow.finishAttested x) :=
      ⟨hF, rfl, fun _ _ => SettleFrame.DoneOrSame.refl _⟩
    refine (SettleFrame.forIn_pos (P := fun n y => SettlePos (Workflow.finishAttested x) n y) _ _ _ h0 ?_).1
    intro n hn y hy
    have hyl : n < y.s.tasks.length := by rw [SettleFrame.length_of_ids hy.2.1]; exact hn
    have hti : taskIndex y.s.tasks ((Workflow.finishAttested x).s.tasks.getD n default).id = (n, true) := by
      rw [← SettleFrame.getD_id hy.2.1 n]
      exact SettleFrame.taskIndex_nodup hy.1.ids hyl
    try dsimp only
    rw [hti]
    try dsimp only
    split
    · exact ⟨_, rfl, hy.rejoin⟩
    split
    · exact ⟨_, rfl, hy.skip⟩
    rename_i hB
    obtain ⟨hr, -⟩ := SettleFrame.guard_bools hB
    repeat' split
    all_goals refine ⟨_, rfl, ?_⟩
    all_goals first
      | with_reducible exact hy.skip
      | with_reducible exact hy.rejoin
      | (rename_i hrow _ _ _
         exact hy.move hn hr (stands_of_r1 (Bool.eq_false_iff.mpr hrow)) _ _ _)

/-- The settle of the attestations, its pass repeated until a pass changes nothing (LEGION, 2026-12-18 01:41Z), keeps
the contract, as each pass does. -/
theorem CK.settleAttestations {x : Stepping} (h : CK x) : CK (Workflow.settleAttestations x) :=
  SettleRepeat.settle_inv CK (fun _ hy => CK.settlePass hy) x h

theorem CK.returnLacking {x : Stepping} (h : CK x) : CK (Workflow.returnLacking x) := by
  rw [returnLacking_eq]
  split
  · exact h
  · refine forIn_inv CK h fun t _ p hp => ?_
    show CK (lackingStep x.s t p)
    unfold lackingStep
    split
    · rename_i hcond
      have h0 : lastImplementation (lackingTask p t) ≠ 0 := by
        simp only [Bool.and_eq_true, bne_iff_ne, ne_eq] at hcond
        exact hcond.2
      exact CK.returnMoved hp h0
    · split
      · exact CK.rejoinAttester hp
      · exact hp

theorem CK.settle (s : State) (at_ : Core.Time) (h : HoldContract s) :
    CK { s := (Workflow.settle s at_).1, effects := (Workflow.settle s at_).2, «at» := at_ } := by
  have hR := CK.returnLacking (CK.joinCarried (CK.endOverRuns (starting := none)
    (CK.settleAttestations (CK.of_contract h [] at_))))
  unfold Workflow.settle
  dsimp only
  exact CK.same hR rfl rfl rfl rfl rfl rfl rfl rfl

theorem CK.settleStart (s : State) (at_ : Core.Time) (starting : StartPlace) (h : HoldContract s) :
    CK { s := (Workflow.settleStart s at_ starting).1, effects := (Workflow.settleStart s at_ starting).2,
         «at» := at_ } := by
  have hE := CK.endOverRuns (starting := some starting) (CK.of_contract h [] at_)
  unfold Workflow.settleStart
  dsimp only
  exact CK.same hE rfl rfl rfl rfl rfl rfl rfl rfl

/--
info: 'Workflow.NoObsoleteHold.SettlePos.skip' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms SettlePos.skip
/--
info: 'Workflow.NoObsoleteHold.SettlePos.step' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms SettlePos.step
/--
info: 'Workflow.NoObsoleteHold.SettlePos.rejoin' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms SettlePos.rejoin
/--
info: 'Workflow.NoObsoleteHold.SettlePos.move' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms SettlePos.move
/--
info: 'Workflow.NoObsoleteHold.CK.settleAttestations' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms CK.settleAttestations
/--
info: 'Workflow.NoObsoleteHold.CK.returnLacking' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms CK.returnLacking
/--
info: 'Workflow.NoObsoleteHold.CK.settle' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms CK.settle
/--
info: 'Workflow.NoObsoleteHold.CK.settleStart' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms CK.settleStart

end Workflow.NoObsoleteHold
