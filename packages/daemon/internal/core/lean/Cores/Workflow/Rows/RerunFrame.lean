import Cores.Workflow.Rows.Effects
import Cores.Workflow.Rows.Rerun
import Cores.Workflow.Rows.RerunHeadFailed
import Cores.Workflow.Rows.HeadFailedBranches
import Lean.Elab.Tactic.ElabTerm

/-!
# Row 4 of INFRA-3570's design, for every event: what keeps a count of runs again and what marks a start fresh

Rule 4: `Task.reruns` counts the runs again of the step at `Task.at`, in a row. It rises by 1 when the step at that
place runs again, and goes to 0 when the task leaves the place (a return elsewhere, a move on, a pass, the return of
an input, the settle's rejoin to another place). At `reruns = H` (`rerunFreshAfter`) the run again's start is fresh.
`Rows/Rerun.lean` states this for `returnWork`. A same-family review (`Faults/ReviewRerunFrame.lean`) found that no
statement says what every other event does to a count or to the fresh mark. A pass that marks the next start
fresh, or an `agent_available` that zeroes every count, met every statement there was.

`RerunFrame` states the frame over a whole step function, for every state whose tasks have distinct ids and every
event, and `rerun_frame` proves it of the copy's `step`.

- **The count** (`CountKept`): the task at each index of the output has the id of the input's task there, and its
  count is the input's, or one more at the same place where the event fails the step there (`FailsStep`: a report
  on the task that fails or that is of its review round, or a `head_failed` of the task), or 0 where the event may
  take the task off its place (`LeavesBy`: a report's move on or return of its own task, the return of an input that
  may go back, the settle's move on or rejoin elsewhere; a settle's move on or rejoin elsewhere; a `head_failed`'s
  return of its task or of that task's inputs; a pull request's move on of its task).
- **The fresh mark** (`FreshCause`): each start (`owe_task`, `await_agent`, `await_children`) the step emits with
  `fresh = true` is the start, at its place, of a task whose step the event fails and whose count the run again
  brings to `H`; or the `owe_task` an `agent_available` makes from an agent wait of the input whose stored start is
  fresh; or the `await_agent` an `await_agent` event makes from its own start, which is fresh.

`LeavesBy` reads the input task, not the output, where the output cannot tell the cases apart: a settle's move on of
a task that already waits for its attestation and is held again (`passAttested`) changes no field but the count and
emits no effect, so that the settle zeroed a count is all the output shows of the move.

Distinct ids are the plan's contract, and `RerunFrame` assumes it: `plan.FromBlocks` refuses one id on two blocks
(`packages/daemon/internal/plan/blocks.go:66`), so no plan the daemon registers holds two tasks of one id. The
check at the end shows why the assumption stays: on a state outside the contract, a settle reads each task by
`taskIndex` of its id and moves on, and zeroes, the first of two tasks of one id where the second waits for its
attestation.

The proof goes through `step`'s dispatch, one lemma per handler (`report_ok`, `delivered_ok`,
`pullRequestEvent_ok`, `agentAvailable_ok`, `agentWaitsWithdrawn_ok`, `awaitAgent_ok`, `settle_ok`,
`settleStart_ok`, `headFailed_ok`), over an invariant `Ok` of the stepping on the way. It reuses
`Rerun.agentAvailable_keeps_fresh`, `Rerun.taskIndex_found'`, `HeadFailed.headFailed_current` with its `branches`
and `implCode_eq`, `RerunHeadFailed.headFailed_repeat`, and the frame lemmas of `Rows/Effects.lean`.
-/

namespace Workflow.Rows.RerunFrame

open Workflow Workflow.Rows

set_option linter.unusedSimpArgs false

/-- A start of any task: an `owe_task`, an `await_agent` or an `await_children`. -/
def isAnyStart (e : Effect) : Bool :=
  e.kind == EffectOweTask || e.kind == EffectAwaitAgent || e.kind == EffectAwaitChildren

/-! ## What a write keeps -/

/-- What the rule reads of a task: its id, its place and its count of runs again. -/
def view (t : Task) : String × Int64 × Int64 := (t.id, t.«at», t.reruns)

/-- `b` keeps the number of tasks, every task's id, place and count of runs again, and the limit
`rerunFreshAfter`, and adds effects to `a`'s, each start among them of `S`. -/
def Keeps (S : Effect → Prop) (a b : Stepping) : Prop :=
  b.s.tasks.length = a.s.tasks.length ∧
  (∀ j, view (b.s.tasks.getD j default) = view (a.s.tasks.getD j default)) ∧
  b.s.rerunFreshAfter = a.s.rerunFreshAfter ∧
  ∃ m, b.effects = a.effects ++ m ∧ ∀ x ∈ m, isAnyStart x = true → S x

theorem Keeps.refl (S : Effect → Prop) (a : Stepping) : Keeps S a a :=
  ⟨rfl, fun _ => rfl, rfl, [], by simp, by simp⟩

theorem Keeps.trans {S : Effect → Prop} {a b c : Stepping} (h1 : Keeps S a b) (h2 : Keeps S b c) : Keeps S a c := by
  obtain ⟨l1, v1, r1, m1, e1, p1⟩ := h1
  obtain ⟨l2, v2, r2, m2, e2, p2⟩ := h2
  refine ⟨l2.trans l1, fun j => (v2 j).trans (v1 j), r2.trans r1, m1 ++ m2, by rw [e2, e1, List.append_assoc],
    fun x hx => ?_⟩
  rcases List.mem_append.mp hx with hx | hx
  · exact p1 x hx
  · exact p2 x hx

theorem Keeps.mono {S S' : Effect → Prop} {a b : Stepping} (hS : ∀ x, S x → S' x) (h : Keeps S a b) :
    Keeps S' a b := by
  obtain ⟨l, v, r, m, e, p⟩ := h
  exact ⟨l, v, r, m, e, fun x hx hs => hS x (p x hx hs)⟩

/-- A write that keeps the effects, the tasks and the limit. -/
theorem Keeps.same {S : Effect → Prop} {a b c : Stepping} (h : Keeps S a b) (he : c.effects = b.effects)
    (ht : c.s.tasks = b.s.tasks) (hr : c.s.rerunFreshAfter = b.s.rerunFreshAfter) : Keeps S a c :=
  h.trans ⟨by rw [ht], fun j => by rw [ht], hr, [], by simp [he], by simp⟩

theorem Keeps.ite {S : Effect → Prop} {a b c : Stepping} {q : Prop} [Decidable q] (h1 : Keeps S a b)
    (h2 : Keeps S a c) : Keeps S a (if q then b else c) := by
  split
  · exact h1
  · exact h2

theorem Keeps.emit {S : Effect → Prop} {a b : Stepping} (h : Keeps S a b) (e : Effect)
    (he : isAnyStart e = true → S { e with id := b.s.lastEffect + 1 }) : Keeps S a (Workflow.emit b e).2 :=
  h.trans ⟨rfl, fun _ => rfl, rfl, [_], rfl, fun x hx hs => by
    rw [List.mem_singleton.mp hx] at hs ⊢
    exact he (by simpa [isAnyStart] using hs)⟩

/-- Closes `isAnyStart e = true → S e'` for a literal effect `e` of a kind that is no start. -/
macro "quiet_kind" : tactic =>
  `(tactic| (intro hq; simp only [isAnyStart, EffectNotice, EffectMoot, EffectOpen,
    EffectOweTask, EffectAwaitAgent, EffectAwaitChildren, EffectClose, EffectEndStep, EffectPost, EffectTell,
    EffectJoin, EffectTakeMerge, EffectTellCloseHolds, EffectRecordDefect, EffectCancelTask, EffectRefuse,
    EffectOweEntry, EffectReportStep, EffectRateRetro, EffectRoleMessage, EffectJudgeClose, EffectReadMergeState,
    EffectReadInputs, EffectLateReview, String.reduceBEq, Bool.or_false, Bool.false_or, Bool.false_eq_true] at hq))

theorem Keeps.tellEnded {S : Effect → Prop} {a b : Stepping} (h : Keeps S a b) (n : Notice) :
    Keeps S a (Workflow.tellEnded b n) := by
  unfold Workflow.tellEnded
  split
  · exact h.emit _ (by quiet_kind)
  · exact h

theorem Keeps.mootOwed {S : Effect → Prop} {a b : Stepping} (h : Keeps S a b) (m : Owed → Bool)
    (by_ : Core.Withdrawal) : Keeps S a (Workflow.mootOwed b m by_) := by
  unfold Workflow.mootOwed
  simp only [Id.run_bind]
  split
  all_goals
    refine Keeps.same (b := (forIn b.s.owed (b, ([] : List Owed)) _ : Id (Stepping × List Owed)).1) ?_ rfl rfl rfl
    exact forIn_inv (β := Stepping × List Owed) _ _ _ (fun q => Keeps S a q.1) h
      (fun o q hq => by
        split
        · exact hq
        · exact hq.emit _ (by quiet_kind))

theorem Keeps.closeOwed {S : Effect → Prop} {a b : Stepping} (h : Keeps S a b) (m : Owed → Bool)
    (outcome : Core.Outcome) : Keeps S a (Workflow.closeOwed b m outcome) := by
  unfold Workflow.closeOwed
  simp only [Id.run_bind]
  split
  all_goals
    refine Keeps.same (b := (forIn b.s.owed (b, ([] : List Owed)) _ : Id (Stepping × List Owed)).1) ?_ rfl rfl rfl
    exact forIn_inv (β := Stepping × List Owed) _ _ _ (fun q => Keeps S a q.1) h
      (fun o q hq => by
        split
        · exact hq
        · exact hq.emit _ (by quiet_kind))

theorem Keeps.removeAgentWait {S : Effect → Prop} {a b : Stepping} (h : Keeps S a b) (i : Nat) :
    Keeps S a (Workflow.removeAgentWait b i) := h.same rfl rfl rfl

theorem Keeps.mootAgentWait {S : Effect → Prop} {a b : Stepping} (h : Keeps S a b) (i : Nat)
    (by_ : Core.Withdrawal) : Keeps S a (Workflow.mootAgentWait b i by_) := by
  unfold Workflow.mootAgentWait
  exact (h.emit _ (by quiet_kind)).removeAgentWait i

theorem Keeps.mootAgentTask {S : Effect → Prop} {a b : Stepping} (h : Keeps S a b) (task : String)
    (by_ : Core.Withdrawal) : Keeps S a (Workflow.mootAgentTask b task by_) := by
  unfold Workflow.mootAgentTask
  simp only [Id.run_bind, Id.run_pure]
  refine forIn_inv (β := Stepping × Nat) _ _ _ (fun q => Keeps S a q.1) h ?_
  intro _ q hq
  split
  · exact hq
  · split
    · exact hq.removeAgentWait _
    · exact hq.mootAgentWait _ _

theorem Keeps.forget {S : Effect → Prop} {a b : Stepping} (h : Keeps S a b) (task : String) :
    Keeps S a (forgetRunningAgent b task) := by
  unfold forgetRunningAgent
  split
  · exact h
  · dsimp only
    split
    · exact h.same rfl rfl rfl
    · exact h

theorem Keeps.remember {S : Effect → Prop} {a b : Stepping} (h : Keeps S a b) (t : Task) (step : LineStep)
    (claim : String) : Keeps S a (rememberRunningAgent b t step claim) := by
  unfold rememberRunningAgent
  split
  · exact h
  · exact h.same rfl rfl rfl

theorem Keeps.rememberHeld {S : Effect → Prop} {a b : Stepping} (h : Keeps S a b) (task : String) :
    Keeps S a (rememberHeldRetroAgent b task) := by
  unfold rememberHeldRetroAgent
  simp only [Id.run_bind, Id.run_pure]
  repeat' split
  all_goals first | exact h | exact h.remember _ _ _

/-- A write of the state that keeps its tasks and its limit. -/
theorem Keeps.mk {S : Effect → Prop} {a X : Stepping} (h : Keeps S a X) (s' : State) (ht : s'.tasks = X.s.tasks)
    (hr : s'.rerunFreshAfter = X.s.rerunFreshAfter) : Keeps S a ⟨s', X.effects, X.«at»⟩ :=
  h.same rfl ht hr

theorem putTask_getD (l : List Task) (k j : Nat) (u : Task) :
    (putTask l k u).getD j default = if j = k ∧ k < l.length then u else l.getD j default := by
  unfold putTask
  by_cases hj : j = k
  · subst hj
    by_cases hk : j < l.length
    · simp [List.getD_eq_getElem?_getD, hk]
    · simp [hk, List.set_eq_of_length_le (Nat.le_of_not_lt hk)]
  · simp [hj, List.getD_eq_getElem?_getD, List.getElem?_set_ne (Ne.symm hj)]

/-- A write of the task at `k` that keeps its id, place and count. -/
theorem Keeps.mkPut {S : Effect → Prop} {a X : Stepping} (h : Keeps S a X) (s' : State) (k : Nat) (u : Task)
    (ht : s'.tasks = putTask X.s.tasks k u) (hr : s'.rerunFreshAfter = X.s.rerunFreshAfter)
    (hu : view u = view (X.s.tasks.getD k default)) : Keeps S a ⟨s', X.effects, X.«at»⟩ :=
  h.trans ⟨by rw [ht]; simp [putTask], fun j => by
    rw [ht, putTask_getD]
    split
    · rename_i hj; rw [hj.1]; exact hu
    · rfl, hr, [], by simp, by simp⟩

theorem Keeps.owe {S : Effect → Prop} {a b : Stepping} (h : Keeps S a b) (kind : EffectKind) (o : Owe)
    (hk : ∀ i, isAnyStart { (default : Effect) with id := i, kind, owe := o } = true →
      S { (default : Effect) with id := i, kind, owe := o }) : Keeps S a (Workflow.owe b kind o) := by
  unfold Workflow.owe
  dsimp only
  exact ((h.emit _ (hk _)).emit _ (by quiet_kind)).same rfl rfl rfl

/-! ## What a write keeps implies of the tasks -/

theorem Keeps.ids {S : Effect → Prop} {a b : Stepping} (h : Keeps S a b) :
    b.s.tasks.map (·.id) = a.s.tasks.map (·.id) := by
  apply List.ext_getElem (by simp [h.1])
  intro n h1 h2
  simp only [List.getElem_map]
  have hn : n < a.s.tasks.length := by simpa using h2
  have hn' : n < b.s.tasks.length := by simpa using h1
  have := congrArg Prod.fst (h.2.1 n)
  simpa [view, List.getD_eq_getElem?_getD, hn, hn'] using this

theorem Keeps.index {S : Effect → Prop} {a b : Stepping} (h : Keeps S a b) (id : String) :
    Workflow.taskIndex b.s.tasks id = Workflow.taskIndex a.s.tasks id :=
  taskIndex_of_ids id h.ids

theorem Keeps.getD_id {S : Effect → Prop} {a b : Stepping} (h : Keeps S a b) (j : Nat) :
    (b.s.tasks.getD j default).id = (a.s.tasks.getD j default).id := congrArg Prod.fst (h.2.1 j)

theorem Keeps.getD_at {S : Effect → Prop} {a b : Stepping} (h : Keeps S a b) (j : Nat) :
    (b.s.tasks.getD j default).«at» = (a.s.tasks.getD j default).«at» := congrArg (fun v => v.2.1) (h.2.1 j)

theorem Keeps.getD_reruns {S : Effect → Prop} {a b : Stepping} (h : Keeps S a b) (j : Nat) :
    (b.s.tasks.getD j default).reruns = (a.s.tasks.getD j default).reruns := congrArg (fun v => v.2.2) (h.2.1 j)

theorem val_yield {β : Type} (b : β) : ForInStep.val (ForInStep.yield b) = b := rfl

theorem val_done {β : Type} (b : β) : ForInStep.val (ForInStep.done b) = b := rfl

/-- A loop whose passes each keep what `Keeps` reads, from a start that keeps it. -/
theorem Keeps.loop {S : Effect → Prop} {α : Type} {a init : Stepping} (l : List α)
    (f : α → Stepping → Id (ForInStep Stepping)) (h : Keeps S a init)
    (hf : ∀ x b, Keeps S a b → Keeps S a (ForInStep.val (f x b))) : Keeps S a (ForIn.forIn l init f) :=
  forIn_inv l init f (Keeps S a) h hf

/-- A loop whose state is a stepping and a counter. -/
theorem Keeps.loop2 {S : Effect → Prop} {α β : Type} {a : Stepping} {init : Stepping × β} (l : List α)
    (f : α → Stepping × β → Id (ForInStep (Stepping × β))) (h : Keeps S a init.1)
    (hf : ∀ x b, Keeps S a b.1 → Keeps S a (ForInStep.val (f x b)).1) : Keeps S a (ForIn.forIn l init f).1 :=
  forIn_inv l init f (fun b => Keeps S a b.1) h hf

/-- A loop over a range whose passes each keep what `Keeps` reads. -/
theorem Keeps.range {S : Effect → Prop} {a init : Stepping} (r : Std.Legacy.Range)
    (f : Nat → Stepping → Id (ForInStep Stepping)) (h : Keeps S a init)
    (hf : ∀ x b, Keeps S a b → Keeps S a (ForInStep.val (f x b))) : Keeps S a (ForIn.forIn r init f) := by
  rw [Std.Legacy.Range.forIn_eq_forIn_range']
  exact Keeps.loop _ f h hf

/-- A start of task `t` at its place that begins no new session. -/
def StartOf (t : Task) (x : Effect) : Prop := x.owe.fresh = false ∧ x.owe.task = t.id ∧ x.owe.place = t.«at»

/-! ## Unfolding the copy's `do` blocks

The copy's functions are `Id.run do` blocks whose join points `simp` would copy into every branch. As
`ProofsBase.lean` does, `zetaData` substitutes only the `have`s that hold data, `ite_app` folds the branches that
call the same join point, and `pairMatch` reads a `match` on a pair as the pair's projections. -/

theorem ite_app {α β : Type} {p : Prop} [Decidable p] (f : α → β) (a b : α) :
    (if p then f a else f b) = f (if p then a else b) := by
  split <;> rfl

theorem ite_app2 {α γ β : Type} {p : Prop} [Decidable p] (f : α → γ → β) (a a' : α) (b b' : γ) :
    (if p then f a b else f a' b') = f (if p then a else a') (if p then b else b') := by
  split <;> rfl

theorem ite_app3 {α γ δ β : Type} {p : Prop} [Decidable p] (f : α → γ → δ → β) (a a' : α) (b b' : γ) (c c' : δ) :
    (if p then f a b c else f a' b' c') = f (if p then a else a') (if p then b else b') (if p then c else c') := by
  split <;> rfl

open Lean Meta in
/-- Substitutes a `have` whose value is no function: the copy's data, not its join points. -/
simproc_decl zetaData (_) := fun e => do
  let .letE _ _ v b _ := e | return .continue
  if v.isLambda then return .continue
  return .visit { expr := b.instantiate1 v }

open Lean Meta in
/-- A `match` with one alternative on a pair, as the alternative of the pair's projections. -/
simproc_decl pairMatch (_) := fun e => do
  let some app ← matchMatcherApp? e | return .continue
  unless app.alts.size == 1 && app.discrs.size == 1 do return .continue
  let d := app.discrs[0]!
  let ty ← whnf (← inferType d)
  unless ty.isAppOfArity ``Prod 2 do return .continue
  let alt := app.alts[0]!
  let body := alt.beta #[.proj ``Prod 0 d, .proj ``Prod 1 d]
  return .visit { expr := mkAppN body app.remaining }

/-- Unfolds a function's body for `keeps_peel`: its data substituted, its join points folded, then substituted
once each. -/
macro "keeps_unfold" : tactic =>
  `(tactic| (
    simp (config := { zeta := false, zetaHave := false }) only [↓zetaData, ↓pairMatch, ite_app, ite_app2, ite_app3,
      Id.run_bind, Id.run_pure, id_pure, id_run, id_bind]
    try simp only []))

open Lean Elab Tactic Meta in
/-- Fails unless the goal's last argument is a literal stepping (`Stepping.mk …`): the writes of the state's
fields. `Keeps.mk` would otherwise apply to any stepping by structure eta, and the peel would not end. -/
elab "guard_mk" : tactic => do
  let tgt ← instantiateMVars (← getMainTarget)
  unless tgt.getAppNumArgs > 0 && tgt.appArg!.isAppOf ``Workflow.Stepping.mk do
    throwError "guard_mk: the stepping is not a literal"

open Lean Elab Tactic Meta in
/-- On a goal `Keeps S a (f st …)` (or `Keeps S a (f st …).2`), where `f` is the copy's `Workflow.f` and a lemma
`f_keeps : … → Keeps S st (f st …)` is proved, reduces the goal to `Keeps S a st`. -/
elab "keeps_more" : tactic => do
  let goal ← getMainGoal
  let rest ← goal.withContext do
    let tgt ← instantiateMVars (← goal.getType)
    unless tgt.isAppOfArity ``Workflow.Rows.RerunFrame.Keeps 3 do throwError "keeps_more: not a Keeps goal"
    let args := tgt.getAppArgs
    let x := args[2]!.consumeMData.headBeta
    let inner := if x.isAppOfArity ``Prod.snd 3 || x.isAppOfArity ``Prod.fst 3 then x.appArg!.headBeta else x
    let some c := inner.getAppFn.constName? | throwError "keeps_more: no head"
    let lem := Name.mkStr `Workflow.Rows.RerunFrame (c.getString! ++ "_keeps")
    unless (← getEnv).contains lem do throwError "keeps_more: no lemma {lem}"
    let lc ← mkConstWithFreshMVarLevels lem
    let (mvars, _, concl) ← forallMetaTelescopeReducing (← inferType lc)
    unless concl.isAppOfArity ``Workflow.Rows.RerunFrame.Keeps 3 do throwError "keeps_more: bad lemma {lem}"
    let cargs := concl.getAppArgs
    unless ← withReducible (isDefEq cargs[2]! x) do throwError "keeps_more: {lem} does not match"
    unless ← withReducible (isDefEq cargs[0]! args[0]!) do throwError "keeps_more: {lem} does not match the starts"
    let b ← instantiateMVars cargs[1]!
    let newGoal ← mkFreshExprSyntheticOpaqueMVar
      (mkApp3 (mkConst ``Workflow.Rows.RerunFrame.Keeps) args[0]! args[1]! b)
    let proof ← mkAppM ``Workflow.Rows.RerunFrame.Keeps.trans #[newGoal, mkAppN lc mvars]
    goal.assign proof
    let mut rest : List MVarId := [newGoal.mvarId!]
    for m in mvars do
      let m := m.mvarId!
      unless ← m.isAssigned do rest := rest ++ [m]
    pure rest
  replaceMainGoal rest

/-- Peels a goal `Keeps S a (f …)` through each write above. -/
macro "keeps_peel" : tactic =>
  `(tactic| repeat' (first
    | with_reducible assumption
    | with_reducible exact Keeps.refl _ _
    | with_reducible refine Keeps.ite ?_ ?_
    | with_reducible refine Keeps.tellEnded ?_ _
    | with_reducible refine Keeps.mootOwed ?_ _ _
    | with_reducible refine Keeps.closeOwed ?_ _ _
    | with_reducible refine Keeps.mootAgentTask ?_ _ _
    | with_reducible refine Keeps.mootAgentWait ?_ _ _
    | with_reducible refine Keeps.removeAgentWait ?_ _
    | with_reducible refine Keeps.forget ?_ _
    | with_reducible refine Keeps.remember ?_ _ _ _
    | with_reducible refine Keeps.rememberHeld ?_ _
    | with_reducible refine Keeps.emit ?_ _ ?_
    | with_reducible refine Keeps.owe ?_ _ _ ?_
    | (guard_mk; with_reducible refine Keeps.mk ?_ _ rfl rfl)
    | (guard_mk; with_reducible refine Keeps.mkPut ?_ _ _ _ rfl rfl ?_)
    | with_reducible refine Keeps.loop _ _ ?_ ?_
    | with_reducible refine Keeps.loop2 _ _ ?_ ?_
    | with_reducible refine Keeps.range _ _ ?_ ?_
    | keeps_more
    | (quiet_kind; done)
    | (intro _; quiet_kind; done)
    | (show view _ = view _; exact rfl)
    | (show view _ = view _; assumption)
    | (show view _ = view _; simp only [forgetRunningAgent_tasks, emit_tasks, tellEnded_tasks, owe_tasks,
        mootOwed_tasks, closeOwed_tasks, mootAgentTask_tasks, rememberRunningAgent_tasks,
        rememberHeldRetroAgent_tasks]; exact rfl)
    | intro _ _ _
    | split
    | simp only [val_yield, val_done]
    | dsimp only))

