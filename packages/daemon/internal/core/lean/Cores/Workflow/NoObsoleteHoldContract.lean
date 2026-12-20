import Cores.Workflow.NoObsoleteHoldContractReport
import Cores.Workflow.NoObsoleteHoldContractSettlePass
import Cores.Workflow.NoObsoleteHoldContractAgents

/-!
# Every event keeps the loader's contract (`ContractKept`)

`contract_kept`: every event of the copy's `step` the second exclusion leaves (`ForeignRow`: its report clause until R2
merges, `infra-6532/report-place` e48a268e06da; its pull request clause until pr-own-row merges,
`infra-6532/pr-own-row-main` bdaa8f68883f; gaps with no Go backing, `NoObsoleteHold.lean`), from a state that meets
`HoldContract`, under the runner's guard, at a time of the runner, whose ids are above 0, leaves a state that meets
`HoldContract`. A taken current report and a pull request event move a task on its own step's row, which the exclusion
gives (`reportStepStands`, `pull_moveStands`); the boot's conversion of a legacy merge enters a task running and
waiting for nothing (`CK.convertLegacyMerge`). Each event's stepping meets `CK` (`NoObsoleteHoldContractWalk.lean`),
whose state meets the contract once the effects' ids are above 0 (`CK.contract`).
-/

namespace Workflow.NoObsoleteHold

open SettleAttest DoneOnly

set_option linter.unusedSimpArgs false

theorem CK.report (s : State) (at_ : Core.Time) (r : Report) (h : HoldContract s)
    (hx : ¬ ForeignReport s r) (hat : at_ ≠ 0) :
    CK { s := (Workflow.report s at_ r).1, effects := (Workflow.report s at_ r).2, «at» := at_ } := by
  have h0 := CK.of_contract h [] at_
  have hR : ReportStepStands s at_ r := reportStepStands h hat hx
  rcases report_cases s r with h1 | h1 | h1 | h1 | h1 | h1 | h1 | h1 | ⟨hJ, hRL⟩ | h1
  · rw [report_invalidReturnTo h1]; exact ck_refuse h0
  · rw [report_noRun h1]
    obtain ⟨code, w, e⟩ := servesNoRun_shape (s := s) (t := at_)
      (T := s.tasks.getD (taskIndex s.tasks r.task).1 default) (r := r)
    rw [e]; exact ck_refuse h0
  · obtain ⟨w, e⟩ := report_stale (t := at_) h1
    rw [e]; exact ck_refuseSpent h0
  · obtain ⟨code, w, e⟩ := report_noTask (t := at_) h1
    rw [e]; exact ck_refuseSpent h0
  · obtain ⟨w, e⟩ := report_author (t := at_) h1
    rw [e]; exact ck_refuse h0
  · obtain ⟨w, e⟩ := report_superseded (t := at_) h1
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

/-- The boot's conversion of a legacy merge (`convertLegacyMerge`, G1HOBootEvent): where it applies, the task it
names stands in the plan running and waiting for nothing, and its merge is entered as a move enters it; elsewhere
nothing changes. -/
theorem CK.convertLegacyMerge (s : State) (at_ : Core.Time) (p : StartPlace) (h : HoldContract s) :
    CK { s := (Workflow.convertLegacyMerge s at_ p).1, effects := (Workflow.convertLegacyMerge s at_ p).2,
         «at» := at_ } := by
  have h0 := CK.of_contract h [] at_
  unfold Workflow.convertLegacyMerge
  split
  · rename_i hc
    have hc' := hc
    unfold convertsLegacyMerge at hc'
    simp only [Bool.and_eq_true, beq_iff_eq] at hc'
    obtain ⟨⟨⟨⟨⟨⟨⟨hf, -⟩, -⟩, -⟩, -⟩, hw⟩, -⟩, -⟩ := hc'
    have hlt := SettleFrame.taskIndex_bound hf
    have hid := SettleFrame.taskIndex_found hf
    have hm : s.tasks.getD (taskIndex s.tasks p.task).1 default ∈ s.tasks := getD_mem_task hlt
    have hpre : EnterPre { s, effects := [], «at» := at_ } (s.tasks.getD (taskIndex s.tasks p.task).1 default).id :=
      ⟨by rw [hid]; exact hf, fun u hu he _ => by rw [eq_of_id h.ids hu hm he]; exact hw⟩
    dsimp only
    exact CK.retime (CK.enter h0 hpre)
  · exact h0

/-- Every event meeting the runner's guard and the foreign-row exclusion keeps the loader's contract. -/
theorem contract_kept : ContractKept := by
  intro s e hs hg hx hat hpos
  unfold step at hpos ⊢
  by_cases h1 : (e.kind == EventReport) = true
  · have hr : ¬ ForeignReport s e.report := fun hf => hx (Or.inl ⟨by simpa using h1, hf⟩)
    simp only [h1, ↓reduceIte] at hpos ⊢
    exact (CK.report s e.«at» e.report hs hr hat).contract hpos
  by_cases h2 : (e.kind == EventDelivered) = true
  · simp only [h1, h2, Bool.false_eq_true, ↓reduceIte] at hpos ⊢
    exact (CK.closeOwed (m := fun o => o.effect == e.effect) (o := Core.Delivered)
      (CK.of_contract hs [] 0)).contract hpos
  by_cases h3 : (e.kind == EventPullRequest) = true
  · have hp : ¬ ForeignPull s e.pullRequest := fun hf => hx (Or.inr ⟨by simpa using h3, hf⟩)
    simp only [h1, h2, h3, Bool.false_eq_true, ↓reduceIte] at hpos ⊢
    exact (CK.pullRequestEvent s e.«at» e.pullRequest hs hp).contract hpos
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
  by_cases h9 : (e.kind == EventConvertLegacyMerge) = true
  · simp only [h1, h2, h3, h4, h5, h6, h7, h8, h9, Bool.false_eq_true, ↓reduceIte] at hpos ⊢
    exact (CK.convertLegacyMerge s e.«at» e.starting hs).contract hpos
  · simp only [h1, h2, h3, h4, h5, h6, h7, h8, h9, Bool.false_eq_true, ↓reduceIte] at hpos ⊢
    exact hs

/-- info: 'Workflow.NoObsoleteHold.CK.report' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms CK.report
/-- info: 'Workflow.NoObsoleteHold.CK.convertLegacyMerge' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms CK.convertLegacyMerge
/-- info: 'Workflow.NoObsoleteHold.contract_kept' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms contract_kept

end Workflow.NoObsoleteHold
