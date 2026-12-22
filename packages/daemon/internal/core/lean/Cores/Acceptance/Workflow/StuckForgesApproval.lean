import Cores.Workflow.Proofs
import Cores.Acceptance.Workflow.Transport

/-!
# Acceptance: a valid report at a stuck review round that forges the reviewer's approval is refused

doc.go rule 17 says the row "takes r's Claim, Commit, Verdict, Summary, Record, Version, Body, Session and FailedTasks";
a report never writes the row's review `Decision` (that is GitHub's review, read in by other facts), and a stuck round's
settle only marks a decision told or drops its Deferred (doc.go "The review round", settled by the reviewer's
completion). `StuckOutcome`, clause 19 of `ValidReportAdvances`, states that frame (`RowsMarked`, `StuckMarked`).

`broken` is `Workflow.step` except on one input: the reviewer's valid report at the undecided round of
`Witness.reviewing default` (stuck undecided, no plan attestation). It takes the report as the copy does and then writes
`approved` at the pull request's head into the reviewer's row. `refutes` shows `ValidReportAdvances` rejects it; it still
satisfies every C5 statement of the entry (`satisfies_c5`), so clause 19 is what rules it out. The same reviewer's next
report then finds an approved round and moves task `a` on to its retro, where the copy's step leaves it stuck at
reviewing (`forged_approval_moves_on`).
-/

namespace AccWf.StuckForgesApproval

open Workflow Workflow.Witness

def s0 : State := reviewing default
def e0 : Event := NewReport 200 reviewer

def forge (rows : List Row) : List Row :=
  rows.map (fun row => if row.role == Reviewer then { row with decision := approved } else row)

def broken (s : State) (e : Event) : State × List Effect :=
  if s = s0 ∧ e = e0 then ({ (step s e).1 with rows := forge (step s e).1.rows }, (step s e).2) else step s e

/-- The case is a valid, stuck reviewer's report on a plan that does not attest. -/
theorem case_facts : Valid s0 reviewer ∧ Stuck s0 200 reviewer ∧ s0.attests = false ∧
    (step s0 e0).1.applied ≠ s0.applied := by
  decide +kernel

theorem broken_other {s : State} {e : Event} (h : ¬ (s = s0 ∧ e = e0)) : broken s e = step s e := by
  simp only [broken, h, ↓reduceIte]

/-- The reviewer's row `broken` writes. -/
def forged : Row := (forge (step s0 e0).1.rows).getD 0 default

/-- The forged row is no row rule 17 left, and its decision is no stuck mark of the completed row's decision nor of the
decision of any row rule 17 left (since S3 a stuck round reads the row at its key again before it marks it, R4). -/
theorem forged_facts : forged ∈ forge (step s0 e0).1.rows ∧ forged ∉ takenRows s0 200 reviewer ∧
    ¬ StuckMarked (completedRow s0 200 reviewer).decision forged.decision ∧
    ∀ x ∈ takenRows s0 200 reviewer, ¬ StuckMarked x.decision forged.decision := by
  decide +kernel

theorem refutes : ¬ ValidReportAdvances broken := by
  intro h
  have hc := h.at s0 200 reviewer
  have hb : broken s0 (NewReport 200 reviewer) =
      ({ (step s0 e0).1 with rows := forge (step s0 e0).1.rows }, (step s0 e0).2) := by
    simp only [broken, e0, and_self, ↓reduceIte]
  unfold ValidReportAdvancesAt at hc
  rw [hb] at hc
  obtain ⟨-, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, c19, -⟩ := hc
  obtain ⟨-, -, -, -, -, L, rows, linked, hs, hrows, -⟩ :=
    (c19 case_facts.1 case_facts.2.1).1 case_facts.2.2.1 (by decide +kernel) (by decide +kernel)
  have hr : forge (step s0 e0).1.rows = rows := congrArg State.rows hs
  obtain ⟨hmem, hnot, hunmarked, hunmarkedTaken⟩ := forged_facts
  rcases hrows.1 forged (hr ▸ hmem) with h1 | ⟨x, hx, -, d, hd, hm⟩
  · exact hnot h1
  · have he : forged.decision = d := by rw [hd]
    rw [← he] at hm
    rcases hx with hx | rfl
    · exact hunmarkedTaken x hx hm
    · exact hunmarked hm

theorem satisfies_c5 : Transport.AllC5 broken := by
  refine Transport.c5_of_report_state broken (fun s e hk => broken_other fun h => hk (by rw [h.2]; rfl))
    (fun s e => ?_) (fun s e => ?_) (fun s e ha => broken_other fun h => ?_) (fun s e => ?_)
  · by_cases h : s = s0 ∧ e = e0
    · simp only [broken, h, and_self, ↓reduceIte]
    · rw [broken_other h]
  · by_cases h : s = s0 ∧ e = e0
    · simp only [broken, h, and_self, ↓reduceIte]
    · rw [broken_other h]
  · obtain ⟨rfl, rfl⟩ := h
    exact case_facts.2.2.2 ha
  · by_cases h : s = s0 ∧ e = e0
    · simp only [broken, h, and_self, ↓reduceIte]
    · rw [broken_other h]

/-- The forged approval moves task `a` on at the reviewer's next report; the copy keeps it at reviewing. -/
theorem forged_approval_moves_on :
    ((broken s0 e0).1.rows.map (·.decision.state)) = [DecisionApproved] ∧
    ((step s0 e0).1.rows.map (·.decision.state)) = [""] ∧
    ((step (broken s0 e0).1 (NewReport 300 { reviewer with key := "Reviewer-again" })).1.tasks.getD 0 default).«at» = 5 ∧
    ((step (step s0 e0).1 (NewReport 300 { reviewer with key := "Reviewer-again" })).1.tasks.getD 0 default).«at» = 4 := by
  decide +kernel

#print axioms case_facts
#print axioms forged_facts
#print axioms refutes
#print axioms satisfies_c5
#print axioms forged_approval_moves_on

end AccWf.StuckForgesApproval
