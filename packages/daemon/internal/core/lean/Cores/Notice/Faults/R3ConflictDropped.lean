import Cores.Notice.Cases

/-!
# R3: conflict notices and held messages: a failed or retired claim finishes them undelivered, and
no holder makes them wait with no bound

Today: a conflict notice or a held role message to a failed or retired claim finishes undelivered,
and one to a role no session holds waits with no bound (`merge_queue_removal.go:256-265`,
`:340-341`; `conflict_notice.go:49-52`). Prod: LINUX-1419 row 88338 made 21,295 attempts over about
14.8 days (`prod-triage.md:165`).

The plant: a notice to a role whose claim failed or retired is removed at its raise with no effect,
and one to a role with no holder waits there, unpublished, with no keep. The wait breaks
`NoticeReachesSomeone` clause 4 (the raise to a role with no holder moves it nowhere), and the drop
breaks `NoNoticeDropped` clause 2; the model writes both on their issue with one alert at once.
`refutes` and `refutes_drop` prove that the plant breaks each, and `control` and `control_drop` that
the model meets the same instances.

Restated for the owner's answer of 2026-12-19
(dispatch://INFRA-3570/ask/fb707f6b-8ac2-4358-a1b5-74b32d43ce39: "When Legion cannot start the agent
that a notice is for", the notice goes on its issue page, with LEGION's rulings of 00:49Z and
00:52-00:59Z): the model's move at the raise is now that write with its alert, where it was a
publish to the controller. So `control_drop` now has the model hold nothing after the raise and
meet clause 2 by `MovesOn`, where before it kept the notice, sent to the controller. The plants and
the witnesses are as before.
-/

namespace Notice.Faults.R3ConflictDropped

open Notice Notice.Cases

def rules : Rules :=
  { Rules.model with
    raise := fun l s x =>
      match x.target, (holderOf s x.target).state with
      | .role _, .notStartable => (none, [])
      | .role _, .none => (some x, [])
      | _, _ => publish l s x
    settle := fun l s x =>
      match x.target, (holderOf s x.target).state with
      | .role _, .none => (some x, [])
      | _, _ => settle l s x }

def step : StepFn := rules.step

def noHolder : State := after [ctlUp, role1 (held .none)]
def failedClaim : State := after [ctlUp, role1 (held .notStartable)]
def raise : Event := .raise 1 r1 .plain 1

/-- The wait half: clause 4 of `NoticeReachesSomeone` fails for the plant at the raise of a notice
to a role with no holder: the role cannot take the notice after the step, and the step moves it
nowhere. -/
theorem refutes : ¬ NoticeReachesSomeone step := by
  intro h
  exact absurd (h.2.2.2.1 l noHolder 1 r1 .plain 1 (by decide) (by decide)) (by decide)

/--
info: 'Notice.Faults.R3ConflictDropped.refutes' depends on axioms: [propext]
-/
#guard_msgs in #print axioms refutes

/-- The model meets the same instance of clause 4: the role cannot take the notice, and the step
writes it on its issue with one alert. The plant keeps it at the role and moves it nowhere. -/
theorem control : find 1 noHolder.notices = none ∧
    ¬ MayWait (Notice.step l noHolder raise).1 r1 .plain ∧
    MovesOn 1 (Notice.step l noHolder raise).2 ∧
    (Notice.step l noHolder raise).2 = [.issue 1, .alert 1] ∧
    ¬ MayWait (step l noHolder raise).1 r1 .plain ∧ ¬ MovesOn 1 (step l noHolder raise).2 ∧
    find 1 (step l noHolder raise).1.notices ≠ none := by
  decide

/--
info: 'Notice.Faults.R3ConflictDropped.control' depends on axioms: [propext]
-/
#guard_msgs in #print axioms control

/-- The drop half: clause 2 of `NoNoticeDropped` fails for the plant at the raise of a notice to a
role whose claim failed: nothing is held after the step, and the step writes nothing. -/
theorem refutes_drop : ¬ NoNoticeDropped step := by
  intro h
  exact absurd (h.2 l failedClaim 1 r1 .plain 1 (by decide)) (by decide)

/--
info: 'Notice.Faults.R3ConflictDropped.refutes_drop' depends on axioms: [propext]
-/
#guard_msgs in #print axioms refutes_drop

/-- The model meets the same instance of clause 2: it holds nothing after the raise either, but
writes the notice on its issue with one alert (`MovesOn`). The plant holds nothing and writes
nothing. -/
theorem control_drop : find 1 failedClaim.notices = none ∧
    find 1 (Notice.step l failedClaim raise).1.notices = none ∧
    MovesOn 1 (Notice.step l failedClaim raise).2 ∧
    (Notice.step l failedClaim raise).2 = [.issue 1, .alert 1] ∧
    find 1 (step l failedClaim raise).1.notices = none ∧ (step l failedClaim raise).2 = [] := by
  decide

/--
info: 'Notice.Faults.R3ConflictDropped.control_drop' depends on axioms: [propext]
-/
#guard_msgs in #print axioms control_drop

end Notice.Faults.R3ConflictDropped
