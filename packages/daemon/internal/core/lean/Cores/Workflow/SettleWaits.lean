import Cores.Workflow.ProofsSettle
import Cores.Workflow.Rows.EnterFields

/-!
# A task the settle leaves waiting for its attestation is one it found so

The settle of the attestations repeats its pass until a pass changes nothing. A later pass moves on only a task that
runs and waits for its attestation where it stands, and every such task is one the settle's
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

theorem holdsStart_wait (st : Stepping) (t : Task) (mb : Bool) (c : Handoff) (ended : Notice) {reason : String}
    (k : Nat) (hkk : (taskIndex st.s.tasks t.id).1 = k) (hkl : k < st.s.tasks.length)
    (hget : st.s.tasks.getD k default = t) :
    ((holdsStart st t mb c ended reason).2.s.tasks.getD k default).wait = t.wait := by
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
  have hf := Rows.holdsStart_frame (forgetRunningAgent st t.id) t mb c ended (reason := reason)
    (by rw [Rows.forgetRunningAgent_tasks]; exact hk)
  rw [Rows.forgetRunningAgent_tasks, hkk] at hf
  have hH := holdsStart_wait (forgetRunningAgent st t.id) t mb c ended (reason := reason) k
    (by rw [Rows.forgetRunningAgent_tasks]; exact hkk) (by rw [Rows.forgetRunningAgent_tasks]; exact hkl)
    (by rw [Rows.forgetRunningAgent_tasks]; exact hget)
  unfold enter
  simp only [Id.run_bind, Id.run_pure, Rows.id_pure, Rows.id_run]
  generalize holdsStart (forgetRunningAgent st t.id) t mb c ended reason = p at hf hH ⊢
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

/-- The pass recorded of a task that already waits for its attestation is that task as it was, its flag `true` (its
wait changes). -/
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
    (hn : (passRetryAt st j).1 = false)
    (h : (passAttested st j).1 = true) : (passAttested st j).2.s.tasks.getD j default = st.s.tasks.getD j default := by
  rw [passAttested_noRetry hn, passRecorded_waits st j hw] at h ⊢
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
  have hn := passRetryAt_false_of_pass h
  rw [passAttested_noRetry hn, passRecorded_waits st j hw] at h ⊢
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

/-- The retry's return enters with no attestation wait. Entry may keep that wait empty or wait
for an agent; the failure mark writes only the effect and held start. -/
theorem returnInputAt_no_wait (st : Stepping) (j : Nat) (id : String) (p : Int64) (c : Handoff)
    (hj : j < st.s.tasks.length) (hN : (st.s.tasks.map (·.id)).Nodup) :
    ((returnInput st id p default c j).s.tasks.getD j default).wait ≠ WaitAttestation := by
  rw [returnInputAt_eq]
  dsimp only
  let T := st.s.tasks.getD j default
  let U := { T with «at» := p, state := TaskRunning, wait := "", pass := T.pass + 1 }
  let L := leftFrom st T p
  let B := { L with s.tasks := putTask L.s.tasks j U }
  let E := enter B U true c "" default
  let M := { E with effects := oweFailedFrom E.effects L.effects.length id default }
  have hm : B.s.tasks = st.s.tasks.set j U := by
    change putTask L.s.tasks j U = _
    rw [(same_leftFrom st T p).1]
    rfl
  have hB : j < B.s.tasks.length := by rw [hm, List.length_set]; exact hj
  have hget : B.s.tasks.getD j default = U := by rw [hm, getD_set_self hj]
  have hi : (taskIndex B.s.tasks U.id).1 = j := by
    rw [← hget]
    have hId : (st.s.tasks.getD j default).id = U.id := rfl
    exact congrArg Prod.fst (taskIndex_nodup (by rw [hm, map_id_set hId]; exact hN) hB)
  obtain ⟨_, hw⟩ := markAgentWait_eq M L.effects.length id default
  change ((markAgentWait M L.effects.length id default).s.tasks.getD j default).wait ≠ WaitAttestation
  rw [hw]
  change (E.s.tasks.getD j default).wait ≠ WaitAttestation
  rcases enter_wait B U true c "" default j hi hB hget with h | h
  · rw [h]
    exact (by decide : ("" : String) ≠ WaitAttestation)
  · rw [h]
    decide

