import Cores.Workflow.Rows.ReturnWhole
import Cores.Workflow.Rows.Fixtures

/-!
# Row 4 of INFRA-3570's design: a step that runs itself again starts a fresh agent at the limit

The rule, with LEGION's calls of 18:24Z and 21:28Z: `N`, the deployment's `rerunFreshAfter`, is the limit (0
never). `Task.reruns` counts the runs again of the step at the task's place in a row, of any step, whether the task
implements or not: a failed step whose work returns to its own place counts one more; a move on (to the next place,
a pass of the last step, a pass that waits for attestation), a return to another place, the return of an input and a
rejoin that moves the task set it to 0. Exactly at `reruns = N` the start of the run again is fresh, on whatever start
it takes (`owe_task`, `await_agent` with the agent wait it stores, `await_children` with `ChildrenWait.fresh`), and
the owner is told (`rerun-fresh` to the owner, naming the task and the place). Exactly at `2N` the controller is
told (`rerun-controller`, addressed to no one). Where the owner works the step, the controller is told at `N` in
place of the owner, and nothing more at `2N` (LEGION's call, the sheet's settled question 6; the copy follows it
since eb47b5dc). The notice comes after the start, its open, the phase-finished notice and the round's tells, right
before the `end_step`. The return touches no other task's count, agent wait or start, and keeps the wait on open
children unless it is the task's.

`RerunRule` states it over any function shaped as the copy's `returnWork`, and `rerun_rule` proves it of the
copy. `waitAgent_keeps_fresh` and `agentAvailable_keeps_fresh` carry the fresh mark through the later forms of a
held start; `moveOn_resets`, `returnInput_resets` and `rejoin_rule` (`RejoinRule`, the settle's rejoin) are the
resets. `Faults/Rerun*.lean` and `Faults/ReviewRerun*.lean` refute the rule for wrong copies, the examples at the end
run the rule's cases through the copy's `step`, and the last examples show why each hypothesis of `RerunRule` stays.
-/

namespace Workflow.Rows.Rerun

open Workflow Workflow.Rows Workflow.Rows.FailedFix Workflow.Rows.ReturnRule Workflow.Rows.HeadFailed

set_option linter.unusedSimpArgs false

/-! ## What the rule counts -/

/-- A notice of kind `k`. -/
def isNoticeOf (k : String) (e : Effect) : Bool := e.kind == EffectNotice && e.notice.kind == k

/-- A notice of either kind row 4 tells. -/
def isRerunNotice (e : Effect) : Bool := isNoticeOf NoticeRerunFresh e || isNoticeOf NoticeRerunController e

/-- A start of any task: an `owe_task`, an `await_agent` or an `await_children`. -/
def isAnyStart (e : Effect) : Bool :=
  e.kind == EffectOweTask || e.kind == EffectAwaitAgent || e.kind == EffectAwaitChildren

/-- A start of task `id` that begins a new session. -/
def freshStart (id : String) (e : Effect) : Bool := isStart id e && e.owe.fresh

/-- A start of task `id` that does not. -/
def staleStart (id : String) (e : Effect) : Bool := isStart id e && !e.owe.fresh

/-- The failed step's work goes back to a place: the task implements, or its step attests nothing, or the step
attests no input and the report names a step. Otherwise rows 1a and 6 judge the failure: a defect is recorded and
the task moves on, or the inputs the step attests go back, and the task's own step does not run again. -/
def WorkReturns (s : State) (T : Task) (rt : Int64) : Prop :=
  implements T = true ∨ (stepAt T T.«at»).1.attests = false ∨ (attestedInputs s T T.«at» = [] ∧ rt ≠ 0)

instance (s : State) (T : Task) (rt : Int64) : Decidable (WorkReturns s T rt) := by
  unfold WorkReturns; infer_instance

/-- The ids a step mints from `st` do not wrap past the largest Int64: `LastEffect` is not negative, and it plus one
id for each owed task and one for each agent wait stays below that value (the bound `EnterExact.IdsBelow`'s note
names, as `AwaitAgentRepeat.lean` takes it). -/
def IdsRoom (st : Stepping) : Prop :=
  0 ≤ st.s.lastEffect.toInt ∧ st.s.lastEffect.toInt + st.s.owed.length + st.s.agentWaiters.length < 2 ^ 63 - 1

instance (st : Stepping) : Decidable (IdsRoom st) := by unfold IdsRoom; infer_instance

instance (st : Stepping) : Decidable (IdsBelow st) := by unfold IdsBelow; infer_instance

/-! ## The rule -/

/-- Row 4 for a failed step whose work goes back to a place (`WorkReturns`), of a task that implements or not. `T`
is the task, `H` the limit, `m` the effects the return adds; the run is again where the work goes back to `T`'s own
place.

- the count: one more where the run is again, else 0; no other task's count changes;
- the other tasks: every agent wait of another task stays as it was, and the return adds none; the wait on open
  children stays as it was, or it is `T`'s and it was `T`'s or held no start;
- the start: the one start of `T` added begins a new session exactly where the count reaches `H` (`0 < H`), and
  no start of another task is added; where it waits for a busy agent, the agent wait of its episode holds the same
  mark, and where it waits for open children, `ChildrenWait` is `T`'s and holds the same mark;
- the owner: told once (`rerun-fresh`, to the owner, naming `T` and its place) exactly where the count reaches
  `H` and the owner does not work the step;
- the controller: told once (`rerun-controller`, to no one, naming `T` and its place) exactly where the count
  reaches `2H` and the owner does not work the step, or reaches `H` and the owner works it; where the owner works
  the step nothing is told at `2H` (LEGION's call; eb47b5dc);
- each such notice whole: the rule's words fix its kind, its recipient, the task and the place; the rest follows
  the copy's `rerunTells`: the role of the step at that place, the text (`rerunFreshWords` where the count reaches
  `H`, the owner's notice and the controller's alike, and `rerunControllerWords` at `2H`, each with the count the
  run again reaches), and every other field of the notice and of the effect left at its default;
- the order: such a notice is the last effect before the run's `end_step`, after every other effect added.

Each hypothesis stays because the copy needs it (the examples under "Why each hypothesis stays" show the three
that are not plain shape):

- `ti` is a task of the state, and the first with its id: the entry finds the task by its id (`taskIndex`);
- `WorkReturns`: otherwise the failure records a defect or returns the inputs (rows 1a and 6), and the task's own
  step does not run again (`defect_starts_nothing`);
- `T` stands at a step place, its line is shorter than `2 ^ 62` (the places are Int64, `returnPlace_spec`), its
  implementing steps are working steps (`ImplementsAtSteps`), and the failed step and a named step are working
  steps (`Working`): the report path calls the return only at Testing, StepPhase or Reviewing, and entering the
  acceptance, the retro or the merge owes no start or holds it otherwise;
- the phase-finished notice is of neither kind row 4 tells, or the counts of those kinds would count it;
- `IdsBelow` and `IdsRoom`, the state's contract on effect ids: the copy marks fresh the first agent wait of the
  new `await_agent`'s episode, which is another task's where a wait of the state holds that id
  (`clash_marks_other`, `wrap_marks_other`). -/
def RerunRule (rw : ReturnFn) : Prop :=
  ∀ (st : Stepping) (ti : Nat) (rt : Int64) (c : Handoff) (reason : String) (round : Bool) (ended : Notice)
    (worked : StepRecord),
    ti < st.s.tasks.length → (taskIndex st.s.tasks (st.s.tasks.getD ti default).id).1 = ti →
    WorkReturns st.s (st.s.tasks.getD ti default) rt →
    (stepAt (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»).2 = true →
    (st.s.tasks.getD ti default).line.length < 2 ^ 62 → ImplementsAtSteps (st.s.tasks.getD ti default) →
    Working (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at» →
    (0 < rt → Working (st.s.tasks.getD ti default) rt) →
    ended.kind ≠ NoticeRerunFresh → ended.kind ≠ NoticeRerunController →
    IdsBelow st → IdsRoom st →
    let T := st.s.tasks.getD ti default
    let H := st.s.rerunFreshAfter
    let out := rw st ti rt c reason round ended worked
    let T' := out.s.tasks.getD ti default
    let again := T'.«at» = T.«at»
    let owner := (stepAt T T.«at»).1.owner = true
    let fresh := 0 < H ∧ again ∧ T.reruns + 1 = H
    (again → T'.reruns = T.reruns + 1) ∧ (¬ again → T'.reruns = 0) ∧
    (∀ j, j ≠ ti → (out.s.tasks.getD j default).reruns = (st.s.tasks.getD j default).reruns) ∧
    (∀ w : AgentWaiter, w.task ≠ T.id → (w ∈ out.s.agentWaiters ↔ w ∈ st.s.agentWaiters)) ∧
    (out.s.childrenWait = st.s.childrenWait ∨
      out.s.childrenWait.owner = T.id ∧ (st.s.childrenWait.owner = T.id ∨ st.s.childrenWait.start = "")) ∧
    ∃ m, out.effects = st.effects ++ m ∧
      m.countP (freshStart T.id) = (if fresh then 1 else 0) ∧
      m.countP (staleStart T.id) = (if fresh then 0 else 1) ∧
      (∀ e ∈ m, isAnyStart e = true → e.owe.task = T.id) ∧
      (∀ e ∈ m, isStart T.id e = true → e.kind = EffectAwaitAgent →
        (∃ w ∈ out.s.agentWaiters, w.episode = e.id) ∧
        ∀ w ∈ out.s.agentWaiters, w.episode = e.id → w.task = T.id ∧ (w.start.fresh = true ↔ fresh)) ∧
      (∀ e ∈ m, isStart T.id e = true → e.kind = EffectAwaitChildren →
        out.s.childrenWait.owner = T.id ∧ (out.s.childrenWait.fresh = true ↔ fresh)) ∧
      m.countP (isNoticeOf NoticeRerunFresh) = (if fresh ∧ ¬ owner then 1 else 0) ∧
      (∀ e ∈ m, isNoticeOf NoticeRerunFresh e = true →
        e = { (default : Effect) with
          id := e.id
          kind := EffectNotice
          notice := { (default : Notice) with
            to := st.s.owner, kind := NoticeRerunFresh, task := T.id, place := T.«at»
            role := (stepAt T T.«at»).1.role
            why := rerunFreshWords st.s.issue T.id T.«at» (stepAt T T.«at»).1.role (T.reruns + 1) } }) ∧
      m.countP (isNoticeOf NoticeRerunController) =
        (if 0 < H ∧ again ∧ ((T.reruns + 1 = 2 * H ∧ ¬ owner) ∨ (T.reruns + 1 = H ∧ owner)) then 1 else 0) ∧
      (∀ e ∈ m, isNoticeOf NoticeRerunController e = true →
        e = { (default : Effect) with
          id := e.id
          kind := EffectNotice
          notice := { (default : Notice) with
            to := "", kind := NoticeRerunController, task := T.id, place := T.«at»
            role := (stepAt T T.«at»).1.role
            why := if T.reruns + 1 = H then
                rerunFreshWords st.s.issue T.id T.«at» (stepAt T T.«at»).1.role (T.reruns + 1)
              else rerunControllerWords st.s.issue T.id T.«at» (stepAt T T.«at»).1.role (T.reruns + 1) } }) ∧
      (∀ e ∈ m, isRerunNotice e = true → ∃ pre x, m = pre ++ [e, x] ∧ x.kind = EffectEndStep)

/-! ## What an entry adds -/

/-- An effect an entry adds, `n` its phase-finished notice: a start begins no new session, and a notice is
`n`, the owner's word that the task awaits its children, or that its retro is held. -/
def EnterEffect (n : Notice) (e : Effect) : Prop :=
  ((e.kind = EffectOweTask ∨ e.kind = EffectAwaitAgent ∨ e.kind = EffectAwaitChildren) → e.owe.fresh = false) ∧
  (e.kind = EffectNotice → e.notice = n ∨ e.notice.kind = NoticeAwaitingChildren ∨ e.notice.kind = NoticeRetroHeld)

/-- An effect an entry adds before it holds or waits: no wait's start. -/
def EnterQuiet (n : Notice) (e : Effect) : Prop :=
  EnterEffect n e ∧ e.kind ≠ EffectAwaitAgent ∧ e.kind ≠ EffectAwaitChildren

/-- `b` is `a` with effects added that `P` allows, the same owner and limit of runs again, no new agent waiter
and the same wait on open children. -/
def Grows (P : Effect → Prop) (a b : Stepping) : Prop :=
  (∃ m, b.effects = a.effects ++ m ∧ ∀ f ∈ m, P f) ∧ b.s.owner = a.s.owner ∧
    b.s.rerunFreshAfter = a.s.rerunFreshAfter ∧ (∀ w ∈ b.s.agentWaiters, w ∈ a.s.agentWaiters) ∧
    b.s.childrenWait = a.s.childrenWait

theorem Grows.refl (P : Effect → Prop) (a : Stepping) : Grows P a a :=
  ⟨⟨[], by simp, by simp⟩, rfl, rfl, fun _ h => h, rfl⟩

theorem Grows.trans {P : Effect → Prop} {a b c : Stepping} (h1 : Grows P a b) (h2 : Grows P b c) : Grows P a c := by
  obtain ⟨⟨m1, e1, p1⟩, o1, r1, w1, c1⟩ := h1
  obtain ⟨⟨m2, e2, p2⟩, o2, r2, w2, c2⟩ := h2
  refine ⟨⟨m1 ++ m2, by rw [e2, e1, List.append_assoc], fun f hf => ?_⟩, o2.trans o1, r2.trans r1,
    fun w hw => w1 w (w2 w hw), c2.trans c1⟩
  rcases List.mem_append.mp hf with hf | hf
  · exact p1 f hf
  · exact p2 f hf

/-- A write that keeps the effects, the owner, the limit, the waiters and the wait on open children. -/
theorem Grows.same {P : Effect → Prop} {a b c : Stepping} (h : Grows P a b) (he : c.effects = b.effects)
    (ho : c.s.owner = b.s.owner) (hr : c.s.rerunFreshAfter = b.s.rerunFreshAfter)
    (hw : c.s.agentWaiters = b.s.agentWaiters) (hc : c.s.childrenWait = b.s.childrenWait) : Grows P a c :=
  h.trans ⟨⟨[], by simp [he], by simp⟩, ho, hr, fun w h => hw ▸ h, hc⟩

theorem Grows.ite {P : Effect → Prop} {a b c : Stepping} {q : Prop} [Decidable q] (h1 : Grows P a b)
    (h2 : Grows P a c) : Grows P a (if q then b else c) := by
  split
  · exact h1
  · exact h2

theorem Grows.emit {P : Effect → Prop} {a b : Stepping} (h : Grows P a b) (e : Effect)
    (he : P { e with id := b.s.lastEffect + 1 }) : Grows P a (Workflow.emit b e).2 :=
  h.trans ⟨⟨[_], rfl, fun f hf => by rw [List.mem_singleton.mp hf]; exact he⟩, rfl, rfl, fun _ h => h, rfl⟩

theorem Grows.tellEnded {P : Effect → Prop} {a b : Stepping} (h : Grows P a b) (n : Notice)
    (hn : n.kind ≠ "" → P { (default : Effect) with id := b.s.lastEffect + 1, kind := EffectNotice, notice := n }) :
    Grows P a (Workflow.tellEnded b n) := by
  unfold Workflow.tellEnded
  split
  · rename_i hk
    exact h.emit _ (hn (by simpa using hk))
  · exact h

theorem Grows.mootOwed {P : Effect → Prop} (hm : ∀ e : Effect, e.kind = EffectMoot → P e) {a b : Stepping}
    (h : Grows P a b) (m : Owed → Bool) (by_ : Core.Withdrawal) : Grows P a (Workflow.mootOwed b m by_) := by
  unfold Workflow.mootOwed
  simp only [Id.run_bind]
  split
  all_goals
    refine Grows.same (b := (forIn b.s.owed (b, ([] : List Owed)) _ : Id (Stepping × List Owed)).1) ?_ rfl rfl rfl rfl rfl
    exact forIn_inv (β := Stepping × List Owed) _ _ _ (fun q => Grows P a q.1) h
      (fun o q hq => by
        split
        · exact hq
        · exact hq.emit _ (hm _ rfl))

theorem Grows.mootAgentTask {P : Effect → Prop} (hm : ∀ e : Effect, e.kind = EffectMoot → P e) {a b : Stepping}
    (h : Grows P a b) (task : String) (by_ : Core.Withdrawal) : Grows P a (Workflow.mootAgentTask b task by_) := by
  unfold Workflow.mootAgentTask
  simp only [Id.run_bind, Id.run_pure]
  refine forIn_inv (β := Stepping × Nat) _ _ _ (fun q => Grows P a q.1) h ?_
  intro _ q hq
  have hrm : ∀ (x : Stepping) (i : Nat), Grows P a x → Grows P a (removeAgentWait x i) := fun x i hx =>
    hx.trans ⟨⟨[], by simp [removeAgentWait], by simp⟩, rfl, rfl, fun w hw => by
      simp only [removeAgentWait] at hw
      rcases List.mem_append.mp hw with hw | hw
      · exact List.mem_of_mem_take hw
      · exact List.mem_of_mem_drop hw, rfl⟩
  split
  · exact hq
  · split
    · exact hrm _ _ hq
    · exact hrm _ _ (hq.emit _ (hm _ rfl))

theorem Grows.forget {P : Effect → Prop} {a b : Stepping} (h : Grows P a b) (task : String) :
    Grows P a (forgetRunningAgent b task) := by
  unfold forgetRunningAgent
  split
  · exact h
  · dsimp only
    split
    · exact h.same rfl rfl rfl rfl rfl
    · exact h

theorem Grows.remember {P : Effect → Prop} {a b : Stepping} (h : Grows P a b) (t : Task) (step : LineStep)
    (claim : String) : Grows P a (rememberRunningAgent b t step claim) := by
  unfold rememberRunningAgent
  split
  · exact h
  · exact h.same rfl rfl rfl rfl rfl

theorem Grows.rememberHeld {P : Effect → Prop} {a b : Stepping} (h : Grows P a b) (task : String) :
    Grows P a (rememberHeldRetroAgent b task) := by
  unfold rememberHeldRetroAgent
  simp only [Id.run_bind, Id.run_pure]
  repeat' split
  all_goals first | exact h | exact h.remember _ _ _

theorem Grows.owe {P : Effect → Prop} {a b : Stepping} (h : Grows P a b) (kind : EffectKind) (o : Owe)
    (hk : ∀ e : Effect, e.kind = kind → e.owe = o → P e) (ho : ∀ e : Effect, e.kind = EffectOpen → P e) :
    Grows P a (Workflow.owe b kind o) := by
  unfold Workflow.owe
  dsimp only
  exact ((h.emit _ (hk _ rfl rfl)).emit _ (ho _ rfl)).same rfl rfl rfl rfl rfl

/-- A write of the state that keeps its owner, limit, waiters and wait on open children. -/
theorem Grows.mk {P : Effect → Prop} {a X : Stepping} (h : Grows P a X) (s' : State) (ho : s'.owner = X.s.owner)
    (hr : s'.rerunFreshAfter = X.s.rerunFreshAfter) (hw : s'.agentWaiters = X.s.agentWaiters)
    (hc : s'.childrenWait = X.s.childrenWait) : Grows P a ⟨s', X.effects, X.«at»⟩ :=
  h.same rfl ho hr hw hc

theorem quiet_of_kind {n : Notice} {e : Effect} (h1 : e.kind ≠ EffectOweTask) (h2 : e.kind ≠ EffectAwaitAgent)
    (h3 : e.kind ≠ EffectAwaitChildren) (h4 : e.kind ≠ EffectNotice) : EnterQuiet n e :=
  ⟨⟨fun h => by rcases h with h | h | h <;> contradiction, fun h => absurd h h4⟩, h2, h3⟩

theorem quiet_moot (n : Notice) : ∀ e : Effect, e.kind = EffectMoot → EnterQuiet n e := fun e h =>
  quiet_of_kind (by rw [h]; decide) (by rw [h]; decide) (by rw [h]; decide) (by rw [h]; decide)

theorem quiet_open (n : Notice) : ∀ e : Effect, e.kind = EffectOpen → EnterQuiet n e := fun e h =>
  quiet_of_kind (by rw [h]; decide) (by rw [h]; decide) (by rw [h]; decide) (by rw [h]; decide)

theorem notice_kinds : EffectNotice ≠ EffectOweTask ∧ EffectNotice ≠ EffectAwaitAgent ∧
    EffectNotice ≠ EffectAwaitChildren := by decide

theorem quiet_ended (n : Notice) (i : Core.EffectID) :
    EnterQuiet n { (default : Effect) with id := i, kind := EffectNotice, notice := n } :=
  ⟨⟨fun h => by
      rcases h with h | h | h
      · exact absurd h notice_kinds.1
      · exact absurd h notice_kinds.2.1
      · exact absurd h notice_kinds.2.2, fun _ => Or.inl rfl⟩, notice_kinds.2.1, notice_kinds.2.2⟩

theorem quiet_owe (n : Notice) (o : Owe) (hf : o.fresh = false) :
    ∀ e : Effect, e.kind = EffectOweTask → e.owe = o → EnterQuiet n e := fun e h ho =>
  ⟨⟨fun _ => by rw [ho]; exact hf, fun h' => absurd (h.symm.trans h') (by decide)⟩, by rw [h]; decide,
    by rw [h]; decide⟩

/-- Closes `EnterQuiet n e` for a literal effect of a kind that is neither a start nor a notice. -/
macro "quiet_lit" : tactic =>
  `(tactic| (refine quiet_of_kind ?_ ?_ ?_ ?_ <;>
              (simp (config := { decide := true }) only [EffectTakeMerge, EffectTellCloseHolds, EffectOweTask,
                EffectAwaitAgent, EffectAwaitChildren, EffectNotice, EffectMoot, EffectOpen, ne_eq, String.reduceEq,
                not_false_eq_true]; done)))

theorem quiet_notice {n : Notice} (e : Effect) (hk : e.kind = EffectNotice)
    (hn : e.notice = n ∨ e.notice.kind = NoticeAwaitingChildren ∨ e.notice.kind = NoticeRetroHeld) : EnterQuiet n e :=
  ⟨⟨fun h => by
      rcases h with h | h | h <;> rw [hk] at h
      · exact absurd h notice_kinds.1
      · exact absurd h notice_kinds.2.1
      · exact absurd h notice_kinds.2.2, fun _ => hn⟩, by rw [hk]; exact notice_kinds.2.1,
    by rw [hk]; exact notice_kinds.2.2⟩

/-- Peels a goal `Grows P a (f …)` through each function above, as `opens` does for `OpensAfter`. -/
macro "grows_peel" n:term : tactic =>
  `(tactic| repeat' (first
    | with_reducible assumption
    | with_reducible refine Grows.ite ?_ ?_
    | with_reducible refine Grows.tellEnded ?_ _ (fun _ => quiet_ended $n _)
    | with_reducible refine Grows.owe ?_ _ _ (quiet_owe $n _ rfl) (quiet_open $n)
    | with_reducible refine Grows.mootOwed (quiet_moot $n) ?_ _ _
    | with_reducible refine Grows.mootAgentTask (quiet_moot $n) ?_ _ _
    | with_reducible refine Grows.remember ?_ _ _ _
    | with_reducible refine Grows.rememberHeld ?_ _
    | with_reducible refine Grows.emit ?_ _ ?_
    | exact quiet_notice _ rfl (Or.inr (Or.inr rfl))
    | exact quiet_notice _ rfl (Or.inr (Or.inl rfl))
    | quiet_lit
    | with_reducible refine Grows.mk ?_ _ rfl rfl rfl rfl
    | dsimp only))

theorem Grows.takeMerge {n : Notice} {a b : Stepping} (h : Grows (EnterQuiet n) a b) (t : Task) (step : LineStep)
    (claim : String) : Grows (EnterQuiet n) a (Workflow.takeMerge b t step claim n) := by
  unfold Workflow.takeMerge
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run, id_bind]
  grows_peel n

set_option maxHeartbeats 1000000 in
theorem Grows.enterReady {n : Notice} {a b : Stepping} (h : Grows (EnterQuiet n) a b) (t : Task) (step : LineStep)
    (claim : String) (mb : Bool) (c : Handoff) (reason : String) (fromAgent : Bool) (failed : FailedInput) :
    Grows (EnterQuiet n) a (Workflow.enterReady b t step claim mb c reason n fromAgent failed) := by
  unfold Workflow.enterReady
  cases fromAgent
  all_goals
    simp only [Bool.not_false, Bool.not_true, Bool.false_eq_true, ↓reduceIte, ite_true]
    dsimp only [Id.run, pure, bind]
    repeat' split
    all_goals try simp only [Id.run_pure]
    all_goals first
      | (with_reducible refine Grows.takeMerge ?_ _ _ _; grows_peel n)
      | grows_peel n

theorem Grows.holdRetro {n : Notice} {a b : Stepping} (h : Grows (EnterQuiet n) a b) (ti : Nat) (t : Task)
    (hold : RetroHold) : Grows (EnterQuiet n) a (Workflow.holdRetro b ti t hold n) := by
  unfold Workflow.holdRetro
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run, id_bind]
  grows_peel n

