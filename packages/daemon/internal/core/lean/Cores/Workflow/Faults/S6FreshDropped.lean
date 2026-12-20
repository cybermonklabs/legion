import Cores.Workflow.S6Cases

/-!
# S6FreshDropped: a fresh retry of a held start is dropped

`retry` here keeps a start held for a busy agent as it is, fresh or not: the shape today's hand-off takes, where a start
held already opens no second wait, so a later fresh-session retry of it is lost (LEGION's answer to Q5(c)). `fires` is
the plant on task `a` holding its start: a fresh retry changes nothing and the start stays plain. `control` is the copy:
it holds the start again fresh.
-/

namespace Workflow.Faults.S6FreshDropped

open Workflow Workflow.S6Cases

/-- The copy's retry, keeping a held start as it is. -/
def retry (s : State) (at_ : Core.Time) (r : Retry) : State × List Effect :=
  match retryJudge s at_ r with
  | .rehold _ _ _ => (s, [])
  | j => restartOut s at_ j

/-- The copy, but a retry of a held start keeps it as it is. -/
def step (s : State) (e : Event) : State × List Effect :=
  if e.kind == EventRetry then retry s e.«at» e.retry else Workflow.step s e

/-- The plant answers a fresh retry of a held start with nothing, and the start it holds is not fresh. -/
theorem fires :
    step heldA (NewRetry 200 { implementerRetry with fresh := true }) = (heldA, []) ∧
    heldA.agentWaiters.map (·.start.fresh) = [false] := by
  decide +kernel

/-- The control: the copy holds the start again fresh. -/
theorem control :
    (Workflow.step heldA (NewRetry 200 { implementerRetry with fresh := true })).1.agentWaiters.map (·.start.fresh) =
      [true] := by
  decide +kernel

/-- CLOSED: `FreshRetryReachesStart` (G3) refuses the plant. -/
theorem refutes : ¬ FreshRetryReachesStart step := by
  intro h
  have hk := h heldA 200 { implementerRetry with fresh := true } rfl (by decide +kernel)
  revert hk
  decide +kernel

/-- info: 'Workflow.Faults.S6FreshDropped.fires' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms fires
/-- info: 'Workflow.Faults.S6FreshDropped.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control
/-- info: 'Workflow.Faults.S6FreshDropped.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes

end Workflow.Faults.S6FreshDropped
