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

/-- A list retry can leave the task waiting at its next step. The guard is read on the actual advanced
row before its wait is written; the end of the source step follows that read's effect prefix. -/
def WaitHop (effects : List Effect) (before after : Task) : Prop :=
  let next := { before with «at» := before.«at» + 1, wait := "" }
  before.wait = WaitAttestation ∧
  ∃ pre : Stepping, ∃ j < pre.s.tasks.length, pre.s.tasks.getD j default = next ∧
    retriesListedInput pre.s next (stepAt next next.«at»).1.role = true ∧
    after = { next with wait := WaitAttestation } ∧ pre.effects <+: effects ∧
    ∃ ended ∈ effects.drop pre.effects.length, ended.kind = EffectEndStep ∧ ended.step.task = before.id

/-- A merging replay can restore its saved completed place instead of taking a next-step wait. -/
def ReplayRestoreHop (effects : List Effect) (before after : Task) : Prop :=
  let base := { before with wait := "" }
  before.wait = WaitAttestation ∧ merges before = true ∧
  ∃ pre : Stepping, ∃ j < pre.s.tasks.length, ∃ resume : Int64,
    pre.s.tasks.getD j default = base ∧
    fallbackReplayNext pre.s base = (resume, true, clearAttestationReplay base) ∧
    after = { clearAttestationReplay base with «at» := resume, wait := WaitAttestation } ∧
    pre.effects <+: effects ∧
    ∃ ended ∈ effects.drop pre.effects.length, ended.kind = EffectEndStep ∧ ended.step.task = before.id

inductive WaitPath (effects : List Effect) (source : Task) : Task → Prop
  | same : WaitPath effects source source
  | next {before after : Task} : WaitPath effects source before → WaitHop effects before after →
      WaitPath effects source after
  | restore {before after : Task} : WaitPath effects source before → ReplayRestoreHop effects before after →
      WaitPath effects source after

theorem WaitHop.mono {a b : List Effect} {u v : Task} (h : WaitHop a u v) (hab : a <+: b) :
    WaitHop b u v := by
  obtain ⟨hw, pre, j, hj, he, hg, hv, hp, endStep, hm, hk⟩ := h
  obtain ⟨rest, rfl⟩ := hab
  refine ⟨hw, pre, j, hj, he, hg, hv, hp.trans ⟨rest, rfl⟩, endStep, ?_, hk⟩
  rw [List.drop_append_of_le_length (List.IsPrefix.length_le hp)]
  exact List.mem_append_left _ hm

theorem ReplayRestoreHop.mono {a b : List Effect} {u v : Task} (h : ReplayRestoreHop a u v) (hab : a <+: b) :
    ReplayRestoreHop b u v := by
  obtain ⟨hw, hg, pre, j, hj, p, he, hReplay, hv, hp, endStep, hm, hk⟩ := h
  obtain ⟨rest, rfl⟩ := hab
  refine ⟨hw, hg, pre, j, hj, p, he, hReplay, hv, hp.trans ⟨rest, rfl⟩, endStep, ?_, hk⟩
  rw [List.drop_append_of_le_length (List.IsPrefix.length_le hp)]
  exact List.mem_append_left _ hm

theorem WaitPath.mono {a b : List Effect} {u v : Task} (h : WaitPath a u v) (hab : a <+: b) :
    WaitPath b u v := by
  induction h with
  | same => exact .same
  | next _ hh ih => exact .next ih (hh.mono hab)
  | restore _ hh ih => exact .restore ih (hh.mono hab)

theorem WaitPath.trans {effects : List Effect} {u v w : Task} (huv : WaitPath effects u v)
    (hvw : WaitPath effects v w) : WaitPath effects u w := by
  induction hvw with
  | same => exact huv
  | next _ hh ih => exact .next ih hh
  | restore _ hh ih => exact .restore ih hh