/-! ## What an entry leaves for the rule -/

/-- What an entry leaves: effects added that `EnterEffect` allows; for each `await_agent` it adds whose id no
waiter before has, exactly one agent waiter of that episode; the wait on open children, of `id` and holding no new
session, of each `await_children` it adds; the owner and the limit kept; each agent waiter one of before or of
`id` holding a start that begins no new session. -/
def EnterOut (n : Notice) (id : String) (a b : Stepping) : Prop :=
  (∃ m, b.effects = a.effects ++ m ∧ (∀ f ∈ m, EnterEffect n f) ∧
    (∀ f ∈ m, f.kind = EffectAwaitAgent → (∀ w ∈ a.s.agentWaiters, w.episode ≠ f.id) →
      b.s.agentWaiters.countP (·.episode == f.id) = 1) ∧
    (∀ f ∈ m, f.kind = EffectAwaitChildren → b.s.childrenWait.owner = id ∧ b.s.childrenWait.fresh = false)) ∧
  b.s.owner = a.s.owner ∧ b.s.rerunFreshAfter = a.s.rerunFreshAfter ∧
  ∀ w ∈ b.s.agentWaiters, w ∈ a.s.agentWaiters ∨ (w.task = id ∧ w.start.fresh = false)

theorem Grows.out {n : Notice} {id : String} {a b : Stepping} (h : Grows (EnterQuiet n) a b) : EnterOut n id a b := by
  obtain ⟨⟨m, e, p⟩, o, r, w, -⟩ := h
  exact ⟨⟨m, e, fun f hf => (p f hf).1, fun f hf hk _ => absurd hk (p f hf).2.1,
    fun f hf hk => absurd hk (p f hf).2.2⟩, o, r, fun x hx => Or.inl (w x hx)⟩

theorem EnterOut.of_grows {n : Notice} {id : String} {a b c : Stepping} (h1 : Grows (EnterQuiet n) a b)
    (h2 : EnterOut n id b c) : EnterOut n id a c := by
  obtain ⟨⟨m1, e1, p1⟩, o1, r1, w1, -⟩ := h1
  obtain ⟨⟨m2, e2, p2, q2, c2⟩, o2, r2, w2⟩ := h2
  refine ⟨⟨m1 ++ m2, by rw [e2, e1, List.append_assoc], fun f hf => ?_, fun f hf hk hno => ?_, fun f hf hk => ?_⟩,
    o2.trans o1, r2.trans r1, fun x hx => ?_⟩
  · rcases List.mem_append.mp hf with hf | hf
    · exact (p1 f hf).1
    · exact p2 f hf
  · rcases List.mem_append.mp hf with hf | hf
    · exact absurd hk (p1 f hf).2.1
    · exact q2 f hf hk (fun w hw => hno w (w1 w hw))
  · rcases List.mem_append.mp hf with hf | hf
    · exact absurd hk (p1 f hf).2.2
    · exact c2 f hf hk
  · rcases w2 x hx with hx | hx
    · exact Or.inl (w1 x hx)
    · exact Or.inr hx

/-- A write after the hold or the wait that keeps the waiters and the wait on open children, adding at most the
phase-finished notice. -/
theorem EnterOut.keep {n : Notice} {id : String} {a b c : Stepping} (h : EnterOut n id a b)
    (he : c.effects = b.effects ∨
      c.effects = b.effects ++ [{ (default : Effect) with id := b.s.lastEffect + 1, kind := EffectNotice, notice := n }])
    (ho : c.s.owner = b.s.owner) (hr : c.s.rerunFreshAfter = b.s.rerunFreshAfter)
    (hw : c.s.agentWaiters = b.s.agentWaiters) (hc : c.s.childrenWait = b.s.childrenWait) : EnterOut n id a c := by
  obtain ⟨⟨m, e, p, q, cw⟩, o, r, w⟩ := h
  have hq : EnterEffect n { (default : Effect) with id := b.s.lastEffect + 1, kind := EffectNotice, notice := n } :=
    (quiet_ended n _).1
  refine ⟨?_, ho.trans o, hr.trans r, fun x hx => w x (hw ▸ hx)⟩
  rcases he with he | he
  · exact ⟨m, by rw [he, e], p, fun f hf hk hno => hw ▸ q f hf hk hno, fun f hf hk => hc ▸ cw f hf hk⟩
  · refine ⟨m ++ [_], by rw [he, e, List.append_assoc], fun f hf => ?_, fun f hf hk hno => ?_, fun f hf hk => ?_⟩
    · rcases List.mem_append.mp hf with hf | hf
      · exact p f hf
      · rw [List.mem_singleton.mp hf]; exact hq
    · rcases List.mem_append.mp hf with hf | hf
      · exact hw ▸ q f hf hk hno
      · rw [List.mem_singleton.mp hf] at hk; exact absurd hk notice_kinds.2.1
    · rcases List.mem_append.mp hf with hf | hf
      · exact hc ▸ cw f hf hk
      · rw [List.mem_singleton.mp hf] at hk; exact absurd hk notice_kinds.2.2

theorem EnterOut.tellEnded {n : Notice} {id : String} {a b : Stepping} (h : EnterOut n id a b) :
    EnterOut n id a (Workflow.tellEnded b n) := by
  unfold Workflow.tellEnded
  split
  · exact h.keep (Or.inr rfl) rfl rfl rfl rfl
  · exact h

theorem EnterOut.rememberHeld {n : Notice} {id : String} {a b : Stepping} (h : EnterOut n id a b) (task : String) :
    EnterOut n id a (rememberHeldRetroAgent b task) := by
  have hr : ∀ (x : Stepping) (u : Task) (step : LineStep) (claim : String), EnterOut n id a x →
      EnterOut n id a (rememberRunningAgent x u step claim) := fun x u step claim hx => by
    unfold rememberRunningAgent
    split
    · exact hx
    · exact hx.keep (Or.inl rfl) rfl rfl rfl rfl
  unfold rememberHeldRetroAgent
  simp only [Id.run_bind, Id.run_pure]
  repeat' split
  all_goals first | exact h | exact hr _ _ _ _ h

theorem awaitChildren_out (n : Notice) (st : Stepping) (ti : Nat) (t : Task) (mb : Bool) (c : Handoff) :
    EnterOut n t.id st (awaitChildren st ti t mb c n) := by
  unfold awaitChildren
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run, id_bind]
  split
  all_goals
    refine ⟨⟨[_, _], by simp only [emit, List.append_assoc, List.cons_append, List.nil_append]; rfl,
      fun f hf => ?_, fun f hf hk _ => ?_, fun f hf _ => ⟨rfl, rfl⟩⟩, rfl, rfl,
      fun x hx => Or.inl hx⟩
    · simp only [List.mem_cons, List.not_mem_nil, or_false] at hf
      rcases hf with rfl | rfl
      · exact ⟨fun _ => rfl, fun h => by simp [EffectAwaitChildren, EffectNotice] at h⟩
      · exact (quiet_notice _ rfl (Or.inr (Or.inl rfl))).1
    · simp only [List.mem_cons, List.not_mem_nil, or_false] at hf
      rcases hf with rfl | rfl <;> simp [EffectAwaitChildren, EffectNotice, EffectAwaitAgent] at hk

theorem mem_put {α : Type} [Inhabited α] (l : List α) (v : α) (cmp : α → α → Ordering) :
    v ∈ put l v cmp ∧ ∀ x ∈ put l v cmp, x ∈ l ∨ x = v := by
  unfold put
  have hb : (binarySearchFunc l v cmp).2 = true → (binarySearchFunc l v cmp).1 < l.length := by
    unfold binarySearchFunc
    dsimp only [Id.run, bind, pure]
    intro h
    simp only [Bool.and_eq_true, decide_eq_true_eq] at h
    exact h.1
  generalize binarySearchFunc l v cmp = r at hb
  obtain ⟨i, found⟩ := r
  cases found
  · simp only [Bool.false_eq_true, ↓reduceIte]
    refine ⟨by simp, fun x hx => ?_⟩
    rcases List.mem_append.mp hx with hx | hx
    · exact Or.inl (List.mem_of_mem_take hx)
    · rcases List.mem_cons.mp hx with hx | hx
      · exact Or.inr hx
      · exact Or.inl (List.mem_of_mem_drop hx)
  · simp only [↓reduceIte]
    have hi := hb rfl
    refine ⟨List.mem_iff_getElem.mpr ⟨i, by simpa using hi, by simp⟩, fun x hx => ?_⟩
    rcases List.mem_or_eq_of_mem_set hx with hx | hx
    · exact Or.inl hx
    · exact Or.inr hx

theorem countP_set_add {α : Type} [Inhabited α] (p : α → Bool) :
    ∀ (l : List α) (j : Nat) (v : α), j < l.length →
      (l.set j v).countP p + (if p (l.getD j default) = true then 1 else 0) = l.countP p + (if p v = true then 1 else 0)
  | [], _, _, h => by simp at h
  | x :: xs, 0, v, _ => by
    simp only [List.set_cons_zero, List.countP_cons, List.getD_cons_zero]
    omega
  | x :: xs, j + 1, v, h => by
    simp only [List.set_cons_succ, List.countP_cons, List.getD_cons_succ]
    have := countP_set_add p xs j v (by simpa using h)
    omega

/-- Putting a value of `p` into a list that holds none leaves exactly one. -/
theorem countP_put {α : Type} [Inhabited α] (p : α → Bool) (l : List α) (v : α) (cmp : α → α → Ordering)
    (h0 : l.countP p = 0) (hv : p v = true) : (put l v cmp).countP p = 1 := by
  unfold put
  have hb : (binarySearchFunc l v cmp).2 = true → (binarySearchFunc l v cmp).1 < l.length := by
    unfold binarySearchFunc
    dsimp only [Id.run, bind, pure]
    intro h
    simp only [Bool.and_eq_true, decide_eq_true_eq] at h
    exact h.1
  generalize binarySearchFunc l v cmp = r at hb
  obtain ⟨i, found⟩ := r
  cases found
  · simp only [Bool.false_eq_true, ↓reduceIte, List.countP_append, List.countP_cons, hv]
    have h1 := (List.take_sublist i l).countP_le (p := p)
    have h2 := (List.drop_sublist i l).countP_le (p := p)
    omega
  · simp only [↓reduceIte]
    have hi := hb rfl
    have hg : p (l.getD i default) = false := by
      have hm : l.getD i default ∈ l := by
        rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hi]
        exact List.getElem_mem hi
      simpa using List.countP_eq_zero.mp h0 _ hm
    have h := countP_set_add p l i v hi
    rw [hg, hv, h0] at h
    simpa using h

/-- `waitAgent` in parts: after the moot of the task's waits, an `await_agent` and its `open`, and one waiter of
the task added, holding the start's fresh mark. -/
theorem waitAgent_parts (st : Stepping) (t : Task) (step : LineStep) (start : Owe) (since : Core.Time) :
    ∃ (aw op : Effect) (w : AgentWaiter) (cmp : AgentWaiter → AgentWaiter → Ordering),
      (waitAgent st t step start since).effects =
        (Workflow.mootAgentTask st t.id Core.EntrySuperseded).effects ++ [aw, op] ∧
      (waitAgent st t step start since).s.agentWaiters =
        put (Workflow.mootAgentTask st t.id Core.EntrySuperseded).s.agentWaiters w cmp ∧
      aw.kind = EffectAwaitAgent ∧ aw.owe.fresh = start.fresh ∧ aw.owe.task = t.id ∧ op.kind = EffectOpen ∧
      w.task = t.id ∧ w.episode = aw.id ∧ w.start.fresh = start.fresh ∧
      (waitAgent st t step start since).s.owner = (Workflow.mootAgentTask st t.id Core.EntrySuperseded).s.owner ∧
      (waitAgent st t step start since).s.rerunFreshAfter =
        (Workflow.mootAgentTask st t.id Core.EntrySuperseded).s.rerunFreshAfter ∧
      (waitAgent st t step start since).s.childrenWait =
        (Workflow.mootAgentTask st t.id Core.EntrySuperseded).s.childrenWait := by
  unfold waitAgent
  simp only [Id.run_pure]
  generalize Workflow.mootAgentTask st t.id Core.EntrySuperseded = X
  dsimp only [emit]
  apply Exists.intro; apply Exists.intro; apply Exists.intro; apply Exists.intro
  refine ⟨?eq, ?ws, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_⟩
  case eq => simp only [List.append_assoc, List.cons_append, List.nil_append]; rfl
  case ws => rfl
  all_goals rfl

theorem waitAgent_out (n : Notice) (st : Stepping) (t : Task) (step : LineStep) (start : Owe) (since : Core.Time)
    (hfr : start.fresh = false) : EnterOut n t.id st (waitAgent st t step start since) := by
  obtain ⟨⟨m, e, p⟩, o, r, w, -⟩ :=
    Grows.mootAgentTask (quiet_moot n) (Grows.refl (EnterQuiet n) st) t.id Core.EntrySuperseded
  obtain ⟨aw, op, x, cmp, he, hw, hak, haf, -, hok, hxt, hxe, hxf, ho, hr, -⟩ := waitAgent_parts st t step start since
  refine ⟨⟨m ++ [aw, op], by rw [he, e, List.append_assoc], fun f hf => ?_, fun f hf hk => ?_, fun f hf hk => ?_⟩,
    ho.trans o, hr.trans r, fun y hy => ?_⟩
  · rcases List.mem_append.mp hf with hf | hf
    · exact (p f hf).1
    · simp only [List.mem_cons, List.not_mem_nil, or_false] at hf
      rcases hf with rfl | rfl
      · exact ⟨fun _ => haf.trans hfr, fun h => absurd (hak.symm.trans h) (by decide)⟩
      · exact (quiet_open n _ hok).1
  · rcases List.mem_append.mp hf with hf | hf
    · exact absurd hk (p f hf).2.1
    · simp only [List.mem_cons, List.not_mem_nil, or_false] at hf
      rcases hf with rfl | rfl
      · intro hno
        rw [hw]
        refine countP_put _ _ _ _ (List.countP_eq_zero.mpr fun y hy => ?_) (by simp [hxe])
        simpa using hno y (w y hy)
      · exact absurd (hok.symm.trans hk) (by decide)
  · rcases List.mem_append.mp hf with hf | hf
    · exact absurd hk (p f hf).2.2
    · simp only [List.mem_cons, List.not_mem_nil, or_false] at hf
      rcases hf with rfl | rfl
      · exact absurd (hak.symm.trans hk) (by decide)
      · exact absurd (hok.symm.trans hk) (by decide)
  · rw [hw] at hy
    rcases (mem_put _ _ _).2 y hy with hy | rfl
    · exact Or.inl (w y hy)
    · exact Or.inr ⟨hxt, hxf.trans hfr⟩

theorem holdsStart_out (n : Notice) (st : Stepping) (t : Task) (mb : Bool) (c : Handoff) :
    ((holdsStart st t mb c n).1 = false ∧ Grows (EnterQuiet n) st (holdsStart st t mb c n).2) ∨
      ((holdsStart st t mb c n).1 = true ∧ EnterOut n t.id st (holdsStart st t mb c n).2) := by
  unfold holdsStart
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run]
  split
  · exact Or.inr ⟨rfl, (Grows.holdRetro (Grows.refl _ _) _ _ _).out⟩
  · split
    · exact Or.inr ⟨rfl, awaitChildren_out n st _ t mb c⟩
    · split
      · exact Or.inl ⟨rfl, (Grows.refl _ _).same rfl rfl rfl rfl rfl⟩
      · exact Or.inl ⟨rfl, Grows.refl _ _⟩

