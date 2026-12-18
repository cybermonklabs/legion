import Cores.Workflow.Step

/-!
# The table of the step's own worker (LEGION, 2026-12-18 18:52Z)

A step passes only by its own worker's report (`StepOwnWorker.lean`). The fixture is the shape ProgressProof's route
`cx_foreignRoleReport` found: a plan that attests; task `t` stands at its step 1 of role `x`, and task `u` runs its
step 1 of role `y`, both of phase `step`, each with its worker's open run (claims `LEG-1/x` and `LEG-1/y`), no row.

- `foreign_role_refused`: `u`'s `y` worker completes naming `t`, with a pass. Its run's phase is `t`'s, and `y` runs a
  step, so the completion is current: it would move `t`. `y` works no step `t` stands at, so it is refused 409
  `HANDOFF_NOT_THE_STEPS_WORKER`, unspent, and nothing else changes. The copy before passed `t` on it, with `t`'s
  `passedHead` "" (`Faults/ForeignRolePasses.lean`).
- `own_worker_passes`, the control: `t`'s own `x` worker completes with a pass at `hx`: `t` passes with `passedHead`
  `hx`, the key spent, and the read of `hx` asked.
- `no_step_refused`: `t` runs at place 0, where its line has no step, and `y`'s worker, with no run, completes naming
  `t`: the completion is current (no run says another phase), and a role with no step there is refused, its words
  saying `t` stands at no step of its line.
- `no_plan_issue_refused`: an issue with no plan rows, its one task "" at its implementing place 2; a tester's
  completion with no run is current there, and the tester works no step the issue stands at: refused, its words naming
  the issue.
-/

namespace Workflow.Witnesses.StepOwnWorker

open Workflow

def xStep : LineStep := { (default : LineStep) with phase := StepPhase, role := "x", claim := "LEG-1/x" }
def yStep : LineStep := { (default : LineStep) with phase := StepPhase, role := "y", claim := "LEG-1/y" }

/-- `t`: stands at its step 1, of role `x`. -/
def tTask : Task := { (default : Task) with id := "t", line := [xStep], «at» := 1, state := TaskRunning }
/-- `u`: runs its step 1, of role `y`. -/
def uTask : Task := { (default : Task) with id := "u", line := [yStep], «at» := 1, state := TaskRunning }

def tRun : Run :=
  { (default : Run) with task := "t", place := 1, role := "x", claim := "LEG-1/x", entry := 1, given := true }
def uRun : Run :=
  { (default : Run) with task := "u", place := 1, role := "y", claim := "LEG-1/y", entry := 1, given := true }

/-- The fixture: a plan that attests, generation 1, `t` and `u` with their workers' open runs. -/
def twoSteps : State :=
  { (default : State) with
    issue := "LEG-1", attests := true, generation := 1, tasks := [tTask, uTask], runs := [tRun, uRun] }

/-- `u`'s `y` worker's pass, naming `t`. -/
def yPass : Report :=
  { (default : Report) with
    key := "y-pass", claim := "LEG-1/y", role := "y", task := "t", generation := 1, serving := 1, entry := 1,
    commit := "hy", verdict := VerdictPass }

/-- `t`'s own `x` worker's pass. -/
def xPass : Report :=
  { (default : Report) with
    key := "x-pass", claim := "LEG-1/x", role := "x", task := "t", generation := 1, serving := 1, entry := 1,
    commit := "hx", verdict := VerdictPass }

def foreignOut : State × List Effect := step twoSteps (NewReport 100 yPass)

theorem foreign_role_refused :
    foreignOut.1 = { twoSteps with lastEffect := 1 } ∧ foreignOut.2.map (·.kind) = [EffectRefuse] ∧
    (foreignOut.2.getD 0 default).refuse =
      { status := 409, code := "HANDOFF_NOT_THE_STEPS_WORKER",
        words := "LEG-1/y is a claim of the y of LEG-1, and task t stands at its step 1, the x's: only that step's " ++
          "worker's completion passes it; this completion changed nothing" } := by
  decide +kernel

def ownOut : State × List Effect := step twoSteps (NewReport 100 xPass)

theorem own_worker_passes :
    (ownOut.1.tasks.getD 0 default).state = TaskPassed ∧ (ownOut.1.tasks.getD 0 default).passedHead = "hx" ∧
    ownOut.1.tasks.getD 1 default = uTask ∧ ownOut.1.applied.map (·.key) = ["x-pass"] ∧
    ownOut.2.map (·.kind) = [EffectNotice, EffectEndStep, EffectReadInputs] := by
  decide +kernel

/-- `t` runs at place 0, where its line has no step, and no run is of `y`'s worker. -/
def noStep : State :=
  { (default : State) with
    issue := "LEG-1", generation := 1, tasks := [{ tTask with «at» := 0 }] }

def noStepOut : State × List Effect := step noStep (NewReport 100 yPass)

theorem no_step_refused :
    noStepOut.1 = { noStep with lastEffect := 1 } ∧ noStepOut.2.map (·.kind) = [EffectRefuse] ∧
    (noStepOut.2.getD 0 default).refuse =
      { status := 409, code := "HANDOFF_NOT_THE_STEPS_WORKER",
        words := "LEG-1/y is a claim of the y of LEG-1, and task t stands at no step of its line: no completion " ++
          "passes a step there; this completion changed nothing" } := by
  decide +kernel

def plannerStep : LineStep := { (default : LineStep) with phase := Planning, role := Planner, claim := "LEG-1/planner" }
def implementerStep : LineStep :=
  { (default : LineStep) with phase := Implementing, role := Implementer, claim := "LEG-1/implementer", implements := true }
def testerStep : LineStep := { (default : LineStep) with phase := Testing, role := Tester, claim := "LEG-1/tester" }

/-- An issue with no plan rows: its one task "" at its implementing place 2, no run. -/
def noPlan : State :=
  { (default : State) with
    issue := "LEG-1", generation := 1,
    tasks := [{ (default : Task) with
      id := "", line := [plannerStep, implementerStep, testerStep], «at» := 2, state := TaskRunning }] }

/-- The tester's pass, of no run. -/
def testerPass : Report :=
  { (default : Report) with
    key := "tester-pass", claim := "LEG-1/tester", role := Tester, generation := 1, serving := 1, entry := 1,
    commit := "h1", verdict := VerdictPass }

def noPlanOut : State × List Effect := step noPlan (NewReport 100 testerPass)

theorem no_plan_issue_refused :
    noPlanOut.1 = { noPlan with lastEffect := 1 } ∧ noPlanOut.2.map (·.kind) = [EffectRefuse] ∧
    (noPlanOut.2.getD 0 default).refuse =
      { status := 409, code := "HANDOFF_NOT_THE_STEPS_WORKER",
        words := "LEG-1/tester is a claim of the tester of LEG-1, and the issue stands at its step 2, the " ++
          "implementer's: only that step's worker's completion passes it; this completion changed nothing" } := by
  decide +kernel

/-- info: 'Workflow.Witnesses.StepOwnWorker.foreign_role_refused' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms foreign_role_refused
/-- info: 'Workflow.Witnesses.StepOwnWorker.own_worker_passes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms own_worker_passes
/-- info: 'Workflow.Witnesses.StepOwnWorker.no_step_refused' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms no_step_refused
/--
info: 'Workflow.Witnesses.StepOwnWorker.no_plan_issue_refused' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms no_plan_issue_refused

end Workflow.Witnesses.StepOwnWorker
