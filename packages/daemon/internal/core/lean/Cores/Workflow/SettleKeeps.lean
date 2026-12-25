import Cores.Workflow.SettleRules

/-!
# What the passes of a `Settle` keep, and the join of the carried joins

No pass of a `Settle` writes the event's time, `OpenRuns`, `Generation`, `Lingers`, `MergeCannotLand`,
`OutOfWorkflow` or `TreeWaits` (`Kept`). `Kept.settleAttestations` (through each pass, `Kept.settlePass`) and
`Kept.releaseHeldRetro` prove it of the
attestation settle and of the release, so the run end reads the input's `OpenRuns` and the release writes the event's
time; the proofs follow `Al` of Proofs.lean, one lemma per function, chosen by the head of the term (`kept_step`).

`JoinedAgain` states doc.go's fourth pass (lines 693-695), each join naming the gate snapshot its task's gate
reads on the state the pass has reached at it (`carriedGate`, `joinStateAt`), and `joinedAgain_joinCarried`
proves the copy's `joinCarried` meets it.
-/

namespace Workflow.SettleKeeps

open Workflow

set_option linter.unusedSimpArgs false

/-- `st` keeps `a`'s time, open runs, Generation, Lingers, MergeCannotLand, OutOfWorkflow and TreeWaits. -/
def Kept (a st : Stepping) : Prop :=
  st.«at» = a.«at» ∧ st.s.openRuns = a.s.openRuns ∧ st.s.generation = a.s.generation ∧ st.s.lingers = a.s.lingers ∧
    st.s.mergeCannotLand = a.s.mergeCannotLand ∧ st.s.outOfWorkflow = a.s.outOfWorkflow ∧
    st.s.treeWaits = a.s.treeWaits

theorem Kept.refl (a : Stepping) : Kept a a := ⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl⟩

theorem Kept.trans {a b c : Stepping} (h1 : Kept a b) (h2 : Kept b c) : Kept a c :=
  ⟨h2.1.trans h1.1, h2.2.1.trans h1.2.1, h2.2.2.1.trans h1.2.2.1, h2.2.2.2.1.trans h1.2.2.2.1,
    h2.2.2.2.2.1.trans h1.2.2.2.2.1, h2.2.2.2.2.2.1.trans h1.2.2.2.2.2.1, h2.2.2.2.2.2.2.trans h1.2.2.2.2.2.2⟩

def KeptP (a : Stepping) (p : Bool × Stepping) : Prop := Kept a p.2

def KeptStep (a : Stepping) : ForInStep Stepping → Prop
  | .yield y => Kept a y
  | .done y => Kept a y

def KeptStepM (a : Stepping) {β : Type} : ForInStep (Stepping × β) → Prop
  | .yield z => Kept a z.1
  | .done z => Kept a z.1

def OptKept (a : Stepping) (o : Option (Bool × Stepping)) : Prop := ∀ r, o = some r → KeptP a r

def OptKeptStep (a : Stepping) {β : Type} : ForInStep (Option (Bool × Stepping) × β) → Prop
  | .yield z => OptKept a z.1
  | .done z => OptKept a z.1

variable {a : Stepping}

theorem kept_emit {st : Stepping} {f : Effect} (h : Kept a st) : Kept a (emit st f).2 := h

theorem Kept.readForward {st : Stepping} {t : Task} {head : String} (h : Kept a st) :
    Kept a (Workflow.readForward st t head) := by
  unfold Workflow.readForward
  dsimp only
  split
  · exact h
  · exact kept_emit h

theorem kept_ite {x y : Stepping} {c : Prop} [Decidable c] (hx : Kept a x) (hy : Kept a y) :
    Kept a (if c then x else y) := by
  split
  · exact hx
  · exact hy

theorem kept_update {x : Stepping} {issue tree owner : String} {mergerOwed : Bool} {receipts : List MergerReceipt}
    {attests : Bool} {evidence : List Attestation} {told : List Told} {pullRequest : PullRequest}
    {implementer : String} {movedAt : Core.Time} {tasks : List Task} {runs : List Run} {rows : List Row}
    {applied : List Applied} {owed : List Owed} {lastEffect : Core.EffectID} {planRoles : List String}
    {ownArchitect : String} {childrenWait : ChildrenWait} {childrenWaitedAt : Core.Time}
    {openChildren : List OpenChild} {beneath : List String} {resting : List RestingRoot}
    {linked : List PullRequest} {closeHeld : Bool} {entries : List RoleEntry} {agentWaiters : List AgentWaiter}
    {runningAgentsKnown : Bool} {runningAgents : List AgentOccupant} {openStep : StepEntry}
    {lostWorkers : List LostWorker} {effects : List Effect}
    (h : Kept a x) :
    Kept a ⟨⟨issue, tree, x.s.generation, owner, x.s.lingers, mergerOwed, receipts, attests, evidence, told,
      pullRequest, implementer, movedAt, tasks, runs, rows, applied, owed, lastEffect, planRoles, x.s.outOfWorkflow,
      ownArchitect, childrenWait, childrenWaitedAt, openChildren, beneath, resting, linked, closeHeld, entries,
      agentWaiters, runningAgentsKnown, runningAgents, x.s.openRuns, x.s.treeWaits, x.s.mergeCannotLand, openStep,
      lostWorkers⟩,
      effects, x.«at»⟩ :=
  h

