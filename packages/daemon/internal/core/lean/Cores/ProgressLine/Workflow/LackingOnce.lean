import Cores.ProgressLine.Workflow.RejoinMono
import Cores.ProgressLine.Workflow.LackingRules
import Cores.ProgressLine.Workflow.DoneOnlyWalk
import Cores.ProgressLine.Workflow.SettleKeeps

namespace ProgressLine
open _root_.Workflow

/-!
# The settle's last pass leaves no return and no rejoin for the next (INFRA-6532, #10082)

LEGION's rule of 2026-12-18 01:41Z for the attestation settle (repeat the pass until a pass changes nothing) says: "If
returnLacking has the same single-pass shape, the same fix and the same rule apply." `returnLacking`, the settle's last
pass, decides every task from the state the pass begins with. This module proves that the single pass is enough: a
return or a rejoin it makes never creates another return or rejoin case, so one more pass with nothing between changes
nothing (`returnLacking_again`).

- `RunsAt`: every run of the input stands in the output at its task and place. Each function the pass calls keeps it
  (one lemma per function, chosen by the head of the term, as `SettleKeeps.Kept`): the one writes of `Runs` are a put
  of a run (`putRun`, which keeps every other task and place) and the children's mark (`beforeWait`).
- `LowerLe a b`: `b` is `a` with some tasks lowered (`Lowered`: the same id, needs, line and passed head, its steps not
  passed). A return and a rejoin each lower the task they move. A lowered task holds no join ready, is no done input,
  and reads the same to every reader of other tasks, so each reader of a task that holds on `b` holds on `a`
  (`readLacksInput_low`, `unreadable_low`).
- `returnLacking_no_new_case`: every task the output returns or rejoins is a task of the input, unchanged, that the
  input returns or rejoins. `returnLacking_again`: one more pass changes nothing.
-/

namespace Workflow.LackingOnce

open Workflow SettleAttest RejoinMono Rows LackingRules

set_option linter.unusedSimpArgs false

/-! ## Every run of the input stands in the output at its task and place -/

/-- Every run of `a` stands in `st` at its task and place. -/
def RunsAt (a st : Stepping) : Prop :=
  ∀ r ∈ a.s.runs, ∃ r' ∈ st.s.runs, r'.task = r.task ∧ r'.place = r.place

def RunsAtP (a : Stepping) (p : Bool × Stepping) : Prop := RunsAt a p.2

def RunsAtStep (a : Stepping) : ForInStep Stepping → Prop
  | .yield y => RunsAt a y
  | .done y => RunsAt a y

def RunsAtStepM (a : Stepping) {β : Type} : ForInStep (Stepping × β) → Prop
  | .yield z => RunsAt a z.1
  | .done z => RunsAt a z.1

def OptRunsAt (a : Stepping) (o : Option (Bool × Stepping)) : Prop := ∀ r, o = some r → RunsAtP a r

def OptRunsAtStep (a : Stepping) {β : Type} : ForInStep (Option (Bool × Stepping) × β) → Prop
  | .yield z => OptRunsAt a z.1
  | .done z => OptRunsAt a z.1

variable {a : Stepping}

theorem RunsAt.refl (a : Stepping) : RunsAt a a := by sorry

theorem runs_emit {st : Stepping} {f : Effect} (h : RunsAt a st) : RunsAt a (emit st f).2 := by sorry

theorem runs_ite {x y : Stepping} {c : Prop} [Decidable c] (hx : RunsAt a x) (hy : RunsAt a y) :
    RunsAt a (if c then x else y) := by sorry

theorem runs_update_same {x : Stepping} {issue tree : String} {generation : Int64} {owner : String} {lingers : Bool}
    {mergerOwed : Bool} {receipts : List MergerReceipt}
    {attests : Bool} {evidence : List Attestation} {told : List Told} {pullRequest : PullRequest}
    {implementer : String} {movedAt : Core.Time} {tasks : List Task} {rows : List Row}
    {applied : List Applied} {owed : List Owed} {lastEffect : Core.EffectID} {planRoles : List String}
    {outOfWorkflow : Bool} {ownArchitect : String} {childrenWait : ChildrenWait} {childrenWaitedAt : Core.Time}
    {openChildren : List OpenChild} {beneath : List String} {resting : List RestingRoot}
    {linked : List PullRequest} {closeHeld : Bool} {entries : List RoleEntry} {agentWaiters : List AgentWaiter}
    {runningAgentsKnown : Bool} {runningAgents : List AgentOccupant} {openRuns : List OpenRun} {treeWaits : Bool}
    {mergeCannotLand : Bool} {effects : List Effect} {at_ : Core.Time} (h : RunsAt a x) :
    RunsAt a ⟨⟨issue, tree, generation, owner, lingers, mergerOwed, receipts, attests, evidence, told,
      pullRequest, implementer, movedAt, tasks, x.s.runs, rows, applied, owed, lastEffect, planRoles, outOfWorkflow,
      ownArchitect, childrenWait, childrenWaitedAt, openChildren, beneath, resting, linked, closeHeld, entries,
      agentWaiters, runningAgentsKnown, runningAgents, openRuns, treeWaits, mergeCannotLand⟩,
      effects, at_⟩ := by sorry

