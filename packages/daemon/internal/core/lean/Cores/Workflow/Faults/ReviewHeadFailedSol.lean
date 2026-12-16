import Cores.Workflow.Faults.HeadFailedIgnored
import Cores.Workflow.Faults.WaitingHoldsChange

/-! Refutations of the sufficiency of the head-failure and next-change statements. -/
namespace Workflow.Faults.ReviewHeadFailedSol

open Workflow Workflow.Rows Workflow.Rows.HeadFailed Workflow.Rows.ChangeGuard
open Workflow.Faults.HeadFailedIgnored

/-- Corrupt start/defect payloads and obligation records, keeping the counted kinds and task ids. -/
def wrongStart (e : Effect) : Effect :=
  { e with owe := { e.owe with place := 99, role := "wrong-role", claim := "wrong-claim", entry := 99, movedBack := false, failed := default }, «open» := default, defect := { e.defect with place := 99, why := "wrong-defect" } }

def wrongStarts : StepFn := fun s ev =>
  let out := step s ev
  (out.1, out.2.map wrongStart)

theorem wrongStart_counts (l : List Effect) :
    countDefects (l.map wrongStart) = countDefects l ∧
      (∀ id, countStarts id (l.map wrongStart) = countStarts id l) := by
  constructor
  · simp only [countDefects, List.countP_map]
    rfl
  · intro id
    simp only [countStarts, List.countP_map]
    rfl

theorem wrongStart_cancel (l : List Effect) (id : String) :
    (∃ e ∈ l.map wrongStart, e.kind = EffectCancelTask ∧ e.defect.task = id) ↔
      (∃ e ∈ l, e.kind = EffectCancelTask ∧ e.defect.task = id) := by
  constructor
  · rintro ⟨e, he, hk, ht⟩
    obtain ⟨a, ha, rfl⟩ := List.mem_map.mp he
    exact ⟨a, ha, hk, ht⟩
  · rintro ⟨e, he, hk, ht⟩
    exact ⟨wrongStart e, List.mem_map.mpr ⟨e, he, rfl⟩, hk, ht⟩

theorem wrongStarts_satisfies_rule : HeadFailedRule wrongStarts := by
  intro s at_ hf hc
  obtain ⟨hStale, hCurrent⟩ := head_failed_rule s at_ hf hc
  refine ⟨fun h => ?_, fun h => ?_⟩
  · simp only [wrongStarts, hStale h, List.map_nil]
  · simpa only [wrongStarts, (wrongStart_counts _).1, (wrongStart_counts _).2, wrongStart_cancel] using hCurrent h

theorem wrong_starts_for_returned_input :
    let out := wrongStarts (integration aThroughF) (NewHeadFailed 200 (ciAt "f" "f1"))
    0 < countStarts "a" out.2 ∧
      out.2.any (fun e => isStart "a" e && e.owe.place == 99 && e.owe.role == "wrong-role" &&
        e.owe.claim == "wrong-claim" && e.owe.entry == 99) = true ∧
      out.2.any (fun e => isStart "a" e && e.owe.place == 1) = false := by
  decide

/-- Duplicate starts only, leaving defect and cancellation effects alone. -/
def duplicateStarts : List Effect → List Effect
  | [] => []
  | e :: es =>
      if isStart e.owe.task e then e :: e :: duplicateStarts es else e :: duplicateStarts es

