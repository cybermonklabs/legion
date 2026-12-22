import Cores.ProgressLine.Workflow.C5Answers
import Cores.ProgressLine.Workflow.C5Settle
import Cores.ProgressLine.Workflow.C5Queue
import Cores.ProgressLine.Workflow.CoverSpec

namespace ProgressLine
open _root_.Workflow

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

theorem HeldAs.refl (effs : List Effect) (w : AgentWaiter) : HeldAs effs w w := by sorry

/-- A held start as it was keeps the fields its subject and episode read. -/
theorem HeldAs.keys {effs : List Effect} {x w : AgentWaiter} (h : HeldAs effs x w) :
    x.task = w.task ∧ x.place = w.place ∧ x.role = w.role ∧ x.episode = w.episode := by sorry

theorem HeldAs.trans {effs : List Effect} {y x w : AgentWaiter} (h1 : HeldAs effs y x) (h2 : HeldAs effs x w) :
    HeldAs effs y w := by sorry

/-- A held start as it was over effects kept up to `strip` is one over the effects that keep them. -/
theorem HeldAs.mono {effs effs' : List Effect} {x w : AgentWaiter}
    (hm : ∀ f ∈ effs, ∃ g ∈ effs', strip g = strip f) (h : HeldAs effs x w) : HeldAs effs' x w := by sorry

theorem EndsStart.congr {f : Effect} {issue : String} {x w : AgentWaiter}
    (hk : x.task = w.task ∧ x.place = w.place ∧ x.role = w.role ∧ x.episode = w.episode)
    (h : EndsStart f issue x) : EndsStart f issue w := by sorry

/-! ## The frame -/

/-- `effs` end the held start `w` of the issue `issue`. -/
def StartEnded (effs : List Effect) (issue : String) (w : AgentWaiter) : Prop := ∃ f ∈ effs, EndsStart f issue w

theorem StartEnded.mono {effs effs' : List Effect} {issue : String} {w : AgentWaiter}
    (hm : ∀ f ∈ effs, ∃ g ∈ effs', strip g = strip f) (h : StartEnded effs issue w) : StartEnded effs' issue w := by sorry

theorem StartEnded.congr {effs : List Effect} {issue : String} {x w : AgentWaiter}
    (hk : x.task = w.task ∧ x.place = w.place ∧ x.role = w.role ∧ x.episode = w.episode)
    (h : StartEnded effs issue x) : StartEnded effs issue w := by sorry

/-- `b` keeps `a`'s issue and every effect of `a`, up to the failed input an owe may carry (`strip`), ends every
core-owned held start of `a` that it no longer holds as it was, and holds its held starts in the queue's order where
`a` holds them so. -/
def KeepsStarts (a b : Stepping) : Prop :=
  b.s.issue = a.s.issue ∧ (∀ f ∈ a.effects, ∃ g ∈ b.effects, strip g = strip f) ∧
  (∀ w ∈ a.s.agentWaiters, w.episode ≠ 0 → (∀ x ∈ b.s.agentWaiters, ¬ HeldAs b.effects x w) →
    StartEnded b.effects a.s.issue w) ∧
  (WaitersOrdered a.s.agentWaiters → WaitersOrdered b.s.agentWaiters)

theorem KeepsStarts.refl (a : Stepping) : KeepsStarts a a := by sorry

theorem KeepsStarts.trans {a b c : Stepping} (h1 : KeepsStarts a b) (h2 : KeepsStarts b c) : KeepsStarts a c := by sorry

/-- A stepping that keeps the issue, every held start and every effect of `x`, and the queue's order. -/
theorem KeepsStarts.of_sub {x y : Stepping} (hi : y.s.issue = x.s.issue)
    (hw : ∀ w ∈ x.s.agentWaiters, w ∈ y.s.agentWaiters) (he : ∀ f ∈ x.effects, f ∈ y.effects)
    (ho : WaitersOrdered x.s.agentWaiters → WaitersOrdered y.s.agentWaiters) : KeepsStarts x y := by sorry

theorem KeepsStarts.of_eq {x y : Stepping} (hi : y.s.issue = x.s.issue) (hw : y.s.agentWaiters = x.s.agentWaiters)
    (he : ∃ l, y.effects = x.effects ++ l) : KeepsStarts x y := by sorry

/-! ### The functions that keep `AgentWaiters` -/

theorem KeepsStarts.emit {a x : Stepping} {f : Effect} (h : KeepsStarts a x) : KeepsStarts a (emit x f).2 := by sorry

/-- A record update that keeps the issue, the held starts and the effects. -/
theorem KeepsStarts.mk {a x : Stepping} {S : State} {E : List Effect} {t : Core.Time} (h : KeepsStarts a x)
    (he : E = x.effects) (hw : S.agentWaiters = x.s.agentWaiters) (hi : S.issue = x.s.issue) :
    KeepsStarts a { s := S, effects := E, «at» := t } := by sorry

theorem KeepsStarts.spend {a x : Stepping} {r : Report} (h : KeepsStarts a x) : KeepsStarts a (spend x r) := by sorry

theorem KeepsStarts.owe {a x : Stepping} {k : EffectKind} {o : Owe} (h : KeepsStarts a x) :
    KeepsStarts a (owe x k o) := by sorry

theorem KeepsStarts.mootOwed {a x : Stepping} {m : Owed → Bool} {by_ : Core.Withdrawal} (h : KeepsStarts a x) :
    KeepsStarts a (mootOwed x m by_) := by sorry

theorem KeepsStarts.leftFrom {a x : Stepping} {t : Task} {d : Int64} (h : KeepsStarts a x) :
    KeepsStarts a (leftFrom x t d) := by sorry

theorem KeepsStarts.closeOwed {a x : Stepping} {m : Owed → Bool} {outcome : Core.Outcome} (h : KeepsStarts a x) :
    KeepsStarts a (closeOwed x m outcome) := by sorry

theorem KeepsStarts.tellEnded {a x : Stepping} {n : Notice} (h : KeepsStarts a x) : KeepsStarts a (tellEnded x n) := by sorry

theorem KeepsStarts.forgetRunningAgent {a x : Stepping} {task : String} (h : KeepsStarts a x) :
    KeepsStarts a (forgetRunningAgent x task) := by sorry

theorem KeepsStarts.rememberRunningAgent {a x : Stepping} {t : Task} {step : LineStep} {claim : String}
    (h : KeepsStarts a x) : KeepsStarts a (rememberRunningAgent x t step claim) := by sorry

theorem KeepsStarts.rememberHeldRetroAgent {a x : Stepping} {task : String} (h : KeepsStarts a x) :
    KeepsStarts a (rememberHeldRetroAgent x task) := by sorry

/-- The return's rewrite of an emitted owe's failed input keeps every effect up to `strip`. -/
theorem KeepsStarts.oweFailedFrom {a x : Stepping} {«from» : Nat} {id : String} {why : FailedInput}
    (h : KeepsStarts a x) : KeepsStarts a { x with effects := oweFailedFrom x.effects «from» id why } := by sorry

/-! ### The functions that write `AgentWaiters` -/

/-- A held start of `l` is one of `l` without its `i`th, or is its `i`th. -/
theorem mem_removeAt {l : List AgentWaiter} {w : AgentWaiter} (i : Nat) (hw : w ∈ l) :
    w ∈ l.take i ++ l.drop (i + 1) ∨ w = l.getD i default := by sorry

/-- The held start at `i` leaves after the emit of its end: `mootAgentWait`, and `agentAvailable`'s start. -/
theorem KeepsStarts.endAt {a x : Stepping} {f : Effect} {i : Nat} (h : KeepsStarts a x)
    (hf : EndsStart f x.s.issue (x.s.agentWaiters.getD i default)) :
    KeepsStarts a (removeAgentWait (Workflow.emit x f).2 i) := by sorry

theorem KeepsStarts.mootAgentWait {a x : Stepping} {i : Nat} {by_ : Core.Withdrawal} (h : KeepsStarts a x) :
    KeepsStarts a (mootAgentWait x i by_) := by sorry

/-- The withdrawals of `task`'s held starts end each held start of `task` with an episode. -/
theorem startWithdrawals_ends {issue : String} {gen : Int64} {task : String} {by_ : Core.Withdrawal} :
    ∀ {last : Core.EffectID} {l : List AgentWaiter} {w : AgentWaiter}, w ∈ l → w.task = task → w.episode ≠ 0 →
      StartEnded (startWithdrawals issue gen task by_ last l) issue w
  := by sorry

theorem KeepsStarts.mootAgentTask {a x : Stepping} {task : String} {by_ : Core.Withdrawal} (h : KeepsStarts a x) :
    KeepsStarts a (mootAgentTask x task by_) := by sorry

/-- `waitAgent` withdraws the task's own held starts, which `mootAgentTask` ends, and adds one, keeping the rest. -/
theorem KeepsStarts.waitAgent {a x : Stepping} {t : Task} {step : LineStep} {start : Owe} {since : Core.Time}
    (h : KeepsStarts a x) : KeepsStarts a (waitAgent x t step start since) := by sorry

/-- `setAgentWaitFailure` writes, in place, the first held start of the episode it names. -/
theorem setAgentWaitFailure_spec (st : Stepping) (episode : Core.EffectID) (failed : FailedInput) :
    setAgentWaitFailure st episode failed = st ∨
      ∃ j w, st.s.agentWaiters[j]? = some w ∧ w.episode = episode ∧
        setAgentWaitFailure st episode failed =
          { st with s.agentWaiters := st.s.agentWaiters.set j { w with start.failed := failed } } := by sorry

theorem setAgentWaitFailure_effects (st : Stepping) (episode : Core.EffectID) (failed : FailedInput) :
    (setAgentWaitFailure st episode failed).effects = st.effects := by sorry

/-- `setAgentWaitFailure` writes the failed input of the held start of `episode`, which an `await_agent` among the
effects holds, keeping every other held start. -/
theorem KeepsStarts.setAgentWaitFailure {a x : Stepping} {episode : Core.EffectID} {failed : FailedInput}
    (h : KeepsStarts a x) (hg : ∃ g ∈ x.effects, g.kind = EffectAwaitAgent ∧ g.id = episode) :
    KeepsStarts a (setAgentWaitFailure x episode failed) := by sorry

/-- The return's search for the start it owed writes only that start's failed input, the start of an `await_agent`
among the effects it searches. -/
theorem KeepsStarts.markAgentWait {a q : Stepping} {from_ : Nat} {id : String} {why : FailedInput}
    (h : KeepsStarts a q) : KeepsStarts a (markAgentWait q from_ id why) := by sorry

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
    KeepsStarts a (if c then x else y) := by sorry

theorem keeps_bind {a : Stepping} {m : Id Stepping} {k : Stepping → Id Stepping} (hm : KeepsStarts a m)
    (hk : ∀ y, KeepsStarts a y → KeepsStarts a (k y)) : KeepsStarts a (m >>= k) := by sorry

theorem keepsP_bind {a : Stepping} {m : Id Stepping} {k : Stepping → Id (Bool × Stepping)} (hm : KeepsStarts a m)
    (hk : ∀ y, KeepsStarts a y → KeepsP a (k y)) : KeepsP a (m >>= k : Id (Bool × Stepping)) := by sorry

theorem keeps_pure {a x : Stepping} (h : KeepsStarts a x) : KeepsStarts a (Pure.pure x : Id Stepping) := by sorry

theorem keeps_run {a : Stepping} {x : Id Stepping} (h : KeepsStarts a x) : KeepsStarts a (Id.run x) := by sorry

theorem keepsP_run {a : Stepping} {x : Id (Bool × Stepping)} (h : KeepsP a x) : KeepsP a (Id.run x) := by sorry

theorem keepsP_pure {a x : Stepping} {b : Bool} (h : KeepsStarts a x) :
    KeepsP a (Pure.pure (b, x) : Id (Bool × Stepping)) := by sorry

theorem keepsP_mk {a x : Stepping} {b : Bool} (h : KeepsStarts a x) : KeepsP a (b, x) := by sorry

theorem keepsP_ite {a : Stepping} {x y : Id (Bool × Stepping)} {c : Prop} [Decidable c] (hx : KeepsP a x)
    (hy : KeepsP a y) : KeepsP a (if c then x else y) := by sorry

theorem keeps_forIn {α : Type} {a init : Stepping} {l : List α} {f : α → Stepping → Id (ForInStep Stepping)}
    (h0 : KeepsStarts a init) (hf : ∀ x ∈ l, ∀ y, KeepsStarts a y → KeepsStep a (f x y)) :
    KeepsStarts a (forIn l init f) := by sorry

theorem keeps_forIn_range {a init : Stepping} {n : Nat} {f : Nat → Stepping → Id (ForInStep Stepping)}
    (h0 : KeepsStarts a init) (hf : ∀ x, ∀ y, KeepsStarts a y → KeepsStep a (f x y)) :
    KeepsStarts a (forIn [:n] init f) := by sorry

theorem keeps_forIn_fst {α β : Type} {a : Stepping} {init : Stepping × β} {l : List α}
    {f : α → Stepping × β → Id (ForInStep (Stepping × β))} (h0 : KeepsStarts a init.1)
    (hf : ∀ x ∈ l, ∀ y : Stepping × β, KeepsStarts a y.1 → KeepsStepM a (f x y)) :
    KeepsStarts a (Id.run (forIn l init f)).1 := by sorry

theorem keeps_bind_fst {β : Type} {a : Stepping} {m : Id (Stepping × β)} {k : Stepping × β → Id Stepping}
    (hm : KeepsStarts a (Id.run m).1) (hk : ∀ y : Stepping × β, KeepsStarts a y.1 → KeepsStarts a (k y)) :
    KeepsStarts a (m >>= k : Id Stepping) := by sorry

theorem keepsStepM_yield {β : Type} {a x : Stepping} {b : β} (h : KeepsStarts a x) :
    KeepsStepM a (Pure.pure (ForInStep.yield ⟨x, b⟩) : Id _) := by sorry

theorem keepsStepM_done {β : Type} {a x : Stepping} {b : β} (h : KeepsStarts a x) :
    KeepsStepM a (Pure.pure (ForInStep.done ⟨x, b⟩) : Id _) := by sorry

theorem keepsStepM_yield_var {β : Type} {a : Stepping} {y : Stepping × β} (h : KeepsStarts a y.1) :
    KeepsStepM a (Pure.pure (ForInStep.yield y) : Id _) := by sorry

theorem keepsStepM_done_var {β : Type} {a : Stepping} {y : Stepping × β} (h : KeepsStarts a y.1) :
    KeepsStepM a (Pure.pure (ForInStep.done y) : Id _) := by sorry

theorem keepsStep_bind {a : Stepping} {m : Id Stepping} {k : Stepping → Id (ForInStep Stepping)}
    (hm : KeepsStarts a m) (hk : ∀ y, KeepsStarts a y → KeepsStep a (k y)) :
    KeepsStep a (m >>= k : Id (ForInStep Stepping)) := by sorry

theorem keepsStep_yield {a y : Stepping} (h : KeepsStarts a y) :
    KeepsStep a (Pure.pure (ForInStep.yield y) : Id _) := by sorry

theorem keepsStep_done {a y : Stepping} (h : KeepsStarts a y) : KeepsStep a (Pure.pure (ForInStep.done y) : Id _) := by sorry

theorem keepsStep_ite {a : Stepping} {x y : Id (ForInStep Stepping)} {c : Prop} [Decidable c] (hx : KeepsStep a x)
    (hy : KeepsStep a y) : KeepsStep a (if c then x else y) := by sorry

theorem optKeeps_forIn {α β : Type} {a : Stepping} {init : Option (Bool × Stepping) × β} {l : List α}
    {f : α → Option (Bool × Stepping) × β → Id (ForInStep (Option (Bool × Stepping) × β))} (h0 : OptKeeps a init.1)
    (hf : ∀ x ∈ l, ∀ y : Option (Bool × Stepping) × β, OptKeeps a y.1 → OptKeepsStep a (f x y)) :
    OptKeeps a (Id.run (forIn l init f)).1 := by sorry

theorem keepsP_bind_early {β : Type} {a : Stepping} {m : Id (Option (Bool × Stepping) × β)}
    {k : Option (Bool × Stepping) × β → Id (Bool × Stepping)} (hm : OptKeeps a (Id.run m).1)
    (hk : ∀ y : Option (Bool × Stepping) × β, OptKeeps a y.1 → KeepsP a (k y)) :
    KeepsP a (m >>= k : Id (Bool × Stepping)) := by sorry

theorem optKeepsStep_done {β : Type} {a x : Stepping} {b : Bool} {c : β} (h : KeepsStarts a x) :
    OptKeepsStep a (Pure.pure (ForInStep.done (some (b, x), c)) : Id _) := by sorry

theorem optKeepsStep_yield_none {β : Type} {a : Stepping} {c : β} :
    OptKeepsStep a (Pure.pure (ForInStep.yield (none, c)) : Id _) := by sorry

theorem optKeepsStep_yield_same {β : Type} {a : Stepping} {o : Option (Bool × Stepping)} {c : β}
    (h : OptKeeps a o) : OptKeepsStep a (Pure.pure (ForInStep.yield (o, c)) : Id _) := by sorry

theorem optKeeps_some {a : Stepping} {o : Option (Bool × Stepping)} {r : Bool × Stepping} (h : OptKeeps a o)
    (hr : o = some r) : KeepsP a (Pure.pure r : Id (Bool × Stepping)) := by sorry

theorem optKeeps_none {a : Stepping} : OptKeeps a none := by sorry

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
  unless pred == some ``_root_.ProgressLine.Workflow.KeepsStarts || pred == some ``_root_.ProgressLine.Workflow.KeepsP ||
      pred == some ``_root_.ProgressLine.Workflow.KeepsStep || pred == some ``_root_.ProgressLine.Workflow.KeepsStepM ||
      pred == some ``_root_.ProgressLine.Workflow.OptKeeps || pred == some ``_root_.ProgressLine.Workflow.OptKeepsStep do
    throwError "keeps_step: no step for the goal {tgt}"
  let x := tgt.appArg!.consumeMData
  if pred == some ``_root_.ProgressLine.Workflow.KeepsStarts && tgt.appFn!.appArg!.consumeMData == x then
    evalTactic (← `(tactic| exact KeepsStarts.refl _))
    return
  if x.isFVar then
    evalTactic (← `(tactic| assumption))
    return
  if x.isLet then
    evalTactic (← `(tactic| dsimp only))
    return
  if pred == some ``_root_.ProgressLine.Workflow.OptKeeps then
    evalTactic (← `(tactic| first | exact optKeeps_none | apply optKeeps_forIn))
    return
  if pred == some ``_root_.ProgressLine.Workflow.KeepsStepM then
    let hd := x.getAppFn.constName?
    let y := if hd == some ``Pure.pure then x.appArg! else x
    match y.getAppFn.constName? with
    | some ``ForInStep.done =>
      evalTactic (← `(tactic| first | (apply keepsStepM_done_var; assumption) | apply keepsStepM_done))
    | some ``ForInStep.yield =>
      evalTactic (← `(tactic| first | (apply keepsStepM_yield_var; assumption) | apply keepsStepM_yield))
    | _ => evalTactic (← `(tactic| split))
    return
  if pred == some ``_root_.ProgressLine.Workflow.OptKeepsStep then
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
      if pred == some ``_root_.ProgressLine.Workflow.KeepsStarts then `(tactic| first | apply keeps_ite | split)
      else if pred == some ``_root_.ProgressLine.Workflow.KeepsP then `(tactic| first | apply keepsP_ite | split)
      else if pred == some ``_root_.ProgressLine.Workflow.KeepsStep then `(tactic| first | apply keepsStep_ite | split)
      else `(tactic| split)
    | some ``dite => `(tactic| split)
    | some c =>
      if isMatcherCore env c then `(tactic| split)
      else if c == ``Bind.bind then
        if pred == some ``_root_.ProgressLine.Workflow.KeepsP then `(tactic| first | apply keepsP_bind | apply keepsP_bind_early)
        else if pred == some ``_root_.ProgressLine.Workflow.KeepsStep then `(tactic| apply keepsStep_bind)
        else `(tactic| first | apply keeps_bind | apply keeps_bind_fst)
      else if c == ``ForIn.forIn then `(tactic| first | apply keeps_forIn | apply keeps_forIn_range)
      else if c == ``Prod.fst then
        if x.appArg!.isFVar then `(tactic| assumption)
        else if x.appArg!.isAppOf ``Prod.mk then `(tactic| dsimp only)
        else `(tactic| apply keeps_forIn_fst)
      else if c == ``Id.run then
        if pred == some ``_root_.ProgressLine.Workflow.KeepsP then `(tactic| apply keepsP_run) else `(tactic| apply keeps_run)
      else if c == ``Pure.pure then
        if pred == some ``_root_.ProgressLine.Workflow.KeepsStep then
          match x.appArg!.getAppFn.constName? with
          | some ``ForInStep.yield => `(tactic| apply keepsStep_yield)
          | _ => `(tactic| apply keepsStep_done)
        else if pred == some ``_root_.ProgressLine.Workflow.KeepsP then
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
          let lemma := mkIdent (Name.str `_root_.ProgressLine.Workflow.KeepsStarts c'.componentsRev.head!.toString)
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
        let lemma := mkIdent (Name.str `_root_.ProgressLine.Workflow.KeepsStarts c.componentsRev.head!.toString)
        `(tactic| apply $lemma)
    | none => throwError "keeps_step: no step for {x}" : TacticM (TSyntax `tactic))
  evalTactic t

/-! ### The functions of the copy, through their bodies -/

theorem KeepsStarts.holdRetro {a x : Stepping} {ti : Nat} {t : Task} {hold : RetroHold} {n : Notice}
    (h : KeepsStarts a x) : KeepsStarts a (holdRetro x ti t hold n) := by sorry

theorem KeepsStarts.awaitChildren {a x : Stepping} {ti : Nat} {t : Task} {mb : Bool} {c : Handoff} {n : Notice}
    (h : KeepsStarts a x) : KeepsStarts a (awaitChildren x ti t mb c n) := by sorry

theorem KeepsStarts.holdsStart {a x : Stepping} {t : Task} {mb : Bool} {c : Handoff} {n : Notice}
    (h : KeepsStarts a x) : KeepsP a (holdsStart x t mb c n) := by sorry

theorem KeepsStarts.takeMerge {a x : Stepping} {t : Task} {step : LineStep} {claim : String} {n : Notice}
    (h : KeepsStarts a x) : KeepsStarts a (takeMerge x t step claim n) := by sorry

theorem KeepsStarts.enterReady {a x : Stepping} {t : Task} {step : LineStep} {claim reason : String}
    {movedBack fromAgent : Bool} {carried : Handoff} {ended : Notice} {failed : FailedInput} (h : KeepsStarts a x) :
    KeepsStarts a (enterReady x t step claim movedBack carried reason ended fromAgent failed) := by sorry

theorem KeepsStarts.enter {a x : Stepping} {t : Task} {movedBack : Bool} {carried : Handoff} {reason : String}
    {ended : Notice} (h : KeepsStarts a x) : KeepsStarts a (enter x t movedBack carried reason ended) := by sorry

theorem KeepsStarts.waitAttestation {a x : Stepping} {ti : Nat} (h : KeepsStarts a x) :
    KeepsStarts a (waitAttestation x ti) := by sorry

theorem KeepsStarts.tellInputHead {a x : Stepping} {input source verdict head : String} (h : KeepsStarts a x) :
    KeepsStarts a (tellInputHead x input source verdict head) := by sorry

theorem KeepsStarts.queueAttestationRead {a x : Stepping} {s' : State} {t : Task} (h : KeepsStarts a x) :
    KeepsStarts a (queueAttestationRead x s' t) := by sorry

theorem KeepsStarts.finishPass {a x : Stepping} (h : KeepsStarts a x) : KeepsStarts a (finishPass x) := by sorry

theorem KeepsStarts.finishRounds {a : Stepping} :
    ∀ {n : Nat} {x : Stepping}, KeepsStarts a x → KeepsStarts a (finishRounds n x)
  := by sorry

theorem KeepsStarts.finishAttested {a x : Stepping} (h : KeepsStarts a x) : KeepsStarts a (finishAttested x) := by sorry

theorem KeepsStarts.mergeAttested {a x : Stepping} {ti : Nat} (h : KeepsStarts a x) :
    KeepsP a (mergeAttested x ti) := by sorry

theorem KeepsStarts.passAttested {a x : Stepping} {ti : Nat} (h : KeepsStarts a x) :
    KeepsP a (passAttested x ti) := by sorry

theorem KeepsStarts.clearRejoinedRound {a x : Stepping} {t : Task} {place : Int64} {step : LineStep}
    (h : KeepsStarts a x) : KeepsStarts a (clearRejoinedRound x t place step) := by sorry

theorem KeepsStarts.waitVerifying {a x : Stepping} {ti : Nat} (h : KeepsStarts a x) :
    KeepsStarts a (waitVerifying x ti) := by sorry

theorem KeepsStarts.rejoinAttester {a x : Stepping} {ti : Nat} (h : KeepsStarts a x) :
    KeepsStarts a (rejoinAttester x ti) := by sorry

theorem KeepsStarts.moveOn {a x : Stepping} {ti : Nat} {c : Handoff} {n : Notice} {w : StepRecord}
    (h : KeepsStarts a x) : KeepsStarts a (moveOn x ti c n w) := by sorry

theorem KeepsStarts.reenterReview {a x : Stepping} {ti : Nat} (h : KeepsStarts a x) :
    KeepsStarts a (reenterReview x ti) := by sorry

theorem KeepsStarts.settlePass {a x : Stepping} (h : KeepsStarts a x) : KeepsStarts a (settlePass x) := by sorry

/-- The settle of the attestations, its pass repeated until a pass changes nothing, keeps the held starts as each
pass does. -/
theorem KeepsStarts.settleAttestations {a x : Stepping} (h : KeepsStarts a x) :
    KeepsStarts a (settleAttestations x) := by sorry

theorem KeepsStarts.releaseHeldRetro {a x : Stepping} (h : KeepsStarts a x) : KeepsStarts a (releaseHeldRetro x) := by sorry

theorem KeepsStarts.joinCarried {a x : Stepping} (h : KeepsStarts a x) : KeepsStarts a (joinCarried x) := by sorry

theorem KeepsStarts.releaseVerifying {a x : Stepping} (h : KeepsStarts a x) : KeepsStarts a (releaseVerifying x) := by sorry

theorem KeepsStarts.endOverRuns {a x : Stepping} {starting : Option StartPlace} (h : KeepsStarts a x) :
    KeepsStarts a (endOverRuns x starting) := by sorry

theorem KeepsStarts.keepAttestations {a x : Stepping} {ti : Nat} {r : Report} {kept : List Attestation}
    (h : KeepsStarts a x) : KeepsStarts a (keepAttestations x ti r kept) := by sorry

theorem KeepsStarts.mergerCompleted {a x : Stepping} {r : Report} {entry : Run} (h : KeepsStarts a x) :
    KeepsStarts a (mergerCompleted x r entry) := by sorry

theorem KeepsStarts.tellLateReview {a x : Stepping} {ti : Nat} {entry : Int64} {c : Handoff} {row : Row}
    (h : KeepsStarts a x) : KeepsStarts a (tellLateReview x ti entry c row) := by sorry

theorem KeepsStarts.tellPullRequestAtAnotherHead {a x : Stepping} {t : Task} {c : String} {pr : PullRequest}
    (h : KeepsStarts a x) : KeepsStarts a (tellPullRequestAtAnotherHead x t c pr) := by sorry

theorem KeepsStarts.endMergeRun {a x : Stepping} {r : OpenRun} (h : KeepsStarts a x) :
    KeepsStarts a (endMergeRun x r) := by sorry

theorem KeepsStarts.atMergePull {a x : Stepping} {t : Task} {pr : PullRequest} (h : KeepsStarts a x) :
    KeepsStarts a (atMergePull x t pr) := by sorry

theorem KeepsStarts.tellStuckMergeState {a x : Stepping} {t : Task} {row : Row} {r : Round} (h : KeepsStarts a x) :
    KeepsStarts a (tellStuckMergeState x t row r) := by sorry

theorem KeepsStarts.tellReviewerOnce {a x : Stepping} {t : Task} {row : Row} {other : Nat} {kind : String}
    {words : String → String → String} (h : KeepsStarts a x) :
    KeepsStarts a (tellReviewerOnce x t row other kind words) := by sorry

theorem KeepsStarts.openRound {a x : Stepping} {ti : Nat} {w : StepRecord} (h : KeepsStarts a x) :
    KeepsStarts a (openRound x ti w) := by sorry

theorem KeepsStarts.stuckRound {a x : Stepping} {t : Task} {row : Row} {before r : Round} (h : KeepsStarts a x) :
    KeepsStarts a (stuckRound x t row before r) := by sorry

theorem KeepsStarts.tellRejection {a x : Stepping} {t : Task} {row : Row} {other : Nat} (h : KeepsStarts a x) :
    KeepsStarts a (tellRejection x t row other) := by sorry

theorem KeepsStarts.approveAttestation {a x : Stepping} {t : Task} {row : Row} (h : KeepsStarts a x) :
    KeepsP a (approveAttestation x t row) := by sorry

theorem KeepsStarts.rejectedAttestation {a x : Stepping} {t : Task} {row : Row} (h : KeepsStarts a x) :
    KeepsP a (rejectedAttestation x t row) := by sorry

/-- One failed input's return: its entry, the rewrite of its owe's failed input, then the search for its start. -/
theorem KeepsStarts.returnInputStep {a p : Stepping} {t : Task} {row : Row} {carried : Handoff}
    {id : String} (h : KeepsStarts a p) : KeepsStarts a (returnInputStep p t row carried id) := by sorry

/-- The settle's return of a task: its entry, the rewrite of its owe's failed input, then the search for its start. -/
theorem KeepsStarts.returnMoved {a p : Stepping} {id : String} {why : FailedInput} (h : KeepsStarts a p) :
    KeepsStarts a (returnMoved p id why) := by sorry

/-- The settle's last pass. -/
theorem KeepsStarts.returnLacking {a x : Stepping} (h : KeepsStarts a x) : KeepsStarts a (returnLacking x) := by sorry

/-- The return of attested work, through its trace (`returnAttested_input_trace`, `ProofsReturn.lean`): each failed
input's return is `returnInputStep`, whose search writes the failed input only into the start an `await_agent` of its
own entry holds. -/
theorem KeepsStarts.returnAttested {a x : Stepping} {ti : Nat} {c : Handoff} (h : KeepsStarts a x) :
    KeepsP a (returnAttested x ti c) := by sorry

theorem KeepsStarts.returnWork {a x : Stepping} {ti : Nat} {rt : Int64} {c : Handoff} {reason : String}
    {n : Notice} {w : StepRecord} (h : KeepsStarts a x) :
    KeepsStarts a (returnWork x ti rt c reason n w) := by sorry

theorem KeepsStarts.settleRound {a x : Stepping} {ti : Nat} {row : Row} {before : Round} {at' : Core.Time}
    {c : Handoff} {n : Notice} {w : StepRecord} (h : KeepsStarts a x) :
    KeepsStarts a (settleRound x ti row before at' c n w) := by sorry

theorem KeepsStarts.endHold {a x : Stepping} {ti : Nat} {reason : String} {w : StepRecord} (h : KeepsStarts a x) :
    KeepsStarts a (endHold x ti reason w) := by sorry

theorem KeepsStarts.applyOnMain {a x : Stepping} {at' : Core.Time} {ti : Nat} {c : Handoff} {n : Notice}
    {w : StepRecord} {head : String} (h : KeepsStarts a x) : KeepsStarts a (applyOnMain x at' ti c n w head) := by sorry

/-! ## The events -/

/-- The held starts of `s` that `out` no longer holds as they were are ended among its effects, and `out` holds its
held starts in the queue's order where `s` holds them so. -/
def KeptBy (s : State) (out : State × List Effect) : Prop :=
  (∀ w ∈ s.agentWaiters, w.episode ≠ 0 → (∀ x ∈ out.1.agentWaiters, ¬ HeldAs out.2 x w) →
    ∃ f ∈ out.2, EndsStart f s.issue w) ∧
  (WaitersOrdered s.agentWaiters → WaitersOrdered out.1.agentWaiters)

theorem keptBy_same {s S : State} (hw : S.agentWaiters = s.agentWaiters) : KeptBy s (S, []) := by sorry

theorem keptBy_of {s : State} {a X : Stepping} (h : KeepsStarts a X) (hw : a.s.agentWaiters = s.agentWaiters)
    (hi : a.s.issue = s.issue := by rfl) : KeptBy s (X.s, X.effects) := by sorry

theorem keptBy_refuse {s : State} {a X : Stepping} {status : Int64} {code w : String} (h : KeepsStarts a X)
    (hw : a.s.agentWaiters = s.agentWaiters) (hi : a.s.issue = s.issue := by rfl) :
    KeptBy s (refuse X status code w) := by sorry

theorem keptBy_refuseSpent {s : State} {a X : Stepping} {r : Report} {code w : String} (h : KeepsStarts a X)
    (hw : a.s.agentWaiters = s.agentWaiters) (hi : a.s.issue = s.issue := by rfl) :
    KeptBy s (refuseSpent X r code w) := by sorry

theorem pre_keepsStarts {s : State} {t : Core.Time} {r : Report} {st : Stepping} (h : C5Reach.Pre s t r st) :
    KeepsStarts { s, effects := [], «at» := t } st := by sorry

theorem reachAt_keepsStarts {s : State} {t : Core.Time} {r : Report} {st : Stepping}
    (h : C5Reach.ReachAt s t r st) : KeepsStarts { s, effects := [], «at» := t } st := by sorry

theorem keptBy_report (s : State) (t : Core.Time) (r : Report) : KeptBy s (report s t r) := by sorry

theorem keptBy_pullRequestEvent (s : State) (t : Core.Time) (p : PullRequestEvent) :
    KeptBy s (pullRequestEvent s t p) := by sorry

theorem keptBy_agentAvailable (s : State) (at_ : Core.Time) (g : Int64) (point : Option WorkPoint) :
    KeptBy s (agentAvailable s at_ g point) := by sorry

theorem keptBy_awaitAgent (s : State) (t : Core.Time) (start : Owe) : KeptBy s (awaitAgent s t start) := by sorry

/-- Every step of the copy keeps its input's held starts, or ends them. -/
theorem step_keptBy (s : State) (e : Event) : KeptBy s (step s e) := by sorry

/-- C5 for a held start: the copy leaves no core-owned held start without its `Close` or its `Moot`. -/
theorem held_starts_kept : HeldStartsKept step := by sorry

/-- The queue's order (`doc.go:108-109`): every step of the copy leaves held starts it is given in order by (Since,
Task, Episode) in that order. -/
theorem waiters_keep_order : WaitersKeepOrder step := by sorry

/-- A step that, at one input, leaves the copy's state with `AgentWaiters` emptied and emits the copy's effects, none
of which ends a held start of the input, breaks the rule: the shape of the acceptance worker's planted W-D4 steps. -/
theorem not_heldStartsKept_of_empties {stepFn : State → Event → State × List Effect} {s : State} {e : Event}
    (hb : stepFn s e = ({ (step s e).1 with agentWaiters := [] }, (step s e).2))
    (hlost : ∃ w ∈ s.agentWaiters, w.episode ≠ 0 ∧ ∀ g ∈ (step s e).2, ¬ EndsStart g s.issue w) :
    ¬ HeldStartsKept stepFn := by sorry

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
      f.close.episode == 1 && f.close.outcome == Core.Started) = true := by sorry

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
    ((step queued agentFree).2.filter (·.kind == EffectOweTask)).map (·.owe.task) = ["c"] := by sorry

/-! ## The axioms check -/


end Workflow

end ProgressLine
