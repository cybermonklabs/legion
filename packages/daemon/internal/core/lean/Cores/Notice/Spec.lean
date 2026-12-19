import Cores.Notice.Step

/-!
# The notice core's guarantees, stated from the spec

Each statement is a proposition over a step function of the core's shape (`StepFn`), so the model's
proof and a planted fault's refutation state the same thing. Each quantifies over every `Limits`
(every keep, 0 included) and over every state and every event, or over every run from the empty
state. The predicates they use are written from the spec, not from the step: `Takes` is R14's
eligibility with R42's start, `MayWait` is where a notice may wait, `MovesOn` is the move onto the
issue page with its alert, `Ends` is how a notice may leave the core.

The guarantee, as the owner's answer of 2026-12-19 and LEGION's rulings of 00:49Z and 00:52-00:59Z
set it (dispatch://INFRA-3570/ask/fb707f6b-8ac2-4358-a1b5-74b32d43ce39): each notice reaches exactly
one of two places, its recipient or its issue page with one alert, and no agent carries it, the
controller included. The core no longer sends a notice to the controller as the next stage, and
writes nothing into the outage item; the controller is a recipient only of a notice addressed to it.

- `NoticeReachesSomeone` (R42 paragraph 4, R14 paragraph 1, design rows 20 and 22): a notice
  reaches one of the two places, within the bound.
- `ControllerNeverCarries` (new): every publish and every start of a notice goes to its own
  recipient, so no notice its recipient cannot take produces a publish to the controller.
- `MovedOnOnce` (new): each notice goes onto its issue page with one alert at most once, and
  nothing names it after that.
- `ControllerOnlyWhenDue` (R42 and R14): the issue page gets a notice only when they say so.
- `NoNoticeDropped` (R14: "No path refuses a notice or drops it on its own").
- `UpgradeNoticeNeverToController` (R42's upgrade exception).
- `NoStartForIneligible` (R14: "No notice starts a session for an issue that is not eligible").
- `IdsUnique`: the core holds one notice of each id in every state of a run; the per-step clauses
  that read a notice by its id assume it of the state before the step.
- `EscalatedAtMostOnce` and `ExactlyOneOnExpiry`: the at-most-once and exactly-one statements of
  LEGION's rule of 2026-12-18 04:39Z and 08:25Z (the core sends a notice on from its recipient on
  Envoy's dead letter of the recipient's copy, and at Envoy's keep plus its longest expiry lag where
  none comes): the controller gets a notice addressed to it at most once, and under Envoy's contract
  (`EnvoyKeeps`) no session of the recipient takes the notice after a move on the dead letter or at
  the bound; a take after the move happens only at the at-once move of a notice the core had
  already published, the two-clock case LEGION kept on 2026-12-18 07:39Z. `RecipientNotAfterMove`
  states the pair with no such case, and does not hold of the model (`Cores.Notice.ExactlyOne`).
  `ExactlyOneAtController`, the pair at the controller stage of a notice raised to a role, is gone
  with that stage: no notice raised to a role reaches the controller (`ControllerNeverCarries`), and
  `ExactlyOneOnExpiry` now covers every recipient, the controller included.
- `NoEscalationAfterTake` (LEGION, 2026-12-18 08:25Z): Envoy's receipt that a session took a kept
  copy ends the notice, so no bound sends it on afterwards.
- `NoMoveWhileAwaiting` (#10368): a notice whose current publish has no answer stays put.
- `KeptWithinBound` (#10368's fault `core-bound-from-sent`, LEGION's fix of 2026-12-18): no copy
  Envoy keeps for a notice outlives that notice's bound, because each publish asks for the keep
  left of the first publish, floored to Envoy's grain.
- `KeepInGrains` (Envoy takes `keep_for` only in whole minutes, from one minute up): under limits
  whose keep is a whole number of grains, each keep a publish asks for is a whole number of grains,
  at least one.
-/

namespace Notice

abbrev StepFn := Limits → State → Event → State × List Effect

/-- The state after each event of `evs` in turn, under `step`. -/
def runOf (step : StepFn) (l : Limits) : State → List Event → State
  | s, [] => s
  | s, e :: es => runOf step l (step l s e).1 es

/-- The state before event `k` of `evs`, from the empty state. -/
def stateAt (step : StepFn) (l : Limits) (evs : List Event) (k : Nat) : State :=
  runOf step l State.init (evs.take k)

/-- The effects of event `i` of `evs`. -/
def effectsAt (step : StepFn) (l : Limits) (evs : List Event) (i : Nat) : List Effect :=
  match evs[i]? with
  | some e => (step l (stateAt step l evs i) e).2
  | none => []

/-- The notice of id `n` before event `k` of `evs`. -/
def heldAt (step : StepFn) (l : Limits) (evs : List Event) (k : Nat) (n : Id) : Option Notice :=
  find n (stateAt step l evs k).notices

/-- R7 of INFRA-6532, "Time": "Runner time never goes back". -/
def Monotone (evs : List Event) : Prop :=
  ∀ (a b : Nat) (ea eb : Event), a ≤ b → evs[a]? = some ea → evs[b]? = some eb → ea.time ≤ eb.time

/-- `h` takes a notice: its issue is eligible (R14: "the step sends the notice to an eligible
owner's running session, or starts an eligible owner that has no running session"), and its
session runs or Legion can start one (the owner's answer of 2026-12-19: "When Legion cannot start
the agent that a notice is for", the notice goes on the issue page). -/
def Takes (h : Holder) : Prop := h.eligible = true ∧ (h.state = .running ∨ h.state = .startable)

instance (h : Holder) : Decidable (Takes h) := by unfold Takes; infer_instance

/-- A notice of kind `k` may wait at target `t` in `s`: `t`'s holder takes it, and an upgrade
notice never waits at the controller (R42: "the controller gets no copy"). -/
def MayWait (s : State) (t : Target) (k : Kind) : Prop :=
  Takes (holderOf s t) ∧ ¬ (k = .upgrade ∧ t = .controller)

instance (s : State) (t : Target) (k : Kind) : Decidable (MayWait s t k) := by
  unfold MayWait; infer_instance

/-- Whether `f` publishes notice `n` to the controller, whatever keep it asks Envoy for. -/
def Effect.escalates (n : Id) : Effect → Bool
  | .escalate m _ _ => m == n
  | _ => false

/-- Whether `f` publishes attempt `a` of notice `n` to the controller, whatever keep it asks for. -/
def Effect.escalatesAttempt (n : Id) (a : Nat) : Effect → Bool
  | .escalate m b _ => m == n && b == a
  | _ => false

/-- Whether `f` publishes notice `n` to role `r`, whatever keep it asks Envoy for. -/
def Effect.delivers (n : Id) (r : Role) : Effect → Bool
  | .deliver m q _ _ => m == n && q == r
  | _ => false

/-- Whether `f` publishes attempt `a` of notice `n` to role `r`, whatever keep it asks for. -/
def Effect.deliversAttempt (n : Id) (r : Role) (a : Nat) : Effect → Bool
  | .deliver m q b _ => m == n && q == r && b == a
  | _ => false

theorem deliversAttempt_eq {f : Effect} {n : Id} {r : Role} {a : Nat}
    (h : f.deliversAttempt n r a = true) : ∃ kf, f = .deliver n r a kf := by
  unfold Effect.deliversAttempt at h
  split at h
  · rename_i m q b kf
    simp at h
    obtain ⟨⟨rfl, rfl⟩, rfl⟩ := h
    exact ⟨kf, rfl⟩
  · simp at h

theorem escalatesAttempt_eq {f : Effect} {n : Id} {a : Nat}
    (h : f.escalatesAttempt n a = true) : ∃ kf, f = .escalate n a kf := by
  unfold Effect.escalatesAttempt at h
  split at h
  · rename_i m b kf
    simp at h
    obtain ⟨rfl, rfl⟩ := h
    exact ⟨kf, rfl⟩
  · simp at h

/-- The effects publish notice `n` to target `t` (R14: "it delivers the notice to the recipient"),
with a start of `t` for it where `t`'s holder `h` is one Legion can start (R14: "or starts an
eligible owner that has no running session"). -/
def PublishedTo (n : Id) (t : Target) (h : Holder) (effs : List Effect) : Prop :=
  (match t with
    | .role r => ∃ f ∈ effs, f.delivers n r = true
    | .controller => ∃ f ∈ effs, f.escalates n = true) ∧
  (h.eligible = true ∧ h.state = .startable → Effect.start n t ∈ effs)

instance (n : Id) (t : Target) (h : Holder) (effs : List Effect) :
    Decidable (PublishedTo n t h effs) := by
  unfold PublishedTo; split <;> infer_instance

/-- The effects move notice `n` on from its recipient: they write it on its issue as a Dispatch
message, and the deployment's alert route takes one alert of it (the owner's answer of 2026-12-19:
"On the issue page, with one post in #fleet-alerts, as upgrade notices do"; R42: "Legion writes such
a notice on the issue as a Dispatch message, and the deployment's alert route takes one alert of
it"). It is the move of every notice, whatever its kind and recipient. Restated from R42's order of
moves (a plain notice to the controller or into the outage item, an upgrade notice onto its issue):
no agent carries a notice, the controller included, so the controller and the outage item are no
longer places a notice goes. -/
def MovesOn (n : Id) (effs : List Effect) : Prop := Effect.issue n ∈ effs ∧ Effect.alert n ∈ effs

instance (n : Id) (effs : List Effect) : Decidable (MovesOn n effs) := by
  unfold MovesOn; infer_instance

/-- The effects hold the publish of `y`'s current attempt to its current target, whatever keep that
publish asks Envoy for. -/
def Sends (y : Notice) (effs : List Effect) : Prop :=
  match y.target with
  | .role r => ∃ f ∈ effs, f.deliversAttempt y.id r y.attempts = true
  | .controller => ∃ f ∈ effs, f.escalatesAttempt y.id y.attempts = true

instance (y : Notice) (effs : List Effect) : Decidable (Sends y effs) := by
  unfold Sends; split <;> infer_instance

/-- Event `e` tells that a session took `x` (design row 22): Envoy's take receipt, which Envoy sends
only once the holder's session consumer acknowledged the frame (LEGION, 2026-12-18 08:25Z; for
#10420, 15:35Z and 15:58Z: "a take receipt means delivered"; "Reached comes only from a take
receipt"). No publish answer does: a publish answered 200 `holder` (`Outcome.stored`) owes the
receipt. Restated from "Envoy's answer `reached` to its current publish, or the receipt": that
answer is the 200 `holder` answer, which the holder can lose before it acknowledges, so each
statement that names a take, as an escape or as a conclusion, now asks for the receipt. -/
def ReachedBy (e : Event) (x : Notice) : Prop :=
  match e with
  | .taken n _ _ => n = x.id
  | _ => False

instance (e : Event) (x : Notice) : Decidable (ReachedBy e x) := by
  unfold ReachedBy; split <;> infer_instance

/-- At event `m` of the run, Envoy's receipt tells that a session took notice `n`. -/
def ReachedAt (step : StepFn) (l : Limits) (evs : List Event) (m : Nat) (n : Id) : Prop :=
  match evs[m]?, heldAt step l evs m n with
  | some e, some x => ReachedBy e x
  | _, _ => False

instance (step : StepFn) (l : Limits) (evs : List Event) (m : Nat) (n : Id) :
    Decidable (ReachedAt step l evs m n) := by
  unfold ReachedAt; split <;> infer_instance

/-- At event `m` of the run, the target of notice `n` or the listener refused its current publish. -/
def RefusedAt (step : StepFn) (l : Limits) (evs : List Event) (m : Nat) (n : Id) : Prop :=
  match evs[m]?, heldAt step l evs m n with
  | some (.result n' a (.refused _) _), some x => n' = x.id ∧ a = x.attempts
  | _, _ => False

instance (step : StepFn) (l : Limits) (evs : List Event) (m : Nat) (n : Id) :
    Decidable (RefusedAt step l evs m n) := by
  unfold RefusedAt; split <;> infer_instance

/-- At event `m` of the run, Envoy's dead letter of the copy of notice `n` it kept for target `t`
came: Envoy dropped that copy, and no session took it (#10289's `keep_for`; LEGION, 2026-12-18
04:39Z for the recipient, 08:25Z for the controller). -/
def ExpiredAt (evs : List Event) (m : Nat) (n : Id) (t : Target) : Prop :=
  match evs[m]? with
  | some (.expired n' t' _) => n' = n ∧ t' = t
  | _ => False

instance (evs : List Event) (m : Nat) (n : Id) (t : Target) : Decidable (ExpiredAt evs m n t) := by
  unfold ExpiredAt; split <;> infer_instance

/-- Event `e` is Envoy's answer to `x`'s current publish. -/
def AnswerOf (e : Event) (x : Notice) : Prop :=
  match e with
  | .result n a _ _ => n = x.id ∧ a = x.attempts
  | _ => False

instance (e : Event) (x : Notice) : Decidable (AnswerOf e x) := by
  unfold AnswerOf; split <;> infer_instance

/-- At event `q` of the run, Envoy answers publish `a` of notice `n`. -/
def AnswerAt (evs : List Event) (q : Nat) (n : Id) (a : Nat) : Prop :=
  match evs[q]? with
  | some (.result m b _ _) => m = n ∧ b = a
  | _ => False

instance (evs : List Event) (q : Nat) (n : Id) (a : Nat) : Decidable (AnswerAt evs q n a) := by
  unfold AnswerAt; split <;> infer_instance

/-- Effect `g` of event `p`, where it is a publish (a delivery, or a publish to the controller), is
answered at an event after `p` and at or before `j`. -/
def AnsweredBy (evs : List Event) (p j : Nat) : Effect → Prop
  | .deliver n _ a _ | .escalate n a _ => ∃ q, q < j + 1 ∧ p < q ∧ AnswerAt evs q n a
  | _ => True

instance (evs : List Event) (p j : Nat) (g : Effect) : Decidable (AnsweredBy evs p j g) := by
  unfold AnsweredBy; split <;> infer_instance

/-- Event `j` of the run comes at or after event `p`, at or past `p`'s time plus `R`. -/
def ApartBy (evs : List Event) (p j : Nat) (R : Time) : Prop :=
  match evs[p]?, evs[j]? with
  | some ep, some ej => p ≤ j ∧ ep.time + R ≤ ej.time
  | _, _ => False

instance (evs : List Event) (p j : Nat) (R : Time) : Decidable (ApartBy evs p j R) := by
  unfold ApartBy; split <;> infer_instance

/-- The executor's answer bound, a contract of the runner and the executor: every publish the step
asks is answered within `R`. Each publish of the run, at event `p`, has Envoy's answer at an event
after `p` and at or before every event at or past `p`'s time plus `R`. The publish's own request
times out (`requestTimeout`, 10 s, `packages/daemon/internal/notify/notify.go:25`, the HTTP client's
`Timeout` at `:217` and `:228-229` on `origin/infra-3570/notice-core` `32d4468b`), and a timeout is
the answer `failed` (#9473's row `receipt_timeout` → `failed`; `notify.ErrNotDelivered`,
`notify.go:71-99`); the runner raises the answer as the notice's result (`settleOwed`,
`internal/daemon/notice_core.go:416-424`). After a daemon restart between a publish and its answer,
the runner's carry reads the lost answer as `held` (LEGION's rule (3), on the runner's side), so the
answer still comes. -/
def AnswersWithin (step : StepFn) (l : Limits) (evs : List Event) (R : Time) : Prop :=
  ∀ p, p < evs.length → ∀ j, j < evs.length → ApartBy evs p j R →
    ∀ g ∈ effectsAt step l evs p, AnsweredBy evs p j g

instance (step : StepFn) (l : Limits) (evs : List Event) (R : Time) :
    Decidable (AnswersWithin step l evs R) := by
  unfold AnswersWithin; infer_instance

/-- How held notice `x` may leave the core at event `e` with effects `effs` (R14: "No path refuses
a notice or drops it on its own"): Envoy's receipt tells that a session took it, or the step writes
it on its issue with its alert (`MovesOn`). A publish answered 200 `holder` is no such end (LEGION
for #10420, 2026-12-18 15:35Z). Restated from "a plain notice into the outage item, an upgrade
notice on its issue with its alert": every notice now leaves onto its issue page. -/
def Ends (x : Notice) (e : Event) (effs : List Effect) : Prop :=
  ReachedBy e x ∨ MovesOn x.id effs

instance (x : Notice) (e : Event) (effs : List Effect) : Decidable (Ends x e effs) := by
  unfold Ends; infer_instance

/-- The kind of notice `n` that a step from `s` at `e` acts on: the held notice's, else the
raise's. -/
def kindOf (s : State) (e : Event) (n : Id) : Option Kind :=
  match find n s.notices with
  | some x => some x.kind
  | none =>
    match e with
    | .raise m _ k _ => if m = n then some k else none
    | _ => none

/-- The recipient of notice `n` that a step from `s` at `e` acts on: the held notice's, else the
raise's. -/
def recipientOf (s : State) (e : Event) (n : Id) : Option Target :=
  match find n s.notices with
  | some x => some x.to
  | none =>
    match e with
    | .raise m t _ _ => if m = n then some t else none
    | _ => none

/-- `notice_reaches_someone` (INFRA-3570 R42 paragraph 4; INFRA-6532 R14 paragraph 1 and its
notice paragraph; design rows 20 and 22; the owner's answer of 2026-12-19). Each notice reaches a
session of its recipient or is written on its issue with one alert, within R42's bounds: at once
where its recipient cannot take it, and within Envoy's keep plus its longest expiry lag
(`Limits.bound`). Restated from "reaches its recipient, the controller, its issue (an upgrade
notice) or the outage item": the issue page with its alert is now the one place a notice goes
besides its recipient (`MovesOn`).

1. Held only once sent: a notice the step leaves held is held as it was before, at the same target
   and publish, or the step sends that publish to that target.
2. Delivered (R14: "it delivers the notice to the recipient ... the step sends the notice to an
   eligible owner's running session, or starts an eligible owner that has no running session"): a
   raise whose recipient takes the notice after the step publishes it to that recipient, with a
   start of it where its holder is one Legion can start.
3. Never waiting where it cannot be taken, but for its answer: after every step, each held notice's
   recipient takes it, and no upgrade notice waits at the controller, unless its current publish
   still awaits Envoy's answer. So the core holds no notice for a holder that is suspended, not
   admitted, not startable, of an ineligible issue, or absent, and none for a controller that cannot
   take it, longer than the answer to its last publish takes. Restated from "each held notice's
   target takes it": a notice whose publish has no answer stays put (#10368), so it can wait at a
   target that no longer takes it until that answer comes.
4. At once, at its raise (the owner's answer: "When Legion cannot start the agent that a notice is
   for", on the issue page): a raise whose recipient cannot take the notice after the step moves it
   onto its issue page in that step.
5. At once, later, or at its answer: a held notice whose recipient cannot take it after a step is
   taken in that step, or moved onto its issue page in it, or still awaits the answer to its
   current publish, and then moves on at that answer. Restated from "taken or moved on in that
   step", for the reason clause 3 gives.
6. Within the bound and the executor's answer bound (LEGION, 2026-12-18 04:39Z: on Envoy's dead
   letter, and at Envoy's keep plus its longest expiry lag where no dead letter comes): in a run
   whose runner time never goes back and whose every publish is answered within `R`
   (`AnswersWithin`), every event at or past a raise's time plus the bound at its recipient
   (`Limits.bound`: the keep plus the lag) plus `R` comes at or after an event at which a session
   took the notice or the step moved it onto its issue page. Restated from "the raise's time plus
   the keep", for two reasons: a notice waits for Envoy's dead letter until the keep plus the lag,
   so a step that moves it on at the keep is the two clocks LEGION's rule removes; and a notice
   whose publish has no answer stays put (#10368), so with no bound on the answer it could wait
   without end. The clause is weaker than the one it replaced on 2026-12-18: it holds only under the
   executor's contract, and its deadline is later by the lag and by `R` (LEGION accepted it at
   2026-12-18 08:25Z: the contract names what the old clause assumed silently).
7. Within the bound from each publish to the controller: in such a run, every event at or past the
   time of a publish of the notice to the controller plus the bound plus `R` comes at or after an
   event at which a session took it or the step moved it onto its issue page. Only a notice
   addressed to the controller is published there (`ControllerNeverCarries`). Restated from "the
   step wrote it into the outage item": a notice the controller does not take goes onto its issue
   page now (LEGION, 2026-12-19 00:52-00:59Z).

Clauses 6 and 7 bound the core's act by the first event at or past the bound; that the runner gives
an event, its tick, within its allowance r of that time is the runner's (INFRA-6532 R8), as
`deadline_met` assumes it of the table. That the issue message is posted is the runner's too: an
outbox row retried until Dispatch takes it (`State.lean`). -/
def NoticeReachesSomeone (step : StepFn) : Prop :=
  (∀ l s e n y, Unique s → find n (step l s e).1.notices = some y →
    (∃ x, find n s.notices = some x ∧ x.target = y.target ∧ x.attempts = y.attempts) ∨
      Sends y (step l s e).2) ∧
  (∀ l s n t k tm, find n s.notices = none → MayWait (step l s (.raise n t k tm)).1 t k →
    PublishedTo n t (holderOf (step l s (.raise n t k tm)).1 t) (step l s (.raise n t k tm)).2) ∧
  (∀ l s e, ∀ y ∈ (step l s e).1.notices,
    MayWait (step l s e).1 y.target y.kind ∨ y.awaiting = true) ∧
  (∀ l s n t k tm, find n s.notices = none →
    ¬ MayWait (step l s (.raise n t k tm)).1 t k → MovesOn n (step l s (.raise n t k tm)).2) ∧
  (∀ l s e n x, find n s.notices = some x → ¬ MayWait (step l s e).1 x.target x.kind →
    ReachedBy e x ∨ MovesOn n (step l s e).2 ∨
      ∃ y ∈ (step l s e).1.notices, y.id = n ∧ y.awaiting = true) ∧
  (∀ l evs R i n t k tm j ev, Monotone evs → AnswersWithin step l evs R →
    evs[i]? = some (.raise n t k tm) → heldAt step l evs i n = none → i ≤ j → evs[j]? = some ev →
    tm + l.bound t + R ≤ ev.time →
    ∃ m, i ≤ m ∧ m ≤ j ∧ (ReachedAt step l evs m n ∨ MovesOn n (effectsAt step l evs m))) ∧
  (∀ l evs R k n a kf ek j ev, Monotone evs → AnswersWithin step l evs R →
    Effect.escalate n a kf ∈ effectsAt step l evs k → evs[k]? = some ek → k ≤ j →
    evs[j]? = some ev →
    ek.time + l.bound .controller + R ≤ ev.time →
    ∃ m, k ≤ m ∧ m ≤ j ∧ (ReachedAt step l evs m n ∨ MovesOn n (effectsAt step l evs m)))

/-- `controller_only_when_due` (INFRA-3570 R42 and INFRA-6532 R14, as the owner's answer of
2026-12-19 restates them: where Legion cannot start the recipient, and where the notice reached no
session within Envoy's keep, the notice goes on its issue page with one alert). In a run whose
runner time never goes back, the first move of a raised notice onto its issue page, before any
session took it, comes only at a step after which the recipient cannot take it, at a refusal of its
current publish, at Envoy's dead letter of the recipient's copy (LEGION, 2026-12-18 04:39Z), or at
or past its raise's time plus the bound (`Limits.bound`). Restated from "a refusal or the raise's
time plus the keep": the dead letter is the move of LEGION's rule, and the bound is the keep plus
the lag, so a move at the keep alone fails.

So a person hears of a notice on its issue page only when R42 sends it there, not at the obligation
table's controller point (31 minutes 20 seconds after creation under the table's `DefaultLimits`,
`core/daemon/table.go:63-71`), and not as a copy beside the delivery. The name is the agreed
statement's, from when the controller was the next stage. Its second clause, the outage write of a
notice raised to a role after its publish to the controller, no longer has a case: no notice raised
to a role goes to the controller (`ControllerNeverCarries`), and the core writes no outage item. A
notice addressed to the controller is a notice at its recipient, which this clause covers. -/
def ControllerOnlyWhenDue (step : StepFn) : Prop :=
  ∀ l evs i n t k tm m em, Monotone evs → evs[i]? = some (.raise n t k tm) →
    heldAt step l evs i n = none → i ≤ m → evs[m]? = some em →
    MovesOn n (effectsAt step l evs m) →
    (∀ m', i ≤ m' → m' < m → ¬ MovesOn n (effectsAt step l evs m') ∧ ¬ ReachedAt step l evs m' n) →
    ¬ MayWait (stateAt step l evs (m + 1)) t k ∨ RefusedAt step l evs m n ∨ ExpiredAt evs m n t ∨
      tm + l.bound t ≤ em.time

/-- `no_notice_dropped` (INFRA-6532 R14: "No path refuses a notice or drops it on its own").

1. A step removes a held notice only as `Ends` allows: at Envoy's receipt that a session took it, or
   with the effects that write it on its issue with its alert. A publish answered 200 `holder` keeps
   it held: the notice reaches no one if the core drops it there and the holder loses the role
   before it acknowledges. Restated from "a plain notice into the outage item, an upgrade notice on
   its issue with its alert", as `Ends` is.
2. A raise of an id the core does not hold leaves the notice held, or ends it in that step the
   same way. -/
def NoNoticeDropped (step : StepFn) : Prop :=
  (∀ l s e n x, find n s.notices = some x → find n (step l s e).1.notices = none →
    Ends x e (step l s e).2) ∧
  (∀ l s n t k tm, find n s.notices = none →
    find n (step l s (.raise n t k tm)).1.notices ≠ none ∨ MovesOn n (step l s (.raise n t k tm)).2)

/-- `upgrade_notice_never_to_controller` (INFRA-3570 R42: "A notice of an automatic upgrade is the
one exception: a held stale-plugin refresh, and a pod notice that its owner architect cannot take
... Legion writes such a notice on the issue as a Dispatch message, and the deployment's alert route
takes one alert of it, or the daemon writes the log line where no alert topic is set; the
controller gets no copy").

1. Every publish to the controller is of a plain notice.
2. No upgrade notice waits at the controller: a step from a state where none waits there leaves none
   there, so none does in any run from the empty state. Restated from "after every step, from every
   state": a notice whose publish has no answer stays put (#10368), so a step leaves as it is a
   notice it finds at a place it may not wait while that notice awaits its answer.

Its third clause, the issue write and the alert together, each once, in the step that ends the
notice, is now `MovedOnOnce` clause 1, for every notice, since every notice now leaves that way; its
"only for an upgrade notice" is gone with the owner's answer of 2026-12-19. Its fourth, the outage
item takes only plain notices, no longer has a case: the core writes no outage item. -/
def UpgradeNoticeNeverToController (step : StepFn) : Prop :=
  (∀ l s e n a kf, Unique s → Effect.escalate n a kf ∈ (step l s e).2 →
    kindOf s e n = some .plain) ∧
  (∀ l s e, (∀ x ∈ s.notices, x.kind = .upgrade → x.target ≠ .controller) →
    ∀ y ∈ (step l s e).1.notices, y.kind = .upgrade → y.target ≠ .controller)

/-- `no_start_for_ineligible` (INFRA-6532 R14: "No notice starts a session for an issue that is not
eligible"; "the step sends the notice to an eligible owner's running session, or starts an eligible
owner that has no running session").

1. Every start the step asks is of a target whose holder, after the step, is eligible and one that
   Legion can start.
2. Every delivery goes to a role whose holder, after the step, takes the notice.

The eligibility bit is the one the composed step tells the core: the tree model's `Runnable` of the
holder's issue (`Cores/Tree/State.lean`) with its project not paused. -/
def NoStartForIneligible (step : StepFn) : Prop :=
  (∀ l s e n t, Effect.start n t ∈ (step l s e).2 →
    (holderOf (step l s e).1 t).eligible = true ∧ (holderOf (step l s e).1 t).state = .startable) ∧
  (∀ l s e n r a kf, Effect.deliver n r a kf ∈ (step l s e).2 →
    Takes (holderOf (step l s e).1 (.role r)))

/-- Every state of every run holds one notice of each id (a producer's id names one notice). -/
def IdsUnique (step : StepFn) : Prop := ∀ l evs, Unique (runOf step l State.init evs)

/-- The notice an effect names. -/
def Effect.id : Effect → Id
  | .deliver n _ _ _ | .start n _ | .escalate n _ _ | .issue n | .alert n => n

/-- `no_move_while_awaiting` (ProtocolModels' Quint model, #10368, as LEGION relayed it on
2026-12-18: "a notice whose current publish has no answer stays put: no move until that publish is
answered"). So the core never sends a notice on while a copy of it may still be in flight to its
target, across a daemon restart between the publish and its answer too.

1. A step that publishes a notice's current attempt leaves the notice awaiting that publish's answer.
2. A notice that awaits an answer stays as it is, and the step publishes, moves or ends nothing of it
   (a start of its target aside), until the event that answers its current publish, or Envoy's
   receipt that a session took its kept copy, which ends it with no effect and so sends no copy. -/
def NoMoveWhileAwaiting (step : StepFn) : Prop :=
  (∀ l s e n y, Unique s → find n (step l s e).1.notices = some y → Sends y (step l s e).2 →
    y.awaiting = true) ∧
  (∀ l s e n x, Unique s → find n s.notices = some x → x.awaiting = true → ¬ AnswerOf e x →
    ¬ ReachedBy e x →
    find n (step l s e).1.notices = some x ∧ ∀ g ∈ (step l s e).2, g.id = n → ∃ t, g = .start n t)

/-- At event `i` of the run, a producer raises notice `n`, whose id the core does not hold: a new
notice. A raise of an id the core holds changes nothing, so it starts no new notice. -/
def RaisedFresh (step : StepFn) (l : Limits) (evs : List Event) (i : Nat) (n : Id) : Prop :=
  match evs[i]? with
  | some (.raise n' _ _ _) => n' = n ∧ heldAt step l evs i n = none
  | _ => False

instance (step : StepFn) (l : Limits) (evs : List Event) (i : Nat) (n : Id) :
    Decidable (RaisedFresh step l evs i n) := by
  unfold RaisedFresh; split <;> infer_instance

/-- At event `m` of the run, Envoy answered that notice `n`'s current publish failed. -/
def FailedAt (step : StepFn) (l : Limits) (evs : List Event) (m : Nat) (n : Id) : Prop :=
  match evs[m]?, heldAt step l evs m n with
  | some (.result n' a .failed _), some x => n' = x.id ∧ a = x.attempts
  | _, _ => False

instance (step : StepFn) (l : Limits) (evs : List Event) (m : Nat) (n : Id) :
    Decidable (FailedAt step l evs m n) := by
  unfold FailedAt; split <;> infer_instance

/-- `escalated_at_most_once` (LEGION, 2026-12-18 04:39Z: "a dead letter that arrives after the
bound's escalation, or a second dead letter, changes nothing"). The controller gets each notice
addressed to it once; it gets no other notice (`ControllerNeverCarries`):

1. A step publishes a notice to the controller at most once.
2. In a run, once a step has published notice `n` to the controller, a later step publishes it there
   again, until a producer raises the id afresh, only at Envoy's answer that its current publish
   failed: the same publish made again (a failed publish goes again under the same keep), never a
   second one at a dead letter, a tick, a holder event or another answer. The form is unchanged;
   its notices are now those addressed to the controller. -/
def EscalatedAtMostOnce (step : StepFn) : Prop :=
  (∀ l s e n, Unique s → (step l s e).2.countP (Effect.escalates n) ≤ 1) ∧
  (∀ l evs i n t kd tm k a kf k' a' kf', evs[i]? = some (.raise n t kd tm) →
    heldAt step l evs i n = none → (∀ i', i < i' → i' ≤ k' → ¬ RaisedFresh step l evs i' n) →
    i ≤ k → k < k' → Effect.escalate n a kf ∈ effectsAt step l evs k →
    Effect.escalate n a' kf' ∈ effectsAt step l evs k' → FailedAt step l evs k' n)

/-- Whether `f` publishes attempt `a` of notice `n` to target `t`, whatever keep a delivery asks
Envoy for. -/
def Effect.publishesTo (n : Id) (a : Nat) (t : Target) (f : Effect) : Bool :=
  match t, f with
  | .role r, .deliver m q b _ => m == n && q == r && b == a
  | .controller, .escalate m b _ => m == n && b == a
  | _, _ => false

/-- At event `j`, Envoy hands a frame of notice `n` to a session of target `t`: its 200 `holder`
answer (`Outcome.stored`) to a publish `a` the core made to `t` at an event `p` from `i` on, which
says the stream stored the frame on the holder's agent subject, whether or not the core still
waits on that publish; or its receipt that a session of `t` took `n`, which Envoy sends once the
session's consumer acknowledged the frame (LEGION, 2026-12-18 08:25Z; for #10420, 15:35Z and
15:58Z). Only the receipt says a session took the notice (`ReachedBy`); the exactly-one statements
forbid both after a move on a dead letter or at the bound, so neither a frame on a holder's subject
nor a take follows such a move. The first disjunct is the earlier `reached` answer's, under its
name for #10420; the statements that use `TakeAt` cover the same events as before. -/
def TakeAt (step : StepFn) (l : Limits) (evs : List Event) (i j : Nat) (n : Id) (t : Target) :
    Prop :=
  (∃ a tk p, evs[j]? = some (.result n a .stored tk) ∧ i ≤ p ∧ p < j ∧
    ∃ f ∈ effectsAt step l evs p, f.publishesTo n a t = true) ∨
  ∃ tk, evs[j]? = some (.taken n t tk)

/-- The keep a publish of notice `n` to target `t` asks Envoy for: a delivery's to role `r`, an
escalation's to the controller. -/
def Effect.keepAsked (n : Id) (t : Target) : Effect → Option Time
  | .deliver m r _ kf => if m = n ∧ t = .role r then some kf else none
  | .escalate m _ kf => if m = n ∧ t = .controller then some kf else none
  | _ => none

/-- `kept_within_bound` (ProtocolModels' Quint model, #10368, fault `core-bound-from-sent`, and
LEGION's fix of 2026-12-18, which passed TLC over 4,889,554 states; LEGION's rule (2) covers the
controller too). Each publish asks Envoy to keep the notice only for the time left of its keep, so
no copy Envoy keeps outlives the notice's bound, at a role and at the controller.

1. Per step: every publish the step emits, to a role or to the controller, asks for a keep that
   ends by the held notice's first publish plus Envoy's keep (`y.sent + l.keep`), reading the
   step's clock as the publish's time.
2. Over a run whose runner time never goes back: the same, with the event's own time, and the
   notice's first publish is at or before it.

Envoy stores the copy at or after the publish and keeps it for what the publish asked
(`keptCopyDeadline`, `packages/envoy/cmd/listener/role_keep.go:69-76`), so the copy's window ends
by the first publish plus the keep, and its dead letter comes by the first publish plus the keep
plus the lag, which is the notice's bound (`Limits.bound`). Before the fix each publish asked for
the whole keep again, so a copy of a late republish outlived the bound, and the notice could move on
while its recipient could still take that copy (`Faults.K1FullKeepRepublish`, at a role and at the
controller). The form is unchanged since 2026-12-18; a publish to the controller is now only of a
notice addressed to it. With the grain (NoticeCore's port to Envoy's whole minutes, 2026-12-18)
each keep asked for is the keep left floored to the grain, which only shortens Envoy's copy, so the
bound still holds for every grain, 0 included. -/
def KeptWithinBound (step : StepFn) : Prop :=
  (∀ l s e n t f kf, Unique s → f ∈ (step l s e).2 → f.keepAsked n t = some kf →
    ∃ y, find n (step l s e).1.notices = some y ∧ y.target = t ∧
      max s.now e.time + kf ≤ y.sent + l.keep) ∧
  (∀ l evs k n t f kf ek, Monotone evs → f ∈ effectsAt step l evs k → f.keepAsked n t = some kf →
    evs[k]? = some ek →
    ∃ y, heldAt step l evs (k + 1) n = some y ∧ y.target = t ∧
      y.sent ≤ ek.time ∧ ek.time + kf ≤ y.sent + l.keep)

/-- `keep_in_grains` (Envoy's `ParseKeepFor`, `packages/envoy/internal/bus/kept_expiry.go:69-81` on
`origin/main` `6ad3bb3e`: a keep in whole minutes from one minute up, and none other; NoticeCore's
port of LEGION's keep-left rule in Envoy's units, 2026-12-18). Under limits whose keep is a whole
number of grains and at least one (`Limits.Grained`), each keep a publish asks Envoy for, to a role
or to the controller, is a whole number of grains and at least one, so Envoy can take it: the first
publish at a target asks for the whole keep, and a republish goes only while at least one grain is
left and asks for what is left floored to the grain.

1. Per step, from a state with one notice of each id.
2. Over every run, at every event.

A publish that asks for less than one grain, or for a part of one, is one Envoy refuses or cannot
key (`Faults.G1SubGrainKeep`). -/
def KeepInGrains (step : StepFn) : Prop :=
  (∀ l s e n t f kf, l.Grained → Unique s → f ∈ (step l s e).2 → f.keepAsked n t = some kf →
    kf % l.grain = 0 ∧ l.grain ≤ kf) ∧
  (∀ l evs k n t f kf, l.Grained → f ∈ effectsAt step l evs k → f.keepAsked n t = some kf →
    kf % l.grain = 0 ∧ l.grain ≤ kf)

/-- The keep the runner asks Envoy for when it carries out, at time `t'`, a publish the core asked
with keep `kf`, of held notice `y`: the core's keep, or the keep left of `y` at `t'` where that is
less, floored to the grain, and no publish (`none`) under one grain or with no keep left. The
runner carries a republish out on the row's backoff, up to `fault.BackoffMost`, 64 s, after the
step that asked it (NoticeCore, 2026-12-19 01:10:42Z), so it recomputes the keep at carry-out
(`noticeKeepAt`, `packages/daemon/internal/daemon/notice_core.go:66-78`, and `noticeKeepFor`,
`:56-64`, on `origin/infra-3570/notice-core` `d9ea37c8`: `min(KeepFor, Sent + keep - now)`
truncated to the minute, published only from one minute up). Go's grain is one minute, so its
"one minute up" is both conditions; the model, whose grain may be 0, states the second apart. -/
def runnerKeep (l : Limits) (kf : Time) (y : Notice) (t' : Time) : Option Time :=
  if l.grain ≤ l.floor (min kf (y.sent + l.keep - t')) ∧ 0 < l.floor (min kf (y.sent + l.keep - t'))
  then some (l.floor (min kf (y.sent + l.keep - t')))
  else none

/-- `runner_keep_within` (NoticeCore's runner rule of 2026-12-19, as the coordinator asked it to be
modelled rather than assumed). `kept_within_bound` reads the step's clock as the publish's time; the
runner carries a publish out later, at any time `t'` at or after the step's. For a carry-out rule
`carry` (the runner's own is `runnerKeep`): for every publish a step asks, and every carry-out time
at or after the step's clock at which the runner publishes with keep `k`, the keep is no more than
the core asked, it ends by the held notice's first publish plus Envoy's keep, so Envoy's copy ends
within the notice's bound however late the runner carries the publish out, and under limits whose
keep is a whole number of grains it is a whole number of grains, at least one: the runner publishes
nothing under one grain. A runner that publishes the core's keep as given at the step's time plus
64 s breaks it (`Faults.K2RunnerKeepAsGiven`). -/
def RunnerKeepWithin (carry : Limits → Time → Notice → Time → Option Time) (step : StepFn) : Prop :=
  ∀ l s e n t f kf, Unique s → f ∈ (step l s e).2 → f.keepAsked n t = some kf →
    ∃ y, find n (step l s e).1.notices = some y ∧ ∀ t' k, max s.now e.time ≤ t' →
      carry l kf y t' = some k →
      k ≤ kf ∧ t' + k ≤ y.sent + l.keep ∧ (l.Grained → k % l.grain = 0 ∧ l.grain ≤ k)

/-- Envoy's contract for the copy of notice `n` it keeps for target `t`, published from event `i` on,
from time `tb`, whose end the daemon sees at time `d` (`packages/envoy/cmd/listener` on #10289's
head `2d385593`). The copy is each frame of the publish Envoy holds for `t`: on the holder's agent
subject (a publish answered `stored`), on the role's kept lane, or a takeover's copy of a frame the
holder did not acknowledge before it lost the role.

1. Envoy hands a frame of the copy to a session of `t` only before its end, and the daemon hears of
   it before then. A walk forwards a copy only inside its keep window (`keptCopyExpired`,
   `role_keep.go:78-84`), the drop's claim on the lane's cursor ends its forwards
   (`endKeptCopyWithPublish`, `role_keep.go:2621-2680`), a publish's answer comes within its request
   (`requestTimeout`), and Envoy's receipt of a take reaches the daemon inside the lag (LEGION's
   NoticeCore lane builds the receipt; today's listener sends none, `role_keep.go:1631`).
2. Its dead letter comes no earlier than its end: the drop's claim is written before the dead
   letter is published (`role_keep.go:2655-2658`), and the daemon receives it after that.
3. A refused publish leaves Envoy no copy a session takes: a role send the holder's delivery mode
   refuses stores nothing (`confirmed.go:807-809`, `:846-859`).
4. The lag bound, of Envoy alone: the copy ends within Envoy's longest expiry lag (`Limits.lag`,
   which the code does not bound; see `State.lean`) of the keep one publish of this notice to `t`
   asked for, a publish from event `i` on with no fresh raise of the id before it; and a takeover's
   copy keeps no longer than the frame it copies. Or, as the clause read before, the copy ends by
   `tb` plus Envoy's keep plus that lag. The first reading assumes nothing of the core: that each
   publish asks for no more than the keep left is `kept_within_bound`, which the exactly-one proof
   uses at every recipient. Restated as a disjunction with the earlier clause, so the
   contract is no stronger than before, and the statements that assume it no weaker. -/
def EnvoyKeeps (step : StepFn) (l : Limits) (evs : List Event) (i : Nat) (n : Id) (t : Target)
    (tb d : Time) : Prop :=
  (∀ j e, i ≤ j → TakeAt step l evs i j n t → evs[j]? = some e → e.time < d) ∧
  (∀ j te, i ≤ j → evs[j]? = some (.expired n t te) → d ≤ te) ∧
  (∀ j a w te, i ≤ j → evs[j]? = some (.result n a (.refused w) te) → d ≤ te) ∧
  (d ≤ tb + l.keep + l.lag ∨
    ∃ p ep f kf, i ≤ p ∧ evs[p]? = some ep ∧
      (∀ i', i < i' → i' ≤ p → ¬ RaisedFresh step l evs i' n) ∧
      f ∈ effectsAt step l evs p ∧ f.keepAsked n t = some kf ∧ d ≤ ep.time + kf + l.lag)

/-- The exactly-one pair with no exception: in a run whose runner time never goes back, under
Envoy's contract, no session of a notice's recipient takes it after an event at which the step
moved it onto its issue page, until a producer raises its id afresh. It does not hold of the model:
R14's at-once move of a notice the core already published can reach the issue page while Envoy
still keeps the recipient's copy, which a later holder of the role then takes
(`Cores.Notice.ExactlyOne.at_once_two_clock`). LEGION kept that move on 2026-12-18 07:39Z;
`ExactlyOneOnExpiry` is the pair as it holds. Restated from `RecipientNotAfterController` ("after an
event at which the step published it to the controller or wrote it into the outage item"), for the
move of the owner's answer, and over every recipient. -/
def RecipientNotAfterMove (step : StepFn) : Prop :=
  ∀ l evs i n t kd tm d k j, Monotone evs → evs[i]? = some (.raise n t kd tm) →
    heldAt step l evs i n = none → (∀ i', i < i' → i' ≤ j → ¬ RaisedFresh step l evs i' n) →
    EnvoyKeeps step l evs i n t tm d → i ≤ k → k < j →
    MovesOn n (effectsAt step l evs k) → ¬ TakeAt step l evs i j n t

/-- `exactly_one_on_expiry` (LEGION, 2026-12-18 04:39Z: "Envoy has already dropped the copy by then,
so no session can take it after the controller got it, and the two clocks become one"; LEGION,
2026-12-18 07:39Z: R14's at-once move stays, as a named two-clock case; 08:25Z: the same rule at the
controller, "with exactly-one for that stage"). In a run whose runner time never goes back, under
Envoy's contract for the recipient's copy, take the first event at which the step moves a raised
notice onto its issue page before any session took it. If a session of the recipient takes the
notice at a later event, then that move was not at Envoy's dead letter, came before the raise's
time plus the bound (the keep plus the lag), and was the at-once move: after it the recipient no
longer took the notice. So no session of the recipient takes the notice after a move on the dead
letter or at the bound.

Restated over every recipient. Its instance at a role is the earlier statement, with the move onto
the issue page for the earlier moves (to the controller, into the outage item, onto the issue).
Its instance at the controller is the pair for a notice addressed to the controller, at the one
stage the controller still has. `exactly_one_at_controller` stated the pair for the controller
stage of a notice raised to a role, a case that no longer exists: no such notice reaches the
controller (`ControllerNeverCarries`). -/
def ExactlyOneOnExpiry (step : StepFn) : Prop :=
  ∀ l evs i n t kd tm d k ek j, Monotone evs → evs[i]? = some (.raise n t kd tm) →
    heldAt step l evs i n = none → EnvoyKeeps step l evs i n t tm d → i ≤ k →
    evs[k]? = some ek → MovesOn n (effectsAt step l evs k) →
    (∀ m', i ≤ m' → m' < k → ¬ MovesOn n (effectsAt step l evs m') ∧ ¬ ReachedAt step l evs m' n) →
    k < j → TakeAt step l evs i j n t →
    ¬ ExpiredAt evs k n t ∧ ek.time < tm + l.bound t ∧ ¬ MayWait (stateAt step l evs (k + 1)) t kd

/-- `no_escalation_after_take` (LEGION, 2026-12-18 08:25Z: "Envoy tells the sender when a later
holder takes a kept copy, and the core treats that as reached, so the controller gets no second
copy"; for #10420, 15:35Z and 15:58Z: "a take receipt means delivered").

1. A step at Envoy's receipt that a session took notice `n` leaves the core holding no notice `n`,
   and names `n` in no effect.
2. In a run, from such a receipt on, until a producer raises the id afresh, no step publishes `n` to
   the controller, writes it on its issue or alerts it. Restated from "publishes it to the
   controller or writes it into the outage item": the issue write and the alert are the move now,
   and the outage item is no longer one, so the clause names the move it forbids. -/
def NoEscalationAfterTake (step : StepFn) : Prop :=
  (∀ l s n t tk, Unique s → find n (step l s (.taken n t tk)).1.notices = none ∧
    ∀ g ∈ (step l s (.taken n t tk)).2, g.id ≠ n) ∧
  (∀ l evs j n t tk k, evs[j]? = some (.taken n t tk) → j ≤ k →
    (∀ i', j < i' → i' ≤ k → ¬ RaisedFresh step l evs i' n) →
    ∀ f ∈ effectsAt step l evs k, f.escalates n = false ∧ f ≠ .issue n ∧ f ≠ .alert n)

/-- `controller_never_carries` (the owner's answer of 2026-12-19,
dispatch://INFRA-3570/ask/fb707f6b-8ac2-4358-a1b5-74b32d43ce39: "no agent, the controller included,
carries it"; LEGION, 00:49Z: never the controller as a carrier). Every publish and every start the
step asks for a notice goes to that notice's own recipient, so a notice its recipient cannot take
produces no publish to the controller, nor to any other agent.

1. A publish to the controller is of a notice addressed to the controller, and the controller takes
   it after the step.
2. A delivery to role `r` is of a notice addressed to role `r`.
3. A start of target `t` is for a notice addressed to `t`. -/
def ControllerNeverCarries (step : StepFn) : Prop :=
  (∀ l s e n a kf, Unique s → Effect.escalate n a kf ∈ (step l s e).2 →
    recipientOf s e n = some .controller ∧ Takes (step l s e).1.controller) ∧
  (∀ l s e n r a kf, Unique s → Effect.deliver n r a kf ∈ (step l s e).2 →
    recipientOf s e n = some (.role r)) ∧
  (∀ l s e n t, Unique s → Effect.start n t ∈ (step l s e).2 → recipientOf s e n = some t)

/-- `moved_on_once` (the owner's answer of 2026-12-19: "with one post in #fleet-alerts"; LEGION,
00:49Z: each notice reaches exactly one of its recipient or its issue page with its alert). Each
notice goes onto its issue page with one alert at most once:

1. Per step: where the step writes notice `n` on its issue or alerts it, `n` is a notice it holds
   or a raise names, the step does both, each once, and it holds no notice `n` after the step.
2. In a run, from a step that wrote notice `n` on its issue or alerted it, until a producer raises
   the id afresh, no later step names `n` in any effect: no second alert, no second issue write, and
   no publish or start of it.

With `no_escalation_after_take` (no move after Envoy's receipt) and `exactly_one_on_expiry` (no take
after a move on the dead letter or at the bound), each notice reaches exactly one of its two places,
but for the two-clock case LEGION kept (`Cores.Notice.ExactlyOne`). Clause 1 is clause 3 of the
earlier `upgrade_notice_never_to_controller`, for every notice. The runner writes the issue page for
an issue Dispatch has; for one it does not have, Dispatch refuses the post for good, and the alert
alone carries the notice (`State.lean`'s runner contract). -/
def MovedOnOnce (step : StepFn) : Prop :=
  (∀ l s e n, Unique s → (Effect.issue n ∈ (step l s e).2 ∨ Effect.alert n ∈ (step l s e).2) →
    kindOf s e n ≠ none ∧ find n (step l s e).1.notices = none ∧
      (step l s e).2.count (.issue n) = 1 ∧ (step l s e).2.count (.alert n) = 1) ∧
  (∀ l evs k k' n, k < k' →
    (Effect.issue n ∈ effectsAt step l evs k ∨ Effect.alert n ∈ effectsAt step l evs k) →
    (∀ i', k < i' → i' ≤ k' → ¬ RaisedFresh step l evs i' n) →
    ∀ g ∈ effectsAt step l evs k', g.id ≠ n)

end Notice
