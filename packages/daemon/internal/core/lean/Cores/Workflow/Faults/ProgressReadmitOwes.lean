import Cores.Workflow.ProgressClose

/-!
# ProgressReadmitOwes: the re-admission that kept the old generation's runs and owes, refuted by one fact

INFRA-6532 part (b), the finding `OwesApart` (g2 `scratch/FindingRoutes/OwesApart.lean`). Before LEGION's ruling of
2026-12-18 22:40Z (OwesApart (a), remap form) the engine's `readmitCarried` (`Fact.lean` at 88b81e07, lines 696-713;
`scratch/FactNext/FactNext.lean:533-550`) kept the old generation's open runs, read on the new lines with their own
generation, and kept every owe. Go at daemon-cutover 1f57adef does that until the fact's settle: the loader reads every
open run of every generation (`corerun/workflowcore/settle_inputs.go:29-87`) and every open step obligation, whose
subject holds no generation (`owed.go:17-60`); a run ends only through the core's end of a run its settle found over
(`carry.go:471-501` → `workflow/run_end.go:580-668` → `workflow/steps.go:434-469`), and no new-generation write ends
one (`admit/admit.go:2242-2501`; `workflow/retro.go:765-766`: "it ends stopped at the fact's settle").

The plant is that write (`OldReadmitCarried`) among the engine's writes (`PlantedWrite`). The registered contract asks
`OwesApart` after every write (`Progress.Contract`), and the old write breaks it at this fact, so over the registered
contract no fact makes that write (`contract_blocks`, `contract_blocks_registered`) and the registered guarantee holds
of it only vacuously. The plant therefore states the guarantee over the loader's contract without `OwesApart`
(`ContractGo`), the one clause Go does not keep at that write. `FactKeepsProgressExcludedWith W C K L` is
`FactKeepsProgressExcluded` (`ProgressStated.lean`) with the engine's writes `W`, the contract `C`, the evidence's
invariant `K` and the fact's loads `L` as parameters: at `EngineWrite` its acts' contract is `FactActs`
(`factActsWith_registered`), at `Contract` its invariant is `Inv` (`invWith_registered`), and at `Progress.KeptAll` and
`Progress.FactLoads step` it is the registered statement word for word. The refutation is stated for every `K` that
holds of `s0`, as `KeptAll` does, and every `L` that holds of the fact: `FactLoads` reads its writes as `EngineWrite`s,
which the planted write is not, so the plant's own loads take its place.

The fact, from `s0` (`Inv`, `before_inv`): task `a` owed at its test step, the run of that owe open in generation 2.
Its acts: the old re-admission into generation 3 (`carried`), and the hand-off of `a`'s start, which the write leaves
owed; then its close.

- `refutes : ∀ K L, K s0 → L s0 acts 101 [] [] → ¬ FactKeepsProgressExcludedWith PlantedWrite ContractGo K L step`, and
  `refutes_of` for every write relation that admits the old write: the hand-off finds the old owe and changes nothing
  (`hand_still`), the close's `Settle` ends the old run and withdraws the owe with it, and `a` stands idle at its step
  with nothing owed and no run, with no next move (`stuck`), in a result none of the close's exclusions names
  (`planted_excluded`).
- `contract_blocks`, `contract_blocks_registered`: over the registered contract no fact makes the old write.
- `control`: the same fact (the write, the hand-off, the close) with the engine's `readmitCarried` (the remap: the run
  moves into generation 3, its owe stays; the carried start owed to the fact, PR-9's core event) meets the registered
  contract (`FactActs`), keeps `OwesApart` (`owesApart_of_carried`), and leaves `a` its remapped owe (M1) and its run:
  the hand-off finds the owe and keeps it; `control_progress`: every open task of its result has a next move.
-/

namespace Workflow.Faults.ProgressReadmitOwes

open Workflow Workflow.Progress

/-! ## The guarantee over a relation of writes and a contract -/

