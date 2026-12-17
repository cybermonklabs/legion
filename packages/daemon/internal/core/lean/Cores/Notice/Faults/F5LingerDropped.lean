import Cores.Notice.Cases

/-!
# F5: a notice to an architect that stopped with its finished tree finishes undelivered

Today: an architect that stopped with its finished (lingering) tree finishes the notice as F4 does,
before the publish and before a re-hold (`outbox.go:3020-3031`, `notice_exceptions.go:531-547`,
`stoppedWithTree`, `notice_routing.go:493-501`).

The plant: a notice the core holds for a role whose issue stopped being eligible (its tree finished)
is removed with no effect. It breaks `NoNoticeDropped` clause 1: the holder event that says the
recipient's issue left the workflow removes the notice and writes nothing, where the model sends it
to the controller and keeps it.
-/

namespace Notice.Faults.F5LingerDropped

open Notice Notice.Cases

def lingering (s : State) (x : Notice) : Bool :=
  match x.target with
  | .role _ => !(holderOf s x.target).eligible
  | .controller => false

def rules : Rules :=
  { Rules.model with
    raise := fun l s x => if lingering s x then (none, []) else publish l s x
    settle := fun l s x => if lingering s x then (none, []) else settle l s x }

def step : StepFn := rules.step

def before : State := after [ctlUp, role1 up, .raise 1 r1 .plain 0]
def treeDone : Event := .holder r1 ⟨.running, false⟩ 1

example : find 1 before.notices ≠ none ∧ find 1 (step l before treeDone).1.notices = none ∧
    (step l before treeDone).2 = [] ∧ (Notice.step l before treeDone).2 = [.escalate 1 2] := by
  decide

end Notice.Faults.F5LingerDropped
