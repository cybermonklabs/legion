import Cores.Workflow.DoneOnly
import Cores.Workflow.SettleRepeat

/-!
# The walk: every function of the copy makes a task done only through the gate

`KeepsDone a b`: `b` keeps `a`'s plan, evidence, task count and each task's shape (`DoneOnly.shape`), and holds a
task done only where `a` holds it done, it merges, the plan does not attest, or every attester reading it holds a pass
for it in `a`'s evidence at the task's own passed head, read at a head of the attester's (`DoneOnly.TaskOK`,
`DoneOnly.AttestedAtHead`). Every function of the copy but the three writers of evidence (`keepAttestations`,
`approveAttestation`, `rejectedAttestation`) keeps it (`KeepsDone.f` for each function `f`, through its body by
`kd_step`, the walk `keeps_step` takes in `C5Starts.lean`); the writers of evidence run before any task is made done
in a step (`NoNew`). Only `passAttested` writes a task's passed head (`SettleFrame.passRecorded`), and it keeps the
task's state: the walk takes it of a task the gate of the walk did not make done (`DoneOnly.DoneBefore`), which every
move of the copy meets (a move of the reference's own task, or the settle's move of a task that runs). The statement
over every step is `DoneOnlyStep.lean`.
-/

namespace Workflow

set_option linter.unusedSimpArgs false

open DoneOnly

namespace DoneOnly

/-- `T`, written at index `i` of a stepping from `a`: `a`'s task there in shape, and done only where `a`'s task there
is done, `T` merges, `a`'s plan does not attest, or every attester of `a` reading it holds a pass for it in `a`'s
evidence at `T`'s passed head (`AttestedAtHead`). -/
def TaskOK (a : State) (i : Nat) (T : Task) : Prop :=
  shape T = shape (a.tasks.getD i default) ∧
    (T.state = TaskDone → (a.tasks.getD i default).state = TaskDone ∨ merges T = true ∨ a.attests = false ∨
      AttestedAtHead a T.id T.passedHead)

/-- `T`, at index `i` of a stepping from `a`, is done only where `a`'s task there is done, `T` merges or `a`'s plan
does not attest: done by no gate of the walk. -/
def DoneBefore (a : State) (i : Nat) (T : Task) : Prop :=
  T.state = TaskDone → (a.tasks.getD i default).state = TaskDone ∨ merges T = true ∨ a.attests = false

theorem DoneBefore.self (a : State) (i : Nat) : DoneBefore a i (a.tasks.getD i default) := fun h => Or.inl h

theorem merges_shape {u v : Task} (h : shape u = shape v) : merges u = merges v := by
  unfold merges; rw [(shape_eq h).2.2]

theorem TaskOK.congr {a : State} {i : Nat} {T T' : Task} (hT : TaskOK a i T) (hsh : shape T' = shape T)
    (hst : T'.state = T.state) (hph : T'.passedHead = T.passedHead) : TaskOK a i T' := by
  refine ⟨hsh.trans hT.1, fun hd => ?_⟩
  rcases hT.2 (hst ▸ hd) with h | h | h | h
  · exact Or.inl h
  · exact Or.inr (Or.inl ((merges_shape hsh).trans h))
  · exact Or.inr (Or.inr (Or.inl h))
  · exact Or.inr (Or.inr (Or.inr (by rw [(shape_eq hsh).1, hph]; exact h)))

