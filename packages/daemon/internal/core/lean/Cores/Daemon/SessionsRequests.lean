import Cores.Daemon.SessionsTrace

/-!
# `routed_requests`: each request of one core reaches the other once, in the order made, within budget

R8 has the composed step apply each request of one core to the other in the same commit. For every
limits, state and event, the log of `StepSessions` (`Cores.Daemon.SessionsTrace`) is its execution
(`Replays`), and either the step is refused whole (`overflowEffect`) after its run applied exactly its
budget `l.fuel s` of requests with one still waiting, or it applies at most its budget, every request
it put in the queue once, in the order it put them there. In both, each call of a core puts in the
queue exactly the requests its effects make, in order: a `sessions` call the delivery core's event of
each request effect of `Sessions.step`, at the time of its next state; a `delivery` call the sessions
core's event of each request effect of core `delivery` of `stepDelivery`, at the delivery core's time
after it. A route that drops, duplicates, reorders or rewrites one request, calls a core without
logging it, outruns or refuses short of its budget, or commits a refused step, breaks one of the
clauses (`Faults/Sessions*`).

The proof follows the log as the routing appends to it: each call appends itself and then only
`made` and `table` entries (`seg_*`), and `Inv` (what was made is what was applied and what waits;
every call is followed by its own requests) holds after each; each `applied` entry spends one request
of the budget.
-/

namespace Daemon

open Core

/-! ## Reading the log -/

def Call.made? : Call → Option Request
  | .made r => some r
  | _ => none

def Call.applied? : Call → Option Request
  | .applied r => some r
  | _ => none

/-- An entry a call appends after itself: a request it makes or an event it gives the table. -/
def Call.isMT : Call → Bool
  | .made _ => true
  | .table _ => true
  | _ => false

/-- The requests made in `L`, in order. -/
def madeOf (L : List Call) : List Request := L.filterMap Call.made?

/-- The requests applied in `L`, in order. -/
def appliedOf (L : List Call) : List Request := L.filterMap Call.applied?

/-- The requests made at the head of `L`, before its first entry that is neither made nor a table
event: the requests of the call `L` follows. -/
def madeRun : List Call → List Request
  | .made r :: L => r :: madeRun L
  | .table _ :: L => madeRun L
  | _ => []

/-- The requests a `sessions` call from `b` on `ev` makes: the delivery core's event of each request
effect, at the time of the core's next state. -/
def sessionsMade (l : SessionsLimits) (b : Sessions.State) (ev : Sessions.Event) : List Request :=
  let r := Sessions.step l.sessions b ev
  (r.2.filterMap (deliveryRequest r.1.now)).map .delivery

/-- The sessions core's request of one effect the delivery core's place passes on. -/
def placeRequest (at_ : Time) (x : DeliveryEffect) : Option Sessions.Event :=
  if x.core = "delivery" then sessionsRequest at_ x.delivery else none

/-- The requests a `delivery` call from `b` on `ev` makes: the sessions core's event of each request
effect of core `delivery`, at the delivery core's time after the call. -/
def deliveryMade (l : SessionsLimits) (b : DeliveryState) (ev : DeliveryEvent) : List Request :=
  let r := stepDelivery l.delivery b ev
  (r.2.filterMap (placeRequest r.1.delivery.now)).map .sessions

/-- What a log owes each call of a core: the requests that follow it are the ones it makes. -/
def CallRun (l : SessionsLimits) : Call → List Request → Prop
  | .sessions b ev, ms => ms = sessionsMade l b ev
  | .delivery b ev, ms => ms = deliveryMade l b ev
  | _, _ => True

/-- Every call of a core in `L` is followed by exactly the requests it makes. -/
def CallsMake (l : SessionsLimits) (L : List Call) : Prop :=
  ∀ i x, L[i]? = some x → CallRun l x (madeRun (L.drop (i + 1)))

/-- The log of an accepted step: every request made is applied once, in the order made, and every
call of a core is followed by exactly the requests it makes. -/
def RoutedLog (l : SessionsLimits) (L : List Call) : Prop :=
  madeOf L = appliedOf L ∧ CallsMake l L

/-- `routed_requests` for one step from `s` on `e` that answered `out` with the log `L`: either it is
refused whole, its run applied exactly its budget of requests and left one waiting, each call making
its own requests; or `L` is its execution, applying each request made once in order and at most its
budget, each call making its own requests. -/
def RoutedStep (l : SessionsLimits) (s : SessionsState) (e : SessionsEvent)
    (out : SessionsState × List SessionsEffect) (L : List Call) : Prop :=
  (out = (s, [overflowEffect l s]) ∧ ReplaysRefused l s e L ∧ (appliedOf L).length = l.fuel s ∧ CallsMake l L) ∨
    (Replays l s e L out ∧ RoutedLog l L ∧ (appliedOf L).length ≤ l.fuel s)

/-- `routed_requests`, stated for a traced step function. -/
def RoutedRequestsOf (f : TracedStep) : Prop :=
  ∀ l s e, RoutedStep l s e (f l s e).1 (f l s e).2

