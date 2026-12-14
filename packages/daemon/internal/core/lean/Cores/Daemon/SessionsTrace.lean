import Cores.Daemon.Sessions

/-!
# The routing of `StepSessions`, with what it does in order

`stepSessionsTraced` is `stepSessions` (`Cores.Daemon.Sessions`) that also answers its log: each
request put in the queue and each taken from it, each call of a core with that core's state before
it, each event the routing gives the table, and each owner check with the requests waiting then.
`stepSessionsTraced_eq` proves its state and effects are `stepSessions`' own, so a statement about the
log is a statement about `StepSessions`.

Each call's own entries follow it at once: a `sessions` call is followed by the `table` events of its
Open, Close and Moot effects and the requests it makes, in its effects' order; a `delivery` call by
the requests it makes; an owner check by the tellings it asks for; the point event's `table` step by
the requests its effects make. A refused step's log is what it did before the refusal.

The routing takes its rules as `Rules`: `Rules.exact` is the copy's, and a planted fault is the same
routing under one rule changed, or a top-level step built from these parts with one rule changed.
-/

namespace Daemon

open Core

/-- One thing the routing did. -/
inductive Call where
  /-- `r` put in the queue. -/
  | made (r : Request)
  /-- `r` taken from the queue and applied; its core's call follows. -/
  | applied (r : Request)
  /-- `Sessions.step` from `before` on `e`. -/
  | sessions (before : Sessions.State) (e : Sessions.Event)
  /-- `stepDelivery` from `before` on `e`. A Telling's call is the delivery core's `notice_ready`,
  from the place's state that already holds the Telling. -/
  | delivery (before : DeliveryState) (e : DeliveryEvent)
  /-- `stepTable` on an event the routing gives the table: the point event's step, and each Open,
  Close and Moot of the sessions core. -/
  | table (e : TableEvent)
  /-- The table's owner check of `ref`, with `waiting` requests in the queue then. -/
  | check (at_ : Time) (ref : ID) (waiting : Nat)
  deriving DecidableEq, Repr, Inhabited

/-- A step of the routing under way: the `Composing` it writes, and its log so far. -/
structure Traced where
  c : Composing
  log : List Call

/-- A rule that puts a request in the queue. -/
abbrev Req := Traced → Request → Traced

/-- The rules of the routing: the sessions core's step it runs (`Sessions.StepFn`'s type); how a
request is put in the queue; and, given that, the rule for one effect of the sessions core at its
time, of the delivery core's place at its time, and of the point event's table step at its time,
with the owner checks owed so far. -/
structure Rules where
  core : Sessions.Limits → Sessions.State → Sessions.Event → Sessions.State × List Sessions.Effect
  request : Req
  fromSessions : Req → SessionsLimits → Time → Traced → Sessions.Effect → Traced
  fromDelivery : Req → Time → Traced → DeliveryEffect → Traced
  atPoint : Req → Time → Traced × List (Time × ID) → TableEffect → Traced × List (Time × ID)

/-- `Composing.request`. -/
def Traced.request (t : Traced) (r : Request) : Traced := { c := t.c.request r, log := t.log ++ [.made r] }

def Traced.pass (t : Traced) (x : SessionsEffect) : Traced := { t with c := t.c.pass x }

def Traced.passTable (t : Traced) (g : TableEffect) : Traced := { t with c := t.c.passTable g }

/-- `Composing.table`. -/
def Traced.table (l : SessionsLimits) (t : Traced) (e : TableEvent) : Traced :=
  { c := t.c.table l e, log := t.log ++ [.table e] }

/-- `Composing.fromSessions`. -/
def Traced.fromSessions (req : Req) (l : SessionsLimits) (at_ : Time) (t : Traced) (f : Sessions.Effect) :
    Traced :=
  if f.kind = Sessions.EffectOpen then t.table l (openEvent at_ f.«open»)
  else if f.kind = Sessions.EffectClose then t.table l (closeEvent at_ f.close)
  else if f.kind = Sessions.EffectMoot then t.table l (mootEvent at_ f.moot)
  else match deliveryRequest at_ f with
    | some d => req t (.delivery d)
    | none => t.pass ⟨"sessions", f, default, default, 0⟩

/-- The body of `Composing.fromDelivery`'s fold. -/
def Traced.fromDeliveryOne (req : Req) (at_ : Time) (t : Traced) (f : DeliveryEffect) : Traced :=
  match (if f.core = "delivery" then sessionsRequest at_ f.delivery else none) with
  | some e => req t (.sessions e)
  | none => t.pass ⟨f.core, {}, f.delivery, f.table, 0⟩

/-- `Composing.atPoint`. -/
def Traced.atPoint (req : Req) (at_ : Time) (tc : Traced × List (Time × ID)) (g : TableEffect) :
    Traced × List (Time × ID) :=
  let (t, checks) := tc
  if g.kind = "work_point" ∧ (g.ref.kind = Delivery.KindDeliver ∨ g.ref.kind = Delivery.KindNotice) then
    (req t (.delivery (deliveryWorkPoint at_ g.ref)), checks ++ [(at_, g.ref)])
  else if g.kind = "work_point" ∧ g.ref.kind = Sessions.KindWait then
    (req t (.sessions (sessionsWorkPoint at_ g.ref)), checks ++ [(at_, g.ref)])
  else if g.kind = "owner_notice" then (req t (.tell at_ g.ref "owner" g.to), checks)
  else if g.kind = "controller_notice" then (req t (.tell at_ g.ref "controller" ""), checks)
  else (t.passTable g, checks)

/-- The copy's rules. -/
def Rules.exact : Rules :=
  ⟨Sessions.step, Traced.request, Traced.fromSessions, Traced.fromDeliveryOne, Traced.atPoint⟩

/-- `Composing.sessions`: the call, then its table events and requests. -/
def Traced.sessions (R : Rules) (l : SessionsLimits) (t : Traced) (e : Sessions.Event) : Traced :=
  let (next, out) := R.core l.sessions t.c.s.sessions e
  let u := out.foldl (R.fromSessions R.request l next.now) ⟨{ t.c with s := { t.c.s with sessions := next } }, []⟩
  { c := u.c, log := t.log ++ .sessions t.c.s.sessions e :: u.log }

/-- `Composing.fromDelivery` after the call `call`, which it logs before the requests. -/
def Traced.fromDelivery (R : Rules) (call : Call) (t : Traced) (out : List DeliveryEffect) : Traced :=
  let u := out.foldl (R.fromDelivery R.request t.c.s.delivery.delivery.now) ⟨t.c, []⟩
  { c := u.c, log := t.log ++ call :: u.log }

/-- `Composing.delivery`. -/
def Traced.delivery (R : Rules) (l : SessionsLimits) (t : Traced) (e : DeliveryEvent) : Traced :=
  let (next, out) := stepDelivery l.delivery t.c.s.delivery e
  Traced.fromDelivery R (.delivery t.c.s.delivery e) { t with c := { t.c with s := { t.c.s with delivery := next } } } out

/-- The place's state a Telling's call starts from: the Telling added, unless one of its notice is
held. -/
def tellState (s : DeliveryState) (ref : ID) (who : String) : DeliveryState :=
  match findTelling (tellID who ref) s.tellings with
  | some _ => s
  | none => { s with tellings := s.tellings ++ [⟨tellID who ref, ref⟩] }

/-- The delivery core's event of a Telling. -/
def tellEvent (at_ : Time) (ref : ID) (who to : String) : DeliveryEvent :=
  deliveryCoreEvent (deliveryNoticeReady at_ ⟨tellID who ref, to, "", who, true⟩)

/-- `Composing.apply`; a Telling's call is `stepDelivery` from `tellState` on `tellEvent`. -/
def Traced.apply (R : Rules) (l : SessionsLimits) (t : Traced) : Request → Traced
  | .sessions e => t.sessions R l e
  | .delivery e => t.delivery R l (deliveryCoreEvent e)
  | .tell at_ ref who to =>
    let before := tellState t.c.s.delivery ref who
    let (next, out) := stepDelivery l.delivery before (tellEvent at_ ref who to)
    Traced.fromDelivery R (.delivery before (tellEvent at_ ref who to))
      { t with c := { t.c with s := { t.c.s with delivery := next } } } out

