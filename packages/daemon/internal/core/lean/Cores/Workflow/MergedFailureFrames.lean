import Cores.Workflow.Proofs
import Cores.Workflow.MergedNeverBack
import Cores.Workflow.SettleWaits

/-!
# Frames of a failure that names only work on main: what a move on and the settle keep

`MergedFailureStands` (`G1F3.LeanRepair`) follows a tester's or reviewer's failure that names only tasks whose work
is on main through the rest of the step: the task goes on as after a pass (`goesOnFailed`, a `moveOn`), then the
technical reads (`rateStep`, `readStep`) and the settle of the attestations (`settleAttestations`). This module proves
what those functions keep of it.

- L1, effect kinds: each of them only appends effects, and none it appends is a refusal or a recorded defect
  (`KindsKept`). The only run end a move on appends is its own run's (`endSteps_moveOn`).
- L2, the marked row and the run: a move on and the settle leave the row of a key whose failure was recorded as a defect
  (`mainFailureRecorded`), and a move on leaves the entry `entryRun` reads, at every place no task of that id stands
  below (`rowAt_moveOn`, `rowAt_settleAttestations`, `entryRun_moveOn`).
- L3, the settle ends the run of the failed task at its place only failed and returned nowhere, where a failure of
  work on main holds its wait there (`endSteps_settleAttestations`).
- L4, the settle leaves that task as it was, gone on as after a pass, or rejoined for a join no longer current, never
  rejoined for the failure itself (`task_settleAttestations`).
- L5, a move on's own task goes on as after a pass, keeping its id, line, needs and join attempt (`task_moveOn`).

L2 holds for a state whose tasks have distinct ids (`C5Frames.DistinctTasks`, the State's input contract:
`plan.FromBlocks` refuses one id on two task blocks, `plan_tasks` is keyed by `(issue, generation, task)`, and the
runner loads one generation's tasks) and for a place other than `Int64.minValue` (`ne_minValue_of_pos`: every place of
a line is at least 1). The witnesses in `Counter` show the copy needs both: `*_needs_distinctTasks` (two tasks of one
id: the entry reads the task again by id and finds the other) and `*_needs_place_above_min` (a task at
`Int64.maxValue` moves on to `Int64.minValue`), each the statement without that hypothesis, refuted by `decide`. The
settle at the `Int64` wrap needs a line of `2^63 - 1` steps (mod `2^64`), which no `decide` builds.
-/

namespace Workflow.MergedFailureFrames

open Workflow

set_option linter.unusedSimpArgs false

/-! ## L1: the kinds of the effects a move on and the settle append -/

/-- `x` is `a` and then effects of which none is a refusal or a recorded defect. -/
def KindsKept (a x : Stepping) : Prop :=
  ∃ l, x.effects = a.effects ++ l ∧ ∀ f ∈ l, f.kind ≠ EffectRefuse ∧ f.kind ≠ EffectRecordDefect

/-- `b` is `a` and then effects `l`, each satisfying `P`. -/
def Adds (P : Effect → Prop) (a b : Stepping) : Prop :=
  ∃ l, b.effects = a.effects ++ l ∧ ∀ f ∈ l, P f

/-- An effect no function below a move on emits: no refusal, no recorded defect, no run end. -/
def Inner (f : Effect) : Prop := f.kind ≠ EffectRefuse ∧ f.kind ≠ EffectRecordDefect ∧ f.kind ≠ EffectEndStep

/-- An effect of `KindsKept`: no refusal, no recorded defect. -/
def Kinds (f : Effect) : Prop := f.kind ≠ EffectRefuse ∧ f.kind ≠ EffectRecordDefect

/-- An effect of a move on of the run `w`: an inner effect, or the end of the run `w`. -/
def MoveP (w : StepRecord) (f : Effect) : Prop := Inner f ∨ f.kind = EffectEndStep ∧ f.step = w

/-- `P` holds of every inner effect. -/
class InnerSub (P : Effect → Prop) : Prop where
  sub : ∀ f, Inner f → P f

/-- `P` holds of every run end. -/
class EndsSub (P : Effect → Prop) : Prop where
  ends : ∀ f : Effect, f.kind = EffectEndStep → P f

instance : InnerSub Inner := ⟨fun _ h => h⟩

instance : InnerSub Kinds := ⟨fun _ h => ⟨h.1, h.2.1⟩⟩

instance (w : StepRecord) : InnerSub (MoveP w) := ⟨fun _ h => Or.inl h⟩

instance : EndsSub Kinds := ⟨fun f h => ⟨by rw [h]; decide, by rw [h]; decide⟩⟩

theorem Adds.refl (P : Effect → Prop) (a : Stepping) : Adds P a a :=
  ⟨[], by rw [List.append_nil], by simp⟩

theorem Adds.trans {P : Effect → Prop} {a b c : Stepping} (h1 : Adds P a b) (h2 : Adds P b c) : Adds P a c := by
  obtain ⟨l1, e1, n1⟩ := h1
  obtain ⟨l2, e2, n2⟩ := h2
  exact ⟨l1 ++ l2, by rw [e2, e1, List.append_assoc], fun f hf => (List.mem_append.mp hf).elim (n1 f) (n2 f)⟩

theorem Adds.mono {P Q : Effect → Prop} {a b : Stepping} (hPQ : ∀ f, P f → Q f) (h : Adds P a b) : Adds Q a b := by
  obtain ⟨l, e, n⟩ := h
  exact ⟨l, e, fun f hf => hPQ f (n f hf)⟩

theorem KindsKept.trans {a b c : Stepping} : KindsKept a b → KindsKept b c → KindsKept a c :=
  Adds.trans (P := Kinds)

theorem Adds.of_eff {P : Effect → Prop} {a x y : Stepping} (he : y.effects = x.effects) (h : Adds P a x) :
    Adds P a y :=
  h.trans ⟨[], by rw [he, List.append_nil], by simp⟩

/-- A record update that keeps the effects. -/
theorem Adds.mk {P : Effect → Prop} {a x : Stepping} {S : State} {E : List Effect} {t : Core.Time} (h : Adds P a x)
    (he : E = x.effects) : Adds P a { s := S, effects := E, «at» := t } :=
  Adds.of_eff he h

theorem Adds.emit {P : Effect → Prop} [InnerSub P] {a x : Stepping} {f : Effect} (hf : Inner f) (h : Adds P a x) :
    Adds P a (Workflow.emit x f).2 :=
  h.trans ⟨[{ f with id := x.s.lastEffect + 1 }], by rw [emit_eq], by
    intro g hg
    rw [List.mem_singleton] at hg
    subst hg
    exact InnerSub.sub _ hf⟩

theorem Adds.emitP {P : Effect → Prop} {a x : Stepping} {f : Effect} (hf : P { f with id := x.s.lastEffect + 1 })
    (h : Adds P a x) : Adds P a (Workflow.emit x f).2 :=
  h.trans ⟨[{ f with id := x.s.lastEffect + 1 }], by rw [emit_eq], by
    intro g hg
    rw [List.mem_singleton] at hg
    subst hg
    exact hf⟩

/-- Closes `Inner f` for an effect the copy builds, whose kind is a literal. -/
macro "inner_kind" : tactic =>
  `(tactic| exact ⟨by (try dsimp only); decide, by (try dsimp only); decide, by (try dsimp only); decide⟩)

theorem inner_moot {f : Effect} (h : f.kind = EffectMoot) : Inner f := by
  refine ⟨?_, ?_, ?_⟩ <;> rw [h] <;> decide

theorem Adds.mootOwed {P : Effect → Prop} [InnerSub P] {a x : Stepping} {m : Owed → Bool} {by_ : Core.Withdrawal}
    (h : Adds P a x) : Adds P a (Workflow.mootOwed x m by_) := by
  refine h.trans ⟨_, by rw [mootOwed_eq], fun f hf => ?_⟩
  exact InnerSub.sub _ (inner_moot (mem_emitted_moot hf).1)

theorem Adds.owe {P : Effect → Prop} [InnerSub P] {a x : Stepping} {kind : EffectKind} {o : Owe}
    (hk : kind ≠ EffectRefuse ∧ kind ≠ EffectRecordDefect ∧ kind ≠ EffectEndStep) (h : Adds P a x) :
    Adds P a (Workflow.owe x kind o) := by
  refine h.trans ⟨_, by rw [owe_eq], fun f hf => InnerSub.sub _ ?_⟩
  simp only [owedEffects, List.mem_cons, List.mem_nil_iff, or_false] at hf
  rcases hf with rfl | rfl
  · exact hk
  · inner_kind

theorem Adds.tellEnded {P : Effect → Prop} [InnerSub P] {a x : Stepping} {n : Notice} (h : Adds P a x) :
    Adds P a (Workflow.tellEnded x n) := by
  unfold Workflow.tellEnded
  split
  · exact Adds.emit (by inner_kind) h
  · exact h

theorem Adds.mootAgentTask {P : Effect → Prop} [InnerSub P] {a x : Stepping} {task : String} {by_ : Core.Withdrawal}
    (h : Adds P a x) : Adds P a (Workflow.mootAgentTask x task by_) := by
  obtain ⟨l, hl, hlk⟩ := (startMoots_mootAgentTask x task by_).effects
  exact h.trans ⟨l, hl, fun f hf => InnerSub.sub _ (inner_moot (hlk f hf).1)⟩

theorem Adds.forgetRunningAgent {P : Effect → Prop} {a x : Stepping} {task : String} (h : Adds P a x) :
    Adds P a (Workflow.forgetRunningAgent x task) :=
  Adds.of_eff (keeps_forgetRunningAgent x task).effects h

theorem Adds.rememberRunningAgent {P : Effect → Prop} {a x : Stepping} {t : Task} {step : LineStep} {claim : String}
    (h : Adds P a x) : Adds P a (Workflow.rememberRunningAgent x t step claim) :=
  Adds.of_eff (keeps_rememberRunningAgent x t step claim).effects h

theorem Adds.rememberHeldRetroAgent {P : Effect → Prop} {a x : Stepping} {task : String} (h : Adds P a x) :
    Adds P a (Workflow.rememberHeldRetroAgent x task) :=
  Adds.of_eff (keeps_rememberHeldRetroAgent x task).effects h

theorem Adds.clearRejoinedRound {P : Effect → Prop} {a x : Stepping} {t : Task} {place : Int64} {step : LineStep}
    (h : Adds P a x) : Adds P a (Workflow.clearRejoinedRound x t place step) := by
  obtain ⟨rows, linked, hr⟩ := clearRejoinedRound_frame x t place step
  rw [hr]
  exact h

/-! ### Through the copy's `do` blocks: `C5Settle.lean`'s `adds_step`, for `Adds P` -/

/-- `Adds` of the stepping a `Bool × Stepping` helper returns. -/
def AddsP (P : Effect → Prop) (a : Stepping) (p : Bool × Stepping) : Prop := Adds P a p.2

/-- `Adds` of what a loop's pass hands on. -/
def AddsStep (P : Effect → Prop) (a : Stepping) : ForInStep Stepping → Prop
  | .yield y => Adds P a y
  | .done y => Adds P a y

/-- `Adds` of the stepping of what a pass of a loop with state `Stepping × β` hands on. -/
def AddsStepM (P : Effect → Prop) (a : Stepping) {β : Type} : ForInStep (Stepping × β) → Prop
  | .yield z => Adds P a z.1
  | .done z => Adds P a z.1

/-- `Adds` of an early return a loop may hold. -/
def OptAdds (P : Effect → Prop) (a : Stepping) (o : Option (Bool × Stepping)) : Prop := ∀ r, o = some r → AddsP P a r

/-- `OptAdds` of what a pass of an early-returning loop hands on. -/
def OptAddsStep (P : Effect → Prop) (a : Stepping) {β : Type} : ForInStep (Option (Bool × Stepping) × β) → Prop
  | .yield z => OptAdds P a z.1
  | .done z => OptAdds P a z.1

section Steps

variable {P : Effect → Prop}

theorem mf_ite {a x y : Stepping} {c : Prop} [Decidable c] (hx : Adds P a x) (hy : Adds P a y) :
    Adds P a (if c then x else y) := by
  split
  · exact hx
  · exact hy

theorem mf_bind {a : Stepping} {m : Id Stepping} {k : Stepping → Id Stepping} (hm : Adds P a m)
    (hk : ∀ y, Adds P a y → Adds P a (k y)) : Adds P a (m >>= k) := hk _ hm

theorem mfP_bind {a : Stepping} {m : Id Stepping} {k : Stepping → Id (Bool × Stepping)} (hm : Adds P a m)
    (hk : ∀ y, Adds P a y → AddsP P a (k y)) : AddsP P a (m >>= k : Id (Bool × Stepping)) := hk _ hm

theorem mf_pure {a x : Stepping} (h : Adds P a x) : Adds P a (Pure.pure x : Id Stepping) := h

theorem mf_run {a : Stepping} {x : Id Stepping} (h : Adds P a x) : Adds P a (Id.run x) := h

theorem mfP_run {a : Stepping} {x : Id (Bool × Stepping)} (h : AddsP P a x) : AddsP P a (Id.run x) := h

theorem mfP_pure {a x : Stepping} {b : Bool} (h : Adds P a x) :
    AddsP P a (Pure.pure (b, x) : Id (Bool × Stepping)) := h

theorem mfP_mk {a x : Stepping} {b : Bool} (h : Adds P a x) : AddsP P a (b, x) := h

theorem mfP_ite {a : Stepping} {x y : Id (Bool × Stepping)} {c : Prop} [Decidable c] (hx : AddsP P a x)
    (hy : AddsP P a y) : AddsP P a (if c then x else y) := by
  split
  · exact hx
  · exact hy

theorem mf_forIn {α : Type} {a init : Stepping} {l : List α} {f : α → Stepping → Id (ForInStep Stepping)}
    (h0 : Adds P a init) (hf : ∀ x ∈ l, ∀ y, Adds P a y → AddsStep P a (f x y)) :
    Adds P a (forIn l init f) := by
  induction l generalizing init with
  | nil => exact h0
  | cons x l ih =>
    rw [List.forIn_cons]
    have h1 := hf x List.mem_cons_self init h0
    generalize f x init = m at h1 ⊢
    cases m with
    | yield y => exact ih h1 fun b hb => hf b (List.mem_cons_of_mem _ hb)
    | done y => exact h1

theorem mf_forIn_range {a init : Stepping} {n : Nat} {f : Nat → Stepping → Id (ForInStep Stepping)}
    (h0 : Adds P a init) (hf : ∀ x, ∀ y, Adds P a y → AddsStep P a (f x y)) :
    Adds P a (forIn [:n] init f) := by
  rw [Std.Legacy.Range.forIn_eq_forIn_range']
  exact mf_forIn h0 fun x _ y hy => hf x y hy

theorem mf_forIn_fst {α β : Type} {a : Stepping} {init : Stepping × β} {l : List α}
    {f : α → Stepping × β → Id (ForInStep (Stepping × β))} (h0 : Adds P a init.1)
    (hf : ∀ x ∈ l, ∀ y : Stepping × β, Adds P a y.1 → AddsStepM P a (f x y)) :
    Adds P a (Id.run (forIn l init f)).1 := by
  induction l generalizing init with
  | nil => exact h0
  | cons x l ih =>
    rw [List.forIn_cons]
    have h1 := hf x List.mem_cons_self init h0
    generalize f x init = m at h1 ⊢
    cases m with
    | yield y => exact ih h1 fun b hb => hf b (List.mem_cons_of_mem _ hb)
    | done y => exact h1

theorem mf_bind_fst {β : Type} {a : Stepping} {m : Id (Stepping × β)} {k : Stepping × β → Id Stepping}
    (hm : Adds P a (Id.run m).1) (hk : ∀ y : Stepping × β, Adds P a y.1 → Adds P a (k y)) :
    Adds P a (m >>= k : Id Stepping) := hk _ hm

theorem mfStepM_yield {β : Type} {a x : Stepping} {b : β} (h : Adds P a x) :
    AddsStepM P a (Pure.pure (ForInStep.yield ⟨x, b⟩) : Id _) := h

theorem mfStepM_done {β : Type} {a x : Stepping} {b : β} (h : Adds P a x) :
    AddsStepM P a (Pure.pure (ForInStep.done ⟨x, b⟩) : Id _) := h

theorem mfStepM_yield_var {β : Type} {a : Stepping} {y : Stepping × β} (h : Adds P a y.1) :
    AddsStepM P a (Pure.pure (ForInStep.yield y) : Id _) := h

theorem mfStepM_done_var {β : Type} {a : Stepping} {y : Stepping × β} (h : Adds P a y.1) :
    AddsStepM P a (Pure.pure (ForInStep.done y) : Id _) := h

theorem mfStep_bind {a : Stepping} {m : Id Stepping} {k : Stepping → Id (ForInStep Stepping)}
    (hm : Adds P a m) (hk : ∀ y, Adds P a y → AddsStep P a (k y)) :
    AddsStep P a (m >>= k : Id (ForInStep Stepping)) := hk _ hm

theorem mfStep_yield {a y : Stepping} (h : Adds P a y) : AddsStep P a (Pure.pure (ForInStep.yield y) : Id _) := h

theorem mfStep_done {a y : Stepping} (h : Adds P a y) : AddsStep P a (Pure.pure (ForInStep.done y) : Id _) := h

theorem mfStep_ite {a : Stepping} {x y : Id (ForInStep Stepping)} {c : Prop} [Decidable c] (hx : AddsStep P a x)
    (hy : AddsStep P a y) : AddsStep P a (if c then x else y) := by
  split
  · exact hx
  · exact hy

theorem mfOpt_forIn {α β : Type} {a : Stepping} {init : Option (Bool × Stepping) × β} {l : List α}
    {f : α → Option (Bool × Stepping) × β → Id (ForInStep (Option (Bool × Stepping) × β))}
    (h0 : OptAdds P a init.1)
    (hf : ∀ x ∈ l, ∀ y : Option (Bool × Stepping) × β, OptAdds P a y.1 → OptAddsStep P a (f x y)) :
    OptAdds P a (Id.run (forIn l init f)).1 := by
  induction l generalizing init with
  | nil => exact h0
  | cons x l ih =>
    rw [List.forIn_cons]
    have h1 := hf x List.mem_cons_self init h0
    generalize f x init = m at h1 ⊢
    cases m with
    | yield y => exact ih h1 fun b hb => hf b (List.mem_cons_of_mem _ hb)
    | done y => exact h1

theorem mfP_bind_early {β : Type} {a : Stepping} {m : Id (Option (Bool × Stepping) × β)}
    {k : Option (Bool × Stepping) × β → Id (Bool × Stepping)} (hm : OptAdds P a (Id.run m).1)
    (hk : ∀ y : Option (Bool × Stepping) × β, OptAdds P a y.1 → AddsP P a (k y)) :
    AddsP P a (m >>= k : Id (Bool × Stepping)) := hk _ hm

theorem mfOptStep_done {β : Type} {a x : Stepping} {b : Bool} {c : β} (h : Adds P a x) :
    OptAddsStep P a (Pure.pure (ForInStep.done (some (b, x), c)) : Id _) := by
  intro r hr
  cases hr
  exact h

theorem mfOptStep_yield_none {β : Type} {a : Stepping} {c : β} :
    OptAddsStep P a (Pure.pure (ForInStep.yield (none, c)) : Id _) := by
  intro r hr
  cases hr

theorem mfOptStep_yield_same {β : Type} {a : Stepping} {o : Option (Bool × Stepping)} {c : β}
    (h : OptAdds P a o) : OptAddsStep P a (Pure.pure (ForInStep.yield (o, c)) : Id _) := h

theorem mfOpt_some {a : Stepping} {o : Option (Bool × Stepping)} {r : Bool × Stepping} (h : OptAdds P a o)
    (hr : o = some r) : AddsP P a (Pure.pure r : Id (Bool × Stepping)) := h r hr

theorem mfOpt_none {a : Stepping} : OptAdds P a none := by
  intro r hr
  cases hr

end Steps

set_option hygiene false in
open Lean Elab Tactic Meta in
/-- One step of `Adds P`, `AddsP`, `AddsStep`, `AddsStepM`, `OptAdds` or `OptAddsStep` by the head of the term the goal
names: `C5Settle.lean`'s `adds_step`, with the lemma `Adds.f` for each function `f` of the copy. An emitted effect whose
kind is not inner is left as the goal `P f`. -/
elab "mf_step" : tactic => withMainContext do
  let tgt := (← instantiateMVars (← getMainTarget)).consumeMData
  if tgt.isForall then
    evalTactic (← `(tactic| intros))
    return
  unless tgt.isApp do throwError "mf_step: no step for the goal {tgt}"
  let pred := tgt.getAppFn.constName?
  unless pred == some ``Workflow.MergedFailureFrames.Adds || pred == some ``Workflow.MergedFailureFrames.AddsP ||
      pred == some ``Workflow.MergedFailureFrames.AddsStep || pred == some ``Workflow.MergedFailureFrames.AddsStepM ||
      pred == some ``Workflow.MergedFailureFrames.OptAdds ||
      pred == some ``Workflow.MergedFailureFrames.OptAddsStep do
    throwError "mf_step: no step for the goal {tgt}"
  let x := tgt.appArg!.consumeMData
  if x.isFVar then
    evalTactic (← `(tactic| assumption))
    return
  if x.isLet then
    evalTactic (← `(tactic| dsimp only))
    return
  if pred == some ``Workflow.MergedFailureFrames.OptAdds then
    evalTactic (← `(tactic| first | exact mfOpt_none | apply mfOpt_forIn))
    return
  if pred == some ``Workflow.MergedFailureFrames.AddsStepM then
    let y := x.appArg!
    match y.getAppFn.constName? with
    | some ``ForInStep.done =>
      evalTactic (← `(tactic| first | (apply mfStepM_done_var; assumption) | apply mfStepM_done))
    | some ``ForInStep.yield =>
      evalTactic (← `(tactic| first | (apply mfStepM_yield_var; assumption) | apply mfStepM_yield))
    | _ => evalTactic (← `(tactic| split))
    return
  if pred == some ``Workflow.MergedFailureFrames.OptAddsStep then
    let y := x.appArg!
    match y.getAppFn.constName? with
    | some ``ForInStep.done => evalTactic (← `(tactic| apply mfOptStep_done))
    | some ``ForInStep.yield =>
      evalTactic (← `(tactic| first | exact mfOptStep_yield_none | apply mfOptStep_yield_same))
    | _ => evalTactic (← `(tactic| split))
    return
  let n := match x with
    | .proj ``Prod 1 _ => some ``Prod.snd
    | _ => x.getAppFn.constName?
  let env ← getEnv
  let t ← (match n with
    | some ``ite =>
      if pred == some ``Workflow.MergedFailureFrames.Adds then `(tactic| first | apply mf_ite | split)
      else if pred == some ``Workflow.MergedFailureFrames.AddsP then `(tactic| first | apply mfP_ite | split)
      else if pred == some ``Workflow.MergedFailureFrames.AddsStep then `(tactic| first | apply mfStep_ite | split)
      else `(tactic| split)
    | some ``dite => `(tactic| split)
    | some c =>
      if isMatcherCore env c then `(tactic| split)
      else if c == ``Bind.bind then
        if pred == some ``Workflow.MergedFailureFrames.AddsP then `(tactic| first | apply mfP_bind | apply mfP_bind_early)
        else if pred == some ``Workflow.MergedFailureFrames.AddsStep then `(tactic| apply mfStep_bind)
        else `(tactic| first | apply mf_bind | apply mf_bind_fst)
      else if c == ``ForIn.forIn then `(tactic| first | apply mf_forIn | apply mf_forIn_range)
      else if c == ``Prod.fst then
        if x.appArg!.isFVar then `(tactic| assumption)
        else if x.appArg!.isAppOf ``Prod.mk then `(tactic| dsimp only)
        else `(tactic| apply mf_forIn_fst)
      else if c == ``Id.run then
        if pred == some ``Workflow.MergedFailureFrames.AddsP then `(tactic| apply mfP_run) else `(tactic| apply mf_run)
      else if c == ``Pure.pure then
        if pred == some ``Workflow.MergedFailureFrames.AddsStep then
          match x.appArg!.getAppFn.constName? with
          | some ``ForInStep.yield => `(tactic| apply mfStep_yield)
          | _ => `(tactic| apply mfStep_done)
        else if pred == some ``Workflow.MergedFailureFrames.AddsP then
          if x.appArg!.isFVar then `(tactic| (apply mfOpt_some <;> assumption)) else `(tactic| apply mfP_pure)
        else `(tactic| apply mf_pure)
      else if c == ``Prod.mk then `(tactic| apply mfP_mk)
      else if c == ``Prod.snd then do
        let inner := match x with
          | .proj _ _ e => e
          | _ => x.appArg!
        match inner.getAppFn.constName? with
        | some ``Workflow.emit => `(tactic| first | refine Adds.emit (by inner_kind) ?_ | refine Adds.emitP ?_ ?_)
        | some c' =>
          let lemma := mkIdent (Name.str `Workflow.MergedFailureFrames.Adds c'.componentsRev.head!.toString)
          `(tactic| (show AddsP _ _ _; apply $lemma))
        | none => throwError "mf_step: no step for {x}"
      else if c == ``Workflow.Stepping.mk then `(tactic| refine Adds.mk ?_ rfl)
      else if c == ``Workflow.owe then `(tactic| refine Adds.owe ⟨by decide, by decide, by decide⟩ ?_)
      else do
        let lemma := mkIdent (Name.str `Workflow.MergedFailureFrames.Adds c.componentsRev.head!.toString)
        `(tactic| apply $lemma)
    | none => throwError "mf_step: no step for {x}" : TacticM (TSyntax `tactic))
  evalTactic t

/-! ### The functions a move on and the settle reach -/

section Functions

variable {P : Effect → Prop} [InnerSub P]

