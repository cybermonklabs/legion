import Cores.ProgressLine.Workflow.StartOneDecider
import Cores.ProgressLine.Workflow.SettleRules
import Cores.ProgressLine.Workflow.C5Settle

namespace ProgressLine
open _root_.Workflow

/-!
# The workflow core opens no run: at most one open run per task, place and role over every step

The core's state holds the issue's open runs (`State.openRuns`, which the loader reads from `record.Store.OpenRuns`,
`corerun/workflowcore/settle_inputs.go:29-47`). The copy writes that field in one place, `endOverRuns`, which keeps a
run or drops it; no rule of the step adds one. A run is opened only by the carrier of an effect the step emits: an
`owe_task`'s carrier (`StartHandedStep`, `StartWaitedStep`, `StartStep`, `EnterStep`) goes through Go's `enter`, whose
`startStep` first settles the place (`SettleStart`) and then inserts the run (`record.Store.StartRun`).

`step_runs_sublist` states it over every event: the open runs a step leaves are a sublist of the input's, and the
generation is the input's. So the store's rule of one open run per place (the unique index `step_starts_open_run`,
store migration `20261207052831_step_runs.up.sql:578`) reads in the copy as `OpenRunsApart`, at most one open run per
task, place and role of the issue's generation, and every event keeps it (`step_keeps_open_runs_apart`).

`Rf X G st` is the frame the proof walks the step's functions with, as `Al` walks the effect allocator
(`Proofs.lean`): the stepping's open runs are a sublist of `X`, and its generation is `G`. `rf_step` takes one step of
it by the head of the goal's term.
-/

namespace Workflow

set_option linter.unusedSimpArgs false

/-- At most one open run per task, place and role: the open runs of the issue's generation, at a place of their task's
line (a run the loader finds at no place of today's line reads place 0, `settle_inputs.go:49-73`), differ pairwise in
their task, place or role. The loader's contract: the store holds one open run per issue, task and place (the unique
index `step_starts_open_run` on `step_starts (issue, task, kind, place) where run = 'open'`), and the loader maps a
place of the line one to one. -/
def OpenRunsApart (s : State) : Prop :=
  (s.openRuns.filter (fun r => r.generation == s.generation && r.place != 0)).Pairwise
    (fun a b => ¬ (a.task = b.task ∧ a.place = b.place ∧ a.role = b.role))

instance (s : State) : Decidable (OpenRunsApart s) := by unfold OpenRunsApart; infer_instance

