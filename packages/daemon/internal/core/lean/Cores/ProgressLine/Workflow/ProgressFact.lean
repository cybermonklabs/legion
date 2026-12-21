import Cores.ProgressLine.Workflow.ProgressStated
import Cores.ProgressLine.Workflow.ProgressWhole
import Cores.ProgressLine.Workflow.ProgressCloseWhole
import Cores.ProgressLine.Workflow.ProgressWrites

namespace ProgressLine
open _root_.Workflow

/-!
# Progress over every fact and every run of the copy, the close's stated exclusions carried

The close of a fact leaves a next move for every open task only where its result holds none of the configurations
`Close.Excluded` names (`ProgressClose.lean`): each is a state today's copy leaves with no next move, built as a
counterexample in `ProgressCloseCx.lean`, `ProgressCloseCx2.lean` and `ProgressCloseCx3.lean`, and named as a #10082
defect. So the guarantee over a fact is stated in two parts: the invariant after every fact, unconditionally, and a
next move for every open task where the fact's result is not excluded.

The start state keeps `KeptAll` (`ProgressKeptAll.lean`) and each fact meets `FactLoads`; every fact keeps `KeptAll`
(`factOf_keptAll`), so its result does, and there four of the excluded configurations hold of nothing
(`excluded_of_stated`): the guarantee states only `Close.StatedExcluded`, and the close (`close_progress`) reads the
result's `Kept` and all of `Close.Excluded`. The copy's settle fixpoint (LEGION 2026-12-18 01:41Z), its stale-evidence
rerun (07:39Z), the decisions of 08:34Z on #10082, the rerun of the done attesters (15:08Z), the merge's gate on main
(15:49Z, which LEGION's ruling (B) of 2026-12-19 21:37:45Z superseded with Go's gate), the reach rules (19:40Z, 20:55Z)
and the waiting rejoin on main (2026-12-19 02:28:59Z) removed or narrowed the rest (`ProgressClose.lean`).
-/

namespace Workflow
namespace Progress

open Close (Excluded StatedExcluded CloseProgressExcluded closeProgressExcluded_step)

/-- Progress over a fact of the copy, the close's stated exclusions carried, from its three parts: every event keeps
the invariant (`AllEventsKeep`), every write does (`WriteKeeps`), and the close leaves a next move outside `Excluded`
(`CloseProgressExcluded`). `KeptAll` of the result is `factOf_keptAll`'s; `Excluded` of the result in the workflow is
`excluded_of_stated`'s, and out of the workflow `Progressing` reads nothing. -/
theorem fact_keeps_progress_excluded_of (hE : AllEventsKeep step) (hW : WriteKeeps)
    (hC : CloseProgressExcluded step) : FactKeepsProgressExcluded step := by
  intro reaches s acts «at» mid post h hk hF hL
  obtain ⟨h', hc⟩ := acts_keep hE hW acts s [] h hF
  have hI := close_inv hE hW (runActs step s acts) «at» mid post h' hc
  have hK := factOf_keptAll hk hL
  refine ⟨hI, fun hX hR => ?_⟩
  cases hout : (factOf step s acts «at» mid post).outOfWorkflow
  · exact hC reaches (runActs step s acts) «at» mid post h' hI hc hK.kept
      (excluded_of_stated hI hK hL.shapes hout hX) hR
  · exact fun ho => absurd (hout.symm.trans ho) (by decide)

