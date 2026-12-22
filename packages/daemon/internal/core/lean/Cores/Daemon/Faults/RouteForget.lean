import Cores.Daemon.WorkflowProofs

/-!
Planted fault (acceptance D4, `Cores/Acceptance/Daemon/RouteStateFaults.lean`): a table event of
the restart's word, which the runner does not send and the route does not give the table, takes
every entry out of its outage item and closes the item, with no `outage_end`.
`workflow_outage_item_holds` refutes it: the implementer's obligation, in item 1, is open after that
event in no item.
-/

namespace Daemon.Faults.RouteForget

open Daemon Daemon.WorkflowWitness

def clearEntry (x : Entry) : Entry := { x with outage := 0 }

def clearTable (t : Table) : Table :=
  { t with outage := { t.outage with item := 0, members := [] }, entries := t.entries.map clearEntry }

def isRestart (e : WorkflowEvent) : Prop := e.part = partTable ∧ e.table.kind = "restart"

instance (e : WorkflowEvent) : Decidable (isRestart e) := by unfold isRestart; infer_instance

def forgetRoute (l : Limits) (s : WorkflowState) (e : WorkflowEvent) :
    WorkflowState × List WorkflowEffect :=
  if isRestart e then
    ({ (stepWorkflow l s e).1 with table := clearTable (stepWorkflow l s e).1.table },
      (stepWorkflow l s e).2)
  else stepWorkflow l s e

theorem forget_route_breaks_workflow_outage_item_holds : ¬ WorkflowOutageHolds forgetRoute := by
  intro h
  have hinv : Inv outageJoined.table := workflow_keeps_inv _ _ _ owedTable_inv
  have hoinv : OutageInv outageJoined.table := by unfold OutageInv; decide
  have hx : find? owedID outageJoined.table.entries ≠ none := by decide
  obtain ⟨x, hx⟩ := Option.ne_none_iff_exists'.mp hx
  have h1 : x.outage = 1 := by
    have hm : (find? owedID outageJoined.table.entries).map (·.outage) = some 1 := by decide
    rw [hx] at hm
    exact Option.some.inj hm
  obtain ⟨-, -, hmem, -, -, -, -⟩ := h defaultLimits outageJoined restartLater hinv hoinv
  rcases hmem owedID x hx (by rw [h1]; decide) with hn | ⟨x', hx', hout⟩
  · exact absurd hn (by decide)
  · have hm : (find? owedID (forgetRoute defaultLimits outageJoined restartLater).1.table.entries).map
        (·.outage) = some 0 := by decide
    rw [hx'] at hm
    have h0 : x'.outage = 0 := Option.some.inj hm
    rw [hout, h1] at h0
    exact absurd h0 (by decide)

/-- `workflow_obligation_kept` rejects it too: the event takes the implementer's obligation out of
item 1 while nothing ends it. -/
theorem forget_route_breaks_workflow_obligation_kept : ¬ WorkflowKept forgetRoute := by
  intro h
  have hinv : Inv outageJoined.table := workflow_keeps_inv _ _ _ owedTable_inv
  have hx : find? owedID outageJoined.table.entries ≠ none := by decide
  obtain ⟨x, hx⟩ := Option.ne_none_iff_exists'.mp hx
  have h1 : x.outage = 1 := by
    have hm : (find? owedID outageJoined.table.entries).map (·.outage) = some 1 := by decide
    rw [hx] at hm
    exact Option.some.inj hm
  rcases (h defaultLimits outageJoined restartLater hinv owedID x hx).2 with
    ⟨x', hx', -, hout⟩ | hend
  · have hm : (find? owedID (forgetRoute defaultLimits outageJoined restartLater).1.table.entries).map
        (·.outage) = some 0 := by decide
    rw [hx'] at hm
    have h0 : x'.outage = 0 := Option.some.inj hm
    rw [hout (by rw [h1]; decide), h1] at h0
    exact absurd h0 (by decide)
  · exact absurd hend (by decide)

/-- Control: after the event of the restart's word the copy keeps the implementer's obligation in
item 1, and `forgetRoute` leaves it in none. -/
theorem forget_route_control :
    (find? owedID (stepWorkflow defaultLimits outageJoined restartLater).1.table.entries).map
        (·.outage) = some 1 ∧
    (find? owedID (forgetRoute defaultLimits outageJoined restartLater).1.table.entries).map
        (·.outage) = some 0 := by
  decide

/--
info: 'Daemon.Faults.RouteForget.forget_route_breaks_workflow_outage_item_holds' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms forget_route_breaks_workflow_outage_item_holds
/-- info: 'Daemon.Faults.RouteForget.forget_route_control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms forget_route_control
/--
info: 'Daemon.Faults.RouteForget.forget_route_breaks_workflow_obligation_kept' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms forget_route_breaks_workflow_obligation_kept

end Daemon.Faults.RouteForget
