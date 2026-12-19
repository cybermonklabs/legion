import Cores.Notice.Cases

/-!
# F12: the obligation table's owner notice goes through the same executor, and only the table's
controller point tells the controller

Today: the table's own owner notice (`core-obligation-owner`) is queued as an outbox notice
(`corerun/workflowcore/composed.go:293-295`) and routed to its claim (`notice_routing.go:374-381`),
so F1 to F10 apply to it. For a step or start obligation the table's controller point still fires
(`core/daemon/table.go:370-373`), at the deadline minus (s/2 + n + 3r): `gap`, 1,880,000 ms (31
minutes 20 seconds) after the owner check under `DefaultLimits` (`core/daemon/table.go:63-71`).

The plant: a notice whose recipient cannot take it waits there, unpublished, and moves on (onto its
issue page with one alert) only `gap` after its creation, at the table's controller point. It
breaks `NoticeReachesSomeone` clause 4: the raise of a notice to a suspended owner moves it nowhere
in that step, where the model writes it on its issue with one alert at once. `refutes` proves that
the plant breaks clause 4 at this raise, and `control` that the model meets the same instance of it.

Restated for the owner's answer of 2026-12-19
(dispatch://INFRA-3570/ask/fb707f6b-8ac2-4358-a1b5-74b32d43ce39: "When Legion cannot start the agent
that a notice is for", the notice goes on its issue page with one post in #fleet-alerts, with
LEGION's rulings of 00:49Z and 00:52-00:59Z): the model's move at the raise, and the plant's late
one, are now that write and that alert, where both were a publish to the controller. The plant
still differs from the model only in when it moves: at `gap` after creation, not at once.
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

/-- Clause 4 fails for the plant at the raise of a notice to a suspended owner: the owner cannot take
the notice after the step, and the step moves it nowhere. -/
theorem refutes : ¬ NoticeReachesSomeone step := by
  intro h
  exact absurd (h.2.2.2.1 l before 1 r1 .plain 1 (by decide) (by decide)) (by decide)

/--
info: 'Notice.Faults.F12TableTellsLater.refutes' depends on axioms: [propext]
-/
#guard_msgs in #print axioms refutes

/-- The model meets the same instance of clause 4: the owner cannot take the notice, and the step
writes it on its issue with one alert. The plant moves it nowhere at the raise, and onto its issue
page only at `1 + gap`. -/
theorem control : find 1 before.notices = none ∧ ¬ MayWait (Notice.step l before raise).1 r1 .plain ∧
    MovesOn 1 (Notice.step l before raise).2 ∧
    (Notice.step l before raise).2 = [.issue 1, .alert 1] ∧
    ¬ MayWait (step l before raise).1 r1 .plain ∧ ¬ MovesOn 1 (step l before raise).2 ∧
    (step l (step l before raise).1 (.tick gap)).2 = [] ∧
    (step l (step l before raise).1 (.tick (1 + gap))).2 = [.issue 1, .alert 1] := by
  decide

/--
info: 'Notice.Faults.F12TableTellsLater.control' depends on axioms: [propext]
-/
#guard_msgs in #print axioms control

end Notice.Faults.F12TableTellsLater
