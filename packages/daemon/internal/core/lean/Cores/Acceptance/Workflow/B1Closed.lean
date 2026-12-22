import Cores.Workflow.Proofs

/-!
# B1, ported: the earlier acceptance's `AttestingPass.lean` step against today's `ValidReportAdvances`

`broken` is the earlier acceptance's step (16c6d286, `Cores/Acceptance/AttestingPass.lean`) unchanged: `Workflow.step`
except on the tester's valid pass on the attesting plan `Witness.gated`, which it takes (key spent, `movedAt` the time)
and drops (tasks unchanged, nothing emitted). Its `satisfies_report` no longer holds: `closed` proves the registered
statement rejects it, by clause 22 (`GateHoldOutcome`, `Proofs.lean:4499-4506`): the held pass leaves the task waiting
for its attestation, and where the settle emits nothing the task is waiting or done.
-/

namespace AccWf.B1Closed

open Workflow Workflow.Witness

def broken (s : State) (e : Event) : State × List Effect :=
  if s = gated ∧ e = NewReport 200 (tester VerdictPass) then
    ({ s with applied := putApplied s.applied { key := e.report.key, report := e.report.body }, movedAt := e.at }, [])
  else step s e

theorem case_facts :
    Valid gated (tester VerdictPass) ∧ gated.attests = true ∧ ¬ LateReviewed gated (tester VerdictPass) ∧
    (Case.stands gated (tester VerdictPass) = Testing ∨ Case.stands gated (tester VerdictPass) = StepPhase) ∧
    (tester VerdictPass).verdict = VerdictPass ∧ GateHolds gated 200 (tester VerdictPass) ∧
    (broken gated (NewReport 200 (tester VerdictPass))).2 = [] ∧
    ¬ KeptFrom gated ((broken gated (NewReport 200 (tester VerdictPass))).1.tasks.getD
      (Case.index gated (tester VerdictPass)) default) (broken gated (NewReport 200 (tester VerdictPass))).1 := by
  decide +kernel

theorem closed : ¬ ValidReportAdvances broken := by
  intro h
  have h22 := (h.at gated 200 (tester VerdictPass) (by decide +kernel)).2.2.2.2.2.2.2.2.2.2.2.2.2.2.2.2.2.2.2.2.2.1
  obtain ⟨hv, ha, hnl, hT, hp, hg, he, hk⟩ := case_facts
  obtain ⟨st, -, -, -, -, -, -, -, m, hm, hK⟩ := h22 hv ha hnl hT hp hg
  rw [he] at hm
  have hm0 : m = [] := (List.append_eq_nil_iff.mp hm.symm).2
  exact hk (hK.resolve_left (by simp [hm0]))

#print axioms case_facts
#print axioms closed

end AccWf.B1Closed
