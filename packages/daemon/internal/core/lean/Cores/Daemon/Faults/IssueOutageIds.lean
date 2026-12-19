import Cores.Daemon.TableWitnesses

/-!
Planted fault: the outage item's effects numbered from the issue's counter. The step answers
`outage_join` and `outage_end` with the next id of its issue's counter (`emit`), not of the outage
row's (`emitOutage`), as one table of the whole project did before the split per issue. The issues
of a project count their own effects, so two issues' joins of one item take the same id, and the
item's executor writes Dispatch's key (project, item, effect) twice for two joins. `effect_ids`
refutes it (its fourth clause: over a project's run every outage id is above every one before it).
-/

namespace Daemon.Faults.IssueOutageIds

open Core Daemon Daemon.Witness

/-- `prune`, its `outage_end` numbered from the issue's counter. -/
def pruneIssueIds (t : Table) (id : ID) (x : Entry) : Table × List TableEffect :=
  let t := { t with entries := removeAll id t.entries }
  if x.outage = 0 then (t, [])
  else
    let t := { t with outage := { t.outage with members := t.outage.members.filter (· != id) } }
    if t.outage.item = 0 ∨ t.outage.members ≠ [] then (t, [])
    else
      let r := emit t [] { kind := "outage_end", item := t.outage.item }
      ({ r.1 with outage := { r.1.outage with item := 0 } }, r.2)

/-- The copy's step, its `outage_join` and `outage_end` numbered from the issue's counter. -/
def stepIssueOutageIds (l : Limits) (t : Table) (e : TableEvent) : Table × List TableEffect :=
  let ended (id : ID) : Table × List TableEffect :=
    match find? id t.entries with
    | some x => pruneIssueIds t id x
    | none => stepTable l t e
  if e.kind = "close" ∧ validOutcome e.close.kind e.close.outcome = true then ended (closeID e.close)
  else if e.kind = "moot" ∧ withdrawing e.moot.by_ = true then ended (mootID e.moot)
  else if e.kind = "point" ∧ e.point = pointOutage then
    match find? e.ref t.entries with
    | some x =>
      if e.at_ ≥ x.outagePoint ∧ x.outage = 0 then
        let o := nextItem t.outage
        emit { t with entries := put e.ref { x with outage := o.item } t.entries,
                      outage := { o with members := o.members ++ [e.ref] } } []
          { kind := "outage_join", ref := e.ref, item := o.item }
      else (t, [])
    | none => (t, [])
  else stepTable l t e

/-- Over the project's run of `twoIssuesOneItem`, each issue's join of item 1 takes its own
counter's id 4, after its three asks, so the outage ids repeat. -/
theorem issue_outage_ids_breaks_effect_ids : ¬ EffectIds stepIssueOutageIds := by
  rintro ⟨-, -, -, h4⟩
  have := (h4 defaultLimits issueOf twoIssuesOneItem (by decide)).1
  revert this
  decide

/-- Control: on the same run the copy's outage effects take the outage row's ids 1, 2 and 3, and
this step's take 4, 4 and 5; the effects are otherwise the copy's. -/
theorem issue_outage_ids_control :
    projectOutageIds stepTable defaultLimits issueOf twoIssuesOneItem = [1, 2, 3] ∧
    projectOutageIds stepIssueOutageIds defaultLimits issueOf twoIssuesOneItem = [4, 4, 5] ∧
    (List.range twoIssuesOneItem.length).map (fun i =>
        (projectEffectsAt stepIssueOutageIds defaultLimits issueOf twoIssuesOneItem i).map
          (fun f => (f.kind, f.ref, f.item))) =
      (List.range twoIssuesOneItem.length).map (fun i =>
        (projectEffectsAt stepTable defaultLimits issueOf twoIssuesOneItem i).map
          (fun f => (f.kind, f.ref, f.item))) := by
  decide

/--
info: 'Daemon.Faults.IssueOutageIds.issue_outage_ids_breaks_effect_ids' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms issue_outage_ids_breaks_effect_ids
/--
info: 'Daemon.Faults.IssueOutageIds.issue_outage_ids_control' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms issue_outage_ids_control

end Daemon.Faults.IssueOutageIds
