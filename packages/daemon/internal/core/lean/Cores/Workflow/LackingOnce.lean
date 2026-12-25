import Cores.Workflow.RejoinMono
import Cores.Workflow.LackingRules
import Cores.Workflow.DoneOnlyWalk
import Cores.Workflow.SettleKeeps
import Cores.Workflow.LackingForward

/-!
# The settle's last pass leaves no return and no rejoin for the next

`returnLacking`, the settle's last pass, decides every task from the state the pass begins with. Its returns and rejoins
create no new return or rejoin case. A due forward read is asked after a stall tell or where neither return nor rejoin
is selected. One more pass with nothing between changes nothing (`returnLacking_again`).

- `RunsAt`: every run of the input stands in the output at its task and place. Each function the pass calls keeps it
  (one lemma per function, chosen by the head of the term, as `SettleKeeps.Kept`): the only writes of `Runs` are a put
  of a run (`putRun`, which keeps every other task and place) and the children's mark (`beforeWait`).
- `LowerLe a b`: `b` is `a` with some tasks lowered (`Lowered`: the same id, needs, line and passed head, its steps not
  passed), or held waiting for a verifying (`Waited`: only the wait changes, LEGION's (B') of 2026-12-20 00:57:40Z). A
  return and a rejoin each lower the task they move; while a task verifies, the pass holds each task it would return
  or rejoin (`verifyingHeld`). A lowered task holds no join ready and is no done input, a held one reads as it did,
  and each reads the same to every reader of other tasks, so each reader of a task that holds on `b` holds on `a`
  (`readLacksInput_low`, `unreadable_low`).
- `returnLacking_no_new_case`: every task the output returns or rejoins is a task of the input that the input returns
  or rejoins, unchanged or, while a task verifies, held waiting for that verifying. A same-snapshot stall leaves
  its task unchanged and records its notice marker. The pass also tracks each forward read it asks, including an empty
  line's fallback; a repeated pass changes nothing (`returnLacking_again`).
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

theorem RunsAt.refl (a : Stepping) : RunsAt a a := fun r hr => ⟨r, hr, rfl, rfl⟩

theorem runs_emit {st : Stepping} {f : Effect} (h : RunsAt a st) : RunsAt a (emit st f).2 := h

theorem RunsAt.readForward {st : Stepping} {t : Task} {head : String} (h : RunsAt a st) :
    RunsAt a (Workflow.readForward st t head) := by
  unfold Workflow.readForward
  dsimp only
  split
  · exact h
  · exact runs_emit h

theorem runs_ite {x y : Stepping} {c : Prop} [Decidable c] (hx : RunsAt a x) (hy : RunsAt a y) :
    RunsAt a (if c then x else y) := by
  split
  · exact hx
  · exact hy

theorem runs_update_same {x : Stepping} {issue tree : String} {generation : Int64} {owner : String} {lingers : Bool}
    {mergerOwed : Bool} {receipts : List MergerReceipt}
    {attests : Bool} {evidence : List Attestation} {told : List Told} {pullRequest : PullRequest}
    {implementer : String} {movedAt : Core.Time} {tasks : List Task} {rows : List Row}
    {applied : List Applied} {owed : List Owed} {lastEffect : Core.EffectID} {planRoles : List String}
    {outOfWorkflow : Bool} {ownArchitect : String} {childrenWait : ChildrenWait} {childrenWaitedAt : Core.Time}
    {openChildren : List OpenChild} {beneath : List String} {resting : List RestingRoot}
    {linked : List PullRequest} {closeHeld : Bool} {entries : List RoleEntry} {agentWaiters : List AgentWaiter}
    {runningAgentsKnown : Bool} {runningAgents : List AgentOccupant} {openRuns : List OpenRun} {treeWaits : Bool}
    {mergeCannotLand : Bool} {openStep : StepEntry} {lostWorkers : List LostWorker} {effects : List Effect}
    {at_ : Core.Time} (h : RunsAt a x) :
    RunsAt a ⟨⟨issue, tree, generation, owner, lingers, mergerOwed, receipts, attests, evidence, told,
      pullRequest, implementer, movedAt, tasks, x.s.runs, rows, applied, owed, lastEffect, planRoles, outOfWorkflow,
      ownArchitect, childrenWait, childrenWaitedAt, openChildren, beneath, resting, linked, closeHeld, entries,
      agentWaiters, runningAgentsKnown, runningAgents, openRuns, treeWaits, mergeCannotLand, openStep, lostWorkers⟩,
      effects, at_⟩ :=
  h

theorem compare_then_eq {o p : Ordering} (h : o.then p = .eq) : o = .eq ∧ p = .eq := by
  cases o <;> cases p <;> simp_all [Ordering.then]

/-- A put of a run keeps every other run, and replaces only a run of the same task, place, role and entry. -/
theorem runsAt_putRun {runs : List Run} {run r : Run} (hr : r ∈ runs) :
    ∃ r' ∈ putRun runs run, r'.task = r.task ∧ r'.place = r.place := by
  unfold putRun put
  rcases hb : binarySearchFunc runs run (fun x y => (compare x.task y.task).then <| (compare x.place y.place).then <|
      (compare x.role y.role).then (compare x.entry y.entry)) with ⟨i, found⟩
  have hf := @binarySearchFunc_found Run Run _ runs run (fun x y => (compare x.task y.task).then <|
      (compare x.place y.place).then <| (compare x.role y.role).then (compare x.entry y.entry))
  rw [hb] at hf
  dsimp only at hf ⊢
  cases found
  · refine ⟨r, ?_, rfl, rfl⟩
    simp only [Bool.false_eq_true, ↓reduceIte]
    rw [← List.take_append_drop i runs] at hr
    rcases List.mem_append.mp hr with h | h
    · exact List.mem_append_left _ h
    · exact List.mem_append_right _ (List.mem_cons_of_mem _ h)
  · obtain ⟨hi, heq⟩ := hf rfl
    simp only [↓reduceIte]
    obtain ⟨j, hj, rfl⟩ := List.getElem_of_mem hr
    by_cases hji : j = i
    · subst hji
      have hmem : run ∈ runs.set j run := by
        have hl : j < (runs.set j run).length := by simpa using hi
        have := List.getElem_mem hl
        rwa [List.getElem_set_self] at this
      refine ⟨run, hmem, ?_⟩
      rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hi, Option.getD_some] at heq
      simp only [Ordering.then_eq_eq] at heq
      exact ⟨(Std.LawfulEqOrd.eq_of_compare heq.1).symm, (Std.LawfulEqOrd.eq_of_compare heq.2.1).symm⟩
    · refine ⟨runs[j], ?_, rfl, rfl⟩
      have : (runs.set i run)[j]'(by simpa using hj) = runs[j] := by
        rw [List.getElem_set_ne (Ne.symm hji)]
      rw [← this]
      exact List.getElem_mem _

theorem runs_update_put {x : Stepping} {run : Run} {issue tree : String} {generation : Int64} {owner : String}
    {lingers : Bool} {mergerOwed : Bool} {receipts : List MergerReceipt}
    {attests : Bool} {evidence : List Attestation} {told : List Told} {pullRequest : PullRequest}
    {implementer : String} {movedAt : Core.Time} {tasks : List Task} {rows : List Row}
    {applied : List Applied} {owed : List Owed} {lastEffect : Core.EffectID} {planRoles : List String}
    {outOfWorkflow : Bool} {ownArchitect : String} {childrenWait : ChildrenWait} {childrenWaitedAt : Core.Time}
    {openChildren : List OpenChild} {beneath : List String} {resting : List RestingRoot}
    {linked : List PullRequest} {closeHeld : Bool} {entries : List RoleEntry} {agentWaiters : List AgentWaiter}
    {runningAgentsKnown : Bool} {runningAgents : List AgentOccupant} {openRuns : List OpenRun} {treeWaits : Bool}
    {mergeCannotLand : Bool} {openStep : StepEntry} {lostWorkers : List LostWorker} {effects : List Effect}
    {at_ : Core.Time} (h : RunsAt a x) :
    RunsAt a ⟨⟨issue, tree, generation, owner, lingers, mergerOwed, receipts, attests, evidence, told,
      pullRequest, implementer, movedAt, tasks, putRun x.s.runs run, rows, applied, owed, lastEffect, planRoles,
      outOfWorkflow, ownArchitect, childrenWait, childrenWaitedAt, openChildren, beneath, resting, linked, closeHeld,
      entries, agentWaiters, runningAgentsKnown, runningAgents, openRuns, treeWaits, mergeCannotLand, openStep,
      lostWorkers⟩,
      effects, at_⟩ := by
  intro r hr
  obtain ⟨r1, h1, ht, hp⟩ := h r hr
  obtain ⟨r2, h2, ht2, hp2⟩ := runsAt_putRun (run := run) h1
  exact ⟨r2, h2, ht2.trans ht, hp2.trans hp⟩

