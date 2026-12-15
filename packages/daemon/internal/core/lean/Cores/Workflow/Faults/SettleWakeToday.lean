import Cores.Workflow.Rows.SettleWake

/-!
# The planted faults of LEGION's rule (4): today's settlement wake, half rules, and a start with no checks

- Today's wake (`todayWake`, wake.go:590) reads the task's steps before the settlement applies and no start the
  core owes. Where a CI check fails at the head of a task standing at its implementation step, with its
  implementer's pod released, it starts the implementer's claim, which the core's `head_failed` owes a start
  too: the claim is started twice (`refutes_today`).
- `afterUngated` reads the steps after `head_failed`, as the rule does, but starts the claim the core owes:
  the same double start (`refutes_after_ungated`).
- `beforeGated` skips the claims the core owes, but reads the steps before the settlement applies: where the
  task stands at its tester, it wakes the tester, whose run the core ended (`refutes_before_gated`).
- The copy's `head_failed` names no check: its one start's reason, "a CI check failed at head a1 of task a of
  LEG-7", names no failing check, so `CarriesRule` fails (`copy_fails_carrying`).
-/

namespace Workflow.Faults.SettleWakeToday

open Workflow Workflow.Rows Workflow.Rows.HeadFailed Workflow.Rows.SettleWake

/-- The rule's read, without its gate on the core's owed starts. -/
def afterUngated : WakeFn := fun r s' _ => loopAfter r s'

/-- The rule's gate on the core's owed starts, over today's read. -/
def beforeGated : WakeFn := fun r _ owed => wakeOver r (fun c => owed.contains c) (readBefore r).1 (readBefore r).2

def implSettled : Read := settledAt "a1" [implStep]
def testSettled : Read := settledAt "a1" [testStep]

/-- Reachable: today's wake and the core each start the implementer's claim; so do the core and the rule's read
without its gate. -/
theorem starts_twice :
    startsOf implClaim (compose todayWake atImplementation 200 implSettled) = 2 ∧
      startsOf implClaim (compose afterUngated atImplementation 200 implSettled) = 2 := by
  decide

/-- Reachable: with the gate over today's read, the wake wakes the tester, whose run the core ended. -/
theorem wakes_ended_tester :
    endedClaims (coreOf atTester 200 testSettled).2 = [testClaim] ∧
      (compose beforeGated atTester 200 testSettled).wakes =
        [{ claim := testClaim, role := Tester, task := "a", checks := ["lint"] }] := by
  decide

theorem impl_premises :
    CIFailure atImplementation implSettled ∧ selects implSettled = true ∧
      Agrees implSettled (coreOf atImplementation 200 implSettled).1 ∧
      returnClaim atImplementation implSettled = implClaim := by
  decide

theorem refutes_today : ¬ Clauses todayWake := by
  intro h
  obtain ⟨hf, hsel, hag, hr⟩ := impl_premises
  have h1 := (h.2 atImplementation 200 implSettled atImplementation_contract hf hsel hag).2.2.1
  rw [hr, starts_twice.1] at h1
  exact absurd h1 (by decide)

/-- info: 'Workflow.Faults.SettleWakeToday.refutes_today' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes_today

theorem refutes_after_ungated : ¬ Clauses afterUngated := by
  intro h
  obtain ⟨hf, hsel, hag, hr⟩ := impl_premises
  have h1 := (h.2 atImplementation 200 implSettled atImplementation_contract hf hsel hag).2.2.1
  rw [hr, starts_twice.2] at h1
  exact absurd h1 (by decide)

/-- info: 'Workflow.Faults.SettleWakeToday.refutes_after_ungated' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes_after_ungated

theorem refutes_before_gated : ¬ Clauses beforeGated := by
  intro h
  have hf : CIFailure atTester testSettled := by decide
  have hag : Agrees testSettled (coreOf atTester 200 testSettled).1 := by decide
  have h1 := (h.2 atTester 200 testSettled atTester_contract hf (by decide) hag).2.2.2.1
  obtain ⟨hended, hwakes⟩ := wakes_ended_tester
  rw [hwakes] at h1
  exact h1 _ (List.mem_singleton_self _) (by show testClaim ∈ endedClaims (coreOf atTester 200 testSettled).2; rw [hended]; exact List.mem_singleton_self _)

/-- info: 'Workflow.Faults.SettleWakeToday.refutes_before_gated' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes_before_gated

/-- Reachable: the core's one start of the implementer's claim names no failing check. -/
theorem start_names_no_check :
    (coreOf atImplementation 200 implSettled).2.any
      (fun e => coreStart e && !infixB "lint".toList e.owe.reason.toList) = true := by
  decide

theorem copy_fails_carrying : ¬ CarriesRule := by
  intro h
  obtain ⟨e, he, hb⟩ := List.any_eq_true.mp start_names_no_check
  simp only [Bool.and_eq_true, Bool.not_eq_true'] at hb
  have := h atImplementation 200 implSettled atImplementation_contract impl_premises.1 e he hb.1 "lint" (by decide)
  rw [hb.2] at this
  exact absurd this (by decide)

/-- info: 'Workflow.Faults.SettleWakeToday.copy_fails_carrying' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms copy_fails_carrying

end Workflow.Faults.SettleWakeToday
