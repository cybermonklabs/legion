import Cores.Workflow.Proofs
import Cores.Acceptance.Workflow.Transport

/-!
# Acceptance (R1): a report that left its phase and forgets another task's held start is refused

doc.go "State", AgentWaiters: "The runner keeps a core-owned await_agent until its Close or Moot ... so withdrawal
cannot orphan the wait." doc.go rule 17: a report that is not current writes its row and its run's step record, "nothing
moves". `LeftOutcome` (clauses 18 and 26) states the whole output state as rule 17's taken state (`TakenState`), so
`agentWaiters` keeps its value; `MergerOutcome` states it as the taken state without that task's merger debt and with
its receipt kept. At 4426a10b6bae `LeftOutcome` named only `applied`, `movedAt`, `tasks`, `runs`, `rows`, `owed`, `mergerOwed`,
`receipts` and the effects, and this planted step met it.

`broken` is `Workflow.step` with one change: on `Witness.busyHeld` (reachable: `busyReview` after its tester's pass;
task `a` waits at reviewing for its reviewer, whom task `b` holds, under a held start whose obligation is open), the
implementer's late report (taken, not current: it left implementing) is taken as the copy takes it, and then
`agentWaiters` is emptied, with no `moot`. `refutes` shows the registered `ValidReportAdvances` rejects it, by clause
18. At 4426a10b6bae it satisfied every other step-function statement of the entry; the entry now also registers
C5Starts' `HeldStartsKept`, which rejects it as well (`held_starts_refutes`: the held start is gone, and nothing closes
or moots it). `differs` shows the copy keeps
the held start and `broken` drops it; `start_lost` shows that once `b` is done, the copy starts `a`'s held start at its
work point (`close` started, then `owe_task`), while after `broken` the same work point does nothing: the open start
obligation can no longer be closed or mooted by this core.
-/

namespace AccWf.LeftForgetsHeldStart

open Workflow Workflow.Witness

def r0 : Report := implementer
def e0 : Event := NewReport 300 r0

def broken (s : State) (e : Event) : State × List Effect :=
  if s = busyHeld ∧ e = e0 then ({ (step s e).1 with agentWaiters := [] }, (step s e).2) else step s e

/-- The case: the implementer's report on `busyHeld` is taken, not current and no merger's completion (clause 18's
case), on a plan that does not attest; it spends its key; `a`'s held start is the one wait and the copy keeps it;
the copy emits no moot. -/
theorem case_facts : Taken busyHeld r0 ∧ ¬ Current busyHeld r0 ∧ ¬ MergerCompletes busyHeld r0 ∧
    busyHeld.attests = false ∧ (step busyHeld e0).1.applied ≠ busyHeld.applied ∧ busyHeld.agentWaiters ≠ [] ∧
    (step busyHeld e0).1.agentWaiters = busyHeld.agentWaiters ∧
    (step busyHeld e0).2.all (·.kind != EffectMoot) = true := by
  decide +kernel

theorem broken_other {s : State} {e : Event} (h : ¬ (s = busyHeld ∧ e = e0)) : broken s e = step s e := by
  simp only [broken, h, ↓reduceIte]

/-- The settle of the planted output, as clause 26 asks: on a plan that does not attest, the settle changes nothing. -/
def pre : Stepping :=
  { s := { (step busyHeld e0).1 with agentWaiters := [] }, effects := (step busyHeld e0).2, «at» := 300 }

theorem pre_settles :
    ({ (step busyHeld e0).1 with agentWaiters := [] }, (step busyHeld e0).2) =
      ((settleAttestations pre).s, (settleAttestations pre).effects) := by
  decide +kernel

