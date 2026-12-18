import Cores.Workflow.PlanIntakeSim

/-!
# The kept-tasks simulation's runs, and today's counterexample as a theorem (INFRA-6532, guarantee 8a)

Each search below is the whole of its output, held by `#guard_msgs`, so a change of the model, the generator or the
core's step that changes a result fails the build. Every run replays through the shared fact (`Progress.runFacts`) to
the state the simulation left, and no core event of any run adds, drops or reorders a task.

- Today's intake: 214 of the 1000 runs remove a task with implementation work. The first is seed 3, the third run. Its
  shrunk run is the trace's case (`TestPlanDropCheckStoppedTaskWithWorkIsDropped`): one task `a`, started by the close
  of fact 0 (a step_starts row); in fact 1 the owner stops it, then gives a version without it, which is taken.
- Control (a), the disposition rule's intake (`planVersionDisposed`): no counterexample over the same seeds, nor over
  the 1000 runs today's generator made, the 214 failing ones among them.
- `today_refutes : ¬ KeptTasks today step`, from the shrunk run, checked by the kernel; `today_cx_task`: what it removes;
  `today_cx_disposed`: the disposition rule's intake keeps every task on the same run.

Outside the kept-tasks property, 8a's other half: under either intake, a version changes the line of a stopped task
with implementation work (136 acts in 131 of today's runs).

Control (b), a planted core step that drops a task, is `Faults/PlanIntakeSettleDrops.lean`.
-/

namespace Workflow
namespace PlanIntake

open Progress

/-! ## Today's intake -/

/--
info: today: 1000 runs (seeds 1-1000, 10 facts each), 19984 acts; 214 runs remove a task with implementation work; every run replays through runFacts: true; core events that add, drop or reorder a task: 0
first counterexample: seed 3, after 3 runs
  plan [blk "a" 0 [], blk "b" 0 []], attests true
  fact 3, version [blk "b" 0 [], blk "n3.1" 1 []]: taken: removed task a (stopped) with a step_starts row, commit h2.0, an open pull request
shrunk: plan [blk "a" 0 []], attests true
  run [[], [Choice.stop "a", Choice.version [blk "b" 0 [], blk "n3.1" 1 []]]]
  fact 1, version [blk "b" 0 [], blk "n3.1" 1 []]: taken: removed task a (stopped) with a step_starts row
  fact 1: stop_task a: taken
  fact 1: version [blk "b" 0 [], blk "n3.1" 1 []]: taken
outside the kept-tasks property: 136 acts in 131 runs change the line of a task with implementation work
  first: seed 13, fact 6, version [blk "n4.0" 1 []]: taken: changed the line of task n4.0 (stopped) with a step_starts row
-/
#guard_msgs in
#eval printLines (search today today step)

/-! ## Control (a): the disposition rule, on the same seeds, and on today's runs -/

/--
info: disposition rule: 1000 runs (seeds 1-1000, 10 facts each), 19984 acts; 0 runs remove a task with implementation work; every run replays through runFacts: true; core events that add, drop or reorder a task: 0
no counterexample
outside the kept-tasks property: 141 acts in 136 runs change the line of a task with implementation work
  first: seed 13, fact 6, version [blk "a" 1 [], blk "b" 1 ["a"]]: taken: changed the line of task a (stopped) with a step_starts row, commit h1.0, an open pull request
-/
#guard_msgs in
#eval printLines (search disposed disposed step)

/--
info: disposition rule on the runs of today: 1000 runs (seeds 1-1000, 10 facts each), 19984 acts; 0 runs remove a task with implementation work; every run replays through runFacts: true; core events that add, drop or reorder a task: 0
no counterexample
outside the kept-tasks property: 109 acts in 106 runs change the line of a task with implementation work
  first: seed 18, fact 3, version [blk "a" 1 [], blk "b" 1 [], blk "n3.0" 0 []]: taken: changed the line of task a (stopped) with a step_starts row
-/
#guard_msgs in
#eval printLines (search today disposed step)

/-! ## Today's counterexample, checked by the kernel -/

/-- The shrunk counterexample's first plan: one task of one implementation step. -/
def cxPlan : List Block := [blk "a" 0 []]

/-- The shrunk counterexample's run: fact 0 has no act (its close starts `a`); fact 1 stops `a`, then gives a version
without it. -/
def cxRun : List (List Choice) := [[], [Choice.stop "a", Choice.version [blk "b" 0 [], blk "n3.1" 1 []]]]

/-- Today's intake fails 8a's kept-tasks property. -/
theorem today_refutes : ¬ KeptTasks today step := fun h =>
  absurd (h cxPlan true cxRun (by decide)) (by decide +kernel)

/-- What the run removes: task `a`, stopped, whose step started (a step_starts row), in fact 1, by the version. -/
theorem today_cx_task :
    ((simulate today step (initial cxPlan true) cxRun).found.map fun x => (x.fact, x.task, x.state, x.work.started)) =
      some (1, "a", .stopped, true) := by
  decide +kernel

/-- The disposition rule's intake keeps every task on the same run: it refuses the version. -/
theorem today_cx_disposed : (simulate disposed step (initial cxPlan true) cxRun).found = none := by
  decide +kernel

/-- info: 'Workflow.PlanIntake.today_refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms today_refutes
/-- info: 'Workflow.PlanIntake.today_cx_task' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms today_cx_task
/-- info: 'Workflow.PlanIntake.today_cx_disposed' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms today_cx_disposed

end PlanIntake
end Workflow