/-- `Composing.drain`: the step after it, with the fuel left, or `none` and the step when a request
is left and the fuel is not. -/
def Traced.drain (R : Rules) (l : SessionsLimits) : Nat → Traced → Traced × Option Nat
  | 0, t => match t.c.queue with
    | [] => (t, some 0)
    | _ :: _ => (t, none)
  | n + 1, t => match t.c.queue with
    | [] => (t, some (n + 1))
    | r :: rs => Traced.drain R l n (Traced.apply R l ⟨{ t.c with queue := rs }, t.log ++ [.applied r]⟩ r)

/-- `Composing.ownerCheck`: the check, then the tellings it asks for. -/
def Traced.ownerCheck (R : Rules) (l : SessionsLimits) (t : Traced) (at_ : Time) (ref : ID) : Traced :=
  let (tb, out) := stepTable l.delivery.table t.c.s.delivery.table (ownerCheckEvent at_ ref)
  let u := out.foldl (fun t h => if h.kind = "owner_notice" then R.request t (.tell at_ h.ref "owner" h.to)
      else t.passTable h)
    ⟨{ t.c with s := { t.c.s with delivery := { t.c.s.delivery with table := tb } } }, []⟩
  { c := u.c, log := t.log ++ .check at_ ref t.c.queue.length :: u.log }

/-- `Composing.point`: the point event's table step, then the requests its effects make. -/
def Traced.point (R : Rules) (l : SessionsLimits) (t : Traced) (e : TableEvent) :
    Traced × List (Time × ID) :=
  let (tb, out) := stepTable l.delivery.table t.c.s.delivery.table e
  let u := out.foldl (R.atPoint R.request e.at_)
    (⟨{ t.c with s := { t.c.s with delivery := { t.c.s.delivery with table := tb } } }, []⟩, [])
  ({ c := u.1.c, log := t.log ++ .table e :: u.1.log }, u.2)

/-- `Composing.checksThen`. -/
def Traced.checksThen (R : Rules) (l : SessionsLimits) : List (Time × ID) → Traced → Nat → Traced × Option Nat
  | [], t, f => (t, some f)
  | (at_, ref) :: ks, t, f => match Traced.drain R l f (Traced.ownerCheck R l t at_ ref) with
    | (t', some f') => Traced.checksThen R l ks t' f'
    | (t', none) => (t', none)

/-- The step's own call and the owner checks it owes, before the queue drains. -/
def Traced.start (R : Rules) (l : SessionsLimits) (s : SessionsState) (e : SessionsEvent) :
    Traced × List (Time × ID) :=
  let t : Traced := ⟨⟨s, [], []⟩, []⟩
  if e.kind = "sessions" then (t.sessions R l e.sessions, [])
  else if e.kind = "delivery" then (t.delivery R l (deliveryCoreEvent e.delivery), [])
  else if e.kind = "point" then
    if e.point.kind = "point" then t.point R l e.point
    else if e.point.kind = "owner_check" ∧ sessionsKind e.point.ref.kind = false then
      (t, [(e.point.at_, e.point.ref)])
    else (t, [])
  else (t, [])

/-- `stepSessions` under the rules `R`, and its log. -/
def stepSessionsTracedBy (R : Rules) (l : SessionsLimits) (s : SessionsState) (e : SessionsEvent) :
    (SessionsState × List SessionsEffect) × List Call :=
  let (t, checks) := Traced.start R l s e
  match Traced.drain R l (l.fuel s) t with
  | (t, none) => ((s, [overflowEffect l s]), t.log)
  | (t, some f) => match Traced.checksThen R l checks t f with
    | (t, none) => ((s, [overflowEffect l s]), t.log)
    | (t, some _) => ((t.c.s, t.c.out), t.log)

/-- `stepSessions` and its log. -/
def stepSessionsTraced : SessionsLimits → SessionsState → SessionsEvent →
    (SessionsState × List SessionsEffect) × List Call :=
  stepSessionsTracedBy Rules.exact

/-- A traced step function: a planted fault is one. -/
abbrev TracedStep := SessionsLimits → SessionsState → SessionsEvent →
  (SessionsState × List SessionsEffect) × List Call

/-! ## The traced routing writes what the routing writes -/

theorem foldl_c {α : Type} {gT : Traced → α → Traced} {g : Composing → α → Composing}
    (h : ∀ t a, (gT t a).c = g t.c a) : ∀ (xs : List α) (t : Traced), (xs.foldl gT t).c = xs.foldl g t.c
  | [], _ => rfl
  | x :: xs, t => by simp only [List.foldl_cons]; rw [foldl_c h xs, h]

theorem Traced.fromSessions_c (l : SessionsLimits) (at_ : Time) (t : Traced) (f : Sessions.Effect) :
    (Traced.fromSessions Traced.request l at_ t f).c = t.c.fromSessions l at_ f := by
  unfold Traced.fromSessions Composing.fromSessions
  split
  · rfl
  · split
    · rfl
    · split
      · rfl
      · cases deliveryRequest at_ f <;> rfl

theorem Rules.exact_core : Rules.exact.core = Sessions.step := rfl
theorem Rules.exact_request : Rules.exact.request = Traced.request := rfl
theorem Rules.exact_fromSessions : Rules.exact.fromSessions = Traced.fromSessions := rfl
theorem Rules.exact_fromDelivery : Rules.exact.fromDelivery = Traced.fromDeliveryOne := rfl
theorem Rules.exact_atPoint : Rules.exact.atPoint = Traced.atPoint := rfl

theorem Traced.sessions_c (l : SessionsLimits) (t : Traced) (e : Sessions.Event) :
    (t.sessions Rules.exact l e).c = t.c.sessions l e := by
  unfold Traced.sessions Composing.sessions
  rw [Rules.exact_core, Rules.exact_fromSessions, Rules.exact_request]
  generalize Sessions.step l.sessions t.c.s.sessions e = p
  obtain ⟨next, out⟩ := p
  exact foldl_c (fun t f => Traced.fromSessions_c l _ t f) _ _

theorem Traced.fromDelivery_c (call : Call) (t : Traced) (out : List DeliveryEffect) :
    (Traced.fromDelivery Rules.exact call t out).c = Composing.fromDelivery t.c out := by
  unfold Traced.fromDelivery Composing.fromDelivery
  rw [Rules.exact_fromDelivery, Rules.exact_request]
  dsimp only
  refine foldl_c (fun u f => ?_) out ⟨t.c, []⟩
  unfold Traced.fromDeliveryOne
  generalize (if f.core = "delivery" then sessionsRequest t.c.s.delivery.delivery.now f.delivery else none) = oe
  cases oe <;> rfl

theorem Traced.delivery_c (l : SessionsLimits) (t : Traced) (e : DeliveryEvent) :
    (t.delivery Rules.exact l e).c = t.c.delivery l e := by
  unfold Traced.delivery Composing.delivery
  generalize stepDelivery l.delivery t.c.s.delivery e = p
  obtain ⟨next, out⟩ := p
  exact Traced.fromDelivery_c _ _ _