/-- Clause 18 rejects the planted answer: its state is rule 17's taken state, whose agent waits are `busyHeld`'s, and
the planted state has none. -/
theorem refutes : ¬ ValidReportAdvances broken := by
  intro h
  have hc := h.at busyHeld 300 r0
  have hb : broken busyHeld (NewReport 300 r0) =
      ({ (step busyHeld e0).1 with agentWaiters := [] }, (step busyHeld e0).2) := by
    simp only [broken, e0, and_self, ↓reduceIte]
  unfold ValidReportAdvancesAt at hc
  rw [hb] at hc
  obtain ⟨-, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, c18, -⟩ := hc
  have hplain :=
    (c18 case_facts.1 case_facts.2.1 case_facts.2.2.1).1 case_facts.2.2.2.1 (by decide +kernel) (by decide +kernel)
  obtain ⟨-, -, -, -, -, -, ⟨L, hs⟩, -⟩ := hplain.direct (by decide +kernel)
  have hw : [] = busyHeld.agentWaiters := congrArg State.agentWaiters hs
  exact case_facts.2.2.2.2.2.1 hw.symm

/-- The copy keeps `a`'s held start; `broken` drops it and emits nothing more. -/
theorem differs :
    (step busyHeld e0).1.agentWaiters.map (·.task) = ["a"] ∧ (broken busyHeld e0).1.agentWaiters = [] ∧
    (broken busyHeld e0).2 = (step busyHeld e0).2 := by
  decide +kernel

/-- C5Starts' `HeldStartsKept`, which the entry registered after 4426a10b6bae, rejects the planted step too: `a`'s held
start (episode above 0) is gone from the output, and none of the step's effects closes or moots it. -/
theorem held_starts_refutes : ¬ HeldStartsKept broken := by
  intro h
  have hw : busyHeld.agentWaiters.getD 0 default ∈ busyHeld.agentWaiters := by decide +kernel
  have hep : (busyHeld.agentWaiters.getD 0 default).episode ≠ 0 := by decide +kernel
  have hgone : ∀ x ∈ (broken busyHeld e0).1.agentWaiters,
      ¬ HeldAs (broken busyHeld e0).2 x (busyHeld.agentWaiters.getD 0 default) := by
    rw [differs.2.1]
    simp
  obtain ⟨f, hf, hend⟩ := h busyHeld e0 _ hw hep hgone
  rw [differs.2.2] at hf
  have hno : ∀ f ∈ (step busyHeld e0).2, ¬ EndsStart f busyHeld.issue (busyHeld.agentWaiters.getD 0 default) := by
    unfold EndsStart
    decide +kernel
  exact hno f hf hend

/-- `b` done, so `a`'s reviewer is free. -/
def finishB (s : State) : State := { s with tasks := s.tasks.set 1 { s.tasks.getD 1 default with state := TaskDone } }

/-- At `a`'s start's work point, after the copy's step the start closes `started` and `a`'s reviewer is owed; after
`broken`, nothing happens. -/
theorem start_lost :
    (step (finishB (step busyHeld e0).1) startPointA).2.any
      (fun f => f.kind == EffectClose && f.close.kind == "start" && f.close.outcome == Core.Started) = true ∧
    (step (finishB (step busyHeld e0).1) startPointA).2.any (fun f => f.kind == EffectOweTask) = true ∧
    step (finishB (broken busyHeld e0).1) startPointA = (finishB (broken busyHeld e0).1, []) := by
  decide +kernel

/-- The statement with its cases read from doc.go rejects it too. -/
theorem refutes_rule : ¬ ValidReportAdvancesRule broken := fun h => refutes ((validReportAdvancesRule_iff broken).1 h)

/-- info: 'AccWf.LeftForgetsHeldStart.case_facts' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms case_facts
/-- info: 'AccWf.LeftForgetsHeldStart.broken_other' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms broken_other
/-- info: 'AccWf.LeftForgetsHeldStart.pre_settles' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms pre_settles
/-- info: 'AccWf.LeftForgetsHeldStart.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes
/-- info: 'AccWf.LeftForgetsHeldStart.refutes_rule' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes_rule
/-- info: 'AccWf.LeftForgetsHeldStart.held_starts_refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms held_starts_refutes
/-- info: 'AccWf.LeftForgetsHeldStart.differs' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms differs
/-- info: 'AccWf.LeftForgetsHeldStart.start_lost' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms start_lost

end AccWf.LeftForgetsHeldStart
