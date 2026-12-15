import Cores.Daemon.WorkflowProofs

/-!
Planted fault (acceptance D6, `Cores/Acceptance/Daemon/RouteStateFaults.lean`): a runner's
`notice_carried` removes the entry it names, told or not. `workflow_obligation_kept` refutes it: R7
lets a carry end a step obligation only once its owner or controller was told, and the implementer's
obligation, told to no one, leaves the table at a carry of it.
-/

namespace Daemon.Faults.RouteCarryAny

open Daemon Daemon.WorkflowWitness

def isCarry (e : WorkflowEvent) : Prop := e.part = partTable ∧ e.table.kind = "notice_carried"

instance (e : WorkflowEvent) : Decidable (isCarry e) := by unfold isCarry; infer_instance

def carryAny (l : Limits) (s : WorkflowState) (e : WorkflowEvent) :
    WorkflowState × List WorkflowEffect :=
  if isCarry e then
    ({ s with table := (prune s.table e.table.ref).1 }, (prune s.table e.table.ref).2.map ofTable)
  else stepWorkflow l s e

theorem carry_any_breaks_workflow_obligation_kept : ¬ WorkflowKept carryAny := by
  intro h
  have hx : find? owedID delivering.table.entries ≠ none := by decide
  obtain ⟨x, hx⟩ := Option.ne_none_iff_exists'.mp hx
  obtain ⟨hk1, ho1, hc1⟩ : x.id.kind = "step" ∧ x.ownerTold = false ∧ x.controllerTold = false := by
    have hm : (find? owedID delivering.table.entries).map
        (fun y => (y.id.kind, y.ownerTold, y.controllerTold)) = some ("step", false, false) := by
      decide
    rw [hx] at hm
    simpa using hm
  rcases (h defaultLimits delivering carryOwed owedTable_inv owedID x hx).2.2 with
    ⟨x', hx', -⟩ | hend | ⟨-, -, -, hkind⟩
  · have hn : find? owedID (carryAny defaultLimits delivering carryOwed).1.table.entries = none := by
      decide
    rw [hn] at hx'
    cases hx'
  · exact absurd hend (by decide)
  · rcases hkind with h1 | h1 | h1
    · rw [hk1] at h1; exact absurd h1 (by decide)
    · rw [ho1] at h1; cases h1
    · rw [hc1] at h1; cases h1

/-- Control: at the carry of the implementer's obligation, told to no one, the copy keeps it and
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
