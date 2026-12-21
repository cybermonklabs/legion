import Cores.Workflow.ProgressPassHead

/-!
# What a fact keeps besides the invariant (`Kept`, INFRA-6532)

Guarantee 1 (`ProgressStated.lean`) reads its start state through two invariants: `Inv` (`Progress.lean`: the input's
contract, no #10082 hold, every task's history, the running steps) and `Kept`, the invariants of the evidence the close
reads. Each part of `Kept` is kept by every core event, every engine write (`EngineWrite`), every close and every fact,
so a run that starts where it holds keeps it at every fact (`runFacts_kept`):

- `passReadHead`: every pass in the evidence records a read head (`ProgressPassHead.lean`). With it, no attester's
  coverage fails on an empty read head alone (`not_noReadHead`, `coverBad_eq`).

A write of #10082's engine review handler (`EngineWrite.reviewWrite`) and a write no constructor models
(`EngineWrite.unlisted`) admit any state: `write_passReadHead`'s two cases for them are `sorry`s named by the stall row
and the gap, so `factOf_kept` and `runFacts_kept` print `sorryAx`.

The record starts with no evidence, where `Kept` holds (`kept_empty`), and only the core's events and the engine's
writes change it (`Fact.lean`), so `Kept` of a loaded state is a fact of the record's history, as `Inv` is.
-/

namespace Workflow
namespace Progress

/-- The invariants of the evidence a fact keeps besides `Inv`. -/
structure Kept (s : State) : Prop where
  passReadHead : PassReadHead s

/-- A state with no evidence keeps `Kept`. -/
theorem kept_empty {s : State} (h : s.evidence = []) : Kept s :=
  ⟨fun a ha => by rw [h] at ha; cases ha⟩

/-- **Every fact keeps `Kept`.** -/
theorem factOf_kept {s : State} {acts : List Act} {«at» : Core.Time} {mid post : List Act} (h : Kept s)
    (hF : FactActs step «at» mid post s [] acts) : Kept (factOf step s acts «at» mid post) :=
  ⟨factOf_passReadHead h.passReadHead hF⟩

/-- **Every run of facts keeps `Kept`**, at each of its prefixes. -/
theorem runFacts_kept (facts : List (List Act × Core.Time × List Act × List Act)) (s : State) (k : Nat) (h : Kept s)
    (hok : FactsOK step s facts) : Kept (runFacts step s (facts.take k)) :=
  ⟨runFacts_take_passReadHead facts s k h.passReadHead hok⟩

/-- info: 'Workflow.Progress.kept_empty' does not depend on any axioms -/
#guard_msgs in #print axioms kept_empty
/-- info: 'Workflow.Progress.factOf_kept' depends on axioms: [propext, sorryAx, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms factOf_kept
/-- info: 'Workflow.Progress.runFacts_kept' depends on axioms: [propext, sorryAx, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms runFacts_kept

end Progress
end Workflow
