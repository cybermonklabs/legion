import Cores.ProgressLine.Workflow.DoneOnlyStep
import Cores.ProgressLine.Workflow.Progress

namespace ProgressLine
open _root_.Workflow

/-!
# A passed task does not merge (`PassedNoMerge`, INFRA-6532)

`PassedNoMerge s`: no task of `s` that passed has a merge on its line. The copy makes a task passed in one place, the
move past its line's end, through `doneState` (`Attest.lean`), which gives done, not passed, to a task that merges: the
core's move on (`moveOn`, `Step.lean`) and the engine's (`engineTransition`, `ReviewHandler.lean`). The engine's own
move to passed asks `merges t = false` (`EngineWrite.engineMove`); every other write keeps each task's state and line,
or writes a state that is not passed.

The walk is `DoneOnlyWalk.lean`'s, for a passed task in place of a done one. `KeepsPN a b`: `b` keeps `a`'s task count,
each task's shape (`DoneOnly.shape`: its id, needs and line), and holds a task passed only where `a` holds it passed or
it does not merge (`TaskPN`). Every function of the copy keeps it (`KeepsPN.f` for each function `f`, through its body
by `kp_step`), so every core event does (`step_passedNoMerge`), from a state whose task ids are distinct.

The corollary (`ProgressPassedNoMerge`'s last section): a state that keeps `PassedNoMerge` holds no passed merge task
(`no_passed_merge`), which the close's exclusion `MergeMissingAttestationHead` named; `Kept` carries it, so the
exclusion is gone.
-/

namespace Workflow

set_option linter.unusedSimpArgs false

open DoneOnly

namespace Progress

/-- **The invariant.** A passed task does not merge. -/
def PassedNoMerge (s : State) : Prop :=
  ∀ t ∈ s.tasks, t.state = TaskPassed → merges t = false

end Progress

namespace PassedNoMerge

/-- `T`, written at index `i` of a stepping from `a`: `a`'s task there in shape, and passed only where `a`'s task there
is passed or `T` does not merge. -/
def TaskPN (a : State) (i : Nat) (T : Task) : Prop :=
  shape T = shape (a.tasks.getD i default) ∧
    (T.state = TaskPassed → (a.tasks.getD i default).state = TaskPassed ∨ merges T = false)

theorem TaskPN.congr {a : State} {i : Nat} {T T' : Task} (hT : TaskPN a i T) (hsh : shape T' = shape T)
    (hst : T'.state = T.state) : TaskPN a i T' := by
  refine ⟨hsh.trans hT.1, fun hp => ?_⟩
  rcases hT.2 (hst ▸ hp) with h | h
  · exact Or.inl h
  · exact Or.inr ((merges_shape hsh).trans h)

theorem TaskPN.notPassed {a : State} {i : Nat} {T T' : Task} (hT : TaskPN a i T) (hsh : shape T' = shape T)
    (hst : T'.state ≠ TaskPassed) : TaskPN a i T' :=
  ⟨hsh.trans hT.1, fun hp => absurd hp hst⟩

/-- The state a move past a task's line leaves (`doneState`): passed only where the task does not merge. -/
theorem TaskPN.doneState {a : State} {i : Nat} {T : Task} (y : State) (hT : TaskPN a i T) :
    TaskPN a i { T with state := Workflow.doneState y T } := by
  refine ⟨hT.1, fun hp => Or.inr ?_⟩
  unfold Workflow.doneState at hp
  dsimp only at hp
  show merges T = false
  cases hm : merges T
  · rfl
  · simp [hm] at hp
    exact absurd hp (by decide)

/-- A task of `T`'s shape whose state is `doneState` of `T`, whatever else it writes (the engine's move past the line
ends the wait too). -/
theorem TaskPN.doneStateOf {a : State} {i : Nat} {T T' : Task} {y : State} (hT : TaskPN a i T)
    (hsh : shape T' = shape T) (hst : T'.state = Workflow.doneState y T) : TaskPN a i T' := by
  refine ⟨hsh.trans hT.1, fun hp => Or.inr ?_⟩
  rw [hst] at hp
  unfold Workflow.doneState at hp
  rw [merges_shape hsh]
  cases hm : merges T
  · rfl
  · simp [hm] at hp
    exact absurd hp (by decide)

/-- A rejoined task (`SettleAttest.Rejoined`) runs: it is not passed. -/
theorem TaskPN.rejoined {a : State} {i : Nat} {T : Task} (hT : TaskPN a i T) :
    TaskPN a i (SettleAttest.Rejoined T) :=
  ⟨hT.1, fun hp => absurd hp (by dsimp only [SettleAttest.Rejoined]; decide)⟩

end PassedNoMerge

open PassedNoMerge

/-- `b` keeps `a`'s task count and shapes, and holds a task passed only as `TaskPN` says. -/
def KeepsPN (a b : Stepping) : Prop :=
  (a.s.tasks.map (·.id)).Nodup ∧ b.s.tasks.length = a.s.tasks.length ∧ ∀ i, TaskPN a.s i (b.s.tasks.getD i default)

/-- A task the stepping from `a` enters: `a`'s task of its id in shape, and passed only as `TaskPN` says. -/
abbrev EnterPN (a : Stepping) (t : Task) : Prop := TaskPN a.s (taskIndex a.s.tasks t.id).1 t

theorem KeepsPN.refl (a : Stepping) (hN : (a.s.tasks.map (·.id)).Nodup) : KeepsPN a a :=
  ⟨hN, rfl, fun _ => ⟨rfl, fun hp => Or.inl hp⟩⟩

theorem KeepsPN.task {a b : Stepping} (h : KeepsPN a b) (i : Nat) : TaskPN a.s i (b.s.tasks.getD i default) :=
  h.2.2 i

theorem KeepsPN.shapes {a b : Stepping} (h : KeepsPN a b) : b.s.tasks.map shape = a.s.tasks.map shape := by
  refine List.ext_getElem (by simp [h.2.1]) fun i h1 h2 => ?_
  have := (h.task i).1
  simp only [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem (by simpa using h1),
    List.getElem?_eq_getElem (by simpa using h2), Option.getD_some] at this
  simpa using this

theorem KeepsPN.ids {a b : Stepping} (h : KeepsPN a b) : b.s.tasks.map (·.id) = a.s.tasks.map (·.id) :=
  ids_of_shape h.shapes

theorem KeepsPN.index {a b : Stepping} (h : KeepsPN a b) (id : String) :
    taskIndex b.s.tasks id = taskIndex a.s.tasks id :=
  SettleAttest.taskIndex_ids h.ids id

theorem KeepsPN.nodup {a b : Stepping} (h : KeepsPN a b) : (b.s.tasks.map (·.id)).Nodup := by
  rw [h.ids]; exact h.1

/-- A record update that keeps the tasks. -/
theorem KeepsPN.mk {a x : Stepping} {S : State} {E : List Effect} {t : Core.Time} (h : KeepsPN a x)
    (ht : S.tasks = x.s.tasks) : KeepsPN a { s := S, effects := E, «at» := t } :=
  ⟨h.1, by rw [ht]; exact h.2.1, fun i => by rw [ht]; exact h.task i⟩

/-- A record update that writes one task `TaskPN` holds of. -/
theorem KeepsPN.put {a x : Stepping} {S : State} {E : List Effect} {t : Core.Time} {i : Nat} {T : Task}
    (h : KeepsPN a x) (ht : S.tasks = putTask x.s.tasks i T) (hT : TaskPN a.s i T) :
    KeepsPN a { s := S, effects := E, «at» := t } := by
  refine ⟨h.1, by rw [ht, putTask, List.length_set]; exact h.2.1, fun j => ?_⟩
  rw [ht, putTask]
  by_cases hij : i = j
  · subst hij
    by_cases hi : i < x.s.tasks.length
    · rw [List.getD_eq_getElem?_getD, List.getElem?_set_self hi, Option.getD_some]
      exact hT
    · rw [List.set_eq_of_length_le (by omega)]
      exact h.task i
  · rw [List.getD_eq_getElem?_getD, List.getElem?_set_ne hij, ← List.getD_eq_getElem?_getD]
    exact h.task j

/-- A task freshly read by its id from a stepping from `a` is entered as `EnterPN` reads it. -/
theorem KeepsPN.fresh_id {a x : Stepping} (h : KeepsPN a x) (id : String) :
    EnterPN a (x.s.tasks.getD (taskIndex x.s.tasks id).1 default) := by
  have hi := Rows.taskIndex_getD_self x.s.tasks id
  show TaskPN a.s (taskIndex a.s.tasks (x.s.tasks.getD (taskIndex x.s.tasks id).1 default).id).1 _
  rw [← h.index, hi]
  exact h.task _

/-- A task freshly read at an index of a stepping from `a` is entered as `EnterPN` reads it. -/
theorem KeepsPN.fresh_at {a x : Stepping} (h : KeepsPN a x) {ti : Nat} (hti : ti < x.s.tasks.length) :
    EnterPN a (x.s.tasks.getD ti default) := by
  show TaskPN a.s (taskIndex a.s.tasks (x.s.tasks.getD ti default).id).1 _
  rw [← h.index, Rows.taskIndex_nodup h.nodup hti]
  exact h.task ti

theorem EnterPN.congr {a : Stepping} {t t' : Task} (ht : EnterPN a t) (hsh : shape t' = shape t)
    (hst : t'.state = t.state) : EnterPN a t' := by
  show TaskPN a.s (taskIndex a.s.tasks t'.id).1 t'
  rw [(shape_eq hsh).1]
  exact TaskPN.congr ht hsh hst

theorem EnterPN.notPassed {a : Stepping} {t t' : Task} (ht : EnterPN a t) (hsh : shape t' = shape t)
    (hst : t'.state ≠ TaskPassed) : EnterPN a t' := by
  show TaskPN a.s (taskIndex a.s.tasks t'.id).1 t'
  rw [(shape_eq hsh).1]
  exact TaskPN.notPassed ht hsh hst

/-- A task read from one stepping from `a` at the index another finds for an id is entered as `EnterPN` reads it. -/
theorem EnterPN.fresh {a y z : Stepping} (hy : KeepsPN a y) (hz : KeepsPN a z) (id : String) :
    EnterPN a (y.s.tasks.getD (taskIndex z.s.tasks id).1 default) := by
  rw [hz.index, ← hy.index]
  exact KeepsPN.fresh_id hy id

/-- A task read from the reference at the index of an id is entered as `EnterPN` reads it. -/
theorem EnterPN.fresh_ref {s : State} {E : List Effect} {t : Core.Time} (hN : (s.tasks.map (·.id)).Nodup)
    (id : String) : EnterPN { s, effects := E, «at» := t } (s.tasks.getD (taskIndex s.tasks id).1 default) :=
  KeepsPN.fresh_id (KeepsPN.refl { s, effects := E, «at» := t } hN) id

/-! ### The functions that keep the tasks -/

theorem KeepsPN.emit {a x : Stepping} {f : Effect} (h : KeepsPN a x) : KeepsPN a (emit x f).2 := by
  rw [emit_eq]; exact KeepsPN.mk h rfl

theorem KeepsPN.spend {a x : Stepping} {r : Report} (h : KeepsPN a x) : KeepsPN a (spend x r) :=
  KeepsPN.mk h rfl

theorem KeepsPN.owe {a x : Stepping} {k : EffectKind} {o : Owe} (h : KeepsPN a x) : KeepsPN a (owe x k o) := by
  rw [owe_eq]; exact KeepsPN.mk h rfl

theorem KeepsPN.mootOwed {a x : Stepping} {m : Owed → Bool} {by_ : Core.Withdrawal} (h : KeepsPN a x) :
    KeepsPN a (mootOwed x m by_) := by
  rw [mootOwed_eq]; exact KeepsPN.mk h rfl

theorem KeepsPN.closeOwed {a x : Stepping} {m : Owed → Bool} {outcome : Core.Outcome} (h : KeepsPN a x) :
    KeepsPN a (closeOwed x m outcome) := by
  rw [closeOwed_eq]; exact KeepsPN.mk h rfl

theorem KeepsPN.tellEnded {a x : Stepping} {n : Notice} (h : KeepsPN a x) : KeepsPN a (tellEnded x n) := by
  unfold Workflow.tellEnded
  split
  · exact KeepsPN.emit h
  · exact h

theorem KeepsPN.forgetRunningAgent {a x : Stepping} {task : String} (h : KeepsPN a x) :
    KeepsPN a (forgetRunningAgent x task) := by
  obtain ⟨ra, hra⟩ := forgetRunningAgent_eq x task
  rw [hra]
  exact KeepsPN.mk h rfl

theorem KeepsPN.rememberRunningAgent {a x : Stepping} {t : Task} {step : LineStep} {claim : String}
    (h : KeepsPN a x) : KeepsPN a (rememberRunningAgent x t step claim) := by
  obtain ⟨ra, hra⟩ := rememberRunningAgent_eq x t step claim
  rw [hra]
  exact KeepsPN.mk h rfl

theorem KeepsPN.rememberHeldRetroAgent {a x : Stepping} {task : String} (h : KeepsPN a x) :
    KeepsPN a (rememberHeldRetroAgent x task) := by
  obtain ⟨ra, hra⟩ := rememberHeldRetroAgent_eq x task
  rw [hra]
  exact KeepsPN.mk h rfl

theorem KeepsPN.removeAgentWait {a x : Stepping} {i : Nat} (h : KeepsPN a x) :
    KeepsPN a (removeAgentWait x i) :=
  KeepsPN.mk h rfl

theorem KeepsPN.mootAgentWait {a x : Stepping} {i : Nat} {by_ : Core.Withdrawal} (h : KeepsPN a x) :
    KeepsPN a (mootAgentWait x i by_) := by
  unfold Workflow.mootAgentWait
  exact KeepsPN.removeAgentWait (KeepsPN.emit h)

theorem KeepsPN.setAgentWaitFailure {a x : Stepping} {episode : Core.EffectID} {failed : FailedInput}
    (h : KeepsPN a x) : KeepsPN a (setAgentWaitFailure x episode failed) := by
  rcases setAgentWaitFailure_spec x episode failed with he | ⟨j, w, -, -, he⟩
  · rw [he]; exact h
  · rw [he]; exact KeepsPN.mk h rfl

theorem KeepsPN.markAgentWait {a q : Stepping} {from_ : Nat} {id : String} {why : FailedInput}
    (h : KeepsPN a q) : KeepsPN a (markAgentWait q from_ id why) := by
  obtain ⟨ws, hws⟩ := markAgentWait_eq q from_ id why
  rw [hws]
  exact KeepsPN.mk h rfl

theorem KeepsPN.oweFailedFrom {a x : Stepping} {«from» : Nat} {id : String} {why : FailedInput}
    (h : KeepsPN a x) : KeepsPN a { x with effects := oweFailedFrom x.effects «from» id why } :=
  KeepsPN.mk h rfl

/-! ### Through the copy's `do` blocks -/

def KeepsPNP (a : Stepping) (p : Bool × Stepping) : Prop := KeepsPN a p.2

def KeepsPNStep (a : Stepping) : ForInStep Stepping → Prop
  | .yield y => KeepsPN a y
  | .done y => KeepsPN a y

def KeepsPNStepM (a : Stepping) {β : Type} : ForInStep (Stepping × β) → Prop
  | .yield z => KeepsPN a z.1
  | .done z => KeepsPN a z.1

def OptKeepsPN (a : Stepping) (o : Option (Bool × Stepping)) : Prop := ∀ r, o = some r → KeepsPNP a r

def OptKeepsPNStep (a : Stepping) {β : Type} : ForInStep (Option (Bool × Stepping) × β) → Prop
  | .yield z => OptKeepsPN a z.1
  | .done z => OptKeepsPN a z.1

theorem kp_ite {a x y : Stepping} {c : Prop} [Decidable c] (hx : KeepsPN a x) (hy : KeepsPN a y) :
    KeepsPN a (if c then x else y) := by
  split
  · exact hx
  · exact hy

theorem kp_bind {a : Stepping} {m : Id Stepping} {k : Stepping → Id Stepping} (hm : KeepsPN a m)
    (hk : ∀ y, KeepsPN a y → KeepsPN a (k y)) : KeepsPN a (m >>= k) := hk _ hm

theorem kpP_bind {a : Stepping} {m : Id Stepping} {k : Stepping → Id (Bool × Stepping)} (hm : KeepsPN a m)
    (hk : ∀ y, KeepsPN a y → KeepsPNP a (k y)) : KeepsPNP a (m >>= k : Id (Bool × Stepping)) := hk _ hm

theorem kp_pure {a x : Stepping} (h : KeepsPN a x) : KeepsPN a (Pure.pure x : Id Stepping) := h

theorem kp_run {a : Stepping} {x : Id Stepping} (h : KeepsPN a x) : KeepsPN a (Id.run x) := h

theorem kpP_run {a : Stepping} {x : Id (Bool × Stepping)} (h : KeepsPNP a x) : KeepsPNP a (Id.run x) := h

theorem kpP_pure {a x : Stepping} {b : Bool} (h : KeepsPN a x) :
    KeepsPNP a (Pure.pure (b, x) : Id (Bool × Stepping)) := h

theorem kpP_mk {a x : Stepping} {b : Bool} (h : KeepsPN a x) : KeepsPNP a (b, x) := h

theorem kpP_ite {a : Stepping} {x y : Id (Bool × Stepping)} {c : Prop} [Decidable c] (hx : KeepsPNP a x)
    (hy : KeepsPNP a y) : KeepsPNP a (if c then x else y) := by
  split
  · exact hx
  · exact hy

theorem kp_forIn {α : Type} {a init : Stepping} {l : List α} {f : α → Stepping → Id (ForInStep Stepping)}
    (h0 : KeepsPN a init) (hf : ∀ x ∈ l, ∀ y, KeepsPN a y → KeepsPNStep a (f x y)) :
    KeepsPN a (forIn l init f) := by
  induction l generalizing init with
  | nil => exact h0
  | cons x l ih =>
    rw [List.forIn_cons]
    have h1 := hf x List.mem_cons_self init h0
    generalize f x init = m at h1 ⊢
    cases m with
    | yield y => exact ih h1 fun b hb => hf b (List.mem_cons_of_mem _ hb)
    | done y => exact h1

theorem kp_forIn_range {a init : Stepping} {n : Nat} {f : Nat → Stepping → Id (ForInStep Stepping)}
    (h0 : KeepsPN a init) (hf : ∀ x, ∀ y, KeepsPN a y → KeepsPNStep a (f x y)) :
    KeepsPN a (forIn [:n] init f) := by
  rw [Std.Legacy.Range.forIn_eq_forIn_range']
  exact kp_forIn h0 fun x _ y hy => hf x y hy

theorem kp_forIn_fst {α β : Type} {a : Stepping} {init : Stepping × β} {l : List α}
    {f : α → Stepping × β → Id (ForInStep (Stepping × β))} (h0 : KeepsPN a init.1)
    (hf : ∀ x ∈ l, ∀ y : Stepping × β, KeepsPN a y.1 → KeepsPNStepM a (f x y)) :
    KeepsPN a (Id.run (forIn l init f)).1 := by
  induction l generalizing init with
  | nil => exact h0
  | cons x l ih =>
    rw [List.forIn_cons]
    have h1 := hf x List.mem_cons_self init h0
    generalize f x init = m at h1 ⊢
    cases m with
    | yield y => exact ih h1 fun b hb => hf b (List.mem_cons_of_mem _ hb)
    | done y => exact h1

theorem kp_bind_fst {β : Type} {a : Stepping} {m : Id (Stepping × β)} {k : Stepping × β → Id Stepping}
    (hm : KeepsPN a (Id.run m).1) (hk : ∀ y : Stepping × β, KeepsPN a y.1 → KeepsPN a (k y)) :
    KeepsPN a (m >>= k : Id Stepping) := hk _ hm

theorem kpStepM_yield {β : Type} {a x : Stepping} {b : β} (h : KeepsPN a x) :
    KeepsPNStepM a (Pure.pure (ForInStep.yield ⟨x, b⟩) : Id _) := h

theorem kpStepM_done {β : Type} {a x : Stepping} {b : β} (h : KeepsPN a x) :
    KeepsPNStepM a (Pure.pure (ForInStep.done ⟨x, b⟩) : Id _) := h

theorem kpStepM_yield_var {β : Type} {a : Stepping} {y : Stepping × β} (h : KeepsPN a y.1) :
    KeepsPNStepM a (Pure.pure (ForInStep.yield y) : Id _) := h

theorem kpStepM_done_var {β : Type} {a : Stepping} {y : Stepping × β} (h : KeepsPN a y.1) :
    KeepsPNStepM a (Pure.pure (ForInStep.done y) : Id _) := h

theorem kpStep_bind {a : Stepping} {m : Id Stepping} {k : Stepping → Id (ForInStep Stepping)}
    (hm : KeepsPN a m) (hk : ∀ y, KeepsPN a y → KeepsPNStep a (k y)) :
    KeepsPNStep a (m >>= k : Id (ForInStep Stepping)) := hk _ hm

theorem kpStep_yield {a y : Stepping} (h : KeepsPN a y) :
    KeepsPNStep a (Pure.pure (ForInStep.yield y) : Id _) := h

theorem kpStep_done {a y : Stepping} (h : KeepsPN a y) : KeepsPNStep a (Pure.pure (ForInStep.done y) : Id _) := h

theorem kpStep_ite {a : Stepping} {x y : Id (ForInStep Stepping)} {c : Prop} [Decidable c] (hx : KeepsPNStep a x)
    (hy : KeepsPNStep a y) : KeepsPNStep a (if c then x else y) := by
  split
  · exact hx
  · exact hy

theorem optKp_forIn {α β : Type} {a : Stepping} {init : Option (Bool × Stepping) × β} {l : List α}
    {f : α → Option (Bool × Stepping) × β → Id (ForInStep (Option (Bool × Stepping) × β))}
    (h0 : OptKeepsPN a init.1)
    (hf : ∀ x ∈ l, ∀ y : Option (Bool × Stepping) × β, OptKeepsPN a y.1 → OptKeepsPNStep a (f x y)) :
    OptKeepsPN a (Id.run (forIn l init f)).1 := by
  induction l generalizing init with
  | nil => exact h0
  | cons x l ih =>
    rw [List.forIn_cons]
    have h1 := hf x List.mem_cons_self init h0
    generalize f x init = m at h1 ⊢
    cases m with
    | yield y => exact ih h1 fun b hb => hf b (List.mem_cons_of_mem _ hb)
    | done y => exact h1

theorem kpP_bind_early {β : Type} {a : Stepping} {m : Id (Option (Bool × Stepping) × β)}
    {k : Option (Bool × Stepping) × β → Id (Bool × Stepping)} (hm : OptKeepsPN a (Id.run m).1)
    (hk : ∀ y : Option (Bool × Stepping) × β, OptKeepsPN a y.1 → KeepsPNP a (k y)) :
    KeepsPNP a (m >>= k : Id (Bool × Stepping)) := hk _ hm

theorem optKpStep_done {β : Type} {a x : Stepping} {b : Bool} {c : β} (h : KeepsPN a x) :
    OptKeepsPNStep a (Pure.pure (ForInStep.done (some (b, x), c)) : Id _) := by
  intro r hr
  cases hr
  exact h

theorem optKpStep_yield_none {β : Type} {a : Stepping} {c : β} :
    OptKeepsPNStep a (Pure.pure (ForInStep.yield (none, c)) : Id _) := by
  intro r hr
  cases hr

theorem optKpStep_yield_same {β : Type} {a : Stepping} {o : Option (Bool × Stepping)} {c : β}
    (h : OptKeepsPN a o) : OptKeepsPNStep a (Pure.pure (ForInStep.yield (o, c)) : Id _) := h

theorem optKp_some {a : Stepping} {o : Option (Bool × Stepping)} {r : Bool × Stepping} (h : OptKeepsPN a o)
    (hr : o = some r) : KeepsPNP a (Pure.pure r : Id (Bool × Stepping)) := h r hr

theorem optKp_none {a : Stepping} : OptKeepsPN a none := by
  intro r hr
  cases hr

/-! ### A list of tasks the walk reaches, where a write's stepping is not named -/

namespace PassedNoMerge

/-- `L` keeps `a`'s task count, and each task of it is as `TaskPN` says. -/
def ListPN (a : Stepping) (L : List Task) : Prop :=
  L.length = a.s.tasks.length ∧ ∀ j, TaskPN a.s j (L.getD j default)

end PassedNoMerge

theorem ListPN.task {a : Stepping} {L : List Task} (h : ListPN a L) (j : Nat) : TaskPN a.s j (L.getD j default) :=
  h.2 j

theorem listPN_of {a x : Stepping} (h : KeepsPN a x) : ListPN a x.s.tasks := ⟨h.2.1, h.2.2⟩

theorem listPN_put {a : Stepping} {L : List Task} {i : Nat} {T : Task} (h : ListPN a L) (hT : TaskPN a.s i T) :
    ListPN a (putTask L i T) := by
  refine ⟨by rw [putTask, List.length_set]; exact h.1, fun j => ?_⟩
  rw [putTask]
  by_cases hij : i = j
  · subst hij
    by_cases hi : i < L.length
    · rw [List.getD_eq_getElem?_getD, List.getElem?_set_self hi, Option.getD_some]
      exact hT
    · rw [List.set_eq_of_length_le (by omega)]
      exact h.2 i
  · rw [List.getD_eq_getElem?_getD, List.getElem?_set_ne hij, ← List.getD_eq_getElem?_getD]
    exact h.2 j

theorem KeepsPN.ref_nodup {a x : Stepping} (h : KeepsPN a x) : (a.s.tasks.map (·.id)).Nodup := h.1

theorem kp_of_list {a : Stepping} {S : State} {E : List Effect} {t : Core.Time} (hN : (a.s.tasks.map (·.id)).Nodup)
    (hL : ListPN a S.tasks) : KeepsPN a { s := S, effects := E, «at» := t } :=
  ⟨hN, hL.1, hL.2⟩

/-! ### An event's output, read against the walk's reference -/

/-- The state of an event's output keeps `a`'s task count, each task as `TaskPN` says. -/
def KeepsPNR (a : Stepping) (p : State × List Effect) : Prop := ListPN a p.1.tasks

theorem kpR_ite {a : Stepping} {x y : Id (State × List Effect)} {c : Prop} [Decidable c] (hx : KeepsPNR a x)
    (hy : KeepsPNR a y) : KeepsPNR a (if c then x else y) := by
  split
  · exact hx
  · exact hy

theorem kpR_bind {a : Stepping} {m : Id Stepping} {k : Stepping → Id (State × List Effect)} (hm : KeepsPN a m)
    (hk : ∀ y, KeepsPN a y → KeepsPNR a (k y)) : KeepsPNR a (m >>= k : Id (State × List Effect)) := hk _ hm

theorem kpR_bind_fst {β : Type} {a : Stepping} {m : Id (Stepping × β)} {k : Stepping × β → Id (State × List Effect)}
    (hm : KeepsPN a (Id.run m).1) (hk : ∀ y : Stepping × β, KeepsPN a y.1 → KeepsPNR a (k y)) :
    KeepsPNR a (m >>= k : Id (State × List Effect)) := hk _ hm

theorem kpR_run {a : Stepping} {x : Id (State × List Effect)} (h : KeepsPNR a x) : KeepsPNR a (Id.run x) := h

theorem kpR_pure {a : Stepping} {p : State × List Effect} (h : KeepsPNR a p) :
    KeepsPNR a (Pure.pure p : Id (State × List Effect)) := h

theorem kpR_mk {a x : Stepping} {l : List Effect} (h : KeepsPN a x) : KeepsPNR a (x.s, l) := listPN_of h

theorem kpR_same {a : Stepping} {l : List Effect} : KeepsPNR a (a.s, l) :=
  ⟨rfl, fun _ => ⟨rfl, fun hp => Or.inl hp⟩⟩

theorem kpR_state {a : Stepping} {e : State} {l : List Effect} (h : KeepsPN a ⟨e, [], 0⟩) : KeepsPNR a (e, l) :=
  listPN_of h

set_option hygiene false in
open Lean Elab Tactic Meta in
/-- One step of `KeepsPN`, `KeepsPNP`, `KeepsPNStep`, `KeepsPNStepM`, `OptKeepsPN` or `OptKeepsPNStep` by the head of
the term the goal names: `DoneOnlyWalk.kd_step`'s dispatch, with the lemma `KeepsPN.f` for each function `f` of the
copy, a record update by `KeepsPN.mk` or, where it writes a task, `KeepsPN.put`, and a task `TaskPN` reads where it is
read fresh from a stepping of the walk. -/
elab "kp_step" : tactic => withMainContext do
  let tgt := (← instantiateMVars (← getMainTarget)).consumeMData
  if tgt.isForall then
    evalTactic (← `(tactic| intros))
    return
  unless tgt.isApp do throwError "kp_step: no step for the goal {tgt}"
  let pred := tgt.getAppFn.constName?
  if pred == some ``_root_.ProgressLine.Workflow.PassedNoMerge.ListPN then
    let L := tgt.appArg!.consumeMData
    if L.isAppOf ``Workflow.putTask then
      evalTactic (← `(tactic| refine listPN_put ?_ ?_))
    else
      evalTactic (← `(tactic| first | exact listPN_of (by assumption) | dsimp only | refine listPN_of ?_))
    return
  if pred == some ``_root_.ProgressLine.Workflow.PassedNoMerge.TaskPN then
    let T := tgt.appArg!.consumeMData
    let env ← getEnv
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
        | (refine TaskPN.notPassed (KeepsPN.task ?_ _) rfl (by dsimp only; decide))
        | (refine TaskPN.doneState _ (KeepsPN.task ?_ _))
        | (refine TaskPN.doneStateOf (KeepsPN.task ?_ _) rfl rfl)
        | (refine TaskPN.congr (ListPN.task ?_ _) rfl rfl)
        | (refine TaskPN.notPassed (ListPN.task ?_ _) rfl (by dsimp only; decide))
        | (refine TaskPN.doneStateOf (ListPN.task ?_ _) rfl rfl)))
      return
    if hd == some ``_root_.ProgressLine.Workflow.SettleAttest.Rejoined then
      evalTactic (← `(tactic| first
        | refine TaskPN.rejoined (KeepsPN.task ?_ _)
        | refine TaskPN.rejoined (ListPN.task ?_ _)))
      return
    throwError "kp_step: no closer for {T}"
  if pred == some ``_root_.ProgressLine.Workflow.EnterPN then
    let T := tgt.appArg!.consumeMData
    let hd := T.getAppFn.constName?
    if hd == some ``List.getD then
      evalTactic (← `(tactic| first
        | refine EnterPN.fresh ?_ ?_ _
        | exact EnterPN.fresh_ref (by assumption) _))
      return
    if hd == some ``Workflow.Task.mk then
      evalTactic (← `(tactic| first
        | (refine EnterPN.congr (EnterPN.fresh ?_ ?_ _) rfl rfl)
        | (refine EnterPN.notPassed (EnterPN.fresh ?_ ?_ _) rfl (by dsimp only; decide))
        | (refine EnterPN.congr (EnterPN.fresh_ref (by assumption) _) rfl rfl)
        | (refine EnterPN.notPassed (EnterPN.fresh_ref (by assumption) _) rfl (by dsimp only; decide))))
      return
    throwError "kp_step: no closer for {T}"
  unless pred == some ``_root_.ProgressLine.Workflow.KeepsPN || pred == some ``_root_.ProgressLine.Workflow.KeepsPNP ||
      pred == some ``_root_.ProgressLine.Workflow.KeepsPNStep || pred == some ``_root_.ProgressLine.Workflow.KeepsPNStepM ||
      pred == some ``_root_.ProgressLine.Workflow.OptKeepsPN || pred == some ``_root_.ProgressLine.Workflow.OptKeepsPNStep ||
      pred == some ``_root_.ProgressLine.Workflow.KeepsPNR do
    throwError "kp_step: no step for the goal {tgt}"
  let x := tgt.appArg!.consumeMData
  if x.isFVar && pred != some ``_root_.ProgressLine.Workflow.KeepsPNR then
    evalTactic (← `(tactic| assumption))
    return
  if pred == some ``_root_.ProgressLine.Workflow.KeepsPN && tgt.appFn!.appArg!.consumeMData == x then
    evalTactic (← `(tactic| exact KeepsPN.refl _ (by assumption)))
    return
  if x.isLet then
    evalTactic (← `(tactic| dsimp only))
    return
  if pred == some ``_root_.ProgressLine.Workflow.KeepsPNR then
    let env ← getEnv
    let hd := x.getAppFn.constName?
    if hd == some ``ite then
      evalTactic (← `(tactic| first | apply kpR_ite | split))
    else if hd == some ``dite || (hd.map (isMatcherCore env)).getD false then
      evalTactic (← `(tactic| split))
    else if hd == some ``Bind.bind then
      evalTactic (← `(tactic| first | apply kpR_bind | apply kpR_bind_fst))
    else if hd == some ``Id.run then
      evalTactic (← `(tactic| apply kpR_run))
    else if hd == some ``Pure.pure then
      evalTactic (← `(tactic| apply kpR_pure))
    else if hd == some ``Prod.mk then
      let fst := (x.getArg! 2).consumeMData
      let isStepState := match fst with
        | .proj ``Workflow.Stepping 0 _ => true
        | _ => fst.isAppOfArity ``Workflow.Stepping.s 1
      if isStepState then evalTactic (← `(tactic| apply kpR_mk))
      else evalTactic (← `(tactic| first | exact kpR_same | apply kpR_state))
    else
      evalTactic (← `(tactic| first | exact kpR_same | dsimp only))
    return
  if pred == some ``_root_.ProgressLine.Workflow.OptKeepsPN then
    evalTactic (← `(tactic| first | exact optKp_none | apply optKp_forIn))
    return
  if pred == some ``_root_.ProgressLine.Workflow.KeepsPNStepM then
    let hd := x.getAppFn.constName?
    let y := if hd == some ``Pure.pure then x.appArg! else x
    match y.getAppFn.constName? with
    | some ``ForInStep.done =>
      evalTactic (← `(tactic| first | (apply kpStepM_done_var; assumption) | apply kpStepM_done))
    | some ``ForInStep.yield =>
      evalTactic (← `(tactic| first | (apply kpStepM_yield_var; assumption) | apply kpStepM_yield))
    | _ => evalTactic (← `(tactic| split))
    return
  if pred == some ``_root_.ProgressLine.Workflow.OptKeepsPNStep then
    let y := x.appArg!
    match y.getAppFn.constName? with
    | some ``ForInStep.done => evalTactic (← `(tactic| apply optKpStep_done))
    | some ``ForInStep.yield =>
      evalTactic (← `(tactic| first | exact optKpStep_yield_none | apply optKpStep_yield_same))
    | _ => evalTactic (← `(tactic| split))
    return
  let n := match x with
    | .proj ``Prod 1 _ => some ``Prod.snd
    | _ => x.getAppFn.constName?
  let env ← getEnv
  let t ← (match n with
    | some ``ite =>
      if pred == some ``_root_.ProgressLine.Workflow.KeepsPN then `(tactic| first | split | apply kp_ite)
      else if pred == some ``_root_.ProgressLine.Workflow.KeepsPNP then `(tactic| first | split | apply kpP_ite)
      else if pred == some ``_root_.ProgressLine.Workflow.KeepsPNStep then `(tactic| first | split | apply kpStep_ite)
      else `(tactic| split)
    | some ``dite => `(tactic| split)
    | some c =>
      if isMatcherCore env c then `(tactic| split)
      else if c == ``Bind.bind then
        if pred == some ``_root_.ProgressLine.Workflow.KeepsPNP then `(tactic| first | apply kpP_bind | apply kpP_bind_early)
        else if pred == some ``_root_.ProgressLine.Workflow.KeepsPNStep then `(tactic| apply kpStep_bind)
        else `(tactic| first | apply kp_bind | apply kp_bind_fst)
      else if c == ``ForIn.forIn then `(tactic| first | apply kp_forIn | apply kp_forIn_range)
      else if c == ``Prod.fst then
        if x.appArg!.isFVar then `(tactic| assumption)
        else if x.appArg!.isAppOf ``Prod.mk then `(tactic| dsimp only)
        else `(tactic| apply kp_forIn_fst)
      else if c == ``Id.run then
        if pred == some ``_root_.ProgressLine.Workflow.KeepsPNP then `(tactic| apply kpP_run) else `(tactic| apply kp_run)
      else if c == ``Pure.pure then
        if pred == some ``_root_.ProgressLine.Workflow.KeepsPNStep then
          match x.appArg!.getAppFn.constName? with
          | some ``ForInStep.yield => `(tactic| apply kpStep_yield)
          | _ => `(tactic| apply kpStep_done)
        else if pred == some ``_root_.ProgressLine.Workflow.KeepsPNP then
          if x.appArg!.isFVar then `(tactic| (apply optKp_some <;> assumption)) else `(tactic| apply kpP_pure)
        else `(tactic| apply kp_pure)
      else if c == ``Prod.mk then `(tactic| apply kpP_mk)
      else if c == ``Prod.snd then do
        let inner := match x with
          | .proj _ _ e => e
          | _ => x.appArg!
        match inner.getAppFn.constName? with
        | some ``Workflow.emit => `(tactic| refine KeepsPN.emit ?_)
        | some c' =>
          let nm := Name.str `ProgressLine.Workflow.KeepsPN c'.componentsRev.head!.toString
          unless env.contains nm do throwError "kp_step: no lemma {nm}"
          let lemma := mkIdent nm
          `(tactic| (show KeepsPNP _ _; apply $lemma))
        | none => throwError "kp_step: no step for {x}"
      else if c == ``Workflow.Stepping.mk then
        `(tactic| first
          | refine KeepsPN.mk ?_ rfl
          | refine KeepsPN.put ?_ rfl ?_
          | exact KeepsPN.mk (KeepsPN.refl _ (by assumption)) rfl
          | refine KeepsPN.put (KeepsPN.refl _ (by assumption)) rfl ?_
          | refine kp_of_list (KeepsPN.ref_nodup (by assumption)) ?_)
      else do
        let nm := Name.str `ProgressLine.Workflow.KeepsPN c.componentsRev.head!.toString
        unless env.contains nm do throwError "kp_step: no lemma {nm}"
        let lemma := mkIdent nm
        `(tactic| apply $lemma)
    | none => throwError "kp_step: no step for {x}" : TacticM (TSyntax `tactic))
  evalTactic t

/-! ### The functions of the copy, through their bodies -/

theorem KeepsPN.mootAgentTask {a x : Stepping} {task : String} {by_ : Core.Withdrawal} (h : KeepsPN a x) :
    KeepsPN a (mootAgentTask x task by_) := by
  ok_unfold [Workflow.mootAgentTask]
  repeat' kp_step

theorem KeepsPN.tellInputHead {a x : Stepping} {input source verdict head : String} (h : KeepsPN a x) :
    KeepsPN a (tellInputHead x input source verdict head) := by
  ok_unfold [Workflow.tellInputHead]
  repeat' kp_step

theorem KeepsPN.queueAttestationRead {a x : Stepping} {s' : State} {t : Task} (h : KeepsPN a x) :
    KeepsPN a (queueAttestationRead x s' t) := by
  ok_unfold [Workflow.queueAttestationRead]
  repeat' kp_step

theorem KeepsPN.waitAttestation {a x : Stepping} {ti : Nat} (h : KeepsPN a x) :
    KeepsPN a (waitAttestation x ti) := by
  ok_unfold [Workflow.waitAttestation]
  repeat' kp_step

theorem KeepsPN.rejoinAttester {a x : Stepping} {ti : Nat} (h : KeepsPN a x) :
    KeepsPN a (rejoinAttester x ti) := by
  ok_unfold [Workflow.rejoinAttester]
  repeat' kp_step

theorem KeepsPN.joinCarried {a x : Stepping} (h : KeepsPN a x) : KeepsPN a (joinCarried x) := by
  ok_unfold [Workflow.joinCarried]
  repeat' kp_step

theorem KeepsPN.endOverRuns {a x : Stepping} {starting : Option StartPlace} (h : KeepsPN a x) :
    KeepsPN a (endOverRuns x starting) := by
  ok_unfold [Workflow.endOverRuns]
  repeat' kp_step

theorem KeepsPN.tellPullRequestAtAnotherHead {a x : Stepping} {t : Task} {c : String} {pr : PullRequest}
    (h : KeepsPN a x) : KeepsPN a (tellPullRequestAtAnotherHead x t c pr) := by
  ok_unfold [Workflow.tellPullRequestAtAnotherHead]
  repeat' kp_step

theorem KeepsPN.tellStuckMergeState {a x : Stepping} {t : Task} {row : Row} {r : Round} (h : KeepsPN a x) :
    KeepsPN a (tellStuckMergeState x t row r) := by
  ok_unfold [Workflow.tellStuckMergeState]
  repeat' kp_step

theorem KeepsPN.openRound {a x : Stepping} {ti : Nat} {w : StepRecord} (h : KeepsPN a x) :
    KeepsPN a (openRound x ti w) := by
  ok_unfold [Workflow.openRound]
  repeat' kp_step

theorem KeepsPN.stuckRound {a x : Stepping} {t : Task} {row : Row} {before r : Round} (h : KeepsPN a x) :
    KeepsPN a (stuckRound x t row before r) := by
  ok_unfold [Workflow.stuckRound]
  repeat' kp_step

theorem KeepsPN.holdRetro {a x : Stepping} {ti : Nat} {t : Task} {hold : RetroHold} {n : Notice}
    (h : KeepsPN a x) (ht : TaskPN a.s ti t) : KeepsPN a (holdRetro x ti t hold n) := by
  ok_unfold [Workflow.holdRetro]
  repeat' kp_step
  all_goals first
    | exact TaskPN.notPassed ht rfl (by dsimp only; decide)
    | (split <;> exact TaskPN.notPassed ht rfl (by dsimp only; decide))

theorem KeepsPN.awaitChildren {a x : Stepping} {ti : Nat} {t : Task} {mb : Bool} {c : Handoff} {n : Notice}
    (h : KeepsPN a x) (ht : TaskPN a.s ti t) : KeepsPN a (awaitChildren x ti t mb c n) := by
  ok_unfold [Workflow.awaitChildren]
  repeat' kp_step
  all_goals exact TaskPN.notPassed ht rfl (by dsimp only; decide)

theorem KeepsPN.holdsStart {a x : Stepping} {t : Task} {mb : Bool} {c : Handoff} {n : Notice}
    (h : KeepsPN a x) (ht : EnterPN a t) : KeepsPNP a (holdsStart x t mb c n) := by
  have hti : TaskPN a.s (taskIndex x.s.tasks t.id).1 t := by rw [h.index]; exact ht
  show KeepsPNP a _
  ok_unfold [Workflow.holdsStart]
  repeat' kp_step
  all_goals first
    | exact hti
    | exact TaskPN.congr hti rfl rfl

theorem KeepsPN.takeMerge {a x : Stepping} {t : Task} {step : LineStep} {claim : String} {n : Notice}
    (h : KeepsPN a x) (ht : EnterPN a t) : KeepsPN a (takeMerge x t step claim n) := by
  have hti : TaskPN a.s (taskIndex x.s.tasks t.id).1 t := by rw [h.index]; exact ht
  ok_unfold [Workflow.takeMerge]
  repeat' kp_step
  all_goals exact TaskPN.notPassed hti rfl (by dsimp only; decide)

theorem KeepsPN.waitAgent {a x : Stepping} {t : Task} {step : LineStep} {start : Owe} {since : Core.Time}
    (h : KeepsPN a x) (ht : EnterPN a t) : KeepsPN a (waitAgent x t step start since) := by
  ok_unfold [Workflow.waitAgent]
  repeat' kp_step
  all_goals (rw [(KeepsPN.emit (KeepsPN.mootAgentTask h)).index]; exact TaskPN.congr ht rfl rfl)

theorem KeepsPN.enterReady {a x : Stepping} {t : Task} {step : LineStep} {claim reason : String}
    {movedBack fromAgent : Bool} {carried : Handoff} {ended : Notice} {failed : FailedInput} (h : KeepsPN a x)
    (ht : EnterPN a t) : KeepsPN a (enterReady x t step claim movedBack carried reason ended fromAgent failed) := by
  ok_unfold [Workflow.enterReady]
  dsimp only
  repeat' kp_step
  all_goals exact ht

theorem KeepsPN.enter {a x : Stepping} {t : Task} {movedBack : Bool} {carried : Handoff} {reason : String}
    {ended : Notice} (h : KeepsPN a x) (ht : EnterPN a t) : KeepsPN a (enter x t movedBack carried reason ended) := by
  ok_unfold [Workflow.enter]
  repeat' kp_step
  all_goals first
    | (guard_target =ₛ EnterPN a t; exact ht)
    | exact KeepsPN.fresh_id (KeepsPN.holdsStart (KeepsPN.forgetRunningAgent h) ht) t.id

theorem kp_foldl {α : Type} {a init : Stepping} {l : List α} {f : Stepping → α → Stepping}
    (h0 : KeepsPN a init) (hf : ∀ y t, KeepsPN a y → KeepsPN a (f y t)) : KeepsPN a (l.foldl f init) := by
  induction l generalizing init with
  | nil => exact h0
  | cons t l ih => exact ih (hf _ _ h0)

/-- One pass of the settle's finish makes only a passed task done (`SettleAttest.finishPass_eq`, `finished`): it makes
no task passed. -/
theorem KeepsPN.finishPass {a x : Stepping} (h : KeepsPN a x) : KeepsPN a (finishPass x) := by
  have hT : KeepsPN a (SettleAttest.roundTells x) := by
    unfold SettleAttest.roundTells
    refine kp_foldl h fun y t hy => ?_
    split
    · exact hy
    · exact kp_foldl hy fun z e hz => by
        split
        · exact KeepsPN.tellInputHead hz
        · exact hz
  have hR : KeepsPN a (SettleAttest.roundReads x.s (SettleAttest.roundTells x)) := by
    unfold SettleAttest.roundReads
    refine kp_foldl hT fun y t hy => ?_
    split
    · exact hy
    · exact KeepsPN.queueAttestationRead hy
  rw [SettleAttest.finishPass_eq]
  unfold SettleAttest.roundWritten SettleAttest.roundOf
  refine ⟨h.1, by simp [h.2.1], fun i => ?_⟩
  dsimp only
  have hx := h.task i
  by_cases hi : i < x.s.tasks.length
  · rw [SettleAttest.getD_map_task _ _ hi]
    unfold SettleAttest.finished
    split
    · exact TaskPN.notPassed hx rfl (by dsimp only; decide)
    · exact hx
  · have e1 : (x.s.tasks.map (SettleAttest.finished { x.s with tasks := x.s.tasks })).getD i default =
        x.s.tasks.getD i default := by
      simp only [List.getD_eq_getElem?_getD, List.getElem?_map]
      rw [List.getElem?_eq_none (by omega)]
      rfl
    rw [e1]
    exact hx

theorem KeepsPN.finishRounds {a : Stepping} :
    ∀ {n : Nat} {x : Stepping}, KeepsPN a x → KeepsPN a (finishRounds n x)
  | 0, _, h => h
  | n + 1, x, h => by
    unfold Workflow.finishRounds
    have h1 := KeepsPN.finishPass h
    dsimp only
    split
    · exact h1
    · exact KeepsPN.finishRounds h1

theorem KeepsPN.finishAttested {a x : Stepping} (h : KeepsPN a x) : KeepsPN a (finishAttested x) :=
  KeepsPN.finishRounds h

/-- The merge's gate: the finish, then the read of its task where that task is not on main
(`SettleAttest.mergeAttested_reads`). -/
theorem KeepsPN.mergeAttested {a x : Stepping} {ti : Nat} (h : KeepsPN a x) :
    KeepsPNP a (mergeAttested x ti) := by
  show KeepsPN a (Workflow.mergeAttested x ti).2
  rw [SettleAttest.mergeAttested_reads]
  dsimp only
  split
  · exact KeepsPN.finishAttested h
  · exact KeepsPN.queueAttestationRead (KeepsPN.finishAttested h)

/-- `passAttested`'s second part, through its closed form (`SettleFrame.passGate_eq`). -/
theorem KeepsPN.passGate {a x : Stepping} {j : Nat} {ls : Bool} {t : Task} {ch : Bool} (h : KeepsPN a x)
    (ht : TaskPN a.s j t) : KeepsPN a (SettleFrame.passGate x j ls t ch).2 := by
  have hP : KeepsPN a { x with s.tasks := putTask x.s.tasks j t } := KeepsPN.put h rfl ht
  have hM : KeepsPN a (Workflow.mergeAttested { x with s.tasks := putTask x.s.tasks j t } j).2 :=
    KeepsPN.mergeAttested hP
  rw [SettleFrame.passGate_eq]
  generalize Workflow.mergeAttested { x with s.tasks := putTask x.s.tasks j t } j = R at hM ⊢
  split
  · split
    · exact KeepsPN.waitAttestation hM
    · split
      · exact KeepsPN.put hM rfl (TaskPN.congr (hM.task j) rfl rfl)
      · exact hM
  · split
    · exact KeepsPN.put h rfl (TaskPN.congr ht rfl rfl)
    · exact h

theorem KeepsPN.passAttested {a x : Stepping} {ti : Nat} (h : KeepsPN a x) :
    KeepsPNP a (passAttested x ti) := by
  show KeepsPN a (Workflow.passAttested x ti).2
  rw [SettleFrame.passAttested_eq, SettleFrame.recordThen_eq]
  exact KeepsPN.passGate h
    (TaskPN.congr (h.task ti) (passRecorded_shape x ti) (SettleFrame.passRecorded_state x ti))

theorem KeepsPN.moveOn {a x : Stepping} {ti : Nat} {c : Handoff} {n : Notice} {w : StepRecord}
    (h : KeepsPN a x) : KeepsPN a (moveOn x ti c n w) := by
  have hp : KeepsPN a (Workflow.passAttested x ti).2 := KeepsPN.passAttested h
  ok_unfold [Workflow.moveOn]
  repeat' kp_step
  all_goals
    rename_i hc
    by_cases hti : ti < (Workflow.passAttested x ti).2.s.tasks.length
    · exact EnterPN.congr (KeepsPN.fresh_at hp hti) rfl rfl
    · exfalso
      rw [getD_default_of_le (by omega)] at hc
      exact hc (by decide)

/-- A review entered again: its task written with its wait ended, then entered. -/
theorem KeepsPN.reenterReview {a x : Stepping} {ti : Nat} (h : KeepsPN a x) :
    KeepsPN a (reenterReview x ti) := by
  by_cases hc : taskIndex x.s.tasks (x.s.tasks.getD ti default).id = (ti, true) ∧
      (stepAt (x.s.tasks.getD ti default) (x.s.tasks.getD ti default).«at»).1.phase = Reviewing
  · rw [SettleFrame.reenterReview_of_index x ti hc.1 hc.2]
    have hti : ti < x.s.tasks.length := by
      have := SettleFrame.taskIndex_bound (l := x.s.tasks) (id := (x.s.tasks.getD ti default).id) (by rw [hc.1])
      rwa [hc.1] at this
    have hput : KeepsPN a
        { x with s.tasks := putTask x.s.tasks ti { x.s.tasks.getD ti default with wait := "" } } :=
      KeepsPN.put h rfl (TaskPN.congr (h.task ti) rfl rfl)
    exact KeepsPN.enter hput (EnterPN.congr (KeepsPN.fresh_at h hti) rfl rfl)
  · rw [SettleFrame.reenterReview_of_not x ti hc]
    exact h

/-- One failed input's return: its task written running at its last implementation step, then entered. -/
theorem KeepsPN.returnInputStep {a p : Stepping} {t : Task} {row : Row} {carried : Handoff} {id : String}
    (h : KeepsPN a p) : KeepsPN a (returnInputStep p t row carried id) := by
  unfold _root_.ProgressLine.Workflow.returnInputStep
  dsimp only
  split
  · exact h
  · have hs : (returnedInput p.s id).state ≠ TaskPassed := by simp only [returnedInput]; decide
    have hput : KeepsPN a
        { p with s.tasks := putTask p.s.tasks (taskIndex p.s.tasks id).1 (returnedInput p.s id) } :=
      KeepsPN.put h rfl (TaskPN.notPassed (h.task _) rfl hs)
    exact KeepsPN.markAgentWait (KeepsPN.oweFailedFrom
      (KeepsPN.enter hput (EnterPN.notPassed (KeepsPN.fresh_id h id) rfl hs)))

/-- The settle's return of a task: written running at its last implementation step, then entered. -/
theorem KeepsPN.returnMoved {a p : Stepping} {id : String} {why : FailedInput} (h : KeepsPN a p) :
    KeepsPN a (returnMoved p id why) := by
  unfold _root_.ProgressLine.Workflow.returnMoved
  dsimp only
  have hs : (returnedInput p.s id).state ≠ TaskPassed := by simp only [returnedInput]; decide
  have hput : KeepsPN a
      { p with s.tasks := putTask p.s.tasks (taskIndex p.s.tasks id).1 (returnedInput p.s id) } :=
    KeepsPN.put h rfl (TaskPN.notPassed (h.task _) rfl hs)
  exact KeepsPN.markAgentWait (KeepsPN.oweFailedFrom
    (KeepsPN.enter hput (EnterPN.notPassed (KeepsPN.fresh_id h id) rfl hs)))

/-- The settle's last pass returns or rejoins tasks, and makes none passed. -/
theorem KeepsPN.returnLacking {a x : Stepping} (h : KeepsPN a x) : KeepsPN a (returnLacking x) := by
  rw [returnLacking_eq]
  split
  · exact h
  · exact kp_forIn h fun t _ p hp => by
      show KeepsPN a (lackingStep x.s t p)
      unfold lackingStep
      split
      · exact KeepsPN.returnMoved hp
      · split
        · exact KeepsPN.rejoinAttester hp
        · exact hp

/-- The return of attested work, through its trace (`returnAttested_input_trace`, `ProofsReturn.lean`). -/
theorem KeepsPN.returnAttested {a x : Stepping} {ti : Nat} {c : Handoff} (h : KeepsPN a x) :
    KeepsPNP a (returnAttested x ti c) := by
  show KeepsPN a (Workflow.returnAttested x ti c).2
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
  refine forIn_inv (KeepsPN a) ?_ fun _ _ p hp => KeepsPN.returnInputStep hp
  unfold failedTells
  exact forIn_inv (KeepsPN a) (KeepsPN.waitAttestation h) fun _ _ p hp => KeepsPN.tellInputHead hp

theorem KeepsPN.returnWork {a x : Stepping} {ti : Nat} {rt : Int64} {c : Handoff} {reason : String}
    {n : Notice} {w : StepRecord} (h : KeepsPN a x) (hti : ti < x.s.tasks.length) :
    KeepsPN a (returnWork x ti rt c reason n w) := by
  have hr : KeepsPN a (Workflow.returnAttested x ti c).2 := KeepsPN.returnAttested h
  have hti' : ti < (Workflow.returnAttested x ti c).2.s.tasks.length := by rw [hr.2.1, ← h.2.1]; exact hti
  ok_unfold [Workflow.returnWork]
  repeat' kp_step
  all_goals exact EnterPN.congr (KeepsPN.fresh_at hr hti') rfl rfl

theorem KeepsPN.releaseHeldRetro {a x : Stepping} (h : KeepsPN a x) : KeepsPN a (releaseHeldRetro x) := by
  ok_unfold [Workflow.releaseHeldRetro]
  repeat' kp_step
  all_goals
    rename_i ti y hy hc _ _
    by_cases hti : ti < y.s.tasks.length
    · exact EnterPN.notPassed (KeepsPN.fresh_at hy hti) rfl (by dsimp only; decide)
    · exfalso
      rw [getD_default_of_le (by omega)] at hc
      exact hc (by decide)

theorem KeepsPN.settlePass {a x : Stepping} (h : KeepsPN a x) : KeepsPN a (settlePass x) := by
  ok_unfold [Workflow.settlePass]
  repeat' kp_step

/-- The settle of the attestations, its pass repeated until a pass changes nothing, makes no merge task passed, as
each pass. -/
theorem KeepsPN.settleAttestations {a x : Stepping} (h : KeepsPN a x) :
    KeepsPN a (settleAttestations x) :=
  SettleRepeat.settle_inv2 (KeepsPN a) (fun _ _ hx => KeepsPN.rejoinAttester hx)
    (fun _ hx => KeepsPN.settlePass hx) x h

theorem KeepsPN.tellLateReview {a x : Stepping} {ti : Nat} {entry : Int64} {c : Handoff} {row : Row}
    (h : KeepsPN a x) : KeepsPN a (tellLateReview x ti entry c row) := by
  ok_unfold [Workflow.tellLateReview]
  repeat' kp_step

theorem KeepsPN.mergerCompleted {a x : Stepping} {r : Report} {entry : Run} (h : KeepsPN a x) :
    KeepsPN a (mergerCompleted x r entry) := by
  ok_unfold [Workflow.mergerCompleted]
  repeat' kp_step

/-- The end of a merge run whose task's own pull request merged into another issue's branch writes no task. -/
theorem KeepsPN.endMergeRun {a x : Stepping} {r : OpenRun} (h : KeepsPN a x) : KeepsPN a (endMergeRun x r) := by
  ok_unfold [Workflow.endMergeRun]
  repeat' kp_step

/-- A task's own pull request at its merge ends the merge run, tells the merger, or enters the task (`enter`). -/
theorem KeepsPN.atMergePull {a x : Stepping} {t : Task} {pr : PullRequest} (h : KeepsPN a x) (ht : EnterPN a t) :
    KeepsPN a (atMergePull x t pr) := by
  ok_unfold [Workflow.atMergePull]
  repeat' kp_step
  all_goals exact ht

/-! ### The writers of evidence and the review round -/

/-- A stepping that keeps the tasks of one the walk reaches. -/
theorem KeepsPN.of_tasks {a x y : Stepping} (h : KeepsPN a x) (ht : y.s.tasks = x.s.tasks) : KeepsPN a y :=
  ⟨h.1, by rw [ht]; exact h.2.1, fun i => by rw [ht]; exact h.task i⟩

/-- A report's evidence: its rows kept, and its task's joins read where the report read a head (`joinedOf`), of the
task's shape and state. -/
theorem KeepsPN.keepAttestations {a x : Stepping} {ti : Nat} {r : Report} {kept : List Attestation}
    (h : KeepsPN a x) : KeepsPN a (keepAttestations x ti r kept) := by
  have hK : KeepsPN a (keepEvidence x kept) := KeepsPN.of_tasks h (keepEvidence_only x kept).1
  rw [keepAttestations_eq]
  split
  · exact hK
  · obtain ⟨hsh, hst⟩ := joinedOf_ok ((keepEvidence x kept).s.tasks.getD ti default) r
    exact KeepsPN.put hK rfl (TaskPN.congr (hK.task ti) hsh hst)

theorem KeepsPN.rejectedAttestation {a x : Stepping} {t : Task} {row : Row} (h : KeepsPN a x) :
    KeepsPNP a (Workflow.rejectedAttestation x t row) := by
  obtain ⟨⟨-, he⟩, -⟩ := rejectedAttestation_shape x t row
  show KeepsPN a (Workflow.rejectedAttestation x t row).2
  exact KeepsPN.of_tasks h (by rw [he])

theorem KeepsPN.approveAttestation {a x : Stepping} {t : Task} {row : Row} (h : KeepsPN a x) :
    KeepsPNP a (Workflow.approveAttestation x t row) := by
  obtain ⟨⟨-, he⟩, -⟩ := approveAttestation_shape x t row
  show KeepsPN a (Workflow.approveAttestation x t row).2
  exact KeepsPN.of_tasks h (by rw [he])

theorem KeepsPN.tellRejection {a x : Stepping} {t : Task} {row : Row} {other : Nat} (h : KeepsPN a x) :
    KeepsPN a (Workflow.tellRejection x t row other) := by
  obtain ⟨⟨told, last, hs⟩, -, -⟩ := tellRejection_shape x t row other
  exact KeepsPN.of_tasks h (by rw [hs])

/-- A reviewer's round: its approval or rejection writes evidence alone, then the move or the return keeps the walk; a
stuck round writes no task. -/
theorem KeepsPN.settleRound {a x : Stepping} {ti : Nat} {row : Row} {before : Round} {at' : Core.Time}
    {c : Handoff} {n : Notice} {w : StepRecord} (h : KeepsPN a x) (hti : ti < x.s.tasks.length) :
    KeepsPN a (settleRound x ti row before at' c n w) := by
  unfold Workflow.settleRound
  dsimp only
  generalize hrr : reviewRound x.s (x.s.tasks.getD ti default) row at' = rr
  have hR : KeepsPN a (Workflow.rejectedAttestation x (x.s.tasks.getD ti default) row).2 :=
    KeepsPN.rejectedAttestation h
  have hA : KeepsPN a (Workflow.approveAttestation x (x.s.tasks.getD ti default) row).2 :=
    KeepsPN.approveAttestation h
  have hti' : ti < (Workflow.rejectedAttestation x (x.s.tasks.getD ti default) row).2.s.tasks.length := by
    rw [hR.2.1, ← h.2.1]; exact hti
  generalize Workflow.rejectedAttestation x (x.s.tasks.getD ti default) row = R at hR hti' ⊢
  generalize Workflow.approveAttestation x (x.s.tasks.getD ti default) row = P at hA ⊢
  by_cases c1 : (rr.outcome == RoundOutcome.roundRejected) = true
  · rw [ite_eq_left c1]
    by_cases c2 : (!R.1) = true
    · rw [ite_eq_left c2]
      refine KeepsPN.openRound ?_
      obtain ⟨⟨told, last, hs⟩, -, -⟩ := tellRejection_shape R.2 (x.s.tasks.getD ti default) row rr.other
      exact KeepsPN.of_tasks hR (by simp only [Id.run_pure, hs])
    · rw [ite_eq_right c2]; exact KeepsPN.returnWork hR hti'
  · rw [ite_eq_right c1]
    by_cases c3 : (rr.outcome == RoundOutcome.roundApproved) = true
    · rw [ite_eq_left c3]
      by_cases c4 : (!P.1) = true
      · rw [ite_eq_left c4]; exact KeepsPN.openRound hA
      · rw [ite_eq_right c4]; exact KeepsPN.moveOn hA
    · rw [ite_eq_right c3]
      repeat' first
        | exact KeepsPN.openRound (KeepsPN.tellStuckMergeState h)
        | exact KeepsPN.openRound (KeepsPN.stuckRound h)
        | exact KeepsPN.openRound h
        | kp_step

/-! ### A taken report, before the settle -/

/-- What rule 17 writes before it moves a task keeps the walk (`C5Reach.Pre`). -/
theorem pre_keepsPN {s : State} {t : Core.Time} {r : Report} {st : Stepping} (hN : (s.tasks.map (·.id)).Nodup)
    (h : C5Reach.Pre s t r st) : KeepsPN { s, effects := [], «at» := t } st := by
  induction h with
  | base row h =>
    subst h
    unfold takenWith
    rw [closeOwed_eq]
    exact KeepsPN.mk (KeepsPN.refl _ hN) rfl
  | keep _ _ _ ih => exact KeepsPN.keepAttestations ih
  | merger _ _ ih => exact KeepsPN.mergerCompleted (KeepsPN.of_tasks ih rfl)
  | plain f hq hp ih => exact KeepsPN.emit ih
  | rows rows hp ih => exact KeepsPN.of_tasks ih rfl
  | lateReview ti entry c row hp ih => exact KeepsPN.tellLateReview ih
  | pullRequest T commit pr hp ih => exact KeepsPN.tellPullRequestAtAnotherHead ih
  | ite _ _ iha ihb =>
    split
    · exact iha
    · exact ihb

/-- A taken report's stepping before the settle: what rule 17 writes, then at most one move of its own task. -/
theorem reachAt_keepsPN {s : State} {t : Core.Time} {r : Report} {st : Stepping}
    (hN : (s.tasks.map (·.id)).Nodup) (hti : Case.index s r < s.tasks.length) (h : C5Reach.ReachAt s t r st) :
    KeepsPN { s, effects := [], «at» := t } st := by
  induction h with
  | pre hp => exact pre_keepsPN hN hp
  | moveOn c n w hp => exact KeepsPN.moveOn (pre_keepsPN hN hp)
  | returnWork c reason n w hp =>
    have hP := pre_keepsPN hN hp
    exact KeepsPN.returnWork hP (by rw [hP.2.1]; exact hti)
  | settleRound row before at' c n w hp =>
    have hP := pre_keepsPN hN hp
    exact KeepsPN.settleRound hP (by rw [hP.2.1]; exact hti)
  | plain f hq hr ih => exact KeepsPN.emit ih
  | ite _ _ iha ihb =>
    split
    · exact iha
    · exact ihb

/-! ### The engine's review functions (`ReviewHandler.lean`) -/

theorem KeepsPN.engineTell {a st : Stepping} {e : Effect} (h : KeepsPN a st) : KeepsPN a (_root_.ProgressLine.Workflow.engineTell st e) :=
  KeepsPN.of_tasks h rfl

theorem KeepsPN.keepCore {a b x : Stepping} (h : KeepsPN a x) : KeepsPN a (_root_.ProgressLine.Workflow.keepCore b x) :=
  KeepsPN.of_tasks h rfl

theorem KeepsPN.arrived {a st : Stepping} (h : KeepsPN a st) : KeepsPN a (_root_.ProgressLine.Workflow.arrived st) :=
  KeepsPN.of_tasks h rfl

theorem KeepsPN.seeReview {a st : Stepping} {v : ReviewFact} (h : KeepsPN a st) :
    KeepsPN a (_root_.ProgressLine.Workflow.seeReview st v) := by
  unfold _root_.ProgressLine.Workflow.seeReview
  split
  · exact KeepsPN.of_tasks h rfl
  · exact h

theorem KeepsPN.engineWait {a st : Stepping} {ti : Nat} (h : KeepsPN a st) : KeepsPN a (_root_.ProgressLine.Workflow.engineWait st ti) := by
  unfold _root_.ProgressLine.Workflow.engineWait
  dsimp only
  split
  · exact h
  · exact KeepsPN.put h rfl (TaskPN.congr (h.task ti) rfl rfl)

theorem KeepsPN.engineEnter {a st : Stepping} {ti : Nat} (h : KeepsPN a st) :
    KeepsPN a (_root_.ProgressLine.Workflow.engineEnter st ti) := by
  ok_unfold [_root_.ProgressLine.Workflow.engineEnter]
  repeat' kp_step

theorem KeepsPN.engineTellStuckMergeState {a st : Stepping} {t : Task} {row : Row} {r : Round} {said : String}
    (h : KeepsPN a st) : KeepsPN a (_root_.ProgressLine.Workflow.engineTellStuckMergeState st t row r said) := by
  ok_unfold [_root_.ProgressLine.Workflow.engineTellStuckMergeState]
  repeat' kp_step

theorem KeepsPN.engineStuckRound {a st : Stepping} {t : Task} {row : Row} {before r : Round} {answered : Bool}
    {said : String} (h : KeepsPN a st) : KeepsPN a (_root_.ProgressLine.Workflow.engineStuckRound st t row before r answered said) := by
  ok_unfold [_root_.ProgressLine.Workflow.engineStuckRound]
  repeat' kp_step

theorem KeepsPN.engineRejectionReturnsWork {a st : Stepping} {t : Task} {row : Row} {failed : List String}
    {other : Nat} (h : KeepsPN a st) : KeepsPNP a (_root_.ProgressLine.Workflow.engineRejectionReturnsWork st t row failed other) := by
  show KeepsPNP a _
  ok_unfold [_root_.ProgressLine.Workflow.engineRejectionReturnsWork]
  repeat' kp_step

theorem KeepsPN.engineRejectedAttestation {a st : Stepping} {t : Task} {row : Row} {other : Nat}
    (h : KeepsPN a st) : KeepsPNP a (_root_.ProgressLine.Workflow.engineRejectedAttestation st t row other) := by
  show KeepsPNP a _
  ok_unfold [_root_.ProgressLine.Workflow.engineRejectedAttestation]
  repeat' kp_step
  all_goals first
    | exact KeepsPN.engineRejectionReturnsWork ‹_›
    | skip

/-- One round of the engine's finish makes only a passed task done; it makes no task passed. -/
theorem KeepsPN.engineFinishPass {a st : Stepping} (h : KeepsPN a st) : KeepsPN a (_root_.ProgressLine.Workflow.engineFinishPass st) := by
  ok_unfold [_root_.ProgressLine.Workflow.engineFinishPass]
  repeat' kp_step

theorem KeepsPN.engineFinishRounds {a : Stepping} :
    ∀ (n : Nat) {st : Stepping}, KeepsPN a st → KeepsPN a (_root_.ProgressLine.Workflow.engineFinishRounds n st)
  | 0, _, h => h
  | n + 1, st, h => by
    unfold _root_.ProgressLine.Workflow.engineFinishRounds
    dsimp only
    split
    · exact KeepsPN.engineFinishPass h
    · exact KeepsPN.engineFinishRounds n (KeepsPN.engineFinishPass h)

theorem KeepsPN.engineFinishAttested {a st : Stepping} (h : KeepsPN a st) :
    KeepsPN a (_root_.ProgressLine.Workflow.engineFinishAttested st) :=
  KeepsPN.engineFinishRounds _ h

theorem KeepsPN.engineMergeAttested {a st : Stepping} {ti : Nat} (h : KeepsPN a st) :
    KeepsPNP a (_root_.ProgressLine.Workflow.engineMergeAttested st ti) := by
  show KeepsPNP a _
  ok_unfold [_root_.ProgressLine.Workflow.engineMergeAttested]
  repeat' kp_step
  all_goals first | exact KeepsPN.engineFinishAttested ‹_› | skip

/-- The rejoin of an attester whose own work is on main writes its task running (`SettleAttest.Rejoined`) and a
join (`engineRejoinAttester`), or the wait for its attestation. -/
theorem KeepsPN.engineRejoinAttester {a st : Stepping} {ti : Nat} (h : KeepsPN a st) :
    KeepsPN a (_root_.ProgressLine.Workflow.engineRejoinAttester st ti) := by
  unfold _root_.ProgressLine.Workflow.engineRejoinAttester
  dsimp only [Id.run, pure, bind]
  split
  · exact KeepsPN.engineWait h
  · rw [_root_.ProgressLine.Workflow.clearRejoinedRound_frame]
    exact KeepsPN.arrived (KeepsPN.engineTell (KeepsPN.put h rfl (TaskPN.rejoined (h.task ti))))

/-! ### The engine's moves, which may err (`Option`) -/

namespace PassedNoMerge

/-- Every result of an `Option` computation meets `I`. -/
def Opt {α : Type} (I : α → Prop) (o : Option α) : Prop := ∀ x, o = some x → I x

theorem opt_pure {α : Type} {I : α → Prop} {a : α} (h : I a) : Opt I (pure a) := by
  intro x hx
  cases hx
  exact h

theorem opt_some {α : Type} {I : α → Prop} {a : α} (h : I a) : Opt I (some a) := by
  intro x hx
  cases hx
  exact h

theorem opt_failure {α : Type} {I : α → Prop} : Opt I (failure : Option α) := by
  intro x hx
  cases hx

theorem opt_bind {α β : Type} {I : β → Prop} {J : α → Prop} {m : Option α} {k : α → Option β}
    (hm : Opt J m) (hk : ∀ a, J a → Opt I (k a)) : Opt I (m >>= k) := by
  intro x hx
  cases hm' : m with
  | none => rw [hm'] at hx; cases hx
  | some a => rw [hm'] at hx; exact hk a (hm a hm') x hx

theorem opt_ite {α : Type} {I : α → Prop} {c : Prop} [Decidable c] {a b : Option α} (ha : Opt I a)
    (hb : Opt I b) : Opt I (if c then a else b) := by
  split
  · exact ha
  · exact hb

/-- A loop in `Option` keeps an invariant each pass keeps, whether the pass goes on or stops. -/
theorem opt_forIn {α β : Type} (l : List α) (init : β) (f : α → β → Option (ForInStep β)) (I : β → Prop)
    (h0 : I init) (hf : ∀ a ∈ l, ∀ b, I b → Opt (fun r => I r.value) (f a b)) : Opt I (forIn l init f) := by
  induction l generalizing init with
  | nil => exact opt_pure h0
  | cons a l ih =>
    rw [List.forIn_cons]
    refine opt_bind (hf a List.mem_cons_self init h0) fun r hr => ?_
    cases r with
    | done b => exact opt_pure hr
    | yield b => exact ih b hr fun a' ha' => hf a' (List.mem_cons_of_mem _ ha')

/-- A pass that errs (`failure`) has no result. -/
theorem opt_failure_bind {α β : Type} {I : β → Prop} {k : α → Option β} : Opt I ((failure : Option α) >>= k) :=
  opt_bind (J := fun _ => False) opt_failure fun _ hf => hf.elim

/-- A bind whose first part meets the invariant of the whole, as each engine move does. -/
theorem opt_bind_same {α : Type} {I : α → Prop} {m : Option α} {k : α → Option α} (hm : Opt I m)
    (hk : ∀ a, I a → Opt I (k a)) : Opt I (m >>= k) :=
  opt_bind hm hk

end PassedNoMerge

/-- The walk of an engine move that may err, for `KeepsPN`: its branches, its errors, its binds of the engine's moves
(each named lemma gives the invariant of the move's result), and the steppings it returns. -/
syntax "opt_kp" ("[" term,* "]")? : tactic

macro_rules
  | `(tactic| opt_kp) => `(tactic| opt_kp [])
  | `(tactic| opt_kp [$ls,*]) => do
    let binds ← ls.getElems.mapM fun l => `(tacticSeq| refine PassedNoMerge.opt_bind_same ($l ?_) fun _ _ => ?_)
    let directs ← ls.getElems.mapM fun l => `(tacticSeq| refine $l ?_)
    `(tactic| (
      repeat' (first
        | exact PassedNoMerge.opt_failure
        | exact PassedNoMerge.opt_failure_bind
        | with_reducible apply PassedNoMerge.opt_ite
        | with_reducible apply PassedNoMerge.opt_pure
        | first | fail "no bind" $[| $binds]*
        | first | fail "no move" $[| $directs]*
        | split)
      all_goals (try dsimp only [ForInStep.value])
      all_goals (repeat' (first | assumption | kp_step))))

/-- The engine's gate in an `Option` walk, where `engineMoveOn` reads its pure result (`some`). -/
theorem optKp_gate_bind {a st : Stepping} {ti : Nat} {k : Bool × Stepping → Option Stepping} (h : KeepsPN a st)
    (hk : ∀ p : Bool × Stepping, KeepsPN a p.2 → PassedNoMerge.Opt (KeepsPN a) (k p)) :
    PassedNoMerge.Opt (KeepsPN a) (some (_root_.ProgressLine.Workflow.engineMergeAttested st ti) >>= k) :=
  PassedNoMerge.opt_bind (PassedNoMerge.opt_some (KeepsPN.engineMergeAttested (ti := ti) h)) hk

/-- The engine's move on: its head recorded, its gate, and the move past its line (`doneState`) or to its next place. -/
theorem KeepsPN.engineMoveOn {a st : Stepping} {ti : Nat} {row : Row} (h : KeepsPN a st) :
    PassedNoMerge.Opt (KeepsPN a) (_root_.ProgressLine.Workflow.engineMoveOn st ti row) := by
  unfold _root_.ProgressLine.Workflow.engineMoveOn
  dsimp only
  repeat' (first
    | exact PassedNoMerge.opt_failure
    | exact PassedNoMerge.opt_failure_bind
    | with_reducible apply PassedNoMerge.opt_ite
    | with_reducible apply PassedNoMerge.opt_pure
    | refine optKp_gate_bind ?_ fun _ _ => ?_
    | split)
  all_goals (try dsimp only [ForInStep.value])
  all_goals (repeat' (first | assumption | kp_step))

theorem KeepsPN.engineReturnAttested {a st : Stepping} {ti : Nat} {row : Row} (h : KeepsPN a st) :
    PassedNoMerge.Opt (KeepsPN a) (_root_.ProgressLine.Workflow.engineReturnAttested st ti row) := by
  unfold _root_.ProgressLine.Workflow.engineReturnAttested
  dsimp only
  split
  · exact PassedNoMerge.opt_failure_bind
  refine PassedNoMerge.opt_bind (J := KeepsPN a) (PassedNoMerge.opt_forIn _ _ _ (KeepsPN a) ?_ fun id _ b hb =>
    PassedNoMerge.opt_pure (KeepsPN.keepCore (KeepsPN.tellInputHead hb))) fun y hy => ?_
  · split
    · exact h
    · exact KeepsPN.engineWait h
  refine PassedNoMerge.opt_bind (J := KeepsPN a)
    (PassedNoMerge.opt_forIn _ _ _ (KeepsPN a) hy fun id _ b hb => ?_) fun z hz => ?_
  · opt_kp
  · split
    · exact PassedNoMerge.opt_pure (KeepsPN.engineRejoinAttester hz)
    · exact PassedNoMerge.opt_pure hz

theorem KeepsPN.engineReturnWork {a st : Stepping} {ti : Nat} {row : Row} (h : KeepsPN a st) :
    PassedNoMerge.Opt (KeepsPN a) (_root_.ProgressLine.Workflow.engineReturnWork st ti row) := by
  unfold _root_.ProgressLine.Workflow.engineReturnWork
  dsimp only
  opt_kp [KeepsPN.engineReturnAttested]

/-- The engine's settle of a review round: its rejection and approval write evidence alone, then the return or the
move keeps the walk; a stuck round writes no task. -/
theorem KeepsPN.engineSettleReview {a st : Stepping} {ti : Nat} {row : Row} {before : Round} {said : String}
    {answered : Bool} (h : KeepsPN a st) :
    PassedNoMerge.Opt (KeepsPN a) (_root_.ProgressLine.Workflow.engineSettleReview st ti row before said answered) := by
  unfold _root_.ProgressLine.Workflow.engineSettleReview
  dsimp only
  opt_kp [KeepsPN.engineReturnWork, KeepsPN.engineMoveOn]

/-! ### The events -/

namespace PassedNoMerge

/-- What the statement reads of a step's output from its input `s`: the task count, and each task as `TaskPN` says. -/
def PNOut (s : State) (out : State × List Effect) : Prop :=
  out.1.tasks.length = s.tasks.length ∧ ∀ i, TaskPN s i (out.1.tasks.getD i default)

theorem taskPN_of_tasks {a b : State} (h : a.tasks = b.tasks) {i : Nat} {T : Task} (hT : TaskPN a i T) :
    TaskPN b i T := by
  unfold TaskPN at *
  rw [← h]
  exact hT

theorem pnOut_same {s : State} {out : State × List Effect} (h : out.1.tasks = s.tasks) : PNOut s out :=
  ⟨by rw [h], fun i => by rw [h]; exact ⟨rfl, fun hp => Or.inl hp⟩⟩

theorem pnOut_of {s : State} {a X : Stepping} (h : KeepsPN a X) (hs : a.s.tasks = s.tasks) (E : List Effect) :
    PNOut s (X.s, E) :=
  ⟨by rw [h.2.1, hs], fun i => taskPN_of_tasks hs (h.task i)⟩

theorem pnOut_refuse {s : State} {a X : Stepping} {status : Int64} {code w : String} (h : KeepsPN a X)
    (hs : a.s.tasks = s.tasks) : PNOut s (refuse X status code w) :=
  pnOut_of (KeepsPN.emit (f := { (default : Effect) with kind := EffectRefuse, refuse := { status, code, words := w } })
    h) hs _

theorem pnOut_refuseSpent {s : State} {a X : Stepping} {r : Report} {code w : String} (h : KeepsPN a X)
    (hs : a.s.tasks = s.tasks) : PNOut s (refuseSpent X r code w) :=
  pnOut_refuse (KeepsPN.spend h) hs

theorem pnOut_report (s : State) (t : Core.Time) (r : Report) (hN : (s.tasks.map (·.id)).Nodup) :
    PNOut s (report s t r) := by
  have hk : KeepsPN { s, effects := [], «at» := t } { s, effects := [], «at» := t } := KeepsPN.refl _ hN
  rcases report_cases s r with h | h | h | h | h | h | h | h | ⟨hJ, hRL⟩ | h
  · rw [report_invalidReturnTo h]
    exact pnOut_refuse hk rfl
  · rw [report_noRun h]
    rcases servesNoRun_shape (s := s) (t := t) (T := s.tasks.getD (taskIndex s.tasks r.task).1 default) (r := r)
      with h1 | ⟨code, w, h1⟩
    · rw [h1]
      exact pnOut_same rfl
    · rw [h1]
      exact pnOut_refuse hk rfl
  · obtain ⟨w, hw⟩ := report_stale (t := t) h
    rw [hw]
    exact pnOut_refuseSpent hk rfl
  · obtain ⟨code, w, hw⟩ := report_noTask (t := t) h
    rw [hw]
    exact pnOut_refuseSpent hk rfl
  · obtain ⟨w, hw⟩ := report_author (t := t) h
    rw [hw]
    exact pnOut_refuse hk rfl
  · obtain ⟨hW, hsup⟩ := h
    have f0 := (Fresh.bools hW.1.1.1).1
    obtain ⟨g1, g2, g3⟩ := OfTask.bools hW.1
    have fwk := OfTheWorker.bool hW
    simp only [Case.worker] at fwk
    navigate [↓ite_serves hW.1.1, f0, g1, g2, g3, fwk, hsup]
    exact pnOut_refuse hk rfl
  · obtain ⟨code, w, hw⟩ := report_ahead (t := t) h
    rw [hw]
    exact pnOut_refuse hk rfl
  · obtain ⟨w, hw⟩ := report_behind (t := t) h
    rw [hw]
    exact pnOut_refuse (kp_ite (kp_ite (KeepsPN.emit hk) (KeepsPN.owe hk)) hk) rfl
  · rcases report_later (t := t) hJ hRL with ⟨code, w, hw⟩ | ⟨status, code, w, hw⟩
    · rw [hw]
      exact pnOut_refuseSpent hk rfl
    · rw [hw]
      exact pnOut_refuse hk rfl
  · obtain ⟨st, hR, hout⟩ := C5Reach.report_takenAt (t := t) h
    have hti : Case.index s r < s.tasks.length :=
      (taskIndex_found_proof (OfTask.bools h.1.1.1).2.1).1
    rw [hout]
    exact pnOut_of (KeepsPN.settleAttestations (reachAt_keepsPN hN hti hR)) rfl _

theorem pnOut_pullRequestEvent (s : State) (t : Core.Time) (p : PullRequestEvent)
    (hN : (s.tasks.map (·.id)).Nodup) : PNOut s (pullRequestEvent s t p) := by
  have hR : KeepsPNR { s, effects := [], «at» := t } (pullRequestEvent s t p) := by
    ok_unfold [Workflow.pullRequestEvent]
    repeat' kp_step
  exact hR

theorem pnOut_agentAvailable (s : State) (at_ : Core.Time) (g : Int64) (point : Option WorkPoint)
    (hN : (s.tasks.map (·.id)).Nodup) : PNOut s (agentAvailable s at_ g point) := by
  unfold agentAvailable
  split
  · exact pnOut_same rfl
  · simp only [Id.run_bind, id_bind, id_pure, id_run]
    repeat' split
    all_goals first
      | exact pnOut_same rfl
      | (refine pnOut_of (a := { s, effects := [], «at» := at_ }) ?_ rfl _
         repeat' kp_step)

/-- An `AwaitAgent` changes nothing, ends the task's wait (and owes its start at once, `enterReady`), or holds it in
a wait (`waitAgent`): S2's answers (`AwaitAgentRepeat.awaitAgent_cases`), none of which makes a task passed. -/
theorem pnOut_awaitAgent (s : State) (t : Core.Time) (start : Owe) (hN : (s.tasks.map (·.id)).Nodup) :
    PNOut s (awaitAgent s t start) := by
  have hE : ∀ ti, taskIndex s.tasks start.task = (ti, true) →
      EnterPN { s, effects := [], «at» := t } (s.tasks.getD ti default) := fun ti hti => by
    have h := EnterPN.fresh_ref (E := []) (t := t) hN start.task
    rwa [hti] at h
  have hKE : ∀ ti, KeepsPN { s, effects := [], «at» := t }
      { s := AwaitAgentRepeat.endWait s ti, effects := [], «at» := t } := fun ti =>
    KeepsPN.put (i := ti) (T := { s.tasks.getD ti default with wait := "" }) (KeepsPN.refl _ hN) rfl
      (TaskPN.congr ((KeepsPN.refl { s, effects := [], «at» := t } hN).task ti) rfl rfl)
  rcases AwaitAgentRepeat.awaitAgent_cases s t start with h | ⟨ti, -, -, -, -, h⟩ | ⟨ti, stp, hT, -, -, h⟩ |
      ⟨ti, stp, since, hT, -, h⟩ <;> rw [h]
  · exact pnOut_same rfl
  · exact pnOut_same rfl
  · refine pnOut_of (a := { s, effects := [], «at» := t }) ?_ rfl _
    exact KeepsPN.enterReady (hKE ti) (EnterPN.congr (hE ti hT.1) rfl rfl)
  · refine pnOut_of (a := { s, effects := [], «at» := t }) ?_ rfl _
    exact KeepsPN.waitAgent (KeepsPN.forgetRunningAgent (KeepsPN.mootOwed (KeepsPN.refl _ hN))) (hE ti hT.1)

/-- Every step of the copy, from a state with distinct task ids, writes what `PNOut` reads. -/
theorem step_pnOut (s : State) (e : Event) (hN : (s.tasks.map (·.id)).Nodup) : PNOut s (step s e) := by
  unfold step
  by_cases h1 : (e.kind == EventReport) = true
  · simp only [h1, ↓reduceIte]
    exact pnOut_report _ _ _ hN
  by_cases h2 : (e.kind == EventDelivered) = true
  · simp only [h1, h2, Bool.false_eq_true, ↓reduceIte]
    exact pnOut_of (KeepsPN.closeOwed (KeepsPN.refl { s, effects := [], «at» := 0 } hN)) rfl _
  by_cases h3 : (e.kind == EventPullRequest) = true
  · simp only [h1, h2, h3, Bool.false_eq_true, ↓reduceIte]
    exact pnOut_pullRequestEvent _ _ _ hN
  by_cases h4 : (e.kind == EventAgentAvailable) = true
  · simp only [h1, h2, h3, h4, Bool.false_eq_true, ↓reduceIte]
    exact pnOut_agentAvailable _ _ _ _ hN
  by_cases h7 : (e.kind == EventAwaitAgent) = true
  · simp only [h1, h2, h3, h4, h7, Bool.false_eq_true, ↓reduceIte]
    exact pnOut_awaitAgent _ _ _ hN
  by_cases h8 : (e.kind == EventSettle) = true
  · simp only [h1, h2, h3, h4, h7, h8, Bool.false_eq_true, ↓reduceIte]
    unfold settle
    exact pnOut_of (KeepsPN.returnLacking (KeepsPN.joinCarried (KeepsPN.releaseHeldRetro (KeepsPN.endOverRuns
      (KeepsPN.settleAttestations (KeepsPN.refl { s, effects := [], «at» := e.«at» } hN)))))) rfl _
  by_cases h9 : (e.kind == EventSettleStart) = true
  · simp only [h1, h2, h3, h4, h7, h8, h9, Bool.false_eq_true, ↓reduceIte]
    unfold settleStart
    exact pnOut_of (KeepsPN.endOverRuns (KeepsPN.refl { s, effects := [], «at» := e.«at» } hN)) rfl _
  by_cases h6 : (e.kind == EventWorkPoint && e.point.kind == "start") = true
  · simp only [h1, h2, h3, h4, h7, h8, h9, h6, Bool.false_eq_true, ↓reduceIte]
    exact pnOut_agentAvailable _ _ _ _ hN
  · simp only [h1, h2, h3, h4, h7, h8, h9, h6, Bool.false_eq_true, ↓reduceIte]
    exact pnOut_same rfl

/-- An output `PNOut` reads keeps the input's shapes. -/
theorem PNOut.shapes {s : State} {out : State × List Effect} (h : PNOut s out) :
    out.1.tasks.map shape = s.tasks.map shape := by
  refine List.ext_getElem (by simp [h.1]) fun i h1 h2 => ?_
  have := (h.2 i).1
  simp only [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem (by simpa using h1),
    List.getElem?_eq_getElem (by simpa using h2), Option.getD_some] at this
  simpa using this

/-- An output `PNOut` reads, from an input that keeps `PassedNoMerge`, keeps it. -/
theorem PNOut.passedNoMerge {s : State} {out : State × List Effect} (hO : PNOut s out)
    (h : Progress.PassedNoMerge s) : Progress.PassedNoMerge out.1 := by
  intro T hT hp
  obtain ⟨i, hi, rfl⟩ := List.getElem_of_mem hT
  have hgi : out.1.tasks.getD i default = out.1.tasks[i] := by
    rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hi, Option.getD_some]
  have hlen : i < s.tasks.length := by rw [← hO.1]; exact hi
  have hmem : s.tasks.getD i default ∈ s.tasks := by
    rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hlen, Option.getD_some]
    exact List.getElem_mem hlen
  obtain ⟨hsh, hP⟩ := hO.2 i
  rw [hgi] at hsh hP
  rcases hP hp with h1 | h1
  · rw [merges_shape hsh]; exact h _ hmem h1
  · exact h1

/-- The engine's review handler on the state the record holds writes what `PNOut` reads. -/
theorem pnOut_reviewHandler (s : State) (at_ : Core.Time) (v : ReviewFact) (hN : (s.tasks.map (·.id)).Nodup) :
    PNOut s (_root_.ProgressLine.Workflow.reviewHandler s at_ v) := by
  have hR : KeepsPNR { s, effects := [], «at» := at_ } (_root_.ProgressLine.Workflow.reviewHandler s at_ v) := by
    ok_unfold [_root_.ProgressLine.Workflow.reviewHandler]
    repeat' kp_step
    all_goals (rename_i hs; exact KeepsPN.engineSettleReview (by repeat' kp_step) _ hs)
  exact hR

/-- The engine's settle of a task's review round writes what `PNOut` reads. -/
theorem pnOut_roundSettle (s : State) (at_ : Core.Time) (task : String) (before : Round) (said : String)
    (answered : Bool) (hN : (s.tasks.map (·.id)).Nodup) :
    PNOut s (Progress.roundSettle s at_ task before said answered) := by
  unfold Progress.roundSettle
  dsimp only
  repeat' split
  all_goals first
    | exact pnOut_same rfl
    | (rename_i hs
       exact pnOut_of (KeepsPN.engineSettleReview (a := { s, effects := [], «at» := at_ })
         (KeepsPN.refl _ hN) _ hs) rfl _)

/-- A write whose tasks keep, index by index, the count, each state where it is passed and each merge, keeps
`PassedNoMerge`. -/
theorem pnm_of_pointwise {s s' : State} (hlen : s'.tasks.length = s.tasks.length)
    (hk : ∀ k, k < s.tasks.length → (s'.tasks.getD k default).state = TaskPassed →
      (s.tasks.getD k default).state = TaskPassed ∧ merges (s'.tasks.getD k default) = merges (s.tasks.getD k default))
    (h : Progress.PassedNoMerge s) : Progress.PassedNoMerge s' := by
  intro T hT hp
  obtain ⟨k, hk', rfl⟩ := List.getElem_of_mem hT
  have hg : s'.tasks.getD k default = s'.tasks[k] := by
    rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hk', Option.getD_some]
  have hks : k < s.tasks.length := by rw [← hlen]; exact hk'
  have hmem : s.tasks.getD k default ∈ s.tasks := by
    rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hks, Option.getD_some]
    exact List.getElem_mem hks
  obtain ⟨hp', hm⟩ := hk k hks (by rw [hg]; exact hp)
  rw [← hg, hm]
  exact h _ hmem hp'

theorem merges_of_line {t u : Task} (h : t.line = u.line) : merges t = merges u := by
  unfold merges; rw [h]

/-- One task written at an index, keeping the state and the line of the task there, keeps `PassedNoMerge`. -/
theorem pnm_set_same {s : State} {i : Nat} {t : Task} (hst : t.state = (s.tasks.getD i default).state)
    (hl : t.line = (s.tasks.getD i default).line) (h : Progress.PassedNoMerge s) :
    Progress.PassedNoMerge { s with tasks := s.tasks.set i t } := by
  refine pnm_of_pointwise (by simp) (fun k hk hp => ?_) h
  by_cases hik : i = k
  · subst hik
    have e : (s.tasks.set i t).getD i default = t := by
      rw [List.getD_eq_getElem?_getD, List.getElem?_set_self hk, Option.getD_some]
    dsimp only at hp ⊢
    rw [e] at hp ⊢
    exact ⟨hst ▸ hp, merges_of_line hl⟩
  · have e : (s.tasks.set i t).getD k default = s.tasks.getD k default := by
      rw [List.getD_eq_getElem?_getD, List.getElem?_set_ne hik, ← List.getD_eq_getElem?_getD]
    dsimp only at hp ⊢
    rw [e] at hp ⊢
    exact ⟨hp, rfl⟩

/-- One task written at an index, passed only where it does not merge, keeps `PassedNoMerge`. -/
theorem pnm_set {s : State} {i : Nat} {t : Task} (ht : t.state = TaskPassed → merges t = false)
    (h : Progress.PassedNoMerge s) : Progress.PassedNoMerge { s with tasks := s.tasks.set i t } := by
  intro T hT hp
  rcases List.mem_or_eq_of_mem_set hT with hT | rfl
  · exact h T hT hp
  · exact ht hp

/-- The retro beside the merge keeps whether a line merges. -/
theorem merges_besideMerge (l : List LineStep) :
    (Progress.besideMerge l).any (fun st => st.phase == Merging) = l.any (fun st => st.phase == Merging) := by
  unfold Progress.besideMerge
  split
  · rename_i hm
    rw [hm, List.any_eq_true]
    obtain ⟨st, hst, hp⟩ := List.any_eq_true.mp hm
    refine ⟨st, List.mem_filter.mpr ⟨hst, ?_⟩, hp⟩
    have : st.phase = Merging := by simpa using hp
    rw [this]; decide
  · rfl

/-- The handoff cleared at a move keeps the tasks (`clearHandoff`). -/
theorem clearHandoff_tasks (s : State) (i : Nat) : (Progress.clearHandoff s i).tasks = s.tasks := by
  unfold Progress.clearHandoff
  dsimp only
  split
  · rfl
  · split <;> rfl

/-- The engine's move writes the task alone (`moveWrite`). -/
theorem moveWrite_tasks (s : State) (i : Nat) (t : Task) (merger : Bool) :
    (Progress.moveWrite s i t merger).tasks = s.tasks.set i t := by
  unfold Progress.moveWrite
  dsimp only
  split
  · rw [clearHandoff_tasks]
    split <;> rfl
  · split <;> rfl

end PassedNoMerge

namespace Progress

open PassedNoMerge

/-- **Every core event keeps `PassedNoMerge`**, from a state whose task ids are distinct; it keeps them distinct. -/
theorem step_passedNoMerge (s : State) (e : Event) (hN : (s.tasks.map (·.id)).Nodup) (h : PassedNoMerge s) :
    PassedNoMerge (step s e).1 ∧ ((step s e).1.tasks.map (·.id)).Nodup := by
  have hO := step_pnOut s e hN
  exact ⟨hO.passedNoMerge h, by rw [ids_of_shape hO.shapes]; exact hN⟩

/-! ## Every write, every act list, every fact and every run -/

/-- **Every engine write keeps `PassedNoMerge`**, from a state whose task ids are distinct: no write but the engine's
move writes a task's state to passed, and it does so only for a task that does not merge (`EngineWrite.engineMove`);
a write that changes a task's line keeps whether it merges (`runStarted`: `besideMerge`), or changes the line of no
passed task (`replan`, `mergeMovedToPassed`); the review handler and the round's settle are the engine's walk
(`pnOut_reviewHandler`, `pnOut_roundSettle`). -/
theorem write_passedNoMerge {s s' : State} {Q R : List (String × Int64)} (hw : EngineWrite s s' Q R)
    (hN : (s.tasks.map (·.id)).Nodup) (h : PassedNoMerge s) : PassedNoMerge s' := by
  cases hw with
  | readAnswer i inputs => exact pnm_set_same rfl rfl h
  | joinAnswer i head inputs blocked => exact pnm_set_same rfl rfl h
  | joinAgain i => exact pnm_set_same rfl rfl h
  | joinUnqueue i => exact pnm_set_same rfl rfl h
  | passHead i head passed => exact pnm_set_same rfl rfl h
  | waitAttest i ra => exact pnm_set_same (t := { taskAt s i with wait := WaitAttestation }) rfl rfl h
  | readyJoin i _ =>
    show PassedNoMerge (joinStart s i)
    unfold joinStart
    intro T hT hp
    rw [clearHandoff_tasks] at hT
    exact pnm_set_same (s := s) (i := i) (by rfl) (by rfl) h T hT hp
  | gitHub s' _ hg =>
    obtain ⟨-, -, hlen, hk, -⟩ := hg
    refine pnm_of_pointwise hlen (fun k hk' hp => ?_) h
    have he := (hk k hk').1
    have hst : (taskAt s' k).state = (taskAt s k).state := by rw [he]
    have hl : (taskAt s' k).line = (taskAt s k).line := by rw [he]
    exact ⟨hst ▸ hp, merges_of_line hl⟩
  | ancestry tasks hA =>
    obtain ⟨hlen, hk⟩ := hA
    refine pnm_of_pointwise hlen (fun k hk' hp => ?_) h
    have he := (hk k (by rw [hlen]; exact hk')).1
    have hst : (tasks.getD k default).state = (s.tasks.getD k default).state := by rw [he]
    have hl : (tasks.getD k default).line = (s.tasks.getD k default).line := by rw [he]
    exact ⟨hst ▸ hp, merges_of_line hl⟩
  | engineMove i t merger ra =>
    have hst := ‹isDone t = true ∧ t.wait = "" ∨ _›
    show PassedNoMerge { moveWrite s i t merger with runningAgents := ra }
    intro T hT hp
    have hT' : T ∈ { s with tasks := s.tasks.set i t }.tasks := by
      show T ∈ s.tasks.set i t
      rw [← moveWrite_tasks s i t merger]
      exact hT
    refine pnm_set (fun hp' => ?_) h T hT' hp
    rcases hst with ⟨hd, -⟩ | ⟨hr, -⟩ | ⟨-, -, -, hm, -⟩
    · simp [isDone, hp', TaskVerifying, TaskDone, TaskPassed] at hd
    · rw [hp'] at hr; exact absurd hr (by decide)
    · exact hm
  | endTasks ts leave hlen hk =>
    refine pnm_of_pointwise hlen (fun k hk' hp => ?_) h
    rw [hk k hk'] at hp
    dsimp only at hp
    split at hp <;> exact absurd hp (by decide)
  | runStarted tasks _ hlen htk =>
    refine pnm_of_pointwise hlen (fun k hk' hp => ?_) h
    obtain ⟨he, hl⟩ := htk k hk'
    have hst : (tasks.getD k default).state = (taskAt s k).state := by rw [he]
    refine ⟨hst ▸ hp, ?_⟩
    unfold merges
    rcases hl with hl | hl
    · rw [hl]
    · rw [hl, merges_besideMerge]
  | replan tasks rows planRoles _ _ hstarted hnew hnd =>
    intro T hT hp
    have hns : ¬ Unstarted T := fun hu => by rw [hu.1] at hp; exact absurd hp (by decide)
    obtain ⟨t, ht, hid, htu⟩ : ∃ t ∈ s.tasks, t.id = T.id ∧ ¬ Unstarted t := by
      refine Classical.byContradiction fun hno => hns (hnew T hT fun t ht hid => ?_)
      exact Classical.byContradiction fun hu => hno ⟨t, ht, hid, hu⟩
    obtain ⟨T', hT', he, -, -, hline⟩ := hstarted t ht htu
    have hTT : T' = T := by
      have h1 : T'.id = T.id := by rw [he]; exact hid
      exact C5Frames.eq_of_ids_nodup hnd hT' hT h1
    subst hTT
    have hst : T'.state = t.state := by rw [he]
    have hl : T'.line = t.line := by
      by_cases hc : T'.line = t.line
      · exact hc
      · exact absurd (hst ▸ hp) (hline hc)
    rw [merges_of_line hl]
    exact h t ht (hst ▸ hp)
  | versionChange v _ _ _ _ hfin _ _ =>
    intro T hT hp
    rcases versionChange_task hfin hT with ⟨t, ht, rfl⟩ | ⟨t, -, rfl, -⟩
    · have e : (carriedOf t).state = (if t.state == TaskVerifying then TaskDone else t.state) := rfl
      have hp' : t.state = TaskPassed := by
        rw [e] at hp
        split at hp
        · exact absurd hp (by decide)
        · exact hp
      exact h t ht hp'
    · exact absurd hp (show TaskRunning ≠ TaskPassed by decide)
  | newRun s' st «at» line rs _ htasks hst =>
    intro T hT hp
    rw [htasks, List.mem_singleton] at hT
    subst hT
    rcases hst with ⟨rfl, -⟩ | ⟨rfl, -⟩
    · exact absurd hp (by dsimp only [noPlanTask]; decide)
    · exact absurd hp (by dsimp only [noPlanTask]; decide)
  | readmitCarried s' rs _ _ hlen hk =>
    refine pnm_of_pointwise hlen (fun k hk' hp => ?_) h
    have he := hk k hk'
    have hst : (taskAt s' k).state = (taskAt s k).state := by rw [he]
    have hl : (taskAt s' k).line = (taskAt s k).line := by rw [he]
    exact ⟨hst ▸ hp, merges_of_line hl⟩
  | treeClear s' _ _ _ _ _ hlen hk =>
    refine pnm_of_pointwise hlen (fun k hk' hp => ?_) h
    have hst : (taskAt s' k).state = (taskAt s k).state ∧ (taskAt s' k).line = (taskAt s k).line := by
      rcases hk k hk' with he | ⟨-, he⟩ <;> rw [he] <;> exact ⟨rfl, rfl⟩
    exact ⟨hst.1 ▸ hp, merges_of_line hst.2⟩
  | defaultPlanAtClose st «at» old line =>
    intro T hT hp
    rw [List.mem_singleton] at hT
    subst hT
    exact absurd hp (by dsimp only; decide)
  | reviewHandler «at» v => exact (pnOut_reviewHandler s «at» v hN).passedNoMerge h
  | roundSettle «at» task before said answered =>
    exact (pnOut_roundSettle s «at» task before said answered hN).passedNoMerge h
  | versionKept v _ _ _ _ _ _ =>
    intro T hT hp
    rcases written_mem_or_unstarted hT with hx | hu
    · exact h T hx hp
    · rw [hu.1] at hp
      exact absurd hp (by decide)
  | keptChange _ _ _ _ _ =>
    intro T hT hp
    obtain ⟨t, ht, rfl⟩ := List.mem_map.mp hT
    have hp' : t.state = TaskPassed := by
      have hp2 : (if t.state == TaskVerifying then TaskDone else t.state) = TaskPassed := hp
      split at hp2
      · exact absurd hp2 (by decide)
      · exact hp2
    exact h t ht hp'
  | _ => exact h

/-- Every act list the contract on acts admits, from a state whose task ids are distinct, keeps `PassedNoMerge`, keeps
the ids distinct, and ends where `final` holds. -/
theorem acts_passedNoMerge {guard : State → Act → Prop} {final : State → Prop} :
    ∀ (acts : List Act) (s : State) (P : List (String × Int64)), (s.tasks.map (·.id)).Nodup → PassedNoMerge s →
      ActsOK step guard final s P acts →
        PassedNoMerge (runActs step s acts) ∧ ((runActs step s acts).tasks.map (·.id)).Nodup ∧
          final (runActs step s acts)
  | [], _, _, hN, h, hF => ⟨h, hN, hF.2⟩
  | .event e :: acts, s, P, hN, h, hF => by
    obtain ⟨-, -, -, hF⟩ := hF
    obtain ⟨h1, hN1⟩ := step_passedNoMerge s e hN h
    exact acts_passedNoMerge acts (step s e).1 (pendAfter P e) hN1 h1 hF
  | .write s' :: acts, s, P, hN, h, hF => by
    obtain ⟨-, Q, R, hw, hC, -, -, hF⟩ := hF
    exact acts_passedNoMerge acts s' _ hC.1.1 (write_passedNoMerge hw hN h) hF

/-- The close of a fact keeps `PassedNoMerge` and distinct task ids: its `Settle`, the engine's acts inside it, its
`AgentAvailable`, and the acts after it. -/
theorem close_passedNoMerge (s : State) («at» : Core.Time) (mid post : List Act) (hN : (s.tasks.map (·.id)).Nodup)
    (h : PassedNoMerge s) (hC : CloseOK step «at» mid post s) :
    PassedNoMerge (closeFact step s «at» mid post) ∧ ((closeFact step s «at» mid post).tasks.map (·.id)).Nodup := by
  obtain ⟨-, hM⟩ := hC
  obtain ⟨h1, hN1⟩ := step_passedNoMerge s (NewSettle «at») hN h
  obtain ⟨h2, hN2, -, hpost⟩ := acts_passedNoMerge mid _ [] hN1 h1 hM
  obtain ⟨h3, hN3⟩ := step_passedNoMerge (runActs step (step s (NewSettle «at»)).1 mid)
    (NewAgentAvailable «at» (step s (NewSettle «at»)).1.generation) hN2 h2
  obtain ⟨h4, hN4, -⟩ := acts_passedNoMerge post _ [] hN3 h3 hpost
  exact ⟨h4, hN4⟩

/-- **Every fact keeps `PassedNoMerge`**, from a state whose task ids are distinct (`Inv` holds them so). -/
theorem factOf_passedNoMerge {s : State} {acts : List Act} {«at» : Core.Time} {mid post : List Act}
    (hN : (s.tasks.map (·.id)).Nodup) (h : PassedNoMerge s) (hF : FactActs step «at» mid post s [] acts) :
    PassedNoMerge (factOf step s acts «at» mid post) ∧
      ((factOf step s acts «at» mid post).tasks.map (·.id)).Nodup := by
  obtain ⟨h1, hN1, hc⟩ := acts_passedNoMerge acts s [] hN h hF
  exact close_passedNoMerge _ «at» mid post hN1 h1 hc

/-- **Every run of facts keeps `PassedNoMerge`**, from a state whose task ids are distinct. -/
theorem runFacts_passedNoMerge :
    ∀ (facts : List (List Act × Core.Time × List Act × List Act)) (s : State), (s.tasks.map (·.id)).Nodup →
      PassedNoMerge s → FactsOK step s facts → PassedNoMerge (runFacts step s facts)
  | [], _, _, h, _ => h
  | (acts, «at», mid, post) :: facts, s, hN, h, hok => by
    have hok' : FactActs step «at» mid post s [] acts ∧ FactsOK step (factOf step s acts «at» mid post) facts := hok
    obtain ⟨h1, hN1⟩ := factOf_passedNoMerge hN h hok'.1
    rw [runFacts]
    exact runFacts_passedNoMerge facts _ hN1 h1 hok'.2

/-- The facts a run's contract admits, cut at any length, are admitted too. -/
theorem factsOK_prefix {stepFn : State → Event → State × List Effect} :
    ∀ (facts : List (List Act × Core.Time × List Act × List Act)) (s : State) (k : Nat), FactsOK stepFn s facts →
      FactsOK stepFn s (facts.take k)
  | [], _, _, _ => by rw [List.take_nil]; trivial
  | _ :: _, _, 0, _ => trivial
  | (_, _, _, _) :: facts, _, k + 1, ⟨hF, hrest⟩ => ⟨hF, factsOK_prefix facts _ k hrest⟩

/-- Every state a run of facts reaches, at each of its prefixes, keeps `PassedNoMerge`. -/
theorem runFacts_take_passedNoMerge (facts : List (List Act × Core.Time × List Act × List Act)) (s : State) (k : Nat)
    (hN : (s.tasks.map (·.id)).Nodup) (h : PassedNoMerge s) (hok : FactsOK step s facts) :
    PassedNoMerge (runFacts step s (facts.take k)) :=
  runFacts_passedNoMerge _ s hN h (factsOK_prefix facts s k hok)

instance (s : State) : Decidable (PassedNoMerge s) := by unfold PassedNoMerge; infer_instance

/-! ## The corollary: no passed merge task, so no missing attestation head at one -/

/-- **No passed merge task**: where `PassedNoMerge` holds, no task is both passed and a merge, the configuration the
close's exclusion `MergeMissingAttestationHead` named before `Kept` carried this invariant. -/
theorem no_passed_merge {s : State} (h : PassedNoMerge s) :
    ¬ ∃ t ∈ s.tasks, t.state = TaskPassed ∧ merges t = true := by
  rintro ⟨t, ht, hp, hm⟩
  rw [h t ht hp] at hm
  exact absurd hm (by decide)

end Progress

end Workflow

/-- info: 'ProgressLine.Workflow.Progress.step_passedNoMerge' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms _root_.ProgressLine.Workflow.Progress.step_passedNoMerge
/-- info: 'ProgressLine.Workflow.Progress.write_passedNoMerge' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms _root_.ProgressLine.Workflow.Progress.write_passedNoMerge
/-- info: 'ProgressLine.Workflow.Progress.factOf_passedNoMerge' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms _root_.ProgressLine.Workflow.Progress.factOf_passedNoMerge
/-- info: 'ProgressLine.Workflow.Progress.runFacts_passedNoMerge' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms _root_.ProgressLine.Workflow.Progress.runFacts_passedNoMerge
/-- info: 'ProgressLine.Workflow.Progress.no_passed_merge' does not depend on any axioms -/
#guard_msgs in #print axioms _root_.ProgressLine.Workflow.Progress.no_passed_merge

end ProgressLine
