import Cores.Daemon.SessionsC5
import Cores.Daemon.SessionsTrace

/-!
# The sessions core's obligations and work points in the routed step

Over the log the traced routing answers (`Cores.Daemon.SessionsTrace`), whose state and effects are
`stepSessions`' own. Each statement first ties the log to the step: it replays from the state and
the event to the step's state and effects (`Replays`), or the step is refused and the log is its run
up to the refusal. So a routing that hides a table step or a work point from its log refutes them too.

- `sessions_reach_of_routed`: every sessions state the routed step reaches from the empty composed
  state is a state the sessions core reaches.
- `routed_sessions_obligations`: the Opens, Closes and Moots the routing gives the table are, in
  order, exactly those of the sessions core's calls, each at its call's next time; and from a reached
  state the table takes each, since every call of the sessions core starts from a state the core
  reaches (`sessions_opens_valid`, `sessions_moots_withdraw`).
- `routed_work_points`: in a step that is not refused, a work point of a declared wait goes to the
  sessions core once, and its owner check runs once after it, when no request waits; a delivery
  obligation's goes to the delivery place likewise; any other's passes out with no owner check; and
  the runner's owner check of another core's obligation runs once, of the step's own kinds never.

Each is stated over a traced step function, so a planted fault (`Cores/Daemon/Faults/`) states the
same thing of its faulted routing.
-/

namespace Daemon

open Core

/-- The composed states `stepSessions` reaches from the empty one under `l`, by any events in any
order. -/
inductive SessionsReach (l : SessionsLimits) : SessionsState → Prop
  | init : SessionsReach l { sessions := {}, delivery := default }
  | step {s : SessionsState} (e : SessionsEvent) : SessionsReach l s → SessionsReach l (stepSessions l s e).1

namespace SessionsRoutes

/-- The table event the routing makes of a sessions effect at the core's time `at_`: of an Open, a
Close or a Moot. -/
def obligationEvent (at_ : Time) (x : Sessions.Effect) : Option TableEvent :=
  if x.kind = Sessions.EffectOpen then some (openEvent at_ x.«open»)
  else if x.kind = Sessions.EffectClose then some (closeEvent at_ x.close)
  else if x.kind = Sessions.EffectMoot then some (mootEvent at_ x.moot)
  else none

/-- The Opens, Closes and Moots of a call of the sessions core, as table events at the time of the
call's next state. -/
def callObligations (l : SessionsLimits) : Call → List TableEvent
  | .sessions b e => (Sessions.step l.sessions b e).2.filterMap (obligationEvent (Sessions.step l.sessions b e).1.now)
  | _ => []

/-- An Open, a Close or a Moot the routing gave the table. -/
def tableObligation : Call → Option TableEvent
  | .table e => if e.kind = "open" ∨ e.kind = "close" ∨ e.kind = "moot" then some e else none
  | _ => none

/-- An owner check of `ref`. -/
def isCheckOf (ref : ID) : Call → Bool
  | .check _ r _ => decide (r = ref)
  | _ => false

end SessionsRoutes

/-- The log of `T`'s step from `s` on `e` is the step: it replays to the step's state and effects, or
the step is refused, answering `s` and the overflow, and the log is its run up to the refusal. -/
def LogReplays (T : TracedStep) (l : SessionsLimits) (s : SessionsState) (e : SessionsEvent) : Prop :=
  Replays l s e (T l s e).2 (T l s e).1 ∨ ((T l s e).1 = (s, [overflowEffect l s]) ∧ ReplaysRefused l s e (T l s e).2)

instance (T : TracedStep) (l s e) : Decidable (LogReplays T l s e) := by
  unfold LogReplays; infer_instance

open SessionsRoutes in
/-- `routed_sessions_obligations`, stated for a traced step `T`: its log is the step; the Opens,
Closes and Moots its log gives the table are, in order, those of the sessions core's calls in its log,
each at its call's next time; and from a reached state each Open names a work limit and each Moot a
withdrawal. -/
def RoutedObligations (T : TracedStep) : Prop :=
  ∀ (l : SessionsLimits) (s : SessionsState) (e : SessionsEvent), LogReplays T l s e ∧
    (T l s e).2.filterMap tableObligation = (T l s e).2.flatMap (callObligations l) ∧
    (SessionsReach l s → ∀ ev ∈ (T l s e).2.filterMap tableObligation,
      (ev.kind = "open" → OpenValid l.delivery.table ev.open_) ∧
      (ev.kind = "moot" → withdrawing ev.moot.by_ = true))

open SessionsRoutes in
/-- `routed_work_points`, stated for a traced step `T`: its log is the step; and in a step that is not
refused, for each `work_point` the table answers a point event, a declared wait's is applied to the
sessions core exactly once and its owner check, with no request waiting, comes exactly once after it;
a `deliver` or `notice` obligation's likewise to the delivery place; any other kind's passes out as
the table's effect with no owner check of it. The runner's owner check event of another core's
obligation is checked exactly once, and of the step's own kinds never. -/
def RoutedWorkPoints (T : TracedStep) : Prop :=
  ∀ (l : SessionsLimits) (s : SessionsState) (e : SessionsEvent), LogReplays T l s e ∧
    ((T l s e).1.2 ≠ [overflowEffect l s] → e.kind = "point" →
    (e.point.kind = "point" → ∀ g ∈ (stepTable l.delivery.table s.delivery.table e.point).2, g.kind = "work_point" →
      (g.ref.kind = Sessions.KindWait →
        (T l s e).2.count (.applied (.sessions (sessionsWorkPoint e.point.at_ g.ref))) = 1 ∧
        (T l s e).2.count (.check e.point.at_ g.ref 0) = 1 ∧
        (T l s e).2.idxOf (.applied (.sessions (sessionsWorkPoint e.point.at_ g.ref))) <
          (T l s e).2.idxOf (.check e.point.at_ g.ref 0)) ∧
      ((g.ref.kind = Delivery.KindDeliver ∨ g.ref.kind = Delivery.KindNotice) →
        (T l s e).2.count (.applied (.delivery (deliveryWorkPoint e.point.at_ g.ref))) = 1 ∧
        (T l s e).2.count (.check e.point.at_ g.ref 0) = 1 ∧
        (T l s e).2.idxOf (.applied (.delivery (deliveryWorkPoint e.point.at_ g.ref))) <
          (T l s e).2.idxOf (.check e.point.at_ g.ref 0)) ∧
      (sessionsKind g.ref.kind = false →
        (⟨"table", {}, default, g, 0⟩ : SessionsEffect) ∈ (T l s e).1.2 ∧
        (T l s e).2.countP (isCheckOf g.ref) = 0)) ∧
    (e.point.kind = "owner_check" →
      (T l s e).2.countP (isCheckOf e.point.ref) = if sessionsKind e.point.ref.kind then 0 else 1))

namespace SessionsRoutes

/-! ## What each part of the exact routing appends to the log -/

def made? : Call → Option Request
  | .made r => some r
  | _ => none

def applied? : Call → Option Request
  | .applied r => some r
  | _ => none

/-- A request with a work point. -/
def wp : Request → Bool
  | .sessions e => decide (e.kind = Sessions.EventWorkPoint)
  | .delivery d => decide (d.kind = Delivery.EventWorkPoint)
  | .tell .. => false

/-- An entry a fold over one call's effects appends: a request with no work point, or a table event. -/
def simple : Call → Bool
  | .made r => !wp r
  | .table _ => true
  | _ => false

/-- An entry of the drain: no owner check, and no request with a work point made. -/
def plain : Call → Bool
  | .check .. => false
  | .made r => !wp r
  | _ => true

