import Cores.Notice.Cases

/-!
# F6: an unroutable notice is dropped with one ERROR line

Today: a notice whose issue is not recorded, has no tree, or has no recorded root writes one ERROR
line, and nobody is told (`outbox.go:2924-2927`, `notice_routing.go:63-67`, `:281-313`).

The plant: a notice to a role the core was told nothing of is removed at its raise with no effect.
It breaks `NoNoticeDropped` clause 2, where the model writes it on its issue with one alert: a role
the core knows nothing of has no holder that takes the notice. Restated from "sends it to the
controller": no agent carries a notice, the controller included, so a notice no recipient can take
goes onto its issue page (the owner's answer of 2026-12-19,
dispatch://INFRA-3570/ask/fb707f6b-8ac2-4358-a1b5-74b32d43ce39). `refutes` proves that the plant
breaks clause 2 at the raise of a notice to role 7, and `control` that the model meets the same
instance of it.
-/

namespace Notice.Faults.F6UnroutableDropped

open Notice Notice.Cases

def unroutable (s : State) : Target → Bool
  | .role r => (lookup r s.holders).isNone
  | .controller => false

def rules : Rules :=
  { Rules.model with
    raise := fun l s x => if unroutable s x.to then (none, []) else publish l s x }

def step : StepFn := rules.step

def before : State := after [ctlUp]
def raise : Event := .raise 1 (.role 7) .plain 1

/-- Clause 2 fails for the plant at the raise of a notice to role 7, of which the core was told
nothing: nothing is held after the step, and the step writes nothing. -/
theorem refutes : ¬ NoNoticeDropped step := by
  intro h
  exact absurd (h.2 l before 1 (.role 7) .plain 1 (by decide)) (by decide)

/--
info: 'Notice.Faults.F6UnroutableDropped.refutes' depends on axioms: [propext]
-/
#guard_msgs in #print axioms refutes

/-- The model meets the same instance of clause 2: it holds nothing after the raise, and writes the
notice on its issue with one alert. The plant holds nothing and writes nothing. -/
theorem control : find 1 before.notices = none ∧
    find 1 (Notice.step l before raise).1.notices = none ∧
    MovesOn 1 (Notice.step l before raise).2 ∧
    (Notice.step l before raise).2 = [.issue 1, .alert 1] ∧
    find 1 (step l before raise).1.notices = none ∧ (step l before raise).2 = [] := by
  decide

/--
info: 'Notice.Faults.F6UnroutableDropped.control' depends on axioms: [propext]
-/
#guard_msgs in #print axioms control

end Notice.Faults.F6UnroutableDropped
