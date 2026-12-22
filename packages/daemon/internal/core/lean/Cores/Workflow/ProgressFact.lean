import Cores.Workflow.MemberClausesKeep
import Cores.Workflow.ProgressStated
import Cores.Workflow.ProgressWhole
import Cores.Workflow.ProgressWrites
import Cores.Workflow.ProgressCloseWhole

/-!
# Guarantee 1 over every fact and every run, from its parts

`fact_keeps_progress_of` puts the parts of guarantee 1 under the proof's invariant (`FactKeepsInv`,
`ProgressStated.lean`) together for any step function: every event keeps the invariant within a fact
(`AllEventsKeep`), every write of the engine does (`WriteKeeps`), every fact keeps `Kept` (`FactKeepsKept`), and the
close leaves a next move for each open task from a result that keeps `Kept` (`Close.CloseProgressKept`,
`ProgressCloseWhole.lean`). A fact's acts keep the invariant (`acts_keep`), its close does (`close_inv`), its result
keeps `Kept`, and the close's part gives the next moves. `run_keeps_progress_of` carries guarantee 1 as it is stated
(`FactKeepsProgress`) over a run of facts: each fact keeps `InvL` and `Kept`, so the next fact starts where the
guarantee reads. `ProgressFinal.lean` gives the statement from `FactKeepsInv`.

For the copy's `step` (`fact_keeps_progress_step_of`): the writes (`writeKeeps`, `ProgressWrites.lean`), `Kept` over a
fact (`factKeepsKept_step`, from `factOf_kept`) and the close (`Close.closeProgress_step`) are cited; each
`EventKeeps` is a hypothesis, given in `ProgressFinal.lean`. The parts rest on the sorries of the plan's stall list and
gap list, each in a branch of a case split on exactly its configuration or at its named gap (`README.md`); none of them
is a hypothesis here.
-/

namespace Workflow
namespace Progress

open Close (CloseProgressKept closeProgress_step)

/-- Every fact whose acts meet the contract, from a state that keeps `Kept`, leaves a state that keeps it. -/
def FactKeepsKept (stepFn : State → Event → State × List Effect) : Prop :=
  ∀ (s : State) (acts : List Act) («at» : Core.Time) (mid post : List Act), Kept s →
    FactActs stepFn «at» mid post s [] acts → Kept (factOf stepFn s acts «at» mid post)

/-- The copy's `step` keeps `Kept` over every fact (`factOf_kept`). -/
theorem factKeepsKept_step : FactKeepsKept step := fun _ _ _ _ _ h hF => factOf_kept h hF

/-- **Guarantee 1 over a fact under the proof's invariant**, from its four parts, for any step function. -/
theorem fact_keeps_progress_of {stepFn : State → Event → State × List Effect} (hE : AllEventsKeep stepFn)
    (hME : MemberEventsKeep stepFn) (hW : WriteKeeps) (hK : FactKeepsKept stepFn) (hC : CloseProgressKept stepFn) :
    FactKeepsInv stepFn := by
  intro reaches s acts «at» mid post h hk hF hR
  obtain ⟨h', hc⟩ := acts_keep hE hME hW acts s [] h.base ⟨h.1.members, h.1.loadTasks.2.2⟩ hF
  have hI := close_inv hE hME hW (runActs stepFn s acts) «at» mid post h' hc
  have hX := close_inv_mid hE hME hW (runActs stepFn s acts) «at» mid post h' hc
  have hK' := hK s acts «at» mid post hk hF
  exact ⟨hI, hK', hC reaches (runActs stepFn s acts) «at» mid post h' hX hI hc hK' hR⟩