/-- The requests made so far are the ones applied, then the ones waiting. -/
def Fifo (t : Traced) : Prop := t.log.filterMap made? = t.log.filterMap applied? ++ t.c.queue

/-- `P` of the sessions state, and of the state before each call of the sessions core logged. -/
def TP (P : Sessions.State → Prop) (t : Traced) : Prop :=
  P t.c.s.sessions ∧ ∀ b e, Call.sessions b e ∈ t.log → P b

/-- The obligation events a log gives the table are those of its calls of the sessions core. -/
def Bal (l : SessionsLimits) (Δ : List Call) : Prop := Δ.filterMap tableObligation = Δ.flatMap (callObligations l)

theorem foldl_keeps {α β : Type} {Q : α → Prop} {g : α → β → α} :
    ∀ (xs : List β), (∀ a b, b ∈ xs → Q a → Q (g a b)) → ∀ (a : α), Q a → Q (xs.foldl g a)
  | [], _, _, ha => ha
  | x :: xs, h, a, ha =>
    foldl_keeps xs (fun a b hb => h a b (List.mem_cons_of_mem _ hb)) (g a x) (h a x (List.mem_cons_self ..) ha)

/-- An entry a fold appends: a request made, or a table event. -/
def quiet : Call → Bool
  | .made _ => true
  | .table _ => true
  | _ => false

theorem quiet_of_simple {Δ : List Call} (h : ∀ c ∈ Δ, simple c = true) : ∀ c ∈ Δ, quiet c = true := by
  intro c hc
  have := h c hc
  cases c <;> simp_all [simple, quiet]

theorem simple_plain {Δ : List Call} (h : ∀ c ∈ Δ, simple c = true) : ∀ c ∈ Δ, plain c = true := by
  intro c hc
  have := h c hc
  cases c <;> simp_all [simple, plain]

theorem quiet_obligations (l : SessionsLimits) : ∀ {Δ : List Call}, (∀ c ∈ Δ, quiet c = true) →
    Δ.flatMap (callObligations l) = []
  | [], _ => rfl
  | c :: Δ, h => by
    have hc := h c (List.mem_cons_self ..)
    rw [List.flatMap_cons, quiet_obligations l fun x hx => h x (List.mem_cons_of_mem _ hx)]
    cases c <;> simp_all [quiet, callObligations]

theorem quiet_applied : ∀ {Δ : List Call}, (∀ c ∈ Δ, quiet c = true) → Δ.filterMap applied? = []
  | [], _ => rfl
  | c :: Δ, h => by
    have hc := h c (List.mem_cons_self ..)
    rw [List.filterMap_cons, quiet_applied fun x hx => h x (List.mem_cons_of_mem _ hx)]
    cases c <;> simp_all [quiet, applied?]

theorem quiet_not_sessions {Δ : List Call} (h : ∀ c ∈ Δ, quiet c = true) (b : Sessions.State) (e : Sessions.Event) :
    Call.sessions b e ∉ Δ := fun hm => by simpa [quiet] using h _ hm

theorem flatMap_toList {α β : Type} (o : α → Option β) : ∀ xs : List α, xs.flatMap (fun a => (o a).toList) = xs.filterMap o
  | [] => rfl
  | x :: xs => by
    rw [List.flatMap_cons, List.filterMap_cons, flatMap_toList o xs]
    cases o x <;> rfl

