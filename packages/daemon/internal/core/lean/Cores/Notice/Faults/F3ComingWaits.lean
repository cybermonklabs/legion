import Cores.Notice.Cases

/-!
# F3: a notice to an architect whose start is coming waits as long as that start does

Today: an architect whose claim ended, with a start that brings it work queued or its claim made
since (`architectComing`, `notice_routing.go:466-491`), holds the notice (`notice_exceptions.go:268-275`)
for as long as that start takes; a start that waits in the admission line without end makes this
wait without end too [INFERENCE in `notices-read.md`].

The plant: a notice to a startable holder is published and a start asked, and it then waits there
with no keep while the holder stays startable. It breaks `NoticeReachesSomeone` clause 5: at 10, its
raise's time plus the keep, the plant has not moved it on, where the model sends it to the
controller.
-/

namespace Notice.Faults.F3ComingWaits

open Notice Notice.Cases

def rules : Rules :=
  { Rules.model with
    settle := fun l s x =>
      if (holderOf s x.target).startable then
        if canSend s x then (some x, []) else moveOn l s x
      else settle l s x }

def step : StepFn := rules.step

def evs : List Event := [ctlUp, role1 startable, .raise 1 r1 .plain 0, .tick 10]

example : effectsAt step l evs 2 = [.deliver 1 1 1, .start 1 r1] ∧ effectsAt step l evs 3 = [] ∧
    effectsAt Notice.step l evs 3 = [.escalate 1 2] := by decide

end Notice.Faults.F3ComingWaits
