import Cores.Workflow.Proofs
import Cores.Acceptance.Workflow.Transport

/-!
# Acceptance: a valid report that forgets another task's held start is refused

doc.go: a held start's wait ends only in a `close` (`started`) or a `moot`; "The runner keeps a core-owned await_agent
until its Close or Moot" (doc.go "State", AgentWaiters). `StuckOutcome` (clause 19), `Stays` and `EntryOutput` now state
the output's agent waits: the taken state's for a stuck or still report, the entry's own for an entry.

`Witness.busyHeld` is a reachable state (`busyReview` after its tester's pass): task `a` waits at reviewing for its
reviewer, whom task `b` holds, under a held start whose obligation is open. `broken` is `Workflow.step` except on one
input, `b`'s reviewer's valid report at its undecided round, which it takes as the copy does and then empties
`agentWaiters`, emitting no `moot`. `refutes` shows `ValidReportAdvances` rejects it; `rejected_c5` shows C5 rejects it
too, by `HeldStartsKept` (`C5Starts.lean`), one of the statements of `Transport.AllC5`. Once `b` is done and its
reviewer is free, the copy starts `a`'s held start at the start's work point (`close` started, then `owe_task`); after
`broken`, the same work point does nothing, so the open start obligation never closes (`held_start_lost`).
-/

namespace AccWf.StuckForgetsHeldStart

open Workflow Workflow.Witness

def rb : Report := { reviewer with key := "Reviewer-b", task := "b" }
def e0 : Event := NewReport 200 rb

def broken (s : State) (e : Event) : State × List Effect :=
  if s = busyHeld ∧ e = e0 then ({ (step s e).1 with agentWaiters := [] }, (step s e).2) else step s e

theorem case_facts : Valid busyHeld rb ∧ Stuck busyHeld 200 rb ∧ busyHeld.attests = false ∧
    (step busyHeld e0).1.applied ≠ busyHeld.applied ∧ busyHeld.agentWaiters ≠ [] ∧
    (step busyHeld e0).1.agentWaiters = busyHeld.agentWaiters ∧
    (step busyHeld e0).2.all (·.kind != EffectMoot) = true := by
  decide +kernel

theorem broken_other {s : State} {e : Event} (h : ¬ (s = busyHeld ∧ e = e0)) : broken s e = step s e := by
  simp only [broken, h, ↓reduceIte]

theorem refutes : ¬ ValidReportAdvances broken := by
  intro h
  have hc := h.at busyHeld 200 rb
  have hb : broken busyHeld (NewReport 200 rb) = ({ (step busyHeld e0).1 with agentWaiters := [] }, (step busyHeld e0).2) := by
    simp only [broken, e0, and_self, ↓reduceIte]
  unfold ValidReportAdvancesAt at hc
  rw [hb] at hc
  obtain ⟨-, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, c19, -⟩ := hc
  have hpre := (c19 case_facts.1 case_facts.2.1).1 case_facts.2.2.1 (by decide +kernel) (by decide +kernel)
  obtain ⟨-, -, -, -, -, L, rows, linked, hs, -⟩ := hpre.direct (by decide +kernel)
  have hw : [] = busyHeld.agentWaiters := congrArg State.agentWaiters hs
  exact case_facts.2.2.2.2.1 hw.symm

theorem rejected_c5 : ¬ Transport.AllC5 broken := by
  intro h
  obtain ⟨-, -, -, -, -, -, -, -, -, -, -, -, -, -, -, hkept, -, -⟩ := h
  exact not_heldStartsKept_of_empties (s := busyHeld) (e := e0) (by simp only [broken, and_self, ↓reduceIte])
    (by unfold EndsStart; decide +kernel) hkept

/-- `b` done, so `a`'s reviewer is free. -/
def freeB (s : State) : State := { s with tasks := s.tasks.set 1 { s.tasks.getD 1 default with state := TaskDone } }

/-- At `a`'s start's work point, after the copy's step the start closes `started` and `a`'s reviewer is owed; after
`broken`, nothing happens. -/
theorem held_start_lost :
    (step (freeB (step busyHeld e0).1) startPointA).2.any
      (fun f => f.kind == EffectClose && f.close.kind == "start" && f.close.outcome == Core.Started) = true ∧
    (step (freeB (step busyHeld e0).1) startPointA).2.any (fun f => f.kind == EffectOweTask) = true ∧
    step (freeB (broken busyHeld e0).1) startPointA = (freeB (broken busyHeld e0).1, []) := by
  decide +kernel

#print axioms case_facts
#print axioms refutes
#print axioms rejected_c5
#print axioms held_start_lost

end AccWf.StuckForgetsHeldStart
