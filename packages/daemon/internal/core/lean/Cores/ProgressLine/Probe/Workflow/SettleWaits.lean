import Cores.ProgressLine.Workflow.ProofsSettle
import Cores.ProgressLine.Workflow.Rows.EnterFields

namespace ProgressLine
open _root_.Workflow

/-!
# A task the settle leaves waiting for its attestation is one it found so (INFRA-6532)

The settle of the attestations repeats its pass until a pass changes nothing (LEGION, 2026-12-18 01:41Z). A later pass
moves on only a task that runs and waits for its attestation where it stands, and every such task is one the settle's
input held so, unchanged (`waits_settle`): a pass leaves each task as it was, made done from passed, rejoined (waiting
for its join), moved on (passed, done, or at its next place waiting for nothing or for its agent, `enter_wait`), or
held at the merge's gate, unchanged (`passAttested_held_task`). So what holds of each task the input's settle can move
on, such as the event's entry of the place after it (`C5.SettleOK`), holds of each task any pass moves on.
-/

namespace Workflow

namespace SettleWaits

open SettleFrame

set_option linter.unusedSimpArgs false

/-- `x` leaves each task it holds running and waiting for its attestation as `st0` holds it. -/
def Waits (st0 x : Stepping) : Prop :=
  ∀ j, (x.s.tasks.getD j default).state = TaskRunning → (x.s.tasks.getD j default).wait = WaitAttestation →
    x.s.tasks.getD j default = st0.s.tasks.getD j default

theorem Waits.refl (a : Stepping) : Waits a a := fun _ _ _ => rfl

theorem Waits.trans {a b c : Stepping} (h1 : Waits a b) (h2 : Waits b c) : Waits a c := fun j hs hw => by
  have h := h2 j hs hw
  rw [h] at hs hw ⊢
  exact h1 j hs hw

/-- A task made done from passed runs no more. -/
theorem DoneOrSame.running {x y : Task} (h : DoneOrSame x y) (hs : y.state = TaskRunning) : y = x := by
  rcases h with h | ⟨-, h⟩
  · exact h
  · rw [h] at hs
    simp only at hs
    exact absurd hs (by decide)

theorem Waits.frame {a b c : Stepping} {j : Nat} (h1 : Waits a b) (h2 : Frame j b c)
    (hj : (c.s.tasks.getD j default).state = TaskRunning → (c.s.tasks.getD j default).wait = WaitAttestation →
      c.s.tasks.getD j default = b.s.tasks.getD j default) : Waits a c := by
  intro i hs hw
  by_cases hi : i = j
  · subst hi
    have h := hj hs hw
    rw [h] at hs hw ⊢
    exact h1 i hs hw
  · have h := DoneOrSame.running (h2.2 i hi) hs
    rw [h] at hs hw ⊢
    exact h1 i hs hw

theorem Waits.whole {a b c : Stepping} (h1 : Waits a b) (h2 : Whole b c) : Waits a c :=
  h1.frame (h2.frame 0) fun hs _ => DoneOrSame.running (h2.2 0) hs

/-! ## An entry leaves the entered task's wait, or makes it wait for its agent -/

theorem putTask_getD {l : List Task} {k : Nat} {u : Task} (h : k < l.length) : (putTask l k u).getD k default = u :=
  getD_set_self h

theorem holdsStart_wait (st : Stepping) (t : Task) (mb : Bool) (c : Handoff) (ended : Notice) (k : Nat)
    (hkk : (taskIndex st.s.tasks t.id).1 = k) (hkl : k < st.s.tasks.length) (hget : st.s.tasks.getD k default = t) :
    ((holdsStart st t mb c ended).2.s.tasks.getD k default).wait = t.wait := by
  unfold holdsStart
  simp only [Id.run_bind, Id.run_pure, Rows.id_pure, Rows.id_run, hkk]
  split
  · unfold holdRetro
    simp only [Id.run_bind, Id.run_pure, Rows.id_pure, Rows.id_run]
    split <;> simp only [Rows.emit_tasks, Rows.tellEnded_tasks, Rows.ite_s_tasks, Rows.ite_id_s_tasks,
      putTask_getD hkl, ite_self]
  · split
    · unfold awaitChildren
      simp only [Id.run_bind, Id.run_pure, Rows.id_pure, Rows.id_run, Rows.id_bind]
      split <;> simp only [Rows.emit_tasks, putTask_getD hkl]
    · split
      · simp only [putTask_getD hkl]
      · rw [hget]

