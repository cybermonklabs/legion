import Cores.Notice.Step

/-!
# The notice core's guarantees, stated from the spec

Each statement is a proposition over a step function of the core's shape (`StepFn`), so the model's
proof and a planted fault's refutation state the same thing. Each quantifies over every `Limits`
(every keep, 0 included) and over every state and every event, or over every run from the empty
state. The predicates they use are written from the spec, not from the step: `Takes` is R14's
eligibility with R42's start, `MayWait` is where a notice may wait, `MovesOn` is R42's order of
moves, `Ends` is how a notice may leave the core.

- `NoticeReachesSomeone` (R42 paragraph 4, R14 paragraph 1, design rows 20 and 22).
- `ControllerOnlyWhenDue` (R42 and R14: the controller and the outage item get a notice only when
  they say so).
- `NoNoticeDropped` (R14: "No path refuses a notice or drops it on its own").
- `UpgradeNoticeNeverToController` (R42's upgrade exception).
- `NoStartForIneligible` (R14: "No notice starts a session for an issue that is not eligible").
- `IdsUnique`: the core holds one notice of each id in every state of a run; the per-step clauses
  that read a notice by its id assume it of the state before the step.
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
session runs or Legion can start one (R42: "Where Legion cannot start the recipient, the controller
gets the notice at once"). -/
def Takes (h : Holder) : Prop := h.eligible = true ∧ (h.state = .running ∨ h.state = .startable)

instance (h : Holder) : Decidable (Takes h) := by unfold Takes; infer_instance

/-- A notice of kind `k` may wait at target `t` in `s`: `t`'s holder takes it, and an upgrade
notice never waits at the controller (R42: "the controller gets no copy"). -/
def MayWait (s : State) (t : Target) (k : Kind) : Prop :=
  Takes (holderOf s t) ∧ ¬ (k = .upgrade ∧ t = .controller)

instance (s : State) (t : Target) (k : Kind) : Decidable (MayWait s t k) := by
  unfold MayWait; infer_instance

/-- Whether `f` publishes notice `n` to the controller. -/
def Effect.escalates (n : Id) : Effect → Bool
  | .escalate m _ => m == n
  | _ => false

/-- Whether `f` publishes notice `n` to role `r`. -/
def Effect.delivers (n : Id) (r : Role) : Effect → Bool
  | .deliver m q _ => m == n && q == r
  | _ => false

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

/-- The effects move notice `n` of kind `k` on from target `t`, in R42's order: an upgrade notice
is written on its issue with its alert (R42: "Legion writes such a notice on the issue as a
Dispatch message, and the deployment's alert route takes one alert of it ... the controller gets no
copy"); a plain notice at its recipient goes to the controller (R42: "the controller gets the
notice at once"; design row 22: "A message that reaches no session in the hour goes to the
controller") or into the outage item (R42: "A notice the controller itself cannot take goes to the
project's outage item, R14's person stage"); a plain notice at the controller goes into the outage
item. -/
def MovesOn (n : Id) (t : Target) (k : Kind) (effs : List Effect) : Prop :=
  match k with
  | .upgrade => Effect.issue n ∈ effs ∧ Effect.alert n ∈ effs
  | .plain => (t ≠ .controller ∧ ∃ f ∈ effs, f.escalates n = true) ∨ Effect.outage n ∈ effs

instance (n : Id) (t : Target) (k : Kind) (effs : List Effect) : Decidable (MovesOn n t k effs) := by
  unfold MovesOn; split <;> infer_instance

/-- The effects hold the publish of `y`'s current attempt to its current target. -/
def Sends (y : Notice) (effs : List Effect) : Prop :=
  match y.target with
  | .role r => Effect.deliver y.id r y.attempts ∈ effs
  | .controller => Effect.escalate y.id y.attempts ∈ effs

instance (y : Notice) (effs : List Effect) : Decidable (Sends y effs) := by
  unfold Sends; split <;> infer_instance

/-- Event `e` is Envoy's answer that a session took `x`'s current publish (design row 22). -/
def ReachedBy (e : Event) (x : Notice) : Prop :=
  match e with
  | .result n a .reached _ => n = x.id ∧ a = x.attempts
  | _ => False

instance (e : Event) (x : Notice) : Decidable (ReachedBy e x) := by
  unfold ReachedBy; split <;> infer_instance

/-- At event `m` of the run, a session took notice `n`'s current publish. -/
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

/-- How held notice `x` may leave the core at event `e` with effects `effs` (R14: "No path refuses
a notice or drops it on its own"): a session took its current publish, or the step writes it where
R42 puts it, a plain notice into the outage item, an upgrade notice on its issue with its alert. -/
def Ends (x : Notice) (e : Event) (effs : List Effect) : Prop :=
  ReachedBy e x ∨ (x.kind = .plain ∧ Effect.outage x.id ∈ effs) ∨
    (x.kind = .upgrade ∧ Effect.issue x.id ∈ effs ∧ Effect.alert x.id ∈ effs)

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

/-- `notice_reaches_someone` (INFRA-3570 R42 paragraph 4; INFRA-6532 R14 paragraph 1 and its
notice paragraph; design rows 20 and 22). Each notice reaches a session of its recipient, goes to
the controller, is written on its issue (an upgrade notice), or goes into the outage item, within
R42's bounds: at once where its target cannot take it, within Envoy's keep otherwise.

1. Held only once sent: a notice the step leaves held is held as it was before, at the same target
   and publish, or the step sends that publish to that target.
2. Delivered (R14: "it delivers the notice to the recipient ... the step sends the notice to an
   eligible owner's running session, or starts an eligible owner that has no running session"): a
   raise whose recipient takes the notice after the step publishes it to that recipient, with a
   start of it where its holder is one Legion can start.
3. Never waiting where it cannot be taken: after every step, each held notice's target takes it,
   and no upgrade notice waits at the controller. So the core holds no notice for a holder that is
   suspended, not admitted, not startable, of an ineligible issue, or absent, and none for a
   controller that cannot take it.
4. At once, at its raise (R42: "Where Legion cannot start the recipient, the controller gets the
   notice at once"): a raise whose recipient cannot take the notice after the step moves it on in
   that step.
5. At once, later: a held notice whose target cannot take it after a step is taken in that step,
   or moved on in it (R42: "A notice the controller itself cannot take goes to the project's
   outage item").
6. Within the keep at its recipient (design row 22: "A message that reaches no session in the hour
   goes to the controller"): in a run whose runner time never goes back, every event at or past a
   raise's time plus the keep comes at or after an event at which a session took the notice or the
   step moved it on from its recipient.
7. Within the keep at the controller (R42: "A notice the controller itself cannot take goes to the
   project's outage item"): in such a run, every event at or past the time of a publish of the
   notice to the controller plus the keep comes at or after an event at which a session took it or
   the step wrote it into the outage item.

Clauses 6 and 7 bound the core's act by the first event at or past the bound; that the runner gives
an event, its tick, within its allowance r of that time is the runner's (INFRA-6532 R8), as
`deadline_met` assumes it of the table. -/
def NoticeReachesSomeone (step : StepFn) : Prop :=
  (∀ l s e n y, Unique s → find n (step l s e).1.notices = some y →
    (∃ x, find n s.notices = some x ∧ x.target = y.target ∧ x.attempts = y.attempts) ∨
      Sends y (step l s e).2) ∧
  (∀ l s n t k tm, find n s.notices = none → MayWait (step l s (.raise n t k tm)).1 t k →
    PublishedTo n t (holderOf (step l s (.raise n t k tm)).1 t) (step l s (.raise n t k tm)).2) ∧
  (∀ l s e, ∀ y ∈ (step l s e).1.notices, MayWait (step l s e).1 y.target y.kind) ∧
  (∀ l s n t k tm, find n s.notices = none →
    ¬ MayWait (step l s (.raise n t k tm)).1 t k → MovesOn n t k (step l s (.raise n t k tm)).2) ∧
  (∀ l s e n x, find n s.notices = some x → ¬ MayWait (step l s e).1 x.target x.kind →
    ReachedBy e x ∨ MovesOn n x.target x.kind (step l s e).2) ∧
  (∀ l evs i n t k tm j ev, Monotone evs → evs[i]? = some (.raise n t k tm) →
    heldAt step l evs i n = none → i ≤ j → evs[j]? = some ev → tm + l.keep ≤ ev.time →
    ∃ m, i ≤ m ∧ m ≤ j ∧ (ReachedAt step l evs m n ∨ MovesOn n t k (effectsAt step l evs m))) ∧
  (∀ l evs k n a ek j ev, Monotone evs → Effect.escalate n a ∈ effectsAt step l evs k →
    evs[k]? = some ek → k ≤ j → evs[j]? = some ev → ek.time + l.keep ≤ ev.time →
    ∃ m, k ≤ m ∧ m ≤ j ∧ (ReachedAt step l evs m n ∨ Effect.outage n ∈ effectsAt step l evs m))

/-- `controller_only_when_due` (INFRA-3570 R42: "Where Legion cannot start the recipient, the
controller gets the notice at once. A notice the controller itself cannot take goes to the
project's outage item"; design row 22: "A message that reaches no session in the hour goes to the
controller"; INFRA-6532 R14: "it sends the notice to the controller at once when Legion cannot
start the recipient, and when the notice reached no session within Envoy's one-hour keep"). In a
run whose runner time never goes back:

1. From its recipient: the first move of a raised notice on from its recipient (to the controller,
   into the outage item, or onto its issue), before any session took it, comes only at a step after
   which the recipient cannot take it, at a refusal of its current publish, or at or past its
   raise's time plus the keep.
2. From the controller: the first outage write of a plain notice after its first publish to the
   controller, before any session took it, comes only at a step after which the controller cannot
   take it, at a refusal of its current publish, or at or past that publish's time plus the keep.

So the controller and the person hear of a notice only when R42 sends it to them, not at the
obligation table's controller point (31 minutes 20 seconds after creation under the table's
`DefaultLimits`, `core/daemon/table.go:63-71`), and not as a copy beside the delivery. -/
def ControllerOnlyWhenDue (step : StepFn) : Prop :=
  (∀ l evs i n t k tm m em, Monotone evs → evs[i]? = some (.raise n t k tm) →
    heldAt step l evs i n = none → i ≤ m → evs[m]? = some em →
    MovesOn n t k (effectsAt step l evs m) →
    (∀ m', i ≤ m' → m' < m → ¬ MovesOn n t k (effectsAt step l evs m') ∧ ¬ ReachedAt step l evs m' n) →
    ¬ MayWait (stateAt step l evs (m + 1)) t k ∨ RefusedAt step l evs m n ∨ tm + l.keep ≤ em.time) ∧
  (∀ l evs i n r tm k a ek m em, Monotone evs → evs[i]? = some (.raise n (.role r) .plain tm) →
    heldAt step l evs i n = none → i ≤ k → Effect.escalate n a ∈ effectsAt step l evs k →
    evs[k]? = some ek →
    (∀ k', i ≤ k' → k' < k → ¬ (∃ f ∈ effectsAt step l evs k', f.escalates n = true) ∧
      Effect.outage n ∉ effectsAt step l evs k' ∧ ¬ ReachedAt step l evs k' n) →
    k ≤ m → evs[m]? = some em → Effect.outage n ∈ effectsAt step l evs m →
    (∀ m', k ≤ m' → m' < m → Effect.outage n ∉ effectsAt step l evs m' ∧ ¬ ReachedAt step l evs m' n) →
    ¬ Takes (stateAt step l evs (m + 1)).controller ∨ RefusedAt step l evs m n ∨
      ek.time + l.keep ≤ em.time)

/-- `no_notice_dropped` (INFRA-6532 R14: "No path refuses a notice or drops it on its own").

1. A step removes a held notice only as `Ends` allows: at Envoy's answer that a session took its
   current publish, or with the effect that writes it where R42 puts it (a plain notice into the
   outage item, an upgrade notice on its issue with its alert). Going to the controller keeps it
   held until one of these.
2. A raise of an id the core does not hold leaves the notice held, or ends it in that step the
   same way. -/
def NoNoticeDropped (step : StepFn) : Prop :=
  (∀ l s e n x, find n s.notices = some x → find n (step l s e).1.notices = none →
    Ends x e (step l s e).2) ∧
  (∀ l s n t k tm, find n s.notices = none →
    find n (step l s (.raise n t k tm)).1.notices ≠ none ∨
      (k = .plain ∧ Effect.outage n ∈ (step l s (.raise n t k tm)).2) ∨
      (k = .upgrade ∧ Effect.issue n ∈ (step l s (.raise n t k tm)).2 ∧
        Effect.alert n ∈ (step l s (.raise n t k tm)).2))

/-- `upgrade_notice_never_to_controller` (INFRA-3570 R42: "A notice of an automatic upgrade is the
one exception: a held stale-plugin refresh, and a pod notice that its owner architect cannot take
... Legion writes such a notice on the issue as a Dispatch message, and the deployment's alert route
takes one alert of it, or the daemon writes the log line where no alert topic is set; the
controller gets no copy").

1. Every publish to the controller is of a plain notice.
2. After every step, no upgrade notice waits at the controller.
3. The issue write and the alert go only for an upgrade notice, together, each once in the step,
   and in the step that ends it, so an upgrade notice is alerted once.
4. The outage item, the controller's person stage, takes only plain notices. -/
def UpgradeNoticeNeverToController (step : StepFn) : Prop :=
  (∀ l s e n a, Unique s → Effect.escalate n a ∈ (step l s e).2 → kindOf s e n = some .plain) ∧
  (∀ l s e, ∀ y ∈ (step l s e).1.notices, y.kind = .upgrade → y.target ≠ .controller) ∧
  (∀ l s e n, Unique s → (Effect.issue n ∈ (step l s e).2 ∨ Effect.alert n ∈ (step l s e).2) →
    kindOf s e n = some .upgrade ∧ find n (step l s e).1.notices = none ∧
      (step l s e).2.count (.issue n) = 1 ∧ (step l s e).2.count (.alert n) = 1) ∧
  (∀ l s e n, Unique s → Effect.outage n ∈ (step l s e).2 → kindOf s e n = some .plain)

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
  (∀ l s e n r a, Effect.deliver n r a ∈ (step l s e).2 → Takes (holderOf (step l s e).1 (.role r)))

/-- Every state of every run holds one notice of each id (a producer's id names one notice). -/
def IdsUnique (step : StepFn) : Prop := ∀ l evs, Unique (runOf step l State.init evs)

end Notice
