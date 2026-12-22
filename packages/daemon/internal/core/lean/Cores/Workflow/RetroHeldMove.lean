import Cores.Workflow.Step

/-!
# The move a retro hold was entered by, kept for each tell of the same hold

The engine words each notice of a parent held for its children before its retro by the move that entered the hold:
the pass of its task's last step or a move back out of merging (`retroHeldNotice`, `workflow/retro_hold.go:56-68`), and
a later read of the same run words it by the same move (its mark `retro-held-moved-back`, `:100-124`). The copy keeps
that move on the held task (`Task.retroHeldMovedBack`).

`holdRetro` writes `TaskHeldForChildren` when `holdsStart` holds an entry for a resting root, or when
`releaseHeldRetro` tells a hold again. A hold of the default task on its open children instead enters
`TaskAwaitingChildren`; it does not save a retro-held move.
Every notice `holdRetro` tells is in the words of the move the task carries (`holdRetro_words`), so the later tell's words
are the words the hold's move gives (`retell_after_hold`). The release, the one move out of a held retro, clears it
(`SettlePasses.ReleaseOne`, `runningAt`).
-/

namespace Workflow.RetroHeldMove

open Workflow

/-- The task `holdRetro` writes at `ti`: held for its children, of `t`'s id and place, carrying `t`'s move. -/
theorem holdRetro_task (st : Stepping) (ti : Nat) (t : Task) (hold : RetroHold) (n : Notice)
    (h : ti < st.s.tasks.length) :
    ((holdRetro st ti t hold n).s.tasks.getD ti default).state = TaskHeldForChildren ∧
    ((holdRetro st ti t hold n).s.tasks.getD ti default).retroHeldMovedBack = t.retroHeldMovedBack ∧
    ((holdRetro st ti t hold n).s.tasks.getD ti default).id = t.id ∧
    ((holdRetro st ti t hold n).s.tasks.getD ti default).«at» = t.«at» := by
  unfold holdRetro
  simp only [Id.run_bind, Id.run_pure]
  split <;> simp [tellEnded, emit, putTask, List.getD_eq_getElem?_getD, h] <;> split <;> simp [h]

/-- Every retro-held notice `holdRetro` tells, beside the notice of the move `n` and the effects before it, is in the
words of the move `t` carries. -/
theorem holdRetro_words (st : Stepping) (ti : Nat) (t : Task) (hold : RetroHold) (n : Notice)
    (hn : n.kind ≠ NoticeRetroHeld) :
    ∀ f ∈ (holdRetro st ti t hold n).effects, f.notice.kind = NoticeRetroHeld →
      f ∈ st.effects ∨ f.notice.why = retroHeldWords st.s.issue hold t.retroHeldMovedBack := by
  intro f hf hk
  unfold holdRetro at hf
  by_cases hc : (!t.retroHeldTold.contains hold.code) = true
  · simp only [hc, ↓reduceIte, Id.run, pure] at hf
    unfold tellEnded at hf
    split at hf
    · simp only [emit, List.mem_append, List.mem_singleton] at hf
      rcases hf with (hf | hf) | hf
      · exact Or.inl hf
      · subst hf; exact absurd hk hn
      · subst hf; exact Or.inr rfl
    · simp only [emit, List.mem_append, List.mem_singleton] at hf
      rcases hf with hf | hf
      · exact Or.inl hf
      · subst hf; exact Or.inr rfl
  · simp only [hc, Bool.false_eq_true, ↓reduceIte, Id.run, pure] at hf
    unfold tellEnded at hf
    split at hf
    · simp only [emit, List.mem_append, List.mem_singleton] at hf
      rcases hf with hf | hf
      · exact Or.inl hf
      · subst hf; exact absurd hk hn
    · exact Or.inl hf

