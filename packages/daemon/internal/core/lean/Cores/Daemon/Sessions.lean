import Cores.Daemon.Delivery
import Cores.Sessions.Step

/-!
The exact copy of the sessions core's place in the composed step, `internal/core/daemon/sessions.go`:
`SessionsLimits`, `SessionsState`, `SessionsEvent`, `SessionsEffect` and `StepSessions`, field for
field and rule for rule, with the same list order and the same string words. The requests wait in a
queue; `Composing.drain` applies them in order and recurses on the requests the step may still apply
(Go's `fuel`), and the owner checks are a list walked once, so every definition is structurally
recursive and `decide` evaluates a concrete sequence.
-/

namespace Daemon

open Core

structure SessionsLimits where
  sessions : Sessions.Limits
  delivery : DeliveryLimits
  requests : Int64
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
  overflow : Int64
deriving DecidableEq, Repr, Inhabited

def sessionsCoreEvent (e : Sessions.Event) : SessionsEvent :=
  { kind := "sessions", sessions := e, delivery := default, point := default }

def sessionsDeliveryEvent (e : Delivery.Event) : SessionsEvent :=
  { kind := "delivery", sessions := {}, delivery := e, point := default }

def sessionsPointEvent (at_ : Time) (ref : ID) (p : String) : SessionsEvent :=
  { kind := "point", sessions := {}, delivery := default, point := pointEvent at_ ref p }

def sessionsOwnerCheck (at_ : Time) (ref : ID) : SessionsEvent :=
  { kind := "point", sessions := {}, delivery := default, point := ownerCheckEvent at_ ref }

/-- `sessions.NewWorkPoint` -/
def sessionsWorkPoint (at_ : Time) (ref : ID) : Sessions.Event :=
  { kind := Sessions.EventWorkPoint, «at» := at_, workPoint := ⟨ref.kind, ref.subject, ref.episode⟩ }

/-- `sessionsKind`: the kinds of obligation a core of the step opens. -/
def sessionsKind (k : String) : Bool :=
  k = Delivery.KindDeliver || k = Delivery.KindNotice || k = Sessions.KindWait

/-- The conversion `delivery.Facts(f)`: the same fields in the same order. -/
def deliveryFacts (f : Sessions.Facts) : Delivery.Facts :=
  ⟨f.launch, f.ready, f.sendable, f.recipient, f.blocked, f.frozen, f.controller, f.owner, f.owners,
    f.waiting, f.role⟩

/-- `deliveryRequest`: the delivery core's event for a request of the sessions core. -/
def deliveryRequest (at_ : Time) (f : Sessions.Effect) : Option Delivery.Event :=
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

/-- `sessionsRequest`: the sessions core's event for a request of the delivery core. -/
def sessionsRequest (at_ : Time) (f : Delivery.Effect) : Option Sessions.Event :=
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

/-- `request`: one request waiting in the step's queue. -/
inductive Request where
  | sessions (e : Sessions.Event)
  | delivery (e : Delivery.Event)
  | tell (at_ : Time) (ref : ID) (who to : String)
deriving DecidableEq, Repr, Inhabited

/-- `composing`: the state the step writes, the effects that passed out, and the requests waiting. -/
structure Composing where
  s : SessionsState
  out : List SessionsEffect
  queue : List Request

def Composing.pass (c : Composing) (x : SessionsEffect) : Composing := { c with out := c.out ++ [x] }

def Composing.passTable (c : Composing) (g : TableEffect) : Composing :=
  c.pass ⟨"table", {}, default, g, 0⟩

def Composing.request (c : Composing) (r : Request) : Composing := { c with queue := c.queue ++ [r] }

/-- `table`: applies `e` to the table and passes each of its effects out. -/
def Composing.table (l : SessionsLimits) (c : Composing) (e : TableEvent) : Composing :=
  let (t, out) := stepTable l.delivery.table c.s.delivery.table e
  out.foldl Composing.passTable { c with s := { c.s with delivery := { c.s.delivery with table := t } } }

/-- One effect of the sessions core at the core's time `at_`. -/
def Composing.fromSessions (l : SessionsLimits) (at_ : Time) (c : Composing) (f : Sessions.Effect) : Composing :=
  if f.kind = Sessions.EffectOpen then c.table l (openEvent at_ f.«open»)
  else if f.kind = Sessions.EffectClose then c.table l (closeEvent at_ f.close)
  else if f.kind = Sessions.EffectMoot then c.table l (mootEvent at_ f.moot)
  else match deliveryRequest at_ f with
    | some d => c.request (.delivery d)
    | none => c.pass ⟨"sessions", f, default, default, 0⟩

/-- `sessions`: applies `e` to the sessions core. -/
def Composing.sessions (l : SessionsLimits) (c : Composing) (e : Sessions.Event) : Composing :=
  let (next, out) := Sessions.step l.sessions c.s.sessions e
  out.foldl (Composing.fromSessions l next.now) { c with s := { c.s with sessions := next } }

/-- `fromDelivery`: the effects of one step of the delivery core's place, at the delivery core's time
after it. -/
def Composing.fromDelivery (c : Composing) (out : List DeliveryEffect) : Composing :=
  let at_ := c.s.delivery.delivery.now
  out.foldl (fun c f =>
    match (if f.core = "delivery" then sessionsRequest at_ f.delivery else none) with
    | some e => c.request (.sessions e)
    | none => c.pass ⟨f.core, {}, f.delivery, f.table, 0⟩) c

/-- `delivery`: applies `e` to the delivery core's place. -/
def Composing.delivery (l : SessionsLimits) (c : Composing) (e : DeliveryEvent) : Composing :=
  let (next, out) := stepDelivery l.delivery c.s.delivery e
  Composing.fromDelivery { c with s := { c.s with delivery := next } } out

/-- `apply`: one request. -/
def Composing.apply (l : SessionsLimits) (c : Composing) : Request → Composing
  | .sessions e => c.sessions l e
  | .delivery e => c.delivery l (deliveryCoreEvent e)
  | .tell at_ ref who to =>
    let r := Routing.tell l.delivery at_ ⟨c.s.delivery, []⟩ ref who to
    Composing.fromDelivery { c with s := { c.s with delivery := r.s } } r.out

/-- `drain`: applies the waiting requests in order, each taking one of `fuel`; `none` when one is
left and `fuel` is not, else the step and the fuel left. -/
def Composing.drain (l : SessionsLimits) : Nat → Composing → Option (Composing × Nat)
  | 0, c => match c.queue with
    | [] => some (c, 0)
    | _ :: _ => none
  | n + 1, c => match c.queue with
    | [] => some (c, n + 1)
    | r :: rs => Composing.drain l n (Composing.apply l { c with queue := rs } r)

/-- `ownerCheck`: the table's owner check of `ref`, and the telling it asks for. -/
def Composing.ownerCheck (l : SessionsLimits) (c : Composing) (at_ : Time) (ref : ID) : Composing :=
  let (t, out) := stepTable l.delivery.table c.s.delivery.table (ownerCheckEvent at_ ref)
  out.foldl (fun c h => if h.kind = "owner_notice" then c.request (.tell at_ h.ref "owner" h.to) else c.passTable h)
    { c with s := { c.s with delivery := { c.s.delivery with table := t } } }

/-- One effect of a point event's table step at `at_`, with the owner checks owed so far. -/
def Composing.atPoint (at_ : Time) (cc : Composing × List (Time × ID)) (g : TableEffect) :
    Composing × List (Time × ID) :=
  let (c, checks) := cc
  if g.kind = "work_point" ∧ (g.ref.kind = Delivery.KindDeliver ∨ g.ref.kind = Delivery.KindNotice) then
    (c.request (.delivery (deliveryWorkPoint at_ g.ref)), checks ++ [(at_, g.ref)])
  else if g.kind = "work_point" ∧ g.ref.kind = Sessions.KindWait then
    (c.request (.sessions (sessionsWorkPoint at_ g.ref)), checks ++ [(at_, g.ref)])
  else if g.kind = "owner_notice" then (c.request (.tell at_ g.ref "owner" g.to), checks)
  else if g.kind = "controller_notice" then (c.request (.tell at_ g.ref "controller" ""), checks)
  else (c.passTable g, checks)

/-- `point`: the point event's table step, its requests queued, and the owner checks it owes. -/
def Composing.point (l : SessionsLimits) (c : Composing) (e : TableEvent) : Composing × List (Time × ID) :=
  let (t, out) := stepTable l.delivery.table c.s.delivery.table e
  out.foldl (Composing.atPoint e.at_)
    ({ c with s := { c.s with delivery := { c.s.delivery with table := t } } }, [])

/-- The owner checks, in order, each followed by the requests it makes. -/
def Composing.checksThen (l : SessionsLimits) : List (Time × ID) → Composing × Nat → Option (Composing × Nat)
  | [], cf => some cf
  | (at_, ref) :: ks, (c, fuel) => match Composing.drain l fuel (c.ownerCheck l at_ ref) with
    | some cf => Composing.checksThen l ks cf
    | none => none

/-- `budget`: how many requests a step from `s` may apply, in Go's `int64` arithmetic. -/
def SessionsLimits.budget (l : SessionsLimits) (s : SessionsState) : Int64 :=
  l.requests * Int64.ofNat (1 + s.sessions.agents.length + s.delivery.delivery.sessions.length)

/-- The budget as the requests a step may apply: none at 0 or below. -/
def SessionsLimits.fuel (l : SessionsLimits) (s : SessionsState) : Nat := (l.budget s).toInt.toNat

/-- The step's own effect when it is refused. -/
def overflowEffect (l : SessionsLimits) (s : SessionsState) : SessionsEffect :=
  ⟨"step", {}, default, default, l.budget s⟩

/-- `StepSessions`: applies `e` to `s` under `l`. -/
def stepSessions (l : SessionsLimits) (s : SessionsState) (e : SessionsEvent) :
    SessionsState × List SessionsEffect :=
  let c : Composing := ⟨s, [], []⟩
  let (c, checks) :=
    if e.kind = "sessions" then (c.sessions l e.sessions, [])
    else if e.kind = "delivery" then (c.delivery l (deliveryCoreEvent e.delivery), [])
    else if e.kind = "point" then
      if e.point.kind = "point" then c.point l e.point
      else if e.point.kind = "owner_check" ∧ sessionsKind e.point.ref.kind = false then
        (c, [(e.point.at_, e.point.ref)])
      else (c, [])
    else (c, [])
  match Composing.drain l (l.fuel s) c with
  | none => (s, [overflowEffect l s])
  | some cf => match Composing.checksThen l checks cf with
    | none => (s, [overflowEffect l s])
    | some (c, _) => (c.s, c.out)

/-- The state after each event of a sequence, from `s`. -/
def runSessions (l : SessionsLimits) (s : SessionsState) : List SessionsEvent → SessionsState
  | [] => s
  | e :: es => runSessions l (stepSessions l s e).1 es

end Daemon
