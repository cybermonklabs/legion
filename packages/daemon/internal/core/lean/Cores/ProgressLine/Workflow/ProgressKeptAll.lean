import Cores.ProgressLine.Workflow.ProgressKept
import Cores.ProgressLine.Workflow.ProgressHeads
import Cores.ProgressLine.Workflow.ProgressSelfCoveredStep9
import Cores.ProgressLine.Workflow.ProgressJoinedHeadWrites
import Cores.ProgressLine.Workflow.ProgressPullKeptFact

namespace ProgressLine
open _root_.Workflow

/-!
# The evidence's invariants and the loads a fact reads, together (INFRA-6532)

The guarantee (`ProgressStated.lean`) assumes of its start state, beside the invariant `Inv`, five invariants of the
evidence and the plan that every fact keeps, and of each fact the contracts of the loader and of the events it reads.

`KeptAll s`: `Kept` (every pass records a read head, no passed task merges; `ProgressKept.lean`); the issue out of the
workflow, or `Heads.HeadsKept` (every pass the plan reads records a head) or the ended state `Heads.EndedState` (every
task done or verifying, waiting for nothing, after an end of every task: the leave, the close on the checks, the end of
a change with no pull request; `ProgressHeads.lean`) with its sibling `Heads.StartsKept` (a started task's needs are
started tasks, a task that waits for its agent stands at a step; `ProgressHeads.lean`), that is `Heads.HeadsInv`;
`SelfFrame` (a passed task that implements holds its own current pass at each of its attesting places, inductively;
`ProgressSelfCoveredStep*.lean`); and the issue out of the workflow or `JoinedHead.JoinedHeadKept` (a task that
implements nothing, at its last step place an acceptance, has a joined head once it stands past its first join;
`ProgressJoinedHead.lean`, kept by every event, write and fact in `ProgressJoinedHeadWalk.lean` and
`ProgressJoinedHeadWrites.lean`). Out of the workflow a version is written and starts nothing, no core event takes the
issue back (`step_outOfWorkflow`), and `Progressing` reads no such issue (LEGION 2026-12-19 05:54:34Z).

`FactLoads stepFn s acts at mid post`: what a fact reads beside its contract `FactActs` (`Progress.lean`), each of the two
proofs' act contracts, and the shape of the lines the fact leaves:

- `FactActsN` (`ProgressSelfCoveredStep11.lean`): `FactActs` with, at each report, `ReportOK` at its input state, and
  after each write, `LoaderFrame` of its result (each loader contract `corerun/workflowcore/load.go` keeps at every
  load). `FactActsN.toFactActs` drops the extras.
- `ActsHeadsOf` for the acts, for the close's acts before its `AgentAvailable` and for those after it (`postHeads`;
  `Heads.ActsHeads` over the step function `stepFn`): each report
  of the step its task stands at (`Heads.ReportOfStep`), each own pull request event that moves an implementation names
  a head (`Heads.PullOfStep`), the rows after each write sorted (`Heads.RowsSorted`, `load.go:439-441`). Every engine
  write is admitted.
- `shapes`: each task of the fact's result has the line's shape (`Heads.Shape`): fewer than `2 ^ 62` steps, the step
  places first, implementation and attestation only at a step place, a step place at all, each step of its role's
  phase. A loader contract: the plan's line is its steps, then the retro, then the merge (`plan.Line`,
  `packages/daemon/internal/plan/plan.go:657-675`; `record.Line`, `record/plan.go:731-741` at 1f57adef;
  `corerun/workflowcore/line.go:34-43, 174-176`), each step of its role's phase (`plan.RunsAs`, `plan.go:554-561`).
- `pulls`, `closePulls` and `postPulls`: `ActsPullOf` for the acts and for the close's acts before and after its
  `AgentAvailable` (`ProgressPullKept.lean`): each report's
  row, read through its role's entry run at a role its task gives no place, of its task (`ReportOwnRun`); each own pull
  request event's state one the record writes (`PullRecorded`); after each write the pull request's state, the lines'
  merges and the open runs' roles as the loader reads them (`PullLoaded`).
- `readsCommit`: each report of the acts and of the close's acts whose read names a head names its commit as that head
  (`JoinedHead.ReadsCommit`, an input contract: `api/attestation.go:67`, `api/handoff.go:548, 576-581`). The acts after
  the `AgentAvailable` carry no report (`JHWalk.readsCommit_of_avail`).

