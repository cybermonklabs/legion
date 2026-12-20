import Cores.Workflow.C5Points

/-!
# W-D6 (the acceptance worker's review, `infra-6532/accept-core` e1dda6a7): an `AgentAvailable` that starts a held
start whose agent is still busy

The worker's `Cores/AcceptCore/Workflow/AwaitBusyStart.lean`, copied with its step. In `C5Witness.waiting` task `a`
holds its implementer start (episode 1) on agent `x`, which task `b`'s running step holds; at an `AgentAvailable` of
generation 3 the copy starts nothing. `busyStart` is `Workflow.step` except at that input, where it starts `a`'s start
as the copy does once `b` has passed (`C5Witness.freed`). The worker proved it satisfied `ValidReportAdvances` and
every statement of `Transport.AllC5` as they stood: `CloseOnlyAtOutcome` lets a start close at any agent-available
fact of the generation, and `agent_available` was a theorem of `Workflow.step` alone.

CLOSED: `AgentAvailableRule` (`C5Points.lean`) states `agent_available` over a step function and refuses `busyStart`
(`refutes`): in `waiting` the one held start is not ready, so the starting pass leaves the reconciled stepping as it
is, which emits nothing. `case_facts` is the worker's control. `fires` is the mutation's control: at that input
`busyStart` answers otherwise than the copy.
-/

namespace AccWf.AwaitBusyStartClosed

open Workflow

def s0 : State := C5Witness.waiting

def e0 : Event := NewAgentAvailable 300 3

/-- The copy's effects once agent `x` is free. -/
def effs : List Effect := (step C5Witness.freed e0).2

/-- The copy, but at `(s0, e0)` it starts `a`'s held start while `b` still runs under agent `x`. -/
def busyStart (s : State) (e : Event) : State × List Effect :=
  if s = s0 ∧ e = e0 then ((step C5Witness.freed e0).1, effs) else step s e

theorem at_point : busyStart s0 e0 = ((step C5Witness.freed e0).1, effs) := by
  simp only [busyStart, and_self, ↓reduceIte]

/-- The worker's control: `a`'s held start is not ready in `s0` (`b` runs under agent `x`), and the copy emits nothing
there; `busyStart` closes episode 1 `started` and owes `a`'s implementer. -/
theorem case_facts :
    s0.agentWaiters.map (·.episode) = [1] ∧ ¬ WaitReady s0 0 ∧ (step s0 e0) = (s0, []) ∧
    effs.map (·.kind) = [EffectClose, EffectOweTask, EffectOpen] ∧
    (effs.getD 0 default).close.episode = 1 ∧ (effs.getD 0 default).close.outcome = Core.Started := by
  decide +kernel

/-- The mutation fires where `refutes` reads it: at `(s0, e0)` the copy emits nothing, while `busyStart` emits the
start's `close`, `owe_task` and `Open`. -/
theorem fires : busyStart s0 e0 ≠ step s0 e0 := by
  rw [at_point]
  exact fun h => absurd (congrArg (·.2.length) h) (by decide +kernel)

/-- CLOSED: in `s0` the one held start is not ready, so the starting pass emits nothing; `busyStart` emits its
start. -/
theorem refutes : ¬ AgentAvailableRule busyStart := by
  intro h
  have h2 := (h s0 e0 rfl (by decide +kernel)).2 (by decide +kernel)
  have hl : (reconciled s0 e0.«at»).s.agentWaiters.length = 1 := by decide +kernel
  rw [hl, at_point] at h2
  unfold StartPass at h2
  have hnr : ¬ StartReady (reconciled s0 e0.«at»).s 0 := by decide +kernel
  have h0 := h2.2 fun hc => hnr hc.1
  unfold StartPass at h0
  have he := congrArg Stepping.effects h0
  dsimp only at he
  exact absurd he (by decide +kernel)

/-! ## The axioms check -/

/-- info: 'AccWf.AwaitBusyStartClosed.case_facts' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms case_facts
/-- info: 'AccWf.AwaitBusyStartClosed.fires' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms fires
/-- info: 'AccWf.AwaitBusyStartClosed.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes

end AccWf.AwaitBusyStartClosed
