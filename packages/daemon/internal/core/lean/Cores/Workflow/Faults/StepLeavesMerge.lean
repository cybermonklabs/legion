import Cores.Workflow.StepKeepsMerge
import Cores.Workflow.Faults.RoundTakeThrough

/-!
# StepLeavesMerge: a whole step that moves a task off its merge while a rerun is owed

The copy's `step` with one planted function: the entry before LEGION's decision of 2026-12-18 16:27Z
(`RoundTakeThrough.enterReady`), which takes a merge already made whenever the state lets a move take it
(`takesMergeAtMove`), without reading the task's reruns. The step reaches it through the start of the task's merge
step (`awaitAgent`). Task `a` at its merge (3), its review step (2) owed again, its own pull request merged by hand
(`RoundTakeThrough.mergedByHand`): the merger's start takes the merge, and the task is verifying with the rerun of
place 2 still owed.

- `refutes`: the whole-step statement `StepKeepsMerge` refuses this step, so it is able to fail.
- `control`: the copy's `step` meets it (`step_keeps_merge`); `control_here` reads it on the same state and event: the
  copy keeps task `a` running at its merge, its rerun still owed.
-/

namespace Workflow.Faults.StepLeavesMerge

open Workflow Workflow.Faults.RoundTakeThrough

/-- The copy's `awaitAgent` with the entry before 16:27Z (`RoundTakeThrough.enterReady`), every other line as the
copy. -/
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
  if !startBusy s t step start.claim then
    if s.owed.any (fun o => o.task == t.id && o.place == t.«at» && o.role == step.role && o.claim == start.claim) then
      return (s, [])
    st := RoundTakeThrough.enterReady st t step start.claim start.movedBack start.report start.reason default true
      start.failed
    return (st.s, st.effects)
  st := mootOwed st (fun o => o.task == t.id && o.place == t.«at» && o.role == step.role) Core.EntrySuperseded
  st := forgetRunningAgent st t.id
  st := waitAgent st t step start since
  return (st.s, st.effects)

/-- The copy's `step`, its start of a task's step through the planted `awaitAgent`. -/
def step (s : State) (e : Event) : State × List Effect :=
  if e.kind == EventAwaitAgent then awaitAgent s e.«at» e.agentStart else Workflow.step s e

/-- The merger's start of task `a`'s merge. -/
def ev : Event := NewAwaitAgent 400 (mergeStart mergedByHand)

/-- The fault fires: task `a` stands at its merge, running, owing the rerun of place 2; the planted step leaves it
verifying with that rerun still owed. -/
theorem fires :
    (mergedByHand.tasks.map (·.id)).Nodup ∧
    (stepAt (mergedByHand.tasks.getD 0 default) (mergedByHand.tasks.getD 0 default).«at»).1.phase = Merging ∧
    (mergedByHand.tasks.getD 0 default).state ≠ TaskDone ∧ (mergedByHand.tasks.getD 0 default).state ≠ TaskPassed ∧
    (mergedByHand.tasks.getD 0 default).state ≠ TaskVerifying ∧ (mergedByHand.tasks.getD 0 default).reruns ≠ [] ∧
    ((step mergedByHand ev).1.tasks.getD 0 default).state = TaskVerifying ∧
    ((step mergedByHand ev).1.tasks.getD 0 default).reruns = [2] := by
  decide +kernel

/-- CLOSED: `StepKeepsMerge` refuses a step whose entry takes the merge while a rerun is owed. -/
theorem refutes : ¬ StepKeepsMerge step := fun h => by
  obtain ⟨hN, hp, hd, hpa, hv, hr, hs', hr'⟩ := fires
  rcases h mergedByHand ev 0 hN hp hd hpa hv hr with ⟨-, -, -, hv'⟩ | hr''
  · exact hv' hs'
  · rw [hr'] at hr''
    exact absurd hr'' (by decide)

theorem control : StepKeepsMerge Workflow.step := step_keeps_merge

/-- The control on the same state and event: the copy keeps task `a` running at its merge, its rerun still owed. -/
theorem control_here :
    (stepAt ((Workflow.step mergedByHand ev).1.tasks.getD 0 default)
      ((Workflow.step mergedByHand ev).1.tasks.getD 0 default).«at»).1.phase = Merging ∧
    ((Workflow.step mergedByHand ev).1.tasks.getD 0 default).state = TaskRunning ∧
    ((Workflow.step mergedByHand ev).1.tasks.getD 0 default).reruns = [2] := by
  decide +kernel

/-- info: 'Workflow.Faults.StepLeavesMerge.fires' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms fires
/-- info: 'Workflow.Faults.StepLeavesMerge.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes
/-- info: 'Workflow.Faults.StepLeavesMerge.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control
/-- info: 'Workflow.Faults.StepLeavesMerge.control_here' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control_here

end Workflow.Faults.StepLeavesMerge
