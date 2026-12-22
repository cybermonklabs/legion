import Cores.ProgressLine.Workflow.C5

namespace ProgressLine
open _root_.Workflow

/-!
# C5 at a run's end, over a whole `Settle`

`C5.lean` proves the run-end pass alone (`endOverRuns_pass`): it withdraws, as run end, every task still owed for a
run it ends. No other pass of a `Settle` puts such a task back: the verifying-wait release and attestation settle
before it emit no run-end effect, and the later passes add an owed task only with an owe effect (`AddsOwes`).
The clause (`SettleRunEndOwes`, `settle_run_end_owes`) says a task owed for a run the run-end pass ended is one an
owe effect opened after that run's end. `Faults/ReleaseKeepsOwed.lean` refutes it with a release pass that leaves the
withdrawn task owed without an owe.
-/

namespace Workflow

set_option linter.unusedSimpArgs false

/-! ## A pass that owes a task only by an owe -/

/-- `b` is `a` and then effects `l`, none a run-end effect, and every task `b` owes is one `a` owes or one an owe in
`l` opened. -/
def AddsOwes (a b : Stepping) : Prop :=
  ∃ l, b.effects = a.effects ++ l ∧ (∀ f ∈ l, ¬ RunEndEffect f) ∧ ∀ o ∈ b.s.owed, o ∈ a.s.owed ∨ OwedBy l o

theorem OwedBy.sub {l l' : List Effect} {o : Owed} (h : OwedBy l o) (hs : ∀ g ∈ l, g ∈ l') : OwedBy l' o := by sorry

theorem AddsOwes.refl (a : Stepping) : AddsOwes a a := by sorry

theorem AddsOwes.trans {a b c : Stepping} (h1 : AddsOwes a b) (h2 : AddsOwes b c) : AddsOwes a c := by sorry

/-- An effect is no run-end effect where it is no step moot by run end and no `stopped` `end_step`. -/
theorem not_runEnd {f : Effect} (h1 : f.kind ≠ EffectMoot ∨ f.moot.kind ≠ ObligationStep ∨ f.moot.by_ ≠ Core.RunEnd)
    (h2 : f.kind ≠ EffectEndStep ∨ f.step.result ≠ ResultStopped) : ¬ RunEndEffect f := by sorry

/-- Closes `¬ RunEndEffect f` for an effect the copy builds, whose kind is a literal: no step moot by run end, and
no `end_step` or one whose result is a literal other than `stopped`. -/
macro "not_run_end_moot" : tactic => `(tactic| first
  | exact Or.inl (by (try dsimp only); decide)
  | exact Or.inr (Or.inl (by (try dsimp only); decide)))

macro "not_run_end_step" : tactic => `(tactic| first
  | exact Or.inl (by (try dsimp only); decide)
  | exact Or.inr (by (try dsimp only); decide)
  | exact Or.inr (by (try dsimp only); split <;> first | decide | assumption)
  | exact Or.inr (by (try dsimp only); show ResultPassed ≠ ResultStopped; decide)
  | exact Or.inr (by (try dsimp only); apply endingOf_not_stopped)
  | exact Or.inr (by (try dsimp only); assumption))

