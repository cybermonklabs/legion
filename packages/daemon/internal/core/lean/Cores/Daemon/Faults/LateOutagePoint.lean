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
for, the deadline 3891000. -/
def lateRun : List TableEvent :=
  [openEvent 1000 (deliver task), pointEvent 3901000 task pointOutage]

def askedOutage : TableEffect :=
  { id := 3, kind := "ask_point", ref := task, point := pointOutage, at_ := 3891000 }

theorem late_outage_point_breaks_deadline_met : ¬ DeadlineMet stepLateOutagePoint := by
  intro h
  obtain ⟨x, hx, hby, -⟩ := h defaultLimits lateRun 0 1 askedOutage
    (pointEvent 3901000 task pointOutage) (by decide) rfl rfl (by decide) rfl rfl rfl rfl
    (by decide) (by decide)
  have hfound : find? askedOutage.ref (stateAt stepLateOutagePoint defaultLimits lateRun (0 + 1)).entries =
      some { newEntry defaultLimits 1000 121000 (deliver task) with outagePoint := 3891000 } := by
    decide
  rw [hfound] at hx
  cases hx
  revert hby
  decide

/-- info: 'Daemon.Faults.late_outage_point_breaks_deadline_met' depends on axioms: [propext] -/
#guard_msgs in #print axioms late_outage_point_breaks_deadline_met

end Daemon.Faults
