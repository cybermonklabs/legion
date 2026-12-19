import Cores.Daemon.WorkflowProofs

/-!
Planted fault: a routed step that writes the project's outage row where `workflowNeedsOutage` does
not hold. Before the split per issue, the table ended the open outage item once no entry was left
in it. `endsOtherItem` keeps that rule over one issue's table: after each step, where the issue holds
no entry in an item and an item is open, it ends that item with an `outage_end`. The open item can be
another issue's, which still has members in it. The step reads and writes the outage row on a step
that needs none, so Go, which locks the row only where `NeedsOutage` holds, would write it without
the lock. `workflow_outage_frame` refutes it: on the planner's pass of L-7, beside an item that L-9's
implementer holds open, the copy leaves the row as it was, and `endsOtherItem` ends the item.
-/

namespace Daemon.Faults.RouteEndsOtherItem

open Daemon Core Daemon.WorkflowWitness

/-- `stepWorkflow`, except that where the issue's table after the step holds no entry in an item
and an item is open, the step ends that item with an `outage_end` from the outage row's counter. -/
def endsOtherItem (l : Limits) (s : WorkflowState) (e : WorkflowEvent) :
    WorkflowState × List WorkflowEffect :=
  let r := stepWorkflow l s e
  if r.1.table.outage.item != 0 && r.1.table.entries.all (·.outage == 0) then
    let o : OutageRow :=
      { r.1.table.outage with item := 0, members := [], lastEffect := r.1.table.outage.lastEffect + 1 }
    let a : TableEffect :=
      { id := r.1.table.outage.lastEffect + 1, kind := "outage_end", item := r.1.table.outage.item }
    ({ r.1 with table := { r.1.table with outage := o } }, r.2 ++ [ofTable a])
  else r

/-- L-9's implementer's obligation, a member of the open item 1 of the project. -/
def otherMember : ID := ⟨Workflow.ObligationStep, "L-9/implementer", 1⟩

/-- The project's outage row while L-9's implementer holds item 1 open. -/
def otherItem : OutageRow := { item := 1, lastItem := 1, members := [otherMember], lastEffect := 1 }

/-- Control: the planner's pass of L-7 needs no outage row; beside the row of L-9's item the copy
leaves the row as it was, and `endsOtherItem` ends item 1. -/
theorem ends_other_item_control :
    workflowNeedsOutage opening passed = false ∧
    (stepWorkflow defaultLimits { opening with table := { opening.table with outage := otherItem } }
      passed).1.table.outage = otherItem ∧
    (endsOtherItem defaultLimits { opening with table := { opening.table with outage := otherItem } }
      passed).1.table.outage.item = 0 := by
  decide

theorem ends_other_item_breaks_workflow_outage_frame : ¬ WorkflowOutageFrame endsOtherItem := by
  intro h
  have h1 := congrArg (fun s => s.table.outage.item)
    (h defaultLimits opening otherItem passed ends_other_item_control.1).1
  revert h1
  decide

/--
info: 'Daemon.Faults.RouteEndsOtherItem.ends_other_item_control' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms ends_other_item_control
/--
info: 'Daemon.Faults.RouteEndsOtherItem.ends_other_item_breaks_workflow_outage_frame' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms ends_other_item_breaks_workflow_outage_frame

end Daemon.Faults.RouteEndsOtherItem
