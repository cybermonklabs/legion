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

theorem ow_init (s : State) (t : Core.Time) : Ow s.outOfWorkflow { s, effects := [], «at» := t } := by sorry

theorem ow_emit {st : Stepping} {f : Effect} (h : Ow O st) : Ow O (emit st f).2 := by sorry

theorem ow_ite {a b : Stepping} {c : Prop} [Decidable c] (ha : Ow O a) (hb : Ow O b) : Ow O (if c then a else b) := by sorry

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
      agentWaiters, runningAgentsKnown, runningAgents, openRuns, treeWaits, mergeCannotLand⟩, effects, at'⟩ := by sorry

theorem ow_bind {m : Id Stepping} {k : Stepping → Id Stepping} (hm : Ow O m) (hk : ∀ y, Ow O y → Ow O (k y)) :
    Ow O (m >>= k) := by sorry

theorem owP_bind {m : Id Stepping} {k : Stepping → Id (Bool × Stepping)} (hm : Ow O m)
    (hk : ∀ y, Ow O y → OwP O (k y)) : OwP O (m >>= k : Id (Bool × Stepping)) := by sorry

theorem ow_pure {x : Stepping} (h : Ow O x) : Ow O (pure x : Id Stepping) := by sorry

theorem ow_run {x : Id Stepping} (h : Ow O x) : Ow O (Id.run x) := by sorry

theorem owP_run {x : Id (Bool × Stepping)} (h : OwP O x) : OwP O (Id.run x) := by sorry

theorem owP_pure {b : Bool} {x : Stepping} (h : Ow O x) : OwP O (pure (b, x) : Id (Bool × Stepping)) := by sorry

theorem owP_mk {b : Bool} {x : Stepping} (h : Ow O x) : OwP O (b, x) := by sorry

theorem owP_ite {a b : Id (Bool × Stepping)} {c : Prop} [Decidable c] (ha : OwP O a) (hb : OwP O b) :
    OwP O (if c then a else b) := by sorry

theorem ow_forIn {α : Type} {init : Stepping} {l : List α} {f : α → Stepping → Id (ForInStep Stepping)}
    (h0 : Ow O init) (hf : ∀ a ∈ l, ∀ y, Ow O y → OwStep O (f a y)) : Ow O (forIn l init f) := by sorry

theorem ow_forIn_fst {α β : Type} {init : Stepping × β} {l : List α}
    {f : α → Stepping × β → Id (ForInStep (Stepping × β))} (h0 : Ow O init.1)
    (hf : ∀ a ∈ l, ∀ y : Stepping × β, Ow O y.1 → OwStepM O (f a y)) : Ow O (Id.run (forIn l init f)).1 := by sorry

theorem ow_bind_fst {β : Type} {m : Id (Stepping × β)} {k : Stepping × β → Id Stepping} (hm : Ow O (Id.run m).1)
    (hk : ∀ y : Stepping × β, Ow O y.1 → Ow O (k y)) : Ow O (m >>= k : Id Stepping) := by sorry

theorem owStepM_yield {β : Type} {a : Stepping} {b : β} (h : Ow O a) :
    OwStepM O (pure (ForInStep.yield ⟨a, b⟩) : Id _) := by sorry

theorem owStepM_done {β : Type} {a : Stepping} {b : β} (h : Ow O a) :
    OwStepM O (pure (ForInStep.done ⟨a, b⟩) : Id _) := by sorry

theorem owStepM_yield_var {β : Type} {y : Stepping × β} (h : Ow O y.1) :
    OwStepM O (pure (ForInStep.yield y) : Id _) := by sorry

theorem owStepM_done_var {β : Type} {y : Stepping × β} (h : Ow O y.1) :
    OwStepM O (pure (ForInStep.done y) : Id _) := by sorry

theorem owStep_bind {m : Id Stepping} {k : Stepping → Id (ForInStep Stepping)} (hm : Ow O m)
    (hk : ∀ y, Ow O y → OwStep O (k y)) : OwStep O (m >>= k : Id (ForInStep Stepping)) := by sorry

theorem owStep_yield {y : Stepping} (h : Ow O y) : OwStep O (pure (ForInStep.yield y) : Id _) := by sorry

theorem owStep_done {y : Stepping} (h : Ow O y) : OwStep O (pure (ForInStep.done y) : Id _) := by sorry

theorem owStep_ite {a b : Id (ForInStep Stepping)} {c : Prop} [Decidable c] (ha : OwStep O a) (hb : OwStep O b) :
    OwStep O (if c then a else b) := by sorry