/-- Closes `¬ RunEndEffect f` for an effect the copy builds, whose kind is a literal: no step moot by run end, and
no `end_step` or one whose result is a literal other than `stopped` or is known not `stopped`. -/
macro "not_run_end" : tactic => `(tactic| exact not_runEnd (by not_run_end_moot) (by not_run_end_step))

/-- A record update that keeps the owed tasks and the effects. -/
theorem AddsOwes.mk {a x : Stepping} {S : State} {E : List Effect} {t : Core.Time} (h : AddsOwes a x)
    (he : E = x.effects) (ho : S.owed = x.s.owed) : AddsOwes a { s := S, effects := E, «at» := t } := by sorry

theorem AddsOwes.emit {a x : Stepping} {f : Effect} (hf : ¬ RunEndEffect f) (h : AddsOwes a x) :
    AddsOwes a (emit x f).2 := by sorry

theorem AddsOwes.keeps {a x y : Stepping} (hk : Keeps x y) (h : AddsOwes a x) : AddsOwes a y := by sorry

theorem AddsOwes.forgetRunningAgent {a x : Stepping} {task : String} (h : AddsOwes a x) :
    AddsOwes a (forgetRunningAgent x task) := by sorry

theorem AddsOwes.rememberRunningAgent {a x : Stepping} {t : Task} {step : LineStep} {claim : String}
    (h : AddsOwes a x) : AddsOwes a (rememberRunningAgent x t step claim) := by sorry

theorem AddsOwes.rememberHeldRetroAgent {a x : Stepping} {task : String} (h : AddsOwes a x) :
    AddsOwes a (rememberHeldRetroAgent x task) := by sorry

theorem AddsOwes.mootOwed {a x : Stepping} {m : Owed → Bool} {by_ : Core.Withdrawal} (hby : by_ ≠ Core.RunEnd)
    (h : AddsOwes a x) : AddsOwes a (mootOwed x m by_) := by sorry

theorem AddsOwes.owe {a x : Stepping} {kind : EffectKind} {o : Owe} (hk : kind = EffectOweTask)
    (hr : o.resent = false) (h : AddsOwes a x) : AddsOwes a (owe x kind o) := by sorry

theorem AddsOwes.tellEnded {a x : Stepping} {n : Notice} (h : AddsOwes a x) : AddsOwes a (tellEnded x n) := by sorry

theorem AddsOwes.mootAgentTask {a x : Stepping} {task : String} {by_ : Core.Withdrawal} (h : AddsOwes a x) :
    AddsOwes a (mootAgentTask x task by_) := by sorry

/-! ### Through the copy's `do` blocks: the steps `ok_step` takes for `Ok` (`C5.lean`), for `AddsOwes` -/

/-- `AddsOwes` of the stepping a `Bool × Stepping` helper returns. -/
def AddsP (a : Stepping) (p : Bool × Stepping) : Prop := AddsOwes a p.2

/-- `AddsOwes` of what a loop's pass hands on. -/
def AddsStep (a : Stepping) : ForInStep Stepping → Prop
  | .yield y => AddsOwes a y
  | .done y => AddsOwes a y

/-- `AddsOwes` of the stepping of what a pass of a loop with state `Stepping × β` hands on. -/
def AddsStepM (a : Stepping) {β : Type} : ForInStep (Stepping × β) → Prop
  | .yield z => AddsOwes a z.1
  | .done z => AddsOwes a z.1

/-- `AddsOwes` of an early return a loop may hold. -/
def OptAdds (a : Stepping) (o : Option (Bool × Stepping)) : Prop := ∀ r, o = some r → AddsP a r

/-- `OptAdds` of what a pass of an early-returning loop hands on. -/
def OptAddsStep (a : Stepping) {β : Type} : ForInStep (Option (Bool × Stepping) × β) → Prop
  | .yield z => OptAdds a z.1
  | .done z => OptAdds a z.1

theorem adds_ite {a x y : Stepping} {c : Prop} [Decidable c] (hx : AddsOwes a x) (hy : AddsOwes a y) :
    AddsOwes a (if c then x else y) := by sorry

theorem adds_bind {a : Stepping} {m : Id Stepping} {k : Stepping → Id Stepping} (hm : AddsOwes a m)
    (hk : ∀ y, AddsOwes a y → AddsOwes a (k y)) : AddsOwes a (m >>= k) := by sorry

theorem addsP_bind {a : Stepping} {m : Id Stepping} {k : Stepping → Id (Bool × Stepping)} (hm : AddsOwes a m)
    (hk : ∀ y, AddsOwes a y → AddsP a (k y)) : AddsP a (m >>= k : Id (Bool × Stepping)) := by sorry

theorem adds_pure {a x : Stepping} (h : AddsOwes a x) : AddsOwes a (Pure.pure x : Id Stepping) := by sorry

theorem adds_run {a : Stepping} {x : Id Stepping} (h : AddsOwes a x) : AddsOwes a (Id.run x) := by sorry

theorem addsP_run {a : Stepping} {x : Id (Bool × Stepping)} (h : AddsP a x) : AddsP a (Id.run x) := by sorry

theorem addsP_pure {a x : Stepping} {b : Bool} (h : AddsOwes a x) :
    AddsP a (Pure.pure (b, x) : Id (Bool × Stepping)) := by sorry

theorem addsP_mk {a x : Stepping} {b : Bool} (h : AddsOwes a x) : AddsP a (b, x) := by sorry

theorem addsP_ite {a : Stepping} {x y : Id (Bool × Stepping)} {c : Prop} [Decidable c] (hx : AddsP a x)
    (hy : AddsP a y) : AddsP a (if c then x else y) := by sorry

theorem adds_forIn {α : Type} {a init : Stepping} {l : List α} {f : α → Stepping → Id (ForInStep Stepping)}
    (h0 : AddsOwes a init) (hf : ∀ x ∈ l, ∀ y, AddsOwes a y → AddsStep a (f x y)) :
    AddsOwes a (forIn l init f) := by sorry

theorem adds_forIn_range {a init : Stepping} {n : Nat} {f : Nat → Stepping → Id (ForInStep Stepping)}
    (h0 : AddsOwes a init) (hf : ∀ x, ∀ y, AddsOwes a y → AddsStep a (f x y)) :
    AddsOwes a (forIn [:n] init f) := by sorry

theorem adds_forIn_fst {α β : Type} {a : Stepping} {init : Stepping × β} {l : List α}
    {f : α → Stepping × β → Id (ForInStep (Stepping × β))} (h0 : AddsOwes a init.1)
    (hf : ∀ x ∈ l, ∀ y : Stepping × β, AddsOwes a y.1 → AddsStepM a (f x y)) :
    AddsOwes a (Id.run (forIn l init f)).1 := by sorry

theorem adds_bind_fst {β : Type} {a : Stepping} {m : Id (Stepping × β)} {k : Stepping × β → Id Stepping}
    (hm : AddsOwes a (Id.run m).1) (hk : ∀ y : Stepping × β, AddsOwes a y.1 → AddsOwes a (k y)) :
    AddsOwes a (m >>= k : Id Stepping) := by sorry

theorem addsStepM_yield {β : Type} {a x : Stepping} {b : β} (h : AddsOwes a x) :
    AddsStepM a (Pure.pure (ForInStep.yield ⟨x, b⟩) : Id _) := by sorry

theorem addsStepM_done {β : Type} {a x : Stepping} {b : β} (h : AddsOwes a x) :
    AddsStepM a (Pure.pure (ForInStep.done ⟨x, b⟩) : Id _) := by sorry

theorem addsStepM_yield_var {β : Type} {a : Stepping} {y : Stepping × β} (h : AddsOwes a y.1) :
    AddsStepM a (Pure.pure (ForInStep.yield y) : Id _) := by sorry

theorem addsStepM_done_var {β : Type} {a : Stepping} {y : Stepping × β} (h : AddsOwes a y.1) :
    AddsStepM a (Pure.pure (ForInStep.done y) : Id _) := by sorry

theorem addsStep_bind {a : Stepping} {m : Id Stepping} {k : Stepping → Id (ForInStep Stepping)}
    (hm : AddsOwes a m) (hk : ∀ y, AddsOwes a y → AddsStep a (k y)) :
    AddsStep a (m >>= k : Id (ForInStep Stepping)) := by sorry

theorem addsStep_yield {a y : Stepping} (h : AddsOwes a y) : AddsStep a (Pure.pure (ForInStep.yield y) : Id _) := by sorry

theorem addsStep_done {a y : Stepping} (h : AddsOwes a y) : AddsStep a (Pure.pure (ForInStep.done y) : Id _) := by sorry

theorem addsStep_ite {a : Stepping} {x y : Id (ForInStep Stepping)} {c : Prop} [Decidable c] (hx : AddsStep a x)
    (hy : AddsStep a y) : AddsStep a (if c then x else y) := by sorry

theorem optAdds_forIn {α β : Type} {a : Stepping} {init : Option (Bool × Stepping) × β} {l : List α}
    {f : α → Option (Bool × Stepping) × β → Id (ForInStep (Option (Bool × Stepping) × β))} (h0 : OptAdds a init.1)
    (hf : ∀ x ∈ l, ∀ y : Option (Bool × Stepping) × β, OptAdds a y.1 → OptAddsStep a (f x y)) :
    OptAdds a (Id.run (forIn l init f)).1 := by sorry

theorem addsP_bind_early {β : Type} {a : Stepping} {m : Id (Option (Bool × Stepping) × β)}
    {k : Option (Bool × Stepping) × β → Id (Bool × Stepping)} (hm : OptAdds a (Id.run m).1)
    (hk : ∀ y : Option (Bool × Stepping) × β, OptAdds a y.1 → AddsP a (k y)) :
    AddsP a (m >>= k : Id (Bool × Stepping)) := by sorry

theorem optAddsStep_done {β : Type} {a x : Stepping} {b : Bool} {c : β} (h : AddsOwes a x) :
    OptAddsStep a (Pure.pure (ForInStep.done (some (b, x), c)) : Id _) := by sorry

theorem optAddsStep_yield_none {β : Type} {a : Stepping} {c : β} :
    OptAddsStep a (Pure.pure (ForInStep.yield (none, c)) : Id _) := by sorry

theorem optAddsStep_yield_same {β : Type} {a : Stepping} {o : Option (Bool × Stepping)} {c : β} (h : OptAdds a o) :
    OptAddsStep a (Pure.pure (ForInStep.yield (o, c)) : Id _) := by sorry

theorem optAdds_some {a : Stepping} {o : Option (Bool × Stepping)} {r : Bool × Stepping} (h : OptAdds a o)
    (hr : o = some r) : AddsP a (Pure.pure r : Id (Bool × Stepping)) := by sorry

theorem optAdds_none {a : Stepping} : OptAdds a none := by sorry

set_option hygiene false in
open Lean Elab Tactic Meta in
/-- One step of `AddsOwes`, `AddsP`, `AddsStep`, `AddsStepM`, `OptAdds` or `OptAddsStep` by the head of the term the
goal names: `ok_step`'s dispatch, with the lemma `AddsOwes.f` for each function `f` of the copy. -/
elab "adds_step" : tactic => withMainContext do
  let tgt := (← instantiateMVars (← getMainTarget)).consumeMData
  if tgt.isForall then
    evalTactic (← `(tactic| intros))
    return
  unless tgt.isApp do throwError "adds_step: no step for the goal {tgt}"
  let pred := tgt.getAppFn.constName?
  unless pred == some ``_root_.ProgressLine.Workflow.AddsOwes || pred == some ``_root_.ProgressLine.Workflow.AddsP || pred == some ``_root_.ProgressLine.Workflow.AddsStep ||
      pred == some ``_root_.ProgressLine.Workflow.AddsStepM || pred == some ``_root_.ProgressLine.Workflow.OptAdds || pred == some ``_root_.ProgressLine.Workflow.OptAddsStep do
    throwError "adds_step: no step for the goal {tgt}"
  let x := tgt.appArg!.consumeMData
  if x.isFVar then
    evalTactic (← `(tactic| assumption))
    return
  if x.isLet then
    evalTactic (← `(tactic| dsimp only))
    return
  if pred == some ``_root_.ProgressLine.Workflow.OptAdds then
    evalTactic (← `(tactic| first | exact optAdds_none | apply optAdds_forIn))
    return
  if pred == some ``_root_.ProgressLine.Workflow.AddsStepM then
    let y := x.appArg!
    match y.getAppFn.constName? with
    | some ``ForInStep.done =>
      evalTactic (← `(tactic| first | (apply addsStepM_done_var; assumption) | apply addsStepM_done))
    | some ``ForInStep.yield =>
      evalTactic (← `(tactic| first | (apply addsStepM_yield_var; assumption) | apply addsStepM_yield))
    | _ => evalTactic (← `(tactic| split))
    return
  if pred == some ``_root_.ProgressLine.Workflow.OptAddsStep then
    let y := x.appArg!
    match y.getAppFn.constName? with
    | some ``ForInStep.done => evalTactic (← `(tactic| apply optAddsStep_done))
    | some ``ForInStep.yield =>
      evalTactic (← `(tactic| first | exact optAddsStep_yield_none | apply optAddsStep_yield_same))
    | _ => evalTactic (← `(tactic| split))
    return
  let n := match x with
    | .proj ``Prod 1 _ => some ``Prod.snd
    | _ => x.getAppFn.constName?
  let env ← getEnv
  let t ← (match n with
    | some ``ite =>
      if pred == some ``_root_.ProgressLine.Workflow.AddsOwes then `(tactic| first | apply adds_ite | split)
      else if pred == some ``_root_.ProgressLine.Workflow.AddsP then `(tactic| first | apply addsP_ite | split)
      else if pred == some ``_root_.ProgressLine.Workflow.AddsStep then `(tactic| first | apply addsStep_ite | split)
      else `(tactic| split)
    | some ``dite => `(tactic| split)
    | some c =>
      if isMatcherCore env c then `(tactic| split)
      else if c == ``Bind.bind then
        if pred == some ``_root_.ProgressLine.Workflow.AddsP then `(tactic| first | apply addsP_bind | apply addsP_bind_early)
        else if pred == some ``_root_.ProgressLine.Workflow.AddsStep then `(tactic| apply addsStep_bind)
        else `(tactic| first | apply adds_bind | apply adds_bind_fst)
      else if c == ``ForIn.forIn then `(tactic| first | apply adds_forIn | apply adds_forIn_range)
      else if c == ``Prod.fst then
        if x.appArg!.isFVar then `(tactic| assumption)
        else if x.appArg!.isAppOf ``Prod.mk then `(tactic| dsimp only)
        else `(tactic| apply adds_forIn_fst)
      else if c == ``Id.run then
        if pred == some ``_root_.ProgressLine.Workflow.AddsP then `(tactic| apply addsP_run) else `(tactic| apply adds_run)
      else if c == ``Pure.pure then
        if pred == some ``_root_.ProgressLine.Workflow.AddsStep then
          match x.appArg!.getAppFn.constName? with
          | some ``ForInStep.yield => `(tactic| apply addsStep_yield)
          | _ => `(tactic| apply addsStep_done)
        else if pred == some ``_root_.ProgressLine.Workflow.AddsP then
          if x.appArg!.isFVar then `(tactic| (apply optAdds_some <;> assumption)) else `(tactic| apply addsP_pure)
        else `(tactic| apply adds_pure)
      else if c == ``Prod.mk then `(tactic| apply addsP_mk)
      else if c == ``Prod.snd then do
        let inner := match x with
          | .proj _ _ e => e
          | _ => x.appArg!
        match inner.getAppFn.constName? with
        | some ``Workflow.emit => `(tactic| refine AddsOwes.emit (by not_run_end) ?_)
        | some c' =>
          let lemma := mkIdent (Name.str `_root_.ProgressLine.Workflow.AddsOwes c'.componentsRev.head!.toString)
          `(tactic| (show AddsP _ _; apply $lemma))
        | none => throwError "adds_step: no step for {x}"
      else if c == ``Workflow.Stepping.mk then `(tactic| refine AddsOwes.mk ?_ rfl rfl)
      else if c == ``Workflow.owe then `(tactic| refine AddsOwes.owe rfl rfl ?_)
      else if c == ``Workflow.mootOwed then `(tactic| refine AddsOwes.mootOwed (by decide) ?_)
      else if c == ``Workflow.moveOn then
        `(tactic| refine AddsOwes.moveOn
          (by first | decide | (dsimp only; decide) | apply endingOf_not_stopped | assumption) ?_)
      else do
        let lemma := mkIdent (Name.str `_root_.ProgressLine.Workflow.AddsOwes c.componentsRev.head!.toString)
        `(tactic| apply $lemma)
    | none => throwError "adds_step: no step for {x}" : TacticM (TSyntax `tactic))
  evalTactic t

