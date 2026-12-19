import Cores.Notice.Cases

/-!
# D1: a notice written on its issue stays held, and is written and alerted again

The owner's answer of 2026-12-19 sends a notice its recipient cannot take onto its issue page "with
one post in #fleet-alerts" (dispatch://INFRA-3570/ask/fb707f6b-8ac2-4358-a1b5-74b32d43ce39), and
LEGION's restatement of 00:49Z has each notice reach exactly one of two places: its recipient, or
its issue page with its alert. The model's move holds the notice no more (`moveOn`,
`Cores/Notice/Step.lean`), so no later settle finds it.

The plant: the move writes the notice on its issue with its alert but keeps holding it, at its
recipient, its publish answered. Each later settle finds its recipient still unable to take it, so
it writes the notice and alerts it again, at every later event until a session takes it: a person
gets one post in #fleet-alerts per event instead of one. The plant moves a notice wherever the
model does: at its raise, at a refusal or a failed answer, at Envoy's dead letter, and at a settle.
It breaks `MovedOnOnce` on one run (`evs`): role 1 runs and the notice is published to it at 0;
Envoy keeps it (`held`, at 1); role 1 is suspended at 2 (event 4), so the step writes the notice on
its issue with its alert; the runner's tick at 3 (event 5) comes with no fresh raise between.

- `refutes` (clause 2): at event 5 the plant writes the notice on its issue and alerts it a second
  time.
- `refutes_held` (clause 1): the step at event 4 writes the notice on its issue and alerts it, and
  still holds it.
- `control`: the model, on the same run, writes and alerts the notice once at event 4, holds
  nothing after it, and names it in no effect at the tick; the plant still holds it after event 4
  and writes and alerts it again at the tick.
-/

namespace Notice.Faults.D1DoubleAlert

open Notice Notice.Cases

/-- The plant's move: the issue write and the alert, with the notice still held at its recipient,
its publish answered. -/
def writeAndKeep (_l : Limits) (_s : State) (x : Notice) : Option Notice × List Effect :=
  (some (answered x), [.issue x.id, .alert x.id])

/-- The model with each move made by `writeAndKeep`. -/
def rules : Rules :=
  { Rules.model with
    raise := fun l s x => if canSend s x then publish l s x else writeAndKeep l s x
    result := fun l s x o =>
      match o with
      | .refused _ => writeAndKeep l s x
      | .failed => if mustMove l s (answered x) then writeAndKeep l s x else onResult l s x .failed
      | _ => onResult l s x o
    expire := fun l s x t =>
      if x.target = t ∧ x.awaiting = false then writeAndKeep l s x else (some x, [])
    settle := fun l s x => if mustMove l s x then writeAndKeep l s x else (some x, []) }

def step : StepFn := rules.step

/-- Published to a running role 1 at 0, kept by Envoy at 1; role 1 is suspended at 2; a tick at 3. -/
def evs : List Event :=
  [ctlUp, role1 up, .raise 1 r1 .plain 0, .result 1 1 .held 1, .holder r1 (held .suspended) 2,
    .tick 3]

/-- Clause 2 fails for the plant: the step at event 4 writes notice 1 on its issue and alerts it,
and the step at event 5, with no fresh raise of the id between, alerts it again. -/
theorem refutes : ¬ MovedOnOnce step := by
  intro h
  have h4 : effectsAt step l evs 4 = [.issue 1, .alert 1] := by decide
  have h5 : effectsAt step l evs 5 = [.issue 1, .alert 1] := by decide
  have hfresh : ∀ i', 4 < i' → i' ≤ 5 → ¬ RaisedFresh step l evs i' 1 := by
    intro i' h1 h2
    obtain rfl : i' = 5 := by omega
    decide
  exact h.2 l evs 4 5 1 (by decide) (Or.inr (by rw [h4]; simp)) hfresh (.alert 1)
    (by rw [h5]; simp) rfl

/--
info: 'Notice.Faults.D1DoubleAlert.refutes' depends on axioms: [propext, Quot.sound]
-/
#guard_msgs in #print axioms refutes

/-- Clause 1 fails for the plant at event 4: the step writes notice 1 on its issue and alerts it,
and still holds it. -/
theorem refutes_held : ¬ MovedOnOnce step := by
  intro h
  exact absurd (h.1 l (stateAt step l evs 4) (.holder r1 (held .suspended) 2) 1
    (by unfold Unique; decide) (by decide)).2.1 (by decide)

/--
info: 'Notice.Faults.D1DoubleAlert.refutes_held' depends on axioms: [propext]
-/
#guard_msgs in #print axioms refutes_held

/-- The model on the same run: it writes notice 1 on its issue and alerts it once, at event 4,
holds nothing after it, and names it in no effect at the tick. The plant still holds it after event
4, and writes and alerts it again at the tick. -/
theorem control : effectsAt Notice.step l evs 4 = [.issue 1, .alert 1] ∧
    (stateAt Notice.step l evs 5).notices = [] ∧ effectsAt Notice.step l evs 5 = [] ∧
    ((stateAt step l evs 5).notices.map (·.id)) = [1] ∧
    effectsAt step l evs 5 = [.issue 1, .alert 1] := by
  decide

/--
info: 'Notice.Faults.D1DoubleAlert.control' depends on axioms: [propext]
-/
#guard_msgs in #print axioms control

end Notice.Faults.D1DoubleAlert
