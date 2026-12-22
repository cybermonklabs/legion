import Cores.Daemon.TableWitnesses

/-! Planted fault: a Close at a work outcome leaves its entry in the table, so ended entries pile up
(R7 "Discharge": "The obligation closes at one of its work outcomes"). -/

namespace Daemon.Faults

open Daemon.Witness

def stepKeepEnded (l : Limits) (t : Table) (e : TableEvent) : Table × List TableEffect :=
  if e.kind = "close" then (t, []) else stepTable l t e

def keepEndedRun : List TableEvent := [openEvent 1000 (deliver task)]

def keepEndedClose : TableEvent := closeEvent 2000 ⟨"step", "LEG-7", 3, "delivered"⟩

theorem keep_ended_breaks_obligation_kept : ¬ Kept stepKeepEnded := by
  rintro ⟨hkept, -⟩
  have hx : find? task (stateAt stepKeepEnded defaultLimits
      (alone stepKeepEnded defaultLimits keepEndedRun) 1).entries =
      some (newEntry defaultLimits 1000 121000 (deliver task)) := by decide
  have hgone := (hkept defaultLimits _ keepEndedClose task _ hx).2 (by decide)
  revert hgone
  decide

/-- The control: at the same Close the copy removes the entry, where the fault keeps it. -/
theorem keep_ended_valid :
    find? task (stepTable defaultLimits
      (stateAt stepTable defaultLimits (alone stepTable defaultLimits keepEndedRun) 1)
      keepEndedClose).1.entries = none ∧
    (find? task (stepKeepEnded defaultLimits
      (stateAt stepKeepEnded defaultLimits (alone stepKeepEnded defaultLimits keepEndedRun) 1)
      keepEndedClose).1.entries).isSome = true := by
  decide

/-- info: 'Daemon.Faults.keep_ended_breaks_obligation_kept' depends on axioms: [propext] -/
#guard_msgs in #print axioms keep_ended_breaks_obligation_kept
/-- info: 'Daemon.Faults.keep_ended_valid' depends on axioms: [propext] -/
#guard_msgs in #print axioms keep_ended_valid

end Daemon.Faults
