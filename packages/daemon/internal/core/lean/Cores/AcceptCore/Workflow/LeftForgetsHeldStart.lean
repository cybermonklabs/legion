import Cores.Workflow.Proofs
import Cores.Acceptance.Workflow.Transport

/-!
# Acceptance at 4426a10b6bae: a report that left its phase may forget another task's held start

doc.go:109-110: "The runner keeps a core-owned await_agent until its Close or Moot ... so withdrawal cannot orphan the
wait." doc.go rule 17 (lines 523-526): a report that is not current writes its row and its run's step record, "nothing
moves". W1's fix pinned the agent waits of a stuck, a still and an entering report (`StuckOutcome`, `Stays`,
`EntryOutput`), but `LeftOutcome` (`Proofs.lean:1050-1052`), the outcome of clauses 18 and 26 for a taken report that is
not current and is no merger's completion, names only `applied`, `movedAt`, `tasks`, `runs`, `rows`, `owed`,
`mergerOwed`, `receipts` and the effects. `agentWaiters` (and every other field) is free. (`MergerOutcome`,
`Proofs.lean:1040-1046`, has the same frame; not planted here.)

`broken` is `Workflow.step` with one change: on `Witness.busyHeld` (reachable: `busyReview` after its tester's pass;
task `a` waits at reviewing for its reviewer, whom task `b` holds, under a held start whose obligation is open), the
implementer's late report (taken, not current: it left implementing) is taken as the copy takes it, and then
`agentWaiters` is emptied, with no `moot`. `satisfies_report` proves the registered `ValidReportAdvances` holds of it,
and `satisfies_c5` every other step-function statement of the entry. `differs` shows the copy keeps the held start and
`broken` drops it; `start_lost` shows that once `b` is done, the copy starts `a`'s held start at its work point
(`close` started, then `owe_task`), while after `broken` the same work point does nothing: the open start obligation
can no longer be closed or mooted by this core.
-/

namespace AccCoreWf.LeftForgetsHeldStart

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

theorem satisfies_report : ValidReportAdvances broken := by
  intro s t r
  by_cases h : s = busyHeld ∧ NewReport t r = e0
  · obtain ⟨hs, he⟩ := h
    have ht : t = 300 := congrArg Event.at he
    have hr : r = r0 := congrArg Event.report he
    subst hs ht hr
    have hc := valid_report_advances busyHeld 300 r0
    have hb : broken busyHeld (NewReport 300 r0) =
        ({ (step busyHeld e0).1 with agentWaiters := [] }, (step busyHeld e0).2) := by
      simp only [broken, e0, and_self, ↓reduceIte]
    unfold ValidReportAdvancesAt at hc ⊢
    rw [hb]
    obtain ⟨c1, c2, c3, c4, c5, c6, c7, c8, c9, c10, c11, c12, c13, c14, c15, c16, c17, c18, c19, c20, c21, c22,
      c23, c24, c25, c26, c27, c28, c29, c30, c31, c32, c33, c34, c35, c36⟩ := hc
    refine ⟨?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_,
      ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_⟩
    all_goals first
      | exact fun h => absurd h (by decide +kernel)
      | exact fun _ h => absurd h (by decide +kernel)
      | exact fun _ _ h => absurd h (by decide +kernel)
      | exact fun _ _ _ h => absurd h (by decide +kernel)
      | skip
    -- clause 18, a report that left its phase; clause 23, the allocator; clause 26, its settle: none reads the waits
    · intro h1 h2 h3
      refine ⟨fun ha => ?_, fun ha => absurd ha (by decide)⟩
      exact (c18 h1 h2 h3).1 ha
    · exact c23
    · intro h1 h2 h3
      exact ⟨pre, pre_settles, (c18 h1 h2 h3).1 case_facts.2.2.2.1⟩
  · have heq : broken s (NewReport t r) = step s (NewReport t r) := broken_other h
    have hc := valid_report_advances s t r
    unfold ValidReportAdvancesAt at hc ⊢
    rw [heq]
    exact hc

theorem satisfies_c5 : AccWf.Transport.AllC5 broken := by
  refine AccWf.Transport.c5_of_report_state broken (fun s e hk => broken_other fun h => hk (by rw [h.2]; rfl))
    (fun s e => ?_) (fun s e => ?_) (fun s e ha => broken_other fun h => ?_)
  · by_cases h : s = busyHeld ∧ e = e0
    · simp only [broken, h, and_self, ↓reduceIte]
    · rw [broken_other h]
  · by_cases h : s = busyHeld ∧ e = e0
    · simp only [broken, h, and_self, ↓reduceIte]
    · rw [broken_other h]
  · obtain ⟨rfl, rfl⟩ := h
    exact case_facts.2.2.2.2.1 ha

/-- The copy keeps `a`'s held start; `broken` drops it and emits nothing more. -/
theorem differs :
    (step busyHeld e0).1.agentWaiters.map (·.task) = ["a"] ∧ (broken busyHeld e0).1.agentWaiters = [] ∧
    (broken busyHeld e0).2 = (step busyHeld e0).2 := by
  decide +kernel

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

/-- info: 'AccCoreWf.LeftForgetsHeldStart.case_facts' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms case_facts
/--
info: 'AccCoreWf.LeftForgetsHeldStart.satisfies_report' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms satisfies_report
/-- info: 'AccCoreWf.LeftForgetsHeldStart.satisfies_c5' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms satisfies_c5
/-- info: 'AccCoreWf.LeftForgetsHeldStart.differs' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms differs
/-- info: 'AccCoreWf.LeftForgetsHeldStart.start_lost' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms start_lost

end AccCoreWf.LeftForgetsHeldStart
