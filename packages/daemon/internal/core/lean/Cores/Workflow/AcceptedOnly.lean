import Cores.Workflow.DoneOnlyStep
import Cores.Workflow.AcceptedMark
import Cores.Workflow.StartAgentSettle

/-!
# Over every step: only a sign-off's move names an accepted place (INFRA-6532 S4)

LEGION's decision of 2026-12-18 (00:59Z and 01:16Z): `Owe.accepted`, the place of the step an owner's sign-off
accepted, is set on the start of the step a sign-off's move enters (its `owe_task`, or the `await_agent` that holds it
for a busy agent) and is 0 on every other owe. `only_signOffs_name` states the second half over every event of the
copy's `step`, from every state with distinct task ids: an owe the step emits (an `owe_task`, an `owe_entry` or an
`await_agent`, `IsOwe`) carries 0, or it is a start (`owe_task` or `await_agent`) of a task of the input whose line
holds the owner's acceptance at the place after the one it names (`Named`): the place of the step that acceptance
accepted. The first half, that each sign-off's start carries that place, is `AcceptedPlace.lean`.

The proof walks every function of the copy with `AccIn s` (each owe of the stepping's effects carries 0 or is
`Named` in `s`), one lemma per function chosen by the head of the goal's term (`acc_step`, the walk `kept_step` takes in
`SettleKeeps.lean`): each owe the copy builds is a literal whose `accepted` is the default 0. The one writer of the
field is the sign-off's move (`acceptedMove`), in the two passes that call it, `settleSignOffs` and
`settleAttestations`; there the moved task's line is the input's (`DoneOnly.shape`, kept by `KeepsDone`), so the start
it marks is `Named`. A report reaches its settle through `C5Reach.ReachAt`, as `DoneOnlyStep.lean` reads it.
-/

namespace Workflow

set_option linter.unusedSimpArgs false

open DoneOnly

namespace AcceptedOnly

/-- An effect that carries an owe a carrier reads: an `owe_task`, an `owe_entry` or an `await_agent`. -/
def IsOwe (f : Effect) : Prop := f.kind = EffectOweTask ∨ f.kind = EffectOweEntry ∨ f.kind = EffectAwaitAgent

/-- A start of a task of `s` whose line holds the owner's acceptance at the place after the place it names: the place
of the step that acceptance accepted. -/
def Named (s : State) (f : Effect) : Prop :=
  (f.kind = EffectOweTask ∨ f.kind = EffectAwaitAgent) ∧
    ∃ T ∈ s.tasks, T.id = f.owe.task ∧ (stepAt T (f.owe.accepted + 1)).1.phase = Accepting

/-- An effect is no owe, or its owe carries no accepted place, or it names the step a sign-off accepted. -/
def Fine (s : State) (f : Effect) : Prop := ¬ IsOwe f ∨ f.owe.accepted = 0 ∨ Named s f

/-- Every effect of the stepping is `Fine`. -/
def AccIn (s : State) (x : Stepping) : Prop := ∀ f ∈ x.effects, Fine s f

def AccInP (s : State) (p : Bool × Stepping) : Prop := AccIn s p.2

def AccInStep (s : State) : ForInStep Stepping → Prop
  | .yield y => AccIn s y
  | .done y => AccIn s y

def AccInStepM (s : State) {β : Type} : ForInStep (Stepping × β) → Prop
  | .yield z => AccIn s z.1
  | .done z => AccIn s z.1

def OptAccIn (s : State) (o : Option (Bool × Stepping)) : Prop := ∀ r, o = some r → AccInP s r

def OptAccInStep (s : State) {β : Type} : ForInStep (Option (Bool × Stepping) × β) → Prop
  | .yield z => OptAccIn s z.1
  | .done z => OptAccIn s z.1

variable {s : State}

/-! ## The walk's combinators -/

theorem acc_ite {x y : Stepping} {c : Prop} [Decidable c] (hx : AccIn s x) (hy : AccIn s y) :
    AccIn s (if c then x else y) := by
  split
  · exact hx
  · exact hy

theorem acc_bind {m : Id Stepping} {k : Stepping → Id Stepping} (hm : AccIn s m)
    (hk : ∀ y, AccIn s y → AccIn s (k y)) : AccIn s (m >>= k) := hk _ hm

theorem accP_bind {m : Id Stepping} {k : Stepping → Id (Bool × Stepping)} (hm : AccIn s m)
    (hk : ∀ y, AccIn s y → AccInP s (k y)) : AccInP s (m >>= k : Id (Bool × Stepping)) := hk _ hm

theorem acc_pure {x : Stepping} (h : AccIn s x) : AccIn s (pure x : Id Stepping) := h

theorem acc_run {x : Id Stepping} (h : AccIn s x) : AccIn s (Id.run x) := h

theorem accP_run {x : Id (Bool × Stepping)} (h : AccInP s x) : AccInP s (Id.run x) := h

theorem accP_pure {b : Bool} {x : Stepping} (h : AccIn s x) : AccInP s (pure (b, x) : Id (Bool × Stepping)) := h

theorem accP_mk {b : Bool} {x : Stepping} (h : AccIn s x) : AccInP s (b, x) := h

theorem accP_ite {x y : Id (Bool × Stepping)} {c : Prop} [Decidable c] (hx : AccInP s x) (hy : AccInP s y) :
    AccInP s (if c then x else y) := by
  split
  · exact hx
  · exact hy

theorem acc_forIn {α : Type} {init : Stepping} {l : List α} {f : α → Stepping → Id (ForInStep Stepping)}
    (h0 : AccIn s init) (hf : ∀ x ∈ l, ∀ y, AccIn s y → AccInStep s (f x y)) : AccIn s (forIn l init f) := by
  induction l generalizing init with
  | nil => exact h0
  | cons x l ih =>
    rw [List.forIn_cons]
    have h1 := hf x List.mem_cons_self init h0
    generalize f x init = m at h1 ⊢
    cases m with
    | yield y => exact ih h1 fun b hb => hf b (List.mem_cons_of_mem _ hb)
    | done y => exact h1