`FactsLoads` is the same of each fact of a run, from the state the facts before it left.

`factOf_keptAll` and `runFacts_keptAll`: every fact, and every prefix of a run, keeps `KeptAll`. `excluded_of_stated`:
on a state in the workflow that keeps `Inv` and `KeptAll`, whose lines have the shape, the stated exclusions
(`Close.StatedExcluded`) give all of `Close.Excluded`: `NoMergeAtClosedPull` by `noMergeAtClosedPull_of_pullKept`,
`HeadsRecorded` by `Heads.headsRecorded_of_keptOrEnded`, `¬ OwnAttestationStale` and `¬ FailedAtHead` by
`SelfCovStep.excludes_of_frame`.
-/

namespace Workflow
namespace Progress

open Close (Excluded StatedExcluded)

/-- **The evidence's and the plan's invariants a fact keeps besides `Inv`.** -/
structure KeptAll (s : State) : Prop where
  kept : Kept s
  heads : s.outOfWorkflow = true ∨ Heads.HeadsKept s ∨ Heads.EndedState s
  starts : s.outOfWorkflow = true ∨ Heads.StartsKept s
  frame : SelfFrame s
  joinedHead : s.outOfWorkflow = true ∨ JoinedHead.JoinedHeadKept s
  pull : PullKept s

/-- `KeptAll`'s two heads fields are `Heads.HeadsInv`. -/
theorem KeptAll.headsInv {s : State} (h : KeptAll s) : Heads.HeadsInv s := by
  rcases h.heads with ho | hh
  · exact Or.inl ho
  · rcases h.starts with ho | hs
    · exact Or.inl ho
    · exact Or.inr ⟨hh, hs⟩

theorem heads_of_headsInv {s : State} (h : Heads.HeadsInv s) :
    (s.outOfWorkflow = true ∨ Heads.HeadsKept s ∨ Heads.EndedState s) ∧ (s.outOfWorkflow = true ∨ Heads.StartsKept s) :=
  h.elim (fun ho => ⟨Or.inl ho, Or.inl ho⟩) fun ⟨hh, hs⟩ => ⟨Or.inr hh, Or.inr hs⟩

/-- `Heads.ActsHeads` (`ProgressHeads.lean`) over a step function: what the heads' walk reads of a list of acts, from the
state `s` it is applied to. -/
def ActsHeadsOf (stepFn : State → Event → State × List Effect) : State → List Act → Prop
  | _, [] => True
  | s, .event e :: acts => (e.kind = EventReport → Heads.ReportOfStep s e.report) ∧
      (e.kind = EventPullRequest → Heads.PullOfStep s e.pullRequest) ∧ ActsHeadsOf stepFn (stepFn s e).1 acts
  | _, .write s' :: acts => Heads.RowsSorted s'.rows ∧ ActsHeadsOf stepFn s' acts

/-- `ActsHeadsOf step` is `Heads.ActsHeads`. -/
theorem actsHeadsOf_step : ∀ (s : State) (acts : List Act), ActsHeadsOf step s acts → Heads.ActsHeads s acts
  | _, [], _ => trivial
  | s, .event e :: acts, ⟨hR, hP, h⟩ => ⟨hR, hP, actsHeadsOf_step (step s e).1 acts h⟩
  | _, .write s' :: acts, ⟨hr, h⟩ => ⟨hr, actsHeadsOf_step s' acts h⟩

/-- **The loads a fact reads beside its contract `FactActs`**: its acts as `FactActsN` admits them, its acts and its
close's acts (before and after its `AgentAvailable`) as the heads' walk reads them, and the shape of each line it leaves
(a loader contract). -/
structure FactLoads (stepFn : State → Event → State × List Effect) (s : State) (acts : List Act) («at» : Core.Time)
    (mid post : List Act) : Prop where
  contract : FactActsN stepFn «at» mid post s [] acts
  heads : ActsHeadsOf stepFn s acts
  closeHeads : ActsHeadsOf stepFn (stepFn (runActs stepFn s acts) (NewSettle «at»)).1 mid
  postHeads : ActsHeadsOf stepFn (availOf stepFn (runActs stepFn s acts) «at» mid) post
  shapes : ∀ u ∈ (factOf stepFn s acts «at» mid post).tasks, Heads.Shape u
  pulls : ActsPullOf stepFn s acts
  closePulls : ActsPullOf stepFn (stepFn (runActs stepFn s acts) (NewSettle «at»)).1 mid
  postPulls : ActsPullOf stepFn (availOf stepFn (runActs stepFn s acts) «at» mid) post
  readsCommit : JoinedHead.ReadsCommit acts ∧ JoinedHead.ReadsCommit mid

