import Cores.Daemon.WorkflowRun

/-!
Planted fault: v-live-rule's fault (d), "a point computed from the time of a later event", at the
composed step (acceptance D3/D9, `Cores/Acceptance/Daemon/RouteEffectsUnconstrained.lean`). The
route asks for no outage point when an entry is made, and asks for it at the entry's work point
event, from that event's runner time (`at + P - r`). `workflow_deadline_met` refutes it: the
planner's pass makes the implementer's obligation (deadline 2020200), its work point event comes 5
ms late, the route asks for the outage point at 2010205, and the runner's outage point event within
the allowance, at 2020205, comes after the deadline. `workflow_obligation_created` refutes it too:
the step that made the entry asked for no outage point.
-/

namespace Daemon.Faults.RouteLater

open Daemon Daemon.WorkflowWitness

def isOutageAsk (f : WorkflowEffect) : Bool :=
  f.part == partTable && f.table.kind == "ask_point" && f.table.point == pointOutage

def lateAsk (l : Limits) (e : WorkflowEvent) (n : Int64) : WorkflowEffect :=
  ofTable { id := n, kind := "ask_point", ref := e.table.ref, point := pointOutage,
            at_ := e.table.at_ + l.budget - l.runner }

/-- Asks for no outage point when an entry is made; at a work point event that the table answers,
asks for the outage point from that event's runner time. -/
def laterRoute (l : Limits) (s : WorkflowState) (e : WorkflowEvent) :
    WorkflowState × List WorkflowEffect :=
  if e.part = partTable ∧ reachesWork s.table e.table = true then
    ((stepWorkflow l s e).1, (stepWorkflow l s e).2.filter (fun f => !isOutageAsk f) ++
      [lateAsk l e ((stepWorkflow l s e).1.table.lastEffect + 1)])
  else ((stepWorkflow l s e).1, (stepWorkflow l s e).2.filter (fun f => !isOutageAsk f))

def lateWork : WorkflowEvent := workflowTableEvent (pointEvent 120205 passedRef pointWork)
def lateOutage : WorkflowEvent := workflowTableEvent (pointEvent 2020205 passedRef pointOutage)

/-- The planner's pass, its work point event 5 ms late, and the outage point event r after the
point `laterRoute` asked for; each beside the empty outage row, the row the step before it wrote
(no step of the run joins an item before the last). -/
def lateRun : List (OutageRow × WorkflowEvent) :=
  [(OutageRow.empty, passed), (OutageRow.empty, lateWork), (OutageRow.empty, lateOutage)]

theorem later_route_breaks_workflow_deadline_met : ¬ WorkflowDeadlineMet laterRoute := by
  intro h
  have ha : ∃ a ∈ wfEffectsAt laterRoute defaultLimits opening lateRun 1,
      a.part = partTable ∧ a.table.kind = "ask_point" ∧ a.table.point = pointOutage ∧
      a.table.ref = passedRef ∧ a.table.at_ = 2010205 := by decide
  obtain ⟨a, ha, hp, hk, hpt, hr, hat⟩ := ha
  rcases h defaultLimits opening lateRun 1 2 a OutageRow.empty lateOutage rfl ha hp hk hpt (by decide)
      rfl rfl rfl
      (by rw [hr]; rfl) rfl (by rw [hat]; decide) (by rw [hat]; decide) with hgone | ⟨x, hx, hle, -⟩
  · have hn := hgone 2 (by decide)
    rw [hr] at hn
    exact absurd hn (by decide)
  · rw [hr] at hx
    have hd : (find? passedRef (wfStateAt laterRoute defaultLimits opening lateRun 2).table.entries).map
        (·.deadline) = some 2020200 := by decide
    rw [hx] at hd
    have hdl : x.deadline = 2020200 := Option.some.inj hd
    rw [hdl] at hle
    exact absurd hle (by decide)

theorem later_route_breaks_workflow_obligation_created : ¬ WorkflowCreated laterRoute := by
  intro h
  obtain ⟨-, -, hmade, -, -⟩ := h defaultLimits opening passed
  cases hent : (laterRoute defaultLimits opening passed).1.table.entries with
  | nil => exact absurd hent (by decide)
  | cons x rest =>
    have hfind : find? x.id (laterRoute defaultLimits opening passed).1.table.entries = some x := by
      rw [hent]; simp [find?]
    obtain ⟨f, hf, hp, hk, -, hpt, -⟩ := (hmade inv_empty x.id x hfind
      (by simp [opening, Table.empty, find?])).2 _
      (List.mem_cons_of_mem _ (List.mem_cons_of_mem _ List.mem_cons_self))
    have hnone : (laterRoute defaultLimits opening passed).2.all (fun f => !isOutageAsk f) = true := by
      decide
    have := List.all_eq_true.mp hnone f hf
    simp [isOutageAsk, hp, hk, hpt] at this

/-- Control: on the same run the copy asks for the outage point when the planner's pass makes the
entry, at 2010200, and not at the work point event; `laterRoute` asks for none when the entry is
made and asks at the late work point event, at 2010205. -/
theorem later_route_control :
    ((wfEffectsAt stepWorkflow defaultLimits opening lateRun 0).filter isOutageAsk).map
        (·.table.at_) = [2010200] ∧
    (wfEffectsAt laterRoute defaultLimits opening lateRun 0).filter isOutageAsk = [] ∧
    (wfEffectsAt stepWorkflow defaultLimits opening lateRun 1).filter isOutageAsk = [] ∧
    ((wfEffectsAt laterRoute defaultLimits opening lateRun 1).filter isOutageAsk).map
        (·.table.at_) = [2010205] := by
  decide

/--
info: 'Daemon.Faults.RouteLater.later_route_breaks_workflow_deadline_met' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms later_route_breaks_workflow_deadline_met
/--
info: 'Daemon.Faults.RouteLater.later_route_breaks_workflow_obligation_created' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms later_route_breaks_workflow_obligation_created
/-- info: 'Daemon.Faults.RouteLater.later_route_control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms later_route_control

end Daemon.Faults.RouteLater
