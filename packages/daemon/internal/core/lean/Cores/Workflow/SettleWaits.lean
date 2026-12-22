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

/-- A surviving attestation wait is the running wait already present at the same task and place.
Completed repairs may update the task's repair and head fields before resuming that wait. -/
def HeldFrom (a b : Task) : Prop :=
  b.id = a.id ∧ b.«at» = a.«at» ∧ a.state = TaskRunning ∧ a.wait = WaitAttestation

theorem HeldFrom.of_eq {a b : Task} (h : b = a) (hs : b.state = TaskRunning) (hw : b.wait = WaitAttestation) :
    HeldFrom a b := by subst b; exact ⟨rfl, rfl, hs, hw⟩

def Waits (st0 x : Stepping) : Prop :=
  ∀ j, (x.s.tasks.getD j default).state = TaskRunning → (x.s.tasks.getD j default).wait = WaitAttestation →
    HeldFrom (st0.s.tasks.getD j default) (x.s.tasks.getD j default)

theorem Waits.refl (a : Stepping) : Waits a a := fun _ hs hw => HeldFrom.of_eq rfl hs hw

theorem Waits.trans {a b c : Stepping} (h1 : Waits a b) (h2 : Waits b c) : Waits a c := fun j hs hw => by
  obtain ⟨hid, hat, hrun, hwait⟩ := h2 j hs hw
  obtain ⟨hi, ha, hr, hw⟩ := h1 j hrun hwait
  exact ⟨hid.trans hi, hat.trans ha, hr, hw⟩

/-- A task made done from passed runs no more. -/
theorem DoneOrSame.running {x y : Task} (h : DoneOrSame x y) (hs : y.state = TaskRunning) : y = x := by
  rcases h with h | ⟨-, h⟩
  · exact h
  · rw [h] at hs
    simp only at hs
    exact absurd hs (by decide)

theorem Waits.frame {a b c : Stepping} {j : Nat} (h1 : Waits a b) (h2 : Frame j b c)
    (hj : (c.s.tasks.getD j default).state = TaskRunning → (c.s.tasks.getD j default).wait = WaitAttestation →
      HeldFrom (b.s.tasks.getD j default) (c.s.tasks.getD j default)) : Waits a c := by
  intro i hs hw
  by_cases hi : i = j
  · subst hi
    obtain ⟨hid, hat, hrun, hwait⟩ := hj hs hw
    obtain ⟨hi, ha, hr, hw⟩ := h1 i hrun hwait
    exact ⟨hid.trans hi, hat.trans ha, hr, hw⟩
  · have h := DoneOrSame.running (h2.2 i hi) hs
    rw [h] at hs hw ⊢
    exact h1 i hs hw

theorem Waits.whole {a b c : Stepping} (h1 : Waits a b) (h2 : Whole b c) : Waits a c :=
  h1.frame (h2.frame 0) fun hs hw => HeldFrom.of_eq (DoneOrSame.running (h2.2 0) hs) hs hw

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

/-- An ordinary primary move leaves its task waiting for attestation only where the merge gate held it. -/
theorem moveOnPrimary_waits (x : Stepping) (j : Nat) (c : Handoff) (n : Notice) (w : StepRecord)
    (hj : j < x.s.tasks.length) (hN : (x.s.tasks.map (·.id)).Nodup)
    (hw : (x.s.tasks.getD j default).wait = WaitAttestation) (hs : (x.s.tasks.getD j default).state ≠ TaskPassed) :
    (((moveOnPrimary x j c n w).s.tasks.getD j default).state = TaskRunning →
      ((moveOnPrimary x j c n w).s.tasks.getD j default).wait = WaitAttestation →
      (moveOnPrimary x j c n w).s.tasks.getD j default = x.s.tasks.getD j default) := by
  have hF := (passAttested_frame x j).1
  intro hrun hwa
  revert hrun hwa
  unfold moveOnPrimary
  dsimp only [Id.run, pure, bind]
  have hheld := passAttested_held_task x j hj hw hs
  have hthru := passAttested_through_wait x j hj hw
  generalize passAttested x j = p at hF hheld hthru ⊢
  obtain ⟨held, st1⟩ := p
  have hwt : ((x.s.tasks.getD j default).wait == WaitAttestation) = true := by rw [hw]; rfl
  cases held
  · try simp only [Bool.false_eq_true, ↓reduceIte]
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
      simp only [Rows.ite_s_tasks, Rows.emit_tasks, ite_self, Rows.tellEnded_tasks] at hrun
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
      simp only [Rows.ite_s_tasks, Rows.emit_tasks, ite_self] at hwa
      rcases hE with hE | hE
      · rw [hE] at hwa
        rw [hw1] at hwa
        exact absurd hwa (by decide)
      · rw [hE] at hwa
        exact absurd hwa (by decide)
  · try simp only [↓reduceIte, hwt, Bool.not_true, Bool.false_and, Bool.false_eq_true]
    intro _ _
    exact hheld rfl

