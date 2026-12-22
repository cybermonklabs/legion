import Cores.Core

/-!
The exact copy of the obligation table of `internal/core/daemon/table.go`: `Limits`, `Entry`,
`Highest`, `OutageRow`, `Table`, `TableEvent`, `TableEffect` and `StepTable`, field for field and
rule for rule, with the same `Int64` arithmetic, the same list order and the same string words. Each
definition is structurally recursive, so `decide` evaluates a concrete sequence.

The table is one issue's (INFRA-3570 plan v155, p-tree-core, split per issue as LEGION agreed on
2026-12-19 at 03:39:44Z): its entries, its Highest rows and the counter its effects take their ids
from, beside the project's one outage row, which the step reads and writes only at an outage point
and at the end of an entry that joined an item (`TableSpec.OutageFrame`).
-/

namespace Daemon

open Core

structure Limits where
  runner : Time
  turn : Time
  start : Time
  workStart : Time
  workDeliver : Time
deriving DecidableEq, Repr, Inhabited

def defaultLimits : Limits :=
  { runner := 10000, turn := 60000, start := 3600000, workStart := 900000, workDeliver := 120000 }

/-- `Limits.Work`: the work limit of `b`, and whether a core names `b`. -/
def Limits.work (l : Limits) (b : Bound) : Time × Bool :=
  if b = StartBound then (l.workStart, true)
  else if b = DeliverBound then (l.workDeliver, true)
  else (0, false)

/-- `Limits.Budget`: the escalation budget P = s/2 + n + 4r from an obligation's work point to its
deadline. -/
def Limits.budget (l : Limits) : Time := l.start / 2 + l.turn + 4 * l.runner

structure ID where
  kind : String
  subject : String
  episode : Int64
deriving DecidableEq, Repr, Inhabited

/-- `withdrawing`: whether a Moot's By is one of the shared leaf's withdrawals (`core.Withdrawal`). -/
def withdrawing (by_ : Withdrawal) : Bool :=
  by_ = EntrySuperseded || by_ = TaskWithdrawn || by_ = NoLongerWanted || by_ = Backlog ||
    by_ = ProjectPause || by_ = RunEnd || by_ = NothingToTell

structure Entry where
  id : ID
  owner : String
  created : Time
  workPoint : Time
  alertPoint : Time
  outagePoint : Time
  deadline : Time
  workDue : Bool
  ownerTold : Bool
  alerted : Bool
  outage : Int64
deriving DecidableEq, Repr, Inhabited

structure Highest where
  kind : String
  subject : String
  episode : Int64
deriving DecidableEq, Repr, Inhabited

/-- `OutageRow`: the project's outage item. `item` is the item open now, 0 none; `lastItem` the
last item opened; `members` the identities of the open obligations, of every issue of the project,
in `item`, in the order they joined; `lastEffect` the counter `outage_join` and `outage_end` take
their ids from, which every issue's join and end share, so Dispatch's key (project, item, effect)
names one write. -/
structure OutageRow where
  item : Int64
  lastItem : Int64
  members : List ID
  lastEffect : EffectID
deriving DecidableEq, Repr, Inhabited

def OutageRow.empty : OutageRow := { item := 0, lastItem := 0, members := [], lastEffect := 0 }

/-- `Table`: one issue's open obligations in the order they opened, the Highest of each kind and
subject in the order first opened, the counter of its effects, and the project's outage row. -/
structure Table where
  entries : List Entry
  highest : List Highest
  lastEffect : EffectID
  outage : OutageRow
deriving DecidableEq, Repr, Inhabited

def Table.empty : Table :=
  { entries := [], highest := [], lastEffect := 0, outage := OutageRow.empty }

def pointWork : String := "work"
def pointAlert : String := "alert"
def pointOutage : String := "outage"

structure TableEvent where
  kind : String
  at_ : Time
  open_ : Core.Open := default
  close : Core.Close := default
  moot : Core.Moot := default
  ref : ID := default
  point : String := ""
deriving DecidableEq, Repr, Inhabited

def openEvent (at_ : Time) (o : Core.Open) : TableEvent := { kind := "open", at_ := at_, open_ := o }
def closeEvent (at_ : Time) (c : Core.Close) : TableEvent := { kind := "close", at_ := at_, close := c }
def mootEvent (at_ : Time) (m : Core.Moot) : TableEvent := { kind := "moot", at_ := at_, moot := m }
def pointEvent (at_ : Time) (ref : ID) (p : String) : TableEvent :=
  { kind := "point", at_ := at_, ref := ref, point := p }
