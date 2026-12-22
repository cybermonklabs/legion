import Cores.Daemon.TableWitnesses

/-!
Planted fault: the prune of the table before the split per issue. The end of an entry in an item
takes it out of the item's members, as the copy does, but ends the item (answers `outage_end`, and
no item is open after) when no entry of its own issue's table is left in the item, as if its
entries were all the project's: it reads not the members, which hold the other issues' entries in
the item. So the item ends while another issue's obligation of it is open (R14: "The outage ends
when no obligation of it is open"). `project_outage_holds` refutes it (clause (a): after the step no
item is open, and the item still has a member).
-/

namespace Daemon.Faults.PruneOwnIssue

open Core Daemon Daemon.Witness

/-- `prune`, the item ending when no entry of the issue's own table is left in it. -/
def pruneOwnIssue (t : Table) (id : ID) (x : Entry) : Table × List TableEffect :=
  let t := { t with entries := removeAll id t.entries }
  if x.outage = 0 then (t, [])
  else
    let t := { t with outage := { t.outage with members := t.outage.members.filter (· != id) } }
    if t.outage.item = 0 ∨ t.entries.any (fun y => y.outage == t.outage.item) then (t, [])
    else
      let r := emitOutage t [] { kind := "outage_end", item := t.outage.item }
      ({ r.1 with outage := { r.1.outage with item := 0 } }, r.2)

/-- The copy's step, its Close and Moot ending an entry by `pruneOwnIssue`. -/
def stepPruneOwnIssue (l : Limits) (t : Table) (e : TableEvent) : Table × List TableEffect :=
  let ended (id : ID) : Table × List TableEffect :=
    match find? id t.entries with
    | some x => pruneOwnIssue t id x
    | none => stepTable l t e
  if e.kind = "close" ∧ validOutcome e.close.kind e.close.outcome = true then ended (closeID e.close)
  else if e.kind = "moot" ∧ withdrawing e.moot.by_ = true then ended (mootID e.moot)
  else stepTable l t e

/-- `twoIssuesOneItem` up to `leg7a`'s Close: both issues' obligations joined item 1, and
`LEG-7`'s left it. -/
def firstLeaves : List TableEvent := twoIssuesOneItem.take 5

/-- After `leg7a`'s Close no item is open, though `leg8a`, of issue `LEG-8`, is still its member. -/
theorem prune_own_issue_breaks_project_outage_holds : ¬ ProjectOutageHolds stepPruneOwnIssue := by
  rintro ⟨ha, -⟩
  have := (ha defaultLimits issueOf firstLeaves).2.2.2
  revert this
  decide

/-- Control: at `leg7a`'s Close the copy answers nothing and keeps item 1 open with `leg8a` its
member and in it, and this step answers `outage_end` of item 1 and leaves no item open with
`leg8a` still its member and in it. -/
theorem prune_own_issue_control :
    projectEffectsAt stepTable defaultLimits issueOf twoIssuesOneItem 4 = [] ∧
    (projectRunOf stepTable defaultLimits issueOf Project.empty firstLeaves).outage.item = 1 ∧
    (projectRunOf stepTable defaultLimits issueOf Project.empty firstLeaves).outage.members =
      [leg8a] ∧
    (projectEffectsAt stepPruneOwnIssue defaultLimits issueOf twoIssuesOneItem 4).map
      (fun f => (f.kind, f.item)) = [("outage_end", 1)] ∧
    (projectRunOf stepPruneOwnIssue defaultLimits issueOf Project.empty firstLeaves).outage.item =
      0 ∧
    (projectRunOf stepPruneOwnIssue defaultLimits issueOf Project.empty firstLeaves).outage.members =
      [leg8a] ∧
    (((projectRunOf stepPruneOwnIssue defaultLimits issueOf Project.empty firstLeaves).issues
      "LEG-8").entries.map fun x => (x.id, x.outage)) = [(leg8a, 1)] := by
  decide

/--
info: 'Daemon.Faults.PruneOwnIssue.prune_own_issue_breaks_project_outage_holds' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms prune_own_issue_breaks_project_outage_holds
/--
info: 'Daemon.Faults.PruneOwnIssue.prune_own_issue_control' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms prune_own_issue_control

end Daemon.Faults.PruneOwnIssue
