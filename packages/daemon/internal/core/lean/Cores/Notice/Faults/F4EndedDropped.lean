import Cores.Notice.Cases

/-!
# F4: a notice to an architect whose claim ended, with nothing coming, finishes undelivered

Today: an architect whose claim failed, retired or is not supervised, with no start coming, finishes
the notice undelivered (`notice_exceptions.go:276-285`); only a spec decision (`parkDecision`,
`parked_decision.go:153-160`) and a disk notice (`tellControllerOfKeptPod`, `:180-184`) reach the
controller, and every other kind is told to nobody.

The plant: a notice to a role whose holder has no claim or a failed or retired one is removed with no
effect. It breaks `NoNoticeDropped` clause 2: the raise of a notice to an owner whose claim failed
leaves nothing held and writes nothing, where the model sends it to the controller.
-/

namespace Notice.Faults.F4EndedDropped

open Notice Notice.Cases

/-- An architect whose claim ended: failed, retired, or not supervised. -/
def ended (s : State) (x : Notice) : Bool :=
  match x.target with
  | .role _ => (holderOf s x.target).state == .none || (holderOf s x.target).state == .notStartable
  | .controller => false

def rules : Rules :=
  { Rules.model with
    raise := fun l s x => if ended s x then (none, []) else publish l s x
    settle := fun l s x => if ended s x then (none, []) else settle l s x }

def step : StepFn := rules.step

def before : State := after [ctlUp, role1 (held .notStartable)]
def raise : Event := .raise 1 r1 .plain 1

example : find 1 (step l before raise).1.notices = none ∧ (step l before raise).2 = [] ∧
    (Notice.step l before raise).2 = [.escalate 1 1] := by decide

end Notice.Faults.F4EndedDropped
