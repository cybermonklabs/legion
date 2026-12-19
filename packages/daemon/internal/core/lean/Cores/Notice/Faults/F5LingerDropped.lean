import Cores.Notice.Cases

/-!
# F5: a notice to an architect that stopped with its finished tree finishes undelivered

Today: an architect that stopped with its finished (lingering) tree finishes the notice as F4 does,
before the publish and before a re-hold (`outbox.go:3020-3031`, `notice_exceptions.go:531-547`,
`stoppedWithTree`, `notice_routing.go:493-501`).

The plant: a notice the core holds for a role whose issue stopped being eligible (its tree finished)
is removed with no effect. It breaks `NoNoticeDropped` clause 1: the holder event that says the
recipient's issue left the workflow removes the notice and writes nothing, where the model removes
it and writes it on its issue with one alert, which `Ends` allows. Restated from "sends it to the
controller and keeps it": no agent carries a notice, the controller included, so a notice whose
recipient no longer takes it goes onto its issue page (the owner's answer of 2026-12-19,
dispatch://INFRA-3570/ask/fb707f6b-8ac2-4358-a1b5-74b32d43ce39). `refutes` proves that the plant
breaks clause 1 at this event, and `control` that the model meets the same instance of it.
-/

namespace Notice.Faults.F5LingerDropped

open Notice Notice.Cases

def lingering (s : State) (x : Notice) : Bool :=
  match x.target with
  | .role _ => !(holderOf s x.target).eligible
  | .controller => false

def rules : Rules :=
  { Rules.model with
    raise := fun l s x => if lingering s x then (none, []) else publish l s x
    settle := fun l s x => if lingering s x then (none, []) else settle l s x }

def step : StepFn := rules.step

def before : State := after [ctlUp, role1 up, .raise 1 r1 .plain 0, .result 1 1 .held 1]
def treeDone : Event := .holder r1 ⟨.running, false⟩ 2

/-- The notice `before` holds: published once to role 1, at 0, and that publish answered. -/
def waiting : Notice := ⟨1, r1, .plain, 0, 1, 0, false⟩

/-- Clause 1 fails for the plant at the holder event: it removes the held notice with no session
having taken it, and writes it neither on its issue nor to an alert. -/
theorem refutes : ¬ NoNoticeDropped step := by
  intro h
  exact absurd (h.1 l before treeDone 1 waiting (by decide) (by decide)) (by decide)

/--
info: 'Notice.Faults.F5LingerDropped.refutes' depends on axioms: [propext]
-/
#guard_msgs in #print axioms refutes

/-- The model meets the same instance of clause 1: it removes the notice and writes it on its issue
with one alert, so the notice ends as `Ends` allows. The plant removes it and writes nothing. -/
theorem control : find 1 before.notices = some waiting ∧
    find 1 (Notice.step l before treeDone).1.notices = none ∧
    Ends waiting treeDone (Notice.step l before treeDone).2 ∧
    (Notice.step l before treeDone).2 = [.issue 1, .alert 1] ∧
    find 1 (step l before treeDone).1.notices = none ∧ (step l before treeDone).2 = [] := by
  decide

/--
info: 'Notice.Faults.F5LingerDropped.control' depends on axioms: [propext]
-/
#guard_msgs in #print axioms control

end Notice.Faults.F5LingerDropped