/-! ## The functions a `Settle` calls -/

theorem AddsOwes.holdRetro {a x : Stepping} {ti : Nat} {t : Task} {hold : RetroHold} {n : Notice}
    (h : AddsOwes a x) : AddsOwes a (holdRetro x ti t hold n) := by sorry

theorem AddsOwes.awaitChildren {a x : Stepping} {ti : Nat} {t : Task} {mb : Bool} {c : Handoff} {n : Notice}
    (h : AddsOwes a x) : AddsOwes a (awaitChildren x ti t mb c n) := by sorry

theorem AddsOwes.holdsStart {a x : Stepping} {t : Task} {mb : Bool} {c : Handoff} {n : Notice}
    (h : AddsOwes a x) : AddsP a (holdsStart x t mb c n) := by sorry

theorem AddsOwes.waitAgent {a x : Stepping} {t : Task} {step : LineStep} {start : Owe} {since : Core.Time}
    (h : AddsOwes a x) : AddsOwes a (waitAgent x t step start since) := by sorry

theorem AddsOwes.takeMerge {a x : Stepping} {t : Task} {step : LineStep} {claim : String} {n : Notice}
    (h : AddsOwes a x) : AddsOwes a (takeMerge x t step claim n) := by sorry

theorem AddsOwes.enterReady {a x : Stepping} {t : Task} {step : LineStep} {claim reason : String}
    {movedBack fromAgent : Bool} {carried : Handoff} {ended : Notice} {failed : FailedInput} (h : AddsOwes a x) :
    AddsOwes a (enterReady x t step claim movedBack carried reason ended fromAgent failed) := by sorry