/-- What `enter` leaves for the rule, where the task at `t`'s index has `t`'s key. -/
theorem enter_out (n : Notice) (st : Stepping) (t : Task) (mb : Bool) (c : Handoff) (reason : String)
    (hk : key t = key (st.s.tasks.getD (taskIndex st.s.tasks t.id).1 default)) :
    EnterOut n t.id st (enter st t mb c reason n) := by
  have hf := holdsStart_frame (forgetRunningAgent st t.id) t mb c n (by rw [forgetRunningAgent_tasks]; exact hk)
  rw [forgetRunningAgent_tasks] at hf
  have hg := (Grows.refl (EnterQuiet n) st).forget t.id
  have hs := holdsStart_out n (forgetRunningAgent st t.id) t mb c
  unfold enter
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run]
  generalize holdsStart (forgetRunningAgent st t.id) t mb c n = p at hf hs ⊢
  obtain ⟨holds, st2⟩ := p
  dsimp only at hf hs ⊢
  rcases hs with ⟨rfl, hs⟩ | ⟨rfl, hs⟩
  · have hg2 := hg.trans hs
    have hi : taskIndex st2.s.tasks t.id = taskIndex st.s.tasks t.id := hf.taskIndex t.id
    have hid : (st2.s.tasks.getD (taskIndex st2.s.tasks t.id).1 default).id = t.id :=
      congrArg Prod.fst (show key (st2.s.tasks.getD (taskIndex st2.s.tasks t.id).1 default) = key t by
        rw [hi, hf.key_eq, hk])
    simp only [Bool.false_eq_true, ↓reduceIte]
    generalize st2.s.tasks.getD (taskIndex st2.s.tasks t.id).1 default = u at hid ⊢
    have hu : ∀ X, EnterOut n u.id st X → EnterOut n t.id st X := fun X h => hid ▸ h
    split
    · refine Grows.out ?_
      grows_peel n
    · split
      · split
        all_goals
          refine hu _ (EnterOut.tellEnded (EnterOut.of_grows ?_ (waitAgent_out n _ u _ _ _ rfl)))
          grows_peel n
      · exact (Grows.enterReady hg2 u _ _ mb c reason false default).out
  · simp only [↓reduceIte]
    exact (EnterOut.of_grows hg hs).rememberHeld t.id

/-! ## The mark of the rerun's start -/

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

/-- The condition of `oweFreshFrom`'s loop. -/
def startFrom (n : Nat) (id : String) (i : Nat) (e : Effect) : Bool :=
  decide (i ≥ n) && (e.kind == EffectOweTask || e.kind == EffectAwaitAgent || e.kind == EffectAwaitChildren) &&
    e.owe.task == id

theorem startFrom_eq (n : Nat) (id : String) (i : Nat) (e : Effect) :
    startFrom n id i e = (decide (i ≥ n) && isStart id e) := by
  simp only [startFrom, isStart, Bool.and_assoc]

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

theorem lastFrom_low {α : Type} (q : Nat → α → Bool) :
    ∀ (pre A : List α) (i : Nat) (acc : Option Nat), (∀ j x, pre[j]? = some x → q (i + j) x = false) →
      lastFrom q (pre ++ A) i acc = lastFrom q A (i + pre.length) acc
  | [], A, i, acc, _ => by simp
  | x :: pre, A, i, acc, h => by
    have hx : q i x = false := by simpa using h 0 x rfl
    simp only [List.cons_append, lastFrom, hx, Bool.false_eq_true, ↓reduceIte]
    rw [lastFrom_low q pre A (i + 1) acc (fun j y hy => by
      have := h (j + 1) y (by simpa using hy)
      rwa [show i + (j + 1) = i + 1 + j by omega] at this)]
    simp only [List.length_cons]
    rw [show i + 1 + pre.length = i + (pre.length + 1) by omega]

theorem lastFrom_none {α : Type} (q : Nat → α → Bool) :
    ∀ (A : List α) (i : Nat) (acc : Option Nat), (∀ j x, A[j]? = some x → q (i + j) x = false) →
      lastFrom q A i acc = acc
  | [], _, _, _ => rfl
  | x :: A, i, acc, h => by
    have hx : q i x = false := by simpa using h 0 x rfl
    simp only [lastFrom, hx, Bool.false_eq_true, ↓reduceIte]
    exact lastFrom_none q A (i + 1) acc (fun j y hy => by
      have := h (j + 1) y (by simpa using hy)
      rwa [show i + (j + 1) = i + 1 + j by omega] at this)

theorem lastFrom_one {α : Type} (P : α → Bool) (q : Nat → α → Bool) (n : Nat) (hq : ∀ i x, n ≤ i → q i x = P x) :
    ∀ (A : List α) (i : Nat) (acc : Option Nat), n ≤ i → A.countP P = 1 →
      ∃ j x, A[j]? = some x ∧ P x = true ∧ lastFrom q A i acc = some (i + j)
  | [], _, _, _, h => by simp at h
  | x :: A, i, acc, hi, h => by
    by_cases hx : P x = true
    · have h0 : A.countP P = 0 := by
        simp only [List.countP_cons, hx, ↓reduceIte] at h
        omega
      refine ⟨0, x, rfl, hx, ?_⟩
      simp only [lastFrom, hq i x hi, hx, ↓reduceIte]
      rw [lastFrom_none q A (i + 1) (some i) (fun j y hy => by
        rw [hq _ _ (by omega)]
        simpa using List.countP_eq_zero.mp h0 y (List.mem_of_getElem? hy))]
      rfl
    · have h1 : A.countP P = 1 := by
        simp only [List.countP_cons, hx, Bool.false_eq_true, ↓reduceIte, Nat.add_zero] at h
        exact h
      obtain ⟨j, y, hy, hP, hl⟩ := lastFrom_one P q n hq A (i + 1) (if q i x = true then some i else acc)
        (by omega) h1
      refine ⟨j + 1, y, by simpa using hy, hP, ?_⟩
      simp only [lastFrom]
      rw [hl, show i + 1 + j = i + (j + 1) by omega]

/-- `oweFreshFrom` from the end of `pre`, where the effects after it hold one start of `id`: that start is
marked. -/
theorem oweFreshFrom_one (pre A : List Effect) (id : String) (h1 : A.countP (isStart id) = 1) :
    ∃ j x, A[j]? = some x ∧ isStart id x = true ∧
      oweFreshFrom (pre ++ A) pre.length id = (pre ++ A.set j { x with owe.fresh := true },
        if x.kind == EffectAwaitAgent then some x.id else none, x.kind == EffectAwaitChildren) := by
  have hlow := lastFrom_low (startFrom pre.length id) pre A 0 none (fun j x hx => by
    have hj : j < pre.length := (List.getElem?_eq_some_iff.mp hx).1
    simp only [startFrom_eq, Nat.zero_add]
    simp [show ¬ (j ≥ pre.length) by omega])
  obtain ⟨j, x, hx, hP, hl⟩ := lastFrom_one (isStart id) (startFrom pre.length id) pre.length
    (fun i e hi => by simp [startFrom_eq, hi]) A (0 + pre.length) none (by omega) h1
  refine ⟨j, x, hx, hP, ?_⟩
  have hget : (pre ++ A).getD (0 + pre.length + j) default = x := by
    rw [List.getD_eq_getElem?_getD, List.getElem?_append_right (by omega),
      show 0 + pre.length + j - pre.length = j by omega, hx]
    rfl
  rw [oweFreshFrom_eq, hlow, hl]
  dsimp only
  rw [hget, List.set_append_right _ _ (by omega), show 0 + pre.length + j - pre.length = j by omega]

/-- One start of `id` in `A`, at `j`: every start of `id` in `A` is it. -/
theorem start_unique {A : List Effect} {id : String} {j : Nat} {x e : Effect} (h1 : A.countP (isStart id) = 1)
    (hx : A[j]? = some x) (hP : isStart id x = true) (he : e ∈ A) (hPe : isStart id e = true) : e = x := by
  rw [List.countP_eq_length_filter] at h1
  obtain ⟨y, hy⟩ := List.length_eq_one_iff.mp h1
  have hxm : x ∈ A.filter (isStart id) := List.mem_filter.mpr ⟨List.mem_of_getElem? hx, hP⟩
  have hem : e ∈ A.filter (isStart id) := List.mem_filter.mpr ⟨he, hPe⟩
  rw [hy, List.mem_singleton] at hxm hem
  rw [hxm, hem]

theorem countP_split {α : Type} (a b : α → Bool) (l : List α) :
    l.countP (fun e => a e && b e) + l.countP (fun e => a e && !b e) = l.countP a := by
  induction l with
  | nil => rfl
  | cons x xs ih =>
    simp only [List.countP_cons]
    cases a x <;> cases b x <;> simp <;> omega

theorem forIn_first {α β : Type} [Inhabited α] (p : α → Bool) (g : α → Nat → β)
    (f : α → Option β × Nat → Id (ForInStep (Option β × Nat)))
    (hf : ∀ a s, f a s = if p a = true then ForInStep.done (some (g a s.2), s.2) else ForInStep.yield (none, s.2 + 1)) :
    ∀ (xs : List α) (i : Nat), (forIn (m := Id) xs ((none : Option β), i) f) =
      match xs.findIdx? p with
      | some j => (some (g (xs.getD j default) (j + i)), j + i)
      | none => (none, xs.length + i)
  | [], i => by simp; rfl
  | x :: xs, i => by
    rw [List.forIn_cons, hf]
    by_cases hp : p x = true
    · simp [hp, List.findIdx?_cons]
      rfl
    · simp only [hp, Bool.false_eq_true, ↓reduceIte]
      show (forIn (m := Id) xs ((none : Option β), i + 1) f) = _
      rw [forIn_first p g f hf xs (i + 1)]
      simp only [List.findIdx?_cons, hp, Bool.false_eq_true, ↓reduceIte]
      cases h : xs.findIdx? p with
      | none =>
        simp only [Option.map_none, List.length_cons]
        rw [show xs.length + (i + 1) = xs.length + 1 + i by omega]
      | some j =>
        simp only [Option.map_some, List.getD_cons_succ]
        rw [show j + (i + 1) = j + 1 + i by omega]

/-- The agent waiter at `j` holds a start that begins a new session. -/
def markWaiter (st : Stepping) (j : Nat) : Stepping :=
  { st with s.agentWaiters := st.s.agentWaiters.set j { st.s.agentWaiters.getD j default with start.fresh := true } }

/-- `setAgentWaitFresh` read as a function: the first waiter of the episode, if any, holds a fresh start. -/
theorem setAgentWaitFresh_find (st : Stepping) (ep : Core.EffectID) :
    setAgentWaitFresh st ep = ((st.s.agentWaiters.findIdx? (·.episode == ep)).map (markWaiter st)).getD st := by
  unfold setAgentWaitFresh
  simp only [Id.run]
  rw [forIn_first (fun w => w.episode == ep)
    (fun w i => ({ st with s.agentWaiters := st.s.agentWaiters.set i { w with start.fresh := true } } : Stepping))]
  · cases h : st.s.agentWaiters.findIdx? (·.episode == ep) <;> rfl
  · intro a s; rfl

theorem tellsLoop_spec : ∀ (tells : List Effect) (x : Stepping),
    ∃ T, (tellsLoop tells x).effects = x.effects ++ T ∧
      (∀ p : Effect → Bool, (∀ (e : Effect) (i : Core.EffectID), p { e with id := i } = p e) →
        T.countP p = tells.countP p) ∧
      (∀ e ∈ T, ∃ f ∈ tells, ∃ i, e = { f with id := i }) ∧ (tellsLoop tells x).s.agentWaiters = x.s.agentWaiters ∧
      (tellsLoop tells x).s.childrenWait = x.s.childrenWait
  | [], x => ⟨[], by simp [tellsLoop, Id.run]; rfl, fun _ _ => rfl, fun _ h => (by cases h), rfl, rfl⟩
  | e :: rest, x => by
    obtain ⟨T, hT, hc, hk, hw, hcw⟩ := tellsLoop_spec rest (emit x e).2
    rw [tellsLoop_cons]
    refine ⟨{ e with id := x.s.lastEffect + 1 } :: T, by rw [hT]; simp [emit], fun p hp => ?_, fun f hf => ?_, hw, hcw⟩
    · simp only [List.countP_cons, hc p hp, hp]
    · rcases List.mem_cons.mp hf with rfl | hf
      · exact ⟨e, List.mem_cons_self, _, rfl⟩
      · obtain ⟨g, hg, i, hgi⟩ := hk f hf
        exact ⟨g, List.mem_cons_of_mem _ hg, i, hgi⟩

theorem tellsLoop_append : ∀ (a b : List Effect) (x : Stepping), tellsLoop (a ++ b) x = tellsLoop b (tellsLoop a x)
  | [], _, _ => rfl
  | e :: a, b, x => by rw [List.cons_append, tellsLoop_cons, tellsLoop_cons, tellsLoop_append a b]

/-- Where the tells end with `r`, the effects the loop adds end with `r`. -/
theorem last_of_loop {M : Stepping} {pre A T tells : List Effect} {r : Effect}
    (hM : M.effects = pre ++ A) (hT : (tellsLoop (tells ++ [r]) M).effects = M.effects ++ T) :
    ∃ m0 i, A ++ T = m0 ++ [{ r with id := i }] := by
  obtain ⟨T0, hT0, -⟩ := tellsLoop_spec tells M
  rw [tellsLoop_append, tellsLoop_cons] at hT
  have hl : (tellsLoop [] (emit (tellsLoop tells M) r).2).effects =
      (tellsLoop tells M).effects ++ [{ r with id := (tellsLoop tells M).s.lastEffect + 1 }] := rfl
  rw [hl, hT0, hM] at hT
  refine ⟨A ++ T0, (tellsLoop tells M).s.lastEffect + 1, ?_⟩
  have h := List.append_cancel_left (as := pre ++ A) (bs := T)
    (cs := T0 ++ [{ r with id := (tellsLoop tells M).s.lastEffect + 1 }])
    (by rw [← hT]; simp only [List.append_assoc])
  rw [h, List.append_assoc]

/-- Setting at `j` a value `q` refuses, in a list that holds at most one value of `p` (which each value of `q`
is) and a value of `q` at `j`, leaves no value of `q`. -/
theorem set_clears {α : Type} [Inhabited α] (p q : α → Bool) (l : List α) (j : Nat) (v : α) (hj : j < l.length)
    (h1 : l.countP p ≤ 1) (hqp : ∀ x, q x = true → p x = true) (hqj : q (l.getD j default) = true)
    (hqv : q v = false) : ∀ y ∈ l.set j v, q y = false := by
  have h := countP_set_add q l j v hj
  rw [hqj, hqv] at h
  have hle : l.countP q ≤ l.countP p := List.countP_mono_left (fun x _ hx => hqp x hx)
  have h0 : (l.set j v).countP q = 0 := by simp only [↓reduceIte, Bool.false_eq_true] at h; omega
  intro y hy
  simpa using List.countP_eq_zero.mp h0 y hy

/-- The agent waiters an entry leaves for an `await_agent` it adds, of an episode no waiter before had: one, of
`id`, holding no new session; and once the first of them is marked, every waiter of the episode holds one. -/
theorem waiter_marked (L L0 : List AgentWaiter) (id : String) (ep : Core.EffectID)
    (h1 : L.countP (·.episode == ep) = 1) (hno : ∀ w ∈ L0, w.episode ≠ ep)
    (hL : ∀ w ∈ L, w ∈ L0 ∨ (w.task = id ∧ w.start.fresh = false)) :
    (∃ w ∈ L, w.episode = ep) ∧ (∀ w ∈ L, w.episode = ep → w.task = id ∧ w.start.fresh = false) ∧
    ∃ j, L.findIdx? (·.episode == ep) = some j ∧
      (∃ w ∈ L.set j { L.getD j default with start.fresh := true }, w.episode = ep) ∧
      ∀ w ∈ L.set j { L.getD j default with start.fresh := true }, w.episode = ep → w.task = id ∧ w.start.fresh = true := by
  have hown : ∀ w ∈ L, w.episode = ep → w.task = id ∧ w.start.fresh = false := fun w hw he =>
    (hL w hw).resolve_left (fun h => hno w h he)
  obtain ⟨w0, hw0, he0⟩ := List.countP_pos_iff.mp (show 0 < L.countP (·.episode == ep) by omega)
  have he0' : w0.episode = ep := by simpa using he0
  cases hf : L.findIdx? (·.episode == ep) with
  | none =>
    have := List.findIdx?_eq_none_iff.mp hf w0 hw0
    simp [he0'] at this
  | some j =>
    obtain ⟨hj, hp, -⟩ := List.findIdx?_eq_some_iff_getElem.mp hf
    have hget : L.getD j default = L[j] := by rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hj]; rfl
    have hje : L[j].episode = ep := by simpa using hp
    have hjo := hown L[j] (List.getElem_mem hj) hje
    refine ⟨⟨w0, hw0, he0'⟩, hown, j, rfl, ⟨{ L.getD j default with start.fresh := true },
      List.mem_iff_getElem.mpr ⟨j, by rw [List.length_set]; exact hj, List.getElem_set_self _⟩,
      by rw [hget]; exact hje⟩, fun w hw hwe => ⟨?_, ?_⟩⟩
    · rcases List.mem_or_eq_of_mem_set hw with hw | rfl
      · exact (hown w hw hwe).1
      · rw [hget]; exact hjo.1
    · have hc := set_clears (fun x : AgentWaiter => x.episode == ep) (fun x => x.episode == ep && !x.start.fresh)
        L j { L.getD j default with start.fresh := true } hj (by omega) (fun x hx => by simp_all)
        (by rw [hget]; simp [hje, hjo.2]) (by simp) w hw
      simpa [hwe] using hc

theorem kind_of_start {id : String} {e : Effect} (h : isStart id e = true) :
    e.kind = EffectOweTask ∨ e.kind = EffectAwaitAgent ∨ e.kind = EffectAwaitChildren := by
  simp only [isStart, Bool.and_eq_true, Bool.or_eq_true, beq_iff_eq] at h
  rcases h.1 with (h | h) | h
  · exact Or.inl h
  · exact Or.inr (Or.inl h)
  · exact Or.inr (Or.inr h)

theorem quiet_kinds {e : Effect} (h : e.kind = EffectPost ∨ e.kind = EffectNotice ∨ e.kind = EffectTell) :
    e.kind ≠ EffectAwaitAgent ∧ e.kind ≠ EffectAwaitChildren := by
  rcases h with h | h | h <;> rw [h] <;> exact ⟨by decide, by decide⟩

/-! ## What an entry leaves of the other tasks -/

/-- Marking fresh the first agent wait of episode `ep`, where every wait of that episode is of `id`, keeps each wait
of another task and adds none. -/
theorem setAgentWaitFresh_others (X : Stepping) (ep : Core.EffectID) (id : String)
    (h : ∀ w ∈ X.s.agentWaiters, w.episode = ep → w.task = id) (y : AgentWaiter) (hy : y.task ≠ id) :
    y ∈ (setAgentWaitFresh X ep).s.agentWaiters ↔ y ∈ X.s.agentWaiters := by
  rw [setAgentWaitFresh_find]
  cases hf : X.s.agentWaiters.findIdx? (·.episode == ep) with
  | none => exact Iff.rfl
  | some j =>
    obtain ⟨hj, hp, -⟩ := List.findIdx?_eq_some_iff_getElem.mp hf
    have hjt : X.s.agentWaiters[j].task = id := h _ (List.getElem_mem hj) (by simpa using hp)
    have hget : X.s.agentWaiters.getD j default = X.s.agentWaiters[j] := by
      rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hj]; rfl
    show y ∈ X.s.agentWaiters.set j { X.s.agentWaiters.getD j default with start.fresh := true } ↔ _
    constructor
    · intro hm
      rcases List.mem_or_eq_of_mem_set hm with hm | rfl
      · exact hm
      · exact absurd (by rw [hget]; exact hjt) hy
    · intro hm
      rcases EnterExact.mem_set_or (v := { X.s.agentWaiters.getD j default with start.fresh := true }) hm with
        hm | ⟨_, hjy⟩
      · exact hm
      · exact absurd (hjy ▸ hjt) hy

theorem setChildrenWaitFresh_waiters (X : Stepping) (id : String) :
    (setChildrenWaitFresh X id).s.agentWaiters = X.s.agentWaiters := by
  unfold setChildrenWaitFresh; split <;> rfl

/-- Marking the wait on open children fresh for `id` keeps it, or it is `id`'s. -/
theorem setChildrenWaitFresh_cw (X : Stepping) (id : String) :
    (setChildrenWaitFresh X id).s.childrenWait = X.s.childrenWait ∨
      ((setChildrenWaitFresh X id).s.childrenWait.owner = id ∧ X.s.childrenWait.owner = id) := by
  unfold setChildrenWaitFresh
  split
  · rename_i h
    exact Or.inr ⟨beq_iff_eq.mp h, beq_iff_eq.mp h⟩
  · exact Or.inl rfl

/-- The frame on the wait on open children, through an entry `E` from `a` and a later write `M`. -/
theorem cw_frame {a E M : Stepping} {id : String}
    (hE : E.s.childrenWait = a.s.childrenWait ∨ E.s.childrenWait.owner = id ∧ a.s.childrenWait.start = "")
    (hM : M.s.childrenWait = E.s.childrenWait ∨ M.s.childrenWait.owner = id ∧ E.s.childrenWait.owner = id) :
    M.s.childrenWait = a.s.childrenWait ∨
      M.s.childrenWait.owner = id ∧ (a.s.childrenWait.owner = id ∨ a.s.childrenWait.start = "") := by
  rcases hM with hM | ⟨h1, h2⟩
  · rcases hE with hE | ⟨h1, h2⟩
    · exact Or.inl (hM.trans hE)
    · exact Or.inr ⟨by rw [hM]; exact h1, Or.inr h2⟩
  · rcases hE with hE | ⟨-, h3⟩
    · exact Or.inr ⟨h1, Or.inl (by rw [← hE]; exact h2)⟩
    · exact Or.inr ⟨h1, Or.inr h3⟩

