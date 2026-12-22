import Cores.Workflow.Step

/-!
# The move a retro hold was entered by, kept for each tell of the same hold

The engine words each notice of a parent held for its children before its retro by the move that entered the hold:
the pass of its task's last step or a move back out of merging (`retroHeldNotice`, `workflow/retro_hold.go:56-68`), and
a later read of the same run words it by the same move (its mark `retro-held-moved-back`, `:100-124`). The copy keeps
that move on the held task (`Task.retroHeldMovedBack`).

The writers of `TaskHeldForChildren` in the copy are one function, `holdRetro` (`Tree.lean`), which two callers reach:
`holdsStart` (`Tree.lean`), the hold of an entry, which sets the field from its own move (`holdsStart_sets_move`), and the
settle's `releaseHeldRetro` (`Step.lean`), whose later tell of a hold for the same run keeps it (`retell_keeps_move`).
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

/-- A resting-root hold records the move on the task. A terminal child wait records it on the saved start instead. -/
theorem holdsStart_sets_move (st : Stepping) (t : Task) (mb : Bool) (c : Handoff) (n : Notice) {reason : String}
    (hr : (retroHoldOf st.s t).2 = true) (h : (taskIndex st.s.tasks t.id).1 < st.s.tasks.length) :
    let q := (holdsStart st t mb c n reason).2
    let u := q.s.tasks.getD (taskIndex st.s.tasks t.id).1 default
    (holdsStart st t mb c n reason).1 = true ∧
    (if (retroHoldOf st.s t).1.code == signOffRestingRoot then
      u.state = TaskHeldForChildren ∧ u.retroHeldMovedBack = mb
    else u.state = TaskAwaitingChildren ∧ ∃ added, q.effects = st.effects ++ added ∧
      ∃ f ∈ added, f.kind = EffectAwaitChildren ∧ f.owe.movedBack = mb ∧ f.owe.reason = reason ∧
        f.children = completionChildren st.s) := by
  dsimp only
  by_cases hc : ((retroHoldOf st.s t).1.code == signOffRestingRoot) = true
  · simp only [holdsStart, hr, hc, ↓reduceIte, Id.run_pure, true_and]
    have ht := holdRetro_task st _ { t with retroHeldMovedBack := mb } (retroHoldOf st.s t).1 n h
    exact ⟨ht.1, ht.2.1⟩
  · have ht : (tellEnded st n).s.tasks = st.s.tasks := by unfold tellEnded; split <;> rfl
    obtain ⟨before, he⟩ : ∃ before, (tellEnded st n).effects = st.effects ++ before := by
      unfold tellEnded
      split
      · exact ⟨[_], rfl⟩
      · exact ⟨[], by simp⟩
    have hc' := Bool.eq_false_iff.mpr hc
    simp only [holdsStart, hr, hc', Bool.false_eq_true, ↓reduceIte, Id.run_pure, true_and]
    unfold awaitChildren
    dsimp only [Id.run, pure, bind]
    repeat' split
    all_goals
      simp only [emit, putTask, ht, List.getD_eq_getElem?_getD, List.getElem?_set_self h, Option.getD_some,
        he, List.append_assoc]
      exact ⟨True.intro, _, rfl, _, List.mem_append_right _ List.mem_cons_self, rfl, rfl, rfl, rfl⟩

/-- The hold's own notice is in the words of its move. -/
theorem holdsStart_words (st : Stepping) (t : Task) (mb : Bool) (c : Handoff) (n : Notice) {reason : String}
    (hr : (retroHoldOf st.s t).2 = true) (hn : n.kind ≠ NoticeRetroHeld) :
    ∀ f ∈ (holdsStart st t mb c n reason).2.effects, f.notice.kind = NoticeRetroHeld →
      f ∈ st.effects ∨ f.notice.why = retroHeldWords st.s.issue (retroHoldOf st.s t).1 mb := by
  by_cases hc : ((retroHoldOf st.s t).1.code == signOffRestingRoot) = true
  · simp only [holdsStart, hr, hc, ↓reduceIte, Id.run_pure]
    exact holdRetro_words st _ { t with retroHeldMovedBack := mb } (retroHoldOf st.s t).1 n hn
  · intro f hf hk
    have hc' := Bool.eq_false_iff.mpr hc
    simp only [holdsStart, hr, hc', Bool.false_eq_true, ↓reduceIte, Id.run_pure] at hf
    unfold awaitChildren at hf
    dsimp only [Id.run, pure, bind] at hf
    repeat' split at hf
    all_goals
      simp only [emit, List.mem_append, List.mem_singleton] at hf
      rcases hf with (hf | rfl) | rfl
      · unfold tellEnded at hf
        split at hf
        · simp only [emit, List.mem_append, List.mem_singleton] at hf
          rcases hf with hf | rfl
          · exact Or.inl hf
          · exact absurd hk hn
        · exact Or.inl hf
      · exact absurd (show (default : Notice).kind = NoticeRetroHeld from hk) (by decide)
      · exact absurd (show NoticeAwaitingChildren = NoticeRetroHeld from hk) (by decide)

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

/-- The re-tell's words are the hold's words for the same run: after the hold of an entry from the move `mb`, the
settle's later tell of any hold `hold'` of the task tells it in the words of `mb`, as the hold told its own. -/
theorem retell_after_hold (st : Stepping) (t : Task) (mb : Bool) (c : Handoff) (n : Notice) {reason : String}
    (hr : (retroHoldOf st.s t).2 = true) (hc : ((retroHoldOf st.s t).1.code == signOffRestingRoot) = true)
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
    simp only [hr, hc, ↓reduceIte, Id.run_pure]
  have hsMove := (holdsStart_sets_move st t mb c n (reason := reason) hr h).2
  simp only [hc, ↓reduceIte] at hsMove
  have hm := hsMove.2
  have hi : (holdsStart st t mb c n reason).2.s.issue = st.s.issue := by rw [hs]; exact holdRetro_issue _ _ _ _ _
  rcases holdRetro_words _ _ _ hold' default (by decide) f hf hk with h1 | h1
  · exact Or.inl h1
  · rw [hm, hi] at h1
    exact Or.inr h1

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
