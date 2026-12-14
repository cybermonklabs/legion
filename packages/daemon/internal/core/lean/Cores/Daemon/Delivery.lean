import Cores.Daemon.Table
import Cores.Delivery.Step

/-!
The exact copy of the delivery core's place in the composed step, `internal/core/daemon/delivery.go`:
`DeliveryLimits`, `Telling`, `DeliveryState`, `DeliveryEvent`, `DeliveryEffect` and `StepDelivery`,
field for field and rule for rule, with the same list order and the same string words. The routing
calls `Delivery.step` and `stepTable` at a fixed depth and never itself, so every definition is
structurally recursive and `decide` evaluates a concrete sequence.
-/

namespace Daemon

open Core

structure DeliveryLimits where
  delivery : Delivery.Limits
  table : Limits
deriving DecidableEq, Repr, Inhabited

/-- `Telling`: a notice the composed step made to tell `ref`'s owner or the controller. -/
structure Telling where
  notice : String
  ref : ID
deriving DecidableEq, Repr, Inhabited

structure DeliveryState where
  delivery : Delivery.State
  table : Table
  tellings : List Telling
deriving DecidableEq, Repr, Inhabited

structure DeliveryEvent where
  kind : String
  delivery : Delivery.Event
  point : TableEvent
deriving DecidableEq, Repr, Inhabited

structure DeliveryEffect where
  core : String
  delivery : Delivery.Effect
  table : TableEffect
deriving DecidableEq, Repr, Inhabited

def deliveryCoreEvent (e : Delivery.Event) : DeliveryEvent :=
  { kind := "delivery", delivery := e, point := default }

def deliveryPointEvent (at_ : Time) (ref : ID) (p : String) : DeliveryEvent :=
  { kind := "point", delivery := default, point := pointEvent at_ ref p }

/-- `delivery.NewWorkPoint` -/
def deliveryWorkPoint (at_ : Time) (ref : ID) : Delivery.Event :=
  { (default : Delivery.Event) with
    kind := Delivery.EventWorkPoint, «at» := at_, workPoint := ⟨ref.kind, ref.subject, ref.episode⟩ }

/-- `delivery.NewNoticeReady` -/
def deliveryNoticeReady (at_ : Time) (n : Delivery.NoticeReady) : Delivery.Event :=
  { (default : Delivery.Event) with kind := Delivery.EventNoticeReady, «at» := at_, noticeReady := n }

def passDelivery (f : Delivery.Effect) : DeliveryEffect :=
  { core := "delivery", delivery := f, table := default }

def passTable (g : TableEffect) : DeliveryEffect :=
  { core := "table", delivery := default, table := g }

/-- The first Telling of notice `id`. -/
def findTelling (id : String) : List Telling → Option Telling
  | [] => none
  | t :: ts => if t.notice = id then some t else findTelling id ts

/-- The Tellings without the first of notice `id`. -/
def removeTelling (id : String) : List Telling → List Telling
  | [] => []
  | t :: ts => if t.notice = id then ts else t :: removeTelling id ts

/-- `routing`: the state the step writes and the effects that passed out, in order. -/
structure Routing where
  s : DeliveryState
  out : List DeliveryEffect

def Routing.pass (r : Routing) (g : TableEffect) : Routing := { r with out := r.out ++ [passTable g] }

/-- `table`: applies `e` to the table and passes each of its effects out. -/
def Routing.table (l : DeliveryLimits) (r : Routing) (e : TableEvent) : Routing :=
  let (t, out) := stepTable l.table r.s.table e
  { s := { r.s with table := t }, out := r.out ++ out.map passTable }

/-- `route`: one effect of the delivery core at the core's time `at_`. -/
def Routing.route (l : DeliveryLimits) (at_ : Time) (r : Routing) (f : Delivery.Effect) : Routing :=
  if f.kind = Delivery.EffectOpen then r.table l (openEvent at_ f.«open»)
  else if f.kind = Delivery.EffectClose then r.table l (closeEvent at_ f.close)
  else if f.kind = Delivery.EffectMoot then r.table l (mootEvent at_ f.moot)
  else if f.kind = Delivery.EffectNoticeCarried then
    match findTelling f.noticeCarried.notice r.s.tellings with
    | some t =>
      let r := { r with s := { r.s with tellings := removeTelling f.noticeCarried.notice r.s.tellings } }
      r.table l (noticeCarriedEvent at_ t.ref)
    | none => r
  else { r with out := r.out ++ [passDelivery f] }

