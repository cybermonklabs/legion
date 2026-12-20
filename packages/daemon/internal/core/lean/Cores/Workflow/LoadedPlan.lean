import Cores.Workflow.Types

/-!
# Two loader contracts on a plan's lines and rows (INFRA-6532)

Each holds of every state the loader gives (`corerun/workflowcore/load.go`), and of every plan a write loads
(`Fact.lean`'s `FirstPlan` and `ReadmittedFresh`); every other write and every core event keeps it
(`UnstoodInv.lean`). Citations are at origin/main 3d2dda5d (`packages/daemon/internal/`).
-/

namespace Workflow
namespace Progress

/-- Every implementing step of a task's line is the Implementer's. A step's phase is read from its role's name alone:
`plan.RunsAs` (`plan/plan.go:561-568`) gives each of Legion's five roles its phase from `builtinRoles`
(`plan/plan.go:513-519`), where `implementer` alone runs as implementing, and every other role, of the deployment or of
the plan, runs as step whatever its type (`TestHowAStepRunsIsItsRolesAndNeverItsType`, `plan/plan_test.go:167`); the
line the core loads is built from it (`record.Line`, `plan.Line`, `plan/plan.go:664-673`, read at
`corerun/workflowcore/line.go:39`). A plan reaches the record only past `plan.Refusals` (`plan/validate.go:28-30`), at
`register_plan` (`api/plan.go:212-215`) and at a project's `default_steps` (`config/roles.go:324-345`), whose
`stepReasons` refuses a role named at two steps (roleTwice, `plan/validate_steps.go:92-98`;
`TestSupportedRefusesWhatThisReleaseDoesNotCarryOut`, `plan/validate_test.go:274`;
`TestAHooksRolesAndDefaultStepsTakeARoleOfTheDeployment`, `config/deployment_role_keys_test.go:218`), a task with a step
of the type implementation and no implementer (noImplementer, `plan/validate_steps.go:99-114`;
`TestATaskThatNeedsAnotherTaskMayHaveNoImplementer`, `plan/validate_test.go:795`), and such a step after the
implementer (implementationAfter, `plan/validate_steps.go:131-135`; `TestARetroOfAnotherRoleIsNotCarriedOutYet`,
`plan/validate_test.go:821`; `TestRegisterPlanTakesARoleTheDeploymentDefines`, `api/plan_test.go:239`). So the row an
implementing step's task is judged by, the Implementer's at `rolePlace t Implementer`, is the row of the step it stands
at. -/
def ImplementerSteps (s : State) : Prop :=
  ∀ t ∈ s.tasks, ∀ step ∈ t.line, step.phase = Implementing → step.role = Implementer

instance (s : State) : Decidable (ImplementerSteps s) := by unfold ImplementerSteps; infer_instance

/-- Every kept row that holds a completion (a Commit or a Record) is completed (Completed above 0): LEGION's decision (D)
of 2026-12-18 03:02Z (#10082), with a count before deploy of the rows that held a completion before `completed_at`
was written: `0026_phase_completed_at.up.sql:11` gives that column the zero time, which the loader reads as 0 (`select
count(*) from phases where (handoff_commit <> '' or handoff_record <> '') and completed_at = '0001-01-01 00:00:00+00'`).
The loader reads Completed from `completed_at` (`TimeOf`, `corerun/workflowcore/load.go:533, 776-783`), and each writer
of the three columns keeps the shape: the core's row is saved with its Commit, Record and Completed together
(`corerun/workflowcore/save.go:145-146`), which the core's report writes together at the runner's time
(`core/workflow/step.go:183-185`; the copy's at least 1, `report`); the clear of a handoff empties all three
(`phaseHandoff{}.onto`, `workflow/effects_handoffs.go:117-123`, at `:50` and `:369`); the generation clear empties the
Commit and the Record (`record/store_generation.go:400-402`); every other `PutPhase` caller writes back a row it read.
`TestEveryLoadedRowWithACompletionIsCompleted` (`corerun/workflowcore/completions_completed_test.go:43`) loads the rows a
completion taken through the daemon's route leaves, with the control of a row holding a Commit and one holding a
Record, neither completed, which the same check reports; `TestAClearedHandoffHoldsNoCompletion`
(`workflow/handoff_clear_test.go:31`) clears all three (infra-6532/plan-role-contract-test 14ae0d16). -/
def CompletionsCompleted (s : State) : Prop :=
  ∀ w ∈ s.rows, (w.commit ≠ "" ∨ w.record ≠ "") → w.completed ≠ 0

instance (s : State) : Decidable (CompletionsCompleted s) := by unfold CompletionsCompleted; infer_instance

end Progress
end Workflow
