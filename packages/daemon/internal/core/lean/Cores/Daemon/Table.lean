import Cores.Core

/-!
The exact copy of the obligation table of `internal/core/daemon/table.go`: `Limits`, `Entry`,
`Highest`, `Table`, `TableEvent`, `TableEffect` and `StepTable`, field for field and rule for rule,
with the same `Int64` arithmetic, the same list order and the same string words. Each definition is
structurally recursive, so `decide` evaluates a concrete sequence.
-/

namespace Daemon

open Core

structure Limits where
  runner : Time
  turn : Time
  start : Time
  workStart : Time
  workDeliver : Time
  workNotice : Time
deriving DecidableEq, Repr, Inhabited

def defaultLimits : Limits :=
  { runner := 10000, turn := 60000, start := 3600000,
    workStart := 900000, workDeliver := 120000, workNotice := 900000 }

/-- `Limits.Work`: the work limit of `b`, and whether a core names `b`. -/
def Limits.work (l : Limits) (b : Bound) : Time × Bool :=
  if b = StartBound then (l.workStart, true)
  else if b = DeliverBound then (l.workDeliver, true)
  else if b = NoticeBound then (l.workNotice, true)
  else (0, false)

def Limits.budget (l : Limits) : Time := l.start + 2 * l.turn + 5 * l.runner

structure ID where
  kind : String
  subject : String
  episode : Int64
deriving DecidableEq, Repr, Inhabited

def noticeKind : String := "notice"

/-- `withdrawing`: whether a Moot's By is one of the shared leaf's withdrawals (`core.Withdrawal`). -/
def withdrawing (by_ : Withdrawal) : Bool :=
  by_ = TaskStopped || by_ = EntrySuperseded || by_ = TaskWithdrawn || by_ = NoLongerWanted ||
    by_ = Backlog || by_ = ProjectPause || by_ = RunEnd || by_ = NothingToTell

structure Entry where
  id : ID
  owner : String
  created : Time
  workPoint : Time
  controllerPoint : Time
  outagePoint : Time
  deadline : Time
  workDue : Bool
  ownerTold : Bool
  controllerTold : Bool
  outage : Int64
deriving DecidableEq, Repr, Inhabited

structure Highest where
  kind : String
  subject : String
  episode : Int64
deriving DecidableEq, Repr, Inhabited

structure Table where
  entries : List Entry
  highest : List Highest
  outage : Int64
  lastOutage : Int64
  lastEffect : EffectID
deriving DecidableEq, Repr, Inhabited

def Table.empty : Table :=
  { entries := [], highest := [], outage := 0, lastOutage := 0, lastEffect := 0 }

def pointWork : String := "work"
def pointController : String := "controller"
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
def noticeCarriedEvent (at_ : Time) (ref : ID) : TableEvent :=
  { kind := "notice_carried", at_ := at_, ref := ref }
def ownerCheckEvent (at_ : Time) (ref : ID) : TableEvent :=
  { kind := "owner_check", at_ := at_, ref := ref }
def restartEvent (at_ : Time) : TableEvent := { kind := "restart", at_ := at_ }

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

/-- Whether an entry is in outage item `item`. -/
def anyIn (item : Int64) : List Entry → Bool
  | [] => false
  | e :: es => e.outage = item || anyIn item es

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

def emit (t : Table) (effs : List TableEffect) (a : TableEffect) : Table × List TableEffect :=
  ({ t with lastEffect := t.lastEffect + 1 }, effs ++ [{ a with id := t.lastEffect + 1 }])

def openID (o : Core.Open) : ID := ⟨o.kind, o.subject, o.episode⟩

/-- The entry an Open of work point `work` makes at `at_`. -/
def newEntry (l : Limits) (at_ work : Time) (o : Core.Open) : Entry :=
  let deadline := work + l.budget
  { id := openID o, owner := o.owner, created := at_,
    workPoint := work,
    controllerPoint := deadline - (l.start / 2 + l.turn + 3 * l.runner),
    outagePoint := deadline - l.runner,
    deadline := deadline,
    workDue := false, ownerTold := false, controllerTold := false, outage := 0 }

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
        { kind := "ask_point", ref := e.id, point := pointController, at_ := e.controllerPoint }
      emit r.1 r.2 { kind := "ask_point", ref := e.id, point := pointOutage, at_ := e.outagePoint }
  else (t, [])

/-- `prune`: removes `id`'s entries; where that leaves no entry in the open outage item, the item
ends. -/
def prune (t : Table) (id : ID) : Table × List TableEffect :=
  let t := { t with entries := removeAll id t.entries }
  if t.outage = 0 ∨ anyIn t.outage t.entries = true then (t, [])
  else
    let r := emit t [] { kind := "outage_end", item := t.outage }
    ({ r.1 with outage := 0 }, r.2)

/-- A Close or Moot of `id` with no entry: late at or below its Highest, refused above it. -/
def stepUnheld (t : Table) (id : ID) : Table × List TableEffect :=
  if above t.highest id then emit t [] { kind := "refuse_end", ref := id } else (t, [])

def closeID (c : Core.Close) : ID := ⟨c.kind, c.subject, c.episode⟩
def mootID (m : Core.Moot) : ID := ⟨m.kind, m.subject, m.episode⟩

def stepClose (t : Table) (c : Core.Close) : Table × List TableEffect :=
  if validOutcome c.kind c.outcome = false then emit t [] { kind := "refuse_close", ref := closeID c }
  else
    match find? (closeID c) t.entries with
    | some _ => prune t (closeID c)
    | none => stepUnheld t (closeID c)

/-- A Moot by no withdrawing event is refused and changes nothing; one by a withdrawing event ends
its entry, or with none is late or refused as a Close is. -/
def stepMoot (t : Table) (m : Core.Moot) : Table × List TableEffect :=
  if withdrawing m.by_ then
    match find? (mootID m) t.entries with
    | some _ => prune t (mootID m)
    | none => stepUnheld t (mootID m)
  else emit t [] { kind := "refuse_moot", ref := mootID m }

def stepCarried (t : Table) (id : ID) : Table × List TableEffect :=
  match find? id t.entries with
  | some e => if id.kind = noticeKind || e.ownerTold || e.controllerTold then prune t id else (t, [])
  | none => (t, [])

/-- The outage item a joining entry takes: the open one, else the next, never 0. -/
def nextOutage (t : Table) : Table :=
  if t.outage = 0 then
    let n := if t.lastOutage + 1 = 0 then 1 else t.lastOutage + 1
    { t with lastOutage := n, outage := n }
  else t

def stepPoint (t : Table) (at_ : Time) (id : ID) (p : String) : Table × List TableEffect :=
  match find? id t.entries with
  | some e =>
    if p = pointWork ∧ at_ ≥ e.workPoint ∧ e.workDue = false then
      emit { t with entries := put id { e with workDue := true } t.entries } []
        { kind := "work_point", ref := id }
    else if p = pointController ∧ at_ ≥ e.controllerPoint ∧ e.controllerTold = false then
      emit { t with entries := put id { e with controllerTold := true } t.entries } []
        { kind := "controller_notice", ref := id }
    else if p = pointOutage ∧ at_ ≥ e.outagePoint ∧ e.outage = 0 then
      let t := nextOutage t
      emit { t with entries := put id { e with outage := t.outage } t.entries } []
        { kind := "outage_join", ref := id, item := t.outage }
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
  else if e.kind = "notice_carried" then stepCarried t e.ref
  else if e.kind = "point" then stepPoint t e.at_ e.ref e.point
  else if e.kind = "owner_check" then stepOwnerCheck t e.ref
  else (t, [])

end Daemon