/-- A delivery core's event other than a restart is the step of the core and its effects routed. -/
theorem stepDelivery_core (l : DeliveryLimits) (s : DeliveryState) (d : Delivery.Event)
    (hd : d.kind ≠ Delivery.EventRestart) :
    stepDelivery l s (deliveryCoreEvent d) =
      ((Routing.deliver l ⟨s, []⟩ d).1.s, (Routing.deliver l ⟨s, []⟩ d).1.out) := by
  unfold stepDelivery
  simp only [show (deliveryCoreEvent d).kind = "delivery" from rfl, ↓reduceIte]
  generalize hp : Routing.deliver l ⟨s, []⟩ (deliveryCoreEvent d).delivery = p
  obtain ⟨r, a⟩ := p
  have hp' : Routing.deliver l ⟨s, []⟩ d = (r, a) := hp
  rw [hp']
  simp only [show (deliveryCoreEvent d).delivery = d from rfl, hd, ↓reduceIte]

/-- A Telling's call is the step `Routing.tell` makes. -/
theorem routingTell_eq (l : DeliveryLimits) (at_ : Time) (s : DeliveryState) (ref : ID) (who to : String) :
    stepDelivery l (tellState s ref who) (tellEvent at_ ref who to) =
      ((Routing.tell l at_ ⟨s, []⟩ ref who to).s, (Routing.tell l at_ ⟨s, []⟩ ref who to).out) := by
  have hd : (deliveryNoticeReady at_ ⟨tellID who ref, to, "", who, true⟩).kind ≠ Delivery.EventRestart := by
    simp [deliveryNoticeReady, Delivery.EventNoticeReady, Delivery.EventRestart]
  rw [tellEvent, stepDelivery_core _ _ _ hd]
  unfold Routing.tell tellState
  dsimp only
  cases h : findTelling (tellID who ref) s.tellings <;> (try dsimp only) <;> rfl

theorem Traced.apply_c (l : SessionsLimits) (t : Traced) (r : Request) :
    (t.apply Rules.exact l r).c = t.c.apply l r := by
  cases r with
  | sessions e =>
    show (t.sessions Rules.exact l e).c = t.c.sessions l e
    exact Traced.sessions_c l t e
  | delivery e =>
    show (t.delivery Rules.exact l (deliveryCoreEvent e)).c = t.c.delivery l (deliveryCoreEvent e)
    exact Traced.delivery_c l t _
  | tell at_ ref who to =>
    unfold Traced.apply Composing.apply
    dsimp only
    rw [routingTell_eq]
    dsimp only
    exact Traced.fromDelivery_c _ _ _

/-- The traced drain ends where the drain ends, or is refused where it is. -/
theorem Traced.drain_c (l : SessionsLimits) : ∀ (n : Nat) (t : Traced),
    Composing.drain l n t.c = (Traced.drain Rules.exact l n t).2.map ((Traced.drain Rules.exact l n t).1.c, ·)
  | 0, t => by
    unfold Composing.drain Traced.drain
    cases t.c.queue <;> rfl
  | n + 1, t => by
    unfold Composing.drain Traced.drain
    cases hq : t.c.queue with
    | nil => rfl
    | cons r rs =>
      dsimp only
      have ha := Traced.apply_c l ⟨{ t.c with queue := rs }, t.log ++ [.applied r]⟩ r
      rw [← ha, Traced.drain_c l n]

theorem Traced.ownerCheck_c (l : SessionsLimits) (t : Traced) (at_ : Time) (ref : ID) :
    (Traced.ownerCheck Rules.exact l t at_ ref).c = t.c.ownerCheck l at_ ref := by
  unfold Traced.ownerCheck Composing.ownerCheck
  rw [Rules.exact_request]
  generalize stepTable l.delivery.table t.c.s.delivery.table (ownerCheckEvent at_ ref) = p
  obtain ⟨tb, out⟩ := p
  refine foldl_c (fun u h => ?_) _ _
  split
  · rfl
  · rfl

theorem Traced.checksThen_c (l : SessionsLimits) : ∀ (ks : List (Time × ID)) (t : Traced) (f : Nat),
    Composing.checksThen l ks (t.c, f) =
      (Traced.checksThen Rules.exact l ks t f).2.map ((Traced.checksThen Rules.exact l ks t f).1.c, ·)
  | [], t, f => rfl
  | (at_, ref) :: ks, t, f => by
    unfold Composing.checksThen Traced.checksThen
    rw [← Traced.ownerCheck_c, Traced.drain_c]
    generalize Traced.drain Rules.exact l f (Traced.ownerCheck Rules.exact l t at_ ref) = p
    obtain ⟨t', o⟩ := p
    cases o with
    | none => rfl
    | some f' => exact Traced.checksThen_c l ks t' f'

theorem Traced.atPoint_c (at_ : Time) (tc : Traced × List (Time × ID)) (g : TableEffect) :
    ((Traced.atPoint Traced.request at_ tc g).1.c, (Traced.atPoint Traced.request at_ tc g).2) =
      Composing.atPoint at_ (tc.1.c, tc.2) g := by
  obtain ⟨t, checks⟩ := tc
  unfold Traced.atPoint Composing.atPoint
  dsimp only
  split
  · rfl
  · split
    · rfl
    · split
      · rfl
      · split <;> rfl

theorem Traced.point_c (l : SessionsLimits) (t : Traced) (e : TableEvent) :
    ((Traced.point Rules.exact l t e).1.c, (Traced.point Rules.exact l t e).2) = t.c.point l e := by
  unfold Traced.point Composing.point
  dsimp only
  generalize stepTable l.delivery.table t.c.s.delivery.table e = p
  obtain ⟨tb, out⟩ := p
  dsimp only
  suffices h : ∀ (xs : List TableEffect) (tc : Traced × List (Time × ID)),
      ((xs.foldl (Traced.atPoint Traced.request e.at_) tc).1.c, (xs.foldl (Traced.atPoint Traced.request e.at_) tc).2) =
        xs.foldl (Composing.atPoint e.at_) (tc.1.c, tc.2) from h out _
  intro xs
  induction xs with
  | nil => intro tc; rfl
  | cons g gs ih =>
    intro tc
    simp only [List.foldl_cons]
    rw [ih, Traced.atPoint_c]

theorem Traced.start_c (l : SessionsLimits) (s : SessionsState) (e : SessionsEvent) :
    ((Traced.start Rules.exact l s e).1.c, (Traced.start Rules.exact l s e).2) =
      (if e.kind = "sessions" then ((⟨s, [], []⟩ : Composing).sessions l e.sessions, [])
      else if e.kind = "delivery" then ((⟨s, [], []⟩ : Composing).delivery l (deliveryCoreEvent e.delivery), [])
      else if e.kind = "point" then
        if e.point.kind = "point" then (⟨s, [], []⟩ : Composing).point l e.point
        else if e.point.kind = "owner_check" ∧ sessionsKind e.point.ref.kind = false then
          ((⟨s, [], []⟩ : Composing), [(e.point.at_, e.point.ref)])
        else ((⟨s, [], []⟩ : Composing), [])
      else ((⟨s, [], []⟩ : Composing), [])) := by
  unfold Traced.start
  split
  · rw [Traced.sessions_c]
  · split
    · rw [Traced.delivery_c]
    · split
      · split
        · exact Traced.point_c ..
        · split <;> rfl
      · rfl

/-- `stepSessionsTraced_eq`: the traced step's state and effects are `stepSessions`'. -/
theorem stepSessionsTraced_eq (l : SessionsLimits) (s : SessionsState) (e : SessionsEvent) :
    (stepSessionsTraced l s e).1 = stepSessions l s e := by
  have hs := Traced.start_c l s e
  unfold stepSessionsTraced stepSessionsTracedBy stepSessions
  generalize Traced.start Rules.exact l s e = p at hs ⊢
  obtain ⟨t, checks⟩ := p
  dsimp only at hs ⊢
  rw [← hs]
  dsimp only
  rw [Traced.drain_c]
  generalize Traced.drain Rules.exact l (l.fuel s) t = d
  obtain ⟨t', o⟩ := d
  cases o with
  | none => rfl
  | some f =>
    simp only [Option.map]
    rw [Traced.checksThen_c]
    generalize Traced.checksThen Rules.exact l checks t' f = q
    obtain ⟨t'', o'⟩ := q
    cases o' <;> rfl

/-- info: 'Daemon.stepSessionsTraced_eq' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms stepSessionsTraced_eq

/-! ## The log replays the step

`Replays l s e log out` reads `log` as the step from `s` on `e` under the copy's rules. The log opens
with the event's own call. A call starts from the state the replay holds (a Telling's from it with
the Telling added, as `Routing.tell` adds it) and leaves its core's next state; after it come exactly
the entries its effects owe, in order (a request made, an event given to the table), and its other
effects pass out between them. `.applied r` takes the request at the head of the queue and is
followed at once by the call `r` names; `.check` is the next owner check owed, with no request
waiting. Replaying the whole log owes nothing more and reaches `out`. -/

