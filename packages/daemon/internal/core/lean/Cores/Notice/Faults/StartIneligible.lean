import Cores.Notice.Cases

/-!
# A start of a holder whose issue is not eligible

The plant reads the holder's state but ignores the issue's eligibility. A holder whose issue is in
backlog, unlabelled, under such an issue, or in a paused project still takes the notice, and is
started for it.

`refutes` proves that the plant breaks `NoStartForIneligible` clause 1 at the raise of a notice to a
startable holder of an ineligible issue, and `control` that the model starts nothing there and
writes the notice on its issue with one alert.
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

def before : State := after [ctlUp, role1 ⟨.startable, false, false⟩]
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