/-- `ActsOK` (`Progress.lean`) with the engine's writes `W` and the loader's contract `C` as parameters. -/
def ActsOKWith (W : State → State → List (String × Int64) → List (String × Int64) → Prop) (C : State → Prop)
    (stepFn : State → Event → State × List Effect) (guard : State → Act → Prop) (final : State → Prop) :
    State → List (String × Int64) → List Act → Prop
  | s, P, [] => P = [] ∧ final s
  | s, P, .event e :: acts => guard s (.event e) ∧ EventOK s e ∧ IdsPositive (stepFn s e).2 ∧
      ActsOKWith W C stepFn guard final (stepFn s e).1 (pendAfter P e) acts
  | s, P, .write s' :: acts => guard s (.write s') ∧
    (∃ Q R, W s s' Q R ∧ C s' ∧ NoHolds s' ∧ Occupants s' ∧
      ActsOKWith W C stepFn guard final s' ((P ++ Q).filter fun p => p ∉ R) acts)

/-- `FactActs` over `W` and `C`. -/
def FactActsWith (W : State → State → List (String × Int64) → List (String × Int64) → Prop) (C : State → Prop)
    (stepFn : State → Event → State × List Effect) («at» : Core.Time) (mid post : List Act) :
    State → List (String × Int64) → List Act → Prop :=
  ActsOKWith W C stepFn (fun _ _ => True) (Progress.CloseOK stepFn «at» mid post)

/-- `Inv` over the contract `C`. -/
def InvWith (C : State → Prop) (s : State) : Prop := C s ∧ NoHolds s ∧ Ledger [] s ∧ Occupants s

/-- `FactKeepsProgressExcluded` (`ProgressStated.lean`) over the writes `W`, the contract `C`, the evidence's invariant
`K` (there `Progress.KeptAll`) and the fact's loads `L` (there `Progress.FactLoads`). -/
def FactKeepsProgressExcludedWith (W : State → State → List (String × Int64) → List (String × Int64) → Prop)
    (C K : State → Prop) (L : State → List Act → Core.Time → List Act → List Act → Prop)
    (stepFn : State → Event → State × List Effect) : Prop :=
  ∀ (reaches : Notice → Prop) (s : State) (acts : List Act) («at» : Core.Time) (mid post : List Act),
    InvWith C s → K s → FactActsWith W C stepFn «at» mid post s [] acts → L s acts «at» mid post →
    InvWith C (factOf stepFn s acts «at» mid post) ∧
      (Close.StatedExcluded (factOf stepFn s acts «at» mid post) →
        (∀ t n, NoticeOwed (factOf stepFn s acts «at» mid post) t n → reaches n) →
        Progressing reaches (factOf stepFn s acts «at» mid post))

theorem actsOKWith_registered (stepFn : State → Event → State × List Effect) (guard : State → Act → Prop)
    (final : State → Prop) :
    ∀ (acts : List Act) (s : State) (P : List (String × Int64)),
      ActsOKWith EngineWrite Contract stepFn guard final s P acts ↔ ActsOK stepFn guard final s P acts
  | [], _, _ => Iff.rfl
  | .event _ :: acts, _, _ => by
    simp only [ActsOKWith, ActsOK, actsOKWith_registered stepFn guard final acts]
  | .write _ :: acts, _, _ => by
    simp only [ActsOKWith, ActsOK, actsOKWith_registered stepFn guard final acts]

/-- At the engine's writes and the registered contract, the acts' contract is `FactActs`. -/
theorem factActsWith_registered (stepFn : State → Event → State × List Effect) («at» : Core.Time)
    (mid post acts : List Act) (s : State) (P : List (String × Int64)) :
    FactActsWith EngineWrite Contract stepFn «at» mid post s P acts ↔ FactActs stepFn «at» mid post s P acts :=
  actsOKWith_registered stepFn _ _ acts s P

/-- At the registered contract, the invariant is `Inv`. -/
theorem invWith_registered (s : State) : InvWith Contract s ↔ Inv s := Iff.rfl

/-- The loader's contract without `OwesApart` (`Progress.Contract` less that clause): the contract Go's loader meets at
the old re-admission. -/
def ContractGo (s : State) : Prop :=
  Rows.Contract s ∧ s.runningAgentsKnown = true ∧ 0 ≤ s.lastEffect ∧ NeedsAcyclic s ∧ OneMerge s ∧
    (∀ w ∈ s.agentWaiters, w.episode ≠ 0) ∧ EntriesBelow s ∧ RunsApart s ∧
    MergedPullHeaded s ∧ (∀ t ∈ s.tasks, ∀ n ∈ t.needs, ∃ u ∈ s.tasks, u.id = n) ∧
    RunRolesAtSteps s ∧ EntriesApart s ∧ GenerationAbove s ∧ OpenRunsApart s ∧ NamedTasks s

theorem contract_iff (s : State) : Contract s ↔ ContractGo s ∧ OwesApart s := by
  unfold Contract ContractGo
  constructor
  · rintro ⟨h1, h2, h3, h4, h5, h6, h7, h8, h9, hmh, h10, h11⟩
    exact ⟨⟨h1, h2, h3, h4, h5, h6, h8, h9, hmh, h10, h11⟩, h7⟩
  · rintro ⟨⟨h1, h2, h3, h4, h5, h6, h8, h9, hmh, h10, h11⟩, h7⟩
    exact ⟨h1, h2, h3, h4, h5, h6, h7, h8, h9, hmh, h10, h11⟩

/-! ## The plant -/

/-- The re-admission before LEGION's ruling of 2026-12-18 22:40Z (`EngineWrite.readmitCarried` at 88b81e07,
`Fact.lean:696-713`): the open runs remapped onto the new lines with their own generation, and the owes, kept. -/
def OldReadmitCarried (s s' : State) : Prop :=
  s.lingers = false ∧ s'.generation ≠ s.generation ∧ s'.tasks.length = s.tasks.length ∧
    (∀ k, k < s.tasks.length →
      taskAt s' k = { taskAt s k with
        wait := (if (taskAt s k).wait = WaitAgent then "" else (taskAt s k).wait),
        retroHeldTold := (taskAt s' k).retroHeldTold, joinUnqueued := (taskAt s' k).joinUnqueued,
        agentHeldByChildren := false, pullState := (taskAt s' k).pullState, pullHead := (taskAt s' k).pullHead,
        pullMergeForward := (taskAt s' k).pullMergeForward,
        pullMergedIntoIssueBase := (taskAt s' k).pullMergedIntoIssueBase }) ∧
    RowsCarried s.rows s'.rows ∧ OpenRunsRemapped s.openRuns s'.openRuns ∧ s.movedAt ≤ s'.movedAt ∧
    s' = { s with
      generation := s'.generation, runs := [], tasks := s'.tasks, told := [], tree := s.issue,
      owner := s'.owner, rows := s'.rows, outOfWorkflow := s'.outOfWorkflow, movedAt := s'.movedAt,
      childrenWait := default, childrenWaitedAt := s'.childrenWaitedAt, mergerOwed := false,
      pullRequest := s'.pullRequest, linked := s'.linked, openRuns := s'.openRuns,
      agentWaiters := s'.agentWaiters, runningAgents := s'.runningAgents, treeWaits := s'.treeWaits,
      closeHeld := s'.closeHeld }

instance (s s' : State) : Decidable (OldReadmitCarried s s') := by
  unfold OldReadmitCarried RowsCarried OpenRunsRemapped; infer_instance

/-- The planted writes: the engine's, with the old re-admission, which leaves each carried running task's start owed. -/
def PlantedWrite (s s' : State) (Q R : List (String × Int64)) : Prop :=
  EngineWrite s s' Q R ∨ (OldReadmitCarried s s' ∧ Q = handOffs s' ∧ R = [])

/-! ## Reading a concrete state -/

instance (s : State) (t : Task) : Decidable (∃ i, HeldStart s t i) :=
  decidable_of_iff (∃ i, i < s.agentWaiters.length ∧ HeldStart s t i)
    ⟨fun ⟨i, _, h⟩ => ⟨i, h⟩, fun ⟨i, h⟩ => ⟨i, h.1, h⟩⟩

set_option synthInstance.maxSize 1024 in
instance (s : State) (t : Task) : Decidable (Carried s t) := by unfold Carried IdleCarried; infer_instance

/-- Unfold the parts of a statement that carry no `Decidable` instance, then decide. -/
local macro "kdecide" : tactic => `(tactic| (
  try unfold Rows.Contract
  try unfold Rows.ImplementsAtSteps
  try unfold OneMerge
  try unfold OwesApart
  try unfold EntriesBelow
  try unfold RunsApart
  try unfold NoHolds
  try unfold Ledger
  try unfold Occupants
  try unfold StartMatches
  try unfold IdsPositive
  try unfold RowsCarried
  try unfold OpenRunsRemapped
  repeat' apply And.intro
  all_goals decide +kernel))

instance (s : State) (t : Task) : Decidable (Close.MergeAtClosedPull s t) := by
  unfold Close.MergeAtClosedPull; infer_instance
instance (s : State) : Decidable (Close.NoMergeAtClosedPull s) := by unfold Close.NoMergeAtClosedPull; infer_instance
instance (s : State) (t : Task) : Decidable (Close.WorkUnstood s t) := by unfold Close.WorkUnstood; infer_instance
instance (s : State) : Decidable (Close.WorkNotStanding s) := by unfold Close.WorkNotStanding; infer_instance

/-- `FinishedAttesterUncovered` reads a reach (`AttestReach`) that is not decided; it fails where no finished attester
other than an open attesting task leaves its inputs uncovered, whatever it reaches. -/
theorem not_finishedAttesterUncovered {s : State}
    (h : ∀ t ∈ s.tasks, ∀ u ∈ s.tasks, Close.OpenAttesting s t → u.id ≠ t.id →
      u.line.any (fun step => step.attests) = true → attesterCovered s u = false → Finished u = false) :
    ¬ Close.FinishedAttesterUncovered s := by
  rintro ⟨t, u, x, ht, hu, hne, ha, -, -, hc, hf, -⟩
  have := h t ht.1 u hu ht hne ha hc
  rw [hf] at this
  exact absurd this (by decide)

/-! ## The fact -/

def implStep : LineStep :=
  { (default : LineStep) with
    phase := Implementing, role := Implementer, claim := "i", implements := true, type := TypeImplementation }

def testStep : LineStep :=
  { (default : LineStep) with phase := Testing, role := Tester, claim := "t", type := TypeTesting }

/-- Task `a` runs its test step, waiting for nothing. -/
def idleTask : Task :=
  { (default : Task) with id := "a", line := [implStep, testStep], «at» := 2, state := TaskRunning, wait := "" }

/-- `a` stands owed at its test step, the run of that owe open, of generation 2. -/
def s0 : State :=
  { (default : State) with
    issue := "L-7", generation := 2, owner := "L-1/architect", runningAgentsKnown := true, lastEffect := 10,
    tasks := [idleTask],
    owed := [{ effect := 5, claim := "t", task := "a", place := 2, role := Tester, entry := 1 }],
    openRuns := [{ generation := 2, task := "a", place := 2, role := Tester, claim := "t", entry := 1, retroOpen := false }],
    entries := [{ role := Tester, entry := 1 }] }

theorem before_inv : Inv s0 := by
  repeat' apply And.intro
  all_goals first | exact ⟨fun _ => 0, by kdecide⟩ | kdecide

theorem before_invGo : InvWith ContractGo s0 :=
  ⟨((contract_iff s0).1 before_inv.1).1, before_inv.2⟩

/-- `s0` has no evidence, so it keeps `Kept` (`kept_empty`, `ProgressKept.lean:27`). -/
theorem before_no_evidence : s0.evidence = [] := rfl

/-- Before the fact, `a` has a next move (M1, its owed start). -/
theorem before_moves (reaches : Notice → Prop) : NextMove reaches s0 idleTask :=
  .owed (by decide +kernel) (by decide +kernel)

/-- The start of task `a`'s test step, as the engine hands it. -/
def startA : Owe := { (default : Owe) with claim := "t", role := Tester, task := "a", place := 2, phase := Testing }

def hand : Event := NewAwaitAgent 100 startA

theorem hand_ok (s : State) (h : StartMatches s startA) : EventOK s hand := by
  refine ⟨fun _ => h, ?_, ?_, ?_, ?_, ?_, ?_⟩
  all_goals intro hk
  all_goals simp [hand, NewAwaitAgent, EventAwaitAgent, EventDelivered, EventReport, EventPullRequest] at hk

/-- The old re-admission into generation 3: `a` where it stood, the old owe and the old run kept, the issue its own
tree. -/
def carried : State := { s0 with generation := 3, tree := "L-7" }

theorem carried_old : OldReadmitCarried s0 carried := by decide +kernel

theorem carried_handOffs : handOffs carried = [("a", 2)] := by decide +kernel

theorem carried_not_apart : ¬ OwesApart carried := by kdecide

def acts : List Act := [.write carried, .event hand]

/-- The state the fact leaves with the planted write, no engine act inside its close. -/
def planted : State := factOf step s0 acts 101 [] []

/-- The hand-off finds the old owe and changes nothing (`awaitAgent`, `Step.lean:856-860`). -/
theorem hand_still : step carried hand = (carried, []) := by decide +kernel

/-- The fact meets its contract over every write relation that admits the old write, with the contract Go keeps. -/
theorem acts_ok (W : State → State → List (String × Int64) → List (String × Int64) → Prop)
    (hW : ∀ s s', OldReadmitCarried s s' → W s s' (handOffs s') []) :
    FactActsWith W ContractGo step 101 [] [] s0 [] acts := by
  simp only [acts, FactActsWith, ActsOKWith, Progress.CloseOK, ActsOK, true_and]
  refine ⟨handOffs carried, [], hW _ _ carried_old, ?_⟩
  repeat' apply And.intro
  all_goals first | exact ⟨fun _ => 0, by kdecide⟩ | kdecide

/-- **`a` is stuck**: after the fact it stands idle at its step, open, with nothing owed and no run, whatever notices
reach. -/
theorem stuck (reaches : Notice → Prop) :
    planted.outOfWorkflow = false ∧ idleTask ∈ planted.tasks ∧ Finished idleTask = false ∧
      ¬ NextMove reaches planted idleTask := by
  have ht : planted.tasks = [idleTask] := by decide +kernel
  have hw : planted.owed = [] := by decide +kernel
  have hr : planted.openRuns = [] := by decide +kernel
  have hA : ¬ Attesting idleTask := by decide +kernel
  have hph : phaseAt idleTask = Testing := by decide +kernel
  refine ⟨by decide +kernel, by rw [ht]; simp, by decide +kernel, fun hn => ?_⟩
  cases hn with
  | owed _ hs =>
    obtain ⟨o, hm, -⟩ := hs
    rw [hw] at hm
    exact absurd hm List.not_mem_nil
  | held _ _ hwa _ _ _ _ => exact absurd hwa (by decide +kernel)
  | report _ _ hs =>
    obtain ⟨r, hm, -⟩ := hs
    rw [hr] at hm
    exact absurd hm List.not_mem_nil
  | read ha _ => exact hA ha
  | join _ hj => exact absurd hj (by decide +kernel)
  | waitsOn ha _ _ => exact hA ha
  | waitsOnInput _ _ ha hp hsa hci =>
    first
      | exact absurd ha (by decide +kernel)
      | exact absurd hsa (by decide +kernel)
      | exact absurd hci (by decide +kernel)
      | exact absurd hp (by decide +kernel)
  | notice _ hn _ =>
    cases hn
    all_goals first
      | exact absurd (hph.symm.trans ‹phaseAt idleTask = Accepting›) (by decide)
      | exact absurd (hph.symm.trans ‹phaseAt idleTask = Implementing›) (by decide)
      | exact absurd (hph.symm.trans ‹phaseAt idleTask = Merging›) (by decide)
      | exact absurd ‹planted.pullRequest.state = PullRequestClosed› (by decide +kernel)
      | exact absurd (hph.symm.trans ‹phaseAt idleTask = Reviewing›) (by decide)
  | mergeQueued hm => exact absurd (hph.symm.trans hm.2.1) (by decide)
  | needsWait hu _ _ _ _ => exact absurd hu.2.2 (by decide +kernel)
  | startReady hu _ => exact absurd hu.2.2 (by decide +kernel)

/-- The planted result holds none of the close's exclusions (`Close.Excluded`). -/
theorem planted_excluded : Close.Excluded planted := by
  constructor <;> first | decide +kernel | exact not_finishedAttesterUncovered (by decide +kernel)

/-- **The old re-admission refutes the guarantee** over every write relation that admits it, with the contract Go keeps
there: one fact from a state that keeps the invariant and `K`, its loads `L`, leaves `a` open with no next move, in a
result none of the close's exclusions names. -/
theorem refutes_of (W : State → State → List (String × Int64) → List (String × Int64) → Prop)
    (hW : ∀ s s', OldReadmitCarried s s' → W s s' (handOffs s') []) (K : State → Prop) (hK : K s0)
    (L : State → List Act → Core.Time → List Act → List Act → Prop) (hL : L s0 acts 101 [] []) :
    ¬ FactKeepsProgressExcludedWith W ContractGo K L step := by
  intro h
  obtain ⟨hout, hm, hf, hn⟩ := stuck (fun _ => True)
  exact hn ((h (fun _ => True) s0 acts 101 [] [] before_invGo hK (acts_ok W hW) hL).2
    ⟨planted_excluded.finishedAttesterUncovered, planted_excluded.workNotStanding, planted_excluded.headsRecorded,
      planted_excluded.nothingToMerge, planted_excluded.onMain, planted_excluded.runsCurrent, planted_excluded.pending⟩
    (fun _ _ _ => trivial) hout idleTask ⟨hm, hf⟩)

/-- **The plant refutes the guarantee**: the engine's writes with the old re-admission, for every invariant of the
evidence that `s0` keeps (`KeptAll` among them) and every loads condition the fact meets. -/
theorem refutes (K : State → Prop) (hK : K s0) (L : State → List Act → Core.Time → List Act → List Act → Prop)
    (hL : L s0 acts 101 [] []) : ¬ FactKeepsProgressExcludedWith PlantedWrite ContractGo K L step :=
  refutes_of PlantedWrite (fun _ _ h => Or.inr ⟨h, rfl, rfl⟩) K hK L hL

/-- Over the contract with `OwesApart`, no fact that makes the old write meets the contract, whatever its write relation,
acts and close: the registered contract keeps this fact out. -/
theorem contract_blocks (W : State → State → List (String × Int64) → List (String × Int64) → Prop)
    («at» : Core.Time) (mid post more : List Act) (P : List (String × Int64)) :
    ¬ FactActsWith W Contract step «at» mid post s0 P (.write carried :: more) := by
  simp only [FactActsWith, ActsOKWith]
  rintro ⟨-, Q, R, -, hc, -⟩
  exact carried_not_apart ((contract_iff carried).1 hc).2

/-- The same over the registered `FactActs`. -/
theorem contract_blocks_registered («at» : Core.Time) (mid post more : List Act) (P : List (String × Int64)) :
    ¬ FactActs step «at» mid post s0 P (.write carried :: more) := by
  simp only [FactActs, ActsOK]
  rintro ⟨-, Q, R, -, hc, -⟩
  exact carried_not_apart hc.2.2.2.2.2.2.1

/-! ## The control: the engine's re-admission (the remap) -/

/-- The re-admission LEGION ruled at 22:40Z: the run of `a`'s owe moves into generation 3, its owe stays. -/
def carriedNew : State :=
  { s0 with
    generation := 3, tree := "L-7",
    openRuns := [{ generation := 3, task := "a", place := 2, role := Tester, claim := "t", entry := 1,
                   retroOpen := false }] }

theorem new_write : EngineWrite s0 carriedNew (handOffs carriedNew) [] :=
  EngineWrite.readmitCarried s0 carriedNew s0.openRuns (by decide +kernel) (by decide +kernel) (by decide +kernel)
    (by decide +kernel) (by kdecide) (by kdecide) (by decide +kernel) (by decide +kernel) (by decide +kernel)

theorem new_apart : OwesApart carriedNew :=
  owesApart_of_carried carriedNew s0.openRuns s0.owed (by decide +kernel) (by decide +kernel) (by decide +kernel)

/-- The fact with the engine's re-admission: the write, the hand-off of `a`'s start it leaves owed to its own fact
(PR-9's core event), then its close. -/
def newActs : List Act := [.write carriedNew, .event hand]

/-- The state that fact leaves. -/
def copied : State := factOf step s0 newActs 101 [] []

/-- **The control**: with the engine's re-admission the same fact meets the registered contract, keeps `OwesApart`,
and leaves `a` its remapped owe (M1) and its run, open in generation 3: the hand-off finds the owe and keeps it. -/
theorem control (reaches : Notice → Prop) :
    FactActs step 101 [] [] s0 [] newActs ∧ OwesApart carriedNew ∧ idleTask ∈ copied.tasks ∧
      copied.owed = s0.owed ∧ copied.openRuns = carriedNew.openRuns ∧ NextMove reaches copied idleTask := by
  have ht : copied.tasks = [idleTask] := by decide +kernel
  refine ⟨?_, new_apart, by rw [ht]; simp, by decide +kernel, by decide +kernel,
    .owed (by decide +kernel) (by decide +kernel)⟩
  simp only [newActs, FactActs, ActsOK, Progress.CloseOK, true_and]
  refine ⟨handOffs carriedNew, [], new_write, ?_⟩
  repeat' apply And.intro
  all_goals first | exact new_apart | exact ⟨fun _ => 0, by kdecide⟩ | kdecide

/-- Every open task of the control's result has a next move. -/
theorem control_progress (reaches : Notice → Prop) : Progressing reaches copied := by
  intro _ t ht
  have htasks : copied.tasks = [idleTask] := by decide +kernel
  have hm := ht.1
  rw [htasks] at hm
  simp only [List.mem_cons, List.not_mem_nil, or_false] at hm
  subst hm
  exact (control reaches).2.2.2.2.2

/--
info: 'Workflow.Faults.ProgressReadmitOwes.factActsWith_registered' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms factActsWith_registered
/-- info: 'Workflow.Faults.ProgressReadmitOwes.before_inv' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms before_inv
/-- info: 'Workflow.Faults.ProgressReadmitOwes.refutes_of' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes_of
/-- info: 'Workflow.Faults.ProgressReadmitOwes.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes
/--
info: 'Workflow.Faults.ProgressReadmitOwes.contract_blocks' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms contract_blocks
/--
info: 'Workflow.Faults.ProgressReadmitOwes.contract_blocks_registered' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms contract_blocks_registered
/-- info: 'Workflow.Faults.ProgressReadmitOwes.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control
/--
info: 'Workflow.Faults.ProgressReadmitOwes.control_progress' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms control_progress

end Workflow.Faults.ProgressReadmitOwes
