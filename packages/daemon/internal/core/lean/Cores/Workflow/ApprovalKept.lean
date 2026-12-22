import Cores.Workflow.StartOneDecider
import Cores.Workflow.SettleRules
import Cores.Workflow.C5Settle

/-!
# The approval and its head binding through the workflow

`Ak F st` tracks the exact approval and, while it reads no, the shape of the merger's
mark. The message writer `tellMergerApproval` preserves the checked approval. The
wrapper `tellMerger` can discard an approval not backed by a completion and recover
only from the selected reviewer's approving completion at the live head.
-/

namespace Workflow

set_option linter.unusedSimpArgs false

/-! ## The frame -/

/-- Shape of the original, cleared, hold or merge mark. This does not identify the write that changed it. -/
def MergerMark (m0 m : String) : Prop :=
  m = m0 ∨ m = "" ∨ ∃ h, m = "hold" ++ "@" ++ h ∨ m = "merge" ++ "@" ++ h

/-- What a walk keeps of the own pull request: its approval, and the merger's mark it started from. -/
structure Frame where
  approval : Approval
  mark : String

/-- The frame of a step's input `s`. -/
def Frame.of (s : State) : Frame := ⟨s.pullRequest.approval, s.pullRequest.mergerTold⟩

/-- Keep the exact approval and record the shape of any new mark when the approval reads no. -/
def Ak (F : Frame) (st : Stepping) : Prop :=
  st.s.pullRequest.approval = F.approval ∧ (F.approval.yes = false → MergerMark F.mark st.s.pullRequest.mergerTold)

def AkP (A : Frame) (p : Bool × Stepping) : Prop := Ak A p.2

def AkStep (A : Frame) : ForInStep Stepping → Prop
  | .yield y => Ak A y
  | .done y => Ak A y

def AkStepM (A : Frame) {β : Type} : ForInStep (Stepping × β) → Prop
  | .yield z => Ak A z.1
  | .done z => Ak A z.1

def OptAk (A : Frame) (o : Option (Bool × Stepping)) : Prop := ∀ r, o = some r → AkP A r

def OptAkStep (A : Frame) {β : Type} : ForInStep (Option (Bool × Stepping) × β) → Prop
  | .yield z => OptAk A z.1
  | .done z => OptAk A z.1

variable {A : Frame}

theorem ak_init (s : State) (t : Core.Time) : Ak (Frame.of s) { s, effects := [], «at» := t } :=
  ⟨rfl, fun _ => Or.inl rfl⟩

/-- A write that preserves both components keeps the frame. -/
theorem ak_eq {st : Stepping} (h : st.s.pullRequest.approval = A.approval)
    (hm : A.approval.yes = false → MergerMark A.mark st.s.pullRequest.mergerTold) : Ak A st := ⟨h, hm⟩

theorem ak_emit {st : Stepping} {f : Effect} (h : Ak A st) : Ak A (emit st f).2 := by
  unfold emit
  exact h

theorem ak_ite {a b : Stepping} {c : Prop} [Decidable c] (ha : Ak A a) (hb : Ak A b) : Ak A (if c then a else b) := by
  split
  · exact ha
  · exact hb

