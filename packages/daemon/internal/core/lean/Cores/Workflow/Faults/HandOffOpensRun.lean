import Cores.Workflow.StartRunOnce

/-!
# HandOffOpensRun: the core writes the run of the start it owes into `OpenRuns`

`step` is the copy's `step`, but a hand-off (`AwaitAgent`) also writes the run of each start it owes into the state's
open runs itself: the core as a second writer of runs beside the carrier's `startStep`. Option (b) of the promotion's
decision, the core adopting a run its caller opened, writes `OpenRuns` the same way. On the promotion the contract
excludes (`CallerRunFault.withCallerRun`: the caller's run open at task `a`'s implementer place), the run it writes
stands beside the caller's: two open runs of one task, place and role.

- `refutes`: `StepKeepsOpenRunsApart` refuses this step.
- `control`: the copy meets it over every event (`step_keeps_open_runs_apart`); `control_here` reads it on the same
  promotion, where the copy's hand-off leaves the caller's run alone in `OpenRuns`.
-/

namespace Workflow.Faults.HandOffOpensRun

open Workflow Workflow.PromotionStart Workflow.CallerRunFault

/-- The copy's `step`, with a hand-off that writes the run of each start it owes into `OpenRuns`. -/
def step (s : State) (e : Event) : State × List Effect :=
  if e.kind == EventAwaitAgent then
    let out := Workflow.step s e
    ({ out.1 with openRuns := out.1.openRuns ++ owedRuns s out.2 }, out.2)
  else Workflow.step s e

/-- The fault fires: on the promotion with the caller's run open, the planted step leaves two open runs at task `a`'s
implementer place. -/
theorem fires :
    OpenRunsApart withCallerRun ∧ ¬ OpenRunsApart (step withCallerRun handOff).1 ∧
    (step withCallerRun handOff).1.openRuns.length = 2 := by
  decide +kernel

/-- CLOSED: `StepKeepsOpenRunsApart` refuses a hand-off that writes runs. -/
theorem refutes : ¬ StepKeepsOpenRunsApart step := fun h => fires.2.1 (h withCallerRun handOff fires.1)

/-- The control: the copy keeps at most one open run per task, place and role over every event. -/
theorem control : StepKeepsOpenRunsApart Workflow.step := step_keeps_open_runs_apart

/-- The control on the same promotion: the copy's hand-off leaves the caller's run alone in `OpenRuns`. -/
theorem control_here :
    (Workflow.step withCallerRun handOff).1.openRuns = [callerRun] ∧
    OpenRunsApart (Workflow.step withCallerRun handOff).1 := by
  decide +kernel

/-- info: 'Workflow.Faults.HandOffOpensRun.fires' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms fires
/-- info: 'Workflow.Faults.HandOffOpensRun.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes
/-- info: 'Workflow.Faults.HandOffOpensRun.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control
/-- info: 'Workflow.Faults.HandOffOpensRun.control_here' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control_here

end Workflow.Faults.HandOffOpensRun