theorem duplicate_counts (l : List Effect) :
    countDefects (duplicateStarts l) = countDefects l ∧
      (∀ id, countStarts id (duplicateStarts l) = 2 * countStarts id l) := by
  induction l with
  | nil => simp [duplicateStarts, countDefects, countStarts]
  | cons e es ih =>
    have he : isStart e.owe.task e = true → isDefect e = false := by
      simp only [isStart, beq_self_eq_true, Bool.and_true, Bool.or_eq_true, beq_iff_eq]
      intro h
      rcases h with (h | h) | h <;> simp [isDefect, h, EffectOweTask, EffectAwaitAgent, EffectAwaitChildren, EffectRecordDefect]
    have hn : isStart e.owe.task e = false → ∀ id, isStart id e = false := by
      simp only [isStart, beq_self_eq_true, Bool.and_true]
      intro h id
      rw [h, Bool.false_and]
    by_cases h : isStart e.owe.task e = true
    · simp only [duplicateStarts, h, ↓reduceIte]
      constructor
      · simp only [countDefects, List.countP_cons, he h, Bool.false_eq_true, ↓reduceIte, Nat.add_zero]
        exact ih.1
      · intro id
        simp only [countStarts, List.countP_cons] at ih ⊢
        rw [ih.2 id]
        split <;> omega
    · have hf : isStart e.owe.task e = false := by simpa using h
      simp only [duplicateStarts, hf, Bool.false_eq_true, ↓reduceIte]
      constructor
      · simp only [countDefects, List.countP_cons] at ih ⊢
        rw [ih.1]
      · intro id
        simp only [countStarts, List.countP_cons, hn hf id, Bool.false_eq_true, ↓reduceIte]
        exact ih.2 id

theorem duplicate_keeps (l : List Effect) : ∀ e ∈ l, e ∈ duplicateStarts l := by
  induction l with
  | nil => simp
  | cons a l ih =>
    intro e he
    rcases List.mem_cons.mp he with rfl | he
    · simp [duplicateStarts]; split <;> simp
    · have := ih e he
      simp only [duplicateStarts]
      split <;> simp [this]

def extraStarts : StepFn := fun s ev =>
  let out := step s ev
  (out.1, duplicateStarts out.2)

theorem extraStarts_satisfies_rule : HeadFailedRule extraStarts := by
  intro s at_ hf hc
  obtain ⟨hStale, hCurrent⟩ := head_failed_rule s at_ hf hc
  refine ⟨fun h => ?_, fun h hr => ?_⟩
  · simp only [extraStarts, hStale h, duplicateStarts]
  · obtain ⟨hi, hc, hw⟩ := hCurrent h hr
    refine ⟨fun himp hret => ?_, fun himp hall => ?_, fun himp hall => ?_⟩
    · obtain ⟨hlen, hat, hp, hr, hs, hd, hframe⟩ := hi himp hret
      exact ⟨hlen, hat, hp, hr, by simpa only [extraStarts, (duplicate_counts _).2] using Nat.mul_pos (by decide : 0 < 2) hs,
        by simpa only [extraStarts, (duplicate_counts _).1] using hd, hframe⟩
    · obtain ⟨hlen, hd, hstate, hhead, ⟨e, he, hek, het⟩, hs, hframe⟩ := hc himp hall
      exact ⟨hlen, by simpa only [extraStarts, (duplicate_counts _).1] using hd, hstate, hhead,
        ⟨e, duplicate_keeps _ e he, hek, het⟩,
        fun id => by simp only [extraStarts, (duplicate_counts _).2, hs id, Nat.mul_zero], hframe⟩
    · obtain ⟨hlen, hd, hstate, hwait, hhead, hinputs, hj, hex⟩ := hw himp hall
      refine ⟨hlen, ?_, hstate, hwait, hhead, hinputs, ?_, hex⟩
      · simpa only [extraStarts, (duplicate_counts _).1] using hd
      · intro j hlt hne
        obtain ⟨hgo, hkeep⟩ := hj j hlt hne
        constructor
        · intro hg
          obtain ⟨hr, hs⟩ := hgo hg
          refine ⟨hr, ?_⟩
          simpa only [extraStarts, (duplicate_counts _).2] using (Nat.mul_pos (by decide : 0 < 2) hs)
        · exact hkeep

theorem duplicate_input_start :
    countStarts "a" (step (integration aThroughF) (NewHeadFailed 200 (ciAt "f" "f1"))).2 = 1 ∧
    countStarts "a" (extraStarts (integration aThroughF) (NewHeadFailed 200 (ciAt "f" "f1"))).2 = 2 := by
  decide

/-- The positive-only next-change contract accepts starting during every open run. -/
def neverHolds : Guard := fun _ _ => false

theorem always_start_satisfies_frees_change : FreesChange neverHolds := by
  intro s at_ hf hc hcur himp hall s'' htasks hruns
  simp [mayStart, neverHolds]