theorem retry_waits_self (x : Stepping) (j : Nat) (hj : j < x.s.tasks.length) (hN : (x.s.tasks.map (·.id)).Nodup)
    (hw : (x.s.tasks.getD j default).state = TaskRunning → (x.s.tasks.getD j default).wait = WaitAttestation) :
    let T := (retryPullRequestAttester x j).2.s.tasks.getD j default
    T.state = TaskRunning → T.wait = WaitAttestation → T = x.s.tasks.getD j default := by
  let B := ownRetryBase x j
  have hf : Frame j x B := by
    unfold B ownRetryBase
    split
    · exact Frame.refl _ _
    · exact frame_waitAttestation _ _
  have hB : j < B.s.tasks.length := by rw [hf.1.length]; exact hj
  have hBN : (B.s.tasks.map (·.id)).Nodup := by rw [hf.1.2.2.1]; exact hN
  rw [retryPullRequestAttester_eq]
  dsimp only
  split
  · exact fun _ _ => rfl
  · split
    · rw [(same_readForward _ _ _).1]
      unfold ownRetryBase
      split
      · exact fun _ _ => rfl
      · obtain ⟨ra, hwait⟩ := waitAttestation_spec x j
        rw [hwait]
        split
        · simp only [putTask, getD_set_self hj]
          intro hs _
          simp only [hw hs]
        · exact fun _ _ => rfl
    · split
      · intro hrun hwait
        change (waitVerifying B j).s.tasks.getD j default = _
        have hcase := waitVerifying_getD_self B j hB
        rw [hcase] at hrun hwait
        by_cases hh : holdable (B.s.tasks.getD j default) = true
        · simp only [verifyingHeld, hh, ↓reduceIte] at hwait
          exact absurd hwait (by decide)
        · simp only [verifyingHeld, hh, Bool.false_eq_true, ↓reduceIte] at hrun hwait
          exact (hh (by simp only [holdable, hrun, hwait, beq_self_eq_true, Bool.and_true, Bool.or_true])).elim
      · exact fun _ hw => (returnInputAt_no_wait B j _ _ _ hB hBN hw).elim

/-- A move on leaves the task it moves waiting for its attestation only where the gate held it, as it was. -/
theorem moveOn_waits (x : Stepping) (j : Nat) (c : Handoff) (n : Notice) (w : StepRecord)
    (hj : j < x.s.tasks.length) (hN : (x.s.tasks.map (·.id)).Nodup)
    (hw : (x.s.tasks.getD j default).wait = WaitAttestation) (hs : (x.s.tasks.getD j default).state ≠ TaskPassed) :
    (((moveOn x j c n w).s.tasks.getD j default).state = TaskRunning →
      ((moveOn x j c n w).s.tasks.getD j default).wait = WaitAttestation →
      (moveOn x j c n w).s.tasks.getD j default = x.s.tasks.getD j default) := by
  by_cases hr : (passRetryAt x j).1 = true
  · rw [moveOn_retry_eq hr, hw]
    simp only [beq_self_eq_true, ↓reduceIte]
    exact retry_waits_self x j hj hN (fun _ => hw)
  have hn := Bool.of_not_eq_true hr
  have hF := (passAttested_frame x j hn).1
  intro hrun hwa
  revert hrun hwa
  unfold moveOn
  dsimp only [Id.run, pure, bind]
  have hheld := passAttested_held_task x j hj hw hs hn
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

