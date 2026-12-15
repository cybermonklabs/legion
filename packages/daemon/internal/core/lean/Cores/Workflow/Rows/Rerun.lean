import Cores.Workflow.Rows.ReturnWhole
import Cores.Workflow.Rows.HeadFailedWhole
import Cores.Workflow.Rows.Fixtures

/-!
# Row 4 of INFRA-3570's design: a step that runs itself again starts a fresh agent at the limit

The rule, with LEGION's calls of 18:24Z and 21:28Z: a failed step whose work returns to the place it failed
at runs again, and the task counts its runs again in a row (`Task.reruns`); a return elsewhere, a pass of the
step, the return of an input and a rejoin or a failed head that moves the task elsewhere set the count to 0.
With `H` the deployment's `rerunFreshAfter` (0 never), the run again that brings the count to `H` starts a
fresh agent and its owner is told (`rerun-fresh`; the controller, `rerun-controller` addressed to no one,
where the owner works the step itself), and the one that brings it to `2H` tells the controller.

`RerunRule` states it over any function shaped as the copy's `returnWork` and `rerun_rule` proves it of the
copy; `RerunHeadFailed` states it over the step for a failed head of a task that implements and
`rerun_head_failed` proves it of the copy's `step`. The fresh mark is stated on every start the return
adds, whatever its kind (`owe_task`, `await_agent`, `await_children`), on the agent wait that holds an
`await_agent`, and on the wait on open children that holds an `await_children`; `waitAgent_keeps_fresh`
and `agentAvailable_keeps_fresh` carry it through the later conversions of a held start. `moveOn_resets` and
`returnInput_resets` are the resets. `Faults/Rerun*.lean` refute the rule for three wrong copies.
-/

namespace Workflow.Rows.Rerun

open Workflow Workflow.Rows Workflow.Rows.FailedFix Workflow.Rows.ReturnRule Workflow.Rows.HeadFailed

set_option linter.unusedSimpArgs false

/-! ## What the rule counts -/

/-- A notice of kind `k`. -/
def isNoticeOf (k : String) (e : Effect) : Bool := e.kind == EffectNotice && e.notice.kind == k

/-- A start of task `id` that begins a new session. -/
def freshStart (id : String) (e : Effect) : Bool := isStart id e && e.owe.fresh

/-- A start of task `id` that does not. -/
def staleStart (id : String) (e : Effect) : Bool := isStart id e && !e.owe.fresh

/-- A notice of kind `k` that is not addressed to `to` or does not name task `id` at `place`. -/
def strayNotice (k to id : String) (place : Int64) (e : Effect) : Bool :=
  isNoticeOf k e && !(e.notice.to == to && e.notice.task == id && e.notice.place == place)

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

theorem Grows.enterReady {n : Notice} {a b : Stepping} (h : Grows (EnterQuiet n) a b) (t : Task) (step : LineStep)
    (claim : String) (mb : Bool) (c : Handoff) (reason : String) :
    Grows (EnterQuiet n) a (Workflow.enterReady b t step claim mb c reason n false default) := by
  unfold Workflow.enterReady
  simp only [Bool.not_false, ↓reduceIte, ite_true]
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

/-- What an entry leaves: effects added that `EnterEffect` allows, the agent waiter of each `await_agent` and
the wait on open children, of `id` and holding no new session, of each `await_children` it adds; the owner and
the limit kept; each agent waiter one of before or of `id` holding a start that begins no new session. -/
def EnterOut (n : Notice) (id : String) (a b : Stepping) : Prop :=
  (∃ m, b.effects = a.effects ++ m ∧ (∀ f ∈ m, EnterEffect n f) ∧
    (∀ f ∈ m, f.kind = EffectAwaitAgent → ∃ w ∈ b.s.agentWaiters, w.episode = f.id) ∧
    (∀ f ∈ m, f.kind = EffectAwaitChildren → b.s.childrenWait.owner = id ∧ b.s.childrenWait.fresh = false)) ∧
  b.s.owner = a.s.owner ∧ b.s.rerunFreshAfter = a.s.rerunFreshAfter ∧
  ∀ w ∈ b.s.agentWaiters, w ∈ a.s.agentWaiters ∨ (w.task = id ∧ w.start.fresh = false)

theorem Grows.out {n : Notice} {id : String} {a b : Stepping} (h : Grows (EnterQuiet n) a b) : EnterOut n id a b := by
  obtain ⟨⟨m, e, p⟩, o, r, w, -⟩ := h
  exact ⟨⟨m, e, fun f hf => (p f hf).1, fun f hf hk => absurd hk (p f hf).2.1,
    fun f hf hk => absurd hk (p f hf).2.2⟩, o, r, fun x hx => Or.inl (w x hx)⟩

