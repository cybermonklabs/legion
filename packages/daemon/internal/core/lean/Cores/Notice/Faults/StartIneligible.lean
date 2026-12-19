import Cores.Notice.Cases

/-!
# A start of a holder whose issue is not eligible

A reading INFRA-6532 R14 forbids ("No notice starts a session for an issue that is not eligible"),
planted so that `NoStartForIneligible` is seen to fail on a step that breaks it: the plant reads a
holder's state alone, not its eligibility, so a holder Legion could start but whose issue is in
backlog, unlabelled, under such an issue, or in a paused project still takes the notice, and is
started for it.

`refutes` proves that the plant breaks `NoStartForIneligible` clause 1 at the raise of a notice to a
startable holder of an ineligible issue, and `control` that the model starts nothing there and
writes the notice on its issue with one alert.

Restated for the owner's answer of 2026-12-19
(dispatch://INFRA-3570/ask/fb707f6b-8ac2-4358-a1b5-74b32d43ce39, with LEGION's rulings of 00:49Z
and 00:52-00:59Z): a notice its recipient cannot take goes onto its issue page with one alert, so
`control` now expects that write and that alert from the model, where it expected a publish to the
controller. The plant and the witness are as before.
-/

namespace Notice.Faults.StartIneligible

open Notice Notice.Cases

/-- `canSend` with eligibility left out. -/
def canSendAny (s : State) (x : Notice) : Bool :=
  ((holderOf s x.target).state == .running || (holderOf s x.target).state == .startable) &&
    !(x.kind == .upgrade && x.target == .controller)

/-- `publish` under `canSendAny`, starting the target where its state is startable. -/
def publishAny (l : Limits) (s : State) (x : Notice) : Option Notice × List Effect :=
  if canSendAny s x then
    (some (bump x), sendTo l s (bump x) ++
      (if (holderOf s x.target).state == .startable then [.start x.id x.target] else []))
  else moveOn l s x

def rules : Rules :=
  { Rules.model with
    raise := publishAny
    settle := fun l s x =>
      if canSendAny s x && !decide (x.sent + l.bound x.target ≤ s.now) then (some x, [])
      else moveOn l s x }

def step : StepFn := rules.step

def before : State := after [ctlUp, role1 ⟨.startable, false⟩]
def raise : Event := .raise 1 r1 .plain 1

theorem refutes : ¬ NoStartForIneligible step := by
  intro h
  have := (h.1 l before raise 1 r1 (by decide)).1
  exact absurd this (by decide)

/--
info: 'Notice.Faults.StartIneligible.refutes' depends on axioms: [propext]
-/
#guard_msgs in #print axioms refutes

/-- The model starts nothing for the ineligible holder and writes the notice on its issue with one
alert; the plant delivers it and starts the holder. -/
theorem control : (Notice.step l before raise).2 = [.issue 1, .alert 1] ∧
    (step l before raise).2 = [.deliver 1 1 1 10, .start 1 r1] := by
  decide

/--
info: 'Notice.Faults.StartIneligible.control' does not depend on any axioms
-/
#guard_msgs in #print axioms control

end Notice.Faults.StartIneligible
