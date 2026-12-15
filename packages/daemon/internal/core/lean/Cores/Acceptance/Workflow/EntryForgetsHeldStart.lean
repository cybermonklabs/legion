import Cores.Workflow.Proofs
import Cores.Acceptance.Workflow.Transport

/-!
# Acceptance: an entry that forgets another task's held start is refused

doc.go:109-110: "The runner keeps a core-owned await_agent until its Close or Moot". An entry withdraws the held starts
of the task that enters, and only those; `EntryOutput`'s last conjunct states the output's agent waits as the entry's
own, the input's less that task's.

`s0`: task `a` waits at reviewing for its reviewer, whom task `b` holds, under a held start (`a`'s tester passed in
`busyReview2`), and `b`'s reviewer's row approves the pull request's head. `broken` is `Workflow.step` except on one
input: `b`'s reviewer's valid passing report, which moves `b` on and enters its testing step as the copy does, and then
empties `agentWaiters`, emitting no `moot`. `refutes` shows `ValidReportAdvances` rejects it from `EntryOutput`'s waits
conjunct alone; it still satisfies every C5 statement of the entry (`satisfies_c5`). After the copy's step `a`'s held
start starts at its work point (`close`, then `owe_task`); after `broken` the same work point does nothing
(`held_start_lost`).
-/

namespace AccWf.EntryForgetsHeldStart

open Workflow Workflow.Witness

def busyReview2 : State :=
  { at_ 3 with tasks := (at_ 3).tasks ++
      [{ (default : Task) with
          id := "b", «at» := 1, state := TaskRunning,
          line := [stepOf Reviewing Reviewer "v", stepOf Testing Tester "u"] }] }

def s0 : State :=
  { (step busyReview2 (NewReport 200 (tester VerdictPass))).1 with
    rows := (step busyReview2 (NewReport 200 (tester VerdictPass))).1.rows ++
      [{ (default : Row) with task := "b", place := 1, role := Reviewer, decision := approved }] }

def rb : Report := { reviewer with key := "Reviewer-b", task := "b" }
def e0 : Event := NewReport 300 rb

def broken (s : State) (e : Event) : State × List Effect :=
  if s = s0 ∧ e = e0 then ({ (step s e).1 with agentWaiters := [] }, (step s e).2) else step s e

/-- The case: `b`'s reviewer's report is valid and passes on a plan that does not attest, and spends its key; `a`'s
held start is the one wait, and the copy's step keeps it while `b` moves on to its testing step. -/
theorem case_facts : Valid s0 rb ∧ Passing s0 300 rb ∧ s0.attests = false ∧
    (step s0 e0).1.applied ≠ s0.applied ∧ s0.agentWaiters.map (·.task) = ["a"] ∧
    (step s0 e0).1.agentWaiters = s0.agentWaiters ∧ ((step s0 e0).1.tasks.getD 1 default).«at» = 2 ∧
    (step s0 e0).2.all (·.kind != EffectMoot) = true := by
  decide +kernel

theorem broken_other {s : State} {e : Event} (h : ¬ (s = s0 ∧ e = e0)) : broken s e = step s e := by
  simp only [broken, h, ↓reduceIte]

theorem refutes : ¬ ValidReportAdvances broken := by
  intro h
  have hc := h s0 300 rb
  have hb : broken s0 (NewReport 300 rb) = ({ (step s0 e0).1 with agentWaiters := [] }, (step s0 e0).2) := by
    simp only [broken, e0, and_self, ↓reduceIte]
  unfold ValidReportAdvancesAt at hc
  rw [hb] at hc
  obtain ⟨-, -, -, -, -, -, -, -, -, -, -, -, c13, -⟩ := hc
  obtain ⟨-, hA⟩ := (c13 case_facts.1 case_facts.2.1).1 case_facts.2.2.1
  unfold Advances AdvancesFrom EntersFrom Entry at hA
  dsimp only at hA
  have hE := (hA.2.2 (by decide +kernel) (by decide +kernel)).2.2.2.2.2.2
    (by decide +kernel) (by decide +kernel) (by decide +kernel) (by decide +kernel) (by decide +kernel)
    (by decide +kernel)
  exact absurd hE.2.2 (by decide +kernel)

theorem satisfies_c5 : Transport.AllC5 broken := by
  refine Transport.c5_of_report_state broken (fun s e hk => broken_other fun h => hk (by rw [h.2]; rfl))
    (fun s e => ?_) (fun s e => ?_) (fun s e ha => broken_other fun h => ?_)
  · by_cases h : s = s0 ∧ e = e0
    · simp only [broken, h, and_self, ↓reduceIte]
    · rw [broken_other h]
  · by_cases h : s = s0 ∧ e = e0
    · simp only [broken, h, and_self, ↓reduceIte]
    · rw [broken_other h]
  · obtain ⟨rfl, rfl⟩ := h
    exact case_facts.2.2.2.1 ha

/-- The work point of `a`'s held start, after `b`'s report. -/
def startPointA : Event := NewWorkPoint 400 "start" "L-7/a/4/reviewer/agent-wait" 1

/-- After the copy's step, `a`'s held start closes `started` and `a`'s reviewer is owed at its work point; after
`broken`, nothing happens there. -/
theorem held_start_lost :
    (step (step s0 e0).1 startPointA).2.any
      (fun f => f.kind == EffectClose && f.close.kind == "start" && f.close.outcome == Core.Started) = true ∧
    (step (step s0 e0).1 startPointA).2.any (fun f => f.kind == EffectOweTask) = true ∧
    step (broken s0 e0).1 startPointA = ((broken s0 e0).1, []) := by
  decide +kernel

#print axioms case_facts
#print axioms refutes
#print axioms satisfies_c5
#print axioms held_start_lost

end AccWf.EntryForgetsHeldStart