theorem holdRetro_keeps (S : Effect → Prop) (st : Stepping) (ti : Nat) (t : Task) (hold : RetroHold) (ended : Notice)
    (hv : view t = view (st.s.tasks.getD ti default)) : Keeps S st (holdRetro st ti t hold ended) := by
  unfold holdRetro
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run, id_bind]
  keeps_peel

theorem awaitChildren_keeps (st : Stepping) (ti : Nat) (t : Task) (mb : Bool) (c : Handoff) (ended : Notice)
    (hv : view t = view (st.s.tasks.getD ti default)) : Keeps (StartOf t) st (awaitChildren st ti t mb c ended) := by
  unfold awaitChildren
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run, id_bind]
  keeps_peel
  all_goals exact fun _ => ⟨rfl, rfl, rfl⟩

theorem holdsStart_keeps (st : Stepping) (t : Task) (mb : Bool) (c : Handoff) (ended : Notice)
    (hv : view t = view (st.s.tasks.getD (taskIndex st.s.tasks t.id).1 default)) :
    Keeps (StartOf t) st (holdsStart st t mb c ended).2 := by
  unfold holdsStart
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run]
  split
  · exact holdRetro_keeps _ _ _ _ _ _ hv
  · split
    · exact awaitChildren_keeps _ _ _ _ _ _ hv
    · split
      · keeps_peel
      · exact Keeps.refl _ _

/-- The start a wait for a busy agent holds: of `t` at its place, marked as `fresh`. -/
def WaitOf (t : Task) (fresh : Bool) (x : Effect) : Prop :=
  x.kind = EffectAwaitAgent ∧ x.owe.fresh = fresh ∧ x.owe.task = t.id ∧ x.owe.place = t.«at»

theorem waitAgent_keeps (st : Stepping) (t : Task) (step : LineStep) (start : Owe) (since : Core.Time)
    (hv : view t = view (st.s.tasks.getD (taskIndex st.s.tasks t.id).1 default)) :
    Keeps (WaitOf t start.fresh) st (waitAgent st t step start since) := by
  have h1 := (Keeps.refl (WaitOf t start.fresh) st).mootAgentTask t.id Core.EntrySuperseded
  have hv' : view t = view ((mootAgentTask st t.id Core.EntrySuperseded).s.tasks.getD
      (taskIndex (mootAgentTask st t.id Core.EntrySuperseded).s.tasks t.id).1 default) := by
    rw [h1.index, hv]; exact (h1.2.1 _).symm
  refine h1.trans ?_
  unfold waitAgent
  simp only [Id.run_pure]
  generalize Workflow.mootAgentTask st t.id Core.EntrySuperseded = X at hv' ⊢
  dsimp only [emit]
  refine ⟨by simp [putTask], fun j => ?_, rfl, [_, _], by rw [List.append_assoc]; rfl, fun x hx hs => ?_⟩
  · rw [putTask_getD]
    split
    · rename_i hj; rw [hj.1]; exact hv'
    · rfl
  · simp only [List.mem_cons, List.not_mem_nil, or_false] at hx
    rcases hx with rfl | rfl
    · exact ⟨rfl, rfl, rfl, rfl⟩
    · revert hs; quiet_kind

theorem takeMerge_keeps (S : Effect → Prop) (st : Stepping) (t : Task) (step : LineStep) (claim : String)
    (ended : Notice) (hv : view t = view (st.s.tasks.getD (taskIndex st.s.tasks t.id).1 default)) :
    Keeps S st (takeMerge st t step claim ended) := by
  unfold takeMerge
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run, id_bind]
  keeps_peel

/-- The start an entry owes: an `owe_task` of `t` at its place that begins no new session. -/
def OweOf (t : Task) (x : Effect) : Prop := x.kind = EffectOweTask ∧ StartOf t x

set_option maxHeartbeats 1000000 in
theorem enterReady_keeps (st : Stepping) (t : Task) (step : LineStep) (claim : String) (mb : Bool) (c : Handoff)
    (reason : String) (ended : Notice) (fromAgent : Bool) (failed : FailedInput)
    (hv : view t = view (st.s.tasks.getD (taskIndex st.s.tasks t.id).1 default)) :
    Keeps (OweOf t) st (enterReady st t step claim mb c reason ended fromAgent failed) := by
  have htm : ∀ (X : Stepping), Keeps (OweOf t) st X →
      Keeps (OweOf t) st (takeMerge X t step claim ended) := fun X hX =>
    hX.trans (takeMerge_keeps _ X t step claim ended (by rw [hX.index, hv]; exact (hX.2.1 _).symm))
  unfold enterReady
  cases fromAgent
  all_goals
    simp only [Bool.not_false, Bool.not_true, Bool.false_eq_true, ↓reduceIte, ite_true]
    dsimp only [Id.run, pure, bind]
    repeat' split
    all_goals try simp only [Id.run_pure]
    all_goals first
      | (with_reducible refine htm _ ?_; keeps_peel)
      | (keeps_peel
         all_goals exact fun _ _ => ⟨rfl, rfl, rfl, rfl⟩)

/-- The task a write keeps finds the same task at its id. -/
theorem Keeps.hv {S : Effect → Prop} {a b : Stepping} {t : Task} (h : Keeps S a b)
    (hv : view t = view (a.s.tasks.getD (taskIndex a.s.tasks t.id).1 default)) :
    view t = view (b.s.tasks.getD (taskIndex b.s.tasks t.id).1 default) := by
  rw [h.index, hv]; exact (h.2.1 _).symm

theorem StartOf.of_view {t u : Task} (h : view u = view t) {x : Effect} (hx : StartOf u x) : StartOf t x := by
  have hid : u.id = t.id := congrArg Prod.fst h
  have hat : u.«at» = t.«at» := congrArg (fun v => v.2.1) h
  exact ⟨hx.1, hx.2.1.trans hid, hx.2.2.trans hat⟩

/-- Entering `t`, where the task at `t`'s id has `t`'s id, place and count, keeps every task's id, place and
count, and adds starts only of `t` at its place, none of them fresh. -/
theorem enter_keeps (st : Stepping) (t : Task) (mb : Bool) (c : Handoff) (reason : String) (ended : Notice)
    (hv : view t = view (st.s.tasks.getD (taskIndex st.s.tasks t.id).1 default)) :
    Keeps (StartOf t) st (enter st t mb c reason ended) := by
  have h0 := (Keeps.refl (StartOf t) st).forget t.id
  have hH := holdsStart_keeps (forgetRunningAgent st t.id) t mb c ended (h0.hv hv)
  unfold enter
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run]
  generalize holdsStart (forgetRunningAgent st t.id) t mb c ended = p at hH ⊢
  obtain ⟨holds, st2⟩ := p
  dsimp only at hH ⊢
  have h2 := h0.trans hH
  split
  · exact h2.rememberHeld t.id
  · have hu : view (st2.s.tasks.getD (taskIndex st2.s.tasks t.id).1 default) = view t := (h2.hv hv).symm
    have hid : (st2.s.tasks.getD (taskIndex st2.s.tasks t.id).1 default).id = t.id := congrArg Prod.fst hu
    generalize st2.s.tasks.getD (taskIndex st2.s.tasks t.id).1 default = u at hu hid ⊢
    have hvu : view u = view (st2.s.tasks.getD (taskIndex st2.s.tasks u.id).1 default) := by
      rw [hid]; exact hu.trans (h2.hv hv)
    split
    · keeps_peel
    · split
      · have hw : ∀ (X : Stepping) (step : LineStep) (start : Owe) (since : Core.Time), start.fresh = false →
            Keeps (StartOf t) st2 X → Keeps (StartOf t) st (waitAgent X u step start since) := fun X step start since hf hX =>
          h2.trans (hX.trans ((waitAgent_keeps X u step start since (hX.hv hvu)).mono fun x hx =>
            StartOf.of_view hu ⟨hx.2.1.trans hf, hx.2.2⟩))
        split
        all_goals
          refine Keeps.tellEnded (hw _ _ _ _ rfl ?_) _
          keeps_peel
      · exact h2.trans ((enterReady_keeps st2 u _ _ mb c reason ended false default hvu).mono
          fun x hx => StartOf.of_view hu hx.2)

/-! ## The rule -/

/-- The event fails the step at task `t`'s place, so that step may run again: a report on `t` (the task the report
is of, Go's `scopeTask`) whose verdict fails or that is of a review round of `t`, or a `head_failed` at the head of
`t`. -/
def FailsStep (s : State) (e : Event) (t : Task) : Prop :=
  (e.kind = EventReport ∧ t.id = scopeTask s e.report ∧
    (e.report.verdict = VerdictFail ∨ (stepAt t t.«at»).1.phase = Reviewing)) ∨
  (e.kind = EventHeadFailed ∧ t.id = e.headFailed.task)

