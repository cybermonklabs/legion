import Cores.Workflow.ProgressKept
import Cores.Workflow.ProgressHeads
import Cores.Workflow.ProgressSelfCoveredStep9

/-!
# The evidence's invariants and the loads a fact reads, together (INFRA-6532)

The guarantee (`ProgressStated.lean`) assumes of its start state, beside the invariant `Inv`, three invariants of the
evidence and the plan that every fact keeps, and of each fact the contracts of the loader and of the events it reads.

`KeptAll s`: `Kept` (every pass records a read head, no passed task merges; `ProgressKept.lean`), `Heads.HeadsKept`
(every pass the plan reads records a head; `ProgressHeads.lean`) and `SelfFrame` (a passed task that implements holds
its own current pass at each of its attesting places, inductively; `ProgressSelfCoveredStep*.lean`).

`FactLoads stepFn s acts at mid`: what a fact reads beside its contract `FactActs` (`Progress.lean`), each of the two
proofs' act contracts, and the shape of the lines the fact leaves:

- `FactActsN` (`ProgressSelfCoveredStep11.lean`): `FactActs` with, at each report, `ReportOK` at its input state, and
  after each write, `LoaderFrame` of its result (each loader contract `corerun/workflowcore/load.go` keeps at every
  load). `FactActsN.toFactActs` drops the extras.
- `ActsHeadsOf` for the acts and for the close's acts (`Heads.ActsHeads` over the step function `stepFn`): each report
  of the step its task stands at (`Heads.ReportOfStep`), each own pull request event that moves an implementation names
  a head (`Heads.PullOfStep`), each write narrowed (`Heads.HeadsNarrowed`), the rows after each write sorted
  (`Heads.RowsSorted`, `load.go:439-441`).
- `shapes`: each task of the fact's result has the line's shape (`Heads.Shape`): fewer than `2 ^ 62` steps, the step
  places first, implementation and attestation only at a step place, a step place at all, each step of its role's
  phase. A loader contract: the plan's line is its steps, then the retro, then the merge (`plan.Line`,
  `packages/daemon/internal/plan/plan.go:657-675`; `record.Line`, `record/plan.go:731-741`;
  `corerun/workflowcore/line.go:34-43, 174-176`), each step of its role's phase (`plan.RunsAs`, `plan.go:554-561`).

`FactsLoads` is the same of each fact of a run, from the state the facts before it left.

`factOf_keptAll` and `runFacts_keptAll`: every fact, and every prefix of a run, keeps `KeptAll`. `excluded_of_stated`:
on a state that keeps `Inv` and `KeptAll`, whose lines have the shape, the stated exclusions (`Close.StatedExcluded`)
give all of `Close.Excluded`: `HeadsRecorded` by `Heads.headsRecorded_of_inv`, `¬ OwnAttestationStale` and
`¬ FailedAtHead` by `SelfCovStep.excludes_of_frame`.
-/

namespace Workflow
namespace Progress

open Close (Excluded StatedExcluded)

/-- **The evidence's and the plan's invariants a fact keeps besides `Inv`.** -/
structure KeptAll (s : State) : Prop where
  kept : Kept s
  heads : Heads.HeadsKept s
  frame : SelfFrame s

