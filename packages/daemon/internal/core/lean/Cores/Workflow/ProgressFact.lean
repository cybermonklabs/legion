import Cores.Workflow.ProgressStated
import Cores.Workflow.ProgressWhole
import Cores.Workflow.ProgressCloseWhole
import Cores.Workflow.ProgressWrites

/-!
# Progress over every fact and every run of the copy, the close's exclusions carried

The close of a fact leaves a next move for every open task only where its result holds none of the configurations
`Excluded` names (`ProgressClose.lean`): each is a state today's copy leaves with no next move, built as a
counterexample in `ProgressCloseCx.lean`, `ProgressCloseCx2.lean` and `ProgressCloseCx3.lean`, and named as a #10082
defect. So the guarantee over a fact is stated in two parts: the invariant after every fact, unconditionally, and a
next move for every open task where the fact's result is not excluded. The copy's settle fixpoint (LEGION 2026-12-18
01:41Z) and its stale-evidence rerun (07:39Z) removed three exclusions and narrowed two, and the engine's close notice
(M7, 08:34Z) narrowed `MergeAtClosedPull` to a missing pull request (`ProgressClose.lean`).
-/

namespace Workflow
namespace Progress

open Close (Excluded CloseProgressExcluded closeProgressExcluded_step)

/-- Progress over a fact, the close's exclusions carried, from its three parts, for any step function. -/
theorem fact_keeps_progress_excluded_of {stepFn : State → Event → State × List Effect} (hE : AllEventsKeep stepFn)
    (hW : WriteKeeps) (hC : CloseProgressExcluded stepFn) : FactKeepsProgressExcluded stepFn := by
  intro reaches s acts «at» mid h hF
  obtain ⟨h', hc⟩ := acts_keep hE hW acts s [] h hF
  have hI := close_inv hE hW (runActs stepFn s acts) «at» mid h' hc
  exact ⟨hI, fun hX hR => hC reaches (runActs stepFn s acts) «at» mid h' hI hc hX hR⟩

/-- Progress over a run, the close's exclusions carried, from progress over a fact. -/
theorem run_keeps_progress_excluded_of {stepFn : State → Event → State × List Effect}
    (hF : FactKeepsProgressExcluded stepFn) : RunKeepsProgressExcluded stepFn := by
  have keep : ∀ (reaches : Notice → Prop) (facts : List (List Act × Core.Time × List Act)) (s : State), Inv s →
      FactsOK stepFn s facts → ∀ k, k ≤ facts.length →
        Inv (runFacts stepFn s (facts.take k)) ∧
          (0 < k → Excluded (runFacts stepFn s (facts.take k)) →
            (∀ t n, NoticeOwed (runFacts stepFn s (facts.take k)) t n → reaches n) →
            Progressing reaches (runFacts stepFn s (facts.take k))) := by
    intro reaches facts
    induction facts with
    | nil =>
      intro s h _ k hk
      have : k = 0 := by simpa using hk
      subst this
      exact ⟨h, fun h0 => absurd h0 (Nat.lt_irrefl 0)⟩
    | cons f facts ih =>
      intro s h hok k hk
      obtain ⟨acts, «at», mid⟩ := f
      obtain ⟨hF1, hrest⟩ := hok
      cases k with
      | zero => exact ⟨h, fun h0 => absurd h0 (Nat.lt_irrefl 0)⟩
      | succ k =>
        have hk' : k ≤ facts.length := by simpa using hk
        have hfact := hF reaches s acts «at» mid h hF1
        obtain ⟨hI, hP⟩ := ih (factOf stepFn s acts «at» mid) hfact.1 hrest k hk'
        refine ⟨by simpa [runFacts] using hI, fun _ hX hR => ?_⟩
        cases k with
        | zero =>
          simpa [runFacts] using hfact.2 (by simpa [runFacts] using hX) (by simpa [runFacts] using hR)
        | succ k =>
          simpa [runFacts] using
            hP (Nat.succ_pos k) (by simpa [runFacts] using hX) (by simpa [runFacts] using hR)
  intro reaches s facts h hok k hk hle hX hR
  exact (keep reaches facts s h hok k hle).2 hk hX hR

/-- **The copy's `step`**: progress over a fact, the close's exclusions carried, from the event parts. The writes
(`writeKeeps`) and the close (`closeProgressExcluded_step`) are proved; each `EventKeeps` is proved in
`ProgressReport.lean`, `ProgressEvents.lean`, `ProgressSettle.lean` and `ProgressEventsWhole.lean`. -/
theorem fact_keeps_progress_step_of (hR : EventKeeps step EventReport) (hD : EventKeeps step EventDelivered)
    (hP : EventKeeps step EventPullRequest) (hA : EventKeeps step EventAgentAvailable)
    (hW : EventKeeps step EventAwaitAgent) (hS : EventKeeps step EventSettle)
    (hT : EventKeeps step EventSettleStart) (hO : EventKeeps step EventWorkPoint) :
    FactKeepsProgressExcluded step :=
  fact_keeps_progress_excluded_of (allEventsKeep_step hR hD hP hA hW hS hT hO) writeKeeps closeProgressExcluded_step

/-- **The copy's `step`**: progress over a run, the close's exclusions carried, from the event parts. -/
theorem run_keeps_progress_step_of (hR : EventKeeps step EventReport) (hD : EventKeeps step EventDelivered)
    (hP : EventKeeps step EventPullRequest) (hA : EventKeeps step EventAgentAvailable)
    (hW : EventKeeps step EventAwaitAgent) (hS : EventKeeps step EventSettle)
    (hT : EventKeeps step EventSettleStart) (hO : EventKeeps step EventWorkPoint) :
    RunKeepsProgressExcluded step :=
  run_keeps_progress_excluded_of (fact_keeps_progress_step_of hR hD hP hA hW hS hT hO)

end Progress
end Workflow

/-- info: 'Workflow.Progress.fact_keeps_progress_excluded_of' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.Progress.fact_keeps_progress_excluded_of
/-- info: 'Workflow.Progress.run_keeps_progress_excluded_of' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.Progress.run_keeps_progress_excluded_of
/-- info: 'Workflow.Progress.fact_keeps_progress_step_of' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.Progress.fact_keeps_progress_step_of
/-- info: 'Workflow.Progress.run_keeps_progress_step_of' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.Progress.run_keeps_progress_step_of