theorem compare_then_eq {o p : Ordering} (h : o.then p = .eq) : o = .eq ∧ p = .eq := by sorry

/-- A put of a run keeps every other run, and replaces only a run of the same task, place, role and entry. -/
theorem runsAt_putRun {runs : List Run} {run r : Run} (hr : r ∈ runs) :
    ∃ r' ∈ putRun runs run, r'.task = r.task ∧ r'.place = r.place := by sorry

theorem runs_update_put {x : Stepping} {run : Run} {issue tree : String} {generation : Int64} {owner : String}
    {lingers : Bool} {mergerOwed : Bool} {receipts : List MergerReceipt}
    {attests : Bool} {evidence : List Attestation} {told : List Told} {pullRequest : PullRequest}
    {implementer : String} {movedAt : Core.Time} {tasks : List Task} {rows : List Row}
    {applied : List Applied} {owed : List Owed} {lastEffect : Core.EffectID} {planRoles : List String}
    {outOfWorkflow : Bool} {ownArchitect : String} {childrenWait : ChildrenWait} {childrenWaitedAt : Core.Time}
    {openChildren : List OpenChild} {beneath : List String} {resting : List RestingRoot}
    {linked : List PullRequest} {closeHeld : Bool} {entries : List RoleEntry} {agentWaiters : List AgentWaiter}
    {runningAgentsKnown : Bool} {runningAgents : List AgentOccupant} {openRuns : List OpenRun} {treeWaits : Bool}
    {mergeCannotLand : Bool} {effects : List Effect} {at_ : Core.Time} (h : RunsAt a x) :
    RunsAt a ⟨⟨issue, tree, generation, owner, lingers, mergerOwed, receipts, attests, evidence, told,
      pullRequest, implementer, movedAt, tasks, putRun x.s.runs run, rows, applied, owed, lastEffect, planRoles,
      outOfWorkflow, ownArchitect, childrenWait, childrenWaitedAt, openChildren, beneath, resting, linked, closeHeld,
      entries, agentWaiters, runningAgentsKnown, runningAgents, openRuns, treeWaits, mergeCannotLand⟩,
      effects, at_⟩ := by sorry

theorem runs_update_map {x : Stepping} {issue tree : String} {generation : Int64} {owner : String}
    {lingers : Bool} {mergerOwed : Bool} {receipts : List MergerReceipt}
    {attests : Bool} {evidence : List Attestation} {told : List Told} {pullRequest : PullRequest}
    {implementer : String} {movedAt : Core.Time} {tasks : List Task} {rows : List Row}
    {applied : List Applied} {owed : List Owed} {lastEffect : Core.EffectID} {planRoles : List String}
    {outOfWorkflow : Bool} {ownArchitect : String} {childrenWait : ChildrenWait} {childrenWaitedAt : Core.Time}
    {openChildren : List OpenChild} {beneath : List String} {resting : List RestingRoot}
    {linked : List PullRequest} {closeHeld : Bool} {entries : List RoleEntry} {agentWaiters : List AgentWaiter}
    {runningAgentsKnown : Bool} {runningAgents : List AgentOccupant} {openRuns : List OpenRun} {treeWaits : Bool}
    {mergeCannotLand : Bool} {effects : List Effect} {at_ : Core.Time} (h : RunsAt a x) :
    RunsAt a ⟨⟨issue, tree, generation, owner, lingers, mergerOwed, receipts, attests, evidence, told,
      pullRequest, implementer, movedAt, tasks, x.s.runs.map (fun run => { run with beforeWait := true }), rows, applied,
      owed, lastEffect, planRoles, outOfWorkflow, ownArchitect, childrenWait, childrenWaitedAt, openChildren, beneath,
      resting, linked, closeHeld, entries, agentWaiters, runningAgentsKnown, runningAgents, openRuns, treeWaits,
      mergeCannotLand⟩, effects, at_⟩ := by sorry

