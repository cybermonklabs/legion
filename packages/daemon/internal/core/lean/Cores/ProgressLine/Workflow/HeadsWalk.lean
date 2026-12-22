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
    HeadOK a i T' := by sorry

end HeadsWalk

open HeadsWalk

/-- `b` keeps `a`'s task count and each task's id and passed head. -/
def KeepsHeads (a b : Stepping) : Prop :=
  (a.s.tasks.map (·.id)).Nodup ∧ b.s.tasks.length = a.s.tasks.length ∧ ∀ i, HeadOK a.s i (b.s.tasks.getD i default)

/-- A task the stepping from `a` enters: `a`'s task of its id in id and passed head. -/
abbrev EnterHeadOK (a : Stepping) (t : Task) : Prop := HeadOK a.s (taskIndex a.s.tasks t.id).1 t

theorem KeepsHeads.refl (a : Stepping) (hN : (a.s.tasks.map (·.id)).Nodup) : KeepsHeads a a := by sorry

theorem KeepsHeads.task {a b : Stepping} (h : KeepsHeads a b) (i : Nat) : HeadOK a.s i (b.s.tasks.getD i default) := by sorry

theorem KeepsHeads.head {a b : Stepping} (h : KeepsHeads a b) (i : Nat) :
    (b.s.tasks.getD i default).passedHead = (a.s.tasks.getD i default).passedHead := by sorry

theorem KeepsHeads.ids {a b : Stepping} (h : KeepsHeads a b) : b.s.tasks.map (·.id) = a.s.tasks.map (·.id) := by sorry

theorem KeepsHeads.heads {a b : Stepping} (h : KeepsHeads a b) :
    b.s.tasks.map (·.passedHead) = a.s.tasks.map (·.passedHead) := by sorry

theorem KeepsHeads.index {a b : Stepping} (h : KeepsHeads a b) (id : String) :
    taskIndex b.s.tasks id = taskIndex a.s.tasks id := by sorry

theorem KeepsHeads.nodup {a b : Stepping} (h : KeepsHeads a b) : (b.s.tasks.map (·.id)).Nodup := by sorry

theorem KeepsHeads.trans {a b c : Stepping} (h1 : KeepsHeads a b) (h2 : KeepsHeads b c) : KeepsHeads a c := by sorry

/-- A record update that keeps the tasks. -/
theorem KeepsHeads.mk {a x : Stepping} {S : State} {E : List Effect} {t : Core.Time} (h : KeepsHeads a x)
    (ht : S.tasks = x.s.tasks) : KeepsHeads a { s := S, effects := E, «at» := t } := by sorry

/-- A record update that writes one task `HeadOK` holds of. -/
theorem KeepsHeads.put {a x : Stepping} {S : State} {E : List Effect} {t : Core.Time} {i : Nat} {T : Task}
    (h : KeepsHeads a x) (ht : S.tasks = putTask x.s.tasks i T) (hT : HeadOK a.s i T) :
    KeepsHeads a { s := S, effects := E, «at» := t } := by sorry

theorem KeepsHeads.fresh_id {a x : Stepping} (h : KeepsHeads a x) (id : String) :
    EnterHeadOK a (x.s.tasks.getD (taskIndex x.s.tasks id).1 default) := by sorry

theorem KeepsHeads.fresh_at {a x : Stepping} (h : KeepsHeads a x) {ti : Nat} (hti : ti < x.s.tasks.length) :
    EnterHeadOK a (x.s.tasks.getD ti default) := by sorry

theorem EnterHeadOK.congr {a : Stepping} {t t' : Task} (ht : EnterHeadOK a t) (hsh : hshape t' = hshape t) :
    EnterHeadOK a t' := by sorry

theorem EnterHeadOK.fresh {a y z : Stepping} (hy : KeepsHeads a y) (hz : KeepsHeads a z) (id : String) :
    EnterHeadOK a (y.s.tasks.getD (taskIndex z.s.tasks id).1 default) := by sorry