theorem AddsOwes.enter {a x : Stepping} {t : Task} {movedBack : Bool} {carried : Handoff} {reason : String}
    {ended : Notice} (h : AddsOwes a x) : AddsOwes a (enter x t movedBack carried reason ended) := by sorry

theorem AddsOwes.waitAttestation {a x : Stepping} {ti : Nat} (h : AddsOwes a x) :
    AddsOwes a (waitAttestation x ti) := by sorry

theorem AddsOwes.tellInputHead {a x : Stepping} {input source verdict head : String} (h : AddsOwes a x) :
    AddsOwes a (tellInputHead x input source verdict head) := by sorry

theorem AddsOwes.queueAttestationRead {a x : Stepping} {s' : State} {t : Task} (h : AddsOwes a x) :
    AddsOwes a (queueAttestationRead x s' t) := by sorry

theorem AddsOwes.finishPass {a x : Stepping} (h : AddsOwes a x) : AddsOwes a (finishPass x) := by sorry

theorem AddsOwes.finishRounds {a : Stepping} : ∀ {n : Nat} {x : Stepping}, AddsOwes a x → AddsOwes a (finishRounds n x)
  := by sorry

theorem AddsOwes.finishAttested {a x : Stepping} (h : AddsOwes a x) : AddsOwes a (finishAttested x) := by sorry

theorem AddsOwes.mergeAttested {a x : Stepping} {ti : Nat} (h : AddsOwes a x) : AddsP a (mergeAttested x ti) := by sorry

theorem AddsOwes.passAttested {a x : Stepping} {ti : Nat} (h : AddsOwes a x) : AddsP a (passAttested x ti) := by sorry

theorem AddsOwes.clearRejoinedRound {a x : Stepping} {t : Task} {place : Int64} {step : LineStep} (h : AddsOwes a x) :
    AddsOwes a (clearRejoinedRound x t place step) := by sorry

theorem AddsOwes.waitVerifying {a x : Stepping} {ti : Nat} (h : AddsOwes a x) : AddsOwes a (waitVerifying x ti) := by sorry

theorem AddsOwes.releaseVerifying {a x : Stepping} (h : AddsOwes a x) : AddsOwes a (releaseVerifying x) := by sorry

theorem AddsOwes.rejoinAttester {a x : Stepping} {ti : Nat} (h : AddsOwes a x) :
    AddsOwes a (rejoinAttester x ti) := by sorry

theorem AddsOwes.reenterReview {a x : Stepping} {ti : Nat} (h : AddsOwes a x) :
    AddsOwes a (reenterReview x ti) := by sorry

/-- No step record a step ends with is `stopped` (`NoStop`): `endingOf` ends a step passed, failed or unset. -/
theorem endingOf_not_stopped (s : State) (t : Task) (stands : Phase) (row : Row) (entry : Run) :
    (endingOf s t stands row entry).2.result ≠ ResultStopped := by sorry

theorem AddsOwes.moveOn {a x : Stepping} {ti : Nat} {c : Handoff} {n : Notice} {w : StepRecord}
    (hw : w.result ≠ ResultStopped) (h : AddsOwes a x) : AddsOwes a (moveOn x ti c n w) := by sorry

/-- One attestation pass of a `Settle` emits no run-end effect and owes a task only by an owe. -/
theorem AddsOwes.settlePass {a x : Stepping} (h : AddsOwes a x) : AddsOwes a (settlePass x) := by sorry

/-- The attestation settle of a `Settle`, its pass repeated, emits no run-end effect and owes a task only by an owe. -/
theorem AddsOwes.settleAttestations {a x : Stepping} (h : AddsOwes a x) : AddsOwes a (settleAttestations x) := by sorry

/-- The release pass of a `Settle` emits no run-end effect and owes a task only by an owe. -/
theorem AddsOwes.releaseHeldRetro {a x : Stepping} (h : AddsOwes a x) : AddsOwes a (releaseHeldRetro x) := by sorry

/-- The join pass of a `Settle` emits no run-end effect and owes no task. -/
theorem AddsOwes.joinCarried {a x : Stepping} (h : AddsOwes a x) : AddsOwes a (joinCarried x) := by sorry

/-- The return's rewrite of the failed input of an owe it emitted, at or after `n`: the owed tasks stay, and the
rewritten effect is of the same kind and owes the same run. -/
theorem AddsOwes.oweFailedFrom {a x : Stepping} {n : Nat} {id : String} {why : FailedInput} (h : AddsOwes a x)
    (hn : a.effects.length ≤ n) : AddsOwes a { x with effects := Workflow.oweFailedFrom x.effects n id why } := by sorry

/-- The return's search for the start it owed changes only the held starts. -/
theorem AddsOwes.markAgentWait {a q : Stepping} {from_ : Nat} {id : String} {why : FailedInput}
    (h : AddsOwes a q) : AddsOwes a (markAgentWait q from_ id why) := by sorry

/-- Leaving a task's place withdraws obligations without a run end. -/
theorem AddsOwes.leftFrom {a x : Stepping} {t : Task} {d : Int64} (h : AddsOwes a x) :
    AddsOwes a (leftFrom x t d) := by sorry

/-- The settle's return withdraws the old place, enters the task, marks the failure and searches for its start. -/
theorem AddsOwes.returnMoved {a p : Stepping} {id : String} {why : FailedInput} (h : AddsOwes a p) :
    AddsOwes a (returnMoved p id why) := by sorry

/-- The return pass of a `Settle` emits no run-end effect and owes a task only by an owe; its rejoin owes none. -/
theorem AddsOwes.returnLacking {a x : Stepping} (h : AddsOwes a x) : AddsOwes a (returnLacking x) := by sorry

/-! ## The clause -/

/-- C5 at a run's end, over a whole `Settle` (`doc.go`, "A Settle at time t"): after a `Settle`, a task owed for a run
the step ended (a `stopped` `end_step` of the task's task, role and an entry above 0, at index `i`) is one an owe effect
of this step opened after that end, at an entry the release pass or the return pass made. -/
def SettleRunEndOwes (stepFn : State → Event → State × List Effect) : Prop :=
  ∀ (s : State) (e : Event), e.kind = EventSettle →
    ∀ (i : Nat) (g : Effect), (stepFn s e).2[i]? = some g → g.kind = EffectEndStep → g.step.result = ResultStopped →
      0 < g.step.entry → ∀ o ∈ (stepFn s e).1.owed, OwedForRun o g →
        ∃ j h, i < j ∧ (stepFn s e).2[j]? = some h ∧ OwedBy [h] o

theorem step_settle_eq {s : State} {e : Event} (he : e.kind = EventSettle) : step s e = settle s e.«at» := by sorry

/-- C5 at a run's end over a whole `Settle`: the verifying-wait release, attestation settle and join pass emit no run-end
effect, so a `stopped` `end_step` is the run-end pass's (`endOverRuns_pass`), which leaves no task owed for its run; and
the release, join and return passes after it owe a task only by an owe effect of theirs (`AddsOwes`). -/
theorem settle_run_end_owes : SettleRunEndOwes step := by sorry

/-- A `Settle` ends a run of another generation, withdrawing as run end the task still owed for it, and leaves nothing
owed for it: the clause's hypotheses hold of the copy, which owes no task for the run again. -/
theorem settle_run_end_coverage :
    (step C5Witness.overRun (NewSettle 300)).2.any (fun f => f.kind == EffectMoot && f.moot.by_ == Core.RunEnd) ∧
    (step C5Witness.overRun (NewSettle 300)).2.any (fun f => f.kind == EffectEndStep &&
      f.step.result == ResultStopped && f.step.entry == 1) ∧
    (step C5Witness.overRun (NewSettle 300)).1.owed = [] := by sorry

/-! ## The axioms check -/


end Workflow

end ProgressLine