theorem EnterOut.of_grows {n : Notice} {id : String} {a b c : Stepping} (h1 : Grows (EnterQuiet n) a b)
    (h2 : EnterOut n id b c) : EnterOut n id a c := by
  obtain ⟨⟨m1, e1, p1⟩, o1, r1, w1, -⟩ := h1
  obtain ⟨⟨m2, e2, p2, q2, c2⟩, o2, r2, w2⟩ := h2
  refine ⟨⟨m1 ++ m2, by rw [e2, e1, List.append_assoc], fun f hf => ?_, fun f hf hk => ?_, fun f hf hk => ?_⟩,
    o2.trans o1, r2.trans r1, fun x hx => ?_⟩
  · rcases List.mem_append.mp hf with hf | hf
    · exact (p1 f hf).1
    · exact p2 f hf
  · rcases List.mem_append.mp hf with hf | hf
    · exact absurd hk (p1 f hf).2.1
    · exact q2 f hf hk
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
  · exact ⟨m, by rw [he, e], p, fun f hf hk => hw ▸ q f hf hk, fun f hf hk => hc ▸ cw f hf hk⟩
  · refine ⟨m ++ [_], by rw [he, e, List.append_assoc], fun f hf => ?_, fun f hf hk => ?_, fun f hf hk => ?_⟩
    · rcases List.mem_append.mp hf with hf | hf
      · exact p f hf
      · rw [List.mem_singleton.mp hf]; exact hq
    · rcases List.mem_append.mp hf with hf | hf
      · exact hw ▸ q f hf hk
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
      fun f hf => ?_, fun f hf hk => ?_, fun f hf _ => ⟨rfl, rfl⟩⟩, rfl, rfl,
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

/-- `waitAgent` in parts: after the moot of the task's waits, an `await_agent` and its `open`, and one waiter of
the task added, holding the start's fresh mark. -/
theorem waitAgent_parts (st : Stepping) (t : Task) (step : LineStep) (start : Owe) (since : Core.Time) :
    ∃ (aw op : Effect) (w : AgentWaiter) (cmp : AgentWaiter → AgentWaiter → Ordering),
      (waitAgent st t step start since).effects =
        (Workflow.mootAgentTask st t.id Core.EntrySuperseded).effects ++ [aw, op] ∧
      (waitAgent st t step start since).s.agentWaiters =
        put (Workflow.mootAgentTask st t.id Core.EntrySuperseded).s.agentWaiters w cmp ∧
      aw.kind = EffectAwaitAgent ∧ aw.owe.fresh = start.fresh ∧ op.kind = EffectOpen ∧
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
  refine ⟨?eq, ?ws, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_⟩
  case eq => simp only [List.append_assoc, List.cons_append, List.nil_append]; rfl
  case ws => rfl
  all_goals rfl

theorem waitAgent_out (n : Notice) (st : Stepping) (t : Task) (step : LineStep) (start : Owe) (since : Core.Time)
    (hfr : start.fresh = false) : EnterOut n t.id st (waitAgent st t step start since) := by
  obtain ⟨⟨m, e, p⟩, o, r, w, -⟩ :=
    Grows.mootAgentTask (quiet_moot n) (Grows.refl (EnterQuiet n) st) t.id Core.EntrySuperseded
  obtain ⟨aw, op, x, cmp, he, hw, hak, haf, hok, hxt, hxe, hxf, ho, hr, -⟩ := waitAgent_parts st t step start since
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
      · exact ⟨x, hw ▸ (mem_put _ _ _).1, hxe⟩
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
      · exact (Grows.enterReady hg2 u _ _ mb c reason).out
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

/-- Where some waiter has the episode, `setAgentWaitFresh` marks one of them: a waiter of the episode holds a fresh
start, and every waiter is one of before or that one. -/
theorem setAgentWaitFresh_some (st : Stepping) (ep : Core.EffectID) (h : ∃ w ∈ st.s.agentWaiters, w.episode = ep) :
    ∃ w ∈ st.s.agentWaiters, w.episode = ep ∧
      (setAgentWaitFresh st ep) = { st with s.agentWaiters := (setAgentWaitFresh st ep).s.agentWaiters } ∧
      { w with start.fresh := true } ∈ (setAgentWaitFresh st ep).s.agentWaiters ∧
      ∀ y ∈ (setAgentWaitFresh st ep).s.agentWaiters, y ∈ st.s.agentWaiters ∨ y = { w with start.fresh := true } := by
  rw [setAgentWaitFresh_find]
  cases hf : st.s.agentWaiters.findIdx? (·.episode == ep) with
  | none =>
    obtain ⟨w, hw, he⟩ := h
    have := List.findIdx?_eq_none_iff.mp hf w hw
    simp [he] at this
  | some j =>
    obtain ⟨hj, hp, -⟩ := List.findIdx?_eq_some_iff_getElem.mp hf
    have hget : st.s.agentWaiters.getD j default = st.s.agentWaiters[j] := by
      rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hj]; rfl
    refine ⟨st.s.agentWaiters[j], List.getElem_mem hj, by simpa using hp, rfl, ?_, fun y hy => ?_⟩
    · simp only [Option.map_some, Option.getD_some, markWaiter, hget]
      exact List.mem_iff_getElem.mpr ⟨j, by simpa using hj, by simp⟩
    · simp only [Option.map_some, Option.getD_some, markWaiter, hget] at hy
      exact List.mem_or_eq_of_mem_set hy

