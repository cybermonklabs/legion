import Cores.Daemon.WorkflowProofs

/-!
Planted fault (acceptance D6, `Cores/Acceptance/Daemon/RouteStateFaults.lean`): a table event of a
carried notice's word, which the runner does not send and the route does not give the table, removes
the entry it names. `workflow_obligation_kept` refutes it: R7 permits no end there ("No other event
removes an obligation"), and the implementer's obligation leaves the table at it.
-/

namespace Daemon.Faults.RouteCarryAny

open Daemon Daemon.WorkflowWitness

def isCarry (e : WorkflowEvent) : Prop := e.part = partTable ∧ e.table.kind = "notice_carried"

instance (e : WorkflowEvent) : Decidable (isCarry e) := by unfold isCarry; infer_instance

/-- The table's prune of the entry the event names, where it holds one. -/
def carryPrune (t : Table) (id : ID) : Table × List TableEffect :=
  match find? id t.entries with
  | some x => prune t id x
  | none => (t, [])

def carryAny (l : Limits) (s : WorkflowState) (e : WorkflowEvent) :
    WorkflowState × List WorkflowEffect :=
  if isCarry e then
    ({ s with table := (carryPrune s.table e.table.ref).1 },
      (carryPrune s.table e.table.ref).2.map ofTable)
  else stepWorkflow l s e

theorem carry_any_breaks_workflow_obligation_kept : ¬ WorkflowKept carryAny := by
  intro h
  have hx : find? owedID delivering.table.entries ≠ none := by decide
  obtain ⟨x, hx⟩ := Option.ne_none_iff_exists'.mp hx
  rcases (h defaultLimits delivering carryOwed owedTable_inv owedID x hx).2 with ⟨x', hx', -⟩ | hend
  · have hn : find? owedID (carryAny defaultLimits delivering carryOwed).1.table.entries = none := by
      decide
    rw [hn] at hx'
    cases hx'
  · exact absurd hend (by decide)

/-- Control: at the event of a carried notice's word the copy keeps the implementer's obligation and
`carryAny` removes it. -/
theorem carry_any_control :
    (find? owedID (stepWorkflow defaultLimits delivering carryOwed).1.table.entries).isSome = true ∧
    find? owedID (carryAny defaultLimits delivering carryOwed).1.table.entries = none := by
  decide

/--
info: 'Daemon.Faults.RouteCarryAny.carry_any_breaks_workflow_obligation_kept' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms carry_any_breaks_workflow_obligation_kept
/-- info: 'Daemon.Faults.RouteCarryAny.carry_any_control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms carry_any_control

end Daemon.Faults.RouteCarryAny
