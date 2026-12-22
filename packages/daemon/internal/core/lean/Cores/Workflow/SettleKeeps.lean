import Cores.Workflow.SettleRules
import Cores.Workflow.SignOffRest

/-!
# What the passes of a `Settle` keep, and the join of the carried joins

The attestation settle and retro release keep the event's time and the settings the later passes read. A joined
entry can retire an open run before the run-end pass, but the effect log must already name its end or record a
stopped end for it. `Kept` tracks that distinction.

`JoinedAgain` states doc.go's fourth pass (lines 693-695) and `joinedAgain_joinCarried` proves the copy's
`joinCarried` meets it.
-/

namespace Workflow.SettleKeeps

open Workflow

set_option linter.unusedSimpArgs false

def matchesOpenRunEnd (r : OpenRun) (e : Effect) : Bool :=
  e.kind == EffectEndStep && (e.step.generation != 0 || e.step.result == ResultStopped) &&
    e.step.generation == r.generation && e.step.claim == r.claim && namesRun e.step r

def AccountsOpenRuns (a st : Stepping) : Prop :=
  st.s.openRuns.Sublist a.s.openRuns ∧
    ∀ r ∈ a.s.openRuns, r ∉ st.s.openRuns → ∃ e ∈ st.effects, matchesOpenRunEnd r e = true

instance (a st : Stepping) : Decidable (AccountsOpenRuns a st) := by
  unfold AccountsOpenRuns
  infer_instance

def Kept (a st : Stepping) : Prop :=
  st.«at» = a.«at» ∧ AccountsOpenRuns a st ∧ st.s.generation = a.s.generation ∧ st.s.lingers = a.s.lingers ∧
    st.s.mergeCannotLand = a.s.mergeCannotLand ∧ st.s.outOfWorkflow = a.s.outOfWorkflow ∧
    st.s.treeWaits = a.s.treeWaits

private theorem matchesOpenRunEnd_kind {r : OpenRun} {e : Effect} (h : matchesOpenRunEnd r e = true) :
    e.kind = EffectEndStep := by
  simp only [matchesOpenRunEnd, Bool.and_eq_true, beq_iff_eq, and_assoc] at h
  exact h.1

theorem Kept.refl (a : Stepping) : Kept a a :=
  ⟨rfl, ⟨List.Sublist.refl _, fun _ hr hno => (hno hr).elim⟩, rfl, rfl, rfl, rfl, rfl⟩

theorem Kept.trans {a b c : Stepping} (h1 : Kept a b) (h2 : Kept b c)
    (hends : ∀ e ∈ b.effects, e.kind = EffectEndStep →
      ∃ f ∈ c.effects, f.kind = EffectEndStep ∧ f.step = e.step) : Kept a c := by
  refine ⟨h2.1.trans h1.1, ⟨h2.2.1.1.trans h1.2.1.1, ?_⟩, h2.2.2.1.trans h1.2.2.1, h2.2.2.2.1.trans h1.2.2.2.1,
    h2.2.2.2.2.1.trans h1.2.2.2.2.1, h2.2.2.2.2.2.1.trans h1.2.2.2.2.2.1, h2.2.2.2.2.2.2.trans h1.2.2.2.2.2.2⟩
  intro r hr hgone
  by_cases hb : r ∈ b.s.openRuns
  · exact h2.2.1.2 r hb hgone
  · obtain ⟨e, he, hm⟩ := h1.2.1.2 r hr hb
    obtain ⟨f, hf, hk, hs⟩ := hends e he (matchesOpenRunEnd_kind hm)
    have heK := matchesOpenRunEnd_kind hm
    refine ⟨f, hf, ?_⟩
    unfold matchesOpenRunEnd at hm ⊢
    simpa only [hk, hs, heK] using hm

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

private theorem kept_append {st : Stepping} {es : List Effect} (h : Kept a st) :
    Kept a { st with effects := st.effects ++ es } := by
  refine ⟨h.1, ⟨h.2.1.1, ?_⟩, h.2.2⟩
  intro r hr hgone
  obtain ⟨e, he, hm⟩ := h.2.1.2 r hr hgone
  exact ⟨e, List.mem_append_left _ he, hm⟩

