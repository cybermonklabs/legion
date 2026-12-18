import Cores.Daemon.WorkflowProofs

/-!
Planted fault: the route keeps the Highest and the effects of a step of issue DROP on an empty table
and drops the entries it makes, so the planner's pass of DROP opens an obligation the table never
holds, while every other issue's obligations are made. It is the acceptance's `selectiveDrop`
(`Cores/Acceptance/RouteDropsOpen.lean` on `infra-6532/accept-workflow`), the obligation rule's fault
"an event that creates no obligation for one task while another task of the same kind still reaches
its witness". `workflow_obligation_created` refutes it: the core's Open, above the empty table's
Highest and the only Open of its kind and subject, makes no entry and no Close or Moot ends it.
-/

namespace Daemon.Faults

open Daemon.WorkflowWitness

def stepDropsOpen (l : Limits) (s : WorkflowState) (e : WorkflowEvent) : WorkflowState × List WorkflowEffect :=
  if e.issue = "DROP" ∧ s.table.entries = [] then
    let r := stepWorkflow l s e
    ({ r.1 with table := { r.1.table with entries := [] } }, r.2)
  else stepWorkflow l s e

/-- Issue DROP at planning, on an empty table. -/
def dropOpening : WorkflowState := ⟨Table.empty, [{ issueAt 1 with issue := "DROP" }]⟩

/-- The planner's pass of DROP. -/
def dropPassed : WorkflowEvent := workflowCoreEvent "DROP" passed.workflow

/-- The core's Open in its answer to DROP's planner pass, after its owe. -/
def dropOpen : Workflow.Effect := (coreAnswer dropOpening dropPassed).getD 1 default

theorem drops_open_breaks_workflow_obligation_created : ¬ WorkflowCreated stepDropsOpen := by
  intro h
  have hf : dropOpen ∈ answer dropOpening dropPassed := by decide
  have hk : dropOpen.kind = Workflow.EffectOpen := by decide
  have hro : routedOpen (answeredIssue dropPassed) (answerOwner dropOpening dropPassed) dropOpen =
      some dropOpen.open := by simp [routedOpen, hk]
  have habove : above dropOpening.table.highest (openID dropOpen.open) = true := by decide
  have hone : (answer dropOpening dropPassed).countP
      (opensOf (answeredIssue dropPassed) dropOpen.open.kind dropOpen.open.subject) = 1 := by
    decide
  rcases (h defaultLimits dropOpening dropPassed).2.2.2.1 inv_empty _ hf _ hro habove (Or.inl hk) hone with
    ⟨x, hx, -⟩ | hend
  · have hnone : (stepDropsOpen defaultLimits dropOpening dropPassed).1.table.entries = [] := by decide
    rw [hnone] at hx
    simp [find?] at hx
  · revert hend
    unfold EndedByCore
    decide

/--
info: 'Daemon.Faults.drops_open_breaks_workflow_obligation_created' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms drops_open_breaks_workflow_obligation_created

end Daemon.Faults
