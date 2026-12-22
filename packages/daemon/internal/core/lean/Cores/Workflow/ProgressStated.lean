import Cores.Workflow.Progress
import Cores.Workflow.ProgressKept
import Cores.Workflow.ProgressWrites
import Cores.Workflow.DoneKept

/-!
# Guarantee 1 as it is stated, over a fact and over a run, and 8a whole

INFRA-6532, in the owner's form of 2026-12-18 23:17Z: guarantee 1 (LEGION's progress guarantee) is stated in full, with
no exclusion hypothesis. From a state that meets the loader's contract (`InvL`: `ContractL`; where no hold stands, the
running steps `Occupants`; and where no hold and no PR-9 state stands, every task's history `Ledger []`) and the
evidence's invariants (`Kept`, `ProgressKept.lean`), every fact whose acts meet the contract on acts (`FactActsL`) keeps
both, and, where each notice the fact's result owes reaches its recipient, leaves a next move for every open task of an
issue that wants agents (`Progressing`). The same holds at every state of a run of facts.

Each premise is a contract a Go test discharges or a named gap (INFRA-6532's assumption ledger maps them). Three
configurations #10082's Go reaches are not excluded by any premise: a hold (`NoHolds`: the loader
gives held task states and lists held tasks among the running steps, `corerun/workflowcore/line.go:198-222`; the plan's
p-core-holds removes the holds after the cutover), a carried running task that carries nothing
(`Writes.ReadmitStalls`: `record/plan.go`'s `CarryPlan`; p-guarantee-reach PR-9), and an owe beside an open run of
another place or generation (`OwesApart`; the classification's SHARED row "Re-admission carrying open runs
(OwesApart)"). `ContractL` is `Contract` without `OwesApart`; `InvL` reads `Occupants` only where no hold stands and
`Ledger []` only where neither a hold nor a PR-9 state stands; the write clause of `ActsL` reads `ContractL`, and
`Occupants` where no hold stands. `ProgressFinal.lean` splits on each of the three configurations: a hold and an
owe beside an old run at the fact's first state and after each write of the engine, its acts' and its close's; the PR-9
state at the fact's first state (after a write, `writeKeeps`' readmit split covers it).

On #10082's core the statement is false where a SHARED stall stands: main has the same stall, and its fix lands after
the cutover as its own pull request. The proof (`ProgressFact.lean`, `ProgressFinal.lean`) splits each such case on
exactly its configuration, and that branch is a `sorry` that names its classification row and its after-cutover pull
request; a step that reads an engine write no constructor of `EngineWrite` models is a `sorry` that names that gap.
`README.md` lists each of these cases. So the guarantee's theorems print `sorryAx`, and no hypothesis of the statement
leaves a case out.

8a whole (`PlanCarriedOut`, INFRA-3570's plan v90; LEGION agreed it on 2026-12-18 at 01:12Z): no step removes a task or
changes a task's id or line (`DoneKept.StepKeepsTasks`, `DoneKept.RunKeepsTasks`), and every open task keeps a next
move (guarantee 1, over a fact and over a run).

The statements live here, apart from their proof, so that a planted fault can refute them without building the proof.
-/

namespace Workflow
namespace Progress

/-! ## The loader's contract and the contract on acts, as the statement reads them -/

/-- The loader's contract the statement reads: every part of `Contract` (`Progress.lean`) but `OwesApart`. Its part
`NoMergeWaits` (no held start is a merge's) the loader keeps because the core's wait is the one writer of a wait for an
agent and never waits at a merge (`Progress.lean`'s `NoMergeWaits` cites the Go); every core event keeps it
(`ProgressEntry.waitAgent_keeps`). Its part `RerunPlaces` (every place a task still has to run again is a step that is
no merge) is the loader premise 'loaded reruns are non-merge steps' (LEGION's yes, 2026-12-20 18:32Z; `Progress.lean`'s
`RerunPlaces` cites the Go and its test); every core event keeps it and the other loader premises below:
- 'loaded owes are fresh' (`OwesFresh`): every start owed is owed at an entry not below that of any run of its task,
  place and role of an entry above 0. S3's Go loads the owes from the obligation table and the runs from the run rows
  that the core's own owe and run write together (`enterReady`, Go `core/workflow/step.go:463, 472-477` at S3's head
  c4ff4dda). LEGION's yes 2026-12-21 01:41Z; Go test by CoreDeletions-2 (S3's Go).
- 'one held start per task loads' (`WaitsOnePerTask`): no two held starts of the issue's generation are of one task. S3's
  Go loads the held starts from the waits its own `waitAgent` writes, each after the task's earlier waits are withdrawn
  (`core/workflow/agent_wait.go:126-139` at c4ff4dda). LEGION's yes 2026-12-21 01:41Z; Go test by CoreDeletions-2 (S3's
  Go).
- 'loaded reruns stand at the merge' (`RerunsAtMerge`): a task with a stale step still to run again stands at its merge.
  S3's Go loads a task's reruns and its standing from the same plan row (`corerun/workflowcore/load.go:297-299` at
  c4ff4dda), and the core joins reruns only to a task standing at its merge (`core/workflow/approval.go:311, 395`).
  LEGION's yes 2026-12-21 02:06Z; Go test by CoreDeletions-2.
- 'a loaded passed task merges nothing' (`PassedMergesNothing`, stated as `DoneKept.MergeContract`'s `notPassed`, the
  same invariant at load: `passedMergesNothing_of_mergeContract`): a task that merges is not passed. The core passes
  only a task that merges nothing (`doneState`, Go `core/workflow/attest.go:777-782` at c4ff4dda), and a plan version
  that would give the merge to a passed task is refused (`mergeMovedToPassed`, `workflow/plan_given.go:438-450` on
  main). LEGION's yes 2026-12-21 04:46Z; backed by `TestAVersionThatGivesTheMergeToAPassedTaskIsRefused`
  (`workflow/plan_merge_passed_test.go:25`; red daemon-go-2fkn8 with `mergeMovedToPassed` removed, green
  daemon-go-zkcdb) and `TestAMergingTaskPastItsLastPlaceIsDoneNotPassed` (`core/workflow/done_state_test.go` at
  20f9ea3c; red daemon-go-6r7xq with `doneState`'s `!Merges` removed, green daemon-go-zkcdb).
- 'a reviewing step is the reviewer's' (`ReviewingIsReviewer`): every step of a line whose phase is reviewing is the
  reviewer's. S3's Go loads a line's phases from the plan (`record.Line`, `corerun/workflowcore/line.go:39`;
  `record/plan.go:761-763`; `plan.Line`, `plan/plan.go:664-673`), which gives each step the phase `plan.RunsAs` of its
  role, reviewing for the `reviewer` role alone (`plan/plan.go:517-521, 561-569`), and the step's role from the same
  plan step (`PlaceRoleAt`, `record/plan.go:863-868`, through `lineSteps`, `line.go:160-181`). No core event writes a
  line. DELETE's yes for INFRA-3570's owner, 2026-12-21; Go test `TestLoadedReviewingStepBelongsToReviewer`
  (S3Owner2: the plant failed only its reviewer subtest; the tester control passed).
- A loaded task at its merge waits for neither attestation nor verification (`NoWaitAtMerge`), and the merge step
  does not attest (`UnattestingMerges`). `corerun/workflowcore/load.go:249–256` refuses the two waits;
  `TestTheLoaderRefusesAStateThatBreaksTheMergeContract` detects either missing refusal (plants `daemon-go-k458w`
  and `daemon-go-pjwf7`). `corerun/workflowcore/line.go:103–112,172–177` builds the synthetic merge without attestation;
  `TestTheLoaderKeepsTheMergeContract` detects an attesting merge (plant `daemon-go-r2xb9`). -/
def ContractL (s : State) : Prop :=
  Rows.Contract s ∧ s.runningAgentsKnown = true ∧ 0 ≤ s.lastEffect ∧ NeedsAcyclic s ∧
    (OneMerge s ∧ RerunPlaces s ∧ OwesFresh s ∧ WaitsOnePerTask s ∧ RerunsAtMerge s ∧ PassedMergesNothing s ∧
      ReviewingIsReviewer s ∧ NoWaitAtMerge s ∧ UnattestingMerges s) ∧
    (∀ w ∈ s.agentWaiters, w.episode ≠ 0) ∧ EntriesBelow s ∧ (RunsApart s ∧ NoMergeWaits s) ∧
    (∀ t ∈ s.tasks, ∀ n ∈ t.needs, ∃ u ∈ s.tasks, u.id = n)

/-- The loader premise 'a loaded passed task merges nothing' is `DoneKept.MergeContract`'s `notPassed`. -/
theorem passedMergesNothing_of_mergeContract {s : State} (h : DoneKept.MergeContract s) : PassedMergesNothing s :=
  h.notPassed

theorem noWaitAtMerge_of_mergeContract {s : State} (h : DoneKept.MergeContract s) : NoWaitAtMerge s :=
  h.noWaitAtMerge

theorem unattestingMerges_of_mergeContract {s : State} (h : DoneKept.MergeContract s) : UnattestingMerges s :=
  h.unattesting

/-- The state the statement starts from: the loader's contract; where no hold stands, the running steps; and where no
hold and no PR-9 state (`Writes.ReadmitStalls`) stands, every task's history. The running steps carry the loader
premise 'a waiting task's running rerun is listed' (`Occupants`' join case, S3's A2, Main's yes of 2026-12-21): for a
task waiting at its merge for its join whose first stale step runs again in place, the loader lists that rerun's agent
at the rerun's place (Go `corerun/workflowcore/load.go:136-165` at c0164aad; S3's A2 test, red ca6501ca, green at
c0164aad's head); `Faults/WaitingRerunUnlisted` is the loader without it. -/
def InvL (s : State) : Prop :=
  ContractL s ∧ (NoHolds s → Occupants s ∧ (¬ Writes.ReadmitStalls s → Ledger [] s))

