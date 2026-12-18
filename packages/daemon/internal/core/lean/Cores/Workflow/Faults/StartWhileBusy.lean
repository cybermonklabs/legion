import Cores.Workflow.HandOffEndsWait

/-!
# StartWhileBusy: the core starts a step whose agent is at work

`awaitAgent` here is the copy's (the free branch ending the task's wait, LEGION 2026-12-18 08:34Z) with its busy read
dropped: every handed start whose guard passes takes the free branch, its wait ended and the start owed at once. It is
the shape S2 fails into if the engine's own busy check (`workflow/effects.go:901-1008`) is deleted and the core's
`agentBusy` is not read in its place — two starts of one agent, the double start the plan's risk line names.

`fires` is the plant on a busy hand-off (`StartHandedOff.busy`, another task's claim running under the same agent):
it owes the start where the copy holds it in a wait. `control` is the same plant on a free hand-off
(`StartHandedOff.free`): there it is the copy, so the refutation catches the busy case alone. `control_stale`: on the
two stale traces of `HandOffEndsWait`, whose agent is free, the plant is the copy, its free branch ending the wait.
-/

namespace Workflow.Faults.StartWhileBusy

open Workflow Workflow.StartHandedOff

/-- The copy's `awaitAgent` with no busy read: every handed start takes the free branch. -/
def awaitAgent (s : State) (at_ : Core.Time) (start : Owe) : State × List Effect := Id.run do
  let (ti, ok) := taskIndex s.tasks start.task
  if !ok then return (s, [])
  let t := s.tasks.getD ti default
  let (step, ok) := stepAt t start.place
  if !ok || t.«at» != start.place || t.state != TaskRunning || step.role != start.role || step.phase != start.phase ||
      claimOf s t start.place != start.claim then
    return (s, [])
  for w in s.agentWaiters do
    if w.generation != s.generation || w.task != t.id || w.place != t.«at» then
      continue
    if w.episode != 0 && invalidAgentWait s w == "" then
      return (s, [])
  let mut st : Stepping := { s, effects := [], «at» := at_ }
  let t := { t with wait := "" }
  st := { st with s.tasks := putTask st.s.tasks ti t }
  if s.owed.any (fun o => o.task == t.id && o.place == t.«at» && o.role == step.role && o.claim == start.claim) then
    return (st.s, st.effects)
  st := enterReady st t step start.claim start.movedBack start.report start.reason default true start.failed
  return (st.s, st.effects)

/-- The copy, but an `AwaitAgent` never reads the agent. -/
def step (s : State) (e : Event) : State × List Effect :=
  if e.kind == EventAwaitAgent then awaitAgent s e.«at» e.agentStart else Workflow.step s e

/-- On a busy hand-off the plant owes the start, where the copy holds it in a wait: two starts stand on the one
agent, the running claim of task `z` and the owed start of task `a`. -/
theorem fires :
    (step busy handOff).2.map (·.kind) = [EffectOweTask, EffectOpen] ∧
    (step busy handOff).1.owed.map (fun o => (o.task, o.place, o.claim)) = [("a", 2, "i")] ∧
    (step busy handOff).1.agentWaiters = [] ∧
    busy.runningAgents.map (fun a => (a.task, a.claimAgent)) = [("z", "i")] ∧
    (Workflow.step busy handOff).2.map (·.kind) = [EffectAwaitAgent, EffectOpen] ∧
    (Workflow.step busy handOff).1.owed = [] := by
  decide +kernel

/-- The control: on a free hand-off the plant is the copy. -/
theorem control : step free handOff = Workflow.step free handOff := by
  decide +kernel

/-- The control on the two stale traces: their agent is free, and the plant is the copy, its free branch ending the
task's wait. -/
theorem control_stale :
    step HandOffEndsWait.stale1 HandOffEndsWait.hand = Workflow.step HandOffEndsWait.stale1 HandOffEndsWait.hand ∧
      step HandOffEndsWait.owedStale1 HandOffEndsWait.hand =
        Workflow.step HandOffEndsWait.owedStale1 HandOffEndsWait.hand := by
  decide +kernel

/-- CLOSED: `AwaitAgentHoldsStart` (`C5Answers.lean`) refuses the plant: on a busy hand-off the rule holds the
start in a wait, and the plant owes it instead, writing no `await_agent`. -/
theorem refutes : ¬ AwaitAgentHoldsStart step := by
  intro h
  obtain ⟨-, -, -, -, -, g, hgm, -, -, -, -, hgk, -⟩ :=
    h busy handOff rfl (by unfold C5Frames.DistinctTasks; decide +kernel) (busy.tasks.headD default) (by decide +kernel) (by decide +kernel)
      (by decide +kernel) (by decide +kernel) (by decide +kernel) (by decide +kernel) (by decide +kernel)
      (by decide +kernel) (by decide +kernel) (by decide +kernel)
  have hno : ∀ x ∈ (step busy handOff).2, x.kind ≠ EffectAwaitAgent := by decide +kernel
  exact hno g hgm hgk

/-- The control, wider: the plant is the copy at every event that is not an `AwaitAgent`. -/
theorem control_other_events {s : State} {e : Event} (h : ¬ e.kind = EventAwaitAgent) :
    step s e = Workflow.step s e := by
  simp only [step, beq_iff_eq, h, ↓reduceIte]

/-- info: 'Workflow.Faults.StartWhileBusy.fires' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms fires
/-- info: 'Workflow.Faults.StartWhileBusy.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control
/-- info: 'Workflow.Faults.StartWhileBusy.control_stale' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control_stale
/-- info: 'Workflow.Faults.StartWhileBusy.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes

end Workflow.Faults.StartWhileBusy
