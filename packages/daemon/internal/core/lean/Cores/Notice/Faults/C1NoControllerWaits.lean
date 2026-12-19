import Cores.Notice.Cases

/-!
# C1: a controller notice with no controller registered waits with no bound

Today: `controllerHolds` answers a routine wait while no controller session is registered
(`outbox.go:3859-3862`, `:3936-3937`); it is logged at DEBUG after its first attempt, has no bound,
and no person is told.

The plant: a notice to the controller while the controller has no holder waits, unpublished, with
no keep. It breaks `NoticeReachesSomeone` clause 4: the raise moves it nowhere, where the model
moves it onto its issue page with one alert at once (the owner's answer of 2026-12-19,
dispatch://INFRA-3570/ask/fb707f6b-8ac2-4358-a1b5-74b32d43ce39: when Legion cannot start the agent
a notice is for, the notice goes on its issue page with one post in #fleet-alerts; LEGION's ruling of
00:52-00:59Z gives a notice addressed to the controller the same rule). Restated from "writes it into
the outage item" (R42: "A notice the controller itself cannot take goes to the project's outage
item"): the core writes nothing into the outage item any more. `refutes` proves that the plant
breaks clause 4 at this raise, and `control` that the model meets the same instance of it.
-/

namespace Notice.Faults.C1NoControllerWaits

open Notice Notice.Cases

def unregistered (s : State) (x : Notice) : Bool := x.target == .controller && s.controller.state == .none

def rules : Rules :=
  { Rules.model with
    raise := fun l s x => if unregistered s x then (some x, []) else publish l s x
    settle := fun l s x => if unregistered s x then (some x, []) else settle l s x }

def step : StepFn := rules.step

def raise : Event := .raise 1 .controller .plain 1

/-- Clause 4 fails for the plant at the raise of a notice to the controller with none registered:
the controller cannot take the notice after the step, and the step moves it nowhere. -/
theorem refutes : ¬ NoticeReachesSomeone step := by
  intro h
  exact absurd (h.2.2.2.1 l State.init 1 .controller .plain 1 (by decide) (by decide)) (by decide)

/--
info: 'Notice.Faults.C1NoControllerWaits.refutes' depends on axioms: [propext]
-/
#guard_msgs in #print axioms refutes

/-- The model meets the same instance of clause 4: the controller cannot take the notice, and the
step writes it on its issue with one alert and holds it no more. The plant keeps it and writes
nothing. -/
theorem control : ¬ MayWait (Notice.step l State.init raise).1 .controller .plain ∧
    MovesOn 1 (Notice.step l State.init raise).2 ∧
    (Notice.step l State.init raise).2 = [.issue 1, .alert 1] ∧
    find 1 (Notice.step l State.init raise).1.notices = none ∧
    ¬ MayWait (step l State.init raise).1 .controller .plain ∧
    ¬ MovesOn 1 (step l State.init raise).2 ∧
    find 1 (step l State.init raise).1.notices ≠ none := by
  decide

/--
info: 'Notice.Faults.C1NoControllerWaits.control' depends on axioms: [propext]
-/
#guard_msgs in #print axioms control

end Notice.Faults.C1NoControllerWaits