theorem optOw_forIn {α β : Type} {init : Option (Bool × Stepping) × β} {l : List α}
    {f : α → Option (Bool × Stepping) × β → Id (ForInStep (Option (Bool × Stepping) × β))}
    (h0 : OptOw O init.1) (hf : ∀ a ∈ l, ∀ y : Option (Bool × Stepping) × β, OptOw O y.1 → OptOwStep O (f a y)) :
    OptOw O (Id.run (forIn l init f)).1 := by sorry

theorem owP_bind_early {β : Type} {m : Id (Option (Bool × Stepping) × β)}
    {k : Option (Bool × Stepping) × β → Id (Bool × Stepping)}
    (hm : OptOw O (Id.run m).1) (hk : ∀ y : Option (Bool × Stepping) × β, OptOw O y.1 → OwP O (k y)) :
    OwP O (m >>= k : Id (Bool × Stepping)) := by sorry

theorem optOwStep_done {β : Type} {b : Bool} {x : Stepping} {c : β} (h : Ow O x) :
    OptOwStep O (pure (ForInStep.done (some (b, x), c)) : Id _) := by sorry

theorem optOwStep_yield_none {β : Type} {c : β} : OptOwStep O (pure (ForInStep.yield (none, c)) : Id _) := by sorry

theorem optOwStep_yield_same {β : Type} {o : Option (Bool × Stepping)} {c : β} (h : OptOw O o) :
    OptOwStep O (pure (ForInStep.yield (o, c)) : Id _) := by sorry

theorem optOw_some {o : Option (Bool × Stepping)} {r : Bool × Stepping} (h : OptOw O o) (hr : o = some r) :
    OwP O (pure r : Id (Bool × Stepping)) := by sorry

theorem optOw_none : OptOw O none := by sorry

theorem ow_emit' {st : Stepping} {f : Effect} (h : Ow O st) : Ow O (emit st f).2 := by sorry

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
          let lemma := Name.str `_root_.ProgressLine.Workflow.Ow c'.componentsRev.head!.toString
          unless env.contains lemma do throwError "ow_step: no lemma {lemma}"
          let id := mkIdent lemma
          `(tactic| apply $id)
        | none => throwError "ow_step: no step for {x}"
      else if c == ``Workflow.Stepping.mk then `(tactic| apply ow_update)
      else do
        let lemma := Name.str `_root_.ProgressLine.Workflow.Ow c.componentsRev.head!.toString
        unless env.contains lemma do throwError "ow_step: no lemma {lemma}"
        let id := mkIdent lemma
        `(tactic| apply $id)
    | none => throwError "ow_step: no step for {x}" : TacticM (TSyntax `tactic))
  evalTactic t

/-! ## Every function of the step keeps the frame -/

theorem Ow.tellEnded {st : Stepping} {n : Notice} (h : Ow O st) : Ow O (tellEnded st n) := by sorry

theorem Ow.owe {st : Stepping} {k : EffectKind} {o : Owe} (h : Ow O st) : Ow O (owe st k o) := by sorry

theorem Ow.mootOwed {st : Stepping} {m : Owed → Bool} {by_ : Core.Withdrawal} (h : Ow O st) :
    Ow O (mootOwed st m by_) := by sorry

theorem Ow.closeOwed {st : Stepping} {m : Owed → Bool} {outcome : String} (h : Ow O st) :
    Ow O (closeOwed st m outcome) := by sorry

theorem Ow.forgetRunningAgent {st : Stepping} {task : String} (h : Ow O st) : Ow O (forgetRunningAgent st task) := by sorry

theorem Ow.rememberRunningAgent {st : Stepping} {t : Task} {step : LineStep} {claim : String} (h : Ow O st) :
    Ow O (rememberRunningAgent st t step claim) := by sorry

theorem Ow.rememberHeldRetroAgent {st : Stepping} {task : String} (h : Ow O st) :
    Ow O (rememberHeldRetroAgent st task) := by sorry

theorem Ow.setAgentWaitFailure {st : Stepping} {episode : Core.EffectID} {failed : FailedInput} (h : Ow O st) :
    Ow O (setAgentWaitFailure st episode failed) := by sorry

theorem Ow.removeAgentWait {st : Stepping} {i : Nat} (h : Ow O st) : Ow O (removeAgentWait st i) := by sorry