/-- `enterReady` leaves the task it enters, at its index, waiting as it did. -/
theorem enterReady_wait (st : Stepping) (t : Task) (step : LineStep) (claim : String) (mb : Bool) (c : Handoff)
    (reason : String) (ended : Notice) (fromAgent : Bool) (failed : FailedInput) (k : Nat)
    (hkk : (taskIndex st.s.tasks t.id).1 = k) (hkl : k < st.s.tasks.length) (hget : st.s.tasks.getD k default = t) :
    ((enterReady st t step claim mb c reason ended fromAgent failed).s.tasks.getD k default).wait = t.wait := by
  have hP : ∀ (l : List Task) (hl : l = st.s.tasks ∨
      l = putTask st.s.tasks (taskIndex st.s.tasks t.id).1 { t with state := TaskVerifying }),
      (l.getD k default).wait = t.wait := by
    intro l hl
    rcases hl with rfl | rfl
    · rw [hget]
    · rw [hkk, putTask_getD hkl]
  apply hP
  unfold enterReady
  simp only [Id.run_bind, Id.run_pure, Rows.id_pure, Rows.id_run, Rows.id_bind, Rows.ite_s_tasks,
    Rows.ite_id_s_tasks, ite_self, Rows.emit_tasks, Rows.tellEnded_tasks, Rows.owe_tasks,
    Rows.rememberRunningAgent_tasks, Rows.mootOwed_tasks, Rows.mootAgentTask_tasks, Rows.takeMerge_tasks]
  repeat' split
  all_goals first | exact Or.inl rfl | exact Or.inr rfl

/-- `enter` leaves the task it enters, at its index, waiting as it did, or for its agent. -/
theorem enter_wait (st : Stepping) (t : Task) (mb : Bool) (c : Handoff) (reason : String) (ended : Notice) (k : Nat)
    (hkk : (taskIndex st.s.tasks t.id).1 = k) (hkl : k < st.s.tasks.length) (hget : st.s.tasks.getD k default = t) :
    ((enter st t mb c reason ended).s.tasks.getD k default).wait = t.wait ∨
      ((enter st t mb c reason ended).s.tasks.getD k default).wait = WaitAgent := by
  have hk : Rows.key t = Rows.key (st.s.tasks.getD (taskIndex st.s.tasks t.id).1 default) := by rw [hkk, hget]
  have hf := Rows.holdsStart_frame (forgetRunningAgent st t.id) t mb c ended
    (by rw [Rows.forgetRunningAgent_tasks]; exact hk)
  rw [Rows.forgetRunningAgent_tasks, hkk] at hf
  have hH := holdsStart_wait (forgetRunningAgent st t.id) t mb c ended k
    (by rw [Rows.forgetRunningAgent_tasks]; exact hkk) (by rw [Rows.forgetRunningAgent_tasks]; exact hkl)
    (by rw [Rows.forgetRunningAgent_tasks]; exact hget)
  unfold enter
  simp only [Id.run_bind, Id.run_pure, Rows.id_pure, Rows.id_run]
  generalize holdsStart (forgetRunningAgent st t.id) t mb c ended = p at hf hH ⊢
  obtain ⟨holds, st2⟩ := p
  dsimp only at hf hH ⊢
  have hi : (taskIndex st2.s.tasks t.id).1 = k := by rw [hf.taskIndex t.id, hkk]
  have hl2 : k < st2.s.tasks.length := by rw [hf.1]; exact hkl
  have hself : (taskIndex st2.s.tasks (st2.s.tasks.getD k default).id).1 = k := by
    rw [← hi]; exact Rows.taskIndex_getD_self st2.s.tasks t.id
  rw [hi]
  split
  · rw [Rows.rememberHeldRetroAgent_tasks]; exact Or.inl hH
  · split
    · simp only [Rows.tellEnded_tasks]; exact Or.inl hH
    · split
      · split
        all_goals
          simp only [Rows.tellEnded_tasks, Rows.waitAgent_tasks, Rows.mootOwed_tasks]
          rw [hself, putTask_getD hl2]
          exact Or.inr rfl
      · rw [enterReady_wait _ _ _ _ _ _ _ _ _ _ k hself hl2 rfl]
        exact Or.inl hH

