import Cores.Workflow.StartRunFrame

/-!
# Only a lost worker writes the kept points of lost workers

The copy writes `State.lostWorkers` in one place, `keepLost`, which a lost worker's re-owe and stop call
(`restartOut`); a retry's decision carries no point (`retryJudge_no_point`). `step_lostWorkers`: every event that is no
lost worker leaves the kept points as they stood, whatever it decides. `S6Bound.restarts_bounded` reads it.

`Lw W st` is the frame the proof walks the step's functions with, as `Rf` walks the open runs (`StartRunFrame.lean`):
the stepping's kept points are `W`. `lw_step` takes one step of it by the head of the goal's term.
-/

namespace Workflow

set_option linter.unusedSimpArgs false

/-! ## The frame -/

/-- The stepping's kept points of lost workers are `W`. -/
def Lw (W : List LostWorker) (st : Stepping) : Prop := st.s.lostWorkers = W

def LwP (W : List LostWorker) (p : Bool × Stepping) : Prop := Lw W p.2

def LwStep (W : List LostWorker) : ForInStep Stepping → Prop
  | .yield y => Lw W y
  | .done y => Lw W y

def LwStepM (W : List LostWorker) {β : Type} : ForInStep (Stepping × β) → Prop
  | .yield z => Lw W z.1
  | .done z => Lw W z.1

def OptLw (W : List LostWorker) (o : Option (Bool × Stepping)) : Prop := ∀ r, o = some r → LwP W r

def OptLwStep (W : List LostWorker) {β : Type} : ForInStep (Option (Bool × Stepping) × β) → Prop
  | .yield z => OptLw W z.1
  | .done z => OptLw W z.1

variable {W : List LostWorker}

theorem lw_init (s : State) (t : Core.Time) : Lw s.lostWorkers { s, effects := [], «at» := t } := rfl

theorem lw_emit {st : Stepping} {f : Effect} (h : Lw W st) : Lw W (emit st f).2 := by
  unfold emit
  exact h

theorem lw_ite {a b : Stepping} {c : Prop} [Decidable c] (ha : Lw W a) (hb : Lw W b) : Lw W (if c then a else b) := by
  split
  · exact ha
  · exact hb

