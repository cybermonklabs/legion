import Cores.Notice.Cases

/-!
# R2: a kept role message ends after its hour on the issue or in a log line, and the controller is
not told

Today: a kept role message (a hook prompt, a phase end) that no holder took within its hour ends
undelivered with a message on the issue or a log line (`kept_role_message.go:16-23`, `:49-58`,
`:96-115`; `outbox.go:1272-1276`). Design row 22 says such a message "goes to the controller".

The plant: a notice at its recipient whose keep ended is written on its issue and removed, whatever
its kind. It breaks `NoNoticeDropped` clause 1: a plain notice leaves the core with no outage write
and no session having taken it, where the model sends it to the controller.
-/

namespace Notice.Faults.R2KeptOnIssue

open Notice Notice.Cases

def rules : Rules :=
  { Rules.model with
    settle := fun l s x =>
      if x.target ≠ .controller ∧ x.sent + l.keep ≤ s.now then (none, [.issue x.id]) else settle l s x }

def step : StepFn := rules.step

def before : State := after [ctlUp, role1 up, .raise 1 r1 .plain 0]
def hour : Event := .tick 10

example : find 1 (step l before hour).1.notices = none ∧ (step l before hour).2 = [.issue 1] ∧
    (Notice.step l before hour).2 = [.escalate 1 2] := by decide

end Notice.Faults.R2KeptOnIssue
