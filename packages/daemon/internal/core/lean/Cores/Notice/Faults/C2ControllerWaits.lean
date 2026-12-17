import Cores.Notice.Cases

/-!
# C2: a controller notice to a registered controller that is not the live holder waits with no bound

Today: a registered controller that is not the listener's live holder of its role, and a publish
answered no holder or unresponsive, keep the row waiting on the outbox's backoff with no bound
(`outbox.go:3939-3946`, `:3874-3876`).

The plant: a notice at the controller has no keep: it waits there while the controller's holder
takes notices, however long no session takes it. It breaks `NoticeReachesSomeone` clause 6: a
notice to a startable controller that Envoy holds, and no session takes, has not gone into the
outage item at 10, its publish's time plus the keep, where the model writes it there.
-/

namespace Notice.Faults.C2ControllerWaits

open Notice Notice.Cases

def rules : Rules :=
  { Rules.model with
    settle := fun l s x =>
      if x.target = .controller then
        if canSend s x then (some x, []) else moveOn l s x
      else settle l s x }

def step : StepFn := rules.step

def evs : List Event :=
  [.holder .controller startable 0, .raise 1 .controller .plain 0, .result 1 1 .held 1, .tick 10]

example : effectsAt step l evs 1 = [.escalate 1 1, .start 1 .controller] ∧
    effectsAt step l evs 2 = [] ∧ effectsAt step l evs 3 = [] ∧
    effectsAt Notice.step l evs 3 = [.outage 1] := by decide

end Notice.Faults.C2ControllerWaits
