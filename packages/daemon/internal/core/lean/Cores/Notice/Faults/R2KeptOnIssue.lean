import Cores.Notice.Cases

/-!
# R2: a kept role message ends after its hour on the issue or in a log line, and the controller is
not told

Today: a kept role message (a hook prompt, a phase end) that no holder took within its hour ends
undelivered with a message on the issue or a log line (`kept_role_message.go:16-23`, `:49-58`,
`:96-115`; `outbox.go:1272-1276`). Design row 22 says such a message "goes to the controller".

The plant: a notice at its recipient whose keep ended is written on its issue and removed, whatever
its kind. It breaks `NoNoticeDropped` clause 1: a plain notice leaves the core with no outage write
and no session having taken it, where the model sends it to the controller. `refutes` proves that
the plant breaks clause 1 at the tick that ends the recipient's bound (the keep plus Envoy's expiry
lag, past the keep the plant reads), and `control` that the model meets the same instance of it.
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
def waiting : Notice := ⟨1, r1, .plain, 0, 1, false, 0, false⟩

/-- Clause 1 fails for the plant at the tick that ends the recipient's bound: it removes the plain
notice with an issue write only, with no session having taken it and with no outage write. -/
theorem refutes : ¬ NoNoticeDropped step := by
  intro h
  exact absurd (h.1 l before hour 1 waiting (by decide) (by decide)) (by decide)

/--
info: 'Notice.Faults.R2KeptOnIssue.refutes' depends on axioms: [propext]
-/
#guard_msgs in #print axioms refutes

/-- The model meets the same instance of clause 1: it keeps the notice, sent on to the controller.
The plant removes it with an issue write only. -/
theorem control : find 1 before.notices = some waiting ∧
    (find 1 (Notice.step l before hour).1.notices = none →
      Ends waiting hour (Notice.step l before hour).2) ∧
    find 1 (Notice.step l before hour).1.notices ≠ none ∧
    (Notice.step l before hour).2 = [.escalate 1 2 10] ∧
    find 1 (step l before hour).1.notices = none ∧ (step l before hour).2 = [.issue 1] := by
  decide

/--
info: 'Notice.Faults.R2KeptOnIssue.control' depends on axioms: [propext]
-/
#guard_msgs in #print axioms control

end Notice.Faults.R2KeptOnIssue
