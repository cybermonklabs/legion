import Cores.Daemon.TableSpec

/-!
Reachable sequences of the obligation table under `defaultLimits`, each evaluated by `decide`: one
reaches every point and the owner check, one is a wait its core ends at its work point, one ends
entries by withdrawal and by a work outcome beside a replayed Open, a refused Open, two events the
table does not take, a refused Close of an episode never opened and a late Close, and one runs past
the runner allowance, where `deadline_met`'s conclusion fails. For `outage_item_holds`: an item
whose last entry leaves ends with `outage_end`, and the next join opens a new item; an event the
table does not take keeps an entry in its item. For `obligation_kept`: a Close by each work outcome
of each kind a core opens ends its entry, and a notice ends by a withdrawal. For
`deadline_met_int64`: an ask past its bound has an empty allowance window. The planted faults reuse
these events.
-/

namespace Daemon.Witness

open Core

def architect : String := "LEG-1/architect"
def task : ID := ⟨"step", "LEG-7", 3⟩
def other : ID := ⟨"step", "LEG-7", 4⟩
def wait : ID := ⟨"wait", "w1", 1⟩

/-- The Open of `id`, a deliver obligation of the architect. -/
def deliver (id : ID) : Core.Open := ⟨id.kind, id.subject, id.episode, architect, DeliverBound, 0⟩

/-- An event of the word of the runner's restart, which the table does not take
(`table.go:33-34`). -/
def restartWord (at_ : Time) : TableEvent := { kind := "restart", at_ := at_ }

/-- An event of the word of a carried notice, which the table does not take (`table.go:27-30`: no
event carries a notice in this slice). -/
def carriedWord (at_ : Time) (ref : ID) : TableEvent :=
  { kind := "notice_carried", at_ := at_, ref := ref }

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

/-- `other`'s owner is told, and the two words the table does not take leave it held; its Close at
a work outcome then ends it. -/
def endings : List TableEvent :=
  [openEvent 1000 (deliver task), openEvent 2000 (deliver task),
   mootEvent 3000 ⟨"step", "LEG-7", 3, "the reviewer answered"⟩,
   mootEvent 4000 ⟨"step", "LEG-7", 3, "backlog"⟩,
   openEvent 5000 ⟨"wait", "w2", 1, architect, "", 0⟩,
   openEvent 6000 (deliver other), pointEvent 126000 other pointWork,
   ownerCheckEvent 126000 other, carriedWord 130000 other, restartWord 140000,
   closeEvent 145000 ⟨"step", "LEG-7", 4, "delivered"⟩,
   closeEvent 150000 ⟨"step", "LEG-7", 5, "delivered"⟩,
   closeEvent 160000 ⟨"step", "LEG-7", 3, "delivered"⟩]

theorem endings_reached :
    (List.range endings.length).map
        (fun i => (effectsAt stepTable defaultLimits endings i).map (·.kind)) =
      [["ask_point", "ask_point", "ask_point"], [], ["refuse_moot"], [], ["refuse_open"],
       ["ask_point", "ask_point", "ask_point"], ["work_point"], ["owner_notice"], [], [], [],
       ["refuse_end"], []] ∧
    stateAt stepTable defaultLimits endings 10 = stateAt stepTable defaultLimits endings 8 ∧
    (stateAt stepTable defaultLimits endings 10).entries.map (·.id) = [other] ∧
    (stateAt stepTable defaultLimits endings 13).entries = [] ∧
    (stateAt stepTable defaultLimits endings 13).highest = [⟨"step", "LEG-7", 4⟩] := by
  decide

/-- Past the allowance: the runner is down from before the outage point to past the deadline, and
its outage point event comes r + 1 after the deadline, so up to that event, the deadline included,
the entry has no outcome and no outage item, which `deadline_met` excludes for a runner that keeps
its allowance. -/
def pastAllowance : List TableEvent :=
  [openEvent 1000 (deliver task), pointEvent 3901001 task pointOutage]

theorem pastAllowance_breaks_deadline :
    (find? task (stateAt stepTable defaultLimits pastAllowance 1).entries).map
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

/-- Item 1 opens at `task`'s outage point; `task`'s Close then leaves no entry in it, which ends
item 1 with `outage_end`; `other`'s outage point after that opens item 2. -/
def itemThenNew : List TableEvent :=
  [openEvent 1000 (deliver task), openEvent 2000 (deliver other),
   pointEvent 3881000 task pointOutage, closeEvent 3881001 ⟨"step", "LEG-7", 3, "delivered"⟩,
   pointEvent 3882000 other pointOutage]

theorem itemThenNew_reached :
    (List.range itemThenNew.length).map
        (fun i => (effectsAt stepTable defaultLimits itemThenNew i).map (fun f => (f.kind, f.item))) =
      [[("ask_point", 0), ("ask_point", 0), ("ask_point", 0)],
       [("ask_point", 0), ("ask_point", 0), ("ask_point", 0)],
       [("outage_join", 1)], [("outage_end", 1)], [("outage_join", 2)]] ∧
    (stateAt stepTable defaultLimits itemThenNew 4).outage = 0 ∧
    (stateAt stepTable defaultLimits itemThenNew 5).outage = 2 ∧
    (stateAt stepTable defaultLimits itemThenNew 5).lastOutage = 2 ∧
    (find? other (stateAt stepTable defaultLimits itemThenNew 5).entries).map (·.outage) =
      some 2 := by
  decide