/-- What a fold over one call's effects does, from `u` to `u'`: it appends `Δ` to the log and the
requests `Δ` makes to the queue, and keeps the sessions state and the effects passed out. -/
structure Inner (u u' : Traced) (Δ : List Call) : Prop where
  log : u'.log = u.log ++ Δ
  queue : u'.c.queue = u.c.queue ++ Δ.filterMap made?
  sessions : u'.c.s.sessions = u.c.s.sessions
  out : ∀ x ∈ u.c.out, x ∈ u'.c.out

theorem Inner.refl (u : Traced) : Inner u u [] := ⟨by simp, by simp, rfl, fun _ h => h⟩

theorem Inner.trans {u u' u'' : Traced} {Δ1 Δ2 : List Call} (h1 : Inner u u' Δ1) (h2 : Inner u' u'' Δ2) :
    Inner u u'' (Δ1 ++ Δ2) :=
  ⟨by rw [h2.log, h1.log, List.append_assoc], by rw [h2.queue, h1.queue, List.filterMap_append, List.append_assoc],
    h2.sessions.trans h1.sessions, fun x hx => h2.out x (h1.out x hx)⟩

/-- A fold each of whose steps appends a log of `simple` entries with obligation events `o a`. -/
theorem fold_inner {α : Type} {g : Traced → α → Traced} {o : α → List TableEvent}
    (h : ∀ u a, ∃ Δ, Inner u (g u a) Δ ∧ (∀ c ∈ Δ, simple c = true) ∧ Δ.filterMap tableObligation = o a) :
    ∀ (xs : List α) (u : Traced), ∃ Δ, Inner u (xs.foldl g u) Δ ∧ (∀ c ∈ Δ, simple c = true) ∧
      Δ.filterMap tableObligation = xs.flatMap o
  | [], u => ⟨[], Inner.refl u, by simp, by simp⟩
  | x :: xs, u => by
    obtain ⟨Δ1, h1, s1, o1⟩ := h u x
    obtain ⟨Δ2, h2, s2, o2⟩ := fold_inner h xs (g u x)
    refine ⟨Δ1 ++ Δ2, h1.trans h2, fun c hc => ?_, ?_⟩
    · rcases List.mem_append.1 hc with hc | hc
      · exact s1 c hc
      · exact s2 c hc
    · rw [List.filterMap_append, o1, o2, List.flatMap_cons]

theorem table_frame (l : SessionsLimits) (c : Composing) (e : TableEvent) :
    (c.table l e).queue = c.queue ∧ (c.table l e).s.sessions = c.s.sessions ∧ ∀ x ∈ c.out, x ∈ (c.table l e).out := by
  unfold Composing.table
  generalize stepTable l.delivery.table c.s.delivery.table e = p
  obtain ⟨tb, out⟩ := p
  dsimp only
  refine foldl_keeps (Q := fun d : Composing => d.queue = c.queue ∧ d.s.sessions = c.s.sessions ∧ ∀ x ∈ c.out, x ∈ d.out)
    (g := Composing.passTable) out (fun d g _ hd => ⟨hd.1, hd.2.1, fun x hx => ?_⟩) _ ⟨rfl, rfl, fun _ h => h⟩
  simp only [Composing.passTable, Composing.pass, List.mem_append]
  exact .inl (hd.2.2 x hx)

theorem inner_request (u : Traced) (r : Request) (hr : wp r = false) :
    ∃ Δ, Inner u (u.request r) Δ ∧ (∀ c ∈ Δ, simple c = true) ∧ Δ.filterMap tableObligation = [] :=
  ⟨[.made r], ⟨rfl, rfl, rfl, fun x hx => by simp [Traced.request, Composing.request, hx]⟩,
    by simp [simple, hr], by simp [tableObligation]⟩

theorem inner_pass (u : Traced) (x : SessionsEffect) :
    ∃ Δ, Inner u (u.pass x) Δ ∧ (∀ c ∈ Δ, simple c = true) ∧ Δ.filterMap tableObligation = [] :=
  ⟨[], ⟨by simp [Traced.pass], by simp [Traced.pass, Composing.pass], rfl,
    fun y hy => by simp [Traced.pass, Composing.pass, hy]⟩, by simp, by simp⟩

theorem inner_passTable (u : Traced) (g : TableEffect) :
    ∃ Δ, Inner u (u.passTable g) Δ ∧ (∀ c ∈ Δ, simple c = true) ∧ Δ.filterMap tableObligation = [] :=
  ⟨[], ⟨by simp [Traced.passTable], by simp [Traced.passTable, Composing.passTable, Composing.pass], rfl,
    fun y hy => by simp [Traced.passTable, Composing.passTable, Composing.pass, hy]⟩, by simp, by simp⟩

theorem inner_table (l : SessionsLimits) (u : Traced) (ev : TableEvent) :
    Inner u (u.table l ev) [.table ev] ∧ (∀ c ∈ [Call.table ev], simple c = true) := by
  obtain ⟨hq, hs, ho⟩ := table_frame l u.c ev
  refine ⟨⟨rfl, ?_, hs, ho⟩, by simp [simple]⟩
  simp only [Traced.table, made?, List.filterMap_cons, List.filterMap_nil, List.append_nil]
  exact hq

theorem deliveryRequest_not_wp {at_ : Time} {x : Sessions.Effect} {d : Delivery.Event}
    (h : deliveryRequest at_ x = some d) : wp (.delivery d) = false := by
  unfold deliveryRequest at h
  simp only [wp, decide_eq_false_iff_not]
  repeat' split at h
  all_goals first
    | (simp at h; done)
    | (obtain rfl := Option.some.inj h; dsimp only; decide)

theorem sessionsRequest_not_wp {at_ : Time} {x : Delivery.Effect} {e : Sessions.Event}
    (h : sessionsRequest at_ x = some e) : wp (.sessions e) = false := by
  unfold sessionsRequest at h
  simp only [wp, decide_eq_false_iff_not]
  repeat' split at h
  all_goals first
    | (simp at h; done)
    | (obtain rfl := Option.some.inj h; dsimp only; decide)

theorem inner_fromSessions (l : SessionsLimits) (at_ : Time) (u : Traced) (f : Sessions.Effect) :
    ∃ Δ, Inner u (Traced.fromSessions Traced.request l at_ u f) Δ ∧ (∀ c ∈ Δ, simple c = true) ∧
      Δ.filterMap tableObligation = (obligationEvent at_ f).toList := by
  by_cases h1 : f.kind = Sessions.EffectOpen
  · simp only [Traced.fromSessions, obligationEvent, h1, ↓reduceIte]
    obtain ⟨hi, hs⟩ := inner_table l u (openEvent at_ f.«open»)
    exact ⟨_, hi, hs, by simp [tableObligation, openEvent]⟩
  by_cases h2 : f.kind = Sessions.EffectClose
  · simp only [Traced.fromSessions, obligationEvent, h2, ↓reduceIte]
    obtain ⟨hi, hs⟩ := inner_table l u (closeEvent at_ f.close)
    exact ⟨_, hi, hs, by simp [tableObligation, closeEvent]⟩
  by_cases h3 : f.kind = Sessions.EffectMoot
  · simp only [Traced.fromSessions, obligationEvent, h3, ↓reduceIte]
    obtain ⟨hi, hs⟩ := inner_table l u (mootEvent at_ f.moot)
    exact ⟨_, hi, hs, by simp [tableObligation, mootEvent]⟩
  simp only [Traced.fromSessions, obligationEvent, h1, h2, h3, ↓reduceIte, Option.toList_none]
  cases hd : deliveryRequest at_ f with
  | none => exact inner_pass u _
  | some d => exact inner_request u _ (deliveryRequest_not_wp hd)

theorem inner_fromDelivery (at_ : Time) (u : Traced) (f : DeliveryEffect) :
    ∃ Δ, Inner u (Traced.fromDeliveryOne Traced.request at_ u f) Δ ∧ (∀ c ∈ Δ, simple c = true) ∧
      Δ.filterMap tableObligation = [] := by
  unfold Traced.fromDeliveryOne
  by_cases hc : f.core = "delivery"
  · simp only [hc, ↓reduceIte]
    cases hd : sessionsRequest at_ f.delivery with
    | none => exact inner_pass u _
    | some e => exact inner_request u _ (sessionsRequest_not_wp hd)
  · simp only [hc, ↓reduceIte]
    exact inner_pass u _

/-! ## The parts of the exact routing -/

variable {l : SessionsLimits} {P : Sessions.State → Prop} {nc : Bool}

/-- What a part of the exact routing does from `t` to `t'`: it appends a log whose obligation events
are those of its calls of the sessions core, with no owner check and no request with a work point
made where `nc`; it keeps the queue's accounting, every effect passed out, and `TP P`. -/
structure Part (l : SessionsLimits) (P : Sessions.State → Prop) (nc : Bool) (t t' : Traced) : Prop where
  log : ∃ Δ, t'.log = t.log ++ Δ ∧ Bal l Δ ∧ (nc = true → ∀ c ∈ Δ, plain c = true)
  fifo : Fifo t → Fifo t'
  out : ∀ x ∈ t.c.out, x ∈ t'.c.out
  tp : TP P t → TP P t'

theorem Part.refl (t : Traced) : Part l P nc t t :=
  ⟨⟨[], by simp, by simp [Bal], by simp⟩, id, fun _ h => h, id⟩

theorem Part.trans {t t' t'' : Traced} (h1 : Part l P nc t t') (h2 : Part l P nc t' t'') : Part l P nc t t'' := by
  obtain ⟨⟨Δ1, hl1, hb1, hn1⟩, hf1, ho1, ht1⟩ := h1
  obtain ⟨⟨Δ2, hl2, hb2, hn2⟩, hf2, ho2, ht2⟩ := h2
  refine ⟨⟨Δ1 ++ Δ2, by rw [hl2, hl1, List.append_assoc], ?_, fun h c hc => ?_⟩, hf2 ∘ hf1,
    fun x hx => ho2 x (ho1 x hx), ht2 ∘ ht1⟩
  · unfold Bal at *
    rw [List.filterMap_append, List.flatMap_append, hb1, hb2]
  · rcases List.mem_append.1 hc with hc | hc
    · exact hn1 h c hc
    · exact hn2 h c hc

theorem Part.weaken {t t' : Traced} (h : Part l P true t t') : Part l P nc t t' :=
  ⟨let ⟨Δ, hl, hb, hn⟩ := h.log; ⟨Δ, hl, hb, fun _ => hn rfl⟩, h.fifo, h.out, h.tp⟩

/-- A call logged as `h`, then a fold of `quiet` entries from the composing state `c'`. -/
theorem part_of_block {t u : Traced} {c' : Composing} {h : Call} {Δ : List Call} (hi : Inner ⟨c', []⟩ u Δ)
    (hq : c'.queue = t.c.queue) (hout : ∀ x ∈ t.c.out, x ∈ c'.out)
    (hs : ∀ c ∈ Δ, quiet c = true) (hpl : nc = true → ∀ c ∈ Δ, plain c = true) (hbal : Bal l (h :: Δ))
    (hplain : nc = true → plain h = true) (hm : made? h = none) (ha : applied? h = none)
    (htp : TP P t → P u.c.s.sessions ∧ ∀ b e, h = .sessions b e → P b) :
    Part l P nc t ⟨u.c, t.log ++ h :: u.log⟩ := by
  have hlog : u.log = Δ := by simpa using hi.log
  rw [hlog]
  refine ⟨⟨h :: Δ, rfl, hbal, fun hn c hc => ?_⟩, fun hf => ?_, fun x hx => hi.out x (hout x hx), fun ht => ⟨(htp ht).1, ?_⟩⟩
  · rcases List.mem_cons.1 hc with rfl | hc
    · exact hplain hn
    · exact hpl hn c hc
  · unfold Fifo at hf ⊢
    rw [List.filterMap_append, List.filterMap_append, List.filterMap_cons, List.filterMap_cons, hm, ha,
      quiet_applied hs, hi.queue, hq, hf]
    simp
  · intro b e hm'
    rcases List.mem_append.1 hm' with hm' | hm'
    · exact ht.2 b e hm'
    · rcases List.mem_cons.1 hm' with hm' | hm'
      · exact (htp ht).2 b e hm'.symm
      · exact absurd hm' (quiet_not_sessions hs b e)

theorem sessions_part (hP : ∀ st e, P st → P (Sessions.step l.sessions st e).1) (t : Traced) (e : Sessions.Event) :
    Part l P true t (t.sessions Rules.exact l e) := by
  unfold Traced.sessions
  rw [Rules.exact_core, Rules.exact_fromSessions, Rules.exact_request]
  have hPe := hP t.c.s.sessions e
  have hobl : callObligations l (.sessions t.c.s.sessions e) =
      (Sessions.step l.sessions t.c.s.sessions e).2.filterMap
        (obligationEvent (Sessions.step l.sessions t.c.s.sessions e).1.now) := rfl
  generalize Sessions.step l.sessions t.c.s.sessions e = r at hPe hobl
  obtain ⟨next, out⟩ := r
  dsimp only
  obtain ⟨Δ, hi, hs, ho⟩ := fold_inner (inner_fromSessions l next.now) out
    ⟨{ t.c with s := { t.c.s with sessions := next } }, []⟩
  refine part_of_block hi rfl (fun _ h => h) (quiet_of_simple hs) (fun _ => simple_plain hs) ?_ (fun _ => rfl) rfl rfl
    fun h => ⟨by rw [hi.sessions]; exact hPe h.1, fun b e' he => by cases he; exact h.1⟩
  unfold Bal
  rw [List.filterMap_cons, List.flatMap_cons, hobl, quiet_obligations l (quiet_of_simple hs), ho, flatMap_toList]
  simp [tableObligation]

/-- A call of the delivery place, from `t'`, which differs from `t` only in the place's state. -/
theorem fromDelivery_part (t t' : Traced) (hl : t'.log = t.log) (hq : t'.c.queue = t.c.queue)
    (ho : t'.c.out = t.c.out) (hs' : t'.c.s.sessions = t.c.s.sessions) (b : DeliveryState) (e : DeliveryEvent)
    (out : List DeliveryEffect) : Part l P true t (Traced.fromDelivery Rules.exact (.delivery b e) t' out) := by
  unfold Traced.fromDelivery
  rw [Rules.exact_fromDelivery, Rules.exact_request, hl]
  obtain ⟨Δ, hi, hs, hob⟩ := fold_inner (inner_fromDelivery t'.c.s.delivery.delivery.now) out ⟨t'.c, []⟩
  refine part_of_block hi hq (fun x hx => ho ▸ hx) (quiet_of_simple hs) (fun _ => simple_plain hs) ?_ (fun _ => rfl)
    rfl rfl
    fun h => ⟨by rw [hi.sessions, hs']; exact h.1, fun b' e' he => by cases he⟩
  unfold Bal
  rw [List.filterMap_cons, List.flatMap_cons, quiet_obligations l (quiet_of_simple hs), hob]
  simp [tableObligation, callObligations]

theorem delivery_part (t : Traced) (e : DeliveryEvent) : Part l P true t (t.delivery Rules.exact l e) := by
  unfold Traced.delivery
  generalize stepDelivery l.delivery t.c.s.delivery e = r
  obtain ⟨next, out⟩ := r
  dsimp only
  refine fromDelivery_part t _ ?_ ?_ ?_ ?_ _ _ out <;> rfl

theorem apply_part (hP : ∀ st e, P st → P (Sessions.step l.sessions st e).1) (t : Traced) (r : Request) :
    Part l P true t (t.apply Rules.exact l r) := by
  cases r with
  | sessions e =>
    show Part l P true t (t.sessions Rules.exact l e)
    exact sessions_part hP t e
  | delivery e =>
    show Part l P true t (t.delivery Rules.exact l (deliveryCoreEvent e))
    exact delivery_part t _
  | tell at_ ref who to =>
    rw [show t.apply Rules.exact l (.tell at_ ref who to) =
      (match stepDelivery l.delivery (tellState t.c.s.delivery ref who) (tellEvent at_ ref who to) with
       | (next, out) => Traced.fromDelivery Rules.exact (.delivery (tellState t.c.s.delivery ref who) (tellEvent at_ ref who to))
          { t with c := { t.c with s := { t.c.s with delivery := next } } } out) from rfl]
    generalize stepDelivery l.delivery (tellState t.c.s.delivery ref who) (tellEvent at_ ref who to) = r
    obtain ⟨next, out⟩ := r
    dsimp only
    refine fromDelivery_part t _ ?_ ?_ ?_ ?_ _ _ out <;> rfl

theorem applied_part (t : Traced) (r : Request) (rs : List Request) (hq : t.c.queue = r :: rs) :
    Part l P true t ⟨{ t.c with queue := rs }, t.log ++ [.applied r]⟩ := by
  refine ⟨⟨[.applied r], rfl, by simp [Bal, tableObligation, callObligations], by simp [plain]⟩, fun hf => ?_,
    fun _ h => h, fun ht => ⟨ht.1, fun b e hm => ?_⟩⟩
  · unfold Fifo at hf ⊢
    simp only [List.filterMap_append, List.filterMap_cons, List.filterMap_nil, made?, applied?]
    rw [hf, hq]
    simp
  · simp only [List.mem_append, List.mem_singleton] at hm
    rcases hm with hm | hm
    · exact ht.2 b e hm
    · cases hm

theorem drain_part (hP : ∀ st e, P st → P (Sessions.step l.sessions st e).1) :
    ∀ (n : Nat) (t t' : Traced) (o : Option Nat), Traced.drain Rules.exact l n t = (t', o) → Part l P true t t'
  | 0, t, t', o, h => by
    unfold Traced.drain at h
    split at h <;> (cases h; exact Part.refl t)
  | n + 1, t, t', o, h => by
    unfold Traced.drain at h
    split at h
    · cases h; exact Part.refl t
    · rename_i r rs hq
      exact (applied_part t r rs hq).trans ((apply_part hP _ r).trans (drain_part hP n _ t' o h))

theorem drain_queue : ∀ (n : Nat) (t t' : Traced) (f : Nat), Traced.drain Rules.exact l n t = (t', some f) →
    t'.c.queue = []
  | 0, t, t', f, h => by
    unfold Traced.drain at h
    split at h
    · rename_i hq; cases h; exact hq
    · cases h
  | n + 1, t, t', f, h => by
    unfold Traced.drain at h
    split at h
    · rename_i hq; cases h; exact hq
    · exact drain_queue n _ t' f h

/-- The owner check logs itself with the requests waiting, then the tellings it asks for. -/
theorem ownerCheck_fold (t : Traced) (at_ : Time) (ref : ID) :
    ∃ (c' : Composing) (u : Traced) (Δ : List Call), Inner ⟨c', []⟩ u Δ ∧ c'.queue = t.c.queue ∧
      (∀ x ∈ t.c.out, x ∈ c'.out) ∧ c'.s.sessions = t.c.s.sessions ∧ (∀ c ∈ Δ, simple c = true) ∧
      Δ.filterMap tableObligation = [] ∧
      Traced.ownerCheck Rules.exact l t at_ ref = ⟨u.c, t.log ++ .check at_ ref t.c.queue.length :: u.log⟩ := by
  unfold Traced.ownerCheck
  rw [Rules.exact_request]
  generalize stepTable l.delivery.table t.c.s.delivery.table (ownerCheckEvent at_ ref) = p
  obtain ⟨tb, out⟩ := p
  dsimp only
  obtain ⟨Δ, hi, hs, ho⟩ := fold_inner (o := fun _ => [])
    (g := fun t h => if h.kind = "owner_notice" then Traced.request t (.tell at_ h.ref "owner" h.to) else t.passTable h)
    (fun u h => by
      try dsimp only
      split
      · exact inner_request u _ rfl
      · exact inner_passTable u h) out
    ⟨{ t.c with s := { t.c.s with delivery := { t.c.s.delivery with table := tb } } }, []⟩
  exact ⟨_, _, Δ, hi, rfl, fun _ h => h, rfl, hs, by rw [ho]; simp, rfl⟩

theorem ownerCheck_part (t : Traced) (at_ : Time) (ref : ID) :
    Part l P false t (Traced.ownerCheck Rules.exact l t at_ ref) := by
  obtain ⟨c', u, Δ, hi, hq, ho, hs', hs, hob, heq⟩ := ownerCheck_fold (l := l) t at_ ref
  rw [heq]
  refine part_of_block hi hq ho (quiet_of_simple hs) (fun h => by cases h) ?_ (fun h => by cases h) rfl rfl
    fun ht => ⟨by rw [hi.sessions, hs']; exact ht.1, fun b e h => by cases h⟩
  unfold Bal
  rw [List.filterMap_cons, List.flatMap_cons, quiet_obligations l (quiet_of_simple hs), hob]
  simp [tableObligation, callObligations]

theorem checksThen_part (hP : ∀ st e, P st → P (Sessions.step l.sessions st e).1) :
    ∀ (ks : List (Time × ID)) (t : Traced) (f : Nat) (t' : Traced) (o : Option Nat),
      Traced.checksThen Rules.exact l ks t f = (t', o) → Part l P false t t'
  | [], t, f, t', o, h => by
    unfold Traced.checksThen at h
    cases h; exact Part.refl t
  | (at_, ref) :: ks, t, f, t', o, h => by
    unfold Traced.checksThen at h
    have h1 := ownerCheck_part (l := l) (P := P) t at_ ref
    split at h
    · rename_i t2 f2 hd
      exact (h1.trans (drain_part hP f _ _ _ hd).weaken).trans (checksThen_part hP ks t2 f2 t' o h)
    · rename_i t2 hd
      cases h
      exact h1.trans (drain_part hP f _ _ _ hd).weaken

theorem inner_made (u : Traced) (r : Request) : Inner u (u.request r) [.made r] :=
  ⟨rfl, rfl, rfl, fun x hx => by simp [Traced.request, Composing.request, hx]⟩

theorem inner_passTable0 (u : Traced) (g : TableEffect) : Inner u (u.passTable g) [] :=
  ⟨by simp [Traced.passTable], by simp [Traced.passTable, Composing.passTable, Composing.pass], rfl,
    fun y hy => by simp [Traced.passTable, Composing.passTable, Composing.pass, hy]⟩

/-- A request made. -/
def isMade : Call → Bool
  | .made _ => true
  | _ => false

theorem quiet_of_made {Δ : List Call} (h : ∀ c ∈ Δ, isMade c = true) : ∀ c ∈ Δ, quiet c = true := by
  intro c hc
  have := h c hc
  cases c <;> simp_all [isMade, quiet]

theorem made_obligations {Δ : List Call} (h : ∀ c ∈ Δ, isMade c = true) : Δ.filterMap tableObligation = [] := by
  rw [List.filterMap_eq_nil_iff]
  intro c hc
  have := h c hc
  cases c <;> simp_all [isMade, tableObligation]

/-- One effect of the point event's table step: a request, or an effect passed out. -/
theorem inner_atPoint (at_ : Time) (u : Traced) (ks : List (Time × ID)) (g : TableEffect) :
    ∃ Δ, Inner u (Traced.atPoint Traced.request at_ (u, ks) g).1 Δ ∧ ∀ c ∈ Δ, isMade c = true := by
  unfold Traced.atPoint
  dsimp only
  repeat' split
  all_goals first
    | exact ⟨_, inner_made u _, by simp [isMade]⟩
    | exact ⟨_, inner_passTable0 u g, by simp⟩

theorem fold_atPoint (at_ : Time) : ∀ (xs : List TableEffect) (p : Traced × List (Time × ID)),
    ∃ Δ, Inner p.1 (xs.foldl (Traced.atPoint Traced.request at_) p).1 Δ ∧ ∀ c ∈ Δ, isMade c = true
  | [], p => ⟨[], Inner.refl _, by simp⟩
  | x :: xs, ⟨u, ks⟩ => by
    obtain ⟨Δ1, h1, s1⟩ := inner_atPoint at_ u ks x
    obtain ⟨Δ2, h2, s2⟩ := fold_atPoint at_ xs (Traced.atPoint Traced.request at_ (u, ks) x)
    refine ⟨Δ1 ++ Δ2, h1.trans h2, fun c hc => ?_⟩
    rcases List.mem_append.1 hc with hc | hc
    · exact s1 c hc
    · exact s2 c hc

theorem point_part (t : Traced) (e : TableEvent) (he : e.kind = "point") :
    Part l P false t (Traced.point Rules.exact l t e).1 := by
  unfold Traced.point
  rw [Rules.exact_atPoint, Rules.exact_request]
  generalize stepTable l.delivery.table t.c.s.delivery.table e = p
  obtain ⟨tb, out⟩ := p
  dsimp only
  obtain ⟨Δ, hi, hs⟩ := fold_atPoint e.at_ out
    (⟨{ t.c with s := { t.c.s with delivery := { t.c.s.delivery with table := tb } } }, []⟩, [])
  refine part_of_block hi rfl (fun _ h => h) (quiet_of_made hs) (fun h => by cases h) ?_ (fun h => by cases h)
    rfl rfl fun ht => ⟨by rw [hi.sessions]; exact ht.1, fun b e h => by cases h⟩
  unfold Bal
  rw [List.filterMap_cons, List.flatMap_cons, quiet_obligations l (quiet_of_made hs), made_obligations hs]
  simp [tableObligation, callObligations, he]

theorem start_part (hP : ∀ st e, P st → P (Sessions.step l.sessions st e).1) (s : SessionsState) (e : SessionsEvent) :
    Part l P false ⟨⟨s, [], []⟩, []⟩ (Traced.start Rules.exact l s e).1 := by
  by_cases h1 : e.kind = "sessions"
  · simp only [Traced.start, ite_eq_left h1]
    exact (sessions_part hP _ _).weaken
  by_cases h2 : e.kind = "delivery"
  · simp only [Traced.start, ite_eq_right h1, ite_eq_left h2]
    exact (delivery_part _ _).weaken
  by_cases h3 : e.kind = "point"
  · by_cases h4 : e.point.kind = "point"
    · simp only [Traced.start, ite_eq_right h1, ite_eq_right h2, ite_eq_left h3, ite_eq_left h4]
      exact point_part _ _ h4
    · simp only [Traced.start, ite_eq_right h1, ite_eq_right h2, ite_eq_left h3, ite_eq_right h4]
      split <;> exact Part.refl _
  · simp only [Traced.start, ite_eq_right h1, ite_eq_right h2, ite_eq_right h3]
    exact Part.refl _

/-- The routed step, from its start, as a `Part`: refused, it answers the state it started from. -/
theorem top_part (hP : ∀ st e, P st → P (Sessions.step l.sessions st e).1) (s : SessionsState) (e : SessionsEvent) :
    ∃ t', (stepSessionsTraced l s e).2 = t'.log ∧ Part l P false ⟨⟨s, [], []⟩, []⟩ t' ∧
      ((stepSessionsTraced l s e).1 = (s, [overflowEffect l s]) ∨ (stepSessionsTraced l s e).1 = (t'.c.s, t'.c.out)) := by
  have hst := start_part hP s e
  unfold stepSessionsTraced stepSessionsTracedBy
  generalize Traced.start Rules.exact l s e = p at hst
  obtain ⟨t, checks⟩ := p
  dsimp only at hst ⊢
  generalize hd : Traced.drain Rules.exact l (l.fuel s) t = d
  obtain ⟨t1, o⟩ := d
  have h1 := drain_part hP _ t t1 o hd
  cases o with
  | none => exact ⟨t1, rfl, hst.trans h1.weaken, .inl rfl⟩
  | some f =>
    dsimp only
    generalize hc : Traced.checksThen Rules.exact l checks t1 f = q
    obtain ⟨t2, o'⟩ := q
    have h2 := checksThen_part hP checks t1 f t2 o' hc
    cases o' with
    | none => exact ⟨t2, rfl, (hst.trans h1.weaken).trans h2, .inl rfl⟩
    | some _ => exact ⟨t2, rfl, (hst.trans h1.weaken).trans h2, .inr rfl⟩

/-! ## The work points of a point event -/

/-- A step that is not refused drained its queue and ran each owner check it owed. -/
theorem not_refused {l : SessionsLimits} {s : SessionsState} {e : SessionsEvent}
    (hnr : (stepSessionsTraced l s e).1.2 ≠ [overflowEffect l s]) :
    ∃ t0 checks t1 f t2 f', Traced.start Rules.exact l s e = (t0, checks) ∧
      Traced.drain Rules.exact l (l.fuel s) t0 = (t1, some f) ∧
      Traced.checksThen Rules.exact l checks t1 f = (t2, some f') ∧
      stepSessionsTraced l s e = ((t2.c.s, t2.c.out), t2.log) := by
  unfold stepSessionsTraced stepSessionsTracedBy at hnr ⊢
  generalize Traced.start Rules.exact l s e = p at hnr ⊢
  obtain ⟨t0, checks⟩ := p
  dsimp only at hnr ⊢
  generalize hd : Traced.drain Rules.exact l (l.fuel s) t0 = d at hnr ⊢
  obtain ⟨t1, o⟩ := d
  cases o with
  | none => exact absurd rfl hnr
  | some f =>
    dsimp only at hnr ⊢
    generalize hc : Traced.checksThen Rules.exact l checks t1 f = q at hnr ⊢
    obtain ⟨t2, o'⟩ := q
    cases o' with
    | none => exact absurd rfl hnr
    | some f' => exact ⟨t0, checks, t1, f, t2, f', rfl, hd, hc, rfl⟩

theorem checksThen_one {a : Time} {ref : ID} {t t2 : Traced} {f f' : Nat}
    (h : Traced.checksThen Rules.exact l [(a, ref)] t f = (t2, some f')) :
    Traced.drain Rules.exact l f (Traced.ownerCheck Rules.exact l t a ref) = (t2, some f') := by
  unfold Traced.checksThen at h
  generalize Traced.drain Rules.exact l f (Traced.ownerCheck Rules.exact l t a ref) = d at h ⊢
  obtain ⟨t3, o⟩ := d
  cases o with
  | none => simp at h
  | some f3 =>
    simp only [Traced.checksThen, Prod.mk.injEq, Option.some.injEq] at h
    rw [h.1, h.2]

theorem checksThen_nil {t t2 : Traced} {f f' : Nat} (h : Traced.checksThen Rules.exact l [] t f = (t2, some f')) :
    t2 = t := by
  simp only [Traced.checksThen, Prod.mk.injEq] at h
  exact h.1.symm

theorem count_applied (r : Request) : ∀ L : List Call, L.count (.applied r) = (L.filterMap applied?).count r
  | [] => rfl
  | c :: L => by
    rw [List.count_cons, List.filterMap_cons, count_applied r L]
    cases c <;> simp [applied?, List.count_cons]

theorem count_check_plain {Δ : List Call} (h : ∀ c ∈ Δ, plain c = true) (a : Time) (ref : ID) (w : Nat) :
    Δ.count (.check a ref w) = 0 :=
  List.count_eq_zero.2 fun hm => by simpa [plain] using h _ hm

theorem countP_check_plain {Δ : List Call} (h : ∀ c ∈ Δ, plain c = true) (ref : ID) :
    Δ.countP (isCheckOf ref) = 0 :=
  List.countP_eq_zero.2 fun c hc hck => by
    have := h c hc
    cases c <;> simp_all [plain, isCheckOf]

theorem count_made_plain {Δ : List Call} (h : ∀ c ∈ Δ, plain c = true) {r : Request} (hr : wp r = true) :
    (Δ.filterMap made?).count r = 0 :=
  List.count_eq_zero.2 fun hm => by
    obtain ⟨c, hc, hcm⟩ := List.mem_filterMap.1 hm
    have := h c hc
    cases c <;> simp_all [made?, plain]

/-- A point event's table step answers at most one effect. -/
theorem stepTable_point (tl : Limits) (tb : Table) (ev : TableEvent) (he : ev.kind = "point") :
    (stepTable tl tb ev).2 = [] ∨ ∃ g, (stepTable tl tb ev).2 = [g] := by
  have h : stepTable tl tb ev = stepPoint tb ev.at_ ev.ref ev.point := by
    unfold stepTable
    simp [he]
  rw [h]
  unfold stepPoint
  split
  · split
    · exact .inr ⟨_, rfl⟩
    · split
      · exact .inr ⟨_, rfl⟩
      · split
        · exact .inr ⟨_, rfl⟩
        · exact .inl rfl
  · exact .inl rfl

/-- The composing state the point event's table step leaves, before its effects. -/
def pointBase (t : Traced) (tb : Table) : Traced :=
  ⟨{ t.c with s := { t.c.s with delivery := { t.c.s.delivery with table := tb } } }, []⟩

theorem point_one (t : Traced) (ev : TableEvent) (tb : Table) (g : TableEffect)
    (h : stepTable l.delivery.table t.c.s.delivery.table ev = (tb, [g])) :
    Traced.point Rules.exact l t ev =
      ({ c := (Traced.atPoint Traced.request ev.at_ (pointBase t tb, []) g).1.c,
         log := t.log ++ .table ev :: (Traced.atPoint Traced.request ev.at_ (pointBase t tb, []) g).1.log },
       (Traced.atPoint Traced.request ev.at_ (pointBase t tb, []) g).2) := by
  unfold Traced.point
  rw [Rules.exact_atPoint, Rules.exact_request, h]
  rfl

theorem atPoint_wait (at_ : Time) (u : Traced) (ks : List (Time × ID)) (g : TableEffect)
    (hk : g.kind = "work_point") (hw : g.ref.kind = Sessions.KindWait) :
    Traced.atPoint Traced.request at_ (u, ks) g =
      (u.request (.sessions (sessionsWorkPoint at_ g.ref)), ks ++ [(at_, g.ref)]) := by
  have hd : ¬ (g.kind = "work_point" ∧ (g.ref.kind = Delivery.KindDeliver ∨ g.ref.kind = Delivery.KindNotice)) := by
    rw [hw]
    exact fun h => by rcases h.2 with h | h <;> exact absurd h (by decide)
  unfold Traced.atPoint
  dsimp only
  rw [ite_eq_right hd, ite_eq_left ⟨hk, hw⟩]

theorem atPoint_deliver (at_ : Time) (u : Traced) (ks : List (Time × ID)) (g : TableEffect)
    (hk : g.kind = "work_point") (hd : g.ref.kind = Delivery.KindDeliver ∨ g.ref.kind = Delivery.KindNotice) :
    Traced.atPoint Traced.request at_ (u, ks) g =
      (u.request (.delivery (deliveryWorkPoint at_ g.ref)), ks ++ [(at_, g.ref)]) := by
  unfold Traced.atPoint
  dsimp only
  rw [ite_eq_left ⟨hk, hd⟩]

theorem atPoint_other (at_ : Time) (u : Traced) (ks : List (Time × ID)) (g : TableEffect)
    (hk : g.kind = "work_point") (hs : sessionsKind g.ref.kind = false) :
    Traced.atPoint Traced.request at_ (u, ks) g = (u.passTable g, ks) := by
  simp only [sessionsKind, Bool.or_eq_false_iff, decide_eq_false_iff_not] at hs
  obtain ⟨⟨h1, h2⟩, h3⟩ := hs
  unfold Traced.atPoint
  dsimp only
  rw [ite_eq_right (fun h => by rcases h.2 with h | h <;> contradiction), ite_eq_right (fun h => h3 h.2),
    ite_eq_right (by rw [hk]; decide), ite_eq_right (by rw [hk]; decide)]

/-- A work point applied once, then its owner check once, with no request waiting, after it. -/
theorem routed_one {ev : TableEvent} {r : Request} (hr : wp r = true) {t0 t1 t2 : Traced} {a : Time} {ref : ID}
    {n f f' : Nat} (h0log : t0.log = [.table ev, .made r]) (h0q : t0.c.queue = [r])
    (hd : Traced.drain Rules.exact l n t0 = (t1, some f))
    (hc : Traced.drain Rules.exact l f (Traced.ownerCheck Rules.exact l t1 a ref) = (t2, some f')) :
    t2.log.count (.applied r) = 1 ∧ t2.log.count (.check a ref 0) = 1 ∧
      t2.log.idxOf (.applied r) < t2.log.idxOf (.check a ref 0) := by
  obtain ⟨⟨Δ1, hl1, -, hn1⟩, hf1, -, -⟩ := drain_part (P := fun _ => True) (fun _ _ _ => trivial) n t0 t1 _ hd
  have hq1 := drain_queue n t0 t1 f hd
  have hfi1 := hf1 (by unfold Fifo; rw [h0log, h0q]; rfl)
  obtain ⟨c', u, Δc, hi, -, -, -, hsc, -, heqo⟩ := ownerCheck_fold (l := l) t1 a ref
  have hpo := ownerCheck_part (P := fun _ => True) (l := l) t1 a ref
  obtain ⟨⟨Δ2, hl2, -, hn2⟩, hf2, -, -⟩ :=
    drain_part (P := fun _ => True) (fun _ _ _ => trivial) f _ t2 _ hc
  have hq2 := drain_queue f _ t2 f' hc
  have hfi2 := hf2 (hpo.fifo hfi1)
  have hulog : u.log = Δc := by simpa using hi.log
  have hl1' : t1.log = [.table ev, .made r] ++ Δ1 := by rw [hl1, h0log]
  have hlog : t2.log = t1.log ++ .check a ref 0 :: (Δc ++ Δ2) := by
    rw [hl2, heqo]
    simp [hulog, hq1]
  unfold Fifo at hfi1 hfi2
  rw [hq1, List.append_nil] at hfi1
  rw [hq2, List.append_nil] at hfi2
  have hnc : Call.check a ref 0 ∉ t1.log := by
    rw [hl1']
    intro hm
    rcases List.mem_append.1 hm with hm | hm
    · simp at hm
    · simpa [plain] using hn1 rfl _ hm
  refine ⟨?_, ?_, ?_⟩
  · rw [count_applied, ← hfi2, hlog, hl1']
    simp only [List.filterMap_append, List.filterMap_cons, List.filterMap_nil, made?, List.count_append,
      count_made_plain (hn1 rfl) hr, count_made_plain (simple_plain hsc) hr, count_made_plain (hn2 rfl) hr]
    simp
  · rw [hlog, List.count_append, List.count_cons, List.count_append, List.count_eq_zero.2 hnc,
      count_check_plain (simple_plain hsc), count_check_plain (hn2 rfl)]
    simp
  · have hmem : Call.applied r ∈ t1.log := by
      have : r ∈ t1.log.filterMap made? := by rw [hl1']; simp [made?]
      rw [hfi1] at this
      obtain ⟨c, hc, hca⟩ := List.mem_filterMap.1 this
      cases c <;> simp_all [applied?]
    rw [hlog, List.idxOf_append, ite_eq_left hmem, List.idxOf_append, ite_eq_right hnc, List.idxOf_cons_self]
    have := List.idxOf_lt_length_of_mem hmem
    omega

/-- One owner check after the drain: the log holds it once. -/
theorem check_once {t1 t2 : Traced} {a : Time} {ref : ID} {f f' : Nat} (h1 : t1.log.countP (isCheckOf ref) = 0)
    (hc : Traced.drain Rules.exact l f (Traced.ownerCheck Rules.exact l t1 a ref) = (t2, some f')) :
    t2.log.countP (isCheckOf ref) = 1 := by
  obtain ⟨c', u, Δc, hi, -, -, -, hsc, -, heqo⟩ := ownerCheck_fold (l := l) t1 a ref
  obtain ⟨⟨Δ2, hl2, -, hn2⟩, -, -, -⟩ := drain_part (P := fun _ => True) (fun _ _ _ => trivial) f _ t2 _ hc
  have hulog : u.log = Δc := by simpa using hi.log
  rw [hl2, heqo]
  simp only [hulog, List.countP_append, List.countP_cons, h1, countP_check_plain (simple_plain hsc),
    countP_check_plain (hn2 rfl)]
  simp [isCheckOf]

end SessionsRoutes

open SessionsRoutes in
/-- `sessions_reach_of_routed`: every sessions state the routed step reaches from the empty composed
state is a state the sessions core reaches: each part of the routing changes it only by
`Sessions.step`, and a refused step keeps the state it started from. -/
theorem sessions_reach_of_routed (l : SessionsLimits) (s : SessionsState) :
    SessionsReach l s → Sessions.Reach Sessions.step l.sessions s.sessions := by
  intro h
  induction h with
  | init => exact .init
  | step e _ ih =>
    rename_i s _
    obtain ⟨t', -, hp, hr⟩ := top_part (l := l) (P := Sessions.Reach Sessions.step l.sessions)
      (fun _ e h => .step e h) s e
    rw [← stepSessionsTraced_eq]
    rcases hr with hr | hr <;> rw [hr]
    · exact ih
    · exact (hp.tp ⟨ih, fun _ _ hm => by simp at hm⟩).1

open SessionsRoutes in
/-- `routed_sessions_obligations`: in every routed step, the Opens, Closes and Moots the routing gives
the table are, in order, those of the sessions core's calls, each at its call's next time; and from
every state the routed step reaches, each Open names a work limit and each Moot a withdrawal, since
every call of the sessions core starts from a state the core reaches. -/
theorem logReplays_exact (l : SessionsLimits) (s : SessionsState) (e : SessionsEvent) :
    LogReplays stepSessionsTraced l s e := by
  unfold LogReplays
  rw [stepSessionsTraced_eq]
  exact stepSessionsTraced_replays l s e

open SessionsRoutes in
/-- `routed_sessions_obligations`: in every routed step, the log is the step; the Opens, Closes and
Moots the routing gives the table are, in order, those of the sessions core's calls, each at its
call's next time; and from every state the routed step reaches, each Open names a work limit and each
Moot a withdrawal, since every call of the sessions core starts from a state the core reaches. -/
theorem routed_sessions_obligations : RoutedObligations stepSessionsTraced := by
  intro l s e
  refine ⟨logReplays_exact l s e, ?_⟩
  obtain ⟨t', hlog, hp, -⟩ := top_part (l := l) (P := Sessions.Reach Sessions.step l.sessions)
    (fun _ e h => .step e h) s e
  obtain ⟨⟨Δ, hl, hb, -⟩, -, -, ht⟩ := hp
  simp only [List.nil_append] at hl
  rw [hlog, hl]
  refine ⟨hb, fun hs ev hev => ?_⟩
  have hcalls := (ht ⟨sessions_reach_of_routed l s hs, fun _ _ hm => by simp at hm⟩).2
  rw [hl] at hcalls
  unfold Bal at hb
  rw [hb] at hev
  obtain ⟨c, hc, hevc⟩ := List.mem_flatMap.1 hev
  cases c with
  | sessions b e' =>
    have hr := hcalls b e' hc
    obtain ⟨x, hx, hex⟩ := List.mem_filterMap.1 hevc
    unfold obligationEvent at hex
    split at hex
    · rename_i hk
      cases hex
      exact ⟨fun _ => sessions_opens_valid _ _ _ _ hr x hx hk, fun h => by simp [openEvent] at h⟩
    · split at hex
      · cases hex
        exact ⟨fun h => by simp [closeEvent] at h, fun h => by simp [closeEvent] at h⟩
      · split at hex
        · rename_i hk
          cases hex
          exact ⟨fun h => by simp [mootEvent] at h, fun _ => sessions_moots_withdraw _ _ _ hr x hx hk⟩
        · cases hex
  | _ => simp [callObligations] at hevc

open SessionsRoutes in
/-- `routed_work_points`: in every routed step that is not refused, at a point event, each work point
the table answers of a declared wait is applied to the sessions core exactly once, and its owner check
runs exactly once after it, with no request waiting; of a `deliver` or `notice` obligation likewise to
the delivery place; of any other kind it passes out with no owner check. The runner's owner check of
another core's obligation runs exactly once, and of the step's own kinds never. -/
theorem routed_work_points : RoutedWorkPoints stepSessionsTraced := by
  intro l s e
  refine ⟨logReplays_exact l s e, fun hnr he => ?_⟩
  obtain ⟨t0, checks, t1, f, t2, f', hst, hd, hc, heq⟩ := not_refused hnr
  simp only [heq]
  have hns : ¬ e.kind = "sessions" := by rw [he]; decide
  have hnd : ¬ e.kind = "delivery" := by rw [he]; decide
  have hp1 := drain_part (P := fun _ => True) (fun _ _ _ => trivial) _ t0 t1 _ hd
  refine ⟨fun hp g hg hk => ?_, fun ho => ?_⟩
  · have hstart : Traced.start Rules.exact l s e = Traced.point Rules.exact l ⟨⟨s, [], []⟩, []⟩ e.point := by
      simp only [Traced.start, ite_eq_right hns, ite_eq_right hnd, ite_eq_left he, ite_eq_left hp]
    obtain ⟨tb, hout⟩ : ∃ tb, stepTable l.delivery.table s.delivery.table e.point = (tb, [g]) := by
      rcases stepTable_point l.delivery.table s.delivery.table e.point hp with h | ⟨g', h⟩
      · rw [h] at hg; simp at hg
      · rw [h, List.mem_singleton] at hg
        subst hg
        exact ⟨_, by rw [← h]⟩
    rw [hstart, point_one (l := l) ⟨⟨s, [], []⟩, []⟩ e.point tb g hout] at hst
    refine ⟨fun hw => ?_, fun hdk => ?_, fun hsk => ?_⟩
    · rw [atPoint_wait _ _ _ g hk hw, Prod.mk.injEq] at hst
      obtain ⟨rfl, rfl⟩ := hst
      exact routed_one (ev := e.point) (by simp [wp, sessionsWorkPoint]) (by simp [Traced.request, pointBase])
        (by simp [Traced.request, Composing.request, pointBase]) hd (checksThen_one hc)
    · rw [atPoint_deliver _ _ _ g hk hdk, Prod.mk.injEq] at hst
      obtain ⟨rfl, rfl⟩ := hst
      exact routed_one (ev := e.point) (by simp [wp, deliveryWorkPoint]) (by simp [Traced.request, pointBase])
        (by simp [Traced.request, Composing.request, pointBase]) hd (checksThen_one hc)
    · rw [atPoint_other _ _ _ g hk hsk, Prod.mk.injEq] at hst
      obtain ⟨rfl, rfl⟩ := hst
      obtain rfl := checksThen_nil hc
      obtain ⟨⟨Δ1, hl1, -, hn1⟩, -, ho1, -⟩ := hp1
      refine ⟨ho1 _ (by simp [Traced.passTable, Composing.passTable, Composing.pass, pointBase]), ?_⟩
      rw [hl1]
      simp [countP_check_plain (hn1 rfl), isCheckOf, Traced.passTable, pointBase]
  · have hnp : ¬ e.point.kind = "point" := by rw [ho]; decide
    obtain ⟨⟨Δ1, hl1, -, hn1⟩, -, -, -⟩ := hp1
    by_cases hk : sessionsKind e.point.ref.kind = false
    · have hstart : Traced.start Rules.exact l s e = (⟨⟨s, [], []⟩, []⟩, [(e.point.at_, e.point.ref)]) := by
        simp only [Traced.start, ite_eq_right hns, ite_eq_right hnd, ite_eq_left he, ite_eq_right hnp,
          ite_eq_left (And.intro ho hk)]
      rw [hstart, Prod.mk.injEq] at hst
      obtain ⟨rfl, rfl⟩ := hst
      rw [hk]
      simp only [Bool.false_eq_true, ↓reduceIte]
      exact check_once (by rw [hl1]; simpa using countP_check_plain (hn1 rfl) _) (checksThen_one hc)
    · have hstart : Traced.start Rules.exact l s e = (⟨⟨s, [], []⟩, []⟩, []) := by
        simp only [Traced.start, ite_eq_right hns, ite_eq_right hnd, ite_eq_left he, ite_eq_right hnp,
          ite_eq_right (fun h : _ ∧ _ => hk h.2)]
      rw [hstart, Prod.mk.injEq] at hst
      obtain ⟨rfl, rfl⟩ := hst
      obtain rfl := checksThen_nil hc
      simp only [Bool.not_eq_false] at hk
      rw [hk, hl1]
      simpa using countP_check_plain (hn1 rfl) _

/-- info: 'Daemon.sessions_reach_of_routed' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms sessions_reach_of_routed
/-- info: 'Daemon.routed_sessions_obligations' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms routed_sessions_obligations
/-- info: 'Daemon.routed_work_points' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms routed_work_points

end Daemon
