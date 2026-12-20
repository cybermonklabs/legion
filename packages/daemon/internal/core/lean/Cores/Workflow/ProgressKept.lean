import Cores.Workflow.ProgressPassHead
import Cores.Workflow.LoadedKept

/-!
# What a fact keeps besides the invariant (`Kept`, INFRA-6532)

Guarantee 1 (`ProgressStated.lean`) reads its start state through two invariants: `Inv` (`Progress.lean`: the input's
contract, no #10082 hold, every task's history, the running steps) and `Kept`, the invariants of the evidence the close
reads and the loader's contracts a fact carries. Each part of `Kept` is kept by every core event, every engine write
(`EngineWrite`), every close and every fact, so a run that starts where it holds keeps it at every fact
(`runFacts_kept`):

- `passReadHead`: every pass in the evidence records a read head (`ProgressPassHead.lean`). With it, no attester's
  coverage fails on an empty read head alone (`not_noReadHead`, `coverBad_eq`).
- `distinctTasks`, `implementerSteps`, `completionsCompleted`, `linesBounded`: distinct task ids, every implementing
  step the Implementer's, every kept completion completed (`LoadedPlan.lean`), and every line shorter than `2 ^ 62`
  steps (`Rows.Contract`), kept by `LoadedKept.lean`.

A write no constructor models (`EngineWrite.unlisted`) admits any state: each part's case for it is a `sorry` named by
the gap, so `factOf_kept` and `runFacts_kept` print `sorryAx`.

The record starts with no evidence, its tasks and rows as the loader gives them, where `Kept` holds (`kept_empty`), and
only the core's events and the engine's writes change it (`Fact.lean`), so `Kept` of a loaded state is a fact of the
record's history, as `Inv` is.
-/

namespace Workflow
namespace Progress

/-- The invariants of the evidence and the loader's contracts a fact keeps besides `Inv`. -/
structure Kept (s : State) : Prop where
  passReadHead : PassReadHead s
  distinctTasks : C5Frames.DistinctTasks s
  implementerSteps : ImplementerSteps s
  completionsCompleted : CompletionsCompleted s
  linesBounded : ∀ u ∈ s.tasks, u.line.length < 2 ^ 62

theorem Kept.loaded {s : State} (h : Kept s) : Loaded s :=
  ⟨h.distinctTasks, h.implementerSteps, h.completionsCompleted, h.linesBounded⟩

instance (s : State) : Decidable (Kept s) :=
  have : Decidable (PassReadHead s) := by unfold PassReadHead; infer_instance
  decidable_of_iff (PassReadHead s ∧ Loaded s)
    ⟨fun h => ⟨h.1, h.2.1, h.2.2.1, h.2.2.2.1, h.2.2.2.2⟩, fun h => ⟨h.passReadHead, h.loaded⟩⟩

/-- A state with no evidence whose tasks and rows meet the loader's contracts keeps `Kept`. -/
theorem kept_empty {s : State} (h : s.evidence = []) (hl : Loaded s) : Kept s :=
  ⟨fun a ha => (by rw [h] at ha; cases ha), hl.1, hl.2.1, hl.2.2.1, hl.2.2.2⟩

/-- **Every fact keeps `Kept`.** -/
theorem factOf_kept {s : State} {acts : List Act} {«at» : Core.Time} {mid post : List Act} (h : Kept s)
    (hF : FactActs step «at» mid post s [] acts) : Kept (factOf step s acts «at» mid post) :=
  have hl := factOf_loaded h.loaded hF
  ⟨factOf_passReadHead h.passReadHead hF, hl.1, hl.2.1, hl.2.2.1, hl.2.2.2⟩

/-- **Every run of facts keeps `Kept`**, at each of its prefixes. -/
theorem runFacts_kept (facts : List (List Act × Core.Time × List Act × List Act)) (s : State) (k : Nat) (h : Kept s)
    (hok : FactsOK step s facts) : Kept (runFacts step s (facts.take k)) :=
  have hl := runFacts_loaded _ s h.loaded (factsOK_take facts s k hok)
  ⟨runFacts_take_passReadHead facts s k h.passReadHead hok, hl.1, hl.2.1, hl.2.2.1, hl.2.2.2⟩

/-- info: 'Workflow.Progress.kept_empty' does not depend on any axioms -/
#guard_msgs in #print axioms kept_empty
/-- info: 'Workflow.Progress.factOf_kept' depends on axioms: [propext, sorryAx, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms factOf_kept
/-- info: 'Workflow.Progress.runFacts_kept' depends on axioms: [propext, sorryAx, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms runFacts_kept

end Progress
end Workflow