theorem runs_update_map {x : Stepping} {issue tree : String} {generation : Int64} {owner : String}
    {lingers : Bool} {mergerOwed : Bool} {receipts : List MergerReceipt}
    {attests : Bool} {evidence : List Attestation} {told : List Told} {pullRequest : PullRequest}
    {implementer : String} {movedAt : Core.Time} {tasks : List Task} {rows : List Row}
    {applied : List Applied} {owed : List Owed} {lastEffect : Core.EffectID} {planRoles : List String}
    {outOfWorkflow : Bool} {ownArchitect : String} {childrenWait : ChildrenWait} {childrenWaitedAt : Core.Time}
    {openChildren : List OpenChild} {beneath : List String} {resting : List RestingRoot}
    {linked : List PullRequest} {closeHeld : Bool} {entries : List RoleEntry} {agentWaiters : List AgentWaiter}
    {runningAgentsKnown : Bool} {runningAgents : List AgentOccupant} {openRuns : List OpenRun} {treeWaits : Bool}
    {mergeCannotLand : Bool} {openStep : StepEntry} {lostWorkers : List LostWorker} {effects : List Effect}
    {at_ : Core.Time} (h : RunsAt a x) :
    RunsAt a ⟨⟨issue, tree, generation, owner, lingers, mergerOwed, receipts, attests, evidence, told,
      pullRequest, implementer, movedAt, tasks, x.s.runs.map (fun run => { run with beforeWait := true }), rows, applied,
      owed, lastEffect, planRoles, outOfWorkflow, ownArchitect, childrenWait, childrenWaitedAt, openChildren, beneath,
      resting, linked, closeHeld, entries, agentWaiters, runningAgentsKnown, runningAgents, openRuns, treeWaits,
      mergeCannotLand, openStep, lostWorkers⟩, effects, at_⟩ := by
  intro r hr
  obtain ⟨r1, h1, ht, hp⟩ := h r hr
  exact ⟨{ r1 with beforeWait := true }, List.mem_map_of_mem h1, ht, hp⟩

theorem runs_bind {m : Id Stepping} {k : Stepping → Id Stepping} (hm : RunsAt a m)
    (hk : ∀ y, RunsAt a y → RunsAt a (k y)) : RunsAt a (m >>= k) := hk _ hm

theorem runsP_bind {m : Id Stepping} {k : Stepping → Id (Bool × Stepping)} (hm : RunsAt a m)
    (hk : ∀ y, RunsAt a y → RunsAtP a (k y)) : RunsAtP a (m >>= k : Id (Bool × Stepping)) := hk _ hm

theorem runs_pure {x : Stepping} (h : RunsAt a x) : RunsAt a (pure x : Id Stepping) := h

theorem runs_run {x : Id Stepping} (h : RunsAt a x) : RunsAt a (Id.run x) := h

theorem runsP_run {x : Id (Bool × Stepping)} (h : RunsAtP a x) : RunsAtP a (Id.run x) := h

theorem runsP_pure {b : Bool} {x : Stepping} (h : RunsAt a x) : RunsAtP a (pure (b, x) : Id (Bool × Stepping)) := h

theorem runsP_mk {b : Bool} {x : Stepping} (h : RunsAt a x) : RunsAtP a (b, x) := h

theorem runsP_ite {x y : Id (Bool × Stepping)} {c : Prop} [Decidable c] (hx : RunsAtP a x) (hy : RunsAtP a y) :
    RunsAtP a (if c then x else y) := by
  split
  · exact hx
  · exact hy

theorem runs_forIn {α : Type} {init : Stepping} {l : List α} {f : α → Stepping → Id (ForInStep Stepping)}
    (h0 : RunsAt a init) (hf : ∀ x ∈ l, ∀ y, RunsAt a y → RunsAtStep a (f x y)) : RunsAt a (forIn l init f) := by
  induction l generalizing init with
  | nil => exact h0
  | cons x l ih =>
    rw [List.forIn_cons]
    have h1 := hf x List.mem_cons_self init h0
    generalize f x init = m at h1 ⊢
    cases m with
    | yield y => exact ih h1 fun b hb => hf b (List.mem_cons_of_mem _ hb)
    | done y => exact h1

theorem runs_forIn_range {n : Nat} {init : Stepping} {f : Nat → Stepping → Id (ForInStep Stepping)}
    (h0 : RunsAt a init) (hf : ∀ i, ∀ y, RunsAt a y → RunsAtStep a (f i y)) : RunsAt a (forIn [:n] init f) := by
  rw [Std.Legacy.Range.forIn_eq_forIn_range']
  exact runs_forIn h0 fun i _ y hy => hf i y hy

theorem runs_forIn_fst {α β : Type} {init : Stepping × β} {l : List α}
    {f : α → Stepping × β → Id (ForInStep (Stepping × β))} (h0 : RunsAt a init.1)
    (hf : ∀ x ∈ l, ∀ y : Stepping × β, RunsAt a y.1 → RunsAtStepM a (f x y)) :
    RunsAt a (Id.run (forIn l init f)).1 := by
  induction l generalizing init with
  | nil => exact h0
  | cons x l ih =>
    rw [List.forIn_cons]
    have h1 := hf x List.mem_cons_self init h0
    generalize f x init = m at h1 ⊢
    cases m with
    | yield y => exact ih h1 fun b hb => hf b (List.mem_cons_of_mem _ hb)
    | done y => exact h1

theorem runs_bind_fst {β : Type} {m : Id (Stepping × β)} {k : Stepping × β → Id Stepping}
    (hm : RunsAt a (Id.run m).1) (hk : ∀ y : Stepping × β, RunsAt a y.1 → RunsAt a (k y)) :
    RunsAt a (m >>= k : Id Stepping) := hk _ hm

theorem runsStepM_yield {β : Type} {x : Stepping} {b : β} (h : RunsAt a x) :
    RunsAtStepM a (pure (ForInStep.yield ⟨x, b⟩) : Id _) := h

theorem runsStepM_done {β : Type} {x : Stepping} {b : β} (h : RunsAt a x) :
    RunsAtStepM a (pure (ForInStep.done ⟨x, b⟩) : Id _) := h

theorem runsStepM_yield_var {β : Type} {y : Stepping × β} (h : RunsAt a y.1) :
    RunsAtStepM a (pure (ForInStep.yield y) : Id _) := h

theorem runsStepM_done_var {β : Type} {y : Stepping × β} (h : RunsAt a y.1) :
    RunsAtStepM a (pure (ForInStep.done y) : Id _) := h

theorem runsStep_bind {m : Id Stepping} {k : Stepping → Id (ForInStep Stepping)} (hm : RunsAt a m)
    (hk : ∀ y, RunsAt a y → RunsAtStep a (k y)) : RunsAtStep a (m >>= k : Id (ForInStep Stepping)) := hk _ hm

theorem runsStep_yield {y : Stepping} (h : RunsAt a y) : RunsAtStep a (pure (ForInStep.yield y) : Id _) := h

theorem runsStep_done {y : Stepping} (h : RunsAt a y) : RunsAtStep a (pure (ForInStep.done y) : Id _) := h

theorem runsStep_ite {x y : Id (ForInStep Stepping)} {c : Prop} [Decidable c] (hx : RunsAtStep a x)
    (hy : RunsAtStep a y) : RunsAtStep a (if c then x else y) := by
  split
  · exact hx
  · exact hy

theorem optRuns_forIn {α β : Type} {init : Option (Bool × Stepping) × β} {l : List α}
    {f : α → Option (Bool × Stepping) × β → Id (ForInStep (Option (Bool × Stepping) × β))}
    (h0 : OptRunsAt a init.1)
    (hf : ∀ x ∈ l, ∀ y : Option (Bool × Stepping) × β, OptRunsAt a y.1 → OptRunsAtStep a (f x y)) :
    OptRunsAt a (Id.run (forIn l init f)).1 := by
  induction l generalizing init with
  | nil => exact h0
  | cons x l ih =>
    rw [List.forIn_cons]
    have h1 := hf x List.mem_cons_self init h0
    generalize f x init = m at h1 ⊢
    cases m with
    | yield y => exact ih h1 fun b hb => hf b (List.mem_cons_of_mem _ hb)
    | done y => exact h1

theorem runsP_bind_early {β : Type} {m : Id (Option (Bool × Stepping) × β)}
    {k : Option (Bool × Stepping) × β → Id (Bool × Stepping)}
    (hm : OptRunsAt a (Id.run m).1) (hk : ∀ y : Option (Bool × Stepping) × β, OptRunsAt a y.1 → RunsAtP a (k y)) :
    RunsAtP a (m >>= k : Id (Bool × Stepping)) := hk _ hm

theorem optRunsStep_done {β : Type} {b : Bool} {x : Stepping} {c : β} (h : RunsAt a x) :
    OptRunsAtStep a (pure (ForInStep.done (some (b, x), c)) : Id _) := by
  intro r hr
  cases hr
  exact h

theorem optRunsStep_yield_none {β : Type} {c : β} : OptRunsAtStep a (pure (ForInStep.yield (none, c)) : Id _) := by
  intro r hr
  cases hr

theorem optRunsStep_yield_same {β : Type} {o : Option (Bool × Stepping)} {c : β} (h : OptRunsAt a o) :
    OptRunsAtStep a (pure (ForInStep.yield (o, c)) : Id _) := h

theorem optRuns_some {o : Option (Bool × Stepping)} {r : Bool × Stepping} (h : OptRunsAt a o) (hr : o = some r) :
    RunsAtP a (pure r : Id (Bool × Stepping)) := h r hr

theorem optRuns_none : OptRunsAt a none := by
  intro r hr
  cases hr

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
          let lemma := mkIdent (Name.str `Workflow.LackingOnce.RunsAt c'.componentsRev.head!.toString)
          `(tactic| apply $lemma)
        | none => throwError "runs_step: no step for {x}"
      else if c == ``Workflow.Stepping.mk then
        `(tactic| first | apply runs_update_same | apply runs_update_put | apply runs_update_map)
      else do
        let lemma := mkIdent (Name.str `Workflow.LackingOnce.RunsAt c.componentsRev.head!.toString)
        `(tactic| apply $lemma)
    | none => throwError "runs_step: no step for {x}" : TacticM (TSyntax `tactic))
  evalTactic t

