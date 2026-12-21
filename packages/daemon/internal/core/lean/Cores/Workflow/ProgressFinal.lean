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
(`FactKeepsInv`, `ProgressFact.lean`) where no hold stands and no owe stands beside a run of another place or
generation, at the fact's first state and after each write of the engine (`AtWrites`): the core's events keep both
(`InvAt`), so these are the states a fact can bring them in. The other two branches are `sorry`s, each naming its row,
its after-cutover pull request and the control that reaches it. Each other case a SHARED stall makes false on this
core is a `sorry` in a branch of a case split on exactly that configuration, named by its classification row and its
after-cutover pull request, and each step that reads an engine write no constructor models is a `sorry` named by that
gap (`README.md` lists them), so the three theorems print `sorryAx`. The kept tasks rest on none.

Since S3 on main (INFRA-6532), the open sites of S3's widened pull request event, of the hand-off and of a rerun's
pass are each a `sorry` in a lemma whose hypotheses are exactly that site's configuration (`site_*` below), named by
its ledger row and what discharges it; the statements keep no exclusion hypothesis.
-/

namespace Workflow
namespace Progress

/-! ## The open sites, each a `sorry` on exactly its configuration -/

/-- **Open site A** (`ProgressRoundEvent.SiteA`): a reset's rerun of a task that stands at its merge but is not idle.
Discharged by the mirror of A2's Go (LEGION's yes, relayed: a rerun may run while the task waits at its merge, and the
loader lists its running step). -/
theorem site_A : ProgressRoundEvent.SiteA := by
  intros
  sorry

/-- **Open site C** (`ProgressRoundEvent.SiteC`): the delivered branch of a reset with no new commit, at a task idle at
its merge. Discharged by C1 (`S3OnMain.InvClauses`) and lane B's mirror of S3's Go c4ff4dda. -/
theorem site_C : ProgressRoundEvent.SiteC := by
  intros
  sorry

/-- **Open site E** (`ProgressRoundEvent.SiteE`): a reset's rerun off the merge whose reruns hold the task's own place.
Discharged by `S3OnMain.MirrorReset`'s guard (S3's Go 095e77b9) and `S3OnMain.InvClauses`' `RerunsAtMerge`. -/
theorem site_E : ProgressRoundEvent.SiteE := by
  intros
  sorry

/-- **Open site B, the return** (`ProgressRoundEvent.SiteBReturn`): a request for changes at the merge returns a passed
task. Discharged by lane B's mirror of B2's Go 3b377c07 (item 8: `returnWork` sets a passed task running). -/
theorem site_BReturn : ProgressRoundEvent.SiteBReturn := by
  intros
  sorry

/-- **Open site B, the round** (`ProgressRoundEvent.SiteBSettle`): the round of a passed task off main settles.
Discharged by lane B's mirror of B2's Go 3b377c07 (item 8). -/
theorem site_BSettle : ProgressRoundEvent.SiteBSettle := by
  intros
  sorry

/-- **Open site D** (`ProgressEvents.SiteD`): the refused hand-off of a rerun's owed start at a place its task does not
stand at. Pending LEGION (S3 one decider); its Go test by CoreDeletions-2. -/
theorem site_D : ProgressEvents.SiteD := by
  intros
  sorry

/-- **Open site: a rerun's pass** (`ProgressRoundEvent.PassKeeps`, `ProgressReport.reportKeeps`' `hPass`): the last
rerun's pass where the task's own pull request already merged. Discharged by item 7, the mirror of S3's Go 1d26d7c0. -/
theorem site_Pass : ProgressRoundEvent.PassKeeps := by
  intros
  sorry

/-- Guarantee 1 under the proof's invariant over every fact of #10082's core. -/
theorem fact_keeps_inv_step : FactKeepsInv step :=
  fact_keeps_progress_step_of (ProgressReport.reportKeeps site_Pass) ProgressEvents.eventKeeps_delivered
    (ProgressEventsWhole.eventKeeps_pullRequest site_A site_C site_E site_BReturn site_BSettle site_Pass)
    ProgressEventsWhole.eventKeeps_agentAvailable (ProgressEventsWhole.eventKeeps_awaitAgent site_D)
    ProgressEventsWhole.eventKeeps_settle ProgressSettle.eventKeeps_settleStart ProgressEventsWhole.eventKeeps_workPoint

/-- **Guarantee 1 over every fact of #10082's core.** -/
theorem fact_keeps_progress_step : FactKeepsProgress step := by
  intro reaches s acts tm mid post h hk hF hR
  by_cases hH : AtWrites NoHolds s acts mid post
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
  · -- SHARED stall: p-core-holds (the workflow core keeps no obsolete hold, guarantee 5; obsolete holds removed after
    -- the cutover): a hold at the fact's first state or after a write. After-cutover PR: p-core-holds. Reached by:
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
