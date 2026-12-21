import Cores.ProgressLine.Workflow.C5
import Cores.ProgressLine.Workflow.ProofsAttest
import Cores.ProgressLine.Workflow.AwaitAgentRepeat

namespace ProgressLine
open _root_.Workflow

/-!
# C5: what an `AwaitAgent` and a `Delivered` must emit

`C5.lean` states, of these two events, only what they may not do: `OpenOnce` pairs each `Open` with a trigger,
`CloseOnlyAtOutcome` lets a `Close` come only at an outcome, and `AwaitAgentOpensOneStart` lets an `AwaitAgent` open at
most one obligation. A step that does nothing at both events meets all three. This module states what they must do,
from `doc.go`:

- `AwaitAgentHoldsStart` (`await_agent_holds_start`, `doc.go:391-400`): where the start's task runs at the start's
  place on the start's step and claim, and no held start of that task, place and generation is still valid, the step
  holds the start: an `await_agent` of the start's task, place, role, claim and phase, and exactly one `Open`, that
  `await_agent`'s start obligation for the issue's architect, with the start bound. The held start waits from the
  Since of the task's kept wait of no episode at that place and generation, or from the event's time where none is,
  and is the only wait of its task the step leaves.
- `StaleAgentAvailableIsQuiet` (`stale_agent_available_is_quiet`, `doc.go:235`): an agent-available fact of another
  generation changes nothing.
- `DeliveredCloses` (`delivered_closes`, `doc.go:372-373`): a `Delivered` closes, as delivered, the step obligation of
  the owed task its `Effect` names and drops the task from `Owed`; an `Effect` no owed task holds changes nothing.

`Faults/SilentAnswers.lean` refutes both with the step that is silent at these two events. `Faults/AwaitLosesSince.lean`
refutes `AwaitAgentHoldsStart` with a held start that waits from the event's time where the task kept a wait of no
episode, and with one that leaves that wait beside it.
-/

namespace Workflow

set_option linter.unusedSimpArgs false

/-- The start a hand-off keeps: the event's `AgentStart` with the three fields the core does not read cleared
(`doc.go:238-241`, "its Entry, Resent and FromAgentWait are not read"). Every other field it carries — the Claim,
Role, Task, Place and Phase, MovedBack, the Report, the Reason and the input it is Failed for — is the event's. -/
def handedStart (start : Owe) : Owe :=
  { start with
    entry := (default : Owe).entry, resent := (default : Owe).resent, fromAgentWait := (default : Owe).fromAgentWait }

/-- `b` is `a` but for the fields an `AwaitAgent` writes: the owed tasks it withdraws, the running agent it forgets,
the task's wait, the held starts and the effect counter. -/
def AwaitFrame (a b : State) : Prop :=
  b = { a with
    owed := b.owed, runningAgents := b.runningAgents, tasks := b.tasks, agentWaiters := b.agentWaiters,
    lastEffect := b.lastEffect }

theorem AwaitFrame.refl (a : State) : AwaitFrame a a := by sorry

theorem AwaitFrame.trans {a b c : State} (h1 : AwaitFrame a b) (h2 : AwaitFrame b c) : AwaitFrame a c := by sorry

theorem AwaitFrame.mootOwed (st : Stepping) (m : Owed → Bool) (by_ : Core.Withdrawal) :
    AwaitFrame st.s (mootOwed st m by_).s := by sorry

theorem AwaitFrame.forgetRunningAgent (st : Stepping) (task : String) :
    AwaitFrame st.s (Workflow.forgetRunningAgent st task).s := by sorry

theorem AwaitFrame.mootAgentTask (q : Stepping) (task : String) (by_ : Core.Withdrawal) :
    AwaitFrame q.s (Workflow.mootAgentTask q task by_).s := by sorry

