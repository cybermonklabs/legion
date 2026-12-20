import Cores.ProgressLine.Workflow.DoneOnlyWalk
import Cores.ProgressLine.Workflow.RerunDone

namespace ProgressLine
open _root_.Workflow

/-!
# The walk over passed heads (INFRA-6532, #10082, (ii))

`KeepsHeads a b`: `b` keeps `a`'s task count and, at each index, the task's id and passed head. The copy writes a
task's passed head in one place only, `passAttested`'s record of a pass (`Attest.lean`), where the task does not wait
for its attestation; the head it writes is `passHead`'s, the joined head at the owner's sign-off of a task that
implements nothing and the head its step names at every other pass (LEGION, 2026-12-19 06:55:33Z;
`SignOffRules.pass_records_passHead`). This walk follows `DoneOnlyWalk.lean` (its combinators and its dispatch by the
head of the term) for every function the settle runs but the settle's pass itself, which `SettleHeads.lean` reads
through the settle's chain: there a task moves only from a wait for attestation, so the pass it records writes no
head.
-/

namespace Workflow

set_option linter.unusedSimpArgs false

namespace HeadsWalk

/-- What the walk keeps of a task: its id and its passed head. -/
def hshape (t : Task) : String × String := (t.id, t.passedHead)

/-- `T`, written at index `i` of a stepping from `a`: `a`'s task there in id and passed head. -/
def HeadOK (a : State) (i : Nat) (T : Task) : Prop := hshape T = hshape (a.tasks.getD i default)

theorem HeadOK.congr {a : State} {i : Nat} {T T' : Task} (hT : HeadOK a i T) (hsh : hshape T' = hshape T) :
    HeadOK a i T' := hsh.trans hT

end HeadsWalk

open HeadsWalk

/-- `b` keeps `a`'s task count and each task's id and passed head. -/
def KeepsHeads (a b : Stepping) : Prop :=
  (a.s.tasks.map (·.id)).Nodup ∧ b.s.tasks.length = a.s.tasks.length ∧ ∀ i, HeadOK a.s i (b.s.tasks.getD i default)

/-- A task the stepping from `a` enters: `a`'s task of its id in id and passed head. -/
abbrev EnterHeadOK (a : Stepping) (t : Task) : Prop := HeadOK a.s (taskIndex a.s.tasks t.id).1 t

theorem KeepsHeads.refl (a : Stepping) (hN : (a.s.tasks.map (·.id)).Nodup) : KeepsHeads a a :=
  ⟨hN, rfl, fun _ => rfl⟩

theorem KeepsHeads.task {a b : Stepping} (h : KeepsHeads a b) (i : Nat) : HeadOK a.s i (b.s.tasks.getD i default) :=
  h.2.2 i

theorem KeepsHeads.head {a b : Stepping} (h : KeepsHeads a b) (i : Nat) :
    (b.s.tasks.getD i default).passedHead = (a.s.tasks.getD i default).passedHead :=
  congrArg Prod.snd (h.task i)

theorem KeepsHeads.ids {a b : Stepping} (h : KeepsHeads a b) : b.s.tasks.map (·.id) = a.s.tasks.map (·.id) := by
  refine List.ext_getElem (by simp [h.2.1]) fun i h1 h2 => ?_
  have := congrArg Prod.fst (h.task i)
  simp only [hshape, List.getD_eq_getElem?_getD, List.getElem?_eq_getElem (by simpa using h1),
    List.getElem?_eq_getElem (by simpa using h2), Option.getD_some] at this
  simpa using this

theorem KeepsHeads.heads {a b : Stepping} (h : KeepsHeads a b) :
    b.s.tasks.map (·.passedHead) = a.s.tasks.map (·.passedHead) := by
  refine List.ext_getElem (by simp [h.2.1]) fun i h1 h2 => ?_
  have := h.head i
  simp only [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem (by simpa using h1),
    List.getElem?_eq_getElem (by simpa using h2), Option.getD_some] at this
  simpa using this

theorem KeepsHeads.index {a b : Stepping} (h : KeepsHeads a b) (id : String) :
    taskIndex b.s.tasks id = taskIndex a.s.tasks id :=
  SettleAttest.taskIndex_ids h.ids id

theorem KeepsHeads.nodup {a b : Stepping} (h : KeepsHeads a b) : (b.s.tasks.map (·.id)).Nodup := by
  rw [h.ids]; exact h.1

theorem KeepsHeads.trans {a b c : Stepping} (h1 : KeepsHeads a b) (h2 : KeepsHeads b c) : KeepsHeads a c :=
  ⟨h1.1, h2.2.1.trans h1.2.1, fun i => (h2.task i).trans (h1.task i)⟩

/-- A record update that keeps the tasks. -/
theorem KeepsHeads.mk {a x : Stepping} {S : State} {E : List Effect} {t : Core.Time} (h : KeepsHeads a x)
    (ht : S.tasks = x.s.tasks) : KeepsHeads a { s := S, effects := E, «at» := t } :=
  ⟨h.1, by rw [ht]; exact h.2.1, fun i => by rw [ht]; exact h.task i⟩

/-- A record update that writes one task `HeadOK` holds of. -/
theorem KeepsHeads.put {a x : Stepping} {S : State} {E : List Effect} {t : Core.Time} {i : Nat} {T : Task}
    (h : KeepsHeads a x) (ht : S.tasks = putTask x.s.tasks i T) (hT : HeadOK a.s i T) :
    KeepsHeads a { s := S, effects := E, «at» := t } := by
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

theorem KeepsHeads.fresh_id {a x : Stepping} (h : KeepsHeads a x) (id : String) :
    EnterHeadOK a (x.s.tasks.getD (taskIndex x.s.tasks id).1 default) := by
  have hi := Rows.taskIndex_getD_self x.s.tasks id
  show HeadOK a.s (taskIndex a.s.tasks (x.s.tasks.getD (taskIndex x.s.tasks id).1 default).id).1 _
  rw [← h.index, hi]
  exact h.task _

theorem KeepsHeads.fresh_at {a x : Stepping} (h : KeepsHeads a x) {ti : Nat} (hti : ti < x.s.tasks.length) :
    EnterHeadOK a (x.s.tasks.getD ti default) := by
  show HeadOK a.s (taskIndex a.s.tasks (x.s.tasks.getD ti default).id).1 _
  rw [← h.index, Rows.taskIndex_nodup h.nodup hti]
  exact h.task ti

