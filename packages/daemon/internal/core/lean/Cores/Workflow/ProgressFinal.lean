import Cores.Workflow.ProgressFact
import Cores.Workflow.ProgressReport
import Cores.Workflow.ProgressEventsWhole

/-!
# The progress guarantee for the copy's `step`

INFRA-6532, LEGION 2026-12-17 22:45Z (shape A), M8 23:07Z; the unstarted task's cases and the close's acts, Main
2026-12-18. Every fact of an issue whose acts and close meet the contract (`FactActs`), from a state that keeps the
invariant (`Inv`) and the evidence's invariants (`Kept`), keeps the invariant; and where the fact's result holds none
of the configurations `Excluded` names (each a state today's copy leaves with no next move, built as a counterexample
and named a #10082 defect) and each notice it owes reaches its recipient, every open task of an issue that wants agents
has a next move (M1-M9). The same holds at every state of a run of facts.
-/

namespace Workflow
namespace Progress

/-- **Progress over every fact of the copy**, the close's exclusions carried. -/
theorem fact_keeps_progress_step : FactKeepsProgressExcluded step :=
  fact_keeps_progress_step_of ProgressReport.reportKeeps ProgressEvents.eventKeeps_delivered
    ProgressEventsWhole.eventKeeps_pullRequest ProgressEventsWhole.eventKeeps_agentAvailable
    ProgressEventsWhole.eventKeeps_awaitAgent ProgressEventsWhole.eventKeeps_settle
    ProgressSettle.eventKeeps_settleStart ProgressEventsWhole.eventKeeps_workPoint

/-- **Progress over every run of the copy**, the close's exclusions carried. -/
theorem run_keeps_progress_step : RunKeepsProgressExcluded step :=
  run_keeps_progress_excluded_of factKeepsKept_step fact_keeps_progress_step

end Progress
end Workflow

/-- info: 'Workflow.Progress.fact_keeps_progress_step' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.Progress.fact_keeps_progress_step
/-- info: 'Workflow.Progress.run_keeps_progress_step' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.Progress.run_keeps_progress_step