theorem always_start_ignores_an_open_run :
    mayStart neverHolds (integration aOnMain) = true ∧
    mayStart holdsChange (integration aOnMain) = false ∧
    (integration aOnMain).openRuns ≠ [] := by
  decide

theorem wrong_defect_payload :
    let out := wrongStarts (integration aOnMain) (NewHeadFailed 200 (ciAt "f" "f1"))
    countDefects out.2 = 1 ∧
    out.2.any (fun e => e.kind == EffectRecordDefect && e.defect.place == 99 && e.defect.why == "wrong-defect") = true ∧
    out.2.any (fun e => e.kind == EffectCancelTask && e.defect.place == 99 && e.defect.why == "wrong-defect") = true := by
  decide

def acceptanceThenImpl : Task :=
  { (Workflow.Rows.Fixtures.task "gap" [{ (default : LineStep) with phase := Accepting, role := "acceptance" },
      Workflow.Rows.Fixtures.implementer] 1) with pullHead := "h" }

def gapState : State := Workflow.Rows.Fixtures.issue [acceptanceThenImpl] []

theorem gap_contract : Contract gapState := by
  unfold Contract ImplementsAtSteps
  decide

theorem gap_named (hf : HeadFailed) : named gapState hf = acceptanceThenImpl := by
  by_cases he : acceptanceThenImpl.id = hf.task <;>
    simp [named, gapState, Workflow.Rows.Fixtures.issue, taskIndex, he, Id.run] <;> rfl

theorem gap_not_return_step : ¬ ReturnsToStep acceptanceThenImpl := by
  rintro (⟨j, hj⟩ | h)
  · have hlt := hj.2.1
    change (j : Int) + 1 < 1 at hlt
    omega
  · exact h.1 (by decide)

theorem gap_current : CurrentHead gapState (ciAt "gap" "h") := by
  decide

noncomputable def ignoreGap : StepFn := by
  classical
  exact fun s ev => if s = gapState then (s, []) else step s ev

theorem ignoreGap_satisfies_rule : HeadFailedRule ignoreGap := by
  intro s at_ hf hc
  classical
  by_cases hs : s = gapState
  · subst s
    simp only [ignoreGap, ↓reduceIte]
    refine ⟨fun _ => by trivial, fun _ _ => ⟨?_, ?_, ?_⟩⟩
    · intro hi hr
      exact False.elim (gap_not_return_step ((gap_named hf) ▸ hr))
    · intro hi
      rw [gap_named hf] at hi
      exact False.elim (Bool.noConfusion ((by decide : implements acceptanceThenImpl = true).symm.trans hi))
    · intro hi
      rw [gap_named hf] at hi
      exact False.elim (Bool.noConfusion ((by decide : implements acceptanceThenImpl = true).symm.trans hi))
  · simpa only [ignoreGap, hs, ↓reduceIte] using head_failed_rule s at_ hf hc

theorem gap_ignored_by_an_accepted_step :
    ignoreGap gapState (NewHeadFailed 200 (ciAt "gap" "h")) = (gapState, []) := by
  classical
  simp [ignoreGap]

def dropEndEffects (l : List Effect) : List Effect := l.filter fun e => e.kind != EffectEndStep

theorem dropEnd_counts (l : List Effect) :
    countDefects (dropEndEffects l) = countDefects l ∧
    (∀ id, countStarts id (dropEndEffects l) = countStarts id l) := by
  induction l with
  | nil => simp [dropEndEffects, countDefects, countStarts]
  | cons e es ih =>
    dsimp only [countDefects, countStarts, dropEndEffects] at ih
    by_cases h : e.kind = EffectEndStep
    · simp only [dropEndEffects, List.filter_cons, h]
      constructor
      · simp only [countDefects, List.countP_cons, isDefect, h]
        simpa [EffectEndStep, EffectRecordDefect] using ih.1
      · intro id
        simp only [countStarts, List.countP_cons, isStart, h]
        simpa [EffectEndStep, EffectOweTask, EffectAwaitAgent, EffectAwaitChildren] using ih.2 id
    · have hf : (e.kind != EffectEndStep) = true := by simpa using h
      simp only [dropEndEffects, List.filter_cons, hf, ↓reduceIte]
      constructor
      · simp only [countDefects, List.countP_cons] at ih ⊢
        rw [ih.1]
      · intro id
        simp only [countStarts, List.countP_cons] at ih ⊢
        rw [ih.2 id]

