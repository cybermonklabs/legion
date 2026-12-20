import Cores.Workflow.StartAgentExclusive

/-!
# MergeReservesNothing: a merge that never finds its merger's agent busy

#10082's rule, before LEGION's rule of 2026-12-18 03:02Z reached the core: `agentBusyUnder` answered "not busy" for a
step at a merge (`core/workflow/step.go:465` at #10082's head, removed by fd19e2255b24), so a merger's start was owed
whatever its agent worked. `awaitAgent` here is the copy's with that one guard planted.

Two cases, each a state that meets every hypothesis of `handoff_decides_one_live_start`:

* Two merges of one plan stand at place 6 under the one merger claim `m`, the record listing both as running steps
  (`twoMerges`). The plant owes `a`'s merger start and then `b`'s: two live starts of the agent `m` (`fires`). The copy
  holds `b`'s start in a wait behind `a`'s.
* Task `a` stands at its merge and task `b` at its implementer step, the line naming the one planned agent `x` for both,
  which plan validation allows (`AgentOf`, `plan/validate.go:826`) (`mergeBesideWork`). The plant owes `a`'s merger
  start beside `b`'s live start of `x` (`fires_beside`). The copy holds `a`'s start in a wait.

The guarantee holds of the copy with no contract on how many tasks a plan merges (`copy_decides`) and refuses the plant
in both cases (`refutes`, `refutes_beside`). `control` is the plant on a hand-off at a step that is no merge, where it
is the copy.
-/

namespace Workflow.Faults.MergeReservesNothing

open Workflow

/-- The copy's `awaitAgent` with #10082's merge guard: a start at a merge never finds its agent busy. -/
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
  if !(step.phase != Merging && startBusy s t step start.claim) then
    if s.owed.any (fun o => o.task == t.id && o.place == t.«at» && o.role == step.role && o.claim == start.claim) then
      return (s, [])
    st := enterReady st t step start.claim start.movedBack start.report start.reason default true start.failed
    return (st.s, st.effects)
  st := mootOwed st (fun o => o.task == t.id && o.place == t.«at» && o.role == step.role) Core.EntrySuperseded
  st := forgetRunningAgent st t.id
  st := waitAgent st t step start since
  return (st.s, st.effects)

/-- The copy, but a start at a merge never reads its agent. -/
def step (s : State) (e : Event) : State × List Effect :=
  if e.kind == EventAwaitAgent then awaitAgent s e.«at» e.agentStart else Workflow.step s e

/-- The merger's start of task `id`: its merge step at place 6, on claim `m`. -/
def mergerStart (id : String) : Owe :=
  { (default : Owe) with claim := "m", role := Merger, task := id, place := 6, phase := Merging }

/-- Tasks `a` and `b` at their merge, both running steps of the record under the claim `m`. -/
def twoMerges : State :=
  { Witness.at_ 6 with
    runningAgentsKnown := true,
    tasks := [{ Witness.task with «at» := 6 }, { Witness.task with id := "b", «at» := 6 }],
    runningAgents := [{ task := "a", place := 6, agent := "", claimAgent := "m", childrenHeld := false },
                      { task := "b", place := 6, agent := "", claimAgent := "m", childrenHeld := false }] }

def handA : Event := NewAwaitAgent 300 (mergerStart "a")

def handB : Event := NewAwaitAgent 310 (mergerStart "b")

/-- The merge step and the implementer step of one line name the one planned agent `x`. -/
def lineX : List LineStep :=
  [Witness.stepOf Planning Planner "p", { Witness.stepOf Implementing Implementer "i" true with agent := "x" },
   Witness.stepOf Testing Tester "t", Witness.stepOf Reviewing Reviewer "v", Witness.stepOf Retro Implementer "i",
   { Witness.stepOf Merging Merger "m" with agent := "x" }]

/-- Task `a` at its merge and task `b` at its implementer step, both on the line `lineX`: `b` runs under the agent `x`
with no wait, a live start that reserves `x`. -/
def mergeBesideWork : State :=
  { Witness.at_ 6 with
    runningAgentsKnown := true,
    tasks := [{ Witness.task with line := lineX, «at» := 6 }, { Witness.task with id := "b", line := lineX, «at» := 2 }],
    runningAgents := [{ task := "a", place := 6, agent := "x", claimAgent := "m", childrenHeld := false },
                      { task := "b", place := 2, agent := "x", claimAgent := "i", childrenHeld := false }] }

/-- Guarantee 2 at a hand-off over a step function, as `handoff_decides_one_live_start` states it of the copy: where
the snapshot is whole and the occupants of the live starts but the handed task's are apart, a hand-off that answers
leaves at most one live start per agent. -/
def HandoffDecidesOneLiveStart (stepFn : State → Event → State × List Effect) : Prop :=
  ∀ (s : State) (e : Event), e.kind = EventAwaitAgent → C5Frames.DistinctTasks s → RunningSnapshot s →
    OccupantsApartBut s e.agentStart.task →
    (∃ f ∈ (stepFn s e).2, f.kind = EffectOweTask ∨ f.kind = EffectAwaitAgent) → OneLiveStartPerAgent (stepFn s e).1

/-- The copy meets it. -/
theorem copy_decides : HandoffDecidesOneLiveStart Workflow.step :=
  fun s e he hd hsnap hap hf => ((handoff_decides_one_live_start s e he hd hsnap hap).2.2 hf).2

/-- The plant owes `a`'s merger start; after it, `b`'s hand-off meets the hypotheses, and the plant owes `b`'s start
too: two live starts of the merger agent `m`. The copy holds `b`'s start in a wait and keeps one live start. -/
theorem fires :
    (step twoMerges handA).2.map (·.kind) = [EffectOweTask, EffectOpen] ∧
    ((step twoMerges handA).1.tasks.map (·.id)).Nodup ∧ RunningSnapshot (step twoMerges handA).1 ∧
    OccupantsApartBut (step twoMerges handA).1 "b" ∧
    (step (step twoMerges handA).1 handB).2.map (·.kind) = [EffectOweTask, EffectOpen] ∧
    ¬ OneLiveStartPerAgent (step (step twoMerges handA).1 handB).1 ∧
    (Workflow.step (step twoMerges handA).1 handB).2.map (·.kind) = [EffectAwaitAgent, EffectOpen] ∧
    OneLiveStartPerAgent (Workflow.step (step twoMerges handA).1 handB).1 := by
  decide +kernel

/-- CLOSED: guarantee 2 refuses the plant: `b`'s hand-off meets its hypotheses, and the plant's answer leaves two live
starts of one agent. -/
theorem refutes : ¬ HandoffDecidesOneLiveStart step := by
  intro h
  obtain ⟨-, hd, hsnap, hap, -, hno, -, -⟩ := fires
  exact hno (h _ handB rfl hd hsnap hap ⟨(step (step twoMerges handA).1 handB).2.getD 0 default, by decide +kernel,
    Or.inl (by decide +kernel)⟩)

/-- The plant owes `a`'s merger start while `b`'s live start holds the agent `x` that start runs as: two live starts
of `x`. The state meets the hypotheses; the copy holds `a`'s start in a wait and keeps one live start. -/
theorem fires_beside :
    (mergeBesideWork.tasks.map (·.id)).Nodup ∧ RunningSnapshot mergeBesideWork ∧
    OccupantsApartBut mergeBesideWork "a" ∧
    (step mergeBesideWork handA).2.map (·.kind) = [EffectOweTask, EffectOpen] ∧
    ¬ OneLiveStartPerAgent (step mergeBesideWork handA).1 ∧
    (Workflow.step mergeBesideWork handA).2.map (·.kind) = [EffectAwaitAgent, EffectOpen] ∧
    OneLiveStartPerAgent (Workflow.step mergeBesideWork handA).1 := by
  decide +kernel

/-- CLOSED: guarantee 2 refuses the plant beside another step's live start of the merger's agent. -/
theorem refutes_beside : ¬ HandoffDecidesOneLiveStart step := by
  intro h
  obtain ⟨hd, hsnap, hap, -, hno, -, -⟩ := fires_beside
  exact hno (h _ handA rfl hd hsnap hap ⟨(step mergeBesideWork handA).2.getD 0 default, by decide +kernel,
    Or.inl (by decide +kernel)⟩)

/-- The control: on a hand-off at a step that is no merge (an implementer's, its agent free) the plant is the copy. -/
theorem control : step StartHandedOff.free StartHandedOff.handOff =
    Workflow.step StartHandedOff.free StartHandedOff.handOff := by
  decide +kernel

/-- The control, wider: the plant is the copy at every event that is not an `AwaitAgent`. -/
theorem control_other_events {s : State} {e : Event} (h : ¬ e.kind = EventAwaitAgent) :
    step s e = Workflow.step s e := by
  simp only [step, beq_iff_eq, h, ↓reduceIte]

/-- info: 'Workflow.Faults.MergeReservesNothing.copy_decides' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms copy_decides
/-- info: 'Workflow.Faults.MergeReservesNothing.fires' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms fires
/-- info: 'Workflow.Faults.MergeReservesNothing.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes
/-- info: 'Workflow.Faults.MergeReservesNothing.fires_beside' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms fires_beside
/-- info: 'Workflow.Faults.MergeReservesNothing.refutes_beside' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes_beside
/-- info: 'Workflow.Faults.MergeReservesNothing.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control

end Workflow.Faults.MergeReservesNothing
