import Cores.Daemon.TableWitnesses

/-! Planted fault: a Close ends the open outage item while another entry of it is still open. The
entries keep their item; the project's open item closing while an entry is in it is
`project_outage_holds` (f), which refutes it. -/

namespace Daemon.Faults

open Daemon.Witness

def stepEndItemEarly (l : Limits) (t : Table) (e : TableEvent) : Table × List TableEffect :=
  let r := stepTable l t e
  if e.kind = "close" then ({ r.1 with outage := { r.1.outage with item := 0 } }, r.2) else r

/-- Two entries, opened at 1000 and 2000, join outage item 1 at their outage points. -/
def twoInItem : List TableEvent :=
  [openEvent 1000 (deliver task), openEvent 2000 (deliver other),
   pointEvent 2011000 task pointOutage, pointEvent 2012000 other pointOutage]

def closeTask : TableEvent := closeEvent 2012001 ⟨"step", "LEG-7", 3, "delivered"⟩

/-- The second entry, in item 1. -/
def otherInItem : Entry := { newEntry defaultLimits 2000 122000 (deliver other) with outage := 1 }

/-- The project's run of `LEG-7`: `twoInItem`, then `task`'s Close. -/
def closeInItem : List TableEvent := twoInItem ++ [closeTask]

/-- At `task`'s Close item 1 stops being open while `other`, of the same issue, is still in it. -/
theorem end_item_early_breaks_project_outage_holds : ¬ ProjectOutageHolds stepEndItemEarly := by
  rintro ⟨-, -, -, hends, -⟩
  have := (hends defaultLimits issueOf closeInItem 4 (by decide) (by decide) (by decide)).1
    "LEG-7" otherInItem (by decide)
  exact this (by decide)

/-- The control: at the same Close the copy keeps item 1 open with `other` in it and its member,
where the fault closes item 1 with `other` still in it. -/
theorem end_item_early_control :
    (projectStateAt stepTable defaultLimits issueOf closeInItem 5).outage.item = 1 ∧
    (projectStateAt stepTable defaultLimits issueOf closeInItem 5).outage.members = [other] ∧
    (projectStateAt stepEndItemEarly defaultLimits issueOf closeInItem 5).outage.item = 0 ∧
    otherInItem ∈
      ((projectStateAt stepEndItemEarly defaultLimits issueOf closeInItem 5).issues "LEG-7").entries := by
  decide

/--
info: 'Daemon.Faults.end_item_early_breaks_project_outage_holds' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms end_item_early_breaks_project_outage_holds
/-- info: 'Daemon.Faults.end_item_early_control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms end_item_early_control

end Daemon.Faults
