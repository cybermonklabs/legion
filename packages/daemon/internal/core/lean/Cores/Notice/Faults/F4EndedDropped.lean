import Cores.Notice.Cases

/-!
# F4: a notice to an architect whose claim ended, with nothing coming, finishes undelivered

Today: an architect whose claim failed, retired or is not supervised, with no start coming, finishes
the notice undelivered (`notice_exceptions.go:276-285`); only a spec decision (`parkDecision`,
`parked_decision.go:153-160`) and a disk notice (`tellControllerOfKeptPod`, `:180-184`) reach the
controller, and every other kind is told to nobody.

The plant: a notice to a role whose holder has no claim or a failed or retired one is removed with no
effect. It breaks `NoNoticeDropped` clause 2: the raise of a notice to an owner whose claim failed
leaves nothing held and writes nothing, where the model writes it on its issue with one alert.
Restated from "keeps it, sent to the controller": no agent carries a notice, the controller
included, and a notice whose recipient Legion cannot start goes on its issue page with one post in
#fleet-alerts, so the model ends it by `MovesOn` rather than holding it (the owner's answer of
2026-12-19, dispatch://INFRA-3570/ask/fb707f6b-8ac2-4358-a1b5-74b32d43ce39). `refutes` proves that
the plant breaks clause 2 at this raise, and `control` that the model meets the same instance of it.
-/

namespace Notice.Faults.F4EndedDropped

open Notice Notice.Cases

/-- An architect whose claim ended: failed, retired, or not supervised. -/
def ended (s : State) (x : Notice) : Bool :=
  match x.target with
  | .role _ => (holderOf s x.target).state == .none || (holderOf s x.target).state == .notStartable
  | .controller => false

def rules : Rules :=
  { Rules.model with
    raise := fun l s x => if ended s x then (none, []) else publish l s x
    settle := fun l s x => if ended s x then (none, []) else settle l s x }

def step : StepFn := rules.step

def before : State := after [ctlUp, role1 (held .notStartable)]
def raise : Event := .raise 1 r1 .plain 1

/-- Clause 2 fails for the plant at the raise of a notice to an owner whose claim failed: nothing is
held after the step, and the step writes nothing. -/
theorem refutes : ¬ NoNoticeDropped step := by
  intro h
  exact absurd (h.2 l before 1 r1 .plain 1 (by decide)) (by decide)

/--
info: 'Notice.Faults.F4EndedDropped.refutes' depends on axioms: [propext]
-/
#guard_msgs in #print axioms refutes

/-- The model meets the same instance of clause 2: it holds nothing after the raise, and writes the
notice on its issue with one alert. The plant holds nothing and writes nothing. -/
theorem control : find 1 before.notices = none ∧
    find 1 (Notice.step l before raise).1.notices = none ∧
    MovesOn 1 (Notice.step l before raise).2 ∧
    (Notice.step l before raise).2 = [.issue 1, .alert 1] ∧
    find 1 (step l before raise).1.notices = none ∧ (step l before raise).2 = [] := by
  decide

/--
info: 'Notice.Faults.F4EndedDropped.control' depends on axioms: [propext]
-/
#guard_msgs in #print axioms control

end Notice.Faults.F4EndedDropped