def ownerCheckEvent (at_ : Time) (ref : ID) : TableEvent :=
  { kind := "owner_check", at_ := at_, ref := ref }

structure TableEffect where
  id : EffectID := 0
  kind : String
  ref : ID := default
  point : String := ""
  at_ : Time := 0
  to : String := ""
  item : Int64 := 0
deriving DecidableEq, Repr, Inhabited

/-- `find`: the first entry of `id`. -/
def find? (id : ID) : List Entry → Option Entry
  | [] => none
  | e :: es => if e.id = id then some e else find? id es

/-- `put`: the entries with the first entry of `id` replaced by `x`. -/
def put (id : ID) (x : Entry) : List Entry → List Entry
  | [] => []
  | e :: es => if e.id = id then x :: es else e :: put id x es

/-- The entries without those of `id`, as `slices.DeleteFunc` leaves them. -/
def removeAll (id : ID) : List Entry → List Entry
  | [] => []
  | e :: es => if e.id = id then removeAll id es else e :: removeAll id es

/-- `NeedsOutage`: whether the step of `e` on `t` may read or write the outage row: `e` is the point
event of an outage point, or `t` holds an entry in an item, whose end leaves the item. The runner
locks the outage row only where it holds. -/
def needsOutage (t : Table) (e : TableEvent) : Bool :=
  (e.kind == "point" && e.point == pointOutage) || t.entries.any (fun x => x.outage != 0)

/-- The highest episode of `k` and `s` the table opened, from the first matching row. -/
def highestOf (k s : String) : List Highest → Option Int64
  | [] => none
  | h :: hs => if h.kind = k ∧ h.subject = s then some h.episode else highestOf k s hs

/-- `raise`: the first matching row takes `ep`, or a row of `ep` is appended. -/
def setHighest (k s : String) (ep : Int64) : List Highest → List Highest
  | [] => [⟨k, s, ep⟩]
  | h :: hs =>
    if h.kind = k ∧ h.subject = s then { h with episode := ep } :: hs else h :: setHighest k s ep hs

/-- `above`: whether `id`'s episode is above the highest of its kind and subject, or none was
opened. -/
def above (hs : List Highest) (id : ID) : Bool :=
  match highestOf id.kind id.subject hs with
  | some h => decide (h < id.episode)
  | none => true

/-- `emit`: an effect of the issue takes the next id of the issue's counter. -/
def emit (t : Table) (effs : List TableEffect) (a : TableEffect) : Table × List TableEffect :=
  ({ t with lastEffect := t.lastEffect + 1 }, effs ++ [{ a with id := t.lastEffect + 1 }])

/-- `emitOutage`: `outage_join` and `outage_end` take the next id of the outage row's counter. -/
def emitOutage (t : Table) (effs : List TableEffect) (a : TableEffect) : Table × List TableEffect :=
  ({ t with outage := { t.outage with lastEffect := t.outage.lastEffect + 1 } },
    effs ++ [{ a with id := t.outage.lastEffect + 1 }])

def openID (o : Core.Open) : ID := ⟨o.kind, o.subject, o.episode⟩

/-- The entry an Open of work point `work` makes at `at_`. -/
def newEntry (l : Limits) (at_ work : Time) (o : Core.Open) : Entry :=
  let deadline := work + l.budget
  { id := openID o, owner := o.owner, created := at_,
    workPoint := work,
    alertPoint := deadline - 2 * l.runner,
    outagePoint := deadline - l.runner,
    deadline := deadline,
    workDue := false, ownerTold := false, alerted := false, outage := 0 }

def stepOpen (l : Limits) (t : Table) (at_ : Time) (o : Core.Open) : Table × List TableEffect :=
  if above t.highest (openID o) then
    let w := l.work o.workLimit
    if o.until = 0 ∧ w.2 = false then
      emit t [] { kind := "refuse_open", ref := openID o }
    else
      let e := newEntry l at_ (if o.until = 0 then at_ + w.1 else o.until) o
      let t := { t with entries := t.entries ++ [e],
                         highest := setHighest o.kind o.subject o.episode t.highest }
      let r := emit t [] { kind := "ask_point", ref := e.id, point := pointWork, at_ := e.workPoint }
      let r := emit r.1 r.2
        { kind := "ask_point", ref := e.id, point := pointAlert, at_ := e.alertPoint }
      emit r.1 r.2 { kind := "ask_point", ref := e.id, point := pointOutage, at_ := e.outagePoint }
  else (t, [])