theorem Adds.holdRetro {a x : Stepping} {ti : Nat} {t : Task} {hold : RetroHold} {n : Notice}
    (h : Adds P a x) : Adds P a (Workflow.holdRetro x ti t hold n) := by
  ok_unfold [Workflow.holdRetro]
  repeat' mf_step

theorem Adds.awaitChildren {a x : Stepping} {ti : Nat} {t : Task} {mb : Bool} {c : Handoff} {n : Notice}
    (h : Adds P a x) : Adds P a (Workflow.awaitChildren x ti t mb c n) := by
  ok_unfold [Workflow.awaitChildren]
  repeat' mf_step

theorem Adds.holdsStart {a x : Stepping} {t : Task} {mb : Bool} {c : Handoff} {n : Notice}
    (h : Adds P a x) : AddsP P a (Workflow.holdsStart x t mb c n) := by
  show AddsP P a _
  ok_unfold [Workflow.holdsStart]
  repeat' mf_step

theorem Adds.waitAgent {a x : Stepping} {t : Task} {step : LineStep} {start : Owe} {since : Core.Time}
    (h : Adds P a x) : Adds P a (Workflow.waitAgent x t step start since) := by
  ok_unfold [Workflow.waitAgent]
  repeat' mf_step

theorem Adds.takeMerge {a x : Stepping} {t : Task} {step : LineStep} {claim : String} {n : Notice}
    (h : Adds P a x) : Adds P a (Workflow.takeMerge x t step claim n) := by
  ok_unfold [Workflow.takeMerge]
  repeat' mf_step

theorem Adds.enterReady {a x : Stepping} {t : Task} {step : LineStep} {claim reason : String}
    {movedBack fromAgent : Bool} {carried : Handoff} {ended : Notice} {failed : FailedInput} (h : Adds P a x) :
    Adds P a (Workflow.enterReady x t step claim movedBack carried reason ended fromAgent failed) := by
  ok_unfold [Workflow.enterReady]
  dsimp only
  gen_pre
  have hp : Adds P a pre := by
    subst hpre
    repeat' mf_step
  clear hpre
  repeat' mf_step

theorem Adds.enter {a x : Stepping} {t : Task} {movedBack : Bool} {carried : Handoff} {reason : String}
    {ended : Notice} (h : Adds P a x) : Adds P a (Workflow.enter x t movedBack carried reason ended) := by
  ok_unfold [Workflow.enter]
  repeat' mf_step

theorem Adds.waitAttestation {a x : Stepping} {ti : Nat} (h : Adds P a x) :
    Adds P a (Workflow.waitAttestation x ti) := by
  ok_unfold [Workflow.waitAttestation]
  repeat' mf_step

theorem Adds.tellInputHead {a x : Stepping} {input source verdict head : String} (h : Adds P a x) :
    Adds P a (Workflow.tellInputHead x input source verdict head) := by
  ok_unfold [Workflow.tellInputHead]
  repeat' mf_step

