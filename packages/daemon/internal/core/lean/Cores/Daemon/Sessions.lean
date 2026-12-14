import Cores.Daemon.Delivery
import Cores.Sessions.Step

/-!
The exact copy of the sessions core's place in the composed step, `internal/core/daemon/sessions.go`:
`SessionsLimits`, `SessionsState`, `SessionsEvent`, `SessionsEffect` and `StepSessions`, field for
field and rule for rule, with the same list order and the same string words. A request of one core
to the other is routed by `Composing.route`, which recurses on the requests left (Go's `fuel`), so
every definition is structurally recursive and `decide` evaluates a concrete sequence.
-/

namespace Daemon

open Core

structure SessionsLimits where
  sessions : Sessions.Limits
  delivery : DeliveryLimits
  depth : Int64
deriving DecidableEq, Repr, Inhabited

structure SessionsState where
  sessions : Sessions.State
  delivery : DeliveryState
deriving DecidableEq, Repr, Inhabited

structure SessionsEvent where
  kind : String
  sessions : Sessions.Event
  delivery : Delivery.Event
  point : TableEvent
deriving DecidableEq, Repr, Inhabited

structure SessionsEffect where
  core : String
  sessions : Sessions.Effect
  delivery : Delivery.Effect
  table : TableEffect
deriving DecidableEq, Repr, Inhabited

def sessionsCoreEvent (e : Sessions.Event) : SessionsEvent :=
  { kind := "sessions", sessions := e, delivery := default, point := default }

def sessionsDeliveryEvent (e : Delivery.Event) : SessionsEvent :=
  { kind := "delivery", sessions := {}, delivery := e, point := default }

def sessionsPointEvent (at_ : Time) (ref : ID) (p : String) : SessionsEvent :=
  { kind := "point", sessions := {}, delivery := default, point := pointEvent at_ ref p }

/-- `sessions.NewWorkPoint` -/
def sessionsWorkPoint (at_ : Time) (ref : ID) : Sessions.Event :=
  { kind := Sessions.EventWorkPoint, «at» := at_, workPoint := ⟨ref.kind, ref.subject, ref.episode⟩ }

/-- The conversion `delivery.Facts(f)`: the same fields in the same order. -/
def deliveryFacts (f : Sessions.Facts) : Delivery.Facts :=
  ⟨f.launch, f.ready, f.sendable, f.recipient, f.blocked, f.frozen, f.controller, f.owner, f.owners,
    f.waiting, f.role⟩

/-- `toDelivery`: the delivery core's event for a request of the sessions core. -/
def toDelivery (at_ : Time) (f : Sessions.Effect) : Option Delivery.Event :=
  let e : Delivery.Event := { (default : Delivery.Event) with «at» := at_ }
  if f.kind = Sessions.EffectUp then
    some { e with kind := Delivery.EventUp, up := ⟨f.up.agent, f.up.launch, f.up.abandoned⟩ }
  else if f.kind = Sessions.EffectDown then
    some { e with kind := Delivery.EventDown,
                  down := ⟨f.down.agent, f.down.launch, f.down.cause, f.down.oom, f.down.cut⟩ }
  else if f.kind = Sessions.EffectFacts then
    some { e with kind := Delivery.EventFacts, facts := ⟨f.facts.agent, deliveryFacts f.facts.facts⟩ }
  else if f.kind = Sessions.EffectTell then
    some { e with kind := Delivery.EventNoticeReady,
                  noticeReady := ⟨f.tell.notice, f.tell.to, f.tell.issue, f.tell.cause, false⟩ }
  else if f.kind = Sessions.EffectWake then
    some { e with kind := Delivery.EventTaskReady,
                  taskReady := { (default : Delivery.TaskReady) with
                    task := f.wake.task, agent := f.wake.agent, run := f.wake.run, wait := f.wake.wait } }
  else none

/-- `toSessions`: the sessions core's event for a request of the delivery core. -/
def toSessions (at_ : Time) (f : Delivery.Effect) : Option Sessions.Event :=
  if f.kind = Delivery.EffectNeed then
    some { kind := Sessions.EventNeed, «at» := at_, need := ⟨f.need.agent, f.need.ref⟩ }
  else if f.kind = Delivery.EffectNoNeed then
    some { kind := Sessions.EventNoNeed, «at» := at_, need := ⟨f.need.agent, f.need.ref⟩ }
  else if f.kind = Delivery.EffectReplace then
    some { kind := Sessions.EventReplace, «at» := at_,
           replace := ⟨f.replace.agent, f.replace.launch, f.replace.when, f.replace.reason⟩ }
  else if f.kind = Delivery.EffectFail then
    some { kind := Sessions.EventFail, «at» := at_, fail := ⟨f.fail.agent, f.fail.launch, f.fail.cause⟩ }
  else if f.kind = Delivery.EffectProgress then
    some { kind := Sessions.EventProgress, «at» := at_, agent := f.agent }
  else if f.kind = Delivery.EffectWork then
    some { kind := Sessions.EventWork, «at» := at_, agent := f.agent,
           work := ⟨f.work.busy, f.work.owes, f.work.queued, f.work.quiet⟩ }
  else if f.kind = Delivery.EffectWaitEnded then
    some { kind := Sessions.EventWaitEnded, «at» := at_,
           waitEnded := { agent := f.waitEnded.agent, cause := f.waitEnded.cause, task := f.waitEnded.task } }
  else none

/-- A request of one core to the other: an event of the sessions core or of the delivery core's place. -/
inductive Request where
  | sessions (e : Sessions.Event)
  | delivery (e : DeliveryEvent)

/-- `composing`: the state the step writes and the effects that passed out, in order. -/
structure Composing where
  s : SessionsState
  out : List SessionsEffect

def Composing.passTable (c : Composing) (g : TableEffect) : Composing :=
  { c with out := c.out ++ [⟨"table", {}, default, g⟩] }

/-- `table`: applies `e` to the table and passes each of its effects out. -/
def Composing.table (l : SessionsLimits) (c : Composing) (e : TableEvent) : Composing :=
  let (t, out) := stepTable l.delivery.table c.s.delivery.table e
  (out.foldl Composing.passTable { c with s := { c.s with delivery := { c.s.delivery with table := t } } })

/-- `fromSessions`: one effect of the sessions core at the core's time `at_`; `k` routes a request,
`none` when no request is left. -/
def Composing.fromSessions (l : SessionsLimits) (k : Option (Composing → Request → Composing))
    (at_ : Time) (c : Composing) (f : Sessions.Effect) : Composing :=
  if f.kind = Sessions.EffectOpen then c.table l (openEvent at_ f.«open»)
  else if f.kind = Sessions.EffectClose then c.table l (closeEvent at_ f.close)
  else if f.kind = Sessions.EffectMoot then c.table l (mootEvent at_ f.moot)
  else match toDelivery at_ f, k with
    | some e, some r => r c (.delivery (deliveryCoreEvent e))
    | _, _ => { c with out := c.out ++ [⟨"sessions", f, default, default⟩] }

/-- `fromDelivery`: the effects of one step of the delivery core's place, at the delivery core's time
after it. -/
def Composing.fromDelivery (k : Option (Composing → Request → Composing)) (c : Composing)
    (out : List DeliveryEffect) : Composing :=
  let at_ := c.s.delivery.delivery.now
  out.foldl (fun c f =>
    match (if f.core = "delivery" then toSessions at_ f.delivery else none), k with
    | some e, some r => r c (.sessions e)
    | _, _ => { c with out := c.out ++ [⟨f.core, {}, f.delivery, f.table⟩] }) c

/-- One request applied to its core, its own requests routed by `k`. -/
def Composing.handle (l : SessionsLimits) (k : Option (Composing → Request → Composing)) (c : Composing) :
    Request → Composing
  | .sessions e =>
    let (next, out) := Sessions.step l.sessions c.s.sessions e
    out.foldl (Composing.fromSessions l k next.now) { c with s := { c.s with sessions := next } }
  | .delivery e =>
    let (next, out) := stepDelivery l.delivery c.s.delivery e
    Composing.fromDelivery k { c with s := { c.s with delivery := next } } out

/-- `sessions` and `delivery` with `fuel` requests left: a request made with none left passes out. -/
def Composing.route (l : SessionsLimits) : Nat → Composing → Request → Composing
  | 0, c, r => c.handle l none r
  | n + 1, c, r => c.handle l (some (Composing.route l n)) r

/-- The router of the requests made with `fuel` left. -/
def Composing.next (l : SessionsLimits) : Nat → Option (Composing → Request → Composing)
  | 0 => none
  | n + 1 => some (Composing.route l n)

/-- Go's `l.Depth` as the requests left at the top: a depth of 0 or below routes none. -/
def SessionsLimits.fuel (l : SessionsLimits) : Nat := l.depth.toInt.toNat

/-- `tell`: the Telling of the delivery core's place, and the effects of its step routed. -/
def Composing.tell (l : SessionsLimits) (at_ : Time) (c : Composing) (ref : ID) (who to : String) :
    Composing :=
  let r := Routing.tell l.delivery at_ ⟨c.s.delivery, []⟩ ref who to
  Composing.fromDelivery (Composing.next l l.fuel) { c with s := { c.s with delivery := r.s } } r.out

/-- `checked`: one effect of an owner check. -/
def Composing.checked (l : SessionsLimits) (at_ : Time) (c : Composing) (h : TableEffect) : Composing :=
  if h.kind = "owner_notice" then c.tell l at_ h.ref "owner" h.to else c.passTable h

/-- One effect of a point event's table step. -/
def Composing.atPoint (l : SessionsLimits) (at_ : Time) (c : Composing) (g : TableEffect) : Composing :=
  if g.kind = "work_point" then
    let c :=
      if isDeliveryKind g.ref.kind then c.route l l.fuel (.delivery (deliveryCoreEvent (deliveryWorkPoint at_ g.ref)))
      else if g.ref.kind = Sessions.KindWait then c.route l l.fuel (.sessions (sessionsWorkPoint at_ g.ref))
      else c.passTable g
    let (t, checks) := stepTable l.delivery.table c.s.delivery.table (ownerCheckEvent at_ g.ref)
    checks.foldl (Composing.checked l at_) { c with s := { c.s with delivery := { c.s.delivery with table := t } } }
  else if g.kind = "owner_notice" then c.tell l at_ g.ref "owner" g.to
  else if g.kind = "controller_notice" then c.tell l at_ g.ref "controller" ""
  else c.passTable g

/-- `StepSessions`: applies `e` to `s` under `l`. -/
def stepSessions (l : SessionsLimits) (s : SessionsState) (e : SessionsEvent) :
    SessionsState × List SessionsEffect :=
  if e.kind = "sessions" then
    let c := Composing.route l l.fuel ⟨s, []⟩ (.sessions e.sessions)
    (c.s, c.out)
  else if e.kind = "delivery" then
    let c := Composing.route l l.fuel ⟨s, []⟩ (.delivery (deliveryCoreEvent e.delivery))
    (c.s, c.out)
  else if e.kind = "point" then
    if e.point.kind = "point" then
      let (t, out) := stepTable l.delivery.table s.delivery.table e.point
      let c := out.foldl (Composing.atPoint l e.point.at_)
        ⟨{ s with delivery := { s.delivery with table := t } }, []⟩
      (c.s, c.out)
    else (s, [])
  else (s, [])

/-- The state after each event of a sequence, from `s`. -/
def runSessions (l : SessionsLimits) (s : SessionsState) : List SessionsEvent → SessionsState
  | [] => s
  | e :: es => runSessions l (stepSessions l s e).1 es

end Daemon
