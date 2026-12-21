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
    (hat : t'.«at» = t.«at») (hst : t'.state = t.state) (hl : t'.line = t.line) : ¬ MergerDone S' t' := by sorry

/-- A task that does not run is not `MergerDone`. -/
theorem nmd_state {S : State} {t : Task} (h : t.state ≠ TaskRunning) : ¬ MergerDone S t := by sorry

/-- A task whose step is not a merge is not `MergerDone`. -/
theorem nmd_phase {S : State} {t : Task} (h : phaseAt t ≠ Merging) : ¬ MergerDone S t := by sorry

theorem nmd_default (S : State) : ¬ MergerDone S default := by sorry

/-- A task of a list written at index `i` is the written one or one of the list. -/
theorem mem_putTask {l : List Task} {i : Nat} {T u : Task} (hu : u ∈ putTask l i T) : u = T ∨ u ∈ l := by sorry

end PullKeptWalk

open PullKeptWalk

theorem KeepsPQ.refl (a : Stepping) (hN : (a.s.tasks.map (·.id)).Nodup) (hM : MergeRoles a.s)
    (hs : Heads.RowsSorted a.s.rows) (hD : MergerKept a.s) (ex : List String) : KeepsPQ a a ex := by sorry

theorem KeepsPQ.nmd {a x : Stepping} {ex : List String} (h : KeepsPQ a x ex) {t : Task} (ht : t ∈ x.s.tasks)
    (hp : a.s.pullRequest.state = "") (hid : t.id ∉ ex) : ¬ MergerDone x.s t := by sorry

theorem KeepsPQ.nmd_getD {a x : Stepping} {ex : List String} (h : KeepsPQ a x ex) (i : Nat)
    (hp : a.s.pullRequest.state = "") (hid : (x.s.tasks.getD i default).id ∉ ex) :
    ¬ MergerDone x.s (x.s.tasks.getD i default) := by sorry

theorem KeepsPQ.mono {a x : Stepping} {ex ex' : List String} (h : KeepsPQ a x ex) (hs : ∀ e ∈ ex, e ∈ ex') :
    KeepsPQ a x ex' := by sorry

/-- The walk with the task of id `e` back: no task of that id is `MergerDone`. -/
theorem KeepsPQ.unX {a x : Stepping} {e : String} {ex : List String} (h : KeepsPQ a x (e :: ex))
    (he : a.s.pullRequest.state = "" → ∀ t ∈ x.s.tasks, t.id = e → ¬ MergerDone x.s t) : KeepsPQ a x ex := by sorry

/-- The walk with the task of id `e` back where `e` is not excepted otherwise. -/
theorem KeepsPQ.unXOut {a x : Stepping} {e : String} {ex : List String} (h : KeepsPQ a x (e :: ex))
    (he : a.s.pullRequest.state = "" → e ∉ ex → ∀ t ∈ x.s.tasks, t.id = e → ¬ MergerDone x.s t) :
    KeepsPQ a x ex := by sorry

/-- A record update that keeps the tasks, the rows and the pull request. -/
theorem KeepsPQ.upd {a x : Stepping} {ex : List String} {S : State} {E : List Effect} {t : Core.Time}
    (h : KeepsPQ a x ex) (ht : S.tasks = x.s.tasks) (hr : S.rows = x.s.rows) (hp : S.pullRequest = x.s.pullRequest) :
    KeepsPQ a { s := S, effects := E, «at» := t } ex := by sorry

/-- A record update that writes one task `TaskPN` holds of, not `MergerDone` where the walk reads it. -/
theorem KeepsPQ.put {a x : Stepping} {ex : List String} {S : State} {E : List Effect} {t : Core.Time} {i : Nat}
    {T : Task} (h : KeepsPQ a x ex) (ht : S.tasks = putTask x.s.tasks i T) (hr : S.rows = x.s.rows)
    (hp : S.pullRequest = x.s.pullRequest) (hT : TaskPN a.s i T)
    (hD : a.s.pullRequest.state = "" → T.id ∉ ex → ¬ MergerDone x.s T) :
    KeepsPQ a { s := S, effects := E, «at» := t } ex := by sorry

/-- A record update that writes at an index a task of the id, place, state and line of the task there. -/
theorem KeepsPQ.putSame {a x : Stepping} {ex : List String} {S : State} {E : List Effect} {t : Core.Time} {i : Nat}
    {T : Task} (h : KeepsPQ a x ex) (ht : S.tasks = putTask x.s.tasks i T) (hr : S.rows = x.s.rows)
    (hp : S.pullRequest = x.s.pullRequest) (hid : T.id = (x.s.tasks.getD i default).id)
    (hat : T.«at» = (x.s.tasks.getD i default).«at») (hst : T.state = (x.s.tasks.getD i default).state)
    (hl : T.line = (x.s.tasks.getD i default).line) (hT : TaskPN a.s i T) :
    KeepsPQ a { s := S, effects := E, «at» := t } ex := by sorry

/-- A move's write of its task, which it has not entered yet: the walk reads every other task. -/
theorem KeepsPQ.putX {a x : Stepping} {ex : List String} {S : State} {E : List Effect} {t : Core.Time} {i : Nat}
    {T : Task} (h : KeepsPQ a x ex) (ht : S.tasks = putTask x.s.tasks i T) (hr : S.rows = x.s.rows)
    (hp : S.pullRequest = x.s.pullRequest) (hT : TaskPN a.s i T) :
    KeepsPQ a { s := S, effects := E, «at» := t } (T.id :: ex) := by sorry

/-- A record update that writes one row: where it is the merger's and completed, either the row it replaces at its
key was completed already, or no task the walk reads stands at its place running at a merge. -/
theorem KeepsPQ.row {a x : Stepping} {ex : List String} {S : State} {E : List Effect} {t : Core.Time} {w : Row}
    (h : KeepsPQ a x ex) (ht : S.tasks = x.s.tasks) (hr : S.rows = putRow x.s.rows w)
    (hp : S.pullRequest = x.s.pullRequest)
    (hw : a.s.pullRequest.state = "" → w.role = Merger → w.completed ≠ 0 →
      (rowAt x.s.rows w.task w.place Merger).completed ≠ 0 ∨
        ∀ u ∈ x.s.tasks, u.id ∉ ex → u.id = w.task → u.«at» = w.place →
          ¬ (u.state = TaskRunning ∧ phaseAt u = Merging)) :
    KeepsPQ a { s := S, effects := E, «at» := t } ex := by sorry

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
      u.«at» = w.place → ¬ (u.state = TaskRunning ∧ phaseAt u = Merging) := by sorry

/-- The row `rowAt` reads where `rowOf` finds none has no completion. -/
theorem rowAt_completed_of_not_found {rows : List Row} {task : String} {place : Int64} {role : String}
    (h : (rowOf rows task place role).2 = false) : (rowAt rows task place role).completed = 0 := by sorry

/-- The row `rowAt` reads where `rowOf` finds one is that one. -/
theorem rowAt_of_found {rows : List Row} {task : String} {place : Int64} {role : String}
    (h : (rowOf rows task place role).2 = true) : rowAt rows task place role = (rowOf rows task place role).1 := by sorry

/-- A row the copy read of the stepping it writes: `rowOf` found it. -/
theorem rowHeld_of_found {a x : Stepping} {task : String} {place : Int64} {role : String}
    (h : (rowOf x.s.rows task place role).2 = true) : RowHeld a x (rowOf x.s.rows task place role).1 := by sorry

/-- Where `rowOf` finds no row it answers the default one. -/
theorem rowOf_fst_of_not_found : ∀ {rows : List Row} {task : String} {place : Int64} {role : String},
    (rowOf rows task place role).2 = false → (rowOf rows task place role).1 = default
  := by sorry

/-- A row the copy read of the stepping it writes, found or not (`rowOf`'s default row has no completion). -/
theorem rowHeld_rowOf (a x : Stepping) (task : String) (place : Int64) (role : String) :
    RowHeld a x (rowOf x.s.rows task place role).1 := by sorry

theorem completed_bind {α : Type} (x : Id α) (f : α → Id (Row × Bool))
    (h : ∀ a, (f a).run.1.completed = 0) : (x >>= f).run.1.completed = 0 := by sorry

/-- The row an entry writes has no completion (`enteredRow`: built from the default row). -/
theorem enteredRow_completed (s : State) (t : Task) (step : LineStep) : (enteredRow s t step).1.completed = 0 := by sorry

/-- A completed row an entry wrote is a contradiction. -/
theorem enteredRow_absurd {s : State} {t : Task} {step : LineStep} {P : Prop}
    (h : (enteredRow s t step).1.completed ≠ 0) : P := by sorry

/-- A task whose id the walk excepts by its head is a contradiction where its id is said not excepted. -/
theorem absurd_mem_cons {a : String} {l : List String} {P : Prop} (h : a ∉ a :: l) : P := by sorry

theorem absurd_ne_self {α : Type} {a : α} {P : Prop} (h : a ≠ a) : P := by sorry

theorem rowAt_role_eq (rows : List Row) (task : String) (p : Int64) (role : String) :
    (rowAt rows task p role).role = role := by sorry

theorem recordReview_role {s : State} {row : Row} {run : Run} {head : String} :
    (recordReview s row run head).role = row.role := by sorry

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
    KeepsPQ a (if c then x else y) ex := by sorry

theorem kq_bind {m : Id Stepping} {k : Stepping → Id Stepping} (hm : KeepsPQ a m ex)
    (hk : ∀ y, KeepsPQ a y ex → KeepsPQ a (k y) ex) : KeepsPQ a (m >>= k) ex := by sorry

theorem kqP_bind {m : Id Stepping} {k : Stepping → Id (Bool × Stepping)} (hm : KeepsPQ a m ex)
    (hk : ∀ y, KeepsPQ a y ex → KeepsPQP a ex (k y)) : KeepsPQP a ex (m >>= k : Id (Bool × Stepping)) := by sorry

theorem kq_pure {x : Stepping} (h : KeepsPQ a x ex) : KeepsPQ a (Pure.pure x : Id Stepping) ex := by sorry

theorem kq_run {x : Id Stepping} (h : KeepsPQ a x ex) : KeepsPQ a (Id.run x) ex := by sorry

theorem kqP_run {x : Id (Bool × Stepping)} (h : KeepsPQP a ex x) : KeepsPQP a ex (Id.run x) := by sorry

theorem kqP_pure {x : Stepping} {b : Bool} (h : KeepsPQ a x ex) :
    KeepsPQP a ex (Pure.pure (b, x) : Id (Bool × Stepping)) := by sorry

theorem kqP_mk {x : Stepping} {b : Bool} (h : KeepsPQ a x ex) : KeepsPQP a ex (b, x) := by sorry

theorem kqP_ite {x y : Id (Bool × Stepping)} {c : Prop} [Decidable c] (hx : KeepsPQP a ex x)
    (hy : KeepsPQP a ex y) : KeepsPQP a ex (if c then x else y) := by sorry

theorem kq_forIn {α : Type} {init : Stepping} {l : List α} {f : α → Stepping → Id (ForInStep Stepping)}
    (h0 : KeepsPQ a init ex) (hf : ∀ x ∈ l, ∀ y, KeepsPQ a y ex → KeepsPQStep a ex (f x y)) :
    KeepsPQ a (forIn l init f) ex := by sorry

theorem kq_forIn_range {init : Stepping} {n : Nat} {f : Nat → Stepping → Id (ForInStep Stepping)}
    (h0 : KeepsPQ a init ex) (hf : ∀ x, ∀ y, KeepsPQ a y ex → KeepsPQStep a ex (f x y)) :
    KeepsPQ a (forIn [:n] init f) ex := by sorry

theorem kq_forIn_fst {α β : Type} {init : Stepping × β} {l : List α}
    {f : α → Stepping × β → Id (ForInStep (Stepping × β))} (h0 : KeepsPQ a init.1 ex)
    (hf : ∀ x ∈ l, ∀ y : Stepping × β, KeepsPQ a y.1 ex → KeepsPQStepM a ex (f x y)) :
    KeepsPQ a (Id.run (forIn l init f)).1 ex := by sorry

theorem kq_bind_fst {β : Type} {m : Id (Stepping × β)} {k : Stepping × β → Id Stepping}
    (hm : KeepsPQ a (Id.run m).1 ex) (hk : ∀ y : Stepping × β, KeepsPQ a y.1 ex → KeepsPQ a (k y) ex) :
    KeepsPQ a (m >>= k : Id Stepping) ex := by sorry

theorem kqStepM_yield {β : Type} {x : Stepping} {b : β} (h : KeepsPQ a x ex) :
    KeepsPQStepM a ex (Pure.pure (ForInStep.yield ⟨x, b⟩) : Id _) := by sorry

theorem kqStepM_done {β : Type} {x : Stepping} {b : β} (h : KeepsPQ a x ex) :
    KeepsPQStepM a ex (Pure.pure (ForInStep.done ⟨x, b⟩) : Id _) := by sorry

theorem kqStepM_yield_var {β : Type} {y : Stepping × β} (h : KeepsPQ a y.1 ex) :
    KeepsPQStepM a ex (Pure.pure (ForInStep.yield y) : Id _) := by sorry

theorem kqStepM_done_var {β : Type} {y : Stepping × β} (h : KeepsPQ a y.1 ex) :
    KeepsPQStepM a ex (Pure.pure (ForInStep.done y) : Id _) := by sorry

theorem kqStep_bind {m : Id Stepping} {k : Stepping → Id (ForInStep Stepping)}
    (hm : KeepsPQ a m ex) (hk : ∀ y, KeepsPQ a y ex → KeepsPQStep a ex (k y)) :
    KeepsPQStep a ex (m >>= k : Id (ForInStep Stepping)) := by sorry

theorem kqStep_yield {y : Stepping} (h : KeepsPQ a y ex) :
    KeepsPQStep a ex (Pure.pure (ForInStep.yield y) : Id _) := by sorry

theorem kqStep_done {y : Stepping} (h : KeepsPQ a y ex) : KeepsPQStep a ex (Pure.pure (ForInStep.done y) : Id _) := by sorry

theorem kqStep_ite {x y : Id (ForInStep Stepping)} {c : Prop} [Decidable c] (hx : KeepsPQStep a ex x)
    (hy : KeepsPQStep a ex y) : KeepsPQStep a ex (if c then x else y) := by sorry

theorem optKq_forIn {α β : Type} {init : Option (Bool × Stepping) × β} {l : List α}
    {f : α → Option (Bool × Stepping) × β → Id (ForInStep (Option (Bool × Stepping) × β))}
    (h0 : OptKeepsPQ a ex init.1)
    (hf : ∀ x ∈ l, ∀ y : Option (Bool × Stepping) × β, OptKeepsPQ a ex y.1 → OptKeepsPQStep a ex (f x y)) :
    OptKeepsPQ a ex (Id.run (forIn l init f)).1 := by sorry

theorem kqP_bind_early {β : Type} {m : Id (Option (Bool × Stepping) × β)}
    {k : Option (Bool × Stepping) × β → Id (Bool × Stepping)} (hm : OptKeepsPQ a ex (Id.run m).1)
    (hk : ∀ y : Option (Bool × Stepping) × β, OptKeepsPQ a ex y.1 → KeepsPQP a ex (k y)) :
    KeepsPQP a ex (m >>= k : Id (Bool × Stepping)) := by sorry

theorem optKqStep_done {β : Type} {x : Stepping} {b : Bool} {c : β} (h : KeepsPQ a x ex) :
    OptKeepsPQStep a ex (Pure.pure (ForInStep.done (some (b, x), c)) : Id _) := by sorry

theorem optKqStep_yield_none {β : Type} {c : β} :
    OptKeepsPQStep a ex (Pure.pure (ForInStep.yield (none, c)) : Id _) := by sorry

theorem optKqStep_yield_same {β : Type} {o : Option (Bool × Stepping)} {c : β}
    (h : OptKeepsPQ a ex o) : OptKeepsPQStep a ex (Pure.pure (ForInStep.yield (o, c)) : Id _) := by sorry

theorem optKq_some {o : Option (Bool × Stepping)} {r : Bool × Stepping} (h : OptKeepsPQ a ex o)
    (hr : o = some r) : KeepsPQP a ex (Pure.pure r : Id (Bool × Stepping)) := by sorry

theorem optKq_none : OptKeepsPQ a ex none := by sorry

theorem kq_foldl {α : Type} {init : Stepping} {l : List α} {f : Stepping → α → Stepping}
    (h0 : KeepsPQ a init ex) (hf : ∀ y t, KeepsPQ a y ex → KeepsPQ a (f y t) ex) :
    KeepsPQ a (l.foldl f init) ex := by sorry

end

/-! ### The functions that keep the tasks and the rows -/

section
variable {a x : Stepping} {ex : List String}

theorem KeepsPQ.emit {f : Effect} (h : KeepsPQ a x ex) : KeepsPQ a (emit x f).2 ex := by sorry

theorem KeepsPQ.spend {r : Report} (h : KeepsPQ a x ex) : KeepsPQ a (spend x r) ex := by sorry

theorem KeepsPQ.owe {k : EffectKind} {o : Owe} (h : KeepsPQ a x ex) : KeepsPQ a (owe x k o) ex := by sorry

theorem KeepsPQ.mootOwed {m : Owed → Bool} {by_ : Core.Withdrawal} (h : KeepsPQ a x ex) :
    KeepsPQ a (mootOwed x m by_) ex := by sorry

theorem KeepsPQ.closeOwed {m : Owed → Bool} {outcome : Core.Outcome} (h : KeepsPQ a x ex) :
    KeepsPQ a (closeOwed x m outcome) ex := by sorry

theorem KeepsPQ.tellEnded {n : Notice} (h : KeepsPQ a x ex) : KeepsPQ a (tellEnded x n) ex := by sorry

theorem KeepsPQ.forgetRunningAgent {task : String} (h : KeepsPQ a x ex) :
    KeepsPQ a (forgetRunningAgent x task) ex := by sorry

theorem KeepsPQ.rememberRunningAgent {t : Task} {step : LineStep} {claim : String} (h : KeepsPQ a x ex) :
    KeepsPQ a (rememberRunningAgent x t step claim) ex := by sorry

theorem KeepsPQ.rememberHeldRetroAgent {task : String} (h : KeepsPQ a x ex) :
    KeepsPQ a (rememberHeldRetroAgent x task) ex := by sorry

theorem KeepsPQ.removeAgentWait {i : Nat} (h : KeepsPQ a x ex) : KeepsPQ a (removeAgentWait x i) ex := by sorry

theorem rows_removeAgentWait {i : Nat} : (removeAgentWait x i).s.rows = x.s.rows := by sorry

theorem rows_engineTell {e : Effect} : (_root_.ProgressLine.Workflow.engineTell x e).s.rows = x.s.rows := by sorry

theorem tasks_engineTell {e : Effect} : (_root_.ProgressLine.Workflow.engineTell x e).s.tasks = x.s.tasks := by sorry

theorem KeepsPQ.mootAgentWait {i : Nat} {by_ : Core.Withdrawal} (h : KeepsPQ a x ex) :
    KeepsPQ a (mootAgentWait x i by_) ex := by sorry

theorem KeepsPQ.setAgentWaitFailure {episode : Core.EffectID} {failed : FailedInput} (h : KeepsPQ a x ex) :
    KeepsPQ a (setAgentWaitFailure x episode failed) ex := by sorry

theorem KeepsPQ.markAgentWait {from_ : Nat} {id : String} {why : FailedInput} (h : KeepsPQ a x ex) :
    KeepsPQ a (markAgentWait x from_ id why) ex := by sorry

theorem KeepsPQ.oweFailedFrom {«from» : Nat} {id : String} {why : FailedInput} (h : KeepsPQ a x ex) :
    KeepsPQ a { x with effects := oweFailedFrom x.effects «from» id why } ex := by sorry

end

/-! ### The rows the record updates keep -/

section
variable {x : Stepping}

theorem rows_emit {f : Effect} : (emit x f).2.s.rows = x.s.rows := by sorry

theorem rows_owe {k : EffectKind} {o : Owe} : (owe x k o).s.rows = x.s.rows := by sorry

theorem rows_mootOwed {m : Owed → Bool} {by_ : Core.Withdrawal} : (mootOwed x m by_).s.rows = x.s.rows := by sorry

theorem rows_closeOwed {m : Owed → Bool} {o : Core.Outcome} : (closeOwed x m o).s.rows = x.s.rows := by sorry

theorem rows_forgetRunningAgent {task : String} : (forgetRunningAgent x task).s.rows = x.s.rows := by sorry

theorem rows_rememberRunningAgent {t : Task} {step : LineStep} {claim : String} :
    (rememberRunningAgent x t step claim).s.rows = x.s.rows := by sorry

theorem rows_tellEnded {n : Notice} : (tellEnded x n).s.rows = x.s.rows := by sorry

theorem rows_mootAgentTask {task : String} {by_ : Core.Withdrawal} : (mootAgentTask x task by_).s.rows = x.s.rows := by sorry

theorem rows_ite {c : Prop} [Decidable c] {y z : Stepping} :
    (if c then y else z).s.rows = if c then y.s.rows else z.s.rows := by sorry

theorem tasks_emit {f : Effect} : (emit x f).2.s.tasks = x.s.tasks := by sorry

theorem tasks_owe {k : EffectKind} {o : Owe} : (owe x k o).s.tasks = x.s.tasks := by sorry

theorem tasks_mootOwed {m : Owed → Bool} {by_ : Core.Withdrawal} : (mootOwed x m by_).s.tasks = x.s.tasks := by sorry

theorem tasks_closeOwed {m : Owed → Bool} {o : Core.Outcome} : (closeOwed x m o).s.tasks = x.s.tasks := by sorry

theorem tasks_forgetRunningAgent {task : String} : (forgetRunningAgent x task).s.tasks = x.s.tasks := by sorry

theorem tasks_rememberRunningAgent {t : Task} {step : LineStep} {claim : String} :
    (rememberRunningAgent x t step claim).s.tasks = x.s.tasks := by sorry

theorem tasks_tellEnded {n : Notice} : (tellEnded x n).s.tasks = x.s.tasks := by sorry

theorem tasks_mootAgentTask {task : String} {by_ : Core.Withdrawal} :
    (mootAgentTask x task by_).s.tasks = x.s.tasks := by sorry

theorem tasks_ite {c : Prop} [Decidable c] {y z : Stepping} :
    (if c then y else z).s.tasks = if c then y.s.tasks else z.s.tasks := by sorry

end

/-- An equation between the fields of tasks of steppings the record updates reach. -/
macro "pq_eq" : tactic => `(tactic| first
  | rfl
  | (simp only [tasks_ite, tasks_emit, tasks_owe, tasks_mootOwed, tasks_closeOwed, tasks_forgetRunningAgent,
      tasks_rememberRunningAgent, tasks_tellEnded, tasks_mootAgentTask, tasks_engineTell, ite_self]; done))

theorem withoutDeferred_task (row : Row) : (withoutDeferred row).task = row.task := by sorry

theorem withoutDeferred_place (row : Row) : (withoutDeferred row).place = row.place := by sorry

theorem withoutDeferred_role (row : Row) : (withoutDeferred row).role = row.role := by sorry

theorem withoutDeferred_completed (row : Row) : (withoutDeferred row).completed = row.completed := by sorry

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
    ¬ MergerDone y.s { x.s.tasks.getD i default with wait := "" } := by sorry

/-- A row the copy read of a stepping is read so of one of the same rows and tasks. -/
theorem rowHeld_congr {a x y : Stepping} {row : Row} (h : RowHeld a x row) (hr : y.s.rows = x.s.rows)
    (ht : y.s.tasks = x.s.tasks) : RowHeld a y row := by sorry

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
    KeepsPQ a (mootAgentTask x task by_) ex := by sorry

theorem KeepsPQ.tellInputHead {input source verdict head : String} (h : KeepsPQ a x ex) :
    KeepsPQ a (tellInputHead x input source verdict head) ex := by sorry

theorem KeepsPQ.queueAttestationRead {s' : State} {t : Task} (h : KeepsPQ a x ex) :
    KeepsPQ a (queueAttestationRead x s' t) ex := by sorry

theorem KeepsPQ.waitAttestation {ti : Nat} (h : KeepsPQ a x ex) : KeepsPQ a (waitAttestation x ti) ex := by sorry

theorem KeepsPQ.joinCarried (h : KeepsPQ a x ex) : KeepsPQ a (joinCarried x) ex := by sorry

theorem KeepsPQ.endOverRuns {starting : Option StartPlace} (h : KeepsPQ a x ex) :
    KeepsPQ a (endOverRuns x starting) ex := by sorry

theorem KeepsPQ.tellPullRequestAtAnotherHead {t : Task} {c : String} {pr : PullRequest} (h : KeepsPQ a x ex) :
    KeepsPQ a (tellPullRequestAtAnotherHead x t c pr) ex := by sorry

theorem KeepsPQ.tellStuckMergeState {t : Task} {row : Row} {r : Round} (h : KeepsPQ a x ex)
    (hrow : RowHeld a x row) :
    KeepsPQ a (tellStuckMergeState x t row r) ex := by sorry

theorem KeepsPQ.openRound {ti : Nat} {w : StepRecord} (h : KeepsPQ a x ex) : KeepsPQ a (openRound x ti w) ex := by sorry

theorem KeepsPQ.stuckRound {t : Task} {row : Row} {before r : Round} (h : KeepsPQ a x ex) (hrow : RowHeld a x row) :
    KeepsPQ a (stuckRound x t row before r) ex := by sorry

theorem KeepsPQ.tellLateReview {ti : Nat} {entry : Int64} {c : Handoff} {row : Row} (h : KeepsPQ a x ex) :
    KeepsPQ a (tellLateReview x ti entry c row) ex := by sorry

theorem KeepsPQ.mergerCompleted {r : Report} {entry : Run} (h : KeepsPQ a x ex) :
    KeepsPQ a (mergerCompleted x r entry) ex := by sorry

theorem KeepsPQ.endMergeRun {r : OpenRun} (h : KeepsPQ a x ex) : KeepsPQ a (endMergeRun x r) ex := by sorry

end

/-! ### The lines `a` holds: the merges are the merger's -/

section
variable {a x : Stepping} {ex : List String}

/-- A task of a stepping the walk reaches has the line of a task of `a`. -/
theorem KeepsPQ.line_of (h : KeepsPQ a x ex) {u : Task} (hu : u ∈ x.s.tasks) : ∃ v ∈ a.s.tasks, v.line = u.line := by sorry

/-- A task of a stepping the walk reaches, or the default task, holds the line facts `MergeRoles` reads. -/
theorem KeepsPQ.lineFacts (h : KeepsPQ a x ex) (i : Nat) :
    (∀ st ∈ (x.s.tasks.getD i default).line, st.phase = Merging → st.role = Merger ∧ st.attests = false) ∧
      ((x.s.tasks.getD i default).line.getD 0 default).phase ≠ Merging ∧
      (x.s.tasks.getD i default).line.length < 2 ^ 62 := by sorry

/-- The step at the first attesting place of a line `MergeRoles` reads is not a merge. -/
theorem phase_firstAttesting {u : Task}
    (h : (∀ st ∈ u.line, st.phase = Merging → st.role = Merger ∧ st.attests = false) ∧
      (u.line.getD 0 default).phase ≠ Merging ∧ u.line.length < 2 ^ 62) :
    (stepAt u (firstAttesting u)).1.phase ≠ Merging := by sorry

end

/-! ### The tasks the copy writes not running at a merge -/

section
variable {a x : Stepping} {ex : List String}

theorem KeepsPQ.holdRetro {ti : Nat} {t : Task} {hold : RetroHold} {n : Notice} (h : KeepsPQ a x ex)
    (ht : TaskPN a.s ti t) : KeepsPQ a (holdRetro x ti t hold n) ex := by sorry

theorem KeepsPQ.awaitChildren {ti : Nat} {t : Task} {mb : Bool} {c : Handoff} {n : Notice} (h : KeepsPQ a x ex)
    (ht : TaskPN a.s ti t) : KeepsPQ a (awaitChildren x ti t mb c n) ex := by sorry

/-- One pass of the settle's finish makes only a passed task done (`SettleAttest.finishPass_tasks`): it keeps the rows
and makes no task run. -/
theorem KeepsPQ.finishPass (h : KeepsPQ a x ex) : KeepsPQ a (finishPass x) ex := by sorry

theorem KeepsPQ.finishRounds : ∀ {n : Nat} {x : Stepping}, KeepsPQ a x ex →
    KeepsPQ a (Workflow.finishRounds n x) ex
  := by sorry

theorem KeepsPQ.finishAttested (h : KeepsPQ a x ex) : KeepsPQ a (Workflow.finishAttested x) ex := by sorry

/-- The merge's gate: the finish, then the read of its task where that task is not on main
(`SettleAttest.mergeAttested_reads`). -/
theorem KeepsPQ.mergeAttested {ti : Nat} (h : KeepsPQ a x ex) : KeepsPQP a ex (mergeAttested x ti) := by sorry

/-- `passAttested`'s second part, through its closed form (`SettleFrame.passGate_eq`). -/
theorem KeepsPQ.passGate {j : Nat} {ls : Bool} {t : Task} {ch : Bool} (h : KeepsPQ a x ex)
    (ht : TaskPN a.s j t) (hD : a.s.pullRequest.state = "" → t.id ∉ ex → ¬ MergerDone x.s t) :
    KeepsPQ a (SettleFrame.passGate x j ls t ch).2 ex := by sorry

theorem KeepsPQ.passAttested {ti : Nat} (h : KeepsPQ a x ex) : KeepsPQP a ex (passAttested x ti) := by sorry

end

/-! ### The entry of a task the walk moved (`enter`): its row written afresh -/

theorem stands_bind {α : Type} (x : Id α) (f : α → Id (Row × Bool))
    (h : ∀ a, (f a).run.2 = true) : (x >>= f).run.2 = true := by sorry

/-- An entry's row stands where a row of its key stands (`enteredRow`: every answer is `kept` or `kept || _`). -/
theorem enteredRow_stands_of_found {s : State} {t : Task} {step : LineStep}
    (h : (rowOf s.rows t.id t.«at» step.role).2 = true) : (enteredRow s t step).2 = true := by sorry

/-- `rowsIf` as `enter` and `enterReady` read once unfolded. -/
theorem rowsIf_ite (X : Stepping) (t : Task) (step : LineStep) :
    (if (enteredRow X.s t step).2 = true then { X with s.rows := putRow X.s.rows (enteredRow X.s t step).1 } else X) =
      Rows.EnterExact.rowsIf X t step := by sorry

theorem rowsIf_tasks (X : Stepping) (t : Task) (step : LineStep) :
    (Rows.EnterExact.rowsIf X t step).s.tasks = X.s.tasks := by sorry

section
variable {a x : Stepping} {ex : List String}

/-- The task of an id in a stepping the walk reaches is the one `taskIndex` finds. -/
theorem KeepsPQ.taskOfId (h : KeepsPQ a x ex) {e : String} {u : Task} (hu : u ∈ x.s.tasks) (hid : u.id = e) :
    u = x.s.tasks.getD (taskIndex x.s.tasks e).1 default := by sorry

/-- **The row an entry writes** (`rowsIf`, `enteredRow`): the step's row at the entered task's place, afresh, or none
where none stands; either way the merger's row at a merge step has no completion, so the entered task, every task of
id `e`, is not `MergerDone`, and the walk has it back. -/
theorem KeepsPQ.rowsIf {e : String} {T : Task} {step : LineStep} (h : KeepsPQ a x (e :: ex))
    (hT : ∀ u ∈ x.s.tasks, u.id = e → u = T) (hs : step = (stepAt T T.«at»).1) :
    KeepsPQ a (Rows.EnterExact.rowsIf x T step) ex := by sorry

theorem KeepsPQ.takeMerge {t : Task} {step : LineStep} {claim : String} {n : Notice} (h : KeepsPQ a x ex)
    (ht : EnterPN a t) : KeepsPQ a (takeMerge x t step claim n) ex := by sorry

/-- A task of the id written at the index of that id is the written one, where the ids stay distinct. -/
theorem putTask_id_eq {L : List Task} {u v : Task} {e : String}
    (hN : ((putTask L (taskIndex L e).1 u).map (·.id)).Nodup) (hu : u.id = e)
    (hv : v ∈ putTask L (taskIndex L e).1 u) (hve : v.id = e) : v = u := by sorry

theorem rows_waitAgent {x : Stepping} {t : Task} {step : LineStep} {start : Owe} {since : Core.Time} :
    (Workflow.waitAgent x t step start since).s.rows = x.s.rows := by sorry

/-- `waitAgent` writes the task it enters with its wait, as the walk read it where its id is not excepted. -/
theorem KeepsPQ.waitAgent {t : Task} {step : LineStep} {start : Owe} {since : Core.Time} (h : KeepsPQ a x ex)
    (ht : EnterPN a t) (hD : a.s.pullRequest.state = "" → t.id ∉ ex → ¬ MergerDone x.s t) :
    KeepsPQ a (Workflow.waitAgent x t step start since) ex := by sorry

theorem KeepsPQ.enterReady {t : Task} {step : LineStep} {claim reason : String} {mb fromAgent : Bool}
    {c : Handoff} {n : Notice} {failed : FailedInput} (h : KeepsPQ a x ex) (ht : EnterPN a t) :
    KeepsPQ a (enterReady x t step claim mb c reason n fromAgent failed) ex := by sorry

/-- `enterReady` of a task the walk moved, from a stepping whose every task of the moved id is the entered one: its
row written afresh (`KeepsPQ.rowsIf`), the walk has the id back. -/
theorem KeepsPQ.enterReadyEntered {e : String} {T : Task} {step : LineStep} {claim reason : String} {mb : Bool}
    {c : Handoff} {n : Notice} {failed : FailedInput} (h : KeepsPQ a x (e :: ex))
    (hT : ∀ u ∈ x.s.tasks, u.id = e → u = T) (hs : step = (stepAt T T.«at»).1) (ht : EnterPN a T) :
    KeepsPQ a (Workflow.enterReady x T step claim mb c reason n false failed) ex := by sorry

/-- `holdsStart` of a task whose id the walk excepts: its write of the task keeps the exception. -/
theorem KeepsPQ.holdsStartX {t : Task} {mb : Bool} {c : Handoff} {n : Notice} (h : KeepsPQ a x (t.id :: ex))
    (ht : EnterPN a t) : KeepsPQP a (t.id :: ex) (Workflow.holdsStart x t mb c n) := by sorry

/-- `holdsStart` of a task the walk reads as not `MergerDone`: a hold writes it in a state that does not run, and the
clear of its retro notices writes it with its id, place, state and line. -/
theorem KeepsPQ.holdsStart {t : Task} {mb : Bool} {c : Handoff} {n : Notice} (h : KeepsPQ a x ex)
    (ht : EnterPN a t) (hD : a.s.pullRequest.state = "" → t.id ∉ ex → ¬ MergerDone x.s t) :
    KeepsPQP a ex (Workflow.holdsStart x t mb c n) := by sorry

/-- What `holdsStart` answers: a hold of the task, by `holdRetro` or `awaitChildren`, or none, with the task's retro
notices cleared or not. -/
theorem holdsStart_cases (x : Stepping) (t : Task) (mb : Bool) (c : Handoff) (n : Notice) :
    ((holdsStart x t mb c n).1 = true ∧
      ((∃ hold, (holdsStart x t mb c n).2 = holdRetro x (taskIndex x.s.tasks t.id).1 t hold n) ∨
        (holdsStart x t mb c n).2 = awaitChildren x (taskIndex x.s.tasks t.id).1 t mb c n)) ∨
    (holdsStart x t mb c n).1 = false := by sorry

/-- `holdRetro` and `awaitChildren` write the task they hold, of its id, in a state that does not run. -/
theorem holdRetro_held (x : Stepping) (ti : Nat) (t : Task) (hold : RetroHold) (n : Notice) :
    ∃ u : Task, u.id = t.id ∧ u.state ≠ TaskRunning ∧ (holdRetro x ti t hold n).s.tasks = putTask x.s.tasks ti u := by sorry

theorem awaitChildren_held (x : Stepping) (ti : Nat) (t : Task) (mb : Bool) (c : Handoff) (n : Notice) :
    ∃ u : Task, u.id = t.id ∧ u.state ≠ TaskRunning ∧
      (awaitChildren x ti t mb c n).s.tasks = putTask x.s.tasks ti u := by sorry

/-- **The entry of a task the walk moved** (`enter`): a hold writes it in a state that does not run, an acceptance
steps no merge, and the other entries write its row afresh (`KeepsPQ.rowsIf`): the walk has its id back. -/
theorem KeepsPQ.enter {t : Task} {mb : Bool} {c : Handoff} {r : String} {n : Notice} (h : KeepsPQ a x (t.id :: ex))
    (ht : EnterPN a t) : KeepsPQ a (Workflow.enter x t mb c r n) ex := by sorry

/-! ### The moves: each writes its task where it moves, then enters it (`KeepsPQ.enter`) -/

theorem KeepsPQ.moveOn {ti : Nat} {c : Handoff} {n : Notice} {w : StepRecord} (h : KeepsPQ a x ex) :
    KeepsPQ a (Workflow.moveOn x ti c n w) ex := by sorry

theorem KeepsPQ.releaseHeldRetro (h : KeepsPQ a x ex) : KeepsPQ a (Workflow.releaseHeldRetro x) ex := by sorry

/-- The return of a task to its last implementing place (`returnMoved`, `ProofsReturn.lean`): written there running,
then entered. -/
theorem KeepsPQ.returnMoved {id : String} {why : FailedInput} (h : KeepsPQ a x ex) :
    KeepsPQ a (_root_.ProgressLine.Workflow.returnMoved x id why) ex := by sorry

theorem KeepsPQ.returnInputStep {t : Task} {row : Row} {carried : Handoff} {id : String} (h : KeepsPQ a x ex) :
    KeepsPQ a (_root_.ProgressLine.Workflow.returnInputStep x t row carried id) ex := by sorry

/-- The return of attested work, through its trace (`returnAttested_input_trace`, `ProofsReturn.lean`), as
`KeepsPN.returnAttested` walks it. -/
theorem KeepsPQ.returnAttested {ti : Nat} {c : Handoff} (h : KeepsPQ a x ex) :
    KeepsPQP a ex (Workflow.returnAttested x ti c) := by sorry

theorem KeepsPQ.returnWork {ti : Nat} {rt : Int64} {c : Handoff} {reason : String} {n : Notice} {w : StepRecord}
    (h : KeepsPQ a x ex) (hti : ti < x.s.tasks.length) : KeepsPQ a (Workflow.returnWork x ti rt c reason n w) ex := by sorry

theorem KeepsPQ.returnInput {id : String} {place : Int64} {why : FailedInput} {carried : Handoff}
    (h : KeepsPQ a x ex) : KeepsPQ a (Workflow.returnInput x id place why carried) ex := by sorry

theorem KeepsPQ.returnInputs {ids : List String} {base : FailedInput} {carried : Handoff} (h : KeepsPQ a x ex) :
    KeepsPQ a (Workflow.returnInputs x ids base carried) ex := by sorry

/-! ### The settle -/

/-- A stepping that keeps the tasks, the rows and the pull request of one the walk reaches. -/
theorem KeepsPQ.of_same {y : Stepping} (h : KeepsPQ a x ex) (ht : y.s.tasks = x.s.tasks) (hr : y.s.rows = x.s.rows)
    (hp : y.s.pullRequest = x.s.pullRequest) : KeepsPQ a y ex := by sorry

theorem KeepsPQ.weaken {e : String} (h : KeepsPQ a x ex) : KeepsPQ a x (e :: ex) := by sorry

/-- A rejoin writes its task running at its first attesting step, which is no merge (`phase_firstAttesting`). -/
theorem KeepsPQ.rejoinAttester {ti : Nat} (h : KeepsPQ a x ex) : KeepsPQ a (Workflow.rejoinAttester x ti) ex := by sorry

/-- A review entered again: its task written with its wait ended, then entered. -/
theorem KeepsPQ.reenterReview {ti : Nat} (h : KeepsPQ a x ex) : KeepsPQ a (Workflow.reenterReview x ti) ex := by sorry

theorem KeepsPQ.settlePass (h : KeepsPQ a x ex) : KeepsPQ a (Workflow.settlePass x) ex := by sorry

/-- The settle of the attestations, its pass repeated until a pass changes nothing, keeps the walk as each pass. -/
theorem KeepsPQ.settleAttestations (h : KeepsPQ a x ex) : KeepsPQ a (Workflow.settleAttestations x) ex := by sorry

/-- The settle's last pass returns or rejoins tasks. -/
theorem KeepsPQ.returnLacking (h : KeepsPQ a x ex) : KeepsPQ a (Workflow.returnLacking x) ex := by sorry

theorem KeepsPQ.atMergePull {t : Task} {pr : PullRequest} (h : KeepsPQ a x ex) (ht : EnterPN a t) :
    KeepsPQ a (Workflow.atMergePull x t pr) ex := by sorry

/-! ### The writers of evidence and the review round -/

theorem joinedOf_at (u : Task) (r : Report) : (joinedOf u r).«at» = u.«at» ∧ (joinedOf u r).id = u.id ∧
    (joinedOf u r).line = u.line := by sorry

theorem KeepsPQ.keepEvidence {kept : List Attestation} (h : KeepsPQ a x ex) :
    KeepsPQ a (_root_.ProgressLine.Workflow.keepEvidence x kept) ex := by sorry

/-- A report's evidence: its rows kept, and its task's joins read where the report read a head (`joinedOf`), of the
task's id, place, state and line. -/
theorem KeepsPQ.keepAttestations {ti : Nat} {r : Report} {kept : List Attestation} (h : KeepsPQ a x ex) :
    KeepsPQ a (Workflow.keepAttestations x ti r kept) ex := by sorry

theorem KeepsPQ.rejectedAttestation {t : Task} {row : Row} (h : KeepsPQ a x ex) :
    KeepsPQP a ex (Workflow.rejectedAttestation x t row) := by sorry

theorem KeepsPQ.approveAttestation {t : Task} {row : Row} (h : KeepsPQ a x ex) :
    KeepsPQP a ex (Workflow.approveAttestation x t row) := by sorry

theorem KeepsPQ.tellRejection {t : Task} {row : Row} {other : Nat} (h : KeepsPQ a x ex) :
    KeepsPQ a (Workflow.tellRejection x t row other) ex := by sorry

/-- A reviewer's round: its approval or rejection writes evidence alone, then the move or the return keeps the walk; a
stuck round writes no task, and reads the row it is given (`RowHeld`). -/
theorem KeepsPQ.settleRound {ti : Nat} {row : Row} {before : Round} {at' : Core.Time} {c : Handoff} {n : Notice}
    {w : StepRecord} (h : KeepsPQ a x ex) (hti : ti < x.s.tasks.length) (hrow : RowHeld a x row) :
    KeepsPQ a (Workflow.settleRound x ti row before at' c n w) ex := by sorry

end

end Workflow



end ProgressLine
