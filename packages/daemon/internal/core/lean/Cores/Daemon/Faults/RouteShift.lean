import Cores.Daemon.WorkflowProofs

/-!
Planted fault (acceptance D5, `Cores/Acceptance/Daemon/RouteStateFaults.lean`): an entry the step
makes gets its deadline, alert point and outage point 1,000,000 ms later than R7's, while the
step still asks for the points R7 gives. `workflow_obligation_created` refutes it: the
implementer's obligation the planner's pass makes has its deadline P + 1,000,000 ms after its work
point.
-/

namespace Daemon.Faults.RouteShift

open Daemon Daemon.WorkflowWitness

def shift (s : WorkflowState) (x : Entry) : Entry :=
  if (find? x.id s.table.entries).isSome then x
  else { x with deadline := x.deadline + 1000000, alertPoint := x.alertPoint + 1000000,
                outagePoint := x.outagePoint + 1000000 }

def shiftRoute (l : Limits) (s : WorkflowState) (e : WorkflowEvent) :
    WorkflowState × List WorkflowEffect :=
  ({ (stepWorkflow l s e).1 with table := { (stepWorkflow l s e).1.table with
      entries := (stepWorkflow l s e).1.table.entries.map (shift s) } }, (stepWorkflow l s e).2)

theorem shift_route_breaks_workflow_obligation_created : ¬ WorkflowCreated shiftRoute := by
  intro h
  obtain ⟨-, -, hmade, -, -⟩ := h defaultLimits opening passed
  cases hent : (shiftRoute defaultLimits opening passed).1.table.entries with
  | nil => exact absurd hent (by decide)
  | cons x rest =>
    have hfind : find? x.id (shiftRoute defaultLimits opening passed).1.table.entries = some x := by
      rw [hent]; simp [find?]
    have hnormal : ¬ WorkOnlyKind ((shiftRoute defaultLimits opening passed).1.table.entries.headD default).id.kind :=
      by decide
    rw [hent] at hnormal
    obtain ⟨⟨-, -, -, -, hd, -⟩, -⟩ := hmade inv_empty x.id x hnormal hfind
      (by simp [opening, Table.empty, find?])
    have hb : ((shiftRoute defaultLimits opening passed).1.table.entries.headD default).deadline =
          3020200 ∧
        ((shiftRoute defaultLimits opening passed).1.table.entries.headD default).workPoint = 120200 := by
      decide
    rw [hent] at hb
    simp only [List.headD_cons] at hb
    rw [hb.1, hb.2] at hd
    exact absurd hd (by decide)

/-- The implementer's obligation the planner's pass opens, and the runner's event of the outage
point the step asked for (2010200). -/
def madeRef : ID := ((stepWorkflow defaultLimits opening passed).1.table.entries.headD default).id
def outageAsked : WorkflowEvent := workflowTableEvent (pointEvent 2010200 madeRef pointOutage)

/-- Control: the copy makes the implementer's obligation with deadline 2020200 and joins it to an
outage item at the outage point the step asked for; `shiftRoute` makes it with deadline 3020200, and
the same point event leaves it in no item. -/
theorem shift_route_control :
    (find? madeRef (stepWorkflow defaultLimits opening passed).1.table.entries).map (·.deadline) =
      some 2020200 ∧
    (find? madeRef (shiftRoute defaultLimits opening passed).1.table.entries).map (·.deadline) =
      some 3020200 ∧
    (find? madeRef (stepWorkflow defaultLimits (stepWorkflow defaultLimits opening passed).1
      outageAsked).1.table.entries).map (·.outage) = some 1 ∧
    (find? madeRef (shiftRoute defaultLimits (shiftRoute defaultLimits opening passed).1
      outageAsked).1.table.entries).map (·.outage) = some 0 := by
  decide

/--
info: 'Daemon.Faults.RouteShift.shift_route_breaks_workflow_obligation_created' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms shift_route_breaks_workflow_obligation_created
/-- info: 'Daemon.Faults.RouteShift.shift_route_control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms shift_route_control

end Daemon.Faults.RouteShift
