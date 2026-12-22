import Cores.Acceptance.Workflow.Transport

/-!
# N2 (the other family's review, `infra-6532/review-core` a20f3642): the payload a hand-off keeps

`broken` is the reviewer's step, copied from `review-at-26e14f85/Cores/ReviewCoreAwaitPayload.lean`: the copy's
`step`, except that at `s0` with `e0` — the `AwaitAgent` that hands over task `a`'s implementer start, carrying the
report body "original" — it rewrites that body to "forged" in both the emitted `await_agent`'s owe and the held start
it keeps. The reviewer proved (`accepts`) that it satisfied `AwaitAgentHoldsStart` as it stood: the clause tied the
held start to the emitted owe, and the emitted owe to the start's task, place, role, claim and phase alone, so a
payload of the step's own passed.

CLOSED: the clause now says both are the event's own `AgentStart` (`handedStart`: the hand-off clears only Entry, Resent
and FromAgentWait, doc.go "Events", AwaitAgent), so the forged payload is refused (`refutes`). `control` is the
reviewer's own: on the same input the copy keeps "original" in the held start, `broken` keeps "forged", and the two
leave the same tasks and owed tasks.
-/

namespace AccWf.AwaitPayloadForged

open Workflow

def s0 : State := C5Witness.busyAt2

def e0 : Event :=
  NewAwaitAgent 300 { C5Witness.implStart with report := { (default : Handoff) with body := "original" } }

def poison (out : State × List Effect) : State × List Effect :=
  ({ out.1 with agentWaiters := out.1.agentWaiters.map fun w => { w with start.report.body := "forged" } },
   out.2.map fun f => if f.kind = EffectAwaitAgent then { f with owe.report.body := "forged" } else f)

def broken (s : State) (e : Event) : State × List Effect :=
  if s = s0 ∧ e = e0 then poison (step s e) else step s e

/-- The reviewer's control: on the same input the copy keeps the report the event handed over, `broken` keeps the
forged one, and the two leave the same tasks and owed tasks. -/
theorem control :
    (step s0 e0).1.agentWaiters.length = 1 ∧
    ((step s0 e0).1.agentWaiters.headD default).start.report.body = "original" ∧
    ((broken s0 e0).1.agentWaiters.headD default).start.report.body = "forged" ∧
    (broken s0 e0).1.owed = (step s0 e0).1.owed ∧
    (broken s0 e0).1.tasks = (step s0 e0).1.tasks := by
  decide +kernel

/-- CLOSED: the strengthened `AwaitAgentHoldsStart` refuses `broken`: the held start it keeps is not the event's. -/
theorem refutes : ¬ AwaitAgentHoldsStart broken := by
  intro h
  obtain ⟨-, -, -, -, -, g, -, f, -, w, hw, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, hstart, -⟩ :=
    h s0 e0 rfl (by unfold C5Frames.DistinctTasks; decide +kernel) (s0.tasks.getD 0 default) (by decide +kernel)
      (by decide +kernel) (by decide +kernel) (by decide +kernel)
      (by decide +kernel : (s0.tasks.getD 0 default).wait ≠ WaitJoin) (by decide +kernel)
      (by decide +kernel) (by decide +kernel) (by decide +kernel) (by decide +kernel)
      (by show ∀ w ∈ s0.agentWaiters, _; decide +kernel) (by decide +kernel)
  have hforged : ∀ x ∈ (broken s0 e0).1.agentWaiters, x.start ≠ handedStart e0.agentStart := by decide +kernel
  exact hforged w hw hstart

/-- info: 'AccWf.AwaitPayloadForged.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control
/-- info: 'AccWf.AwaitPayloadForged.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes

end AccWf.AwaitPayloadForged
