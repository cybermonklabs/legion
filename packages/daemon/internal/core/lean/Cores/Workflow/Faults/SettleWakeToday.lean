import Cores.Workflow.Rows.SettleWake

/-!
# The planted faults of LEGION's rule (4): today's settlement wake, two half gates, and a start with no checks

- Today's wake (`todayWake`, wake.go:590) runs before the core: it reads the task's steps before the settlement
  applies and no start the core owes. Where a CI check fails at the head of a task standing at its
  implementation step, with its implementer's pod released, it starts the implementer's claim, which the core's
  `head_failed` then owes a start too: the claim is started twice (`refutes_today`).
- `beforeGated` skips the claims the core owes, but reads the steps as they stood before the settlement applied:
  where the task stands at its tester, it wakes the tester, whose run the core ended (`refutes_before_gated`).
- `effectsGate` reads the steps after the apply, but skips only the claims this apply's effects owe. A later
  settlement that raises nothing, while the implementer's start is still owed in the core's state, starts that
  claim a second time (`refutes_effects_gate`).
- `heldGate` also skips each claim a start held for its agent names (`State.agentWaiters`). Tasks `a` and `b`
  share the implementer; `a` runs its step, its pod released, and `b`'s start is held behind it. A green
  settlement of `a`'s pull request then wakes nobody, so `a`'s worker never hears its CI (`refutes_held_gate`).
- The copy's `head_failed` names no check: its one start's reason, "a CI check failed at head a1 of task a of
  LEG-7", holds no list of failing checks, so `CarriesRule` fails (`copy_fails_carrying`).
-/

namespace Workflow.Faults.SettleWakeToday

open Workflow Workflow.Rows Workflow.Rows.HeadFailed Workflow.Rows.SettleWake

/-- The rule's gate on the claims the core owes, over today's read. -/
def beforeGated : WakeFn := fun r core =>
  wakeOver r r.queued (fun c => (owedBy core).contains c) (readBefore r).1 (readBefore r).2

/-- The rule's read after the apply, gated only on the starts this apply's effects owe. -/
def effectsGate : WakeFn := fun r core =>
  wakeOver r r.queued (fun c => (owedClaims core.2).contains c) (readAfter r core.1).1 (readAfter r core.1).2

def implSettled : Read := settledAt "a1" [implStep]
def testSettled : Read := settledAt "a1" [testStep]

/-- Reachable: today's wake and the core each start the implementer's claim. -/
theorem today_starts_twice : startsOf implClaim (compose todayWake atImplementation 200 implSettled) = 2 := by
  decide

/-- info: 'Workflow.Faults.SettleWakeToday.today_starts_twice' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms today_starts_twice

/-- Reachable: with the gate over today's read, the wake wakes the tester, whose run the core ended. -/
theorem wakes_ended_tester :
    endedClaims (coreOf atTester 200 testSettled).2 = [testClaim] ∧
      (compose beforeGated atTester 200 testSettled).wakes =
        [{ claim := testClaim, role := Tester, task := "a", checks := ["lint"] }] := by
  decide

/-- info: 'Workflow.Faults.SettleWakeToday.wakes_ended_tester' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms wakes_ended_tester

/-- Reachable: after the first red settlement, a passing re-run raises nothing, and the gate over the apply's
effects wakes the implementer, whose start the core's state still owes. -/
theorem effects_gate_starts_owed :
    owedBy (coreOf returned 300 (passedAt [implStep])) = [implClaim] ∧
      (compose effectsGate returned 300 (passedAt [implStep])).wakes =
        [{ claim := implClaim, role := Implementer, task := "a", checks := [] }] := by
  decide

/-- info: 'Workflow.Faults.SettleWakeToday.effects_gate_starts_owed' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms effects_gate_starts_owed

theorem impl_premises :
    CIFailure atImplementation implSettled ∧ Agrees implSettled (coreOf atImplementation 200 implSettled).1 ∧
      returnClaim atImplementation implSettled = implClaim := by
  decide

/-- info: 'Workflow.Faults.SettleWakeToday.impl_premises' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms impl_premises

theorem refutes_today : ¬ Clauses todayWake := by
  intro h
  obtain ⟨hf, hag, hr⟩ := impl_premises
  have h1 := (h.2.2 atImplementation 200 implSettled atImplementation_contract hf hag).2.2.1
  rw [hr, today_starts_twice] at h1
  exact absurd h1 (by decide)

/-- info: 'Workflow.Faults.SettleWakeToday.refutes_today' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes_today

