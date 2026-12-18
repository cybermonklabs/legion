import Cores.Workflow.PlanIntakeSim

/-!
# PlanIntakeSettleDrops: a core step that drops a task, which the kept-tasks simulation must catch

INFRA-6532, guarantee 8a. The control of `PlanIntakeSim.lean`'s checker: with the disposition rule's intake
(`planVersionDisposed`), which refuses every removal of a task with implementation work, the simulation finds no
counterexample over its seeds (`PlanIntakeRuns.lean`). A checker that cannot fail would report the same. So the plant
puts a removal where the intake cannot refuse it: `dropHeldStep` is the copy's `step`, but its `Settle` drops each held
task (a task the record holds or stops, `line.go:204-210`). The same search over the same seeds finds a counterexample in
754 of the 1000 runs, the first in seed 1, whose removing act is the `Settle`, and counts the core events that drop a
task (1606), where the copy's step has none.

- `refutes : ¬ KeptTasks disposed dropHeldStep`: the search's first counterexample, shrunk: `a` starts in the close of
  fact 0, the owner stops it in fact 1, and the close's `Settle` drops it.
- `control`: the copy's `step` on the same run keeps every task.
- `breaks_hypothesis : ¬ StepKeepsIds dropHeldStep`: the plant breaks the one property of the core `kept_of_step` assumes.
-/

namespace Workflow.Faults.PlanIntakeSettleDrops

open Workflow Workflow.PlanIntake

/-- The copy's step, with a `Settle` that drops each held task. -/
def dropHeldStep (s : State) (e : Event) : State × List Effect :=
  let out := step s e
  if e.kind == EventSettle then ({ out.1 with tasks := out.1.tasks.filter (·.state != TaskHeld) }, out.2) else out

/--
info: disposition rule: 1000 runs (seeds 1-1000, 10 facts each), 19850 acts; 754 runs remove a task with implementation work; every run replays through runFacts: true; core events that add, drop or reorder a task: 1606
first counterexample: seed 1, after 1 runs
  plan [blk "a" 1 [], blk "b" 0 ["a"]], attests true
  fact 5, settle: removed task a (stopped) with a step_starts row, a run of reviewer at 2, commit h1.1, commit h5.2, commit h1.2, an open pull request
shrunk: plan [blk "a" 1 []], attests true
  run [[], [Choice.stop "a"]]
  fact 1, settle: removed task a (stopped) with a step_starts row
  fact 1: stop_task a: taken
outside the kept-tasks property: 16 acts in 16 runs change the line of a task with implementation work
  first: seed 44, fact 3, version [blk "a" 1 [], blk "b" 0 [], blk "n3.1" 1 []]: taken: changed the line of task b (stopped) with a step_starts row
-/
#guard_msgs in
#eval printLines (search disposed disposed dropHeldStep)

/-- The shrunk counterexample's first plan. -/
def cxPlan : List Block := [blk "a" 1 []]

/-- The shrunk counterexample's run. -/
def cxRun : List (List Choice) := [[], [Choice.stop "a"]]

/-- The plant fails 8a's kept-tasks property under the disposition rule's intake. -/
theorem refutes : ¬ KeptTasks disposed dropHeldStep := fun h =>
  absurd (h cxPlan true cxRun (by decide)) (by decide +kernel)

/-- The control: the copy's step on the same run keeps every task. -/
theorem control : (simulate disposed step (initial cxPlan true) cxRun).found = none := by
  decide +kernel

/-- A state of one held task. -/
def heldOne : State := { (default : State) with tasks := [{ (default : Task) with id := "a", state := TaskHeld }] }

/-- The plant drops a task: it breaks `StepKeepsIds`, the one property of the core `kept_of_step` assumes. -/
theorem breaks_hypothesis : ¬ StepKeepsIds dropHeldStep := fun h =>
  absurd (h heldOne (NewSettle 0) (by decide)) (by decide +kernel)

/-- info: 'Workflow.Faults.PlanIntakeSettleDrops.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes
/-- info: 'Workflow.Faults.PlanIntakeSettleDrops.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control
/--
info: 'Workflow.Faults.PlanIntakeSettleDrops.breaks_hypothesis' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms breaks_hypothesis

end Workflow.Faults.PlanIntakeSettleDrops