/-! ## A pass's moves -/

/-- The pass recorded of a task that already waits for its attestation is that task, its wait changed. -/
theorem passRecorded_waits (st : Stepping) (j : Nat) (hw : (st.s.tasks.getD j default).wait = WaitAttestation) :
    passRecorded st j = (st.s.tasks.getD j default, true) := by
  unfold passRecorded
  dsimp only
  split
  · rename_i hcond
    simp only [Bool.and_eq_true, bne_iff_ne, ne_eq] at hcond
    exact absurd hw hcond.1.2
  · rw [hw]
    rfl

/-- A move held at the merge's gate leaves the task, which waited for its attestation and had not passed, as it was. -/
theorem passAttested_held_task (st : Stepping) (j : Nat) (hj : j < st.s.tasks.length)
    (hw : (st.s.tasks.getD j default).wait = WaitAttestation) (hs : (st.s.tasks.getD j default).state ≠ TaskPassed)
    (h : (passAttested st j).1 = true) : (passAttested st j).2.s.tasks.getD j default = st.s.tasks.getD j default := by
  rw [passAttested_eq, recordThen_eq, passRecorded_waits st j hw] at h ⊢
  dsimp only at h ⊢
  rw [passGate_eq] at h ⊢
  generalize ht : st.s.tasks.getD j default = t at hw hs h ⊢
  have hA : ({ st with s.tasks := putTask st.s.tasks j t } : Stepping).s.tasks.getD j default = t := getD_set_self hj
  have hW := whole_mergeAttested { st with s.tasks := putTask st.s.tasks j t } j
  have hl : j < (mergeAttested { st with s.tasks := putTask st.s.tasks j t } j).2.s.tasks.length := by
    rw [hW.1.length]; simpa [putTask] using hj
  generalize mergeAttested { st with s.tasks := putTask st.s.tasks j t } j = M at hW hl h ⊢
  obtain ⟨attested, M⟩ := M
  have hMj : M.s.tasks.getD j default = t := by
    have := hW.2 j
    rw [hA] at this
    exact this.of_ne hs
  have hwait : waitAttestation M j = M := by
    unfold waitAttestation
    simp only [hMj, hw, bne_self_eq_false, Bool.false_eq_true, ↓reduceIte]
  by_cases hg : (st.s.attests && merges t && lastStepOf t && decide (t.«at» < Int64.ofNat t.line.length)) = true
  · rw [if_pos hg] at h ⊢
    by_cases hna : (!(attested, M).1) = true
    · rw [if_pos hna]
      dsimp only
      rw [hwait, hMj]
    · rw [if_neg hna] at h
      split at h <;> exact absurd h Bool.false_ne_true
  · rw [if_neg hg] at h
    simp only [↓reduceIte] at h
    exact absurd h Bool.false_ne_true