theorem acc_forIn_range {n : Nat} {init : Stepping} {f : Nat → Stepping → Id (ForInStep Stepping)}
    (h0 : AccIn s init) (hf : ∀ i, ∀ y, AccIn s y → AccInStep s (f i y)) : AccIn s (forIn [:n] init f) := by
  rw [Std.Legacy.Range.forIn_eq_forIn_range']
  exact acc_forIn h0 fun i _ y hy => hf i y hy

theorem acc_forIn_fst {α β : Type} {init : Stepping × β} {l : List α}
    {f : α → Stepping × β → Id (ForInStep (Stepping × β))} (h0 : AccIn s init.1)
    (hf : ∀ x ∈ l, ∀ y : Stepping × β, AccIn s y.1 → AccInStepM s (f x y)) :
    AccIn s (Id.run (forIn l init f)).1 := by
  induction l generalizing init with
  | nil => exact h0
  | cons x l ih =>
    rw [List.forIn_cons]
    have h1 := hf x List.mem_cons_self init h0
    generalize f x init = m at h1 ⊢
    cases m with
    | yield y => exact ih h1 fun b hb => hf b (List.mem_cons_of_mem _ hb)
    | done y => exact h1

theorem acc_bind_fst {β : Type} {m : Id (Stepping × β)} {k : Stepping × β → Id Stepping}
    (hm : AccIn s (Id.run m).1) (hk : ∀ y : Stepping × β, AccIn s y.1 → AccIn s (k y)) :
    AccIn s (m >>= k : Id Stepping) := hk _ hm

theorem accStepM_yield {β : Type} {x : Stepping} {b : β} (h : AccIn s x) :
    AccInStepM s (pure (ForInStep.yield ⟨x, b⟩) : Id _) := h

theorem accStepM_done {β : Type} {x : Stepping} {b : β} (h : AccIn s x) :
    AccInStepM s (pure (ForInStep.done ⟨x, b⟩) : Id _) := h

theorem accStepM_yield_var {β : Type} {y : Stepping × β} (h : AccIn s y.1) :
    AccInStepM s (pure (ForInStep.yield y) : Id _) := h

theorem accStepM_done_var {β : Type} {y : Stepping × β} (h : AccIn s y.1) :
    AccInStepM s (pure (ForInStep.done y) : Id _) := h

theorem accStep_bind {m : Id Stepping} {k : Stepping → Id (ForInStep Stepping)} (hm : AccIn s m)
    (hk : ∀ y, AccIn s y → AccInStep s (k y)) : AccInStep s (m >>= k : Id (ForInStep Stepping)) := hk _ hm

theorem accStep_yield {y : Stepping} (h : AccIn s y) : AccInStep s (pure (ForInStep.yield y) : Id _) := h

theorem accStep_done {y : Stepping} (h : AccIn s y) : AccInStep s (pure (ForInStep.done y) : Id _) := h

theorem accStep_ite {x y : Id (ForInStep Stepping)} {c : Prop} [Decidable c] (hx : AccInStep s x)
    (hy : AccInStep s y) : AccInStep s (if c then x else y) := by
  split
  · exact hx
  · exact hy

theorem optAcc_forIn {α β : Type} {init : Option (Bool × Stepping) × β} {l : List α}
    {f : α → Option (Bool × Stepping) × β → Id (ForInStep (Option (Bool × Stepping) × β))}
    (h0 : OptAccIn s init.1)
    (hf : ∀ x ∈ l, ∀ y : Option (Bool × Stepping) × β, OptAccIn s y.1 → OptAccInStep s (f x y)) :
    OptAccIn s (Id.run (forIn l init f)).1 := by
  induction l generalizing init with
  | nil => exact h0
  | cons x l ih =>
    rw [List.forIn_cons]
    have h1 := hf x List.mem_cons_self init h0
    generalize f x init = m at h1 ⊢
    cases m with
    | yield y => exact ih h1 fun b hb => hf b (List.mem_cons_of_mem _ hb)
    | done y => exact h1

theorem accP_bind_early {β : Type} {m : Id (Option (Bool × Stepping) × β)}
    {k : Option (Bool × Stepping) × β → Id (Bool × Stepping)}
    (hm : OptAccIn s (Id.run m).1) (hk : ∀ y : Option (Bool × Stepping) × β, OptAccIn s y.1 → AccInP s (k y)) :
    AccInP s (m >>= k : Id (Bool × Stepping)) := hk _ hm

theorem optAccStep_done {β : Type} {b : Bool} {x : Stepping} {c : β} (h : AccIn s x) :
    OptAccInStep s (pure (ForInStep.done (some (b, x), c)) : Id _) := by
  intro r hr
  cases hr
  exact h

theorem optAccStep_yield_none {β : Type} {c : β} : OptAccInStep s (pure (ForInStep.yield (none, c)) : Id _) := by
  intro r hr
  cases hr

theorem optAccStep_yield_same {β : Type} {o : Option (Bool × Stepping)} {c : β} (h : OptAccIn s o) :
    OptAccInStep s (pure (ForInStep.yield (o, c)) : Id _) := h

theorem optAcc_some {o : Option (Bool × Stepping)} {r : Bool × Stepping} (h : OptAccIn s o) (hr : o = some r) :
    AccInP s (pure r : Id (Bool × Stepping)) := h r hr

theorem optAcc_none : OptAccIn s none := by
  intro r hr
  cases hr

/-! ## The leaves: an emitted effect, a record update, the return's rewrite of a failed input -/

/-- An emitted effect whose owe carries no accepted place. -/
theorem acc_emit {x : Stepping} {e : Effect} (h : AccIn s x) (he : e.owe.accepted = 0) : AccIn s (emit x e).2 := by
  intro f hf
  rw [emit_eq] at hf
  rcases List.mem_append.mp hf with hf | hf
  · exact h f hf
  · rw [List.mem_singleton.mp hf]
    exact Or.inr (Or.inl he)

/-- A record update that keeps the effects. -/
theorem acc_mk {x : Stepping} {S : State} {t : Core.Time} (h : AccIn s x) : AccIn s ⟨S, x.effects, t⟩ := h

/-- A stepping with no effects. -/
theorem acc_nil {S : State} {t : Core.Time} : AccIn s ⟨S, [], t⟩ := fun _ hf => absurd hf List.not_mem_nil

/-- An emitted effect that is no owe (`Quiet`). -/
theorem acc_quiet {x : Stepping} {f : Effect} (h : AccIn s x) (hq : Quiet f) : AccIn s (emit x f).2 := by
  intro g hg
  rw [emit_eq] at hg
  rcases List.mem_append.mp hg with hg | hg
  · exact h g hg
  · rw [List.mem_singleton.mp hg]
    refine Or.inl fun hk => ?_
    rcases hk with hk | hk | hk
    · exact hq.2.2.2.1 hk
    · exact hq.2.2.2.2.1 hk
    · exact hq.2.2.2.2.2 hk

/-- The return's rewrite of the failed input of an owe it emitted keeps each effect's kind, task and accepted place. -/
theorem acc_oweFailedFrom {x : Stepping} {S : State} {t : Core.Time} {n : Nat} {id : String} {why : FailedInput}
    (h : AccIn s x) : AccIn s ⟨S, oweFailedFrom x.effects n id why, t⟩ := by
  intro f hf
  show Fine s f
  rcases oweFailedFrom_shape x.effects n id why with he | ⟨i, -, he⟩
  · rw [he] at hf
    exact h f hf
  · rw [he] at hf
    rcases List.mem_or_eq_of_mem_set hf with hf | rfl
    · exact h f hf
    · by_cases hi : i < x.effects.length
      · have hm : x.effects.getD i default ∈ x.effects := by
          rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hi, Option.getD_some]
          exact List.getElem_mem hi
        have hg : Fine s (x.effects.getD i default) := h _ hm
        exact hg
      · have hd : x.effects.getD i default = default := by
          rw [List.getD_eq_getElem?_getD, List.getElem?_eq_none (Nat.le_of_not_lt hi), Option.getD_none]
        show Fine s { x.effects.getD i default with owe.failed := why }
        rw [hd]
        exact Or.inr (Or.inl rfl)

/-- The owe of an `owe`, whose accepted place is 0. -/
theorem AccIn.owe {x : Stepping} {k : EffectKind} {o : Owe} (h : AccIn s x) (ho : o.accepted = 0) :
    AccIn s (Workflow.owe x k o) := by
  intro f hf
  rw [owe_eq] at hf
  rcases List.mem_append.mp hf with hf | hf
  · exact h f hf
  · simp only [owedEffects, List.mem_cons, List.not_mem_nil, or_false] at hf
    rcases hf with rfl | rfl
    · exact Or.inr (Or.inl ho)
    · exact Or.inl (by simp [IsOwe, EffectOpen, EffectOweTask, EffectOweEntry, EffectAwaitAgent])

/-- Unfold one function and normalize its body for `acc_step`. -/
macro "acc_unfold" "[" ls:Lean.Parser.Tactic.simpLemma,* "]" : tactic => `(tactic| (
  simp (config := { zeta := false, zetaHave := false }) only [↓zetaData, ite_app, ite_app2, $ls,*]))

/-- Closes the accepted place of an owe the copy builds: a literal, or the owe a lemma's hypothesis names. -/
macro "acc_zero" : tactic => `(tactic| first | rfl | (dsimp only; rfl) | assumption | (simp only []) | decide)

