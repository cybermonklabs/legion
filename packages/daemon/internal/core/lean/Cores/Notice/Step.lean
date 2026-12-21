import Cores.Notice.State

/-!
# The notice core's step

`step l s e` applies one event. It first sets the clock to the event's runner time where that is
later, then applies the event (`Rules.apply`), then settles every notice it holds (`settle`, over
the list by `sweep`). Five rules decide each notice, and a planted fault replaces one of them
(`Rules`):

- `publish`, at a raise: send the notice to its recipient when the recipient takes it (`canSend`):
  `deliver` to a role, `escalate` to the controller, with `start` where the recipient's holder is
  startable; otherwise move it on at once (`moveOn`). Each publish leaves the notice awaiting its
  answer.
- `onResult`, at Envoy's answer to the notice's current publish, which ends its wait for the answer:
  `stored` (200 `holder`) and `held` keep it, its receipt owed; `refused` moves it on at once;
  `failed` publishes it again under the same keep, or moves it on where it must move (`mustMove`).
  No answer ends it (LEGION for #10420, 2026-12-18 15:35Z and 15:58Z).
- `expire`, at Envoy's dead letter of the copy it kept for the notice's recipient: a notice that
  awaits no answer moves on; a dead letter of a copy for another target, or a late one, changes
  nothing (LEGION, 2026-12-18 04:39Z for a role, 08:25Z for the controller). A publish answered
  `stored` has such a dead letter when the holder loses the role before its session acknowledges
  the frame, and the takeover's copy on the kept lane expires.
- `takeCopy`, at Envoy's receipt that a session took the notice, which Envoy sends once the
  session's consumer acknowledged the frame: the notice ends, so no bound sends it on afterwards.
  It is the one rule that ends a notice as taken.
- `settle`, after every event: a notice that awaits no answer, and whose recipient no longer takes
  it or whose bound ended (`Limits.bound`: Envoy's keep plus its longest expiry lag, for when no
  dead letter comes), moves on (`mustMove`).

A notice whose current publish has no answer stays put: no rule moves it until that publish is
answered (ProtocolModels' Quint model, #10368), so no move sends it on while its copy may still be
in flight to its recipient. The answer's step settles it at once.

`moveOn` emits a Dispatch message on the notice's issue and one alert, and stops holding the notice.
Ordinary notices use workflow eligibility: a session runs or Legion can start one. Live-only
notices use a separate report that a role already runs in an unpaused project. A holder that
becomes startable can start only for ordinary notices.
-/

namespace Notice

/-- R14 and R42: `h` takes a notice: its issue is eligible, and its session runs or Legion can start
one. -/
def Holder.takes (h : Holder) : Bool :=
  h.eligible && (h.state == .running || h.state == .startable)

/-- R14: an eligible holder that Legion can start. -/
def Holder.startable (h : Holder) : Bool := h.eligible && h.state == .startable

/-- A publish needs the holder to take this notice's mode. Only an ordinary plain notice can go
to the controller. -/
def canSend (s : State) (x : Notice) : Bool :=
  match x.target with
  | .controller =>
    Kind.casesOn (motive := fun _ => Bool) x.kind true false false false &&
      (holderOf s .controller).takes
  | .role r =>
    let h := holderOf s (.role r)
    bif x.kind.liveOnly then h.liveEligible && (h.state == .running) else h.takes

/-- The time Envoy is asked to keep `x`'s next publish: the time left of the keep from `x`'s first
publish, its `sent` plus `Limits.keep` less the clock, floored to Envoy's grain (`Limits.floor`;
Envoy takes whole minutes only, `bus.ParseKeepFor`). The first publish asks for the whole keep,
since `sent` is that publish's time, and each later publish asks for what is left, so Envoy's copy
ends by `sent + keep` however often the core publishes again (ProtocolModels' Quint model, #10368);
flooring only shortens it. -/
def keepLeft (l : Limits) (s : State) (x : Notice) : Time := l.floor (x.sent + l.keep - s.now)

/-- Is at least one grain of keep left for `x`? The core publishes `x` again only while there is
(`onResult`'s `failed`); with less left, the notice waits at its recipient for its bound or its dead
letter, as with none left, since Envoy cannot take a keep below one grain. -/
def hasKeepLeft (l : Limits) (s : State) (x : Notice) : Bool :=
  decide (s.now + l.grain ≤ x.sent + l.keep)

/-- The publish of `x`'s current attempt to its recipient, with the keep Envoy is asked for: the
time left of the keep from `x`'s first publish. -/
def sendTo (l : Limits) (s : State) (x : Notice) : List Effect :=
  match x.target with
  | .role r => [.deliver x.id r x.attempts (keepLeft l s x)]
  | .controller => [.escalate x.id x.attempts (keepLeft l s x)]

/-- A start for an ordinary notice whose recipient is startable. -/
def startFor (s : State) (x : Notice) : List Effect :=
  if (holderOf s x.target).startable && !x.kind.liveOnly then [.start x.id x.target] else []

/-- `x`'s next publish, to the same recipient and under the same keep, awaiting its answer. -/
def bump (x : Notice) : Notice := { x with attempts := x.attempts + 1, awaiting := true }

/-- `x` with its current publish answered. -/
def answered (x : Notice) : Notice := { x with awaiting := false }

/-- `x` leaves its recipient: written on its issue as a Dispatch message, with one alert, and held
no more. No agent carries it, the controller included (the owner's answer of 2026-12-19), and the
issue write is the runner's, retried until Dispatch takes it (`State.lean`). -/
def moveOn (_l : Limits) (_s : State) (x : Notice) : Option Notice × List Effect :=
  (none, [.issue x.id, .alert x.id])

/-- The next publish of `x` to its recipient, or its move on where the recipient does not take it.
The keep is not moved: `sent` stays, and the publish asks Envoy for the time left of it
(`keepLeft`). -/
def publish (l : Limits) (s : State) (x : Notice) : Option Notice × List Effect :=
  if canSend s x then (some (bump x), sendTo l s (bump x) ++ startFor s (bump x))
  else moveOn l s x

/-- Envoy's dead letter of the copy of `x` it kept for target `t`: Envoy dropped that copy, so `x`
moves on now, where `t` is its recipient and it awaits no answer to its current publish. A dead
letter of a copy for another target changes nothing. -/
def expire (l : Limits) (s : State) (x : Notice) (t : Target) : Option Notice × List Effect :=
  if x.target = t ∧ x.awaiting = false then moveOn l s x else (some x, [])

/-- Envoy's receipt that a session took `x`: `x` leaves the core with no effect, so no bound sends it
on afterwards (LEGION, 2026-12-18 08:25Z; for #10420, 15:35Z and 15:58Z). -/
def takeCopy (_l : Limits) (_s : State) (_x : Notice) : Option Notice × List Effect := (none, [])

/-- `x` must leave its recipient: it awaits no answer, and the recipient does not take it or its
bound ended. -/
def mustMove (l : Limits) (s : State) (x : Notice) : Bool :=
  !x.awaiting && (!canSend s x || decide (x.sent + l.bound x.target ≤ s.now))

/-- After every event: `x` moves on when it must, and waits otherwise. -/
def settle (l : Limits) (s : State) (x : Notice) : Option Notice × List Effect :=
  if mustMove l s x then moveOn l s x else (some x, [])

/-- Envoy's answer to `x`'s current publish, which ends its wait for that answer. A stored or kept
publish leaves `x` held, its receipt owed. A failed publish goes again only while its keep has time
left (`hasKeepLeft`): with none left, `x` waits for its bound, so no publish
asks Envoy to keep a copy past that bound (ProtocolModels' Quint model, #10368; LEGION's fix of
2026-12-18). -/
def onResult (l : Limits) (s : State) (x : Notice) : Outcome → Option Notice × List Effect
  | .stored => (some (answered x), [])
  | .held => (some (answered x), [])
  | .refused _ => moveOn l s x
  | .failed =>
    if mustMove l s (answered x) then moveOn l s x
    else if hasKeepLeft l s x then publish l s x
    else (some (answered x), [])

/-- The five rules that decide a notice: at its raise (given the new notice with no publish), at a
result of its current publish, at Envoy's dead letter of one of its kept copies, at Envoy's receipt
that a session took its kept copy, and after every event. A planted fault replaces one. -/
structure Rules where
  raise : Limits → State → Notice → Option Notice × List Effect
  result : Limits → State → Notice → Outcome → Option Notice × List Effect
  expire : Limits → State → Notice → Target → Option Notice × List Effect
  taken : Limits → State → Notice → Option Notice × List Effect
  settle : Limits → State → Notice → Option Notice × List Effect

def Rules.model : Rules := ⟨publish, onResult, Notice.expire, takeCopy, Notice.settle⟩

/-- `s` with `t`'s holder told as `h`. -/
def setHolder (s : State) : Target → Holder → State
  | .controller, h => { s with controller := h.forController }
  | .role r, h => { s with holders := (r, h) :: s.holders.filter (fun p => p.1 != r) }

/-- The notices with the first of id `n` replaced by `o`, or removed where `o` is none. -/
def update (n : Id) (o : Option Notice) : List Notice → List Notice
  | [] => []
  | x :: xs => if x.id = n then o.toList ++ xs else x :: update n o xs

/-- `f` on each notice in turn: the notices it keeps, in order. -/
def sweepNotices (f : Notice → Option Notice × List Effect) (xs : List Notice) : List Notice :=
  xs.flatMap fun x => (f x).1.toList

/-- `f` on each notice in turn: its effects, in order. -/
def sweepEffects (f : Notice → Option Notice × List Effect) (xs : List Notice) : List Effect :=
  xs.flatMap fun x => (f x).2

/-- The notice a raise creates: now, with no publish. -/
def fresh (s : State) (n : Id) (t : Target) (k : Kind) : Notice :=
  ⟨n, t, k, s.now, 0, s.now, false⟩

/-- The starts a holder event asks for ordinary notices at a startable target. -/
def holderStarts (ns : List Notice) (t : Target) (h : Holder) : List Effect :=
  if (h.forTarget t).startable then
    ns.filterMap fun x => if (x.target == t) && !x.kind.liveOnly then some (.start x.id t) else none
  else []

/-- The event's own change. A raise of an id the core holds changes nothing; a new notice is
created now, with no publish, and given to the raise rule. A result answers the notice's current
publish only; any other result changes nothing. A dead letter goes to the expire rule of the notice
it names, and a take receipt to its taken rule, if the core holds it. A withdrawal with proof of
no stored copy ends only its notice, regardless of whether that notice still awaits a result. A
holder event asks a start for each ordinary notice that waits at a target made startable. -/
def Rules.apply (R : Rules) (l : Limits) (s : State) : Event → State × List Effect
  | .raise n t k _ =>
    if (find n s.notices).isSome then (s, [])
    else ({ s with notices := s.notices ++ (R.raise l s (fresh s n t k)).1.toList },
      (R.raise l s (fresh s n t k)).2)
  | .result n a o _ =>
    match find n s.notices with
    | some x =>
      if x.attempts = a then
        ({ s with notices := update n (R.result l s x o).1 s.notices }, (R.result l s x o).2)
      else (s, [])
    | none => (s, [])
  | .holder t h _ => (setHolder s t h, holderStarts s.notices t h)
  | .tick _ => (s, [])
  | .expired n t _ =>
    match find n s.notices with
    | some x =>
      ({ s with notices := update n (R.expire l s x t).1 s.notices }, (R.expire l s x t).2)
    | none => (s, [])
  | .taken n _ _ =>
    match find n s.notices with
    | some x => ({ s with notices := update n (R.taken l s x).1 s.notices }, (R.taken l s x).2)
    | none => (s, [])
  | .withdrawUnsent n _ => ({ s with notices := update n none s.notices }, [])

/-- The state the event sees: the clock set to its runner time where that is later. -/
def clocked (s : State) (e : Event) : State := { s with now := max s.now e.time }

/-- One step: the clock, the event, then every notice settled. -/
def Rules.step (R : Rules) (l : Limits) (s : State) (e : Event) : State × List Effect :=
  let s₂ := (R.apply l (clocked s e) e).1
  ({ s₂ with notices := sweepNotices (R.settle l s₂) s₂.notices },
    (R.apply l (clocked s e) e).2 ++ sweepEffects (R.settle l s₂) s₂.notices)

/-- The notice core's step. -/
def step : Limits → State → Event → State × List Effect := Rules.model.step

end Notice