/-! ## The functions the settle's last pass calls -/

theorem RunsAt.tellEnded {st : Stepping} {n : Notice} (h : RunsAt a st) : RunsAt a (tellEnded st n) := by
  unfold Workflow.tellEnded
  split
  · exact runs_emit h
  · exact h

theorem RunsAt.owe {st : Stepping} {k : EffectKind} {o : Owe} (h : RunsAt a st) : RunsAt a (owe st k o) := by
  rw [owe_eq]; exact h

theorem RunsAt.mootOwed {st : Stepping} {m : Owed → Bool} {by_ : Core.Withdrawal} (h : RunsAt a st) :
    RunsAt a (mootOwed st m by_) := by
  rw [mootOwed_eq]; exact h

theorem RunsAt.forgetRunningAgent {st : Stepping} {task : String} (h : RunsAt a st) :
    RunsAt a (forgetRunningAgent st task) := by
  obtain ⟨ra, hr⟩ := forgetRunningAgent_eq st task
  rw [hr]; exact h

theorem RunsAt.rememberRunningAgent {st : Stepping} {t : Task} {step : LineStep} {claim : String}
    (h : RunsAt a st) : RunsAt a (rememberRunningAgent st t step claim) := by
  obtain ⟨ra, hr⟩ := rememberRunningAgent_eq st t step claim
  rw [hr]; exact h

theorem RunsAt.rememberHeldRetroAgent {st : Stepping} {task : String} (h : RunsAt a st) :
    RunsAt a (rememberHeldRetroAgent st task) := by
  obtain ⟨ra, hr⟩ := rememberHeldRetroAgent_eq st task
  rw [hr]; exact h

theorem RunsAt.mootAgentTask {st : Stepping} {task : String} {by_ : Core.Withdrawal} (h : RunsAt a st) :
    RunsAt a (mootAgentTask st task by_) := by
  obtain ⟨ws, L, m, hr⟩ := mootAgentTask_eq st task by_
  rw [hr]; exact h

theorem RunsAt.waitAgent {st : Stepping} {t : Task} {step : LineStep} {start : Owe} {since : Core.Time}
    (h : RunsAt a st) : RunsAt a (waitAgent st t step start since) := by
  runs_unfold [Workflow.waitAgent]
  repeat' runs_step

theorem RunsAt.holdRetro {st : Stepping} {ti : Nat} {t : Task} {hold : RetroHold} {n : Notice} (h : RunsAt a st) :
    RunsAt a (holdRetro st ti t hold n) := by
  runs_unfold [Workflow.holdRetro]
  repeat' runs_step

theorem RunsAt.awaitChildren {st : Stepping} {ti : Nat} {t : Task} {mb : Bool} {c : Handoff} {n : Notice}
    {reason : String} (h : RunsAt a st) : RunsAt a (awaitChildren st ti t mb c n reason) := by
  runs_unfold [Workflow.awaitChildren]
  repeat' runs_step

theorem RunsAt.holdsStart {st : Stepping} {t : Task} {mb : Bool} {c : Handoff} {n : Notice} {reason : String}
    (h : RunsAt a st) : RunsAt a (holdsStart st t mb c n reason).2 := by
  show RunsAtP a _
  runs_unfold [Workflow.holdsStart]
  repeat' runs_step

theorem RunsAt.takeMerge {st : Stepping} {t : Task} {line : LineStep} {claim : String} {n : Notice}
    (h : RunsAt a st) : RunsAt a (takeMerge st t line claim n) := by
  runs_unfold [Workflow.takeMerge]
  repeat' runs_step

theorem RunsAt.enterReady {st : Stepping} {t : Task} {step : LineStep} {claim reason : String} {mb fromAgent : Bool}
    {c : Handoff} {n : Notice} {failed : FailedInput} {fresh : Bool} (h : RunsAt a st) :
    RunsAt a (enterReady st t step claim mb c reason n fromAgent failed fresh) := by
  runs_unfold [Workflow.enterReady]
  repeat' runs_step

theorem RunsAt.enter {st : Stepping} {t : Task} {mb : Bool} {c : Handoff} {reason : String} {n : Notice} {fresh : Bool}
    (h : RunsAt a st) : RunsAt a (enter st t mb c reason n fresh) := by
  runs_unfold [Workflow.enter]
  repeat' runs_step

theorem RunsAt.setAgentWaitFailure {st : Stepping} {episode : Core.EffectID} {failed : FailedInput}
    (h : RunsAt a st) : RunsAt a (setAgentWaitFailure st episode failed) := by
  obtain ⟨ws, hr⟩ := setAgentWaitFailure_eq st episode failed
  rw [hr]; exact h

theorem RunsAt.leftFrom {st : Stepping} {t : Task} {d : Int64} (h : RunsAt a st) : RunsAt a (leftFrom st t d) := by
  obtain ⟨ow, L, m, hr, -⟩ := leftFrom_eq st t d
  rw [hr]; exact h

theorem RunsAt.clearRejoinedRound {st : Stepping} {t : Task} {place : Int64} {step : LineStep} (h : RunsAt a st) :
    RunsAt a (clearRejoinedRound st t place step) := by
  obtain ⟨rows, linked, hr⟩ := clearRejoinedRound_frame st t place step
  rw [hr]; exact h

theorem RunsAt.returnInput {st : Stepping} {id : String} {place : Int64} {why : FailedInput} {c : Handoff}
    (h : RunsAt a st) : RunsAt a (returnInput st id place why c) := by
  runs_unfold [Workflow.returnInput]
  repeat' runs_step

theorem RunsAt.waitVerifying {st : Stepping} {ti : Nat} (h : RunsAt a st) : RunsAt a (waitVerifying st ti) := by
  runs_unfold [Workflow.waitVerifying]
  repeat' runs_step

theorem RunsAt.tellGateStalled {st : Stepping} {t : Task} (h : RunsAt a st) : RunsAt a (tellGateStalled st t) := by
  unfold Workflow.tellGateStalled Workflow.tellGateNotice
  dsimp only [Id.run, pure, bind]
  split
  · exact h
  · exact runs_emit h

theorem RunsAt.rejoinAttester {st : Stepping} {ti : Nat} {c : Bool} (h : RunsAt a st) :
    RunsAt a (rejoinAttester st ti c) := by
  runs_unfold [Workflow.rejoinAttester]
  repeat' runs_step

theorem RunsAt.returnLacking {st : Stepping} (h : RunsAt a st) : RunsAt a (returnLacking st) := by
  runs_unfold [Workflow.returnLacking]
  repeat' runs_step

/-! ## What the last pass keeps of the settle's fields -/

theorem _root_.Workflow.SettleKeeps.Kept.setAgentWaitFailure {a st : Stepping} {episode : Core.EffectID}
    {failed : FailedInput} (h : SettleKeeps.Kept a st) : SettleKeeps.Kept a (setAgentWaitFailure st episode failed) := by
  obtain ⟨ws, hr⟩ := setAgentWaitFailure_eq st episode failed
  rw [hr]; exact h

