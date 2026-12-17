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
`NoticeReachesSomeone` clause 3 (the raise to a role with no holder moves it nowhere), and the drop
breaks `NoNoticeDropped` clause 2; the model sends both to the controller at once.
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

example : ¬ MovesOn 1 r1 .plain (step l noHolder raise).2 ∧ ¬ MayWait (step l noHolder raise).1 r1 .plain ∧
    (Notice.step l noHolder raise).2 = [.escalate 1 1] := by decide

example : find 1 (step l failedClaim raise).1.notices = none ∧ (step l failedClaim raise).2 = [] ∧
    (Notice.step l failedClaim raise).2 = [.escalate 1 1] := by decide

end Notice.Faults.R3ConflictDropped