/-- `t` may go back as an input: it passed, or is done with no merge of its own (Go's `returnable`), and it has an
implementing place to go back to (Go's `returnInputs` returns no other task). -/
def GoesBack (t : Task) : Prop := returnable t = true ∧ lastImplementation t ≠ 0

/-- A settle may take `t` off its place: `t` runs and waits for its attestation (the settle moves it on), or `t`
implements nothing and its first attesting place is another than its own (the settle rejoins it there). A rejoin at
`t`'s own place keeps its count. -/
def SettleTakes (t : Task) : Prop :=
  (t.state = TaskRunning ∧ t.wait = WaitAttestation) ∨ (implements t = false ∧ firstAttesting t ≠ t.«at»)

/-- The event may take task `t` off its place, by the event and the branch that do it:

- a report: the move on or the return of the task the report is of; the return of an input its failure fails, a
  task that may go back (`GoesBack`); a move on or a rejoin at the settle that follows the report (`SettleTakes`);
- a settle: a move on or a rejoin elsewhere (`SettleTakes`);
- a `head_failed`: the return of the task it names to another place; the return of an input of that task (one of
  the inputs it reads, Go's `implementationInputs`, that may go back);
- a pull request event: the move on of the task it names.

The state the step writes cannot tell a report's or a settle's move on from no move at all: a move on of a task
that already waits for its attestation and is held again (`passAttested`) changes no field but the count, and emits
no effect. So `SettleTakes` and `GoesBack` read the input task: what the copy checks before it moves the task on,
rejoins it or returns it. A report's failed inputs are the ones its attestations failed, read from the evidence the
report reaches; `GoesBack` is the copy's own condition on each of them. -/
def LeavesBy (s : State) (e : Event) (t : Task) : Prop :=
  (e.kind = EventReport ∧ (t.id = scopeTask s e.report ∨ GoesBack t ∨ SettleTakes t)) ∨
  (e.kind = EventSettle ∧ SettleTakes t) ∨
  (e.kind = EventHeadFailed ∧ (t.id = e.headFailed.task ∨
    (t.id ∈ implementationInputs s.tasks (s.tasks.getD (taskIndex s.tasks e.headFailed.task).1 default) ∧
      GoesBack t))) ∨
  (e.kind = EventPullRequest ∧ t.id = e.pullRequest.task)

/-- Task `u` of the output is task `t` of the input with its count of runs again as the rule allows: kept; one
more, at the same place, where the event fails the step at `t`'s place; or 0, where the event may take `t` off its
place. -/
def CountKept (s : State) (e : Event) (t u : Task) : Prop :=
  u.id = t.id ∧
    (u.reruns = t.reruns ∨
      (u.reruns = t.reruns + 1 ∧ u.«at» = t.«at» ∧ FailsStep s e t) ∨
      (u.reruns = 0 ∧ LeavesBy s e t))

/-- An `agent_available`, or a work point of a start (`step` answers both with `agentAvailable`). -/
def AgentAvailable (e : Event) : Prop :=
  e.kind = EventAgentAvailable ∨ (e.kind = EventWorkPoint ∧ e.point.kind = "start")

/-- Why a start the step emits may begin a new session:

- it is the start, at its place, of a task `t` of the input whose step the event fails, where the run again brings
  `t`'s count from `H - 1` to the limit `H` (`0 < H`);
- it is an `owe_task` an `agent_available` makes from an agent wait of the input whose stored start begins a new
  session;
- it is the `await_agent` an `await_agent` event makes from its start, which begins a new session. -/
def FreshCause (s : State) (e : Event) (x : Effect) : Prop :=
  (∃ t ∈ s.tasks, x.owe.task = t.id ∧ x.owe.place = t.«at» ∧ FailsStep s e t ∧
      0 < s.rerunFreshAfter ∧ t.reruns + 1 = s.rerunFreshAfter) ∨
  (AgentAvailable e ∧ x.kind = EffectOweTask ∧
      ∃ w ∈ s.agentWaiters, w.task = x.owe.task ∧ w.start.fresh = true) ∨
  (e.kind = EventAwaitAgent ∧ x.kind = EffectAwaitAgent ∧ e.agentStart.fresh = true ∧
      x.owe.task = e.agentStart.task ∧ x.owe.place = e.agentStart.place)

/-- Row 4's frame over a step function `f`, for every state whose tasks have distinct ids and every event. -/
def RerunFrame (f : State → Event → State × List Effect) : Prop :=
  ∀ (s : State) (e : Event), (s.tasks.map (·.id)).Nodup →
    (f s e).1.tasks.length = s.tasks.length ∧
    (∀ j < s.tasks.length, CountKept s e (s.tasks.getD j default) ((f s e).1.tasks.getD j default)) ∧
    (∀ x ∈ (f s e).2, isAnyStart x = true → x.owe.fresh = true → FreshCause s e x)

/-! ## What the step keeps on the way -/

/-- The count of task `u` against task `t` of the input on the way: kept with the place, one more at the place
where the event fails `t`'s step, or 0 where it may take `t` off its place. -/
def Count (s : State) (e : Event) (t u : Task) : Prop :=
  u.id = t.id ∧
    ((u.reruns = t.reruns ∧ u.«at» = t.«at») ∨
      (u.reruns = t.reruns + 1 ∧ u.«at» = t.«at» ∧ FailsStep s e t) ∨
      (u.reruns = 0 ∧ LeavesBy s e t))

/-- What the step keeps of the input `s`, at every stepping on its way. -/
structure Ok (s : State) (e : Event) (st : Stepping) : Prop where
  len : st.s.tasks.length = s.tasks.length
  task : ∀ j, Count s e (s.tasks.getD j default) (st.s.tasks.getD j default)
  limit : st.s.rerunFreshAfter = s.rerunFreshAfter
  fresh : ∀ x ∈ st.effects, isAnyStart x = true → x.owe.fresh = true → FreshCause s e x

/-- What the step keeps before it moves a task: every task's id, place and count, the limit, and no start that
begins a new session. -/
structure Pre (s : State) (st : Stepping) : Prop where
  len : st.s.tasks.length = s.tasks.length
  view : ∀ j, view (st.s.tasks.getD j default) = view (s.tasks.getD j default)
  limit : st.s.rerunFreshAfter = s.rerunFreshAfter
  fresh : ∀ x ∈ st.effects, isAnyStart x = true → x.owe.fresh = false

theorem pre_init (s : State) (t : Core.Time) : Pre s { s, effects := [], «at» := t } :=
  ⟨rfl, fun _ => rfl, rfl, fun _ h => by cases h⟩

theorem Pre.ok {s : State} {st : Stepping} (h : Pre s st) (e : Event) : Ok s e st := by
  refine ⟨h.len, fun j => ?_, h.limit, fun x hx hs hf => absurd (hf.symm.trans (h.fresh x hx hs)) (by decide)⟩
  have hv := h.view j
  exact ⟨congrArg Prod.fst hv, Or.inl ⟨congrArg (fun v => v.2.2) hv, congrArg (fun v => v.2.1) hv⟩⟩

theorem Count.view {s : State} {e : Event} {t u u' : Task} (h : Count s e t u) (hv : view u' = view u) :
    Count s e t u' := by
  have hid : u'.id = u.id := congrArg Prod.fst hv
  have hat : u'.«at» = u.«at» := congrArg (fun v => v.2.1) hv
  have hr : u'.reruns = u.reruns := congrArg (fun v => v.2.2) hv
  unfold Count at h ⊢
  rw [hid, hat, hr]
  exact h

theorem Ok.keeps {s : State} {e : Event} {S : Effect → Prop} {a b : Stepping} (h : Ok s e a) (hk : Keeps S a b)
    (hS : ∀ x, S x → x.owe.fresh = false) : Ok s e b := by
  obtain ⟨l, v, r, m, he, p⟩ := hk
  refine ⟨l.trans h.len, fun j => (h.task j).view (v j), r.trans h.limit, fun x hx hs hf => ?_⟩
  rw [he] at hx
  rcases List.mem_append.mp hx with hx | hx
  · exact h.fresh x hx hs hf
  · exact absurd (hf.symm.trans (hS x (p x hx hs))) (by decide)

theorem Pre.keeps {s : State} {S : Effect → Prop} {a b : Stepping} (h : Pre s a) (hk : Keeps S a b)
    (hS : ∀ x, S x → x.owe.fresh = false) : Pre s b := by
  obtain ⟨l, v, r, m, he, p⟩ := hk
  refine ⟨l.trans h.len, fun j => (v j).trans (h.view j), r.trans h.limit, fun x hx hs => ?_⟩
  rw [he] at hx
  rcases List.mem_append.mp hx with hx | hx
  · exact h.fresh x hx hs
  · exact hS x (p x hx hs)

/-- A write of the task at `k` whose count stands as the rule allows against the input's task at `k`. -/
theorem Ok.put {s : State} {e : Event} {X : Stepping} (h : Ok s e X) (s' : State) (k : Nat) (u : Task)
    (ht : s'.tasks = putTask X.s.tasks k u) (hr : s'.rerunFreshAfter = X.s.rerunFreshAfter)
    (hc : k < X.s.tasks.length → Count s e (s.tasks.getD k default) u) : Ok s e ⟨s', X.effects, X.«at»⟩ := by
  refine ⟨by rw [ht]; simp [putTask, h.len], fun j => ?_, by rw [hr]; exact h.limit, h.fresh⟩
  show Count s e (s.tasks.getD j default) (s'.tasks.getD j default)
  rw [ht, putTask_getD]
  split
  · rename_i hj; rw [hj.1]; exact hc hj.2
  · exact h.task j

theorem Ok.write {s : State} {e : Event} {X : Stepping} (h : Ok s e X) (s' : State) (ht : s'.tasks = X.s.tasks)
    (hr : s'.rerunFreshAfter = X.s.rerunFreshAfter) : Ok s e ⟨s', X.effects, X.«at»⟩ :=
  h.keeps ((Keeps.refl (fun _ => False) X).mk s' ht hr) (fun _ h => h.elim)

theorem Ok.ids {s : State} {e : Event} {st : Stepping} (h : Ok s e st) :
    st.s.tasks.map (·.id) = s.tasks.map (·.id) := by
  apply List.ext_getElem (by simp [h.len])
  intro n h1 h2
  simp only [List.getElem_map]
  have hn : n < s.tasks.length := by simpa using h2
  have hn' : n < st.s.tasks.length := by simpa using h1
  have := (h.task n).1
  simpa [List.getD_eq_getElem?_getD, hn, hn'] using this

theorem Ok.nodup {s : State} {e : Event} {st : Stepping} (h : Ok s e st) (hN : (s.tasks.map (·.id)).Nodup) :
    (st.s.tasks.map (·.id)).Nodup := by rw [h.ids]; exact hN

/-- In a list whose ids are distinct, the task at `j` is the first of its id. -/
theorem taskIndex_nodup {l : List Task} (hN : (l.map (·.id)).Nodup) {j : Nat} (hj : j < l.length) :
    taskIndex l (l.getD j default).id = (j, true) := by
  rw [taskIndex_eq]
  have hget : (l.map (·.id))[j]? = some (l.getD j default).id := by
    simp [List.getD_eq_getElem?_getD, hj]
  rw [firstIndex_of_first hget (fun i hi h => ?_)]
  · rfl
  · have hm := (List.Nodup.getElem?_inj (xs := l.map (·.id)) (i := i) (j := j) (by simp; omega) hN).mp
      (h.trans hget.symm)
    omega

/-! ## The marks the step writes on its effects -/

/-- Each element of `l.set k v` is `v` or an element of `l`. -/
theorem mem_set_or {α : Type} {l : List α} {k : Nat} {v x : α} (h : x ∈ l.set k v) : x ∈ l ∨ x = v :=
  List.mem_or_eq_of_mem_set h

/-- The last index from `i` on at which `q` holds, as `oweFreshFrom`'s loop finds it, else `acc`. -/
def lastFrom {α : Type} (q : Nat → α → Bool) : List α → Nat → Option Nat → Option Nat
  | [], _, acc => acc
  | x :: xs, i, acc => lastFrom q xs (i + 1) (if q i x = true then some i else acc)

theorem forIn_last {α : Type} (q : Nat → α → Bool) (f : α → Option Nat × Nat → Id (ForInStep (Option Nat × Nat)))
    (hf : ∀ a s, f a s =
      if q s.2 a = true then ForInStep.yield (some s.2, s.2 + 1) else ForInStep.yield (s.1, s.2 + 1)) :
    ∀ (xs : List α) (acc : Option Nat) (i : Nat),
      forIn (m := Id) xs (acc, i) f = (lastFrom q xs i acc, xs.length + i)
  | [], acc, i => by simp [lastFrom]; rfl
  | x :: xs, acc, i => by
    rw [List.forIn_cons, hf]
    by_cases hq : q i x = true
    · simp only [hq, ↓reduceIte]
      show forIn (m := Id) xs (some i, i + 1) f = _
      rw [forIn_last q f hf xs _ (i + 1)]
      simp only [lastFrom, hq, ↓reduceIte, List.length_cons]
      rw [show xs.length + (i + 1) = xs.length + 1 + i by omega]
    · simp only [hq, Bool.false_eq_true, ↓reduceIte]
      show forIn (m := Id) xs (acc, i + 1) f = _
      rw [forIn_last q f hf xs _ (i + 1)]
      simp only [lastFrom, hq, Bool.false_eq_true, ↓reduceIte, List.length_cons]
      rw [show xs.length + (i + 1) = xs.length + 1 + i by omega]

/-- An index `lastFrom` finds is `acc` or one at which `q` holds. -/
theorem lastFrom_some {α : Type} (q : Nat → α → Bool) :
    ∀ (xs : List α) (i : Nat) (acc : Option Nat) (k : Nat), lastFrom q xs i acc = some k →
      acc = some k ∨ ∃ j x, xs[j]? = some x ∧ q (i + j) x = true ∧ k = i + j
  | [], _, _, _, h => Or.inl h
  | x :: xs, i, acc, k, h => by
    simp only [lastFrom] at h
    rcases lastFrom_some q xs (i + 1) _ k h with h' | ⟨j, y, hy, hq, hk⟩
    · split at h'
      · rename_i hq
        exact Or.inr ⟨0, x, rfl, by simpa using hq, by simpa using h'.symm⟩
      · exact Or.inl h'
    · exact Or.inr ⟨j + 1, y, by simpa using hy, by rw [show i + (j + 1) = i + 1 + j by omega]; exact hq,
        by omega⟩

/-- The condition of `oweFreshFrom`'s loop. -/
def startFrom (n : Nat) (id : String) (i : Nat) (e : Effect) : Bool :=
  decide (i ≥ n) && (e.kind == EffectOweTask || e.kind == EffectAwaitAgent || e.kind == EffectAwaitChildren) &&
    e.owe.task == id

theorem oweFreshFrom_eq (l : List Effect) (n : Nat) (id : String) :
    oweFreshFrom l n id =
      match lastFrom (startFrom n id) l 0 none with
      | none => (l, none, false)
      | some k => (l.set k { l.getD k default with owe.fresh := true },
          if (l.getD k default).kind == EffectAwaitAgent then some (l.getD k default).id else none,
          (l.getD k default).kind == EffectAwaitChildren) := by
  unfold oweFreshFrom
  simp only [Id.run]
  rw [forIn_last (startFrom n id)]
  · cases lastFrom (startFrom n id) l 0 none <;> rfl
  · intro a s; rfl

/-- `oweFreshFrom` from the end of `A`: every start of its output that begins a new session is one of `A`'s, or is
a start of `id` among `M` with the mark set. -/
theorem fresh_mark (A M : List Effect) (id : String) :
    ∀ x ∈ (oweFreshFrom (A ++ M) A.length id).1, isAnyStart x = true → x.owe.fresh = true →
      x ∈ A ∨ x ∈ M ∨ ∃ y ∈ M, isAnyStart y = true ∧ y.owe.task = id ∧ x = { y with owe.fresh := true } := by
  intro x hx hs hf
  rw [oweFreshFrom_eq] at hx
  split at hx
  · rcases List.mem_append.mp hx with h | h
    · exact Or.inl h
    · exact Or.inr (Or.inl h)
  · rename_i k hk
    dsimp only at hx
    rcases mem_set_or hx with h | h
    · rcases List.mem_append.mp h with h | h
      · exact Or.inl h
      · exact Or.inr (Or.inl h)
    · rcases lastFrom_some _ _ _ _ _ hk with h0 | ⟨j, y, hy, hq, hkj⟩
      · cases h0
      · simp only [Nat.zero_add] at hkj
        rw [hkj] at h
        simp only [startFrom, Bool.and_eq_true, decide_eq_true_eq, beq_iff_eq] at hq
        have hget : (A ++ M).getD j default = y := by rw [List.getD_eq_getElem?_getD, hy]; rfl
        rw [hget] at h
        refine Or.inr (Or.inr ⟨y, ?_, ?_, hq.2, h⟩)
        · have hjl : j < (A ++ M).length := (List.getElem?_eq_some_iff.mp hy).1
          rw [List.getElem?_append_right (by simpa using hq.1.1)] at hy
          exact List.mem_of_getElem? hy
        · simpa [isAnyStart] using hq.1.2

/-- The condition of `oweFailedFrom`'s loop. -/
def failedFrom (n : Nat) (id : String) (i : Nat) (e : Effect) : Bool :=
  decide (i ≥ n) && (e.kind == EffectOweTask || e.kind == EffectAwaitAgent) && e.owe.task == id

theorem oweFailedFrom_eq (l : List Effect) (n : Nat) (id : String) (why : FailedInput) :
    oweFailedFrom l n id why =
      match lastFrom (failedFrom n id) l 0 none with
      | none => l
      | some k => l.set k { l.getD k default with owe.failed := why } := by
  unfold oweFailedFrom
  simp only [Id.run]
  rw [forIn_last (failedFrom n id)]
  · cases lastFrom (failedFrom n id) l 0 none <;> rfl
  · intro a s; rfl

/-- `oweFailedFrom` from the end of `A`, where no start among `M` begins a new session: every start of its output
that begins one is one of `A`'s. -/
theorem failed_mark (A M : List Effect) (id : String) (why : FailedInput)
    (hM : ∀ y ∈ M, isAnyStart y = true → y.owe.fresh = false) :
    ∀ x ∈ oweFailedFrom (A ++ M) A.length id why, isAnyStart x = true → x.owe.fresh = true → x ∈ A := by
  intro x hx hs hf
  rw [oweFailedFrom_eq] at hx
  split at hx
  · rcases List.mem_append.mp hx with h | h
    · exact h
    · exact absurd (hf.symm.trans (hM x h hs)) (by decide)
  · rename_i k hk
    rcases mem_set_or hx with h | h
    · rcases List.mem_append.mp h with h | h
      · exact h
      · exact absurd (hf.symm.trans (hM x h hs)) (by decide)
    · rcases lastFrom_some _ _ _ _ _ hk with h0 | ⟨j, y, hy, hq, hkj⟩
      · cases h0
      · simp only [Nat.zero_add] at hkj
        rw [hkj] at h
        simp only [failedFrom, Bool.and_eq_true, decide_eq_true_eq] at hq
        have hget : (A ++ M).getD j default = y := by rw [List.getD_eq_getElem?_getD, hy]; rfl
        rw [hget] at h
        rw [List.getElem?_append_right (by simpa using hq.1.1)] at hy
        have hyM := List.mem_of_getElem? hy
        subst h
        exact absurd (hf.symm.trans (hM y hyM (by simpa [isAnyStart] using hs))) (by decide)

/-! ## The writes that keep every task's id, place and count -/

/-- A loop that may return early: every value it returns is of `P` where each pass returns only values of `P`. -/
theorem ret_inv {α β R : Type} (l : List α) (init : Option R × β)
    (f : α → Option R × β → Id (ForInStep (Option R × β))) (P : R → Prop)
    (h0 : ∀ r, init.1 = some r → P r) (hf : ∀ x b r, (ForInStep.val (f x b)).1 = some r → P r) :
    ∀ r, (ForIn.forIn l init f).1 = some r → P r :=
  forIn_inv l init f (fun b => ∀ r, b.1 = some r → P r) h0 fun x b _ => hf x b

/-- Closes `Keeps S st (proj a)` where `a` is the value a loop over `(none, …)` returned early, each pass returning
only values whose `proj` keeps `st`. -/
macro "ret_close" proj:term : tactic => `(tactic| (
  rename_i heq
  refine ret_inv _ _ _ (fun r => Keeps _ _ ($proj r)) ?_ ?_ _ heq
  · intro r h; cases h
  intro x b r hr
  revert hr
  repeat' split
  all_goals
    intro hr
    simp only [val_yield, val_done, Option.some.injEq, reduceCtorEq] at hr
  all_goals
    subst hr
    try simp only [id]
    keeps_peel))

theorem tellInputHead_keeps (S : Effect → Prop) (st : Stepping) (input source verdict head : String) :
    Keeps S st (tellInputHead st input source verdict head) := by
  unfold tellInputHead; keeps_unfold; keeps_peel

theorem keepAttestations_keeps (S : Effect → Prop) (st : Stepping) (ti : Nat) (r : Report) (kept : List Attestation) :
    Keeps S st (keepAttestations st ti r kept) := by
  unfold keepAttestations; keeps_unfold; keeps_peel
  refine forIn_inv _ _ _ (fun u => view u = view _) rfl ?_
  intro _ _ h
  split <;> exact h

theorem tellLateReview_keeps (S : Effect → Prop) (st : Stepping) (ti : Nat) (entry : Int64) (c : Handoff) (row : Row) :
    Keeps S st (tellLateReview st ti entry c row) := by
  unfold tellLateReview; keeps_unfold; keeps_peel

theorem mergerCompleted_keeps (S : Effect → Prop) (st : Stepping) (r : Report) (entry : Run) :
    Keeps S st (mergerCompleted st r entry) := by
  unfold mergerCompleted; keeps_peel

theorem tellPullRequestAtAnotherHead_keeps (S : Effect → Prop) (st : Stepping) (t : Task) (commit : String)
    (pr : PullRequest) : Keeps S st (tellPullRequestAtAnotherHead st t commit pr) := by
  unfold tellPullRequestAtAnotherHead; keeps_peel

theorem tellStuckMergeState_keeps (S : Effect → Prop) (st : Stepping) (t : Task) (row : Row) (r : Round) :
    Keeps S st (tellStuckMergeState st t row r) := by
  unfold tellStuckMergeState; keeps_unfold; keeps_peel

theorem approveAttestation_keeps (S : Effect → Prop) (st : Stepping) (t : Task) (row : Row) :
    Keeps S st (approveAttestation st t row).2 := by
  unfold approveAttestation; keeps_unfold; keeps_peel
  all_goals ret_close Prod.snd

theorem rejectedAttestation_keeps (S : Effect → Prop) (st : Stepping) (t : Task) (row : Row) :
    Keeps S st (rejectedAttestation st t row).2 := by
  unfold rejectedAttestation; keeps_unfold; keeps_peel
  all_goals ret_close Prod.snd

theorem queueAttestationRead_keeps (S : Effect → Prop) (st : Stepping) (s : State) (t : Task) :
    Keeps S st (queueAttestationRead st s t) := by
  unfold queueAttestationRead; keeps_peel

theorem finishPass_keeps (S : Effect → Prop) (st : Stepping) : Keeps S st (finishPass st) := by
  unfold finishPass; keeps_unfold; keeps_peel

theorem finishRounds_keeps (S : Effect → Prop) : ∀ (n : Nat) (st : Stepping), Keeps S st (finishRounds n st)
  | 0, st => Keeps.refl _ _
  | n + 1, st => by
    unfold finishRounds
    dsimp only
    split
    · exact finishPass_keeps S st
    · exact (finishPass_keeps S st).trans (finishRounds_keeps S n _)

theorem finishAttested_keeps (S : Effect → Prop) (st : Stepping) : Keeps S st (finishAttested st) :=
  finishRounds_keeps S _ st

theorem mergeAttested_keeps (S : Effect → Prop) (st : Stepping) (ti : Nat) : Keeps S st (mergeAttested st ti).2 := by
  unfold mergeAttested; keeps_unfold; keeps_peel
  all_goals try ret_close Prod.snd

theorem waitAttestation_keeps (S : Effect → Prop) (st : Stepping) (ti : Nat) : Keeps S st (waitAttestation st ti) := by
  unfold waitAttestation; keeps_peel

section
/- The gate's stepping is covered by `mergeAttested_keeps`. Unfolding it inside `passAttested` (it asks the read before
its loop, as doc.go:569-574 says) only makes the peel run out of time. -/
attribute [local irreducible] Workflow.mergeAttested

set_option maxHeartbeats 2000000 in
theorem passAttested_keeps (S : Effect → Prop) (st : Stepping) (ti : Nat) : Keeps S st (passAttested st ti).2 := by
  unfold passAttested; keeps_unfold; keeps_peel

end

theorem recordDefect_keeps (S : Effect → Prop) (st : Stepping) (d : Defect) : Keeps S st (recordDefect st d) := by
  unfold recordDefect; keeps_peel

theorem endOpenRuns_keeps (S : Effect → Prop) (st : Stepping) (id : String) (place target : Int64) :
    Keeps S st (endOpenRuns st id place target) := by
  unfold endOpenRuns; keeps_unfold; keeps_peel

theorem endOverRuns_keeps (S : Effect → Prop) (st : Stepping) (starting : Option StartPlace) :
    Keeps S st (endOverRuns st starting) := by
  unfold endOverRuns; keeps_unfold; keeps_peel

theorem joinCarried_keeps (S : Effect → Prop) (st : Stepping) : Keeps S st (joinCarried st) := by
  unfold joinCarried; keeps_unfold; keeps_peel

theorem setAgentWaitFresh_keeps (S : Effect → Prop) (st : Stepping) (ep : Core.EffectID) :
    Keeps S st (setAgentWaitFresh st ep) := by
  unfold setAgentWaitFresh; keeps_unfold; keeps_peel
  all_goals ret_close id

theorem setAgentWaitFailure_keeps (S : Effect → Prop) (st : Stepping) (ep : Core.EffectID) (f : FailedInput) :
    Keeps S st (setAgentWaitFailure st ep f) := by
  unfold setAgentWaitFailure; keeps_unfold; keeps_peel
  all_goals ret_close id

theorem setChildrenWaitFresh_keeps (S : Effect → Prop) (st : Stepping) (task : String) :
    Keeps S st (setChildrenWaitFresh st task) := by
  unfold setChildrenWaitFresh; keeps_peel

theorem spend_keeps (S : Effect → Prop) (st : Stepping) (r : Report) : Keeps S st (spend st r) := by
  unfold spend; keeps_peel

/-! ## What the step keeps of the tasks it does not move

A settle reads, of a task it may take off its place, its id, line and place, and whether it runs and waits for its
attestation. `StepS x y`: `y` keeps `x`'s id, line and place, and runs and waits for its attestation only where `x`
does. `Others F a b`: every task of `b` not at an index of `F` is one `StepS` reaches from `a`'s. -/

def StepS (x y : Task) : Prop :=
  y.id = x.id ∧ y.line = x.line ∧ y.«at» = x.«at» ∧
    (y.state = TaskRunning → y.wait = WaitAttestation → x.state = TaskRunning ∧ x.wait = WaitAttestation)

theorem StepS.refl (x : Task) : StepS x x := ⟨rfl, rfl, rfl, fun h1 h2 => ⟨h1, h2⟩⟩

theorem StepS.trans {x y z : Task} (h1 : StepS x y) (h2 : StepS y z) : StepS x z :=
  ⟨h2.1.trans h1.1, h2.2.1.trans h1.2.1, h2.2.2.1.trans h1.2.2.1, fun a b =>
    let h := h2.2.2.2 a b
    h1.2.2.2 h.1 h.2⟩

def Others (F : Nat → Prop) (a b : Stepping) : Prop :=
  ∀ j, ¬ F j → StepS (a.s.tasks.getD j default) (b.s.tasks.getD j default)

theorem Others.refl (F : Nat → Prop) (a : Stepping) : Others F a a := fun _ _ => StepS.refl _

theorem Others.trans {F : Nat → Prop} {a b c : Stepping} (h1 : Others F a b) (h2 : Others F b c) : Others F a c :=
  fun j hj => (h1 j hj).trans (h2 j hj)

theorem Others.same {F : Nat → Prop} {a b c : Stepping} (h : Others F a b) (ht : c.s.tasks = b.s.tasks) :
    Others F a c := fun j hj => by rw [ht]; exact h j hj

theorem Others.ite {F : Nat → Prop} {a b c : Stepping} {q : Prop} [Decidable q] (h1 : Others F a b)
    (h2 : Others F a c) : Others F a (if q then b else c) := by
  split
  · exact h1
  · exact h2

theorem Others.emit {F : Nat → Prop} {a b : Stepping} (h : Others F a b) (e : Effect) :
    Others F a (Workflow.emit b e).2 := h.same rfl

theorem Others.tellEnded {F : Nat → Prop} {a b : Stepping} (h : Others F a b) (n : Notice) :
    Others F a (Workflow.tellEnded b n) := h.same (tellEnded_tasks _ _)

theorem Others.mootOwed {F : Nat → Prop} {a b : Stepping} (h : Others F a b) (m : Owed → Bool)
    (by_ : Core.Withdrawal) : Others F a (Workflow.mootOwed b m by_) := h.same (mootOwed_tasks _ _ _)

theorem Others.closeOwed {F : Nat → Prop} {a b : Stepping} (h : Others F a b) (m : Owed → Bool)
    (o : Core.Outcome) : Others F a (Workflow.closeOwed b m o) := h.same (closeOwed_tasks _ _ _)

theorem Others.mootAgentTask {F : Nat → Prop} {a b : Stepping} (h : Others F a b) (task : String)
    (by_ : Core.Withdrawal) : Others F a (Workflow.mootAgentTask b task by_) := h.same (mootAgentTask_tasks _ _ _)

theorem Others.mootAgentWait {F : Nat → Prop} {a b : Stepping} (h : Others F a b) (i : Nat)
    (by_ : Core.Withdrawal) : Others F a (Workflow.mootAgentWait b i by_) := h.same rfl

theorem Others.removeAgentWait {F : Nat → Prop} {a b : Stepping} (h : Others F a b) (i : Nat) :
    Others F a (Workflow.removeAgentWait b i) := h.same rfl

theorem Others.forget {F : Nat → Prop} {a b : Stepping} (h : Others F a b) (task : String) :
    Others F a (forgetRunningAgent b task) := h.same (forgetRunningAgent_tasks _ _)

theorem Others.remember {F : Nat → Prop} {a b : Stepping} (h : Others F a b) (t : Task) (step : LineStep)
    (claim : String) : Others F a (rememberRunningAgent b t step claim) := h.same (rememberRunningAgent_tasks _ _ _ _)

theorem Others.rememberHeld {F : Nat → Prop} {a b : Stepping} (h : Others F a b) (task : String) :
    Others F a (rememberHeldRetroAgent b task) := h.same (rememberHeldRetroAgent_tasks _ _)

theorem Others.owe {F : Nat → Prop} {a b : Stepping} (h : Others F a b) (kind : EffectKind) (o : Owe) :
    Others F a (Workflow.owe b kind o) := h.same (owe_tasks _ _ _)

theorem Others.mk {F : Nat → Prop} {a X : Stepping} (h : Others F a X) (s' : State) (ht : s'.tasks = X.s.tasks) :
    Others F a ⟨s', X.effects, X.«at»⟩ := h.same ht

theorem Others.withEffects {F : Nat → Prop} {a X : Stepping} (h : Others F a X) (l : List Effect) :
    Others F a ⟨X.s, l, X.«at»⟩ := h.same rfl

theorem Others.mkPut {F : Nat → Prop} {a X : Stepping} (h : Others F a X) (s' : State) (k : Nat) (u : Task)
    (ht : s'.tasks = putTask X.s.tasks k u) (hu : F k ∨ StepS (X.s.tasks.getD k default) u) :
    Others F a ⟨s', X.effects, X.«at»⟩ := fun j hj => by
  show StepS _ (s'.tasks.getD j default)
  rw [ht, putTask_getD]
  split
  · rename_i hk
    rw [hk.1] at hj ⊢
    rcases hu with hu | hu
    · exact absurd hu hj
    · exact (h k hj).trans hu
  · exact h j hj

theorem Others.loop {F : Nat → Prop} {α : Type} {a init : Stepping} (l : List α)
    (f : α → Stepping → Id (ForInStep Stepping)) (h : Others F a init)
    (hf : ∀ x b, Others F a b → Others F a (ForInStep.val (f x b))) : Others F a (ForIn.forIn l init f) :=
  forIn_inv l init f (Others F a) h hf

theorem Others.loop2 {F : Nat → Prop} {α β : Type} {a : Stepping} {init : Stepping × β} (l : List α)
    (f : α → Stepping × β → Id (ForInStep (Stepping × β))) (h : Others F a init.1)
    (hf : ∀ x b, Others F a b.1 → Others F a (ForInStep.val (f x b)).1) : Others F a (ForIn.forIn l init f).1 :=
  forIn_inv l init f (fun b => Others F a b.1) h hf

theorem Others.range {F : Nat → Prop} {a init : Stepping} (r : Std.Legacy.Range)
    (f : Nat → Stepping → Id (ForInStep Stepping)) (h : Others F a init)
    (hf : ∀ x b, Others F a b → Others F a (ForInStep.val (f x b))) : Others F a (ForIn.forIn r init f) := by
  rw [Std.Legacy.Range.forIn_eq_forIn_range']
  exact Others.loop _ f h hf

open Lean Elab Tactic Meta in
/-- `keeps_more` for `Others`: on a goal `Others F a (f st …)`, applies a proved `f_others`. -/
elab "others_more" : tactic => do
  let goal ← getMainGoal
  let rest ← goal.withContext do
    let tgt ← instantiateMVars (← goal.getType)
    unless tgt.isAppOfArity ``Workflow.Rows.RerunFrame.Others 3 do throwError "others_more: not an Others goal"
    let args := tgt.getAppArgs
    let x := args[2]!.consumeMData.headBeta
    let inner := if x.isAppOfArity ``Prod.snd 3 || x.isAppOfArity ``Prod.fst 3 then x.appArg!.headBeta else x
    let some c := inner.getAppFn.constName? | throwError "others_more: no head"
    let lem := Name.mkStr `Workflow.Rows.RerunFrame (c.getString! ++ "_others")
    unless (← getEnv).contains lem do throwError "others_more: no lemma {lem}"
    let lc ← mkConstWithFreshMVarLevels lem
    let (mvars, _, concl) ← forallMetaTelescope (← inferType lc)
    unless concl.isAppOfArity ``Workflow.Rows.RerunFrame.Others 3 do throwError "others_more: bad lemma {lem}"
    let cargs := concl.getAppArgs
    unless ← withReducible (isDefEq cargs[2]! x) do throwError "others_more: {lem} does not match"
    unless ← withReducible (isDefEq cargs[0]! args[0]!) do throwError "others_more: {lem} does not match F"
    let b ← instantiateMVars cargs[1]!
    let newGoal ← mkFreshExprSyntheticOpaqueMVar
      (mkApp3 (mkConst ``Workflow.Rows.RerunFrame.Others) args[0]! args[1]! b)
    let proof ← mkAppM ``Workflow.Rows.RerunFrame.Others.trans #[newGoal, mkAppN lc mvars]
    goal.assign proof
    let mut rest : List MVarId := [newGoal.mvarId!]
    for m in mvars do
      let m := m.mvarId!
      unless ← m.isAssigned do rest := rest ++ [m]
    pure rest
  replaceMainGoal rest

/-- Closes `StepS x { x with … }` where the write keeps the id, line and place, and runs and waits for the
attestation only where `x` does. -/
macro "steps_close" : tactic =>
  `(tactic| (refine ⟨rfl, rfl, rfl, fun h1 h2 => ?_⟩
             first
               | exact ⟨h1, h2⟩
               | (simp only [TaskRunning, TaskDone, TaskPassed, TaskHeldForChildren, TaskAwaitingChildren,
                   TaskVerifying, TaskHeld, TaskCancelled, WaitAttestation, WaitAgent, WaitJoin, String.reduceEq] at h1 h2)))

/-- Peels a goal `Others F a (f …)` through each write. -/
macro "others_peel" : tactic =>
  `(tactic| repeat' (first
    | with_reducible assumption
    | with_reducible exact Others.refl _ _
    | with_reducible refine Others.ite ?_ ?_
    | with_reducible refine Others.tellEnded ?_ _
    | with_reducible refine Others.mootOwed ?_ _ _
    | with_reducible refine Others.closeOwed ?_ _ _
    | with_reducible refine Others.mootAgentTask ?_ _ _
    | with_reducible refine Others.mootAgentWait ?_ _ _
    | with_reducible refine Others.removeAgentWait ?_ _
    | with_reducible refine Others.forget ?_ _
    | with_reducible refine Others.remember ?_ _ _ _
    | with_reducible refine Others.rememberHeld ?_ _
    | with_reducible refine Others.emit ?_ _
    | with_reducible refine Others.owe ?_ _ _
    | (guard_mk; with_reducible refine Others.mk ?_ _ rfl)
    | (guard_mk; with_reducible refine Others.mkPut ?_ _ _ _ rfl ?_)
    | (guard_mk; with_reducible refine Others.withEffects ?_ _)
    | with_reducible refine Others.loop _ _ ?_ ?_
    | with_reducible refine Others.loop2 _ _ ?_ ?_
    | with_reducible refine Others.range _ _ ?_ ?_
    | others_more
    | (left; assumption)
    | (right; steps_close; done)
    | intro _ _ _
    | split
    | simp only [val_yield, val_done]
    | dsimp only))

/-- Closes `Others F st (proj a)` where `a` is the value a loop over `(none, …)` returned early. -/
macro "ret_others" proj:term : tactic => `(tactic| (
  rename_i heq
  refine ret_inv _ _ _ (fun r => Others _ _ ($proj r)) ?_ ?_ _ heq
  · intro r h; cases h
  intro x b r hr
  revert hr
  repeat' split
  all_goals
    intro hr
    simp only [val_yield, val_done, Option.some.injEq, reduceCtorEq] at hr
  all_goals
    subst hr
    try simp only [id]
    others_peel))

theorem tellInputHead_others (F : Nat → Prop) (st : Stepping) (input source verdict head : String) :
    Others F st (tellInputHead st input source verdict head) := by
  unfold tellInputHead; keeps_unfold; others_peel

theorem keepAttestations_others (F : Nat → Prop) (st : Stepping) (ti : Nat) (r : Report) (kept : List Attestation)
    (hF : F ti) : Others F st (keepAttestations st ti r kept) := by
  unfold keepAttestations; keeps_unfold; others_peel

theorem tellLateReview_others (F : Nat → Prop) (st : Stepping) (ti : Nat) (entry : Int64) (c : Handoff) (row : Row) :
    Others F st (tellLateReview st ti entry c row) := by
  unfold tellLateReview; keeps_unfold; others_peel

theorem mergerCompleted_others (F : Nat → Prop) (st : Stepping) (r : Report) (entry : Run) :
    Others F st (mergerCompleted st r entry) := by
  unfold mergerCompleted; others_peel

theorem tellPullRequestAtAnotherHead_others (F : Nat → Prop) (st : Stepping) (t : Task) (commit : String)
    (pr : PullRequest) : Others F st (tellPullRequestAtAnotherHead st t commit pr) := by
  unfold tellPullRequestAtAnotherHead; others_peel

theorem tellStuckMergeState_others (F : Nat → Prop) (st : Stepping) (t : Task) (row : Row) (r : Round) :
    Others F st (tellStuckMergeState st t row r) := by
  unfold tellStuckMergeState; keeps_unfold; others_peel

theorem approveAttestation_others (F : Nat → Prop) (st : Stepping) (t : Task) (row : Row) :
    Others F st (approveAttestation st t row).2 := by
  unfold approveAttestation; keeps_unfold; others_peel
  all_goals ret_others Prod.snd

theorem rejectedAttestation_others (F : Nat → Prop) (st : Stepping) (t : Task) (row : Row) :
    Others F st (rejectedAttestation st t row).2 := by
  unfold rejectedAttestation; keeps_unfold; others_peel
  all_goals ret_others Prod.snd

theorem queueAttestationRead_others (F : Nat → Prop) (st : Stepping) (s : State) (t : Task) :
    Others F st (queueAttestationRead st s t) := by
  unfold queueAttestationRead; others_peel

theorem finishPass_others (F : Nat → Prop) (st : Stepping) : Others F st (finishPass st) := by
  unfold finishPass; keeps_unfold; others_peel

theorem finishRounds_others (F : Nat → Prop) : ∀ (n : Nat) (st : Stepping), Others F st (finishRounds n st)
  | 0, st => Others.refl _ _
  | n + 1, st => by
    unfold finishRounds
    dsimp only
    split
    · exact finishPass_others F st
    · exact (finishPass_others F st).trans (finishRounds_others F n _)

theorem finishAttested_others (F : Nat → Prop) (st : Stepping) : Others F st (finishAttested st) :=
  finishRounds_others F _ st

theorem mergeAttested_others (F : Nat → Prop) (st : Stepping) (ti : Nat) : Others F st (mergeAttested st ti).2 := by
  unfold mergeAttested; keeps_unfold; others_peel
  all_goals try ret_others Prod.snd

theorem waitAttestation_others (F : Nat → Prop) (st : Stepping) (ti : Nat) (hF : F ti) :
    Others F st (waitAttestation st ti) := by
  unfold waitAttestation; others_peel

set_option maxHeartbeats 2000000 in
theorem passAttested_others (F : Nat → Prop) (st : Stepping) (ti : Nat) (hF : F ti) :
    Others F st (passAttested st ti).2 := by
  unfold passAttested; keeps_unfold; others_peel

theorem recordDefect_others (F : Nat → Prop) (st : Stepping) (d : Defect) : Others F st (recordDefect st d) := by
  unfold recordDefect; others_peel

theorem endOpenRuns_others (F : Nat → Prop) (st : Stepping) (id : String) (place target : Int64) :
    Others F st (endOpenRuns st id place target) := by
  unfold endOpenRuns; keeps_unfold; others_peel

theorem setAgentWaitFresh_others (F : Nat → Prop) (st : Stepping) (ep : Core.EffectID) :
    Others F st (setAgentWaitFresh st ep) := by
  unfold setAgentWaitFresh; keeps_unfold; others_peel
  all_goals ret_others id

theorem setAgentWaitFailure_others (F : Nat → Prop) (st : Stepping) (ep : Core.EffectID) (f : FailedInput) :
    Others F st (setAgentWaitFailure st ep f) := by
  unfold setAgentWaitFailure; keeps_unfold; others_peel
  all_goals ret_others id

theorem setChildrenWaitFresh_others (F : Nat → Prop) (st : Stepping) (task : String) :
    Others F st (setChildrenWaitFresh st task) := by
  unfold setChildrenWaitFresh; others_peel

theorem spend_others (F : Nat → Prop) (st : Stepping) (r : Report) : Others F st (spend st r) := by
  unfold spend; others_peel

/-- Entering a task writes only the task at its id's index. -/
theorem enter_others (F : Nat → Prop) (st : Stepping) (t : Task) (mb : Bool) (c : Handoff) (reason : String)
    (ended : Notice) (hk : key t = key (st.s.tasks.getD (taskIndex st.s.tasks t.id).1 default))
    (hF : F (taskIndex st.s.tasks t.id).1) : Others F st (enter st t mb c reason ended) := fun j hj => by
  have hfr := enter_frame st t mb c reason ended hk
  have hne : j ≠ (taskIndex st.s.tasks t.id).1 := fun h => hj (h ▸ hF)
  rw [hfr.2.1 j hne]
  exact StepS.refl _

/-! ## The moves -/

/-- A start that begins no new session. -/
abbrev Stale (x : Effect) : Prop := x.owe.fresh = false

/-- Closes `Ok s e Y` from `h : Ok s e X`, where `Y` is `X` through writes `keeps_peel` reads. -/
macro "ok_keep" h:term : tactic =>
  `(tactic| (refine Ok.keeps (S := Stale) $h ?_ (fun _ h => h); keeps_peel))

theorem Ok.reset {s : State} {e : Event} {X : Stepping} (h : Ok s e X) (ti : Nat)
    (hL : LeavesBy s e (s.tasks.getD ti default)) :
    Ok s e (resetReruns X ti) ∧ (ti < X.s.tasks.length → ((resetReruns X ti).s.tasks.getD ti default).reruns = 0) := by
  unfold resetReruns
  refine ⟨h.put _ ti _ rfl rfl fun _ => ⟨(h.task ti).1, Or.inr (Or.inr ⟨rfl, hL⟩)⟩, fun hti => ?_⟩
  show ((putTask X.s.tasks ti _).getD ti default).reruns = 0
  rw [putTask_getD]
  simp [hti]

/-! ## What the step keeps of the tasks it may take off their places -/

/-- Every task of the stepping is its input task through writes that keep what a settle reads of it
(`StepS`), or the event may take the input task off its place. -/
def TrackS (s : State) (e : Event) (st : Stepping) : Prop :=
  ∀ j, StepS (s.tasks.getD j default) (st.s.tasks.getD j default) ∨ LeavesBy s e (s.tasks.getD j default)

theorem trackS_init (s : State) (e : Event) (t : Core.Time) : TrackS s e { s, effects := [], «at» := t } :=
  fun _ => Or.inl (StepS.refl _)

theorem TrackS.others {s : State} {e : Event} {a b : Stepping} {F : Nat → Prop} (h : TrackS s e a)
    (ho : Others F a b) (hF : ∀ j, F j → LeavesBy s e (s.tasks.getD j default)) : TrackS s e b := fun j => by
  by_cases hj : F j
  · exact Or.inr (hF j hj)
  · rcases h j with h | h
    · exact Or.inl (h.trans (ho j hj))
    · exact Or.inr h

/-- Every task of the stepping is its input task, or the event may take the input task off its place. -/
def TrackE (s : State) (e : Event) (st : Stepping) : Prop :=
  ∀ j, st.s.tasks.getD j default = s.tasks.getD j default ∨ LeavesBy s e (s.tasks.getD j default)

theorem trackE_init (s : State) (e : Event) (t : Core.Time) : TrackE s e { s, effects := [], «at» := t } :=
  fun _ => Or.inl rfl

theorem TrackE.trackS {s : State} {e : Event} {st : Stepping} (h : TrackE s e st) : TrackS s e st := fun j => by
  rcases h j with h | h
  · exact Or.inl (h ▸ StepS.refl _)
  · exact Or.inr h

/-- A write that keeps every task's but at indices the event may take off their places. -/
theorem TrackE.frame {s : State} {e : Event} {a b : Stepping} {F : Nat → Prop} (h : TrackE s e a)
    (ho : ∀ j, ¬ F j → b.s.tasks.getD j default = a.s.tasks.getD j default)
    (hF : ∀ j, F j → LeavesBy s e (s.tasks.getD j default)) : TrackE s e b := fun j => by
  by_cases hj : F j
  · exact Or.inr (hF j hj)
  · rw [ho j hj]; exact h j

theorem TrackE.same {s : State} {e : Event} {a b : Stepping} (h : TrackE s e a) (ht : b.s.tasks = a.s.tasks) :
    TrackE s e b := fun j => by rw [ht]; exact h j

theorem putTask_ids {l : List Task} {k : Nat} {u : Task} (hid : u.id = (l.getD k default).id) :
    (putTask l k u).map (·.id) = l.map (·.id) := by
  apply List.ext_getElem (by simp [putTask])
  intro n h1 h2
  simp only [List.getElem_map]
  have := congrArg Task.id (putTask_getD l k n u)
  have hn : n < l.length := by simpa using h2
  have hn' : n < (putTask l k u).length := by simpa using h1
  simp only [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hn, List.getElem?_eq_getElem hn',
    Option.getD_some] at this
  rw [this]
  split
  · rename_i hk; obtain ⟨rfl, -⟩ := hk; rw [hid]; simp [List.getD_eq_getElem?_getD, hn]
  · rfl

/-- Writing `u` at `k`, of the id there, in a list of distinct ids: `u` is then the first of its id. -/
theorem put_index {l : List Task} (hN : (l.map (·.id)).Nodup) {k : Nat} (hk : k < l.length) {u : Task}
    (hid : u.id = (l.getD k default).id) :
    taskIndex (putTask l k u) u.id = (k, true) ∧ (putTask l k u).getD k default = u := by
  have hget : (putTask l k u).getD k default = u := by rw [putTask_getD]; simp [hk]
  have hN' : ((putTask l k u).map (·.id)).Nodup := by rw [putTask_ids hid]; exact hN
  have := taskIndex_nodup hN' (j := k) (by simpa [putTask] using hk)
  rw [hget] at this
  exact ⟨this, hget⟩

/-- Entering `u`, written at `ti` with the id there and a count the rule allows: every task's count still stands
as the rule allows, and the entry adds only starts of `u` at its place, none fresh. -/
theorem enter_put {s : State} {e : Event} {R : Stepping} (h : Ok s e R) (hN : (s.tasks.map (·.id)).Nodup)
    {ti : Nat} (hti : ti < s.tasks.length) (u : Task) (hid : u.id = (R.s.tasks.getD ti default).id)
    (hc : Count s e (s.tasks.getD ti default) u) (s' : State) (hs : s'.tasks = putTask R.s.tasks ti u)
    (hr : s'.rerunFreshAfter = R.s.rerunFreshAfter) (mb : Bool) (c : Handoff) (reason : String) (ended : Notice) :
    Ok s e ⟨s', R.effects, R.«at»⟩ ∧
      Keeps (StartOf u) ⟨s', R.effects, R.«at»⟩ (enter ⟨s', R.effects, R.«at»⟩ u mb c reason ended) := by
  have hRl : ti < R.s.tasks.length := by rw [h.len]; exact hti
  have hP : Ok s e ⟨s', R.effects, R.«at»⟩ := h.put s' ti u hs hr fun _ => hc
  obtain ⟨hidx, hget⟩ := put_index (h.nodup hN) hRl hid
  refine ⟨hP, enter_keeps _ u mb c reason ended ?_⟩
  show view u = view (s'.tasks.getD (taskIndex s'.tasks u.id).1 default)
  rw [hs, hidx]
  dsimp only
  rw [hget]

theorem enter_put_ok {s : State} {e : Event} {R : Stepping} (h : Ok s e R) (hN : (s.tasks.map (·.id)).Nodup)
    {ti : Nat} (hti : ti < s.tasks.length) (u : Task) (hid : u.id = (R.s.tasks.getD ti default).id)
    (hc : Count s e (s.tasks.getD ti default) u) (s' : State) (hs : s'.tasks = putTask R.s.tasks ti u)
    (hr : s'.rerunFreshAfter = R.s.rerunFreshAfter) (mb : Bool) (c : Handoff) (reason : String) (ended : Notice) :
    Ok s e (enter ⟨s', R.effects, R.«at»⟩ u mb c reason ended) :=
  (enter_put h hN hti u hid hc s' hs hr mb c reason ended).1.keeps
    (enter_put h hN hti u hid hc s' hs hr mb c reason ended).2 fun _ h => h.1

/-- Writing `u` at `ti`, of the id there, then entering it, writes no other task. -/
theorem enter_put_others {R : Stepping} (hN : (R.s.tasks.map (·.id)).Nodup) {ti : Nat} (hti : ti < R.s.tasks.length)
    (u : Task) (hid : u.id = (R.s.tasks.getD ti default).id) (s' : State) (hs : s'.tasks = putTask R.s.tasks ti u)
    (mb : Bool) (c : Handoff) (reason : String) (ended : Notice) (F : Nat → Prop) (hF : F ti) :
    (∀ j, j ≠ ti → (enter ⟨s', R.effects, R.«at»⟩ u mb c reason ended).s.tasks.getD j default =
      R.s.tasks.getD j default) ∧ Others F R (enter ⟨s', R.effects, R.«at»⟩ u mb c reason ended) := by
  obtain ⟨hidx, hget⟩ := put_index hN hti hid
  have hk : key u = key ((⟨s', R.effects, R.«at»⟩ : Stepping).s.tasks.getD
      (taskIndex (⟨s', R.effects, R.«at»⟩ : Stepping).s.tasks u.id).1 default) := by
    show key u = key (s'.tasks.getD (taskIndex s'.tasks u.id).1 default)
    rw [hs, hidx]; dsimp only; rw [hget]
  have hfr := enter_frame ⟨s', R.effects, R.«at»⟩ u mb c reason ended hk
  have hi : (taskIndex (⟨s', R.effects, R.«at»⟩ : Stepping).s.tasks u.id).1 = ti := by
    show (taskIndex s'.tasks u.id).1 = ti
    rw [hs, hidx]
  rw [hi] at hfr
  have hput : ∀ j, j ≠ ti → s'.tasks.getD j default = R.s.tasks.getD j default := fun j hj => by
    rw [hs, putTask_getD]; simp [hj]
  refine ⟨fun j hj => (hfr.2.1 j hj).trans (hput j hj), fun j hj => ?_⟩
  have hne : j ≠ ti := fun h => hj (h ▸ hF)
  rw [hfr.2.1 j hne, hput j hne]
  exact StepS.refl _

theorem moveOn_ok {s : State} {e : Event} {st : Stepping} {ti : Nat} {c : Handoff} {ended : Notice}
    {worked : StepRecord} (h : Ok s e st) (hN : (s.tasks.map (·.id)).Nodup) (hti : ti < s.tasks.length)
    (hL : LeavesBy s e (s.tasks.getD ti default)) :
    Ok s e (moveOn st ti c ended worked) ∧ Others (· = ti) st (moveOn st ti c ended worked) := by
  have hP := h.keeps (passAttested_keeps Stale st ti) (fun _ h => h)
  have hPo := passAttested_others (· = ti) st ti rfl
  unfold moveOn
  keeps_unfold
  generalize passAttested st ti = p at hP hPo ⊢
  obtain ⟨held, X⟩ := p
  dsimp only at hP hPo ⊢
  have hXl : ti < X.s.tasks.length := by rw [hP.len]; exact hti
  obtain ⟨hR, h0⟩ := hP.reset ti hL
  have h0 := h0 hXl
  have hRo : Others (· = ti) st (resetReruns X ti) := hPo.mkPut _ ti _ rfl (Or.inl rfl)
  generalize resetReruns X ti = R at hR h0 hRo ⊢
  have hRl : ti < R.s.tasks.length := by rw [hR.len]; exact hti
  split
  · split
    · exact ⟨by ok_keep hR, hRo.emit _⟩
    · exact ⟨hR, hRo⟩
  · refine ⟨Ok.keeps (S := Stale) ?_ ((Keeps.refl _ _).emit _ (by quiet_kind)) (fun _ h => h), Others.emit ?_ _⟩
    · split
      · ok_keep hR
      · refine enter_put_ok hR hN hti _ ?_ ?_ _ ?_ ?_ false c "" ended
        · rfl
        · exact ⟨(hR.task ti).1, Or.inr (Or.inr ⟨h0, hL⟩)⟩
        · rfl
        · rfl
    · split
      · refine Others.tellEnded ?_ _
        exact (hRo.forget _).mkPut _ ti _ rfl (Or.inl rfl)
      · refine hRo.trans (enter_put_others (F := (· = ti)) (hR.nodup hN) hRl _ ?_ _ ?_ false c "" ended rfl).2
        · rfl
        · rfl

/-- A write of the task at `k` that keeps its id, place and count, or keeps its id and sets its count to 0 where
the event may take the input's task at `k` off its place. -/
theorem Ok.putCount {s : State} {e : Event} {X : Stepping} (h : Ok s e X) (s' : State) (k : Nat) (u : Task)
    (ht : s'.tasks = putTask X.s.tasks k u) (hr : s'.rerunFreshAfter = X.s.rerunFreshAfter)
    (hc : k < X.s.tasks.length → view u = view (X.s.tasks.getD k default) ∨
      (u.id = (X.s.tasks.getD k default).id ∧ u.reruns = 0 ∧ LeavesBy s e (s.tasks.getD k default))) :
    Ok s e ⟨s', X.effects, X.«at»⟩ := by
  refine h.put s' k u ht hr fun hk => ?_
  rcases hc hk with hv | ⟨hid, h0, hL⟩
  · exact (h.task k).view hv
  · exact ⟨hid.trans (h.task k).1, Or.inr (Or.inr ⟨h0, hL⟩)⟩

/-- A settle's rejoin of the task at `ti`: at its own place it keeps the task's id, line, place and count and the
task waits for its join, not its attestation; elsewhere it sets the count to 0, where the input task is one a
settle may take off its place. -/
theorem rejoinAttester_ok {s : State} {e : Event} {st : Stepping} (h : Ok s e st) (hT : TrackS s e st) (ti : Nat)
    (hS : ∀ t, SettleTakes t → LeavesBy s e t) :
    Ok s e (rejoinAttester st ti) ∧ TrackS s e (rejoinAttester st ti) := by
  have hJ : implements (st.s.tasks.getD ti default) = false →
      firstAttesting (st.s.tasks.getD ti default) ≠ (st.s.tasks.getD ti default).«at» →
      LeavesBy s e (s.tasks.getD ti default) := fun h1 h2 => by
    rcases hT ti with hs | hL
    · refine hS _ (Or.inr ⟨?_, ?_⟩)
      · have : implements (st.s.tasks.getD ti default) = implements (s.tasks.getD ti default) := by
          unfold implements; rw [hs.2.1]
        rw [← this]; exact h1
      · have hf : firstAttesting (st.s.tasks.getD ti default) = firstAttesting (s.tasks.getD ti default) := by
          unfold firstAttesting; rw [hs.2.1]
        rw [← hf, ← hs.2.2.1]; exact h2
    · exact hL
  unfold rejoinAttester
  keeps_unfold
  split
  · exact ⟨h, hT⟩
  · rename_i himp
    have hi : implements (st.s.tasks.getD ti default) = false := by
      simp only [Bool.or_eq_true, Bool.not_eq_true'] at himp
      cases hh : implements (st.s.tasks.getD ti default)
      · rfl
      · exact absurd (Or.inl hh) himp
    have hM : Ok s e (mootOwed st (fun o => o.task == (st.s.tasks.getD ti default).id) Core.EntrySuperseded) := by
      ok_keep h
    have hv := mootOwed_tasks st (fun o => o.task == (st.s.tasks.getD ti default).id) Core.EntrySuperseded
    generalize mootOwed st (fun o => o.task == (st.s.tasks.getD ti default).id) Core.EntrySuperseded = M at hM hv ⊢
    refine ⟨Ok.keeps (S := Stale) ?_ ((Keeps.refl _ _).emit _ (by quiet_kind)) (fun _ h => h), fun j => ?_⟩
    · refine hM.putCount _ ti _ rfl rfl fun _ => ?_
      rw [hv]
      split
      · rename_i hp
        exact Or.inl (by simp only [view, beq_iff_eq] at hp ⊢; rw [hp])
      · rename_i hp
        exact Or.inr ⟨rfl, rfl, hJ hi (by simpa using hp)⟩
    · show StepS _ ((putTask M.s.tasks ti _).getD j default) ∨ _
      rw [putTask_getD, hv]
      split
      · rename_i hj
        obtain ⟨rfl, -⟩ := hj
        split
        · rename_i hp
          rcases hT j with hs | hL
          · refine Or.inl (hs.trans ⟨rfl, rfl, by simpa using hp, fun _ h2 => ?_⟩)
            simp only [WaitJoin, WaitAttestation, String.reduceEq] at h2
          · exact Or.inr hL
        · rename_i hp
          exact Or.inr (hJ hi (by simpa using hp))
      · exact hT j

theorem taskIndex_lt_of_mem {l : List Task} {id : String} (h : id ∈ l.map (·.id)) :
    (taskIndex l id).1 < l.length := by
  rw [taskIndex_eq]
  cases hi : firstIndex id (l.map (·.id)) with
  | none => exact absurd h (firstIndex_none hi)
  | some k =>
    have := firstIndex_some_get hi
    have hk : k < (l.map (·.id)).length := (List.getElem?_eq_some_iff.mp this).1
    simpa using hk

/-- In a list of distinct ids, the task at the index of a member's id is the member. -/
theorem getD_of_mem {l : List Task} (hN : (l.map (·.id)).Nodup) {t : Task} (ht : t ∈ l) :
    l.getD (taskIndex l t.id).1 default = t := by
  obtain ⟨k, hk, rfl⟩ := List.getElem_of_mem ht
  have := taskIndex_nodup hN hk
  simp only [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hk, Option.getD_some] at this
  rw [this]
  simp [List.getD_eq_getElem?_getD, hk]

theorem settleAttestations_ok {s : State} {e : Event} {st : Stepping} (h : Ok s e st) (hT : TrackS s e st)
    (hN : (s.tasks.map (·.id)).Nodup) (hS : ∀ t, SettleTakes t → LeavesBy s e t) :
    Ok s e (settleAttestations st) := by
  have hF := h.keeps (finishAttested_keeps Stale st) (fun _ h => h)
  have hFT : TrackS s e (finishAttested st) := hT.others (finishAttested_others (fun _ => False) st) (fun _ h => h.elim)
  unfold settleAttestations
  keeps_unfold
  split
  · exact h
  · generalize finishAttested st = F at hF hFT ⊢
    refine (forIn_inv_mem _ _ _ (fun b => Ok s e b ∧ TrackS s e b) ⟨hF, hFT⟩ ?_).1
    intro t ht b ⟨hb, hbT⟩
    have hlt : (taskIndex b.s.tasks t.id).1 < s.tasks.length := by
      rw [← hb.len]
      refine taskIndex_lt_of_mem ?_
      rw [hb.ids, ← hF.ids]
      exact List.mem_map_of_mem ht
    have hidx : (taskIndex b.s.tasks t.id).1 = (taskIndex F.s.tasks t.id).1 := by
      rw [taskIndex_of_ids _ (hb.ids.trans hF.ids.symm)]
    have htF : F.s.tasks.getD (taskIndex b.s.tasks t.id).1 default = t := by
      rw [hidx]; exact getD_of_mem (hF.nodup hN) ht
    -- a move on: `t` runs and waits for its attestation
    have hmv : t.state = TaskRunning → t.wait = WaitAttestation →
        LeavesBy s e (s.tasks.getD (taskIndex b.s.tasks t.id).1 default) := fun h1 h2 => by
      rcases hFT (taskIndex b.s.tasks t.id).1 with hs | hL
      · rw [htF] at hs
        exact hS _ (Or.inl (hs.2.2.2 h1 h2))
      · exact hL
    have hmove : t.state = TaskRunning → t.wait = WaitAttestation → ∀ (c : Handoff) (n : Notice) (w : StepRecord),
        Ok s e (moveOn b (taskIndex b.s.tasks t.id).1 c n w) ∧
          TrackS s e (moveOn b (taskIndex b.s.tasks t.id).1 c n w) := fun h1 h2 c n w => by
      obtain ⟨ho, hoo⟩ := moveOn_ok (c := c) (ended := n) (worked := w) hb hN hlt (hmv h1 h2)
      exact ⟨ho, hbT.others hoo fun j hj => hj ▸ hmv h1 h2⟩
    split
    · exact rejoinAttester_ok hb hbT _ hS
    split
    · exact ⟨hb, hbT⟩
    rename_i hg
    have h12 : t.state = TaskRunning ∧ t.wait = WaitAttestation := by
      simp only [Bool.or_eq_true, bne_iff_ne, ne_eq, not_or, Decidable.not_not, Bool.not_eq_true'] at hg
      exact ⟨hg.1.1.1, hg.1.1.2⟩
    repeat' split
    all_goals first
      | exact ⟨hb, hbT⟩
      | exact rejoinAttester_ok hb hbT _ hS
      | exact hmove h12.1 h12.2 _ _ _

/-! ## The returns -/

theorem countRound_view (s : State) (t : Task) (pr : PullRequest) (p : Int64) :
    view (countRound s t pr p).1 = view t := by
  unfold countRound
  keeps_unfold
  repeat' split
  all_goals rfl

/-- No effect of `l` is a start. -/
def NoStart (l : List Effect) : Prop := ∀ x ∈ l, isAnyStart x = false

theorem NoStart.nil : NoStart [] := fun _ h => by cases h

theorem NoStart.append {l m : List Effect} (hl : NoStart l) (hm : NoStart m) : NoStart (l ++ m) := fun x hx => by
  rcases List.mem_append.mp hx with hx | hx
  · exact hl x hx
  · exact hm x hx

theorem NoStart.single {e : Effect} (he : isAnyStart e = false) : NoStart [e] := fun x hx => by
  rw [List.mem_singleton.mp hx]; exact he

theorem NoStart.loop {α : Type} (l : List α) (init : List Effect) (f : α → List Effect → Id (ForInStep (List Effect)))
    (h : NoStart init) (hf : ∀ x b, NoStart b → NoStart (ForInStep.val (f x b))) :
    NoStart (ForIn.forIn (m := Id) l init f) :=
  forIn_inv l init f NoStart h hf

/-- Closes `isAnyStart e = false` for a literal effect of a kind that is no start. -/
macro "quiet_lit" : tactic =>
  `(tactic| simp only [isAnyStart, EffectNotice, EffectMoot, EffectOpen, EffectOweTask, EffectAwaitAgent,
    EffectAwaitChildren, EffectClose, EffectEndStep, EffectPost, EffectTell, EffectJoin, EffectTakeMerge,
    EffectTellCloseHolds, EffectRecordDefect, EffectCancelTask, EffectRefuse, EffectOweEntry, EffectReportStep,
    EffectRateRetro, EffectRoleMessage, EffectJudgeClose, EffectReadMergeState, EffectReadInputs, EffectLateReview,
    String.reduceBEq, Bool.or_false, Bool.false_or])

/-- Closes `NoStart l` for a list the copy builds of literal effects of kinds that are no starts. -/
macro "nostart" : tactic =>
  `(tactic| repeat' (first
    | assumption
    | exact NoStart.nil
    | refine NoStart.append ?_ ?_
    | refine NoStart.single ?_
    | refine NoStart.loop _ _ _ ?_ ?_
    | intro _ _ _
    | simp only [val_yield, val_done]
    | quiet_lit
    | split
    | dsimp only))

theorem countRound_quiet (s : State) (t : Task) (pr : PullRequest) (p : Int64) :
    NoStart (countRound s t pr p).2 := by
  unfold countRound
  keeps_unfold
  nostart

/-- A loop whose passes each keep what `Keeps` reads, where a pass may read that its element is the list's. -/
theorem Keeps.loopMem {S : Effect → Prop} {α : Type} {a init : Stepping} (l : List α)
    (f : α → Stepping → Id (ForInStep Stepping)) (h : Keeps S a init)
    (hf : ∀ x ∈ l, ∀ b, Keeps S a b → Keeps S a (ForInStep.val (f x b))) : Keeps S a (ForIn.forIn l init f) :=
  forIn_inv_mem l init f (Keeps S a) h hf

/-- `returnInput` from where it has the input it writes, as `Inputs.lean` reads it: it writes `input` at `id`'s
index, enters it moved back, marks its owed start failed by `why`, and emits the round's `tells`. -/
def inputRest (st : Stepping) (id : String) (input : Task) (tells : List Effect) (why : FailedInput)
    (carried : Handoff) (reason : String) : Stepping := Id.run do
  let mut st := { st with s.tasks := putTask st.s.tasks (taskIndex st.s.tasks id).1 input }
  let owed := st.effects.length
  st := enter st input true carried reason default
  st := { st with effects := oweFailedFrom st.effects owed id why }
  for e in (st.effects.drop owed).reverse do
    if (e.kind == EffectOweTask || e.kind == EffectAwaitAgent) && e.owe.task == id then
      if e.kind == EffectAwaitAgent then st := setAgentWaitFailure st e.id why
      break
  for e in tells do
    st := (emit st e).2
  return st

theorem returnInput_eq (st : Stepping) (id : String) (place : Int64) (why : FailedInput) (counts : Bool)
    (carried : Handoff) (reason : String) :
    returnInput st id place why counts carried reason =
      let X := st.s.tasks.getD (taskIndex st.s.tasks id).1 default
      let X1 := { X with «at» := place, state := TaskRunning, wait := "", pass := X.pass + 1, reruns := 0 }
      let ct := if counts = true then countRound st.s X1 (ownPull X1) X.«at» else (X1, [])
      inputRest st id ct.1 ct.2 why carried reason := by
  unfold returnInput inputRest
  simp only [Id.run_bind, id_pure, id_run, id_bind]
  split <;> rfl

theorem inputRest_ok {s : State} {e : Event} {st : Stepping} (h : Ok s e st) (hN : (s.tasks.map (·.id)).Nodup)
    (id : String) (u : Task) (tells : List Effect) (why : FailedInput) (c : Handoff) (reason : String)
    (hlt : (taskIndex st.s.tasks id).1 < st.s.tasks.length)
    (hid : u.id = (st.s.tasks.getD (taskIndex st.s.tasks id).1 default).id) (h0 : u.reruns = 0)
    (hL : LeavesBy s e (s.tasks.getD (taskIndex st.s.tasks id).1 default)) (ht : NoStart tells) :
    Ok s e (inputRest st id u tells why c reason) := by
  have hti : (taskIndex st.s.tasks id).1 < s.tasks.length := by rw [← h.len]; exact hlt
  obtain ⟨hP, hk⟩ := enter_put h hN hti u hid ⟨hid.trans (h.task _).1, Or.inr (Or.inr ⟨h0, hL⟩)⟩
    { st.s with tasks := putTask st.s.tasks (taskIndex st.s.tasks id).1 u } rfl rfl true c reason default
  have hE := hP.keeps hk fun _ h => h.1
  obtain ⟨-, -, -, m, hm, hmS⟩ := hk
  unfold inputRest
  keeps_unfold
  generalize enter _ u true c reason default = E at hE hm ⊢
  have hE' : Ok s e { E with effects := oweFailedFrom E.effects st.effects.length id why } := by
    refine ⟨hE.len, hE.task, hE.limit, fun x hx hs hf => ?_⟩
    change x ∈ oweFailedFrom E.effects st.effects.length id why at hx
    rw [hm] at hx
    exact hP.fresh x (failed_mark _ m id why (fun y hy hs => (hmS y hy hs).1) x hx hs hf) hs hf
  refine Ok.keeps (S := Stale) hE' ?_ (fun _ h => h)
  refine Keeps.loopMem _ _ ?_ ?_
  · keeps_peel
  · intro x hx b hb
    simp only [val_yield]
    exact hb.emit _ fun hs => absurd ((ht x hx).symm.trans hs) (by decide)

theorem returnInput_ok {s : State} {e : Event} {st : Stepping} (h : Ok s e st) (hN : (s.tasks.map (·.id)).Nodup)
    (id : String) (place : Int64) (why : FailedInput) (counts : Bool) (c : Handoff)
    (reason : String) (hlt : (taskIndex st.s.tasks id).1 < st.s.tasks.length)
    (hL : LeavesBy s e (s.tasks.getD (taskIndex st.s.tasks id).1 default)) :
    Ok s e (returnInput st id place why counts c reason) := by
  rw [returnInput_eq]
  dsimp only
  refine inputRest_ok h hN id _ _ why c reason hlt ?_ ?_ hL ?_
  · split
    · exact congrArg Prod.fst (countRound_view _ _ _ _)
    · rfl
  · split
    · exact (congrArg (fun v => v.2.2) (countRound_view _ _ _ _))
    · rfl
  · split
    · exact countRound_quiet _ _ _ _
    · exact NoStart.nil

theorem lastImplementation_default : lastImplementation default = 0 := rfl

/-! ## Writes that keep every task but at given indices -/

/-- Every task of `b` not at an index of `F` is `a`'s. -/
def OthersE (F : Nat → Prop) (a b : Stepping) : Prop :=
  ∀ j, ¬ F j → b.s.tasks.getD j default = a.s.tasks.getD j default

theorem OthersE.refl (F : Nat → Prop) (a : Stepping) : OthersE F a a := fun _ _ => rfl

theorem OthersE.trans {F : Nat → Prop} {a b c : Stepping} (h1 : OthersE F a b) (h2 : OthersE F b c) :
    OthersE F a c := fun j hj => (h2 j hj).trans (h1 j hj)

theorem OthersE.same {F : Nat → Prop} {a b c : Stepping} (h : OthersE F a b) (ht : c.s.tasks = b.s.tasks) :
    OthersE F a c := fun j hj => by rw [ht]; exact h j hj

theorem OthersE.ite {F : Nat → Prop} {a b c : Stepping} {q : Prop} [Decidable q] (h1 : OthersE F a b)
    (h2 : OthersE F a c) : OthersE F a (if q then b else c) := by
  split
  · exact h1
  · exact h2

theorem OthersE.mk {F : Nat → Prop} {a X : Stepping} (h : OthersE F a X) (s' : State) (ht : s'.tasks = X.s.tasks) :
    OthersE F a ⟨s', X.effects, X.«at»⟩ := h.same ht

theorem OthersE.mkPut {F : Nat → Prop} {a X : Stepping} (h : OthersE F a X) (s' : State) (k : Nat) (u : Task)
    (ht : s'.tasks = putTask X.s.tasks k u) (hk : F k) : OthersE F a ⟨s', X.effects, X.«at»⟩ := fun j hj => by
  show s'.tasks.getD j default = _
  rw [ht, putTask_getD]
  split
  · rename_i hjk; exact absurd (hjk.1 ▸ hk) hj
  · exact h j hj

theorem TrackE.othersE {s : State} {e : Event} {a b : Stepping} {F : Nat → Prop} (h : TrackE s e a)
    (ho : OthersE F a b) (hF : ∀ j, F j → LeavesBy s e (s.tasks.getD j default)) : TrackE s e b :=
  h.frame ho hF

/-- Peels a goal `OthersE F a (f …)` through the writes that keep the tasks or write one at an index of `F`. -/
macro "othersE_peel" : tactic =>
  `(tactic| repeat' (first
    | with_reducible assumption
    | with_reducible exact OthersE.refl _ _
    | with_reducible refine OthersE.ite ?_ ?_
    | with_reducible refine OthersE.same ?_ (tellEnded_tasks _ _)
    | with_reducible refine OthersE.same ?_ (closeOwed_tasks _ _ _)
    | with_reducible refine OthersE.same ?_ (mootOwed_tasks _ _ _)
    | with_reducible refine OthersE.same ?_ (forgetRunningAgent_tasks _ _)
    | with_reducible refine OthersE.same ?_ (emit_tasks _ _)
    | (guard_mk; with_reducible refine OthersE.mk ?_ _ rfl)
    | (guard_mk; with_reducible refine OthersE.mkPut ?_ _ _ _ rfl ?_)
    | rfl
    | dsimp only))

/-- Tasks a function keeps whole. -/
theorem tellInputHead_tasks (st : Stepping) (input source verdict head : String) :
    (tellInputHead st input source verdict head).s.tasks = st.s.tasks := by
  unfold tellInputHead; keeps_unfold
  refine forIn_inv _ _ _ (fun b : Stepping => b.s.tasks = st.s.tasks) rfl fun _ b hb => ?_
  repeat' split
  all_goals simp only [val_yield, val_done]
  all_goals first | exact hb | (dsimp only [emit]; exact hb)

theorem rejectedAttestation_tasks (st : Stepping) (t : Task) (row : Row) :
    (rejectedAttestation st t row).2.s.tasks = st.s.tasks := by
  unfold rejectedAttestation; keeps_unfold
  repeat' split
  all_goals first
    | rfl
    | (rename_i heq
       refine ret_inv _ _ _ (fun r => r.2.s.tasks = st.s.tasks) ?_ ?_ _ heq
       · intro r h; cases h
       intro x b r hr
       revert hr
       repeat' split
       all_goals
         intro hr
         simp only [val_yield, val_done, Option.some.injEq, reduceCtorEq] at hr
       all_goals subst hr; rfl)

theorem waitAttestation_othersE (F : Nat → Prop) (st : Stepping) (ti : Nat) (hF : F ti) :
    OthersE F st (waitAttestation st ti) := by
  unfold waitAttestation; othersE_peel

theorem keepAttestations_othersE (F : Nat → Prop) (st : Stepping) (ti : Nat) (r : Report) (kept : List Attestation)
    (hF : F ti) : OthersE F st (keepAttestations st ti r kept) := by
  unfold keepAttestations; keeps_unfold
  split
  · refine OthersE.same (OthersE.refl _ _) ?_
    exact forIn_inv _ _ _ (fun b : Stepping => b.s.tasks = st.s.tasks) rfl fun _ b hb => hb
  · refine OthersE.mkPut ?_ _ _ _ rfl hF
    refine OthersE.same (OthersE.refl _ _) ?_
    exact forIn_inv _ _ _ (fun b : Stepping => b.s.tasks = st.s.tasks) rfl fun _ b hb => hb

theorem setAgentWaitFailure_tasks' (st : Stepping) (ep : Core.EffectID) (why : FailedInput) :
    (setAgentWaitFailure st ep why).s.tasks = st.s.tasks := by
  unfold setAgentWaitFailure; keeps_unfold
  split
  · rename_i heq
    refine ret_inv _ _ _ (fun r : Stepping => r.s.tasks = st.s.tasks) ?_ ?_ _ heq
    · intro r h; cases h
    intro x b r hr
    revert hr
    repeat' split
    all_goals
      intro hr
      simp only [val_yield, val_done, Option.some.injEq, reduceCtorEq] at hr
    all_goals subst hr; rfl
  · rfl

/-- `inputRest` writes no task but the one at the input's index. -/
theorem inputRest_othersE (st : Stepping) (id : String) (u : Task) (tells : List Effect) (why : FailedInput)
    (c : Handoff) (reason : String) (hN : (st.s.tasks.map (·.id)).Nodup)
    (hlt : (taskIndex st.s.tasks id).1 < st.s.tasks.length)
    (hid : u.id = (st.s.tasks.getD (taskIndex st.s.tasks id).1 default).id) (F : Nat → Prop)
    (hF : F (taskIndex st.s.tasks id).1) : OthersE F st (inputRest st id u tells why c reason) := by
  have hfr := (enter_put_others hN hlt u hid
    { st.s with tasks := putTask st.s.tasks (taskIndex st.s.tasks id).1 u } rfl true c reason default F hF).1
  unfold inputRest
  keeps_unfold
  generalize enter _ u true c reason default = E at hfr ⊢
  intro j hj
  have hne : j ≠ (taskIndex st.s.tasks id).1 := fun h => hj (h ▸ hF)
  have h1 : ∀ (X : Stepping), X.s.tasks = E.s.tasks → X.s.tasks.getD j default = st.s.tasks.getD j default :=
    fun X hX => by rw [hX]; exact hfr j hne
  apply h1
  refine forIn_inv _ _ _ (fun b : Stepping => b.s.tasks = E.s.tasks) ?_ fun _ b hb => by
    simp only [val_yield]; exact hb
  refine forIn_inv _ _ _ (fun b : Stepping => b.s.tasks = E.s.tasks) rfl fun _ b hb => ?_
  repeat' split
  all_goals simp only [val_yield, val_done]
  all_goals first
    | exact hb
    | exact (setAgentWaitFailure_tasks' _ _ _).trans hb

theorem returnInputs_ok {s : State} {e : Event} {st : Stepping} (h : Ok s e st) (hE : TrackE s e st)
    (hN : (s.tasks.map (·.id)).Nodup) (ids : List String) (base : FailedInput) (round : Bool) (c : Handoff)
    (reason : String) (hG : ∀ id ∈ ids, GoesBack (s.tasks.getD (taskIndex s.tasks id).1 default) →
      LeavesBy s e (s.tasks.getD (taskIndex s.tasks id).1 default)) :
    Ok s e (returnInputs st ids base round c reason) ∧ TrackE s e (returnInputs st ids base round c reason) := by
  unfold returnInputs
  keeps_unfold
  refine forIn_inv_mem _ _ _ (fun b => Ok s e b ∧ TrackE s e b) ⟨h, hE⟩ ?_
  intro id hid b ⟨hb, hbE⟩
  split
  · exact ⟨hb, hbE⟩
  · rename_i hc
    have hix : taskIndex b.s.tasks id = taskIndex s.tasks id := taskIndex_of_ids _ hb.ids
    have hlt : (taskIndex b.s.tasks id).1 < b.s.tasks.length := by
      rcases Nat.lt_or_ge (taskIndex b.s.tasks id).1 b.s.tasks.length with hlt | hge
      · exact hlt
      have hd : b.s.tasks.getD (taskIndex b.s.tasks id).1 default = default := by
        rw [List.getD_eq_getElem?_getD, List.getElem?_eq_none hge]; rfl
      rw [hd, lastImplementation_default] at hc
      simp at hc
    have hgb : GoesBack (b.s.tasks.getD (taskIndex b.s.tasks id).1 default) := by
      simp only [Bool.or_eq_true, Bool.not_eq_true', beq_iff_eq, not_or, Bool.not_eq_false] at hc
      exact ⟨hc.1, hc.2⟩
    have hL : LeavesBy s e (s.tasks.getD (taskIndex b.s.tasks id).1 default) := by
      rcases hbE (taskIndex b.s.tasks id).1 with hq | hq
      · rw [hix] at hq hgb ⊢; rw [hq] at hgb; exact hG id hid hgb
      · exact hq
    refine ⟨returnInput_ok hb hN _ _ _ _ c reason hlt hL, ?_⟩
    refine hbE.othersE (F := (· = (taskIndex b.s.tasks id).1)) ?_ fun j hj => hj ▸ hL
    rw [returnInput_eq]
    dsimp only
    refine inputRest_othersE _ _ _ _ _ _ _ (hb.nodup hN) hlt ?_ _ rfl
    split
    · exact congrArg Prod.fst (countRound_view _ _ _ _)
    · rfl

theorem returnAttested_ok {s : State} {e : Event} {st : Stepping} (h : Ok s e st) (hE : TrackE s e st)
    (hN : (s.tasks.map (·.id)).Nodup) (ti : Nat) (c : Handoff) (round : Bool)
    (hown : LeavesBy s e (s.tasks.getD ti default))
    (hG : ∀ j, GoesBack (s.tasks.getD j default) → LeavesBy s e (s.tasks.getD j default)) :
    Ok s e (returnAttested st ti c round).2 ∧ TrackE s e (returnAttested st ti c round).2 ∧
      ((returnAttested st ti c round).1 = false → (returnAttested st ti c round).2 = st) := by
  unfold returnAttested
  keeps_unfold
  split
  · exact ⟨h, hE, fun _ => rfl⟩
  · split
    · exact ⟨h, hE, fun _ => rfl⟩
    · refine ⟨?_, ?_, fun h => by simp at h⟩
      · refine (returnInputs_ok ?_ ?_ hN _ _ _ c _ fun _ _ hg => hG _ hg).1
        · ok_keep h
        · refine hE.othersE (F := (· = ti)) ?_ fun j hj => hj ▸ hown
          refine OthersE.same (waitAttestation_othersE _ st ti rfl) ?_
          exact forIn_inv _ _ _ (fun b : Stepping => b.s.tasks = (waitAttestation st ti).s.tasks) rfl
            fun _ b hb => (tellInputHead_tasks _ _ _ _ _).trans hb
      · refine (returnInputs_ok ?_ ?_ hN _ _ _ c _ fun _ _ hg => hG _ hg).2
        · ok_keep h
        · refine hE.othersE (F := (· = ti)) ?_ fun j hj => hj ▸ hown
          refine OthersE.same (waitAttestation_othersE _ st ti rfl) ?_
          exact forIn_inv _ _ _ (fun b : Stepping => b.s.tasks = (waitAttestation st ti).s.tasks) rfl
            fun _ b hb => (tellInputHead_tasks _ _ _ _ _).trans hb

/-! ## The run again -/

theorem rerunTells_quiet (s : State) (t : Task) (again : Bool) : NoStart (rerunTells s t again).2 := by
  unfold rerunTells
  keeps_unfold
  nostart

theorem int64_not_le_zero {h : Int64} (hh : ¬ (h ≤ 0)) : 0 < h := by
  rcases Int64.lt_or_le 0 h with hl | hl
  · exact hl
  · exact absurd hl hh

/-- The run again starts fresh exactly where the step ran again, the limit is above 0 and the count reached it. -/
theorem rerunTells_fresh (s : State) (t : Task) (again : Bool) (h : (rerunTells s t again).1 = true) :
    0 < s.rerunFreshAfter ∧ again = true ∧ t.reruns = s.rerunFreshAfter := by
  unfold rerunTells at h
  dsimp only at h
  split at h
  · simp at h
  · rename_i h1
    split at h
    · rename_i h2
      simp only [Bool.or_eq_true, Bool.not_eq_true', decide_eq_true_eq, not_or, Bool.not_eq_false] at h1
      exact ⟨int64_not_le_zero h1.2, h1.1, by simpa using h2⟩
    · split at h <;> simp at h

/-- Marking from the end of `P'`'s effects the last start of `id` among the starts of `u` an entry added: every start
that begins a new session is one of `P'`'s, or a start of `u` at its place. -/
theorem mark_ok {s : State} {e : Event} {P E : Stepping} {u : Task} (hP : Ok s e P) (hE : Ok s e E)
    (hk : Keeps (StartOf u) P E) (id : String)
    (hC : ∀ x : Effect, x.owe.task = u.id → x.owe.place = u.«at» → FreshCause s e x) :
    Ok s e { E with effects := (oweFreshFrom E.effects P.effects.length id).1 } := by
  obtain ⟨-, -, -, m, hm, hmS⟩ := hk
  refine ⟨hE.len, hE.task, hE.limit, fun x hx hs hf => ?_⟩
  change x ∈ (oweFreshFrom E.effects P.effects.length id).1 at hx
  rw [hm] at hx
  rcases fresh_mark _ m id x hx hs hf with hx | hx | ⟨y, hy, hys, -, rfl⟩
  · exact hP.fresh x hx hs hf
  · exact absurd (hf.symm.trans (hmS x hx hs).1) (by decide)
  · exact hC _ (hmS y hy hys).2.1 (hmS y hy hys).2.2

theorem countRound_id (s : State) (t : Task) (pr : PullRequest) (p : Int64) : (countRound s t pr p).1.id = t.id :=
  congrArg Prod.fst (countRound_view s t pr p)

theorem countRound_at (s : State) (t : Task) (pr : PullRequest) (p : Int64) :
    (countRound s t pr p).1.«at» = t.«at» :=
  congrArg (fun v => v.2.1) (countRound_view s t pr p)

theorem countRound_reruns (s : State) (t : Task) (pr : PullRequest) (p : Int64) :
    (countRound s t pr p).1.reruns = t.reruns :=
  congrArg (fun v => v.2.2) (countRound_view s t pr p)

theorem getD_mem {l : List Task} {k : Nat} (hk : k < l.length) : l.getD k default ∈ l := by
  rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hk]
  exact List.getElem_mem hk

/-- The end of a step that ran again: its tells and the run again's notices, then the run's `end_step`. -/
theorem tail_close {s : State} {e : Event} {X : Stepping} (h : Ok s e X) (l : List Effect) (hl : NoStart l)
    (endE : Effect) (hq : isAnyStart endE = false) :
    Ok s e (emit (ForIn.forIn (m := Id) l X fun e __s => ForInStep.yield (emit __s e).snd) endE).2 := by
  refine Ok.keeps (S := Stale) h ?_ (fun _ h => h)
  refine Keeps.emit (Keeps.loopMem _ _ (Keeps.refl _ _) fun x hx b hb => ?_) _ fun hs => absurd (hq.symm.trans hs)
    (by decide)
  exact hb.emit _ fun hs => absurd ((hl x hx).symm.trans hs) (by decide)

set_option maxHeartbeats 1000000 in
theorem returnWork_ok {s : State} {e : Event} {st : Stepping} (h : Pre s st) (hE0 : TrackE s e st)
    (hN : (s.tasks.map (·.id)).Nodup) {ti : Nat} (hti : ti < s.tasks.length)
    (hown : LeavesBy s e (s.tasks.getD ti default))
    (hG : ∀ j, GoesBack (s.tasks.getD j default) → LeavesBy s e (s.tasks.getD j default))
    (hF : FailsStep s e (s.tasks.getD ti default))
    (rt : Int64) (c : Handoff) (reason : String) (round : Bool) (ended : Notice) (worked : StepRecord) :
    Ok s e (returnWork st ti rt c reason round ended worked) ∧
      TrackS s e (returnWork st ti rt c reason round ended worked) := by
  have hO := h.ok e
  have hRA := returnAttested_ok hO hE0 hN ti c round hown hG
  have hstl : ti < st.s.tasks.length := by rw [hO.len]; exact hti
  unfold returnWork
  keeps_unfold
  split
  · exact ⟨(moveOn_ok (by ok_keep hO) hN hti hown).1,
      hE0.trackS.others ((recordDefect_others _ _ _).trans (moveOn_ok (by ok_keep hO) hN hti hown).2)
        fun j hj => hj ▸ hown⟩
  · split
    · split
      · exact ⟨by ok_keep hRA.1, hRA.2.1.trackS.others (F := fun _ => False) ((Others.refl _ _).emit _)
          fun _ (h : False) => h.elim⟩
      · exact ⟨hRA.1, hRA.2.1.trackS⟩
    · rename_i hret
      rw [hRA.2.2 (by simpa using hret)]
      split
      · exact ⟨hO, hE0.trackS⟩
      · have hv := h.view ti
        generalize hT : st.s.tasks.getD ti default = T at hv ⊢
        generalize returnPlace T rt = rp
        generalize (round || rp.2) = cnt
        generalize hA : (rp.1 == T.«at») = again
        generalize hu : (if cnt = true then (countRound st.s _ st.s.pullRequest T.«at»).fst else _) = u
        generalize htl : (if cnt = true then (countRound st.s _ st.s.pullRequest T.«at»).snd else []) = tells
        have huv : u.id = T.id ∧ u.«at» = rp.1 ∧ u.reruns = (if again = true then T.reruns + 1 else 0) := by
          rw [← hu]
          split
          · rw [countRound_id, countRound_at, countRound_reruns]; exact ⟨rfl, rfl, rfl⟩
          · exact ⟨rfl, rfl, rfl⟩
        have htells : NoStart tells := by
          rw [← htl]
          split
          · exact countRound_quiet _ _ _ _
          · exact NoStart.nil
        have hTid : T.id = (s.tasks.getD ti default).id := congrArg Prod.fst hv
        have hTat : T.«at» = (s.tasks.getD ti default).«at» := congrArg (fun v => v.2.1) hv
        have hTr : T.reruns = (s.tasks.getD ti default).reruns := congrArg (fun v => v.2.2) hv
        have hid : u.id = (st.s.tasks.getD ti default).id := by rw [hT]; exact huv.1
        have hc : Count s e (s.tasks.getD ti default) u := by
          refine ⟨huv.1.trans hTid, ?_⟩
          cases again
          · exact Or.inr (Or.inr ⟨by simpa using huv.2.2, hown⟩)
          · have hat : rp.1 = T.«at» := by simpa using hA
            refine Or.inr (Or.inl ⟨by rw [huv.2.2, hTr]; rfl, by rw [huv.2.1, hat, hTat], hF⟩)
        obtain ⟨hPok, hk⟩ := enter_put hO hN hti u hid hc { st.s with tasks := putTask st.s.tasks ti u } rfl rfl
          true c reason ended
        have hEo := (enter_put_others (F := (· = ti)) (hO.nodup hN) hstl u hid
          { st.s with tasks := putTask st.s.tasks ti u } rfl true c reason ended rfl).2
        have hE := hPok.keeps hk fun _ h => h.1
        generalize enter _ u true c reason ended = E at hk hE hEo ⊢
        have htt : NoStart (tells ++ (rerunTells E.s u again).2) := htells.append (rerunTells_quiet _ _ _)
        have hTS : ∀ X, Others (· = ti) st X → TrackS s e X := fun X hX =>
          hE0.trackS.others hX fun j hj => hj ▸ hown
        split
        · rename_i hfr
          obtain ⟨hH, hag, hur⟩ := rerunTells_fresh _ _ _ hfr
          have hM := mark_ok hPok hE hk u.id fun x hx hp => by
            refine Or.inl ⟨s.tasks.getD ti default, getD_mem hti, by rw [hx, huv.1, hTid], ?_, hF, ?_, ?_⟩
            · have hat : rp.1 = T.«at» := by simpa [hag] using hA
              rw [hp, huv.2.1, hat, hTat]
            · rw [← hE.limit]; exact hH
            · rw [← hTr, ← hE.limit, ← hur, huv.2.2, hag]; rfl
          split
          all_goals
            refine ⟨?_, hTS _ ?_⟩
            · refine tail_close ?_ _ htt _ (by quiet_lit)
              refine Ok.keeps (S := Stale) hM ?_ (fun _ h => h)
              keeps_peel
            · others_peel
        · exact ⟨tail_close hE _ htt _ (by quiet_lit), hTS _ (by others_peel)⟩

/-- A stepping reached from `st` by writes that keep every task's id, place and count, add no fresh start, and keep
what a settle reads of every task. -/
theorem okq {s : State} {e : Event} {st X : Stepping} (hO : Ok s e st) (hT : TrackS s e st)
    (hk : Keeps Stale st X) (ho : Others (fun _ => False) st X) : Ok s e X ∧ TrackS s e X :=
  ⟨hO.keeps hk fun _ h => h, hT.others ho fun _ (h : False) => h.elim⟩

theorem and_ite {P Q : Stepping → Prop} {q : Prop} [Decidable q] {a b : Stepping} (ha : P a ∧ Q a)
    (hb : P b ∧ Q b) : P (if q then a else b) ∧ Q (if q then a else b) := by
  split
  · exact ha
  · exact hb

set_option maxHeartbeats 1000000 in
theorem settleRound_ok {s : State} {e : Event} {st : Stepping} (h : Pre s st) (hE : TrackE s e st)
    (hN : (s.tasks.map (·.id)).Nodup) {ti : Nat} (hti : ti < s.tasks.length)
    (hown : LeavesBy s e (s.tasks.getD ti default))
    (hG : ∀ j, GoesBack (s.tasks.getD j default) → LeavesBy s e (s.tasks.getD j default))
    (hF : FailsStep s e (s.tasks.getD ti default))
    (row : Row) (before : Round) (at' : Core.Time) (c : Handoff) (ended : Notice) (worked : StepRecord) :
    Ok s e (settleRound st ti row before at' c ended worked) ∧
      TrackS s e (settleRound st ti row before at' c ended worked) := by
  have hO := h.ok e
  have hrj := returnWork_ok (Pre.keeps h (rejectedAttestation_keeps _ st (st.s.tasks.getD ti default) row)
    fun _ h => h) (hE.same (rejectedAttestation_tasks _ _ _)) hN hti hown hG hF
  have hrjq : Ok s e (rejectedAttestation st (st.s.tasks.getD ti default) row).2 ∧
      TrackS s e (rejectedAttestation st (st.s.tasks.getD ti default) row).2 :=
    okq hO hE.trackS (rejectedAttestation_keeps _ _ _ _) (rejectedAttestation_others _ _ _ _)
  have hapq : Ok s e (approveAttestation st (st.s.tasks.getD ti default) row).2 ∧
      TrackS s e (approveAttestation st (st.s.tasks.getD ti default) row).2 :=
    okq hO hE.trackS (approveAttestation_keeps _ _ _ _) (approveAttestation_others _ _ _ _)
  have hmv : ∀ (c : Handoff) (n : Notice) (w : StepRecord),
      Ok s e (moveOn (approveAttestation st (st.s.tasks.getD ti default) row).2 ti c n w) ∧
        TrackS s e (moveOn (approveAttestation st (st.s.tasks.getD ti default) row).2 ti c n w) := fun c n w =>
    ⟨(moveOn_ok hapq.1 hN hti hown).1,
      hE.trackS.others ((approveAttestation_others _ _ _ _).trans (moveOn_ok hapq.1 hN hti hown).2)
        fun j hj => hj ▸ hown⟩
  unfold settleRound
  keeps_unfold
  generalize reviewRound st.s (st.s.tasks.getD ti default) row at' = rr
  generalize approveAttestation st (st.s.tasks.getD ti default) row = ap at hapq hmv
  generalize rejectedAttestation st (st.s.tasks.getD ti default) row = rj at hrj hrjq
  refine and_ite (and_ite hrjq (hrj _ _ _ _ _ _)) (and_ite (and_ite hapq (hmv _ _ _)) ?_)
  repeat' first
    | exact ⟨hO, hE.trackS⟩
    | with_reducible refine and_ite ?_ ?_
    | (refine okq hO hE.trackS ?_ ?_ <;> first | (keeps_peel; done) | (others_peel; done))

/-! ## The handlers -/

/-- What a handler returns, read as a stepping. -/
def OkOut (s : State) (e : Event) (p : State × List Effect) : Prop := Ok s e ⟨p.1, p.2, 0⟩

theorem Ok.out {s : State} {e : Event} {st : Stepping} (h : Ok s e st) : OkOut s e (st.s, st.effects) :=
  ⟨h.len, h.task, h.limit, h.fresh⟩

theorem okInit (s : State) (e : Event) (t : Core.Time) : Ok s e { s, effects := [], «at» := t } :=
  (pre_init s t).ok e

theorem okOut_same (s : State) (e : Event) : OkOut s e (s, []) := okInit s e 0

/-- A write of the state that keeps its tasks and its limit, with no effect. -/
theorem okOut_mk (s : State) (e : Event) (s' : State) (ht : s'.tasks = s.tasks)
    (hr : s'.rerunFreshAfter = s.rerunFreshAfter) : OkOut s e (s', []) :=
  (okInit s e 0).write s' ht hr

/-- Closes `Ok s e X` from `h : Ok s e st`, `X` reached through writes `keeps_peel` reads. -/
macro "ok_from" h:term : tactic =>
  `(tactic| (refine Ok.keeps (S := Stale) $h ?_ (fun _ h => h); keeps_peel))

/-- Writing `u` at `ti` with the id, place and count there, then entering it, keeps every task's id, place and
count, and adds no fresh start. -/
theorem enter_put_keeps {R : Stepping} (hN : (R.s.tasks.map (·.id)).Nodup) {ti : Nat} (hti : ti < R.s.tasks.length)
    (u : Task) (hv : view u = view (R.s.tasks.getD ti default)) (s' : State) (hs : s'.tasks = putTask R.s.tasks ti u)
    (hr : s'.rerunFreshAfter = R.s.rerunFreshAfter) (mb : Bool) (c : Handoff) (reason : String) (ended : Notice) :
    Keeps Stale R (enter ⟨s', R.effects, R.«at»⟩ u mb c reason ended) := by
  have h1 : Keeps Stale R ⟨s', R.effects, R.«at»⟩ := (Keeps.refl _ _).mkPut s' ti u hs hr hv
  obtain ⟨hidx, hget⟩ := put_index hN hti (congrArg Prod.fst hv)
  refine h1.trans ((enter_keeps _ u mb c reason ended ?_).mono fun _ h => h.1)
  show view u = view (s'.tasks.getD (taskIndex s'.tasks u.id).1 default)
  rw [hs, hidx]
  dsimp only
  rw [hget]

theorem releaseHeldRetro_keeps (st : Stepping) (hN : (st.s.tasks.map (·.id)).Nodup) :
    Keeps Stale st (releaseHeldRetro st) := by
  unfold releaseHeldRetro
  keeps_unfold
  split
  · exact Keeps.refl _ _
  · rw [Std.Legacy.Range.forIn_eq_forIn_range']
    refine forIn_inv_mem _ _ _ (Keeps Stale st) (Keeps.refl _ _) ?_
    intro ti hti b hb
    have hl : ti < b.s.tasks.length := by
      rw [hb.1]; simp [List.mem_range', Std.Legacy.Range.size] at hti; omega
    have hbN : (b.s.tasks.map (·.id)).Nodup := by rw [hb.ids]; exact hN
    split
    · exact hb
    · split
      · exact hb
      · split
        · exact hb.trans (holdRetro_keeps _ _ _ _ _ _ rfl)
        · simp only [val_yield]
          refine hb.trans ?_
          refine enter_put_keeps (R := b) hbN hl _ ?_ _ ?_ ?_ _ _ _ _
          · rfl
          · rfl
          · rfl

/-- A settle: its moves on and rejoins (`settleAttestations`), the run ends (`endOverRuns`), the release of held
retros (`releaseHeldRetro`, which enters a task with its count) and the carried joins (`joinCarried`). -/
theorem settle_ok {s : State} {e : Event} (hk : e.kind = EventSettle) (hN : (s.tasks.map (·.id)).Nodup)
    (at_ : Core.Time) : OkOut s e (settle s at_) := by
  have hS : ∀ t, SettleTakes t → LeavesBy s e t := fun t h => Or.inr (Or.inl ⟨hk, h⟩)
  have h1 := settleAttestations_ok (okInit s e at_) (trackS_init s e at_) hN hS
  have h2 := h1.keeps (endOverRuns_keeps Stale _ none) (fun _ h => h)
  have h3 := h2.keeps (releaseHeldRetro_keeps _ (h2.nodup hN)) (fun _ h => h)
  exact (h3.keeps (joinCarried_keeps Stale _) (fun _ h => h)).out

theorem settleStart_ok (s : State) (e : Event) (at_ : Core.Time) (starting : StartPlace) :
    OkOut s e (settleStart s at_ starting) :=
  ((okInit s e at_).keeps (endOverRuns_keeps Stale _ _) (fun _ h => h)).out

theorem delivered_ok (s : State) (e : Event) (m : Owed → Bool) :
    OkOut s e ((closeOwed { s, effects := [], «at» := 0 } m Core.Delivered).s,
      (closeOwed { s, effects := [], «at» := 0 } m Core.Delivered).effects) :=
  ((okInit s e 0).keeps ((Keeps.refl _ _).closeOwed _ _) (fun _ h => h)).out

theorem agentWaitsWithdrawn_ok (s : State) (e : Event) (at_ : Core.Time) (g : Int64) (by_ : Core.Withdrawal) :
    OkOut s e (agentWaitsWithdrawn s at_ g by_) := by
  unfold agentWaitsWithdrawn
  keeps_unfold
  split
  · exact okOut_same s e
  · refine Ok.out ?_
    ok_from (okInit s e at_)

/-- `Ok.keeps` where a start the write adds may begin a new session for a cause the rule names. -/
theorem Ok.keepsC {s : State} {e : Event} {S : Effect → Prop} {a b : Stepping} (h : Ok s e a) (hk : Keeps S a b)
    (hS : ∀ x, S x → isAnyStart x = true → x.owe.fresh = true → FreshCause s e x) : Ok s e b := by
  obtain ⟨l, v, r, m, he, p⟩ := hk
  refine ⟨l.trans h.len, fun j => (h.task j).view (v j), r.trans h.limit, fun x hx hs hf => ?_⟩
  rw [he] at hx
  rcases List.mem_append.mp hx with hx | hx
  · exact h.fresh x hx hs hf
  · exact hS x (p x hx hs) hs hf

theorem found_get {l : List Task} {id : String} (h : (taskIndex l id).2 = true) :
    (taskIndex l id).1 < l.length ∧ (l.getD (taskIndex l id).1 default).id = id :=
  Workflow.Rows.Rerun.taskIndex_found' h

/-- The agent wait an `await_agent` stores: its start begins a new session where the event's start does. -/
theorem awaitAgent_tail_ok {s : State} {e : Event} (hk : e.kind = EventAwaitAgent) (at_ : Core.Time)
    (hf : (taskIndex s.tasks e.agentStart.task).2 = true)
    (hat : (s.tasks.getD (taskIndex s.tasks e.agentStart.task).1 default).«at» = e.agentStart.place)
    (m : Owed → Bool) (step : LineStep) (since : Core.Time) :
    OkOut s e
      ((waitAgent (forgetRunningAgent (mootOwed { s, effects := [], «at» := at_ } m Core.EntrySuperseded)
          (s.tasks.getD (taskIndex s.tasks e.agentStart.task).1 default).id)
        (s.tasks.getD (taskIndex s.tasks e.agentStart.task).1 default) step e.agentStart since).s,
       (waitAgent (forgetRunningAgent (mootOwed { s, effects := [], «at» := at_ } m Core.EntrySuperseded)
          (s.tasks.getD (taskIndex s.tasks e.agentStart.task).1 default).id)
        (s.tasks.getD (taskIndex s.tasks e.agentStart.task).1 default) step e.agentStart since).effects) := by
  have hid := (found_get hf).2
  generalize hT : s.tasks.getD (taskIndex s.tasks e.agentStart.task).1 default = T at hid hat
  have hk0 : Keeps Stale { s, effects := [], «at» := at_ }
      (forgetRunningAgent (mootOwed { s, effects := [], «at» := at_ } m Core.EntrySuperseded) T.id) :=
    ((Keeps.refl _ _).mootOwed _ _).forget _
  have hv : view T = view (s.tasks.getD (taskIndex s.tasks T.id).1 default) := by rw [hid, hT]
  have hX := (okInit s e at_).keeps hk0 (fun _ h => h)
  refine (hX.keepsC (waitAgent_keeps _ T step e.agentStart since (hk0.hv hv)) ?_).out
  intro x hx _ hfr
  refine Or.inr (Or.inr ⟨hk, hx.1, hx.2.1 ▸ hfr, hx.2.2.1.trans hid, hx.2.2.2.trans hat⟩)

theorem awaitAgent_ok {s : State} {e : Event} (hk : e.kind = EventAwaitAgent) (at_ : Core.Time) :
    OkOut s e (awaitAgent s at_ e.agentStart) := by
  unfold awaitAgent
  keeps_unfold
  split
  · exact okOut_same s e
  rename_i hf0
  have hf : (taskIndex s.tasks e.agentStart.task).2 = true := by simpa using hf0
  split
  · exact okOut_same s e
  rename_i hc
  have hat : (s.tasks.getD (taskIndex s.tasks e.agentStart.task).1 default).«at» = e.agentStart.place := by
    simp only [Bool.or_eq_true, bne_iff_ne, ne_eq, Bool.not_eq_true', not_or, Decidable.not_not] at hc
    exact hc.1.1.1.1.2
  split
  · rename_i r heq
    have := ret_inv _ _ _ (fun r : State × List Effect => r = (s, [])) (fun r h => by cases h)
      (fun x b r hr => by
        revert hr
        repeat' split
        all_goals
          intro hr
          simp only [val_yield, val_done, Option.some.injEq, reduceCtorEq] at hr
        all_goals exact hr.symm) r heq
    rw [this]
    exact okOut_same s e
  · exact awaitAgent_tail_ok hk at_ hf hat _ _ _

theorem pullRequestEvent_ok {s : State} {e : Event} (hk : e.kind = EventPullRequest)
    (hN : (s.tasks.map (·.id)).Nodup) (at_ : Core.Time) : OkOut s e (pullRequestEvent s at_ e.pullRequest) := by
  unfold pullRequestEvent
  keeps_unfold
  split
  · exact okOut_same s e
  split
  · exact okOut_mk s e _ rfl rfl
  rename_i hf0
  have hf : (taskIndex s.tasks e.pullRequest.task).2 = true := by
    simp only [Bool.or_eq_true, Bool.not_eq_true', not_or, Bool.not_eq_false] at hf0
    exact hf0.1
  obtain ⟨hti, hid⟩ := found_get hf
  have hL : LeavesBy s e (s.tasks.getD (taskIndex s.tasks e.pullRequest.task).1 default) :=
    Or.inr (Or.inr (Or.inr ⟨hk, hid⟩))
  split
  · exact okOut_mk s e _ rfl rfl
  refine Ok.out ?_
  have h0 : Ok s e { s := { s with pullRequest := e.pullRequest.pullRequest }, effects := [], «at» := at_ } :=
    (okInit s e at_).write _ rfl rfl
  repeat' split
  all_goals first
    | exact h0
    | (refine (moveOn_ok ?_ hN hti hL).1; exact h0.write _ rfl rfl)
    | ok_from h0

/-! ## `agent_available` -/

/-- A start an `agent_available` may add: an `owe_task`, or one that begins no new session. -/
def AvailStart (x : Effect) : Prop := x.kind = EffectOweTask ∨ x.owe.fresh = false

theorem taskIndex_lt_or_nil (l : List Task) (id : String) : (taskIndex l id).1 < l.length ∨ l = [] := by
  cases hf : (taskIndex l id).2
  · have h0 : (taskIndex l id).1 = 0 := by
      have := Workflow.Rows.Rerun.taskIndex_found' (l := l) (id := id)
      rw [taskIndex_eq] at hf ⊢
      cases hi : firstIndex id (l.map (·.id)) with
      | none => rfl
      | some k => rw [hi] at hf; cases hf
    cases l with
    | nil => exact Or.inr rfl
    | cons x xs => exact Or.inl (by rw [h0]; simp)
  · exact Or.inl (found_get hf).1

/-- In a list of distinct ids, the task at `k` (an index of the list, or the list is empty) is the one its id
finds. -/
theorem self_index {l : List Task} (hN : (l.map (·.id)).Nodup) {k : Nat} (hk : k < l.length ∨ l = []) :
    l.getD (taskIndex l (l.getD k default).id).1 default = l.getD k default := by
  rcases hk with hk | rfl
  · rw [taskIndex_nodup hN hk]
  · rfl

theorem Keeps.markAvail {a Y Z : Stepping} (ha : a.effects = []) (hY : Keeps AvailStart a Y) {u : Task}
    (hZ : Keeps (OweOf u) Y Z) (id : String) :
    Keeps AvailStart a { Z with effects := (oweFreshFrom Z.effects Y.effects.length id).1 } := by
  obtain ⟨l1, v1, r1, m1, e1, p1⟩ := hY
  obtain ⟨l2, v2, r2, m2, e2, p2⟩ := hZ
  refine ⟨l2.trans l1, fun j => (v2 j).trans (v1 j), r2.trans r1,
    (oweFreshFrom Z.effects Y.effects.length id).1, by rw [ha]; rfl, fun x hx hs => ?_⟩
  cases hf : x.owe.fresh
  · exact Or.inr hf
  rw [e2] at hx
  rcases fresh_mark _ m2 id x hx hs hf with hx | hx | ⟨y, hy, hys, -, rfl⟩
  · rw [e1, ha] at hx
    exact p1 x hx hs
  · exact Or.inl (p2 x hx hs).1
  · exact Or.inl (p2 y hy hys).1

/-- A pass of `agentAvailable`'s loop that starts a wait: from `st2`, which holds `T` at `ti`, it holds the start
(`holdsStart`), or enters the task with the wait's start (`enterReady`), marked fresh where the wait's start is. -/
theorem avail_pass {a B st2 : Stepping} {T : Task} {ti : Nat} (ha : a.effects = []) (hB : Keeps AvailStart a B)
    (h2 : Keeps AvailStart B st2) (hNB : (B.s.tasks.map (·.id)).Nodup) (hti2 : (taskIndex st2.s.tasks T.id).1 = ti)
    (hget : st2.s.tasks.getD ti default = T) (hltB : ti < B.s.tasks.length) (mb : Bool) (rep : Handoff)
    (step : LineStep) (claim reason : String) (failed : FailedInput) :
    Keeps AvailStart a (rememberHeldRetroAgent (holdsStart st2 T mb rep default).2 T.id) ∧
    Keeps AvailStart a (enterReady (holdsStart st2 T mb rep default).2
      ((holdsStart st2 T mb rep default).2.s.tasks.getD ti default) step claim mb rep reason default true failed) ∧
    Keeps AvailStart a
      { enterReady (holdsStart st2 T mb rep default).2
          ((holdsStart st2 T mb rep default).2.s.tasks.getD ti default) step claim mb rep reason default true failed with
        effects := (oweFreshFrom
          (enterReady (holdsStart st2 T mb rep default).2
            ((holdsStart st2 T mb rep default).2.s.tasks.getD ti default) step claim mb rep reason default true
            failed).effects
          (holdsStart st2 T mb rep default).2.effects.length
          ((holdsStart st2 T mb rep default).2.s.tasks.getD ti default).id).1 } := by
  have hN2 : (st2.s.tasks.map (·.id)).Nodup := by rw [h2.ids]; exact hNB
  have hlt : ti < st2.s.tasks.length := by rw [h2.1]; exact hltB
  have hH := holdsStart_keeps st2 T mb rep default (by rw [hti2, hget])
  generalize holdsStart st2 T mb rep default = H at hH ⊢
  have hA : Keeps AvailStart a H.2 := hB.trans (h2.trans (hH.mono fun _ h => Or.inr h.1))
  have hNH : (H.2.s.tasks.map (·.id)).Nodup := by rw [hH.ids]; exact hN2
  have hltH : ti < H.2.s.tasks.length := by rw [hH.1]; exact hlt
  have hvu : view (H.2.s.tasks.getD ti default) =
      view (H.2.s.tasks.getD (taskIndex H.2.s.tasks (H.2.s.tasks.getD ti default).id).1 default) := by
    rw [taskIndex_nodup hNH hltH]
  have hE := enterReady_keeps H.2 (H.2.s.tasks.getD ti default) step claim mb rep reason default true failed hvu
  exact ⟨hA.rememberHeld T.id, hA.trans (hE.mono fun _ h => Or.inl h.1), Keeps.markAvail ha hA hE _⟩

set_option hygiene false in
/-- A pass of `agentAvailable`'s starting loop, from `hb : Keeps AvailStart init b.1`. -/
macro "avail_step" : tactic => `(tactic| (
  split
  · exact hb
  · rename_i hc
    have hinv := (hpass b hc)
    obtain ⟨hlt, hid⟩ := Workflow.Rows.Rerun.taskIndex_found' (Workflow.Rows.Rerun.waitTask_found hinv)
    have hbN : (b.1.s.tasks.map (·.id)).Nodup := by rw [hb.ids]; exact hN
    split
    · dsimp only [ForInStep.val]
      refine (avail_pass rfl hb ?_ hbN ?_ ?_ hlt _ _ default "" "" default).1
      · keeps_peel
      · exact Workflow.Rows.Rerun.pass_index _ _ _ _ _ rfl (congrArg (fun x => (taskIndex _ x).1) hid)
      · exact Workflow.Rows.Rerun.pass_get _ _ _ _ _ hlt
    · dsimp only [ForInStep.val]
      split
      all_goals rename_i b' heq
      all_goals split at heq
      all_goals cases heq
      · refine (avail_pass rfl hb ?_ hbN ?_ ?_ hlt _ _ _ _ _ _).2.2
        · keeps_peel
        · exact Workflow.Rows.Rerun.pass_index _ _ _ _ _ rfl (congrArg (fun x => (taskIndex _ x).1) hid)
        · exact Workflow.Rows.Rerun.pass_get _ _ _ _ _ hlt
      · refine (avail_pass rfl hb ?_ hbN ?_ ?_ hlt _ _ _ _ _ _).2.1
        · keeps_peel
        · exact Workflow.Rows.Rerun.pass_index _ _ _ _ _ rfl (congrArg (fun x => (taskIndex _ x).1) hid)
        · exact Workflow.Rows.Rerun.pass_get _ _ _ _ _ hlt))

set_option maxHeartbeats 1000000 in
theorem agentAvailable_keeps (s : State) (at_ : Core.Time) (g : Int64) (point : Option WorkPoint)
    (hN : (s.tasks.map (·.id)).Nodup) :
    Keeps AvailStart { s, effects := [], «at» := at_ }
      ⟨(agentAvailable s at_ g point).1, (agentAvailable s at_ g point).2, at_⟩ := by
  have hpass : ∀ (b : Stepping × Nat),
      ¬((b.1.s.agentWaiters.getD b.2 default).episode == 0 ||
          (b.1.s.agentWaiters.getD b.2 default).generation != g ||
          invalidAgentWait b.1.s (b.1.s.agentWaiters.getD b.2 default) != "" ||
          Option.any (fun p => p.episode != (b.1.s.agentWaiters.getD b.2 default).episode ||
            p.subject != agentWaitSubject b.1.s.issue (b.1.s.agentWaiters.getD b.2 default)) point ||
          !agentWaitReady b.1.s b.2) = true →
        invalidAgentWait b.1.s (b.1.s.agentWaiters.getD b.2 default) = "" := by
    intro b hc
    simp only [Bool.or_eq_true, beq_iff_eq, bne_iff_ne, ne_eq, Bool.not_eq_true', not_or] at hc
    simpa using hc.1.1.2
  have hinit : Keeps AvailStart { s, effects := [], «at» := at_ } { s, effects := [], «at» := at_ } :=
    Keeps.refl _ _
  have hmoot : ∀ (b : Stepping × Nat) (x : AgentWaiter),
      Keeps AvailStart { s, effects := [], «at» := at_ } b.1 →
      Keeps AvailStart { s, effects := [], «at» := at_ }
        (ForInStep.val (if ((b.1.s.agentWaiters.getD b.2 default).episode != 0) = true then
          if (invalidAgentWait b.1.s (b.1.s.agentWaiters.getD b.2 default) != "") = true then
            ForInStep.yield (mootAgentWait b.1 b.2 (invalidAgentWait b.1.s (b.1.s.agentWaiters.getD b.2 default)), b.2)
          else ForInStep.yield (b.1, b.2 + 1)
        else ForInStep.yield (b.1, b.2 + 1))).1 := by
    intro b _ hb
    split
    · split
      · exact hb.mootAgentWait _ _
      · exact hb
    · exact hb
  unfold agentAvailable
  split
  · exact Keeps.refl _ _
  · simp only [Id.run_bind, id_bind, id_pure, id_run]
    split
    · split
      · exact (forIn_inv _ _ _ (fun b : Stepping × Nat => Keeps AvailStart _ b.1) hinit
          (fun x b hb => hmoot b x hb)).mk _ rfl rfl
      · refine Keeps.same (forIn_inv _ _ _ (fun b : Stepping × Nat => Keeps AvailStart _ b.1) ?_ ?_) rfl rfl rfl
        · exact forIn_inv _ _ _ (fun b : Stepping × Nat => Keeps AvailStart _ b.1) hinit
            (fun x b hb => hmoot b x hb)
        · intro _ b hb
          avail_step
    · split
      · exact hinit
      · refine Keeps.same (forIn_inv _ _ _ (fun b : Stepping × Nat => Keeps AvailStart _ b.1) hinit ?_) rfl rfl rfl
        intro _ b hb
        avail_step
theorem agentAvailable_ok {s : State} {e : Event} (hA : AgentAvailable e) (hN : (s.tasks.map (·.id)).Nodup)
    (at_ : Core.Time) (g : Int64) (point : Option WorkPoint) : OkOut s e (agentAvailable s at_ g point) := by
  have hf := Workflow.Rows.Rerun.agentAvailable_keeps_fresh s at_ g point
  obtain ⟨l, v, r, m, he, p⟩ := agentAvailable_keeps s at_ g point hN
  refine ⟨l, fun j => ((okInit s e at_).task j).view (v j), r, fun x hx hs hfr => ?_⟩
  have hx' : x ∈ m := by
    have : x ∈ ([] : List Effect) ++ m := by rw [← he]; exact hx
    simpa using this
  rcases p x hx' hs with hko | hst
  · obtain ⟨w, hw, ht, hfw⟩ := hf x hx hko
    exact Or.inr (Or.inl ⟨hA, hko, w, hw, ht, hfw.symm.trans hfr⟩)
  · exact absurd (hfr.symm.trans hst) (by decide)

/-! ## `head_failed` -/

theorem repeatHeadFailed_ok (s : State) (e : Event) (at_ : Core.Time) (ti : Nat) (hf : HeadFailed) :
    OkOut s e (repeatHeadFailed s at_ ti (s.tasks.getD ti default) hf) := by
  unfold repeatHeadFailed
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run, id_bind]
  split
  · exact okOut_same s e
  · refine Ok.out ?_
    refine forIn_inv _ _ _ (Ok s e) ((okInit s e at_).put _ ti _ rfl rfl fun _ => ((okInit s e at_).task ti).view rfl)
      (fun _ x hx => ?_)
    split
    · exact Ok.keeps (S := Stale) hx ((Keeps.refl _ _).emit _ (by quiet_kind)) (fun _ h => h)
    · exact hx

/-- The inputs `implementationInputs` names are tasks of the list. -/
theorem implementationInputs_mem {tasks : List Task} {t : Task} {id : String}
    (h : id ∈ implementationInputs tasks t) : id ∈ tasks.map (·.id) := by
  unfold implementationInputs at h
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run, id_bind] at h
  refine forIn_inv_mem tasks [] _ (fun l : List String => ∀ x ∈ l, x ∈ tasks.map (·.id))
    (fun _ h => by cases h) (fun u hu l hl => ?_) id h
  split
  · intro x hm
    simp only [val_yield, List.mem_append, List.mem_singleton] at hm
    rcases hm with hm | rfl
    · exact hl x hm
    · exact List.mem_map_of_mem hu
  · exact hl

/-- The tail of a return that reruns: the entry of `u` written at `ti`, the start marked fresh where `rerunTells`
says (`markFresh`), and the round's quiet tells and the run again's notices (`tellsLoop`). -/
theorem rerunTail_ok {s : State} {e : Event} {P : Stepping} (hP : Ok s e P) (hN : (s.tasks.map (·.id)).Nodup)
    {ti : Nat} (hti : ti < s.tasks.length) (u : Task) (hid : u.id = (P.s.tasks.getD ti default).id)
    (hc : Count s e (s.tasks.getD ti default) u) (id : String) (again : Bool)
    (tells : List Effect) (hq : Quiet tells) (c : Handoff) (why : String) (n : Notice)
    (hC : again = true → 0 < s.rerunFreshAfter → u.reruns = s.rerunFreshAfter →
      ∀ x : Effect, x.owe.task = u.id → x.owe.place = u.«at» → FreshCause s e x) :
    Ok s e (rerunTail (enter ⟨{ P.s with tasks := putTask P.s.tasks ti u }, P.effects, P.«at»⟩ u true c why n)
      P.effects.length id u again tells) := by
  obtain ⟨hPok, hk⟩ := enter_put hP hN hti u hid hc { P.s with tasks := putTask P.s.tasks ti u } rfl rfl true c why n
  have hE := hPok.keeps hk fun _ h => h.1
  generalize enter _ u true c why n = E at hk hE ⊢
  have hnq : NoStart (tells ++ (rerunTells E.s u again).2) := by
    refine fun x hx => ?_
    rcases List.mem_append.mp hx with hx | hx
    · rcases hq x hx with h | h | h <;> simp [isAnyStart, h, EffectPost, EffectNotice, EffectTell, EffectOweTask,
        EffectAwaitAgent, EffectAwaitChildren]
    · exact rerunTells_quiet _ _ _ x hx
  have hloop : ∀ X : Stepping, Ok s e X → Ok s e (tellsLoop (tells ++ (rerunTells E.s u again).2) X) := by
    intro X hX
    unfold tellsLoop
    simp only [Id.run]
    refine Ok.keeps (S := Stale) hX (Keeps.loopMem _ _ (Keeps.refl _ _) fun x hx b hb => ?_) (fun _ h => h)
    exact hb.emit _ fun hs => absurd ((hnq x hx).symm.trans hs) (by decide)
  unfold rerunTail
  apply hloop
  split
  · rename_i hfr
    obtain ⟨hH, hag, hur⟩ := rerunTells_fresh _ _ _ hfr
    have hM := mark_ok hPok hE hk id fun x hx hp => hC hag (hE.limit ▸ hH) (hE.limit ▸ hur) x hx hp
    unfold markFresh
    dsimp only
    refine Ok.keeps (S := Stale) hM ?_ (fun _ h => h)
    refine Keeps.ite ?_ ?_
    · keeps_more
      split
      · keeps_more
        exact Keeps.refl _ _
      · exact Keeps.refl _ _
    · split
      · keeps_more
        exact Keeps.refl _ _
      · exact Keeps.refl _ _
  · exact hE

theorem headFailed_not (s : State) (at_ : Core.Time) (hf : HeadFailed) (h : ¬ HeadFailed.CurrentHead s hf) :
    headFailed s at_ hf = (s, []) := by
  unfold headFailed
  simp only [Id.run_bind, id_pure, id_run, id_bind]
  split
  · rfl
  · rename_i hg
    exfalso
    apply h
    simp only [Bool.or_eq_true, Bool.not_eq_true', beq_iff_eq, bne_iff_ne, ne_eq, not_or, Bool.not_eq_false,
      Decidable.not_not] at hg
    exact ⟨(HeadFailed.taskIndex_found_iff _ _).mp hg.1.1.1.1.1, by simpa using hg.1.1.1.1.2, hg.1.1.1.2, hg.1.1.2,
      hg.1.2, hg.2⟩

set_option maxHeartbeats 2000000 in
/-- A `head_failed`: no change where the head is not current; the repeat; and for a first return, the task's
return (`implCode`, which counts the run again where its place is its own), its cancellation, or its wait while
its inputs return. -/
theorem headFailed_ok {s : State} {e : Event} (hk : e.kind = EventHeadFailed) (hN : (s.tasks.map (·.id)).Nodup)
    (at_ : Core.Time) : OkOut s e (headFailed s at_ e.headFailed) := by
  by_cases h : HeadFailed.CurrentHead s e.headFailed
  · by_cases hr : (HeadFailed.named s e.headFailed).lastReturn.head = e.headFailed.head
    · rw [RerunHeadFailed.headFailed_repeat s at_ _ h hr]
      exact repeatHeadFailed_ok s e at_ _ _
    · rw [HeadFailed.headFailed_current s at_ _ h hr]
      have hfd := (HeadFailed.taskIndex_found_iff _ _).mpr h.1
      obtain ⟨hti, hid⟩ := found_get hfd
      have hL : LeavesBy s e (s.tasks.getD (taskIndex s.tasks e.headFailed.task).1 default) :=
        Or.inr (Or.inr (Or.inl ⟨hk, Or.inl hid⟩))
      have hFs : FailsStep s e (s.tasks.getD (taskIndex s.tasks e.headFailed.task).1 default) := Or.inr ⟨hk, hid⟩
      have hG : ∀ id ∈ implementationInputs s.tasks (s.tasks.getD (taskIndex s.tasks e.headFailed.task).1 default),
          GoesBack (s.tasks.getD (taskIndex s.tasks id).1 default) →
          LeavesBy s e (s.tasks.getD (taskIndex s.tasks id).1 default) := fun id hid' hg => by
        have hm := implementationInputs_mem hid'
        obtain ⟨-, hid2⟩ := found_get ((HeadFailed.taskIndex_found_iff _ _).mpr hm)
        exact Or.inr (Or.inr (Or.inl ⟨hk, Or.inr ⟨by rw [hid2]; exact hid', hg⟩⟩))
      unfold HeadFailed.branches
      dsimp only
      generalize hti' : (taskIndex s.tasks e.headFailed.task).1 = ti at hti hid hL hFs hG ⊢
      generalize hT : s.tasks.getD ti default = T at hid hL hFs hG ⊢
      have hP : Ok s e (HeadFailed.prefixOf s at_ T) := by ok_from (okInit s e at_)
      have hPt : (HeadFailed.prefixOf s at_ T).s.tasks = s.tasks := (HeadFailed.prefixOf_spec s at_ T).1
      have hTm : T ∈ s.tasks := hT ▸ getD_mem hti
      have hbase : ∀ u : Task, view u = view T → Count s e (s.tasks.getD ti default) u := fun u hu =>
        ((okInit s e at_).task ti).view (by rw [hu, hT])
      split
      · rw [HeadFailed.implCode_eq]
        dsimp only
        refine Ok.out (Ok.keeps (S := Stale) ?_ (endOpenRuns_keeps Stale _ _ _ _) (fun _ h => h))
        refine rerunTail_ok hP hN hti _ ?_ ?_ _ _ _ ?_ _ _ _ ?_
        · simp only [hPt, hT, countRound_id]
        · rw [hT]
          refine ⟨countRound_id _ _ _ _, ?_⟩
          rw [countRound_reruns, countRound_at]
          dsimp only
          split
          · rename_i hag
            exact Or.inr (Or.inl ⟨rfl, by simpa using hag, hFs⟩)
          · exact Or.inr (Or.inr ⟨rfl, hL⟩)
        · exact countRound_tells _ _ _ _
        · intro hag hH hur x hx hp
          refine Or.inl ⟨T, hTm, by rw [hx, countRound_id], ?_, hFs, hH, ?_⟩
          · rw [hp, countRound_at]
            simpa using hag
          · rw [← hur, countRound_reruns]
            simp [hag]
      · split
        · refine Ok.out (Ok.keeps (S := Stale) ?_ (endOpenRuns_keeps Stale _ _ _ _) (fun _ h => h))
          refine Ok.keeps (S := Stale) ?_ ((Keeps.refl _ _).emit _ (by quiet_kind)) (fun _ h => h)
          refine Ok.put ?_ _ ti _ rfl rfl fun _ => hbase _ rfl
          exact hP.keeps (recordDefect_keeps Stale _ _) (fun _ h => h)
        · refine Ok.out (Ok.keeps (S := Stale) ?_ (endOpenRuns_keeps Stale _ _ _ _) (fun _ h => h))
          refine (returnInputs_ok ?_ ?_ hN _ _ true default _ fun id hid' hg => hG id hid' hg).1
          · exact hP.put _ ti _ rfl rfl fun _ => hbase _ rfl
          · exact ((trackE_init s e at_).same hPt).othersE (F := (· = ti)) ((OthersE.refl _ _).mkPut _ ti _ rfl rfl)
              fun j hj => by subst hj; rw [hT]; exact hL
  · rw [headFailed_not s at_ _ h]
    exact okOut_same s e

/-! ## A report -/

theorem refuse_ok {s : State} {e : Event} {X : Stepping} (h : Ok s e X) (status : Int64) (code words : String) :
    OkOut s e (refuse X status code words) := by
  unfold refuse
  exact (h.keeps ((Keeps.refl _ _).emit _ (by quiet_kind)) (fun _ h => h)).out

theorem refuseSpent_ok {s : State} {e : Event} {X : Stepping} (h : Ok s e X) (r : Report) (code words : String) :
    OkOut s e (refuseSpent X r code words) :=
  refuse_ok (h.keeps (spend_keeps Stale X r) (fun _ h => h)) _ _ _

theorem okOut_noEffects {s : State} {e : Event} {X : Stepping} (h : Ok s e X) : OkOut s e (X.s, []) :=
  ⟨h.len, h.task, h.limit, fun _ h => by cases h⟩

theorem servesNoRun_ok {s : State} {e : Event} {X : Stepping} (h : Ok s e X) (t : Task) (r : Report) :
    OkOut s e (servesNoRun X t r) := by
  unfold servesNoRun
  simp only [Id.run_pure, Id.run_bind, id_pure, id_run]
  split
  · exact okOut_noEffects h
  · split
    · exact refuse_ok h _ _ _
    · exact refuse_ok h _ _ _

theorem okOut_dite {s : State} {e : Event} {p : Prop} {inst : Decidable p} {a b : State × List Effect}
    (ha : p → OkOut s e a) (hb : ¬ p → OkOut s e b) : OkOut s e (@ite _ p inst a b) := by
  cases inst with
  | isTrue h => exact ha h
  | isFalse h => exact hb h

theorem okOut_pair {s : State} {e : Event} {p : Prop} {inst : Decidable p} {a1 b1 : State} {a2 b2 : List Effect}
    (ha : p → OkOut s e (a1, a2)) (hb : ¬ p → OkOut s e (b1, b2)) :
    OkOut s e (@ite _ p inst a1 b1, @ite _ p inst a2 b2) := by
  cases inst with
  | isTrue h => exact ha h
  | isFalse h => exact hb h

/-- What the step keeps of the input before it moves a task, and every task as the input's or one the event may
take off its place. -/
def PreE (s : State) (e : Event) (X : Stepping) : Prop := Pre s X ∧ TrackE s e X

/-- What the step keeps once it may have moved a task. -/
def Good (s : State) (e : Event) (X : Stepping) : Prop := Ok s e X ∧ TrackS s e X

theorem PreE.keeps {s : State} {e : Event} {X Y : Stepping} (h : PreE s e X) (hk : Keeps Stale X Y)
    (ht : Y.s.tasks = X.s.tasks) : PreE s e Y :=
  ⟨h.1.keeps hk (fun _ h => h), h.2.same ht⟩

theorem PreE.good {s : State} {e : Event} {X : Stepping} (h : PreE s e X) : Good s e X :=
  ⟨h.1.ok e, h.2.trackS⟩

theorem Good.keeps {s : State} {e : Event} {X Y : Stepping} (h : Good s e X) (hk : Keeps Stale X Y)
    (ho : Others (fun _ => False) X Y) : Good s e Y :=
  okq h.1 h.2 hk ho

theorem good_dite {s : State} {e : Event} {p : Prop} {inst : Decidable p} {a b : Stepping}
    (ha : p → Good s e a) (hb : ¬ p → Good s e b) : Good s e (@ite _ p inst a b) := by
  cases inst with
  | isTrue h => exact ha h
  | isFalse h => exact hb h

theorem preE_dite {s : State} {e : Event} {p : Prop} {inst : Decidable p} {a b : Stepping}
    (ha : p → PreE s e a) (hb : ¬ p → PreE s e b) : PreE s e (@ite _ p inst a b) := by
  cases inst with
  | isTrue h => exact ha h
  | isFalse h => exact hb h

theorem preE_keepAttestations {s : State} {e : Event} {X : Stepping} (h : PreE s e X) (ti : Nat) (r : Report)
    (kept : List Attestation) (hL : LeavesBy s e (s.tasks.getD ti default)) :
    PreE s e (keepAttestations X ti r kept) :=
  ⟨h.1.keeps (keepAttestations_keeps Stale X ti r kept) (fun _ h => h),
    h.2.othersE (keepAttestations_othersE (· = ti) X ti r kept rfl) fun _ hj => hj ▸ hL⟩

theorem settleStep_ok {s : State} {e : Event} {X : Stepping} (h : Good s e X) (hN : (s.tasks.map (·.id)).Nodup)
    (hS : ∀ t, SettleTakes t → LeavesBy s e t) : OkOut s e (report.settleStep X) := by
  unfold report.settleStep
  exact (settleAttestations_ok h.1 h.2 hN hS).out

theorem standing_reviewing {t : Task} (h : (standing t == Reviewing) = true) : (stepAt t t.«at»).1.phase = Reviewing := by
  have h' : standing t = Reviewing := by simpa using h
  unfold standing at h'
  cases hs : stepAt t t.«at» with
  | mk step ok =>
    rw [hs] at h'
    dsimp only at h'
    split at h'
    · cases ok
      · simp [Admitted, Reviewing] at h'
      · simpa using h'
    · repeat' split at h'
      all_goals simp [Held, AwaitingChildren, Verifying, Done, Reviewing] at h'

theorem good_moveOn {s : State} {e : Event} {X : Stepping} (hN : (s.tasks.map (·.id)).Nodup) {ti : Nat}
    (hti : ti < s.tasks.length) (hL : LeavesBy s e (s.tasks.getD ti default)) (h : Good s e X) (c : Handoff)
    (n : Notice) (w : StepRecord) : Good s e (moveOn X ti c n w) :=
  ⟨(moveOn_ok h.1 hN hti hL).1, h.2.others (moveOn_ok h.1 hN hti hL).2 fun _ hj => hj ▸ hL⟩

theorem good_returnWork {s : State} {e : Event} {X : Stepping} (hk : e.kind = EventReport)
    (hN : (s.tasks.map (·.id)).Nodup) {ti : Nat} (hti : ti < s.tasks.length)
    (hid : (s.tasks.getD ti default).id = scopeTask s e.report) (h : PreE s e X) (rt : Int64) (c : Handoff)
    (reason : String) (round : Bool) (n : Notice) (w : StepRecord) (hv : (e.report.verdict == VerdictFail) = true) :
    Good s e (returnWork X ti rt c reason round n w) :=
  returnWork_ok h.1 h.2 hN hti (Or.inl ⟨hk, Or.inl hid⟩) (fun _ hg => Or.inl ⟨hk, Or.inr (Or.inl hg)⟩)
    (Or.inl ⟨hk, hid, Or.inl (by simpa using hv)⟩) rt c reason round n w

theorem good_settleRound {s : State} {e : Event} {X : Stepping} (hk : e.kind = EventReport)
    (hN : (s.tasks.map (·.id)).Nodup) {ti : Nat} (hti : ti < s.tasks.length)
    (hid : (s.tasks.getD ti default).id = scopeTask s e.report) (h : PreE s e X) (row : Row) (before : Round)
    (at' : Core.Time) (c : Handoff) (n : Notice) (w : StepRecord)
    (hst : (standing (s.tasks.getD ti default) == Reviewing) = true) :
    Good s e (settleRound X ti row before at' c n w) :=
  settleRound_ok h.1 h.2 hN hti (Or.inl ⟨hk, Or.inl hid⟩) (fun _ hg => Or.inl ⟨hk, Or.inr (Or.inl hg)⟩)
    (Or.inl ⟨hk, hid, Or.inr (standing_reviewing hst)⟩) row before at' c n w

theorem good_tellPR {s : State} {e : Event} {X : Stepping} (h : Good s e X) (t : Task) (commit : String)
    (pr : PullRequest) : Good s e (tellPullRequestAtAnotherHead X t commit pr) :=
  h.keeps (tellPullRequestAtAnotherHead_keeps Stale _ _ _ _) (tellPullRequestAtAnotherHead_others _ _ _ _ _)

theorem good_lateReview {s : State} {e : Event} {X : Stepping} (h : Good s e X) (ti : Nat) (entry : Int64)
    (c : Handoff) (row : Row) : Good s e (tellLateReview X ti entry c row) :=
  h.keeps (tellLateReview_keeps Stale _ _ _ _ _) (tellLateReview_others _ _ _ _ _ _)

theorem good_mergerCompleted {s : State} {e : Event} {X : Stepping} (h : Good s e X) (r : Report) (entry : Run) :
    Good s e (mergerCompleted X r entry) :=
  h.keeps (mergerCompleted_keeps Stale _ _ _) (mergerCompleted_others _ _ _ _)

theorem spend_tasks (X : Stepping) (r : Report) : (spend X r).s.tasks = X.s.tasks := rfl

/-- Whether an effect kind is a start's. -/
def startKind (k : EffectKind) : Bool := k == EffectOweTask || k == EffectAwaitAgent || k == EffectAwaitChildren

/-- An effect whose kind is no start's is no start: read off its kind alone, which a large effect literal gives
by a projection. -/
theorem quietK {e : Effect} {P : Prop} (hk : startKind e.kind = false) : isAnyStart e = true → P :=
  fun h => absurd (h.symm.trans hk) (by decide)

theorem preE_emit {s : State} {e : Event} {X : Stepping} (h : PreE s e X) (f : Effect)
    (hk : startKind f.kind = false) : PreE s e (emit X f).2 :=
  h.keeps ((Keeps.refl _ _).emit _ (quietK hk)) (emit_tasks _ _)

theorem good_emit {s : State} {e : Event} {X : Stepping} (h : Good s e X) (f : Effect)
    (hk : startKind f.kind = false) : Good s e (emit X f).2 :=
  h.keeps ((Keeps.refl _ _).emit _ (quietK hk)) ((Others.refl _ _).emit _)

open Lean Elab Tactic Meta in
/-- Fails unless the goal's last argument, read through `Prod.fst` and `Prod.snd`, is an application of `c`: each
alternative below tries its lemma only on the write it is about, since unifying a lemma's write with another one
unfolds the large terms a report's steppings hold. -/
elab "guard_head " c:ident : tactic => do
  let n ← realizeGlobalConstNoOverloadWithInfo c
  let tgt := (← instantiateMVars (← getMainTarget)).consumeMData.headBeta
  unless tgt.getAppNumArgs > 0 do throwError "guard_head: no argument"
  let x := tgt.appArg!.consumeMData.headBeta
  let inner := if x.isAppOfArity ``Prod.snd 3 || x.isAppOfArity ``Prod.fst 3 then x.appArg!.consumeMData.headBeta
    else x
  unless inner.getAppFn.isConstOf n do throwError "guard_head: not {n}"

open Lean Elab Tactic Meta in
/-- Fails unless the goal's last argument is the stepping the report starts from, `{ s, effects := [], «at» }`. -/
elab "guard_init" : tactic => do
  let tgt := (← instantiateMVars (← getMainTarget)).consumeMData.headBeta
  unless tgt.getAppNumArgs > 0 do throwError "guard_init: no argument"
  let x := tgt.appArg!.consumeMData.headBeta
  unless x.isAppOfArity ``Workflow.Stepping.mk 3 && (x.getArg! 0).isFVar do throwError "guard_init: not the start"

open Lean Elab Tactic Meta in
/-- Fails unless the goal's last argument is a stepping literal whose state is an `if`: the form `ite_app3` folds
`if p then ⟨a1, a2, a3⟩ else ⟨b1, b2, b3⟩` into. -/
elab "guard_mkite" : tactic => do
  let tgt := (← instantiateMVars (← getMainTarget)).consumeMData.headBeta
  unless tgt.getAppNumArgs > 0 do throwError "guard_mkite: no argument"
  let x := tgt.appArg!.consumeMData.headBeta
  unless x.isAppOfArity ``Workflow.Stepping.mk 3 && (x.getArg! 0).consumeMData.isAppOf ``ite do
    throwError "guard_mkite: not a folded stepping"

/-- A stepping literal `ite_app3` folded from `if p then A' else B'`, where `A'` and `B'` write the states of `A` and
`B`: its state, its effects and its time read the one `if`. -/
theorem preE_mkite {s : State} {e : Event} {p : Prop} {inst : Decidable p} {a b : State} {A B : Stepping}
    (ha : p → PreE s e ⟨a, A.effects, A.«at»⟩) (hb : ¬ p → PreE s e ⟨b, B.effects, B.«at»⟩) :
    PreE s e ⟨@ite _ p inst a b, (@ite _ p inst A B).effects, (@ite _ p inst A B).«at»⟩ := by
  cases inst with
  | isTrue h => exact ha h
  | isFalse h => exact hb h

theorem good_mkite {s : State} {e : Event} {p : Prop} {inst : Decidable p} {a b : State} {A B : Stepping}
    (ha : p → Good s e ⟨a, A.effects, A.«at»⟩) (hb : ¬ p → Good s e ⟨b, B.effects, B.«at»⟩) :
    Good s e ⟨@ite _ p inst a b, (@ite _ p inst A B).effects, (@ite _ p inst A B).«at»⟩ := by
  cases inst with
  | isTrue h => exact ha h
  | isFalse h => exact hb h

theorem preE_mk {s : State} {e : Event} {X : Stepping} (h : PreE s e X) (s' : State) (ht : s'.tasks = X.s.tasks)
    (hr : s'.rerunFreshAfter = X.s.rerunFreshAfter) : PreE s e ⟨s', X.effects, X.«at»⟩ :=
  h.keeps ((Keeps.refl _ _).mk s' ht hr) ht

theorem good_mk {s : State} {e : Event} {X : Stepping} (h : Good s e X) (s' : State) (ht : s'.tasks = X.s.tasks)
    (hr : s'.rerunFreshAfter = X.s.rerunFreshAfter) : Good s e ⟨s', X.effects, X.«at»⟩ :=
  h.keeps ((Keeps.refl _ _).mk s' ht hr) ((Others.refl _ _).mk s' ht)

set_option hygiene false in
/-- Closes `PreE s e X` for a write the report makes before it moves a task. -/
macro "pre_tac" : tactic => `(tactic| repeat' (first
  | (guard_init; with_reducible exact hP0)
  | (guard_head ite; with_reducible refine preE_dite (fun hc => ?_) (fun hc => ?_))
  | (guard_mkite; with_reducible refine preE_mkite (fun hc => ?_) (fun hc => ?_))
  | (guard_head Workflow.keepAttestations; with_reducible refine preE_keepAttestations ?_ _ _ _ hown)
  | (guard_head Workflow.emit; with_reducible refine preE_emit ?_ _ (by with_unfolding_all rfl))
  | (guard_head Workflow.spend; with_reducible refine PreE.keeps ?_ (spend_keeps Stale _ _) (spend_tasks _ _))
  | (guard_head Workflow.closeOwed;
      with_reducible refine PreE.keeps ?_ ((Keeps.refl _ _).closeOwed _ _) (closeOwed_tasks _ _ _))
  | (guard_mk; with_reducible refine preE_mk ?_ _ rfl rfl)))

set_option hygiene false in
/-- Closes `Good s e X` for a stepping the report reaches. -/
macro "good_tac" : tactic => `(tactic| repeat' (first
  | (guard_head ite; with_reducible refine good_dite (fun hc => ?_) (fun hc => ?_))
  | (guard_mkite; with_reducible refine good_mkite (fun hc => ?_) (fun hc => ?_))
  | (guard_head Workflow.emit; with_reducible refine good_emit ?_ _ (by with_unfolding_all rfl))
  | (guard_head Workflow.moveOn; with_reducible refine good_moveOn hN hti hown ?_ _ _ _)
  | (guard_head Workflow.returnWork;
      with_reducible refine good_returnWork hk hN hti hid ?_ _ _ _ _ _ _ hc; pre_tac; done)
  | (guard_head Workflow.settleRound;
      with_reducible refine good_settleRound hk hN hti hid ?_ _ _ _ _ _ _ hc; pre_tac; done)
  | (guard_head Workflow.tellPullRequestAtAnotherHead; with_reducible refine good_tellPR ?_ _ _ _)
  | (guard_head Workflow.tellLateReview; with_reducible refine good_lateReview ?_ _ _ _ _)
  | (guard_head Workflow.mergerCompleted; with_reducible refine good_mergerCompleted ?_ _ _)
  | (with_reducible refine PreE.good ?_; pre_tac; done)
  | (guard_mk; with_reducible refine good_mk ?_ _ rfl rfl)))

set_option hygiene false in
/-- Closes `OkOut s e out` for a report's output: its refusals, its answer to a retry, and the settle of the
stepping its taken report reaches. -/
macro "report_tac" : tactic => `(tactic| repeat' (first
  | (guard_head ite; with_reducible refine okOut_dite (fun hc => ?_) (fun hc => ?_))
  | (guard_head Prod.mk; with_reducible refine okOut_pair (fun hc => ?_) (fun hc => ?_))
  | (guard_head Prod.mk; with_reducible exact okOut_same s e)
  | (guard_head Workflow.refuse; with_reducible refine refuse_ok ?_ _ _ _; ok_from (okInit s e at_))
  | (guard_head Prod.mk; with_reducible refine refuse_ok ?_ _ _ _; ok_from (okInit s e at_))
  | (guard_head Workflow.refuseSpent; with_reducible refine refuseSpent_ok ?_ _ _ _; ok_from (okInit s e at_))
  | (guard_head Workflow.servesNoRun; with_reducible refine servesNoRun_ok ?_ _ _; ok_from (okInit s e at_))
  | (guard_head Workflow.report.settleStep; with_reducible refine settleStep_ok ?_ hN hS; good_tac; done)))

set_option maxHeartbeats 10000000 in
/-- A report: its refusals, which move nothing, and the report that a step takes, which moves on, returns or
settles the review round of the task the report is of, and then settles the attestations. -/
theorem report_ok {s : State} {e : Event} (hk : e.kind = EventReport) (hN : (s.tasks.map (·.id)).Nodup)
    (at_ : Core.Time) : OkOut s e (report s at_ e.report) := by
  have hS : ∀ t, SettleTakes t → LeavesBy s e t := fun t h => Or.inl ⟨hk, Or.inr (Or.inr h)⟩
  have hP0 : PreE s e { s, effects := [], «at» := at_ } := ⟨pre_init s at_, trackE_init s e at_⟩
  by_cases hfd : (taskIndex s.tasks (scopeTask s e.report)).2 = true
  · obtain ⟨hti, hid⟩ := found_get hfd
    have hown : LeavesBy s e (s.tasks.getD (taskIndex s.tasks (scopeTask s e.report)).1 default) :=
      Or.inl ⟨hk, Or.inl hid⟩
    unfold report
    keeps_unfold
    report_tac
  · have hfd' : (taskIndex s.tasks (scopeTask s e.report)).2 = false := by simpa using hfd
    unfold report
    keeps_unfold
    simp only [hfd', Bool.not_false, ↓reduceIte, eq_self_iff_true, ite_true]
    report_tac

/-! ## The step -/

theorem count_kept {s : State} {e : Event} {t u : Task} (h : Count s e t u) : CountKept s e t u :=
  ⟨h.1, h.2.elim (fun h => Or.inl h.1) Or.inr⟩

/-- Every handler, through `step`'s dispatch, keeps what the rule allows. -/
theorem step_ok (s : State) (e : Event) (hN : (s.tasks.map (·.id)).Nodup) : OkOut s e (step s e) := by
  unfold step
  split
  · exact report_ok (by simpa using ‹(e.kind == EventReport) = true›) hN _
  split
  · exact delivered_ok s e _
  split
  · exact pullRequestEvent_ok (by simpa using ‹(e.kind == EventPullRequest) = true›) hN _
  split
  · exact agentAvailable_ok (Or.inl (by simpa using ‹(e.kind == EventAgentAvailable) = true›)) hN _ _ _
  split
  · exact agentWaitsWithdrawn_ok s e _ _ _
  split
  · exact awaitAgent_ok (by simpa using ‹(e.kind == EventAwaitAgent) = true›) _
  split
  · exact settle_ok (by simpa using ‹(e.kind == EventSettle) = true›) hN _
  split
  · exact settleStart_ok s e _ _
  split
  · rename_i hw
    simp only [Bool.and_eq_true, beq_iff_eq] at hw
    exact agentAvailable_ok (Or.inr ⟨hw.1, hw.2⟩) hN _ _ _
  split
  · exact headFailed_ok (by simpa using ‹(e.kind == EventHeadFailed) = true›) hN _
  · exact okOut_same s e

theorem rerun_frame : RerunFrame step := fun s e hN =>
  ⟨(step_ok s e hN).len, fun j _ => count_kept ((step_ok s e hN).task j), (step_ok s e hN).fresh⟩

/-- info: 'Workflow.Rows.RerunFrame.rerun_frame' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms rerun_frame

/-! ## Deciding the rule on a concrete state -/

instance (s : State) (e : Event) (t : Task) : Decidable (FailsStep s e t) := by
  unfold FailsStep; infer_instance

instance (t : Task) : Decidable (GoesBack t) := by
  unfold GoesBack; infer_instance

instance (t : Task) : Decidable (SettleTakes t) := by
  unfold SettleTakes; infer_instance

instance (s : State) (e : Event) (t : Task) : Decidable (LeavesBy s e t) := by
  unfold LeavesBy; infer_instance

instance (s : State) (e : Event) (t u : Task) : Decidable (CountKept s e t u) := by
  unfold CountKept; infer_instance

instance (e : Event) : Decidable (AgentAvailable e) := by
  unfold AgentAvailable; infer_instance

instance (s : State) (e : Event) (x : Effect) : Decidable (FreshCause s e x) := by
  unfold FreshCause; infer_instance

/-! ## Without distinct ids

Two tasks of one id `a` with no review step, the second waiting for its attestation on a completed tester's row: the
settle moves on the task at the first index of `a` (`settleAttestations` reads `taskIndex` of each task's id), so the
first task, which runs and waits for nothing, goes to place 2 with its count 5 written to 0, and the second still
waits. No case of the rule lets a settle zero the count of a task that neither waits for its attestation nor
implements nothing: `CountKept` fails at index 0. `plan.FromBlocks` refuses one id on two blocks
(`packages/daemon/internal/plan/blocks.go:66`), so no plan the daemon registers reaches this state; `RerunFrame`
assumes it. -/

open Workflow.Rows.Fixtures in
/-- Two tasks of one id, the second waiting for its attestation on a completed row. -/
def dupIds : State :=
  { issue [{ task "a" [implementer, tester] 1 with reruns := 5 },
           { task "a" [implementer, tester] 2 with wait := WaitAttestation, reruns := 3 }] [] with
    attests := true,
    rows := [{ (default : Row) with task := "a", place := 2, role := Tester, completed := 100, verdict := VerdictPass }] }

/-- A settle. -/
def settleNow : Event := { (default : Event) with kind := EventSettle, «at» := 200 }

/-- info: [(1, 5, ""), (2, 3, "attestation")] -/
#guard_msgs in #eval dupIds.tasks.map fun t => (t.«at», t.reruns, t.wait)

/-- info: [(2, 0, ""), (2, 3, "attestation")] -/
#guard_msgs in #eval (step dupIds settleNow).1.tasks.map fun t => (t.«at», t.reruns, t.wait)

/-- info: (false, false) -/
#guard_msgs in #eval (decide ((dupIds.tasks.map (·.id)).Nodup),
  decide (CountKept dupIds settleNow (dupIds.tasks.getD 0 default) ((step dupIds settleNow).1.tasks.getD 0 default)))

end Workflow.Rows.RerunFrame