/-- A write of a stepping that keeps its kept points, whatever else it writes. -/
theorem lw_update {x : Stepping} {issue tree owner : String} {generation : Int64} {lingers mergerOwed : Bool}
    {receipts : List MergerReceipt} {attests : Bool} {evidence : List Attestation} {told : List Told}
    {pullRequest : PullRequest} {implementer : String} {movedAt : Core.Time} {tasks : List Task} {runs : List Run}
    {rows : List Row} {applied : List Applied} {owed : List Owed} {lastEffect : Core.EffectID} {planRoles : List String}
    {outOfWorkflow : Bool} {ownArchitect : String} {childrenWait : ChildrenWait} {childrenWaitedAt : Core.Time}
    {explicitPlan : Bool}
    {openChildren : List OpenChild} {beneath : List String} {linked : List PullRequest}
    {closeHeld : Bool} {entries : List RoleEntry} {agentWaiters : List AgentWaiter} {runningAgentsKnown : Bool}
    {runningAgents : List AgentOccupant} {openRuns : List OpenRun} {mergeCannotLand : Bool}
    {openStep : StepEntry} {awaitingPerson : Bool} {ownState : String} {effects : List Effect} {at' : Core.Time}
    {group : Option GroupTake} {carry : List GroupReport}
    (h : Lw W x) :
    Lw W ⟨⟨issue, tree, generation, owner, lingers, mergerOwed, receipts, attests, evidence, told,
      pullRequest, implementer, movedAt, tasks, runs, rows, applied, owed, lastEffect, planRoles, outOfWorkflow,
      ownArchitect, childrenWait, childrenWaitedAt, explicitPlan, openChildren, beneath, linked, closeHeld,
      entries, agentWaiters, runningAgentsKnown, runningAgents, openRuns, mergeCannotLand, openStep,
      x.s.lostWorkers, awaitingPerson, ownState⟩,
      effects, at', group, carry⟩ :=
  h

theorem lw_bind {m : Id Stepping} {k : Stepping → Id Stepping} (hm : Lw W m) (hk : ∀ y, Lw W y → Lw W (k y)) :
    Lw W (m >>= k) := hk _ hm

theorem lwP_bind {m : Id Stepping} {k : Stepping → Id (Bool × Stepping)} (hm : Lw W m)
    (hk : ∀ y, Lw W y → LwP W (k y)) : LwP W (m >>= k : Id (Bool × Stepping)) := hk _ hm

theorem lw_pure {x : Stepping} (h : Lw W x) : Lw W (pure x : Id Stepping) := h

theorem lw_run {x : Id Stepping} (h : Lw W x) : Lw W (Id.run x) := h

theorem lwP_run {x : Id (Bool × Stepping)} (h : LwP W x) : LwP W (Id.run x) := h

theorem lwP_pure {b : Bool} {x : Stepping} (h : Lw W x) : LwP W (pure (b, x) : Id (Bool × Stepping)) := h

theorem lwP_mk {b : Bool} {x : Stepping} (h : Lw W x) : LwP W (b, x) := h

theorem lwP_ite {a b : Id (Bool × Stepping)} {c : Prop} [Decidable c] (ha : LwP W a) (hb : LwP W b) :
    LwP W (if c then a else b) := by
  split
  · exact ha
  · exact hb

theorem lw_forIn {α : Type} {init : Stepping} {l : List α} {f : α → Stepping → Id (ForInStep Stepping)}
    (h0 : Lw W init) (hf : ∀ a ∈ l, ∀ y, Lw W y → LwStep W (f a y)) : Lw W (forIn l init f) := by
  induction l generalizing init with
  | nil => exact h0
  | cons a l ih =>
    rw [List.forIn_cons]
    have h1 := hf a List.mem_cons_self init h0
    generalize f a init = m at h1 ⊢
    cases m with
    | yield y => exact ih h1 fun b hb => hf b (List.mem_cons_of_mem _ hb)
    | done y => exact h1

theorem lw_forIn_fst {α β : Type} {init : Stepping × β} {l : List α}
    {f : α → Stepping × β → Id (ForInStep (Stepping × β))} (h0 : Lw W init.1)
    (hf : ∀ a ∈ l, ∀ y : Stepping × β, Lw W y.1 → LwStepM W (f a y)) : Lw W (Id.run (forIn l init f)).1 := by
  induction l generalizing init with
  | nil => exact h0
  | cons a l ih =>
    rw [List.forIn_cons]
    have h1 := hf a List.mem_cons_self init h0
    generalize f a init = m at h1 ⊢
    cases m with
    | yield y => exact ih h1 fun b hb => hf b (List.mem_cons_of_mem _ hb)
    | done y => exact h1

theorem lw_bind_fst {β : Type} {m : Id (Stepping × β)} {k : Stepping × β → Id Stepping} (hm : Lw W (Id.run m).1)
    (hk : ∀ y : Stepping × β, Lw W y.1 → Lw W (k y)) : Lw W (m >>= k : Id Stepping) := hk _ hm

theorem lwStepM_yield {β : Type} {a : Stepping} {b : β} (h : Lw W a) :
    LwStepM W (pure (ForInStep.yield ⟨a, b⟩) : Id _) := h

theorem lwStepM_done {β : Type} {a : Stepping} {b : β} (h : Lw W a) :
    LwStepM W (pure (ForInStep.done ⟨a, b⟩) : Id _) := h

theorem lwStepM_yield_var {β : Type} {y : Stepping × β} (h : Lw W y.1) :
    LwStepM W (pure (ForInStep.yield y) : Id _) := h

theorem lwStepM_done_var {β : Type} {y : Stepping × β} (h : Lw W y.1) :
    LwStepM W (pure (ForInStep.done y) : Id _) := h

theorem lwStep_bind {m : Id Stepping} {k : Stepping → Id (ForInStep Stepping)} (hm : Lw W m)
    (hk : ∀ y, Lw W y → LwStep W (k y)) : LwStep W (m >>= k : Id (ForInStep Stepping)) := hk _ hm

theorem lwStep_yield {y : Stepping} (h : Lw W y) : LwStep W (pure (ForInStep.yield y) : Id _) := h

theorem lwStep_done {y : Stepping} (h : Lw W y) : LwStep W (pure (ForInStep.done y) : Id _) := h

theorem lwStep_ite {a b : Id (ForInStep Stepping)} {c : Prop} [Decidable c] (ha : LwStep W a) (hb : LwStep W b) :
    LwStep W (if c then a else b) := by
  split
  · exact ha
  · exact hb

theorem optLw_forIn {α β : Type} {init : Option (Bool × Stepping) × β} {l : List α}
    {f : α → Option (Bool × Stepping) × β → Id (ForInStep (Option (Bool × Stepping) × β))}
    (h0 : OptLw W init.1) (hf : ∀ a ∈ l, ∀ y : Option (Bool × Stepping) × β, OptLw W y.1 → OptLwStep W (f a y)) :
    OptLw W (Id.run (forIn l init f)).1 := by
  induction l generalizing init with
  | nil => exact h0
  | cons a l ih =>
    rw [List.forIn_cons]
    have h1 := hf a List.mem_cons_self init h0
    generalize f a init = m at h1 ⊢
    cases m with
    | yield y => exact ih h1 fun b hb => hf b (List.mem_cons_of_mem _ hb)
    | done y => exact h1

theorem lwP_bind_early {β : Type} {m : Id (Option (Bool × Stepping) × β)}
    {k : Option (Bool × Stepping) × β → Id (Bool × Stepping)}
    (hm : OptLw W (Id.run m).1) (hk : ∀ y : Option (Bool × Stepping) × β, OptLw W y.1 → LwP W (k y)) :
    LwP W (m >>= k : Id (Bool × Stepping)) := hk _ hm

theorem optLwStep_done {β : Type} {b : Bool} {x : Stepping} {c : β} (h : Lw W x) :
    OptLwStep W (pure (ForInStep.done (some (b, x), c)) : Id _) := by
  intro r hr
  cases hr
  exact h

theorem optLwStep_yield_none {β : Type} {c : β} : OptLwStep W (pure (ForInStep.yield (none, c)) : Id _) := by
  intro r hr
  cases hr

theorem optLwStep_yield_same {β : Type} {o : Option (Bool × Stepping)} {c : β} (h : OptLw W o) :
    OptLwStep W (pure (ForInStep.yield (o, c)) : Id _) := h

theorem optLw_some {o : Option (Bool × Stepping)} {r : Bool × Stepping} (h : OptLw W o) (hr : o = some r) :
    LwP W (pure r : Id (Bool × Stepping)) := h r hr

theorem optLw_none : OptLw W none := by
  intro r hr
  cases hr

theorem lw_emit' {st : Stepping} {f : Effect} (h : Lw W st) : Lw W (emit st f).2 := lw_emit h

open Lean Elab Tactic Meta in
/-- One step of `Lw`, `LwP` or `LwStep` by the head of the term the goal names (`rf_step`'s walk). -/
elab "lw_step" : tactic => do
  let tgt ← withTransparency .none <| whnf (← instantiateMVars (← getMainTarget))
  if tgt.isForall then
    evalTactic (← `(tactic| intros))
    return
  unless tgt.isApp do
    throwError "lw_step: expected an applied lost-worker frame predicate"
  let pred := tgt.getAppFn.constName?
  let x := tgt.appArg!.consumeMData
  if x.isFVar then
    evalTactic (← `(tactic| assumption))
    return
  if x.isLet then
    evalTactic (← `(tactic| dsimp only))
    return
  if pred == some ``Workflow.OptLw then
    evalTactic (← `(tactic| first | exact optLw_none | apply optLw_forIn))
    return
  if pred == some ``Workflow.LwStepM then
    let y := x.appArg!
    match y.getAppFn.constName? with
    | some ``ForInStep.done =>
      evalTactic (← `(tactic| first | apply lwStepM_done_var; assumption | apply lwStepM_done))
    | some ``ForInStep.yield =>
      evalTactic (← `(tactic| first | apply lwStepM_yield_var; assumption | apply lwStepM_yield))
    | _ => evalTactic (← `(tactic| split))
    return
  if pred == some ``Workflow.OptLwStep then
    let y := x.appArg!
    match y.getAppFn.constName? with
    | some ``ForInStep.done => evalTactic (← `(tactic| apply optLwStep_done))
    | some ``ForInStep.yield =>
      evalTactic (← `(tactic| first | exact optLwStep_yield_none | apply optLwStep_yield_same))
    | _ => evalTactic (← `(tactic| split))
    return
  let n := match x with
    | .proj ``Prod 1 _ => some ``Prod.snd
    | _ => x.getAppFn.constName?
  let env ← getEnv
  let t ← (match n with
    | some ``ite =>
      if pred == some ``Workflow.Lw then `(tactic| first | apply lw_ite | split)
      else if pred == some ``Workflow.LwP then `(tactic| first | apply lwP_ite | split)
      else if pred == some ``Workflow.LwStep then `(tactic| first | apply lwStep_ite | split)
      else `(tactic| split)
    | some ``dite => `(tactic| split)
    | some c =>
      if isMatcherCore env c then `(tactic| split)
      else if c == ``Bind.bind then
        if pred == some ``Workflow.LwP then `(tactic| first | apply lwP_bind | apply lwP_bind_early)
        else if pred == some ``Workflow.LwStep then `(tactic| apply lwStep_bind)
        else `(tactic| first | apply lw_bind | apply lw_bind_fst)
      else if c == ``ForIn.forIn then `(tactic| apply lw_forIn)
      else if c == ``Prod.fst then
        if x.appArg!.isFVar then `(tactic| assumption)
        else if x.appArg!.isAppOf ``Prod.mk then `(tactic| dsimp only)
        else `(tactic| apply lw_forIn_fst)
      else if c == ``Id.run then
        if pred == some ``Workflow.LwP then `(tactic| apply lwP_run) else `(tactic| apply lw_run)
      else if c == ``Pure.pure then
        if pred == some ``Workflow.LwStep then
          match x.appArg!.getAppFn.constName? with
          | some ``ForInStep.yield => `(tactic| apply lwStep_yield)
          | _ => `(tactic| apply lwStep_done)
        else if pred == some ``Workflow.LwP then
          if x.appArg!.isFVar then `(tactic| (apply optLw_some <;> assumption)) else `(tactic| apply lwP_pure)
        else `(tactic| apply lw_pure)
      else if c == ``Prod.mk then `(tactic| apply lwP_mk)
      else if c == ``Prod.snd then do
        let inner := match x with
          | .proj _ _ e => e
          | _ => x.appArg!
        match inner.getAppFn.constName? with
        | some ``Workflow.emit => `(tactic| apply lw_emit')
        | some c' =>
          let lemma := mkIdent (Name.str `Workflow.Lw c'.componentsRev.head!.toString)
          `(tactic| apply $lemma)
        | none => throwError "lw_step: no step for {x}"
      else if c == ``Workflow.Stepping.mk then `(tactic| apply lw_update)
      else do
        let lemma := mkIdent (Name.str `Workflow.Lw c.componentsRev.head!.toString)
        `(tactic| apply $lemma)
    | none => throwError "lw_step: no step for {x}" : TacticM (TSyntax `tactic))
  evalTactic t

/-! ## Every function of the step but the lost worker's keeps the frame -/

theorem Lw.tellEnded {st : Stepping} {n : Notice} (h : Lw W st) : Lw W (tellEnded st n) := by
  unfold Workflow.tellEnded
  split
  · exact lw_emit h
  · exact h

theorem Lw.owe {st : Stepping} {k : EffectKind} {o : Owe} (h : Lw W st) : Lw W (owe st k o) := by
  ok_unfold [Workflow.owe]
  repeat' lw_step

theorem Lw.mootOwed {st : Stepping} {m : Owed → Bool} {by_ : Core.Withdrawal} (h : Lw W st) :
    Lw W (mootOwed st m by_) := by
  ok_unfold [Workflow.mootOwed]
  repeat' lw_step

theorem Lw.leftFrom {st : Stepping} {t : Task} {d : Int64} (h : Lw W st) : Lw W (leftFrom st t d) := by
  unfold Workflow.leftFrom
  split
  · exact Lw.mootOwed h
  · exact h

theorem Lw.closeOwed {st : Stepping} {m : Owed → Bool} {outcome : String} (h : Lw W st) :
    Lw W (closeOwed st m outcome) := by
  ok_unfold [Workflow.closeOwed]
  repeat' lw_step

theorem Lw.forgetRunningAgent {st : Stepping} {task : String} (h : Lw W st) : Lw W (forgetRunningAgent st task) := by
  rw [forgetRunningAgent_spec]
  exact h

theorem Lw.rememberRunningAgent {st : Stepping} {t : Task} {step : LineStep} {claim : String} (h : Lw W st) :
    Lw W (rememberRunningAgent st t step claim) := by
  rw [rememberRunningAgent_spec]
  exact h

theorem Lw.clearSignOff {st : Stepping} {t : Task} (h : Lw W st) : Lw W (clearSignOff st t) := by
  rw [clearSignOff_s]
  exact h

theorem Lw.setAgentWaitFailure {st : Stepping} {episode : Core.EffectID} {failed : FailedInput} (h : Lw W st) :
    Lw W (setAgentWaitFailure st episode failed) := by
  obtain ⟨ws, hr⟩ := setAgentWaitFailure_eq st episode failed
  rw [hr]
  exact h

theorem Lw.removeAgentWait {st : Stepping} {i : Nat} (h : Lw W st) : Lw W (removeAgentWait st i) := h

theorem Lw.mootAgentWait {st : Stepping} {i : Nat} {by_ : Core.Withdrawal} (h : Lw W st) :
    Lw W (mootAgentWait st i by_) := by
  unfold Workflow.mootAgentWait Workflow.removeAgentWait emit
  exact h

theorem Lw.mootAgentTask {st : Stepping} {task : String} {by_ : Core.Withdrawal} (h : Lw W st) :
    Lw W (mootAgentTask st task by_) := by
  ok_unfold [Workflow.mootAgentTask]
  repeat' lw_step

theorem Lw.mootAgentMember {st : Stepping} {task : String} {place : Int64} {by_ : Core.Withdrawal}
    (h : Lw W st) : Lw W (mootAgentMember st task place by_) := by
  ok_unfold [Workflow.mootAgentMember, Workflow.mootAgentWaits]
  repeat' lw_step

theorem Lw.waitAgent {st : Stepping} {t : Task} {step : LineStep} {start : Owe} {since : Core.Time} (h : Lw W st) :
    Lw W (waitAgent st t step start since) := by
  ok_unfold [Workflow.waitAgent]
  repeat' lw_step

theorem Lw.waitMember {st : Stepping} {t : Task} {place : Int64} {step : LineStep} {start : Owe} {since : Core.Time}
    (h : Lw W st) : Lw W (waitMember st t place step start since) := by
  ok_unfold [Workflow.waitMember]
  repeat' lw_step

theorem Lw.spend {st : Stepping} {r : Report} (h : Lw W st) : Lw W (spend st r) := h

theorem Lw.tellPullRequestAtAnotherHead {st : Stepping} {t : Task} {c : String} {pr : PullRequest} (h : Lw W st) :
    Lw W (tellPullRequestAtAnotherHead st t c pr) := by
  ok_unfold [Workflow.tellPullRequestAtAnotherHead]
  repeat' lw_step

theorem Lw.tellInputHead {st : Stepping} {input source verdict head : String} (h : Lw W st) :
    Lw W (tellInputHead st input source verdict head) := by
  ok_unfold [Workflow.tellInputHead]
  repeat' lw_step

theorem Lw.queueAttestationRead {st : Stepping} {s' : State} {t : Task} (h : Lw W st) :
    Lw W (queueAttestationRead st s' t) := by
  ok_unfold [Workflow.queueAttestationRead]
  repeat' lw_step

theorem Lw.keepAttestations {st : Stepping} {ti : Nat} {r : Report} {kept : List Attestation} (h : Lw W st) :
    Lw W (keepAttestations st ti r kept) := by
  ok_unfold [Workflow.keepAttestations]
  repeat' lw_step

theorem Lw.tellLateReview {st : Stepping} {ti : Nat} {entry : Int64} {c : Handoff} {row : Row} (h : Lw W st) :
    Lw W (tellLateReview st ti entry c row) := by
  ok_unfold [Workflow.tellLateReview]
  repeat' lw_step

theorem Lw.waitAttestation {st : Stepping} {ti : Nat} (h : Lw W st) : Lw W (waitAttestation st ti) := by
  ok_unfold [Workflow.waitAttestation]
  repeat' lw_step

theorem Lw.mergerCompleted {st : Stepping} {r : Report} {entry : Run} (h : Lw W st) :
    Lw W (mergerCompleted st r entry) := by
  ok_unfold [Workflow.mergerCompleted]
  repeat' lw_step

theorem Lw.awaitChildren {st : Stepping} {ti : Nat} {t : Task} {mb : Bool} {c : Handoff} {n : Notice}
    {reason : String} {kids : List OpenChild} (h : Lw W st) : Lw W (awaitChildren st ti t mb c reason n kids) := by
  simp only [Workflow.awaitChildren, id_run, id_pure, id_bind]
  repeat' lw_step

theorem Lw.holdsStart {st : Stepping} {t : Task} {mb : Bool} {c : Handoff} {n : Notice} {reason : String}
    (h : Lw W st) : Lw W (holdsStart st t mb c reason n).2 := by
  show LwP W _
  ok_unfold [Workflow.holdsStart]
  repeat' lw_step

theorem Lw.tellStuckMergeState {st : Stepping} {t : Task} {row : Row} {r : Round} (h : Lw W st) :
    Lw W (tellStuckMergeState st t row r) := by
  ok_unfold [Workflow.tellStuckMergeState]
  repeat' lw_step

theorem Lw.tellReviewerOnce {st : Stepping} {t : Task} {row : Row} {other : Nat} {kind : String}
    {words : String → String → String} (h : Lw W st) : Lw W (tellReviewerOnce st t row other kind words) := by
  ok_unfold [Workflow.tellReviewerOnce]
  repeat' lw_step

theorem Lw.openRound {st : Stepping} {ti : Nat} {w : StepRecord} (h : Lw W st) : Lw W (openRound st ti w) := by
  ok_unfold [Workflow.openRound]
  repeat' lw_step

theorem Lw.stuckRound {st : Stepping} {t : Task} {row : Row} {before r : Round} (h : Lw W st) :
    Lw W (stuckRound st t row before r) := by
  ok_unfold [Workflow.stuckRound]
  repeat' lw_step

theorem Lw.tellRejection {st : Stepping} {t : Task} {row : Row} {other : Nat} (h : Lw W st) :
    Lw W (tellRejection st t row other) := by
  unfold Workflow.tellRejection
  split
  · exact Lw.tellReviewerOnce h
  · exact h

theorem Lw.approveAttestation {st : Stepping} {t : Task} {row : Row} (h : Lw W st) :
    Lw W (approveAttestation st t row).2 := by
  show LwP W _
  ok_unfold [Workflow.approveAttestation]
  repeat' lw_step

theorem Lw.rejectedAttestation {st : Stepping} {t : Task} {row : Row} (h : Lw W st) :
    Lw W (rejectedAttestation st t row).2 := by
  show LwP W _
  ok_unfold [Workflow.rejectedAttestation]
  repeat' lw_step

theorem Lw.finishPass {st : Stepping} (h : Lw W st) : Lw W (finishPass st) := by
  ok_unfold [Workflow.finishPass]
  repeat' lw_step

theorem Lw.finishRounds {st : Stepping} : ∀ {n : Nat}, Lw W st → Lw W (finishRounds n st)
  | 0, h => h
  | n + 1, h => by
    unfold Workflow.finishRounds
    dsimp only
    split
    · exact Lw.finishPass h
    · exact Lw.finishRounds (Lw.finishPass h)

theorem Lw.finishAttested {st : Stepping} (h : Lw W st) : Lw W (finishAttested st) := Lw.finishRounds h

theorem Lw.mergeAttested {st : Stepping} {ti : Nat} (h : Lw W st) : Lw W (mergeAttested st ti).2 := by
  show LwP W _
  ok_unfold [Workflow.mergeAttested]
  repeat' lw_step

theorem Lw.passAttested {st : Stepping} {ti : Nat} (h : Lw W st) : Lw W (passAttested st ti).2 := by
  show LwP W _
  ok_unfold [Workflow.passAttested]
  repeat' lw_step

theorem Lw.clearRejoinedRound {st : Stepping} {t : Task} {place : Int64} {step : LineStep} (h : Lw W st) :
    Lw W (clearRejoinedRound st t place step) := by
  obtain ⟨rows, linked, hr⟩ := clearRejoinedRound_frame st t place step
  rw [hr]; exact h

theorem Lw.waitVerifying {st : Stepping} {ti : Nat} (h : Lw W st) : Lw W (waitVerifying st ti) := by
  unfold Workflow.waitVerifying
  split <;> exact h

theorem Lw.rejoinAttester {st : Stepping} {ti : Nat} (h : Lw W st) : Lw W (rejoinAttester st ti) := by
  ok_unfold [Workflow.rejoinAttester]
  repeat' lw_step

theorem Lw.takeMerge {st : Stepping} {t : Task} {line : LineStep} {claim : String} {n : Notice}
    (h : Lw W st) : Lw W (takeMerge st t line claim n) := by
  ok_unfold [Workflow.takeMerge]
  repeat' lw_step

theorem Lw.enterReady {st : Stepping} {t : Task} {step : LineStep} {claim reason : String} {mb fromAgent : Bool}
    {c : Handoff} {n : Notice} {failed : FailedInput} {fresh : Bool} (h : Lw W st) :
    Lw W (enterReady st t step claim mb c reason n fromAgent failed fresh) := by
  ok_unfold [Workflow.enterReady]
  repeat' lw_step

theorem Lw.enterMember {st : Stepping} {t : Task} {p : Int64} {mb : Bool} {c : Handoff} {reason : String}
    {told : Notice} {fa : Bool} {fd : FailedInput} (h : Lw W st) : Lw W (enterMember st t p mb c reason told fa fd) := by
  ok_unfold [Workflow.enterMember]
  repeat' lw_step

theorem Lw.enterMembers {t : Task} {mb : Bool} {c : Handoff} {reason : String} :
    ∀ {ps : List Int64} {st : Stepping} {told : Notice}, Lw W st → Lw W (enterMembers st t mb c reason ps told)
  | [], _, _, h => h
  | _ :: ps, _, _, h => by
    simp only [Workflow.enterMembers]
    exact Lw.enterMembers (ps := ps) (Lw.enterMember h)

theorem Lw.enterGroup {st : Stepping} {t : Task} {mb : Bool} {c : Handoff} {reason : String} {n : Notice}
    (h : Lw W st) : Lw W (enterGroup st t mb c reason n) := by
  unfold Workflow.enterGroup
  dsimp only
  exact Lw.enterMembers (Lw.mootAgentTask (lw_update h))

theorem Lw.handMembers {ti : Nat} {start : Owe} :
    ∀ (ps : List Int64) (st : Stepping), Lw W st → Lw W (handMembers ti start ps st)
  | [], _, h => h
  | _ :: ps, st, h => by
    simp only [Workflow.handMembers]
    split
    · exact Lw.handMembers ps st h
    · exact Lw.handMembers ps _ (Lw.enterMember h)

theorem Lw.handGroup {st : Stepping} {ti : Nat} {start : Owe} (h : Lw W st) : Lw W (handGroup st ti start) := by
  unfold Workflow.handGroup
  dsimp only
  exact Lw.handMembers _ _ h

theorem Lw.enter {st : Stepping} {t : Task} {mb : Bool} {c : Handoff} {reason : String} {n : Notice} {fresh : Bool}
    (h : Lw W st) : Lw W (enter st t mb c reason n fresh) := by
  ok_unfold [Workflow.enter]
  repeat' lw_step

theorem Lw.moveOn {st : Stepping} {ti : Nat} {c : Handoff} {n : Notice} {w : StepRecord} (h : Lw W st) :
    Lw W (moveOn st ti c n w) := by
  ok_unfold [Workflow.moveOn]
  repeat' lw_step

theorem Lw.returnInput {st : Stepping} {id : String} {place : Int64} {why : FailedInput} {c : Handoff}
    (h : Lw W st) : Lw W (returnInput st id place why c) := by
  ok_unfold [Workflow.returnInput]
  repeat' lw_step

theorem Lw.returnInputs {st : Stepping} {ids : List String} {base : FailedInput} {c : Handoff}
    (h : Lw W st) : Lw W (returnInputs st ids base c) := by
  ok_unfold [Workflow.returnInputs]
  repeat' lw_step

theorem Lw.holdInputs {st : Stepping} {ids : List String} (h : Lw W st) : Lw W (holdInputs st ids) := by
  induction ids generalizing st with
  | nil => exact h
  | cons id ids ih =>
    unfold Workflow.holdInputs
    exact ih (by split <;> first | exact h | exact Lw.waitVerifying h)

theorem Lw.returnAttested {st : Stepping} {ti : Nat} {c : Handoff} (h : Lw W st) :
    Lw W (returnAttested st ti c).2 := by
  show LwP W _
  ok_unfold [Workflow.returnAttested, Workflow.returnAttestedAt]
  repeat' lw_step

theorem Lw.returnWork {st : Stepping} {ti : Nat} {rt : Int64} {c : Handoff} {reason : String}
    {n : Notice} {w : StepRecord} (h : Lw W st) : Lw W (returnWork st ti rt c reason n w) := by
  ok_unfold [Workflow.returnWork]
  repeat' lw_step

theorem Lw.endHold {st : Stepping} {ti : Nat} {reason : String} {w : StepRecord} (h : Lw W st) :
    Lw W (endHold st ti reason w) := by
  ok_unfold [Workflow.endHold]
  repeat' lw_step

theorem Lw.applyOnMain {st : Stepping} {at' : Core.Time} {ti : Nat} {c : Handoff} {n : Notice} {w : StepRecord}
    {head : String} (h : Lw W st) : Lw W (applyOnMain st at' ti c n w head) := by
  ok_unfold [Workflow.applyOnMain]
  repeat' lw_step

theorem Lw.stuckRound {st : Stepping} {t : Task} {row : Row} {before r : Round} (h : Lw W st) :
    Lw W (stuckRound st t row before r) := by
  ok_unfold [Workflow.stuckRound]
  repeat' lw_step

theorem Lw.settleRound {st : Stepping} {ti : Nat} {row : Row} {before : Round} {at' : Core.Time} {c : Handoff}
    {n : Notice} {w : StepRecord} (h : Lw W st) : Lw W (settleRound st ti row before at' c n w) := by
  ok_unfold [Workflow.settleRound]
  repeat' lw_step

theorem Lw.acceptedMove {st : Stepping} {p : Phase} {t : Task} {n : Nat} (h : Lw W st) :
    Lw W (acceptedMove p t n st) := by
  unfold Lw
  rw [acceptedMove_s]
  exact h

theorem Lw.settlePass {st : Stepping} (h : Lw W st) : Lw W (settlePass st) := by
  ok_unfold [Workflow.settlePass]
  repeat' lw_step

/-- The owner's sign-off pass (INFRA-6532 S4) moves tasks on through `moveOn` and writes no point. -/
theorem Lw.settleSignOffs {st : Stepping} (h : Lw W st) : Lw W (settleSignOffs st) :=
  SignOffRest.settleSignOffs_of (Lw W) (fun _ _ _ _ _ _ _ _ hK => Lw.acceptedMove (Lw.moveOn hK)) st h

/-- The sign-off pass and the attestation pass each preserve the loss points. -/
theorem Lw.settleAttestations {st : Stepping} (h : Lw W st) : Lw W (settleAttestations st) :=
  SettleRepeat.settle_inv_of (Lw W) (fun _ hx => Lw.settlePass hx) (fun _ hx => Lw.settleSignOffs hx) st h

/-- The run end writes the open runs, the owed starts and the effects alone (`RunsEnded`). -/
theorem Lw.endOverRuns {st : Stepping} {p : Option StartPlace} (h : Lw W st) : Lw W (endOverRuns st p) := by
  have hB := SettleRules.runsEnded_endOverRuns st p
  unfold SettleRules.RunsEnded at hB
  rw [hB]
  exact h

theorem Lw.releaseVerifying {st : Stepping} (h : Lw W st) : Lw W (releaseVerifying st) := by
  ok_unfold [Workflow.releaseVerifying, Std.Legacy.Range.forIn_eq_forIn_range']
  repeat' lw_step

theorem Lw.joinCarried {st : Stepping} (h : Lw W st) : Lw W (joinCarried st) := by
  ok_unfold [Workflow.joinCarried, Std.Legacy.Range.forIn_eq_forIn_range']
  repeat' lw_step

theorem Lw.returnLacking {st : Stepping} (h : Lw W st) : Lw W (returnLacking st) := by
  rw [returnLacking_eq]
  split
  · exact h
  · refine lw_run (lw_forIn h fun t _ y hy => lwStep_yield ?_)
    unfold lackingStep
    split
    · split
      · exact Lw.waitVerifying hy
      · rw [← returnInput_moved]
        exact Lw.returnInput hy
    · split
      · exact Lw.rejoinAttester hy
      · exact hy

theorem Lw.moveBack {st : Stepping} {ti : Nat} {target : Int64} {reason : String} {n : Notice} {w : StepRecord}
    (h : Lw W st) : Lw W (moveBack st ti target reason n w) := by
  ok_unfold [Workflow.moveBack]
  repeat' lw_step

/-! ## Reports and pull request facts on joined steps -/

theorem Lw.forgetMember {st : Stepping} {task : String} {place : Int64} (h : Lw W st) :
    Lw W (forgetMember st task place) := by
  unfold Workflow.forgetMember
  split <;> exact h

theorem Lw.startMemberWait {st : Stepping} {ti i : Nat} (h : Lw W st) : Lw W (startMemberWait st ti i) := by
  ok_unfold [Workflow.startMemberWait]
  repeat' lw_step

theorem Lw.startWaitingMembers {st : Stepping} {ti : Nat} {inputWaiters : List AgentWaiter} (h : Lw W st) :
    Lw W (startWaitingMembers st ti inputWaiters) := by
  ok_unfold [Workflow.startWaitingMembers]
  repeat' lw_step

private theorem lw_foldl {α : Type} {f : Stepping → α → Stepping} {st : Stepping}
    (l : List α) (h : Lw W st) (hf : ∀ st a, Lw W st → Lw W (f st a)) : Lw W (l.foldl f st) := by
  induction l generalizing st with
  | nil => exact h
  | cons a l ih => exact ih (hf st a h)

theorem Lw.endRunStopped {st : Stepping} {r : OpenRun} (h : Lw W st) : Lw W (endRunStopped st r) := by
  ok_unfold [Workflow.endRunStopped]
  repeat' lw_step

theorem Lw.endRerunRuns {st : Stepping} {task : String} {reruns : List (MemberReport × String)} (h : Lw W st) :
    Lw W (endRerunRuns st task reruns) := by
  unfold Workflow.endRerunRuns
  dsimp only
  exact lw_foldl (f := endRunStopped) _ h (fun _ _ h => Lw.endRunStopped h)

theorem Lw.rerunEach {ti : Nat} :
    ∀ (ms : List (MemberReport × String)) (st : Stepping), Lw W st → Lw W (rerunEach st ti ms)
  | [], _, h => h
  | (_, _) :: ms, _, h => by
    simp only [Workflow.rerunEach]
    exact Lw.rerunEach ms _ (Lw.enterMember h)

theorem Lw.rerunMembers {st : Stepping} {ti : Nat} {reports stale : List MemberReport} {head : String}
    (h : Lw W st) : Lw W (rerunMembers st ti reports stale head) := by
  unfold Workflow.rerunMembers
  dsimp only
  exact Lw.rerunEach _ _ (Lw.endRerunRuns (lw_update h))

theorem Lw.enterGroupAgain {st : Stepping} {ti : Nat} {place : Int64} (h : Lw W st) :
    Lw W (enterGroupAgain st ti place) := by
  ok_unfold [Workflow.enterGroupAgain]
  repeat' lw_step

theorem Lw.endGroupRunsLoop {t : Task} {carried : MemberReport} {target : Int64} :
    ∀ (ms : List MemberReport) (acc : Stepping × Notice × StepRecord), Lw W acc.1 →
      Lw W (endGroupRunsLoop t carried target ms acc).1
  | [], _, h => h
  | m :: ms, (st, ended, worked), h => by
    have ht : ∀ n, Lw W (if ms.isEmpty then st else tellEnded st n) := fun n =>
      lw_ite h (Lw.tellEnded h)
    by_cases hp : (m.place == carried.place) = true
    · simp only [Workflow.endGroupRunsLoop, hp, ↓reduceIte]
      exact Lw.endGroupRunsLoop ms _ (ht _)
    · simp only [Workflow.endGroupRunsLoop, hp, Bool.false_eq_true, ↓reduceIte]
      exact Lw.endGroupRunsLoop ms _ (lw_emit (ht _))

theorem Lw.endGroupRuns {st : Stepping} {t : Task} {reports : List MemberReport} {carried : MemberReport}
    {target : Int64} (h : Lw W st) : Lw W (endGroupRuns st t reports carried target).1 :=
  Lw.endGroupRunsLoop reports (st, default, default) h

theorem Lw.endMembersHeld {t : Task} :
    ∀ (ms : List MemberReport) (st : Stepping), Lw W st → Lw W (endMembersHeld t ms st)
  | [], _, h => h
  | _ :: ms, _, h => by
    simp only [Workflow.endMembersHeld]
    exact Lw.endMembersHeld ms _ (lw_emit h)

theorem Lw.holdAttestedAt {st : Stepping} {ti : Nat} {place : Int64} (h : Lw W st) :
    Lw W (holdAttestedAt st ti place).2.2.2 := by
  simp only [Workflow.holdAttestedAt, id_run, id_pure, id_bind, ↓pairMatch]
  split
  · exact h
  · split
    · exact h
    · exact lw_forIn (Lw.waitAttestation h) (fun _ _ _ hy => lwStep_yield (Lw.tellInputHead hy))

theorem Lw.holdMembersAttested {ti : Nat} :
    ∀ (ms : List MemberReport) (acc : Stepping × Bool × List GroupFailure), Lw W acc.1 →
      Lw W (holdMembersAttested ti ms acc).1
  | [], _, h => h
  | m :: ms, (st, held, failures), h => by
    by_cases hp : m.passed = true
    · simp only [Workflow.holdMembersAttested, hp, Bool.not_true, Bool.false_eq_true, ↓reduceIte]
      exact Lw.holdMembersAttested ms _ h
    · simp only [Workflow.holdMembersAttested, hp, Bool.not_false, ↓reduceIte, Bool.false_eq_true]
      exact Lw.holdMembersAttested ms _ (Lw.holdAttestedAt h)

theorem Lw.returnFailedInput {st : Stepping} {task : String} {f : GroupFailure} {c : Handoff} (h : Lw W st) :
    Lw W (returnFailedInput st task f c) := by
  unfold Workflow.returnFailedInput
  dsimp only
  split
  · exact h
  · exact Lw.returnInput h

theorem Lw.returnGroupAttested {st : Stepping} {ti : Nat} {reports : List MemberReport} (h : Lw W st) :
    Lw W (returnGroupAttested st ti reports).2 := by
  unfold Workflow.returnGroupAttested
  dsimp only
  split
  · exact h
  · split
    · exact h
    · let held := holdMembersAttested ti reports (st, false, [])
      have hc : Lw W { held.1 with carry := groupReportsOf reports } :=
        Lw.holdMembersAttested reports (st, false, []) h
      have hr := lw_foldl held.2.2 hc (fun _ f hf =>
        Lw.returnFailedInput (task := (st.s.tasks.getD ti default).id)
          (c := carriedReport (carriedOf reports true)) (f := f) hf)
      exact Lw.endMembersHeld reports _ (lw_update hr)

theorem Lw.tellGroupFailuresOnMain {st : Stepping} {t : Task} {reports : List MemberReport} (h : Lw W st) :
    Lw W (tellGroupFailuresOnMain st t reports) := by
  unfold Workflow.tellGroupFailuresOnMain
  apply lw_foldl _ h
  intro st m hm
  ok_unfold [Workflow.tellGroupFailureOnMain]
  repeat' lw_step

theorem Lw.returnGroup {st : Stepping} {ti : Nat} {reports : List MemberReport} (h : Lw W st) :
    Lw W (returnGroup st ti reports) := by
  unfold Workflow.returnGroup
  dsimp only
  split
  · exact Lw.tellGroupFailuresOnMain h
  · split
    · exact Lw.returnGroupAttested h
    · exact Lw.returnWork (lw_update (Lw.endGroupRuns h))

theorem Lw.passGroup {st : Stepping} {ti : Nat} {reports : List MemberReport} (h : Lw W st) :
    Lw W (passGroup st ti reports) := by
  unfold Workflow.passGroup
  dsimp only
  exact Lw.moveOn (lw_update (Lw.endGroupRuns h))

theorem Lw.settleGroup {st : Stepping} {ti : Nat} {inputWaiters : List AgentWaiter} (h : Lw W st) :
    Lw W (settleGroup st ti inputWaiters) := by
  unfold Workflow.settleGroup
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run]
  repeat' first
    | exact h
    | exact Lw.startWaitingMembers h
    | exact Lw.rerunMembers h
    | exact Lw.enterGroupAgain h
    | exact Lw.returnGroup h
    | exact Lw.passGroup h
    | split

theorem Lw.afterMemberReport {st : Stepping} {ti : Nat} {first : Int64} {inputWaiters : List AgentWaiter}
    (h : Lw W st) : Lw W (afterMemberReport st ti first inputWaiters) := by
  unfold Workflow.afterMemberReport
  dsimp only
  apply lw_ite
  · exact Lw.settleAttestations (lw_ite (Lw.settleGroup (Lw.forgetMember (lw_update h))) (lw_update h))
  · exact lw_ite (Lw.settleGroup (Lw.forgetMember (lw_update h))) (lw_update h)

theorem Lw.releaseImplementation {st : Stepping} {ti : Nat} {tells : Bool} (h : Lw W st) :
    Lw W (releaseImplementation st ti tells) := by
  ok_unfold [Workflow.releaseImplementation]
  repeat' lw_step

theorem Lw.releaseGroupMembers {t : Task} {ti : Nat} {tells : Bool} {inputWaiters : List AgentWaiter} :
    ∀ (ps : List Int64) (st : Stepping), Lw W st → Lw W (releaseGroupMembers t ti tells inputWaiters ps st)
  | [], _, h => Lw.settleGroup h
  | p :: ps, st, h => by
    simp only [Workflow.releaseGroupMembers]
    split
    · have hm : Lw W { st with
          s.tasks := putTask st.s.tasks ti (memberView (st.s.tasks.getD ti default) p),
          group := some { place := p } } := h
      split
      · exact Lw.afterMemberReport (Lw.releaseImplementation hm)
      · exact Lw.releaseGroupMembers ps _ (Lw.afterMemberReport (Lw.releaseImplementation hm))
    · exact Lw.releaseGroupMembers ps st h

theorem Lw.releaseGroupImplementation {st : Stepping} {ti : Nat} {tells : Bool} {inputWaiters : List AgentWaiter}
    (h : Lw W st) : Lw W (releaseGroupImplementation st ti tells inputWaiters) := by
  unfold Workflow.releaseGroupImplementation
  split
  · exact Lw.releaseGroupMembers _ _ h
  · exact Lw.settleGroup h

/-! ## Every event but the lost worker -/

/-- The output of an event keeps `s`'s kept points. -/
def LwKept (s : State) (out : State × List Effect) : Prop := out.1.lostWorkers = s.lostWorkers

theorem lwKept_of {s : State} {st : Stepping} (h : Lw s.lostWorkers st) : LwKept s (st.s, st.effects) := h

theorem lwKept_refuse {s : State} {st : Stepping} {status : Int64} {code w : String} {unspent : Bool}
    (h : Lw s.lostWorkers st) : LwKept s (refuse st status code w unspent) := by
  unfold refuse emit
  exact h

theorem lwKept_same (s : State) : LwKept s (s, []) := rfl

theorem Reach.lw {s : State} {t : Core.Time} {r : Report} {st : Stepping} (h : Reach s t r st) :
    Lw s.lostWorkers st := by
  induction h with
  | base row g h =>
    subst h
    unfold takenWith
    exact Lw.closeOwed rfl
  | keep _ _ _ ih => exact Lw.keepAttestations ih
  | merger _ _ ih => exact Lw.mergerCompleted ih
  | plain f _ _ ih => exact lw_emit ih
  | rows _ _ ih => exact ih
  | moveOn _ _ _ _ _ ih => exact Lw.moveOn ih
  | returnWork _ _ _ _ _ _ _ ih => exact Lw.returnWork ih
  | settleRound _ _ _ _ _ _ _ _ ih => exact Lw.settleRound ih
  | lateReview _ _ _ _ _ ih => exact Lw.tellLateReview ih
  | pullRequest _ _ _ _ ih => exact Lw.tellPullRequestAtAnotherHead ih
  | ite _ _ iha ihb => exact lw_ite iha ihb

private theorem reportOn_lw (s : State) (t : Core.Time) (r : Report) (g : Option GroupTake) :
    Lw W { s, effects := [], «at» := t, group := g } →
    Lw W (reportOn { s, effects := [], «at» := t, group := g } r) := by
  intro h
  have h0 : Lw s.lostWorkers { s, effects := [], «at» := t, group := g } := rfl
  suffices hk : LwKept s (reportOn { s, effects := [], «at» := t, group := g } r).out from Eq.trans hk h
  rcases report_cases s r with h | h | h | h | h | h | h | h | h | ⟨hJ, hRL⟩ | h
  · rw [reportOn_invalidReturnTo h]; exact lwKept_refuse h0
  · rw [reportOn_noRun h]
    unfold servesNoRun
    simp only [Id.run_pure, Id.run_bind]
    split
    · exact lwKept_refuse h0
    · split
      · exact lwKept_refuse h0
      · exact lwKept_refuse h0
  · obtain ⟨w, hw⟩ := reportOn_stale (t := t) (g := g) h
    rw [hw]; exact lwKept_refuse (Lw.spend h0)
  · obtain ⟨code, w, hw⟩ := reportOn_noTask (t := t) (g := g) h
    rw [hw]; exact lwKept_refuse (Lw.spend h0)
  · obtain ⟨w, hw⟩ := reportOn_author (t := t) (g := g) h
    rw [hw]; exact lwKept_refuse h0
  · obtain ⟨w, hw⟩ := reportOn_superseded (t := t) (g := g) h
    rw [hw]; exact lwKept_refuse h0
  · obtain ⟨code, w, hw⟩ := reportOn_ahead (t := t) (g := g) h
    rw [hw]; exact lwKept_refuse h0
  · obtain ⟨w, hw⟩ := reportOn_behind (t := t) (g := g) h
    rw [hw]
    exact lwKept_refuse (lw_ite (lw_ite (lw_emit h0) (Lw.owe h0)) h0)
  · obtain ⟨w, hw⟩ := reportOn_stalePlace (t := t) (g := g) h
    rw [hw]; exact lwKept_refuse h0
  · rcases reportOn_later (t := t) (g := g) hJ hRL with ⟨code, w, hw⟩ | ⟨status, code, w, hw⟩
    · rw [hw]; exact lwKept_refuse (Lw.spend h0)
    · rw [hw]; exact lwKept_refuse h0
  · cases g with
    | none =>
      obtain ⟨st, hR, hout⟩ := reportOn_taken (t := t) h
      rw [hout]
      exact lwKept_of (Lw.settleAttestations hR.lw)
    | some g =>
      obtain ⟨st, hR, hout⟩ := reportOn_takenUnder (t := t) g h
      rw [hout]
      exact lwKept_of hR.lw

theorem report_lwKept (s : State) (t : Core.Time) (r : Report) : LwKept s (report s t r) := by
  unfold report
  dsimp only
  split
  · exact lwKept_of (reportOn_lw s t r none rfl)
  · split
    · unfold lateMember
      split
      · exact lwKept_of (reportOn_lw s t r none rfl)
      · dsimp only
        split
        · exact lwKept_of (Lw.afterMemberReport (reportOn_lw _ t r _ rfl))
        · exact lwKept_refuse (lw_init s t)
    · exact lwKept_of (Lw.afterMemberReport (reportOn_lw _ t r _ rfl))

theorem pullRequestEvent_lwKept (s : State) (t : Core.Time) (p : PullRequestEvent) :
    LwKept s (pullRequestEvent s t p) := by
  have h0 : Lw s.lostWorkers { s := { s with pullRequest := p.pullRequest }, effects := [], «at» := t } := rfl
  unfold pullRequestEvent
  dsimp only [Id.run, pure, bind]
  split
  · exact lwKept_of (lw_ite (Lw.releaseGroupImplementation h0) h0)
  · split
    · exact lwKept_same s
    · split
      · exact rfl
      · split
        · exact rfl
        · exact lwKept_of (Lw.releaseImplementation h0)

theorem lwKept_fst {s : State} {out : State × List Effect} {st : Stepping} (hout : out.1 = st.s)
    (h : Lw s.lostWorkers st) : LwKept s out := by
  unfold LwKept
  rw [hout]
  exact h

/-- One pass of a loop over the held starts: what it hands on keeps the frame. -/
macro "lw_pass" : tactic => `(tactic| (
  intro _ _ b hb
  repeat' split
  all_goals dsimp only [Id.run, ForInStep.value]
  all_goals repeat' lw_step))

theorem agentAvailable_lwKept (s : State) (t : Core.Time) (generation : Int64) (point : Option WorkPoint) :
    LwKept s (agentAvailable s t generation point) := by
  have h0 : Lw s.lostWorkers { s, effects := [], «at» := t } := lw_init s t
  unfold agentAvailable
  split
  · exact lwKept_same s
  · simp only [id_bind, id_pure, id_run]
    split
    · split
      · refine lwKept_fst rfl (forIn_inv (fun b : Stepping × Nat => Lw s.lostWorkers b.1) h0 ?_)
        lw_pass
      · refine lwKept_fst rfl (forIn_inv (fun b : Stepping × Nat => Lw s.lostWorkers b.1)
          (forIn_inv (fun b : Stepping × Nat => Lw s.lostWorkers b.1) h0 ?_) ?_)
        · lw_pass
        · lw_pass
    · split
      · exact lwKept_fst rfl h0
      · refine lwKept_fst rfl (forIn_inv (fun b : Stepping × Nat => Lw s.lostWorkers b.1) h0 ?_)
        lw_pass

theorem awaitAgent_lwKept (s : State) (t : Core.Time) (start : Owe) : LwKept s (awaitAgent s t start) := by
  have h0 : Lw s.lostWorkers { s, effects := [], «at» := t } := lw_init s t
  rcases AwaitAgentRepeat.awaitAgent_cases s t start with h | ⟨ti, stp, -, -, -, -, h⟩ |
      ⟨ti, stp, since, -, -, -, h⟩ | ⟨ti, stp, -, -, h⟩ <;> rw [h]
  · exact lwKept_same s
  · exact lwKept_of (Lw.enterReady (st := { s, effects := [], «at» := t, carry := start.groupReports }) h0)
  · exact lwKept_of (Lw.waitAgent (Lw.forgetRunningAgent (Lw.mootOwed h0)))
  · exact lwKept_of (Lw.handGroup h0)

theorem settle_lwKept (s : State) (t : Core.Time) : LwKept s (settle s t) :=
  lwKept_of (Lw.returnLacking (Lw.joinCarried (Lw.endOverRuns
    (Lw.settleAttestations (Lw.releaseVerifying (lw_init s t))))))

theorem settleStart_lwKept (s : State) (t : Core.Time) (p : StartPlace) : LwKept s (settleStart s t p) :=
  lwKept_of (Lw.endOverRuns (lw_init s t))

/-- Sign-off refuses or writes the acceptance row and settles it. Neither path writes a loss point. -/
theorem signOff_lwKept (s : State) (t : Core.Time) (task : String) : LwKept s (signOff s t task) := by
  unfold signOff
  dsimp only
  split
  · exact lwKept_refuse (lw_init s t)
  · refine lwKept_of (Lw.settleAttestations ?_)
    exact rfl

theorem backward_lwKept (s : State) (t : Core.Time) (b : Backward) : LwKept s (backward s t b) := by
  have h0 : Lw s.lostWorkers { s, effects := [], «at» := t } := lw_init s t
  unfold backward
  split
  · exact lwKept_refuse h0
  · refine lwKept_of ?_
    unfold applyBackward
    dsimp only
    refine lw_ite (Lw.moveBack ?_) (lw_emit (Lw.moveBack ?_)) <;> split <;> first | exact lw_emit h0 | exact h0

/-- A retry's decision carries no point of a lost worker: it is no re-owe with a point and no stop. -/
theorem retryJudge_no_point (s : State) (t : Core.Time) (r : Retry) :
    (∀ o p, retryJudge s t r ≠ .reowe o (some p)) ∧ (∀ o p l, retryJudge s t r ≠ .stopped o p l) := by
  constructor <;> intros <;> unfold retryJudge retryScoped retryEntered <;> dsimp only <;> repeat' split <;> simp

/-- A decision that keeps no point keeps the kept points. -/
theorem restartOut_lwKept (s : State) (t : Core.Time) (j : Restart) (hr : ∀ o p, j ≠ .reowe o (some p))
    (hs : ∀ o p l, j ≠ .stopped o p l) : LwKept s (restartOut s t j) := by
  have h0 : Lw s.lostWorkers { s, effects := [], «at» := t } := lw_init s t
  cases j with
  | refused status code words => exact lwKept_refuse h0
  | nothing => exact lwKept_same s
  | rehold ti start since => exact lwKept_of (Lw.waitAgent (Lw.forgetRunningAgent (Lw.mootOwed h0)))
  | reowe o lost =>
    cases lost with
    | none => exact lwKept_of (Lw.owe h0)
    | some p => exact absurd rfl (hr o p)
  | resend o => exact lwKept_of (lw_emit h0)
  | enter ti fresh reason => exact lwKept_of (Lw.enter h0)
  | stopped o p l => exact absurd rfl (hs o p l)
  | awaitChildren ti reason => exact lwKept_of (Lw.awaitChildren h0)

/-- **Only a lost worker writes the kept points**: every other event leaves `State.lostWorkers` as it stood. -/
theorem step_lostWorkers (s : State) (e : Event) (hk : e.kind ≠ EventWorkerLost) :
    (step s e).1.lostWorkers = s.lostWorkers := by
  show LwKept s (step s e)
  unfold step
  by_cases h1 : (e.kind == EventReport) = true
  · rw [if_pos h1]; exact report_lwKept s e.«at» e.report
  rw [if_neg h1]
  by_cases h2 : (e.kind == EventDelivered) = true
  · rw [if_pos h2]; exact lwKept_of (Lw.closeOwed (lw_init s 0))
  rw [if_neg h2]
  by_cases h3 : (e.kind == EventPullRequest) = true
  · rw [if_pos h3]; exact pullRequestEvent_lwKept s e.«at» e.pullRequest
  rw [if_neg h3]
  by_cases h4 : (e.kind == EventAgentAvailable) = true
  · rw [if_pos h4]; exact agentAvailable_lwKept s e.«at» e.agentGeneration none
  rw [if_neg h4]
  by_cases h5 : (e.kind == EventAwaitAgent) = true
  · rw [if_pos h5]; exact awaitAgent_lwKept s e.«at» e.agentStart
  rw [if_neg h5]
  by_cases h6 : (e.kind == EventSettle) = true
  · rw [if_pos h6]; exact settle_lwKept s e.«at»
  rw [if_neg h6]
  by_cases h7 : (e.kind == EventSettleStart) = true
  · rw [if_pos h7]; exact settleStart_lwKept s e.«at» e.starting
  rw [if_neg h7]
  by_cases h8 : (e.kind == EventWorkPoint && e.point.kind == "start") = true
  · rw [if_pos h8]; exact agentAvailable_lwKept s e.«at» s.generation (some e.point)
  rw [if_neg h8]
  by_cases h9 : (e.kind == EventBackward) = true
  · rw [if_pos h9]; exact backward_lwKept s e.«at» e.backward
  rw [if_neg h9]
  by_cases h10 : (e.kind == EventRetry) = true
  · rw [if_pos h10]
    exact restartOut_lwKept s e.«at» _ (retryJudge_no_point s e.«at» e.retry).1
      (retryJudge_no_point s e.«at» e.retry).2
  rw [if_neg h10]
  by_cases h11 : (e.kind == EventWorkerLost) = true
  · exact absurd (by simpa using h11) hk
  rw [if_neg h11]
  by_cases h12 : (e.kind == EventSignOff) = true
  · rw [if_pos h12]; exact signOff_lwKept s e.«at» e.signOffTask
  rw [if_neg h12]
  exact lwKept_same s

end Workflow

/-- info: 'Workflow.step_lostWorkers' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.step_lostWorkers
