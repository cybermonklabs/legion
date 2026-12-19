import Cores.Workflow.ProgressPullKept

/-!
# The walk of `PullKept` through the copy's functions (INFRA-6532)

`KeepsPQ a b`: `KeepsPN a b` (`ProgressPassedNoMerge.lean`: `b` keeps each task's id, needs and line), `a`'s lines
name their merges as `MergeRoles` does, and `b` keeps `a`'s generation, holds only open runs `a` holds, keeps `a`'s own
pull request and its rows in key order, and, where `a`'s own pull request has no state, holds no task that runs at its
merge whose merger's row is completed (`MergerDone`). `KeepsPQX a b id` is the same but for the task of id `id`, which
a move writes before it enters its new place (`enter`), whose entry writes the step's row afresh (`enteredRow`).
-/

namespace Workflow

set_option linter.unusedSimpArgs false

open DoneOnly PassedNoMerge Progress

/-- The walk's relation. -/
structure KeepsPQ (a b : Stepping) : Prop where
  pn : KeepsPN a b
  roles : MergeRoles a.s
  gen : b.s.generation = a.s.generation
  runs : ∀ r ∈ b.s.openRuns, r ∈ a.s.openRuns
  pr : b.s.pullRequest = a.s.pullRequest
  sorted : Heads.RowsSorted b.s.rows
  done : a.s.pullRequest.state = "" → ∀ t ∈ b.s.tasks, ¬ MergerDone b.s t

/-- The walk's relation but for the task of id `e`, which a move wrote and has not entered yet. -/
structure KeepsPQX (a b : Stepping) (e : String) : Prop where
  pn : KeepsPN a b
  roles : MergeRoles a.s
  gen : b.s.generation = a.s.generation
  runs : ∀ r ∈ b.s.openRuns, r ∈ a.s.openRuns
  pr : b.s.pullRequest = a.s.pullRequest
  sorted : Heads.RowsSorted b.s.rows
  done : a.s.pullRequest.state = "" → ∀ t ∈ b.s.tasks, t.id ≠ e → ¬ MergerDone b.s t

theorem KeepsPQ.refl (a : Stepping) (hN : (a.s.tasks.map (·.id)).Nodup) (hM : MergeRoles a.s)
    (hs : Heads.RowsSorted a.s.rows) (hD : a.s.pullRequest.state = "" → ∀ t ∈ a.s.tasks, ¬ MergerDone a.s t) :
    KeepsPQ a a :=
  ⟨KeepsPN.refl a hN, hM, rfl, fun _ h => h, rfl, hs, hD⟩

theorem KeepsPQ.toX {a b : Stepping} (h : KeepsPQ a b) (e : String) : KeepsPQX a b e :=
  ⟨h.pn, h.roles, h.gen, h.runs, h.pr, h.sorted, fun hp t ht _ => h.done hp t ht⟩

/-- `MergerDone` reads a task's id, place, state and line, and the rows. -/
theorem mergerDone_congr {S S' : State} {t t' : Task} (hr : S'.rows = S.rows) (hid : t'.id = t.id)
    (hat : t'.«at» = t.«at») (hst : t'.state = t.state) (hl : t'.line = t.line) (h : ¬ MergerDone S t) :
    ¬ MergerDone S' t' := by
  rintro ⟨h1, h2, h3⟩
  refine h ⟨hst ▸ h1, ?_, ?_⟩
  · unfold phaseAt stepAt at h2 ⊢; rw [hat, hl] at h2; exact h2
  · rw [hr, hid, hat] at h3; exact h3

/-- A task that does not run is not `MergerDone`. -/
theorem not_mergerDone_of_state {S : State} {t : Task} (h : t.state ≠ TaskRunning) : ¬ MergerDone S t :=
  fun hd => h hd.1

/-- A record update that keeps the tasks, the rows, the open runs, the pull request and the generation. -/
theorem KeepsPQ.mk {a x : Stepping} {S : State} {E : List Effect} {t : Core.Time} (h : KeepsPQ a x)
    (ht : S.tasks = x.s.tasks) (hr : S.rows = x.s.rows) (ho : S.openRuns = x.s.openRuns)
    (hp : S.pullRequest = x.s.pullRequest) (hg : S.generation = x.s.generation) :
    KeepsPQ a { s := S, effects := E, «at» := t } := by
  refine ⟨KeepsPN.mk h.pn ht, h.roles, hg.trans h.gen, fun r hr' => h.runs r (ho ▸ hr'), hp.trans h.pr,
    hr ▸ h.sorted, fun hp0 u hu => ?_⟩
  rw [ht] at hu
  exact mergerDone_congr (S := x.s) hr rfl rfl rfl rfl (h.done hp0 u hu)

theorem KeepsPQX.mk {a x : Stepping} {e : String} {S : State} {E : List Effect} {t : Core.Time} (h : KeepsPQX a x e)
    (ht : S.tasks = x.s.tasks) (hr : S.rows = x.s.rows) (ho : S.openRuns = x.s.openRuns)
    (hp : S.pullRequest = x.s.pullRequest) (hg : S.generation = x.s.generation) :
    KeepsPQX a { s := S, effects := E, «at» := t } e := by
  refine ⟨KeepsPN.mk h.pn ht, h.roles, hg.trans h.gen, fun r hr' => h.runs r (ho ▸ hr'), hp.trans h.pr,
    hr ▸ h.sorted, fun hp0 u hu hne => ?_⟩
  rw [ht] at hu
  exact mergerDone_congr (S := x.s) hr rfl rfl rfl rfl (h.done hp0 u hu hne)

