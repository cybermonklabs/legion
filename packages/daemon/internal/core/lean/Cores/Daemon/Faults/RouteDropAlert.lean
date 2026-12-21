import Cores.Daemon.WorkflowProofs

/-!
Planted fault: the route drops every `issue_alert`, so at an obligation's alert point its issue is
never alerted (R7, version of 2026-12-19: "If the obligation is still open, the step writes it on its
issue as a Dispatch message and posts once in #fleet-alerts"). It was the acceptance's
`dropController` (`ControllerUnfaulted.lean` on `infra-6532/accept-core`), which dropped the
controller's notice before the controller point became the alert point;
`Cores/Acceptance/Daemon/AlertUnfaulted.lean` shows the other per-step routed statements hold of it.
`workflow_alerted` refutes it: at the implementer's obligation's alert point, the copy alerts its
issue and the route does not.
-/

namespace Daemon.Faults.RouteDropAlert

open Daemon Daemon.WorkflowWitness

def keep (f : WorkflowEffect) : Bool := !(f.part == partTable && f.table.kind == "issue_alert")

/-- `stepWorkflow` with every `issue_alert` dropped. -/
def dropAlert (l : Limits) (s : WorkflowState) (e : WorkflowEvent) : WorkflowState × List WorkflowEffect :=
  ((stepWorkflow l s e).1, (stepWorkflow l s e).2.filter keep)

theorem drop_alert_breaks_workflow_alerted : ¬ WorkflowAlerted dropAlert := by
  intro h
  have hx : find? owedID delivering.table.entries ≠ none := by decide
  obtain ⟨x, hx⟩ := Option.ne_none_iff_exists'.mp hx
  obtain ⟨f, hf, hp, hk, -⟩ := (h defaultLimits delivering alertPointDue).1 x rfl rfl rfl hx (by decide)
    (by
      have hm : (find? owedID delivering.table.entries).map (·.alertPoint) = some 2000100 := by decide
      rw [hx] at hm
      simp only [Option.map_some, Option.some.injEq] at hm
      rw [hm]; decide)
    (by
      have hm : (find? owedID delivering.table.entries).map (·.alerted) = some false := by decide
      rw [hx] at hm
      simp only [Option.map_some, Option.some.injEq] at hm
      exact hm)
  have := (List.mem_filter.mp hf).2
  simp [keep, hp, hk] at this

/-- Control: at the implementer's obligation's alert point the copy answers an `issue_alert` and
`dropAlert` answers none. -/
theorem drop_alert_control :
    (stepWorkflow defaultLimits delivering alertPointDue).2.any (fun f => !keep f) = true ∧
    (dropAlert defaultLimits delivering alertPointDue).2.any (fun f => !keep f) = false := by
  decide

/--
info: 'Daemon.Faults.RouteDropAlert.drop_alert_breaks_workflow_alerted' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms drop_alert_breaks_workflow_alerted
/--
info: 'Daemon.Faults.RouteDropAlert.drop_alert_control' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms drop_alert_control

end Daemon.Faults.RouteDropAlert