theorem EnterHeadOK.fresh_ref {s : State} {E : List Effect} {t : Core.Time} (hN : (s.tasks.map (·.id)).Nodup)
    (id : String) : EnterHeadOK { s, effects := E, «at» := t } (s.tasks.getD (taskIndex s.tasks id).1 default) := by sorry

/-! ### The functions that keep the tasks -/

theorem KeepsHeads.emit {a x : Stepping} {f : Effect} (h : KeepsHeads a x) : KeepsHeads a (emit x f).2 := by sorry

theorem KeepsHeads.spend {a x : Stepping} {r : Report} (h : KeepsHeads a x) : KeepsHeads a (spend x r) := by sorry

theorem KeepsHeads.owe {a x : Stepping} {k : EffectKind} {o : Owe} (h : KeepsHeads a x) : KeepsHeads a (owe x k o) := by sorry

theorem KeepsHeads.mootOwed {a x : Stepping} {m : Owed → Bool} {by_ : Core.Withdrawal} (h : KeepsHeads a x) :
    KeepsHeads a (mootOwed x m by_) := by sorry

theorem KeepsHeads.closeOwed {a x : Stepping} {m : Owed → Bool} {outcome : Core.Outcome} (h : KeepsHeads a x) :
    KeepsHeads a (closeOwed x m outcome) := by sorry

theorem KeepsHeads.tellEnded {a x : Stepping} {n : Notice} (h : KeepsHeads a x) : KeepsHeads a (tellEnded x n) := by sorry

theorem KeepsHeads.forgetRunningAgent {a x : Stepping} {task : String} (h : KeepsHeads a x) :
    KeepsHeads a (forgetRunningAgent x task) := by sorry

theorem KeepsHeads.rememberRunningAgent {a x : Stepping} {t : Task} {step : LineStep} {claim : String}
    (h : KeepsHeads a x) : KeepsHeads a (rememberRunningAgent x t step claim) := by sorry

theorem KeepsHeads.rememberHeldRetroAgent {a x : Stepping} {task : String} (h : KeepsHeads a x) :
    KeepsHeads a (rememberHeldRetroAgent x task) := by sorry

theorem KeepsHeads.removeAgentWait {a x : Stepping} {i : Nat} (h : KeepsHeads a x) :
    KeepsHeads a (removeAgentWait x i) := by sorry

theorem KeepsHeads.mootAgentWait {a x : Stepping} {i : Nat} {by_ : Core.Withdrawal} (h : KeepsHeads a x) :
    KeepsHeads a (mootAgentWait x i by_) := by sorry

theorem KeepsHeads.setAgentWaitFailure {a x : Stepping} {episode : Core.EffectID} {failed : FailedInput}
    (h : KeepsHeads a x) : KeepsHeads a (setAgentWaitFailure x episode failed) := by sorry

theorem KeepsHeads.markAgentWait {a q : Stepping} {from_ : Nat} {id : String} {why : FailedInput}
    (h : KeepsHeads a q) : KeepsHeads a (markAgentWait q from_ id why) := by sorry

theorem KeepsHeads.oweFailedFrom {a x : Stepping} {«from» : Nat} {id : String} {why : FailedInput}
    (h : KeepsHeads a x) : KeepsHeads a { x with effects := oweFailedFrom x.effects «from» id why } := by sorry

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
    KeepsHeads a (if c then x else y) := by sorry

theorem kh_bind {a : Stepping} {m : Id Stepping} {k : Stepping → Id Stepping} (hm : KeepsHeads a m)
    (hk : ∀ y, KeepsHeads a y → KeepsHeads a (k y)) : KeepsHeads a (m >>= k) := by sorry

theorem khP_bind {a : Stepping} {m : Id Stepping} {k : Stepping → Id (Bool × Stepping)} (hm : KeepsHeads a m)
    (hk : ∀ y, KeepsHeads a y → KeepsHeadsP a (k y)) : KeepsHeadsP a (m >>= k : Id (Bool × Stepping)) := by sorry