/-- `routed_requests`: every step of `StepSessions` with its log meets `RoutedStep`. -/
def RoutedRequests : Prop :=
  ∀ l s e, RoutedStep l s e (stepSessions l s e) (stepSessionsTraced l s e).2

instance (l : SessionsLimits) (x : Call) (ms : List Request) : Decidable (CallRun l x ms) := by
  cases x <;> unfold CallRun <;> infer_instance

theorem callsMake_iff (l : SessionsLimits) (L : List Call) :
    CallsMake l L ↔ ∀ i (h : i < L.length), CallRun l L[i] (madeRun (L.drop (i + 1))) := by
  constructor
  · intro h i hi
    exact h i L[i] (List.getElem?_eq_getElem hi)
  · intro h i x hx
    obtain ⟨hi, rfl⟩ := List.getElem?_eq_some_iff.1 hx
    exact h i hi

instance (l : SessionsLimits) (L : List Call) : Decidable (CallsMake l L) :=
  decidable_of_iff _ (callsMake_iff l L).symm

instance (l : SessionsLimits) (L : List Call) : Decidable (RoutedLog l L) := by
  unfold RoutedLog; infer_instance

instance (l s e out L) : Decidable (RoutedStep l s e out L) := by
  unfold RoutedStep; infer_instance

/-- A traced step function that misses `RoutedStep` at one event does not meet `routed_requests`. -/
theorem not_routed {f : TracedStep} {l : SessionsLimits} {s : SessionsState} {e : SessionsEvent}
    (h : ¬ RoutedStep l s e (f l s e).1 (f l s e).2) : ¬ RoutedRequestsOf f :=
  fun hr => h (hr l s e)

namespace RoutedProof

/-! ## What each call appends -/

/-- The entries one effect of a sessions call appends. -/
def sessionsEntries (at_ : Time) (f : Sessions.Effect) : List Call :=
  if f.kind = Sessions.EffectOpen then [.table (openEvent at_ f.«open»)]
  else if f.kind = Sessions.EffectClose then [.table (closeEvent at_ f.close)]
  else if f.kind = Sessions.EffectMoot then [.table (mootEvent at_ f.moot)]
  else match deliveryRequest at_ f with
    | some d => [.made (.delivery d)]
    | none => []

/-- The entries one effect of a delivery call appends. -/
def deliveryEntries (at_ : Time) (x : DeliveryEffect) : List Call :=
  match placeRequest at_ x with
  | some e => [.made (.sessions e)]
  | none => []

/-- The entries one effect of an owner check appends. -/
def checkEntries (at_ : Time) (h : TableEffect) : List Call :=
  if h.kind = "owner_notice" then [.made (.tell at_ h.ref "owner" h.to)] else []

/-- The entries one effect of the point event's table step appends. -/
def pointEntries (at_ : Time) (g : TableEffect) : List Call :=
  if g.kind = "work_point" ∧ (g.ref.kind = Delivery.KindDeliver ∨ g.ref.kind = Delivery.KindNotice) then
    [.made (.delivery (deliveryWorkPoint at_ g.ref))]
  else if g.kind = "work_point" ∧ g.ref.kind = Sessions.KindWait then
    [.made (.sessions (sessionsWorkPoint at_ g.ref))]
  else if g.kind = "owner_notice" then [.made (.tell at_ g.ref "owner" g.to)]
  else if g.kind = "controller_notice" then [.made (.tell at_ g.ref "controller" "")]
  else []

