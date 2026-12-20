import Cores.Workflow.ProgressPassHead

/-!
# What a fact keeps besides the invariant (`Kept`, INFRA-6532)

Guarantee 1 (`ProgressStated.lean`) reads its start state through two invariants: `Inv` (`Progress.lean`: the input's
contract, no #10082 hold, every task's history, the running steps) and `Kept`, the invariants of the evidence and the
attesting tasks the close reads. Each part of `Kept` is kept by every core event, every engine write (`EngineWrite`),
every close and every fact, so a run that starts where it holds keeps it at every fact (`runFacts_kept`):

- `passReadHead`: every pass in the evidence records a read head (`ProgressPassHead.lean`). With it, no attester's
  coverage fails on an empty read head alone (`not_noReadHead`, `coverBad_eq`).
- `verifyingGuardIdle`: while a task verifies, every other task is done or passed, and the done-attester rerun, which
  the verifying guard skips (`rerunsDone`), would take no task (`VerifyingGuardIdle`). The rejoin rules need no part:
  while a task verifies the copy's rejoin holds a passed task waiting for that verifying (`waitVerifying`, LEGION's
  (B') of 2026-12-20 00:57:40Z), which the next move M10 reads, and no other task runs.

A write of #10082's engine review handler (`EngineWrite.reviewWrite`) and a write no constructor models
(`EngineWrite.unlisted`) admit any state: `write_passReadHead`'s two cases for them are `sorry`s named by the stall row
and the gap, so `factOf_kept` and `runFacts_kept` print `sorryAx`. `factOf_kept`'s `verifyingGuardIdle` is a `sorry` of
its own: no fact-level proof of it exists yet, and `EngineWrite.unlisted` admits a state that breaks it.

The record starts with no evidence and no task verifying, where `Kept` holds (`kept_empty`), and only the core's events
and the engine's writes change it (`Fact.lean`), so `Kept` of a loaded state is a fact of the record's history, as `Inv`
is.
-/

namespace Workflow
namespace Progress

/-- The done-attester rerun's test (`rerunsDone`, `Step.lean`) without its guard that no task verifies: a done task
that implements nothing, its join ready, its first attesting place a step, its own evidence stale, the issue in the
workflow. -/
def RerunsUnguarded (s : State) (t : Task) : Prop :=
  t.state = TaskDone ∧ implements t = false ∧ (joinInputs s.tasks t).2 = true ∧
    (stepAt t (firstAttesting t)).2 = true ∧ ownEvidenceStale s t = true ∧ s.outOfWorkflow = false

instance (s : State) (t : Task) : Decidable (RerunsUnguarded s t) := by unfold RerunsUnguarded; infer_instance

/-- While a task `v` verifies, every other task is done or passed, and the done-attester rerun's test, read without
its guard that skips it while a task verifies, holds of no task (`RerunsUnguarded`): a done attester whose inputs went
back is the stall the guard leaves (`VerifyingDoneInputs.pull_repass_breaks`). -/
def VerifyingGuardIdle (s : State) : Prop :=
  ∀ v ∈ s.tasks, v.state = TaskVerifying →
    (∀ u ∈ s.tasks, u.id ≠ v.id → u.state = TaskDone ∨ u.state = TaskPassed) ∧ ∀ t ∈ s.tasks, ¬ RerunsUnguarded s t

instance (s : State) : Decidable (VerifyingGuardIdle s) := by unfold VerifyingGuardIdle; infer_instance

/-- The invariants of the evidence and the attesting tasks a fact keeps besides `Inv`. -/
structure Kept (s : State) : Prop where
  passReadHead : PassReadHead s
  verifyingGuardIdle : VerifyingGuardIdle s

/-- A state with no evidence where no task verifies keeps `Kept`. -/
theorem kept_empty {s : State} (h : s.evidence = [])
    (hv : s.tasks.any (fun t => t.state == TaskVerifying) = false) : Kept s :=
  ⟨fun a ha => (by rw [h] at ha; cases ha), fun v hvm hvs => by
    have hany : (s.tasks.any fun t => t.state == TaskVerifying) = true :=
      List.any_eq_true.mpr ⟨v, hvm, by simp [hvs]⟩
    rw [hv] at hany
    exact absurd hany (by decide)⟩

/-- **Every fact keeps `Kept`.** -/
theorem factOf_kept {s : State} {acts : List Act} {«at» : Core.Time} {mid post : List Act} (h : Kept s)
    (hF : FactActs step «at» mid post s [] acts) : Kept (factOf step s acts «at» mid post) :=
  ⟨factOf_passReadHead h.passReadHead hF,
    -- GAP: `VerifyingGuardIdle` over a fact. Closed by: G1SE.DoneInputsProof's fact-level preservation, over the
    -- close (`closeFact`) with its premises `PassedHasRun` and `PassedAtRow`; a write `EngineWrite.unlisted` admits
    -- any state, so the fact-level form also rests on that gap (R-1, PG-W0).
    sorry⟩

/-- Every run of facts keeps `Kept`. -/
theorem runFacts_kept_all : ∀ (facts : List (List Act × Core.Time × List Act × List Act)) (s : State), Kept s →
    FactsOK step s facts → Kept (runFacts step s facts)
  | [], _, h, _ => h
  | (acts, «at», mid, post) :: facts, s, h, hok => by
    have hok' : FactActs step «at» mid post s [] acts ∧ FactsOK step (factOf step s acts «at» mid post) facts := hok
    rw [runFacts]
    exact runFacts_kept_all facts _ (factOf_kept h hok'.1) hok'.2

/-- **Every run of facts keeps `Kept`**, at each of its prefixes. -/
theorem runFacts_kept (facts : List (List Act × Core.Time × List Act × List Act)) (s : State) (k : Nat) (h : Kept s)
    (hok : FactsOK step s facts) : Kept (runFacts step s (facts.take k)) :=
  runFacts_kept_all _ s h (factsOK_take facts s k hok)

/-- info: 'Workflow.Progress.kept_empty' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms kept_empty
/-- info: 'Workflow.Progress.factOf_kept' depends on axioms: [propext, sorryAx, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms factOf_kept
/-- info: 'Workflow.Progress.runFacts_kept' depends on axioms: [propext, sorryAx, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms runFacts_kept

end Progress
end Workflow
