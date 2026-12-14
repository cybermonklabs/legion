import Cores.Daemon.WorkflowProofs
import Cores.Daemon.TableWitnesses

/-!
# Acceptance defect: the routed step may drop one issue's new obligation

`WorkflowCreated` asks, of each `open` the workflow core answers, only that the table's Highest of
its kind and subject reaches its episode; it constrains the entries a step makes, but never asks
that one is made. `selectiveDrop` is `stepWorkflow` except that, for issue `DROP` on an empty
table, it keeps the Highest and the effects and discards the new entries. It satisfies all three
routed statements, keeps `Inv`, and answers every shipped coverage case as `stepWorkflow` does,
while the planner's pass of `DROP` makes no obligation.

That is the planted fault the obligation rule's check names ("an event that creates no obligation
for one task while another task of the same kind still reaches its witness refutes
obligation_created"), and no registered theorem of the entry `step-daemon` rejects it. Once
`WorkflowCreated` states that each `open` makes its entry, `selectiveDrop_satisfies_created` stops
building and `selectiveDrop` belongs in `Faults/`.
-/

namespace Acceptance.RouteDropsOpen

open Daemon Core

def dropEntries (l : Limits) (s : WorkflowState) (e : WorkflowEvent) : WorkflowState × List WorkflowEffect :=
  let r := stepWorkflow l s e
  ({ r.1 with table := { r.1.table with entries := [] } }, r.2)

theorem dropEntries_satisfies_created : WorkflowCreated dropEntries := by
  intro l s e
  refine ⟨(workflow_obligation_created l s e).1, ?_, ?_⟩
  · exact (workflow_obligation_created l s e).2.1
  · intro _ id x hx _
    simp [dropEntries, find?] at hx

def selectiveDrop (l : Limits) (s : WorkflowState) (e : WorkflowEvent) : WorkflowState × List WorkflowEffect :=
  if e.issue = "DROP" ∧ s.table.entries = [] then dropEntries l s e else stepWorkflow l s e

theorem selectiveDrop_satisfies_created : WorkflowCreated selectiveDrop := by
  intro l s e
  unfold selectiveDrop
  split
  · exact dropEntries_satisfies_created l s e
  · exact workflow_obligation_created l s e

theorem selectiveDrop_satisfies_kept : WorkflowKept selectiveDrop := by
  intro l s e hinv id x hx
  unfold selectiveDrop
  split
  · rename_i h
    rw [h.2] at hx
    simp [find?] at hx
  · exact workflow_obligation_kept l s e hinv id x hx

theorem selectiveDrop_satisfies_owner_told : WorkflowOwnerTold selectiveDrop := by
  intro l s e
  unfold selectiveDrop
  split
  · rename_i h
    refine ⟨?_, ?_⟩
    · intro x _ _ _ hx
      rw [h.2] at hx
      simp [find?] at hx
    · exact (workflow_owner_told_at_check l s e).2
  · exact workflow_owner_told_at_check l s e

theorem selectiveDrop_keeps_inv (l : Limits) (s : WorkflowState) (e : WorkflowEvent)
    (h : Inv s.table) : Inv (selectiveDrop l s e).1.table := by
  unfold selectiveDrop
  split
  · simp [dropEntries, Daemon.Inv, EpisodesBelow]
  · exact workflow_keeps_inv l s e h

open Daemon.WorkflowWitness in
/-- Every shipped coverage case of the three routed statements is answered unchanged. -/
theorem selectiveDrop_keeps_coverage :
    selectiveDrop defaultLimits opening passed = stepWorkflow defaultLimits opening passed ∧
    selectiveDrop defaultLimits stopping stopped = stepWorkflow defaultLimits stopping stopped ∧
    selectiveDrop defaultLimits superseding failed = stepWorkflow defaultLimits superseding failed ∧
    selectiveDrop defaultLimits delivering delivered = stepWorkflow defaultLimits delivering delivered ∧
    selectiveDrop defaultLimits delivering workDue = stepWorkflow defaultLimits delivering workDue := by
  decide

open Daemon.WorkflowWitness in
def dropOpening : WorkflowState := ⟨Table.empty, [{ issueAt 1 with issue := "DROP" }]⟩

open Daemon.WorkflowWitness in
def dropPassed : WorkflowEvent := workflowCoreEvent "DROP" passed.workflow

/-- The core opens an obligation for `DROP`'s planner pass; the routed step makes its entry, and
`selectiveDrop` makes none. -/
theorem selectiveDrop_loses_an_obligation :
    (coreAnswer dropOpening dropPassed).any (fun f => f.kind == Workflow.EffectOpen) = true ∧
    (stepWorkflow defaultLimits dropOpening dropPassed).1.table.entries ≠ [] ∧
    (selectiveDrop defaultLimits dropOpening dropPassed).1.table.entries = [] := by
  decide

#print axioms selectiveDrop_satisfies_created
#print axioms selectiveDrop_satisfies_kept
#print axioms selectiveDrop_satisfies_owner_told
#print axioms selectiveDrop_keeps_inv
#print axioms selectiveDrop_keeps_coverage
#print axioms selectiveDrop_loses_an_obligation

end Acceptance.RouteDropsOpen
