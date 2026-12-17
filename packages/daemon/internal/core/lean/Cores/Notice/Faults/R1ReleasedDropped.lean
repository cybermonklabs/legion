import Cores.Notice.Cases

/-!
# R1: a role message to a released pod with no wake coming finishes undelivered

Today: `roleMessage` finishes a row whose role's pod is released and owes it nothing: "finished
undelivered: its role's pod is released, and the message is not worth a wake" (`outbox.go:3208-3211`).
The owner of Legion answered on 2026-12-12: "Wake them"
(dispatch://INFRA-6532/ask/aef2a2b3-ddd2-49ef-8659-003076a0f121).

The plant: the raise of a notice to a role whose holder Legion can start holds nothing and writes
nothing. It breaks `NoNoticeDropped` clause 2, where the model delivers it and asks a start.
-/

namespace Notice.Faults.R1ReleasedDropped

open Notice Notice.Cases

def rules : Rules :=
  { Rules.model with
    raise := fun l s x =>
      match x.target with
      | .role _ => if (holderOf s x.target).startable then (none, []) else publish l s x
      | .controller => publish l s x }

def step : StepFn := rules.step

def before : State := after [ctlUp, role1 startable]
def raise : Event := .raise 1 r1 .plain 1

example : find 1 (step l before raise).1.notices = none ∧ (step l before raise).2 = [] ∧
    (Notice.step l before raise).2 = [.deliver 1 1 1, .start 1 r1] := by decide

end Notice.Faults.R1ReleasedDropped
