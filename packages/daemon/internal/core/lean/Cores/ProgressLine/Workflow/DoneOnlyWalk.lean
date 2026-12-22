import Cores.ProgressLine.Workflow.DoneOnly
import Cores.ProgressLine.Workflow.SettleRepeat

namespace ProgressLine
open _root_.Workflow

/-!
# The walk: every function of the copy makes a task done only through the gate

`KeepsDone a b`: `b` keeps `a`'s plan, evidence, task count and each task's shape (`DoneOnly.shape`), and holds a
task done only where `a` holds it done, it merges, the plan does not attest, or every attester reading it holds a pass
for it in `a`'s evidence (`DoneOnly.TaskOK`). Every function of the copy but the three writers of evidence
(`keepAttestations`, `approveAttestation`, `rejectedAttestation`) keeps it (`KeepsDone.f` for each function `f`,
through its body by `kd_step`, the walk `keeps_step` takes in `C5Starts.lean`); the writers of evidence run before any
task is made done in a step (`NoNew`). The statement over every step is `DoneOnlyStep.lean`.
-/

namespace Workflow

set_option linter.unusedSimpArgs false

open DoneOnly

namespace DoneOnly

/-- `T`, written at index `i` of a stepping from `a`: `a`'s task there in shape, and done only where `a`'s task there
is done, `T` merges, `a`'s plan does not attest, or every attester of `a` reading it holds a pass for it in `a`'s
evidence. -/
def TaskOK (a : State) (i : Nat) (T : Task) : Prop :=
  shape T = shape (a.tasks.getD i default) ∧
    (T.state = TaskDone → (a.tasks.getD i default).state = TaskDone ∨ merges T = true ∨ a.attests = false ∨
      AttestedByAll a T.id)

theorem merges_shape {u v : Task} (h : shape u = shape v) : merges u = merges v := by sorry