/-- A primary move which still waits for attestation cannot have taken the branch that advances or finishes. -/
theorem moveOnPrimary_wait_gate (x : Stepping) (j : Nat) (c : Handoff) (n : Notice) (w : StepRecord)
    (hj : j < x.s.tasks.length) (hN : (x.s.tasks.map (·.id)).Nodup)
    (hr : ((moveOnPrimary x j c n w).s.tasks.getD j default).state = TaskRunning)
    (hw : ((moveOnPrimary x j c n w).s.tasks.getD j default).wait = WaitAttestation) :
    (passAttested x j).1 = true := by
  revert hr hw
  have hF := (passAttested_frame x j).1
  have hClear := passAttested_clears x j
  unfold moveOnPrimary
  dsimp only [Id.run, pure, bind]
  generalize passAttested x j = pair at hF hClear ⊢
  obtain ⟨held, st1⟩ := pair
  cases held
  · try simp only [Bool.false_eq_true, ↓reduceIte]
    have hl1 : j < st1.s.tasks.length := by rw [hF.1.length]; exact hj
    have hw1 : (st1.s.tasks.getD j default).wait = "" := hClear rfl
    have hN1 : (st1.s.tasks.map (·.id)).Nodup := by rw [hF.1.2.2.1]; exact hN
    generalize hT : st1.s.tasks.getD j default = T at hw1
    have hM := Rows.mootOwed_tasks st1 (fun o => o.task == T.id && o.place == T.«at») Core.NoLongerWanted
    generalize mootOwed st1 (fun o => o.task == T.id && o.place == T.«at») Core.NoLongerWanted = st2 at hM ⊢
    rw [← hM] at hl1 hN1 hT
    split
    · intro hrun _
      have hl3 : j < (forgetRunningAgent st2 T.id).s.tasks.length := by
        rw [Rows.forgetRunningAgent_tasks]; exact hl1
      simp only [Rows.ite_s_tasks, Rows.emit_tasks, ite_self, Rows.tellEnded_tasks] at hrun
      dsimp only at hrun
      rw [putTask_getD hl3] at hrun
      dsimp only at hrun
      unfold doneState at hrun
      split at hrun <;> exact absurd hrun (by decide)
    · intro _ hwa
      let U := { T with «at» := T.«at» + 1 }
      let q := { st2 with s.tasks := putTask st2.s.tasks j U }
      have hN2 : (q.s.tasks.map (·.id)).Nodup := by
        dsimp only [q]
        rw [putTask, map_id_set (by rw [hT])]; exact hN1
      have hl2 : j < q.s.tasks.length := by simpa [q, putTask] using hl1
      have hu : q.s.tasks.getD j default = U := putTask_getD hl1
      have hti : (taskIndex q.s.tasks U.id).1 = j := by
        rw [← hu, taskIndex_nodup hN2 hl2]
      have hE := enter_wait q U false c "" n j hti hl2 hu
      simp only [Rows.ite_s_tasks, Rows.emit_tasks, ite_self] at hwa
      rcases hE with hE | hE
      · rw [hE, hw1] at hwa
        exact absurd hwa (by decide)
      · rw [hE] at hwa
        exact absurd hwa (by decide)
  · exact fun _ _ => rfl

