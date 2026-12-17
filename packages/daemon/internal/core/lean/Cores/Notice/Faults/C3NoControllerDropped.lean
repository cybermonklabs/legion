import Cores.Notice.Cases

/-!
# C3: a wake of the controller while none is registered queues nothing

Today: `wakeController` queues nothing while no controller is registered (`admit/admit.go:1045-1051`);
that covers the tick, todo, slot-free and, through `TellController` (`:1069-1077`), provider-errors
notices. Only the stalled-tree notice tries again at a later pass.

The plant: the raise of a notice to the controller while the controller has no holder holds nothing
and writes nothing. It breaks `NoNoticeDropped` clause 2, where the model writes it into the outage
item.
-/

namespace Notice.Faults.C3NoControllerDropped

open Notice Notice.Cases

def rules : Rules :=
  { Rules.model with
    raise := fun l s x =>
      if x.to == .controller && s.controller.state == .none then (none, []) else publish l s x }

def step : StepFn := rules.step

def raise : Event := .raise 1 .controller .plain 1

example : find 1 (step l State.init raise).1.notices = none ∧ (step l State.init raise).2 = [] ∧
    (Notice.step l State.init raise).2 = [.outage 1] := by decide

end Notice.Faults.C3NoControllerDropped
