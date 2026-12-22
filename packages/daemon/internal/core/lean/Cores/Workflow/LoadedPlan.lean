import Cores.Workflow.Types

/-!
# Two loader contracts on a plan's lines and rows

Each holds of every state the loader gives (`corerun/workflowcore/load.go`): a plan's lines are built by
`plan.RunsAs` and reach the record only past `plan.Refusals`, and each writer of a row's completion keeps its shape
(each definition below cites them). A theorem that needs either takes it as a hypothesis.
Paths are under `packages/daemon/internal/`.
-/

namespace Workflow
namespace Progress

/-- Every `Implementing` step is assigned to the built-in implementer. The loader gives a step its phase from
`plan.RunsAs` (`plan/plan.go`), not its type. A custom implementation step runs as `StepPhase`; its type
is carried separately as `LineStep.implements` (`corerun/workflowcore/line.go`). A line may repeat a
role. Its active place identifies the step and its row, even when another place has the same role. -/
def ImplementerSteps (s : State) : Prop :=
  ∀ t ∈ s.tasks, ∀ step ∈ t.line, step.phase = Implementing → step.role = Implementer

instance (s : State) : Decidable (ImplementerSteps s) := by unfold ImplementerSteps; infer_instance

/-- Every kept row that holds a completion (a Commit or a Record) is completed (Completed above 0). The loader reads
Completed from `completed_at` (`TimeOf`, `corerun/workflowcore/load.go:533, 776-783`), and each writer of the three
columns keeps the shape: the core's row is saved with its Commit, Record and Completed together
(`corerun/workflowcore/save.go:145-146`), which the core's report writes together, its completion the report's time
(`report`); the clear of a handoff empties all three (`phaseHandoff{}.onto`, `workflow/effects_handoffs.go:117-123`, at
`:50` and `:369`); the generation clear empties the Commit and the Record (`record/store_generation.go:400-402`). The
rows written before `completed_at` was hold the zero time, and migration `20261221145941_phase_completed_at_backfill`
gives each a time before the earliest real completion of its own task. `TestEveryLoadedRowWithACompletionIsCompleted`
(`corerun/workflowcore/completions_completed_test.go`) loads the rows a taken completion leaves, with the control of a
row that holds a Commit and no completion. -/
def CompletionsCompleted (s : State) : Prop :=
  ∀ w ∈ s.rows, (w.commit ≠ "" ∨ w.record ≠ "") → w.completed ≠ 0

instance (s : State) : Decidable (CompletionsCompleted s) := by unfold CompletionsCompleted; infer_instance

end Progress
end Workflow
