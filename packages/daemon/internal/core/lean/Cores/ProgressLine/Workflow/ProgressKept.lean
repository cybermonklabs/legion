import Cores.ProgressLine.Workflow.ProgressPassHead
import Cores.ProgressLine.Workflow.ProgressPassedNoMerge

namespace ProgressLine
open _root_.Workflow

/-!
# What a fact keeps besides the invariant (`Kept`, INFRA-6532)

The progress guarantee (`ProgressStated.lean`) reads its start state through two invariants: `Inv` (`Progress.lean`:
the input's contract, no #10082 hold, every task's history, the running steps) and `Kept`, the invariants of the
evidence and the tasks that some exclusions of the close fall to. Each part of `Kept` is kept by every core event, every
engine write (`EngineWrite`), every close and every fact, so a run that starts where it holds keeps it at every fact
(`runFacts_kept`):

- `passReadHead`: every pass in the evidence records a read head (`ProgressPassHead.lean`). With it, the close's
  exclusion `OwnAttestationStale` loses the case of a current pass with read head `""` (`not_noReadHead`).
- `passedNoMerge`: no passed task merges (`ProgressPassedNoMerge.lean`): the copy passes a task only through a move that
  gives a merging task done, and the engine's moves to passed take a task that does not merge. With it, the close's
  exclusion `MergeMissingAttestationHead` (a passed merge task) holds of no state a fact reaches (`no_passed_merge`).

The record starts with no evidence and no passed task, where `Kept` holds (`kept_empty`), and only the core's events and
the engine's writes change it (`Fact.lean`), so `Kept` of a loaded state is a fact of the record's history, as `Inv` is.
-/

namespace Workflow
namespace Progress

/-- The invariants of the evidence and the tasks a fact keeps besides `Inv`. -/
structure Kept (s : State) : Prop where
  passReadHead : PassReadHead s
  passedNoMerge : PassedNoMerge s

/-- A state with no evidence and no passed task that merges keeps `Kept`. -/
theorem kept_empty {s : State} (h : s.evidence = []) (hP : PassedNoMerge s) : Kept s :=
  ⟨fun a ha => (by rw [h] at ha; cases ha), hP⟩

/-- **Every fact keeps `Kept`**, from a state whose task ids are distinct (as `Inv`'s contract gives). -/
theorem factOf_kept {s : State} {acts : List Act} {«at» : Core.Time} {mid post : List Act} (h : Kept s)
    (hN : (s.tasks.map (·.id)).Nodup) (hF : FactActs step «at» mid post s [] acts) :
    Kept (factOf step s acts «at» mid post) :=
  ⟨factOf_passReadHead h.passReadHead hF, (factOf_passedNoMerge hN h.passedNoMerge hF).1⟩

/-- **Every run of facts keeps `Kept`**, at each of its prefixes, from a state whose task ids are distinct. -/
theorem runFacts_kept (facts : List (List Act × Core.Time × List Act × List Act)) (s : State) (k : Nat) (h : Kept s)
    (hN : (s.tasks.map (·.id)).Nodup) (hok : FactsOK step s facts) : Kept (runFacts step s (facts.take k)) :=
  ⟨runFacts_take_passReadHead facts s k h.passReadHead hok,
    runFacts_take_passedNoMerge facts s k hN h.passedNoMerge hok⟩

/-- info: 'ProgressLine.Workflow.Progress.kept_empty' does not depend on any axioms -/
#guard_msgs in #print axioms kept_empty
/-- info: 'ProgressLine.Workflow.Progress.factOf_kept' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms factOf_kept
/-- info: 'ProgressLine.Workflow.Progress.runFacts_kept' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms runFacts_kept

end Progress
end Workflow

end ProgressLine
