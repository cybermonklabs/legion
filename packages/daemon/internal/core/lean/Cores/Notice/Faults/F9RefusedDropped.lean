import Cores.Notice.Cases

/-!
# F9: the listener refuses the message itself: the row ends with one ERROR line

Today: a publish answered `notify.ErrMessageRefused` ends the row at that run with one ERROR line;
the code says "Nobody is told, and the line is what says the message is lost"
(`outbox.go:757-776`, `:1225-1228`, `:1299-1302`; `notice_exceptions.go:188-191`).

The plant: a `refused message` answer removes the notice with no effect. It breaks `NoNoticeDropped`
clause 1, where the model sends the notice to the controller at once.
-/

namespace Notice.Faults.F9RefusedDropped

open Notice Notice.Cases

def rules : Rules :=
  { Rules.model with
    result := fun l s x o => if o = .refused .message then (none, []) else onResult l s x o }

def step : StepFn := rules.step

def before : State := after [ctlUp, role1 up, .raise 1 r1 .plain 0]
def refused : Event := .result 1 1 (.refused .message) 1

example : find 1 (step l before refused).1.notices = none ∧ (step l before refused).2 = [] ∧
    (Notice.step l before refused).2 = [.escalate 1 2] := by decide

end Notice.Faults.F9RefusedDropped