open Lean Elab Tactic Meta in
/-- One step of `AccIn`, `AccInP`, `AccInStep`, `AccInStepM`, `OptAccIn` or `OptAccInStep` by the head of the term the
goal names: `kept_step`'s dispatch (`SettleKeeps.lean`), with the lemma `AccIn.f` for each function `f` of the copy,
an emit by `acc_emit`, an owe by `AccIn.owe`, and a record update by `acc_mk` or `acc_oweFailedFrom`. -/
elab "acc_step" : tactic => do
  let tgt ← withTransparency .none <| whnf (← instantiateMVars (← getMainTarget))
  if tgt.isForall then
    evalTactic (← `(tactic| intros))
    return
  unless tgt.isApp do
    throwError "acc_step: expected an applied predicate"
  let pred := tgt.getAppFn.constName?
  let x := tgt.appArg!.consumeMData
  if x.isFVar then
    evalTactic (← `(tactic| assumption))
    return
  if x.isLet then
    evalTactic (← `(tactic| dsimp only))
    return
  if pred == some ``OptAccIn then
    evalTactic (← `(tactic| first | exact optAcc_none | apply optAcc_forIn))
    return
  if pred == some ``AccInStepM then
    match x.getAppFn.constName? with
    | some ``ForInStep.done | some ``ForInStep.yield =>
      evalTactic (← `(tactic| first | assumption | (show AccIn _ _; dsimp only) | show AccIn _ _))
    | some ``ite | some ``dite => evalTactic (← `(tactic| split))
    | _ =>
      let y := x.appArg!
      match y.getAppFn.constName? with
      | some ``ForInStep.done =>
        evalTactic (← `(tactic| first | (apply accStepM_done_var; assumption) | apply accStepM_done))
      | some ``ForInStep.yield =>
        evalTactic (← `(tactic| first | (apply accStepM_yield_var; assumption) | apply accStepM_yield))
      | _ => evalTactic (← `(tactic| split))
    return
  if pred == some ``OptAccInStep then
    let y := x.appArg!
    match y.getAppFn.constName? with
    | some ``ForInStep.done => evalTactic (← `(tactic| apply optAccStep_done))
    | some ``ForInStep.yield =>
      evalTactic (← `(tactic| first | exact optAccStep_yield_none | apply optAccStep_yield_same))
    | _ => evalTactic (← `(tactic| split))
    return
  let n := match x with
    | .proj ``Prod 1 _ => some ``Prod.snd
    | _ => x.getAppFn.constName?
  let env ← getEnv
  let t ← (match n with
    | some ``ite =>
      if pred == some ``AccIn then `(tactic| first | apply acc_ite | split)
      else if pred == some ``AccInP then `(tactic| first | apply accP_ite | split)
      else if pred == some ``AccInStep then `(tactic| first | apply accStep_ite | split)
      else `(tactic| split)
    | some ``dite => `(tactic| split)
    | some c =>
      if isMatcherCore env c then `(tactic| split)
      else if c == ``Bind.bind then
        if pred == some ``AccInP then `(tactic| first | apply accP_bind | apply accP_bind_early)
        else if pred == some ``AccInStep then `(tactic| apply accStep_bind)
        else `(tactic| first | apply acc_bind | apply acc_bind_fst)
      else if c == ``ForIn.forIn then `(tactic| first | apply acc_forIn | apply acc_forIn_range)
      else if c == ``Prod.fst then
        if x.appArg!.isFVar then `(tactic| assumption)
        else if x.appArg!.isAppOf ``Prod.mk then `(tactic| dsimp only)
        else `(tactic| apply acc_forIn_fst)
      else if c == ``Id.run then
        if pred == some ``AccInP then `(tactic| apply accP_run) else `(tactic| apply acc_run)
      else if c == ``Pure.pure then
        if pred == some ``AccInStep then
          match x.appArg!.getAppFn.constName? with
          | some ``ForInStep.yield => `(tactic| apply accStep_yield)
          | _ => `(tactic| apply accStep_done)
        else if pred == some ``AccInP then
          if x.appArg!.isFVar then `(tactic| (apply optAcc_some <;> assumption)) else `(tactic| apply accP_pure)
        else `(tactic| apply acc_pure)
      else if c == ``Prod.mk then `(tactic| apply accP_mk)
      else if c == ``Prod.snd then do
        let inner := match x with
          | .proj _ _ e => e
          | _ => x.appArg!
        match inner.getAppFn.constName? with
        | some ``Workflow.emit => `(tactic| refine acc_emit ?_ (by acc_zero))
        | some c' =>
          let lemma := mkIdent (Name.str `Workflow.AcceptedOnly.AccIn c'.componentsRev.head!.toString)
          `(tactic| apply $lemma)
        | none => throwError "acc_step: no step for {x}"
      else if c == ``ForInStep.yield || c == ``ForInStep.done then `(tactic| show AccIn _ _)
      else if c == ``Workflow.Stepping.mk then
        `(tactic| first | exact acc_nil | apply acc_mk | apply acc_oweFailedFrom)
      else if c == ``Workflow.owe then `(tactic| refine AccIn.owe ?_ (by acc_zero))
      else do
        let lemma := mkIdent (Name.str `Workflow.AcceptedOnly.AccIn c.componentsRev.head!.toString)
        `(tactic| apply $lemma)
    | none => throwError "acc_step: no step for {x}" : TacticM (TSyntax `tactic))
  evalTactic t

/-! ## The functions of the copy, through their bodies -/

theorem AccIn.emit {x : Stepping} {e : Effect} (h : AccIn s x) (he : e.owe.accepted = 0) :
    AccIn s (Workflow.emit x e).2 := acc_emit h he

theorem AccIn.spend {x : Stepping} {r : Report} (h : AccIn s x) : AccIn s (spend x r) := h

theorem AccIn.mootOwed {x : Stepping} {m : Owed → Bool} {by_ : Core.Withdrawal} (h : AccIn s x) :
    AccIn s (mootOwed x m by_) := by
  acc_unfold [Workflow.mootOwed]
  repeat' acc_step

/-- A task's leave of its place (`leftFrom`) moots the starts owed to it there. -/
theorem AccIn.leftFrom {x : Stepping} {t : Task} {d : Int64} (h : AccIn s x) : AccIn s (leftFrom x t d) := by
  unfold Workflow.leftFrom
  split
  · exact AccIn.mootOwed h
  · exact h

theorem AccIn.closeOwed {x : Stepping} {m : Owed → Bool} {outcome : Core.Outcome} (h : AccIn s x) :
    AccIn s (closeOwed x m outcome) := by
  acc_unfold [Workflow.closeOwed]
  repeat' acc_step

theorem AccIn.tellEnded {x : Stepping} {n : Notice} (h : AccIn s x) : AccIn s (tellEnded x n) := by
  acc_unfold [Workflow.tellEnded]
  repeat' acc_step

theorem AccIn.forgetRunningAgent {x : Stepping} {task : String} (h : AccIn s x) :
    AccIn s (forgetRunningAgent x task) := by
  acc_unfold [Workflow.forgetRunningAgent]
  repeat' acc_step

theorem AccIn.clearSignOff {x : Stepping} {t : Task} (h : AccIn s x) : AccIn s (clearSignOff x t) := by
  obtain ⟨rows, hr⟩ := clearSignOff_eq x t
  rw [hr]; exact h

theorem AccIn.rememberRunningAgent {x : Stepping} {t : Task} {step : LineStep} {claim : String} (h : AccIn s x) :
    AccIn s (rememberRunningAgent x t step claim) := by
  acc_unfold [Workflow.rememberRunningAgent]
  repeat' acc_step

theorem AccIn.rememberHeldRetroAgent {x : Stepping} {task : String} (h : AccIn s x) :
    AccIn s (rememberHeldRetroAgent x task) := by
  acc_unfold [Workflow.rememberHeldRetroAgent]
  repeat' acc_step

theorem AccIn.removeAgentWait {x : Stepping} {i : Nat} (h : AccIn s x) : AccIn s (removeAgentWait x i) := h

theorem AccIn.mootAgentWait {x : Stepping} {i : Nat} {by_ : Core.Withdrawal} (h : AccIn s x) :
    AccIn s (mootAgentWait x i by_) := by
  acc_unfold [Workflow.mootAgentWait]
  repeat' acc_step

theorem AccIn.setAgentWaitFailure {x : Stepping} {episode : Core.EffectID} {failed : FailedInput} (h : AccIn s x) :
    AccIn s (setAgentWaitFailure x episode failed) := by
  rcases setAgentWaitFailure_spec x episode failed with he | ⟨j, w, -, -, he⟩
  · rw [he]; exact h
  · rw [he]; exact h

theorem AccIn.markAgentWait {x : Stepping} {from_ : Nat} {id : String} {why : FailedInput} (h : AccIn s x) :
    AccIn s (markAgentWait x from_ id why) := by
  obtain ⟨ws, hws⟩ := markAgentWait_eq x from_ id why
  rw [hws]
  exact h

theorem AccIn.mootAgentTask {x : Stepping} {task : String} {by_ : Core.Withdrawal} (h : AccIn s x) :
    AccIn s (mootAgentTask x task by_) := by
  acc_unfold [Workflow.mootAgentTask]
  repeat' acc_step

theorem AccIn.tellInputHead {x : Stepping} {input source verdict head : String} (h : AccIn s x) :
    AccIn s (tellInputHead x input source verdict head) := by
  acc_unfold [Workflow.tellInputHead]
  repeat' acc_step