theorem refutes_before_gated : ¬ Clauses beforeGated := by
  intro h
  have hf : CIFailure atTester testSettled := by decide
  have hag : Agrees testSettled (coreOf atTester 200 testSettled).1 := by decide
  have h1 := (h.2.2 atTester 200 testSettled atTester_contract hf hag).2.2.2.1
  obtain ⟨hended, hwakes⟩ := wakes_ended_tester
  rw [hwakes] at h1
  exact h1 _ (List.mem_singleton_self _)
    (by show testClaim ∈ endedClaims (coreOf atTester 200 testSettled).2; rw [hended]; exact List.mem_singleton_self _)

/-- info: 'Workflow.Faults.SettleWakeToday.refutes_before_gated' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes_before_gated

theorem refutes_effects_gate : ¬ Clauses effectsGate := by
  intro h
  have h1 := (h.1 returned 300 (passedAt [implStep])).1
  obtain ⟨howed, hwakes⟩ := effects_gate_starts_owed
  rw [hwakes] at h1
  exact h1 _ (List.mem_singleton_self _)
    (by show implClaim ∈ owedBy (coreOf returned 300 (passedAt [implStep])); rw [howed]; exact List.mem_singleton_self _)

/-- info: 'Workflow.Faults.SettleWakeToday.refutes_effects_gate' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes_effects_gate

/-- The rule's gate, also skipping each claim a start held for its agent names. -/
def heldGate : WakeFn := fun r core =>
  wakeOver r r.queued (fun c => (owedBy core ++ core.1.agentWaiters.map (·.claim)).contains c)
    (readAfter r core.1).1 (readAfter r core.1).2

/-- Tasks `a` and `b` share the implementer: `a` runs its implementation step at head `a1`, its pod released;
`b` is due at its own. -/
def bothDue : State :=
  Fixtures.issue
    [{ (Fixtures.task "a" [Fixtures.implementer, Fixtures.tester] 1) with pullState := PullRequestOpen, pullHead := "a1" },
     Fixtures.task "b" [Fixtures.implementer, Fixtures.tester] 1]
    [Fixtures.run "a" 1 Implementer 1]

/-- The engine's start of `b` finds the agent busy with `a`, and hands it to the core (`await_agent`). -/
def held : State :=
  (step bothDue (NewAwaitAgent 250
    { (default : Owe) with claim := implClaim, role := Implementer, task := "b", place := 1, phase := Implementing })).1

/-- Reachable: `b`'s start is held, owing nothing in `State.owed`, and no agent-available fact releases it while
`a` runs; a green settlement of `a` changes nothing in the core; today's wake and the rule's wake bring `a`'s
implementer back, and the gate that skips held starts wakes nobody. -/
theorem held_gate_skips_running :
    held.agentWaiters.map (·.claim) = [implClaim] ∧ held.owed = [] ∧ agentWaitReady held 0 = false ∧
      coreOf held 300 (passedAt [implStep]) = (held, []) ∧
      readAfter (passedAt [implStep]) held = readBefore (passedAt [implStep]) ∧
      todayWake (passedAt [implStep]) (held, []) =
        [{ claim := implClaim, role := Implementer, task := "a", checks := [] }] ∧
      (compose ruleWake held 300 (passedAt [implStep])).wakes =
        [{ claim := implClaim, role := Implementer, task := "a", checks := [] }] ∧
      (compose heldGate held 300 (passedAt [implStep])).wakes = [] := by
  decide

/-- info: 'Workflow.Faults.SettleWakeToday.held_gate_skips_running' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms held_gate_skips_running

theorem refutes_held_gate : ¬ Clauses heldGate := by
  intro h
  obtain ⟨-, -, -, hcore, hsame, -, -, -⟩ := held_gate_skips_running
  have h1 := h.2.1 held 300 (passedAt [implStep]) hcore hsame
  exact absurd h1 (by decide)

/-- info: 'Workflow.Faults.SettleWakeToday.refutes_held_gate' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes_held_gate

/-- Reachable: the core's one start of the implementer's claim holds no list of failing checks. -/
theorem start_names_no_check :
    (coreOf atImplementation 200 implSettled).2.any
      (fun e => coreStart e && !infixB ("failing: " ++ ", ".intercalate ["lint"]).toList e.owe.reason.toList) = true := by
  decide

/-- info: 'Workflow.Faults.SettleWakeToday.start_names_no_check' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms start_names_no_check

theorem copy_fails_carrying : ¬ CarriesRule := by
  intro h
  obtain ⟨e, he, hb⟩ := List.any_eq_true.mp start_names_no_check
  simp only [Bool.and_eq_true, Bool.not_eq_true'] at hb
  have := (h atImplementation 200 implSettled atImplementation_contract impl_premises.1 e he hb.1).1 (by decide)
  rw [show implSettled.failing = ["lint"] from rfl, hb.2] at this
  exact absurd this (by decide)

/-- info: 'Workflow.Faults.SettleWakeToday.copy_fails_carrying' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms copy_fails_carrying

end Workflow.Faults.SettleWakeToday