/-- The loads of each fact of a run, from the state the facts before it left. -/
def FactsLoads (stepFn : State → Event → State × List Effect) :
    State → List (List Act × Core.Time × List Act × List Act) → Prop
  | _, [] => True
  | s, (acts, «at», mid, post) :: facts =>
    FactLoads stepFn s acts «at» mid post ∧ FactsLoads stepFn (factOf stepFn s acts «at» mid post) facts

/-- **Every fact keeps `KeptAll`**, from a state that keeps `Inv`. -/
theorem factOf_keptAll {s : State} {acts : List Act} {«at» : Core.Time} {mid post : List Act} (h : KeptAll s)
    (hL : FactLoads step s acts «at» mid post) : KeptAll (factOf step s acts «at» mid post) := by
  have hF := hL.contract.toFactActs
  have hN := h.frame.nodup
  have hH := Heads.factOf_headsKept h.headsInv hN hF (actsHeadsOf_step _ _ hL.heads)
    (actsHeadsOf_step _ _ hL.closeHeads) (actsHeadsOf_step _ _ hL.postHeads)
  have hJ := JHWalk.factOf_joinedHeadKept
    (h.joinedHead.imp id fun hj => ⟨hj, hN, hj.2.2.2.2.1, fun u hu => (h.frame.lines u hu).1⟩)
    h.headsInv hN hL.contract (actsHeadsOf_step _ _ hL.heads) (actsHeadsOf_step _ _ hL.closeHeads)
    (actsHeadsOf_step _ _ hL.postHeads) hL.readsCommit
  exact ⟨factOf_kept h.kept hN hF, (heads_of_headsInv hH.1).1, (heads_of_headsInv hH.1).2,
    SelfCovStep.factOf_selfFrame h.frame hL.contract, hJ.imp id And.left,
    PullKeptFact.factOf_pullKept h.pull hN hF (actsHeadsOf_step _ _ hL.heads) (actsHeadsOf_step _ _ hL.closeHeads)
      (actsHeadsOf_step _ _ hL.postHeads) hL.pulls hL.closePulls hL.postPulls⟩

/-- **Every prefix of a run of facts keeps `KeptAll`.** -/
theorem runFacts_keptAll :
    ∀ (facts : List (List Act × Core.Time × List Act × List Act)) (s : State) (k : Nat), KeptAll s →
      FactsLoads step s facts →
      KeptAll (runFacts step s (facts.take k))
  | [], _, k, h, _ => by rw [List.take_nil]; exact h
  | _ :: _, _, 0, h, _ => h
  | (acts, «at», mid, post) :: facts, s, k + 1, h, ⟨hL, hrest⟩ => by
    rw [List.take_succ_cons, runFacts]
    exact runFacts_keptAll facts _ k (factOf_keptAll h hL) hrest

/-- The lines of the state each fact of a run leaves have the shape (`FactLoads.shapes`). -/
theorem runFacts_shapes :
    ∀ (facts : List (List Act × Core.Time × List Act × List Act)) (s : State) (k : Nat), 0 < k →
      FactsLoads step s facts →
      k ≤ facts.length → ∀ u ∈ (runFacts step s (facts.take k)).tasks, Heads.Shape u
  | [], _, k, hk, _, hle => by simp at hle; omega
  | _ :: _, _, 0, hk, _, _ => absurd hk (Nat.lt_irrefl 0)
  | (acts, «at», mid, post) :: facts, s, k + 1, _, ⟨hL, hrest⟩, hle => by
    rw [List.take_succ_cons, runFacts]
    cases k with
    | zero => rw [List.take_zero, runFacts]; exact hL.shapes
    | succ k => exact runFacts_shapes facts _ (k + 1) (Nat.succ_pos k) hrest (by simpa using hle)

/-- The run's loads give its contract on each fact beside the loads (`FactsOKN`, `ProgressSelfCoveredStep11.lean`). -/
theorem FactsLoads.toFactsOKN :
    ∀ (facts : List (List Act × Core.Time × List Act × List Act)) (s : State), FactsLoads step s facts →
      FactsOKN step s facts
  | [], _, _ => trivial
  | (_acts, _at, _mid, _post) :: facts, _s, ⟨hL, hrest⟩ => ⟨hL.contract, FactsLoads.toFactsOKN facts _ hrest⟩

