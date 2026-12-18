import Cores.Notice.Cases

/-!
# R1: a role message to a released pod with no wake coming finishes undelivered

Today: `roleMessage` finishes a row whose role's pod is released and owes it nothing: "finished
undelivered: its role's pod is released, and the message is not worth a wake" (`outbox.go:3208-3211`).
The owner of Legion answered on 2026-12-12: "Wake them"
(dispatch://INFRA-6532/ask/aef2a2b3-ddd2-49ef-8659-003076a0f121).

The plant: the raise of a notice to a role whose holder Legion can start holds nothing and writes
nothing. It breaks `NoNoticeDropped` clause 2, where the model delivers it and asks a start.
`refutes` proves that the plant breaks clause 2 at this raise, and `control` that the model meets
the same instance of it.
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

/-- Clause 2 fails for the plant at the raise of a notice to a startable owner: nothing is held after
the step, and the step writes nothing. -/
theorem refutes : ¬ NoNoticeDropped step := by
  intro h
  exact absurd (h.2 l before 1 r1 .plain 1 (by decide)) (by decide)

/--
info: 'Notice.Faults.R1ReleasedDropped.refutes' depends on axioms: [propext]
-/
#guard_msgs in #print axioms refutes

/-- The model meets the same instance of clause 2: it keeps the notice, delivered with a start asked.
The plant holds nothing and writes nothing. -/
theorem control : find 1 before.notices = none ∧
    find 1 (Notice.step l before raise).1.notices ≠ none ∧
    (Notice.step l before raise).2 = [.deliver 1 1 1 10, .start 1 r1] ∧
    find 1 (step l before raise).1.notices = none ∧ (step l before raise).2 = [] := by
  decide

/--
info: 'Notice.Faults.R1ReleasedDropped.control' does not depend on any axioms
-/
#guard_msgs in #print axioms control

end Notice.Faults.R1ReleasedDropped
