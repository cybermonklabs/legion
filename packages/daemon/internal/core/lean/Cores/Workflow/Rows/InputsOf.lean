import Cores.Workflow.Rows.Inputs

/-!
# The inputs a task reads

`implementationInputs` (`Attest.lean`) walks a task's needs to tasks that own their work. For distinct task IDs,
`implementationInputs_spec` says its answer names distinct tasks of the state, each of which owns its work.
-/

namespace Workflow.Rows

open Workflow

set_option linter.unusedSimpArgs false

/-- Every id `found` names is of a task that owns work. -/
def FoundOK (tasks : List Task) (acc : List String × List String) : Prop :=
  ∀ x ∈ acc.2, ownsWork (taskOf tasks x).1 = true

theorem visitInputs_ok (tasks : List Task) : ∀ (fuel : Nat) (id : String) (acc : List String × List String),
    FoundOK tasks acc → FoundOK tasks (visitInputs tasks fuel id acc)
  | 0, _, _, h => h
  | fuel + 1, id, (seen, found), h => by
    unfold visitInputs
    by_cases hs : seen.contains id = true
    · simp only [hs, ↓reduceIte]; exact h
    · simp only [hs, Bool.false_eq_true, ↓reduceIte]
      split
      · exact h
      · split
        · rename_i himp
          intro x hx
          rcases List.mem_append.mp hx with hx | hx
          · exact h x hx
          · rw [List.mem_singleton.mp hx]; exact himp
        · have hfold : ∀ (l : List String) (a : List String × List String), FoundOK tasks a →
              FoundOK tasks (l.foldl (fun acc need => visitInputs tasks fuel need acc) a) := by
            intro l
            induction l with
            | nil => intro a ha; exact ha
            | cons n l ih => intro a ha; exact ih _ (visitInputs_ok tasks fuel n a ha)
          exact hfold _ _ h

theorem taskOf_getD {l : List Task} (hnd : (l.map (·.id)).Nodup) {u : Task} (hu : u ∈ l) : (taskOf l u.id).1 = u := by
  obtain ⟨j, hj, hju⟩ := List.getElem_of_mem hu
  have hget : l.getD j default = u := by simp [List.getD_eq_getElem?_getD, hj, hju]
  have := taskIndex_nodup hnd hj
  rw [hget] at this
  have hm : u.id ∈ l.map (·.id) := List.mem_map_of_mem hu
  have hpair : taskIndex l u.id = (j, true) := by
    cases hi : firstIndex u.id (l.map (·.id)) with
    | none => exact absurd hm (firstIndex_none hi)
    | some k =>
      have hk : taskIndex l u.id = (k, true) := by simp [taskIndex_eq, hi]
      rw [hk] at this ⊢
      simp only at this
      rw [this]
  unfold taskOf
  rw [hpair]
  simp only [↓reduceIte]
  exact hget

/-- What `implementationInputs` answers, read as the rule. -/
theorem implementationInputs_spec (tasks : List Task) (t : Task) (hnd : (tasks.map (·.id)).Nodup) :
    (implementationInputs tasks t).Nodup ∧
    ∀ x ∈ implementationInputs tasks t, ∃ u ∈ tasks, u.id = x ∧ ownsWork u = true := by
  unfold implementationInputs
  simp only [Id.run_bind]
  generalize hacc : (forIn t.needs (([], []) : List String × List String) fun need r =>
    (pure (ForInStep.yield (visitInputs tasks (needsFuel tasks t) need r)) : Id _)) = acc
  have hok : FoundOK tasks acc := by
    rw [← hacc]
    exact forIn_inv _ _ _ (FoundOK tasks) (fun x hx => by simp at hx)
      (fun n a ha => visitInputs_ok tasks _ n a ha)
  -- the second loop keeps the ids of the tasks `acc` found, in the tasks' order
  have hloop : ∀ (l : List Task) (init : List String),
      (forIn (m := Id) l init fun u r =>
        if acc.2.contains u.id = true then pure (ForInStep.yield (r ++ [u.id])) else pure (ForInStep.yield r)) =
        init ++ (l.filter (fun u => acc.2.contains u.id)).map (·.id) := by
    intro l
    induction l with
    | nil => intro init; simp; rfl
    | cons u l ih =>
      intro init
      rw [List.forIn_cons]
      by_cases hc : acc.2.contains u.id = true
      · have hc' : u.id ∈ acc.2 := by simpa using hc
        simp only [hc, ↓reduceIte, pure_bind]
        rw [ih]
        simp [List.filter_cons, hc']
      · have hc' : u.id ∉ acc.2 := by simpa using hc
        simp only [hc, Bool.false_eq_true, ↓reduceIte, pure_bind]
        rw [ih]
        simp [List.filter_cons, hc']
  simp only [Id.run_pure, id_run]
  rw [hloop, List.nil_append]
  refine ⟨List.Nodup.sublist (List.Sublist.map _ (List.filter_sublist)) hnd, fun x hx => ?_⟩
  obtain ⟨u, hu, rfl⟩ := List.mem_map.mp hx
  obtain ⟨hut, hc⟩ := List.mem_filter.mp hu
  refine ⟨u, hut, rfl, ?_⟩
  have := hok u.id (List.contains_iff_mem.mp hc |> fun h => by simpa using hc)
  rw [taskOf_getD hnd hut] at this
  exact this

private def reviewDependency (pr impl : Bool) : Task :=
  let line : List LineStep :=
    if impl then [{ (default : LineStep) with phase := Implementing, role := Implementer, implements := true }]
    else [{ (default : LineStep) with phase := Reviewing, role := Reviewer },
      { (default : LineStep) with phase := Accepting, role := Architect }]
  { (default : Task) with id := "a", pullRequestWork := pr, line }

/-- A direct dependency supplies the work of an existing pull request or an implementation, but not an
ordinary task that owns neither. -/
theorem implementationInputs_existing_pull_request :
    let reader : Task := { (default : Task) with id := "b", needs := ["a"] }
    implementationInputs [reviewDependency true false, reader] reader = ["a"] ∧
    implementationInputs [reviewDependency false false, reader] reader = [] ∧
    implementationInputs [reviewDependency false true, reader] reader = ["a"] := by
  decide +kernel

end Workflow.Rows
