import Cores.Workflow.Rows.Frame

/-!
# What entering a task leaves of its state, wait, passed head and carried mark

`enter_fields`: entering `t`, written at its index, at a step that is neither its retro nor its merge,
leaves there a task with `t`'s passed head and carried mark, `t`'s state or the wait on open children
(`TaskAwaitingChildren`), and `t`'s wait or the wait on a busy agent (`WaitAgent`).
-/

namespace Workflow.Rows

open Workflow

set_option linter.unusedSimpArgs false

/-- `u` is `t` as an entry leaves it: the same passed head, state or the children's wait, wait or the
agent's wait, and the same carried mark. -/
def Entered (t u : Task) : Prop :=
  u.passedHead = t.passedHead ∧ (u.state = t.state ∨ u.state = TaskAwaitingChildren) ∧
    (u.wait = t.wait ∨ u.wait = WaitAgent) ∧ u.endedUnmerged = t.endedUnmerged

theorem Entered.refl (t : Task) : Entered t t := ⟨rfl, Or.inl rfl, Or.inl rfl, rfl⟩

theorem enterReady_tasks_eq (st : Stepping) (t : Task) (step : LineStep) (claim : String) (mb : Bool) (c : Handoff)
    (reason : String) (ended : Notice) (fromAgent : Bool) (failed : FailedInput) (hm : step.phase ≠ Merging)
    (fresh : Bool := false) : (enterReady st t step claim mb c reason ended fromAgent failed fresh).s.tasks = st.s.tasks := by
  have hm' : (step.phase == Merging) = false := by simpa using hm
  unfold enterReady
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run, id_bind, hm', Bool.false_and, Bool.false_eq_true,
    ↓reduceIte, ite_s_tasks, ite_id_s_tasks, ite_self, emit_tasks, tellEnded_tasks, owe_tasks,
    rememberRunningAgent_tasks, mootOwed_tasks, mootAgentTask_tasks]

theorem putTask_getD_same {l : List Task} {k : Nat} {u : Task} (h : k < l.length) : (putTask l k u).getD k default = u := by
  simp [putTask, List.getD_eq_getElem?_getD, h]

/-- Entering `t`, written at its index `k`, at a step that is neither its retro nor its merge. -/
theorem enter_fields (st : Stepping) (t : Task) (mb : Bool) (c : Handoff) (reason : String) (ended : Notice)
    (k : Nat) (hkk : (taskIndex st.s.tasks t.id).1 = k) (hkl : k < st.s.tasks.length)
    (hget : st.s.tasks.getD k default = t)
    (hr : (stepAt t t.«at»).1.phase ≠ Retro) (hm : (stepAt t t.«at»).1.phase ≠ Merging) :
    Entered t ((enter st t mb c reason ended).s.tasks.getD k default) := by
  have hheld : (heldBefore t).2 = false := by
    unfold heldBefore
    have hr' : ((stepAt t t.«at»).1.phase == Retro) = false := by simpa using hr
    have hm' : ((stepAt t t.«at»).1.phase == Merging) = false := by simpa using hm
    simp [hr', hm']
  have hretro : ∀ x : Stepping, (retroHoldOf x.s t).2 = false := fun x => by
    unfold retroHoldOf
    simp [hheld]
  have hk : key t = key (st.s.tasks.getD (taskIndex st.s.tasks t.id).1 default) := by rw [hkk, hget]
  have hf := holdsStart_frame (clearSignOff (forgetRunningAgent st t.id) t) t mb c ended (reason := reason)
    (by rw [clearSignOff_tasks, forgetRunningAgent_tasks]; exact hk)
  rw [clearSignOff_tasks, forgetRunningAgent_tasks, hkk] at hf
  -- the task at `k` after the holds
  have hH : Entered t
      ((holdsStart (clearSignOff (forgetRunningAgent st t.id) t) t mb c ended reason).2.s.tasks.getD k default) := by
    unfold holdsStart
    simp only [Id.run_bind, Id.run_pure, id_pure, id_run, hretro, Bool.false_eq_true, ↓reduceIte, hheld,
      Bool.false_and, clearSignOff_tasks, forgetRunningAgent_tasks, hkk]
    split
    · unfold awaitChildren
      simp only [Id.run_bind, Id.run_pure, id_pure, id_run, id_bind]
      repeat' split
      all_goals
        try simp only [Id.run_pure, emit_tasks]
        rw [putTask_getD_same (by simpa [clearSignOff_tasks, forgetRunningAgent_tasks] using hkl)]
        exact ⟨rfl, Or.inr rfl, Or.inl rfl, rfl⟩
    · rw [clearSignOff_tasks, forgetRunningAgent_tasks, hget]; exact Entered.refl t
  unfold enter
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run]
  generalize hp : holdsStart (clearSignOff (forgetRunningAgent st t.id) t) t mb c ended reason = p at hf hH ⊢
  obtain ⟨holds, st2⟩ := p
  dsimp only at hf hH ⊢
  have hi : (taskIndex st2.s.tasks t.id).1 = k := by rw [hf.taskIndex t.id, hkk]
  have hl2 : k < st2.s.tasks.length := by rw [hf.1]; exact hkl
  rw [hi]
  split
  · rw [rememberHeldRetroAgent_tasks]; exact hH
  · split
    · simp only [tellEnded_tasks]; exact hH
    · split
      · split
        all_goals
          simp only [tellEnded_tasks, waitAgent_tasks, mootOwed_tasks]
          rw [show (taskIndex (st2.s.tasks) (st2.s.tasks.getD k default).id).1 = k from by
            rw [← hi]; exact (taskIndex_getD_self st2.s.tasks t.id)]
          rw [putTask_getD_same hl2]
          exact ⟨hH.1, hH.2.1, Or.inr rfl, hH.2.2.2⟩
      · have hs : stepAt (st2.s.tasks.getD k default) (st2.s.tasks.getD k default).«at» = stepAt t t.«at» := by
          have hkey := hf.key_eq k
          rw [hget] at hkey
          simp only [key, Prod.mk.injEq] at hkey
          unfold stepAt
          rw [hkey.2.1, hkey.2.2.2]
        rw [enterReady_tasks_eq _ _ _ _ _ _ _ _ _ _ (by rw [hs]; exact hm)]
        exact hH

end Workflow.Rows