theorem runs_bind {m : Id Stepping} {k : Stepping → Id Stepping} (hm : RunsAt a m)
    (hk : ∀ y, RunsAt a y → RunsAt a (k y)) : RunsAt a (m >>= k) := by sorry

theorem runsP_bind {m : Id Stepping} {k : Stepping → Id (Bool × Stepping)} (hm : RunsAt a m)
    (hk : ∀ y, RunsAt a y → RunsAtP a (k y)) : RunsAtP a (m >>= k : Id (Bool × Stepping)) := by sorry

theorem runs_pure {x : Stepping} (h : RunsAt a x) : RunsAt a (pure x : Id Stepping) := by sorry

theorem runs_run {x : Id Stepping} (h : RunsAt a x) : RunsAt a (Id.run x) := by sorry

theorem runsP_run {x : Id (Bool × Stepping)} (h : RunsAtP a x) : RunsAtP a (Id.run x) := by sorry

theorem runsP_pure {b : Bool} {x : Stepping} (h : RunsAt a x) : RunsAtP a (pure (b, x) : Id (Bool × Stepping)) := by sorry

theorem runsP_mk {b : Bool} {x : Stepping} (h : RunsAt a x) : RunsAtP a (b, x) := by sorry

theorem runsP_ite {x y : Id (Bool × Stepping)} {c : Prop} [Decidable c] (hx : RunsAtP a x) (hy : RunsAtP a y) :
    RunsAtP a (if c then x else y) := by sorry

theorem runs_forIn {α : Type} {init : Stepping} {l : List α} {f : α → Stepping → Id (ForInStep Stepping)}
    (h0 : RunsAt a init) (hf : ∀ x ∈ l, ∀ y, RunsAt a y → RunsAtStep a (f x y)) : RunsAt a (forIn l init f) := by sorry

theorem runs_forIn_range {n : Nat} {init : Stepping} {f : Nat → Stepping → Id (ForInStep Stepping)}
    (h0 : RunsAt a init) (hf : ∀ i, ∀ y, RunsAt a y → RunsAtStep a (f i y)) : RunsAt a (forIn [:n] init f) := by sorry

theorem runs_forIn_fst {α β : Type} {init : Stepping × β} {l : List α}
    {f : α → Stepping × β → Id (ForInStep (Stepping × β))} (h0 : RunsAt a init.1)
    (hf : ∀ x ∈ l, ∀ y : Stepping × β, RunsAt a y.1 → RunsAtStepM a (f x y)) :
    RunsAt a (Id.run (forIn l init f)).1 := by sorry

theorem runs_bind_fst {β : Type} {m : Id (Stepping × β)} {k : Stepping × β → Id Stepping}
    (hm : RunsAt a (Id.run m).1) (hk : ∀ y : Stepping × β, RunsAt a y.1 → RunsAt a (k y)) :
    RunsAt a (m >>= k : Id Stepping) := by sorry

theorem runsStepM_yield {β : Type} {x : Stepping} {b : β} (h : RunsAt a x) :
    RunsAtStepM a (pure (ForInStep.yield ⟨x, b⟩) : Id _) := by sorry

theorem runsStepM_done {β : Type} {x : Stepping} {b : β} (h : RunsAt a x) :
    RunsAtStepM a (pure (ForInStep.done ⟨x, b⟩) : Id _) := by sorry

theorem runsStepM_yield_var {β : Type} {y : Stepping × β} (h : RunsAt a y.1) :
    RunsAtStepM a (pure (ForInStep.yield y) : Id _) := by sorry

theorem runsStepM_done_var {β : Type} {y : Stepping × β} (h : RunsAt a y.1) :
    RunsAtStepM a (pure (ForInStep.done y) : Id _) := by sorry

theorem runsStep_bind {m : Id Stepping} {k : Stepping → Id (ForInStep Stepping)} (hm : RunsAt a m)
    (hk : ∀ y, RunsAt a y → RunsAtStep a (k y)) : RunsAtStep a (m >>= k : Id (ForInStep Stepping)) := by sorry

theorem runsStep_yield {y : Stepping} (h : RunsAt a y) : RunsAtStep a (pure (ForInStep.yield y) : Id _) := by sorry

theorem runsStep_done {y : Stepping} (h : RunsAt a y) : RunsAtStep a (pure (ForInStep.done y) : Id _) := by sorry

theorem runsStep_ite {x y : Id (ForInStep Stepping)} {c : Prop} [Decidable c] (hx : RunsAtStep a x)
    (hy : RunsAtStep a y) : RunsAtStep a (if c then x else y) := by sorry

