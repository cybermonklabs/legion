import Cores.Workflow.PlanIntakeSim

/-!
# The kept-tasks simulation's runs, and today's counterexample as a theorem (INFRA-6532, guarantee 8a)

Each search below is the whole of its output, held by `#guard_msgs`, so a change of the model, the generator or the
core's step that changes a result fails the build. Every run replays through the shared fact (`Progress.runFacts`) to
the state the simulation left, and no core event of any run adds, drops or reorders a task.

- Today's intake: 214 of the 1000 runs remove a task with implementation work. The first is seed 3, the third run. Its
  shrunk run is the trace's case (`TestPlanDropCheckStoppedTaskWithWorkIsDropped`): one task `a`, started by the close
  of fact 0 (a step_starts row); in fact 1 the owner stops it, then gives a version without it, which is taken.
- The decided intake (`planVersionDecided`: spec lines 590-592, LEGION 2026-12-18 05:03Z): no counterexample over the
  same seeds, nor over the 1000 runs today's generator made, the 214 failing ones among them. It takes every version that
  changes the steps of a stopped task with work (147 tasks in 136 runs; every task whose steps a version changed while it
  had work was stopped), as LEGION decided.
- `today_refutes : ¬ KeptTasks today step`, from the shrunk run, checked by the kernel; `today_cx_task`: what it removes;
  `today_cx_decided`: the decided intake keeps every task on the same run; `decided_takes_steps`: the decided intake
  takes a version that changes only the steps of the stopped task `a`, which starts again at step 1 of its new line.

The planted core step that drops a task is `Faults/PlanIntakeSettleDrops.lean`.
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
steps changed of a task with implementation work: 140 in 131 runs; stopped 140, waiting 0, other 0
  first: seed 13, fact 6, version [blk "n4.0" 1 []]: taken: changed the steps of task n4.0 (stopped) with a step_starts row
-/
#guard_msgs in
#eval printLines (search today today step)

/-! ## The decided intake, on the same seeds, and on today's runs -/

/--
info: decided intake: 1000 runs (seeds 1-1000, 10 facts each), 19984 acts; 0 runs remove a task with implementation work; every run replays through runFacts: true; core events that add, drop or reorder a task: 0
no counterexample
steps changed of a task with implementation work: 147 in 136 runs; stopped 147, waiting 0, other 0
  first: seed 13, fact 6, version [blk "a" 1 [], blk "b" 1 ["a"]]: taken: changed the steps of task a (stopped) with a step_starts row, commit h1.0, an open pull request
-/
#guard_msgs in
#eval printLines (search decided decided step)

/--
info: decided intake on the runs of today: 1000 runs (seeds 1-1000, 10 facts each), 19984 acts; 0 runs remove a task with implementation work; every run replays through runFacts: true; core events that add, drop or reorder a task: 0
no counterexample
steps changed of a task with implementation work: 113 in 106 runs; stopped 113, waiting 0, other 0
  first: seed 18, fact 3, version [blk "a" 1 [], blk "b" 1 [], blk "n3.0" 0 []]: taken: changed the steps of task a (stopped) with a step_starts row
-/
#guard_msgs in
#eval printLines (search today decided step)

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

/-- The decided intake keeps every task on the same run: it refuses the version. -/
theorem today_cx_decided : (simulate decided step (initial cxPlan true) cxRun).found = none := by
  decide +kernel

/-! ## A step change of a stopped task with work, which the decided intake takes -/

/-- The same start and stop, then a version that keeps `a` and gives it two steps in place of one. -/
def stepsRun : List (List Choice) := [[], [Choice.stop "a", Choice.version [blk "a" 1 []]]]

/-- The decided intake takes the version: no task is removed; the version changed the steps of `a` while `a` was
stopped with work; and `a` stands at step 1 of its new line, running, its pass raised (`startAtFirstStep`). -/
theorem decided_takes_steps :
    (simulate decided step (initial cxPlan true) stepsRun).found = none ∧
      ((simulate decided step (initial cxPlan true) stepsRun).lineFound.map (·.state)) = some .stopped ∧
      ((simulate decided step (initial cxPlan true) stepsRun).w.s.tasks.map fun t =>
        (t.id, t.line, t.state, t.«at», t.pass)) = [("a", lineOf 1 "a", TaskRunning, 1, 1)] := by
  decide +kernel

/-- info: 'Workflow.PlanIntake.today_refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms today_refutes
/-- info: 'Workflow.PlanIntake.today_cx_task' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms today_cx_task
/-- info: 'Workflow.PlanIntake.today_cx_decided' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms today_cx_decided
/-- info: 'Workflow.PlanIntake.decided_takes_steps' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms decided_takes_steps

end PlanIntake
end Workflow
