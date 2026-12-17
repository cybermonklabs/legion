import Cores.Notice.Cases

/-!
# F12: the obligation table's owner notice goes through the same executor, and only the table's
controller point tells the controller

Today: the table's own owner notice (`core-obligation-owner`) is queued as an outbox notice
(`corerun/workflowcore/composed.go:293-295`) and routed to its claim (`notice_routing.go:374-381`),
so F1 to F10 apply to it. For a step or start obligation the table's controller point still fires
(`core/daemon/table.go:370-373`), at the deadline minus (s/2 + n + 3r): `gap`, 1,880,000 ms (31
minutes 20 seconds) after the owner check under `DefaultLimits` (`core/daemon/table.go:63-71`).

The plant: a notice whose target cannot take it waits there, unpublished, and goes to the
controller only `gap` after its creation. It breaks `NoticeReachesSomeone` clause 3: the raise of a
notice to a suspended owner moves it nowhere in that step, where the model sends it to the
controller at once.
-/

namespace Notice.Faults.F12TableTellsLater

open Notice Notice.Cases

/-- The table's controller point after its owner check: s/2 + n + 2r under `DefaultLimits`. -/
def gap : Time := 1_880_000

def rules : Rules :=
  { Rules.model with
    raise := fun l s x => if canSend s x then publish l s x else (some x, [])
    settle := fun l s x =>
      if x.attempts = 0 then
        if x.created + gap ≤ s.now then moveOn l s x else (some x, [])
      else settle l s x }

def step : StepFn := rules.step

def before : State := after [ctlUp, role1 (held .suspended)]
def raise : Event := .raise 1 r1 .plain 1

example : ¬ MovesOn 1 r1 .plain (step l before raise).2 ∧ ¬ MayWait (step l before raise).1 r1 .plain ∧
    (Notice.step l before raise).2 = [.escalate 1 1] ∧
    (step l (step l before raise).1 (.tick (1 + gap))).2 = [.escalate 1 1] := by decide

end Notice.Faults.F12TableTellsLater