/-- What the replay expects. -/
inductive Act where
  /-- The call `x`, now. -/
  | call (x : Call)
  /-- The point event's table step `.table e`, its effects routed by `Composing.atPoint`. -/
  | point (e : TableEvent)
  /-- The entry `x` a call owes: a request it makes or an event it gives the table. -/
  | entry (x : Call)
  /-- `x` passes out, with no entry. -/
  | pass (x : SessionsEffect)
  deriving DecidableEq, Repr

/-- What one effect of a sessions call owes, at the core's time `at_`: `Composing.fromSessions`. -/
def sessionsActs (at_ : Time) (f : Sessions.Effect) : List Act :=
  if f.kind = Sessions.EffectOpen then [.entry (.table (openEvent at_ f.«open»))]
  else if f.kind = Sessions.EffectClose then [.entry (.table (closeEvent at_ f.close))]
  else if f.kind = Sessions.EffectMoot then [.entry (.table (mootEvent at_ f.moot))]
  else match deliveryRequest at_ f with
    | some d => [.entry (.made (.delivery d))]
    | none => [.pass ⟨"sessions", f, default, default, 0⟩]

/-- What one effect of a call of the delivery core's place owes: `Composing.fromDelivery`. -/
def deliveryActs (at_ : Time) (f : DeliveryEffect) : List Act :=
  match (if f.core = "delivery" then sessionsRequest at_ f.delivery else none) with
  | some e => [.entry (.made (.sessions e))]
  | none => [.pass ⟨f.core, {}, f.delivery, f.table, 0⟩]

/-- What one effect of an owner check owes: `Composing.ownerCheck`. -/
def checkActs (at_ : Time) (h : TableEffect) : List Act :=
  if h.kind = "owner_notice" then [.entry (.made (.tell at_ h.ref "owner" h.to))]
  else [.pass ⟨"table", {}, default, h, 0⟩]

/-- What one effect of the point event's table step owes: `Composing.atPoint`. -/
def pointActs (at_ : Time) (g : TableEffect) : List Act :=
  if g.kind = "work_point" ∧ (g.ref.kind = Delivery.KindDeliver ∨ g.ref.kind = Delivery.KindNotice) then
    [.entry (.made (.delivery (deliveryWorkPoint at_ g.ref)))]
  else if g.kind = "work_point" ∧ g.ref.kind = Sessions.KindWait then
    [.entry (.made (.sessions (sessionsWorkPoint at_ g.ref)))]
  else if g.kind = "owner_notice" then [.entry (.made (.tell at_ g.ref "owner" g.to))]
  else if g.kind = "controller_notice" then [.entry (.made (.tell at_ g.ref "controller" ""))]
  else [.pass ⟨"table", {}, default, g, 0⟩]

/-- The owner check one effect of the point event's table step owes: `Composing.atPoint`. -/
def pointChecks (at_ : Time) (g : TableEffect) : List (Time × ID) :=
  if g.kind = "work_point" ∧ (g.ref.kind = Delivery.KindDeliver ∨ g.ref.kind = Delivery.KindNotice) then
    [(at_, g.ref)]
  else if g.kind = "work_point" ∧ g.ref.kind = Sessions.KindWait then [(at_, g.ref)]
  else []

/-- The replay so far: the step it holds, what it expects next, and the owner checks owed. -/
structure Replay where
  c : Composing
  todo : List Act
  checks : List (Time × ID)

/-- The effects at the head of `as` passed out. -/
def flush : Composing → List Act → Composing × List Act
  | c, .pass x :: as => flush (c.pass x) as
  | c, as => (c, as)

def Replay.settle (c : Composing) (as : List Act) (ks : List (Time × ID)) : Replay :=
  ⟨(flush c as).1, (flush c as).2, ks⟩

/-- The call a request names, from the step `c`. -/
def callOf (c : Composing) : Request → Call
  | .sessions e => .sessions c.s.sessions e
  | .delivery e => .delivery c.s.delivery (deliveryCoreEvent e)
  | .tell at_ ref who to => .delivery (tellState c.s.delivery ref who) (tellEvent at_ ref who to)

/-- A call applied to `c`, and what its effects owe. -/
def doCall (l : SessionsLimits) (c : Composing) : Call → Option (Composing × List Act)
  | .sessions b ev =>
    let r := Sessions.step l.sessions b ev
    some ({ c with s := { c.s with sessions := r.1 } }, r.2.flatMap (sessionsActs r.1.now))
  | .delivery b ev =>
    let r := stepDelivery l.delivery b ev
    some ({ c with s := { c.s with delivery := r.1 } }, r.2.flatMap (deliveryActs r.1.delivery.now))
  | _ => none

/-- An entry a call owes, applied to `c`. -/
def doEntry (l : SessionsLimits) (c : Composing) : Call → Option Composing
  | .made r => some (c.request r)
  | .table e => some (c.table l e)
  | _ => none

/-- `c` with the table `t`. -/
abbrev Composing.withTable (c : Composing) (t : Table) : Composing :=
  { c with s := { c.s with delivery := { c.s.delivery with table := t } } }

/-- One entry replayed: `none` where the log breaks the copy's rules. -/
def Replay.step (l : SessionsLimits) (m : Replay) (x : Call) : Option Replay :=
  match m.todo with
  | .call y :: rest =>
    if x = y then (doCall l m.c x).map fun p => Replay.settle p.1 (p.2 ++ rest) m.checks else none
  | .point e :: rest =>
    if x = .table e then
      let r := stepTable l.delivery.table m.c.s.delivery.table e
      some (Replay.settle (m.c.withTable r.1) (r.2.flatMap (pointActs e.at_) ++ rest)
        (m.checks ++ r.2.flatMap (pointChecks e.at_)))
    else none
  | .entry y :: rest => if x = y then (doEntry l m.c x).map fun c => Replay.settle c rest m.checks else none
  | .pass _ :: _ => none
  | [] => match x with
    | .applied r => match m.c.queue with
      | q :: qs => if q = r then some ⟨{ m.c with queue := qs }, [.call (callOf m.c r)], m.checks⟩ else none
      | [] => none
    | .check at_ ref w => match m.checks with
      | (a, f) :: ks =>
        if a = at_ ∧ f = ref ∧ m.c.queue = [] ∧ w = 0 then
          let r := stepTable l.delivery.table m.c.s.delivery.table (ownerCheckEvent at_ ref)
          some (Replay.settle (m.c.withTable r.1) (r.2.flatMap (checkActs at_)) ks)
        else none
      | [] => none
    | _ => none

/-- Before the first entry: the event's own call, or the owner check an `owner_check` event owes. -/
def Replay.start (s : SessionsState) (e : SessionsEvent) : Replay :=
  if e.kind = "sessions" then ⟨⟨s, [], []⟩, [.call (.sessions s.sessions e.sessions)], []⟩
  else if e.kind = "delivery" then ⟨⟨s, [], []⟩, [.call (.delivery s.delivery (deliveryCoreEvent e.delivery))], []⟩
  else if e.kind = "point" then
    if e.point.kind = "point" then ⟨⟨s, [], []⟩, [.point e.point], []⟩
    else if e.point.kind = "owner_check" ∧ sessionsKind e.point.ref.kind = false then
      ⟨⟨s, [], []⟩, [], [(e.point.at_, e.point.ref)]⟩
    else ⟨⟨s, [], []⟩, [], []⟩
  else ⟨⟨s, [], []⟩, [], []⟩