/-- A move the merge's gate lets through leaves the task, which waited for its attestation, waiting for nothing. -/
theorem passAttested_through_wait (st : Stepping) (j : Nat) (hj : j < st.s.tasks.length)
    (hw : (st.s.tasks.getD j default).wait = WaitAttestation) (h : (passAttested st j).1 = false) :
    ((passAttested st j).2.s.tasks.getD j default).wait = "" := by
  rw [passAttested_eq, recordThen_eq, passRecorded_waits st j hw] at h ⊢
  dsimp only at h ⊢
  rw [passGate_eq] at h ⊢
  generalize ht : st.s.tasks.getD j default = t at hw h ⊢
  have hW := whole_mergeAttested { st with s.tasks := putTask st.s.tasks j t } j
  have hl : j < (mergeAttested { st with s.tasks := putTask st.s.tasks j t } j).2.s.tasks.length := by
    rw [hW.1.length]; simpa [putTask] using hj
  generalize mergeAttested { st with s.tasks := putTask st.s.tasks j t } j = M at hW hl h ⊢
  obtain ⟨attested, M⟩ := M
  dsimp only at hl h ⊢
  by_cases hg : (st.s.attests && merges t && lastStepOf t && decide (t.«at» < Int64.ofNat t.line.length)) = true
  · rw [if_pos hg] at h ⊢
    by_cases hna : (!attested) = true
    · rw [if_pos hna] at h
      exact absurd h (by simp)
    · rw [if_neg hna] at h ⊢
      by_cases hc : ((M.s.tasks.getD j default).wait != "") = true
      · rw [if_pos hc]
        dsimp only
        rw [putTask_getD hl]
      · rw [if_neg hc]
        simpa using hc
  · rw [if_neg hg]
    simp only [↓reduceIte]
    rw [putTask_getD hj]

/-- A move on leaves the task it moves waiting for its attestation only where the gate held it, as it was. -/
theorem moveOn_waits (x : Stepping) (j : Nat) (c : Handoff) (n : Notice) (w : StepRecord)
    (hj : j < x.s.tasks.length) (hN : (x.s.tasks.map (·.id)).Nodup)
    (hw : (x.s.tasks.getD j default).wait = WaitAttestation) (hs : (x.s.tasks.getD j default).state ≠ TaskPassed) :
    (((moveOn x j c n w).s.tasks.getD j default).state = TaskRunning →
      ((moveOn x j c n w).s.tasks.getD j default).wait = WaitAttestation →
      (moveOn x j c n w).s.tasks.getD j default = x.s.tasks.getD j default) := by
  have hF := (passAttested_frame x j).1
  intro hrun hwa
  revert hrun hwa
  unfold moveOn
  dsimp only [Id.run, pure, bind]
  have hheld := passAttested_held_task x j hj hw hs
  have hthru := passAttested_through_wait x j hj hw
  generalize passAttested x j = p at hF hheld hthru ⊢
  obtain ⟨held, st1⟩ := p
  have hwt : ((x.s.tasks.getD j default).wait == WaitAttestation) = true := by rw [hw]; rfl
  cases held
  · simp only [Bool.false_eq_true, ↓reduceIte]
    have hl1 : j < st1.s.tasks.length := by rw [hF.1.length]; exact hj
    have hw1 : (st1.s.tasks.getD j default).wait = "" := hthru rfl
    have hN1 : (st1.s.tasks.map (·.id)).Nodup := by rw [hF.1.2.2.1]; exact hN
    generalize hT : st1.s.tasks.getD j default = T at hw1
    have hM := Rows.mootOwed_tasks st1 (fun o => o.task == T.id && o.place == T.«at») Core.NoLongerWanted
    generalize mootOwed st1 (fun o => o.task == T.id && o.place == T.«at») Core.NoLongerWanted = st2 at hM ⊢
    rw [← hM] at hl1 hN1 hT
    split
    · intro hrun _
      have hl3 : j < (forgetRunningAgent st2 T.id).s.tasks.length := by
        rw [Rows.forgetRunningAgent_tasks]; exact hl1
      rw [Rows.emit_tasks, Rows.tellEnded_tasks] at hrun
      dsimp only at hrun
      rw [putTask_getD hl3] at hrun
      dsimp only at hrun
      unfold doneState at hrun
      split at hrun <;> exact absurd hrun (by decide)
    · intro _ hwa
      have hN2 : ((putTask st2.s.tasks j { T with «at» := T.«at» + 1 }).map (·.id)).Nodup := by
        rw [putTask, map_id_set (by rw [hT])]; exact hN1
      have hl2 : j < (putTask st2.s.tasks j { T with «at» := T.«at» + 1 }).length := by simpa [putTask] using hl1
      have hti : (taskIndex (putTask st2.s.tasks j { T with «at» := T.«at» + 1 })
          ({ T with «at» := T.«at» + 1 } : Task).id).1 = j := by
        have := taskIndex_nodup hN2 hl2
        simp only [putTask, getD_set_self hl1] at this ⊢
        rw [this]
      have hE := enter_wait { st2 with s.tasks := putTask st2.s.tasks j { T with «at» := T.«at» + 1 } }
        { T with «at» := T.«at» + 1 } false c "" n j hti hl2 (putTask_getD hl1)
      simp only [Rows.emit_tasks] at hwa
      rcases hE with hE | hE
      · rw [hE] at hwa
        rw [hw1] at hwa
        exact absurd hwa (by decide)
      · rw [hE] at hwa
        exact absurd hwa (by decide)
  · simp only [↓reduceIte, hwt, Bool.not_true, Bool.false_eq_true]
    intro _ _
    exact hheld rfl