theorem optRuns_forIn {α β : Type} {init : Option (Bool × Stepping) × β} {l : List α}
    {f : α → Option (Bool × Stepping) × β → Id (ForInStep (Option (Bool × Stepping) × β))}
    (h0 : OptRunsAt a init.1)
    (hf : ∀ x ∈ l, ∀ y : Option (Bool × Stepping) × β, OptRunsAt a y.1 → OptRunsAtStep a (f x y)) :
    OptRunsAt a (Id.run (forIn l init f)).1 := by sorry

theorem runsP_bind_early {β : Type} {m : Id (Option (Bool × Stepping) × β)}
    {k : Option (Bool × Stepping) × β → Id (Bool × Stepping)}
    (hm : OptRunsAt a (Id.run m).1) (hk : ∀ y : Option (Bool × Stepping) × β, OptRunsAt a y.1 → RunsAtP a (k y)) :
    RunsAtP a (m >>= k : Id (Bool × Stepping)) := by sorry

theorem optRunsStep_done {β : Type} {b : Bool} {x : Stepping} {c : β} (h : RunsAt a x) :
    OptRunsAtStep a (pure (ForInStep.done (some (b, x), c)) : Id _) := by sorry

theorem optRunsStep_yield_none {β : Type} {c : β} : OptRunsAtStep a (pure (ForInStep.yield (none, c)) : Id _) := by sorry

theorem optRunsStep_yield_same {β : Type} {o : Option (Bool × Stepping)} {c : β} (h : OptRunsAt a o) :
    OptRunsAtStep a (pure (ForInStep.yield (o, c)) : Id _) := by sorry

theorem optRuns_some {o : Option (Bool × Stepping)} {r : Bool × Stepping} (h : OptRunsAt a o) (hr : o = some r) :
    RunsAtP a (pure r : Id (Bool × Stepping)) := by sorry

theorem optRuns_none : OptRunsAt a none := by sorry

