import Cores.Daemon.TableWitnesses

/-! Planted fault: a carried notice leaves its entry in the table, so ended entries pile up. -/

namespace Daemon.Faults

open Daemon.Witness

def stepKeepEnded (l : Limits) (t : Table) (e : TableEvent) : Table × List TableEffect :=
  if e.kind = "notice_carried" then (t, []) else stepTable l t e

/-- The owner of `task` is told, so a carried notice of it is a permitted end. -/
def toldRun : List TableEvent :=
  [openEvent 1000 (deliver task), pointEvent 121000 task pointWork, ownerCheckEvent 121000 task]

theorem keep_ended_breaks_obligation_kept : ¬ Kept stepKeepEnded := by
  rintro ⟨hkept, -⟩
  have hx : find? task (stateAt stepKeepEnded defaultLimits toldRun 3).entries =
      some { newEntry defaultLimits 1000 121000 (deliver task) with
        workDue := true, ownerTold := true } := by decide
  have hgone := (hkept defaultLimits _ (noticeCarriedEvent 130000 task) task _ hx).2
    (by simp only [PermittedEnd]; decide)
  revert hgone
  decide

/-- info: 'Daemon.Faults.keep_ended_breaks_obligation_kept' depends on axioms: [propext] -/
#guard_msgs in #print axioms keep_ended_breaks_obligation_kept

end Daemon.Faults
