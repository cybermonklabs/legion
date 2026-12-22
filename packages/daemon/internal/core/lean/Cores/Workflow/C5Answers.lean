import Cores.Workflow.C5
import Cores.Workflow.ProofsAttest
import Cores.Workflow.AwaitAgentRepeat
import Cores.Workflow.StartMemberNotLost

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

theorem AwaitFrame.refl (a : State) : AwaitFrame a a := by cases a; rfl

theorem AwaitFrame.trans {a b c : State} (h1 : AwaitFrame a b) (h2 : AwaitFrame b c) : AwaitFrame a c := by
  unfold AwaitFrame at h1 h2 ⊢
  rw [h2, h1]

theorem AwaitFrame.mootOwed (st : Stepping) (m : Owed → Bool) (by_ : Core.Withdrawal) :
    AwaitFrame st.s (mootOwed st m by_).s := by
  rw [mootOwed_eq]
  cases st.s
  rfl

theorem AwaitFrame.forgetRunningAgent (st : Stepping) (task : String) :
    AwaitFrame st.s (Workflow.forgetRunningAgent st task).s := by
  unfold AwaitFrame Workflow.forgetRunningAgent
  repeat' split
  all_goals (cases st.s; rfl)

theorem AwaitFrame.mootAgentTask (q : Stepping) (task : String) (by_ : Core.Withdrawal) :
    AwaitFrame q.s (Workflow.mootAgentTask q task by_).s := by
  unfold AwaitFrame
  rw [mootAgentTask_spec]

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
field changes (`AwaitFrame`). The task stands in no group of joined steps: a group's hand-off enters each member it
has not started (`handGroup`), and `StartOneDecider`'s group rule (b') states it. -/
def AwaitAgentHoldsStart (stepFn : State → Event → State × List Effect) : Prop :=
  ∀ (s : State) (e : Event), e.kind = EventAwaitAgent → C5Frames.DistinctTasks s →
    ∀ t ∈ s.tasks, t.id = e.agentStart.task → t.«at» = e.agentStart.place → t.state = TaskRunning →
      t.wait ≠ WaitJoin →
      grouped t = false →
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
episode the `owe_task`'s id) for the issue's owner with the deliver bound, with the task owed in `Owed` by that
effect. It opens no agent wait and clears only the handed task's wait. The task stands in no group of joined steps:
a group's hand-off enters each member it has not started (`handGroup`), and `StartOneDecider`'s group rule (b') states
it. -/
def AwaitAgentOwesFreeStart (stepFn : State → Event → State × List Effect) : Prop :=
  ∀ (s : State) (e : Event), e.kind = EventAwaitAgent → C5Frames.DistinctTasks s →
    ∀ t ∈ s.tasks, t.id = e.agentStart.task → t.«at» = e.agentStart.place → t.state = TaskRunning →
      t.wait ≠ WaitJoin →
      grouped t = false →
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
      (stepFn s e).1.tasks = putTask s.tasks (taskIndex s.tasks t.id).1 { t with wait := "" } ∧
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
    x.task = y.task := by
  simp only [Ordering.then_eq_eq] at h
  exact Std.LawfulEqOrd.eq_of_compare h.2.1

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
      (∀ x ∈ (waitAgent q t step start since).s.agentWaiters, x = w ∨ x ∈ q.s.agentWaiters) := by
  have hsm := startMoots_mootAgentTask q t.id Core.EntrySuperseded
  have hfr := AwaitFrame.mootAgentTask q t.id Core.EntrySuperseded
  have hspec := mootAgentTask_spec q t.id Core.EntrySuperseded
  generalize hmid : mootAgentTask q t.id Core.EntrySuperseded = mid at hsm hfr hspec
  obtain ⟨l, hl, hlk⟩ := hsm.effects
  have hmt : mid.s.tasks = q.s.tasks := hsm.tasks
  have hmo : mid.s.owed = q.s.owed := hsm.owed
  have hmg : mid.s.generation = q.s.generation := hsm.generation
  have hmw : mid.s.agentWaiters = q.s.agentWaiters.filter (·.task != t.id) := by rw [hspec]
  unfold waitAgent
  simp only [Id.run_bind, Id.run_pure, hmid, emit_eq]
  refine ⟨?opens, ?frame, ?tasks, ?owed, ?others, _,
    List.mem_append_left _ (List.mem_append_right _ (List.mem_singleton_self _)), _,
    List.mem_append_right _ (List.mem_singleton_self _), _, mem_put_self _ _ _, rfl, rfl, rfl, hR, hC, hP, ?owe,
    rfl, rfl, rfl, hsm.owner.trans hO, rfl, rfl, rfl, hmg.trans hG, hR, hC, rfl, rfl, ?owe2, rfl, rfl, ?leaves,
    ?mem⟩
  case opens =>
    have h0 : (q.effects ++ l).filter (·.kind == EffectOpen) = [] := by
      rw [List.filter_eq_nil_iff]
      intro x hx
      rcases List.mem_append.mp hx with hx | hx
      · rw [hq x hx]; decide
      · rw [(hlk x hx).1]; decide
    rw [hl, List.filter_append, List.filter_append, h0]
    simp [EffectAwaitAgent, EffectOpen]
  case frame =>
    refine hfr.trans ?_
    unfold AwaitFrame
    cases mid.s
    rfl
  case tasks =>
    rw [hmt]
  case owed =>
    exact hmo
  case owe =>
    unfold handedStart
    rw [hT, hA, hRs, hPs]
  case owe2 =>
    unfold handedStart
    rw [hT, hA, hRs, hPs]
  case others =>
    intro x hx hne
    refine mem_put_of_mem (show x ∈ mid.s.agentWaiters by
        rw [hmw]; exact List.mem_filter.mpr ⟨hx, by simpa using hne⟩) ?_
    intro hcmp
    exact hne (waiterOrder_task hcmp)
  case leaves =>
    intro x hx hxt
    rcases mem_put hx with hx | hx
    · rw [hmw] at hx
      have hne := (List.mem_filter.mp hx).2
      simp [hxt] at hne
    · exact hx
  case mem =>
    intro x hx
    rcases mem_put hx with hx | hx
    · refine Or.inr ?_
      rw [hmw] at hx
      exact (List.mem_filter.mp hx).1
    · exact Or.inl hx

/-- A loop with an early return whose every pass from nothing hands on nothing, taking `sel a` where `p a` and keeping
its value elsewhere, returns nothing, and the fold that takes `sel a` where `p a`. -/
theorem forIn_none_foldl {α β γ : Type} (p : α → Bool) (sel : α → β) :
    ∀ (l : List α) (b0 : β) (f : α → Option γ × β → Id (ForInStep (Option γ × β))),
    (∀ a ∈ l, ∀ b, f a (none, b) = ForInStep.yield (none, if p a then sel a else b)) →
    forIn (m := Id) l ((none : Option γ), b0) f = (none, l.foldl (fun b a => if p a then sel a else b) b0)
  | [], _, _, _ => rfl
  | a :: l, b0, f, hf => by
    rw [List.forIn_cons, hf a List.mem_cons_self b0, List.foldl_cons]
    exact forIn_none_foldl p sel l _ f fun x hx b => hf x (List.mem_cons_of_mem _ hx) b

/-- The fold that takes `sel a` where `p a` ends at `sel a` of some `a` with `p a`, or, where no `a` has it, at the
value it started from. -/
theorem foldl_sel {α β : Type} (p : α → Bool) (sel : α → β) : ∀ (l : List α) (b0 : β),
    (∃ a ∈ l, p a = true ∧ l.foldl (fun b a => if p a then sel a else b) b0 = sel a) ∨
      ((∀ a ∈ l, p a = false) ∧ l.foldl (fun b a => if p a then sel a else b) b0 = b0)
  | [], _ => Or.inr ⟨fun _ h => absurd h List.not_mem_nil, rfl⟩
  | a :: l, b0 => by
    rw [List.foldl_cons]
    rcases foldl_sel p sel l (if p a then sel a else b0) with ⟨x, hx, hpx, hxe⟩ | ⟨hn, he⟩
    · exact Or.inl ⟨x, List.mem_cons_of_mem _ hx, hpx, hxe⟩
    · cases hp : p a
      · simp only [hp, Bool.false_eq_true, ↓reduceIte] at he ⊢
        refine Or.inr ⟨fun x hx => ?_, he⟩
        rcases List.mem_cons.mp hx with rfl | hx
        · exact hp
        · exact hn x hx
      · simp only [hp, ↓reduceIte] at he ⊢
        exact Or.inl ⟨a, List.mem_cons_self, hp, he⟩

theorem await_agent_holds_start : AwaitAgentHoldsStart step := by
  intro s e he hd t ht hid hat hrun hjoin hgt hok hrole hphase hclaim hfree hbusy
  have hj : (t.wait == WaitJoin) = false := Bool.eq_false_iff.2 fun h => hjoin (beq_iff_eq.1 h)
  rw [step_awaitAgent_eq he]
  obtain ⟨n, hn, htn⟩ := List.getElem_of_mem ht
  have hgetD : s.tasks.getD n default = t := by
    rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hn, htn]
    rfl
  have hti : taskIndex s.tasks e.agentStart.task = (n, true) := by
    have := C5Frames.taskIndex_nodup hd hn
    rw [hgetD, hid] at this
    exact this
  unfold awaitAgent
  dsimp only [Id.run, pure, bind]
  rw [hti]
  dsimp only
  rw [hgetD, ← hat]
  simp only [hok, hrun, hrole, hphase, hclaim, hj, bne_self_eq_false, Bool.not_true, Bool.false_or, Bool.or_false,
    Bool.false_eq_true, ↓reduceIte]
  rw [forIn_none_foldl
    (fun w => w.generation == s.generation && w.task == t.id && w.place == t.«at» && w.episode == 0)
    AgentWaiter.since _ _ _ ?pass]
  case pass =>
    intro w hw b
    dsimp only
    by_cases hm : (w.generation != s.generation || w.task != t.id || w.place != t.«at») = true
    · simp only [hm, ↓reduceIte]
      simp only [Bool.or_eq_true, bne_iff_ne, ne_eq] at hm
      rcases hm with (h | h) | h <;> simp [h]
    simp only [hm, Bool.false_eq_true, ↓reduceIte]
    simp only [Bool.or_eq_true, bne_iff_ne, ne_eq, not_or, Decidable.not_not] at hm
    obtain ⟨⟨hgen, htask⟩, hplace⟩ := hm
    have hv : (w.episode != 0 && invalidAgentWait s w == "") = false := by
      rcases hfree w hw hgen htask hplace with h0 | hs
      · simp [h0]
      · rw [← staleWait_eq] at *
        simp [hs]
    rw [hv]
    simp only [hgen, htask, hplace, beq_self_eq_true, Bool.true_and, Bool.false_eq_true, ↓reduceIte]
    split <;> rfl
  dsimp only
  simp only [hgt, hbusy, Bool.not_true, Bool.false_eq_true, ↓reduceIte]
  have hq := keeps_forgetRunningAgent (mootOwed { s, effects := [], «at» := e.«at» }
    (fun o => o.task == t.id && o.place == t.«at» && o.role == e.agentStart.role) Core.EntrySuperseded) t.id
  have hframe : AwaitFrame s (forgetRunningAgent (mootOwed { s, effects := [], «at» := e.«at» }
      (fun o => o.task == t.id && o.place == t.«at» && o.role == e.agentStart.role)
      Core.EntrySuperseded) t.id).s :=
    (AwaitFrame.mootOwed { s, effects := [], «at» := e.«at» } _ _).trans (AwaitFrame.forgetRunningAgent _ _)
  have htasks : (forgetRunningAgent (mootOwed { s, effects := [], «at» := e.«at» }
      (fun o => o.task == t.id && o.place == t.«at» && o.role == e.agentStart.role)
      Core.EntrySuperseded) t.id).s.tasks = s.tasks := by rw [hq.tasks, mootOwed_eq]
  have hwaiters : (forgetRunningAgent (mootOwed { s, effects := [], «at» := e.«at» }
      (fun o => o.task == t.id && o.place == t.«at» && o.role == e.agentStart.role)
      Core.EntrySuperseded) t.id).s.agentWaiters = s.agentWaiters := by
    unfold Workflow.forgetRunningAgent
    repeat' split
    all_goals rw [mootOwed_eq]
  have howed : (forgetRunningAgent (mootOwed { s, effects := [], «at» := e.«at» }
      (fun o => o.task == t.id && o.place == t.«at» && o.role == e.agentStart.role)
      Core.EntrySuperseded) t.id).s.owed =
      s.owed.filter (fun o => !(o.task == t.id && o.place == t.«at» && o.role == e.agentStart.role)) := by
    unfold Workflow.forgetRunningAgent
    repeat' split
    all_goals rw [mootOwed_eq]
  obtain ⟨hopens, hfr, htk, hod, hoth, g, hg, f, hf, w, hw, h1, h2, h3, h4, h5, h6, h6b, h7, h8, h9, h10, h11, h12,
    h13, h14, h15, h16, h17, h18, h18b, h19, hsince, hleaves, hmem⟩ :=
    waitAgent_holds (forgetRunningAgent (mootOwed { s, effects := [], «at» := e.«at» }
      (fun o => o.task == t.id && o.place == t.«at» && o.role == e.agentStart.role) Core.EntrySuperseded) t.id)
      t (stepAt t t.«at»).1 e.agentStart _ hrole rfl hphase
      (by rw [hq.owner, mootOwed_eq]) (by rw [hq.generation, mootOwed_eq]) hid hat hrole hphase
      (fun x hx => by
        rw [hq.effects, mootOwed_eq] at hx
        simp only [List.nil_append] at hx
        exact (mem_emitted_moot hx).1)
  refine ⟨hopens, hframe.trans hfr, by rw [htk, htasks, hrun], by rw [hod, howed], fun x hx hne => ?_, g, hg, f, hf,
    w, hw, h1, h2, h3, h4, h5, h6, h6b, h7, h8, h9, h10, h11, h12, h13, h14, h15, h16, h17, h18, h18b, h19, ?_,
    hleaves, fun x hx => ?_⟩
  · exact hoth x (by rw [hwaiters]; exact hx) hne
  · rw [hsince]
    rcases foldl_sel
        (fun w => w.generation == s.generation && w.task == t.id && w.place == t.«at» && w.episode == 0)
        AgentWaiter.since s.agentWaiters e.«at» with ⟨x, hx, hpx, hxe⟩ | ⟨hn, hxe⟩
    · simp only [Bool.and_eq_true, beq_iff_eq] at hpx
      obtain ⟨⟨⟨h1, h2⟩, h3⟩, h4⟩ := hpx
      exact Or.inl ⟨x, hx, h1, h2, h3, h4, hxe⟩
    · refine Or.inr ⟨fun x hx hm => ?_, hxe⟩
      obtain ⟨h1, h2, h3, h4⟩ := hm
      have := hn x hx
      simp [h1, h2, h3, h4] at this
  · exact (hmem x hx).imp id fun h => by rw [← hwaiters]; exact h

