import Cores.Notice.Cases

/-!
# F10: after three copies, a notice whose forward failed finishes undelivered

Today: a receipt timeout or a failed forward re-holds the notice as a copy at most three times
(`noticeReholdDelays`, `notice_exceptions.go:53-65`); the report of the last copy is logged and the
notice is "not re-held again", finished undelivered (`notice_exceptions.go:549-562`).

The plant: a `failed` answer to the fourth publish (the first and its three copies) removes the
notice with no effect. It breaks `NoNoticeDropped` clause 1, where the model publishes it again
under the same keep, and the keep's end moves it on.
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

example : find 1 (step l before failed).1.notices = none ∧ (step l before failed).2 = [] ∧
    (Notice.step l before failed).2 = [.deliver 1 1 5] := by decide

end Notice.Faults.F10CopiesSpent