theorem AccIn.queueAttestationRead {x : Stepping} {s' : State} {t : Task} (h : AccIn s x) :
    AccIn s (queueAttestationRead x s' t) := by
  acc_unfold [Workflow.queueAttestationRead]
  repeat' acc_step

theorem AccIn.waitAttestation {x : Stepping} {ti : Nat} (h : AccIn s x) : AccIn s (waitAttestation x ti) := by
  acc_unfold [Workflow.waitAttestation]
  repeat' acc_step

/-- The hold of a task for a verifying (`waitVerifying`) writes its wait alone and emits nothing. -/
theorem AccIn.waitVerifying {x : Stepping} {ti : Nat} (h : AccIn s x) : AccIn s (waitVerifying x ti) := by
  rcases waitVerifying_cases x ti with he | ⟨-, he⟩ <;> rw [he]
  · exact h
  · exact h

/-- The clear of the round a rejoin enters (`clearRejoinedRound`) writes the rows and the linked pull requests alone. -/
theorem AccIn.clearRejoinedRound {x : Stepping} {t : Task} {place : Int64} {step : LineStep} (h : AccIn s x) :
    AccIn s (clearRejoinedRound x t place step) := by
  rw [Workflow.clearRejoinedRound_eq]
  exact h

theorem AccIn.rejoinAttester {x : Stepping} {ti : Nat} {c : Bool} (h : AccIn s x) :
    AccIn s (rejoinAttester x ti c) := by
  acc_unfold [Workflow.rejoinAttester]
  repeat' acc_step

theorem AccIn.joinCarried {x : Stepping} (h : AccIn s x) : AccIn s (joinCarried x) := by
  acc_unfold [Workflow.joinCarried]
  repeat' acc_step

/-- The end of the waits for a verifying (`releaseVerifying`) writes the tasks' waits alone and emits nothing. -/
theorem AccIn.releaseVerifying {x : Stepping} (h : AccIn s x) : AccIn s (releaseVerifying x) := by
  rw [releaseVerifying_eq]
  split
  · exact h
  · exact h

/-- A lost worker's point (`keepLost`) writes the lost workers alone. -/
theorem AccIn.keepLost {x : Stepping} {l : Option LostWorker} (h : AccIn s x) : AccIn s (keepLost x l) := by
  obtain ⟨lw, hk⟩ := S6Judge.keepLost_eq x l
  rw [hk]
  exact h

theorem AccIn.endOverRuns {x : Stepping} {starting : Option StartPlace} (h : AccIn s x) :
    AccIn s (endOverRuns x starting) := by
  acc_unfold [Workflow.endOverRuns]
  repeat' acc_step

theorem AccIn.tellPullRequestAtAnotherHead {x : Stepping} {t : Task} {row : Row} {pr : PullRequest}
    (h : AccIn s x) : AccIn s (tellPullRequestAtAnotherHead x t row pr) := by
  acc_unfold [Workflow.tellPullRequestAtAnotherHead]
  repeat' acc_step

theorem AccIn.tellStuckMergeState {x : Stepping} {t : Task} {row : Row} {r : Round} (h : AccIn s x) :
    AccIn s (tellStuckMergeState x t row r) := by
  acc_unfold [Workflow.tellStuckMergeState]
  repeat' acc_step

theorem AccIn.holdRetro {x : Stepping} {ti : Nat} {t : Task} {hold : RetroHold} {n : Notice} (h : AccIn s x) :
    AccIn s (holdRetro x ti t hold n) := by
  acc_unfold [Workflow.holdRetro]
  repeat' acc_step

theorem AccIn.awaitChildren {x : Stepping} {ti : Nat} {t : Task} {mb : Bool} {c : Handoff} {n : Notice}
    {reason : String} (h : AccIn s x) : AccIn s (awaitChildren x ti t mb c n reason) := by
  acc_unfold [Workflow.awaitChildren]
  repeat' acc_step

theorem AccIn.holdsStart {x : Stepping} {t : Task} {mb : Bool} {c : Handoff} {n : Notice} {reason : String}
    (h : AccIn s x) : AccIn s (holdsStart x t mb c n reason).2 := by
  show AccInP s _
  acc_unfold [Workflow.holdsStart]
  repeat' acc_step

theorem AccIn.takeMerge {x : Stepping} {t : Task} {step : LineStep} {claim : String} {n : Notice} (h : AccIn s x) :
    AccIn s (takeMerge x t step claim n) := by
  acc_unfold [Workflow.takeMerge]
  repeat' acc_step

theorem AccIn.waitAgent {x : Stepping} {t : Task} {step : LineStep} {start : Owe} {since : Core.Time}
    (h : AccIn s x) : AccIn s (waitAgent x t step start since) := by
  acc_unfold [Workflow.waitAgent]
  repeat' acc_step

theorem AccIn.enterReady {x : Stepping} {t : Task} {step : LineStep} {claim reason : String}
    {movedBack fromAgent : Bool} {carried : Handoff} {ended : Notice} {failed : FailedInput} {fresh : Bool}
    (h : AccIn s x) : AccIn s (enterReady x t step claim movedBack carried reason ended fromAgent failed fresh) := by
  acc_unfold [Workflow.enterReady]
  repeat' acc_step

theorem AccIn.enter {x : Stepping} {t : Task} {movedBack : Bool} {carried : Handoff} {reason : String}
    {ended : Notice} {fresh : Bool} (h : AccIn s x) : AccIn s (enter x t movedBack carried reason ended fresh) := by
  acc_unfold [Workflow.enter]
  repeat' acc_step

theorem acc_foldl {α : Type} {init : Stepping} {l : List α} {f : Stepping → α → Stepping}
    (h0 : AccIn s init) (hf : ∀ y t, AccIn s y → AccIn s (f y t)) : AccIn s (l.foldl f init) := by
  induction l generalizing init with
  | nil => exact h0
  | cons t l ih => exact ih (hf _ _ h0)

/-- One pass of the settle's finish: its tells and reads (`SettleAttest.finishPass_eq`), then the tasks made done. -/
theorem AccIn.finishPass {x : Stepping} (h : AccIn s x) : AccIn s (finishPass x) := by
  have hT : AccIn s (SettleAttest.roundTells x) := by
    unfold SettleAttest.roundTells
    refine acc_foldl h fun y t hy => ?_
    split
    · exact hy
    · exact acc_foldl hy fun z e hz => by
        split
        · exact AccIn.tellInputHead hz
        · exact hz
  have hR : AccIn s (SettleAttest.roundReads x.s (SettleAttest.roundTells x)) := by
    unfold SettleAttest.roundReads
    refine acc_foldl hT fun y t hy => ?_
    split
    · exact hy
    · exact AccIn.queueAttestationRead hy
  rw [SettleAttest.finishPass_eq]
  exact hR

theorem AccIn.finishRounds {x : Stepping} : ∀ {n : Nat}, AccIn s x → AccIn s (finishRounds n x)
  | 0, h => h
  | n + 1, h => by
    unfold Workflow.finishRounds
    have h1 := AccIn.finishPass h
    dsimp only
    split
    · exact h1
    · exact AccIn.finishRounds h1

theorem AccIn.finishAttested {x : Stepping} (h : AccIn s x) : AccIn s (finishAttested x) := by
  have hr : AccIn s (finishRounds (x.s.tasks.length + 1) x) := AccIn.finishRounds h
  rcases SettleFrame.finishAttested_cases x with ⟨-, he⟩ | ⟨-, he⟩
  · rw [he]; exact hr
  · rw [he]
    unfold issueFinalDecision
    split
    · exact hr
    · split <;> exact AccIn.emit hr rfl

theorem AccIn.mergeAttested {x : Stepping} {ti : Nat} (h : AccIn s x) : AccIn s (mergeAttested x ti).2 := by
  show AccInP s _
  acc_unfold [Workflow.mergeAttested]
  repeat' acc_step

theorem AccIn.passGate {x : Stepping} {j : Nat} {ls : Bool} {t : Task} {ch : Bool} (h : AccIn s x) :
    AccIn s (SettleFrame.passGate x j ls t ch).2 := by
  have hM : AccIn s (Workflow.mergeAttested { x with s.tasks := putTask x.s.tasks j t } j).2 :=
    AccIn.mergeAttested (x := { x with s.tasks := putTask x.s.tasks j t }) h
  rw [SettleFrame.passGate_eq]
  generalize Workflow.mergeAttested { x with s.tasks := putTask x.s.tasks j t } j = R at hM ⊢
  split
  · split
    · exact AccIn.waitAttestation hM
    · split
      · exact hM
      · exact hM
  · split
    · exact h
    · exact h

theorem AccIn.passAttested {x : Stepping} {ti : Nat} (h : AccIn s x) : AccIn s (passAttested x ti).2 := by
  rw [SettleFrame.passAttested_eq, SettleFrame.recordThen_eq]
  exact AccIn.passGate h

theorem AccIn.moveOn {x : Stepping} {ti : Nat} {c : Handoff} {n : Notice} {w : StepRecord} (h : AccIn s x) :
    AccIn s (moveOn x ti c n w) := by
  have hp : AccIn s (Workflow.passAttested x ti).2 := AccIn.passAttested h
  acc_unfold [Workflow.moveOn]
  repeat' acc_step

theorem AccIn.returnInputStep {p : Stepping} {t : Task} {row : Row} {carried : Handoff} {id : String}
    (h : AccIn s p) : AccIn s (returnInputStep p t row carried id) := by
  unfold Workflow.returnInputStep
  dsimp only
  split
  · exact h
  · exact AccIn.markAgentWait (acc_oweFailedFrom (AccIn.enter (acc_mk (AccIn.leftFrom h))))

theorem AccIn.returnMoved {p : Stepping} {id : String} {why : FailedInput} (h : AccIn s p) :
    AccIn s (returnMoved p id why) := by
  unfold Workflow.returnMoved
  dsimp only
  exact AccIn.markAgentWait (acc_oweFailedFrom (AccIn.enter (acc_mk (AccIn.leftFrom h))))

theorem AccIn.returnLacking {x : Stepping} (h : AccIn s x) : AccIn s (returnLacking x) := by
  rw [returnLacking_eq]
  split
  · exact h
  · exact acc_forIn h fun t _ p hp => by
      show AccIn s (lackingStep x.s t p)
      unfold lackingStep
      split
      · split
        · exact AccIn.waitVerifying hp
        · exact AccIn.returnMoved hp
      · split
        · exact AccIn.rejoinAttester hp
        · split
          · apply readForward_of (P := AccIn s) hp
            intro f hk g hg
            rw [emit_eq] at hg
            rcases List.mem_append.mp hg with hg | hg
            · exact hp g hg
            · rw [List.mem_singleton.mp hg]
              exact Or.inl (by
                change ¬ IsOwe f
                simp (config := { decide := true }) [IsOwe, hk, EffectReadForward,
                  EffectOweTask, EffectOweEntry, EffectAwaitAgent])
          · exact hp

theorem AccIn.returnAttested {x : Stepping} {ti : Nat} {c : Handoff} (h : AccIn s x) :
    AccIn s (returnAttested x ti c).2 := by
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
  have htells : AccIn s (failedTells (Workflow.waitAttestation x ti) (x.s.tasks.getD ti default) (toldFor x ti)) := by
    unfold failedTells
    exact forIn_inv (AccIn s) (AccIn.waitAttestation h) fun _ _ p hp => AccIn.tellInputHead hp
  rcases Bool.eq_false_or_eq_true (aTaskVerifies x.s.tasks) with hv | hv
  -- while a task verifies the failed inputs are held, each hold writing one task's wait
  · rw [returnAttested_held_trace x ti c ha himp hins hf' hv]
    exact holdInputs_inv (AccIn s) (fun _ _ hp => AccIn.waitVerifying hp) _ _ htells
  · rw [returnAttested_input_trace x ti c ha himp hins hf' hv, returnInputTrace_loop]
    exact forIn_inv (AccIn s) htells fun _ _ p hp => AccIn.returnInputStep hp

theorem AccIn.returnWork {x : Stepping} {ti : Nat} {rt : Int64} {c : Handoff} {reason : String}
    {n : Notice} {w : StepRecord} (h : AccIn s x) : AccIn s (returnWork x ti rt c reason n w) := by
  have hr : AccIn s (Workflow.returnAttested x ti c).2 := AccIn.returnAttested h
  acc_unfold [Workflow.returnWork]
  repeat' acc_step

theorem AccIn.releaseHeldRetro {x : Stepping} (h : AccIn s x) : AccIn s (releaseHeldRetro x) := by
  acc_unfold [Workflow.releaseHeldRetro]
  repeat' acc_step

theorem AccIn.tellLateReview {x : Stepping} {ti : Nat} {entry : Int64} {c : Handoff} {row : Row} (h : AccIn s x) :
    AccIn s (tellLateReview x ti entry c row) := by
  acc_unfold [Workflow.tellLateReview]
  repeat' acc_step

theorem AccIn.mergerCompleted {x : Stepping} {t : Task} {r : Report} {entry : Run} (h : AccIn s x) :
    AccIn s (mergerCompleted x t r entry) := by
  acc_unfold [Workflow.mergerCompleted]
  repeat' acc_step

theorem AccIn.keepAttestations {x : Stepping} {ti : Nat} {r : Report} {kept : List Attestation} (h : AccIn s x) :
    AccIn s (keepAttestations x ti r kept) := by
  acc_unfold [Workflow.keepAttestations]
  repeat' acc_step

theorem AccIn.approveAttestation {x : Stepping} {t : Task} {row : Row} (h : AccIn s x) :
    AccIn s (approveAttestation x t row).2 := by
  show AccInP s _
  acc_unfold [Workflow.approveAttestation]
  repeat' acc_step

theorem AccIn.rejectedAttestation {x : Stepping} {t : Task} {row : Row} (h : AccIn s x) :
    AccIn s (rejectedAttestation x t row).2 := by
  show AccInP s _
  acc_unfold [Workflow.rejectedAttestation]
  repeat' acc_step

theorem AccIn.tellReviewerOnce {x : Stepping} {t : Task} {row : Row} {other : Nat} {kind : String}
    {words : String → String → String} (h : AccIn s x) : AccIn s (tellReviewerOnce x t row other kind words) := by
  acc_unfold [Workflow.tellReviewerOnce]
  repeat' acc_step

theorem AccIn.tellRejection {x : Stepping} {t : Task} {row : Row} {other : Nat} (h : AccIn s x) :
    AccIn s (tellRejection x t row other) := by
  acc_unfold [Workflow.tellRejection]
  repeat' acc_step

theorem AccIn.openRound {x : Stepping} {ti : Nat} {w : StepRecord} (h : AccIn s x) : AccIn s (openRound x ti w) := by
  acc_unfold [Workflow.openRound]
  repeat' acc_step

theorem AccIn.stuckRound {x : Stepping} {t : Task} {row : Row} {before r : Round} (h : AccIn s x) :
    AccIn s (stuckRound x t row before r) := by
  acc_unfold [Workflow.stuckRound]
  repeat' acc_step

/-- The end of a hold as a refusal (`endHold`): the task written, entered again at its place, and a word emitted. -/
theorem AccIn.endHold {x : Stepping} {ti : Nat} {reason : String} {w : StepRecord} (h : AccIn s x) :
    AccIn s (endHold x ti reason w) := by
  acc_unfold [Workflow.endHold]
  repeat' acc_step

/-- The end of a hold as work on main (`applyOnMain`): a move on, then the moved task's passed head written. -/
theorem AccIn.applyOnMain {x : Stepping} {at' : Core.Time} {ti : Nat} {c : Handoff} {n : Notice} {w : StepRecord}
    {head : String} (h : AccIn s x) : AccIn s (applyOnMain x at' ti c n w head) := by
  acc_unfold [Workflow.applyOnMain]
  repeat' acc_step

theorem AccIn.settleRound {x : Stepping} {ti : Nat} {row : Row} {before : Round} {at' : Core.Time} {c : Handoff}
    {n : Notice} {w : StepRecord} (h : AccIn s x) : AccIn s (settleRound x ti row before at' c n w) := by
  acc_unfold [Workflow.settleRound]
  repeat' acc_step

/-! ## The one writer of the field: the sign-off's move -/

/-- The sign-off's move (`acceptedMove`) of task `t` out of its step of phase `p`, where the step at `t`'s place is of
that phase and a task of `s` of `t`'s id has `t`'s line: each start it marks names the place before `t`'s, whose next
place is that acceptance. -/
theorem AccIn.acceptedMove {y : Stepping} {p : Phase} {t : Task} {n : Nat} (h : AccIn s y)
    (hT : ∃ T ∈ s.tasks, T.id = t.id ∧ T.line = t.line) (hp : p = Accepting → (stepAt t t.«at»).1.phase = Accepting) :
    AccIn s (Workflow.acceptedMove p t n y) := by
  rcases acceptedMove_cases p t n y with he | ⟨hpa, he⟩ <;> rw [he]
  · exact h
  · intro f hf
    rcases mem_markAccepted hf with hf | ⟨g, hg, rfl, hk, ht⟩
    · exact h f hf
    · obtain ⟨T, hTs, hTi, hTl⟩ := hT
      refine Or.inr (Or.inr ⟨hk, T, hTs, hTi.trans ht.symm, ?_⟩)
      show (stepAt T (t.«at» - 1 + 1)).1.phase = Accepting
      rw [Int64.sub_add_cancel, Rows.stepAt_congr hTl]
      exact hp hpa

/-- A task of a stepping whose tasks have the input's shapes, at an index of the list, has a task of the input of its
id and line. -/
theorem linked_of_shapes {x : Stepping} (hsh : x.s.tasks.map shape = s.tasks.map shape) {i : Nat}
    (hi : i < x.s.tasks.length) : ∃ T ∈ s.tasks, T.id = (x.s.tasks.getD i default).id ∧
      T.line = (x.s.tasks.getD i default).line := by
  have hl : i < s.tasks.length := by rw [← length_of_shape hsh]; exact hi
  refine ⟨s.tasks.getD i default, ?_, ?_⟩
  · rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hl, Option.getD_some]
    exact List.getElem_mem hl
  · have h := getD_shape hsh i
    exact ⟨(shape_eq h).1.symm, (shape_eq h).2.2.symm⟩

/-- The sign-off pass, from a stepping whose tasks have the input's shapes (INFRA-6532 S4); it keeps the tasks' done
too (`KeepsDone`). -/
theorem AccIn.settleSignOffs {x : Stepping} (h : AccIn s x) (hN : (x.s.tasks.map (·.id)).Nodup)
    (hsh : x.s.tasks.map shape = s.tasks.map shape) : AccIn s (settleSignOffs x) ∧ KeepsDone x (settleSignOffs x) :=
  SignOffRest.settleSignOffs_signed (fun b => AccIn s b ∧ KeepsDone x b)
    (fun b ti t hb hlt _ hcur hs => by
      have hr : t.state = TaskRunning := by
        unfold signedOff at hs
        generalize stepAt t t.«at» = p at hs
        obtain ⟨step, ok⟩ := p
        simp only [Bool.and_eq_true, beq_iff_eq] at hs
        exact hs.1.1.1.2
      exact ⟨AccIn.acceptedMove (AccIn.moveOn hb.1)
          (by rw [← hcur]; exact linked_of_shapes (hb.2.shapes.trans hsh) hlt) (fun e => e),
        KeepsDone.acceptedMove (KeepsDone.moveOn hb.2 fun hd =>
          absurd (hr.symm.trans ((congrArg (·.state) hcur).symm.trans hd)) (by decide))⟩)
    x hN ⟨h, KeepsDone.refl x hN⟩

/-- One pass of the settle of the attestations (`settlePass`), from a stepping whose tasks have the input's shapes:
each task it moves out of an owner's acceptance is one of the tasks the finish leaves, of the input's line. -/
theorem AccIn.settlePass {x : Stepping} (h : AccIn s x) (hN : (x.s.tasks.map (·.id)).Nodup)
    (hsh : x.s.tasks.map shape = s.tasks.map shape) : AccIn s (settlePass x) := by
  have hF : AccIn s (Workflow.finishAttested x) := AccIn.finishAttested h
  have hFk : KeepsDone x (Workflow.finishAttested x) := KeepsDone.finishAttested (KeepsDone.refl x hN)
  have hFsh : (Workflow.finishAttested x).s.tasks.map shape = s.tasks.map shape := hFk.shapes.trans hsh
  unfold Workflow.settlePass
  dsimp only [Id.run, pure, bind]
  split
  · exact h
  refine acc_forIn hF fun t ht y hy => ?_
  have hT : ∃ T ∈ s.tasks, T.id = t.id ∧ T.line = t.line := by
    obtain ⟨i, hi, rfl⟩ := List.getElem_of_mem ht
    have e : (Workflow.finishAttested x).s.tasks[i] = (Workflow.finishAttested x).s.tasks.getD i default := by
      rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hi, Option.getD_some]
    rw [e]
    exact linked_of_shapes hFsh hi
  acc_unfold []
  repeat' first
    | exact AccIn.acceptedMove (AccIn.moveOn hy) hT (fun e => e)
    | acc_step

/-! ## A taken report's stepping -/


/-- The settle of the attestations, its round (the sign-off pass, then the attestation pass) repeated until a round
changes nothing, from a stepping whose tasks have the input's shapes, which each pass keeps (`KeepsDone`). -/
theorem AccIn.settleAttestations {x : Stepping} (h : AccIn s x) (hN : (x.s.tasks.map (·.id)).Nodup)
    (hsh : x.s.tasks.map shape = s.tasks.map shape) : AccIn s (settleAttestations x) :=
  (SettleRepeat.settle_inv_of
    (fun b => AccIn s b ∧ (b.s.tasks.map (·.id)).Nodup ∧ b.s.tasks.map shape = s.tasks.map shape)
    (fun _ hy => have hk := KeepsDone.settlePass (KeepsDone.refl _ hy.2.1)
      ⟨AccIn.settlePass hy.1 hy.2.1 hy.2.2, by rw [hk.ids]; exact hy.2.1, hk.shapes.trans hy.2.2⟩)
    (fun _ hy => have hL := AccIn.settleSignOffs hy.1 hy.2.1 hy.2.2
      ⟨hL.1, by rw [hL.2.ids]; exact hy.2.1, hL.2.shapes.trans hy.2.2⟩)
    x ⟨h, hN, hsh⟩).1

/-- The report path's stepping before its settle (`C5Reach.Pre`) keeps `AccIn`: each of its writes does. -/
theorem pre_acc {t : Core.Time} {r : Report} {st : Stepping} (h : C5Reach.Pre s t r st) : AccIn s st := by
  induction h with
  | base row h =>
    subst h
    unfold takenWith
    exact AccIn.closeOwed acc_nil
  | keep _ _ _ ih => exact AccIn.keepAttestations ih
  | merger _ _ _ ih => exact AccIn.mergerCompleted ih
  | plain f hq _ ih => exact acc_quiet ih hq
  | rows _ _ ih => exact ih
  | lateReview _ _ _ _ _ ih => exact AccIn.tellLateReview ih
  | pullRequest _ _ _ _ ih => exact AccIn.tellPullRequestAtAnotherHead ih
  | ite _ _ iha ihb => exact acc_ite iha ihb

theorem reachAt_acc {t : Core.Time} {r : Report} {st : Stepping} (h : C5Reach.ReachAt s t r st) : AccIn s st := by
  induction h with
  | pre hp => exact pre_acc hp
  | moveOn _ _ _ hp => exact AccIn.moveOn (pre_acc hp)
  | returnWork _ _ _ _ hp => exact AccIn.returnWork (pre_acc hp)
  | settleRound _ _ _ _ _ _ hp => exact AccIn.settleRound (pre_acc hp)
  | plain f hq _ ih => exact acc_quiet ih hq
  | ite _ _ iha ihb => exact acc_ite iha ihb

/-! ## The events -/

/-- What the statement reads of a step's output: each effect is `Fine` in the input. -/
def AccOut (s : State) (out : State × List Effect) : Prop := ∀ f ∈ out.2, Fine s f

theorem accOut_of {X : Stepping} (h : AccIn s X) : AccOut s (X.s, X.effects) := h

theorem accOut_nil {S : State} : AccOut s (S, []) := fun _ hf => absurd hf List.not_mem_nil

theorem accOut_refuse {X : Stepping} {status : Int64} {code w : String} {unspent : Bool} (h : AccIn s X) :
    AccOut s (refuse X status code w unspent) :=
  accOut_of (acc_emit
    (e := { (default : Effect) with kind := EffectRefuse, refuse := { status, code, words := w, unspent } }) h rfl)

theorem accOut_refuseSpent {X : Stepping} {r : Report} {code w : String} (h : AccIn s X) :
    AccOut s (refuseSpent X r code w) :=
  accOut_refuse (AccIn.spend h)

/-- An auxiliary return can reopen ordinary work, but cannot attach an acceptance to a start. -/
private theorem AccIn.returnInput {p : Stepping} {id : String} {place : Int64}
    {why : FailedInput} {carried : Handoff} (h : AccIn s p) :
    AccIn s (returnInput p id place why carried) := by
  unfold Workflow.returnInput
  dsimp only
  exact AccIn.markAgentWait (acc_oweFailedFrom (AccIn.enter (acc_mk (AccIn.leftFrom h))))

private theorem AccIn.endAuxiliary {p : Stepping} {ending : StepRecord} (h : AccIn s p) :
    AccIn s (endAuxiliary p ending) := AccIn.emit (acc_mk h) rfl

private theorem accOut_completeAuxiliary {p : Stepping} {run : Run} {read : AuxiliaryRead} {r : Report}
    (h : AccIn s p) : AccOut s (completeAuxiliary p run read r) := by
  unfold completeAuxiliary
  simp only [Id.run_pure, Id.run_bind]
  split
  · exact accOut_refuse h
  split
  · exact accOut_refuse h
  split
  · exact accOut_refuse h
  split
  · exact accOut_refuse h
  split
  · exact accOut_of (AccIn.endAuxiliary (AccIn.mootOwed (AccIn.spend h)))
  split
  · exact accOut_refuse h
  split
  · exact accOut_refuse h
  apply accOut_of
  apply forIn_inv (AccIn s) (AccIn.endAuxiliary (AccIn.closeOwed (AccIn.spend h)))
  intro input _ p hp
  have he (evidence : List Attestation) : AccIn s { p with s.evidence := evidence } := hp
  dsimp only
  split
  · split
    · have ht := AccIn.tellInputHead (he _)
      split
      · split
        · exact AccIn.waitVerifying ht
        · exact AccIn.returnInput ht
      · exact ht
    · exact he _
  · exact he _

theorem accOut_report (t : Core.Time) (r : Report) (hN : (s.tasks.map (·.id)).Nodup) : AccOut s (report s t r) := by
  have ha : AccIn s { s, effects := [], «at» := t } := acc_nil
  rcases report_cases s r with hAux | h | h | h | h | h | h | h | h | h | ⟨hJ, hRL⟩ | h
  · rcases report_auxiliary_shape (t := t) hAux with ⟨run, read, -, -, he⟩ | ⟨code, words, he⟩
    · rw [he]
      exact accOut_completeAuxiliary ha
    · rw [he]
      exact accOut_refuse ha
  · rw [report_invalidReturnTo h]
    exact accOut_refuse ha
  · rw [report_noRun h]
    obtain ⟨code, w, h1⟩ :=
      servesNoRun_shape (s := s) (t := t) (T := s.tasks.getD (taskIndex s.tasks r.task).1 default) (r := r)
    rw [h1]
    exact accOut_refuse ha
  · obtain ⟨w, hw⟩ := report_stale (t := t) h
    rw [hw]
    exact accOut_refuseSpent ha
  · obtain ⟨code, w, hw⟩ := report_noTask (t := t) h
    rw [hw]
    exact accOut_refuseSpent ha
  · obtain ⟨w, hw⟩ := report_author (t := t) h
    rw [hw]
    exact accOut_refuse ha
  · obtain ⟨w, hw⟩ := report_superseded (t := t) h
    rw [hw]
    exact accOut_refuse ha
  · obtain ⟨code, w, hw⟩ := report_ahead (t := t) h
    rw [hw]
    exact accOut_refuse ha
  · obtain ⟨w, hw⟩ := report_behind (t := t) h
    rw [hw]
    exact accOut_refuse (acc_ite (acc_ite (acc_emit ha rfl) (AccIn.owe ha rfl)) ha)
  · obtain ⟨w, hw⟩ := report_stalePlace (t := t) h
    rw [hw]
    exact accOut_refuse ha
  · rcases report_later (t := t) hJ hRL with ⟨code, w, hw⟩ | ⟨status, code, w, hw⟩ | ⟨code, w, -, hw⟩
    · rw [hw]
      exact accOut_refuseSpent ha
    · rw [hw]
      exact accOut_refuse ha
    · rw [hw]
      exact accOut_refuse (AccIn.rejoinAttester ha)
  · obtain ⟨st, hR, hout⟩ := C5Reach.report_takenAt (t := t) h
    have hti : Case.index s r < s.tasks.length :=
      (taskIndex_found_proof (OfTask.bools h.1.1.1).2.1).1
    rw [hout]
    obtain ⟨a, hA, hk⟩ := reachAt_reached hN hti hR
    have hsh : st.s.tasks.map shape = s.tasks.map shape := hk.shapes.trans hA.2.2.1
    exact accOut_of (AccIn.settleAttestations (reachAt_acc hR) (by rw [ids_of_shape hsh]; exact hN) hsh)

theorem accOut_pullRequestEvent (t : Core.Time) (p : PullRequestEvent) : AccOut s (pullRequestEvent s t p) := by
  have ha : AccIn s { s := { s with pullRequest := p.pullRequest }, effects := [], «at» := t } := acc_nil
  unfold pullRequestEvent
  simp (config := { zeta := false, zetaHave := false }) only [↓zetaData, ↓pairMatch, ite_app, ite_app2, Id.run_pure,
    Id.run_bind]
  repeat' split
  all_goals first
    | exact accOut_nil
    | exact accOut_of ha
    | (refine accOut_of ?_
       repeat' acc_step)

theorem accOut_agentAvailable (at_ : Core.Time) (g : Int64) (point : Option WorkPoint) :
    AccOut s (agentAvailable s at_ g point) := by
  unfold agentAvailable
  split
  · exact accOut_nil
  · simp only [Id.run_bind, id_bind, id_pure, id_run]
    repeat' split
    all_goals first
      | exact accOut_nil
      | (refine accOut_of ?_
         repeat' acc_step)

theorem accOut_awaitAgent (t : Core.Time) (start : Owe) : AccOut s (awaitAgent s t start) := by
  rcases AwaitAgentRepeat.awaitAgent_cases s t start with h | ⟨ti, stp, hT, -, -, h⟩ | ⟨ti, stp, since, hT, -, h⟩ <;>
    rw [h]
  · exact accOut_nil
  · exact accOut_of (AccIn.enterReady acc_nil)
  · exact accOut_of (AccIn.waitAgent (AccIn.forgetRunningAgent (AccIn.mootOwed acc_nil)))

theorem accOut_signOff (t : Core.Time) (task : String) (hN : (s.tasks.map (·.id)).Nodup) :
    AccOut s (signOff s t task) := by
  unfold signOff
  dsimp only
  split
  · exact accOut_refuse acc_nil
  · exact accOut_of (AccIn.settleAttestations acc_nil hN rfl)

theorem accOut_settle (t : Core.Time) (hN : (s.tasks.map (·.id)).Nodup) : AccOut s (settle s t) := by
  unfold settle
  have hk := KeepsDone.releaseVerifying (KeepsDone.refl { s, effects := [], «at» := t } hN)
  have hA : AccIn s (Workflow.settleAttestations (releaseVerifying { s, effects := [], «at» := t })) :=
    AccIn.settleAttestations (AccIn.releaseVerifying acc_nil) (by rw [hk.ids]; exact hN) hk.shapes
  exact accOut_of (AccIn.returnLacking (AccIn.joinCarried (AccIn.releaseHeldRetro (AccIn.endOverRuns hA))))

/-! ### The S6 requests: the move back, the retry and the lost worker -/

/-- A move back (`moveBack`): the task written at the earlier place, entered there as a move enters it, and the run it
left ended. -/
theorem AccIn.moveBack {x : Stepping} {ti : Nat} {target : Int64} {reason : String} {n : Notice} {w : StepRecord}
    (h : AccIn s x) : AccIn s (moveBack x ti target reason n w) := by
  acc_unfold [Workflow.moveBack]
  repeat' acc_step

/-- A move back that nothing refuses (`applyBackward`): the defects it carries, the move back, and its post. -/
theorem AccIn.applyBackward {x : Stepping} {ti : Nat} {target : Int64} {b : Backward} (h : AccIn s x) :
    AccIn s (applyBackward x ti target b) := by
  acc_unfold [Workflow.applyBackward]
  repeat' acc_step

theorem accOut_backward (t : Core.Time) (b : Backward) : AccOut s (backward s t b) := by
  unfold backward
  split
  · exact accOut_refuse acc_nil
  · exact accOut_of (AccIn.applyBackward acc_nil)

/-- A retry's owe, or its re-send, names no accepted place: `retryOwe` sets none. -/
theorem retryJudge_unaccepted {at_ : Core.Time} {r : Retry} {o : Owe} {lost : Option LostWorker}
    (h : retryJudge s at_ r = .reowe o lost ∨ retryJudge s at_ r = .resend o) : o.accepted = 0 := by
  unfold retryJudge at h
  dsimp only at h
  split at h
  · simp at h
  split at h
  · simp at h
  split at h
  · simp at h
  split at h
  · simp at h
  split at h
  · split at h <;> simp at h
  split at h
  · simp at h
  split at h
  · simp at h
  split at h
  · simp at h
  split at h
  · simp only [Restart.resend.injEq, reduceCtorEq, false_or] at h
    subst h
    rfl
  · simp only [Restart.reowe.injEq, reduceCtorEq, or_false] at h
    obtain ⟨rfl, -⟩ := h
    rfl

/-- A lost worker's owe names no accepted place: the owe `workerLostJudge` builds sets none. -/
theorem workerLostJudge_unaccepted {at_ : Core.Time} {w : WorkerLost} {o : Owe} {lost : Option LostWorker}
    (h : workerLostJudge s at_ w = .reowe o lost) : o.accepted = 0 := by
  unfold workerLostJudge at h
  split at h
  · exact absurd h (by simp)
  split at h
  · exact absurd h (by simp)
  dsimp only at h
  split at h
  · exact absurd h (by simp)
  split at h
  · exact absurd h (by simp)
  simp only [Restart.reowe.injEq] at h
  obtain ⟨rfl, -⟩ := h
  rfl

/-- No lost worker re-sends an owe. -/
theorem workerLostJudge_ne_resend (at_ : Core.Time) (w : WorkerLost) (o : Owe) :
    workerLostJudge s at_ w ≠ .resend o := by
  intro hj
  rcases S6Judge.workerLostJudge_shape s at_ w with h' | ⟨o', p, h'⟩ | ⟨o', p, l, h'⟩ <;> rw [h'] at hj <;>
    exact absurd hj (by simp)

/-- What a retry's or a lost worker's decision does, where each owe it makes names no accepted place: a refusal, a start
held again, an owe or its re-send, a step entered as a move enters it, a stop's notice, or a hold for the children. -/
theorem accOut_restartOut (t : Core.Time) (j : Restart)
    (ho : ∀ o lost, j = .reowe o lost ∨ j = .resend o → o.accepted = 0) : AccOut s (restartOut s t j) := by
  cases j with
  | refused status code words => exact accOut_refuse acc_nil
  | nothing => exact accOut_nil
  | rehold ti start since =>
    exact accOut_of (AccIn.waitAgent (AccIn.forgetRunningAgent (AccIn.mootOwed acc_nil)))
  | reowe o lost =>
    rw [S6Judge.restartOut_reowe_eq]
    exact accOut_of (AccIn.owe (AccIn.keepLost acc_nil) (ho o lost (Or.inl rfl)))
  | resend o => exact accOut_of (acc_emit acc_nil (ho o none (Or.inr rfl)))
  | enter ti fresh reason => exact accOut_of (AccIn.enter acc_nil)
  | stopped o lost limit =>
    rw [S6Judge.restartOut_stopped_eq]
    exact accOut_of (acc_emit (AccIn.keepLost acc_nil) rfl)
  | awaitChildren ti reason => exact accOut_of (AccIn.awaitChildren acc_nil)

/-- Every step of the copy, from a state with distinct task ids, emits only `Fine` effects. -/
theorem step_accOut (s : State) (e : Event) (hN : (s.tasks.map (·.id)).Nodup) : AccOut s (step s e) := by
  unfold step
  by_cases h1 : (e.kind == EventReport) = true
  · simp only [h1, ↓reduceIte]
    exact accOut_report _ _ hN
  by_cases h2 : (e.kind == EventDelivered) = true
  · simp only [h1, h2, Bool.false_eq_true, ↓reduceIte]
    exact accOut_of (AccIn.closeOwed acc_nil)
  by_cases h3 : (e.kind == EventPullRequest) = true
  · simp only [h1, h2, h3, Bool.false_eq_true, ↓reduceIte]
    exact accOut_pullRequestEvent _ _
  by_cases h4 : (e.kind == EventAgentAvailable) = true
  · simp only [h1, h2, h3, h4, Bool.false_eq_true, ↓reduceIte]
    exact accOut_agentAvailable _ _ _
  by_cases h7 : (e.kind == EventAwaitAgent) = true
  · simp only [h1, h2, h3, h4, h7, Bool.false_eq_true, ↓reduceIte]
    exact accOut_awaitAgent _ _
  by_cases h8 : (e.kind == EventSettle) = true
  · simp only [h1, h2, h3, h4, h7, h8, Bool.false_eq_true, ↓reduceIte]
    exact accOut_settle _ hN
  by_cases h9 : (e.kind == EventSettleStart) = true
  · simp only [h1, h2, h3, h4, h7, h8, h9, Bool.false_eq_true, ↓reduceIte]
    unfold settleStart
    exact accOut_of (AccIn.endOverRuns acc_nil)
  by_cases h6 : (e.kind == EventWorkPoint && e.point.kind == "start") = true
  · simp only [h1, h2, h3, h4, h7, h8, h9, h6, Bool.false_eq_true, ↓reduceIte]
    exact accOut_agentAvailable _ _ _
  by_cases h10 : (e.kind == EventSignOff) = true
  · simp only [h1, h2, h3, h4, h7, h8, h9, h6, h10, Bool.false_eq_true, ↓reduceIte]
    exact accOut_signOff _ _ hN
  by_cases h11 : (e.kind == EventBackward) = true
  · simp only [h1, h2, h3, h4, h7, h8, h9, h6, h10, h11, Bool.false_eq_true, ↓reduceIte]
    exact accOut_backward _ _
  by_cases h12 : (e.kind == EventRetry) = true
  · simp only [h1, h2, h3, h4, h7, h8, h9, h6, h10, h11, h12, Bool.false_eq_true, ↓reduceIte]
    exact accOut_restartOut _ _ fun _ _ hj => retryJudge_unaccepted hj
  by_cases h13 : (e.kind == EventWorkerLost) = true
  · simp only [h1, h2, h3, h4, h7, h8, h9, h6, h10, h11, h12, h13, Bool.false_eq_true, ↓reduceIte]
    exact accOut_restartOut _ _ fun o _ hj =>
      hj.elim workerLostJudge_unaccepted fun hr => absurd hr (workerLostJudge_ne_resend _ _ o)
  · simp only [h1, h2, h3, h4, h7, h8, h9, h6, h10, h11, h12, h13, Bool.false_eq_true, ↓reduceIte]
    exact accOut_nil

/-! ## The statement -/

/-- Over every event, from every state with distinct task ids: an owe the step emits (`IsOwe`) that names an accepted
place is a start (`owe_task` or `await_agent`) of a task of the input whose line holds the owner's acceptance at the
place after the one it names (`Named`). Every other owe carries 0. -/
def OnlySignOffsName (stepFn : State → Event → State × List Effect) : Prop :=
  ∀ (s : State) (e : Event), (s.tasks.map (·.id)).Nodup →
    ∀ f ∈ (stepFn s e).2, IsOwe f → f.owe.accepted ≠ 0 → Named s f

/-- The copy's `step` names an accepted place only on the start of a step after an owner's acceptance. -/
theorem only_signOffs_name : OnlySignOffsName step := by
  intro s e hN f hf ho hne
  rcases step_accOut s e hN f hf with h | h | h
  · exact absurd ho h
  · exact absurd h hne
  · exact h

/-- info: 'Workflow.AcceptedOnly.step_accOut' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms step_accOut
/-- info: 'Workflow.AcceptedOnly.only_signOffs_name' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms only_signOffs_name

end AcceptedOnly

end Workflow
