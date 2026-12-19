import Cores.Notice.Cases

/-!
# F10: after three copies, a notice whose forward failed finishes undelivered

Today: a receipt timeout or a failed forward re-holds the notice as a copy at most three times
(`noticeReholdDelays`, `notice_exceptions.go:53-65`); the report of the last copy is logged and the
notice is "not re-held again", finished undelivered (`notice_exceptions.go:549-562`).

The plant: a `failed` answer to the fourth publish (the first and its three copies) removes the
notice with no effect. It breaks `NoNoticeDropped` clause 1, where the model publishes it again
under the same keep, and its bound moves it onto its issue page with one alert. `refutes` proves
that the plant breaks clause 1 at the fourth `failed` answer, and `control` that the model meets
the same instance of it.

The witness's notice lost its `escalated` field with the controller stage (the owner's answer of
2026-12-19, dispatch://INFRA-3570/ask/fb707f6b-8ac2-4358-a1b5-74b32d43ce39); the plant, the witness
and the control are otherwise as before, since the model's republish does not move the notice.
-/

namespace Notice.Faults.F10CopiesSpent

open Notice Notice.Cases

def rules : Rules :=
  { Rules.model with
    result := fun l s x o => if o = .failed ∧ 3 < x.attempts then (none, []) else onResult l s x o }

def step : StepFn := rules.step

def before : State := after [ctlUp, role1 up, .raise 1 r1 .plain 0, .result 1 1 .failed 1,
  .result 1 2 .failed 2, .result 1 3 .failed 3]
def failed : Event := .result 1 4 .failed 4

/-- The notice `before` holds: published four times to role 1, its keep from 0, the fourth publish
awaiting its answer. -/
def waiting : Notice := ⟨1, r1, .plain, 0, 4, 0, true⟩

/-- Clause 1 fails for the plant at the fourth `failed` answer: it removes the held notice with no
session having taken it, and with no issue write and no alert. -/
theorem refutes : ¬ NoNoticeDropped step := by
  intro h
  exact absurd (h.1 l before failed 1 waiting (by decide) (by decide)) (by decide)

/--
info: 'Notice.Faults.F10CopiesSpent.refutes' depends on axioms: [propext]
-/
#guard_msgs in #print axioms refutes

/-- The model meets the same instance of clause 1: it keeps the notice and publishes it a fifth
time. The plant removes it and writes nothing. -/
theorem control : find 1 before.notices = some waiting ∧
    (find 1 (Notice.step l before failed).1.notices = none →
      Ends waiting failed (Notice.step l before failed).2) ∧
    find 1 (Notice.step l before failed).1.notices ≠ none ∧
    (Notice.step l before failed).2 = [.deliver 1 1 5 6] ∧
    find 1 (step l before failed).1.notices = none ∧ (step l before failed).2 = [] := by
  decide

/--
info: 'Notice.Faults.F10CopiesSpent.control' depends on axioms: [propext]
-/
#guard_msgs in #print axioms control

end Notice.Faults.F10CopiesSpent
