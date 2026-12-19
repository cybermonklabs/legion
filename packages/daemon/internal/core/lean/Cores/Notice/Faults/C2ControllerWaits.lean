import Cores.Notice.Cases

/-!
# C2: a controller notice to a registered controller that is not the live holder waits with no bound

Today: a registered controller that is not the listener's live holder of its role, and a publish
answered no holder or unresponsive, keep the row waiting on the outbox's backoff with no bound
(`outbox.go:3939-3946`, `:3874-3876`).

The plant: a notice at the controller has no keep: it waits there while the controller's holder
takes notices, however long no session takes it. It breaks `NoticeReachesSomeone` clause 7: in a run
whose every publish is answered within 1 ms (`AnswersWithin`, `R` = 1), a notice addressed to a
startable controller that Envoy holds, and no session takes, has not moved onto its issue page at
16, its publish's time plus the bound plus `R`, where the model moves it there with one alert.
Restated from "has not gone into the outage item": a notice the controller does not take within the
bound goes onto its issue page now, and the core writes nothing into the outage item (the owner's
answer of 2026-12-19, dispatch://INFRA-3570/ask/fb707f6b-8ac2-4358-a1b5-74b32d43ce39; LEGION,
00:52-00:59Z). `refutes` proves that the plant breaks clause 7 in this run, and `control` that the
model meets the same instance of it.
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
  [.holder .controller startable 0, .raise 1 .controller .plain 0, .result 1 1 .held 1, .tick 16]

/-- Clause 7 fails for the plant in `evs`, whose every publish is answered within 1 ms: from the
publish to the controller (event 1, at 0) to event 3 (at 16, the publish's time plus the bound plus
1), no session takes the notice and the plant does not move it onto its issue page. -/
theorem refutes : ¬ NoticeReachesSomeone step := by
  intro h
  obtain ⟨m, hk, hj, hm⟩ := h.2.2.2.2.2.2 l evs 1 1 1 1 10 (.raise 1 .controller .plain 0) 3
    (.tick 16)
    (monotone_of_pairwise (by decide)) (by decide) (by decide) (by decide) (by decide) (by decide)
    (by decide)
  obtain rfl | rfl | rfl : m = 1 ∨ m = 2 ∨ m = 3 := by omega
  all_goals exact absurd hm (by decide)

/--
info: 'Notice.Faults.C2ControllerWaits.refutes' depends on axioms: [propext, Quot.sound]
-/
#guard_msgs in #print axioms refutes

/-- The model meets the same instance of clause 7: it publishes the notice to the controller at
event 1 and moves it onto its issue page with one alert at event 3. The plant does nothing after the
publish. -/
theorem control : Effect.escalate 1 1 10 ∈ effectsAt Notice.step l evs 1 ∧
    MovesOn 1 (effectsAt Notice.step l evs 3) ∧
    effectsAt step l evs 1 = [.escalate 1 1 10, .start 1 .controller] ∧
    effectsAt step l evs 2 = [] ∧ effectsAt step l evs 3 = [] ∧
    effectsAt Notice.step l evs 3 = [.issue 1, .alert 1] := by
  decide

/--
info: 'Notice.Faults.C2ControllerWaits.control' depends on axioms: [propext]
-/
#guard_msgs in #print axioms control

end Notice.Faults.C2ControllerWaits