/-- A write from `s` to `s'`, where it is a replan (`EngineWrite.replan`: `s'` is `s` with new tasks, rows and plan
roles), keeps each failure the heads' walk holds (`Heads.ReplanKeepsFails`): the one write `Heads.HeadsNarrowed`
narrows by a premise. -/
def ReplanOK (s s' : State) : Prop :=
  ∀ tasks rows planRoles, s' = { s with tasks, rows, planRoles } → Heads.ReplanKeepsFails s tasks rows planRoles

/-- `ReplanOK` of a concrete write: the replan's premise at the written tasks, rows and plan roles. -/
theorem replanOK_of {s s' : State} (h : Heads.ReplanKeepsFails s s'.tasks s'.rows s'.planRoles) : ReplanOK s s' := by
  intro tasks rows planRoles he
  have ht : s'.tasks = tasks := by rw [he]
  have hr : s'.rows = rows := by rw [he]
  have hp : s'.planRoles = planRoles := by rw [he]
  rw [← ht, ← hr, ← hp]
  exact h

/-- `ts` is `s`'s tasks each ended as `EngineWrite.endTasks` ends them: done, waiting for nothing, but the merging
task of an ended change (`leave = false`) verifying. -/
def EndedTasks (s : State) (ts : List Task) (leave : Bool) : Prop :=
  ts.length = s.tasks.length ∧ ∀ k < s.tasks.length, ts.getD k default =
    { taskAt s k with state := (if leave = false ∧ merges (taskAt s k) = true then TaskVerifying else TaskDone),
                      wait := "" }

instance (s : State) (ts : List Task) (leave : Bool) : Decidable (EndedTasks s ts leave) := by
  unfold EndedTasks; infer_instance

/-- A write from `s` to `s'` is no end of every task (`EngineWrite.endTasks`: `s'` is `s` with its tasks ended,
`EndedTasks`, and out of the workflow where it leaves), which `Heads.HeadsNarrowed` does not narrow yet. -/
def NotEndTasks (s s' : State) : Prop :=
  ∀ ts leave, s' = { s with tasks := ts, outOfWorkflow := leave || s.outOfWorkflow } → ¬ EndedTasks s ts leave

/-- `NotEndTasks` of a concrete write: the written tasks are not every task ended, whether or not it leaves. -/
theorem notEndTasks_of {s s' : State} (h : ∀ leave, ¬ EndedTasks s s'.tasks leave) : NotEndTasks s s' := by
  intro ts leave he
  have ht : s'.tasks = ts := by rw [he]
  rw [← ht]
  exact h leave

/-- What the heads' walk asks of a write: a replan keeps the failures it holds (`ReplanOK`), and it is no end of every
task (`NotEndTasks`). -/
def WriteNarrowed (s s' : State) : Prop := ReplanOK s s' ∧ NotEndTasks s s'

/-- `WriteNarrowed` of a concrete write, from its two concrete premises (each decidable on a concrete state). -/
theorem writeNarrowed_of {s s' : State} (hr : Heads.ReplanKeepsFails s s'.tasks s'.rows s'.planRoles)
    (he : ∀ leave, ¬ EndedTasks s s'.tasks leave) : WriteNarrowed s s' :=
  ⟨replanOK_of hr, notEndTasks_of he⟩

/-- Every engine write `WriteNarrowed` admits is narrowed as `Heads.HeadsNarrowed` reads it: each constructor of the
write but `replan` and `endTasks` is narrowed as it stands (its premises are the write's own); `replan` by
`ReplanOK`; `endTasks` is excluded. -/
theorem headsNarrowed_of {s s' : State} {Q R : List (String × Int64)} (hw : EngineWrite s s' Q R)
    (hn : WriteNarrowed s s') : Heads.HeadsNarrowed hw := by
  obtain ⟨hr, he⟩ := hn
  cases hw
  case readAnswer => apply Heads.HeadsNarrowed.readAnswer <;> assumption
  case joinAnswer => apply Heads.HeadsNarrowed.joinAnswer <;> assumption
  case startRun => apply Heads.HeadsNarrowed.startRun <;> assumption
  case runEnd => apply Heads.HeadsNarrowed.runEnd <;> assumption
  case gitHub => apply Heads.HeadsNarrowed.gitHub <;> assumption
  case snapshot => apply Heads.HeadsNarrowed.snapshot <;> assumption
  case ancestry => apply Heads.HeadsNarrowed.ancestry <;> assumption
  case engineMove => apply Heads.HeadsNarrowed.engineMove <;> assumption
  case wanted => apply Heads.HeadsNarrowed.wanted
  case endTasks ts leave h1 h2 => exact absurd ⟨h1, h2⟩ (he ts leave rfl)
  case reviewHandler => apply Heads.HeadsNarrowed.reviewHandler <;> assumption
  case roundSettle => apply Heads.HeadsNarrowed.roundSettle <;> assumption
  case moved => apply Heads.HeadsNarrowed.moved <;> assumption
  case closeHeldWrite => apply Heads.HeadsNarrowed.closeHeldWrite
  case tell => apply Heads.HeadsNarrowed.tell <;> assumption
  case waitAttest => apply Heads.HeadsNarrowed.waitAttest <;> assumption
  case passHead => apply Heads.HeadsNarrowed.passHead <;> assumption
  case joinAgain => apply Heads.HeadsNarrowed.joinAgain <;> assumption
  case readyJoin => apply Heads.HeadsNarrowed.readyJoin <;> assumption
  case runStarted => apply Heads.HeadsNarrowed.runStarted <;> assumption
  case signedOff => apply Heads.HeadsNarrowed.signedOff <;> assumption
  case signOffTaken => apply Heads.HeadsNarrowed.signOffTaken <;> assumption
  case retroOpens => apply Heads.HeadsNarrowed.retroOpens <;> assumption
  case rowWrite => apply Heads.HeadsNarrowed.rowWrite <;> assumption
  case replan => apply Heads.HeadsNarrowed.replan <;> first | exact hr _ _ _ rfl | assumption
  case newRun => apply Heads.HeadsNarrowed.newRun <;> assumption
  case readmitCarried => apply Heads.HeadsNarrowed.readmitCarried <;> assumption
  case treeClear => apply Heads.HeadsNarrowed.treeClear <;> assumption
  case owner => apply Heads.HeadsNarrowed.owner
  case tree => apply Heads.HeadsNarrowed.tree
  case treeWaits => apply Heads.HeadsNarrowed.treeWaits
  case childrenWaitEnd => apply Heads.HeadsNarrowed.childrenWaitEnd <;> assumption
  case defaultPlanAtClose => apply Heads.HeadsNarrowed.defaultPlanAtClose <;> assumption
  case joinUnqueue => apply Heads.HeadsNarrowed.joinUnqueue <;> assumption

/-- `Heads.ActsHeads` (`ProgressHeads.lean`) over a step function: what the heads' walk reads of a list of acts, from the
state `s` it is applied to; a write's narrowing as `WriteNarrowed`. -/
def ActsHeadsOf (stepFn : State → Event → State × List Effect) : State → List Act → Prop
  | _, [] => True
  | s, .event e :: acts => (e.kind = EventReport → Heads.ReportOfStep s e.report) ∧
      (e.kind = EventPullRequest → Heads.PullOfStep s e.pullRequest) ∧ ActsHeadsOf stepFn (stepFn s e).1 acts
  | s, .write s' :: acts => WriteNarrowed s s' ∧ Heads.RowsSorted s'.rows ∧ ActsHeadsOf stepFn s' acts

/-- `ActsHeadsOf step` gives `Heads.ActsHeads`: each write it admits is narrowed (`headsNarrowed_of`). -/
theorem actsHeadsOf_step : ∀ (s : State) (acts : List Act), ActsHeadsOf step s acts → Heads.ActsHeads s acts
  | _, [], _ => trivial
  | s, .event e :: acts, ⟨hR, hP, h⟩ => ⟨hR, hP, actsHeadsOf_step (step s e).1 acts h⟩
  | _, .write s' :: acts, ⟨hn, hr, h⟩ => ⟨fun _ _ hw => headsNarrowed_of hw hn, hr, actsHeadsOf_step s' acts h⟩

/-- **The loads a fact reads beside its contract `FactActs`**: its acts as `FactActsN` admits them, its acts and its
close's acts as the heads' walk reads them, and the shape of each line it leaves (a loader contract). -/
structure FactLoads (stepFn : State → Event → State × List Effect) (s : State) (acts : List Act) («at» : Core.Time)
    (mid : List Act) : Prop where
  contract : FactActsN stepFn «at» mid s [] acts
  heads : ActsHeadsOf stepFn s acts
  closeHeads : ActsHeadsOf stepFn (stepFn (runActs stepFn s acts) (NewSettle «at»)).1 mid
  shapes : ∀ u ∈ (factOf stepFn s acts «at» mid).tasks, Heads.Shape u

/-- The loads of each fact of a run, from the state the facts before it left. -/
def FactsLoads (stepFn : State → Event → State × List Effect) : State → List (List Act × Core.Time × List Act) → Prop
  | _, [] => True
  | s, (acts, «at», mid) :: facts =>
    FactLoads stepFn s acts «at» mid ∧ FactsLoads stepFn (factOf stepFn s acts «at» mid) facts

/-- **Every fact keeps `KeptAll`**, from a state that keeps `Inv`. -/
theorem factOf_keptAll {s : State} {acts : List Act} {«at» : Core.Time} {mid : List Act} (h : KeptAll s)
    (hL : FactLoads step s acts «at» mid) : KeptAll (factOf step s acts «at» mid) := by
  have hF := hL.contract.toFactActs
  have hN := h.frame.nodup
  exact ⟨factOf_kept h.kept hN hF,
    (Heads.factOf_headsKept h.heads hN hF (actsHeadsOf_step _ _ hL.heads) (actsHeadsOf_step _ _ hL.closeHeads)).1,
    SelfCovStep.factOf_selfFrame h.frame hL.contract⟩

/-- **Every prefix of a run of facts keeps `KeptAll`.** -/
theorem runFacts_keptAll :
    ∀ (facts : List (List Act × Core.Time × List Act)) (s : State) (k : Nat), KeptAll s → FactsLoads step s facts →
      KeptAll (runFacts step s (facts.take k))
  | [], _, k, h, _ => by rw [List.take_nil]; exact h
  | _ :: _, _, 0, h, _ => h
  | (acts, «at», mid) :: facts, s, k + 1, h, ⟨hL, hrest⟩ => by
    rw [List.take_succ_cons, runFacts]
    exact runFacts_keptAll facts _ k (factOf_keptAll h hL) hrest

/-- The lines of the state each fact of a run leaves have the shape (`FactLoads.shapes`). -/
theorem runFacts_shapes :
    ∀ (facts : List (List Act × Core.Time × List Act)) (s : State) (k : Nat), 0 < k → FactsLoads step s facts →
      k ≤ facts.length → ∀ u ∈ (runFacts step s (facts.take k)).tasks, Heads.Shape u
  | [], _, k, hk, _, hle => by simp at hle; omega
  | _ :: _, _, 0, hk, _, _ => absurd hk (Nat.lt_irrefl 0)
  | (acts, «at», mid) :: facts, s, k + 1, _, ⟨hL, hrest⟩, hle => by
    rw [List.take_succ_cons, runFacts]
    cases k with
    | zero => rw [List.take_zero, runFacts]; exact hL.shapes
    | succ k => exact runFacts_shapes facts _ (k + 1) (Nat.succ_pos k) hrest (by simpa using hle)

/-- The run's loads give its contract on each fact beside the loads (`FactsOKN`, `ProgressSelfCoveredStep11.lean`). -/
theorem FactsLoads.toFactsOKN :
    ∀ (facts : List (List Act × Core.Time × List Act)) (s : State), FactsLoads step s facts → FactsOKN step s facts
  | [], _, _ => trivial
  | (_acts, _at, _mid) :: facts, _s, ⟨hL, hrest⟩ => ⟨hL.contract, FactsLoads.toFactsOKN facts _ hrest⟩

/-- **The stated exclusions give all of `Close.Excluded`** on a state that keeps `Inv` and `KeptAll` and whose lines
have the shape: `HeadsRecorded` by `Heads.headsRecorded_of_inv`, `¬ OwnAttestationStale` and `¬ FailedAtHead` by
`SelfCovStep.excludes_of_frame`. -/
theorem excluded_of_stated {s : State} (hI : Inv s) (h : KeptAll s) (hS : ∀ u ∈ s.tasks, Heads.Shape u)
    (hX : StatedExcluded s) : Excluded s :=
  ⟨hX.mergeAtClosedPull, (SelfCovStep.excludes_of_frame h.frame).1, (SelfCovStep.excludes_of_frame h.frame).2,
    hX.finishedAttesterUncovered, hX.workNotStanding, Heads.headsRecorded_of_inv hI hS h.heads⟩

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
instance (s : State) (tasks : List Task) (rows : List Row) (planRoles : List String) :
    Decidable (ReplanKeepsFails s tasks rows planRoles) := by unfold ReplanKeepsFails; infer_instance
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

instance (s : State) : Decidable (KeptAll s) :=
  decidable_of_iff (Kept s ∧ Heads.HeadsKept s ∧ SelfFrame s)
    ⟨fun ⟨a, b, c⟩ => ⟨a, b, c⟩, fun ⟨a, b, c⟩ => ⟨a, b, c⟩⟩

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

/-- info: 'Workflow.Progress.actsHeadsOf_step' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.Progress.actsHeadsOf_step
/-- info: 'Workflow.Progress.factOf_keptAll' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.Progress.factOf_keptAll
/-- info: 'Workflow.Progress.runFacts_keptAll' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.Progress.runFacts_keptAll
/-- info: 'Workflow.Progress.runFacts_shapes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.Progress.runFacts_shapes
/-- info: 'Workflow.Progress.excluded_of_stated' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.Progress.excluded_of_stated
