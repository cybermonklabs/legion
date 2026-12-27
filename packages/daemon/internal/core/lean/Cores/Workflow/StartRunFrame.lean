import Cores.Workflow.StartOneDecider
import Cores.Workflow.SettleRules
import Cores.Workflow.C5Settle
import Cores.Workflow.SignOffRest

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
    (hg : s'.generation = s.generation) : OpenRunsApart s' := by
  unfold OpenRunsApart at h ⊢
  rw [hg]
  exact h.sublist (hl.filter _)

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

theorem rf_init (s : State) (t : Core.Time) : Rf s.openRuns s.generation { s, effects := [], «at» := t } :=
  ⟨List.Sublist.refl _, rfl⟩

theorem rf_emit {st : Stepping} {f : Effect} (h : Rf X G st) : Rf X G (emit st f).2 := by
  unfold emit
  exact h

theorem rf_ite {a b : Stepping} {c : Prop} [Decidable c] (ha : Rf X G a) (hb : Rf X G b) : Rf X G (if c then a else b) := by
  split
  · exact ha
  · exact hb

/-- A write of a stepping that keeps its open runs and its generation, whatever else it writes. -/
theorem rf_update {x : Stepping} {issue tree owner : String} {lingers mergerOwed : Bool}
    {receipts : List MergerReceipt} {attests : Bool} {evidence : List Attestation} {told : List Told}
    {pullRequest : PullRequest} {implementer : String} {movedAt : Core.Time} {tasks : List Task} {runs : List Run}
    {rows : List Row} {applied : List Applied} {owed : List Owed} {lastEffect : Core.EffectID}
    {outOfWorkflow : Bool} {ownArchitect : String} {childrenWait : ChildrenWait} {childrenWaitedAt : Core.Time}
    {openChildren : List OpenChild} {beneath : List String} {resting : List RestingRoot} {linked : List PullRequest}
    {closeHeld : Bool} {entries : List RoleEntry} {agentWaiters : List AgentWaiter} {runningAgentsKnown : Bool}
    {runningAgents : List AgentOccupant} {treeWaits mergeCannotLand awaitingPerson : Bool} {ownState : String}
    {openStep : StepEntry} {lostWorkers : List LostWorker} {attestationRun : Run} {effects : List Effect} {at' : Core.Time}
    (h : Rf X G x) :
    Rf X G ⟨⟨issue, tree, x.s.generation, owner, lingers, mergerOwed, receipts, attests, evidence, told,
      pullRequest, implementer, movedAt, tasks, runs, rows, applied, owed, lastEffect, outOfWorkflow,
      ownArchitect, childrenWait, childrenWaitedAt, openChildren, beneath, resting, linked, closeHeld, entries,
      agentWaiters, runningAgentsKnown, runningAgents, x.s.openRuns, treeWaits, mergeCannotLand, awaitingPerson,
      ownState, openStep, lostWorkers, attestationRun⟩, effects, at'⟩ :=
  h

theorem rf_bind {m : Id Stepping} {k : Stepping → Id Stepping} (hm : Rf X G m) (hk : ∀ y, Rf X G y → Rf X G (k y)) :
    Rf X G (m >>= k) := hk _ hm

theorem rfP_bind {m : Id Stepping} {k : Stepping → Id (Bool × Stepping)} (hm : Rf X G m)
    (hk : ∀ y, Rf X G y → RfP X G (k y)) : RfP X G (m >>= k : Id (Bool × Stepping)) := hk _ hm

theorem rf_pure {x : Stepping} (h : Rf X G x) : Rf X G (pure x : Id Stepping) := h

theorem rf_run {x : Id Stepping} (h : Rf X G x) : Rf X G (Id.run x) := h

theorem rfP_run {x : Id (Bool × Stepping)} (h : RfP X G x) : RfP X G (Id.run x) := h

theorem rfP_pure {b : Bool} {x : Stepping} (h : Rf X G x) : RfP X G (pure (b, x) : Id (Bool × Stepping)) := h

theorem rfP_mk {b : Bool} {x : Stepping} (h : Rf X G x) : RfP X G (b, x) := h

theorem rfP_ite {a b : Id (Bool × Stepping)} {c : Prop} [Decidable c] (ha : RfP X G a) (hb : RfP X G b) :
    RfP X G (if c then a else b) := by
  split
  · exact ha
  · exact hb

theorem rf_forIn {α : Type} {init : Stepping} {l : List α} {f : α → Stepping → Id (ForInStep Stepping)}
    (h0 : Rf X G init) (hf : ∀ a ∈ l, ∀ y, Rf X G y → RfStep X G (f a y)) : Rf X G (forIn l init f) := by
  induction l generalizing init with
  | nil => exact h0
  | cons a l ih =>
    rw [List.forIn_cons]
    have h1 := hf a List.mem_cons_self init h0
    generalize f a init = m at h1 ⊢
    cases m with
    | yield y => exact ih h1 fun b hb => hf b (List.mem_cons_of_mem _ hb)
    | done y => exact h1

theorem rf_forIn_fst {α β : Type} {init : Stepping × β} {l : List α}
    {f : α → Stepping × β → Id (ForInStep (Stepping × β))} (h0 : Rf X G init.1)
    (hf : ∀ a ∈ l, ∀ y : Stepping × β, Rf X G y.1 → RfStepM X G (f a y)) : Rf X G (Id.run (forIn l init f)).1 := by
  induction l generalizing init with
  | nil => exact h0
  | cons a l ih =>
    rw [List.forIn_cons]
    have h1 := hf a List.mem_cons_self init h0
    generalize f a init = m at h1 ⊢
    cases m with
    | yield y => exact ih h1 fun b hb => hf b (List.mem_cons_of_mem _ hb)
    | done y => exact h1

theorem rf_bind_fst {β : Type} {m : Id (Stepping × β)} {k : Stepping × β → Id Stepping} (hm : Rf X G (Id.run m).1)
    (hk : ∀ y : Stepping × β, Rf X G y.1 → Rf X G (k y)) : Rf X G (m >>= k : Id Stepping) := hk _ hm

theorem rfStepM_yield {β : Type} {a : Stepping} {b : β} (h : Rf X G a) :
    RfStepM X G (pure (ForInStep.yield ⟨a, b⟩) : Id _) := h

theorem rfStepM_done {β : Type} {a : Stepping} {b : β} (h : Rf X G a) :
    RfStepM X G (pure (ForInStep.done ⟨a, b⟩) : Id _) := h

theorem rfStepM_yield_var {β : Type} {y : Stepping × β} (h : Rf X G y.1) :
    RfStepM X G (pure (ForInStep.yield y) : Id _) := h

theorem rfStepM_done_var {β : Type} {y : Stepping × β} (h : Rf X G y.1) :
    RfStepM X G (pure (ForInStep.done y) : Id _) := h

theorem rfStep_bind {m : Id Stepping} {k : Stepping → Id (ForInStep Stepping)} (hm : Rf X G m)
    (hk : ∀ y, Rf X G y → RfStep X G (k y)) : RfStep X G (m >>= k : Id (ForInStep Stepping)) := hk _ hm

theorem rfStep_yield {y : Stepping} (h : Rf X G y) : RfStep X G (pure (ForInStep.yield y) : Id _) := h

theorem rfStep_done {y : Stepping} (h : Rf X G y) : RfStep X G (pure (ForInStep.done y) : Id _) := h

theorem rfStep_ite {a b : Id (ForInStep Stepping)} {c : Prop} [Decidable c] (ha : RfStep X G a) (hb : RfStep X G b) :
    RfStep X G (if c then a else b) := by
  split
  · exact ha
  · exact hb

theorem optRf_forIn {α β : Type} {init : Option (Bool × Stepping) × β} {l : List α}
    {f : α → Option (Bool × Stepping) × β → Id (ForInStep (Option (Bool × Stepping) × β))}
    (h0 : OptRf X G init.1) (hf : ∀ a ∈ l, ∀ y : Option (Bool × Stepping) × β, OptRf X G y.1 → OptRfStep X G (f a y)) :
    OptRf X G (Id.run (forIn l init f)).1 := by
  induction l generalizing init with
  | nil => exact h0
  | cons a l ih =>
    rw [List.forIn_cons]
    have h1 := hf a List.mem_cons_self init h0
    generalize f a init = m at h1 ⊢
    cases m with
    | yield y => exact ih h1 fun b hb => hf b (List.mem_cons_of_mem _ hb)
    | done y => exact h1

theorem rfP_bind_early {β : Type} {m : Id (Option (Bool × Stepping) × β)}
    {k : Option (Bool × Stepping) × β → Id (Bool × Stepping)}
    (hm : OptRf X G (Id.run m).1) (hk : ∀ y : Option (Bool × Stepping) × β, OptRf X G y.1 → RfP X G (k y)) :
    RfP X G (m >>= k : Id (Bool × Stepping)) := hk _ hm

theorem optRfStep_done {β : Type} {b : Bool} {x : Stepping} {c : β} (h : Rf X G x) :
    OptRfStep X G (pure (ForInStep.done (some (b, x), c)) : Id _) := by
  intro r hr
  cases hr
  exact h

theorem optRfStep_yield_none {β : Type} {c : β} : OptRfStep X G (pure (ForInStep.yield (none, c)) : Id _) := by
  intro r hr
  cases hr

theorem optRfStep_yield_same {β : Type} {o : Option (Bool × Stepping)} {c : β} (h : OptRf X G o) :
    OptRfStep X G (pure (ForInStep.yield (o, c)) : Id _) := h

theorem optRf_some {o : Option (Bool × Stepping)} {r : Bool × Stepping} (h : OptRf X G o) (hr : o = some r) :
    RfP X G (pure r : Id (Bool × Stepping)) := h r hr

theorem optRf_none : OptRf X G none := by
  intro r hr
  cases hr

theorem rf_emit' {st : Stepping} {f : Effect} (h : Rf X G st) : Rf X G (emit st f).2 := rf_emit h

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
  if pred == some ``Workflow.OptRf then
    evalTactic (← `(tactic| first | exact optRf_none | apply optRf_forIn))
    return
  if pred == some ``Workflow.RfStepM then
    let y := x.appArg!
    match y.getAppFn.constName? with
    | some ``ForInStep.done =>
      evalTactic (← `(tactic| first | apply rfStepM_done_var; assumption | apply rfStepM_done))
    | some ``ForInStep.yield =>
      evalTactic (← `(tactic| first | apply rfStepM_yield_var; assumption | apply rfStepM_yield))
    | _ => evalTactic (← `(tactic| split))
    return
  if pred == some ``Workflow.OptRfStep then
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
      if pred == some ``Workflow.Rf then `(tactic| first | apply rf_ite | split)
      else if pred == some ``Workflow.RfP then `(tactic| first | apply rfP_ite | split)
      else if pred == some ``Workflow.RfStep then `(tactic| first | apply rfStep_ite | split)
      else `(tactic| split)
    | some ``dite => `(tactic| split)
    | some c =>
      if isMatcherCore env c then `(tactic| split)
      else if c == ``Bind.bind then
        if pred == some ``Workflow.RfP then `(tactic| first | apply rfP_bind | apply rfP_bind_early)
        else if pred == some ``Workflow.RfStep then `(tactic| apply rfStep_bind)
        else `(tactic| first | apply rf_bind | apply rf_bind_fst)
      else if c == ``ForIn.forIn then `(tactic| apply rf_forIn)
      else if c == ``Prod.fst then
        if x.appArg!.isFVar then `(tactic| assumption)
        else if x.appArg!.isAppOf ``Prod.mk then `(tactic| dsimp only)
        else `(tactic| apply rf_forIn_fst)
      else if c == ``Id.run then
        if pred == some ``Workflow.RfP then `(tactic| apply rfP_run) else `(tactic| apply rf_run)
      else if c == ``Pure.pure then
        if pred == some ``Workflow.RfStep then
          match x.appArg!.getAppFn.constName? with
          | some ``ForInStep.yield => `(tactic| apply rfStep_yield)
          | _ => `(tactic| apply rfStep_done)
        else if pred == some ``Workflow.RfP then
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
          let lemma := mkIdent (Name.str `Workflow.Rf c'.componentsRev.head!.toString)
          `(tactic| apply $lemma)
        | none => throwError "rf_step: no step for {x}"
      else if c == ``Workflow.Stepping.mk then `(tactic| apply rf_update)
      else do
        let lemma := mkIdent (Name.str `Workflow.Rf c.componentsRev.head!.toString)
        `(tactic| apply $lemma)
    | none => throwError "rf_step: no step for {x}" : TacticM (TSyntax `tactic))
  evalTactic t

/-! ## Every function of the step keeps the frame -/

theorem Rf.tellEnded {st : Stepping} {n : Notice} (h : Rf X G st) : Rf X G (tellEnded st n) := by
  unfold Workflow.tellEnded
  split
  · exact rf_emit h
  · exact h

theorem Rf.owe {st : Stepping} {k : EffectKind} {o : Owe} (h : Rf X G st) : Rf X G (owe st k o) := by
  ok_unfold [Workflow.owe]
  repeat' rf_step

theorem Rf.mootOwed {st : Stepping} {m : Owed → Bool} {by_ : Core.Withdrawal} (h : Rf X G st) :
    Rf X G (mootOwed st m by_) := by
  ok_unfold [Workflow.mootOwed]
  repeat' rf_step

theorem Rf.leftFrom {st : Stepping} {t : Task} {d : Int64} (h : Rf X G st) : Rf X G (leftFrom st t d) := by
  unfold Workflow.leftFrom
  split
  · exact Rf.mootOwed h
  · exact h

theorem Rf.closeOwed {st : Stepping} {m : Owed → Bool} {outcome : String} (h : Rf X G st) :
    Rf X G (closeOwed st m outcome) := by
  ok_unfold [Workflow.closeOwed]
  repeat' rf_step

theorem Rf.forgetRunningAgent {st : Stepping} {task : String} (h : Rf X G st) : Rf X G (forgetRunningAgent st task) := by
  rw [forgetRunningAgent_spec]
  exact h

theorem Rf.clearSignOff {st : Stepping} {t : Task} (h : Rf X G st) : Rf X G (clearSignOff st t) := by
  rw [clearSignOff_s]
  exact h

theorem Rf.rememberRunningAgent {st : Stepping} {t : Task} {step : LineStep} {claim : String} (h : Rf X G st) :
    Rf X G (rememberRunningAgent st t step claim) := by
  rw [rememberRunningAgent_spec]
  exact h

theorem Rf.rememberHeldRetroAgent {st : Stepping} {task : String} (h : Rf X G st) :
    Rf X G (rememberHeldRetroAgent st task) := by
  obtain ⟨ra, hr⟩ := rememberHeldRetroAgent_eq st task
  rw [hr]
  exact h

theorem Rf.setAgentWaitFailure {st : Stepping} {episode : Core.EffectID} {failed : FailedInput} (h : Rf X G st) :
    Rf X G (setAgentWaitFailure st episode failed) := by
  obtain ⟨ws, hr⟩ := setAgentWaitFailure_eq st episode failed
  rw [hr]
  exact h

theorem Rf.removeAgentWait {st : Stepping} {i : Nat} (h : Rf X G st) : Rf X G (removeAgentWait st i) := h

theorem Rf.mootAgentWait {st : Stepping} {i : Nat} {by_ : Core.Withdrawal} (h : Rf X G st) :
    Rf X G (mootAgentWait st i by_) := by
  unfold Workflow.mootAgentWait Workflow.removeAgentWait emit
  exact h

theorem Rf.mootAgentTask {st : Stepping} {task : String} {by_ : Core.Withdrawal} (h : Rf X G st) :
    Rf X G (mootAgentTask st task by_) := by
  ok_unfold [Workflow.mootAgentTask, Workflow.withdrawAgentWaits]
  repeat' rf_step

theorem Rf.waitAgent {st : Stepping} {t : Task} {step : LineStep} {start : Owe} {since : Core.Time} (h : Rf X G st) :
    Rf X G (waitAgent st t step start since) := by
  ok_unfold [Workflow.waitAgent]
  repeat' rf_step

theorem Rf.spend {st : Stepping} {r : Report} (h : Rf X G st) : Rf X G (spend st r) := h

theorem Rf.tellPullRequestAtAnotherHead {st : Stepping} {t : Task} {row : Row} {pr : PullRequest} (h : Rf X G st) :
    Rf X G (tellPullRequestAtAnotherHead st t row pr) := by
  ok_unfold [Workflow.tellPullRequestAtAnotherHead]
  repeat' rf_step

theorem Rf.tellInputHead {st : Stepping} {input source verdict head : String} (h : Rf X G st) :
    Rf X G (tellInputHead st input source verdict head) := by
  ok_unfold [Workflow.tellInputHead]
  repeat' rf_step

theorem Rf.queueAttestationRead {st : Stepping} {s' : State} {t : Task} (h : Rf X G st) :
    Rf X G (queueAttestationRead st s' t) := by
  ok_unfold [Workflow.queueAttestationRead]
  repeat' rf_step

theorem Rf.readForward {st : Stepping} {t : Task} {head : String} (h : Rf X G st) :
    Rf X G (readForward st t head) := by
  ok_unfold [Workflow.readForward]
  repeat' rf_step

theorem Rf.keepAttestations {st : Stepping} {ti : Nat} {r : Report} {kept : List Attestation} (h : Rf X G st) :
    Rf X G (keepAttestations st ti r kept) := by
  ok_unfold [Workflow.keepAttestations]
  repeat' rf_step

theorem Rf.tellLateReview {st : Stepping} {ti : Nat} {entry : Int64} {c : Handoff} {row : Row} (h : Rf X G st) :
    Rf X G (tellLateReview st ti entry c row) := by
  ok_unfold [Workflow.tellLateReview]
  repeat' rf_step

theorem Rf.waitAttestation {st : Stepping} {ti : Nat} (h : Rf X G st) : Rf X G (waitAttestation st ti) := by
  ok_unfold [Workflow.waitAttestation]
  repeat' rf_step

theorem Rf.mergerCompleted {st : Stepping} {r : Report} {entry : Run} (h : Rf X G st) :
    Rf X G (mergerCompleted st r entry) := by
  ok_unfold [Workflow.mergerCompleted]
  repeat' rf_step

theorem Rf.holdRetro {st : Stepping} {ti : Nat} {t : Task} {hold : RetroHold} {n : Notice} (h : Rf X G st) :
    Rf X G (holdRetro st ti t hold n) := by
  ok_unfold [Workflow.holdRetro]
  repeat' rf_step

theorem Rf.awaitChildren {st : Stepping} {ti : Nat} {t : Task} {mb : Bool} {c : Handoff} {n : Notice}
    {reason : String} (h : Rf X G st) : Rf X G (awaitChildren st ti t mb c n reason) := by
  ok_unfold [Workflow.awaitChildren]
  repeat' rf_step

theorem Rf.holdsStart {st : Stepping} {t : Task} {mb : Bool} {c : Handoff} {n : Notice} {reason : String}
    (h : Rf X G st) : Rf X G (holdsStart st t mb c n reason).2 := by
  show RfP X G _
  ok_unfold [Workflow.holdsStart]
  repeat' rf_step

theorem Rf.tellStuckMergeState {st : Stepping} {t : Task} {row : Row} {r : Round} {by_ : String} (h : Rf X G st) :
    Rf X G (tellStuckMergeState st t row r by_) := by
  ok_unfold [Workflow.tellStuckMergeState]
  repeat' rf_step

theorem Rf.tellReviewerOnce {st : Stepping} {t : Task} {row : Row} {other : Nat} {kind : String} {prompt : Bool}
    {words : String → String → String} (h : Rf X G st) : Rf X G (tellReviewerOnce st t row other kind prompt words) := by
  by_cases hp : prompt = true
  all_goals ok_unfold [Workflow.tellReviewerOnce, hp, eq_self_iff_true]
  all_goals repeat' rf_step

theorem Rf.tellClarification {st : Stepping} {t : Task} {row : Row} {inputs : List String} (h : Rf X G st) :
    Rf X G (tellClarification st t row inputs) := by
  ok_unfold [Workflow.tellClarification]
  repeat' rf_step

theorem Rf.openRound {st : Stepping} {ti : Nat} (h : Rf X G st) : Rf X G (openRound st ti) := by
  ok_unfold [Workflow.openRound]
  repeat' rf_step

theorem Rf.stuckRound {st : Stepping} {t : Task} {row : Row} {r : Round} {by_ : String} (h : Rf X G st) :
    Rf X G (stuckRound st t row r by_) := by
  ok_unfold [Workflow.stuckRound]
  repeat' rf_step

theorem Rf.tellRejection {st : Stepping} {t : Task} {row : Row} {other : Nat} {by_ : String} (h : Rf X G st) :
    Rf X G (tellRejection st t row other by_) := by
  unfold Workflow.tellRejection
  split
  · split
    · split
      · exact Rf.tellClarification h
      · exact h
    · exact Rf.tellReviewerOnce h
  · exact h

theorem Rf.tellStuck {st : Stepping} {t : Task} {row : Row} {r : Round} {by_ : String} (h : Rf X G st) :
    Rf X G (tellStuck st t row r by_) := by
  unfold Workflow.tellStuck
  split
  · exact Rf.tellStuckMergeState h
  · exact Rf.stuckRound h

theorem Rf.tellDeferredReviewExpired {st : Stepping} {t : Task} {row : Row} {at' : Core.Time} (h : Rf X G st) :
    Rf X G (tellDeferredReviewExpired st t row at') := by
  unfold Workflow.tellDeferredReviewExpired
  split
  · exact Rf.tellStuck h
  · exact h

theorem Rf.approveAttestation {st : Stepping} {t : Task} {row : Row} (h : Rf X G st) :
    Rf X G (approveAttestation st t row).2 := by
  show RfP X G _
  ok_unfold [Workflow.approveAttestation]
  repeat' rf_step

theorem Rf.rejectedAttestation {st : Stepping} {t : Task} {row : Row} (h : Rf X G st) :
    Rf X G (rejectedAttestation st t row).2 := by
  show RfP X G _
  ok_unfold [Workflow.rejectedAttestation]
  repeat' rf_step

theorem Rf.finishPass {st : Stepping} (h : Rf X G st) : Rf X G (finishPass st) := by
  ok_unfold [Workflow.finishPass]
  repeat' rf_step

theorem Rf.finishRounds {st : Stepping} : ∀ {n : Nat}, Rf X G st → Rf X G (finishRounds n st)
  | 0, h => h
  | n + 1, h => by
    unfold Workflow.finishRounds
    dsimp only
    split
    · exact Rf.finishPass h
    · exact Rf.finishRounds (Rf.finishPass h)

theorem Rf.finishAttested {st : Stepping} (h : Rf X G st) : Rf X G (finishAttested st) := Rf.finishRounds h

theorem Rf.mergeAttested {st : Stepping} {ti : Nat} (h : Rf X G st) : Rf X G (mergeAttested st ti).2 := by
  show RfP X G _
  ok_unfold [Workflow.mergeAttested]
  repeat' rf_step

theorem Rf.passAttested {st : Stepping} {ti : Nat} (h : Rf X G st) : Rf X G (passAttested st ti).2 := by
  show RfP X G _
  ok_unfold [Workflow.passAttested]
  repeat' rf_step

theorem Rf.clearRejoinedRound {st : Stepping} {t : Task} {place : Int64} {step : LineStep} (h : Rf X G st) :
    Rf X G (clearRejoinedRound st t place step) := by
  obtain ⟨rows, linked, hr⟩ := clearRejoinedRound_frame st t place step
  rw [hr]; exact h

theorem Rf.waitVerifying {st : Stepping} {ti : Nat} (h : Rf X G st) : Rf X G (waitVerifying st ti) := by
  ok_unfold [Workflow.waitVerifying]
  repeat' rf_step

theorem Rf.rejoinAttester {st : Stepping} {ti : Nat} {c : Bool} (h : Rf X G st) : Rf X G (rejoinAttester st ti c) := by
  ok_unfold [Workflow.rejoinAttester]
  repeat' rf_step

theorem Rf.takeMerge {st : Stepping} {t : Task} {line : LineStep} {claim : String} {n : Notice}
    (h : Rf X G st) : Rf X G (takeMerge st t line claim n) := by
  ok_unfold [Workflow.takeMerge]
  repeat' rf_step

theorem Rf.enterReady {st : Stepping} {t : Task} {step : LineStep} {claim reason : String} {mb fromAgent : Bool}
    {c : Handoff} {n : Notice} {failed : FailedInput} {fresh : Bool} (h : Rf X G st) :
    Rf X G (enterReady st t step claim mb c reason n fromAgent failed fresh) := by
  ok_unfold [Workflow.enterReady]
  repeat' rf_step

/-- S3: telling the merger emits a role message and writes the approval's told mark. -/
theorem Rf.tellMerger {st : Stepping} {ti : Nat} (h : Rf X G st) : Rf X G (tellMerger st ti) := by
  ok_unfold [Workflow.tellMerger]
  repeat' rf_step

theorem Rf.holdRerun {st : Stepping} {view : Task} {step : LineStep} {claim reason : String} (h : Rf X G st) :
    Rf X G (holdRerun st view step claim reason) := by
  ok_unfold [Workflow.holdRerun]
  repeat' rf_step

theorem Rf.rerunStart {st : Stepping} {view : Task} {step : LineStep} {claim reason : String} (h : Rf X G st) :
    Rf X G (rerunStart st view step claim reason) := by
  ok_unfold [Workflow.rerunStart]
  repeat' rf_step

theorem Rf.oweRerun {st : Stepping} {ti : Nat} {why : String} (h : Rf X G st) : Rf X G (oweRerun st ti why) := by
  ok_unfold [Workflow.oweRerun]
  repeat' rf_step

theorem Rf.afterEntry {st : Stepping} {t : Task} {step : LineStep} (h : Rf X G st) : Rf X G (afterEntry st t step) := by
  ok_unfold [Workflow.afterEntry]
  repeat' rf_step

theorem Rf.enter {st : Stepping} {t : Task} {mb : Bool} {c : Handoff} {reason : String} {n : Notice}
    {fresh : Bool} (h : Rf X G st) : Rf X G (enter st t mb c reason n fresh) := by
  ok_unfold [Workflow.enter]
  repeat' rf_step

/-- A lost worker's point writes the lost workers alone. -/
theorem Rf.keepLost {st : Stepping} {l : Option LostWorker} (h : Rf X G st) : Rf X G (keepLost st l) := by
  obtain ⟨lw, hk⟩ := S6Judge.keepLost_eq st l
  rw [hk]
  exact h

theorem Rf.moveOnWithApproval {st : Stepping} {ti : Nat} {c : Handoff} {n : Notice} {w : StepRecord}
    {head : String} {pull : Int64} (h : Rf X G st) : Rf X G (moveOnWithApproval st ti c n w head pull) := by
  ok_unfold [Workflow.moveOnWithApproval]
  repeat' rf_step

theorem Rf.moveOn {st : Stepping} {ti : Nat} {c : Handoff} {n : Notice} {w : StepRecord} (h : Rf X G st) :
    Rf X G (moveOn st ti c n w) := Rf.moveOnWithApproval h

theorem Rf.acceptedMove {st : Stepping} {p : Phase} {t : Task} {n : Nat} (h : Rf X G st) :
    Rf X G (acceptedMove p t n st) := by
  unfold Rf
  rw [acceptedMove_s]
  exact h

theorem Rf.returnInput {st : Stepping} {id : String} {place : Int64} {why : FailedInput} {c : Handoff}
    (h : Rf X G st) : Rf X G (returnInput st id place why c) := by
  ok_unfold [Workflow.returnInput]
  repeat' rf_step

theorem Rf.returnInputs {st : Stepping} {ids : List String} {base : FailedInput} {c : Handoff}
    (h : Rf X G st) : Rf X G (returnInputs st ids base c) := by
  ok_unfold [Workflow.returnInputs]
  repeat' rf_step

/-- The hold of the inputs while a task verifies holds one task at a time (`waitVerifying`). -/
theorem Rf.holdInputs {st : Stepping} {ids : List String} (h : Rf X G st) : Rf X G (Workflow.holdInputs st ids) := by
  induction ids generalizing st with
  | nil => exact h
  | cons id ids ih =>
    unfold Workflow.holdInputs
    exact ih (by split <;> first | exact h | exact Rf.waitVerifying h)

theorem Rf.returnAttested {st : Stepping} {ti : Nat} {c : Handoff} (h : Rf X G st) :
    Rf X G (returnAttested st ti c).2 := by
  show RfP X G _
  ok_unfold [Workflow.returnAttested]
  repeat' rf_step

theorem Rf.returnWork {st : Stepping} {ti : Nat} {rt : Int64} {c : Handoff} {reason : String}
    {n : Notice} {w : StepRecord} (h : Rf X G st) : Rf X G (returnWork st ti rt c reason n w) := by
  ok_unfold [Workflow.returnWork]
  repeat' rf_step

theorem Rf.clearReruns {st : Stepping} {ti : Nat} (h : Rf X G st) : Rf X G (clearReruns st ti) := h

/-- The task's round obligation cleared (`clearRound`) writes a task only. -/
theorem Rf.clearRound {st : Stepping} {ti : Nat} (h : Rf X G st) : Rf X G (clearRound st ti).2 := by
  unfold Workflow.clearRound
  split <;> exact h

/-- The round obligation ended (`endRound`) writes a moot and the task's `round`. -/
theorem Rf.endRound {st : Stepping} {ti : Nat} (h : Rf X G st) : Rf X G (endRound st ti) := by
  unfold Workflow.endRound
  dsimp only
  split
  · exact ⟨h.1, h.2⟩
  · exact h

theorem Rf.rerunPassed {st : Stepping} {ti : Nat} {place : Int64} {w : StepRecord} (h : Rf X G st) :
    Rf X G (rerunPassed st ti place w) := by
  ok_unfold [Workflow.rerunPassed]
  repeat' rf_step

theorem Rf.roundOpens {st : Stepping} {ti : Nat} {by_ : String} (h : Rf X G st) :
    Rf X G (roundOpens st ti by_) := by
  unfold Workflow.roundOpens
  split
  · exact Rf.openRound h
  · exact h

theorem Rf.endHold {st : Stepping} {ti : Nat} {reason : String} {w : StepRecord} (h : Rf X G st) :
    Rf X G (endHold st ti reason w) := by
  ok_unfold [Workflow.endHold]
  repeat' rf_step

theorem Rf.applyOnMain {st : Stepping} {at' : Core.Time} {ti : Nat} {c : Handoff} {n : Notice} {w : StepRecord}
    {head : String} (h : Rf X G st) : Rf X G (applyOnMain st at' ti c n w head) := by
  ok_unfold [Workflow.applyOnMain]
  repeat' rf_step

theorem Rf.settleRound {st : Stepping} {ti : Nat} {row : Row} {by_ : String} {at' : Core.Time} {c : Handoff}
    {n : Notice} {w : StepRecord} {back : Int64} (h : Rf X G st) :
    Rf X G (settleRound st ti row by_ at' c n w back) := by
  ok_unfold [Workflow.settleRound]
  repeat' rf_step

/-! ### S3's pull request event: the review, the change, and the round after them -/

theorem Rf.withdrawAgentWaits {st : Stepping} {which : AgentWaiter → Bool} {by_ : Core.Withdrawal} (h : Rf X G st) :
    Rf X G (withdrawAgentWaits st which by_) := by
  ok_unfold [Workflow.withdrawAgentWaits]
  repeat' rf_step

theorem Rf.supersedeReruns {st : Stepping} {t : Task} (h : Rf X G st) : Rf X G (supersedeReruns st t) := by
  ok_unfold [Workflow.supersedeReruns]
  repeat' rf_step

theorem Rf.rerunAgain {st : Stepping} {ti : Nat} {why : String} {stale : List Int64} {newCommit : Bool}
    (h : Rf X G st) : Rf X G (rerunAgain st ti why stale newCommit) := by
  ok_unfold [Workflow.rerunAgain]
  repeat' rf_step

theorem Rf.resetApproval {st : Stepping} {ti : Nat} {why : String} {stale : List Int64} {newCommit : Bool}
    (h : Rf X G st) : Rf X G (resetApproval st ti why stale newCommit) := by
  ok_unfold [Workflow.resetApproval]
  repeat' rf_step

theorem Rf.resetOn {st : Stepping} {ti : Nat} {o : OwnEvent} (h : Rf X G st) : Rf X G (resetOn st ti o) := by
  ok_unfold [Workflow.resetOn]
  repeat' rf_step

theorem Rf.startApproval {st : Stepping} {d : ReviewDecision} {rv : Review} (h : Rf X G st) :
    Rf X G (startApproval st d rv) := by
  ok_unfold [Workflow.startApproval]
  repeat' rf_step

theorem Rf.decideEach {st : Stepping} {t : Task} {rv : Review} {d : ReviewDecision} {own : Bool} {li : Nat}
    {linked : Bool} {entry : Run} (h : Rf X G st) : Rf X G (decideEach st t rv d own li linked entry) := by
  ok_unfold [Workflow.decideEach]
  repeat' rf_step

theorem Rf.reviewOn {st : Stepping} {ti : Nat} {rv : Review} (h : Rf X G st) : Rf X G (reviewOn st ti rv) := by
  ok_unfold [Workflow.reviewOn]
  repeat' rf_step

theorem Rf.changeOn {st : Stepping} {ti : Nat} {p : PullRequestEvent} (h : Rf X G st) : Rf X G (changeOn st ti p) := by
  ok_unfold [Workflow.changeOn]
  repeat' rf_step

theorem Rf.roundAfter {st : Stepping} {ti : Nat} {by_ : String} (h : Rf X G st) : Rf X G (roundAfter st ti by_) := by
  ok_unfold [Workflow.roundAfter]
  repeat' rf_step

theorem Rf.settlePass {st : Stepping} (h : Rf X G st) : Rf X G (settlePass st) := by
  ok_unfold [Workflow.settlePass]
  repeat' rf_step

/-- The owner's sign-offs move tasks on through `moveOn` and write no open run (INFRA-6532 S4). -/
theorem Rf.settleSignOffs {st : Stepping} (h : Rf X G st) : Rf X G (settleSignOffs st) :=
  SignOffRest.settleSignOffs_of (Rf X G) (fun _ _ _ _ _ _ _ _ hK => Rf.acceptedMove (Rf.moveOn hK)) st h

/-- The settle of the attestations, its round (the sign-off pass, then the attestation pass) repeated until a round
changes nothing, opens no run, as each pass. -/
theorem Rf.settleAttestations {st : Stepping} (h : Rf X G st) : Rf X G (settleAttestations st) :=
  SettleRepeat.settle_inv_of (Rf X G) (fun _ hx => Rf.settlePass hx) (fun _ hx => Rf.settleSignOffs hx) st h

/-- The run end keeps only runs of its input: the runs it finds over leave `OpenRuns` (`RunsEnded`). -/
theorem Rf.endOverRuns {st : Stepping} {p : Option StartPlace} (h : Rf X G st) : Rf X G (endOverRuns st p) := by
  have hB := SettleRules.runsEnded_endOverRuns st p
  unfold SettleRules.RunsEnded at hB
  rw [hB]
  exact ⟨List.filter_sublist.trans h.1, h.2⟩

theorem Rf.releaseHeldRetro {st : Stepping} (h : Rf X G st) : Rf X G (releaseHeldRetro st) := by
  ok_unfold [Workflow.releaseHeldRetro, Std.Legacy.Range.forIn_eq_forIn_range']
  repeat' rf_step

theorem Rf.joinCarried {st : Stepping} (h : Rf X G st) : Rf X G (joinCarried st) := by
  ok_unfold [Workflow.joinCarried, Std.Legacy.Range.forIn_eq_forIn_range']
  repeat' rf_step

theorem Rf.releaseVerifying {st : Stepping} (h : Rf X G st) : Rf X G (releaseVerifying st) := by
  ok_unfold [Workflow.releaseVerifying, Std.Legacy.Range.forIn_eq_forIn_range']
  repeat' rf_step

/-- The settle's last pass returns tasks through `returnInput` and rejoins them through `rejoinAttester`, and writes
no open run. -/
theorem Rf.returnLacking {st : Stepping} (h : Rf X G st) : Rf X G (returnLacking st) := by
  rw [returnLacking_eq]
  split
  · exact h
  · refine rf_run (rf_forIn h fun t _ y hy => rfStep_yield ?_)
    unfold lackingStep
    split
    · split
      · exact Rf.waitVerifying hy
      · rw [← returnInput_moved]
        exact Rf.returnInput hy
    · split
      · exact Rf.rejoinAttester hy
      · split
        · exact Rf.readForward hy
        · exact hy

/-! ## Every event -/

/-- The output of a step keeps only open runs of `s`, at `s`'s generation. -/
def RunsKept (s : State) (out : State × List Effect) : Prop :=
  out.1.openRuns.Sublist s.openRuns ∧ out.1.generation = s.generation

theorem runsKept_of {s : State} {st : Stepping} (h : Rf s.openRuns s.generation st) : RunsKept s (st.s, st.effects) := h

theorem runsKept_refuse {s : State} {st : Stepping} {status : Int64} {code w : String} {unspent : Bool}
    (h : Rf s.openRuns s.generation st) : RunsKept s (refuse st status code w unspent) := by
  unfold refuse emit
  exact h

theorem runsKept_same (s : State) : RunsKept s (s, []) := ⟨List.Sublist.refl _, rfl⟩

theorem Reach.rf {s : State} {t : Core.Time} {r : Report} {st : Stepping} (h : Reach s t r st) :
    Rf s.openRuns s.generation st := by
  induction h with
  | base row h =>
    subst h
    unfold takenWith
    exact Rf.closeOwed ⟨List.Sublist.refl _, rfl⟩
  | keep _ _ _ ih => exact Rf.keepAttestations ih
  | merger _ _ ih => exact Rf.mergerCompleted ih
  | plain f _ _ ih => exact rf_emit ih
  | rows _ _ ih => exact ih
  | moveOn _ _ _ _ _ ih => exact Rf.moveOn ih
  | returnWork _ _ _ _ _ _ _ ih => exact Rf.returnWork ih
  | settleRound => exact Rf.settleRound (by assumption)
  | clearRound _ _ ih => exact Rf.clearRound ih
  | rerunPassed _ _ _ _ ih => exact Rf.rerunPassed ih
  | clearReruns _ _ ih => exact Rf.clearReruns ih
  | endRound _ _ ih => exact Rf.endRound ih
  | lateReview _ _ _ _ _ ih => exact Rf.tellLateReview ih
  | pullRequest _ _ _ _ ih => exact Rf.tellPullRequestAtAnotherHead ih
  | ite _ _ iha ihb => exact rf_ite iha ihb

/-- Every path of a report keeps only the input's open runs: a refusal writes none, a late report behind its role's
entry owes again, and a taken report moves and settles its attestations. -/
theorem report_runsKept (s : State) (t : Core.Time) (r : Report) : RunsKept s (report s t r) := by
  have h0 : Rf s.openRuns s.generation { s, effects := [], «at» := t } := rf_init s t
  rcases report_cases s r with h | h | h | h | h | h | h | h | h | ⟨hJ, hRL⟩ | h
  · rw [report_invalidReturnTo h]; exact runsKept_refuse h0
  · rw [report_noRun h]
    unfold servesNoRun
    simp only [Id.run_pure, Id.run_bind]
    split
    · exact runsKept_refuse h0
    · split
      · exact runsKept_refuse h0
      · exact runsKept_refuse h0
  · obtain ⟨w, hw⟩ := report_stale (t := t) h
    rw [hw]; exact runsKept_refuse (Rf.spend h0)
  · obtain ⟨code, w, hw⟩ := report_noTask (t := t) h
    rw [hw]; exact runsKept_refuse (Rf.spend h0)
  · obtain ⟨w, hw⟩ := report_author (t := t) h
    rw [hw]; exact runsKept_refuse h0
  · obtain ⟨w, hw⟩ := report_superseded (t := t) h
    rw [hw]; exact runsKept_refuse h0
  · obtain ⟨code, w, hw⟩ := report_ahead (t := t) h
    rw [hw]; exact runsKept_refuse h0
  · obtain ⟨w, hw⟩ := report_behind (t := t) h
    rw [hw]
    exact runsKept_refuse (rf_ite (rf_ite (rf_emit h0) (Rf.owe h0)) h0)
  · obtain ⟨w, hw⟩ := report_stalePlace (t := t) h
    rw [hw]; exact runsKept_refuse h0
  · rcases report_later hJ hRL with ⟨code, w, hw⟩ | ⟨status, code, w, hw⟩
    · rw [hw]; exact runsKept_refuse (Rf.spend h0)
    · rw [hw]; exact runsKept_refuse h0
  · obtain ⟨st, hR, hout⟩ := report_taken (t := t) h
    rcases hout with hout | ⟨f, -, hout⟩
    · rw [hout]
      exact runsKept_of (Rf.settleAttestations hR.rf)
    · rw [hout]
      exact runsKept_of (rf_emit (Rf.settleAttestations hR.rf))

/-- A stepping whose open runs and generation are the input's keeps the frame. -/
theorem rf_of_fields {s : State} {st : Stepping} (hr : st.s.openRuns = s.openRuns) (hg : st.s.generation = s.generation) :
    Rf s.openRuns s.generation st :=
  ⟨hr ▸ List.Sublist.refl _, hg⟩

set_option maxHeartbeats 2000000 in
/-- The implementing gate's pull request event writes the pull request and the move time, and moves, tells the merger,
ends a hold or applies the task's step as work on main. The stepping it starts from is generalized before the split, as
`good_pullRequestEvent` (`C5.lean`) does, so that `split` stays within `simp`'s step limit. -/
theorem pullRequestEvent_runsKept (s : State) (t : Core.Time) (p : PullRequestEvent) :
    RunsKept s (pullRequestEvent s t p) := by
<<<<<<< HEAD
  unfold pullRequestEvent
  simp (config := { zeta := false, zetaHave := false }) only [↓zetaData, ↓pairMatch, ite_app, ite_app2, Id.run_pure,
    Id.run_bind, id_pure, id_run]
  generalize hst : ({ s := { s with pullRequest := gatePull s.pullRequest p }, effects := [], «at» := t } :
    Stepping) = st0
  repeat' split
  all_goals subst hst
  all_goals first
    | exact runsKept_same s
    | exact ⟨List.Sublist.refl _, rfl⟩
    | (apply runsKept_of
       repeat' (first
         | exact rf_of_fields (by with_reducible rfl) (by with_reducible rfl)
         | rf_step))

/-- S3's widened pull request event: the review or the change, then the round after it, which a passed task on main
skips (`roundEvent`'s guard, LEGION 2026-12-17 22:52Z). -/
theorem roundEvent_runsKept (s : State) (t : Core.Time) (p : PullRequestEvent) : RunsKept s (roundEvent s t p) := by
  have h0 : Rf s.openRuns s.generation { s, effects := [], «at» := t } := rf_init s t
  unfold roundEvent
||||||| merged common ancestors
  have h0 : Rf s.openRuns s.generation { s, effects := [], «at» := t } := rf_init s t
  unfold pullRequestEvent
=======
  have h0 : Rf s.openRuns s.generation { s, effects := [], «at» := t } := rf_init s t
  ok_unfold [Workflow.pullRequestEvent]
>>>>>>> 547127feac86971aed9b1fa7562948293e53745d
  simp only [id_pure, id_run]
  repeat' split
  all_goals first
    | with_reducible exact runsKept_same s
    | with_reducible exact pullRequestEvent_runsKept s t p
    | with_reducible exact runsKept_of (Rf.tellDeferredReviewExpired h0)
    | with_reducible exact runsKept_of (Rf.reviewOn h0)
    | with_reducible exact runsKept_of (Rf.changeOn h0)
    | with_reducible exact runsKept_of (Rf.roundAfter (Rf.reviewOn h0))
    | with_reducible exact runsKept_of (Rf.roundAfter (Rf.changeOn h0))
    | exact runsKept_of (rf_ite (Rf.reviewOn h0) (Rf.changeOn h0))
    | exact runsKept_of (Rf.roundAfter (rf_ite (Rf.reviewOn h0) (Rf.changeOn h0)))

/-- Go's `Step` at a `pull_request` event: the gate's own event, or S3's widened one. -/
theorem pullRequestStep_runsKept (s : State) (t : Core.Time) (p : PullRequestEvent) :
    RunsKept s (pullRequestStep s t p) := by
  unfold pullRequestStep
  split
  · exact pullRequestEvent_runsKept s t p
  · exact roundEvent_runsKept s t p

/-- An output whose state is a stepping's keeps what that stepping keeps. -/
theorem runsKept_fst {s : State} {out : State × List Effect} {st : Stepping} (hout : out.1 = st.s)
    (h : Rf s.openRuns s.generation st) : RunsKept s out := by
  unfold RunsKept
  rw [hout]
  exact h

/-- One pass of a loop over the held starts: what it hands on keeps the frame. -/
macro "rf_pass" : tactic => `(tactic| (
  intro _ _ b hb
  repeat' split
  all_goals dsimp only [Id.run, ForInStep.value]
  all_goals repeat' rf_step))

/-- One start pass keeps the frame: the old start loop of `agentAvailable`, pass by pass. -/
theorem Rf.startPass {st : Stepping} {g : Int64} {p : Option WorkPoint} (h : Rf X G st) :
    Rf X G (startPass st g p) := by
  unfold Workflow.startPass
  simp only [id_bind, id_pure, id_run]
  refine forIn_inv (fun b : Stepping × Nat => Rf X G b.1) h ?_
  rf_pass

/-- The start passes (`startPasses`, LEGION 2026-12-19 11:23:24Z) keep what each pass keeps. -/
theorem Rf.startPasses {st : Stepping} {g : Int64} {p : Option WorkPoint} {n : Nat} (h : Rf X G st) :
    Rf X G (startPasses g p n st) :=
  StartPasses.startPasses_induct (P := Rf X G) g p (fun _ hy => Rf.startPass hy) n st h

theorem agentAvailable_runsKept (s : State) (t : Core.Time) (generation : Int64) (point : Option WorkPoint) :
    RunsKept s (agentAvailable s t generation point) := by
  have h0 : Rf s.openRuns s.generation { s, effects := [], «at» := t } := rf_init s t
  unfold agentAvailable
  split
  · exact runsKept_same s
  · simp only [id_bind, id_pure, id_run]
    split
    · split
      · refine runsKept_fst rfl (forIn_inv (fun b : Stepping × Nat => Rf s.openRuns s.generation b.1) h0 ?_)
        rf_pass
      · refine runsKept_fst rfl
          (Rf.startPasses (forIn_inv (fun b : Stepping × Nat => Rf s.openRuns s.generation b.1) h0 ?_))
        rf_pass
    · split
      · exact runsKept_fst rfl h0
      · exact runsKept_fst rfl (Rf.startPasses h0)

theorem awaitAgent_runsKept (s : State) (t : Core.Time) (start : Owe) : RunsKept s (awaitAgent s t start) := by
  have h0 : Rf s.openRuns s.generation { s, effects := [], «at» := t } := rf_init s t
  rcases AwaitAgentRepeat.awaitAgent_cases s t start with h | ⟨ti, stp, -, -, -, h⟩ | ⟨ti, stp, since, -, -, h⟩ <;>
    rw [h]
  · exact runsKept_same s
  · exact runsKept_of (Rf.enterReady h0)
  · exact runsKept_of (Rf.waitAgent (Rf.forgetRunningAgent (Rf.mootOwed h0)))

theorem settle_runsKept (s : State) (t : Core.Time) : RunsKept s (settle s t) :=
  runsKept_of (Rf.returnLacking (Rows.oweCarriedReruns_induct _ (Rf.joinCarried (Rf.releaseHeldRetro
    (Rf.endOverRuns (Rf.settleAttestations (Rf.releaseVerifying (rf_init s t)))))) (fun _ _ _ hx => Rf.oweRerun hx)))

theorem settleStart_runsKept (s : State) (t : Core.Time) (p : StartPlace) : RunsKept s (settleStart s t p) :=
  runsKept_of (Rf.endOverRuns (rf_init s t))

/-- The owner's sign-off writes no open run: a refusal writes nothing, and otherwise the acceptance's row is written and
the settle of the attestations runs, each of whose rounds runs the sign-off pass. -/
theorem signOff_runsKept (s : State) (t : Core.Time) (task : String) : RunsKept s (signOff s t task) := by
  unfold signOff
  dsimp only
  split
  · exact runsKept_refuse (rf_init s t)
  · exact runsKept_of (Rf.settleAttestations ⟨List.Sublist.refl _, rfl⟩)

theorem Rf.moveBack {st : Stepping} {ti : Nat} {target : Int64} {reason : String} {n : Notice} {w : StepRecord}
    (h : Rf X G st) : Rf X G (moveBack st ti target reason n w) := by
  ok_unfold [Workflow.moveBack]
  repeat' rf_step

theorem backward_runsKept (s : State) (t : Core.Time) (b : Backward) : RunsKept s (backward s t b) := by
  have h0 : Rf s.openRuns s.generation { s, effects := [], «at» := t } := rf_init s t
  unfold backward
  split
  · exact runsKept_refuse h0
  · refine runsKept_of ?_
    unfold applyBackward
    dsimp only
    refine rf_ite (Rf.moveBack ?_) (rf_emit (Rf.moveBack ?_)) <;> split <;> first | exact rf_emit h0 | exact h0

theorem restartOut_runsKept (s : State) (t : Core.Time) (j : Restart) : RunsKept s (restartOut s t j) := by
  have h0 : Rf s.openRuns s.generation { s, effects := [], «at» := t } := rf_init s t
  cases j with
  | refused status code words => exact runsKept_refuse h0
  | nothing => exact runsKept_same s
  | rehold ti start since => exact runsKept_of (Rf.waitAgent (Rf.forgetRunningAgent (Rf.mootOwed h0)))
  | reowe o lost =>
    rw [S6Judge.restartOut_reowe_eq]
    exact runsKept_of (Rf.owe (Rf.keepLost h0))
  | resend o => exact runsKept_of (rf_emit h0)
  | enter ti fresh reason =>
    rw [S6Judge.restartOut_enter_eq]
    exact runsKept_of (Rf.enter h0)
  | stopped o lost limit =>
    rw [S6Judge.restartOut_stopped_eq]
    exact runsKept_of (rf_emit (Rf.keepLost h0))
  | awaitChildren ti reason =>
    rw [S6Judge.restartOut_awaitChildren_eq]
    exact runsKept_of (Rf.awaitChildren h0)

/-- The core's step opens no run: every event leaves a sublist of the input's open runs, at the input's generation.
The one write of `OpenRuns` is the run end's, which drops the runs it finds over. -/
theorem step_runs_sublist (s : State) (e : Event) :
    (step s e).1.openRuns.Sublist s.openRuns ∧ (step s e).1.generation = s.generation := by
  unfold step
  by_cases h1 : (e.kind == EventReport) = true
  · rw [ite_eq_left h1]; exact report_runsKept s e.«at» e.report
  rw [ite_eq_right h1]
  by_cases h2 : (e.kind == EventDelivered) = true
  · rw [ite_eq_left h2]; exact runsKept_of (Rf.closeOwed (rf_init s 0))
  rw [ite_eq_right h2]
  by_cases h3 : (e.kind == EventPullRequest) = true
  · rw [ite_eq_left h3]; exact pullRequestStep_runsKept s e.«at» e.pullRequest
  rw [ite_eq_right h3]
  by_cases h4 : (e.kind == EventAgentAvailable) = true
  · rw [ite_eq_left h4]; exact agentAvailable_runsKept s e.«at» e.agentGeneration none
  rw [ite_eq_right h4]
  by_cases h5 : (e.kind == EventAwaitAgent) = true
  · rw [ite_eq_left h5]; exact awaitAgent_runsKept s e.«at» e.agentStart
  rw [ite_eq_right h5]
  by_cases h6 : (e.kind == EventSettle) = true
  · rw [ite_eq_left h6]; exact settle_runsKept s e.«at»
  rw [ite_eq_right h6]
  by_cases h7 : (e.kind == EventSettleStart) = true
  · rw [ite_eq_left h7]; exact settleStart_runsKept s e.«at» e.starting
  rw [ite_eq_right h7]
  by_cases h8 : (e.kind == EventWorkPoint && e.point.kind == "start") = true
  · rw [if_pos h8]; exact agentAvailable_runsKept s e.«at» s.generation (some e.point)
  rw [if_neg h8]
  by_cases h9 : (e.kind == EventSignOff) = true
  · rw [if_pos h9]; exact signOff_runsKept s e.«at» e.signOffTask
  rw [if_neg h9]
  by_cases h10 : (e.kind == EventBackward) = true
  · rw [if_pos h10]; exact backward_runsKept s e.«at» e.backward
  rw [if_neg h10]
  by_cases h11 : (e.kind == EventRetry) = true
  · rw [if_pos h11]; exact restartOut_runsKept s e.«at» _
  rw [if_neg h11]
  by_cases h12 : (e.kind == EventWorkerLost) = true
  · rw [if_pos h12]; exact restartOut_runsKept s e.«at» _
  rw [if_neg h12]
  exact runsKept_same s

/-- At most one open run per task, place and role after every event of `stepFn`, from every state that meets it. -/
def StepKeepsOpenRunsApart (stepFn : State → Event → State × List Effect) : Prop :=
  ∀ (s : State) (e : Event), OpenRunsApart s → OpenRunsApart (stepFn s e).1

/-- At most one open run per task, place and role after every event, from a state the loader gives (the store's one
open run per place): the core opens none, so no event can put a second beside one. -/
theorem step_keeps_open_runs_apart : StepKeepsOpenRunsApart step :=
  fun s e h => h.sublist (step_runs_sublist s e).1 (step_runs_sublist s e).2

/-- The state a run of events leaves. -/
def runsFrom (s : State) (es : List Event) : State := es.foldl (fun x e => (step x e).1) s

/-- At every state a run of the copy reaches from a state the loader gives, at most one open run per task, place and
role stands. -/
theorem run_keeps_open_runs_apart (s : State) (es : List Event) (h : OpenRunsApart s) : OpenRunsApart (runsFrom s es) := by
  induction es generalizing s with
  | nil => exact h
  | cons e es ih => exact ih (step s e).1 (step_keeps_open_runs_apart s e h)

/-- info: 'Workflow.step_runs_sublist' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms step_runs_sublist
/-- info: 'Workflow.step_keeps_open_runs_apart' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms step_keeps_open_runs_apart
/-- info: 'Workflow.run_keeps_open_runs_apart' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms run_keeps_open_runs_apart

end Workflow
