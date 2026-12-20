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

theorem RunsAt.refl (a : Stepping) : RunsAt a a := fun r hr => ⟨r, hr, rfl, rfl⟩

theorem runs_emit {st : Stepping} {f : Effect} (h : RunsAt a st) : RunsAt a (emit st f).2 := h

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
    {mergeCannotLand : Bool} {effects : List Effect} {at_ : Core.Time} (h : RunsAt a x) :
    RunsAt a ⟨⟨issue, tree, generation, owner, lingers, mergerOwed, receipts, attests, evidence, told,
      pullRequest, implementer, movedAt, tasks, x.s.runs, rows, applied, owed, lastEffect, planRoles, outOfWorkflow,
      ownArchitect, childrenWait, childrenWaitedAt, openChildren, beneath, resting, linked, closeHeld, entries,
      agentWaiters, runningAgentsKnown, runningAgents, openRuns, treeWaits, mergeCannotLand⟩,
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
    {mergeCannotLand : Bool} {effects : List Effect} {at_ : Core.Time} (h : RunsAt a x) :
    RunsAt a ⟨⟨issue, tree, generation, owner, lingers, mergerOwed, receipts, attests, evidence, told,
      pullRequest, implementer, movedAt, tasks, putRun x.s.runs run, rows, applied, owed, lastEffect, planRoles,
      outOfWorkflow, ownArchitect, childrenWait, childrenWaitedAt, openChildren, beneath, resting, linked, closeHeld,
      entries, agentWaiters, runningAgentsKnown, runningAgents, openRuns, treeWaits, mergeCannotLand⟩,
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
    {mergeCannotLand : Bool} {effects : List Effect} {at_ : Core.Time} (h : RunsAt a x) :
    RunsAt a ⟨⟨issue, tree, generation, owner, lingers, mergerOwed, receipts, attests, evidence, told,
      pullRequest, implementer, movedAt, tasks, x.s.runs.map (fun run => { run with beforeWait := true }), rows, applied,
      owed, lastEffect, planRoles, outOfWorkflow, ownArchitect, childrenWait, childrenWaitedAt, openChildren, beneath,
      resting, linked, closeHeld, entries, agentWaiters, runningAgentsKnown, runningAgents, openRuns, treeWaits,
      mergeCannotLand⟩, effects, at_⟩ := by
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
    (h : RunsAt a st) : RunsAt a (awaitChildren st ti t mb c n) := by
  runs_unfold [Workflow.awaitChildren]
  repeat' runs_step

theorem RunsAt.holdsStart {st : Stepping} {t : Task} {mb : Bool} {c : Handoff} {n : Notice} (h : RunsAt a st) :
    RunsAt a (holdsStart st t mb c n).2 := by
  show RunsAtP a _
  runs_unfold [Workflow.holdsStart]
  repeat' runs_step

theorem RunsAt.takeMerge {st : Stepping} {t : Task} {line : LineStep} {claim : String} {n : Notice}
    (h : RunsAt a st) : RunsAt a (takeMerge st t line claim n) := by
  runs_unfold [Workflow.takeMerge]
  repeat' runs_step

theorem RunsAt.enterReady {st : Stepping} {t : Task} {step : LineStep} {claim reason : String} {mb fromAgent : Bool}
    {c : Handoff} {n : Notice} {failed : FailedInput} (h : RunsAt a st) :
    RunsAt a (enterReady st t step claim mb c reason n fromAgent failed) := by
  runs_unfold [Workflow.enterReady]
  repeat' runs_step

theorem RunsAt.enter {st : Stepping} {t : Task} {mb : Bool} {c : Handoff} {reason : String} {n : Notice}
    (h : RunsAt a st) : RunsAt a (enter st t mb c reason n) := by
  runs_unfold [Workflow.enter]
  repeat' runs_step

theorem RunsAt.setAgentWaitFailure {st : Stepping} {episode : Core.EffectID} {failed : FailedInput}
    (h : RunsAt a st) : RunsAt a (setAgentWaitFailure st episode failed) := by
  obtain ⟨ws, hr⟩ := setAgentWaitFailure_eq st episode failed
  rw [hr]; exact h

