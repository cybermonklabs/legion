import Cores.Workflow.ProofsBase

namespace Workflow.C5Frames

/-- A task's identity and line come from the input, unless its line is empty. -/
def Linked (s : State) (t : Task) : Prop :=
  t.line = [] ∨ ∃ original ∈ s.tasks, original.id = t.id ∧ original.line = t.line

def LinesFrom (s : State) (tasks : List Task) : Prop :=
  ∀ t ∈ tasks, Linked s t

theorem lines_refl (s : State) : LinesFrom s s.tasks := by
  intro t ht
  exact Or.inr ⟨t, ht, rfl, rfl⟩

theorem linked_getD {s : State} {tasks : List Task} (h : LinesFrom s tasks) (i : Nat) :
    Linked s (tasks.getD i default) := by
  by_cases hi : i < tasks.length
  · simpa [List.getD_eq_getElem?_getD, hi] using h tasks[i] (List.getElem_mem hi)
  · simp only [List.getD_eq_getElem?_getD, List.getElem?_eq_none (Nat.le_of_not_gt hi), Option.getD_none]
    exact Or.inl rfl

theorem lines_putTask {s : State} {tasks : List Task} {i : Nat} {t : Task}
    (h : LinesFrom s tasks) (ht : Linked s t) : LinesFrom s (putTask tasks i t) := by
  intro x hx
  simp only [putTask] at hx
  rcases List.mem_or_eq_of_mem_set hx with hx | rfl
  · exact h x hx
  · exact ht

theorem linked_of_fields {s : State} {t u : Task} (h : Linked s t)
    (hid : u.id = t.id) (hline : u.line = t.line) : Linked s u := by
  rcases h with h | ⟨original, hm, hi, hl⟩
  · exact Or.inl (hline.trans h)
  · exact Or.inr ⟨original, hm, hi.trans hid.symm, hl.trans hline.symm⟩

theorem linked_forIn {α : Type} {s : State} (xs : List α) (t : Task) (f : α → Task → Task)
    (h : Linked s t) (hf : ∀ a t, Linked s t → Linked s (f a t)) :
    Linked s (forIn xs t (fun a t => pure (ForInStep.yield (f a t))) : Id Task) := by
  induction xs generalizing t with
  | nil => exact h
  | cons a xs ih =>
    rw [List.forIn_cons]
    exact ih (f a t) (hf a t h)

theorem linked_merging {s : State} {t : Task} {place : Int64} (h : Linked s t)
    (hm : (stepAt t place).1.phase = Merging) :
    ∃ original ∈ s.tasks, original.id = t.id ∧
      (stepAt original place).1.phase = Merging ∧ (stepAt original place).1.role = (stepAt t place).1.role := by
  rcases h with hl | ⟨original, ho, hi, hl⟩
  · unfold stepAt at hm
    split at hm <;> simp only [hl, List.getD_nil, Prod.fst] at hm <;> exact absurd hm (by decide)
  · have hs : stepAt original place = stepAt t place := by simp only [stepAt, hl]
    exact ⟨original, ho, hi, by rw [hs]; exact hm, by rw [hs]⟩

theorem countRound_fields (s : State) (t : Task) (pr : PullRequest) (place : Int64) :
    (countRound s t pr place).1.id = t.id ∧ (countRound s t pr place).1.line = t.line := by
  unfold countRound
  simp only [Id.run_pure, Id.run_bind, show ∀ {α : Type} (x : α), (pure x : Id α) = x from fun _ => rfl,
    show ∀ {α : Type} (x : Id α), Id.run x = x from fun _ => rfl]
  repeat' split
  all_goals simp only [Id.run_bind, Id.run_pure, true_and]

theorem linked_countRound {s : State} {t : Task} (h : Linked s t)
    (state : State) (pr : PullRequest) (place : Int64) : Linked s (countRound state t pr place).1 := by
  exact linked_of_fields h (countRound_fields state t pr place).1 (countRound_fields state t pr place).2

end Workflow.C5Frames
