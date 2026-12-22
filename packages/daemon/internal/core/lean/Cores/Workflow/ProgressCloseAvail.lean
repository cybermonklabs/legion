import Cores.Workflow.ProgressClose
import Cores.Workflow.ProofsSettle
import Cores.Workflow.ProofsReturn
import Cores.Workflow.EntryZeroRuns
import Cores.Workflow.C5
import Cores.Workflow.SettleAttest

/-!
# What the close's `AgentAvailable` and the settle's last pass write (INFRA-6532)

`closeFact` (`Progress.lean`) ends with `agentAvailable` at the issue's generation (`Step.lean:769-808`), no work point.
Over a state with no tree holds (`beneath`, `resting`, `openChildren` empty), `agentAvailable_frame` says what it writes
of the tasks: their number, and at each index the task as it was or released from its wait for its agent (`Released`):
it ran waiting for its agent, and now runs waiting for nothing, or, at a merge the step takes (`takeMerge`), is verifying;
the record of its retro holds may be cleared (`holdsStart`). Every task and place that held a run still holds one.
`agentAvailable_fields` says which fields of the state it leaves as they were.

The first loop withdraws only stale held starts (`mootAgentWait`): no task changes. The start passes (`startPasses`,
LEGION's ruling of 2026-12-19 11:23:24Z; each pass `startPass`) start each held start that may start
(`invalidAgentWait`, `agentWaitReady`). A stale step's held start (`rerunWaits`, S3) is entered at that step's own place
with every task kept (`inv2_rerun`): its task stands idle at its merge (`MergeRerunAt`), and the entry writes at most
that task's rows. Any other's task, found by its id, waits for its agent and runs; its wait ends, `holdsStart` holds
nothing where no tree hold stands (`holdsStart_free`) and at most clears its retro record, and `enterReady` with
`fromAgent` writes the task only at a merge the step takes (`enterReady_agent_tasks`). A task already released waits
for nothing, so a later held start of it is stale or a stale step's, and the pass never releases it again: the task at
the found index is always the input's. That needs no distinct ids: the release writes only the index `taskIndex` finds,
so `agentAvailable_frame` does not read its `Nodup` hypothesis (`_hN`).

Controls, on `C5Witness.freed`: the release is reached (`frame_released_witness`), the merge taken at a merged pull
request leaves the task verifying (`frame_merge_witness`), and with an open child, which the frame's hypotheses exclude,
the start is held for the children and the task at the index is neither kept nor released (`frame_held_control`). On
`rerunRows`, the start of a stale step's held start writes its task's rows (`frame_rerun_rows_witness`), which is why
the frame's rows clause excludes the ids of tasks idle at their merge with a stale step.

`returnLacking_keeps` says what the settle's last pass (`returnLacking`, `Step.lean:999-1010`) leaves of the state's
fields and runs. Both rest on `Fields`, proved through every function the parts call, one lemma per function chosen by
the head of the term (`fields_step`, after `SettleKeeps.kept_step`): no part writes the fields, and the runs change only
by `putRun` and by `awaitChildren`'s `beforeWait` mark, both of which keep a run of every task and place. Since S3 an
entry at a merge with stale steps tells the merger, which writes the pull request's told mark; the last pass enters each
task it returns with no stale step (`reruns := []`), so that does not happen there (`Fields.enter`, `reruns_returned`).
-/

namespace Workflow
namespace Progress
namespace Close

set_option linter.unusedSimpArgs false

/-! ## The fields the parts keep -/

/-- Every task and place that holds a run in `a` holds one in `b` (`latestRunAt`'s found flag). -/
def RunsHeld (a b : List Run) : Prop := ∀ id p, (latestRunAt a id p).2 = true → (latestRunAt b id p).2 = true

theorem RunsHeld.refl (a : List Run) : RunsHeld a a := fun _ _ h => h

theorem RunsHeld.trans {a b c : List Run} (h1 : RunsHeld a b) (h2 : RunsHeld b c) : RunsHeld a c :=
  fun id p h => h2 id p (h1 id p h)

theorem runsHeld_of_mem {a b : List Run} (h : ∀ x ∈ a, ∃ y ∈ b, y.task = x.task ∧ y.place = x.place) :
    RunsHeld a b := by
  intro id p hp
  rw [EntryZeroRuns.latestRunAt_ran, List.any_eq_true] at hp ⊢
  obtain ⟨x, hx, hxp⟩ := hp
  obtain ⟨y, hy, ht, hpl⟩ := h x hx
  refine ⟨y, hy, ?_⟩
  show (y.task == id && y.place == p) = true
  rw [ht, hpl]
  exact hxp

/-- `putRun` keeps a run of every task and place: the run it replaces is of the new run's task and place. -/
theorem runsHeld_putRun (runs : List Run) (run : Run) : RunsHeld runs (putRun runs run) := by
  refine runsHeld_of_mem fun x hx => ?_
  by_cases he : ((compare x.task run.task).then <| (compare x.place run.place).then <|
      (compare x.role run.role).then (compare x.entry run.entry)) = .eq
  · simp only [Ordering.then_eq_eq] at he
    exact ⟨run, mem_putRun_self runs run, (Std.LawfulEqOrd.eq_of_compare he.1).symm,
      (Std.LawfulEqOrd.eq_of_compare he.2.1).symm⟩
  · exact ⟨x, mem_put_of_mem hx he, rfl, rfl⟩

/-- `awaitChildren`'s mark of every run keeps each run's task and place. -/
theorem runsHeld_beforeWait (runs : List Run) :
    RunsHeld runs (runs.map fun run => { run with beforeWait := true }) :=
  runsHeld_of_mem fun _ hx => ⟨_, List.mem_map_of_mem hx, rfl, rfl⟩

/-- `b` keeps `a`'s Attests, Lingers, Evidence, Beneath, Resting, OpenChildren, Generation, PullRequest,
OutOfWorkflow and CloseHeld, and holds a run at every task and place `a` holds one. -/
def Fields (a b : Stepping) : Prop :=
  b.s.attests = a.s.attests ∧ b.s.lingers = a.s.lingers ∧ b.s.evidence = a.s.evidence ∧
    b.s.beneath = a.s.beneath ∧ b.s.resting = a.s.resting ∧ b.s.openChildren = a.s.openChildren ∧
    b.s.generation = a.s.generation ∧ b.s.pullRequest = a.s.pullRequest ∧
    b.s.outOfWorkflow = a.s.outOfWorkflow ∧ b.s.closeHeld = a.s.closeHeld ∧ RunsHeld a.s.runs b.s.runs

theorem Fields.refl (a : Stepping) : Fields a a :=
  ⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, RunsHeld.refl _⟩

theorem Fields.trans {a b c : Stepping} (h1 : Fields a b) (h2 : Fields b c) : Fields a c := by
  obtain ⟨a1, a2, a3, a4, a5, a6, a7, a8, a9, a10, a11⟩ := h1
  obtain ⟨b1, b2, b3, b4, b5, b6, b7, b8, b9, b10, b11⟩ := h2
  exact ⟨b1.trans a1, b2.trans a2, b3.trans a3, b4.trans a4, b5.trans a5, b6.trans a6, b7.trans a7, b8.trans a8,
    b9.trans a9, b10.trans a10, a11.trans b11⟩

def FieldsP (a : Stepping) (p : Bool × Stepping) : Prop := Fields a p.2

def FieldsStep (a : Stepping) : ForInStep Stepping → Prop
  | .yield y => Fields a y
  | .done y => Fields a y

def FieldsStepM (a : Stepping) {β : Type} : ForInStep (Stepping × β) → Prop
  | .yield z => Fields a z.1
  | .done z => Fields a z.1

variable {a : Stepping}

theorem fields_emit {st : Stepping} {f : Effect} (h : Fields a st) : Fields a (emit st f).2 := h

theorem fields_ite {x y : Stepping} {c : Prop} [Decidable c] (hx : Fields a x) (hy : Fields a y) :
    Fields a (if c then x else y) := by
  split
  · exact hx
  · exact hy

theorem fields_update {x : Stepping} {issue tree owner : String} {mergerOwed : Bool} {receipts : List MergerReceipt}
    {told : List Told} {implementer : String} {movedAt : Core.Time} {tasks : List Task} {rows : List Row}
    {applied : List Applied} {owed : List Owed} {lastEffect : Core.EffectID} {planRoles : List String}
    {ownArchitect : String} {childrenWait : ChildrenWait} {childrenWaitedAt : Core.Time}
    {linked : List PullRequest} {entries : List RoleEntry} {agentWaiters : List AgentWaiter}
    {runningAgentsKnown : Bool} {runningAgents : List AgentOccupant} {openRuns : List OpenRun}
    {treeWaits mergeCannotLand : Bool} {effects : List Effect} {at_ : Core.Time} (h : Fields a x) :
    Fields a ⟨⟨issue, tree, x.s.generation, owner, x.s.lingers, mergerOwed, receipts, x.s.attests, x.s.evidence, told,
      x.s.pullRequest, implementer, movedAt, tasks, x.s.runs, rows, applied, owed, lastEffect, planRoles,
      x.s.outOfWorkflow, ownArchitect, childrenWait, childrenWaitedAt, x.s.openChildren, x.s.beneath, x.s.resting, linked,
      x.s.closeHeld, entries, agentWaiters, runningAgentsKnown, runningAgents, openRuns, treeWaits, mergeCannotLand⟩,
      effects, at_⟩ :=
  h

theorem fields_update_runs {x : Stepping} {issue tree owner : String} {mergerOwed : Bool}
    {receipts : List MergerReceipt} {told : List Told} {implementer : String} {movedAt : Core.Time} {tasks : List Task}
    {runs : List Run} {rows : List Row} {applied : List Applied} {owed : List Owed} {lastEffect : Core.EffectID}
    {planRoles : List String} {ownArchitect : String} {childrenWait : ChildrenWait} {childrenWaitedAt : Core.Time}
    {linked : List PullRequest} {entries : List RoleEntry} {agentWaiters : List AgentWaiter}
    {runningAgentsKnown : Bool} {runningAgents : List AgentOccupant} {openRuns : List OpenRun}
    {treeWaits mergeCannotLand : Bool} {effects : List Effect} {at_ : Core.Time} (hr : RunsHeld x.s.runs runs)
    (h : Fields a x) :
    Fields a ⟨⟨issue, tree, x.s.generation, owner, x.s.lingers, mergerOwed, receipts, x.s.attests, x.s.evidence, told,
      x.s.pullRequest, implementer, movedAt, tasks, runs, rows, applied, owed, lastEffect, planRoles,
      x.s.outOfWorkflow, ownArchitect, childrenWait, childrenWaitedAt, x.s.openChildren, x.s.beneath, x.s.resting, linked,
      x.s.closeHeld, entries, agentWaiters, runningAgentsKnown, runningAgents, openRuns, treeWaits, mergeCannotLand⟩,
      effects, at_⟩ := by
  obtain ⟨a1, a2, a3, a4, a5, a6, a7, a8, a9, a10, a11⟩ := h
  exact ⟨a1, a2, a3, a4, a5, a6, a7, a8, a9, a10, a11.trans hr⟩

theorem fields_mk {x : Stepping} {effects : List Effect} {at_ : Core.Time} (h : Fields a x) :
    Fields a ⟨x.s, effects, at_⟩ := h

theorem fields_bind {m : Id Stepping} {k : Stepping → Id Stepping} (hm : Fields a m)
    (hk : ∀ y, Fields a y → Fields a (k y)) : Fields a (m >>= k) := hk _ hm

theorem fieldsP_bind {m : Id Stepping} {k : Stepping → Id (Bool × Stepping)} (hm : Fields a m)
    (hk : ∀ y, Fields a y → FieldsP a (k y)) : FieldsP a (m >>= k : Id (Bool × Stepping)) := hk _ hm

theorem fields_pure {x : Stepping} (h : Fields a x) : Fields a (pure x : Id Stepping) := h

theorem fields_run {x : Id Stepping} (h : Fields a x) : Fields a (Id.run x) := h

theorem fieldsP_run {x : Id (Bool × Stepping)} (h : FieldsP a x) : FieldsP a (Id.run x) := h

theorem fieldsP_pure {b : Bool} {x : Stepping} (h : Fields a x) : FieldsP a (pure (b, x) : Id (Bool × Stepping)) := h

theorem fieldsP_mk {b : Bool} {x : Stepping} (h : Fields a x) : FieldsP a (b, x) := h

theorem fieldsP_ite {x y : Id (Bool × Stepping)} {c : Prop} [Decidable c] (hx : FieldsP a x) (hy : FieldsP a y) :
    FieldsP a (if c then x else y) := by
  split
  · exact hx
  · exact hy

theorem fields_forIn {α : Type} {init : Stepping} {l : List α} {f : α → Stepping → Id (ForInStep Stepping)}
    (h0 : Fields a init) (hf : ∀ x ∈ l, ∀ y, Fields a y → FieldsStep a (f x y)) : Fields a (forIn l init f) := by
  induction l generalizing init with
  | nil => exact h0
  | cons x l ih =>
    rw [List.forIn_cons]
    have h1 := hf x List.mem_cons_self init h0
    generalize f x init = m at h1 ⊢
    cases m with
    | yield y => exact ih h1 fun b hb => hf b (List.mem_cons_of_mem _ hb)
    | done y => exact h1

theorem fields_forIn_range {n : Nat} {init : Stepping} {f : Nat → Stepping → Id (ForInStep Stepping)}
    (h0 : Fields a init) (hf : ∀ i, ∀ y, Fields a y → FieldsStep a (f i y)) : Fields a (forIn [:n] init f) := by
  rw [Std.Legacy.Range.forIn_eq_forIn_range']
  exact fields_forIn h0 fun i _ y hy => hf i y hy

theorem fields_forIn_fst {α β : Type} {init : Stepping × β} {l : List α}
    {f : α → Stepping × β → Id (ForInStep (Stepping × β))} (h0 : Fields a init.1)
    (hf : ∀ x ∈ l, ∀ y : Stepping × β, Fields a y.1 → FieldsStepM a (f x y)) :
    Fields a (Id.run (forIn l init f)).1 := by
  induction l generalizing init with
  | nil => exact h0
  | cons x l ih =>
    rw [List.forIn_cons]
    have h1 := hf x List.mem_cons_self init h0
    generalize f x init = m at h1 ⊢
    cases m with
    | yield y => exact ih h1 fun b hb => hf b (List.mem_cons_of_mem _ hb)
    | done y => exact h1

theorem fields_bind_fst {β : Type} {m : Id (Stepping × β)} {k : Stepping × β → Id Stepping}
    (hm : Fields a (Id.run m).1) (hk : ∀ y : Stepping × β, Fields a y.1 → Fields a (k y)) :
    Fields a (m >>= k : Id Stepping) := hk _ hm

theorem fieldsStepM_yield {β : Type} {x : Stepping} {b : β} (h : Fields a x) :
    FieldsStepM a (pure (ForInStep.yield ⟨x, b⟩) : Id _) := h

theorem fieldsStepM_done {β : Type} {x : Stepping} {b : β} (h : Fields a x) :
    FieldsStepM a (pure (ForInStep.done ⟨x, b⟩) : Id _) := h

theorem fieldsStepM_yield_var {β : Type} {y : Stepping × β} (h : Fields a y.1) :
    FieldsStepM a (pure (ForInStep.yield y) : Id _) := h

theorem fieldsStepM_done_var {β : Type} {y : Stepping × β} (h : Fields a y.1) :
    FieldsStepM a (pure (ForInStep.done y) : Id _) := h

theorem fieldsStep_bind {m : Id Stepping} {k : Stepping → Id (ForInStep Stepping)} (hm : Fields a m)
    (hk : ∀ y, Fields a y → FieldsStep a (k y)) : FieldsStep a (m >>= k : Id (ForInStep Stepping)) := hk _ hm

theorem fieldsStep_yield {y : Stepping} (h : Fields a y) : FieldsStep a (pure (ForInStep.yield y) : Id _) := h

theorem fieldsStep_done {y : Stepping} (h : Fields a y) : FieldsStep a (pure (ForInStep.done y) : Id _) := h

theorem fieldsStep_ite {x y : Id (ForInStep Stepping)} {c : Prop} [Decidable c] (hx : FieldsStep a x)
    (hy : FieldsStep a y) : FieldsStep a (if c then x else y) := by
  split
  · exact hx
  · exact hy

/-- Unfold one function and normalize its body for `fields_step`. -/
macro "fields_unfold" "[" ls:Lean.Parser.Tactic.simpLemma,* "]" : tactic => `(tactic| (
  simp (config := { zeta := false, zetaHave := false }) only [↓zetaData, ite_app, ite_app2, $ls,*]))

open Lean Elab Tactic Meta in
/-- One step of `Fields`, `FieldsP`, `FieldsStep` or `FieldsStepM` by the head of the term the goal names
(`SettleKeeps.kept_step`'s dispatch). A record whose state is a literal is closed by `fields_update`, or, where it
writes the runs, by `fields_update_runs` with the `putRun` or `beforeWait` fact. -/
elab "fields_step" : tactic => do
  let tgt ← withTransparency .none <| whnf (← instantiateMVars (← getMainTarget))
  if tgt.isForall then
    evalTactic (← `(tactic| intros))
    return
  unless tgt.isApp do
    throwError "fields_step: expected an applied predicate"
  let pred := tgt.getAppFn.constName?
  let x := tgt.appArg!.consumeMData
  if x.isFVar then
    evalTactic (← `(tactic| assumption))
    return
  if x.isLet then
    evalTactic (← `(tactic| dsimp only))
    return
  if pred == some ``FieldsStepM then
    let y := x.appArg!
    match y.getAppFn.constName? with
    | some ``ForInStep.done =>
      evalTactic (← `(tactic| first | apply fieldsStepM_done_var; assumption | apply fieldsStepM_done))
    | some ``ForInStep.yield =>
      evalTactic (← `(tactic| first | apply fieldsStepM_yield_var; assumption | apply fieldsStepM_yield))
    | _ => evalTactic (← `(tactic| split))
    return
  let n := match x with
    | .proj ``Prod 1 _ => some ``Prod.snd
    | _ => x.getAppFn.constName?
  let env ← getEnv
  let t ← (match n with
    | some ``ite =>
      if pred == some ``Fields then `(tactic| first | apply fields_ite | split)
      else if pred == some ``FieldsP then `(tactic| first | apply fieldsP_ite | split)
      else if pred == some ``FieldsStep then `(tactic| first | apply fieldsStep_ite | split)
      else `(tactic| split)
    | some ``dite => `(tactic| split)
    | some c =>
      if isMatcherCore env c then `(tactic| split)
      else if c == ``Bind.bind then
        if pred == some ``FieldsP then `(tactic| apply fieldsP_bind)
        else if pred == some ``FieldsStep then `(tactic| apply fieldsStep_bind)
        else `(tactic| first | apply fields_bind | apply fields_bind_fst)
      else if c == ``ForIn.forIn then `(tactic| first | apply fields_forIn | apply fields_forIn_range)
      else if c == ``Prod.fst then
        if x.appArg!.isFVar then `(tactic| assumption)
        else if x.appArg!.isAppOf ``Prod.mk then `(tactic| dsimp only)
        else `(tactic| apply fields_forIn_fst)
      else if c == ``Id.run then
        if pred == some ``FieldsP then `(tactic| apply fieldsP_run) else `(tactic| apply fields_run)
      else if c == ``Pure.pure then
        if pred == some ``FieldsStep then
          match x.appArg!.getAppFn.constName? with
          | some ``ForInStep.yield => `(tactic| apply fieldsStep_yield)
          | _ => `(tactic| apply fieldsStep_done)
        else if pred == some ``FieldsP then `(tactic| apply fieldsP_pure)
        else `(tactic| apply fields_pure)
      else if c == ``Prod.mk then `(tactic| apply fieldsP_mk)
      else if c == ``Prod.snd then do
        let inner := match x with
          | .proj _ _ e => e
          | _ => x.appArg!
        match inner.getAppFn.constName? with
        | some ``Workflow.emit => `(tactic| apply fields_emit)
        | some c' =>
          let lemma := mkIdent (Name.str `Workflow.Progress.Close.Fields c'.componentsRev.head!.toString)
          `(tactic| apply $lemma)
        | none => throwError "fields_step: no step for {x}"
      else if c == ``Workflow.Stepping.mk then
        if (x.getArg! 0).isAppOf ``Workflow.State.mk then
          `(tactic| first
            | apply fields_update
            | apply fields_update_runs (runsHeld_putRun _ _)
            | apply fields_update_runs (runsHeld_beforeWait _))
        else `(tactic| apply fields_mk)
      else do
        let lemma := mkIdent (Name.str `Workflow.Progress.Close.Fields c.componentsRev.head!.toString)
        `(tactic| apply $lemma)
    | none => throwError "fields_step: no step for {x}" : TacticM (TSyntax `tactic))
  evalTactic t

/-! ## The functions the parts call -/

theorem Fields.tellEnded {st : Stepping} {n : Notice} (h : Fields a st) : Fields a (tellEnded st n) := by
  unfold Workflow.tellEnded
  split
  · exact fields_emit h
  · exact h

theorem Fields.owe {st : Stepping} {k : EffectKind} {o : Owe} (h : Fields a st) : Fields a (owe st k o) := by
  rw [owe_eq]; exact h

theorem Fields.mootOwed {st : Stepping} {m : Owed → Bool} {by_ : Core.Withdrawal} (h : Fields a st) :
    Fields a (mootOwed st m by_) := by
  rw [mootOwed_eq]; exact h

/-- A task's leaving of its place (`leftFrom`, LEGION 2026-12-19 04:37:14Z) moots starts owed to it there and writes
nothing `Fields` reads. -/
theorem Fields.leftFrom {st : Stepping} {t : Task} {d : Int64} (h : Fields a st) : Fields a (leftFrom st t d) := by
  unfold Workflow.leftFrom
  split
  · exact Fields.mootOwed h
  · exact h

theorem Fields.forgetRunningAgent {st : Stepping} {task : String} (h : Fields a st) :
    Fields a (forgetRunningAgent st task) := by
  obtain ⟨ra, hr⟩ := forgetRunningAgent_eq st task
  rw [hr]; exact h

theorem Fields.rememberRunningAgent {st : Stepping} {t : Task} {step : LineStep} {claim : String}
    (h : Fields a st) : Fields a (rememberRunningAgent st t step claim) := by
  obtain ⟨ra, hr⟩ := rememberRunningAgent_eq st t step claim
  rw [hr]; exact h

theorem Fields.rememberHeldRetroAgent {st : Stepping} {task : String} (h : Fields a st) :
    Fields a (rememberHeldRetroAgent st task) := by
  obtain ⟨ra, hr⟩ := rememberHeldRetroAgent_eq st task
  rw [hr]; exact h

theorem Fields.mootAgentTask {st : Stepping} {task : String} {by_ : Core.Withdrawal} (h : Fields a st) :
    Fields a (mootAgentTask st task by_) := by
  obtain ⟨ws, L, m, hr⟩ := mootAgentTask_eq st task by_
  rw [hr]; exact h

theorem Fields.removeAgentWait {st : Stepping} {i : Nat} (h : Fields a st) : Fields a (removeAgentWait st i) := h

theorem Fields.mootAgentWait {st : Stepping} {i : Nat} {by_ : Core.Withdrawal} (h : Fields a st) :
    Fields a (mootAgentWait st i by_) :=
  Fields.removeAgentWait (fields_emit h)

theorem Fields.markAgentWait {q : Stepping} {from_ : Nat} {id : String} {why : FailedInput} (h : Fields a q) :
    Fields a (markAgentWait q from_ id why) := by
  obtain ⟨ws, hw⟩ := markAgentWait_eq q from_ id why
  rw [hw]; exact h

theorem Fields.waitAgent {st : Stepping} {t : Task} {step : LineStep} {start : Owe} {since : Core.Time}
    (h : Fields a st) : Fields a (waitAgent st t step start since) := by
  fields_unfold [Workflow.waitAgent]
  repeat' fields_step

theorem Fields.holdRetro {st : Stepping} {ti : Nat} {t : Task} {hold : RetroHold} {n : Notice} (h : Fields a st) :
    Fields a (holdRetro st ti t hold n) := by
  fields_unfold [Workflow.holdRetro]
  repeat' fields_step

theorem Fields.awaitChildren {st : Stepping} {ti : Nat} {t : Task} {mb : Bool} {c : Handoff} {reason : String}
    {n : Notice} (h : Fields a st) : Fields a (awaitChildren st ti t mb c reason n) := by
  fields_unfold [Workflow.awaitChildren]
  repeat' fields_step

theorem Fields.holdsStart {st : Stepping} {t : Task} {mb : Bool} {c : Handoff} {reason : String} {n : Notice}
    (h : Fields a st) : Fields a (holdsStart st t mb c reason n).2 := by
  show FieldsP a _
  fields_unfold [Workflow.holdsStart]
  repeat' fields_step

/-- The clear of the round a rejoin enters (`clearRejoinedRound`, LEGION 2026-12-19 11:30:16Z) writes the rows and the
linked pull requests alone, which `Fields` does not read. -/
theorem Fields.clearRejoinedRound {st : Stepping} {t : Task} {place : Int64} {step : LineStep} (h : Fields a st) :
    Fields a (clearRejoinedRound st t place step) := by
  rw [clearRejoinedRound_eq]
  exact h

theorem Fields.waitVerifying {st : Stepping} {ti : Nat} (h : Fields a st) : Fields a (waitVerifying st ti) := by
  fields_unfold [Workflow.waitVerifying]
  repeat' fields_step

theorem Fields.rejoinAttester {st : Stepping} {ti : Nat} {c : Bool} (h : Fields a st) :
    Fields a (rejoinAttester st ti c) := by
  fields_unfold [Workflow.rejoinAttester]
  repeat' fields_step

theorem Fields.takeMerge {st : Stepping} {t : Task} {line : LineStep} {claim : String} {n : Notice}
    (h : Fields a st) : Fields a (takeMerge st t line claim n) := by
  fields_unfold [Workflow.takeMerge]
  repeat' fields_step

theorem Fields.enterReady {st : Stepping} {t : Task} {step : LineStep} {claim reason : String} {mb fromAgent : Bool}
    {c : Handoff} {n : Notice} {failed : FailedInput} (h : Fields a st) :
    Fields a (enterReady st t step claim mb c reason n fromAgent failed) := by
  fields_unfold [Workflow.enterReady]
  repeat' fields_step

/-- A write of the tasks alone, which `Fields` does not read. -/
theorem fields_tasks {x : Stepping} {tasks : List Task} (h : Fields a x) : Fields a { x with s.tasks := tasks } := h

/-! ## An entry of a task that owes no rerun

Since S3 an entry at a merge with stale steps runs the first of them again and tells the merger (`afterEntry`,
`tellMerger`), which writes the merger's told mark of the pull request, a field `Fields` reads. `afterEntry` reads the
stale steps of the task `enter` re-reads by its id (`enterRest`), so an entry keeps `Fields` where that task owes no
rerun. The settle's last pass enters each task it returns so: `returnInput` writes it with `reruns := []` at the index
its id finds (`returnedInput`). -/

/-- Of a task that owes no rerun, what follows its entry changes nothing. -/
theorem Fields.afterEntry {st : Stepping} {t : Task} {step : LineStep} (h : Fields a st) (hr : t.reruns = []) :
    Fields a (afterEntry st t step) := by
  have hne : (step.phase == Merging && !t.reruns.isEmpty) = false := by simp [hr]
  rw [afterEntry_of_ne hne]
  exact h

/-- The work of an entry after its holds (`enterRest`), of a task that owes no rerun. -/
theorem Fields.enterRest {st : Stepping} {t : Task} {mb : Bool} {c : Handoff} {reason : String} {n : Notice}
    (h : Fields a st) (hr : t.reruns = []) : Fields a (enterRest st t mb c reason n) := by
  fields_unfold [Workflow.enterRest]
  -- `afterEntry`'s step (`Fields.afterEntry`) leaves the task's no-rerun fact as a goal, which `fields_step` must not
  -- take: it would name a lemma for `List.nil`.
  repeat' (first | exact hr | fields_step)

/-- A task written at the index its id finds, then found again by that id, is the one written (or the default, where
the list is empty): it owes no rerun where the task written owes none. -/
theorem reruns_reread {l : List Task} {x : String} {u : Task} (hu : u.id = x) (hr : u.reruns = []) :
    ((l.set (taskIndex l x).1 u).getD (taskIndex (l.set (taskIndex l x).1 u) x).1 default).reruns = [] := by
  have hi : (taskIndex (l.set (taskIndex l x).1 u) x).1 = (taskIndex l x).1 := taskIndex_replace_first l x u hu
  rw [hi]
  by_cases hlt : (taskIndex l x).1 < l.length
  · rw [SettleFrame.getD_set_self hlt]
    exact hr
  · have hle : (l.set (taskIndex l x).1 u).length ≤ (taskIndex l x).1 := by rw [List.length_set]; omega
    rw [List.getD_eq_getElem?_getD, List.getElem?_eq_none hle]
    rfl

/-- Where `holdsStart` holds nothing, the task of `t`'s id it leaves owes no rerun, where `t` and the task of its id
before owe none: it is that task, or `t` with its told retro holds cleared. -/
theorem reruns_holdsStart {st : Stepping} {t : Task} {mb : Bool} {c : Handoff} {reason : String} {n : Notice}
    (hh : ¬ (holdsStart st t mb c reason n).1 = true)
    (hr : (st.s.tasks.getD (taskIndex st.s.tasks t.id).1 default).reruns = []) (ht : t.reruns = []) :
    ((holdsStart st t mb c reason n).2.s.tasks.getD (taskIndex (holdsStart st t mb c reason n).2.s.tasks t.id).1
      default).reruns = [] := by
  cases hro : (retroHoldOf st.s t).2
  · cases hch : childrenHold st t n.phase
    · rw [holdsStart_none rfl hro hch]
      dsimp only
      split
      · exact reruns_reread (l := st.s.tasks) (x := t.id) (u := { t with retroHeldTold := [] }) rfl ht
      · exact hr
    · rw [holdsStart_children rfl hro hch] at hh
      exact absurd rfl hh
  · rw [holdsStart_retro rfl hro] at hh
    exact absurd rfl hh

/-- A move's entry (`enter`) keeps `Fields` where the task it enters, and the task of its id it re-reads, owe no
rerun. Restated for S3 (old form: no hypothesis on the reruns): an entry at a merge with stale steps tells the merger,
which writes the merger's told mark. -/
theorem Fields.enter {st : Stepping} {t : Task} {mb : Bool} {c : Handoff} {reason : String} {n : Notice}
    (h : Fields a st) (hr : (st.s.tasks.getD (taskIndex st.s.tasks t.id).1 default).reruns = [])
    (ht : t.reruns = []) : Fields a (enter st t mb c reason n) := by
  rw [enter_eq]
  dsimp only
  split
  · exact Fields.rememberHeldRetroAgent (Fields.holdsStart (Fields.forgetRunningAgent h))
  · rename_i hh
    refine Fields.enterRest (Fields.holdsStart (Fields.forgetRunningAgent h)) ?_
    refine reruns_holdsStart hh ?_ ht
    rw [SettleFrame.forgetRunningAgent_tasks]
    exact hr

/-- The input `returnInput` writes (`returnedInput`, `reruns := []`) at the index its id finds owes no rerun, and is the
task of its id found again. -/
theorem reruns_returned (st q : Stepping) (id : String) (hq : q.s.tasks = st.s.tasks) :
    ((putTask q.s.tasks (taskIndex st.s.tasks id).1 (returnedInput st.s id)).getD
      (taskIndex (putTask q.s.tasks (taskIndex st.s.tasks id).1 (returnedInput st.s id))
        (returnedInput st.s id).id).1 default).reruns = [] := by
  have hidx : (taskIndex st.s.tasks id).1 = (taskIndex st.s.tasks (returnedInput st.s id).id).1 :=
    (Rows.taskIndex_getD_self st.s.tasks id).symm
  rw [hq, hidx]
  exact reruns_reread (l := st.s.tasks) (x := (returnedInput st.s id).id) (u := returnedInput st.s id) rfl rfl

theorem Fields.returnMoved {st : Stepping} {id : String} {why : FailedInput} (h : Fields a st) :
    Fields a (returnMoved st id why) := by
  unfold Workflow.returnMoved
  dsimp only
  exact Fields.markAgentWait (fields_mk (Fields.enter (fields_tasks (Fields.leftFrom h))
    (reruns_returned st _ id (SettleFrame.same_leftFrom _ _ _).1) rfl))

theorem Fields.readForward {st : Stepping} {t : Task} {head : String} (h : Fields a st) :
    Fields a (readForward st t head) :=
  readForward_of (P := Fields a) h (fun _ _ => fields_emit h) t head

theorem Fields.lackingStep {s0 : State} {t : Task} {p : Stepping} (h : Fields a p) :
    Fields a (lackingStep s0 t p) := by
  fields_unfold [Workflow.lackingStep]
  repeat' fields_step

theorem Fields.returnLacking {st : Stepping} (h : Fields a st) : Fields a (returnLacking st) := by
  rw [returnLacking_eq]
  repeat' fields_step

/-! ## `returnLacking`, the settle's last pass -/

/-- **What the settle's last pass keeps.** `returnLacking` writes neither Evidence, Attests, Lingers, Beneath, Resting,
OpenChildren nor Generation, and every task and place that held a run still holds one: it steps by `returnInput`
(an `enter`, whose runs change only by `putRun` and `awaitChildren`'s `beforeWait` mark) and by `rejoinAttester`. -/
theorem returnLacking_keeps (st : Stepping) :
    let out := returnLacking st
    out.s.evidence = st.s.evidence ∧ out.s.attests = st.s.attests ∧ out.s.lingers = st.s.lingers ∧
      out.s.beneath = st.s.beneath ∧ out.s.resting = st.s.resting ∧ out.s.openChildren = st.s.openChildren ∧
      out.s.generation = st.s.generation ∧
      (∀ id p, (latestRunAt st.s.runs id p).2 = true → (latestRunAt out.s.runs id p).2 = true) := by
  intro out
  obtain ⟨h1, h2, h3, h4, h5, h6, h7, -, -, -, h11⟩ := Fields.returnLacking (Fields.refl st)
  exact ⟨h3, h1, h2, h4, h5, h6, h7, h11⟩

/-! ## What `holdsStart` and `enterReady` write of the tasks at a release -/

/-- Where no hold stands, `holdsStart` holds nothing, and at most resets the record of the holds told
(`ProgressSettle.holdsStart_free`). -/
theorem holdsStart_free (st : Stepping) (t : Task) (mb : Bool) (c : Handoff) (reason : String) (n : Notice)
    (hb : st.s.beneath = []) (hr : st.s.resting = []) (hc : st.s.openChildren = []) :
    (holdsStart st t mb c reason n).1 = false ∧
      ((holdsStart st t mb c reason n).2 = st ∨
        (holdsStart st t mb c reason n).2 =
          { st with s.tasks := putTask st.s.tasks (taskIndex st.s.tasks t.id).1 { t with retroHeldTold := [] } }) := by
  have hrh : retroHoldOf st.s t = (default, false) := by
    unfold retroHoldOf
    simp [hb, hr, hc]
  have hch : childrenHold st t n.phase = false := by
    unfold childrenHold
    simp [hc]
  unfold holdsStart
  simp only [Id.run, hrh, hch, Bool.false_eq_true, ↓reduceIte]
  split
  · exact ⟨rfl, Or.inr rfl⟩
  · exact ⟨rfl, Or.inl rfl⟩

theorem takeMerge_tasks (Y : Stepping) (t : Task) (step : LineStep) (claim : String) (n : Notice) :
    (takeMerge Y t step claim n).s.tasks =
      putTask Y.s.tasks (taskIndex Y.s.tasks t.id).1 { t with state := TaskVerifying } := by
  unfold takeMerge
  dsimp only [Id.run, pure, bind]
  generalize entryRun Y.s.runs t.id t.«at» step.role = er
  obtain ⟨entry, ran⟩ := er
  generalize taskIndex Y.s.tasks t.id = p
  obtain ⟨ti, ok⟩ := p
  dsimp only
  rw [(SettleFrame.same_emit _ _).1, (SettleFrame.same_tellEnded _ _).1]

theorem same_tasks {x y : Stepping} (h : SettleFrame.Same x y) : y.s.tasks = x.s.tasks := h.1

theorem takeMerge_tasks_of {st Y : Stepping} (t : Task) (step : LineStep) (claim : String) (n : Notice)
    (h : Y.s.tasks = st.s.tasks) :
    (takeMerge Y t step claim n).s.tasks =
      putTask st.s.tasks (taskIndex st.s.tasks t.id).1 { t with state := TaskVerifying } := by
  rw [takeMerge_tasks, h]

theorem phase_of_take {p : Phase} {b : Bool} (h : (p == Merging && b) = true) : p = Merging := by
  simp only [Bool.and_eq_true, beq_iff_eq] at h
  exact h.1

set_option backward.split false in
/-- An entry from a held start (`fromAgent`) writes the task only at a merge the step takes (`takeMerge`): verifying,
at the index of its id. -/
theorem enterReady_agent_tasks (st : Stepping) (t : Task) (step : LineStep) (claim reason : String) (mb : Bool)
    (c : Handoff) (n : Notice) (failed : FailedInput) :
    (enterReady st t step claim mb c reason n true failed).s.tasks = st.s.tasks ∨
      (step.phase = Merging ∧ (enterReady st t step claim mb c reason n true failed).s.tasks =
        putTask st.s.tasks (taskIndex st.s.tasks t.id).1 { t with state := TaskVerifying }) := by
  unfold enterReady
  dsimp only [Id.run, pure, bind]
  simp only [Bool.not_true, Bool.false_eq_true, ↓reduceIte]
  repeat' split
  all_goals first
    | (refine Or.inl (same_tasks ?_)
       repeat' same_step
       try with_reducible exact SettleFrame.Same.refl _
       done)
    | (refine Or.inr ⟨phase_of_take (by assumption), takeMerge_tasks_of _ _ _ _ (same_tasks ?_)⟩
       repeat' same_step
       try with_reducible exact SettleFrame.Same.refl _
       done)

/-- A held start that may start: its task is found by its id and runs (`ProgressAvailable.ready_running`). -/
theorem ready_running {s : State} {i : Nat} (h : agentWaitReady s i = true) :
    (taskIndex s.tasks (s.agentWaiters.getD i default).task).2 = true ∧
      (s.tasks.getD (taskIndex s.tasks (s.agentWaiters.getD i default).task).1 default).state = TaskRunning := by
  unfold agentWaitReady at h
  simp only [Id.run] at h
  by_cases hc : (!(taskIndex s.tasks (s.agentWaiters.getD i default).task).2 ||
      (s.tasks.getD (taskIndex s.tasks (s.agentWaiters.getD i default).task).1 default).state != TaskRunning ||
      (s.agentWaiters.getD i default).childrenHeld ||
      (s.tasks.getD (taskIndex s.tasks (s.agentWaiters.getD i default).task).1 default).agentHeldByChildren) = true
  · simp only [hc, ↓reduceIte] at h
    exact absurd h (by decide)
  · simp only [Bool.or_eq_true, Bool.not_eq_true', bne_iff_ne, ne_eq, not_or, Decidable.not_not,
      Bool.not_eq_true] at hc
    exact ⟨by simpa using hc.1.1.1, hc.1.1.2⟩

/-! ## The release of a held start (`Step.lean:792-807`) -/

/-- The task `y` is `x` released from its wait for its agent: `x` ran waiting for its agent, and `y` runs waiting for
nothing, or (its merge taken, `takeMerge`) is verifying; its retro notices may be cleared (`holdsStart`). -/
def Released (x y : Task) : Prop :=
  x.state = TaskRunning ∧ x.wait = WaitAgent ∧
    ((∃ r, y = { x with wait := "", retroHeldTold := r }) ∨
     (∃ r, y = { x with wait := "", retroHeldTold := r, state := TaskVerifying } ∧ phaseAt x = Merging))

/-- The held start at index `i`. -/
abbrev heldW (st : Stepping) (i : Nat) : AgentWaiter := st.s.agentWaiters.getD i default

/-- The index of the task it holds. -/
abbrev heldIdx (st : Stepping) (i : Nat) : Nat := (taskIndex st.s.tasks (heldW st i).task).1

/-- The task it holds. -/
abbrev heldT (st : Stepping) (i : Nat) : Task := st.s.tasks.getD (heldIdx st i) default

/-- The release's first writes (`Step.lean:795-800`): the start's close, its wait withdrawn, its task's wait ended. -/
def released (st : Stepping) (i : Nat) : Stepping :=
  let st1 := removeAgentWait (emit st { (default : Effect) with
    kind := EffectClose
    close := { kind := "start", subject := agentWaitSubject st.s.issue (heldW st i), episode := (heldW st i).episode,
               outcome := Core.Started } }).2 i
  { st1 with s.tasks := putTask st1.s.tasks (heldIdx st i) { heldT st i with wait := "" } }

/-- The hold's read of the released start (`Step.lean:801`). -/
abbrev heldHold (st : Stepping) (i : Nat) : Bool × Stepping :=
  holdsStart (released st i) { heldT st i with wait := "" } (heldW st i).start.movedBack (heldW st i).start.report
    (heldW st i).start.reason default

/-- The release where a hold holds the start (`Step.lean:803-805`). -/
abbrev releaseHeld (st : Stepping) (i : Nat) : Stepping :=
  rememberHeldRetroAgent (heldHold st i).2 { heldT st i with wait := "" }.id

/-- The release where nothing holds it: its entry from the wait (`Step.lean:806-807`). -/
abbrev releaseFree (st : Stepping) (i : Nat) : Stepping :=
  enterReady (heldHold st i).2 ((heldHold st i).2.s.tasks.getD (heldIdx st i) default)
    (stepAt (heldT st i) (heldT st i).«at»).1 (heldW st i).claim (heldW st i).start.movedBack
    (heldW st i).start.report (heldW st i).start.reason default true (heldW st i).start.failed

theorem Fields.released {st : Stepping} {i : Nat} (h : Fields a st) : Fields a (released st i) := by
  unfold Close.released
  exact fields_update (Fields.removeAgentWait (fields_emit h))

theorem Fields.releaseFree {st : Stepping} {i : Nat} (h : Fields a st) : Fields a (releaseFree st i) :=
  Fields.enterReady (Fields.holdsStart (Fields.released h))

theorem Fields.releaseHeld {st : Stepping} {i : Nat} (h : Fields a st) : Fields a (releaseHeld st i) :=
  Fields.rememberHeldRetroAgent (Fields.holdsStart (Fields.released h))

/-! ## The rows a release writes: the released task's alone -/

theorem rowOf_agentRows (rows : List Row) (t : Task) (step : LineStep) {x : String} (hx : t.id ≠ x) (p : Int64)
    (r : String) : rowOf (agentRows rows t step) x p r = rowOf rows x p r := by
  unfold agentRows
  split
  · rename_i h
    simp only [Bool.and_eq_true] at h
    have hk := (rowOf_key h.1.1.2).1
    exact SettleAttest.rowOf_putRow_ne (by show (rowOf rows t.id t.«at» step.role).1.task ≠ x; rw [hk]; exact hx) p r
  · rfl

theorem rows_remember (q : Stepping) (t : Task) (step : LineStep) (claim : String) :
    (rememberRunningAgent q t step claim).s.rows = q.s.rows := by
  obtain ⟨ra, h⟩ := rememberRunningAgent_eq q t step claim
  rw [h]

theorem rows_takeMerge (Y : Stepping) (t : Task) (step : LineStep) (claim : String) (n : Notice) :
    (takeMerge Y t step claim n).s.rows = Y.s.rows := by
  unfold takeMerge
  dsimp only [Id.run, pure, bind]
  generalize entryRun Y.s.runs t.id t.«at» step.role = er
  obtain ⟨entry, ran⟩ := er
  generalize taskIndex Y.s.tasks t.id = p
  obtain ⟨ti, ok⟩ := p
  dsimp only
  rw [show ∀ (q : Stepping) (e : Effect), (emit q e).2.s.rows = q.s.rows from fun _ _ => rfl,
    SettleAttest.rows_tellEnded]

/-- An entry from a held start (`fromAgent`) writes at most the row of its own task: a reviewer's decision no person
made is cleared (`agentRows`). -/
theorem rowOf_enterReady_agent (st : Stepping) (t : Task) (step : LineStep) (claim reason : String) (mb : Bool)
    (c : Handoff) (n : Notice) (failed : FailedInput) {x : String} (hx : t.id ≠ x) (p : Int64) (r : String) :
    rowOf (enterReady st t step claim mb c reason n true failed).s.rows x p r = rowOf st.s.rows x p r := by
  have key : ∀ q : Stepping, q.s.rows = agentRows st.s.rows t step → rowOf q.s.rows x p r = rowOf st.s.rows x p r :=
    fun q hq => by rw [hq]; exact rowOf_agentRows _ _ _ hx p r
  have hemit : ∀ (q : Stepping) (e : Effect), (emit q e).2.s.rows = q.s.rows := fun _ _ => rfl
  cases ht : (step.phase == Merging && takesMergeNow st.s t)
  · cases hmb : (step.phase == Merging && t.pullState == PullRequestMerged && t.pullMergedIntoIssueBase)
    · rw [enterReady_agent_owe st t step claim mb c reason n failed ht hmb]
      dsimp only
      apply key
      split
      · rw [hemit, SettleAttest.rows_tellEnded, rows_remember]
      · rw [SettleAttest.rows_tellEnded, rows_remember]
    · rw [enterReady_agent_mergedBase st t step claim mb c reason n failed ht hmb]
      apply key
      rw [SettleAttest.rows_tellEnded]
  · rw [enterReady_agent_take st t step claim mb c reason n failed ht]
    apply key
    rw [rows_takeMerge]

/-- Where no tree hold stands, a release writes only the task its held start names, at the index of its id: released
from its wait, and verifying where the entry takes a merge; and only the rows of that task. -/
theorem releaseFree_tasks {st : Stepping} {i : Nat} (hb : st.s.beneath = []) (hr : st.s.resting = [])
    (hc : st.s.openChildren = []) (hf : (taskIndex st.s.tasks (heldW st i).task).2 = true) :
    ∃ Z, (releaseFree st i).s.tasks = st.s.tasks.set (heldIdx st i) Z ∧
      ((∃ r, Z = { heldT st i with wait := "", retroHeldTold := r }) ∨
       (∃ r, Z = { heldT st i with wait := "", retroHeldTold := r, state := TaskVerifying } ∧
         phaseAt (heldT st i) = Merging)) ∧
      ∀ x, (heldT st i).id ≠ x → ∀ p r, rowOf (releaseFree st i).s.rows x p r = rowOf st.s.rows x p r := by
  have hid : (heldT st i).id = (heldW st i).task := SettleFrame.taskIndex_found hf
  have hj : heldIdx st i < st.s.tasks.length := SettleFrame.taskIndex_bound hf
  have hRt : (released st i).s.tasks = st.s.tasks.set (heldIdx st i) { heldT st i with wait := "" } := rfl
  have hRids : (released st i).s.tasks.map (·.id) = st.s.tasks.map (·.id) := by
    rw [hRt]; exact SettleFrame.map_id_set rfl
  obtain ⟨-, hH⟩ := holdsStart_free (released st i) { heldT st i with wait := "" } (heldW st i).start.movedBack
    (heldW st i).start.report (heldW st i).start.reason default hb hr hc
  have hHr : (heldHold st i).2.s.rows = st.s.rows := by
    rcases hH with h | h <;> rw [h] <;> rfl
  obtain ⟨r, hHt⟩ : ∃ r, (heldHold st i).2.s.tasks =
      st.s.tasks.set (heldIdx st i) { heldT st i with wait := "", retroHeldTold := r } := by
    rcases hH with h | h
    · exact ⟨(heldT st i).retroHeldTold, by rw [h]; rfl⟩
    · refine ⟨[], ?_⟩
      rw [h]
      show putTask (released st i).s.tasks (taskIndex (released st i).s.tasks (heldT st i).id).1
        { { heldT st i with wait := "" } with retroHeldTold := [] } = _
      rw [taskIndex_of_ids _ hRids, hid, hRt]
      exact List.set_set ..
  have hHg : (heldHold st i).2.s.tasks.getD (heldIdx st i) default =
      { heldT st i with wait := "", retroHeldTold := r } := by
    rw [hHt]; exact SettleFrame.getD_set_self hj
  have hHids : (heldHold st i).2.s.tasks.map (·.id) = st.s.tasks.map (·.id) := by
    rw [hHt]; exact SettleFrame.map_id_set rfl
  have hrows : ∀ x, (heldT st i).id ≠ x → ∀ p r, rowOf (releaseFree st i).s.rows x p r = rowOf st.s.rows x p r := by
    intro x hx p r'
    show rowOf (enterReady (heldHold st i).2 ((heldHold st i).2.s.tasks.getD (heldIdx st i) default) _ _ _ _ _ _
      true _).s.rows x p r' = _
    rw [rowOf_enterReady_agent _ _ _ _ _ _ _ _ _ (by rw [hHg]; exact hx), hHr]
  rcases enterReady_agent_tasks (heldHold st i).2 ((heldHold st i).2.s.tasks.getD (heldIdx st i) default)
      (stepAt (heldT st i) (heldT st i).«at»).1 (heldW st i).claim (heldW st i).start.reason
      (heldW st i).start.movedBack (heldW st i).start.report default (heldW st i).start.failed with h | ⟨hph, h⟩
  · exact ⟨_, h.trans hHt, Or.inl ⟨r, rfl⟩, hrows⟩
  · refine ⟨{ heldT st i with wait := "", retroHeldTold := r, state := TaskVerifying }, h.trans ?_,
      Or.inr ⟨r, rfl, hph⟩, hrows⟩
    rw [hHg]
    show putTask (heldHold st i).2.s.tasks (taskIndex (heldHold st i).2.s.tasks (heldT st i).id).1 _ = _
    rw [taskIndex_of_ids _ hHids, show taskIndex st.s.tasks (heldT st i).id = taskIndex st.s.tasks (heldW st i).task
      by rw [hid], hHt]
    show List.set _ _ _ = _
    rw [List.set_set]

/-- A loop over steppings keeps a property of the stepping that each pass keeps. -/
theorem forIn_fst_keeps {α β : Type} (P : Stepping → Prop) {l : List α} {init : Stepping × β}
    {f : α → Stepping × β → Id (ForInStep (Stepping × β))} (h0 : P init.1)
    (hf : ∀ x ∈ l, ∀ b : Stepping × β, P b.1 → P (Id.run (f x b)).value.1) :
    P (Id.run (forIn l init f)).1 := by
  induction l generalizing init with
  | nil => exact h0
  | cons x l ih =>
    rw [List.forIn_cons]
    have h1 := hf x List.mem_cons_self init h0
    generalize f x init = m at h1 ⊢
    cases m with
    | yield y => exact ih h1 fun b hb => hf b (List.mem_cons_of_mem _ hb)
    | done y => exact h1

/-! ## The loops: the withdrawal of stale held starts, then the start passes -/

/-- What the loops keep from the stepping `st0` they start from: the fields and runs (`Fields`), the tasks' ids, each
task as it was or released from its wait for its agent, and the rows of every id no task of `st0` bears that runs and
waits for its agent or, since S3, stands idle at its merge with a stale step to run again (`MergeRerunAt`), whose held
start at that step's place the pass starts there (`rerunWaits`). -/
def Inv2 (st0 b : Stepping) : Prop :=
  Fields st0 b ∧ b.s.tasks.map (·.id) = st0.s.tasks.map (·.id) ∧
    (∀ k, b.s.tasks.getD k default = st0.s.tasks.getD k default ∨
      Released (st0.s.tasks.getD k default) (b.s.tasks.getD k default)) ∧
    ∀ x, (∀ u ∈ st0.s.tasks, u.id = x → ¬ (u.state = TaskRunning ∧ u.wait = WaitAgent) ∧ ∀ p, ¬ MergeRerunAt u p) →
      ∀ p r, rowOf b.s.rows x p r = rowOf st0.s.rows x p r

theorem Inv2.refl (st0 : Stepping) : Inv2 st0 st0 :=
  ⟨Fields.refl st0, rfl, fun _ => Or.inl rfl, fun _ _ _ _ => rfl⟩

theorem wait_ne : WaitAgent ≠ "" := by decide

/-- A task the start pass starts a stale step of at `p` (`rerunWaits`) stands idle at its merge with that step first. -/
theorem mergeRerunAt_of_rerunWaits {t : Task} {p : Int64} (h : rerunWaits t p = true) : MergeRerunAt t p := by
  unfold rerunWaits at h
  simp only [Bool.and_eq_true, beq_iff_eq] at h
  exact ⟨⟨h.1.1.1, h.1.1.2⟩, h.1.2, h.2⟩

theorem rerunWaits_of_mergeRerunAt {t : Task} {p : Int64} (h : MergeRerunAt t p) : rerunWaits t p = true := by
  obtain ⟨⟨h1, h2⟩, h3, h4⟩ := h
  unfold rerunWaits
  simp only [Bool.and_eq_true, beq_iff_eq]
  exact ⟨⟨⟨h1, h2⟩, h3⟩, h4⟩

/-- The release of a held start that is no stale step's (`rerunWaits` false): its task waits for its agent, so it is
the task `st0` held there, and the release writes it `Released` and the rows of its id alone. -/
theorem inv2_releaseFree {st0 st : Stepping} {i : Nat} (hb : st0.s.beneath = []) (hr : st0.s.resting = [])
    (hc : st0.s.openChildren = []) (h : Inv2 st0 st) (hv : invalidAgentWait st.s (heldW st i) = "")
    (hre : agentWaitReady st.s i = true) (hrr : rerunWaits (heldT st i) (heldW st i).place = false) :
    Inv2 st0 (releaseFree st i) := by
  obtain ⟨hF, hI, hT, hR⟩ := h
  obtain ⟨-, hf, hw⟩ := invalidAgentWait_keeps hv
  have hwait : (heldT st i).wait = WaitAgent := by
    rcases hw with ⟨hw, -⟩ | ⟨h1, h2, h3, h4⟩
    · exact hw
    · exact absurd ((rerunWaits_of_mergeRerunAt ⟨⟨h1, h2⟩, h3, h4⟩).symm.trans hrr) (by decide)
  obtain ⟨-, hrun⟩ := ready_running hre
  have hj : heldIdx st i < st.s.tasks.length := SettleFrame.taskIndex_bound hf
  have hx : heldT st i = st0.s.tasks.getD (heldIdx st i) default := by
    rcases hT (heldIdx st i) with hx | ⟨-, -, ⟨r, hy⟩ | ⟨r, hy, -⟩⟩
    · exact hx
    · have h1 : (st.s.tasks.getD (heldIdx st i) default).wait = "" := by rw [hy]
      exact absurd (hwait.symm.trans h1) wait_ne
    · have h1 : (st.s.tasks.getD (heldIdx st i) default).wait = "" := by rw [hy]
      exact absurd (hwait.symm.trans h1) wait_ne
  have hb' : st.s.beneath = [] := hF.2.2.2.1.trans hb
  have hr' : st.s.resting = [] := hF.2.2.2.2.1.trans hr
  have hc' : st.s.openChildren = [] := hF.2.2.2.2.2.1.trans hc
  obtain ⟨Z, hZ, hZc, hrows⟩ := releaseFree_tasks (i := i) hb' hr' hc' hf
  have hZid : (st.s.tasks.getD (heldIdx st i) default).id = Z.id := by
    rcases hZc with ⟨r, rfl⟩ | ⟨r, rfl, -⟩ <;> rfl
  refine ⟨hF.trans (Fields.releaseFree (Fields.refl st)), ?_, fun k => ?_, fun x hxu p r => ?_⟩
  · rw [hZ, SettleFrame.map_id_set hZid, hI]
  · rw [hZ]
    by_cases hk : k = heldIdx st i
    · subst hk
      rw [SettleFrame.getD_set_self hj]
      refine Or.inr ⟨hx ▸ hrun, hx ▸ hwait, ?_⟩
      rw [← hx]
      exact hZc
    · rw [SettleFrame.getD_set_ne hk]
      exact hT k
  · have hj0 : heldIdx st i < st0.s.tasks.length := by
      have := congrArg List.length hI
      simp only [List.length_map] at this
      rw [← this]; exact hj
    have hne : (heldT st i).id ≠ x := by
      intro he
      refine (hxu _ (Rows.getD_mem hj0) (by rw [← hx]; exact he)).1 ⟨?_, ?_⟩
      · rw [← hx]; exact hrun
      · rw [← hx]; exact hwait
    rw [hrows x hne p r]
    exact hR x hxu p r

/-- S3 (LEGION 2026-12-17 23:31Z, point 3): the start of a stale step's held start at its own place (`rerunWaits`)
enters that place on the task as it stood there and keeps every task, so it writes the fields `Fields` keeps as the
entry does, and of the rows those of the task's id alone. That task stands idle at its merge with that step first, or
was released from its wait for its agent: either way `Inv2`'s rows clause does not read its id. -/
theorem inv2_rerun {st0 st X : Stepping} {i : Nat} (h : Inv2 st0 st) (hF : Fields st X)
    (ht : X.s.tasks = st.s.tasks) (hrw : X.s.rows = st.s.rows) (hv : invalidAgentWait st.s (heldW st i) = "")
    (hrr : rerunWaits (heldT st i) (heldW st i).place = true) (p : Int64) (step : LineStep) (claim reason : String)
    (mb : Bool) (c : Handoff) (n : Notice) (failed : FailedInput) :
    Inv2 st0 { enterReady X { heldT st i with «at» := p } step claim mb c reason n true failed with
      s.tasks := X.s.tasks } := by
  obtain ⟨hF0, hI, hT, hR⟩ := h
  refine ⟨hF0.trans (fields_tasks (Fields.enterReady hF)), ?_, fun k => ?_, fun x hxu p' r => ?_⟩
  · show X.s.tasks.map (·.id) = _
    rw [ht]; exact hI
  · show X.s.tasks.getD k default = _ ∨ Released _ (X.s.tasks.getD k default)
    rw [ht]; exact hT k
  · have hf := (invalidAgentWait_keeps hv).2.1
    have hj : heldIdx st i < st.s.tasks.length := SettleFrame.taskIndex_bound hf
    have hj0 : heldIdx st i < st0.s.tasks.length := by
      have := congrArg List.length hI
      simp only [List.length_map] at this
      rw [← this]; exact hj
    have hne : ({ heldT st i with «at» := p } : Task).id ≠ x := by
      intro he
      rcases hT (heldIdx st i) with hx | ⟨hrun, hwa, hy⟩
      · refine (hxu _ (Rows.getD_mem hj0) (by rw [← hx]; exact he)).2 (heldW st i).place ?_
        rw [← hx]
        exact mergeRerunAt_of_rerunWaits hrr
      · have hid : (st.s.tasks.getD (heldIdx st i) default).id = (st0.s.tasks.getD (heldIdx st i) default).id := by
          rcases hy with ⟨r, hy⟩ | ⟨r, hy, -⟩ <;> rw [hy]
        exact (hxu _ (Rows.getD_mem hj0) (hid.symm.trans he)).1 ⟨hrun, hwa⟩
    show rowOf (enterReady X { heldT st i with «at» := p } step claim mb c reason n true failed).s.rows x p' r = _
    rw [rowOf_enterReady_agent _ _ _ _ _ _ _ _ _ hne, hrw]
    exact hR x hxu p' r

/-- The first loop withdraws stale held starts only: no task changes. -/
theorem moot_loop {st0 : Stepping} (l : List AgentWaiter) (b0 : Stepping × Nat) (h0 : Inv2 st0 b0.1) :
    Inv2 st0 (Id.run (forIn l b0 fun _ b =>
      if ((b.1.s.agentWaiters.getD b.2 default).episode != 0) = true then
        if (invalidAgentWait b.1.s (b.1.s.agentWaiters.getD b.2 default) != "") = true then
          ForInStep.yield
            (mootAgentWait b.1 b.2 (invalidAgentWait b.1.s (b.1.s.agentWaiters.getD b.2 default)), b.2)
        else ForInStep.yield (b.1, b.2 + 1)
      else ForInStep.yield (b.1, b.2 + 1))).1 := by
  refine forIn_fst_keeps (Inv2 st0) h0 fun _ _ b hb => ?_
  split
  · split
    · exact ⟨Fields.mootAgentWait hb.1, hb.2.1, hb.2.2⟩
    · exact hb
  · exact hb

/-- One start pass (`startPass`) keeps `Inv2`: each held start it starts is a stale step's, started at its own place
with every task kept (`inv2_rerun`), or released (`inv2_releaseFree`); no hold holds one where no tree hold stands
(`holdsStart_free`). -/
theorem inv2_startPass {st0 : Stepping} (hb : st0.s.beneath = []) (hr : st0.s.resting = [])
    (hc : st0.s.openChildren = []) (g : Int64) (point : Option WorkPoint) {x : Stepping} (h : Inv2 st0 x) :
    Inv2 st0 (startPass x g point) := by
  unfold Workflow.startPass
  simp only [Id.run_bind, id_bind, id_pure, id_run]
  refine forIn_inv (fun b : Stepping × Nat => Inv2 st0 b.1) h ?_
  intro _ _ b hb0
  split
  · exact hb0
  · rename_i hg
    simp only [Bool.not_eq_true, Bool.or_eq_false_iff] at hg
    obtain ⟨⟨⟨⟨-, -⟩, h3⟩, -⟩, h5⟩ := hg
    have hv : invalidAgentWait b.1.s (heldW b.1 b.2) = "" := by simpa using h3
    have hre : agentWaitReady b.1.s b.2 = true := by simpa using h5
    split
    · rename_i hrr
      dsimp only [Id.run, ForInStep.value]
      refine inv2_rerun hb0 ?_ ?_ ?_ hv (by simpa [heldIdx, heldT, heldW] using hrr) _ _ _ _ _ _ _ _
      · exact Fields.removeAgentWait (fields_emit (Fields.refl _))
      · rfl
      · rfl
    · rename_i hrr
      have hb1 : (released b.1 b.2).s.beneath = [] := hb0.1.2.2.2.1.trans hb
      have hr1 : (released b.1 b.2).s.resting = [] := hb0.1.2.2.2.2.1.trans hr
      have hc1 : (released b.1 b.2).s.openChildren = [] := hb0.1.2.2.2.2.2.1.trans hc
      have hfree := (holdsStart_free (released b.1 b.2) { heldT b.1 b.2 with wait := "" }
        (heldW b.1 b.2).start.movedBack (heldW b.1 b.2).start.report (heldW b.1 b.2).start.reason default hb1 hr1
        hc1).1
      split
      · rename_i hh
        exact absurd (hfree.symm.trans hh) (by decide)
      · dsimp only [Id.run, ForInStep.value]
        exact inv2_releaseFree hb hr hc hb0 hv hre (by simpa [heldIdx, heldT, heldW] using hrr)

/-- The start passes (`startPasses`, LEGION 2026-12-19 11:23:24Z) keep `Inv2`, as each pass does. -/
theorem inv2_startPasses {st0 : Stepping} (hb : st0.s.beneath = []) (hr : st0.s.resting = [])
    (hc : st0.s.openChildren = []) (g : Int64) (point : Option WorkPoint) (n : Nat) {x : Stepping}
    (h : Inv2 st0 x) : Inv2 st0 (startPasses g point n x) :=
  StartPasses.startPasses_induct (P := Inv2 st0) g point (fun _ hy => inv2_startPass hb hr hc g point hy) n x h

/-- The first loop keeps the fields. -/
theorem moot_loop_fields {st0 : Stepping} (l : List AgentWaiter) (b0 : Stepping × Nat) (h0 : Fields st0 b0.1) :
    Fields st0 (Id.run (forIn l b0 fun _ b =>
      if ((b.1.s.agentWaiters.getD b.2 default).episode != 0) = true then
        if (invalidAgentWait b.1.s (b.1.s.agentWaiters.getD b.2 default) != "") = true then
          ForInStep.yield
            (mootAgentWait b.1 b.2 (invalidAgentWait b.1.s (b.1.s.agentWaiters.getD b.2 default)), b.2)
        else ForInStep.yield (b.1, b.2 + 1)
      else ForInStep.yield (b.1, b.2 + 1))).1 := by
  refine forIn_fst_keeps (Fields st0) h0 fun _ _ b hb => ?_
  split
  · split
    · exact Fields.mootAgentWait hb
    · exact hb
  · exact hb

/-- One start pass keeps the fields: each held start it starts is a stale step's, entered at its own place with
every task kept, or released, held by a hold or entered. -/
theorem Fields.startPass {st : Stepping} {g : Int64} {point : Option WorkPoint} (h : Fields a st) :
    Fields a (startPass st g point) := by
  unfold Workflow.startPass
  simp only [Id.run_bind, id_bind, id_pure, id_run]
  refine forIn_inv (fun b : Stepping × Nat => Fields a b.1) h ?_
  intro _ _ b hb
  split
  · exact hb
  · split
    · dsimp only [Id.run, ForInStep.value]
      exact fields_tasks (Fields.enterReady (Fields.removeAgentWait (fields_emit hb)))
    · split
      · dsimp only [Id.run, ForInStep.value]
        exact Fields.rememberHeldRetroAgent (Fields.holdsStart (st := _) hb)
      · dsimp only [Id.run, ForInStep.value]
        exact Fields.enterReady (Fields.holdsStart (st := _) hb)

/-- The start passes keep the fields, as each pass does. -/
theorem Fields.startPasses {st : Stepping} {g : Int64} {point : Option WorkPoint} {n : Nat} (h : Fields a st) :
    Fields a (startPasses g point n st) :=
  StartPasses.startPasses_induct (P := Fields a) g point (fun _ hy => Fields.startPass hy) n st h

theorem agentAvailable_inv (s : State) (at_ : Core.Time) (g : Int64) (hb : s.beneath = []) (hr : s.resting = [])
    (hc : s.openChildren = []) :
    ∃ st : Stepping, agentAvailable s at_ g none = (st.s, st.effects) ∧ Inv2 { s, effects := [], «at» := at_ } st := by
  have h0 := Inv2.refl { s, effects := [], «at» := at_ }
  have hstart := inv2_startPasses (st0 := { s, effects := [], «at» := at_ }) hb hr hc g none
  unfold agentAvailable
  dsimp only [Id.run, pure, bind]
  split
  · exact ⟨_, rfl, h0⟩
  · split
    · split
      · exact ⟨_, rfl, moot_loop _ _ h0⟩
      · exact ⟨_, rfl, hstart _ (moot_loop _ _ h0)⟩
    · split
      · exact ⟨_, rfl, h0⟩
      · exact ⟨_, rfl, hstart _ h0⟩

theorem agentAvailable_inv_fields (s : State) (at_ : Core.Time) (g : Int64) :
    ∃ st : Stepping, agentAvailable s at_ g none = (st.s, st.effects) ∧ Fields { s, effects := [], «at» := at_ } st := by
  have h0 := Fields.refl { s, effects := [], «at» := at_ }
  unfold agentAvailable
  dsimp only [Id.run, pure, bind]
  split
  · exact ⟨_, rfl, h0⟩
  · split
    · split
      · exact ⟨_, rfl, moot_loop_fields _ _ h0⟩
      · exact ⟨_, rfl, Fields.startPasses (moot_loop_fields _ _ h0)⟩
    · split
      · exact ⟨_, rfl, h0⟩
      · exact ⟨_, rfl, Fields.startPasses h0⟩

/-! ## The statements -/

/-- **What the close's `AgentAvailable` writes of the tasks.** Over a state with no tree holds, `agentAvailable` with
no work point keeps the number of tasks; each task is as it was or released from its wait for its agent
(`Released`); every task and place that held a run still holds one; and the rows of an id stand that no task bears
that runs and waits for its agent, or that stands idle at its merge with a stale step to run again (`MergeRerunAt`).
Restated for S3 and the start passes (old form: the rows clause read the first condition alone): the passes start a
stale step's held start at its own place (`rerunWaits`), an entry from a held start that clears a reviewer's decision no
person made on that task's row there (`agentRows`; `frame_rerun_rows_witness`). -/
theorem agentAvailable_frame (s : State) (at_ : Core.Time) (g : Int64)
    (_hN : (s.tasks.map (·.id)).Nodup) (hb : s.beneath = []) (hr : s.resting = []) (hc : s.openChildren = []) :
    let out := (agentAvailable s at_ g none).1
    out.tasks.length = s.tasks.length ∧
    (∀ k, out.tasks.getD k default = s.tasks.getD k default ∨
      Released (s.tasks.getD k default) (out.tasks.getD k default)) ∧
    (∀ id p, (latestRunAt s.runs id p).2 = true → (latestRunAt out.runs id p).2 = true) ∧
    (∀ x, (∀ u ∈ s.tasks, u.id = x → ¬ (u.state = TaskRunning ∧ u.wait = WaitAgent) ∧ ∀ p, ¬ MergeRerunAt u p) →
      ∀ p r, rowOf out.rows x p r = rowOf s.rows x p r) := by
  intro out
  obtain ⟨st, hst, hF, hI, hT, hR⟩ := agentAvailable_inv s at_ g hb hr hc
  have hout : out = st.s := by
    show (agentAvailable s at_ g none).1 = st.s
    rw [hst]
  rw [hout]
  exact ⟨SettleFrame.length_of_ids hI, hT, hF.2.2.2.2.2.2.2.2.2.2, hR⟩

/-- **What the close's `AgentAvailable` keeps of the state.** -/
theorem agentAvailable_fields (s : State) (at_ : Core.Time) (g : Int64) :
    let out := (agentAvailable s at_ g none).1
    out.attests = s.attests ∧ out.lingers = s.lingers ∧ out.evidence = s.evidence ∧ out.beneath = s.beneath ∧
      out.resting = s.resting ∧ out.openChildren = s.openChildren ∧ out.generation = s.generation ∧
      out.pullRequest = s.pullRequest ∧ out.outOfWorkflow = s.outOfWorkflow ∧ out.closeHeld = s.closeHeld := by
  intro out
  obtain ⟨st, hst, h1, h2, h3, h4, h5, h6, h7, h8, h9, h10, -⟩ := agentAvailable_inv_fields s at_ g
  have hout : out = st.s := by
    show (agentAvailable s at_ g none).1 = st.s
    rw [hst]
  rw [hout]
  exact ⟨h1, h2, h3, h4, h5, h6, h7, h8, h9, h10⟩

/-! ## Controls: the release is reached in both its forms, and a tree hold breaks the frame -/

/-- `C5Witness.freed` (task `a` holds its implementer's start, episode 1, and its agent is free) with `a`'s implementing
place made its merge, the held start's phase with it, and `a`'s own pull request merged to main, as the move into a
merge reads it since the take rule (`takesMergeAtMove`, LEGION 2026-12-18 01:51Z, which #10082 carries). -/
def freedMerge : State :=
  { C5Witness.freed with
    tasks := C5Witness.freed.tasks.map fun t =>
      if t.id == "a" then
        { t with line := t.line.set 1 { t.line.getD 1 default with phase := Merging }, pullState := PullRequestMerged,
                 pullMergedIntoIssueBase := false }
      else t
    agentWaiters := C5Witness.freed.agentWaiters.map fun w => { w with start := { w.start with phase := Merging } }
    closeHeld := false }

/-- `freedMerge` with an open child: a merge on a line with no retro holds its start for its children. -/
def freedHeld : State := { freedMerge with openChildren := [{ (default : OpenChild) with key := "C-1" }] }

/-- The release reached: at `C5Witness.freed` the close's `AgentAvailable` releases task `a` (index 0) from its wait,
so the frame's second case is the one that holds there. -/
theorem frame_released_witness :
    C5Witness.freed.beneath = [] ∧ C5Witness.freed.resting = [] ∧ C5Witness.freed.openChildren = [] ∧
      (agentAvailable C5Witness.freed 300 3 none).1.tasks.getD 0 default ≠ C5Witness.freed.tasks.getD 0 default ∧
      Released (C5Witness.freed.tasks.getD 0 default) ((agentAvailable C5Witness.freed 300 3 none).1.tasks.getD 0 default) := by
  have h : (C5Witness.freed.tasks.getD 0 default).state = TaskRunning ∧
      (C5Witness.freed.tasks.getD 0 default).wait = WaitAgent ∧
      (agentAvailable C5Witness.freed 300 3 none).1.tasks.getD 0 default =
        { C5Witness.freed.tasks.getD 0 default with wait := "", retroHeldTold := [] } ∧
      (agentAvailable C5Witness.freed 300 3 none).1.tasks.getD 0 default ≠ C5Witness.freed.tasks.getD 0 default := by
    decide +kernel
  exact ⟨by decide +kernel, by decide +kernel, by decide +kernel, h.2.2.2, h.1, h.2.1, Or.inl ⟨[], h.2.2.1⟩⟩

/-- The merge taken: at `freedMerge` the release enters the merge the step takes, so the task is verifying. -/
theorem frame_merge_witness :
    freedMerge.beneath = [] ∧ freedMerge.resting = [] ∧ freedMerge.openChildren = [] ∧
      ((agentAvailable freedMerge 300 3 none).1.tasks.getD 0 default).state = TaskVerifying ∧
      Released (freedMerge.tasks.getD 0 default) ((agentAvailable freedMerge 300 3 none).1.tasks.getD 0 default) := by
  have h : (freedMerge.tasks.getD 0 default).state = TaskRunning ∧ (freedMerge.tasks.getD 0 default).wait = WaitAgent ∧
      phaseAt (freedMerge.tasks.getD 0 default) = Merging ∧
      (agentAvailable freedMerge 300 3 none).1.tasks.getD 0 default =
        { freedMerge.tasks.getD 0 default with wait := "", retroHeldTold := [], state := TaskVerifying } := by
    decide +kernel
  exact ⟨by decide +kernel, by decide +kernel, by decide +kernel, by rw [h.2.2.2], h.1, h.2.1,
    Or.inr ⟨[], h.2.2.2, h.2.2.1⟩⟩

/-- The control: with an open child (`freedHeld`, which `agentAvailable_frame`'s `openChildren = []` excludes), the
release holds the start for the children, and the task at index 0 is neither as it was nor released. -/
theorem frame_held_control :
    freedHeld.openChildren ≠ [] ∧
      ¬ ((agentAvailable freedHeld 300 3 none).1.tasks.getD 0 default = freedHeld.tasks.getD 0 default ∨
        Released (freedHeld.tasks.getD 0 default) ((agentAvailable freedHeld 300 3 none).1.tasks.getD 0 default)) := by
  have hs : ((agentAvailable freedHeld 300 3 none).1.tasks.getD 0 default).state = TaskHeldForChildren := by
    decide +kernel
  have hx : (freedHeld.tasks.getD 0 default).state = TaskRunning := by decide +kernel
  refine ⟨by decide, ?_⟩
  rintro (h | ⟨-, -, ⟨r, h⟩ | ⟨r, h, -⟩⟩) <;> rw [h] at hs
  · exact absurd (hx.symm.trans hs) (by decide)
  · exact absurd (hx.symm.trans hs) (by decide)
  · have : TaskVerifying = TaskHeldForChildren := hs
    exact absurd this (by decide)

/-- A reviewer's step on agent `B`, at place 1 of `rerunTask`'s line. -/
def rerunReviewStep : LineStep :=
  { (default : LineStep) with phase := Reviewing, role := Reviewer, claim := "cx", agent := "B" }

/-- Task `x` stands idle at its merge (place 2), its review step (place 1) stale (S3). -/
def rerunTask : Task :=
  { (default : Task) with
    id := "x", line := [rerunReviewStep, { (default : LineStep) with phase := Merging, role := Merger }], «at» := 2,
    state := TaskRunning, wait := "", reruns := [1] }

/-- `x`'s held start of its stale review step at that step's own place, for `B` (episode 2). -/
def rerunWait : AgentWaiter :=
  { generation := 3, task := "x", place := 1, role := Reviewer, claim := "cx", agent := "B", claimAgent := "cx",
    since := 0, episode := 2, childrenHeld := false,
    start := { (default : Owe) with claim := "cx", role := Reviewer, task := "x", place := 1, phase := Reviewing } }

/-- No tree hold; `x`'s reviewer row at its stale step holds a decision no person made. -/
def rerunRows : State :=
  { (default : State) with
    issue := "L-1", tree := "L-1", generation := 3, owner := "L-1/architect", tasks := [rerunTask], lastEffect := 2,
    agentWaiters := [rerunWait],
    rows := [{ (default : Row) with
      task := "x", place := 1, role := Reviewer, claim := "cx",
      decision := { (default : ReviewDecision) with state := "approved" } }] }

/-- Why the rows clause of `agentAvailable_frame` excludes a task idle at its merge with a stale step: at `rerunRows`,
which meets the frame's hypotheses, task `x` neither runs waiting for its agent nor writes it, and the start passes
start its stale review step's held start at that step's place, which clears the decision no person made on `x`'s
reviewer row there (`agentRows`), so the rows clause in its old form fails for `x`. -/
theorem frame_rerun_rows_witness :
    (rerunRows.tasks.map (·.id)).Nodup ∧ rerunRows.beneath = [] ∧ rerunRows.resting = [] ∧
      rerunRows.openChildren = [] ∧
      (∀ u ∈ rerunRows.tasks, u.id = "x" → ¬ (u.state = TaskRunning ∧ u.wait = WaitAgent)) ∧
      MergeRerunAt (rerunRows.tasks.getD 0 default) 1 ∧
      (agentAvailable rerunRows 100 3 none).1.tasks = rerunRows.tasks ∧
      rowOf (agentAvailable rerunRows 100 3 none).1.rows "x" 1 Reviewer ≠ rowOf rerunRows.rows "x" 1 Reviewer := by
  decide +kernel

/--
info: 'Workflow.Progress.Close.agentAvailable_frame' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms agentAvailable_frame
/--
info: 'Workflow.Progress.Close.agentAvailable_fields' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms agentAvailable_fields
/--
info: 'Workflow.Progress.Close.returnLacking_keeps' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms returnLacking_keeps

end Close
end Progress
end Workflow
