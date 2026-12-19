import Cores.Daemon.TableWitnesses

/-! Planted fault (acceptance control `Cores/Acceptance/Daemon/TableDoNothing.lean`): the table
answers every event with itself unchanged and no effect, so no entry ever joins an outage item. -/

namespace Daemon.Faults

open Daemon.Witness

def stepDoNothing : StepFn := fun _ t _ => (t, [])

/-- The table holding `task`, opened at 1000, whose outage point is 2011000. -/
def holdingTask : Table :=
  stateAt stepTable defaultLimits (alone stepTable defaultLimits [openEvent 1000 (deliver task)]) 1

/-- At its outage point event the entry joins no item. -/
theorem do_nothing_breaks_outage_item_holds : ¬ OutageHolds stepDoNothing := by
  rintro ⟨hjoin, -⟩
  obtain ⟨x', hx', hne, -⟩ := hjoin defaultLimits holdingTask (pointEvent 2011000 task pointOutage)
    (newEntry defaultLimits 1000 121000 (deliver task)) rfl rfl (by decide) (by decide) (by decide)
  have hsame : find? task (stepDoNothing defaultLimits holdingTask
      (pointEvent 2011000 task pointOutage)).1.entries =
      some (newEntry defaultLimits 1000 121000 (deliver task)) := by decide
  have hxx : x' = newEntry defaultLimits 1000 121000 (deliver task) :=
    Option.some.inj (hx'.symm.trans hsame)
  subst hxx
  exact hne (by decide)

/-- The control: at the same event the copy puts the entry in item 1, which it opens. -/
theorem do_nothing_valid :
    (find? task (stepTable defaultLimits holdingTask
      (pointEvent 2011000 task pointOutage)).1.entries).map (·.outage) = some 1 ∧
    (stepTable defaultLimits holdingTask (pointEvent 2011000 task pointOutage)).1.outage.item =
      1 := by
  decide

/-- info: 'Daemon.Faults.do_nothing_breaks_outage_item_holds' depends on axioms: [propext] -/
#guard_msgs in #print axioms do_nothing_breaks_outage_item_holds
/-- info: 'Daemon.Faults.do_nothing_valid' depends on axioms: [propext] -/
#guard_msgs in #print axioms do_nothing_valid

end Daemon.Faults