theorem endedTail_length {n : Notice} {a b : List Effect} (ha : EndedTail n a) (hb : EndedTail n b) :
    a.length = b.length := by
  rcases ha with ⟨h1, rfl⟩ | ⟨h1, x, rfl, -⟩ <;> rcases hb with ⟨h2, rfl⟩ | ⟨h2, y, rfl, -⟩
  all_goals first | rfl | exact absurd h1 h2 | exact absurd h2 h1

theorem mootOf_kind {st : Stepping} {t : Task} {step : LineStep} {x : Effect} (h : MootOf st t step x) :
    x.kind = EffectMoot := by
  rcases h with ⟨o, -, -, -, -, hx⟩ | ⟨w, -, -, -, hx⟩ <;> rw [hx]

/-- An id minted after `n1 + n2` more ids, from a last id at or above 0 that does not wrap, is above the last id. -/
theorem id_above (L : Int64) (n1 n2 : Nat) (h0 : 0 ≤ L.toInt) (h1 : L.toInt + n1 + n2 < 2 ^ 63 - 1) :
    L.toInt < (L + Int64.ofNat n1 + Int64.ofNat n2 + 1).toInt := by
  have h := EnterExact.toInt_after L (n1 + n2) h0 (by push_cast; omega)
  rwa [Int64.ofNat_add, ← Int64.add_assoc] at h

/-- The `await_agent` a busy entry adds has an id that no agent wait of the state holds, under the state's contract
on ids. -/
theorem busyBlock_await_new (X : Stepping) (u : Task) (step : LineStep) (c : Handoff) (reason : String) (n : Notice)
    (hids : IdsBelow X) (hroom : IdsRoom X) :
    ∃ A, (EnterExact.busyBlock X u step c reason n).effects = X.effects ++ A ∧
      ∀ e ∈ A, e.kind = EffectAwaitAgent → ∀ w ∈ X.s.agentWaiters, w.episode ≠ e.id := by
  obtain ⟨ms, aa, op, tail, w, cmp, e1, e2, -, -, e5, e6, -⟩ := EnterExact.busyBlock_shape X u step c reason n
  obtain ⟨ms1, ms2, aa', op', tail', f1, f2, f3, f4, f5⟩ := EnterExact.busyBlock_id X u step c reason n
  have h := e1.symm.trans f1
  obtain ⟨h1, -⟩ := List.append_inj' h (endedTail_length e6 f2)
  obtain ⟨h2, -⟩ := List.append_inj' h1 rfl
  obtain ⟨-, h3⟩ := List.append_inj' h2 rfl
  have haa : aa = aa' := by simpa using h3
  refine ⟨ms ++ [aa] ++ [op] ++ tail, by rw [e1]; simp only [List.append_assoc], fun e he hk w hw hwe => ?_⟩
  simp only [List.mem_append, List.mem_singleton] at he
  rcases he with ((he | rfl) | rfl) | he
  · rw [mootOf_kind (e2 e he)] at hk
    exact absurd hk (by decide)
  · have hlt := id_above X.s.lastEffect ms1.length ms2.length hroom.1 (by have := hroom.2; omega)
    have hle : w.episode.toInt ≤ X.s.lastEffect.toInt := Int64.le_iff_toInt_le.mp (hids w hw)
    rw [haa, f3] at hwe
    rw [hwe] at hle
    omega
  · rw [e5.1] at hk
    exact absurd hk (by decide)
  · rcases e6 with ⟨-, rfl⟩ | ⟨-, nn, rfl, hnk, -⟩
    · cases he
    · rw [List.mem_singleton.mp he, hnk] at hk
      exact absurd hk (by decide)