theorem kept_emit {st : Stepping} {f : Effect} (h : Kept a st) : Kept a (emit st f).2 := kept_append h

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
    {lostWorkers : List LostWorker} {g : Option GroupTake} {cy : List GroupReport} (h : Kept a x) :
    Kept a ⟨⟨issue, tree, x.s.generation, owner, x.s.lingers, mergerOwed, receipts, attests, evidence, told,
      pullRequest, implementer, movedAt, tasks, runs, rows, applied, owed, lastEffect, planRoles, x.s.outOfWorkflow,
      ownArchitect, childrenWait, childrenWaitedAt, openChildren, beneath, resting, linked, closeHeld, entries,
      agentWaiters, runningAgentsKnown, runningAgents, x.s.openRuns, x.s.treeWaits, x.s.mergeCannotLand,
      x.s.awaitingPerson, x.s.ownState, openStep, lostWorkers⟩, x.effects, x.«at», g, cy⟩ :=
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
  rw [owe_eq]; exact kept_append h

theorem Kept.mootOwed {st : Stepping} {m : Owed → Bool} {by_ : Core.Withdrawal} (h : Kept a st) :
    Kept a (mootOwed st m by_) := by
  rw [mootOwed_eq]; exact kept_append h

theorem Kept.leftFrom {st : Stepping} {t : Task} {d : Int64} (h : Kept a st) : Kept a (leftFrom st t d) := by
  unfold Workflow.leftFrom
  split
  · exact Kept.mootOwed h
  · exact h

theorem Kept.forgetRunningAgent {st : Stepping} {task : String} (h : Kept a st) :
    Kept a (forgetRunningAgent st task) := by
  obtain ⟨ra, hr⟩ := forgetRunningAgent_eq st task
  rw [hr]; exact h

theorem Kept.clearSignOff {st : Stepping} {t : Task} (h : Kept a st) : Kept a (clearSignOff st t) := by
  obtain ⟨rows, hr⟩ := clearSignOff_eq st t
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
  rw [hr]; exact kept_append h

theorem Kept.removeAgentWait {st : Stepping} {i : Nat} (h : Kept a st) : Kept a (removeAgentWait st i) := h

theorem Kept.mootAgentWait {st : Stepping} {i : Nat} {by_ : Core.Withdrawal} (h : Kept a st) :
    Kept a (mootAgentWait st i by_) := by
  unfold Workflow.mootAgentWait
  exact Kept.removeAgentWait (kept_emit h)

theorem Kept.mootAgentMember {st : Stepping} {task : String} {place : Int64} {by_ : Core.Withdrawal}
    (h : Kept a st) : Kept a (mootAgentMember st task place by_) := by
  kept_unfold [Workflow.mootAgentMember, Workflow.mootAgentWaits]
  repeat' kept_step

theorem Kept.waitAgent {st : Stepping} {t : Task} {step : LineStep} {start : Owe} {since : Core.Time}
    (h : Kept a st) : Kept a (waitAgent st t step start since) := by
  kept_unfold [Workflow.waitAgent]
  repeat' kept_step

theorem Kept.waitMember {st : Stepping} {t : Task} {place : Int64} {step : LineStep} {start : Owe}
    {since : Core.Time} (h : Kept a st) : Kept a (waitMember st t place step start since) := by
  kept_unfold [Workflow.waitMember]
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

theorem Kept.awaitChildren {st : Stepping} {ti : Nat} {t : Task} {mb : Bool} {c : Handoff} {r : String} {n : Notice}
    (h : Kept a st) : Kept a (awaitChildren st ti t mb c r n) := by
  kept_unfold [Workflow.awaitChildren]
  repeat' kept_step

theorem Kept.holdsStart {st : Stepping} {t : Task} {mb : Bool} {c : Handoff} {r : String} {n : Notice}
    (h : Kept a st) : Kept a (holdsStart st t mb c r n).2 := by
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
    {c : Handoff} {n : Notice} {failed : FailedInput} {fresh : Bool} (h : Kept a st) :
    Kept a (enterReady st t step claim mb c reason n fromAgent failed fresh) := by
  kept_unfold [Workflow.enterReady]
  repeat' kept_step