theorem TaskOK.notDone {a : State} {i : Nat} {T T' : Task} (hT : TaskOK a i T) (hsh : shape T' = shape T)
    (hst : T'.state ≠ TaskDone) : TaskOK a i T' :=
  ⟨hsh.trans hT.1, fun hd => absurd hd hst⟩

/-- A task that keeps the shape and state of a task done by no gate of the walk, whatever its heads: what
`passAttested`'s record of a pass writes (`SettleFrame.passRecorded`). -/
theorem TaskOK.recorded {a : State} {i : Nat} {T T' : Task} (hT : TaskOK a i T) (hd : DoneBefore a i T)
    (hsh : shape T' = shape T) (hst : T'.state = T.state) : TaskOK a i T' := by
  refine ⟨hsh.trans hT.1, fun h => ?_⟩
  rcases hd (hst.symm.trans h) with h1 | h1 | h1
  · exact Or.inl h1
  · exact Or.inr (Or.inl ((merges_shape hsh).trans h1))
  · exact Or.inr (Or.inr (Or.inl h1))

end DoneOnly

/-- `b` keeps `a`'s plan, evidence, task count and shapes, and holds a task done only as `TaskOK` says. -/
def KeepsDone (a b : Stepping) : Prop :=
  (a.s.tasks.map (·.id)).Nodup ∧ b.s.attests = a.s.attests ∧ b.s.evidence = a.s.evidence ∧
    b.s.tasks.length = a.s.tasks.length ∧ ∀ i, TaskOK a.s i (b.s.tasks.getD i default)

/-- A task the stepping from `a` enters: `a`'s task of its id in shape, and done only as `TaskOK` says. -/
abbrev EnterOK (a : Stepping) (t : Task) : Prop := TaskOK a.s (taskIndex a.s.tasks t.id).1 t

theorem KeepsDone.refl (a : Stepping) (hN : (a.s.tasks.map (·.id)).Nodup) : KeepsDone a a :=
  ⟨hN, rfl, rfl, rfl, fun _ => ⟨rfl, fun hd => Or.inl hd⟩⟩

theorem KeepsDone.task {a b : Stepping} (h : KeepsDone a b) (i : Nat) : TaskOK a.s i (b.s.tasks.getD i default) :=
  h.2.2.2.2 i

theorem KeepsDone.shapes {a b : Stepping} (h : KeepsDone a b) : b.s.tasks.map shape = a.s.tasks.map shape := by
  refine List.ext_getElem (by simp [h.2.2.2.1]) fun i h1 h2 => ?_
  have := (h.task i).1
  simp only [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem (by simpa using h1),
    List.getElem?_eq_getElem (by simpa using h2), Option.getD_some] at this
  simpa using this

theorem KeepsDone.ids {a b : Stepping} (h : KeepsDone a b) : b.s.tasks.map (·.id) = a.s.tasks.map (·.id) :=
  ids_of_shape h.shapes

theorem KeepsDone.index {a b : Stepping} (h : KeepsDone a b) (id : String) :
    taskIndex b.s.tasks id = taskIndex a.s.tasks id :=
  SettleAttest.taskIndex_ids h.ids id

theorem KeepsDone.nodup {a b : Stepping} (h : KeepsDone a b) : (b.s.tasks.map (·.id)).Nodup := by
  rw [h.ids]; exact h.1

/-- The state a move past a task's line leaves (`doneState`): passed where the plan attests and the task does not merge,
so done only where `TaskOK`'s second or third case holds. -/
theorem DoneOnly.TaskOK.doneState {a y : Stepping} {i : Nat} {T : Task} (hT : TaskOK a.s i T) (hy : KeepsDone a y) :
    TaskOK a.s i { T with state := doneState y.s T } := by
  refine ⟨hT.1, fun hd => ?_⟩
  unfold Workflow.doneState at hd
  dsimp only at hd
  split at hd
  · exact absurd hd (by decide)
  · rename_i hc
    simp only [Bool.and_eq_true, Bool.not_eq_true', not_and, Bool.not_eq_false] at hc
    cases hat : y.s.attests
    · exact Or.inr (Or.inr (Or.inl (hy.2.1.symm.trans hat)))
    · exact Or.inr (Or.inl (by simpa [merges] using hc hat))

/-- A record update that keeps the tasks, the evidence and the plan. -/
theorem KeepsDone.mk {a x : Stepping} {S : State} {E : List Effect} {t : Core.Time} (h : KeepsDone a x)
    (ht : S.tasks = x.s.tasks) (he : S.evidence = x.s.evidence) (hat : S.attests = x.s.attests) :
    KeepsDone a { s := S, effects := E, «at» := t } :=
  ⟨h.1, hat.trans h.2.1, he.trans h.2.2.1, by rw [ht]; exact h.2.2.2.1, fun i => by rw [ht]; exact h.task i⟩

/-- A record update that writes one task `TaskOK` holds of, keeping the evidence and the plan. -/
theorem KeepsDone.put {a x : Stepping} {S : State} {E : List Effect} {t : Core.Time} {i : Nat} {T : Task}
    (h : KeepsDone a x) (ht : S.tasks = putTask x.s.tasks i T) (he : S.evidence = x.s.evidence)
    (hat : S.attests = x.s.attests) (hT : TaskOK a.s i T) : KeepsDone a { s := S, effects := E, «at» := t } := by
  refine ⟨h.1, hat.trans h.2.1, he.trans h.2.2.1, by rw [ht, putTask, List.length_set]; exact h.2.2.2.1,
    fun j => ?_⟩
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

/-- S3 (point 3): a stepping `y` from `a` with the tasks of another stepping `x` from `a` written back (the entry of a
stale step's held start keeps every task as it stood, `agentAvailable`). -/
theorem KeepsDone.withTasks {a x y : Stepping} (hx : KeepsDone a x) (hy : KeepsDone a y) :
    KeepsDone a { y with s.tasks := x.s.tasks } :=
  KeepsDone.mk hx rfl (hy.2.2.1.trans hx.2.2.1.symm) (hy.2.1.trans hx.2.1.symm)

/-- A task freshly read by its id from a stepping from `a` is entered as `EnterOK` reads it. -/
theorem KeepsDone.fresh_id {a x : Stepping} (h : KeepsDone a x) (id : String) :
    EnterOK a (x.s.tasks.getD (taskIndex x.s.tasks id).1 default) := by
  have hi := Rows.taskIndex_getD_self x.s.tasks id
  show TaskOK a.s (taskIndex a.s.tasks (x.s.tasks.getD (taskIndex x.s.tasks id).1 default).id).1 _
  rw [← h.index, hi]
  exact h.task _

/-- A task freshly read at an index of a stepping from `a` is entered as `EnterOK` reads it. -/
theorem KeepsDone.fresh_at {a x : Stepping} (h : KeepsDone a x) {ti : Nat} (hti : ti < x.s.tasks.length) :
    EnterOK a (x.s.tasks.getD ti default) := by
  show TaskOK a.s (taskIndex a.s.tasks (x.s.tasks.getD ti default).id).1 _
  rw [← h.index, Rows.taskIndex_nodup h.nodup hti]
  exact h.task ti

theorem EnterOK.congr {a : Stepping} {t t' : Task} (ht : EnterOK a t) (hsh : shape t' = shape t)
    (hst : t'.state = t.state) (hph : t'.passedHead = t.passedHead) : EnterOK a t' := by
  show TaskOK a.s (taskIndex a.s.tasks t'.id).1 t'
  rw [(shape_eq hsh).1]
  exact TaskOK.congr ht hsh hst hph

theorem EnterOK.notDone {a : Stepping} {t t' : Task} (ht : EnterOK a t) (hsh : shape t' = shape t)
    (hst : t'.state ≠ TaskDone) : EnterOK a t' := by
  show TaskOK a.s (taskIndex a.s.tasks t'.id).1 t'
  rw [(shape_eq hsh).1]
  exact TaskOK.notDone ht hsh hst

/-- A task read from one stepping from `a` at the index another finds for an id is entered as `EnterOK` reads it. -/
theorem EnterOK.fresh {a y z : Stepping} (hy : KeepsDone a y) (hz : KeepsDone a z) (id : String) :
    EnterOK a (y.s.tasks.getD (taskIndex z.s.tasks id).1 default) := by
  rw [hz.index, ← hy.index]
  exact KeepsDone.fresh_id hy id

/-- A task read from the reference at the index of an id is entered as `EnterOK` reads it. -/
theorem EnterOK.fresh_ref {s : State} {E : List Effect} {t : Core.Time} (hN : (s.tasks.map (·.id)).Nodup)
    (id : String) : EnterOK { s, effects := E, «at» := t } (s.tasks.getD (taskIndex s.tasks id).1 default) :=
  KeepsDone.fresh_id (KeepsDone.refl { s, effects := E, «at» := t } hN) id

/-- A task written at its own id's index of a stepping from `a`. -/
theorem KeepsDone.putId {a x : Stepping} {S : State} {E : List Effect} {at' : Core.Time} {t T : Task}
    (h : KeepsDone a x) (ht : EnterOK a t) (htk : S.tasks = putTask x.s.tasks (taskIndex x.s.tasks t.id).1 T)
    (he : S.evidence = x.s.evidence) (hat : S.attests = x.s.attests) (hsh : shape T = shape t)
    (hst : T.state = t.state ∧ T.passedHead = t.passedHead ∨ T.state ≠ TaskDone) :
    KeepsDone a { s := S, effects := E, «at» := at' } := by
  refine KeepsDone.put h htk he hat ?_
  rw [h.index]
  rcases hst with ⟨hst, hph⟩ | hst
  · exact TaskOK.congr ht hsh hst hph
  · exact TaskOK.notDone ht hsh hst

/-! ### The functions that keep the tasks -/

theorem KeepsDone.emit {a x : Stepping} {f : Effect} (h : KeepsDone a x) : KeepsDone a (emit x f).2 := by
  rw [emit_eq]; exact KeepsDone.mk h rfl rfl rfl

theorem KeepsDone.spend {a x : Stepping} {r : Report} (h : KeepsDone a x) : KeepsDone a (spend x r) :=
  KeepsDone.mk h rfl rfl rfl

theorem KeepsDone.owe {a x : Stepping} {k : EffectKind} {o : Owe} (h : KeepsDone a x) : KeepsDone a (owe x k o) := by
  rw [owe_eq]; exact KeepsDone.mk h rfl rfl rfl

theorem KeepsDone.mootOwed {a x : Stepping} {m : Owed → Bool} {by_ : Core.Withdrawal} (h : KeepsDone a x) :
    KeepsDone a (mootOwed x m by_) := by
  rw [mootOwed_eq]; exact KeepsDone.mk h rfl rfl rfl

theorem KeepsDone.leftFrom {a x : Stepping} {t : Task} {d : Int64} (h : KeepsDone a x) :
    KeepsDone a (leftFrom x t d) := by
  unfold Workflow.leftFrom
  split
  · exact KeepsDone.mootOwed h
  · exact h

theorem KeepsDone.closeOwed {a x : Stepping} {m : Owed → Bool} {outcome : Core.Outcome} (h : KeepsDone a x) :
    KeepsDone a (closeOwed x m outcome) := by
  rw [closeOwed_eq]; exact KeepsDone.mk h rfl rfl rfl

theorem KeepsDone.tellEnded {a x : Stepping} {n : Notice} (h : KeepsDone a x) : KeepsDone a (tellEnded x n) := by
  unfold Workflow.tellEnded
  split
  · exact KeepsDone.emit h
  · exact h

theorem KeepsDone.forgetRunningAgent {a x : Stepping} {task : String} (h : KeepsDone a x) :
    KeepsDone a (forgetRunningAgent x task) := by
  obtain ⟨ra, hra⟩ := forgetRunningAgent_eq x task
  rw [hra]
  exact KeepsDone.mk h rfl rfl rfl

theorem KeepsDone.rememberRunningAgent {a x : Stepping} {t : Task} {step : LineStep} {claim : String}
    (h : KeepsDone a x) : KeepsDone a (rememberRunningAgent x t step claim) := by
  obtain ⟨ra, hra⟩ := rememberRunningAgent_eq x t step claim
  rw [hra]
  exact KeepsDone.mk h rfl rfl rfl

theorem KeepsDone.rememberHeldRetroAgent {a x : Stepping} {task : String} (h : KeepsDone a x) :
    KeepsDone a (rememberHeldRetroAgent x task) := by
  obtain ⟨ra, hra⟩ := rememberHeldRetroAgent_eq x task
  rw [hra]
  exact KeepsDone.mk h rfl rfl rfl

theorem KeepsDone.removeAgentWait {a x : Stepping} {i : Nat} (h : KeepsDone a x) :
    KeepsDone a (removeAgentWait x i) :=
  KeepsDone.mk h rfl rfl rfl

theorem KeepsDone.mootAgentWait {a x : Stepping} {i : Nat} {by_ : Core.Withdrawal} (h : KeepsDone a x) :
    KeepsDone a (mootAgentWait x i by_) := by
  unfold Workflow.mootAgentWait
  exact KeepsDone.removeAgentWait (KeepsDone.emit h)

theorem KeepsDone.setAgentWaitFailure {a x : Stepping} {episode : Core.EffectID} {failed : FailedInput}
    (h : KeepsDone a x) : KeepsDone a (setAgentWaitFailure x episode failed) := by
  rcases setAgentWaitFailure_spec x episode failed with he | ⟨j, w, -, -, he⟩
  · rw [he]; exact h
  · rw [he]; exact KeepsDone.mk h rfl rfl rfl

theorem KeepsDone.markAgentWait {a q : Stepping} {from_ : Nat} {id : String} {why : FailedInput}
    (h : KeepsDone a q) : KeepsDone a (markAgentWait q from_ id why) := by
  obtain ⟨ws, hws⟩ := markAgentWait_eq q from_ id why
  rw [hws]
  exact KeepsDone.mk h rfl rfl rfl

theorem KeepsDone.oweFailedFrom {a x : Stepping} {«from» : Nat} {id : String} {why : FailedInput}
    (h : KeepsDone a x) : KeepsDone a { x with effects := oweFailedFrom x.effects «from» id why } :=
  KeepsDone.mk h rfl rfl rfl

/-! ### Through the copy's `do` blocks: the combinators `keeps_step` takes (`C5Starts.lean`), for `KeepsDone` -/

def KeepsDoneP (a : Stepping) (p : Bool × Stepping) : Prop := KeepsDone a p.2

def KeepsDoneStep (a : Stepping) : ForInStep Stepping → Prop
  | .yield y => KeepsDone a y
  | .done y => KeepsDone a y

def KeepsDoneStepM (a : Stepping) {β : Type} : ForInStep (Stepping × β) → Prop
  | .yield z => KeepsDone a z.1
  | .done z => KeepsDone a z.1

def OptKeepsDone (a : Stepping) (o : Option (Bool × Stepping)) : Prop := ∀ r, o = some r → KeepsDoneP a r

def OptKeepsDoneStep (a : Stepping) {β : Type} : ForInStep (Option (Bool × Stepping) × β) → Prop
  | .yield z => OptKeepsDone a z.1
  | .done z => OptKeepsDone a z.1

theorem kd_ite {a x y : Stepping} {c : Prop} [Decidable c] (hx : KeepsDone a x) (hy : KeepsDone a y) :
    KeepsDone a (if c then x else y) := by
  split
  · exact hx
  · exact hy

theorem kd_bind {a : Stepping} {m : Id Stepping} {k : Stepping → Id Stepping} (hm : KeepsDone a m)
    (hk : ∀ y, KeepsDone a y → KeepsDone a (k y)) : KeepsDone a (m >>= k) := hk _ hm

theorem kdP_bind {a : Stepping} {m : Id Stepping} {k : Stepping → Id (Bool × Stepping)} (hm : KeepsDone a m)
    (hk : ∀ y, KeepsDone a y → KeepsDoneP a (k y)) : KeepsDoneP a (m >>= k : Id (Bool × Stepping)) := hk _ hm

theorem kd_pure {a x : Stepping} (h : KeepsDone a x) : KeepsDone a (Pure.pure x : Id Stepping) := h

theorem kd_run {a : Stepping} {x : Id Stepping} (h : KeepsDone a x) : KeepsDone a (Id.run x) := h

theorem kdP_run {a : Stepping} {x : Id (Bool × Stepping)} (h : KeepsDoneP a x) : KeepsDoneP a (Id.run x) := h

theorem kdP_pure {a x : Stepping} {b : Bool} (h : KeepsDone a x) :
    KeepsDoneP a (Pure.pure (b, x) : Id (Bool × Stepping)) := h

theorem kdP_mk {a x : Stepping} {b : Bool} (h : KeepsDone a x) : KeepsDoneP a (b, x) := h

theorem kdP_ite {a : Stepping} {x y : Id (Bool × Stepping)} {c : Prop} [Decidable c] (hx : KeepsDoneP a x)
    (hy : KeepsDoneP a y) : KeepsDoneP a (if c then x else y) := by
  split
  · exact hx
  · exact hy

theorem kd_forIn {α : Type} {a init : Stepping} {l : List α} {f : α → Stepping → Id (ForInStep Stepping)}
    (h0 : KeepsDone a init) (hf : ∀ x ∈ l, ∀ y, KeepsDone a y → KeepsDoneStep a (f x y)) :
    KeepsDone a (forIn l init f) := by
  induction l generalizing init with
  | nil => exact h0
  | cons x l ih =>
    rw [List.forIn_cons]
    have h1 := hf x List.mem_cons_self init h0
    generalize f x init = m at h1 ⊢
    cases m with
    | yield y => exact ih h1 fun b hb => hf b (List.mem_cons_of_mem _ hb)
    | done y => exact h1

theorem kd_forIn_range {a init : Stepping} {n : Nat} {f : Nat → Stepping → Id (ForInStep Stepping)}
    (h0 : KeepsDone a init) (hf : ∀ x, ∀ y, KeepsDone a y → KeepsDoneStep a (f x y)) :
    KeepsDone a (forIn [:n] init f) := by
  rw [Std.Legacy.Range.forIn_eq_forIn_range']
  exact kd_forIn h0 fun x _ y hy => hf x y hy

theorem kd_forIn_fst {α β : Type} {a : Stepping} {init : Stepping × β} {l : List α}
    {f : α → Stepping × β → Id (ForInStep (Stepping × β))} (h0 : KeepsDone a init.1)
    (hf : ∀ x ∈ l, ∀ y : Stepping × β, KeepsDone a y.1 → KeepsDoneStepM a (f x y)) :
    KeepsDone a (Id.run (forIn l init f)).1 := by
  induction l generalizing init with
  | nil => exact h0
  | cons x l ih =>
    rw [List.forIn_cons]
    have h1 := hf x List.mem_cons_self init h0
    generalize f x init = m at h1 ⊢
    cases m with
    | yield y => exact ih h1 fun b hb => hf b (List.mem_cons_of_mem _ hb)
    | done y => exact h1

theorem kd_bind_fst {β : Type} {a : Stepping} {m : Id (Stepping × β)} {k : Stepping × β → Id Stepping}
    (hm : KeepsDone a (Id.run m).1) (hk : ∀ y : Stepping × β, KeepsDone a y.1 → KeepsDone a (k y)) :
    KeepsDone a (m >>= k : Id Stepping) := hk _ hm

theorem kdStepM_yield {β : Type} {a x : Stepping} {b : β} (h : KeepsDone a x) :
    KeepsDoneStepM a (Pure.pure (ForInStep.yield ⟨x, b⟩) : Id _) := h

theorem kdStepM_done {β : Type} {a x : Stepping} {b : β} (h : KeepsDone a x) :
    KeepsDoneStepM a (Pure.pure (ForInStep.done ⟨x, b⟩) : Id _) := h

theorem kdStepM_yield_var {β : Type} {a : Stepping} {y : Stepping × β} (h : KeepsDone a y.1) :
    KeepsDoneStepM a (Pure.pure (ForInStep.yield y) : Id _) := h

theorem kdStepM_done_var {β : Type} {a : Stepping} {y : Stepping × β} (h : KeepsDone a y.1) :
    KeepsDoneStepM a (Pure.pure (ForInStep.done y) : Id _) := h

theorem kdStep_bind {a : Stepping} {m : Id Stepping} {k : Stepping → Id (ForInStep Stepping)}
    (hm : KeepsDone a m) (hk : ∀ y, KeepsDone a y → KeepsDoneStep a (k y)) :
    KeepsDoneStep a (m >>= k : Id (ForInStep Stepping)) := hk _ hm

theorem kdStep_yield {a y : Stepping} (h : KeepsDone a y) :
    KeepsDoneStep a (Pure.pure (ForInStep.yield y) : Id _) := h

theorem kdStep_done {a y : Stepping} (h : KeepsDone a y) : KeepsDoneStep a (Pure.pure (ForInStep.done y) : Id _) := h

theorem kdStep_ite {a : Stepping} {x y : Id (ForInStep Stepping)} {c : Prop} [Decidable c] (hx : KeepsDoneStep a x)
    (hy : KeepsDoneStep a y) : KeepsDoneStep a (if c then x else y) := by
  split
  · exact hx
  · exact hy

theorem optKd_forIn {α β : Type} {a : Stepping} {init : Option (Bool × Stepping) × β} {l : List α}
    {f : α → Option (Bool × Stepping) × β → Id (ForInStep (Option (Bool × Stepping) × β))}
    (h0 : OptKeepsDone a init.1)
    (hf : ∀ x ∈ l, ∀ y : Option (Bool × Stepping) × β, OptKeepsDone a y.1 → OptKeepsDoneStep a (f x y)) :
    OptKeepsDone a (Id.run (forIn l init f)).1 := by
  induction l generalizing init with
  | nil => exact h0
  | cons x l ih =>
    rw [List.forIn_cons]
    have h1 := hf x List.mem_cons_self init h0
    generalize f x init = m at h1 ⊢
    cases m with
    | yield y => exact ih h1 fun b hb => hf b (List.mem_cons_of_mem _ hb)
    | done y => exact h1

theorem kdP_bind_early {β : Type} {a : Stepping} {m : Id (Option (Bool × Stepping) × β)}
    {k : Option (Bool × Stepping) × β → Id (Bool × Stepping)} (hm : OptKeepsDone a (Id.run m).1)
    (hk : ∀ y : Option (Bool × Stepping) × β, OptKeepsDone a y.1 → KeepsDoneP a (k y)) :
    KeepsDoneP a (m >>= k : Id (Bool × Stepping)) := hk _ hm

theorem optKdStep_done {β : Type} {a x : Stepping} {b : Bool} {c : β} (h : KeepsDone a x) :
    OptKeepsDoneStep a (Pure.pure (ForInStep.done (some (b, x), c)) : Id _) := by
  intro r hr
  cases hr
  exact h

theorem optKdStep_yield_none {β : Type} {a : Stepping} {c : β} :
    OptKeepsDoneStep a (Pure.pure (ForInStep.yield (none, c)) : Id _) := by
  intro r hr
  cases hr

theorem optKdStep_yield_same {β : Type} {a : Stepping} {o : Option (Bool × Stepping)} {c : β}
    (h : OptKeepsDone a o) : OptKeepsDoneStep a (Pure.pure (ForInStep.yield (o, c)) : Id _) := h

theorem optKd_some {a : Stepping} {o : Option (Bool × Stepping)} {r : Bool × Stepping} (h : OptKeepsDone a o)
    (hr : o = some r) : KeepsDoneP a (Pure.pure r : Id (Bool × Stepping)) := h r hr

theorem optKd_none {a : Stepping} : OptKeepsDone a none := by
  intro r hr
  cases hr

set_option hygiene false in
open Lean Elab Tactic Meta in
/-- One step of `KeepsDone`, `KeepsDoneP`, `KeepsDoneStep`, `KeepsDoneStepM`, `OptKeepsDone` or `OptKeepsDoneStep` by
the head of the term the goal names: `keeps_step`'s dispatch (`C5Starts.lean`), with the lemma `KeepsDone.f` for each
function `f` of the copy, a record update by `KeepsDone.mk` or, where it writes a task, `KeepsDone.put`, and a task
`TaskOK` reads where it is read fresh from a stepping of the walk. -/
elab "kd_step" : tactic => withMainContext do
  let tgt := (← instantiateMVars (← getMainTarget)).consumeMData
  if tgt.isForall then
    evalTactic (← `(tactic| intros))
    return
  unless tgt.isApp do throwError "kd_step: no step for the goal {tgt}"
  let pred := tgt.getAppFn.constName?
  if pred == some ``Workflow.DoneOnly.TaskOK then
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
      evalTactic (← `(tactic| refine KeepsDone.task ?_ _))
      return
    if hd == some ``Workflow.Task.mk then
      evalTactic (← `(tactic| first
        | (refine TaskOK.congr (KeepsDone.task ?_ _) rfl rfl rfl)
        | (refine TaskOK.notDone (KeepsDone.task ?_ _) rfl (by dsimp only; decide))
        | (refine TaskOK.doneState (KeepsDone.task ?_ _) ?_)))
      return
    throwError "kd_step: no closer for {T}"
  if pred == some ``Workflow.EnterOK then
    let T := tgt.appArg!.consumeMData
    let hd := T.getAppFn.constName?
    if hd == some ``List.getD then
      evalTactic (← `(tactic| first
        | refine EnterOK.fresh ?_ ?_ _
        | exact EnterOK.fresh_ref (by assumption) _))
      return
    if hd == some ``Workflow.Task.mk then
      evalTactic (← `(tactic| first
        | (refine EnterOK.congr (EnterOK.fresh ?_ ?_ _) rfl rfl rfl)
        | (refine EnterOK.notDone (EnterOK.fresh ?_ ?_ _) rfl (by dsimp only; decide))
        | (refine EnterOK.congr (EnterOK.fresh_ref (by assumption) _) rfl rfl rfl)
        | (refine EnterOK.notDone (EnterOK.fresh_ref (by assumption) _) rfl (by dsimp only; decide))))
      return
    throwError "kd_step: no closer for {T}"
  unless pred == some ``Workflow.KeepsDone || pred == some ``Workflow.KeepsDoneP ||
      pred == some ``Workflow.KeepsDoneStep || pred == some ``Workflow.KeepsDoneStepM ||
      pred == some ``Workflow.OptKeepsDone || pred == some ``Workflow.OptKeepsDoneStep do
    throwError "kd_step: no step for the goal {tgt}"
  let x := tgt.appArg!.consumeMData
  if x.isFVar then
    evalTactic (← `(tactic| assumption))
    return
  if pred == some ``Workflow.KeepsDone && tgt.appFn!.appArg!.consumeMData == x then
    evalTactic (← `(tactic| exact KeepsDone.refl _ (by assumption)))
    return
  if x.isLet then
    evalTactic (← `(tactic| dsimp only))
    return
  if pred == some ``Workflow.OptKeepsDone then
    evalTactic (← `(tactic| first | exact optKd_none | apply optKd_forIn))
    return
  if pred == some ``Workflow.KeepsDoneStepM then
    let hd := x.getAppFn.constName?
    let y := if hd == some ``Pure.pure then x.appArg! else x
    match y.getAppFn.constName? with
    | some ``ForInStep.done =>
      evalTactic (← `(tactic| first | (apply kdStepM_done_var; assumption) | apply kdStepM_done))
    | some ``ForInStep.yield =>
      evalTactic (← `(tactic| first | (apply kdStepM_yield_var; assumption) | apply kdStepM_yield))
    | _ => evalTactic (← `(tactic| split))
    return
  if pred == some ``Workflow.OptKeepsDoneStep then
    let y := x.appArg!
    match y.getAppFn.constName? with
    | some ``ForInStep.done => evalTactic (← `(tactic| apply optKdStep_done))
    | some ``ForInStep.yield =>
      evalTactic (← `(tactic| first | exact optKdStep_yield_none | apply optKdStep_yield_same))
    | _ => evalTactic (← `(tactic| split))
    return
  let n := match x with
    | .proj ``Prod 1 _ => some ``Prod.snd
    | _ => x.getAppFn.constName?
  let env ← getEnv
  let t ← (match n with
    | some ``ite =>
      if pred == some ``Workflow.KeepsDone then `(tactic| first | split | apply kd_ite)
      else if pred == some ``Workflow.KeepsDoneP then `(tactic| first | split | apply kdP_ite)
      else if pred == some ``Workflow.KeepsDoneStep then `(tactic| first | split | apply kdStep_ite)
      else `(tactic| split)
    | some ``dite => `(tactic| split)
    | some c =>
      if isMatcherCore env c then `(tactic| split)
      else if c == ``Bind.bind then
        if pred == some ``Workflow.KeepsDoneP then `(tactic| first | apply kdP_bind | apply kdP_bind_early)
        else if pred == some ``Workflow.KeepsDoneStep then `(tactic| apply kdStep_bind)
        else `(tactic| first | apply kd_bind | apply kd_bind_fst)
      else if c == ``ForIn.forIn then `(tactic| first | apply kd_forIn | apply kd_forIn_range)
      else if c == ``Prod.fst then
        if x.appArg!.isFVar then `(tactic| assumption)
        else if x.appArg!.isAppOf ``Prod.mk then `(tactic| dsimp only)
        else `(tactic| apply kd_forIn_fst)
      else if c == ``Id.run then
        if pred == some ``Workflow.KeepsDoneP then `(tactic| apply kdP_run) else `(tactic| apply kd_run)
      else if c == ``Pure.pure then
        if pred == some ``Workflow.KeepsDoneStep then
          match x.appArg!.getAppFn.constName? with
          | some ``ForInStep.yield => `(tactic| apply kdStep_yield)
          | _ => `(tactic| apply kdStep_done)
        else if pred == some ``Workflow.KeepsDoneP then
          if x.appArg!.isFVar then `(tactic| (apply optKd_some <;> assumption)) else `(tactic| apply kdP_pure)
        else `(tactic| apply kd_pure)
      else if c == ``Prod.mk then `(tactic| apply kdP_mk)
      else if c == ``Prod.snd then do
        let inner := match x with
          | .proj _ _ e => e
          | _ => x.appArg!
        match inner.getAppFn.constName? with
        | some ``Workflow.emit => `(tactic| refine KeepsDone.emit ?_)
        | some c' =>
          let lemma := mkIdent (Name.str `Workflow.KeepsDone c'.componentsRev.head!.toString)
          `(tactic| (show KeepsDoneP _ _; apply $lemma))
        | none => throwError "kd_step: no step for {x}"
      else if c == ``Workflow.Stepping.mk then
        `(tactic| first
          | refine KeepsDone.mk ?_ rfl rfl rfl
          | refine KeepsDone.put ?_ rfl rfl rfl ?_
          | exact KeepsDone.mk (KeepsDone.refl _ (by assumption)) rfl rfl rfl
          | refine KeepsDone.put (KeepsDone.refl _ (by assumption)) rfl rfl rfl ?_
          | refine KeepsDone.withTasks ?_ ?_)
      else do
        let lemma := mkIdent (Name.str `Workflow.KeepsDone c.componentsRev.head!.toString)
        `(tactic| apply $lemma)
    | none => throwError "kd_step: no step for {x}" : TacticM (TSyntax `tactic))
  evalTactic t

/-! ### The functions of the copy, through their bodies -/

theorem KeepsDone.mootAgentTask {a x : Stepping} {task : String} {by_ : Core.Withdrawal} (h : KeepsDone a x) :
    KeepsDone a (mootAgentTask x task by_) := by
  ok_unfold [Workflow.mootAgentTask, Workflow.withdrawAgentWaits]
  repeat' kd_step

theorem KeepsDone.tellInputHead {a x : Stepping} {input source verdict head : String} (h : KeepsDone a x) :
    KeepsDone a (tellInputHead x input source verdict head) := by
  ok_unfold [Workflow.tellInputHead]
  repeat' kd_step

theorem KeepsDone.queueAttestationRead {a x : Stepping} {s' : State} {t : Task} (h : KeepsDone a x) :
    KeepsDone a (queueAttestationRead x s' t) := by
  ok_unfold [Workflow.queueAttestationRead]
  repeat' kd_step

theorem KeepsDone.waitAttestation {a x : Stepping} {ti : Nat} (h : KeepsDone a x) :
    KeepsDone a (waitAttestation x ti) := by
  ok_unfold [Workflow.waitAttestation]
  repeat' kd_step

theorem KeepsDone.clearRejoinedRound {a x : Stepping} {t : Task} {place : Int64} {step : LineStep}
    (h : KeepsDone a x) : KeepsDone a (clearRejoinedRound x t place step) := by
  obtain ⟨rows, linked, hr⟩ := clearRejoinedRound_frame x t place step
  rw [hr]; exact h

theorem KeepsDone.waitVerifying {a x : Stepping} {ti : Nat} (h : KeepsDone a x) : KeepsDone a (waitVerifying x ti) := by
  ok_unfold [Workflow.waitVerifying]
  repeat' kd_step

theorem KeepsDone.rejoinAttester {a x : Stepping} {ti : Nat} {c : Bool} (h : KeepsDone a x) :
    KeepsDone a (rejoinAttester x ti c) := by
  ok_unfold [Workflow.rejoinAttester]
  repeat' kd_step

theorem KeepsDone.joinCarried {a x : Stepping} (h : KeepsDone a x) : KeepsDone a (joinCarried x) := by
  ok_unfold [Workflow.joinCarried]
  repeat' kd_step

theorem KeepsDone.releaseVerifying {a x : Stepping} (h : KeepsDone a x) : KeepsDone a (releaseVerifying x) := by
  ok_unfold [Workflow.releaseVerifying]
  repeat' kd_step

theorem KeepsDone.endOverRuns {a x : Stepping} {starting : Option StartPlace} (h : KeepsDone a x) :
    KeepsDone a (endOverRuns x starting) := by
  ok_unfold [Workflow.endOverRuns]
  repeat' kd_step

theorem KeepsDone.tellPullRequestAtAnotherHead {a x : Stepping} {t : Task} {c : String} {pr : PullRequest}
    (h : KeepsDone a x) : KeepsDone a (tellPullRequestAtAnotherHead x t c pr) := by
  ok_unfold [Workflow.tellPullRequestAtAnotherHead]
  repeat' kd_step

theorem KeepsDone.tellStuckMergeState {a x : Stepping} {t : Task} {row : Row} {r : Round} {by_ : String}
    (h : KeepsDone a x) : KeepsDone a (tellStuckMergeState x t row r by_) := by
  ok_unfold [Workflow.tellStuckMergeState]
  repeat' kd_step

/-- The round's open (`openRound`, since c2101c3a the generic `EffectOpen` of kind `round`, and no `worked` argument)
writes the task's `round` back in its shape, state and heads. -/
theorem KeepsDone.openRound {a x : Stepping} {ti : Nat} (h : KeepsDone a x) : KeepsDone a (openRound x ti) := by
  ok_unfold [Workflow.openRound]
  repeat' kd_step

theorem KeepsDone.stuckRound {a x : Stepping} {t : Task} {row : Row} {r : Round} {by_ : String}
    (h : KeepsDone a x) : KeepsDone a (stuckRound x t row r by_) := by
  ok_unfold [Workflow.stuckRound]
  repeat' kd_step

/-- The tell of a stuck round (`tellStuck`, Go `core/workflow/review.go:468-474` at c2101c3a): on its merge state or on
its other causes; neither writes a task or evidence. -/
theorem KeepsDone.tellStuck {a x : Stepping} {t : Task} {row : Row} {r : Round} {by_ : String}
    (h : KeepsDone a x) : KeepsDone a (tellStuck x t row r by_) := by
  unfold Workflow.tellStuck
  exact kd_ite (KeepsDone.tellStuckMergeState h) (KeepsDone.stuckRound h)

/-- The expiry of a deferred merge-state read (`deferredReviewExpired`, Go `core/workflow/review.go:461-480` at
08819779): the reviewer's row written without its wait, then the owner told of a stuck round (`tellStuck`); it writes
no task and no evidence. -/
theorem KeepsDone.deferredReviewExpired {a x : Stepping} {t : Task} {pr : PullRequest} {at' : Core.Time}
    (h : KeepsDone a x) : KeepsDone a (deferredReviewExpired x t pr at') := by
  ok_unfold [Workflow.deferredReviewExpired]
  repeat' kd_step

theorem KeepsDone.holdRetro {a x : Stepping} {ti : Nat} {t : Task} {hold : RetroHold} {n : Notice}
    (h : KeepsDone a x) (ht : TaskOK a.s ti t) : KeepsDone a (holdRetro x ti t hold n) := by
  ok_unfold [Workflow.holdRetro]
  repeat' kd_step
  all_goals first
    | exact TaskOK.notDone ht rfl (by dsimp only; decide)
    | (split <;> exact TaskOK.notDone ht rfl (by dsimp only; decide))

theorem KeepsDone.awaitChildren {a x : Stepping} {ti : Nat} {t : Task} {mb : Bool} {c : Handoff} {reason : String}
    {n : Notice} (h : KeepsDone a x) (ht : TaskOK a.s ti t) : KeepsDone a (awaitChildren x ti t mb c reason n) := by
  ok_unfold [Workflow.awaitChildren]
  repeat' kd_step
  all_goals exact TaskOK.notDone ht rfl (by dsimp only; decide)

theorem KeepsDone.holdsStart {a x : Stepping} {t : Task} {mb : Bool} {c : Handoff} {reason : String} {n : Notice}
    (h : KeepsDone a x) (ht : EnterOK a t) : KeepsDoneP a (holdsStart x t mb c reason n) := by
  have hti : TaskOK a.s (taskIndex x.s.tasks t.id).1 t := by rw [h.index]; exact ht
  show KeepsDoneP a _
  ok_unfold [Workflow.holdsStart]
  repeat' kd_step
  all_goals first
    | exact hti
    | exact TaskOK.congr hti rfl rfl rfl

theorem KeepsDone.takeMerge {a x : Stepping} {t : Task} {step : LineStep} {claim : String} {n : Notice}
    (h : KeepsDone a x) (ht : EnterOK a t) : KeepsDone a (takeMerge x t step claim n) := by
  have hti : TaskOK a.s (taskIndex x.s.tasks t.id).1 t := by rw [h.index]; exact ht
  ok_unfold [Workflow.takeMerge]
  repeat' kd_step
  all_goals exact TaskOK.notDone hti rfl (by dsimp only; decide)

theorem KeepsDone.waitAgent {a x : Stepping} {t : Task} {step : LineStep} {start : Owe} {since : Core.Time}
    (h : KeepsDone a x) (ht : EnterOK a t) : KeepsDone a (waitAgent x t step start since) := by
  ok_unfold [Workflow.waitAgent]
  repeat' kd_step
  all_goals (rw [(KeepsDone.emit (KeepsDone.mootAgentTask h)).index]; exact TaskOK.congr ht rfl rfl rfl)

theorem KeepsDone.enterReady {a x : Stepping} {t : Task} {step : LineStep} {claim reason : String}
    {movedBack fromAgent : Bool} {carried : Handoff} {ended : Notice} {failed : FailedInput} (h : KeepsDone a x)
    (ht : EnterOK a t) : KeepsDone a (enterReady x t step claim movedBack carried reason ended fromAgent failed) := by
  ok_unfold [Workflow.enterReady]
  dsimp only
  repeat' kd_step
  all_goals exact ht

/-- S3: telling the merger writes no task. -/
theorem KeepsDone.tellMerger {a x : Stepping} {ti : Nat} (h : KeepsDone a x) : KeepsDone a (tellMerger x ti) := by
  ok_unfold [Workflow.tellMerger]
  repeat' kd_step

/-- S3 (point 3): the held start of a stale step writes its view of the task, which has the task's shape. -/
theorem KeepsDone.holdRerun {a x : Stepping} {view : Task} {step : LineStep} {claim reason : String}
    (h : KeepsDone a x) (ht : EnterOK a view) : KeepsDone a (holdRerun x view step claim reason) := by
  ok_unfold [Workflow.holdRerun]
  repeat' kd_step
  all_goals exact ht

theorem KeepsDone.rerunStart {a x : Stepping} {view : Task} {step : LineStep} {claim reason : String}
    (h : KeepsDone a x) (ht : EnterOK a view) : KeepsDone a (rerunStart x view step claim reason) := by
  unfold Workflow.rerunStart
  split
  · exact KeepsDone.holdRerun h ht
  · exact KeepsDone.enterReady h ht

/-- S3 (points 1-3): the start of the first stale step keeps every task as it stood. -/
theorem KeepsDone.oweRerun {a x : Stepping} {ti : Nat} {why : String} (h : KeepsDone a x) :
    KeepsDone a (oweRerun x ti why) := by
  unfold Workflow.oweRerun
  dsimp only
  split
  · exact h
  · rename_i place hp
    have hti : ti < x.s.tasks.length := by
      rcases Nat.lt_or_ge ti x.s.tasks.length with hl | hl
      · exact hl
      · rw [List.getD_eq_getElem?_getD, List.getElem?_eq_none hl, Option.getD_none] at hp
        rw [show (default : Task).reruns = [] from rfl] at hp
        cases hp
    split
    · have hr := KeepsDone.rerunStart (view := { x.s.tasks.getD ti default with «at» := place })
        (step := (stepAt (x.s.tasks.getD ti default) place).1)
        (claim := claimOf x.s (x.s.tasks.getD ti default) place)
        (reason := rerunWords (x.s.tasks.getD ti default) why)
        (KeepsDone.forgetRunningAgent (task := (x.s.tasks.getD ti default).id) h)
        (EnterOK.congr (KeepsDone.fresh_at h hti) rfl rfl rfl)
      exact KeepsDone.mk h rfl (hr.2.2.1.trans h.2.2.1.symm) (hr.2.1.trans h.2.1.symm)
    · exact h

/-- S3 (R1): what follows an entry keeps every task as it stood. -/
theorem KeepsDone.afterEntry {a x : Stepping} {t : Task} {step : LineStep} (h : KeepsDone a x) :
    KeepsDone a (afterEntry x t step) := by
  unfold Workflow.afterEntry
  split
  · exact KeepsDone.tellMerger (KeepsDone.oweRerun h)
  · exact h

/-- S3: leaving the merge's reruns writes only the task's reruns. -/
theorem KeepsDone.clearReruns {a x : Stepping} {ti : Nat} (h : KeepsDone a x) : KeepsDone a (clearReruns x ti) :=
  KeepsDone.put (i := ti) h rfl rfl rfl (TaskOK.congr (h.task ti) rfl rfl rfl)

/-- S3 (point 2): a stale step's pass at the merge writes only the task's reruns, then the next rerun starts, or, past
the last rerun of a task whose own pull request merged to main, the merge already made is taken (bc1627a4). -/
theorem KeepsDone.rerunPassed {a x : Stepping} {ti : Nat} {place : Int64} {w : StepRecord} (h : KeepsDone a x) :
    KeepsDone a (rerunPassed x ti place w) := by
  rw [Rows.rerunPassed_eq]
  split
  · exact h
  · rename_i hh
    have hp : KeepsDone a { x with s.tasks := putTask x.s.tasks ti (Rows.passedRerun x ti) } :=
      KeepsDone.put (i := ti) h rfl rfl rfl (TaskOK.congr (h.task ti) rfl rfl rfl)
    have hE : KeepsDone a (Rows.rerunEnded x ti w) := KeepsDone.emit (KeepsDone.forgetRunningAgent hp)
    split
    · have hk : (taskIndex a.s.tasks (Rows.passedRerun x ti).id).1 = ti := by
        rw [← h.index]; exact Rows.taskIndex_nodup h.nodup (Rows.rerunPassed_lt hh)
      refine KeepsDone.takeMerge hE ?_
      show TaskOK a.s (taskIndex a.s.tasks (Rows.passedRerun x ti).id).1 _
      rw [hk]
      exact TaskOK.congr (h.task ti) rfl rfl rfl
    · exact KeepsDone.tellMerger (KeepsDone.oweRerun hE)

theorem KeepsDone.roundOpens {a x : Stepping} {ti : Nat} {by_ : String} (h : KeepsDone a x) :
    KeepsDone a (roundOpens x ti by_) := by
  unfold Workflow.roundOpens
  split
  · exact KeepsDone.openRound h
  · exact h

/-- INFRA-6532 spec R7 (revised 2026-12-19): the completion's clear of the task's round obligation writes only the
task's `round`; since c2101c3a `clearRound` returns the episode it answers beside the stepping (`clearRound_snd`). -/
theorem KeepsDone.clearRound {a x : Stepping} {ti : Nat} (h : KeepsDone a x) : KeepsDone a (clearRound x ti).2 := by
  rw [clearRound_snd]
  exact kd_ite h (KeepsDone.put (i := ti) h rfl rfl rfl (TaskOK.congr (h.task ti) rfl rfl rfl))

/-- The end of the round obligation emits its moot and writes only the task's `round`. -/
theorem KeepsDone.endRound {a x : Stepping} {ti : Nat} (h : KeepsDone a x) : KeepsDone a (endRound x ti) := by
  ok_unfold [Workflow.endRound]
  repeat' kd_step

theorem KeepsDone.enter {a x : Stepping} {t : Task} {movedBack : Bool} {carried : Handoff} {reason : String}
    {ended : Notice} (h : KeepsDone a x) (ht : EnterOK a t) : KeepsDone a (enter x t movedBack carried reason ended) := by
  ok_unfold [Workflow.enter]
  repeat' kd_step
  all_goals first
    | (guard_target =ₛ EnterOK a t; exact ht)
    | exact KeepsDone.fresh_id (KeepsDone.holdsStart (KeepsDone.forgetRunningAgent h) ht) t.id

theorem kd_foldl {α : Type} {a init : Stepping} {l : List α} {f : Stepping → α → Stepping}
    (h0 : KeepsDone a init) (hf : ∀ y t, KeepsDone a y → KeepsDone a (f y t)) : KeepsDone a (l.foldl f init) := by
  induction l generalizing init with
  | nil => exact h0
  | cons t l ih => exact ih (hf _ _ h0)

/-- The gate's half of the walk: one pass of the settle's finish makes done only a task whose attestation is complete
(`SettleAttest.finishPass_eq`), so every attester reading it holds a pass for it at its passed head
(`attested_of_taskAttested`), which the task made done keeps (`SettleAttest.finished` writes its state and wait). -/
theorem KeepsDone.finishPass {a x : Stepping} (h : KeepsDone a x) : KeepsDone a (finishPass x) := by
  have hT : KeepsDone a (SettleAttest.roundTells x) := by
    unfold SettleAttest.roundTells
    refine kd_foldl h fun y t hy => ?_
    split
    · exact hy
    · exact kd_foldl hy fun z e hz => by
        split
        · exact KeepsDone.tellInputHead hz
        · exact hz
  have hR : KeepsDone a (SettleAttest.roundReads x.s (SettleAttest.roundTells x)) := by
    unfold SettleAttest.roundReads
    refine kd_foldl hT fun y t hy => ?_
    split
    · exact hy
    · exact KeepsDone.queueAttestationRead hy
  rw [SettleAttest.finishPass_eq]
  unfold SettleAttest.roundWritten SettleAttest.roundOf
  refine ⟨h.1, hR.2.1, hR.2.2.1, by simp [h.2.2.2.1], fun i => ?_⟩
  dsimp only
  have hx := h.task i
  by_cases hi : i < x.s.tasks.length
  · rw [SettleAttest.getD_map_task _ _ hi]
    unfold SettleAttest.finished
    split
    · rename_i hc
      have hA : AttestedAtHead x.s (x.s.tasks.getD i default).id (x.s.tasks.getD i default).passedHead := by
        have h1 := attested_of_taskAttested (s := x.s) hc.2.2.2.1
        rw [attestedByAll_iff, taskOf_at h.nodup hi] at h1
        exact h1
      exact ⟨hx.1, fun _ => Or.inr (Or.inr (Or.inr (attested_congr h.2.1 h.shapes h.2.2.1 hA)))⟩
    · exact hx
  · have e1 : (x.s.tasks.map (SettleAttest.finished { x.s with tasks := x.s.tasks })).getD i default =
        x.s.tasks.getD i default := by
      simp only [List.getD_eq_getElem?_getD, List.getElem?_map]
      rw [List.getElem?_eq_none (by omega)]
      rfl
    rw [e1]
    exact hx

theorem KeepsDone.finishRounds {a : Stepping} :
    ∀ {n : Nat} {x : Stepping}, KeepsDone a x → KeepsDone a (finishRounds n x)
  | 0, _, h => h
  | n + 1, x, h => by
    unfold Workflow.finishRounds
    have h1 := KeepsDone.finishPass h
    dsimp only
    split
    · exact h1
    · exact KeepsDone.finishRounds h1

theorem KeepsDone.finishAttested {a x : Stepping} (h : KeepsDone a x) : KeepsDone a (finishAttested x) :=
  KeepsDone.finishRounds h

theorem KeepsDone.mergeAttested {a x : Stepping} {ti : Nat} (h : KeepsDone a x) :
    KeepsDoneP a (mergeAttested x ti) := by
  show KeepsDoneP a _
  ok_unfold [Workflow.mergeAttested]
  repeat' kd_step

theorem getD_default_of_le {l : List Task} {i : Nat} (h : l.length ≤ i) : l.getD i default = default := by
  rw [List.getD_eq_getElem?_getD, List.getElem?_eq_none h]
  rfl

theorem passRecorded_shape (st : Stepping) (ti : Nat) :
    shape (SettleFrame.passRecorded st ti).1 = shape (st.s.tasks.getD ti default) := by
  unfold SettleFrame.passRecorded
  dsimp only
  split
  · split <;> split <;> split <;> rfl
  · rfl

/-- `passAttested`'s second part, through its closed form (`SettleFrame.passGate_eq`): it writes only its task, of
the shape and state of the task it is given, and calls the merge's gate and `waitAttestation`. The merge's result
stays named, so that the unifier does not reduce it. -/
theorem KeepsDone.passGate {a x : Stepping} {j : Nat} {ls : Bool} {t : Task} {ch : Bool} (h : KeepsDone a x)
    (ht : TaskOK a.s j t) : KeepsDone a (SettleFrame.passGate x j ls t ch).2 := by
  have hP : KeepsDone a { x with s.tasks := putTask x.s.tasks j t } := KeepsDone.put h rfl rfl rfl ht
  have hM : KeepsDone a (Workflow.mergeAttested { x with s.tasks := putTask x.s.tasks j t } j).2 :=
    KeepsDone.mergeAttested hP
  rw [SettleFrame.passGate_eq]
  generalize Workflow.mergeAttested { x with s.tasks := putTask x.s.tasks j t } j = R at hM ⊢
  split
  · split
    · exact KeepsDone.waitAttestation hM
    · split
      · exact KeepsDone.put hM rfl rfl rfl (TaskOK.congr (hM.task j) rfl rfl rfl)
      · exact hM
  · split
    · exact KeepsDone.put h rfl rfl rfl (TaskOK.congr ht rfl rfl rfl)
    · exact h

/-- `passAttested` of a task the gate of the walk did not make done: its record of the pass keeps the task's shape and
state and may write its heads (`TaskOK.recorded`). -/
theorem KeepsDone.passAttested {a x : Stepping} {ti : Nat} (h : KeepsDone a x)
    (hd : DoneBefore a.s ti (x.s.tasks.getD ti default)) : KeepsDoneP a (passAttested x ti) := by
  show KeepsDone a (Workflow.passAttested x ti).2
  rw [SettleFrame.passAttested_eq, SettleFrame.recordThen_eq]
  exact KeepsDone.passGate h
    (TaskOK.recorded (h.task ti) hd (passRecorded_shape x ti) (SettleFrame.passRecorded_state x ti))

/-- A move on (Go `moveOnWithApproval`, `core/workflow/step.go:332-359` at c2101c3a) of a task the gate of the walk did
not make done: the binding of an approval it may emit writes no task and no evidence. -/
theorem KeepsDone.moveOnWithApproval {a x : Stepping} {ti : Nat} {c : Handoff} {n : Notice} {w : StepRecord}
    {head : String} {pull : Int64} (h : KeepsDone a x) (hd : DoneBefore a.s ti (x.s.tasks.getD ti default)) :
    KeepsDone a (moveOnWithApproval x ti c n w head pull) := by
  have hp : KeepsDone a (Workflow.passAttested x ti).2 := KeepsDone.passAttested h hd
  ok_unfold [Workflow.moveOnWithApproval]
  repeat' kd_step
  all_goals first
    | exact hd
    | (rename_i hc
       by_cases hti : ti < (Workflow.passAttested x ti).2.s.tasks.length
       · exact EnterOK.congr (KeepsDone.fresh_at hp hti) rfl rfl rfl
       · exfalso
         rw [getD_default_of_le (by omega)] at hc
         exact hc (by decide))

/-- Go's `moveOn` (`core/workflow/step.go:328-330` at c2101c3a): `moveOnWithApproval` binding no approval. -/
theorem KeepsDone.moveOn {a x : Stepping} {ti : Nat} {c : Handoff} {n : Notice} {w : StepRecord}
    (h : KeepsDone a x) (hd : DoneBefore a.s ti (x.s.tasks.getD ti default)) : KeepsDone a (moveOn x ti c n w) :=
  KeepsDone.moveOnWithApproval h hd

/-- One failed input's return: its task written running at its last implementation step, then entered. -/
theorem KeepsDone.returnInputStep {a p : Stepping} {t : Task} {row : Row} {carried : Handoff} {reviewBody : String}
    {id : String} (h : KeepsDone a p) : KeepsDone a (returnInputStep p t row carried reviewBody id) := by
  unfold Workflow.returnInputStep
  dsimp only
  split
  · exact h
  · have hs : (returnedInput p.s id).state ≠ TaskDone := by simp only [returnedInput]; decide
    exact KeepsDone.markAgentWait (KeepsDone.oweFailedFrom
      (KeepsDone.enter (KeepsDone.put (KeepsDone.leftFrom h) rfl rfl rfl (TaskOK.notDone (h.task _) rfl hs))
        (EnterOK.notDone (KeepsDone.fresh_id h id) rfl hs)))

/-- The settle's return of a task: written running at its last implementation step, then entered. -/
theorem KeepsDone.returnMoved {a p : Stepping} {id : String} {why : FailedInput} (h : KeepsDone a p) :
    KeepsDone a (returnMoved p id why) := by
  unfold Workflow.returnMoved
  dsimp only
  have hs : (returnedInput p.s id).state ≠ TaskDone := by simp only [returnedInput]; decide
  exact KeepsDone.markAgentWait (KeepsDone.oweFailedFrom
    (KeepsDone.enter (KeepsDone.put (KeepsDone.leftFrom h) rfl rfl rfl (TaskOK.notDone (h.task _) rfl hs))
      (EnterOK.notDone (KeepsDone.fresh_id h id) rfl hs)))

/-- The settle's last pass returns or rejoins tasks, and makes none done. -/
theorem KeepsDone.returnLacking {a x : Stepping} (h : KeepsDone a x) : KeepsDone a (returnLacking x) := by
  rw [returnLacking_eq]
  split
  · exact h
  · exact kd_forIn h fun t _ p hp => by
      show KeepsDone a (lackingStep x.s t p)
      unfold lackingStep
      split
      · split
        -- while a task verifies the pass holds the task: the wait writes only its wait
        · exact KeepsDone.waitVerifying hp
        · exact KeepsDone.returnMoved hp
      · split
        · exact KeepsDone.rejoinAttester hp
        · exact hp

/-- The return of attested work, through its trace (`returnAttested_input_trace`, `ProofsReturn.lean`; since c2101c3a
with the return's `reason`, the review words of a return that carries no report). -/
theorem KeepsDone.returnAttested {a x : Stepping} {ti : Nat} {c : Handoff} {reason : String} (h : KeepsDone a x) :
    KeepsDoneP a (returnAttested x ti c reason) := by
  show KeepsDone a (Workflow.returnAttested x ti c reason).2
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
  have htells : KeepsDone a (failedTells (Workflow.waitAttestation x ti) (x.s.tasks.getD ti default)
      (toldFor x ti)) := by
    unfold failedTells
    exact forIn_inv (KeepsDone a) (KeepsDone.waitAttestation h) fun _ _ p hp => KeepsDone.tellInputHead hp
  rcases Bool.eq_false_or_eq_true (aTaskVerifies x.s.tasks) with hv | hv
  -- while a task verifies the failed inputs are held, each hold writing one task's wait
  · rw [returnAttested_held_trace x ti c reason ha himp hins hf' hv]
    exact holdInputs_inv (KeepsDone a) (fun _ _ hp => KeepsDone.waitVerifying hp) _ _ htells
  · rw [returnAttested_input_trace x ti c reason ha himp hins hf' hv, returnInputTrace_loop]
    exact forIn_inv (KeepsDone a) htells fun _ _ p hp => KeepsDone.returnInputStep hp

theorem KeepsDone.returnWork {a x : Stepping} {ti : Nat} {rt : Int64} {c : Handoff} {reason : String}
    {n : Notice} {w : StepRecord} (h : KeepsDone a x) (hti : ti < x.s.tasks.length) :
    KeepsDone a (returnWork x ti rt c reason n w) := by
  have hr : KeepsDone a (Workflow.returnAttested x ti c reason).2 := KeepsDone.returnAttested h
  have hti' : ti < (Workflow.returnAttested x ti c reason).2.s.tasks.length := by
    rw [hr.2.2.2.1, ← h.2.2.2.1]; exact hti
  ok_unfold [Workflow.returnWork]
  repeat' kd_step
  -- The return enters the task running (Go 3b377c07), so it is entered as no done task (`EnterOK.notDone`), which
  -- `kd_step` may already close, leaving the stepping the return starts from (`hr`).
  all_goals first
    | exact hr
    | exact EnterOK.congr (KeepsDone.fresh_at hr hti') rfl rfl rfl
    | exact EnterOK.notDone (KeepsDone.fresh_at hr hti') rfl (by dsimp only; decide)

theorem KeepsDone.endHold {a x : Stepping} {ti : Nat} {reason : String} {w : StepRecord} (h : KeepsDone a x)
    (hti : ti < x.s.tasks.length) : KeepsDone a (endHold x ti reason w) := by
  ok_unfold [Workflow.endHold]
  repeat' kd_step
  all_goals exact EnterOK.congr (KeepsDone.fresh_at h hti) rfl rfl rfl

/-- What an entry (`Entry`, `enters`) leaves of the entered task's state: its own, or one that is not done (held for
its children at its retro, awaiting them, or verifying at the merge's take). -/
theorem DoneOnly.entry_state {B : Stepping} {i : Nat} {T' : Task} {mb : Bool} {c : Handoff} {reason : String}
    {ended : Notice} {suffix : List Effect} {s' : State} {effs : List Effect}
    (h : Entry B i T' mb c reason ended suffix s' effs) (hi : i < B.s.tasks.length) :
    (s'.tasks.getD i default).state = T'.state ∨ (s'.tasks.getD i default).state ≠ TaskDone := by
  have hw : ∀ X : Task, (X.state = T'.state ∨ X.state ≠ TaskDone) →
      ((B.s.tasks.set i X).getD i default).state = T'.state ∨ ((B.s.tasks.set i X).getD i default).state ≠ TaskDone :=
    fun X hX => by rw [getD_set_self hi]; exact hX
  have hwait : (if HoldPoint T' then { T' with retroHeldTold := [] } else T').state = T'.state ∨
      (if HoldPoint T' then { T' with retroHeldTold := [] } else T').state ≠ TaskDone := by
    split <;> exact Or.inl rfl
  have hbusy : ({ (if HoldPoint T' then { T' with retroHeldTold := [] } else T') with wait := WaitAgent } : Task).state =
      T'.state ∨
      ({ (if HoldPoint T' then { T' with retroHeldTold := [] } else T') with wait := WaitAgent } : Task).state ≠
        TaskDone := by
    split <;> exact Or.inl rfl
  have hverify :
      ({ (if HoldPoint T' then { T' with retroHeldTold := [] } else T') with state := TaskVerifying } : Task).state =
        T'.state ∨
      ({ (if HoldPoint T' then { T' with retroHeldTold := [] } else T') with state := TaskVerifying } : Task).state ≠
        TaskDone :=
    Or.inr (show TaskVerifying ≠ TaskDone by decide)
  have hout : ∀ {next : State} {last : Core.EffectID} {ra : List AgentOccupant} {pre suf : List Effect},
      EntryOutput next last ra pre suf s' effs → s'.tasks = next.tasks :=
    fun ho => by rw [ho.1]
  have hafter : ∀ {next : State} {last : Core.EffectID} {ra : List AgentOccupant} {pre : List Effect} {a : Core.Time}
      {u : Task} {st : LineStep} {suf : List Effect},
      AfterOutput next last ra pre a u st suf s' effs → s'.tasks = next.tasks :=
    fun ho => (congrArg State.tasks ho.1).trans (Rows.afterEntry_tasks _ _ _)
  unfold Entry at h
  dsimp only at h
  obtain ⟨h1, h2, h3, h4, h5, h6, h7⟩ := h
  cases hh : (retroHoldOf B.s T').2
  · cases hc : childrenHold B T' ended.phase
    · by_cases ha : (stepAt T' T'.«at»).1.phase = Accepting
      · rw [hout (h3 hh hc ha)]; exact hw _ (Or.inl rfl)
      · refine SettleAttest.by_prop (h4 hh hc ha)
          (fun hb => And.intro (h5 hh hc ha hb) (And.intro (h6 hh hc ha hb) (h7 hh hc ha hb)))
          (fun ho => by rw [hout ho]; exact hw _ hbusy) (fun hr => ?_)
        obtain ⟨i5, i6, i7⟩ := hr
        refine SettleAttest.by_bool i5 (fun ht => And.intro (i6 ht) (i7 ht))
          (fun ho => by rw [hout ho]; exact hw _ hverify) (fun hr => ?_)
        obtain ⟨j6, j7⟩ := hr
        exact SettleAttest.by_bool j6 j7 (fun ho => by rw [hafter ho]; exact hw _ hwait)
          (fun ho => by rw [hafter ho]; exact hw _ hwait)
    · rw [hout (h2 hh hc)]; exact hw _ (Or.inr (show TaskAwaitingChildren ≠ TaskDone by decide))
  · rw [hout (h1 hh)]; exact hw _ (Or.inr (show TaskHeldForChildren ≠ TaskDone by decide))

/-- A move of a task the gate of the walk did not make done leaves it done only where the reference holds it done, it
merges, or the plan does not attest (`DoneBefore`): the merge's gate a move reads (`passAttested`) runs only for a
task that merges, a move past the line makes it done only where it merges or the plan does not attest (`doneState`),
and an entry makes no task done (`entry_state`). -/
theorem DoneOnly.moveOn_doneBefore {a x : Stepping} {ti : Nat} {c : Handoff} {n : Notice} {w : StepRecord}
    (h : KeepsDone a x) (hti : ti < x.s.tasks.length) (hd : DoneBefore a.s ti (x.s.tasks.getD ti default)) :
    DoneBefore a.s ti ((moveOn x ti c n w).s.tasks.getD ti default) := by
  have hk : KeepsDone a (moveOn x ti c n w) := KeepsDone.moveOn h hd
  have hsh : shape ((moveOn x ti c n w).s.tasks.getD ti default) = shape (x.s.tasks.getD ti default) :=
    (hk.task ti).1.trans (h.task ti).1.symm
  intro hdone
  by_cases hm : merges (x.s.tasks.getD ti default) = true
  · exact Or.inr (Or.inl ((merges_shape hsh).trans hm))
  have hm' : merges (x.s.tasks.getD ti default) = false := by simpa using hm
  have hrm : merges (SettleFrame.passRecorded x ti).1 = false := (merges_shape (passRecorded_shape x ti)).trans hm'
  have hpass : (passAttested x ti).1 = false ∧
      ((passAttested x ti).2.s.tasks.getD ti default).state = (x.s.tasks.getD ti default).state ∧
      (passAttested x ti).2.s.tasks.length = x.s.tasks.length := by
    rw [SettleFrame.passAttested_eq, SettleFrame.recordThen_eq, SettleFrame.passGate_eq]
    simp only [hrm, Bool.and_false, Bool.false_and, Bool.false_eq_true, ↓reduceIte]
    split
    · refine ⟨rfl, ?_, by simp [putTask]⟩
      show ((x.s.tasks.set ti _).getD ti default).state = _
      rw [getD_set_self hti]
      exact SettleFrame.passRecorded_state x ti
    · exact ⟨rfl, rfl, rfl⟩
  obtain ⟨hheld, hst, hlen⟩ := hpass
  have hp : KeepsDone a (passAttested x ti).2 := KeepsDone.passAttested h hd
  have hemit : ∀ (st : Stepping) (f : Effect), (emit st f).2.s.tasks = st.s.tasks := fun st f => by rw [emit_eq]
  have htell : ∀ (st : Stepping) (m : Notice), (tellEnded st m).s.tasks = st.s.tasks := fun st m => by
    unfold Workflow.tellEnded
    split
    · exact hemit _ _
    · rfl
  have e := moveOn_through (c := c) (n := n) (w := w) hheld
  dsimp only at e
  rw [e] at hdone
  generalize (passAttested x ti).2 = B at hst hlen hp hdone
  have hlt : ti < B.s.tasks.length := by rw [hlen]; exact hti
  have hmB : merges (B.s.tasks.getD ti default) = false :=
    (merges_shape ((hp.task ti).1.trans (h.task ti).1.symm)).trans hm'
  split at hdone
  · rw [hemit, htell] at hdone
    dsimp only at hdone
    rw [getD_set_self hlt] at hdone
    dsimp only at hdone
    unfold Workflow.doneState at hdone
    split at hdone
    · exact absurd hdone (by decide)
    · rename_i hc
      simp only [hmB, Bool.not_false, Bool.and_true, Bool.not_eq_true] at hc
      exact Or.inr (Or.inr (hp.2.1.symm.trans hc))
  · rw [hemit] at hdone
    have hE := (enters (B := Leaves B (B.s.tasks.getD ti default).id (B.s.tasks.getD ti default).«at») (i := ti)
      (T' := { B.s.tasks.getD ti default with «at» := (B.s.tasks.getD ti default).«at» + 1 }) rfl
      (Rows.taskIndex_nodup hp.nodup hlt) hlt false c "" n).2.2.2
    simp only [Leaves_tasks] at hE
    rcases DoneOnly.entry_state hE hlt with hs | hs
    · have hx : (x.s.tasks.getD ti default).state = TaskDone := hst ▸ (hs.symm.trans hdone)
      rcases hd hx with h1 | h1 | h1
      · exact Or.inl h1
      · exact Or.inr (Or.inl ((merges_shape hsh).trans h1))
      · exact Or.inr (Or.inr h1)
    · exact absurd hdone hs

/-- The end of a hold as work on main (`applyOnMain`) of a task the gate of the walk did not make done: a move on
(`KeepsDone.moveOn`), then the moved task's passed head written, of a task that the move left done only where the
reference holds it done, it merges, or the plan does not attest (`moveOn_doneBefore`, `TaskOK.recorded`). -/
theorem KeepsDone.applyOnMain {a x : Stepping} {at' : Core.Time} {ti : Nat} {c : Handoff} {n : Notice}
    {w : StepRecord} {head : String} (h : KeepsDone a x) (hti : ti < x.s.tasks.length)
    (hd : DoneBefore a.s ti (x.s.tasks.getD ti default)) :
    KeepsDone a (applyOnMain x at' ti c n w head) := by
  have h' : KeepsDone a { x with s.movedAt := at' } := KeepsDone.mk h rfl rfl rfl
  have hm : KeepsDone a (Workflow.moveOn { x with s.movedAt := at' } ti c n w) := KeepsDone.moveOn h' hd
  have hdm := DoneOnly.moveOn_doneBefore (c := c) (n := n) (w := w) h' hti hd
  unfold Workflow.applyOnMain
  exact KeepsDone.put hm rfl rfl rfl (DoneOnly.TaskOK.recorded (hm.task ti) hdm rfl rfl)

theorem KeepsDone.releaseHeldRetro {a x : Stepping} (h : KeepsDone a x) : KeepsDone a (releaseHeldRetro x) := by
  ok_unfold [Workflow.releaseHeldRetro]
  repeat' kd_step
  all_goals
    rename_i ti y hy hc _ _
    by_cases hti : ti < y.s.tasks.length
    · exact EnterOK.notDone (KeepsDone.fresh_at hy hti) rfl (by dsimp only; decide)
    · exfalso
      rw [getD_default_of_le (by omega)] at hc
      exact hc (by decide)

/-- One pass of the settle's loop (`SettleAttest.settleBody`): it leaves the stepping, rejoins a task, or moves on a
task that runs; since c2101c3a the move may bind an approval (`moveOnWithApproval`, Go
`core/workflow/attest.go:1095-1107`). -/
theorem DoneOnly.settleBody_runs (settled : State) (t : Task) (st : Stepping) :
    ∃ y, SettleAttest.settleBody settled t st = ForInStep.yield y ∧
      (y = st ∨ (∃ c, y = rejoinAttester st (taskIndex st.s.tasks t.id).1 c) ∨
        t.state = TaskRunning ∧
          ∃ c e w hd pl, y = moveOnWithApproval st (taskIndex st.s.tasks t.id).1 c e w hd pl) := by
  unfold SettleAttest.settleBody
  simp only [Id.run_pure, Id.run_bind, bind, pure]
  repeat' split
  all_goals first
    | exact ⟨_, rfl, Or.inl rfl⟩
    | exact ⟨_, rfl, Or.inr (Or.inl ⟨_, rfl⟩)⟩
    | (refine ⟨_, rfl, Or.inr (Or.inr ⟨?_, _, _, _, _, _, rfl⟩)⟩; simp_all)

/-- One pass of the settle of the attestations: the finish, then each task of the stepping the finish left (`S`) rejoined, or
moved on where it runs and waits for its attestation. A task that runs in `S` still runs at its move, since a pass of
the loop writes only its own task but for tasks the finish makes done from passed (`SettleFrame.moveOn_frame`,
`SettleFrame.rejoin_frame`): each move is of a task the gate of the walk did not make done. -/
theorem KeepsDone.settlePass {a x : Stepping} (h : KeepsDone a x) : KeepsDone a (settlePass x) := by
  rw [SettleAttest.settlePass_eq]
  split
  · exact h
  have hF : KeepsDone a (Workflow.finishAttested x) := KeepsDone.finishAttested h
  generalize Workflow.finishAttested x = S at hF ⊢
  have hNS : (S.s.tasks.map (·.id)).Nodup := hF.nodup
  let P : List Task → Stepping → Prop := fun done y =>
    KeepsDone a y ∧ ∀ u ∈ S.s.tasks, u.id ∉ done.map (·.id) → u.state = TaskRunning →
      (y.s.tasks.getD (taskIndex y.s.tasks u.id).1 default).state = TaskRunning
  have hP : P S.s.tasks (Id.run (forIn S.s.tasks S (SettleAttest.settleBody S.s))) := by
    refine Rows.forIn_prefix S.s.tasks S (SettleAttest.settleBody S.s) P ⟨hF, fun u hu _ hr => by
      rw [getD_taskIndex_of_mem hNS hu]; exact hr⟩ ?_
    intro done t rest y hl ⟨hy, hrun⟩
    have ht : t ∈ S.s.tasks := by rw [hl]; simp
    have hnd : (done ++ t :: rest).map (·.id) |>.Nodup := by rw [← hl]; exact hNS
    have htd : t.id ∉ done.map (·.id) := by
      intro hm
      simp only [List.map_append, List.map_cons] at hnd
      exact (List.nodup_append.1 hnd).2.2 _ hm _ (List.mem_cons_self) rfl
    have hfound : t.id ∈ y.s.tasks.map (·.id) := by rw [hy.ids, ← hF.ids]; exact List.mem_map_of_mem ht
    obtain ⟨hti, hid⟩ := Rows.taskIndex_mem hfound
    have hother : ∀ y' : Stepping, SettleFrame.Frame (taskIndex y.s.tasks t.id).1 y y' →
        ∀ u ∈ S.s.tasks, u.id ∉ (done ++ [t]).map (·.id) → u.state = TaskRunning →
          (y'.s.tasks.getD (taskIndex y'.s.tasks u.id).1 default).state = TaskRunning := by
      intro y' hfr u hu hud hr
      have hud' : u.id ∉ done.map (·.id) := fun hm =>
        hud (by simp only [List.map_append]; exact List.mem_append_left _ hm)
      have hne : u.id ≠ t.id := fun he => hud (by simp [he])
      have hix : taskIndex y'.s.tasks u.id = taskIndex y.s.tasks u.id := SettleAttest.taskIndex_ids hfr.1.2.2.1 u.id
      rw [hix]
      have hfu : u.id ∈ y.s.tasks.map (·.id) := by rw [hy.ids, ← hF.ids]; exact List.mem_map_of_mem hu
      obtain ⟨-, huid⟩ := Rows.taskIndex_mem hfu
      have hij : (taskIndex y.s.tasks u.id).1 ≠ (taskIndex y.s.tasks t.id).1 := by
        intro he; rw [he, hid] at huid; exact hne huid.symm
      have hyu := hrun u hu hud' hr
      rcases hfr.2 _ hij with e | ⟨hp, -⟩
      · rw [e]; exact hyu
      · rw [hyu] at hp; exact absurd hp (by decide)
    obtain ⟨y', hb, hc⟩ := DoneOnly.settleBody_runs S.s t y
    refine ⟨y', hb, ?_⟩
    rcases hc with rfl | ⟨b, rfl⟩ | ⟨hr, c, e, w, hd', pl, rfl⟩
    · exact ⟨hy, fun u hu hud =>
        hrun u hu (fun hm => hud (by simp only [List.map_append]; exact List.mem_append_left _ hm))⟩
    · exact ⟨KeepsDone.rejoinAttester hy, hother _ (SettleFrame.rejoin_frame y _ b).1⟩
    · have hd : DoneBefore a.s (taskIndex y.s.tasks t.id).1
          (y.s.tasks.getD (taskIndex y.s.tasks t.id).1 default) :=
        fun hdn => absurd (hdn.symm.trans (hrun t ht htd hr)) (by decide)
      exact ⟨KeepsDone.moveOnWithApproval hy hd,
        hother _ (SettleFrame.moveOnWithApproval_frame y _ c e w hd' pl hti hy.nodup).1⟩
  exact hP.1

/-- The settle of the attestations, its pass repeated until a pass changes nothing, makes a task done only through the
gate, as each pass does. -/
theorem KeepsDone.settleAttestations {a x : Stepping} (h : KeepsDone a x) :
    KeepsDone a (settleAttestations x) :=
  SettleRepeat.settle_inv (KeepsDone a) (fun _ hx => KeepsDone.settlePass hx) x h

theorem KeepsDone.tellLateReview {a x : Stepping} {ti : Nat} {entry : Int64} {c : Handoff} {row : Row}
    (h : KeepsDone a x) : KeepsDone a (tellLateReview x ti entry c row) := by
  ok_unfold [Workflow.tellLateReview]
  repeat' kd_step

theorem KeepsDone.mergerCompleted {a x : Stepping} {r : Report} {entry : Run} (h : KeepsDone a x) :
    KeepsDone a (mergerCompleted x r entry) := by
  ok_unfold [Workflow.mergerCompleted]
  repeat' kd_step

/-! S3: the functions of the widened `pull_request` event (the review event and the change). They write no evidence and
make no task done; what the round after does is `settleRound`'s (`DoneOnlyStep.lean`). -/

theorem KeepsDone.withdrawAgentWaits {a x : Stepping} {which : AgentWaiter → Bool} {by_ : Core.Withdrawal}
    (h : KeepsDone a x) : KeepsDone a (withdrawAgentWaits x which by_) := by
  ok_unfold [Workflow.withdrawAgentWaits]
  repeat' kd_step

theorem KeepsDone.supersedeReruns {a x : Stepping} {t : Task} (h : KeepsDone a x) :
    KeepsDone a (supersedeReruns x t) := by
  ok_unfold [Workflow.supersedeReruns]
  repeat' kd_step

theorem KeepsDone.rerunAgain {a x : Stepping} {ti : Nat} {why : String} {stale : List Int64} {newCommit : Bool}
    (h : KeepsDone a x) : KeepsDone a (rerunAgain x ti why stale newCommit) := by
  ok_unfold [Workflow.rerunAgain]
  repeat' kd_step

theorem KeepsDone.resetApproval {a x : Stepping} {ti : Nat} {why : String} {stale : List Int64} {newCommit : Bool}
    (h : KeepsDone a x) : KeepsDone a (resetApproval x ti why stale newCommit) := by
  ok_unfold [Workflow.resetApproval]
  repeat' kd_step

theorem KeepsDone.resetOn {a x : Stepping} {ti : Nat} {o : OwnEvent} (h : KeepsDone a x) :
    KeepsDone a (resetOn x ti o) := by
  ok_unfold [Workflow.resetOn]
  repeat' kd_step

theorem KeepsDone.startApproval {a x : Stepping} {d : ReviewDecision} {rv : Review} (h : KeepsDone a x) :
    KeepsDone a (startApproval x d rv) := by
  ok_unfold [Workflow.startApproval]
  repeat' kd_step

theorem KeepsDone.decideEach {a x : Stepping} {t : Task} {rv : Review} {d : ReviewDecision} {own : Bool} {li : Nat}
    {linked : Bool} {entry : Run} (h : KeepsDone a x) : KeepsDone a (decideEach x t rv d own li linked entry) := by
  ok_unfold [Workflow.decideEach]
  repeat' kd_step

/-- Go's `carryLegacyApproval` (`core/workflow/approval.go:531-550` at c2101c3a) writes the approval, or the reason
and the reviewer's rerun (`rerunAgain`): no evidence, and no task but the task's reruns. -/
theorem KeepsDone.carryLegacyApproval {a x : Stepping} {ti : Nat} {from_ : String} (h : KeepsDone a x) :
    KeepsDone a (carryLegacyApproval x ti from_) := by
  ok_unfold [Workflow.carryLegacyApproval]
  repeat' kd_step

/-- A change of a pull request of the task: since c2101c3a a head move that is no new work carries a pre-upgrade
approval (`carryLegacyApproval`). -/
theorem KeepsDone.changeOn {a x : Stepping} {ti : Nat} {p : PullRequestEvent} (h : KeepsDone a x) :
    KeepsDone a (changeOn x ti p) := by
  ok_unfold [Workflow.changeOn]
  repeat' kd_step

/-- The tell of a rejection on work on main writes no task, no evidence and not the plan (`tellRejection_prompts`). -/
theorem KeepsDone.tellRejection {a x : Stepping} {t : Task} {row : Row} {other : Nat} {by_ : String}
    (h : KeepsDone a x) : KeepsDone a (tellRejection x t row other by_) := by
  obtain ⟨⟨told, last, hs⟩, -, -⟩ := tellRejection_prompts x t row other by_
  exact ⟨h.1, by rw [hs]; exact h.2.1, by rw [hs]; exact h.2.2.1, by rw [hs]; exact h.2.2.2.1,
    fun i => by rw [hs]; exact h.task i⟩

set_option maxHeartbeats 4000000 in
/-- The review event: since c2101c3a it has no branch outside the round, so it returns no task (Go `reviewOn`,
`core/workflow/approval.go:397-500` at c2101c3a). -/
theorem KeepsDone.reviewOn {a x : Stepping} {ti : Nat} {rv : Review} (h : KeepsDone a x) :
    KeepsDone a (reviewOn x ti rv) := by
  ok_unfold [Workflow.reviewOn]
  repeat' kd_step

/-- info: 'Workflow.KeepsDone.finishPass' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms KeepsDone.finishPass
/-- info: 'Workflow.KeepsDone.settlePass' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms KeepsDone.settlePass
/-- info: 'Workflow.KeepsDone.settleAttestations' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms KeepsDone.settleAttestations

end Workflow
