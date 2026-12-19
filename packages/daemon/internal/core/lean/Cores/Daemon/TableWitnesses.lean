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

Each of these runs is one issue's alone in its project (`alone`): each event beside the outage row
the step before it wrote, so the open item is `Table.outage.item` and the last item opened
`Table.outage.lastItem`. One run is a project's (`projectStateAt`, routed by `issueOf`): two issues'
obligations join one item, which ends only when the second of them ends.
-/

namespace Daemon.Witness

open Core

/-- The run of one issue alone in its project from table `t`: each event of `evs` beside the outage
row the step before it wrote, `t.outage` for the first. -/
def aloneFrom (step : StepFn) (l : Limits) : Table → List TableEvent → List (OutageRow × TableEvent)
  | _, [] => []
  | t, e :: es => (t.outage, e) :: aloneFrom step l (step l t e).1 es

/-- The run of one issue alone in its project, from the empty table: each event of `evs` beside the
outage row the step before it wrote, so `runOf` over it is the run of the table before the split per
issue. -/
def alone (step : StepFn) (l : Limits) (evs : List TableEvent) : List (OutageRow × TableEvent) :=
  aloneFrom step l Table.empty evs

/-- Go's `obligationIssue`, the route of a project's run: the text of the subject before its first
`/`, the whole subject where it has none. `decide` evaluates it on literals
(`twoIssuesOneItem_reached`). -/
def issueOf (id : ID) : String :=
  String.ofList (id.subject.toList.takeWhile (· != '/'))

def architect : String := "LEG-1/architect"
def task : ID := ⟨"step", "LEG-7", 3⟩
def other : ID := ⟨"step", "LEG-7", 4⟩
def held : ID := ⟨"start", "a1", 1⟩

/-- The Open of `id` under the deliver bound, owed by the architect. -/
def deliver (id : ID) : Core.Open := ⟨id.kind, id.subject, id.episode, architect, DeliverBound, 0⟩

/-- An event of the word of the runner's restart, which the table does not take
(`table.go:33-34`). -/
def restartWord (at_ : Time) : TableEvent := { kind := "restart", at_ := at_ }

/-- An event of the word of a carried notice, which the table does not take (`table.go:27-30`: no
event carries a notice in this slice). -/
def carriedWord (at_ : Time) (ref : ID) : TableEvent :=
  { kind := "notice_carried", at_ := at_, ref := ref }

/-! Under `defaultLimits` an obligation of `task` opened at 1000 has its work point at 121000, its
alert point at 2001000, its outage point at 2011000 and its deadline at 2021000. -/

def everyPoint : List TableEvent :=
  [openEvent 1000 (deliver task), pointEvent 121000 task pointWork, ownerCheckEvent 121000 task,
   pointEvent 2001000 task pointAlert, pointEvent 2011000 task pointOutage,
   closeEvent 2011001 ⟨"step", "LEG-7", 3, "delivered"⟩]

theorem everyPoint_reached :
    (List.range everyPoint.length).map
        (fun i => (effectsAt stepTable defaultLimits (alone stepTable defaultLimits everyPoint)
          i).map (·.kind)) =
      [["ask_point", "ask_point", "ask_point"], ["work_point"], ["owner_notice"],
       ["issue_alert"], ["outage_join"], ["outage_end"]] ∧
    (find? task (stateAt stepTable defaultLimits (alone stepTable defaultLimits everyPoint)
        5).entries).map (fun x => (x.workDue, x.ownerTold, x.alerted, x.outage)) =
      some (true, true, true, 1) ∧
    find? task (stateAt stepTable defaultLimits (alone stepTable defaultLimits everyPoint)
      6).entries = none ∧
    (stateAt stepTable defaultLimits (alone stepTable defaultLimits everyPoint) 6).outage.item = 0 ∧
    (stateAt stepTable defaultLimits (alone stepTable defaultLimits everyPoint) 6).highest =
      [⟨"step", "LEG-7", 3⟩] := by
  decide