/-- The contract on a list of acts as the statement reads it: `ActsOK` (`Progress.lean`) whose write clause asks of the
state a write leaves `ContractL`, and the running steps where no hold stands; no `NoHolds` or `OwesApart`. -/
def ActsL (stepFn : State → Event → State × List Effect) (guard : State → Act → Prop) (final : State → Prop) :
    State → List (String × Int64) → List Act → Prop
  | s, P, [] => P = [] ∧ final s
  | s, P, .event e :: acts => guard s (.event e) ∧ EventOK s e ∧ IdsPositive (stepFn s e).2 ∧
      ActsL stepFn guard final (stepFn s e).1 (pendAfter P e) acts
  | s, P, .write s' :: acts => guard s (.write s') ∧
    (∃ Q R, EngineWrite s s' Q R ∧ ContractL s' ∧ (NoHolds s' → Occupants s') ∧
      ActsL stepFn guard final s' ((P ++ Q).filter fun p => p ∉ R) acts)

/-- The contract on the close of a fact as the statement reads it: `CloseOK` over `ActsL`. -/
def CloseOKL (stepFn : State → Event → State × List Effect) («at» : Core.Time) (mid post : List Act) (s : State) :
    Prop :=
  IdsPositive (stepFn s (NewSettle «at»)).2 ∧
    ActsL stepFn CloseAct
      (fun x => IdsPositive (stepFn x (NewAgentAvailable «at» (stepFn s (NewSettle «at»)).1.generation)).2 ∧
        ActsL stepFn AvailAct (fun _ => HandOrder «at» mid)
          (stepFn x (NewAgentAvailable «at» (stepFn s (NewSettle «at»)).1.generation)).1 [] post)
      (stepFn s (NewSettle «at»)).1 [] mid

/-- The contract on a fact as the statement reads it: `FactActs` over `ActsL` and `CloseOKL`. -/
def FactActsL (stepFn : State → Event → State × List Effect) («at» : Core.Time) (mid post : List Act) :
    State → List (String × Int64) → List Act → Prop :=
  ActsL stepFn (fun _ _ => True) (CloseOKL stepFn «at» mid post)

/-- Every fact of a run meets `FactActsL`, from the state the facts before it left. -/
def FactsOKL (stepFn : State → Event → State × List Effect) :
    State → List (List Act × Core.Time × List Act × List Act) → Prop
  | _, [] => True
  | s, (acts, «at», mid, post) :: facts =>
    FactActsL stepFn «at» mid post s [] acts ∧ FactsOKL stepFn (factOf stepFn s acts «at» mid post) facts

/-- `p` holds of the fact's first state and of the state each write of the engine leaves, among its acts and its
close's, before its `AgentAvailable` and after it: the states the fact reads before its core events move them. -/
def AtWrites (p : State → Prop) (s : State) (acts mid post : List Act) : Prop :=
  p s ∧ ∀ s', Act.write s' ∈ acts ∨ Act.write s' ∈ mid ∨ Act.write s' ∈ post → p s'

theorem contract_of_L {s : State} (h : ContractL s) (ha : OwesApart s) : Contract s := by
  obtain ⟨h1, h2, h3, h4, h5, h6, h8, h9, h10⟩ := h
  exact ⟨h1, h2, h3, h4, h5, h6, ha, h8, h9, h10⟩

theorem contractL_of {s : State} (h : Contract s) : ContractL s := by
  obtain ⟨h1, h2, h3, h4, h5, h6, -, h8, h9, h10⟩ := h
  exact ⟨h1, h2, h3, h4, h5, h6, h8, h9, h10⟩

theorem invL_of {s : State} (h : Inv s) : InvL s := ⟨contractL_of h.1, fun _ => ⟨h.2.2.2, fun _ => h.2.2.1⟩⟩

theorem inv_of_L {s : State} (h : InvL s) (hn : NoHolds s) (hr : ¬ Writes.ReadmitStalls s) (ha : OwesApart s) :
    Inv s :=
  ⟨contract_of_L h.1 ha, hn, (h.2 hn).2 hr, (h.2 hn).1⟩

/-- `ActsL`, where every write leaves no hold and no owe beside a run of another place or generation, is `ActsOK`. -/
theorem actsOK_of_actsL {stepFn : State → Event → State × List Effect} {guard : State → Act → Prop}
    {final final' : State → Prop} (hf : ∀ x, final' x → final x) (acts : List Act) :
    ∀ (s : State) (P : List (String × Int64)), ActsL stepFn guard final' s P acts →
      (∀ s', Act.write s' ∈ acts → NoHolds s' ∧ OwesApart s') → ActsOK stepFn guard final s P acts := by
  induction acts with
  | nil =>
    intro s P h _
    simp only [ActsL] at h
    simp only [ActsOK]
    exact ⟨h.1, hf _ h.2⟩
  | cons a acts ih =>
    intro s P h hw
    cases a with
    | event e =>
      simp only [ActsL] at h
      simp only [ActsOK]
      exact ⟨h.1, h.2.1, h.2.2.1, ih _ _ h.2.2.2 fun s' hs => hw s' (by simp [hs])⟩
    | write s' =>
      simp only [ActsL] at h
      simp only [ActsOK]
      obtain ⟨hg, Q, R, hE, hC, hO, h3⟩ := h
      obtain ⟨hn, ha⟩ := hw s' (by simp)
      exact ⟨hg, Q, R, hE, contract_of_L hC ha, hn, hO hn, ih _ _ h3 fun s'' hs => hw s'' (by simp [hs])⟩

/-- `ActsOK` is `ActsL`. -/
theorem actsL_of_actsOK {stepFn : State → Event → State × List Effect} {guard : State → Act → Prop}
    {final final' : State → Prop} (hf : ∀ x, final x → final' x) (acts : List Act) :
    ∀ (s : State) (P : List (String × Int64)), ActsOK stepFn guard final s P acts →
      ActsL stepFn guard final' s P acts := by
  induction acts with
  | nil =>
    intro s P h
    simp only [ActsOK] at h
    simp only [ActsL]
    exact ⟨h.1, hf _ h.2⟩
  | cons a acts ih =>
    intro s P h
    cases a with
    | event e =>
      simp only [ActsOK] at h
      simp only [ActsL]
      exact ⟨h.1, h.2.1, h.2.2.1, ih _ _ h.2.2.2⟩
    | write s' =>
      simp only [ActsOK] at h
      simp only [ActsL]
      obtain ⟨hg, Q, R, hE, hC, -, hO, h3⟩ := h
      exact ⟨hg, Q, R, hE, contractL_of hC, fun _ => hO, ih _ _ h3⟩

theorem closeOK_of_L {stepFn : State → Event → State × List Effect} {tm : Core.Time} {mid post : List Act} {s : State}
    (h : CloseOKL stepFn tm mid post s)
    (hw : ∀ s', Act.write s' ∈ mid ∨ Act.write s' ∈ post → NoHolds s' ∧ OwesApart s') :
    CloseOK stepFn tm mid post s :=
  ⟨h.1, actsOK_of_actsL
    (fun _ hx => ⟨hx.1, actsOK_of_actsL (fun _ hy => hy) post _ [] hx.2 fun s' hs => hw s' (Or.inr hs)⟩)
    mid _ [] h.2 fun s' hs => hw s' (Or.inl hs)⟩

theorem closeOKL_of {stepFn : State → Event → State × List Effect} {tm : Core.Time} {mid post : List Act} {s : State}
    (h : CloseOK stepFn tm mid post s) : CloseOKL stepFn tm mid post s :=
  ⟨h.1, actsL_of_actsOK (fun _ hx => ⟨hx.1, actsL_of_actsOK (fun _ hy => hy) post _ [] hx.2⟩) mid _ [] h.2⟩

/-- A fact that meets `FactActsL`, whose writes, its acts' and its close's, leave no hold and no owe beside a run of
another place or generation, meets `FactActs`. -/
theorem factActs_of_L {stepFn : State → Event → State × List Effect} {tm : Core.Time} {mid post : List Act}
    {s : State} {acts : List Act} (h : FactActsL stepFn tm mid post s [] acts)
    (hw : ∀ s', Act.write s' ∈ acts ∨ Act.write s' ∈ mid ∨ Act.write s' ∈ post → NoHolds s' ∧ OwesApart s') :
    FactActs stepFn tm mid post s [] acts :=
  actsOK_of_actsL (fun x hx => closeOK_of_L hx fun s' hs => hw s' (Or.inr hs)) acts s [] h
    fun s' hs => hw s' (Or.inl hs)

/-- A fact that meets `FactActs` meets `FactActsL`. -/
theorem factActsL_of {stepFn : State → Event → State × List Effect} {tm : Core.Time} {mid post : List Act} {s : State}
    {acts : List Act} (h : FactActs stepFn tm mid post s [] acts) : FactActsL stepFn tm mid post s [] acts :=
  actsL_of_actsOK (fun _ hx => closeOKL_of hx) acts s [] h

/-- A run whose facts meet `FactsOK` meets `FactsOKL`. -/
theorem factsOKL_of {stepFn : State → Event → State × List Effect} :
    ∀ (facts : List (List Act × Core.Time × List Act × List Act)) (s : State), FactsOK stepFn s facts →
      FactsOKL stepFn s facts
  | [], _, _ => trivial
  | (_, _, _, _) :: facts, _, ⟨h1, h2⟩ => ⟨factActsL_of h1, factsOKL_of facts _ h2⟩

/-! ## The statement -/

/-- Guarantee 1 over a fact under the proof's invariant (`Inv`, `FactActs`): the form `ProgressFact.lean` proves from
its parts. -/
def FactKeepsInv (stepFn : State → Event → State × List Effect) : Prop :=
  ∀ (reaches : Notice → Prop) (s : State) (acts : List Act) («at» : Core.Time) (mid post : List Act),
    Inv s → Kept s → FactActs stepFn «at» mid post s [] acts → ModelledFact stepFn s acts «at» mid post →
    (∀ t n, NoticeOwed (factOf stepFn s acts «at» mid post) t n → reaches n) →
    Inv (factOf stepFn s acts «at» mid post) ∧ Kept (factOf stepFn s acts «at» mid post) ∧
      Progressing reaches (factOf stepFn s acts «at» mid post)

/-- **Guarantee 1 over a fact**: every fact whose acts meet the contract, from a state that meets the loader's contract
and the evidence's invariants (`Kept`), keeps both; and where each notice its result owes reaches its recipient, every
open task of an issue that wants agents has a next move. The fact's close is Go's (`closeFact`): the engine's acts
`mid` before its `AgentAvailable` and `post` after it. -/
def FactKeepsProgress (stepFn : State → Event → State × List Effect) : Prop :=
  ∀ (reaches : Notice → Prop) (s : State) (acts : List Act) («at» : Core.Time) (mid post : List Act),
    InvL s → Kept s → FactActsL stepFn «at» mid post s [] acts → ModelledFact stepFn s acts «at» mid post →
    (∀ t n, NoticeOwed (factOf stepFn s acts «at» mid post) t n → reaches n) →
    InvL (factOf stepFn s acts «at» mid post) ∧ Kept (factOf stepFn s acts «at» mid post) ∧
      Progressing reaches (factOf stepFn s acts «at» mid post)

/-- **Guarantee 1 over a run**: at every state a run of facts reaches from one that meets the loader's contract and
`Kept`, where each notice owed there reaches its recipient, every open task of an issue that wants agents has a next
move. -/
def RunKeepsProgress (stepFn : State → Event → State × List Effect) : Prop :=
  ∀ (reaches : Notice → Prop) (s : State) (facts : List (List Act × Core.Time × List Act × List Act)), InvL s →
    Kept s → FactsOKL stepFn s facts → ModelledFacts stepFn s facts → ∀ k, 0 < k → k ≤ facts.length →
      (∀ t n, NoticeOwed (runFacts stepFn s (facts.take k)) t n → reaches n) →
      Progressing reaches (runFacts stepFn s (facts.take k))

/-- **8a whole**: `DoneKept.PlanCarriedOut` with guarantee 1 over a fact and over a run as its `G1`: every task of an
accepted plan stays, over every step and every run of steps, and every open task keeps a next move, over every fact
and every run of facts (`planCarriedOut_iff`). -/
def PlanCarriedOut (stepFn : State → Event → State × List Effect) : Prop :=
  DoneKept.PlanCarriedOut (fun f => FactKeepsProgress f ∧ RunKeepsProgress f) stepFn

/-- 8a whole, its four parts. -/
theorem planCarriedOut_iff (stepFn : State → Event → State × List Effect) :
    PlanCarriedOut stepFn ↔ DoneKept.StepKeepsTasks stepFn ∧ DoneKept.RunKeepsTasks stepFn ∧
      FactKeepsProgress stepFn ∧ RunKeepsProgress stepFn := Iff.rfl

/-! ## The loader's contract on the plan's sinks (`OneSink`, `Progress.lean`): its controls -/

/-- A step at `phase` of `role`. -/
def sinkStep (phase role : String) : LineStep := { (default : LineStep) with phase, role }

/-- Two tasks no task needs, as rows of two tasks with every stored needs array empty give them: `a` runs at its
implementing step, so the issue's merge is still ahead, and `b` is done. The load refuses such a state
(`TestTheLoaderRefusesAPlanOfTwoSinks`, `corerun/workflowcore/merge_contract_test.go`). -/
def twoSinksBeforeMerge : State := { (default : State) with
  tasks := [
    { (default : Task) with id := "a", «at» := 1, state := TaskRunning, line := [sinkStep Implementing Implementer] },
    { (default : Task) with id := "b", «at» := 1, state := TaskDone, line := [sinkStep Implementing Implementer] }] }

/-- The same plan with `b` needing `a`, unstarted (a waiting task loads running at place 0): `b` alone is a sink. -/
def oneSinkBeforeMerge : State := { (default : State) with
  tasks := [
    { (default : Task) with id := "a", «at» := 1, state := TaskRunning, line := [sinkStep Implementing Implementer] },
    { (default : Task) with
      id := "b", needs := ["a"], state := TaskRunning, line := [sinkStep Implementing Implementer] }] }

/-- Two tasks no task needs with the merge under way: `a` done and `b` at its merge, the place its line ends with. The
load gives it (the case "two merging tasks at the merge" of `TestTheLoaderKeepsTheMergeContract`). -/
def twoSinksAtMerge : State := { (default : State) with
  tasks := [
    { (default : Task) with id := "a", «at» := 1, state := TaskDone, line := [sinkStep Implementing Implementer] },
    { (default : Task) with
      id := "b", «at» := 3, state := TaskRunning,
      line := [sinkStep Implementing Implementer, sinkStep Retro Implementer, sinkStep Merging Merger] }] }

/-- `OneSink` fails of a plan of two sinks whose merge is still ahead: the contract is not vacuous. -/
theorem oneSink_refutes_two_sinks : ¬ OneSink twoSinksBeforeMerge := by decide

/-- `OneSink` holds of a plan of one sink whose merge is still ahead. -/
theorem oneSink_one_sink : OneSink oneSinkBeforeMerge := by decide

/-- `OneSink` holds of a plan of two sinks at its merge, which the load gives. -/
theorem oneSink_two_sinks_at_merge : OneSink twoSinksAtMerge := by decide

end Progress
end Workflow

/-- info: 'Workflow.Progress.contract_of_L' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.Progress.contract_of_L
/-- info: 'Workflow.Progress.contractL_of' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.Progress.contractL_of
/-- info: 'Workflow.Progress.invL_of' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.Progress.invL_of
/-- info: 'Workflow.Progress.inv_of_L' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.Progress.inv_of_L
/-- info: 'Workflow.Progress.actsOK_of_actsL' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.Progress.actsOK_of_actsL
/-- info: 'Workflow.Progress.actsL_of_actsOK' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.Progress.actsL_of_actsOK
/-- info: 'Workflow.Progress.factActs_of_L' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.Progress.factActs_of_L
/-- info: 'Workflow.Progress.factActsL_of' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.Progress.factActsL_of
/-- info: 'Workflow.Progress.factsOKL_of' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.Progress.factsOKL_of
/-- info: 'Workflow.Progress.oneSink_refutes_two_sinks' depends on axioms: [propext] -/
#guard_msgs in #print axioms Workflow.Progress.oneSink_refutes_two_sinks
/-- info: 'Workflow.Progress.oneSink_one_sink' depends on axioms: [propext] -/
#guard_msgs in #print axioms Workflow.Progress.oneSink_one_sink
/-- info: 'Workflow.Progress.oneSink_two_sinks_at_merge' depends on axioms: [propext] -/
#guard_msgs in #print axioms Workflow.Progress.oneSink_two_sinks_at_merge
