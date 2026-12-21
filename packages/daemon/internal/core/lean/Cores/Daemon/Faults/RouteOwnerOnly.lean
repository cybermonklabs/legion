import Cores.Daemon.WorkflowProofs

/-!
Planted fault (acceptance D3, `Cores/Acceptance/Daemon/RouteEffectsUnconstrained.lean`): the route
answers no table effect but the owner notice, so it asks the runner for no point, alerts no
issue and joins no outage item. `workflow_obligation_created` refutes it: the planner's pass
makes the implementer's obligation and the step asks for none of its points.
-/

namespace Daemon.Faults.RouteOwnerOnly

open Daemon Daemon.WorkflowWitness

def keepOwner (f : WorkflowEffect) : Bool := f.part != partTable || f.table.kind == "owner_notice"

def ownerOnly (l : Limits) (s : WorkflowState) (e : WorkflowEvent) :
    WorkflowState × List WorkflowEffect :=
  ((stepWorkflow l s e).1, (stepWorkflow l s e).2.filter keepOwner)

theorem owner_only_breaks_workflow_obligation_created : ¬ WorkflowCreated ownerOnly := by
  intro h
  obtain ⟨-, -, hmade, -, -⟩ := h defaultLimits opening passed
  cases hent : (ownerOnly defaultLimits opening passed).1.table.entries with
  | nil => exact absurd hent (by decide)
  | cons x rest =>
    have hfind : find? x.id (ownerOnly defaultLimits opening passed).1.table.entries = some x := by
      rw [hent]; simp [find?]
    have hnormal : ¬ WorkOnlyKind ((ownerOnly defaultLimits opening passed).1.table.entries.headD default).id.kind :=
      by decide
    rw [hent] at hnormal
    obtain ⟨f, hf, hp, -⟩ := (hmade inv_empty x.id x hnormal hfind
      (by simp [opening, Table.empty, find?])).2 _ List.mem_cons_self
    have hnone : (ownerOnly defaultLimits opening passed).2.all (fun f => f.part != partTable) = true := by
      decide
    have := List.all_eq_true.mp hnone f hf
    rw [hp] at this
    exact absurd this (by decide)

/-- Control: on the planner's pass the copy asks for the three points, and `ownerOnly` for none. -/
theorem owner_only_control :
    ((stepWorkflow defaultLimits opening passed).2.filter (·.part == partTable)).map (·.table.kind) =
      ["ask_point", "ask_point", "ask_point"] ∧
    (ownerOnly defaultLimits opening passed).2.filter (·.part == partTable) = [] := by
  decide

/--
info: 'Daemon.Faults.RouteOwnerOnly.owner_only_breaks_workflow_obligation_created' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms owner_only_breaks_workflow_obligation_created
/-- info: 'Daemon.Faults.RouteOwnerOnly.owner_only_control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms owner_only_control

end Daemon.Faults.RouteOwnerOnly
