import Cores.Workflow.ProgressPullKept
import Cores.Workflow.ProgressHeads
import Cores.Workflow.Rows.EnterExact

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

/-- A row the copy read of a stepping: where it is the merger's and completed, the stepping's rows hold a completed
merger row at its key. -/
def RowHeld (x : Stepping) (row : Row) : Prop :=
  row.role = Merger → row.completed ≠ 0 → (rowAt x.s.rows row.task row.place Merger).completed ≠ 0

/-- A row written over one the copy read keeps the completion at its key. -/
theorem rowHeld_side {x y : Stepping} {row w : Row} (hrow : RowHeld x row) (hy : y.s.rows = x.s.rows)
    (h1 : w.task = row.task) (h2 : w.place = row.place) (h3 : w.role = row.role) (h4 : w.completed = row.completed)
    (hr : w.role = Merger) (hc : w.completed ≠ 0) : (rowAt y.s.rows w.task w.place Merger).completed ≠ 0 := by
  rw [hy, h1, h2]
  exact hrow (h3 ▸ hr) (h4 ▸ hc)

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
theorem rowHeld_of_found {x : Stepping} {task : String} {place : Int64} {role : String}
    (h : (rowOf x.s.rows task place role).2 = true) : RowHeld x (rowOf x.s.rows task place role).1 := by
  intro hr hc
  obtain ⟨h1, h2, h3⟩ := rowOf_key h
  have hrole : Merger = role := hr.symm.trans h3
  rw [h1, h2, hrole, rowAt_of_found h]
  exact hc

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
theorem tasks_ite {c : Prop} [Decidable c] {y z : Stepping} :
    (if c then y else z).s.tasks = if c then y.s.tasks else z.s.tasks := by
  split <;> rfl

end

