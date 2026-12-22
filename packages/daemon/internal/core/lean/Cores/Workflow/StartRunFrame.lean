import Cores.Workflow.StartOneDecider
import Cores.Workflow.SettleRules
import Cores.Workflow.C5Settle
import Cores.Workflow.SignOffRest

/-!
# The workflow core opens no run: at most one open run per task, place and role over every step

The core's state holds the issue's open runs (`State.openRuns`, which the loader reads from `record.Store.OpenRuns`,
`corerun/workflowcore/settle_inputs.go:29-47`). The run-end pass (`endOverRuns`) and a group's rerun (`endRerunRuns`)
can remove open runs; no rule of the step adds one. A run is opened only by the carrier of an effect the step emits: an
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
    {rows : List Row} {applied : List Applied} {owed : List Owed} {lastEffect : Core.EffectID} {planRoles : List String}
    {outOfWorkflow : Bool} {ownArchitect : String} {childrenWait : ChildrenWait} {childrenWaitedAt : Core.Time}
    {openChildren : List OpenChild} {beneath : List String} {resting : List RestingRoot} {linked : List PullRequest}
    {closeHeld : Bool} {entries : List RoleEntry} {agentWaiters : List AgentWaiter} {runningAgentsKnown : Bool}
    {runningAgents : List AgentOccupant} {treeWaits mergeCannotLand awaitingPerson : Bool} {ownState : String}
    {openStep : StepEntry} {lostWorkers : List LostWorker} {effects : List Effect} {at' : Core.Time}
    {g : Option GroupTake} {cy : List GroupReport} (h : Rf X G x) :
    Rf X G ⟨⟨issue, tree, x.s.generation, owner, lingers, mergerOwed, receipts, attests, evidence, told,
      pullRequest, implementer, movedAt, tasks, runs, rows, applied, owed, lastEffect, planRoles, outOfWorkflow,
      ownArchitect, childrenWait, childrenWaitedAt, openChildren, beneath, resting, linked, closeHeld, entries,
      agentWaiters, runningAgentsKnown, runningAgents, x.s.openRuns, treeWaits, mergeCannotLand, awaitingPerson,
      ownState, openStep, lostWorkers⟩, effects, at', g, cy⟩ :=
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
  ok_unfold [Workflow.mootAgentTask]
  repeat' rf_step

theorem Rf.mootAgentMember {st : Stepping} {task : String} {place : Int64} {by_ : Core.Withdrawal}
    (h : Rf X G st) : Rf X G (mootAgentMember st task place by_) := by
  ok_unfold [Workflow.mootAgentMember, Workflow.mootAgentWaits]
  repeat' rf_step

theorem Rf.waitAgent {st : Stepping} {t : Task} {step : LineStep} {start : Owe} {since : Core.Time} (h : Rf X G st) :
    Rf X G (waitAgent st t step start since) := by
  ok_unfold [Workflow.waitAgent]
  repeat' rf_step

theorem Rf.waitMember {st : Stepping} {t : Task} {place : Int64} {step : LineStep} {start : Owe}
    {since : Core.Time} (h : Rf X G st) : Rf X G (waitMember st t place step start since) := by
  ok_unfold [Workflow.waitMember]
  repeat' rf_step

theorem Rf.spend {st : Stepping} {r : Report} (h : Rf X G st) : Rf X G (spend st r) := h

theorem Rf.tellPullRequestAtAnotherHead {st : Stepping} {t : Task} {c : String} {pr : PullRequest} (h : Rf X G st) :
    Rf X G (tellPullRequestAtAnotherHead st t c pr) := by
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

theorem Rf.awaitChildren {st : Stepping} {ti : Nat} {t : Task} {mb : Bool} {c : Handoff} {r : String} {n : Notice}
    (h : Rf X G st) : Rf X G (awaitChildren st ti t mb c r n) := by
  ok_unfold [Workflow.awaitChildren]
  repeat' rf_step

theorem Rf.holdsStart {st : Stepping} {t : Task} {mb : Bool} {c : Handoff} {r : String} {n : Notice}
    (h : Rf X G st) : Rf X G (holdsStart st t mb c r n).2 := by
  show RfP X G _
  ok_unfold [Workflow.holdsStart]
  repeat' rf_step

theorem Rf.tellStuckMergeState {st : Stepping} {t : Task} {row : Row} {r : Round} (h : Rf X G st) :
    Rf X G (tellStuckMergeState st t row r) := by
  ok_unfold [Workflow.tellStuckMergeState]
  repeat' rf_step

theorem Rf.tellReviewerOnce {st : Stepping} {t : Task} {row : Row} {other : Nat} {kind : String}
    {words : String → String → String} (h : Rf X G st) : Rf X G (tellReviewerOnce st t row other kind words) := by
  ok_unfold [Workflow.tellReviewerOnce]
  repeat' rf_step

theorem Rf.openRound {st : Stepping} {ti : Nat} {w : StepRecord} (h : Rf X G st) : Rf X G (openRound st ti w) := by
  ok_unfold [Workflow.openRound]
  repeat' rf_step

theorem Rf.stuckRound {st : Stepping} {t : Task} {row : Row} {before r : Round} (h : Rf X G st) :
    Rf X G (stuckRound st t row before r) := by
  ok_unfold [Workflow.stuckRound]
  repeat' rf_step

theorem Rf.tellRejection {st : Stepping} {t : Task} {row : Row} {other : Nat} (h : Rf X G st) :
    Rf X G (tellRejection st t row other) := by
  unfold Workflow.tellRejection
  split
  · exact Rf.tellReviewerOnce h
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

theorem Rf.enterReady {st : Stepping} {t : Task} {step : LineStep} {claim reason : String} {mb fromAgent fresh : Bool}
    {c : Handoff} {n : Notice} {failed : FailedInput} (h : Rf X G st) :
    Rf X G (enterReady st t step claim mb c reason n fromAgent failed fresh) := by
  ok_unfold [Workflow.enterReady]
  repeat' rf_step

theorem Rf.enterMember {st : Stepping} {t : Task} {p : Int64} {mb : Bool} {c : Handoff} {reason : String}
    {told : Notice} {fa : Bool} {fd : FailedInput} {fresh : Bool} (h : Rf X G st) :
    Rf X G (enterMember st t p mb c reason told fa fd fresh) := by
  ok_unfold [Workflow.enterMember]
  repeat' rf_step

theorem Rf.enterMembers {t : Task} {mb : Bool} {c : Handoff} {reason : String} {fresh : Bool} :
    ∀ {ps : List Int64} {st : Stepping} {told : Notice},
      Rf X G st → Rf X G (enterMembers st t mb c reason ps told fresh)
  | [], _, _, h => h
  | _ :: _, _, _, h => by
    simp only [Workflow.enterMembers]
    exact Rf.enterMembers (Rf.enterMember h)

theorem Rf.endGroupEntryRuns {st : Stepping} {t : Task} {p : Int64} (h : Rf X G st) :
    Rf X G (endGroupEntryRuns st t p) := by
  refine ⟨?_, ?_⟩
  · exact List.filter_sublist.trans h.1
  · exact (congrArg (fun x : Stepping => x.s.generation) (Rows.endGroupEntryRuns_frame st t p).stepping).trans h.2

theorem Rf.enterGroup {st : Stepping} {t : Task} {mb : Bool} {c : Handoff} {reason : String} {n : Notice} {fresh : Bool}
    (h : Rf X G st) : Rf X G (enterGroup st t mb c reason n fresh) := by
  unfold Workflow.enterGroup
  exact Rf.enterMembers (Rf.mootAgentTask (rf_update (Rf.endGroupEntryRuns h)))

/-- A group's hand-off to its members (`handMembers`): each member's entry (`Rf.enterMember`). -/
theorem Rf.handMembers {ti : Nat} {start : Owe} :
    ∀ (ps : List Int64) (st : Stepping), Rf X G st → Rf X G (handMembers ti start ps st)
  | [], _, h => h
  | _ :: ps, st, h => by
    simp only [Workflow.handMembers]
    split
    · exact Rf.handMembers ps st h
    · exact Rf.handMembers ps _ (Rf.enterMember h)

private theorem scopedRunPass_frame (rs : List OpenRun) (b : Stepping × List OpenRun)
    (f : OpenRun → Stepping × List OpenRun → Id (ForInStep (Stepping × List OpenRun)))
    (hf : ∀ r y, ∃ z : Stepping, z.s.openRuns = y.1.s.openRuns ∧ z.s.generation = y.1.s.generation ∧
      (f r y = pure (.yield (z, y.2)) ∨ f r y = pure (.yield (z, y.2 ++ [r])))) :
    let out := Id.run (forIn rs b f)
    out.2.Sublist (b.2 ++ rs) ∧ out.1.s.openRuns = b.1.s.openRuns ∧ out.1.s.generation = b.1.s.generation := by
  induction rs generalizing b with
  | nil =>
    simp only [List.forIn_nil, Id.run_pure, List.append_nil]
    exact ⟨List.Sublist.refl _, rfl, rfl⟩
  | cons r rs ih =>
    simp only [List.forIn_cons]
    obtain ⟨z, hzo, hzg, h | h⟩ := hf r b
    · rw [h]
      obtain ⟨hs, ho, hg⟩ := ih (z, b.2)
      exact ⟨hs.trans ((List.Sublist.refl b.2).append (List.Sublist.cons r (List.Sublist.refl rs))),
        ho.trans hzo, hg.trans hzg⟩
    · rw [h]
      obtain ⟨hs, ho, hg⟩ := ih (z, b.2 ++ [r])
      exact ⟨by simpa only [List.append_assoc, List.singleton_append] using hs, ho.trans hzo, hg.trans hzg⟩

theorem Rf.endOverRunsScoped {st : Stepping} {p : Option StartPlace} {scope : OpenRun → Bool}
    (h : Rf X G st) : Rf X G (endOverRuns st p scope) := by
  have finish : ∀ (f : OpenRun → Stepping × List OpenRun → Id (ForInStep (Stepping × List OpenRun))),
      (∀ r y, ∃ z : Stepping, z.s.openRuns = y.1.s.openRuns ∧ z.s.generation = y.1.s.generation ∧
        (f r y = pure (.yield (z, y.2)) ∨ f r y = pure (.yield (z, y.2 ++ [r])))) →
      let out := Id.run (forIn st.s.openRuns (st, []) f)
      Rf X G (if (out.2.length != out.1.s.openRuns.length) = true then
        { out.1 with s.openRuns := out.2 } else out.1) := by
    intro f hf
    obtain ⟨hs, ho, hg⟩ := scopedRunPass_frame st.s.openRuns (st, []) f hf
    dsimp only at hs ho hg ⊢
    split
    · exact ⟨hs.trans h.1, hg.trans h.2⟩
    · exact ⟨ho.symm ▸ h.1, hg.trans h.2⟩
  unfold Workflow.endOverRuns
  dsimp only [Id.run, pure, bind]
  refine finish _ ?_
  rintro r ⟨y, kept⟩
  dsimp only
  split
  · exact ⟨y, rfl, rfl, Or.inr rfl⟩
  split
  · exact ⟨y, rfl, rfl, Or.inl rfl⟩
  split
  · refine ⟨_, ?_, ?_, Or.inl rfl⟩ <;> rw [emit_eq, mootOwed_eq]
  · exact ⟨_, rfl, rfl, Or.inl rfl⟩

theorem Rf.clearOwedHandOffWait {st : Stepping} {ti from_ : Nat} (h : Rf X G st) :
    Rf X G (clearOwedHandOffWait st ti from_) := by
  unfold Workflow.clearOwedHandOffWait
  split <;> exact h

theorem Rf.handGroupPreflight {st : Stepping} {t : Task} {ps : List Int64} (h : Rf X G st) :
    Rf X G (handGroupPreflight st t ps) := by
  unfold Workflow.handGroupPreflight
  exact rf_ite (Rf.mootOwed (Rf.endOverRunsScoped h)) (Rf.endOverRunsScoped h)

/-- A group's hand-off can remove old runs in preflight, but neither entering its members nor clearing the wait opens
a run. -/
theorem Rf.handGroup {st : Stepping} {ti : Nat} {start : Owe} (h : Rf X G st) : Rf X G (handGroup st ti start) := by
  unfold Workflow.handGroup
  dsimp only
  exact Rf.clearOwedHandOffWait (Rf.handMembers _ _ (Rf.handGroupPreflight h))

theorem Rf.enter {st : Stepping} {t : Task} {mb : Bool} {c : Handoff} {reason : String} {n : Notice} {fresh : Bool}
    (h : Rf X G st) : Rf X G (enter st t mb c reason n fresh) := by
  ok_unfold [Workflow.enter]
  repeat' rf_step

/-- A lost worker's point (`keepLost`) writes the lost workers alone. -/
theorem Rf.keepLost {st : Stepping} {l : Option LostWorker} (h : Rf X G st) : Rf X G (keepLost st l) := by
  obtain ⟨lw, hk⟩ := S6Judge.keepLost_eq st l
  rw [hk]
  exact h

theorem Rf.moveOn {st : Stepping} {ti : Nat} {c : Handoff} {n : Notice} {w : StepRecord} (h : Rf X G st) :
    Rf X G (moveOn st ti c n w) := by
  ok_unfold [Workflow.moveOn]
  repeat' rf_step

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
  ok_unfold [Workflow.returnAttested, Workflow.returnAttestedAt]
  repeat' rf_step

theorem Rf.returnWork {st : Stepping} {ti : Nat} {rt : Int64} {c : Handoff} {reason : String}
    {n : Notice} {w : StepRecord} (h : Rf X G st) : Rf X G (returnWork st ti rt c reason n w) := by
  ok_unfold [Workflow.returnWork]
  repeat' rf_step

theorem Rf.endHold {st : Stepping} {ti : Nat} {reason : String} {w : StepRecord} (h : Rf X G st) :
    Rf X G (endHold st ti reason w) := by
  ok_unfold [Workflow.endHold]
  repeat' rf_step

theorem Rf.applyOnMain {st : Stepping} {at' : Core.Time} {ti : Nat} {c : Handoff} {n : Notice} {w : StepRecord}
    {head : String} (h : Rf X G st) : Rf X G (applyOnMain st at' ti c n w head) := by
  ok_unfold [Workflow.applyOnMain]
  repeat' rf_step

theorem Rf.settleRound {st : Stepping} {ti : Nat} {row : Row} {before : Round} {at' : Core.Time} {c : Handoff}
    {n : Notice} {w : StepRecord} (h : Rf X G st) : Rf X G (settleRound st ti row before at' c n w) := by
  ok_unfold [Workflow.settleRound]
  repeat' rf_step

theorem Rf.settlePass {st : Stepping} (h : Rf X G st) : Rf X G (settlePass st) := by
  ok_unfold [Workflow.settlePass]
  repeat' rf_step

/-! ### A group of joined steps -/

theorem Rf.forgetMember {st : Stepping} {task : String} {place : Int64} (h : Rf X G st) :
    Rf X G (forgetMember st task place) := by
  unfold Workflow.forgetMember
  split
  · exact h
  · exact h

theorem Rf.startMemberWait {st : Stepping} {ti i : Nat} (h : Rf X G st) : Rf X G (startMemberWait st ti i) := by
  ok_unfold [Workflow.startMemberWait]
  repeat' rf_step

theorem Rf.startWaitingMembers {st : Stepping} {ti : Nat} {inputWaiters : List AgentWaiter} (h : Rf X G st) :
    Rf X G (startWaitingMembers st ti inputWaiters) :=
  startWaitingMembers_inv (inputWaiters := inputWaiters) (Rf X G) h fun _ _ hy _ _ _ _ _ => Rf.startMemberWait hy

theorem Rf.endRunStopped {st : Stepping} {r : OpenRun} (h : Rf X G st) : Rf X G (endRunStopped st r) := by
  ok_unfold [Workflow.endRunStopped]
  repeat' rf_step

theorem Rf.foldEndRunStopped :
    ∀ (l : List OpenRun) (st : Stepping), Rf X G st → Rf X G (l.foldl Workflow.endRunStopped st)
  | [], _, h => h
  | _ :: l, _, h => Rf.foldEndRunStopped l _ (Rf.endRunStopped h)

/-- The runs a rerun ends leave `OpenRuns`, so what it hands on is a sublist of a sublist. -/
theorem Rf.endRerunRuns {st : Stepping} {task : String} {reruns : List (MemberReport × String)} (h : Rf X G st) :
    Rf X G (endRerunRuns st task reruns) := by
  unfold Workflow.endRerunRuns
  dsimp only
  have h2 := Rf.foldEndRunStopped (X := X) (G := G)
    (st.s.openRuns.filter fun r => r.task == task && reruns.any (·.1.place == r.place)) st h
  exact ⟨List.filter_sublist.trans h2.1, h2.2⟩

theorem Rf.rerunEach {ti : Nat} :
    ∀ (ms : List (MemberReport × String)) (st : Stepping), Rf X G st → Rf X G (rerunEach st ti ms)
  | [], _, h => h
  | (m, reason) :: ms, _, h => by
    simp only [Workflow.rerunEach]
    exact Rf.rerunEach ms _ (Rf.enterMember h)

theorem Rf.rerunMembers {st : Stepping} {ti : Nat} {reports stale : List MemberReport} {head : String}
    (h : Rf X G st) : Rf X G (rerunMembers st ti reports stale head) := by
  unfold Workflow.rerunMembers
  exact Rf.rerunEach _ _ (Rf.endRerunRuns (rf_update h))

theorem Rf.enterGroupAgain {st : Stepping} {ti : Nat} {place : Int64} (h : Rf X G st) :
    Rf X G (enterGroupAgain st ti place) := by
  ok_unfold [Workflow.enterGroupAgain]
  repeat' rf_step

theorem Rf.endGroupRunsLoop {t : Task} {carried : MemberReport} {target : Int64} :
    ∀ (ms : List MemberReport) (acc : Stepping × Notice × StepRecord), Rf X G acc.1 →
      Rf X G (endGroupRunsLoop t carried target ms acc).1
  | [], _, h => h
  | m :: ms, (st, ended, worked), h => by
    have ht : ∀ n, Rf X G (if ms.isEmpty then st else Workflow.tellEnded st n) := fun n => by
      split
      · exact h
      · exact Rf.tellEnded h
    by_cases hp : (m.place == carried.place) = true
    · simp only [Workflow.endGroupRunsLoop, hp, ↓reduceIte]
      exact Rf.endGroupRunsLoop ms _ (ht _)
    · simp only [Workflow.endGroupRunsLoop, hp, Bool.false_eq_true, ↓reduceIte]
      exact Rf.endGroupRunsLoop ms _ (rf_emit (ht _))

theorem Rf.endGroupRuns {st : Stepping} {t : Task} {reports : List MemberReport} {carried : MemberReport}
    {target : Int64} (h : Rf X G st) : Rf X G (endGroupRuns st t reports carried target).1 :=
  Rf.endGroupRunsLoop reports (st, default, default) h

theorem Rf.endMembersHeld {t : Task} :
    ∀ (ms : List MemberReport) (st : Stepping), Rf X G st → Rf X G (endMembersHeld t ms st)
  | [], _, h => h
  | _ :: ms, _, h => by
    simp only [Workflow.endMembersHeld]
    exact Rf.endMembersHeld ms _ (rf_emit h)

theorem Rf.holdAttestedAt {st : Stepping} {ti : Nat} {place : Int64} (h : Rf X G st) :
    Rf X G (holdAttestedAt st ti place).2.2.2 := by
  unfold Workflow.holdAttestedAt
  simp only [Id.run_bind, Id.run_pure, id_bind, id_pure, id_run]
  split
  · exact h
  · split
    · exact h
    · exact forIn_inv (Rf X G) (Rf.waitAttestation h) fun _ _ _ hy => Rf.tellInputHead hy

theorem Rf.holdMembersAttested {ti : Nat} :
    ∀ (ms : List MemberReport) (acc : Stepping × Bool × List GroupFailure), Rf X G acc.1 →
      Rf X G (holdMembersAttested ti ms acc).1
  | [], _, h => h
  | m :: ms, (st, held, failures), h => by
    cases hp : m.passed
    · simp only [Workflow.holdMembersAttested, hp, Bool.not_false, ↓reduceIte]
      exact Rf.holdMembersAttested ms _ (Rf.holdAttestedAt h)
    · simp only [Workflow.holdMembersAttested, hp, Bool.not_true, Bool.false_eq_true, ↓reduceIte]
      exact Rf.holdMembersAttested ms _ h

theorem Rf.returnFailedInput {st : Stepping} {task : String} {f : GroupFailure} {c : Handoff} (h : Rf X G st) :
    Rf X G (returnFailedInput st task f c) := by
  unfold Workflow.returnFailedInput
  dsimp only
  split
  · exact h
  · exact Rf.returnInput h

theorem Rf.foldReturnFailedInput {task : String} {c : Handoff} :
    ∀ (fs : List GroupFailure) (st : Stepping), Rf X G st →
      Rf X G (fs.foldl (fun acc f => Workflow.returnFailedInput acc task f c) st)
  | [], _, h => h
  | _ :: fs, _, h => Rf.foldReturnFailedInput fs _ (Rf.returnFailedInput h)

theorem Rf.returnGroupAttested {st : Stepping} {ti : Nat} {reports : List MemberReport} (h : Rf X G st) :
    Rf X G (returnGroupAttested st ti reports).2 := by
  unfold Workflow.returnGroupAttested
  dsimp only
  split
  · exact h
  · split
    · exact h
    · let R := Workflow.holdMembersAttested ti reports (st, false, [])
      let base := { R.1 with carry := groupReportsOf reports }
      have hBase : Rf X G base := Rf.holdMembersAttested reports (st, false, []) h
      have hReturned := Rf.foldReturnFailedInput
        (task := (st.s.tasks.getD ti default).id) (c := carriedReport (carriedOf reports true)) R.2.2 base hBase
      exact Rf.endMembersHeld reports _ (rf_update hReturned)

theorem Rf.returnGroup {st : Stepping} {ti : Nat} {reports : List MemberReport} (h : Rf X G st) :
    Rf X G (returnGroup st ti reports) := by
  unfold Workflow.returnGroup
  dsimp only
  split
  · unfold tellGroupFailuresOnMain
    refine foldl_cases (Rf X G) _ ?_ reports st h
    intro y m hy
    unfold tellGroupFailureOnMain
    dsimp only
    repeat' split
    all_goals first | exact hy | exact rf_emit (rf_update hy)
  split
  · exact Rf.returnGroupAttested h
  · exact Rf.returnWork (rf_update (Rf.endGroupRuns h))

theorem Rf.passGroup {st : Stepping} {ti : Nat} {reports : List MemberReport} (h : Rf X G st) :
    Rf X G (passGroup st ti reports) := by
  unfold Workflow.passGroup
  dsimp only
  exact Rf.moveOn (rf_update (Rf.endGroupRuns h))

theorem Rf.settleGroup {st : Stepping} {ti : Nat} {inputWaiters : List AgentWaiter} (h : Rf X G st) :
    Rf X G (settleGroup st ti inputWaiters) := by
  unfold Workflow.settleGroup
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run]
  split
  · exact h
  · split
    · exact Rf.startWaitingMembers h
    · split
      · exact h
      · split
        · exact Rf.rerunMembers h
        · split
          · exact Rf.enterGroupAgain h
          · split
            · exact Rf.returnGroup h
            · split
              · exact h
              · exact Rf.passGroup h

/-- The owner's sign-offs move tasks on without adding an open run. -/
theorem Rf.settleSignOffs {st : Stepping} (h : Rf X G st) : Rf X G (settleSignOffs st) :=
  SignOffRest.settleSignOffs_of (Rf X G) (fun _ _ _ _ _ _ _ _ hK => Rf.acceptedMove (Rf.moveOn hK)) st h

/-- Each round runs the sign-off pass and then the attestation pass; neither adds an open run. -/
theorem Rf.settleAttestations {st : Stepping} (h : Rf X G st) : Rf X G (settleAttestations st) :=
  SettleRepeat.settle_inv_of (Rf X G) (fun _ hx => Rf.settlePass hx) (fun _ hx => Rf.settleSignOffs hx) st h

theorem Rf.afterMemberReport {st : Stepping} {ti : Nat} {first : Int64} {inputWaiters : List AgentWaiter}
    (h : Rf X G st) : Rf X G (afterMemberReport st ti first inputWaiters) := by
  rw [afterMemberReport_eq]
  have ha : Rf X G (afterTake st ti first) := h
  apply rf_ite
  · exact Rf.settleAttestations (rf_ite (Rf.settleGroup (Rf.forgetMember ha)) ha)
  · exact rf_ite (Rf.settleGroup (Rf.forgetMember ha)) ha

theorem Rf.releaseImplementation {st : Stepping} {ti : Nat} {tells : Bool} (h : Rf X G st) :
    Rf X G (releaseImplementation st ti tells) := by
  ok_unfold [Workflow.releaseImplementation]
  repeat' rf_step

private theorem Rf.releaseGroupMembers {task : Task} {ti : Nat} {tells : Bool} {inputWaiters : List AgentWaiter} :
    ∀ (places : List Int64) (st : Stepping), Rf X G st →
      Rf X G (releaseGroupMembers task ti tells inputWaiters places st)
  | [], _, h => Rf.settleGroup h
  | place :: places, st, h => by
    simp only [Workflow.releaseGroupMembers]
    split
    · let member := { st with
          s.tasks := putTask st.s.tasks ti (memberView (st.s.tasks.getD ti default) place)
          group := some { place } }
      have hm : Rf X G member := rf_update h
      have hr : Rf X G (Workflow.afterMemberReport (Workflow.releaseImplementation member ti tells)
          ti task.«at» inputWaiters) :=
        Rf.afterMemberReport (Rf.releaseImplementation hm)
      split
      · exact hr
      · exact Rf.releaseGroupMembers places _ hr
    · exact Rf.releaseGroupMembers places st h

theorem Rf.releaseGroupImplementation {st : Stepping} {ti : Nat} {tells : Bool} {inputWaiters : List AgentWaiter}
    (h : Rf X G st) : Rf X G (releaseGroupImplementation st ti tells inputWaiters) := by
  unfold Workflow.releaseGroupImplementation
  dsimp only
  split
  · exact Rf.releaseGroupMembers _ _ h
  · exact Rf.settleGroup h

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
  | base row g h =>
    subst h
    unfold takenWith
    exact Rf.closeOwed ⟨List.Sublist.refl _, rfl⟩
  | keep _ _ _ ih => exact Rf.keepAttestations ih
  | merger _ _ ih => exact Rf.mergerCompleted ih
  | plain f _ _ ih => exact rf_emit ih
  | rows _ _ ih => exact ih
  | moveOn _ _ _ _ _ ih => exact Rf.moveOn ih
  | returnWork _ _ _ _ _ _ _ ih => exact Rf.returnWork ih
  | settleRound _ _ _ _ _ _ _ _ ih => exact Rf.settleRound ih
  | lateReview _ _ _ _ _ ih => exact Rf.tellLateReview ih
  | pullRequest _ _ _ _ ih => exact Rf.tellPullRequestAtAnotherHead ih
  | ite _ _ iha ihb => exact rf_ite iha ihb

private theorem reportOn_runsKept (s : State) (t : Core.Time) (r : Report) (g : Option GroupTake) :
    RunsKept s (reportOn { s, effects := [], «at» := t, group := g } r).out := by
  have h0 : Rf s.openRuns s.generation { s, effects := [], «at» := t, group := g } :=
    ⟨List.Sublist.refl _, rfl⟩
  rcases report_cases s r with h | h | h | h | h | h | h | h | h | ⟨hJ, hRL⟩ | h
  · rw [reportOn_invalidReturnTo h]; exact runsKept_refuse h0
  · rw [reportOn_noRun h]
    obtain ⟨code, w, hw⟩ := servesNoRun_shape_on (s := s) (t := t) (g := g)
      (T := s.tasks.getD (taskIndex s.tasks r.task).1 default) (r := r)
    rw [hw]
    exact runsKept_refuse h0
  · obtain ⟨w, hw⟩ := reportOn_stale (t := t) (g := g) h
    rw [hw]; exact runsKept_refuse (Rf.spend h0)
  · obtain ⟨code, w, hw⟩ := reportOn_noTask (t := t) (g := g) h
    rw [hw]; exact runsKept_refuse (Rf.spend h0)
  · obtain ⟨w, hw⟩ := reportOn_author (t := t) (g := g) h
    rw [hw]; exact runsKept_refuse h0
  · obtain ⟨w, hw⟩ := reportOn_superseded (t := t) (g := g) h
    rw [hw]; exact runsKept_refuse h0
  · obtain ⟨code, w, hw⟩ := reportOn_ahead (t := t) (g := g) h
    rw [hw]; exact runsKept_refuse h0
  · obtain ⟨w, hw⟩ := reportOn_behind (t := t) (g := g) h
    rw [hw]
    exact runsKept_refuse (rf_ite (rf_ite (rf_emit h0) (Rf.owe h0)) h0)
  · obtain ⟨w, hw⟩ := reportOn_stalePlace (t := t) (g := g) h
    rw [hw]; exact runsKept_refuse h0
  · rcases reportOn_later (t := t) (g := g) hJ hRL with ⟨code, w, hw⟩ | ⟨status, code, w, hw⟩
    · rw [hw]; exact runsKept_refuse (Rf.spend h0)
    · rw [hw]; exact runsKept_refuse h0
  · cases g with
    | none =>
      obtain ⟨st, hR, hout⟩ := reportOn_taken (t := t) h
      rw [hout]
      exact runsKept_of (Rf.settleAttestations hR.rf)
    | some g =>
      obtain ⟨st, hR, hout⟩ := reportOn_takenUnder (t := t) g h
      rw [hout]
      exact runsKept_of hR.rf

/-- A member's report may end open runs, but neither it nor the ensuing group settlement opens any. -/
theorem report_runsKept (s : State) (t : Core.Time) (r : Report) : RunsKept s (report s t r) := by
  have hMember (ti : Nat) (m : Int64) :
      RunsKept s (afterMemberReport (reportOn (memberStart s t ti m) r) ti
        (s.tasks.getD ti default).«at» s.agentWaiters).out := by
    have hOn : Rf s.openRuns s.generation (reportOn (memberStart s t ti m) r) :=
      reportOn_runsKept (memberStart s t ti m).s t r (some { place := m })
    exact runsKept_of (Rf.afterMemberReport (inputWaiters := s.agentWaiters) hOn)
  refine report_by_member (RunsKept s) (fun _ => reportOn_runsKept s t r none) ?_
    (fun ti m _ _ _ => hMember ti m)
  intro ti m hm h0 _
  unfold lateMember
  dsimp only
  rw [reportMember_place hm h0]
  split
  · exact reportOn_runsKept s t r none
  · split
    · exact hMember ti m
    · exact runsKept_refuse (rf_init s t)

set_option maxHeartbeats 2000000 in
theorem pullRequestEvent_runsKept (s : State) (t : Core.Time) (p : PullRequestEvent) :
    RunsKept s (pullRequestEvent s t p) := by
  have h0 : Rf s.openRuns s.generation { s, effects := [], «at» := t } := rf_init s t
  unfold pullRequestEvent
  simp only [id_pure, id_run]
  repeat' split
  all_goals first
    | (refine runsKept_of ?_
       first
         | ((with_reducible apply Rf.releaseGroupImplementation); exact h0)
         | ((with_reducible apply Rf.releaseImplementation); exact h0))
    | exact runsKept_same s
    | exact ⟨List.Sublist.refl _, rfl⟩
    | exact runsKept_of h0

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
      · refine runsKept_fst rfl (forIn_inv (fun b : Stepping × Nat => Rf s.openRuns s.generation b.1)
          (forIn_inv (fun b : Stepping × Nat => Rf s.openRuns s.generation b.1) h0 ?_) ?_)
        · rf_pass
        · rf_pass
    · split
      · exact runsKept_fst rfl h0
      · refine runsKept_fst rfl (forIn_inv (fun b : Stepping × Nat => Rf s.openRuns s.generation b.1) h0 ?_)
        rf_pass

theorem awaitAgent_runsKept (s : State) (t : Core.Time) (start : Owe) : RunsKept s (awaitAgent s t start) := by
  have h0 : Rf s.openRuns s.generation { s, effects := [], «at» := t } := rf_init s t
  rcases AwaitAgentRepeat.awaitAgent_cases s t start with h | ⟨ti, stp, -, -, -, -, h⟩ |
      ⟨ti, stp, since, -, -, -, h⟩ | ⟨ti, stp, -, -, h⟩ <;> rw [h]
  · exact runsKept_same s
  · have hr : Rf s.openRuns s.generation
        (enterReady { s, effects := [], «at» := t, carry := start.groupReports } (s.tasks.getD ti default)
          stp start.claim start.movedBack start.report start.reason default true start.failed start.fresh) :=
      Rf.enterReady h0
    apply runsKept_of
    unfold AwaitAgentRepeat.owes
    first | exact Rf.clearOwedHandOffWait hr | exact hr
  · exact runsKept_of (Rf.waitAgent (Rf.forgetRunningAgent (Rf.mootOwed h0)))
  · exact runsKept_of (Rf.handGroup h0)

theorem settle_runsKept (s : State) (t : Core.Time) : RunsKept s (settle s t) :=
  runsKept_of (Rf.returnLacking (Rf.joinCarried (Rf.releaseHeldRetro (Rf.endOverRuns
    (Rf.settleAttestations (Rf.releaseVerifying (rf_init s t)))))))

theorem settleStart_runsKept (s : State) (t : Core.Time) (p : StartPlace) : RunsKept s (settleStart s t p) :=
  runsKept_of (Rf.endOverRuns (rf_init s t))

/-- A sign-off adds no open run: only its successful branch runs the attestation settle, which preserves the frame. -/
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
The run-end pass and a group's rerun can only remove open runs. -/
theorem step_runs_sublist (s : State) (e : Event) :
    (step s e).1.openRuns.Sublist s.openRuns ∧ (step s e).1.generation = s.generation := by
  unfold step
  by_cases h1 : (e.kind == EventReport) = true
  · rw [if_pos h1]; exact report_runsKept s e.«at» e.report
  rw [if_neg h1]
  by_cases h2 : (e.kind == EventDelivered) = true
  · rw [if_pos h2]; exact runsKept_of (Rf.closeOwed (rf_init s 0))
  rw [if_neg h2]
  by_cases h3 : (e.kind == EventPullRequest) = true
  · rw [if_pos h3]; exact pullRequestEvent_runsKept s e.«at» e.pullRequest
  rw [if_neg h3]
  by_cases h4 : (e.kind == EventAgentAvailable) = true
  · rw [if_pos h4]; exact agentAvailable_runsKept s e.«at» e.agentGeneration none
  rw [if_neg h4]
  by_cases h5 : (e.kind == EventAwaitAgent) = true
  · rw [if_pos h5]; exact awaitAgent_runsKept s e.«at» e.agentStart
  rw [if_neg h5]
  by_cases h6 : (e.kind == EventSettle) = true
  · rw [if_pos h6]; exact settle_runsKept s e.«at»
  rw [if_neg h6]
  by_cases h7 : (e.kind == EventSettleStart) = true
  · rw [if_pos h7]; exact settleStart_runsKept s e.«at» e.starting
  rw [if_neg h7]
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