/-- C5 at an `AwaitAgent` whose step's agent is busy (`doc.go:391-400`, and "await_agent", `doc.go:280-284,301-305`;
S2's rule: a free agent owes the start at once instead, `AwaitAgentOwesFreeStart`): where the start's task runs
at the start's place, its step there is the start's role and phase on the start's claim, no core-owned held start
of that task, place and generation is still valid, and the agent of that step is busy (`startBusy`), the step holds
the start: one `await_agent` of the start's task,
episode the `await_agent`'s id), for the issue's architect, with the start bound. The state's task ids are distinct
(`C5Frames.DistinctTasks`, the State's input contract). The state it leaves: the task stands where it stood, running,
its wait "agent"; the held start is in `AgentWaiters`, of that task, place and generation, holding the start the
`await_agent` carries, which is the event's own `AgentStart` (`handedStart`), not a payload of the step's; the held
start and its `await_agent` wait from the Since of a wait of no episode the input holds for that task, place and
generation, and from the event's time where the input holds none ("from the Since of a wait of no episode the engine
kept for that task, place and Generation, which keeps its place in the queue and leaves, and from t where none is");
the held start is the only wait of its task the step leaves ("its earlier waits withdrawn"); no other held start is
invented, and every other task's stays; `Owed` is the input's with exactly the tasks owed at that place and role
withdrawn, in order ("each task Owed still holds at that place and role is mooted as entry superseded"); and no other
field changes (`AwaitFrame`). -/
def AwaitAgentHoldsStart (stepFn : State → Event → State × List Effect) : Prop :=
  ∀ (s : State) (e : Event), e.kind = EventAwaitAgent → C5Frames.DistinctTasks s →
    ∀ t ∈ s.tasks, t.id = e.agentStart.task → t.«at» = e.agentStart.place → t.state = TaskRunning →
      (stepAt t t.«at»).2 = true → (stepAt t t.«at»).1.role = e.agentStart.role →
      (stepAt t t.«at»).1.phase = e.agentStart.phase → claimOf s t t.«at» = e.agentStart.claim →
      (∀ w ∈ s.agentWaiters, w.generation = s.generation → w.task = t.id → w.place = t.«at» →
        w.episode = 0 ∨ staleWait s w ≠ "") →
      startBusy s t (stepAt t t.«at»).1 e.agentStart.claim = true →
      ((stepFn s e).2.filter (·.kind == EffectOpen)).length = 1 ∧
      AwaitFrame s (stepFn s e).1 ∧
      (stepFn s e).1.tasks = putTask s.tasks (taskIndex s.tasks t.id).1 { t with wait := WaitAgent } ∧
      (stepFn s e).1.owed =
        s.owed.filter (fun o => !(o.task == t.id && o.place == t.«at» && o.role == e.agentStart.role)) ∧
      (∀ x ∈ s.agentWaiters, x.task ≠ t.id → x ∈ (stepFn s e).1.agentWaiters) ∧
      ∃ g ∈ (stepFn s e).2, ∃ f ∈ (stepFn s e).2, ∃ w ∈ (stepFn s e).1.agentWaiters,
        g.kind = EffectAwaitAgent ∧ g.owe.task = t.id ∧
        g.owe.place = t.«at» ∧ g.owe.role = e.agentStart.role ∧ g.owe.claim = e.agentStart.claim ∧
        g.owe.phase = e.agentStart.phase ∧ g.owe = handedStart e.agentStart ∧ f.kind = EffectOpen ∧ f.open.kind = "start" ∧ f.open.episode = g.id ∧
        f.open.owner = s.owner ∧ f.open.workLimit = Core.StartBound ∧
        w.task = t.id ∧ w.place = t.«at» ∧ w.generation = s.generation ∧ w.role = e.agentStart.role ∧
        w.claim = e.agentStart.claim ∧ w.episode = g.id ∧ w.start = g.owe ∧ w.start = handedStart e.agentStart ∧
        w.since = g.agentWait.since ∧
        ((∃ w0 ∈ s.agentWaiters, w0.generation = s.generation ∧ w0.task = t.id ∧ w0.place = t.«at» ∧
            w0.episode = 0 ∧ w.since = w0.since) ∨
          ((∀ w0 ∈ s.agentWaiters,
              ¬ (w0.generation = s.generation ∧ w0.task = t.id ∧ w0.place = t.«at» ∧ w0.episode = 0)) ∧
            w.since = e.«at»)) ∧
        (∀ x ∈ (stepFn s e).1.agentWaiters, x.task = t.id → x = w) ∧
        (∀ x ∈ (stepFn s e).1.agentWaiters, x = w ∨ x ∈ s.agentWaiters)

/-- C5 at an `AwaitAgent` whose step's agent is free (S2, the one-decider plan's row 2): the engine hands the core
every start it makes, and where the start's task runs at the start's place, its step there is the start's role,
phase and claim, that step is no merge, no core-owned held start of that task, place and generation is still valid,
no claim of its agent and no earlier waiter hold it (`startBusy` false), and the core owes no start of that task at
that place and role on that claim, the step owes the start at once, as the release of its wait would owe it: one
`owe_task` of that task, place, role, claim and phase, carrying the start's move back, report, reason and failed
input and marked `FromAgentWait`, and exactly one `Open`, that `owe_task`'s step obligation (kind `step`, its
effect. It opens no wait: the held starts are the input's, and so are the tasks, but that the task waits for nothing
(LEGION's rule of 2026-12-18 08:34Z, #10082: the free branch ends the task's wait). -/
def AwaitAgentOwesFreeStart (stepFn : State → Event → State × List Effect) : Prop :=
  ∀ (s : State) (e : Event), e.kind = EventAwaitAgent → C5Frames.DistinctTasks s →
    ∀ t ∈ s.tasks, t.id = e.agentStart.task → t.«at» = e.agentStart.place → t.state = TaskRunning →
      (stepAt t t.«at»).2 = true → (stepAt t t.«at»).1.role = e.agentStart.role →
      (stepAt t t.«at»).1.phase = e.agentStart.phase → claimOf s t t.«at» = e.agentStart.claim →
      (stepAt t t.«at»).1.phase ≠ Merging →
      (∀ w ∈ s.agentWaiters, w.generation = s.generation → w.task = t.id → w.place = t.«at» →
        w.episode = 0 ∨ staleWait s w ≠ "") →
      startBusy s t (stepAt t t.«at»).1 e.agentStart.claim = false →
      (∀ o ∈ s.owed, ¬ (o.task = t.id ∧ o.place = t.«at» ∧ o.role = e.agentStart.role ∧
        o.claim = e.agentStart.claim)) →
      ((stepFn s e).2.filter (·.kind == EffectOpen)).length = 1 ∧
      (stepFn s e).1.agentWaiters = s.agentWaiters ∧
      (stepFn s e).1.tasks = s.tasks.set (taskIndex s.tasks t.id).1 { t with wait := "" } ∧
      ∃ g ∈ (stepFn s e).2, ∃ f ∈ (stepFn s e).2, ∃ o ∈ (stepFn s e).1.owed,
        g.kind = EffectOweTask ∧ g.owe.task = t.id ∧ g.owe.place = t.«at» ∧ g.owe.role = e.agentStart.role ∧
        g.owe.claim = e.agentStart.claim ∧ g.owe.phase = e.agentStart.phase ∧
        g.owe.movedBack = e.agentStart.movedBack ∧ g.owe.report = e.agentStart.report ∧
        g.owe.reason = e.agentStart.reason ∧ g.owe.failed = e.agentStart.failed ∧
        g.owe.fromAgentWait = true ∧
        f.kind = EffectOpen ∧ f.open.kind = ObligationStep ∧ f.open.episode = g.id ∧ f.open.owner = s.owner ∧
        f.open.workLimit = Core.DeliverBound ∧
        o.effect = g.id ∧ o.task = t.id ∧ o.place = t.«at» ∧ o.role = e.agentStart.role ∧
        o.claim = e.agentStart.claim