/-- `t'` is `t` with the entry `h`, then `X`, appended, and the requests of `X` queued. -/
structure Seg (t t' : Traced) (h : Call) (X : List Call) : Prop where
  log : t'.log = t.log ++ h :: X
  queue : t'.c.queue = t.c.queue ++ madeOf X

/-- `t'` is `t` with `X` appended and its requests queued. -/
def Adds (t t' : Traced) (X : List Call) : Prop :=
  t'.log = t.log ++ X ∧ t'.c.queue = t.c.queue ++ madeOf X

theorem Adds.refl (t : Traced) : Adds t t [] := ⟨by simp, by simp [madeOf]⟩

theorem Adds.trans {a b c : Traced} {X Y : List Call} (h1 : Adds a b X) (h2 : Adds b c Y) : Adds a c (X ++ Y) :=
  ⟨by rw [h2.1, h1.1, List.append_assoc], by rw [h2.2, h1.2, List.append_assoc, madeOf, madeOf, madeOf,
    List.filterMap_append]⟩

theorem Composing.table_queue (l : SessionsLimits) (c : Composing) (e : TableEvent) :
    (c.table l e).queue = c.queue := by
  unfold Composing.table
  generalize stepTable l.delivery.table c.s.delivery.table e = p
  obtain ⟨tb, out⟩ := p
  dsimp only
  suffices h : ∀ (gs : List TableEffect) (c' : Composing), (gs.foldl Composing.passTable c').queue = c'.queue from
    h out _
  intro gs
  induction gs with
  | nil => intro _; rfl
  | cons g gs ih => intro c'; rw [List.foldl_cons, ih]; rfl

theorem Adds.request (t : Traced) (r : Request) : Adds t (t.request r) [.made r] := ⟨rfl, rfl⟩
theorem Adds.pass (t : Traced) (x : SessionsEffect) : Adds t (t.pass x) [] :=
  ⟨(List.append_nil _).symm, by show t.c.queue = _; simp [madeOf]⟩
theorem Adds.passTable (t : Traced) (g : TableEffect) : Adds t (t.passTable g) [] :=
  ⟨(List.append_nil _).symm, by show t.c.queue = _; simp [madeOf]⟩
theorem Adds.table (l : SessionsLimits) (t : Traced) (e : TableEvent) : Adds t (t.table l e) [.table e] :=
  ⟨rfl, by simp [Traced.table, Composing.table_queue, madeOf, Call.made?]⟩

theorem Adds.foldl {α : Type} (g : Traced → α → Traced) (ent : α → List Call) (hg : ∀ t a, Adds t (g t a) (ent a)) :
    ∀ (xs : List α) (t : Traced), Adds t (xs.foldl g t) (xs.flatMap ent)
  | [], t => by simpa using Adds.refl t
  | x :: xs, t => by
    rw [List.foldl_cons, List.flatMap_cons]
    exact (hg t x).trans (Adds.foldl g ent hg xs _)

theorem Adds.fromSessions (l : SessionsLimits) (at_ : Time) (t : Traced) (f : Sessions.Effect) :
    Adds t (Traced.fromSessions Traced.request l at_ t f) (sessionsEntries at_ f) := by
  unfold Traced.fromSessions sessionsEntries
  split
  · exact Adds.table ..
  · split
    · exact Adds.table ..
    · split
      · exact Adds.table ..
      · cases deliveryRequest at_ f
        · exact Adds.pass ..
        · exact Adds.request ..

theorem Adds.fromDeliveryOne (at_ : Time) (t : Traced) (x : DeliveryEffect) :
    Adds t (Traced.fromDeliveryOne Traced.request at_ t x) (deliveryEntries at_ x) := by
  unfold Traced.fromDeliveryOne deliveryEntries placeRequest
  split
  · rename_i e he
    rw [he]; exact Adds.request ..
  · rename_i he
    rw [he]; exact Adds.pass ..

theorem Adds.checkOne (at_ : Time) (t : Traced) (h : TableEffect) :
    Adds t (if h.kind = "owner_notice" then Traced.request t (.tell at_ h.ref "owner" h.to) else t.passTable h)
      (checkEntries at_ h) := by
  unfold checkEntries
  split
  · exact Adds.request ..
  · exact Adds.passTable ..

/-- The point step's effects keep the log's and the queue's frame; the owner checks are its own. -/
theorem Adds.atPoint (at_ : Time) (tc : Traced × List (Time × ID)) (g : TableEffect) :
    Adds tc.1 (Traced.atPoint Traced.request at_ tc g).1 (pointEntries at_ g) := by
  obtain ⟨t, checks⟩ := tc
  unfold Traced.atPoint pointEntries
  dsimp only
  split
  · exact Adds.request ..
  · split
    · exact Adds.request ..
    · split
      · exact Adds.request ..
      · split
        · exact Adds.request ..
        · exact Adds.passTable ..

theorem Adds.atPointFold (at_ : Time) :
    ∀ (gs : List TableEffect) (tc : Traced × List (Time × ID)),
      Adds tc.1 (gs.foldl (Traced.atPoint Traced.request at_) tc).1 (gs.flatMap (pointEntries at_))
  | [], tc => by simpa using Adds.refl tc.1
  | g :: gs, tc => by
    rw [List.foldl_cons, List.flatMap_cons]
    exact (Adds.atPoint at_ tc g).trans (Adds.atPointFold at_ gs _)

theorem seg_of_adds {t u : Traced} {h : Call} {X : List Call} (c' : Composing) (hq : c'.queue = t.c.queue)
    (hu : Adds ⟨c', []⟩ u X) : Seg t ⟨u.c, t.log ++ h :: u.log⟩ h X :=
  ⟨by rw [hu.1]; rfl, by rw [hu.2, hq]⟩

/-- A sessions call appends itself, then the table events and requests of its effects. -/
theorem seg_sessions (l : SessionsLimits) (t : Traced) (e : Sessions.Event) :
    Seg t (t.sessions Rules.exact l e) (.sessions t.c.s.sessions e)
      ((Sessions.step l.sessions t.c.s.sessions e).2.flatMap
        (sessionsEntries (Sessions.step l.sessions t.c.s.sessions e).1.now)) := by
  unfold Traced.sessions
  rw [Rules.exact_core, Rules.exact_fromSessions, Rules.exact_request]
  generalize Sessions.step l.sessions t.c.s.sessions e = p
  obtain ⟨next, out⟩ := p
  exact seg_of_adds _ rfl (Adds.foldl _ _ (Adds.fromSessions l next.now) out _)

/-- `fromDelivery` after `call` appends the call, then the requests of the effects. -/
theorem seg_fromDelivery (call : Call) (t t1 : Traced) (hl : t1.log = t.log) (hq : t1.c.queue = t.c.queue)
    (out : List DeliveryEffect) :
    Seg t (Traced.fromDelivery Rules.exact call t1 out) call
      (out.flatMap (deliveryEntries t1.c.s.delivery.delivery.now)) := by
  unfold Traced.fromDelivery
  rw [Rules.exact_fromDelivery, Rules.exact_request, hl]
  exact seg_of_adds _ hq (Adds.foldl _ _ (Adds.fromDeliveryOne _) out _)

theorem seg_delivery (l : SessionsLimits) (t : Traced) (e : DeliveryEvent) :
    Seg t (t.delivery Rules.exact l e) (.delivery t.c.s.delivery e)
      ((stepDelivery l.delivery t.c.s.delivery e).2.flatMap
        (deliveryEntries (stepDelivery l.delivery t.c.s.delivery e).1.delivery.now)) := by
  unfold Traced.delivery
  generalize stepDelivery l.delivery t.c.s.delivery e = p
  obtain ⟨next, out⟩ := p
  dsimp only
  exact seg_fromDelivery _ t ⟨{ t.c with s := { t.c.s with delivery := next } }, t.log⟩ rfl rfl out

theorem seg_tell (l : SessionsLimits) (t : Traced) (at_ : Time) (ref : ID) (who to : String) :
    Seg t (t.apply Rules.exact l (.tell at_ ref who to))
      (.delivery (tellState t.c.s.delivery ref who) (tellEvent at_ ref who to))
      ((stepDelivery l.delivery (tellState t.c.s.delivery ref who) (tellEvent at_ ref who to)).2.flatMap
        (deliveryEntries
          (stepDelivery l.delivery (tellState t.c.s.delivery ref who) (tellEvent at_ ref who to)).1.delivery.now)) := by
  unfold Traced.apply
  dsimp only
  generalize stepDelivery l.delivery (tellState t.c.s.delivery ref who) (tellEvent at_ ref who to) = p
  obtain ⟨next, out⟩ := p
  dsimp only
  exact seg_fromDelivery _ t ⟨{ t.c with s := { t.c.s with delivery := next } }, t.log⟩ rfl rfl out

/-- An owner check appends itself, with the requests waiting, then the tellings it asks for. -/
theorem seg_ownerCheck (l : SessionsLimits) (t : Traced) (at_ : Time) (ref : ID) :
    Seg t (Traced.ownerCheck Rules.exact l t at_ ref) (.check at_ ref t.c.queue.length)
      ((stepTable l.delivery.table t.c.s.delivery.table (ownerCheckEvent at_ ref)).2.flatMap (checkEntries at_)) := by
  unfold Traced.ownerCheck
  rw [Rules.exact_request]
  generalize stepTable l.delivery.table t.c.s.delivery.table (ownerCheckEvent at_ ref) = p
  obtain ⟨tb, out⟩ := p
  exact seg_of_adds _ rfl (Adds.foldl _ _ (Adds.checkOne at_) out _)

/-- The point event's step appends itself, then the requests of its effects. -/
theorem seg_point (l : SessionsLimits) (t : Traced) (e : TableEvent) :
    Seg t (Traced.point Rules.exact l t e).1 (.table e)
      ((stepTable l.delivery.table t.c.s.delivery.table e).2.flatMap (pointEntries e.at_)) := by
  unfold Traced.point
  rw [Rules.exact_atPoint, Rules.exact_request]
  generalize stepTable l.delivery.table t.c.s.delivery.table e = p
  obtain ⟨tb, out⟩ := p
  dsimp only
  refine ⟨?_, ?_⟩
  · rw [(Adds.atPointFold e.at_ out _).1]; try rfl
  · rw [(Adds.atPointFold e.at_ out _).2]; try rfl

/-! ## The entries a call appends -/

theorem mt_sessionsEntries (at_ : Time) (f : Sessions.Effect) : ∀ x ∈ sessionsEntries at_ f, x.isMT = true := by
  unfold sessionsEntries
  split
  · simp [Call.isMT]
  · split
    · simp [Call.isMT]
    · split
      · simp [Call.isMT]
      · cases deliveryRequest at_ f <;> simp [Call.isMT]

theorem mt_deliveryEntries (at_ : Time) (x : DeliveryEffect) : ∀ y ∈ deliveryEntries at_ x, y.isMT = true := by
  unfold deliveryEntries
  cases placeRequest at_ x <;> simp [Call.isMT]

theorem mt_checkEntries (at_ : Time) (h : TableEffect) : ∀ y ∈ checkEntries at_ h, y.isMT = true := by
  unfold checkEntries; split <;> simp [Call.isMT]

theorem mt_pointEntries (at_ : Time) (g : TableEffect) : ∀ y ∈ pointEntries at_ g, y.isMT = true := by
  unfold pointEntries
  repeat' split
  all_goals simp [Call.isMT]

theorem mt_flatMap {α : Type} {ent : α → List Call} (h : ∀ a, ∀ y ∈ ent a, y.isMT = true) (xs : List α) :
    ∀ y ∈ xs.flatMap ent, y.isMT = true := by
  intro y hy
  obtain ⟨a, -, ha⟩ := List.mem_flatMap.1 hy
  exact h a y ha

theorem deliveryRequest_table {at_ : Time} {f : Sessions.Effect}
    (h : f.kind = Sessions.EffectOpen ∨ f.kind = Sessions.EffectClose ∨ f.kind = Sessions.EffectMoot) :
    deliveryRequest at_ f = none := by
  unfold deliveryRequest
  rcases h with h | h | h <;> simp [h, Sessions.EffectOpen, Sessions.EffectClose, Sessions.EffectMoot,
    Sessions.EffectUp, Sessions.EffectDown, Sessions.EffectFacts, Sessions.EffectTell, Sessions.EffectWake]

theorem madeOf_sessionsEntries (at_ : Time) (f : Sessions.Effect) :
    madeOf (sessionsEntries at_ f) = ((deliveryRequest at_ f).map Request.delivery).toList := by
  unfold sessionsEntries
  split
  · rename_i h; simp [madeOf, Call.made?, deliveryRequest_table (Or.inl h)]
  · split
    · rename_i h; simp [madeOf, Call.made?, deliveryRequest_table (Or.inr (Or.inl h))]
    · split
      · rename_i h; simp [madeOf, Call.made?, deliveryRequest_table (Or.inr (Or.inr h))]
      · cases deliveryRequest at_ f <;> simp [madeOf, Call.made?]

theorem madeOf_flatMap {α : Type} (ent : α → List Call) (xs : List α) :
    madeOf (xs.flatMap ent) = xs.flatMap (fun a => madeOf (ent a)) := by
  induction xs with
  | nil => rfl
  | cons a as ih => simp [madeOf, List.filterMap_append] at ih ⊢; exact ih

theorem madeOf_sessions (at_ : Time) (out : List Sessions.Effect) :
    madeOf (out.flatMap (sessionsEntries at_)) = (out.filterMap (deliveryRequest at_)).map .delivery := by
  rw [madeOf_flatMap]
  induction out with
  | nil => rfl
  | cons f fs ih =>
    rw [List.flatMap_cons, ih, madeOf_sessionsEntries]
    cases h : deliveryRequest at_ f <;> simp [h]

theorem madeOf_delivery (at_ : Time) (out : List DeliveryEffect) :
    madeOf (out.flatMap (deliveryEntries at_)) = (out.filterMap (placeRequest at_)).map .sessions := by
  rw [madeOf_flatMap]
  induction out with
  | nil => rfl
  | cons x xs ih =>
    rw [List.flatMap_cons, ih]
    unfold deliveryEntries
    cases h : placeRequest at_ x <;> simp [madeOf, Call.made?, h]

theorem appliedOf_mt {X : List Call} (h : ∀ x ∈ X, x.isMT = true) : appliedOf X = [] := by
  unfold appliedOf
  rw [List.filterMap_eq_nil_iff]
  intro x hx
  have := h x hx
  cases x <;> simp_all [Call.isMT, Call.applied?]

/-! ## The log as it grows -/

theorem madeRun_append {A X : List Call} {h : Call} (hh : h.isMT = false) : madeRun (A ++ h :: X) = madeRun A := by
  induction A with
  | nil => cases h <;> simp_all [Call.isMT, madeRun]
  | cons x A ih => cases x <;> simp [madeRun, ih]

theorem madeRun_mt {X : List Call} (h : ∀ x ∈ X, x.isMT = true) : madeRun X = madeOf X := by
  induction X with
  | nil => rfl
  | cons x X ih =>
    have hx := h x (List.mem_cons_self ..)
    have ih' := ih fun y hy => h y (List.mem_cons_of_mem _ hy)
    cases x with
    | made r => show r :: madeRun X = r :: madeOf X; rw [ih']
    | table e => show madeRun X = madeOf X; exact ih'
    | _ => simp [Call.isMT] at hx

theorem CallsMake.nil (l : SessionsLimits) : CallsMake l [] := fun i x h => by simp at h

theorem CallsMake.append {l : SessionsLimits} {L X : List Call} {h : Call} (hL : CallsMake l L)
    (hX : ∀ x ∈ X, x.isMT = true) (hh : CallRun l h (madeOf X)) (hn : L ≠ [] → h.isMT = false) :
    CallsMake l (L ++ h :: X) := by
  intro i x hi
  rcases Nat.lt_trichotomy i L.length with hlt | heq | hgt
  · rw [List.getElem?_append_left hlt] at hi
    have hd : (L ++ h :: X).drop (i + 1) = L.drop (i + 1) ++ h :: X :=
      List.drop_append_of_le_length hlt
    rw [hd, madeRun_append (hn (List.ne_nil_of_length_pos (Nat.lt_of_le_of_lt (Nat.zero_le _) hlt)))]
    exact hL i x hi
  · subst heq
    rw [List.getElem?_append_right (Nat.le_refl _)] at hi
    simp only [Nat.sub_self, List.getElem?_cons_zero, Option.some.injEq] at hi
    subst hi
    have hd : (L ++ h :: X).drop (L.length + 1) = X := by simp
    rw [hd, madeRun_mt hX]
    exact hh
  · rw [List.getElem?_append_right (Nat.le_of_lt hgt)] at hi
    obtain ⟨k, hk⟩ : ∃ k, i - L.length = k + 1 := ⟨i - L.length - 1, by omega⟩
    rw [hk, List.getElem?_cons_succ] at hi
    have hm := hX x (List.mem_of_getElem? hi)
    cases x <;> simp_all [Call.isMT, CallRun]

/-- What every step of the routing keeps: what was made is what was applied and what waits, and
every call is followed by the requests it makes. -/
structure Inv (l : SessionsLimits) (t : Traced) : Prop where
  qi : madeOf t.log = appliedOf t.log ++ t.c.queue
  good : CallsMake l t.log

theorem madeOf_cons_call {L X : List Call} {h : Call} (hh : h.made? = none) :
    madeOf (L ++ h :: X) = madeOf L ++ madeOf X := by
  simp [madeOf, List.filterMap_append, hh]

theorem appliedOf_cons_call {L X : List Call} {h : Call} (hh : h.applied? = none) (hX : ∀ x ∈ X, x.isMT = true) :
    appliedOf (L ++ h :: X) = appliedOf L := by
  have := appliedOf_mt hX
  simp only [appliedOf] at this ⊢
  simp [List.filterMap_append, hh, this]

theorem Inv.seg {l : SessionsLimits} {t t' : Traced} {h : Call} {X : List Call} (hi : Inv l t)
    (hs : Seg t t' h X) (hX : ∀ x ∈ X, x.isMT = true) (hm : h.made? = none) (ha : h.applied? = none)
    (hh : CallRun l h (madeOf X)) (hn : t.log ≠ [] → h.isMT = false) : Inv l t' := by
  refine ⟨?_, ?_⟩
  · rw [hs.log, hs.queue, madeOf_cons_call hm, appliedOf_cons_call ha hX, hi.qi, List.append_assoc]
  · rw [hs.log]; exact CallsMake.append hi.good hX hh hn

theorem callRun_sessions (l : SessionsLimits) (b : Sessions.State) (e : Sessions.Event) :
    CallRun l (.sessions b e) (madeOf ((Sessions.step l.sessions b e).2.flatMap
      (sessionsEntries (Sessions.step l.sessions b e).1.now))) := by
  show _ = sessionsMade l b e
  rw [madeOf_sessions]; rfl

theorem callRun_delivery (l : SessionsLimits) (b : DeliveryState) (e : DeliveryEvent) :
    CallRun l (.delivery b e) (madeOf ((stepDelivery l.delivery b e).2.flatMap
      (deliveryEntries (stepDelivery l.delivery b e).1.delivery.now))) := by
  show _ = deliveryMade l b e
  rw [madeOf_delivery]; rfl

theorem Inv.sessions {l : SessionsLimits} {t : Traced} (hi : Inv l t) (e : Sessions.Event) :
    Inv l (t.sessions Rules.exact l e) :=
  hi.seg (seg_sessions l t e) (mt_flatMap (mt_sessionsEntries _) _) rfl rfl
    (callRun_sessions l t.c.s.sessions e) (fun _ => rfl)

theorem Inv.delivery {l : SessionsLimits} {t : Traced} (hi : Inv l t) (e : DeliveryEvent) :
    Inv l (t.delivery Rules.exact l e) :=
  hi.seg (seg_delivery l t e) (mt_flatMap (mt_deliveryEntries _) _) rfl rfl
    (callRun_delivery l t.c.s.delivery e) (fun _ => rfl)

theorem Inv.apply {l : SessionsLimits} {t : Traced} (hi : Inv l t) (r : Request) : Inv l (t.apply Rules.exact l r) := by
  cases r with
  | sessions e =>
    show Inv l (t.sessions Rules.exact l e)
    exact hi.sessions e
  | delivery e =>
    show Inv l (t.delivery Rules.exact l (deliveryCoreEvent e))
    exact hi.delivery (deliveryCoreEvent e)
  | tell at_ ref who to =>
    exact hi.seg (seg_tell l t at_ ref who to) (mt_flatMap (mt_deliveryEntries _) _) rfl rfl
      (callRun_delivery l (tellState t.c.s.delivery ref who) (tellEvent at_ ref who to)) (fun _ => rfl)

theorem Inv.ownerCheck {l : SessionsLimits} {t : Traced} (hi : Inv l t) (at_ : Time) (ref : ID) :
    Inv l (Traced.ownerCheck Rules.exact l t at_ ref) :=
  hi.seg (seg_ownerCheck l t at_ ref) (mt_flatMap (mt_checkEntries _) _) rfl rfl trivial (fun _ => rfl)

/-- Taking `r` from the queue and applying it keeps `Inv`. -/
theorem Inv.pop {l : SessionsLimits} {t : Traced} {r : Request} {rs : List Request} (hi : Inv l t)
    (hq : t.c.queue = r :: rs) : Inv l ⟨{ t.c with queue := rs }, t.log ++ [.applied r]⟩ := by
  refine ⟨?_, ?_⟩
  · show madeOf (t.log ++ [.applied r]) = appliedOf (t.log ++ [.applied r]) ++ rs
    have := hi.qi
    rw [hq] at this
    simp only [madeOf, appliedOf, List.filterMap_append] at this ⊢
    simp [Call.made?, Call.applied?, this]
  · have := CallsMake.append hi.good (h := .applied r) (X := []) (by simp) trivial (fun _ => rfl)
    simpa using this

theorem Inv.drain {l : SessionsLimits} : ∀ (n : Nat) {t : Traced}, Inv l t → Inv l (Traced.drain Rules.exact l n t).1
  | 0, t, hi => by
    unfold Traced.drain
    cases t.c.queue <;> exact hi
  | n + 1, t, hi => by
    unfold Traced.drain
    cases hq : t.c.queue with
    | nil => exact hi
    | cons r rs =>
      dsimp only
      exact Inv.drain n ((hi.pop hq).apply r)

theorem Inv.checksThen {l : SessionsLimits} : ∀ (ks : List (Time × ID)) {t : Traced} (f : Nat), Inv l t →
    Inv l (Traced.checksThen Rules.exact l ks t f).1
  | [], _, _, hi => hi
  | (at_, ref) :: ks, t, f, hi => by
    unfold Traced.checksThen
    have hd := Inv.drain f (hi.ownerCheck at_ ref)
    generalize Traced.drain Rules.exact l f (Traced.ownerCheck Rules.exact l t at_ ref) = p at hd
    obtain ⟨t', o⟩ := p
    cases o with
    | none => exact hd
    | some f' => exact Inv.checksThen ks f' hd

theorem Inv.start (l : SessionsLimits) (s : SessionsState) (e : SessionsEvent) :
    Inv l (Traced.start Rules.exact l s e).1 := by
  have h0 : Inv l ⟨⟨s, [], []⟩, []⟩ := ⟨rfl, CallsMake.nil l⟩
  unfold Traced.start
  split
  · exact h0.sessions e.sessions
  · split
    · exact h0.delivery (deliveryCoreEvent e.delivery)
    · split
      · split
        · exact h0.seg (seg_point l _ _) (mt_flatMap (mt_pointEntries _) _) rfl rfl trivial
            (fun h => absurd rfl h)
        · split <;> exact h0
      · exact h0

/-! ## The budget: each `applied` entry spends one request -/

theorem appliedOf_seg {t t' : Traced} {h : Call} {X : List Call} (hs : Seg t t' h X) (ha : h.applied? = none)
    (hX : ∀ x ∈ X, x.isMT = true) : appliedOf t'.log = appliedOf t.log := by
  rw [hs.log, appliedOf_cons_call ha hX]

theorem appliedOf_apply (l : SessionsLimits) (t : Traced) (r : Request) :
    appliedOf (t.apply Rules.exact l r).log = appliedOf t.log := by
  cases r with
  | sessions e =>
    show appliedOf (t.sessions Rules.exact l e).log = _
    exact appliedOf_seg (seg_sessions l t e) rfl (mt_flatMap (mt_sessionsEntries _) _)
  | delivery e =>
    show appliedOf (t.delivery Rules.exact l (deliveryCoreEvent e)).log = _
    exact appliedOf_seg (seg_delivery l t (deliveryCoreEvent e)) rfl (mt_flatMap (mt_deliveryEntries _) _)
  | tell at_ ref who to =>
    exact appliedOf_seg (seg_tell l t at_ ref who to) rfl (mt_flatMap (mt_deliveryEntries _) _)

theorem appliedOf_ownerCheck (l : SessionsLimits) (t : Traced) (at_ : Time) (ref : ID) :
    appliedOf (Traced.ownerCheck Rules.exact l t at_ ref).log = appliedOf t.log :=
  appliedOf_seg (seg_ownerCheck l t at_ ref) rfl (mt_flatMap (mt_checkEntries _) _)

theorem appliedOf_start (l : SessionsLimits) (s : SessionsState) (e : SessionsEvent) :
    appliedOf (Traced.start Rules.exact l s e).1.log = [] := by
  have h0 : appliedOf ([] : List Call) = [] := rfl
  unfold Traced.start
  split
  · exact (appliedOf_seg (seg_sessions l ⟨⟨s, [], []⟩, []⟩ e.sessions) rfl (mt_flatMap (mt_sessionsEntries _) _)).trans h0
  · split
    · exact (appliedOf_seg (seg_delivery l ⟨⟨s, [], []⟩, []⟩ (deliveryCoreEvent e.delivery)) rfl
        (mt_flatMap (mt_deliveryEntries _) _)).trans h0
    · split
      · split
        · exact (appliedOf_seg (seg_point l ⟨⟨s, [], []⟩, []⟩ e.point) rfl (mt_flatMap (mt_pointEntries _) _)).trans h0
        · split <;> rfl
      · rfl

/-- The drain applies one request for each unit of fuel it spends. -/
theorem drain_count (l : SessionsLimits) : ∀ (n : Nat) (t : Traced),
    (appliedOf (Traced.drain Rules.exact l n t).1.log).length + (Traced.drain Rules.exact l n t).2.getD 0 =
      (appliedOf t.log).length + n
  | 0, t => by
    unfold Traced.drain
    cases t.c.queue <;> rfl
  | n + 1, t => by
    unfold Traced.drain
    cases t.c.queue with
    | nil => rfl
    | cons r rs =>
      dsimp only
      rw [drain_count l n, appliedOf_apply]
      show (appliedOf (t.log ++ [.applied r])).length + n = (appliedOf t.log).length + (n + 1)
      simp [appliedOf, List.filterMap_append, Call.applied?]
      omega

theorem checksThen_count (l : SessionsLimits) : ∀ (ks : List (Time × ID)) (t : Traced) (f : Nat),
    (appliedOf (Traced.checksThen Rules.exact l ks t f).1.log).length +
        (Traced.checksThen Rules.exact l ks t f).2.getD 0 = (appliedOf t.log).length + f
  | [], _, _ => rfl
  | (at_, ref) :: ks, t, f => by
    unfold Traced.checksThen
    have hd := drain_count l f (Traced.ownerCheck Rules.exact l t at_ ref)
    rw [appliedOf_ownerCheck] at hd
    generalize Traced.drain Rules.exact l f (Traced.ownerCheck Rules.exact l t at_ ref) = p at hd ⊢
    obtain ⟨t', o⟩ := p
    cases o with
    | none => exact hd
    | some f' =>
      dsimp only at hd ⊢
      rw [checksThen_count l ks t' f']
      exact hd

end RoutedProof

/-! ## The theorem -/

open RoutedProof ReplayProof in
theorem routed_requests_of : RoutedRequestsOf stepSessionsTraced := by
  intro l s e
  have h0 := replay_start l s e
  unfold replay at h0
  have hi := Inv.start l s e
  have ha0 := appliedOf_start l s e
  unfold RoutedStep stepSessionsTraced stepSessionsTracedBy
  generalize Traced.start Rules.exact l s e = p at h0 hi ha0 ⊢
  obtain ⟨t, checks⟩ := p
  dsimp only at h0 hi ha0 ⊢
  have hr := replay_drain l (Replay.start s e) (l.fuel s) t checks h0
  have hd := Inv.drain (l.fuel s) hi
  have hq0 := drain_queue l (l.fuel s) t
  have hdr := drain_refused l (l.fuel s) t
  have hc0 := drain_count l (l.fuel s) t
  rw [ha0] at hc0
  generalize Traced.drain Rules.exact l (l.fuel s) t = d at hr hd hq0 hdr hc0 ⊢
  obtain ⟨t', o⟩ := d
  cases o with
  | none =>
    refine Or.inl ⟨rfl, ?_, by simpa using hc0, hd.good⟩
    unfold ReplaysRefused replay
    rw [hr]
    exact ⟨rfl, hdr rfl⟩
  | some f =>
    dsimp only at hc0 ⊢
    obtain ⟨ks', hc, hks⟩ := replay_checksThen l (Replay.start s e) checks t' f hr (hq0 f rfl)
    have hci := Inv.checksThen checks f hd
    have hcq := checksThen_queue l checks t' f
    have hcr := checksThen_refused l checks t' f
    have hcc := checksThen_count l checks t' f
    generalize Traced.checksThen Rules.exact l checks t' f = q at hc hks hci hcq hcr hcc ⊢
    obtain ⟨t'', o'⟩ := q
    cases o' with
    | none =>
      dsimp only
      refine Or.inl ⟨rfl, ?_, ?_, hci.good⟩
      · unfold ReplaysRefused replay
        rw [hc]
        exact ⟨rfl, hcr rfl⟩
      · simp only [Option.getD_none, Option.getD_some, Nat.add_zero, List.length_nil, Nat.zero_add] at hcc hc0
        omega
    | some f' =>
      dsimp only
      have hq'' := hcq f' (hq0 f rfl) rfl
      refine Or.inr ⟨?_, ⟨?_, hci.good⟩, ?_⟩
      · unfold Replays replay
        rw [hc]
        exact ⟨rfl, hq'', hks rfl, rfl⟩
      · have := hci.qi
        rw [hq'', List.append_nil] at this
        exact this
      · simp only [Option.getD_some, List.length_nil, Nat.zero_add] at hcc hc0 ⊢
        omega

/-- `routed_requests`. -/
theorem routed_requests : RoutedRequests := by
  intro l s e
  rw [← stepSessionsTraced_eq]
  exact routed_requests_of l s e

/-- info: 'Daemon.routed_requests' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms routed_requests

end Daemon