/-- What entering a task at a working step leaves of the other tasks: every start it adds is the task's, no agent
wait of the state holds the episode of an `await_agent` it adds, every agent wait of another task stays as it was
and none is added, and the wait on open children is kept, or is the task's where it held no start. -/
theorem enter_frames (st : Stepping) (u : Task) (c : Handoff) (reason : String) (n : Notice) (k : Nat)
    (hkk : (taskIndex st.s.tasks u.id).1 = k) (hkl : k < st.s.tasks.length) (hget : st.s.tasks.getD k default = u)
    (ha : (stepAt u u.«at»).1.phase ≠ Accepting) (hr : (stepAt u u.«at»).1.phase ≠ Retro)
    (hm : (stepAt u u.«at»).1.phase ≠ Merging) (hids : IdsBelow st) (hroom : IdsRoom st) (A : List Effect)
    (hA : (enter st u true c reason n).effects = st.effects ++ A) :
    (∀ e ∈ A, isAnyStart e = true → e.owe.task = u.id) ∧
    (∀ e ∈ A, e.kind = EffectAwaitAgent → ∀ w ∈ st.s.agentWaiters, w.episode ≠ e.id) ∧
    (∀ x : AgentWaiter, x.task ≠ u.id → (x ∈ (enter st u true c reason n).s.agentWaiters ↔ x ∈ st.s.agentWaiters)) ∧
    ((enter st u true c reason n).s.childrenWait = st.s.childrenWait ∨
      (enter st u true c reason n).s.childrenWait.owner = u.id ∧ st.s.childrenWait.start = "") := by
  obtain ⟨hst, -, -, -, hC, hB, hR⟩ := enter_exact st u c reason n k hkk hkl hget ha hr hm
  refine ⟨fun e he hs => ?_, ?_⟩
  · have hse : isStart e.owe.task e = true := by
      simp only [isStart, beq_self_eq_true, Bool.and_true]
      exact hs
    have h := hst e.owe.task
    simp only [starts, count] at h
    rw [hA, List.countP_append] at h
    have hpos : 0 < A.countP (isStart e.owe.task) := List.countP_pos_iff.mpr ⟨e, he, hse⟩
    by_cases hne : u.id = e.owe.task
    · exact hne.symm
    · simp only [one, hne, ↓reduceIte] at h
      omega
  have hcancel : ∀ B, (enter st u true c reason n).effects = st.effects ++ B → A = B := fun B hB =>
    List.append_cancel_left (hA.symm.trans hB)
  by_cases hc : ChildrenHold st.s u n.phase
  · obtain ⟨-, hcw, -, -, hw, -, aw, nn, he, hk1, -, hk2, -, -⟩ := hC hc
    have hAe : A = [aw, nn] := hcancel _ he
    refine ⟨fun e he' hk => ?_, fun x _ => by rw [hw], Or.inr ⟨by rw [hcw], hc.2.2.2.1⟩⟩
    rw [hAe] at he'
    simp only [List.mem_cons, List.not_mem_nil, or_false] at he'
    rcases he' with rfl | rfl
    · rw [hk1] at hk; exact absurd hk (by decide)
    · rw [hk2] at hk; exact absurd hk (by decide)
  by_cases hb : Busy st.s u
  · obtain ⟨-, ms, aa, op, tail, w, he, -, -, -, -, -, -, -, -, hwt, -, -, -, -, -, -, -, -, hin, hout, hcw⟩ :=
      hB hc hb
    refine ⟨?_, fun x hx => ⟨fun h => ?_, fun h => hout x h hx⟩, Or.inl hcw⟩
    · have hch : ChildrenHold st.s u n.phase ↔ childrenHold (forgetRunningAgent st u.id) u n.phase = true := by
        rw [EnterExact.childrenHold_forget]
        exact EnterExact.childrenHold_iff st u n.phase (by omega)
      have hbusy : Busy st.s u ↔
          agentBusy (forgetRunningAgent st u.id).s u (stepAt u u.«at»).1 (stepAt u u.«at»).1.claim = true :=
        (EnterExact.busy_forget st u).symm.trans (EnterExact.busy_iff _ u)
      have hcases := EnterExact.enter_cases st u c reason n k hkk hget ha hr hm
      rw [ite_eq_right (fun h => hc (hch.2 h)), ite_eq_left (hbusy.1 hb)] at hcases
      obtain ⟨ra, hra, -, -⟩ := EnterExact.forget_eq st u.id
      rw [hra] at hcases
      obtain ⟨B, hBe, hBa⟩ := busyBlock_await_new { st with s.runningAgents := ra } u (stepAt u u.«at»).1 c reason
        n hids hroom
      rw [← hcases] at hBe
      rw [hcancel B hBe]
      exact hBa
    · rcases hin x h with rfl | ⟨hx', -⟩
      · exact absurd hwt hx
      · exact hx'
  · obtain ⟨-, ms, ot, op, tail, he, hms, hot, -, hop, htl, hw, hcw⟩ := hR hc hb
    refine ⟨fun e he' hk => ?_, fun x hx => ?_, Or.inl hcw⟩
    · rw [hcancel (ms ++ [ot, op] ++ tail) (by rw [he]; simp only [List.append_assoc])] at he'
      rcases List.mem_append.mp he' with he' | he'
      · rcases List.mem_append.mp he' with he' | he'
        · rw [mootOf_kind (hms e he')] at hk; exact absurd hk (by decide)
        · rcases List.mem_cons.mp he' with rfl | he'
          · rw [hot] at hk; exact absurd hk (by decide)
          · rw [List.mem_singleton.mp he', hop.1] at hk; exact absurd hk (by decide)
      · rcases htl with ⟨-, rfl⟩ | ⟨-, nn, rfl, hnk, -⟩
        · cases he'
        · rw [List.mem_singleton.mp he', hnk] at hk; exact absurd hk (by decide)
    · rw [hw, List.mem_filter]
      simp [hx]

/-- What a return writes from its entry on, for the rule: the entry's start marked fresh exactly where
`rerunTells` says, with every agent waiter or the wait on open children that holds it; every other effect one the
entry allows or one of the round's and the rerun's tells, those last, in order; every start of `u`; every agent wait
of another task kept, and the wait on open children kept unless it is `u`'s. -/
theorem rerun_tail (n : Notice) (st0 : Stepping) (k : Nat) (u : Task) (c : Handoff) (reason : String) (again : Bool)
    (tells : List Effect) (hkk : (taskIndex st0.s.tasks u.id).1 = k) (hk : k < st0.s.tasks.length)
    (hid : (st0.s.tasks.getD k default).id = u.id) (ha : (stepAt u u.«at»).1.phase ≠ Accepting)
    (hr : (stepAt u u.«at»).1.phase ≠ Retro) (hm : (stepAt u u.«at»).1.phase ≠ Merging) (hq : Quiet tells)
    (hib : IdsBelow st0) (hio : IdsRoom st0) :
    let E := enter { st0 with s.tasks := putTask st0.s.tasks k u } u true c reason n
    let R := rerunTells E.s u again
    let out := rerunTail E st0.effects.length u.id u again tells
    E.s.owner = st0.s.owner ∧ E.s.rerunFreshAfter = st0.s.rerunFreshAfter ∧
    (∀ x : AgentWaiter, x.task ≠ u.id → (x ∈ out.s.agentWaiters ↔ x ∈ st0.s.agentWaiters)) ∧
    (out.s.childrenWait = st0.s.childrenWait ∨
      out.s.childrenWait.owner = u.id ∧ (st0.s.childrenWait.owner = u.id ∨ st0.s.childrenWait.start = "")) ∧
    ∃ m, out.effects = st0.effects ++ m ∧
      m.countP (freshStart u.id) = (if R.1 = true then 1 else 0) ∧
      m.countP (staleStart u.id) = (if R.1 = true then 0 else 1) ∧
      (∀ p : Effect → Bool, (∀ e : Effect, p { e with owe.fresh := true } = p e) →
        (∀ (e : Effect) (i : Core.EffectID), p { e with id := i } = p e) → (∀ e, EnterEffect n e → p e = false) →
        m.countP p = (tells ++ R.2).countP p) ∧
      (∀ e ∈ m, EnterEffect n e ∨ isStart u.id e = true ∨ ∃ f ∈ tells ++ R.2, ∃ i, e = { f with id := i }) ∧
      (∀ e ∈ m, isAnyStart e = true → e.owe.task = u.id) ∧
      (∀ r, R.2 = [r] → ∃ m0 i, m = m0 ++ [{ r with id := i }]) ∧
      (∀ e ∈ m, e.kind = EffectAwaitAgent → e.owe.task = u.id →
        (∃ w ∈ out.s.agentWaiters, w.episode = e.id) ∧
        ∀ w ∈ out.s.agentWaiters, w.episode = e.id → w.task = u.id ∧ w.start.fresh = R.1) ∧
      (∀ e ∈ m, e.kind = EffectAwaitChildren → e.owe.task = u.id →
        out.s.childrenWait.owner = u.id ∧ out.s.childrenWait.fresh = R.1) := by
  intro E R out
  let st1 : Stepping := { st0 with s.tasks := putTask st0.s.tasks k u }
  have hids : st1.s.tasks.map (·.id) = st0.s.tasks.map (·.id) := ids_put hid
  have hidx : (taskIndex st1.s.tasks u.id).1 = k := by rw [taskIndex_of_ids _ hids, hkk]
  have hget : st1.s.tasks.getD k default = u := putTask_getD_same hk
  have hkey : key u = key (st1.s.tasks.getD (taskIndex st1.s.tasks u.id).1 default) := by rw [hidx, hget]
  obtain ⟨⟨A, hA, hAe, hAw, hAc⟩, hEo, hEr, hEw⟩ := enter_out n st1 u true c reason hkey
  have hkl1 : k < st1.s.tasks.length := by
    show k < (putTask st0.s.tasks k u).length
    simp only [putTask, List.length_set]
    exact hk
  obtain ⟨hFs, hFa, hFw, hFc⟩ := enter_frames st1 u c reason n k hidx hkl1 hget ha hr hm hib hio A hA
  have hst := starts_enter_exact u.id st1 u true c reason n hkey ha hr hm
  have hA1 : A.countP (isStart u.id) = 1 := by
    simp only [starts, count] at hst
    rw [show (enter st1 u true c reason n).effects = st1.effects ++ A from hA, List.countP_append] at hst
    simp only [one, ite_true] at hst
    omega
  have hAf : ∀ e ∈ A, isStart u.id e = true → e.owe.fresh = false := fun e he hs => (hAe e he).1 (kind_of_start hs)
  have hRq : Quiet (tells ++ R.2) := fun e he => by
    rcases List.mem_append.mp he with he | he
    · exact hq e he
    · exact rerunTells_quiet E.s u again e he
  let M := if R.1 = true then markFresh E st0.effects.length u.id else E
  have hout : out = tellsLoop (tells ++ R.2) M := rfl
  obtain ⟨T, hT, hTc, hTk, hTw, hTcw⟩ := tellsLoop_spec (tells ++ R.2) M
  have hTnot : ∀ e ∈ T, e.kind ≠ EffectAwaitAgent ∧ e.kind ≠ EffectAwaitChildren ∧ isStart u.id e = false := by
    intro e he
    obtain ⟨f, hf, i, rfl⟩ := hTk e he
    obtain ⟨h1, h2⟩ := quiet_kinds (hRq f hf)
    refine ⟨h1, h2, ?_⟩
    show isStart u.id f = false
    cases hs : isStart u.id f
    · rfl
    · rcases kind_of_start hs with h | h | h
      · rcases hRq f hf with h' | h' | h' <;> rw [h] at h' <;> exact absurd h' (by decide)
      · exact absurd h h1
      · exact absurd h h2
  have hTany : ∀ e ∈ T, isAnyStart e = false := by
    intro e he
    obtain ⟨f, hf, i, rfl⟩ := hTk e he
    show isAnyStart f = false
    rcases hRq f hf with h | h | h <;>
      simp (config := { decide := true }) [isAnyStart, h, EffectPost, EffectNotice, EffectTell, EffectOweTask,
        EffectAwaitAgent, EffectAwaitChildren]
  have hEA : E.effects = st0.effects ++ A := hA
  have hwo : out.s.agentWaiters = M.s.agentWaiters := by rw [hout, hTw]
  have hco : out.s.childrenWait = M.s.childrenWait := by rw [hout, hTcw]
  have hAp : ∀ p : Effect → Bool, (∀ e, EnterEffect n e → p e = false) → A.countP p = 0 :=
    fun p hp => List.countP_eq_zero.mpr fun e he => by simp [hp e (hAe e he)]
  have hAfr : A.countP (freshStart u.id) = 0 := List.countP_eq_zero.mpr fun e he => by
    simp only [freshStart, Bool.and_eq_true, not_and]
    intro hs
    simp [hAf e he hs]
  have hAst : A.countP (staleStart u.id) = 1 := by
    have h := countP_split (isStart u.id) (fun e => e.owe.fresh) A
    change A.countP (freshStart u.id) + A.countP (staleStart u.id) = A.countP (isStart u.id) at h
    omega
  have hTfr : T.countP (freshStart u.id) = 0 := List.countP_eq_zero.mpr fun e he => by
    simp [freshStart, (hTnot e he).2.2]
  have hTst : T.countP (staleStart u.id) = 0 := List.countP_eq_zero.mpr fun e he => by
    simp [staleStart, (hTnot e he).2.2]
  have hstart : ∀ e : Effect, e.kind = EffectAwaitAgent ∨ e.kind = EffectAwaitChildren → e.owe.task = u.id →
      isStart u.id e = true := fun e hk ht => by
    rcases hk with hk | hk <;> simp [isStart, hk, ht]
  refine ⟨hEo, hEr, ?_⟩
  by_cases hF : R.1 = true
  · obtain ⟨j, x, hx, hP, hof⟩ := oweFreshFrom_one st0.effects A u.id hA1
    have hjA : j < A.length := (List.getElem?_eq_some_iff.mp hx).1
    have hxA : x ∈ A := List.mem_of_getElem? hx
    have hxf : x.owe.fresh = false := hAf x hxA hP
    let v : Effect := { x with owe.fresh := true }
    have hM : M = markFresh E st0.effects.length u.id := by simp only [M, hF, ↓reduceIte]
    let E1 : Stepping := { E with effects := st0.effects ++ A.set j v }
    let E2 : Stepping := if x.kind == EffectAwaitAgent then setAgentWaitFresh E1 x.id else E1
    have hmark : markFresh E st0.effects.length u.id =
        if x.kind == EffectAwaitChildren then setChildrenWaitFresh E2 u.id else E2 := by
      unfold markFresh
      rw [hEA, hof]
      dsimp only
      cases h1 : (x.kind == EffectAwaitAgent) <;>
        simp only [h1, ↓reduceIte, Bool.false_eq_true, E2, E1, v]
    have hE2 : E2.effects = st0.effects ++ A.set j v ∧ E2.s.childrenWait = E.s.childrenWait := by
      simp only [E2]
      split
      · obtain ⟨ws, hws⟩ := setAgentWaitFresh_eq E1 x.id
        rw [hws]; exact ⟨rfl, rfl⟩
      · exact ⟨rfl, rfl⟩
    have hMe : M.effects = st0.effects ++ A.set j v := by
      rw [hM, hmark]
      split
      · unfold setChildrenWaitFresh; split <;> exact hE2.1
      · exact hE2.1
    -- a start of `u` among the marked effects is the one marked
    have hone : ∀ e ∈ A.set j v, isStart u.id e = true → e.id = x.id ∧ e.kind = x.kind := by
      intro e he hs
      rcases List.mem_or_eq_of_mem_set he with he | rfl
      · rw [start_unique hA1 hx hP he hs]; exact ⟨rfl, rfl⟩
      · exact ⟨rfl, rfl⟩
    have hxt : x.owe.task = u.id := by
      simp only [isStart, Bool.and_eq_true, beq_iff_eq] at hP
      exact hP.2
    refine ⟨fun y hy => ?_, ?_, A.set j v ++ T, by rw [hout, hT, hMe, List.append_assoc], ?_, ?_,
      fun p hp hi hn => ?_, ?_, ?_, ?_, ?_, ?_⟩
    · have h2 : y ∈ E2.s.agentWaiters ↔ y ∈ E.s.agentWaiters := by
        simp only [E2]
        split
        · rename_i hxk
          have hxa : x.kind = EffectAwaitAgent := beq_iff_eq.mp hxk
          refine setAgentWaitFresh_others E1 x.id u.id (fun w hw hwe => ?_) y hy
          by_cases hwt : w.task = u.id
          · exact hwt
          · exact absurd hwe (hFa x hxA hxa w ((hFw w hwt).mp hw))
        · exact Iff.rfl
      have h3 : y ∈ M.s.agentWaiters ↔ y ∈ E2.s.agentWaiters := by
        rw [hM, hmark]
        split
        · rw [setChildrenWaitFresh_waiters]
        · exact Iff.rfl
      rw [hwo]
      exact h3.trans (h2.trans (hFw y hy))
    · have hcM : M.s.childrenWait = E.s.childrenWait ∨
          M.s.childrenWait.owner = u.id ∧ E.s.childrenWait.owner = u.id := by
        rw [hM, hmark]
        split
        · rcases setChildrenWaitFresh_cw E2 u.id with h | h
          · exact Or.inl (h.trans hE2.2)
          · exact Or.inr ⟨h.1, by rw [← hE2.2]; exact h.2⟩
        · exact Or.inl hE2.2
      rw [hco]
      exact cw_frame hFc hcM
    · have h := countP_set_add (freshStart u.id) A j v hjA
      have hgx : A.getD j default = x := by rw [List.getD_eq_getElem?_getD, hx]; rfl
      have h1 : freshStart u.id x = false := by simp [freshStart, hxf]
      have h2 : freshStart u.id v = true := by
        show (isStart u.id x && true) = true
        rw [hP]; rfl
      rw [hgx, h1, h2] at h
      simp only [Bool.false_eq_true, ↓reduceIte, Nat.add_zero] at h
      rw [List.countP_append, hTfr, hF]
      simp only [↓reduceIte]
      omega
    · have h := countP_set_add (staleStart u.id) A j v hjA
      have hgx : A.getD j default = x := by rw [List.getD_eq_getElem?_getD, hx]; rfl
      have h1 : staleStart u.id x = true := by simp [staleStart, hxf, hP]
      have h2 : staleStart u.id v = false := by
        show (isStart u.id x && !true) = false
        simp
      rw [hgx, h1, h2] at h
      simp only [Bool.false_eq_true, ↓reduceIte, Nat.add_zero] at h
      rw [List.countP_append, hTst, hF]
      simp only [↓reduceIte]
      omega
    · rw [List.countP_append, countP_set_same p A j v (by
        rw [List.getD_eq_getElem?_getD, hx]; exact hp x), hAp p hn, hTc p hi]
      simp
    · intro e he
      rcases List.mem_append.mp he with he | he
      · rcases List.mem_or_eq_of_mem_set he with he | rfl
        · exact Or.inl (hAe e he)
        · exact Or.inr (Or.inl hP)
      · exact Or.inr (Or.inr (hTk e he))
    · intro e he hs
      rcases List.mem_append.mp he with he | he
      · rcases List.mem_or_eq_of_mem_set he with he | rfl
        · exact hFs e he hs
        · exact hxt
      · rw [hTany e he] at hs; cases hs
    · intro r hR2
      exact last_of_loop hMe (by rw [← hR2]; exact hT)
    · intro e he hk ht
      rcases List.mem_append.mp he with he | he
      · obtain ⟨hid', hkd⟩ := hone e he (hstart e (Or.inl hk) ht)
        have hxa : x.kind = EffectAwaitAgent := hkd ▸ hk
        have hno := hFa x hxA hxa
        have hMw : M = setAgentWaitFresh E1 x.id := by
          rw [hM, hmark]
          simp only [hxa, E2, beq_self_eq_true, ↓reduceIte]
          simp (config := { decide := true }) [EffectAwaitAgent, EffectAwaitChildren]
        rw [hid']
        obtain ⟨-, -, j', hjf, hex, hall⟩ := waiter_marked E.s.agentWaiters st0.s.agentWaiters u.id x.id
          (hAw x hxA hxa hno) hno hEw
        have hout_w : out.s.agentWaiters =
            E.s.agentWaiters.set j' { E.s.agentWaiters.getD j' default with start.fresh := true } := by
          rw [hout, hTw, hMw, setAgentWaitFresh_find]
          show (((E.s.agentWaiters.findIdx? (·.episode == x.id)).map (markWaiter E1)).getD E1).s.agentWaiters = _
          rw [hjf]
          rfl
        rw [hout_w, hF]
        exact ⟨hex, hall⟩
      · exact absurd hk (hTnot e he).1
    · intro e he hk ht
      rcases List.mem_append.mp he with he | he
      · obtain ⟨-, hkd⟩ := hone e he (hstart e (Or.inr hk) ht)
        have hxc : x.kind = EffectAwaitChildren := hkd ▸ hk
        have hMc : M = setChildrenWaitFresh E1 u.id := by
          rw [hM, hmark]
          simp only [hxc, E2, beq_self_eq_true, ↓reduceIte]
          simp (config := { decide := true }) [EffectAwaitAgent, EffectAwaitChildren]
        obtain ⟨hco, hcf⟩ := hAc x hxA hxc
        have hcw : out.s.childrenWait = M.s.childrenWait := by rw [hout, hTcw]
        rw [hcw, hMc]
        unfold setChildrenWaitFresh
        have hown : (E1.s.childrenWait.owner == u.id) = true := beq_iff_eq.mpr hco
        simp only [hown, ↓reduceIte]
        exact ⟨hco, hF.symm⟩
      · exact absurd hk (hTnot e he).2.1
  · have hF' : R.1 = false := by simpa using hF
    have hME : M = E := by simp only [M, hF', Bool.false_eq_true, ↓reduceIte]
    have hMe : M.effects = st0.effects ++ A := by rw [hME, hEA]
    refine ⟨fun y hy => ?_, ?_, A ++ T, by rw [hout, hT, hMe, List.append_assoc], ?_, ?_, fun p hp hi hn => ?_, ?_,
      ?_, ?_, ?_, ?_⟩
    · rw [hwo, hME]
      exact hFw y hy
    · rw [hco, hME]
      exact cw_frame hFc (Or.inl rfl)
    · rw [List.countP_append, hAfr, hTfr, hF']; rfl
    · rw [List.countP_append, hAst, hTst, hF']; rfl
    · rw [List.countP_append, hAp p hn, hTc p hi]
      simp
    · intro e he
      rcases List.mem_append.mp he with he | he
      · exact Or.inl (hAe e he)
      · exact Or.inr (Or.inr (hTk e he))
    · intro e he hs
      rcases List.mem_append.mp he with he | he
      · exact hFs e he hs
      · rw [hTany e he] at hs; cases hs
    · intro r hR2
      exact last_of_loop hMe (by rw [← hR2]; exact hT)
    · intro e he hk ht
      rcases List.mem_append.mp he with he | he
      · have hout_w : out.s.agentWaiters = E.s.agentWaiters := by rw [hout, hTw, hME]
        have hno := hFa e he hk
        obtain ⟨hex, hall, -⟩ := waiter_marked E.s.agentWaiters st0.s.agentWaiters u.id e.id (hAw e he hk hno) hno hEw
        rw [hout_w, hF']
        exact ⟨hex, hall⟩
      · exact absurd hk (hTnot e he).1
    · intro e he hk _
      rcases List.mem_append.mp he with he | he
      · have hcw : out.s.childrenWait = E.s.childrenWait := by rw [hout, hTcw, hME]
        rw [hcw, hF']
        exact hAc e he hk
      · exact absurd hk (hTnot e he).2.1

/-! ## The count of runs again an entry leaves -/

theorem putTask_getD (l : List Task) (k j : Nat) (u : Task) :
    (putTask l k u).getD j default = if j = k ∧ k < l.length then u else l.getD j default := by
  unfold putTask
  by_cases hj : j = k
  · subst hj
    by_cases hk : j < l.length
    · simp [List.getD_eq_getElem?_getD, hk]
    · simp [hk, List.set_eq_of_length_le (Nat.le_of_not_lt hk)]
  · simp [hj, List.getD_eq_getElem?_getD, List.getElem?_set_ne (Ne.symm hj)]

/-- Writing at `k` a task with the count of the task there keeps every task's count. -/
theorem reruns_put_same (l : List Task) (k : Nat) (u : Task) (hu : u.reruns = (l.getD k default).reruns) (j : Nat) :
    ((putTask l k u).getD j default).reruns = (l.getD j default).reruns := by
  rw [putTask_getD]
  split
  · rename_i h; rw [h.1]; exact hu
  · rfl

/-- Writing a task with `t`'s count leaves each task's count as it was or `t`'s. -/
theorem reruns_put_of (l : List Task) (k : Nat) (u t : Task) (hu : u.reruns = t.reruns) (j : Nat) :
    ((putTask l k u).getD j default).reruns = (l.getD j default).reruns ∨
      ((putTask l k u).getD j default).reruns = t.reruns := by
  rw [putTask_getD]
  split
  · exact Or.inr hu
  · exact Or.inl rfl

theorem or_of_eq {α : Type} {a b c d : α} (h : a = b) (h1 : b = c ∨ b = d) : a = c ∨ a = d := h ▸ h1

theorem holdsStart_reruns (st : Stepping) (t : Task) (mb : Bool) (c : Handoff) (n : Notice) (j : Nat) :
    ((holdsStart st t mb c n).2.s.tasks.getD j default).reruns = (st.s.tasks.getD j default).reruns ∨
      ((holdsStart st t mb c n).2.s.tasks.getD j default).reruns = t.reruns := by
  unfold holdsStart
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run]
  split
  · unfold holdRetro
    simp only [Id.run_bind, Id.run_pure, id_pure, id_run]
    tasks_kept
    all_goals exact reruns_put_of _ _ _ t (by rfl) j
  · split
    · unfold awaitChildren
      simp only [Id.run_bind, Id.run_pure, id_pure, id_run, id_bind]
      tasks_kept
      all_goals exact reruns_put_of _ _ _ t (by rfl) j
    · split
      · dsimp only
        exact reruns_put_of _ _ _ t (by rfl) j
      · exact Or.inl rfl

theorem enterReady_reruns (st : Stepping) (t : Task) (step : LineStep) (claim : String) (mb : Bool) (c : Handoff)
    (reason : String) (ended : Notice) (fromAgent : Bool) (failed : FailedInput)
    (hr : t.reruns = (st.s.tasks.getD (taskIndex st.s.tasks t.id).1 default).reruns) (j : Nat) :
    ((enterReady st t step claim mb c reason ended fromAgent failed).s.tasks.getD j default).reruns =
      (st.s.tasks.getD j default).reruns := by
  unfold enterReady
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run, id_bind, ite_s_tasks, ite_id_s_tasks, ite_self, emit_tasks,
    tellEnded_tasks, owe_tasks, rememberRunningAgent_tasks, mootOwed_tasks, mootAgentTask_tasks, takeMerge_tasks]
  repeat' split
  all_goals first | rfl | exact reruns_put_same _ _ _ (by exact hr) j

/-- Entering `t` leaves each task's count of runs again as it was or `t`'s. -/
theorem enter_reruns (st : Stepping) (t : Task) (mb : Bool) (c : Handoff) (reason : String) (n : Notice) (j : Nat) :
    ((enter st t mb c reason n).s.tasks.getD j default).reruns = (st.s.tasks.getD j default).reruns ∨
      ((enter st t mb c reason n).s.tasks.getD j default).reruns = t.reruns := by
  have h1 := holdsStart_reruns (forgetRunningAgent st t.id) t mb c n j
  rw [forgetRunningAgent_tasks] at h1
  unfold enter
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run]
  generalize holdsStart (forgetRunningAgent st t.id) t mb c n = p at h1 ⊢
  obtain ⟨holds, st2⟩ := p
  dsimp only at h1 ⊢
  have hu : (st2.s.tasks.getD (taskIndex st2.s.tasks t.id).1 default).reruns =
      (st2.s.tasks.getD (taskIndex st2.s.tasks (st2.s.tasks.getD (taskIndex st2.s.tasks t.id).1 default).id).1
        default).reruns := by rw [taskIndex_getD_self]
  refine or_of_eq ?_ h1
  split
  · rw [rememberHeldRetroAgent_tasks]
  · split
    · simp only [tellEnded_tasks]
    · split
      · split
        all_goals
          simp only [tellEnded_tasks, waitAgent_tasks, mootOwed_tasks]
          exact reruns_put_same _ _ _ (by exact hu) j
      · exact enterReady_reruns _ _ _ _ _ _ _ _ _ _ hu j

/-! ## What an entry keeps of the state: its issue -/

theorem tellEnded_issue (st : Stepping) (n : Notice) : (tellEnded st n).s.issue = st.s.issue := by
  unfold tellEnded
  split <;> rfl

theorem mootOwed_issue (st : Stepping) (m : Owed → Bool) (by_ : Core.Withdrawal) :
    (mootOwed st m by_).s.issue = st.s.issue := by
  unfold mootOwed
  simp only [Id.run_bind]
  split
  all_goals
    exact forIn_inv (β := Stepping × List Owed) _ _ _ (fun p => p.1.s.issue = st.s.issue) rfl
      (fun o p hp => by split <;> exact hp)

theorem mootAgentTask_issue (st : Stepping) (task : String) (by_ : Core.Withdrawal) :
    (mootAgentTask st task by_).s.issue = st.s.issue := by
  unfold mootAgentTask
  simp only [Id.run_bind, Id.run_pure]
  refine forIn_inv (β := Stepping × Nat) _ _ _ (fun p => p.1.s.issue = st.s.issue) rfl ?_
  intro _ p hp
  split
  · exact hp
  · split
    · exact hp
    · exact hp

theorem forgetRunningAgent_issue (st : Stepping) (task : String) :
    (forgetRunningAgent st task).s.issue = st.s.issue := by
  unfold forgetRunningAgent
  split
  · rfl
  · dsimp only
    split <;> rfl

theorem rememberRunningAgent_issue (st : Stepping) (t : Task) (step : LineStep) (claim : String) :
    (rememberRunningAgent st t step claim).s.issue = st.s.issue := by
  unfold rememberRunningAgent
  split <;> rfl

theorem rememberHeldRetroAgent_issue (st : Stepping) (task : String) :
    (rememberHeldRetroAgent st task).s.issue = st.s.issue := by
  unfold rememberHeldRetroAgent
  simp only [Id.run_bind, Id.run_pure]
  repeat' split
  all_goals first | rfl | exact rememberRunningAgent_issue _ _ _ _

theorem emit_issue (st : Stepping) (e : Effect) : (emit st e).2.s.issue = st.s.issue := rfl

theorem owe_issue (st : Stepping) (kind : EffectKind) (o : Owe) : (owe st kind o).s.issue = st.s.issue := rfl

theorem ite_s_issue {c : Prop} [Decidable c] (a b : Stepping) :
    (if c then a else b).s.issue = if c then a.s.issue else b.s.issue := by
  split <;> rfl

theorem ite_id_s_issue {c : Prop} [Decidable c] (a b : Id Stepping) :
    (Stepping.s (@ite (Id Stepping) c _ a b)).issue = if c then (Stepping.s a).issue else (Stepping.s b).issue := by
  split <;> rfl

/-- Rewrites a goal's `.s.issue` through every function above, splitting each `if` it meets on the way. -/
macro "issue_kept" : tactic =>
  `(tactic| (repeat' (first
    | simp only [emit_issue, owe_issue, tellEnded_issue, mootOwed_issue, mootAgentTask_issue,
        forgetRunningAgent_issue, rememberRunningAgent_issue, rememberHeldRetroAgent_issue, ite_s_issue,
        ite_id_s_issue, ite_self, id_pure, id_run, id_bind]
    | split)))

theorem takeMerge_issue (st : Stepping) (t : Task) (step : LineStep) (claim : String) (ended : Notice) :
    (takeMerge st t step claim ended).s.issue = st.s.issue := by
  unfold takeMerge
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run, id_bind]
  issue_kept

theorem waitAgent_issue (st : Stepping) (t : Task) (step : LineStep) (start : Owe) (since : Core.Time) :
    (waitAgent st t step start since).s.issue = st.s.issue := by
  unfold waitAgent
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run]
  issue_kept

theorem holdsStart_issue (st : Stepping) (t : Task) (mb : Bool) (c : Handoff) (n : Notice) :
    (holdsStart st t mb c n).2.s.issue = st.s.issue := by
  unfold holdsStart holdRetro awaitChildren
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run, id_bind]
  issue_kept

theorem enterReady_issue (st : Stepping) (t : Task) (step : LineStep) (claim : String) (mb : Bool) (c : Handoff)
    (reason : String) (ended : Notice) (fromAgent : Bool) (failed : FailedInput) :
    (enterReady st t step claim mb c reason ended fromAgent failed).s.issue = st.s.issue := by
  unfold enterReady
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run, id_bind]
  repeat' (first | simp only [takeMerge_issue] | issue_kept)

theorem enter_issue (st : Stepping) (t : Task) (mb : Bool) (c : Handoff) (reason : String) (n : Notice) :
    (enter st t mb c reason n).s.issue = st.s.issue := by
  have h1 := holdsStart_issue (forgetRunningAgent st t.id) t mb c n
  rw [forgetRunningAgent_issue] at h1
  unfold enter
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run]
  generalize holdsStart (forgetRunningAgent st t.id) t mb c n = p at h1 ⊢
  obtain ⟨holds, st2⟩ := p
  dsimp only at h1 ⊢
  rw [← h1]
  repeat' (first
    | simp only [waitAgent_issue, enterReady_issue, tellEnded_issue, mootOwed_issue, rememberHeldRetroAgent_issue,
        id_pure, id_run, id_bind]
    | split)

/-! ## Row 4 of the copy -/

theorem countRound_reruns (s : State) (t : Task) (pr : PullRequest) (p : Int64) :
    (countRound s t pr p).1.reruns = t.reruns := by
  unfold countRound
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run, id_bind]
  repeat' split
  all_goals rfl

theorem countRound_isCap (s : State) (t : Task) (pr : PullRequest) (p : Int64) :
    ∀ e ∈ (countRound s t pr p).2, isCap e = true := by
  by_cases h : openMergeForHead pr = false ∧ (s.roundCap > 0 && t.rounds + 1 - t.conflictRounds >= s.roundCap) = true
  · rw [countRound_tells_exact s t pr p h.1 h.2]
    exact capTells_cap s t p
  · rw [countRound_tells_none s t pr p (by
      cases h1 : openMergeForHead pr <;>
        cases h2 : (s.roundCap > 0 && t.rounds + 1 - t.conflictRounds >= s.roundCap) <;> simp_all)]
    intro e he
    cases he

theorem cap_not_rerun {e : Effect} (h : isCap e = true) : isRerunNotice e = false := by
  simp only [isCap, Bool.or_eq_true, Bool.and_eq_true, beq_iff_eq] at h
  rcases h with (h | h) | ⟨h1, h2⟩
  · simp [isRerunNotice, isNoticeOf, h, EffectPost, EffectNotice]
  · simp [isRerunNotice, isNoticeOf, h, EffectTell, EffectNotice]
  · simp [isRerunNotice, isNoticeOf, h2, NoticePullRequestBlocked, NoticeRerunFresh, NoticeRerunController]

theorem enter_not_rerun {n : Notice} (hf : n.kind ≠ NoticeRerunFresh) (hc : n.kind ≠ NoticeRerunController)
    {e : Effect} (h : EnterEffect n e) : isRerunNotice e = false := by
  by_cases hk : e.kind = EffectNotice
  · rcases h.2 hk with h | h | h
    · simp [isRerunNotice, isNoticeOf, h, hf, hc]
    · simp [isRerunNotice, isNoticeOf, h, NoticeAwaitingChildren, NoticeRerunFresh, NoticeRerunController]
    · simp [isRerunNotice, isNoticeOf, h, NoticeRetroHeld, NoticeRerunFresh, NoticeRerunController]
  · simp [isRerunNotice, isNoticeOf, hk]

theorem two_ne (h : Int64) (hp : 0 < h) : h ≠ 2 * h := by
  intro he
  have h2 : (2 : Int64) * h = h + h := by
    rw [show (2 : Int64) = 1 + 1 from rfl, Int64.add_mul, Int64.one_mul]
  rw [h2] at he
  have : h = 0 := by
    have := congrArg (· - h) he
    simp at this
    exact this.symm
  subst this
  exact absurd hp (by decide)

/-- `rerunTells` read as row 4's words: the run again starts fresh where the count reaches a positive limit; the
owner is told there unless the owner works the step; the controller is told at twice the limit where the owner does
not work the step, and at the limit where the owner works it; each tell is the whole notice the copy writes, and
there is at most one. -/
theorem rerunTells_spec (s : State) (t : Task) (again : Bool) :
    ((rerunTells s t again).1 = true ↔ 0 < s.rerunFreshAfter ∧ again = true ∧ t.reruns = s.rerunFreshAfter) ∧
    (rerunTells s t again).2.countP (isNoticeOf NoticeRerunFresh) =
      (if 0 < s.rerunFreshAfter ∧ again = true ∧ t.reruns = s.rerunFreshAfter ∧
          ¬ (stepAt t t.«at»).1.owner = true then 1 else 0) ∧
    (rerunTells s t again).2.countP (isNoticeOf NoticeRerunController) =
      (if 0 < s.rerunFreshAfter ∧ again = true ∧ ((t.reruns = 2 * s.rerunFreshAfter ∧
          ¬ (stepAt t t.«at»).1.owner = true) ∨
          (t.reruns = s.rerunFreshAfter ∧ (stepAt t t.«at»).1.owner = true)) then 1 else 0) ∧
    (∀ e ∈ (rerunTells s t again).2, isRerunNotice e = true ∧ again = true ∧
      (isNoticeOf NoticeRerunFresh e = true →
        e = { (default : Effect) with
          kind := EffectNotice
          notice := { (default : Notice) with
            to := s.owner, kind := NoticeRerunFresh, task := t.id, place := t.«at»
            role := (stepAt t t.«at»).1.role
            why := rerunFreshWords s.issue t.id t.«at» (stepAt t t.«at»).1.role t.reruns } }) ∧
      (isNoticeOf NoticeRerunController e = true →
        e = { (default : Effect) with
          kind := EffectNotice
          notice := { (default : Notice) with
            to := "", kind := NoticeRerunController, task := t.id, place := t.«at»
            role := (stepAt t t.«at»).1.role
            why := if t.reruns = s.rerunFreshAfter then
                rerunFreshWords s.issue t.id t.«at» (stepAt t t.«at»).1.role t.reruns
              else rerunControllerWords s.issue t.id t.«at» (stepAt t t.«at»).1.role t.reruns } })) ∧
    ((rerunTells s t again).2 = [] ∨ ∃ r, (rerunTells s t again).2 = [r]) := by
  unfold rerunTells
  dsimp only
  cases again with
  | false => simp
  | true =>
    by_cases hp : 0 < s.rerunFreshAfter
    · have hle : ¬ s.rerunFreshAfter ≤ 0 := Int64.not_le.mpr hp
      have h3 : ¬ s.rerunFreshAfter = 2 * s.rerunFreshAfter := two_ne _ hp
      have h4 : ¬ 2 * s.rerunFreshAfter = s.rerunFreshAfter := fun h => h3 h.symm
      by_cases h1 : t.reruns = s.rerunFreshAfter
      · cases ho : (stepAt t t.«at»).1.owner <;>
          simp [hle, hp, h1, h3, ho, isNoticeOf, isRerunNotice, NoticeRerunFresh, NoticeRerunController]
      · by_cases h2 : t.reruns = 2 * s.rerunFreshAfter
        · cases ho : (stepAt t t.«at»).1.owner <;>
            simp [hle, hp, h1, h2, h4, ho, isNoticeOf, isRerunNotice, NoticeRerunFresh, NoticeRerunController]
        · simp [hle, hp, h1, h2]
    · have hle : s.rerunFreshAfter ≤ 0 := Int64.not_lt.mp hp
      simp [hle, hp]

theorem ite_iff {p q : Prop} [Decidable p] [Decidable q] (h : p ↔ q) (a b : Nat) :
    (if p then a else b) = (if q then a else b) := by
  by_cases hp : p
  · simp [hp, h.mp hp]
  · have hq : ¬ q := fun hq => hp (h.mpr hq)
    simp [hp, hq]

/-! ## Where the work goes back -/

theorem attestedInputs_none (s : State) (t : Task) (p : Int64) (h : (stepAt t p).1.attests = false) :
    attestedInputs s t p = [] := by
  unfold attestedInputs
  cases hs : stepAt t p
  simp_all

/-- Where the work goes back, the failure is no defect. -/
theorem defect_none (s : State) (T : Task) (rt : Int64) (h : WorkReturns s T rt) : (defectOf s T rt).2 = false := by
  rcases h with h | h | ⟨h1, h2⟩
  · rw [defectOf_implements rt h]
  · unfold defectOf
    cases hs : stepAt T T.«at»
    simp_all
  · unfold defectOf
    cases hs : stepAt T T.«at»
    simp only [id_pure, id_run, id_bind] at *
    split <;> simp_all

/-- Where the work goes back, no attested input goes back in its place. -/
theorem returnAttested_none (st : Stepping) (ti : Nat) (c : Handoff) (round : Bool) (rt : Int64)
    (h : WorkReturns st.s (st.s.tasks.getD ti default) rt) : returnAttested st ti c round = (false, st) := by
  have h1 : implements (st.s.tasks.getD ti default) = true ∨
      attestedInputs st.s (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at» = [] := by
    rcases h with h | h | ⟨h, -⟩
    · exact Or.inl h
    · exact Or.inr (attestedInputs_none _ _ _ h)
    · exact Or.inr h
  rcases h1 with h1 | h1
  · exact returnAttested_implements c round h1
  · unfold returnAttested
    simp only [id_pure, id_run, h1, List.length_nil, beq_self_eq_true, Bool.or_true, ↓reduceIte]

/-- `returnWork` past a failure that is no defect and returns no input, with a place to return to: `returnWork_eq`,
reading only whether the failure is a defect. -/
theorem returnWork_eq' (st : Stepping) (ti : Nat) (rt : Int64) (c : Handoff) (reason : String) (round : Bool)
    (ended : Notice) (worked : StepRecord)
    (hdef : (defectOf st.s (st.s.tasks.getD ti default) rt).2 = false)
    (hret : returnAttested st ti c round = (false, st))
    (hne : (returnPlace (st.s.tasks.getD ti default) rt).1 ≠ 0) :
    returnWork st ti rt c reason round ended worked =
      let T := st.s.tasks.getD ti default
      let P := returnPlace T rt
      let T2 := { T with wait := "", «at» := P.1, pass := T.pass + 1,
                         reruns := if (P.1 == T.«at») = true then T.reruns + 1 else 0 }
      let ct := if (round || P.2) = true then countRound st.s T2 st.s.pullRequest T.«at» else (T2, [])
      tailOf st ti ct.1 ct.2 (P.1 == T.«at») c reason ended
        { worked with result := ResultFailed, returnedTo := P.1 } := by
  have hne' : ((returnPlace (st.s.tasks.getD ti default) rt).1 == 0) = false := by simpa using hne
  simp only [← tailCode_eq]
  unfold returnWork tailCode
  generalize defectOf st.s (st.s.tasks.getD ti default) rt = d at hdef
  obtain ⟨why, isD⟩ := d
  simp only at hdef
  subst hdef
  simp only [hret, hne', id_pure, id_run, id_bind, Bool.false_eq_true, ↓reduceIte]
  split <;> rfl

theorem rerun_rule : RerunRule returnWork := by
  intro st ti rt c reason round ended worked hti hfirst hpath hok hN hsteps hw hwrt hef hec hib hio
  simp only []
  have hdef := defect_none st.s (st.s.tasks.getD ti default) rt hpath
  have hret := returnAttested_none st ti c round rt hpath
  generalize hTdef : st.s.tasks.getD ti default = T at hok hN hsteps hw hwrt hfirst
  obtain ⟨hspec, hne, -, -, -⟩ := returnPlace_spec T rt hok hN
  have heq := returnWork_eq' st ti rt c reason round ended worked hdef hret (by rw [hTdef]; exact hne)
  rw [hTdef] at heq
  let P := returnPlace T rt
  let T2 : Task := { T with wait := "", «at» := P.1, pass := T.pass + 1,
                            reruns := if (P.1 == T.«at») = true then T.reruns + 1 else 0 }
  let ct := if (round || P.2) = true then countRound st.s T2 st.s.pullRequest T.«at» else (T2, [])
  let w : StepRecord := { worked with result := ResultFailed, returnedTo := P.1 }
  let E := enter { st with s.tasks := putTask st.s.tasks ti ct.1 } ct.1 true c reason ended
  let L := rerunTail E st.effects.length ct.1.id ct.1 (P.1 == T.«at») ct.2
  let endE : Effect := { (default : Effect) with kind := EffectEndStep, step := w }
  let ee : Effect := { endE with id := L.s.lastEffect + 1 }
  have hout : returnWork st ti rt c reason round ended worked = (emit L endE).2 := heq
  rw [hout]
  have hct : ct.1.id = T.id ∧ ct.1.«at» = P.1 ∧ ct.1.reruns = T2.reruns ∧ ct.1.line = T.line ∧ Quiet ct.2 ∧
      ∀ e ∈ ct.2, isCap e = true := by
    by_cases hc : (round || P.2) = true
    · have hk := countRound_key st.s T2 st.s.pullRequest T.«at»
      have hct : ct = countRound st.s T2 st.s.pullRequest T.«at» := by simp only [ct, hc, ↓reduceIte]
      rw [hct]
      exact ⟨hk.1, hk.2.1, countRound_reruns _ _ _ _, hk.2.2.2.2, countRound_tells _ _ _ _, countRound_isCap _ _ _ _⟩
    · have hct : ct = (T2, []) := by simp only [ct, hc, Bool.false_eq_true, ↓reduceIte]
      rw [hct]
      exact ⟨rfl, rfl, rfl, rfl, by simp [Quiet], by intro e he; cases he⟩
  obtain ⟨hcid, hcat, hcrr, hcline, hq, hqc⟩ := hct
  have hwd : Working T P.1 := working_dest T rt P.1 hsteps hN hw hwrt hspec
  have hs : stepAt ct.1 ct.1.«at» = stepAt T P.1 := by rw [hcat, stepAt_congr hcline]
  have hkk : (taskIndex st.s.tasks ct.1.id).1 = ti := by rw [hcid]; exact hfirst
  have hid : (st.s.tasks.getD ti default).id = ct.1.id := by rw [hTdef, hcid]
  obtain ⟨hEo, hEr, hWf, hCf, m, hm, hfr, hstl, hcnt, hmem, hany, hlast, hwait, hchild⟩ :=
    rerun_tail ended st ti ct.1 c reason (P.1 == T.«at») ct.2 hkk hti hid (by rw [hs]; exact hwd.1)
      (by rw [hs]; exact hwd.2.1) (by rw [hs]; exact hwd.2.2) hq hib hio
  obtain ⟨hkey, -⟩ := tailOf_spec st ti ct.1 ct.2 (P.1 == T.«at») c reason ended w hti hid hkk
  have hat : ((emit L endE).2.s.tasks.getD ti default).«at» = P.1 :=
    (congrArg (fun k => k.2.1) hkey).trans hcat
  have hrr : ((emit L endE).2.s.tasks.getD ti default).reruns = ct.1.reruns := by
    rw [emit_tasks, rerunTail_tasks]
    rcases enter_reruns { st with s.tasks := putTask st.s.tasks ti ct.1 } ct.1 true c reason ended ti with h | h
    · rw [h]; exact congrArg Task.reruns (putTask_getD_same hti)
    · exact h
  have hag : ((emit L endE).2.s.tasks.getD ti default).«at» = T.«at» ↔ (P.1 == T.«at») = true := by
    rw [hat, beq_iff_eq]
  have hagain : (P.1 == T.«at») = true → ct.1.reruns = T.reruns + 1 ∧
      (stepAt ct.1 ct.1.«at»).1.owner = (stepAt T T.«at»).1.owner := fun hA =>
    ⟨by rw [hcrr]; simp only [T2, hA, ↓reduceIte], by rw [hs, beq_iff_eq.mp hA]⟩
  obtain ⟨hR1, hRf, hRc, hRe, hR0⟩ := rerunTells_spec E.s ct.1 (P.1 == T.«at»)
  rw [hEr] at hR1 hRf hRc
  have hRq : Quiet (ct.2 ++ (rerunTells E.s ct.1 (P.1 == T.«at»)).2) := fun e he => by
    rcases List.mem_append.mp he with he | he
    · exact hq e he
    · exact rerunTells_quiet E.s ct.1 _ e he
  have hfresh : (rerunTells E.s ct.1 (P.1 == T.«at»)).1 = true ↔ (0 < st.s.rerunFreshAfter ∧
      ((emit L endE).2.s.tasks.getD ti default).«at» = T.«at» ∧ T.reruns + 1 = st.s.rerunFreshAfter) := by
    rw [hR1, hag]
    constructor
    · rintro ⟨h0, h1, h2⟩; exact ⟨h0, h1, by rw [← (hagain h1).1]; exact h2⟩
    · rintro ⟨h0, h1, h2⟩; exact ⟨h0, h1, by rw [(hagain h1).1]; exact h2⟩
  have heff : (emit L endE).2.effects = st.effects ++ (m ++ [ee]) := by
    show L.effects ++ [ee] = _
    rw [hm, List.append_assoc]
  have heeR : isRerunNotice ee = false := by simp [isRerunNotice, isNoticeOf, ee, endE, EffectEndStep, EffectNotice]
  have heeS : isAnyStart ee = false := by
    simp [isAnyStart, ee, endE, EffectEndStep, EffectOweTask, EffectAwaitAgent, EffectAwaitChildren]
  have hRN : ∀ k, (k = NoticeRerunFresh ∨ k = NoticeRerunController) → ∀ e, isNoticeOf k e = true →
      isRerunNotice e = true := by
    rintro k (rfl | rfl) e h <;> simp [isRerunNotice, h]
  have hcntN : ∀ k, (k = NoticeRerunFresh ∨ k = NoticeRerunController) →
      (m ++ [ee]).countP (isNoticeOf k) = (rerunTells E.s ct.1 (P.1 == T.«at»)).2.countP (isNoticeOf k) := by
    intro k hk
    have hee : [ee].countP (isNoticeOf k) = 0 := by
      simp only [List.countP_singleton]
      cases h : isNoticeOf k ee
      · rfl
      · rw [hRN k hk ee h] at heeR; cases heeR
    have h0 : ct.2.countP (isNoticeOf k) = 0 := List.countP_eq_zero.mpr fun e he h => by
      have := cap_not_rerun (hqc e he); rw [hRN k hk e h] at this; cases this
    rw [List.countP_append, hee, Nat.add_zero, hcnt (isNoticeOf k) (fun _ => rfl) (fun _ _ => rfl) (fun e he => by
      cases h : isNoticeOf k e
      · rfl
      · have := enter_not_rerun hef hec he; rw [hRN k hk e h] at this; cases this), List.countP_append, h0,
      Nat.zero_add]
  -- what a notice of row 4's kinds among the effects added is
  have hnotice : ∀ e ∈ m ++ [ee], isRerunNotice e = true →
      ∃ f ∈ (rerunTells E.s ct.1 (P.1 == T.«at»)).2, ∃ i, e = { f with id := i } := by
    intro e he hr
    rcases List.mem_append.mp he with he | he
    · rcases hmem e he with h | h | ⟨f, hf, i, rfl⟩
      · rw [enter_not_rerun hef hec h] at hr; cases hr
      · exfalso
        rcases kind_of_start h with hk | hk | hk <;>
          simp [isRerunNotice, isNoticeOf, hk, EffectOweTask, EffectAwaitAgent, EffectAwaitChildren, EffectNotice] at hr
      · rcases List.mem_append.mp hf with hf | hf
        · have := cap_not_rerun (hqc f hf)
          change isRerunNotice f = true at hr
          rw [this] at hr; cases hr
        · exact ⟨f, hf, i, rfl⟩
    · rw [List.mem_singleton.mp he, heeR] at hr; cases hr
  refine ⟨fun ha => ?_, fun ha => ?_, fun j hj => ?_, fun y hy => hWf y (by rw [hcid]; exact hy), ?_, m ++ [ee], heff,
    ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_⟩
  · rw [hrr, hcrr]; simp only [T2, hag.mp ha, ↓reduceIte]
  · rw [hrr, hcrr]
    have h : (P.1 == T.«at») = false := by
      cases h : (P.1 == T.«at»)
      · rfl
      · exact absurd (hag.mpr h) ha
    simp only [T2, h, Bool.false_eq_true, ↓reduceIte]
  · have hids : (putTask st.s.tasks ti ct.1).map (·.id) = st.s.tasks.map (·.id) := ids_put hid
    have hidx : (taskIndex (putTask st.s.tasks ti ct.1) ct.1.id).1 = ti := by rw [taskIndex_of_ids _ hids, hkk]
    have hf := enter_frame { st with s.tasks := putTask st.s.tasks ti ct.1 } ct.1 true c reason ended (by
      show key ct.1 = key ((putTask st.s.tasks ti ct.1).getD (taskIndex (putTask st.s.tasks ti ct.1) ct.1.id).1 default)
      rw [hidx, putTask_getD_same hti])
    change Frame (taskIndex (putTask st.s.tasks ti ct.1) ct.1.id).1 (putTask st.s.tasks ti ct.1) E.s.tasks at hf
    rw [hidx] at hf
    rw [emit_tasks, rerunTail_tasks, hf.2.1 j hj, putTask_getD]
    simp [hj]
  · rw [← hcid]
    exact hCf
  · have hee : [ee].countP (freshStart T.id) = 0 := by
      simp [freshStart, isStart, ee, endE, EffectEndStep, EffectOweTask, EffectAwaitAgent, EffectAwaitChildren]
    rw [List.countP_append, hee, Nat.add_zero, ← hcid, hfr]
    exact ite_iff hfresh 1 0
  · have hee : [ee].countP (staleStart T.id) = 0 := by
      simp [staleStart, isStart, ee, endE, EffectEndStep, EffectOweTask, EffectAwaitAgent, EffectAwaitChildren]
    rw [List.countP_append, hee, Nat.add_zero, ← hcid, hstl]
    exact ite_iff hfresh 0 1
  · intro e he hs
    rcases List.mem_append.mp he with he | he
    · rw [← hcid]; exact hany e he hs
    · rw [List.mem_singleton.mp he, heeS] at hs; cases hs
  · intro e he hs hk
    have he' : e ∈ m := by
      rcases List.mem_append.mp he with he | he
      · exact he
      · rw [List.mem_singleton.mp he] at hk
        exact absurd hk (by simp [ee, endE, EffectEndStep, EffectAwaitAgent])
    have ht : e.owe.task = ct.1.id := by
      rw [hcid]; simp only [isStart, Bool.and_eq_true, beq_iff_eq] at hs; exact hs.2
    obtain ⟨hex, hall⟩ := hwait e he' hk ht
    refine ⟨hex, fun x hx hxe => ?_⟩
    obtain ⟨h1, h2⟩ := hall x hx hxe
    exact ⟨hcid ▸ h1, by rw [h2]; exact hfresh⟩
  · intro e he hs hk
    have he' : e ∈ m := by
      rcases List.mem_append.mp he with he | he
      · exact he
      · rw [List.mem_singleton.mp he] at hk
        exact absurd hk (by simp [ee, endE, EffectEndStep, EffectAwaitChildren])
    have ht : e.owe.task = ct.1.id := by
      rw [hcid]; simp only [isStart, Bool.and_eq_true, beq_iff_eq] at hs; exact hs.2
    obtain ⟨h1, h2⟩ := hchild e he' hk ht
    have h2' : (emit L endE).2.s.childrenWait.fresh = (rerunTells E.s ct.1 (P.1 == T.«at»)).1 := h2
    exact ⟨hcid ▸ h1, by rw [h2']; exact hfresh⟩
  · rw [hcntN _ (Or.inl rfl), hRf]
    refine ite_iff ⟨fun ⟨h0, h1, h2, h3⟩ => ?_, fun ⟨⟨h0, h1, h2⟩, h3⟩ => ?_⟩ 1 0
    · obtain ⟨hr1, ho⟩ := hagain h1
      exact ⟨⟨h0, hag.mpr h1, by rw [← hr1]; exact h2⟩, by rw [← ho]; exact h3⟩
    · have h1' := hag.mp h1
      obtain ⟨hr1, ho⟩ := hagain h1'
      exact ⟨h0, h1', by rw [hr1]; exact h2, by rw [ho]; exact h3⟩
  · intro e he hn
    obtain ⟨f, hf, i, rfl⟩ := hnotice e he (hRN _ (Or.inl rfl) e hn)
    obtain ⟨-, hA, hff, -⟩ := hRe f hf
    have hPT : P.1 = T.«at» := beq_iff_eq.mp hA
    have hs' : stepAt ct.1 ct.1.«at» = stepAt T T.«at» := hs.trans (by rw [hPT])
    have hEi : E.s.issue = st.s.issue := enter_issue _ _ _ _ _ _
    rw [hff hn, hs', hEo, hEi, hcid, hcat, hPT, (hagain hA).1]
    all_goals rfl
  · rw [hcntN _ (Or.inr rfl), hRc]
    refine ite_iff ⟨fun ⟨h0, h1, h2⟩ => ?_, fun ⟨h0, h1, h2⟩ => ?_⟩ 1 0
    · obtain ⟨hr1, ho⟩ := hagain h1
      refine ⟨h0, hag.mpr h1, ?_⟩
      rw [← hr1, ← ho]; exact h2
    · have h1' := hag.mp h1
      obtain ⟨hr1, ho⟩ := hagain h1'
      refine ⟨h0, h1', ?_⟩
      rw [hr1, ho]; exact h2
  · intro e he hn
    obtain ⟨f, hf, i, rfl⟩ := hnotice e he (hRN _ (Or.inr rfl) e hn)
    obtain ⟨-, hA, -, hfc⟩ := hRe f hf
    have hPT : P.1 = T.«at» := beq_iff_eq.mp hA
    have hs' : stepAt ct.1 ct.1.«at» = stepAt T T.«at» := hs.trans (by rw [hPT])
    have hEi : E.s.issue = st.s.issue := enter_issue _ _ _ _ _ _
    rw [hfc hn, hs', hEi, hEr, hcid, hcat, hPT, (hagain hA).1]
    all_goals rfl
  · intro e he hr
    have hcntR : m.countP isRerunNotice = (rerunTells E.s ct.1 (P.1 == T.«at»)).2.countP isRerunNotice := by
      rw [hcnt isRerunNotice (fun _ => rfl) (fun _ _ => rfl) (fun e he => enter_not_rerun hef hec he),
        List.countP_append, List.countP_eq_zero.mpr (fun e he h => by rw [cap_not_rerun (hqc e he)] at h; cases h),
        Nat.zero_add]
    have he' : e ∈ m := by
      rcases List.mem_append.mp he with he | he
      · exact he
      · rw [List.mem_singleton.mp he, heeR] at hr; cases hr
    have hpos : 0 < m.countP isRerunNotice := List.countP_pos_iff.mpr ⟨e, he', hr⟩
    rcases hR0 with hl | ⟨r, hl⟩
    · rw [hl, List.countP_nil] at hcntR
      omega
    · obtain ⟨m0, i, hm0⟩ := hlast r hl
      have hr1 : isRerunNotice r = true := (hRe r (by rw [hl]; exact List.mem_singleton_self r)).1
      rw [hl, hm0, List.countP_append] at hcntR
      have hr' : isRerunNotice { r with id := i } = true := hr1
      simp only [List.countP_singleton, hr1, hr', ↓reduceIte] at hcntR
      have h0 : m0.countP isRerunNotice = 0 := by omega
      rw [hm0] at he'
      rcases List.mem_append.mp he' with he' | he'
      · exact absurd (List.countP_pos_iff.mpr ⟨e, he', hr⟩) (by omega)
      · refine ⟨m0, ee, ?_, rfl⟩
        rw [hm0, List.mem_singleton.mp he']
        simp

/-- info: 'Workflow.Rows.Rerun.rerun_rule' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms rerun_rule

/-! ## The fresh mark through the later forms of a held start -/

/-- `waitAgent` keeps the mark of the start it holds (`start.fresh`, which the runner's `await_agent` hands back
from an `owe_task`): the one start it adds is an `await_agent` of the task with that mark, the agent waiter of its
episode holds the same mark, and where no waiter before had that episode, every waiter of it does. -/
theorem waitAgent_keeps_fresh (st : Stepping) (t : Task) (step : LineStep) (start : Owe) (since : Core.Time) :
    let out := waitAgent st t step start since
    ∃ m, out.effects = st.effects ++ m ∧ m.countP isAnyStart = 1 ∧
      ∀ e ∈ m, isAnyStart e = true → e.kind = EffectAwaitAgent ∧ e.owe.task = t.id ∧ e.owe.fresh = start.fresh ∧
        (∃ w ∈ out.s.agentWaiters, w.episode = e.id ∧ w.task = t.id ∧ w.start.fresh = start.fresh) ∧
        ((∀ w ∈ st.s.agentWaiters, w.episode ≠ e.id) →
          ∀ w ∈ out.s.agentWaiters, w.episode = e.id → w.task = t.id ∧ w.start.fresh = start.fresh) := by
  intro out
  obtain ⟨⟨m, e, p⟩, -, -, w, -⟩ :=
    Grows.mootAgentTask (P := fun f => f.kind = EffectMoot) (fun _ h => h) (Grows.refl _ st) t.id
      Core.EntrySuperseded
  obtain ⟨aw, op, x, cmp, he, hw, hak, haf, hat, hok, hxt, hxe, hxf, -, -, -⟩ :=
    waitAgent_parts st t step start since
  have hm0 : ∀ f ∈ m, isAnyStart f = false := fun f hf => by
    simp [isAnyStart, p f hf, EffectMoot, EffectOweTask, EffectAwaitAgent, EffectAwaitChildren]
  have haw : isAnyStart aw = true := by simp [isAnyStart, hak]
  have hop : isAnyStart op = false := by
    simp [isAnyStart, hok, EffectOpen, EffectOweTask, EffectAwaitAgent, EffectAwaitChildren]
  refine ⟨m ++ [aw, op], by rw [he, e, List.append_assoc], ?_, fun f hf hs => ?_⟩
  · rw [List.countP_append, List.countP_eq_zero.mpr fun f hf => by simp [hm0 f hf]]
    simp [haw, hop]
  · rcases List.mem_append.mp hf with hf | hf
    · rw [hm0 f hf] at hs; cases hs
    · simp only [List.mem_cons, List.not_mem_nil, or_false] at hf
      rcases hf with rfl | rfl
      · refine ⟨hak, hat, haf, ⟨x, hw ▸ (mem_put _ _ _).1, hxe, hxt, hxf⟩, fun hno y hy hye => ?_⟩
        have hy' : y ∈ put (mootAgentTask st t.id Core.EntrySuperseded).s.agentWaiters x cmp := hw ▸ hy
        rcases (mem_put _ _ _).2 y hy' with hy | rfl
        · exact absurd hye (hno y (w y hy))
        · exact ⟨hxt, hxf⟩
      · rw [hop] at hs; cases hs

/-- info: 'Workflow.Rows.Rerun.waitAgent_keeps_fresh' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms waitAgent_keeps_fresh

/-- An owed task. -/
def isOwe (e : Effect) : Bool := e.kind == EffectOweTask

theorem owe_holdsStart (st : Stepping) (t : Task) (mb : Bool) (c : Handoff) (n : Notice) :
    count isOwe (holdsStart st t mb c n).2 = count isOwe st := by
  unfold holdsStart holdRetro awaitChildren
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run, id_bind]
  repeat' split
  all_goals simp [count_ite, count_ite', count_emit, count_tellEnded, count_mk, isOwe, EffectNotice, EffectOweTask,
    EffectAwaitChildren]

theorem taskIndex_found' {l : List Task} {id : String} (h : (taskIndex l id).2 = true) :
    (taskIndex l id).1 < l.length ∧ (l.getD (taskIndex l id).1 default).id = id := by
  rw [taskIndex_eq] at h ⊢
  cases hi : firstIndex id (l.map (·.id)) with
  | none => simp [hi] at h
  | some k =>
    have hg := firstIndex_some_get hi
    simp only [List.getElem?_map, Option.map_eq_some_iff] at hg
    obtain ⟨u, hu, hid⟩ := hg
    simp only [Option.map_some, Option.getD_some]
    exact ⟨(List.getElem?_eq_some_iff.mp hu).1, by simp [List.getD_eq_getElem?_getD, hu, hid]⟩

/-- An agent wait that stands names a task of the state. -/
theorem waitTask_found {s : State} {w : AgentWaiter} (h : invalidAgentWait s w = "") :
    (taskIndex s.tasks w.task).2 = true := by
  unfold invalidAgentWait at h
  simp only [Id.run] at h
  cases hf : (taskIndex s.tasks w.task).2
  · simp only [hf, Bool.not_false, ↓reduceIte] at h
    split at h <;> exact absurd h (by decide)
  · rfl

/-- Marking from `pre`'s end the last start of `id`, where the effects after `pre` hold at most one start of `id`,
none of them yet fresh, and each owed task among them is of `id`: each of those owed tasks is then fresh. -/
theorem mark_owes (pre A : List Effect) (id : String) (h1 : A.countP (isStart id) ≤ 1)
    (hf : ∀ e ∈ A, isStart id e = true → e.owe.fresh = false)
    (ht : ∀ e ∈ A, e.kind = EffectOweTask → e.owe.task = id) :
    ∃ A', (oweFreshFrom (pre ++ A) pre.length id).1 = pre ++ A' ∧
      ∀ e ∈ A', e.kind = EffectOweTask → e.owe.task = id ∧ e.owe.fresh = true := by
  have hst : ∀ e ∈ A, e.kind = EffectOweTask → isStart id e = true := fun e he hk => by
    simp [isStart, hk, ht e he hk]
  rcases Nat.lt_or_ge (A.countP (isStart id)) 1 with h0 | h0
  · have h0' : A.countP (isStart id) = 0 := by omega
    have hnone : ∀ x ∈ A, isStart id x = false := fun x hx => by simpa using List.countP_eq_zero.mp h0' x hx
    refine ⟨A, ?_, fun e he hk => absurd (hst e he hk) (by rw [hnone e he]; decide)⟩
    have hlow := lastFrom_low (startFrom pre.length id) pre A 0 none (fun j x hx => by
      have hj : j < pre.length := (List.getElem?_eq_some_iff.mp hx).1
      simp only [startFrom_eq, Nat.zero_add]
      simp [show ¬ (j ≥ pre.length) by omega])
    have hn := lastFrom_none (startFrom pre.length id) A (0 + pre.length) none (fun j x hx => by
      simp [startFrom_eq, hnone x (List.mem_of_getElem? hx)])
    rw [oweFreshFrom_eq, hlow, hn]
  · obtain ⟨j, x, hx, hP, hof⟩ := oweFreshFrom_one pre A id (by omega)
    have hjA : j < A.length := (List.getElem?_eq_some_iff.mp hx).1
    have hxA : x ∈ A := List.mem_of_getElem? hx
    have hgx : A.getD j default = x := by rw [List.getD_eq_getElem?_getD, hx]; rfl
    refine ⟨A.set j { x with owe.fresh := true }, by rw [hof], fun e he hk => ?_⟩
    have hc := set_clears (isStart id) (fun e => isStart id e && !e.owe.fresh) A j { x with owe.fresh := true } hjA
      h1 (fun y hy => by simp only [Bool.and_eq_true] at hy; exact hy.1)
      (by rw [hgx]; simp [hP, hf x hxA hP]) (by simp) e he
    rcases List.mem_or_eq_of_mem_set he with he' | rfl
    · have hs := hst e he' hk
      refine ⟨ht e he' hk, ?_⟩
      simpa [hs] using hc
    · refine ⟨?_, rfl⟩
      simp only [isStart, Bool.and_eq_true, beq_iff_eq] at hP
      exact hP.2

/-- What the passes of `agentAvailable` keep: the agent waiters are some of the state's, and every `owe_task`
starts the task of a waiter of the state with that waiter's mark. -/
def FreshInv (s : State) (st : Stepping) : Prop :=
  (∀ w ∈ st.s.agentWaiters, w ∈ s.agentWaiters) ∧
    ∀ e ∈ st.effects, e.kind = EffectOweTask → ∃ w ∈ s.agentWaiters, w.task = e.owe.task ∧ e.owe.fresh = w.start.fresh

theorem FreshInv.moot {s : State} {B : Stepping} (h : FreshInv s B) (i : Nat) (by_ : Core.Withdrawal) :
    FreshInv s (mootAgentWait B i by_) := by
  refine ⟨fun w hw => h.1 w ?_, fun e he hk => h.2 e ?_ hk⟩
  · simp only [mootAgentWait, removeAgentWait, emit] at hw
    rcases List.mem_append.mp hw with hw | hw
    · exact List.mem_of_mem_take hw
    · exact List.mem_of_mem_drop hw
  · simp only [mootAgentWait, removeAgentWait, emit, List.mem_append, List.mem_singleton] at he
    rcases he with he | rfl
    · exact he
    · exact absurd hk (by simp [EffectMoot, EffectOweTask])

theorem holdsStart_waiters (st : Stepping) (t : Task) (mb : Bool) (c : Handoff) (n : Notice) :
    (holdsStart st t mb c n).2.s.agentWaiters = st.s.agentWaiters := by
  unfold holdsStart holdRetro awaitChildren
  simp only [Id.run]
  repeat' (first | split | rfl | simp only [emit, tellEnded])

theorem rememberHeldRetroAgent_parts (st : Stepping) (task : String) :
    (rememberHeldRetroAgent st task).s.agentWaiters = st.s.agentWaiters ∧
      (rememberHeldRetroAgent st task).effects = st.effects := by
  unfold rememberHeldRetroAgent rememberRunningAgent
  simp only [Id.run]
  repeat' (first | split | exact ⟨rfl, rfl⟩)

/-- One pass of `agentAvailable`'s starting loop, from the stepping `st2` that closed the wait of `w` and wrote its
task `T` back at `ti`: each `owe_task` the pass adds starts `w`'s task with `w`'s mark. -/
theorem start_pass (s : State) (B st2 : Stepping) (T : Task) (w : AgentWaiter) (ti : Nat) (step : LineStep)
    (hB : FreshInv s B) (hwin : w ∈ s.agentWaiters) (hid : T.id = w.task)
    (he2 : ∃ c : Effect, st2.effects = B.effects ++ [c] ∧ c.kind ≠ EffectOweTask)
    (hw2 : ∀ x ∈ st2.s.agentWaiters, x ∈ s.agentWaiters)
    (hti2 : (taskIndex st2.s.tasks T.id).1 = ti) (hget : st2.s.tasks.getD ti default = T) :
    FreshInv s (rememberHeldRetroAgent (holdsStart st2 T w.start.movedBack w.start.report default).2 T.id) ∧
      (w.start.fresh = true → FreshInv s
        { enterReady (holdsStart st2 T w.start.movedBack w.start.report default).2
            ((holdsStart st2 T w.start.movedBack w.start.report default).2.s.tasks.getD ti default) step w.claim
            w.start.movedBack w.start.report w.start.reason default true w.start.failed with
          effects := (oweFreshFrom
            (enterReady (holdsStart st2 T w.start.movedBack w.start.report default).2
              ((holdsStart st2 T w.start.movedBack w.start.report default).2.s.tasks.getD ti default) step w.claim
              w.start.movedBack w.start.report w.start.reason default true w.start.failed).effects
            (holdsStart st2 T w.start.movedBack w.start.report default).2.effects.length
            ((holdsStart st2 T w.start.movedBack w.start.report default).2.s.tasks.getD ti default).id).1 }) ∧
      (w.start.fresh = false → FreshInv s
        (enterReady (holdsStart st2 T w.start.movedBack w.start.report default).2
          ((holdsStart st2 T w.start.movedBack w.start.report default).2.s.tasks.getD ti default) step w.claim
          w.start.movedBack w.start.report w.start.reason default true w.start.failed)) := by
  generalize hH : holdsStart st2 T w.start.movedBack w.start.report default = H
  generalize hu : H.2.s.tasks.getD ti default = u
  generalize hE : enterReady H.2 u step w.claim w.start.movedBack w.start.report w.start.reason default true
    w.start.failed = E
  have h2 : FreshInv s st2 := by
    obtain ⟨c, hc, hck⟩ := he2
    refine ⟨hw2, fun e he hk => ?_⟩
    rw [hc] at he
    rcases List.mem_append.mp he with he | he
    · exact hB.2 e he hk
    · rw [List.mem_singleton.mp he] at hk; exact absurd hk hck
  -- the hold adds no owed task
  have hH2 : FreshInv s H.2 := by
    obtain ⟨mH, hmH⟩ : ∃ mH, H.2.effects = st2.effects ++ mH := by
      rw [← hH]
      rcases holdsStart_out default st2 T w.start.movedBack w.start.report with
        ⟨-, ⟨⟨m, hm, -⟩, -⟩⟩ | ⟨-, ⟨⟨m, hm, -⟩, -⟩⟩
      · exact ⟨m, hm⟩
      · exact ⟨m, hm⟩
    have hc : count isOwe H.2 = count isOwe st2 := by
      rw [← hH]; exact owe_holdsStart st2 T w.start.movedBack w.start.report default
    have hc' : (st2.effects ++ mH).countP isOwe = st2.effects.countP isOwe := by
      rw [← hmH]; exact hc
    rw [List.countP_append] at hc'
    have h0 : mH.countP isOwe = 0 := by omega
    refine ⟨fun x hx => h2.1 x (by rw [← hH, holdsStart_waiters] at hx; exact hx), fun e he hk => ?_⟩
    rw [hmH] at he
    rcases List.mem_append.mp he with he | he
    · exact h2.2 e he hk
    · exact absurd (List.countP_eq_zero.mp h0 e he) (by simp [isOwe, hk])
  -- the task at the waiter's index is still the waiter's task
  have huid : u.id = w.task := by
    have hf := holdsStart_frame st2 T w.start.movedBack w.start.report default (by rw [hti2, hget])
    rw [hti2, hH] at hf
    have hk := hf.key_eq ti
    rw [hget, hu] at hk
    exact (congrArg Prod.fst hk).trans hid
  obtain ⟨⟨A, hA, hAq⟩, -, -, hEw, -⟩ := Grows.enterReady (Grows.refl (EnterQuiet default) H.2) u
    step w.claim w.start.movedBack w.start.report w.start.reason true w.start.failed
  rw [hE] at hA hEw
  have hle : ∀ x, A.countP (isStart x) ≤ one u.id x := fun x => by
    have := starts_enterReady_le x H.2 u step w.claim w.start.movedBack w.start.report
      w.start.reason default true w.start.failed
    rw [hE] at this
    simp only [starts, count] at this
    rw [hA, List.countP_append] at this
    omega
  have hAt : ∀ e ∈ A, e.kind = EffectOweTask → e.owe.task = u.id := fun e he hk => by
    have hs : isStart e.owe.task e = true := by simp [isStart, hk]
    have h1 := hle e.owe.task
    have h2 : 0 < A.countP (isStart e.owe.task) := List.countP_pos_iff.mpr ⟨e, he, hs⟩
    by_cases hne : e.owe.task = u.id
    · exact hne
    · simp only [one, Ne.symm hne, ↓reduceIte] at h1
      omega
  have hAf : ∀ e ∈ A, isStart u.id e = true → e.owe.fresh = false := fun e he hs =>
    (hAq e he).1.1 (kind_of_start hs)
  refine ⟨?_, fun hfr => ?_, fun hfr => ⟨fun x hx => hH2.1 x (hEw x hx), fun e he hk => ?_⟩⟩
  · obtain ⟨hw', he'⟩ := rememberHeldRetroAgent_parts H.2 T.id
    exact ⟨fun x hx => hH2.1 x (hw' ▸ hx), fun e he hk => hH2.2 e (he' ▸ he) hk⟩
  · obtain ⟨A', hA', hA'o⟩ := mark_owes H.2.effects A u.id (by have := hle u.id; simp [one] at this; exact this)
      hAf hAt
    refine ⟨fun x hx => hH2.1 x (hEw x hx), fun e he hk => ?_⟩
    change e ∈ (oweFreshFrom E.effects H.2.effects.length u.id).1 at he
    rw [hA, hA'] at he
    rcases List.mem_append.mp he with he | he
    · exact hH2.2 e he hk
    · obtain ⟨ht, hf⟩ := hA'o e he hk
      exact ⟨w, hwin, by rw [ht, huid], by rw [hf, hfr]⟩
  · rw [hA] at he
    rcases List.mem_append.mp he with he | he
    · exact hH2.2 e he hk
    · refine ⟨w, hwin, by rw [hAt e he hk, huid], ?_⟩
      rw [hfr]
      exact (hAq e he).1.1 (Or.inl hk)

theorem waiter_of {s : State} {B : Stepping} {i : Nat} (hB : FreshInv s B)
    (hep : (B.s.agentWaiters.getD i default).episode ≠ 0) : B.s.agentWaiters.getD i default ∈ s.agentWaiters := by
  have hi : i < B.s.agentWaiters.length := Nat.lt_of_not_le fun h => hep (by
    rw [List.getD_eq_getElem?_getD, List.getElem?_eq_none h]
    rfl)
  exact hB.1 _ (by
    rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hi]
    exact List.getElem_mem hi)

theorem pass_waiters {s : State} {B : Stepping} (hB : FreshInv s B) (e : Effect) (i : Nat) :
    ∀ x ∈ (removeAgentWait (emit B e).2 i).s.agentWaiters, x ∈ s.agentWaiters := fun x hx => hB.1 x (by
  simp only [removeAgentWait, emit] at hx
  rcases List.mem_append.mp hx with hx | hx
  · exact List.mem_of_mem_take hx
  · exact List.mem_of_mem_drop hx)

theorem pass_index (B : Stepping) (e : Effect) (i ti : Nat) (T : Task) (hT : (B.s.tasks.getD ti default).id = T.id)
    (hti : (taskIndex B.s.tasks T.id).1 = ti) :
    (taskIndex (putTask (removeAgentWait (emit B e).2 i).s.tasks ti T) T.id).1 = ti := by
  show (taskIndex (putTask B.s.tasks ti T) T.id).1 = ti
  rw [taskIndex_of_ids _ (ids_put hT)]
  exact hti

theorem pass_get (B : Stepping) (e : Effect) (i ti : Nat) (T : Task) (hlt : ti < B.s.tasks.length) :
    (putTask (removeAgentWait (emit B e).2 i).s.tasks ti T).getD ti default = T :=
  putTask_getD_same (l := B.s.tasks) hlt

set_option hygiene false in
/-- A pass of `agentAvailable`'s starting loop, from `hb : FreshInv s b.1`: it skips the wait or starts it. -/
macro "start_step" : tactic => `(tactic| (
  split
  · exact hb
  · rename_i hc
    obtain ⟨hep, hinv⟩ := hpass b hb hc
    obtain ⟨hlt, hid⟩ := taskIndex_found' (waitTask_found hinv)
    have hwin := waiter_of hb hep
    split
    · dsimp only [ForInStep.val]
      exact (start_pass s b.1 _ _ _ _ default hb (by exact hwin) (by exact hid)
        (by exact ⟨_, rfl, by simp [EffectClose, EffectOweTask]⟩) (by exact pass_waiters hb _ _)
        (by exact pass_index _ _ _ _ _ rfl (congrArg (fun x => (taskIndex _ x).1) hid))
        (by exact pass_get _ _ _ _ _ hlt)).1
    · dsimp only [ForInStep.val]
      split
      all_goals rename_i b' heq
      all_goals split at heq
      all_goals cases heq
      · refine (start_pass s b.1 _ _ _ _ _ hb (by exact hwin) (by exact hid)
          (by exact ⟨_, rfl, by simp [EffectClose, EffectOweTask]⟩) (by exact pass_waiters hb _ _)
          (by exact pass_index _ _ _ _ _ rfl (congrArg (fun x => (taskIndex _ x).1) hid))
          (by exact pass_get _ _ _ _ _ hlt)).2.1 ?_
        assumption
      · refine (start_pass s b.1 _ _ _ _ _ hb (by exact hwin) (by exact hid)
          (by exact ⟨_, rfl, by simp [EffectClose, EffectOweTask]⟩) (by exact pass_waiters hb _ _)
          (by exact pass_index _ _ _ _ _ rfl (congrArg (fun x => (taskIndex _ x).1) hid))
          (by exact pass_get _ _ _ _ _ hlt)).2.2 ?_
        exact Bool.eq_false_iff.mpr ‹_›))

/-- `agentAvailable` keeps the mark of each start it takes from an agent wait: every `owe_task` it emits starts the
task of an agent waiter of the state it read and begins a new session exactly where that waiter's start does. -/
theorem agentAvailable_keeps_fresh (s : State) (at_ : Core.Time) (g : Int64) (point : Option WorkPoint) :
    ∀ e ∈ (agentAvailable s at_ g point).2, e.kind = EffectOweTask →
      ∃ w ∈ s.agentWaiters, w.task = e.owe.task ∧ e.owe.fresh = w.start.fresh := by
  have hinit : FreshInv s { s := s, effects := [], «at» := at_ } := ⟨fun _ h => h, fun e he => by cases he⟩
  have hpass : ∀ (b : Stepping × Nat), FreshInv s b.1 →
      ¬((b.1.s.agentWaiters.getD b.2 default).episode == 0 ||
          (b.1.s.agentWaiters.getD b.2 default).generation != g ||
          invalidAgentWait b.1.s (b.1.s.agentWaiters.getD b.2 default) != "" ||
          Option.any (fun p => p.episode != (b.1.s.agentWaiters.getD b.2 default).episode ||
            p.subject != agentWaitSubject b.1.s.issue (b.1.s.agentWaiters.getD b.2 default)) point ||
          !agentWaitReady b.1.s b.2) = true →
      (b.1.s.agentWaiters.getD b.2 default).episode ≠ 0 ∧
        invalidAgentWait b.1.s (b.1.s.agentWaiters.getD b.2 default) = "" := by
    intro b _ hc
    simp only [Bool.or_eq_true, beq_iff_eq, bne_iff_ne, ne_eq, Bool.not_eq_true', not_or] at hc
    exact ⟨hc.1.1.1.1, by simpa using hc.1.1.2⟩
  unfold agentAvailable
  split
  · intro e he; cases he
  · simp only [Id.run_bind, id_bind, id_pure, id_run]
    split
    · split
      · refine (forIn_inv _ _ _ (fun b : Stepping × Nat => FreshInv s b.1) hinit ?_).2
        intro _ b hb
        split
        · split
          · exact hb.moot _ _
          · exact hb
        · exact hb
      · refine (forIn_inv _ _ _ (fun b : Stepping × Nat => FreshInv s b.1) ?_ ?_).2
        · refine forIn_inv _ _ _ (fun b : Stepping × Nat => FreshInv s b.1) hinit ?_
          intro _ b hb
          split
          · split
            · exact hb.moot _ _
            · exact hb
          · exact hb
        · intro _ b hb
          start_step
    · split
      · exact hinit.2
      · refine (forIn_inv _ _ _ (fun b : Stepping × Nat => FreshInv s b.1) hinit ?_).2
        intro _ b hb
        start_step

/-- info: 'Workflow.Rows.Rerun.agentAvailable_keeps_fresh' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms agentAvailable_keeps_fresh

/-! ## The resets -/

theorem put_reruns_zero (l : List Task) (k : Nat) (u : Task) (hu : u.reruns = 0) :
    ((putTask l k u).getD k default).reruns = 0 := by
  rw [putTask_getD]
  split
  · exact hu
  · rename_i h
    rw [List.getD_eq_getElem?_getD, List.getElem?_eq_none (Nat.le_of_not_lt fun hl => h ⟨rfl, hl⟩)]
    rfl

theorem reruns_zero_put (l : List Task) (k : Nat) (u : Task) (hu : u.reruns = 0)
    (hl : (l.getD k default).reruns = 0) : ((putTask l k u).getD k default).reruns = 0 := by
  rcases reruns_put_of l k u u rfl k with h | h <;> rw [h] <;> assumption

theorem reruns_of_tasks {X Y : Stepping} {k : Nat} (h : X.s.tasks = Y.s.tasks)
    (hY : (Y.s.tasks.getD k default).reruns = 0) : (X.s.tasks.getD k default).reruns = 0 := h ▸ hY

/-- A move on leaves the count of runs again of the task at `ti` 0 on every branch: the task moves to its next
place, is done, or waits for attestation. -/
theorem moveOn_resets (st : Stepping) (ti : Nat) (c : Handoff) (ended : Notice) (worked : StepRecord) :
    ((moveOn st ti c ended worked).s.tasks.getD ti default).reruns = 0 := by
  unfold moveOn
  simp only [Id.run_pure, id_pure, id_run]
  generalize passAttested st ti = p
  obtain ⟨held, st1⟩ := p
  dsimp only
  have h0 : ((resetReruns st1 ti).s.tasks.getD ti default).reruns = 0 := put_reruns_zero _ _ _ rfl
  generalize resetReruns st1 ti = st2 at h0 ⊢
  split
  · split
    · exact h0
    · exact h0
  · split
    · simp only [emit_tasks, tellEnded_tasks, forgetRunningAgent_tasks]
      exact reruns_zero_put _ _ _ h0 h0
    · simp only [emit_tasks]
      rcases enter_reruns _ _ false c "" ended ti with h | h
      · rw [h]; exact reruns_zero_put _ _ _ h0 h0
      · rw [h]; exact h0

/-- info: 'Workflow.Rows.Rerun.moveOn_resets' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms moveOn_resets

theorem inputTail_reruns (st : Stepping) (id : String) (input : Task) (tells : List Effect) (why : FailedInput)
    (carried : Handoff) (reason : String) (h : input.reruns = 0) :
    ((inputTail st id input tells why carried reason).s.tasks.getD (taskIndex st.s.tasks id).1 default).reruns = 0 := by
  have hE0 := put_reruns_zero st.s.tasks (taskIndex st.s.tasks id).1 input h
  unfold inputTail
  simp only [id_pure, id_run, id_bind]
  have hE := enter_reruns { st with s.tasks := putTask st.s.tasks (taskIndex st.s.tasks id).1 input } input true
    carried reason default (taskIndex st.s.tasks id).1
  generalize enter { st with s.tasks := putTask st.s.tasks (taskIndex st.s.tasks id).1 input } input true carried
    reason default = E at hE ⊢
  have hE1 : (E.s.tasks.getD (taskIndex st.s.tasks id).1 default).reruns = 0 := by
    rcases hE with h' | h'
    · rw [h']; exact hE0
    · rw [h']; exact h
  refine reruns_of_tasks (Y := E) ?_ hE1
  refine forIn_inv _ _ _ (fun x : Stepping => x.s.tasks = E.s.tasks) ?_ (fun _ _ hx => hx)
  refine forIn_inv _ _ _ (fun x : Stepping => x.s.tasks = E.s.tasks) rfl (fun _ x hx => ?_)
  repeat' split
  all_goals simp only [ForInStep.val, setAgentWaitFailure_tasks, hx]

/-- The return of an input leaves the input's count of runs again 0. -/
theorem returnInput_resets (st : Stepping) (id : String) (place : Int64) (why : FailedInput) (counts : Bool)
    (carried : Handoff) (reason : String) :
    ((returnInput st id place why counts carried reason).s.tasks.getD (taskIndex st.s.tasks id).1 default).reruns = 0 := by
  rw [returnInput_eq]
  dsimp only
  apply inputTail_reruns
  split
  · rw [countRound_reruns]
  · rfl

/-- info: 'Workflow.Rows.Rerun.returnInput_resets' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms returnInput_resets

/-- Row 4's count at the settle's rejoin, over any function shaped as the copy's `rejoinAttester`: where the task
stays at its place the count is kept, where it moves to another place the count is 0, and no other task's count
changes. -/
def RejoinRule (rj : Stepping → Nat → Stepping) : Prop :=
  ∀ (st : Stepping) (ti : Nat),
    let T := st.s.tasks.getD ti default
    let T' := (rj st ti).s.tasks.getD ti default
    (T'.«at» = T.«at» → T'.reruns = T.reruns) ∧ (T'.«at» ≠ T.«at» → T'.reruns = 0) ∧
    ∀ j, j ≠ ti → ((rj st ti).s.tasks.getD j default).reruns = (st.s.tasks.getD j default).reruns

theorem rejoin_rule : RejoinRule rejoinAttester := by
  intro st ti
  simp only []
  unfold rejoinAttester
  simp only [id_pure, id_run]
  split
  · exact ⟨fun _ => rfl, fun h => absurd rfl h, fun _ _ => rfl⟩
  · simp only [emit_tasks, mootOwed_tasks, putTask_getD, true_and]
    by_cases hl : ti < st.s.tasks.length
    · simp only [hl, ↓reduceIte]
      refine ⟨fun h => ?_, fun h => ?_, fun j hj => ?_⟩
      · simp only [h, beq_self_eq_true, ↓reduceIte]
      · have h' : (firstAttesting (st.s.tasks.getD ti default) == (st.s.tasks.getD ti default).«at») = false := by
          simpa using h
        simp only [h', Bool.false_eq_true, ↓reduceIte]
      · simp only [hj, false_and, ↓reduceIte]
    · simp [hl]

/-- info: 'Workflow.Rows.Rerun.rejoin_rule' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms rejoin_rule

/-! ## The rule's cases through the copy's `step` -/

section Examples

open Workflow.Rows.Fixtures

/-- Task `a` at place 1 of `line`, with `n` runs again counted. -/
def planTask (line : List LineStep) (n : Int64) : Task := { task "a" line 1 with reruns := n }

/-- Issue `LEG-7` with task `a`, the outliner's run at place 1, and the limit `h`. -/
def planState (line : List LineStep) (n h : Int64) : State :=
  { issue [planTask line n] [run "a" 1 "outliner" 1] with rerunFreshAfter := h }

/-- The outliner's report on task `a`: its step failed, naming no step. -/
def fails : Event := NewReport 200 (reportOf "fail" "outliner" "a" 1 VerdictFail "retry")

/-- The outliner's report on task `a`: its step passed. -/
def passes : Event := NewReport 200 (reportOf "pass" "outliner" "a" 1 VerdictPass "done")

/-- The notices of kind `k` among `es` addressed to `to` and naming task `a` at place 1. -/
def toldOf (k to : String) (es : List Effect) : Nat :=
  es.countP fun e => isNoticeOf k e && e.notice.to == to && e.notice.task == "a" && e.notice.place == 1

/-- (i) The outliner, before the implementer, fails with the limit 2 and one run again counted: the count
reaches 2, the run again starts fresh, and the owner is told. -/
theorem fresh_at_limit :
    let r := step (planState [outliner, implementer] 1 2) fails
    (r.1.tasks.getD 0 default).reruns = 2 ∧ r.2.countP (freshStart "a") = 1 ∧ r.2.countP (staleStart "a") = 0 ∧
      toldOf NoticeRerunFresh owner r.2 = 1 ∧ r.2.countP (isNoticeOf NoticeRerunFresh) = 1 ∧
      r.2.countP (isNoticeOf NoticeRerunController) = 0 := by
  decide

/-- (ii) With the limit 2 and three runs again counted, the count reaches 4: the controller is told, and the run
again does not start fresh. -/
theorem controller_at_twice :
    let r := step (planState [outliner, implementer] 3 2) fails
    (r.1.tasks.getD 0 default).reruns = 4 ∧ r.2.countP (freshStart "a") = 0 ∧
      toldOf NoticeRerunController "" r.2 = 1 ∧ r.2.countP (isNoticeOf NoticeRerunController) = 1 ∧
      r.2.countP (isNoticeOf NoticeRerunFresh) = 0 := by
  decide

/-- (iii) With the limit 0 the count still rises, and nothing starts fresh or is told. -/
theorem never_at_zero :
    let r := step (planState [outliner, implementer] 9 0) fails
    (r.1.tasks.getD 0 default).reruns = 10 ∧ r.2.countP (freshStart "a") = 0 ∧
      r.2.countP isRerunNotice = 0 := by
  decide

/-- (iv) Where the owner works the step, the run again at the limit starts fresh and the controller is told
instead of the owner. -/
theorem owner_worked :
    let r := step (planState [{ outliner with owner := true }, implementer] 1 2) fails
    (r.1.tasks.getD 0 default).reruns = 2 ∧ r.2.countP (freshStart "a") = 1 ∧
      toldOf NoticeRerunController "" r.2 = 1 ∧ r.2.countP (isNoticeOf NoticeRerunController) = 1 ∧
      r.2.countP (isNoticeOf NoticeRerunFresh) = 0 := by
  decide

/-- (iv') Where the owner works the step, the count reaching twice the limit tells no one and starts nothing fresh
(LEGION's call: nothing more at `2H`). -/
theorem owner_worked_at_twice :
    let r := step (planState [{ outliner with owner := true }, implementer] 3 2) fails
    (r.1.tasks.getD 0 default).reruns = 4 ∧ r.2.countP (freshStart "a") = 0 ∧ r.2.countP (staleStart "a") = 1 ∧
      r.2.countP isRerunNotice = 0 := by
  decide

/-- (iv'') A task that implements nothing (its line is the outliner alone) counts its runs again too: at the limit
its run again starts fresh and the owner is told. -/
theorem implements_nothing :
    let r := step (planState [outliner] 1 2) fails
    implements (planTask [outliner] 1) = false ∧ (r.1.tasks.getD 0 default).reruns = 2 ∧
      r.2.countP (freshStart "a") = 1 ∧ toldOf NoticeRerunFresh owner r.2 = 1 := by
  decide

/-- (v) A pass of the last step sets the count to 0. -/
theorem pass_resets :
    let r := step (planState [outliner] 4 2) passes
    (r.1.tasks.getD 0 default).reruns = 0 ∧ r.2.countP isRerunNotice = 0 := by
  decide

/-- The outliner's step, worked by agent `worker`. -/
def work : LineStep := { outliner with agent := "worker" }

/-- Task `a` one run again below the limit 2, while task `b` holds agent `worker`. -/
def busy : State :=
  { issue [planTask [work, implementer] 1, task "b" [work] 1] [run "a" 1 "outliner" 1] with
    rerunFreshAfter := 2, runningAgentsKnown := true,
    runningAgents := [{ task := "b", agent := "worker", claimAgent := "LEG-7/outliner", childrenHeld := false }] }

/-- (vi) At the limit with the agent busy, the run again waits for the agent, fresh: the `await_agent` and the
agent waiter of its episode both hold the mark, and the owner is told; once the agent is free, the `owe_task` it
starts holds the mark. -/
theorem fresh_through_wait :
    let q := step busy fails
    let r := step { q.1 with runningAgents := [] } (NewAgentAvailable 201 3)
    (q.1.tasks.getD 0 default).reruns = 2 ∧
      q.2.countP (fun e => e.kind == EffectAwaitAgent && e.owe.task == "a" && e.owe.fresh) = 1 ∧
      q.2.countP (staleStart "a") = 0 ∧
      q.1.agentWaiters.map (fun w => (w.task, w.start.fresh)) = [("a", true)] ∧
      q.1.agentWaiters.map (·.episode) = (q.2.filter (·.kind == EffectAwaitAgent)).map (·.id) ∧
      toldOf NoticeRerunFresh owner q.2 = 1 ∧
      r.2.countP (fun e => e.kind == EffectOweTask && e.owe.task == "a" && e.owe.fresh) = 1 ∧
      r.2.countP (staleStart "a") = 0 := by
  decide

/-! ## Why each hypothesis stays -/

/-- Task `a` of the outliner and the tester, at the tester (which attests; `a` implements nothing), three runs again
counted, the limit 5, in a state that does not attest, so the tester attests no input. -/
def attestsAlone : Stepping :=
  { s := { issue [{ task "a" [outliner, tester] 2 with reruns := 3 }] [run "a" 2 Tester 1] with rerunFreshAfter := 5 },
    effects := [], «at» := 200 }

/-- `WorkReturns` stays: where the report names no step, the failure of `attestsAlone`'s tester is a defect, the
task moves on to done at the same place with its count 0, and the return adds no start of it, where the rule's
clauses ask for the count 4 and one start. Where the report names the outliner, the work goes back there
(`WorkReturns` holds): one start, the count 0. -/
theorem defect_starts_nothing :
    ¬ WorkReturns attestsAlone.s (attestsAlone.s.tasks.getD 0 default) 0 ∧
    (returnWork attestsAlone 0 0 default "" false default default).effects.countP (isStart "a") = 0 ∧
    ((returnWork attestsAlone 0 0 default "" false default default).s.tasks.getD 0 default).«at» = 2 ∧
    ((returnWork attestsAlone 0 0 default "" false default default).s.tasks.getD 0 default).reruns = 0 ∧
    WorkReturns attestsAlone.s (attestsAlone.s.tasks.getD 0 default) 1 ∧
    (returnWork attestsAlone 0 1 default "" false default default).effects.countP (isStart "a") = 1 ∧
    ((returnWork attestsAlone 0 1 default "" false default default).s.tasks.getD 0 default).«at» = 1 ∧
    ((returnWork attestsAlone 0 1 default "" false default default).s.tasks.getD 0 default).reruns = 0 := by
  decide

/-- `busy`, with an agent wait of task `b`, stored before `a`'s will be, whose episode 1 is the id `a`'s
`await_agent` gets: `IdsBelow` fails. -/
def clash : Stepping :=
  { s := { busy with
      agentWaiters := [{ (default : AgentWaiter) with task := "b", place := 1, episode := 1, generation := 3 }] },
    effects := [], «at» := 200 }

/-- `IdsBelow` stays: on `clash` the copy marks `b`'s stored start fresh, and `a`'s own wait stays stale although
its `await_agent` is fresh. -/
theorem clash_marks_other :
    ¬ IdsBelow clash ∧ IdsRoom clash ∧
    (returnWork clash 0 0 default "" false default default).s.agentWaiters.map (fun w => (w.task, w.start.fresh)) =
      [("b", true), ("a", false)] := by
  decide

/-- `busy`, at the largest id, with an agent wait of task `b` whose episode is the smallest id, the one `a`'s
`await_agent` gets once the next id wraps: `IdsBelow` holds and `IdsRoom` fails. -/
def wrap : Stepping :=
  { s := { busy with
      lastEffect := Int64.maxValue
      agentWaiters := [{ (default : AgentWaiter) with task := "b", place := 1, episode := Int64.minValue }] }
    effects := [], «at» := 200 }

/-- `IdsRoom` stays: on `wrap` the copy marks `b`'s stored start fresh. -/
theorem wrap_marks_other :
    IdsBelow wrap ∧ ¬ IdsRoom wrap ∧
    (returnWork wrap 0 0 default "" false default default).s.agentWaiters.map (fun w => (w.task, w.start.fresh)) =
      [("b", true), ("a", false)] := by
  decide

end Examples

end Workflow.Rows.Rerun
