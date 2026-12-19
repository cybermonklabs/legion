import Cores.Notice.Cases

/-!
# R2: a kept role message ends after its hour on the issue or in a log line, with no alert

Today: a kept role message (a hook prompt, a phase end) that no holder took within its hour ends
undelivered with a message on the issue or a log line (`kept_role_message.go:16-23`, `:49-58`,
`:96-115`; `outbox.go:1272-1276`), and no alert is taken of it: "An executor that tells the issue
finishes its row ... with a message on the issue that carries why (finishRefused); one that tells
nobody logs it and ends its row" (`keptRoleMessageUndelivered`, `kept_role_message.go:49-53` at
`8da56c1b`, which names no alert). The owner's answer of 2026-12-19 says such a notice goes "On
the issue page, with one post in #fleet-alerts, as upgrade notices do"
(dispatch://INFRA-3570/ask/fb707f6b-8ac2-4358-a1b5-74b32d43ce39).

The plant: a notice at its recipient whose keep ended is written on its issue and removed, with no
alert, whatever its kind. It breaks `NoNoticeDropped` clause 1: the notice leaves the core with no
session having taken it, and with the issue write but not the alert that `MovesOn` asks, where the
model writes it on its issue with one alert. `refutes` proves that the plant breaks clause 1 at the
tick that ends the recipient's bound (the keep plus Envoy's expiry lag, past the keep the plant
reads), and `control` that the model meets the same instance of it.

Restated for the owner's answer and LEGION's rulings of 00:49Z and 00:52-00:59Z: until then design
row 22 sent such a message to the controller, the model kept the notice, sent on there, and the
plant broke clause 1 by its missing outage write. Now the model ends the notice too, by `MovesOn`,
and the plant breaks clause 1 by its missing alert: a person reading #fleet-alerts never hears of
the notice. The plant and the witness are as before; the witness's notice lost its `escalated`
field with the controller stage.
-/

namespace Notice.Faults.R2KeptOnIssue

open Notice Notice.Cases

def rules : Rules :=
  { Rules.model with
    settle := fun l s x =>
      if x.target ≠ .controller ∧ x.sent + l.keep ≤ s.now then (none, [.issue x.id]) else settle l s x }

def step : StepFn := rules.step

def before : State := after [ctlUp, role1 up, .raise 1 r1 .plain 0, .result 1 1 .held 1]
def hour : Event := .tick 15

/-- The notice `before` holds: published once to role 1, at 0, and that publish answered. -/
def waiting : Notice := ⟨1, r1, .plain, 0, 1, 0, false⟩

/-- Clause 1 fails for the plant at the tick that ends the recipient's bound: it removes the notice
with an issue write and no alert, with no session having taken it. -/
theorem refutes : ¬ NoNoticeDropped step := by
  intro h
  exact absurd (h.1 l before hour 1 waiting (by decide) (by decide)) (by decide)

/--
info: 'Notice.Faults.R2KeptOnIssue.refutes' depends on axioms: [propext]
-/
#guard_msgs in #print axioms refutes

/-- The model meets the same instance of clause 1: it removes the notice too, but writes it on its
issue with one alert, so `Ends` holds by `MovesOn`. The plant removes it with an issue write only. -/
theorem control : find 1 before.notices = some waiting ∧
    find 1 (Notice.step l before hour).1.notices = none ∧
    Ends waiting hour (Notice.step l before hour).2 ∧
    (Notice.step l before hour).2 = [.issue 1, .alert 1] ∧
    find 1 (step l before hour).1.notices = none ∧ (step l before hour).2 = [.issue 1] := by
  decide

/--
info: 'Notice.Faults.R2KeptOnIssue.control' depends on axioms: [propext]
-/
#guard_msgs in #print axioms control

end Notice.Faults.R2KeptOnIssue
