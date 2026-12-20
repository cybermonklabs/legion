import Cores.Workflow.C5Starts
import Cores.Workflow.C5Points

/-!
# QueueReversed: a step that leaves the queue of held starts reversed

`step` here is the copy's `step` with one change: at a `Delivered` of an effect no owed task holds, in
`C5Witness.queued`, it leaves the held starts reversed. `queued` holds task `c`'s start (since 100) before task `a`'s
(since 200), both on agent `x`, which is free.

The fault keeps every held start as it was and touches no agent-available fact and no start work point, so the three
statements of a held start hold of it: `HeldStartsKept` (`kept`), `StartPointRule` (`start_point`) and
`AgentAvailableRule` (`agent_available`). It changes which start begins first: after it, an agent-available fact starts
`a`, where after the copy's step it starts `c` (`fires`). `refutes` shows that `WaitersKeepOrder` (`C5Queue.lean`,
`doc.go:108-109`) does not hold of it; the copy keeps the queue in order at that input (`unchanged`).
-/

namespace Workflow.Faults.QueueReversed

open C5Witness

/-- A `Delivered` of an effect no owed task holds. -/
def delivered : Event := NewDelivered 300 99

def step (s : State) (e : Event) : State × List Effect :=
  if s = queued ∧ e = delivered then
    ({ (Workflow.step s e).1 with agentWaiters := (Workflow.step s e).1.agentWaiters.reverse }, (Workflow.step s e).2)
  else Workflow.step s e

theorem at_input : step queued delivered =
    ({ (Workflow.step queued delivered).1 with agentWaiters := (Workflow.step queued delivered).1.agentWaiters.reverse },
      (Workflow.step queued delivered).2) := by
  simp only [step, and_self, ↓reduceIte]

theorem other {s : State} {e : Event} (h : e.kind ≠ EventDelivered) : step s e = Workflow.step s e := by
  have hn : ¬ (s = queued ∧ e = delivered) := fun hc => h (by rw [hc.2]; rfl)
  simp only [step, hn, ↓reduceIte]

/-- The control: the copy is given `queued` in order, and leaves its held starts in order at `delivered`. -/
theorem unchanged :
    WaitersOrdered queued.agentWaiters ∧ WaitersOrdered (Workflow.step queued delivered).1.agentWaiters := by
  decide +kernel

/-- The fault fires at its input: the copy leaves `c` before `a`, and the next agent-available fact starts `c`; the
fault leaves `a` before `c`, and the same fact starts `a`. -/
theorem fires :
    (Workflow.step queued delivered).1.agentWaiters.map (·.task) = ["c", "a"] ∧
    (step queued delivered).1.agentWaiters.map (·.task) = ["a", "c"] ∧
    (((Workflow.step (Workflow.step queued delivered).1 agentFree).2.filter (·.kind == EffectOweTask)).map
      (·.owe.task)) = ["c"] ∧
    (((Workflow.step (step queued delivered).1 agentFree).2.filter (·.kind == EffectOweTask)).map
      (·.owe.task)) = ["a"] := by
  rw [at_input]
  decide +kernel

theorem refutes : ¬ WaitersKeepOrder step := by
  intro h
  have h1 := h queued delivered unchanged.1
  rw [at_input] at h1
  revert h1
  decide +kernel

/-- The fault keeps every held start as it was. -/
theorem kept : HeldStartsKept step := by
  intro s e hmint hfresh w hw hep hm
  by_cases h : s = queued ∧ e = delivered
  · obtain ⟨rfl, rfl⟩ := h
    rw [at_input] at hm hfresh ⊢
    exact held_starts_kept _ _ hmint hfresh w hw hep (fun x hx => hm x (List.mem_reverse.mpr hx))
  · simp only [step, h, ↓reduceIte] at hm hfresh ⊢
    exact held_starts_kept s e hmint hfresh w hw hep hm

theorem start_point : StartPointRule step := by
  intro s e hk hp
  rw [other (by rw [hk]; decide)]
  exact start_point_rule s e hk hp

theorem agent_available : AgentAvailableRule step := by
  intro s e hk hg
  rw [other (by rw [hk]; decide)]
  exact agent_available_rule s e hk hg

/-- info: 'Workflow.Faults.QueueReversed.unchanged' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms unchanged
/-- info: 'Workflow.Faults.QueueReversed.fires' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms fires
/-- info: 'Workflow.Faults.QueueReversed.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes
/-- info: 'Workflow.Faults.QueueReversed.kept' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms kept
/-- info: 'Workflow.Faults.QueueReversed.start_point' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms start_point
/--
info: 'Workflow.Faults.QueueReversed.agent_available' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms agent_available

end Workflow.Faults.QueueReversed