/-- **The stated exclusions give all of `Close.Excluded`** on a state in the workflow that keeps `Inv` and `KeptAll` and
whose lines have the shape: `NoMergeAtClosedPull` by `noMergeAtClosedPull_of_pullKept`, `HeadsRecorded` by
`Heads.headsRecorded_of_keptOrEnded` (an attesting task's plan attests, `Carried`), `¬ OwnAttestationStale` and
`¬ FailedAtHead` by `SelfCovStep.excludes_of_frame`. -/
theorem excluded_of_stated {s : State} (hI : Inv s) (h : KeptAll s) (hS : ∀ u ∈ s.tasks, Heads.Shape u)
    (hout : s.outOfWorkflow = false) (hX : StatedExcluded s) : Excluded s :=
  ⟨noMergeAtClosedPull_of_pullKept h.pull, (SelfCovStep.excludes_of_frame h.frame).1,
    (SelfCovStep.excludes_of_frame h.frame).2, hX.finishedAttesterUncovered, hX.workNotStanding,
    Heads.headsRecorded_of_keptOrEnded (h.heads.resolve_left (by rw [hout]; decide)) hS (Close.nodup_of_inv hI)
      fun t ht hA => (Close.carried_of_inv hI ht).2.2.2.1 (by rcases hA with h | ⟨-, h⟩ <;> simp [h])⟩

/-! ## Deciding the invariants and the loads on a concrete state

Each part of `KeptAll` and of `FactLoads` but the writes' (`EngineWrite`) is decidable, so a planted fault or a witness
decides them on its concrete states with `decide +kernel`. -/

namespace Heads

instance (x y : Row) : Decidable (RowBefore x y) := by unfold RowBefore; infer_instance
instance (rows : List Row) : Decidable (RowsSorted rows) := by unfold RowsSorted; infer_instance
instance (u : Task) : Decidable (Rows.ImplementsAtSteps u) := by unfold Rows.ImplementsAtSteps; infer_instance
instance (u : Task) : Decidable (AttestsAtSteps u) := by unfold AttestsAtSteps; infer_instance
instance (u : Task) : Decidable (StepsFirst u) := by unfold StepsFirst; infer_instance
instance (u : Task) : Decidable (HasStep u) := by unfold HasStep; infer_instance
instance (u : Task) : Decidable (PhaseRoles u) := by unfold PhaseRoles; infer_instance
instance (u : Task) : Decidable (Shape u) := by unfold Shape; infer_instance
instance (u : Task) (j : Nat) : Decidable (Records u j) := by unfold Records; infer_instance
instance (u : Task) (p : Int64) : Decidable (PastRecord u p) := by unfold PastRecord; infer_instance
instance (u : Task) : Decidable (Prem u) := by unfold Prem; infer_instance
instance (a : Bool) (u : Task) : Decidable (Good a u) := by unfold Good; infer_instance
instance (s : State) (u : Task) : Decidable (FailHeld s u) := by unfold FailHeld; infer_instance
instance (s : State) (u : Task) : Decidable (WaitOK s u) := by unfold WaitOK; infer_instance
instance (s : State) : Decidable (HeadsKept s) := by unfold HeadsKept; infer_instance
instance (s : State) (r : Report) : Decidable (ReportOfStep s r) := by unfold ReportOfStep; infer_instance
instance (s : State) (p : PullRequestEvent) : Decidable (PullOfStep s p) := by unfold PullOfStep; infer_instance

end Heads

instance (att : Bool) (t : Task) (p : Int64) : Decidable (AttAt att t p) := by unfold AttAt; infer_instance
instance (ev : List Attestation) (t : Task) (p : Int64) : Decidable (OwnAt ev t p) := by unfold OwnAt; infer_instance
instance (t : Task) (p : Int64) : Decidable (Behind t p) := by unfold Behind; infer_instance
instance (ev : List Attestation) (att : Bool) (t : Task) : Decidable (SelfClause ev att t) := by
  unfold SelfClause; infer_instance
instance (s : State) : Decidable (SelfCoveredInd s) := by unfold SelfCoveredInd; infer_instance
instance (tasks : List Task) : Decidable (LinesOK tasks) := by unfold LinesOK; infer_instance
instance (ev : List Attestation) : Decidable (EvSorted ev) := by unfold EvSorted; infer_instance
instance (l : List Input) : Decidable (InputsSorted l) := by unfold InputsSorted; infer_instance
instance (s : State) : Decidable (JoinedSorted s) := by unfold JoinedSorted; infer_instance

/-- `StepsFirst` (the walk's form) read over its two bounded indices. -/
instance (t : Task) : Decidable (StepsFirst t) :=
  decidable_of_iff (∀ k < t.line.length, ∀ j < k, isStepPlace t (Int64.ofNat (k + 1)) = true →
      isStepPlace t (Int64.ofNat (j + 1)) = true)
    ⟨fun h j k hjk hk => h k hk j hjk, fun h k hk j hjk => h j k hjk hk⟩

instance (s : State) : Decidable (SelfFrame s) :=
  decidable_of_iff ((s.tasks.map (·.id)).Nodup ∧ LinesOK s.tasks ∧ EvSorted s.evidence ∧ JoinedSorted s ∧
      SelfCoveredInd s ∧ ∀ t ∈ s.tasks, StepsFirst t)
    ⟨fun ⟨a, b, c, d, e, f⟩ => ⟨a, b, c, d, e, f⟩, fun ⟨a, b, c, d, e, f⟩ => ⟨a, b, c, d, e, f⟩⟩

instance (s : State) : Decidable (LoaderFrame s) := by unfold LoaderFrame; infer_instance

instance (s : State) : Decidable (PassReadHead s) := by unfold PassReadHead; infer_instance

instance (s : State) : Decidable (Kept s) :=
  decidable_of_iff (PassReadHead s ∧ PassedNoMerge s) ⟨fun ⟨a, b⟩ => ⟨a, b⟩, fun ⟨a, b⟩ => ⟨a, b⟩⟩

noncomputable instance (s : State) : Decidable (KeptAll s) :=
  decidable_of_iff (Kept s ∧ (s.outOfWorkflow = true ∨ Heads.HeadsKept s ∨ Heads.EndedState s) ∧
      (s.outOfWorkflow = true ∨ Heads.StartsKept s) ∧ SelfFrame s ∧
      (s.outOfWorkflow = true ∨ JoinedHead.JoinedHeadKept s) ∧ PullKept s)
    ⟨fun ⟨a, b, c, d, e, f⟩ => ⟨a, b, c, d, e, f⟩, fun ⟨a, b, c, d, e, f⟩ => ⟨a, b, c, d, e, f⟩⟩

end Progress

namespace SelfCovStep

instance (s : State) (r : Report) (t : Task) : Decidable (ReportFreshAt s r t) := by
  unfold ReportFreshAt; infer_instance
instance (s : State) (r : Report) : Decidable (ReportFresh s r) := by unfold ReportFresh; infer_instance
instance (s : State) (r : Report) : Decidable (ReportOfStep s r) := by unfold ReportOfStep; infer_instance
instance (s : State) (r : Report) : Decidable (ReportServing s r) := by unfold ReportServing; infer_instance
instance (r : Report) : Decidable (ReadSorted r) := by unfold ReadSorted; infer_instance
instance (s : State) (r : Report) : Decidable (ReportOK s r) :=
  decidable_of_iff (ReportFresh s r ∧ ReportOfStep s r ∧ ReportServing s r ∧ ReadSorted r)
    ⟨fun ⟨a, b, c, d⟩ => ⟨a, b, c, d⟩, fun ⟨a, b, c, d⟩ => ⟨a, b, c, d⟩⟩

end SelfCovStep

end Workflow

/-- info: 'ProgressLine.Workflow.Progress.actsHeadsOf_step' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms _root_.ProgressLine.Workflow.Progress.actsHeadsOf_step
/-- info: 'ProgressLine.Workflow.Progress.factOf_keptAll' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms _root_.ProgressLine.Workflow.Progress.factOf_keptAll
/-- info: 'ProgressLine.Workflow.Progress.runFacts_keptAll' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms _root_.ProgressLine.Workflow.Progress.runFacts_keptAll
/-- info: 'ProgressLine.Workflow.Progress.runFacts_shapes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms _root_.ProgressLine.Workflow.Progress.runFacts_shapes
/-- info: 'ProgressLine.Workflow.Progress.excluded_of_stated' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms _root_.ProgressLine.Workflow.Progress.excluded_of_stated

end ProgressLine
