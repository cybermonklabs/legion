import Cores.Workflow.HeldRelease
import Cores.Workflow.StartPasses

/-!
# StartPassOnce: the start pass of an agent-available fact runs once

`agentAvailableOnce` is `agentAvailable` as it stood before LEGION's ruling of 2026-12-19 11:23:24Z (INFRA-6532, on the
merge of S3 with #10082's head 878283a5): the stale held starts withdrawn, then one pass of the held starts
(`startPass`), not the passes (`startPasses`). `stepOnce` is the copy's `step` with that agent-available fact.

S3's start of a stale step at its own place (`rerunWaits`) puts its task's occupant in place of the one the task held,
whose task waits for nothing at its merge and may hold an agent. The input `s0`: task `x` stands at its merge with its
implementation step stale and holds agent `A` in the loader's snapshot; `y` waits for `A`, and `x`'s held start for its
stale step waits for `B`, behind `y`'s. The one pass passes over `y`'s held start (`A` is busy), then starts `x`'s,
which puts `x`'s occupant under `B` in place of the one under `A`. The fact leaves `y`'s held start ready and `A` held by
no running step (`fires`), so the guarantee of `HeldRelease.agent_available_none_ready` does not hold of it
(`refutes`). The copy's passes start `y` in a second pass and leave no held start ready (`fixed`, `valid`).

The control: where the pass frees no agent (`c0`, the same input with no running step), the passes run once
(`StartPasses.startPasses_once`) and the plant answers as the copy (`control`).
-/

namespace Workflow.Faults.StartPassOnce

open Workflow HeldRelease

/-- `agentAvailable` with the start loop run once. -/
def agentAvailableOnce (s : State) (at_ : Core.Time) (generation : Int64)
    (point : Option WorkPoint) : State × List Effect := Id.run do
  if generation != s.generation then return (s, [])
  let mut st : Stepping := { s, effects := [], «at» := at_ }
  if point.isNone then
    let mut i := 0
    for _ in s.agentWaiters do
      let w := st.s.agentWaiters.getD i default
      if w.episode != 0 then
        let by_ := invalidAgentWait st.s w
        if by_ != "" then
          st := mootAgentWait st i by_
          continue
      i := i + 1
  if st.s.lingers then return (st.s, st.effects)
  st := startPass st generation point
  return (st.s, st.effects)

/-- The copy's `step` with the agent-available fact's start loop run once. -/
def stepOnce (s : State) (e : Event) : State × List Effect :=
  if e.kind = EventAgentAvailable then agentAvailableOnce s e.«at» e.agentGeneration none else step s e

/-- The guarantee of `HeldRelease.agent_available_none_ready`, over a step function. -/
def NoneReady (stepFn : State → Event → State × List Effect) : Prop :=
  ∀ (s : State) («at» : Core.Time), s.lingers = false → LoadContract s →
    ∀ j, ¬ StartReady (stepFn s (NewAgentAvailable «at» s.generation)).1 j

def implStep (agent claim : String) : LineStep :=
  { (default : LineStep) with phase := Implementing, role := Implementer, claim, implements := true, agent }

def mergeStep : LineStep := { (default : LineStep) with phase := Merging, role := "merger" }

/-- `x` stands at its merge (place 2), its implementation step (place 1) stale. -/
def taskX : Task :=
  { (default : Task) with
    id := "x", line := [implStep "B" "cx", mergeStep], «at» := 2, state := TaskRunning, wait := "", reruns := [1] }

/-- `y` waits for agent `A` at its step. -/
def taskY : Task :=
  { (default : Task) with
    id := "y", line := [implStep "A" "cy"], «at» := 1, state := TaskRunning, wait := WaitAgent }

def startAt1 (task claim : String) : Owe :=
  { (default : Owe) with claim, role := Implementer, task, place := 1, phase := Implementing }

/-- `y`'s held start, for `A` (episode 1). -/
def wy : AgentWaiter :=
  { generation := 3, task := "y", place := 1, role := Implementer, claim := "cy", agent := "A",
    claimAgent := "cy", since := 0, episode := 1, childrenHeld := false, start := startAt1 "y" "cy" }