private theorem returnAfterCI_no_attestation_wait (x : Stepping) (j : Nat) (t : Task) (place : Int64)
    (reason : String) (hj : j < x.s.tasks.length) (hN : (x.s.tasks.map (·.id)).Nodup)
    (hid : (x.s.tasks.getD j default).id = t.id) :
    ((returnAfterCI x j t place reason).s.tasks.getD j default).wait ≠ WaitAttestation := by
  let T := { t with «at» := place, wait := "", state := TaskRunning, pass := t.pass + 1 }
  let q := { x with s.tasks := putTask x.s.tasks j T }
  have hl : j < q.s.tasks.length := by simpa [q, putTask] using hj
  have hqN : (q.s.tasks.map (·.id)).Nodup := by
    dsimp only [q]
    simpa only [putTask, map_id_set hid] using hN
  have hq : q.s.tasks.getD j default = T := putTask_getD hj
  have hti : (taskIndex q.s.tasks T.id).1 = j := by rw [← hq, taskIndex_nodup hqN hl]
  have h := enter_wait q T true default reason default j hti hl hq
  change ((enter q T true default reason default).s.tasks.getD j default).wait ≠ WaitAttestation
  rcases h with h | h <;> rw [h] <;> decide

private theorem resumedCI_wait_place (x : Stepping) (j : Nat) (c : Handoff)
    (hj : j < x.s.tasks.length) (hN : (x.s.tasks.map (·.id)).Nodup)
    (hr : ((resumeCIPass x j c).s.tasks.getD j default).state = TaskRunning)
    (hw : ((resumeCIPass x j c).s.tasks.getD j default).wait = WaitAttestation) :
    ((resumeCIPass x j c).s.tasks.getD j default).«at» = (x.s.tasks.getD j default).«at» := by
  let T := { x.s.tasks.getD j default with wait := "" }
  let q := { x with s.tasks := putTask x.s.tasks j T }
  have hl : j < q.s.tasks.length := by simpa [q, putTask] using hj
  have hqN : (q.s.tasks.map (·.id)).Nodup := by
    dsimp only [q]
    simpa only [putTask, map_id_set (rfl : (x.s.tasks.getD j default).id = T.id)] using hN
  have hheld := moveOnPrimary_wait_gate q j c default default hl hqN hr hw
  have hq := passAttested_at q j hl
  change ((moveOnPrimary q j c default default).s.tasks.getD j default).«at» = _
  have hm : moveOnPrimary q j c default default = (passAttested q j).2 := by
    unfold moveOnPrimary
    dsimp only [Id.run, pure, bind]
    cases hp : passAttested q j with
    | mk held st =>
      simp only [hp, Prod.fst] at hheld
      subst held
      rfl
  rw [hm, hq]
  change ((putTask x.s.tasks j T).getD j default).«at» = _
  rw [putTask_getD hj]

private theorem afterFix_wait_place (x : Stepping) (j : Nat) (f : CIFix)
    (hj : j < x.s.tasks.length) (hN : (x.s.tasks.map (·.id)).Nodup)
    (hf : (x.s.tasks.getD j default).ciFix = some f)
    (hi : (x.s.tasks.getD j default).wait = WaitCI)
    (hr : ((afterCIFix x j).s.tasks.getD j default).state = TaskRunning)
    (hw : ((afterCIFix x j).s.tasks.getD j default).wait = WaitAttestation) :
    ((afterCIFix x j).s.tasks.getD j default).«at» = (x.s.tasks.getD j default).«at» ∧ f.endHead ≠ "" := by
  revert hr hw
  unfold afterCIFix
  simp only [hf, Id.run_bind, Id.run_pure, Rows.id_run, Rows.id_pure, Rows.id_bind]
  split
  · intro _ hw
    rw [hi] at hw
    exact absurd hw (by decide)
  · rename_i hGuard
    have he : f.endHead ≠ "" := by
      intro he
      apply hGuard
      simp [he]
    let T := x.s.tasks.getD j default
    let R := { T with ciFix := none }
    have resume (U : Task) (hid : U.id = T.id) (hat : U.«at» = T.«at») (hwait : U.wait = WaitCI) :
        let q := { x with s.tasks := putTask x.s.tasks j U }
        (((resumeCIPass q j f.stepReport).s.tasks.getD j default).state = TaskRunning →
         ((resumeCIPass q j f.stepReport).s.tasks.getD j default).wait = WaitAttestation →
         ((resumeCIPass q j f.stepReport).s.tasks.getD j default).«at» = T.«at» ∧ f.endHead ≠ "") ∧
        (q.s.tasks.getD j default).wait ≠ WaitAttestation := by
      let q := { x with s.tasks := putTask x.s.tasks j U }
      have hq : q.s.tasks.getD j default = U := putTask_getD hj
      have hl : j < q.s.tasks.length := by simpa [q, putTask] using hj
      have hNq : (q.s.tasks.map (·.id)).Nodup := by
        dsimp only [q]
        simpa only [putTask, map_id_set hid.symm] using hN
      refine ⟨fun hr hw => ⟨(resumedCI_wait_place q j f.stepReport hl hNq hr hw).trans (by rw [hq, hat]), he⟩, ?_⟩
      rw [hq, hwait]
      decide
    split
    · split <;> intro _ hw <;>
        exact False.elim (returnAfterCI_no_attestation_wait _ _ _ _ _ hj hN rfl hw)
    · split
      · let U := { R with passedHead := f.endHead, joinedHead := f.endHead, passedHeadOnMain := false }
        have h := resume U rfl rfl hi
        split
        · exact h.1
        · exact fun _ hw => False.elim (h.2 hw)
      · have h := resume R rfl rfl hi
        split
        · exact h.1
        · exact fun _ hw => False.elim (h.2 hw)

