import Cores.Workflow.Rows.StartsExact
import Cores.Workflow.MergeKept

/-!
# A task held at its merge by an owed rerun still has a next move: the rerun (INFRA-6532 S3)

LEGION 2026-12-18 16:27Z: a task never leaves its merge while a rerun is owed (`MergeKept`). The progress check
(S3Sheet's brief, "What remains", 1): the task so held is not stuck, its next move is the first stale step running again
in place. `oweRerun` (Step.lean, LEGION 2026-12-17 23:31Z points 1-3), which the copy runs after an entry at the merge
(`afterEntry`) and after each rerun's pass (`rerunPassed`), owes the start of that step at its own place: an `owe_task`
where its agent is free (`enterReady`), or an `await_agent` held for its busy agent (`holdRerun`), which
`Proofs.starts_rerun` starts at that place once the agent is free.

- `rerunStart_starts`: the start of a stale step at its own place owes or holds that start.
- `oweRerun_starts`: the task at its merge whose first owed rerun is a step of its line that is not a merge gets that
  start.
-/

namespace Workflow.MergeProgress

open Workflow

/-- The effect owes the start of task `id` at `place`, free (`owe_task`) or held for its busy agent (`await_agent`). -/
def StartsAt (f : Effect) (id : String) (place : Int64) : Prop :=
  (f.kind = EffectOweTask ∨ f.kind = EffectAwaitAgent) ∧ f.owe.task = id ∧ f.owe.place = place

theorem mem_of_ext {pre post : List Effect} {f : Effect} (hf : f ∈ pre) (h : Rows.Ext pre post) : f ∈ post := by
  obtain ⟨l, hl⟩ := h
  rw [← hl]
  exact List.mem_append_left _ hf

/-- `owe` emits the effect that owes `o` as `kind`. -/
theorem owe_mem (st : Stepping) (kind : EffectKind) (o : Owe) :
    ∃ f ∈ (owe st kind o).effects, f.kind = kind ∧ f.owe = o :=
  ⟨_, List.mem_append_left _ (List.mem_append_right _ (List.mem_singleton_self _)), rfl, rfl⟩

set_option maxHeartbeats 1000000 in
/-- An entry from no agent wait at a step that is not a merge owes its start (`owe_task`). -/
theorem enterReady_starts (st : Stepping) (t : Task) (step : LineStep) (claim reason : String)
    (hm : step.phase ≠ Merging) :
    ∃ f ∈ (enterReady st t step claim false default reason default false default).effects,
      StartsAt f t.id t.«at» := by
  have hm' : (step.phase == Merging) = false := by simpa using hm
  have key : ∀ (Y : Stepping) (o : Owe), o.task = t.id → o.place = t.«at» →
      ∃ f ∈ (tellEnded (rememberRunningAgent (owe Y EffectOweTask o) t step claim) default).effects,
        StartsAt f t.id t.«at» := by
    intro Y o h1 h2
    obtain ⟨f, hf, hk, ho⟩ := owe_mem Y EffectOweTask o
    exact ⟨f, mem_of_ext hf (Rows.ext_tellEnded _ _ (Rows.ext_remember _ _ _ _ (List.prefix_refl _))),
      Or.inl hk, by rw [ho, h1], by rw [ho, h2]⟩
  unfold enterReady
  simp only [Bool.not_false, ↓reduceIte, hm', Bool.false_and, Bool.false_eq_true]
  repeat' split
  all_goals (refine key _ _ ?_ ?_ <;> rfl)

/-- A held start's wait owes the start it holds (`await_agent`), at the task's place; the wait's open follows it. -/
theorem waitAgent_starts (x : Stepping) (t : Task) (step : LineStep) (start : Owe) (since : Core.Time) :
    ∃ f ∈ (waitAgent x t step start since).effects, StartsAt f t.id t.«at» := by
  unfold waitAgent
  simp only [Id.run_bind, Id.run_pure]
  refine ⟨_, List.mem_append_left _ (List.mem_append_right _ (List.mem_singleton_self _)), ?_⟩
  exact ⟨Or.inr rfl, rfl, rfl⟩

/-- The start of a stale step at its own place (`rerunStart`) owes that start, or holds it for its busy agent. -/
theorem rerunStart_starts (st : Stepping) (view : Task) (step : LineStep) (claim reason : String)
    (hm : step.phase ≠ Merging) :
    ∃ f ∈ (rerunStart st view step claim reason).effects, StartsAt f view.id view.«at» := by
  unfold rerunStart
  split
  · unfold holdRerun
    exact waitAgent_starts _ _ _ _ _
  · exact enterReady_starts _ _ _ _ _ hm

/-- The progress check: the task at its merge whose first owed rerun is the place `place`, a step of its line that is
not a merge, gets the start of that step at that place (`oweRerun`); the task itself stays as it stood. -/
theorem oweRerun_starts (st : Stepping) (ti : Nat) (why : String) (place : Int64)
    (hh : (st.s.tasks.getD ti default).reruns.head? = some place)
    (hok : (stepAt (st.s.tasks.getD ti default) place).2 = true)
    (hs : standing (st.s.tasks.getD ti default) = Merging)
    (hm : (stepAt (st.s.tasks.getD ti default) place).1.phase ≠ Merging) :
    (∃ f ∈ (oweRerun st ti why).effects, StartsAt f (st.s.tasks.getD ti default).id place) ∧
      (oweRerun st ti why).s.tasks = st.s.tasks := by
  unfold oweRerun
  dsimp only
  rw [hh]
  dsimp only
  rw [if_pos (by simp only [hok, hs, beq_self_eq_true, Bool.and_self])]
  exact ⟨rerunStart_starts _ _ _ _ _ hm, rfl⟩

/-- info: 'Workflow.MergeProgress.mem_of_ext' does not depend on any axioms -/
#guard_msgs in #print axioms mem_of_ext
/-- info: 'Workflow.MergeProgress.owe_mem' depends on axioms: [propext] -/
#guard_msgs in #print axioms owe_mem
/-- info: 'Workflow.MergeProgress.enterReady_starts' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms enterReady_starts
/-- info: 'Workflow.MergeProgress.waitAgent_starts' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms waitAgent_starts
/-- info: 'Workflow.MergeProgress.rerunStart_starts' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms rerunStart_starts
/-- info: 'Workflow.MergeProgress.oweRerun_starts' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms oweRerun_starts

end Workflow.MergeProgress
