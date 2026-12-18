import Cores.Workflow.Rows.Frame

/-!
# What entering a task leaves of its state, wait and passed head

`enter_fields`: entering `t`, written at its index, at a step that is neither its retro nor its merge,
leaves there a task with `t`'s passed head, `t`'s state, and `t`'s wait or the wait on a busy agent (`WaitAgent`).
Restated to LEGION's decision of 2026-12-17 22:45Z (INFRA-6532; INFRA-3570 R29): no start waits on open children,
so an entry leaves the task's state as it was.
-/

namespace Workflow.Rows

open Workflow

set_option linter.unusedSimpArgs false

/-- `u` is `t` as an entry leaves it: the same passed head, the same state, and the same wait or the agent's wait.
Restated to LEGION's decision of 2026-12-17 22:45Z: the state is no longer possibly the wait on open children
(`awaiting_children`), which left the copy. -/
def Entered (t u : Task) : Prop :=
  u.passedHead = t.passedHead ∧ u.state = t.state ∧ (u.wait = t.wait ∨ u.wait = WaitAgent)

theorem Entered.refl (t : Task) : Entered t t := ⟨rfl, rfl, Or.inl rfl⟩

theorem enterReady_tasks_eq (st : Stepping) (t : Task) (step : LineStep) (claim : String) (mb : Bool) (c : Handoff)
    (reason : String) (ended : Notice) (fromAgent : Bool) (failed : FailedInput) (hm : step.phase ≠ Merging) :
    (enterReady st t step claim mb c reason ended fromAgent failed).s.tasks = st.s.tasks := by
  have hm' : (step.phase == Merging) = false := by simpa using hm
  unfold enterReady
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run, id_bind, hm', Bool.false_and, Bool.false_eq_true,
    ↓reduceIte, ite_s_tasks, ite_id_s_tasks, ite_self, emit_tasks, tellEnded_tasks, owe_tasks,
    rememberRunningAgent_tasks, mootOwed_tasks, mootAgentTask_tasks]

theorem putTask_getD_same {l : List Task} {k : Nat} {u : Task} (h : k < l.length) : (putTask l k u).getD k default = u := by
  simp [putTask, List.getD_eq_getElem?_getD, h]

/-- Entering `t`, written at its index `k`, at a step that is not its merge. Restated to LEGION's decision of 2026-12-17
22:45Z: no retro is held for children, so the premise that the step is not the retro left with the hold. -/
theorem enter_fields (st : Stepping) (t : Task) (mb : Bool) (c : Handoff) (reason : String) (ended : Notice)
    (k : Nat) (hkk : (taskIndex st.s.tasks t.id).1 = k) (hkl : k < st.s.tasks.length)
    (hget : st.s.tasks.getD k default = t) (hm : (stepAt t t.«at»).1.phase ≠ Merging) :
    Entered t ((enter st t mb c reason ended).s.tasks.getD k default) := by
  have h0 := forgetRunningAgent_tasks st t.id
  unfold enter
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run]
  generalize forgetRunningAgent st t.id = st2 at h0 ⊢
  have hi : (taskIndex st2.s.tasks t.id).1 = k := by rw [h0, hkk]
  have hl2 : k < st2.s.tasks.length := by rw [h0]; exact hkl
  have hg2 : st2.s.tasks.getD k default = t := by rw [h0, hget]
  rw [hi, hg2]
  split
  · simp only [tellEnded_tasks]; rw [hg2]; exact Entered.refl t
  · split
    · split
      all_goals
        simp only [tellEnded_tasks, waitAgent_tasks, mootOwed_tasks]
        rw [hi, putTask_getD_same hl2]
        exact ⟨rfl, rfl, Or.inr rfl⟩
    · rw [enterReady_tasks_eq _ _ _ _ _ _ _ _ _ _ hm, hg2]
      exact Entered.refl t

end Workflow.Rows