/-- A rejoin leaves the task at its index as it was, or waiting for its join. -/
theorem rejoin_task (st : Stepping) (j : Nat) (hj : j < st.s.tasks.length) :
    (rejoinAttester st j).s.tasks.getD j default = st.s.tasks.getD j default ∨
      ((rejoinAttester st j).s.tasks.getD j default).wait = WaitJoin := by
  unfold rejoinAttester
  dsimp only [Id.run, pure, bind]
  split
  · exact Or.inl rfl
  · right
    rw [Rows.emit_tasks]
    dsimp only
    rw [putTask_getD (by rw [Rows.mootOwed_tasks]; exact hj)]

/-- A review entered again leaves the task at its index waiting for nothing or for its agent, not for its
attestation. -/
theorem reenter_wait (x : Stepping) (n : Nat) (hn : n < x.s.tasks.length) (hN : (x.s.tasks.map (·.id)).Nodup)
    (hp : (stepAt (x.s.tasks.getD n default) (x.s.tasks.getD n default).«at»).1.phase = Reviewing) :
    ((reenterReview x n).s.tasks.getD n default).wait ≠ WaitAttestation := by
  rw [reenterReview_eq x n hn hN hp]
  generalize hT : x.s.tasks.getD n default = T
  have hN2 : ((putTask x.s.tasks n { T with wait := "" }).map (·.id)).Nodup := by
    rw [putTask, map_id_set (by rw [hT])]; exact hN
  have hl2 : n < (putTask x.s.tasks n { T with wait := "" }).length := by simpa [putTask] using hn
  have hti : (taskIndex (putTask x.s.tasks n { T with wait := "" }) ({ T with wait := "" } : Task).id).1 = n := by
    have := taskIndex_nodup hN2 hl2
    simp only [putTask, getD_set_self hn] at this ⊢
    rw [this]
  have hE := enter_wait { x with s.tasks := putTask x.s.tasks n { T with wait := "" } } { T with wait := "" } false
    default "" default n hti hl2 (putTask_getD hn)
  rcases hE with hE | hE <;> rw [hE] <;> simp [WaitAttestation, WaitAgent]

