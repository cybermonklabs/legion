import Cores.Workflow.Proofs

/-!
# C7, ported: the earlier acceptance's `StuckReview.lean` case against today's `ValidReportAdvances`

The earlier acceptance showed that a valid reviewer's report at the undecided (stuck) round of
`Witness.reviewing default`, on a plan that does not attest, fell under no clause, so any answer satisfied the
statement. Clause 19 (`Valid → Stuck → StuckOutcome`, `Proofs.lean:7049-7051`, `3452-3455`) now covers it. Two
answers the old statement let through are rejected:

- `ignores`: the report is answered with nothing and its key is not spent (`TakenBase` fails);
- `moves`: the copy's answer, with task `a` moved on to its retro place (`RoundOn` fails: the tasks are not `s`'s but
  for the round of the report's task, INFRA-6532 spec R7 revised 2026-12-19, whatever that round is).
-/

namespace AccWf.C7Closed

open Workflow Workflow.Witness

def s0 : State := reviewing default
def e0 : Event := NewReport 200 reviewer

theorem case_facts : Valid s0 reviewer ∧ Stuck s0 200 reviewer ∧ s0.attests = false := by decide +kernel

def ignores (s : State) (e : Event) : State × List Effect := if s = s0 ∧ e = e0 then (s, []) else step s e

def moves (s : State) (e : Event) : State × List Effect :=
  if s = s0 ∧ e = e0 then
    ({ (step s e).1 with tasks := (step s e).1.tasks.map ({ · with «at» := 5 }) }, (step s e).2)
  else step s e

theorem ignores_closed : ¬ ValidReportAdvances ignores := by
  intro h
  obtain ⟨hv, hst, ha⟩ := case_facts
  have hc := ((h.at s0 200 reviewer).2.2.2.2.2.2.2.2.2.2.2.2.2.2.2.2.2.2.1 hv hst).1 ha (by decide +kernel)
    (by decide +kernel)
  have hb : ignores s0 (NewReport 200 reviewer) = (s0, []) := by simp only [ignores, e0, and_self, ↓reduceIte]
  have h1 := hc.1.1
  simp only [hb] at h1
  exact absurd h1 (by decide +kernel)

theorem moves_closed : ¬ ValidReportAdvances moves := by
  intro h
  obtain ⟨hv, hst, ha⟩ := case_facts
  have hc := ((h.at s0 200 reviewer).2.2.2.2.2.2.2.2.2.2.2.2.2.2.2.2.2.2.1 hv hst).1 ha (by decide +kernel)
    (by decide +kernel)
  have hb : moves s0 (NewReport 200 reviewer) =
      ({ (step s0 e0).1 with tasks := (step s0 e0).1.tasks.map ({ · with «at» := 5 }) }, (step s0 e0).2) := by
    simp only [moves, e0, and_self, ↓reduceIte]
  have h2 := hc.2.1
  simp only [hb] at h2
  unfold RoundOn at h2
  split at h2
  · obtain ⟨k, -, ht⟩ := h2
    have hN : NoTaskMoves s0.tasks (putTask s0.tasks (Case.index s0 reviewer)
        { s0.tasks.getD (Case.index s0 reviewer) default with round := k }) := noTaskMoves_round _ _ _
    rw [← ht] at hN
    unfold NoTaskMoves at hN
    exact absurd hN (by decide +kernel)
  · exact absurd h2 (by decide +kernel)

#print axioms case_facts
#print axioms ignores_closed
#print axioms moves_closed

end AccWf.C7Closed