theorem _root_.Workflow.SettleKeeps.Kept.returnInput {a st : Stepping} {id : String} {place : Int64}
    {why : FailedInput} {c : Handoff} (h : SettleKeeps.Kept a st) :
    SettleKeeps.Kept a (returnInput st id place why c) := by
  kept_unfold [Workflow.returnInput]
  repeat' kept_step

theorem _root_.Workflow.SettleKeeps.Kept.returnLacking {a st : Stepping} (h : SettleKeeps.Kept a st) :
    SettleKeeps.Kept a (returnLacking st) := by
  kept_unfold [Workflow.returnLacking]
  repeat' kept_step

/-! ## Lowered tasks -/

/-- `Y` is `X` lowered: the same id, needs, line and passed head, and its steps not passed. -/
def Lowered (X Y : Task) : Prop :=
  Y.id = X.id ∧ Y.needs = X.needs ∧ Y.line = X.line ∧ Y.passedHead = X.passedHead ∧ stepsPassed Y = false

theorem lowered_implements {X Y : Task} (h : Lowered X Y) : implements Y = implements X := by
  unfold implements; rw [h.2.2.1]

theorem lowered_inputDone {X Y : Task} (h : Lowered X Y) : inputDone Y = false := by
  have hs := h.2.2.2.2
  have hd : isDone Y = false := by
    unfold stepsPassed at hs
    unfold isDone
    cases h1 : (Y.state == TaskVerifying) <;> cases h2 : (Y.state == TaskDone) <;> simp_all
  unfold inputDone standsOnMain
  rw [hd, hs]
  rfl

/-- `b` is `a` with some tasks lowered, or held waiting for a verifying (`Waited`). -/
def LowerLe (a b : List Task) : Prop :=
  a.length = b.length ∧ ∀ i, b.getD i default = a.getD i default ∨ Lowered (a.getD i default) (b.getD i default) ∨
    b.getD i default = Waited (a.getD i default)

theorem LowerLe.map {α : Type} {a b : List Task} (h : LowerLe a b) (f : Task → α)
    (hf : ∀ X Y, Lowered X Y → f Y = f X) : b.map f = a.map f := by
  apply List.ext_getElem (by simp [h.1])
  intro i h1 h2
  have hb : i < b.length := by simpa using h1
  have ha : i < a.length := by simpa using h2
  simp only [List.getElem_map]
  have hi := h.2 i
  have e1 : b.getD i default = b[i] := by simp [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hb]
  have e2 : a.getD i default = a[i] := by simp [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem ha]
  rw [e1, e2] at hi
  rcases hi with hi | hi | hi
  · rw [hi]
  · exact hf _ _ hi
  · rw [hi]
    let X := a[i]
    let Y : Task := { X with state := TaskRunning }
    have hs : stepsPassed Y = false := by
      change (TaskRunning == TaskPassed || TaskRunning == TaskVerifying || TaskRunning == TaskDone) = false
      decide
    have hX : Lowered X Y := ⟨rfl, rfl, rfl, rfl, hs⟩
    have hW : Lowered (Waited X) Y := ⟨rfl, rfl, rfl, rfl, hs⟩
    exact (hf (Waited X) Y hW).symm.trans (hf X Y hX)

theorem LowerLe.ids {a b : List Task} (h : LowerLe a b) : b.map (·.id) = a.map (·.id) :=
  h.map _ (fun _ _ hl => hl.1)

theorem LowerLe.taskOf {a b : List Task} (h : LowerLe a b) (id : String) :
    (Workflow.taskOf b id).2 = (Workflow.taskOf a id).2 ∧
      ((Workflow.taskOf b id).1 = (Workflow.taskOf a id).1 ∨
        Lowered (Workflow.taskOf a id).1 (Workflow.taskOf b id).1 ∨
        (Workflow.taskOf b id).1 = Waited (Workflow.taskOf a id).1) := by
  unfold Workflow.taskOf
  rw [taskIndex_ids h.ids id]
  generalize taskIndex a id = p
  obtain ⟨i, ok⟩ := p
  cases ok
  · exact ⟨rfl, Or.inl rfl⟩
  · exact ⟨rfl, h.2 i⟩

theorem LowerLe.taskOf_passed {a b : List Task} (h : LowerLe a b) (id : String)
    (hp : stepsPassed (Workflow.taskOf b id).1 = true) :
    (Workflow.taskOf b id).2 = (Workflow.taskOf a id).2 ∧
      ((Workflow.taskOf b id).1 = (Workflow.taskOf a id).1 ∨
        (Workflow.taskOf b id).1 = Waited (Workflow.taskOf a id).1) := by
  obtain ⟨hok, hv⟩ := h.taskOf id
  rcases hv with hv | hv | hv
  · exact ⟨hok, Or.inl hv⟩
  · rw [hv.2.2.2.2] at hp
    exact absurd hp (by decide)
  · exact ⟨hok, Or.inr hv⟩

theorem visitInputs_low {a b : List Task} (h : LowerLe a b) :
    ∀ (fuel : Nat) (id : String) (acc : List String × List String),
      visitInputs b fuel id acc = visitInputs a fuel id acc
  | 0, _, _ => rfl
  | fuel + 1, id, (seen, found) => by
    have ih := visitInputs_low h fuel
    obtain ⟨hok, hv⟩ := h.taskOf id
    simp only [visitInputs]
    generalize Workflow.taskOf b id = p at hok hv
    generalize Workflow.taskOf a id = q at hok hv
    obtain ⟨u, ok⟩ := p
    obtain ⟨v, ok'⟩ := q
    dsimp only at hok hv ⊢
    subst hok
    have himp : implements u = implements v := by
      rcases hv with hv | hv | hv
      · rw [hv]
      · exact lowered_implements hv
      · subst hv; rfl
    have hn : u.needs = v.needs := by
      rcases hv with hv | hv | hv
      · rw [hv]
      · exact hv.2.1
      · subst hv; rfl
    have hfun : (fun acc need => visitInputs b fuel need acc) = (fun acc need => visitInputs a fuel need acc) := by
      funext acc need; exact ih need acc
    simp only [himp, hn, hfun]

theorem implementationInputs_low {a b : List Task} (h : LowerLe a b) (t : Task) :
    implementationInputs b t = implementationInputs a t := by
  have hneeds : b.map (fun u => u.needs.length) = a.map (fun u => u.needs.length) :=
    h.map _ (fun _ _ hl => by rw [hl.2.1])
  have hfuel : needsFuel b t = needsFuel a t := by unfold needsFuel; rw [hneeds]
  unfold implementationInputs
  simp only [hfuel, visitInputs_low h]
  congr 1
  congr 1
  funext s
  congr 1
  exact forIn_congr_ids h.ids _ _ fun u v r huv => by simp only [huv]

private theorem joinReady_eq_workReady (tasks : List Task) (t : Task) :
    (joinInputs tasks t).2 = (workInputs tasks t).2 := by
  unfold joinInputs
  generalize workInputs tasks t = p
  obtain ⟨inputs, ready⟩ := p
  cases ready <;> first | rfl | simp

/-- Where the work inputs of `t` are ready on `b`, they are the same on `a`. -/
theorem workInputs_low {a b : List Task} (h : LowerLe a b) (t : Task) (hr : (workInputs b t).2 = true) :
    workInputs b t = workInputs a t := by
  have hp := joinInputs_passed b t ((joinReady_eq_workReady b t).trans hr)
  rw [implementationInputs_low h t] at hp
  unfold workInputs
  rw [implementationInputs_low h t]
  dsimp only
  congr 2
  apply forIn_congr_mem
  intro id hid r
  obtain ⟨hok, hv⟩ := h.taskOf_passed id (hp id hid)
  generalize Workflow.taskOf b id = p at hok hv
  generalize Workflow.taskOf a id = q at hok hv
  obtain ⟨u, ok⟩ := p
  obtain ⟨v, ok'⟩ := q
  dsimp only at hok hv ⊢
  subst hok
  rcases hv with rfl | rfl <;> rfl

/-- Where the join of `t` is ready on `b`, it is the same join on `a`. -/
theorem joinInputs_low {a b : List Task} (h : LowerLe a b) (t : Task) (hr : (joinInputs b t).2 = true) :
    joinInputs b t = joinInputs a t := by
  unfold joinInputs
  rw [workInputs_low h t ((joinReady_eq_workReady b t).symm.trans hr)]

theorem joinedCurrent_low {a b : List Task} (h : LowerLe a b) (t : Task) (hr : (joinInputs b t).2 = true) :
    joinedCurrent b t = joinedCurrent a t := by
  unfold joinedCurrent
  rw [workInputs_low h t ((joinReady_eq_workReady b t).symm.trans hr)]