theorem kh_pure {a x : Stepping} (h : KeepsHeads a x) : KeepsHeads a (Pure.pure x : Id Stepping) := by sorry

theorem kh_run {a : Stepping} {x : Id Stepping} (h : KeepsHeads a x) : KeepsHeads a (Id.run x) := by sorry

theorem khP_run {a : Stepping} {x : Id (Bool × Stepping)} (h : KeepsHeadsP a x) : KeepsHeadsP a (Id.run x) := by sorry

theorem khP_pure {a x : Stepping} {b : Bool} (h : KeepsHeads a x) :
    KeepsHeadsP a (Pure.pure (b, x) : Id (Bool × Stepping)) := by sorry

theorem khP_mk {a x : Stepping} {b : Bool} (h : KeepsHeads a x) : KeepsHeadsP a (b, x) := by sorry

theorem khP_ite {a : Stepping} {x y : Id (Bool × Stepping)} {c : Prop} [Decidable c] (hx : KeepsHeadsP a x)
    (hy : KeepsHeadsP a y) : KeepsHeadsP a (if c then x else y) := by sorry

theorem kh_forIn {α : Type} {a init : Stepping} {l : List α} {f : α → Stepping → Id (ForInStep Stepping)}
    (h0 : KeepsHeads a init) (hf : ∀ x ∈ l, ∀ y, KeepsHeads a y → KeepsHeadsStep a (f x y)) :
    KeepsHeads a (forIn l init f) := by sorry

theorem kh_forIn_range {a init : Stepping} {n : Nat} {f : Nat → Stepping → Id (ForInStep Stepping)}
    (h0 : KeepsHeads a init) (hf : ∀ x, ∀ y, KeepsHeads a y → KeepsHeadsStep a (f x y)) :
    KeepsHeads a (forIn [:n] init f) := by sorry

theorem kh_forIn_fst {α β : Type} {a : Stepping} {init : Stepping × β} {l : List α}
    {f : α → Stepping × β → Id (ForInStep (Stepping × β))} (h0 : KeepsHeads a init.1)
    (hf : ∀ x ∈ l, ∀ y : Stepping × β, KeepsHeads a y.1 → KeepsHeadsStepM a (f x y)) :
    KeepsHeads a (Id.run (forIn l init f)).1 := by sorry

theorem kh_bind_fst {β : Type} {a : Stepping} {m : Id (Stepping × β)} {k : Stepping × β → Id Stepping}
    (hm : KeepsHeads a (Id.run m).1) (hk : ∀ y : Stepping × β, KeepsHeads a y.1 → KeepsHeads a (k y)) :
    KeepsHeads a (m >>= k : Id Stepping) := by sorry

theorem khStepM_yield {β : Type} {a x : Stepping} {b : β} (h : KeepsHeads a x) :
    KeepsHeadsStepM a (Pure.pure (ForInStep.yield ⟨x, b⟩) : Id _) := by sorry

theorem khStepM_done {β : Type} {a x : Stepping} {b : β} (h : KeepsHeads a x) :
    KeepsHeadsStepM a (Pure.pure (ForInStep.done ⟨x, b⟩) : Id _) := by sorry

theorem khStepM_yield_var {β : Type} {a : Stepping} {y : Stepping × β} (h : KeepsHeads a y.1) :
    KeepsHeadsStepM a (Pure.pure (ForInStep.yield y) : Id _) := by sorry

theorem khStepM_done_var {β : Type} {a : Stepping} {y : Stepping × β} (h : KeepsHeads a y.1) :
    KeepsHeadsStepM a (Pure.pure (ForInStep.done y) : Id _) := by sorry

theorem khStep_bind {a : Stepping} {m : Id Stepping} {k : Stepping → Id (ForInStep Stepping)}
    (hm : KeepsHeads a m) (hk : ∀ y, KeepsHeads a y → KeepsHeadsStep a (k y)) :
    KeepsHeadsStep a (m >>= k : Id (ForInStep Stepping)) := by sorry