/-- An entry held for a resting root writes the task with the move that entered the hold. -/
theorem holdsStart_sets_move (st : Stepping) (t : Task) (mb : Bool) (c : Handoff) (n : Notice) {reason : String}
    (hr : (retroHoldOf st.s t).2 = true) (hrest : ((retroHoldOf st.s t).1.code == signOffRestingRoot) = true)
    (h : (taskIndex st.s.tasks t.id).1 < st.s.tasks.length) :
    (holdsStart st t mb c n reason).1 = true ∧
      ((holdsStart st t mb c n reason).2.s.tasks.getD (taskIndex st.s.tasks t.id).1 default).state =
        TaskHeldForChildren ∧
      ((holdsStart st t mb c n reason).2.s.tasks.getD (taskIndex st.s.tasks t.id).1 default).retroHeldMovedBack =
        mb := by
  have hs : holdsStart st t mb c n reason =
      (true, holdRetro st (taskIndex st.s.tasks t.id).1 { t with retroHeldMovedBack := mb } (retroHoldOf st.s t).1 n) := by
    unfold holdsStart
    simp only [hr, hrest, ↓reduceIte, Id.run_pure]
  rw [hs]
  have ht := holdRetro_task st _ { t with retroHeldMovedBack := mb } (retroHoldOf st.s t).1 n h
  exact ⟨rfl, ht.1, ht.2.1⟩

/-- The hold's own notice is in the words of its move. -/
theorem holdsStart_words (st : Stepping) (t : Task) (mb : Bool) (c : Handoff) (n : Notice) {reason : String}
    (hr : (retroHoldOf st.s t).2 = true) (hn : n.kind ≠ NoticeRetroHeld) :
    ∀ f ∈ (holdsStart st t mb c n reason).2.effects, f.notice.kind = NoticeRetroHeld →
      f ∈ st.effects ∨ f.notice.why = retroHeldWords st.s.issue (retroHoldOf st.s t).1 mb := by
  unfold holdsStart
  simp only [hr, ↓reduceIte, Id.run_pure]
  split
  · exact holdRetro_words st _ { t with retroHeldMovedBack := mb } (retroHoldOf st.s t).1 n hn
  · intro f hf hk
    have ht : f ∈ (tellEnded st n).effects := by
      unfold awaitChildren at hf
      simp only [Id.run_bind, Id.run_pure] at hf
      repeat' split at hf
      all_goals
        simp only [emit] at hf
        rcases List.mem_append.1 hf with hf | hf
        · rcases List.mem_append.1 hf with hf | hf
          · exact hf
          · rw [List.mem_singleton.1 hf] at hk
            exact absurd hk (by decide)
        · rw [List.mem_singleton.1 hf] at hk
          exact absurd hk (by decide)
    unfold tellEnded at ht
    split at ht
    · simp only [emit, List.mem_append, List.mem_singleton] at ht
      rcases ht with ht | ht
      · exact Or.inl ht
      · subst f
        exact absurd hk hn
    · exact Or.inl ht

/-- The settle's later tell of a hold (`releaseHeldRetro`'s `holdRetro` of the stored task) keeps the move the task
carries, and holds the task still. -/
theorem retell_keeps_move (X : Stepping) (k : Nat) (hold : RetroHold) (h : k < X.s.tasks.length) :
    ((holdRetro X k (X.s.tasks.getD k default) hold default).s.tasks.getD k default).retroHeldMovedBack =
      (X.s.tasks.getD k default).retroHeldMovedBack ∧
    ((holdRetro X k (X.s.tasks.getD k default) hold default).s.tasks.getD k default).state = TaskHeldForChildren :=
  ⟨(holdRetro_task X k _ hold default h).2.1, (holdRetro_task X k _ hold default h).1⟩

theorem holdRetro_issue (st : Stepping) (ti : Nat) (t : Task) (hold : RetroHold) (n : Notice) :
    (holdRetro st ti t hold n).s.issue = st.s.issue := by
  unfold holdRetro
  simp only [Id.run_pure]
  split <;> simp [tellEnded, emit] <;> split <;> rfl

