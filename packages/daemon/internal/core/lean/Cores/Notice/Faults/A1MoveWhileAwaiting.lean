import Cores.Notice.Cases

/-!
# A1: a notice moves while its current publish has no answer

The faulty step moves a notice at its bound or when the recipient stops taking it, while the publish may
still have no answer. Across a daemon restart between the publish and its answer, a tick or a holder
event moves the notice on while the role's copy may still be in flight to the role, so the notice
reaches two places. ProtocolModels' Quint model plants this fault (#10368), and LEGION relayed its
rule on 2026-12-18: "a notice whose current publish has no answer stays put: no move until that
publish is answered".

The plant: the model's settle with no `awaiting` guard. It breaks `NoMoveWhileAwaiting` clause 2
(`refutes`): the notice is published to role 1 at 0 and no answer comes (the daemon restarted); at
the tick at 15, the bound's end, the plant moves it onto its issue page with one alert, where the
model leaves it as it is until its answer comes. `control` proves that the model meets the same
instance. Restated from "the plant sends it to the controller": the move is now onto the issue page
with its alert. The plant writes that message while the role may still take its copy.
-/

namespace Notice.Faults.A1MoveWhileAwaiting

open Notice Notice.Cases

def rules : Rules :=
  { Rules.model with
    settle := fun l s x =>
      if !canSend s x || decide (x.sent + l.bound x.target ≤ s.now) then moveOn l s x
      else (some x, []) }

def step : StepFn := rules.step

def before : State := after [ctlUp, role1 up, .raise 1 r1 .plain 0]
def tick : Event := .tick 15

/-- The notice `before` holds: published once to role 1, at 0, awaiting the answer. -/
def waiting : Notice := ⟨1, r1, .plain, 0, 1, 0, true⟩

/-- Clause 2 fails for the plant at the tick at 15: the notice awaits its answer, the tick is no
answer and no take, and the plant moves it onto its issue page and holds it no more. -/
theorem refutes : ¬ NoMoveWhileAwaiting step := by
  intro h
  exact absurd (h.2 l before tick 1 waiting (by unfold Unique; decide) (by decide) rfl (by decide)
    (by decide)).1 (by decide)

/--
info: 'Notice.Faults.A1MoveWhileAwaiting.refutes' depends on axioms: [propext]
-/
#guard_msgs in #print axioms refutes

/-- The model meets the same instance of clause 2: it leaves the notice as it is, with no effect.
The plant writes it on its issue with one alert while role 1's copy may still be in flight. -/
theorem control : find 1 before.notices = some waiting ∧
    find 1 (Notice.step l before tick).1.notices = some waiting ∧
    (Notice.step l before tick).2 = [] ∧
    (step l before tick).2 = [.issue 1, .alert 1] := by
  decide

/--
info: 'Notice.Faults.A1MoveWhileAwaiting.control' does not depend on any axioms
-/
#guard_msgs in #print axioms control

end Notice.Faults.A1MoveWhileAwaiting
