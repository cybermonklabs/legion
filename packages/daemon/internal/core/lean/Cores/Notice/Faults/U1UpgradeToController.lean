import Cores.Notice.Cases

/-!
# U1: a pod notice its owner architect cannot take goes to the controller

Today: a pod notice (`workspace-kept`, `workspace-taken`) whose owner architect will not hold its
role again goes to the controller as a `ControllerNotice` of class wake, and no Dispatch message and
no alert are written (`parked_decision.go:153-210`; `record/outbox_notice_kinds.go:344-374`;
`record/outbox.go:736-737`; callers `notice_exceptions.go:279`, `outbox.go:3025`,
`notice_exceptions.go:541`).

The plant: an upgrade notice its recipient cannot take goes on to the controller, published there
under a keep from now, where the controller takes it, as a plain notice did before the owner's
answer of 2026-12-19. It breaks `UpgradeNoticeNeverToController` clause 1: the raise of a pod notice
to an owner whose claim failed publishes it to the controller, where the model writes it on the
issue with one alert. `refutes` proves that the plant breaks clause 1 at this raise, and `control`
that the model meets the same instance of it.

Restated for the owner's answer (dispatch://INFRA-3570/ask/fb707f6b-8ac2-4358-a1b5-74b32d43ce39)
and LEGION's rulings of 00:49Z and 00:52-00:59Z. The plant was the model's `moveOn` with the upgrade
notice made plain, since a plain notice then went on to the controller. Every notice now moves onto
its issue page with one alert whatever its kind, so making it plain changes nothing; the plant now
sends the upgrade notice on to the controller itself, as today's `ControllerNotice` does, and as
the deleted `toController` did for a plain one: the notice's recipient becomes the controller, and
its keep starts now. `UpgradeNoticeNeverToController` lost its clauses 3 and 4; clause 1, which this
plant breaks, is unchanged.
-/

namespace Notice.Faults.U1UpgradeToController

open Notice Notice.Cases

/-- The plant's move: an upgrade notice not yet at the controller goes on to it, where the
controller takes it, published there with the keep from now and awaiting the answer; every other
move is the model's. -/
def moveOnToController (l : Limits) (s : State) (x : Notice) : Option Notice × List Effect :=
  if x.kind = .upgrade ∧ x.target ≠ .controller ∧ s.controller.takes = true then
    let y : Notice :=
      { x with to := .controller, attempts := x.attempts + 1, sent := s.now, awaiting := true }
    (some y, sendTo l s y)
  else moveOn l s x

def rules : Rules :=
  { Rules.model with
    raise := fun l s x => if canSend s x then publish l s x else moveOnToController l s x
    settle := fun l s x => if mustMove l s x then moveOnToController l s x else (some x, []) }

def step : StepFn := rules.step

def before : State := after [ctlUp, role1 (held .notStartable)]
def raise : Event := .raise 1 r1 .upgrade 1

/-- Clause 1 fails for the plant at the raise of a pod notice to an owner whose claim failed: the
step publishes the upgrade notice to the controller. -/
theorem refutes : ¬ UpgradeNoticeNeverToController step := by
  intro h
  exact absurd (h.1 l before raise 1 1 10 (by unfold Unique; decide) (by decide)) (by decide)

/--
info: 'Notice.Faults.U1UpgradeToController.refutes' depends on axioms: [propext]
-/
#guard_msgs in #print axioms refutes

/-- The model meets the same instance of clause 1: no effect of its step publishes the upgrade
notice to the controller, and the step writes it on the issue with one alert. The plant publishes
it to the controller. -/
theorem control : kindOf before raise 1 = some .upgrade ∧
    ¬ (∃ f ∈ (Notice.step l before raise).2, f.escalates 1 = true) ∧
    (Notice.step l before raise).2 = [.issue 1, .alert 1] ∧
    (step l before raise).2 = [.escalate 1 1 10] := by
  decide

/--
info: 'Notice.Faults.U1UpgradeToController.control' depends on axioms: [propext]
-/
#guard_msgs in #print axioms control

end Notice.Faults.U1UpgradeToController