private theorem moveOn_waits (x : Stepping) (j : Nat) (c : Handoff) (n : Notice) (w : StepRecord)
    (hj : j < x.s.tasks.length) (hN : (x.s.tasks.map (·.id)).Nodup) (ha : x.s.attests = true)
    (hR : (x.s.tasks.getD j default).state = TaskRunning) (hW : (x.s.tasks.getD j default).wait = WaitAttestation)
    (hr : ((moveOn x j c n w).s.tasks.getD j default).state = TaskRunning)
    (hw : ((moveOn x j c n w).s.tasks.getD j default).wait = WaitAttestation) :
    HeldFrom (x.s.tasks.getD j default) ((moveOn x j c n w).s.tasks.getD j default) := by
  let W := if w.result == "" then { w with result := ResultPassed } else w
  have hframe := moveOn_full_frame x j c n w hj hN
  refine ⟨getD_id hframe.1.2.2.1 j, ?_, hR, hW⟩
  have hCI : moveOnCI x j c n W = deferCITransition x j 0 c W := by
    unfold moveOnCI
    cases deferCITransition x j 0 c W <;> simp [parksCIPass, ha]
  have hMove : moveOn x j c n w =
      match deferCITransition x j 0 c W with
      | some y => y
      | none => moveOnPrimary x j c n W := by
    rw [moveOn_cases]
    exact congrArg (fun q => match q with | some y => y | none => moveOnPrimary x j c n W) hCI
  rw [hMove] at hr hw ⊢
  cases he : deferCITransition x j 0 c W with
  | none =>
    simp only [he] at hr hw ⊢
    exact congrArg (fun t : Task => t.«at») (moveOnPrimary_waits x j c n W hj hN hW
      (hR ▸ running_ne_passed) hr hw)
  | some y =>
    simp only [he] at hr hw ⊢
    cases hf : (x.s.tasks.getD j default).ciFix with
    | none => rw [deferCIPass_none _ _ _ _ hf] at he; contradiction
    | some f =>
      let T := x.s.tasks.getD j default
      let F := { f with deferred := true, stepReport := c }
      let U := { T with wait := WaitCI, ciFix := some F }
      let q := forgetRunningAgent { x with s.tasks := putTask x.s.tasks j U } T.id
      let Q := if W.entry > 0 then (emit q { (default : Effect) with kind := EffectEndStep, step := W }).2 else q
      have htasks : Q.s.tasks = putTask x.s.tasks j U := by
        dsimp only [Q]
        split <;> exact Rows.forgetRunningAgent_tasks _ _
      have hQ : Q.s.tasks.getD j default = U := by rw [htasks, putTask_getD hj]
      have hQl : j < Q.s.tasks.length := by rw [htasks]; simpa [putTask] using hj
      have hQN : (Q.s.tasks.map (·.id)).Nodup := by
        rw [htasks, putTask, map_id_set (rfl : (x.s.tasks.getD j default).id = U.id)]
        exact hN
      rw [deferCIPass_eq x j c W f hf] at he
      dsimp only at he
      split at he
      · contradiction
      · have he' : afterCIFix Q j = y := Option.some.inj he
        rw [← he'] at hr hw ⊢
        exact ((afterFix_wait_place Q j F hQl hQN (by rw [hQ]; rfl) (by rw [hQ]; rfl) hr hw).1).trans
          (by rw [hQ])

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
  · rename_i hg
    have ha : st.s.attests = true := by
      cases he : st.s.attests
      · exact False.elim (hg (by simp [he]))
      · rfl
    have hW := whole_finishAttested st
    have h0 : Inv st (finishAttested st).s.tasks 0 (finishAttested st) ∧ Waits st (finishAttested st) := by
      refine ⟨?_, (Waits.refl st).whole hW⟩
      obtain ⟨⟨ha, hm, hid, l, hl⟩, hd⟩ := hW
      refine ⟨⟨ha, hm, hid, l, hl, fun j => ?_⟩, fun k _ => DoneOrSame.refl _⟩
      rcases hd j with h | ⟨hp, h⟩
      · exact Or.inl h
      · exact Or.inr (Or.inl ⟨hp, h⟩)
    refine (forIn_pos (P := fun n x => Inv st (finishAttested st).s.tasks n x ∧ Waits st x ∧ x.s.attests = true)
      _ _ _ ⟨h0.1, h0.2, (finishAttested_plan_attests st).trans ha⟩ ?_).2.1
    rintro n hn x ⟨hx, hWait, hPlan⟩
    have hids : (finishAttested st).s.tasks.map (·.id) = st.s.tasks.map (·.id) := hW.1.2.2.1
    have hxl : n < x.s.tasks.length := by
      rw [length_of_ids hx.1.2.2.1, ← length_of_ids hids]; exact hn
    have hxN : (x.s.tasks.map (·.id)).Nodup := by rw [hx.1.2.2.1]; exact hN
    have hti : taskIndex x.s.tasks ((finishAttested st).s.tasks.getD n default).id = (n, true) := by
      rw [← getD_id (hx.1.2.2.1.trans hids.symm) n]
      exact taskIndex_nodup hxN hxl
    have hrej (carried : Bool) :
        Inv st (finishAttested st).s.tasks (n + 1) (rejoinAttester x n carried) ∧
          Waits st (rejoinAttester x n carried) ∧ (rejoinAttester x n carried).s.attests = true := by
      refine ⟨rejoin_step hx (fun _ _ _ _ => hW.2 n), ?_, (rejoin_keeps_plan _ _ _).trans hPlan⟩
      apply hWait.frame (rejoin_frame x n carried).1
      intro hr hw
      rcases rejoin_task x n hxl carried with h | ⟨h, -⟩ | ⟨-, -, -, h⟩
      · exact HeldFrom.of_eq h hr hw
      · rw [h] at hw; exact absurd hw (by decide)
      · rw [h] at hw
        exact absurd (show WaitVerifying = WaitAttestation from hw) (by decide)
    try dsimp only
    rw [hti]
    try dsimp only
    split
    · exact ⟨_, rfl, hrej false⟩
    split
    · exact ⟨_, rfl, hx.skip, hWait, hPlan⟩
    rename_i hB
    obtain ⟨hr, hw⟩ := guard_bools hB
    have hS := hW.2
    have hxn : x.s.tasks.getD n default = (finishAttested st).s.tasks.getD n default :=
      (hx.2 n (Nat.le_refl n)).of_ne (by rw [hr]; exact running_ne_passed)
    have hxw : (x.s.tasks.getD n default).wait = WaitAttestation := by rw [hxn]; exact hw
    have hxr : (x.s.tasks.getD n default).state = TaskRunning := by rw [hxn]; exact hr
    repeat' split
    all_goals refine ⟨_, rfl, ?_⟩
    all_goals first
      | with_reducible exact ⟨hx.skip, hWait, hPlan⟩
      | with_reducible exact hrej _
      | exact ⟨move_step hx hS hxl hxN hPlan hr hw _ _ _ (endingOf_task _ _ _ _ _) (endingOf_role _ _ _ _ _),
          hWait.frame (moveOn_full_frame x n _ _ _ hxl hxN) (moveOn_waits x n _ _ _ hxl hxN hPlan hxr hxw),
          attestingMove_keeps _ _ _ _ _ hPlan⟩

/-- The settle, its pass repeated until a pass changes nothing, leaves each task it holds running and waiting for its
attestation as its input held it. -/
theorem waits_settle (st : Stepping) (hN : (st.s.tasks.map (·.id)).Nodup) : Waits st (settleAttestations st) :=
  SettleRepeat.settle_rel (fun x => (x.s.tasks.map (·.id)).Nodup)
    (fun x hx => by rw [(settled_pass x hx).2.2.1]; exact hx) Waits Waits.refl
    (fun _ _ _ => Waits.trans) waits_pass st hN

end SettleWaits

end Workflow