/-- One pass of the settle leaves each task it holds running and waiting for its attestation as it found it. -/
theorem waits_pass (st : Stepping) (hN : (st.s.tasks.map (·.id)).Nodup) : Waits st (settlePass st) := by
  unfold settlePass
  dsimp only [Id.run, pure, bind]
  split
  · exact Waits.refl st
  · have hW := whole_finishAttested st
    have h0 : Inv st (finishAttested st).s.tasks 0 (finishAttested st) ∧ Waits st (finishAttested st) := by
      refine ⟨?_, (Waits.refl st).whole hW⟩
      obtain ⟨⟨ha, hm, hid, l, hl⟩, hd⟩ := hW
      refine ⟨⟨ha, hm, hid, l, hl, fun j => ?_⟩, fun k _ => DoneOrSame.refl _⟩
      rcases hd j with h | ⟨hp, h⟩
      · exact Or.inl h
      · exact Or.inr (Or.inl ⟨hp, h⟩)
    refine (forIn_pos (P := fun n x => Inv st (finishAttested st).s.tasks n x ∧ Waits st x) _ _ _ h0 ?_).2
    intro n hn x hx
    have hids : (finishAttested st).s.tasks.map (·.id) = st.s.tasks.map (·.id) := hW.1.2.2.1
    have hxl : n < x.s.tasks.length := by
      rw [length_of_ids hx.1.1.2.2.1, ← length_of_ids hids]; exact hn
    have hxN : (x.s.tasks.map (·.id)).Nodup := by rw [hx.1.1.2.2.1]; exact hN
    have hti : taskIndex x.s.tasks ((finishAttested st).s.tasks.getD n default).id = (n, true) := by
      rw [← getD_id (hx.1.1.2.2.1.trans hids.symm) n]
      exact taskIndex_nodup hxN hxl
    have hrej : Inv st (finishAttested st).s.tasks (n + 1) (rejoinAttester x n) ∧ Waits st (rejoinAttester x n) :=
      ⟨rejoin_step hx.1, hx.2.frame (rejoin_frame x n).1 fun _ hw => by
        rcases rejoin_task x n hxl with h | h
        · exact h
        · rw [h] at hw; exact absurd hw (by decide)⟩
    try dsimp only
    rw [hti]
    try dsimp only
    split
    · exact ⟨_, rfl, hrej⟩
    split
    · exact ⟨_, rfl, hx.1.skip, hx.2⟩
    rename_i hB
    obtain ⟨hr, hw⟩ := guard_bools hB
    have hS := hW.2
    have hxn : x.s.tasks.getD n default = (finishAttested st).s.tasks.getD n default :=
      (hx.1.2 n (Nat.le_refl n)).of_ne (by rw [hr]; exact running_ne_passed)
    have hxw : (x.s.tasks.getD n default).wait = WaitAttestation := by rw [hxn]; exact hw
    have hxs : (x.s.tasks.getD n default).state ≠ TaskPassed := by rw [hxn, hr]; exact running_ne_passed
    repeat' split
    all_goals refine ⟨_, rfl, ?_⟩
    all_goals first
      | with_reducible exact ⟨hx.1.skip, hx.2⟩
      | with_reducible exact hrej
      | (rename_i hg
         with_reducible exact ⟨reenter_step hx.1 hS hxl hxN hr hw (review_of_guard hg),
          hx.2.frame (reenter_frame x n hxl hxN (by rw [hxn]; exact review_of_guard hg)).1
            (fun _ hwa => absurd hwa (reenter_wait x n hxl hxN (by rw [hxn]; exact review_of_guard hg)))⟩)
      | exact ⟨move_step hx.1 hS hxl hxN hr hw _ _ _ (endingOf_task _ _ _ _ _),
          hx.2.frame (moveOn_frame x n _ _ _ hxl hxN).1 (moveOn_waits x n _ _ _ hxl hxN hxw hxs)⟩

