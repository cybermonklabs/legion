import Cores.ProgressLine.Workflow.StartHandedOff

namespace ProgressLine
open _root_.Workflow

/-!
# One decider of a start: no double start, no lost start, an owed start not checked again

S2 of the one-decider plan (INFRA-3570). The engine hands the core every start it makes; these are the three
statements the hand-off must meet, over every state, beside the repeat rule
(`AwaitAgentAgainChangesNothing`, `AwaitAgentRepeat.lean`) and the two answers themselves
(`AwaitAgentHoldsStart`, `AwaitAgentOwesFreeStart`, `C5Answers.lean`):

- `NoDoubleStart` (a): a hand-off makes one start of its task, never two — one `owe_task` where the agent is free,
  one `await_agent` where it is busy, and never one of each.
- `NoLostStart` (b): a hand-off whose task runs at its place, on its step, that the core neither owes nor holds a
  wait for, is answered: it owes the start or it holds it. The step is silent only in the three cases the rule
  names (the guard refuses it, a valid wait of it stands, or the core owes it already).
- `OwedStartNotCheckedAgain` (d): a hand-off of a start the core already owes, on that claim, changes nothing but the
  task's wait, which it ends (LEGION's rule of 2026-12-18 08:34Z, the free branch ends the wait): where the task waits
  for nothing, as after the hand-off that owed the start, it changes nothing.

The merge is left out of (a) and (b): a start at a merge place reserves no agent (`agentBusyUnder`), and what the
core does with a merge already made is row 5's rule (`takeMerge`), not this one's.
-/

namespace Workflow

open AwaitAgentRepeat

/-- The starts of `task` a step emits: its `owe_task`s and `await_agent`s (`Rows.isStart`). -/
abbrev startsOf (task : String) (out : State × List Effect) : Nat :=
  out.2.countP (Rows.isStart task)

/-- (a) No double start: a hand-off whose guard passes makes one start of its task — the `owe_task` of a free
agent's start, or the `await_agent` of a busy one — and the effects hold no second one. -/
def NoDoubleStart (stepFn : State → Event → State × List Effect) : Prop :=
  ∀ (s : State) (e : Event), e.kind = EventAwaitAgent →
    ∀ (ti : Nat) (step : LineStep), AwaitAgentRepeat.Takes s e.agentStart ti step → step.phase ≠ Merging →
      startsOf (s.tasks.getD ti default).id (stepFn s e) ≤ 1

/-- (b) No lost start: where the guard passes, no valid core-owned wait of that task, place and generation stands
and the core owes no start of it there, the step answers with a start of its own: an `owe_task` where the agent is
free, an `await_agent` where it is busy. -/
def NoLostStart (stepFn : State → Event → State × List Effect) : Prop :=
  ∀ (s : State) (e : Event), e.kind = EventAwaitAgent →
    ∀ (ti : Nat) (step : LineStep), AwaitAgentRepeat.Takes s e.agentStart ti step → step.phase ≠ Merging →
      (∀ w ∈ s.agentWaiters, w.generation = s.generation → w.task = e.agentStart.task →
        w.place = e.agentStart.place → w.episode ≠ 0 → invalidAgentWait s w ≠ "") →
      ¬ AwaitAgentRepeat.Owing s e.agentStart ti step →
      ∃ g ∈ (stepFn s e).2, g.kind = EffectOweTask ∨ g.kind = EffectAwaitAgent

/-- (d) An owed start is not checked again: where the core owes a start of that task at that place and role on
that claim and the agent is free, the hand-off changes nothing but the task's wait, which it ends
(`AwaitAgentRepeat.endWait`); where the task waits for nothing, it changes nothing. -/
def OwedStartNotCheckedAgain (stepFn : State → Event → State × List Effect) : Prop :=
  ∀ (s : State) (e : Event), e.kind = EventAwaitAgent →
    ∀ (ti : Nat) (step : LineStep), AwaitAgentRepeat.Takes s e.agentStart ti step → AwaitAgentRepeat.Free s e.agentStart ti step →
      AwaitAgentRepeat.Owing s e.agentStart ti step →
      (∀ w ∈ s.agentWaiters, w.generation = s.generation → w.task = e.agentStart.task →
        w.place = e.agentStart.place → w.episode ≠ 0 → invalidAgentWait s w ≠ "") →
      stepFn s e = (AwaitAgentRepeat.endWait s ti, []) ∧ ((s.tasks.getD ti default).wait = "" → stepFn s e = (s, []))