theorem RunsAt.returnInput {st : Stepping} {id : String} {place : Int64} {why : FailedInput} {c : Handoff}
    (h : RunsAt a st) : RunsAt a (returnInput st id place why c) := by
  runs_unfold [Workflow.returnInput]
  repeat' runs_step

theorem RunsAt.rejoinAttester {st : Stepping} {ti : Nat} (h : RunsAt a st) : RunsAt a (rejoinAttester st ti) := by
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

/-- `b` is `a` with some tasks lowered. -/
def LowerLe (a b : List Task) : Prop :=
  a.length = b.length ∧ ∀ i, b.getD i default = a.getD i default ∨ Lowered (a.getD i default) (b.getD i default)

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
  rcases hi with hi | hi
  · rw [hi]
  · exact hf _ _ hi

theorem LowerLe.ids {a b : List Task} (h : LowerLe a b) : b.map (·.id) = a.map (·.id) :=
  h.map _ fun _ _ hl => hl.1

theorem LowerLe.taskOf {a b : List Task} (h : LowerLe a b) (id : String) :
    (Workflow.taskOf b id).2 = (Workflow.taskOf a id).2 ∧
      ((Workflow.taskOf b id).1 = (Workflow.taskOf a id).1 ∨
        Lowered (Workflow.taskOf a id).1 (Workflow.taskOf b id).1) := by
  unfold Workflow.taskOf
  rw [taskIndex_ids h.ids id]
  generalize taskIndex a id = p
  obtain ⟨i, ok⟩ := p
  cases ok
  · exact ⟨rfl, Or.inl rfl⟩
  · exact ⟨rfl, h.2 i⟩

theorem LowerLe.taskOf_passed {a b : List Task} (h : LowerLe a b) (id : String)
    (hp : stepsPassed (Workflow.taskOf b id).1 = true) : Workflow.taskOf b id = Workflow.taskOf a id := by
  obtain ⟨hok, hv⟩ := h.taskOf id
  rcases hv with hv | hv
  · exact Prod.ext hv hok
  · rw [hv.2.2.2.2] at hp
    exact absurd hp (by decide)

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
      rcases hv with hv | hv
      · rw [hv]
      · exact lowered_implements hv
    have hn : u.needs = v.needs := by
      rcases hv with hv | hv
      · rw [hv]
      · exact hv.2.1
    have hfun : (fun acc need => visitInputs b fuel need acc) = (fun acc need => visitInputs a fuel need acc) := by
      funext acc need; exact ih need acc
    simp only [himp, hn, hfun]

theorem implementationInputs_low {a b : List Task} (h : LowerLe a b) (t : Task) :
    implementationInputs b t = implementationInputs a t := by
  have hneeds : b.map (fun u => u.needs.length) = a.map (fun u => u.needs.length) :=
    h.map _ fun _ _ hl => by rw [hl.2.1]
  have hfuel : needsFuel b t = needsFuel a t := by unfold needsFuel; rw [hneeds]
  unfold implementationInputs
  simp only [hfuel, visitInputs_low h]
  congr 1
  congr 1
  funext s
  congr 1
  exact forIn_congr_ids h.ids _ _ fun u v r huv => by simp only [huv]

/-- Where the join of `t` is ready on `b`, it is the same join on `a`. -/
theorem joinInputs_low {a b : List Task} (h : LowerLe a b) (t : Task) (hr : (joinInputs b t).2 = true) :
    joinInputs b t = joinInputs a t := by
  have hp := joinInputs_passed b t hr
  rw [implementationInputs_low h t] at hp
  have hids : joinIds b t = joinIds a t := by
    unfold joinIds
    rw [implementationInputs_low h t]
    exact List.filter_congr fun id hid => by rw [h.taskOf_passed id (hp id hid)]
  unfold joinInputs
  rw [hids]
  dsimp only
  congr 2
  apply forIn_congr_mem
  intro id hid r
  rw [h.taskOf_passed id (hp id (List.mem_filter.mp hid).1)]