/-- The queue's order of held starts (since, task, episode) is equal only where the tasks are. -/
theorem waiterOrder_task {x y : AgentWaiter}
    (h : ((compare x.since y.since).then <| (compare x.task y.task).then (compare x.episode y.episode)) = .eq) :
    x.task = y.task := by sorry

/-- A busy agent's wait, after effects that open nothing: it opens exactly one obligation, the start obligation of its
`await_agent`, and leaves the task's held start, waiting from `since`, as the task's only wait in `AgentWaiters`, the
task standing with its wait "agent", and no other field of the state changed. -/
theorem waitAgent_holds (q : Stepping) (t : Task) (step : LineStep) (start : Owe) (since : Core.Time) {R P C O G}
    (hR : step.role = R) (hC : start.claim = C) (hP : step.phase = P) (hO : q.s.owner = O) (hG : q.s.generation = G)
    (hT : t.id = start.task) (hA : t.«at» = start.place) (hRs : step.role = start.role)
    (hPs : step.phase = start.phase) (hq : ∀ x ∈ q.effects, x.kind = EffectMoot) :
    ((waitAgent q t step start since).effects.filter (·.kind == EffectOpen)).length = 1 ∧
    AwaitFrame q.s (waitAgent q t step start since).s ∧
    (waitAgent q t step start since).s.tasks =
      putTask q.s.tasks (taskIndex q.s.tasks t.id).1 { t with wait := WaitAgent } ∧
    (waitAgent q t step start since).s.owed = q.s.owed ∧
    (∀ x ∈ q.s.agentWaiters, x.task ≠ t.id → x ∈ (waitAgent q t step start since).s.agentWaiters) ∧
    ∃ g ∈ (waitAgent q t step start since).effects, ∃ f ∈ (waitAgent q t step start since).effects,
      ∃ w ∈ (waitAgent q t step start since).s.agentWaiters,
      g.kind = EffectAwaitAgent ∧ g.owe.task = t.id ∧ g.owe.place = t.«at» ∧ g.owe.role = R ∧ g.owe.claim = C ∧
      g.owe.phase = P ∧ g.owe = handedStart start ∧ f.kind = EffectOpen ∧ f.open.kind = "start" ∧
      f.open.episode = g.id ∧ f.open.owner = O ∧ f.open.workLimit = Core.StartBound ∧
      w.task = t.id ∧ w.place = t.«at» ∧ w.generation = G ∧ w.role = R ∧ w.claim = C ∧ w.episode = g.id ∧
      w.start = g.owe ∧ w.start = handedStart start ∧ w.since = g.agentWait.since ∧ w.since = since ∧
      (∀ x ∈ (waitAgent q t step start since).s.agentWaiters, x.task = t.id → x = w) ∧
      (∀ x ∈ (waitAgent q t step start since).s.agentWaiters, x = w ∨ x ∈ q.s.agentWaiters) := by sorry