theorem Ow.mootAgentWait {st : Stepping} {i : Nat} {by_ : Core.Withdrawal} (h : Ow O st) :
    Ow O (mootAgentWait st i by_) := by sorry

theorem Ow.mootAgentTask {st : Stepping} {task : String} {by_ : Core.Withdrawal} (h : Ow O st) :
    Ow O (mootAgentTask st task by_) := by sorry

theorem Ow.waitAgent {st : Stepping} {t : Task} {step : LineStep} {start : Owe} {since : Core.Time} (h : Ow O st) :
    Ow O (waitAgent st t step start since) := by sorry

theorem Ow.spend {st : Stepping} {r : Report} (h : Ow O st) : Ow O (spend st r) := by sorry

theorem Ow.tellPullRequestAtAnotherHead {st : Stepping} {t : Task} {c : String} {pr : PullRequest} (h : Ow O st) :
    Ow O (tellPullRequestAtAnotherHead st t c pr) := by sorry

theorem Ow.tellInputHead {st : Stepping} {input source verdict head : String} (h : Ow O st) :
    Ow O (tellInputHead st input source verdict head) := by sorry

theorem Ow.queueAttestationRead {st : Stepping} {s' : State} {t : Task} (h : Ow O st) :
    Ow O (queueAttestationRead st s' t) := by sorry

theorem Ow.keepAttestations {st : Stepping} {ti : Nat} {r : Report} {kept : List Attestation} (h : Ow O st) :
    Ow O (keepAttestations st ti r kept) := by sorry

theorem Ow.tellLateReview {st : Stepping} {ti : Nat} {entry : Int64} {c : Handoff} {row : Row} (h : Ow O st) :
    Ow O (tellLateReview st ti entry c row) := by sorry

theorem Ow.waitAttestation {st : Stepping} {ti : Nat} (h : Ow O st) : Ow O (waitAttestation st ti) := by sorry

theorem Ow.mergerCompleted {st : Stepping} {r : Report} {entry : Run} (h : Ow O st) :
    Ow O (mergerCompleted st r entry) := by sorry

theorem Ow.holdRetro {st : Stepping} {ti : Nat} {t : Task} {hold : RetroHold} {n : Notice} (h : Ow O st) :
    Ow O (holdRetro st ti t hold n) := by sorry

theorem Ow.awaitChildren {st : Stepping} {ti : Nat} {t : Task} {mb : Bool} {c : Handoff} {n : Notice}
    (h : Ow O st) : Ow O (awaitChildren st ti t mb c n) := by sorry

theorem Ow.holdsStart {st : Stepping} {t : Task} {mb : Bool} {c : Handoff} {n : Notice} (h : Ow O st) :
    Ow O (holdsStart st t mb c n).2 := by sorry

theorem Ow.tellStuckMergeState {st : Stepping} {t : Task} {row : Row} {r : Round} (h : Ow O st) :
    Ow O (tellStuckMergeState st t row r) := by sorry

theorem Ow.tellReviewerOnce {st : Stepping} {t : Task} {row : Row} {other : Nat} {kind : String}
    {words : String → String → String} (h : Ow O st) : Ow O (tellReviewerOnce st t row other kind words) := by sorry

theorem Ow.openRound {st : Stepping} {ti : Nat} {w : StepRecord} (h : Ow O st) : Ow O (openRound st ti w) := by sorry

theorem Ow.stuckRound {st : Stepping} {t : Task} {row : Row} {before r : Round} (h : Ow O st) :
    Ow O (stuckRound st t row before r) := by sorry

theorem Ow.tellRejection {st : Stepping} {t : Task} {row : Row} {other : Nat} (h : Ow O st) :
    Ow O (tellRejection st t row other) := by sorry

theorem Ow.approveAttestation {st : Stepping} {t : Task} {row : Row} (h : Ow O st) :
    Ow O (approveAttestation st t row).2 := by sorry

theorem Ow.rejectedAttestation {st : Stepping} {t : Task} {row : Row} (h : Ow O st) :
    Ow O (rejectedAttestation st t row).2 := by sorry

theorem Ow.finishPass {st : Stepping} (h : Ow O st) : Ow O (finishPass st) := by sorry

theorem Ow.finishRounds {st : Stepping} : ∀ {n : Nat}, Ow O st → Ow O (finishRounds n st)
  := by sorry

theorem Ow.finishAttested {st : Stepping} (h : Ow O st) : Ow O (finishAttested st) := by sorry

theorem Ow.mergeAttested {st : Stepping} {ti : Nat} (h : Ow O st) : Ow O (mergeAttested st ti).2 := by sorry

theorem Ow.passAttested {st : Stepping} {ti : Nat} (h : Ow O st) : Ow O (passAttested st ti).2 := by sorry

theorem Ow.rejoinAttester {st : Stepping} {ti : Nat} (h : Ow O st) : Ow O (rejoinAttester st ti) := by sorry

theorem Ow.takeMerge {st : Stepping} {t : Task} {line : LineStep} {claim : String} {n : Notice}
    (h : Ow O st) : Ow O (takeMerge st t line claim n) := by sorry

theorem Ow.enterReady {st : Stepping} {t : Task} {step : LineStep} {claim reason : String} {mb fromAgent : Bool}
    {c : Handoff} {n : Notice} {failed : FailedInput} (h : Ow O st) :
    Ow O (enterReady st t step claim mb c reason n fromAgent failed) := by sorry

theorem Ow.enter {st : Stepping} {t : Task} {mb : Bool} {c : Handoff} {reason : String} {n : Notice}
    (h : Ow O st) : Ow O (enter st t mb c reason n) := by sorry

theorem Ow.moveOn {st : Stepping} {ti : Nat} {c : Handoff} {n : Notice} {w : StepRecord} (h : Ow O st) :
    Ow O (moveOn st ti c n w) := by sorry

theorem Ow.reenterReview {st : Stepping} {ti : Nat} (h : Ow O st) : Ow O (reenterReview st ti) := by sorry

theorem Ow.returnInput {st : Stepping} {id : String} {place : Int64} {why : FailedInput} {c : Handoff}
    (h : Ow O st) : Ow O (returnInput st id place why c) := by sorry

theorem Ow.returnInputs {st : Stepping} {ids : List String} {base : FailedInput} {c : Handoff}
    (h : Ow O st) : Ow O (returnInputs st ids base c) := by sorry

theorem Ow.returnAttested {st : Stepping} {ti : Nat} {c : Handoff} (h : Ow O st) :
    Ow O (returnAttested st ti c).2 := by sorry

theorem Ow.returnWork {st : Stepping} {ti : Nat} {rt : Int64} {c : Handoff} {reason : String}
    {n : Notice} {w : StepRecord} (h : Ow O st) : Ow O (returnWork st ti rt c reason n w) := by sorry

theorem Ow.settleRound {st : Stepping} {ti : Nat} {row : Row} {before : Round} {at' : Core.Time} {c : Handoff}
    {n : Notice} {w : StepRecord} (h : Ow O st) : Ow O (settleRound st ti row before at' c n w) := by sorry

theorem Ow.settlePass {st : Stepping} (h : Ow O st) : Ow O (settlePass st) := by sorry

/-- The settle of the attestations keeps the frame, as each pass. -/
theorem Ow.settleAttestations {st : Stepping} (h : Ow O st) : Ow O (settleAttestations st) := by sorry

/-- The run end writes the open runs alone. -/
theorem Ow.endOverRuns {st : Stepping} {p : Option StartPlace} (h : Ow O st) : Ow O (endOverRuns st p) := by sorry

/-- Rule 2's run end writes the open runs alone. -/
theorem Ow.endMergeRun {st : Stepping} {r : OpenRun} (h : Ow O st) : Ow O (endMergeRun st r) := by sorry

theorem Ow.atMergePull {st : Stepping} {t : Task} {pr : PullRequest} (h : Ow O st) :
    Ow O (atMergePull st t pr) := by sorry

theorem Ow.releaseHeldRetro {st : Stepping} (h : Ow O st) : Ow O (releaseHeldRetro st) := by sorry

theorem Ow.joinCarried {st : Stepping} (h : Ow O st) : Ow O (joinCarried st) := by sorry

/-- The settle's last pass returns tasks through `returnInput` and rejoins them through `rejoinAttester`. -/
theorem Ow.returnLacking {st : Stepping} (h : Ow O st) : Ow O (returnLacking st) := by sorry

/-! ## Every event -/

/-- The output of a step keeps `s`'s `outOfWorkflow`. -/
def OwKept (s : State) (out : State × List Effect) : Prop := out.1.outOfWorkflow = s.outOfWorkflow

theorem owKept_of {s : State} {st : Stepping} (h : Ow s.outOfWorkflow st) : OwKept s (st.s, st.effects) := by sorry

theorem owKept_refuse {s : State} {st : Stepping} {status : Int64} {code w : String}
    (h : Ow s.outOfWorkflow st) : OwKept s (refuse st status code w) := by sorry

theorem owKept_same (s : State) : OwKept s (s, []) := by sorry

theorem Reach.ow {s : State} {t : Core.Time} {r : Report} {st : Stepping} (h : Reach s t r st) :
    Ow s.outOfWorkflow st := by sorry

/-- Every path of a report keeps the issue's `outOfWorkflow`. -/
theorem report_owKept (s : State) (t : Core.Time) (r : Report) : OwKept s (report s t r) := by sorry

theorem pullRequestEvent_owKept (s : State) (t : Core.Time) (p : PullRequestEvent) :
    OwKept s (pullRequestEvent s t p) := by sorry

/-- An output whose state is a stepping's keeps what that stepping keeps. -/
theorem owKept_fst {s : State} {out : State × List Effect} {st : Stepping} (hout : out.1 = st.s)
    (h : Ow s.outOfWorkflow st) : OwKept s out := by sorry

/-- One pass of a loop over the held starts: what it hands on keeps the frame. -/
macro "ow_pass" : tactic => `(tactic| (
  intro _ _ b hb
  repeat' split
  all_goals dsimp only [Id.run, ForInStep.value]
  all_goals repeat' ow_step))

theorem agentAvailable_owKept (s : State) (t : Core.Time) (generation : Int64) (point : Option WorkPoint) :
    OwKept s (agentAvailable s t generation point) := by sorry

theorem awaitAgent_owKept (s : State) (t : Core.Time) (start : Owe) : OwKept s (awaitAgent s t start) := by sorry

theorem settle_owKept (s : State) (t : Core.Time) : OwKept s (settle s t) := by sorry

theorem settleStart_owKept (s : State) (t : Core.Time) (p : StartPlace) : OwKept s (settleStart s t p) := by sorry

/-- **The core never takes the issue into or out of the workflow**: every event keeps `outOfWorkflow`. -/
theorem step_outOfWorkflow (s : State) (e : Event) : (step s e).1.outOfWorkflow = s.outOfWorkflow := by sorry

/-! ## The engine's review functions (`ReviewHandler.lean`) and its writes (`Fact.lean`) -/

theorem Ow.engineTell {st : Stepping} {e : Effect} (h : Ow O st) : Ow O (engineTell st e) := by sorry

theorem Ow.keepCore {b x : Stepping} (h : Ow O x) : Ow O (keepCore b x) := by sorry

theorem Ow.arrived {st : Stepping} (h : Ow O st) : Ow O (arrived st) := by sorry

theorem Ow.seeReview {st : Stepping} {v : ReviewFact} (h : Ow O st) : Ow O (seeReview st v) := by sorry

theorem Ow.engineWait {st : Stepping} {ti : Nat} (h : Ow O st) : Ow O (engineWait st ti) := by sorry

theorem Ow.engineEnter {st : Stepping} {ti : Nat} (h : Ow O st) : Ow O (engineEnter st ti) := by sorry

theorem Ow.engineRejectionReturnsWork {st : Stepping} {t : Task} {row : Row} {failed : List String} {other : Nat}
    (h : Ow O st) : Ow O (engineRejectionReturnsWork st t row failed other).2 := by sorry

theorem Ow.engineRejectedAttestation {st : Stepping} {t : Task} {row : Row} {other : Nat} (h : Ow O st) :
    Ow O (engineRejectedAttestation st t row other).2 := by sorry

theorem Ow.engineTellStuckMergeState {st : Stepping} {t : Task} {row : Row} {r : Round} {said : String}
    (h : Ow O st) : Ow O (engineTellStuckMergeState st t row r said) := by sorry

theorem Ow.engineStuckRound {st : Stepping} {t : Task} {row : Row} {before r : Round} {answered : Bool}
    {said : String} (h : Ow O st) : Ow O (engineStuckRound st t row before r answered said) := by sorry

theorem Ow.engineFinishPass {st : Stepping} (h : Ow O st) : Ow O (engineFinishPass st) := by sorry

theorem Ow.engineFinishRounds : ∀ (n : Nat) {st : Stepping}, Ow O st → Ow O (engineFinishRounds n st)
  := by sorry

theorem Ow.engineFinishAttested {st : Stepping} (h : Ow O st) : Ow O (engineFinishAttested st) := by sorry

theorem Ow.engineMergeAttested {st : Stepping} {ti : Nat} (h : Ow O st) : Ow O (engineMergeAttested st ti).2 := by sorry

/-- Every result of an `Option` computation meets `I`. -/
def OwOpt {α : Type} (I : α → Prop) (o : Option α) : Prop := ∀ x, o = some x → I x

theorem owOpt_pure {α : Type} {I : α → Prop} {a : α} (h : I a) : OwOpt I (pure a) := by sorry

theorem owOpt_some {α : Type} {I : α → Prop} {a : α} (h : I a) : OwOpt I (some a) := by sorry

theorem owOpt_failure {α : Type} {I : α → Prop} : OwOpt I (failure : Option α) := by sorry

theorem owOpt_bind {α β : Type} {I : β → Prop} {J : α → Prop} {m : Option α} {k : α → Option β}
    (hm : OwOpt J m) (hk : ∀ a, J a → OwOpt I (k a)) : OwOpt I (m >>= k) := by sorry

theorem owOpt_ite {α : Type} {I : α → Prop} {c : Prop} [Decidable c] {a b : Option α} (ha : OwOpt I a)
    (hb : OwOpt I b) : OwOpt I (if c then a else b) := by sorry

theorem owOpt_forIn {α β : Type} (l : List α) (init : β) (f : α → β → Option (ForInStep β)) (I : β → Prop)
    (h0 : I init) (hf : ∀ a ∈ l, ∀ b, I b → OwOpt (fun r => I r.value) (f a b)) : OwOpt I (forIn l init f) := by sorry

theorem owOpt_failure_bind {α β : Type} {I : β → Prop} {k : α → Option β} :
    OwOpt I ((failure : Option α) >>= k) := by sorry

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
    OwOpt (fun p : Bool × Stepping => Ow O p.2) (some (engineMergeAttested st ti)) := by sorry

theorem Ow.engineMoveOn {st : Stepping} {ti : Nat} {row : Row} (h : Ow O st) :
    OwOpt (Ow O) (engineMoveOn st ti row) := by sorry

theorem Ow.engineRejoinAttester {st : Stepping} {ti : Nat} (h : Ow O st) : Ow O (engineRejoinAttester st ti) := by sorry

theorem Ow.engineReturnAttested {st : Stepping} {ti : Nat} {row : Row} (h : Ow O st) :
    OwOpt (Ow O) (engineReturnAttested st ti row) := by sorry

theorem Ow.engineReturnWork {st : Stepping} {ti : Nat} {row : Row} (h : Ow O st) :
    OwOpt (Ow O) (engineReturnWork st ti row) := by sorry

theorem Ow.engineSettleReview {st : Stepping} {ti : Nat} {row : Row} {before : Round} {said : String}
    {answered : Bool} (h : Ow O st) : OwOpt (Ow O) (engineSettleReview st ti row before said answered) := by sorry

theorem ow_fst_ite {P : State → Prop} {c : Prop} [Decidable c] {a b : State × List Effect} (ha : P a.1)
    (hb : P b.1) : P (if c then a else b).1 := by sorry

theorem ow_settleMatch {P : State → Prop} {s : State} (hK : P s) {o : Option Stepping}
    (h : ∀ st, o = some st → P st.s) :
    P (match o with
      | some settled => (settled.s, settled.effects)
      | none => ((s, []) : State × List Effect)).1 := by sorry

set_option maxHeartbeats 1000000 in
/-- **The engine's review handler keeps the issue's place in or out of the workflow** (`reviewHandler`,
`ReviewHandler.lean`): its writes are rows, linked pull requests, the move time and its settle of the round. -/
theorem reviewHandler_outOfWorkflow (s : State) («at» : Core.Time) (v : ReviewFact) :
    (reviewHandler s «at» v).1.outOfWorkflow = s.outOfWorkflow := by sorry

/-- **The engine's settle of a review round keeps the issue's place in or out of the workflow** (`roundSettle`). -/
theorem roundSettle_outOfWorkflow (s : State) («at» : Core.Time) (task : String) (before : Round) (said : String)
    (answered : Bool) : (Progress.roundSettle s «at» task before said answered).1.outOfWorkflow = s.outOfWorkflow := by sorry

/-- The engine's move keeps the issue's place in or out of the workflow (`moveWrite`, `Fact.lean`). -/
theorem moveWrite_outOfWorkflow (s : State) (i : Nat) (t : Task) (merger : Bool) :
    (Progress.moveWrite s i t merger).outOfWorkflow = s.outOfWorkflow := by sorry

end Workflow

end ProgressLine