theorem EnterHeadOK.congr {a : Stepping} {t t' : Task} (ht : EnterHeadOK a t) (hsh : hshape t' = hshape t) :
    EnterHeadOK a t' := by
  have hid : t'.id = t.id := congrArg Prod.fst hsh
  show HeadOK a.s (taskIndex a.s.tasks t'.id).1 t'
  rw [hid]
  exact HeadOK.congr ht hsh

theorem EnterHeadOK.fresh {a y z : Stepping} (hy : KeepsHeads a y) (hz : KeepsHeads a z) (id : String) :
    EnterHeadOK a (y.s.tasks.getD (taskIndex z.s.tasks id).1 default) := by
  rw [hz.index, ← hy.index]
  exact KeepsHeads.fresh_id hy id

theorem EnterHeadOK.fresh_ref {s : State} {E : List Effect} {t : Core.Time} (hN : (s.tasks.map (·.id)).Nodup)
    (id : String) : EnterHeadOK { s, effects := E, «at» := t } (s.tasks.getD (taskIndex s.tasks id).1 default) :=
  KeepsHeads.fresh_id (KeepsHeads.refl { s, effects := E, «at» := t } hN) id

/-! ### The functions that keep the tasks -/

theorem KeepsHeads.emit {a x : Stepping} {f : Effect} (h : KeepsHeads a x) : KeepsHeads a (emit x f).2 := by
  rw [emit_eq]; exact KeepsHeads.mk h rfl

theorem KeepsHeads.spend {a x : Stepping} {r : Report} (h : KeepsHeads a x) : KeepsHeads a (spend x r) :=
  KeepsHeads.mk h rfl

theorem KeepsHeads.owe {a x : Stepping} {k : EffectKind} {o : Owe} (h : KeepsHeads a x) : KeepsHeads a (owe x k o) := by
  rw [owe_eq]; exact KeepsHeads.mk h rfl

theorem KeepsHeads.mootOwed {a x : Stepping} {m : Owed → Bool} {by_ : Core.Withdrawal} (h : KeepsHeads a x) :
    KeepsHeads a (mootOwed x m by_) := by
  rw [mootOwed_eq]; exact KeepsHeads.mk h rfl

theorem KeepsHeads.closeOwed {a x : Stepping} {m : Owed → Bool} {outcome : Core.Outcome} (h : KeepsHeads a x) :
    KeepsHeads a (closeOwed x m outcome) := by
  rw [closeOwed_eq]; exact KeepsHeads.mk h rfl

theorem KeepsHeads.tellEnded {a x : Stepping} {n : Notice} (h : KeepsHeads a x) : KeepsHeads a (tellEnded x n) := by
  unfold Workflow.tellEnded
  split
  · exact KeepsHeads.emit h
  · exact h

theorem KeepsHeads.forgetRunningAgent {a x : Stepping} {task : String} (h : KeepsHeads a x) :
    KeepsHeads a (forgetRunningAgent x task) := by
  obtain ⟨ra, hra⟩ := forgetRunningAgent_eq x task
  rw [hra]
  exact KeepsHeads.mk h rfl

theorem KeepsHeads.rememberRunningAgent {a x : Stepping} {t : Task} {step : LineStep} {claim : String}
    (h : KeepsHeads a x) : KeepsHeads a (rememberRunningAgent x t step claim) := by
  obtain ⟨ra, hra⟩ := rememberRunningAgent_eq x t step claim
  rw [hra]
  exact KeepsHeads.mk h rfl

theorem KeepsHeads.rememberHeldRetroAgent {a x : Stepping} {task : String} (h : KeepsHeads a x) :
    KeepsHeads a (rememberHeldRetroAgent x task) := by
  obtain ⟨ra, hra⟩ := rememberHeldRetroAgent_eq x task
  rw [hra]
  exact KeepsHeads.mk h rfl

theorem KeepsHeads.removeAgentWait {a x : Stepping} {i : Nat} (h : KeepsHeads a x) :
    KeepsHeads a (removeAgentWait x i) :=
  KeepsHeads.mk h rfl

theorem KeepsHeads.mootAgentWait {a x : Stepping} {i : Nat} {by_ : Core.Withdrawal} (h : KeepsHeads a x) :
    KeepsHeads a (mootAgentWait x i by_) := by
  unfold Workflow.mootAgentWait
  exact KeepsHeads.removeAgentWait (KeepsHeads.emit h)

theorem KeepsHeads.setAgentWaitFailure {a x : Stepping} {episode : Core.EffectID} {failed : FailedInput}
    (h : KeepsHeads a x) : KeepsHeads a (setAgentWaitFailure x episode failed) := by
  rcases setAgentWaitFailure_spec x episode failed with he | ⟨j, w, -, -, he⟩
  · rw [he]; exact h
  · rw [he]; exact KeepsHeads.mk h rfl

theorem KeepsHeads.markAgentWait {a q : Stepping} {from_ : Nat} {id : String} {why : FailedInput}
    (h : KeepsHeads a q) : KeepsHeads a (markAgentWait q from_ id why) := by
  obtain ⟨ws, hws⟩ := markAgentWait_eq q from_ id why
  rw [hws]
  exact KeepsHeads.mk h rfl

theorem KeepsHeads.oweFailedFrom {a x : Stepping} {«from» : Nat} {id : String} {why : FailedInput}
    (h : KeepsHeads a x) : KeepsHeads a { x with effects := oweFailedFrom x.effects «from» id why } :=
  KeepsHeads.mk h rfl

/-! ### Through the copy's `do` blocks -/

def KeepsHeadsP (a : Stepping) (p : Bool × Stepping) : Prop := KeepsHeads a p.2

def KeepsHeadsStep (a : Stepping) : ForInStep Stepping → Prop
  | .yield y => KeepsHeads a y
  | .done y => KeepsHeads a y

def KeepsHeadsStepM (a : Stepping) {β : Type} : ForInStep (Stepping × β) → Prop
  | .yield z => KeepsHeads a z.1
  | .done z => KeepsHeads a z.1

def OptKeepsHeads (a : Stepping) (o : Option (Bool × Stepping)) : Prop := ∀ r, o = some r → KeepsHeadsP a r

def OptKeepsHeadsStep (a : Stepping) {β : Type} : ForInStep (Option (Bool × Stepping) × β) → Prop
  | .yield z => OptKeepsHeads a z.1
  | .done z => OptKeepsHeads a z.1

theorem kh_ite {a x y : Stepping} {c : Prop} [Decidable c] (hx : KeepsHeads a x) (hy : KeepsHeads a y) :
    KeepsHeads a (if c then x else y) := by
  split
  · exact hx
  · exact hy

theorem kh_bind {a : Stepping} {m : Id Stepping} {k : Stepping → Id Stepping} (hm : KeepsHeads a m)
    (hk : ∀ y, KeepsHeads a y → KeepsHeads a (k y)) : KeepsHeads a (m >>= k) := hk _ hm

theorem khP_bind {a : Stepping} {m : Id Stepping} {k : Stepping → Id (Bool × Stepping)} (hm : KeepsHeads a m)
    (hk : ∀ y, KeepsHeads a y → KeepsHeadsP a (k y)) : KeepsHeadsP a (m >>= k : Id (Bool × Stepping)) := hk _ hm

theorem kh_pure {a x : Stepping} (h : KeepsHeads a x) : KeepsHeads a (Pure.pure x : Id Stepping) := h

theorem kh_run {a : Stepping} {x : Id Stepping} (h : KeepsHeads a x) : KeepsHeads a (Id.run x) := h

theorem khP_run {a : Stepping} {x : Id (Bool × Stepping)} (h : KeepsHeadsP a x) : KeepsHeadsP a (Id.run x) := h

theorem khP_pure {a x : Stepping} {b : Bool} (h : KeepsHeads a x) :
    KeepsHeadsP a (Pure.pure (b, x) : Id (Bool × Stepping)) := h

theorem khP_mk {a x : Stepping} {b : Bool} (h : KeepsHeads a x) : KeepsHeadsP a (b, x) := h

theorem khP_ite {a : Stepping} {x y : Id (Bool × Stepping)} {c : Prop} [Decidable c] (hx : KeepsHeadsP a x)
    (hy : KeepsHeadsP a y) : KeepsHeadsP a (if c then x else y) := by
  split
  · exact hx
  · exact hy

theorem kh_forIn {α : Type} {a init : Stepping} {l : List α} {f : α → Stepping → Id (ForInStep Stepping)}
    (h0 : KeepsHeads a init) (hf : ∀ x ∈ l, ∀ y, KeepsHeads a y → KeepsHeadsStep a (f x y)) :
    KeepsHeads a (forIn l init f) := by
  induction l generalizing init with
  | nil => exact h0
  | cons x l ih =>
    rw [List.forIn_cons]
    have h1 := hf x List.mem_cons_self init h0
    generalize f x init = m at h1 ⊢
    cases m with
    | yield y => exact ih h1 fun b hb => hf b (List.mem_cons_of_mem _ hb)
    | done y => exact h1

theorem kh_forIn_range {a init : Stepping} {n : Nat} {f : Nat → Stepping → Id (ForInStep Stepping)}
    (h0 : KeepsHeads a init) (hf : ∀ x, ∀ y, KeepsHeads a y → KeepsHeadsStep a (f x y)) :
    KeepsHeads a (forIn [:n] init f) := by
  rw [Std.Legacy.Range.forIn_eq_forIn_range']
  exact kh_forIn h0 fun x _ y hy => hf x y hy

theorem kh_forIn_fst {α β : Type} {a : Stepping} {init : Stepping × β} {l : List α}
    {f : α → Stepping × β → Id (ForInStep (Stepping × β))} (h0 : KeepsHeads a init.1)
    (hf : ∀ x ∈ l, ∀ y : Stepping × β, KeepsHeads a y.1 → KeepsHeadsStepM a (f x y)) :
    KeepsHeads a (Id.run (forIn l init f)).1 := by
  induction l generalizing init with
  | nil => exact h0
  | cons x l ih =>
    rw [List.forIn_cons]
    have h1 := hf x List.mem_cons_self init h0
    generalize f x init = m at h1 ⊢
    cases m with
    | yield y => exact ih h1 fun b hb => hf b (List.mem_cons_of_mem _ hb)
    | done y => exact h1

theorem kh_bind_fst {β : Type} {a : Stepping} {m : Id (Stepping × β)} {k : Stepping × β → Id Stepping}
    (hm : KeepsHeads a (Id.run m).1) (hk : ∀ y : Stepping × β, KeepsHeads a y.1 → KeepsHeads a (k y)) :
    KeepsHeads a (m >>= k : Id Stepping) := hk _ hm

theorem khStepM_yield {β : Type} {a x : Stepping} {b : β} (h : KeepsHeads a x) :
    KeepsHeadsStepM a (Pure.pure (ForInStep.yield ⟨x, b⟩) : Id _) := h

theorem khStepM_done {β : Type} {a x : Stepping} {b : β} (h : KeepsHeads a x) :
    KeepsHeadsStepM a (Pure.pure (ForInStep.done ⟨x, b⟩) : Id _) := h

theorem khStepM_yield_var {β : Type} {a : Stepping} {y : Stepping × β} (h : KeepsHeads a y.1) :
    KeepsHeadsStepM a (Pure.pure (ForInStep.yield y) : Id _) := h

theorem khStepM_done_var {β : Type} {a : Stepping} {y : Stepping × β} (h : KeepsHeads a y.1) :
    KeepsHeadsStepM a (Pure.pure (ForInStep.done y) : Id _) := h

theorem khStep_bind {a : Stepping} {m : Id Stepping} {k : Stepping → Id (ForInStep Stepping)}
    (hm : KeepsHeads a m) (hk : ∀ y, KeepsHeads a y → KeepsHeadsStep a (k y)) :
    KeepsHeadsStep a (m >>= k : Id (ForInStep Stepping)) := hk _ hm

theorem khStep_yield {a y : Stepping} (h : KeepsHeads a y) :
    KeepsHeadsStep a (Pure.pure (ForInStep.yield y) : Id _) := h

theorem khStep_done {a y : Stepping} (h : KeepsHeads a y) :
    KeepsHeadsStep a (Pure.pure (ForInStep.done y) : Id _) := h

theorem khStep_ite {a : Stepping} {x y : Id (ForInStep Stepping)} {c : Prop} [Decidable c]
    (hx : KeepsHeadsStep a x) (hy : KeepsHeadsStep a y) : KeepsHeadsStep a (if c then x else y) := by
  split
  · exact hx
  · exact hy

theorem optKh_forIn {α β : Type} {a : Stepping} {init : Option (Bool × Stepping) × β} {l : List α}
    {f : α → Option (Bool × Stepping) × β → Id (ForInStep (Option (Bool × Stepping) × β))}
    (h0 : OptKeepsHeads a init.1)
    (hf : ∀ x ∈ l, ∀ y : Option (Bool × Stepping) × β, OptKeepsHeads a y.1 → OptKeepsHeadsStep a (f x y)) :
    OptKeepsHeads a (Id.run (forIn l init f)).1 := by
  induction l generalizing init with
  | nil => exact h0
  | cons x l ih =>
    rw [List.forIn_cons]
    have h1 := hf x List.mem_cons_self init h0
    generalize f x init = m at h1 ⊢
    cases m with
    | yield y => exact ih h1 fun b hb => hf b (List.mem_cons_of_mem _ hb)
    | done y => exact h1

theorem khP_bind_early {β : Type} {a : Stepping} {m : Id (Option (Bool × Stepping) × β)}
    {k : Option (Bool × Stepping) × β → Id (Bool × Stepping)} (hm : OptKeepsHeads a (Id.run m).1)
    (hk : ∀ y : Option (Bool × Stepping) × β, OptKeepsHeads a y.1 → KeepsHeadsP a (k y)) :
    KeepsHeadsP a (m >>= k : Id (Bool × Stepping)) := hk _ hm

theorem optKhStep_done {β : Type} {a x : Stepping} {b : Bool} {c : β} (h : KeepsHeads a x) :
    OptKeepsHeadsStep a (Pure.pure (ForInStep.done (some (b, x), c)) : Id _) := by
  intro r hr
  cases hr
  exact h

theorem optKhStep_yield_none {β : Type} {a : Stepping} {c : β} :
    OptKeepsHeadsStep a (Pure.pure (ForInStep.yield (none, c)) : Id _) := by
  intro r hr
  cases hr

theorem optKhStep_yield_same {β : Type} {a : Stepping} {o : Option (Bool × Stepping)} {c : β}
    (h : OptKeepsHeads a o) : OptKeepsHeadsStep a (Pure.pure (ForInStep.yield (o, c)) : Id _) := h

theorem optKh_some {a : Stepping} {o : Option (Bool × Stepping)} {r : Bool × Stepping} (h : OptKeepsHeads a o)
    (hr : o = some r) : KeepsHeadsP a (Pure.pure r : Id (Bool × Stepping)) := h r hr

theorem optKh_none {a : Stepping} : OptKeepsHeads a none := by
  intro r hr
  cases hr

set_option hygiene false in
open Lean Elab Tactic Meta in
/-- One step of `KeepsHeads` and its variants by the head of the term the goal names, as `kd_step` does for
`KeepsDone` (`DoneOnlyWalk.lean`): the lemma `KeepsHeads.f` for each function `f`, a record update by
`KeepsHeads.mk` or, where it writes a task, `KeepsHeads.put`, and a written task read fresh from a stepping of the
walk. -/
elab "kh_step" : tactic => withMainContext do
  let tgt := (← instantiateMVars (← getMainTarget)).consumeMData
  if tgt.isForall then
    evalTactic (← `(tactic| intros))
    return
  unless tgt.isApp do throwError "kh_step: no step for the goal {tgt}"
  let pred := tgt.getAppFn.constName?
  if pred == some ``_root_.ProgressLine.Workflow.HeadsWalk.HeadOK then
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
      evalTactic (← `(tactic| refine KeepsHeads.task ?_ _))
      return
    if hd == some ``Workflow.Task.mk then
      evalTactic (← `(tactic| refine HeadOK.congr (KeepsHeads.task ?_ _) rfl))
      return
    throwError "kh_step: no closer for {T}"
  if pred == some ``_root_.ProgressLine.Workflow.EnterHeadOK then
    let T := tgt.appArg!.consumeMData
    let hd := T.getAppFn.constName?
    if hd == some ``List.getD then
      evalTactic (← `(tactic| first
        | refine EnterHeadOK.fresh ?_ ?_ _
        | exact EnterHeadOK.fresh_ref (by assumption) _))
      return
    if hd == some ``Workflow.Task.mk then
      evalTactic (← `(tactic| first
        | (refine EnterHeadOK.congr (EnterHeadOK.fresh ?_ ?_ _) rfl)
        | (refine EnterHeadOK.congr (EnterHeadOK.fresh_ref (by assumption) _) rfl)))
      return
    throwError "kh_step: no closer for {T}"
  unless pred == some ``_root_.ProgressLine.Workflow.KeepsHeads || pred == some ``_root_.ProgressLine.Workflow.KeepsHeadsP ||
      pred == some ``_root_.ProgressLine.Workflow.KeepsHeadsStep || pred == some ``_root_.ProgressLine.Workflow.KeepsHeadsStepM ||
      pred == some ``_root_.ProgressLine.Workflow.OptKeepsHeads || pred == some ``_root_.ProgressLine.Workflow.OptKeepsHeadsStep do
    throwError "kh_step: no step for the goal {tgt}"
  let x := tgt.appArg!.consumeMData
  if x.isFVar then
    evalTactic (← `(tactic| assumption))
    return
  if pred == some ``_root_.ProgressLine.Workflow.KeepsHeads && tgt.appFn!.appArg!.consumeMData == x then
    evalTactic (← `(tactic| exact KeepsHeads.refl _ (by assumption)))
    return
  if x.isLet then
    evalTactic (← `(tactic| dsimp only))
    return
  if pred == some ``_root_.ProgressLine.Workflow.OptKeepsHeads then
    evalTactic (← `(tactic| first | exact optKh_none | apply optKh_forIn))
    return
  if pred == some ``_root_.ProgressLine.Workflow.KeepsHeadsStepM then
    let hd := x.getAppFn.constName?
    let y := if hd == some ``Pure.pure then x.appArg! else x
    match y.getAppFn.constName? with
    | some ``ForInStep.done =>
      evalTactic (← `(tactic| first | (apply khStepM_done_var; assumption) | apply khStepM_done))
    | some ``ForInStep.yield =>
      evalTactic (← `(tactic| first | (apply khStepM_yield_var; assumption) | apply khStepM_yield))
    | _ => evalTactic (← `(tactic| split))
    return
  if pred == some ``_root_.ProgressLine.Workflow.OptKeepsHeadsStep then
    let y := x.appArg!
    match y.getAppFn.constName? with
    | some ``ForInStep.done => evalTactic (← `(tactic| apply optKhStep_done))
    | some ``ForInStep.yield =>
      evalTactic (← `(tactic| first | exact optKhStep_yield_none | apply optKhStep_yield_same))
    | _ => evalTactic (← `(tactic| split))
    return
  let n := match x with
    | .proj ``Prod 1 _ => some ``Prod.snd
    | _ => x.getAppFn.constName?
  let env ← getEnv
  let t ← (match n with
    | some ``ite =>
      if pred == some ``_root_.ProgressLine.Workflow.KeepsHeads then `(tactic| first | split | apply kh_ite)
      else if pred == some ``_root_.ProgressLine.Workflow.KeepsHeadsP then `(tactic| first | split | apply khP_ite)
      else if pred == some ``_root_.ProgressLine.Workflow.KeepsHeadsStep then `(tactic| first | split | apply khStep_ite)
      else `(tactic| split)
    | some ``dite => `(tactic| split)
    | some c =>
      if isMatcherCore env c then `(tactic| split)
      else if c == ``Bind.bind then
        if pred == some ``_root_.ProgressLine.Workflow.KeepsHeadsP then `(tactic| first | apply khP_bind | apply khP_bind_early)
        else if pred == some ``_root_.ProgressLine.Workflow.KeepsHeadsStep then `(tactic| apply khStep_bind)
        else `(tactic| first | apply kh_bind | apply kh_bind_fst)
      else if c == ``ForIn.forIn then `(tactic| first | apply kh_forIn | apply kh_forIn_range)
      else if c == ``Prod.fst then
        if x.appArg!.isFVar then `(tactic| assumption)
        else if x.appArg!.isAppOf ``Prod.mk then `(tactic| dsimp only)
        else `(tactic| apply kh_forIn_fst)
      else if c == ``Id.run then
        if pred == some ``_root_.ProgressLine.Workflow.KeepsHeadsP then `(tactic| apply khP_run) else `(tactic| apply kh_run)
      else if c == ``Pure.pure then
        if pred == some ``_root_.ProgressLine.Workflow.KeepsHeadsStep then
          match x.appArg!.getAppFn.constName? with
          | some ``ForInStep.yield => `(tactic| apply khStep_yield)
          | _ => `(tactic| apply khStep_done)
        else if pred == some ``_root_.ProgressLine.Workflow.KeepsHeadsP then
          if x.appArg!.isFVar then `(tactic| (apply optKh_some <;> assumption)) else `(tactic| apply khP_pure)
        else `(tactic| apply kh_pure)
      else if c == ``Prod.mk then `(tactic| apply khP_mk)
      else if c == ``Prod.snd then do
        let inner := match x with
          | .proj _ _ e => e
          | _ => x.appArg!
        match inner.getAppFn.constName? with
        | some ``Workflow.emit => `(tactic| refine KeepsHeads.emit ?_)
        | some c' =>
          let lemma := mkIdent (Name.str `_root_.ProgressLine.Workflow.KeepsHeads c'.componentsRev.head!.toString)
          `(tactic| (show KeepsHeadsP _ _; apply $lemma))
        | none => throwError "kh_step: no step for {x}"
      else if c == ``Workflow.Stepping.mk then
        `(tactic| first
          | refine KeepsHeads.mk ?_ rfl
          | refine KeepsHeads.put ?_ rfl ?_
          | exact KeepsHeads.mk (KeepsHeads.refl _ (by assumption)) rfl
          | refine KeepsHeads.put (KeepsHeads.refl _ (by assumption)) rfl ?_)
      else do
        let lemma := mkIdent (Name.str `_root_.ProgressLine.Workflow.KeepsHeads c.componentsRev.head!.toString)
        `(tactic| apply $lemma)
    | none => throwError "kh_step: no step for {x}" : TacticM (TSyntax `tactic))
  evalTactic t

/-! ### The functions the settle runs, through their bodies -/

theorem KeepsHeads.mootAgentTask {a x : Stepping} {task : String} {by_ : Core.Withdrawal} (h : KeepsHeads a x) :
    KeepsHeads a (mootAgentTask x task by_) := by
  ok_unfold [Workflow.mootAgentTask]
  repeat' kh_step

theorem KeepsHeads.tellInputHead {a x : Stepping} {input source verdict head : String} (h : KeepsHeads a x) :
    KeepsHeads a (tellInputHead x input source verdict head) := by
  ok_unfold [Workflow.tellInputHead]
  repeat' kh_step

theorem KeepsHeads.queueAttestationRead {a x : Stepping} {s' : State} {t : Task} (h : KeepsHeads a x) :
    KeepsHeads a (queueAttestationRead x s' t) := by
  ok_unfold [Workflow.queueAttestationRead]
  repeat' kh_step

theorem KeepsHeads.waitAttestation {a x : Stepping} {ti : Nat} (h : KeepsHeads a x) :
    KeepsHeads a (waitAttestation x ti) := by
  ok_unfold [Workflow.waitAttestation]
  repeat' kh_step

theorem KeepsHeads.rejoinAttester {a x : Stepping} {ti : Nat} (h : KeepsHeads a x) :
    KeepsHeads a (rejoinAttester x ti) := by
  ok_unfold [Workflow.rejoinAttester]
  repeat' kh_step

theorem KeepsHeads.joinCarried {a x : Stepping} (h : KeepsHeads a x) : KeepsHeads a (joinCarried x) := by
  ok_unfold [Workflow.joinCarried]
  repeat' kh_step

theorem KeepsHeads.endOverRuns {a x : Stepping} {starting : Option StartPlace} (h : KeepsHeads a x) :
    KeepsHeads a (endOverRuns x starting) := by
  ok_unfold [Workflow.endOverRuns]
  repeat' kh_step

theorem KeepsHeads.holdRetro {a x : Stepping} {ti : Nat} {t : Task} {hold : RetroHold} {n : Notice}
    (h : KeepsHeads a x) (ht : HeadOK a.s ti t) : KeepsHeads a (holdRetro x ti t hold n) := by
  ok_unfold [Workflow.holdRetro]
  repeat' kh_step
  all_goals first
    | exact HeadOK.congr ht rfl
    | (split <;> exact HeadOK.congr ht rfl)

theorem KeepsHeads.awaitChildren {a x : Stepping} {ti : Nat} {t : Task} {mb : Bool} {c : Handoff} {n : Notice}
    (h : KeepsHeads a x) (ht : HeadOK a.s ti t) : KeepsHeads a (awaitChildren x ti t mb c n) := by
  ok_unfold [Workflow.awaitChildren]
  repeat' kh_step
  all_goals exact HeadOK.congr ht rfl

theorem KeepsHeads.holdsStart {a x : Stepping} {t : Task} {mb : Bool} {c : Handoff} {n : Notice}
    (h : KeepsHeads a x) (ht : EnterHeadOK a t) : KeepsHeadsP a (holdsStart x t mb c n) := by
  have hti : HeadOK a.s (taskIndex x.s.tasks t.id).1 t := by rw [h.index]; exact ht
  show KeepsHeadsP a _
  ok_unfold [Workflow.holdsStart]
  repeat' kh_step
  all_goals first
    | exact hti
    | exact HeadOK.congr hti rfl

theorem KeepsHeads.takeMerge {a x : Stepping} {t : Task} {step : LineStep} {claim : String} {n : Notice}
    (h : KeepsHeads a x) (ht : EnterHeadOK a t) : KeepsHeads a (takeMerge x t step claim n) := by
  have hti : HeadOK a.s (taskIndex x.s.tasks t.id).1 t := by rw [h.index]; exact ht
  ok_unfold [Workflow.takeMerge]
  repeat' kh_step
  all_goals exact HeadOK.congr hti rfl

theorem KeepsHeads.waitAgent {a x : Stepping} {t : Task} {step : LineStep} {start : Owe} {since : Core.Time}
    (h : KeepsHeads a x) (ht : EnterHeadOK a t) : KeepsHeads a (waitAgent x t step start since) := by
  ok_unfold [Workflow.waitAgent]
  repeat' kh_step
  all_goals (rw [(KeepsHeads.emit (KeepsHeads.mootAgentTask h)).index]; exact HeadOK.congr ht rfl)

theorem KeepsHeads.enterReady {a x : Stepping} {t : Task} {step : LineStep} {claim reason : String}
    {movedBack fromAgent : Bool} {carried : Handoff} {ended : Notice} {failed : FailedInput} (h : KeepsHeads a x)
    (ht : EnterHeadOK a t) :
    KeepsHeads a (enterReady x t step claim movedBack carried reason ended fromAgent failed) := by
  ok_unfold [Workflow.enterReady]
  dsimp only
  repeat' kh_step
  all_goals exact ht

theorem KeepsHeads.enter {a x : Stepping} {t : Task} {movedBack : Bool} {carried : Handoff} {reason : String}
    {ended : Notice} (h : KeepsHeads a x) (ht : EnterHeadOK a t) :
    KeepsHeads a (enter x t movedBack carried reason ended) := by
  ok_unfold [Workflow.enter]
  repeat' kh_step
  all_goals first
    | (guard_target =ₛ EnterHeadOK a t; exact ht)
    | exact KeepsHeads.fresh_id (KeepsHeads.holdsStart (KeepsHeads.forgetRunningAgent h) ht) t.id

/-- The settle's return of a task: written running at its last implementation step, then entered. -/
theorem KeepsHeads.returnMoved {a p : Stepping} {id : String} {why : FailedInput} (h : KeepsHeads a p) :
    KeepsHeads a (returnMoved p id why) := by
  unfold _root_.ProgressLine.Workflow.returnMoved
  dsimp only
  have hput : KeepsHeads a
      { p with s.tasks := putTask p.s.tasks (taskIndex p.s.tasks id).1 (returnedInput p.s id) } :=
    KeepsHeads.put h rfl (HeadOK.congr (h.task _) rfl)
  exact KeepsHeads.markAgentWait (KeepsHeads.oweFailedFrom
    (KeepsHeads.enter hput (EnterHeadOK.congr (KeepsHeads.fresh_id h id) rfl)))

/-- The settle's last pass returns or rejoins tasks: a return keeps the passed head. -/
theorem KeepsHeads.returnLacking {a x : Stepping} (h : KeepsHeads a x) : KeepsHeads a (returnLacking x) := by
  rw [returnLacking_eq]
  split
  · exact h
  · exact kh_forIn h fun t _ p hp => by
      show KeepsHeads a (lackingStep x.s t p)
      unfold lackingStep
      split
      · exact KeepsHeads.returnMoved hp
      · split
        · exact KeepsHeads.rejoinAttester hp
        · exact hp

theorem KeepsHeads.releaseHeldRetro {a x : Stepping} (h : KeepsHeads a x) : KeepsHeads a (releaseHeldRetro x) := by
  ok_unfold [Workflow.releaseHeldRetro]
  repeat' kh_step
  all_goals
    rename_i ti y hy hc _ _
    by_cases hti : ti < y.s.tasks.length
    · exact EnterHeadOK.congr (KeepsHeads.fresh_at hy hti) rfl
    · exfalso
      rw [getD_default_of_le (by omega)] at hc
      exact hc (by decide)

theorem kh_foldl {α : Type} {a init : Stepping} {l : List α} {f : Stepping → α → Stepping}
    (h0 : KeepsHeads a init) (hf : ∀ y t, KeepsHeads a y → KeepsHeads a (f y t)) :
    KeepsHeads a (l.foldl f init) := by
  induction l generalizing init with
  | nil => exact h0
  | cons t l ih => exact ih (hf _ _ h0)

/-- The rerun of the done attesters rejoins tasks, each keeping its passed head. -/
theorem KeepsHeads.rerunDone {a x : Stepping} (h : KeepsHeads a x) : KeepsHeads a (rerunDone x) := by
  unfold Workflow.rerunDone
  split
  · exact h
  · refine kh_foldl h fun y t hy => ?_
    unfold rerunStep
    split
    · exact KeepsHeads.rejoinAttester hy
    · exact hy

/-! ### The finish, the gate and a move from a wait for attestation -/

theorem KeepsHeads.finishPass {a x : Stepping} (h : KeepsHeads a x) : KeepsHeads a (finishPass x) := by
  obtain ⟨ht, -⟩ := SettleAttest.finishPass_tasks x
  refine ⟨h.1, by rw [ht, List.length_map]; exact h.2.1, fun i => ?_⟩
  rw [ht]
  by_cases hi : i < x.s.tasks.length
  · have e : (x.s.tasks.map (SettleAttest.finished x.s)).getD i default =
        SettleAttest.finished x.s (x.s.tasks.getD i default) := by
      simp [List.getD_eq_getElem?_getD, hi]
    rw [e]
    have hv := SettleAttest.view_eq (SettleAttest.view_finished x.s (x.s.tasks.getD i default))
    refine HeadOK.congr (h.task i) ?_
    simp only [hshape, hv.1, hv.2.2.2.1]
  · have e : (x.s.tasks.map (SettleAttest.finished x.s)).getD i default = x.s.tasks.getD i default := by
      simp only [List.getD_eq_getElem?_getD, List.getElem?_map]
      rw [List.getElem?_eq_none (l := x.s.tasks) (by omega)]
      rfl
    rw [e]
    exact h.task i

theorem KeepsHeads.finishRounds {a : Stepping} :
    ∀ {n : Nat} {x : Stepping}, KeepsHeads a x → KeepsHeads a (finishRounds n x)
  | 0, _, h => h
  | n + 1, x, h => by
    unfold Workflow.finishRounds
    have h1 := KeepsHeads.finishPass h
    dsimp only
    split
    · exact h1
    · exact KeepsHeads.finishRounds h1

theorem KeepsHeads.finishAttested {a x : Stepping} (h : KeepsHeads a x) : KeepsHeads a (finishAttested x) :=
  KeepsHeads.finishRounds h

/-- The merge's gate: the finish, then the read of its task where that task is not on main
(`SettleAttest.mergeAttested_reads`). -/
theorem KeepsHeads.mergeAttested {a x : Stepping} {ti : Nat} (h : KeepsHeads a x) :
    KeepsHeadsP a (mergeAttested x ti) := by
  show KeepsHeads a (Workflow.mergeAttested x ti).2
  rw [SettleAttest.mergeAttested_reads]
  dsimp only
  split
  · exact KeepsHeads.finishAttested h
  · exact KeepsHeads.queueAttestationRead (KeepsHeads.finishAttested h)

/-- The pass `passAttested` records of a task that waits for its attestation writes no passed head. -/
theorem passRecorded_hshape (st : Stepping) (ti : Nat) (hw : (st.s.tasks.getD ti default).wait = WaitAttestation) :
    hshape (SettleFrame.passRecorded st ti).1 = hshape (st.s.tasks.getD ti default) := by
  unfold SettleFrame.passRecorded
  dsimp only
  split
  · rename_i hc
    rw [List.getD_eq_getElem?_getD] at hw
    simp [hw] at hc
  · rfl

theorem KeepsHeads.passGate {a x : Stepping} {j : Nat} {ls : Bool} {t : Task} {ch : Bool} (h : KeepsHeads a x)
    (ht : HeadOK a.s j t) : KeepsHeads a (SettleFrame.passGate x j ls t ch).2 := by
  have hP : KeepsHeads a { x with s.tasks := putTask x.s.tasks j t } := KeepsHeads.put h rfl ht
  have hM : KeepsHeads a (Workflow.mergeAttested { x with s.tasks := putTask x.s.tasks j t } j).2 :=
    KeepsHeads.mergeAttested hP
  rw [SettleFrame.passGate_eq]
  generalize Workflow.mergeAttested { x with s.tasks := putTask x.s.tasks j t } j = R at hM ⊢
  split
  · split
    · exact KeepsHeads.waitAttestation hM
    · split
      · exact KeepsHeads.put hM rfl (HeadOK.congr (hM.task j) rfl)
      · exact hM
  · split
    · exact KeepsHeads.put h rfl (HeadOK.congr ht rfl)
    · exact h

/-- `passAttested` of a task that waits for its attestation. -/
theorem KeepsHeads.passAttested {a x : Stepping} {ti : Nat} (h : KeepsHeads a x)
    (hw : (x.s.tasks.getD ti default).wait = WaitAttestation) : KeepsHeadsP a (passAttested x ti) := by
  show KeepsHeads a (Workflow.passAttested x ti).2
  rw [SettleFrame.passAttested_eq, SettleFrame.recordThen_eq]
  exact KeepsHeads.passGate h (HeadOK.congr (h.task ti) (passRecorded_hshape x ti hw))

/-- A move on of a task that waits for its attestation, as the settle's pass moves every task it moves. -/
theorem KeepsHeads.moveOn {a x : Stepping} {ti : Nat} {c : Handoff} {n : Notice} {w : StepRecord}
    (h : KeepsHeads a x) (hw : (x.s.tasks.getD ti default).wait = WaitAttestation) :
    KeepsHeads a (moveOn x ti c n w) := by
  have hp : KeepsHeads a (Workflow.passAttested x ti).2 := KeepsHeads.passAttested h hw
  ok_unfold [Workflow.moveOn]
  repeat' kh_step
  all_goals first
    | exact hw
    | (rename_i hc
       by_cases hti : ti < (Workflow.passAttested x ti).2.s.tasks.length
       · exact EnterHeadOK.congr (KeepsHeads.fresh_at hp hti) rfl
       · exfalso
         rw [getD_default_of_le (by omega)] at hc
         exact hc (by decide))

/-- A review entered again (R13's stale-pass rerun, 9bee5662): its task written with its wait ended, then entered. -/
theorem KeepsHeads.reenterReview {a x : Stepping} {ti : Nat} (h : KeepsHeads a x) :
    KeepsHeads a (reenterReview x ti) := by
  by_cases hc : taskIndex x.s.tasks (x.s.tasks.getD ti default).id = (ti, true) ∧
      (stepAt (x.s.tasks.getD ti default) (x.s.tasks.getD ti default).«at»).1.phase = Reviewing
  · rw [SettleFrame.reenterReview_of_index x ti hc.1 hc.2]
    have hti : ti < x.s.tasks.length := by
      have := SettleFrame.taskIndex_bound (l := x.s.tasks) (id := (x.s.tasks.getD ti default).id) (by rw [hc.1])
      rwa [hc.1] at this
    have hput : KeepsHeads a
        { x with s.tasks := putTask x.s.tasks ti { x.s.tasks.getD ti default with wait := "" } } :=
      KeepsHeads.put h rfl (HeadOK.congr (h.task ti) rfl)
    exact KeepsHeads.enter hput (EnterHeadOK.congr (KeepsHeads.fresh_at h hti) rfl)
  · rw [SettleFrame.reenterReview_of_not x ti hc]
    exact h

/-! ### The settle's pass, task by task -/

open SettleFrame SettleAttest RerunDone SettleWaits in
/-- One step of the settle's pass keeps `Inv` and the passed heads: a task moves only from a wait for attestation. -/
theorem heads_body (st : Stepping) (hN : (st.s.tasks.map (·.id)).Nodup) (n : Nat)
    (hn : n < (finishAttested st).s.tasks.length) (a x : Stepping)
    (hx : Inv st (finishAttested st).s.tasks n x ∧ KeepsHeads a x) :
    ∃ y, settleBody (finishAttested st).s ((finishAttested st).s.tasks.getD n default) x = ForInStep.yield y ∧
      (Inv st (finishAttested st).s.tasks (n + 1) y ∧ KeepsHeads a y) := by
  have hW := whole_finishAttested st
  have hids : (finishAttested st).s.tasks.map (·.id) = st.s.tasks.map (·.id) := hW.1.2.2.1
  have hxl : n < x.s.tasks.length := by
    rw [length_of_ids hx.1.1.2.2.1, ← length_of_ids hids]; exact hn
  have hxN : (x.s.tasks.map (·.id)).Nodup := by rw [hx.1.1.2.2.1]; exact hN
  have hti : taskIndex x.s.tasks ((finishAttested st).s.tasks.getD n default).id = (n, true) := by
    rw [← getD_id (hx.1.1.2.2.1.trans hids.symm) n]
    exact taskIndex_nodup hxN hxl
  unfold settleBody
  dsimp only [Id.run, pure, bind]
  rw [hti]
  try dsimp only
  split
  · exact ⟨_, rfl, rejoin_step hx.1, KeepsHeads.rejoinAttester hx.2⟩
  split
  · exact ⟨_, rfl, hx.1.skip, hx.2⟩
  rename_i hB
  obtain ⟨hr, hw⟩ := guard_bools hB
  have hS := hW.2
  have hwx : (x.s.tasks.getD n default).wait = WaitAttestation := by
    rcases hx.1.2 n (Nat.le_refl n) with he | ⟨hp, -⟩
    · rw [he]; exact hw
    · rw [hr] at hp; exact absurd hp (by decide)
  repeat' split
  all_goals refine ⟨_, rfl, ?_⟩
  all_goals first
    | with_reducible exact ⟨hx.1.skip, hx.2⟩
    | with_reducible exact ⟨rejoin_step hx.1, KeepsHeads.rejoinAttester hx.2⟩
    | (rename_i hrv
       refine ⟨reenter_step hx.1 hS hxl hxN hr hw ?_, KeepsHeads.reenterReview hx.2⟩
       simp only [Bool.and_eq_true, Bool.not_eq_true', beq_iff_eq] at hrv
       exact hrv.1.1)
    | exact ⟨move_step hx.1 hS hxl hxN hr hw _ _ _ (endingOf_task _ _ _ _ _), KeepsHeads.moveOn hx.2 hwx⟩

open SettleFrame SettleAttest RerunDone SettleWaits in
theorem heads_settleAt (st : Stepping) (hN : (st.s.tasks.map (·.id)).Nodup) (a : Stepping)
    (h0 : KeepsHeads a (finishAttested st)) :
    ∀ n, n ≤ (finishAttested st).s.tasks.length →
      Inv st (finishAttested st).s.tasks n (settleAt st n) ∧ KeepsHeads a (settleAt st n)
  | 0, _ => by rw [SettleStill.settleAt_zero]; exact ⟨(joins_finish st).1, h0⟩
  | n + 1, hn => by
    obtain ⟨y, hy, hP⟩ := heads_body st hN n (by omega) a _ (heads_settleAt st hN a h0 n (by omega))
    rw [settleAt_succ st (by omega)]
    unfold settleStep
    rw [hy]
    exact hP

open SettleAttest in
/-- The settle's pass keeps every task's id and passed head. -/
theorem KeepsHeads.settlePass {a x : Stepping} (h : KeepsHeads a x) : KeepsHeads a (settlePass x) := by
  by_cases hg : x.s.attests = true ∧ x.s.lingers = false
  · have hN := h.nodup
    have hL := settle_loop x hN hg.1 hg.2
    rw [hL.2.2.2.2.1]
    exact (heads_settleAt x hN a (KeepsHeads.finishAttested h) _ (Nat.le_refl _)).2
  · rw [settlePass_eq]
    have : (!x.s.attests || x.s.lingers) = true := by
      cases ha : x.s.attests <;> cases hl : x.s.lingers <;> simp_all
    simp only [this, ↓reduceIte]
    exact h

/-- The settle of the attestations, its pass repeated, keeps every task's id and passed head. -/
theorem KeepsHeads.settleAttestations {a x : Stepping} (h : KeepsHeads a x) : KeepsHeads a (settleAttestations x) :=
  SettleRepeat.settle_inv2 (KeepsHeads a) (fun _ _ hx => KeepsHeads.rejoinAttester hx)
    (fun _ hx => KeepsHeads.settlePass hx) x h

/-- **No core event alone makes an input pass again.** The `Settle` event, whose settle reruns and rejoins attesters,
keeps every task's id and passed head, and the evidence: a passed head changes only where a task's own step records
its pass (`passAttested`, on a report or an event of its pull request), and the evidence only where a report or a round
writes it (`EvidenceSortedStep`). So a row a settle reads as current stays current through every later settle, and a
stale row stays stale, until an agent's report or an engine's write between. -/
theorem settle_keeps_heads (s : State) (t : Core.Time) (hN : (s.tasks.map (·.id)).Nodup) :
    (step s (NewSettle t)).1.tasks.map (·.passedHead) = s.tasks.map (·.passedHead) ∧
      (step s (NewSettle t)).1.tasks.map (·.id) = s.tasks.map (·.id) ∧
      (step s (NewSettle t)).1.evidence = s.evidence := by
  have hS : step s (NewSettle t) = settle s t := by
    unfold step
    have h1 : (EventSettle == EventReport) = false := by decide
    have h2 : (EventSettle == EventDelivered) = false := by decide
    have h3 : (EventSettle == EventPullRequest) = false := by decide
    have h4 : (EventSettle == EventAgentAvailable) = false := by decide
    have h5 : (EventSettle == EventAwaitAgent) = false := by decide
    have h6 : (EventSettle == EventSettle) = true := by decide
    simp only [NewSettle, h1, h2, h3, h4, h5, h6, Bool.false_eq_true, ↓reduceIte]
  rw [hS]
  unfold settle
  have hK := KeepsHeads.returnLacking (KeepsHeads.joinCarried (KeepsHeads.releaseHeldRetro (KeepsHeads.endOverRuns
    (starting := none) (KeepsHeads.settleAttestations (KeepsHeads.refl { s, effects := [], «at» := t } hN)))))
  have hD := KeepsDone.returnLacking (KeepsDone.joinCarried (KeepsDone.releaseHeldRetro (KeepsDone.endOverRuns
    (starting := none) (KeepsDone.settleAttestations (KeepsDone.refl { s, effects := [], «at» := t } hN)))))
  exact ⟨hK.heads, hK.ids, hD.2.2.1⟩

/-- info: 'ProgressLine.Workflow.settle_keeps_heads' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms settle_keeps_heads
/-- info: 'ProgressLine.Workflow.KeepsHeads.settleAttestations' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms KeepsHeads.settleAttestations

/-! ## Every core event alone -/

/-- What a step keeps where no agent reports and no engine write arrives: every task's id and passed head, and the
evidence. -/
def CoreOut (s : State) (out : State × List Effect) : Prop :=
  out.1.tasks.map (·.passedHead) = s.tasks.map (·.passedHead) ∧ out.1.tasks.map (·.id) = s.tasks.map (·.id) ∧
    out.1.evidence = s.evidence

theorem coreOut_same (s : State) (E : List Effect) : CoreOut s (s, E) := ⟨rfl, rfl, rfl⟩

theorem coreOut_of {s : State} {E : List Effect} {t : Core.Time} {X : Stepping}
    (hK : KeepsHeads { s, effects := E, «at» := t } X) (hD : KeepsDone { s, effects := E, «at» := t } X) :
    CoreOut s (X.s, X.effects) :=
  ⟨hK.heads, hK.ids, hD.2.2.1⟩

theorem coreOut_refuse {s : State} {E : List Effect} {t : Core.Time} {X : Stepping} {status : Int64} {code w : String}
    (hK : KeepsHeads { s, effects := E, «at» := t } X) (hD : KeepsDone { s, effects := E, «at» := t } X) :
    CoreOut s (refuse X status code w) := by
  unfold refuse
  rw [emit_eq]
  exact coreOut_of (KeepsHeads.mk hK rfl) (KeepsDone.mk hD rfl rfl rfl)

/-- An event that is no agent's report and no engine's write of a pull request: the core's own settles, a delivery,
an agent's availability and the waits on agents. -/
def CoreAlone (e : Event) : Prop := e.kind ≠ EventReport ∧ e.kind ≠ EventPullRequest

open DoneOnly in
theorem coreOut_agentAvailable (s : State) (at_ : Core.Time) (g : Int64) (point : Option WorkPoint)
    (hN : (s.tasks.map (·.id)).Nodup) : CoreOut s (agentAvailable s at_ g point) := by
  unfold agentAvailable
  split
  · exact coreOut_same s []
  · simp only [Id.run_bind, id_bind, id_pure, id_run]
    repeat' split
    all_goals first
      | exact coreOut_same s []
      | (refine coreOut_of (E := []) (t := at_) ?_ ?_
         · repeat' kh_step
         · repeat' kd_step)

theorem coreOut_awaitAgent (s : State) (t : Core.Time) (start : Owe) (hN : (s.tasks.map (·.id)).Nodup) :
    CoreOut s (awaitAgent s t start) := by
  have hE : ∀ ti, taskIndex s.tasks start.task = (ti, true) →
      EnterOK { s, effects := [], «at» := t } (s.tasks.getD ti default) := fun ti hti => by
    have h := EnterOK.fresh_ref (E := []) (t := t) hN start.task
    rwa [hti] at h
  have hH : ∀ ti, taskIndex s.tasks start.task = (ti, true) →
      EnterHeadOK { s, effects := [], «at» := t } (s.tasks.getD ti default) := fun ti hti => by
    have h := EnterHeadOK.fresh_ref (E := []) (t := t) hN start.task
    rwa [hti] at h
  have hKH : ∀ ti, KeepsHeads { s, effects := [], «at» := t }
      { s := AwaitAgentRepeat.endWait s ti, effects := [], «at» := t } := fun ti =>
    KeepsHeads.put (i := ti) (T := { s.tasks.getD ti default with wait := "" }) (KeepsHeads.refl _ hN) rfl
      (HeadOK.congr ((KeepsHeads.refl { s, effects := [], «at» := t } hN).task ti) rfl)
  have hKD : ∀ ti, KeepsDone { s, effects := [], «at» := t }
      { s := AwaitAgentRepeat.endWait s ti, effects := [], «at» := t } := fun ti =>
    KeepsDone.put (i := ti) (T := { s.tasks.getD ti default with wait := "" }) (KeepsDone.refl _ hN) rfl rfl rfl
      (DoneOnly.TaskOK.congr ((KeepsDone.refl { s, effects := [], «at» := t } hN).task ti) rfl rfl)
  rcases AwaitAgentRepeat.awaitAgent_cases s t start with h | ⟨ti, -, -, -, -, h⟩ | ⟨ti, stp, hT, -, -, h⟩ |
      ⟨ti, stp, since, hT, -, h⟩ <;> rw [h]
  · exact coreOut_same s []
  · exact coreOut_of (hKH ti) (hKD ti)
  · exact coreOut_of (KeepsHeads.enterReady (hKH ti) (EnterHeadOK.congr (hH ti hT.1) rfl))
      (KeepsDone.enterReady (hKD ti) (EnterOK.congr (hE ti hT.1) rfl rfl))
  · exact coreOut_of (KeepsHeads.waitAgent
      (KeepsHeads.forgetRunningAgent (KeepsHeads.mootOwed (KeepsHeads.refl _ hN))) (hH ti hT.1))
      (KeepsDone.waitAgent (KeepsDone.forgetRunningAgent (KeepsDone.mootOwed (KeepsDone.refl _ hN))) (hE ti hT.1))

/-- **No core event alone makes an input pass again.** A step on an event that is no agent's report and no engine's
write of a pull request (`CoreAlone`) keeps every task's id and passed head, and the evidence: a passed head changes
only where a task's own step records its pass (`passAttested`, on a report or on an event of a pull request), and the
evidence only where a report or a round writes it (`EvidenceSortedStep`). -/
theorem core_event_keeps (s : State) (e : Event) (hN : (s.tasks.map (·.id)).Nodup) (he : CoreAlone e) :
    CoreOut s (step s e) := by
  obtain ⟨hR, hP⟩ := he
  unfold step
  have h1 : (e.kind == EventReport) = false := beq_eq_false_iff_ne.mpr hR
  have h3 : (e.kind == EventPullRequest) = false := beq_eq_false_iff_ne.mpr hP
  simp only [h1, h3, Bool.false_eq_true, ↓reduceIte]
  by_cases h2 : (e.kind == EventDelivered) = true
  · simp only [h2, ↓reduceIte]
    exact coreOut_of (E := []) (t := 0) (KeepsHeads.closeOwed (KeepsHeads.refl _ hN))
      (KeepsDone.closeOwed (KeepsDone.refl _ hN))
  by_cases h4 : (e.kind == EventAgentAvailable) = true
  · simp only [h2, h4, Bool.false_eq_true, ↓reduceIte]
    exact coreOut_agentAvailable _ _ _ _ hN
  by_cases h7 : (e.kind == EventAwaitAgent) = true
  · simp only [h2, h4, h7, Bool.false_eq_true, ↓reduceIte]
    exact coreOut_awaitAgent _ _ _ hN
  by_cases h8 : (e.kind == EventSettle) = true
  · simp only [h2, h4, h7, h8, Bool.false_eq_true, ↓reduceIte]
    unfold settle
    exact coreOut_of (E := []) (KeepsHeads.returnLacking (KeepsHeads.joinCarried (KeepsHeads.releaseHeldRetro
      (KeepsHeads.endOverRuns (KeepsHeads.settleAttestations (KeepsHeads.refl _ hN))))))
      (KeepsDone.returnLacking (KeepsDone.joinCarried (KeepsDone.releaseHeldRetro (KeepsDone.endOverRuns
        (KeepsDone.settleAttestations (KeepsDone.refl _ hN))))))
  by_cases h9 : (e.kind == EventSettleStart) = true
  · simp only [h2, h4, h7, h8, h9, Bool.false_eq_true, ↓reduceIte]
    unfold settleStart
    exact coreOut_of (E := []) (KeepsHeads.endOverRuns (KeepsHeads.refl _ hN))
      (KeepsDone.endOverRuns (KeepsDone.refl _ hN))
  by_cases h6 : (e.kind == EventWorkPoint && e.point.kind == "start") = true
  · simp only [h2, h4, h7, h8, h9, h6, Bool.false_eq_true, ↓reduceIte]
    exact coreOut_agentAvailable _ _ _ _ hN
  · simp only [h2, h4, h7, h8, h9, h6, Bool.false_eq_true, ↓reduceIte]
    exact coreOut_same s []

/-- The steps of a run of core events alone, one after another. -/
def stepAll (s : State) (es : List Event) : State := es.foldl (fun x e => (step x e).1) s

theorem CoreOut.trans {a b c : State} {E F : List Effect} (h1 : CoreOut a (b, E)) (h2 : CoreOut b (c, F)) :
    CoreOut a (c, F) :=
  ⟨h2.1.trans h1.1, h2.2.1.trans h1.2.1, h2.2.2.trans h1.2.2⟩

/-- A run of core events alone keeps every task's id and passed head, and the evidence. -/
theorem core_events_keep (s : State) (es : List Event) (hN : (s.tasks.map (·.id)).Nodup)
    (hes : ∀ e ∈ es, CoreAlone e) : CoreOut s (stepAll s es, []) := by
  induction es generalizing s with
  | nil => exact coreOut_same s []
  | cons e es ih =>
    have h1 := core_event_keeps s e hN (hes e List.mem_cons_self)
    have hN' : ((step s e).1.tasks.map (·.id)).Nodup := by rw [h1.2.1]; exact hN
    have h2 := ih (step s e).1 hN' fun e' he' => hes e' (List.mem_cons_of_mem _ he')
    exact CoreOut.trans (E := (step s e).2) ⟨h1.1, h1.2.1, h1.2.2⟩ h2

/-- A task's passed head read by id, where the ids and the passed heads are the same. -/
theorem taskOf_passedHead_eq {l l' : List Task} (hi : l'.map (·.id) = l.map (·.id))
    (hp : l'.map (·.passedHead) = l.map (·.passedHead)) (id : String) :
    (taskOf l' id).1.passedHead = (taskOf l id).1.passedHead := by
  unfold taskOf
  rw [SettleAttest.taskIndex_ids hi id]
  generalize taskIndex l id = p
  obtain ⟨i, ok⟩ := p
  cases ok
  · simp only [Bool.false_eq_true, ↓reduceIte]
  · simp only [↓reduceIte]
    have hlen : l'.length = l.length := by simpa using congrArg List.length hi
    by_cases hb : i < l.length
    · have := congrArg (fun m => m[i]?) hp
      simp only [List.getElem?_map, List.getElem?_eq_getElem hb, List.getElem?_eq_getElem (hlen ▸ hb),
        Option.map_some, Option.some.injEq] at this
      rw [List.getD_eq_getElem?_getD, List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hb,
        List.getElem?_eq_getElem (hlen ▸ hb)]
      exact this
    · rw [getD_default_of_le (by omega), getD_default_of_le (by omega)]

/-- A stale read is the same read where the ids, the passed heads and the evidence are. -/
theorem ownEvidenceStaleAt_congr {a b : State} (hi : b.tasks.map (·.id) = a.tasks.map (·.id))
    (hp : b.tasks.map (·.passedHead) = a.tasks.map (·.passedHead)) (he : b.evidence = a.evidence) (t : Task)
    (p : Int64) (id : String) : ownEvidenceStaleAt b t p id = ownEvidenceStaleAt a t p id := by
  unfold ownEvidenceStaleAt
  rw [he, taskOf_passedHead_eq hi hp id]

/-- info: 'ProgressLine.Workflow.core_event_keeps' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms core_event_keeps
/-- info: 'ProgressLine.Workflow.core_events_keep' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms core_events_keep

/-! ## A move of the reported task: every other task keeps its passed head -/

/-- `b` keeps `a`'s task count and ids, and the passed head of every task but the one at `xi`. -/
def KeepsHeadsBut (xi : Nat) (a b : Stepping) : Prop :=
  (a.s.tasks.map (·.id)).Nodup ∧ b.s.tasks.length = a.s.tasks.length ∧
    ∀ i, (b.s.tasks.getD i default).id = (a.s.tasks.getD i default).id ∧
      (i ≠ xi → (b.s.tasks.getD i default).passedHead = (a.s.tasks.getD i default).passedHead)

theorem KeepsHeadsBut.of {xi : Nat} {a b : Stepping} (h : KeepsHeads a b) : KeepsHeadsBut xi a b :=
  ⟨h.1, h.2.1, fun i => ⟨congrArg Prod.fst (h.task i), fun _ => h.head i⟩⟩

theorem KeepsHeadsBut.trans {xi : Nat} {a b c : Stepping} (h1 : KeepsHeadsBut xi a b) (h2 : KeepsHeadsBut xi b c) :
    KeepsHeadsBut xi a c :=
  ⟨h1.1, h2.2.1.trans h1.2.1, fun i => ⟨(h2.2.2 i).1.trans (h1.2.2 i).1,
    fun hi => ((h2.2.2 i).2 hi).trans ((h1.2.2 i).2 hi)⟩⟩

theorem KeepsHeadsBut.ids {xi : Nat} {a b : Stepping} (h : KeepsHeadsBut xi a b) :
    b.s.tasks.map (·.id) = a.s.tasks.map (·.id) := by
  refine List.ext_getElem (by simp [h.2.1]) fun i h1 h2 => ?_
  have := (h.2.2 i).1
  simp only [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem (by simpa using h1),
    List.getElem?_eq_getElem (by simpa using h2), Option.getD_some] at this
  simpa using this

theorem KeepsHeadsBut.nodup {xi : Nat} {a b : Stepping} (h : KeepsHeadsBut xi a b) :
    (b.s.tasks.map (·.id)).Nodup := by
  rw [h.ids]; exact h.1

theorem KeepsHeadsBut.keeps {xi : Nat} {a b c : Stepping} (h1 : KeepsHeadsBut xi a b) (h2 : KeepsHeads b c) :
    KeepsHeadsBut xi a c :=
  h1.trans (KeepsHeadsBut.of h2)

/-- A write of the task at `xi` with its id. -/
theorem KeepsHeadsBut.put {xi : Nat} {x : Stepping} {S : State} {E : List Effect} {t : Core.Time} {T : Task}
    (hN : (x.s.tasks.map (·.id)).Nodup) (ht : S.tasks = putTask x.s.tasks xi T)
    (hT : T.id = (x.s.tasks.getD xi default).id) : KeepsHeadsBut xi x { s := S, effects := E, «at» := t } := by
  refine ⟨hN, by rw [ht, putTask, List.length_set], fun j => ?_⟩
  rw [ht, putTask]
  by_cases hij : xi = j
  · subst hij
    by_cases hi : xi < x.s.tasks.length
    · rw [List.getD_eq_getElem?_getD, List.getElem?_set_self hi, Option.getD_some]
      exact ⟨hT, fun h => absurd rfl h⟩
    · rw [List.set_eq_of_length_le (by omega)]
      exact ⟨rfl, fun _ => rfl⟩
  · rw [List.getD_eq_getElem?_getD, List.getElem?_set_ne hij, ← List.getD_eq_getElem?_getD]
    exact ⟨rfl, fun _ => rfl⟩

/-- `passAttested` of the task at `xi` writes the passed head of no other task. -/
theorem KeepsHeadsBut.passAttested (x : Stepping) (xi : Nat) (hN : (x.s.tasks.map (·.id)).Nodup) :
    KeepsHeadsBut xi x (passAttested x xi).2 := by
  rw [SettleFrame.passAttested_eq, SettleFrame.recordThen_eq, SettleFrame.passGate_eq]
  have hid : (SettleFrame.passRecorded x xi).1.id = (x.s.tasks.getD xi default).id :=
    SettleFrame.passRecorded_id x xi
  generalize SettleFrame.passRecorded x xi = R at hid ⊢
  have hP : KeepsHeadsBut xi x { x with s.tasks := putTask x.s.tasks xi R.1 } := KeepsHeadsBut.put hN rfl hid
  have hM : KeepsHeads { x with s.tasks := putTask x.s.tasks xi R.1 }
      (Workflow.mergeAttested { x with s.tasks := putTask x.s.tasks xi R.1 } xi).2 :=
    KeepsHeads.mergeAttested (KeepsHeads.refl _ hP.nodup)
  generalize Workflow.mergeAttested { x with s.tasks := putTask x.s.tasks xi R.1 } xi = M at hM ⊢
  have hMN := hM.nodup
  split
  · split
    · exact hP.keeps (hM.trans (KeepsHeads.waitAttestation (KeepsHeads.refl _ hMN)))
    · split
      · exact hP.keeps (hM.trans (KeepsHeads.put (KeepsHeads.refl _ hMN) rfl
          (HeadOK.congr ((KeepsHeads.refl _ hMN).task xi) rfl)))
      · exact hP.keeps hM
  · split
    · exact KeepsHeadsBut.put hN rfl hid
    · exact KeepsHeadsBut.of (KeepsHeads.refl x hN)

/-- A move on of the task at `xi` writes the passed head of no other task. -/
theorem KeepsHeadsBut.moveOn (x : Stepping) (xi : Nat) (c : Handoff) (n : Notice) (w : StepRecord)
    (hN : (x.s.tasks.map (·.id)).Nodup) : KeepsHeadsBut xi x (moveOn x xi c n w) := by
  have hp := KeepsHeadsBut.passAttested x xi hN
  have hK : KeepsHeads (Workflow.passAttested x xi).2 (Workflow.passAttested x xi).2 := KeepsHeads.refl _ hp.nodup
  have hpN := hp.nodup
  refine hp.keeps ?_
  ok_unfold [Workflow.moveOn]
  generalize Workflow.passAttested x xi = P at hK hpN ⊢
  repeat' (first | exact hK | kh_step)
  all_goals first
    | exact hK
    | (rename_i hc
       by_cases hti : xi < P.2.s.tasks.length
       · exact EnterHeadOK.congr (KeepsHeads.fresh_at hK hti) rfl
       · exfalso
         rw [getD_default_of_le (by omega)] at hc
         exact hc (by decide))

/-- info: 'ProgressLine.Workflow.KeepsHeadsBut.moveOn' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms KeepsHeadsBut.moveOn

end Workflow

end ProgressLine