/-- A task of a list written at index `i` is the written one or one of the list. -/
theorem mem_putTask {l : List Task} {i : Nat} {T u : Task} (hu : u ∈ putTask l i T) : u = T ∨ u ∈ l := by
  unfold putTask at hu
  exact List.mem_or_eq_of_mem_set hu |>.symm

/-- A record update that writes one task `TaskPN` holds of, not `MergerDone` where the walk reads it. -/
theorem KeepsPQ.put {a x : Stepping} {S : State} {E : List Effect} {t : Core.Time} {i : Nat} {T : Task}
    (h : KeepsPQ a x) (ht : S.tasks = putTask x.s.tasks i T) (hr : S.rows = x.s.rows)
    (ho : S.openRuns = x.s.openRuns) (hp : S.pullRequest = x.s.pullRequest) (hg : S.generation = x.s.generation)
    (hT : TaskPN a.s i T) (hD : a.s.pullRequest.state = "" → ¬ MergerDone x.s T) :
    KeepsPQ a { s := S, effects := E, «at» := t } := by
  refine ⟨KeepsPN.put h.pn ht hT, h.roles, hg.trans h.gen, fun r hr' => h.runs r (ho ▸ hr'), hp.trans h.pr,
    hr ▸ h.sorted, fun hp0 u hu => ?_⟩
  rw [ht] at hu
  rcases mem_putTask hu with rfl | hu
  · exact mergerDone_congr (S := x.s) hr rfl rfl rfl rfl (hD hp0)
  · exact mergerDone_congr (S := x.s) hr rfl rfl rfl rfl (h.done hp0 u hu)

/-- A move's write of its task: the walk reads every other task. -/
theorem KeepsPQ.putX {a x : Stepping} {S : State} {E : List Effect} {t : Core.Time} {i : Nat} {T : Task}
    (h : KeepsPQ a x) (ht : S.tasks = putTask x.s.tasks i T) (hr : S.rows = x.s.rows)
    (ho : S.openRuns = x.s.openRuns) (hp : S.pullRequest = x.s.pullRequest) (hg : S.generation = x.s.generation)
    (hT : TaskPN a.s i T) : KeepsPQX a { s := S, effects := E, «at» := t } T.id := by
  refine ⟨KeepsPN.put h.pn ht hT, h.roles, hg.trans h.gen, fun r hr' => h.runs r (ho ▸ hr'), hp.trans h.pr,
    hr ▸ h.sorted, fun hp0 u hu hne => ?_⟩
  rw [ht] at hu
  rcases mem_putTask hu with rfl | hu
  · exact absurd rfl hne
  · exact mergerDone_congr (S := x.s) hr rfl rfl rfl rfl (h.done hp0 u hu)

end Workflow
