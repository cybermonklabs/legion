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
    (hst : T'.state = T.state) : TaskPN a i T' := by sorry

theorem TaskPN.notPassed {a : State} {i : Nat} {T T' : Task} (hT : TaskPN a i T) (hsh : shape T' = shape T)
    (hst : T'.state ≠ TaskPassed) : TaskPN a i T' := by sorry

/-- The state a move past a task's line leaves (`doneState`): passed only where the task does not merge. -/
theorem TaskPN.doneState {a : State} {i : Nat} {T : Task} (y : State) (hT : TaskPN a i T) :
    TaskPN a i { T with state := Workflow.doneState y T } := by sorry

/-- A task of `T`'s shape whose state is `doneState` of `T`, whatever else it writes (the engine's move past the line
ends the wait too). -/
theorem TaskPN.doneStateOf {a : State} {i : Nat} {T T' : Task} {y : State} (hT : TaskPN a i T)
    (hsh : shape T' = shape T) (hst : T'.state = Workflow.doneState y T) : TaskPN a i T' := by sorry

/-- A rejoined task (`SettleAttest.Rejoined`) runs: it is not passed. -/
theorem TaskPN.rejoined {a : State} {i : Nat} {T : Task} (hT : TaskPN a i T) :
    TaskPN a i (SettleAttest.Rejoined T) := by sorry

end PassedNoMerge

open PassedNoMerge

/-- `b` keeps `a`'s task count and shapes, and holds a task passed only as `TaskPN` says. -/
def KeepsPN (a b : Stepping) : Prop :=
  (a.s.tasks.map (·.id)).Nodup ∧ b.s.tasks.length = a.s.tasks.length ∧ ∀ i, TaskPN a.s i (b.s.tasks.getD i default)

/-- A task the stepping from `a` enters: `a`'s task of its id in shape, and passed only as `TaskPN` says. -/
abbrev EnterPN (a : Stepping) (t : Task) : Prop := TaskPN a.s (taskIndex a.s.tasks t.id).1 t

theorem KeepsPN.refl (a : Stepping) (hN : (a.s.tasks.map (·.id)).Nodup) : KeepsPN a a := by sorry

theorem KeepsPN.task {a b : Stepping} (h : KeepsPN a b) (i : Nat) : TaskPN a.s i (b.s.tasks.getD i default) := by sorry

theorem KeepsPN.shapes {a b : Stepping} (h : KeepsPN a b) : b.s.tasks.map shape = a.s.tasks.map shape := by sorry

theorem KeepsPN.ids {a b : Stepping} (h : KeepsPN a b) : b.s.tasks.map (·.id) = a.s.tasks.map (·.id) := by sorry

theorem KeepsPN.index {a b : Stepping} (h : KeepsPN a b) (id : String) :
    taskIndex b.s.tasks id = taskIndex a.s.tasks id := by sorry

theorem KeepsPN.nodup {a b : Stepping} (h : KeepsPN a b) : (b.s.tasks.map (·.id)).Nodup := by sorry

/-- A record update that keeps the tasks. -/
theorem KeepsPN.mk {a x : Stepping} {S : State} {E : List Effect} {t : Core.Time} (h : KeepsPN a x)
    (ht : S.tasks = x.s.tasks) : KeepsPN a { s := S, effects := E, «at» := t } := by sorry

/-- A record update that writes one task `TaskPN` holds of. -/
theorem KeepsPN.put {a x : Stepping} {S : State} {E : List Effect} {t : Core.Time} {i : Nat} {T : Task}
    (h : KeepsPN a x) (ht : S.tasks = putTask x.s.tasks i T) (hT : TaskPN a.s i T) :
    KeepsPN a { s := S, effects := E, «at» := t } := by sorry

/-- A task freshly read by its id from a stepping from `a` is entered as `EnterPN` reads it. -/
theorem KeepsPN.fresh_id {a x : Stepping} (h : KeepsPN a x) (id : String) :
    EnterPN a (x.s.tasks.getD (taskIndex x.s.tasks id).1 default) := by sorry

/-- A task freshly read at an index of a stepping from `a` is entered as `EnterPN` reads it. -/
theorem KeepsPN.fresh_at {a x : Stepping} (h : KeepsPN a x) {ti : Nat} (hti : ti < x.s.tasks.length) :
    EnterPN a (x.s.tasks.getD ti default) := by sorry

theorem EnterPN.congr {a : Stepping} {t t' : Task} (ht : EnterPN a t) (hsh : shape t' = shape t)
    (hst : t'.state = t.state) : EnterPN a t' := by sorry

theorem EnterPN.notPassed {a : Stepping} {t t' : Task} (ht : EnterPN a t) (hsh : shape t' = shape t)
    (hst : t'.state ≠ TaskPassed) : EnterPN a t' := by sorry

/-- A task read from one stepping from `a` at the index another finds for an id is entered as `EnterPN` reads it. -/
theorem EnterPN.fresh {a y z : Stepping} (hy : KeepsPN a y) (hz : KeepsPN a z) (id : String) :
    EnterPN a (y.s.tasks.getD (taskIndex z.s.tasks id).1 default) := by sorry

/-- A task read from the reference at the index of an id is entered as `EnterPN` reads it. -/
theorem EnterPN.fresh_ref {s : State} {E : List Effect} {t : Core.Time} (hN : (s.tasks.map (·.id)).Nodup)
    (id : String) : EnterPN { s, effects := E, «at» := t } (s.tasks.getD (taskIndex s.tasks id).1 default) := by sorry

/-! ### The functions that keep the tasks -/

theorem KeepsPN.emit {a x : Stepping} {f : Effect} (h : KeepsPN a x) : KeepsPN a (emit x f).2 := by sorry

theorem KeepsPN.spend {a x : Stepping} {r : Report} (h : KeepsPN a x) : KeepsPN a (spend x r) := by sorry

theorem KeepsPN.owe {a x : Stepping} {k : EffectKind} {o : Owe} (h : KeepsPN a x) : KeepsPN a (owe x k o) := by sorry

theorem KeepsPN.mootOwed {a x : Stepping} {m : Owed → Bool} {by_ : Core.Withdrawal} (h : KeepsPN a x) :
    KeepsPN a (mootOwed x m by_) := by sorry

theorem KeepsPN.closeOwed {a x : Stepping} {m : Owed → Bool} {outcome : Core.Outcome} (h : KeepsPN a x) :
    KeepsPN a (closeOwed x m outcome) := by sorry

theorem KeepsPN.tellEnded {a x : Stepping} {n : Notice} (h : KeepsPN a x) : KeepsPN a (tellEnded x n) := by sorry

theorem KeepsPN.forgetRunningAgent {a x : Stepping} {task : String} (h : KeepsPN a x) :
    KeepsPN a (forgetRunningAgent x task) := by sorry

theorem KeepsPN.rememberRunningAgent {a x : Stepping} {t : Task} {step : LineStep} {claim : String}
    (h : KeepsPN a x) : KeepsPN a (rememberRunningAgent x t step claim) := by sorry

theorem KeepsPN.rememberHeldRetroAgent {a x : Stepping} {task : String} (h : KeepsPN a x) :
    KeepsPN a (rememberHeldRetroAgent x task) := by sorry

theorem KeepsPN.removeAgentWait {a x : Stepping} {i : Nat} (h : KeepsPN a x) :
    KeepsPN a (removeAgentWait x i) := by sorry

theorem KeepsPN.mootAgentWait {a x : Stepping} {i : Nat} {by_ : Core.Withdrawal} (h : KeepsPN a x) :
    KeepsPN a (mootAgentWait x i by_) := by sorry

theorem KeepsPN.setAgentWaitFailure {a x : Stepping} {episode : Core.EffectID} {failed : FailedInput}
    (h : KeepsPN a x) : KeepsPN a (setAgentWaitFailure x episode failed) := by sorry

theorem KeepsPN.markAgentWait {a q : Stepping} {from_ : Nat} {id : String} {why : FailedInput}
    (h : KeepsPN a q) : KeepsPN a (markAgentWait q from_ id why) := by sorry

theorem KeepsPN.oweFailedFrom {a x : Stepping} {«from» : Nat} {id : String} {why : FailedInput}
    (h : KeepsPN a x) : KeepsPN a { x with effects := oweFailedFrom x.effects «from» id why } := by sorry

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
    KeepsPN a (if c then x else y) := by sorry

theorem kp_bind {a : Stepping} {m : Id Stepping} {k : Stepping → Id Stepping} (hm : KeepsPN a m)
    (hk : ∀ y, KeepsPN a y → KeepsPN a (k y)) : KeepsPN a (m >>= k) := by sorry

theorem kpP_bind {a : Stepping} {m : Id Stepping} {k : Stepping → Id (Bool × Stepping)} (hm : KeepsPN a m)
    (hk : ∀ y, KeepsPN a y → KeepsPNP a (k y)) : KeepsPNP a (m >>= k : Id (Bool × Stepping)) := by sorry

theorem kp_pure {a x : Stepping} (h : KeepsPN a x) : KeepsPN a (Pure.pure x : Id Stepping) := by sorry

theorem kp_run {a : Stepping} {x : Id Stepping} (h : KeepsPN a x) : KeepsPN a (Id.run x) := by sorry

theorem kpP_run {a : Stepping} {x : Id (Bool × Stepping)} (h : KeepsPNP a x) : KeepsPNP a (Id.run x) := by sorry

theorem kpP_pure {a x : Stepping} {b : Bool} (h : KeepsPN a x) :
    KeepsPNP a (Pure.pure (b, x) : Id (Bool × Stepping)) := by sorry

theorem kpP_mk {a x : Stepping} {b : Bool} (h : KeepsPN a x) : KeepsPNP a (b, x) := by sorry

theorem kpP_ite {a : Stepping} {x y : Id (Bool × Stepping)} {c : Prop} [Decidable c] (hx : KeepsPNP a x)
    (hy : KeepsPNP a y) : KeepsPNP a (if c then x else y) := by sorry

theorem kp_forIn {α : Type} {a init : Stepping} {l : List α} {f : α → Stepping → Id (ForInStep Stepping)}
    (h0 : KeepsPN a init) (hf : ∀ x ∈ l, ∀ y, KeepsPN a y → KeepsPNStep a (f x y)) :
    KeepsPN a (forIn l init f) := by sorry

theorem kp_forIn_range {a init : Stepping} {n : Nat} {f : Nat → Stepping → Id (ForInStep Stepping)}
    (h0 : KeepsPN a init) (hf : ∀ x, ∀ y, KeepsPN a y → KeepsPNStep a (f x y)) :
    KeepsPN a (forIn [:n] init f) := by sorry

theorem kp_forIn_fst {α β : Type} {a : Stepping} {init : Stepping × β} {l : List α}
    {f : α → Stepping × β → Id (ForInStep (Stepping × β))} (h0 : KeepsPN a init.1)
    (hf : ∀ x ∈ l, ∀ y : Stepping × β, KeepsPN a y.1 → KeepsPNStepM a (f x y)) :
    KeepsPN a (Id.run (forIn l init f)).1 := by sorry

theorem kp_bind_fst {β : Type} {a : Stepping} {m : Id (Stepping × β)} {k : Stepping × β → Id Stepping}
    (hm : KeepsPN a (Id.run m).1) (hk : ∀ y : Stepping × β, KeepsPN a y.1 → KeepsPN a (k y)) :
    KeepsPN a (m >>= k : Id Stepping) := by sorry

theorem kpStepM_yield {β : Type} {a x : Stepping} {b : β} (h : KeepsPN a x) :
    KeepsPNStepM a (Pure.pure (ForInStep.yield ⟨x, b⟩) : Id _) := by sorry

theorem kpStepM_done {β : Type} {a x : Stepping} {b : β} (h : KeepsPN a x) :
    KeepsPNStepM a (Pure.pure (ForInStep.done ⟨x, b⟩) : Id _) := by sorry

theorem kpStepM_yield_var {β : Type} {a : Stepping} {y : Stepping × β} (h : KeepsPN a y.1) :
    KeepsPNStepM a (Pure.pure (ForInStep.yield y) : Id _) := by sorry

theorem kpStepM_done_var {β : Type} {a : Stepping} {y : Stepping × β} (h : KeepsPN a y.1) :
    KeepsPNStepM a (Pure.pure (ForInStep.done y) : Id _) := by sorry

theorem kpStep_bind {a : Stepping} {m : Id Stepping} {k : Stepping → Id (ForInStep Stepping)}
    (hm : KeepsPN a m) (hk : ∀ y, KeepsPN a y → KeepsPNStep a (k y)) :
    KeepsPNStep a (m >>= k : Id (ForInStep Stepping)) := by sorry

theorem kpStep_yield {a y : Stepping} (h : KeepsPN a y) :
    KeepsPNStep a (Pure.pure (ForInStep.yield y) : Id _) := by sorry

theorem kpStep_done {a y : Stepping} (h : KeepsPN a y) : KeepsPNStep a (Pure.pure (ForInStep.done y) : Id _) := by sorry

theorem kpStep_ite {a : Stepping} {x y : Id (ForInStep Stepping)} {c : Prop} [Decidable c] (hx : KeepsPNStep a x)
    (hy : KeepsPNStep a y) : KeepsPNStep a (if c then x else y) := by sorry

theorem optKp_forIn {α β : Type} {a : Stepping} {init : Option (Bool × Stepping) × β} {l : List α}
    {f : α → Option (Bool × Stepping) × β → Id (ForInStep (Option (Bool × Stepping) × β))}
    (h0 : OptKeepsPN a init.1)
    (hf : ∀ x ∈ l, ∀ y : Option (Bool × Stepping) × β, OptKeepsPN a y.1 → OptKeepsPNStep a (f x y)) :
    OptKeepsPN a (Id.run (forIn l init f)).1 := by sorry

theorem kpP_bind_early {β : Type} {a : Stepping} {m : Id (Option (Bool × Stepping) × β)}
    {k : Option (Bool × Stepping) × β → Id (Bool × Stepping)} (hm : OptKeepsPN a (Id.run m).1)
    (hk : ∀ y : Option (Bool × Stepping) × β, OptKeepsPN a y.1 → KeepsPNP a (k y)) :
    KeepsPNP a (m >>= k : Id (Bool × Stepping)) := by sorry

theorem optKpStep_done {β : Type} {a x : Stepping} {b : Bool} {c : β} (h : KeepsPN a x) :
    OptKeepsPNStep a (Pure.pure (ForInStep.done (some (b, x), c)) : Id _) := by sorry

theorem optKpStep_yield_none {β : Type} {a : Stepping} {c : β} :
    OptKeepsPNStep a (Pure.pure (ForInStep.yield (none, c)) : Id _) := by sorry

theorem optKpStep_yield_same {β : Type} {a : Stepping} {o : Option (Bool × Stepping)} {c : β}
    (h : OptKeepsPN a o) : OptKeepsPNStep a (Pure.pure (ForInStep.yield (o, c)) : Id _) := by sorry

theorem optKp_some {a : Stepping} {o : Option (Bool × Stepping)} {r : Bool × Stepping} (h : OptKeepsPN a o)
    (hr : o = some r) : KeepsPNP a (Pure.pure r : Id (Bool × Stepping)) := by sorry

theorem optKp_none {a : Stepping} : OptKeepsPN a none := by sorry

/-! ### A list of tasks the walk reaches, where a write's stepping is not named -/

namespace PassedNoMerge

/-- `L` keeps `a`'s task count, and each task of it is as `TaskPN` says. -/
def ListPN (a : Stepping) (L : List Task) : Prop :=
  L.length = a.s.tasks.length ∧ ∀ j, TaskPN a.s j (L.getD j default)

end PassedNoMerge

theorem ListPN.task {a : Stepping} {L : List Task} (h : ListPN a L) (j : Nat) : TaskPN a.s j (L.getD j default) := by sorry

theorem listPN_of {a x : Stepping} (h : KeepsPN a x) : ListPN a x.s.tasks := by sorry

theorem listPN_put {a : Stepping} {L : List Task} {i : Nat} {T : Task} (h : ListPN a L) (hT : TaskPN a.s i T) :
    ListPN a (putTask L i T) := by sorry

theorem KeepsPN.ref_nodup {a x : Stepping} (h : KeepsPN a x) : (a.s.tasks.map (·.id)).Nodup := by sorry

theorem kp_of_list {a : Stepping} {S : State} {E : List Effect} {t : Core.Time} (hN : (a.s.tasks.map (·.id)).Nodup)
    (hL : ListPN a S.tasks) : KeepsPN a { s := S, effects := E, «at» := t } := by sorry

/-! ### An event's output, read against the walk's reference -/

/-- The state of an event's output keeps `a`'s task count, each task as `TaskPN` says. -/
def KeepsPNR (a : Stepping) (p : State × List Effect) : Prop := ListPN a p.1.tasks

theorem kpR_ite {a : Stepping} {x y : Id (State × List Effect)} {c : Prop} [Decidable c] (hx : KeepsPNR a x)
    (hy : KeepsPNR a y) : KeepsPNR a (if c then x else y) := by sorry

theorem kpR_bind {a : Stepping} {m : Id Stepping} {k : Stepping → Id (State × List Effect)} (hm : KeepsPN a m)
    (hk : ∀ y, KeepsPN a y → KeepsPNR a (k y)) : KeepsPNR a (m >>= k : Id (State × List Effect)) := by sorry

theorem kpR_bind_fst {β : Type} {a : Stepping} {m : Id (Stepping × β)} {k : Stepping × β → Id (State × List Effect)}
    (hm : KeepsPN a (Id.run m).1) (hk : ∀ y : Stepping × β, KeepsPN a y.1 → KeepsPNR a (k y)) :
    KeepsPNR a (m >>= k : Id (State × List Effect)) := by sorry

theorem kpR_run {a : Stepping} {x : Id (State × List Effect)} (h : KeepsPNR a x) : KeepsPNR a (Id.run x) := by sorry

theorem kpR_pure {a : Stepping} {p : State × List Effect} (h : KeepsPNR a p) :
    KeepsPNR a (Pure.pure p : Id (State × List Effect)) := by sorry

theorem kpR_mk {a x : Stepping} {l : List Effect} (h : KeepsPN a x) : KeepsPNR a (x.s, l) := by sorry

theorem kpR_same {a : Stepping} {l : List Effect} : KeepsPNR a (a.s, l) := by sorry

theorem kpR_state {a : Stepping} {e : State} {l : List Effect} (h : KeepsPN a ⟨e, [], 0⟩) : KeepsPNR a (e, l) := by sorry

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
          let nm := Name.str `_root_.ProgressLine.Workflow.KeepsPN c'.componentsRev.head!.toString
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
        let nm := Name.str `_root_.ProgressLine.Workflow.KeepsPN c.componentsRev.head!.toString
        unless env.contains nm do throwError "kp_step: no lemma {nm}"
        let lemma := mkIdent nm
        `(tactic| apply $lemma)
    | none => throwError "kp_step: no step for {x}" : TacticM (TSyntax `tactic))
  evalTactic t

/-! ### The functions of the copy, through their bodies -/

theorem KeepsPN.mootAgentTask {a x : Stepping} {task : String} {by_ : Core.Withdrawal} (h : KeepsPN a x) :
    KeepsPN a (mootAgentTask x task by_) := by sorry

theorem KeepsPN.tellInputHead {a x : Stepping} {input source verdict head : String} (h : KeepsPN a x) :
    KeepsPN a (tellInputHead x input source verdict head) := by sorry

theorem KeepsPN.queueAttestationRead {a x : Stepping} {s' : State} {t : Task} (h : KeepsPN a x) :
    KeepsPN a (queueAttestationRead x s' t) := by sorry

theorem KeepsPN.waitAttestation {a x : Stepping} {ti : Nat} (h : KeepsPN a x) :
    KeepsPN a (waitAttestation x ti) := by sorry

theorem KeepsPN.rejoinAttester {a x : Stepping} {ti : Nat} (h : KeepsPN a x) :
    KeepsPN a (rejoinAttester x ti) := by sorry

theorem KeepsPN.joinCarried {a x : Stepping} (h : KeepsPN a x) : KeepsPN a (joinCarried x) := by sorry

theorem KeepsPN.endOverRuns {a x : Stepping} {starting : Option StartPlace} (h : KeepsPN a x) :
    KeepsPN a (endOverRuns x starting) := by sorry

theorem KeepsPN.tellPullRequestAtAnotherHead {a x : Stepping} {t : Task} {c : String} {pr : PullRequest}
    (h : KeepsPN a x) : KeepsPN a (tellPullRequestAtAnotherHead x t c pr) := by sorry

theorem KeepsPN.tellStuckMergeState {a x : Stepping} {t : Task} {row : Row} {r : Round} (h : KeepsPN a x) :
    KeepsPN a (tellStuckMergeState x t row r) := by sorry

theorem KeepsPN.openRound {a x : Stepping} {ti : Nat} {w : StepRecord} (h : KeepsPN a x) :
    KeepsPN a (openRound x ti w) := by sorry

theorem KeepsPN.stuckRound {a x : Stepping} {t : Task} {row : Row} {before r : Round} (h : KeepsPN a x) :
    KeepsPN a (stuckRound x t row before r) := by sorry

theorem KeepsPN.holdRetro {a x : Stepping} {ti : Nat} {t : Task} {hold : RetroHold} {n : Notice}
    (h : KeepsPN a x) (ht : TaskPN a.s ti t) : KeepsPN a (holdRetro x ti t hold n) := by sorry

theorem KeepsPN.awaitChildren {a x : Stepping} {ti : Nat} {t : Task} {mb : Bool} {c : Handoff} {n : Notice}
    (h : KeepsPN a x) (ht : TaskPN a.s ti t) : KeepsPN a (awaitChildren x ti t mb c n) := by sorry

theorem KeepsPN.holdsStart {a x : Stepping} {t : Task} {mb : Bool} {c : Handoff} {n : Notice}
    (h : KeepsPN a x) (ht : EnterPN a t) : KeepsPNP a (holdsStart x t mb c n) := by sorry

theorem KeepsPN.takeMerge {a x : Stepping} {t : Task} {step : LineStep} {claim : String} {n : Notice}
    (h : KeepsPN a x) (ht : EnterPN a t) : KeepsPN a (takeMerge x t step claim n) := by sorry

theorem KeepsPN.waitAgent {a x : Stepping} {t : Task} {step : LineStep} {start : Owe} {since : Core.Time}
    (h : KeepsPN a x) (ht : EnterPN a t) : KeepsPN a (waitAgent x t step start since) := by sorry

theorem KeepsPN.enterReady {a x : Stepping} {t : Task} {step : LineStep} {claim reason : String}
    {movedBack fromAgent : Bool} {carried : Handoff} {ended : Notice} {failed : FailedInput} (h : KeepsPN a x)
    (ht : EnterPN a t) : KeepsPN a (enterReady x t step claim movedBack carried reason ended fromAgent failed) := by sorry

theorem KeepsPN.enter {a x : Stepping} {t : Task} {movedBack : Bool} {carried : Handoff} {reason : String}
    {ended : Notice} (h : KeepsPN a x) (ht : EnterPN a t) : KeepsPN a (enter x t movedBack carried reason ended) := by sorry

theorem kp_foldl {α : Type} {a init : Stepping} {l : List α} {f : Stepping → α → Stepping}
    (h0 : KeepsPN a init) (hf : ∀ y t, KeepsPN a y → KeepsPN a (f y t)) : KeepsPN a (l.foldl f init) := by sorry

/-- One pass of the settle's finish makes only a passed task done (`SettleAttest.finishPass_eq`, `finished`): it makes
no task passed. -/
theorem KeepsPN.finishPass {a x : Stepping} (h : KeepsPN a x) : KeepsPN a (finishPass x) := by sorry

theorem KeepsPN.finishRounds {a : Stepping} :
    ∀ {n : Nat} {x : Stepping}, KeepsPN a x → KeepsPN a (finishRounds n x)
  := by sorry

theorem KeepsPN.finishAttested {a x : Stepping} (h : KeepsPN a x) : KeepsPN a (finishAttested x) := by sorry

/-- The merge's gate: the finish, then the read of its task where that task is not on main
(`SettleAttest.mergeAttested_reads`). -/
theorem KeepsPN.mergeAttested {a x : Stepping} {ti : Nat} (h : KeepsPN a x) :
    KeepsPNP a (mergeAttested x ti) := by sorry

/-- `passAttested`'s second part, through its closed form (`SettleFrame.passGate_eq`). -/
theorem KeepsPN.passGate {a x : Stepping} {j : Nat} {ls : Bool} {t : Task} {ch : Bool} (h : KeepsPN a x)
    (ht : TaskPN a.s j t) : KeepsPN a (SettleFrame.passGate x j ls t ch).2 := by sorry

theorem KeepsPN.passAttested {a x : Stepping} {ti : Nat} (h : KeepsPN a x) :
    KeepsPNP a (passAttested x ti) := by sorry

theorem KeepsPN.moveOn {a x : Stepping} {ti : Nat} {c : Handoff} {n : Notice} {w : StepRecord}
    (h : KeepsPN a x) : KeepsPN a (moveOn x ti c n w) := by sorry

/-- A review entered again: its task written with its wait ended, then entered. -/
theorem KeepsPN.reenterReview {a x : Stepping} {ti : Nat} (h : KeepsPN a x) :
    KeepsPN a (reenterReview x ti) := by sorry

/-- One failed input's return: its task written running at its last implementation step, then entered. -/
theorem KeepsPN.returnInputStep {a p : Stepping} {t : Task} {row : Row} {carried : Handoff} {id : String}
    (h : KeepsPN a p) : KeepsPN a (returnInputStep p t row carried id) := by sorry

/-- The settle's return of a task: written running at its last implementation step, then entered. -/
theorem KeepsPN.returnMoved {a p : Stepping} {id : String} {why : FailedInput} (h : KeepsPN a p) :
    KeepsPN a (returnMoved p id why) := by sorry

/-- The settle's last pass returns or rejoins tasks, and makes none passed. -/
theorem KeepsPN.returnLacking {a x : Stepping} (h : KeepsPN a x) : KeepsPN a (returnLacking x) := by sorry

/-- The return of attested work, through its trace (`returnAttested_input_trace`, `ProofsReturn.lean`). -/
theorem KeepsPN.returnAttested {a x : Stepping} {ti : Nat} {c : Handoff} (h : KeepsPN a x) :
    KeepsPNP a (returnAttested x ti c) := by sorry

theorem KeepsPN.returnWork {a x : Stepping} {ti : Nat} {rt : Int64} {c : Handoff} {reason : String}
    {n : Notice} {w : StepRecord} (h : KeepsPN a x) (hti : ti < x.s.tasks.length) :
    KeepsPN a (returnWork x ti rt c reason n w) := by sorry

theorem KeepsPN.releaseHeldRetro {a x : Stepping} (h : KeepsPN a x) : KeepsPN a (releaseHeldRetro x) := by sorry

theorem KeepsPN.settlePass {a x : Stepping} (h : KeepsPN a x) : KeepsPN a (settlePass x) := by sorry

/-- The settle of the attestations, its pass repeated until a pass changes nothing, makes no merge task passed, as
each pass. -/
theorem KeepsPN.settleAttestations {a x : Stepping} (h : KeepsPN a x) :
    KeepsPN a (settleAttestations x) := by sorry

theorem KeepsPN.tellLateReview {a x : Stepping} {ti : Nat} {entry : Int64} {c : Handoff} {row : Row}
    (h : KeepsPN a x) : KeepsPN a (tellLateReview x ti entry c row) := by sorry

theorem KeepsPN.mergerCompleted {a x : Stepping} {r : Report} {entry : Run} (h : KeepsPN a x) :
    KeepsPN a (mergerCompleted x r entry) := by sorry

/-- The end of a merge run whose task's own pull request merged into another issue's branch writes no task. -/
theorem KeepsPN.endMergeRun {a x : Stepping} {r : OpenRun} (h : KeepsPN a x) : KeepsPN a (endMergeRun x r) := by sorry

/-- A task's own pull request at its merge ends the merge run, tells the merger, or enters the task (`enter`). -/
theorem KeepsPN.atMergePull {a x : Stepping} {t : Task} {pr : PullRequest} (h : KeepsPN a x) (ht : EnterPN a t) :
    KeepsPN a (atMergePull x t pr) := by sorry

/-! ### The writers of evidence and the review round -/

/-- A stepping that keeps the tasks of one the walk reaches. -/
theorem KeepsPN.of_tasks {a x y : Stepping} (h : KeepsPN a x) (ht : y.s.tasks = x.s.tasks) : KeepsPN a y := by sorry

/-- A report's evidence: its rows kept, and its task's joins read where the report read a head (`joinedOf`), of the
task's shape and state. -/
theorem KeepsPN.keepAttestations {a x : Stepping} {ti : Nat} {r : Report} {kept : List Attestation}
    (h : KeepsPN a x) : KeepsPN a (keepAttestations x ti r kept) := by sorry

theorem KeepsPN.rejectedAttestation {a x : Stepping} {t : Task} {row : Row} (h : KeepsPN a x) :
    KeepsPNP a (Workflow.rejectedAttestation x t row) := by sorry

theorem KeepsPN.approveAttestation {a x : Stepping} {t : Task} {row : Row} (h : KeepsPN a x) :
    KeepsPNP a (Workflow.approveAttestation x t row) := by sorry

theorem KeepsPN.tellRejection {a x : Stepping} {t : Task} {row : Row} {other : Nat} (h : KeepsPN a x) :
    KeepsPN a (Workflow.tellRejection x t row other) := by sorry

/-- A reviewer's round: its approval or rejection writes evidence alone, then the move or the return keeps the walk; a
stuck round writes no task. -/
theorem KeepsPN.settleRound {a x : Stepping} {ti : Nat} {row : Row} {before : Round} {at' : Core.Time}
    {c : Handoff} {n : Notice} {w : StepRecord} (h : KeepsPN a x) (hti : ti < x.s.tasks.length) :
    KeepsPN a (settleRound x ti row before at' c n w) := by sorry

/-! ### A taken report, before the settle -/

/-- What rule 17 writes before it moves a task keeps the walk (`C5Reach.Pre`). -/
theorem pre_keepsPN {s : State} {t : Core.Time} {r : Report} {st : Stepping} (hN : (s.tasks.map (·.id)).Nodup)
    (h : C5Reach.Pre s t r st) : KeepsPN { s, effects := [], «at» := t } st := by sorry

/-- A taken report's stepping before the settle: what rule 17 writes, then at most one move of its own task. -/
theorem reachAt_keepsPN {s : State} {t : Core.Time} {r : Report} {st : Stepping}
    (hN : (s.tasks.map (·.id)).Nodup) (hti : Case.index s r < s.tasks.length) (h : C5Reach.ReachAt s t r st) :
    KeepsPN { s, effects := [], «at» := t } st := by sorry

/-! ### The engine's review functions (`ReviewHandler.lean`) -/

theorem KeepsPN.engineTell {a st : Stepping} {e : Effect} (h : KeepsPN a st) : KeepsPN a (_root_.ProgressLine.Workflow.engineTell st e) := by sorry

theorem KeepsPN.keepCore {a b x : Stepping} (h : KeepsPN a x) : KeepsPN a (_root_.ProgressLine.Workflow.keepCore b x) := by sorry

theorem KeepsPN.arrived {a st : Stepping} (h : KeepsPN a st) : KeepsPN a (_root_.ProgressLine.Workflow.arrived st) := by sorry

theorem KeepsPN.seeReview {a st : Stepping} {v : ReviewFact} (h : KeepsPN a st) :
    KeepsPN a (_root_.ProgressLine.Workflow.seeReview st v) := by sorry

theorem KeepsPN.engineWait {a st : Stepping} {ti : Nat} (h : KeepsPN a st) : KeepsPN a (_root_.ProgressLine.Workflow.engineWait st ti) := by sorry

theorem KeepsPN.engineEnter {a st : Stepping} {ti : Nat} (h : KeepsPN a st) :
    KeepsPN a (_root_.ProgressLine.Workflow.engineEnter st ti) := by sorry

theorem KeepsPN.engineTellStuckMergeState {a st : Stepping} {t : Task} {row : Row} {r : Round} {said : String}
    (h : KeepsPN a st) : KeepsPN a (_root_.ProgressLine.Workflow.engineTellStuckMergeState st t row r said) := by sorry

theorem KeepsPN.engineStuckRound {a st : Stepping} {t : Task} {row : Row} {before r : Round} {answered : Bool}
    {said : String} (h : KeepsPN a st) : KeepsPN a (_root_.ProgressLine.Workflow.engineStuckRound st t row before r answered said) := by sorry

theorem KeepsPN.engineRejectionReturnsWork {a st : Stepping} {t : Task} {row : Row} {failed : List String}
    {other : Nat} (h : KeepsPN a st) : KeepsPNP a (_root_.ProgressLine.Workflow.engineRejectionReturnsWork st t row failed other) := by sorry

theorem KeepsPN.engineRejectedAttestation {a st : Stepping} {t : Task} {row : Row} {other : Nat}
    (h : KeepsPN a st) : KeepsPNP a (_root_.ProgressLine.Workflow.engineRejectedAttestation st t row other) := by sorry

/-- One round of the engine's finish makes only a passed task done; it makes no task passed. -/
theorem KeepsPN.engineFinishPass {a st : Stepping} (h : KeepsPN a st) : KeepsPN a (_root_.ProgressLine.Workflow.engineFinishPass st) := by sorry

theorem KeepsPN.engineFinishRounds {a : Stepping} :
    ∀ (n : Nat) {st : Stepping}, KeepsPN a st → KeepsPN a (_root_.ProgressLine.Workflow.engineFinishRounds n st)
  := by sorry

theorem KeepsPN.engineFinishAttested {a st : Stepping} (h : KeepsPN a st) :
    KeepsPN a (_root_.ProgressLine.Workflow.engineFinishAttested st) := by sorry

theorem KeepsPN.engineMergeAttested {a st : Stepping} {ti : Nat} (h : KeepsPN a st) :
    KeepsPNP a (_root_.ProgressLine.Workflow.engineMergeAttested st ti) := by sorry

/-- The rejoin of an attester whose own work is on main writes its task running (`SettleAttest.Rejoined`) and a
join (`engineRejoinAttester`), or the wait for its attestation. -/
theorem KeepsPN.engineRejoinAttester {a st : Stepping} {ti : Nat} (h : KeepsPN a st) :
    KeepsPN a (_root_.ProgressLine.Workflow.engineRejoinAttester st ti) := by sorry

/-! ### The engine's moves, which may err (`Option`) -/

namespace PassedNoMerge

/-- Every result of an `Option` computation meets `I`. -/
def Opt {α : Type} (I : α → Prop) (o : Option α) : Prop := ∀ x, o = some x → I x

theorem opt_pure {α : Type} {I : α → Prop} {a : α} (h : I a) : Opt I (pure a) := by sorry

theorem opt_some {α : Type} {I : α → Prop} {a : α} (h : I a) : Opt I (some a) := by sorry

theorem opt_failure {α : Type} {I : α → Prop} : Opt I (failure : Option α) := by sorry

theorem opt_bind {α β : Type} {I : β → Prop} {J : α → Prop} {m : Option α} {k : α → Option β}
    (hm : Opt J m) (hk : ∀ a, J a → Opt I (k a)) : Opt I (m >>= k) := by sorry

theorem opt_ite {α : Type} {I : α → Prop} {c : Prop} [Decidable c] {a b : Option α} (ha : Opt I a)
    (hb : Opt I b) : Opt I (if c then a else b) := by sorry

/-- A loop in `Option` keeps an invariant each pass keeps, whether the pass goes on or stops. -/
theorem opt_forIn {α β : Type} (l : List α) (init : β) (f : α → β → Option (ForInStep β)) (I : β → Prop)
    (h0 : I init) (hf : ∀ a ∈ l, ∀ b, I b → Opt (fun r => I r.value) (f a b)) : Opt I (forIn l init f) := by sorry

/-- A pass that errs (`failure`) has no result. -/
theorem opt_failure_bind {α β : Type} {I : β → Prop} {k : α → Option β} : Opt I ((failure : Option α) >>= k) := by sorry

/-- A bind whose first part meets the invariant of the whole, as each engine move does. -/
theorem opt_bind_same {α : Type} {I : α → Prop} {m : Option α} {k : α → Option α} (hm : Opt I m)
    (hk : ∀ a, I a → Opt I (k a)) : Opt I (m >>= k) := by sorry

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
    PassedNoMerge.Opt (KeepsPN a) (some (_root_.ProgressLine.Workflow.engineMergeAttested st ti) >>= k) := by sorry

/-- The engine's move on: its head recorded, its gate, and the move past its line (`doneState`) or to its next place. -/
theorem KeepsPN.engineMoveOn {a st : Stepping} {ti : Nat} {row : Row} (h : KeepsPN a st) :
    PassedNoMerge.Opt (KeepsPN a) (_root_.ProgressLine.Workflow.engineMoveOn st ti row) := by sorry

theorem KeepsPN.engineReturnAttested {a st : Stepping} {ti : Nat} {row : Row} (h : KeepsPN a st) :
    PassedNoMerge.Opt (KeepsPN a) (_root_.ProgressLine.Workflow.engineReturnAttested st ti row) := by sorry

theorem KeepsPN.engineReturnWork {a st : Stepping} {ti : Nat} {row : Row} (h : KeepsPN a st) :
    PassedNoMerge.Opt (KeepsPN a) (_root_.ProgressLine.Workflow.engineReturnWork st ti row) := by sorry

/-- The engine's settle of a review round: its rejection and approval write evidence alone, then the return or the
move keeps the walk; a stuck round writes no task. -/
theorem KeepsPN.engineSettleReview {a st : Stepping} {ti : Nat} {row : Row} {before : Round} {said : String}
    {answered : Bool} (h : KeepsPN a st) :
    PassedNoMerge.Opt (KeepsPN a) (_root_.ProgressLine.Workflow.engineSettleReview st ti row before said answered) := by sorry

/-! ### The events -/

namespace PassedNoMerge

/-- What the statement reads of a step's output from its input `s`: the task count, and each task as `TaskPN` says. -/
def PNOut (s : State) (out : State × List Effect) : Prop :=
  out.1.tasks.length = s.tasks.length ∧ ∀ i, TaskPN s i (out.1.tasks.getD i default)

theorem taskPN_of_tasks {a b : State} (h : a.tasks = b.tasks) {i : Nat} {T : Task} (hT : TaskPN a i T) :
    TaskPN b i T := by sorry

theorem pnOut_same {s : State} {out : State × List Effect} (h : out.1.tasks = s.tasks) : PNOut s out := by sorry

theorem pnOut_of {s : State} {a X : Stepping} (h : KeepsPN a X) (hs : a.s.tasks = s.tasks) (E : List Effect) :
    PNOut s (X.s, E) := by sorry

theorem pnOut_refuse {s : State} {a X : Stepping} {status : Int64} {code w : String} (h : KeepsPN a X)
    (hs : a.s.tasks = s.tasks) : PNOut s (refuse X status code w) := by sorry

theorem pnOut_refuseSpent {s : State} {a X : Stepping} {r : Report} {code w : String} (h : KeepsPN a X)
    (hs : a.s.tasks = s.tasks) : PNOut s (refuseSpent X r code w) := by sorry

theorem pnOut_report (s : State) (t : Core.Time) (r : Report) (hN : (s.tasks.map (·.id)).Nodup) :
    PNOut s (report s t r) := by sorry

theorem pnOut_pullRequestEvent (s : State) (t : Core.Time) (p : PullRequestEvent)
    (hN : (s.tasks.map (·.id)).Nodup) : PNOut s (pullRequestEvent s t p) := by sorry

theorem pnOut_agentAvailable (s : State) (at_ : Core.Time) (g : Int64) (point : Option WorkPoint)
    (hN : (s.tasks.map (·.id)).Nodup) : PNOut s (agentAvailable s at_ g point) := by sorry

/-- An `AwaitAgent` changes nothing, ends the task's wait (and owes its start at once, `enterReady`), or holds it in
a wait (`waitAgent`): S2's answers (`AwaitAgentRepeat.awaitAgent_cases`), none of which makes a task passed. -/
theorem pnOut_awaitAgent (s : State) (t : Core.Time) (start : Owe) (hN : (s.tasks.map (·.id)).Nodup) :
    PNOut s (awaitAgent s t start) := by sorry

/-- Every step of the copy, from a state with distinct task ids, writes what `PNOut` reads. -/
theorem step_pnOut (s : State) (e : Event) (hN : (s.tasks.map (·.id)).Nodup) : PNOut s (step s e) := by sorry

/-- An output `PNOut` reads keeps the input's shapes. -/
theorem PNOut.shapes {s : State} {out : State × List Effect} (h : PNOut s out) :
    out.1.tasks.map shape = s.tasks.map shape := by sorry

/-- An output `PNOut` reads, from an input that keeps `PassedNoMerge`, keeps it. -/
theorem PNOut.passedNoMerge {s : State} {out : State × List Effect} (hO : PNOut s out)
    (h : Progress.PassedNoMerge s) : Progress.PassedNoMerge out.1 := by sorry

/-- The engine's review handler on the state the record holds writes what `PNOut` reads. -/
theorem pnOut_reviewHandler (s : State) (at_ : Core.Time) (v : ReviewFact) (hN : (s.tasks.map (·.id)).Nodup) :
    PNOut s (_root_.ProgressLine.Workflow.reviewHandler s at_ v) := by sorry

/-- The engine's settle of a task's review round writes what `PNOut` reads. -/
theorem pnOut_roundSettle (s : State) (at_ : Core.Time) (task : String) (before : Round) (said : String)
    (answered : Bool) (hN : (s.tasks.map (·.id)).Nodup) :
    PNOut s (Progress.roundSettle s at_ task before said answered) := by sorry

/-- A write whose tasks keep, index by index, the count, each state where it is passed and each merge, keeps
`PassedNoMerge`. -/
theorem pnm_of_pointwise {s s' : State} (hlen : s'.tasks.length = s.tasks.length)
    (hk : ∀ k, k < s.tasks.length → (s'.tasks.getD k default).state = TaskPassed →
      (s.tasks.getD k default).state = TaskPassed ∧ merges (s'.tasks.getD k default) = merges (s.tasks.getD k default))
    (h : Progress.PassedNoMerge s) : Progress.PassedNoMerge s' := by sorry

theorem merges_of_line {t u : Task} (h : t.line = u.line) : merges t = merges u := by sorry

/-- One task written at an index, keeping the state and the line of the task there, keeps `PassedNoMerge`. -/
theorem pnm_set_same {s : State} {i : Nat} {t : Task} (hst : t.state = (s.tasks.getD i default).state)
    (hl : t.line = (s.tasks.getD i default).line) (h : Progress.PassedNoMerge s) :
    Progress.PassedNoMerge { s with tasks := s.tasks.set i t } := by sorry

/-- One task written at an index, passed only where it does not merge, keeps `PassedNoMerge`. -/
theorem pnm_set {s : State} {i : Nat} {t : Task} (ht : t.state = TaskPassed → merges t = false)
    (h : Progress.PassedNoMerge s) : Progress.PassedNoMerge { s with tasks := s.tasks.set i t } := by sorry

/-- The retro beside the merge keeps whether a line merges. -/
theorem merges_besideMerge (l : List LineStep) :
    (Progress.besideMerge l).any (fun st => st.phase == Merging) = l.any (fun st => st.phase == Merging) := by sorry

/-- The handoff cleared at a move keeps the tasks (`clearHandoff`). -/
theorem clearHandoff_tasks (s : State) (i : Nat) : (Progress.clearHandoff s i).tasks = s.tasks := by sorry

/-- The engine's move writes the task alone (`moveWrite`). -/
theorem moveWrite_tasks (s : State) (i : Nat) (t : Task) (merger : Bool) :
    (Progress.moveWrite s i t merger).tasks = s.tasks.set i t := by sorry

end PassedNoMerge

namespace Progress

open PassedNoMerge

/-- **Every core event keeps `PassedNoMerge`**, from a state whose task ids are distinct; it keeps them distinct. -/
theorem step_passedNoMerge (s : State) (e : Event) (hN : (s.tasks.map (·.id)).Nodup) (h : PassedNoMerge s) :
    PassedNoMerge (step s e).1 ∧ ((step s e).1.tasks.map (·.id)).Nodup := by sorry

/-! ## Every write, every act list, every fact and every run -/

/-- **Every engine write keeps `PassedNoMerge`**, from a state whose task ids are distinct: no write but the engine's
move writes a task's state to passed, and it does so only for a task that does not merge (`EngineWrite.engineMove`);
a write that changes a task's line keeps whether it merges (`runStarted`: `besideMerge`), or changes the line of no
passed task (`replan`, `mergeMovedToPassed`); the review handler and the round's settle are the engine's walk
(`pnOut_reviewHandler`, `pnOut_roundSettle`). -/
theorem write_passedNoMerge {s s' : State} {Q R : List (String × Int64)} (hw : EngineWrite s s' Q R)
    (hN : (s.tasks.map (·.id)).Nodup) (h : PassedNoMerge s) : PassedNoMerge s' := by sorry

/-- Every act list the contract on acts admits, from a state whose task ids are distinct, keeps `PassedNoMerge`, keeps
the ids distinct, and ends where `final` holds. -/
theorem acts_passedNoMerge {guard : State → Act → Prop} {final : State → Prop} :
    ∀ (acts : List Act) (s : State) (P : List (String × Int64)), (s.tasks.map (·.id)).Nodup → PassedNoMerge s →
      ActsOK step guard final s P acts →
        PassedNoMerge (runActs step s acts) ∧ ((runActs step s acts).tasks.map (·.id)).Nodup ∧
          final (runActs step s acts)
  := by sorry

/-- The close of a fact keeps `PassedNoMerge` and distinct task ids: its `Settle`, the engine's acts inside it, its
`AgentAvailable`, and the acts after it. -/
theorem close_passedNoMerge (s : State) («at» : Core.Time) (mid post : List Act) (hN : (s.tasks.map (·.id)).Nodup)
    (h : PassedNoMerge s) (hC : CloseOK step «at» mid post s) :
    PassedNoMerge (closeFact step s «at» mid post) ∧ ((closeFact step s «at» mid post).tasks.map (·.id)).Nodup := by sorry

/-- **Every fact keeps `PassedNoMerge`**, from a state whose task ids are distinct (`Inv` holds them so). -/
theorem factOf_passedNoMerge {s : State} {acts : List Act} {«at» : Core.Time} {mid post : List Act}
    (hN : (s.tasks.map (·.id)).Nodup) (h : PassedNoMerge s) (hF : FactActs step «at» mid post s [] acts) :
    PassedNoMerge (factOf step s acts «at» mid post) ∧
      ((factOf step s acts «at» mid post).tasks.map (·.id)).Nodup := by sorry

/-- **Every run of facts keeps `PassedNoMerge`**, from a state whose task ids are distinct. -/
theorem runFacts_passedNoMerge :
    ∀ (facts : List (List Act × Core.Time × List Act × List Act)) (s : State), (s.tasks.map (·.id)).Nodup →
      PassedNoMerge s → FactsOK step s facts → PassedNoMerge (runFacts step s facts)
  := by sorry

/-- The facts a run's contract admits, cut at any length, are admitted too. -/
theorem factsOK_prefix {stepFn : State → Event → State × List Effect} :
    ∀ (facts : List (List Act × Core.Time × List Act × List Act)) (s : State) (k : Nat), FactsOK stepFn s facts →
      FactsOK stepFn s (facts.take k)
  := by sorry

/-- Every state a run of facts reaches, at each of its prefixes, keeps `PassedNoMerge`. -/
theorem runFacts_take_passedNoMerge (facts : List (List Act × Core.Time × List Act × List Act)) (s : State) (k : Nat)
    (hN : (s.tasks.map (·.id)).Nodup) (h : PassedNoMerge s) (hok : FactsOK step s facts) :
    PassedNoMerge (runFacts step s (facts.take k)) := by sorry

instance (s : State) : Decidable (PassedNoMerge s) := by unfold PassedNoMerge; infer_instance

/-! ## The corollary: no passed merge task, so no missing attestation head at one -/

/-- **No passed merge task**: where `PassedNoMerge` holds, no task is both passed and a merge, the configuration the
close's exclusion `MergeMissingAttestationHead` named before `Kept` carried this invariant. -/
theorem no_passed_merge {s : State} (h : PassedNoMerge s) :
    ¬ ∃ t ∈ s.tasks, t.state = TaskPassed ∧ merges t = true := by sorry

end Progress

end Workflow


end ProgressLine