/-- `prune`: removes `id`'s entries, `x` the first. Where `x` joined an item, `id` leaves the
item's members, and where that leaves the open item no member, the item ends. Where `x` joined no
item, the step neither reads nor writes the outage row. -/
def prune (t : Table) (id : ID) (x : Entry) : Table × List TableEffect :=
  let t := { t with entries := removeAll id t.entries }
  if x.outage = 0 then (t, [])
  else
    let t := { t with outage := { t.outage with members := t.outage.members.filter (· != id) } }
    if t.outage.item = 0 ∨ t.outage.members ≠ [] then (t, [])
    else
      let r := emitOutage t [] { kind := "outage_end", item := t.outage.item }
      ({ r.1 with outage := { r.1.outage with item := 0 } }, r.2)

/-- A Close or Moot of `id` with no entry: late at or below its Highest, refused above it. -/
def stepUnheld (t : Table) (id : ID) : Table × List TableEffect :=
  if above t.highest id then emit t [] { kind := "refuse_end", ref := id } else (t, [])

def closeID (c : Core.Close) : ID := ⟨c.kind, c.subject, c.episode⟩
def mootID (m : Core.Moot) : ID := ⟨m.kind, m.subject, m.episode⟩

def stepClose (t : Table) (c : Core.Close) : Table × List TableEffect :=
  if validOutcome c.kind c.outcome = false then emit t [] { kind := "refuse_close", ref := closeID c }
  else
    match find? (closeID c) t.entries with
    | some x => prune t (closeID c) x
    | none => stepUnheld t (closeID c)

/-- A Moot by no withdrawing event is refused and changes nothing; one by a withdrawing event ends
its entry, or with none is late or refused as a Close is. -/
def stepMoot (t : Table) (m : Core.Moot) : Table × List TableEffect :=
  if withdrawing m.by_ then
    match find? (mootID m) t.entries with
    | some x => prune t (mootID m) x
    | none => stepUnheld t (mootID m)
  else emit t [] { kind := "refuse_moot", ref := mootID m }

/-- The item a joining entry takes: the open one, else the next, never 0. -/
def nextItem (o : OutageRow) : OutageRow :=
  if o.item = 0 then
    let n := if o.lastItem + 1 = 0 then 1 else o.lastItem + 1
    { o with lastItem := n, item := n }
  else o

def stepPoint (t : Table) (at_ : Time) (id : ID) (p : String) : Table × List TableEffect :=
  match find? id t.entries with
  | some e =>
    if p = pointWork ∧ at_ ≥ e.workPoint ∧ e.workDue = false then
      emit { t with entries := put id { e with workDue := true } t.entries } []
        { kind := "work_point", ref := id }
    else if p = pointAlert ∧ at_ ≥ e.alertPoint ∧ e.alerted = false then
      emit { t with entries := put id { e with alerted := true } t.entries } []
        { kind := "issue_alert", ref := id }
    else if p = pointOutage ∧ at_ ≥ e.outagePoint ∧ e.outage = 0 then
      let o := nextItem t.outage
      emitOutage { t with entries := put id { e with outage := o.item } t.entries,
                          outage := { o with members := o.members ++ [id] } } []
        { kind := "outage_join", ref := id, item := o.item }
    else (t, [])
  | none => (t, [])

/-- `ownerCheck`: tells the owner of an entry whose work point came, once. -/
def stepOwnerCheck (t : Table) (id : ID) : Table × List TableEffect :=
  match find? id t.entries with
  | some e =>
    if e.workDue = true ∧ e.ownerTold = false then
      emit { t with entries := put id { e with ownerTold := true } t.entries } []
        { kind := "owner_notice", ref := id, to := e.owner }
    else (t, [])
  | none => (t, [])

/-- `StepTable`: applies `e` to `t` under `l`. -/
def stepTable (l : Limits) (t : Table) (e : TableEvent) : Table × List TableEffect :=
  if e.kind = "open" then stepOpen l t e.at_ e.open_
  else if e.kind = "close" then stepClose t e.close
  else if e.kind = "moot" then stepMoot t e.moot
  else if e.kind = "point" then stepPoint t e.at_ e.ref e.point
  else if e.kind = "owner_check" then stepOwnerCheck t e.ref
  else (t, [])

end Daemon
