import Cores.Workflow.DoneKept

/-!
# The walk for 7a(3): a task is made done only past its last step, or by the settle of a plan that attests

`KeepsPast a b`: `b` keeps `a`'s plan, task count and each task's shape (`DoneOnly.shape`), and holds a task done only
where `a` holds it done, `a`'s plan attests, or the task stands past its last step (`DoneKept.TaskPast`). Every
function of the copy keeps it (`KeepsPast.f` for each function `f`, through its body by `kp_step`, the walk
`kd_step` takes in `DoneOnlyWalk.lean`), with what each needs of its arguments:

- the settle's finish (`finishPass`, `finishAttested`, and the merge's gate `mergeAttested` that calls it) makes done
  a passed task whose attestation is complete; it runs only on a plan that attests (`settleAttestations`'s first
  test, `passAttested`'s gate), so it takes that as `ha`;
- a move on (`moveOn`) makes its task done only past its line (`doneState`, `Step.lean:290`), and moves it one place on
  only where it does not stand past its line, so a done task it moves was done where the reference says so;
- a return of the step's own task (`returnWork`) writes it at an earlier place, keeping its state: it takes `hst`,
  that the task, where done, is done in the reference or the plan attests.

The statement over every step is `DoneKeptStep.lean`.
-/

namespace Workflow

set_option linter.unusedSimpArgs false

open DoneOnly DoneKept

namespace DoneKept

/-- `T`, written at index `i` of a stepping from `a`: `a`'s task there in shape, and done only where `a`'s task there
is done, `a`'s plan attests, or `T` stands past its last step. -/
def TaskPast (a : State) (i : Nat) (T : Task) : Prop :=
  shape T = shape (a.tasks.getD i default) ∧
    (T.state = TaskDone → (a.tasks.getD i default).state = TaskDone ∨ a.attests = true ∨ PastLast T)

theorem pastLast_congr {T T' : Task} (hsh : shape T' = shape T) (hat : T'.«at» = T.«at») (h : PastLast T) :
    PastLast T' := by
  unfold PastLast at h ⊢
  rw [hat, (shape_eq hsh).2.2]
  exact h

theorem TaskPast.congr {a : State} {i : Nat} {T T' : Task} (hT : TaskPast a i T) (hsh : shape T' = shape T)
    (hst : T'.state = T.state) (hat : T'.«at» = T.«at») : TaskPast a i T' := by
  refine ⟨hsh.trans hT.1, fun hd => ?_⟩
  rcases hT.2 (hst ▸ hd) with h | h | h
  · exact Or.inl h
  · exact Or.inr (Or.inl h)
  · exact Or.inr (Or.inr (pastLast_congr hsh hat h))

theorem TaskPast.notDone {a : State} {i : Nat} {T T' : Task} (hT : TaskPast a i T) (hsh : shape T' = shape T)
    (hst : T'.state ≠ TaskDone) : TaskPast a i T' :=
  ⟨hsh.trans hT.1, fun hd => absurd hd hst⟩

/-- A task written past its last step, in any state. -/
theorem TaskPast.past {a : State} {i : Nat} {T T' : Task} (hT : TaskPast a i T) (hsh : shape T' = shape T)
    (hp : PastLast T') : TaskPast a i T' :=
  ⟨hsh.trans hT.1, fun _ => Or.inr (Or.inr hp)⟩

/-- A task written in the state of a task done where the reference says so, or of a plan that attests, at any
place. -/
theorem TaskPast.strict {a : State} {i : Nat} {T T' : Task} (hT : TaskPast a i T) (hsh : shape T' = shape T)
    (hst : T'.state = T.state)
    (hs : T.state = TaskDone → (a.tasks.getD i default).state = TaskDone ∨ a.attests = true) : TaskPast a i T' := by
  refine ⟨hsh.trans hT.1, fun hd => ?_⟩
  rcases hs (hst ▸ hd) with h | h
  · exact Or.inl h
  · exact Or.inr (Or.inl h)

/-- A task one place on from a place that is not past its line: where done, done where the reference says so. -/
theorem TaskPast.next {a : State} {i : Nat} {T : Task} (hT : TaskPast a i T) (hn : ¬ PastLast T) :
    TaskPast a i { T with «at» := T.«at» + 1 } := by
  refine TaskPast.strict hT rfl rfl fun hd => ?_
  rcases hT.2 hd with h | h | h
  · exact Or.inl h
  · exact Or.inr h
  · exact absurd h hn

end DoneKept

/-- `b` keeps `a`'s plan, task count and shapes, and holds a task done only as `TaskPast` says. -/
def KeepsPast (a b : Stepping) : Prop :=
  (a.s.tasks.map (·.id)).Nodup ∧ b.s.attests = a.s.attests ∧ b.s.tasks.length = a.s.tasks.length ∧
    ∀ i, TaskPast a.s i (b.s.tasks.getD i default)

/-- A task the stepping from `a` enters: `a`'s task of its id in shape, and done only as `TaskPast` says. -/
abbrev EnterPast (a : Stepping) (t : Task) : Prop := TaskPast a.s (taskIndex a.s.tasks t.id).1 t

theorem KeepsPast.refl (a : Stepping) (hN : (a.s.tasks.map (·.id)).Nodup) : KeepsPast a a :=
  ⟨hN, rfl, rfl, fun _ => ⟨rfl, fun hd => Or.inl hd⟩⟩

theorem KeepsPast.task {a b : Stepping} (h : KeepsPast a b) (i : Nat) : TaskPast a.s i (b.s.tasks.getD i default) :=
  h.2.2.2 i

theorem KeepsPast.shapes {a b : Stepping} (h : KeepsPast a b) : b.s.tasks.map shape = a.s.tasks.map shape := by
  refine List.ext_getElem (by simp [h.2.2.1]) fun i h1 h2 => ?_
  have := (h.task i).1
  simp only [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem (by simpa using h1),
    List.getElem?_eq_getElem (by simpa using h2), Option.getD_some] at this
  simpa using this

theorem KeepsPast.ids {a b : Stepping} (h : KeepsPast a b) : b.s.tasks.map (·.id) = a.s.tasks.map (·.id) :=
  ids_of_shape h.shapes

theorem KeepsPast.index {a b : Stepping} (h : KeepsPast a b) (id : String) :
    taskIndex b.s.tasks id = taskIndex a.s.tasks id :=
  SettleAttest.taskIndex_ids h.ids id

theorem KeepsPast.nodup {a b : Stepping} (h : KeepsPast a b) : (b.s.tasks.map (·.id)).Nodup := by
  rw [h.ids]; exact h.1

/-- A record update that keeps the tasks and the plan. -/
theorem KeepsPast.mk {a x : Stepping} {S : State} {E : List Effect} {t : Core.Time} (h : KeepsPast a x)
    (ht : S.tasks = x.s.tasks) (hat : S.attests = x.s.attests) : KeepsPast a { s := S, effects := E, «at» := t } :=
  ⟨h.1, hat.trans h.2.1, by rw [ht]; exact h.2.2.1, fun i => by rw [ht]; exact h.task i⟩

/-- A record update that writes one task `TaskPast` holds of, keeping the plan. -/
theorem KeepsPast.put {a x : Stepping} {S : State} {E : List Effect} {t : Core.Time} {i : Nat} {T : Task}
    (h : KeepsPast a x) (ht : S.tasks = putTask x.s.tasks i T) (hat : S.attests = x.s.attests)
    (hT : TaskPast a.s i T) : KeepsPast a { s := S, effects := E, «at» := t } := by
  refine ⟨h.1, hat.trans h.2.1, by rw [ht, putTask, List.length_set]; exact h.2.2.1, fun j => ?_⟩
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

/-- A record whose tasks and plan are another's. -/
theorem KeepsPast.same {a x y : Stepping} (h : KeepsPast a x) (ht : y.s.tasks = x.s.tasks)
    (hat : y.s.attests = x.s.attests) : KeepsPast a y :=
  ⟨h.1, hat.trans h.2.1, by rw [ht]; exact h.2.2.1, fun i => by rw [ht]; exact h.task i⟩

/-- S3 (point 3): a stepping `y` with the tasks of a stepping `x` from `a` written back, its plan `x`'s (the entry of a
stale step's held start keeps every task as it stood, `agentAvailable`). -/
theorem KeepsPast.withTasks {a x y : Stepping} (hx : KeepsPast a x) (hy : y.s.attests = x.s.attests) :
    KeepsPast a { y with s.tasks := x.s.tasks } :=
  KeepsPast.mk hx rfl hy

theorem KeepsPast.fresh_id {a x : Stepping} (h : KeepsPast a x) (id : String) :
    EnterPast a (x.s.tasks.getD (taskIndex x.s.tasks id).1 default) := by
  have hi := Rows.taskIndex_getD_self x.s.tasks id
  show TaskPast a.s (taskIndex a.s.tasks (x.s.tasks.getD (taskIndex x.s.tasks id).1 default).id).1 _
  rw [← h.index, hi]
  exact h.task _

theorem KeepsPast.fresh_at {a x : Stepping} (h : KeepsPast a x) {ti : Nat} (hti : ti < x.s.tasks.length) :
    EnterPast a (x.s.tasks.getD ti default) := by
  show TaskPast a.s (taskIndex a.s.tasks (x.s.tasks.getD ti default).id).1 _
  rw [← h.index, Rows.taskIndex_nodup h.nodup hti]
  exact h.task ti

theorem EnterPast.congr {a : Stepping} {t t' : Task} (ht : EnterPast a t) (hsh : shape t' = shape t)
    (hst : t'.state = t.state) (hat : t'.«at» = t.«at») : EnterPast a t' := by
  show TaskPast a.s (taskIndex a.s.tasks t'.id).1 t'
  rw [(shape_eq hsh).1]
  exact TaskPast.congr ht hsh hst hat

theorem EnterPast.notDone {a : Stepping} {t t' : Task} (ht : EnterPast a t) (hsh : shape t' = shape t)
    (hst : t'.state ≠ TaskDone) : EnterPast a t' := by
  show TaskPast a.s (taskIndex a.s.tasks t'.id).1 t'
  rw [(shape_eq hsh).1]
  exact TaskPast.notDone ht hsh hst

theorem EnterPast.fresh {a y z : Stepping} (hy : KeepsPast a y) (hz : KeepsPast a z) (id : String) :
    EnterPast a (y.s.tasks.getD (taskIndex z.s.tasks id).1 default) := by
  rw [hz.index, ← hy.index]
  exact KeepsPast.fresh_id hy id

theorem EnterPast.fresh_ref {s : State} {E : List Effect} {t : Core.Time} (hN : (s.tasks.map (·.id)).Nodup)
    (id : String) : EnterPast { s, effects := E, «at» := t } (s.tasks.getD (taskIndex s.tasks id).1 default) :=
  KeepsPast.fresh_id (KeepsPast.refl { s, effects := E, «at» := t } hN) id

/-! ### The functions that keep the tasks -/

theorem KeepsPast.emit {a x : Stepping} {f : Effect} (h : KeepsPast a x) : KeepsPast a (emit x f).2 := by
  rw [emit_eq]; exact KeepsPast.mk h rfl rfl

theorem KeepsPast.spend {a x : Stepping} {r : Report} (h : KeepsPast a x) : KeepsPast a (spend x r) :=
  KeepsPast.mk h rfl rfl

theorem KeepsPast.owe {a x : Stepping} {k : EffectKind} {o : Owe} (h : KeepsPast a x) : KeepsPast a (owe x k o) := by
  rw [owe_eq]; exact KeepsPast.mk h rfl rfl

theorem KeepsPast.mootOwed {a x : Stepping} {m : Owed → Bool} {by_ : Core.Withdrawal} (h : KeepsPast a x) :
    KeepsPast a (mootOwed x m by_) := by
  rw [mootOwed_eq]; exact KeepsPast.mk h rfl rfl

theorem KeepsPast.leftFrom {a x : Stepping} {t : Task} {d : Int64} (h : KeepsPast a x) :
    KeepsPast a (leftFrom x t d) := by
  unfold Workflow.leftFrom
  split
  · exact KeepsPast.mootOwed h
  · exact h

theorem KeepsPast.closeOwed {a x : Stepping} {m : Owed → Bool} {outcome : Core.Outcome} (h : KeepsPast a x) :
    KeepsPast a (closeOwed x m outcome) := by
  rw [closeOwed_eq]; exact KeepsPast.mk h rfl rfl

theorem KeepsPast.tellEnded {a x : Stepping} {n : Notice} (h : KeepsPast a x) : KeepsPast a (tellEnded x n) := by
  unfold Workflow.tellEnded
  split
  · exact KeepsPast.emit h
  · exact h

theorem KeepsPast.forgetRunningAgent {a x : Stepping} {task : String} (h : KeepsPast a x) :
    KeepsPast a (forgetRunningAgent x task) := by
  obtain ⟨ra, hra⟩ := forgetRunningAgent_eq x task
  rw [hra]
  exact KeepsPast.mk h rfl rfl

theorem KeepsPast.rememberRunningAgent {a x : Stepping} {t : Task} {step : LineStep} {claim : String}
    (h : KeepsPast a x) : KeepsPast a (rememberRunningAgent x t step claim) := by
  obtain ⟨ra, hra⟩ := rememberRunningAgent_eq x t step claim
  rw [hra]
  exact KeepsPast.mk h rfl rfl

theorem KeepsPast.rememberHeldRetroAgent {a x : Stepping} {task : String} (h : KeepsPast a x) :
    KeepsPast a (rememberHeldRetroAgent x task) := by
  obtain ⟨ra, hra⟩ := rememberHeldRetroAgent_eq x task
  rw [hra]
  exact KeepsPast.mk h rfl rfl

theorem KeepsPast.removeAgentWait {a x : Stepping} {i : Nat} (h : KeepsPast a x) :
    KeepsPast a (removeAgentWait x i) :=
  KeepsPast.mk h rfl rfl

theorem KeepsPast.mootAgentWait {a x : Stepping} {i : Nat} {by_ : Core.Withdrawal} (h : KeepsPast a x) :
    KeepsPast a (mootAgentWait x i by_) := by
  unfold Workflow.mootAgentWait
  exact KeepsPast.removeAgentWait (KeepsPast.emit h)

theorem KeepsPast.setAgentWaitFailure {a x : Stepping} {episode : Core.EffectID} {failed : FailedInput}
    (h : KeepsPast a x) : KeepsPast a (setAgentWaitFailure x episode failed) := by
  rcases setAgentWaitFailure_spec x episode failed with he | ⟨j, w, -, -, he⟩
  · rw [he]; exact h
  · rw [he]; exact KeepsPast.mk h rfl rfl

theorem KeepsPast.markAgentWait {a q : Stepping} {from_ : Nat} {id : String} {why : FailedInput}
    (h : KeepsPast a q) : KeepsPast a (markAgentWait q from_ id why) := by
  obtain ⟨ws, hws⟩ := markAgentWait_eq q from_ id why
  rw [hws]
  exact KeepsPast.mk h rfl rfl

theorem KeepsPast.oweFailedFrom {a x : Stepping} {«from» : Nat} {id : String} {why : FailedInput}
    (h : KeepsPast a x) : KeepsPast a { x with effects := oweFailedFrom x.effects «from» id why } :=
  KeepsPast.mk h rfl rfl

/-! ### Through the copy's `do` blocks: `kd_step`'s combinators (`DoneOnlyWalk.lean`), for `KeepsPast` -/

def KeepsPastP (a : Stepping) (p : Bool × Stepping) : Prop := KeepsPast a p.2

def KeepsPastStep (a : Stepping) : ForInStep Stepping → Prop
  | .yield y => KeepsPast a y
  | .done y => KeepsPast a y

def KeepsPastStepM (a : Stepping) {β : Type} : ForInStep (Stepping × β) → Prop
  | .yield z => KeepsPast a z.1
  | .done z => KeepsPast a z.1

def OptKeepsPast (a : Stepping) (o : Option (Bool × Stepping)) : Prop := ∀ r, o = some r → KeepsPastP a r

def OptKeepsPastStep (a : Stepping) {β : Type} : ForInStep (Option (Bool × Stepping) × β) → Prop
  | .yield z => OptKeepsPast a z.1
  | .done z => OptKeepsPast a z.1

theorem kp_ite {a x y : Stepping} {c : Prop} [Decidable c] (hx : KeepsPast a x) (hy : KeepsPast a y) :
    KeepsPast a (if c then x else y) := by
  split
  · exact hx
  · exact hy

theorem kp_bind {a : Stepping} {m : Id Stepping} {k : Stepping → Id Stepping} (hm : KeepsPast a m)
    (hk : ∀ y, KeepsPast a y → KeepsPast a (k y)) : KeepsPast a (m >>= k) := hk _ hm

theorem kpP_bind {a : Stepping} {m : Id Stepping} {k : Stepping → Id (Bool × Stepping)} (hm : KeepsPast a m)
    (hk : ∀ y, KeepsPast a y → KeepsPastP a (k y)) : KeepsPastP a (m >>= k : Id (Bool × Stepping)) := hk _ hm

theorem kp_pure {a x : Stepping} (h : KeepsPast a x) : KeepsPast a (Pure.pure x : Id Stepping) := h

theorem kp_run {a : Stepping} {x : Id Stepping} (h : KeepsPast a x) : KeepsPast a (Id.run x) := h

theorem kpP_run {a : Stepping} {x : Id (Bool × Stepping)} (h : KeepsPastP a x) : KeepsPastP a (Id.run x) := h

theorem kpP_pure {a x : Stepping} {b : Bool} (h : KeepsPast a x) :
    KeepsPastP a (Pure.pure (b, x) : Id (Bool × Stepping)) := h

theorem kpP_mk {a x : Stepping} {b : Bool} (h : KeepsPast a x) : KeepsPastP a (b, x) := h

theorem kpP_ite {a : Stepping} {x y : Id (Bool × Stepping)} {c : Prop} [Decidable c] (hx : KeepsPastP a x)
    (hy : KeepsPastP a y) : KeepsPastP a (if c then x else y) := by
  split
  · exact hx
  · exact hy

theorem kp_forIn {α : Type} {a init : Stepping} {l : List α} {f : α → Stepping → Id (ForInStep Stepping)}
    (h0 : KeepsPast a init) (hf : ∀ x ∈ l, ∀ y, KeepsPast a y → KeepsPastStep a (f x y)) :
    KeepsPast a (forIn l init f) := by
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
    (h0 : KeepsPast a init) (hf : ∀ x, ∀ y, KeepsPast a y → KeepsPastStep a (f x y)) :
    KeepsPast a (forIn [:n] init f) := by
  rw [Std.Legacy.Range.forIn_eq_forIn_range']
  exact kp_forIn h0 fun x _ y hy => hf x y hy

theorem kp_forIn_fst {α β : Type} {a : Stepping} {init : Stepping × β} {l : List α}
    {f : α → Stepping × β → Id (ForInStep (Stepping × β))} (h0 : KeepsPast a init.1)
    (hf : ∀ x ∈ l, ∀ y : Stepping × β, KeepsPast a y.1 → KeepsPastStepM a (f x y)) :
    KeepsPast a (Id.run (forIn l init f)).1 := by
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
    (hm : KeepsPast a (Id.run m).1) (hk : ∀ y : Stepping × β, KeepsPast a y.1 → KeepsPast a (k y)) :
    KeepsPast a (m >>= k : Id Stepping) := hk _ hm

theorem kpStepM_yield {β : Type} {a x : Stepping} {b : β} (h : KeepsPast a x) :
    KeepsPastStepM a (Pure.pure (ForInStep.yield ⟨x, b⟩) : Id _) := h

theorem kpStepM_done {β : Type} {a x : Stepping} {b : β} (h : KeepsPast a x) :
    KeepsPastStepM a (Pure.pure (ForInStep.done ⟨x, b⟩) : Id _) := h

theorem kpStepM_yield_var {β : Type} {a : Stepping} {y : Stepping × β} (h : KeepsPast a y.1) :
    KeepsPastStepM a (Pure.pure (ForInStep.yield y) : Id _) := h

theorem kpStepM_done_var {β : Type} {a : Stepping} {y : Stepping × β} (h : KeepsPast a y.1) :
    KeepsPastStepM a (Pure.pure (ForInStep.done y) : Id _) := h

theorem kpStep_bind {a : Stepping} {m : Id Stepping} {k : Stepping → Id (ForInStep Stepping)}
    (hm : KeepsPast a m) (hk : ∀ y, KeepsPast a y → KeepsPastStep a (k y)) :
    KeepsPastStep a (m >>= k : Id (ForInStep Stepping)) := hk _ hm

theorem kpStep_yield {a y : Stepping} (h : KeepsPast a y) :
    KeepsPastStep a (Pure.pure (ForInStep.yield y) : Id _) := h

theorem kpStep_done {a y : Stepping} (h : KeepsPast a y) : KeepsPastStep a (Pure.pure (ForInStep.done y) : Id _) := h

theorem kpStep_ite {a : Stepping} {x y : Id (ForInStep Stepping)} {c : Prop} [Decidable c] (hx : KeepsPastStep a x)
    (hy : KeepsPastStep a y) : KeepsPastStep a (if c then x else y) := by
  split
  · exact hx
  · exact hy

theorem optKp_forIn {α β : Type} {a : Stepping} {init : Option (Bool × Stepping) × β} {l : List α}
    {f : α → Option (Bool × Stepping) × β → Id (ForInStep (Option (Bool × Stepping) × β))}
    (h0 : OptKeepsPast a init.1)
    (hf : ∀ x ∈ l, ∀ y : Option (Bool × Stepping) × β, OptKeepsPast a y.1 → OptKeepsPastStep a (f x y)) :
    OptKeepsPast a (Id.run (forIn l init f)).1 := by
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
    {k : Option (Bool × Stepping) × β → Id (Bool × Stepping)} (hm : OptKeepsPast a (Id.run m).1)
    (hk : ∀ y : Option (Bool × Stepping) × β, OptKeepsPast a y.1 → KeepsPastP a (k y)) :
    KeepsPastP a (m >>= k : Id (Bool × Stepping)) := hk _ hm

theorem optKpStep_done {β : Type} {a x : Stepping} {b : Bool} {c : β} (h : KeepsPast a x) :
    OptKeepsPastStep a (Pure.pure (ForInStep.done (some (b, x), c)) : Id _) := by
  intro r hr
  cases hr
  exact h

theorem optKpStep_yield_none {β : Type} {a : Stepping} {c : β} :
    OptKeepsPastStep a (Pure.pure (ForInStep.yield (none, c)) : Id _) := by
  intro r hr
  cases hr

theorem optKpStep_yield_same {β : Type} {a : Stepping} {o : Option (Bool × Stepping)} {c : β}
    (h : OptKeepsPast a o) : OptKeepsPastStep a (Pure.pure (ForInStep.yield (o, c)) : Id _) := h

theorem optKp_some {a : Stepping} {o : Option (Bool × Stepping)} {r : Bool × Stepping} (h : OptKeepsPast a o)
    (hr : o = some r) : KeepsPastP a (Pure.pure r : Id (Bool × Stepping)) := h r hr

theorem optKp_none {a : Stepping} : OptKeepsPast a none := by
  intro r hr
  cases hr

set_option hygiene false in
open Lean Elab Tactic Meta in
/-- One step of `KeepsPast` and its kin by the head of the term the goal names: `kd_step`'s dispatch
(`DoneOnlyWalk.lean`), with the lemma `KeepsPast.f` for each function `f` of the copy, a record update by
`KeepsPast.mk` or, where it writes a task, `KeepsPast.put`, and a written task that keeps its shape, state and place
(`TaskPast.congr`) or is not done (`TaskPast.notDone`). A task written otherwise is left to the caller. -/
elab "kp_step" : tactic => withMainContext do
  let tgt := (← instantiateMVars (← getMainTarget)).consumeMData
  if tgt.isForall then
    evalTactic (← `(tactic| intros))
    return
  unless tgt.isApp do throwError "kp_step: no step for the goal {tgt}"
  let pred := tgt.getAppFn.constName?
  if pred == some ``Workflow.DoneKept.TaskPast then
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
      evalTactic (← `(tactic| refine KeepsPast.task ?_ _))
      return
    if hd == some ``Workflow.Task.mk then
      evalTactic (← `(tactic| first
        | (refine TaskPast.congr (KeepsPast.task ?_ _) rfl rfl rfl)
        | (refine TaskPast.notDone (KeepsPast.task ?_ _) rfl (by dsimp only; decide))
        | fail "kp_step: no closer"))
      return
    throwError "kp_step: no closer for {T}"
  if pred == some ``Workflow.EnterPast then
    let T := tgt.appArg!.consumeMData
    let hd := T.getAppFn.constName?
    if hd == some ``List.getD then
      evalTactic (← `(tactic| first
        | refine EnterPast.fresh ?_ ?_ _
        | exact EnterPast.fresh_ref (by assumption) _
        | fail "kp_step: no closer"))
      return
    if hd == some ``Workflow.Task.mk then
      evalTactic (← `(tactic| first
        | (refine EnterPast.congr (EnterPast.fresh ?_ ?_ _) rfl rfl rfl)
        | (refine EnterPast.notDone (EnterPast.fresh ?_ ?_ _) rfl (by dsimp only; decide))
        | (refine EnterPast.congr (EnterPast.fresh_ref (by assumption) _) rfl rfl rfl)
        | (refine EnterPast.notDone (EnterPast.fresh_ref (by assumption) _) rfl (by dsimp only; decide))
        | fail "kp_step: no closer"))
      return
    throwError "kp_step: no closer for {T}"
  unless pred == some ``Workflow.KeepsPast || pred == some ``Workflow.KeepsPastP ||
      pred == some ``Workflow.KeepsPastStep || pred == some ``Workflow.KeepsPastStepM ||
      pred == some ``Workflow.OptKeepsPast || pred == some ``Workflow.OptKeepsPastStep do
    throwError "kp_step: no step for the goal {tgt}"
  let x := tgt.appArg!.consumeMData
  if x.isFVar then
    evalTactic (← `(tactic| assumption))
    return
  if pred == some ``Workflow.KeepsPast && tgt.appFn!.appArg!.consumeMData == x then
    evalTactic (← `(tactic| exact KeepsPast.refl _ (by assumption)))
    return
  if x.isLet then
    evalTactic (← `(tactic| dsimp only))
    return
  if pred == some ``Workflow.OptKeepsPast then
    evalTactic (← `(tactic| first | exact optKp_none | apply optKp_forIn))
    return
  if pred == some ``Workflow.KeepsPastStepM then
    let hd := x.getAppFn.constName?
    let y := if hd == some ``Pure.pure then x.appArg! else x
    match y.getAppFn.constName? with
    | some ``ForInStep.done =>
      evalTactic (← `(tactic| first | (apply kpStepM_done_var; assumption) | apply kpStepM_done))
    | some ``ForInStep.yield =>
      evalTactic (← `(tactic| first | (apply kpStepM_yield_var; assumption) | apply kpStepM_yield))
    | _ => evalTactic (← `(tactic| split))
    return
  if pred == some ``Workflow.OptKeepsPastStep then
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
      if pred == some ``Workflow.KeepsPast then `(tactic| first | split | apply kp_ite)
      else if pred == some ``Workflow.KeepsPastP then `(tactic| first | split | apply kpP_ite)
      else if pred == some ``Workflow.KeepsPastStep then `(tactic| first | split | apply kpStep_ite)
      else `(tactic| split)
    | some ``dite => `(tactic| split)
    | some c =>
      if isMatcherCore env c then `(tactic| split)
      else if c == ``Bind.bind then
        if pred == some ``Workflow.KeepsPastP then `(tactic| first | apply kpP_bind | apply kpP_bind_early)
        else if pred == some ``Workflow.KeepsPastStep then `(tactic| apply kpStep_bind)
        else `(tactic| first | apply kp_bind | apply kp_bind_fst)
      else if c == ``ForIn.forIn then `(tactic| first | apply kp_forIn | apply kp_forIn_range)
      else if c == ``Prod.fst then
        if x.appArg!.isFVar then `(tactic| assumption)
        else if x.appArg!.isAppOf ``Prod.mk then `(tactic| dsimp only)
        else `(tactic| apply kp_forIn_fst)
      else if c == ``Id.run then
        if pred == some ``Workflow.KeepsPastP then `(tactic| apply kpP_run) else `(tactic| apply kp_run)
      else if c == ``Pure.pure then
        if pred == some ``Workflow.KeepsPastStep then
          match x.appArg!.getAppFn.constName? with
          | some ``ForInStep.yield => `(tactic| apply kpStep_yield)
          | _ => `(tactic| apply kpStep_done)
        else if pred == some ``Workflow.KeepsPastP then
          if x.appArg!.isFVar then `(tactic| (apply optKp_some <;> assumption)) else `(tactic| apply kpP_pure)
        else `(tactic| apply kp_pure)
      else if c == ``Prod.mk then `(tactic| apply kpP_mk)
      else if c == ``Prod.snd then do
        let inner := match x with
          | .proj _ _ e => e
          | _ => x.appArg!
        match inner.getAppFn.constName? with
        | some ``Workflow.emit => `(tactic| refine KeepsPast.emit ?_)
        | some c' =>
          let lemma := mkIdent (Name.str `Workflow.KeepsPast c'.componentsRev.head!.toString)
          `(tactic| (show KeepsPastP _ _; apply $lemma))
        | none => throwError "kp_step: no step for {x}"
      else if c == ``Workflow.Stepping.mk then
        `(tactic| first
          | refine KeepsPast.mk ?_ rfl rfl
          | refine KeepsPast.put ?_ rfl rfl ?_
          | exact KeepsPast.mk (KeepsPast.refl _ (by assumption)) rfl rfl
          | refine KeepsPast.put (KeepsPast.refl _ (by assumption)) rfl rfl ?_
          | refine KeepsPast.withTasks ?_ (enterReady_attests _ _ _ _ _ _ _ _ _ _)
          | fail "kp_step: no step")
      else do
        let lemma := mkIdent (Name.str `Workflow.KeepsPast c.componentsRev.head!.toString)
        `(tactic| apply $lemma)
    | none => throwError "kp_step: no step for {x}" : TacticM (TSyntax `tactic))
  evalTactic t

/-! ### The functions of the copy, through their bodies -/

theorem KeepsPast.mootAgentTask {a x : Stepping} {task : String} {by_ : Core.Withdrawal} (h : KeepsPast a x) :
    KeepsPast a (mootAgentTask x task by_) := by
  ok_unfold [Workflow.mootAgentTask, Workflow.withdrawAgentWaits]
  repeat' kp_step

theorem KeepsPast.tellInputHead {a x : Stepping} {input source verdict head : String} (h : KeepsPast a x) :
    KeepsPast a (tellInputHead x input source verdict head) := by
  ok_unfold [Workflow.tellInputHead]
  repeat' kp_step

theorem KeepsPast.queueAttestationRead {a x : Stepping} {s' : State} {t : Task} (h : KeepsPast a x) :
    KeepsPast a (queueAttestationRead x s' t) := by
  ok_unfold [Workflow.queueAttestationRead]
  repeat' kp_step

theorem KeepsPast.readForward {a x : Stepping} {t : Task} {head : String} (h : KeepsPast a x) :
    KeepsPast a (readForward x t head) :=
  readForward_of (P := KeepsPast a) h (fun _ _ => KeepsPast.emit h) t head

theorem KeepsPast.waitAttestation {a x : Stepping} {ti : Nat} (h : KeepsPast a x) :
    KeepsPast a (waitAttestation x ti) := by
  ok_unfold [Workflow.waitAttestation]
  repeat' kp_step

theorem KeepsPast.clearRejoinedRound {a x : Stepping} {t : Task} {place : Int64} {step : LineStep}
    (h : KeepsPast a x) : KeepsPast a (clearRejoinedRound x t place step) := by
  obtain ⟨rows, linked, hr⟩ := clearRejoinedRound_frame x t place step
  rw [hr]; exact h

theorem KeepsPast.waitVerifying {a x : Stepping} {ti : Nat} (h : KeepsPast a x) : KeepsPast a (waitVerifying x ti) := by
  ok_unfold [Workflow.waitVerifying]
  repeat' kp_step

theorem KeepsPast.rejoinAttester {a x : Stepping} {ti : Nat} {c : Bool} (h : KeepsPast a x) :
    KeepsPast a (rejoinAttester x ti c) := by
  ok_unfold [Workflow.rejoinAttester]
  repeat' kp_step

theorem KeepsPast.joinCarried {a x : Stepping} (h : KeepsPast a x) : KeepsPast a (joinCarried x) := by
  ok_unfold [Workflow.joinCarried]
  repeat' kp_step

theorem KeepsPast.releaseVerifying {a x : Stepping} (h : KeepsPast a x) : KeepsPast a (releaseVerifying x) := by
  ok_unfold [Workflow.releaseVerifying]
  repeat' kp_step

theorem KeepsPast.endOverRuns {a x : Stepping} {starting : Option StartPlace} (h : KeepsPast a x) :
    KeepsPast a (endOverRuns x starting) := by
  ok_unfold [Workflow.endOverRuns]
  repeat' kp_step

theorem KeepsPast.tellPullRequestAtAnotherHead {a x : Stepping} {t : Task} {c : String} {pr : PullRequest}
    (h : KeepsPast a x) : KeepsPast a (tellPullRequestAtAnotherHead x t c pr) := by
  ok_unfold [Workflow.tellPullRequestAtAnotherHead]
  repeat' kp_step

theorem KeepsPast.tellStuckMergeState {a x : Stepping} {t : Task} {row : Row} {r : Round} {by_ : String}
    (h : KeepsPast a x) : KeepsPast a (tellStuckMergeState x t row r by_) := by
  ok_unfold [Workflow.tellStuckMergeState]
  repeat' kp_step

theorem KeepsPast.openRound {a x : Stepping} {ti : Nat} {w : StepRecord} (h : KeepsPast a x) :
    KeepsPast a (openRound x ti w) := by
  ok_unfold [Workflow.openRound]
  repeat' kp_step

theorem KeepsPast.stuckRound {a x : Stepping} {t : Task} {row : Row} {r : Round} {by_ : String}
    (h : KeepsPast a x) : KeepsPast a (stuckRound x t row r by_) := by
  ok_unfold [Workflow.stuckRound]
  repeat' kp_step

theorem KeepsPast.holdRetro {a x : Stepping} {ti : Nat} {t : Task} {hold : RetroHold} {n : Notice}
    (h : KeepsPast a x) (ht : TaskPast a.s ti t) : KeepsPast a (holdRetro x ti t hold n) := by
  ok_unfold [Workflow.holdRetro]
  repeat' kp_step
  all_goals first
    | exact TaskPast.notDone ht rfl (by dsimp only; decide)
    | (split <;> exact TaskPast.notDone ht rfl (by dsimp only; decide))

theorem KeepsPast.awaitChildren {a x : Stepping} {ti : Nat} {t : Task} {mb : Bool} {c : Handoff} {reason : String}
    {n : Notice} (h : KeepsPast a x) (ht : TaskPast a.s ti t) : KeepsPast a (awaitChildren x ti t mb c reason n) := by
  ok_unfold [Workflow.awaitChildren]
  repeat' kp_step
  all_goals exact TaskPast.notDone ht rfl (by dsimp only; decide)

theorem KeepsPast.holdsStart {a x : Stepping} {t : Task} {mb : Bool} {c : Handoff} {reason : String} {n : Notice}
    (h : KeepsPast a x) (ht : EnterPast a t) : KeepsPastP a (holdsStart x t mb c reason n) := by
  have hti : TaskPast a.s (taskIndex x.s.tasks t.id).1 t := by rw [h.index]; exact ht
  show KeepsPastP a _
  ok_unfold [Workflow.holdsStart]
  repeat' kp_step
  all_goals first
    | exact hti
    | exact TaskPast.congr hti rfl rfl rfl

theorem KeepsPast.takeMerge {a x : Stepping} {t : Task} {step : LineStep} {claim : String} {n : Notice}
    (h : KeepsPast a x) (ht : EnterPast a t) : KeepsPast a (takeMerge x t step claim n) := by
  have hti : TaskPast a.s (taskIndex x.s.tasks t.id).1 t := by rw [h.index]; exact ht
  ok_unfold [Workflow.takeMerge]
  repeat' kp_step
  all_goals exact TaskPast.notDone hti rfl (by dsimp only; decide)

theorem KeepsPast.waitAgent {a x : Stepping} {t : Task} {step : LineStep} {start : Owe} {since : Core.Time}
    (h : KeepsPast a x) (ht : EnterPast a t) : KeepsPast a (waitAgent x t step start since) := by
  ok_unfold [Workflow.waitAgent]
  repeat' kp_step
  all_goals (rw [(KeepsPast.emit (KeepsPast.mootAgentTask h)).index]; exact TaskPast.congr ht rfl rfl rfl)

theorem KeepsPast.enterReady {a x : Stepping} {t : Task} {step : LineStep} {claim reason : String}
    {movedBack fromAgent : Bool} {carried : Handoff} {ended : Notice} {failed : FailedInput} (h : KeepsPast a x)
    (ht : EnterPast a t) : KeepsPast a (enterReady x t step claim movedBack carried reason ended fromAgent failed) := by
  ok_unfold [Workflow.enterReady]
  dsimp only
  repeat' kp_step
  all_goals exact ht

/-- S3: telling the merger writes no task and not the plan. -/
theorem KeepsPast.tellMerger {a x : Stepping} {ti : Nat} (h : KeepsPast a x) : KeepsPast a (tellMerger x ti) :=
  KeepsPast.same h (Rows.tellMerger_tasks x ti) (tellMerger_attests x ti)

/-- S3 (points 1-3): the start of the first stale step keeps every task as it stood, and the plan. -/
theorem KeepsPast.oweRerun {a x : Stepping} {ti : Nat} (h : KeepsPast a x) :
    KeepsPast a (oweRerun x ti) :=
  KeepsPast.same h (Rows.oweRerun_tasks x ti) (oweRerun_attests x ti)

theorem KeepsPast.withdrawAgentWaits {a x : Stepping} {which : AgentWaiter → Bool} {by_ : Core.Withdrawal}
    (h : KeepsPast a x) : KeepsPast a (withdrawAgentWaits x which by_) := by
  ok_unfold [Workflow.withdrawAgentWaits]
  repeat' kp_step

/-- S3: a reset's withdrawal of the reruns' unrun starts writes no task. -/
theorem KeepsPast.supersedeReruns {a x : Stepping} {t : Task} (h : KeepsPast a x) :
    KeepsPast a (supersedeReruns x t) := by
  ok_unfold [Workflow.supersedeReruns]
  repeat' kp_step

/-- 08819779: the bind of a task's merge to its own pull request writes that task's binding alone. -/
theorem KeepsPast.bindMergePull {a x : Stepping} {ti : Nat} (h : KeepsPast a x) : KeepsPast a (bindMergePull x ti) := by
  ok_unfold [Workflow.bindMergePull, Workflow.boundToOwn]
  repeat' kp_step

/-- 08819779: the join of a reset's stale steps writes the task's reruns and their reason alone, withdraws the reruns'
unrun starts and starts the first. -/
theorem KeepsPast.bindReruns {a x : Stepping} {ti : Nat} {why : String} {stale : List Int64} {newCommit : Bool}
    (h : KeepsPast a x) : KeepsPast a (bindReruns x ti why stale newCommit) := by
  ok_unfold [Workflow.bindReruns, Workflow.withoutReruns]
  repeat' kp_step

/-- S3: a reset's rerun binds the task's merge, joins the stale steps and tells the merger: it makes no task done. -/
theorem KeepsPast.rerunAgain {a x : Stepping} {ti : Nat} {why : String} {stale : List Int64} {newCommit : Bool}
    (h : KeepsPast a x) : KeepsPast a (rerunAgain x ti why stale newCommit) := by
  ok_unfold [Workflow.rerunAgain]
  repeat' kp_step

/-- a0b5c07f: the reset of a replacement pull request at a task's merge writes that task's binding and reruns, the
approval and the reviewer's decision taken back, and makes no task done. -/
theorem KeepsPast.resetForReplacement {a x : Stepping} {ti : Nat} (h : KeepsPast a x) :
    KeepsPast a (resetForReplacement x ti) := by
  ok_unfold [Workflow.resetForReplacement, Workflow.boundToOwn]
  repeat' kp_step

/-- S3 (R1): what follows an entry makes no task done and keeps the plan: the start of the first stale step keeps every
task as it stood, and since a0b5c07f (commit 250e434d) a reset recorded before the merge runs its stale steps again
(`rerunAgain`), writing that task's binding and reruns alone. -/
theorem KeepsPast.afterEntry {a x : Stepping} {t : Task} {step : LineStep} (h : KeepsPast a x) :
    KeepsPast a (afterEntry x t step) := by
  unfold Workflow.afterEntry
  split
  · exact h
  · dsimp only
    split
    · split
      · exact h
      · exact KeepsPast.rerunAgain h
    · exact KeepsPast.tellMerger (KeepsPast.oweRerun h)

/-- S3: leaving the merge's reruns writes only the task's reruns. -/
theorem KeepsPast.clearReruns {a x : Stepping} {ti : Nat} (h : KeepsPast a x) : KeepsPast a (clearReruns x ti) :=
  KeepsPast.put (i := ti) h rfl rfl (TaskPast.congr (h.task ti) rfl rfl rfl)

/-- S3 (point 2): a stale step's pass at the merge writes only the task's reruns, then the next rerun starts, or, past
the last rerun of a task whose own pull request merged to main, the merge already made is taken (bc1627a4). -/
theorem KeepsPast.rerunPassed {a x : Stepping} {ti : Nat} {place : Int64} {w : StepRecord} (h : KeepsPast a x) :
    KeepsPast a (rerunPassed x ti place w) := by
  rw [Rows.rerunPassed_eq]
  split
  · exact h
  · rename_i hh
    have hp : KeepsPast a { x with s.tasks := putTask x.s.tasks ti (Rows.passedRerun x ti) } :=
      KeepsPast.put (i := ti) h rfl rfl (TaskPast.congr (h.task ti) rfl rfl rfl)
    have hE : KeepsPast a (Rows.rerunEnded x ti w) := KeepsPast.emit (KeepsPast.forgetRunningAgent hp)
    split
    · have hk : (taskIndex a.s.tasks (Rows.passedRerun x ti).id).1 = ti := by
        rw [← h.index]; exact Rows.taskIndex_nodup h.nodup (Rows.rerunPassed_lt hh)
      refine KeepsPast.takeMerge hE ?_
      show TaskPast a.s (taskIndex a.s.tasks (Rows.passedRerun x ti).id).1 _
      rw [hk]
      exact TaskPast.congr (h.task ti) rfl rfl rfl
    · exact KeepsPast.tellMerger (KeepsPast.oweRerun hE)

theorem KeepsPast.roundOpens {a x : Stepping} {ti : Nat} {by_ : String} {w : StepRecord} (h : KeepsPast a x) :
    KeepsPast a (roundOpens x ti by_ w) := by
  unfold Workflow.roundOpens
  split
  · exact KeepsPast.openRound h
  · exact h

/-- INFRA-6532 spec R7 (revised 2026-12-19): the completion's clear of the task's round obligation writes only the
task's `round`. -/
theorem KeepsPast.clearRound {a x : Stepping} {ti : Nat} (h : KeepsPast a x) : KeepsPast a (clearRound x ti) :=
  KeepsPast.put (i := ti) h rfl rfl (TaskPast.congr (h.task ti) rfl rfl rfl)

/-- The end of the round obligation emits its moot and writes only the task's `round`. -/
theorem KeepsPast.endRound {a x : Stepping} {ti : Nat} (h : KeepsPast a x) : KeepsPast a (endRound x ti) := by
  ok_unfold [Workflow.endRound]
  repeat' kp_step

theorem KeepsPast.enter {a x : Stepping} {t : Task} {movedBack : Bool} {carried : Handoff} {reason : String}
    {ended : Notice} (h : KeepsPast a x) (ht : EnterPast a t) :
    KeepsPast a (enter x t movedBack carried reason ended) := by
  ok_unfold [Workflow.enter]
  repeat' kp_step
  all_goals first
    | (guard_target =ₛ EnterPast a t; exact ht)
    | exact KeepsPast.fresh_id (KeepsPast.holdsStart (KeepsPast.forgetRunningAgent h) ht) t.id

/-- The settle's finish, on a plan that attests: it keeps the plan, the task count and the shapes
(`KeepsDone.finishAttested` from its own stepping), and every task it makes done is of a plan that attests. -/
theorem KeepsPast.finishAttested {a x : Stepping} (h : KeepsPast a x) (ha : x.s.attests = true) :
    KeepsPast a (finishAttested x) := by
  have hk := KeepsDone.finishAttested (KeepsDone.refl x h.nodup)
  refine ⟨h.1, hk.2.1.trans h.2.1, hk.2.2.2.1.trans h.2.2.1, fun i => ⟨(getD_shape hk.shapes i).trans (h.task i).1,
    fun _ => Or.inr (Or.inl (h.2.1.symm.trans ha))⟩⟩

theorem KeepsPast.mergeAttested {a x : Stepping} {ti : Nat} (h : KeepsPast a x) (ha : x.s.attests = true) :
    KeepsPastP a (mergeAttested x ti) := by
  show KeepsPastP a _
  ok_unfold [Workflow.mergeAttested]
  repeat' kp_step
  all_goals exact ha

theorem KeepsPast.passGate {a x : Stepping} {j : Nat} {ls : Bool} {t : Task} {ch : Bool} (h : KeepsPast a x)
    (ht : TaskPast a.s j t) : KeepsPast a (SettleFrame.passGate x j ls t ch).2 := by
  have hP : KeepsPast a { x with s.tasks := putTask x.s.tasks j t } := KeepsPast.put h rfl rfl ht
  rw [SettleFrame.passGate_eq]
  split
  · rename_i hg
    have ha : ({ x with s.tasks := putTask x.s.tasks j t } : Stepping).s.attests = true := by
      simp only [Bool.and_eq_true] at hg
      exact hg.1.1.1
    have hM : KeepsPast a (Workflow.mergeAttested { x with s.tasks := putTask x.s.tasks j t } j).2 :=
      KeepsPast.mergeAttested hP ha
    generalize Workflow.mergeAttested { x with s.tasks := putTask x.s.tasks j t } j = R at hM ⊢
    split
    · exact KeepsPast.waitAttestation hM
    · split
      · exact KeepsPast.put hM rfl rfl (TaskPast.congr (hM.task j) rfl rfl rfl)
      · exact hM
  · split
    · exact KeepsPast.put h rfl rfl (TaskPast.congr ht rfl rfl rfl)
    · exact h

theorem KeepsPast.passAttested {a x : Stepping} {ti : Nat} (h : KeepsPast a x) :
    KeepsPastP a (passAttested x ti) := by
  show KeepsPast a (Workflow.passAttested x ti).2
  rw [SettleFrame.passAttested_eq, SettleFrame.recordThen_eq]
  exact KeepsPast.passGate h
    (TaskPast.congr (h.task ti) (passRecorded_shape x ti) (SettleFrame.passRecorded_state x ti)
      (C5Reach.passRecorded_at x ti))

/-- A move on: past the task's line, it writes the task's done state (`doneState`) there, past its last step; else
it moves the task one place on, which is not past its line. -/
theorem KeepsPast.moveOn {a x : Stepping} {ti : Nat} {c : Handoff} {n : Notice} {w : StepRecord}
    (h : KeepsPast a x) : KeepsPast a (moveOn x ti c n w) := by
  have hp : KeepsPast a (Workflow.passAttested x ti).2 := KeepsPast.passAttested h
  ok_unfold [Workflow.moveOn]
  repeat' kp_step
  all_goals
    rename_i hc
    first
      | exact TaskPast.past (hp.task ti) rfl hc
      | (by_cases hti : ti < (Workflow.passAttested x ti).2.s.tasks.length
         · first
             | exact TaskPast.next (hp.task ti) hc
             | (show TaskPast a.s (taskIndex a.s.tasks _).1 _
                rw [← hp.index, Rows.taskIndex_nodup hp.nodup hti]
                exact TaskPast.next (hp.task ti) hc)
         · exfalso
           rw [getD_default_of_le (by omega)] at hc
           exact hc (by decide))

/-- One failed input's return: its task written running at its last implementation step, then entered. -/
theorem KeepsPast.returnInputStep {a p : Stepping} {t : Task} {row : Row} {carried : Handoff} {id : String}
    (h : KeepsPast a p) : KeepsPast a (returnInputStep p t row carried id) := by
  unfold Workflow.returnInputStep
  dsimp only
  split
  · exact h
  · have hs : (returnedInput p.s id).state ≠ TaskDone := by simp only [returnedInput]; decide
    exact KeepsPast.markAgentWait (KeepsPast.oweFailedFrom
      (KeepsPast.enter (KeepsPast.put (KeepsPast.leftFrom h) rfl rfl (TaskPast.notDone (h.task _) rfl hs))
        (EnterPast.notDone (KeepsPast.fresh_id h id) rfl hs)))

/-- The settle's return of a task: written running at its last implementation step, then entered. -/
theorem KeepsPast.returnMoved {a p : Stepping} {id : String} {why : FailedInput} (h : KeepsPast a p) :
    KeepsPast a (returnMoved p id why) := by
  unfold Workflow.returnMoved
  dsimp only
  have hs : (returnedInput p.s id).state ≠ TaskDone := by simp only [returnedInput]; decide
  exact KeepsPast.markAgentWait (KeepsPast.oweFailedFrom
    (KeepsPast.enter (KeepsPast.put (KeepsPast.leftFrom h) rfl rfl (TaskPast.notDone (h.task _) rfl hs))
      (EnterPast.notDone (KeepsPast.fresh_id h id) rfl hs)))

/-- The settle's last pass returns or rejoins tasks, and makes none done; while a task verifies it holds the task it
would return, which writes its wait alone (`waitVerifying`). -/
theorem KeepsPast.returnLacking {a x : Stepping} (h : KeepsPast a x) : KeepsPast a (returnLacking x) := by
  rw [returnLacking_eq]
  split
  · exact h
  · exact kp_forIn h fun t _ p hp => by
      show KeepsPast a (lackingStep x.s t p)
      unfold lackingStep
      split
      · split
        · exact KeepsPast.waitVerifying hp
        · exact KeepsPast.returnMoved hp
      · split
        · exact KeepsPast.rejoinAttester hp
        · split
          · exact KeepsPast.readForward hp
          · exact hp

/-- The return of attested work, through its trace (`returnAttested_input_trace`, `ProofsReturn.lean`). -/
theorem KeepsPast.returnAttested {a x : Stepping} {ti : Nat} {c : Handoff} (h : KeepsPast a x) :
    KeepsPastP a (returnAttested x ti c) := by
  show KeepsPast a (Workflow.returnAttested x ti c).2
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
  have htells : KeepsPast a (failedTells (Workflow.waitAttestation x ti) (x.s.tasks.getD ti default)
      (toldFor x ti)) := by
    unfold failedTells
    exact forIn_inv (KeepsPast a) (KeepsPast.waitAttestation h) fun _ _ p hp => KeepsPast.tellInputHead hp
  rcases Bool.eq_false_or_eq_true (aTaskVerifies x.s.tasks) with hv | hv
  -- while a task verifies the failed inputs are held, each hold writing one task's wait
  · rw [returnAttested_held_trace x ti c ha himp hins hf' hv]
    exact holdInputs_inv (KeepsPast a) (fun _ _ hp => KeepsPast.waitVerifying hp) _ _ htells
  · rw [returnAttested_input_trace x ti c ha himp hins hf' hv, returnInputTrace_loop]
    exact forIn_inv (KeepsPast a) htells fun _ _ p hp => KeepsPast.returnInputStep hp

/-- A return of the step's own task `ti`, which stands in the list and, where done, is done where the reference says so
(`hst`): it writes the task at an earlier place, keeping its state, where the attested work claims nothing. -/
theorem KeepsPast.returnWork {a x : Stepping} {ti : Nat} {rt : Int64} {c : Handoff} {reason : String}
    {n : Notice} {w : StepRecord} (h : KeepsPast a x) (hti : ti < x.s.tasks.length)
    (hst : (x.s.tasks.getD ti default).state = TaskDone →
      (a.s.tasks.getD ti default).state = TaskDone ∨ a.s.attests = true) :
    KeepsPast a (returnWork x ti rt c reason n w) := by
  have hr : KeepsPast a (Workflow.returnAttested x ti c).2 := KeepsPast.returnAttested h
  have hti' : ti < (Workflow.returnAttested x ti c).2.s.tasks.length := by rw [hr.2.2.1, ← h.2.2.1]; exact hti
  ok_unfold [Workflow.returnWork]
  repeat' kp_step
  -- The return enters the task running (Go 3b377c07): a task that is not done (`TaskPast.notDone`), which `kp_step`
  -- may already close, leaving the stepping the return starts from (`hr`).
  all_goals first
    | exact hr
    | (rename_i hret _
       have he : (Workflow.returnAttested x ti c).2 = x := returnAttested_false (by simpa using hret)
       first
         | exact TaskPast.strict (hr.task ti) rfl rfl (by rw [he]; exact hst)
         | exact TaskPast.notDone (hr.task ti) rfl (by dsimp only; decide)
         | (show TaskPast a.s (taskIndex a.s.tasks _).1 _
            rw [← hr.index, Rows.taskIndex_nodup hr.nodup hti']
            first
              | exact TaskPast.strict (hr.task ti) rfl rfl (by rw [he]; exact hst)
              | exact TaskPast.notDone (hr.task ti) rfl (by dsimp only; decide)))

/-- The end of a hold as a refusal (`endHold`): the task, its wait cleared and its pass count raised, at its place and in
its state, entered again there. -/
theorem KeepsPast.endHold {a x : Stepping} {ti : Nat} {reason : String} {w : StepRecord} (h : KeepsPast a x)
    (hti : ti < x.s.tasks.length) : KeepsPast a (endHold x ti reason w) := by
  have hT : TaskPast a.s ti
      { x.s.tasks.getD ti default with wait := "", pass := (x.s.tasks.getD ti default).pass + 1 } :=
    TaskPast.congr (h.task ti) rfl rfl rfl
  have hP : KeepsPast a { x with s.tasks := (putTask x.s.tasks ti
      { x.s.tasks.getD ti default with wait := "", pass := (x.s.tasks.getD ti default).pass + 1 }) } :=
    KeepsPast.put h rfl rfl hT
  have hE : EnterPast a
      { x.s.tasks.getD ti default with wait := "", pass := (x.s.tasks.getD ti default).pass + 1 } :=
    EnterPast.congr (KeepsPast.fresh_at h hti) rfl rfl rfl
  unfold Workflow.endHold
  exact KeepsPast.emit (KeepsPast.enter hP hE)

/-- The end of a hold as work on main (`applyOnMain`): a move on, then the moved task's passed head written, its state
and place kept. -/
theorem KeepsPast.applyOnMain {a x : Stepping} {at' : Core.Time} {ti : Nat} {c : Handoff} {n : Notice}
    {w : StepRecord} {head : String} (h : KeepsPast a x) : KeepsPast a (applyOnMain x at' ti c n w head) := by
  have hm : KeepsPast a (Workflow.moveOn { x with s.movedAt := at' } ti c n w) :=
    KeepsPast.moveOn (KeepsPast.mk h rfl rfl)
  unfold Workflow.applyOnMain
  exact KeepsPast.put hm rfl rfl (TaskPast.congr (hm.task ti) rfl rfl rfl)

theorem KeepsPast.releaseHeldRetro {a x : Stepping} (h : KeepsPast a x) : KeepsPast a (releaseHeldRetro x) := by
  ok_unfold [Workflow.releaseHeldRetro]
  repeat' kp_step
  all_goals
    rename_i ti y hy hc _ _
    by_cases hti : ti < y.s.tasks.length
    · exact EnterPast.notDone (KeepsPast.fresh_at hy hti) rfl (by dsimp only; decide)
    · exfalso
      rw [getD_default_of_le (by omega)] at hc
      exact hc (by decide)

theorem attests_of_guard {s : State} (h : ¬ ((!s.attests || s.lingers) = true)) : s.attests = true := by
  simp only [Bool.or_eq_true, Bool.not_eq_true', not_or] at h
  simpa using h.1

theorem KeepsPast.settlePass {a x : Stepping} (h : KeepsPast a x) : KeepsPast a (settlePass x) := by
  ok_unfold [Workflow.settlePass]
  repeat' kp_step
  all_goals exact attests_of_guard (by assumption)

/-- The settle of the attestations: its pass, again until a pass is quiet. -/
theorem KeepsPast.settleAttestations {a x : Stepping} (h : KeepsPast a x) :
    KeepsPast a (settleAttestations x) :=
  SettleRepeat.settle_inv (KeepsPast a) (fun _ hx => KeepsPast.settlePass hx) x h

theorem KeepsPast.tellLateReview {a x : Stepping} {ti : Nat} {entry : Int64} {c : Handoff} {row : Row}
    (h : KeepsPast a x) : KeepsPast a (tellLateReview x ti entry c row) := by
  ok_unfold [Workflow.tellLateReview]
  repeat' kp_step

theorem KeepsPast.mergerCompleted {a x : Stepping} {r : Report} {entry : Run} (h : KeepsPast a x) :
    KeepsPast a (mergerCompleted x r entry) := by
  ok_unfold [Workflow.mergerCompleted]
  repeat' kp_step

/-- info: 'Workflow.KeepsPast.moveOn' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms KeepsPast.moveOn
/-- info: 'Workflow.KeepsPast.settlePass' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms KeepsPast.settlePass
/-- info: 'Workflow.KeepsPast.settleAttestations' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms KeepsPast.settleAttestations

end Workflow
