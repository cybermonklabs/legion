import Cores.Workflow.C5Answers
import Cores.Workflow.C5Settle
import Cores.Workflow.C5Queue
import Cores.Workflow.SignOffRest

/-!
# C5 for a held start: it leaves `AgentWaiters` only where the step ends it

R7 and `doc.go:308-312`: an obligation ends at its close or at its moot; `doc.go:109-110`: "The runner keeps a
core-owned await_agent until its Close or Moot". The acceptance worker's review (`infra-6532/accept-core` e1dda6a7,
`AwaitAcceptForgets` and `AwaitMoveForgets`) planted steps that drop another task's held start on an entry path,
with no close and no moot, and C5 as it stood accepted them: every statement of the entry said what a step may emit,
none which held starts it may forget.

`HeldStartsKept` (`held_starts_kept`) states the rule over a step function: at every event, a core-owned held start
(episode above 0) of the input that the output no longer holds as it was is ended by the step: its `Moot`, or its
`Close` `started`, as a start, of its subject and episode (`EndsStart`), is among the step's effects. "As it was"
(`HeldAs`) allows one write, and only where the step holds a start of that episode (an `await_agent` of that id
among its effects): the input a return of attested work failed, which the step records in the start the input's entry
held (its `Failed`, doc.go's `await_agent`; `setAgentWaitFailure`, `Step.lean`). A start that leaves, a start whose
task, place, role, claim, agents, episode, since or payload the step rewrites, and a start whose failed input it
rewrites without holding that start, must be ended. The statement implies the reading by episode (no held start of the
output carries the episode).

The proof is a frame, `KeepsStarts a b`: `b` keeps `a`'s issue and every effect of `a` (up to the failed input an owe
may carry, `strip`), and ends every held start of `a` it no longer holds as it was. The functions of the copy that
write `AgentWaiters` keep it by their own lemmas: `removeAgentWait` after the emit of its end (`KeepsStarts.endAt`, as
`mootAgentWait` and `agentAvailable`'s start do), `mootAgentTask` (by `mootAgentTask_spec`), `waitAgent` (which adds)
and `setAgentWaitFailure` (which writes in place, the start of an `await_agent` among the effects; through
`markAgentWait` and the return's trace, `returnAttested_input_trace`). `keeps_step` carries the frame through every
other function by the head of each term of its body, as `adds_step` (`C5Settle.lean`) carries `AddsOwes`.

`Cores/Acceptance/Workflow/AwaitAcceptForgetsClosed.lean` and `AwaitMoveForgetsClosed.lean` refute the statement
with the worker's three planted steps, and `AwaitAcceptForgetsClosed.refutes_rewrite` with a step that keeps the held
start's episode but rewrites the start.

The same frame carries the queue's order (`WaitersKeepOrder`, `C5Queue.lean`, `doc.go:108-109`): `KeepsStarts a b`
also says that `b` holds its held starts in order by (Since, Task, Episode) where `a` holds them so. A removal keeps
the order, the failed input written in place keeps each start's Since, task and episode, and `waitAgent`'s insert is
`put_waitersOrdered`. `waiters_keep_order` proves the rule of the copy; `Faults/QueueReversed.lean` refutes it with a
step that reverses the queue, which meets `HeldStartsKept`, `StartPointRule` and `AgentAvailableRule`.
-/

namespace Workflow

set_option linter.unusedSimpArgs false

/-- `f` ends the held start `w` of the issue `issue`: its `Moot`, or its `Close` `started`, as a start, of `w`'s
subject and episode. -/
def EndsStart (f : Effect) (issue : String) (w : AgentWaiter) : Prop :=
  f.kind = EffectMoot ∧ f.moot.kind = "start" ∧ f.moot.subject = agentWaitSubject issue w ∧
    f.moot.episode = w.episode ∨
  f.kind = EffectClose ∧ f.close.kind = "start" ∧ f.close.subject = agentWaitSubject issue w ∧
    f.close.episode = w.episode ∧ f.close.outcome = Core.Started

/-- `x` is the held start `w` as it was: `w` itself, or `w` with only the failed input in its start changed where
`effs` hold a start of `w`'s episode (an `await_agent` of that id). -/
def HeldAs (effs : List Effect) (x w : AgentWaiter) : Prop :=
  x = w ∨ x = { w with start.failed := x.start.failed } ∧ ∃ g ∈ effs, g.kind = EffectAwaitAgent ∧ g.id = w.episode

/-- C5 for a held start (R7, `doc.go:308-312` and `109-110`): at every event, a core-owned held start of the input
(episode above 0) that the output no longer holds as it was (`HeldAs`) is ended by the step: its `Moot`, or its
`Close` `started`, as a start, of its subject and episode, is among the step's effects. -/
def HeldStartsKept (stepFn : State → Event → State × List Effect) : Prop :=
  ∀ (s : State) (e : Event), ∀ w ∈ s.agentWaiters, w.episode ≠ 0 →
    (∀ x ∈ (stepFn s e).1.agentWaiters, ¬ HeldAs (stepFn s e).2 x w) →
      ∃ f ∈ (stepFn s e).2, EndsStart f s.issue w

theorem HeldAs.refl (effs : List Effect) (w : AgentWaiter) : HeldAs effs w w := Or.inl rfl

/-- A held start as it was keeps the fields its subject and episode read. -/
theorem HeldAs.keys {effs : List Effect} {x w : AgentWaiter} (h : HeldAs effs x w) :
    x.task = w.task ∧ x.place = w.place ∧ x.role = w.role ∧ x.episode = w.episode := by
  rcases h with h | ⟨h, -⟩ <;> rw [h] <;> exact ⟨rfl, rfl, rfl, rfl⟩

theorem HeldAs.trans {effs : List Effect} {y x w : AgentWaiter} (h1 : HeldAs effs y x) (h2 : HeldAs effs x w) :
    HeldAs effs y w := by
  rcases h2 with h2 | ⟨h2, g, hg, hk, hi⟩
  · subst h2
    exact h1
  · rcases h1 with h1 | ⟨h1, -⟩
    · subst h1
      exact Or.inr ⟨h2, g, hg, hk, hi⟩
    · rw [h2] at h1
      exact Or.inr ⟨h1, g, hg, hk, hi⟩

/-- A held start as it was over effects kept up to `strip` is one over the effects that keep them. -/
theorem HeldAs.mono {effs effs' : List Effect} {x w : AgentWaiter}
    (hm : ∀ f ∈ effs, ∃ g ∈ effs', strip g = strip f) (h : HeldAs effs x w) : HeldAs effs' x w := by
  rcases h with h | ⟨h, g, hg, hk, hi⟩
  · exact Or.inl h
  · obtain ⟨g', hg', hs⟩ := hm g hg
    have hk' : g'.kind = g.kind := by have hc := congrArg Effect.kind hs; exact hc
    have hi' : g'.id = g.id := by have hc := congrArg Effect.id hs; exact hc
    exact Or.inr ⟨h, g', hg', hk'.trans hk, hi'.trans hi⟩

theorem EndsStart.congr {f : Effect} {issue : String} {x w : AgentWaiter}
    (hk : x.task = w.task ∧ x.place = w.place ∧ x.role = w.role ∧ x.episode = w.episode)
    (h : EndsStart f issue x) : EndsStart f issue w := by
  obtain ⟨ht, hp, hr, he⟩ := hk
  unfold EndsStart agentWaitSubject at *
  rw [ht, hp, hr, he] at h
  exact h

/-! ## The frame -/

/-- `effs` end the held start `w` of the issue `issue`. -/
def StartEnded (effs : List Effect) (issue : String) (w : AgentWaiter) : Prop := ∃ f ∈ effs, EndsStart f issue w

theorem StartEnded.mono {effs effs' : List Effect} {issue : String} {w : AgentWaiter}
    (hm : ∀ f ∈ effs, ∃ g ∈ effs', strip g = strip f) (h : StartEnded effs issue w) : StartEnded effs' issue w := by
  obtain ⟨f, hf, hr⟩ := h
  obtain ⟨g, hg, hs⟩ := hm f hf
  refine ⟨g, hg, ?_⟩
  have h1 : EndsStart (strip f) issue w := hr
  rw [← hs] at h1
  exact h1

theorem StartEnded.congr {effs : List Effect} {issue : String} {x w : AgentWaiter}
    (hk : x.task = w.task ∧ x.place = w.place ∧ x.role = w.role ∧ x.episode = w.episode)
    (h : StartEnded effs issue x) : StartEnded effs issue w := by
  obtain ⟨f, hf, hr⟩ := h
  exact ⟨f, hf, hr.congr hk⟩

/-- `b` keeps `a`'s issue and every effect of `a`, up to the failed input an owe may carry (`strip`), ends every
core-owned held start of `a` that it no longer holds as it was, and holds its held starts in the queue's order where
`a` holds them so. -/
def KeepsStarts (a b : Stepping) : Prop :=
  b.s.issue = a.s.issue ∧ (∀ f ∈ a.effects, ∃ g ∈ b.effects, strip g = strip f) ∧
  (∀ w ∈ a.s.agentWaiters, w.episode ≠ 0 → (∀ x ∈ b.s.agentWaiters, ¬ HeldAs b.effects x w) →
    StartEnded b.effects a.s.issue w) ∧
  (WaitersOrdered a.s.agentWaiters → WaitersOrdered b.s.agentWaiters)

theorem KeepsStarts.refl (a : Stepping) : KeepsStarts a a :=
  ⟨rfl, fun f hf => ⟨f, hf, rfl⟩, fun w hw _ hmiss => (hmiss w hw (HeldAs.refl _ w)).elim, id⟩

theorem KeepsStarts.trans {a b c : Stepping} (h1 : KeepsStarts a b) (h2 : KeepsStarts b c) : KeepsStarts a c := by
  refine ⟨h2.1.trans h1.1, fun f hf => ?_, fun w hw hep hmiss => ?_, fun ho => h2.2.2.2 (h1.2.2.2 ho)⟩
  · obtain ⟨g, hg, hs⟩ := h1.2.1 f hf
    obtain ⟨g', hg', hs'⟩ := h2.2.1 g hg
    exact ⟨g', hg', hs'.trans hs⟩
  by_cases hb : ∃ x ∈ b.s.agentWaiters, HeldAs b.effects x w
  · obtain ⟨x, hx, hxw⟩ := hb
    have hk := hxw.keys
    have hc := h2.2.2.1 x hx (by rw [hk.2.2.2]; exact hep) fun y hy hyx => hmiss y hy (hyx.trans (hxw.mono h2.2.1))
    rw [h1.1] at hc
    exact hc.congr hk
  · exact (h1.2.2.1 w hw hep fun y hy hyw => hb ⟨y, hy, hyw⟩).mono h2.2.1

/-- A stepping that keeps the issue, every held start and every effect of `x`, and the queue's order. -/
theorem KeepsStarts.of_sub {x y : Stepping} (hi : y.s.issue = x.s.issue)
    (hw : ∀ w ∈ x.s.agentWaiters, w ∈ y.s.agentWaiters) (he : ∀ f ∈ x.effects, f ∈ y.effects)
    (ho : WaitersOrdered x.s.agentWaiters → WaitersOrdered y.s.agentWaiters) : KeepsStarts x y :=
  ⟨hi, fun f hf => ⟨f, he f hf, rfl⟩, fun w hww _ hmiss => (hmiss w (hw w hww) (HeldAs.refl _ w)).elim, ho⟩

theorem KeepsStarts.of_eq {x y : Stepping} (hi : y.s.issue = x.s.issue) (hw : y.s.agentWaiters = x.s.agentWaiters)
    (he : ∃ l, y.effects = x.effects ++ l) : KeepsStarts x y := by
  obtain ⟨l, hl⟩ := he
  exact KeepsStarts.of_sub hi (fun w h => by rw [hw]; exact h) (fun f hf => by rw [hl]; exact List.mem_append_left _ hf)
    (fun h => by rw [hw]; exact h)

/-! ### The functions that keep `AgentWaiters` -/

theorem KeepsStarts.emit {a x : Stepping} {f : Effect} (h : KeepsStarts a x) : KeepsStarts a (emit x f).2 :=
  h.trans (KeepsStarts.of_eq (by rw [emit_eq]) (by rw [emit_eq]) ⟨_, by rw [emit_eq]⟩)

/-- A record update that keeps the issue, the held starts and the effects. -/
theorem KeepsStarts.mk {a x : Stepping} {S : State} {E : List Effect} {t : Core.Time} (h : KeepsStarts a x)
    (he : E = x.effects) (hw : S.agentWaiters = x.s.agentWaiters) (hi : S.issue = x.s.issue) :
    KeepsStarts a { s := S, effects := E, «at» := t } :=
  h.trans (KeepsStarts.of_eq hi hw ⟨[], by rw [he, List.append_nil]⟩)

theorem KeepsStarts.spend {a x : Stepping} {r : Report} (h : KeepsStarts a x) : KeepsStarts a (spend x r) :=
  KeepsStarts.mk h rfl rfl rfl

theorem KeepsStarts.owe {a x : Stepping} {k : EffectKind} {o : Owe} (h : KeepsStarts a x) :
    KeepsStarts a (owe x k o) :=
  h.trans (KeepsStarts.of_eq (by rw [owe_eq]) (by rw [owe_eq]) ⟨_, by rw [owe_eq]⟩)

theorem KeepsStarts.mootOwed {a x : Stepping} {m : Owed → Bool} {by_ : Core.Withdrawal} (h : KeepsStarts a x) :
    KeepsStarts a (mootOwed x m by_) :=
  h.trans (KeepsStarts.of_eq (by rw [mootOwed_eq]) (by rw [mootOwed_eq]) ⟨_, by rw [mootOwed_eq]⟩)

theorem KeepsStarts.leftFrom {a x : Stepping} {t : Task} {d : Int64} (h : KeepsStarts a x) :
    KeepsStarts a (leftFrom x t d) := by
  unfold Workflow.leftFrom
  split
  · exact KeepsStarts.mootOwed h
  · exact h

theorem KeepsStarts.closeOwed {a x : Stepping} {m : Owed → Bool} {outcome : Core.Outcome} (h : KeepsStarts a x) :
    KeepsStarts a (closeOwed x m outcome) :=
  h.trans (KeepsStarts.of_eq (by rw [closeOwed_eq]) (by rw [closeOwed_eq]) ⟨_, by rw [closeOwed_eq]⟩)

theorem KeepsStarts.tellEnded {a x : Stepping} {n : Notice} (h : KeepsStarts a x) : KeepsStarts a (tellEnded x n) := by
  unfold Workflow.tellEnded
  split
  · exact KeepsStarts.emit h
  · exact h

theorem KeepsStarts.forgetRunningAgent {a x : Stepping} {task : String} (h : KeepsStarts a x) :
    KeepsStarts a (forgetRunningAgent x task) := by
  obtain ⟨ra, hra⟩ := forgetRunningAgent_eq x task
  rw [hra]
  exact KeepsStarts.mk h rfl rfl rfl

theorem KeepsStarts.clearSignOff {a x : Stepping} {t : Task} (h : KeepsStarts a x) :
    KeepsStarts a (clearSignOff x t) := by
  obtain ⟨rows, hr⟩ := clearSignOff_eq x t
  rw [hr]; exact h

theorem KeepsStarts.rememberRunningAgent {a x : Stepping} {t : Task} {step : LineStep} {claim : String}
    (h : KeepsStarts a x) : KeepsStarts a (rememberRunningAgent x t step claim) := by
  obtain ⟨ra, hra⟩ := rememberRunningAgent_eq x t step claim
  rw [hra]
  exact KeepsStarts.mk h rfl rfl rfl

theorem KeepsStarts.rememberHeldRetroAgent {a x : Stepping} {task : String} (h : KeepsStarts a x) :
    KeepsStarts a (rememberHeldRetroAgent x task) := by
  obtain ⟨ra, hra⟩ := rememberHeldRetroAgent_eq x task
  rw [hra]
  exact KeepsStarts.mk h rfl rfl rfl

/-- The return's rewrite of an emitted owe's failed input keeps every effect up to `strip`. -/
theorem KeepsStarts.oweFailedFrom {a x : Stepping} {«from» : Nat} {id : String} {why : FailedInput}
    (h : KeepsStarts a x) : KeepsStarts a { x with effects := oweFailedFrom x.effects «from» id why } := by
  have hm := (oweFailedFrom_strip x.effects «from» id why).symm
  exact h.trans ⟨rfl, fun f hf => mem_strip hm hf, fun w hw _ hmiss => (hmiss w hw (HeldAs.refl _ w)).elim,
    fun ho => ho⟩

/-- The sign-off's move (`acceptedMove`, `markAccepted`) keeps every effect up to `strip`. -/
theorem KeepsStarts.acceptedMove {a x : Stepping} {p : Phase} {t : Task} {n : Nat} (h : KeepsStarts a x) :
    KeepsStarts a (Workflow.acceptedMove p t n x) := by
  rcases acceptedMove_cases p t n x with he | ⟨-, he⟩ <;> rw [he]
  · exact h
  · have hm := (markAccepted_map strip (fun _ => rfl) x.effects n t.id (t.«at» - 1)).symm
    exact h.trans ⟨rfl, fun f hf => mem_strip hm hf, fun w hw _ hmiss => (hmiss w hw (HeldAs.refl _ w)).elim,
      fun ho => ho⟩

/-! ### The functions that write `AgentWaiters` -/

/-- A held start of `l` is one of `l` without its `i`th, or is its `i`th. -/
theorem mem_removeAt {l : List AgentWaiter} {w : AgentWaiter} (i : Nat) (hw : w ∈ l) :
    w ∈ l.take i ++ l.drop (i + 1) ∨ w = l.getD i default := by
  have h2 : w ∈ l.take i ++ l.drop i := by rwa [List.take_append_drop]
  rcases List.mem_append.mp h2 with h | h
  · exact Or.inl (List.mem_append_left _ h)
  · rcases Nat.lt_or_ge i l.length with hi | hi
    · rw [List.drop_eq_getElem_cons hi] at h
      rcases List.mem_cons.mp h with h | h
      · refine Or.inr ?_
        rw [h, List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hi, Option.getD_some]
      · exact Or.inl (List.mem_append_right _ h)
    · rw [List.drop_eq_nil_of_le hi] at h
      exact absurd h List.not_mem_nil

/-- The held start at `i` leaves after the emit of its end: `mootAgentWait`, and `agentAvailable`'s start. -/
theorem KeepsStarts.endAt {a x : Stepping} {f : Effect} {i : Nat} (h : KeepsStarts a x)
    (hf : EndsStart f x.s.issue (x.s.agentWaiters.getD i default)) :
    KeepsStarts a (removeAgentWait (Workflow.emit x f).2 i) := by
  refine h.trans ⟨rfl, fun g hg => ⟨g, ?_, rfl⟩, fun w hw hep hmiss => ?_, fun ho => ?_⟩
  · simp only [removeAgentWait, emit_eq]
    exact List.mem_append_left _ hg
  · rcases mem_removeAt i hw with hk | hk
    · exact (hmiss w (by simpa only [removeAgentWait, emit_eq] using hk) (HeldAs.refl _ w)).elim
    · refine ⟨{ f with id := x.s.lastEffect + 1 }, ?_, ?_⟩
      · simp only [removeAgentWait, emit_eq]
        exact List.mem_append_right _ (List.mem_singleton_self _)
      · rw [hk]
        exact hf
  · simp only [removeAgentWait, emit_eq]
    rw [← List.eraseIdx_eq_take_drop_succ]
    exact ho.sublist (List.eraseIdx_sublist _ _)

theorem KeepsStarts.mootAgentWait {a x : Stepping} {i : Nat} {by_ : Core.Withdrawal} (h : KeepsStarts a x) :
    KeepsStarts a (mootAgentWait x i by_) := by
  unfold Workflow.mootAgentWait
  exact KeepsStarts.endAt h (Or.inl ⟨rfl, rfl, rfl, rfl⟩)

/-- The withdrawals of `task`'s held starts end each held start of `task` with an episode. -/
theorem startWithdrawals_ends {issue : String} {gen : Int64} {task : String} {by_ : Core.Withdrawal} :
    ∀ {last : Core.EffectID} {l : List AgentWaiter} {w : AgentWaiter}, w ∈ l → w.task = task → w.episode ≠ 0 →
      StartEnded (startWithdrawals issue gen task by_ last l) issue w
  | _, [], _, h, _, _ => absurd h List.not_mem_nil
  | last, y :: l, w, h, ht, hep => by
    unfold startWithdrawals
    rcases List.mem_cons.mp h with h | h
    · subst h
      rw [ite_eq_left (by simp [ht, hep])]
      exact ⟨_, List.mem_cons_self, Or.inl ⟨rfl, rfl, rfl, rfl⟩⟩
    · split
      · obtain ⟨f, hf, hr⟩ := startWithdrawals_ends (last := last + 1) h ht hep
        exact ⟨f, List.mem_cons_of_mem _ hf, hr⟩
      · exact startWithdrawals_ends h ht hep

theorem KeepsStarts.mootAgentTask {a x : Stepping} {task : String} {by_ : Core.Withdrawal} (h : KeepsStarts a x) :
    KeepsStarts a (mootAgentTask x task by_) := by
  have hspec := mootAgentTask_spec x task by_
  refine h.trans ⟨by rw [hspec], fun g hg => ⟨g, ?_, rfl⟩, fun w hw hep hmiss => ?_, fun ho => ?_⟩
  · rw [hspec]
    exact List.mem_append_left _ hg
  · rw [hspec] at hmiss ⊢
    by_cases ht : w.task = task
    · obtain ⟨f, hf, hr⟩ := startWithdrawals_ends (issue := x.s.issue) (gen := x.s.generation) (by_ := by_)
        (last := x.s.lastEffect) hw ht hep
      exact ⟨f, List.mem_append_right _ hf, hr⟩
    · exact (hmiss w (List.mem_filter.mpr ⟨hw, by simpa using ht⟩) (HeldAs.refl _ w)).elim
  · rw [hspec]
    exact List.Pairwise.filter _ ho

/-- `waitAgent` withdraws the task's own held starts, which `mootAgentTask` ends, and adds one, keeping the rest. -/
theorem KeepsStarts.waitAgent {a x : Stepping} {t : Task} {step : LineStep} {start : Owe} {since : Core.Time}
    (h : KeepsStarts a x) : KeepsStarts a (waitAgent x t step start since) := by
  refine (KeepsStarts.mootAgentTask (task := t.id) (by_ := Core.EntrySuperseded) h).trans ?_
  have hspec := mootAgentTask_spec x t.id Core.EntrySuperseded
  generalize hmid : Workflow.mootAgentTask x t.id Core.EntrySuperseded = mid at hspec
  have hw : mid.s.agentWaiters = x.s.agentWaiters.filter (·.task != t.id) := by rw [hspec]
  unfold Workflow.waitAgent
  simp only [Id.run_bind, Id.run_pure, hmid, emit_eq]
  refine KeepsStarts.of_sub rfl (fun y hy => ?_) (fun f hf => ?_) (fun ho => put_waitersOrdered ho _)
  · dsimp only
    refine mem_put_of_mem hy fun hcmp => ?_
    have hyt := waiterOrder_task hcmp
    rw [hw, List.mem_filter] at hy
    exact absurd hyt (by simpa using hy.2)
  · dsimp only
    simp only [List.mem_append]
    exact Or.inl (Or.inl hf)

/-- A loop that may leave early, read at its place in the list: it leaves early with a value `Q` holds of, or runs
to its end with one `P` holds of at the list's length. -/
theorem forIn_pos_early {α β : Type} [Inhabited α] (l : List α) (init : β) (f : α → β → Id (ForInStep β))
    (P : Nat → β → Prop) (Q : β → Prop) (h0 : P 0 init)
    (hs : ∀ n, n < l.length → ∀ b, P n b →
      (∃ b', f (l.getD n default) b = pure (ForInStep.yield b') ∧ P (n + 1) b') ∨
      (∃ b', f (l.getD n default) b = pure (ForInStep.done b') ∧ Q b')) :
    Q (forIn l init f).run ∨ P l.length (forIn l init f).run := by
  suffices key : ∀ (rest pre : List α) (b : β), pre ++ rest = l → P pre.length b →
      Q (forIn rest b f).run ∨ P l.length (forIn rest b f).run from key l [] init rfl h0
  intro rest
  induction rest with
  | nil =>
    intro pre b hl hb
    simp only [List.append_nil] at hl
    subst hl
    exact Or.inr hb
  | cons y rest ih =>
    intro pre b hl hb
    have hn : pre.length < l.length := by rw [← hl]; simp
    have hy : l.getD pre.length default = y := by rw [← hl]; simp
    rcases hs pre.length hn b hb with ⟨b', hf, hb'⟩ | ⟨b', hf, hq⟩
    · rw [hy] at hf
      rw [List.forIn_cons, hf]
      exact ih (pre ++ [y]) b' (by rw [← hl]; simp) (by simpa using hb')
    · rw [hy] at hf
      rw [List.forIn_cons, hf]
      exact Or.inl hq

/-- `setAgentWaitFailure` writes, in place, the first held start of the episode it names. -/
theorem setAgentWaitFailure_spec (st : Stepping) (episode : Core.EffectID) (failed : FailedInput) :
    setAgentWaitFailure st episode failed = st ∨
      ∃ j w, st.s.agentWaiters[j]? = some w ∧ w.episode = episode ∧
        setAgentWaitFailure st episode failed =
          { st with s.agentWaiters := st.s.agentWaiters.set j { w with start.failed := failed } } := by
  unfold setAgentWaitFailure
  simp only [Id.run_bind]
  generalize hr : (forIn st.s.agentWaiters ((none : Option Stepping), 0) _ : Id (Option Stepping × Nat)) = r
  have key : (∀ q, r.1 = some q → ∃ j w, st.s.agentWaiters[j]? = some w ∧ w.episode = episode ∧
      q = { st with s.agentWaiters := st.s.agentWaiters.set j { w with start.failed := failed } }) ∨
      (r.1 = none ∧ r.2 = st.s.agentWaiters.length) := by
    rw [← hr]
    refine forIn_pos_early st.s.agentWaiters ((none : Option Stepping), 0) _
      (fun (n : Nat) (b : Option Stepping × Nat) => b.1 = none ∧ b.2 = n)
      (fun (b : Option Stepping × Nat) => ∀ q, b.1 = some q → ∃ j w, st.s.agentWaiters[j]? = some w ∧
        w.episode = episode ∧
        q = { st with s.agentWaiters := st.s.agentWaiters.set j { w with start.failed := failed } })
      ⟨rfl, rfl⟩ ?_
    intro n hn b ⟨hb1, hb2⟩
    have hg : st.s.agentWaiters.getD n default = st.s.agentWaiters[n] := by
      rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hn, Option.getD_some]
    by_cases he : ((st.s.agentWaiters.getD n default).episode == episode) = true
    · refine Or.inr ⟨_, ite_eq_left he, fun q hq => ?_⟩
      obtain rfl := Option.some.inj hq
      refine ⟨n, st.s.agentWaiters.getD n default, by rw [hg, List.getElem?_eq_getElem hn],
        beq_iff_eq.mp he, ?_⟩
      rw [hb2]
    · exact Or.inl ⟨_, ite_eq_right he, rfl, by rw [hb2]⟩
  rcases key with hq | hp
  · split
    · rename_i q hq'
      obtain ⟨j, w, h1, h2, h3⟩ := hq q hq'
      exact Or.inr ⟨j, w, h1, h2, h3⟩
    · exact Or.inl rfl
  · split
    · rename_i q hq'
      have hc : (none : Option Stepping) = some q := hp.1.symm.trans hq'
      cases hc
    · exact Or.inl rfl

theorem setAgentWaitFailure_effects (st : Stepping) (episode : Core.EffectID) (failed : FailedInput) :
    (setAgentWaitFailure st episode failed).effects = st.effects := by
  rcases setAgentWaitFailure_spec st episode failed with h | ⟨_, _, _, _, h⟩ <;> rw [h]

/-- `setAgentWaitFailure` writes the failed input of the held start of `episode`, which an `await_agent` among the
effects holds, keeping every other held start. -/
theorem KeepsStarts.setAgentWaitFailure {a x : Stepping} {episode : Core.EffectID} {failed : FailedInput}
    (h : KeepsStarts a x) (hg : ∃ g ∈ x.effects, g.kind = EffectAwaitAgent ∧ g.id = episode) :
    KeepsStarts a (setAgentWaitFailure x episode failed) := by
  refine h.trans ?_
  rcases setAgentWaitFailure_spec x episode failed with he | ⟨j, w, hj, hwe, he⟩
  · rw [he]
    exact KeepsStarts.refl x
  · rw [he]
    refine ⟨rfl, fun f hf => ⟨f, hf, rfl⟩, fun y hy _ hmiss => ?_, fun ho => ho.set_keys hj ⟨rfl, rfl, rfl⟩⟩
    obtain ⟨k, hk⟩ := List.mem_iff_getElem?.mp hy
    by_cases hkj : k = j
    · subst hkj
      have hyw : w = y := Option.some.inj (hj.symm.trans hk)
      subst hyw
      obtain ⟨hlt, -⟩ := List.getElem?_eq_some_iff.mp hj
      obtain ⟨g, hgm, hgk, hgi⟩ := hg
      exact (hmiss { w with start.failed := failed }
        (List.mem_iff_getElem?.mpr ⟨k, List.getElem?_set_self hlt⟩)
        (Or.inr ⟨rfl, g, hgm, hgk, hgi.trans hwe.symm⟩)).elim
    · exact (hmiss y (List.mem_iff_getElem?.mpr ⟨k, by rw [List.getElem?_set_ne (Ne.symm hkj), hk]⟩)
        (HeldAs.refl _ y)).elim

/-- The return's search for the start it owed writes only that start's failed input, the start of an `await_agent`
among the effects it searches. -/
theorem KeepsStarts.markAgentWait {a q : Stepping} {from_ : Nat} {id : String} {why : FailedInput}
    (h : KeepsStarts a q) : KeepsStarts a (markAgentWait q from_ id why) := by
  unfold Workflow.markAgentWait
  refine (forIn_inv (fun r : Stepping => KeepsStarts a r ∧ r.effects = q.effects) ⟨h, rfl⟩
    fun e he r hr => ?_).1
  obtain ⟨hr, hre⟩ := hr
  simp only [markStep]
  split
  · split
    · rename_i hk
      refine ⟨KeepsStarts.setAgentWaitFailure hr ⟨e, ?_, by simpa using hk, rfl⟩, ?_⟩
      · rw [hre]
        exact List.mem_of_mem_drop (List.mem_reverse.mp he)
      · exact (setAgentWaitFailure_effects r e.id why).trans hre
    · exact ⟨hr, hre⟩
  · exact ⟨hr, hre⟩

/-! ### Through the copy's `do` blocks: the steps `adds_step` takes for `AddsOwes` (`C5Settle.lean`) -/

/-- `KeepsStarts` of the stepping a `Bool × Stepping` helper returns. -/
def KeepsP (a : Stepping) (p : Bool × Stepping) : Prop := KeepsStarts a p.2

/-- `KeepsStarts` of what a loop's pass hands on. -/
def KeepsStep (a : Stepping) : ForInStep Stepping → Prop
  | .yield y => KeepsStarts a y
  | .done y => KeepsStarts a y

/-- `KeepsStarts` of the stepping of what a pass of a loop with state `Stepping × β` hands on. -/
def KeepsStepM (a : Stepping) {β : Type} : ForInStep (Stepping × β) → Prop
  | .yield z => KeepsStarts a z.1
  | .done z => KeepsStarts a z.1

/-- `KeepsStarts` of an early return a loop may hold. -/
def OptKeeps (a : Stepping) (o : Option (Bool × Stepping)) : Prop := ∀ r, o = some r → KeepsP a r

/-- `OptKeeps` of what a pass of an early-returning loop hands on. -/
def OptKeepsStep (a : Stepping) {β : Type} : ForInStep (Option (Bool × Stepping) × β) → Prop
  | .yield z => OptKeeps a z.1
  | .done z => OptKeeps a z.1

theorem keeps_ite {a x y : Stepping} {c : Prop} [Decidable c] (hx : KeepsStarts a x) (hy : KeepsStarts a y) :
    KeepsStarts a (if c then x else y) := by
  split
  · exact hx
  · exact hy

theorem keeps_bind {a : Stepping} {m : Id Stepping} {k : Stepping → Id Stepping} (hm : KeepsStarts a m)
    (hk : ∀ y, KeepsStarts a y → KeepsStarts a (k y)) : KeepsStarts a (m >>= k) := hk _ hm

theorem keepsP_bind {a : Stepping} {m : Id Stepping} {k : Stepping → Id (Bool × Stepping)} (hm : KeepsStarts a m)
    (hk : ∀ y, KeepsStarts a y → KeepsP a (k y)) : KeepsP a (m >>= k : Id (Bool × Stepping)) := hk _ hm

theorem keeps_pure {a x : Stepping} (h : KeepsStarts a x) : KeepsStarts a (Pure.pure x : Id Stepping) := h

theorem keeps_run {a : Stepping} {x : Id Stepping} (h : KeepsStarts a x) : KeepsStarts a (Id.run x) := h

theorem keepsP_run {a : Stepping} {x : Id (Bool × Stepping)} (h : KeepsP a x) : KeepsP a (Id.run x) := h

theorem keepsP_pure {a x : Stepping} {b : Bool} (h : KeepsStarts a x) :
    KeepsP a (Pure.pure (b, x) : Id (Bool × Stepping)) := h

theorem keepsP_mk {a x : Stepping} {b : Bool} (h : KeepsStarts a x) : KeepsP a (b, x) := h

theorem keepsP_ite {a : Stepping} {x y : Id (Bool × Stepping)} {c : Prop} [Decidable c] (hx : KeepsP a x)
    (hy : KeepsP a y) : KeepsP a (if c then x else y) := by
  split
  · exact hx
  · exact hy

theorem keeps_forIn {α : Type} {a init : Stepping} {l : List α} {f : α → Stepping → Id (ForInStep Stepping)}
    (h0 : KeepsStarts a init) (hf : ∀ x ∈ l, ∀ y, KeepsStarts a y → KeepsStep a (f x y)) :
    KeepsStarts a (forIn l init f) := by
  induction l generalizing init with
  | nil => exact h0
  | cons x l ih =>
    rw [List.forIn_cons]
    have h1 := hf x List.mem_cons_self init h0
    generalize f x init = m at h1 ⊢
    cases m with
    | yield y => exact ih h1 fun b hb => hf b (List.mem_cons_of_mem _ hb)
    | done y => exact h1

theorem keeps_forIn_range {a init : Stepping} {n : Nat} {f : Nat → Stepping → Id (ForInStep Stepping)}
    (h0 : KeepsStarts a init) (hf : ∀ x, ∀ y, KeepsStarts a y → KeepsStep a (f x y)) :
    KeepsStarts a (forIn [:n] init f) := by
  rw [Std.Legacy.Range.forIn_eq_forIn_range']
  exact keeps_forIn h0 fun x _ y hy => hf x y hy

theorem keeps_forIn_fst {α β : Type} {a : Stepping} {init : Stepping × β} {l : List α}
    {f : α → Stepping × β → Id (ForInStep (Stepping × β))} (h0 : KeepsStarts a init.1)
    (hf : ∀ x ∈ l, ∀ y : Stepping × β, KeepsStarts a y.1 → KeepsStepM a (f x y)) :
    KeepsStarts a (Id.run (forIn l init f)).1 := by
  induction l generalizing init with
  | nil => exact h0
  | cons x l ih =>
    rw [List.forIn_cons]
    have h1 := hf x List.mem_cons_self init h0
    generalize f x init = m at h1 ⊢
    cases m with
    | yield y => exact ih h1 fun b hb => hf b (List.mem_cons_of_mem _ hb)
    | done y => exact h1

theorem keeps_bind_fst {β : Type} {a : Stepping} {m : Id (Stepping × β)} {k : Stepping × β → Id Stepping}
    (hm : KeepsStarts a (Id.run m).1) (hk : ∀ y : Stepping × β, KeepsStarts a y.1 → KeepsStarts a (k y)) :
    KeepsStarts a (m >>= k : Id Stepping) := hk _ hm

theorem keepsStepM_yield {β : Type} {a x : Stepping} {b : β} (h : KeepsStarts a x) :
    KeepsStepM a (Pure.pure (ForInStep.yield ⟨x, b⟩) : Id _) := h

theorem keepsStepM_done {β : Type} {a x : Stepping} {b : β} (h : KeepsStarts a x) :
    KeepsStepM a (Pure.pure (ForInStep.done ⟨x, b⟩) : Id _) := h

theorem keepsStepM_yield_var {β : Type} {a : Stepping} {y : Stepping × β} (h : KeepsStarts a y.1) :
    KeepsStepM a (Pure.pure (ForInStep.yield y) : Id _) := h

theorem keepsStepM_done_var {β : Type} {a : Stepping} {y : Stepping × β} (h : KeepsStarts a y.1) :
    KeepsStepM a (Pure.pure (ForInStep.done y) : Id _) := h

theorem keepsStep_bind {a : Stepping} {m : Id Stepping} {k : Stepping → Id (ForInStep Stepping)}
    (hm : KeepsStarts a m) (hk : ∀ y, KeepsStarts a y → KeepsStep a (k y)) :
    KeepsStep a (m >>= k : Id (ForInStep Stepping)) := hk _ hm

theorem keepsStep_yield {a y : Stepping} (h : KeepsStarts a y) :
    KeepsStep a (Pure.pure (ForInStep.yield y) : Id _) := h

theorem keepsStep_done {a y : Stepping} (h : KeepsStarts a y) : KeepsStep a (Pure.pure (ForInStep.done y) : Id _) := h

theorem keepsStep_ite {a : Stepping} {x y : Id (ForInStep Stepping)} {c : Prop} [Decidable c] (hx : KeepsStep a x)
    (hy : KeepsStep a y) : KeepsStep a (if c then x else y) := by
  split
  · exact hx
  · exact hy

theorem optKeeps_forIn {α β : Type} {a : Stepping} {init : Option (Bool × Stepping) × β} {l : List α}
    {f : α → Option (Bool × Stepping) × β → Id (ForInStep (Option (Bool × Stepping) × β))} (h0 : OptKeeps a init.1)
    (hf : ∀ x ∈ l, ∀ y : Option (Bool × Stepping) × β, OptKeeps a y.1 → OptKeepsStep a (f x y)) :
    OptKeeps a (Id.run (forIn l init f)).1 := by
  induction l generalizing init with
  | nil => exact h0
  | cons x l ih =>
    rw [List.forIn_cons]
    have h1 := hf x List.mem_cons_self init h0
    generalize f x init = m at h1 ⊢
    cases m with
    | yield y => exact ih h1 fun b hb => hf b (List.mem_cons_of_mem _ hb)
    | done y => exact h1

theorem keepsP_bind_early {β : Type} {a : Stepping} {m : Id (Option (Bool × Stepping) × β)}
    {k : Option (Bool × Stepping) × β → Id (Bool × Stepping)} (hm : OptKeeps a (Id.run m).1)
    (hk : ∀ y : Option (Bool × Stepping) × β, OptKeeps a y.1 → KeepsP a (k y)) :
    KeepsP a (m >>= k : Id (Bool × Stepping)) := hk _ hm

theorem optKeepsStep_done {β : Type} {a x : Stepping} {b : Bool} {c : β} (h : KeepsStarts a x) :
    OptKeepsStep a (Pure.pure (ForInStep.done (some (b, x), c)) : Id _) := by
  intro r hr
  cases hr
  exact h

theorem optKeepsStep_yield_none {β : Type} {a : Stepping} {c : β} :
    OptKeepsStep a (Pure.pure (ForInStep.yield (none, c)) : Id _) := by
  intro r hr
  cases hr

theorem optKeepsStep_yield_same {β : Type} {a : Stepping} {o : Option (Bool × Stepping)} {c : β}
    (h : OptKeeps a o) : OptKeepsStep a (Pure.pure (ForInStep.yield (o, c)) : Id _) := h

theorem optKeeps_some {a : Stepping} {o : Option (Bool × Stepping)} {r : Bool × Stepping} (h : OptKeeps a o)
    (hr : o = some r) : KeepsP a (Pure.pure r : Id (Bool × Stepping)) := h r hr

theorem optKeeps_none {a : Stepping} : OptKeeps a none := by
  intro r hr
  cases hr

set_option hygiene false in
open Lean Elab Tactic Meta in
/-- One step of `KeepsStarts`, `KeepsP`, `KeepsStep`, `KeepsStepM`, `OptKeeps` or `OptKeepsStep` by the head of the
term the goal names: `adds_step`'s dispatch, with the lemma `KeepsStarts.f` for each function `f` of the copy, and
the two writes of `AgentWaiters` a body names directly: a held start removed after the emit of its end
(`KeepsStarts.endAt`), and the return's rewrite of an emitted owe (`KeepsStarts.oweFailedFrom`). -/
elab "keeps_step" : tactic => withMainContext do
  let tgt := (← instantiateMVars (← getMainTarget)).consumeMData
  if tgt.isForall then
    evalTactic (← `(tactic| intros))
    return
  unless tgt.isApp do throwError "keeps_step: no step for the goal {tgt}"
  let pred := tgt.getAppFn.constName?
  unless pred == some ``Workflow.KeepsStarts || pred == some ``Workflow.KeepsP ||
      pred == some ``Workflow.KeepsStep || pred == some ``Workflow.KeepsStepM ||
      pred == some ``Workflow.OptKeeps || pred == some ``Workflow.OptKeepsStep do
    throwError "keeps_step: no step for the goal {tgt}"
  let x := tgt.appArg!.consumeMData
  if pred == some ``Workflow.KeepsStarts && tgt.appFn!.appArg!.consumeMData == x then
    evalTactic (← `(tactic| exact KeepsStarts.refl _))
    return
  if x.isFVar then
    evalTactic (← `(tactic| assumption))
    return
  if x.isLet then
    evalTactic (← `(tactic| dsimp only))
    return
  if pred == some ``Workflow.OptKeeps then
    evalTactic (← `(tactic| first | exact optKeeps_none | apply optKeeps_forIn))
    return
  if pred == some ``Workflow.KeepsStepM then
    let hd := x.getAppFn.constName?
    let y := if hd == some ``Pure.pure then x.appArg! else x
    match y.getAppFn.constName? with
    | some ``ForInStep.done =>
      evalTactic (← `(tactic| first | (apply keepsStepM_done_var; assumption) | apply keepsStepM_done))
    | some ``ForInStep.yield =>
      evalTactic (← `(tactic| first | (apply keepsStepM_yield_var; assumption) | apply keepsStepM_yield))
    | _ => evalTactic (← `(tactic| split))
    return
  if pred == some ``Workflow.OptKeepsStep then
    let y := x.appArg!
    match y.getAppFn.constName? with
    | some ``ForInStep.done => evalTactic (← `(tactic| apply optKeepsStep_done))
    | some ``ForInStep.yield =>
      evalTactic (← `(tactic| first | exact optKeepsStep_yield_none | apply optKeepsStep_yield_same))
    | _ => evalTactic (← `(tactic| split))
    return
  let n := match x with
    | .proj ``Prod 1 _ => some ``Prod.snd
    | _ => x.getAppFn.constName?
  let env ← getEnv
  let t ← (match n with
    | some ``ite =>
      if pred == some ``Workflow.KeepsStarts then `(tactic| first | apply keeps_ite | split)
      else if pred == some ``Workflow.KeepsP then `(tactic| first | apply keepsP_ite | split)
      else if pred == some ``Workflow.KeepsStep then `(tactic| first | apply keepsStep_ite | split)
      else `(tactic| split)
    | some ``dite => `(tactic| split)
    | some c =>
      if isMatcherCore env c then `(tactic| split)
      else if c == ``Bind.bind then
        if pred == some ``Workflow.KeepsP then `(tactic| first | apply keepsP_bind | apply keepsP_bind_early)
        else if pred == some ``Workflow.KeepsStep then `(tactic| apply keepsStep_bind)
        else `(tactic| first | apply keeps_bind | apply keeps_bind_fst)
      else if c == ``ForIn.forIn then `(tactic| first | apply keeps_forIn | apply keeps_forIn_range)
      else if c == ``Prod.fst then
        if x.appArg!.isFVar then `(tactic| assumption)
        else if x.appArg!.isAppOf ``Prod.mk then `(tactic| dsimp only)
        else `(tactic| apply keeps_forIn_fst)
      else if c == ``Id.run then
        if pred == some ``Workflow.KeepsP then `(tactic| apply keepsP_run) else `(tactic| apply keeps_run)
      else if c == ``Pure.pure then
        if pred == some ``Workflow.KeepsStep then
          match x.appArg!.getAppFn.constName? with
          | some ``ForInStep.yield => `(tactic| apply keepsStep_yield)
          | _ => `(tactic| apply keepsStep_done)
        else if pred == some ``Workflow.KeepsP then
          if x.appArg!.isFVar then `(tactic| (apply optKeeps_some <;> assumption)) else `(tactic| apply keepsP_pure)
        else `(tactic| apply keeps_pure)
      else if c == ``Prod.mk then `(tactic| apply keepsP_mk)
      else if c == ``Prod.snd then do
        let inner := match x with
          | .proj _ _ e => e
          | _ => x.appArg!
        match inner.getAppFn.constName? with
        | some ``Workflow.emit => `(tactic| refine KeepsStarts.emit ?_)
        | some c' =>
          let lemma := mkIdent (Name.str `Workflow.KeepsStarts c'.componentsRev.head!.toString)
          `(tactic| (show KeepsP _ _; apply $lemma))
        | none => throwError "keeps_step: no step for {x}"
      else if c == ``Workflow.Stepping.mk then
        if (x.getArg! 1).isAppOf ``Workflow.oweFailedFrom then `(tactic| apply KeepsStarts.oweFailedFrom)
        else if (x.getArg! 1).isAppOf ``List.nil then
          `(tactic| first | exact KeepsStarts.mk (KeepsStarts.refl _) rfl rfl rfl | refine KeepsStarts.mk ?_ rfl rfl rfl)
        else `(tactic| refine KeepsStarts.mk ?_ rfl rfl rfl)
      else if c == ``Workflow.removeAgentWait then
        `(tactic| refine KeepsStarts.endAt ?_
          (by first | exact Or.inr ⟨rfl, rfl, rfl, rfl, rfl⟩ | exact Or.inl ⟨rfl, rfl, rfl, rfl⟩))
      else do
        let lemma := mkIdent (Name.str `Workflow.KeepsStarts c.componentsRev.head!.toString)
        `(tactic| apply $lemma)
    | none => throwError "keeps_step: no step for {x}" : TacticM (TSyntax `tactic))
  evalTactic t

/-! ### The functions of the copy, through their bodies -/

theorem KeepsStarts.holdRetro {a x : Stepping} {ti : Nat} {t : Task} {hold : RetroHold} {n : Notice}
    (h : KeepsStarts a x) : KeepsStarts a (holdRetro x ti t hold n) := by
  ok_unfold [Workflow.holdRetro]
  repeat' keeps_step

theorem KeepsStarts.awaitChildren {a x : Stepping} {ti : Nat} {t : Task} {mb : Bool} {c : Handoff} {n : Notice}
    {reason : String} (h : KeepsStarts a x) : KeepsStarts a (awaitChildren x ti t mb c n reason) := by
  ok_unfold [Workflow.awaitChildren]
  repeat' keeps_step

theorem KeepsStarts.holdsStart {a x : Stepping} {t : Task} {mb : Bool} {c : Handoff} {n : Notice} {reason : String}
    (h : KeepsStarts a x) : KeepsP a (holdsStart x t mb c n reason) := by
  show KeepsP a _
  ok_unfold [Workflow.holdsStart]
  repeat' keeps_step

theorem KeepsStarts.takeMerge {a x : Stepping} {t : Task} {step : LineStep} {claim : String} {n : Notice}
    (h : KeepsStarts a x) : KeepsStarts a (takeMerge x t step claim n) := by
  ok_unfold [Workflow.takeMerge]
  repeat' keeps_step

theorem KeepsStarts.enterReady {a x : Stepping} {t : Task} {step : LineStep} {claim reason : String}
    {movedBack fromAgent fresh : Bool} {carried : Handoff} {ended : Notice} {failed : FailedInput}
    (h : KeepsStarts a x) :
    KeepsStarts a (enterReady x t step claim movedBack carried reason ended fromAgent failed fresh) := by
  ok_unfold [Workflow.enterReady]
  dsimp only
  gen_pre
  have hp : KeepsStarts a pre := by
    subst hpre
    repeat' keeps_step
  clear hpre
  repeat' keeps_step

/-- S3 (point 3): the held start of a stale step. -/
theorem KeepsStarts.holdRerun {a x : Stepping} {view : Task} {step : LineStep} {claim reason : String}
    (h : KeepsStarts a x) : KeepsStarts a (holdRerun x view step claim reason) := by
  ok_unfold [Workflow.holdRerun]
  repeat' keeps_step

theorem KeepsStarts.rerunStart {a x : Stepping} {view : Task} {step : LineStep} {claim reason : String}
    (h : KeepsStarts a x) : KeepsStarts a (rerunStart x view step claim reason) := by
  ok_unfold [Workflow.rerunStart]
  repeat' keeps_step

theorem KeepsStarts.oweRerun {a x : Stepping} {ti : Nat} {why : String} (h : KeepsStarts a x) :
    KeepsStarts a (oweRerun x ti why) := by
  ok_unfold [Workflow.oweRerun]
  repeat' keeps_step

theorem KeepsStarts.removeLegacyWait {a x : Stepping} {i : Nat} (h : KeepsStarts a x)
    (he : (x.s.agentWaiters.getD i default).episode = 0) : KeepsStarts a (removeAgentWait x i) := by
  refine h.trans ⟨rfl, fun f hf => ⟨f, hf, rfl⟩, ?_, ?_⟩
  · intro w hw hep hmiss
    rcases mem_removeAt i hw with hk | hk
    · exact (hmiss w hk (HeldAs.refl _ w)).elim
    · exact (hep (by rw [hk]; exact he)).elim
  · intro ho
    change WaitersOrdered (x.s.agentWaiters.take i ++ x.s.agentWaiters.drop (i + 1))
    rw [← List.eraseIdx_eq_take_drop_succ]
    exact ho.sublist (List.eraseIdx_sublist _ _)

theorem KeepsStarts.withdrawAgentWaits {a x : Stepping} {which : AgentWaiter → Bool} {by_ : Core.Withdrawal}
    (h : KeepsStarts a x) : KeepsStarts a (withdrawAgentWaits x which by_) := by
  unfold Workflow.withdrawAgentWaits
  simp only [Id.run_bind]
  refine forIn_inv (fun b : Stepping × Nat => KeepsStarts a b.1) h ?_
  intro _ _ b hb
  split
  · exact hb
  · split
    · rename_i he
      exact hb.removeLegacyWait (by simpa using he)
    · exact hb.mootAgentWait

theorem KeepsStarts.supersedeReruns {a x : Stepping} {t : Task} (h : KeepsStarts a x) :
    KeepsStarts a (supersedeReruns x t) := by
  ok_unfold [Workflow.supersedeReruns]
  repeat' keeps_step

theorem KeepsStarts.rerunAgain {a x : Stepping} {ti : Nat} {why : String} {stale : List Int64} {newCommit : Bool}
    (h : KeepsStarts a x) : KeepsStarts a (rerunAgain x ti why stale newCommit) := by
  ok_unfold [Workflow.rerunAgain]
  repeat' keeps_step

theorem KeepsStarts.markApprovalRerunUnavailable {a x : Stepping} (h : KeepsStarts a x) :
    KeepsStarts a (markApprovalRerunUnavailable x) := by
  ok_unfold [Workflow.markApprovalRerunUnavailable]
  repeat' keeps_step

theorem KeepsStarts.carryLegacyApproval {a x : Stepping} {ti : Nat} {head : String} {discarded : Bool}
    (h : KeepsStarts a x) : KeepsStarts a (carryLegacyApproval x ti head discarded) := by
  ok_unfold [Workflow.carryLegacyApproval]
  repeat' keeps_step

theorem KeepsStarts.tellMergerApproval {a x : Stepping} {ti : Nat} (h : KeepsStarts a x) :
    KeepsStarts a (tellMergerApproval x ti) := by
  ok_unfold [Workflow.tellMergerApproval]
  repeat' keeps_step

theorem KeepsStarts.checkMergerApproval {a x : Stepping} {ti : Nat} (h : KeepsStarts a x) :
    KeepsP a (checkMergerApproval x ti) := by
  ok_unfold [Workflow.checkMergerApproval, Workflow.discardUnbackedApproval]
  repeat' keeps_step

theorem KeepsStarts.tellMerger {a x : Stepping} {ti : Nat} (h : KeepsStarts a x) : KeepsStarts a (tellMerger x ti) :=
  KeepsStarts.tellMergerApproval (KeepsStarts.checkMergerApproval h)

theorem KeepsStarts.bindMergePull {a x : Stepping} {ti : Nat} (h : KeepsStarts a x) :
    KeepsStarts a (bindMergePull x ti) := by
  ok_unfold [Workflow.bindMergePull]
  repeat' keeps_step

/-- S3 (R1): what follows an entry. -/
theorem KeepsStarts.afterEntry {a x : Stepping} {t : Task} {step : LineStep} (h : KeepsStarts a x) :
    KeepsStarts a (afterEntry x t step) := by
  ok_unfold [Workflow.afterEntry]
  repeat' keeps_step

theorem KeepsStarts.enter {a x : Stepping} {t : Task} {movedBack : Bool} {carried : Handoff} {reason : String}
    {ended : Notice} {fresh : Bool} (h : KeepsStarts a x) :
    KeepsStarts a (enter x t movedBack carried reason ended fresh) := by
  ok_unfold [Workflow.enter, Workflow.prepareDeferredApprovalRerun]
  repeat' keeps_step

theorem KeepsStarts.waitAttestation {a x : Stepping} {ti : Nat} (h : KeepsStarts a x) :
    KeepsStarts a (waitAttestation x ti) := by
  ok_unfold [Workflow.waitAttestation]
  repeat' keeps_step

theorem KeepsStarts.tellInputHead {a x : Stepping} {input source verdict head : String} (h : KeepsStarts a x) :
    KeepsStarts a (tellInputHead x input source verdict head) := by
  ok_unfold [Workflow.tellInputHead]
  repeat' keeps_step

theorem KeepsStarts.queueAttestationRead {a x : Stepping} {s' : State} {t : Task} (h : KeepsStarts a x) :
    KeepsStarts a (queueAttestationRead x s' t) := by
  ok_unfold [Workflow.queueAttestationRead]
  repeat' keeps_step

theorem KeepsStarts.readForward {a x : Stepping} {t : Task} {head : String} (h : KeepsStarts a x) :
    KeepsStarts a (readForward x t head) :=
  readForward_of (P := KeepsStarts a) h (fun _ _ => KeepsStarts.emit h) t head

theorem KeepsStarts.finishPass {a x : Stepping} (h : KeepsStarts a x) : KeepsStarts a (finishPass x) := by
  ok_unfold [Workflow.finishPass]
  repeat' keeps_step

theorem KeepsStarts.finishRounds {a : Stepping} :
    ∀ {n : Nat} {x : Stepping}, KeepsStarts a x → KeepsStarts a (finishRounds n x)
  | 0, _, h => h
  | n + 1, x, h => by
    unfold Workflow.finishRounds
    have h1 := KeepsStarts.finishPass h
    dsimp only
    split
    · exact h1
    · exact KeepsStarts.finishRounds h1

theorem KeepsStarts.finishAttested {a x : Stepping} (h : KeepsStarts a x) : KeepsStarts a (finishAttested x) :=
  KeepsStarts.finishRounds h

theorem KeepsStarts.mergeAttested {a x : Stepping} {ti : Nat} (h : KeepsStarts a x) :
    KeepsP a (mergeAttested x ti) := by
  show KeepsP a _
  ok_unfold [Workflow.mergeAttested]
  repeat' keeps_step

theorem KeepsStarts.passAttested {a x : Stepping} {ti : Nat} (h : KeepsStarts a x) :
    KeepsP a (passAttested x ti) := by
  show KeepsP a _
  ok_unfold [Workflow.passAttested]
  repeat' keeps_step

theorem KeepsStarts.clearRejoinedRound {a x : Stepping} {t : Task} {place : Int64} {step : LineStep}
    (h : KeepsStarts a x) : KeepsStarts a (clearRejoinedRound x t place step) := by
  obtain ⟨rows, linked, hr⟩ := clearRejoinedRound_frame x t place step
  rw [hr]; exact h

theorem KeepsStarts.waitVerifying {a x : Stepping} {ti : Nat} (h : KeepsStarts a x) :
    KeepsStarts a (waitVerifying x ti) := by
  ok_unfold [Workflow.waitVerifying]
  repeat' keeps_step

theorem KeepsStarts.rejoinAttester {a x : Stepping} {ti : Nat} {c : Bool} (h : KeepsStarts a x) :
    KeepsStarts a (rejoinAttester x ti c) := by
  ok_unfold [Workflow.rejoinAttester]
  repeat' keeps_step

theorem KeepsStarts.moveOnWithApproval {a x : Stepping} {ti : Nat} {c : Handoff} {n : Notice} {w : StepRecord}
    {head : String} {pull : Int64} (h : KeepsStarts a x) :
    KeepsStarts a (moveOnWithApproval x ti c n w head pull) := by
  ok_unfold [Workflow.moveOnWithApproval]
  repeat' keeps_step

theorem KeepsStarts.moveOn {a x : Stepping} {ti : Nat} {c : Handoff} {n : Notice} {w : StepRecord}
    (h : KeepsStarts a x) : KeepsStarts a (moveOn x ti c n w) :=
  KeepsStarts.moveOnWithApproval h

theorem KeepsStarts.settlePass {a x : Stepping} (h : KeepsStarts a x) : KeepsStarts a (settlePass x) := by
  ok_unfold [Workflow.settlePass]
  repeat' keeps_step

theorem KeepsStarts.settleSignOffs {a x : Stepping} (h : KeepsStarts a x) : KeepsStarts a (settleSignOffs x) :=
  SignOffRest.settleSignOffs_of (KeepsStarts a)
    (fun _ _ _ _ _ _ _ _ hK => KeepsStarts.acceptedMove (KeepsStarts.moveOn hK)) x h

/-- The settle of the attestations, its round (the sign-off pass, then the attestation pass) repeated until a round
changes nothing, keeps the held starts as each pass does. -/
theorem KeepsStarts.settleAttestations {a x : Stepping} (h : KeepsStarts a x) :
    KeepsStarts a (settleAttestations x) :=
  SettleRepeat.settle_inv_of (KeepsStarts a) (fun _ hx => KeepsStarts.settlePass hx)
    (fun _ hx => KeepsStarts.settleSignOffs hx) x h

theorem KeepsStarts.releaseHeldRetro {a x : Stepping} (h : KeepsStarts a x) : KeepsStarts a (releaseHeldRetro x) := by
  ok_unfold [Workflow.releaseHeldRetro]
  repeat' keeps_step

theorem KeepsStarts.joinCarried {a x : Stepping} (h : KeepsStarts a x) : KeepsStarts a (joinCarried x) := by
  ok_unfold [Workflow.joinCarried]
  repeat' keeps_step

theorem KeepsStarts.releaseVerifying {a x : Stepping} (h : KeepsStarts a x) : KeepsStarts a (releaseVerifying x) := by
  ok_unfold [Workflow.releaseVerifying]
  repeat' keeps_step

theorem KeepsStarts.endOverRuns {a x : Stepping} {starting : Option StartPlace} (h : KeepsStarts a x) :
    KeepsStarts a (endOverRuns x starting) := by
  ok_unfold [Workflow.endOverRuns]
  repeat' keeps_step

theorem KeepsStarts.keepAttestations {a x : Stepping} {ti : Nat} {r : Report} {kept : List Attestation}
    (h : KeepsStarts a x) : KeepsStarts a (keepAttestations x ti r kept) := by
  ok_unfold [Workflow.keepAttestations]
  repeat' keeps_step

theorem KeepsStarts.mergerCompleted {a x : Stepping} {r : Report} {entry : Run} (h : KeepsStarts a x) :
    KeepsStarts a (mergerCompleted x r entry) := by
  ok_unfold [Workflow.mergerCompleted]
  repeat' keeps_step

theorem KeepsStarts.tellLateReview {a x : Stepping} {ti : Nat} {entry : Int64} {c : Handoff} {row : Row}
    (h : KeepsStarts a x) : KeepsStarts a (tellLateReview x ti entry c row) := by
  ok_unfold [Workflow.tellLateReview]
  repeat' keeps_step

theorem KeepsStarts.tellPullRequestAtAnotherHead {a x : Stepping} {t : Task} {row : Row} {pr : PullRequest}
    (h : KeepsStarts a x) : KeepsStarts a (tellPullRequestAtAnotherHead x t row pr) := by
  ok_unfold [Workflow.tellPullRequestAtAnotherHead]
  repeat' keeps_step

theorem KeepsStarts.tellStuckMergeState {a x : Stepping} {t : Task} {row : Row} {r : Round} {by_ : String}
    (h : KeepsStarts a x) : KeepsStarts a (tellStuckMergeState x t row r by_) := by
  ok_unfold [Workflow.tellStuckMergeState]
  repeat' keeps_step

theorem KeepsStarts.tellReviewerOnce {a x : Stepping} {t : Task} {row : Row} {other : Nat} {kind : String}
    {prompt : Bool} {words : String → String → String} (h : KeepsStarts a x) :
    KeepsStarts a (tellReviewerOnce x t row other kind prompt words) := by
  by_cases hp : prompt = true
  all_goals ok_unfold [Workflow.tellReviewerOnce, hp, eq_self_iff_true]
  all_goals repeat' keeps_step

theorem KeepsStarts.tellClarification {a x : Stepping} {t : Task} {row : Row} {inputs : List String}
    (h : KeepsStarts a x) : KeepsStarts a (tellClarification x t row inputs) := by
  ok_unfold [Workflow.tellClarification]
  repeat' keeps_step

theorem KeepsStarts.openRound {a x : Stepping} {ti : Nat} (h : KeepsStarts a x) :
    KeepsStarts a (openRound x ti) := by
  ok_unfold [Workflow.openRound]
  repeat' keeps_step

theorem KeepsStarts.stuckRound {a x : Stepping} {t : Task} {row : Row} {r : Round} {by_ : String}
    (h : KeepsStarts a x) : KeepsStarts a (stuckRound x t row r by_) := by
  ok_unfold [Workflow.stuckRound]
  repeat' keeps_step

theorem KeepsStarts.tellStuck {a x : Stepping} {t : Task} {row : Row} {r : Round} {by_ : String}
    (h : KeepsStarts a x) : KeepsStarts a (tellStuck x t row r by_) := by
  ok_unfold [Workflow.tellStuck]
  repeat' keeps_step

theorem KeepsStarts.tellDeferredReviewExpired {a x : Stepping} {t : Task} {row : Row} {at_ : Core.Time}
    (h : KeepsStarts a x) : KeepsStarts a (tellDeferredReviewExpired x t row at_) := by
  ok_unfold [Workflow.tellDeferredReviewExpired]
  repeat' keeps_step

theorem KeepsStarts.tellRejection {a x : Stepping} {t : Task} {row : Row} {other : Nat} {by_ : String}
    (h : KeepsStarts a x) : KeepsStarts a (tellRejection x t row other by_) := by
  unfold Workflow.tellRejection
  split
  · split
    · split
      · exact KeepsStarts.tellClarification h
      · exact h
    · exact KeepsStarts.tellReviewerOnce h
  · exact h

theorem KeepsStarts.approveAttestation {a x : Stepping} {t : Task} {row : Row} (h : KeepsStarts a x) :
    KeepsP a (approveAttestation x t row) := by
  show KeepsP a _
  ok_unfold [Workflow.approveAttestation]
  repeat' keeps_step

theorem KeepsStarts.rejectedAttestation {a x : Stepping} {t : Task} {row : Row} (h : KeepsStarts a x) :
    KeepsP a (rejectedAttestation x t row) := by
  show KeepsP a _
  ok_unfold [Workflow.rejectedAttestation]
  repeat' keeps_step

/-- One failed input's return: its entry, the rewrite of its owe's failed input, then the search for its start. -/
theorem KeepsStarts.returnInputStep {a p : Stepping} {t : Task} {row : Row} {carried : Handoff}
    {id : String} (h : KeepsStarts a p) : KeepsStarts a (returnInputStep p t row carried id) := by
  unfold Workflow.returnInputStep
  dsimp only
  split
  · exact h
  · exact KeepsStarts.markAgentWait (KeepsStarts.oweFailedFrom (KeepsStarts.enter
      (KeepsStarts.mk (KeepsStarts.leftFrom h) rfl rfl rfl)))

/-- The settle's return of a task: its entry, the rewrite of its owe's failed input, then the search for its start. -/
theorem KeepsStarts.returnMoved {a p : Stepping} {id : String} {why : FailedInput} (h : KeepsStarts a p) :
    KeepsStarts a (returnMoved p id why) := by
  unfold Workflow.returnMoved
  dsimp only
  exact KeepsStarts.markAgentWait (KeepsStarts.oweFailedFrom (KeepsStarts.enter
    (KeepsStarts.mk (KeepsStarts.leftFrom h) rfl rfl rfl)))

/-- The settle's last pass. -/
theorem KeepsStarts.returnLacking {a x : Stepping} (h : KeepsStarts a x) : KeepsStarts a (returnLacking x) := by
  rw [returnLacking_eq]
  split
  · exact h
  · refine forIn_inv (KeepsStarts a) h fun t _ p hp => ?_
    show KeepsStarts a (lackingStep x.s t p)
    unfold lackingStep
    split
    · split
      · exact KeepsStarts.waitVerifying hp
      · exact KeepsStarts.returnMoved hp
    · split
      · exact KeepsStarts.rejoinAttester hp
      · split
        · exact KeepsStarts.readForward hp
        · exact hp

/-- The return of attested work, through its trace (`returnAttested_input_trace`, `ProofsReturn.lean`): each failed
input's return is `returnInputStep`, whose search writes the failed input only into the start an `await_agent` of its
own entry holds. -/
theorem KeepsStarts.returnAttested {a x : Stepping} {ti : Nat} {c : Handoff} (h : KeepsStarts a x) :
    KeepsP a (returnAttested x ti c) := by
  show KeepsStarts a (Workflow.returnAttested x ti c).2
  by_cases hg : (!x.s.attests || implements (x.s.tasks.getD ti default) ||
      (attestedInputs x.s (x.s.tasks.getD ti default) (x.s.tasks.getD ti default).«at»).length == 0) = true
  · unfold Workflow.returnAttested
    simp only [Id.run_bind, Id.run_pure, hg, ↓reduceIte]
    exact h
  by_cases hf : (failedFor x ti).length == 0
  · unfold Workflow.returnAttested
    simp only [Id.run_bind, Id.run_pure, hg, Bool.false_eq_true, ↓reduceIte]
    simp only [failedFor] at hf
    simp only [hf, ↓reduceIte]
    exact h
  have hg' := Bool.of_not_eq_true hg
  simp only [Bool.or_eq_false_iff, Bool.not_eq_false', beq_eq_false_iff_ne, ne_eq, List.length_eq_zero_iff] at hg'
  obtain ⟨⟨ha, himp⟩, hins⟩ := hg'
  have hf' : failedFor x ti ≠ [] := by
    intro hn
    rw [hn] at hf
    exact hf rfl
  have htells : KeepsStarts a (failedTells (Workflow.waitAttestation x ti) (x.s.tasks.getD ti default)
      (toldFor x ti)) := by
    unfold failedTells
    exact forIn_inv (KeepsStarts a) (KeepsStarts.waitAttestation h) fun _ _ p hp => KeepsStarts.tellInputHead hp
  rcases Bool.eq_false_or_eq_true (aTaskVerifies x.s.tasks) with hv | hv
  -- while a task verifies the failed inputs are held, each hold writing one task's wait
  · rw [returnAttested_held_trace x ti c ha himp hins hf' hv]
    exact holdInputs_inv (KeepsStarts a) (fun _ _ hp => KeepsStarts.waitVerifying hp) _ _ htells
  · rw [returnAttested_input_trace x ti c ha himp hins hf' hv, returnInputTrace_loop]
    exact forIn_inv (KeepsStarts a) htells fun _ _ p hp => KeepsStarts.returnInputStep hp

theorem KeepsStarts.returnWork {a x : Stepping} {ti : Nat} {rt : Int64} {c : Handoff} {reason : String}
    {n : Notice} {w : StepRecord} (h : KeepsStarts a x) :
    KeepsStarts a (returnWork x ti rt c reason n w) := by
  ok_unfold [Workflow.returnWork]
  repeat' keeps_step

theorem KeepsStarts.clearReruns {a x : Stepping} {ti : Nat} (h : KeepsStarts a x) :
    KeepsStarts a (clearReruns x ti) := by
  ok_unfold [Workflow.clearReruns]
  repeat' keeps_step

theorem KeepsStarts.rerunPassed {a x : Stepping} {ti : Nat} {place : Int64} {w : StepRecord} (h : KeepsStarts a x) :
    KeepsStarts a (rerunPassed x ti place w) := by
  ok_unfold [Workflow.rerunPassed]
  repeat' keeps_step

theorem KeepsStarts.roundOpens {a x : Stepping} {ti : Nat} {by_ : String} (h : KeepsStarts a x) :
    KeepsStarts a (roundOpens x ti by_) := by
  ok_unfold [Workflow.roundOpens]
  repeat' keeps_step

/-- INFRA-6532 spec R7 (revised 2026-12-19): the completion's clear of the task's round obligation writes no held
start. -/
theorem KeepsStarts.clearRound {a x : Stepping} {ti : Nat} (h : KeepsStarts a x) :
    KeepsStarts a (clearRound x ti).2 := by
  unfold Workflow.clearRound
  split
  · exact h
  · exact KeepsStarts.mk h rfl rfl rfl

/-- The end of the round obligation emits its moot (of kind `round`, no start) and writes no held start. -/
theorem KeepsStarts.endRound {a x : Stepping} {ti : Nat} (h : KeepsStarts a x) : KeepsStarts a (endRound x ti) := by
  ok_unfold [Workflow.endRound]
  repeat' keeps_step

theorem KeepsStarts.endHold {a x : Stepping} {ti : Nat} {reason : String} {w : StepRecord} (h : KeepsStarts a x) :
    KeepsStarts a (endHold x ti reason w) := by
  ok_unfold [Workflow.endHold]
  repeat' keeps_step

theorem KeepsStarts.applyOnMain {a x : Stepping} {at' : Core.Time} {ti : Nat} {c : Handoff} {n : Notice}
    {w : StepRecord} {head : String} (h : KeepsStarts a x) : KeepsStarts a (applyOnMain x at' ti c n w head) := by
  ok_unfold [Workflow.applyOnMain]
  repeat' keeps_step

theorem KeepsStarts.settleRound {a x : Stepping} {ti : Nat} {row : Row} {by_ : String} {at' : Core.Time}
    {c : Handoff} {n : Notice} {w : StepRecord} {returnTo : Int64} (h : KeepsStarts a x) :
    KeepsStarts a (settleRound x ti row by_ at' c n w returnTo) := by
  ok_unfold [Workflow.settleRound]
  repeat' keeps_step

/-! S3: the functions of the widened `pull_request` event (the review event, the change, and the round after). -/

theorem KeepsStarts.resetApproval {a x : Stepping} {ti : Nat} {why : String} {stale : List Int64} {newCommit : Bool}
    (h : KeepsStarts a x) : KeepsStarts a (resetApproval x ti why stale newCommit) := by
  ok_unfold [Workflow.resetApproval]
  repeat' keeps_step

theorem KeepsStarts.resetOn {a x : Stepping} {ti : Nat} {o : OwnEvent} (h : KeepsStarts a x) :
    KeepsStarts a (resetOn x ti o) := by
  ok_unfold [Workflow.resetOn]
  repeat' keeps_step

theorem KeepsStarts.startApproval {a x : Stepping} {d : ReviewDecision} {rv : Review} (h : KeepsStarts a x) :
    KeepsStarts a (startApproval x d rv) := by
  ok_unfold [Workflow.startApproval]
  repeat' keeps_step

theorem KeepsStarts.decideEach {a x : Stepping} {t : Task} {rv : Review} {d : ReviewDecision} {own : Bool} {li : Nat}
    {linked : Bool} {entry : Run} (h : KeepsStarts a x) : KeepsStarts a (decideEach x t rv d own li linked entry) := by
  ok_unfold [Workflow.decideEach]
  repeat' keeps_step

theorem KeepsStarts.reviewOn {a x : Stepping} {ti : Nat} {rv : Review} (h : KeepsStarts a x) :
    KeepsStarts a (reviewOn x ti rv) := by
  ok_unfold [Workflow.reviewOn]
  repeat' keeps_step

theorem KeepsStarts.changeOn {a x : Stepping} {ti : Nat} {p : PullRequestEvent} (h : KeepsStarts a x) :
    KeepsStarts a (changeOn x ti p) := by
  ok_unfold [Workflow.changeOn]
  repeat' keeps_step

theorem KeepsStarts.roundAfter {a x : Stepping} {ti : Nat} {by_ : String} (h : KeepsStarts a x) :
    KeepsStarts a (roundAfter x ti by_) := by
  ok_unfold [Workflow.roundAfter]
  repeat' keeps_step

theorem KeepsStarts.resetForReplacement {a x : Stepping} {ti : Nat} (h : KeepsStarts a x) :
    KeepsP a (resetForReplacement x ti) := by
  ok_unfold [Workflow.resetForReplacement]
  repeat' keeps_step

theorem KeepsStarts.oweCarriedReruns {a x : Stepping} (h : KeepsStarts a x) :
    KeepsStarts a (oweCarriedReruns x) := by
  unfold Workflow.oweCarriedReruns
  generalize List.range x.s.tasks.length = indices
  induction indices generalizing x with
  | nil => exact h
  | cons ti indices ih =>
    apply ih
    unfold Workflow.oweCarriedRerun
    split
    · exact KeepsStarts.resetForReplacement h
    · split
      · exact h
      · split
        · exact h
        · exact KeepsStarts.oweRerun h

/-! ## The events -/

/-- The held starts of `s` that `out` no longer holds as they were are ended among its effects, and `out` holds its
held starts in the queue's order where `s` holds them so. -/
def KeptBy (s : State) (out : State × List Effect) : Prop :=
  (∀ w ∈ s.agentWaiters, w.episode ≠ 0 → (∀ x ∈ out.1.agentWaiters, ¬ HeldAs out.2 x w) →
    ∃ f ∈ out.2, EndsStart f s.issue w) ∧
  (WaitersOrdered s.agentWaiters → WaitersOrdered out.1.agentWaiters)

theorem keptBy_same {s S : State} (hw : S.agentWaiters = s.agentWaiters) : KeptBy s (S, []) :=
  ⟨fun w hw' _ hmiss => (hmiss w (by rw [hw]; exact hw') (HeldAs.refl _ w)).elim, fun ho => by rw [hw]; exact ho⟩

theorem keptBy_of {s : State} {a X : Stepping} (h : KeepsStarts a X) (hw : a.s.agentWaiters = s.agentWaiters)
    (hi : a.s.issue = s.issue := by rfl) : KeptBy s (X.s, X.effects) := by
  refine ⟨fun w hw' hep hmiss => ?_, fun ho => h.2.2.2 (by rw [hw]; exact ho)⟩
  have hc := h.2.2.1 w (by rw [hw]; exact hw') hep hmiss
  rw [hi] at hc
  exact hc

/-- Effects from the replacement reset precede the observation's effects, so either part can end an input wait. -/
theorem keptBy_append {a b : Stepping} {out : State × List Effect}
    (h : KeepsStarts a b) (hn : KeptBy b.s out) : KeptBy a.s (out.1, b.effects ++ out.2) := by
  refine ⟨?_, fun ho => hn.2 (h.2.2.2 ho)⟩
  intro w hw hep hmiss
  have hprefix : ∀ f ∈ b.effects, ∃ g ∈ b.effects ++ out.2, strip g = strip f :=
    fun f hf => ⟨f, List.mem_append_left _ hf, rfl⟩
  have hsuffix : ∀ f ∈ out.2, ∃ g ∈ b.effects ++ out.2, strip g = strip f :=
    fun f hf => ⟨f, List.mem_append_right _ hf, rfl⟩
  by_cases hx : ∃ x ∈ b.s.agentWaiters, HeldAs b.effects x w
  · obtain ⟨x, hx, hheld⟩ := hx
    have hk := hheld.keys
    have hend := hn.1 x hx (fun hzero => hep (by rw [← hk.2.2.2]; exact hzero)) fun y hy hyx =>
      hmiss y hy ((hyx.mono hsuffix).trans (hheld.mono hprefix))
    rw [h.1] at hend
    exact (StartEnded.congr hk hend).mono hsuffix
  · exact (h.2.2.1 w hw hep (fun x hm hh => hx ⟨x, hm, hh⟩)).mono hprefix

theorem keptBy_refuse {s : State} {a X : Stepping} {status : Int64} {code w : String} {unspent : Bool}
    (h : KeepsStarts a X) (hw : a.s.agentWaiters = s.agentWaiters) (hi : a.s.issue = s.issue := by rfl) :
    KeptBy s (refuse X status code w unspent) :=
  keptBy_of (KeepsStarts.emit
    (f := { (default : Effect) with kind := EffectRefuse, refuse := { status, code, words := w, unspent } }) h) hw hi

theorem keptBy_refuseSpent {s : State} {a X : Stepping} {r : Report} {code w : String} (h : KeepsStarts a X)
    (hw : a.s.agentWaiters = s.agentWaiters) (hi : a.s.issue = s.issue := by rfl) :
    KeptBy s (refuseSpent X r code w) :=
  keptBy_refuse (KeepsStarts.spend h) hw hi

theorem pre_keepsStarts {s : State} {t : Core.Time} {r : Report} {st : Stepping} (h : C5Reach.Pre s t r st) :
    KeepsStarts { s, effects := [], «at» := t } st := by
  induction h with
  | base row h =>
    subst h
    unfold takenWith
    exact KeepsStarts.closeOwed (KeepsStarts.mk (KeepsStarts.refl _) rfl rfl rfl)
  | keep _ _ _ ih => exact KeepsStarts.keepAttestations ih
  | merger _ _ ih => exact KeepsStarts.mergerCompleted (KeepsStarts.mk ih rfl rfl rfl)
  | plain f _ _ ih => exact KeepsStarts.emit ih
  | rows _ _ ih => exact KeepsStarts.mk ih rfl rfl rfl
  | lateReview _ _ _ _ _ ih => exact KeepsStarts.tellLateReview ih
  | pullRequest _ _ _ _ ih => exact KeepsStarts.tellPullRequestAtAnotherHead ih
  | ite _ _ iha ihb => exact keeps_ite iha ihb

theorem reachAt_keepsStarts {s : State} {t : Core.Time} {r : Report} {st : Stepping}
    (h : C5Reach.ReachAt s t r st) : KeepsStarts { s, effects := [], «at» := t } st := by
  induction h with
  | pre hp => exact pre_keepsStarts hp
  | moveOn c n w hp => exact KeepsStarts.moveOn (pre_keepsStarts hp)
  | returnWork c reason n w hp => exact KeepsStarts.returnWork (pre_keepsStarts hp)
  | settleRound row by_ at' c n w hp =>
    exact KeepsStarts.settleRound (KeepsStarts.clearRound (pre_keepsStarts hp))
  | rerunPassed place w hp => exact KeepsStarts.rerunPassed (pre_keepsStarts hp)
  | rerunReturn c reason n w hp => exact KeepsStarts.returnWork (KeepsStarts.clearReruns (pre_keepsStarts hp))
  | endRound _ ih => exact KeepsStarts.endRound ih
  | plain f _ _ ih => exact KeepsStarts.emit ih
  | ite _ _ iha ihb =>
    split
    · exact iha ‹_›
    · exact ihb ‹_›

theorem keptBy_report (s : State) (t : Core.Time) (r : Report) : KeptBy s (report s t r) := by
  rcases report_cases s r with h | h | h | h | h | h | h | h | h | ⟨hJ, hRL⟩ | h
  · rw [report_invalidReturnTo h]
    exact keptBy_refuse (KeepsStarts.refl _) rfl
  · rw [report_noRun h]
    obtain ⟨code, w, h1⟩ :=
      servesNoRun_shape (s := s) (t := t) (T := s.tasks.getD (taskIndex s.tasks r.task).1 default) (r := r)
    rw [h1]
    exact keptBy_refuse (KeepsStarts.refl _) rfl
  · obtain ⟨w, hw⟩ := report_stale (t := t) h
    rw [hw]
    exact keptBy_refuseSpent (KeepsStarts.refl _) rfl
  · obtain ⟨code, w, hw⟩ := report_noTask (t := t) h
    rw [hw]
    exact keptBy_refuseSpent (KeepsStarts.refl _) rfl
  · obtain ⟨w, hw⟩ := report_author (t := t) h
    rw [hw]
    exact keptBy_refuse (KeepsStarts.refl _) rfl
  · obtain ⟨w, hw⟩ := report_superseded (t := t) h
    rw [hw]
    exact keptBy_refuse (KeepsStarts.refl _) rfl
  · obtain ⟨code, w, hw⟩ := report_ahead (t := t) h
    rw [hw]
    exact keptBy_refuse (KeepsStarts.refl _) rfl
  · obtain ⟨w, hw⟩ := report_behind (t := t) h
    rw [hw]
    exact keptBy_refuse (keeps_ite (keeps_ite (KeepsStarts.emit (KeepsStarts.refl _))
      (KeepsStarts.owe (KeepsStarts.refl _))) (KeepsStarts.refl _)) rfl
  · obtain ⟨w, hw⟩ := report_stalePlace (t := t) h
    rw [hw]
    exact keptBy_refuse (KeepsStarts.refl _) rfl
  · rcases report_later (t := t) hJ hRL with ⟨code, w, hw⟩ | ⟨status, code, w, hw⟩
    · rw [hw]
      exact keptBy_refuseSpent (KeepsStarts.refl _) rfl
    · rw [hw]
      exact keptBy_refuse (KeepsStarts.refl _) rfl
  · obtain ⟨st, hR, hout⟩ := C5Reach.report_takenAt (t := t) h
    rw [hout]
    exact keptBy_of (KeepsStarts.settleAttestations (reachAt_keepsStarts hR)) rfl

theorem keptBy_pullRequestEvent (s : State) (t : Core.Time) (p : PullRequestEvent) :
    KeptBy s (pullRequestEvent s t p) := by
  unfold pullRequestEvent
  simp (config := { zeta := false, zetaHave := false }) only [↓zetaData, ↓pairMatch, ite_app, ite_app2, Id.run_pure,
    Id.run_bind]
  generalize hst : ({ s := { s with pullRequest := gatePull s.pullRequest p }, effects := [], «at» := t } :
    Stepping) = st0
  repeat' split
  all_goals subst hst
  all_goals first
    | exact keptBy_same rfl
    | (refine keptBy_of (a := { s := { s with pullRequest := gatePull s.pullRequest p }, effects := [], «at» := t })
         ?_ rfl
       repeat' keeps_step)

set_option maxHeartbeats 1000000 in
/-- A pull request observation keeps or ends each held start, including while it answers a deferred read. -/
theorem keptBy_roundEvent (s : State) (t : Core.Time) (p : PullRequestEvent) : KeptBy s (roundEvent s t p) := by
  unfold roundEvent
  simp (config := { zeta := false, zetaHave := false }) only [↓zetaData, ↓pairMatch, Id.run_pure, Id.run_bind]
  repeat' split
  all_goals first
    | exact keptBy_same rfl
    | exact keptBy_pullRequestEvent _ _ _
    | (refine keptBy_of (a := { s, effects := [], «at» := t }) ?_ rfl
       repeat' keeps_step)

theorem keptBy_pullRequestStep (s : State) (t : Core.Time) (p : PullRequestEvent) :
    KeptBy s (pullRequestStep s t p) := by
  let init : Stepping := { s, effects := [], «at» := t }
  let before := match taskIndex s.tasks p.task with
    | (ti, true) => (resetForReplacement init ti).2
    | (_, false) => init
  have h : KeepsStarts init before := by
    dsimp only [before]
    split
    · exact KeepsStarts.resetForReplacement (KeepsStarts.refl _)
    · exact KeepsStarts.refl _
  by_cases hreview : (p.cause == CauseReview) = true
  · simpa only [pullRequestStep, hreview, ↓reduceIte] using (keptBy_same (s := s) rfl)
  by_cases hgate : (p.cause == "") = true
  · simpa only [pullRequestStep, hreview, hgate, ↓reduceIte, before, init] using
      keptBy_append h (keptBy_pullRequestEvent before.s t p)
  · simpa only [pullRequestStep, hreview, hgate, ↓reduceIte, before, init] using
      keptBy_append h (keptBy_roundEvent before.s t p)

/-- One start pass ends each held start it starts after the emit of its end, and keeps the others: the old start loop
of `agentAvailable`, pass by pass. -/
theorem KeepsStarts.startPass {a x : Stepping} {g : Int64} {p : Option WorkPoint} (h : KeepsStarts a x) :
    KeepsStarts a (startPass x g p) := by
  unfold Workflow.startPass
  simp only [Id.run_bind, id_bind, id_pure, id_run]
  repeat' keeps_step

/-- The start passes (`startPasses`, LEGION 2026-12-19 11:23:24Z) keep what each pass keeps; `keeps_step` takes them
by this lemma. -/
theorem KeepsStarts.startPasses {a x : Stepping} {g : Int64} {p : Option WorkPoint} {n : Nat} (h : KeepsStarts a x) :
    KeepsStarts a (startPasses g p n x) :=
  StartPasses.startPasses_induct (P := KeepsStarts a) g p (fun _ hy => KeepsStarts.startPass hy) n x h

theorem keptBy_agentAvailable (s : State) (at_ : Core.Time) (g : Int64) (point : Option WorkPoint) :
    KeptBy s (agentAvailable s at_ g point) := by
  unfold agentAvailable
  split
  · exact keptBy_same rfl
  · simp only [Id.run_bind, id_bind, id_pure, id_run]
    repeat' split
    all_goals first
      | exact keptBy_same rfl
      | (refine keptBy_of (a := { s, effects := [], «at» := at_ }) ?_ rfl
         repeat' keeps_step)

theorem keptBy_awaitAgent (s : State) (t : Core.Time) (start : Owe) : KeptBy s (awaitAgent s t start) := by
  have key : ∀ (f : AgentWaiter → Option (State × List Effect) × Core.Time →
        Id (ForInStep (Option (State × List Effect) × Core.Time))) (r : State × List Effect),
      (∀ a b, (Id.run (f a b)).value.1 = none ∨ (Id.run (f a b)).value.1 = some (s, [])) →
      (Id.run (forIn s.agentWaiters ((none : Option (State × List Effect)), t) f)).1 = some r → r = (s, []) := by
    intro f r hf hr
    rcases forIn_none_or s.agentWaiters t (s, []) f hf with h0 | h0 <;> rw [hr] at h0 <;> cases h0 <;> rfl
  unfold awaitAgent
  dsimp only [Id.run, pure, bind]
  repeat' split
  all_goals first
    | exact keptBy_same rfl
    | (rename_i r hr
       have hrs := key _ r (fun w b => by
         dsimp only [Id.run, pure, bind]
         repeat' split
         all_goals dsimp only [ForInStep.value]
         all_goals first | exact Or.inl rfl | exact Or.inr rfl) hr
       subst hrs
       exact keptBy_same rfl)
    | (refine keptBy_of (a := { s, effects := [], «at» := t }) ?_ rfl
       repeat' keeps_step)

theorem KeepsStarts.moveBack {a x : Stepping} {ti : Nat} {target : Int64} {reason : String} {n : Notice}
    {w : StepRecord} (h : KeepsStarts a x) : KeepsStarts a (moveBack x ti target reason n w) := by
  ok_unfold [Workflow.moveBack]
  repeat' keeps_step

/-- A move back keeps the held starts or ends them: its refusal writes none, and its move enters the task as a move's
entry does. -/
theorem keptBy_backward (s : State) (t : Core.Time) (b : Backward) : KeptBy s (backward s t b) := by
  unfold backward
  split
  · exact keptBy_refuse (KeepsStarts.refl _) rfl
  · refine keptBy_of (a := { s, effects := [], «at» := t }) ?_ rfl
    unfold applyBackward
    dsimp only
    refine keeps_ite (KeepsStarts.moveBack ?_) (KeepsStarts.emit (KeepsStarts.moveBack ?_)) <;> split
    all_goals first
      | exact KeepsStarts.emit (KeepsStarts.mk (KeepsStarts.refl _) rfl rfl rfl)
      | exact KeepsStarts.mk (KeepsStarts.refl _) rfl rfl rfl

/-- A lost worker's point (`keepLost`) writes the lost workers alone. -/
theorem KeepsStarts.keepLost {a x : Stepping} {l : Option LostWorker} (h : KeepsStarts a x) :
    KeepsStarts a (keepLost x l) := by
  obtain ⟨lw, hk⟩ := S6Judge.keepLost_eq x l
  rw [hk]
  exact KeepsStarts.mk h rfl rfl rfl

/-- What a retry's or a lost worker's decision does keeps the held starts or ends them: a start held again ends the
task's earlier wait (`waitAgent`), a step entered holds or owes its start as a move's entry does, and an owe, a re-send
or the notice of a stop writes no wait. -/
theorem keptBy_restartOut (s : State) (t : Core.Time) (j : Restart) : KeptBy s (restartOut s t j) := by
  cases j with
  | refused status code words => exact keptBy_refuse (KeepsStarts.refl _) rfl
  | nothing => exact keptBy_same rfl
  | rehold ti start since =>
    exact keptBy_of (a := { s, effects := [], «at» := t })
      (KeepsStarts.waitAgent (KeepsStarts.forgetRunningAgent (KeepsStarts.mootOwed (KeepsStarts.refl _)))) rfl
  | reowe o lost =>
    rw [S6Judge.restartOut_reowe_eq]
    exact keptBy_of (a := { s, effects := [], «at» := t })
      (KeepsStarts.owe (KeepsStarts.keepLost (KeepsStarts.refl _))) rfl
  | resend o => exact keptBy_of (a := { s, effects := [], «at» := t }) (KeepsStarts.emit (KeepsStarts.refl _)) rfl
  | enter ti fresh reason =>
    rw [S6Judge.restartOut_enter_eq]
    exact keptBy_of (a := { s, effects := [], «at» := t }) (KeepsStarts.enter (KeepsStarts.refl _)) rfl
  | stopped o lost limit =>
    rw [S6Judge.restartOut_stopped_eq]
    exact keptBy_of (a := { s, effects := [], «at» := t })
      (KeepsStarts.emit (KeepsStarts.keepLost (KeepsStarts.refl _))) rfl
  | awaitChildren ti reason =>
    rw [S6Judge.restartOut_awaitChildren_eq]
    exact keptBy_of (a := { s, effects := [], «at» := t }) (KeepsStarts.awaitChildren (KeepsStarts.refl _)) rfl

/-- Every step of the copy keeps its input's held starts, or ends them. -/
theorem step_keptBy (s : State) (e : Event) : KeptBy s (step s e) := by
  unfold step
  by_cases h1 : (e.kind == EventReport) = true
  · simp only [h1, ↓reduceIte]
    exact keptBy_report _ _ _
  by_cases h2 : (e.kind == EventDelivered) = true
  · simp only [h1, h2, Bool.false_eq_true, ↓reduceIte]
    exact keptBy_of (KeepsStarts.closeOwed (KeepsStarts.refl _)) rfl
  by_cases h3 : (e.kind == EventPullRequest) = true
  · simp only [h1, h2, h3, Bool.false_eq_true, ↓reduceIte]
    exact keptBy_pullRequestStep _ _ _
  by_cases h4 : (e.kind == EventAgentAvailable) = true
  · simp only [h1, h2, h3, h4, Bool.false_eq_true, ↓reduceIte]
    exact keptBy_agentAvailable _ _ _ _
  by_cases h7 : (e.kind == EventAwaitAgent) = true
  · simp only [h1, h2, h3, h4, h7, Bool.false_eq_true, ↓reduceIte]
    exact keptBy_awaitAgent _ _ _
  by_cases h8 : (e.kind == EventSettle) = true
  · simp only [h1, h2, h3, h4, h7, h8, Bool.false_eq_true, ↓reduceIte]
    unfold settle
    have h := KeepsStarts.joinCarried (KeepsStarts.releaseHeldRetro (KeepsStarts.endOverRuns
      (KeepsStarts.settleAttestations (KeepsStarts.releaseVerifying (KeepsStarts.refl _)))))
    exact keptBy_of (KeepsStarts.returnLacking (KeepsStarts.oweCarriedReruns h)) rfl
  by_cases h9 : (e.kind == EventSettleStart) = true
  · simp only [h1, h2, h3, h4, h7, h8, h9, Bool.false_eq_true, ↓reduceIte]
    unfold settleStart
    exact keptBy_of (KeepsStarts.endOverRuns (KeepsStarts.refl _)) rfl
  by_cases h6 : (e.kind == EventWorkPoint && e.point.kind == "start") = true
  · simp only [h1, h2, h3, h4, h7, h8, h9, h6, Bool.false_eq_true, ↓reduceIte]
    exact keptBy_agentAvailable _ _ _ _
  by_cases h10 : (e.kind == EventSignOff) = true
  · simp only [h1, h2, h3, h4, h7, h8, h9, h6, h10, Bool.false_eq_true, ↓reduceIte]
    unfold signOff
    dsimp only
    split
    · exact keptBy_refuse (KeepsStarts.refl _) rfl
    · exact keptBy_of (a := { s, effects := [], «at» := e.«at» })
        (KeepsStarts.settleAttestations (KeepsStarts.mk (KeepsStarts.refl _) rfl rfl rfl)) rfl
  by_cases h11 : (e.kind == EventBackward) = true
  · simp only [h1, h2, h3, h4, h7, h8, h9, h6, h10, h11, Bool.false_eq_true, ↓reduceIte]
    exact keptBy_backward _ _ _
  by_cases h12 : (e.kind == EventRetry) = true
  · simp only [h1, h2, h3, h4, h7, h8, h9, h6, h10, h11, h12, Bool.false_eq_true, ↓reduceIte]
    exact keptBy_restartOut _ _ _
  by_cases h13 : (e.kind == EventWorkerLost) = true
  · simp only [h1, h2, h3, h4, h7, h8, h9, h6, h10, h11, h12, h13, Bool.false_eq_true, ↓reduceIte]
    exact keptBy_restartOut _ _ _
  · simp only [h1, h2, h3, h4, h7, h8, h9, h6, h10, h11, h12, h13, Bool.false_eq_true, ↓reduceIte]
    exact keptBy_same rfl

/-- C5 for a held start: the copy leaves no core-owned held start without its `Close` or its `Moot`. -/
theorem held_starts_kept : HeldStartsKept step := fun s e => (step_keptBy s e).1

/-- The queue's order (`doc.go:108-109`): every step of the copy leaves held starts it is given in order by (Since,
Task, Episode) in that order. -/
theorem waiters_keep_order : WaitersKeepOrder step := fun s e => (step_keptBy s e).2

/-- A step that, at one input, leaves the copy's state with `AgentWaiters` emptied and emits the copy's effects, none
of which ends a held start of the input, breaks the rule: the shape of the acceptance worker's planted W-D4 steps. -/
theorem not_heldStartsKept_of_empties {stepFn : State → Event → State × List Effect} {s : State} {e : Event}
    (hb : stepFn s e = ({ (step s e).1 with agentWaiters := [] }, (step s e).2))
    (hlost : ∃ w ∈ s.agentWaiters, w.episode ≠ 0 ∧ ∀ g ∈ (step s e).2, ¬ EndsStart g s.issue w) :
    ¬ HeldStartsKept stepFn := by
  intro h
  obtain ⟨w, hw, hep, hno⟩ := hlost
  obtain ⟨f, hf, hr⟩ := h s e w hw hep (by rw [hb]; intro x hx; exact absurd hx List.not_mem_nil)
  rw [hb] at hf
  exact hno f hf hr

namespace C5Witness

/-- Task `a`'s implementer start at place 2, held after an `AwaitAgent` (episode 1). -/
def heldImpl : State := (step busyAt2 (NewAwaitAgent 300 implStart)).1

/-- An agent-available fact of `heldImpl`'s generation. -/
def agentFree : Event := NewAgentAvailable 400 3

/-- `heldImpl` once the claim that held its agent has ended: the record's snapshot holds it no longer. -/
def heldFreed : State := { heldImpl with runningAgents := [] }

/-- `freed` with a task `c`, a copy of task `a` at place 2 that waits for nothing, and a wait of no episode of `c`'s
implementer start, of generation 3, since 100: the engine's legacy wait, before `a`'s held start (since 200). -/
def legacyC : State :=
  { freed with
    tasks := freed.tasks ++ [{ freed.tasks.getD 0 default with id := "c", wait := "" }]
    agentWaiters :=
      { freed.agentWaiters.getD 0 default with task := "c", since := 100, episode := 0, start := default } ::
        freed.agentWaiters }

/-- Task `c`'s implementer start at place 2, found busy at time 250. -/
def heldC : Event := NewAwaitAgent 250 { implStart with task := "c" }

/-- `legacyC` after `heldC`: `c`'s start held at the legacy wait's Since, before `a`'s. -/
def queued : State := (step legacyC heldC).1

end C5Witness

open C5Witness in
/-- The statement's case occurs on a reachable state: `heldImpl` holds one start, episode 1, for an agent another
task's claim runs; at `agentFree` that claim still runs, so the start stays held, and once the record's snapshot
holds it no longer (`heldFreed`) the same fact leaves no held start and closes that start, `started`. That is the
hand-on of a start held against a running claim: it waits while the claim runs and starts when it ends. -/
theorem held_starts_kept_coverage :
    heldImpl.agentWaiters.map (·.episode) = [1] ∧
    (step heldImpl agentFree).1.agentWaiters.map (·.episode) = [1] ∧
    (step heldFreed agentFree).1.agentWaiters = [] ∧
    (step heldFreed agentFree).2.any (fun f => f.kind == EffectClose && f.close.kind == "start" &&
      f.close.episode == 1 && f.close.outcome == Core.Started) = true := by
  decide +kernel

open C5Witness in
/-- The rule's case occurs with an insert inside the queue: `legacyC` holds `c`'s legacy wait (since 100) before `a`'s
held start (since 200), in order. At `heldC` (time 250) the copy holds `c`'s start from the legacy wait's Since, so it
keeps its place in the queue, before `a`'s (`doc.go:399-400`), and the queue stays in order. At an agent-available
fact the copy then starts `c`, the first of the queue, and not `a`, whose agent `c` then holds. -/
theorem waiters_keep_order_coverage :
    WaitersOrdered legacyC.agentWaiters ∧
    legacyC.agentWaiters.map (fun w => (w.task, w.since, w.episode)) = [("c", 100, 0), ("a", 200, 1)] ∧
    WaitersOrdered queued.agentWaiters ∧
    queued.agentWaiters.map (fun w => (w.task, w.since)) = [("c", 100), ("a", 200)] ∧
    queued.agentWaiters.all (·.episode != 0) = true ∧
    ((step queued agentFree).2.filter (·.kind == EffectOweTask)).map (·.owe.task) = ["c"] := by
  decide +kernel

/-! ## The axioms check -/

/-- info: 'Workflow.held_starts_kept' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms held_starts_kept
/-- info: 'Workflow.held_starts_kept_coverage' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms held_starts_kept_coverage
/-- info: 'Workflow.waiters_keep_order' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms waiters_keep_order
/-- info: 'Workflow.waiters_keep_order_coverage' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms waiters_keep_order_coverage

end Workflow