theorem inputsDone_low {a b : List Task} (h : LowerLe a b) (t : Task) (hd : inputsDone b t = true) :
    inputsDone a t = true := by
  unfold inputsDone at hd ⊢
  rw [List.all_eq_true] at hd ⊢
  intro id hid
  have hb := hd id hid
  obtain ⟨hok, hv⟩ := h.taskOf id
  rcases hv with hv | hv | hv
  · rw [← hok, ← hv]; exact hb
  · rw [lowered_inputDone hv] at hb
    simp at hb
  · rw [hv] at hb
    rw [← hok]
    exact hb

theorem visitReads_low {a b : List Task} (h : LowerLe a b) (to : String) :
    ∀ (fuel : Nat) (id : String) (seen : List String), visitReads b to fuel id seen = visitReads a to fuel id seen
  | 0, _, _ => rfl
  | fuel + 1, id, seen => by
    have ih := visitReads_low h to fuel
    obtain ⟨hok, hv⟩ := h.taskOf id
    simp only [visitReads]
    generalize Workflow.taskOf b id = p at hok hv
    generalize Workflow.taskOf a id = q at hok hv
    obtain ⟨u, ok⟩ := p
    obtain ⟨v, ok'⟩ := q
    dsimp only at hok hv ⊢
    subst hok
    have hn : u.needs = v.needs := by
      rcases hv with hv | hv | hv
      · rw [hv]
      · exact hv.2.1
      · subst hv; rfl
    simp only [hn, ih]

theorem reads_low {a b : List Task} (h : LowerLe a b) (fr to : String) : reads b fr to = reads a fr to := by
  have hneeds : b.map (fun u => u.needs.length) = a.map (fun u => u.needs.length) :=
    h.map _ (fun _ _ hl => by rw [hl.2.1])
  unfold reads
  rw [hneeds, visitReads_low h]