/-- A write of a stepping whose pull request keeps the input's approval and the merger's mark, whatever else it writes:
`ak_step` closes both side goals by `rfl`, as a write like `{ st with s.rows := rows }` keeps `.approval` and
`.mergerTold` definitionally. -/
theorem ak_update {x : Stepping} {issue tree owner : String} {generation : Int64} {lingers mergerOwed : Bool}
    {receipts : List MergerReceipt} {attests : Bool} {evidence : List Attestation} {told : List Told}
    {pullRequest : PullRequest} {implementer : String} {movedAt : Core.Time} {tasks : List Task} {runs : List Run}
    {rows : List Row} {applied : List Applied} {owed : List Owed} {lastEffect : Core.EffectID} {planRoles : List String}
    {outOfWorkflow : Bool} {ownArchitect : String} {childrenWait : ChildrenWait} {childrenWaitedAt : Core.Time}
    {openChildren : List OpenChild} {beneath : List String} {resting : List RestingRoot} {linked : List PullRequest}
    {closeHeld : Bool} {entries : List RoleEntry} {agentWaiters : List AgentWaiter} {runningAgentsKnown : Bool}
    {runningAgents : List AgentOccupant} {openRuns : List OpenRun} {treeWaits mergeCannotLand : Bool}
    {effects : List Effect} {at' : Core.Time}
    (h : Ak A x) (hp : pullRequest.approval = x.s.pullRequest.approval)
    (hm : pullRequest.mergerTold = x.s.pullRequest.mergerTold) :
    Ak A ⟨⟨issue, tree, generation, owner, lingers, mergerOwed, receipts, attests, evidence, told,
      pullRequest, implementer, movedAt, tasks, runs, rows, applied, owed, lastEffect, planRoles, outOfWorkflow,
      ownArchitect, childrenWait, childrenWaitedAt, openChildren, beneath, resting, linked, closeHeld, entries,
      agentWaiters, runningAgentsKnown, runningAgents, openRuns, treeWaits, mergeCannotLand⟩, effects, at'⟩ :=
  ⟨hp.trans h.1, fun hy => hm ▸ h.2 hy⟩

theorem ak_bind {m : Id Stepping} {k : Stepping → Id Stepping} (hm : Ak A m) (hk : ∀ y, Ak A y → Ak A (k y)) :
    Ak A (m >>= k) := hk _ hm

theorem akP_bind {m : Id Stepping} {k : Stepping → Id (Bool × Stepping)} (hm : Ak A m)
    (hk : ∀ y, Ak A y → AkP A (k y)) : AkP A (m >>= k : Id (Bool × Stepping)) := hk _ hm

theorem ak_pure {x : Stepping} (h : Ak A x) : Ak A (pure x : Id Stepping) := h

theorem ak_run {x : Id Stepping} (h : Ak A x) : Ak A (Id.run x) := h

theorem akP_run {x : Id (Bool × Stepping)} (h : AkP A x) : AkP A (Id.run x) := h

theorem akP_pure {b : Bool} {x : Stepping} (h : Ak A x) : AkP A (pure (b, x) : Id (Bool × Stepping)) := h

theorem akP_mk {b : Bool} {x : Stepping} (h : Ak A x) : AkP A (b, x) := h

theorem akP_ite {a b : Id (Bool × Stepping)} {c : Prop} [Decidable c] (ha : AkP A a) (hb : AkP A b) :
    AkP A (if c then a else b) := by
  split
  · exact ha
  · exact hb

theorem ak_forIn {α : Type} {init : Stepping} {l : List α} {f : α → Stepping → Id (ForInStep Stepping)}
    (h0 : Ak A init) (hf : ∀ a ∈ l, ∀ y, Ak A y → AkStep A (f a y)) : Ak A (forIn l init f) := by
  induction l generalizing init with
  | nil => exact h0
  | cons a l ih =>
    rw [List.forIn_cons]
    have h1 := hf a List.mem_cons_self init h0
    generalize f a init = m at h1 ⊢
    cases m with
    | yield y => exact ih h1 fun b hb => hf b (List.mem_cons_of_mem _ hb)
    | done y => exact h1

theorem ak_forIn_fst {α β : Type} {init : Stepping × β} {l : List α}
    {f : α → Stepping × β → Id (ForInStep (Stepping × β))} (h0 : Ak A init.1)
    (hf : ∀ a ∈ l, ∀ y : Stepping × β, Ak A y.1 → AkStepM A (f a y)) : Ak A (Id.run (forIn l init f)).1 := by
  induction l generalizing init with
  | nil => exact h0
  | cons a l ih =>
    rw [List.forIn_cons]
    have h1 := hf a List.mem_cons_self init h0
    generalize f a init = m at h1 ⊢
    cases m with
    | yield y => exact ih h1 fun b hb => hf b (List.mem_cons_of_mem _ hb)
    | done y => exact h1

theorem ak_bind_fst {β : Type} {m : Id (Stepping × β)} {k : Stepping × β → Id Stepping} (hm : Ak A (Id.run m).1)
    (hk : ∀ y : Stepping × β, Ak A y.1 → Ak A (k y)) : Ak A (m >>= k : Id Stepping) := hk _ hm

theorem akStepM_yield {β : Type} {a : Stepping} {b : β} (h : Ak A a) :
    AkStepM A (pure (ForInStep.yield ⟨a, b⟩) : Id _) := h

theorem akStepM_done {β : Type} {a : Stepping} {b : β} (h : Ak A a) :
    AkStepM A (pure (ForInStep.done ⟨a, b⟩) : Id _) := h

theorem akStepM_yield_var {β : Type} {y : Stepping × β} (h : Ak A y.1) :
    AkStepM A (pure (ForInStep.yield y) : Id _) := h

theorem akStepM_done_var {β : Type} {y : Stepping × β} (h : Ak A y.1) :
    AkStepM A (pure (ForInStep.done y) : Id _) := h

theorem akStep_bind {m : Id Stepping} {k : Stepping → Id (ForInStep Stepping)} (hm : Ak A m)
    (hk : ∀ y, Ak A y → AkStep A (k y)) : AkStep A (m >>= k : Id (ForInStep Stepping)) := hk _ hm

theorem akStep_yield {y : Stepping} (h : Ak A y) : AkStep A (pure (ForInStep.yield y) : Id _) := h

theorem akStep_done {y : Stepping} (h : Ak A y) : AkStep A (pure (ForInStep.done y) : Id _) := h

theorem akStep_ite {a b : Id (ForInStep Stepping)} {c : Prop} [Decidable c] (ha : AkStep A a) (hb : AkStep A b) :
    AkStep A (if c then a else b) := by
  split
  · exact ha
  · exact hb

theorem optAk_forIn {α β : Type} {init : Option (Bool × Stepping) × β} {l : List α}
    {f : α → Option (Bool × Stepping) × β → Id (ForInStep (Option (Bool × Stepping) × β))}
    (h0 : OptAk A init.1) (hf : ∀ a ∈ l, ∀ y : Option (Bool × Stepping) × β, OptAk A y.1 → OptAkStep A (f a y)) :
    OptAk A (Id.run (forIn l init f)).1 := by
  induction l generalizing init with
  | nil => exact h0
  | cons a l ih =>
    rw [List.forIn_cons]
    have h1 := hf a List.mem_cons_self init h0
    generalize f a init = m at h1 ⊢
    cases m with
    | yield y => exact ih h1 fun b hb => hf b (List.mem_cons_of_mem _ hb)
    | done y => exact h1

theorem akP_bind_early {β : Type} {m : Id (Option (Bool × Stepping) × β)}
    {k : Option (Bool × Stepping) × β → Id (Bool × Stepping)}
    (hm : OptAk A (Id.run m).1) (hk : ∀ y : Option (Bool × Stepping) × β, OptAk A y.1 → AkP A (k y)) :
    AkP A (m >>= k : Id (Bool × Stepping)) := hk _ hm

theorem optAkStep_done {β : Type} {b : Bool} {x : Stepping} {c : β} (h : Ak A x) :
    OptAkStep A (pure (ForInStep.done (some (b, x), c)) : Id _) := by
  intro r hr
  cases hr
  exact h

theorem optAkStep_yield_none {β : Type} {c : β} : OptAkStep A (pure (ForInStep.yield (none, c)) : Id _) := by
  intro r hr
  cases hr

theorem optAkStep_yield_same {β : Type} {o : Option (Bool × Stepping)} {c : β} (h : OptAk A o) :
    OptAkStep A (pure (ForInStep.yield (o, c)) : Id _) := h

theorem optAk_some {o : Option (Bool × Stepping)} {r : Bool × Stepping} (h : OptAk A o) (hr : o = some r) :
    AkP A (pure r : Id (Bool × Stepping)) := h r hr

theorem optAk_none : OptAk A none := by
  intro r hr
  cases hr

theorem ak_emit' {st : Stepping} {f : Effect} (h : Ak A st) : Ak A (emit st f).2 := ak_emit h

open Lean Elab Tactic Meta in
/-- One step of `Ak`, `AkP` or `AkStep` by the head of the term the goal names (`rf_step`'s walk, `StartRunFrame.lean`).
A record write of a stepping goes through `ak_update`, its two side goals closed by `rfl`, which also names the stepping
it writes. -/
elab "ak_step" : tactic => do
  let tgt ← withTransparency .none <| whnf (← instantiateMVars (← getMainTarget))
  if tgt.isForall then
    evalTactic (← `(tactic| intros))
    return
  unless tgt.isApp do
    throwError "ak_step: expected an applied approval frame predicate"
  let pred := tgt.getAppFn.constName?
  let x := tgt.appArg!.consumeMData
  if x.isFVar then
    evalTactic (← `(tactic| assumption))
    return
  if x.isLet then
    evalTactic (← `(tactic| dsimp only))
    return
  if pred == some ``Workflow.OptAk then
    evalTactic (← `(tactic| first | exact optAk_none | apply optAk_forIn))
    return
  if pred == some ``Workflow.AkStepM then
    let y := x.appArg!
    match y.getAppFn.constName? with
    | some ``ForInStep.done =>
      evalTactic (← `(tactic| first | apply akStepM_done_var; assumption | apply akStepM_done))
    | some ``ForInStep.yield =>
      evalTactic (← `(tactic| first | apply akStepM_yield_var; assumption | apply akStepM_yield))
    | _ => evalTactic (← `(tactic| split))
    return
  if pred == some ``Workflow.OptAkStep then
    let y := x.appArg!
    match y.getAppFn.constName? with
    | some ``ForInStep.done => evalTactic (← `(tactic| apply optAkStep_done))
    | some ``ForInStep.yield =>
      evalTactic (← `(tactic| first | exact optAkStep_yield_none | apply optAkStep_yield_same))
    | _ => evalTactic (← `(tactic| split))
    return
  let n := match x with
    | .proj ``Prod 1 _ => some ``Prod.snd
    | _ => x.getAppFn.constName?
  let env ← getEnv
  let t ← (match n with
    | some ``ite =>
      if pred == some ``Workflow.Ak then `(tactic| first | apply ak_ite | split)
      else if pred == some ``Workflow.AkP then `(tactic| first | apply akP_ite | split)
      else if pred == some ``Workflow.AkStep then `(tactic| first | apply akStep_ite | split)
      else `(tactic| split)
    | some ``dite => `(tactic| split)
    | some c =>
      if isMatcherCore env c then `(tactic| split)
      else if c == ``Bind.bind then
        if pred == some ``Workflow.AkP then `(tactic| first | apply akP_bind | apply akP_bind_early)
        else if pred == some ``Workflow.AkStep then `(tactic| apply akStep_bind)
        else `(tactic| first | apply ak_bind | apply ak_bind_fst)
      else if c == ``ForIn.forIn then `(tactic| apply ak_forIn)
      else if c == ``Prod.fst then
        if x.appArg!.isFVar then `(tactic| assumption)
        else if x.appArg!.isAppOf ``Prod.mk then `(tactic| dsimp only)
        else `(tactic| apply ak_forIn_fst)
      else if c == ``Id.run then
        if pred == some ``Workflow.AkP then `(tactic| apply akP_run) else `(tactic| apply ak_run)
      else if c == ``Pure.pure then
        if pred == some ``Workflow.AkStep then
          match x.appArg!.getAppFn.constName? with
          | some ``ForInStep.yield => `(tactic| apply akStep_yield)
          | _ => `(tactic| apply akStep_done)
        else if pred == some ``Workflow.AkP then
          if x.appArg!.isFVar then `(tactic| (apply optAk_some <;> assumption)) else `(tactic| apply akP_pure)
        else `(tactic| apply ak_pure)
      else if c == ``Prod.mk then `(tactic| apply akP_mk)
      else if c == ``Prod.snd then do
        let inner := match x with
          | .proj _ _ e => e
          | _ => x.appArg!
        match inner.getAppFn.constName? with
        | some ``Workflow.emit => `(tactic| apply ak_emit')
        | some c' =>
          let lemma := mkIdent (Name.str `Workflow.Ak c'.componentsRev.head!.toString)
          `(tactic| apply $lemma)
        | none => throwError "ak_step: no step for {x}"
      else if c == ``Workflow.Stepping.mk then `(tactic| refine ak_update ?_ (by rfl) (by rfl))
      else do
        let lemma := mkIdent (Name.str `Workflow.Ak c.componentsRev.head!.toString)
        `(tactic| apply $lemma)
    | none => throwError "ak_step: no step for {x}" : TacticM (TSyntax `tactic))
  evalTactic t

/-! ## Every function of the step but the approval's writers keeps the frame -/

theorem Ak.tellEnded {st : Stepping} {n : Notice} (h : Ak A st) : Ak A (tellEnded st n) := by
  unfold Workflow.tellEnded
  split
  · exact ak_emit h
  · exact h

theorem Ak.owe {st : Stepping} {k : EffectKind} {o : Owe} (h : Ak A st) : Ak A (owe st k o) := by
  ok_unfold [Workflow.owe]
  repeat' ak_step

theorem Ak.mootOwed {st : Stepping} {m : Owed → Bool} {by_ : Core.Withdrawal} (h : Ak A st) :
    Ak A (mootOwed st m by_) := by
  ok_unfold [Workflow.mootOwed]
  repeat' ak_step

theorem Ak.closeOwed {st : Stepping} {m : Owed → Bool} {outcome : String} (h : Ak A st) :
    Ak A (closeOwed st m outcome) := by
  ok_unfold [Workflow.closeOwed]
  repeat' ak_step

/-- The leave of a place (`leftFrom`, LEGION 2026-12-19 04:37:14Z) moots owed starts: no pull request. -/
theorem Ak.leftFrom {st : Stepping} {t : Task} {place : Int64} (h : Ak A st) : Ak A (leftFrom st t place) := by
  ok_unfold [Workflow.leftFrom]
  repeat' ak_step

/-- The round clear of a rejoin (`clearRejoinedRound`) writes rows and linked pull requests: not the issue's own. -/
theorem Ak.clearRejoinedRound {st : Stepping} {t : Task} {place : Int64} {step : LineStep} (h : Ak A st) :
    Ak A (clearRejoinedRound st t place step) := by
  rw [clearRejoinedRound_eq]
  exact h

theorem Ak.forgetRunningAgent {st : Stepping} {task : String} (h : Ak A st) : Ak A (forgetRunningAgent st task) := by
  rw [forgetRunningAgent_spec]
  exact h

theorem Ak.rememberRunningAgent {st : Stepping} {t : Task} {step : LineStep} {claim : String} (h : Ak A st) :
    Ak A (rememberRunningAgent st t step claim) := by
  rw [rememberRunningAgent_spec]
  exact h

theorem Ak.rememberHeldRetroAgent {st : Stepping} {task : String} (h : Ak A st) :
    Ak A (rememberHeldRetroAgent st task) := by
  obtain ⟨ra, hr⟩ := rememberHeldRetroAgent_eq st task
  rw [hr]
  exact h

theorem Ak.setAgentWaitFailure {st : Stepping} {episode : Core.EffectID} {failed : FailedInput} (h : Ak A st) :
    Ak A (setAgentWaitFailure st episode failed) := by
  obtain ⟨ws, hr⟩ := setAgentWaitFailure_eq st episode failed
  rw [hr]
  exact h

theorem Ak.removeAgentWait {st : Stepping} {i : Nat} (h : Ak A st) : Ak A (removeAgentWait st i) := h

theorem Ak.mootAgentWait {st : Stepping} {i : Nat} {by_ : Core.Withdrawal} (h : Ak A st) :
    Ak A (mootAgentWait st i by_) := by
  unfold Workflow.mootAgentWait Workflow.removeAgentWait emit
  exact h

theorem Ak.mootAgentTask {st : Stepping} {task : String} {by_ : Core.Withdrawal} (h : Ak A st) :
    Ak A (mootAgentTask st task by_) := by
  ok_unfold [Workflow.mootAgentTask, Workflow.withdrawAgentWaits]
  repeat' ak_step

theorem Ak.waitAgent {st : Stepping} {t : Task} {step : LineStep} {start : Owe} {since : Core.Time} (h : Ak A st) :
    Ak A (waitAgent st t step start since) := by
  ok_unfold [Workflow.waitAgent]
  repeat' ak_step

theorem Ak.spend {st : Stepping} {r : Report} (h : Ak A st) : Ak A (spend st r) := h

theorem Ak.tellPullRequestAtAnotherHead {st : Stepping} {t : Task} {c : String} {pr : PullRequest} (h : Ak A st) :
    Ak A (tellPullRequestAtAnotherHead st t c pr) := by
  ok_unfold [Workflow.tellPullRequestAtAnotherHead]
  repeat' ak_step

theorem Ak.tellInputHead {st : Stepping} {input source verdict head : String} (h : Ak A st) :
    Ak A (tellInputHead st input source verdict head) := by
  ok_unfold [Workflow.tellInputHead]
  repeat' ak_step

theorem Ak.queueAttestationRead {st : Stepping} {s' : State} {t : Task} (h : Ak A st) :
    Ak A (queueAttestationRead st s' t) := by
  ok_unfold [Workflow.queueAttestationRead]
  repeat' ak_step

theorem Ak.keepAttestations {st : Stepping} {ti : Nat} {r : Report} {kept : List Attestation} (h : Ak A st) :
    Ak A (keepAttestations st ti r kept) := by
  ok_unfold [Workflow.keepAttestations]
  repeat' ak_step

theorem Ak.tellLateReview {st : Stepping} {ti : Nat} {entry : Int64} {c : Handoff} {row : Row} (h : Ak A st) :
    Ak A (tellLateReview st ti entry c row) := by
  ok_unfold [Workflow.tellLateReview]
  repeat' ak_step

theorem Ak.waitAttestation {st : Stepping} {ti : Nat} (h : Ak A st) : Ak A (waitAttestation st ti) := by
  ok_unfold [Workflow.waitAttestation]
  repeat' ak_step

theorem Ak.mergerCompleted {st : Stepping} {r : Report} {entry : Run} (h : Ak A st) :
    Ak A (mergerCompleted st r entry) := by
  ok_unfold [Workflow.mergerCompleted]
  repeat' ak_step

theorem Ak.holdRetro {st : Stepping} {ti : Nat} {t : Task} {hold : RetroHold} {n : Notice} (h : Ak A st) :
    Ak A (holdRetro st ti t hold n) := by
  ok_unfold [Workflow.holdRetro]
  repeat' ak_step

theorem Ak.awaitChildren {st : Stepping} {ti : Nat} {t : Task} {mb : Bool} {c : Handoff} {reason : String}
    {n : Notice} (h : Ak A st) : Ak A (awaitChildren st ti t mb c reason n) := by
  ok_unfold [Workflow.awaitChildren]
  repeat' ak_step

theorem Ak.holdsStart {st : Stepping} {t : Task} {mb : Bool} {c : Handoff} {reason : String} {n : Notice}
    (h : Ak A st) : Ak A (holdsStart st t mb c reason n).2 := by
  show AkP A _
  ok_unfold [Workflow.holdsStart]
  repeat' ak_step

theorem Ak.tellStuckMergeState {st : Stepping} {t : Task} {row : Row} {r : Round} {by_ : String} (h : Ak A st) :
    Ak A (tellStuckMergeState st t row r by_) := by
  ok_unfold [Workflow.tellStuckMergeState]
  repeat' ak_step

theorem Ak.tellReviewerOnce {st : Stepping} {t : Task} {row : Row} {other : Nat} {kind : String}
    {words : String → String → String} (h : Ak A st) : Ak A (tellReviewerOnce st t row other kind words) := by
  ok_unfold [Workflow.tellReviewerOnce]
  repeat' ak_step

theorem Ak.tellClarification {st : Stepping} {t : Task} {row : Row} {inputs : List String} (h : Ak A st) :
    Ak A (tellClarification st t row inputs) := by
  ok_unfold [Workflow.tellClarification]
  repeat' ak_step

theorem Ak.openRound {st : Stepping} {ti : Nat} (h : Ak A st) : Ak A (openRound st ti) := by
  ok_unfold [Workflow.openRound]
  repeat' ak_step

theorem Ak.stuckRound {st : Stepping} {t : Task} {row : Row} {r : Round} {by_ : String} (h : Ak A st) :
    Ak A (stuckRound st t row r by_) := by
  ok_unfold [Workflow.stuckRound]
  repeat' ak_step

/-- An expiry can tell the owner the round is stuck, but keeps the approval and merger's mark. -/
theorem Ak.tellDeferredReviewExpired {st : Stepping} {t : Task} {row : Row} {at' : Core.Time}
    (h : Ak A st) : Ak A (tellDeferredReviewExpired st t row at') := by
  ok_unfold [Workflow.tellDeferredReviewExpired]
  repeat' ak_step
  all_goals
    ok_unfold [Workflow.tellStuck]
    repeat' ak_step

theorem Ak.tellRejection {st : Stepping} {t : Task} {row : Row} {other : Nat} {by_ : String} (h : Ak A st) :
    Ak A (tellRejection st t row other by_) := by
  unfold Workflow.tellRejection
  split
  · split
    · split
      · exact Ak.tellClarification h
      · exact h
    · exact Ak.tellReviewerOnce h
  · exact h

theorem Ak.approveAttestation {st : Stepping} {t : Task} {row : Row} (h : Ak A st) :
    Ak A (approveAttestation st t row).2 := by
  show AkP A _
  ok_unfold [Workflow.approveAttestation]
  repeat' ak_step

theorem Ak.rejectedAttestation {st : Stepping} {t : Task} {row : Row} (h : Ak A st) :
    Ak A (rejectedAttestation st t row).2 := by
  show AkP A _
  ok_unfold [Workflow.rejectedAttestation]
  repeat' ak_step

theorem Ak.finishPass {st : Stepping} (h : Ak A st) : Ak A (finishPass st) := by
  ok_unfold [Workflow.finishPass]
  repeat' ak_step

theorem Ak.finishRounds {st : Stepping} : ∀ {n : Nat}, Ak A st → Ak A (finishRounds n st)
  | 0, h => h
  | n + 1, h => by
    unfold Workflow.finishRounds
    dsimp only
    split
    · exact Ak.finishPass h
    · exact Ak.finishRounds (Ak.finishPass h)

theorem Ak.finishAttested {st : Stepping} (h : Ak A st) : Ak A (finishAttested st) := Ak.finishRounds h

/-- The stepping `mergeAttested` hands on (the attested finish, then the attestation read unless the task is on main) is
generalized first: the walk then never evaluates its `onMain` test. -/
theorem Ak.mergeAttested {st : Stepping} {ti : Nat} (h : Ak A st) : Ak A (mergeAttested st ti).2 := by
  show AkP A _
  have h1 : Ak A (Workflow.finishAttested st) := Ak.finishAttested h
  ok_unfold [Workflow.mergeAttested]
  generalize hq : (if onMain ((Workflow.finishAttested st).s.tasks.getD ti default) = true then
      Workflow.finishAttested st
    else Workflow.queueAttestationRead (Workflow.finishAttested st) (Workflow.finishAttested st).s
      ((Workflow.finishAttested st).s.tasks.getD ti default)) = q
  have h2 : Ak A q := by
    subst hq
    exact ak_ite h1 (Ak.queueAttestationRead h1)
  repeat' ak_step

theorem Ak.passAttested {st : Stepping} {ti : Nat} (h : Ak A st) : Ak A (passAttested st ti).2 := by
  show AkP A _
  ok_unfold [Workflow.passAttested]
  repeat' ak_step

theorem Ak.rejoinAttester {st : Stepping} {ti : Nat} (h : Ak A st) : Ak A (rejoinAttester st ti) := by
  ok_unfold [Workflow.rejoinAttester]
  repeat' ak_step

theorem Ak.takeMerge {st : Stepping} {t : Task} {line : LineStep} {claim : String} {n : Notice}
    (h : Ak A st) : Ak A (takeMerge st t line claim n) := by
  ok_unfold [Workflow.takeMerge]
  repeat' ak_step

theorem Ak.enterReady {st : Stepping} {t : Task} {step : LineStep} {claim reason : String} {mb fromAgent : Bool}
    {c : Handoff} {n : Notice} {failed : FailedInput} (h : Ak A st) :
    Ak A (enterReady st t step claim mb c reason n fromAgent failed) := by
  ok_unfold [Workflow.enterReady]
  repeat' ak_step

/-- The merger's mark is unchanged or has the status the writer selected at this head. -/
theorem tellMerger_mark (st : Stepping) (ti : Nat) :
    let pr := st.s.pullRequest
    (tellMergerApproval st ti).s.pullRequest.mergerTold = pr.mergerTold ∨
      (tellMergerApproval st ti).s.pullRequest.mergerTold = "hold" ++ "@" ++ pr.head ∨
      (tellMergerApproval st ti).s.pullRequest.mergerTold = "merge" ++ "@" ++ pr.head := by
  unfold Workflow.tellMergerApproval
  simp only [Id.run, id_pure, id_bind, id_run]
  repeat' split
  all_goals first
    | exact Or.inl rfl
    | exact Or.inr (Or.inl rfl)
    | exact Or.inr (Or.inr rfl)

theorem tellMerger_approval (st : Stepping) (ti : Nat) :
    (tellMergerApproval st ti).s.pullRequest.approval = st.s.pullRequest.approval := by
  unfold Workflow.tellMergerApproval
  simp only [Id.run]
  repeat' split
  all_goals rfl

/-- The merge or hold message uses the checked approval without changing or rebinding it. -/
theorem Ak.tellMergerApproval {st : Stepping} {ti : Nat} (h : Ak A st) : Ak A (tellMergerApproval st ti) := by
  refine ⟨(tellMerger_approval st ti).trans h.1, fun hy => ?_⟩
  rcases tellMerger_mark st ti with hm | hm | hm
  · rw [hm]; exact h.2 hy
  · exact Or.inr (Or.inr ⟨_, Or.inl hm⟩)
  · exact Or.inr (Or.inr ⟨_, Or.inr hm⟩)

/-- Necessary conditions for a fresh merge mark at the actual writer. These conditions
do not assert that an approval bit by itself authorizes a reviewed merge. -/
def MergerMergeReady (st : Stepping) (ti : Nat) : Prop :=
  let t := st.s.tasks.getD ti default
  let pr := st.s.pullRequest
  standing t = Merging ∧ pr.state = PullRequestOpen ∧ t.reruns.isEmpty = true ∧
    (rolePlace t Reviewer = 0 ∨ pr.approval.yes = true)

theorem tellMerger_new_merge (st : Stepping) (ti : Nat) :
    ((tellMergerApproval st ti).s.pullRequest.mergerTold ≠ st.s.pullRequest.mergerTold ∧
      (tellMergerApproval st ti).s.pullRequest.mergerTold = "merge@" ++ st.s.pullRequest.head) →
    MergerMergeReady st ti ∧ st.s.pullRequest.mergerTold ≠ "merge@" ++ st.s.pullRequest.head := by
  have hold_ne : "hold" ++ "@" ++ st.s.pullRequest.head ≠ "merge@" ++ st.s.pullRequest.head := by
    intro h
    have hh := congrArg (fun s => s.toList.head?) h
    simp at hh
  have merge_mark : "merge" ++ "@" ++ st.s.pullRequest.head = "merge@" ++ st.s.pullRequest.head := rfl
  unfold Workflow.tellMergerApproval MergerMergeReady
  simp only [Id.run, id_pure, id_bind, id_run]
  generalize st.s.tasks.getD ti default = t
  by_cases hs : standing t = Merging <;>
    by_cases hp : st.s.pullRequest.state = PullRequestOpen <;>
    by_cases hr : rolePlace t Reviewer = 0 <;>
    cases hy : st.s.pullRequest.approval.yes <;>
    cases he : t.reruns.isEmpty <;>
    simp [hs, hp, hr, hy, he, hold_ne, merge_mark, emit]
  all_goals repeat' split <;> simp_all [emit, eq_comm]

/-- The plan used by a fresh merge mark is the plan of an actual input task if the
writer is reached in a stepping whose task lines come from that input. -/
theorem tellMerger_new_merge_from_input {s : State} (st : Stepping) (ti : Nat)
    (hl : C5Frames.LinesFrom s st.s.tasks)
    (hf : (tellMergerApproval st ti).s.pullRequest.mergerTold ≠ st.s.pullRequest.mergerTold)
    (hm : (tellMergerApproval st ti).s.pullRequest.mergerTold = "merge@" ++ st.s.pullRequest.head) :
    let t := st.s.tasks.getD ti default
    MergerMergeReady st ti ∧ ∃ original ∈ s.tasks, original.id = t.id ∧ original.line = t.line := by
  have hr := (tellMerger_new_merge st ti ⟨hf, hm⟩).1
  refine ⟨hr, ?_⟩
  rcases C5Frames.linked_getD hl ti with ⟨hnil, -, -⟩ | ⟨original, hmem, hid, hline, -, -, -⟩
  · have hstep := C5Frames.stepAt_nil (p := (st.s.tasks.getD ti default).«at») hnil
    have hs := hr.1
    unfold standing at hs
    simp only [hstep, Bool.false_eq_true, ↓reduceIte] at hs
    repeat' split at hs <;> contradiction
  · exact ⟨original, hmem, hid, hline⟩

/-- A reviewer-bearing task with an unbound legacy record and no owed review is left alone. -/
theorem tellMerger_legacy_keeps (st : Stepping) (ti : Nat)
    (hr : rolePlace (st.s.tasks.getD ti default) Reviewer ≠ 0)
    (hy : st.s.pullRequest.approval.yes = false) (hw : st.s.pullRequest.resetWhy = "")
    (he : (st.s.tasks.getD ti default).reruns.isEmpty = true) :
    tellMerger st ti = st := by
  simp [Workflow.tellMerger, Workflow.checkMergerApproval, Workflow.discardUnbackedApproval,
    Workflow.tellMergerApproval, hr, hy, hw, he, Id.run, id_pure, id_bind, id_run]

/-- A fresh merge mark is recorded even without a merger claim. Only a nonempty claim
allows the writer to append a message for that mark. -/
theorem tellMerger_new_merge_effect_count (st : Stepping) (ti : Nat)
    (hf : (tellMergerApproval st ti).s.pullRequest.mergerTold ≠ st.s.pullRequest.mergerTold)
    (hm : (tellMergerApproval st ti).s.pullRequest.mergerTold = "merge@" ++ st.s.pullRequest.head) :
    let t := st.s.tasks.getD ti default
    (tellMergerApproval st ti).effects.length =
      st.effects.length + if claimOf st.s t t.«at» = "" then 0 else 1 := by
  unfold Workflow.tellMergerApproval at hf ⊢
  simp only [Id.run, id_pure, id_bind, id_run] at hf ⊢
  by_cases hc : claimOf st.s (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at» = "" <;>
    (repeat' split) <;> simp_all [emit, claimOf]

theorem Ak.holdRerun {st : Stepping} {view : Task} {step : LineStep} {claim reason : String} (h : Ak A st) :
    Ak A (holdRerun st view step claim reason) := by
  ok_unfold [Workflow.holdRerun]
  repeat' ak_step

theorem Ak.rerunStart {st : Stepping} {view : Task} {step : LineStep} {claim reason : String} (h : Ak A st) :
    Ak A (rerunStart st view step claim reason) := by
  ok_unfold [Workflow.rerunStart]
  repeat' ak_step

theorem Ak.oweRerun {st : Stepping} {ti : Nat} {why : String} (h : Ak A st) : Ak A (oweRerun st ti why) := by
  ok_unfold [Workflow.oweRerun]
  repeat' ak_step

theorem Ak.withdrawAgentWaits {st : Stepping} {which : AgentWaiter → Bool} {by_ : Core.Withdrawal} (h : Ak A st) :
    Ak A (withdrawAgentWaits st which by_) := by
  ok_unfold [Workflow.withdrawAgentWaits]
  repeat' ak_step

theorem Ak.supersedeReruns {st : Stepping} {t : Task} (h : Ak A st) : Ak A (supersedeReruns st t) := by
  ok_unfold [Workflow.supersedeReruns]
  repeat' ak_step

/-- Rescheduling the stale steps does not itself write the approval. -/
theorem Ak.rerunAgain {st : Stepping} {ti : Nat} {why : String} {stale : List Int64} {newCommit : Bool}
    (h : Ak A st) : Ak A (rerunAgain st ti why stale newCommit) := by
  ok_unfold [Workflow.rerunAgain]
  repeat' ak_step

theorem Ak.afterEntry {st : Stepping} {t : Task} {step : LineStep} (h : Ak A st) : Ak A (afterEntry st t step) := by
  ok_unfold [Workflow.afterEntry]
  repeat' ak_step

theorem Ak.enter {st : Stepping} {t : Task} {mb : Bool} {c : Handoff} {reason : String} {n : Notice}
    (h : Ak A st) : Ak A (enter st t mb c reason n) := by
  ok_unfold [Workflow.enter]
  repeat' ak_step

/-- Binding a review approval on the move appends an effect; it does not write the core's approval. -/
theorem Ak.moveOnWithApproval {st : Stepping} {ti : Nat} {c : Handoff} {n : Notice} {w : StepRecord}
    {head : String} {pull : Int64} (h : Ak A st) :
    Ak A (moveOnWithApproval st ti c n w head pull) := by
  ok_unfold [Workflow.moveOnWithApproval]
  repeat' ak_step

theorem Ak.moveOn {st : Stepping} {ti : Nat} {c : Handoff} {n : Notice} {w : StepRecord} (h : Ak A st) :
    Ak A (moveOn st ti c n w) :=
  Ak.moveOnWithApproval h

theorem Ak.returnInput {st : Stepping} {id : String} {place : Int64} {why : FailedInput} {c : Handoff}
    (h : Ak A st) : Ak A (returnInput st id place why c) := by
  ok_unfold [Workflow.returnInput]
  repeat' ak_step

theorem Ak.returnInputs {st : Stepping} {ids : List String} {base : FailedInput} {c : Handoff}
    (h : Ak A st) : Ak A (returnInputs st ids base c) := by
  ok_unfold [Workflow.returnInputs]
  repeat' ak_step

theorem Ak.returnAttested {st : Stepping} {ti : Nat} {c : Handoff} (h : Ak A st) :
    Ak A (returnAttested st ti c).2 := by
  show AkP A _
  ok_unfold [Workflow.returnAttested]
  repeat' ak_step

theorem Ak.returnWork {st : Stepping} {ti : Nat} {rt : Int64} {c : Handoff} {reason : String}
    {n : Notice} {w : StepRecord} (h : Ak A st) : Ak A (returnWork st ti rt c reason n w) := by
  ok_unfold [Workflow.returnWork]
  repeat' ak_step

theorem Ak.clearReruns {st : Stepping} {ti : Nat} (h : Ak A st) : Ak A (clearReruns st ti) := h

theorem Ak.rerunPassed {st : Stepping} {ti : Nat} {place : Int64} {w : StepRecord} (h : Ak A st) :
    Ak A (rerunPassed st ti place w) := by
  ok_unfold [Workflow.rerunPassed]
  repeat' ak_step

theorem Ak.roundOpens {st : Stepping} {ti : Nat} {by_ : String} (h : Ak A st) :
    Ak A (roundOpens st ti by_) := by
  unfold Workflow.roundOpens
  split
  · exact Ak.openRound h
  · exact h

theorem Ak.settleRound {st : Stepping} {ti : Nat} {row : Row} {by_ : String} {at' : Core.Time} {c : Handoff}
    {n : Notice} {w : StepRecord} {rt : Int64} (h : Ak A st) :
    Ak A (settleRound st ti row by_ at' c n w rt) := by
  ok_unfold [Workflow.settleRound]
  repeat' ak_step
  all_goals
    ok_unfold [Workflow.tellStuck]
    repeat' ak_step

/-- A merge's end of the hold (`endHold`) writes the task, enters its place again and ends the held run: no pull
request. -/
theorem Ak.endHold {st : Stepping} {ti : Nat} {reason : String} {w : StepRecord} (h : Ak A st) :
    Ak A (endHold st ti reason w) := by
  ok_unfold [Workflow.endHold]
  repeat' ak_step

/-- The end of a hold as work on main (`applyOnMain`) writes the move time, moves the task on and writes its passed
head: no pull request. -/
theorem Ak.applyOnMain {st : Stepping} {at' : Core.Time} {ti : Nat} {c : Handoff} {n : Notice} {w : StepRecord}
    {head : String} (h : Ak A st) : Ak A (applyOnMain st at' ti c n w head) := by
  ok_unfold [Workflow.applyOnMain]
  repeat' ak_step

/-! ### S3's pull request event: the frame lemmas beside the approval's writers -/

/-- The end of the round obligation (`endRound`: a Moot of kind round, the task's `round` cleared) writes no pull
request. -/
theorem Ak.endRound {st : Stepping} {ti : Nat} (h : Ak A st) : Ak A (endRound st ti) := by
  ok_unfold [Workflow.endRound]
  repeat' ak_step

/-- The clear of the task's `round` at the reviewer's completion writes no pull request. -/
theorem Ak.clearRound {st : Stepping} {ti : Nat} (h : Ak A st) : Ak A (clearRound st ti).2 := by
  unfold Workflow.clearRound
  split <;> exact h

theorem Ak.decideEach {st : Stepping} {t : Task} {rv : Review} {d : ReviewDecision} {own : Bool} {li : Nat}
    {linked : Bool} {entry : Run} (h : Ak A st) : Ak A (decideEach st t rv d own li linked entry) := by
  ok_unfold [Workflow.decideEach]
  repeat' ak_step

/-- The round after a pull request event settles the round and asks GitHub's merge state; it writes no approval. -/
theorem Ak.roundAfter {A : Frame} {st : Stepping} {ti : Nat} {by_ : String} (h : Ak A st) :
    Ak A (roundAfter st ti by_) := by
  ok_unfold [Workflow.roundAfter]
  repeat' ak_step

/-- A candidate must name this task's open pull request and select a reviewer step already passed in line order.
Without a discarded approval, recovery also requires an idle legacy record at its merge. -/
def carryBlocked (s : State) (ti : Nat) (pr : PullRequest) (discarded : Bool := false) : Bool :=
  let t := s.tasks.getD ti default
  let place := rolePlace t Reviewer
  let atMerge := standing t == Merging
  let merge := mergePlace t
  (pr.task != t.id || pr.state != PullRequestOpen || s.pullRequest.approval.yes) ||
    (!isStepPlace t place || place >= t.«at» || !atMerge && (!discarded || t.«at» >= merge)) ||
    (place >= merge || !typedStaleStep (stepAt t place).1 false) ||
    (!discarded && (s.pullRequest.resetWhy != "" || !t.reruns.isEmpty))

/-- The selected reviewer row records an approving completion at `fromHead`. -/
def carryApproved (s : State) (ti : Nat) (fromHead : String) : Bool :=
  let t := s.tasks.getD ti default
  let row := rowAt s.rows t.id (rolePlace t Reviewer) Reviewer
  completionApproves row fromHead

/-- The approval after checking a legacy record against a destination snapshot. The destination
supplies the open state, not an approval or reset reason. -/
def carriedApproval (s : State) (ti : Nat) (pr : PullRequest) (fromHead : String) (discarded : Bool := false) :
    Approval :=
  if carryBlocked s ti pr discarded then s.pullRequest.approval
  else if carryApproved s ti fromHead then { yes := true, head := fromHead }
  else s.pullRequest.approval

/-- A blocked recovery writes nothing except clearing a mark for a newly unavailable reviewer
(`core/workflow/approval.go:420–426`). -/
theorem carryLegacyApproval_blocked (st : Stepping) (ti : Nat) (fromHead : String)
    (h : carryBlocked st.s ti st.s.pullRequest = true) :
    carryLegacyApproval st ti fromHead = st ∨
      st.s.pullRequest.resetWhy ≠ approvalRerunUnavailable ∧
        carryLegacyApproval st ti fromHead =
          { st with s.pullRequest.resetWhy := approvalRerunUnavailable, s.pullRequest.mergerTold := "" } := by
  unfold carryBlocked at h
  unfold carryLegacyApproval legacyReviewPlace markApprovalRerunUnavailable
  dsimp only [Id.run, id_pure, id_bind, id_run] at h ⊢
  repeat' split
  all_goals first
    | exact Or.inl rfl
    | (rename_i h; exact Or.inr ⟨by simpa only [beq_iff_eq] using h, rfl⟩)
    | (exfalso; simp_all)

/-- If recovery is eligible but the row does not prove approval of the prior head,
the writer uses the selected reviewer step for a rerun instead of setting approval. -/
theorem carryLegacyApproval_owes_reviewer (st : Stepping) (ti : Nat) (fromHead : String)
    (hb : carryBlocked st.s ti st.s.pullRequest = false) (hd : carryApproved st.s ti fromHead = false) :
    carryLegacyApproval st ti fromHead =
      let place := rolePlace (st.s.tasks.getD ti default) Reviewer
      let why := "no recorded approval names the prior head"
      rerunAgain { st with s.pullRequest.resetWhy := why } ti why [place] false := by
  unfold carryBlocked at hb
  unfold carryApproved at hd
  simp only [Bool.or_eq_false_iff] at hb
  obtain ⟨⟨⟨hown, hsite⟩, hstep⟩, hlegacy⟩ := hb
  have hmerge : (standing (st.s.tasks.getD ti default) == Merging) = true := by
    cases h : (standing (st.s.tasks.getD ti default) == Merging) <;> simp_all
  have hn : (st.s.tasks.getD ti default).reruns.contains (rolePlace (st.s.tasks.getD ti default) Reviewer) = false := by
    cases h : (st.s.tasks.getD ti default).reruns <;> simp_all
  simp only [carryLegacyApproval, legacyReviewPlace, Id.run, id_pure, id_bind, id_run, hown, hsite, hstep,
    hlegacy, hd, hmerge, hn, Bool.false_eq_true, ↓reduceIte]

theorem carryLegacyApproval_frame (st : Stepping) (ti : Nat) (fromHead : String) {m0 : String}
    (hm : MergerMark m0 st.s.pullRequest.mergerTold) (discarded : Bool := false) :
    Ak ⟨carriedApproval st.s ti st.s.pullRequest fromHead discarded, m0⟩
      (carryLegacyApproval st ti fromHead discarded) := by
  have hm' : MergerMark m0 (carryLegacyApproval st ti fromHead discarded).s.pullRequest.mergerTold := by
    rcases (carryLegacyApproval_mark st ti fromHead discarded).2.1 with hm' | ⟨hm', -, -⟩
    · rwa [hm']
    · exact Or.inr (Or.inl hm')
  refine ⟨?_, fun _ => hm'⟩
  unfold Workflow.carryLegacyApproval legacyReviewPlace markApprovalRerunUnavailable carriedApproval carryBlocked carryApproved
  dsimp only [Id.run, id_pure, id_bind, id_run]
  repeat' split
  all_goals first | rfl | (simp_all only [Bool.or_eq_true, Bool.or_eq_false_iff, Bool.false_eq_true,
    Bool.true_or, Bool.false_or, Bool.or_false, Bool.or_true, rerunAgain_approval])

/-- A merge checks a saved yes on its own open pull request only when no completion backs that saved head. -/
def approvalNeedsCheck (st : Stepping) (ti : Nat) : Bool :=
  let t := st.s.tasks.getD ti default
  let pr := st.s.pullRequest
  (standing t == Merging && pr.state == PullRequestOpen) &&
    !(pr.task != t.id || !pr.approval.yes ||
      st.s.rows.any (fun row => row.task == t.id && completionApproves row pr.approval.head))

/-- Checking keeps the saved value or clears it and recovers only an approving completion at the live head. -/
def checkedMergerApproval (st : Stepping) (ti : Nat) : Approval :=
  if approvalNeedsCheck st ti then
    carriedApproval { st.s with pullRequest.approval := default } ti st.s.pullRequest st.s.pullRequest.head true
  else st.s.pullRequest.approval

theorem checkMergerApproval_frame (st : Stepping) (ti : Nat) {m0 : String}
    (hm : MergerMark m0 st.s.pullRequest.mergerTold) :
    Ak ⟨checkedMergerApproval st ti, m0⟩ (checkMergerApproval st ti).2 := by
  unfold Workflow.checkMergerApproval Workflow.discardUnbackedApproval
    checkedMergerApproval approvalNeedsCheck
  dsimp only
  split
  · rename_i hmerge
    simp only [hmerge, Bool.true_and]
    split
    · rename_i hkeep
      simp only [hkeep, Bool.not_true, Bool.false_eq_true, ↓reduceIte]
      exact ⟨rfl, fun _ => hm⟩
    · rename_i hdrop
      have hfalse := Bool.eq_false_iff.mpr hdrop
      simp only [hfalse, Bool.not_false, ↓reduceIte]
      exact carryLegacyApproval_frame { st with s.pullRequest.approval := default } ti _ hm true
  · rename_i hmerge
    have hfalse := Bool.eq_false_iff.mpr hmerge
    simp only [hfalse, Bool.false_and, Bool.false_eq_true, ↓reduceIte]
    exact ⟨rfl, fun _ => hm⟩

theorem tellMerger_checked_frame (st : Stepping) (ti : Nat) {m0 : String}
    (hm : MergerMark m0 st.s.pullRequest.mergerTold) :
    Ak ⟨checkedMergerApproval st ti, m0⟩ (tellMerger st ti) :=
  Ak.tellMergerApproval (checkMergerApproval_frame st ti hm)

/-- The wrapper is not an approval-preserving emitter: an unbacked saved yes is cleared. -/
theorem tellMerger_can_discard_approval :
    ∃ st : Stepping, st.s.pullRequest.approval.yes = true ∧ (tellMerger st 0).s.pullRequest.approval.yes = false := by
  let t : Task := { default with id := "a", state := TaskRunning, «at» := 1,
    line := [{ default with phase := Merging, role := Merger }] }
  let s : State := { default with tasks := [t],
    pullRequest := { default with task := t.id, state := PullRequestOpen, head := "head",
      approval := { yes := true, head := "head" } } }
  refine ⟨{ s, effects := [], «at» := 0 }, rfl, ?_⟩
  decide +kernel

theorem Ak.settlePass {st : Stepping} (h : Ak A st) : Ak A (settlePass st) := by
  ok_unfold [Workflow.settlePass]
  repeat' ak_step

/-- The settle of the attestations: its pass, again until a pass is quiet. -/
theorem Ak.settleAttestations {st : Stepping} (h : Ak A st) : Ak A (settleAttestations st) :=
  SettleRepeat.settle_inv (Ak A) (fun _ hx => Ak.settlePass hx) st h

/-- The run end writes the open runs, the owed work and the effects (`RunsEnded`), not the pull request. -/
theorem Ak.endOverRuns {st : Stepping} {p : Option StartPlace} (h : Ak A st) : Ak A (endOverRuns st p) := by
  have hB := SettleRules.runsEnded_endOverRuns st p
  unfold SettleRules.RunsEnded at hB
  rw [hB]
  exact h

theorem Ak.releaseHeldRetro {st : Stepping} (h : Ak A st) : Ak A (releaseHeldRetro st) := by
  ok_unfold [Workflow.releaseHeldRetro, Std.Legacy.Range.forIn_eq_forIn_range']
  repeat' ak_step

theorem Ak.joinCarried {st : Stepping} (h : Ak A st) : Ak A (joinCarried st) := by
  ok_unfold [Workflow.joinCarried, Std.Legacy.Range.forIn_eq_forIn_range']
  repeat' ak_step

/-- The settle's last pass returns tasks through `returnInput` and rejoins them through `rejoinAttester`. -/
theorem Ak.returnLacking {st : Stepping} (h : Ak A st) : Ak A (returnLacking st) := by
  rw [returnLacking_eq]
  split
  · exact h
  · refine ak_run (ak_forIn h fun t _ y hy => akStep_yield ?_)
    unfold lackingStep
    split
    · rw [← returnInput_moved]
      exact Ak.returnInput hy
    · split
      · exact Ak.rejoinAttester hy
      · exact hy

/-! ## Every event -/

/-- The output reads the same frame as the stepping that produced it. -/
def KeptAs (F : Frame) (out : State × List Effect) : Prop :=
  out.1.pullRequest.approval = F.approval ∧ (F.approval.yes = false → MergerMark F.mark out.1.pullRequest.mergerTold)

/-- An output whose state is a stepping's reads the frame that stepping keeps. -/
theorem keptAs_of {st : Stepping} {e : List Effect} (h : Ak A st) : KeptAs A (st.s, e) := h

/-- The output keeps the input's entire approval, including its head binding. -/
def ApprovalKept (s : State) (out : State × List Effect) : Prop := KeptAs (Frame.of s) out

theorem approvalKept_of {s : State} {st : Stepping} (h : Ak (Frame.of s) st) :
    ApprovalKept s (st.s, st.effects) := h

theorem approvalKept_refuse {s : State} {st : Stepping} {status : Int64} {code w : String}
    (h : Ak (Frame.of s) st) : ApprovalKept s (refuse st status code w) := by
  unfold refuse emit
  exact h

theorem approvalKept_same (s : State) : ApprovalKept s (s, []) := ⟨rfl, fun _ => Or.inl rfl⟩

theorem Reach.ak {s : State} {t : Core.Time} {r : Report} {st : Stepping} (h : Reach s t r st) :
    Ak ⟨completionApproval (Case.decidesReview s r) s.pullRequest (Case.task s r).id r, s.pullRequest.mergerTold⟩ st := by
  induction h with
  | base row h =>
    subst h
    unfold takenWith
    exact Ak.closeOwed ⟨rfl, fun _ => Or.inl rfl⟩
  | keep _ _ _ ih => exact Ak.keepAttestations ih
  | merger _ _ ih => exact Ak.mergerCompleted ih
  | plain f _ _ ih => exact ak_emit ih
  | rows _ _ ih => exact ih
  | moveOn _ _ _ _ _ ih => exact Ak.moveOn ih
  | returnWork _ _ _ _ _ _ _ ih => exact Ak.returnWork ih
  | settleRound _ _ _ _ _ _ _ _ ih => exact Ak.settleRound ih
  | rerunPassed _ _ _ _ ih => exact Ak.rerunPassed ih
  | clearReruns _ _ ih => exact Ak.clearReruns ih
  | clearRound _ _ ih => exact Ak.clearRound ih
  | endRound _ _ ih => exact Ak.endRound ih
  | lateReview _ _ _ _ _ ih => exact Ak.tellLateReview ih
  | pullRequest _ _ _ _ ih => exact Ak.tellPullRequestAtAnotherHead ih
  | ite _ _ iha ihb => exact ak_ite iha ihb

/-- A refusal keeps the approval. A taken report can replace it only with the completion's verdict at the held head. -/
theorem report_approvalKept (s : State) (t : Core.Time) (r : Report) :
    ∃ approval, KeptAs ⟨approval, s.pullRequest.mergerTold⟩ (report s t r) ∧
      (approval = s.pullRequest.approval ∨
        Taken s r ∧ approval = completionApproval (Case.decidesReview s r) s.pullRequest (Case.task s r).id r) := by
  have unchanged : ∀ {out}, ApprovalKept s out →
      ∃ approval, KeptAs ⟨approval, s.pullRequest.mergerTold⟩ out ∧
        (approval = s.pullRequest.approval ∨
          Taken s r ∧ approval = completionApproval (Case.decidesReview s r) s.pullRequest (Case.task s r).id r) :=
    fun h => ⟨_, h, Or.inl rfl⟩
  have h0 : Ak (Frame.of s) { s, effects := [], «at» := t } := ak_init s t
  rcases report_cases s r with h | h | h | h | h | h | h | h | ⟨hJ, hRL⟩ | h
  · rw [report_invalidReturnTo h]; exact unchanged (approvalKept_refuse h0)
  · rw [report_noRun h]
    unfold servesNoRun
    simp only [Id.run_pure, Id.run_bind]
    split
    · exact unchanged (approvalKept_refuse h0)
    · split
      · exact unchanged (approvalKept_refuse h0)
      · exact unchanged (approvalKept_refuse h0)
  · obtain ⟨w, hw⟩ := report_stale (t := t) h
    rw [hw]; exact unchanged (approvalKept_refuse (Ak.spend h0))
  · obtain ⟨code, w, hw⟩ := report_noTask (t := t) h
    rw [hw]; exact unchanged (approvalKept_refuse (Ak.spend h0))
  · obtain ⟨w, hw⟩ := report_author (t := t) h
    rw [hw]; exact unchanged (approvalKept_refuse h0)
  · obtain ⟨w, hw⟩ := report_superseded (t := t) h
    rw [hw]; exact unchanged (approvalKept_refuse h0)
  · obtain ⟨code, w, hw⟩ := report_ahead (t := t) h
    rw [hw]; exact unchanged (approvalKept_refuse h0)
  · obtain ⟨w, hw⟩ := report_behind (t := t) h
    rw [hw]
    exact unchanged (approvalKept_refuse (ak_ite (ak_ite (ak_emit h0) (Ak.owe h0)) h0))
  · rcases report_later hJ hRL with ⟨code, w, hw⟩ | ⟨status, code, w, hw⟩
    · rw [hw]; exact unchanged (approvalKept_refuse (Ak.spend h0))
    · rw [hw]; exact unchanged (approvalKept_refuse h0)
  · obtain ⟨st, hR, hout⟩ := report_taken (t := t) h
    rw [hout]
    have hs := Ak.settleAttestations hR.ak
    by_cases he : Case.answeredRound s r = 0
    · rw [he, settleAnsweredRound_none]
      exact ⟨_, hs, Or.inr ⟨h, rfl⟩⟩
    · rw [settleAnsweredRound_last _ _ _ he]
      exact ⟨_, hs, Or.inr ⟨h, rfl⟩⟩

/-- An output whose state is a stepping's keeps the approval that stepping keeps. -/
theorem approvalKept_fst {s : State} {out : State × List Effect} {st : Stepping} (hout : out.1 = st.s)
    (h : Ak (Frame.of s) st) : ApprovalKept s out := by
  unfold ApprovalKept KeptAs
  rw [hout]
  exact h

/-- One pass of a loop over the held starts: what it hands on keeps the frame. -/
macro "ak_pass" : tactic => `(tactic| (
  intro _ _ b hb
  repeat' split
  all_goals dsimp only [Id.run, ForInStep.value]
  all_goals repeat' ak_step))

/-- One start pass keeps the frame: the old start loop of `agentAvailable`, pass by pass. -/
theorem Ak.startPass {st : Stepping} {g : Int64} {p : Option WorkPoint} (h : Ak A st) : Ak A (startPass st g p) := by
  unfold Workflow.startPass
  simp only [id_bind, id_pure, id_run]
  refine forIn_inv (fun b : Stepping × Nat => Ak A b.1) h ?_
  ak_pass

/-- The start passes (`startPasses`, LEGION 2026-12-19 11:23:24Z) keep what each pass keeps. -/
theorem Ak.startPasses {st : Stepping} {g : Int64} {p : Option WorkPoint} {n : Nat} (h : Ak A st) :
    Ak A (startPasses g p n st) :=
  StartPasses.startPasses_induct (P := Ak A) g p (fun _ hy => Ak.startPass hy) n st h

theorem agentAvailable_approvalKept (s : State) (t : Core.Time) (g : Int64) (point : Option WorkPoint) :
    ApprovalKept s (agentAvailable s t g point) := by
  have h0 : Ak (Frame.of s) { s, effects := [], «at» := t } := ak_init s t
  unfold agentAvailable
  split
  · exact approvalKept_same s
  · simp only [id_bind, id_pure, id_run]
    split
    · split
      · refine approvalKept_fst rfl (forIn_inv (fun b : Stepping × Nat => Ak (Frame.of s) b.1) h0 ?_)
        ak_pass
      · refine approvalKept_fst rfl
          (Ak.startPasses (forIn_inv (fun b : Stepping × Nat => Ak (Frame.of s) b.1) h0 ?_))
        ak_pass
    · split
      · exact approvalKept_fst rfl h0
      · exact approvalKept_fst rfl (Ak.startPasses h0)

theorem awaitAgent_approvalKept (s : State) (t : Core.Time) (start : Owe) : ApprovalKept s (awaitAgent s t start) := by
  have h0 : Ak (Frame.of s) { s, effects := [], «at» := t } := ak_init s t
  rcases AwaitAgentRepeat.awaitAgent_cases s t start with h | ⟨ti, stp, -, -, -, h⟩ | ⟨ti, stp, since, -, -, h⟩ <;>
    rw [h]
  · exact approvalKept_same s
  · exact approvalKept_of (Ak.enterReady h0)
  · exact approvalKept_of (Ak.waitAgent (Ak.forgetRunningAgent (Ak.mootOwed h0)))

theorem settle_approvalKept (s : State) (t : Core.Time) : ApprovalKept s (settle s t) :=
  approvalKept_of (Ak.returnLacking (Rows.oweCarriedReruns_induct _ (Ak.joinCarried (Ak.releaseHeldRetro
    (Ak.endOverRuns (Ak.settleAttestations (ak_init s t))))) (fun _ _ _ hx => Ak.oweRerun hx)))

theorem settleStart_approvalKept (s : State) (t : Core.Time) (p : StartPlace) : ApprovalKept s (settleStart s t p) :=
  approvalKept_of (Ak.endOverRuns (ak_init s t))

/-- The implementing gate's own event leaves the approval `gatePull` writes on the task's own pull request: the state's,
set to no where the event is a reset event (R13 v117, D7); the merger's mark is the state's, or a hold where the
approval reads no. -/
theorem pullRequestEvent_frame (s : State) (t : Core.Time) (p : PullRequestEvent)
    (ho : State.ownsPullRequest s p.pullRequest = true) :
    KeptAs ⟨(gatePull s.pullRequest p).approval, s.pullRequest.mergerTold⟩ (pullRequestEvent s t p) := by
  have h0 : Ak ⟨(gatePull s.pullRequest p).approval, s.pullRequest.mergerTold⟩
      { s := { s with pullRequest := gatePull s.pullRequest p }, effects := [], «at» := t } := by
    refine ⟨rfl, fun _ => Or.inl ?_⟩
    unfold gatePull
    dsimp only
    split
    · split <;> rfl
    · rfl
  unfold pullRequestEvent
  simp (config := { zeta := false, zetaHave := false }) only [↓zetaData, ↓pairMatch, ite_app, ite_app2, Id.run_pure,
    Id.run_bind, ho, Bool.not_true, Bool.false_eq_true, ↓reduceIte, id_pure, id_run]
  generalize hst : ({ s := { s with pullRequest := gatePull s.pullRequest p }, effects := [], «at» := t } :
    Stepping) = st0
  repeat' split
  all_goals subst hst
  all_goals first
    | exact h0
    | (apply keptAs_of
       repeat' (first | exact h0 | ak_step))

/-- The implementing gate's own event leaves the approval `gatePull` writes (R13 v117, D7); a pull request that is not
the task's own changes nothing. Restated from S1's "takes the task's own pull request as the event carries it", which
let a gate event set yes and kept yes over a new commit. -/
theorem pullRequestEvent_approval (s : State) (t : Core.Time) (p : PullRequestEvent) :
    (pullRequestEvent s t p).1.pullRequest.approval =
      if State.ownsPullRequest s p.pullRequest = true then (gatePull s.pullRequest p).approval
      else s.pullRequest.approval := by
  by_cases ho : State.ownsPullRequest s p.pullRequest = true
  · rw [ite_eq_left ho]
    exact (pullRequestEvent_frame s t p ho).1
  · rw [ite_eq_right ho]
    have hf : State.ownsPullRequest s p.pullRequest = false := by simpa using ho
    unfold pullRequestEvent
    simp only [hf, Bool.not_false, ↓reduceIte, id_pure, id_run]

/-- Outside pull request facts and completions, the approval does not change. -/
theorem step_kept_off_pull (s : State) (e : Event) (hp : e.kind ≠ EventPullRequest) (hr : e.kind ≠ EventReport) :
    ApprovalKept s (step s e) := by
  unfold step
  rw [ite_eq_right (fun h => hr (beq_iff_eq.mp h))]
  by_cases h2 : (e.kind == EventDelivered) = true
  · rw [ite_eq_left h2]; exact approvalKept_of (Ak.closeOwed (ak_init s 0))
  rw [ite_eq_right h2]
  by_cases h3 : (e.kind == EventPullRequest) = true
  · exact absurd (beq_iff_eq.mp h3) hp
  rw [ite_eq_right h3]
  by_cases h4 : (e.kind == EventAgentAvailable) = true
  · rw [ite_eq_left h4]; exact agentAvailable_approvalKept s e.«at» e.agentGeneration none
  rw [ite_eq_right h4]
  by_cases h5 : (e.kind == EventAwaitAgent) = true
  · rw [ite_eq_left h5]; exact awaitAgent_approvalKept s e.«at» e.agentStart
  rw [ite_eq_right h5]
  by_cases h6 : (e.kind == EventSettle) = true
  · rw [ite_eq_left h6]; exact settle_approvalKept s e.«at»
  rw [ite_eq_right h6]
  by_cases h7 : (e.kind == EventSettleStart) = true
  · rw [ite_eq_left h7]; exact settleStart_approvalKept s e.«at» e.starting
  rw [ite_eq_right h7]
  by_cases h8 : (e.kind == EventWorkPoint && e.point.kind == "start") = true
  · rw [ite_eq_left h8]; exact agentAvailable_approvalKept s e.«at» s.generation (some e.point)
  rw [ite_eq_right h8]
  exact approvalKept_same s

theorem step_approval_kept_off_pull (s : State) (e : Event) (hp : e.kind ≠ EventPullRequest)
    (hr : e.kind ≠ EventReport) :
    (step s e).1.pullRequest.approval = s.pullRequest.approval := (step_kept_off_pull s e hp hr).1

/-- info: 'Workflow.ak_init' depends on axioms: [propext] -/
#guard_msgs in #print axioms ak_init
/-- info: 'Workflow.Ak.roundAfter' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Ak.roundAfter
/-- info: 'Workflow.report_approvalKept' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms report_approvalKept
/-- info: 'Workflow.settle_approvalKept' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms settle_approvalKept
/-- info: 'Workflow.settleStart_approvalKept' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms settleStart_approvalKept
/-- info: 'Workflow.agentAvailable_approvalKept' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms agentAvailable_approvalKept
/-- info: 'Workflow.awaitAgent_approvalKept' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms awaitAgent_approvalKept
/-- info: 'Workflow.pullRequestEvent_approval' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms pullRequestEvent_approval
/-- info: 'Workflow.step_approval_kept_off_pull' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms step_approval_kept_off_pull

end Workflow