/-- A loop with an early return whose every pass from nothing hands on nothing, taking `sel a` where `p a` and keeping
its value elsewhere, returns nothing, and the fold that takes `sel a` where `p a`. -/
theorem forIn_none_foldl {α β γ : Type} (p : α → Bool) (sel : α → β) :
    ∀ (l : List α) (b0 : β) (f : α → Option γ × β → Id (ForInStep (Option γ × β))),
    (∀ a ∈ l, ∀ b, f a (none, b) = ForInStep.yield (none, if p a then sel a else b)) →
    forIn (m := Id) l ((none : Option γ), b0) f = (none, l.foldl (fun b a => if p a then sel a else b) b0)
  := by sorry

/-- The fold that takes `sel a` where `p a` ends at `sel a` of some `a` with `p a`, or, where no `a` has it, at the
value it started from. -/
theorem foldl_sel {α β : Type} (p : α → Bool) (sel : α → β) : ∀ (l : List α) (b0 : β),
    (∃ a ∈ l, p a = true ∧ l.foldl (fun b a => if p a then sel a else b) b0 = sel a) ∨
      ((∀ a ∈ l, p a = false) ∧ l.foldl (fun b a => if p a then sel a else b) b0 = b0)
  := by sorry

theorem await_agent_holds_start : AwaitAgentHoldsStart step := by sorry

/-- The copy owes a free agent's start at once: `awaitAgent_owes` takes the step down the entry's path, and
`enterReady_agent_owe` names what that entry emits — the moots of the tasks owed at that place and role, then the
`owe_task` of the start and its step obligation. -/
theorem await_agent_owes_free_start : AwaitAgentOwesFreeStart step := by sorry

