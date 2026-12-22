import Cores.Daemon.TableWitnesses

/-!
Planted fault: a step that writes the outage row where `needsOutage` does not hold. Every Open bumps
the outage row's counter, though an Open neither reaches an outage point nor ends an entry in an
item. The runner locks the outage row only where `needsOutage` holds, so two issues' Opens at once
would both write the project's row unlocked, and one write would be lost. `outage_frame` refutes it
(its first clause: a step where `needsOutage` does not hold leaves the row as it was).
-/

namespace Daemon.Faults.OutageWriteOnOpen

open Daemon Daemon.Witness

def stepOutageWriteOnOpen (l : Limits) (t : Table) (e : TableEvent) : Table × List TableEffect :=
  let r := stepTable l t e
  if e.kind = "open" then
    ({ r.1 with outage := { r.1.outage with lastEffect := r.1.outage.lastEffect + 1 } }, r.2)
  else r

/-- The outage row as issue `LEG-8` left it: `leg8a` in item 1, whose join took id 1. -/
def otherRow : OutageRow := { item := 1, lastItem := 1, members := [leg8a], lastEffect := 1 }

/-- An Open of `leg7a`, of issue `LEG-7`. -/
def openLeg7a : TableEvent := openEvent 1000 (deliver leg7a)

/-- At `LEG-7`'s first Open, beside `LEG-8`'s row, the step writes the row's counter. -/
theorem outage_write_on_open_breaks_outage_frame : ¬ OutageFrame stepOutageWriteOnOpen := by
  rintro ⟨h1, -⟩
  have := (h1 defaultLimits Table.empty otherRow openLeg7a (by decide)).1
  revert this
  decide

/-- Control: on the same table, row and Open, where `needsOutage` does not hold, the copy writes the
issue's table and leaves the row as it was, and this step writes the row's counter 2. -/
theorem outage_write_on_open_control :
    needsOutage Table.empty openLeg7a = false ∧
    (stepTable defaultLimits { Table.empty with outage := otherRow } openLeg7a).1 =
      { (stepTable defaultLimits Table.empty openLeg7a).1 with outage := otherRow } ∧
    (stepOutageWriteOnOpen defaultLimits { Table.empty with outage := otherRow } openLeg7a).1.outage =
      { otherRow with lastEffect := 2 } ∧
    (stepOutageWriteOnOpen defaultLimits { Table.empty with outage := otherRow } openLeg7a).2 =
      (stepTable defaultLimits { Table.empty with outage := otherRow } openLeg7a).2 := by
  decide

/--
info: 'Daemon.Faults.OutageWriteOnOpen.outage_write_on_open_breaks_outage_frame' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms outage_write_on_open_breaks_outage_frame
/--
info: 'Daemon.Faults.OutageWriteOnOpen.outage_write_on_open_control' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms outage_write_on_open_control

end Daemon.Faults.OutageWriteOnOpen