theorem joinedCurrent_low {a b : List Task} (h : LowerLe a b) (t : Task) (hr : (joinInputs b t).2 = true) :
    joinedCurrent b t = joinedCurrent a t := by
  unfold joinedCurrent
  rw [joinInputs_low h t hr]

theorem inputsDone_low {a b : List Task} (h : LowerLe a b) (t : Task) (hd : inputsDone b t = true) :
    inputsDone a t = true := by
  unfold inputsDone at hd ⊢
  rw [List.all_eq_true] at hd ⊢
  intro id hid
  have hb := hd id hid
  obtain ⟨hok, hv⟩ := h.taskOf id
  rcases hv with hv | hv
  · rw [← hok, ← hv]; exact hb
  · rw [lowered_inputDone hv] at hb
    simp at hb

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
      rcases hv with hv | hv
      · rw [hv]
      · exact hv.2.1
    simp only [hn, ih]

theorem reads_low {a b : List Task} (h : LowerLe a b) (fr to : String) : reads b fr to = reads a fr to := by
  have hneeds : b.map (fun u => u.needs.length) = a.map (fun u => u.needs.length) :=
    h.map _ fun _ _ hl => by rw [hl.2.1]
  unfold reads
  rw [hneeds, visitReads_low h]

theorem heldAttestationHeads_low {sa sb : State} (ht : LowerLe sa.tasks sb.tasks)
    (he : sb.evidence = sa.evidence) (t : Task) : heldAttestationHeads sb t = heldAttestationHeads sa t := by
  unfold heldAttestationHeads
  rw [implementationInputs_low ht t, he]
  simp only [reads_low ht]
  congr 3
  funext x r
  obtain ⟨hok, hv⟩ := ht.taskOf x.task
  generalize Workflow.taskOf sb.tasks x.task = p at hok hv
  generalize Workflow.taskOf sa.tasks x.task = q at hok hv
  obtain ⟨u, ok⟩ := p
  obtain ⟨v, ok'⟩ := q
  dsimp only at hok hv ⊢
  subst hok
  rcases hv with hv | hv
  · rw [hv]
  · rw [hv.2.2.2.1]

theorem containsAttestationHeads_low {sa sb : State} (ht : LowerLe sa.tasks sb.tasks)
    (he : sb.evidence = sa.evidence) (t : Task) : containsAttestationHeads sb t = containsAttestationHeads sa t := by
  unfold containsAttestationHeads
  rw [heldAttestationHeads_low ht he t]

theorem neededAttestationHeads_low {sa sb : State} (ht : LowerLe sa.tasks sb.tasks)
    (he : sb.evidence = sa.evidence) (t : Task) : neededAttestationHeads sb t = neededAttestationHeads sa t := by
  unfold neededAttestationHeads
  rw [implementationInputs_low ht t, he]
  simp only [reads_low ht]
  congr 3
  funext x r
  obtain ⟨hok, hv⟩ := ht.taskOf x.task
  generalize Workflow.taskOf sb.tasks x.task = p at hok hv
  generalize Workflow.taskOf sa.tasks x.task = q at hok hv
  obtain ⟨u, ok⟩ := p
  obtain ⟨v, ok'⟩ := q
  dsimp only at hok hv ⊢
  subst hok
  rcases hv with hv | hv
  · rw [hv]
  · rw [hv.2.2.2.1]

/-- A read's inputs are ready exactly where the join is. -/
theorem readInputs_ready (s : State) (t : Task) : (readInputs s t).2 = (joinInputs s.tasks t).2 := by
  unfold readInputs
  generalize joinInputs s.tasks t = p
  obtain ⟨i, r⟩ := p
  cases r <;> simp

theorem readStands_ready {s : State} {t : Task} (h : readStands s t = true) : (readInputs s t).2 = true := by
  unfold readStands at h
  simp only [Bool.and_eq_true] at h
  exact h.1.1.1

