import Cores.Daemon.TableWitnesses

/-!
Planted fault: the point requests drop the issue from the obligation they name. Each `ask_point`
names its obligation with the issue part of the subject, the text through its first `/`, dropped,
as a key read within one issue's table would. Two issues' obligations of the same kind, episode and
rest of subject then ask for the same points, and the runner's key of a point,
`point:<project>:<kind>:<episode>:<point>:<subject>`, is spent by the first of them only.
`project_point_keys` refutes it.
-/

namespace Daemon.Faults.AskDropsIssue

open Daemon Daemon.Witness

/-- `id` with the text of its subject through the first `/` dropped. -/
def dropIssue (id : ID) : ID :=
  { id with subject := String.ofList ((id.subject.toList.dropWhile (· != '/')).drop 1) }

def stepAskDropsIssue (l : Limits) (t : Table) (e : TableEvent) : Table × List TableEffect :=
  let r := stepTable l t e
  (r.1, r.2.map fun a => if a.kind = "ask_point" then { a with ref := dropIssue a.ref } else a)

/-- `leg7a` and `leg8a` with their issues dropped. -/
def taskA : ID := ⟨"step", "a", 3⟩

/-- Over the project's run of `twoIssuesOneItem`, `leg7a`'s Open and `leg8a`'s each ask for the
work point of `taskA`. -/
theorem ask_drops_issue_breaks_project_point_keys : ¬ ProjectPointKeys stepAskDropsIssue := by
  intro h
  have := (h defaultLimits issueOf twoIssuesOneItem 0 1 taskA pointWork (by decide)
    (by decide)).1
  revert this
  decide

/-- Control: on the same run the copy's Opens ask for `leg7a`'s points and `leg8a`'s, three each,
and this step's both ask for `taskA`'s. -/
theorem ask_drops_issue_control :
    (projectEffectsAt stepTable defaultLimits issueOf twoIssuesOneItem 0).map
      (fun f => (f.ref, f.point)) =
      [(leg7a, pointWork), (leg7a, pointAlert), (leg7a, pointOutage)] ∧
    (projectEffectsAt stepTable defaultLimits issueOf twoIssuesOneItem 1).map
      (fun f => (f.ref, f.point)) =
      [(leg8a, pointWork), (leg8a, pointAlert), (leg8a, pointOutage)] ∧
    (projectEffectsAt stepAskDropsIssue defaultLimits issueOf twoIssuesOneItem 0).map
      (fun f => (f.ref, f.point)) =
      [(taskA, pointWork), (taskA, pointAlert), (taskA, pointOutage)] ∧
    (projectEffectsAt stepAskDropsIssue defaultLimits issueOf twoIssuesOneItem 1).map
      (fun f => (f.ref, f.point)) =
      [(taskA, pointWork), (taskA, pointAlert), (taskA, pointOutage)] := by
  decide

/--
info: 'Daemon.Faults.AskDropsIssue.ask_drops_issue_breaks_project_point_keys' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms ask_drops_issue_breaks_project_point_keys
/--
info: 'Daemon.Faults.AskDropsIssue.ask_drops_issue_control' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms ask_drops_issue_control

end Daemon.Faults.AskDropsIssue