theorem TaskOK.congr {a : State} {i : Nat} {T T' : Task} (hT : TaskOK a i T) (hsh : shape T' = shape T)
    (hst : T'.state = T.state) : TaskOK a i T' := by sorry

theorem TaskOK.notDone {a : State} {i : Nat} {T T' : Task} (hT : TaskOK a i T) (hsh : shape T' = shape T)
    (hst : T'.state ≠ TaskDone) : TaskOK a i T' := by sorry

end DoneOnly

/-- `b` keeps `a`'s plan, evidence, task count and shapes, and holds a task done only as `TaskOK` says. -/
def KeepsDone (a b : Stepping) : Prop :=
  (a.s.tasks.map (·.id)).Nodup ∧ b.s.attests = a.s.attests ∧ b.s.evidence = a.s.evidence ∧
    b.s.tasks.length = a.s.tasks.length ∧ ∀ i, TaskOK a.s i (b.s.tasks.getD i default)

/-- A task the stepping from `a` enters: `a`'s task of its id in shape, and done only as `TaskOK` says. -/
abbrev EnterOK (a : Stepping) (t : Task) : Prop := TaskOK a.s (taskIndex a.s.tasks t.id).1 t

theorem KeepsDone.refl (a : Stepping) (hN : (a.s.tasks.map (·.id)).Nodup) : KeepsDone a a := by sorry

theorem KeepsDone.task {a b : Stepping} (h : KeepsDone a b) (i : Nat) : TaskOK a.s i (b.s.tasks.getD i default) := by sorry

theorem KeepsDone.shapes {a b : Stepping} (h : KeepsDone a b) : b.s.tasks.map shape = a.s.tasks.map shape := by sorry

theorem KeepsDone.ids {a b : Stepping} (h : KeepsDone a b) : b.s.tasks.map (·.id) = a.s.tasks.map (·.id) := by sorry

theorem KeepsDone.index {a b : Stepping} (h : KeepsDone a b) (id : String) :
    taskIndex b.s.tasks id = taskIndex a.s.tasks id := by sorry

theorem KeepsDone.nodup {a b : Stepping} (h : KeepsDone a b) : (b.s.tasks.map (·.id)).Nodup := by sorry

/-- The state a move past a task's line leaves (`doneState`): passed where the plan attests and the task does not merge,
so done only where `TaskOK`'s second or third case holds. -/
theorem DoneOnly.TaskOK.doneState {a y : Stepping} {i : Nat} {T : Task} (hT : TaskOK a.s i T) (hy : KeepsDone a y) :
    TaskOK a.s i { T with state := doneState y.s T } := by sorry

/-- A record update that keeps the tasks, the evidence and the plan. -/
theorem KeepsDone.mk {a x : Stepping} {S : State} {E : List Effect} {t : Core.Time} (h : KeepsDone a x)
    (ht : S.tasks = x.s.tasks) (he : S.evidence = x.s.evidence) (hat : S.attests = x.s.attests) :
    KeepsDone a { s := S, effects := E, «at» := t } := by sorry

/-- A record update that writes one task `TaskOK` holds of, keeping the evidence and the plan. -/
theorem KeepsDone.put {a x : Stepping} {S : State} {E : List Effect} {t : Core.Time} {i : Nat} {T : Task}
    (h : KeepsDone a x) (ht : S.tasks = putTask x.s.tasks i T) (he : S.evidence = x.s.evidence)
    (hat : S.attests = x.s.attests) (hT : TaskOK a.s i T) : KeepsDone a { s := S, effects := E, «at» := t } := by sorry

/-- A task freshly read by its id from a stepping from `a` is entered as `EnterOK` reads it. -/
theorem KeepsDone.fresh_id {a x : Stepping} (h : KeepsDone a x) (id : String) :
    EnterOK a (x.s.tasks.getD (taskIndex x.s.tasks id).1 default) := by sorry

/-- A task freshly read at an index of a stepping from `a` is entered as `EnterOK` reads it. -/
theorem KeepsDone.fresh_at {a x : Stepping} (h : KeepsDone a x) {ti : Nat} (hti : ti < x.s.tasks.length) :
    EnterOK a (x.s.tasks.getD ti default) := by sorry

theorem EnterOK.congr {a : Stepping} {t t' : Task} (ht : EnterOK a t) (hsh : shape t' = shape t)
    (hst : t'.state = t.state) : EnterOK a t' := by sorry

theorem EnterOK.notDone {a : Stepping} {t t' : Task} (ht : EnterOK a t) (hsh : shape t' = shape t)
    (hst : t'.state ≠ TaskDone) : EnterOK a t' := by sorry

/-- A task read from one stepping from `a` at the index another finds for an id is entered as `EnterOK` reads it. -/
theorem EnterOK.fresh {a y z : Stepping} (hy : KeepsDone a y) (hz : KeepsDone a z) (id : String) :
    EnterOK a (y.s.tasks.getD (taskIndex z.s.tasks id).1 default) := by sorry

/-- A task read from the reference at the index of an id is entered as `EnterOK` reads it. -/
theorem EnterOK.fresh_ref {s : State} {E : List Effect} {t : Core.Time} (hN : (s.tasks.map (·.id)).Nodup)
    (id : String) : EnterOK { s, effects := E, «at» := t } (s.tasks.getD (taskIndex s.tasks id).1 default) := by sorry

/-- A task written at its own id's index of a stepping from `a`. -/
theorem KeepsDone.putId {a x : Stepping} {S : State} {E : List Effect} {at' : Core.Time} {t T : Task}
    (h : KeepsDone a x) (ht : EnterOK a t) (htk : S.tasks = putTask x.s.tasks (taskIndex x.s.tasks t.id).1 T)
    (he : S.evidence = x.s.evidence) (hat : S.attests = x.s.attests) (hsh : shape T = shape t)
    (hst : T.state = t.state ∨ T.state ≠ TaskDone) : KeepsDone a { s := S, effects := E, «at» := at' } := by sorry

/-! ### The functions that keep the tasks -/

theorem KeepsDone.emit {a x : Stepping} {f : Effect} (h : KeepsDone a x) : KeepsDone a (emit x f).2 := by sorry

theorem KeepsDone.spend {a x : Stepping} {r : Report} (h : KeepsDone a x) : KeepsDone a (spend x r) := by sorry

theorem KeepsDone.owe {a x : Stepping} {k : EffectKind} {o : Owe} (h : KeepsDone a x) : KeepsDone a (owe x k o) := by sorry

theorem KeepsDone.mootOwed {a x : Stepping} {m : Owed → Bool} {by_ : Core.Withdrawal} (h : KeepsDone a x) :
    KeepsDone a (mootOwed x m by_) := by sorry

theorem KeepsDone.closeOwed {a x : Stepping} {m : Owed → Bool} {outcome : Core.Outcome} (h : KeepsDone a x) :
    KeepsDone a (closeOwed x m outcome) := by sorry

theorem KeepsDone.tellEnded {a x : Stepping} {n : Notice} (h : KeepsDone a x) : KeepsDone a (tellEnded x n) := by sorry

theorem KeepsDone.forgetRunningAgent {a x : Stepping} {task : String} (h : KeepsDone a x) :
    KeepsDone a (forgetRunningAgent x task) := by sorry

theorem KeepsDone.rememberRunningAgent {a x : Stepping} {t : Task} {step : LineStep} {claim : String}
    (h : KeepsDone a x) : KeepsDone a (rememberRunningAgent x t step claim) := by sorry

theorem KeepsDone.rememberHeldRetroAgent {a x : Stepping} {task : String} (h : KeepsDone a x) :
    KeepsDone a (rememberHeldRetroAgent x task) := by sorry

theorem KeepsDone.removeAgentWait {a x : Stepping} {i : Nat} (h : KeepsDone a x) :
    KeepsDone a (removeAgentWait x i) := by sorry

theorem KeepsDone.mootAgentWait {a x : Stepping} {i : Nat} {by_ : Core.Withdrawal} (h : KeepsDone a x) :
    KeepsDone a (mootAgentWait x i by_) := by sorry

theorem KeepsDone.setAgentWaitFailure {a x : Stepping} {episode : Core.EffectID} {failed : FailedInput}
    (h : KeepsDone a x) : KeepsDone a (setAgentWaitFailure x episode failed) := by sorry

theorem KeepsDone.markAgentWait {a q : Stepping} {from_ : Nat} {id : String} {why : FailedInput}
    (h : KeepsDone a q) : KeepsDone a (markAgentWait q from_ id why) := by sorry

theorem KeepsDone.oweFailedFrom {a x : Stepping} {«from» : Nat} {id : String} {why : FailedInput}
    (h : KeepsDone a x) : KeepsDone a { x with effects := oweFailedFrom x.effects «from» id why } := by sorry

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
    KeepsDone a (if c then x else y) := by sorry

theorem kd_bind {a : Stepping} {m : Id Stepping} {k : Stepping → Id Stepping} (hm : KeepsDone a m)
    (hk : ∀ y, KeepsDone a y → KeepsDone a (k y)) : KeepsDone a (m >>= k) := by sorry

theorem kdP_bind {a : Stepping} {m : Id Stepping} {k : Stepping → Id (Bool × Stepping)} (hm : KeepsDone a m)
    (hk : ∀ y, KeepsDone a y → KeepsDoneP a (k y)) : KeepsDoneP a (m >>= k : Id (Bool × Stepping)) := by sorry

theorem kd_pure {a x : Stepping} (h : KeepsDone a x) : KeepsDone a (Pure.pure x : Id Stepping) := by sorry

theorem kd_run {a : Stepping} {x : Id Stepping} (h : KeepsDone a x) : KeepsDone a (Id.run x) := by sorry

theorem kdP_run {a : Stepping} {x : Id (Bool × Stepping)} (h : KeepsDoneP a x) : KeepsDoneP a (Id.run x) := by sorry

theorem kdP_pure {a x : Stepping} {b : Bool} (h : KeepsDone a x) :
    KeepsDoneP a (Pure.pure (b, x) : Id (Bool × Stepping)) := by sorry

theorem kdP_mk {a x : Stepping} {b : Bool} (h : KeepsDone a x) : KeepsDoneP a (b, x) := by sorry

theorem kdP_ite {a : Stepping} {x y : Id (Bool × Stepping)} {c : Prop} [Decidable c] (hx : KeepsDoneP a x)
    (hy : KeepsDoneP a y) : KeepsDoneP a (if c then x else y) := by sorry

theorem kd_forIn {α : Type} {a init : Stepping} {l : List α} {f : α → Stepping → Id (ForInStep Stepping)}
    (h0 : KeepsDone a init) (hf : ∀ x ∈ l, ∀ y, KeepsDone a y → KeepsDoneStep a (f x y)) :
    KeepsDone a (forIn l init f) := by sorry

theorem kd_forIn_range {a init : Stepping} {n : Nat} {f : Nat → Stepping → Id (ForInStep Stepping)}
    (h0 : KeepsDone a init) (hf : ∀ x, ∀ y, KeepsDone a y → KeepsDoneStep a (f x y)) :
    KeepsDone a (forIn [:n] init f) := by sorry

theorem kd_forIn_fst {α β : Type} {a : Stepping} {init : Stepping × β} {l : List α}
    {f : α → Stepping × β → Id (ForInStep (Stepping × β))} (h0 : KeepsDone a init.1)
    (hf : ∀ x ∈ l, ∀ y : Stepping × β, KeepsDone a y.1 → KeepsDoneStepM a (f x y)) :
    KeepsDone a (Id.run (forIn l init f)).1 := by sorry

theorem kd_bind_fst {β : Type} {a : Stepping} {m : Id (Stepping × β)} {k : Stepping × β → Id Stepping}
    (hm : KeepsDone a (Id.run m).1) (hk : ∀ y : Stepping × β, KeepsDone a y.1 → KeepsDone a (k y)) :
    KeepsDone a (m >>= k : Id Stepping) := by sorry

theorem kdStepM_yield {β : Type} {a x : Stepping} {b : β} (h : KeepsDone a x) :
    KeepsDoneStepM a (Pure.pure (ForInStep.yield ⟨x, b⟩) : Id _) := by sorry

theorem kdStepM_done {β : Type} {a x : Stepping} {b : β} (h : KeepsDone a x) :
    KeepsDoneStepM a (Pure.pure (ForInStep.done ⟨x, b⟩) : Id _) := by sorry

theorem kdStepM_yield_var {β : Type} {a : Stepping} {y : Stepping × β} (h : KeepsDone a y.1) :
    KeepsDoneStepM a (Pure.pure (ForInStep.yield y) : Id _) := by sorry

theorem kdStepM_done_var {β : Type} {a : Stepping} {y : Stepping × β} (h : KeepsDone a y.1) :
    KeepsDoneStepM a (Pure.pure (ForInStep.done y) : Id _) := by sorry

theorem kdStep_bind {a : Stepping} {m : Id Stepping} {k : Stepping → Id (ForInStep Stepping)}
    (hm : KeepsDone a m) (hk : ∀ y, KeepsDone a y → KeepsDoneStep a (k y)) :
    KeepsDoneStep a (m >>= k : Id (ForInStep Stepping)) := by sorry

theorem kdStep_yield {a y : Stepping} (h : KeepsDone a y) :
    KeepsDoneStep a (Pure.pure (ForInStep.yield y) : Id _) := by sorry

theorem kdStep_done {a y : Stepping} (h : KeepsDone a y) : KeepsDoneStep a (Pure.pure (ForInStep.done y) : Id _) := by sorry

theorem kdStep_ite {a : Stepping} {x y : Id (ForInStep Stepping)} {c : Prop} [Decidable c] (hx : KeepsDoneStep a x)
    (hy : KeepsDoneStep a y) : KeepsDoneStep a (if c then x else y) := by sorry

theorem optKd_forIn {α β : Type} {a : Stepping} {init : Option (Bool × Stepping) × β} {l : List α}
    {f : α → Option (Bool × Stepping) × β → Id (ForInStep (Option (Bool × Stepping) × β))}
    (h0 : OptKeepsDone a init.1)
    (hf : ∀ x ∈ l, ∀ y : Option (Bool × Stepping) × β, OptKeepsDone a y.1 → OptKeepsDoneStep a (f x y)) :
    OptKeepsDone a (Id.run (forIn l init f)).1 := by sorry

theorem kdP_bind_early {β : Type} {a : Stepping} {m : Id (Option (Bool × Stepping) × β)}
    {k : Option (Bool × Stepping) × β → Id (Bool × Stepping)} (hm : OptKeepsDone a (Id.run m).1)
    (hk : ∀ y : Option (Bool × Stepping) × β, OptKeepsDone a y.1 → KeepsDoneP a (k y)) :
    KeepsDoneP a (m >>= k : Id (Bool × Stepping)) := by sorry

theorem optKdStep_done {β : Type} {a x : Stepping} {b : Bool} {c : β} (h : KeepsDone a x) :
    OptKeepsDoneStep a (Pure.pure (ForInStep.done (some (b, x), c)) : Id _) := by sorry

theorem optKdStep_yield_none {β : Type} {a : Stepping} {c : β} :
    OptKeepsDoneStep a (Pure.pure (ForInStep.yield (none, c)) : Id _) := by sorry

theorem optKdStep_yield_same {β : Type} {a : Stepping} {o : Option (Bool × Stepping)} {c : β}
    (h : OptKeepsDone a o) : OptKeepsDoneStep a (Pure.pure (ForInStep.yield (o, c)) : Id _) := by sorry

theorem optKd_some {a : Stepping} {o : Option (Bool × Stepping)} {r : Bool × Stepping} (h : OptKeepsDone a o)
    (hr : o = some r) : KeepsDoneP a (Pure.pure r : Id (Bool × Stepping)) := by sorry

theorem optKd_none {a : Stepping} : OptKeepsDone a none := by sorry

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
  if pred == some ``_root_.ProgressLine.Workflow.DoneOnly.TaskOK then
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
        | (refine TaskOK.congr (KeepsDone.task ?_ _) rfl rfl)
        | (refine TaskOK.notDone (KeepsDone.task ?_ _) rfl (by dsimp only; decide))
        | (refine TaskOK.doneState (KeepsDone.task ?_ _) ?_)))
      return
    throwError "kd_step: no closer for {T}"
  if pred == some ``_root_.ProgressLine.Workflow.EnterOK then
    let T := tgt.appArg!.consumeMData
    let hd := T.getAppFn.constName?
    if hd == some ``List.getD then
      evalTactic (← `(tactic| first
        | refine EnterOK.fresh ?_ ?_ _
        | exact EnterOK.fresh_ref (by assumption) _))
      return
    if hd == some ``Workflow.Task.mk then
      evalTactic (← `(tactic| first
        | (refine EnterOK.congr (EnterOK.fresh ?_ ?_ _) rfl rfl)
        | (refine EnterOK.notDone (EnterOK.fresh ?_ ?_ _) rfl (by dsimp only; decide))
        | (refine EnterOK.congr (EnterOK.fresh_ref (by assumption) _) rfl rfl)
        | (refine EnterOK.notDone (EnterOK.fresh_ref (by assumption) _) rfl (by dsimp only; decide))))
      return
    throwError "kd_step: no closer for {T}"
  unless pred == some ``_root_.ProgressLine.Workflow.KeepsDone || pred == some ``_root_.ProgressLine.Workflow.KeepsDoneP ||
      pred == some ``_root_.ProgressLine.Workflow.KeepsDoneStep || pred == some ``_root_.ProgressLine.Workflow.KeepsDoneStepM ||
      pred == some ``_root_.ProgressLine.Workflow.OptKeepsDone || pred == some ``_root_.ProgressLine.Workflow.OptKeepsDoneStep do
    throwError "kd_step: no step for the goal {tgt}"
  let x := tgt.appArg!.consumeMData
  if x.isFVar then
    evalTactic (← `(tactic| assumption))
    return
  if pred == some ``_root_.ProgressLine.Workflow.KeepsDone && tgt.appFn!.appArg!.consumeMData == x then
    evalTactic (← `(tactic| exact KeepsDone.refl _ (by assumption)))
    return
  if x.isLet then
    evalTactic (← `(tactic| dsimp only))
    return
  if pred == some ``_root_.ProgressLine.Workflow.OptKeepsDone then
    evalTactic (← `(tactic| first | exact optKd_none | apply optKd_forIn))
    return
  if pred == some ``_root_.ProgressLine.Workflow.KeepsDoneStepM then
    let hd := x.getAppFn.constName?
    let y := if hd == some ``Pure.pure then x.appArg! else x
    match y.getAppFn.constName? with
    | some ``ForInStep.done =>
      evalTactic (← `(tactic| first | (apply kdStepM_done_var; assumption) | apply kdStepM_done))
    | some ``ForInStep.yield =>
      evalTactic (← `(tactic| first | (apply kdStepM_yield_var; assumption) | apply kdStepM_yield))
    | _ => evalTactic (← `(tactic| split))
    return
  if pred == some ``_root_.ProgressLine.Workflow.OptKeepsDoneStep then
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
      if pred == some ``_root_.ProgressLine.Workflow.KeepsDone then `(tactic| first | split | apply kd_ite)
      else if pred == some ``_root_.ProgressLine.Workflow.KeepsDoneP then `(tactic| first | split | apply kdP_ite)
      else if pred == some ``_root_.ProgressLine.Workflow.KeepsDoneStep then `(tactic| first | split | apply kdStep_ite)
      else `(tactic| split)
    | some ``dite => `(tactic| split)
    | some c =>
      if isMatcherCore env c then `(tactic| split)
      else if c == ``Bind.bind then
        if pred == some ``_root_.ProgressLine.Workflow.KeepsDoneP then `(tactic| first | apply kdP_bind | apply kdP_bind_early)
        else if pred == some ``_root_.ProgressLine.Workflow.KeepsDoneStep then `(tactic| apply kdStep_bind)
        else `(tactic| first | apply kd_bind | apply kd_bind_fst)
      else if c == ``ForIn.forIn then `(tactic| first | apply kd_forIn | apply kd_forIn_range)
      else if c == ``Prod.fst then
        if x.appArg!.isFVar then `(tactic| assumption)
        else if x.appArg!.isAppOf ``Prod.mk then `(tactic| dsimp only)
        else `(tactic| apply kd_forIn_fst)
      else if c == ``Id.run then
        if pred == some ``_root_.ProgressLine.Workflow.KeepsDoneP then `(tactic| apply kdP_run) else `(tactic| apply kd_run)
      else if c == ``Pure.pure then
        if pred == some ``_root_.ProgressLine.Workflow.KeepsDoneStep then
          match x.appArg!.getAppFn.constName? with
          | some ``ForInStep.yield => `(tactic| apply kdStep_yield)
          | _ => `(tactic| apply kdStep_done)
        else if pred == some ``_root_.ProgressLine.Workflow.KeepsDoneP then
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
          let lemma := mkIdent (Name.str `_root_.ProgressLine.Workflow.KeepsDone c'.componentsRev.head!.toString)
          `(tactic| (show KeepsDoneP _ _; apply $lemma))
        | none => throwError "kd_step: no step for {x}"
      else if c == ``Workflow.Stepping.mk then
        `(tactic| first
          | refine KeepsDone.mk ?_ rfl rfl rfl
          | refine KeepsDone.put ?_ rfl rfl rfl ?_
          | exact KeepsDone.mk (KeepsDone.refl _ (by assumption)) rfl rfl rfl
          | refine KeepsDone.put (KeepsDone.refl _ (by assumption)) rfl rfl rfl ?_)
      else do
        let lemma := mkIdent (Name.str `_root_.ProgressLine.Workflow.KeepsDone c.componentsRev.head!.toString)
        `(tactic| apply $lemma)
    | none => throwError "kd_step: no step for {x}" : TacticM (TSyntax `tactic))
  evalTactic t

/-! ### The functions of the copy, through their bodies -/

theorem KeepsDone.mootAgentTask {a x : Stepping} {task : String} {by_ : Core.Withdrawal} (h : KeepsDone a x) :
    KeepsDone a (mootAgentTask x task by_) := by sorry

theorem KeepsDone.tellInputHead {a x : Stepping} {input source verdict head : String} (h : KeepsDone a x) :
    KeepsDone a (tellInputHead x input source verdict head) := by sorry

theorem KeepsDone.queueAttestationRead {a x : Stepping} {s' : State} {t : Task} (h : KeepsDone a x) :
    KeepsDone a (queueAttestationRead x s' t) := by sorry

theorem KeepsDone.waitAttestation {a x : Stepping} {ti : Nat} (h : KeepsDone a x) :
    KeepsDone a (waitAttestation x ti) := by sorry

theorem KeepsDone.rejoinAttester {a x : Stepping} {ti : Nat} (h : KeepsDone a x) :
    KeepsDone a (rejoinAttester x ti) := by sorry

theorem KeepsDone.joinCarried {a x : Stepping} (h : KeepsDone a x) : KeepsDone a (joinCarried x) := by sorry

theorem KeepsDone.endOverRuns {a x : Stepping} {starting : Option StartPlace} (h : KeepsDone a x) :
    KeepsDone a (endOverRuns x starting) := by sorry

theorem KeepsDone.tellPullRequestAtAnotherHead {a x : Stepping} {t : Task} {c : String} {pr : PullRequest}
    (h : KeepsDone a x) : KeepsDone a (tellPullRequestAtAnotherHead x t c pr) := by sorry

theorem KeepsDone.tellStuckMergeState {a x : Stepping} {t : Task} {row : Row} {r : Round} (h : KeepsDone a x) :
    KeepsDone a (tellStuckMergeState x t row r) := by sorry

theorem KeepsDone.openRound {a x : Stepping} {ti : Nat} {w : StepRecord} (h : KeepsDone a x) :
    KeepsDone a (openRound x ti w) := by sorry

theorem KeepsDone.stuckRound {a x : Stepping} {t : Task} {row : Row} {before r : Round} (h : KeepsDone a x) :
    KeepsDone a (stuckRound x t row before r) := by sorry

theorem KeepsDone.holdRetro {a x : Stepping} {ti : Nat} {t : Task} {hold : RetroHold} {n : Notice}
    (h : KeepsDone a x) (ht : TaskOK a.s ti t) : KeepsDone a (holdRetro x ti t hold n) := by sorry

theorem KeepsDone.awaitChildren {a x : Stepping} {ti : Nat} {t : Task} {mb : Bool} {c : Handoff} {n : Notice}
    (h : KeepsDone a x) (ht : TaskOK a.s ti t) : KeepsDone a (awaitChildren x ti t mb c n) := by sorry

theorem KeepsDone.holdsStart {a x : Stepping} {t : Task} {mb : Bool} {c : Handoff} {n : Notice}
    (h : KeepsDone a x) (ht : EnterOK a t) : KeepsDoneP a (holdsStart x t mb c n) := by sorry

theorem KeepsDone.takeMerge {a x : Stepping} {t : Task} {step : LineStep} {claim : String} {n : Notice}
    (h : KeepsDone a x) (ht : EnterOK a t) : KeepsDone a (takeMerge x t step claim n) := by sorry

theorem KeepsDone.waitAgent {a x : Stepping} {t : Task} {step : LineStep} {start : Owe} {since : Core.Time}
    (h : KeepsDone a x) (ht : EnterOK a t) : KeepsDone a (waitAgent x t step start since) := by sorry

theorem KeepsDone.enterReady {a x : Stepping} {t : Task} {step : LineStep} {claim reason : String}
    {movedBack fromAgent : Bool} {carried : Handoff} {ended : Notice} {failed : FailedInput} (h : KeepsDone a x)
    (ht : EnterOK a t) : KeepsDone a (enterReady x t step claim movedBack carried reason ended fromAgent failed) := by sorry

theorem KeepsDone.enter {a x : Stepping} {t : Task} {movedBack : Bool} {carried : Handoff} {reason : String}
    {ended : Notice} (h : KeepsDone a x) (ht : EnterOK a t) : KeepsDone a (enter x t movedBack carried reason ended) := by sorry

/-- Rule 2's run end writes no task: it withdraws owed tasks, ends a run and drops it from the open runs. -/
theorem KeepsDone.endMergeRun {a x : Stepping} {r : OpenRun} (h : KeepsDone a x) : KeepsDone a (endMergeRun x r) := by sorry

/-- Rule 2 at a task's merge makes no task done: the run end and the merger's tell write no task, and the merger's
start is an entry of the task where it stands (`KeepsDone.enter`), read fresh by its id (`EnterOK`). -/
theorem KeepsDone.atMergePull {a x : Stepping} {t : Task} {pr : PullRequest} (h : KeepsDone a x) (ht : EnterOK a t) :
    KeepsDone a (atMergePull x t pr) := by sorry

theorem kd_foldl {α : Type} {a init : Stepping} {l : List α} {f : Stepping → α → Stepping}
    (h0 : KeepsDone a init) (hf : ∀ y t, KeepsDone a y → KeepsDone a (f y t)) : KeepsDone a (l.foldl f init) := by sorry

/-- The gate's half of the walk: one pass of the settle's finish makes done only a task whose attestation is complete
(`SettleAttest.finishPass_eq`), so every attester reading it holds a pass for it (`attested_of_taskAttested`). -/
theorem KeepsDone.finishPass {a x : Stepping} (h : KeepsDone a x) : KeepsDone a (finishPass x) := by sorry

theorem KeepsDone.finishRounds {a : Stepping} :
    ∀ {n : Nat} {x : Stepping}, KeepsDone a x → KeepsDone a (finishRounds n x)
  := by sorry

theorem KeepsDone.finishAttested {a x : Stepping} (h : KeepsDone a x) : KeepsDone a (finishAttested x) := by sorry

theorem KeepsDone.mergeAttested {a x : Stepping} {ti : Nat} (h : KeepsDone a x) :
    KeepsDoneP a (mergeAttested x ti) := by sorry

theorem getD_default_of_le {l : List Task} {i : Nat} (h : l.length ≤ i) : l.getD i default = default := by sorry

theorem passRecorded_shape (st : Stepping) (ti : Nat) :
    shape (SettleFrame.passRecorded st ti).1 = shape (st.s.tasks.getD ti default) := by sorry

/-- `passAttested`'s second part, through its closed form (`SettleFrame.passGate_eq`): it writes only its task, of
the shape and state of the task it is given, and calls the merge's gate and `waitAttestation`. The merge's result
stays named, so that the unifier does not reduce it. -/
theorem KeepsDone.passGate {a x : Stepping} {j : Nat} {ls : Bool} {t : Task} {ch : Bool} (h : KeepsDone a x)
    (ht : TaskOK a.s j t) : KeepsDone a (SettleFrame.passGate x j ls t ch).2 := by sorry

theorem KeepsDone.passAttested {a x : Stepping} {ti : Nat} (h : KeepsDone a x) :
    KeepsDoneP a (passAttested x ti) := by sorry

theorem KeepsDone.moveOn {a x : Stepping} {ti : Nat} {c : Handoff} {n : Notice} {w : StepRecord}
    (h : KeepsDone a x) : KeepsDone a (moveOn x ti c n w) := by sorry

/-- A review entered again: its task written with its wait ended, then entered. -/
theorem KeepsDone.reenterReview {a x : Stepping} {ti : Nat} (h : KeepsDone a x) :
    KeepsDone a (reenterReview x ti) := by sorry

/-- One failed input's return: its task written running at its last implementation step, then entered. -/
theorem KeepsDone.returnInputStep {a p : Stepping} {t : Task} {row : Row} {carried : Handoff} {id : String}
    (h : KeepsDone a p) : KeepsDone a (returnInputStep p t row carried id) := by sorry

/-- The settle's return of a task: written running at its last implementation step, then entered. -/
theorem KeepsDone.returnMoved {a p : Stepping} {id : String} {why : FailedInput} (h : KeepsDone a p) :
    KeepsDone a (returnMoved p id why) := by sorry

/-- The settle's last pass returns or rejoins tasks, and makes none done. -/
theorem KeepsDone.returnLacking {a x : Stepping} (h : KeepsDone a x) : KeepsDone a (returnLacking x) := by sorry

/-- The return of attested work, through its trace (`returnAttested_input_trace`, `ProofsReturn.lean`). -/
theorem KeepsDone.returnAttested {a x : Stepping} {ti : Nat} {c : Handoff} (h : KeepsDone a x) :
    KeepsDoneP a (returnAttested x ti c) := by sorry

theorem KeepsDone.returnWork {a x : Stepping} {ti : Nat} {rt : Int64} {c : Handoff} {reason : String}
    {n : Notice} {w : StepRecord} (h : KeepsDone a x) (hti : ti < x.s.tasks.length) :
    KeepsDone a (returnWork x ti rt c reason n w) := by sorry

theorem KeepsDone.releaseHeldRetro {a x : Stepping} (h : KeepsDone a x) : KeepsDone a (releaseHeldRetro x) := by sorry

theorem KeepsDone.settlePass {a x : Stepping} (h : KeepsDone a x) : KeepsDone a (settlePass x) := by sorry

/-- The settle of the attestations, its pass repeated until a pass changes nothing, makes a task done only through the
gate, as each pass does. -/
theorem KeepsDone.settleAttestations {a x : Stepping} (h : KeepsDone a x) :
    KeepsDone a (settleAttestations x) := by sorry

theorem KeepsDone.tellLateReview {a x : Stepping} {ti : Nat} {entry : Int64} {c : Handoff} {row : Row}
    (h : KeepsDone a x) : KeepsDone a (tellLateReview x ti entry c row) := by sorry

theorem KeepsDone.mergerCompleted {a x : Stepping} {r : Report} {entry : Run} (h : KeepsDone a x) :
    KeepsDone a (mergerCompleted x r entry) := by sorry

end Workflow

end ProgressLine