theorem kept_bind {m : Id Stepping} {k : Stepping → Id Stepping} (hm : Kept a m) (hk : ∀ y, Kept a y → Kept a (k y)) :
    Kept a (m >>= k) := hk _ hm

theorem keptP_bind {m : Id Stepping} {k : Stepping → Id (Bool × Stepping)} (hm : Kept a m)
    (hk : ∀ y, Kept a y → KeptP a (k y)) : KeptP a (m >>= k : Id (Bool × Stepping)) := hk _ hm

theorem kept_pure {x : Stepping} (h : Kept a x) : Kept a (pure x : Id Stepping) := h

theorem kept_run {x : Id Stepping} (h : Kept a x) : Kept a (Id.run x) := h

theorem keptP_run {x : Id (Bool × Stepping)} (h : KeptP a x) : KeptP a (Id.run x) := h

theorem keptP_pure {b : Bool} {x : Stepping} (h : Kept a x) : KeptP a (pure (b, x) : Id (Bool × Stepping)) := h

theorem keptP_mk {b : Bool} {x : Stepping} (h : Kept a x) : KeptP a (b, x) := h

theorem keptP_ite {x y : Id (Bool × Stepping)} {c : Prop} [Decidable c] (hx : KeptP a x) (hy : KeptP a y) :
    KeptP a (if c then x else y) := by
  split
  · exact hx
  · exact hy

theorem kept_forIn {α : Type} {init : Stepping} {l : List α} {f : α → Stepping → Id (ForInStep Stepping)}
    (h0 : Kept a init) (hf : ∀ x ∈ l, ∀ y, Kept a y → KeptStep a (f x y)) : Kept a (forIn l init f) := by
  induction l generalizing init with
  | nil => exact h0
  | cons x l ih =>
    rw [List.forIn_cons]
    have h1 := hf x List.mem_cons_self init h0
    generalize f x init = m at h1 ⊢
    cases m with
    | yield y => exact ih h1 fun b hb => hf b (List.mem_cons_of_mem _ hb)
    | done y => exact h1

