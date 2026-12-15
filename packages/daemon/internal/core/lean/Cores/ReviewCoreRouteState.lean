import Cores.Daemon.WorkflowRun

/-! Independent review at 4426a10b6bae. The route below computes the unchanged table and
all unchanged effects, but discards every workflow-state write. No code under review changes. -/
namespace ReviewCoreRouteState
open Daemon Core

def forgetIssues (l : Limits) (s : WorkflowState) (e : WorkflowEvent) :
    WorkflowState × List WorkflowEffect :=
  let out := stepWorkflow l s e
  ({ out.1 with issues := s.issues }, out.2)

theorem created : WorkflowCreated forgetIssues := by
  simpa only [WorkflowCreated, forgetIssues] using workflow_obligation_created

theorem kept : WorkflowKept forgetIssues := by
  simpa only [WorkflowKept, forgetIssues] using workflow_obligation_kept

theorem owner : WorkflowOwnerTold forgetIssues := by
  simpa only [WorkflowOwnerTold, forgetIssues] using workflow_owner_told_at_check

theorem controller : WorkflowControllerTold forgetIssues := by
  simpa only [WorkflowControllerTold, forgetIssues] using workflow_controller_told

theorem outage : WorkflowOutageHolds forgetIssues := by
  simpa only [WorkflowOutageHolds, forgetIssues] using workflow_outage_item_holds

theorem noNotice : WorkflowNoNotice forgetIssues := by
  simpa only [WorkflowNoNotice, forgetIssues] using workflow_opens_no_notice

theorem forwards : WorkflowForwards forgetIssues := by
  simpa only [WorkflowForwards, forgetIssues] using workflow_forwards

-- The production route accepts the report and moves its task; the planted route does neither
-- state write, while emitting exactly the same effects and leaving exactly the same table.
theorem control :
    (stepWorkflow defaultLimits WorkflowWitness.opening WorkflowWitness.passed).1.issues ≠
      WorkflowWitness.opening.issues ∧
    (forgetIssues defaultLimits WorkflowWitness.opening WorkflowWitness.passed).1.issues =
      WorkflowWitness.opening.issues ∧
    (forgetIssues defaultLimits WorkflowWitness.opening WorkflowWitness.passed).2 =
      (stepWorkflow defaultLimits WorkflowWitness.opening WorkflowWitness.passed).2 ∧
    (forgetIssues defaultLimits WorkflowWitness.opening WorkflowWitness.passed).1.table =
      (stepWorkflow defaultLimits WorkflowWitness.opening WorkflowWitness.passed).1.table := by
  decide +kernel

#print axioms created
#print axioms kept
#print axioms owner
#print axioms controller
#print axioms outage
#print axioms noNotice
#print axioms forwards
#print axioms control
end ReviewCoreRouteState