/-- `x`'s held start of its stale step at its own place, for `B` (episode 2), behind `y`'s. -/
def wx : AgentWaiter :=
  { generation := 3, task := "x", place := 1, role := Implementer, claim := "cx", agent := "B",
    claimAgent := "cx", since := 0, episode := 2, childrenHeld := false, start := startAt1 "x" "cx" }

/-- The input: `x`'s step holds `A` in the loader's snapshot; it waits for nothing, so `WaitersRunNothing` allows it. -/
def s0 : State :=
  { (default : State) with
    issue := "L-1", tree := "L-1", generation := 3, owner := "L-1/architect", runningAgentsKnown := true,
    tasks := [taskX, taskY], lastEffect := 2, agentWaiters := [wy, wx],
    runningAgents := [{ task := "x", place := 2, agent := "A", claimAgent := "zz", childrenHeld := false }] }

/-- The control's input: no running step, so no pass frees an agent. -/
def c0 : State := { s0 with runningAgents := [] }

/-- The agent-available fact of the generation. -/
def fact : Event := NewAgentAvailable 100 3

/-- The fault fires at `s0`: `y`'s held start is not ready before the fact and `x`'s is; the one pass starts `x`'s,
which puts `x`'s occupant under `B` in place of the one under `A`, and leaves `y`'s held start ready. -/
theorem fires :
    s0.lingers = false ∧ LoadContract s0 ∧ ¬ StartReady s0 0 ∧ StartReady s0 1 ∧
    (stepOnce s0 fact).1.agentWaiters.map (·.task) = ["y"] ∧
    (stepOnce s0 fact).1.runningAgents.map (fun o => (o.task, o.agent)) = [("x", "B")] ∧
    StartReady (stepOnce s0 fact).1 0 := by
  decide +kernel

/-- The copy at `s0`: the second pass starts `y` (its `Close` `started`, episode 1), and no held start is left. -/
theorem fixed :
    Witness.startsEpisode (step s0 fact).2 1 = true ∧ Witness.startsEpisode (step s0 fact).2 2 = true ∧
    (step s0 fact).1.agentWaiters = [] ∧ ∀ j, ¬ StartReady (step s0 fact).1 j :=
  ⟨by decide +kernel, by decide +kernel, by decide +kernel,
    agent_available_none_ready s0 100 fires.1 fires.2.1⟩

/-- The copy meets the guarantee. -/
theorem valid : NoneReady step := agent_available_none_ready

theorem refutes : ¬ NoneReady stepOnce := fun h => h s0 100 fires.1 fires.2.1 0 fires.2.2.2.2.2.2

/-- The control: at `c0` the pass frees no agent, so the passes are the one pass (`startPasses_once`), and the plant
answers as the copy, starting both held starts. -/
theorem control :
    freesAgent (reconciled c0 100).s (startPass (reconciled c0 100) 3 none).s = false ∧
    startPasses 3 none ((reconciled c0 100).s.agentWaiters.length + 1) (reconciled c0 100) =
      startPass (reconciled c0 100) 3 none ∧
    Witness.startsEpisode (step c0 fact).2 1 = true ∧ Witness.startsEpisode (step c0 fact).2 2 = true ∧
    stepOnce c0 fact = step c0 fact := by
  have h : freesAgent (reconciled c0 100).s (startPass (reconciled c0 100) 3 none).s = false := by decide +kernel
  exact ⟨h, StartPasses.startPasses_once _ _ _ _ h, by decide +kernel, by decide +kernel, by decide +kernel⟩

/-- info: 'Workflow.Faults.StartPassOnce.fires' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms fires
/-- info: 'Workflow.Faults.StartPassOnce.fixed' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms fixed
/-- info: 'Workflow.Faults.StartPassOnce.valid' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms valid
/-- info: 'Workflow.Faults.StartPassOnce.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes
/-- info: 'Workflow.Faults.StartPassOnce.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control

end Workflow.Faults.StartPassOnce
