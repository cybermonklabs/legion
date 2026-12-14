import Cores.Daemon.TableSpec

/-!
Reachable sequences of the obligation table under `defaultLimits`, each evaluated by `decide`: one
reaches every point and the owner check, one is a wait its core ends at its work point, one ends
entries by withdrawal and by a carried notice beside a replayed Open, a refused Open, a restart, a
refused Close of an episode never opened and a late Close, and one runs past the runner allowance,
where `deadline_met`'s conclusion fails. The planted faults reuse these events.
-/

namespace Daemon.Witness

open Core

def architect : String := "LEG-1/architect"
def task : ID := ⟨"step", "LEG-7", 3⟩
def other : ID := ⟨"step", "LEG-7", 4⟩
def wait : ID := ⟨"wait", "w1", 1⟩

/-- The Open of `id`, a deliver obligation of the architect. -/
def deliver (id : ID) : Core.Open := ⟨id.kind, id.subject, id.episode, architect, DeliverBound, 0⟩

/-! Under `defaultLimits` an obligation of `task` opened at 1000 has its work point at 121000, its
controller point at 2001000, its outage point at 3881000 and its deadline at 3891000. -/

def everyPoint : List TableEvent :=
  [openEvent 1000 (deliver task), pointEvent 121000 task pointWork, ownerCheckEvent 121000 task,
   pointEvent 2001000 task pointController, pointEvent 3881000 task pointOutage,
   closeEvent 3881001 ⟨"step", "LEG-7", 3, "delivered"⟩]

theorem everyPoint_reached :
    (List.range everyPoint.length).map
        (fun i => (effectsAt stepTable defaultLimits everyPoint i).map (·.kind)) =
      [["ask_point", "ask_point", "ask_point"], ["work_point"], ["owner_notice"],
       ["controller_notice"], ["outage_join"], ["outage_end"]] ∧
    (find? task (stateAt stepTable defaultLimits everyPoint 5).entries).map
        (fun x => (x.workDue, x.ownerTold, x.controllerTold, x.outage)) =
      some (true, true, true, 1) ∧
    find? task (stateAt stepTable defaultLimits everyPoint 6).entries = none ∧
    (stateAt stepTable defaultLimits everyPoint 6).outage = 0 ∧
    (stateAt stepTable defaultLimits everyPoint 6).highest = [⟨"step", "LEG-7", 3⟩] := by
  decide

/-- A declared wait whose worker named its wake for 50000: its core closes it at its work point,
so the owner check after that tells no one. -/
def wakeAtWorkPoint : List TableEvent :=
  [openEvent 1000 ⟨wait.kind, wait.subject, wait.episode, architect, "", 50000⟩,
   pointEvent 50000 wait pointWork, closeEvent 50000 ⟨"wait", "w1", 1, Core.Woken⟩,
   ownerCheckEvent 50000 wait]

theorem wakeAtWorkPoint_tells_no_one :
    (List.range wakeAtWorkPoint.length).map
        (fun i => (effectsAt stepTable defaultLimits wakeAtWorkPoint i).map (·.kind)) =
      [["ask_point", "ask_point", "ask_point"], ["work_point"], [], []] ∧
    (find? wait (stateAt stepTable defaultLimits wakeAtWorkPoint 1).entries).map (·.workPoint) =
      some 50000 := by
  decide

def endings : List TableEvent :=
  [openEvent 1000 (deliver task), openEvent 2000 (deliver task),
   mootEvent 3000 ⟨"step", "LEG-7", 3, "the reviewer answered"⟩,
   mootEvent 4000 ⟨"step", "LEG-7", 3, "backlog"⟩,
   openEvent 5000 ⟨"wait", "w2", 1, architect, "", 0⟩,
   openEvent 6000 (deliver other), pointEvent 126000 other pointWork,
   ownerCheckEvent 126000 other, noticeCarriedEvent 130000 other, restartEvent 140000,
   closeEvent 150000 ⟨"step", "LEG-7", 5, "delivered"⟩,
   closeEvent 160000 ⟨"step", "LEG-7", 3, "delivered"⟩]

theorem endings_reached :
    (List.range endings.length).map
        (fun i => (effectsAt stepTable defaultLimits endings i).map (·.kind)) =
      [["ask_point", "ask_point", "ask_point"], [], ["refuse_moot"], [], ["refuse_open"],
       ["ask_point", "ask_point", "ask_point"], ["work_point"], ["owner_notice"], [], [],
       ["refuse_end"], []] ∧
    (stateAt stepTable defaultLimits endings 12).entries = [] ∧
    (stateAt stepTable defaultLimits endings 12).highest = [⟨"step", "LEG-7", 4⟩] := by
  decide

/-- Past the allowance: the outage point event comes r + 1 after the deadline, so at the deadline
(a restart at 3891000) the entry has no outcome and no outage item, which `deadline_met` excludes
for a runner that keeps its allowance. -/
def pastAllowance : List TableEvent :=
  [openEvent 1000 (deliver task), restartEvent 3891000, pointEvent 3901001 task pointOutage]

theorem pastAllowance_breaks_deadline :
    (find? task (stateAt stepTable defaultLimits pastAllowance 2).entries).map
        (fun x => (x.deadline, x.outage)) = some (3891000, 0) ∧
    (3881000 : Time) + defaultLimits.runner < 3901001 := by
  decide

/-- The outage item count at the last `Int64`: the next item is the least `Int64`, as Go's `int64`
wraps, and it is not 0, so it names an item. -/
def wrapStart : Table := { Table.empty with lastOutage := 9223372036854775807 }

def wrapRun : List TableEvent := [openEvent 1000 (deliver task), pointEvent 3881000 task pointOutage]

theorem outageWrap_reached :
    (runOf stepTable defaultLimits wrapStart wrapRun).outage = 9223372036854775807 + 1 ∧
    (runOf stepTable defaultLimits wrapStart wrapRun).lastOutage = 9223372036854775807 + 1 ∧
    (9223372036854775807 + 1 : Int64) ≠ 0 ∧ (9223372036854775807 + 1 : Int64) < 0 := by
  decide

/-- info: 'Daemon.Witness.everyPoint_reached' depends on axioms: [propext] -/
#guard_msgs in #print axioms everyPoint_reached
/-- info: 'Daemon.Witness.wakeAtWorkPoint_tells_no_one' depends on axioms: [propext] -/
#guard_msgs in #print axioms wakeAtWorkPoint_tells_no_one
/-- info: 'Daemon.Witness.endings_reached' depends on axioms: [propext] -/
#guard_msgs in #print axioms endings_reached
/-- info: 'Daemon.Witness.pastAllowance_breaks_deadline' depends on axioms: [propext] -/
#guard_msgs in #print axioms pastAllowance_breaks_deadline

/-- info: 'Daemon.Witness.outageWrap_reached' depends on axioms: [propext] -/
#guard_msgs in #print axioms outageWrap_reached

end Daemon.Witness