theorem khStep_yield {a y : Stepping} (h : KeepsHeads a y) :
    KeepsHeadsStep a (Pure.pure (ForInStep.yield y) : Id _) := by sorry

theorem khStep_done {a y : Stepping} (h : KeepsHeads a y) :
    KeepsHeadsStep a (Pure.pure (ForInStep.done y) : Id _) := by sorry

theorem khStep_ite {a : Stepping} {x y : Id (ForInStep Stepping)} {c : Prop} [Decidable c]
    (hx : KeepsHeadsStep a x) (hy : KeepsHeadsStep a y) : KeepsHeadsStep a (if c then x else y) := by sorry

theorem optKh_forIn {α β : Type} {a : Stepping} {init : Option (Bool × Stepping) × β} {l : List α}
    {f : α → Option (Bool × Stepping) × β → Id (ForInStep (Option (Bool × Stepping) × β))}
    (h0 : OptKeepsHeads a init.1)
    (hf : ∀ x ∈ l, ∀ y : Option (Bool × Stepping) × β, OptKeepsHeads a y.1 → OptKeepsHeadsStep a (f x y)) :
    OptKeepsHeads a (Id.run (forIn l init f)).1 := by sorry

theorem khP_bind_early {β : Type} {a : Stepping} {m : Id (Option (Bool × Stepping) × β)}
    {k : Option (Bool × Stepping) × β → Id (Bool × Stepping)} (hm : OptKeepsHeads a (Id.run m).1)
    (hk : ∀ y : Option (Bool × Stepping) × β, OptKeepsHeads a y.1 → KeepsHeadsP a (k y)) :
    KeepsHeadsP a (m >>= k : Id (Bool × Stepping)) := by sorry

theorem optKhStep_done {β : Type} {a x : Stepping} {b : Bool} {c : β} (h : KeepsHeads a x) :
    OptKeepsHeadsStep a (Pure.pure (ForInStep.done (some (b, x), c)) : Id _) := by sorry

theorem optKhStep_yield_none {β : Type} {a : Stepping} {c : β} :
    OptKeepsHeadsStep a (Pure.pure (ForInStep.yield (none, c)) : Id _) := by sorry

theorem optKhStep_yield_same {β : Type} {a : Stepping} {o : Option (Bool × Stepping)} {c : β}
    (h : OptKeepsHeads a o) : OptKeepsHeadsStep a (Pure.pure (ForInStep.yield (o, c)) : Id _) := by sorry

theorem optKh_some {a : Stepping} {o : Option (Bool × Stepping)} {r : Bool × Stepping} (h : OptKeepsHeads a o)
    (hr : o = some r) : KeepsHeadsP a (Pure.pure r : Id (Bool × Stepping)) := by sorry

theorem optKh_none {a : Stepping} : OptKeepsHeads a none := by sorry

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
    KeepsHeads a (mootAgentTask x task by_) := by sorry

theorem KeepsHeads.tellInputHead {a x : Stepping} {input source verdict head : String} (h : KeepsHeads a x) :
    KeepsHeads a (tellInputHead x input source verdict head) := by sorry

