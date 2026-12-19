import Cores.Notice.Cases

/-!
# C3: a wake of the controller while none is registered queues nothing

Today: `wakeController` queues nothing while no controller is registered (`admit/admit.go:1045-1051`);
that covers the tick, todo, slot-free and, through `TellController` (`:1069-1077`), provider-errors
notices. Only the stalled-tree notice tries again at a later pass.

The plant: the raise of a notice to the controller while the controller has no holder holds nothing
and writes nothing. It breaks `NoNoticeDropped` clause 2, where the model moves it onto its issue
page with one alert. Restated from "writes it into the outage item": the core writes nothing into
the outage item any more, and a notice addressed to a controller Legion cannot start goes on its
issue page as any notice does (the owner's answer of 2026-12-19,
dispatch://INFRA-3570/ask/fb707f6b-8ac2-4358-a1b5-74b32d43ce39; LEGION, 00:52-00:59Z). `refutes`
proves that the plant breaks clause 2 at this raise, and `control` that the model meets the same
instance of it.
-/

namespace Notice.Faults.C3NoControllerDropped

open Notice Notice.Cases

def rules : Rules :=
  { Rules.model with
    raise := fun l s x =>
      if x.to == .controller && s.controller.state == .none then (none, []) else publish l s x }

def step : StepFn := rules.step

def raise : Event := .raise 1 .controller .plain 1

/-- Clause 2 fails for the plant at the raise of a notice to the controller with none registered:
nothing is held after the step, and the step writes nothing. -/
theorem refutes : ¬ NoNoticeDropped step := by
  intro h
  exact absurd (h.2 l State.init 1 .controller .plain 1 (by decide)) (by decide)

/--
info: 'Notice.Faults.C3NoControllerDropped.refutes' depends on axioms: [propext]
-/
#guard_msgs in #print axioms refutes

/-- The model meets the same instance of clause 2: it writes the notice on its issue with one alert.
The plant holds nothing and writes nothing. -/
theorem control : MovesOn 1 (Notice.step l State.init raise).2 ∧
    (Notice.step l State.init raise).2 = [.issue 1, .alert 1] ∧
    find 1 (step l State.init raise).1.notices = none ∧ (step l State.init raise).2 = [] := by
  decide

/--
info: 'Notice.Faults.C3NoControllerDropped.control' depends on axioms: [propext]
-/
#guard_msgs in #print axioms control

end Notice.Faults.C3NoControllerDropped
