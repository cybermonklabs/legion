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
output carries the episode). It holds under the runner's id contract: the input's held starts carry ids already minted
(at most `LastEffect`), and the step's effects carry ids above `LastEffect` (the
runner's `mintedInOrder`).

The proof is a frame, `KeepsStarts a b`: `b` keeps `a`'s issue and every effect of `a` (up to the failed input an owe
may carry, `strip`), and ends every held start of `a` it no longer holds as it was, or carries its episode as the id
of an effect (`IdSpent`), which the id contract rules out at the top (`held_starts_kept`). The functions of the copy
that write `AgentWaiters` keep it by their own lemmas: `removeAgentWait` after the emit of its end
(`KeepsStarts.endAt`, as `mootAgentWait` and `agentAvailable`'s start do) or of a wait of no episode
(`removeAgentWait_zero`), `mootAgentTask` (by `mootAgentTask_spec`), `mootAgentWaits`, `waitAgent` (which adds),
`waitMember` (which adds by the queue's `put`, which replaces a held start of equal Since, task and episode: one whose
episode is the new `await_agent`'s id, so `IdSpent`) and `setAgentWaitFailure` (which writes in place, the start of an
`await_agent` among the effects; through `markAgentWait` and the return's trace, `returnAttested_input_trace`).
`keeps_step` carries the frame through every other function by the head of each term of its body, as `adds_step`
(`C5Settle.lean`) carries `AddsOwes`.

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

open AwaitAgentRepeat (RunsOrdered putRun_ordered)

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
`Close` `started`, as a start, of its subject and episode, is among the step's effects. It holds under the runner's id
contract: every held start of the input carries an id the runner already minted (at most `LastEffect`), and every
effect the step emits carries an id above `LastEffect` (the runner's
`mintedInOrder` refuses an apply that emits an id at or below the subject's minted id). Under it a new held start's
episode is no stored one, so the queue's `put` (`Stepping.lean`), which replaces an entry its order finds equal, never
replaces another held start of the task (`waitMember` leaves the task's other members' waits in the queue). -/
def HeldStartsKept (stepFn : State → Event → State × List Effect) : Prop :=
  ∀ (s : State) (e : Event), (∀ w ∈ s.agentWaiters, w.episode ≤ s.lastEffect) →
    (∀ f ∈ (stepFn s e).2, s.lastEffect < f.id) → ∀ w ∈ s.agentWaiters, w.episode ≠ 0 →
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

/-- An effect among `effs` carries the held start `w`'s episode as its id. The runner's id contract
(`HeldStartsKept`) rules it out for a held start of the input: the input's episodes are at most its `LastEffect`, and the
step's ids are above it. Within a step it stands for the case where the queue's `put` meets a held start of the same
Since, task and episode as the one it adds (`waitMember`). -/
def IdSpent (effs : List Effect) (w : AgentWaiter) : Prop := ∃ g ∈ effs, g.id = w.episode

theorem IdSpent.mono {effs effs' : List Effect} {w : AgentWaiter}
    (hm : ∀ f ∈ effs, ∃ g ∈ effs', strip g = strip f) (h : IdSpent effs w) : IdSpent effs' w := by
  obtain ⟨f, hf, hi⟩ := h
  obtain ⟨g, hg, hs⟩ := hm f hf
  exact ⟨g, hg, (congrArg Effect.id hs).trans hi⟩

theorem IdSpent.congr {effs : List Effect} {x w : AgentWaiter} (he : x.episode = w.episode) (h : IdSpent effs x) :
    IdSpent effs w := by
  obtain ⟨f, hf, hi⟩ := h
  exact ⟨f, hf, hi.trans he⟩

private structure StartFrame (a b : Stepping) : Prop where
  runs : RunsOrdered a.s.runs → RunsOrdered b.s.runs
  alloc : ∀ L, Al L a → Al L b
  episodes : ∀ w ∈ b.s.agentWaiters,
    (∃ u ∈ a.s.agentWaiters, w.episode = u.episode) ∨ IdSpent b.effects w

private theorem StartFrame.of_sub {a b : Stepping} (hr : RunsOrdered a.s.runs → RunsOrdered b.s.runs)
    (ha : ∀ L, Al L a → Al L b) (hw : ∀ w ∈ b.s.agentWaiters, w ∈ a.s.agentWaiters) : StartFrame a b :=
  ⟨hr, ha, fun w hw' => Or.inl ⟨w, hw w hw', rfl⟩⟩

/-- `b` keeps `a`'s held starts: each held start of `a` with an episode is held in `b` as it was, or `b`'s effects end
it, or carry its episode as an id (`IdSpent`); `b` keeps `a`'s effects and the issue, and holds them in order where
`a` holds them so. -/
def KeepsStarts (a b : Stepping) : Prop :=
  b.s.issue = a.s.issue ∧ (∀ f ∈ a.effects, ∃ g ∈ b.effects, strip g = strip f) ∧
  (∀ w ∈ a.s.agentWaiters, w.episode ≠ 0 → (∀ x ∈ b.s.agentWaiters, ¬ HeldAs b.effects x w) →
    StartEnded b.effects a.s.issue w ∨ IdSpent b.effects w) ∧
  (WaitersOrdered a.s.agentWaiters → WaitersOrdered b.s.agentWaiters) ∧ StartFrame a b

theorem KeepsStarts.refl (a : Stepping) : KeepsStarts a a :=
  ⟨rfl, fun f hf => ⟨f, hf, rfl⟩, fun w hw _ hmiss => (hmiss w hw (HeldAs.refl _ w)).elim, id,
    StartFrame.of_sub id (fun _ h => h) (fun _ h => h)⟩

theorem KeepsStarts.trans {a b c : Stepping} (h1 : KeepsStarts a b) (h2 : KeepsStarts b c) : KeepsStarts a c := by
  have F : StartFrame a c := by
    let ha := h1.2.2.2.2
    let hb := h2.2.2.2.2
    refine ⟨fun hr => hb.runs (ha.runs hr), fun L h => hb.alloc L (ha.alloc L h), ?_⟩
    intro w hw
    rcases hb.episodes w hw with ⟨y, hy, he⟩ | hf
    · rcases ha.episodes y hy with ⟨u, hu, he'⟩ | hf
      · exact Or.inl ⟨u, hu, he.trans he'⟩
      · exact Or.inr ((hf.mono h2.2.1).congr he.symm)
    · exact Or.inr hf
  refine ⟨h2.1.trans h1.1, fun f hf => ?_, fun w hw hep hmiss => ?_,
    fun ho => h2.2.2.2.1 (h1.2.2.2.1 ho), F⟩
  · obtain ⟨g, hg, hs⟩ := h1.2.1 f hf
    obtain ⟨g', hg', hs'⟩ := h2.2.1 g hg
    exact ⟨g', hg', hs'.trans hs⟩
  by_cases hb : ∃ x ∈ b.s.agentWaiters, HeldAs b.effects x w
  · obtain ⟨x, hx, hxw⟩ := hb
    have hk := hxw.keys
    rcases h2.2.2.1 x hx (by rw [hk.2.2.2]; exact hep) fun y hy hyx => hmiss y hy (hyx.trans (hxw.mono h2.2.1)) with
      hc | hc
    · rw [h1.1] at hc
      exact Or.inl (hc.congr hk)
    · exact Or.inr (hc.congr hk.2.2.2)
  · rcases h1.2.2.1 w hw hep fun y hy hyw => hb ⟨y, hy, hyw⟩ with hc | hc
    · exact Or.inl (hc.mono h2.2.1)
    · exact Or.inr (hc.mono h2.2.1)

/-- A stepping that keeps the issue, every held start and every effect of `x`, and the queue's order. -/
theorem KeepsStarts.of_sub {x y : Stepping} (hi : y.s.issue = x.s.issue)
    (hw : ∀ w ∈ x.s.agentWaiters, w ∈ y.s.agentWaiters) (he : ∀ f ∈ x.effects, f ∈ y.effects)
    (ho : WaitersOrdered x.s.agentWaiters → WaitersOrdered y.s.agentWaiters) (hF : StartFrame x y) : KeepsStarts x y :=
  ⟨hi, fun f hf => ⟨f, he f hf, rfl⟩, fun w hww _ hmiss => (hmiss w (hw w hww) (HeldAs.refl _ w)).elim, ho, hF⟩

theorem KeepsStarts.of_eq {x y : Stepping} (hi : y.s.issue = x.s.issue) (hw : y.s.agentWaiters = x.s.agentWaiters)
    (he : ∃ l, y.effects = x.effects ++ l) (hr : RunsOrdered x.s.runs → RunsOrdered y.s.runs)
    (ha : ∀ L, Al L x → Al L y) : KeepsStarts x y := by
  obtain ⟨l, hl⟩ := he
  exact KeepsStarts.of_sub hi (fun w h => by rw [hw]; exact h) (fun f hf => by rw [hl]; exact List.mem_append_left _ hf)
    (fun h => by rw [hw]; exact h) (StartFrame.of_sub hr ha (fun w h => by rw [hw] at h; exact h))

/-! ### The functions that keep `AgentWaiters` -/

theorem KeepsStarts.emit {a x : Stepping} {f : Effect} (h : KeepsStarts a x) : KeepsStarts a (emit x f).2 :=
  h.trans (KeepsStarts.of_eq (by rw [emit_eq]) (by rw [emit_eq]) ⟨_, by rw [emit_eq]⟩ id (fun _ h => al_emit h))

private theorem runsOrdered_beforeWait {rs : List Run} (h : RunsOrdered rs) :
    RunsOrdered (rs.map fun r => { r with beforeWait := true }) := by
  unfold RunsOrdered at h ⊢
  rw [List.pairwise_map]
  exact h

/-- A record update that keeps the issue, the held starts and the effects. -/
theorem KeepsStarts.mk {a x : Stepping} {S : State} {E : List Effect} {t : Core.Time} {g : Option GroupTake}
    {cy : List GroupReport} (h : KeepsStarts a x)
    (he : E = x.effects) (hw : S.agentWaiters = x.s.agentWaiters) (hi : S.issue = x.s.issue)
    (hr : RunsOrdered x.s.runs → RunsOrdered S.runs := by
      intro h
      first
      | exact h
      | exact putRun_ordered h _
      | exact runsOrdered_beforeWait h)
    (hl : S.lastEffect = x.s.lastEffect := by rfl) :
    KeepsStarts a { s := S, effects := E, «at» := t, group := g, carry := cy } :=
  h.trans (KeepsStarts.of_eq hi hw ⟨[], by rw [he, List.append_nil]⟩ hr
    (fun L h => by simpa only [Al, he, hl] using h))

theorem KeepsStarts.spend {a x : Stepping} {r : Report} (h : KeepsStarts a x) : KeepsStarts a (spend x r) :=
  KeepsStarts.mk h rfl rfl rfl

theorem KeepsStarts.owe {a x : Stepping} {k : EffectKind} {o : Owe} (h : KeepsStarts a x) :
    KeepsStarts a (owe x k o) :=
  h.trans (KeepsStarts.of_eq (by rw [owe_eq]) (by rw [owe_eq]) ⟨_, by rw [owe_eq]⟩ id (fun _ h => Al.owe h))

theorem KeepsStarts.mootOwed {a x : Stepping} {m : Owed → Bool} {by_ : Core.Withdrawal} (h : KeepsStarts a x) :
    KeepsStarts a (mootOwed x m by_) :=
  h.trans (KeepsStarts.of_eq (by rw [mootOwed_eq]) (by rw [mootOwed_eq]) ⟨_, by rw [mootOwed_eq]⟩
    (by rw [mootOwed_eq]; exact id) (fun _ h => Al.mootOwed h))

theorem KeepsStarts.leftFrom {a x : Stepping} {t : Task} {d : Int64} (h : KeepsStarts a x) :
    KeepsStarts a (leftFrom x t d) := by
  unfold Workflow.leftFrom
  split
  · exact KeepsStarts.mootOwed h
  · exact h

theorem KeepsStarts.closeOwed {a x : Stepping} {m : Owed → Bool} {outcome : Core.Outcome} (h : KeepsStarts a x) :
    KeepsStarts a (closeOwed x m outcome) :=
  h.trans (KeepsStarts.of_eq (by rw [closeOwed_eq]) (by rw [closeOwed_eq]) ⟨_, by rw [closeOwed_eq]⟩
    (by rw [closeOwed_eq]; exact id) (fun _ h => Al.closeOwed h))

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
theorem KeepsStarts.oweFailedFrom {a x : Stepping} {«from» : Nat} {id : String} {place : Int64} {why : FailedInput}
    (h : KeepsStarts a x) : KeepsStarts a { x with effects := oweFailedFrom x.effects «from» id place why } := by
  have hm := (oweFailedFrom_strip x.effects «from» id (place := place) why).symm
  exact h.trans ⟨rfl, fun f hf => mem_strip hm hf, fun w hw _ hmiss => (hmiss w hw (HeldAs.refl _ w)).elim,
    (fun ho => ho), StartFrame.of_sub (fun hr => hr) (fun _ h => al_oweFailedFrom h) (fun _ h => h)⟩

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
  refine h.trans ⟨rfl, fun g hg => ⟨g, ?_, rfl⟩, fun w hw hep hmiss => ?_, fun ho => ?_,
    StartFrame.of_sub id (fun _ h => Al.removeAgentWait (al_emit h)) ?_⟩
  · simp only [removeAgentWait, emit_eq]
    exact List.mem_append_left _ hg
  · rcases mem_removeAt i hw with hk | hk
    · exact (hmiss w (by simpa only [removeAgentWait, emit_eq] using hk) (HeldAs.refl _ w)).elim
    · refine Or.inl ⟨{ f with id := x.s.lastEffect + 1 }, ?_, ?_⟩
      · simp only [removeAgentWait, emit_eq]
        exact List.mem_append_right _ (List.mem_singleton_self _)
      · rw [hk]
        exact hf
  · simp only [removeAgentWait, emit_eq]
    rw [← List.eraseIdx_eq_take_drop_succ]
    exact ho.sublist (List.eraseIdx_sublist _ _)
  · intro w hw
    simp only [removeAgentWait, emit_eq] at hw
    exact (List.mem_append.1 hw).elim List.mem_of_mem_take List.mem_of_mem_drop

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
  let y := Workflow.mootAgentTask x task by_
  let ms := startWithdrawals x.s.issue x.s.generation task by_ x.s.lastEffect x.s.agentWaiters
  have hs := mootAgentTask_spec x task by_
  have hi : y.s.issue = x.s.issue := by simp only [y, hs]
  have hw' : y.s.agentWaiters = x.s.agentWaiters.filter (·.task != task) := by simp only [y, hs]
  have he : y.effects = x.effects ++ ms := by simp only [y, hs, ms]
  have hr : y.s.runs = x.s.runs := by simp only [y, hs]
  have hy : KeepsStarts x y := by
    refine ⟨hi, fun g hg => ⟨g, ?_, rfl⟩, fun w hw hep hmiss => ?_, fun ho => ?_, ?_⟩
    · rw [he]
      exact List.mem_append_left _ hg
    · rw [he]
      by_cases ht : w.task = task
      · obtain ⟨f, hf, hEnd⟩ := startWithdrawals_ends (issue := x.s.issue) (gen := x.s.generation)
          (by_ := by_) (last := x.s.lastEffect) hw ht hep
        exact Or.inl ⟨f, List.mem_append_right _ hf, hEnd⟩
      · exact (hmiss w (by rw [hw']; exact List.mem_filter.mpr ⟨hw, by simpa using ht⟩)
          (HeldAs.refl _ w)).elim
    · rw [hw']
      exact List.Pairwise.filter _ ho
    · refine StartFrame.of_sub (by rw [hr]; exact id)
        (fun _ hAl => Al.mootAgentTask (task := task) (by_ := by_) hAl) ?_
      intro w hw
      rw [hw'] at hw
      exact (List.mem_filter.1 hw).1
  exact h.trans hy

private def waiterCmp (a b : AgentWaiter) : Ordering :=
  (compare a.since b.since).then <| (compare a.task b.task).then (compare a.episode b.episode)

/-- Equal positions in the wait queue's ordering have the same episode. -/
theorem waiterOrder_episode {x y : AgentWaiter}
    (h : ((compare x.since y.since).then <| (compare x.task y.task).then (compare x.episode y.episode)) = .eq) :
    x.episode = y.episode := by
  simp only [Ordering.then_eq_eq] at h
  exact Std.LawfulEqOrd.eq_of_compare h.2.2

private theorem KeepsStarts.putWaiter {x y : Stepping} {v : AgentWaiter} {aa op : Effect}
    (hi : y.s.issue = x.s.issue) (hr : y.s.runs = x.s.runs)
    (hq : y.s.agentWaiters = put x.s.agentWaiters v waiterCmp)
    (he : y.effects = x.effects ++ [aa] ++ [op]) (hl : y.s.lastEffect = x.s.lastEffect + 1 + 1)
    (haa : aa.id = x.s.lastEffect + 1) (hop : op.id = x.s.lastEffect + 1 + 1) (hv : aa.id = v.episode) :
    KeepsStarts x y := by
  have spent : IdSpent y.effects v := by
    refine ⟨aa, ?_, hv⟩
    rw [he]
    exact List.mem_append_left _ (List.mem_append_right _ (List.mem_singleton_self _))
  refine ⟨hi, fun f hf => ⟨f, ?_, rfl⟩, fun w hw _ hmiss => Or.inr ?_, ?_, ?_⟩
  · rw [he]
    exact List.mem_append_left _ (List.mem_append_left _ hf)
  · by_cases hcmp : waiterCmp w v = .eq
    · exact spent.congr (waiterOrder_episode hcmp).symm
    · exact (hmiss w (by rw [hq]; exact mem_put_of_mem hw hcmp) (HeldAs.refl _ w)).elim
  · intro h
    rw [hq]
    exact put_waitersOrdered h v
  · refine ⟨fun h => by rwa [hr], ?_, ?_⟩
    · intro L h
      unfold Al at h ⊢
      rw [he, hl, List.append_assoc]
      exact chainOk_append _ _ _ _ _ h (by simp [chainOk, haa, hop])
    · intro w hw
      rw [hq] at hw
      rcases (Rows.EnterExact.mem_put x.s.agentWaiters v waiterCmp).2 w hw with h | rfl
      · exact Or.inl ⟨w, h, rfl⟩
      · exact Or.inr spent

/-- `waitAgent` withdraws the task's own held starts, which `mootAgentTask` ends, and adds one, keeping the rest. -/
theorem KeepsStarts.waitAgent {a x : Stepping} {t : Task} {step : LineStep} {start : Owe} {since : Core.Time}
    (h : KeepsStarts a x) : KeepsStarts a (waitAgent x t step start since) := by
  refine (KeepsStarts.mootAgentTask (task := t.id) (by_ := Core.EntrySuperseded) h).trans ?_
  generalize hmid : Workflow.mootAgentTask x t.id Core.EntrySuperseded = mid
  unfold Workflow.waitAgent
  simp only [Id.run_bind, Id.run_pure, hmid, emit_eq]
  exact KeepsStarts.putWaiter (x := mid) rfl rfl rfl rfl rfl rfl rfl rfl

/-- A wait of no episode leaves the queue with no end to emit: it holds no start. -/
theorem KeepsStarts.removeAgentWait_zero {a x : Stepping} {i : Nat} (h : KeepsStarts a x)
    (hz : (x.s.agentWaiters.getD i default).episode = 0) : KeepsStarts a (removeAgentWait x i) := by
  refine h.trans ⟨rfl, fun g hg => ⟨g, hg, rfl⟩, fun w hw hep hmiss => ?_, fun ho => ?_,
    StartFrame.of_sub id (fun _ h => Al.removeAgentWait h) ?_⟩
  · rcases mem_removeAt i hw with hk | hk
    · exact (hmiss w (by simpa only [removeAgentWait] using hk) (HeldAs.refl _ w)).elim
    · rw [hk] at hep
      exact absurd hz hep
  · simp only [removeAgentWait]
    rw [← List.eraseIdx_eq_take_drop_succ]
    exact ho.sublist (List.eraseIdx_sublist _ _)
  · intro w hw
    change w ∈ x.s.agentWaiters.take i ++ x.s.agentWaiters.drop (i + 1) at hw
    exact (List.mem_append.1 hw).elim List.mem_of_mem_take List.mem_of_mem_drop

/-- The withdrawals of the held starts `of` names: each one leaves with its `Moot`, or holds no start. -/
theorem KeepsStarts.mootAgentWaits {a x : Stepping} {of : AgentWaiter → Bool} {by_ : Core.Withdrawal}
    (h : KeepsStarts a x) : KeepsStarts a (mootAgentWaits x of by_) := by
  unfold Workflow.mootAgentWaits
  simp only [Id.run_bind]
  refine forIn_inv (fun b : Stepping × Nat => KeepsStarts a b.1) h ?_
  intro _ _ b hb
  split
  · exact hb
  · split
    · next hz => exact hb.removeAgentWait_zero (by simpa using hz)
    · exact KeepsStarts.mootAgentWait hb

theorem KeepsStarts.mootAgentMember {a x : Stepping} {task : String} {place : Int64} {by_ : Core.Withdrawal}
    (h : KeepsStarts a x) : KeepsStarts a (mootAgentMember x task place by_) := by
  unfold Workflow.mootAgentMember
  exact KeepsStarts.mootAgentWaits h

/-- A member's wait (`waitMember`) withdraws the member's own held starts and adds one, keeping the task's other
members' waits. The queue's `put` replaces a held start equal to the new one in Since, task and episode; the new
one's episode is its `await_agent`'s id, so a held start it replaces carries the id of an effect of the step
(`IdSpent`), which the runner's id contract rules out for a held start of the input (`held_starts_kept`). -/
theorem KeepsStarts.waitMember {a x : Stepping} {t : Task} {place : Int64} {step : LineStep} {start : Owe}
    {since : Core.Time} (h : KeepsStarts a x) : KeepsStarts a (waitMember x t place step start since) := by
  refine (KeepsStarts.mootAgentMember (task := t.id) (place := place) (by_ := Core.EntrySuperseded) h).trans ?_
  generalize hmid : Workflow.mootAgentMember x t.id place Core.EntrySuperseded = mid
  unfold Workflow.waitMember
  simp only [Id.run_bind, Id.run_pure, hmid, emit_eq]
  exact KeepsStarts.putWaiter (x := mid) rfl rfl rfl rfl rfl rfl rfl rfl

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
    refine ⟨rfl, fun f hf => ⟨f, hf, rfl⟩, ?lost, fun ho => ho.set_keys hj ⟨rfl, rfl, rfl⟩,
      ⟨id, (fun _ h => h), ?frame⟩⟩
    case frame =>
      intro y hy
      obtain ⟨k, hk⟩ := List.mem_iff_getElem?.mp hy
      by_cases hkj : k = j
      · subst k
        have hlt := (List.getElem?_eq_some_iff.mp hj).1
        rw [List.getElem?_set_self hlt] at hk
        exact Or.inl ⟨w, List.mem_iff_getElem?.2 ⟨j, hj⟩, by rw [← Option.some.inj hk]⟩
      · rw [List.getElem?_set_ne (Ne.symm hkj)] at hk
        exact Or.inl ⟨y, List.mem_iff_getElem?.2 ⟨k, hk⟩, rfl⟩
    case lost =>
      intro y hy _ hmiss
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
      · have hget : (x.s.agentWaiters.set j { w with start.failed := failed })[k]? = some y := by
          rw [List.getElem?_set_ne (Ne.symm hkj)]
          exact hk
        exact (hmiss y (List.mem_iff_getElem?.mpr ⟨k, hget⟩) (HeldAs.refl _ y)).elim

/-- The return's search for the start it owed writes only that start's failed input, the start of an `await_agent`
among the effects it searches. -/
theorem KeepsStarts.markAgentWait {a q : Stepping} {from_ : Nat} {id : String} {place : Int64} {why : FailedInput}
    (h : KeepsStarts a q) : KeepsStarts a (markAgentWait q from_ id place why) := by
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

theorem KeepsStarts.awaitChildren {a x : Stepping} {ti : Nat} {t : Task} {mb : Bool} {c : Handoff} {r : String}
    {n : Notice} (h : KeepsStarts a x) : KeepsStarts a (awaitChildren x ti t mb c r n) := by
  ok_unfold [Workflow.awaitChildren]
  repeat' keeps_step

theorem KeepsStarts.holdsStart {a x : Stepping} {t : Task} {mb : Bool} {c : Handoff} {r : String} {n : Notice}
    (h : KeepsStarts a x) : KeepsP a (holdsStart x t mb c r n) := by
  show KeepsP a _
  ok_unfold [Workflow.holdsStart]
  repeat' keeps_step

theorem KeepsStarts.takeMerge {a x : Stepping} {t : Task} {step : LineStep} {claim : String} {n : Notice}
    (h : KeepsStarts a x) : KeepsStarts a (takeMerge x t step claim n) := by
  ok_unfold [Workflow.takeMerge]
  repeat' keeps_step

theorem KeepsStarts.enterReady {a x : Stepping} {t : Task} {step : LineStep} {claim reason : String}
    {movedBack fromAgent : Bool} {carried : Handoff} {ended : Notice} {failed : FailedInput} {fresh : Bool}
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

theorem KeepsStarts.enterMember {a x : Stepping} {t : Task} {p : Int64} {mb : Bool} {c : Handoff} {reason : String}
    {told : Notice} {fa : Bool} {fd : FailedInput} {fresh : Bool} (h : KeepsStarts a x) :
    KeepsStarts a (enterMember x t p mb c reason told fa fd fresh) := by
  ok_unfold [Workflow.enterMember]
  repeat' keeps_step

theorem KeepsStarts.enterMembers {a : Stepping} {t : Task} {mb : Bool} {c : Handoff} {reason : String} :
    ∀ {ps : List Int64} {x : Stepping} {told : Notice}, KeepsStarts a x →
      KeepsStarts a (enterMembers x t mb c reason ps told)
  | [], _, _, h => h
  | _ :: _, _, _, h => by
    simp only [Workflow.enterMembers]
    exact KeepsStarts.enterMembers (KeepsStarts.enterMember h)

theorem KeepsStarts.enterGroup {a x : Stepping} {t : Task} {mb : Bool} {c : Handoff} {reason : String} {n : Notice}
    (h : KeepsStarts a x) : KeepsStarts a (enterGroup x t mb c reason n) := by
  unfold Workflow.enterGroup
  exact KeepsStarts.enterMembers (KeepsStarts.mootAgentTask (KeepsStarts.mk h rfl rfl rfl))

theorem KeepsStarts.enter {a x : Stepping} {t : Task} {movedBack : Bool} {carried : Handoff} {reason : String}
    {ended : Notice} {fresh : Bool} (h : KeepsStarts a x) :
    KeepsStarts a (enter x t movedBack carried reason ended fresh) := by
  ok_unfold [Workflow.enter]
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
  rw [hr]
  exact KeepsStarts.mk h rfl rfl rfl

theorem KeepsStarts.waitVerifying {a x : Stepping} {ti : Nat} (h : KeepsStarts a x) :
    KeepsStarts a (waitVerifying x ti) := by
  ok_unfold [Workflow.waitVerifying]
  repeat' keeps_step

theorem KeepsStarts.rejoinAttester {a x : Stepping} {ti : Nat} {c : Bool} (h : KeepsStarts a x) :
    KeepsStarts a (rejoinAttester x ti c) := by
  ok_unfold [Workflow.rejoinAttester]
  repeat' keeps_step

theorem KeepsStarts.moveOn {a x : Stepping} {ti : Nat} {c : Handoff} {n : Notice} {w : StepRecord}
    (h : KeepsStarts a x) : KeepsStarts a (moveOn x ti c n w) := by
  ok_unfold [Workflow.moveOn]
  repeat' keeps_step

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

theorem KeepsStarts.tellPullRequestAtAnotherHead {a x : Stepping} {t : Task} {c : String} {pr : PullRequest}
    (h : KeepsStarts a x) : KeepsStarts a (tellPullRequestAtAnotherHead x t c pr) := by
  ok_unfold [Workflow.tellPullRequestAtAnotherHead]
  repeat' keeps_step

theorem KeepsStarts.tellStuckMergeState {a x : Stepping} {t : Task} {row : Row} {r : Round} (h : KeepsStarts a x) :
    KeepsStarts a (tellStuckMergeState x t row r) := by
  ok_unfold [Workflow.tellStuckMergeState]
  repeat' keeps_step

theorem KeepsStarts.tellReviewerOnce {a x : Stepping} {t : Task} {row : Row} {other : Nat} {kind : String}
    {words : String → String → String} (h : KeepsStarts a x) :
    KeepsStarts a (tellReviewerOnce x t row other kind words) := by
  ok_unfold [Workflow.tellReviewerOnce]
  repeat' keeps_step

theorem KeepsStarts.openRound {a x : Stepping} {ti : Nat} {w : StepRecord} (h : KeepsStarts a x) :
    KeepsStarts a (openRound x ti w) := by
  ok_unfold [Workflow.openRound]
  repeat' keeps_step

theorem KeepsStarts.stuckRound {a x : Stepping} {t : Task} {row : Row} {before r : Round} (h : KeepsStarts a x) :
    KeepsStarts a (stuckRound x t row before r) := by
  ok_unfold [Workflow.stuckRound]
  repeat' keeps_step

theorem KeepsStarts.tellRejection {a x : Stepping} {t : Task} {row : Row} {other : Nat} (h : KeepsStarts a x) :
    KeepsStarts a (tellRejection x t row other) := by
  unfold Workflow.tellRejection
  split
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
  · unfold Workflow.returnAttested Workflow.returnAttestedAt
    simp only [Id.run_bind, Id.run_pure, hg, ↓reduceIte]
    exact h
  by_cases hf : (failedFor x ti).length == 0
  · unfold Workflow.returnAttested Workflow.returnAttestedAt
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

theorem KeepsStarts.endHold {a x : Stepping} {ti : Nat} {reason : String} {w : StepRecord} (h : KeepsStarts a x) :
    KeepsStarts a (endHold x ti reason w) := by
  ok_unfold [Workflow.endHold]
  repeat' keeps_step

theorem KeepsStarts.applyOnMain {a x : Stepping} {at' : Core.Time} {ti : Nat} {c : Handoff} {n : Notice}
    {w : StepRecord} {head : String} (h : KeepsStarts a x) : KeepsStarts a (applyOnMain x at' ti c n w head) := by
  ok_unfold [Workflow.applyOnMain]
  repeat' keeps_step

theorem KeepsStarts.settleRound {a x : Stepping} {ti : Nat} {row : Row} {before : Round} {at' : Core.Time}
    {c : Handoff} {n : Notice} {w : StepRecord} (h : KeepsStarts a x) :
    KeepsStarts a (settleRound x ti row before at' c n w) := by
  ok_unfold [Workflow.settleRound]
  repeat' keeps_step

private theorem KeepsStarts.startMemberWait {a x : Stepping} {ti i : Nat} (h : KeepsStarts a x) :
    KeepsStarts a (startMemberWait x ti i) := by
  ok_unfold [Workflow.startMemberWait]
  repeat' keeps_step

private theorem KeepsStarts.startWaitingMembers {a x : Stepping} {ti : Nat} {inputWaiters : List AgentWaiter}
    (h : KeepsStarts a x) : KeepsStarts a (startWaitingMembers x ti inputWaiters) := by
  ok_unfold [Workflow.startWaitingMembers]
  repeat' keeps_step

private theorem KeepsStarts.handMembers {a : Stepping} {ti : Nat} {start : Owe} :
    ∀ (places : List Int64) (x : Stepping), KeepsStarts a x → KeepsStarts a (handMembers ti start places x)
  | [], _, h => h
  | _ :: ps, x, h => by
    simp only [Workflow.handMembers]
    split
    · exact KeepsStarts.handMembers ps x h
    · exact KeepsStarts.handMembers ps _ (KeepsStarts.enterMember h)

private theorem KeepsStarts.handGroup {a x : Stepping} {ti : Nat} {start : Owe} (h : KeepsStarts a x) :
    KeepsStarts a (handGroup x ti start) := by
  unfold Workflow.handGroup
  exact KeepsStarts.mk (KeepsStarts.handMembers _ _ (KeepsStarts.mk h rfl rfl rfl)) rfl rfl rfl

private theorem KeepsStarts.endRunStopped {a x : Stepping} {r : OpenRun} (h : KeepsStarts a x) :
    KeepsStarts a (endRunStopped x r) := by
  unfold Workflow.endRunStopped
  exact KeepsStarts.emit (keeps_ite (KeepsStarts.mootOwed h) h)

private theorem KeepsStarts.foldEndRunStopped {a : Stepping} :
    ∀ (rs : List OpenRun) (x : Stepping), KeepsStarts a x → KeepsStarts a (rs.foldl Workflow.endRunStopped x)
  | [], _, h => h
  | _ :: rs, _, h => KeepsStarts.foldEndRunStopped rs _ (KeepsStarts.endRunStopped h)

private theorem KeepsStarts.endRerunRuns {a x : Stepping} {task : String} {rs : List (MemberReport × String)}
    (h : KeepsStarts a x) : KeepsStarts a (endRerunRuns x task rs) := by
  let over := fun r : OpenRun => r.task == task && rs.any (·.1.place == r.place)
  let R := (x.s.openRuns.filter over).foldl Workflow.endRunStopped x
  have hR : KeepsStarts a R := KeepsStarts.foldEndRunStopped _ x h
  change KeepsStarts a { R with s.openRuns := R.s.openRuns.filter (fun r => !over r) }
  exact KeepsStarts.mk (x := R) hR rfl rfl rfl id rfl

private theorem KeepsStarts.rerunEach {a : Stepping} {ti : Nat} :
    ∀ (rs : List (MemberReport × String)) (x : Stepping), KeepsStarts a x → KeepsStarts a (rerunEach x ti rs)
  | [], _, h => h
  | _ :: rs, _, h => by
    simp only [Workflow.rerunEach]
    exact KeepsStarts.rerunEach rs _ (KeepsStarts.enterMember h)

private theorem KeepsStarts.rerunMembers {a x : Stepping} {ti : Nat} {reports stale : List MemberReport}
    {head : String} (h : KeepsStarts a x) : KeepsStarts a (rerunMembers x ti reports stale head) := by
  unfold Workflow.rerunMembers
  exact KeepsStarts.rerunEach _ _ (KeepsStarts.endRerunRuns (KeepsStarts.mk h rfl rfl rfl))

private theorem KeepsStarts.enterGroupAgain {a x : Stepping} {ti : Nat} {place : Int64} (h : KeepsStarts a x) :
    KeepsStarts a (enterGroupAgain x ti place) := by
  unfold Workflow.enterGroupAgain
  exact KeepsStarts.enter (KeepsStarts.mk (KeepsStarts.mootOwed h) rfl rfl rfl)

private theorem KeepsStarts.endGroupRunsLoop {a : Stepping} {t : Task} {carried : MemberReport} {target : Int64} :
    ∀ (ms : List MemberReport) (acc : Stepping × Notice × StepRecord), KeepsStarts a acc.1 →
      KeepsStarts a (endGroupRunsLoop t carried target ms acc).1
  | [], _, h => h
  | m :: ms, (x, ended, worked), h => by
    have ht : ∀ n, KeepsStarts a (if ms.isEmpty then x else Workflow.tellEnded x n) :=
      fun _ => keeps_ite h (KeepsStarts.tellEnded h)
    by_cases hp : (m.place == carried.place) = true
    · simp only [Workflow.endGroupRunsLoop, hp, ↓reduceIte]
      exact KeepsStarts.endGroupRunsLoop ms _ (ht _)
    · simp only [Workflow.endGroupRunsLoop, hp, Bool.false_eq_true, ↓reduceIte]
      exact KeepsStarts.endGroupRunsLoop ms _ (KeepsStarts.emit (ht _))

private theorem KeepsStarts.endGroupRuns {a x : Stepping} {t : Task} {reports : List MemberReport}
    {carried : MemberReport} {target : Int64} (h : KeepsStarts a x) :
    KeepsStarts a (endGroupRuns x t reports carried target).1 :=
  KeepsStarts.endGroupRunsLoop reports (x, default, default) h

private theorem KeepsStarts.endMembersHeld {a : Stepping} {t : Task} :
    ∀ (ms : List MemberReport) (x : Stepping), KeepsStarts a x → KeepsStarts a (endMembersHeld t ms x)
  | [], _, h => h
  | _ :: ms, _, h => by
    simp only [Workflow.endMembersHeld]
    exact KeepsStarts.endMembersHeld ms _ (KeepsStarts.emit h)

private theorem KeepsStarts.holdAttestedAt {a x : Stepping} {ti : Nat} {place : Int64} (h : KeepsStarts a x) :
    KeepsStarts a (holdAttestedAt x ti place).2.2.2 := by
  unfold Workflow.holdAttestedAt
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run]
  split
  · exact h
  · split
    · exact h
    · exact forIn_inv (KeepsStarts a) (KeepsStarts.waitAttestation h)
        fun _ _ _ hy => KeepsStarts.tellInputHead hy

private theorem KeepsStarts.holdMembersAttested {a : Stepping} {ti : Nat} :
    ∀ (ms : List MemberReport) (acc : Stepping × Bool × List GroupFailure), KeepsStarts a acc.1 →
      KeepsStarts a (holdMembersAttested ti ms acc).1
  | [], _, h => h
  | m :: ms, (x, held, failures), h => by
    by_cases hp : m.passed = true
    · simp only [Workflow.holdMembersAttested, hp, Bool.not_true, Bool.false_eq_true, ↓reduceIte]
      exact KeepsStarts.holdMembersAttested ms _ h
    · simp only [Workflow.holdMembersAttested, hp, Bool.not_false, ↓reduceIte, Bool.false_eq_true]
      exact KeepsStarts.holdMembersAttested ms _ (KeepsStarts.holdAttestedAt h)

private theorem KeepsStarts.returnFailedInput {a x : Stepping} {task : String} {f : GroupFailure} {c : Handoff}
    (h : KeepsStarts a x) : KeepsStarts a (returnFailedInput x task f c) := by
  rw [returnFailedInput_eq]
  exact KeepsStarts.returnInputStep h

private theorem KeepsStarts.foldReturnFailedInput {a : Stepping} {task : String} {c : Handoff} :
    ∀ (fs : List GroupFailure) (x : Stepping), KeepsStarts a x →
      KeepsStarts a (fs.foldl (fun acc f => Workflow.returnFailedInput acc task f c) x)
  | [], _, h => h
  | _ :: fs, _, h => KeepsStarts.foldReturnFailedInput fs _ (KeepsStarts.returnFailedInput h)

private theorem KeepsStarts.returnGroupAttested {a x : Stepping} {ti : Nat} {reports : List MemberReport}
    (h : KeepsStarts a x) : KeepsStarts a (returnGroupAttested x ti reports).2 := by
  unfold Workflow.returnGroupAttested
  dsimp only
  split
  · exact h
  · split
    · exact h
    · let R := Workflow.holdMembersAttested ti reports (x, false, [])
      let before : Stepping := { R.1 with carry := groupReportsOf reports }
      let returned := R.2.2.foldl
        (fun acc f => Workflow.returnFailedInput acc (x.s.tasks.getD ti default).id f
          (carriedReport (carriedOf reports true))) before
      let T := { returned.s.tasks.getD ti default with groupTaken := [], groupReturnTo := 0 }
      let out : Stepping := { returned with carry := [], s.tasks := putTask returned.s.tasks ti T }
      have hR : KeepsStarts a R.1 := KeepsStarts.holdMembersAttested reports (x, false, []) h
      have hBefore : KeepsStarts a before := KeepsStarts.mk (x := R.1) hR rfl rfl rfl id rfl
      have hReturned : KeepsStarts a returned :=
        KeepsStarts.foldReturnFailedInput R.2.2 before hBefore
      have hOut : KeepsStarts a out := KeepsStarts.mk (x := returned) hReturned rfl rfl rfl id rfl
      exact KeepsStarts.endMembersHeld reports out hOut

private theorem KeepsStarts.tellGroupFailuresOnMain {a x : Stepping} {t : Task} {reports : List MemberReport}
    (h : KeepsStarts a x) : KeepsStarts a (tellGroupFailuresOnMain x t reports) := by
  unfold Workflow.tellGroupFailuresOnMain
  refine foldl_cases (KeepsStarts a) _ ?_ reports x h
  intro y m hy
  split
  · exact hy
  · ok_unfold [Workflow.tellGroupFailureOnMain]
    repeat' keeps_step

private theorem KeepsStarts.returnGroup {a x : Stepping} {ti : Nat} {reports : List MemberReport}
    (h : KeepsStarts a x) : KeepsStarts a (returnGroup x ti reports) := by
  unfold Workflow.returnGroup
  dsimp only
  split
  · exact KeepsStarts.tellGroupFailuresOnMain h
  · split
    · exact KeepsStarts.returnGroupAttested h
    · let T := x.s.tasks.getD ti default
      let place := groupReturnTarget T (returnPlace (memberView T T.«at») 0) reports
      let carried := carriedOf reports true
      let E := Workflow.endGroupRuns x T reports (failedOwn reports carried) place
      let q : Stepping := { E.1 with
        s.tasks := putTask E.1.s.tasks ti { T with groupTaken := [], groupReturnTo := 0 }
        carry := groupReportsOf reports }
      have hE : KeepsStarts a E.1 := KeepsStarts.endGroupRuns h
      have hQ : KeepsStarts a q := KeepsStarts.mk (x := E.1) hE rfl rfl rfl id rfl
      have hR : KeepsStarts a (Workflow.returnWork q ti place (carriedReport carried)
          (rejectionOf reports) E.2.1 E.2.2) := KeepsStarts.returnWork hQ
      exact KeepsStarts.mk hR rfl rfl rfl id rfl

private theorem KeepsStarts.passGroup {a x : Stepping} {ti : Nat} {reports : List MemberReport}
    (h : KeepsStarts a x) : KeepsStarts a (passGroup x ti reports) := by
  let T := x.s.tasks.getD ti default
  let carried := carriedOf reports false
  let E := Workflow.endGroupRuns x T reports carried 0
  let q : Stepping := { E.1 with
    s.tasks := putTask E.1.s.tasks ti { T with
      groupTaken := [], groupReturnTo := 0, «at» := (reports.getLastD default).place }
    carry := groupReportsOf reports }
  have hE : KeepsStarts a E.1 := KeepsStarts.endGroupRuns h
  have hQ : KeepsStarts a q := KeepsStarts.mk (x := E.1) hE rfl rfl rfl id rfl
  have hMove : KeepsStarts a (Workflow.moveOn q ti (carriedReport carried) E.2.1 E.2.2) :=
    KeepsStarts.moveOn hQ
  exact KeepsStarts.mk hMove rfl rfl rfl id rfl

private theorem KeepsStarts.settleGroup {a x : Stepping} {ti : Nat} {inputWaiters : List AgentWaiter}
    (h : KeepsStarts a x) : KeepsStarts a (settleGroup x ti inputWaiters) := by
  unfold Workflow.settleGroup
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run]
  split
  · exact h
  split
  · exact KeepsStarts.startWaitingMembers h
  split
  · exact h
  split
  · exact KeepsStarts.rerunMembers h
  split
  · exact KeepsStarts.enterGroupAgain h
  split
  · exact KeepsStarts.returnGroup h
  split
  · exact h
  · exact KeepsStarts.passGroup h

private theorem KeepsStarts.forgetMember {a x : Stepping} {task : String} {place : Int64} (h : KeepsStarts a x) :
    KeepsStarts a (forgetMember x task place) := by
  unfold Workflow.forgetMember
  exact keeps_ite h (KeepsStarts.mk h rfl rfl rfl)

private theorem KeepsStarts.afterMemberReport {a x : Stepping} {ti : Nat} {first : Int64}
    {inputWaiters : List AgentWaiter} (h : KeepsStarts a x) :
    KeepsStarts a (afterMemberReport x ti first inputWaiters) := by
  rw [afterMemberReport_eq]
  let R := afterTake x ti first
  let g := x.group.getD { place := 0 }
  let t := memberTaskAfter (x.s.tasks.getD ti default) g first
  have hR : KeepsStarts a R := KeepsStarts.mk h rfl rfl rfl id rfl
  have hGroup : KeepsStarts a (if g.reported then
      Workflow.settleGroup (Workflow.forgetMember R t.id g.place) ti inputWaiters else R) :=
    keeps_ite (KeepsStarts.settleGroup (KeepsStarts.forgetMember hR)) hR
  exact keeps_ite (KeepsStarts.settleAttestations hGroup) hGroup

/-! ## The events -/

/-- The held starts of `s` that `out` no longer holds as they were are ended among its effects, or one of its effects
carries the start's episode as its id (`IdSpent`, which the runner's id contract rules out), and `out` holds its held
starts in the queue's order where `s` holds them so. -/
def KeptBy (s : State) (out : State × List Effect) : Prop :=
  (∀ w ∈ s.agentWaiters, w.episode ≠ 0 → (∀ x ∈ out.1.agentWaiters, ¬ HeldAs out.2 x w) →
    (∃ f ∈ out.2, EndsStart f s.issue w) ∨ IdSpent out.2 w) ∧
  (WaitersOrdered s.agentWaiters → WaitersOrdered out.1.agentWaiters) ∧
  StartFrame { s, effects := [], «at» := 0 } { s := out.1, effects := out.2, «at» := 0 }

theorem keptBy_same {s S : State} (hw : S.agentWaiters = s.agentWaiters)
    (hr : S.runs = s.runs := by rfl) (hl : S.lastEffect = s.lastEffect := by rfl) : KeptBy s (S, []) := by
  refine ⟨fun w hw' _ hmiss => (hmiss w (by rw [hw]; exact hw') (HeldAs.refl _ w)).elim,
    fun ho => by rw [hw]; exact ho, StartFrame.of_sub ?_ ?_ ?_⟩
  · intro ho; simpa only [hr] using ho
  · intro L h; simpa only [Al, hl] using h
  · intro w h; rw [hw] at h; exact h

theorem keptBy_of {s : State} {a X : Stepping} (h : KeepsStarts a X) (hw : a.s.agentWaiters = s.agentWaiters)
    (hi : a.s.issue = s.issue := by rfl) (hr : a.s.runs = s.runs := by rfl)
    (hl : a.s.lastEffect = s.lastEffect := by rfl) (he : a.effects = [] := by rfl) : KeptBy s (X.s, X.effects) := by
  let F := h.2.2.2.2
  refine ⟨fun w hw' hep hmiss => ?_, fun ho => h.2.2.2.1 (by rw [hw]; exact ho), ?_⟩
  · have hc := h.2.2.1 w (by rw [hw]; exact hw') hep hmiss
    rw [hi] at hc
    exact hc
  · refine ⟨fun ho => F.runs (by rw [hr]; exact ho), fun L ha => F.alloc L ?_, ?_⟩
    · simpa only [Al, he, hl] using ha
    · intro w hw'
      rcases F.episodes w hw' with ⟨u, hu, hwu⟩ | hf
      · exact Or.inl ⟨u, by rw [← hw]; exact hu, hwu⟩
      · exact Or.inr hf

theorem keptBy_refuse {s : State} {a X : Stepping} {status : Int64} {code w : String} {unspent : Bool}
    (h : KeepsStarts a X) (hw : a.s.agentWaiters = s.agentWaiters) (hi : a.s.issue = s.issue := by rfl)
    (hr : a.s.runs = s.runs := by rfl) (hl : a.s.lastEffect = s.lastEffect := by rfl)
    (he : a.effects = [] := by rfl) :
    KeptBy s (refuse X status code w unspent) :=
  keptBy_of (KeepsStarts.emit
    (f := { (default : Effect) with kind := EffectRefuse, refuse := { status, code, words := w, unspent } }) h)
    hw hi hr hl he

theorem keptBy_refuseSpent {s : State} {a X : Stepping} {r : Report} {code w : String} (h : KeepsStarts a X)
    (hw : a.s.agentWaiters = s.agentWaiters) (hi : a.s.issue = s.issue := by rfl)
    (hr : a.s.runs = s.runs := by rfl) (hl : a.s.lastEffect = s.lastEffect := by rfl)
    (he : a.effects = [] := by rfl) :
    KeptBy s (refuseSpent X r code w) :=
  keptBy_refuse (KeepsStarts.spend h) hw hi hr hl he

theorem pre_keepsStarts {s : State} {t : Core.Time} {r : Report} {st : Stepping} (h : C5Reach.Pre s t r st) :
    KeepsStarts { s, effects := [], «at» := t } st := by
  induction h with
  | base row g h =>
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
  | settleRound row before at' c n w hp => exact KeepsStarts.settleRound (pre_keepsStarts hp)
  | plain f _ _ ih => exact KeepsStarts.emit ih
  | ite _ _ iha ihb => exact keeps_ite iha ihb

private theorem keeps_of_out {a x y : Stepping} (e : x.out = y.out) (h : KeepsStarts a y) :
    KeepsStarts a x := by
  have hs : x.s = y.s := congrArg Prod.fst e
  have he : x.effects = y.effects := congrArg Prod.snd e
  cases x with
  | mk xt ef at_ group carry =>
    change xt = y.s at hs
    change ef = y.effects at he
    subst xt
    subst ef
    exact KeepsStarts.mk h rfl rfl rfl

private theorem keeps_refuse_on {a x y : Stepping} {status : Int64} {code w : String}
    (e : y.out = refuse x status code w) (h : KeepsStarts a x) : KeepsStarts a y :=
  keeps_of_out e (KeepsStarts.emit
    (f := { (default : Effect) with kind := EffectRefuse, refuse := { status, code, words := w } }) h)

private theorem keeps_refuseSpent_on {a x y : Stepping} {r : Report} {code w : String}
    (e : y.out = refuseSpent x r code w) (h : KeepsStarts a x) : KeepsStarts a y :=
  keeps_refuse_on e (KeepsStarts.spend h)

private theorem reportOn_keepsStarts (s : State) (t : Core.Time) (r : Report) (g : Option GroupTake) :
    KeepsStarts { s, effects := [], «at» := t } (reportOn { s, effects := [], «at» := t, group := g } r) := by
  have h0 : KeepsStarts { s, effects := [], «at» := t } { s, effects := [], «at» := t, group := g } :=
    KeepsStarts.mk (KeepsStarts.refl _) rfl rfl rfl
  rcases report_cases s r with h | h | h | h | h | h | h | h | h | ⟨hJ, hRL⟩ | h
  · exact keeps_refuse_on (reportOn_invalidReturnTo h) h0
  · obtain ⟨code, w, hout⟩ :=
      servesNoRun_shape_on (s := s) (t := t) (g := g) (T := s.tasks.getD (taskIndex s.tasks r.task).1 default) (r := r)
    exact keeps_refuse_on ((reportOn_noRun h).trans hout) h0
  · obtain ⟨w, hout⟩ := reportOn_stale (t := t) (g := g) h
    exact keeps_refuseSpent_on hout h0
  · obtain ⟨code, w, hout⟩ := reportOn_noTask (t := t) (g := g) h
    exact keeps_refuseSpent_on hout h0
  · obtain ⟨w, hout⟩ := reportOn_author (t := t) (g := g) h
    exact keeps_refuse_on hout h0
  · obtain ⟨w, hout⟩ := reportOn_superseded (t := t) (g := g) h
    exact keeps_refuse_on hout h0
  · obtain ⟨code, w, hout⟩ := reportOn_ahead (t := t) (g := g) h
    exact keeps_refuse_on hout h0
  · obtain ⟨w, hout⟩ := reportOn_behind (t := t) (g := g) h
    exact keeps_refuse_on hout (keeps_ite (keeps_ite (KeepsStarts.emit h0) (KeepsStarts.owe h0)) h0)
  · obtain ⟨w, hout⟩ := reportOn_stalePlace (t := t) (g := g) h
    exact keeps_refuse_on hout h0
  · rcases reportOn_later (t := t) (g := g) hJ hRL with ⟨code, w, hout⟩ | ⟨status, code, w, hout⟩
    · exact keeps_refuseSpent_on hout h0
    · exact keeps_refuse_on hout h0
  · cases g with
    | none =>
      obtain ⟨st, hR, hout⟩ := C5Reach.reportOn_takenAt (t := t) h
      exact keeps_of_out hout (KeepsStarts.settleAttestations (reachAt_keepsStarts hR))
    | some g =>
      obtain ⟨st, hR, hout⟩ := C5Reach.reportOn_takenAtUnder (t := t) g h
      exact keeps_of_out hout (reachAt_keepsStarts hR)

private theorem keptBy_memberReport (s : State) (t : Core.Time) (r : Report) (ti : Nat) (m : Int64) :
    KeptBy s (afterMemberReport (reportOn (memberStart s t ti m) r) ti
      (s.tasks.getD ti default).«at» s.agentWaiters).out := by
  let read := (memberStart s t ti m).s
  have hstart : KeepsStarts { s, effects := [], «at» := t } { s := read, effects := [], «at» := t } :=
    KeepsStarts.mk (KeepsStarts.refl _) rfl rfl rfl
  exact keptBy_of (KeepsStarts.afterMemberReport
    (hstart.trans (reportOn_keepsStarts read t r (some { place := m })))) rfl

theorem keptBy_report (s : State) (t : Core.Time) (r : Report) : KeptBy s (report s t r) := by
  rcases C5Frames.report_branches s t r with ⟨-, e⟩ | ⟨ti, m, -, -, -, e⟩ | ⟨ti, m, hm, h0, -, e⟩
  · rw [e]
    exact keptBy_of (reportOn_keepsStarts s t r none) rfl
  · rw [e]
    exact keptBy_memberReport s t r ti m
  · rw [e]
    by_cases hL : C5Frames.LateRead s r
    · rw [lateMember_reportOn (st := { s, effects := [], «at» := t }) (r := r) hL]
      exact keptBy_of (reportOn_keepsStarts s t r none) rfl
    · have hg : (decide (r.returnTo < 0) || r.serving == 0 || r.serving != s.generation ||
          r.generation != s.generation) = false := by
        apply Bool.eq_false_iff.mpr
        intro h
        apply hL
        simpa only [C5Frames.LateRead, Bool.or_eq_true, decide_eq_true_eq, beq_iff_eq, bne_iff_ne, or_assoc] using h
      by_cases hr : lateMemberReview s (s.tasks.getD ti default) m r = true
      · rw [lateMember_review hm h0 hg hr]
        exact keptBy_memberReport s t r ti m
      · rw [lateMember_refuse hg (by rw [reportMember_place hm h0]; exact Bool.eq_false_iff.mpr hr)]
        exact keptBy_refuse (KeepsStarts.refl _) rfl

private theorem KeepsStarts.releaseImplementation {a x : Stepping} {ti : Nat} {tell : Bool} (h : KeepsStarts a x) :
    KeepsStarts a (releaseImplementation x ti tell) := by
  ok_unfold [Workflow.releaseImplementation]
  repeat' keeps_step

private theorem KeepsStarts.releaseGroupMembers {a : Stepping} {t : Task} {ti : Nat} {tell : Bool}
    {inputWaiters : List AgentWaiter} : ∀ (places : List Int64) (x : Stepping), KeepsStarts a x →
      KeepsStarts a (releaseGroupMembers t ti tell inputWaiters places x)
  | [], _, h => KeepsStarts.settleGroup h
  | place :: places, x, h => by
    simp only [Workflow.releaseGroupMembers]
    split
    · let v := { x with
          s.tasks := putTask x.s.tasks ti (memberView (x.s.tasks.getD ti default) place)
          group := some { place } }
      have hv : KeepsStarts a v := KeepsStarts.mk h rfl rfl rfl
      have hr : KeepsStarts a (Workflow.afterMemberReport (Workflow.releaseImplementation v ti tell) ti t.«at»
          inputWaiters) :=
        KeepsStarts.afterMemberReport (KeepsStarts.releaseImplementation hv)
      split
      · exact hr
      · exact KeepsStarts.releaseGroupMembers places _ hr
    · exact KeepsStarts.releaseGroupMembers places x h

private theorem KeepsStarts.releaseGroupImplementation {a x : Stepping} {ti : Nat} {tell : Bool}
    {inputWaiters : List AgentWaiter} (h : KeepsStarts a x) :
    KeepsStarts a (releaseGroupImplementation x ti tell inputWaiters) := by
  unfold Workflow.releaseGroupImplementation
  dsimp only
  split
  · exact KeepsStarts.releaseGroupMembers _ _ h
  · exact KeepsStarts.settleGroup h

theorem keptBy_pullRequestEvent (s : State) (t : Core.Time) (p : PullRequestEvent) :
    KeptBy s (pullRequestEvent s t p) := by
  let B : Stepping := { s := { s with pullRequest := p.pullRequest }, effects := [], «at» := t }
  let ti := (taskIndex s.tasks p.task).1
  unfold pullRequestEvent
  simp (config := { zeta := false, zetaHave := false }) only [↓zetaData, ↓pairMatch, ite_app, ite_app2, Id.run_pure,
    Id.run_bind, id_pure, id_run, Stepping.out]
  by_cases hgroup : groupEvent s p = true
  · simp only [hgroup, ↓reduceIte]
    by_cases hlinger : (!s.lingers) = true
    · simp only [hlinger, ↓reduceIte]
      exact keptBy_of (KeepsStarts.releaseGroupImplementation (ti := ti) (tell := p.tells)
        (inputWaiters := s.agentWaiters) (KeepsStarts.refl B)) rfl
    · simp only [hlinger, ↓reduceIte]
      exact keptBy_same rfl
  · simp only [hgroup, Bool.false_eq_true, ↓reduceIte]
    repeat' split
    all_goals first
      | contradiction
      | exact keptBy_same rfl
      | exact keptBy_of (KeepsStarts.releaseImplementation (KeepsStarts.refl B)) rfl

macro "keeps_available_pass" : tactic => `(tactic| (
  intro _ _ x hx
  repeat' split
  all_goals dsimp only [Id.run, ForInStep.value]
  all_goals repeat' keeps_step))

theorem keptBy_agentAvailable (s : State) (at_ : Core.Time) (g : Int64) (point : Option WorkPoint) :
    KeptBy s (agentAvailable s at_ g point) := by
  let a : Stepping := { s, effects := [], «at» := at_ }
  have h0 : KeepsStarts a a := KeepsStarts.refl _
  unfold agentAvailable
  split
  · exact keptBy_same rfl
  · simp only [id_bind, id_pure, id_run]
    split
    · split
      · refine keptBy_of (a := a) (forIn_inv (fun b : Stepping × Nat => KeepsStarts a b.1) h0 ?_) rfl
        keeps_available_pass
      · refine keptBy_of (a := a) (forIn_inv (fun b : Stepping × Nat => KeepsStarts a b.1)
          (forIn_inv (fun b : Stepping × Nat => KeepsStarts a b.1) h0 ?_) ?_) rfl
        · keeps_available_pass
        · keeps_available_pass
    · split
      · exact keptBy_of h0 rfl
      · refine keptBy_of (a := a) (forIn_inv (fun b : Stepping × Nat => KeepsStarts a b.1) h0 ?_) rfl
        keeps_available_pass

theorem keptBy_awaitAgent (s : State) (t : Core.Time) (start : Owe) : KeptBy s (awaitAgent s t start) := by
  have h0 := KeepsStarts.refl ({ s, effects := [], «at» := t } : Stepping)
  rcases AwaitAgentRepeat.awaitAgent_cases s t start with h | ⟨ti, stp, -, -, -, -, h⟩ |
      ⟨ti, stp, since, -, -, -, h⟩ | ⟨ti, stp, -, -, h⟩ <;> rw [h]
  · exact keptBy_same rfl
  · exact keptBy_of (KeepsStarts.enterReady
      (KeepsStarts.mk h0 rfl rfl rfl : KeepsStarts _ { s, effects := [], «at» := t, carry := start.groupReports })) rfl
  · exact keptBy_of (KeepsStarts.waitAgent (KeepsStarts.forgetRunningAgent (KeepsStarts.mootOwed h0))) rfl
  · exact keptBy_of (KeepsStarts.handGroup h0) rfl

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
    exact keptBy_pullRequestEvent _ _ _
  by_cases h4 : (e.kind == EventAgentAvailable) = true
  · simp only [h1, h2, h3, h4, Bool.false_eq_true, ↓reduceIte]
    exact keptBy_agentAvailable _ _ _ _
  by_cases h7 : (e.kind == EventAwaitAgent) = true
  · simp only [h1, h2, h3, h4, h7, Bool.false_eq_true, ↓reduceIte]
    exact keptBy_awaitAgent _ _ _
  by_cases h8 : (e.kind == EventSettle) = true
  · simp only [h1, h2, h3, h4, h7, h8, Bool.false_eq_true, ↓reduceIte]
    unfold settle
    exact keptBy_of (KeepsStarts.returnLacking (KeepsStarts.joinCarried (KeepsStarts.releaseHeldRetro
      (KeepsStarts.endOverRuns (KeepsStarts.settleAttestations
        (KeepsStarts.releaseVerifying (KeepsStarts.refl _)))))))
      (by rfl) (by rfl)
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

/-- C5 for a held start: under the runner's id contract the copy leaves no core-owned held start without its `Close`
or its `Moot`. An effect carrying a held start's episode as its id (`IdSpent`) would be one the step emits, above
`LastEffect`, where the input's episodes are at most `LastEffect`. -/
theorem held_starts_kept : HeldStartsKept step := by
  intro s e hmint hfresh w hw hep hmiss
  rcases (step_keptBy s e).1 w hw hep hmiss with hc | ⟨g, hg, hid⟩
  · exact hc
  · have h1 := Int64.le_iff_toInt_le.mp (hmint w hw)
    have h2 := Int64.lt_iff_toInt_lt.mp (hfresh g hg)
    rw [hid] at h2
    omega

/-- The queue's order (`doc.go:108-109`): every step of the copy leaves held starts it is given in order by (Since,
Task, Episode) in that order. -/
theorem waiters_keep_order : WaitersKeepOrder step := fun s e => (step_keptBy s e).2.1

/-- Each event keeps the loader's run order: insertion uses its comparator and marking `beforeWait` preserves the key. -/
theorem step_keeps_runs_ordered (s : State) (e : Event) (h : RunsOrdered s.runs) :
    RunsOrdered (step s e).1.runs :=
  (step_keptBy s e).2.2.runs h

private theorem chainOk_numbered :
    ∀ (L : Int64) (es : List Effect) (last : Int64), chainOk L es last = true →
      last = L + Int64.ofNat es.length ∧ Rows.EnterExact.Numbered L es
  | L, [], last, h => by
    simp only [chainOk, beq_iff_eq] at h
    exact ⟨h.trans (Int64.add_zero L).symm, Rows.EnterExact.numbered_nil _⟩
  | L, f :: fs, last, h => by
    simp only [chainOk, Bool.and_eq_true, beq_iff_eq] at h
    obtain ⟨hL, hN⟩ := chainOk_numbered (L + 1) fs last h.2
    refine ⟨?_, Rows.EnterExact.numbered_append (Rows.EnterExact.numbered_singleton h.1) hN⟩
    rw [hL, List.length_cons, ← Rows.EnterExact.ofNat_succ_add]
    rw [Int64.add_assoc, Int64.add_comm 1, ← Int64.add_assoc]

/-- If the effect counter starts nonnegative and does not wrap, every held start's episode remains at or below it. -/
theorem step_keeps_idsBelow (s : State) (e : Event)
    (h : ∀ w ∈ s.agentWaiters, w.episode ≤ s.lastEffect) (h0 : 0 ≤ s.lastEffect.toInt)
    (hpos : ∀ f ∈ (step s e).2, 0 < f.id) :
    ∀ w ∈ (step s e).1.agentWaiters, w.episode ≤ (step s e).1.lastEffect := by
  let a : Stepping := { s, effects := [], «at» := 0 }
  let b : Stepping := { s := (step s e).1, effects := (step s e).2, «at» := 0 }
  have F : StartFrame a b := (step_keptBy s e).2.2
  obtain ⟨hL, hN⟩ := chainOk_numbered s.lastEffect b.effects b.s.lastEffect
    (F.alloc s.lastEffect (al_init s 0))
  have hM : Rows.EnterExact.Mints a b := by
    refine ⟨b.effects, rfl, hL, hN, ?_⟩
    intro w hw
    rcases F.episodes w hw with he | ⟨f, hf, hid⟩
    · exact Or.inl he
    · obtain ⟨k, hk, hle, hfi⟩ := hN.ids f hf
      exact Or.inr ⟨k, hk, hle, hid.symm.trans hfi⟩
  exact Rows.EnterExact.idsBelow_mints (a := a) (b := b) h hM h0
    (hM.room h0 (by simpa only [a, b, List.length_nil, List.drop_zero] using hpos))

/-- info: 'Workflow.step_keeps_runs_ordered' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms step_keeps_runs_ordered
/-- info: 'Workflow.step_keeps_idsBelow' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms step_keeps_idsBelow

/-- The loader's nonzero-episode clause (`HeldStartsOwned`) survives each step. Every output hold keeps an input
episode or takes the id of an effect the step emitted. -/
theorem step_keeps_nonzero_episodes (s : State) (e : Event)
    (owned : ∀ w ∈ s.agentWaiters, w.episode ≠ 0) (positive : ∀ f ∈ (step s e).2, 0 < f.id) :
    ∀ w ∈ (step s e).1.agentWaiters, w.episode ≠ 0 := by
  intro w hw
  rcases (step_keptBy s e).2.2.episodes w hw with ⟨old, ho, he⟩ | ⟨f, hf, he⟩
  · rw [he]
    exact owned old ho
  · rw [← he]
    intro hz
    have hp := positive f hf
    rw [hz] at hp
    exact (by decide : ¬ ((0 : Int64) < 0)) hp

/-- info: 'Workflow.step_keeps_nonzero_episodes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms step_keeps_nonzero_episodes

/-- A step that, at one input, leaves the copy's state with `AgentWaiters` emptied and emits the copy's effects, none
of which ends a held start of the input, breaks the rule: the shape of the acceptance worker's planted W-D4 steps. -/
theorem not_heldStartsKept_of_empties {stepFn : State → Event → State × List Effect} {s : State} {e : Event}
    (hb : stepFn s e = ({ (step s e).1 with agentWaiters := [] }, (step s e).2))
    (hlost : ∃ w ∈ s.agentWaiters, w.episode ≠ 0 ∧ ∀ g ∈ (step s e).2, ¬ EndsStart g s.issue w)
    (hmint : ∀ w ∈ s.agentWaiters, w.episode ≤ s.lastEffect) (hfresh : ∀ f ∈ (step s e).2, s.lastEffect < f.id) :
    ¬ HeldStartsKept stepFn := by
  intro h
  obtain ⟨w, hw, hep, hno⟩ := hlost
  obtain ⟨f, hf, hr⟩ := h s e hmint (by rw [hb]; exact hfresh) w hw hep
    (by rw [hb]; intro x hx; exact absurd hx List.not_mem_nil)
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
