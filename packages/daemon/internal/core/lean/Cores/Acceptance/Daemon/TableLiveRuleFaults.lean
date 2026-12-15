import Cores.Daemon.TableProofs
import Cores.Daemon.TableWitnesses
import Cores.Daemon.Faults.NoticeDischarge

/-!
# Acceptance: v-live-rule's named faults (c) and (d) against the table's registered statements

(c) "a close on a send with no turn that carries it refutes obligation_kept". The entry registers the
notice faults `closeFault` and `publishFault` against `notice_discharge` only. Both are also
rejected by `obligation_kept` itself: `close_fault_breaks_kept`, `publish_fault_breaks_kept`.

(d) "a point computed from the time of a later event refutes deadline_met". No registered fault
computes a point from a later event: `LateOutagePoint` computes it at creation, as the deadline.
`laterPoint` asks for the outage point at the work point event, from that event's runner time,
instead of at creation. With the work point event 5 ms late (inside r), the outage point event at
its asked time plus r is past the deadline, and `deadline_met` rejects it
(`later_point_breaks_deadline_met`). So the table statement rejects (d); the fault is only missing
from the entry.
-/

namespace AcceptDaemon.LiveRuleFaults

open Daemon Core Daemon.Witness Daemon.Faults

theorem close_fault_breaks_kept : ¬ Kept closeFault := by
  rintro ⟨-, -, -, hrefused, -⟩
  have := (hrefused defaultLimits (stateAt closeFault defaultLimits [noticeOpen] 1) noticeClose rfl
    (by decide)).1
  revert this
  decide

theorem publish_fault_breaks_kept : ¬ Kept publishFault := by
  rintro ⟨hkept, -⟩
  have hx : find? noticeID (stateAt publishFault defaultLimits [noticeOpen] 1).entries =
      some (newEntry defaultLimits 1000 901000 noticeOpen.open_) := by decide
  rcases (hkept defaultLimits _ publishResult noticeID _ hx).1 with ⟨x', hx', -⟩ | ⟨-, hperm⟩
  · have hgone : find? noticeID (publishFault defaultLimits
        (stateAt publishFault defaultLimits [noticeOpen] 1) publishResult).1.entries = none := by
      decide
    rw [hgone] at hx'
    cases hx'
  · simp only [PermittedEnd] at hperm
    revert hperm
    decide

/-- At creation, asks for no outage point; at the work point event, asks for it from that event's
runner time, `at + P - r`. -/
def laterPoint (l : Limits) (t : Table) (e : TableEvent) : Table × List TableEffect :=
  if e.kind = "open" then
    ((stepTable l t e).1, (stepTable l t e).2.filter fun a => !(a.kind == "ask_point" && a.point == pointOutage))
  else if e.kind = "point" ∧ e.point = pointWork ∧
      ((stepTable l t e).2.any fun a => a.kind == "work_point") = true then
    ((stepTable l t e).1, (stepTable l t e).2 ++
      [{ id := (stepTable l t e).1.lastEffect + 1, kind := "ask_point", ref := e.ref,
         point := pointOutage, at_ := e.at_ + l.budget - l.runner }])
  else stepTable l t e

/-- `task` opened at 1000 has its work point at 121000 and its deadline at 3891000. The work point
event comes 5 ms late, at 121005; the outage point is then asked for at 3881005, and its event comes
r after that, at 3891005. -/
def laterRun : List TableEvent :=
  [openEvent 1000 (deliver task), pointEvent 121005 task pointWork,
   pointEvent 3891005 task pointOutage]

/-- The work point event's own `work_point` takes identity 4, so the late request takes 5. -/
def askedLater : TableEffect :=
  { id := 5, kind := "ask_point", ref := task, point := pointOutage, at_ := 3881005 }

theorem later_point_asked :
    askedLater ∈ effectsAt laterPoint defaultLimits laterRun 1 ∧
    (find? askedLater.ref (stateAt laterPoint defaultLimits laterRun (1 + 1)).entries).map
      (·.deadline) = some 3891000 := by
  decide

theorem later_point_breaks_deadline_met : ¬ DeadlineMet laterPoint := by
  intro h
  obtain ⟨x, hx, hby, -⟩ := h defaultLimits laterRun 1 2 askedLater
    (pointEvent 3891005 task pointOutage) later_point_asked.1 rfl rfl (by decide) rfl rfl rfl rfl
    (by decide) (by decide)
  have hd := later_point_asked.2
  rw [hx] at hd
  simp only [Option.map_some, Option.some.injEq] at hd
  rw [hd] at hby
  revert hby
  decide

#print axioms close_fault_breaks_kept
#print axioms publish_fault_breaks_kept
#print axioms later_point_asked
#print axioms later_point_breaks_deadline_met

end AcceptDaemon.LiveRuleFaults