theorem WaitPath.source {effects : List Effect} {u v : Task} (h : WaitPath effects u v)
    (hr : v.state = TaskRunning) (hw : v.wait = WaitAttestation) :
    u.state = TaskRunning ∧ u.wait = WaitAttestation ∧ u.id = v.id ∧ u.line = v.line := by
  induction h with
  | same => exact ⟨hr, hw, rfl, rfl⟩
  | @next b a _ hh ih =>
    obtain ⟨hw', _, _, _, _, _, e, -⟩ := hh
    have hid : b.id = a.id := by rw [e]
    have hl : b.line = a.line := by rw [e]
    have hr' : b.state = TaskRunning := by rw [e] at hr; exact hr
    obtain ⟨hs₀, hw₀, hid₀, hl₀⟩ := ih hr' hw'
    exact ⟨hs₀, hw₀, hid₀.trans hid, hl₀.trans hl⟩
  | @restore b a _ hh ih =>
    obtain ⟨hw', _, _, _, _, _, _, _, e, -⟩ := hh
    have hid : b.id = a.id := by rw [e]; exact (clearAttestationReplay_id _).symm
    have hl : b.line = a.line := by rw [e]; exact (clearAttestationReplay_line _).symm
    have hr' : b.state = TaskRunning := by
      rw [e] at hr
      change (clearAttestationReplay { b with wait := "" }).state = TaskRunning at hr
      rwa [clearAttestationReplay_state] at hr
    obtain ⟨hs₀, hw₀, hid₀, hl₀⟩ := ih hr' hw'
    exact ⟨hs₀, hw₀, hid₀.trans hid, hl₀.trans hl⟩

/-- Every surviving attestation waiter is an input waiter, either unchanged or advanced through
one or more actual listed retry waits. Effects from each prior step are still present. -/
def Waits (st0 x : Stepping) : Prop :=
  st0.effects <+: x.effects ∧
    ∀ j, (x.s.tasks.getD j default).state = TaskRunning → (x.s.tasks.getD j default).wait = WaitAttestation →
      WaitPath x.effects (st0.s.tasks.getD j default) (x.s.tasks.getD j default)

theorem Waits.refl (a : Stepping) : Waits a a := ⟨⟨[], by simp⟩, fun _ _ _ => .same⟩

theorem Waits.trans {a b c : Stepping} (h1 : Waits a b) (h2 : Waits b c) : Waits a c := by
  refine ⟨h1.1.trans h2.1, fun j hs hw => ?_⟩
  have h := h2.2 j hs hw
  have source := h.source hs hw
  exact ((h1.2 j source.1 source.2.1).mono h2.1).trans h

/-- A task made done from passed runs no more. -/
theorem DoneOrSame.running {x y : Task} (h : DoneOrSame x y) (hs : y.state = TaskRunning) : y = x := by
  rcases h with h | ⟨-, h⟩
  · exact h
  · rw [h] at hs
    simp only at hs
    exact absurd hs (by decide)

theorem Waits.frame {a b c : Stepping} {j : Nat} (h1 : Waits a b) (h2 : Frame j b c)
    (hj : (c.s.tasks.getD j default).state = TaskRunning → (c.s.tasks.getD j default).wait = WaitAttestation →
      WaitPath c.effects (b.s.tasks.getD j default) (c.s.tasks.getD j default)) : Waits a c := by
  obtain ⟨suffix, hsuffix⟩ := h2.1.2.2.2
  have hp : b.effects <+: c.effects := ⟨suffix, hsuffix.symm⟩
  refine ⟨h1.1.trans hp, fun i hs hw => ?_⟩
  by_cases hi : i = j
  · subst hi
    have h := hj hs hw
    have src := h.source hs hw
    exact ((h1.2 i src.1 src.2.1).mono hp).trans h
  · have h := DoneOrSame.running (h2.2 i hi) hs
    rw [h] at hs hw ⊢
    exact (h1.2 i hs hw).mono hp

theorem Waits.whole {a b c : Stepping} (h1 : Waits a b) (h2 : Whole b c) : Waits a c :=
  h1.frame (h2.frame 0) fun hs _ => by rw [DoneOrSame.running (h2.2 0) hs]; exact .same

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