theorem attestationNamed_low {a b : List Task} (h : LowerLe a b) (e : Attestation) :
    attestationNamed b e = attestationNamed a e := by
  obtain ⟨hfound, hv⟩ := h.taskOf e.attester
  have hv' : (taskOf b e.attester).1.id = (taskOf a e.attester).1.id ∧
      (taskOf b e.attester).1.needs = (taskOf a e.attester).1.needs ∧
      (taskOf b e.attester).1.line = (taskOf a e.attester).1.line := by
    rcases hv with he | he | he
    · rw [he]
      exact ⟨rfl, rfl, rfl⟩
    · exact ⟨he.1, he.2.1, he.2.2.1⟩
    · rw [he]
      exact ⟨rfl, rfl, rfl⟩
  apply attestationNamed_congr e hfound hv'.1 hv'.2.2
  rw [implementationInputs_low h, implementationInputs_congr_needs hv'.2.1]

theorem containsAttestationHeads_low {sa sb : State} (ht : LowerLe sa.tasks sb.tasks)
    (he : sb.evidence = sa.evidence) (t : Task) : containsAttestationHeads sb t = containsAttestationHeads sa t := by
  suffices hHeads : heldAttestationHeads sb t = heldAttestationHeads sa t by
    simp only [containsAttestationHeads, hHeads]
  unfold heldAttestationHeads
  rw [implementationInputs_low ht t, he]
  simp only [reads_low ht, attestationNamed_low ht]
  congr 3
  funext x r
  obtain ⟨hok, hv⟩ := ht.taskOf x.task
  generalize Workflow.taskOf sb.tasks x.task = p at hok hv
  generalize Workflow.taskOf sa.tasks x.task = q at hok hv
  obtain ⟨u, ok⟩ := p
  obtain ⟨v, ok'⟩ := q
  dsimp only at hok hv ⊢
  subst hok
  rcases hv with hv | hv | hv
  · rw [hv]
  · rw [hv.2.2.2.1]
  · subst hv; rfl

theorem neededAttestationHeads_low {sa sb : State} (ht : LowerLe sa.tasks sb.tasks)
    (he : sb.evidence = sa.evidence) (t : Task) : neededAttestationHeads sb t = neededAttestationHeads sa t := by
  unfold neededAttestationHeads
  rw [implementationInputs_low ht t, he]
  simp only [reads_low ht, attestationNamed_low ht]
  congr 3
  funext x r
  obtain ⟨hok, hv⟩ := ht.taskOf x.task
  generalize Workflow.taskOf sb.tasks x.task = p at hok hv
  generalize Workflow.taskOf sa.tasks x.task = q at hok hv
  obtain ⟨u, ok⟩ := p
  obtain ⟨v, ok'⟩ := q
  dsimp only at hok hv ⊢
  subst hok
  rcases hv with hv | hv | hv
  · rw [hv]
  · rw [hv.2.2.2.1]
  · subst hv; rfl

/-- A read's inputs are ready only where the join is. -/
theorem joinReady_of_readInputs {s : State} {t : Task} (h : (readInputs s t).2 = true) :
    (joinInputs s.tasks t).2 = true := by
  rw [joinReady_eq_workReady]
  unfold readInputs at h
  revert h
  generalize workInputs s.tasks t = p
  obtain ⟨inputs, ready⟩ := p
  cases ready
  · simp
  · intro _; rfl

theorem readInputs_low {sa sb : State} (ht : LowerLe sa.tasks sb.tasks) (he : sb.evidence = sa.evidence) (t : Task)
    (hr : (joinInputs sb.tasks t).2 = true) : readInputs sb t = readInputs sa t := by
  unfold readInputs
  rw [workInputs_low ht t ((joinReady_eq_workReady sb.tasks t).symm.trans hr), neededAttestationHeads_low ht he t]

/-- Where a read's inputs are ready on `sb`, a read of `t`'s own head stands on `sb` exactly where it stands on `sa`. -/
theorem readStands_low {sa sb : State} (ht : LowerLe sa.tasks sb.tasks) (he : sb.evidence = sa.evidence) (t : Task)
    (hr : (readInputs sb t).2 = true) : readStands sb t = readStands sa t := by
  unfold readStands
  rw [readInputs_low ht he t (joinReady_of_readInputs hr)]

/-- A pass that is stale on `sb` is stale on `sa` too. -/
theorem passMoved_low {sa sb : State} (ht : LowerLe sa.tasks sb.tasks) (he : sb.evidence = sa.evidence)
    (t : Task) (hm : passMoved sb t = true) : passMoved sa t = true := by
  unfold passMoved at hm ⊢
  simp only [Bool.and_eq_true] at hm ⊢
  obtain ⟨⟨hp, hr⟩, hmove⟩ := hm
  have hready : (readInputs sb t).2 = true := by
    unfold readStands at hr
    simp only [Bool.and_eq_true] at hr
    exact hr.1.1.1
  refine ⟨⟨hp, ?_⟩, hmove⟩
  rw [← readStands_low ht he t hready]
  exact hr

theorem readLacksInput_low {sa sb : State} (ht : LowerLe sa.tasks sb.tasks) (he : sb.evidence = sa.evidence)
    (t : Task) (h : readLacksInput sb t = true) : readLacksInput sa t = true := by
  unfold readLacksInput at h ⊢
  simp only [Bool.and_eq_true] at h ⊢
  obtain ⟨⟨⟨h1, h2⟩, h3⟩, h4⟩ := h
  have hr : (readInputs sb t).2 = true := by
    unfold readStands at h3
    simp only [Bool.and_eq_true] at h3
    exact h3.1.1.1
  have hj := joinReady_of_readInputs hr
  refine ⟨⟨⟨h1, inputsDone_low ht t h2⟩, by rw [← readStands_low ht he t hr]; exact h3⟩, ?_⟩
  rw [← joinedCurrent_low ht t hj, ← containsAttestationHeads_low ht he t]
  exact h4

private theorem readReady_of_readStands {s : State} {t : Task} (h : readStands s t = true) :
    (readInputs s t).2 = true := by
  unfold readStands at h
  simp only [Bool.and_eq_true] at h
  exact h.1.1.1

private theorem gateReadLacksHead_low {sa sb : State} (ht : LowerLe sa.tasks sb.tasks)
    (he : sb.evidence = sa.evidence) (t : Task) (h : gateReadLacksHead sb t = true) :
    gateReadLacksHead sa t = true := by
  unfold gateReadLacksHead at h ⊢
  simp only [Bool.and_eq_true] at h ⊢
  obtain ⟨⟨⟨⟨⟨hs, hw⟩, hm⟩, hd⟩, hr⟩, hl⟩ := h
  rw [← readStands_low ht he t (readReady_of_readStands hr), ← containsAttestationHeads_low ht he t]
  exact ⟨⟨⟨⟨⟨hs, hw⟩, hm⟩, inputsDone_low ht t hd⟩, hr⟩, hl⟩

/-- A run of the task's id at its place stands exactly where some run names that task and place. -/
theorem latestRunAt_ran (runs : List Run) (task : String) (place : Int64) :
    (latestRunAt runs task place).2 = runs.any (fun r => r.task == task && r.place == place) := by
  unfold latestRunAt
  simp only [Id.run_bind]
  suffices H : ∀ (l : List Run) (f : Run) (ran : Bool),
      (Id.run (forIn l (f, ran) fun run (r : Run × Bool) =>
        if (run.task == task && run.place == place && (!r.2 || decide (run.entry > r.1.entry))) = true then
          (pure (ForInStep.yield (run, true)) : Id (ForInStep (Run × Bool)))
        else pure (ForInStep.yield r))).2 = (ran || l.any (fun r => r.task == task && r.place == place)) by
    exact H runs default false
  intro l
  induction l with
  | nil => intro f ran; simp
  | cons x l ih =>
    intro f ran
    rw [List.forIn_cons]
    by_cases hc : (x.task == task && x.place == place && (!ran || decide (x.entry > f.entry))) = true
    · simp only [hc, ↓reduceIte]
      refine Eq.trans (ih x true) ?_
      simp only [Bool.and_eq_true] at hc
      simp [List.any_cons, hc.1.1, hc.1.2]
    · simp only [hc, Bool.false_eq_true, ↓reduceIte]
      refine Eq.trans (ih f ran) ?_
      rw [List.any_cons]
      cases ran
      · have hx : (x.task == task && x.place == place) = false := by simpa using hc
        simp [hx]
      · simp

theorem unreadable_low {sa sb : State} (ht : LowerLe sa.tasks sb.tasks) (he : sb.evidence = sa.evidence)
    (hr : ∀ r ∈ sa.runs, ∃ r' ∈ sb.runs, r'.task = r.task ∧ r'.place = r.place)
    (t : Task) (h : unreadable sb t = true) : unreadable sa t = true := by
  unfold unreadable at h ⊢
  simp only [Bool.and_eq_true, Bool.not_eq_true'] at h ⊢
  obtain ⟨⟨⟨h1, h2⟩, h4⟩, h3⟩ := h
  refine ⟨⟨⟨inputsDone_low ht t h1, ?_⟩, ?_⟩, ?_⟩
  · rw [← readInputs_low ht he t (joinReady_of_readInputs h2)]; exact h2
  · rw [← readStands_low ht he t h2]; exact h4
  rw [latestRunAt_ran] at h3 ⊢
  rw [List.any_eq_false] at h3 ⊢
  intro r hrm hm
  obtain ⟨r', hr', ht', hp'⟩ := hr r hrm
  apply h3 r' hr'
  simp only [Bool.and_eq_true, beq_iff_eq] at hm ⊢
  exact ⟨ht'.trans hm.1, hp'.trans hm.2⟩

/-- What the last pass's cases read of the other tasks and of the state: `sb` is `sa` with some tasks lowered or held,
the same plan, tree, evidence, and every run of `sa` standing at its task and place. -/
structure Low (sa sb : State) : Prop where
  tasks : LowerLe sa.tasks sb.tasks
  attests : sb.attests = sa.attests
  lingers : sb.lingers = sa.lingers
  evidence : sb.evidence = sa.evidence
  runs : ∀ r ∈ sa.runs, ∃ r' ∈ sb.runs, r'.task = r.task ∧ r'.place = r.place

/-- A task the last pass returns on `sb` it returns on `sa`. -/
theorem returnsLacking_low {sa sb : State} (h : Low sa sb) (t : Task) (hl : returnsLacking sb t = true) :
    returnsLacking sa t = true := by
  unfold returnsLacking at hl ⊢
  rw [h.attests, h.lingers] at hl
  simp only [Bool.and_eq_true, Bool.or_eq_true] at hl ⊢
  obtain ⟨hA, hE⟩ := hl
  refine ⟨hA, ?_⟩
  rcases hE with (hE | ⟨hi, hu⟩) | ⟨hi, hm⟩
  · exact Or.inl (Or.inl (readLacksInput_low h.tasks h.evidence t hE))
  · exact Or.inl (Or.inr ⟨hi, unreadable_low h.tasks h.evidence h.runs t hu⟩)
  · exact Or.inr ⟨hi, passMoved_low h.tasks h.evidence t hm⟩

/-- A task the last pass rejoins on `sb` it rejoins on `sa`. -/
theorem rejoinsUnread_low {sa sb : State} (h : Low sa sb) (t : Task) (hl : rejoinsUnread sb t = true) :
    rejoinsUnread sa t = true := by
  unfold rejoinsUnread at hl ⊢
  rw [h.attests, h.lingers] at hl
  simp only [Bool.and_eq_true, Bool.or_eq_true] at hl ⊢
  obtain ⟨hA, hcases⟩ := hl
  rcases hcases with (hu | hg) | hm
  · exact ⟨hA, Or.inl (Or.inl (unreadable_low h.tasks h.evidence h.runs t hu))⟩
  · exact ⟨hA, Or.inl (Or.inr (gateReadLacksHead_low h.tasks h.evidence t hg))⟩
  · exact ⟨hA, Or.inr (passMoved_low h.tasks h.evidence t hm)⟩

private theorem readReady_of_rejoinsUnread {s : State} {t : Task} (h : rejoinsUnread s t = true) :
    (readInputs s t).2 = true := by
  unfold rejoinsUnread at h
  simp only [Bool.and_eq_true, Bool.or_eq_true] at h
  rcases h.2 with (hu | hg) | hm
  · unfold unreadable at hu
    simp only [Bool.and_eq_true] at hu
    exact hu.1.1.2
  · unfold gateReadLacksHead at hg
    simp only [Bool.and_eq_true] at hg
    exact readReady_of_readStands hg.1.2
  · unfold passMoved at hm
    simp only [Bool.and_eq_true] at hm
    exact readReady_of_readStands hm.1.2

/-- Where the output can read `t`'s inputs, both states make the same stall decision for `t`. -/
private theorem stallsAtGate_low {sa sb : State} (h : Low sa sb) (hg : sb.generation = sa.generation)
    (t : Task) (hr : (readInputs sb t).2 = true) : stallsAtGate sb t = stallsAtGate sa t := by
  unfold stallsAtGate gateSnapshotSame passMoved
  rw [hg, readInputs_low h.tasks h.evidence t (joinReady_of_readInputs hr), readStands_low h.tasks h.evidence t hr]

/-! ## The last pass leaves no return and no rejoin for the next -/

/-- A task neither passed nor waiting for attestation is no case of the last pass. -/
theorem no_case {s : State} {Y : Task} (hs : Y.state ≠ TaskPassed)
    (hw : Y.state = TaskRunning → Y.wait ≠ WaitAttestation) :
    returnsLacking s Y = false ∧ rejoinsUnread s Y = false := by
  have hp : (Y.state == TaskPassed) = false := by simpa using hs
  have hc : (Y.state == TaskPassed || Y.state == TaskRunning && Y.wait == WaitAttestation && merges Y) = false := by
    rw [hp, Bool.false_or]
    cases h2 : (Y.state == TaskRunning)
    · rfl
    · have hw' : (Y.wait == WaitAttestation) = false := by simpa using hw (by simpa using h2)
      rw [hw']; rfl
  refine ⟨?_, ?_⟩
  · unfold returnsLacking
    rw [hc]
    simp
  · unfold rejoinsUnread
    rw [hc]
    simp

theorem stepsPassed_of_state {Y : Task} (h : Y.state = TaskRunning ∨ Y.state = TaskAwaitingChildren) :
    stepsPassed Y = false := by
  unfold stepsPassed
  rcases h with h | h <;> rw [h] <;> decide

theorem int64_succ_ne' (a : Int64) : a + 1 ≠ a := by
  intro h
  have := congrArg Int64.toBitVec h
  simp at this

/-- What the last pass leaves of task `j`: unchanged; lowered and no case of the next pass; held while a task
verifies; or unchanged with the exact stall marker recorded (`StalledBy`). -/
theorem lacking_task (st : Stepping) (hc : Contract st.s) (j : Nat) :
    (returnLacking st).s.tasks.getD j default = st.s.tasks.getD j default ∨
      (Lowered (st.s.tasks.getD j default) ((returnLacking st).s.tasks.getD j default) ∧
        (returnLacking st).s.tasks.getD j default ≠ st.s.tasks.getD j default ∧
        ∀ s : State, returnsLacking s ((returnLacking st).s.tasks.getD j default) = false ∧
          rejoinsUnread s ((returnLacking st).s.tasks.getD j default) = false) ∨
      ((returnLacking st).s.tasks.getD j default = Waited (st.s.tasks.getD j default) ∧
        (returnsLacking st.s (st.s.tasks.getD j default) = true ∨
          rejoinsUnread st.s (st.s.tasks.getD j default) = true) ∧
        aTaskVerifies st.s.tasks = true) ∨ StalledBy st.s (returnLacking st)
          (st.s.tasks.getD j default) ((returnLacking st).s.tasks.getD j default) := by
  obtain ⟨-, hall, -, -⟩ := returnLacking_spec st hc
  have hKD := KeepsDone.returnLacking (KeepsDone.refl st hc.1)
  generalize hX : st.s.tasks.getD j default = X
  generalize hY : (returnLacking st).s.tasks.getD j default = Y
  by_cases hj : j < st.s.tasks.length
  · cases hv : aTaskVerifies st.s.tasks
    case true =>
      obtain ⟨L, hL, -, -, hallV, -⟩ := returnLacking_verifying_full st hc.1 hv
      obtain ⟨-, -, hcase, hnone⟩ := hallV j hj
      have hYL : L.getD j default = Y := by rw [← hY, hL]
      rw [hX, hYL] at hcase hnone
      by_cases hrq : returnsLacking st.s X = true ∨ rejoinsUnread st.s X = true
      · rcases hcase hrq with h | h
        · exact Or.inl h
        · rcases verifyingHeld_cases X with h' | h'
          · exact Or.inl (h.trans h')
          · exact Or.inr (Or.inr (Or.inl ⟨h.trans h', hrq, rfl⟩))
      · simp only [not_or, Bool.not_eq_true] at hrq
        exact Or.inl (hnone hrq.1 hrq.2)
    case false =>
    obtain ⟨hR, hJ, hS, hU⟩ := hall j hj
    rw [hX, hY] at hR hJ hS hU
    have hsh : DoneOnly.shape Y = DoneOnly.shape X := by
      have := (hKD.task j).1
      rw [hY, hX] at this
      exact this
    obtain ⟨hid, hneeds, hline⟩ := DoneOnly.shape_eq hsh
    by_cases hr : returnsLacking st.s X = true
    · obtain ⟨hret, -, hpH, hst, hwt⟩ := hR hr hv
      have hpass : Y.pass = X.pass + 1 := by
        have := congrArg (fun k : String × Int64 × Int64 × List LineStep => k.2.2.1) hret
        simpa [Rows.key] using this
      refine Or.inr (Or.inl ⟨⟨hid, hneeds, hline, hpH, stepsPassed_of_state hst⟩, fun he => ?_, fun s => no_case ?_ ?_⟩)
      · rw [he] at hpass; exact int64_succ_ne' _ hpass.symm
      · rcases hst with h | h <;> rw [h] <;> decide
      · intro hrun
        rcases hwt with h | h <;> rw [h] <;> decide
    · by_cases hq : rejoinsUnread st.s X = true
      · cases hs : stallsAtGate st.s X
        case true => exact Or.inr (Or.inr (Or.inr (hS hq hv hs)))
        case false =>
          by_cases hok : (stepAt X (firstAttesting X)).2 = true
          · have hYr := (hJ hq hv hs).1 hok
            subst hYr
            refine Or.inr (Or.inl ⟨⟨rfl, rfl, rfl, rfl, rejoined_stepsPassed X⟩, fun he => ?_, fun s => no_case ?_ ?_⟩)
            · have := congrArg Task.pass he
              exact int64_succ_ne' _ this
            · show TaskRunning ≠ TaskPassed; decide
            · intro _; show WaitJoin ≠ WaitAttestation; decide
          · exact Or.inl ((hJ hq hv hs).2 (by simpa using hok))
      · exact Or.inl (hU (by simpa using hr) (by simpa using hq))
  · left
    rw [← hX, ← hY]
    have h1 : (returnLacking st).s.tasks.length ≤ j := by rw [hKD.2.2.2.1]; omega
    simp [List.getD_eq_getElem?_getD, List.getElem?_eq_none h1, List.getElem?_eq_none (Nat.le_of_not_lt hj)]

/-- The last pass's output is its input with some tasks lowered or held, the same plan, tree and evidence, and every
run of the input standing at its task and place. -/
theorem lacking_low (st : Stepping) (hc : Contract st.s) : Low st.s (returnLacking st).s := by
  have hKD := KeepsDone.returnLacking (KeepsDone.refl st hc.1)
  have hK := SettleKeeps.Kept.returnLacking (SettleKeeps.Kept.refl st)
  refine ⟨⟨hKD.2.2.2.1.symm, fun j => ?_⟩, hKD.2.1, hK.2.2.2.1, hKD.2.2.1, RunsAt.returnLacking (RunsAt.refl st)⟩
  rcases lacking_task st hc j with h | ⟨h, -, -⟩ | ⟨h, -, -⟩ | h
  · exact Or.inl h
  · exact Or.inr (Or.inl h)
  · exact Or.inr (Or.inr h)
  · exact Or.inl h.1

/-- **The last pass creates no case of its own.** Every task the output returns or rejoins is the input's task at its
index, unchanged or, while a task verifies, held waiting for that verifying, which the input returns or rejoins. -/
theorem returnLacking_no_new_case (st : Stepping) (hc : Contract st.s) (j : Nat) :
    (returnsLacking (returnLacking st).s ((returnLacking st).s.tasks.getD j default) = true →
      ((returnLacking st).s.tasks.getD j default = st.s.tasks.getD j default ∨
        (returnLacking st).s.tasks.getD j default = Waited (st.s.tasks.getD j default) ∧
          aTaskVerifies st.s.tasks = true) ∧
        returnsLacking st.s (st.s.tasks.getD j default) = true) ∧
    (rejoinsUnread (returnLacking st).s ((returnLacking st).s.tasks.getD j default) = true →
      ((returnLacking st).s.tasks.getD j default = st.s.tasks.getD j default ∨
        (returnLacking st).s.tasks.getD j default = Waited (st.s.tasks.getD j default) ∧
          aTaskVerifies st.s.tasks = true) ∧
        rejoinsUnread st.s (st.s.tasks.getD j default) = true) := by
  have hL := lacking_low st hc
  let X := st.s.tasks.getD j default
  let Y := (returnLacking st).s.tasks.getD j default
  have same (he : Y = X) :
      (returnsLacking (returnLacking st).s Y = true → returnsLacking st.s X = true) ∧
      (rejoinsUnread (returnLacking st).s Y = true → rejoinsUnread st.s X = true) := by
    rw [he]
    exact ⟨returnsLacking_low hL X, rejoinsUnread_low hL X⟩
  rcases lacking_task st hc j with he | ⟨-, -, hno⟩ | ⟨he, hr | hq, hv⟩ | hs
  · exact ⟨fun h => ⟨Or.inl he, (same he).1 h⟩, fun h => ⟨Or.inl he, (same he).2 h⟩⟩
  · refine ⟨fun h => ?_, fun h => ?_⟩
    · rw [(hno _).1] at h; exact absurd h (by decide)
    · rw [(hno _).2] at h; exact absurd h (by decide)
  · refine ⟨fun _ => ⟨Or.inr ⟨he, hv⟩, hr⟩, fun h => ?_⟩
    have hi := not_implements_of_rejoinsUnread h
    rw [he] at hi
    have hi' : implements (st.s.tasks.getD j default) = false := hi
    rw [implements_of_returnsLacking hr] at hi'
    exact absurd hi' (by decide)
  · refine ⟨fun h => ?_, fun _ => ⟨Or.inr ⟨he, hv⟩, hq⟩⟩
    have hi := implements_of_returnsLacking h
    rw [he] at hi
    have hi' : implements (st.s.tasks.getD j default) = true := hi
    rw [not_implements_of_rejoinsUnread hq] at hi'
    exact absurd hi' (by decide)
  · exact ⟨fun h => ⟨Or.inl hs.1, (same hs.1).1 h⟩, fun h => ⟨Or.inl hs.1, (same hs.1).2 h⟩⟩

/-- A forward read due in the next pass's fallback was already asked by the first pass. -/
theorem returnLacking_forward_asked (st : Stepping) (hc : Contract st.s) (t : Task)
    (ht : t ∈ (returnLacking st).s.tasks)
    (hr : (returnsLacking (returnLacking st).s t && lastImplementation t != 0) = false)
    (hq : (rejoinsUnread (returnLacking st).s t && !t.line.isEmpty) = false)
    (hf : (forwardWaits (returnLacking st).s t).2 = true) :
    (returnLacking st).effects.any (fun e => e.kind == EffectReadForward &&
      e.forward == { task := t.id, «from» := (forwardWaits (returnLacking st).s t).1, to := t.pullHead }) = true := by
  have hlow := lacking_low st hc
  exact returnLacking_forward_asked_of_flags st hc hlow.attests hlow.lingers t ht hr hq hf

/-- While a task verifies, one still does after the last pass: the pass leaves or holds each task, and a hold keeps its
state. -/
theorem lacking_verifies (st : Stepping) (hc : Contract st.s) (hv : aTaskVerifies st.s.tasks = true) :
    aTaskVerifies (returnLacking st).s.tasks = true := by
  obtain ⟨L, hL, -, hids, hallV, -⟩ := returnLacking_verifying_full st hc.1 hv
  rw [hL]
  show aTaskVerifies L = true
  obtain ⟨m, hm, hmv⟩ := verifying_at hv
  have hlen : L.length = st.s.tasks.length := by simpa using congrArg List.length hids
  refine verifies_at (by rw [hlen]; exact hm) ?_
  obtain ⟨-, -, hcase, hnone⟩ := hallV m hm
  by_cases hrq : returnsLacking st.s (st.s.tasks.getD m default) = true ∨
      rejoinsUnread st.s (st.s.tasks.getD m default) = true
  · rcases hcase hrq with h | h
    · rw [h]; exact hmv
    · rw [h]; unfold verifyingHeld; split <;> exact hmv
  · simp only [not_or, Bool.not_eq_true] at hrq
    rw [hnone hrq.1 hrq.2]; exact hmv

/-- Neither lowering a task nor holding it introduces a new verifier. -/
private theorem lacking_not_verifies (st : Stepping) (hc : Contract st.s) (hv : aTaskVerifies st.s.tasks = false) :
    aTaskVerifies (returnLacking st).s.tasks = false := by
  apply Bool.eq_false_iff.mpr
  intro hOut
  obtain ⟨j, hj, hjv⟩ := verifying_at hOut
  have hL := (lacking_low st hc).tasks
  have hj' : j < st.s.tasks.length := by rw [hL.1]; exact hj
  rcases hL.2 j with he | hl | he
  · exact (Bool.eq_false_iff.mp hv) (verifies_at hj' (he ▸ hjv))
  · -- `rw` keeps the `getD` form `hjv` names, which `simp` would rewrite to `getElem?` first
    have hp : stepsPassed ((returnLacking st).s.tasks.getD j default) = true := by
      unfold stepsPassed
      rw [hjv]
      decide
    rw [hl.2.2.2.2] at hp
    exact absurd hp (by decide)
  · rw [he] at hjv
    exact (Bool.eq_false_iff.mp hv) (verifies_at hj' hjv)

/-- While a task verifies, the last pass holds each task it would rejoin whose first attesting place is on its line
(`SettleAttest.returnLacking_verifying_full`). -/
theorem lacking_rejoin_held (st : Stepping) (hc : Contract st.s) (hv : aTaskVerifies st.s.tasks = true) {j : Nat}
    (hj : j < st.s.tasks.length) (hq : rejoinsUnread st.s (st.s.tasks.getD j default) = true)
    (hok : (stepAt (st.s.tasks.getD j default) (firstAttesting (st.s.tasks.getD j default))).2 = true) :
    (returnLacking st).s.tasks.getD j default = verifyingHeld (st.s.tasks.getD j default) := by
  obtain ⟨L, hL, -, -, hallV, -⟩ := returnLacking_verifying_full st hc.1 hv
  rw [hL]
  have hni := not_implements_of_rejoinsUnread hq
  refine (hallV j hj).2.1 hq (Or.inl ?_) hni hok
  cases h : returnsLacking st.s (st.s.tasks.getD j default)
  · rfl
  · have hi := implements_of_returnsLacking h
    rw [hni] at hi
    exact absurd hi (by decide)

/-- A task its pass holds for a verifying (`verifyingHeld`) is held already or not holdable. -/
theorem held_settled {t : Task} (h : t = verifyingHeld t) : holdable t = false ∨ t.wait = WaitVerifying := by
  unfold verifyingHeld at h
  by_cases hho : holdable t = true
  · rw [if_pos hho] at h
    exact Or.inr (by rw [h])
  · exact Or.inl (by simpa using hho)

/-- One more last pass, with nothing between, changes nothing: the single pass is enough. -/
theorem returnLacking_again (st : Stepping) (hc : Contract st.s) :
    returnLacking (returnLacking st) = returnLacking st := by
  have hKD := KeepsDone.returnLacking (KeepsDone.refl st hc.1)
  have hN : ((returnLacking st).s.tasks.map (·.id)).Nodup := by rw [hKD.ids]; exact hc.1
  apply returnLacking_noop _ hN (hF := by
    intro t ht hr hq hf
    exact returnLacking_forward_asked st hc t ht hr hq hf)
  intro t ht
  obtain ⟨j, hj, hjt⟩ := List.getElem_of_mem ht
  have hget : (returnLacking st).s.tasks.getD j default = t := by simp [List.getD_eq_getElem?_getD, hj, hjt]
  obtain ⟨hR, hJ⟩ := returnLacking_no_new_case st hc j
  rw [hget] at hR hJ
  obtain ⟨hlen, hall, -, hTold⟩ := returnLacking_spec st hc
  have hj' : j < st.s.tasks.length := by rw [← hlen]; exact hj
  obtain ⟨hRet, hRej, hStall, -⟩ := hall j hj'
  refine ⟨fun hrl hli => ?_, fun hq => ?_⟩
  · obtain ⟨he, hr0⟩ := hR hrl
    cases hv : aTaskVerifies st.s.tasks
    case false =>
      rcases he with he | ⟨-, hv'⟩
      · obtain ⟨hret, -⟩ := hRet hr0 hv
        rw [hget, ← he] at hret
        have := congrArg (fun k : String × Int64 × Int64 × List LineStep => k.2.2.1) hret
        simp only [Rows.key] at this
        exact absurd this.symm (int64_succ_ne' _)
      · rw [hv] at hv'; exact absurd hv' (by decide)
    case true =>
    refine ⟨lacking_verifies st hc hv, ?_⟩
    rcases he with he | ⟨he, -⟩
    · obtain ⟨L, hL, -, -, hallV, -⟩ := returnLacking_verifying_full st hc.1 hv
      have hh := (hallV j hj').1 hr0 (by rw [← he]; exact hli)
      have htL : t = L.getD j default := by rw [← hget, hL]
      have ht2 := htL.trans hh
      rw [← he] at ht2
      exact held_settled ht2
    · exact Or.inr (by rw [he]; rfl)
  · obtain ⟨he, hq0⟩ := hJ hq
    rcases he with he | ⟨he, hv⟩
    · cases hv : aTaskVerifies st.s.tasks
      case true =>
        have hV := lacking_verifies st hc hv
        refine ⟨fun hs => by simp [hV] at hs, fun _ => ?_⟩
        cases hok : (stepAt t (firstAttesting t)).2
        · exact Or.inl rfl
        · have hh := lacking_rejoin_held st hc hv hj' hq0 (by rw [← he]; exact hok)
          rw [hget, ← he] at hh
          exact Or.inr ⟨hV, held_settled hh⟩
      case false =>
        have hV := lacking_not_verifies st hc hv
        have hS := (stallsAtGate_low (lacking_low st hc) hTold.2.2 t (readReady_of_rejoinsUnread hq)).trans
          (congrArg (stallsAtGate st.s) he)
        refine ⟨fun hs => ?_, fun hs => ?_⟩
        · have hs0 : stallsAtGate st.s (st.s.tasks.getD j default) = true := by simpa [hV, hS] using hs
          refine ⟨?_, fun hf => ?_⟩
          · rw [gateStalledTold_congr t hTold.2.1 hTold.2.2, he]
            exact (hStall hq0 hv hs0).2
          · -- the first pass told that stall, then asked its due forward read
            have hlow := lacking_low st hc
            rw [he] at hf ⊢
            exact returnLacking_stall_forward_asked st hc hlow.attests hlow.lingers hj' hq0 hv hs0 hf
        · have hs0 : stallsAtGate st.s (st.s.tasks.getD j default) = false := by simpa [hV, hS] using hs
          cases hok : (stepAt t (firstAttesting t)).2
          · exact Or.inl rfl
          · have hrj := (hRej hq0 hv hs0).1 (by rw [← he]; exact hok)
            rw [hget, ← he] at hrj
            exact absurd (congrArg Task.pass hrj).symm (int64_succ_ne' _)
    · have hV := lacking_verifies st hc hv
      exact ⟨fun hs => by simp [hV] at hs, fun _ => Or.inr ⟨hV, Or.inr (by rw [he]; rfl)⟩⟩

/-- info: 'Workflow.LackingOnce.returnLacking_no_new_case' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms returnLacking_no_new_case
/-- info: 'Workflow.LackingOnce.returnLacking_again' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms returnLacking_again

end Workflow.LackingOnce
