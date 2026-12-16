import Cores.Daemon.WorkflowProofs

/-!
Planted fault: the route drops every `controller_notice`, so at an obligation's controller point the
project's controller is never told (R7: "If no turn of the owner has carried the notice, the step
tells the project's controller in the same way"). It is the acceptance's `dropController`
(`ControllerUnfaulted.lean` on `infra-6532/accept-core`; `Cores/Acceptance/Daemon/ControllerUnfaulted.lean`
shows the other per-step routed statements hold of it). `workflow_controller_told` refutes it: at
the implementer's obligation's controller point, the copy tells the controller and the route does
not.
-/

namespace Daemon.Faults.RouteDropController

open Daemon Daemon.WorkflowWitness

def keep (f : WorkflowEffect) : Bool := !(f.part == partTable && f.table.kind == "controller_notice")

/-- `stepWorkflow` with every `controller_notice` dropped. -/
def dropController (l : Limits) (s : WorkflowState) (e : WorkflowEvent) : WorkflowState × List WorkflowEffect :=
  ((stepWorkflow l s e).1, (stepWorkflow l s e).2.filter keep)

theorem drop_controller_breaks_workflow_controller_told : ¬ WorkflowControllerTold dropController := by
  intro h
  have hx : find? owedID delivering.table.entries ≠ none := by decide
  obtain ⟨x, hx⟩ := Option.ne_none_iff_exists'.mp hx
  obtain ⟨f, hf, hp, hk, -⟩ := (h defaultLimits delivering controllerPointDue).1 x rfl rfl rfl hx
    (by
      have hm : (find? owedID delivering.table.entries).map (·.controllerPoint) = some 2000100 := by decide
      rw [hx] at hm
      simp only [Option.map_some, Option.some.injEq] at hm
      rw [hm]; decide)
    (by
      have hm : (find? owedID delivering.table.entries).map (·.controllerTold) = some false := by decide
      rw [hx] at hm
      simp only [Option.map_some, Option.some.injEq] at hm
      exact hm)
  have := (List.mem_filter.mp hf).2
  simp [keep, hp, hk] at this

/-- Control: at the implementer's obligation's controller point the copy answers a
`controller_notice` and `dropController` answers none. -/
theorem drop_controller_control :
    (stepWorkflow defaultLimits delivering controllerPointDue).2.any (fun f => !keep f) = true ∧
    (dropController defaultLimits delivering controllerPointDue).2.any (fun f => !keep f) = false := by
  decide

/--
info: 'Daemon.Faults.RouteDropController.drop_controller_breaks_workflow_controller_told' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms drop_controller_breaks_workflow_controller_told
/--
info: 'Daemon.Faults.RouteDropController.drop_controller_control' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms drop_controller_control

end Daemon.Faults.RouteDropController