theorem tellsLoop_spec : ∀ (tells : List Effect) (x : Stepping),
    ∃ T, (tellsLoop tells x).effects = x.effects ++ T ∧
      (∀ p : Effect → Bool, (∀ (e : Effect) (i : Core.EffectID), p { e with id := i } = p e) →
        T.countP p = tells.countP p) ∧
      (∀ e ∈ T, ∃ f ∈ tells, e.kind = f.kind) ∧ (tellsLoop tells x).s.agentWaiters = x.s.agentWaiters ∧
      (tellsLoop tells x).s.childrenWait = x.s.childrenWait
  | [], x => ⟨[], by simp [tellsLoop, Id.run]; rfl, fun _ _ => rfl, fun _ h => (by cases h), rfl, rfl⟩
  | e :: rest, x => by
    obtain ⟨T, hT, hc, hk, hw, hcw⟩ := tellsLoop_spec rest (emit x e).2
    rw [tellsLoop_cons]
    refine ⟨{ e with id := x.s.lastEffect + 1 } :: T, by rw [hT]; simp [emit], fun p hp => ?_, fun f hf => ?_, hw, hcw⟩
    · simp only [List.countP_cons, hc p hp, hp]
    · rcases List.mem_cons.mp hf with rfl | hf
      · exact ⟨e, List.mem_cons_self, rfl⟩
      · obtain ⟨g, hg, hgk⟩ := hk f hf
        exact ⟨g, List.mem_cons_of_mem _ hg, hgk⟩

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