/-- A waiting task that passes its gate keeps its row and clears its wait. -/
theorem passAttested_through_row (st : Stepping) (j : Nat) (hj : j < st.s.tasks.length)
    (hw : (st.s.tasks.getD j default).wait = WaitAttestation)
    (hs : (st.s.tasks.getD j default).state ≠ TaskPassed) (h : (passAttested st j).1 = false) :
    (passAttested st j).2.s.tasks.getD j default = { st.s.tasks.getD j default with wait := "" } := by
  rw [passAttested_eq, recordThen_eq, passRecorded_waits st j hw] at h ⊢
  dsimp only at h ⊢
  rw [passGate_eq] at h ⊢
  generalize ht : st.s.tasks.getD j default = t at hw hs h ⊢
  have hW := whole_mergeAttested { st with s.tasks := putTask st.s.tasks j t } j
  have hl : j < (mergeAttested { st with s.tasks := putTask st.s.tasks j t } j).2.s.tasks.length := by
    rw [hW.1.length]; simpa [putTask] using hj
  generalize mergeAttested { st with s.tasks := putTask st.s.tasks j t } j = M at hW hl h ⊢
  obtain ⟨attested, M⟩ := M
  dsimp only at hl h ⊢
  have hMj : M.s.tasks.getD j default = t := by
    have hrow := hW.2 j
    change DoneOrSame ((putTask st.s.tasks j t).getD j default) (M.s.tasks.getD j default) at hrow
    rw [putTask_getD hj] at hrow
    exact hrow.of_ne hs
  by_cases hg : (st.s.attests && merges t && lastStepOf t && decide (t.«at» < Int64.ofNat t.line.length)) = true
  · rw [if_pos hg] at h ⊢
    by_cases hna : (!attested) = true
    · rw [if_pos hna] at h
      exact absurd h (by simp)
    · rw [if_neg hna] at h ⊢
      rw [hMj, hw]
      exact putTask_getD hl
  · rw [if_neg hg]
    simp only [↓reduceIte]
    rw [putTask_getD hj]

