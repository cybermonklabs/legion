import Cores.Workflow.LoadedPlan
import Cores.Workflow.ProgressPassHead
import Cores.Workflow.DoneKept

/-!
# Every fact keeps the loader's contracts on lines and rows (INFRA-6532)

`Kept` (`ProgressKept.lean`) carries three loader contracts from a fact's first state to its end: distinct task ids
(`C5Frames.DistinctTasks`, `plan.FromBlocks` refusing one id on two blocks, `plan/blocks.go:66-67`), every implementing
step the Implementer's (`ImplementerSteps`) and every kept completion completed (`CompletionsCompleted`,
`LoadedPlan.lean`).

- A core event changes no task's id or line (`DoneKept.step_keeps_tasks`, where the ids are distinct), so it keeps the
  ids distinct and every implementing step the Implementer's.
- A core event writes a row at seven sites, each keeping a completion completed: a report's row, completed at its
  time but at least 1 (`Step.lean:820-822`); an entry's row, which holds no Commit and no Record (`enteredRow`); a
  reviewer's decision cleared on a row the state keeps (`enterReady`'s busy-agent release); a rejoin's row, which holds
  no Commit and no Record (`rejoinedRow`); a decision put back or deferred (`keepHeldApproval`, `withoutDeferred`,
  `tellStuckMergeState`); and the head a reviewer read (`reviewedHead`). The walk is `ProgressPassHead.lean`'s, over the
  rows (`Rc`, `rc_step`).
- A write of the engine leaves the ids distinct (the contract on acts asks the loader's contract of the state it leaves,
  `ActsOK`); it changes a line only where it loads a plan (`FirstPlan`, `ReadmittedFresh`, which load lines and rows
  that keep both contracts) or walks the retro beside the merge (`RunStarted`, which takes a step off); and it changes
  a row only by its decision (`GitHubWrite`) or by clearing its handoff (`HandoffCleared`). A write of the review
  handler (`EngineWrite.reviewWrite`) and a write no constructor models (`EngineWrite.unlisted`) admit any state: each
  field's case of each is its own named `sorry`.
-/

namespace Workflow

namespace Completions

open Progress PassHead

set_option linter.unusedSimpArgs false

/-- A row keeps the contract: where it holds a completion, it is completed. -/
def Good (w : Row) : Prop := (w.commit ≠ "" ∨ w.record ≠ "") → w.completed ≠ 0

theorem good_of_completed {w : Row} (h : w.completed ≠ 0) : Good w := fun _ => h

theorem good_of_blank {w : Row} (hc : w.commit = "") (hr : w.record = "") : Good w := by
  intro h
  rcases h with h | h
  · exact absurd hc h
  · exact absurd hr h

theorem max_one_ne_zero (a : Int64) : max a 1 ≠ 0 := by
  intro h
  by_cases ha : a ≤ 1
  · have : max a 1 = 1 := by simp [max, ha]
    rw [this] at h
    exact absurd h (by decide)
  · have : max a 1 = a := by simp [max, ha]
    rw [this] at h
    subst h
    exact ha (by decide)

/-! ## The frame -/

/-- The stepping's rows keep the contract. -/
def Rc (st : Stepping) : Prop := ∀ w ∈ st.s.rows, Good w

def RcP (p : Bool × Stepping) : Prop := Rc p.2

def RcStep : ForInStep Stepping → Prop
  | .yield y => Rc y
  | .done y => Rc y

def RcStepM {β : Type} : ForInStep (Stepping × β) → Prop
  | .yield z => Rc z.1
  | .done z => Rc z.1

def OptRc (o : Option (Bool × Stepping)) : Prop := ∀ r, o = some r → RcP r

def OptRcStep {β : Type} : ForInStep (Option (Bool × Stepping) × β) → Prop
  | .yield z => OptRc z.1
  | .done z => OptRc z.1

/-- The output of an event keeps the contract. -/
def RcR (p : State × List Effect) : Prop := CompletionsCompleted p.1

theorem rc_init (s : State) (t : Core.Time) (h : CompletionsCompleted s) : Rc { s, effects := [], «at» := t } := h

theorem rc_emit {st : Stepping} {f : Effect} (h : Rc st) : Rc (emit st f).2 := by
  unfold emit
  exact h

theorem rc_ite {a b : Stepping} {c : Prop} [Decidable c] (ha : Rc a) (hb : Rc b) : Rc (if c then a else b) := by
  split
  · exact ha
  · exact hb