theorem kept_forIn_range {n : Nat} {init : Stepping} {f : Nat → Stepping → Id (ForInStep Stepping)}
    (h0 : Kept a init) (hf : ∀ i, ∀ y, Kept a y → KeptStep a (f i y)) : Kept a (forIn [:n] init f) := by
  rw [Std.Legacy.Range.forIn_eq_forIn_range']
  exact kept_forIn h0 fun i _ y hy => hf i y hy

theorem kept_forIn_fst {α β : Type} {init : Stepping × β} {l : List α}
    {f : α → Stepping × β → Id (ForInStep (Stepping × β))} (h0 : Kept a init.1)
    (hf : ∀ x ∈ l, ∀ y : Stepping × β, Kept a y.1 → KeptStepM a (f x y)) : Kept a (Id.run (forIn l init f)).1 := by
  induction l generalizing init with
  | nil => exact h0
  | cons x l ih =>
    rw [List.forIn_cons]
    have h1 := hf x List.mem_cons_self init h0
    generalize f x init = m at h1 ⊢
    cases m with
    | yield y => exact ih h1 fun b hb => hf b (List.mem_cons_of_mem _ hb)
    | done y => exact h1

theorem kept_bind_fst {β : Type} {m : Id (Stepping × β)} {k : Stepping × β → Id Stepping} (hm : Kept a (Id.run m).1)
    (hk : ∀ y : Stepping × β, Kept a y.1 → Kept a (k y)) : Kept a (m >>= k : Id Stepping) := hk _ hm

theorem keptStepM_yield {β : Type} {x : Stepping} {b : β} (h : Kept a x) :
    KeptStepM a (pure (ForInStep.yield ⟨x, b⟩) : Id _) := h

theorem keptStepM_done {β : Type} {x : Stepping} {b : β} (h : Kept a x) :
    KeptStepM a (pure (ForInStep.done ⟨x, b⟩) : Id _) := h

theorem keptStepM_yield_var {β : Type} {y : Stepping × β} (h : Kept a y.1) :
    KeptStepM a (pure (ForInStep.yield y) : Id _) := h

theorem keptStepM_done_var {β : Type} {y : Stepping × β} (h : Kept a y.1) :
    KeptStepM a (pure (ForInStep.done y) : Id _) := h

theorem keptStep_bind {m : Id Stepping} {k : Stepping → Id (ForInStep Stepping)} (hm : Kept a m)
    (hk : ∀ y, Kept a y → KeptStep a (k y)) : KeptStep a (m >>= k : Id (ForInStep Stepping)) := hk _ hm

theorem keptStep_yield {y : Stepping} (h : Kept a y) : KeptStep a (pure (ForInStep.yield y) : Id _) := h

theorem keptStep_done {y : Stepping} (h : Kept a y) : KeptStep a (pure (ForInStep.done y) : Id _) := h

theorem keptStep_ite {x y : Id (ForInStep Stepping)} {c : Prop} [Decidable c] (hx : KeptStep a x)
    (hy : KeptStep a y) : KeptStep a (if c then x else y) := by
  split
  · exact hx
  · exact hy

theorem optKept_forIn {α β : Type} {init : Option (Bool × Stepping) × β} {l : List α}
    {f : α → Option (Bool × Stepping) × β → Id (ForInStep (Option (Bool × Stepping) × β))}
    (h0 : OptKept a init.1) (hf : ∀ x ∈ l, ∀ y : Option (Bool × Stepping) × β, OptKept a y.1 → OptKeptStep a (f x y)) :
    OptKept a (Id.run (forIn l init f)).1 := by
  induction l generalizing init with
  | nil => exact h0
  | cons x l ih =>
    rw [List.forIn_cons]
    have h1 := hf x List.mem_cons_self init h0
    generalize f x init = m at h1 ⊢
    cases m with
    | yield y => exact ih h1 fun b hb => hf b (List.mem_cons_of_mem _ hb)
    | done y => exact h1

theorem keptP_bind_early {β : Type} {m : Id (Option (Bool × Stepping) × β)}
    {k : Option (Bool × Stepping) × β → Id (Bool × Stepping)}
    (hm : OptKept a (Id.run m).1) (hk : ∀ y : Option (Bool × Stepping) × β, OptKept a y.1 → KeptP a (k y)) :
    KeptP a (m >>= k : Id (Bool × Stepping)) := hk _ hm

theorem optKeptStep_done {β : Type} {b : Bool} {x : Stepping} {c : β} (h : Kept a x) :
    OptKeptStep a (pure (ForInStep.done (some (b, x), c)) : Id _) := by
  intro r hr
  cases hr
  exact h

theorem optKeptStep_yield_none {β : Type} {c : β} : OptKeptStep a (pure (ForInStep.yield (none, c)) : Id _) := by
  intro r hr
  cases hr

theorem optKeptStep_yield_same {β : Type} {o : Option (Bool × Stepping)} {c : β} (h : OptKept a o) :
    OptKeptStep a (pure (ForInStep.yield (o, c)) : Id _) := h

theorem optKept_some {o : Option (Bool × Stepping)} {r : Bool × Stepping} (h : OptKept a o) (hr : o = some r) :
    KeptP a (pure r : Id (Bool × Stepping)) := h r hr

theorem optKept_none : OptKept a none := by
  intro r hr
  cases hr

/-- Unfold one function and normalize its body for `kept_step`. -/
macro "kept_unfold" "[" ls:Lean.Parser.Tactic.simpLemma,* "]" : tactic => `(tactic| (
  simp (config := { zeta := false, zetaHave := false }) only [↓zetaData, ite_app, ite_app2, $ls,*]))

open Lean Elab Tactic Meta in
/-- One step of `Kept`, `KeptP` or `KeptStep` by the head of the term the goal names. -/
elab "kept_step" : tactic => do
  let tgt ← withTransparency .none <| whnf (← instantiateMVars (← getMainTarget))
  if tgt.isForall then
    evalTactic (← `(tactic| intros))
    return
  unless tgt.isApp do
    throwError "kept_step: expected an applied predicate"
  let pred := tgt.getAppFn.constName?
  let x := tgt.appArg!.consumeMData
  if x.isFVar then
    evalTactic (← `(tactic| assumption))
    return
  if x.isLet then
    evalTactic (← `(tactic| dsimp only))
    return
  if pred == some ``OptKept then
    evalTactic (← `(tactic| first | exact optKept_none | apply optKept_forIn))
    return
  if pred == some ``KeptStepM then
    let y := x.appArg!
    match y.getAppFn.constName? with
    | some ``ForInStep.done =>
      evalTactic (← `(tactic| first | apply keptStepM_done_var; assumption | apply keptStepM_done))
    | some ``ForInStep.yield =>
      evalTactic (← `(tactic| first | apply keptStepM_yield_var; assumption | apply keptStepM_yield))
    | _ => evalTactic (← `(tactic| split))
    return
  if pred == some ``OptKeptStep then
    let y := x.appArg!
    match y.getAppFn.constName? with
    | some ``ForInStep.done => evalTactic (← `(tactic| apply optKeptStep_done))
    | some ``ForInStep.yield =>
      evalTactic (← `(tactic| first | exact optKeptStep_yield_none | apply optKeptStep_yield_same))
    | _ => evalTactic (← `(tactic| split))
    return
  let n := match x with
    | .proj ``Prod 1 _ => some ``Prod.snd
    | _ => x.getAppFn.constName?
  let env ← getEnv
  let t ← (match n with
    | some ``ite =>
      if pred == some ``Kept then `(tactic| first | apply kept_ite | split)
      else if pred == some ``KeptP then `(tactic| first | apply keptP_ite | split)
      else if pred == some ``KeptStep then `(tactic| first | apply keptStep_ite | split)
      else `(tactic| split)
    | some ``dite => `(tactic| split)
    | some c =>
      if isMatcherCore env c then `(tactic| split)
      else if c == ``Bind.bind then
        if pred == some ``KeptP then `(tactic| first | apply keptP_bind | apply keptP_bind_early)
        else if pred == some ``KeptStep then `(tactic| apply keptStep_bind)
        else `(tactic| first | apply kept_bind | apply kept_bind_fst)
      else if c == ``ForIn.forIn then `(tactic| first | apply kept_forIn | apply kept_forIn_range)
      else if c == ``Prod.fst then
        if x.appArg!.isFVar then `(tactic| assumption)
        else if x.appArg!.isAppOf ``Prod.mk then `(tactic| dsimp only)
        else `(tactic| apply kept_forIn_fst)
      else if c == ``Id.run then
        if pred == some ``KeptP then `(tactic| apply keptP_run) else `(tactic| apply kept_run)
      else if c == ``Pure.pure then
        if pred == some ``KeptStep then
          match x.appArg!.getAppFn.constName? with
          | some ``ForInStep.yield => `(tactic| apply keptStep_yield)
          | _ => `(tactic| apply keptStep_done)
        else if pred == some ``KeptP then
          if x.appArg!.isFVar then `(tactic| (apply optKept_some <;> assumption)) else `(tactic| apply keptP_pure)
        else `(tactic| apply kept_pure)
      else if c == ``Prod.mk then `(tactic| apply keptP_mk)
      else if c == ``Prod.snd then do
        let inner := match x with
          | .proj _ _ e => e
          | _ => x.appArg!
        match inner.getAppFn.constName? with
        | some ``Workflow.emit => `(tactic| apply kept_emit)
        | some c' =>
          let lemma := mkIdent (Name.str `Workflow.SettleKeeps.Kept c'.componentsRev.head!.toString)
          `(tactic| apply $lemma)
        | none => throwError "kept_step: no step for {x}"
      else if c == ``Workflow.Stepping.mk then `(tactic| apply kept_update)
      else do
        let lemma := mkIdent (Name.str `Workflow.SettleKeeps.Kept c.componentsRev.head!.toString)
        `(tactic| apply $lemma)
    | none => throwError "kept_step: no step for {x}" : TacticM (TSyntax `tactic))
  evalTactic t

/-! ## The functions the attestation settle and the release call -/

theorem Kept.tellEnded {st : Stepping} {n : Notice} (h : Kept a st) : Kept a (tellEnded st n) := by
  unfold Workflow.tellEnded
  split
  · exact kept_emit h
  · exact h

theorem Kept.owe {st : Stepping} {k : EffectKind} {o : Owe} (h : Kept a st) : Kept a (owe st k o) := by
  rw [owe_eq]; exact h

theorem Kept.mootOwed {st : Stepping} {m : Owed → Bool} {by_ : Core.Withdrawal} (h : Kept a st) :
    Kept a (mootOwed st m by_) := by
  rw [mootOwed_eq]; exact h

theorem Kept.leftFrom {st : Stepping} {t : Task} {d : Int64} (h : Kept a st) : Kept a (leftFrom st t d) := by
  unfold Workflow.leftFrom
  split
  · exact Kept.mootOwed h
  · exact h

theorem Kept.forgetRunningAgent {st : Stepping} {task : String} (h : Kept a st) :
    Kept a (forgetRunningAgent st task) := by
  obtain ⟨ra, hr⟩ := forgetRunningAgent_eq st task
  rw [hr]; exact h

theorem Kept.rememberRunningAgent {st : Stepping} {t : Task} {step : LineStep} {claim : String} (h : Kept a st) :
    Kept a (rememberRunningAgent st t step claim) := by
  obtain ⟨ra, hr⟩ := rememberRunningAgent_eq st t step claim
  rw [hr]; exact h

theorem Kept.rememberHeldRetroAgent {st : Stepping} {task : String} (h : Kept a st) :
    Kept a (rememberHeldRetroAgent st task) := by
  obtain ⟨ra, hr⟩ := rememberHeldRetroAgent_eq st task
  rw [hr]; exact h

theorem Kept.mootAgentTask {st : Stepping} {task : String} {by_ : Core.Withdrawal} (h : Kept a st) :
    Kept a (mootAgentTask st task by_) := by
  obtain ⟨ws, L, m, hr⟩ := mootAgentTask_eq st task by_
  rw [hr]; exact h

theorem Kept.waitAgent {st : Stepping} {t : Task} {step : LineStep} {start : Owe} {since : Core.Time}
    (h : Kept a st) : Kept a (waitAgent st t step start since) := by
  kept_unfold [Workflow.waitAgent]
  repeat' kept_step

theorem Kept.tellInputHead {st : Stepping} {input source verdict head : String} (h : Kept a st) :
    Kept a (tellInputHead st input source verdict head) := by
  kept_unfold [Workflow.tellInputHead]
  repeat' kept_step

theorem Kept.queueAttestationRead {st : Stepping} {s' : State} {t : Task} (h : Kept a st) :
    Kept a (queueAttestationRead st s' t) := by
  kept_unfold [Workflow.queueAttestationRead]
  repeat' kept_step

theorem Kept.waitAttestation {st : Stepping} {ti : Nat} (h : Kept a st) : Kept a (waitAttestation st ti) := by
  kept_unfold [Workflow.waitAttestation]
  repeat' kept_step

theorem Kept.holdRetro {st : Stepping} {ti : Nat} {t : Task} {hold : RetroHold} {n : Notice} (h : Kept a st) :
    Kept a (holdRetro st ti t hold n) := by
  kept_unfold [Workflow.holdRetro]
  repeat' kept_step

theorem Kept.awaitChildren {st : Stepping} {ti : Nat} {t : Task} {mb : Bool} {c : Handoff} {n : Notice}
    {reason : String} (h : Kept a st) : Kept a (awaitChildren st ti t mb c n reason) := by
  kept_unfold [Workflow.awaitChildren]
  repeat' kept_step

theorem Kept.holdsStart {st : Stepping} {t : Task} {mb : Bool} {c : Handoff} {n : Notice} {reason : String}
    (h : Kept a st) : Kept a (holdsStart st t mb c n reason).2 := by
  show KeptP a _
  kept_unfold [Workflow.holdsStart]
  repeat' kept_step

theorem Kept.finishPass {st : Stepping} (h : Kept a st) : Kept a (finishPass st) := by
  kept_unfold [Workflow.finishPass]
  repeat' kept_step

theorem Kept.finishRounds {st : Stepping} : ∀ {n : Nat}, Kept a st → Kept a (finishRounds n st)
  | 0, h => h
  | n + 1, h => by
    unfold Workflow.finishRounds
    dsimp only
    split
    · exact Kept.finishPass h
    · exact Kept.finishRounds (Kept.finishPass h)

theorem Kept.finishAttested {st : Stepping} (h : Kept a st) : Kept a (finishAttested st) := Kept.finishRounds h

theorem Kept.mergeAttested {st : Stepping} {ti : Nat} (h : Kept a st) : Kept a (mergeAttested st ti).2 := by
  show KeptP a _
  kept_unfold [Workflow.mergeAttested]
  repeat' kept_step

theorem Kept.passAttested {st : Stepping} {ti : Nat} (h : Kept a st) : Kept a (passAttested st ti).2 := by
  show KeptP a _
  kept_unfold [Workflow.passAttested]
  repeat' kept_step

theorem Kept.clearRejoinedRound {st : Stepping} {t : Task} {place : Int64} {step : LineStep} (h : Kept a st) :
    Kept a (clearRejoinedRound st t place step) := by
  obtain ⟨rows, linked, hr⟩ := clearRejoinedRound_frame st t place step
  rw [hr]; exact h

theorem Kept.waitVerifying {st : Stepping} {ti : Nat} (h : Kept a st) : Kept a (waitVerifying st ti) := by
  kept_unfold [Workflow.waitVerifying]
  repeat' kept_step


theorem Kept.releaseVerifying {st : Stepping} (h : Kept a st) : Kept a (Workflow.releaseVerifying st) := by
  kept_unfold [Workflow.releaseVerifying, Std.Legacy.Range.forIn_eq_forIn_range']
  repeat' kept_step

theorem Kept.rejoinAttester {st : Stepping} {ti : Nat} {c : Bool} (h : Kept a st) : Kept a (rejoinAttester st ti c) := by
  kept_unfold [Workflow.rejoinAttester]
  repeat' kept_step

theorem Kept.takeMerge {st : Stepping} {t : Task} {line : LineStep} {claim : String} {n : Notice}
    (h : Kept a st) : Kept a (takeMerge st t line claim n) := by
  kept_unfold [Workflow.takeMerge]
  repeat' kept_step

theorem Kept.enterReady {st : Stepping} {t : Task} {step : LineStep} {claim reason : String} {mb fromAgent : Bool}
    {c : Handoff} {n : Notice} {failed : FailedInput} (h : Kept a st) :
    Kept a (enterReady st t step claim mb c reason n fromAgent failed fresh) := by
  kept_unfold [Workflow.enterReady]
  repeat' kept_step

theorem Kept.enter {st : Stepping} {t : Task} {mb : Bool} {c : Handoff} {reason : String} {n : Notice} {fresh : Bool}
    (h : Kept a st) : Kept a (enter st t mb c reason n fresh) := by
  kept_unfold [Workflow.enter]
  repeat' kept_step

theorem Kept.moveOn {st : Stepping} {ti : Nat} {c : Handoff} {n : Notice} {w : StepRecord} (h : Kept a st) :
    Kept a (moveOn st ti c n w) := by
  kept_unfold [Workflow.moveOn]
  repeat' kept_step

/-- The tell of a stall at the merge's gate (`tellGateStalled`) writes a told record and a notice alone. -/
theorem Kept.tellGateStalled {st : Stepping} {t : Task} (h : Kept a st) : Kept a (tellGateStalled st t) := by
  kept_unfold [Workflow.tellGateStalled, Workflow.tellGateNotice]
  repeat' kept_step

/-- The tell of work a blocked join lacks (`tellGateWorkStalled`) writes a told record and a notice
alone. -/
theorem Kept.tellGateWorkStalled {st : Stepping} {t : Task} (h : Kept a st) : Kept a (tellGateWorkStalled st t) := by
  kept_unfold [Workflow.tellGateWorkStalled, Workflow.tellGateNotice]
  repeat' kept_step

/-- The read the settle asks at the run of a task's place (`queueAttestationReadAtRun`): its stepping is
the input, or the input with the read emitted. -/
theorem Kept.queueAttestationReadAtRun {st : Stepping} {s' : State} {t : Task} (h : Kept a st) :
    Kept a (queueAttestationReadAtRun st s' t).1 := by
  unfold Workflow.queueAttestationReadAtRun
  generalize latestRunAt s'.runs t.id t.«at» = p
  obtain ⟨run, ok⟩ := p
  cases ok
  · exact h
  · simp only [Bool.not_true, Bool.false_eq_true, ↓reduceIte]
    split
    · exact h
    · exact kept_emit h

/-- The same read where the walk split its pair (`kept_step` splits the match): the stepping it names. -/
theorem Kept.queueAttestationReadAtRun_eq {st y : Stepping} {s' : State} {t : Task} {b : Bool}
    (he : Workflow.queueAttestationReadAtRun st s' t = (y, b)) (h : Kept a st) : Kept a y := by
  have hk := Kept.queueAttestationReadAtRun (s' := s') (t := t) h
  rw [he] at hk
  exact hk

/-- One settle pass keeps the fields in `Kept`, including when it queues a read or tells a stall. -/
theorem Kept.settlePass {st : Stepping} (h : Kept a st) : Kept a (settlePass st) := by
  kept_unfold [Workflow.settlePass]
  repeat' kept_step
  all_goals first
    | exact Kept.queueAttestationReadAtRun_eq (by assumption) (by assumption)
    | exact Kept.queueAttestationReadAtRun (by assumption)

theorem Kept.settleAttestations {st : Stepping} (h : Kept a st) : Kept a (settleAttestations st) :=
  SettleRepeat.settle_inv (Kept a) (fun _ hx => Kept.settlePass hx) st h

theorem Kept.releaseHeldRetro {st : Stepping} (h : Kept a st) : Kept a (releaseHeldRetro st) := by
  kept_unfold [Workflow.releaseHeldRetro]
  repeat' kept_step

/-! ## The join of the carried joins -/

/-- doc.go: a running task whose Wait is join, JoinUnqueued and not AgentHeldByChildren, at a place of its line, so
its step at At has a Role, Place and Phase. -/
def JoinsAgain (t : Task) : Prop :=
  t.state = TaskRunning ∧ t.wait = WaitJoin ∧ t.joinUnqueued = true ∧ t.agentHeldByChildren = false ∧
    (stepAt t t.«at»).2 = true

instance (t : Task) : Decidable (JoinsAgain t) := by unfold JoinsAgain; infer_instance

/-- doc.go: `t` after the pass: JoinUnqueued becomes false where `t` is joined again. -/
def joinedTask (t : Task) : Task := if JoinsAgain t then { t with joinUnqueued := false } else t

/-- The state the pass reads at the task at index `k` of `s`: each task up to and including `k` as the pass writes it
(`joinedTask`), each after it as in `s`. -/
def joinStateAt (s : State) (k : Nat) : State :=
  { s with tasks := (s.tasks.take (k + 1)).map joinedTask ++ s.tasks.drop (k + 1) }

/-- The gate snapshot a carried join of `t` names, read on `s`: if its last capture has a nonempty head and the inputs
of its head's read are ready, the capture of those inputs; otherwise an absent snapshot. -/
def carriedGate (s : State) (t : Task) : GateSnapshot :=
  if t.gateSnapshot.present && t.gateSnapshot.head != "" then
    if (readInputs s t).2 then (gateSnapshotOf s t (readInputs s t).1).gateSnapshot else default
  else default

/-- doc.go: `t` joined again (join, Carried) at its JoinAttempt, with the Role, Place and Phase of its step at At, and
the gate snapshot it reads on `s` (`carriedGate`). -/
def carriedJoin (s : State) (t : Task) : Effect :=
  { (default : Effect) with
    kind := EffectJoin
    join := { (default : Join) with
      task := t.id, attempt := t.joinAttempt, role := (stepAt t t.«at»).1.role, place := t.«at»,
      phase := (stepAt t t.«at»).1.phase, carried := true, snapshot := carriedGate s t } }

/-- The joins of the tasks of `s` before index `n`, in task order: each task that joins again, as the pass writes it,
its gate read on the state the pass has reached at it (`joinStateAt`). -/
def carriedJoinsTo (s : State) : Nat → List Effect
  | 0 => []
  | k + 1 => carriedJoinsTo s k ++
      (if JoinsAgain (s.tasks.getD k default) then
        [carriedJoin (joinStateAt s k) (joinedTask (s.tasks.getD k default))]
      else [])

/-- The joins of the tasks of `s`, in their order. -/
def carriedJoins (s : State) : List Effect := carriedJoinsTo s s.tasks.length

/-- The next carried join follows the joins at earlier task indices. -/
theorem carriedJoins_take_succ (s : State) (k : Nat) (_hk : k < s.tasks.length) :
    carriedJoinsTo s (k + 1) =
      carriedJoinsTo s k ++
        (if JoinsAgain (s.tasks.getD k default) then
          [carriedJoin (joinStateAt s k) (joinedTask (s.tasks.getD k default))]
        else []) := by
  rfl

/-- Effects numbered one after another after the id `last`. -/
def numbered : Core.EffectID → List Effect → List Effect
  | _, [] => []
  | last, e :: es => { e with id := last + 1 } :: numbered (last + 1) es

/-- The last id `numbered last es` gives. -/
def lastOf : Core.EffectID → List Effect → Core.EffectID
  | last, [] => last
  | last, _ :: es => lastOf (last + 1) es

/-- doc.go's fourth pass from the stepping `C`: where Lingers is false, each task `JoinsAgain` names is joined again
in task order, its JoinUnqueued becomes false, and its join names the gate snapshot read on the state the pass has
reached at it (`carriedJoins`); where the tree lingers, nothing. -/
def JoinedAgain (C D : Stepping) : Prop :=
  (C.s.lingers = true → D = C) ∧
  (C.s.lingers = false →
    D = { s := { C.s with tasks := C.s.tasks.map joinedTask, lastEffect := lastOf C.s.lastEffect (carriedJoins C.s) },
          effects := C.effects ++ numbered C.s.lastEffect (carriedJoins C.s),
          «at» := C.«at» })

theorem numbered_append : ∀ (last : Core.EffectID) (es : List Effect) (e : Effect),
    numbered last (es ++ [e]) = numbered last es ++ [{ e with id := lastOf last es + 1 }] ∧
    lastOf last (es ++ [e]) = lastOf last es + 1
  | _, [], _ => ⟨rfl, rfl⟩
  | last, f :: es, e => by
    obtain ⟨h1, h2⟩ := numbered_append (last + 1) es e
    exact ⟨by simp [numbered, lastOf, h1], by simp [lastOf, h2]⟩

theorem joinsAgain_bool (t : Task) :
    (!(stepAt t t.«at»).2 || t.state != TaskRunning || t.wait != WaitJoin || !t.joinUnqueued ||
      t.agentHeldByChildren) = !decide (JoinsAgain t) := by
  unfold JoinsAgain
  by_cases h1 : (stepAt t t.«at»).2 = true <;> by_cases h2 : t.state = TaskRunning <;>
    by_cases h3 : t.wait = WaitJoin <;> by_cases h4 : t.joinUnqueued = true <;>
    by_cases h5 : t.agentHeldByChildren = true <;> simp_all

theorem take_set_step (l : List Task) (k : Nat) (hk : k < l.length) (x : Task) :
    ((l.take k).map joinedTask ++ l.drop k).set k x = (l.take k).map joinedTask ++ x :: l.drop (k + 1) := by
  have hlen : ((l.take k).map joinedTask).length = k := by simp [Nat.min_eq_left (Nat.le_of_lt hk)]
  rw [List.set_append_right _ _ (by omega), hlen, Nat.sub_self, List.drop_eq_getElem_cons hk]
  rfl

theorem take_succ_map (l : List Task) (k : Nat) (hk : k < l.length) :
    (l.take (k + 1)).map joinedTask ++ l.drop (k + 1) =
      (l.take k).map joinedTask ++ joinedTask l[k] :: l.drop (k + 1) := by
  simp only [List.take_add_one, List.getElem?_eq_getElem hk, Option.toList_some, List.map_append, List.map_cons,
    List.map_nil, List.append_assoc, List.singleton_append]

/-- A carried join's gate reads of the state only its tasks, its evidence and its generation. -/
theorem carriedGate_congr {a b : State} (ht : a.tasks = b.tasks) (he : a.evidence = b.evidence)
    (hg : a.generation = b.generation) (t : Task) : carriedGate a t = carriedGate b t := by
  have hr : readInputs a t = readInputs b t := by
    unfold readInputs neededAttestationHeads
    rw [ht, he]
  have hs : ∀ i, gateSnapshotOf a t i = gateSnapshotOf b t i := by
    intro i
    unfold gateSnapshotOf
    rw [hg]
  unfold carriedGate
  rw [hr, hs]

/-- A task whose last join has no captured gate head names no gate snapshot. -/
theorem carriedGate_uncaptured {s : State} {t : Task}
    (h : t.gateSnapshot.present = false ∨ t.gateSnapshot.head = "") :
    carriedGate s t = default := by
  unfold carriedGate
  rcases h with h | h <;> simp [h]

theorem carriedJoin_congr {a b : State} (ht : a.tasks = b.tasks) (he : a.evidence = b.evidence)
    (hg : a.generation = b.generation) (t : Task) : carriedJoin a t = carriedJoin b t := by
  unfold carriedJoin
  rw [carriedGate_congr ht he hg t]

/-- The carried joins read of the state only its tasks, its evidence and its generation. -/
theorem carriedJoins_congr {a b : State} (ht : a.tasks = b.tasks) (he : a.evidence = b.evidence)
    (hg : a.generation = b.generation) : carriedJoins a = carriedJoins b := by
  have h : ∀ n, carriedJoinsTo a n = carriedJoinsTo b n := by
    intro n
    induction n with
    | zero => rfl
    | succ n ih =>
      have hc := carriedJoin_congr (a := joinStateAt a n) (b := joinStateAt b n)
        (by simp only [joinStateAt, ht]) (by simp only [joinStateAt, he]) (by simp only [joinStateAt, hg])
      simp only [carriedJoinsTo, ih, ht, hc]
  unfold carriedJoins
  rw [h, ht]

/-- Where no task of `s` joins again, the pass emits no join before any index up to its length. -/
theorem carriedJoinsTo_nil {s : State} (h : ∀ t ∈ s.tasks, ¬ JoinsAgain t) :
    ∀ n, n ≤ s.tasks.length → carriedJoinsTo s n = []
  | 0, _ => rfl
  | n + 1, hn => by
    have hk : n < s.tasks.length := Nat.lt_of_succ_le hn
    have hj : ¬ JoinsAgain (s.tasks.getD n default) := by
      rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hk, Option.getD_some]
      exact h _ (List.getElem_mem hk)
    simp only [carriedJoinsTo, carriedJoinsTo_nil h n (Nat.le_of_lt hk), hj, ↓reduceIte, List.append_nil]

/-- Where no task of `s` joins again, the pass emits no join. -/
theorem carriedJoins_nil {s : State} (h : ∀ t ∈ s.tasks, ¬ JoinsAgain t) : carriedJoins s = [] :=
  carriedJoinsTo_nil h _ (Nat.le_refl _)

/-- The join pass after the tasks before `k`. -/
def joinsSoFar (C : Stepping) (k : Nat) : Stepping :=
  { s := { C.s with
      tasks := (C.s.tasks.take k).map joinedTask ++ C.s.tasks.drop k,
      lastEffect := lastOf C.s.lastEffect (carriedJoinsTo C.s k) },
    effects := C.effects ++ numbered C.s.lastEffect (carriedJoinsTo C.s k),
    «at» := C.«at» }

theorem joinsSoFar_getD (C : Stepping) (k : Nat) (hk : k < C.s.tasks.length) :
    (joinsSoFar C k).s.tasks.getD k default = C.s.tasks[k] := by
  have hlen : ((C.s.tasks.take k).map joinedTask).length = k := by simp [Nat.min_eq_left (Nat.le_of_lt hk)]
  simp only [joinsSoFar, List.getD_eq_getElem?_getD]
  rw [List.getElem?_append_right (by omega), hlen, Nat.sub_self, List.drop_eq_getElem_cons hk]
  rfl

/-- The pass at the task at index `k`, from `joinsSoFar C k`, as the copy writes it: the task written, then its join,
whose gate is read on the state that write leaves. -/
theorem joinsSoFar_step (C : Stepping) (k : Nat) (hk : k < C.s.tasks.length) :
    (if JoinsAgain C.s.tasks[k] then
      (emit { joinsSoFar C k with
          s.tasks := putTask (joinsSoFar C k).s.tasks k { C.s.tasks[k] with joinUnqueued := false } }
        (carriedJoin { (joinsSoFar C k).s with
            tasks := putTask (joinsSoFar C k).s.tasks k { C.s.tasks[k] with joinUnqueued := false } }
          { C.s.tasks[k] with joinUnqueued := false })).2
     else joinsSoFar C k) = joinsSoFar C (k + 1) := by
  have hT := take_succ_map C.s.tasks k hk
  have hgd : C.s.tasks.getD k default = C.s.tasks[k] := by
    rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hk, Option.getD_some]
  by_cases hj : JoinsAgain C.s.tasks[k]
  · have hjt : joinedTask C.s.tasks[k] = { C.s.tasks[k] with joinUnqueued := false } := by
      simp only [joinedTask, hj, ↓reduceIte]
    have hJ : carriedJoinsTo C.s (k + 1) =
        carriedJoinsTo C.s k ++ [carriedJoin (joinStateAt C.s k) { C.s.tasks[k] with joinUnqueued := false }] := by
      simp only [carriedJoinsTo, hgd, hj, ↓reduceIte, hjt]
    have hc : carriedJoin { (joinsSoFar C k).s with
          tasks := putTask (joinsSoFar C k).s.tasks k { C.s.tasks[k] with joinUnqueued := false } }
        { C.s.tasks[k] with joinUnqueued := false } =
        carriedJoin (joinStateAt C.s k) { C.s.tasks[k] with joinUnqueued := false } := by
      apply carriedJoin_congr
      · simp only [joinsSoFar, joinStateAt, putTask, take_set_step C.s.tasks k hk, hT, hjt]
      · rfl
      · rfl
    obtain ⟨hn, hl⟩ := numbered_append C.s.lastEffect (carriedJoinsTo C.s k)
      (carriedJoin (joinStateAt C.s k) { C.s.tasks[k] with joinUnqueued := false })
    rw [hc, ite_eq_left hj]
    simp only [joinsSoFar, emit_eq, putTask, take_set_step C.s.tasks k hk, hT, hJ, hn, hl, hjt, List.append_assoc]
  · have hJ : carriedJoinsTo C.s (k + 1) = carriedJoinsTo C.s k := by
      simp only [carriedJoinsTo, hgd, hj, ↓reduceIte, List.append_nil]
    have hjt : joinedTask C.s.tasks[k] = C.s.tasks[k] := by simp only [joinedTask, hj, ↓reduceIte]
    rw [ite_eq_right hj]
    simp only [joinsSoFar, hJ]
    rw [hT, hjt, ← List.drop_eq_getElem_cons hk]

theorem joinedAgain_joinCarried (C : Stepping) : JoinedAgain C (joinCarried C) := by
  refine ⟨fun h => ?_, fun h => ?_⟩
  · unfold joinCarried
    simp [h]
  · unfold joinCarried
    simp only [h, Bool.false_eq_true, ↓reduceIte, Std.Legacy.Range.forIn_eq_forIn_range', Id.run_bind,
      Id.run_pure]
    have hsize : [:C.s.tasks.length].size = C.s.tasks.length := by simp [Std.Legacy.Range.size]
    rw [hsize]
    generalize hres : (forIn (List.range' 0 C.s.tasks.length) C _ : Id Stepping) = res
    have hF : res = joinsSoFar C C.s.tasks.length := by
      rw [← hres]
      refine forIn_range_induct _ _ _ (fun k b => b = joinsSoFar C k) (by simp [joinsSoFar, lastOf, numbered,
        carriedJoinsTo]) ?_
      intro k b hk hb
      subst hb
      refine ⟨joinsSoFar C (k + 1), ?_, rfl⟩
      rw [joinsSoFar_getD C k hk, joinsAgain_bool, ← joinsSoFar_step C k hk]
      by_cases hj : JoinsAgain C.s.tasks[k]
      · simp only [hj, decide_true, Bool.not_true, Bool.false_eq_true, ↓reduceIte]
        rfl
      · simp only [hj, decide_false, Bool.not_false, ↓reduceIte]
        rfl
    rw [hF]
    simp only [joinsSoFar, List.take_length, List.drop_length, List.append_nil, h]
    rfl

/-- info: 'Workflow.SettleKeeps.joinedAgain_joinCarried' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms joinedAgain_joinCarried
/-- info: 'Workflow.SettleKeeps.Kept.settleAttestations' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Kept.settleAttestations
/-- info: 'Workflow.SettleKeeps.Kept.releaseHeldRetro' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Kept.releaseHeldRetro

end Workflow.SettleKeeps
