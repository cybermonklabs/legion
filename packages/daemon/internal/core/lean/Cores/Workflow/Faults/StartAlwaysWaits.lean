import Cores.Workflow.StartHandedOff
import Cores.Workflow.C5Answers

/-!
# StartAlwaysWaits: the core waits for a free agent

`awaitAgent` here is the copy's before S2 (the rule at `infra-6532/head-failed-lean` 63a0cc205e18): it takes every
start the engine hands it onto a wait, whatever the agent does, because the engine had already decided the agent was
busy before it handed one over. Under S2's door the engine hands over every start, so this rule holds a start whose
agent is free: the work waits for a hand-on that may never come, since nothing holds the agent it waits for.

`fires` is the plant on a free hand-off (`StartHandedOff.free`): it opens a wait and owes nothing, where the copy
owes the start at once. `control` is the same plant on a busy hand-off (`StartHandedOff.busy`): there it is the copy,
effect for effect and field for field, so what the refutation catches is the free case alone and not a plant that
differs everywhere.
-/

namespace Workflow.Faults.StartAlwaysWaits

open Workflow Workflow.StartHandedOff

/-- The copy's `awaitAgent` before S2: every handed start waits. -/
def awaitAgent (s : State) (at_ : Core.Time) (start : Owe) : State × List Effect := Id.run do
  let (ti, ok) := taskIndex s.tasks start.task
  if !ok then return (s, [])
  let t := s.tasks.getD ti default
  let (step, ok) := stepAt t start.place
  if !ok || t.«at» != start.place || t.state != TaskRunning || step.role != start.role || step.phase != start.phase ||
      claimOf s t start.place != start.claim then
    return (s, [])
  let mut since := at_
  for w in s.agentWaiters do
    if w.generation != s.generation || w.task != t.id || w.place != t.«at» then
      continue
    if w.episode != 0 && invalidAgentWait s w == "" then
      return (s, [])
    if w.episode == 0 then
      since := w.since
  let mut st : Stepping := { s, effects := [], «at» := at_ }
  st := mootOwed st (fun o => o.task == t.id && o.place == t.«at» && o.role == step.role) Core.EntrySuperseded
  st := forgetRunningAgent st t.id
  st := waitAgent st t step start since
  return (st.s, st.effects)

/-- The copy, but an `AwaitAgent` always waits. -/
def step (s : State) (e : Event) : State × List Effect :=
  if e.kind == EventAwaitAgent then awaitAgent s e.«at» e.agentStart else Workflow.step s e

/-- On a free hand-off the plant opens a wait and owes nothing, where the copy owes the start at once and opens no
wait. -/
theorem fires :
    (step free handOff).2.map (·.kind) = [EffectAwaitAgent, EffectOpen] ∧
    (step free handOff).1.owed = [] ∧
    ((step free handOff).1.agentWaiters.headD default).task = "a" ∧
    (Workflow.step free handOff).2.map (·.kind) = [EffectOweTask, EffectOpen] ∧
    (Workflow.step free handOff).1.agentWaiters = [] := by
  decide +kernel

/-- The control: on a busy hand-off the plant is the copy. -/
theorem control : step busy handOff = Workflow.step busy handOff := by
  decide +kernel

/-- The control, wider: the plant is the copy at every event that is not an `AwaitAgent`. -/
theorem control_other_events {s : State} {e : Event} (h : ¬ e.kind = EventAwaitAgent) :
    step s e = Workflow.step s e := by
  simp only [step, beq_iff_eq, h, ↓reduceIte]

/-- CLOSED: `AwaitAgentOwesFreeStart` (`C5Answers.lean`) refuses the plant: on a free hand-off the rule owes the
start with an `owe_task`, and the plant writes an `await_agent` and no `owe_task`. -/
theorem refutes : ¬ AwaitAgentOwesFreeStart step := by
  intro h
  obtain ⟨-, -, -, g, hgm, -, -, -, -, hgk, -⟩ :=
    h free handOff rfl (by unfold C5Frames.DistinctTasks; decide +kernel) (free.tasks.headD default) (by decide +kernel) (by decide +kernel)
      (by decide +kernel) (by decide +kernel) (by decide +kernel : (free.tasks.headD default).wait ≠ WaitJoin)
      (by decide +kernel) (by decide +kernel) (by decide +kernel)
      (by decide +kernel) (by decide +kernel) (by decide +kernel) (by decide +kernel) (by decide +kernel)
      (by decide +kernel)
  have hno : ∀ x ∈ (step free handOff).2, x.kind ≠ EffectOweTask := by decide +kernel
  exact hno g hgm hgk

/-- info: 'Workflow.Faults.StartAlwaysWaits.fires' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms fires
/-- info: 'Workflow.Faults.StartAlwaysWaits.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control
/-- info: 'Workflow.Faults.StartAlwaysWaits.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes

end Workflow.Faults.StartAlwaysWaits
