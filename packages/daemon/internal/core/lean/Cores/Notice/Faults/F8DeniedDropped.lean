import Cores.Notice.Cases

/-!
# F8: the listener's NATS grant denies the forward: the notice finishes undelivered

Today: the publish answered `notify.ErrPublishDenied` finishes the row undelivered with one WARN line
(`notice_exceptions.go:248-252`).

The plant: a `refused denied` answer removes the notice with no effect. It breaks `NoNoticeDropped`
clause 1, where the model sends the notice to the controller at once.
-/

namespace Notice.Faults.F8DeniedDropped

open Notice Notice.Cases

def rules : Rules :=
  { Rules.model with
    result := fun l s x o => if o = .refused .denied then (none, []) else onResult l s x o }

def step : StepFn := rules.step

def before : State := after [ctlUp, role1 up, .raise 1 r1 .plain 0]
def refused : Event := .result 1 1 (.refused .denied) 1

example : find 1 (step l before refused).1.notices = none ∧ (step l before refused).2 = [] ∧
    (Notice.step l before refused).2 = [.escalate 1 2] := by decide

end Notice.Faults.F8DeniedDropped
