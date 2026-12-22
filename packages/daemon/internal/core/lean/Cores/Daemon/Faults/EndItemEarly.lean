import Cores.Daemon.TableWitnesses

/-! Planted fault: a Close ends the open outage item while another entry of it is still open. -/

namespace Daemon.Faults

open Daemon.Witness

def stepEndItemEarly (l : Limits) (t : Table) (e : TableEvent) : Table × List TableEffect :=
  let r := stepTable l t e
  if e.kind = "close" then ({ r.1 with outage := 0 }, r.2) else r

/-- Two entries, opened at 1000 and 2000, join outage item 1 at their outage points. -/
def twoInItem : List TableEvent :=
  [openEvent 1000 (deliver task), openEvent 2000 (deliver other),
   pointEvent 2011000 task pointOutage, pointEvent 2012000 other pointOutage]

def closeTask : TableEvent := closeEvent 2012001 ⟨"step", "LEG-7", 3, "delivered"⟩

/-- The second entry, in item 1. -/
def otherInItem : Entry := { newEntry defaultLimits 2000 122000 (deliver other) with outage := 1 }

theorem end_item_early_breaks_outage_item_holds : ¬ OutageHolds stepEndItemEarly := by
  rintro ⟨-, -, -, -, -, hends, -⟩
  have := (hends defaultLimits (stateAt stepEndItemEarly defaultLimits twoInItem 4) closeTask
    (by decide) (by decide)).1 otherInItem (by decide)
  exact this (by decide)

/-- info: 'Daemon.Faults.end_item_early_breaks_outage_item_holds' depends on axioms: [propext] -/
#guard_msgs in #print axioms end_item_early_breaks_outage_item_holds

end Daemon.Faults
