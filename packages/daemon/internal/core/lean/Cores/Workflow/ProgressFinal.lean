import Cores.Workflow.ProgressFact
import Cores.Workflow.ProgressReport
import Cores.Workflow.ProgressEventsWhole

/-!
# Guarantee 1 and 8a for #10082's `step`

INFRA-6532; LEGION 2026-12-17 22:45Z (shape A), M8 23:07Z; the unstarted task's cases and the close's acts, Main
2026-12-18; the owner's form, 2026-12-18 23:17Z. Every fact of an issue whose acts and close meet the contract
(`FactActsL`), from a state that meets the loader's contract (`InvL`) and the evidence's invariants (`Kept`), keeps
both, and, where each notice it owes reaches its recipient, leaves a next move for every open task of an issue that
wants agents (M1-M9). The same holds at every state of a run of facts (`fact_keeps_progress_step`,
`run_keeps_progress_step`). With the kept tasks (`DoneKept.step_keeps_tasks`, `DoneKept.run_keeps_tasks`) this is 8a
whole (`plan_carried_out_step`).

The statements have no exclusion hypothesis. `fact_keeps_progress_step` reads the proof's invariant
(`FactKeepsInv`, `ProgressFact.lean`) where no stop the controller cannot move stands and no owe stands beside a run
of another place or generation, at the fact's first state and after each write of the engine (`AtWrites`): the core's
events keep both (`InvAt`), so these are the states a fact can bring them in. A task held for a lost role or model,
or for a cause the record does not establish, is no such state: its next move is the controller's notice (M7,
`NoticeOwed.stopped`), which the invariant and the close carry. The other two branches are `sorry`s, each naming its
row,
its after-cutover pull request and the control that reaches it. Each other case a SHARED stall makes false on this
core is a `sorry` in a branch of a case split on exactly that configuration, named by its classification row and its
after-cutover pull request, and each step that reads an engine write no constructor models is a `sorry` named by that
gap (`README.md` lists them), so the three theorems print `sorryAx`. The kept tasks rest on none.
-/

namespace Workflow
namespace Progress

/-- Guarantee 1 under the proof's invariant over every fact of #10082's core. -/
theorem fact_keeps_inv_step : FactKeepsInv step :=
  fact_keeps_progress_step_of ProgressReport.reportKeeps ProgressEvents.eventKeeps_delivered
    ProgressEventsWhole.eventKeeps_pullRequest ProgressEventsWhole.eventKeeps_agentAvailable
    ProgressEventsWhole.eventKeeps_awaitAgent ProgressEventsWhole.eventKeeps_settle ProgressSettle.eventKeeps_settleStart
    ProgressEventsWhole.eventKeeps_workPoint ProgressEventsWhole.eventKeeps_convertLegacyMerge

/-- **Guarantee 1 over every fact of #10082's core.** -/
theorem fact_keeps_progress_step : FactKeepsProgress step := by
  intro reaches s acts tm mid post h hk hF hR
  by_cases hH : AtWrites NoOwnerStop s acts mid post
  · by_cases hA : AtWrites OwesApart s acts mid post
    · by_cases hS : Writes.ReadmitStalls s
      · -- SHARED stall: p-guarantee-reach PR-9 (re-admission as a workflow-core event): a carried running task at a
        -- step that carries nothing in the new generation, at the fact's first state (`record/plan.go`'s `CarryPlan`
        -- loads it; after a write, `writeKeeps`' readmit split covers it). After-cutover PR: PR-9. Reached by:
        -- `Workflow.Progress.Stalls.readmit_start_stalls` (ProgressStalls.lean)
        sorry
      · obtain ⟨hI, hK, hP⟩ := fact_keeps_inv_step reaches s acts tm mid post (inv_of_L h hH.1 hS hA.1) hk
          (factActs_of_L hF fun s' hs => ⟨hH.2 s' hs, hA.2 s' hs⟩) hR
        exact ⟨invL_of hI, hK, hP⟩
    · -- SHARED stall: Re-admission carrying open runs (OwesApart): an owe beside an open run of its task, role and
      -- entry at another place or generation, at the fact's first state or after a write. After-cutover PR:
      -- p-after-cutover's "OwesApart's owed half" with PR-9 (the re-admission as a workflow-core event). Reached by:
      -- `Workflow.ProgressEventsFindings.apart_stalls` (ProgressEventsFindings.lean)
      sorry
  · -- SHARED stall: the owner's stop (`StopOwner`, `workflow/plan_stop.go` `taskStopped`), at the fact's first state
    -- or after a write: the task stays held until INFRA-3570 p-agents (B) turns a stopped issue into backlog, so it
    -- has no next move. Plan task t-g1-stop. After-cutover PR: p-agents (B). The lost role's stop and the stop of
    -- unknown cause are not here: `NoOwnerStop` admits them and the branch above proves them. Reached by:
    -- `Workflow.Progress.Holds.holds_stalls` (ProgressHolds.lean)
    sorry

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
/-- info: 'Workflow.Progress.fact_keeps_inv_step' depends on axioms: [propext, sorryAx, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.Progress.fact_keeps_inv_step
/-- info: 'Workflow.DoneKept.step_keeps_tasks' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.DoneKept.step_keeps_tasks
/-- info: 'Workflow.DoneKept.run_keeps_tasks' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.DoneKept.run_keeps_tasks
