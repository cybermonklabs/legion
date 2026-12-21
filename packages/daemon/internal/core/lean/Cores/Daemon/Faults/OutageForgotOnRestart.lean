import Cores.Daemon.TableWitnesses

/-! Planted fault (acceptance D2, `Cores/Acceptance/Daemon/TableOutageForgotOnRestart.lean`): an
event of the restart's word, which the table does not take, takes every entry out of its outage item
and closes the item, as if the item lived only in memory (R8: "A restart is an event that drops what
lives only in memory"; `table.go:33-34`: "The table takes no restart: no field lives only in memory,
so the runner's restart gives it nothing"; R7: "The outage item does not close it"). -/

namespace Daemon.Faults

open Daemon.Witness

def clearOutage (t : Table) : Table :=
  { t with outage := 0, entries := t.entries.map fun x => { x with outage := 0 } }

def stepForgetOnRestart (l : Limits) (t : Table) (e : TableEvent) : Table × List TableEffect :=
  if e.kind = "restart" then (clearOutage t, []) else stepTable l t e

/-- The outage point event comes at its point, the entry joins item 1, then an event of the
restart's word. -/
def forgetRun : List TableEvent :=
  [openEvent 1000 (deliver task), pointEvent 2011000 task pointOutage, restartWord 2011500]

/-- After the event of the restart's word the entry is still open and in no item. -/
theorem forgot_on_restart_breaks_outage_item_holds : ¬ OutageHolds stepForgetOnRestart := by
  rintro ⟨-, -, hstays, -⟩
  have := hstays defaultLimits forgetRun 1 (pointEvent 2011000 task pointOutage)
    (newEntry defaultLimits 1000 121000 (deliver task)) rfl rfl rfl (by decide) (by decide) (by decide) 3
    (newEntry defaultLimits 1000 121000 (deliver task)) (by decide) (by decide)
  exact this.1 (by decide)

/-- The event of the restart's word, which the table does not take, changes the entry it keeps. -/
theorem forgot_on_restart_breaks_obligation_kept : ¬ Kept stepForgetOnRestart := by
  rintro ⟨-, -, -, -, -, -, huntaken⟩
  have := huntaken defaultLimits (stateAt stepForgetOnRestart defaultLimits forgetRun 2)
    (restartWord 2011500) (by decide)
  revert this
  decide

/-- The control: after the same event the copy keeps the entry in item 1, and item 1 open. -/
theorem forgot_on_restart_valid :
    (find? task (stateAt stepTable defaultLimits forgetRun 3).entries).map (·.outage) = some 1 ∧
    (stateAt stepTable defaultLimits forgetRun 3).outage = 1 ∧
    (find? task (stateAt stepForgetOnRestart defaultLimits forgetRun 3).entries).map (·.outage) =
      some 0 := by
  decide

/--
info: 'Daemon.Faults.forgot_on_restart_breaks_outage_item_holds' depends on axioms: [propext]
-/
#guard_msgs in #print axioms forgot_on_restart_breaks_outage_item_holds
/-- info: 'Daemon.Faults.forgot_on_restart_breaks_obligation_kept' depends on axioms: [propext] -/
#guard_msgs in #print axioms forgot_on_restart_breaks_obligation_kept
/-- info: 'Daemon.Faults.forgot_on_restart_valid' depends on axioms: [propext] -/
#guard_msgs in #print axioms forgot_on_restart_valid

end Daemon.Faults