theorem Kept.enterMember {st : Stepping} {t : Task} {p : Int64} {mb : Bool} {c : Handoff} {reason : String}
    {told : Notice} {fa : Bool} {fd : FailedInput} {fresh : Bool} (h : Kept a st) :
    Kept a (enterMember st t p mb c reason told fa fd fresh) := by
  kept_unfold [Workflow.enterMember]
  repeat' kept_step

theorem Kept.enterMembers {t : Task} {mb : Bool} {c : Handoff} {reason : String} {fresh : Bool} :
    ∀ {ps : List Int64} {st : Stepping} {told : Notice},
      Kept a st → Kept a (enterMembers st t mb c reason ps told fresh)
  | [], _, _, h => h
  | _ :: _, _, _, h => by
    simp only [Workflow.enterMembers]
    exact Kept.enterMembers (Kept.enterMember h)

private theorem endUnnamedGroupRun_accounts (n : Nat) (st : Stepping) (r : OpenRun) :
    (∃ suffix, (endUnnamedGroupRun n st r).effects = st.effects ++ suffix) ∧
      ∃ e ∈ (endUnnamedGroupRun n st r).effects, matchesOpenRunEnd r e = true := by
  unfold endUnnamedGroupRun
  split
  · rename_i h
    obtain ⟨e, he, hn⟩ := List.any_eq_true.mp h
    exact ⟨⟨[], (List.append_nil _).symm⟩, e, List.mem_of_mem_take he, hn⟩
  · let q := if r.entry > 0 then
        mootOwed st (fun o => o.task == r.task && o.role == r.role && o.entry == r.entry) Core.RunEnd
      else st
    let f : Effect := { (default : Effect) with
      kind := EffectEndStep, step := { (default : StepRecord) with
        task := r.task, place := r.place, role := r.role, claim := r.claim, entry := r.entry,
        result := ResultStopped, generation := r.generation }, id := q.s.lastEffect + 1 }
    have hlog : (endRunStopped st r).effects = q.effects ++ [f] := rfl
    have hq : ∃ extra, q.effects = st.effects ++ extra := by
      unfold q
      split
      · rw [mootOwed_eq]
        exact ⟨_, rfl⟩
      · exact ⟨[], (List.append_nil _).symm⟩
    have hf : matchesOpenRunEnd r f = true := by simp [matchesOpenRunEnd, namesRun, f]
    obtain ⟨extra, hq⟩ := hq
    refine ⟨⟨extra ++ [f], by rw [hlog, hq, List.append_assoc]⟩, f, ?_, hf⟩
    rw [hlog]
    exact List.mem_append_right _ List.mem_cons_self

private theorem endGroupEntryRuns_accounts (st : Stepping) (t : Task) (last : Int64) :
    AccountsOpenRuns st (endGroupEntryRuns st t last) := by
  have walk (n : Nat) (rs : List OpenRun) (x : Stepping) :
      (∃ suffix, (rs.foldl (endUnnamedGroupRun n) x).effects = x.effects ++ suffix) ∧
        ∀ r ∈ rs, ∃ e ∈ (rs.foldl (endUnnamedGroupRun n) x).effects, matchesOpenRunEnd r e = true := by
    induction rs generalizing x with
    | nil => exact ⟨⟨[], (List.append_nil _).symm⟩, fun _ hr => (List.not_mem_nil hr).elim⟩
    | cons r rs ih =>
      obtain ⟨⟨pre, hp⟩, e, he, hn⟩ := endUnnamedGroupRun_accounts n x r
      obtain ⟨⟨post, hq⟩, ha⟩ := ih (endUnnamedGroupRun n x r)
      simp only [List.foldl_cons]
      refine ⟨⟨pre ++ post, by rw [hq, hp, List.append_assoc]⟩, ?_⟩
      intro u hu
      rcases List.mem_cons.mp hu with rfl | hu
      · refine ⟨e, ?_, hn⟩
        rw [hq]
        exact List.mem_append_left _ he
      · exact ha u hu
  unfold AccountsOpenRuns endGroupEntryRuns
  dsimp only
  refine ⟨List.filter_sublist, ?_⟩
  intro r hr hgone
  let over := fun r : OpenRun =>
    r.task == t.id && r.generation == st.s.generation && groupStart t <= r.place && r.place <= last
  change r ∉ st.s.openRuns.filter (fun r => !over r) at hgone
  have hselected : r ∈ st.s.openRuns.filter over := by
    refine List.mem_filter.mpr ⟨hr, ?_⟩
    cases ho : over r with
    | true => rfl
    | false => exact False.elim (hgone (List.mem_filter.mpr ⟨hr, by simp [ho]⟩))
  exact (walk st.effects.length _ st).2 r hselected

