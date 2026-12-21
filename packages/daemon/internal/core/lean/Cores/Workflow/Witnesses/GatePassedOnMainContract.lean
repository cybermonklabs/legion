import Cores.Workflow.Witnesses.GatePassedOnMain
import Cores.Workflow.Witnesses.ReachFinishedOnMain

namespace Workflow.Witnesses.GatePassedOnMain

open Workflow.Progress Workflow.Progress.Close ReachFinishedOnMain

set_option maxRecDepth 100000

theorem prefix_first_fact : FactActs step 210 [] [] s0 [] acts1 := by
  refine ⟨trivial, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_⟩ <;> decide +kernel

theorem prefix_second_fact : FactActs step 300 [] [] s1 [] (acts2 s1) := by
  refine ⟨trivial, _, [], gitHub_merge s1 (by unfold GitHubWrite; decide +kernel), by contract_dec needsRank,
    by decide +kernel, by decide +kernel, ?_⟩
  refine ⟨by decide +kernel, by decide +kernel, rfl, by decide +kernel, rfl, trivial⟩

theorem prefix_third_fact : FactActs step 420 [] [] s2 [] (acts3 s2) := by
  refine ⟨trivial, [], [(aRun.task, aRun.place)], .startRun s2 aRun (by decide +kernel) (by decide +kernel),
    by contract_dec needsRank, by decide +kernel, by decide +kernel, ?_⟩
  refine ⟨trivial, ?_, ?_, trivial, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_⟩ <;> decide +kernel

theorem prefix_fourth_fact : FactActs step 500 [] [] s3 [] (acts4 s3) := by
  refine ⟨trivial, [], [], .readAnswer s3 0 answer "d-a" "c-a" (by decide +kernel) (by decide +kernel)
    (by decide +kernel) (by decide +kernel), by contract_dec needsRank, by decide +kernel, by decide +kernel, ?_⟩
  refine ⟨by decide +kernel, by decide +kernel, rfl, by decide +kernel, rfl, trivial⟩

theorem prefix_fifth_fact : FactActs step 610 [] [] s4 [] (acts5 s4) := by
  refine ⟨trivial, _, [], .joinAnswer s4 2 "hc1" [{ key := "a", head := "h1" }, { key := "b", head := "hb" }]
    (by decide +kernel), by contract_dec needsRank, by decide +kernel, by decide +kernel, ?_⟩
  refine ⟨trivial, [], [(cRun.task, cRun.place)], .startRun _ cRun (by decide +kernel) (by decide +kernel),
    by contract_dec needsRank, by decide +kernel, by decide +kernel, ?_⟩
  refine ⟨trivial, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_⟩ <;> decide +kernel


/-- Before the external merge, A is still passed and its report at the old head is stale.
C's new report passed, and M has yet to start. -/
theorem prefix_reaches_passed :
    Inv s0 ∧ Progress.Kept s0 ∧ (s5.tasks.getD 0 default).state = TaskPassed ∧
      (s5.tasks.getD 0 default).passedHead = "h1" ∧
      (s5.tasks.getD 1 default).state = TaskDone ∧
      (evidenceOf s5.evidence "a" "b" 1).1.sourceHead = "h0" ∧
      (evidenceOf s5.evidence "a" "c" 1).1.sourceHead = "h1" ∧ Unstarted (s5.tasks.getD 3 default) := by
  exact ⟨by inv_dec needsRank, by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel,
    by decide +kernel, by decide +kernel, by decide +kernel⟩

end Workflow.Witnesses.GatePassedOnMain
