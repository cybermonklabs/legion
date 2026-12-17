import Cores.Notice.State

/-!
# The notice core's step

`step l s e` applies one event. It first sets the clock to the event's runner time where that is
later, then applies the event (`Rules.apply`), then settles every notice it holds (`settle`, over
the list by `sweep`). Three rules decide each notice, and a planted fault replaces one of them
(`Rules`):

- `publish`, at a raise: send the notice to its target when the target takes it (`canSend`):
  `deliver` to a role, `escalate` to the controller, with `start` where the target's holder is
  startable; otherwise move it on at once (`moveOn`).
- `onResult`, at Envoy's answer to the notice's current publish: `reached` ends it; `held` keeps it;
  `refused` moves it on at once; `failed` publishes it again under the same keep.
- `settle`, after every event: a notice whose target no longer takes it, or whose keep at that
  target ended, moves on (`mustMove`).

`moveOn` is R42's and R14's order: a plain notice at its recipient goes to the controller when the
controller takes it, else into the outage item; a plain notice at the controller goes into the
outage item; an upgrade notice is written on its issue with one alert, and never goes to the
controller. A holder takes a notice when its issue is eligible and its session runs or Legion can
start it (`Holder.takes`). A holder event that makes a target startable asks a start for each
notice that waits at it. The core keeps no notice that waits for anything but a session to take it.
-/

namespace Notice

/-- R14 and R42: `h` takes a notice: its issue is eligible, and its session runs or Legion can start
one. -/
def Holder.takes (h : Holder) : Bool :=
  h.eligible && (h.state == .running || h.state == .startable)

/-- R14: an eligible holder that Legion can start. -/
def Holder.startable (h : Holder) : Bool := h.eligible && h.state == .startable

/-- The core may send `x` to its current target: the target takes it, and an upgrade notice never
goes to the controller. -/
def canSend (s : State) (x : Notice) : Bool :=
  (holderOf s x.target).takes && !(x.kind == .upgrade && x.target == .controller)

/-- The publish of `x`'s current attempt to its current target. -/
def sendTo (x : Notice) : List Effect :=
  match x.target with
  | .role r => [.deliver x.id r x.attempts]
  | .controller => [.escalate x.id x.attempts]

/-- A start of `x`'s target for `x`, where its holder is startable. -/
def startFor (s : State) (x : Notice) : List Effect :=
  if (holderOf s x.target).startable then [.start x.id x.target] else []

/-- `x` leaves its current target: an upgrade notice onto its issue with one alert; a plain notice
at the controller into the outage item; a plain notice at its recipient to the controller, when the
controller takes it, else into the outage item. A notice that goes to the controller starts the
controller's keep now; where that keep is 0 it ends at once, into the outage item. -/
def moveOn (l : Limits) (s : State) (x : Notice) : Option Notice × List Effect :=
  match x.kind, x.target with
  | .upgrade, _ => (none, [.issue x.id, .alert x.id])
  | .plain, .controller => (none, [.outage x.id])
  | .plain, .role _ =>
    if s.controller.takes then
      let y := { x with escalated := true, attempts := x.attempts + 1, sent := s.now }
      let effs := sendTo y ++ startFor s y
      if y.sent + l.keep ≤ s.now then (none, effs ++ [.outage x.id]) else (some y, effs)
    else (none, [.outage x.id])

/-- The next publish of `x` to its current target, or its move on where the target does not take
it. The target's keep is not moved: `sent` stays. -/
def publish (l : Limits) (s : State) (x : Notice) : Option Notice × List Effect :=
  if canSend s x then
    let y := { x with attempts := x.attempts + 1 }
    (some y, sendTo y ++ startFor s y)
  else moveOn l s x

/-- `x` must leave its current target: the target does not take it, or its keep there ended. -/
def mustMove (l : Limits) (s : State) (x : Notice) : Bool :=
  !canSend s x || decide (x.sent + l.keep ≤ s.now)

/-- After every event: `x` moves on when it must, and waits otherwise. -/
def settle (l : Limits) (s : State) (x : Notice) : Option Notice × List Effect :=
  if mustMove l s x then moveOn l s x else (some x, [])

/-- Envoy's answer to `x`'s current publish. -/
def onResult (l : Limits) (s : State) (x : Notice) : Outcome → Option Notice × List Effect
  | .reached => (none, [])
  | .held => (some x, [])
  | .refused _ => moveOn l s x
  | .failed => publish l s x

/-- The three rules that decide a notice: at its raise (given the new notice with no publish), at a
result of its current publish, and after every event. A planted fault replaces one. -/
structure Rules where
  raise : Limits → State → Notice → Option Notice × List Effect
  result : Limits → State → Notice → Outcome → Option Notice × List Effect
  settle : Limits → State → Notice → Option Notice × List Effect

def Rules.model : Rules := ⟨publish, onResult, Notice.settle⟩

/-- `s` with `t`'s holder told as `h`. -/
def setHolder (s : State) : Target → Holder → State
  | .controller, h => { s with controller := h }
  | .role r, h => { s with holders := (r, h) :: s.holders.filter (fun p => p.1 != r) }

/-- The notices with the first of id `n` replaced by `o`, or removed where `o` is none. -/
def update (n : Id) (o : Option Notice) : List Notice → List Notice
  | [] => []
  | x :: xs => if x.id = n then o.toList ++ xs else x :: update n o xs

/-- `f` on each notice in turn: the notices it keeps, in order, and its effects, in order. -/
def sweep (f : Notice → Option Notice × List Effect) : List Notice → List Notice × List Effect
  | [] => ([], [])
  | x :: xs =>
    let (o, effs) := f x
    let (ys, rest) := sweep f xs
    (o.toList ++ ys, effs ++ rest)

/-- The event's own change. A raise of an id the core holds changes nothing; a new notice is
created now, with no publish, and given to the raise rule. A result answers the notice's current
publish only; any other result changes nothing. A holder event records the holder, and asks a
start for each notice that waits at a target made startable. -/
def Rules.apply (R : Rules) (l : Limits) (s : State) : Event → State × List Effect
  | .raise n t k _ =>
    if (find n s.notices).isSome then (s, [])
    else
      let (o, effs) := R.raise l s ⟨n, t, k, s.now, 0, false, s.now⟩
      ({ s with notices := s.notices ++ o.toList }, effs)
  | .result n a o _ =>
    match find n s.notices with
    | some x =>
      if x.attempts = a then
        let (o', effs) := R.result l s x o
        ({ s with notices := update n o' s.notices }, effs)
      else (s, [])
    | none => (s, [])
  | .holder t h _ =>
    let s' := setHolder s t h
    (s', if h.startable then
        s'.notices.filterMap fun x => if x.target = t then some (.start x.id t) else none
      else [])
  | .tick _ => (s, [])

/-- One step: the clock, the event, then every notice settled. -/
def Rules.step (R : Rules) (l : Limits) (s : State) (e : Event) : State × List Effect :=
  let s₁ := { s with now := max s.now e.time }
  let (s₂, effs) := R.apply l s₁ e
  let (ns, effs') := sweep (R.settle l s₂) s₂.notices
  ({ s₂ with notices := ns }, effs ++ effs')

/-- The notice core's step. -/
def step : Limits → State → Event → State × List Effect := Rules.model.step

end Notice
