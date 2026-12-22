import Cores.Workflow.ProgressReportStill

/-!
# A taken report, read as a chain of the functions it calls

A taken report's output is a stepping, settled (`settleAttestations`), that rule 17 reaches from the input: what it does
before a move (`C5Reach.Pre`: the row, the key, the closed owed tasks, the evidence, the merger's receipt, the tells),
then at most one move of the report's own task, then quiet effects and the round's wait on GitHub. Since S3 a move is
also the pass of a stale step that runs again at the merge (`rerunPassed`, where the report is a rerun's) and the return
out of the merge's reruns (`returnWork` after `clearReruns`), and the round settles once the completion cleared its
obligation (`clearRound`). `taken_keeps_of` proves any property of a stepping that each of these keeps holds of the
settled output; the moves and the wait are asked of it only where the report is of its task's current run and the task
runs at a step (`Moves`), the one case a taken report moves it (`report_still`).
-/

namespace Workflow.ProgressReport

open Workflow C5Reach

section

variable (K : Stepping → Prop) {s : State} {t : Core.Time} {r : Report}

/-- What rule 17 does before it moves a task keeps every property each of its writes keeps. -/
theorem Pre.keeps_of
    (hbase : ∀ row, K (takenWith s t r row))
    (hkeep : ∀ st ti kept, K st → K (keepAttestations st ti r kept))
    (hmerger : ∀ st entry, K st → K (mergerCompleted { st with s.mergerOwed := false } r entry))
    (hplain : ∀ st (f : Effect), K st → K (emit st f).2)
    (hrows : ∀ st rows, K st → K { st with s.rows := rows })
    (hlate : ∀ st ti entry c row, K st → K (tellLateReview st ti entry c row))
    (hpr : ∀ st T commit pr, K st → K (tellPullRequestAtAnotherHead st T commit pr))
    {st : Stepping} (h : Pre s t r st) : K st := by
  induction h with
  | base row h => subst h; exact hbase row
  | keep ti kept _ ih => exact hkeep _ ti kept ih
  | merger entry _ ih => exact hmerger _ entry ih
  | plain f _ _ ih => exact hplain _ f ih
  | rows rows _ ih => exact hrows _ rows ih
  | lateReview ti entry c row _ ih => exact hlate _ ti entry c row ih
  | pullRequest T commit pr _ ih => exact hpr _ T commit pr ih
  | ite _ _ iha ihb => split <;> assumption

/-- A taken report that moves no task keeps every property each of rule 17's writes keeps. -/
theorem Still.keeps_of (hpre : ∀ st, Pre s t r st → K st) (hplain : ∀ st (f : Effect), K st → K (emit st f).2)
    {st : Stepping} (h : Still s t r st) : K st := by
  induction h with
  | pre h => exact hpre _ h
  | plain f _ _ ih => exact hplain _ f ih
  | ite _ _ iha ihb => split <;> assumption

/-- A taken report that moves its task keeps every property each of rule 17's writes, its moves and the end of the
round's obligation keep: since S3 the pass of a rerun (`rerunPassed`, where the report is a rerun's, `Case.rerun`),
of the merge's reruns (`clearReruns`, then `returnWork`), and the round settled once its obligation is cleared
(`clearRound`, INFRA-6532 spec R7 revised 2026-12-19). A move on and a return leave a task that stands at no merge, and
the round settles at the merge only as a rerun's at a reviewing step (each move's guard, `ReachAt`). -/
theorem ReachAt.keeps_of (hpre : ∀ st, Pre s t r st → K st) (hplain : ∀ st (f : Effect), K st → K (emit st f).2)
    (hmove : ∀ st c n w, Pre s t r st → Case.stands s r ≠ Merging → K st → K (moveOn st (Case.index s r) c n w))
    (hret : ∀ st c reason n w, Pre s t r st → Case.stands s r ≠ Merging → K st →
      K (returnWork st (Case.index s r) r.returnTo c reason n w))
    (hround : ∀ st row by_ at' c n w, Pre s t r st →
      (Case.stands s r = Merging → Case.rerun s r = true ∧
        (stepAt (Case.task s r) (Case.place s r)).1.phase = Reviewing) → K st →
      K (settleRound (clearRound st (Case.index s r)).2 (Case.index s r) row by_ at' c n w r.returnTo))
    (hpass : ∀ st place w, Pre s t r st → Case.rerun s r = true → K st →
      K (rerunPassed st (Case.index s r) place w))
    (hback : ∀ st c reason n w, Pre s t r st → K st →
      K (returnWork (clearReruns st (Case.index s r)) (Case.index s r) r.returnTo c reason n w))
    (hwait : ∀ st, K st → K (endRound st (Case.index s r)))
    {st : Stepping} (h : ReachAt s t r st) : K st := by
  induction h with
  | pre h => exact hpre _ h
  | moveOn c n w hp hg => exact hmove _ c n w hp hg (hpre _ hp)
  | returnWork c reason n w hp hg => exact hret _ c reason n w hp hg (hpre _ hp)
  | settleRound row by_ at' c n w hp hg => exact hround _ row by_ at' c n w hp hg (hpre _ hp)
  | rerunPassed place w hp hr => exact hpass _ place w hp hr (hpre _ hp)
  | rerunReturn c reason n w hp => exact hback _ c reason n w hp (hpre _ hp)
  | endRound _ ih => exact hwait _ ih
  | plain f _ _ ih => exact hplain _ f ih
  | ite _ _ iha ihb =>
    split
    · exact iha ‹_›
    · exact ihb ‹_›

/-- Keep the final stepping as well as its returned state and effects. -/
def finishAt (s : State) (r : Report) (st : Stepping) : Stepping :=
  let done := settleAttestations st
  let episode := Case.answeredRound s r
  if episode == 0 then done
  else (emit done { (default : Effect) with
    kind := EffectClose
    close := { kind := ObligationRound, subject := roundSubject s.issue (Case.task s r).id,
               episode, outcome := Core.Answered } }).2

theorem finishAt_pair (s : State) (r : Report) (st : Stepping) :
    ((finishAt s r st).s, (finishAt s r st).effects) =
      report.settleAnsweredRound st (roundSubject s.issue (Case.task s r).id) (Case.answeredRound s r) := rfl

theorem no_answered_round_of_still {s : State} {r : Report} (h : Taken s r)
    (hm : ¬ (Current s r ∧ Moves s r)) : Case.answeredRound s r = 0 := by
  by_cases hc : Current s r
  · have hM : ¬ Moves s r := fun hw => hm ⟨hc, hw⟩
    obtain ⟨-, -, -, -, -, hr, hm⟩ := standing_still h.1.1.1.2.2.2 hM
    simp only [Case.answeredRound, Case.reportPhase, Case.rerun, hm, Bool.false_and, Bool.false_eq_true,
      ↓reduceIte, hr, Bool.and_false]
  · have hf : Case.current s r = false := Bool.eq_false_iff.mpr hc
    simp only [Case.answeredRound, hf, Bool.false_and, Bool.false_eq_true, ↓reduceIte]

/-- A taken report keeps `K` through settlement and, if it answered an incoming round, through its final close.
The conflict case in `TestReviewCompletionAgreesWithLean` checks that the close follows the technical read. -/
theorem taken_keeps_of (hpre : ∀ st, Pre s t r st → K st) (hplain : ∀ st (f : Effect), K st → K (emit st f).2)
    (hmove : Current s r → Moves s r → ∀ st c n w, Pre s t r st → Case.stands s r ≠ Merging → K st →
      K (moveOn st (Case.index s r) c n w))
    (hret : Current s r → Moves s r → ∀ st c reason n w, Pre s t r st → Case.stands s r ≠ Merging → K st →
      K (returnWork st (Case.index s r) r.returnTo c reason n w))
    (hround : Current s r → Moves s r → ∀ st row by_ at' c n w, Pre s t r st →
      (Case.stands s r = Merging → Case.rerun s r = true ∧
        (stepAt (Case.task s r) (Case.place s r)).1.phase = Reviewing) → K st →
      K (settleRound (clearRound st (Case.index s r)).2 (Case.index s r) row by_ at' c n w r.returnTo))
    (hpass : Current s r → Moves s r → ∀ st place w, Pre s t r st → Case.rerun s r = true → K st →
      K (rerunPassed st (Case.index s r) place w))
    (hback : Current s r → Moves s r → ∀ st c reason n w, Pre s t r st → K st →
      K (returnWork (clearReruns st (Case.index s r)) (Case.index s r) r.returnTo c reason n w))
    (hwait : Current s r → Moves s r → ∀ st, K st → K (endRound st (Case.index s r)))
    (hsettle : ∀ st, K st → K (settleAttestations st)) (h : Taken s r) :
    ∃ st, K (finishAt s r st) ∧ report s t r = ((finishAt s r st).s, (finishAt s r st).effects) := by
  have hfinish : ∀ st, K st → K (finishAt s r st) := by
    intro st hs
    unfold finishAt
    split
    · exact hsettle _ hs
    · exact hplain _ _ (hsettle _ hs)
  by_cases hm : Current s r ∧ Moves s r
  · obtain ⟨st, hR, hout⟩ := report_takenAt (t := t) h
    exact ⟨st, hfinish _ (ReachAt.keeps_of K hpre hplain (hmove hm.1 hm.2) (hret hm.1 hm.2) (hround hm.1 hm.2)
      (hpass hm.1 hm.2) (hback hm.1 hm.2) (hwait hm.1 hm.2) hR), hout.trans (finishAt_pair _ _ _).symm⟩
  · obtain ⟨st, hS, hout⟩ := report_still (t := t) h hm
    refine ⟨st, hfinish _ (Still.keeps_of K hpre hplain hS), hout.trans ?_⟩
    simp only [finishAt, no_answered_round_of_still h hm, beq_self_eq_true, ↓reduceIte]

end

/-- info: 'Workflow.ProgressReport.taken_keeps_of' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms taken_keeps_of

end Workflow.ProgressReport