def replayFrom (l : SessionsLimits) (m : Replay) (log : List Call) : Option Replay :=
  log.foldl (fun o x => o.bind (Replay.step l · x)) (some m)

/-- The log replayed from `s` on `e`. -/
def replay (l : SessionsLimits) (s : SessionsState) (e : SessionsEvent) (log : List Call) : Option Replay :=
  replayFrom l (Replay.start s e) log

/-- `log` is the step from `s` on `e`: it replays, owes nothing, leaves no request waiting and no
owner check owed, and reaches the state and effects `out`. -/
def Replays (l : SessionsLimits) (s : SessionsState) (e : SessionsEvent) (log : List Call)
    (out : SessionsState × List SessionsEffect) : Prop :=
  match replay l s e log with
  | some m => m.todo = [] ∧ m.c.queue = [] ∧ m.checks = [] ∧ (m.c.s, m.c.out) = out
  | none => False

/-- `log` is a refused step's run from `s` on `e`: it replays and owes nothing within it, and a
request it made still waits. -/
def ReplaysRefused (l : SessionsLimits) (s : SessionsState) (e : SessionsEvent) (log : List Call) : Prop :=
  match replay l s e log with
  | some m => m.todo = [] ∧ m.c.queue ≠ []
  | none => False

instance (l s e log out) : Decidable (Replays l s e log out) := by
  unfold Replays; split <;> infer_instance

instance (l s e log) : Decidable (ReplaysRefused l s e log) := by
  unfold ReplaysRefused; split <;> infer_instance

/-! ### The exact routing's log replays -/

namespace ReplayProof

theorem foldl_none (l : SessionsLimits) :
    ∀ (L : List Call), L.foldl (fun o x => o.bind (Replay.step l · x)) none = none
  | [] => rfl
  | _ :: L => foldl_none l L

theorem replayFrom_append (l : SessionsLimits) (m : Replay) (L X : List Call) :
    replayFrom l m (L ++ X) = (replayFrom l m L).bind (replayFrom l · X) := by
  unfold replayFrom
  rw [List.foldl_append]
  generalize List.foldl _ (some m) L = o
  cases o with
  | none => exact foldl_none l X
  | some _ => rfl

theorem replayFrom_single (l : SessionsLimits) (m : Replay) (x : Call) :
    replayFrom l m [x] = Replay.step l m x := by
  unfold replayFrom
  rw [List.foldl_cons, List.foldl_nil]
  rfl

/-- Replaying `x` after a log that replays to `m`. -/
theorem replay_snoc {l : SessionsLimits} {m0 m : Replay} {L : List Call} (x : Call)
    (h : replayFrom l m0 L = some m) : replayFrom l m0 (L ++ [x]) = Replay.step l m x := by
  rw [replayFrom_append, h, Option.bind_some, replayFrom_single]

theorem settle_pass (c : Composing) (x : SessionsEffect) (as : List Act) (ks : List (Time × ID)) :
    Replay.settle c (.pass x :: as) ks = Replay.settle (c.pass x) as ks := rfl

theorem settle_nil (c : Composing) (ks : List (Time × ID)) : Replay.settle c [] ks = ⟨c, [], ks⟩ := rfl