/-- An equation between the fields of tasks of steppings the record updates reach. -/
macro "pq_eq" : tactic => `(tactic| first
  | rfl
  | (simp only [tasks_ite, tasks_emit, tasks_owe, tasks_mootOwed, tasks_closeOwed, tasks_forgetRunningAgent,
      tasks_rememberRunningAgent, tasks_tellEnded, ite_self]; done))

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
      rows_rememberRunningAgent, rows_tellEnded, ite_self]; done))

/-- Closes a side goal of `KeepsPQ.put` (`¬ MergerDone` of the written task, its id not in the exception list) or of
`KeepsPQ.row` (no task the walk reads stands running at the merge whose row the write completes). Each alternative
closes its goal or fails as a tactic: no alternative holds a nested `by` block, whose failure the term elaborator
would log instead of passing to `first`. -/
macro "pq_side" : tactic => `(tactic| first
  | (refine nmd_state ?_; dsimp only; decide)
  | (refine Or.inl ?_; apply rowHeld_side; case hrow => first | assumption | (apply rowHeld_of_found; assumption)
     all_goals first | pq_rows | pq_field | assumption)
  | (refine Or.inr fun _ _ _ _ _ hst => absurd hst.1 ?_; dsimp only; decide)
  | (refine absurd (?_ : _ = Merger) ?_; assumption; dsimp only; decide)
  | (refine absurd rfl ?_; assumption)
  | (refine absurd List.mem_cons_self ?_; assumption)
  | (refine absurd (enteredRow_completed _ _ _) ?_; assumption)
  | (intro hst; refine absurd hst.1 ?_; dsimp only; decide)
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
  if pred == some ``Workflow.KeepsPN then
    evalTactic (← `(tactic| first | assumption | (apply KeepsPQ.pn; assumption)))
    return
  if pred == some ``Workflow.PassedNoMerge.ListPN then
    let L := tgt.appArg!.consumeMData
    if L.isAppOf ``Workflow.putTask then
      evalTactic (← `(tactic| refine listPN_put ?_ ?_))
    else
      evalTactic (← `(tactic| first | (refine listPN_of ?_; assumption) | dsimp only | refine listPN_of ?_))
    return
  if pred == some ``Workflow.PassedNoMerge.TaskPN then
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
           case hst => (dsimp only; decide))))
      return
    if hd == some ``Workflow.SettleAttest.Rejoined then
      evalTactic (← `(tactic| first
        | refine TaskPN.rejoined (KeepsPN.task ?_ _)
        | refine TaskPN.rejoined (ListPN.task ?_ _)))
      return
    throwError "kq_step: no closer for {T}"
  if pred == some ``Workflow.EnterPN then
    let T := tgt.appArg!.consumeMData
    let hd := T.getAppFn.constName?
    if hd == some ``List.getD then
      evalTactic (← `(tactic| first
        | refine EnterPN.fresh ?_ ?_ _
        | (refine EnterPN.fresh_ref ?hN _; case hN => assumption)))
      return
    if hd == some ``Workflow.Task.mk then
      evalTactic (← `(tactic| first
        | (refine EnterPN.congr (EnterPN.fresh ?_ ?_ _) rfl rfl)
        | (refine EnterPN.notPassed (EnterPN.fresh ?_ ?_ _) rfl ?hst; case hst => (dsimp only; decide))
        | (refine EnterPN.congr (EnterPN.fresh_ref ?hN _) rfl rfl; case hN => assumption)
        | (refine EnterPN.notPassed (EnterPN.fresh_ref ?hN _) rfl ?hst; case hN => assumption
           case hst => (dsimp only; decide))))
      return
    throwError "kq_step: no closer for {T}"
  unless pred == some ``Workflow.KeepsPQ || pred == some ``Workflow.KeepsPQP ||
      pred == some ``Workflow.KeepsPQStep || pred == some ``Workflow.KeepsPQStepM ||
      pred == some ``Workflow.OptKeepsPQ || pred == some ``Workflow.OptKeepsPQStep do
    throwError "kq_step: no step for the goal {tgt}"
  -- the stepping is the second-to-last argument of `KeepsPQ a x ex`, the last of the others
  let x := if pred == some ``Workflow.KeepsPQ then tgt.appFn!.appArg!.consumeMData else tgt.appArg!.consumeMData
  if x.isFVar then
    evalTactic (← `(tactic| assumption))
    return
  if x.isLet then
    evalTactic (← `(tactic| dsimp only))
    return
  if pred == some ``Workflow.OptKeepsPQ then
    evalTactic (← `(tactic| first | exact optKq_none | apply optKq_forIn))
    return
  if pred == some ``Workflow.KeepsPQStepM then
    let hd := x.getAppFn.constName?
    let y := if hd == some ``Pure.pure then x.appArg! else x
    match y.getAppFn.constName? with
    | some ``ForInStep.done =>
      evalTactic (← `(tactic| first | (apply kqStepM_done_var; assumption) | apply kqStepM_done))
    | some ``ForInStep.yield =>
      evalTactic (← `(tactic| first | (apply kqStepM_yield_var; assumption) | apply kqStepM_yield))
    | _ => evalTactic (← `(tactic| split))
    return
  if pred == some ``Workflow.OptKeepsPQStep then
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
      if pred == some ``Workflow.KeepsPQ then `(tactic| first | split | apply kq_ite)
      else if pred == some ``Workflow.KeepsPQP then `(tactic| first | split | apply kqP_ite)
      else if pred == some ``Workflow.KeepsPQStep then `(tactic| first | split | apply kqStep_ite)
      else `(tactic| split)
    | some ``dite => `(tactic| split)
    | some c =>
      if isMatcherCore env c then `(tactic| split)
      else if c == ``Bind.bind then
        if pred == some ``Workflow.KeepsPQP then `(tactic| first | apply kqP_bind | apply kqP_bind_early)
        else if pred == some ``Workflow.KeepsPQStep then `(tactic| apply kqStep_bind)
        else `(tactic| first | apply kq_bind | apply kq_bind_fst)
      else if c == ``ForIn.forIn then `(tactic| first | apply kq_forIn | apply kq_forIn_range)
      else if c == ``Prod.fst then
        if x.appArg!.isFVar then `(tactic| assumption)
        else if x.appArg!.isAppOf ``Prod.mk then `(tactic| dsimp only)
        else `(tactic| apply kq_forIn_fst)
      else if c == ``Id.run then
        if pred == some ``Workflow.KeepsPQP then `(tactic| apply kqP_run) else `(tactic| apply kq_run)
      else if c == ``Pure.pure then
        if pred == some ``Workflow.KeepsPQStep then
          match x.appArg!.getAppFn.constName? with
          | some ``ForInStep.yield => `(tactic| apply kqStep_yield)
          | _ => `(tactic| apply kqStep_done)
        else if pred == some ``Workflow.KeepsPQP then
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
          let nm := Name.str `Workflow.KeepsPQ c'.componentsRev.head!.toString
          unless env.contains nm do throwError "kq_step: no lemma {nm}"
          let lemma := mkIdent nm
          `(tactic| (show KeepsPQP _ _ _; apply $lemma))
        | none => throwError "kq_step: no step for {x}"
      else if c == ``Workflow.Stepping.mk then
        `(tactic| first
          | refine KeepsPQ.upd ?_ rfl rfl rfl
          | (refine KeepsPQ.putSame ?_ rfl rfl rfl ?hid ?hat ?hst ?hl ?_; case hid => pq_eq
             case hat => pq_eq
             case hst => pq_eq
             case hl => pq_eq)
          | (refine KeepsPQ.put ?_ rfl rfl rfl ?_ ?hD; case hD => try (intros; pq_side))
          | (refine KeepsPQ.row ?_ rfl rfl rfl ?hw; case hw => try (intros; pq_side)))
      else do
        let nm := Name.str `Workflow.KeepsPQ c.componentsRev.head!.toString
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

theorem KeepsPQ.tellStuckMergeState {t : Task} {row : Row} {r : Round} (h : KeepsPQ a x ex) (hrow : RowHeld x row) :
    KeepsPQ a (tellStuckMergeState x t row r) ex := by
  ok_unfold [Workflow.tellStuckMergeState]
  repeat' kq_step

theorem KeepsPQ.openRound {ti : Nat} {w : StepRecord} (h : KeepsPQ a x ex) : KeepsPQ a (openRound x ti w) ex := by
  ok_unfold [Workflow.openRound]
  repeat' kq_step

theorem KeepsPQ.stuckRound {t : Task} {row : Row} {before r : Round} (h : KeepsPQ a x ex) (hrow : RowHeld x row) :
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
  exact ⟨v, hv, by simp only [shape, Prod.mk.injEq] at he; exact he.2.2⟩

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

theorem KeepsPQ.mergeAttested {ti : Nat} (h : KeepsPQ a x ex) : KeepsPQP a ex (mergeAttested x ti) := by
  show KeepsPQP a ex _
  ok_unfold [Workflow.mergeAttested]
  repeat' kq_step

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
    (SettleFrame.passRecorded_state x ti) hsh.2.2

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
  obtain ⟨-, hlt, hget⟩ := Workflow.taskIndex_found hm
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
    · rename_i hc; rw [if_pos hc] at hph; exact absurd hph (by decide)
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

end

end Workflow
