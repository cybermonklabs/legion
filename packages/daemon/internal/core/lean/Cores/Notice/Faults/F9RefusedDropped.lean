import Cores.Notice.Cases

/-!
# F9: the listener refuses the message itself: the row ends with one ERROR line

Today: a publish answered `notify.ErrMessageRefused` ends the row at that run with one ERROR line;
the code says "Nobody is told, and the line is what says the message is lost"
(`outbox.go:757-776`, `:1225-1228`, `:1299-1302`; `notice_exceptions.go:188-191`).

The plant: a `refused message` answer removes the notice with no effect. It breaks `NoNoticeDropped`
clause 1, where the model sends the notice to the controller at once. `refutes` proves that the
plant breaks clause 1 at this answer, and `control` that the model meets the same instance of it.
-/

namespace Notice.Faults.F9RefusedDropped

open Notice Notice.Cases

def rules : Rules :=
  { Rules.model with
    result := fun l s x o => if o = .refused .message then (none, []) else onResult l s x o }

def step : StepFn := rules.step

def before : State := after [ctlUp, role1 up, .raise 1 r1 .plain 0]
def refused : Event := .result 1 1 (.refused .message) 1

/-- The notice `before` holds: published once to role 1, at 0, awaiting the answer. -/
def waiting : Notice := ⟨1, r1, .plain, 0, 1, false, 0, true⟩

/-- Clause 1 fails for the plant at the `refused message` answer: it removes the held notice with no
session having taken it and with no outage write. -/
theorem refutes : ¬ NoNoticeDropped step := by
  intro h
  exact absurd (h.1 l before refused 1 waiting (by decide) (by decide)) (by decide)

/--
info: 'Notice.Faults.F9RefusedDropped.refutes' depends on axioms: [propext]
-/
#guard_msgs in #print axioms refutes

/-- The model meets the same instance of clause 1: it keeps the notice, sent on to the controller.
The plant removes it and writes nothing. -/
theorem control : find 1 before.notices = some waiting ∧
    (find 1 (Notice.step l before refused).1.notices = none →
      Ends waiting refused (Notice.step l before refused).2) ∧
    find 1 (Notice.step l before refused).1.notices ≠ none ∧
    (Notice.step l before refused).2 = [.escalate 1 2 10] ∧
    find 1 (step l before refused).1.notices = none ∧ (step l before refused).2 = [] := by
  decide

/--
info: 'Notice.Faults.F9RefusedDropped.control' depends on axioms: [propext]
-/
#guard_msgs in #print axioms control

end Notice.Faults.F9RefusedDropped
