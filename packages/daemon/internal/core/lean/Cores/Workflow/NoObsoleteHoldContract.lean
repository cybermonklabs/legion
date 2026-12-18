import Cores.Workflow.NoObsoleteHoldContractReport
import Cores.Workflow.NoObsoleteHoldContractSettlePass
import Cores.Workflow.NoObsoleteHoldContractAgents

/-!
# Every event keeps the loader's contract (`ContractKept`)

`contract_kept`: every event of the copy's `step`, from a state that meets `HoldContract`, under the runner's guard,
at a time of the runner, whose ids are above 0, leaves a state that meets `HoldContract`. A report's move reads its
task's own step row by LEGION's decision of 2026-12-18 03:24Z and the contract's `sorted` (`reportStepStands`); a pull
request event's move does by LEGION's rule of 2026-12-18 03:02Z (#10082) and the contract's `completed`
(`moveStands_of_row`). Each event's stepping meets `CK` (`NoObsoleteHoldContractWalk.lean`), whose state meets the
contract once the effects' ids are above 0 (`CK.contract`).
-/

namespace Workflow.NoObsoleteHold

open SettleAttest DoneOnly

set_option linter.unusedSimpArgs false

theorem CK.report (s : State) (at_ : Core.Time) (r : Report) (h : HoldContract s) (hat : at_ ≠ 0) :
    CK { s := (Workflow.report s at_ r).1, effects := (Workflow.report s at_ r).2, «at» := at_ } := by
  have h0 := CK.of_contract h [] at_
  have hR : ReportStepStands s at_ r := reportStepStands h hat
  rcases report_cases s r with h1 | h1 | h1 | h1 | h1 | h1 | h1 | h1 | h1 | h1 | ⟨hJ, hRL⟩ | h1
  · rw [report_invalidReturnTo h1]; exact ck_refuse h0
  · rw [report_appliedSame h1]; exact h0
  · rw [report_changedRetry h1]; exact ck_refuse h0
  · rw [report_writeFailed h1]; exact ck_refuse h0
  · rw [report_noRun h1]
    rcases servesNoRun_shape (s := s) (t := at_) (T := s.tasks.getD (taskIndex s.tasks r.task).1 default) (r := r)
      with e | ⟨code, w, e⟩
    · rw [e]; exact h0
    · rw [e]; exact ck_refuse h0
  · obtain ⟨w, e⟩ := report_stale (t := at_) h1
    rw [e]; exact ck_refuseSpent h0
  · obtain ⟨code, w, e⟩ := report_noTask (t := at_) h1
    rw [e]; exact ck_refuseSpent h0
  · obtain ⟨w, e⟩ := report_author (t := at_) h1
    rw [e]; exact ck_refuse h0
  · obtain ⟨code, w, e⟩ := report_ahead (t := at_) h1
    rw [e]; exact ck_refuse h0
  · obtain ⟨w, e⟩ := report_behind (t := at_) h1
    rw [e]
    refine ck_refuse ?_
    split
    · split
      · exact CK.emit h0
      · exact CK.owe h0
    · exact h0
  · rcases report_later (t := at_) hJ hRL with ⟨code, w, e⟩ | ⟨status, code, w, e⟩
    · rw [e]; exact ck_refuseSpent h0
    · rw [e]; exact ck_refuse h0
  · rw [report_afterTaken h1]
    exact CK.retime (CK.settleAttestations (CK.afterTaken h hat h1 hR))

/-- Every event keeps the loader's contract. -/
theorem contract_kept : ContractKept := by
  intro s e hs hg hat hpos
  unfold step at hpos ⊢
  by_cases h1 : (e.kind == EventReport) = true
  · simp only [h1, ↓reduceIte] at hpos ⊢
    exact (CK.report s e.«at» e.report hs hat).contract hpos
  by_cases h2 : (e.kind == EventDelivered) = true
  · simp only [h1, h2, Bool.false_eq_true, ↓reduceIte] at hpos ⊢
    exact (CK.closeOwed (m := fun o => o.effect == e.effect) (o := Core.Delivered)
      (CK.of_contract hs [] 0)).contract hpos
  by_cases h3 : (e.kind == EventPullRequest) = true
  · simp only [h1, h2, h3, Bool.false_eq_true, ↓reduceIte] at hpos ⊢
    exact (CK.pullRequestEvent s e.«at» e.pullRequest hs).contract hpos
  by_cases h4 : (e.kind == EventAgentAvailable) = true
  · simp only [h1, h2, h3, h4, Bool.false_eq_true, ↓reduceIte] at hpos ⊢
    exact (CK.agentAvailable s e.«at» e.agentGeneration none hs).contract hpos
  by_cases h5 : (e.kind == EventAwaitAgent) = true
  · simp only [h1, h2, h3, h4, h5, Bool.false_eq_true, ↓reduceIte] at hpos ⊢
    exact (CK.awaitAgent s e.«at» e.agentStart hs (hg (by simpa using h5))).contract hpos
  by_cases h6 : (e.kind == EventSettle) = true
  · simp only [h1, h2, h3, h4, h5, h6, Bool.false_eq_true, ↓reduceIte] at hpos ⊢
    exact (CK.settle s e.«at» hs).contract hpos
  by_cases h7 : (e.kind == EventSettleStart) = true
  · simp only [h1, h2, h3, h4, h5, h6, h7, Bool.false_eq_true, ↓reduceIte] at hpos ⊢
    exact (CK.settleStart s e.«at» e.starting hs).contract hpos
  by_cases h8 : (e.kind == EventWorkPoint && e.point.kind == "start") = true
  · simp only [h1, h2, h3, h4, h5, h6, h7, h8, Bool.false_eq_true, ↓reduceIte] at hpos ⊢
    exact (CK.agentAvailable s e.«at» s.generation (some e.point) hs).contract hpos
  · simp only [h1, h2, h3, h4, h5, h6, h7, h8, Bool.false_eq_true, ↓reduceIte] at hpos ⊢
    exact hs

/-- info: 'Workflow.NoObsoleteHold.CK.report' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms CK.report
/-- info: 'Workflow.NoObsoleteHold.contract_kept' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms contract_kept

end Workflow.NoObsoleteHold
