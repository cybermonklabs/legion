import Cores.Notice.Cases

/-!
# F11: an earlier listener's 200 ends the notice, and its unreadable failure report is dropped

Today: a listener of a release before the confirmed publish route answers the publish 200, so the
row finishes, and reports a failed forward afterwards on the exception lane; a report that cannot be
read is logged and dropped, and that lane has no redelivery (`notice_exceptions.go:107-111`,
`:84-91`). The notice then ends with no session having taken it.

The plant: Envoy's `held` answer (it took the message and no session took it yet) removes the notice
with no effect, leaving only a report that may never come. It breaks `NoNoticeDropped` clause 1,
where the model keeps the notice until a session takes it or its keep ends.
-/

namespace Notice.Faults.F11ListenerTook

open Notice Notice.Cases

def rules : Rules :=
  { Rules.model with
    result := fun l s x o => if o = .held then (none, []) else onResult l s x o }

def step : StepFn := rules.step

def before : State := after [ctlUp, role1 up, .raise 1 r1 .plain 0]
def took : Event := .result 1 1 .held 1

example : find 1 (step l before took).1.notices = none ∧ (step l before took).2 = [] ∧
    find 1 (Notice.step l before took).1.notices ≠ none := by decide

end Notice.Faults.F11ListenerTook