private theorem Kept.retireEntryRuns {st : Stepping} {t : Task} {last : Int64} (h : Kept a st) :
    Kept a (endGroupEntryRuns st t last) := by
  have hf := Rows.endGroupEntryRuns_frame st t last
  have hstep := hf.stepping
  have hlocal : Kept st (endGroupEntryRuns st t last) := by
    refine ⟨?_, endGroupEntryRuns_accounts st t last, ?_, ?_, ?_, ?_, ?_⟩ <;> rw [hstep]
  obtain ⟨suffix, hs⟩ := hf.append
  exact h.trans hlocal (fun e he hk => ⟨e, by rw [hs]; exact List.mem_append_left suffix he, hk, rfl⟩)

theorem Kept.enterGroup {st : Stepping} {t : Task} {mb : Bool} {c : Handoff} {reason : String} {n : Notice}
    {fresh : Bool} (h : Kept a st) : Kept a (enterGroup st t mb c reason n fresh) := by
  unfold Workflow.enterGroup
  exact Kept.enterMembers (Kept.mootAgentTask (kept_update (Kept.retireEntryRuns h)))

theorem Kept.enter {st : Stepping} {t : Task} {mb : Bool} {c : Handoff} {reason : String} {n : Notice} {fresh : Bool}
    (h : Kept a st) : Kept a (enter st t mb c reason n fresh) := by
  kept_unfold [Workflow.enter]
  repeat' kept_step

theorem Kept.moveOn {st : Stepping} {ti : Nat} {c : Handoff} {n : Notice} {w : StepRecord} (h : Kept a st) :
    Kept a (moveOn st ti c n w) := by
  kept_unfold [Workflow.moveOn]
  repeat' kept_step

/-- The sign-off's move writes only effects (`acceptedMove`, `markAccepted`). -/
theorem Kept.acceptedMove {st : Stepping} {p : Phase} {t : Task} {n : Nat} (h : Kept a st) :
    Kept a (acceptedMove p t n st) := by
  refine ⟨by rw [acceptedMove_at]; exact h.1, ⟨by rw [acceptedMove_s]; exact h.2.1.1, ?_⟩, ?_⟩
  · intro r hr hg
    rw [acceptedMove_s] at hg
    obtain ⟨e, he, hm⟩ := h.2.1.2 r hr hg
    have hmem : (e.kind, e.step) ∈ (Workflow.acceptedMove p t n st).effects.map (fun f => (f.kind, f.step)) := by
      rw [acceptedMove_map _ (fun _ => rfl)]
      exact List.mem_map_of_mem he
    obtain ⟨f, hf, hk⟩ := List.mem_map.mp hmem
    refine ⟨f, hf, ?_⟩
    have hKind : f.kind = e.kind := congrArg Prod.fst hk
    have hStep : f.step = e.step := congrArg Prod.snd hk
    unfold matchesOpenRunEnd
    rw [hKind, hStep]
    exact hm
  · rw [acceptedMove_s]
    exact h.2.2

theorem Kept.settlePass {st : Stepping} (h : Kept a st) : Kept a (settlePass st) := by
  kept_unfold [Workflow.settlePass]
  repeat' kept_step

theorem Kept.settleSignOffs {st : Stepping} (h : Kept a st) : Kept a (settleSignOffs st) :=
  SignOffRest.settleSignOffs_of (Kept a) (fun _ _ _ _ _ _ _ _ hK => Kept.acceptedMove (Kept.moveOn hK)) st h

theorem Kept.settleAttestations {st : Stepping} (h : Kept a st) : Kept a (settleAttestations st) :=
  SettleRepeat.settle_inv_of (Kept a) (fun _ hx => Kept.settlePass hx) (fun _ hx => Kept.settleSignOffs hx) st h

theorem Kept.mootAgentWaits {st : Stepping} {mask : AgentWaiter → Bool} {by_ : Core.Withdrawal}
    (h : Kept a st) : Kept a (mootAgentWaits st mask by_) := by
  kept_unfold [Workflow.mootAgentWaits]
  repeat' kept_step