/-- C5 at a `Delivered` (`doc.go:372-373`, and "close", `doc.go:308-310`): where an owed task holds the delivered
`Effect`, the step closes, as delivered, that task's step obligation (its subject, its episode the `Effect`); where
none holds it, the step changes nothing. `Owed` is the input's with exactly the tasks of that `Effect` dropped, in
order, and no other field of the state changes but the effect counter, so a `Delivered` of one obligation discards
no other. -/
def DeliveredCloses (stepFn : State → Event → State × List Effect) : Prop :=
  ∀ (s : State) (e : Event), e.kind = EventDelivered →
    (stepFn s e).1.owed = s.owed.filter (·.effect != e.effect) ∧
    (stepFn s e).1 = { s with owed := (stepFn s e).1.owed, lastEffect := (stepFn s e).1.lastEffect } ∧
    (∀ o ∈ s.owed, o.effect = e.effect →
      ∃ f ∈ (stepFn s e).2, f.kind = EffectClose ∧ f.close.kind = ObligationStep ∧ f.close.episode = o.effect ∧
        f.close.outcome = Core.Delivered ∧ f.close.subject = subjectOf s.issue o.task o.place o.role o.entry) ∧
    ((∀ o ∈ s.owed, o.effect ≠ e.effect) → stepFn s e = (s, []))

theorem step_delivered_eq {s : State} {e : Event} (he : e.kind = EventDelivered) :
    step s e = ((closeOwed { s, effects := [], «at» := 0 } (fun o => o.effect == e.effect) Core.Delivered).s,
      (closeOwed { s, effects := [], «at» := 0 } (fun o => o.effect == e.effect) Core.Delivered).effects) := by sorry

/-- C5 at an agent-available fact of another generation (`doc.go:235`, "a stale generation does nothing"): the step
changes nothing and emits nothing. -/
def StaleAgentAvailableIsQuiet (stepFn : State → Event → State × List Effect) : Prop :=
  ∀ (s : State) (e : Event), e.kind = EventAgentAvailable → e.agentGeneration ≠ s.generation →
    stepFn s e = (s, [])

theorem step_agentAvailable_eq {s : State} {e : Event} (he : e.kind = EventAgentAvailable) :
    step s e = agentAvailable s e.«at» e.agentGeneration none := by sorry

theorem stale_agent_available_is_quiet : StaleAgentAvailableIsQuiet step := by sorry

theorem delivered_closes : DeliveredCloses step := by sorry

namespace C5Witness

/-- Task `a`'s owed implementer step, effect 9, delivered. -/
def deliveredNine : Event := NewDelivered 300 9

end C5Witness

/-- The hypotheses of `AwaitAgentHoldsStart` hold of the copy's coverage state: task `a` runs its implementer step at
place 2 on claim `i`, and no start is held. -/
theorem await_agent_holds_coverage :
    C5Frames.DistinctTasks (C5Witness.at_ 2) ∧
    ((C5Witness.at_ 2).tasks.getD 0 default).id = C5Witness.implStart.task ∧
    ((C5Witness.at_ 2).tasks.getD 0 default).«at» = C5Witness.implStart.place ∧
    ((C5Witness.at_ 2).tasks.getD 0 default).state = TaskRunning ∧
    (stepAt ((C5Witness.at_ 2).tasks.getD 0 default) ((C5Witness.at_ 2).tasks.getD 0 default).«at»).1.role =
      C5Witness.implStart.role ∧
    claimOf (C5Witness.at_ 2) ((C5Witness.at_ 2).tasks.getD 0 default)
      ((C5Witness.at_ 2).tasks.getD 0 default).«at» = C5Witness.implStart.claim ∧
    (C5Witness.at_ 2).agentWaiters = [] := by sorry

/-- The hypothesis of `DeliveredCloses`' first clause holds of the copy's coverage state: the implementer's step is
owed by effect 9. -/
theorem delivered_closes_coverage :
    ∃ o ∈ (C5Witness.owing (C5Witness.at_ 2) (C5Witness.owedAt 2 Implementer "i")).owed,
      o.effect = C5Witness.deliveredNine.effect := by sorry

/-! ## The axioms check -/


end Workflow

end ProgressLine
