import Cores.ProgressLine.Workflow.ProgressPullKept
import Cores.ProgressLine.Workflow.ProgressHeads
import Cores.ProgressLine.Workflow.Rows.EnterExact

namespace ProgressLine
open _root_.Workflow

/-!
# The walk of `PullKept` through the copy's functions (INFRA-6532)

`KeepsPQ a b ex`: `KeepsPN a b` (`ProgressPassedNoMerge.lean`: `b` keeps each task's id, needs and line), `a`'s lines
name their merges as `MergeRoles` does, `b` keeps `a`'s own pull request, and, where `a`'s own pull request has no
state, holds no task that runs at its merge whose merger's row is completed (`MergerDone`), but the tasks of `ex`,
which a move wrote at a place it has not entered yet: the entry writes the step's row afresh (`enteredRow`), so the
completion of an earlier visit does not stand.
-/

namespace Workflow

set_option linter.unusedSimpArgs false

open DoneOnly PassedNoMerge Progress

/-- The walk's relation. -/
structure KeepsPQ (a b : Stepping) (ex : List String) : Prop where
  pn : KeepsPN a b
  roles : MergeRoles a.s
  pr : b.s.pullRequest = a.s.pullRequest
  sorted : Heads.RowsSorted b.s.rows
  done : a.s.pullRequest.state = "" → ∀ t ∈ b.s.tasks, t.id ∉ ex → ¬ MergerDone b.s t

namespace PullKeptWalk

/-- `MergerDone` reads a task's id, place, state and line, and the rows. -/
theorem nmd_congr {S S' : State} {t t' : Task} (h : ¬ MergerDone S t) (hr : S'.rows = S.rows) (hid : t'.id = t.id)
    (hat : t'.«at» = t.«at») (hst : t'.state = t.state) (hl : t'.line = t.line) : ¬ MergerDone S' t' := by
  rintro ⟨h1, h2, h3⟩
  refine h ⟨hst ▸ h1, ?_, ?_⟩
  · unfold phaseAt stepAt at h2 ⊢; rw [hat, hl] at h2; exact h2
  · rw [hr, hid, hat] at h3; exact h3

/-- A task that does not run is not `MergerDone`. -/
theorem nmd_state {S : State} {t : Task} (h : t.state ≠ TaskRunning) : ¬ MergerDone S t := fun hd => h hd.1

/-- A task whose step is not a merge is not `MergerDone`. -/
theorem nmd_phase {S : State} {t : Task} (h : phaseAt t ≠ Merging) : ¬ MergerDone S t := fun hd => h hd.2.1

theorem nmd_default (S : State) : ¬ MergerDone S default := nmd_state (by decide)

/-- A task of a list written at index `i` is the written one or one of the list. -/
theorem mem_putTask {l : List Task} {i : Nat} {T u : Task} (hu : u ∈ putTask l i T) : u = T ∨ u ∈ l := by
  unfold putTask at hu
  exact (List.mem_or_eq_of_mem_set hu).symm

end PullKeptWalk

open PullKeptWalk

theorem KeepsPQ.refl (a : Stepping) (hN : (a.s.tasks.map (·.id)).Nodup) (hM : MergeRoles a.s)
    (hs : Heads.RowsSorted a.s.rows) (hD : MergerKept a.s) (ex : List String) : KeepsPQ a a ex :=
  ⟨KeepsPN.refl a hN, hM, rfl, hs, fun hp t ht _ hd => hD t ht hd hp⟩

theorem KeepsPQ.nmd {a x : Stepping} {ex : List String} (h : KeepsPQ a x ex) {t : Task} (ht : t ∈ x.s.tasks)
    (hp : a.s.pullRequest.state = "") (hid : t.id ∉ ex) : ¬ MergerDone x.s t := h.done hp t ht hid

theorem KeepsPQ.nmd_getD {a x : Stepping} {ex : List String} (h : KeepsPQ a x ex) (i : Nat)
    (hp : a.s.pullRequest.state = "") (hid : (x.s.tasks.getD i default).id ∉ ex) :
    ¬ MergerDone x.s (x.s.tasks.getD i default) := by
  rcases Heads.getD_mem_or (l := x.s.tasks) i with hm | hm
  · exact h.done hp _ hm hid
  · rw [hm]; exact nmd_default _

theorem KeepsPQ.mono {a x : Stepping} {ex ex' : List String} (h : KeepsPQ a x ex) (hs : ∀ e ∈ ex, e ∈ ex') :
    KeepsPQ a x ex' :=
  ⟨h.pn, h.roles, h.pr, h.sorted, fun hp t ht hid => h.done hp t ht fun he => hid (hs _ he)⟩

/-- The walk with the task of id `e` back: no task of that id is `MergerDone`. -/
theorem KeepsPQ.unX {a x : Stepping} {e : String} {ex : List String} (h : KeepsPQ a x (e :: ex))
    (he : a.s.pullRequest.state = "" → ∀ t ∈ x.s.tasks, t.id = e → ¬ MergerDone x.s t) : KeepsPQ a x ex := by
  refine ⟨h.pn, h.roles, h.pr, h.sorted, fun hp t ht hid => ?_⟩
  by_cases hte : t.id = e
  · exact he hp t ht hte
  · exact h.done hp t ht fun hm => (List.mem_cons.1 hm).elim hte hid

/-- The walk with the task of id `e` back where `e` is not excepted otherwise. -/
theorem KeepsPQ.unXOut {a x : Stepping} {e : String} {ex : List String} (h : KeepsPQ a x (e :: ex))
    (he : a.s.pullRequest.state = "" → e ∉ ex → ∀ t ∈ x.s.tasks, t.id = e → ¬ MergerDone x.s t) :
    KeepsPQ a x ex := by
  refine ⟨h.pn, h.roles, h.pr, h.sorted, fun hp t ht hid => ?_⟩
  by_cases hte : t.id = e
  · exact he hp (hte ▸ hid) t ht hte
  · exact h.done hp t ht fun hm => (List.mem_cons.1 hm).elim hte hid

/-- A record update that keeps the tasks, the rows and the pull request. -/
theorem KeepsPQ.upd {a x : Stepping} {ex : List String} {S : State} {E : List Effect} {t : Core.Time}
    (h : KeepsPQ a x ex) (ht : S.tasks = x.s.tasks) (hr : S.rows = x.s.rows) (hp : S.pullRequest = x.s.pullRequest) :
    KeepsPQ a { s := S, effects := E, «at» := t } ex := by
  refine ⟨KeepsPN.mk h.pn ht, h.roles, hp.trans h.pr, hr ▸ h.sorted, fun hp0 u hu hid => ?_⟩
  rw [ht] at hu
  exact nmd_congr (S := x.s) (h.done hp0 u hu hid) hr rfl rfl rfl rfl

/-- A record update that writes one task `TaskPN` holds of, not `MergerDone` where the walk reads it. -/
theorem KeepsPQ.put {a x : Stepping} {ex : List String} {S : State} {E : List Effect} {t : Core.Time} {i : Nat}
    {T : Task} (h : KeepsPQ a x ex) (ht : S.tasks = putTask x.s.tasks i T) (hr : S.rows = x.s.rows)
    (hp : S.pullRequest = x.s.pullRequest) (hT : TaskPN a.s i T)
    (hD : a.s.pullRequest.state = "" → T.id ∉ ex → ¬ MergerDone x.s T) :
    KeepsPQ a { s := S, effects := E, «at» := t } ex := by
  refine ⟨KeepsPN.put h.pn ht hT, h.roles, hp.trans h.pr, hr ▸ h.sorted, fun hp0 u hu hid => ?_⟩
  rw [ht] at hu
  rcases mem_putTask hu with rfl | hu
  · exact nmd_congr (S := x.s) (hD hp0 hid) hr rfl rfl rfl rfl
  · exact nmd_congr (S := x.s) (h.done hp0 u hu hid) hr rfl rfl rfl rfl

/-- A record update that writes at an index a task of the id, place, state and line of the task there. -/
theorem KeepsPQ.putSame {a x : Stepping} {ex : List String} {S : State} {E : List Effect} {t : Core.Time} {i : Nat}
    {T : Task} (h : KeepsPQ a x ex) (ht : S.tasks = putTask x.s.tasks i T) (hr : S.rows = x.s.rows)
    (hp : S.pullRequest = x.s.pullRequest) (hid : T.id = (x.s.tasks.getD i default).id)
    (hat : T.«at» = (x.s.tasks.getD i default).«at») (hst : T.state = (x.s.tasks.getD i default).state)
    (hl : T.line = (x.s.tasks.getD i default).line) (hT : TaskPN a.s i T) :
    KeepsPQ a { s := S, effects := E, «at» := t } ex := by
  refine KeepsPQ.put h ht hr hp hT fun hp0 hid' => ?_
  rw [hid] at hid'
  exact nmd_congr (h.nmd_getD i hp0 hid') rfl hid hat hst hl

/-- A move's write of its task, which it has not entered yet: the walk reads every other task. -/
theorem KeepsPQ.putX {a x : Stepping} {ex : List String} {S : State} {E : List Effect} {t : Core.Time} {i : Nat}
    {T : Task} (h : KeepsPQ a x ex) (ht : S.tasks = putTask x.s.tasks i T) (hr : S.rows = x.s.rows)
    (hp : S.pullRequest = x.s.pullRequest) (hT : TaskPN a.s i T) :
    KeepsPQ a { s := S, effects := E, «at» := t } (T.id :: ex) := by
  refine ⟨KeepsPN.put h.pn ht hT, h.roles, hp.trans h.pr, hr ▸ h.sorted, fun hp0 u hu hid => ?_⟩
  rw [ht] at hu
  rcases mem_putTask hu with rfl | hu
  · exact absurd List.mem_cons_self hid
  · exact nmd_congr (S := x.s) (h.done hp0 u hu fun he => hid (List.mem_cons_of_mem _ he)) hr rfl rfl rfl rfl

/-- A record update that writes one row: where it is the merger's and completed, either the row it replaces at its
key was completed already, or no task the walk reads stands at its place running at a merge. -/
theorem KeepsPQ.row {a x : Stepping} {ex : List String} {S : State} {E : List Effect} {t : Core.Time} {w : Row}
    (h : KeepsPQ a x ex) (ht : S.tasks = x.s.tasks) (hr : S.rows = putRow x.s.rows w)
    (hp : S.pullRequest = x.s.pullRequest)
    (hw : a.s.pullRequest.state = "" → w.role = Merger → w.completed ≠ 0 →
      (rowAt x.s.rows w.task w.place Merger).completed ≠ 0 ∨
        ∀ u ∈ x.s.tasks, u.id ∉ ex → u.id = w.task → u.«at» = w.place →
          ¬ (u.state = TaskRunning ∧ phaseAt u = Merging)) :
    KeepsPQ a { s := S, effects := E, «at» := t } ex := by
  refine ⟨KeepsPN.mk h.pn ht, h.roles, hp.trans h.pr, hr ▸ Heads.rowsSorted_putRow h.sorted w,
    fun hp0 u hu hid => ?_⟩
  rw [ht] at hu
  rintro ⟨h1, h2, h3⟩
  change (rowAt S.rows u.id u.«at» Merger).completed ≠ 0 at h3
  rw [hr] at h3
  rcases rowAt_putRow_cases x.s.rows w u.id u.«at» Merger with he | he
  · rw [he] at h3
    have hk := rowAt_key (putRow x.s.rows w) u.id u.«at» Merger
    rw [he] at hk
    rcases hw hp0 hk.2.2 h3 with hold | hno
    · rw [hk.1, hk.2.1] at hold
      exact h.done hp0 u hu hid ⟨h1, h2, hold⟩
    · exact hno u hu hid hk.1.symm hk.2.1.symm ⟨h1, h2⟩
  · rw [he] at h3
    exact h.done hp0 u hu hid ⟨h1, h2, h3⟩

/-- A row the copy read of a stepping, as the walk from `a` reads it: where `a`'s own pull request has no state and the
row is the merger's and completed, the stepping's rows hold a completed merger row at its key, or no task of its task's
id runs at its merge. -/
def RowHeld (a x : Stepping) (row : Row) : Prop :=
  a.s.pullRequest.state = "" → row.role = Merger → row.completed ≠ 0 →
    (rowAt x.s.rows row.task row.place Merger).completed ≠ 0 ∨
      ∀ u ∈ x.s.tasks, u.id = row.task → ¬ (u.state = TaskRunning ∧ phaseAt u = Merging)

/-- A row written over one the copy read keeps the completion at its key, or the key's task does not run at its merge:
`KeepsPQ.row`'s side condition. -/
theorem rowHeld_side {a x y : Stepping} {row w : Row} {ex : List String} (hrow : RowHeld a x row)
    (hy : y.s.rows = x.s.rows) (hyt : y.s.tasks = x.s.tasks) (h1 : w.task = row.task) (h2 : w.place = row.place)
    (h3 : w.role = row.role) (h4 : w.completed = row.completed) (hp : a.s.pullRequest.state = "")
    (hr : w.role = Merger) (hc : w.completed ≠ 0) :
    (rowAt y.s.rows w.task w.place Merger).completed ≠ 0 ∨ ∀ u ∈ y.s.tasks, u.id ∉ ex → u.id = w.task →
      u.«at» = w.place → ¬ (u.state = TaskRunning ∧ phaseAt u = Merging) := by
  rcases hrow hp (h3 ▸ hr) (h4 ▸ hc) with hk | hk
  · left
    rw [hy, h1, h2]
    exact hk
  · right
    intro u hu _ hid _
    rw [hyt] at hu
    exact hk u hu (hid.trans h1)

/-- The row `rowAt` reads where `rowOf` finds none has no completion. -/
theorem rowAt_completed_of_not_found {rows : List Row} {task : String} {place : Int64} {role : String}
    (h : (rowOf rows task place role).2 = false) : (rowAt rows task place role).completed = 0 := by
  unfold rowAt
  rcases hr : rowOf rows task place role with ⟨row, ok⟩
  rw [hr] at h
  dsimp only at h
  subst h
  rfl

/-- The row `rowAt` reads where `rowOf` finds one is that one. -/
theorem rowAt_of_found {rows : List Row} {task : String} {place : Int64} {role : String}
    (h : (rowOf rows task place role).2 = true) : rowAt rows task place role = (rowOf rows task place role).1 := by
  unfold rowAt
  rcases hr : rowOf rows task place role with ⟨row, ok⟩
  rw [hr] at h
  dsimp only at h
  subst h
  rfl

/-- A row the copy read of the stepping it writes: `rowOf` found it. -/
theorem rowHeld_of_found {a x : Stepping} {task : String} {place : Int64} {role : String}
    (h : (rowOf x.s.rows task place role).2 = true) : RowHeld a x (rowOf x.s.rows task place role).1 := by
  intro _ hr hc
  left
  obtain ⟨h1, h2, h3⟩ := rowOf_key h
  have hrole : Merger = role := hr.symm.trans h3
  rw [h1, h2, hrole, rowAt_of_found h]
  exact hc

/-- Where `rowOf` finds no row it answers the default one. -/
theorem rowOf_fst_of_not_found : ∀ {rows : List Row} {task : String} {place : Int64} {role : String},
    (rowOf rows task place role).2 = false → (rowOf rows task place role).1 = default
  | [], _, _, _, _ => rfl
  | x :: rows, task, place, role, h => by
    rw [rowOf_cons] at h ⊢
    split at h
    · simp at h
    · rename_i hc
      simp only [hc, Bool.false_eq_true, ↓reduceIte]
      exact rowOf_fst_of_not_found h

/-- A row the copy read of the stepping it writes, found or not (`rowOf`'s default row has no completion). -/
theorem rowHeld_rowOf (a x : Stepping) (task : String) (place : Int64) (role : String) :
    RowHeld a x (rowOf x.s.rows task place role).1 := by
  cases hf : (rowOf x.s.rows task place role).2
  · intro _ _ hc
    rw [rowOf_fst_of_not_found hf] at hc
    exact absurd rfl hc
  · exact rowHeld_of_found hf

theorem completed_bind {α : Type} (x : Id α) (f : α → Id (Row × Bool))
    (h : ∀ a, (f a).run.1.completed = 0) : (x >>= f).run.1.completed = 0 := h x.run

/-- The row an entry writes has no completion (`enteredRow`: built from the default row). -/
theorem enteredRow_completed (s : State) (t : Task) (step : LineStep) : (enteredRow s t step).1.completed = 0 := by
  unfold enteredRow
  rcases rowOf s.rows t.id t.«at» step.role with ⟨found, kept⟩
  cases kept
  · simp only [Bool.false_eq_true, ↓reduceIte, Id.run_pure]
    split
    · rfl
    · split
      · rfl
      · apply completed_bind
        intro a
        split <;> split <;> rfl
  · simp only [↓reduceIte, Id.run_pure]
    split
    · rfl
    · split
      · rfl
      · apply completed_bind
        intro a
        split <;> split <;> rfl

/-- A completed row an entry wrote is a contradiction. -/
theorem enteredRow_absurd {s : State} {t : Task} {step : LineStep} {P : Prop}
    (h : (enteredRow s t step).1.completed ≠ 0) : P :=
  absurd (enteredRow_completed s t step) h

/-- A task whose id the walk excepts by its head is a contradiction where its id is said not excepted. -/
theorem absurd_mem_cons {a : String} {l : List String} {P : Prop} (h : a ∉ a :: l) : P :=
  absurd List.mem_cons_self h

theorem absurd_ne_self {α : Type} {a : α} {P : Prop} (h : a ≠ a) : P := absurd rfl h

theorem rowAt_role_eq (rows : List Row) (task : String) (p : Int64) (role : String) :
    (rowAt rows task p role).role = role := (rowAt_key rows task p role).2.2

theorem recordReview_role {s : State} {row : Row} {run : Run} {head : String} :
    (recordReview s row run head).role = row.role := by
  unfold recordReview
  split <;> rfl

/-- Closes `w.role ≠ Merger` of a row of another role the copy writes: `rowAt`'s role, through `if`s, a decision
written (`{ _ with decision }`) and a review recorded (`recordReview`). -/
macro "role_ne" : tactic => `(tactic| first
  | decide
  | (dsimp only; simp only [apply_ite Row.role, rowAt_role_eq, recordReview_role, ite_self] <;> decide)
  | (simp only [apply_ite Row.role, rowAt_role_eq, recordReview_role, ite_self] <;> decide))

/-! ### Through the copy's `do` blocks -/

def KeepsPQP (a : Stepping) (ex : List String) (p : Bool × Stepping) : Prop := KeepsPQ a p.2 ex

def KeepsPQStep (a : Stepping) (ex : List String) : ForInStep Stepping → Prop
  | .yield y => KeepsPQ a y ex
  | .done y => KeepsPQ a y ex

def KeepsPQStepM (a : Stepping) (ex : List String) {β : Type} : ForInStep (Stepping × β) → Prop
  | .yield z => KeepsPQ a z.1 ex
  | .done z => KeepsPQ a z.1 ex

def OptKeepsPQ (a : Stepping) (ex : List String) (o : Option (Bool × Stepping)) : Prop :=
  ∀ r, o = some r → KeepsPQP a ex r

def OptKeepsPQStep (a : Stepping) (ex : List String) {β : Type} : ForInStep (Option (Bool × Stepping) × β) → Prop
  | .yield z => OptKeepsPQ a ex z.1
  | .done z => OptKeepsPQ a ex z.1

section
variable {a : Stepping} {ex : List String}

theorem kq_ite {x y : Stepping} {c : Prop} [Decidable c] (hx : KeepsPQ a x ex) (hy : KeepsPQ a y ex) :
    KeepsPQ a (if c then x else y) ex := by
  split
  · exact hx
  · exact hy

theorem kq_bind {m : Id Stepping} {k : Stepping → Id Stepping} (hm : KeepsPQ a m ex)
    (hk : ∀ y, KeepsPQ a y ex → KeepsPQ a (k y) ex) : KeepsPQ a (m >>= k) ex := hk _ hm

theorem kqP_bind {m : Id Stepping} {k : Stepping → Id (Bool × Stepping)} (hm : KeepsPQ a m ex)
    (hk : ∀ y, KeepsPQ a y ex → KeepsPQP a ex (k y)) : KeepsPQP a ex (m >>= k : Id (Bool × Stepping)) := hk _ hm

theorem kq_pure {x : Stepping} (h : KeepsPQ a x ex) : KeepsPQ a (Pure.pure x : Id Stepping) ex := h

theorem kq_run {x : Id Stepping} (h : KeepsPQ a x ex) : KeepsPQ a (Id.run x) ex := h

theorem kqP_run {x : Id (Bool × Stepping)} (h : KeepsPQP a ex x) : KeepsPQP a ex (Id.run x) := h

theorem kqP_pure {x : Stepping} {b : Bool} (h : KeepsPQ a x ex) :
    KeepsPQP a ex (Pure.pure (b, x) : Id (Bool × Stepping)) := h

theorem kqP_mk {x : Stepping} {b : Bool} (h : KeepsPQ a x ex) : KeepsPQP a ex (b, x) := h

theorem kqP_ite {x y : Id (Bool × Stepping)} {c : Prop} [Decidable c] (hx : KeepsPQP a ex x)
    (hy : KeepsPQP a ex y) : KeepsPQP a ex (if c then x else y) := by
  split
  · exact hx
  · exact hy

theorem kq_forIn {α : Type} {init : Stepping} {l : List α} {f : α → Stepping → Id (ForInStep Stepping)}
    (h0 : KeepsPQ a init ex) (hf : ∀ x ∈ l, ∀ y, KeepsPQ a y ex → KeepsPQStep a ex (f x y)) :
    KeepsPQ a (forIn l init f) ex := by
  induction l generalizing init with
  | nil => exact h0
  | cons x l ih =>
    rw [List.forIn_cons]
    have h1 := hf x List.mem_cons_self init h0
    generalize f x init = m at h1 ⊢
    cases m with
    | yield y => exact ih h1 fun b hb => hf b (List.mem_cons_of_mem _ hb)
    | done y => exact h1

theorem kq_forIn_range {init : Stepping} {n : Nat} {f : Nat → Stepping → Id (ForInStep Stepping)}
    (h0 : KeepsPQ a init ex) (hf : ∀ x, ∀ y, KeepsPQ a y ex → KeepsPQStep a ex (f x y)) :
    KeepsPQ a (forIn [:n] init f) ex := by
  rw [Std.Legacy.Range.forIn_eq_forIn_range']
  exact kq_forIn h0 fun x _ y hy => hf x y hy

theorem kq_forIn_fst {α β : Type} {init : Stepping × β} {l : List α}
    {f : α → Stepping × β → Id (ForInStep (Stepping × β))} (h0 : KeepsPQ a init.1 ex)
    (hf : ∀ x ∈ l, ∀ y : Stepping × β, KeepsPQ a y.1 ex → KeepsPQStepM a ex (f x y)) :
    KeepsPQ a (Id.run (forIn l init f)).1 ex := by
  induction l generalizing init with
  | nil => exact h0
  | cons x l ih =>
    rw [List.forIn_cons]
    have h1 := hf x List.mem_cons_self init h0
    generalize f x init = m at h1 ⊢
    cases m with
    | yield y => exact ih h1 fun b hb => hf b (List.mem_cons_of_mem _ hb)
    | done y => exact h1

theorem kq_bind_fst {β : Type} {m : Id (Stepping × β)} {k : Stepping × β → Id Stepping}
    (hm : KeepsPQ a (Id.run m).1 ex) (hk : ∀ y : Stepping × β, KeepsPQ a y.1 ex → KeepsPQ a (k y) ex) :
    KeepsPQ a (m >>= k : Id Stepping) ex := hk _ hm

theorem kqStepM_yield {β : Type} {x : Stepping} {b : β} (h : KeepsPQ a x ex) :
    KeepsPQStepM a ex (Pure.pure (ForInStep.yield ⟨x, b⟩) : Id _) := h

theorem kqStepM_done {β : Type} {x : Stepping} {b : β} (h : KeepsPQ a x ex) :
    KeepsPQStepM a ex (Pure.pure (ForInStep.done ⟨x, b⟩) : Id _) := h

theorem kqStepM_yield_var {β : Type} {y : Stepping × β} (h : KeepsPQ a y.1 ex) :
    KeepsPQStepM a ex (Pure.pure (ForInStep.yield y) : Id _) := h

theorem kqStepM_done_var {β : Type} {y : Stepping × β} (h : KeepsPQ a y.1 ex) :
    KeepsPQStepM a ex (Pure.pure (ForInStep.done y) : Id _) := h

theorem kqStep_bind {m : Id Stepping} {k : Stepping → Id (ForInStep Stepping)}
    (hm : KeepsPQ a m ex) (hk : ∀ y, KeepsPQ a y ex → KeepsPQStep a ex (k y)) :
    KeepsPQStep a ex (m >>= k : Id (ForInStep Stepping)) := hk _ hm

theorem kqStep_yield {y : Stepping} (h : KeepsPQ a y ex) :
    KeepsPQStep a ex (Pure.pure (ForInStep.yield y) : Id _) := h

theorem kqStep_done {y : Stepping} (h : KeepsPQ a y ex) : KeepsPQStep a ex (Pure.pure (ForInStep.done y) : Id _) :=
  h

theorem kqStep_ite {x y : Id (ForInStep Stepping)} {c : Prop} [Decidable c] (hx : KeepsPQStep a ex x)
    (hy : KeepsPQStep a ex y) : KeepsPQStep a ex (if c then x else y) := by
  split
  · exact hx
  · exact hy

theorem optKq_forIn {α β : Type} {init : Option (Bool × Stepping) × β} {l : List α}
    {f : α → Option (Bool × Stepping) × β → Id (ForInStep (Option (Bool × Stepping) × β))}
    (h0 : OptKeepsPQ a ex init.1)
    (hf : ∀ x ∈ l, ∀ y : Option (Bool × Stepping) × β, OptKeepsPQ a ex y.1 → OptKeepsPQStep a ex (f x y)) :
    OptKeepsPQ a ex (Id.run (forIn l init f)).1 := by
  induction l generalizing init with
  | nil => exact h0
  | cons x l ih =>
    rw [List.forIn_cons]
    have h1 := hf x List.mem_cons_self init h0
    generalize f x init = m at h1 ⊢
    cases m with
    | yield y => exact ih h1 fun b hb => hf b (List.mem_cons_of_mem _ hb)
    | done y => exact h1

theorem kqP_bind_early {β : Type} {m : Id (Option (Bool × Stepping) × β)}
    {k : Option (Bool × Stepping) × β → Id (Bool × Stepping)} (hm : OptKeepsPQ a ex (Id.run m).1)
    (hk : ∀ y : Option (Bool × Stepping) × β, OptKeepsPQ a ex y.1 → KeepsPQP a ex (k y)) :
    KeepsPQP a ex (m >>= k : Id (Bool × Stepping)) := hk _ hm

theorem optKqStep_done {β : Type} {x : Stepping} {b : Bool} {c : β} (h : KeepsPQ a x ex) :
    OptKeepsPQStep a ex (Pure.pure (ForInStep.done (some (b, x), c)) : Id _) := by
  intro r hr
  cases hr
  exact h

theorem optKqStep_yield_none {β : Type} {c : β} :
    OptKeepsPQStep a ex (Pure.pure (ForInStep.yield (none, c)) : Id _) := by
  intro r hr
  cases hr

theorem optKqStep_yield_same {β : Type} {o : Option (Bool × Stepping)} {c : β}
    (h : OptKeepsPQ a ex o) : OptKeepsPQStep a ex (Pure.pure (ForInStep.yield (o, c)) : Id _) := h

theorem optKq_some {o : Option (Bool × Stepping)} {r : Bool × Stepping} (h : OptKeepsPQ a ex o)
    (hr : o = some r) : KeepsPQP a ex (Pure.pure r : Id (Bool × Stepping)) := h r hr

theorem optKq_none : OptKeepsPQ a ex none := by
  intro r hr
  cases hr

theorem kq_foldl {α : Type} {init : Stepping} {l : List α} {f : Stepping → α → Stepping}
    (h0 : KeepsPQ a init ex) (hf : ∀ y t, KeepsPQ a y ex → KeepsPQ a (f y t) ex) :
    KeepsPQ a (l.foldl f init) ex := by
  induction l generalizing init with
  | nil => exact h0
  | cons t l ih => exact ih (hf _ _ h0)

end

/-! ### The functions that keep the tasks and the rows -/

section
variable {a x : Stepping} {ex : List String}

theorem KeepsPQ.emit {f : Effect} (h : KeepsPQ a x ex) : KeepsPQ a (emit x f).2 ex := by
  rw [emit_eq]; exact KeepsPQ.upd h rfl rfl rfl

theorem KeepsPQ.spend {r : Report} (h : KeepsPQ a x ex) : KeepsPQ a (spend x r) ex :=
  KeepsPQ.upd h rfl rfl rfl

theorem KeepsPQ.owe {k : EffectKind} {o : Owe} (h : KeepsPQ a x ex) : KeepsPQ a (owe x k o) ex := by
  rw [owe_eq]; exact KeepsPQ.upd h rfl rfl rfl

theorem KeepsPQ.mootOwed {m : Owed → Bool} {by_ : Core.Withdrawal} (h : KeepsPQ a x ex) :
    KeepsPQ a (mootOwed x m by_) ex := by
  rw [mootOwed_eq]; exact KeepsPQ.upd h rfl rfl rfl

theorem KeepsPQ.closeOwed {m : Owed → Bool} {outcome : Core.Outcome} (h : KeepsPQ a x ex) :
    KeepsPQ a (closeOwed x m outcome) ex := by
  rw [closeOwed_eq]; exact KeepsPQ.upd h rfl rfl rfl

theorem KeepsPQ.tellEnded {n : Notice} (h : KeepsPQ a x ex) : KeepsPQ a (tellEnded x n) ex := by
  unfold Workflow.tellEnded
  split
  · exact KeepsPQ.emit h
  · exact h

theorem KeepsPQ.forgetRunningAgent {task : String} (h : KeepsPQ a x ex) :
    KeepsPQ a (forgetRunningAgent x task) ex := by
  obtain ⟨ra, hra⟩ := forgetRunningAgent_eq x task
  rw [hra]
  exact KeepsPQ.upd h rfl rfl rfl

theorem KeepsPQ.rememberRunningAgent {t : Task} {step : LineStep} {claim : String} (h : KeepsPQ a x ex) :
    KeepsPQ a (rememberRunningAgent x t step claim) ex := by
  obtain ⟨ra, hra⟩ := rememberRunningAgent_eq x t step claim
  rw [hra]
  exact KeepsPQ.upd h rfl rfl rfl

theorem KeepsPQ.rememberHeldRetroAgent {task : String} (h : KeepsPQ a x ex) :
    KeepsPQ a (rememberHeldRetroAgent x task) ex := by
  obtain ⟨ra, hra⟩ := rememberHeldRetroAgent_eq x task
  rw [hra]
  exact KeepsPQ.upd h rfl rfl rfl

theorem KeepsPQ.removeAgentWait {i : Nat} (h : KeepsPQ a x ex) : KeepsPQ a (removeAgentWait x i) ex :=
  KeepsPQ.upd h rfl rfl rfl

theorem rows_removeAgentWait {i : Nat} : (removeAgentWait x i).s.rows = x.s.rows := rfl

theorem rows_engineTell {e : Effect} : (_root_.ProgressLine.Workflow.engineTell x e).s.rows = x.s.rows := rfl

theorem tasks_engineTell {e : Effect} : (_root_.ProgressLine.Workflow.engineTell x e).s.tasks = x.s.tasks := rfl

theorem KeepsPQ.mootAgentWait {i : Nat} {by_ : Core.Withdrawal} (h : KeepsPQ a x ex) :
    KeepsPQ a (mootAgentWait x i by_) ex := by
  unfold Workflow.mootAgentWait
  exact KeepsPQ.removeAgentWait (KeepsPQ.emit h)

theorem KeepsPQ.setAgentWaitFailure {episode : Core.EffectID} {failed : FailedInput} (h : KeepsPQ a x ex) :
    KeepsPQ a (setAgentWaitFailure x episode failed) ex := by
  rcases setAgentWaitFailure_spec x episode failed with he | ⟨j, w, -, -, he⟩
  · rw [he]; exact h
  · rw [he]; exact KeepsPQ.upd h rfl rfl rfl

theorem KeepsPQ.markAgentWait {from_ : Nat} {id : String} {why : FailedInput} (h : KeepsPQ a x ex) :
    KeepsPQ a (markAgentWait x from_ id why) ex := by
  obtain ⟨ws, hws⟩ := markAgentWait_eq x from_ id why
  rw [hws]
  exact KeepsPQ.upd h rfl rfl rfl

theorem KeepsPQ.oweFailedFrom {«from» : Nat} {id : String} {why : FailedInput} (h : KeepsPQ a x ex) :
    KeepsPQ a { x with effects := oweFailedFrom x.effects «from» id why } ex :=
  KeepsPQ.upd h rfl rfl rfl

end

/-! ### The rows the record updates keep -/

section
variable {x : Stepping}

theorem rows_emit {f : Effect} : (emit x f).2.s.rows = x.s.rows := by rw [emit_eq]
theorem rows_owe {k : EffectKind} {o : Owe} : (owe x k o).s.rows = x.s.rows := by rw [owe_eq]
theorem rows_mootOwed {m : Owed → Bool} {by_ : Core.Withdrawal} : (mootOwed x m by_).s.rows = x.s.rows := by
  rw [mootOwed_eq]
theorem rows_closeOwed {m : Owed → Bool} {o : Core.Outcome} : (closeOwed x m o).s.rows = x.s.rows := by
  rw [closeOwed_eq]
theorem rows_forgetRunningAgent {task : String} : (forgetRunningAgent x task).s.rows = x.s.rows := by
  obtain ⟨ra, hra⟩ := forgetRunningAgent_eq x task; rw [hra]
theorem rows_rememberRunningAgent {t : Task} {step : LineStep} {claim : String} :
    (rememberRunningAgent x t step claim).s.rows = x.s.rows := by
  obtain ⟨ra, hra⟩ := rememberRunningAgent_eq x t step claim; rw [hra]
theorem rows_tellEnded {n : Notice} : (tellEnded x n).s.rows = x.s.rows := by
  unfold Workflow.tellEnded; split
  · exact rows_emit
  · rfl
theorem rows_mootAgentTask {task : String} {by_ : Core.Withdrawal} : (mootAgentTask x task by_).s.rows = x.s.rows := by
  obtain ⟨ws, L, m, hq⟩ := mootAgentTask_eq x task by_; rw [hq]

theorem rows_ite {c : Prop} [Decidable c] {y z : Stepping} :
    (if c then y else z).s.rows = if c then y.s.rows else z.s.rows := by
  split <;> rfl

theorem tasks_emit {f : Effect} : (emit x f).2.s.tasks = x.s.tasks := by rw [emit_eq]
theorem tasks_owe {k : EffectKind} {o : Owe} : (owe x k o).s.tasks = x.s.tasks := by rw [owe_eq]
theorem tasks_mootOwed {m : Owed → Bool} {by_ : Core.Withdrawal} : (mootOwed x m by_).s.tasks = x.s.tasks := by
  rw [mootOwed_eq]
theorem tasks_closeOwed {m : Owed → Bool} {o : Core.Outcome} : (closeOwed x m o).s.tasks = x.s.tasks := by
  rw [closeOwed_eq]
theorem tasks_forgetRunningAgent {task : String} : (forgetRunningAgent x task).s.tasks = x.s.tasks := by
  obtain ⟨ra, hra⟩ := forgetRunningAgent_eq x task; rw [hra]
theorem tasks_rememberRunningAgent {t : Task} {step : LineStep} {claim : String} :
    (rememberRunningAgent x t step claim).s.tasks = x.s.tasks := by
  obtain ⟨ra, hra⟩ := rememberRunningAgent_eq x t step claim; rw [hra]
theorem tasks_tellEnded {n : Notice} : (tellEnded x n).s.tasks = x.s.tasks := by
  unfold Workflow.tellEnded; split
  · exact tasks_emit
  · rfl
theorem tasks_mootAgentTask {task : String} {by_ : Core.Withdrawal} :
    (mootAgentTask x task by_).s.tasks = x.s.tasks := by
  obtain ⟨ws, L, m, hq⟩ := mootAgentTask_eq x task by_; rw [hq]
theorem tasks_ite {c : Prop} [Decidable c] {y z : Stepping} :
    (if c then y else z).s.tasks = if c then y.s.tasks else z.s.tasks := by
  split <;> rfl

end

/-- An equation between the fields of tasks of steppings the record updates reach. -/
macro "pq_eq" : tactic => `(tactic| first
  | rfl
  | (simp only [tasks_ite, tasks_emit, tasks_owe, tasks_mootOwed, tasks_closeOwed, tasks_forgetRunningAgent,
      tasks_rememberRunningAgent, tasks_tellEnded, tasks_mootAgentTask, tasks_engineTell, ite_self]; done))

theorem withoutDeferred_task (row : Row) : (withoutDeferred row).task = row.task := by
  unfold withoutDeferred; dsimp only [Id.run]; split <;> rfl
theorem withoutDeferred_place (row : Row) : (withoutDeferred row).place = row.place := by
  unfold withoutDeferred; dsimp only [Id.run]; split <;> rfl
theorem withoutDeferred_role (row : Row) : (withoutDeferred row).role = row.role := by
  unfold withoutDeferred; dsimp only [Id.run]; split <;> rfl
theorem withoutDeferred_completed (row : Row) : (withoutDeferred row).completed = row.completed := by
  unfold withoutDeferred; dsimp only [Id.run]; split <;> rfl

/-- An equation between a written row's key or completion and the row it was written from. -/
macro "pq_field" : tactic => `(tactic| first
  | rfl
  | (simp only [withoutDeferred_task, withoutDeferred_place, withoutDeferred_role, withoutDeferred_completed]; done))

/-! ### The walk's tactic -/

/-- The rows of a stepping the record updates reach from one the walk read a task of. -/
macro "pq_rows" : tactic => `(tactic| first
  | rfl
  | (simp only [rows_ite, rows_emit, rows_owe, rows_mootOwed, rows_closeOwed, rows_forgetRunningAgent,
      rows_rememberRunningAgent, rows_tellEnded, rows_mootAgentTask, rows_removeAgentWait,
      rows_engineTell, ite_self]; done))

/-- A task of the walk written with its wait ended, read in a stepping of the same rows: not `MergerDone` where the
walk reads it. -/
theorem nmd_putWait {a x y : Stepping} {ex : List String} {i : Nat} (h : KeepsPQ a x ex)
    (hp : a.s.pullRequest.state = "") (hid : (x.s.tasks.getD i default).id ∉ ex) (hr : y.s.rows = x.s.rows) :
    ¬ MergerDone y.s { x.s.tasks.getD i default with wait := "" } :=
  nmd_congr (h.nmd_getD i hp hid) hr rfl rfl rfl rfl

/-- A row the copy read of a stepping is read so of one of the same rows and tasks. -/
theorem rowHeld_congr {a x y : Stepping} {row : Row} (h : RowHeld a x row) (hr : y.s.rows = x.s.rows)
    (ht : y.s.tasks = x.s.tasks) : RowHeld a y row := by
  intro hp hrr hc
  rcases h hp hrr hc with h | h
  · left; rw [hr]; exact h
  · right; rw [ht]; exact h

/-- Closes a side goal of `KeepsPQ.put` (`¬ MergerDone` of the written task, its id not in the exception list) or of
`KeepsPQ.row` (no task the walk reads stands running at the merge whose row the write completes). Each alternative
closes its goal or fails as a tactic: no alternative holds a nested `by` block, whose failure the term elaborator
would log instead of passing to `first`. -/
macro "pq_side" : tactic => `(tactic| first
  | (refine nmd_state ?_; dsimp only; decide)
  | (refine nmd_state ?_; exact C5Reach.doneState_ne _ _)
  | (apply rowHeld_side
     case hrow =>
       first
         | assumption
         | (apply rowHeld_of_found; assumption)
         | (apply rowHeld_congr (by assumption) <;> first | pq_rows | pq_eq)
     all_goals first | pq_rows | pq_eq | pq_field | assumption)
  | (apply rowHeld_side (hrow := rowHeld_rowOf _ _ _ _ _)
     all_goals first | pq_rows | pq_eq | pq_field | assumption)
  | (refine Or.inr fun _ _ _ _ _ hst => absurd hst.1 ?_; dsimp only; decide)
  | (refine absurd (?_ : _ = Merger) ?_; assumption; dsimp only; decide)
  | (apply absurd_ne_self; assumption)
  | (apply absurd_mem_cons; assumption)
  | (rename_i hr _
     exfalso
     revert hr
     role_ne)
  | (apply enteredRow_absurd; assumption)
  | (intro hst; refine absurd hst.1 ?_; dsimp only; decide)
  | (apply nmd_putWait <;> first | assumption | pq_rows)
  | assumption)

set_option hygiene false in
open Lean Elab Tactic Meta in
/-- One step of `KeepsPQ` and its `do`-block forms by the head of the term the goal names (`kp_step`'s dispatch, which
this file cannot call: `ProgressHeads.lean` declares a tactic of that name too), with the lemma `KeepsPQ.f` for each
function `f` of the copy, a record update by `KeepsPQ.upd`, `KeepsPQ.put` or `KeepsPQ.row`; `TaskPN`, `ListPN` and
`EnterPN` goals as `kp_step` closes them, and `KeepsPN` of a stepping of the walk by its `pn`. -/
elab "kq_step" : tactic => withMainContext do
  let tgt := (← instantiateMVars (← getMainTarget)).consumeMData
  if tgt.isForall then
    evalTactic (← `(tactic| intros))
    return
  unless tgt.isApp do throwError "kq_step: no step for the goal {tgt}"
  let pred := tgt.getAppFn.constName?
  let env ← getEnv
  if pred == some ``Not || pred == some ``Or then
    evalTactic (← `(tactic| pq_side))
    return
  if pred == some ``_root_.ProgressLine.Workflow.KeepsPN then
    evalTactic (← `(tactic| first | assumption | (apply KeepsPQ.pn; assumption)))
    return
  if pred == some ``_root_.ProgressLine.Workflow.PassedNoMerge.ListPN then
    let L := tgt.appArg!.consumeMData
    if L.isAppOf ``Workflow.putTask then
      evalTactic (← `(tactic| refine listPN_put ?_ ?_))
    else
      evalTactic (← `(tactic| first | (refine listPN_of ?_; assumption) | dsimp only | refine listPN_of ?_))
    return
  if pred == some ``_root_.ProgressLine.Workflow.PassedNoMerge.TaskPN then
    let T := tgt.appArg!.consumeMData
    let hd := T.getAppFn.constName?
    if T.isLet then
      evalTactic (← `(tactic| dsimp only))
      return
    if hd == some ``ite || hd == some ``dite || (hd.map (isMatcherCore env)).getD false then
      evalTactic (← `(tactic| split))
      return
    if hd == some ``List.getD then
      evalTactic (← `(tactic| first | refine KeepsPN.task ?_ _ | refine ListPN.task ?_ _))
      return
    if hd == some ``Workflow.Task.mk then
      evalTactic (← `(tactic| first
        | (refine TaskPN.congr (KeepsPN.task ?_ _) rfl rfl)
        | (refine TaskPN.notPassed (KeepsPN.task ?_ _) rfl ?hst; case hst => (dsimp only; decide))
        | (refine TaskPN.doneState _ (KeepsPN.task ?_ _))
        | (refine TaskPN.doneStateOf (KeepsPN.task ?_ _) rfl rfl)
        | (refine TaskPN.congr (ListPN.task ?_ _) rfl rfl)
        | (refine TaskPN.notPassed (ListPN.task ?_ _) rfl ?hst; case hst => (dsimp only; decide))
        | (refine TaskPN.doneStateOf (ListPN.task ?_ _) rfl rfl)
        | (apply TaskPN.congr; case hT => assumption
           all_goals rfl)
        | (apply TaskPN.notPassed; case hT => assumption
           case hsh => rfl
           case hst => (dsimp only; decide))
        | fail "kq_step: no closer"))
      return
    if hd == some ``_root_.ProgressLine.Workflow.SettleAttest.Rejoined then
      evalTactic (← `(tactic| first
        | refine TaskPN.rejoined (KeepsPN.task ?_ _)
        | refine TaskPN.rejoined (ListPN.task ?_ _)))
      return
    throwError "kq_step: no closer for {T}"
  if pred == some ``_root_.ProgressLine.Workflow.EnterPN then
    let T := tgt.appArg!.consumeMData
    let hd := T.getAppFn.constName?
    if hd == some ``List.getD then
      evalTactic (← `(tactic| first
        | refine EnterPN.fresh ?_ ?_ _
        | (refine EnterPN.fresh_ref ?hN _; case hN => assumption)
        | fail "kq_step: no closer"))
      return
    if hd == some ``Workflow.Task.mk then
      evalTactic (← `(tactic| first
        | (refine EnterPN.congr (EnterPN.fresh ?_ ?_ _) rfl rfl)
        | (refine EnterPN.notPassed (EnterPN.fresh ?_ ?_ _) rfl ?hst; case hst => (dsimp only; decide))
        | (refine EnterPN.congr (EnterPN.fresh_ref ?hN _) rfl rfl; case hN => assumption)
        | (refine EnterPN.notPassed (EnterPN.fresh_ref ?hN _) rfl ?hst; case hN => assumption
           case hst => (dsimp only; decide))
        | fail "kq_step: no closer"))
      return
    throwError "kq_step: no closer for {T}"
  unless pred == some ``_root_.ProgressLine.Workflow.KeepsPQ || pred == some ``_root_.ProgressLine.Workflow.KeepsPQP ||
      pred == some ``_root_.ProgressLine.Workflow.KeepsPQStep || pred == some ``_root_.ProgressLine.Workflow.KeepsPQStepM ||
      pred == some ``_root_.ProgressLine.Workflow.OptKeepsPQ || pred == some ``_root_.ProgressLine.Workflow.OptKeepsPQStep do
    throwError "kq_step: no step for the goal {tgt}"
  -- the stepping is the second-to-last argument of `KeepsPQ a x ex`, the last of the others
  let x := if pred == some ``_root_.ProgressLine.Workflow.KeepsPQ then tgt.appFn!.appArg!.consumeMData else tgt.appArg!.consumeMData
  if x.isFVar then
    evalTactic (← `(tactic| first
      | assumption
      | (apply KeepsPQ.mono; assumption; intro _ hm; simp only [List.mem_cons, hm, or_true])))
    return
  if x.isLet then
    evalTactic (← `(tactic| dsimp only))
    return
  if pred == some ``_root_.ProgressLine.Workflow.OptKeepsPQ then
    evalTactic (← `(tactic| first | exact optKq_none | apply optKq_forIn))
    return
  if pred == some ``_root_.ProgressLine.Workflow.KeepsPQStepM then
    let hd := x.getAppFn.constName?
    let y := if hd == some ``Pure.pure then x.appArg! else x
    match y.getAppFn.constName? with
    | some ``ForInStep.done =>
      evalTactic (← `(tactic| first | (apply kqStepM_done_var; assumption) | apply kqStepM_done))
    | some ``ForInStep.yield =>
      evalTactic (← `(tactic| first | (apply kqStepM_yield_var; assumption) | apply kqStepM_yield))
    | _ => evalTactic (← `(tactic| split))
    return
  if pred == some ``_root_.ProgressLine.Workflow.OptKeepsPQStep then
    let y := x.appArg!
    match y.getAppFn.constName? with
    | some ``ForInStep.done => evalTactic (← `(tactic| apply optKqStep_done))
    | some ``ForInStep.yield =>
      evalTactic (← `(tactic| first | exact optKqStep_yield_none | apply optKqStep_yield_same))
    | _ => evalTactic (← `(tactic| split))
    return
  let n := match x with
    | .proj ``Prod 1 _ => some ``Prod.snd
    | _ => x.getAppFn.constName?
  let env ← getEnv
  let t ← (match n with
    | some ``ite =>
      if pred == some ``_root_.ProgressLine.Workflow.KeepsPQ then `(tactic| first | split | apply kq_ite)
      else if pred == some ``_root_.ProgressLine.Workflow.KeepsPQP then `(tactic| first | split | apply kqP_ite)
      else if pred == some ``_root_.ProgressLine.Workflow.KeepsPQStep then `(tactic| first | split | apply kqStep_ite)
      else `(tactic| split)
    | some ``dite => `(tactic| split)
    | some c =>
      if isMatcherCore env c then `(tactic| split)
      else if c == ``Bind.bind then
        if pred == some ``_root_.ProgressLine.Workflow.KeepsPQP then `(tactic| first | apply kqP_bind | apply kqP_bind_early)
        else if pred == some ``_root_.ProgressLine.Workflow.KeepsPQStep then `(tactic| apply kqStep_bind)
        else `(tactic| first | apply kq_bind | apply kq_bind_fst)
      else if c == ``ForIn.forIn then `(tactic| first | apply kq_forIn | apply kq_forIn_range)
      else if c == ``Prod.fst then
        if x.appArg!.isFVar then `(tactic| assumption)
        else if x.appArg!.isAppOf ``Prod.mk then `(tactic| dsimp only)
        else `(tactic| apply kq_forIn_fst)
      else if c == ``Id.run then
        if pred == some ``_root_.ProgressLine.Workflow.KeepsPQP then `(tactic| apply kqP_run) else `(tactic| apply kq_run)
      else if c == ``Pure.pure then
        if pred == some ``_root_.ProgressLine.Workflow.KeepsPQStep then
          match x.appArg!.getAppFn.constName? with
          | some ``ForInStep.yield => `(tactic| apply kqStep_yield)
          | _ => `(tactic| apply kqStep_done)
        else if pred == some ``_root_.ProgressLine.Workflow.KeepsPQP then
          if x.appArg!.isFVar then `(tactic| (apply optKq_some <;> assumption)) else `(tactic| apply kqP_pure)
        else `(tactic| apply kq_pure)
      else if c == ``Prod.mk then `(tactic| apply kqP_mk)
      else if c == ``Prod.snd then do
        let inner := match x with
          | .proj _ _ e => e
          | _ => x.appArg!
        match inner.getAppFn.constName? with
        | some ``Workflow.emit => `(tactic| refine KeepsPQ.emit ?_)
        | some c' =>
          let nm := Name.str `_root_.ProgressLine.Workflow.KeepsPQ c'.componentsRev.head!.toString
          unless env.contains nm do throwError "kq_step: no lemma {nm}"
          let lemma := mkIdent nm
          `(tactic| (show KeepsPQP _ _ _; apply $lemma))
        | none => throwError "kq_step: no step for {x}"
      else if c == ``Workflow.Stepping.mk then do
        -- The fields the update writes: a write of the rows (`putRow`) is a row write, a write of the tasks
        -- (`putTask`) a task write; trying the other lemmas first would unfold the written field's terms.
        let st := (x.getArg! 0).consumeMData
        let fields := getStructureFieldsFlattened env ``Workflow.State (includeSubobjectFields := false)
        let field (n : Name) : Option Expr :=
          if st.isAppOfArity ``Workflow.State.mk fields.size then
            (fields.findIdx? (· == n)).map fun i => (st.getArg! i).consumeMData
          else none
        let rowsPut := ((field `rows).map (·.isAppOf ``Workflow.putRow)).getD false
        let tasksPut := ((field `tasks).map (·.isAppOf ``Workflow.putTask)).getD false
        if rowsPut && !tasksPut then
          `(tactic| first
            | (refine KeepsPQ.row ?_ rfl rfl rfl ?hw; case hw => try (intros; pq_side))
            | fail "kq_step: no row write")
        else if tasksPut then
          `(tactic| first
            | (refine KeepsPQ.putSame ?_ rfl rfl rfl ?hid ?hat ?hst ?hl ?_; case hid => pq_eq
               case hat => pq_eq
               case hst => pq_eq
               case hl => pq_eq)
            | (refine KeepsPQ.put ?_ rfl rfl rfl ?_ ?hD; case hD => try (intros; pq_side))
            | fail "kq_step: no task write")
        else
          `(tactic| first
            | refine KeepsPQ.upd ?_ (by with_reducible rfl) (by with_reducible rfl) (by with_reducible rfl)
            | (refine KeepsPQ.putSame ?_ rfl rfl rfl ?hid ?hat ?hst ?hl ?_; case hid => pq_eq
               case hat => pq_eq
               case hst => pq_eq
               case hl => pq_eq)
            | (refine KeepsPQ.put ?_ rfl rfl rfl ?_ ?hD; case hD => try (intros; pq_side))
            | (refine KeepsPQ.row ?_ rfl rfl rfl ?hw; case hw => try (intros; pq_side))
            | refine KeepsPQ.upd ?_ rfl rfl rfl
            | fail "kq_step: no record update")
      else do
        let nm := Name.str `_root_.ProgressLine.Workflow.KeepsPQ c.componentsRev.head!.toString
        unless env.contains nm do throwError "kq_step: no lemma {nm}"
        let lemma := mkIdent nm
        `(tactic| apply $lemma)
    | none => throwError "kq_step: no step for {x}" : TacticM (TSyntax `tactic))
  evalTactic t

/-! ### The functions of the copy, through their bodies -/

section
variable {a x : Stepping} {ex : List String}

theorem KeepsPQ.mootAgentTask {task : String} {by_ : Core.Withdrawal} (h : KeepsPQ a x ex) :
    KeepsPQ a (mootAgentTask x task by_) ex := by
  ok_unfold [Workflow.mootAgentTask]
  repeat' kq_step

theorem KeepsPQ.tellInputHead {input source verdict head : String} (h : KeepsPQ a x ex) :
    KeepsPQ a (tellInputHead x input source verdict head) ex := by
  ok_unfold [Workflow.tellInputHead]
  repeat' kq_step

theorem KeepsPQ.queueAttestationRead {s' : State} {t : Task} (h : KeepsPQ a x ex) :
    KeepsPQ a (queueAttestationRead x s' t) ex := by
  ok_unfold [Workflow.queueAttestationRead]
  repeat' kq_step

theorem KeepsPQ.waitAttestation {ti : Nat} (h : KeepsPQ a x ex) : KeepsPQ a (waitAttestation x ti) ex := by
  ok_unfold [Workflow.waitAttestation]
  repeat' kq_step

theorem KeepsPQ.joinCarried (h : KeepsPQ a x ex) : KeepsPQ a (joinCarried x) ex := by
  ok_unfold [Workflow.joinCarried]
  repeat' kq_step

theorem KeepsPQ.endOverRuns {starting : Option StartPlace} (h : KeepsPQ a x ex) :
    KeepsPQ a (endOverRuns x starting) ex := by
  ok_unfold [Workflow.endOverRuns]
  repeat' kq_step

theorem KeepsPQ.tellPullRequestAtAnotherHead {t : Task} {c : String} {pr : PullRequest} (h : KeepsPQ a x ex) :
    KeepsPQ a (tellPullRequestAtAnotherHead x t c pr) ex := by
  ok_unfold [Workflow.tellPullRequestAtAnotherHead]
  repeat' kq_step

theorem KeepsPQ.tellStuckMergeState {t : Task} {row : Row} {r : Round} (h : KeepsPQ a x ex)
    (hrow : RowHeld a x row) :
    KeepsPQ a (tellStuckMergeState x t row r) ex := by
  ok_unfold [Workflow.tellStuckMergeState]
  repeat' kq_step

theorem KeepsPQ.openRound {ti : Nat} {w : StepRecord} (h : KeepsPQ a x ex) : KeepsPQ a (openRound x ti w) ex := by
  ok_unfold [Workflow.openRound]
  repeat' kq_step

theorem KeepsPQ.stuckRound {t : Task} {row : Row} {before r : Round} (h : KeepsPQ a x ex) (hrow : RowHeld a x row) :
    KeepsPQ a (stuckRound x t row before r) ex := by
  ok_unfold [Workflow.stuckRound]
  repeat' kq_step

theorem KeepsPQ.tellLateReview {ti : Nat} {entry : Int64} {c : Handoff} {row : Row} (h : KeepsPQ a x ex) :
    KeepsPQ a (tellLateReview x ti entry c row) ex := by
  ok_unfold [Workflow.tellLateReview]
  repeat' kq_step

theorem KeepsPQ.mergerCompleted {r : Report} {entry : Run} (h : KeepsPQ a x ex) :
    KeepsPQ a (mergerCompleted x r entry) ex := by
  ok_unfold [Workflow.mergerCompleted]
  repeat' kq_step

theorem KeepsPQ.endMergeRun {r : OpenRun} (h : KeepsPQ a x ex) : KeepsPQ a (endMergeRun x r) ex := by
  ok_unfold [Workflow.endMergeRun]
  repeat' kq_step

end

/-! ### The lines `a` holds: the merges are the merger's -/

section
variable {a x : Stepping} {ex : List String}

/-- A task of a stepping the walk reaches has the line of a task of `a`. -/
theorem KeepsPQ.line_of (h : KeepsPQ a x ex) {u : Task} (hu : u ∈ x.s.tasks) : ∃ v ∈ a.s.tasks, v.line = u.line := by
  have hs : shape u ∈ x.s.tasks.map shape := List.mem_map_of_mem hu
  rw [h.pn.shapes] at hs
  obtain ⟨v, hv, he⟩ := List.mem_map.1 hs
  exact ⟨v, hv, by simp only [shape, Prod.mk.injEq] at he; exact he.2.2.1⟩

/-- A task of a stepping the walk reaches, or the default task, holds the line facts `MergeRoles` reads. -/
theorem KeepsPQ.lineFacts (h : KeepsPQ a x ex) (i : Nat) :
    (∀ st ∈ (x.s.tasks.getD i default).line, st.phase = Merging → st.role = Merger ∧ st.attests = false) ∧
      ((x.s.tasks.getD i default).line.getD 0 default).phase ≠ Merging ∧
      (x.s.tasks.getD i default).line.length < 2 ^ 62 := by
  rcases Heads.getD_mem_or (l := x.s.tasks) i with hm | hm
  · obtain ⟨v, hv, hl⟩ := h.line_of hm
    obtain ⟨h1, h2, h3⟩ := h.roles v hv
    rw [← hl]
    exact ⟨h1, h2, h3⟩
  · rw [hm]
    exact ⟨fun _ h => absurd h List.not_mem_nil, by decide, by decide⟩

/-- The step at the first attesting place of a line `MergeRoles` reads is not a merge. -/
theorem phase_firstAttesting {u : Task}
    (h : (∀ st ∈ u.line, st.phase = Merging → st.role = Merger ∧ st.attests = false) ∧
      (u.line.getD 0 default).phase ≠ Merging ∧ u.line.length < 2 ^ 62) :
    (stepAt u (firstAttesting u)).1.phase ≠ Merging := by
  obtain ⟨h1, h2, hN⟩ := h
  rcases Heads.firstAttesting_spec u with hf | ⟨j, hj, hatt, hf⟩
  · rw [hf]
    by_cases h0 : 0 < u.line.length
    · rw [(by decide : (1 : Int64) = Int64.ofNat (0 + 1)), Rows.stepAt_place u h0 hN]
      exact h2
    · have hnil : u.line = [] := List.eq_nil_of_length_eq_zero (by omega)
      unfold stepAt
      simp [hnil]
      exact (by decide : ¬ (default : LineStep).phase = Merging)
  · rw [hf, Rows.stepAt_place u hj hN]
    intro hm
    have hmem : u.line.getD j default ∈ u.line := by
      rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hj, Option.getD_some]
      exact List.getElem_mem hj
    have := (h1 _ hmem hm).2
    rw [hatt] at this
    exact absurd this (by decide)

end

/-! ### The tasks the copy writes not running at a merge -/

section
variable {a x : Stepping} {ex : List String}

theorem KeepsPQ.holdRetro {ti : Nat} {t : Task} {hold : RetroHold} {n : Notice} (h : KeepsPQ a x ex)
    (ht : TaskPN a.s ti t) : KeepsPQ a (holdRetro x ti t hold n) ex := by
  ok_unfold [Workflow.holdRetro]
  repeat' kq_step

theorem KeepsPQ.awaitChildren {ti : Nat} {t : Task} {mb : Bool} {c : Handoff} {n : Notice} (h : KeepsPQ a x ex)
    (ht : TaskPN a.s ti t) : KeepsPQ a (awaitChildren x ti t mb c n) ex := by
  ok_unfold [Workflow.awaitChildren]
  repeat' kq_step

/-- One pass of the settle's finish makes only a passed task done (`SettleAttest.finishPass_tasks`): it keeps the rows
and makes no task run. -/
theorem KeepsPQ.finishPass (h : KeepsPQ a x ex) : KeepsPQ a (finishPass x) ex := by
  have hT : KeepsPQ a (SettleAttest.roundTells x) ex := by
    unfold SettleAttest.roundTells
    refine kq_foldl h fun y t hy => ?_
    split
    · exact hy
    · exact kq_foldl hy fun z e hz => by
        split
        · exact KeepsPQ.tellInputHead hz
        · exact hz
  have hR : KeepsPQ a (SettleAttest.roundReads x.s (SettleAttest.roundTells x)) ex := by
    unfold SettleAttest.roundReads
    refine kq_foldl hT fun y t hy => ?_
    split
    · exact hy
    · exact KeepsPQ.queueAttestationRead hy
  obtain ⟨ht, hr⟩ := SettleAttest.finishPass_tasks x
  have hpr : (Workflow.finishPass x).s.pullRequest = a.s.pullRequest := by
    rw [SettleAttest.finishPass_eq]; exact hR.pr
  refine ⟨KeepsPN.finishPass h.pn, h.roles, hpr, hr ▸ h.sorted, fun hp u hu hid => ?_⟩
  rw [ht] at hu
  obtain ⟨v, hv, rfl⟩ := List.mem_map.1 hu
  unfold SettleAttest.finished at hid ⊢
  split
  · exact nmd_state (by dsimp only; decide)
  · rename_i hc
    simp only [hc, ↓reduceIte] at hid
    exact nmd_congr (h.done hp v hv hid) hr rfl rfl rfl rfl

theorem KeepsPQ.finishRounds : ∀ {n : Nat} {x : Stepping}, KeepsPQ a x ex →
    KeepsPQ a (Workflow.finishRounds n x) ex
  | 0, _, h => h
  | n + 1, x, h => by
    unfold Workflow.finishRounds
    have h1 := KeepsPQ.finishPass h
    dsimp only
    split
    · exact h1
    · exact KeepsPQ.finishRounds h1

theorem KeepsPQ.finishAttested (h : KeepsPQ a x ex) : KeepsPQ a (Workflow.finishAttested x) ex :=
  KeepsPQ.finishRounds h

/-- The merge's gate: the finish, then the read of its task where that task is not on main
(`SettleAttest.mergeAttested_reads`). -/
theorem KeepsPQ.mergeAttested {ti : Nat} (h : KeepsPQ a x ex) : KeepsPQP a ex (mergeAttested x ti) := by
  show KeepsPQ a (Workflow.mergeAttested x ti).2 ex
  rw [SettleAttest.mergeAttested_reads]
  dsimp only
  split
  · exact KeepsPQ.finishAttested h
  · exact KeepsPQ.queueAttestationRead (KeepsPQ.finishAttested h)

/-- `passAttested`'s second part, through its closed form (`SettleFrame.passGate_eq`). -/
theorem KeepsPQ.passGate {j : Nat} {ls : Bool} {t : Task} {ch : Bool} (h : KeepsPQ a x ex)
    (ht : TaskPN a.s j t) (hD : a.s.pullRequest.state = "" → t.id ∉ ex → ¬ MergerDone x.s t) :
    KeepsPQ a (SettleFrame.passGate x j ls t ch).2 ex := by
  have hP : KeepsPQ a { x with s.tasks := putTask x.s.tasks j t } ex := KeepsPQ.put h rfl rfl rfl ht hD
  have hM : KeepsPQ a (Workflow.mergeAttested { x with s.tasks := putTask x.s.tasks j t } j).2 ex :=
    KeepsPQ.mergeAttested hP
  rw [SettleFrame.passGate_eq]
  generalize Workflow.mergeAttested { x with s.tasks := putTask x.s.tasks j t } j = R at hM ⊢
  split
  · split
    · exact KeepsPQ.waitAttestation hM
    · split
      · exact KeepsPQ.putSame hM rfl rfl rfl rfl rfl rfl rfl (TaskPN.congr (hM.pn.task j) rfl rfl)
      · exact hM
  · split
    · exact KeepsPQ.put h rfl rfl rfl (TaskPN.congr ht rfl rfl)
        (fun hp hid => nmd_congr (hD hp hid) rfl rfl rfl rfl rfl)
    · exact h

theorem KeepsPQ.passAttested {ti : Nat} (h : KeepsPQ a x ex) : KeepsPQP a ex (passAttested x ti) := by
  show KeepsPQ a (Workflow.passAttested x ti).2 ex
  rw [SettleFrame.passAttested_eq, SettleFrame.recordThen_eq]
  have hsh := passRecorded_shape x ti
  simp only [shape, Prod.mk.injEq] at hsh
  refine KeepsPQ.passGate h
    (TaskPN.congr (h.pn.task ti) (passRecorded_shape x ti) (SettleFrame.passRecorded_state x ti)) ?_
  intro hp hid
  rw [hsh.1] at hid
  exact nmd_congr (h.nmd_getD ti hp hid) rfl hsh.1 (SettleAttest.passRecorded_at x ti)
    (SettleFrame.passRecorded_state x ti) hsh.2.2.1

end

/-! ### The entry of a task the walk moved (`enter`): its row written afresh -/

theorem stands_bind {α : Type} (x : Id α) (f : α → Id (Row × Bool))
    (h : ∀ a, (f a).run.2 = true) : (x >>= f).run.2 = true := h x.run

/-- An entry's row stands where a row of its key stands (`enteredRow`: every answer is `kept` or `kept || _`). -/
theorem enteredRow_stands_of_found {s : State} {t : Task} {step : LineStep}
    (h : (rowOf s.rows t.id t.«at» step.role).2 = true) : (enteredRow s t step).2 = true := by
  unfold enteredRow
  rcases hr : rowOf s.rows t.id t.«at» step.role with ⟨found, kept⟩
  rw [hr] at h
  dsimp only at h
  subst h
  simp only [↓reduceIte, Id.run_pure]
  split
  · rfl
  · split
    · simp
    · apply stands_bind
      intro a
      split <;> split <;> simp

/-- `rowsIf` as `enter` and `enterReady` read once unfolded. -/
theorem rowsIf_ite (X : Stepping) (t : Task) (step : LineStep) :
    (if (enteredRow X.s t step).2 = true then { X with s.rows := putRow X.s.rows (enteredRow X.s t step).1 } else X) =
      Rows.EnterExact.rowsIf X t step := rfl

theorem rowsIf_tasks (X : Stepping) (t : Task) (step : LineStep) :
    (Rows.EnterExact.rowsIf X t step).s.tasks = X.s.tasks := by
  unfold Rows.EnterExact.rowsIf; split <;> rfl

section
variable {a x : Stepping} {ex : List String}

/-- The task of an id in a stepping the walk reaches is the one `taskIndex` finds. -/
theorem KeepsPQ.taskOfId (h : KeepsPQ a x ex) {e : String} {u : Task} (hu : u ∈ x.s.tasks) (hid : u.id = e) :
    u = x.s.tasks.getD (taskIndex x.s.tasks e).1 default := by
  have hm : e ∈ x.s.tasks.map (·.id) := hid ▸ List.mem_map_of_mem hu
  obtain ⟨-, hlt, hget⟩ := _root_.ProgressLine.Workflow.taskIndex_found hm
  have hmem : x.s.tasks.getD (taskIndex x.s.tasks e).1 default ∈ x.s.tasks := by
    rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hlt, Option.getD_some]
    exact List.getElem_mem hlt
  exact C5Frames.eq_of_ids_nodup h.pn.nodup hu hmem (by rw [hget, hid])

/-- **The row an entry writes** (`rowsIf`, `enteredRow`): the step's row at the entered task's place, afresh, or none
where none stands; either way the merger's row at a merge step has no completion, so the entered task, every task of
id `e`, is not `MergerDone`, and the walk has it back. -/
theorem KeepsPQ.rowsIf {e : String} {T : Task} {step : LineStep} (h : KeepsPQ a x (e :: ex))
    (hT : ∀ u ∈ x.s.tasks, u.id = e → u = T) (hs : step = (stepAt T T.«at»).1) :
    KeepsPQ a (Rows.EnterExact.rowsIf x T step) ex := by
  have hW : KeepsPQ a (Rows.EnterExact.rowsIf x T step) (e :: ex) := by
    unfold Rows.EnterExact.rowsIf
    split
    · exact KeepsPQ.row h rfl rfl rfl fun _ _ hc => absurd (enteredRow_completed _ _ _) hc
    · exact h
  refine KeepsPQ.unX hW fun _ u hu hue => ?_
  rw [rowsIf_tasks] at hu
  have hTm : T ∈ x.s.tasks := hT u hu hue ▸ hu
  rw [hT u hu hue]
  rintro ⟨-, hph, hc⟩
  obtain ⟨v, hv, hvl⟩ := h.line_of hTm
  obtain ⟨h1, -, hN⟩ := h.roles v hv
  have hok : (stepAt T T.«at»).2 = true := by
    unfold phaseAt stepAt at hph
    unfold stepAt
    split
    · rename_i hc; rw [ite_eq_left hc] at hph; exact absurd hph (by decide)
    · rfl
  have hmem : (stepAt T T.«at»).1 ∈ v.line := by
    rw [hvl]; exact Heads.stepAt_mem (hvl ▸ hN) hok
  have hrole : step.role = Merger := by
    rw [hs]; exact (h1 _ hmem (by unfold phaseAt at hph; exact hph)).1
  change (rowAt (Rows.EnterExact.rowsIf x T step).s.rows T.id T.«at» Merger).completed ≠ 0 at hc
  rw [← hrole] at hc
  unfold Rows.EnterExact.rowsIf at hc
  split at hc
  · have hk := enteredRow_key x.s T step
    unfold keyOf at hk
    simp only [Prod.mk.injEq] at hk
    obtain ⟨k1, k2, k3⟩ := hk
    dsimp only at hc
    rw [← k1, ← k2, ← k3, Heads.rowAt_putRow_self h.sorted] at hc
    exact hc (enteredRow_completed _ _ _)
  · rename_i hst
    refine hc (rowAt_completed_of_not_found ?_)
    cases hf : (rowOf x.s.rows T.id T.«at» step.role).2
    · rfl
    · exact absurd (enteredRow_stands_of_found hf) hst

theorem KeepsPQ.takeMerge {t : Task} {step : LineStep} {claim : String} {n : Notice} (h : KeepsPQ a x ex)
    (ht : EnterPN a t) : KeepsPQ a (takeMerge x t step claim n) ex := by
  have hti : TaskPN a.s (taskIndex x.s.tasks t.id).1 t := by rw [h.pn.index]; exact ht
  ok_unfold [Workflow.takeMerge]
  repeat' kq_step
  all_goals exact TaskPN.notPassed hti rfl (by dsimp only; decide)

/-- A task of the id written at the index of that id is the written one, where the ids stay distinct. -/
theorem putTask_id_eq {L : List Task} {u v : Task} {e : String}
    (hN : ((putTask L (taskIndex L e).1 u).map (·.id)).Nodup) (hu : u.id = e)
    (hv : v ∈ putTask L (taskIndex L e).1 u) (hve : v.id = e) : v = u := by
  rcases mem_putTask hv with rfl | hvL
  · rfl
  · have hm : e ∈ L.map (·.id) := hve ▸ List.mem_map_of_mem hvL
    obtain ⟨-, hlt, -⟩ := _root_.ProgressLine.Workflow.taskIndex_found hm
    have huL : u ∈ putTask L (taskIndex L e).1 u := by
      unfold putTask
      exact List.mem_iff_getElem.2 ⟨(taskIndex L e).1, by simpa using hlt, by simp⟩
    exact C5Frames.eq_of_ids_nodup hN hv huL (hve.trans hu.symm)

theorem rows_waitAgent {x : Stepping} {t : Task} {step : LineStep} {start : Owe} {since : Core.Time} :
    (Workflow.waitAgent x t step start since).s.rows = x.s.rows := by
  unfold Workflow.waitAgent
  simp only [Id.run_bind, Id.run_pure, Rows.id_pure, Rows.id_run, rows_emit, rows_mootAgentTask]

/-- `waitAgent` writes the task it enters with its wait, as the walk read it where its id is not excepted. -/
theorem KeepsPQ.waitAgent {t : Task} {step : LineStep} {start : Owe} {since : Core.Time} (h : KeepsPQ a x ex)
    (ht : EnterPN a t) (hD : a.s.pullRequest.state = "" → t.id ∉ ex → ¬ MergerDone x.s t) :
    KeepsPQ a (Workflow.waitAgent x t step start since) ex := by
  have hW : KeepsPQ a (Workflow.waitAgent x t step start since) (t.id :: ex) := by
    have h' : KeepsPQ a x (t.id :: ex) := h.mono fun _ he => List.mem_cons_of_mem _ he
    ok_unfold [Workflow.waitAgent]
    repeat' kq_step
    all_goals (rw [(KeepsPN.emit (KeepsPN.mootAgentTask h.pn)).index]; exact TaskPN.congr ht rfl rfl)
  refine KeepsPQ.unXOut hW fun hp hne u hu hue => ?_
  have hN := hW.pn.nodup
  rw [Rows.waitAgent_tasks] at hu hN
  rw [putTask_id_eq hN rfl hu hue]
  exact nmd_congr (hD hp hne) rows_waitAgent rfl rfl rfl rfl

theorem KeepsPQ.enterReady {t : Task} {step : LineStep} {claim reason : String} {mb fromAgent : Bool}
    {c : Handoff} {n : Notice} {failed : FailedInput} (h : KeepsPQ a x ex) (ht : EnterPN a t) :
    KeepsPQ a (enterReady x t step claim mb c reason n fromAgent failed) ex := by
  ok_unfold [Workflow.enterReady]
  dsimp only
  repeat' kq_step
  all_goals exact ht

/-- `enterReady` of a task the walk moved, from a stepping whose every task of the moved id is the entered one: its
row written afresh (`KeepsPQ.rowsIf`), the walk has the id back. -/
theorem KeepsPQ.enterReadyEntered {e : String} {T : Task} {step : LineStep} {claim reason : String} {mb : Bool}
    {c : Handoff} {n : Notice} {failed : FailedInput} (h : KeepsPQ a x (e :: ex))
    (hT : ∀ u ∈ x.s.tasks, u.id = e → u = T) (hs : step = (stepAt T T.«at»).1) (ht : EnterPN a T) :
    KeepsPQ a (Workflow.enterReady x T step claim mb c reason n false failed) ex := by
  have h2 := KeepsPQ.rowsIf (KeepsPQ.mootAgentTask (task := T.id) (by_ := Core.EntrySuperseded) h)
    (by rw [tasks_mootAgentTask]; exact hT) hs
  ok_unfold [Workflow.enterReady]
  dsimp only
  simp only [Bool.not_false, ↓reduceIte, rowsIf_ite]
  generalize Rows.EnterExact.rowsIf (Workflow.mootAgentTask x T.id Core.EntrySuperseded) T step = Y at h2 ⊢
  repeat' kq_step
  all_goals exact ht

/-- `holdsStart` of a task whose id the walk excepts: its write of the task keeps the exception. -/
theorem KeepsPQ.holdsStartX {t : Task} {mb : Bool} {c : Handoff} {n : Notice} (h : KeepsPQ a x (t.id :: ex))
    (ht : EnterPN a t) : KeepsPQP a (t.id :: ex) (Workflow.holdsStart x t mb c n) := by
  have hti : TaskPN a.s (taskIndex x.s.tasks t.id).1 t := by rw [h.pn.index]; exact ht
  ok_unfold [Workflow.holdsStart]
  repeat' kq_step
  all_goals first
    | exact hti
    | exact TaskPN.congr hti rfl rfl

/-- `holdsStart` of a task the walk reads as not `MergerDone`: a hold writes it in a state that does not run, and the
clear of its retro notices writes it with its id, place, state and line. -/
theorem KeepsPQ.holdsStart {t : Task} {mb : Bool} {c : Handoff} {n : Notice} (h : KeepsPQ a x ex)
    (ht : EnterPN a t) (hD : a.s.pullRequest.state = "" → t.id ∉ ex → ¬ MergerDone x.s t) :
    KeepsPQP a ex (Workflow.holdsStart x t mb c n) := by
  have hti : TaskPN a.s (taskIndex x.s.tasks t.id).1 t := by rw [h.pn.index]; exact ht
  ok_unfold [Workflow.holdsStart]
  repeat' kq_step
  all_goals first
    | exact hti
    | exact TaskPN.congr hti rfl rfl
    | exact KeepsPQ.put h rfl rfl rfl (TaskPN.congr hti rfl rfl) fun hp hid => hD hp hid

/-- What `holdsStart` answers: a hold of the task, by `holdRetro` or `awaitChildren`, or none, with the task's retro
notices cleared or not. -/
theorem holdsStart_cases (x : Stepping) (t : Task) (mb : Bool) (c : Handoff) (n : Notice) :
    ((holdsStart x t mb c n).1 = true ∧
      ((∃ hold, (holdsStart x t mb c n).2 = holdRetro x (taskIndex x.s.tasks t.id).1 t hold n) ∨
        (holdsStart x t mb c n).2 = awaitChildren x (taskIndex x.s.tasks t.id).1 t mb c n)) ∨
    (holdsStart x t mb c n).1 = false := by
  unfold holdsStart
  simp only [Id.run_bind, Id.run_pure, Rows.id_pure, Rows.id_run]
  split
  · exact Or.inl ⟨rfl, Or.inl ⟨_, rfl⟩⟩
  · split
    · exact Or.inl ⟨rfl, Or.inr rfl⟩
    · split <;> exact Or.inr rfl

/-- `holdRetro` and `awaitChildren` write the task they hold, of its id, in a state that does not run. -/
theorem holdRetro_held (x : Stepping) (ti : Nat) (t : Task) (hold : RetroHold) (n : Notice) :
    ∃ u : Task, u.id = t.id ∧ u.state ≠ TaskRunning ∧ (holdRetro x ti t hold n).s.tasks = putTask x.s.tasks ti u := by
  unfold holdRetro
  simp only [Id.run_bind, Id.run_pure, Rows.id_pure, Rows.id_run]
  split
  · exact ⟨{ t with state := TaskHeldForChildren, retroHeldTold := sortStrings (t.retroHeldTold ++ [hold.code]) },
      rfl, by show TaskHeldForChildren ≠ TaskRunning; decide, by tasks_kept⟩
  · exact ⟨{ t with state := TaskHeldForChildren }, rfl, by show TaskHeldForChildren ≠ TaskRunning; decide,
      by tasks_kept⟩

theorem awaitChildren_held (x : Stepping) (ti : Nat) (t : Task) (mb : Bool) (c : Handoff) (n : Notice) :
    ∃ u : Task, u.id = t.id ∧ u.state ≠ TaskRunning ∧
      (awaitChildren x ti t mb c n).s.tasks = putTask x.s.tasks ti u := by
  refine ⟨{ t with state := TaskAwaitingChildren }, rfl, by show TaskAwaitingChildren ≠ TaskRunning; decide, ?_⟩
  unfold awaitChildren
  simp only [Id.run_bind, Id.run_pure, Rows.id_pure, Rows.id_run]
  tasks_kept

/-- **The entry of a task the walk moved** (`enter`): a hold writes it in a state that does not run, an acceptance
steps no merge, and the other entries write its row afresh (`KeepsPQ.rowsIf`): the walk has its id back. -/
theorem KeepsPQ.enter {t : Task} {mb : Bool} {c : Handoff} {r : String} {n : Notice} (h : KeepsPQ a x (t.id :: ex))
    (ht : EnterPN a t) : KeepsPQ a (Workflow.enter x t mb c r n) ex := by
  have h0 : KeepsPQ a (Workflow.forgetRunningAgent x t.id) (t.id :: ex) := h.forgetRunningAgent
  have hH : KeepsPQ a (Workflow.holdsStart (Workflow.forgetRunningAgent x t.id) t mb c n).2 (t.id :: ex) :=
    KeepsPQ.holdsStartX h0 ht
  ok_unfold [Workflow.enter]
  dsimp only
  rcases holdsStart_cases (Workflow.forgetRunningAgent x t.id) t mb c n with ⟨h1, hh⟩ | h1
  · simp only [h1, ↓reduceIte]
    refine KeepsPQ.rememberHeldRetroAgent (KeepsPQ.unX hH fun _ v hv hve => ?_)
    obtain ⟨u, hu, hst, hts⟩ : ∃ u : Task, u.id = t.id ∧ u.state ≠ TaskRunning ∧
        (Workflow.holdsStart (Workflow.forgetRunningAgent x t.id) t mb c n).2.s.tasks =
          putTask (Workflow.forgetRunningAgent x t.id).s.tasks
            (taskIndex (Workflow.forgetRunningAgent x t.id).s.tasks t.id).1 u := by
      rcases hh with ⟨hold, he⟩ | he
      · rw [he]; exact holdRetro_held _ _ _ _ _
      · rw [he]; exact awaitChildren_held _ _ _ _ _ _
    have hN := hH.pn.nodup
    rw [hts] at hv hN
    rw [putTask_id_eq hN hu hv hve]
    exact nmd_state hst
  · simp only [h1, Bool.false_eq_true, ↓reduceIte]
    generalize (Workflow.holdsStart (Workflow.forgetRunningAgent x t.id) t mb c n).2 = Y at hH ⊢
    have hTall : ∀ u ∈ Y.s.tasks, u.id = t.id → u = Y.s.tasks.getD (taskIndex Y.s.tasks t.id).1 default :=
      fun u hu hue => hH.taskOfId hu hue
    have hE : EnterPN a (Y.s.tasks.getD (taskIndex Y.s.tasks t.id).1 default) := EnterPN.fresh hH.pn hH.pn t.id
    generalize hTd : Y.s.tasks.getD (taskIndex Y.s.tasks t.id).1 default = T at hTall hE ⊢
    generalize hsd : (stepAt T T.«at»).1 = step
    simp only [rowsIf_ite]
    split
    · rename_i hacc
      refine KeepsPQ.tellEnded (KeepsPQ.upd (KeepsPQ.unX hH fun _ u hu hue => ?_) rfl rfl rfl)
      rw [hTall u hu hue]
      refine nmd_phase fun hm => ?_
      unfold phaseAt at hm
      rw [hsd] at hm
      rw [hm] at hacc
      exact absurd hacc (by decide)
    · split
      · have h2 := KeepsPQ.rowsIf hH hTall hsd.symm
        refine KeepsPQ.tellEnded (KeepsPQ.waitAgent (KeepsPQ.mootOwed h2) hE fun hp hid => ?_)
        have hm := h2.nmd_getD (taskIndex Y.s.tasks t.id).1 hp (by rw [rowsIf_tasks, hTd]; exact hid)
        rw [rowsIf_tasks, hTd] at hm
        exact nmd_congr hm rows_mootOwed rfl rfl rfl rfl
      · exact KeepsPQ.enterReadyEntered hH hTall hsd.symm hE

/-! ### The moves: each writes its task where it moves, then enters it (`KeepsPQ.enter`) -/

theorem KeepsPQ.moveOn {ti : Nat} {c : Handoff} {n : Notice} {w : StepRecord} (h : KeepsPQ a x ex) :
    KeepsPQ a (Workflow.moveOn x ti c n w) ex := by
  have hp : KeepsPN a (Workflow.passAttested x ti).2 := KeepsPN.passAttested h.pn
  ok_unfold [Workflow.moveOn]
  repeat' kq_step
  all_goals
    rename_i hc
    by_cases hti : ti < (Workflow.passAttested x ti).2.s.tasks.length
    · exact EnterPN.congr (KeepsPN.fresh_at hp hti) rfl rfl
    · exfalso
      rw [getD_default_of_le (by omega)] at hc
      exact hc (by decide)

theorem KeepsPQ.releaseHeldRetro (h : KeepsPQ a x ex) : KeepsPQ a (Workflow.releaseHeldRetro x) ex := by
  ok_unfold [Workflow.releaseHeldRetro]
  repeat' kq_step
  all_goals
    rename_i ti y hy hc _ _
    by_cases hti : ti < y.s.tasks.length
    · exact EnterPN.notPassed (KeepsPN.fresh_at hy.pn hti) rfl (by dsimp only; decide)
    · exfalso
      rw [getD_default_of_le (by omega)] at hc
      exact hc (by decide)

/-- The return of a task to its last implementing place (`returnMoved`, `ProofsReturn.lean`): written there running,
then entered. -/
theorem KeepsPQ.returnMoved {id : String} {why : FailedInput} (h : KeepsPQ a x ex) :
    KeepsPQ a (_root_.ProgressLine.Workflow.returnMoved x id why) ex := by
  unfold _root_.ProgressLine.Workflow.returnMoved
  dsimp only
  have hs : (returnedInput x.s id).state ≠ TaskPassed := by simp only [returnedInput]; decide
  have hput : KeepsPQ a { x with s.tasks := putTask x.s.tasks (taskIndex x.s.tasks id).1 (returnedInput x.s id) }
      ((returnedInput x.s id).id :: ex) :=
    KeepsPQ.putX h rfl rfl rfl (TaskPN.notPassed (h.pn.task _) rfl hs)
  exact KeepsPQ.markAgentWait (KeepsPQ.oweFailedFrom
    (KeepsPQ.enter hput (EnterPN.notPassed (KeepsPN.fresh_id h.pn id) rfl hs)))

theorem KeepsPQ.returnInputStep {t : Task} {row : Row} {carried : Handoff} {id : String} (h : KeepsPQ a x ex) :
    KeepsPQ a (_root_.ProgressLine.Workflow.returnInputStep x t row carried id) ex := by
  unfold _root_.ProgressLine.Workflow.returnInputStep
  dsimp only
  split
  · exact h
  · have hs : (returnedInput x.s id).state ≠ TaskPassed := by simp only [returnedInput]; decide
    have hput : KeepsPQ a { x with s.tasks := putTask x.s.tasks (taskIndex x.s.tasks id).1 (returnedInput x.s id) }
        ((returnedInput x.s id).id :: ex) :=
      KeepsPQ.putX h rfl rfl rfl (TaskPN.notPassed (h.pn.task _) rfl hs)
    exact KeepsPQ.markAgentWait (KeepsPQ.oweFailedFrom
      (KeepsPQ.enter hput (EnterPN.notPassed (KeepsPN.fresh_id h.pn id) rfl hs)))

/-- The return of attested work, through its trace (`returnAttested_input_trace`, `ProofsReturn.lean`), as
`KeepsPN.returnAttested` walks it. -/
theorem KeepsPQ.returnAttested {ti : Nat} {c : Handoff} (h : KeepsPQ a x ex) :
    KeepsPQP a ex (Workflow.returnAttested x ti c) := by
  show KeepsPQ a (Workflow.returnAttested x ti c).2 ex
  by_cases hg : (!x.s.attests || implements (x.s.tasks.getD ti default) ||
      (attestedInputs x.s (x.s.tasks.getD ti default) (x.s.tasks.getD ti default).«at»).length == 0) = true
  · unfold Workflow.returnAttested
    simp only [Id.run_pure, hg, ↓reduceIte]
    exact h
  by_cases hf : (failedFor x ti).length == 0
  · unfold Workflow.returnAttested
    simp only [hg, Bool.false_eq_true, ↓reduceIte]
    simp only [failedFor] at hf
    simp only [hf, ↓reduceIte]
    exact h
  have hg' := Bool.of_not_eq_true hg
  simp only [Bool.or_eq_false_iff, Bool.not_eq_false', beq_eq_false_iff_ne, ne_eq, List.length_eq_zero_iff] at hg'
  obtain ⟨⟨ha, himp⟩, hins⟩ := hg'
  have hf' : failedFor x ti ≠ [] := by
    intro hn
    rw [hn] at hf
    exact hf rfl
  rw [returnAttested_input_trace x ti c ha himp hins hf', returnInputTrace_loop]
  refine forIn_inv (fun y => KeepsPQ a y ex) ?_ fun _ _ p hp => KeepsPQ.returnInputStep hp
  unfold failedTells
  exact forIn_inv (fun y => KeepsPQ a y ex) (KeepsPQ.waitAttestation h) fun _ _ p hp => KeepsPQ.tellInputHead hp

theorem KeepsPQ.returnWork {ti : Nat} {rt : Int64} {c : Handoff} {reason : String} {n : Notice} {w : StepRecord}
    (h : KeepsPQ a x ex) (hti : ti < x.s.tasks.length) : KeepsPQ a (Workflow.returnWork x ti rt c reason n w) ex := by
  have hr : KeepsPN a (Workflow.returnAttested x ti c).2 := KeepsPN.returnAttested h.pn
  have hti' : ti < (Workflow.returnAttested x ti c).2.s.tasks.length := by rw [hr.2.1, ← h.pn.2.1]; exact hti
  ok_unfold [Workflow.returnWork]
  repeat' kq_step
  all_goals exact EnterPN.congr (KeepsPN.fresh_at hr hti') rfl rfl

theorem KeepsPQ.returnInput {id : String} {place : Int64} {why : FailedInput} {carried : Handoff}
    (h : KeepsPQ a x ex) : KeepsPQ a (Workflow.returnInput x id place why carried) ex := by
  ok_unfold [Workflow.returnInput]
  repeat' kq_step
  all_goals first
    | exact EnterPN.notPassed (KeepsPN.fresh_id h.pn id) rfl (by dsimp only; decide)
    | exact TaskPN.notPassed (h.pn.task _) rfl (by dsimp only; decide)

theorem KeepsPQ.returnInputs {ids : List String} {base : FailedInput} {carried : Handoff} (h : KeepsPQ a x ex) :
    KeepsPQ a (Workflow.returnInputs x ids base carried) ex := by
  ok_unfold [Workflow.returnInputs]
  repeat' kq_step

/-! ### The settle -/

/-- A stepping that keeps the tasks, the rows and the pull request of one the walk reaches. -/
theorem KeepsPQ.of_same {y : Stepping} (h : KeepsPQ a x ex) (ht : y.s.tasks = x.s.tasks) (hr : y.s.rows = x.s.rows)
    (hp : y.s.pullRequest = x.s.pullRequest) : KeepsPQ a y ex :=
  KeepsPQ.upd (S := y.s) (E := y.effects) (t := y.«at») h ht hr hp

theorem KeepsPQ.weaken {e : String} (h : KeepsPQ a x ex) : KeepsPQ a x (e :: ex) :=
  h.mono fun _ he => List.mem_cons_of_mem _ he

/-- A rejoin writes its task running at its first attesting step, which is no merge (`phase_firstAttesting`). -/
theorem KeepsPQ.rejoinAttester {ti : Nat} (h : KeepsPQ a x ex) : KeepsPQ a (Workflow.rejoinAttester x ti) ex := by
  have hph := phase_firstAttesting (h.lineFacts ti)
  ok_unfold [Workflow.rejoinAttester]
  repeat' kq_step
  all_goals
    refine KeepsPQ.put (KeepsPQ.mootOwed h) rfl rfl rfl ?_ fun _ _ => nmd_phase hph
    exact TaskPN.notPassed (h.pn.task ti) rfl (by dsimp only; decide)

/-- A review entered again: its task written with its wait ended, then entered. -/
theorem KeepsPQ.reenterReview {ti : Nat} (h : KeepsPQ a x ex) : KeepsPQ a (Workflow.reenterReview x ti) ex := by
  by_cases hc : taskIndex x.s.tasks (x.s.tasks.getD ti default).id = (ti, true) ∧
      (stepAt (x.s.tasks.getD ti default) (x.s.tasks.getD ti default).«at»).1.phase = Reviewing
  · rw [SettleFrame.reenterReview_of_index x ti hc.1 hc.2]
    have hti : ti < x.s.tasks.length := by
      have := SettleFrame.taskIndex_bound (l := x.s.tasks) (id := (x.s.tasks.getD ti default).id) (by rw [hc.1])
      rwa [hc.1] at this
    have hput : KeepsPQ a
        { x with s.tasks := putTask x.s.tasks ti { x.s.tasks.getD ti default with wait := "" } } ex :=
      KeepsPQ.putSame h rfl rfl rfl rfl rfl rfl rfl (TaskPN.congr (h.pn.task ti) rfl rfl)
    exact KeepsPQ.enter hput.weaken (EnterPN.congr (KeepsPN.fresh_at h.pn hti) rfl rfl)
  · rw [SettleFrame.reenterReview_of_not x ti hc]
    exact h

theorem KeepsPQ.settlePass (h : KeepsPQ a x ex) : KeepsPQ a (Workflow.settlePass x) ex := by
  ok_unfold [Workflow.settlePass]
  repeat' kq_step

/-- The settle of the attestations, its pass repeated until a pass changes nothing, keeps the walk as each pass. -/
theorem KeepsPQ.settleAttestations (h : KeepsPQ a x ex) : KeepsPQ a (Workflow.settleAttestations x) ex :=
  SettleRepeat.settle_inv2 (fun y => KeepsPQ a y ex) (fun _ _ hx => KeepsPQ.rejoinAttester hx)
    (fun _ hx => KeepsPQ.settlePass hx) x h

/-- The settle's last pass returns or rejoins tasks. -/
theorem KeepsPQ.returnLacking (h : KeepsPQ a x ex) : KeepsPQ a (Workflow.returnLacking x) ex := by
  rw [returnLacking_eq]
  split
  · exact h
  · exact kq_forIn h fun t _ p hp => by
      show KeepsPQ a (lackingStep x.s t p) ex
      unfold lackingStep
      split
      · exact KeepsPQ.returnMoved hp
      · split
        · exact KeepsPQ.rejoinAttester hp
        · exact hp

theorem KeepsPQ.atMergePull {t : Task} {pr : PullRequest} (h : KeepsPQ a x ex) (ht : EnterPN a t) :
    KeepsPQ a (Workflow.atMergePull x t pr) ex := by
  ok_unfold [Workflow.atMergePull]
  repeat' kq_step
  all_goals exact ht

/-! ### The writers of evidence and the review round -/

theorem joinedOf_at (u : Task) (r : Report) : (joinedOf u r).«at» = u.«at» ∧ (joinedOf u r).id = u.id ∧
    (joinedOf u r).line = u.line := by
  unfold joinedOf
  refine forIn_inv (fun t : Task => t.«at» = u.«at» ∧ t.id = u.id ∧ t.line = u.line) ⟨rfl, rfl, rfl⟩ ?_
  intro a _ b hb
  dsimp only
  split
  · exact hb
  · exact hb

theorem KeepsPQ.keepEvidence {kept : List Attestation} (h : KeepsPQ a x ex) :
    KeepsPQ a (_root_.ProgressLine.Workflow.keepEvidence x kept) ex := by
  ok_unfold [_root_.ProgressLine.Workflow.keepEvidence]
  repeat' kq_step

/-- A report's evidence: its rows kept, and its task's joins read where the report read a head (`joinedOf`), of the
task's id, place, state and line. -/
theorem KeepsPQ.keepAttestations {ti : Nat} {r : Report} {kept : List Attestation} (h : KeepsPQ a x ex) :
    KeepsPQ a (Workflow.keepAttestations x ti r kept) ex := by
  have hK : KeepsPQ a (_root_.ProgressLine.Workflow.keepEvidence x kept) ex := KeepsPQ.keepEvidence h
  rw [keepAttestations_eq]
  split
  · exact hK
  · obtain ⟨hsh, hst⟩ := joinedOf_ok ((_root_.ProgressLine.Workflow.keepEvidence x kept).s.tasks.getD ti default) r
    obtain ⟨hat, hid, hl⟩ := joinedOf_at ((_root_.ProgressLine.Workflow.keepEvidence x kept).s.tasks.getD ti default) r
    exact KeepsPQ.putSame hK rfl rfl rfl hid hat hst hl (TaskPN.congr (hK.pn.task ti) hsh hst)

theorem KeepsPQ.rejectedAttestation {t : Task} {row : Row} (h : KeepsPQ a x ex) :
    KeepsPQP a ex (Workflow.rejectedAttestation x t row) := by
  obtain ⟨⟨-, he⟩, -⟩ := rejectedAttestation_shape x t row
  show KeepsPQ a (Workflow.rejectedAttestation x t row).2 ex
  exact KeepsPQ.of_same h (by rw [he]) (by rw [he]) (by rw [he])

theorem KeepsPQ.approveAttestation {t : Task} {row : Row} (h : KeepsPQ a x ex) :
    KeepsPQP a ex (Workflow.approveAttestation x t row) := by
  obtain ⟨⟨-, he⟩, -⟩ := approveAttestation_shape x t row
  show KeepsPQ a (Workflow.approveAttestation x t row).2 ex
  exact KeepsPQ.of_same h (by rw [he]) (by rw [he]) (by rw [he])

theorem KeepsPQ.tellRejection {t : Task} {row : Row} {other : Nat} (h : KeepsPQ a x ex) :
    KeepsPQ a (Workflow.tellRejection x t row other) ex := by
  obtain ⟨⟨told, last, hs⟩, -, -⟩ := tellRejection_shape x t row other
  exact KeepsPQ.of_same h (by rw [hs]) (by rw [hs]) (by rw [hs])

/-- A reviewer's round: its approval or rejection writes evidence alone, then the move or the return keeps the walk; a
stuck round writes no task, and reads the row it is given (`RowHeld`). -/
theorem KeepsPQ.settleRound {ti : Nat} {row : Row} {before : Round} {at' : Core.Time} {c : Handoff} {n : Notice}
    {w : StepRecord} (h : KeepsPQ a x ex) (hti : ti < x.s.tasks.length) (hrow : RowHeld a x row) :
    KeepsPQ a (Workflow.settleRound x ti row before at' c n w) ex := by
  unfold Workflow.settleRound
  dsimp only
  generalize hrr : reviewRound x.s (x.s.tasks.getD ti default) row at' = rr
  have hR : KeepsPQ a (Workflow.rejectedAttestation x (x.s.tasks.getD ti default) row).2 ex :=
    KeepsPQ.rejectedAttestation h
  have hA : KeepsPQ a (Workflow.approveAttestation x (x.s.tasks.getD ti default) row).2 ex :=
    KeepsPQ.approveAttestation h
  have hti' : ti < (Workflow.rejectedAttestation x (x.s.tasks.getD ti default) row).2.s.tasks.length := by
    rw [hR.pn.2.1, ← h.pn.2.1]; exact hti
  generalize Workflow.rejectedAttestation x (x.s.tasks.getD ti default) row = R at hR hti' ⊢
  generalize Workflow.approveAttestation x (x.s.tasks.getD ti default) row = P at hA ⊢
  by_cases c1 : (rr.outcome == RoundOutcome.roundRejected) = true
  · rw [ite_eq_left c1]
    by_cases c2 : (!R.1) = true
    · rw [ite_eq_left c2]
      refine KeepsPQ.openRound ?_
      obtain ⟨⟨told, last, hs⟩, -, -⟩ := tellRejection_shape R.2 (x.s.tasks.getD ti default) row rr.other
      exact KeepsPQ.of_same hR (by simp only [Id.run_pure, hs]) (by simp only [Id.run_pure, hs])
        (by simp only [Id.run_pure, hs])
    · rw [ite_eq_right c2]; exact KeepsPQ.returnWork hR hti'
  · rw [ite_eq_right c1]
    by_cases c3 : (rr.outcome == RoundOutcome.roundApproved) = true
    · rw [ite_eq_left c3]
      by_cases c4 : (!P.1) = true
      · rw [ite_eq_left c4]; exact KeepsPQ.openRound hA
      · rw [ite_eq_right c4]; exact KeepsPQ.moveOn hA
    · rw [ite_eq_right c3]
      repeat' first
        | exact KeepsPQ.openRound (KeepsPQ.tellStuckMergeState h hrow)
        | exact KeepsPQ.openRound (KeepsPQ.stuckRound h hrow)
        | exact KeepsPQ.openRound h
        | kq_step

end

end Workflow

/--
info: 'ProgressLine.Workflow.KeepsPQ.enter' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms _root_.ProgressLine.Workflow.KeepsPQ.enter

/--
info: 'ProgressLine.Workflow.KeepsPQ.settleAttestations' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms _root_.ProgressLine.Workflow.KeepsPQ.settleAttestations

end ProgressLine