/-- A move leaves the source waiter unchanged at a closed gate, or leaves the next-place waiter only
after reading the actual listed-retry guard there. -/
theorem moveOn_waits (x : Stepping) (j : Nat) (c : Handoff) (n : Notice) (w : StepRecord)
    (hj : j < x.s.tasks.length) (hN : (x.s.tasks.map (·.id)).Nodup)
    (hw : (x.s.tasks.getD j default).wait = WaitAttestation) (hs : (x.s.tasks.getD j default).state ≠ TaskPassed)
    (hWorked : w.task = (x.s.tasks.getD j default).id) :
    ((moveOn x j c n w).s.tasks.getD j default).state = TaskRunning →
    ((moveOn x j c n w).s.tasks.getD j default).wait = WaitAttestation →
    WaitPath (moveOn x j c n w).effects (x.s.tasks.getD j default) ((moveOn x j c n w).s.tasks.getD j default) := by
  have hF := (passAttested_frame x j).1
  intro hrun hwa
  revert hrun hwa
  unfold moveOn
  dsimp only [Id.run, pure, bind]
  have hheld := passAttested_held_task x j hj hw hs
  have hthru := passAttested_through_row x j hj hw hs
  generalize passAttested x j = p at hF hheld hthru ⊢
  obtain ⟨held, st1⟩ := p
  have hwt : ((x.s.tasks.getD j default).wait == WaitAttestation) = true := by rw [hw]; rfl
  cases held
  · simp only [Bool.false_eq_true, ↓reduceIte]
    have hl1 : j < st1.s.tasks.length := by rw [hF.1.length]; exact hj
    have ht1 := hthru rfl
    have hw1 : (st1.s.tasks.getD j default).wait = "" := congrArg Task.wait ht1
    have hN1 : (st1.s.tasks.map (·.id)).Nodup := by rw [hF.1.2.2.1]; exact hN
    generalize hT : st1.s.tasks.getD j default = T at ht1 hw1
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
      let next := { T with «at» := T.«at» + 1 }
      let pre := { st2 with s.tasks := putTask st2.s.tasks j next }
      have hpre : pre.s.tasks.getD j default = next := putTask_getD hl1
      revert hwa
      split
      · rename_i hretry
        intro _
        apply WaitPath.next WaitPath.same
        let mid := tellEnded (waitAttestation pre j) n
        let workEnd := if w.result == "" then { w with result := ResultPassed } else w
        let endStep := { (default : Effect) with kind := EffectEndStep, step := workEnd, id := mid.s.lastEffect + 1 }
        have hout : (emit mid { (default : Effect) with kind := EffectEndStep, step := workEnd }).2.s.tasks.getD j default =
            { next with wait := WaitAttestation } := by
          rw [Rows.emit_tasks, Rows.tellEnded_tasks]
          unfold waitAttestation
          rw [hpre]
          have hn : next.wait != WaitAttestation := by change T.wait != WaitAttestation; rw [hw1]; decide
          rw [if_pos hn]
          dsimp only
          rw [Rows.forgetRunningAgent_tasks, Rows.mootOwed_tasks]
          exact putTask_getD hl2
        have hp := ((frame_waitAttestation pre j).same (same_tellEnded _ n)).1.2.2.2
        obtain ⟨l, hl⟩ := hp
        have he : (emit mid { (default : Effect) with kind := EffectEndStep, step := workEnd }).2.effects =
            pre.effects ++ (l ++ [endStep]) := by
          rw [emit_eq]
          change mid.effects ++ [endStep] = _
          rw [hl, List.append_assoc]
        refine ⟨hw, pre, j, hl2, ?_, ?_, ?_, ⟨l ++ [endStep], he.symm⟩, endStep, ?_, rfl, ?_⟩
        · simpa only [next, ht1] using hpre
        · simpa only [pre, next, ht1] using hretry
        · simpa only [mid, workEnd, pre, next, ht1] using hout
        · rw [he, List.drop_left]; simp
        · dsimp only [endStep, workEnd]; split <;> exact hWorked
      · intro hwa
        have hE := enter_wait pre next false c "" n j hti hl2 hpre
        simp only [Rows.emit_tasks] at hwa
        rcases hE with hE | hE
        · rw [hE, hw1] at hwa
          exact absurd hwa (by decide)
        · rw [hE] at hwa
          exact absurd hwa (by decide)
  · simp only [↓reduceIte, hwt, Bool.not_true, Bool.false_eq_true]
    intro _ _
    rw [hheld rfl]
    exact .same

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
  rcases (rejoin_frame st j carried).2 with he | ⟨hv, hp, hw, -, he⟩ | ⟨-, hw, he⟩
  · exact Or.inl (by rw [he])
  · exact Or.inr (Or.inr ⟨hp, hv, hw, he⟩)
  · exact Or.inr (Or.inl ⟨hw hj, he⟩)