theorem readInputs_low {sa sb : State} (ht : LowerLe sa.tasks sb.tasks) (he : sb.evidence = sa.evidence) (t : Task)
    (hr : (joinInputs sb.tasks t).2 = true) : readInputs sb t = readInputs sa t := by
  unfold readInputs
  rw [joinInputs_low ht t hr, neededAttestationHeads_low ht he t]

/-- Where the read's inputs are ready on `sb`, a read of `t`'s own head stands on `sb` exactly where it stands on `sa`. -/
theorem readStands_low {sa sb : State} (ht : LowerLe sa.tasks sb.tasks) (he : sb.evidence = sa.evidence) (t : Task)
    (hr : (readInputs sb t).2 = true) : readStands sb t = readStands sa t := by
  have hjr : (joinInputs sb.tasks t).2 = true := by rw [← readInputs_ready]; exact hr
  unfold readStands
  rw [readInputs_low ht he t hjr]

theorem readLacksInput_low {sa sb : State} (ht : LowerLe sa.tasks sb.tasks) (he : sb.evidence = sa.evidence)
    (t : Task) (h : readLacksInput sb t = true) : readLacksInput sa t = true := by
  unfold readLacksInput at h ⊢
  simp only [Bool.and_eq_true] at h ⊢
  obtain ⟨⟨⟨h1, h2⟩, h3⟩, h5⟩ := h
  have hr : (joinInputs sb.tasks t).2 = true := by rw [← readInputs_ready]; exact readStands_ready h3
  refine ⟨⟨⟨h1, inputsDone_low ht t h2⟩, ?_⟩, ?_⟩
  · rw [← readStands_low ht he t (readStands_ready h3)]; exact h3
  · rw [← joinedCurrent_low ht t hr, ← containsAttestationHeads_low ht he t]; exact h5

