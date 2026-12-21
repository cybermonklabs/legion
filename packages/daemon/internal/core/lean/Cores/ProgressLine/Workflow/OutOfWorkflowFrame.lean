import Cores.ProgressLine.Workflow.StartRunFrame
import Cores.ProgressLine.Workflow.Fact

namespace ProgressLine
open _root_.Workflow

/-!
# The workflow core never takes an issue into or out of the workflow

The core's state holds whether the issue is out of the workflow (`State.outOfWorkflow`, the loader's `OutOfWorkflow`).
No function of the copy's step writes it: only the engine does, through a write (`EngineWrite`, `Fact.lean`) such as the
leave (`endTasks`) and the new generation that brings the issue back (`newRun`). `step_outOfWorkflow` states it over
every event; the heads' walk reads it to keep an issue out of the workflow out of it across its core events
(`ProgressHeads.lean`, LEGION 2026-12-19 05:54:34Z: a version over an issue out of the workflow is written and starts
nothing, `VersionRules.out_of_workflow_starts_nothing`).

`Ow O st` is the frame the proof walks the step's functions with, as `StartRunFrame`'s `Rf` walks the open runs:
the stepping's `outOfWorkflow` is `O`. `ow_step` takes one step of it by the head of the goal's term.
-/

namespace Workflow

set_option linter.unusedSimpArgs false

/-! ## The frame -/

/-- The stepping's `outOfWorkflow` is `O`. -/
def Ow (O : Bool) (st : Stepping) : Prop := st.s.outOfWorkflow = O

def OwP (O : Bool) (p : Bool × Stepping) : Prop := Ow O p.2

def OwStep (O : Bool) : ForInStep Stepping → Prop
  | .yield y => Ow O y
  | .done y => Ow O y

def OwStepM (O : Bool) {β : Type} : ForInStep (Stepping × β) → Prop
  | .yield z => Ow O z.1
  | .done z => Ow O z.1

def OptOw (O : Bool) (o : Option (Bool × Stepping)) : Prop := ∀ r, o = some r → OwP O r

def OptOwStep (O : Bool) {β : Type} : ForInStep (Option (Bool × Stepping) × β) → Prop
  | .yield z => OptOw O z.1
  | .done z => OptOw O z.1

variable {O : Bool}

theorem ow_init (s : State) (t : Core.Time) : Ow s.outOfWorkflow { s, effects := [], «at» := t } := rfl

theorem ow_emit {st : Stepping} {f : Effect} (h : Ow O st) : Ow O (emit st f).2 := by
  unfold emit
  exact h

theorem ow_ite {a b : Stepping} {c : Prop} [Decidable c] (ha : Ow O a) (hb : Ow O b) : Ow O (if c then a else b) := by
  split
  · exact ha
  · exact hb