/-- A rejoin leaves each task running and waiting for its attestation as it found it. -/
theorem waits_rejoin (x : Stepping) (n : Nat) : Waits x (rejoinAttester x n) := by
  refine (Waits.refl x).frame (rejoin_frame x n).1 fun hs hw => ?_
  by_cases hn : n < x.s.tasks.length
  · rcases rejoin_task x n hn with h | h
    · exact h
    · rw [h] at hw; exact absurd hw (by decide)
  · have hl : (rejoinAttester x n).s.tasks.length = x.s.tasks.length :=
      length_of_ids (rejoin_frame x n).1.1.2.2.1
    have h1 : (rejoinAttester x n).s.tasks.getD n default = default := by
      simp [List.getD_eq_getElem?_getD, List.getElem?_eq_none (by omega : (rejoinAttester x n).s.tasks.length ≤ n)]
    have h2 : x.s.tasks.getD n default = default := by
      simp [List.getD_eq_getElem?_getD, List.getElem?_eq_none (by omega : x.s.tasks.length ≤ n)]
    rw [h1, h2]

/-- The rerun of the done attesters leaves each task running and waiting for its attestation as it found it. -/
theorem waits_rerun (st : Stepping) : Waits st (rerunDone st) :=
  SettleRepeat.rerunDone_inv (Waits st) (fun x n hx => hx.trans (waits_rejoin x n)) st (Waits.refl st)