/-- Progress over a run of the copy, the close's stated exclusions carried, from progress over a fact: each fact keeps
`Inv` and `KeptAll` (`factOf_keptAll`). -/
theorem run_keeps_progress_excluded_of (hF : FactKeepsProgressExcluded step) : RunKeepsProgressExcluded step := by
  have keep : ∀ (reaches : Notice → Prop) (facts : List (List Act × Core.Time × List Act × List Act)) (s : State),
      Inv s →
      KeptAll s → FactsOK step s facts → FactsLoads step s facts → ∀ k, k ≤ facts.length →
        Inv (runFacts step s (facts.take k)) ∧
          (0 < k → StatedExcluded (runFacts step s (facts.take k)) →
            (∀ t ∈ (runFacts step s (facts.take k)).tasks, ∀ n,
              NoticeOwed (runFacts step s (facts.take k)) t n → reaches n) →
            Progressing reaches (runFacts step s (facts.take k))) := by
    intro reaches facts
    induction facts with
    | nil =>
      intro s h _ _ _ k hk
      have : k = 0 := by simpa using hk
      subst this
      exact ⟨h, fun h0 => absurd h0 (Nat.lt_irrefl 0)⟩
    | cons f facts ih =>
      intro s h hk hok hl k hkl
      obtain ⟨acts, «at», mid, post⟩ := f
      obtain ⟨hF1, hrest⟩ := hok
      obtain ⟨hL1, hlrest⟩ := hl
      cases k with
      | zero => exact ⟨h, fun h0 => absurd h0 (Nat.lt_irrefl 0)⟩
      | succ k =>
        have hk' : k ≤ facts.length := by simpa using hkl
        have hfact := hF reaches s acts «at» mid post h hk hF1 hL1
        obtain ⟨hI, hP⟩ := ih (factOf step s acts «at» mid post) hfact.1 (factOf_keptAll hk hL1) hrest hlrest k hk'
        refine ⟨by simpa [runFacts] using hI, fun _ hX hR => ?_⟩
        cases k with
        | zero =>
          simpa [runFacts] using hfact.2 (by simpa [runFacts] using hX) (by simpa [runFacts] using hR)
        | succ k =>
          simpa [runFacts] using
            hP (Nat.succ_pos k) (by simpa [runFacts] using hX) (by simpa [runFacts] using hR)
  intro reaches s facts h hk hok hl k hk0 hle hX hR
  exact (keep reaches facts s h hk hok hl k hle).2 hk0 hX hR

/-- **The copy's `step`**: progress over a fact, the close's stated exclusions carried, from the event parts. The
writes (`writeKeeps`), `KeptAll` over a fact (`factOf_keptAll`) and the close (`closeProgressExcluded_step`) are proved;
each `EventKeeps` is proved in `ProgressReport.lean`, `ProgressEvents.lean`, `ProgressSettle.lean` and
`ProgressEventsWhole.lean`. -/
theorem fact_keeps_progress_step_of (hR : EventKeeps step EventReport) (hD : EventKeeps step EventDelivered)
    (hP : EventKeeps step EventPullRequest) (hA : EventKeeps step EventAgentAvailable)
    (hW : EventKeeps step EventAwaitAgent) (hS : EventKeeps step EventSettle)
    (hT : EventKeeps step EventSettleStart) (hO : EventKeeps step EventWorkPoint) :
    FactKeepsProgressExcluded step :=
  fact_keeps_progress_excluded_of (allEventsKeep_step hR hD hP hA hW hS hT hO) writeKeeps closeProgressExcluded_step

/-- **The copy's `step`**: progress over a run, the close's stated exclusions carried, from the event parts. -/
theorem run_keeps_progress_step_of (hR : EventKeeps step EventReport) (hD : EventKeeps step EventDelivered)
    (hP : EventKeeps step EventPullRequest) (hA : EventKeeps step EventAgentAvailable)
    (hW : EventKeeps step EventAwaitAgent) (hS : EventKeeps step EventSettle)
    (hT : EventKeeps step EventSettleStart) (hO : EventKeeps step EventWorkPoint) :
    RunKeepsProgressExcluded step :=
  run_keeps_progress_excluded_of (fact_keeps_progress_step_of hR hD hP hA hW hS hT hO)

end Progress
end Workflow

/-- info: 'ProgressLine.Workflow.Progress.fact_keeps_progress_excluded_of' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms _root_.ProgressLine.Workflow.Progress.fact_keeps_progress_excluded_of
/-- info: 'ProgressLine.Workflow.Progress.run_keeps_progress_excluded_of' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms _root_.ProgressLine.Workflow.Progress.run_keeps_progress_excluded_of
/-- info: 'ProgressLine.Workflow.Progress.fact_keeps_progress_step_of' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms _root_.ProgressLine.Workflow.Progress.fact_keeps_progress_step_of
/-- info: 'ProgressLine.Workflow.Progress.run_keeps_progress_step_of' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms _root_.ProgressLine.Workflow.Progress.run_keeps_progress_step_of

end ProgressLine