/-- What a return writes from its entry on, for the rule: the entry's start marked fresh exactly where
`rerunTells` says, with the agent wait or the wait on open children that holds it; and the counts of every other
kind of effect the round's and the rerun's tells add. -/
theorem rerun_tail (n : Notice) (st0 : Stepping) (k : Nat) (u : Task) (c : Handoff) (reason : String) (again : Bool)
    (tells : List Effect) (hkk : (taskIndex st0.s.tasks u.id).1 = k) (hk : k < st0.s.tasks.length)
    (hid : (st0.s.tasks.getD k default).id = u.id) (ha : (stepAt u u.«at»).1.phase ≠ Accepting)
    (hr : (stepAt u u.«at»).1.phase ≠ Retro) (hm : (stepAt u u.«at»).1.phase ≠ Merging) (hq : Quiet tells) :
    let E := enter { st0 with s.tasks := putTask st0.s.tasks k u } u true c reason n
    let R := rerunTells E.s u again
    let out := rerunTail E st0.effects.length u.id u again tells
    E.s.owner = st0.s.owner ∧ E.s.rerunFreshAfter = st0.s.rerunFreshAfter ∧
    ∃ m, out.effects = st0.effects ++ m ∧
      m.countP (freshStart u.id) = (if R.1 = true then 1 else 0) ∧
      m.countP (staleStart u.id) = (if R.1 = true then 0 else 1) ∧
      (∀ p : Effect → Bool, (∀ e : Effect, p { e with owe.fresh := true } = p e) →
        (∀ (e : Effect) (i : Core.EffectID), p { e with id := i } = p e) → (∀ e, EnterEffect n e → p e = false) →
        m.countP p = (tells ++ R.2).countP p) ∧
      (∀ e ∈ m, e.kind = EffectAwaitAgent → e.owe.task = u.id → (∀ w ∈ st0.s.agentWaiters, w.episode ≠ e.id) →
        (∃ w ∈ out.s.agentWaiters, w.episode = e.id ∧ w.task = u.id ∧ w.start.fresh = R.1) ∧
        ∀ w ∈ out.s.agentWaiters, w.episode = e.id → w.task = u.id) ∧
      (∀ e ∈ m, e.kind = EffectAwaitChildren → e.owe.task = u.id →
        out.s.childrenWait.owner = u.id ∧ out.s.childrenWait.fresh = R.1) := by
  intro E R out
  let st1 : Stepping := { st0 with s.tasks := putTask st0.s.tasks k u }
  have hids : st1.s.tasks.map (·.id) = st0.s.tasks.map (·.id) := ids_put hid
  have hidx : (taskIndex st1.s.tasks u.id).1 = k := by rw [taskIndex_of_ids _ hids, hkk]
  have hget : st1.s.tasks.getD k default = u := putTask_getD_self hk
  have hkey : key u = key (st1.s.tasks.getD (taskIndex st1.s.tasks u.id).1 default) := by rw [hidx, hget]
  obtain ⟨⟨A, hA, hAe, hAw, hAc⟩, hEo, hEr, hEw⟩ := enter_out n st1 u true c reason hkey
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
    obtain ⟨f, hf, hfk⟩ := hTk e he
    obtain ⟨h1, h2⟩ := quiet_kinds (hRq f hf)
    refine ⟨hfk ▸ h1, hfk ▸ h2, ?_⟩
    cases hs : isStart u.id e
    · rfl
    · rcases kind_of_start hs with h | h | h
      · rcases hRq f hf with h' | h' | h' <;> rw [← hfk, h] at h' <;> exact absurd h' (by decide)
      · exact absurd h (hfk ▸ h1)
      · exact absurd h (hfk ▸ h2)
  have hEA : E.effects = st0.effects ++ A := hA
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
  have hwait : ∀ f ∈ A, f.kind = EffectAwaitAgent → (∀ w ∈ st0.s.agentWaiters, w.episode ≠ f.id) →
      ∃ w ∈ E.s.agentWaiters, w.episode = f.id ∧ w.task = u.id ∧ w.start.fresh = false := by
    intro f hf hk hno
    obtain ⟨w, hw, he⟩ := hAw f hf hk
    rcases hEw w hw with hw' | hw'
    · exact absurd he (hno w hw')
    · exact ⟨w, hw, he, hw'⟩
  have htask : ∀ (id' : Core.EffectID), (∀ w ∈ st0.s.agentWaiters, w.episode ≠ id') →
      ∀ w ∈ E.s.agentWaiters, w.episode = id' → w.task = u.id := by
    intro id' hno w hw he
    rcases hEw w hw with hw' | hw'
    · exact absurd he (hno w hw')
    · exact hw'.1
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
    refine ⟨A.set j v ++ T, by rw [hout, hT, hMe, List.append_assoc], ?_, ?_, fun p hp hi hn => ?_, ?_, ?_⟩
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
    · intro e he hk ht hno
      rcases List.mem_append.mp he with he | he
      · obtain ⟨hid', hkd⟩ := hone e he (hstart e (Or.inl hk) ht)
        have hxa : x.kind = EffectAwaitAgent := hkd ▸ hk
        have hMw : M = setAgentWaitFresh E1 x.id := by
          rw [hM, hmark]
          simp only [hxa, E2, beq_self_eq_true, ↓reduceIte]
          simp (config := { decide := true }) [EffectAwaitAgent, EffectAwaitChildren]
        rw [hid'] at hno ⊢
        obtain ⟨w, hw, hwe, -, -⟩ := hwait x hxA hxa hno
        obtain ⟨w0, hw0, he0, -, hmem, hall⟩ := setAgentWaitFresh_some E1 x.id ⟨w, hw, hwe⟩
        have hout_w : out.s.agentWaiters = (setAgentWaitFresh E1 x.id).s.agentWaiters := by
          rw [hout, hTw, hMw]
        rw [hout_w]
        refine ⟨⟨_, hmem, he0, htask x.id hno w0 hw0 he0, hF.symm⟩, fun y hy hye => ?_⟩
        rcases hall y hy with hy | rfl
        · exact htask x.id hno y hy hye
        · exact htask x.id hno w0 hw0 he0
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
    refine ⟨A ++ T, by rw [hout, hT, hME, hEA, List.append_assoc], ?_, ?_, fun p hp hi hn => ?_, ?_, ?_⟩
    · rw [List.countP_append, hAfr, hTfr, hF']; rfl
    · rw [List.countP_append, hAst, hTst, hF']; rfl
    · rw [List.countP_append, hAp p hn, hTc p hi]
      simp
    · intro e he hk ht hno
      rcases List.mem_append.mp he with he | he
      · obtain ⟨w, hw, hwe, hwt, hwf⟩ := hwait e he hk hno
        have hout_w : out.s.agentWaiters = E.s.agentWaiters := by rw [hout, hTw, hME]
        rw [hout_w, hF']
        exact ⟨⟨w, hw, hwe, hwt, hwf⟩, fun y hy hye => htask e.id hno y hy hye⟩
      · exact absurd hk (hTnot e he).1
    · intro e he hk _
      rcases List.mem_append.mp he with he | he
      · have hcw : out.s.childrenWait = E.s.childrenWait := by rw [hout, hTcw, hME]
        rw [hcw, hF']
        exact hAc e he hk
      · exact absurd hk (hTnot e he).2.1

end Workflow.Rows.Rerun