/-- An entry whose Open names its own end, 50000 (`core.Open`'s `Until`), closed at its work point:
the owner check after that tells no one. -/
def wakeAtWorkPoint : List TableEvent :=
  [openEvent 1000 ⟨held.kind, held.subject, held.episode, architect, "", 50000⟩,
   pointEvent 50000 held pointWork, closeEvent 50000 ⟨"start", "a1", 1, Core.Started⟩,
   ownerCheckEvent 50000 held]

theorem wakeAtWorkPoint_tells_no_one :
    (List.range wakeAtWorkPoint.length).map
        (fun i => (effectsAt stepTable defaultLimits (alone stepTable defaultLimits wakeAtWorkPoint)
          i).map (·.kind)) =
      [["ask_point", "ask_point", "ask_point"], ["work_point"], [], []] ∧
    (find? held (stateAt stepTable defaultLimits (alone stepTable defaultLimits wakeAtWorkPoint)
      1).entries).map (·.workPoint) = some 50000 := by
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
        (fun i => (effectsAt stepTable defaultLimits (alone stepTable defaultLimits endings)
          i).map (·.kind)) =
      [["ask_point", "ask_point", "ask_point"], [], ["refuse_moot"], [], ["refuse_open"],
       ["ask_point", "ask_point", "ask_point"], ["work_point"], ["owner_notice"], [], [], [],
       ["refuse_end"], []] ∧
    stateAt stepTable defaultLimits (alone stepTable defaultLimits endings) 10 =
      stateAt stepTable defaultLimits (alone stepTable defaultLimits endings) 8 ∧
    (stateAt stepTable defaultLimits (alone stepTable defaultLimits endings) 10).entries.map
      (·.id) = [other] ∧
    (stateAt stepTable defaultLimits (alone stepTable defaultLimits endings) 13).entries = [] ∧
    (stateAt stepTable defaultLimits (alone stepTable defaultLimits endings) 13).highest =
      [⟨"step", "LEG-7", 4⟩] := by
  decide

/-- Past the allowance: the runner is down from before the outage point to past the deadline, and
its outage point event comes r + 1 after the deadline, so up to that event, the deadline included,
the entry has no outcome and no outage item, which `deadline_met` excludes for a runner that keeps
its allowance. -/
def pastAllowance : List TableEvent :=
  [openEvent 1000 (deliver task), pointEvent 2031001 task pointOutage]

theorem pastAllowance_breaks_deadline :
    (find? task (stateAt stepTable defaultLimits (alone stepTable defaultLimits pastAllowance)
        1).entries).map (fun x => (x.deadline, x.outage)) = some (2021000, 0) ∧
    (2011000 : Time) + defaultLimits.runner < 2031001 := by
  decide

/-- The outage item count at the last `Int64`: the next item is the least `Int64`, as Go's `int64`
wraps, and it is not 0, so it names an item. -/
def wrapStart : Table :=
  { Table.empty with outage := { OutageRow.empty with lastItem := 9223372036854775807 } }

def wrapRun : List TableEvent := [openEvent 1000 (deliver task), pointEvent 2011000 task pointOutage]

theorem outageWrap_reached :
    (runOf stepTable defaultLimits wrapStart
        (aloneFrom stepTable defaultLimits wrapStart wrapRun)).outage.item =
      9223372036854775807 + 1 ∧
    (runOf stepTable defaultLimits wrapStart
        (aloneFrom stepTable defaultLimits wrapStart wrapRun)).outage.lastItem =
      9223372036854775807 + 1 ∧
    (9223372036854775807 + 1 : Int64) ≠ 0 ∧ (9223372036854775807 + 1 : Int64) < 0 := by
  decide

/-- Item 1 opens at `task`'s outage point; `task`'s Close then leaves no entry in it, which ends
item 1 with `outage_end`; `other`'s outage point after that opens item 2. -/
def itemThenNew : List TableEvent :=
  [openEvent 1000 (deliver task), openEvent 2000 (deliver other),
   pointEvent 2011000 task pointOutage, closeEvent 2011001 ⟨"step", "LEG-7", 3, "delivered"⟩,
   pointEvent 2012000 other pointOutage]

theorem itemThenNew_reached :
    (List.range itemThenNew.length).map
        (fun i => (effectsAt stepTable defaultLimits (alone stepTable defaultLimits itemThenNew)
          i).map (fun f => (f.kind, f.item))) =
      [[("ask_point", 0), ("ask_point", 0), ("ask_point", 0)],
       [("ask_point", 0), ("ask_point", 0), ("ask_point", 0)],
       [("outage_join", 1)], [("outage_end", 1)], [("outage_join", 2)]] ∧
    (stateAt stepTable defaultLimits (alone stepTable defaultLimits itemThenNew) 4).outage.item =
      0 ∧
    (stateAt stepTable defaultLimits (alone stepTable defaultLimits itemThenNew) 5).outage.item =
      2 ∧
    (stateAt stepTable defaultLimits (alone stepTable defaultLimits itemThenNew)
      5).outage.lastItem = 2 ∧
    (find? other (stateAt stepTable defaultLimits (alone stepTable defaultLimits itemThenNew)
      5).entries).map (·.outage) = some 2 := by
  decide

/-- An entry joins item 1 at its outage point, then an event of the restart's word comes, which the
table does not take. -/
def restartInItem : List TableEvent :=
  [openEvent 1000 (deliver task), pointEvent 2011000 task pointOutage, restartWord 2011500]

theorem restartInItem_kept :
    effectsAt stepTable defaultLimits (alone stepTable defaultLimits restartInItem) 2 = [] ∧
    stateAt stepTable defaultLimits (alone stepTable defaultLimits restartInItem) 3 =
      stateAt stepTable defaultLimits (alone stepTable defaultLimits restartInItem) 2 ∧
    (find? task (stateAt stepTable defaultLimits (alone stepTable defaultLimits restartInItem)
      3).entries).map (·.outage) = some 1 ∧
    (stateAt stepTable defaultLimits (alone stepTable defaultLimits restartInItem) 3).outage.item =
      1 := by
  decide

/-- One obligation of each kind a core opens (`OpenedKind`), and a notice, a kind no core opens at
this head, under the deliver bound, since the leaf names no notice bound; each opened at 1000. -/
def eachKindOpens : List TableEvent :=
  [openEvent 1000 ⟨"step", "s1", 1, architect, DeliverBound, 0⟩,
   openEvent 1000 ⟨"step", "s2", 1, architect, DeliverBound, 0⟩,
   openEvent 1000 ⟨"start", "a1", 1, architect, StartBound, 0⟩,
   openEvent 1000 ⟨"notice", "n1", 1, architect, DeliverBound, 0⟩]

/-- A Close by each of R7's work outcomes of each opened kind (`R7Outcome`). -/
def eachKindCloses : List Core.Close :=
  [⟨"step", "s1", 1, "delivered"⟩, ⟨"step", "s2", 1, "advanced"⟩, ⟨"start", "a1", 1, "started"⟩]

/-- The opens, each Close at 2000, then a Close of the notice, which has no work outcome, and its
withdrawal. -/
def eachKindEnds : List TableEvent :=
  eachKindOpens ++ eachKindCloses.map (closeEvent 2000) ++
    [closeEvent 2000 ⟨"notice", "n1", 1, "carried"⟩, mootEvent 2000 ⟨"notice", "n1", 1, "run_end"⟩]

theorem eachKind_closed :
    (∀ c ∈ eachKindCloses, OpenedKind c.kind ∧ R7Outcome c.kind c.outcome) ∧
    (stateAt stepTable defaultLimits (alone stepTable defaultLimits eachKindEnds)
      4).entries.length = 4 ∧
    (List.range eachKindCloses.length).all (fun i =>
      (find? (closeID (eachKindCloses.getD i default))
          (stateAt stepTable defaultLimits (alone stepTable defaultLimits eachKindEnds)
            (4 + i)).entries).isSome &&
        (find? (closeID (eachKindCloses.getD i default))
          (stateAt stepTable defaultLimits (alone stepTable defaultLimits eachKindEnds)
            (5 + i)).entries).isNone &&
        effectsAt stepTable defaultLimits (alone stepTable defaultLimits eachKindEnds) (4 + i) ==
          []) = true ∧
    (effectsAt stepTable defaultLimits (alone stepTable defaultLimits eachKindEnds) 7).map
      (·.kind) = ["refuse_close"] ∧
    (stateAt stepTable defaultLimits (alone stepTable defaultLimits eachKindEnds) 8).entries.map
      (·.id) = [⟨"notice", "n1", 1⟩] ∧
    (stateAt stepTable defaultLimits (alone stepTable defaultLimits eachKindEnds) 9).entries =
      [] := by
  decide

/-- A deliver obligation whose worker-named `until` puts its points within r of the largest
`Int64` (the acceptance's `PriorItemsPort.nearMax`, its `until` moved down by the 1,870,000 ms the
budget lost, so its outage point stays where it was). -/
def nearMax : List TableEvent :=
  [openEvent 1000 ⟨task.kind, task.subject, task.episode, architect, DeliverBound,
    9223372036852880807⟩]

def wrappedAsk : TableEffect :=
  { id := 3, kind := "ask_point", ref := task, point := pointOutage, at_ := 9223372036854770807 }

/-- The bound `deadline_met_int64` names is needed: this ask's outage point plus r passes the
largest `Int64`, and its `Int64` allowance window holds no time, so `DeadlineMet` says nothing of
its entry. -/
theorem wrapped_ask_outside_bound :
    wrappedAsk ∈ effectsAt stepTable defaultLimits (alone stepTable defaultLimits nearMax) 0 ∧
    Int64.maxValue.toInt < wrappedAsk.at_.toInt + defaultLimits.runner.toInt ∧
    wrappedAsk.at_ + defaultLimits.runner < wrappedAsk.at_ := by
  decide

/-! ## One item of two issues

Two issues of one project, `LEG-7` and `LEG-8`, each with the step obligation of its task `a`. -/

def leg7a : ID := ⟨"step", "LEG-7/a", 3⟩
def leg8a : ID := ⟨"step", "LEG-8/a", 3⟩

/-- Both obligations join item 1 at their outage points, `leg7a`'s Close leaves `leg8a` in it, and
`leg8a`'s Close ends it. -/
def twoIssuesOneItem : List TableEvent :=
  [openEvent 1000 (deliver leg7a), openEvent 2000 (deliver leg8a),
   pointEvent 2011000 leg7a pointOutage, pointEvent 2012000 leg8a pointOutage,
   closeEvent 2012001 ⟨"step", "LEG-7/a", 3, "delivered"⟩,
   closeEvent 2012002 ⟨"step", "LEG-8/a", 3, "delivered"⟩]

/-- Over the project's run routed by `issueOf`, each issue's asks take its own counter's ids 1 to 3;
the two joins of item 1 take the outage row's ids 1 and 2; `leg7a`'s Close answers nothing and
leaves item 1 open with `leg8a` its member; `leg8a`'s Close answers `outage_end` of item 1, the
outage row's id 3, and leaves no item open. -/
theorem twoIssuesOneItem_reached :
    issueOf leg7a = "LEG-7" ∧ issueOf leg8a = "LEG-8" ∧ issueOf task = "LEG-7" ∧
    (List.range twoIssuesOneItem.length).map
        (fun i => (projectEffectsAt stepTable defaultLimits issueOf twoIssuesOneItem i).map
          (fun f => (f.kind, f.item, f.id))) =
      [[("ask_point", 0, 1), ("ask_point", 0, 2), ("ask_point", 0, 3)],
       [("ask_point", 0, 1), ("ask_point", 0, 2), ("ask_point", 0, 3)],
       [("outage_join", 1, 1)], [("outage_join", 1, 2)], [], [("outage_end", 1, 3)]] ∧
    (projectStateAt stepTable defaultLimits issueOf twoIssuesOneItem 4).outage.item = 1 ∧
    (projectStateAt stepTable defaultLimits issueOf twoIssuesOneItem 4).outage.members =
      [leg7a, leg8a] ∧
    (projectStateAt stepTable defaultLimits issueOf twoIssuesOneItem 5).outage.item = 1 ∧
    (projectStateAt stepTable defaultLimits issueOf twoIssuesOneItem 5).outage.members = [leg8a] ∧
    ((projectStateAt stepTable defaultLimits issueOf twoIssuesOneItem 5).issues "LEG-7").entries =
      [] ∧
    (((projectStateAt stepTable defaultLimits issueOf twoIssuesOneItem 5).issues "LEG-8").entries.map
      fun x => (x.id, x.outage)) = [(leg8a, 1)] ∧
    (projectStateAt stepTable defaultLimits issueOf twoIssuesOneItem 6).outage.item = 0 ∧
    (projectStateAt stepTable defaultLimits issueOf twoIssuesOneItem 6).outage.members = [] ∧
    (projectStateAt stepTable defaultLimits issueOf twoIssuesOneItem 6).outage.lastEffect = 3 := by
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
/--
info: 'Daemon.Witness.twoIssuesOneItem_reached' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms twoIssuesOneItem_reached

end Daemon.Witness