/-- An entry joins item 1 at its outage point, then an event of the restart's word comes, which the
table does not take. -/
def restartInItem : List TableEvent :=
  [openEvent 1000 (deliver task), pointEvent 3881000 task pointOutage, restartWord 3881500]

theorem restartInItem_kept :
    effectsAt stepTable defaultLimits restartInItem 2 = [] ∧
    stateAt stepTable defaultLimits restartInItem 3 = stateAt stepTable defaultLimits restartInItem 2 ∧
    (find? task (stateAt stepTable defaultLimits restartInItem 3).entries).map (·.outage) =
      some 1 ∧
    (stateAt stepTable defaultLimits restartInItem 3).outage = 1 := by
  decide

/-- One obligation of each kind a core opens, a notice among them, each opened at 1000; a wait
names its wake at 50000. -/
def eachKindOpens : List TableEvent :=
  [openEvent 1000 ⟨"step", "s1", 1, architect, DeliverBound, 0⟩,
   openEvent 1000 ⟨"step", "s2", 1, architect, DeliverBound, 0⟩,
   openEvent 1000 ⟨"start", "a1", 1, architect, StartBound, 0⟩,
   openEvent 1000 ⟨"wait", "w1", 1, architect, "", 50000⟩,
   openEvent 1000 ⟨"wait", "w2", 1, architect, "", 50000⟩,
   openEvent 1000 ⟨"wait", "w3", 1, architect, "", 50000⟩,
   openEvent 1000 ⟨"wait", "w4", 1, architect, "", 50000⟩,
   openEvent 1000 ⟨"deliver", "d1", 1, architect, DeliverBound, 0⟩,
   openEvent 1000 ⟨"notice", "n1", 1, architect, NoticeBound, 0⟩]

/-- A Close by each of R7's work outcomes of each opened kind (`R7Outcome`). -/
def eachKindCloses : List Core.Close :=
  [⟨"step", "s1", 1, "delivered"⟩, ⟨"step", "s2", 1, "advanced"⟩, ⟨"start", "a1", 1, "started"⟩,
   ⟨"wait", "w1", 1, "woken"⟩, ⟨"wait", "w2", 1, "task"⟩, ⟨"wait", "w3", 1, "news"⟩,
   ⟨"wait", "w4", 1, "new_wait"⟩, ⟨"deliver", "d1", 1, "started"⟩]

/-- The opens, each Close at 2000, then a Close of the notice, which has no work outcome, and its
withdrawal. -/
def eachKindEnds : List TableEvent :=
  eachKindOpens ++ eachKindCloses.map (closeEvent 2000) ++
    [closeEvent 2000 ⟨"notice", "n1", 1, "carried"⟩, mootEvent 2000 ⟨"notice", "n1", 1, "run_end"⟩]

theorem eachKind_closed :
    (∀ c ∈ eachKindCloses, OpenedKind c.kind ∧ R7Outcome c.kind c.outcome) ∧
    (stateAt stepTable defaultLimits eachKindEnds 9).entries.length = 9 ∧
    (List.range eachKindCloses.length).all (fun i =>
      (find? (closeID (eachKindCloses.getD i default))
          (stateAt stepTable defaultLimits eachKindEnds (9 + i)).entries).isSome &&
        (find? (closeID (eachKindCloses.getD i default))
          (stateAt stepTable defaultLimits eachKindEnds (10 + i)).entries).isNone &&
        effectsAt stepTable defaultLimits eachKindEnds (9 + i) == []) = true ∧
    (effectsAt stepTable defaultLimits eachKindEnds 17).map (·.kind) = ["refuse_close"] ∧
    (stateAt stepTable defaultLimits eachKindEnds 18).entries.map (·.id) = [⟨"notice", "n1", 1⟩] ∧
    (stateAt stepTable defaultLimits eachKindEnds 19).entries = [] := by
  decide

/-- A deliver obligation whose worker-named `until` puts its points within r of the largest
`Int64` (the acceptance's `PriorItemsPort.nearMax`). -/
def nearMax : List TableEvent :=
  [openEvent 1000 ⟨task.kind, task.subject, task.episode, architect, DeliverBound,
    9223372036851010807⟩]

def wrappedAsk : TableEffect :=
  { id := 3, kind := "ask_point", ref := task, point := pointOutage, at_ := 9223372036854770807 }

/-- The bound `deadline_met_int64` names is needed: this ask's outage point plus r passes the
largest `Int64`, and its `Int64` allowance window holds no time, so `DeadlineMet` says nothing of
its entry. -/
theorem wrapped_ask_outside_bound :
    wrappedAsk ∈ effectsAt stepTable defaultLimits nearMax 0 ∧
    Int64.maxValue.toInt < wrappedAsk.at_.toInt + defaultLimits.runner.toInt ∧
    wrappedAsk.at_ + defaultLimits.runner < wrappedAsk.at_ := by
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
/-- info: 'Daemon.Witness.itemThenNew_reached' depends on axioms: [propext] -/
#guard_msgs in #print axioms itemThenNew_reached
/-- info: 'Daemon.Witness.restartInItem_kept' depends on axioms: [propext] -/
#guard_msgs in #print axioms restartInItem_kept
/-- info: 'Daemon.Witness.eachKind_closed' depends on axioms: [propext] -/
#guard_msgs in #print axioms eachKind_closed
/-- info: 'Daemon.Witness.wrapped_ask_outside_bound' depends on axioms: [propext] -/
#guard_msgs in #print axioms wrapped_ask_outside_bound

end Daemon.Witness
