import Cores.Notice.Cases

/-!
# F11: an earlier listener's 200 ends the notice, and its unreadable failure report is dropped

Today: a listener of a release before the confirmed publish route answers the publish 200, so the
row finishes, and reports a failed forward afterwards on the exception lane; a report that cannot be
read is logged and dropped, and that lane has no redelivery (`notice_exceptions.go:107-111`,
`:84-91`). The notice then ends with no session having taken it.

The plant: Envoy's `held` answer (it took the message and no session took it yet) removes the notice
with no effect, leaving only a report that may never come. It breaks `NoNoticeDropped` clause 1,
where the model keeps the notice until a session takes it, or until its dead letter or its bound
moves it onto its issue page. `refutes` proves that the plant breaks clause 1 at this answer, and
`control` that the model meets the same instance of it.

The witness's notice lost its `escalated` field with the controller stage (the owner's answer of
2026-12-19, dispatch://INFRA-3570/ask/fb707f6b-8ac2-4358-a1b5-74b32d43ce39); the plant, the witness
and the control are otherwise as before, since the model holds the notice at this answer.
-/

namespace Notice.Faults.F11ListenerTook

open Notice Notice.Cases

def rules : Rules :=
  { Rules.model with
    result := fun l s x o => if o = .held then (none, []) else onResult l s x o }

def step : StepFn := rules.step

def before : State := after [ctlUp, role1 up, .raise 1 r1 .plain 0]
def took : Event := .result 1 1 .held 1

/-- The notice `before` holds: published once to role 1, at 0, awaiting the answer. -/
def waiting : Notice := ⟨1, r1, .plain, 0, 1, 0, true⟩

/-- Clause 1 fails for the plant at the `held` answer: it removes the held notice with no session
having taken it, and with no issue write and no alert. -/
theorem refutes : ¬ NoNoticeDropped step := by
  intro h
  exact absurd (h.1 l before took 1 waiting (by decide) (by decide)) (by decide)

/--
info: 'Notice.Faults.F11ListenerTook.refutes' depends on axioms: [propext]
-/
#guard_msgs in #print axioms refutes

/-- The model meets the same instance of clause 1: it keeps the notice at its recipient, its publish
answered. The plant removes it and writes nothing. -/
theorem control : find 1 before.notices = some waiting ∧
    (find 1 (Notice.step l before took).1.notices = none →
      Ends waiting took (Notice.step l before took).2) ∧
    find 1 (Notice.step l before took).1.notices = some { waiting with awaiting := false } ∧
    (Notice.step l before took).2 = [] ∧
    find 1 (step l before took).1.notices = none ∧ (step l before took).2 = [] := by
  decide

/--
info: 'Notice.Faults.F11ListenerTook.control' depends on axioms: [propext]
-/
#guard_msgs in #print axioms control

end Notice.Faults.F11ListenerTook