/-- A write of a stepping that keeps its rows, whatever else it writes. -/
theorem rc_update {x : Stepping} {issue tree owner : String} {generation : Int64} {lingers mergerOwed : Bool}
    {receipts : List MergerReceipt} {attests : Bool} {evidence : List Attestation} {told : List Told}
    {pullRequest : PullRequest} {implementer : String} {movedAt : Core.Time} {tasks : List Task} {runs : List Run}
    {applied : List Applied} {owed : List Owed} {lastEffect : Core.EffectID} {planRoles : List String}
    {outOfWorkflow : Bool} {ownArchitect : String} {childrenWait : ChildrenWait} {childrenWaitedAt : Core.Time}
    {openChildren : List OpenChild} {beneath : List String} {resting : List RestingRoot} {linked : List PullRequest}
    {closeHeld : Bool} {entries : List RoleEntry} {agentWaiters : List AgentWaiter} {runningAgentsKnown : Bool}
    {runningAgents : List AgentOccupant} {openRuns : List OpenRun} {treeWaits mergeCannotLand : Bool}
    {effects : List Effect} {at' : Core.Time} (h : Rc x) :
    Rc ⟨⟨issue, tree, generation, owner, lingers, mergerOwed, receipts, attests, evidence, told,
      pullRequest, implementer, movedAt, tasks, runs, x.s.rows, applied, owed, lastEffect, planRoles, outOfWorkflow,
      ownArchitect, childrenWait, childrenWaitedAt, openChildren, beneath, resting, linked, closeHeld, entries,
      agentWaiters, runningAgentsKnown, runningAgents, openRuns, treeWaits, mergeCannotLand⟩, effects, at'⟩ :=
  h

theorem good_put {rows : List Row} {r : Row} (hrows : ∀ w ∈ rows, Good w) (hr : Good r) :
    ∀ w ∈ putRow rows r, Good w := by
  intro w hw
  unfold putRow at hw
  rcases mem_put_cases hw with h | h
  · rw [h]; exact hr
  · exact hrows w h

/-- A write of a stepping that puts one row that keeps the contract into its rows. -/
theorem rc_put {x : Stepping} {r : Row} {issue tree owner : String} {generation : Int64} {lingers mergerOwed : Bool}
    {receipts : List MergerReceipt} {attests : Bool} {evidence : List Attestation} {told : List Told}
    {pullRequest : PullRequest} {implementer : String} {movedAt : Core.Time} {tasks : List Task} {runs : List Run}
    {applied : List Applied} {owed : List Owed} {lastEffect : Core.EffectID} {planRoles : List String}
    {outOfWorkflow : Bool} {ownArchitect : String} {childrenWait : ChildrenWait} {childrenWaitedAt : Core.Time}
    {openChildren : List OpenChild} {beneath : List String} {resting : List RestingRoot} {linked : List PullRequest}
    {closeHeld : Bool} {entries : List RoleEntry} {agentWaiters : List AgentWaiter} {runningAgentsKnown : Bool}
    {runningAgents : List AgentOccupant} {openRuns : List OpenRun} {treeWaits mergeCannotLand : Bool}
    {effects : List Effect} {at' : Core.Time} (h : Rc x) (hr : Good r) :
    Rc ⟨⟨issue, tree, generation, owner, lingers, mergerOwed, receipts, attests, evidence, told,
      pullRequest, implementer, movedAt, tasks, runs, putRow x.s.rows r, applied, owed, lastEffect, planRoles,
      outOfWorkflow, ownArchitect, childrenWait, childrenWaitedAt, openChildren, beneath, resting, linked, closeHeld,
      entries, agentWaiters, runningAgentsKnown, runningAgents, openRuns, treeWaits, mergeCannotLand⟩, effects, at'⟩ :=
  good_put h hr

/-- A write of a stepping that maps its rows by a function that keeps the contract. -/
theorem rc_map {x : Stepping} {f : Row → Row} {issue tree owner : String} {generation : Int64}
    {lingers mergerOwed : Bool}
    {receipts : List MergerReceipt} {attests : Bool} {evidence : List Attestation} {told : List Told}
    {pullRequest : PullRequest} {implementer : String} {movedAt : Core.Time} {tasks : List Task} {runs : List Run}
    {applied : List Applied} {owed : List Owed} {lastEffect : Core.EffectID} {planRoles : List String}
    {outOfWorkflow : Bool} {ownArchitect : String} {childrenWait : ChildrenWait} {childrenWaitedAt : Core.Time}
    {openChildren : List OpenChild} {beneath : List String} {resting : List RestingRoot} {linked : List PullRequest}
    {closeHeld : Bool} {entries : List RoleEntry} {agentWaiters : List AgentWaiter} {runningAgentsKnown : Bool}
    {runningAgents : List AgentOccupant} {openRuns : List OpenRun} {treeWaits mergeCannotLand : Bool}
    {effects : List Effect} {at' : Core.Time} (h : Rc x) (hf : ∀ w, Good w → Good (f w)) :
    Rc ⟨⟨issue, tree, generation, owner, lingers, mergerOwed, receipts, attests, evidence, told,
      pullRequest, implementer, movedAt, tasks, runs, x.s.rows.map f, applied, owed, lastEffect, planRoles,
      outOfWorkflow, ownArchitect, childrenWait, childrenWaitedAt, openChildren, beneath, resting, linked, closeHeld,
      entries, agentWaiters, runningAgentsKnown, runningAgents, openRuns, treeWaits, mergeCannotLand⟩, effects, at'⟩ := by
  intro w hw
  obtain ⟨v, hv, rfl⟩ := List.mem_map.mp hw
  exact hf v (h v hv)

/-- A write of the input state `s0` of an event that keeps its rows. -/
theorem rc_updateS {s0 : State} {issue tree owner : String} {generation : Int64} {lingers mergerOwed : Bool}
    {receipts : List MergerReceipt} {attests : Bool} {evidence : List Attestation} {told : List Told}
    {pullRequest : PullRequest} {implementer : String} {movedAt : Core.Time} {tasks : List Task} {runs : List Run}
    {applied : List Applied} {owed : List Owed} {lastEffect : Core.EffectID} {planRoles : List String}
    {outOfWorkflow : Bool} {ownArchitect : String} {childrenWait : ChildrenWait} {childrenWaitedAt : Core.Time}
    {openChildren : List OpenChild} {beneath : List String} {resting : List RestingRoot} {linked : List PullRequest}
    {closeHeld : Bool} {entries : List RoleEntry} {agentWaiters : List AgentWaiter} {runningAgentsKnown : Bool}
    {runningAgents : List AgentOccupant} {openRuns : List OpenRun} {treeWaits mergeCannotLand : Bool}
    {effects : List Effect} {at' : Core.Time} (h : CompletionsCompleted s0) :
    Rc ⟨⟨issue, tree, generation, owner, lingers, mergerOwed, receipts, attests, evidence, told,
      pullRequest, implementer, movedAt, tasks, runs, s0.rows, applied, owed, lastEffect, planRoles, outOfWorkflow,
      ownArchitect, childrenWait, childrenWaitedAt, openChildren, beneath, resting, linked, closeHeld, entries,
      agentWaiters, runningAgentsKnown, runningAgents, openRuns, treeWaits, mergeCannotLand⟩, effects, at'⟩ :=
  h

theorem rc_bind {m : Id Stepping} {k : Stepping → Id Stepping} (hm : Rc m) (hk : ∀ y, Rc y → Rc (k y)) :
    Rc (m >>= k) := hk _ hm

theorem rcP_bind {m : Id Stepping} {k : Stepping → Id (Bool × Stepping)} (hm : Rc m)
    (hk : ∀ y, Rc y → RcP (k y)) : RcP (m >>= k : Id (Bool × Stepping)) := hk _ hm

theorem rc_pure {x : Stepping} (h : Rc x) : Rc (pure x : Id Stepping) := h

theorem rc_run {x : Id Stepping} (h : Rc x) : Rc (Id.run x) := h

theorem rcP_run {x : Id (Bool × Stepping)} (h : RcP x) : RcP (Id.run x) := h

theorem rcP_pure {b : Bool} {x : Stepping} (h : Rc x) : RcP (pure (b, x) : Id (Bool × Stepping)) := h

theorem rcP_mk {b : Bool} {x : Stepping} (h : Rc x) : RcP (b, x) := h

theorem rcP_ite {a b : Id (Bool × Stepping)} {c : Prop} [Decidable c] (ha : RcP a) (hb : RcP b) :
    RcP (if c then a else b) := by
  split
  · exact ha
  · exact hb

theorem rc_forIn {α : Type} {init : Stepping} {l : List α} {f : α → Stepping → Id (ForInStep Stepping)}
    (h0 : Rc init) (hf : ∀ a ∈ l, ∀ y, Rc y → RcStep (f a y)) : Rc (forIn l init f) := by
  induction l generalizing init with
  | nil => exact h0
  | cons a l ih =>
    rw [List.forIn_cons]
    have h1 := hf a List.mem_cons_self init h0
    generalize f a init = m at h1 ⊢
    cases m with
    | yield y => exact ih h1 fun b hb => hf b (List.mem_cons_of_mem _ hb)
    | done y => exact h1

theorem rc_forIn_fst {α β : Type} {init : Stepping × β} {l : List α}
    {f : α → Stepping × β → Id (ForInStep (Stepping × β))} (h0 : Rc init.1)
    (hf : ∀ a ∈ l, ∀ y : Stepping × β, Rc y.1 → RcStepM (f a y)) : Rc (Id.run (forIn l init f)).1 := by
  induction l generalizing init with
  | nil => exact h0
  | cons a l ih =>
    rw [List.forIn_cons]
    have h1 := hf a List.mem_cons_self init h0
    generalize f a init = m at h1 ⊢
    cases m with
    | yield y => exact ih h1 fun b hb => hf b (List.mem_cons_of_mem _ hb)
    | done y => exact h1

theorem rc_bind_fst {β : Type} {m : Id (Stepping × β)} {k : Stepping × β → Id Stepping} (hm : Rc (Id.run m).1)
    (hk : ∀ y : Stepping × β, Rc y.1 → Rc (k y)) : Rc (m >>= k : Id Stepping) := hk _ hm

theorem rcStepM_yield {β : Type} {a : Stepping} {b : β} (h : Rc a) :
    RcStepM (pure (ForInStep.yield ⟨a, b⟩) : Id _) := h

theorem rcStepM_done {β : Type} {a : Stepping} {b : β} (h : Rc a) :
    RcStepM (pure (ForInStep.done ⟨a, b⟩) : Id _) := h

theorem rcStepM_yield_var {β : Type} {y : Stepping × β} (h : Rc y.1) :
    RcStepM (pure (ForInStep.yield y) : Id _) := h

theorem rcStepM_done_var {β : Type} {y : Stepping × β} (h : Rc y.1) :
    RcStepM (pure (ForInStep.done y) : Id _) := h

theorem rcStep_bind {m : Id Stepping} {k : Stepping → Id (ForInStep Stepping)} (hm : Rc m)
    (hk : ∀ y, Rc y → RcStep (k y)) : RcStep (m >>= k : Id (ForInStep Stepping)) := hk _ hm

theorem rcStep_yield {y : Stepping} (h : Rc y) : RcStep (pure (ForInStep.yield y) : Id _) := h

theorem rcStep_done {y : Stepping} (h : Rc y) : RcStep (pure (ForInStep.done y) : Id _) := h

theorem rcStep_ite {a b : Id (ForInStep Stepping)} {c : Prop} [Decidable c] (ha : RcStep a) (hb : RcStep b) :
    RcStep (if c then a else b) := by
  split
  · exact ha
  · exact hb

theorem optRc_forIn {α β : Type} {init : Option (Bool × Stepping) × β} {l : List α}
    {f : α → Option (Bool × Stepping) × β → Id (ForInStep (Option (Bool × Stepping) × β))}
    (h0 : OptRc init.1) (hf : ∀ a ∈ l, ∀ y : Option (Bool × Stepping) × β, OptRc y.1 → OptRcStep (f a y)) :
    OptRc (Id.run (forIn l init f)).1 := by
  induction l generalizing init with
  | nil => exact h0
  | cons a l ih =>
    rw [List.forIn_cons]
    have h1 := hf a List.mem_cons_self init h0
    generalize f a init = m at h1 ⊢
    cases m with
    | yield y => exact ih h1 fun b hb => hf b (List.mem_cons_of_mem _ hb)
    | done y => exact h1

theorem rcP_bind_early {β : Type} {m : Id (Option (Bool × Stepping) × β)}
    {k : Option (Bool × Stepping) × β → Id (Bool × Stepping)}
    (hm : OptRc (Id.run m).1) (hk : ∀ y : Option (Bool × Stepping) × β, OptRc y.1 → RcP (k y)) :
    RcP (m >>= k : Id (Bool × Stepping)) := hk _ hm

theorem optRcStep_done {β : Type} {b : Bool} {x : Stepping} {c : β} (h : Rc x) :
    OptRcStep (pure (ForInStep.done (some (b, x), c)) : Id _) := by
  intro r hr
  cases hr
  exact h

theorem optRcStep_yield_none {β : Type} {c : β} : OptRcStep (pure (ForInStep.yield (none, c)) : Id _) := by
  intro r hr
  cases hr

theorem optRcStep_yield_same {β : Type} {o : Option (Bool × Stepping)} {c : β} (h : OptRc o) :
    OptRcStep (pure (ForInStep.yield (o, c)) : Id _) := h

theorem optRc_some {o : Option (Bool × Stepping)} {r : Bool × Stepping} (h : OptRc o) (hr : o = some r) :
    RcP (pure r : Id (Bool × Stepping)) := h r hr

theorem optRc_none : OptRc none := by
  intro r hr
  cases hr

theorem rc_emit' {st : Stepping} {f : Effect} (h : Rc st) : Rc (emit st f).2 := rc_emit h

theorem rc_init' {s : State} {e : List Effect} {t : Core.Time} (h : CompletionsCompleted s) : Rc ⟨s, e, t⟩ := h

theorem rcR_mk {x : Stepping} {l : List Effect} (h : Rc x) : RcR (x.s, l) := h

theorem rcR_same {s : State} {l : List Effect} (h : CompletionsCompleted s) : RcR (s, l) := h

theorem rcR_state {e : State} {l : List Effect} (h : Rc ⟨e, [], 0⟩) : RcR (e, l) := h

theorem rcR_pure {p : State × List Effect} (h : RcR p) : RcR (pure p : Id (State × List Effect)) := h

theorem rcR_run {x : Id (State × List Effect)} (h : RcR x) : RcR (Id.run x) := h

theorem rcR_ite {a b : Id (State × List Effect)} {c : Prop} [Decidable c] (ha : RcR a) (hb : RcR b) :
    RcR (if c then a else b) := by
  split
  · exact ha
  · exact hb

theorem rcR_bind {m : Id Stepping} {k : Stepping → Id (State × List Effect)} (hm : Rc m)
    (hk : ∀ y, Rc y → RcR (k y)) : RcR (m >>= k : Id (State × List Effect)) := hk _ hm

theorem rcR_bind_fst {β : Type} {m : Id (Stepping × β)} {k : Stepping × β → Id (State × List Effect)}
    (hm : Rc (Id.run m).1) (hk : ∀ y : Stepping × β, Rc y.1 → RcR (k y)) :
    RcR (m >>= k : Id (State × List Effect)) := hk _ hm

theorem rc_of_s {y : Stepping} {e : List Effect} {t : Core.Time} (h : Rc y) : Rc ⟨y.s, e, t⟩ := h

theorem cc_s {y : Stepping} (h : Rc y) : CompletionsCompleted y.s := h

theorem cc_fst {p : State × List Effect} (h : RcR p) : CompletionsCompleted p.1 := h

theorem cc_state {e : State} (h : Rc ⟨e, [], 0⟩) : CompletionsCompleted e := h

theorem cc_ite {a b : State} {c : Prop} [Decidable c] (ha : CompletionsCompleted a) (hb : CompletionsCompleted b) :
    CompletionsCompleted (if c then a else b) := by
  split
  · exact ha
  · exact hb

open Lean Elab Tactic Meta in
/-- One step of `Rc`, `RcP` or `RcStep` by the head of the term the goal names (`PassHead.ph_step`'s walk, over the
rows). A write of the rows leaves the row it puts, or the function it maps them by, as a goal of its own. -/
elab "rc_step" : tactic => do
  let tgt ← withTransparency .none <| whnf (← instantiateMVars (← getMainTarget))
  if tgt.isForall then
    evalTactic (← `(tactic| intros))
    return
  unless tgt.isApp do
    throwError "rc_step: expected an applied row frame predicate"
  let pred := tgt.getAppFn.constName?
  unless pred == some ``Workflow.Completions.Rc || pred == some ``Workflow.Completions.RcP ||
      pred == some ``Workflow.Completions.RcStep || pred == some ``Workflow.Completions.RcStepM ||
      pred == some ``Workflow.Completions.OptRc || pred == some ``Workflow.Completions.OptRcStep ||
      pred == some ``Workflow.Completions.RcR || pred == some ``Workflow.Progress.CompletionsCompleted do
    throwError "rc_step: the goal is no row frame predicate"
  let x := tgt.appArg!.consumeMData
  if x.isFVar then
    evalTactic (← `(tactic| assumption))
    return
  if x.isLet then
    evalTactic (← `(tactic| dsimp only))
    return
  if pred == some ``Workflow.Progress.CompletionsCompleted then
    let isSProj := match x with
      | .proj ``Workflow.Stepping 0 _ => true
      | _ => x.isAppOfArity ``Workflow.Stepping.s 1
    let isFst := match x with
      | .proj ``Prod 0 _ => true
      | _ => x.isAppOfArity ``Prod.fst 3
    if x.isAppOf ``ite then evalTactic (← `(tactic| first | apply cc_ite | split))
    else if isSProj then evalTactic (← `(tactic| apply cc_s))
    else if isFst then evalTactic (← `(tactic| apply cc_fst))
    else if x.isAppOf ``Workflow.State.mk then evalTactic (← `(tactic| apply cc_state))
    else evalTactic (← `(tactic| split))
    return
  if pred == some ``Workflow.Completions.OptRc then
    evalTactic (← `(tactic| first | exact optRc_none | apply optRc_forIn))
    return
  if pred == some ``Workflow.Completions.RcStepM then
    let y := x.appArg!
    match y.getAppFn.constName? with
    | some ``ForInStep.done =>
      evalTactic (← `(tactic| first | apply rcStepM_done_var; assumption | apply rcStepM_done))
    | some ``ForInStep.yield =>
      evalTactic (← `(tactic| first | apply rcStepM_yield_var; assumption | apply rcStepM_yield))
    | _ => evalTactic (← `(tactic| split))
    return
  if pred == some ``Workflow.Completions.OptRcStep then
    let y := x.appArg!
    match y.getAppFn.constName? with
    | some ``ForInStep.done => evalTactic (← `(tactic| apply optRcStep_done))
    | some ``ForInStep.yield =>
      evalTactic (← `(tactic| first | exact optRcStep_yield_none | apply optRcStep_yield_same))
    | _ => evalTactic (← `(tactic| split))
    return
  let n := match x with
    | .proj ``Prod 1 _ => some ``Prod.snd
    | _ => x.getAppFn.constName?
  let env ← getEnv
  let t ← (match n with
    | some ``ite =>
      if pred == some ``Workflow.Completions.Rc then `(tactic| first | apply rc_ite | split)
      else if pred == some ``Workflow.Completions.RcP then `(tactic| first | apply rcP_ite | split)
      else if pred == some ``Workflow.Completions.RcStep then `(tactic| first | apply rcStep_ite | split)
      else if pred == some ``Workflow.Completions.RcR then `(tactic| first | apply rcR_ite | split)
      else `(tactic| split)
    | some ``dite => `(tactic| split)
    | some c =>
      if isMatcherCore env c then `(tactic| split)
      else if c == ``Bind.bind then
        if pred == some ``Workflow.Completions.RcP then `(tactic| first | apply rcP_bind | apply rcP_bind_early)
        else if pred == some ``Workflow.Completions.RcStep then `(tactic| apply rcStep_bind)
        else if pred == some ``Workflow.Completions.RcR then `(tactic| first | apply rcR_bind | apply rcR_bind_fst)
        else `(tactic| first | apply rc_bind | apply rc_bind_fst)
      else if c == ``ForIn.forIn then `(tactic| apply rc_forIn)
      else if c == ``Prod.fst then
        if x.appArg!.isFVar then `(tactic| assumption)
        else if x.appArg!.isAppOf ``Prod.mk then `(tactic| dsimp only)
        else `(tactic| apply rc_forIn_fst)
      else if c == ``Id.run then
        if pred == some ``Workflow.Completions.RcP then `(tactic| apply rcP_run)
        else if pred == some ``Workflow.Completions.RcR then `(tactic| apply rcR_run)
        else `(tactic| apply rc_run)
      else if c == ``Pure.pure then
        if pred == some ``Workflow.Completions.RcStep then
          match x.appArg!.getAppFn.constName? with
          | some ``ForInStep.yield => `(tactic| apply rcStep_yield)
          | _ => `(tactic| apply rcStep_done)
        else if pred == some ``Workflow.Completions.RcP then
          if x.appArg!.isFVar then `(tactic| (apply optRc_some <;> assumption)) else `(tactic| apply rcP_pure)
        else if pred == some ``Workflow.Completions.RcR then `(tactic| apply rcR_pure)
        else `(tactic| apply rc_pure)
      else if c == ``Prod.mk then
        if pred == some ``Workflow.Completions.RcR then
          let a := x.getArg! 2
          let isStepState := match a with
            | .proj ``Workflow.Stepping 0 _ => true
            | _ => a.isAppOfArity ``Workflow.Stepping.s 1
          if isStepState then `(tactic| apply rcR_mk)
          else if a.isFVar then `(tactic| apply rcR_same)
          else `(tactic| apply rcR_state)
        else `(tactic| apply rcP_mk)
      else if c == ``Prod.snd then do
        let inner := match x with
          | .proj _ _ e => e
          | _ => x.appArg!
        match inner.getAppFn.constName? with
        | some ``Workflow.emit => `(tactic| apply rc_emit')
        | some c' =>
          let lemma := Name.str `Workflow.Completions.Rc c'.componentsRev.head!.toString
          unless env.contains lemma do throwError "rc_step: no lemma {lemma}"
          let id := mkIdent lemma
          `(tactic| apply $id)
        | none => throwError "rc_step: no step for {x}"
      else if c == ``Workflow.Stepping.mk then
        let st := x.getArg! 0
        if st.isAppOf ``Workflow.State.mk then
          let rows := st.getArg! 15
          let base? : Expr → Option Expr := fun e => match e with
            | .proj ``Workflow.State 15 b => some b
            | _ => if e.isAppOfArity ``Workflow.State.rows 1 then some e.appArg! else none
          let fromStep : Expr → Bool := fun e => match base? e with
            | some (.proj ``Workflow.Stepping 0 _) => true
            | some b => b.isAppOfArity ``Workflow.Stepping.s 1
            | none => false
          if rows.isAppOfArity ``Workflow.putRow 2 then `(tactic| apply rc_put)
          else if rows.isAppOfArity ``List.map 4 then `(tactic| apply rc_map)
          else if fromStep rows then `(tactic| apply rc_update)
          else `(tactic| apply rc_updateS)
        else
          let isSProj := match st with
            | .proj ``Workflow.Stepping 0 _ => true
            | _ => st.isAppOfArity ``Workflow.Stepping.s 1
          if isSProj then `(tactic| apply rc_of_s) else `(tactic| apply rc_init')
      else do
        let lemma := Name.str `Workflow.Completions.Rc c.componentsRev.head!.toString
        unless env.contains lemma do throwError "rc_step: no lemma {lemma}"
        let id := mkIdent lemma
        `(tactic| apply $id)
    | none => throwError "rc_step: no step for {x}" : TacticM (TSyntax `tactic))
  evalTactic t

/-! ## The rows each writer puts -/

/-- The row `rowOf` answers is one the rows keep, or the zero row, which holds no completion. -/
theorem good_rowOf {rows : List Row} {task : String} {place : Int64} {role : String} (h : ∀ w ∈ rows, Good w) :
    Good (rowOf rows task place role).1 := by
  induction rows with
  | nil => exact good_of_blank rfl rfl
  | cons x rows ih =>
    rw [rowOf_cons]
    split
    · exact h x List.mem_cons_self
    · exact ih fun w hw => h w (List.mem_cons_of_mem _ hw)

/-- An entry's row holds no Commit and no Record (`Review.lean:286-308`). -/
theorem good_enteredRow (s : State) (t : Task) (step : LineStep) : Good (enteredRow s t step).1 := by
  unfold enteredRow
  simp only [Id.run, pure, bind]
  refine good_of_blank ?_ ?_ <;> (repeat' split) <;> rfl

/-- A rejoin's row holds no Commit and no Record (`Review.lean:325-330`). -/
theorem good_rejoinedRow (w : Row) : Good (rejoinedRow w) := good_of_blank rfl rfl

theorem good_withoutDeferred {w : Row} (h : Good w) : Good (withoutDeferred w) := by
  unfold withoutDeferred
  simp only [Id.run, pure, bind]
  split <;> exact h

theorem good_reviewedHead {s : State} {w : Row} {entry : Run} {r : Report} (h : Good w) :
    Good (reviewedHead s w entry r) := by
  unfold reviewedHead
  repeat' split
  all_goals exact h

/-- The row a report writes is completed at the report's time, but at least 1, whatever else it writes on it: its
completion, under each branch the report's row takes. -/
theorem good_report_row {w : Row} {t : Core.Time} (h : w.completed = max t 1) : Good w :=
  good_of_completed (by rw [h]; exact max_one_ne_zero t)

theorem reviewedHead_completed (s : State) (w : Row) (entry : Run) (r : Report) :
    (reviewedHead s w entry r).completed = w.completed := by
  unfold reviewedHead
  repeat' split
  all_goals rfl

/-- `keepHeldApproval` puts back a decision alone. -/
theorem good_keepHeldApproval {held : Row} {rows : List Row} (h : ∀ w ∈ rows, Good w) :
    ∀ w ∈ keepHeldApproval held rows, Good w := by
  unfold keepHeldApproval
  split
  · intro w hw
    obtain ⟨v, hv, rfl⟩ := List.mem_map.mp hw
    split
    · exact h v hv
    · exact h v hv
  · exact h

/-! ## Every function of the step keeps the frame -/

theorem Rc.tellEnded {st : Stepping} {n : Notice} (h : Rc st) : Rc (tellEnded st n) := by
  unfold Workflow.tellEnded
  split
  · exact rc_emit h
  · exact h

theorem Rc.owe {st : Stepping} {k : EffectKind} {o : Owe} (h : Rc st) : Rc (owe st k o) := by
  ok_unfold [Workflow.owe]
  repeat' rc_step

theorem Rc.mootOwed {st : Stepping} {m : Owed → Bool} {by_ : Core.Withdrawal} (h : Rc st) :
    Rc (mootOwed st m by_) := by
  ok_unfold [Workflow.mootOwed]
  repeat' rc_step

theorem Rc.leftFrom {st : Stepping} {t : Task} {d : Int64} (h : Rc st) : Rc (leftFrom st t d) := by
  unfold Workflow.leftFrom
  split
  · exact Rc.mootOwed h
  · exact h

theorem Rc.closeOwed {st : Stepping} {m : Owed → Bool} {outcome : String} (h : Rc st) :
    Rc (closeOwed st m outcome) := by
  ok_unfold [Workflow.closeOwed]
  repeat' rc_step

theorem Rc.forgetRunningAgent {st : Stepping} {task : String} (h : Rc st) : Rc (forgetRunningAgent st task) := by
  rw [forgetRunningAgent_spec]
  exact h

theorem Rc.rememberRunningAgent {st : Stepping} {t : Task} {step : LineStep} {claim : String} (h : Rc st) :
    Rc (rememberRunningAgent st t step claim) := by
  rw [rememberRunningAgent_spec]
  exact h

theorem Rc.rememberHeldRetroAgent {st : Stepping} {task : String} (h : Rc st) :
    Rc (rememberHeldRetroAgent st task) := by
  obtain ⟨ra, hr⟩ := rememberHeldRetroAgent_eq st task
  rw [hr]
  exact h

theorem Rc.setAgentWaitFailure {st : Stepping} {episode : Core.EffectID} {failed : FailedInput} (h : Rc st) :
    Rc (setAgentWaitFailure st episode failed) := by
  obtain ⟨ws, hr⟩ := setAgentWaitFailure_eq st episode failed
  rw [hr]
  exact h

theorem Rc.removeAgentWait {st : Stepping} {i : Nat} (h : Rc st) : Rc (removeAgentWait st i) := h

theorem Rc.mootAgentWait {st : Stepping} {i : Nat} {by_ : Core.Withdrawal} (h : Rc st) :
    Rc (mootAgentWait st i by_) := by
  unfold Workflow.mootAgentWait Workflow.removeAgentWait emit
  exact h

theorem Rc.mootAgentTask {st : Stepping} {task : String} {by_ : Core.Withdrawal} (h : Rc st) :
    Rc (mootAgentTask st task by_) := by
  ok_unfold [Workflow.mootAgentTask]
  repeat' rc_step

theorem Rc.waitAgent {st : Stepping} {t : Task} {step : LineStep} {start : Owe} {since : Core.Time} (h : Rc st) :
    Rc (waitAgent st t step start since) := by
  ok_unfold [Workflow.waitAgent]
  repeat' rc_step

theorem Rc.spend {st : Stepping} {r : Report} (h : Rc st) : Rc (spend st r) := h

theorem Rc.tellPullRequestAtAnotherHead {st : Stepping} {t : Task} {c : String} {pr : PullRequest} (h : Rc st) :
    Rc (tellPullRequestAtAnotherHead st t c pr) := by
  ok_unfold [Workflow.tellPullRequestAtAnotherHead]
  repeat' rc_step

theorem Rc.tellInputHead {st : Stepping} {input source verdict head : String} (h : Rc st) :
    Rc (tellInputHead st input source verdict head) := by
  ok_unfold [Workflow.tellInputHead]
  repeat' rc_step

theorem Rc.queueAttestationRead {st : Stepping} {s' : State} {t : Task} (h : Rc st) :
    Rc (queueAttestationRead st s' t) := by
  ok_unfold [Workflow.queueAttestationRead]
  repeat' rc_step

theorem Rc.keepAttestations {st : Stepping} {ti : Nat} {r : Report} {kept : List Attestation} (h : Rc st) :
    Rc (keepAttestations st ti r kept) := by
  ok_unfold [Workflow.keepAttestations]
  repeat' rc_step

theorem Rc.tellLateReview {st : Stepping} {ti : Nat} {entry : Int64} {c : Handoff} {row : Row} (h : Rc st) :
    Rc (tellLateReview st ti entry c row) := by
  ok_unfold [Workflow.tellLateReview]
  repeat' rc_step

theorem Rc.waitAttestation {st : Stepping} {ti : Nat} (h : Rc st) : Rc (waitAttestation st ti) := by
  ok_unfold [Workflow.waitAttestation]
  repeat' rc_step

theorem Rc.mergerCompleted {st : Stepping} {r : Report} {entry : Run} (h : Rc st) :
    Rc (mergerCompleted st r entry) := by
  ok_unfold [Workflow.mergerCompleted]
  repeat' rc_step

theorem Rc.holdRetro {st : Stepping} {ti : Nat} {t : Task} {hold : RetroHold} {n : Notice} (h : Rc st) :
    Rc (holdRetro st ti t hold n) := by
  ok_unfold [Workflow.holdRetro]
  repeat' rc_step

theorem Rc.awaitChildren {st : Stepping} {ti : Nat} {t : Task} {mb : Bool} {c : Handoff} {n : Notice}
    (h : Rc st) : Rc (awaitChildren st ti t mb c n) := by
  ok_unfold [Workflow.awaitChildren]
  repeat' rc_step

theorem Rc.holdsStart {st : Stepping} {t : Task} {mb : Bool} {c : Handoff} {n : Notice} (h : Rc st) :
    Rc (holdsStart st t mb c n).2 := by
  show RcP _
  ok_unfold [Workflow.holdsStart]
  repeat' rc_step

/-- A round stuck on the merge state writes its decision on the reviewer's row `row`. -/
theorem Rc.tellStuckMergeState {st : Stepping} {t : Task} {row : Row} {r : Round} (h : Rc st) (hr : Good row) :
    Rc (tellStuckMergeState st t row r) := by
  ok_unfold [Workflow.tellStuckMergeState]
  repeat' rc_step
  all_goals exact hr

theorem Rc.tellReviewerOnce {st : Stepping} {t : Task} {row : Row} {other : Nat} {kind : String}
    {words : String → String → String} (h : Rc st) : Rc (tellReviewerOnce st t row other kind words) := by
  ok_unfold [Workflow.tellReviewerOnce]
  repeat' rc_step

theorem Rc.openRound {st : Stepping} {ti : Nat} {w : StepRecord} (h : Rc st) : Rc (openRound st ti w) := by
  ok_unfold [Workflow.openRound]
  repeat' rc_step

/-- A stuck round writes back the reviewer's row `row` with its deferral dropped. -/
theorem Rc.stuckRound {st : Stepping} {t : Task} {row : Row} {before r : Round} (h : Rc st) (hr : Good row) :
    Rc (stuckRound st t row before r) := by
  ok_unfold [Workflow.stuckRound]
  repeat' rc_step
  all_goals exact good_withoutDeferred hr

theorem Rc.tellRejection {st : Stepping} {t : Task} {row : Row} {other : Nat} (h : Rc st) :
    Rc (tellRejection st t row other) := by
  unfold Workflow.tellRejection
  split
  · exact Rc.tellReviewerOnce h
  · exact h

theorem Rc.approveAttestation {st : Stepping} {t : Task} {row : Row} (h : Rc st) :
    Rc (approveAttestation st t row).2 := by
  show RcP _
  ok_unfold [Workflow.approveAttestation]
  repeat' rc_step

theorem Rc.rejectedAttestation {st : Stepping} {t : Task} {row : Row} (h : Rc st) :
    Rc (rejectedAttestation st t row).2 := by
  show RcP _
  ok_unfold [Workflow.rejectedAttestation]
  repeat' rc_step

theorem Rc.finishPass {st : Stepping} (h : Rc st) : Rc (finishPass st) := by
  ok_unfold [Workflow.finishPass]
  repeat' rc_step

theorem Rc.finishRounds {st : Stepping} : ∀ {n : Nat}, Rc st → Rc (finishRounds n st)
  | 0, h => h
  | n + 1, h => by
    unfold Workflow.finishRounds
    dsimp only
    split
    · exact Rc.finishPass h
    · exact Rc.finishRounds (Rc.finishPass h)

theorem Rc.finishAttested {st : Stepping} (h : Rc st) : Rc (finishAttested st) := Rc.finishRounds h

theorem Rc.mergeAttested {st : Stepping} {ti : Nat} (h : Rc st) : Rc (mergeAttested st ti).2 := by
  rw [SettleAttest.mergeAttested_reads]
  dsimp only
  split
  · exact Rc.finishAttested h
  · exact Rc.queueAttestationRead (Rc.finishAttested h)

theorem Rc.passAttested {st : Stepping} {ti : Nat} (h : Rc st) : Rc (passAttested st ti).2 := by
  show RcP _
  ok_unfold [Workflow.passAttested]
  repeat' rc_step

/-- The clear of the round a rejoin enters writes each row of its key as `rejoinedRow`, which holds no completion. -/
theorem Rc.clearRejoinedRound {st : Stepping} {t : Task} {place : Int64} {step : LineStep} (h : Rc st) :
    Rc (clearRejoinedRound st t place step) := by
  rw [Workflow.clearRejoinedRound_eq]
  intro w hw
  obtain ⟨v, hv, rfl⟩ := List.mem_map.mp hw
  split
  · exact good_rejoinedRow v
  · exact h v hv

theorem Rc.rejoinAttester {st : Stepping} {ti : Nat} (h : Rc st) : Rc (rejoinAttester st ti) := by
  ok_unfold [Workflow.rejoinAttester]
  repeat' rc_step

theorem Rc.returnToJoin {st : Stepping} {ti : Nat} {place : Int64} (h : Rc st) : Rc (returnToJoin st ti place) := by
  ok_unfold [Workflow.returnToJoin]
  repeat' rc_step

theorem Rc.takeMerge {st : Stepping} {t : Task} {line : LineStep} {claim : String} {n : Notice}
    (h : Rc st) : Rc (takeMerge st t line claim n) := by
  ok_unfold [Workflow.takeMerge]
  repeat' rc_step

/-- An entry writes its row (`enteredRow`), which holds no completion, or, at the release of a held start of a
reviewer, a decision cleared on a row the state keeps. -/
theorem Rc.enterReady {st : Stepping} {t : Task} {step : LineStep} {claim reason : String} {mb fromAgent : Bool}
    {c : Handoff} {n : Notice} {failed : FailedInput} (h : Rc st) :
    Rc (enterReady st t step claim mb c reason n fromAgent failed) := by
  ok_unfold [Workflow.enterReady]
  repeat' rc_step
  all_goals first
    | exact good_enteredRow _ _ _
    | exact good_rowOf h

theorem Rc.enter {st : Stepping} {t : Task} {mb : Bool} {c : Handoff} {reason : String} {n : Notice}
    (h : Rc st) : Rc (enter st t mb c reason n) := by
  ok_unfold [Workflow.enter]
  repeat' rc_step
  all_goals exact good_enteredRow _ _ _

section

attribute [local irreducible] Workflow.enter

/-- Re-entering a review keeps the rows' contract, including when the person's held approval is restored. -/
theorem Rc.reenterReview {st : Stepping} {ti : Nat} (h : Rc st) : Rc (reenterReview st ti) := by
  unfold Workflow.reenterReview
  dsimp only
  split
  · have he : Rc (Workflow.enter
        { st with s.tasks := putTask st.s.tasks ti { st.s.tasks.getD ti default with wait := "" } }
        ({ st.s.tasks.getD ti default with wait := "" } : Task) false default "" default) := Rc.enter h
    exact good_keepHeldApproval he
  · exact h

end

theorem Rc.moveOn {st : Stepping} {ti : Nat} {c : Handoff} {n : Notice} {w : StepRecord} (h : Rc st) :
    Rc (moveOn st ti c n w) := by
  ok_unfold [Workflow.moveOn]
  repeat' rc_step

theorem Rc.returnInput {st : Stepping} {id : String} {place : Int64} {why : FailedInput} {c : Handoff}
    (h : Rc st) : Rc (returnInput st id place why c) := by
  ok_unfold [Workflow.returnInput]
  repeat' rc_step

theorem Rc.returnInputs {st : Stepping} {ids : List String} {base : FailedInput} {c : Handoff}
    (h : Rc st) : Rc (returnInputs st ids base c) := by
  ok_unfold [Workflow.returnInputs]
  repeat' rc_step

theorem Rc.returnAttested {st : Stepping} {ti : Nat} {c : Handoff} (h : Rc st) :
    Rc (returnAttested st ti c).2 := by
  show RcP _
  ok_unfold [Workflow.returnAttested]
  repeat' rc_step

theorem Rc.returnWork {st : Stepping} {ti : Nat} {rt : Int64} {c : Handoff} {reason : String}
    {n : Notice} {w : StepRecord} (h : Rc st) : Rc (returnWork st ti rt c reason n w) := by
  ok_unfold [Workflow.returnWork]
  repeat' rc_step

theorem Rc.endHold {st : Stepping} {ti : Nat} {reason : String} {worked : StepRecord} (h : Rc st) :
    Rc (endHold st ti reason worked) := by
  ok_unfold [Workflow.endHold]
  repeat' rc_step

theorem Rc.applyOnMain {st : Stepping} {at' : Core.Time} {ti : Nat} {c : Handoff} {n : Notice} {w : StepRecord}
    {head : String} (h : Rc st) : Rc (applyOnMain st at' ti c n w head) := by
  ok_unfold [Workflow.applyOnMain]
  repeat' rc_step

/-- A review round's answer writes, on a stuck round, the reviewer's row `row` back. -/
theorem Rc.settleRound {st : Stepping} {ti : Nat} {row : Row} {before : Round} {at' : Core.Time} {c : Handoff}
    {n : Notice} {w : StepRecord} (h : Rc st) (hr : Good row) : Rc (settleRound st ti row before at' c n w) := by
  ok_unfold [Workflow.settleRound]
  repeat' rc_step
  all_goals exact hr

theorem Rc.settlePass {st : Stepping} (h : Rc st) : Rc (settlePass st) := by
  ok_unfold [Workflow.settlePass]
  repeat' rc_step

theorem Rc.settleAttestations {st : Stepping} (h : Rc st) : Rc (settleAttestations st) :=
  SettleRepeat.settle_inv Rc (fun _ hx => Rc.settlePass hx) st h

theorem Rc.endOverRuns {st : Stepping} {p : Option StartPlace} (h : Rc st) : Rc (endOverRuns st p) := by
  have hB := SettleRules.runsEnded_endOverRuns st p
  unfold SettleRules.RunsEnded at hB
  rw [hB]
  exact h

theorem Rc.releaseHeldRetro {st : Stepping} (h : Rc st) : Rc (releaseHeldRetro st) := by
  ok_unfold [Workflow.releaseHeldRetro, Std.Legacy.Range.forIn_eq_forIn_range']
  repeat' rc_step

theorem Rc.joinCarried {st : Stepping} (h : Rc st) : Rc (joinCarried st) := by
  ok_unfold [Workflow.joinCarried, Std.Legacy.Range.forIn_eq_forIn_range']
  repeat' rc_step

theorem Rc.returnLacking {st : Stepping} (h : Rc st) : Rc (returnLacking st) := by
  rw [returnLacking_eq]
  split
  · exact h
  · refine rc_run (rc_forIn h fun t _ y hy => rcStep_yield ?_)
    unfold lackingStep
    split
    · split
      · rw [← returnInput_moved]
        exact Rc.returnInput hy
      · exact Rc.returnToJoin hy
    · split
      · exact Rc.rejoinAttester hy
      · exact hy

/-! ## Every event keeps the contract -/

theorem Rc.refuse {st : Stepping} {status : Int64} {code words : String} (h : Rc st) :
    RcR (refuse st status code words) := by
  unfold Workflow.refuse emit
  exact h

theorem Rc.refuseSpent {st : Stepping} {r : Report} {code words : String} (h : Rc st) :
    RcR (refuseSpent st r code words) := Rc.refuse (Rc.spend h)

theorem Rc.servesNoRun {st : Stepping} {t : Task} {r : Report} (h : Rc st) : RcR (servesNoRun st t r) := by
  unfold Workflow.servesNoRun
  simp only [Id.run_pure, Id.run_bind]
  split
  · exact h
  · split <;> exact Rc.refuse h

theorem Rc.settleStep {st : Stepping} (h : Rc st) : RcR (report.settleStep st) := Rc.settleAttestations h

set_option maxHeartbeats 1000000 in
/-- A report keeps the contract: the row it writes is completed at its time, but at least 1 (`Step.lean:822`), and
the head its reviewer read is written on that row. -/
theorem rcR_report (s : State) (at_ : Core.Time) (r : Report) (h : CompletionsCompleted s) : RcR (report s at_ r) := by
  ok_unfold [Workflow.report]
  repeat' rc_step
  all_goals first
    | assumption
    | (refine good_report_row (t := at_) ?_
       simp only [reviewedHead_completed, apply_ite Row.completed, ite_self])

theorem rcR_pullRequestEvent (s : State) (at_ : Core.Time) (p : PullRequestEvent) (h : CompletionsCompleted s) :
    RcR (pullRequestEvent s at_ p) := by
  ok_unfold [Workflow.pullRequestEvent]
  repeat' rc_step
  all_goals assumption

theorem rcR_agentAvailable (s : State) (at_ : Core.Time) (g : Int64) (point : Option WorkPoint)
    (h : CompletionsCompleted s) : RcR (agentAvailable s at_ g point) := by
  ok_unfold [Workflow.agentAvailable]
  repeat' rc_step
  all_goals assumption

theorem rcR_awaitAgent (s : State) (at_ : Core.Time) (start : Owe) (h : CompletionsCompleted s) :
    RcR (awaitAgent s at_ start) := by
  rcases AwaitAgentRepeat.awaitAgent_cases s at_ start with hc | ⟨ti, stp, -, -, -, hc⟩ |
      ⟨ti, stp, since, -, -, hc⟩ <;> rw [hc]
  · exact h
  · exact Rc.enterReady (st := { s, effects := [], «at» := at_ }) h
  · exact Rc.waitAgent (Rc.forgetRunningAgent (Rc.mootOwed (st := { s, effects := [], «at» := at_ }) h))

theorem rcR_settle (s : State) (at_ : Core.Time) (h : CompletionsCompleted s) : RcR (settle s at_) :=
  Rc.returnLacking (Rc.joinCarried (Rc.releaseHeldRetro (Rc.endOverRuns (Rc.settleAttestations (rc_init s at_ h)))))

theorem rcR_settleStart (s : State) (at_ : Core.Time) (p : StartPlace) (h : CompletionsCompleted s) :
    RcR (settleStart s at_ p) :=
  Rc.endOverRuns (rc_init s at_ h)

/-- **Every core event keeps `CompletionsCompleted`**, whatever the state and the event. -/
theorem step_completionsCompleted (s : State) (e : Event) (h : CompletionsCompleted s) :
    CompletionsCompleted (step s e).1 := by
  unfold step
  by_cases h1 : (e.kind == EventReport) = true
  · rw [ite_eq_left_of_eq_true _ _ (eq_true h1)]; exact rcR_report s e.«at» e.report h
  rw [ite_eq_right_of_eq_false _ _ (eq_false h1)]
  by_cases h2 : (e.kind == EventDelivered) = true
  · rw [ite_eq_left_of_eq_true _ _ (eq_true h2)]; exact Rc.closeOwed (rc_init s 0 h)
  rw [ite_eq_right_of_eq_false _ _ (eq_false h2)]
  by_cases h3 : (e.kind == EventPullRequest) = true
  · rw [ite_eq_left_of_eq_true _ _ (eq_true h3)]; exact rcR_pullRequestEvent s e.«at» e.pullRequest h
  rw [ite_eq_right_of_eq_false _ _ (eq_false h3)]
  by_cases h4 : (e.kind == EventAgentAvailable) = true
  · rw [ite_eq_left_of_eq_true _ _ (eq_true h4)]; exact rcR_agentAvailable s e.«at» e.agentGeneration none h
  rw [ite_eq_right_of_eq_false _ _ (eq_false h4)]
  by_cases h5 : (e.kind == EventAwaitAgent) = true
  · rw [ite_eq_left_of_eq_true _ _ (eq_true h5)]; exact rcR_awaitAgent s e.«at» e.agentStart h
  rw [ite_eq_right_of_eq_false _ _ (eq_false h5)]
  by_cases h6 : (e.kind == EventSettle) = true
  · rw [ite_eq_left_of_eq_true _ _ (eq_true h6)]; exact rcR_settle s e.«at» h
  rw [ite_eq_right_of_eq_false _ _ (eq_false h6)]
  by_cases h7 : (e.kind == EventSettleStart) = true
  · rw [ite_eq_left_of_eq_true _ _ (eq_true h7)]; exact rcR_settleStart s e.«at» e.starting h
  rw [ite_eq_right_of_eq_false _ _ (eq_false h7)]
  by_cases h8 : (e.kind == EventWorkPoint && e.point.kind == "start") = true
  · rw [ite_eq_left_of_eq_true _ _ (eq_true h8)]; exact rcR_agentAvailable s e.«at» s.generation (some e.point) h
  rw [ite_eq_right_of_eq_false _ _ (eq_false h8)]
  exact h

end Completions

namespace Progress

open Completions

/-! ## Lines: every core event and every write -/

/-- A member of a list is at one of its indices. -/
theorem mem_index {α : Type} [Inhabited α] {l : List α} {x : α} (h : x ∈ l) : ∃ k, k < l.length ∧ l.getD k default = x := by
  obtain ⟨k, hk, he⟩ := List.getElem_of_mem h
  exact ⟨k, hk, by simp [List.getD_eq_getElem?_getD, hk, he]⟩

theorem getD_mem {α : Type} [Inhabited α] {l : List α} {k : Nat} (h : k < l.length) : l.getD k default ∈ l := by
  simp only [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem h, Option.getD_some]
  exact List.getElem_mem h

/-- One line keeps the contract: each implementing step of it is the Implementer's. -/
def LineOK (l : List LineStep) : Prop := ∀ step ∈ l, step.phase = Implementing → step.role = Implementer

theorem lineOK_getD {s : State} (h : ImplementerSteps s) (i : Nat) : LineOK (s.tasks.getD i default).line := by
  by_cases hi : i < s.tasks.length
  · exact h _ (getD_mem hi)
  · have he : s.tasks.getD i default = default := by
      simp [List.getD_eq_getElem?_getD, List.getElem?_eq_none (by omega : s.tasks.length ≤ i)]
    rw [he]
    intro step hs
    exact absurd hs List.not_mem_nil

/-- A task written at an index with a line that keeps the contract keeps it. -/
theorem implementerSteps_set {s : State} {i : Nat} {t : Task} (h : ImplementerSteps s) (hl : LineOK t.line) :
    ImplementerSteps { s with tasks := s.tasks.set i t } := by
  intro u hu
  rcases List.mem_or_eq_of_mem_set hu with hu | rfl
  · exact h u hu
  · exact hl

/-- Tasks whose lines are, index by index, lines of the old tasks' or shorter by a step keep the contract. -/
theorem implementerSteps_of_index {s : State} {tasks : List Task} (h : ImplementerSteps s)
    (hlen : tasks.length = s.tasks.length)
    (hk : ∀ k, k < tasks.length → ∀ step ∈ (tasks.getD k default).line, step ∈ (s.tasks.getD k default).line) :
    ∀ u ∈ tasks, LineOK u.line := by
  intro u hu
  obtain ⟨k, hk', rfl⟩ := mem_index hu
  intro step hs
  exact h _ (getD_mem (hlen ▸ hk')) step (hk k hk' step hs)

/-- A list whose ids and lines are another's keeps the contract. -/
theorem implementerSteps_of_idsLines {s s' : State} (h : DoneKept.idsLines s' = DoneKept.idsLines s)
    (hi : ImplementerSteps s) : ImplementerSteps s' := by
  intro t ht step hs hp
  have hm : (t.id, t.line) ∈ DoneKept.idsLines s := by rw [← h]; exact List.mem_map_of_mem ht
  obtain ⟨u, hu, he⟩ := List.mem_map.mp hm
  simp only [Prod.mk.injEq] at he
  exact hi u hu step (he.2 ▸ hs) hp

/-- **Every core event keeps the ids distinct.** -/
theorem step_distinctTasks (s : State) (e : Event) (hN : C5Frames.DistinctTasks s) :
    C5Frames.DistinctTasks (step s e).1 :=
  DoneKept.step_nodup e hN

/-- **Every core event keeps `ImplementerSteps`**, where the ids are distinct: no event changes a task's line. -/
theorem step_implementerSteps (s : State) (e : Event) (hN : C5Frames.DistinctTasks s) (h : ImplementerSteps s) :
    ImplementerSteps (step s e).1 :=
  implementerSteps_of_idsLines (DoneKept.step_keeps_tasks s e hN) h

/-- A line that walks the retro beside the merge holds no step its line did not. -/
theorem mem_of_retroBeside {l l' : List LineStep} (h : RetroBesideLine l l') {step : LineStep} (hs : step ∈ l') :
    step ∈ l := by
  obtain ⟨pre, r, m, rfl, -, -, rfl⟩ := h
  simp only [List.mem_append, List.mem_cons, List.not_mem_nil, or_false] at hs ⊢
  rcases hs with hs | hs
  · exact Or.inl hs
  · exact Or.inr (Or.inr hs)

/-- **Every engine write `EngineWrite` models keeps `ImplementerSteps`**: none writes a line but the two that load a
plan (`FirstPlan`, `ReadmittedFresh`), whose lines keep it, and the run's first start, which takes the retro beside the
merge off a line. A write of the review handler (`reviewWrite`) and a write no constructor models (`unlisted`) admit
any state: each is its own named case. -/
theorem write_implementerSteps {s s' : State} {Q R : List (String × Int64)} (hw : EngineWrite s s' Q R)
    (h : ImplementerSteps s) : ImplementerSteps s' := by
  cases hw with
  | readAnswer i inputs digest => exact implementerSteps_set h (lineOK_getD h i)
  | joinAnswer i head inputs => exact implementerSteps_set h (lineOK_getD h i)
  | startRun => exact h
  | runEnd => exact h
  | gitHub pr linked rows tasks hg =>
    obtain ⟨-, -, -, hlen, hk⟩ := hg
    exact implementerSteps_of_index h hlen fun k hk' step hs => by
      have he := (hk k hk').1
      rw [he] at hs
      exact hs
  | snapshot => exact h
  | readmit _ hr =>
    obtain ⟨-, -, hlen, hk, -, -⟩ := hr
    exact implementerSteps_of_index h hlen fun k hk' step hs => by
      have he := (hk k (hlen ▸ hk')).1
      rw [he] at hs
      exact hs
  | readmitFresh _ hr => exact hr.2.2.2.2.2.2.2.2.2.2.2.2.2.2.2.2.2.2.2.2.1
  | firstPlan _ hr => exact hr.2.2.2.1
  | runStarted _ hr =>
    obtain ⟨-, hlen, hk, he⟩ := hr
    rw [he]
    exact implementerSteps_of_index h hlen fun k hk' step hs => by
      rcases (hk k (hlen ▸ hk')).2 with hl | hl
      · rw [← hl]; exact hs
      · exact mem_of_retroBeside hl hs
  | ancestry tasks ha =>
    obtain ⟨hlen, hk⟩ := ha
    exact implementerSteps_of_index h hlen fun k hk' step hs => by
      have he := (hk k hk').1
      rw [he] at hs
      exact hs
  | engineMove i t _ _ hl _ => exact implementerSteps_set h (by rw [hl]; exact lineOK_getD h i)
  | wanted => exact h
  | readyJoin i => exact implementerSteps_set h (lineOK_getD h i)
  | moved => exact h
  | clearHandoff => exact h
  | stopTask i => exact implementerSteps_set h (lineOK_getD h i)
  | childrenHold i cw since mf => exact implementerSteps_set h (lineOK_getD h i)
  | reviewWrite s' =>
    -- PENDING t-g1-rha: the review handler as an engine write (`reviewHandler`, `roundSettle` in place of
    -- `EngineWrite.reviewWrite`), whose writes change no task's line.
    sorry
  | unlisted s' =>
    -- GAP: EngineWrite.unlisted: engine writes no constructor models (engine-writes-1f57.md G1-G31, W1-W5). Closed by:
    -- the complete EngineWrite (INFRA-6532 plan task t-progress), its own pull request after the cutover. A
    -- proof-coverage gap (assumption ledger R-1 and PG-W0), not a defect main shares.
    sorry

/-! ## Rows: every write -/

/-- Rows that are, index by index, the old rows' but for their decision, or a row of no completion, keep the
contract. -/
theorem completions_of_index {s : State} {rows : List Row} (h : CompletionsCompleted s)
    (hlen : rows.length = s.rows.length)
    (hk : ∀ k, k < rows.length →
      ((rows.getD k default).commit = (s.rows.getD k default).commit ∧
        (rows.getD k default).record = (s.rows.getD k default).record ∧
        (rows.getD k default).completed = (s.rows.getD k default).completed) ∨
      ((rows.getD k default).commit = "" ∧ (rows.getD k default).record = "")) :
    ∀ w ∈ rows, Completions.Good w := by
  intro w hw
  obtain ⟨k, hk', rfl⟩ := mem_index hw
  rcases hk k hk' with ⟨hc, hr, hd⟩ | ⟨hc, hr⟩
  · intro hw'
    rw [hd]
    refine h _ (getD_mem (hlen ▸ hk')) ?_
    rw [← hc, ← hr]
    exact hw'
  · exact good_of_blank hc hr

/-- **Every engine write `EngineWrite` models keeps `CompletionsCompleted`**: none writes a row but GitHub's, which
writes decisions alone, the clear of a handoff, which empties a row's completion, and the two that load a plan
(`FirstPlan`, `ReadmittedFresh`), whose rows keep it. A write of the review handler (`reviewWrite`) and a write no
constructor models (`unlisted`) admit any state: each is its own named case. -/
theorem write_completionsCompleted {s s' : State} {Q R : List (String × Int64)} (hw : EngineWrite s s' Q R)
    (h : CompletionsCompleted s) : CompletionsCompleted s' := by
  cases hw with
  | readAnswer => exact h
  | joinAnswer => exact h
  | startRun => exact h
  | runEnd => exact h
  | gitHub pr linked rows tasks hg =>
    obtain ⟨-, hlen, hk, -⟩ := hg
    exact completions_of_index h hlen fun k hk' => Or.inl (by rw [hk k hk']; exact ⟨rfl, rfl, rfl⟩)
  | snapshot => exact h
  | readmit _ hr =>
    obtain ⟨-, -, -, -, -, he⟩ := hr
    rw [he]
    exact h
  | readmitFresh _ hr => exact hr.2.2.2.2.2.2.2.2.2.2.2.2.2.2.2.2.2.2.2.2.2
  | firstPlan _ hr => exact hr.2.2.2.2
  | runStarted _ hr =>
    obtain ⟨-, -, -, he⟩ := hr
    rw [he]
    exact h
  | ancestry => exact h
  | engineMove => exact h
  | wanted => exact h
  | readyJoin => exact h
  | moved => exact h
  | clearHandoff id rows linked hc =>
    obtain ⟨hlen, hk, -⟩ := hc
    exact completions_of_index h hlen fun k hk' => by
      rcases hk k hk' with he | ⟨-, he⟩
      · exact Or.inl (by rw [he]; exact ⟨rfl, rfl, rfl⟩)
      · exact Or.inr (by rw [he]; exact ⟨rfl, rfl⟩)
  | stopTask => exact h
  | childrenHold => exact h
  | reviewWrite s' =>
    -- PENDING t-g1-rha: the review handler as an engine write (`reviewHandler`, `roundSettle` in place of
    -- `EngineWrite.reviewWrite`); its completion time is written as at least 1 there.
    sorry
  | unlisted s' =>
    -- GAP: EngineWrite.unlisted: engine writes no constructor models (engine-writes-1f57.md G1-G31, W1-W5). Closed by:
    -- the complete EngineWrite (INFRA-6532 plan task t-progress), its own pull request after the cutover. A
    -- proof-coverage gap (assumption ledger R-1 and PG-W0), not a defect main shares.
    sorry

/-! ## Every act list, every close, every fact and every run -/

/-- The three loader contracts `Kept` carries besides the evidence's. -/
def Loaded (s : State) : Prop := C5Frames.DistinctTasks s ∧ ImplementerSteps s ∧ CompletionsCompleted s

instance (s : State) : Decidable (Loaded s) := by unfold Loaded C5Frames.DistinctTasks; infer_instance

theorem step_loaded (s : State) (e : Event) (h : Loaded s) : Loaded (step s e).1 :=
  ⟨step_distinctTasks s e h.1, step_implementerSteps s e h.1 h.2.1, step_completionsCompleted s e h.2.2⟩

/-- A write keeps the three: its state meets the loader's contract (`Contract`, which holds the distinct ids), and the
write keeps the other two. -/
theorem write_loaded {s s' : State} {Q R : List (String × Int64)} (hw : EngineWrite s s' Q R) (hc : Contract s')
    (h : Loaded s) : Loaded s' :=
  ⟨hc.1.1, write_implementerSteps hw h.2.1, write_completionsCompleted hw h.2.2⟩

/-- Every act list the contract on acts admits keeps the three, whatever its guard, and ends where `final` holds. -/
theorem acts_loaded {guard : State → Act → Prop} {final : State → Prop} :
    ∀ (acts : List Act) (s : State) (P : List (String × Int64)), Loaded s →
      ActsOK step guard final s P acts → Loaded (runActs step s acts) ∧ final (runActs step s acts)
  | [], _, _, h, hF => ⟨h, hF.2⟩
  | .event e :: acts, s, P, h, hF => by
    obtain ⟨-, -, -, hF⟩ := hF
    exact acts_loaded acts (step s e).1 (pendAfter P e) (step_loaded s e h) hF
  | .write s' :: acts, s, P, h, hF => by
    obtain ⟨-, Q, R, hw, hc, -, -, hF⟩ := hF
    exact acts_loaded acts s' _ (write_loaded hw hc h) hF

/-- The close of a fact keeps the three. -/
theorem close_loaded (s : State) («at» : Core.Time) (mid post : List Act) (h : Loaded s)
    (hC : CloseOK step «at» mid post s) : Loaded (closeFact step s «at» mid post) := by
  obtain ⟨-, hM⟩ := hC
  obtain ⟨h2, -, hpost⟩ := acts_loaded mid _ [] (step_loaded s (NewSettle «at») h) hM
  exact (acts_loaded post _ [] (step_loaded _ _ h2) hpost).1

/-- **Every fact keeps the three.** -/
theorem factOf_loaded {s : State} {acts : List Act} {«at» : Core.Time} {mid post : List Act}
    (h : Loaded s) (hF : FactActs step «at» mid post s [] acts) : Loaded (factOf step s acts «at» mid post) := by
  obtain ⟨h1, hc⟩ := acts_loaded acts s [] h hF
  exact close_loaded _ «at» mid post h1 hc

/-- **Every run of facts keeps the three.** -/
theorem runFacts_loaded :
    ∀ (facts : List (List Act × Core.Time × List Act × List Act)) (s : State), Loaded s →
      FactsOK step s facts → Loaded (runFacts step s facts)
  | [], _, h, _ => h
  | (acts, «at», mid, post) :: facts, s, h, hok => by
    have hok' : FactActs step «at» mid post s [] acts ∧ FactsOK step (factOf step s acts «at» mid post) facts := hok
    rw [runFacts]
    exact runFacts_loaded facts _ (factOf_loaded h hok'.1) hok'.2

end Progress
end Workflow

/-- info: 'Workflow.Completions.step_completionsCompleted' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.Completions.step_completionsCompleted
/-- info: 'Workflow.Progress.step_distinctTasks' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.Progress.step_distinctTasks
/-- info: 'Workflow.Progress.step_implementerSteps' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.Progress.step_implementerSteps
/--
info: 'Workflow.Progress.write_implementerSteps' depends on axioms: [propext, sorryAx, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms Workflow.Progress.write_implementerSteps
/--
info: 'Workflow.Progress.write_completionsCompleted' depends on axioms: [propext, sorryAx, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms Workflow.Progress.write_completionsCompleted
/-- info: 'Workflow.Progress.acts_loaded' depends on axioms: [propext, sorryAx, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.Progress.acts_loaded
/-- info: 'Workflow.Progress.close_loaded' depends on axioms: [propext, sorryAx, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.Progress.close_loaded
/-- info: 'Workflow.Progress.factOf_loaded' depends on axioms: [propext, sorryAx, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.Progress.factOf_loaded
/-- info: 'Workflow.Progress.runFacts_loaded' depends on axioms: [propext, sorryAx, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.Progress.runFacts_loaded
