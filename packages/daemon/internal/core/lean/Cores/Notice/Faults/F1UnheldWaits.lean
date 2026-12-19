import Cores.Notice.Cases

/-!
# F1: a notice to an owner that holds no role and has not ended waits with no cap

Today (daemon-cutover `8ddf85a2`): after a publish the listener answered 404, `noticeAnswered`
reads the owner's claim (`notice_exceptions.go:259`); a claim suspended by the controller, an
operator or admission, or a tree in the admission line, holds no role and "has not ended"
(`record/owning_architect.go:138-150`, `notice_routing.go:434-442`), so the row returns
`errNoticeWaits` (`notice_exceptions.go:287`) and retries on the outbox's backoff with no cap
(`outbox.go:1127-1129`, `fault/fault.go:85-87`). The controller is not told. Prod: BET-2512 row
1131457, 3,912 attempts from 2026-12-14T20:55:01Z to 2026-12-17T18:42:54Z
(`prod-triage.md:161-162`, `:180-205`).

The plant: a notice whose target's holder is suspended or not admitted waits there, unpublished and
with no keep. It breaks `NoticeReachesSomeone` clause 4: the raise of a notice to a suspended owner
leaves it held at that owner and moves it nowhere, where the model writes it on its issue with one
alert. Restated from "sends it to the controller": no agent carries a notice, the controller
included, and a notice whose recipient Legion cannot start goes on its issue page with one post in
#fleet-alerts (the owner's answer of 2026-12-19,
dispatch://INFRA-3570/ask/fb707f6b-8ac2-4358-a1b5-74b32d43ce39). `refutes` proves that the plant
breaks clause 4 at this raise, and `control` that the model meets the same instance of it.
-/

namespace Notice.Faults.F1UnheldWaits

open Notice Notice.Cases

/-- A holder with no role whose claim has not ended. -/
def unheld (h : Holder) : Bool := h.state == .suspended || h.state == .notAdmitted

def rules : Rules :=
  { Rules.model with
    raise := fun l s x => if unheld (holderOf s x.target) then (some x, []) else publish l s x
    settle := fun l s x => if unheld (holderOf s x.target) then (some x, []) else settle l s x }

def step : StepFn := rules.step

def before : State := after [ctlUp, role1 (held .suspended)]
def raise : Event := .raise 1 r1 .plain 1

/-- Clause 4 fails for the plant at the raise of a notice to a suspended owner: the owner cannot take
the notice after the step, and the step moves it nowhere. -/
theorem refutes : ¬ NoticeReachesSomeone step := by
  intro h
  exact absurd (h.2.2.2.1 l before 1 r1 .plain 1 (by decide) (by decide)) (by decide)

/--
info: 'Notice.Faults.F1UnheldWaits.refutes' depends on axioms: [propext]
-/
#guard_msgs in #print axioms refutes

/-- The model meets the same instance of clause 4: the owner cannot take the notice, and the step
writes it on its issue with one alert and holds it no more. The plant keeps it at the suspended
owner and writes nothing. -/
theorem control : find 1 before.notices = none ∧ ¬ MayWait (Notice.step l before raise).1 r1 .plain ∧
    MovesOn 1 (Notice.step l before raise).2 ∧
    (Notice.step l before raise).2 = [.issue 1, .alert 1] ∧
    find 1 (Notice.step l before raise).1.notices = none ∧
    ¬ MayWait (step l before raise).1 r1 .plain ∧ ¬ MovesOn 1 (step l before raise).2 ∧
    find 1 (step l before raise).1.notices ≠ none := by
  decide

/--
info: 'Notice.Faults.F1UnheldWaits.control' depends on axioms: [propext]
-/
#guard_msgs in #print axioms control

end Notice.Faults.F1UnheldWaits