/-- Route a carriage to the first matching notice obligation held before the step, then route the
same effect to its Telling if one exists. An unmatched carriage has no table event. -/
def Routing.routeFrom (l : DeliveryLimits) (at_ : Time) (owed : List Delivery.Owed)
    (r : Routing) (f : Delivery.Effect) : Routing :=
  let r := if f.kind = Delivery.EffectNoticeCarried then
    match owed.find? (fun o => o.kind == Delivery.KindNotice && o.subject == f.noticeCarried.notice) with
    | some o => r.table l (noticeCarriedEvent at_ ⟨o.kind, o.subject, o.episode⟩)
    | none => r
  else r
  r.route l at_ f

/-- `deliver`: applies `e` to the delivery core and routes each of its effects at the core's time,
which it answers. -/
def Routing.deliver (l : DeliveryLimits) (r : Routing) (e : Delivery.Event) : Routing × Time :=
  let (d, out) := Delivery.step l.delivery r.s.delivery e
  (out.foldl (Routing.routeFrom l d.now r.s.delivery.owed) { r with s := { r.s with delivery := d } }, d.now)

def tellID (who : String) (ref : ID) : String :=
  "tell:" ++ who ++ ":" ++ ref.kind ++ ":" ++ ref.subject ++ ":" ++ toString ref.episode

/-- `tell`: the Telling of `ref` to `who`, unless one of its notice is held, and its notice owed to
`to`. -/
def Routing.tell (l : DeliveryLimits) (at_ : Time) (r : Routing) (ref : ID) (who to : String) :
    Routing :=
  let id := tellID who ref
  let r : Routing := match findTelling id r.s.tellings with
    | some _ => r
    | none => { r with s := { r.s with tellings := r.s.tellings ++ [(⟨id, ref⟩ : Telling)] } }
  (r.deliver l (deliveryNoticeReady at_ ⟨id, to, "", who, true⟩)).1

/-- `checked`: one effect of an owner check. -/
def Routing.checked (l : DeliveryLimits) (at_ : Time) (r : Routing) (h : TableEffect) : Routing :=
  if h.kind = "owner_notice" then r.tell l at_ h.ref "owner" h.to else r.pass h

def isDeliveryKind (k : String) : Bool := k = Delivery.KindDeliver || k = Delivery.KindNotice

/-- One effect of a point event's table step. -/
def Routing.atPoint (l : DeliveryLimits) (at_ : Time) (r : Routing) (g : TableEffect) : Routing :=
  if g.kind = "work_point" then
    let r := if isDeliveryKind g.ref.kind then (r.deliver l (deliveryWorkPoint at_ g.ref)).1 else r.pass g
    let (t, checks) := stepTable l.table r.s.table (ownerCheckEvent at_ g.ref)
    checks.foldl (Routing.checked l at_) { r with s := { r.s with table := t } }
  else if g.kind = "owner_notice" then r.tell l at_ g.ref "owner" g.to
  else if g.kind = "controller_notice" then r.tell l at_ g.ref "controller" ""
  else r.pass g

/-- `StepDelivery`: applies `e` to `s` under `l`. -/
def stepDelivery (l : DeliveryLimits) (s : DeliveryState) (e : DeliveryEvent) :
    DeliveryState × List DeliveryEffect :=
  if e.kind = "delivery" then
    let (r, at_) := Routing.deliver l ⟨s, []⟩ e.delivery
    let r := if e.delivery.kind = Delivery.EventRestart then r.table l (restartEvent at_) else r
    (r.s, r.out)
  else if e.kind = "point" then
    if e.point.kind = "point" then
      let (t, out) := stepTable l.table s.table e.point
      let r := out.foldl (Routing.atPoint l e.point.at_) ⟨{ s with table := t }, []⟩
      (r.s, r.out)
    else (s, [])
  else (s, [])

/-- The state after each event of a sequence, from `s`. -/
def runDelivery (l : DeliveryLimits) (s : DeliveryState) : List DeliveryEvent → DeliveryState
  | [] => s
  | e :: es => runDelivery l (stepDelivery l s e).1 es

end Daemon