/-- After a resting root holds an entry from the move `mb`, the settle's later tell of a hold `hold'` of
the task uses the words of `mb`. -/
theorem retell_after_hold (st : Stepping) (t : Task) (mb : Bool) (c : Handoff) (n : Notice) {reason : String}
    (hr : (retroHoldOf st.s t).2 = true) (hrest : ((retroHoldOf st.s t).1.code == signOffRestingRoot) = true)
    (h : (taskIndex st.s.tasks t.id).1 < st.s.tasks.length)
    (hold' : RetroHold) :
    ∀ f ∈ (holdRetro (holdsStart st t mb c n reason).2 (taskIndex st.s.tasks t.id).1
        ((holdsStart st t mb c n reason).2.s.tasks.getD (taskIndex st.s.tasks t.id).1 default) hold' default).effects,
      f.notice.kind = NoticeRetroHeld →
        f ∈ (holdsStart st t mb c n reason).2.effects ∨ f.notice.why = retroHeldWords st.s.issue hold' mb := by
  intro f hf hk
  have hs : holdsStart st t mb c n reason =
      (true, holdRetro st (taskIndex st.s.tasks t.id).1 { t with retroHeldMovedBack := mb } (retroHoldOf st.s t).1 n) := by
    unfold holdsStart
    simp only [hr, hrest, ↓reduceIte, Id.run_pure]
  have hm := (holdsStart_sets_move st t mb c n (reason := reason) hr hrest h).2.2
  have hi : (holdsStart st t mb c n reason).2.s.issue = st.s.issue := by rw [hs]; exact holdRetro_issue _ _ _ _ _
  rcases holdRetro_words _ _ _ hold' default (by decide) f hf hk with h1 | h1
  · exact Or.inl h1
  · rw [hm, hi] at h1
    exact Or.inr h1

private def retroTask : Task :=
  { (default : Task) with
    id := "a", «at» := 1, state := TaskRunning
    line := [{ (default : LineStep) with phase := Retro, role := Implementer }] }

private def openChildStart : Stepping :=
  { s := { (default : State) with
      issue := "L-7", tasks := [retroTask]
      openChildren := [{ (default : OpenChild) with key := "L-8" }] }
    effects := [], «at» := 1 }

private def restingStart : Stepping :=
  { openChildStart with s.resting := [{ (default : RestingRoot) with key := "L-9" }] }

/-- An open child holds the default task but does not write the legacy state or save the move. -/
example :
    let st := openChildStart
    let out := (holdsStart st retroTask true default default).2
    let i := (taskIndex st.s.tasks retroTask.id).1
    (retroHoldOf st.s retroTask).2 = true ∧ i < st.s.tasks.length ∧
      (out.s.tasks.getD i default).state = TaskAwaitingChildren ∧
      (out.s.tasks.getD i default).retroHeldMovedBack = false := by
  decide +kernel

/-- An artificial re-tell of that child wait cannot recover the move that was not saved. -/
example :
    let st := openChildStart
    let out := (holdsStart st retroTask true default default).2
    let i := (taskIndex st.s.tasks retroTask.id).1
    let hold := (retroHoldOf restingStart.s retroTask).1
    let told := holdRetro out i (out.s.tasks.getD i default) hold default
    let f := told.effects.getLastD default
    f ∈ told.effects ∧ f.notice.kind = NoticeRetroHeld ∧ f ∉ out.effects ∧
      f.notice.why ≠ retroHeldWords st.s.issue hold true := by
  decide +kernel

/-- A resting root takes the legacy hold and keeps the move. -/
example :
    let st := restingStart
    let out := (holdsStart st retroTask true default default).2
    let i := (taskIndex st.s.tasks retroTask.id).1
    (retroHoldOf st.s retroTask).1.code = signOffRestingRoot ∧
      (out.s.tasks.getD i default).state = TaskHeldForChildren ∧
      (out.s.tasks.getD i default).retroHeldMovedBack = true := by
  decide +kernel

/-- info: 'Workflow.RetroHeldMove.holdRetro_task' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms holdRetro_task
/-- info: 'Workflow.RetroHeldMove.holdRetro_words' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms holdRetro_words
/-- info: 'Workflow.RetroHeldMove.holdsStart_sets_move' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms holdsStart_sets_move
/-- info: 'Workflow.RetroHeldMove.holdsStart_words' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms holdsStart_words
/-- info: 'Workflow.RetroHeldMove.retell_keeps_move' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms retell_keeps_move
/-- info: 'Workflow.RetroHeldMove.retell_after_hold' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms retell_after_hold

end Workflow.RetroHeldMove