/-- A taken start makes one start of its task and none of any other. -/
theorem held_starts_le (id : String) (s : State) (at_ : Core.Time) (start : Owe) (ti : Nat) (step : LineStep)
    (since : Core.Time) : Rows.starts id (AwaitAgentRepeat.held s at_ start ti step since) ≤ 1 := by
  unfold AwaitAgentRepeat.held
  rw [Rows.starts_waitAgent_eq]
  have h1 : Rows.starts id (forgetRunningAgent (mootOwed { s, effects := [], «at» := at_ }
      (fun o => o.task == (s.tasks.getD ti default).id && o.place == (s.tasks.getD ti default).«at» &&
        o.role == step.role) Core.EntrySuperseded) (s.tasks.getD ti default).id) = 0 := by
    simp only [Rows.starts, Rows.count_forget, Rows.starts_mootOwed]
    rfl
  rw [h1]
  split <;> omega

theorem no_double_start : NoDoubleStart step := by
  intro s e he ti step hT hm
  rw [step_awaitAgent_eq he]
  rcases AwaitAgentRepeat.awaitAgent_cases s e.«at» e.agentStart with h | ⟨ti', step', -, -, -, h⟩ |
    ⟨ti', step', hT', hF', hO', h⟩ | ⟨ti', step', since, hT', hb', h⟩ <;> rw [h]
  · simp [startsOf]
  · simp [startsOf]
  · refine Nat.le_trans (Rows.starts_enterReady_le _ _ _ _ _ _ _ _ _ _ _) ?_
    simp only [Rows.starts, Rows.count, Rows.one]
    split <;> simp
  · exact held_starts_le _ s e.«at» e.agentStart ti' step' since

theorem owed_start_not_checked_again : OwedStartNotCheckedAgain step := by
  intro s e he ti step hT hF hO hn
  rw [step_awaitAgent_eq he]
  exact ⟨AwaitAgentRepeat.awaitAgent_owing s e.«at» e.agentStart ti step hT hF hO hn,
    AwaitAgentRepeat.awaitAgent_owing_idle s e.«at» e.agentStart ti step hT hF hO hn⟩

theorem no_lost_start : NoLostStart step := by
  intro s e he ti step hT hm hn hO
  rw [step_awaitAgent_eq he]
  by_cases hF : AwaitAgentRepeat.Free s e.agentStart ti step
  · rw [AwaitAgentRepeat.awaitAgent_owes s e.«at» e.agentStart ti step hT hF hO hn]
    obtain ⟨g, hgm, hgk⟩ := owes_owe_task s e.«at» e.agentStart ti step hm
    exact ⟨g, hgm, Or.inl hgk⟩
  · obtain ⟨since, h2⟩ := AwaitAgentRepeat.awaitAgent_takes s e.«at» e.agentStart ti step hT hF hn
    obtain ⟨-, -, -, -, -, -, -, ⟨g, hgm, hgk⟩, -⟩ := AwaitAgentRepeat.held_holds s e.«at» e.agentStart ti step since hT
    rw [h2]
    exact ⟨g, hgm, Or.inr hgk⟩

/-- info: 'ProgressLine.Workflow.no_double_start' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms no_double_start
/-- info: 'ProgressLine.Workflow.owed_start_not_checked_again' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms owed_start_not_checked_again
/-- info: 'ProgressLine.Workflow.no_lost_start' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms no_lost_start

end Workflow

end ProgressLine