/-- An entry a call owes, replayed. -/
theorem replay_entry {l : SessionsLimits} {m0 : Replay} {L : List Call} {c c' : Composing} {x : Call}
    {R : List Act} {ks : List (Time × ID)} (h : replayFrom l m0 L = some (Replay.settle c (.entry x :: R) ks))
    (hx : doEntry l c x = some c') : replayFrom l m0 (L ++ [x]) = some (Replay.settle c' R ks) := by
  rw [replay_snoc x h]
  show Replay.step l ⟨c, .entry x :: R, ks⟩ x = _
  simp [Replay.step, hx]

/-- A fold of the routing over effects, each owing `A a`, replayed. -/
theorem replay_fold {α : Type} {l : SessionsLimits} {m0 : Replay} {P : List Call} {ks : List (Time × ID)}
    (g : Traced → α → Traced) (A : α → List Act)
    (hg : ∀ t a R, replayFrom l m0 (P ++ t.log) = some (Replay.settle t.c (A a ++ R) ks) →
      replayFrom l m0 (P ++ (g t a).log) = some (Replay.settle (g t a).c R ks)) (R : List Act) :
    ∀ (xs : List α) (t : Traced), replayFrom l m0 (P ++ t.log) = some (Replay.settle t.c (xs.flatMap A ++ R) ks) →
      replayFrom l m0 (P ++ (xs.foldl g t).log) = some (Replay.settle (xs.foldl g t).c R ks)
  | [], _, h => by simpa using h
  | a :: xs, t, h => by
    rw [List.foldl_cons]
    refine replay_fold g A hg R xs _ (hg t a _ ?_)
    rwa [List.flatMap_cons, List.append_assoc] at h

theorem replay_fromSessions (l : SessionsLimits) (at_ : Time) {m0 : Replay} {P : List Call}
    {ks : List (Time × ID)} (t : Traced) (f : Sessions.Effect) (R : List Act)
    (h : replayFrom l m0 (P ++ t.log) = some (Replay.settle t.c (sessionsActs at_ f ++ R) ks)) :
    replayFrom l m0 (P ++ (Traced.fromSessions Traced.request l at_ t f).log) =
      some (Replay.settle (Traced.fromSessions Traced.request l at_ t f).c R ks) := by
  unfold sessionsActs at h
  unfold Traced.fromSessions
  by_cases h1 : f.kind = Sessions.EffectOpen
  · rw [ite_eq_left h1] at h ⊢
    rw [show (t.table l (openEvent at_ f.«open»)).log = t.log ++ [.table (openEvent at_ f.«open»)] from rfl,
      ← List.append_assoc]
    exact replay_entry h rfl
  rw [ite_eq_right h1] at h ⊢
  by_cases h2 : f.kind = Sessions.EffectClose
  · rw [ite_eq_left h2] at h ⊢
    rw [show (t.table l (closeEvent at_ f.close)).log = t.log ++ [.table (closeEvent at_ f.close)] from rfl,
      ← List.append_assoc]
    exact replay_entry h rfl
  rw [ite_eq_right h2] at h ⊢
  by_cases h3 : f.kind = Sessions.EffectMoot
  · rw [ite_eq_left h3] at h ⊢
    rw [show (t.table l (mootEvent at_ f.moot)).log = t.log ++ [.table (mootEvent at_ f.moot)] from rfl,
      ← List.append_assoc]
    exact replay_entry h rfl
  rw [ite_eq_right h3] at h ⊢
  cases hd : deliveryRequest at_ f with
  | some d =>
    rw [hd] at h
    rw [show (Traced.request t (.delivery d)).log = t.log ++ [.made (.delivery d)] from rfl,
      ← List.append_assoc]
    exact replay_entry h rfl
  | none =>
    rw [hd] at h
    exact h

theorem replay_fromDeliveryOne (at_ : Time) {l : SessionsLimits} {m0 : Replay} {P : List Call}
    {ks : List (Time × ID)} (t : Traced) (f : DeliveryEffect) (R : List Act)
    (h : replayFrom l m0 (P ++ t.log) = some (Replay.settle t.c (deliveryActs at_ f ++ R) ks)) :
    replayFrom l m0 (P ++ (Traced.fromDeliveryOne Traced.request at_ t f).log) =
      some (Replay.settle (Traced.fromDeliveryOne Traced.request at_ t f).c R ks) := by
  unfold deliveryActs at h
  unfold Traced.fromDeliveryOne
  generalize (if f.core = "delivery" then sessionsRequest at_ f.delivery else none) = o at h ⊢
  cases o with
  | some e =>
    rw [show (Traced.request t (.sessions e)).log = t.log ++ [.made (.sessions e)] from rfl,
      ← List.append_assoc]
    exact replay_entry h rfl
  | none => exact h

theorem replay_checkOne (at_ : Time) {l : SessionsLimits} {m0 : Replay} {P : List Call}
    {ks : List (Time × ID)} (t : Traced) (h : TableEffect) (R : List Act)
    (hr : replayFrom l m0 (P ++ t.log) = some (Replay.settle t.c (checkActs at_ h ++ R) ks)) :
    let u := if h.kind = "owner_notice" then Traced.request t (.tell at_ h.ref "owner" h.to) else t.passTable h
    replayFrom l m0 (P ++ u.log) = some (Replay.settle u.c R ks) := by
  unfold checkActs at hr
  by_cases hk : h.kind = "owner_notice"
  · simp only [ite_eq_left hk] at hr ⊢
    rw [show (Traced.request t (.tell at_ h.ref "owner" h.to)).log = t.log ++ [.made (.tell at_ h.ref "owner" h.to)]
      from rfl, ← List.append_assoc]
    exact replay_entry hr rfl
  · simp only [ite_eq_right hk] at hr ⊢
    exact hr

theorem replay_atPointOne (at_ : Time) {l : SessionsLimits} {m0 : Replay} {P : List Call}
    {ks : List (Time × ID)} (t : Traced) (cs : List (Time × ID)) (g : TableEffect) (R : List Act)
    (hr : replayFrom l m0 (P ++ t.log) = some (Replay.settle t.c (pointActs at_ g ++ R) ks)) :
    replayFrom l m0 (P ++ (Traced.atPoint Traced.request at_ (t, cs) g).1.log) =
      some (Replay.settle (Traced.atPoint Traced.request at_ (t, cs) g).1.c R ks) ∧
    (Traced.atPoint Traced.request at_ (t, cs) g).2 = cs ++ pointChecks at_ g := by
  unfold pointActs at hr
  unfold Traced.atPoint pointChecks
  dsimp only
  by_cases h1 : g.kind = "work_point" ∧ (g.ref.kind = Delivery.KindDeliver ∨ g.ref.kind = Delivery.KindNotice)
  · simp only [ite_eq_left h1] at hr ⊢
    refine ⟨?_, by simp⟩
    rw [show (Traced.request t (.delivery (deliveryWorkPoint at_ g.ref))).log =
      t.log ++ [.made (.delivery (deliveryWorkPoint at_ g.ref))] from rfl, ← List.append_assoc]
    exact replay_entry hr rfl
  simp only [ite_eq_right h1] at hr ⊢
  by_cases h2 : g.kind = "work_point" ∧ g.ref.kind = Sessions.KindWait
  · simp only [ite_eq_left h2] at hr ⊢
    refine ⟨?_, by simp⟩
    rw [show (Traced.request t (.sessions (sessionsWorkPoint at_ g.ref))).log =
      t.log ++ [.made (.sessions (sessionsWorkPoint at_ g.ref))] from rfl, ← List.append_assoc]
    exact replay_entry hr rfl
  simp only [ite_eq_right h2, List.append_nil] at hr ⊢
  by_cases h3 : g.kind = "owner_notice"
  · simp only [ite_eq_left h3] at hr ⊢
    refine ⟨?_, by simp⟩
    rw [show (Traced.request t (.tell at_ g.ref "owner" g.to)).log =
      t.log ++ [.made (.tell at_ g.ref "owner" g.to)] from rfl, ← List.append_assoc]
    exact replay_entry hr rfl
  simp only [ite_eq_right h3] at hr ⊢
  by_cases h4 : g.kind = "controller_notice"
  · simp only [ite_eq_left h4] at hr ⊢
    refine ⟨?_, by simp⟩
    rw [show (Traced.request t (.tell at_ g.ref "controller" "")).log =
      t.log ++ [.made (.tell at_ g.ref "controller" "")] from rfl, ← List.append_assoc]
    exact replay_entry hr rfl
  simp only [ite_eq_right h4] at hr ⊢
  exact ⟨hr, by simp⟩

theorem replay_atPointFold (at_ : Time) {l : SessionsLimits} {m0 : Replay} {P : List Call}
    {ks : List (Time × ID)} (R : List Act) :
    ∀ (gs : List TableEffect) (tc : Traced × List (Time × ID)),
      replayFrom l m0 (P ++ tc.1.log) = some (Replay.settle tc.1.c (gs.flatMap (pointActs at_) ++ R) ks) →
      replayFrom l m0 (P ++ (gs.foldl (Traced.atPoint Traced.request at_) tc).1.log) =
        some (Replay.settle (gs.foldl (Traced.atPoint Traced.request at_) tc).1.c R ks) ∧
      (gs.foldl (Traced.atPoint Traced.request at_) tc).2 = tc.2 ++ gs.flatMap (pointChecks at_)
  | [], tc, h => by simpa using h
  | g :: gs, ⟨t, cs⟩, h => by
    rw [List.foldl_cons]
    rw [List.flatMap_cons, List.append_assoc] at h
    obtain ⟨h1, h2⟩ := replay_atPointOne at_ t cs g _ h
    obtain ⟨h3, h4⟩ := replay_atPointFold at_ R gs _ h1
    refine ⟨h3, ?_⟩
    rw [h4, h2, List.flatMap_cons, List.append_assoc]

theorem append_call (P L : List Call) (x : Call) (U : List Call) : P ++ (L ++ x :: U) = (P ++ L ++ [x]) ++ U := by
  simp

/-- A sessions call the replay expects, with its entries: the replay then owes nothing. -/
theorem replay_sessions (l : SessionsLimits) {m0 : Replay} {P : List Call} {ks : List (Time × ID)}
    (t : Traced) (e : Sessions.Event)
    (h : replayFrom l m0 (P ++ t.log) = some ⟨t.c, [.call (.sessions t.c.s.sessions e)], ks⟩) :
    replayFrom l m0 (P ++ (t.sessions Rules.exact l e).log) = some ⟨(t.sessions Rules.exact l e).c, [], ks⟩ := by
  have hstep : Replay.step l ⟨t.c, [.call (.sessions t.c.s.sessions e)], ks⟩ (.sessions t.c.s.sessions e) =
      some (Replay.settle { t.c with s := { t.c.s with sessions := (Sessions.step l.sessions t.c.s.sessions e).1 } }
        ((Sessions.step l.sessions t.c.s.sessions e).2.flatMap
          (sessionsActs (Sessions.step l.sessions t.c.s.sessions e).1.now) ++ []) ks) := by
    simp [Replay.step, doCall]
  unfold Traced.sessions
  rw [Rules.exact_core, Rules.exact_fromSessions, Rules.exact_request]
  generalize Sessions.step l.sessions t.c.s.sessions e = p at hstep
  obtain ⟨next, out⟩ := p
  dsimp only at hstep ⊢
  rw [append_call, replayFrom_append, replay_snoc _ h, hstep, Option.bind_some]
  have := replay_fold (l := l) (P := []) (ks := ks)
    (Traced.fromSessions Traced.request l next.now) (sessionsActs next.now)
    (fun t f R h => replay_fromSessions l next.now t f R h) [] out
    ⟨{ t.c with s := { t.c.s with sessions := next } }, []⟩ rfl
  simpa [settle_nil] using this

/-- A call of the delivery core's place the replay expects, with its entries. -/
theorem replay_deliveryCall (l : SessionsLimits) {m0 : Replay} {P : List Call} {ks : List (Time × ID)}
    (t : Traced) (b : DeliveryState) (ev : DeliveryEvent) (next : DeliveryState) (out : List DeliveryEffect)
    (hd : stepDelivery l.delivery b ev = (next, out))
    (h : replayFrom l m0 (P ++ t.log) = some ⟨t.c, [.call (.delivery b ev)], ks⟩) :
    replayFrom l m0 (P ++ (Traced.fromDelivery Rules.exact (.delivery b ev)
        { t with c := { t.c with s := { t.c.s with delivery := next } } } out).log) =
      some ⟨(Traced.fromDelivery Rules.exact (.delivery b ev)
        { t with c := { t.c with s := { t.c.s with delivery := next } } } out).c, [], ks⟩ := by
  have hstep : Replay.step l ⟨t.c, [.call (.delivery b ev)], ks⟩ (.delivery b ev) =
      some (Replay.settle { t.c with s := { t.c.s with delivery := next } }
        (out.flatMap (deliveryActs next.delivery.now) ++ []) ks) := by
    simp [Replay.step, doCall, hd]
  unfold Traced.fromDelivery
  rw [Rules.exact_fromDelivery, Rules.exact_request]
  dsimp only
  rw [append_call, replayFrom_append, replay_snoc _ h, hstep, Option.bind_some]
  have := replay_fold (l := l) (P := []) (ks := ks)
    (Traced.fromDeliveryOne Traced.request next.delivery.now) (deliveryActs next.delivery.now)
    (fun t f R h => replay_fromDeliveryOne next.delivery.now t f R h) [] out
    ⟨{ t.c with s := { t.c.s with delivery := next } }, []⟩ rfl
  simpa [settle_nil] using this

/-- A request's call the replay expects, with its entries. -/
theorem replay_apply (l : SessionsLimits) {m0 : Replay} {P : List Call} {ks : List (Time × ID)}
    (t : Traced) (r : Request) (h : replayFrom l m0 (P ++ t.log) = some ⟨t.c, [.call (callOf t.c r)], ks⟩) :
    replayFrom l m0 (P ++ (t.apply Rules.exact l r).log) = some ⟨(t.apply Rules.exact l r).c, [], ks⟩ := by
  cases r with
  | sessions e =>
    show replayFrom l m0 (P ++ (t.sessions Rules.exact l e).log) = some ⟨(t.sessions Rules.exact l e).c, [], ks⟩
    exact replay_sessions l t e h
  | delivery e =>
    show replayFrom l m0 (P ++ (t.delivery Rules.exact l (deliveryCoreEvent e)).log) =
      some ⟨(t.delivery Rules.exact l (deliveryCoreEvent e)).c, [], ks⟩
    unfold Traced.delivery
    generalize hd : stepDelivery l.delivery t.c.s.delivery (deliveryCoreEvent e) = p
    obtain ⟨next, out⟩ := p
    exact replay_deliveryCall l t _ _ next out hd h
  | tell at_ ref who to =>
    unfold Traced.apply
    dsimp only
    generalize hd : stepDelivery l.delivery (tellState t.c.s.delivery ref who) (tellEvent at_ ref who to) = p
    obtain ⟨next, out⟩ := p
    dsimp only
    exact replay_deliveryCall l t (tellState t.c.s.delivery ref who) (tellEvent at_ ref who to) next out hd h

/-- An owner check the replay owes, with no request waiting, and the tellings it asks for. -/
theorem replay_ownerCheck (l : SessionsLimits) {m0 : Replay} {P : List Call} {ks : List (Time × ID)}
    (t : Traced) (at_ : Time) (ref : ID) (hq : t.c.queue = [])
    (h : replayFrom l m0 (P ++ t.log) = some ⟨t.c, [], (at_, ref) :: ks⟩) :
    replayFrom l m0 (P ++ (Traced.ownerCheck Rules.exact l t at_ ref).log) =
      some ⟨(Traced.ownerCheck Rules.exact l t at_ ref).c, [], ks⟩ := by
  have hstep : Replay.step l ⟨t.c, [], (at_, ref) :: ks⟩ (.check at_ ref t.c.queue.length) =
      some (Replay.settle (t.c.withTable (stepTable l.delivery.table t.c.s.delivery.table (ownerCheckEvent at_ ref)).1)
        ((stepTable l.delivery.table t.c.s.delivery.table (ownerCheckEvent at_ ref)).2.flatMap (checkActs at_) ++ [])
        ks) := by
    simp [Replay.step, hq]
  unfold Traced.ownerCheck
  rw [Rules.exact_request]
  generalize stepTable l.delivery.table t.c.s.delivery.table (ownerCheckEvent at_ ref) = p at hstep
  obtain ⟨tb, out⟩ := p
  dsimp only at hstep ⊢
  rw [append_call, replayFrom_append, replay_snoc _ h, hstep, Option.bind_some]
  have := replay_fold (l := l) (P := []) (ks := ks)
    (fun t h => if h.kind = "owner_notice" then Traced.request t (.tell at_ h.ref "owner" h.to) else t.passTable h)
    (checkActs at_) (fun t h R hr => replay_checkOne at_ t h R hr) [] out ⟨t.c.withTable tb, []⟩ rfl
  simpa [settle_nil, Composing.withTable] using this

/-- The point event's table step, and the requests and owner checks it owes. -/
theorem replay_point (l : SessionsLimits) {m0 : Replay} {P : List Call} (t : Traced) (e : TableEvent)
    (h : replayFrom l m0 (P ++ t.log) = some ⟨t.c, [.point e], []⟩) :
    replayFrom l m0 (P ++ (Traced.point Rules.exact l t e).1.log) =
      some ⟨(Traced.point Rules.exact l t e).1.c, [], (Traced.point Rules.exact l t e).2⟩ := by
  have hstep : Replay.step l ⟨t.c, [.point e], []⟩ (.table e) =
      some (Replay.settle (t.c.withTable (stepTable l.delivery.table t.c.s.delivery.table e).1)
        ((stepTable l.delivery.table t.c.s.delivery.table e).2.flatMap (pointActs e.at_) ++ [])
        ([] ++ (stepTable l.delivery.table t.c.s.delivery.table e).2.flatMap (pointChecks e.at_))) := by
    simp [Replay.step]
  unfold Traced.point
  rw [Rules.exact_atPoint, Rules.exact_request]
  generalize stepTable l.delivery.table t.c.s.delivery.table e = p at hstep
  obtain ⟨tb, out⟩ := p
  dsimp only at hstep ⊢
  rw [append_call, replayFrom_append, replay_snoc _ h, hstep, Option.bind_some]
  have := replay_atPointFold (l := l) (P := []) (ks := [] ++ out.flatMap (pointChecks e.at_)) e.at_ [] out
    (⟨t.c.withTable tb, []⟩, []) rfl
  obtain ⟨h1, h2⟩ := this
  rw [h2]
  simpa [settle_nil, Composing.withTable] using h1

theorem drain_queue (l : SessionsLimits) : ∀ (n : Nat) (t : Traced) (f : Nat),
    (Traced.drain Rules.exact l n t).2 = some f → (Traced.drain Rules.exact l n t).1.c.queue = []
  | 0, t, f, h => by
    unfold Traced.drain at h ⊢
    revert h
    cases hq : t.c.queue with
    | nil => intro _; exact hq
    | cons _ _ => intro h; cases h
  | n + 1, t, f, h => by
    unfold Traced.drain at h ⊢
    revert h
    cases hq : t.c.queue with
    | nil => intro _; exact hq
    | cons r rs => exact drain_queue l n _ f

theorem drain_refused (l : SessionsLimits) : ∀ (n : Nat) (t : Traced),
    (Traced.drain Rules.exact l n t).2 = none → (Traced.drain Rules.exact l n t).1.c.queue ≠ []
  | 0, t, h => by
    unfold Traced.drain at h ⊢
    revert h
    cases hq : t.c.queue with
    | nil => intro h; cases h
    | cons _ _ => intro _; simp [hq]
  | n + 1, t, h => by
    unfold Traced.drain at h ⊢
    revert h
    cases hq : t.c.queue with
    | nil => intro h; cases h
    | cons r rs => exact drain_refused l n _

theorem checksThen_queue (l : SessionsLimits) : ∀ (ks : List (Time × ID)) (t : Traced) (f f' : Nat),
    t.c.queue = [] → (Traced.checksThen Rules.exact l ks t f).2 = some f' →
      (Traced.checksThen Rules.exact l ks t f).1.c.queue = []
  | [], _, _, _, hq, _ => hq
  | (at_, ref) :: ks, t, f, f', _, h => by
    unfold Traced.checksThen at h ⊢
    have hd := drain_queue l f (Traced.ownerCheck Rules.exact l t at_ ref)
    generalize Traced.drain Rules.exact l f (Traced.ownerCheck Rules.exact l t at_ ref) = p at hd h ⊢
    obtain ⟨t', o⟩ := p
    cases o with
    | none => cases h
    | some g => exact checksThen_queue l ks t' g f' (hd g rfl) h

theorem checksThen_refused (l : SessionsLimits) : ∀ (ks : List (Time × ID)) (t : Traced) (f : Nat),
    (Traced.checksThen Rules.exact l ks t f).2 = none → (Traced.checksThen Rules.exact l ks t f).1.c.queue ≠ []
  | [], _, _, h => by cases h
  | (at_, ref) :: ks, t, f, h => by
    unfold Traced.checksThen at h ⊢
    have hd := drain_refused l f (Traced.ownerCheck Rules.exact l t at_ ref)
    generalize Traced.drain Rules.exact l f (Traced.ownerCheck Rules.exact l t at_ ref) = p at hd h ⊢
    obtain ⟨t', o⟩ := p
    cases o with
    | none => exact hd rfl
    | some g => exact checksThen_refused l ks t' g h

/-- The drain keeps the replay: the log replays to the step, owing nothing. -/
theorem replay_drain (l : SessionsLimits) (m0 : Replay) : ∀ (n : Nat) (t : Traced) (ks : List (Time × ID)),
    replayFrom l m0 t.log = some ⟨t.c, [], ks⟩ →
      replayFrom l m0 (Traced.drain Rules.exact l n t).1.log = some ⟨(Traced.drain Rules.exact l n t).1.c, [], ks⟩
  | 0, t, ks, h => by
    unfold Traced.drain
    cases t.c.queue <;> exact h
  | n + 1, t, ks, h => by
    unfold Traced.drain
    cases hq : t.c.queue with
    | nil => exact h
    | cons r rs =>
      dsimp only
      refine replay_drain l m0 n _ ks ?_
      have h1 : replayFrom l m0 ([] ++ (⟨{ t.c with queue := rs }, t.log ++ [.applied r]⟩ : Traced).log) =
          some ⟨{ t.c with queue := rs }, [.call (callOf t.c r)], ks⟩ := by
        show replayFrom l m0 (t.log ++ [.applied r]) = _
        rw [replay_snoc _ h]
        simp [Replay.step, hq]
      simpa using replay_apply l _ r h1

theorem replay_checksThen (l : SessionsLimits) (m0 : Replay) : ∀ (ks : List (Time × ID)) (t : Traced) (f : Nat),
    replayFrom l m0 t.log = some ⟨t.c, [], ks⟩ → t.c.queue = [] →
      ∃ ks', replayFrom l m0 (Traced.checksThen Rules.exact l ks t f).1.log =
          some ⟨(Traced.checksThen Rules.exact l ks t f).1.c, [], ks'⟩ ∧
        ((Traced.checksThen Rules.exact l ks t f).2.isSome → ks' = [])
  | [], _, _, h, _ => ⟨[], h, fun _ => rfl⟩
  | (at_, ref) :: ks, t, f, h, hq => by
    unfold Traced.checksThen
    have h1 := replay_ownerCheck l (P := []) t at_ ref hq h
    have h2 := replay_drain l m0 f _ ks (by simpa using h1)
    have hq2 := drain_queue l f (Traced.ownerCheck Rules.exact l t at_ ref)
    generalize Traced.drain Rules.exact l f (Traced.ownerCheck Rules.exact l t at_ ref) = p at h2 hq2 ⊢
    obtain ⟨t', o⟩ := p
    cases o with
    | none => exact ⟨ks, h2, fun h => by cases h⟩
    | some f' => exact replay_checksThen l m0 ks t' f' h2 (hq2 f' rfl)

/-- The step's own call replays from the event's start. -/
theorem replay_start (l : SessionsLimits) (s : SessionsState) (e : SessionsEvent) :
    replay l s e (Traced.start Rules.exact l s e).1.log =
      some ⟨(Traced.start Rules.exact l s e).1.c, [], (Traced.start Rules.exact l s e).2⟩ := by
  unfold replay Traced.start Replay.start
  by_cases h1 : e.kind = "sessions"
  · simp only [ite_eq_left h1]
    simpa using replay_sessions l (P := []) (m0 := ⟨⟨s, [], []⟩, [.call (.sessions s.sessions e.sessions)], []⟩)
      ⟨⟨s, [], []⟩, []⟩ e.sessions rfl
  simp only [ite_eq_right h1]
  by_cases h2 : e.kind = "delivery"
  · simp only [ite_eq_left h2]
    unfold Traced.delivery
    generalize hd : stepDelivery l.delivery s.delivery (deliveryCoreEvent e.delivery) = p
    obtain ⟨next, out⟩ := p
    simpa using replay_deliveryCall l (P := [])
      (m0 := ⟨⟨s, [], []⟩, [.call (.delivery s.delivery (deliveryCoreEvent e.delivery))], []⟩)
      ⟨⟨s, [], []⟩, []⟩ _ _ next out hd rfl
  simp only [ite_eq_right h2]
  by_cases h3 : e.kind = "point"
  · simp only [ite_eq_left h3]
    by_cases h4 : e.point.kind = "point"
    · simp only [ite_eq_left h4]
      simpa using replay_point l (P := []) (m0 := ⟨⟨s, [], []⟩, [.point e.point], []⟩) ⟨⟨s, [], []⟩, []⟩ e.point rfl
    simp only [ite_eq_right h4]
    split <;> rfl
  simp only [ite_eq_right h3]
  rfl

end ReplayProof

open ReplayProof in
/-- `stepSessionsTraced_replays`: the log of an accepted step replays to the step's state and
effects; the log of a refused step replays to a run that leaves a request waiting. -/
theorem stepSessionsTraced_replays (l : SessionsLimits) (s : SessionsState) (e : SessionsEvent) :
    Replays l s e (stepSessionsTraced l s e).2 (stepSessions l s e) ∨
      (stepSessions l s e = (s, [overflowEffect l s]) ∧ ReplaysRefused l s e (stepSessionsTraced l s e).2) := by
  rw [← stepSessionsTraced_eq]
  have h0 := replay_start l s e
  unfold replay at h0
  unfold stepSessionsTraced stepSessionsTracedBy
  generalize Traced.start Rules.exact l s e = p at h0 ⊢
  obtain ⟨t, checks⟩ := p
  dsimp only at h0 ⊢
  have hd := replay_drain l (Replay.start s e) (l.fuel s) t checks h0
  have hdq := drain_queue l (l.fuel s) t
  have hdr := drain_refused l (l.fuel s) t
  generalize Traced.drain Rules.exact l (l.fuel s) t = d at hd hdq hdr ⊢
  obtain ⟨t', o⟩ := d
  cases o with
  | none =>
    refine Or.inr ⟨rfl, ?_⟩
    unfold ReplaysRefused replay
    rw [hd]
    exact ⟨rfl, hdr rfl⟩
  | some f =>
    dsimp only
    obtain ⟨ks', hc, hks⟩ := replay_checksThen l (Replay.start s e) checks t' f hd (hdq f rfl)
    have hcq := checksThen_queue l checks t' f
    have hcr := checksThen_refused l checks t' f
    generalize Traced.checksThen Rules.exact l checks t' f = q at hc hks hcq hcr ⊢
    obtain ⟨t'', o'⟩ := q
    cases o' with
    | none =>
      refine Or.inr ⟨rfl, ?_⟩
      unfold ReplaysRefused replay
      rw [hc]
      exact ⟨rfl, hcr rfl⟩
    | some f' =>
      refine Or.inl ?_
      unfold Replays replay
      rw [hc]
      exact ⟨rfl, hcq f' (hdq f rfl) rfl, hks rfl, rfl⟩

/-- info: 'Daemon.stepSessionsTraced_replays' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms stepSessionsTraced_replays

end Daemon