/-- `OpenRunsApart` of a state whose open runs are a sublist of another's that keeps it, at the same generation. -/
theorem OpenRunsApart.sublist {s s' : State} (h : OpenRunsApart s) (hl : s'.openRuns.Sublist s.openRuns)
    (hg : s'.generation = s.generation) : OpenRunsApart s' := by sorry

/-! ## The frame -/

/-- The stepping's open runs are a sublist of `X`, and its generation is `G`. -/
def Rf (X : List OpenRun) (G : Int64) (st : Stepping) : Prop := st.s.openRuns.Sublist X ∧ st.s.generation = G

def RfP (X : List OpenRun) (G : Int64) (p : Bool × Stepping) : Prop := Rf X G p.2

def RfStep (X : List OpenRun) (G : Int64) : ForInStep Stepping → Prop
  | .yield y => Rf X G y
  | .done y => Rf X G y

def RfStepM (X : List OpenRun) (G : Int64) {β : Type} : ForInStep (Stepping × β) → Prop
  | .yield z => Rf X G z.1
  | .done z => Rf X G z.1

def OptRf (X : List OpenRun) (G : Int64) (o : Option (Bool × Stepping)) : Prop := ∀ r, o = some r → RfP X G r

def OptRfStep (X : List OpenRun) (G : Int64) {β : Type} : ForInStep (Option (Bool × Stepping) × β) → Prop
  | .yield z => OptRf X G z.1
  | .done z => OptRf X G z.1

variable {X : List OpenRun} {G : Int64}

theorem rf_init (s : State) (t : Core.Time) : Rf s.openRuns s.generation { s, effects := [], «at» := t } := by sorry

theorem rf_emit {st : Stepping} {f : Effect} (h : Rf X G st) : Rf X G (emit st f).2 := by sorry

theorem rf_ite {a b : Stepping} {c : Prop} [Decidable c] (ha : Rf X G a) (hb : Rf X G b) : Rf X G (if c then a else b) := by sorry

/-- A write of a stepping that keeps its open runs and its generation, whatever else it writes. -/
theorem rf_update {x : Stepping} {issue tree owner : String} {lingers mergerOwed : Bool}
    {receipts : List MergerReceipt} {attests : Bool} {evidence : List Attestation} {told : List Told}
    {pullRequest : PullRequest} {implementer : String} {movedAt : Core.Time} {tasks : List Task} {runs : List Run}
    {rows : List Row} {applied : List Applied} {owed : List Owed} {lastEffect : Core.EffectID} {planRoles : List String}
    {outOfWorkflow : Bool} {ownArchitect : String} {childrenWait : ChildrenWait} {childrenWaitedAt : Core.Time}
    {openChildren : List OpenChild} {beneath : List String} {resting : List RestingRoot} {linked : List PullRequest}
    {closeHeld : Bool} {entries : List RoleEntry} {agentWaiters : List AgentWaiter} {runningAgentsKnown : Bool}
    {runningAgents : List AgentOccupant} {treeWaits mergeCannotLand : Bool} {effects : List Effect} {at' : Core.Time}
    (h : Rf X G x) :
    Rf X G ⟨⟨issue, tree, x.s.generation, owner, lingers, mergerOwed, receipts, attests, evidence, told,
      pullRequest, implementer, movedAt, tasks, runs, rows, applied, owed, lastEffect, planRoles, outOfWorkflow,
      ownArchitect, childrenWait, childrenWaitedAt, openChildren, beneath, resting, linked, closeHeld, entries,
      agentWaiters, runningAgentsKnown, runningAgents, x.s.openRuns, treeWaits, mergeCannotLand⟩, effects, at'⟩ := by sorry

theorem rf_bind {m : Id Stepping} {k : Stepping → Id Stepping} (hm : Rf X G m) (hk : ∀ y, Rf X G y → Rf X G (k y)) :
    Rf X G (m >>= k) := by sorry

theorem rfP_bind {m : Id Stepping} {k : Stepping → Id (Bool × Stepping)} (hm : Rf X G m)
    (hk : ∀ y, Rf X G y → RfP X G (k y)) : RfP X G (m >>= k : Id (Bool × Stepping)) := by sorry

theorem rf_pure {x : Stepping} (h : Rf X G x) : Rf X G (pure x : Id Stepping) := by sorry

theorem rf_run {x : Id Stepping} (h : Rf X G x) : Rf X G (Id.run x) := by sorry

theorem rfP_run {x : Id (Bool × Stepping)} (h : RfP X G x) : RfP X G (Id.run x) := by sorry

theorem rfP_pure {b : Bool} {x : Stepping} (h : Rf X G x) : RfP X G (pure (b, x) : Id (Bool × Stepping)) := by sorry

theorem rfP_mk {b : Bool} {x : Stepping} (h : Rf X G x) : RfP X G (b, x) := by sorry

theorem rfP_ite {a b : Id (Bool × Stepping)} {c : Prop} [Decidable c] (ha : RfP X G a) (hb : RfP X G b) :
    RfP X G (if c then a else b) := by sorry

theorem rf_forIn {α : Type} {init : Stepping} {l : List α} {f : α → Stepping → Id (ForInStep Stepping)}
    (h0 : Rf X G init) (hf : ∀ a ∈ l, ∀ y, Rf X G y → RfStep X G (f a y)) : Rf X G (forIn l init f) := by sorry

theorem rf_forIn_fst {α β : Type} {init : Stepping × β} {l : List α}
    {f : α → Stepping × β → Id (ForInStep (Stepping × β))} (h0 : Rf X G init.1)
    (hf : ∀ a ∈ l, ∀ y : Stepping × β, Rf X G y.1 → RfStepM X G (f a y)) : Rf X G (Id.run (forIn l init f)).1 := by sorry

theorem rf_bind_fst {β : Type} {m : Id (Stepping × β)} {k : Stepping × β → Id Stepping} (hm : Rf X G (Id.run m).1)
    (hk : ∀ y : Stepping × β, Rf X G y.1 → Rf X G (k y)) : Rf X G (m >>= k : Id Stepping) := by sorry

theorem rfStepM_yield {β : Type} {a : Stepping} {b : β} (h : Rf X G a) :
    RfStepM X G (pure (ForInStep.yield ⟨a, b⟩) : Id _) := by sorry

theorem rfStepM_done {β : Type} {a : Stepping} {b : β} (h : Rf X G a) :
    RfStepM X G (pure (ForInStep.done ⟨a, b⟩) : Id _) := by sorry

theorem rfStepM_yield_var {β : Type} {y : Stepping × β} (h : Rf X G y.1) :
    RfStepM X G (pure (ForInStep.yield y) : Id _) := by sorry

theorem rfStepM_done_var {β : Type} {y : Stepping × β} (h : Rf X G y.1) :
    RfStepM X G (pure (ForInStep.done y) : Id _) := by sorry

theorem rfStep_bind {m : Id Stepping} {k : Stepping → Id (ForInStep Stepping)} (hm : Rf X G m)
    (hk : ∀ y, Rf X G y → RfStep X G (k y)) : RfStep X G (m >>= k : Id (ForInStep Stepping)) := by sorry

theorem rfStep_yield {y : Stepping} (h : Rf X G y) : RfStep X G (pure (ForInStep.yield y) : Id _) := by sorry

theorem rfStep_done {y : Stepping} (h : Rf X G y) : RfStep X G (pure (ForInStep.done y) : Id _) := by sorry

theorem rfStep_ite {a b : Id (ForInStep Stepping)} {c : Prop} [Decidable c] (ha : RfStep X G a) (hb : RfStep X G b) :
    RfStep X G (if c then a else b) := by sorry

theorem optRf_forIn {α β : Type} {init : Option (Bool × Stepping) × β} {l : List α}
    {f : α → Option (Bool × Stepping) × β → Id (ForInStep (Option (Bool × Stepping) × β))}
    (h0 : OptRf X G init.1) (hf : ∀ a ∈ l, ∀ y : Option (Bool × Stepping) × β, OptRf X G y.1 → OptRfStep X G (f a y)) :
    OptRf X G (Id.run (forIn l init f)).1 := by sorry

theorem rfP_bind_early {β : Type} {m : Id (Option (Bool × Stepping) × β)}
    {k : Option (Bool × Stepping) × β → Id (Bool × Stepping)}
    (hm : OptRf X G (Id.run m).1) (hk : ∀ y : Option (Bool × Stepping) × β, OptRf X G y.1 → RfP X G (k y)) :
    RfP X G (m >>= k : Id (Bool × Stepping)) := by sorry

theorem optRfStep_done {β : Type} {b : Bool} {x : Stepping} {c : β} (h : Rf X G x) :
    OptRfStep X G (pure (ForInStep.done (some (b, x), c)) : Id _) := by sorry

theorem optRfStep_yield_none {β : Type} {c : β} : OptRfStep X G (pure (ForInStep.yield (none, c)) : Id _) := by sorry

theorem optRfStep_yield_same {β : Type} {o : Option (Bool × Stepping)} {c : β} (h : OptRf X G o) :
    OptRfStep X G (pure (ForInStep.yield (o, c)) : Id _) := by sorry

theorem optRf_some {o : Option (Bool × Stepping)} {r : Bool × Stepping} (h : OptRf X G o) (hr : o = some r) :
    RfP X G (pure r : Id (Bool × Stepping)) := by sorry

theorem optRf_none : OptRf X G none := by sorry

theorem rf_emit' {st : Stepping} {f : Effect} (h : Rf X G st) : Rf X G (emit st f).2 := by sorry

open Lean Elab Tactic Meta in
/-- One step of `Rf`, `RfP` or `RfStep` by the head of the term the goal names (`al_step`'s walk, `Proofs.lean`). -/
elab "rf_step" : tactic => do
  let tgt ← withTransparency .none <| whnf (← instantiateMVars (← getMainTarget))
  if tgt.isForall then
    evalTactic (← `(tactic| intros))
    return
  unless tgt.isApp do
    throwError "rf_step: expected an applied run frame predicate"
  let pred := tgt.getAppFn.constName?
  let x := tgt.appArg!.consumeMData
  if x.isFVar then
    evalTactic (← `(tactic| assumption))
    return
  if x.isLet then
    evalTactic (← `(tactic| dsimp only))
    return
  if pred == some ``_root_.ProgressLine.Workflow.OptRf then
    evalTactic (← `(tactic| first | exact optRf_none | apply optRf_forIn))
    return
  if pred == some ``_root_.ProgressLine.Workflow.RfStepM then
    let y := x.appArg!
    match y.getAppFn.constName? with
    | some ``ForInStep.done =>
      evalTactic (← `(tactic| first | apply rfStepM_done_var; assumption | apply rfStepM_done))
    | some ``ForInStep.yield =>
      evalTactic (← `(tactic| first | apply rfStepM_yield_var; assumption | apply rfStepM_yield))
    | _ => evalTactic (← `(tactic| split))
    return
  if pred == some ``_root_.ProgressLine.Workflow.OptRfStep then
    let y := x.appArg!
    match y.getAppFn.constName? with
    | some ``ForInStep.done => evalTactic (← `(tactic| apply optRfStep_done))
    | some ``ForInStep.yield =>
      evalTactic (← `(tactic| first | exact optRfStep_yield_none | apply optRfStep_yield_same))
    | _ => evalTactic (← `(tactic| split))
    return
  let n := match x with
    | .proj ``Prod 1 _ => some ``Prod.snd
    | _ => x.getAppFn.constName?
  let env ← getEnv
  let t ← (match n with
    | some ``ite =>
      if pred == some ``_root_.ProgressLine.Workflow.Rf then `(tactic| first | apply rf_ite | split)
      else if pred == some ``_root_.ProgressLine.Workflow.RfP then `(tactic| first | apply rfP_ite | split)
      else if pred == some ``_root_.ProgressLine.Workflow.RfStep then `(tactic| first | apply rfStep_ite | split)
      else `(tactic| split)
    | some ``dite => `(tactic| split)
    | some c =>
      if isMatcherCore env c then `(tactic| split)
      else if c == ``Bind.bind then
        if pred == some ``_root_.ProgressLine.Workflow.RfP then `(tactic| first | apply rfP_bind | apply rfP_bind_early)
        else if pred == some ``_root_.ProgressLine.Workflow.RfStep then `(tactic| apply rfStep_bind)
        else `(tactic| first | apply rf_bind | apply rf_bind_fst)
      else if c == ``ForIn.forIn then `(tactic| apply rf_forIn)
      else if c == ``Prod.fst then
        if x.appArg!.isFVar then `(tactic| assumption)
        else if x.appArg!.isAppOf ``Prod.mk then `(tactic| dsimp only)
        else `(tactic| apply rf_forIn_fst)
      else if c == ``Id.run then
        if pred == some ``_root_.ProgressLine.Workflow.RfP then `(tactic| apply rfP_run) else `(tactic| apply rf_run)
      else if c == ``Pure.pure then
        if pred == some ``_root_.ProgressLine.Workflow.RfStep then
          match x.appArg!.getAppFn.constName? with
          | some ``ForInStep.yield => `(tactic| apply rfStep_yield)
          | _ => `(tactic| apply rfStep_done)
        else if pred == some ``_root_.ProgressLine.Workflow.RfP then
          if x.appArg!.isFVar then `(tactic| (apply optRf_some <;> assumption)) else `(tactic| apply rfP_pure)
        else `(tactic| apply rf_pure)
      else if c == ``Prod.mk then `(tactic| apply rfP_mk)
      else if c == ``Prod.snd then do
        let inner := match x with
          | .proj _ _ e => e
          | _ => x.appArg!
        match inner.getAppFn.constName? with
        | some ``Workflow.emit => `(tactic| apply rf_emit')
        | some c' =>
          let lemma := mkIdent (Name.str `_root_.ProgressLine.Workflow.Rf c'.componentsRev.head!.toString)
          `(tactic| apply $lemma)
        | none => throwError "rf_step: no step for {x}"
      else if c == ``Workflow.Stepping.mk then `(tactic| apply rf_update)
      else do
        let lemma := mkIdent (Name.str `_root_.ProgressLine.Workflow.Rf c.componentsRev.head!.toString)
        `(tactic| apply $lemma)
    | none => throwError "rf_step: no step for {x}" : TacticM (TSyntax `tactic))
  evalTactic t

/-! ## Every function of the step keeps the frame -/

theorem Rf.tellEnded {st : Stepping} {n : Notice} (h : Rf X G st) : Rf X G (tellEnded st n) := by sorry

theorem Rf.owe {st : Stepping} {k : EffectKind} {o : Owe} (h : Rf X G st) : Rf X G (owe st k o) := by sorry

theorem Rf.mootOwed {st : Stepping} {m : Owed → Bool} {by_ : Core.Withdrawal} (h : Rf X G st) :
    Rf X G (mootOwed st m by_) := by sorry

theorem Rf.leftFrom {st : Stepping} {t : Task} {d : Int64} (h : Rf X G st) : Rf X G (leftFrom st t d) := by sorry

theorem Rf.closeOwed {st : Stepping} {m : Owed → Bool} {outcome : String} (h : Rf X G st) :
    Rf X G (closeOwed st m outcome) := by sorry

theorem Rf.forgetRunningAgent {st : Stepping} {task : String} (h : Rf X G st) : Rf X G (forgetRunningAgent st task) := by sorry

theorem Rf.rememberRunningAgent {st : Stepping} {t : Task} {step : LineStep} {claim : String} (h : Rf X G st) :
    Rf X G (rememberRunningAgent st t step claim) := by sorry

theorem Rf.rememberHeldRetroAgent {st : Stepping} {task : String} (h : Rf X G st) :
    Rf X G (rememberHeldRetroAgent st task) := by sorry

theorem Rf.setAgentWaitFailure {st : Stepping} {episode : Core.EffectID} {failed : FailedInput} (h : Rf X G st) :
    Rf X G (setAgentWaitFailure st episode failed) := by sorry

theorem Rf.removeAgentWait {st : Stepping} {i : Nat} (h : Rf X G st) : Rf X G (removeAgentWait st i) := by sorry

theorem Rf.mootAgentWait {st : Stepping} {i : Nat} {by_ : Core.Withdrawal} (h : Rf X G st) :
    Rf X G (mootAgentWait st i by_) := by sorry

theorem Rf.mootAgentTask {st : Stepping} {task : String} {by_ : Core.Withdrawal} (h : Rf X G st) :
    Rf X G (mootAgentTask st task by_) := by sorry

theorem Rf.waitAgent {st : Stepping} {t : Task} {step : LineStep} {start : Owe} {since : Core.Time} (h : Rf X G st) :
    Rf X G (waitAgent st t step start since) := by sorry

theorem Rf.spend {st : Stepping} {r : Report} (h : Rf X G st) : Rf X G (spend st r) := by sorry

theorem Rf.tellPullRequestAtAnotherHead {st : Stepping} {t : Task} {c : String} {pr : PullRequest} (h : Rf X G st) :
    Rf X G (tellPullRequestAtAnotherHead st t c pr) := by sorry

theorem Rf.tellInputHead {st : Stepping} {input source verdict head : String} (h : Rf X G st) :
    Rf X G (tellInputHead st input source verdict head) := by sorry

theorem Rf.queueAttestationRead {st : Stepping} {s' : State} {t : Task} (h : Rf X G st) :
    Rf X G (queueAttestationRead st s' t) := by sorry

theorem Rf.keepAttestations {st : Stepping} {ti : Nat} {r : Report} {kept : List Attestation} (h : Rf X G st) :
    Rf X G (keepAttestations st ti r kept) := by sorry

theorem Rf.tellLateReview {st : Stepping} {ti : Nat} {entry : Int64} {c : Handoff} {row : Row} (h : Rf X G st) :
    Rf X G (tellLateReview st ti entry c row) := by sorry

theorem Rf.waitAttestation {st : Stepping} {ti : Nat} (h : Rf X G st) : Rf X G (waitAttestation st ti) := by sorry

theorem Rf.mergerCompleted {st : Stepping} {r : Report} {entry : Run} (h : Rf X G st) :
    Rf X G (mergerCompleted st r entry) := by sorry

theorem Rf.holdRetro {st : Stepping} {ti : Nat} {t : Task} {hold : RetroHold} {n : Notice} (h : Rf X G st) :
    Rf X G (holdRetro st ti t hold n) := by sorry

theorem Rf.awaitChildren {st : Stepping} {ti : Nat} {t : Task} {mb : Bool} {c : Handoff} {n : Notice}
    (h : Rf X G st) : Rf X G (awaitChildren st ti t mb c n) := by sorry

theorem Rf.holdsStart {st : Stepping} {t : Task} {mb : Bool} {c : Handoff} {n : Notice} (h : Rf X G st) :
    Rf X G (holdsStart st t mb c n).2 := by sorry

theorem Rf.tellStuckMergeState {st : Stepping} {t : Task} {row : Row} {r : Round} (h : Rf X G st) :
    Rf X G (tellStuckMergeState st t row r) := by sorry

theorem Rf.tellReviewerOnce {st : Stepping} {t : Task} {row : Row} {other : Nat} {kind : String}
    {words : String → String → String} (h : Rf X G st) : Rf X G (tellReviewerOnce st t row other kind words) := by sorry

theorem Rf.openRound {st : Stepping} {ti : Nat} {w : StepRecord} (h : Rf X G st) : Rf X G (openRound st ti w) := by sorry

theorem Rf.stuckRound {st : Stepping} {t : Task} {row : Row} {before r : Round} (h : Rf X G st) :
    Rf X G (stuckRound st t row before r) := by sorry

theorem Rf.tellRejection {st : Stepping} {t : Task} {row : Row} {other : Nat} (h : Rf X G st) :
    Rf X G (tellRejection st t row other) := by sorry

theorem Rf.approveAttestation {st : Stepping} {t : Task} {row : Row} (h : Rf X G st) :
    Rf X G (approveAttestation st t row).2 := by sorry

theorem Rf.rejectedAttestation {st : Stepping} {t : Task} {row : Row} (h : Rf X G st) :
    Rf X G (rejectedAttestation st t row).2 := by sorry

theorem Rf.finishPass {st : Stepping} (h : Rf X G st) : Rf X G (finishPass st) := by sorry

theorem Rf.finishRounds {st : Stepping} : ∀ {n : Nat}, Rf X G st → Rf X G (finishRounds n st)
  := by sorry

theorem Rf.finishAttested {st : Stepping} (h : Rf X G st) : Rf X G (finishAttested st) := by sorry

theorem Rf.mergeAttested {st : Stepping} {ti : Nat} (h : Rf X G st) : Rf X G (mergeAttested st ti).2 := by sorry

theorem Rf.passAttested {st : Stepping} {ti : Nat} (h : Rf X G st) : Rf X G (passAttested st ti).2 := by sorry

theorem Rf.clearRejoinedRound {st : Stepping} {t : Task} {place : Int64} {step : LineStep} (h : Rf X G st) :
    Rf X G (clearRejoinedRound st t place step) := by sorry

theorem Rf.waitVerifying {st : Stepping} {ti : Nat} (h : Rf X G st) : Rf X G (waitVerifying st ti) := by sorry

theorem Rf.rejoinAttester {st : Stepping} {ti : Nat} (h : Rf X G st) : Rf X G (rejoinAttester st ti) := by sorry

theorem Rf.takeMerge {st : Stepping} {t : Task} {line : LineStep} {claim : String} {n : Notice}
    (h : Rf X G st) : Rf X G (takeMerge st t line claim n) := by sorry

theorem Rf.enterReady {st : Stepping} {t : Task} {step : LineStep} {claim reason : String} {mb fromAgent : Bool}
    {c : Handoff} {n : Notice} {failed : FailedInput} (h : Rf X G st) :
    Rf X G (enterReady st t step claim mb c reason n fromAgent failed) := by sorry

theorem Rf.enter {st : Stepping} {t : Task} {mb : Bool} {c : Handoff} {reason : String} {n : Notice}
    (h : Rf X G st) : Rf X G (enter st t mb c reason n) := by sorry

theorem Rf.moveOn {st : Stepping} {ti : Nat} {c : Handoff} {n : Notice} {w : StepRecord} (h : Rf X G st) :
    Rf X G (moveOn st ti c n w) := by sorry

theorem Rf.reenterReview {st : Stepping} {ti : Nat} (h : Rf X G st) : Rf X G (reenterReview st ti) := by sorry

theorem Rf.returnInput {st : Stepping} {id : String} {place : Int64} {why : FailedInput} {c : Handoff}
    (h : Rf X G st) : Rf X G (returnInput st id place why c) := by sorry

theorem Rf.returnInputs {st : Stepping} {ids : List String} {base : FailedInput} {c : Handoff}
    (h : Rf X G st) : Rf X G (returnInputs st ids base c) := by sorry

/-- Holding failed inputs for a verifying preserves the open-run frame. -/
theorem Rf.holdInputs {st : Stepping} {ids : List String} (h : Rf X G st) : Rf X G (Workflow.holdInputs st ids) := by sorry

theorem Rf.returnAttested {st : Stepping} {ti : Nat} {c : Handoff} (h : Rf X G st) :
    Rf X G (returnAttested st ti c).2 := by sorry

theorem Rf.returnWork {st : Stepping} {ti : Nat} {rt : Int64} {c : Handoff} {reason : String}
    {n : Notice} {w : StepRecord} (h : Rf X G st) : Rf X G (returnWork st ti rt c reason n w) := by sorry

theorem Rf.endHold {st : Stepping} {ti : Nat} {reason : String} {w : StepRecord} (h : Rf X G st) :
    Rf X G (endHold st ti reason w) := by sorry

theorem Rf.applyOnMain {st : Stepping} {at' : Core.Time} {ti : Nat} {c : Handoff} {n : Notice} {w : StepRecord}
    {head : String} (h : Rf X G st) : Rf X G (applyOnMain st at' ti c n w head) := by sorry

theorem Rf.settleRound {st : Stepping} {ti : Nat} {row : Row} {before : Round} {at' : Core.Time} {c : Handoff}
    {n : Notice} {w : StepRecord} (h : Rf X G st) : Rf X G (settleRound st ti row before at' c n w) := by sorry

theorem Rf.settlePass {st : Stepping} (h : Rf X G st) : Rf X G (settlePass st) := by sorry

/-- The settle of the attestations, its pass repeated until a pass changes nothing, opens no run, as each pass. -/
theorem Rf.settleAttestations {st : Stepping} (h : Rf X G st) : Rf X G (settleAttestations st) := by sorry

/-- The run end keeps only runs of its input: the runs it finds over leave `OpenRuns` (`RunsEnded`). -/
theorem Rf.endOverRuns {st : Stepping} {p : Option StartPlace} (h : Rf X G st) : Rf X G (endOverRuns st p) := by sorry

/-- Rule 2's run end keeps only runs of its input: the ended run leaves `OpenRuns`. -/
theorem Rf.endMergeRun {st : Stepping} {r : OpenRun} (h : Rf X G st) : Rf X G (endMergeRun st r) := by sorry

theorem Rf.atMergePull {st : Stepping} {t : Task} {pr : PullRequest} (h : Rf X G st) :
    Rf X G (atMergePull st t pr) := by sorry

theorem Rf.releaseHeldRetro {st : Stepping} (h : Rf X G st) : Rf X G (releaseHeldRetro st) := by sorry

theorem Rf.joinCarried {st : Stepping} (h : Rf X G st) : Rf X G (joinCarried st) := by sorry

theorem Rf.releaseVerifying {st : Stepping} (h : Rf X G st) : Rf X G (releaseVerifying st) := by sorry

/-- The settle's last pass returns tasks through `returnInput` and rejoins them through `rejoinAttester`, and writes
no open run. -/
theorem Rf.returnLacking {st : Stepping} (h : Rf X G st) : Rf X G (returnLacking st) := by sorry

/-! ## Every event -/

/-- The output of a step keeps only open runs of `s`, at `s`'s generation. -/
def RunsKept (s : State) (out : State × List Effect) : Prop :=
  out.1.openRuns.Sublist s.openRuns ∧ out.1.generation = s.generation

theorem runsKept_of {s : State} {st : Stepping} (h : Rf s.openRuns s.generation st) : RunsKept s (st.s, st.effects) := by sorry

theorem runsKept_refuse {s : State} {st : Stepping} {status : Int64} {code w : String}
    (h : Rf s.openRuns s.generation st) : RunsKept s (refuse st status code w) := by sorry

theorem runsKept_same (s : State) : RunsKept s (s, []) := by sorry

theorem Reach.rf {s : State} {t : Core.Time} {r : Report} {st : Stepping} (h : Reach s t r st) :
    Rf s.openRuns s.generation st := by sorry

/-- Every path of a report keeps only the input's open runs: a refusal and a repeat write none, a late report behind
its role's entry owes again, and a taken report moves and settles its attestations. -/
theorem report_runsKept (s : State) (t : Core.Time) (r : Report) : RunsKept s (report s t r) := by sorry

set_option maxHeartbeats 2000000 in
theorem pullRequestEvent_runsKept (s : State) (t : Core.Time) (p : PullRequestEvent) :
    RunsKept s (pullRequestEvent s t p) := by sorry

/-- An output whose state is a stepping's keeps what that stepping keeps. -/
theorem runsKept_fst {s : State} {out : State × List Effect} {st : Stepping} (hout : out.1 = st.s)
    (h : Rf s.openRuns s.generation st) : RunsKept s out := by sorry

/-- One pass of a loop over the held starts: what it hands on keeps the frame. -/
macro "rf_pass" : tactic => `(tactic| (
  intro _ _ b hb
  repeat' split
  all_goals dsimp only [Id.run, ForInStep.value]
  all_goals repeat' rf_step))

theorem agentAvailable_runsKept (s : State) (t : Core.Time) (generation : Int64) (point : Option WorkPoint) :
    RunsKept s (agentAvailable s t generation point) := by sorry

theorem awaitAgent_runsKept (s : State) (t : Core.Time) (start : Owe) : RunsKept s (awaitAgent s t start) := by sorry

theorem settle_runsKept (s : State) (t : Core.Time) : RunsKept s (settle s t) := by sorry

theorem settleStart_runsKept (s : State) (t : Core.Time) (p : StartPlace) : RunsKept s (settleStart s t p) := by sorry

/-- The core's step opens no run: every event leaves a sublist of the input's open runs, at the input's generation.
The one write of `OpenRuns` is the run end's, which drops the runs it finds over. -/
theorem step_runs_sublist (s : State) (e : Event) :
    (step s e).1.openRuns.Sublist s.openRuns ∧ (step s e).1.generation = s.generation := by sorry

/-- At most one open run per task, place and role after every event of `stepFn`, from every state that meets it. -/
def StepKeepsOpenRunsApart (stepFn : State → Event → State × List Effect) : Prop :=
  ∀ (s : State) (e : Event), OpenRunsApart s → OpenRunsApart (stepFn s e).1

/-- At most one open run per task, place and role after every event, from a state the loader gives (the store's one
open run per place): the core opens none, so no event can put a second beside one. -/
theorem step_keeps_open_runs_apart : StepKeepsOpenRunsApart step := by sorry

/-- The state a run of events leaves. -/
def runsFrom (s : State) (es : List Event) : State := es.foldl (fun x e => (step x e).1) s

/-- At every state a run of the copy reaches from a state the loader gives, at most one open run per task, place and
role stands. -/
theorem run_keeps_open_runs_apart (s : State) (es : List Event) (h : OpenRunsApart s) : OpenRunsApart (runsFrom s es) := by sorry

end Workflow

end ProgressLine