theorem dropEnd_cancel (l : List Effect) (id : String) :
    (∃ e ∈ dropEndEffects l, e.kind = EffectCancelTask ∧ e.defect.task = id) ↔
    (∃ e ∈ l, e.kind = EffectCancelTask ∧ e.defect.task = id) := by
  constructor
  · rintro ⟨e, he, hk, ht⟩
    exact ⟨e, (List.mem_filter.mp he).1, hk, ht⟩
  · rintro ⟨e, he, hk, ht⟩
    exact ⟨e, List.mem_filter.mpr ⟨he, by simp [hk, EffectCancelTask, EffectEndStep]⟩, hk, ht⟩

def noRunEnds : StepFn := fun s ev =>
  let out := step s ev
  (out.1, dropEndEffects out.2)

theorem noRunEnds_satisfies_rule : HeadFailedRule noRunEnds := by
  intro s at_ hf hc
  obtain ⟨hStale, hCurrent⟩ := head_failed_rule s at_ hf hc
  refine ⟨fun h => ?_, fun h => ?_⟩
  · simp only [noRunEnds, hStale h, dropEndEffects, List.filter_nil]
  · simpa only [noRunEnds, (dropEnd_counts _).1, (dropEnd_counts _).2, dropEnd_cancel] using hCurrent h

theorem cancel_without_ending_run :
    let out := noRunEnds (integration aOnMain) (NewHeadFailed 200 (ciAt "f" "f1"))
    (out.1.tasks.getD 1 default).state = TaskCancelled ∧
    out.2.any (fun e => e.kind == EffectEndStep) = false ∧
    out.1.openRuns = [] ∧ mayStart holdsChange out.1 = true := by
  decide

theorem orphan_run_does_not_hold_guard :
    let s := { Workflow.Faults.WaitingHoldsChange.cancelled with openRuns := [{ fRun with task := "removed-task" }] }
    Contract s ∧ s.openRuns ≠ [] ∧ mayStart holdsChange s = true := by
  unfold Contract ImplementsAtSteps
  decide

theorem returned_key_can_stay_done :
    let bad := { aThroughF with pass := aThroughF.pass + 1, rounds := aThroughF.rounds + 1, wait := "blocked" }
    Returned true aThroughF bad ∧ bad.state = TaskDone ∧ bad.wait ≠ "" := by
  unfold Returned
  decide

def leaveIntegrationRunning : StepFn := fun s ev =>
  let out := step s ev
  let ti := (taskIndex s.tasks ev.headFailed.task).1
  let t := out.1.tasks.getD ti default
  ({ out.1 with tasks := putTask out.1.tasks ti { t with state := TaskRunning } }, out.2)

theorem leaving_integration_running_is_rejected : ¬ HeadFailedRule leaveIntegrationRunning := by
  intro h
  have hwait := ((h (integration aThroughF) 200 (ciAt "f" "f1")
    (by unfold Contract ImplementsAtSteps; decide)).2 (by decide) (by decide)).2.2 (by decide) (by decide)
  exact absurd hwait.2.2.1 (by decide)

def returnMainInput : StepFn := fun s ev =>
  let out := step s ev
  let t := out.1.tasks.getD 0 default
  ({ out.1 with tasks := putTask out.1.tasks 0 { t with state := TaskRunning, pass := t.pass + 1 } }, out.2)

theorem returning_on_main_input_is_rejected : ¬ HeadFailedRule returnMainInput := by
  intro h
  have hcancel := ((h (integration aOnMain) 200 (ciAt "f" "f1")
    (by unfold Contract ImplementsAtSteps; decide)).2 (by decide) (by decide)).2.1 (by decide) (by decide)
  have hframe := hcancel.2.2.2.2.2.2 0 (by decide)
  exact absurd hframe (by decide)