/-- A merge task at its gate whose read lacks an attestation head on `sb` lacks it on `sa` (LEGION 2026-12-18 19:40Z):
the needs, the join and the attestation heads read the other tasks only through what a lowered task keeps. -/
theorem gateReadLacksHead_low {sa sb : State} (ht : LowerLe sa.tasks sb.tasks) (he : sb.evidence = sa.evidence)
    (t : Task) (h : gateReadLacksHead sb t = true) : gateReadLacksHead sa t = true := by
  unfold gateReadLacksHead at h ⊢
  simp only [Bool.and_eq_true] at h ⊢
  obtain ⟨⟨⟨⟨⟨h1, h2⟩, h3⟩, h4⟩, h5⟩, h6⟩ := h
  refine ⟨⟨⟨⟨⟨h1, h2⟩, h3⟩, inputsDone_low ht t h4⟩, ?_⟩, ?_⟩
  · rw [← readStands_low ht he t (readStands_ready h5)]; exact h5
  · rw [← containsAttestationHeads_low ht he t]; exact h6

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
  obtain ⟨⟨⟨h1, h1'⟩, h2⟩, h3⟩ := h
  have hjr : (joinInputs sb.tasks t).2 = true := by rw [← readInputs_ready]; exact h1'
  refine ⟨⟨⟨inputsDone_low ht t h1, by rw [← readInputs_low ht he t hjr]; exact h1'⟩, ?_⟩, ?_⟩
  · rw [← readStands_low ht he t h1']; exact h2
  rw [latestRunAt_ran] at h3 ⊢
  rw [List.any_eq_false] at h3 ⊢
  intro r hrm hm
  obtain ⟨r', hr', ht', hp'⟩ := hr r hrm
  apply h3 r' hr'
  simp only [Bool.and_eq_true, beq_iff_eq] at hm ⊢
  exact ⟨ht'.trans hm.1, hp'.trans hm.2⟩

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
    returnsLacking sa t = true := by
  unfold returnsLacking at hl ⊢
  rw [h.attests, h.lingers] at hl
  simp only [Bool.and_eq_true, Bool.or_eq_true] at hl ⊢
  obtain ⟨hA, hE⟩ := hl
  refine ⟨hA, ?_⟩
  rcases hE with (hE | ⟨hi, hu⟩) | hm
  · exact Or.inl (Or.inl (readLacksInput_low h.tasks h.evidence t hE))
  · exact Or.inl (Or.inr ⟨hi, unreadable_low h.tasks h.evidence h.runs t hu⟩)
  · exact Or.inr hm

/-- A task the last pass rejoins on `sb` it rejoins on `sa`. -/
theorem rejoinsUnread_low {sa sb : State} (h : Low sa sb) (t : Task) (hl : rejoinsUnread sb t = true) :
    rejoinsUnread sa t = true := by
  unfold rejoinsUnread at hl ⊢
  rw [h.attests, h.lingers] at hl
  simp only [Bool.and_eq_true, Bool.or_eq_true] at hl ⊢
  obtain ⟨hA, hu⟩ := hl
  refine ⟨hA, ?_⟩
  rcases hu with (hu | hm) | hg
  · exact Or.inl (Or.inl (unreadable_low h.tasks h.evidence h.runs t hu))
  · exact Or.inl (Or.inr hm)
  · exact Or.inr (gateReadLacksHead_low h.tasks h.evidence t hg)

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

/-- A task the last pass rejoins passed, or waits for its attestation (at the merge's gate, LEGION 2026-12-18
08:34Z). -/
theorem rejoinsUnread_waits {s : State} {X : Task} (h : rejoinsUnread s X = true) :
    X.state = TaskPassed ∨ X.wait = WaitAttestation := by
  by_cases hp : X.state = TaskPassed
  · exact Or.inl hp
  · by_cases hw : X.wait = WaitAttestation
    · exact Or.inr hw
    · exfalso
      have h1 : (X.state == TaskPassed) = false := by simpa using hp
      have h2 : (X.wait == WaitAttestation) = false := by simpa using hw
      unfold rejoinsUnread at h
      simp [h1, h2] at h

/-- A task the last pass rejoins is not its rejoined self, which runs and waits for its join. -/
theorem rejoined_ne {s : State} {X : Task} (h : rejoinsUnread s X = true) : Rejoined X ≠ X := by
  intro he
  rcases rejoinsUnread_waits h with hp | hw
  · have := congrArg Task.state he
    rw [hp] at this
    exact absurd this (by show TaskRunning ≠ TaskPassed; decide)
  · have := congrArg Task.wait he
    rw [hw] at this
    exact absurd this (by show WaitJoin ≠ WaitAttestation; decide)

theorem stepsPassed_of_state {Y : Task} (h : Y.state = TaskRunning ∨ Y.state = TaskAwaitingChildren) :
    stepsPassed Y = false := by
  unfold stepsPassed
  rcases h with h | h <;> rw [h] <;> decide

theorem int64_succ_ne' (a : Int64) : a + 1 ≠ a := by
  intro h
  have := congrArg Int64.toBitVec h
  simp at this

/-- What the last pass leaves of task `j`: as it was, or lowered and no case of the next pass. -/
theorem lacking_task (st : Stepping) (hc : Contract st.s) (j : Nat) :
    (returnLacking st).s.tasks.getD j default = st.s.tasks.getD j default ∨
      (Lowered (st.s.tasks.getD j default) ((returnLacking st).s.tasks.getD j default) ∧
        (returnLacking st).s.tasks.getD j default ≠ st.s.tasks.getD j default ∧
        ∀ s : State, returnsLacking s ((returnLacking st).s.tasks.getD j default) = false ∧
          rejoinsUnread s ((returnLacking st).s.tasks.getD j default) = false) := by
  obtain ⟨hlen, hall, -⟩ := returnLacking_spec st hc
  have hKD := KeepsDone.returnLacking (KeepsDone.refl st hc.1)
  generalize hX : st.s.tasks.getD j default = X
  generalize hY : (returnLacking st).s.tasks.getD j default = Y
  by_cases hj : j < st.s.tasks.length
  · obtain ⟨hR, hJ, hU⟩ := hall j hj
    rw [hX, hY] at hR hJ hU
    have hsh : DoneOnly.shape Y = DoneOnly.shape X := by
      have := (hKD.task j).1
      rw [hY, hX] at this
      exact this
    obtain ⟨hid, hneeds, hline⟩ := DoneOnly.shape_eq hsh
    by_cases hr : returnsLacking st.s X = true
    · obtain ⟨hret, -, hpH, hst, hwt⟩ := hR hr
      have hpass : Y.pass = X.pass + 1 := by
        have := congrArg (fun k : String × Int64 × Int64 × List LineStep => k.2.2.1) hret
        simpa [Rows.key] using this
      refine Or.inr ⟨⟨hid, hneeds, hline, hpH, stepsPassed_of_state hst⟩, fun he => ?_, fun s => no_case ?_ ?_⟩
      · rw [he] at hpass; exact int64_succ_ne' _ hpass.symm
      · rcases hst with h | h <;> rw [h] <;> decide
      · intro hrun
        rcases hwt with h | h <;> rw [h] <;> decide
    · by_cases hq : rejoinsUnread st.s X = true
      · by_cases hok : (stepAt X (firstAttesting X)).2 = true
        · have hYr := hJ hq |>.1 hok
          subst hYr
          refine Or.inr ⟨⟨rfl, rfl, rfl, rfl, rejoined_stepsPassed X⟩, rejoined_ne hq, fun s => no_case ?_ ?_⟩
          · show TaskRunning ≠ TaskPassed; decide
          · intro _; show WaitJoin ≠ WaitAttestation; decide
        · exact Or.inl ((hJ hq).2 (by simpa using hok))
      · exact Or.inl (hU (by simpa using hr) (by simpa using hq))
  · left
    rw [← hX, ← hY]
    have h1 : (returnLacking st).s.tasks.length ≤ j := by rw [hKD.2.2.2.1]; omega
    simp [List.getD_eq_getElem?_getD, List.getElem?_eq_none h1, List.getElem?_eq_none (Nat.le_of_not_lt hj)]

/-- The last pass's output is its input with some tasks lowered, the same plan, tree and evidence, and every run of
the input standing at its task and place. -/
theorem lacking_low (st : Stepping) (hc : Contract st.s) : Low st.s (returnLacking st).s := by
  have hKD := KeepsDone.returnLacking (KeepsDone.refl st hc.1)
  have hK := SettleKeeps.Kept.returnLacking (SettleKeeps.Kept.refl st)
  refine ⟨⟨hKD.2.2.2.1.symm, fun j => ?_⟩, hKD.2.1, hK.2.2.2.1, hKD.2.2.1, RunsAt.returnLacking (RunsAt.refl st)⟩
  rcases lacking_task st hc j with h | ⟨h, -, -⟩
  · exact Or.inl h
  · exact Or.inr h

/-- **The last pass creates no case of its own.** Every task the output returns or rejoins is the input's task at its
index, unchanged, which the input returns or rejoins. -/
theorem returnLacking_no_new_case (st : Stepping) (hc : Contract st.s) (j : Nat) :
    (returnsLacking (returnLacking st).s ((returnLacking st).s.tasks.getD j default) = true →
      (returnLacking st).s.tasks.getD j default = st.s.tasks.getD j default ∧
        returnsLacking st.s (st.s.tasks.getD j default) = true) ∧
    (rejoinsUnread (returnLacking st).s ((returnLacking st).s.tasks.getD j default) = true →
      (returnLacking st).s.tasks.getD j default = st.s.tasks.getD j default ∧
        rejoinsUnread st.s (st.s.tasks.getD j default) = true) := by
  have hL := lacking_low st hc
  rcases lacking_task st hc j with he | ⟨-, -, hno⟩
  · refine ⟨fun h => ⟨he, ?_⟩, fun h => ⟨he, ?_⟩⟩
    · rw [he] at h; exact returnsLacking_low hL _ h
    · rw [he] at h; exact rejoinsUnread_low hL _ h
  · refine ⟨fun h => ?_, fun h => ?_⟩
    · rw [(hno _).1] at h; exact absurd h (by decide)
    · rw [(hno _).2] at h; exact absurd h (by decide)

/-- A last pass with no task to return, and none to rejoin but where its first attesting place is off its line, is
nothing. -/
theorem returnLacking_noop (x : Stepping) (hN : (x.s.tasks.map (·.id)).Nodup)
    (h : ∀ t ∈ x.s.tasks, returnsLacking x.s t = false ∧
      (rejoinsUnread x.s t = true → (stepAt t (firstAttesting t)).2 = false)) :
    returnLacking x = x := by
  rw [returnLacking_eq]
  split
  · rfl
  · refine forIn_invariant_mem _ x _ (fun p => p = x) rfl ?_
    intro t ht p hp
    subst hp
    show lackingStep p.s t p = p
    obtain ⟨hr, hq⟩ := h t ht
    obtain ⟨i, hi, hit⟩ := List.getElem_of_mem ht
    have hget : p.s.tasks.getD i default = t := by simp [List.getD_eq_getElem?_getD, hi, hit]
    have hti : taskIndex p.s.tasks t.id = (i, true) := by
      rw [← hget]; exact SettleFrame.taskIndex_nodup hN hi
    unfold lackingStep
    rw [hr, Bool.false_and, if_neg (by decide)]
    split
    · rename_i hq'
      rw [hti]
      exact rejoin_noop p i (by rw [hget]; exact hq hq')
    · rfl

/-- **One more last pass, with nothing between, changes nothing**: the single pass is enough (LEGION's rule of
2026-12-18 01:41Z for the settle, "if returnLacking has the same single-pass shape, the same fix and the same rule
apply": it has not). -/
theorem returnLacking_again (st : Stepping) (hc : Contract st.s) :
    returnLacking (returnLacking st) = returnLacking st := by
  have hKD := KeepsDone.returnLacking (KeepsDone.refl st hc.1)
  have hN : ((returnLacking st).s.tasks.map (·.id)).Nodup := by rw [hKD.ids]; exact hc.1
  apply returnLacking_noop _ hN
  intro t ht
  obtain ⟨j, hj, hjt⟩ := List.getElem_of_mem ht
  have hget : (returnLacking st).s.tasks.getD j default = t := by simp [List.getD_eq_getElem?_getD, hj, hjt]
  obtain ⟨hR, hJ⟩ := returnLacking_no_new_case st hc j
  rw [hget] at hR hJ
  obtain ⟨hlen, hall, -⟩ := returnLacking_spec st hc
  have hj' : j < st.s.tasks.length := by rw [← hlen]; exact hj
  obtain ⟨hRet, hRej, -⟩ := hall j hj'
  refine ⟨?_, fun hq => ?_⟩
  · cases hrl : returnsLacking (returnLacking st).s t
    · rfl
    · obtain ⟨he, hr0⟩ := hR hrl
      obtain ⟨hret, -⟩ := hRet hr0
      rw [hget, ← he] at hret
      have := congrArg (fun k : String × Int64 × Int64 × List LineStep => k.2.2.1) hret
      simp only [Rows.key] at this
      exact absurd this.symm (int64_succ_ne' _)
  · obtain ⟨he, hq0⟩ := hJ hq
    have hJb := hRej hq0
    rw [hget, ← he] at hJb
    cases hok : (stepAt t (firstAttesting t)).2
    · rfl
    · have hrj := hJb.1 hok
      have h0 := hq0
      rw [← he] at h0
      exact (rejoined_ne h0 hrj.symm).elim

/-- info: 'ProgressLine.Workflow.LackingOnce.returnLacking_no_new_case' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms returnLacking_no_new_case
/-- info: 'ProgressLine.Workflow.LackingOnce.returnLacking_again' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms returnLacking_again

end Workflow.LackingOnce

end ProgressLine