theorem Adds.queueAttestationRead {a x : Stepping} {s' : State} {t : Task} (h : Adds P a x) :
    Adds P a (Workflow.queueAttestationRead x s' t) := by
  ok_unfold [Workflow.queueAttestationRead]
  repeat' mf_step

theorem Adds.finishPass {a x : Stepping} (h : Adds P a x) : Adds P a (Workflow.finishPass x) := by
  ok_unfold [Workflow.finishPass]
  repeat' mf_step

theorem Adds.finishRounds {a : Stepping} : ∀ {n : Nat} {x : Stepping}, Adds P a x →
    Adds P a (Workflow.finishRounds n x)
  | 0, _, h => h
  | n + 1, x, h => by
    unfold Workflow.finishRounds
    have h1 := Adds.finishPass h
    dsimp only
    split
    · exact h1
    · exact Adds.finishRounds h1

theorem Adds.finishAttested {a x : Stepping} (h : Adds P a x) : Adds P a (Workflow.finishAttested x) :=
  Adds.finishRounds h

theorem Adds.mergeAttested {a x : Stepping} {ti : Nat} (h : Adds P a x) :
    AddsP P a (Workflow.mergeAttested x ti) := by
  show AddsP P a _
  ok_unfold [Workflow.mergeAttested]
  repeat' mf_step

theorem Adds.passAttested {a x : Stepping} {ti : Nat} (h : Adds P a x) :
    AddsP P a (Workflow.passAttested x ti) := by
  show AddsP P a _
  ok_unfold [Workflow.passAttested]
  repeat' mf_step

theorem Adds.waitVerifying {a x : Stepping} {ti : Nat} (h : Adds P a x) :
    Adds P a (Workflow.waitVerifying x ti) := by
  ok_unfold [Workflow.waitVerifying]
  repeat' mf_step

theorem Adds.rejoinAttester {a x : Stepping} {ti : Nat} {carried : Bool} (h : Adds P a x) :
    Adds P a (Workflow.rejoinAttester x ti carried) := by
  ok_unfold [Workflow.rejoinAttester, Workflow.waitVerifying]
  repeat' mf_step

end Functions

/-- The run a move on of `w` ends: passed, unless `w` names a result. -/
abbrev moveWorked (w : StepRecord) : StepRecord :=
  if w.result == "" then { w with result := ResultPassed } else w

/-- A move on appends inner effects and the end of its own run, and nothing else. -/
theorem moveOn_adds (B : Stepping) (i : Nat) (c : Handoff) (n : Notice) (w : StepRecord) :
    Adds (MoveP (moveWorked w)) B (moveOn B i c n w) := by
  have h0 := Adds.refl (MoveP (moveWorked w)) B
  ok_unfold [Workflow.moveOn]
  repeat' mf_step
  all_goals exact Or.inr ⟨rfl, rfl⟩

theorem Adds.moveOn {P : Effect → Prop} [InnerSub P] [EndsSub P] {a x : Stepping} {ti : Nat} {c : Handoff}
    {n : Notice} {w : StepRecord} (h : Adds P a x) : Adds P a (Workflow.moveOn x ti c n w) :=
  h.trans (Adds.mono (fun f hf => hf.elim (InnerSub.sub f) (fun he => EndsSub.ends f he.1)) (moveOn_adds x ti c n w))

theorem Adds.settlePass {P : Effect → Prop} [InnerSub P] [EndsSub P] {a x : Stepping} (h : Adds P a x) :
    Adds P a (Workflow.settlePass x) := by
  ok_unfold [Workflow.settlePass]
  repeat' mf_step

/-- The settle repeats its pass (`settleRounds`); each pass only appends effects of `P`. -/
theorem Adds.settleAttestations {P : Effect → Prop} [InnerSub P] [EndsSub P] {a x : Stepping} (h : Adds P a x) :
    Adds P a (Workflow.settleAttestations x) :=
  SettleRepeat.settle_from (fun _ => True) (fun _ _ => trivial) (Adds P) (fun _ _ _ hx => Adds.settlePass hx) a x
    trivial h

/-! ### L1 -/

theorem kindsKept_moveOn (B : Stepping) (i : Nat) (c : Handoff) (n : Notice) (w : StepRecord) :
    KindsKept B (moveOn B i c n w) :=
  Adds.moveOn (P := Kinds) (Adds.refl Kinds B)

theorem kindsKept_rateStep (s : State) (t : Core.Time) (r : Report) (x : Stepping) :
    KindsKept x (rateStep s t r x) := by
  show Adds Kinds x _
  unfold rateStep
  split
  · exact Adds.emit (by inner_kind) (Adds.refl Kinds x)
  · exact Adds.refl Kinds x

theorem kindsKept_readStep (s : State) (t : Core.Time) (r : Report) (x : Stepping) :
    KindsKept x (readStep s t r x) := by
  show Adds Kinds x _
  unfold readStep
  split
  · exact Adds.emit (by inner_kind) (Adds.refl Kinds x)
  · exact Adds.refl Kinds x

theorem kindsKept_settleAttestations (st : Stepping) : KindsKept st (settleAttestations st) :=
  Adds.settleAttestations (P := Kinds) (Adds.refl Kinds st)

/-- The only run end a move on emits is its own run's. -/
theorem endSteps_moveOn (B : Stepping) (i : Nat) (c : Handoff) (n : Notice) (w : StepRecord) :
    ∃ l, (moveOn B i c n w).effects = B.effects ++ l ∧
      ∀ f ∈ l, f.kind = EffectEndStep → f.step = (if w.result == "" then { w with result := ResultPassed } else w) := by
  obtain ⟨l, hl, hk⟩ := moveOn_adds B i c n w
  refine ⟨l, hl, fun f hf he => ?_⟩
  rcases hk f hf with hi | ⟨-, hs⟩
  · exact absurd he hi.2.2
  · exact hs

/-! ## L2: the marked row and the run at a place no task of its id stands below -/

/-- A place at or above `p` does not move on onto `p`, unless `p` is the least `Int64` (`Int64.maxValue + 1`). -/
theorem succ_ne_of_le {p a : Int64} (hp : p ≤ a) (hmin : p ≠ Int64.minValue) : a + 1 ≠ p := by
  intro h
  subst h
  rw [Int64.le_iff_toInt_le, Int64.toInt_add] at hp
  have hne : (a + 1).toInt ≠ Int64.minValue.toInt := fun he => hmin (Int64.toInt_inj.mp he)
  rw [Int64.toInt_add] at hne
  simp only [Int64.toInt_one] at hp hne
  have := Int64.toInt_le a
  have := Int64.le_toInt a
  have hmax : Int64.maxValue.toInt = 9223372036854775807 := by decide
  have hmin' : Int64.minValue.toInt = -9223372036854775808 := by decide
  rw [hmin'] at hne
  simp only [Int.bmod] at hp hne
  split at hp <;> split at hne <;> omega

/-- A caller that holds the place of a step positive holds `p ≠ Int64.minValue`: every place of a line is at least 1
(`stepAt`). -/
theorem ne_minValue_of_pos {p : Int64} (h : 0 < p) : p ≠ Int64.minValue := by
  rintro rfl
  exact absurd h (by decide)

theorem getD_mem {l : List Task} {i : Nat} (hi : i < l.length) : l.getD i default ∈ l := by
  rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hi]
  exact List.getElem_mem hi

/-- The task `B` holds at `i`, moved on one, stands at no place `p` at or below every place its id holds. -/
theorem moved_place_ne {B : Stepping} {i : Nat} {T : Task} {id : String} {p : Int64} (hi : i < B.s.tasks.length)
    (hp : ∀ u ∈ B.s.tasks, u.id = id → p ≤ u.«at») (hmin : p ≠ Int64.minValue)
    (hid : T.id = (B.s.tasks.getD i default).id) (hat : T.«at» = (B.s.tasks.getD i default).«at» + 1) :
    T.id = id → T.«at» ≠ p := by
  intro hT
  rw [hat]
  exact succ_ne_of_le (hp _ (getD_mem hi) (hid ▸ hT)) hmin

/-! ### The rows `rowOf` reads, and the runs `entryRun` reads -/

/-- The key `rowOf` reads. -/
def keyM (id : String) (p : Int64) (r : String) (x : Row) : Bool := x.task == id && x.place == p && x.role == r

theorem keyM_false {row : Row} {id : String} {p : Int64} {role : String} (h : row.task = id → row.place ≠ p) :
    keyM id p role row = false := by
  unfold keyM
  by_cases ht : row.task = id
  · simp [h ht]
  · simp [ht]

theorem rowOf_filter (id : String) (p : Int64) (r : String) : ∀ rows : List Row,
    rowOf rows id p r = rowOf (rows.filter (keyM id p r)) id p r
  | [] => rfl
  | x :: rows => by
    rw [rowOf_cons, List.filter_cons]
    cases hx : keyM id p r x
    · have hx' : (x.task == id && x.place == p && x.role == r) = false := hx
      simp only [hx', Bool.false_eq_true, ↓reduceIte]
      exact rowOf_filter id p r rows
    · have hx' : (x.task == id && x.place == p && x.role == r) = true := hx
      simp only [hx', ↓reduceIte, rowOf_cons]

theorem filter_set_of_false {α : Type} (q : α → Bool) {v : α} (hv : q v = false) :
    ∀ (l : List α) (i : Nat), (∀ h : i < l.length, q l[i] = false) → (l.set i v).filter q = l.filter q
  | [], _, _ => rfl
  | a :: l, 0, h => by
    have ha : q a = false := h (by simp)
    simp [List.filter_cons, ha, hv]
  | a :: l, i + 1, h => by
    simp only [List.set_cons_succ, List.filter_cons]
    rw [filter_set_of_false q hv l i fun hi => h (by simp; omega)]

theorem filter_putRow_key {rows : List Row} {row : Row} {id : String} {p : Int64} {r : String}
    (h : keyM id p r row = false) : (putRow rows row).filter (keyM id p r) = rows.filter (keyM id p r) := by
  unfold putRow put
  have hf := @binarySearchFunc_found _ _ _ rows row
    (fun x y => (compare x.task y.task).then <| (compare x.place y.place).then (compare x.role y.role))
  generalize binarySearchFunc rows row
    (fun x y => (compare x.task y.task).then <| (compare x.place y.place).then (compare x.role y.role)) = q at hf
  obtain ⟨i, found⟩ := q
  cases found
  · simp only [Bool.false_eq_true, ↓reduceIte, List.filter_append, List.filter_cons, h]
    rw [← List.filter_append, List.take_append_drop]
  · obtain ⟨hi, hc⟩ := hf rfl
    simp only [↓reduceIte]
    refine filter_set_of_false (keyM id p r) h rows i fun hi' => ?_
    obtain ⟨h1, h2, h3⟩ := rowOrder_eq hc
    simp only [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hi', Option.getD_some] at h1 h2 h3
    unfold keyM at h ⊢
    rw [h1, h2, h3]
    exact h

theorem rowOf_putRow_key {rows : List Row} {row : Row} {id : String} {p : Int64} {r : String}
    (h : keyM id p r row = false) : rowOf (putRow rows row) id p r = rowOf rows id p r := by
  rw [rowOf_filter, filter_putRow_key h, ← rowOf_filter]

/-- A map of the rows that keeps each row's key, and each marked row of the key `rowOf` reads, keeps the marked row
`rowOf` finds. -/
theorem rowOf_map_marked (g : Row → Row) {id : String} {p : Int64} {role : String}
    (hkey : ∀ r, keyM id p role (g r) = keyM id p role r)
    (hfix : ∀ r, keyM id p role r = true → r.mainFailureRecorded = true → g r = r) :
    ∀ rows : List Row, (rowOf rows id p role).2 = true → (rowOf rows id p role).1.mainFailureRecorded = true →
      rowOf (rows.map g) id p role = rowOf rows id p role
  | [], h, _ => absurd h (by unfold rowOf; simp)
  | x :: rows, h1, h2 => by
    rw [List.map_cons, rowOf_cons, rowOf_cons]
    have hk : ((g x).task == id && (g x).place == p && (g x).role == role) =
        (x.task == id && x.place == p && x.role == role) := hkey x
    rw [hk]
    split
    · rename_i hx
      rw [rowOf_cons] at h2
      simp only [hx, ↓reduceIte] at h2
      rw [hfix x hx h2]
    · rename_i hx
      rw [rowOf_cons] at h1 h2
      simp only [hx, Bool.false_eq_true, ↓reduceIte] at h1 h2
      exact rowOf_map_marked g hkey hfix rows h1 h2

theorem mootOwed_rows_runs (st : Stepping) (m : Owed → Bool) (by_ : Core.Withdrawal) :
    (mootOwed st m by_).s.rows = st.s.rows ∧ (mootOwed st m by_).s.runs = st.s.runs := by
  rw [mootOwed_eq]
  exact ⟨rfl, rfl⟩

/-- A rejoin keeps a marked row: it writes no row where a task verifies (`waitVerifying`), and otherwise clears the
rows of the step it enters to `rejoinedRow`, which keeps a marked row whole. -/
theorem rowAt_rejoin (x : Stepping) (j : Nat) {id : String} {p : Int64} {role : String} {carried : Bool}
    (hm : (rowAt x.s.rows id p role).mainFailureRecorded = true) :
    rowAt (rejoinAttester x j carried).s.rows id p role = rowAt x.s.rows id p role := by
  have hfound : (rowOf x.s.rows id p role).2 = true ∧ (rowOf x.s.rows id p role).1.mainFailureRecorded = true := by
    unfold rowAt at hm
    rcases hr : rowOf x.s.rows id p role with ⟨row, ok⟩
    rw [hr] at hm
    cases ok
    · exact absurd (show false = true from Eq.trans rfl hm) Bool.false_ne_true
    · exact ⟨rfl, hm⟩
  unfold rejoinAttester
  dsimp only [Id.run, pure, bind]
  split
  · rfl
  · split
    · unfold waitVerifying
      split <;> rfl
    · unfold rowAt
      simp only [emit, clearRejoinedRound_eq, (mootOwed_rows_runs _ _ _).1]
      rw [rowOf_map_marked _ (fun r => ?_) (fun r _ hr => ?_) _ hfound.1 hfound.2]
      · unfold keyM
        split
        · unfold rejoinedRow
          split <;> rfl
        · rfl
      · try dsimp only
        split
        · unfold rejoinedRow
          simp only [hr, ↓reduceIte]
        · rfl

/-- The predicate `topOf` finds by, and the order it reads, read only the elements the predicate holds of. -/
theorem find?_filter_and {α : Type} (q c : α → Bool) : ∀ l : List α,
    l.find? (fun v => q v && c v) = (l.filter q).find? (fun v => q v && c v)
  | [] => rfl
  | x :: l => by
    cases hx : q x
    · simp only [List.find?_cons, List.filter_cons, hx, Bool.false_and, Bool.false_eq_true, ↓reduceIte]
      exact find?_filter_and q c l
    · simp only [List.find?_cons, List.filter_cons, hx, Bool.true_and, ↓reduceIte]
      rw [find?_filter_and q c l]

theorem all_filter_not {α : Type} (q g : α → Bool) : ∀ l : List α,
    l.all (fun u => !(q u && g u)) = (l.filter q).all (fun u => !(q u && g u))
  | [] => rfl
  | x :: l => by
    cases hx : q x
    · simp only [List.all_cons, List.filter_cons, hx, Bool.false_and, Bool.not_false, Bool.true_and,
        Bool.false_eq_true, ↓reduceIte]
      exact all_filter_not q g l
    · simp only [List.all_cons, List.filter_cons, hx, Bool.true_and, ↓reduceIte]
      rw [all_filter_not q g l]

theorem topOf_filter {α : Type} (q : α → Bool) (gt : α → α → Bool) (l : List α) :
    CaseRules.topOf q gt l = CaseRules.topOf q gt (l.filter q) := by
  unfold CaseRules.topOf
  have h : ∀ v, (l.all fun u => !(q u && gt u v)) = ((l.filter q).all fun u => !(q u && gt u v)) :=
    fun v => all_filter_not q (fun u => gt u v) l
  simp only [h]
  exact find?_filter_and q (fun v => (l.filter q).all fun u => !(q u && gt u v)) l

theorem topOf_map {α : Type} (q : α → Bool) (gt : α → α → Bool) (f : α → α) (hq : ∀ v, q (f v) = q v)
    (hg : ∀ u v, gt (f u) (f v) = gt u v) (l : List α) :
    CaseRules.topOf q gt (l.map f) = (CaseRules.topOf q gt l).map f := by
  unfold CaseRules.topOf
  rw [List.find?_map]
  simp only [Function.comp_def, List.all_map, hq, hg]

theorem entryRun_filter (runs : List Run) (task : String) (place : Int64) (role : String) :
    entryRun runs task place role = entryRun (runs.filter (EntryZeroRuns.atStep task place role)) task place role := by
  rw [EntryZeroRuns.entryRun_top, EntryZeroRuns.entryRun_top, topOf_filter _ _ runs]

/-- `awaitChildren`'s mark of every run keeps the entry `entryRun` reads, and whether it finds one. -/
theorem entryRun_beforeWait (runs : List Run) (task : String) (place : Int64) (role : String) :
    (entryRun (runs.map fun run => { run with beforeWait := true }) task place role).1.entry =
      (entryRun runs task place role).1.entry ∧
    (entryRun (runs.map fun run => { run with beforeWait := true }) task place role).2 =
      (entryRun runs task place role).2 := by
  rw [EntryZeroRuns.entryRun_top, EntryZeroRuns.entryRun_top,
    topOf_map _ _ (fun run : Run => { run with beforeWait := true }) (fun _ => rfl) (fun _ _ => rfl)]
  cases CaseRules.topOf (EntryZeroRuns.atStep task place role) (fun a b => decide (a.entry > b.entry)) runs <;>
    exact ⟨rfl, rfl⟩

theorem runOrder_eq {x y : Run}
    (h : ((compare x.task y.task).then <| (compare x.place y.place).then <|
      (compare x.role y.role).then (compare x.entry y.entry)) = .eq) :
    x.task = y.task ∧ x.place = y.place ∧ x.role = y.role := by
  simp only [Ordering.then_eq_eq] at h
  exact ⟨Std.LawfulEqOrd.eq_of_compare h.1, Std.LawfulEqOrd.eq_of_compare h.2.1,
    Std.LawfulEqOrd.eq_of_compare h.2.2.1⟩

theorem filter_putRun_key {runs : List Run} {run : Run} {id : String} {p : Int64} {r : String}
    (h : EntryZeroRuns.atStep id p r run = false) :
    (putRun runs run).filter (EntryZeroRuns.atStep id p r) = runs.filter (EntryZeroRuns.atStep id p r) := by
  unfold putRun put
  have hf := @binarySearchFunc_found _ _ _ runs run
    (fun x y => (compare x.task y.task).then <| (compare x.place y.place).then <|
      (compare x.role y.role).then (compare x.entry y.entry))
  generalize binarySearchFunc runs run
    (fun x y => (compare x.task y.task).then <| (compare x.place y.place).then <|
      (compare x.role y.role).then (compare x.entry y.entry)) = q at hf
  obtain ⟨i, found⟩ := q
  cases found
  · simp only [Bool.false_eq_true, ↓reduceIte, List.filter_append, List.filter_cons, h]
    rw [← List.filter_append, List.take_append_drop]
  · obtain ⟨hi, hc⟩ := hf rfl
    simp only [↓reduceIte]
    refine filter_set_of_false (EntryZeroRuns.atStep id p r) h runs i fun hi' => ?_
    obtain ⟨h1, h2, h3⟩ := runOrder_eq hc
    simp only [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hi', Option.getD_some] at h1 h2 h3
    unfold EntryZeroRuns.atStep at h ⊢
    rw [h1, h2, h3]
    exact h

theorem atStep_false {run : Run} {id : String} {p : Int64} {role : String} (h : run.task = id → run.place ≠ p) :
    EntryZeroRuns.atStep id p role run = false := by
  unfold EntryZeroRuns.atStep
  by_cases ht : run.task = id
  · simp [h ht]
  · simp [ht]

/-! ### What an entry and a move on write of the rows and the runs -/

/-- An entry's rows: as they were, or one row of the entered task at its place put. -/
def RowsW (a b : List Row) (T : Task) : Prop :=
  b = a ∨ ∃ row : Row, row.task = T.id ∧ row.place = T.«at» ∧ b = putRow a row

/-- An entry's runs: as they were, each marked as before a children's wait, or one run of the entered task at its place
put. -/
def RunsW (a b : List Run) (T : Task) : Prop :=
  b = a ∨ b = a.map (fun run => { run with beforeWait := true }) ∨
    ∃ run : Run, run.task = T.id ∧ run.place = T.«at» ∧ b = putRun a run

theorem enteredRow_key (s : State) (t : Task) (step : LineStep) :
    (enteredRow s t step).1.task = t.id ∧ (enteredRow s t step).1.place = t.«at» := by
  have hk := @rowOf_key s.rows t.id t.«at» step.role
  unfold enteredRow
  generalize rowOf s.rows t.id t.«at» step.role = p at hk
  obtain ⟨found, kept⟩ := p
  dsimp only at hk ⊢
  have hbind : ∀ (x : Id ReviewRead) (f : ReviewRead → Id (Row × Bool)), (x >>= f) = f x := fun _ _ => rfl
  cases kept
  all_goals
    simp only [Bool.false_eq_true, ↓reduceIte, Id.run_bind, Id.run_pure, hbind]
    repeat' split
    all_goals first | exact ⟨rfl, rfl⟩ | exact ⟨(hk rfl).1, (hk rfl).2.1⟩

theorem by_prop {P Q R G : Prop} (h1 : P → Q) (h2 : ¬ P → R) (hq : Q → G) (hr : R → G) : G :=
  (Classical.em P).elim (fun p => hq (h1 p)) (fun p => hr (h2 p))

theorem by_bool {b : Bool} {Q R G : Prop} (h1 : b = true → Q) (h2 : b = false → R) (hq : Q → G) (hr : R → G) :
    G := by
  cases b
  · exact hr (h2 rfl)
  · exact hq (h1 rfl)

/-- An entry (`Entry`, `Proofs.lean`) writes the rows and the runs of the entered task at its place alone, or marks every
run as before a children's wait. -/
theorem entry_writes {B : Stepping} {i : Nat} {T' : Task} {mb : Bool} {c : Handoff} {reason : String}
    {ended : Notice} {suffix : List Effect} {s' : State} {effs : List Effect}
    (h : Entry B i T' mb c reason ended suffix s' effs) :
    RowsW B.s.rows s'.rows T' ∧ RunsW B.s.runs s'.runs T' := by
  have fin : ∀ {next : State} {last : Core.EffectID} {ra : List AgentOccupant} {pre suf : List Effect},
      EntryOutput next last ra pre suf s' effs → RowsW B.s.rows next.rows T' → RunsW B.s.runs next.runs T' →
      RowsW B.s.rows s'.rows T' ∧ RunsW B.s.runs s'.runs T' := by
    intro next last ra pre suf ho hr hn
    rw [ho.1]
    exact ⟨hr, hn⟩
  have hput : ∀ (W : State) (step : LineStep),
      RowsW B.s.rows
        (if (enteredRow W T' step).2 = true then putRow B.s.rows (enteredRow W T' step).1 else B.s.rows) T' := by
    intro W step
    split
    · exact Or.inr ⟨_, (enteredRow_key W T' step).1, (enteredRow_key W T' step).2, rfl⟩
    · exact Or.inl rfl
  unfold Entry at h
  dsimp only at h
  obtain ⟨h1, h2, h3, h4, h5, h6, h7⟩ := h
  cases hh : (retroHoldOf B.s T').2
  · cases hc : childrenHold B T' ended.phase
    · by_cases ha : (stepAt T' T'.«at»).1.phase = Accepting
      · exact fin (h3 hh hc ha) (Or.inl rfl) (Or.inr (Or.inr ⟨_, rfl, rfl, rfl⟩))
      · refine by_prop (h4 hh hc ha)
          (fun hb => And.intro (h5 hh hc ha hb) (And.intro (h6 hh hc ha hb) (h7 hh hc ha hb)))
          (fun ho => fin ho (hput _ _) (Or.inl rfl)) (fun hr => ?_)
        obtain ⟨i5, i6, i7⟩ := hr
        refine by_bool i5 (fun ht => And.intro (i6 ht) (i7 ht)) (fun ho => fin ho (hput _ _) (Or.inl rfl))
          (fun hr => ?_)
        obtain ⟨j6, j7⟩ := hr
        exact by_bool j6 j7 (fun ho => fin ho (hput _ _) (Or.inl rfl))
          (fun ho => fin ho (hput _ _) (Or.inr (Or.inr ⟨_, rfl, rfl, rfl⟩)))
    · exact fin (h2 hh hc) (Or.inl rfl) (Or.inr (Or.inl rfl))
  · exact fin (h1 hh) (Or.inl rfl) (Or.inl rfl)

theorem passAttested_rows_runs (st : Stepping) (j : Nat) :
    (passAttested st j).2.s.rows = st.s.rows ∧ (passAttested st j).2.s.runs = st.s.runs := by
  rw [passAttested_eq, recordThen_eq, passGate_eq]
  obtain ⟨t1, o1, r1, L1, e1⟩ :=
    mergeAttested_held { st with s.tasks := putTask st.s.tasks j (passRecorded st j).1 } j
  generalize mergeAttested { st with s.tasks := putTask st.s.tasks j (passRecorded st j).1 } j = R at e1 ⊢
  have hR : R.2.s.rows = st.s.rows ∧ R.2.s.runs = st.s.runs := by
    rw [e1]
    exact ⟨rfl, rfl⟩
  split
  · split
    · show (waitAttestation R.2 j).s.rows = st.s.rows ∧ (waitAttestation R.2 j).s.runs = st.s.runs
      obtain ⟨t2, o2, r2, L2, O2, e2⟩ := waitAttestation_held R.2 j
      rw [e2]
      exact hR
    · split
      · exact hR
      · exact hR
  · split
    · exact ⟨rfl, rfl⟩
    · exact ⟨rfl, rfl⟩

theorem tellEnded_rows_runs (st : Stepping) (n : Notice) :
    (tellEnded st n).s.rows = st.s.rows ∧ (tellEnded st n).s.runs = st.s.runs := by
  unfold tellEnded
  split <;> exact ⟨rfl, rfl⟩

theorem forget_rows_runs (st : Stepping) (task : String) :
    (forgetRunningAgent st task).s.rows = st.s.rows ∧ (forgetRunningAgent st task).s.runs = st.s.runs := by
  rw [forgetRunningAgent_spec]
  exact ⟨rfl, rfl⟩

/-- A move on of the task at `i` keeps the rows and the runs, or writes them as the entry of that task, moved on one
place, writes them. -/
theorem moveOn_writes (B : Stepping) (i : Nat) (c : Handoff) (n : Notice) (w : StepRecord)
    (hN : (B.s.tasks.map (·.id)).Nodup) :
    ((moveOn B i c n w).s.rows = B.s.rows ∧ (moveOn B i c n w).s.runs = B.s.runs) ∨
    ∃ T : Task, i < B.s.tasks.length ∧ T.id = (B.s.tasks.getD i default).id ∧
      T.«at» = (B.s.tasks.getD i default).«at» + 1 ∧
      RowsW B.s.rows (moveOn B i c n w).s.rows T ∧ RunsW B.s.runs (moveOn B i c n w).s.runs T := by
  have hP := passAttested_rows_runs B i
  have hF := passAttested_frameAt B i
  cases hh : (passAttested B i).1
  · have hat : i < B.s.tasks.length →
        ((passAttested B i).2.s.tasks.getD i default).«at» = (B.s.tasks.getD i default).«at» :=
      fun hi => (passAttested_through hi hh).2.2
    have hm := moveOn_through (c := c) (n := n) (w := w) hh
    dsimp only at hm
    rw [hm]
    generalize (passAttested B i).2 = B' at hP hF hat ⊢
    generalize hT : B'.s.tasks.getD i default = T
    split
    · left
      exact ⟨(tellEnded_rows_runs _ n).1.trans ((forget_rows_runs _ _).1.trans hP.1),
        (tellEnded_rows_runs _ n).2.trans ((forget_rows_runs _ _).2.trans hP.2)⟩
    · rename_i hlt
      right
      have hi' : i < B'.s.tasks.length := by
        rcases Nat.lt_or_ge i B'.s.tasks.length with h | hge
        · exact h
        · exfalso
          have hd : T = default := by
            rw [← hT, List.getD_eq_getElem?_getD, List.getElem?_eq_none hge]
            rfl
          subst hd
          exact hlt (by decide)
      have hi : i < B.s.tasks.length := by rw [← hF.1]; exact hi'
      have hN' : (B'.s.tasks.map (·.id)).Nodup := by rw [hF.2.1]; exact hN
      have hti : (taskIndex (Leaves B' T.id T.«at»).s.tasks ({ T with «at» := T.«at» + 1 } : Task).id).1 = i := by
        show (taskIndex B'.s.tasks T.id).1 = i
        rw [← hT, SettleFrame.taskIndex_nodup hN' hi']
      obtain ⟨-, -, -, hE⟩ := enters (B := Leaves B' T.id T.«at») (i := i) (T' := { T with «at» := T.«at» + 1 })
        (by show (B'.s.tasks.getD i default).id = T.id; rw [hT]) hti hi' false c "" n
      obtain ⟨hR, hU⟩ := entry_writes hE
      refine ⟨{ T with «at» := T.«at» + 1 }, hi, ?_, ?_, ?_, ?_⟩
      · show T.id = _
        rw [← hT]
        exact SettleFrame.getD_id hF.2.1 i
      · show T.«at» + 1 = _
        rw [← hT, hat hi]
      · rw [← hP.1]
        exact hR
      · rw [← hP.2]
        exact hU
  · left
    have hm := moveOn_held (c := c) (n := n) (w := w) hh
    rw [hm]
    obtain ⟨t1, o1, r1, L1, O1, e1⟩ := passAttested_heldFrame hh
    split
    · exact hP
    · exact hP

/-! ### L2 -/

/-- A move on keeps the marked row of a key whose place no task of its id stands below. The task's ids are distinct
(`C5Frames.DistinctTasks`, the input contract the loader holds: `plan.FromBlocks` refuses one id on two task blocks and
`plan_tasks` is keyed by task), and the place is not `Int64.minValue` (every place of a line is at least 1); the
witnesses `Counter.dup_moveOn` and `Counter.wrap_moveOn` refute the statement without either. -/
theorem rowAt_moveOn (B : Stepping) (i : Nat) (c : Handoff) (n : Notice) (w : StepRecord)
    (id : String) (p : Int64) (role : String) (hN : C5Frames.DistinctTasks B.s) (hmin : p ≠ Int64.minValue)
    (hm : (rowAt B.s.rows id p role).mainFailureRecorded = true)
    (hp : ∀ u ∈ B.s.tasks, u.id = id → p ≤ u.«at») :
    rowAt (moveOn B i c n w).s.rows id p role = rowAt B.s.rows id p role := by
  have _ := hm
  rcases moveOn_writes B i c n w hN with ⟨hr, -⟩ | ⟨T, hi, hid, hat, hR, -⟩
  · rw [hr]
  · rcases hR with hR | ⟨row, hrt, hrp, hR⟩
    · rw [hR]
    · have hne := moved_place_ne hi hp hmin hid hat
      unfold rowAt
      rw [hR, rowOf_putRow_key (keyM_false fun ht => by rw [hrp]; exact hne (hrt ▸ ht))]

/-- A move on keeps the entry `entryRun` reads, and whether it finds one, at a place no task of its id stands below:
the run a move on puts is at the moved task's new place. Hypotheses as `rowAt_moveOn`'s. -/
theorem entryRun_moveOn (B : Stepping) (i : Nat) (c : Handoff) (n : Notice) (w : StepRecord)
    (id : String) (p : Int64) (role : String) (hN : C5Frames.DistinctTasks B.s) (hmin : p ≠ Int64.minValue)
    (hp : ∀ u ∈ B.s.tasks, u.id = id → p ≤ u.«at») :
    (entryRun (moveOn B i c n w).s.runs id p role).1.entry = (entryRun B.s.runs id p role).1.entry ∧
    (entryRun (moveOn B i c n w).s.runs id p role).2 = (entryRun B.s.runs id p role).2 := by
  rcases moveOn_writes B i c n w hN with ⟨-, hr⟩ | ⟨T, hi, hid, hat, -, hU⟩
  · rw [hr]
    exact ⟨rfl, rfl⟩
  · rcases hU with hU | hU | ⟨run, hrt, hrp, hU⟩
    · rw [hU]
      exact ⟨rfl, rfl⟩
    · rw [hU]
      exact entryRun_beforeWait _ _ _ _
    · have hne := moved_place_ne hi hp hmin hid hat
      rw [hU, entryRun_filter (putRun _ _),
        filter_putRun_key (atStep_false fun ht => by rw [hrp]; exact hne (hrt ▸ ht)), ← entryRun_filter]
      exact ⟨rfl, rfl⟩

/-! ### A pass of the settle of the attestations -/

theorem settlePass_eq' (st : Stepping) :
    settlePass st = if (!st.s.attests || st.s.lingers) = true then st
      else Id.run (forIn (finishAttested st).s.tasks (finishAttested st)
        (SettleAttest.settleBody (finishAttested st).s)) := by
  unfold settlePass
  rfl

/-- One pass of the settle's loop over the task `t`: it leaves the stepping, rejoins the task of `t`'s id, or moves it
on. -/
theorem settleBody_shape (settled : State) (t : Task) (x : Stepping) :
    ∃ y, SettleAttest.settleBody settled t x = pure (ForInStep.yield y) ∧
      (y = x ∨ y = rejoinAttester x (taskIndex x.s.tasks t.id).1 ∨
        ∃ c n w, y = moveOn x (taskIndex x.s.tasks t.id).1 c n w) := by
  unfold SettleAttest.settleBody
  rcases h : taskIndex x.s.tasks t.id with ⟨ti, b⟩
  dsimp only [Id.run, pure, bind]
  repeat' split
  all_goals first
    | exact ⟨_, rfl, Or.inl rfl⟩
    | exact ⟨_, rfl, Or.inr (Or.inl rfl)⟩
    | exact ⟨_, rfl, Or.inr (Or.inr ⟨_, _, _, rfl⟩)⟩

/-- A loop over a list keeps a property of the suffix it has still to read and the state it holds. -/
theorem forIn_suffix {α β : Type} (f : α → β → Id (ForInStep β)) (I : List α → β → Prop) (G : β → Prop)
    (hG : ∀ l x, I l x → G x)
    (hs : ∀ t l x, I (t :: l) x → ∃ y, (f t x = pure (ForInStep.yield y) ∨ f t x = pure (ForInStep.done y)) ∧ I l y) :
    ∀ (l : List α) (x : β), I l x → G (Id.run (forIn l x f))
  | [], x, h => hG [] x h
  | t :: l, x, h => by
    obtain ⟨y, hy | hy, hI⟩ := hs t l x h
    · rw [List.forIn_cons, hy]
      exact forIn_suffix f I G hG hs l y hI
    · rw [List.forIn_cons, hy]
      exact hG l y hI

theorem taskIndex_mem {l : List Task} {id : String} (h : id ∈ l.map (·.id)) : (taskIndex l id).2 = true := by
  rw [SettleFrame.taskIndex_eq]
  obtain ⟨u, hu, rfl⟩ := List.mem_map.mp h
  rcases hf : l.findIdx? (fun t => t.id == u.id) with _ | j
  · exfalso
    rw [List.findIdx?_eq_none_iff] at hf
    simpa using hf u hu
  · rw [hf]

/-- Every task of `y` stands where `x`'s task at its index stood, for each index whose task is of id `id` (`hD`), and
the ids are `x`'s: so every task of id `id` of `y` stands at `p` or above where `x`'s do. -/
theorem above_of {x y : Stepping} {id : String} {p : Int64} (hids : y.s.tasks.map (·.id) = x.s.tasks.map (·.id))
    (hD : ∀ k, (x.s.tasks.getD k default).id = id →
      SettleFrame.DoneOrSame (x.s.tasks.getD k default) (y.s.tasks.getD k default))
    (hx : ∀ u ∈ x.s.tasks, u.id = id → p ≤ u.«at») : ∀ u ∈ y.s.tasks, u.id = id → p ≤ u.«at» := by
  intro u hu hid
  obtain ⟨k, hk, rfl⟩ := List.getElem_of_mem hu
  have hlen : y.s.tasks.length = x.s.tasks.length := SettleFrame.length_of_ids hids
  have hgy : y.s.tasks.getD k default = y.s.tasks[k] := by
    rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hk]
    rfl
  have hidk : (x.s.tasks.getD k default).id = id := by
    rw [← SettleFrame.getD_id hids k, hgy]
    exact hid
  have hat : y.s.tasks[k].«at» = (x.s.tasks.getD k default).«at» := by
    rw [← hgy]
    rcases hD k hidk with hd | ⟨-, hd⟩ <;> rw [hd]
  rw [hat]
  exact hx _ (getD_mem (by rw [← hlen]; exact hk)) hidk

theorem above_frame {x y : Stepping} {j : Nat} {id : String} {p : Int64} (hF : SettleFrame.Frame j x y)
    (hj : (x.s.tasks.getD j default).id ≠ id) (hx : ∀ u ∈ x.s.tasks, u.id = id → p ≤ u.«at») :
    ∀ u ∈ y.s.tasks, u.id = id → p ≤ u.«at» :=
  above_of hF.1.2.2.1 (fun k hk => hF.2 k (by rintro rfl; exact hj hk)) hx

/-- A pass of the settle of the attestations keeps the marked row of a key whose place no task of its id stands below.
Each of its visits reads one task, by id: a visit of another id writes rows of that id alone; the visit of the key's id
rejoins its task, which keeps a marked row (`rejoinedRow`), or moves it on, from a place at or above the key's, to the
place after it. Hypotheses as `rowAt_moveOn`'s; the witness `Counter.dup_settle` refutes the statement without distinct
ids. -/
theorem rowAt_settlePass (st : Stepping) (id : String) (p : Int64) (role : String)
    (hN : C5Frames.DistinctTasks st.s) (hmin : p ≠ Int64.minValue)
    (hm : (rowAt st.s.rows id p role).mainFailureRecorded = true)
    (hp : ∀ u ∈ st.s.tasks, u.id = id → p ≤ u.«at») :
    rowAt (settlePass st).s.rows id p role = rowAt st.s.rows id p role := by
  rw [settlePass_eq']
  split
  · rfl
  · have hN' : (st.s.tasks.map (·.id)).Nodup := hN
    have hW := SettleFrame.whole_finishAttested st
    have hids0 : (finishAttested st).s.tasks.map (·.id) = st.s.tasks.map (·.id) := hW.1.2.2.1
    have hrows0 : (finishAttested st).s.rows = st.s.rows := by
      obtain ⟨t1, o1, r1, L1, e1⟩ := finishRounds_held (st.s.tasks.length + 1) st
      show (finishRounds (st.s.tasks.length + 1) st).s.rows = st.s.rows
      rw [e1]
    refine forIn_suffix (SettleAttest.settleBody (finishAttested st).s)
      (fun l x => (l.map (·.id)).Nodup ∧ (∀ u ∈ l, u.id ∈ st.s.tasks.map (·.id)) ∧
        x.s.tasks.map (·.id) = st.s.tasks.map (·.id) ∧ rowAt x.s.rows id p role = rowAt st.s.rows id p role ∧
        (id ∈ l.map (·.id) → ∀ u ∈ x.s.tasks, u.id = id → p ≤ u.«at»))
      (fun x => rowAt x.s.rows id p role = rowAt st.s.rows id p role) (fun _ _ h => h.2.2.2.1) ?_ _ _ ?_
    · intro t l x ⟨hNl, hmem, hids, hrow, habove⟩
      obtain ⟨y, hy, hcase⟩ := settleBody_shape (finishAttested st).s t x
      refine ⟨y, Or.inl hy, ?_⟩
      have htl : t.id ∉ l.map (·.id) := (List.nodup_cons.mp (by rw [← List.map_cons]; exact hNl)).1
      have hNl' : (l.map (·.id)).Nodup := (List.nodup_cons.mp (by rw [← List.map_cons]; exact hNl)).2
      have hmem' : ∀ u ∈ l, u.id ∈ st.s.tasks.map (·.id) := fun u hu => hmem u (List.mem_cons_of_mem _ hu)
      have hmx : (rowAt x.s.rows id p role).mainFailureRecorded = true := by rw [hrow]; exact hm
      have hNx : (x.s.tasks.map (·.id)).Nodup := by rw [hids]; exact hN'
      have htx : t.id ∈ x.s.tasks.map (·.id) := by rw [hids]; exact hmem t List.mem_cons_self
      have hfound := taskIndex_mem htx
      have hjl : (taskIndex x.s.tasks t.id).1 < x.s.tasks.length := SettleFrame.taskIndex_bound hfound
      have hjid : (x.s.tasks.getD (taskIndex x.s.tasks t.id).1 default).id = t.id :=
        SettleFrame.taskIndex_found hfound
      generalize (taskIndex x.s.tasks t.id).1 = j at hjl hjid hcase
      have hnext : ∀ y, SettleFrame.Frame j x y → id ∈ l.map (·.id) → ∀ u ∈ y.s.tasks, u.id = id → p ≤ u.«at» := by
        intro y hF hl
        have hne : t.id ≠ id := fun he => htl (by rw [he]; exact hl)
        exact above_frame hF (by rw [hjid]; exact hne)
          (habove (by rw [List.map_cons]; exact List.mem_cons_of_mem _ hl))
      rcases hcase with rfl | rfl | ⟨c, n, w, rfl⟩
      · exact ⟨hNl', hmem', hids, hrow, fun hl => habove (by rw [List.map_cons]; exact List.mem_cons_of_mem _ hl)⟩
      · have hF := (SettleFrame.rejoin_frame x j).1
        exact ⟨hNl', hmem', hF.1.2.2.1.trans hids, (rowAt_rejoin x j hmx).trans hrow, hnext _ hF⟩
      · have hF := (SettleFrame.moveOn_frame x j c n w hjl hNx).1
        refine ⟨hNl', hmem', hF.1.2.2.1.trans hids, Eq.trans ?_ hrow, hnext _ hF⟩
        rcases moveOn_writes x j c n w hNx with ⟨hr, -⟩ | ⟨T, hi, hid, hat, hR, -⟩
        · rw [hr]
        · rcases hR with hR | ⟨row, hrt, hrp, hR⟩
          · rw [hR]
          · have hkey : keyM id p role row = false := keyM_false fun ht => by
              have hT : T.id = id := hrt.symm.trans ht
              have htid : t.id = id := hjid.symm.trans (hid.symm.trans hT)
              have hab := habove (by rw [List.map_cons, ← htid]; exact List.mem_cons_self)
              rw [hrp]
              exact moved_place_ne hi hab hmin hid hat hT
            unfold rowAt
            rw [hR, rowOf_putRow_key hkey]
    · refine ⟨by rw [hids0]; exact hN', fun u hu => by rw [← hids0]; exact List.mem_map_of_mem hu, hids0,
        by unfold rowAt; rw [hrows0], fun _ => above_of hids0 (fun k _ => hW.2 k) hp⟩

/-! ## L5: the move on's own task -/

/-- The fields of a task a pass and a finish keep: its id, line, needs, join attempt, pass count and place. -/
def key6 (t : Task) : String × List LineStep × List String × Int64 × Int64 × Int64 :=
  (t.id, t.line, t.needs, t.joinAttempt, t.pass, t.«at»)

theorem getD_key {a b : List Task} (h : b.map key6 = a.map key6) (k : Nat) :
    key6 (b.getD k default) = key6 (a.getD k default) := by
  have h' := congrArg (fun m => m[k]?) h
  simp only [List.getElem?_map] at h'
  simp only [List.getD_eq_getElem?_getD]
  cases hb : b[k]? <;> cases ha : a[k]? <;> simp_all <;> rfl

theorem map_key_set {l : List Task} {j : Nat} {x : Task} (h : key6 x = key6 (l.getD j default)) :
    (l.set j x).map key6 = l.map key6 := by
  rw [List.map_set]
  conv => rhs; rw [← SettleFrame.set_getD_self l j, List.map_set]
  rw [h]

theorem map_key_doneEvery {a b : List Task} (h : DoneEvery a b) : b.map key6 = a.map key6 := by
  have e : ∀ k, key6 (b.getD k default) = key6 (a.getD k default) := by
    intro k
    rcases h.2.2 k with hk | hk <;> rw [hk] <;> rfl
  apply List.ext_getElem (by simp [h.1])
  intro k hb ha
  simp only [List.getElem_map]
  have := e k
  rwa [List.getD_eq_getElem?_getD, List.getD_eq_getElem?_getD, List.getElem?_eq_getElem (by simpa using hb),
    List.getElem?_eq_getElem (by simpa using ha), Option.getD_some, Option.getD_some] at this

theorem passRecorded_key (st : Stepping) (ti : Nat) :
    key6 (passRecorded st ti).1 = key6 (st.s.tasks.getD ti default) := by
  unfold passRecorded
  dsimp only
  split
  · split <;> split <;> split <;> rfl
  · rfl

/-- A pass, the merge's gate and the wait it leaves keep every task's id, line, needs, join attempt, pass count and
place. -/
theorem passAttested_key (st : Stepping) (j : Nat) :
    (passAttested st j).2.s.tasks.map key6 = st.s.tasks.map key6 := by
  rw [passAttested_eq, recordThen_eq, passGate_eq]
  have hR := passRecorded_key st j
  have hP : (putTask st.s.tasks j (passRecorded st j).1).map key6 = st.s.tasks.map key6 := map_key_set hR
  have hM : (mergeAttested { st with s.tasks := putTask st.s.tasks j (passRecorded st j).1 } j).2.s.tasks.map key6 =
      (putTask st.s.tasks j (passRecorded st j).1).map key6 :=
    map_key_doneEvery (mergeAttested_tasks _ j)
  generalize mergeAttested { st with s.tasks := putTask st.s.tasks j (passRecorded st j).1 } j = R at hM ⊢
  split
  · split
    · obtain ⟨-, -, -, -, ht, -⟩ := waitAttestation_withdraws R.2 j
      show (waitAttestation R.2 j).s.tasks.map key6 = _
      rw [ht, map_key_set (x := { R.2.s.tasks.getD j default with wait := WaitAttestation }) rfl, hM, hP]
    · split
      · show (putTask R.2.s.tasks j _).map key6 = _
        rw [putTask, map_key_set (x := { R.2.s.tasks.getD j default with wait := "" }) rfl, hM, hP]
      · show R.2.s.tasks.map key6 = _
        rw [hM, hP]
  · split
    · show (putTask st.s.tasks j _).map key6 = _
      rw [putTask, map_key_set (x := { (passRecorded st j).1 with wait := "" }) hR]
    · rfl

/-- The fields of a task the reading of a recorded failure reads of the tasks (`namedFailed`, `onMainFailure`): its id,
needs and line, and whether its work is on main. -/
def mview (u : Task) : String × List String × List LineStep × String × Bool × Bool :=
  (u.id, u.needs, u.line, u.pullState, u.pullMergedIntoIssueBase, u.passedHeadOnMain)

/-- The task an entry writes (`Entry`): the entered task, with its state, its told retro holds or its wait for an agent
written, and nothing else. -/
def EntryTask (T X : Task) : Prop :=
  X.id = T.id ∧ X.line = T.line ∧ X.needs = T.needs ∧ X.joinAttempt = T.joinAttempt ∧ X.pass = T.pass ∧
    X.«at» = T.«at» ∧ (X.wait = T.wait ∨ X.wait = WaitAgent) ∧ mview X = mview T

theorem EntryTask.refl (T : Task) : EntryTask T T := ⟨rfl, rfl, rfl, rfl, rfl, rfl, Or.inl rfl, rfl⟩

theorem entry_task {B : Stepping} {i : Nat} {T' : Task} {mb : Bool} {c : Handoff} {reason : String}
    {ended : Notice} {suffix : List Effect} {s' : State} {effs : List Effect}
    (h : Entry B i T' mb c reason ended suffix s' effs) :
    ∃ X, s'.tasks = B.s.tasks.set i X ∧ EntryTask T' X := by
  have fin : ∀ {next : State} {last : Core.EffectID} {ra : List AgentOccupant} {pre suf : List Effect},
      EntryOutput next last ra pre suf s' effs → (∃ X, next.tasks = B.s.tasks.set i X ∧ EntryTask T' X) →
      ∃ X, s'.tasks = B.s.tasks.set i X ∧ EntryTask T' X := by
    intro next last ra pre suf ho hn
    rw [ho.1]
    exact hn
  have hw : EntryTask T' (if HoldPoint T' then { T' with retroHeldTold := [] } else T') := by
    split
    · exact ⟨rfl, rfl, rfl, rfl, rfl, rfl, Or.inl rfl, rfl⟩
    · exact EntryTask.refl T'
  obtain ⟨w1, w2, w3, w4, w5, w6, w7, w8⟩ := hw
  unfold Entry at h
  dsimp only at h
  obtain ⟨h1, h2, h3, h4, h5, h6, h7⟩ := h
  cases hh : (retroHoldOf B.s T').2
  · cases hc : childrenHold B T' ended.phase
    · by_cases ha : (stepAt T' T'.«at»).1.phase = Accepting
      · exact fin (h3 hh hc ha) ⟨_, rfl, EntryTask.refl T'⟩
      · refine by_prop (h4 hh hc ha)
          (fun hb => And.intro (h5 hh hc ha hb) (And.intro (h6 hh hc ha hb) (h7 hh hc ha hb)))
          (fun ho => fin ho ⟨_, rfl, w1, w2, w3, w4, w5, w6, Or.inr rfl, w8⟩) (fun hr => ?_)
        obtain ⟨i5, i6, i7⟩ := hr
        refine by_bool i5 (fun ht => And.intro (i6 ht) (i7 ht))
          (fun ho => fin ho ⟨_, rfl, w1, w2, w3, w4, w5, w6, w7, w8⟩) (fun hr => ?_)
        obtain ⟨j6, j7⟩ := hr
        exact by_bool j6 j7 (fun ho => fin ho ⟨_, rfl, w1, w2, w3, w4, w5, w6, w7, w8⟩)
          (fun ho => fin ho ⟨_, rfl, w1, w2, w3, w4, w5, w6, w7, w8⟩)
    · exact fin (h2 hh hc) ⟨_, rfl, rfl, rfl, rfl, rfl, rfl, rfl, Or.inl rfl, rfl⟩
  · exact fin (h1 hh) ⟨_, rfl, rfl, rfl, rfl, rfl, rfl, rfl, Or.inl rfl, rfl⟩

theorem emit_tasks (st : Stepping) (e : Effect) : (emit st e).2.s.tasks = st.s.tasks := rfl

theorem tellEnded_tasks (st : Stepping) (n : Notice) : (tellEnded st n).s.tasks = st.s.tasks := by
  unfold tellEnded
  split <;> rfl

theorem stepsPassed_doneState (s : State) (t : Task) : stepsPassed { t with state := doneState s t } = true := by
  unfold stepsPassed doneState
  split <;> simp [TaskPassed, TaskDone, TaskVerifying]

/-- A step place is at most the line's length. -/
theorem at_le_of_stepAt {t : Task} {p : Int64} (h : (stepAt t p).2 = true) : p ≤ Int64.ofNat t.line.length := by
  unfold stepAt at h
  split at h
  · exact absurd h Bool.false_ne_true
  · rename_i hc
    simp only [Bool.or_eq_true, decide_eq_true_eq, not_or, gt_iff_lt] at hc
    have h2 := hc.2
    rw [Int64.lt_iff_toInt_lt] at h2
    rw [Int64.le_iff_toInt_le]
    omega

/-- A place at most a line's length below `2 ^ 62` moves on to a later place. -/
theorem lt_succ_of_le_len {a : Int64} {n : Nat} (h : a ≤ Int64.ofNat n) (hn : n < 2 ^ 62) : a < a + 1 := by
  rw [Int64.le_iff_toInt_le, Int64.toInt_ofNat'] at h
  rw [Int64.lt_iff_toInt_lt, Int64.toInt_add]
  have h1 : (1 : Int64).toInt = 1 := by decide
  rw [h1]
  have hs : Int64.size = 2 ^ 64 := by decide
  try simp only [hs] at h
  try simp only [hs]
  have := Int64.le_toInt a
  have := Int64.toInt_le a
  have hmax : Int64.maxValue.toInt = 9223372036854775807 := by decide
  have hmin : Int64.minValue.toInt = -9223372036854775808 := by decide
  simp only [Int.bmod] at h ⊢
  split at h <;> split <;> omega

/-- A move on leaves the task at its index with its id, line, needs, join attempt, pass count and place, waiting for
its attestation or with every step passed; or enters it one place on, waiting for nothing or for its agent. -/
theorem moveOn_task_shape (B : Stepping) (i : Nat) (c : Handoff) (n : Notice) (w : StepRecord)
    (hi : i < B.s.tasks.length) (hN : (B.s.tasks.map (·.id)).Nodup) :
    (key6 ((moveOn B i c n w).s.tasks.getD i default) = key6 (B.s.tasks.getD i default) ∧
      (((moveOn B i c n w).s.tasks.getD i default).wait = WaitAttestation ∨
        stepsPassed ((moveOn B i c n w).s.tasks.getD i default) = true)) ∨
    (((moveOn B i c n w).s.tasks.getD i default).id = (B.s.tasks.getD i default).id ∧
      ((moveOn B i c n w).s.tasks.getD i default).line = (B.s.tasks.getD i default).line ∧
      ((moveOn B i c n w).s.tasks.getD i default).needs = (B.s.tasks.getD i default).needs ∧
      ((moveOn B i c n w).s.tasks.getD i default).joinAttempt = (B.s.tasks.getD i default).joinAttempt ∧
      ((moveOn B i c n w).s.tasks.getD i default).pass = (B.s.tasks.getD i default).pass ∧
      ((moveOn B i c n w).s.tasks.getD i default).«at» = (B.s.tasks.getD i default).«at» + 1 ∧
      (((moveOn B i c n w).s.tasks.getD i default).wait = "" ∨
        ((moveOn B i c n w).s.tasks.getD i default).wait = WaitAgent)) := by
  have hK := passAttested_key B i
  have hT := getD_key hK i
  cases hh : (passAttested B i).1
  · obtain ⟨-, hw0, -⟩ := passAttested_through hi hh
    have hm := moveOn_through (c := c) (n := n) (w := w) hh
    dsimp only at hm
    rw [hm]
    have hlen' : i < (passAttested B i).2.s.tasks.length := by
      have := congrArg List.length hK
      simp only [List.length_map] at this
      rw [this]
      exact hi
    have hN' : ((passAttested B i).2.s.tasks.map (·.id)).Nodup := by
      rw [(passAttested_frameAt B i).2.1]
      exact hN
    generalize (passAttested B i).2 = B' at hT hlen' hN' hw0 ⊢
    generalize hTd : B'.s.tasks.getD i default = T' at hT hw0 ⊢
    split
    · left
      rw [emit_tasks, tellEnded_tasks]
      show key6 ((B'.s.tasks.set i { T' with state := doneState B'.s T' }).getD i default) = _ ∧ _
      rw [SettleFrame.getD_set_self hlen']
      exact ⟨hT, Or.inr (stepsPassed_doneState _ _)⟩
    · right
      have hti : (taskIndex (Leaves B' T'.id T'.«at»).s.tasks ({ T' with «at» := T'.«at» + 1 } : Task).id).1 = i := by
        show (taskIndex B'.s.tasks T'.id).1 = i
        rw [← hTd, SettleFrame.taskIndex_nodup hN' hlen']
      obtain ⟨-, -, -, hE⟩ := enters (B := Leaves B' T'.id T'.«at») (i := i) (T' := { T' with «at» := T'.«at» + 1 })
        (by show (B'.s.tasks.getD i default).id = T'.id; rw [hTd]) hti hlen' false c "" n
      obtain ⟨X, hX, x1, x2, x3, x4, x5, x6, x7, -⟩ := entry_task hE
      rw [Leaves_tasks] at hX
      rw [emit_tasks, hX, SettleFrame.getD_set_self hlen']
      simp only [key6, Prod.mk.injEq] at hT
      obtain ⟨t1, t2, t3, t4, t5, t6⟩ := hT
      refine ⟨x1.trans t1, x2.trans t2, x3.trans t3, x4.trans t4, x5.trans t5, by rw [x6]; show T'.«at» + 1 = _; rw [t6],
        ?_⟩
      rcases x7 with x7 | x7
      · left
        rw [x7]
        exact hw0
      · exact Or.inr x7
  · left
    have hm := moveOn_held (c := c) (n := n) (w := w) hh
    rw [hm]
    have hw := passAttested_held_wait hi hh
    split
    · exact ⟨hT, Or.inl hw⟩
    · exact ⟨hT, Or.inl hw⟩

/-- L5: a move on of the task at `i`, at a step of its line, goes on as after a pass: no return counted, no earlier
place, one place on or waiting for its attestation at its place, or with every step passed; and it keeps the task's
id, line, needs, join attempt and the number of tasks. -/
theorem task_moveOn (B : Stepping) (i : Nat) (c : Handoff) (n : Notice) (w : StepRecord)
    (hN : C5Frames.DistinctTasks B.s) (hi : i < B.s.tasks.length)
    (hstep : (stepAt (B.s.tasks.getD i default) (B.s.tasks.getD i default).«at»).2 = true)
    (hlen : (B.s.tasks.getD i default).line.length < 2 ^ 62) :
    let T := B.s.tasks.getD i default
    let M := (moveOn B i c n w).s.tasks.getD i default
    MergedNeverBack.GoesOnAsPass T M ∧ M.id = T.id ∧ M.line = T.line ∧ M.needs = T.needs ∧
      M.joinAttempt = T.joinAttempt ∧ (M.wait = WaitAttestation → M.«at» = T.«at») ∧
      (moveOn B i c n w).s.tasks.length = B.s.tasks.length := by
  intro T M
  have hlenM : (moveOn B i c n w).s.tasks.length = B.s.tasks.length :=
    SettleFrame.length_of_ids (SettleFrame.moveOn_frame B i c n w hi hN).1.1.2.2.1
  rcases moveOn_task_shape B i c n w hi hN with ⟨hk, hw⟩ | ⟨h1, h2, h3, h4, h5, h6, h7⟩
  · simp only [key6, Prod.mk.injEq] at hk
    obtain ⟨h1, h2, h3, h4, h5, h6⟩ := hk
    exact ⟨⟨h5, by show T.«at» ≤ M.«at»; rw [h6]; exact Int64.le_refl _, Or.inr hw⟩, h1, h2, h3, h4,
      fun _ => h6, hlenM⟩
  · have hlt : T.«at» < T.«at» + 1 := lt_succ_of_le_len (at_le_of_stepAt hstep) hlen
    have hle : T.«at» ≤ T.«at» + 1 :=
      Int64.le_iff_toInt_le.mpr (Int.le_of_lt (Int64.lt_iff_toInt_lt.mp hlt))
    refine ⟨⟨h5, by show T.«at» ≤ M.«at»; rw [h6]; exact hle, Or.inl (by show T.«at» < M.«at»; rw [h6]; exact hlt)⟩,
      h1, h2, h3, h4, fun hw => ?_, hlenM⟩
    exfalso
    rcases h7 with h7 | h7 <;> rw [h7] at hw <;> exact absurd hw (by decide)

/-! ## L3 and L4: the settle of the attestations and the task whose failure stood -/

theorem endingOf_end (s : State) (t : Task) (p : Phase) (row : Row) (entry : Run) :
    (endingOf s t p row entry).2.task = t.id ∧ (endingOf s t p row entry).2.place = t.«at» ∧
      (endingOf s t p row entry).2.returnedTo = 0 := by
  unfold endingOf
  dsimp only [Id.run, pure, bind]
  split <;> exact ⟨rfl, rfl, rfl⟩

/-- One pass of the settle's loop over the task `t`, by its branches: it leaves the stepping; it rejoins the task of
`t`'s id, which implements nothing and whose join is ready, idle with a join no longer current, or waiting for its
attestation at a step of its line with a join no longer current or no recorded failure of work on main; or it moves
that task on, waiting for its attestation at a step of its line, ending the run of `t`'s step at `t`'s place, returned
nowhere, and failed where the row's failure was recorded as defects of work on main. -/
theorem settleBody_cases (settled : State) (t : Task) (x : Stepping) :
    ∃ y, SettleAttest.settleBody settled t x = pure (ForInStep.yield y) ∧
      (y = x ∨
       (y = rejoinAttester x (taskIndex x.s.tasks t.id).1 ∧ implements t = false ∧
         (joinedCurrent settled.tasks t = false ∧ (t.state = TaskPassed ∨ t.state = TaskRunning ∧ t.wait = "") ∨
          t.state = TaskRunning ∧ t.wait = WaitAttestation ∧ (stepAt t t.«at»).2 = true ∧
            (joinedCurrent settled.tasks t = false ∨
              mergedFailure x.s t (rowAt x.s.rows t.id t.«at» (stepRole t)) = false)) ∧
         (joinInputs settled.tasks t).2 = true) ∨
       (∃ c n w, y = moveOn x (taskIndex x.s.tasks t.id).1 c n w ∧ t.state = TaskRunning ∧
         t.wait = WaitAttestation ∧ (stepAt t t.«at»).2 = true ∧ w.task = t.id ∧ w.place = t.«at» ∧
         w.returnedTo = 0 ∧
         (mergedFailure x.s t (rowAt x.s.rows t.id t.«at» (stepRole t)) = true → w.result = ResultFailed))) := by
  unfold SettleAttest.settleBody
  rcases hti : taskIndex x.s.tasks t.id with ⟨ti, b⟩
  rcases hj : joinInputs settled.tasks t with ⟨ins, ready⟩
  have hsr : (stepAt t t.«at»).2 = true → stepRole t = (stepAt t t.«at»).1.role := by
    intro hok
    unfold stepRole
    rcases hs : stepAt t t.«at» with ⟨step, ok⟩
    rw [hs] at hok
    dsimp only at hok ⊢
    rw [hok]
    rfl
  rcases hs : stepAt t t.«at» with ⟨step, ok⟩
  rw [hs] at hsr
  dsimp only at hsr
  dsimp only [Id.run, pure, bind]
  split
  · rename_i h1
    simp only [Bool.and_eq_true, Bool.not_eq_true', Bool.or_eq_true, beq_iff_eq] at h1
    obtain ⟨⟨⟨⟨hi, hrd⟩, hst⟩, hjc⟩, -⟩ := h1
    refine ⟨_, rfl, Or.inr (Or.inl ⟨rfl, hi, Or.inl ⟨hjc, ?_⟩, by first | exact hrd | (rw [hj]; exact hrd)⟩)⟩
    rcases hst with h | ⟨⟨h, h'⟩, -⟩
    · exact Or.inl h
    · exact Or.inr ⟨h, h'⟩
  · rename_i h1
    split
    · exact ⟨_, rfl, Or.inl rfl⟩
    · rename_i h2
      have hr : t.state = TaskRunning := Classical.byContradiction fun hc => h2 (by simp [hc])
      have hw : t.wait = WaitAttestation := Classical.byContradiction fun hc => h2 (by simp [hc])
      have hok : ok = true := Classical.byContradiction fun hc => h2 (by simp [hc])
      have hrdy : ready = true := Classical.byContradiction fun hc => h2 (by simp [hc])
      have hrole := hsr hok
      split
      · exact ⟨_, rfl, Or.inl rfl⟩
      · split
        · rename_i h4
          simp only [Bool.and_eq_true, Bool.not_eq_true', Bool.or_eq_true] at h4
          have hrej : joinedCurrent settled.tasks t = false ∨
              mergedFailure x.s t (rowAt x.s.rows t.id t.«at» (stepRole t)) = false := by
            rcases h4.2 with h | ⟨h, -⟩
            · exact Or.inl h
            · right
              unfold mayRejoinAttester at h
              simpa using h
          exact ⟨_, rfl, Or.inr (Or.inl ⟨rfl, h4.1, Or.inr ⟨hr, hw, by first | exact hok | (rw [hs]; exact hok), hrej⟩,
            by first | exact hrdy | (rw [hj]; exact hrdy)⟩)⟩
        · split
          · exact ⟨_, rfl, Or.inl rfl⟩
          · rcases hh : handoffOf step.phase with ⟨word, writer⟩
            rcases hen : entryRun x.s.runs t.id t.«at» step.role with ⟨entry, er⟩
            dsimp only
            have he := endingOf_end x.s t step.phase (rowAt x.s.rows t.id t.«at» step.role) entry
            rcases hend : endingOf x.s t step.phase (rowAt x.s.rows t.id t.«at» step.role) entry with
              ⟨ended, worked⟩
            rw [hend] at he
            obtain ⟨e1, e2, e3⟩ := he
            dsimp only
            refine ⟨_, rfl, Or.inr (Or.inr ⟨_, _, _, rfl, hr, hw, hok, ?_, ?_, ?_, ?_⟩)⟩
            · split <;> exact e1
            · split <;> exact e2
            · split <;> exact e3
            · intro hm
              rw [hrole] at hm
              simp only [hm, ↓reduceIte]

/-- What the settle's pass over another task keeps of the key of task `id`: its row and the entry `entryRun` reads. -/
def KeyFix (a b : Stepping) (id : String) (p : Int64) (role : String) : Prop :=
  rowAt b.s.rows id p role = rowAt a.s.rows id p role ∧
    (entryRun b.s.runs id p role).1.entry = (entryRun a.s.runs id p role).1.entry ∧
    (entryRun b.s.runs id p role).2 = (entryRun a.s.runs id p role).2

theorem KeyFix.refl (a : Stepping) (id : String) (p : Int64) (role : String) : KeyFix a a id p role :=
  ⟨rfl, rfl, rfl⟩

theorem KeyFix.trans {a b c : Stepping} {id : String} {p : Int64} {role : String} (h1 : KeyFix a b id p role)
    (h2 : KeyFix b c id p role) : KeyFix a c id p role :=
  ⟨h2.1.trans h1.1, h2.2.1.trans h1.2.1, h2.2.2.trans h1.2.2⟩

theorem rowOf_map_fix (g : Row → Row) {id : String} {p : Int64} {role : String}
    (hkey : ∀ r, keyM id p role (g r) = keyM id p role r) (hfix : ∀ r, keyM id p role r = true → g r = r) :
    ∀ rows : List Row, rowOf (rows.map g) id p role = rowOf rows id p role
  | [] => rfl
  | x :: rows => by
    rw [List.map_cons, rowOf_cons, rowOf_cons]
    have hk : ((g x).task == id && (g x).place == p && (g x).role == role) =
        (x.task == id && x.place == p && x.role == role) := hkey x
    rw [hk]
    split
    · rename_i hx
      rw [hfix x hx]
    · exact rowOf_map_fix g hkey hfix rows

/-- A rejoin of the task at `j` keeps the key of any other task. -/
theorem keyFix_rejoin (x : Stepping) (j : Nat) {id : String} {p : Int64} {role : String}
    (hne : (x.s.tasks.getD j default).id ≠ id) : KeyFix x (rejoinAttester x j) id p role := by
  unfold rejoinAttester
  dsimp only [Id.run, pure, bind]
  split
  · exact KeyFix.refl _ _ _ _
  · refine ⟨?_, ?_, ?_⟩
    · unfold rowAt
      simp only [emit, clearRejoinedRound_eq, (mootOwed_rows_runs _ _ _).1]
      rw [rowOf_map_fix _ (fun r => ?_) (fun r hr => ?_)]
      · unfold keyM
        split
        · unfold rejoinedRow
          split <;> rfl
        · rfl
      · have ht : r.task = id := by
          unfold keyM at hr
          simp only [Bool.and_eq_true, beq_iff_eq] at hr
          exact hr.1.1
        have hb : (r.task == (x.s.tasks.getD j default).id) = false := by
          rw [ht]
          exact beq_eq_false_iff_ne.mpr (Ne.symm hne)
        simp only [hb, Bool.false_and, Bool.false_eq_true, ↓reduceIte]
    · simp only [emit, clearRejoinedRound_eq, (mootOwed_rows_runs _ _ _).2]
    · simp only [emit, clearRejoinedRound_eq, (mootOwed_rows_runs _ _ _).2]

/-- A move on of the task at `j` keeps the key of any other task. -/
theorem keyFix_moveOn (x : Stepping) (j : Nat) (c : Handoff) (n : Notice) (w : StepRecord)
    (hN : (x.s.tasks.map (·.id)).Nodup) {id : String} {p : Int64} {role : String}
    (hne : (x.s.tasks.getD j default).id ≠ id) : KeyFix x (moveOn x j c n w) id p role := by
  rcases moveOn_writes x j c n w hN with ⟨hr, hu⟩ | ⟨T, -, hid, -, hR, hU⟩
  · exact ⟨by rw [hr], by rw [hu], by rw [hu]⟩
  · have hT : T.id ≠ id := by rw [hid]; exact hne
    refine ⟨?_, ?_⟩
    · rcases hR with hR | ⟨row, hrt, -, hR⟩
      · rw [hR]
      · unfold rowAt
        rw [hR, rowOf_putRow_key (keyM_false fun ht => absurd (hrt.symm.trans ht) hT)]
    · rcases hU with hU | hU | ⟨run, hrt, -, hU⟩
      · rw [hU]
        exact ⟨rfl, rfl⟩
      · rw [hU]
        exact entryRun_beforeWait _ _ _ _
      · rw [hU, entryRun_filter (putRun _ _),
          filter_putRun_key (atStep_false fun ht => absurd (hrt.symm.trans ht) hT), ← entryRun_filter]
        exact ⟨rfl, rfl⟩

/-! ### What the reading of a recorded failure reads of the state -/

theorem getD_mview {a b : List Task} (h : b.map mview = a.map mview) (k : Nat) :
    mview (b.getD k default) = mview (a.getD k default) := by
  have h' := congrArg (fun m => m[k]?) h
  simp only [List.getElem?_map] at h'
  simp only [List.getD_eq_getElem?_getD]
  cases hb : b[k]? <;> cases ha : a[k]? <;> simp_all <;> rfl

theorem ids_of_mview {a b : List Task} (h : b.map mview = a.map mview) : b.map (·.id) = a.map (·.id) := by
  have := congrArg (List.map Prod.fst) h
  simpa [List.map_map, Function.comp_def, mview] using this

theorem onMain_of_mview {u v : Task} (h : mview u = mview v) : onMain u = onMain v := by
  simp only [mview, Prod.mk.injEq] at h
  obtain ⟨-, -, -, h1, h2, h3⟩ := h
  unfold onMain onMainByOwnPullRequest
  rw [h1, h2, h3]

theorem taskOf_mview {a b : List Task} (h : b.map mview = a.map mview) (id : String) :
    (taskOf b id).2 = (taskOf a id).2 ∧ mview (taskOf b id).1 = mview (taskOf a id).1 := by
  unfold taskOf
  rw [taskIndex_map (ids_of_mview h) id]
  generalize taskIndex a id = p
  obtain ⟨i, ok⟩ := p
  cases ok
  · exact ⟨rfl, rfl⟩
  · exact ⟨rfl, getD_mview h i⟩

theorem visitInputs_mview {a b : List Task} (h : b.map mview = a.map mview) :
    ∀ (fuel : Nat) (id : String) (acc : List String × List String),
      visitInputs b fuel id acc = visitInputs a fuel id acc
  | 0, _, _ => rfl
  | fuel + 1, id, (seen, found) => by
    have ih := visitInputs_mview h fuel
    obtain ⟨hok, hv⟩ := taskOf_mview h id
    simp only [visitInputs]
    generalize taskOf b id = p at hok hv
    generalize taskOf a id = q at hok hv
    obtain ⟨u, ok⟩ := p
    obtain ⟨v, ok'⟩ := q
    dsimp only at hok hv ⊢
    subst hok
    simp only [mview, Prod.mk.injEq] at hv
    obtain ⟨-, hn, hl, -⟩ := hv
    have himp : implements u = implements v := by unfold implements; rw [hl]
    have hfun : (fun acc need => visitInputs b fuel need acc) = (fun acc need => visitInputs a fuel need acc) := by
      funext acc need
      exact ih need acc
    simp only [himp, hn, hfun]

theorem forIn_congr_ids {β : Type} {a b : List Task} (h : a.map (·.id) = b.map (·.id)) (init : β)
    (f : Task → β → Id (ForInStep β)) (hf : ∀ u v r, u.id = v.id → f u r = f v r) :
    forIn a init f = forIn b init f := by
  induction a generalizing b init with
  | nil =>
    cases b with
    | nil => rfl
    | cons _ _ => simp at h
  | cons x xs ih =>
    cases b with
    | nil => simp at h
    | cons y ys =>
      simp only [List.map_cons, List.cons.injEq] at h
      rw [List.forIn_cons, List.forIn_cons, hf x y init h.1]
      congr 1
      funext r
      cases r with
      | done _ => rfl
      | yield r => exact ih h.2 r

theorem implementationInputs_mview {a b : List Task} (h : b.map mview = a.map mview) (t : Task) :
    implementationInputs b t = implementationInputs a t := by
  have hneeds : b.map (fun u => u.needs.length) = a.map (fun u => u.needs.length) := by
    have := congrArg (List.map (fun v : String × List String × List LineStep × String × Bool × Bool =>
      v.2.1.length)) h
    simpa [List.map_map, Function.comp_def, mview] using this
  have hfuel : needsFuel b t = needsFuel a t := by unfold needsFuel; rw [hneeds]
  unfold implementationInputs
  simp only [hfuel, visitInputs_mview h]
  congr 1
  congr 1
  funext s
  congr 1
  exact forIn_congr_ids (ids_of_mview h) _ _ fun u v r huv => by simp only [huv]

theorem namedFailed_congr {s1 s2 : State} (ha : s1.attests = s2.attests) (hv : s1.tasks.map mview = s2.tasks.map mview)
    (t : Task) (row : Row) : namedFailed s1 t row = namedFailed s2 t row := by
  unfold namedFailed attestedInputs
  rw [ha, implementationInputs_mview hv t]

theorem mergedFailure_congr {s1 s2 : State} {t : Task} {row : Row}
    (he : (entryRun s1.runs t.id row.place row.role).1.entry = (entryRun s2.runs t.id row.place row.role).1.entry)
    (hf : (entryRun s1.runs t.id row.place row.role).2 = (entryRun s2.runs t.id row.place row.role).2)
    (ha : s1.attests = s2.attests) (hv : s1.tasks.map mview = s2.tasks.map mview) :
    mergedFailure s1 t row = mergedFailure s2 t row := by
  have hany : (namedFailed s1 t row).any (fun id => id != t.id && !onMain (taskOf s1.tasks id).1) =
      (namedFailed s2 t row).any (fun id => id != t.id && !onMain (taskOf s2.tasks id).1) := by
    rw [namedFailed_congr ha hv]
    congr 1
    funext id
    rw [onMain_of_mview (taskOf_mview hv id).2]
  unfold mergedFailure
  rw [hany]
  generalize entryRun s1.runs t.id row.place row.role = A at he hf ⊢
  generalize entryRun s2.runs t.id row.place row.role = B at he hf ⊢
  obtain ⟨a1, a2⟩ := A
  obtain ⟨b1, b2⟩ := B
  dsimp only at he hf ⊢
  rw [he, hf]

/-- A stepping that keeps the key of `T`, whether the plan attests, and every task's id, needs, line and standing on
main reads the same recorded failure of work on main there. -/
theorem mergedFailure_keyFix {a b : Stepping} {T : Task} {p : Int64} {role : String}
    (h : KeyFix a b T.id p role) (ha : b.s.attests = a.s.attests) (hv : b.s.tasks.map mview = a.s.tasks.map mview) :
    mergedFailure b.s T (rowAt b.s.rows T.id p role) = mergedFailure a.s T (rowAt a.s.rows T.id p role) := by
  rw [h.1]
  apply mergedFailure_congr _ _ ha hv
  · rw [(rowAt_key a.s.rows T.id p role).2.1, (rowAt_key a.s.rows T.id p role).2.2]
    exact h.2.1
  · rw [(rowAt_key a.s.rows T.id p role).2.1, (rowAt_key a.s.rows T.id p role).2.2]
    exact h.2.2

/-! ### The settle keeps what that reading reads: the tasks' views and whether the plan attests -/

theorem map_mview_set {l : List Task} {j : Nat} {x : Task} (h : mview x = mview (l.getD j default)) :
    (l.set j x).map mview = l.map mview := by
  rw [List.map_set]
  conv => rhs; rw [← SettleFrame.set_getD_self l j, List.map_set]
  rw [h]

theorem map_mview_doneEvery {a b : List Task} (h : DoneEvery a b) : b.map mview = a.map mview := by
  have e : ∀ k, mview (b.getD k default) = mview (a.getD k default) := by
    intro k
    rcases h.2.2 k with hk | hk <;> rw [hk] <;> rfl
  apply List.ext_getElem (by simp [h.1])
  intro k hb ha
  simp only [List.getElem_map]
  have := e k
  rwa [List.getD_eq_getElem?_getD, List.getD_eq_getElem?_getD, List.getElem?_eq_getElem (by simpa using hb),
    List.getElem?_eq_getElem (by simpa using ha), Option.getD_some, Option.getD_some] at this

/-- A pass of a task that waits for its attestation records nothing of it (`passRecorded`). -/
theorem passRecorded_waiting (st : Stepping) (ti : Nat)
    (hw : (st.s.tasks.getD ti default).wait = WaitAttestation) :
    (passRecorded st ti).1 = st.s.tasks.getD ti default := by
  unfold passRecorded
  dsimp only
  split
  · rename_i hc
    rw [List.getD_eq_getElem?_getD] at hw
    simp [hw] at hc
  · rfl

theorem passAttested_attests (st : Stepping) (j : Nat) : (passAttested st j).2.s.attests = st.s.attests := by
  rw [passAttested_eq, recordThen_eq, passGate_eq]
  obtain ⟨t1, o1, r1, L1, e1⟩ :=
    mergeAttested_held { st with s.tasks := putTask st.s.tasks j (passRecorded st j).1 } j
  generalize mergeAttested { st with s.tasks := putTask st.s.tasks j (passRecorded st j).1 } j = R at e1 ⊢
  have hR : R.2.s.attests = st.s.attests := by
    rw [e1]
  split
  · split
    · show (waitAttestation R.2 j).s.attests = st.s.attests
      obtain ⟨t2, o2, r2, L2, O2, e2⟩ := waitAttestation_held R.2 j
      rw [e2]
      exact hR
    · split
      · exact hR
      · exact hR
  · split
    · rfl
    · rfl

/-- A pass of a task that waits for its attestation keeps every task's view. -/
theorem passAttested_mview (st : Stepping) (j : Nat) (hw : (st.s.tasks.getD j default).wait = WaitAttestation) :
    (passAttested st j).2.s.tasks.map mview = st.s.tasks.map mview := by
  rw [passAttested_eq, recordThen_eq, passGate_eq]
  have hR : mview (passRecorded st j).1 = mview (st.s.tasks.getD j default) := by
    rw [passRecorded_waiting st j hw]
  have hP : (putTask st.s.tasks j (passRecorded st j).1).map mview = st.s.tasks.map mview := map_mview_set hR
  have hM : (mergeAttested { st with s.tasks := putTask st.s.tasks j (passRecorded st j).1 } j).2.s.tasks.map mview =
      (putTask st.s.tasks j (passRecorded st j).1).map mview :=
    map_mview_doneEvery (mergeAttested_tasks _ j)
  generalize mergeAttested { st with s.tasks := putTask st.s.tasks j (passRecorded st j).1 } j = R at hM ⊢
  split
  · split
    · obtain ⟨-, -, -, -, ht, -⟩ := waitAttestation_withdraws R.2 j
      show (waitAttestation R.2 j).s.tasks.map mview = _
      rw [ht, map_mview_set (x := { R.2.s.tasks.getD j default with wait := WaitAttestation }) rfl, hM, hP]
    · split
      · show (putTask R.2.s.tasks j _).map mview = _
        rw [putTask, map_mview_set (x := { R.2.s.tasks.getD j default with wait := "" }) rfl, hM, hP]
      · show R.2.s.tasks.map mview = _
        rw [hM, hP]
  · split
    · show (putTask st.s.tasks j _).map mview = _
      rw [putTask, map_mview_set (x := { (passRecorded st j).1 with wait := "" }) hR]
    · rfl

theorem tellEnded_attests (st : Stepping) (n : Notice) : (tellEnded st n).s.attests = st.s.attests := by
  unfold tellEnded
  split <;> rfl

theorem forget_attests (st : Stepping) (task : String) :
    (forgetRunningAgent st task).s.attests = st.s.attests := by
  rw [forgetRunningAgent_spec]

/-- A move on of a task that waits for its attestation keeps every task's view and whether the plan attests. -/
theorem moveOn_mview (B : Stepping) (i : Nat) (c : Handoff) (n : Notice) (w : StepRecord)
    (hi : i < B.s.tasks.length) (hN : (B.s.tasks.map (·.id)).Nodup)
    (hw : (B.s.tasks.getD i default).wait = WaitAttestation) :
    (moveOn B i c n w).s.tasks.map mview = B.s.tasks.map mview ∧ (moveOn B i c n w).s.attests = B.s.attests := by
  have hMv := passAttested_mview B i hw
  have hAt := passAttested_attests B i
  cases hh : (passAttested B i).1
  · have hm := moveOn_through (c := c) (n := n) (w := w) hh
    dsimp only at hm
    rw [hm]
    have hlen' : i < (passAttested B i).2.s.tasks.length := by
      rw [(passAttested_frameAt B i).1]
      exact hi
    have hN' : ((passAttested B i).2.s.tasks.map (·.id)).Nodup := by
      rw [(passAttested_frameAt B i).2.1]
      exact hN
    generalize (passAttested B i).2 = B' at hMv hAt hlen' hN' ⊢
    generalize hTd : B'.s.tasks.getD i default = T' at ⊢
    split
    · refine ⟨?_, ?_⟩
      · rw [emit_tasks, tellEnded_tasks]
        show (B'.s.tasks.set i { T' with state := doneState B'.s T' }).map mview = _
        exact (map_mview_set (by rw [hTd]; rfl)).trans hMv
      · show (tellEnded _ n).s.attests = _
        rw [tellEnded_attests]
        show (forgetRunningAgent (Leaves B' T'.id T'.«at») T'.id).s.attests = _
        rw [forget_attests]
        exact hAt
    · have hti : (taskIndex (Leaves B' T'.id T'.«at»).s.tasks ({ T' with «at» := T'.«at» + 1 } : Task).id).1 = i := by
        show (taskIndex B'.s.tasks T'.id).1 = i
        rw [← hTd, SettleFrame.taskIndex_nodup hN' hlen']
      obtain ⟨-, -, hEa, hE⟩ := enters (B := Leaves B' T'.id T'.«at») (i := i) (T' := { T' with «at» := T'.«at» + 1 })
        (by show (B'.s.tasks.getD i default).id = T'.id; rw [hTd]) hti hlen' false c "" n
      obtain ⟨X, hX, -, -, -, -, -, -, -, x8⟩ := entry_task hE
      rw [Leaves_tasks] at hX
      refine ⟨?_, ?_⟩
      · rw [emit_tasks, hX]
        exact (map_mview_set (by rw [x8, hTd]; rfl)).trans hMv
      · exact hEa.trans hAt
  · have hm := moveOn_held (c := c) (n := n) (w := w) hh
    rw [hm]
    split
    · exact ⟨hMv, hAt⟩
    · exact ⟨hMv, hAt⟩

/-- A rejoin keeps every task's view and whether the plan attests. -/
theorem rejoin_mview (x : Stepping) (n : Nat) :
    (rejoinAttester x n).s.tasks.map mview = x.s.tasks.map mview ∧ (rejoinAttester x n).s.attests = x.s.attests := by
  unfold rejoinAttester
  dsimp only [Id.run, pure, bind]
  split
  · exact ⟨rfl, rfl⟩
  · refine ⟨?_, ?_⟩
    · rw [emit_tasks, clearRejoinedRound_eq]
      show (putTask (mootOwed x _ _).s.tasks n _).map mview = _
      rw [mootOwed_eq, putTask]
      exact map_mview_set rfl
    · simp only [emit, clearRejoinedRound_eq, mootOwed_eq]

theorem finishAttested_mview (st : Stepping) :
    (finishAttested st).s.tasks.map mview = st.s.tasks.map mview ∧ (finishAttested st).s.attests = st.s.attests := by
  refine ⟨map_mview_doneEvery (finishAttested_tasks st), ?_⟩
  obtain ⟨t1, o1, r1, L1, e1⟩ := finishRounds_held (st.s.tasks.length + 1) st
  show (finishRounds (st.s.tasks.length + 1) st).s.attests = st.s.attests
  rw [e1]

theorem mem_eq_getD {l : List Task} (hN : (l.map (·.id)).Nodup) {k : Nat} (hk : k < l.length) {u : Task}
    (hu : u ∈ l) (hid : u.id = (l.getD k default).id) : u = l.getD k default := by
  obtain ⟨m, hm, rfl⟩ := List.getElem_of_mem hu
  have hgm : l.getD m default = l[m] := by
    rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hm]
    rfl
  have h1 := SettleFrame.taskIndex_nodup hN hm
  have h2 := SettleFrame.taskIndex_nodup hN hk
  rw [hgm, hid, h2] at h1
  obtain ⟨hkm, -⟩ := Prod.mk.inj h1
  subst hkm
  exact hgm.symm

theorem doneOrSame_fields {T U : Task} (h : SettleFrame.DoneOrSame T U) :
    U.id = T.id ∧ U.«at» = T.«at» ∧ U.line = T.line ∧ U.pass = T.pass ∧ implements U = implements T := by
  rcases h with rfl | ⟨-, rfl⟩ <;> exact ⟨rfl, rfl, rfl, rfl, rfl⟩

theorem doneOrSame_of_state {T U : Task} (h : SettleFrame.DoneOrSame T U) (hs : U.state ≠ TaskDone) : U = T := by
  rcases h with h | ⟨-, rfl⟩
  · exact h
  · exact absurd rfl hs

/-- The run a move on of `w` ends keeps `w`'s task, place and return, and a named result. -/
theorem moveWorked_fields (w : StepRecord) :
    (moveWorked w).task = w.task ∧ (moveWorked w).place = w.place ∧ (moveWorked w).returnedTo = w.returnedTo ∧
      (w.result = ResultFailed → (moveWorked w).result = ResultFailed) := by
  unfold moveWorked
  split
  · rename_i h
    refine ⟨rfl, rfl, rfl, fun hf => ?_⟩
    rw [hf] at h
    exact absurd h (by decide)
  · exact ⟨rfl, rfl, rfl, id⟩

theorem finishAttested_rows_runs (st : Stepping) :
    (finishAttested st).s.rows = st.s.rows ∧ (finishAttested st).s.runs = st.s.runs := by
  obtain ⟨t1, o1, r1, L1, e1⟩ := finishRounds_held (st.s.tasks.length + 1) st
  show (finishRounds (st.s.tasks.length + 1) st).s.rows = st.s.rows ∧
    (finishRounds (st.s.tasks.length + 1) st).s.runs = st.s.runs
  rw [e1]
  exact ⟨rfl, rfl⟩

/-- What the settle keeps before each pass over the tasks `l` still to read: whether the plan attests, every task's
view (`mview`), and each task of `l` as the finish left it or made done. -/
def Views (st : Stepping) (l : List Task) (x : Stepping) : Prop :=
  x.s.attests = st.s.attests ∧ x.s.tasks.map mview = st.s.tasks.map mview ∧
    ∀ u ∈ l, ∀ m, m < x.s.tasks.length → (x.s.tasks.getD m default).id = u.id →
      SettleFrame.DoneOrSame u (x.s.tasks.getD m default)

theorem doneOrSame_running {T U : Task} (h : SettleFrame.DoneOrSame T U) (hr : T.state = TaskRunning) : U = T := by
  rcases h with h | ⟨hp, -⟩
  · exact h
  · rw [hr] at hp
    exact absurd hp (by decide)

theorem views_init (st : Stepping) (hN : (st.s.tasks.map (·.id)).Nodup) :
    Views st (finishAttested st).s.tasks (finishAttested st) := by
  have hids0 : (finishAttested st).s.tasks.map (·.id) = st.s.tasks.map (·.id) :=
    (SettleFrame.whole_finishAttested st).1.2.2.1
  have hNL : ((finishAttested st).s.tasks.map (·.id)).Nodup := by rw [hids0]; exact hN
  refine ⟨(finishAttested_mview st).2, (finishAttested_mview st).1, fun u hu m hm hid => ?_⟩
  rw [← mem_eq_getD hNL hm hu hid.symm]
  exact SettleFrame.DoneOrSame.refl u

/-- A pass of the settle over the task `t` of index `j` keeps `Views` for the tasks after it: the task it moves on is
as the finish left it, so it waits for its attestation, and its pass records nothing (`moveOn_mview`). -/
theorem views_step {st x y : Stepping} {t : Task} {l : List Task} {j : Nat}
    (hNl : ((t :: l).map (·.id)).Nodup) (hNx : (x.s.tasks.map (·.id)).Nodup)
    (hjl : j < x.s.tasks.length) (hjid : (x.s.tasks.getD j default).id = t.id) (hV : Views st (t :: l) x)
    (hcase : y = x ∨ y = rejoinAttester x j ∨
      (∃ c n w, y = moveOn x j c n w ∧ t.state = TaskRunning ∧ t.wait = WaitAttestation)) :
    Views st l y ∧ SettleFrame.Frame j x y := by
  obtain ⟨ha, hv, hu⟩ := hV
  have hFv : SettleFrame.Frame j x y ∧ y.s.tasks.map mview = x.s.tasks.map mview ∧ y.s.attests = x.s.attests := by
    rcases hcase with rfl | rfl | ⟨c, n, w, rfl, hr, hwt⟩
    · exact ⟨SettleFrame.Frame.refl _ _, rfl, rfl⟩
    · exact ⟨(SettleFrame.rejoin_frame x j).1, rejoin_mview x j⟩
    · have hxj : x.s.tasks.getD j default = t := doneOrSame_running (hu t List.mem_cons_self j hjl hjid) hr
      have hw : (x.s.tasks.getD j default).wait = WaitAttestation := by rw [hxj]; exact hwt
      exact ⟨(SettleFrame.moveOn_frame x j c n w hjl hNx).1, moveOn_mview x j c n w hjl hNx hw⟩
  obtain ⟨hF, hmv, hat⟩ := hFv
  refine ⟨⟨hat.trans ha, hmv.trans hv, fun u hul m hm hid => ?_⟩, hF⟩
  have hids := hF.1.2.2.1
  have hmx : m < x.s.tasks.length := by rw [← SettleFrame.length_of_ids hids]; exact hm
  have hidx : (x.s.tasks.getD m default).id = u.id := by rw [← SettleFrame.getD_id hids m]; exact hid
  have hmj : m ≠ j := by
    intro hmj
    rw [hmj] at hidx
    have htl : t.id ∉ l.map (·.id) := (List.nodup_cons.mp (by rw [← List.map_cons]; exact hNl)).1
    exact htl (by rw [← hjid, hidx]; exact List.mem_map_of_mem hul)
  exact SettleFrame.DoneOrSame.trans (hu u (List.mem_cons_of_mem _ hul) m hmx hidx) (hF.2 m hmj)

/-- The predicate of L3: a run end of task `id` at place `p` is failed and returns nowhere. -/
def EndQ (id : String) (p : Int64) (f : Effect) : Prop :=
  f.kind = EffectEndStep → f.step.task = id → f.step.place = p → f.step.result = ResultFailed ∧ f.step.returnedTo = 0

instance (id : String) (p : Int64) : InnerSub (EndQ id p) := ⟨fun _ h hk => absurd hk h.2.2⟩

/-- L3, one pass: a pass of the settle of the attestations ends the run of the task at `k` at a place `p` only failed
and returned nowhere, where a wait for its attestation at `p` is held by a failure recorded as defects of work on main
(`hmark`): the pass's only run ends are its own moves on of the tasks it visits, each the run of that task's step at its
place (`settleBody_cases`); the task at `k` moves on only from its place, waiting for its attestation, and what the
visits of the other tasks write leaves its row and run there (`keyFix_rejoin`, `keyFix_moveOn`), and every task's id,
needs, line and standing on main and whether the plan attests (`Views`: a visit moves on only a task that waits for its
attestation, whose pass records nothing, `passRecorded_waiting`), so the mark reads the same failed tasks, each still on
main, at its visit and its run ends failed. -/
theorem endSteps_settlePass (st : Stepping) (k : Nat) (p : Int64) (hN : C5Frames.DistinctTasks st.s)
    (hk : k < st.s.tasks.length)
    (hmark : (st.s.tasks.getD k default).state = TaskRunning → (st.s.tasks.getD k default).«at» = p →
      (st.s.tasks.getD k default).wait = WaitAttestation → (stepAt (st.s.tasks.getD k default) p).2 = true →
      mergedFailure st.s (st.s.tasks.getD k default)
        (rowAt st.s.rows (st.s.tasks.getD k default).id p (stepRole (st.s.tasks.getD k default))) = true) :
    ∃ l, (settlePass st).effects = st.effects ++ l ∧ ∀ f ∈ l, f.kind = EffectEndStep →
      f.step.task = (st.s.tasks.getD k default).id → f.step.place = p →
      f.step.result = ResultFailed ∧ f.step.returnedTo = 0 := by
  generalize hT : st.s.tasks.getD k default = T at hmark ⊢
  show Adds (EndQ T.id p) st (settlePass st)
  rw [settlePass_eq']
  split
  · exact Adds.refl _ st
  · have hN' : (st.s.tasks.map (·.id)).Nodup := hN
    have hW := SettleFrame.whole_finishAttested st
    have hids0 : (finishAttested st).s.tasks.map (·.id) = st.s.tasks.map (·.id) := hW.1.2.2.1
    have hkL : k < (finishAttested st).s.tasks.length := by rw [SettleFrame.length_of_ids hids0]; exact hk
    have hNL : ((finishAttested st).s.tasks.map (·.id)).Nodup := by rw [hids0]; exact hN'
    have hTf : SettleFrame.DoneOrSame T ((finishAttested st).s.tasks.getD k default) := by rw [← hT]; exact hW.2 k
    have hTfid := (doneOrSame_fields hTf).1
    obtain ⟨hr0, hu0⟩ := finishAttested_rows_runs st
    refine forIn_suffix (SettleAttest.settleBody (finishAttested st).s)
      (fun l x => (l.map (·.id)).Nodup ∧ (∀ u ∈ l, u ∈ (finishAttested st).s.tasks) ∧
        x.s.tasks.map (·.id) = st.s.tasks.map (·.id) ∧ Adds (EndQ T.id p) st x ∧
        (T.id ∈ l.map (·.id) → KeyFix st x T.id p (stepRole T)) ∧ Views st l x)
      (Adds (EndQ T.id p) st) (fun _ _ h => h.2.2.2.1) ?_ _ _
      ⟨hNL, fun _ hu => hu, hids0, Adds.finishAttested (Adds.refl _ st),
        fun _ => ⟨by rw [hr0], by rw [hu0], by rw [hu0]⟩, views_init st hN'⟩
    intro t l x ⟨hNl, hmem, hids, hadd, hkey, hV⟩
    obtain ⟨y, hy, hcase⟩ := settleBody_cases (finishAttested st).s t x
    refine ⟨y, Or.inl hy, ?_⟩
    have htl : t.id ∉ l.map (·.id) := (List.nodup_cons.mp (by rw [← List.map_cons]; exact hNl)).1
    have hNl' : (l.map (·.id)).Nodup := (List.nodup_cons.mp (by rw [← List.map_cons]; exact hNl)).2
    have hmem' : ∀ u ∈ l, u ∈ (finishAttested st).s.tasks := fun u hu => hmem u (List.mem_cons_of_mem _ hu)
    have htL : t ∈ (finishAttested st).s.tasks := hmem t List.mem_cons_self
    have hNx : (x.s.tasks.map (·.id)).Nodup := by rw [hids]; exact hN'
    have htx : t.id ∈ x.s.tasks.map (·.id) := by rw [hids, ← hids0]; exact List.mem_map_of_mem htL
    have hfound := taskIndex_mem htx
    have hjl : (taskIndex x.s.tasks t.id).1 < x.s.tasks.length := SettleFrame.taskIndex_bound hfound
    have hjid : (x.s.tasks.getD (taskIndex x.s.tasks t.id).1 default).id = t.id :=
      SettleFrame.taskIndex_found hfound
    have hTin : T.id ∈ l.map (·.id) → T.id ∈ (t :: l).map (·.id) := fun h => by
      rw [List.map_cons]
      exact List.mem_cons_of_mem _ h
    generalize (taskIndex x.s.tasks t.id).1 = j at hjl hjid hcase
    have hcase' : y = x ∨ y = rejoinAttester x j ∨
        (∃ c n w, y = moveOn x j c n w ∧ t.state = TaskRunning ∧ t.wait = WaitAttestation) := by
      rcases hcase with h | ⟨h, -⟩ | ⟨c, n, w, h, hr, hw, -⟩
      · exact Or.inl h
      · exact Or.inr (Or.inl h)
      · exact Or.inr (Or.inr ⟨c, n, w, h, hr, hw⟩)
    obtain ⟨hV', -⟩ := views_step hNl hNx hjl hjid hV hcase'
    have hTf_of : t.id = T.id → t = (finishAttested st).s.tasks.getD k default := fun htT =>
      mem_eq_getD hNL hkL htL (by rw [htT, hTfid])
    rcases hcase with rfl | ⟨rfl, -, -⟩ | ⟨c, n, w, rfl, hrun, hwait, hok, wt, wp, wr, wf⟩
    · exact ⟨hNl', hmem', hids, hadd, fun h => hkey (hTin h), hV'⟩
    · have hF := (SettleFrame.rejoin_frame x j).1
      refine ⟨hNl', hmem', hF.1.2.2.1.trans hids, Adds.rejoinAttester hadd, fun h => ?_, hV'⟩
      have hne : t.id ≠ T.id := fun he => htl (by rw [he]; exact h)
      exact (hkey (hTin h)).trans (keyFix_rejoin x j (by rw [hjid]; exact hne))
    · have hF := (SettleFrame.moveOn_frame x j c n w hjl hNx).1
      refine ⟨hNl', hmem', hF.1.2.2.1.trans hids, ?_, fun h => ?_, hV'⟩
      · refine hadd.trans (Adds.mono (fun f hf => ?_) (moveOn_adds x j c n w))
        rcases hf with hi | ⟨-, hs⟩
        · exact InnerSub.sub f hi
        · intro _ htask hplace
          obtain ⟨m1, m2, m3, m4⟩ := moveWorked_fields w
          rw [hs, m1, wt] at htask
          rw [hs, m2, wp] at hplace
          rw [hs]
          have htf := hTf_of htask
          have hTt : t = T := htf.trans (doneOrSame_of_state hTf (by rw [← htf, hrun]; decide))
          have hkf := hkey (by rw [List.map_cons, htask]; exact List.mem_cons_self)
          rw [hTt] at wf hplace hwait hrun hok
          have hm : mergedFailure x.s T (rowAt x.s.rows T.id T.«at» (stepRole T)) = true := by
            rw [hplace, mergedFailure_keyFix hkf hV.1 hV.2.1]
            exact hmark hrun hplace hwait (by rw [← hplace]; exact hok)
          exact ⟨m4 (wf hm), by rw [m3, wr]⟩
      · have hne : t.id ≠ T.id := fun he => htl (by rw [he]; exact h)
        exact (hkey (hTin h)).trans (keyFix_moveOn x j c n w hNx (by rw [hjid]; exact hne))

/-! ### L4 -/

/-- What the settle may leave of the task `T`: `T` itself; `T` gone on as after a pass, from passed or from a wait for
its attestation; or `T` rejoined, from passed, from waiting for nothing or for its attestation, for a join ready and no
longer current against the tasks `L` (`MergedNeverBack.rejoinedTask`). -/
def Good (L : List Task) (T M : Task) : Prop :=
  M = T ∨ (MergedNeverBack.GoesOnAsPass T M ∧ (T.state = TaskPassed ∨ T.wait = WaitAttestation)) ∨
    (implements T = false ∧ joinedCurrent L T = false ∧ (joinInputs L T).2 = true ∧
      (T.state = TaskPassed ∨ T.wait = "" ∨ T.wait = WaitAttestation) ∧ M = MergedNeverBack.rejoinedTask T)

theorem stepsPassed_done (M : Task) : stepsPassed { M with state := TaskDone, wait := "" } = true := by
  simp [stepsPassed, TaskPassed, TaskVerifying, TaskDone]

theorem good_of_doneOrSame {L : List Task} {T M : Task} (h : SettleFrame.DoneOrSame T M) : Good L T M := by
  rcases h with rfl | ⟨hp, rfl⟩
  · exact Or.inl rfl
  · exact Or.inr (Or.inl ⟨⟨rfl, Int64.le_refl _, Or.inr (Or.inr (stepsPassed_done T))⟩, Or.inl hp⟩)

theorem good_done {L : List Task} {T M M' : Task} (hg : Good L T M) (h : SettleFrame.DoneOrSame M M') :
    Good L T M' := by
  rcases h with rfl | ⟨hp, rfl⟩
  · exact hg
  · rcases hg with rfl | ⟨⟨h1, h2, -⟩, hs⟩ | ⟨-, -, -, -, rfl⟩
    · exact good_of_doneOrSame (Or.inr ⟨hp, rfl⟩)
    · exact Or.inr (Or.inl ⟨⟨h1, h2, Or.inr (Or.inr (stepsPassed_done M))⟩, hs⟩)
    · exact absurd hp (by simp [MergedNeverBack.rejoinedTask, TaskRunning, TaskPassed])

theorem rejoinedTask_done (T : Task) :
    MergedNeverBack.rejoinedTask { T with state := TaskDone, wait := "" } = MergedNeverBack.rejoinedTask T := rfl

/-- A rejoin of the task at `n` leaves it, or makes it the rejoined task (`MergedNeverBack.rejoinedTask`). -/
theorem rejoin_task (x : Stepping) (n : Nat) (hn : n < x.s.tasks.length) :
    (rejoinAttester x n).s.tasks.getD n default = x.s.tasks.getD n default ∨
    (rejoinAttester x n).s.tasks.getD n default = MergedNeverBack.rejoinedTask (x.s.tasks.getD n default) := by
  unfold rejoinAttester
  dsimp only [Id.run, pure, bind]
  split
  · exact Or.inl rfl
  · right
    rw [emit_tasks, clearRejoinedRound_eq]
    show (putTask (mootOwed x _ _).s.tasks n _).getD n default = _
    rw [mootOwed_eq]
    exact getD_set_self_proof hn

/-- L4, one pass: what a pass of the settle of the attestations does to the task at `k`, where a wait of it for its
attestation, running at a step of its line, is held by a failure recorded as defects of work on main (`hmark`):
nothing; a move on, or a finish, as after a pass; or the rejoin of a task that implements nothing, for a join ready
and no longer current (`Good`). The failure's own rejoin (`mayRejoinAttester`) is excluded by the mark, which the visits
of the other tasks leave: they keep its row and run (`keyFix_rejoin`, `keyFix_moveOn`) and every task's id, needs, line
and standing on main (`Views`). -/
theorem task_settlePass (st : Stepping) (k : Nat) (hN : C5Frames.DistinctTasks st.s)
    (hk : k < st.s.tasks.length) (hlen : ∀ u ∈ st.s.tasks, u.line.length < 2 ^ 62)
    (hmark : (st.s.tasks.getD k default).state = TaskRunning → (st.s.tasks.getD k default).wait = WaitAttestation →
      (stepAt (st.s.tasks.getD k default) (st.s.tasks.getD k default).«at»).2 = true →
      mergedFailure st.s (st.s.tasks.getD k default) (rowAt st.s.rows (st.s.tasks.getD k default).id
        (st.s.tasks.getD k default).«at» (stepRole (st.s.tasks.getD k default))) = true) :
    Good (finishAttested st).s.tasks (st.s.tasks.getD k default) ((settlePass st).s.tasks.getD k default) := by
  have hlenT : (st.s.tasks.getD k default).line.length < 2 ^ 62 := hlen _ (getD_mem hk)
  have hN' : (st.s.tasks.map (·.id)).Nodup := hN
  have hW := SettleFrame.whole_finishAttested st
  have hTf : SettleFrame.DoneOrSame (st.s.tasks.getD k default) ((finishAttested st).s.tasks.getD k default) :=
    hW.2 k
  generalize hT : st.s.tasks.getD k default = T at hmark hlenT hTf ⊢
  show Good (finishAttested st).s.tasks T ((settlePass st).s.tasks.getD k default)
  rw [settlePass_eq']
  split
  · rw [hT]
    exact Or.inl rfl
  · have hids0 : (finishAttested st).s.tasks.map (·.id) = st.s.tasks.map (·.id) := hW.1.2.2.1
    have hkL : k < (finishAttested st).s.tasks.length := by rw [SettleFrame.length_of_ids hids0]; exact hk
    have hNL : ((finishAttested st).s.tasks.map (·.id)).Nodup := by rw [hids0]; exact hN'
    have hTfid := (doneOrSame_fields hTf).1
    obtain ⟨hr0, hu0⟩ := finishAttested_rows_runs st
    refine forIn_suffix (SettleAttest.settleBody (finishAttested st).s)
      (fun l x => (l.map (·.id)).Nodup ∧ (∀ u ∈ l, u ∈ (finishAttested st).s.tasks) ∧
        x.s.tasks.map (·.id) = st.s.tasks.map (·.id) ∧
        (T.id ∈ l.map (·.id) →
          SettleFrame.DoneOrSame T (x.s.tasks.getD k default) ∧ KeyFix st x T.id T.«at» (stepRole T)) ∧
        (T.id ∉ l.map (·.id) → Good (finishAttested st).s.tasks T (x.s.tasks.getD k default)) ∧ Views st l x)
      (fun x => Good (finishAttested st).s.tasks T (x.s.tasks.getD k default))
      (fun l x h => by
        by_cases hin : T.id ∈ l.map (·.id)
        · exact good_of_doneOrSame (h.2.2.2.1 hin).1
        · exact h.2.2.2.2.1 hin) ?_ _ _
      ⟨hNL, fun _ hu => hu, hids0, fun _ => ⟨hTf, ⟨by rw [hr0], by rw [hu0], by rw [hu0]⟩⟩,
        fun _ => good_of_doneOrSame hTf, views_init st hN'⟩
    intro t l x ⟨hNl, hmem, hids, hbefore, hafter, hV⟩
    obtain ⟨y, hy, hcase⟩ := settleBody_cases (finishAttested st).s t x
    refine ⟨y, Or.inl hy, ?_⟩
    have htl : t.id ∉ l.map (·.id) := (List.nodup_cons.mp (by rw [← List.map_cons]; exact hNl)).1
    have hNl' : (l.map (·.id)).Nodup := (List.nodup_cons.mp (by rw [← List.map_cons]; exact hNl)).2
    have hmem' : ∀ u ∈ l, u ∈ (finishAttested st).s.tasks := fun u hu => hmem u (List.mem_cons_of_mem _ hu)
    have htL : t ∈ (finishAttested st).s.tasks := hmem t List.mem_cons_self
    have hNx : (x.s.tasks.map (·.id)).Nodup := by rw [hids]; exact hN'
    have htx : t.id ∈ x.s.tasks.map (·.id) := by rw [hids, ← hids0]; exact List.mem_map_of_mem htL
    have hfound := taskIndex_mem htx
    have hjl : (taskIndex x.s.tasks t.id).1 < x.s.tasks.length := SettleFrame.taskIndex_bound hfound
    have hjid : (x.s.tasks.getD (taskIndex x.s.tasks t.id).1 default).id = t.id :=
      SettleFrame.taskIndex_found hfound
    have hkx : k < x.s.tasks.length := by rw [SettleFrame.length_of_ids hids]; exact hk
    have hxk : (x.s.tasks.getD k default).id = T.id := by rw [SettleFrame.getD_id hids k, hT]
    have hTin : T.id ∈ l.map (·.id) → T.id ∈ (t :: l).map (·.id) := fun h => by
      rw [List.map_cons]
      exact List.mem_cons_of_mem _ h
    have hcase' : y = x ∨ y = rejoinAttester x (taskIndex x.s.tasks t.id).1 ∨
        (∃ c n w, y = moveOn x (taskIndex x.s.tasks t.id).1 c n w ∧ t.state = TaskRunning ∧
          t.wait = WaitAttestation) := by
      rcases hcase with h | ⟨h, -⟩ | ⟨c, n, w, h, hr, hw, -⟩
      · exact Or.inl h
      · exact Or.inr (Or.inl h)
      · exact Or.inr (Or.inr ⟨c, n, w, h, hr, hw⟩)
    obtain ⟨hV', -⟩ := views_step hNl hNx hjl hjid hV hcase'
    -- The pass as a frame of index `j`, and, of another task, what it keeps of `T`'s key.
    obtain ⟨hFy, hKy⟩ : SettleFrame.Frame (taskIndex x.s.tasks t.id).1 x y ∧
        ((x.s.tasks.getD (taskIndex x.s.tasks t.id).1 default).id ≠ T.id → KeyFix x y T.id T.«at» (stepRole T)) := by
      rcases hcase with rfl | ⟨rfl, -, -⟩ | ⟨c, n, w, rfl, -⟩
      · exact ⟨SettleFrame.Frame.refl _ _, fun _ => KeyFix.refl _ _ _ _⟩
      · exact ⟨(SettleFrame.rejoin_frame x _).1, fun hne => keyFix_rejoin x _ hne⟩
      · exact ⟨(SettleFrame.moveOn_frame x _ c n w hjl hNx).1, fun hne => keyFix_moveOn x _ c n w hNx hne⟩
    by_cases htT : t.id = T.id
    · -- The visit of `T`.
      have hjk : (taskIndex x.s.tasks t.id).1 = k := by
        rw [htT, ← hxk, SettleFrame.taskIndex_nodup hNx hkx]
      rw [hjk] at hcase hFy
      have htf : t = (finishAttested st).s.tasks.getD k default := mem_eq_getD hNL hkL htL (by rw [htT, hTfid])
      have hTl : T.id ∉ l.map (·.id) := by rw [← htT]; exact htl
      obtain ⟨hdx, hkf⟩ := hbefore (by rw [List.map_cons, htT]; exact List.mem_cons_self)
      refine ⟨hNl', hmem', hFy.1.2.2.1.trans hids, fun h => absurd h hTl, fun _ => ?_, hV'⟩
      rcases hcase with rfl | ⟨rfl, hi, hc, hrdy⟩ | ⟨c, n, w, rfl, hrun, hwait, hok, -⟩
      · exact good_of_doneOrSame hdx
      · -- A rejoin: of a task that implements nothing, idle or waiting, for a join ready and no longer current.
        have hst : t.state ≠ TaskDone := by
          rcases hc with ⟨-, h | ⟨h, -⟩⟩ | ⟨h, -⟩ <;> rw [h] <;> decide
        have htT' : t = T := htf.trans (doneOrSame_of_state hTf (by rw [← htf]; exact hst))
        have hjc : joinedCurrent (finishAttested st).s.tasks T = false := by
          rw [← htT']
          rcases hc with ⟨h, -⟩ | ⟨hr', hw, hok', h | h⟩
          · exact h
          · exact h
          · exfalso
            rw [htT'] at h hw hr' hok'
            have hm := hmark hr' hw hok'
            rw [← mergedFailure_keyFix hkf hV.1 hV.2.1] at hm
            rw [hm] at h
            exact Bool.noConfusion h
        have hiT : implements T = false := by rw [← htT']; exact hi
        have hrT : (joinInputs (finishAttested st).s.tasks T).2 = true := by rw [← htT']; exact hrdy
        have hsT : T.state = TaskPassed ∨ T.wait = "" ∨ T.wait = WaitAttestation := by
          rw [← htT']
          rcases hc with ⟨-, h | ⟨-, h⟩⟩ | ⟨-, h, -⟩
          · exact Or.inl h
          · exact Or.inr (Or.inl h)
          · exact Or.inr (Or.inr h)
        rcases rejoin_task x k hkx with h | h
        · rw [h]
          exact good_of_doneOrSame hdx
        · rw [h]
          rcases hdx with hdx | ⟨-, hdx⟩ <;> rw [hdx]
          · exact Or.inr (Or.inr ⟨hiT, hjc, hrT, hsT, rfl⟩)
          · exact Or.inr (Or.inr ⟨hiT, hjc, hrT, hsT, rejoinedTask_done T⟩)
      · -- A move on: of `T` itself, waiting for its attestation at a step of its line.
        have htT' : t = T := htf.trans (doneOrSame_of_state hTf (by rw [← htf, hrun]; decide))
        have hxT : x.s.tasks.getD k default = T :=
          doneOrSame_of_state hdx (by
            rcases hdx with hdx | ⟨hp, -⟩
            · rw [hdx, ← htT', hrun]; decide
            · exfalso; rw [← htT', hrun] at hp; exact absurd hp (by decide))
        have hstep : (stepAt (x.s.tasks.getD k default) (x.s.tasks.getD k default).«at»).2 = true := by
          rw [hxT, ← htT']
          exact hok
        have hg := (task_moveOn x k c n w hNx hkx hstep (by rw [hxT]; exact hlenT)).1
        rw [hxT] at hg
        exact Or.inr (Or.inl ⟨hg, Or.inr (by rw [← htT']; exact hwait)⟩)
    · -- The visit of another task.
      have hjk : (taskIndex x.s.tasks t.id).1 ≠ k := by
        intro he
        rw [he, hxk] at hjid
        exact htT hjid.symm
      have hdk := hFy.2 k (Ne.symm hjk)
      have hK := hKy (by rw [hjid]; exact htT)
      refine ⟨hNl', hmem', hFy.1.2.2.1.trans hids, fun h => ?_, fun h => ?_, hV'⟩
      · obtain ⟨hdx, hkf⟩ := hbefore (hTin h)
        exact ⟨SettleFrame.DoneOrSame.trans hdx hdk, hkf.trans hK⟩
      · have hn : T.id ∉ (t :: l).map (·.id) := by
          rw [List.map_cons]
          intro hm
          rcases List.mem_cons.mp hm with he | he
          · exact htT he.symm
          · exact h he
        exact good_done (hafter hn) hdk

/-! ## The settle of the attestations: its pass, again until a pass is quiet

The settle repeats its pass (`settleRounds`) until a pass emits no effect and makes no task done. Each pass leaves every
task it holds running and waiting for its attestation as it found it (`SettleWaits.waits_pass`), so the mark read at
the key of such a task stays, with its row and its run there (`markAt_settlePass`); a task the pass cannot move on
stands as it stood, made done, or rejoined (`static_settlePass`); and a join read as no longer current by a later pass,
where it is ready, was so on the settle's input (`joinedCurrent_heads`). -/

/-- A task a pass may move on: running, waiting for its attestation at a step of its line. -/
def Movable (u : Task) : Prop := u.state = TaskRunning ∧ u.wait = WaitAttestation ∧ (stepAt u u.«at»).2 = true

/-- A task waiting for its join, running: no pass moves it on, rejoins it or makes it done. -/
def Joining (u : Task) : Prop := u.state = TaskRunning ∧ u.wait = WaitJoin

theorem ne_min_of_stepAt {t : Task} {p : Int64} (h : (stepAt t p).2 = true) : p ≠ Int64.minValue := by
  unfold stepAt at h
  split at h
  · exact absurd h Bool.false_ne_true
  · rename_i hc
    simp only [Bool.or_eq_true, decide_eq_true_eq, not_or, gt_iff_lt] at hc
    intro he
    rw [he] at hc
    exact hc.1 (by decide)

theorem mergedFailure_marked {s : State} {t : Task} {row : Row} (h : mergedFailure s t row = true) :
    row.mainFailureRecorded = true := by
  unfold mergedFailure at h
  generalize entryRun s.runs t.id row.place row.role = e at h
  obtain ⟨entry, ok⟩ := e
  dsimp only at h
  simp only [Bool.and_eq_true] at h
  exact h.1.1.1.1

theorem placeOK_done {p : Int64} {u v : Task} (h : SettleFrame.DoneOrSame u v) (hu : p ≤ u.«at» ∨ ¬ Movable u) :
    p ≤ v.«at» ∨ ¬ Movable v := by
  rcases h with rfl | ⟨-, rfl⟩
  · exact hu
  · exact Or.inr fun hm => absurd hm.1 (by first | decide | simp [TaskDone, TaskRunning])

/-- A rejoin keeps a marked key: its row (`rowAt_rejoin`) and every run. -/
theorem keyFix_rejoin_marked (x : Stepping) (j : Nat) {id : String} {p : Int64} {role : String}
    (hm : (rowAt x.s.rows id p role).mainFailureRecorded = true) : KeyFix x (rejoinAttester x j) id p role := by
  have hu : (rejoinAttester x j).s.runs = x.s.runs := by
    unfold rejoinAttester
    dsimp only [Id.run, pure, bind]
    split
    · rfl
    · simp only [emit, clearRejoinedRound_eq, (mootOwed_rows_runs _ _ _).2]
  exact ⟨rowAt_rejoin x j hm, by rw [hu], by rw [hu]⟩

/-- A move on of a task of `id`, where every task of `id` stands at `p` or above, keeps the key of `id` at `p`: it
writes the row and run of its place one on (`moved_place_ne`). -/
theorem keyFix_moveOn_own (x : Stepping) (j : Nat) (c : Handoff) (n : Notice) (w : StepRecord)
    (hN : (x.s.tasks.map (·.id)).Nodup) {id : String} {p : Int64} {role : String}
    (hp : ∀ u ∈ x.s.tasks, u.id = id → p ≤ u.«at») (hmin : p ≠ Int64.minValue) :
    KeyFix x (moveOn x j c n w) id p role := by
  rcases moveOn_writes x j c n w hN with ⟨hr, hu⟩ | ⟨T, hi, hid, hat, hR, hU⟩
  · exact ⟨by rw [hr], by rw [hu], by rw [hu]⟩
  · have hne : T.id = id → T.«at» ≠ p := moved_place_ne hi hp hmin hid hat
    refine ⟨?_, ?_⟩
    · rcases hR with hR | ⟨row, hrt, hrp, hR⟩
      · rw [hR]
      · unfold rowAt
        rw [hR, rowOf_putRow_key (keyM_false fun ht => by rw [hrp]; exact hne (hrt.symm.trans ht))]
    · rcases hU with hU | hU | ⟨run, hrt, hrp, hU⟩
      · rw [hU]
        exact ⟨rfl, rfl⟩
      · rw [hU]
        exact entryRun_beforeWait _ _ _ _
      · rw [hU, entryRun_filter (putRun _ _),
          filter_putRun_key (atStep_false fun ht => by rw [hrp]; exact hne (hrt.symm.trans ht)), ← entryRun_filter]
        exact ⟨rfl, rfl⟩

/-- A pass keeps whether the plan attests and every task's view the mark reads (`Views`). -/
theorem mview_settlePass (st : Stepping) (hN : C5Frames.DistinctTasks st.s) :
    (settlePass st).s.attests = st.s.attests ∧ (settlePass st).s.tasks.map mview = st.s.tasks.map mview := by
  rw [settlePass_eq']
  split
  · exact ⟨rfl, rfl⟩
  · have hN' : (st.s.tasks.map (·.id)).Nodup := hN
    have hW := SettleFrame.whole_finishAttested st
    have hids0 : (finishAttested st).s.tasks.map (·.id) = st.s.tasks.map (·.id) := hW.1.2.2.1
    have hNL : ((finishAttested st).s.tasks.map (·.id)).Nodup := by rw [hids0]; exact hN'
    refine forIn_suffix (SettleAttest.settleBody (finishAttested st).s)
      (fun l x => (l.map (·.id)).Nodup ∧ (∀ u ∈ l, u ∈ (finishAttested st).s.tasks) ∧
        x.s.tasks.map (·.id) = st.s.tasks.map (·.id) ∧ Views st l x)
      (fun x => x.s.attests = st.s.attests ∧ x.s.tasks.map mview = st.s.tasks.map mview)
      (fun _ _ h => ⟨h.2.2.2.1, h.2.2.2.2.1⟩) ?_ _ _ ⟨hNL, fun _ hu => hu, hids0, views_init st hN'⟩
    intro t l x ⟨hNl, hmem, hids, hV⟩
    obtain ⟨y, hy, hcase⟩ := settleBody_cases (finishAttested st).s t x
    refine ⟨y, Or.inl hy, ?_⟩
    have hNl' : (l.map (·.id)).Nodup := (List.nodup_cons.mp (by rw [← List.map_cons]; exact hNl)).2
    have hmem' : ∀ u ∈ l, u ∈ (finishAttested st).s.tasks := fun u hu => hmem u (List.mem_cons_of_mem _ hu)
    have htL : t ∈ (finishAttested st).s.tasks := hmem t List.mem_cons_self
    have hNx : (x.s.tasks.map (·.id)).Nodup := by rw [hids]; exact hN'
    have htx : t.id ∈ x.s.tasks.map (·.id) := by rw [hids, ← hids0]; exact List.mem_map_of_mem htL
    have hfound := taskIndex_mem htx
    have hjl : (taskIndex x.s.tasks t.id).1 < x.s.tasks.length := SettleFrame.taskIndex_bound hfound
    have hjid : (x.s.tasks.getD (taskIndex x.s.tasks t.id).1 default).id = t.id :=
      SettleFrame.taskIndex_found hfound
    generalize (taskIndex x.s.tasks t.id).1 = j at hjl hjid hcase
    have hcase' : y = x ∨ y = rejoinAttester x j ∨
        (∃ c n w, y = moveOn x j c n w ∧ t.state = TaskRunning ∧ t.wait = WaitAttestation) := by
      rcases hcase with h | ⟨h, -⟩ | ⟨c, n, w, h, hr, hw, -⟩
      · exact Or.inl h
      · exact Or.inr (Or.inl h)
      · exact Or.inr (Or.inr ⟨c, n, w, h, hr, hw⟩)
    obtain ⟨hV', hF⟩ := views_step hNl hNx hjl hjid hV hcase'
    exact ⟨hNl', hmem', hF.1.2.2.1.trans hids, hV'⟩

/-- A pass keeps the key of `id` at `p` where that row is marked and every task of `id` stands at `p` or above or is no
task a pass moves on: the visits of other ids keep it (`keyFix_rejoin`, `keyFix_moveOn`), a rejoin keeps a marked row
(`keyFix_rejoin_marked`), and the move on of a task of `id`, which the pass found as the finish left it, writes the
place after one at `p` or above (`keyFix_moveOn_own`). -/
theorem keyFix_settlePass (st : Stepping) (id : String) (p : Int64) (role : String)
    (hN : C5Frames.DistinctTasks st.s) (hmin : p ≠ Int64.minValue)
    (hm : (rowAt st.s.rows id p role).mainFailureRecorded = true)
    (hp : ∀ u ∈ st.s.tasks, u.id = id → p ≤ u.«at» ∨ ¬ Movable u) :
    KeyFix st (settlePass st) id p role := by
  rw [settlePass_eq']
  split
  · exact KeyFix.refl _ _ _ _
  · have hN' : (st.s.tasks.map (·.id)).Nodup := hN
    have hW := SettleFrame.whole_finishAttested st
    have hids0 : (finishAttested st).s.tasks.map (·.id) = st.s.tasks.map (·.id) := hW.1.2.2.1
    have hNL : ((finishAttested st).s.tasks.map (·.id)).Nodup := by rw [hids0]; exact hN'
    obtain ⟨hr0, hu0⟩ := finishAttested_rows_runs st
    refine forIn_suffix (SettleAttest.settleBody (finishAttested st).s)
      (fun l x => (l.map (·.id)).Nodup ∧ (∀ u ∈ l, u ∈ (finishAttested st).s.tasks) ∧
        x.s.tasks.map (·.id) = st.s.tasks.map (·.id) ∧ KeyFix st x id p role ∧
        (∀ u ∈ x.s.tasks, u.id = id → p ≤ u.«at» ∨ ¬ Movable u) ∧ Views st l x)
      (fun x => KeyFix st x id p role) (fun _ _ h => h.2.2.2.1) ?_ _ _ ?_
    · intro t l x ⟨hNl, hmem, hids, hkey, habove, hV⟩
      obtain ⟨y, hy, hcase⟩ := settleBody_cases (finishAttested st).s t x
      refine ⟨y, Or.inl hy, ?_⟩
      have hNl' : (l.map (·.id)).Nodup := (List.nodup_cons.mp (by rw [← List.map_cons]; exact hNl)).2
      have hmem' : ∀ u ∈ l, u ∈ (finishAttested st).s.tasks := fun u hu => hmem u (List.mem_cons_of_mem _ hu)
      have htL : t ∈ (finishAttested st).s.tasks := hmem t List.mem_cons_self
      have hNx : (x.s.tasks.map (·.id)).Nodup := by rw [hids]; exact hN'
      have htx : t.id ∈ x.s.tasks.map (·.id) := by rw [hids, ← hids0]; exact List.mem_map_of_mem htL
      have hfound := taskIndex_mem htx
      have hjl : (taskIndex x.s.tasks t.id).1 < x.s.tasks.length := SettleFrame.taskIndex_bound hfound
      have hjid : (x.s.tasks.getD (taskIndex x.s.tasks t.id).1 default).id = t.id :=
        SettleFrame.taskIndex_found hfound
      have hmx : (rowAt x.s.rows id p role).mainFailureRecorded = true := by rw [hkey.1]; exact hm
      generalize (taskIndex x.s.tasks t.id).1 = j at hjl hjid hcase
      have hcase' : y = x ∨ y = rejoinAttester x j ∨
          (∃ c n w, y = moveOn x j c n w ∧ t.state = TaskRunning ∧ t.wait = WaitAttestation) := by
        rcases hcase with h | ⟨h, -⟩ | ⟨c, n, w, h, hr, hw, -⟩
        · exact Or.inl h
        · exact Or.inr (Or.inl h)
        · exact Or.inr (Or.inr ⟨c, n, w, h, hr, hw⟩)
      obtain ⟨hV', hF⟩ := views_step hNl hNx hjl hjid hV hcase'
      have hnext : (y.s.tasks.getD j default = x.s.tasks.getD j default ∨ ¬ Movable (y.s.tasks.getD j default)) →
          ∀ u ∈ y.s.tasks, u.id = id → p ≤ u.«at» ∨ ¬ Movable u := by
        intro hj' u hu huid
        obtain ⟨m, hmy, rfl⟩ := List.getElem_of_mem hu
        have hg : y.s.tasks.getD m default = y.s.tasks[m] := by
          rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hmy]; rfl
        rw [← hg] at huid ⊢
        have hidsy := hF.1.2.2.1
        have hmx' : m < x.s.tasks.length := by rw [← SettleFrame.length_of_ids hidsy]; exact hmy
        have hxid : (x.s.tasks.getD m default).id = id := by rw [← SettleFrame.getD_id hidsy m]; exact huid
        have hx := habove _ (getD_mem hmx') hxid
        by_cases hmj : m = j
        · subst hmj
          rcases hj' with he | hn
          · rw [he]; exact hx
          · exact Or.inr hn
        · exact placeOK_done (hF.2 m hmj) hx
      rcases hcase with rfl | ⟨rfl, -⟩ | ⟨c, n, w, rfl, hrun, hwait, hok, -⟩
      · exact ⟨hNl', hmem', hids, hkey, habove, hV'⟩
      · refine ⟨hNl', hmem', hF.1.2.2.1.trans hids, hkey.trans (keyFix_rejoin_marked x j hmx), hnext ?_, hV'⟩
        rcases rejoin_task x j hjl with h | h
        · exact Or.inl h
        · right
          rw [h]
          intro hmv
          exact absurd (show WaitJoin = WaitAttestation from hmv.2.1) (by decide)
      · have hxt : x.s.tasks.getD j default = t :=
          doneOrSame_running (hV.2.2 t List.mem_cons_self j hjl hjid) hrun
        have hxw : (x.s.tasks.getD j default).wait = WaitAttestation := by rw [hxt]; exact hwait
        have hxs : (x.s.tasks.getD j default).state ≠ TaskPassed := by rw [hxt, hrun]; decide
        refine ⟨hNl', hmem', hF.1.2.2.1.trans hids, hkey.trans ?_, hnext ?_, hV'⟩
        · by_cases hji : (x.s.tasks.getD j default).id = id
          · have hmov : Movable (x.s.tasks.getD j default) := by rw [hxt]; exact ⟨hrun, hwait, hok⟩
            have hall : ∀ u ∈ x.s.tasks, u.id = id → p ≤ u.«at» := by
              intro u hu huid
              have hue : u = x.s.tasks.getD j default := mem_eq_getD hNx hjl hu (by rw [huid, hji])
              rcases habove u hu huid with h | h
              · exact h
              · rw [hue] at h; exact absurd hmov h
            exact keyFix_moveOn_own x j c n w hNx hall hmin
          · exact keyFix_moveOn x j c n w hNx hji
        · by_cases hmv : Movable ((moveOn x j c n w).s.tasks.getD j default)
          · exact Or.inl (SettleWaits.moveOn_waits x j c n w hjl hNx hxw hxs hmv.1 hmv.2.1)
          · exact Or.inr hmv
    · refine ⟨hNL, fun _ hu => hu, hids0, ⟨by rw [hr0], by rw [hu0], by rw [hu0]⟩, ?_, views_init st hN'⟩
      intro u hu huid
      obtain ⟨m, hmf, rfl⟩ := List.getElem_of_mem hu
      have hg : (finishAttested st).s.tasks.getD m default = (finishAttested st).s.tasks[m] := by
        rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hmf]; rfl
      rw [← hg] at huid ⊢
      have hms : m < st.s.tasks.length := by rw [← SettleFrame.length_of_ids hids0]; exact hmf
      have hsid : (st.s.tasks.getD m default).id = id := by rw [← SettleFrame.getD_id hids0 m]; exact huid
      exact placeOK_done (hW.2 m) (hp _ (getD_mem hms) hsid)

theorem distinct_pass (x : Stepping) (hN : C5Frames.DistinctTasks x.s) : C5Frames.DistinctTasks (settlePass x).s := by
  have h := (SettleFrame.settled_pass x hN).2.2.1
  show ((settlePass x).s.tasks.map (·.id)).Nodup
  rw [h]
  exact hN

/-- After a pass, each task of `id` stands at `p` or above or is no task a pass moves on, where this held before: a task
a pass leaves movable is one it found so (`SettleWaits.waits_pass`). -/
theorem placeOK_pass (x : Stepping) (id : String) (p : Int64) (hN : C5Frames.DistinctTasks x.s)
    (hp : ∀ u ∈ x.s.tasks, u.id = id → p ≤ u.«at» ∨ ¬ Movable u) :
    ∀ u ∈ (settlePass x).s.tasks, u.id = id → p ≤ u.«at» ∨ ¬ Movable u := by
  intro u hu huid
  have hids := (SettleFrame.settled_pass x hN).2.2.1
  obtain ⟨m, hmy, rfl⟩ := List.getElem_of_mem hu
  have hg : (settlePass x).s.tasks.getD m default = (settlePass x).s.tasks[m] := by
    rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hmy]; rfl
  rw [← hg] at huid ⊢
  by_cases hmv : Movable ((settlePass x).s.tasks.getD m default)
  · have he := SettleWaits.waits_pass x hN m hmv.1 hmv.2.1
    have hmx : m < x.s.tasks.length := by rw [← SettleFrame.length_of_ids hids]; exact hmy
    rw [he] at huid ⊢
    exact hp _ (getD_mem hmx) huid
  · exact Or.inr hmv

/-- The mark of the failure at place `p` holds of the task at `k` of `x` where that is `T`, running and waiting for its
attestation at a step of its line at `p`. -/
def MarkAt (x : Stepping) (k : Nat) (T : Task) (p : Int64) : Prop :=
  x.s.tasks.getD k default = T → T.state = TaskRunning → T.«at» = p → T.wait = WaitAttestation →
    (stepAt T p).2 = true → mergedFailure x.s T (rowAt x.s.rows T.id p (stepRole T)) = true

/-- A pass keeps the mark: a task it leaves running and waiting for its attestation is one it found so
(`SettleWaits.waits_pass`), at its place `p`, the only task of its id; so the pass keeps its marked key
(`keyFix_settlePass`) and every view the mark reads (`mview_settlePass`). -/
theorem markAt_settlePass (x : Stepping) (k : Nat) (T : Task) (p : Int64) (hN : C5Frames.DistinctTasks x.s)
    (hk : k < x.s.tasks.length) (h : MarkAt x k T p) : MarkAt (settlePass x) k T p := by
  intro hY hr hat hw hok
  have hxk : x.s.tasks.getD k default = T :=
    (SettleWaits.waits_pass x hN k (by rw [hY]; exact hr) (by rw [hY]; exact hw)).symm.trans hY
  have hm := h hxk hr hat hw hok
  have hN' : (x.s.tasks.map (·.id)).Nodup := hN
  have hall : ∀ u ∈ x.s.tasks, u.id = T.id → p ≤ u.«at» ∨ ¬ Movable u := by
    intro u hu huid
    have hue : u = x.s.tasks.getD k default := mem_eq_getD hN' hk hu (by rw [huid, hxk])
    left
    rw [hue, hxk, hat]
    exact Int64.le_refl _
  have hK := keyFix_settlePass x T.id p (stepRole T) hN (ne_min_of_stepAt hok) (mergedFailure_marked hm) hall
  obtain ⟨ha, hv⟩ := mview_settlePass x hN
  rw [mergedFailure_keyFix hK ha hv]
  exact hm

/-- L2, the settle: it keeps the marked row of a key whose place no task of its id stands below. Each pass keeps it
(`keyFix_settlePass`): a task of that id stands at the place or above, or it is no task a pass moves on, and a pass leaves
it so (`placeOK_pass`). Hypotheses as `rowAt_moveOn`'s; the witness `Counter.dup_settle` refutes the statement without
distinct ids. -/
theorem rowAt_settleAttestations (st : Stepping) (id : String) (p : Int64) (role : String)
    (hN : C5Frames.DistinctTasks st.s) (hmin : p ≠ Int64.minValue)
    (hm : (rowAt st.s.rows id p role).mainFailureRecorded = true)
    (hp : ∀ u ∈ st.s.tasks, u.id = id → p ≤ u.«at») :
    rowAt (settleAttestations st).s.rows id p role = rowAt st.s.rows id p role := by
  have H := SettleRepeat.settle_inv (fun x => C5Frames.DistinctTasks x.s ∧
      rowAt x.s.rows id p role = rowAt st.s.rows id p role ∧
      ∀ u ∈ x.s.tasks, u.id = id → p ≤ u.«at» ∨ ¬ Movable u)
    (fun x hx => ⟨distinct_pass x hx.1,
      (keyFix_settlePass x id p role hx.1 hmin (by rw [hx.2.1]; exact hm) hx.2.2).1.trans hx.2.1,
      placeOK_pass x id p hx.1 hx.2.2⟩)
    st ⟨hN, rfl, fun u hu hid => Or.inl (hp u hu hid)⟩
  exact H.2.1

/-- L3, the settle: it ends the run of the task at `k` at a place `p` only failed and returned nowhere, where a wait for
its attestation at `p` is held by a failure recorded as defects of work on main (`hmark`). Each pass does
(`endSteps_settlePass`), and each pass keeps that mark (`markAt_settlePass`): the only task a later pass finds running
and waiting for its attestation at `k` is the settle's input's (`SettleWaits.waits_pass`). -/
theorem endSteps_settleAttestations (st : Stepping) (k : Nat) (p : Int64) (hN : C5Frames.DistinctTasks st.s)
    (hk : k < st.s.tasks.length) (hp : p ≤ (st.s.tasks.getD k default).«at»)
    (hmark : (st.s.tasks.getD k default).«at» = p → (st.s.tasks.getD k default).wait = WaitAttestation →
      mergedFailure st.s (st.s.tasks.getD k default)
        (rowAt st.s.rows (st.s.tasks.getD k default).id p (stepRole (st.s.tasks.getD k default))) = true) :
    ∃ l, (settleAttestations st).effects = st.effects ++ l ∧ ∀ f ∈ l, f.kind = EffectEndStep →
      f.step.task = (st.s.tasks.getD k default).id → f.step.place = p →
      f.step.result = ResultFailed ∧ f.step.returnedTo = 0 := by
  generalize hT : st.s.tasks.getD k default = T at hmark hp ⊢
  show Adds (EndQ T.id p) st (settleAttestations st)
  refine SettleRepeat.settle_from (fun x => C5Frames.DistinctTasks x.s ∧
      x.s.tasks.map (·.id) = st.s.tasks.map (·.id) ∧ SettleWaits.Waits st x ∧ MarkAt x k T p)
    (fun x hx => ⟨distinct_pass x hx.1, (SettleFrame.settled_pass x hx.1).2.2.1.trans hx.2.1,
      hx.2.2.1.trans (SettleWaits.waits_pass x hx.1),
      markAt_settlePass x k T p hx.1 (by rw [SettleFrame.length_of_ids hx.2.1]; exact hk) hx.2.2.2⟩)
    (Adds (EndQ T.id p)) (fun a x hx hR => ?_) st st
    ⟨hN, rfl, SettleWaits.Waits.refl st, fun _ _ hat hw _ => hmark hat hw⟩ (Adds.refl _ st)
  have hkx : k < x.s.tasks.length := by rw [SettleFrame.length_of_ids hx.2.1]; exact hk
  have hid : (x.s.tasks.getD k default).id = T.id := by rw [SettleFrame.getD_id hx.2.1 k, hT]
  have hE := endSteps_settlePass x k p hx.1 hkx (fun hr hat hw hok => by
    have he : x.s.tasks.getD k default = T := (hx.2.2.1 k hr hw).trans hT
    rw [he] at hr hat hw hok ⊢
    exact hx.2.2.2 he hr hat hw hok)
  rw [hid] at hE
  exact hR.trans hE

/-! ### L4 over the settle: what it leaves of the task whose failure stood -/

theorem goesOn_trans {T M N : Task} (h1 : MergedNeverBack.GoesOnAsPass T M) (h2 : MergedNeverBack.GoesOnAsPass M N) :
    MergedNeverBack.GoesOnAsPass T N := by
  obtain ⟨p1, l1, c1⟩ := h1
  obtain ⟨p2, l2, c2⟩ := h2
  refine ⟨p2.trans p1, Int64.le_trans l1 l2, ?_⟩
  rcases c1 with c1 | c1 | c1
  · exact Or.inl (Int64.lt_of_lt_of_le c1 l2)
  · rcases Int64.lt_or_eq_of_le l1 with h | h
    · exact Or.inl (Int64.lt_of_lt_of_le h l2)
    · rw [h]; exact c2
  · rcases Int64.lt_or_eq_of_le l1 with h | h
    · exact Or.inl (Int64.lt_of_lt_of_le h l2)
    · rw [h]; exact c2

/-- What a pass makes of a task it does not move on: the task, or the task made done, or the task rejoined where it did
not wait for its join. -/
def StaticOut (X Y : Task) : Prop :=
  SettleFrame.DoneOrSame X Y ∨ (Y = MergedNeverBack.rejoinedTask X ∧ ¬ Joining X)

theorem StaticOut.done {X Y Y' : Task} (h : StaticOut X Y) (h' : SettleFrame.DoneOrSame Y Y') : StaticOut X Y' := by
  rcases h with h | ⟨rfl, hj⟩
  · exact Or.inl (SettleFrame.DoneOrSame.trans h h')
  · exact Or.inr ⟨doneOrSame_running h' rfl, hj⟩

/-- A pass leaves a task it cannot move on as it was, made done, or rejoined where it did not wait for its join: its
visit leaves it or rejoins it (`settleBody_cases`), and the visits of the other tasks leave it or make it done. -/
theorem static_settlePass (st : Stepping) (m : Nat) (hN : C5Frames.DistinctTasks st.s) (hm : m < st.s.tasks.length)
    (hs : ¬ Movable (st.s.tasks.getD m default)) :
    StaticOut (st.s.tasks.getD m default) ((settlePass st).s.tasks.getD m default) := by
  generalize hX : st.s.tasks.getD m default = X at hs ⊢
  rw [settlePass_eq']
  split
  · rw [hX]
    exact Or.inl (Or.inl rfl)
  · have hN' : (st.s.tasks.map (·.id)).Nodup := hN
    have hW := SettleFrame.whole_finishAttested st
    have hids0 : (finishAttested st).s.tasks.map (·.id) = st.s.tasks.map (·.id) := hW.1.2.2.1
    have hmL : m < (finishAttested st).s.tasks.length := by rw [SettleFrame.length_of_ids hids0]; exact hm
    have hNL : ((finishAttested st).s.tasks.map (·.id)).Nodup := by rw [hids0]; exact hN'
    have hXf : SettleFrame.DoneOrSame X ((finishAttested st).s.tasks.getD m default) := by rw [← hX]; exact hW.2 m
    have hXfid := (doneOrSame_fields hXf).1
    refine forIn_suffix (SettleAttest.settleBody (finishAttested st).s)
      (fun l x => (l.map (·.id)).Nodup ∧ (∀ u ∈ l, u ∈ (finishAttested st).s.tasks) ∧
        x.s.tasks.map (·.id) = st.s.tasks.map (·.id) ∧
        (X.id ∈ l.map (·.id) → SettleFrame.DoneOrSame X (x.s.tasks.getD m default)) ∧
        (X.id ∉ l.map (·.id) → StaticOut X (x.s.tasks.getD m default)) ∧ Views st l x)
      (fun x => StaticOut X (x.s.tasks.getD m default))
      (fun l x h => by
        by_cases hin : X.id ∈ l.map (·.id)
        · exact Or.inl (h.2.2.2.1 hin)
        · exact h.2.2.2.2.1 hin) ?_ _ _
      ⟨hNL, fun _ hu => hu, hids0, fun _ => hXf, fun _ => Or.inl hXf, views_init st hN'⟩
    intro t l x ⟨hNl, hmem, hids, hbefore, hafter, hV⟩
    obtain ⟨y, hy, hcase⟩ := settleBody_cases (finishAttested st).s t x
    refine ⟨y, Or.inl hy, ?_⟩
    have htl : t.id ∉ l.map (·.id) := (List.nodup_cons.mp (by rw [← List.map_cons]; exact hNl)).1
    have hNl' : (l.map (·.id)).Nodup := (List.nodup_cons.mp (by rw [← List.map_cons]; exact hNl)).2
    have hmem' : ∀ u ∈ l, u ∈ (finishAttested st).s.tasks := fun u hu => hmem u (List.mem_cons_of_mem _ hu)
    have htL : t ∈ (finishAttested st).s.tasks := hmem t List.mem_cons_self
    have hNx : (x.s.tasks.map (·.id)).Nodup := by rw [hids]; exact hN'
    have htx : t.id ∈ x.s.tasks.map (·.id) := by rw [hids, ← hids0]; exact List.mem_map_of_mem htL
    have hfound := taskIndex_mem htx
    have hjl : (taskIndex x.s.tasks t.id).1 < x.s.tasks.length := SettleFrame.taskIndex_bound hfound
    have hjid : (x.s.tasks.getD (taskIndex x.s.tasks t.id).1 default).id = t.id :=
      SettleFrame.taskIndex_found hfound
    have hmx : m < x.s.tasks.length := by rw [SettleFrame.length_of_ids hids]; exact hm
    have hxm : (x.s.tasks.getD m default).id = X.id := by rw [SettleFrame.getD_id hids m, hX]
    have hXin : X.id ∈ l.map (·.id) → X.id ∈ (t :: l).map (·.id) := fun h => by
      rw [List.map_cons]
      exact List.mem_cons_of_mem _ h
    have hcase' : y = x ∨ y = rejoinAttester x (taskIndex x.s.tasks t.id).1 ∨
        (∃ c n w, y = moveOn x (taskIndex x.s.tasks t.id).1 c n w ∧ t.state = TaskRunning ∧
          t.wait = WaitAttestation) := by
      rcases hcase with h | ⟨h, -⟩ | ⟨c, n, w, h, hr, hw, -⟩
      · exact Or.inl h
      · exact Or.inr (Or.inl h)
      · exact Or.inr (Or.inr ⟨c, n, w, h, hr, hw⟩)
    obtain ⟨hV', hFy⟩ := views_step hNl hNx hjl hjid hV hcase'
    by_cases htX : t.id = X.id
    · have hjm : (taskIndex x.s.tasks t.id).1 = m := by
        rw [htX, ← hxm, SettleFrame.taskIndex_nodup hNx hmx]
      rw [hjm] at hcase hFy
      have htf : t = (finishAttested st).s.tasks.getD m default := mem_eq_getD hNL hmL htL (by rw [htX, hXfid])
      have hXl : X.id ∉ l.map (·.id) := by rw [← htX]; exact htl
      have hdx := hbefore (by rw [List.map_cons, htX]; exact List.mem_cons_self)
      refine ⟨hNl', hmem', hFy.1.2.2.1.trans hids, fun h => absurd h hXl, fun _ => ?_, hV'⟩
      rcases hcase with rfl | ⟨rfl, -, hc, -⟩ | ⟨c, n, w, rfl, hrun, hwait, hok, -⟩
      · exact Or.inl hdx
      · have hst : t.state ≠ TaskDone := by
          rcases hc with ⟨-, h | ⟨h, -⟩⟩ | ⟨h, -⟩ <;> rw [h] <;> decide
        have htX' : t = X := htf.trans (doneOrSame_of_state hXf (by rw [← htf]; exact hst))
        have hnj : ¬ Joining X := by
          rw [← htX']
          rintro ⟨hjr, hjw⟩
          rcases hc with ⟨-, h | ⟨-, h⟩⟩ | ⟨-, h, -⟩
          · rw [h] at hjr; exact absurd hjr (by decide)
          · rw [h] at hjw; exact absurd hjw (by decide)
          · rw [h] at hjw; exact absurd hjw (by decide)
        rcases rejoin_task x m hmx with h | h
        · rw [h]; exact Or.inl hdx
        · rw [h]
          rcases hdx with hdx | ⟨-, hdx⟩ <;> rw [hdx]
          · exact Or.inr ⟨rfl, hnj⟩
          · exact Or.inr ⟨rejoinedTask_done X, hnj⟩
      · exfalso
        have htX' : t = X := htf.trans (doneOrSame_of_state hXf (by rw [← htf, hrun]; decide))
        exact hs (by rw [← htX']; exact ⟨hrun, hwait, hok⟩)
    · have hjm : (taskIndex x.s.tasks t.id).1 ≠ m := by
        intro he
        rw [he, hxm] at hjid
        exact htX hjid.symm
      have hdm := hFy.2 m (Ne.symm hjm)
      refine ⟨hNl', hmem', hFy.1.2.2.1.trans hids,
        fun h => SettleFrame.DoneOrSame.trans (hbefore (hXin h)) hdm, fun h => ?_, hV'⟩
      have hn : X.id ∉ (t :: l).map (·.id) := by
        rw [List.map_cons]
        intro hm'
        rcases List.mem_cons.mp hm' with he | he
        · exact htX he.symm
        · exact h he
      exact (hafter hn).done hdm

/-! #### The joins a later pass reads -/

theorem view_eq {u v : Task} (h : SettleAttest.view u = SettleAttest.view v) :
    u.id = v.id ∧ u.needs = v.needs ∧ u.line = v.line ∧ u.passedHead = v.passedHead ∧
      u.joinedHead = v.joinedHead ∧ stepsPassed u = stepsPassed v := by
  simpa [SettleAttest.view] using h

theorem taskIndex_ids {a b : List Task} (h : a.map (·.id) = b.map (·.id)) (id : String) :
    taskIndex a id = taskIndex b id := by
  rw [SettleFrame.taskIndex_eq, SettleFrame.taskIndex_eq, h]

/-- A task made done from passed keeps its view: it passed before and after. -/
theorem view_doneOrSame {x y : Task} (h : SettleFrame.DoneOrSame x y) :
    SettleAttest.view y = SettleAttest.view x := by
  rcases h with rfl | ⟨hp, rfl⟩
  · rfl
  · simp [SettleAttest.view, stepsPassed, hp]

theorem forIn_congr_mem {α β : Type} (l : List α) (init : β) {f g : α → β → Id (ForInStep β)}
    (h : ∀ a ∈ l, ∀ b, f a b = g a b) : forIn l init f = forIn l init g := by
  induction l generalizing init with
  | nil => rfl
  | cons x xs ih =>
    rw [List.forIn_cons, List.forIn_cons, h x List.mem_cons_self]
    congr 1
    funext r
    cases r with
    | done b => rfl
    | yield b => exact ih b fun a ha => h a (List.mem_cons_of_mem _ ha)

/-- A loop whose every step from an unanswered state holds `P` of its element and stays unanswered, or stops with a
result, holds `P` of each element where it ends unanswered. -/
theorem forIn_none_all {α R A : Type} (P : α → Prop) (f : α → Option R × A → Id (ForInStep (Option R × A)))
    (hf : ∀ a acc, (P a ∧ ∃ acc', f a (none, acc) = .yield (none, acc')) ∨
      ∃ r acc', f a (none, acc) = .done (some r, acc')) :
    ∀ (L : List α) (acc : A), (forIn L ((none : Option R), acc) f).1 = none → ∀ a ∈ L, P a
  | [], _, _ => fun _ h => by simp at h
  | a :: L, acc, hn => by
    rw [List.forIn_cons] at hn
    rcases hf a acc with ⟨hp, acc', he⟩ | ⟨r, acc', he⟩
    · rw [he] at hn
      intro b hb
      rcases List.mem_cons.mp hb with rfl | hb
      · exact hp
      · exact forIn_none_all P f hf L acc' hn b hb
    · rw [he] at hn
      simp at hn

/-- A loop whose only early stop is with the result `v` ends with no result or with `v`. -/
theorem forIn_some_val {α R A : Type} (v : R) (f : α → Option R × A → Id (ForInStep (Option R × A)))
    (hf : ∀ a acc, (∃ acc', f a (none, acc) = .yield (none, acc')) ∨ ∃ acc', f a (none, acc) = .done (some v, acc')) :
    ∀ (L : List α) (acc : A) (r : R), (forIn L ((none : Option R), acc) f).1 = some r → r = v
  | [], _, _, h => by simp at h
  | a :: L, acc, r, hn => by
    rw [List.forIn_cons] at hn
    rcases hf a acc with ⟨acc', he⟩ | ⟨acc', he⟩
    · rw [he] at hn
      exact forIn_some_val v f hf L acc' r hn
    · rw [he] at hn
      exact (Option.some.inj hn).symm

/-- Where the join of `M` is ready, it finds each task it joins, and each passed. -/
theorem joinInputs_found (tasks : List Task) (M : Task) (hr : (joinInputs tasks M).2 = true) :
    ∀ id ∈ M.needs ++ implementationInputs tasks M,
      (taskOf tasks id).2 = true ∧ stepsPassed (taskOf tasks id).1 = true := by
  unfold joinInputs at hr
  simp only [Id.run_bind] at hr
  revert hr
  generalize M.needs ++ implementationInputs tasks M = L
  intro hr
  split at hr
  · rename_i r heq
    have hv := forIn_some_val ([], false) _ (fun a acc => by
      dsimp only
      split
      · exact Or.inr ⟨_, rfl⟩
      · split <;> exact Or.inl ⟨_, rfl⟩) L [] r heq
    rw [hv] at hr
    exact absurd hr (by decide)
  · rename_i heq
    refine forIn_none_all (fun id => (taskOf tasks id).2 = true ∧ stepsPassed (taskOf tasks id).1 = true) _
      (fun a acc => ?_) L [] heq
    dsimp only
    split
    · exact Or.inr ⟨_, _, rfl⟩
    · rename_i hc
      refine Or.inl ⟨?_, ?_⟩
      · simp only [Bool.or_eq_true, Bool.not_eq_true', not_or] at hc
        exact ⟨by simpa using hc.1.1, by simpa using hc.1.2⟩
      · split <;> exact ⟨_, rfl⟩

theorem ready_of_joinedCurrent {tasks : List Task} {M : Task} (h : joinedCurrent tasks M = true) :
    (joinInputs tasks M).2 = true := by
  unfold joinedCurrent at h
  revert h
  generalize joinInputs tasks M = p
  obtain ⟨inputs, ready⟩ := p
  cases ready
  · simp
  · intro _
    rfl

/-- `b` holds each task of `a` whose steps passed as `a` holds it for a join (its `view`), or waiting for its join; and
every task's view the implementation inputs read (`mview`). -/
def HeadsKept (a b : List Task) : Prop :=
  b.map mview = a.map mview ∧
    ∀ m, m < a.length → stepsPassed (a.getD m default) = true →
      SettleAttest.view (b.getD m default) = SettleAttest.view (a.getD m default) ∨ Joining (b.getD m default)

theorem HeadsKept.refl (a : List Task) : HeadsKept a a := ⟨rfl, fun _ _ _ => Or.inl rfl⟩

theorem heads_done {a b c : List Task} (h : HeadsKept a b)
    (hd : ∀ m, SettleFrame.DoneOrSame (b.getD m default) (c.getD m default)) (hv : c.map mview = b.map mview) :
    HeadsKept a c := by
  refine ⟨hv.trans h.1, fun m hm hp => ?_⟩
  rcases h.2 m hm hp with e | hj
  · exact Or.inl ((view_doneOrSame (hd m)).trans e)
  · exact Or.inr (by rw [doneOrSame_running (hd m) hj.1]; exact hj)

theorem heads_finish {a : List Task} {x : Stepping} (h : HeadsKept a x.s.tasks) :
    HeadsKept a (finishAttested x).s.tasks :=
  heads_done h (fun m => (SettleFrame.whole_finishAttested x).2 m) (finishAttested_mview x).1

/-- A pass keeps `HeadsKept`: a task whose steps passed, or which waits for its join, is no task a pass moves on, so the
pass leaves it, makes it done, or rejoins it (`static_settlePass`). -/
theorem heads_pass {a : List Task} {x : Stepping} (hN : C5Frames.DistinctTasks x.s) (h : HeadsKept a x.s.tasks)
    (hl : x.s.tasks.length = a.length) : HeadsKept a (settlePass x).s.tasks := by
  refine ⟨(mview_settlePass x hN).2.trans h.1, fun m hm hp => ?_⟩
  have hmx : m < x.s.tasks.length := by rw [hl]; exact hm
  have hnm : ¬ Movable (x.s.tasks.getD m default) := by
    rintro ⟨hr, hw, -⟩
    rcases h.2 m hm hp with e | hj
    · have hs := (view_eq e).2.2.2.2.2
      rw [hp] at hs
      unfold stepsPassed at hs
      rw [hr] at hs
      exact absurd hs (by decide)
    · rw [hj.2] at hw; exact absurd hw (by decide)
  rcases static_settlePass x m hN hmx hnm with hd | ⟨he, -⟩
  · rcases h.2 m hm hp with e | hj
    · exact Or.inl ((view_doneOrSame hd).trans e)
    · exact Or.inr (by rw [doneOrSame_running hd hj.1]; exact hj)
  · exact Or.inr (by rw [he]; exact ⟨rfl, rfl⟩)

/-- A join current on `a`, and ready on `b`, is current on `b`: each task it joins passed on both, so `b` holds it as
`a` does. -/
theorem joinedCurrent_heads {a b : List Task} (h : HeadsKept a b) (X : Task) (ha : joinedCurrent a X = true)
    (hr : (joinInputs b X).2 = true) : joinedCurrent b X = true := by
  have hra := ready_of_joinedCurrent ha
  have hids : b.map (·.id) = a.map (·.id) := ids_of_mview h.1
  have himp : implementationInputs b X = implementationInputs a X := implementationInputs_mview h.1 X
  have key : ∀ id ∈ X.needs ++ implementationInputs a X,
      (taskOf b id).2 = (taskOf a id).2 ∧ SettleAttest.view (taskOf b id).1 = SettleAttest.view (taskOf a id).1 := by
    intro id hid
    have h1 := (joinInputs_found a X hra id hid).2
    have h2 := (joinInputs_found b X hr id (by rw [himp]; exact hid)).2
    unfold taskOf at h1 h2 ⊢
    rw [taskIndex_ids hids id] at h2 ⊢
    generalize hq : taskIndex a id = q at h1 h2 ⊢
    obtain ⟨i, ok⟩ := q
    cases ok
    · exact ⟨rfl, rfl⟩
    · have h1' : stepsPassed (a.getD i default) = true := h1
      have h2' : stepsPassed (b.getD i default) = true := h2
      have hi : i < a.length := by
        have h3 := SettleFrame.taskIndex_bound (l := a) (id := id) (by rw [hq])
        rwa [hq] at h3
      refine ⟨rfl, ?_⟩
      rcases h.2 i hi h1' with e | hj
      · exact e
      · exfalso
        unfold stepsPassed at h2'
        rw [hj.1] at h2'
        exact absurd h2' (by decide)
  have hji : joinInputs b X = joinInputs a X := by
    unfold joinInputs
    rw [himp]
    dsimp only
    congr 2
    apply forIn_congr_mem
    intro id hid r
    obtain ⟨hok, hv⟩ := key id hid
    generalize taskOf b id = p at hok hv ⊢
    generalize taskOf a id = q at hok hv ⊢
    obtain ⟨u, ok⟩ := p
    obtain ⟨v, ok'⟩ := q
    dsimp only at hok hv ⊢
    subst hok
    obtain ⟨-, -, -, hp, hj, hs⟩ := view_eq hv
    rw [hp, hj, hs]
  have e : joinedCurrent b X = joinedCurrent a X := by
    unfold joinedCurrent
    rw [hji]
  rw [e]
  exact ha

theorem lines_of_mview {a b : List Task} (h : b.map mview = a.map mview) (ha : ∀ u ∈ a, u.line.length < 2 ^ 62) :
    ∀ u ∈ b, u.line.length < 2 ^ 62 := by
  intro u hu
  have hm : mview u ∈ a.map mview := by rw [← h]; exact List.mem_map_of_mem hu
  obtain ⟨v, hv, e⟩ := List.mem_map.1 hm
  have hl : v.line = u.line := congrArg (fun z => z.2.2.1) e
  rw [← hl]
  exact ha v hv

/-- What the settle may leave of the task `T`, as far as a pass got: `T`; `T` gone on as after a pass; or `T`, or `T`
gone on, rejoined, for a join no longer current against the settle's input tasks. -/
def TaskRel (st : Stepping) (T X : Task) : Prop :=
  X = T ∨ MergedNeverBack.GoesOnAsPass T X ∨
    (implements T = false ∧ ∃ M, (M = T ∨ MergedNeverBack.GoesOnAsPass T M) ∧ joinedCurrent st.s.tasks M = false ∧
      X = MergedNeverBack.rejoinedTask M)

/-- One pass keeps what L4 over the settle reads: distinct ids and the views of the tasks, the tasks running and
waiting for their attestation (`SettleWaits.Waits`), the mark (`markAt_settlePass`), the joins (`heads_pass`), and
`TaskRel` of the task at `k` (`task_settlePass`: a rejoin is of a join ready and stale on the pass's snapshot, so stale
on the settle's input, `joinedCurrent_heads`; a task waiting for its join stays). -/
theorem task_pass (st : Stepping) (k : Nat) (T : Task) (hT : st.s.tasks.getD k default = T)
    (hk : k < st.s.tasks.length) (hlen : ∀ u ∈ st.s.tasks, u.line.length < 2 ^ 62) (x : Stepping)
    (hx : C5Frames.DistinctTasks x.s ∧ x.s.tasks.map mview = st.s.tasks.map mview ∧ SettleWaits.Waits st x ∧
      MarkAt x k T T.«at» ∧ HeadsKept st.s.tasks x.s.tasks ∧ TaskRel st T (x.s.tasks.getD k default)) :
    C5Frames.DistinctTasks (settlePass x).s ∧ (settlePass x).s.tasks.map mview = st.s.tasks.map mview ∧
      SettleWaits.Waits st (settlePass x) ∧ MarkAt (settlePass x) k T T.«at» ∧
      HeadsKept st.s.tasks (settlePass x).s.tasks ∧ TaskRel st T ((settlePass x).s.tasks.getD k default) := by
  obtain ⟨hN, hv, hW, hM, hH, hR⟩ := hx
  have hids : x.s.tasks.map (·.id) = st.s.tasks.map (·.id) := ids_of_mview hv
  have hl : x.s.tasks.length = st.s.tasks.length := SettleFrame.length_of_ids hids
  have hkx : k < x.s.tasks.length := by rw [hl]; exact hk
  have hlenx : ∀ u ∈ x.s.tasks, u.line.length < 2 ^ 62 := lines_of_mview hv hlen
  have hline : (x.s.tasks.getD k default).line = T.line := by
    rw [← hT]
    exact congrArg (fun z => z.2.2.1) (getD_mview hv k)
  have himp : implements (x.s.tasks.getD k default) = implements T := by unfold implements; rw [hline]
  have hG := task_settlePass x k hN hkx hlenx (fun hr hw hok => by
    have he : x.s.tasks.getD k default = T := (hW k hr hw).trans hT
    rw [he] at hr hw hok ⊢
    exact hM he hr rfl hw hok)
  refine ⟨distinct_pass x hN, (mview_settlePass x hN).2.trans hv, hW.trans (SettleWaits.waits_pass x hN),
    markAt_settlePass x k T T.«at» hN hkx hM, heads_pass hN hH hl, ?_⟩
  have stale : ∀ X : Task, joinedCurrent (finishAttested x).s.tasks X = false →
      (joinInputs (finishAttested x).s.tasks X).2 = true → joinedCurrent st.s.tasks X = false := by
    intro X hj hr
    cases hc : joinedCurrent st.s.tasks X
    · rfl
    · rw [joinedCurrent_heads (heads_finish hH) X hc hr] at hj
      exact absurd hj (by decide)
  rcases hR with hX | hX | ⟨hiT, M, hMT, hjM, hX⟩
  · rcases hG with e | ⟨g, -⟩ | ⟨hi, hj, hr, -, e⟩
    · exact Or.inl (e.trans hX)
    · exact Or.inr (Or.inl (by rw [← hX]; exact g))
    · exact Or.inr (Or.inr ⟨by rw [← himp]; exact hi, x.s.tasks.getD k default, Or.inl hX, stale _ hj hr, e⟩)
  · rcases hG with e | ⟨g, -⟩ | ⟨hi, hj, hr, -, e⟩
    · exact Or.inr (Or.inl (by rw [e]; exact hX))
    · exact Or.inr (Or.inl (goesOn_trans hX g))
    · exact Or.inr (Or.inr ⟨by rw [← himp]; exact hi, x.s.tasks.getD k default, Or.inr hX, stale _ hj hr, e⟩)
  · have hjx : Joining (x.s.tasks.getD k default) := by rw [hX]; exact ⟨rfl, rfl⟩
    rcases hG with e | ⟨-, hs⟩ | ⟨-, -, -, hs, -⟩
    · exact Or.inr (Or.inr ⟨hiT, M, hMT, hjM, e.trans hX⟩)
    · exfalso
      rcases hs with hs | hs
      · rw [hjx.1] at hs; exact absurd hs (by decide)
      · rw [hjx.2] at hs; exact absurd hs (by decide)
    · exfalso
      rcases hs with hs | hs | hs
      · rw [hjx.1] at hs; exact absurd hs (by decide)
      · rw [hjx.2] at hs; exact absurd hs (by decide)
      · rw [hjx.2] at hs; exact absurd hs (by decide)

/-- L4, the settle: what it leaves of the task at `k`, where a wait of it for its attestation is held by a failure
recorded as defects of work on main (`hmark`): `T` itself; `T` gone on as after a pass; or the rejoin of `T`, or of `T`
gone on, a task that implements nothing, for a join no longer current against the settle's input tasks. Each pass keeps
`TaskRel` (`task_pass`). The last disjunct is weaker than the one-pass form (the rejoin of `T` itself, for a join stale on
the finish's tasks) for proof convenience only: that form is believed to hold under the repeated pass too, unproved, and
this one suffices for `MergedFailureStandsStep.out_task`. -/
theorem task_settleAttestations (st : Stepping) (k : Nat) (hN : C5Frames.DistinctTasks st.s)
    (hk : k < st.s.tasks.length) (hlen : ∀ u ∈ st.s.tasks, u.line.length < 2 ^ 62)
    (hmark : (st.s.tasks.getD k default).wait = WaitAttestation →
      mergedFailure st.s (st.s.tasks.getD k default) (rowAt st.s.rows (st.s.tasks.getD k default).id
        (st.s.tasks.getD k default).«at» (stepRole (st.s.tasks.getD k default))) = true) :
    (settleAttestations st).s.tasks.getD k default = st.s.tasks.getD k default ∨
    MergedNeverBack.GoesOnAsPass (st.s.tasks.getD k default) ((settleAttestations st).s.tasks.getD k default) ∨
    (implements (st.s.tasks.getD k default) = false ∧ ∃ M,
      (M = st.s.tasks.getD k default ∨ MergedNeverBack.GoesOnAsPass (st.s.tasks.getD k default) M) ∧
      joinedCurrent st.s.tasks M = false ∧
      (settleAttestations st).s.tasks.getD k default = MergedNeverBack.rejoinedTask M) := by
  have H := SettleRepeat.settle_inv (fun x => C5Frames.DistinctTasks x.s ∧
      x.s.tasks.map mview = st.s.tasks.map mview ∧ SettleWaits.Waits st x ∧
      MarkAt x k (st.s.tasks.getD k default) (st.s.tasks.getD k default).«at» ∧
      HeadsKept st.s.tasks x.s.tasks ∧ TaskRel st (st.s.tasks.getD k default) (x.s.tasks.getD k default))
    (fun x hx => task_pass st k (st.s.tasks.getD k default) rfl hk hlen x hx)
    st ⟨hN, rfl, SettleWaits.Waits.refl st, fun _ _ _ hw _ => hmark hw, HeadsKept.refl _, Or.inl rfl⟩
  exact H.2.2.2.2.2

/-! ## The witnesses L2's hypotheses exclude -/

namespace Counter

def stepA : LineStep := { (default : LineStep) with phase := Testing, role := Tester }
def stepB : LineStep := { (default : LineStep) with phase := Reviewing, role := Reviewer }
def dupX : Task := { (default : Task) with id := "a", line := [stepA, stepB], «at» := 1, state := TaskRunning }
def dupMarked : Row := { (default : Row) with task := "a", place := 1, role := Tester, mainFailureRecorded := true }
def dupB : Stepping :=
  { s := { (default : State) with tasks := [dupX, dupX], rows := [dupMarked] }, effects := [], «at» := 0 }

/-- The copy without distinct ids (`C5Frames.DistinctTasks`): two tasks `a` at place 1. The move on of the second
enters it by its id, which finds the first, still at place 1, so the entry writes a fresh row over the marked row of
place 1 and puts a run there. -/
theorem dup_moveOn :
    (rowAt dupB.s.rows "a" 1 Tester).mainFailureRecorded = true ∧
    (rowAt (moveOn dupB 1 default default default).s.rows "a" 1 Tester).mainFailureRecorded = false ∧
    (entryRun dupB.s.runs "a" 1 Tester).2 = false ∧
    (entryRun (moveOn dupB 1 default default default).s.runs "a" 1 Tester).2 = true := by
  decide +kernel

def ovX : Task := { (default : Task) with id := "a", «at» := Int64.maxValue, state := TaskRunning }
def ovMarked : Row :=
  { (default : Row) with task := "a", place := Int64.minValue, role := "", mainFailureRecorded := true }
def ovB : Stepping :=
  { s := { (default : State) with tasks := [ovX], rows := [ovMarked] }, effects := [], «at» := 0 }

/-- The copy at the `Int64` wrap: a task at `Int64.maxValue` moves on to `Int64.maxValue + 1 = Int64.minValue`, a
place no task stands below, and its entry writes a fresh row over the marked row there and puts a run there. -/
theorem wrap_moveOn :
    (rowAt ovB.s.rows "a" Int64.minValue "").mainFailureRecorded = true ∧
    (rowAt (moveOn ovB 0 default default default).s.rows "a" Int64.minValue "").mainFailureRecorded = false ∧
    (entryRun ovB.s.runs "a" Int64.minValue "").2 = false ∧
    (entryRun (moveOn ovB 0 default default default).s.runs "a" Int64.minValue "").2 = true := by
  decide +kernel

def s1 : LineStep := { (default : LineStep) with phase := Testing, role := "r1", attests := true }
def s2 : LineStep := { (default : LineStep) with phase := Testing, role := "r2" }
def s3 : LineStep := { (default : LineStep) with phase := Testing, role := "r3" }
def i1 : LineStep := { (default : LineStep) with phase := Implementing, role := "x", implements := true }
def sX0 : Task := { (default : Task) with id := "a", line := [s1, s2, s3], «at» := 3, state := TaskRunning,
                                          wait := WaitAttestation }
def sX1 : Task := { (default : Task) with id := "a", line := [i1, i1, i1], «at» := 3, state := TaskRunning,
                                          wait := WaitAttestation }
def sRows : List Row :=
  [{ (default : Row) with task := "a", place := 2, role := "r2", mainFailureRecorded := true },
   { (default : Row) with task := "a", place := 3, role := "r3", verdict := VerdictFail, completed := 1 },
   { (default : Row) with task := "a", place := 3, role := "x", verdict := VerdictPass, completed := 1 }]
def sB : Stepping :=
  { s := { (default : State) with tasks := [sX0, sX1], rows := sRows, attests := true, lingers := false },
    effects := [], «at» := 0 }

/-- The settle without distinct ids: two tasks `a`, both at place 3. Each pass finds its task by id, so both act on the
first: its failed row rejoins it at place 1, then the second's pass moves it on to place 2, whose marked row the entry
overwrites. -/
theorem dup_settle :
    (rowAt sB.s.rows "a" 2 "r2").mainFailureRecorded = true ∧
    (rowAt (settleAttestations sB).s.rows "a" 2 "r2").mainFailureRecorded = false := by
  decide +kernel

/-- `rowAt_moveOn` needs distinct ids (`hN`): without it, it is false (`dup_moveOn`). -/
theorem rowAt_moveOn_needs_distinctTasks : ¬ ∀ (B : Stepping) (i : Nat) (c : Handoff) (n : Notice) (w : StepRecord)
    (id : String) (p : Int64) (role : String), p ≠ Int64.minValue →
      (rowAt B.s.rows id p role).mainFailureRecorded = true → (∀ u ∈ B.s.tasks, u.id = id → p ≤ u.«at») →
      rowAt (moveOn B i c n w).s.rows id p role = rowAt B.s.rows id p role := fun h => by
  have e := congrArg Row.mainFailureRecorded
    (h dupB 1 default default default "a" 1 Tester (by decide) dup_moveOn.1 (by decide +kernel))
  rw [dup_moveOn.2.1, dup_moveOn.1] at e
  exact Bool.false_ne_true e

/-- `rowAt_moveOn` needs a place other than `Int64.minValue` (`hmin`): without it, it is false (`wrap_moveOn`). -/
theorem rowAt_moveOn_needs_place_above_min : ¬ ∀ (B : Stepping) (i : Nat) (c : Handoff) (n : Notice) (w : StepRecord)
    (id : String) (p : Int64) (role : String), C5Frames.DistinctTasks B.s →
      (rowAt B.s.rows id p role).mainFailureRecorded = true → (∀ u ∈ B.s.tasks, u.id = id → p ≤ u.«at») →
      rowAt (moveOn B i c n w).s.rows id p role = rowAt B.s.rows id p role := fun h => by
  have e := congrArg Row.mainFailureRecorded
    (h ovB 0 default default default "a" Int64.minValue "" (by show ([ovX].map (·.id)).Nodup; decide)
      wrap_moveOn.1 (by decide +kernel))
  rw [wrap_moveOn.2.1, wrap_moveOn.1] at e
  exact Bool.false_ne_true e

/-- `entryRun_moveOn` needs distinct ids (`hN`): without it, it is false (`dup_moveOn`). -/
theorem entryRun_moveOn_needs_distinctTasks : ¬ ∀ (B : Stepping) (i : Nat) (c : Handoff) (n : Notice)
    (w : StepRecord) (id : String) (p : Int64) (role : String), p ≠ Int64.minValue →
      (∀ u ∈ B.s.tasks, u.id = id → p ≤ u.«at») →
      (entryRun (moveOn B i c n w).s.runs id p role).1.entry = (entryRun B.s.runs id p role).1.entry ∧
      (entryRun (moveOn B i c n w).s.runs id p role).2 = (entryRun B.s.runs id p role).2 := fun h => by
  have e := (h dupB 1 default default default "a" 1 Tester (by decide) (by decide +kernel)).2
  rw [dup_moveOn.2.2.2, dup_moveOn.2.2.1] at e
  exact Bool.false_ne_true e.symm

/-- `entryRun_moveOn` needs a place other than `Int64.minValue` (`hmin`): without it, it is false (`wrap_moveOn`). -/
theorem entryRun_moveOn_needs_place_above_min : ¬ ∀ (B : Stepping) (i : Nat) (c : Handoff) (n : Notice)
    (w : StepRecord) (id : String) (p : Int64) (role : String), C5Frames.DistinctTasks B.s →
      (∀ u ∈ B.s.tasks, u.id = id → p ≤ u.«at») →
      (entryRun (moveOn B i c n w).s.runs id p role).1.entry = (entryRun B.s.runs id p role).1.entry ∧
      (entryRun (moveOn B i c n w).s.runs id p role).2 = (entryRun B.s.runs id p role).2 := fun h => by
  have e := (h ovB 0 default default default "a" Int64.minValue "" (by show ([ovX].map (·.id)).Nodup; decide)
    (by decide +kernel)).2
  rw [wrap_moveOn.2.2.2, wrap_moveOn.2.2.1] at e
  exact Bool.false_ne_true e.symm

/-- `rowAt_settleAttestations` needs distinct ids (`hN`): without it, it is false (`dup_settle`). -/
theorem rowAt_settleAttestations_needs_distinctTasks : ¬ ∀ (st : Stepping) (id : String) (p : Int64) (role : String),
    p ≠ Int64.minValue → (rowAt st.s.rows id p role).mainFailureRecorded = true →
      (∀ u ∈ st.s.tasks, u.id = id → p ≤ u.«at») →
      rowAt (settleAttestations st).s.rows id p role = rowAt st.s.rows id p role := fun h => by
  have e := congrArg Row.mainFailureRecorded (h sB "a" 2 "r2" (by decide) dup_settle.1 (by decide +kernel))
  rw [dup_settle.2, dup_settle.1] at e
  exact Bool.false_ne_true e

end Counter

/-! ## The axioms check -/

/-- info: 'Workflow.MergedFailureFrames.KindsKept.trans' depends on axioms: [propext] -/
#guard_msgs in #print axioms KindsKept.trans
/-- info: 'Workflow.MergedFailureFrames.kindsKept_moveOn' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms kindsKept_moveOn
/-- info: 'Workflow.MergedFailureFrames.kindsKept_rateStep' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms kindsKept_rateStep
/-- info: 'Workflow.MergedFailureFrames.kindsKept_readStep' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms kindsKept_readStep
/--
info: 'Workflow.MergedFailureFrames.kindsKept_settleAttestations' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms kindsKept_settleAttestations
/-- info: 'Workflow.MergedFailureFrames.endSteps_moveOn' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms endSteps_moveOn
/-- info: 'Workflow.MergedFailureFrames.rowAt_moveOn' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms rowAt_moveOn
/--
info: 'Workflow.MergedFailureFrames.rowAt_settleAttestations' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms rowAt_settleAttestations
/-- info: 'Workflow.MergedFailureFrames.entryRun_moveOn' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms entryRun_moveOn
/--
info: 'Workflow.MergedFailureFrames.Counter.rowAt_moveOn_needs_distinctTasks' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms Counter.rowAt_moveOn_needs_distinctTasks
/--
info: 'Workflow.MergedFailureFrames.Counter.rowAt_moveOn_needs_place_above_min' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms Counter.rowAt_moveOn_needs_place_above_min
/--
info: 'Workflow.MergedFailureFrames.Counter.entryRun_moveOn_needs_distinctTasks' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms Counter.entryRun_moveOn_needs_distinctTasks
/--
info: 'Workflow.MergedFailureFrames.Counter.entryRun_moveOn_needs_place_above_min' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms Counter.entryRun_moveOn_needs_place_above_min
/--
info: 'Workflow.MergedFailureFrames.Counter.rowAt_settleAttestations_needs_distinctTasks' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms Counter.rowAt_settleAttestations_needs_distinctTasks
/-- info: 'Workflow.MergedFailureFrames.task_moveOn' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms task_moveOn
/--
info: 'Workflow.MergedFailureFrames.endSteps_settleAttestations' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms endSteps_settleAttestations
/--
info: 'Workflow.MergedFailureFrames.task_settleAttestations' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms task_settleAttestations

end Workflow.MergedFailureFrames