def stuckImplementer : StepFn := fun s ev =>
  let out := step s ev
  if CurrentHead s ev.headFailed ∧ implements (named s ev.headFailed) = true then
    let ti := (taskIndex s.tasks ev.headFailed.task).1
    let t := out.1.tasks.getD ti default
    ({ out.1 with tasks := putTask out.1.tasks ti { t with state := TaskPassed, wait := "blocked", passedHead := "stale" } }, out.2)
  else out

theorem stuckImplementer_satisfies_rule : HeadFailedRule stuckImplementer := by
  intro s at_ hf hc
  have hrule := head_failed_rule s at_ hf hc
  by_cases hcur : CurrentHead s hf
  · by_cases hi : implements (named s hf) = true
    · let out := step s (NewHeadFailed at_ hf)
      let ti := (taskIndex s.tasks hf.task).1
      let t := out.1.tasks.getD ti default
      let bad := ({ out.1 with tasks := putTask out.1.tasks ti { t with state := TaskPassed, wait := "blocked", passedHead := "stale" } }, out.2)
      have heq : stuckImplementer s (NewHeadFailed at_ hf) = bad := by
        unfold stuckImplementer
        rw [ite_eq_left ⟨hcur, hi⟩]
        rfl
      rw [heq]
      refine ⟨fun hn => False.elim (hn hcur), fun _ hlr => ⟨?_, ?_, ?_⟩⟩
      · intro _ hret
        obtain ⟨hlen, hat, hp, hr, hs, hd, hframe⟩ := (hrule.2 hcur hlr).1 hi hret
        have hk : ti < out.1.tasks.length := by
          rw [hlen]
          exact (taskIndex_mem hcur.1).1
        refine ⟨by simpa [bad, putTask] using hlen, ?_, ?_, ?_, hs, hd, ?_⟩
        · change ((putTask out.1.tasks ti _).getD ti default).«at» = _
          rw [putTask_getD_self hk]; exact hat
        · change ((putTask out.1.tasks ti _).getD ti default).pass = _
          rw [putTask_getD_self hk]; exact hp
        · change ((putTask out.1.tasks ti _).getD ti default).rounds = _
          rw [putTask_getD_self hk]; exact hr
        · intro j hj
          change (putTask out.1.tasks ti _).getD j default = _
          rw [putTask_getD_ne hj]
          exact hframe j hj
      · intro hn
        exact False.elim (Bool.noConfusion (hi.symm.trans hn))
      · intro hn
        exact False.elim (Bool.noConfusion (hi.symm.trans hn))
    · have heq : stuckImplementer s (NewHeadFailed at_ hf) = step s (NewHeadFailed at_ hf) := by
        unfold stuckImplementer
        rw [ite_eq_right (fun h => hi h.2)]
      rw [heq]
      exact hrule
  · have heq : stuckImplementer s (NewHeadFailed at_ hf) = step s (NewHeadFailed at_ hf) := by
      unfold stuckImplementer
      rw [ite_eq_right (fun h => hcur h.1)]
    rw [heq]
    exact hrule

theorem implementing_task_stays_passed_with_old_head :
    let out := stuckImplementer implementing (NewHeadFailed 200 (ciAt "a" "a1"))
    (out.1.tasks.getD 0 default).«at» = 1 ∧ (out.1.tasks.getD 0 default).rounds = 1 ∧
    (out.1.tasks.getD 0 default).state = TaskPassed ∧ (out.1.tasks.getD 0 default).wait = "blocked" ∧
    (out.1.tasks.getD 0 default).passedHead = "stale" := by
  decide

#print axioms stuckImplementer_satisfies_rule

#print axioms noRunEnds_satisfies_rule
#print axioms ignoreGap_satisfies_rule
#print axioms orphan_run_does_not_hold_guard

#print axioms wrongStarts_satisfies_rule
#print axioms extraStarts_satisfies_rule
#print axioms always_start_satisfies_frees_change

end Workflow.Faults.ReviewHeadFailedSol