theorem KeepsHeads.queueAttestationRead {a x : Stepping} {s' : State} {t : Task} (h : KeepsHeads a x) :
    KeepsHeads a (queueAttestationRead x s' t) := by sorry

theorem KeepsHeads.waitAttestation {a x : Stepping} {ti : Nat} (h : KeepsHeads a x) :
    KeepsHeads a (waitAttestation x ti) := by sorry

theorem KeepsHeads.rejoinAttester {a x : Stepping} {ti : Nat} (h : KeepsHeads a x) :
    KeepsHeads a (rejoinAttester x ti) := by sorry

theorem KeepsHeads.joinCarried {a x : Stepping} (h : KeepsHeads a x) : KeepsHeads a (joinCarried x) := by sorry

theorem KeepsHeads.endOverRuns {a x : Stepping} {starting : Option StartPlace} (h : KeepsHeads a x) :
    KeepsHeads a (endOverRuns x starting) := by sorry

theorem KeepsHeads.holdRetro {a x : Stepping} {ti : Nat} {t : Task} {hold : RetroHold} {n : Notice}
    (h : KeepsHeads a x) (ht : HeadOK a.s ti t) : KeepsHeads a (holdRetro x ti t hold n) := by sorry

theorem KeepsHeads.awaitChildren {a x : Stepping} {ti : Nat} {t : Task} {mb : Bool} {c : Handoff} {n : Notice}
    (h : KeepsHeads a x) (ht : HeadOK a.s ti t) : KeepsHeads a (awaitChildren x ti t mb c n) := by sorry

theorem KeepsHeads.holdsStart {a x : Stepping} {t : Task} {mb : Bool} {c : Handoff} {n : Notice}
    (h : KeepsHeads a x) (ht : EnterHeadOK a t) : KeepsHeadsP a (holdsStart x t mb c n) := by sorry

theorem KeepsHeads.takeMerge {a x : Stepping} {t : Task} {step : LineStep} {claim : String} {n : Notice}
    (h : KeepsHeads a x) (ht : EnterHeadOK a t) : KeepsHeads a (takeMerge x t step claim n) := by sorry

theorem KeepsHeads.waitAgent {a x : Stepping} {t : Task} {step : LineStep} {start : Owe} {since : Core.Time}
    (h : KeepsHeads a x) (ht : EnterHeadOK a t) : KeepsHeads a (waitAgent x t step start since) := by sorry

theorem KeepsHeads.enterReady {a x : Stepping} {t : Task} {step : LineStep} {claim reason : String}
    {movedBack fromAgent : Bool} {carried : Handoff} {ended : Notice} {failed : FailedInput} (h : KeepsHeads a x)
    (ht : EnterHeadOK a t) :
    KeepsHeads a (enterReady x t step claim movedBack carried reason ended fromAgent failed) := by sorry

theorem KeepsHeads.enter {a x : Stepping} {t : Task} {movedBack : Bool} {carried : Handoff} {reason : String}
    {ended : Notice} (h : KeepsHeads a x) (ht : EnterHeadOK a t) :
    KeepsHeads a (enter x t movedBack carried reason ended) := by sorry

/-- The settle's return of a task: written running at its last implementation step, then entered. -/
theorem KeepsHeads.returnMoved {a p : Stepping} {id : String} {why : FailedInput} (h : KeepsHeads a p) :
    KeepsHeads a (returnMoved p id why) := by sorry

/-- The settle's last pass returns or rejoins tasks: a return keeps the passed head. -/
theorem KeepsHeads.returnLacking {a x : Stepping} (h : KeepsHeads a x) : KeepsHeads a (returnLacking x) := by sorry

theorem KeepsHeads.releaseHeldRetro {a x : Stepping} (h : KeepsHeads a x) : KeepsHeads a (releaseHeldRetro x) := by sorry

theorem kh_foldl {α : Type} {a init : Stepping} {l : List α} {f : Stepping → α → Stepping}
    (h0 : KeepsHeads a init) (hf : ∀ y t, KeepsHeads a y → KeepsHeads a (f y t)) :
    KeepsHeads a (l.foldl f init) := by sorry

/-- The rerun of the done attesters rejoins tasks, each keeping its passed head. -/
theorem KeepsHeads.rerunDone {a x : Stepping} (h : KeepsHeads a x) : KeepsHeads a (rerunDone x) := by sorry

/-! ### The finish, the gate and a move from a wait for attestation -/

theorem KeepsHeads.finishPass {a x : Stepping} (h : KeepsHeads a x) : KeepsHeads a (finishPass x) := by sorry

theorem KeepsHeads.finishRounds {a : Stepping} :
    ∀ {n : Nat} {x : Stepping}, KeepsHeads a x → KeepsHeads a (finishRounds n x)
  := by sorry

theorem KeepsHeads.finishAttested {a x : Stepping} (h : KeepsHeads a x) : KeepsHeads a (finishAttested x) := by sorry

/-- The merge's gate: the finish, then the read of its task where that task is not on main
(`SettleAttest.mergeAttested_reads`). -/
theorem KeepsHeads.mergeAttested {a x : Stepping} {ti : Nat} (h : KeepsHeads a x) :
    KeepsHeadsP a (mergeAttested x ti) := by sorry

/-- The pass `passAttested` records of a task that waits for its attestation writes no passed head. -/
theorem passRecorded_hshape (st : Stepping) (ti : Nat) (hw : (st.s.tasks.getD ti default).wait = WaitAttestation) :
    hshape (SettleFrame.passRecorded st ti).1 = hshape (st.s.tasks.getD ti default) := by sorry

theorem KeepsHeads.passGate {a x : Stepping} {j : Nat} {ls : Bool} {t : Task} {ch : Bool} (h : KeepsHeads a x)
    (ht : HeadOK a.s j t) : KeepsHeads a (SettleFrame.passGate x j ls t ch).2 := by sorry

/-- `passAttested` of a task that waits for its attestation. -/
theorem KeepsHeads.passAttested {a x : Stepping} {ti : Nat} (h : KeepsHeads a x)
    (hw : (x.s.tasks.getD ti default).wait = WaitAttestation) : KeepsHeadsP a (passAttested x ti) := by sorry

/-- A move on of a task that waits for its attestation, as the settle's pass moves every task it moves. -/
theorem KeepsHeads.moveOn {a x : Stepping} {ti : Nat} {c : Handoff} {n : Notice} {w : StepRecord}
    (h : KeepsHeads a x) (hw : (x.s.tasks.getD ti default).wait = WaitAttestation) :
    KeepsHeads a (moveOn x ti c n w) := by sorry

/-- A review entered again (R13's stale-pass rerun, 9bee5662): its task written with its wait ended, then entered. -/
theorem KeepsHeads.reenterReview {a x : Stepping} {ti : Nat} (h : KeepsHeads a x) :
    KeepsHeads a (reenterReview x ti) := by sorry

/-! ### The settle's pass, task by task -/

open SettleFrame SettleAttest RerunDone SettleWaits in
/-- One step of the settle's pass keeps `Inv` and the passed heads: a task moves only from a wait for attestation. -/
theorem heads_body (st : Stepping) (hN : (st.s.tasks.map (·.id)).Nodup) (n : Nat)
    (hn : n < (finishAttested st).s.tasks.length) (a x : Stepping)
    (hx : Inv st (finishAttested st).s.tasks n x ∧ KeepsHeads a x) :
    ∃ y, settleBody (finishAttested st).s ((finishAttested st).s.tasks.getD n default) x = ForInStep.yield y ∧
      (Inv st (finishAttested st).s.tasks (n + 1) y ∧ KeepsHeads a y) := by sorry

open SettleFrame SettleAttest RerunDone SettleWaits in
theorem heads_settleAt (st : Stepping) (hN : (st.s.tasks.map (·.id)).Nodup) (a : Stepping)
    (h0 : KeepsHeads a (finishAttested st)) :
    ∀ n, n ≤ (finishAttested st).s.tasks.length →
      Inv st (finishAttested st).s.tasks n (settleAt st n) ∧ KeepsHeads a (settleAt st n)
  := by sorry

open SettleAttest in
/-- The settle's pass keeps every task's id and passed head. -/
theorem KeepsHeads.settlePass {a x : Stepping} (h : KeepsHeads a x) : KeepsHeads a (settlePass x) := by sorry

/-- The settle of the attestations, its pass repeated, keeps every task's id and passed head. -/
theorem KeepsHeads.settleAttestations {a x : Stepping} (h : KeepsHeads a x) : KeepsHeads a (settleAttestations x) := by sorry

/-- **No core event alone makes an input pass again.** The `Settle` event, whose settle reruns and rejoins attesters,
keeps every task's id and passed head, and the evidence: a passed head changes only where a task's own step records
its pass (`passAttested`, on a report or an event of its pull request), and the evidence only where a report or a round
writes it (`EvidenceSortedStep`). So a row a settle reads as current stays current through every later settle, and a
stale row stays stale, until an agent's report or an engine's write between. -/
theorem settle_keeps_heads (s : State) (t : Core.Time) (hN : (s.tasks.map (·.id)).Nodup) :
    (step s (NewSettle t)).1.tasks.map (·.passedHead) = s.tasks.map (·.passedHead) ∧
      (step s (NewSettle t)).1.tasks.map (·.id) = s.tasks.map (·.id) ∧
      (step s (NewSettle t)).1.evidence = s.evidence := by sorry

/-! ## Every core event alone -/

/-- What a step keeps where no agent reports and no engine write arrives: every task's id and passed head, and the
evidence. -/
def CoreOut (s : State) (out : State × List Effect) : Prop :=
  out.1.tasks.map (·.passedHead) = s.tasks.map (·.passedHead) ∧ out.1.tasks.map (·.id) = s.tasks.map (·.id) ∧
    out.1.evidence = s.evidence

theorem coreOut_same (s : State) (E : List Effect) : CoreOut s (s, E) := by sorry

theorem coreOut_of {s : State} {E : List Effect} {t : Core.Time} {X : Stepping}
    (hK : KeepsHeads { s, effects := E, «at» := t } X) (hD : KeepsDone { s, effects := E, «at» := t } X) :
    CoreOut s (X.s, X.effects) := by sorry

theorem coreOut_refuse {s : State} {E : List Effect} {t : Core.Time} {X : Stepping} {status : Int64} {code w : String}
    (hK : KeepsHeads { s, effects := E, «at» := t } X) (hD : KeepsDone { s, effects := E, «at» := t } X) :
    CoreOut s (refuse X status code w) := by sorry

/-- An event that is no agent's report and no engine's write of a pull request: the core's own settles, a delivery,
an agent's availability and the waits on agents. -/
def CoreAlone (e : Event) : Prop := e.kind ≠ EventReport ∧ e.kind ≠ EventPullRequest

open DoneOnly in
theorem coreOut_agentAvailable (s : State) (at_ : Core.Time) (g : Int64) (point : Option WorkPoint)
    (hN : (s.tasks.map (·.id)).Nodup) : CoreOut s (agentAvailable s at_ g point) := by sorry

theorem coreOut_awaitAgent (s : State) (t : Core.Time) (start : Owe) (hN : (s.tasks.map (·.id)).Nodup) :
    CoreOut s (awaitAgent s t start) := by sorry

/-- **No core event alone makes an input pass again.** A step on an event that is no agent's report and no engine's
write of a pull request (`CoreAlone`) keeps every task's id and passed head, and the evidence: a passed head changes
only where a task's own step records its pass (`passAttested`, on a report or on an event of a pull request), and the
evidence only where a report or a round writes it (`EvidenceSortedStep`). -/
theorem core_event_keeps (s : State) (e : Event) (hN : (s.tasks.map (·.id)).Nodup) (he : CoreAlone e) :
    CoreOut s (step s e) := by sorry

/-- The steps of a run of core events alone, one after another. -/
def stepAll (s : State) (es : List Event) : State := es.foldl (fun x e => (step x e).1) s

theorem CoreOut.trans {a b c : State} {E F : List Effect} (h1 : CoreOut a (b, E)) (h2 : CoreOut b (c, F)) :
    CoreOut a (c, F) := by sorry

/-- A run of core events alone keeps every task's id and passed head, and the evidence. -/
theorem core_events_keep (s : State) (es : List Event) (hN : (s.tasks.map (·.id)).Nodup)
    (hes : ∀ e ∈ es, CoreAlone e) : CoreOut s (stepAll s es, []) := by sorry

/-- A task's passed head read by id, where the ids and the passed heads are the same. -/
theorem taskOf_passedHead_eq {l l' : List Task} (hi : l'.map (·.id) = l.map (·.id))
    (hp : l'.map (·.passedHead) = l.map (·.passedHead)) (id : String) :
    (taskOf l' id).1.passedHead = (taskOf l id).1.passedHead := by sorry

/-- A stale read is the same read where the ids, the passed heads and the evidence are. -/
theorem ownEvidenceStaleAt_congr {a b : State} (hi : b.tasks.map (·.id) = a.tasks.map (·.id))
    (hp : b.tasks.map (·.passedHead) = a.tasks.map (·.passedHead)) (he : b.evidence = a.evidence) (t : Task)
    (p : Int64) (id : String) : ownEvidenceStaleAt b t p id = ownEvidenceStaleAt a t p id := by sorry

/-! ## A move of the reported task: every other task keeps its passed head -/

/-- `b` keeps `a`'s task count and ids, and the passed head of every task but the one at `xi`. -/
def KeepsHeadsBut (xi : Nat) (a b : Stepping) : Prop :=
  (a.s.tasks.map (·.id)).Nodup ∧ b.s.tasks.length = a.s.tasks.length ∧
    ∀ i, (b.s.tasks.getD i default).id = (a.s.tasks.getD i default).id ∧
      (i ≠ xi → (b.s.tasks.getD i default).passedHead = (a.s.tasks.getD i default).passedHead)

theorem KeepsHeadsBut.of {xi : Nat} {a b : Stepping} (h : KeepsHeads a b) : KeepsHeadsBut xi a b := by sorry

theorem KeepsHeadsBut.trans {xi : Nat} {a b c : Stepping} (h1 : KeepsHeadsBut xi a b) (h2 : KeepsHeadsBut xi b c) :
    KeepsHeadsBut xi a c := by sorry

theorem KeepsHeadsBut.ids {xi : Nat} {a b : Stepping} (h : KeepsHeadsBut xi a b) :
    b.s.tasks.map (·.id) = a.s.tasks.map (·.id) := by sorry

theorem KeepsHeadsBut.nodup {xi : Nat} {a b : Stepping} (h : KeepsHeadsBut xi a b) :
    (b.s.tasks.map (·.id)).Nodup := by sorry

theorem KeepsHeadsBut.keeps {xi : Nat} {a b c : Stepping} (h1 : KeepsHeadsBut xi a b) (h2 : KeepsHeads b c) :
    KeepsHeadsBut xi a c := by sorry

/-- A write of the task at `xi` with its id. -/
theorem KeepsHeadsBut.put {xi : Nat} {x : Stepping} {S : State} {E : List Effect} {t : Core.Time} {T : Task}
    (hN : (x.s.tasks.map (·.id)).Nodup) (ht : S.tasks = putTask x.s.tasks xi T)
    (hT : T.id = (x.s.tasks.getD xi default).id) : KeepsHeadsBut xi x { s := S, effects := E, «at» := t } := by sorry

/-- `passAttested` of the task at `xi` writes the passed head of no other task. -/
theorem KeepsHeadsBut.passAttested (x : Stepping) (xi : Nat) (hN : (x.s.tasks.map (·.id)).Nodup) :
    KeepsHeadsBut xi x (passAttested x xi).2 := by sorry

/-- A move on of the task at `xi` writes the passed head of no other task. -/
theorem KeepsHeadsBut.moveOn (x : Stepping) (xi : Nat) (c : Handoff) (n : Notice) (w : StepRecord)
    (hN : (x.s.tasks.map (·.id)).Nodup) : KeepsHeadsBut xi x (moveOn x xi c n w) := by sorry

end Workflow

end ProgressLine