theorem Kept.setAgentWaitFailure {st : Stepping} {episode : Core.EffectID} {why : FailedInput}
    (h : Kept a st) : Kept a (setAgentWaitFailure st episode why) := by
  obtain ⟨waiters, hx⟩ := setAgentWaitFailure_eq st episode why
  rw [hx]
  exact h

private theorem kept_oweFailedFrom {st : Stepping} {n : Nat} {id : String} {p : Int64} {why : FailedInput}
    (h : Kept a st) :
    Kept a { st with effects := oweFailedFrom st.effects n id (place := p) why } := by
  refine ⟨h.1, ⟨h.2.1.1, ?_⟩, h.2.2⟩
  intro r hr hGone
  obtain ⟨e, he, hm⟩ := h.2.1.2 r hr hGone
  let f := fun e : Effect => (e.kind, e.step)
  have hproj : (oweFailedFrom st.effects n id (place := p) why).map f = st.effects.map f := by
    rcases oweFailedFrom_shape st.effects n id (place := p) why with h | ⟨i, -, hi⟩
    · rw [h]
    · rw [hi, List.map_set]
      change (st.effects.map f).set i (f (st.effects.getD i default)) = st.effects.map f
      rw [← List.map_set, C5Frames.set_getD_self]
  have he' : f e ∈ (oweFailedFrom st.effects n id (place := p) why).map f := by
    rw [hproj]
    exact List.mem_map_of_mem he
  obtain ⟨out, ho, hFields⟩ := List.mem_map.mp he'
  refine ⟨out, ho, ?_⟩
  have hKind : out.kind = e.kind := congrArg Prod.fst hFields
  have hStep : out.step = e.step := congrArg Prod.snd hFields
  unfold matchesOpenRunEnd
  rw [hKind, hStep]
  exact hm

theorem Kept.returnInput {st : Stepping} {id : String} {place : Int64} {why : FailedInput} {c : Handoff}
    (h : Kept a st) : Kept a (returnInput st id place why c) := by
  let t := st.s.tasks.getD (taskIndex st.s.tasks id).1 default
  let l := Workflow.leftFrom st t place
  let u := { t with «at» := place, state := TaskRunning, wait := "", pass := t.pass + 1 }
  let b := { l with s.tasks := putTask l.s.tasks (taskIndex st.s.tasks id).1 u }
  let x := Workflow.enter b u true c "" default
  let y := { x with effects := oweFailedFrom x.effects b.effects.length id place why }
  have hx : Kept a x := Kept.enter (kept_update (Kept.leftFrom h))
  have hy : Kept a y := kept_oweFailedFrom hx
  unfold Workflow.returnInput
  simp only [Id.run_bind, Id.run_pure]
  refine kept_forIn hy fun _ _ q hq => ?_
  dsimp only [Id.run, pure, bind]
  split
  · split
    · exact keptStep_done (Kept.setAgentWaitFailure hq)
    · exact keptStep_done hq
  · exact keptStep_yield hq

theorem Kept.returnInputStep {st : Stepping} {t : Task} {r : Row} {c : Handoff} {id : String}
    (h : Kept a st) : Kept a (returnInputStep st t r c id) := by
  have mark {x : Stepping} {n : Nat} {id : String} {p : Int64} {why : FailedInput} (hx : Kept a x) :
      Kept a (markAgentWait x n id p why) := by
    obtain ⟨ws, hEq⟩ := markAgentWait_eq x n id (place := p) why
    rw [hEq]
    exact hx
  unfold Workflow.returnInputStep
  dsimp only
  split
  · exact h
  · exact mark (kept_oweFailedFrom (Kept.enter (kept_update (Kept.leftFrom h))))

theorem Kept.returnInputs {st : Stepping} {ids : List String} {why : FailedInput} {c : Handoff}
    (h : Kept a st) : Kept a (returnInputs st ids why c) := by
  kept_unfold [Workflow.returnInputs]
  repeat' kept_step

theorem Kept.holdInputs {ids : List String} {st : Stepping} (h : Kept a st) : Kept a (holdInputs st ids) := by
  induction ids generalizing st with
  | nil => exact h
  | cons id ids ih =>
    unfold Workflow.holdInputs
    apply ih
    split
    · exact h
    · exact Kept.waitVerifying h

