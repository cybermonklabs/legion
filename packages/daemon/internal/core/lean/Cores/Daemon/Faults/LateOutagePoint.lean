import Cores.Daemon.TableWitnesses

/-! Planted fault: the outage point is the deadline itself, with no runner allowance r before it. -/

namespace Daemon.Faults

open Daemon.Witness

def stepLateOutagePoint (l : Limits) (t : Table) (e : TableEvent) : Table × List TableEffect :=
  let r := stepTable l t e
  if e.kind = "open" ∧ above t.highest (openID e.open_) = true then
    ({ r.1 with entries := r.1.entries.map fun x =>
        if x.id = openID e.open_ then { x with outagePoint := x.deadline } else x },
     r.2.map fun a =>
        if a.kind = "ask_point" ∧ a.point = pointOutage then { a with at_ := a.at_ + l.runner }
        else a)
  else r

/-- The runner keeps its allowance: the outage point event comes r after the point it was asked
for, the deadline 2021000. -/
def lateRun : List TableEvent :=
  [openEvent 1000 (deliver task), pointEvent 2031000 task pointOutage]

def askedOutage : TableEffect :=
  { id := 3, kind := "ask_point", ref := task, point := pointOutage, at_ := 2021000 }

theorem late_outage_point_breaks_deadline_met : ¬ DeadlineMet stepLateOutagePoint := by
  intro h
  obtain ⟨x, hx, hby, -⟩ := h defaultLimits (alone stepLateOutagePoint defaultLimits lateRun) 0 1
    askedOutage OutageRow.empty (pointEvent 2031000 task pointOutage) (by decide) rfl rfl
    (by decide) (by decide) rfl rfl rfl (by decide) (by decide)
  have hfound : find? askedOutage.ref (stateAt stepLateOutagePoint defaultLimits
      (alone stepLateOutagePoint defaultLimits lateRun) (0 + 1)).entries =
      some { newEntry defaultLimits 1000 121000 (deliver task) with outagePoint := 2021000 } := by
    decide
  rw [hfound] at hx
  cases hx
  revert hby
  decide

/-- The control: on the same Open the copy puts the entry's outage point r before its deadline
2021000, and the fault at the deadline. -/
theorem late_outage_point_control :
    (find? task (stateAt stepTable defaultLimits (alone stepTable defaultLimits lateRun)
      1).entries).map (fun x => (x.outagePoint, x.deadline)) = some (2011000, 2021000) ∧
    (find? task (stateAt stepLateOutagePoint defaultLimits
      (alone stepLateOutagePoint defaultLimits lateRun) 1).entries).map
      (fun x => (x.outagePoint, x.deadline)) = some (2021000, 2021000) := by
  decide

/-- info: 'Daemon.Faults.late_outage_point_breaks_deadline_met' depends on axioms: [propext] -/
#guard_msgs in #print axioms late_outage_point_breaks_deadline_met
/-- info: 'Daemon.Faults.late_outage_point_control' depends on axioms: [propext] -/
#guard_msgs in #print axioms late_outage_point_control

end Daemon.Faults