/-- A surviving waiter is unchanged or advanced through a listed-retry transition with its step end. -/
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
    have hrej (carried : Bool)
        (hsrc : (st.s.tasks.getD n default).wait = WaitAttestation ∨ implements (st.s.tasks.getD n default) = false) :
        Inv st (finishAttested st).s.tasks (n + 1) (rejoinAttester x n carried) ∧ Waits st (rejoinAttester x n carried) :=
      ⟨rejoin_step hx.1 hsrc (fun _ _ _ _ => hW.2 n), hx.2.frame (rejoin_frame x n carried).1 fun _ hw => by
        rcases rejoin_task x n hxl carried with h | ⟨h, -⟩ | ⟨-, -, -, h⟩
        · rw [h]; exact .same
        · rw [h] at hw; exact absurd hw (by decide)
        · rw [h] at hw
          exact absurd (show WaitVerifying = WaitAttestation from hw) (by decide)⟩
    try dsimp only
    rw [hti]
    try dsimp only
    split
    · rename_i hidle
      have hni : implements ((finishAttested st).s.tasks.getD n default) = false := by
        simp only [Bool.and_eq_true, Bool.not_eq_true'] at hidle
        exact hidle.1.1.1.1
      exact ⟨_, rfl, hrej false ((hW.2 n).rejoinSource (Or.inr hni))⟩
    split
    · rename_i hs
      simp only [Bool.and_eq_true, beq_iff_eq] at hs
      refine ⟨_, rfl, stale_rejoin_step hx.1 hn hs.1 hs.2 (fun _ _ _ _ => hW.2 n), ?_⟩
      refine hx.2.frame (rejoin_frame x n false).1 fun _ hw => ?_
      rcases rejoin_task x n hxl false with he | ⟨he, -⟩ | ⟨-, -, -, he⟩
      · rw [he]; exact .same
      · rw [he] at hw; exact absurd hw (by decide)
      · rw [he] at hw; exact absurd hw (by decide)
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
      | exact hrej false ((hW.2 n).rejoinSource (Or.inl hw))
      | exact hrej true ((hW.2 n).rejoinSource (Or.inl hw))
      | (refine ⟨move_step hx.1 hS hxl hxN hr hw _ _ _ (endingOf_task _ _ _ _ _), ?_⟩
         refine hx.2.frame (moveOn_frame x n _ _ _ hxl hxN).1 (moveOn_waits x n _ _ _ hxl hxN hxw hxs ?_)
         rw [hxn]
         exact endingOf_task _ _ _ _ _)

/-- Across repeated passes, each surviving waiter has a path of witnessed listed retries from its source. -/
theorem waits_settle (st : Stepping) (hN : (st.s.tasks.map (·.id)).Nodup) : Waits st (settleAttestations st) :=
  SettleRepeat.settle_rel (fun x => (x.s.tasks.map (·.id)).Nodup)
    (fun x hx => by rw [(settled_pass x hx).2.2.1]; exact hx) Waits Waits.refl
    (fun _ _ _ => Waits.trans) waits_pass st hN

private def laterListedFailure (verdict : String) : Stepping :=
  let impl : LineStep := { (default : LineStep) with role := Implementer, phase := Implementing, implements := true }
  let testA : LineStep := { (default : LineStep) with role := "test-a", phase := Testing, attests := true }
  let testB : LineStep := { (default : LineStep) with role := "test-b", phase := Testing, attests := true }
  let input : Task := { (default : Task) with id := "a", line := [impl], state := TaskDone, passedHead := "a1" }
  let t : Task := { (default : Task) with
    id := "t", line := [impl, testA, testB], «at» := 2, state := TaskRunning, wait := WaitAttestation,
    needs := ["a"], attestationTargets := some ["a"], passedHead := "t1", joinAttempt := 1 }
  ⟨{ (default : State) with
      attests := true, tasks := [input, t],
      rows := [{ (default : Row) with task := "t", place := 2, role := "test-a", completed := 1 }],
      runs := [{ (default : Run) with task := "t", place := 3, role := "test-b", entry := 3, given := true }],
      evidence := [{ (default : Attestation) with
        task := "a", attester := "t", position := 3, entry := 3, attempt := 1, sourceHead := "a1", verdict }] },
    [], 300⟩

example :
    let out := (settlePass (laterListedFailure VerdictFail)).s.tasks.getD 1 default
    out.state = TaskRunning ∧ out.wait = WaitAttestation ∧ out.«at» = 3 := by
  decide +kernel

example :
    let out := (settlePass (laterListedFailure VerdictPass)).s.tasks.getD 1 default
    out.«at» = 3 ∧ out.wait ≠ WaitAttestation := by
  decide +kernel

private def staleListedHead (joined : String) (inputState : String) : Stepping :=
  let st := laterListedFailure VerdictPass
  let input := { st.s.tasks.getD 0 default with state := inputState }
  let t := { st.s.tasks.getD 1 default with
    «at» := 3, wait := "", joinedHead := "t1", joinedInputs := [{ key := "a", head := joined }] }
  { st with s.tasks := [input, t] }

-- A running attester whose input advanced is rejoined at the first attesting step, not its current one.
example :
    let out := (settlePass (staleListedHead "a0" TaskDone)).s.tasks.getD 1 default
    out.«at» = 2 ∧ out.wait = WaitJoin := by
  decide +kernel

-- Neither an unchanged input nor an unfinished input queues that join.
example :
    let unchanged := (settlePass (staleListedHead "a1" TaskDone)).s.tasks.getD 1 default
    let unfinished := (settlePass (staleListedHead "a0" TaskRunning)).s.tasks.getD 1 default
    unchanged.«at» = 3 ∧ unchanged.wait = "" ∧ unfinished.«at» = 3 ∧ unfinished.wait = "" := by
  decide +kernel

end SettleWaits

end Workflow
