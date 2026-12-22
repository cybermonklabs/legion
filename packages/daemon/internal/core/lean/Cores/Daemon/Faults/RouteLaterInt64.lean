import Cores.Daemon.Faults.RouteLater

/-!
Planted fault `route-later-point` (the route asks for the outage point at the entry's work point
event, from that event's runner time) against `workflow_deadline_met`'s cover over the integers,
`workflow_deadline_met_int64`. The ask is far below the largest `Int64`, so the bound holds, and the
runner's outage point event within the allowance comes after the deadline. Control:
`later_route_control` (`RouteLater.lean`).
-/

namespace Daemon.Faults.RouteLater

open Daemon Daemon.WorkflowWitness

theorem later_route_breaks_workflow_deadline_met_int64 : ¬ WorkflowDeadlineMetInt64 laterRoute := by
  intro h
  have ha : ∃ a ∈ wfEffectsAt laterRoute defaultLimits opening lateRun 1,
      a.part = partTable ∧ a.table.kind = "ask_point" ∧ a.table.point = pointOutage ∧
      a.table.ref = passedRef ∧ a.table.at_ = 2010205 := by decide +kernel
  obtain ⟨a, ha, hp, hk, hpt, hr, hat⟩ := ha
  rcases h defaultLimits opening lateRun 1 2 a lateOutage rfl ha hp hk hpt (by decide) rfl rfl rfl
      (by rw [hr]; rfl) rfl (by rw [hat]; decide) (by rw [hat]; decide) (by rw [hat]; decide) with
    hgone | ⟨x, hx, hle, -⟩
  · have hn := hgone 2 (by decide)
    rw [hr] at hn
    exact absurd hn (by decide +kernel)
  · rw [hr] at hx
    have hd : (find? passedRef (wfStateAt laterRoute defaultLimits opening lateRun 2).table.entries).map
        (·.deadline) = some 2020200 := by decide +kernel
    rw [hx] at hd
    have hdl : x.deadline = 2020200 := Option.some.inj hd
    rw [hdl] at hle
    exact absurd hle (by decide)

/--
info: 'Daemon.Faults.RouteLater.later_route_breaks_workflow_deadline_met_int64' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms later_route_breaks_workflow_deadline_met_int64

end Daemon.Faults.RouteLater