/-- **Guarantee 1 over a run**, from guarantee 1 over a fact: each fact keeps `InvL` and `Kept`, so every state the run
reaches is one the guarantee over a fact reads. -/
theorem run_keeps_progress_of {stepFn : State → Event → State × List Effect} (hF : FactKeepsProgress stepFn) :
    RunKeepsProgress stepFn := by
  have keep : ∀ (reaches : Notice → Prop) (facts : List (List Act × Core.Time × List Act × List Act)) (s : State),
      InvL s → Kept s → FactsOKL stepFn s facts → ∀ k, k ≤ facts.length → 0 < k →
        (∀ t n, NoticeOwed (runFacts stepFn s (facts.take k)) t n → reaches n) →
        Progressing reaches (runFacts stepFn s (facts.take k)) := by
    intro reaches facts
    induction facts with
    | nil =>
      intro s _ _ _ k hk h0
      have : k = 0 := by simpa using hk
      subst this
      exact absurd h0 (Nat.lt_irrefl 0)
    | cons f facts ih =>
      intro s h hk hok k hkl h0 hR
      obtain ⟨acts, «at», mid, post⟩ := f
      obtain ⟨hF1, hrest⟩ := hok
      cases k with
      | zero => exact absurd h0 (Nat.lt_irrefl 0)
      | succ k =>
        have hk' : k ≤ facts.length := by simpa using hkl
        cases k with
        | zero =>
          simpa [runFacts] using (hF reaches s acts «at» mid post h hk hF1 (by simpa [runFacts] using hR)).2.2
        | succ k =>
          have hfact := hF (fun _ => True) s acts «at» mid post h hk hF1 (fun _ _ _ => trivial)
          simpa [runFacts] using
            ih (factOf stepFn s acts «at» mid post) hfact.1 hfact.2.1 hrest (k + 1) hk' (Nat.succ_pos k)
              (by simpa [runFacts] using hR)
  intro reaches s facts h hk hok k hk0 hle hR
  exact keep reaches facts s h hk hok k hle hk0 hR

/-- The step preserves the joined-start conditions and the children-wait owner. -/
theorem memberEventsKeep_step : MemberEventsKeep step := by
  intro e s P h hm hp
  obtain ⟨⟨ha, hu, hkeys, hn, huc⟩, hOwner⟩ := hm
  have hChildren : HeldRelease.ChildrenHeldTaskAwaits s := by
    intro t ht hf
    exact Bool.noConfusion (hf.symm.trans (h.2.1.2.2.2.2.1 t ht).2.2.2)
  have hSnapshot : SnapshotMemberClauses s :=
    ⟨ha, ⟨hu, huc⟩, hkeys, hn, h.2.2.2.waitEmpty h.1.1.1, hChildren, hOwner⟩
  obtain ⟨ha, ⟨hu, huc⟩, hkeys, hn, -, -, hOwner⟩ :=
    HeldRelease.step_keeps_member_clauses s e hSnapshot h.1.1.1 h.1.2.1
      h.2.2.2.1 h.1.2.2.2.2.2.1 hp h.1.2.2.1
  exact ⟨⟨ha, hu, hkeys, hn, huc⟩, hOwner⟩

/-- **The copy's `step`**: guarantee 1 over a fact under the proof's invariant, from the event parts. The writes
(`writeKeeps`), `Kept` over a fact (`factKeepsKept_step`) and the close (`closeProgress_step`) are cited; each
`EventKeeps` is proved in `ProgressReport.lean`, `ProgressEvents.lean`, `ProgressSettle.lean` and
`ProgressEventsWhole.lean`. -/
theorem fact_keeps_progress_step_of (hR : EventKeeps step EventReport) (hD : EventKeeps step EventDelivered)
    (hP : EventKeeps step EventPullRequest) (hA : EventKeeps step EventAgentAvailable)
    (hW : EventKeeps step EventAwaitAgent) (hS : EventKeeps step EventSettle)
    (hT : EventKeeps step EventSettleStart) (hO : EventKeeps step EventWorkPoint) :
    FactKeepsInv step :=
  fact_keeps_progress_of (allEventsKeep_step hR hD hP hA hW hS hT hO) memberEventsKeep_step
    writeKeeps factKeepsKept_step closeProgress_step

end Progress
end Workflow

/-- info: 'Workflow.Progress.factKeepsKept_step' depends on axioms: [propext, sorryAx, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.Progress.factKeepsKept_step
/-- info: 'Workflow.Progress.fact_keeps_progress_of' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.Progress.fact_keeps_progress_of
/-- info: 'Workflow.Progress.run_keeps_progress_of' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.Progress.run_keeps_progress_of
/-- info: 'Workflow.Progress.memberEventsKeep_step' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.Progress.memberEventsKeep_step
/--
info: 'Workflow.Progress.fact_keeps_progress_step_of' depends on axioms: [propext, sorryAx, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms Workflow.Progress.fact_keeps_progress_step_of