/-- A write of a stepping that keeps its `outOfWorkflow`, whatever else it writes. -/
theorem ow_update {x : Stepping} {issue tree owner : String} {generation : Int64} {lingers mergerOwed : Bool}
    {receipts : List MergerReceipt} {attests : Bool} {evidence : List Attestation} {told : List Told}
    {pullRequest : PullRequest} {implementer : String} {movedAt : Core.Time} {tasks : List Task} {runs : List Run}
    {rows : List Row} {applied : List Applied} {owed : List Owed} {lastEffect : Core.EffectID} {planRoles : List String}
    {ownArchitect : String} {childrenWait : ChildrenWait} {childrenWaitedAt : Core.Time}
    {openChildren : List OpenChild} {beneath : List String} {resting : List RestingRoot} {linked : List PullRequest}
    {closeHeld : Bool} {entries : List RoleEntry} {agentWaiters : List AgentWaiter} {runningAgentsKnown : Bool}
    {runningAgents : List AgentOccupant} {openRuns : List OpenRun} {treeWaits mergeCannotLand : Bool}
    {effects : List Effect} {at' : Core.Time} (h : Ow O x) :
    Ow O ⟨⟨issue, tree, generation, owner, lingers, mergerOwed, receipts, attests, evidence, told,
      pullRequest, implementer, movedAt, tasks, runs, rows, applied, owed, lastEffect, planRoles, x.s.outOfWorkflow,
      ownArchitect, childrenWait, childrenWaitedAt, openChildren, beneath, resting, linked, closeHeld, entries,
      agentWaiters, runningAgentsKnown, runningAgents, openRuns, treeWaits, mergeCannotLand⟩, effects, at'⟩ :=
  h

theorem ow_bind {m : Id Stepping} {k : Stepping → Id Stepping} (hm : Ow O m) (hk : ∀ y, Ow O y → Ow O (k y)) :
    Ow O (m >>= k) := hk _ hm

theorem owP_bind {m : Id Stepping} {k : Stepping → Id (Bool × Stepping)} (hm : Ow O m)
    (hk : ∀ y, Ow O y → OwP O (k y)) : OwP O (m >>= k : Id (Bool × Stepping)) := hk _ hm

theorem ow_pure {x : Stepping} (h : Ow O x) : Ow O (pure x : Id Stepping) := h

theorem ow_run {x : Id Stepping} (h : Ow O x) : Ow O (Id.run x) := h

theorem owP_run {x : Id (Bool × Stepping)} (h : OwP O x) : OwP O (Id.run x) := h

theorem owP_pure {b : Bool} {x : Stepping} (h : Ow O x) : OwP O (pure (b, x) : Id (Bool × Stepping)) := h

theorem owP_mk {b : Bool} {x : Stepping} (h : Ow O x) : OwP O (b, x) := h

theorem owP_ite {a b : Id (Bool × Stepping)} {c : Prop} [Decidable c] (ha : OwP O a) (hb : OwP O b) :
    OwP O (if c then a else b) := by
  split
  · exact ha
  · exact hb

theorem ow_forIn {α : Type} {init : Stepping} {l : List α} {f : α → Stepping → Id (ForInStep Stepping)}
    (h0 : Ow O init) (hf : ∀ a ∈ l, ∀ y, Ow O y → OwStep O (f a y)) : Ow O (forIn l init f) := by
  induction l generalizing init with
  | nil => exact h0
  | cons a l ih =>
    rw [List.forIn_cons]
    have h1 := hf a List.mem_cons_self init h0
    generalize f a init = m at h1 ⊢
    cases m with
    | yield y => exact ih h1 fun b hb => hf b (List.mem_cons_of_mem _ hb)
    | done y => exact h1

theorem ow_forIn_fst {α β : Type} {init : Stepping × β} {l : List α}
    {f : α → Stepping × β → Id (ForInStep (Stepping × β))} (h0 : Ow O init.1)
    (hf : ∀ a ∈ l, ∀ y : Stepping × β, Ow O y.1 → OwStepM O (f a y)) : Ow O (Id.run (forIn l init f)).1 := by
  induction l generalizing init with
  | nil => exact h0
  | cons a l ih =>
    rw [List.forIn_cons]
    have h1 := hf a List.mem_cons_self init h0
    generalize f a init = m at h1 ⊢
    cases m with
    | yield y => exact ih h1 fun b hb => hf b (List.mem_cons_of_mem _ hb)
    | done y => exact h1

theorem ow_bind_fst {β : Type} {m : Id (Stepping × β)} {k : Stepping × β → Id Stepping} (hm : Ow O (Id.run m).1)
    (hk : ∀ y : Stepping × β, Ow O y.1 → Ow O (k y)) : Ow O (m >>= k : Id Stepping) := hk _ hm

theorem owStepM_yield {β : Type} {a : Stepping} {b : β} (h : Ow O a) :
    OwStepM O (pure (ForInStep.yield ⟨a, b⟩) : Id _) := h

theorem owStepM_done {β : Type} {a : Stepping} {b : β} (h : Ow O a) :
    OwStepM O (pure (ForInStep.done ⟨a, b⟩) : Id _) := h

theorem owStepM_yield_var {β : Type} {y : Stepping × β} (h : Ow O y.1) :
    OwStepM O (pure (ForInStep.yield y) : Id _) := h

theorem owStepM_done_var {β : Type} {y : Stepping × β} (h : Ow O y.1) :
    OwStepM O (pure (ForInStep.done y) : Id _) := h

theorem owStep_bind {m : Id Stepping} {k : Stepping → Id (ForInStep Stepping)} (hm : Ow O m)
    (hk : ∀ y, Ow O y → OwStep O (k y)) : OwStep O (m >>= k : Id (ForInStep Stepping)) := hk _ hm

theorem owStep_yield {y : Stepping} (h : Ow O y) : OwStep O (pure (ForInStep.yield y) : Id _) := h

theorem owStep_done {y : Stepping} (h : Ow O y) : OwStep O (pure (ForInStep.done y) : Id _) := h

theorem owStep_ite {a b : Id (ForInStep Stepping)} {c : Prop} [Decidable c] (ha : OwStep O a) (hb : OwStep O b) :
    OwStep O (if c then a else b) := by
  split
  · exact ha
  · exact hb

theorem optOw_forIn {α β : Type} {init : Option (Bool × Stepping) × β} {l : List α}
    {f : α → Option (Bool × Stepping) × β → Id (ForInStep (Option (Bool × Stepping) × β))}
    (h0 : OptOw O init.1) (hf : ∀ a ∈ l, ∀ y : Option (Bool × Stepping) × β, OptOw O y.1 → OptOwStep O (f a y)) :
    OptOw O (Id.run (forIn l init f)).1 := by
  induction l generalizing init with
  | nil => exact h0
  | cons a l ih =>
    rw [List.forIn_cons]
    have h1 := hf a List.mem_cons_self init h0
    generalize f a init = m at h1 ⊢
    cases m with
    | yield y => exact ih h1 fun b hb => hf b (List.mem_cons_of_mem _ hb)
    | done y => exact h1

theorem owP_bind_early {β : Type} {m : Id (Option (Bool × Stepping) × β)}
    {k : Option (Bool × Stepping) × β → Id (Bool × Stepping)}
    (hm : OptOw O (Id.run m).1) (hk : ∀ y : Option (Bool × Stepping) × β, OptOw O y.1 → OwP O (k y)) :
    OwP O (m >>= k : Id (Bool × Stepping)) := hk _ hm

theorem optOwStep_done {β : Type} {b : Bool} {x : Stepping} {c : β} (h : Ow O x) :
    OptOwStep O (pure (ForInStep.done (some (b, x), c)) : Id _) := by
  intro r hr
  cases hr
  exact h

theorem optOwStep_yield_none {β : Type} {c : β} : OptOwStep O (pure (ForInStep.yield (none, c)) : Id _) := by
  intro r hr
  cases hr

theorem optOwStep_yield_same {β : Type} {o : Option (Bool × Stepping)} {c : β} (h : OptOw O o) :
    OptOwStep O (pure (ForInStep.yield (o, c)) : Id _) := h

theorem optOw_some {o : Option (Bool × Stepping)} {r : Bool × Stepping} (h : OptOw O o) (hr : o = some r) :
    OwP O (pure r : Id (Bool × Stepping)) := h r hr

theorem optOw_none : OptOw O none := by
  intro r hr
  cases hr

theorem ow_emit' {st : Stepping} {f : Effect} (h : Ow O st) : Ow O (emit st f).2 := ow_emit h

open Lean Elab Tactic Meta in
/-- One step of `Ow`, `OwP` or `OwStep` by the head of the term the goal names (`rf_step`'s walk,
`StartRunFrame.lean`). -/
elab "ow_step" : tactic => do
  let tgt ← withTransparency .none <| whnf (← instantiateMVars (← getMainTarget))
  if tgt.isForall then
    evalTactic (← `(tactic| intros))
    return
  unless tgt.isApp do
    throwError "ow_step: expected an applied workflow frame predicate"
  let pred := tgt.getAppFn.constName?
  let x := tgt.appArg!.consumeMData
  if x.isFVar then
    evalTactic (← `(tactic| assumption))
    return
  if x.isLet then
    evalTactic (← `(tactic| dsimp only))
    return
  if pred == some ``_root_.ProgressLine.Workflow.OptOw then
    evalTactic (← `(tactic| first | exact optOw_none | apply optOw_forIn))
    return
  if pred == some ``_root_.ProgressLine.Workflow.OwStepM then
    let y := x.appArg!
    match y.getAppFn.constName? with
    | some ``ForInStep.done =>
      evalTactic (← `(tactic| first | apply owStepM_done_var; assumption | apply owStepM_done))
    | some ``ForInStep.yield =>
      evalTactic (← `(tactic| first | apply owStepM_yield_var; assumption | apply owStepM_yield))
    | _ => evalTactic (← `(tactic| split))
    return
  if pred == some ``_root_.ProgressLine.Workflow.OptOwStep then
    let y := x.appArg!
    match y.getAppFn.constName? with
    | some ``ForInStep.done => evalTactic (← `(tactic| apply optOwStep_done))
    | some ``ForInStep.yield =>
      evalTactic (← `(tactic| first | exact optOwStep_yield_none | apply optOwStep_yield_same))
    | _ => evalTactic (← `(tactic| split))
    return
  let n := match x with
    | .proj ``Prod 1 _ => some ``Prod.snd
    | _ => x.getAppFn.constName?
  let env ← getEnv
  let t ← (match n with
    | some ``ite =>
      if pred == some ``_root_.ProgressLine.Workflow.Ow then `(tactic| first | apply ow_ite | split)
      else if pred == some ``_root_.ProgressLine.Workflow.OwP then `(tactic| first | apply owP_ite | split)
      else if pred == some ``_root_.ProgressLine.Workflow.OwStep then `(tactic| first | apply owStep_ite | split)
      else `(tactic| split)
    | some ``dite => `(tactic| split)
    | some c =>
      if isMatcherCore env c then `(tactic| split)
      else if c == ``Bind.bind then
        if pred == some ``_root_.ProgressLine.Workflow.OwP then `(tactic| first | apply owP_bind | apply owP_bind_early)
        else if pred == some ``_root_.ProgressLine.Workflow.OwStep then `(tactic| apply owStep_bind)
        else `(tactic| first | apply ow_bind | apply ow_bind_fst)
      else if c == ``ForIn.forIn then `(tactic| apply ow_forIn)
      else if c == ``Prod.fst then
        if x.appArg!.isFVar then `(tactic| assumption)
        else if x.appArg!.isAppOf ``Prod.mk then `(tactic| dsimp only)
        else `(tactic| apply ow_forIn_fst)
      else if c == ``Id.run then
        if pred == some ``_root_.ProgressLine.Workflow.OwP then `(tactic| apply owP_run) else `(tactic| apply ow_run)
      else if c == ``Pure.pure then
        if pred == some ``_root_.ProgressLine.Workflow.OwStep then
          match x.appArg!.getAppFn.constName? with
          | some ``ForInStep.yield => `(tactic| apply owStep_yield)
          | _ => `(tactic| apply owStep_done)
        else if pred == some ``_root_.ProgressLine.Workflow.OwP then
          if x.appArg!.isFVar then `(tactic| (apply optOw_some <;> assumption)) else `(tactic| apply owP_pure)
        else `(tactic| apply ow_pure)
      else if c == ``Prod.mk then `(tactic| apply owP_mk)
      else if c == ``Prod.snd then do
        let inner := match x with
          | .proj _ _ e => e
          | _ => x.appArg!
        match inner.getAppFn.constName? with
        | some ``Workflow.emit => `(tactic| apply ow_emit')
        | some c' =>
          let lemma := Name.str `ProgressLine.Workflow.Ow c'.componentsRev.head!.toString
          unless env.contains lemma do throwError "ow_step: no lemma {lemma}"
          let id := mkIdent lemma
          `(tactic| apply $id)
        | none => throwError "ow_step: no step for {x}"
      else if c == ``Workflow.Stepping.mk then `(tactic| apply ow_update)
      else do
        let lemma := Name.str `ProgressLine.Workflow.Ow c.componentsRev.head!.toString
        unless env.contains lemma do throwError "ow_step: no lemma {lemma}"
        let id := mkIdent lemma
        `(tactic| apply $id)
    | none => throwError "ow_step: no step for {x}" : TacticM (TSyntax `tactic))
  evalTactic t

/-! ## Every function of the step keeps the frame -/

theorem Ow.tellEnded {st : Stepping} {n : Notice} (h : Ow O st) : Ow O (tellEnded st n) := by
  unfold Workflow.tellEnded
  split
  · exact ow_emit h
  · exact h

theorem Ow.owe {st : Stepping} {k : EffectKind} {o : Owe} (h : Ow O st) : Ow O (owe st k o) := by
  ok_unfold [Workflow.owe]
  repeat' ow_step

theorem Ow.mootOwed {st : Stepping} {m : Owed → Bool} {by_ : Core.Withdrawal} (h : Ow O st) :
    Ow O (mootOwed st m by_) := by
  ok_unfold [Workflow.mootOwed]
  repeat' ow_step

theorem Ow.closeOwed {st : Stepping} {m : Owed → Bool} {outcome : String} (h : Ow O st) :
    Ow O (closeOwed st m outcome) := by
  ok_unfold [Workflow.closeOwed]
  repeat' ow_step

theorem Ow.forgetRunningAgent {st : Stepping} {task : String} (h : Ow O st) : Ow O (forgetRunningAgent st task) := by
  rw [forgetRunningAgent_spec]
  exact h

theorem Ow.rememberRunningAgent {st : Stepping} {t : Task} {step : LineStep} {claim : String} (h : Ow O st) :
    Ow O (rememberRunningAgent st t step claim) := by
  rw [rememberRunningAgent_spec]
  exact h

theorem Ow.rememberHeldRetroAgent {st : Stepping} {task : String} (h : Ow O st) :
    Ow O (rememberHeldRetroAgent st task) := by
  obtain ⟨ra, hr⟩ := rememberHeldRetroAgent_eq st task
  rw [hr]
  exact h

theorem Ow.setAgentWaitFailure {st : Stepping} {episode : Core.EffectID} {failed : FailedInput} (h : Ow O st) :
    Ow O (setAgentWaitFailure st episode failed) := by
  obtain ⟨ws, hr⟩ := setAgentWaitFailure_eq st episode failed
  rw [hr]
  exact h

theorem Ow.removeAgentWait {st : Stepping} {i : Nat} (h : Ow O st) : Ow O (removeAgentWait st i) := h

theorem Ow.mootAgentWait {st : Stepping} {i : Nat} {by_ : Core.Withdrawal} (h : Ow O st) :
    Ow O (mootAgentWait st i by_) := by
  unfold Workflow.mootAgentWait Workflow.removeAgentWait emit
  exact h

theorem Ow.mootAgentTask {st : Stepping} {task : String} {by_ : Core.Withdrawal} (h : Ow O st) :
    Ow O (mootAgentTask st task by_) := by
  ok_unfold [Workflow.mootAgentTask]
  repeat' ow_step

theorem Ow.waitAgent {st : Stepping} {t : Task} {step : LineStep} {start : Owe} {since : Core.Time} (h : Ow O st) :
    Ow O (waitAgent st t step start since) := by
  ok_unfold [Workflow.waitAgent]
  repeat' ow_step

theorem Ow.spend {st : Stepping} {r : Report} (h : Ow O st) : Ow O (spend st r) := h

theorem Ow.tellPullRequestAtAnotherHead {st : Stepping} {t : Task} {c : String} {pr : PullRequest} (h : Ow O st) :
    Ow O (tellPullRequestAtAnotherHead st t c pr) := by
  ok_unfold [Workflow.tellPullRequestAtAnotherHead]
  repeat' ow_step

theorem Ow.tellInputHead {st : Stepping} {input source verdict head : String} (h : Ow O st) :
    Ow O (tellInputHead st input source verdict head) := by
  ok_unfold [Workflow.tellInputHead]
  repeat' ow_step

theorem Ow.queueAttestationRead {st : Stepping} {s' : State} {t : Task} (h : Ow O st) :
    Ow O (queueAttestationRead st s' t) := by
  ok_unfold [Workflow.queueAttestationRead]
  repeat' ow_step

theorem Ow.keepAttestations {st : Stepping} {ti : Nat} {r : Report} {kept : List Attestation} (h : Ow O st) :
    Ow O (keepAttestations st ti r kept) := by
  ok_unfold [Workflow.keepAttestations]
  repeat' ow_step

theorem Ow.tellLateReview {st : Stepping} {ti : Nat} {entry : Int64} {c : Handoff} {row : Row} (h : Ow O st) :
    Ow O (tellLateReview st ti entry c row) := by
  ok_unfold [Workflow.tellLateReview]
  repeat' ow_step

theorem Ow.waitAttestation {st : Stepping} {ti : Nat} (h : Ow O st) : Ow O (waitAttestation st ti) := by
  ok_unfold [Workflow.waitAttestation]
  repeat' ow_step

theorem Ow.mergerCompleted {st : Stepping} {r : Report} {entry : Run} (h : Ow O st) :
    Ow O (mergerCompleted st r entry) := by
  ok_unfold [Workflow.mergerCompleted]
  repeat' ow_step

theorem Ow.holdRetro {st : Stepping} {ti : Nat} {t : Task} {hold : RetroHold} {n : Notice} (h : Ow O st) :
    Ow O (holdRetro st ti t hold n) := by
  ok_unfold [Workflow.holdRetro]
  repeat' ow_step

theorem Ow.awaitChildren {st : Stepping} {ti : Nat} {t : Task} {mb : Bool} {c : Handoff} {n : Notice}
    (h : Ow O st) : Ow O (awaitChildren st ti t mb c n) := by
  ok_unfold [Workflow.awaitChildren]
  repeat' ow_step

theorem Ow.holdsStart {st : Stepping} {t : Task} {mb : Bool} {c : Handoff} {n : Notice} (h : Ow O st) :
    Ow O (holdsStart st t mb c n).2 := by
  show OwP O _
  ok_unfold [Workflow.holdsStart]
  repeat' ow_step

theorem Ow.tellStuckMergeState {st : Stepping} {t : Task} {row : Row} {r : Round} (h : Ow O st) :
    Ow O (tellStuckMergeState st t row r) := by
  ok_unfold [Workflow.tellStuckMergeState]
  repeat' ow_step

theorem Ow.tellReviewerOnce {st : Stepping} {t : Task} {row : Row} {other : Nat} {kind : String}
    {words : String → String → String} (h : Ow O st) : Ow O (tellReviewerOnce st t row other kind words) := by
  ok_unfold [Workflow.tellReviewerOnce]
  repeat' ow_step

theorem Ow.openRound {st : Stepping} {ti : Nat} {w : StepRecord} (h : Ow O st) : Ow O (openRound st ti w) := by
  ok_unfold [Workflow.openRound]
  repeat' ow_step

theorem Ow.stuckRound {st : Stepping} {t : Task} {row : Row} {before r : Round} (h : Ow O st) :
    Ow O (stuckRound st t row before r) := by
  ok_unfold [Workflow.stuckRound]
  repeat' ow_step

theorem Ow.tellRejection {st : Stepping} {t : Task} {row : Row} {other : Nat} (h : Ow O st) :
    Ow O (tellRejection st t row other) := by
  unfold Workflow.tellRejection
  split
  · exact Ow.tellReviewerOnce h
  · exact h

theorem Ow.approveAttestation {st : Stepping} {t : Task} {row : Row} (h : Ow O st) :
    Ow O (approveAttestation st t row).2 := by
  show OwP O _
  ok_unfold [Workflow.approveAttestation]
  repeat' ow_step

theorem Ow.rejectedAttestation {st : Stepping} {t : Task} {row : Row} (h : Ow O st) :
    Ow O (rejectedAttestation st t row).2 := by
  show OwP O _
  ok_unfold [Workflow.rejectedAttestation]
  repeat' ow_step

theorem Ow.finishPass {st : Stepping} (h : Ow O st) : Ow O (finishPass st) := by
  ok_unfold [Workflow.finishPass]
  repeat' ow_step

theorem Ow.finishRounds {st : Stepping} : ∀ {n : Nat}, Ow O st → Ow O (finishRounds n st)
  | 0, h => h
  | n + 1, h => by
    unfold Workflow.finishRounds
    dsimp only
    split
    · exact Ow.finishPass h
    · exact Ow.finishRounds (Ow.finishPass h)

theorem Ow.finishAttested {st : Stepping} (h : Ow O st) : Ow O (finishAttested st) := Ow.finishRounds h

theorem Ow.mergeAttested {st : Stepping} {ti : Nat} (h : Ow O st) : Ow O (mergeAttested st ti).2 := by
  show OwP O _
  ok_unfold [Workflow.mergeAttested]
  repeat' ow_step

theorem Ow.passAttested {st : Stepping} {ti : Nat} (h : Ow O st) : Ow O (passAttested st ti).2 := by
  show OwP O _
  ok_unfold [Workflow.passAttested]
  repeat' ow_step

theorem Ow.rejoinAttester {st : Stepping} {ti : Nat} (h : Ow O st) : Ow O (rejoinAttester st ti) := by
  ok_unfold [Workflow.rejoinAttester]
  repeat' ow_step
  all_goals
    rw [_root_.ProgressLine.Workflow.clearRejoinedRound_frame]
    repeat' ow_step

theorem Ow.takeMerge {st : Stepping} {t : Task} {line : LineStep} {claim : String} {n : Notice}
    (h : Ow O st) : Ow O (takeMerge st t line claim n) := by
  ok_unfold [Workflow.takeMerge]
  repeat' ow_step

theorem Ow.enterReady {st : Stepping} {t : Task} {step : LineStep} {claim reason : String} {mb fromAgent : Bool}
    {c : Handoff} {n : Notice} {failed : FailedInput} (h : Ow O st) :
    Ow O (enterReady st t step claim mb c reason n fromAgent failed) := by
  ok_unfold [Workflow.enterReady]
  repeat' ow_step

theorem Ow.enter {st : Stepping} {t : Task} {mb : Bool} {c : Handoff} {reason : String} {n : Notice}
    (h : Ow O st) : Ow O (enter st t mb c reason n) := by
  ok_unfold [Workflow.enter]
  repeat' ow_step

theorem Ow.moveOn {st : Stepping} {ti : Nat} {c : Handoff} {n : Notice} {w : StepRecord} (h : Ow O st) :
    Ow O (moveOn st ti c n w) := by
  ok_unfold [Workflow.moveOn]
  repeat' ow_step

theorem Ow.reenterReview {st : Stepping} {ti : Nat} (h : Ow O st) : Ow O (reenterReview st ti) := by
  ok_unfold [Workflow.reenterReview]
  repeat' ow_step

theorem Ow.returnInput {st : Stepping} {id : String} {place : Int64} {why : FailedInput} {c : Handoff}
    (h : Ow O st) : Ow O (returnInput st id place why c) := by
  ok_unfold [Workflow.returnInput]
  repeat' ow_step

theorem Ow.returnInputs {st : Stepping} {ids : List String} {base : FailedInput} {c : Handoff}
    (h : Ow O st) : Ow O (returnInputs st ids base c) := by
  ok_unfold [Workflow.returnInputs]
  repeat' ow_step

theorem Ow.returnAttested {st : Stepping} {ti : Nat} {c : Handoff} (h : Ow O st) :
    Ow O (returnAttested st ti c).2 := by
  show OwP O _
  ok_unfold [Workflow.returnAttested]
  repeat' ow_step

theorem Ow.returnWork {st : Stepping} {ti : Nat} {rt : Int64} {c : Handoff} {reason : String}
    {n : Notice} {w : StepRecord} (h : Ow O st) : Ow O (returnWork st ti rt c reason n w) := by
  ok_unfold [Workflow.returnWork]
  repeat' ow_step

theorem Ow.settleRound {st : Stepping} {ti : Nat} {row : Row} {before : Round} {at' : Core.Time} {c : Handoff}
    {n : Notice} {w : StepRecord} (h : Ow O st) : Ow O (settleRound st ti row before at' c n w) := by
  ok_unfold [Workflow.settleRound]
  repeat' ow_step

theorem Ow.settlePass {st : Stepping} (h : Ow O st) : Ow O (settlePass st) := by
  ok_unfold [Workflow.settlePass]
  repeat' ow_step

/-- The settle of the attestations keeps the frame, as each pass. -/
theorem Ow.settleAttestations {st : Stepping} (h : Ow O st) : Ow O (settleAttestations st) :=
  SettleRepeat.settle_inv2 (Ow O) (fun _ _ hx => Ow.rejoinAttester hx) (fun _ hx => Ow.settlePass hx) st h

/-- The run end writes the open runs alone. -/
theorem Ow.endOverRuns {st : Stepping} {p : Option StartPlace} (h : Ow O st) : Ow O (endOverRuns st p) := by
  have hB := SettleRules.runsEnded_endOverRuns st p
  unfold SettleRules.RunsEnded at hB
  rw [hB]
  exact h

/-- Rule 2's run end writes the open runs alone. -/
theorem Ow.endMergeRun {st : Stepping} {r : OpenRun} (h : Ow O st) : Ow O (endMergeRun st r) := by
  unfold Workflow.endMergeRun
  have h1 : Ow O (if r.entry > 0 then
      Workflow.mootOwed st (fun o => o.task == r.task && o.role == r.role && o.entry == r.entry) Core.RunEnd else st) :=
    ow_ite (Ow.mootOwed h) h
  have h2 := ow_emit (f := { (default : Effect) with
    kind := EffectEndStep
    step := { (default : StepRecord) with
      task := r.task, place := r.place, role := r.role, claim := r.claim, entry := r.entry,
      result := ResultStopped, generation := r.generation } }) h1
  exact h2

theorem Ow.atMergePull {st : Stepping} {t : Task} {pr : PullRequest} (h : Ow O st) :
    Ow O (atMergePull st t pr) := by
  unfold Workflow.atMergePull
  split
  · split
    · exact Ow.endMergeRun h
    · split
      · exact ow_emit h
      · exact h
  · split
    · exact Ow.enter h
    · exact h

theorem Ow.releaseHeldRetro {st : Stepping} (h : Ow O st) : Ow O (releaseHeldRetro st) := by
  ok_unfold [Workflow.releaseHeldRetro, Std.Legacy.Range.forIn_eq_forIn_range']
  repeat' ow_step

theorem Ow.joinCarried {st : Stepping} (h : Ow O st) : Ow O (joinCarried st) := by
  ok_unfold [Workflow.joinCarried, Std.Legacy.Range.forIn_eq_forIn_range']
  repeat' ow_step

/-- The settle's last pass returns tasks through `returnInput` and rejoins them through `rejoinAttester`. -/
theorem Ow.returnLacking {st : Stepping} (h : Ow O st) : Ow O (returnLacking st) := by
  rw [returnLacking_eq]
  split
  · exact h
  · refine ow_run (ow_forIn h fun t _ y hy => owStep_yield ?_)
    unfold lackingStep
    split
    · rw [← returnInput_moved]
      exact Ow.returnInput hy
    · split
      · exact Ow.rejoinAttester hy
      · exact hy

/-! ## Every event -/

/-- The output of a step keeps `s`'s `outOfWorkflow`. -/
def OwKept (s : State) (out : State × List Effect) : Prop := out.1.outOfWorkflow = s.outOfWorkflow

theorem owKept_of {s : State} {st : Stepping} (h : Ow s.outOfWorkflow st) : OwKept s (st.s, st.effects) := h

theorem owKept_refuse {s : State} {st : Stepping} {status : Int64} {code w : String}
    (h : Ow s.outOfWorkflow st) : OwKept s (refuse st status code w) := by
  unfold refuse emit
  exact h

theorem owKept_same (s : State) : OwKept s (s, []) := rfl

theorem Reach.ow {s : State} {t : Core.Time} {r : Report} {st : Stepping} (h : Reach s t r st) :
    Ow s.outOfWorkflow st := by
  induction h with
  | base row h =>
    subst h
    unfold takenWith
    exact Ow.closeOwed rfl
  | keep _ _ _ ih => exact Ow.keepAttestations ih
  | merger _ _ ih => exact Ow.mergerCompleted ih
  | plain f _ _ ih => exact ow_emit ih
  | rows _ _ ih => exact ih
  | moveOn _ _ _ _ _ ih => exact Ow.moveOn ih
  | returnWork _ _ _ _ _ _ _ ih => exact Ow.returnWork ih
  | settleRound _ _ _ _ _ _ _ _ ih => exact Ow.settleRound ih
  | lateReview _ _ _ _ _ ih => exact Ow.tellLateReview ih
  | pullRequest _ _ _ _ ih => exact Ow.tellPullRequestAtAnotherHead ih
  | ite _ _ iha ihb => exact ow_ite iha ihb

/-- Every path of a report keeps the issue's `outOfWorkflow`. -/
theorem report_owKept (s : State) (t : Core.Time) (r : Report) : OwKept s (report s t r) := by
  have h0 : Ow s.outOfWorkflow { s, effects := [], «at» := t } := ow_init s t
  rcases report_cases s r with h | h | h | h | h | h | h | h | h | h | ⟨hJ, hRL⟩ | h
  · rw [report_invalidReturnTo h]; exact owKept_refuse h0
  · rw [report_appliedSame h]; exact owKept_same s
  · rw [report_changedRetry h]; exact owKept_refuse h0
  · rw [report_writeFailed h]; exact owKept_refuse h0
  · rw [report_noRun h]
    unfold servesNoRun
    simp only [Id.run_pure, Id.run_bind]
    split
    · exact owKept_same s
    · split
      · exact owKept_refuse h0
      · exact owKept_refuse h0
  · obtain ⟨w, hw⟩ := report_stale (t := t) h
    rw [hw]; exact owKept_refuse (Ow.spend h0)
  · obtain ⟨code, w, hw⟩ := report_noTask (t := t) h
    rw [hw]; exact owKept_refuse (Ow.spend h0)
  · obtain ⟨w, hw⟩ := report_author (t := t) h
    rw [hw]; exact owKept_refuse h0
  · obtain ⟨code, w, hw⟩ := report_ahead (t := t) h
    rw [hw]; exact owKept_refuse h0
  · obtain ⟨w, hw⟩ := report_behind (t := t) h
    rw [hw]
    exact owKept_refuse (ow_ite (ow_ite (ow_emit h0) (Ow.owe h0)) h0)
  · rcases report_later hJ hRL with ⟨code, w, hw⟩ | ⟨status, code, w, hw⟩
    · rw [hw]; exact owKept_refuse (Ow.spend h0)
    · rw [hw]; exact owKept_refuse h0
  · obtain ⟨st, hR, hout⟩ := report_taken (t := t) h
    rw [hout]
    exact owKept_of (Ow.settleAttestations hR.ow)

theorem pullRequestEvent_owKept (s : State) (t : Core.Time) (p : PullRequestEvent) :
    OwKept s (pullRequestEvent s t p) := by
  have h0 : Ow s.outOfWorkflow { s, effects := [], «at» := t } := ow_init s t
  unfold pullRequestEvent
  simp only [id_pure, id_run]
  repeat' split
  all_goals first
    | exact owKept_same s
    | rfl
    | exact owKept_of (Ow.moveOn h0)
    | exact owKept_of (Ow.tellPullRequestAtAnotherHead h0)
    | exact owKept_of (Ow.atMergePull h0)
    | exact owKept_of h0

/-- An output whose state is a stepping's keeps what that stepping keeps. -/
theorem owKept_fst {s : State} {out : State × List Effect} {st : Stepping} (hout : out.1 = st.s)
    (h : Ow s.outOfWorkflow st) : OwKept s out := by
  unfold OwKept
  rw [hout]
  exact h

/-- One pass of a loop over the held starts: what it hands on keeps the frame. -/
macro "ow_pass" : tactic => `(tactic| (
  intro _ _ b hb
  repeat' split
  all_goals dsimp only [Id.run, ForInStep.value]
  all_goals repeat' ow_step))

theorem agentAvailable_owKept (s : State) (t : Core.Time) (generation : Int64) (point : Option WorkPoint) :
    OwKept s (agentAvailable s t generation point) := by
  have h0 : Ow s.outOfWorkflow { s, effects := [], «at» := t } := ow_init s t
  unfold agentAvailable
  split
  · exact owKept_same s
  · simp only [id_bind, id_pure, id_run]
    split
    · split
      · refine owKept_fst rfl (forIn_inv (fun b : Stepping × Nat => Ow s.outOfWorkflow b.1) h0 ?_)
        ow_pass
      · refine owKept_fst rfl (forIn_inv (fun b : Stepping × Nat => Ow s.outOfWorkflow b.1)
          (forIn_inv (fun b : Stepping × Nat => Ow s.outOfWorkflow b.1) h0 ?_) ?_)
        · ow_pass
        · ow_pass
    · split
      · exact owKept_fst rfl h0
      · refine owKept_fst rfl (forIn_inv (fun b : Stepping × Nat => Ow s.outOfWorkflow b.1) h0 ?_)
        ow_pass

theorem awaitAgent_owKept (s : State) (t : Core.Time) (start : Owe) : OwKept s (awaitAgent s t start) := by
  have h0 : Ow s.outOfWorkflow { s, effects := [], «at» := t } := ow_init s t
  have hE : ∀ ti, Ow s.outOfWorkflow { s := AwaitAgentRepeat.endWait s ti, effects := [], «at» := t } :=
    fun _ => rfl
  rcases AwaitAgentRepeat.awaitAgent_cases s t start with h | ⟨ti, -, -, -, -, h⟩ | ⟨ti, stp, -, -, -, h⟩ |
      ⟨ti, stp, since, -, -, h⟩ <;> rw [h]
  · exact owKept_same s
  · rfl
  · exact owKept_of (Ow.enterReady (hE ti))
  · exact owKept_of (Ow.waitAgent (Ow.forgetRunningAgent (Ow.mootOwed h0)))

theorem settle_owKept (s : State) (t : Core.Time) : OwKept s (settle s t) :=
  owKept_of (Ow.returnLacking (Ow.joinCarried (Ow.releaseHeldRetro (Ow.endOverRuns
    (Ow.settleAttestations (ow_init s t))))))

theorem settleStart_owKept (s : State) (t : Core.Time) (p : StartPlace) : OwKept s (settleStart s t p) :=
  owKept_of (Ow.endOverRuns (ow_init s t))

/-- **The core never takes the issue into or out of the workflow**: every event keeps `outOfWorkflow`. -/
theorem step_outOfWorkflow (s : State) (e : Event) : (step s e).1.outOfWorkflow = s.outOfWorkflow := by
  unfold step
  by_cases h1 : (e.kind == EventReport) = true
  · rw [if_pos h1]; exact report_owKept s e.«at» e.report
  rw [if_neg h1]
  by_cases h2 : (e.kind == EventDelivered) = true
  · rw [if_pos h2]; exact owKept_of (Ow.closeOwed (ow_init s 0))
  rw [if_neg h2]
  by_cases h3 : (e.kind == EventPullRequest) = true
  · rw [if_pos h3]; exact pullRequestEvent_owKept s e.«at» e.pullRequest
  rw [if_neg h3]
  by_cases h4 : (e.kind == EventAgentAvailable) = true
  · rw [if_pos h4]; exact agentAvailable_owKept s e.«at» e.agentGeneration none
  rw [if_neg h4]
  by_cases h5 : (e.kind == EventAwaitAgent) = true
  · rw [if_pos h5]; exact awaitAgent_owKept s e.«at» e.agentStart
  rw [if_neg h5]
  by_cases h6 : (e.kind == EventSettle) = true
  · rw [if_pos h6]; exact settle_owKept s e.«at»
  rw [if_neg h6]
  by_cases h7 : (e.kind == EventSettleStart) = true
  · rw [if_pos h7]; exact settleStart_owKept s e.«at» e.starting
  rw [if_neg h7]
  by_cases h8 : (e.kind == EventWorkPoint && e.point.kind == "start") = true
  · rw [if_pos h8]; exact agentAvailable_owKept s e.«at» s.generation (some e.point)
  rw [if_neg h8]

/-! ## The engine's review functions (`ReviewHandler.lean`) and its writes (`Fact.lean`) -/

theorem Ow.engineTell {st : Stepping} {e : Effect} (h : Ow O st) : Ow O (engineTell st e) := h

theorem Ow.keepCore {b x : Stepping} (h : Ow O x) : Ow O (keepCore b x) := h

theorem Ow.arrived {st : Stepping} (h : Ow O st) : Ow O (arrived st) := h

theorem Ow.seeReview {st : Stepping} {v : ReviewFact} (h : Ow O st) : Ow O (seeReview st v) := by
  unfold _root_.ProgressLine.Workflow.seeReview
  split
  · exact h
  · exact h

theorem Ow.engineWait {st : Stepping} {ti : Nat} (h : Ow O st) : Ow O (engineWait st ti) := by
  unfold _root_.ProgressLine.Workflow.engineWait
  dsimp only
  split
  · exact h
  · exact h

theorem Ow.engineEnter {st : Stepping} {ti : Nat} (h : Ow O st) : Ow O (engineEnter st ti) := by
  ok_unfold [_root_.ProgressLine.Workflow.engineEnter]
  repeat' ow_step

theorem Ow.engineRejectionReturnsWork {st : Stepping} {t : Task} {row : Row} {failed : List String} {other : Nat}
    (h : Ow O st) : Ow O (engineRejectionReturnsWork st t row failed other).2 := by
  show OwP O _
  ok_unfold [_root_.ProgressLine.Workflow.engineRejectionReturnsWork]
  repeat' ow_step
  all_goals (unfold _root_.ProgressLine.Workflow.engineTell; repeat' ow_step)

theorem Ow.engineRejectedAttestation {st : Stepping} {t : Task} {row : Row} {other : Nat} (h : Ow O st) :
    Ow O (engineRejectedAttestation st t row other).2 := by
  show OwP O _
  ok_unfold [_root_.ProgressLine.Workflow.engineRejectedAttestation]
  repeat' ow_step
  all_goals first
    | exact Ow.engineRejectionReturnsWork ‹_›
    | skip

theorem Ow.engineTellStuckMergeState {st : Stepping} {t : Task} {row : Row} {r : Round} {said : String}
    (h : Ow O st) : Ow O (engineTellStuckMergeState st t row r said) := by
  ok_unfold [_root_.ProgressLine.Workflow.engineTellStuckMergeState]
  repeat' ow_step

theorem Ow.engineStuckRound {st : Stepping} {t : Task} {row : Row} {before r : Round} {answered : Bool}
    {said : String} (h : Ow O st) : Ow O (engineStuckRound st t row before r answered said) := by
  ok_unfold [_root_.ProgressLine.Workflow.engineStuckRound]
  repeat' ow_step

theorem Ow.engineFinishPass {st : Stepping} (h : Ow O st) : Ow O (engineFinishPass st) := by
  ok_unfold [_root_.ProgressLine.Workflow.engineFinishPass]
  repeat' ow_step

theorem Ow.engineFinishRounds : ∀ (n : Nat) {st : Stepping}, Ow O st → Ow O (engineFinishRounds n st)
  | 0, _, h => h
  | n + 1, st, h => by
    unfold _root_.ProgressLine.Workflow.engineFinishRounds
    dsimp only
    split
    · exact Ow.engineFinishPass h
    · exact Ow.engineFinishRounds n (Ow.engineFinishPass h)

theorem Ow.engineFinishAttested {st : Stepping} (h : Ow O st) : Ow O (engineFinishAttested st) :=
  Ow.engineFinishRounds _ h

theorem Ow.engineMergeAttested {st : Stepping} {ti : Nat} (h : Ow O st) : Ow O (engineMergeAttested st ti).2 := by
  show OwP O _
  ok_unfold [_root_.ProgressLine.Workflow.engineMergeAttested]
  repeat' ow_step
  all_goals first | exact Ow.engineFinishAttested ‹_› | skip

/-- Every result of an `Option` computation meets `I`. -/
def OwOpt {α : Type} (I : α → Prop) (o : Option α) : Prop := ∀ x, o = some x → I x

theorem owOpt_pure {α : Type} {I : α → Prop} {a : α} (h : I a) : OwOpt I (pure a) := by
  intro x hx
  cases hx
  exact h

theorem owOpt_some {α : Type} {I : α → Prop} {a : α} (h : I a) : OwOpt I (some a) := owOpt_pure h

theorem owOpt_failure {α : Type} {I : α → Prop} : OwOpt I (failure : Option α) := by
  intro x hx
  cases hx

theorem owOpt_bind {α β : Type} {I : β → Prop} {J : α → Prop} {m : Option α} {k : α → Option β}
    (hm : OwOpt J m) (hk : ∀ a, J a → OwOpt I (k a)) : OwOpt I (m >>= k) := by
  intro x hx
  cases hm' : m with
  | none => rw [hm'] at hx; cases hx
  | some a => rw [hm'] at hx; exact hk a (hm a hm') x hx

theorem owOpt_ite {α : Type} {I : α → Prop} {c : Prop} [Decidable c] {a b : Option α} (ha : OwOpt I a)
    (hb : OwOpt I b) : OwOpt I (if c then a else b) := by
  split
  · exact ha
  · exact hb

theorem owOpt_forIn {α β : Type} (l : List α) (init : β) (f : α → β → Option (ForInStep β)) (I : β → Prop)
    (h0 : I init) (hf : ∀ a ∈ l, ∀ b, I b → OwOpt (fun r => I r.value) (f a b)) : OwOpt I (forIn l init f) := by
  induction l generalizing init with
  | nil => exact owOpt_pure h0
  | cons a l ih =>
    rw [List.forIn_cons]
    refine owOpt_bind (hf a List.mem_cons_self init h0) fun r hr => ?_
    cases r with
    | done b => exact owOpt_pure hr
    | yield b => exact ih b hr fun a' ha' => hf a' (List.mem_cons_of_mem _ ha')

theorem owOpt_failure_bind {α β : Type} {I : β → Prop} {k : α → Option β} :
    OwOpt I ((failure : Option α) >>= k) :=
  owOpt_bind (J := fun _ => False) owOpt_failure fun _ hf => hf.elim

/-- The walk of an engine move that may err, for `Ow`: its branches, its errors, its binds of the engine's moves
(each named lemma gives the frame of the move's result), and the steppings it returns (`PassHead.opt_ph`). -/
syntax "opt_ow" ("[" term,* "]")? : tactic

macro_rules
  | `(tactic| opt_ow) => `(tactic| opt_ow [])
  | `(tactic| opt_ow [$ls,*]) => do
    let binds ← ls.getElems.mapM fun l => `(tacticSeq| refine owOpt_bind ($l ?_) fun _ _ => ?_)
    let directs ← ls.getElems.mapM fun l => `(tacticSeq| refine $l ?_)
    `(tactic| (
      repeat' (first
        | exact owOpt_failure
        | exact owOpt_failure_bind
        | with_reducible apply owOpt_ite
        | with_reducible apply owOpt_pure
        | first | fail "no bind" $[| $binds]*
        | first | fail "no move" $[| $directs]*
        | split)
      all_goals (try dsimp only [ForInStep.value])
      all_goals (repeat' (first | assumption | ow_step))))

theorem owOpt_gate {st : Stepping} {ti : Nat} (h : Ow O st) :
    OwOpt (fun p : Bool × Stepping => Ow O p.2) (some (engineMergeAttested st ti)) :=
  owOpt_some (Ow.engineMergeAttested h)

theorem Ow.engineMoveOn {st : Stepping} {ti : Nat} {row : Row} (h : Ow O st) :
    OwOpt (Ow O) (engineMoveOn st ti row) := by
  unfold _root_.ProgressLine.Workflow.engineMoveOn
  dsimp only
  opt_ow [owOpt_gate (O := O)]

theorem Ow.engineRejoinAttester {st : Stepping} {ti : Nat} (h : Ow O st) : Ow O (engineRejoinAttester st ti) := by
  unfold _root_.ProgressLine.Workflow.engineRejoinAttester
  dsimp only [Id.run, pure, bind]
  split
  · exact Ow.engineWait h
  · rw [_root_.ProgressLine.Workflow.clearRejoinedRound_frame]
    exact h

theorem Ow.engineReturnAttested {st : Stepping} {ti : Nat} {row : Row} (h : Ow O st) :
    OwOpt (Ow O) (engineReturnAttested st ti row) := by
  unfold _root_.ProgressLine.Workflow.engineReturnAttested
  dsimp only
  split
  · exact owOpt_failure_bind
  refine owOpt_bind (J := Ow O) (owOpt_forIn _ _ _ (Ow O) ?_ fun id _ b hb =>
    owOpt_pure (Ow.keepCore (Ow.tellInputHead hb))) fun y hy => ?_
  · split
    · exact h
    · exact Ow.engineWait h
  refine owOpt_bind (J := Ow O) (owOpt_forIn _ _ _ (Ow O) hy fun id _ b hb => ?_) fun z hz => ?_
  · opt_ow
  · split
    · exact owOpt_pure (Ow.engineRejoinAttester hz)
    · exact owOpt_pure hz

theorem Ow.engineReturnWork {st : Stepping} {ti : Nat} {row : Row} (h : Ow O st) :
    OwOpt (Ow O) (engineReturnWork st ti row) := by
  unfold _root_.ProgressLine.Workflow.engineReturnWork
  dsimp only
  opt_ow [Ow.engineReturnAttested (O := O)]

theorem Ow.engineSettleReview {st : Stepping} {ti : Nat} {row : Row} {before : Round} {said : String}
    {answered : Bool} (h : Ow O st) : OwOpt (Ow O) (engineSettleReview st ti row before said answered) := by
  unfold _root_.ProgressLine.Workflow.engineSettleReview
  dsimp only
  opt_ow [Ow.engineReturnWork (O := O), Ow.engineMoveOn (O := O)]

theorem ow_fst_ite {P : State → Prop} {c : Prop} [Decidable c] {a b : State × List Effect} (ha : P a.1)
    (hb : P b.1) : P (if c then a else b).1 := by
  split
  · exact ha
  · exact hb

theorem ow_settleMatch {P : State → Prop} {s : State} (hK : P s) {o : Option Stepping}
    (h : ∀ st, o = some st → P st.s) :
    P (match o with
      | some settled => (settled.s, settled.effects)
      | none => ((s, []) : State × List Effect)).1 := by
  cases o with
  | none => exact hK
  | some st => exact h st rfl

set_option maxHeartbeats 1000000 in
/-- **The engine's review handler keeps the issue's place in or out of the workflow** (`reviewHandler`,
`ReviewHandler.lean`): its writes are rows, linked pull requests, the move time and its settle of the round. -/
theorem reviewHandler_outOfWorkflow (s : State) («at» : Core.Time) (v : ReviewFact) :
    (reviewHandler s «at» v).1.outOfWorkflow = s.outOfWorkflow := by
  let P : State → Prop := fun x => x.outOfWorkflow = s.outOfWorkflow
  show P (reviewHandler s «at» v).1
  unfold _root_.ProgressLine.Workflow.reviewHandler
  generalize taskIndex s.tasks v.task = x
  obtain ⟨ti, found⟩ := x
  generalize hb : ({ s := s, effects := [], «at» := «at» } : Stepping) = b
  have hC : Ow s.outOfWorkflow b := by rw [← hb]; rfl
  have hC2 : Ow s.outOfWorkflow (seeReview b v) := Ow.seeReview hC
  dsimp only [Id.run, pure, bind]
  repeat' (first
    | with_reducible refine ow_fst_ite (P := P) ?_ ?_
    | refine ow_settleMatch (P := P) rfl fun st hst => Ow.engineSettleReview ?_ st hst)
  all_goals first
    | rfl
    | exact hC
    | exact hC2

/-- **The engine's settle of a review round keeps the issue's place in or out of the workflow** (`roundSettle`). -/
theorem roundSettle_outOfWorkflow (s : State) («at» : Core.Time) (task : String) (before : Round) (said : String)
    (answered : Bool) : (Progress.roundSettle s «at» task before said answered).1.outOfWorkflow = s.outOfWorkflow := by
  unfold Progress.roundSettle
  dsimp only
  split
  · rfl
  · split
    · rename_i hs
      exact Ow.engineSettleReview (ow_init s «at») _ hs
    · rfl

/-- The engine's move keeps the issue's place in or out of the workflow (`moveWrite`, `Fact.lean`). -/
theorem moveWrite_outOfWorkflow (s : State) (i : Nat) (t : Task) (merger : Bool) :
    (Progress.moveWrite s i t merger).outOfWorkflow = s.outOfWorkflow := by
  unfold Progress.moveWrite Progress.clearHandoff
  dsimp only
  repeat' split
  all_goals rfl

/-- info: 'ProgressLine.Workflow.step_outOfWorkflow' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms step_outOfWorkflow
/-- info: 'ProgressLine.Workflow.reviewHandler_outOfWorkflow' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms reviewHandler_outOfWorkflow
/-- info: 'ProgressLine.Workflow.roundSettle_outOfWorkflow' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms roundSettle_outOfWorkflow
/-- info: 'ProgressLine.Workflow.moveWrite_outOfWorkflow' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms moveWrite_outOfWorkflow

end Workflow

end ProgressLine