/-- The copy owes a free agent's start at once: `awaitAgent_owes` takes the step down the entry's path, and
`enterReady_agent_owe` names what that entry emits — the moots of the tasks owed at that place and role, then the
`owe_task` of the start and its step obligation. -/
theorem await_agent_owes_free_start : AwaitAgentOwesFreeStart step := by
  intro s e he hd t ht hid hat hrun hjoin hgt hok hrole hphase hclaim hmerge hfree hbusy howed
  rw [step_awaitAgent_eq he]
  obtain ⟨n, hn, htn⟩ := List.getElem_of_mem ht
  have hgetD : s.tasks.getD n default = t := by
    rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hn, htn]
    rfl
  have hti : taskIndex s.tasks e.agentStart.task = (n, true) := by
    have hx := C5Frames.taskIndex_nodup hd hn
    rw [hgetD, hid] at hx
    exact hx
  have hT : AwaitAgentRepeat.Takes s e.agentStart n (stepAt t t.«at»).1 := by
    refine ⟨hti, ?_, ?_, ?_, hrole, hphase, ?_, ?_⟩
    · rw [hgetD, ← hat, ← hok]
    · rw [hgetD]; exact hat
    · rw [hgetD]; exact hrun
    · rw [hgetD, ← hat]; exact hclaim
    · rw [hgetD]; exact hjoin
  have hF : AwaitAgentRepeat.Free s e.agentStart n (stepAt t t.«at»).1 := by
    unfold AwaitAgentRepeat.Free
    rw [hgetD]
    exact hbusy
  have hO : ¬ AwaitAgentRepeat.Owing s e.agentStart n (stepAt t t.«at»).1 := by
    unfold AwaitAgentRepeat.Owing
    rw [hgetD]
    intro hany
    obtain ⟨o, ho, hp⟩ := List.any_eq_true.1 hany
    simp only [Bool.and_eq_true, beq_iff_eq] at hp
    exact howed o ho ⟨hp.1.1.1, hp.1.1.2, hrole ▸ hp.1.2, hp.2⟩
  have hwaits : ∀ w ∈ s.agentWaiters, w.generation = s.generation → w.task = e.agentStart.task →
      w.place = e.agentStart.place → w.episode ≠ 0 → invalidAgentWait s w ≠ "" := by
    intro w hw hg htask hplace hep
    rcases hfree w hw hg (htask.trans hid.symm) (hplace.trans hat.symm) with h0 | hs
    · exact absurd h0 hep
    · rw [staleWait_eq] at hs
      exact hs
  rw [AwaitAgentRepeat.awaitAgent_owes s e.«at» e.agentStart n (stepAt t t.«at»).1 hT (by rw [hgetD]; exact hgt) hF
    hO hwaits]
  have hm' : ((stepAt t t.«at»).1.phase == Merging) = false := by simpa using hmerge
  let r := enterReady { s, effects := [], «at» := e.«at», carry := e.agentStart.groupReports }
    (s.tasks.getD n default) (stepAt t t.«at»).1 e.agentStart.claim e.agentStart.movedBack e.agentStart.report
    e.agentStart.reason default true e.agentStart.failed
  have hEff : (AwaitAgentRepeat.owes s e.«at» e.agentStart n (stepAt t t.«at»).1).effects = r.effects :=
    HandGroup.clearOwedHandOffWait_effects { r with carry := [] } n 0
  have hOwed : (AwaitAgentRepeat.owes s e.«at» e.agentStart n (stepAt t t.«at»).1).s.owed = r.s.owed := by
    change (clearOwedHandOffWait { r with carry := [] } n 0).s.owed = r.s.owed
    unfold clearOwedHandOffWait
    dsimp only
    split <;> rfl
  have ho := owes_owing s e.«at» e.agentStart n (stepAt t t.«at»).1 hmerge
  refine ⟨?_, ?_, ?_, ?_⟩
  · have h := Rows.opens_enterReady_eq { s, effects := [], «at» := e.«at», carry := e.agentStart.groupReports }
      (s.tasks.getD n default)
      (stepAt t t.«at»).1 e.agentStart.claim e.agentStart.movedBack e.agentStart.report e.agentStart.reason
      default true e.agentStart.failed hmerge
    simp only [Rows.opens, Rows.count] at h
    rw [hEff, ← List.countP_eq_length_filter]
    exact h
  · exact ho.2.1
  · rw [show (taskIndex s.tasks t.id).1 = n by rw [hid, hti]]
    simpa only [hgetD] using ho.1
  · rw [hEff, hOwed]
    unfold r
    rw [hgetD, enterReady_agent_owe { s, effects := [], «at» := e.«at», carry := e.agentStart.groupReports } t
      (stepAt t t.«at»).1 e.agentStart.claim
      e.agentStart.movedBack e.agentStart.report e.agentStart.reason default e.agentStart.failed
      (by rw [hm']; rfl) (by rw [hm']; rfl)]
    simp only [hm', Bool.false_and, Bool.false_eq_true, ↓reduceIte]
    have hte : ∀ x : Stepping, tellEnded x default = x := by
      intro x
      unfold tellEnded
      have : ((default : Notice).kind != "") = false := by decide
      simp only [this, Bool.false_eq_true, ↓reduceIte]
    have hre : ∀ (x : Stepping) (u : Task) (st' : LineStep) (c : String),
        (rememberRunningAgent x u st' c).effects = x.effects ∧
        (rememberRunningAgent x u st' c).s.owed = x.s.owed := by
      intro x u st' c; unfold rememberRunningAgent; split <;> exact ⟨rfl, rfl⟩
    rw [hte]
    rw [(hre _ t (stepAt t t.«at»).1 e.agentStart.claim).1, (hre _ t (stepAt t t.«at»).1 e.agentStart.claim).2]
    simp only [owedEffects, List.nil_append, List.mem_append, List.mem_cons, List.not_mem_nil, or_false]
    exact ⟨_, Or.inr (Or.inl rfl), _, Or.inr (Or.inr rfl), _, Or.inr rfl, by simp [hrole, hphase]⟩

/-- The adjacent answer locates each Open: the Open has no place field and its episode can wrap. -/
def AwaitAgentOpensAtGroupMembers (stepFn : State → Event → State × List Effect) : Prop :=
  ∀ (s : State) (e : Event), e.kind = EventAwaitAgent →
    ∀ (ti : Nat) (lineStep : LineStep), AwaitAgentRepeat.Takes s e.agentStart ti lineStep →
      grouped (s.tasks.getD ti default) = true →
      (∀ w ∈ s.agentWaiters, w.generation = s.generation → w.task = e.agentStart.task →
        w.place = e.agentStart.place → w.episode ≠ 0 → invalidAgentWait s w ≠ "") →
      let t := s.tasks.getD ti default
      let pre := handGroupPreflight { s, effects := [], «at» := e.«at» } t (groupOf t)
      ∃ xs : List (Int64 × Effect × Effect), ∃ suffix : List Effect,
        (stepFn s e).2 = pre.effects ++ suffix ∧
        suffix.filter (AwaitAgentRepeat.keepMemberAnswer pre.s t.id (groupOf t)) =
          xs.flatMap (fun a => [a.2.1, a.2.2]) ∧
        (∀ f ∈ suffix, AwaitAgentRepeat.isOwnerNotice f = true →
          ∃ p ∈ groupOf t, (stepAt t p).1.phase = Accepting ∧ f.notice.task = t.id ∧ f.notice.place = p) ∧
        (∀ f ∈ suffix, AwaitAgentRepeat.isStaleStartWithdrawal f = true →
          AwaitAgentRepeat.StaleWithdrawalOf pre.s t.id (groupOf t) f) ∧
        (xs.map Prod.fst).Sublist (groupOf t) ∧
        (∀ a ∈ xs, (stepAt t a.1).1.phase ≠ Accepting ∧ AwaitAgentRepeat.MemberAnswer t a.1 a.2.1 a.2.2 ∧
          (AwaitAgentRepeat.handoffMemberBusy s e.«at» ti e.agentStart a.1 = true ↔
            a.2.1.kind = EffectAwaitAgent)) ∧
        ∀ p ∈ groupOf t, memberStarted pre.s t p = false →
          if (stepAt t p).1.phase = Accepting then
            xs.countP (·.1 == p) = 0 ∧
              ∃ r ∈ (stepFn s e).1.runs, r.task = t.id ∧ r.place = p ∧ r.role = (stepAt t p).1.role
          else
            xs.countP (·.1 == p) = 1

private theorem count_member_answers (p : Int64) (xs : List (Int64 × Effect × Effect))
    (hn : (xs.map Prod.fst).Nodup) :
    xs.countP (·.1 == p) = if p ∈ xs.map Prod.fst then 1 else 0 := by
  induction xs with
  | nil => simp
  | cons a xs ih =>
    simp only [List.map_cons, List.nodup_cons] at hn
    rw [List.countP_cons, ih hn.2]
    by_cases ha : a.1 = p
    · have hp : p ∉ xs.map Prod.fst := by simpa only [ha] using hn.1
      simp [ha, hp]
    · have hmem : p ∈ (a :: xs).map Prod.fst ↔ p ∈ xs.map Prod.fst := by
        change p ∈ a.1 :: xs.map Prod.fst ↔ p ∈ xs.map Prod.fst
        rw [List.mem_cons]
        exact or_iff_right (Ne.symm ha)
      by_cases hp : p ∈ xs.map Prod.fst
      · rw [if_pos (hmem.2 hp), if_pos hp] <;> simp [ha]
      · rw [if_neg (fun h => hp (hmem.1 h)), if_neg hp] <;> simp [ha]

theorem await_agent_opens_at_group_members : AwaitAgentOpensAtGroupMembers step := by
  intro s e he ti stp hT hg hn
  dsimp only
  rw [step_awaitAgent_eq he, awaitAgent_hands s e.«at» e.agentStart ti stp hT hg hn]
  obtain ⟨xs, suffix, hTrace, heff, hNotice, hMoot, hsub, hanswer, hit⟩ :=
    AwaitAgentRepeat.handGroup_answers s e.«at» ti e.agentStart hg
  have hnd := List.Sublist.nodup hsub (groupOf_nodup _)
  refine ⟨xs, suffix, hTrace, heff, hNotice, hMoot, hsub, hanswer, ?_⟩
  intro p hp hf
  by_cases ha : (stepAt (s.tasks.getD ti default) p).1.phase = Accepting
  · have hnot : p ∉ xs.map Prod.fst := by
      intro hm
      obtain ⟨a, hax, hap⟩ := List.mem_map.mp hm
      exact (hanswer a hax).1 (by rwa [hap])
    rw [if_pos ha, count_member_answers p xs hnd, if_neg hnot]
    refine ⟨rfl, ?_⟩
    let t := s.tasks.getD ti default
    let q : Stepping := { s, effects := [], «at» := e.«at» }
    let pre := handGroupPreflight q t (groupOf t)
    let start' := HandGroup.handStart pre.s ti e.agentStart
    have ht : pre.s.tasks.getD ti default = t := by
      simpa only using congrArg (fun s : State => s.tasks.getD ti default)
        (HandGroup.handGroupPreflight_retires q t (groupOf t)).state
    have hRuns : (handGroup q ti e.agentStart).s.runs =
        (handMembers ti start' (groupOf t) { pre with carry := start'.groupReports }).s.runs := by
      have hOut := congrArg (fun x : State × List Effect => x.1.runs) (HandGroup.handGroup_out q ti e.agentStart)
      dsimp only at hOut
      change (handGroup q ti e.agentStart).out.1.runs = _
      rw [hOut]
      have ha : (if e.agentStart.report == default && e.agentStart.groupReports.isEmpty then
          { e.agentStart with report := completedWork pre.s t } else e.agentStart) = start' := by
        unfold start' HandGroup.handStart
        rw [ht]
      rw [ha]
      unfold clearOwedHandOffWait
      split <;> rfl
    change ∃ r ∈ (handGroup q ti e.agentStart).s.runs, r.task = t.id ∧ r.place = p ∧ r.role = (stepAt t p).1.role
    rw [hRuns]
    have hProof := handMembers_runs_member ti start' p (groupOf t)
      { pre with carry := start'.groupReports } (groupOf_nodup t) hp (by
        intro r hr
        change isStepPlace (pre.s.tasks.getD ti default) r = true
        rw [ht]
        exact mem_groupOf_isStepPlace (isStepPlace_of_grouped hg) hr) (by simpa only [ht] using hf)
      (by simpa only [ht] using ha)
    simpa only [ht] using hProof
  · rw [if_neg ha, count_member_answers p xs hnd]
    obtain ⟨a, hax, hap⟩ := hit p hp hf ha
    exact if_pos (List.mem_map.mpr ⟨a, hax, hap⟩)

namespace GroupMemberAnswer

open GroupEpisode0 (planner tester checker state hand)

def shared : State := { state [planner, tester, checker] 0 with runningAgents := [] }

def separate : State := { state [planner, tester, { checker with agent := "y" }] 0 with runningAgents := [] }

/-- The checker is free on the input, but the tester's owe holds the shared agent by the checker's turn. -/
theorem busy_at_turn :
    (let t := shared.tasks.getD 0 default
     memberBusy shared (memberView t 3) checker (claimOf shared (memberView t 3) 3) = false) ∧
    AwaitAgentRepeat.handoffMemberBusy shared hand.«at» 0 hand.agentStart 3 = true ∧
    (step shared hand).2.map (·.kind) = [EffectOweTask, EffectOpen, EffectAwaitAgent, EffectOpen] ∧
    AwaitAgentRepeat.handoffMemberBusy separate hand.«at» 0 hand.agentStart 3 = false ∧
    (step separate hand).2.map (·.kind) = [EffectOweTask, EffectOpen, EffectOweTask, EffectOpen] := by
  decide +kernel

end GroupMemberAnswer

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
      (closeOwed { s, effects := [], «at» := 0 } (fun o => o.effect == e.effect) Core.Delivered).effects) := by
  simp [step, he, EventReport, EventDelivered]

/-- C5 at an agent-available fact of another generation (`doc.go:235`, "a stale generation does nothing"): the step
changes nothing and emits nothing. -/
def StaleAgentAvailableIsQuiet (stepFn : State → Event → State × List Effect) : Prop :=
  ∀ (s : State) (e : Event), e.kind = EventAgentAvailable → e.agentGeneration ≠ s.generation →
    stepFn s e = (s, [])

theorem step_agentAvailable_eq {s : State} {e : Event} (he : e.kind = EventAgentAvailable) :
    step s e = agentAvailable s e.«at» e.agentGeneration none := by
  simp [step, he, EventReport, EventDelivered, EventPullRequest, EventAgentAvailable]

theorem stale_agent_available_is_quiet : StaleAgentAvailableIsQuiet step := by
  intro s e he hg
  rw [step_agentAvailable_eq he]
  unfold agentAvailable
  simp only [Id.run_bind, Id.run_pure, bne_iff_ne, ne_eq, hg, not_false_eq_true, ↓reduceIte]

theorem delivered_closes : DeliveredCloses step := by
  intro s e he
  rw [step_delivered_eq he, closeOwed_eq]
  dsimp only
  refine ⟨rfl, ?_, fun o ho hoe => ?_, fun hno => ?_⟩
  · cases s
    rfl
  · have hm : o ∈ s.owed.filter (fun o => o.effect == e.effect) := List.mem_filter.mpr ⟨ho, by simp [hoe]⟩
    obtain ⟨f, hf, hfe⟩ := emitted_mem (mk := closeOf s.issue Core.Delivered) (last := s.lastEffect) hm
    refine ⟨f, by simpa using hf, ?_⟩
    rw [hfe]
    exact ⟨rfl, rfl, rfl, rfl, rfl⟩
  · have hf : s.owed.filter (fun o => o.effect == e.effect) = [] :=
      List.filter_eq_nil_iff.mpr fun o ho => by simp [hno o ho]
    have hf' : s.owed.filter (fun o => !(o.effect == e.effect)) = s.owed :=
      List.filter_eq_self.mpr fun o ho => by simp [hno o ho]
    simp only [hf, hf', emitted, lastAfter, List.append_nil]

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
    (C5Witness.at_ 2).agentWaiters = [] := by
  unfold C5Frames.DistinctTasks
  decide +kernel

/-- The hypothesis of `DeliveredCloses`' first clause holds of the copy's coverage state: the implementer's step is
owed by effect 9. -/
theorem delivered_closes_coverage :
    ∃ o ∈ (C5Witness.owing (C5Witness.at_ 2) (C5Witness.owedAt 2 Implementer "i")).owed,
      o.effect = C5Witness.deliveredNine.effect := by
  decide +kernel

/-! ## The axioms check -/

/--
info: 'Workflow.stale_agent_available_is_quiet' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms stale_agent_available_is_quiet
/-- info: 'Workflow.await_agent_holds_start' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms await_agent_holds_start
/-- info: 'Workflow.await_agent_owes_free_start' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms await_agent_owes_free_start
/-- info: 'Workflow.await_agent_opens_at_group_members' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms await_agent_opens_at_group_members
/-- info: 'Workflow.GroupMemberAnswer.busy_at_turn' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms GroupMemberAnswer.busy_at_turn
/-- info: 'Workflow.delivered_closes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms delivered_closes
/-- info: 'Workflow.await_agent_holds_coverage' depends on axioms: [propext] -/
#guard_msgs in #print axioms await_agent_holds_coverage
/-- info: 'Workflow.delivered_closes_coverage' does not depend on any axioms -/
#guard_msgs in #print axioms delivered_closes_coverage

end Workflow