/-- A rejoin preserves the task, emits its join and waits for it, or writes only the verifying wait on a holdable
task while a task verifies. -/
theorem rejoin_task (st : Stepping) (j : Nat) (hj : j < st.s.tasks.length) (carried : Bool := false) :
    (rejoinAttester st j carried).s.tasks.getD j default = st.s.tasks.getD j default ∨
      (((rejoinAttester st j carried).s.tasks.getD j default).wait = WaitJoin ∧
        ∃ l, (rejoinAttester st j carried).effects = st.effects ++ l ∧
          ∃ f ∈ l, f.kind = EffectJoin ∧ f.join.task = (st.s.tasks.getD j default).id) ∨
      (holdable (st.s.tasks.getD j default) = true ∧ aTaskVerifies st.s.tasks = true ∧
        (st.s.tasks.getD j default).wait ≠ WaitVerifying ∧
        (rejoinAttester st j carried).s.tasks.getD j default = { st.s.tasks.getD j default with wait := WaitVerifying }) := by
  rcases (rejoin_frame st j carried).2 with he | ⟨hv, hp, hw, -, he⟩ | ⟨-, -, hw, he⟩
  · exact Or.inl (by rw [he])
  · exact Or.inr (Or.inr ⟨hp, hv, hw, he⟩)
  · exact Or.inr (Or.inl ⟨hw hj, he⟩)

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
    have hrej (carried : Bool) :
        Inv st (finishAttested st).s.tasks (n + 1) (rejoinAttester x n carried) ∧ Waits st (rejoinAttester x n carried) :=
      ⟨rejoin_step hx.1 hW.2, hx.2.frame (rejoin_frame x n carried).1 fun _ hw => by
        rcases rejoin_task x n hxl carried with h | ⟨h, -⟩ | ⟨-, -, -, h⟩
        · exact h
        · rw [h] at hw; exact absurd hw (by decide)
        · rw [h] at hw
          exact absurd (show WaitVerifying = WaitAttestation from hw) (by decide)⟩
    try dsimp only
    rw [hti]
    try dsimp only
    let S := (finishAttested st).s.tasks
    have hretry (hpr : (S.getD n default).pullRequestWork = true) (hp : (S.getD n default).state = TaskPassed) :
        Inv st S (n + 1) (retryPullRequestAttester x n).2 ∧ Waits st (retryPullRequestAttester x n).2 := by
      refine ⟨retry_step hx.1 hW.2 hxl hxN hpr hp,
        hx.2.frame (frame_retryPullRequestAttester x n hxl hxN) (retry_waits_self x n hxl hxN ?_)⟩
      intro hr
      rcases hx.1.2 n (Nat.le_refl n) with he | ⟨-, he⟩
      · rw [he, hp] at hr
        exact (running_ne_passed hr.symm).elim
      · rw [he] at hr
        exact absurd hr (by decide)
    have hmove (c : Handoff) (ended : Notice) (w : StepRecord) (hwt : w.task = (S.getD n default).id)
        (hr : (S.getD n default).state = TaskRunning) (hw : (S.getD n default).wait = WaitAttestation) :
        Inv st S (n + 1) (moveOn x n c ended w) ∧ Waits st (moveOn x n c ended w) := by
      have hxn : x.s.tasks.getD n default = S.getD n default :=
        (hx.1.2 n (Nat.le_refl n)).of_ne (by rw [hr]; exact running_ne_passed)
      have hxw : (x.s.tasks.getD n default).wait = WaitAttestation := by rw [hxn]; exact hw
      have hxs : (x.s.tasks.getD n default).state ≠ TaskPassed := by rw [hxn, hr]; exact running_ne_passed
      have hF : Frame n x (moveOn x n c ended w) := by
        cases hb : (passRetryAt x n).1
        · exact (moveOn_frame x n c ended w hxl hxN hb).1
        · exact moveOn_retry_frame hxl hxN hb
      refine ⟨?_, hx.2.frame hF (moveOn_waits x n c ended w hxl hxN hxw hxs)⟩
      cases hb : (passRetryAt x n).1
      · exact move_step hx.1 hW.2 hxl hxN hb hr hw c ended w hwt
      · exact move_step_retry hx.1 hW.2 hxl hxN hb hr hw c ended w
    repeat' split
    all_goals refine ⟨_, rfl, ?_⟩
    all_goals first
      | with_reducible exact ⟨hx.1.skip, hx.2⟩
      | with_reducible exact hrej _
      | exact hretry (by assumption) (beq_iff_eq.mp (by assumption))
      | (obtain ⟨hr, hw⟩ : (S.getD n default).state = TaskRunning ∧ (S.getD n default).wait = WaitAttestation :=
           guard_bools (by assumption)
         exact hmove _ _ _ (endingOf_task _ _ _ _ _) hr hw)

/-- The settle, its pass repeated until a pass changes nothing, leaves each task it holds running and waiting for its
attestation as its input held it. -/
theorem waits_settle (st : Stepping) (hN : (st.s.tasks.map (·.id)).Nodup) : Waits st (settleAttestations st) :=
  SettleRepeat.settle_rel (fun x => (x.s.tasks.map (·.id)).Nodup)
    (fun x hx => by rw [(settled_pass x hx).2.2.1]; exact hx) Waits Waits.refl
    (fun _ _ _ => Waits.trans) waits_pass st hN

end SettleWaits

end Workflow