/-- Unfold one function and normalize its body for `runs_step`. -/
macro "runs_unfold" "[" ls:Lean.Parser.Tactic.simpLemma,* "]" : tactic => `(tactic| (
  simp (config := { zeta := false, zetaHave := false }) only [↓zetaData, ite_app, ite_app2, $ls,*]))

open Lean Elab Tactic Meta in
/-- One step of `RunsAt`, `RunsAtP` or `RunsAtStep` by the head of the term the goal names. -/
elab "runs_step" : tactic => do
  let tgt ← withTransparency .none <| whnf (← instantiateMVars (← getMainTarget))
  if tgt.isForall then
    evalTactic (← `(tactic| intros))
    return
  unless tgt.isApp do
    throwError "runs_step: expected an applied predicate"
  let pred := tgt.getAppFn.constName?
  let x := tgt.appArg!.consumeMData
  if x.isFVar then
    evalTactic (← `(tactic| assumption))
    return
  if x.isLet then
    evalTactic (← `(tactic| dsimp only))
    return
  if pred == some ``OptRunsAt then
    evalTactic (← `(tactic| first | exact optRuns_none | apply optRuns_forIn))
    return
  if pred == some ``RunsAtStepM then
    let y := x.appArg!
    match y.getAppFn.constName? with
    | some ``ForInStep.done =>
      evalTactic (← `(tactic| first | apply runsStepM_done_var; assumption | apply runsStepM_done))
    | some ``ForInStep.yield =>
      evalTactic (← `(tactic| first | apply runsStepM_yield_var; assumption | apply runsStepM_yield))
    | _ => evalTactic (← `(tactic| split))
    return
  if pred == some ``OptRunsAtStep then
    let y := x.appArg!
    match y.getAppFn.constName? with
    | some ``ForInStep.done => evalTactic (← `(tactic| apply optRunsStep_done))
    | some ``ForInStep.yield =>
      evalTactic (← `(tactic| first | exact optRunsStep_yield_none | apply optRunsStep_yield_same))
    | _ => evalTactic (← `(tactic| split))
    return
  let n := match x with
    | .proj ``Prod 1 _ => some ``Prod.snd
    | _ => x.getAppFn.constName?
  let env ← getEnv
  let t ← (match n with
    | some ``ite =>
      if pred == some ``RunsAt then `(tactic| first | apply runs_ite | split)
      else if pred == some ``RunsAtP then `(tactic| first | apply runsP_ite | split)
      else if pred == some ``RunsAtStep then `(tactic| first | apply runsStep_ite | split)
      else `(tactic| split)
    | some ``dite => `(tactic| split)
    | some c =>
      if isMatcherCore env c then `(tactic| split)
      else if c == ``Bind.bind then
        if pred == some ``RunsAtP then `(tactic| first | apply runsP_bind | apply runsP_bind_early)
        else if pred == some ``RunsAtStep then `(tactic| apply runsStep_bind)
        else `(tactic| first | apply runs_bind | apply runs_bind_fst)
      else if c == ``ForIn.forIn then `(tactic| first | apply runs_forIn | apply runs_forIn_range)
      else if c == ``Prod.fst then
        if x.appArg!.isFVar then `(tactic| assumption)
        else if x.appArg!.isAppOf ``Prod.mk then `(tactic| dsimp only)
        else `(tactic| apply runs_forIn_fst)
      else if c == ``Id.run then
        if pred == some ``RunsAtP then `(tactic| apply runsP_run) else `(tactic| apply runs_run)
      else if c == ``Pure.pure then
        if pred == some ``RunsAtStep then
          match x.appArg!.getAppFn.constName? with
          | some ``ForInStep.yield => `(tactic| apply runsStep_yield)
          | _ => `(tactic| apply runsStep_done)
        else if pred == some ``RunsAtP then
          if x.appArg!.isFVar then `(tactic| (apply optRuns_some <;> assumption)) else `(tactic| apply runsP_pure)
        else `(tactic| apply runs_pure)
      else if c == ``Prod.mk then `(tactic| apply runsP_mk)
      else if c == ``Prod.snd then do
        let inner := match x with
          | .proj _ _ e => e
          | _ => x.appArg!
        match inner.getAppFn.constName? with
        | some ``Workflow.emit => `(tactic| apply runs_emit)
        | some c' =>
          let lemma := mkIdent (Name.str `_root_.ProgressLine.Workflow.LackingOnce.RunsAt c'.componentsRev.head!.toString)
          `(tactic| apply $lemma)
        | none => throwError "runs_step: no step for {x}"
      else if c == ``Workflow.Stepping.mk then
        `(tactic| first | apply runs_update_same | apply runs_update_put | apply runs_update_map)
      else do
        let lemma := mkIdent (Name.str `_root_.ProgressLine.Workflow.LackingOnce.RunsAt c.componentsRev.head!.toString)
        `(tactic| apply $lemma)
    | none => throwError "runs_step: no step for {x}" : TacticM (TSyntax `tactic))
  evalTactic t

/-! ## The functions the settle's last pass calls -/

theorem RunsAt.tellEnded {st : Stepping} {n : Notice} (h : RunsAt a st) : RunsAt a (tellEnded st n) := by sorry

theorem RunsAt.owe {st : Stepping} {k : EffectKind} {o : Owe} (h : RunsAt a st) : RunsAt a (owe st k o) := by sorry

theorem RunsAt.mootOwed {st : Stepping} {m : Owed → Bool} {by_ : Core.Withdrawal} (h : RunsAt a st) :
    RunsAt a (mootOwed st m by_) := by sorry

theorem RunsAt.forgetRunningAgent {st : Stepping} {task : String} (h : RunsAt a st) :
    RunsAt a (forgetRunningAgent st task) := by sorry

theorem RunsAt.rememberRunningAgent {st : Stepping} {t : Task} {step : LineStep} {claim : String}
    (h : RunsAt a st) : RunsAt a (rememberRunningAgent st t step claim) := by sorry

theorem RunsAt.rememberHeldRetroAgent {st : Stepping} {task : String} (h : RunsAt a st) :
    RunsAt a (rememberHeldRetroAgent st task) := by sorry

theorem RunsAt.mootAgentTask {st : Stepping} {task : String} {by_ : Core.Withdrawal} (h : RunsAt a st) :
    RunsAt a (mootAgentTask st task by_) := by sorry

theorem RunsAt.waitAgent {st : Stepping} {t : Task} {step : LineStep} {start : Owe} {since : Core.Time}
    (h : RunsAt a st) : RunsAt a (waitAgent st t step start since) := by sorry

theorem RunsAt.holdRetro {st : Stepping} {ti : Nat} {t : Task} {hold : RetroHold} {n : Notice} (h : RunsAt a st) :
    RunsAt a (holdRetro st ti t hold n) := by sorry

theorem RunsAt.awaitChildren {st : Stepping} {ti : Nat} {t : Task} {mb : Bool} {c : Handoff} {n : Notice}
    (h : RunsAt a st) : RunsAt a (awaitChildren st ti t mb c n) := by sorry

theorem RunsAt.holdsStart {st : Stepping} {t : Task} {mb : Bool} {c : Handoff} {n : Notice} (h : RunsAt a st) :
    RunsAt a (holdsStart st t mb c n).2 := by sorry

theorem RunsAt.takeMerge {st : Stepping} {t : Task} {line : LineStep} {claim : String} {n : Notice}
    (h : RunsAt a st) : RunsAt a (takeMerge st t line claim n) := by sorry

theorem RunsAt.enterReady {st : Stepping} {t : Task} {step : LineStep} {claim reason : String} {mb fromAgent : Bool}
    {c : Handoff} {n : Notice} {failed : FailedInput} (h : RunsAt a st) :
    RunsAt a (enterReady st t step claim mb c reason n fromAgent failed) := by sorry

theorem RunsAt.enter {st : Stepping} {t : Task} {mb : Bool} {c : Handoff} {reason : String} {n : Notice}
    (h : RunsAt a st) : RunsAt a (enter st t mb c reason n) := by sorry

theorem RunsAt.setAgentWaitFailure {st : Stepping} {episode : Core.EffectID} {failed : FailedInput}
    (h : RunsAt a st) : RunsAt a (setAgentWaitFailure st episode failed) := by sorry

theorem RunsAt.returnInput {st : Stepping} {id : String} {place : Int64} {why : FailedInput} {c : Handoff}
    (h : RunsAt a st) : RunsAt a (returnInput st id place why c) := by sorry

theorem RunsAt.rejoinAttester {st : Stepping} {ti : Nat} (h : RunsAt a st) : RunsAt a (rejoinAttester st ti) := by sorry

theorem RunsAt.returnLacking {st : Stepping} (h : RunsAt a st) : RunsAt a (returnLacking st) := by sorry

/-! ## What the last pass keeps of the settle's fields -/

theorem _root_.Workflow.SettleKeeps.Kept.setAgentWaitFailure {a st : Stepping} {episode : Core.EffectID}
    {failed : FailedInput} (h : SettleKeeps.Kept a st) : SettleKeeps.Kept a (setAgentWaitFailure st episode failed) := by sorry

theorem _root_.Workflow.SettleKeeps.Kept.returnInput {a st : Stepping} {id : String} {place : Int64}
    {why : FailedInput} {c : Handoff} (h : SettleKeeps.Kept a st) :
    SettleKeeps.Kept a (returnInput st id place why c) := by sorry

theorem _root_.Workflow.SettleKeeps.Kept.returnLacking {a st : Stepping} (h : SettleKeeps.Kept a st) :
    SettleKeeps.Kept a (returnLacking st) := by sorry

/-! ## Lowered tasks -/

/-- `Y` is `X` lowered: the same id, needs, line and passed head, and its steps not passed. -/
def Lowered (X Y : Task) : Prop :=
  Y.id = X.id ∧ Y.needs = X.needs ∧ Y.line = X.line ∧ Y.passedHead = X.passedHead ∧ stepsPassed Y = false

theorem lowered_implements {X Y : Task} (h : Lowered X Y) : implements Y = implements X := by sorry

theorem lowered_inputDone {X Y : Task} (h : Lowered X Y) : inputDone Y = false := by sorry

/-- `b` is `a` with some tasks lowered. -/
def LowerLe (a b : List Task) : Prop :=
  a.length = b.length ∧ ∀ i, b.getD i default = a.getD i default ∨ Lowered (a.getD i default) (b.getD i default)

theorem LowerLe.map {α : Type} {a b : List Task} (h : LowerLe a b) (f : Task → α)
    (hf : ∀ X Y, Lowered X Y → f Y = f X) : b.map f = a.map f := by sorry

theorem LowerLe.ids {a b : List Task} (h : LowerLe a b) : b.map (·.id) = a.map (·.id) := by sorry

theorem LowerLe.taskOf {a b : List Task} (h : LowerLe a b) (id : String) :
    (Workflow.taskOf b id).2 = (Workflow.taskOf a id).2 ∧
      ((Workflow.taskOf b id).1 = (Workflow.taskOf a id).1 ∨
        Lowered (Workflow.taskOf a id).1 (Workflow.taskOf b id).1) := by sorry

theorem LowerLe.taskOf_passed {a b : List Task} (h : LowerLe a b) (id : String)
    (hp : stepsPassed (Workflow.taskOf b id).1 = true) : Workflow.taskOf b id = Workflow.taskOf a id := by sorry

theorem visitInputs_low {a b : List Task} (h : LowerLe a b) :
    ∀ (fuel : Nat) (id : String) (acc : List String × List String),
      visitInputs b fuel id acc = visitInputs a fuel id acc
  := by sorry

theorem implementationInputs_low {a b : List Task} (h : LowerLe a b) (t : Task) :
    implementationInputs b t = implementationInputs a t := by sorry

/-- Where the join of `t` is ready on `b`, it is the same join on `a`. -/
theorem joinInputs_low {a b : List Task} (h : LowerLe a b) (t : Task) (hr : (joinInputs b t).2 = true) :
    joinInputs b t = joinInputs a t := by sorry

theorem joinedCurrent_low {a b : List Task} (h : LowerLe a b) (t : Task) (hr : (joinInputs b t).2 = true) :
    joinedCurrent b t = joinedCurrent a t := by sorry

theorem inputsDone_low {a b : List Task} (h : LowerLe a b) (t : Task) (hd : inputsDone b t = true) :
    inputsDone a t = true := by sorry

theorem visitReads_low {a b : List Task} (h : LowerLe a b) (to : String) :
    ∀ (fuel : Nat) (id : String) (seen : List String), visitReads b to fuel id seen = visitReads a to fuel id seen
  := by sorry

theorem reads_low {a b : List Task} (h : LowerLe a b) (fr to : String) : reads b fr to = reads a fr to := by sorry

theorem heldAttestationHeads_low {sa sb : State} (ht : LowerLe sa.tasks sb.tasks)
    (he : sb.evidence = sa.evidence) (t : Task) : heldAttestationHeads sb t = heldAttestationHeads sa t := by sorry

theorem containsAttestationHeads_low {sa sb : State} (ht : LowerLe sa.tasks sb.tasks)
    (he : sb.evidence = sa.evidence) (t : Task) : containsAttestationHeads sb t = containsAttestationHeads sa t := by sorry

theorem neededAttestationHeads_low {sa sb : State} (ht : LowerLe sa.tasks sb.tasks)
    (he : sb.evidence = sa.evidence) (t : Task) : neededAttestationHeads sb t = neededAttestationHeads sa t := by sorry

/-- A read's inputs are ready exactly where the join is. -/
theorem readInputs_ready (s : State) (t : Task) : (readInputs s t).2 = (joinInputs s.tasks t).2 := by sorry

theorem readStands_ready {s : State} {t : Task} (h : readStands s t = true) : (readInputs s t).2 = true := by sorry

theorem readInputs_low {sa sb : State} (ht : LowerLe sa.tasks sb.tasks) (he : sb.evidence = sa.evidence) (t : Task)
    (hr : (joinInputs sb.tasks t).2 = true) : readInputs sb t = readInputs sa t := by sorry

/-- Where the read's inputs are ready on `sb`, a read of `t`'s own head stands on `sb` exactly where it stands on `sa`. -/
theorem readStands_low {sa sb : State} (ht : LowerLe sa.tasks sb.tasks) (he : sb.evidence = sa.evidence) (t : Task)
    (hr : (readInputs sb t).2 = true) : readStands sb t = readStands sa t := by sorry

theorem readLacksInput_low {sa sb : State} (ht : LowerLe sa.tasks sb.tasks) (he : sb.evidence = sa.evidence)
    (t : Task) (h : readLacksInput sb t = true) : readLacksInput sa t = true := by sorry

/-- A merge task at its gate whose read lacks an attestation head on `sb` lacks it on `sa` (LEGION 2026-12-18 19:40Z):
the needs, the join and the attestation heads read the other tasks only through what a lowered task keeps. -/
theorem gateReadLacksHead_low {sa sb : State} (ht : LowerLe sa.tasks sb.tasks) (he : sb.evidence = sa.evidence)
    (t : Task) (h : gateReadLacksHead sb t = true) : gateReadLacksHead sa t = true := by sorry

/-- A run of the task's id at its place stands exactly where some run names that task and place. -/
theorem latestRunAt_ran (runs : List Run) (task : String) (place : Int64) :
    (latestRunAt runs task place).2 = runs.any (fun r => r.task == task && r.place == place) := by sorry

theorem unreadable_low {sa sb : State} (ht : LowerLe sa.tasks sb.tasks) (he : sb.evidence = sa.evidence)
    (hr : ∀ r ∈ sa.runs, ∃ r' ∈ sb.runs, r'.task = r.task ∧ r'.place = r.place)
    (t : Task) (h : unreadable sb t = true) : unreadable sa t = true := by sorry

/-- What the last pass's cases read of the other tasks and of the state: `sb` is `sa` with some tasks lowered, the
same plan, tree, evidence, and every run of `sa` standing at its task and place. -/
structure Low (sa sb : State) : Prop where
  tasks : LowerLe sa.tasks sb.tasks
  attests : sb.attests = sa.attests
  lingers : sb.lingers = sa.lingers
  evidence : sb.evidence = sa.evidence
  runs : ∀ r ∈ sa.runs, ∃ r' ∈ sb.runs, r'.task = r.task ∧ r'.place = r.place

/-- A task the last pass returns on `sb` it returns on `sa`; whether its own pull request moved after its pass reads
the task alone (`pullMovedAfterPass`). -/
theorem returnsLacking_low {sa sb : State} (h : Low sa sb) (t : Task) (hl : returnsLacking sb t = true) :
    returnsLacking sa t = true := by sorry

/-- A task the last pass rejoins on `sb` it rejoins on `sa`. -/
theorem rejoinsUnread_low {sa sb : State} (h : Low sa sb) (t : Task) (hl : rejoinsUnread sb t = true) :
    rejoinsUnread sa t = true := by sorry

/-! ## The last pass leaves no return and no rejoin for the next -/

/-- A task neither passed nor waiting for attestation is no case of the last pass. -/
theorem no_case {s : State} {Y : Task} (hs : Y.state ≠ TaskPassed)
    (hw : Y.state = TaskRunning → Y.wait ≠ WaitAttestation) :
    returnsLacking s Y = false ∧ rejoinsUnread s Y = false := by sorry

/-- A task the last pass rejoins passed, or waits for its attestation (at the merge's gate, LEGION 2026-12-18
08:34Z). -/
theorem rejoinsUnread_waits {s : State} {X : Task} (h : rejoinsUnread s X = true) :
    X.state = TaskPassed ∨ X.wait = WaitAttestation := by sorry

/-- A task the last pass rejoins is not its rejoined self, which runs and waits for its join. -/
theorem rejoined_ne {s : State} {X : Task} (h : rejoinsUnread s X = true) : Rejoined X ≠ X := by sorry

theorem stepsPassed_of_state {Y : Task} (h : Y.state = TaskRunning ∨ Y.state = TaskAwaitingChildren) :
    stepsPassed Y = false := by sorry

theorem int64_succ_ne' (a : Int64) : a + 1 ≠ a := by sorry

/-- What the last pass leaves of task `j`: as it was, or lowered and no case of the next pass. -/
theorem lacking_task (st : Stepping) (hc : Contract st.s) (j : Nat) :
    (returnLacking st).s.tasks.getD j default = st.s.tasks.getD j default ∨
      (Lowered (st.s.tasks.getD j default) ((returnLacking st).s.tasks.getD j default) ∧
        (returnLacking st).s.tasks.getD j default ≠ st.s.tasks.getD j default ∧
        ∀ s : State, returnsLacking s ((returnLacking st).s.tasks.getD j default) = false ∧
          rejoinsUnread s ((returnLacking st).s.tasks.getD j default) = false) := by sorry

/-- The last pass's output is its input with some tasks lowered, the same plan, tree and evidence, and every run of
the input standing at its task and place. -/
theorem lacking_low (st : Stepping) (hc : Contract st.s) : Low st.s (returnLacking st).s := by sorry

/-- **The last pass creates no case of its own.** Every task the output returns or rejoins is the input's task at its
index, unchanged, which the input returns or rejoins. -/
theorem returnLacking_no_new_case (st : Stepping) (hc : Contract st.s) (j : Nat) :
    (returnsLacking (returnLacking st).s ((returnLacking st).s.tasks.getD j default) = true →
      (returnLacking st).s.tasks.getD j default = st.s.tasks.getD j default ∧
        returnsLacking st.s (st.s.tasks.getD j default) = true) ∧
    (rejoinsUnread (returnLacking st).s ((returnLacking st).s.tasks.getD j default) = true →
      (returnLacking st).s.tasks.getD j default = st.s.tasks.getD j default ∧
        rejoinsUnread st.s (st.s.tasks.getD j default) = true) := by sorry

/-- A last pass with no task to return, and none to rejoin but where its first attesting place is off its line, is
nothing. -/
theorem returnLacking_noop (x : Stepping) (hN : (x.s.tasks.map (·.id)).Nodup)
    (h : ∀ t ∈ x.s.tasks, returnsLacking x.s t = false ∧
      (rejoinsUnread x.s t = true → (stepAt t (firstAttesting t)).2 = false)) :
    returnLacking x = x := by sorry

/-- **One more last pass, with nothing between, changes nothing**: the single pass is enough (LEGION's rule of
2026-12-18 01:41Z for the settle, "if returnLacking has the same single-pass shape, the same fix and the same rule
apply": it has not). -/
theorem returnLacking_again (st : Stepping) (hc : Contract st.s) :
    returnLacking (returnLacking st) = returnLacking st := by sorry

end Workflow.LackingOnce

end ProgressLine
