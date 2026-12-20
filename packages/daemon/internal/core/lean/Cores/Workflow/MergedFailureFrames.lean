import Cores.Workflow.Proofs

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

theorem Adds.rejoinAttester {a x : Stepping} {ti : Nat} (h : Adds P a x) :
    Adds P a (Workflow.rejoinAttester x ti) := by
  ok_unfold [Workflow.rejoinAttester]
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

theorem Adds.settleAttestations {P : Effect → Prop} [InnerSub P] [EndsSub P] {a x : Stepping} (h : Adds P a x) :
    Adds P a (Workflow.settleAttestations x) := by
  ok_unfold [Workflow.settleAttestations]
  repeat' mf_step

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

/-- A rejoin keeps a marked row: it clears the rows of the step it enters to `rejoinedRow`, which keeps a marked row
whole. -/
theorem rowAt_rejoin (x : Stepping) (j : Nat) {id : String} {p : Int64} {role : String}
    (hm : (rowAt x.s.rows id p role).mainFailureRecorded = true) :
    rowAt (rejoinAttester x j).s.rows id p role = rowAt x.s.rows id p role := by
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

/-! ### The settle of the attestations -/

theorem settleAttestations_eq' (st : Stepping) :
    settleAttestations st = if (!st.s.attests || st.s.lingers) = true then st
      else Id.run (forIn (finishAttested st).s.tasks (finishAttested st)
        (SettleAttest.settleBody (finishAttested st).s)) := by
  unfold settleAttestations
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

/-- The settle of the attestations keeps the marked row of a key whose place no task of its id stands below. Each of
its passes reads one task, by id: a pass of another id writes rows of that id alone; the pass of the key's id rejoins
its task, which keeps a marked row (`rejoinedRow`), or moves it on, from a place at or above the key's, to the place
after it. Hypotheses as `rowAt_moveOn`'s; the witness `Counter.dup_settle` refutes the statement without distinct ids. -/
theorem rowAt_settleAttestations (st : Stepping) (id : String) (p : Int64) (role : String)
    (hN : C5Frames.DistinctTasks st.s) (hmin : p ≠ Int64.minValue)
    (hm : (rowAt st.s.rows id p role).mainFailureRecorded = true)
    (hp : ∀ u ∈ st.s.tasks, u.id = id → p ≤ u.«at») :
    rowAt (settleAttestations st).s.rows id p role = rowAt st.s.rows id p role := by
  rw [settleAttestations_eq']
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

end Workflow.MergedFailureFrames