theorem Kept.returnAttestedAt {st : Stepping} {ti : Nat} {place : Int64} {c : Handoff}
    (h : Kept a st) : Kept a (returnAttestedAt st ti place c).2 := by
  show KeptP a _
  kept_unfold [Workflow.returnAttestedAt]
  repeat' kept_step

theorem Kept.returnAttested {st : Stepping} {ti : Nat} {c : Handoff}
    (h : Kept a st) : Kept a (returnAttested st ti c).2 := Kept.returnAttestedAt h

theorem Kept.returnWork {st : Stepping} {ti : Nat} {rt : Int64} {c : Handoff} {reason : String}
    {n : Notice} {w : StepRecord} (h : Kept a st) : Kept a (returnWork st ti rt c reason n w) := by
  kept_unfold [Workflow.returnWork]
  repeat' kept_step

theorem Kept.startMemberWait {st : Stepping} {ti i : Nat} (h : Kept a st) : Kept a (startMemberWait st ti i) := by
  kept_unfold [Workflow.startMemberWait]
  repeat' kept_step

theorem Kept.startWaitingMembers {st : Stepping} {ti : Nat} {ws : List AgentWaiter} (h : Kept a st) :
    Kept a (startWaitingMembers st ti ws) := by
  kept_unfold [Workflow.startWaitingMembers]
  repeat' kept_step

theorem Kept.enterGroupAgain {st : Stepping} {ti : Nat} {p : Int64} (h : Kept a st) :
    Kept a (enterGroupAgain st ti p) := by
  kept_unfold [Workflow.enterGroupAgain]
  repeat' kept_step

theorem Kept.rerunEach {ti : Nat} {rs : List (MemberReport × String)} {st : Stepping} (h : Kept a st) :
    Kept a (rerunEach st ti rs) := by
  induction rs generalizing st with
  | nil => exact h
  | cons x xs ih => exact ih (Kept.enterMember h)

theorem Kept.returnFailedInput {st : Stepping} {task : String} {f : GroupFailure} {c : Handoff}
    (h : Kept a st) : Kept a (returnFailedInput st task f c) := by
  kept_unfold [Workflow.returnFailedInput]
  repeat' kept_step

theorem Kept.holdAttestedAt {st : Stepping} {ti : Nat} {p : Int64}
    (h : Kept a st) : Kept a (holdAttestedAt st ti p).2.2.2 := by
  unfold Workflow.holdAttestedAt
  simp only [Id.run_bind, Id.run_pure]
  split
  · exact h
  split
  · exact h
  · apply kept_forIn (Kept.waitAttestation h)
    intro _ _ x hx
    exact keptStep_yield (Kept.tellInputHead hx)

theorem Kept.holdMembersAttested {ti : Nat} {rs : List MemberReport} {p : Stepping × Bool × List GroupFailure}
    (h : Kept a p.1) : Kept a (holdMembersAttested ti rs p).1 := by
  induction rs generalizing p with
  | nil => exact h
  | cons m ms ih =>
    obtain ⟨st, held, failures⟩ := p
    unfold Workflow.holdMembersAttested
    split
    · exact ih (Kept.holdAttestedAt h)
    · exact ih h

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

/-- doc.go: `t` joined again (join, Carried) at its JoinAttempt, with the Role, Place and Phase of its step at At. -/
def carriedJoin (t : Task) : Effect :=
  { (default : Effect) with
    kind := EffectJoin
    join := { (default : Join) with
      task := t.id, attempt := t.joinAttempt, role := (stepAt t t.«at»).1.role, place := t.«at»,
      phase := (stepAt t t.«at»).1.phase, carried := true } }

/-- doc.go: `t` after the pass: JoinUnqueued becomes false where `t` is joined again. -/
def joinedTask (t : Task) : Task := if JoinsAgain t then { t with joinUnqueued := false } else t

/-- The joins of the tasks `ts`, in their order. -/
def carriedJoins (ts : List Task) : List Effect := (ts.filter fun t => decide (JoinsAgain t)).map carriedJoin

/-- Effects numbered one after another after the id `last`. -/
def numbered : Core.EffectID → List Effect → List Effect
  | _, [] => []
  | last, e :: es => { e with id := last + 1 } :: numbered (last + 1) es

