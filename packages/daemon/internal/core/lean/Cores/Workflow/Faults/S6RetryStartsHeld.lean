import Cores.Workflow.S6Cases
import Cores.Workflow.StartAgentWhole

/-!
# S6RetryStartsHeld: a retry starts a held start while its agent is at work

`retry` here starts a task that waits for its busy agent at once, as a free hand-off owes its start (`enterReady`), with
the busy read forgotten: the shape a restart takes if it releases a held step without reading the agent, a second live
start of one agent. `fires` is the plant on task `b`, waiting behind task `a` on the one agent `i`
(`SnapshotFault`): it owes `b` a start beside `a`'s. `control` is the copy: a plain retry of a held start changes
nothing.
-/

namespace Workflow.Faults.S6RetryStartsHeld

open Workflow Workflow.SnapshotFault

/-- The copy's retry, starting a task that waits for its agent at once. -/
def retry (s : State) (at_ : Core.Time) (r : Retry) : State × List Effect :=
  let t := s.tasks.getD (retryScope s r) default
  if t.wait == WaitAgent && (stepAt t t.«at»).2 && (stepAt t t.«at»).1.role == r.role then
    let st := enterReady { s, effects := [], «at» := at_ } t (stepAt t t.«at»).1 (claimOf s t t.«at») false default
      r.reason default true default
    (st.s, st.effects)
  else Workflow.retry s at_ r

/-- The copy, but a retry starts a held start at once. -/
def step (s : State) (e : Event) : State × List Effect :=
  if e.kind == EventRetry then retry s e.«at» e.retry else Workflow.step s e

/-- `b` waiting behind `a` on the one agent `i`. -/
def waiting : State := (Workflow.step withY handW).1

/-- A plain retry of `b`'s implementer step. -/
def retryB : Event := NewRetry 400 { (default : Retry) with task := "b", role := Implementer, reason := "again" }

/-- The plant owes `b` a start while `a`'s stands on the same agent. -/
theorem fires : (step waiting retryB).1.owed.map (·.task) = ["a", "b"] := by
  decide +kernel

/-- The control: the copy's plain retry of a held start changes nothing. -/
theorem control : Workflow.step waiting retryB = (waiting, []) := by
  decide +kernel

/-- `waiting` meets the per-agent invariant. -/
theorem waitingInv : AgentInv waiting := by
  refine ⟨?_, ?_, ?_⟩ <;> first | decide +kernel | (unfold C5Frames.DistinctTasks; decide +kernel)

/-- CLOSED: `StepKeepsOneLiveStart` (G2, `step_keeps_one_live_start`) refuses the plant. -/
theorem refutes : ¬ StepKeepsOneLiveStart step := by
  intro h
  have hk := h waiting retryB waitingInv (fun hk => absurd hk (by decide))
  revert hk
  decide +kernel

/-- info: 'Workflow.Faults.S6RetryStartsHeld.fires' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms fires
/-- info: 'Workflow.Faults.S6RetryStartsHeld.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control
/-- info: 'Workflow.Faults.S6RetryStartsHeld.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes

end Workflow.Faults.S6RetryStartsHeld