/-- One pass of the settle, the rerun then `settlePass`, leaves each task running and waiting for its attestation as
it found it. -/
theorem waits_passDone (st : Stepping) (hN : (st.s.tasks.map (·.id)).Nodup) : Waits st (settlePassDone st) := by
  have hN' : ((rerunDone st).s.tasks.map (·.id)).Nodup := by rw [(settled_rerun st).2.2.1]; exact hN
  exact (waits_rerun st).trans (waits_pass _ hN')

/-- The settle, its pass repeated until a pass changes nothing, leaves each task it holds running and waiting for its
attestation as its input held it. -/
theorem waits_settle (st : Stepping) (hN : (st.s.tasks.map (·.id)).Nodup) : Waits st (settleAttestations st) :=
  SettleRepeat.settle_rel (fun x => (x.s.tasks.map (·.id)).Nodup)
    (fun x hx => by rw [(settled_passDone x hx).2.2.1]; exact hx) Waits Waits.refl
    (fun _ _ _ => Waits.trans) waits_passDone st hN
/-! ## A task that waits for its join stays so -/

/-- `x` keeps each task `st0` holds running and waiting for its join. -/
def Joins (st0 x : Stepping) : Prop :=
  ∀ j, (st0.s.tasks.getD j default).state = TaskRunning → (st0.s.tasks.getD j default).wait = WaitJoin →
    x.s.tasks.getD j default = st0.s.tasks.getD j default

theorem Joins.refl (a : Stepping) : Joins a a := fun _ _ _ => rfl

theorem Joins.trans {a b c : Stepping} (h1 : Joins a b) (h2 : Joins b c) : Joins a c := fun j hs hw => by
  have h := h1 j hs hw
  rw [h2 j (by rw [h]; exact hs) (by rw [h]; exact hw), h]

theorem Joins.frame {a b c : Stepping} {j : Nat} (h1 : Joins a b) (h2 : Frame j b c)
    (hj : (a.s.tasks.getD j default).state = TaskRunning → (a.s.tasks.getD j default).wait = WaitJoin →
      c.s.tasks.getD j default = b.s.tasks.getD j default) : Joins a c := by
  intro i hs hw
  by_cases hi : i = j
  · subst hi
    rw [hj hs hw]
    exact h1 i hs hw
  · have hb := h1 i hs hw
    rw [(h2.2 i hi).of_ne (by rw [hb, hs]; exact running_ne_passed), hb]

/-- The finish keeps `Inv` at its start and each task that runs and waits for its join: it makes done only passed tasks. -/
theorem joins_finish (st : Stepping) :
    Inv st (finishAttested st).s.tasks 0 (finishAttested st) ∧ Joins st (finishAttested st) := by
  have hW := whole_finishAttested st
  refine ⟨?_, fun j hs _ => (hW.2 j).of_ne (by rw [hs]; exact running_ne_passed)⟩
  obtain ⟨⟨ha, hm, hid, l, hl⟩, hd⟩ := hW
  refine ⟨⟨ha, hm, hid, l, hl, fun j => ?_⟩, fun k _ => DoneOrSame.refl _⟩
  rcases hd j with h | ⟨hp, h⟩
  · exact Or.inl h
  · exact Or.inr (Or.inl ⟨hp, h⟩)

/-- **One pass of the settle keeps each task that runs and waits for its join**: the finish makes done only passed
tasks, the rejoins take only passed, idle or waiting-for-attestation tasks, and the moves and the reviews entered again
only tasks waiting for their attestation. -/
theorem joins_pass (st : Stepping) (hN : (st.s.tasks.map (·.id)).Nodup) : Joins st (settlePass st) := by
  unfold settlePass
  dsimp only [Id.run, pure, bind]
  split
  · exact Joins.refl st
  · have hW := whole_finishAttested st
    have hFj : ∀ j, (st.s.tasks.getD j default).state = TaskRunning →
        (finishAttested st).s.tasks.getD j default = st.s.tasks.getD j default := fun j hs =>
      (hW.2 j).of_ne (by rw [hs]; exact running_ne_passed)
    refine (forIn_pos (P := fun n x => Inv st (finishAttested st).s.tasks n x ∧ Joins st x) _ _ _
      (joins_finish st) ?_).2
    intro n hn x hx
    have hids : (finishAttested st).s.tasks.map (·.id) = st.s.tasks.map (·.id) := hW.1.2.2.1
    have hxl : n < x.s.tasks.length := by
      rw [length_of_ids hx.1.1.2.2.1, ← length_of_ids hids]; exact hn
    have hxN : (x.s.tasks.map (·.id)).Nodup := by rw [hx.1.1.2.2.1]; exact hN
    have hti : taskIndex x.s.tasks ((finishAttested st).s.tasks.getD n default).id = (n, true) := by
      rw [← getD_id (hx.1.1.2.2.1.trans hids.symm) n]
      exact taskIndex_nodup hxN hxl
    try dsimp only
    rw [hti]
    try dsimp only
    split
    · rename_i hc
      refine ⟨_, rfl, rejoin_step hx.1, hx.2.frame (rejoin_frame x n).1 fun hs hw => ?_⟩
      exfalso
      rw [hFj n hs, hs, hw] at hc
      have h1 : TaskRunning ≠ TaskPassed := by decide
      have h2 : WaitJoin ≠ "" := by decide
      simp [h1, h2] at hc
    split
    · exact ⟨_, rfl, hx.1.skip, hx.2⟩
    rename_i hB
    obtain ⟨hr, hw⟩ := guard_bools hB
    have hS := hW.2
    have hno : (st.s.tasks.getD n default).state = TaskRunning → (st.s.tasks.getD n default).wait = WaitJoin →
        False := fun hs hj => by
      rw [hFj n hs, hj] at hw; exact absurd hw (by decide)
    have hxn : x.s.tasks.getD n default = (finishAttested st).s.tasks.getD n default :=
      (hx.1.2 n (Nat.le_refl n)).of_ne (by rw [hr]; exact running_ne_passed)
    repeat' split
    all_goals refine ⟨_, rfl, ?_⟩
    all_goals first
      | with_reducible exact ⟨hx.1.skip, hx.2⟩
      | with_reducible exact ⟨rejoin_step hx.1, hx.2.frame (rejoin_frame x n).1 fun hs hj => (hno hs hj).elim⟩
      | (rename_i hg
         with_reducible exact ⟨reenter_step hx.1 hS hxl hxN hr hw (review_of_guard hg),
          hx.2.frame (reenter_frame x n hxl hxN (by rw [hxn]; exact review_of_guard hg)).1
            fun hs hj => (hno hs hj).elim⟩)
      | exact ⟨move_step hx.1 hS hxl hxN hr hw _ _ _ (endingOf_task _ _ _ _ _),
          hx.2.frame (moveOn_frame x n _ _ _ hxl hxN).1 fun hs hj => (hno hs hj).elim⟩

end SettleWaits

end Workflow

end ProgressLine
