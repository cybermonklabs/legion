import Cores.Workflow.ProgressSelfCoveredStep9
import Cores.Workflow.ProgressSelfCovered

/-!
# The inductive form of `SelfCovered`: what it gives `SelfCovered`, and its contracts as `ProgressSelfCovered.lean` states
them (INFRA-6532)

`selfCovered_of_ind`: `SelfCoveredInd` (with distinct task ids) gives `SelfCovered`; with `runFacts_selfFrame`, every
state a run of facts reaches from a `SelfFrame` state is `SelfCovered` (`runFacts_selfCovered`). The contracts this
proof copies are the same text as `ProgressSelfCovered.lean`'s (`reportFresh_iff`, `moveFields_iff`, `loaderFrame_iff`).
-/

namespace Workflow

namespace Progress

/-- **`SelfCoveredInd` gives `SelfCovered`** (with distinct task ids): a passed task that implements has every place of
its line behind it, so its own current pass at each place its attestation reads. -/
theorem selfCovered_of_ind {s : State} (hN : (s.tasks.map (·.id)).Nodup) (hI : SelfCoveredInd s) :
    SelfCovered s := by
  intro t ht himp hp k hk _ id hid
  obtain ⟨rfl, ha⟩ := SelfCovStep.mem_attested himp hid
  have ho := (hI t ht himp).1 k hk ha (Or.inl hp)
  refine ⟨ho.1, ?_, ho.2.2⟩
  rw [SelfCovStep.taskOf_mem hN ht]
  exact ho.2.1

/-- **Every state a run of facts reaches from a `SelfFrame` state is `SelfCovered`.** -/
theorem runFacts_selfCovered (facts : List (List Act × Core.Time × List Act)) (s : State) (h : SelfFrame s)
    (hok : FactsOKN step s facts) : SelfCovered (runFacts step s facts) :=
  let hF := SelfCovStep.runFacts_selfFrame facts s h hok
  selfCovered_of_ind hF.nodup hF.ind

theorem reportFresh_iff (s : State) (r : Report) : SelfCovStep.ReportFresh s r ↔ ReportFresh s r := Iff.rfl

theorem moveFields_iff (s : State) (i : Nat) (t : Task) : MoveFieldsN s i t ↔ EngineMoveFields s i t := Iff.rfl

theorem loaderFrame_iff (s : State) :
    LoaderFrame s ↔ AttestingShape s ∧ EvidenceSorted s ∧ JoinedSorted s ∧ ∀ t ∈ s.tasks, StepsFirst t := Iff.rfl

end Progress

end Workflow

/-- info: 'Workflow.Progress.selfCovered_of_ind' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.Progress.selfCovered_of_ind
/-- info: 'Workflow.Progress.runFacts_selfCovered' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.Progress.runFacts_selfCovered
