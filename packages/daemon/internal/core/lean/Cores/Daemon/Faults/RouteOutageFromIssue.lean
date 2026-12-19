import Cores.Daemon.WorkflowOnce

/-!
Planted fault: the route numbers the outage item's effects from the issue's counter, as the table
before the split per issue minted every effect from the one counter (`emit`, in place of
`emitOutage`). Each issue's counter starts from the same value, so two issues of one project answer
outage effects under the same identity, and Dispatch, which keeps each outage write once by
(project, item, effect), drops the second. `workflow_effect_ids` refutes it by its fourth clause:
over the project's run where L-7's and L-9's implementers each join the outage item, both joins
carry identity 4.
-/

namespace Daemon.Faults.RouteOutageFromIssue

open Daemon Core Daemon.WorkflowWitness

/-- The effects `fs`, each outage effect numbered from the counter `n` on, in order, and the counter
after them. -/
def numberFrom : EffectID → List WorkflowEffect → List WorkflowEffect × EffectID
  | n, [] => ([], n)
  | n, f :: fs =>
    if f.part = partTable ∧ isOutageEffect f.table = true then
      ({ f with table := { f.table with id := n + 1 } } :: (numberFrom (n + 1) fs).1,
        (numberFrom (n + 1) fs).2)
    else (f :: (numberFrom n fs).1, (numberFrom n fs).2)

/-- `stepWorkflow`, the outage effects numbered after the issue's counter, which they advance; the
outage row's counter stays as it was. -/
def outageFromIssue (l : Limits) (s : WorkflowState) (e : WorkflowEvent) :
    WorkflowState × List WorkflowEffect :=
  let r := stepWorkflow l s e
  let n := numberFrom r.1.table.lastEffect r.2
  let o : OutageRow := { r.1.table.outage with lastEffect := s.table.outage.lastEffect }
  ({ r.1 with table := { r.1.table with lastEffect := n.2, outage := o } }, n.1)

/-- Control: over the project's run of `twoJoins`, the copy answers the two joins as the outage
row's effects 1 and 2, and `outageFromIssue` answers both as effect 4, each the next identity of its
own issue's counter. -/
theorem outage_from_issue_control :
    pwOutageIds stepWorkflow defaultLimits eventIssue twoProject twoJoins = [1, 2] ∧
    pwOutageIds outageFromIssue defaultLimits eventIssue twoProject twoJoins = [4, 4] := by
  decide

theorem outage_from_issue_breaks_workflow_effect_ids : ¬ WorkflowEffectIds outageFromIssue := by
  intro h
  have hp := (h.2.2.2 defaultLimits eventIssue twoProject twoJoins (by decide)
    (by rw [outage_from_issue_control.2]; decide)).1
  rw [outage_from_issue_control.2] at hp
  exact absurd (List.rel_of_pairwise_cons hp (List.mem_singleton_self _)) (by decide)

/--
info: 'Daemon.Faults.RouteOutageFromIssue.outage_from_issue_control' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms outage_from_issue_control
/--
info: 'Daemon.Faults.RouteOutageFromIssue.outage_from_issue_breaks_workflow_effect_ids' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms outage_from_issue_breaks_workflow_effect_ids

end Daemon.Faults.RouteOutageFromIssue
