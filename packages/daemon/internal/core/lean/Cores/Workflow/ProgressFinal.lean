import Cores.Workflow.ProgressFact
import Cores.Workflow.ProgressReport
import Cores.Workflow.ProgressEventsWhole

/-!
# Guarantee 1 and 8a for #10082's `step`

INFRA-6532; LEGION 2026-12-17 22:45Z (shape A), M8 23:07Z; the unstarted task's cases and the close's acts, Main
2026-12-18; the owner's form, 2026-12-18 23:17Z. Every fact of an issue whose acts and close meet the contract
(`FactActs`), from a state that keeps the invariant (`Inv`) and the evidence's invariants (`Kept`), keeps both, and,
where each notice it owes reaches its recipient, leaves a next move for every open task of an issue that wants agents
(M1-M9). The same holds at every state of a run of facts (`fact_keeps_progress_step`, `run_keeps_progress_step`).
With the kept tasks (`DoneKept.step_keeps_tasks`, `DoneKept.run_keeps_tasks`) this is 8a whole
(`plan_carried_out_step`).

The statements have no exclusion hypothesis. Each case a SHARED stall makes false on this core is a `sorry` in a branch
of a case split on exactly that configuration, named by its classification row and its after-cutover pull request, and
each step that reads an engine write no constructor models is a `sorry` named by that gap (`README.md` lists them), so
the three theorems print `sorryAx`. The kept tasks rest on none.
-/

namespace Workflow
namespace Progress

/-- **Guarantee 1 over every fact of #10082's core.** -/
theorem fact_keeps_progress_step : FactKeepsProgress step :=
  fact_keeps_progress_step_of ProgressReport.reportKeeps ProgressEvents.eventKeeps_delivered
    ProgressEventsWhole.eventKeeps_pullRequest ProgressEventsWhole.eventKeeps_agentAvailable
    ProgressEventsWhole.eventKeeps_awaitAgent ProgressEventsWhole.eventKeeps_settle
    ProgressSettle.eventKeeps_settleStart ProgressEventsWhole.eventKeeps_workPoint

/-- **Guarantee 1 over every run of #10082's core.** -/
theorem run_keeps_progress_step : RunKeepsProgress step :=
  run_keeps_progress_of fact_keeps_progress_step

/-- **8a whole for #10082's core**: every task of an accepted plan stays, and every open task keeps a next move. -/
theorem plan_carried_out_step : PlanCarriedOut step :=
  DoneKept.plan_carried_out_of ⟨fact_keeps_progress_step, run_keeps_progress_step⟩

end Progress
end Workflow

/-- info: 'Workflow.Progress.fact_keeps_progress_step' depends on axioms: [propext, sorryAx, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.Progress.fact_keeps_progress_step
/-- info: 'Workflow.Progress.run_keeps_progress_step' depends on axioms: [propext, sorryAx, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.Progress.run_keeps_progress_step
/-- info: 'Workflow.Progress.plan_carried_out_step' depends on axioms: [propext, sorryAx, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.Progress.plan_carried_out_step
/-- info: 'Workflow.DoneKept.step_keeps_tasks' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.DoneKept.step_keeps_tasks
/-- info: 'Workflow.DoneKept.run_keeps_tasks' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.DoneKept.run_keeps_tasks