/-- The last id `numbered last es` gives. -/
def lastOf : Core.EffectID → List Effect → Core.EffectID
  | last, [] => last
  | last, _ :: es => lastOf (last + 1) es

/-- doc.go's fourth pass from the stepping `C`: where Lingers is false, each task `JoinsAgain` names is joined again
in task order, and its JoinUnqueued becomes false; where the tree lingers, nothing. -/
def JoinedAgain (C D : Stepping) : Prop :=
  (C.s.lingers = true → D = C) ∧
  (C.s.lingers = false →
    D = { C with
          s := { C.s with tasks := C.s.tasks.map joinedTask, lastEffect := lastOf C.s.lastEffect (carriedJoins C.s.tasks) },
          effects := C.effects ++ numbered C.s.lastEffect (carriedJoins C.s.tasks) })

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

theorem carriedJoins_take_succ (l : List Task) (k : Nat) (hk : k < l.length) :
    carriedJoins (l.take (k + 1)) =
      carriedJoins (l.take k) ++ (if JoinsAgain l[k] then [carriedJoin l[k]] else []) := by
  unfold carriedJoins
  simp only [List.take_add_one, List.getElem?_eq_getElem hk, Option.toList_some, List.filter_append]
  by_cases h : JoinsAgain l[k] <;> simp [h]

/-- The join pass after the tasks before `k`. -/
def joinsSoFar (C : Stepping) (k : Nat) : Stepping :=
  { C with
    s := { C.s with
      tasks := (C.s.tasks.take k).map joinedTask ++ C.s.tasks.drop k,
      lastEffect := lastOf C.s.lastEffect (carriedJoins (C.s.tasks.take k)) },
    effects := C.effects ++ numbered C.s.lastEffect (carriedJoins (C.s.tasks.take k)) }

theorem joinsSoFar_getD (C : Stepping) (k : Nat) (hk : k < C.s.tasks.length) :
    (joinsSoFar C k).s.tasks.getD k default = C.s.tasks[k] := by
  have hlen : ((C.s.tasks.take k).map joinedTask).length = k := by simp [Nat.min_eq_left (Nat.le_of_lt hk)]
  simp only [joinsSoFar, List.getD_eq_getElem?_getD]
  rw [List.getElem?_append_right (by omega), hlen, Nat.sub_self, List.drop_eq_getElem_cons hk]
  rfl

theorem joinsSoFar_step (C : Stepping) (k : Nat) (hk : k < C.s.tasks.length) :
    (if JoinsAgain C.s.tasks[k] then
      (emit { joinsSoFar C k with
          s.tasks := putTask (joinsSoFar C k).s.tasks k { C.s.tasks[k] with joinUnqueued := false } }
        (carriedJoin C.s.tasks[k])).2
     else joinsSoFar C k) = joinsSoFar C (k + 1) := by
  have hT := take_succ_map C.s.tasks k hk
  have hJ := carriedJoins_take_succ C.s.tasks k hk
  by_cases hj : JoinsAgain C.s.tasks[k]
  · simp only [hj, ↓reduceIte] at hJ ⊢
    obtain ⟨hn, hl⟩ := numbered_append C.s.lastEffect (carriedJoins (C.s.tasks.take k)) (carriedJoin C.s.tasks[k])
    have hjt : joinedTask C.s.tasks[k] = { C.s.tasks[k] with joinUnqueued := false } := by
      simp only [joinedTask, hj, ↓reduceIte]
    simp only [joinsSoFar, emit_eq, putTask, take_set_step C.s.tasks k hk, hT, hJ, hn, hl, hjt,
      List.append_assoc]
  · simp only [hj, ↓reduceIte, List.append_nil] at hJ ⊢
    have hjt : joinedTask C.s.tasks[k] = C.s.tasks[k] := by simp only [joinedTask, hj, ↓reduceIte]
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
        carriedJoins]) ?_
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
/-- info: 'Workflow.SettleKeeps.Kept.settleSignOffs' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Kept.settleSignOffs
/-- info: 'Workflow.SettleKeeps.Kept.releaseHeldRetro' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Kept.releaseHeldRetro

end Workflow.SettleKeeps
