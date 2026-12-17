import Cores.Notice.Cases

/-!
# U1: a pod notice its owner architect cannot take goes to the controller

Today: a pod notice (`workspace-kept`, `workspace-taken`) whose owner architect will not hold its
role again goes to the controller as a `ControllerNotice` of class wake, and no Dispatch message and
no alert are written (`parked_decision.go:153-210`; `record/outbox_notice_kinds.go:344-374`;
`record/outbox.go:736-737`; callers `notice_exceptions.go:279`, `outbox.go:3025`,
`notice_exceptions.go:541`).

The plant: an upgrade notice moves on as a plain one, so the controller gets it. It breaks
`UpgradeNoticeNeverToController` clause 1: the raise of a pod notice to an owner whose claim failed
publishes it to the controller, where the model writes it on the issue with one alert.
-/

namespace Notice.Faults.U1UpgradeToController

open Notice Notice.Cases

/-- `moveOn` with an upgrade notice made a controller notice. -/
def moveOnAsPlain (l : Limits) (s : State) (x : Notice) : Option Notice × List Effect :=
  moveOn l s { x with kind := .plain }

def rules : Rules :=
  { Rules.model with
    raise := fun l s x => if canSend s x then publish l s x else moveOnAsPlain l s x
    settle := fun l s x => if mustMove l s x then moveOnAsPlain l s x else (some x, []) }

def step : StepFn := rules.step

def before : State := after [ctlUp, role1 (held .notStartable)]
def raise : Event := .raise 1 r1 .upgrade 1

example : (step l before raise).2 = [.escalate 1 1] ∧ kindOf before raise 1 = some .upgrade ∧
    (Notice.step l before raise).2 = [.issue 1, .alert 1] := by decide

end Notice.Faults.U1UpgradeToController
