import Cores.Workflow.Faults.ProgressReadmitOwes

/-!
# ProgressTreeClearStall: a tree member's clear that left no start, refuted by one fact

INFRA-6532 part (b). Before LEGION's ruling of 2026-12-18 23:37Z (PR-9, member scope) the engine's `treeClear`
(`Fact.lean`, G25: `ClearTreeGeneration`, `record/store_generation.go:56-81`, from `admit/admit.go:2500`) had the
premises it has now and left no start to its fact (`EngineWrite s s' [] []`). WritesG2's route
`Writes.ReviewRoutes.treeClear_route_breaks` (`ProgressWrites.lean`) breaks the ledger with it: `m` stands idle at its
merge carrying its pull request merged into another issue's branch (M7), the clear empties the pull request, and `m`
carries nothing. Here that route is a whole fact.

The plant is that write (`OldTreeClear`) among the engine's writes (`PlantedWrite`). The written state meets the
registered contract (`Contract`), so the plant is stated over it, with the shape of `ProgressReadmitOwes`
(`FactKeepsProgressExcludedWith W C K`, `Kept` as the parameter `K`, which `ghBefore` keeps: no evidence,
`before_no_evidence`).

The fact, from `ghBefore` (`Inv`, `before_inv`; copied from `ProgressWrites.lean`'s `ghBefore`, with `tcAfter` its
clear): the clear, then its close.

- `refutes : ∀ K, K ghBefore → ¬ FactKeepsProgressExcludedWith PlantedWrite Contract K step`, and `refutes_of` for
  every write relation that admits this write: after the fact `m` stands idle at its merge with no pull request, no
  owe and no run, and has no next move (`stuck`), in a result none of the close's exclusions names
  (`planted_excluded`).
- `gitHub_admits`, `refutes_registered`: the engine's writes admit the same write as GitHub's state (`EngineWrite.gitHub`:
  `GitHubWrite` leaves a pull request merged into another issue's branch free, and empties it here with no merge to
  take), so the same fact refutes the guarantee at `EngineWrite` and `Contract` too, for every `K` that holds of
  `ghBefore`: the copy's own stall, which the change of `treeClear` alone does not close.
- `control`: the engine's `treeClear` leaves `m`'s start owed to its fact (`memberStarts`, `new_owes`); the fact that
  gives it by the engine's start of `m`'s merger run (`EngineWrite.startRun`; a merge's start is never handed to the
  core, `StartMatches`) meets the registered contract and leaves `m` its run's report (M3; no owe: the copy owes only
  through the core's events); `control_progress`: every open task of its result has a next move.
-/

namespace Workflow.Faults.ProgressTreeClearStall

open Workflow Workflow.Progress
open Workflow.Faults.ProgressReadmitOwes (ActsOKWith FactActsWith InvWith FactKeepsProgressExcludedWith
  not_finishedAttesterUncovered)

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
  try unfold IdsPositive
  try unfold ClearedRows
  try unfold ClearedPulls
  try unfold PullCleared
  try unfold TaskPullCleared
  try unfold StartRows
  repeat' apply And.intro
  all_goals decide +kernel))

/-! ## The plant -/

/-- A tree member's clear before LEGION's ruling of 2026-12-18 23:37Z: `EngineWrite.treeClear`'s premises
(`Fact.lean`, G25), leaving no start to its fact. -/
def OldTreeClear (s s' : State) : Prop :=
  ClearedRows s'.rows ∧ ClearedPulls s s' ∧ (∀ r ∈ s'.runs, r.given = false) ∧ s'.runs.length = s.runs.length ∧
    (∀ k, k < s.runs.length → s'.runs.getD k default = { s.runs.getD k default with given := false }) ∧
    s'.tasks.length = s.tasks.length ∧ (∀ k, k < s.tasks.length → TaskPullCleared (taskAt s k) (taskAt s' k)) ∧
    s' = { s with rows := s'.rows, runs := s'.runs, pullRequest := s'.pullRequest, linked := s'.linked,
                  tasks := s'.tasks, closeHeld := s'.closeHeld }

/-- The planted writes: the engine's, with the old clear. -/
def PlantedWrite (s s' : State) (Q R : List (String × Int64)) : Prop :=
  EngineWrite s s' Q R ∨ (OldTreeClear s s' ∧ Q = [] ∧ R = [])

/-! ## The fact (`ProgressWrites.lean`'s `ghBefore` and `tcAfter`, copied) -/

def mergeStep : LineStep := { (default : LineStep) with phase := Merging, role := Merger, claim := "mer" }

/-- `m` runs idle at its merge. -/
def mergingM : Task := { (default : Task) with id := "m", line := [mergeStep], «at» := 1, state := TaskRunning }

/-- `m`'s pull request merged into another issue's branch, which `m`, idle at its merge, carries (M7). -/
def ghBefore : State :=
  { (default : State) with
    runningAgentsKnown := true, tasks := [mergingM],
    pullRequest := { (default : PullRequest) with
      state := PullRequestMerged, head := "h1", task := "m", mergedIntoIssueBase := true } }

/-- A tree member's clear: `m`'s pull request cleared. -/
def tcAfter : State := { ghBefore with pullRequest := default }

theorem before_inv : Inv ghBefore := by
  repeat' apply And.intro
  all_goals first | exact ⟨fun _ => 0, by kdecide⟩ | kdecide

/-- `ghBefore` has no evidence, so it keeps `Kept` (`kept_empty`, `ProgressKept.lean:27`). -/
theorem before_no_evidence : ghBefore.evidence = [] := rfl

/-- Before the fact, `m` has a next move: the notice of its merge into another issue's branch (M7). -/
theorem before_moves : NextMove (fun _ => True) ghBefore mergingM :=
  .notice _ (.mergedIntoIssueBase (by decide +kernel) (by decide +kernel) (by decide +kernel) (by decide +kernel))
    trivial

/-- The clear empties no task's own pull request it did not have: `m`'s is empty already. -/
theorem pulls_cleared : ∀ k, k < ghBefore.tasks.length → TaskPullCleared (taskAt ghBefore k) (taskAt tcAfter k) := by
  intro k hk
  obtain rfl : k = 0 := by have hk1 : k < 1 := hk; omega
  exact Or.inl rfl

theorem clear_old : OldTreeClear ghBefore tcAfter := by
  unfold OldTreeClear
  exact ⟨by kdecide, by kdecide, by kdecide, rfl, fun k hk => absurd hk (Nat.not_lt_zero k), rfl, pulls_cleared, rfl⟩

def acts : List Act := [.write tcAfter]

/-- The state the fact leaves, no engine act inside its close. -/
def planted : State := factOf step ghBefore acts 101 []

/-- The fact meets the registered contract over every write relation that admits the clear, leaving no start owed. -/
theorem acts_ok (W : State → State → List (String × Int64) → List (String × Int64) → Prop)
    (hW : W ghBefore tcAfter [] []) : FactActsWith W Contract step 101 [] ghBefore [] acts := by
  simp only [acts, FactActsWith, ActsOKWith, Progress.CloseOK, ActsOK, true_and]
  refine ⟨[], [], hW, ?_⟩
  repeat' apply And.intro
  all_goals first | exact ⟨fun _ => 0, by kdecide⟩ | kdecide

/-- **`m` is stuck**: after the fact it stands idle at its merge, open, with no pull request, no owe and no run,
whatever notices reach. -/
theorem stuck (reaches : Notice → Prop) :
    planted.outOfWorkflow = false ∧ mergingM ∈ planted.tasks ∧ Finished mergingM = false ∧
      ¬ NextMove reaches planted mergingM := by
  have ht : planted.tasks = [mergingM] := by decide +kernel
  have hw : planted.owed = [] := by decide +kernel
  have hr : planted.openRuns = [] := by decide +kernel
  have hA : ¬ Attesting mergingM := by decide +kernel
  refine ⟨by decide +kernel, by rw [ht]; simp, by decide +kernel, fun hn => ?_⟩
  cases hn with
  | owed _ hs =>
    obtain ⟨o, hm, -⟩ := hs
    rw [hw] at hm
    exact absurd hm List.not_mem_nil
  | held _ _ hwa _ _ _ _ => exact absurd hwa (by decide +kernel)
  | report _ hs =>
    obtain ⟨r, hm, -⟩ := hs
    rw [hr] at hm
    exact absurd hm List.not_mem_nil
  | read ha _ => exact hA ha
  | join _ hj => exact absurd hj (by decide +kernel)
  | waitsOn ha _ _ => exact hA ha
  | notice _ hn _ =>
    cases hn
    all_goals first
      | exact absurd ‹phaseAt mergingM = Accepting› (by decide +kernel)
      | exact absurd ‹phaseAt mergingM = Implementing› (by decide +kernel)
      | exact absurd ‹phaseAt mergingM = Reviewing› (by decide +kernel)
      | exact absurd ‹planted.pullRequest.state = PullRequestMerged› (by decide +kernel)
      | exact absurd ‹planted.pullRequest.state = PullRequestClosed› (by decide +kernel)
  | mergeQueued hm => exact absurd hm.2.2 (by decide +kernel)
  | needsWait hu _ _ _ _ => exact absurd hu.2.2 (by decide +kernel)
  | startReady hu _ => exact absurd hu.2.2 (by decide +kernel)

/-- The planted result holds none of the close's exclusions (`Close.Excluded`). -/
theorem planted_excluded : Close.Excluded planted := by
  constructor <;> first | decide +kernel | exact not_finishedAttesterUncovered (by decide +kernel)

/-- **The clear refutes the guarantee** over every write relation that admits it, with the registered contract: one
fact from a state that keeps the invariant and `Kept` leaves `m` open with no next move, in a result none of the
close's exclusions names. -/
theorem refutes_of (W : State → State → List (String × Int64) → List (String × Int64) → Prop)
    (hW : W ghBefore tcAfter [] []) (K : State → Prop) (hK : K ghBefore) :
    ¬ FactKeepsProgressExcludedWith W Contract K step := by
  intro h
  obtain ⟨hout, hm, hf, hn⟩ := stuck (fun _ => True)
  exact hn ((h (fun _ => True) ghBefore acts 101 [] before_inv hK (acts_ok W hW)).2 planted_excluded
    (fun _ _ _ => trivial) hout mergingM ⟨hm, hf⟩)

/-- **The plant refutes the guarantee**: the engine's writes with the old clear, for every invariant of the evidence
that `ghBefore` keeps (`Kept` among them, by `before_no_evidence`). -/
theorem refutes (K : State → Prop) (hK : K ghBefore) : ¬ FactKeepsProgressExcludedWith PlantedWrite Contract K step :=
  refutes_of PlantedWrite (Or.inr ⟨clear_old, rfl, rfl⟩) K hK

/-! ## The same write as GitHub's state -/

/-- The engine's writes admit the same write as GitHub's state: `GitHubWrite` keeps a merge to main alone, so the pull
request merged into another issue's branch may empty, and it leaves no merge to take (`mergeTakes`). -/
theorem gitHub_admits : EngineWrite ghBefore tcAfter [] [] := by
  have hT : mergeTakes ghBefore tcAfter.pullRequest = [] := by decide +kernel
  have hG : GitHubWrite ghBefore tcAfter := by
    refine ⟨fun h => absurd h.2 (by decide +kernel), fun _ _ _ => rfl, rfl, fun k hk => ⟨?_, id⟩, rfl⟩
    obtain rfl : k = 0 := by have hk1 : k < 1 := hk; omega
    rfl
  have h := EngineWrite.gitHub ghBefore tcAfter hG
  rw [hT] at h
  exact h

/-- **The registered writes stall too**: the same fact, made by GitHub's state, refutes the guarantee at `EngineWrite`
and `Contract`, for every invariant of the evidence that `ghBefore` keeps. -/
theorem refutes_registered (K : State → Prop) (hK : K ghBefore) :
    ¬ FactKeepsProgressExcludedWith EngineWrite Contract K step :=
  refutes_of EngineWrite gitHub_admits K hK

/-! ## The control: the engine's clear (PR-9, member scope) -/

/-- The engine's clear leaves `m`'s start owed to its fact: `m` runs at its merge with no owe and no open run. -/
theorem new_owes : memberStarts tcAfter = [("m", 1)] := by decide +kernel

theorem new_write : EngineWrite ghBefore tcAfter [("m", 1)] [] := by
  have h := EngineWrite.treeClear ghBefore tcAfter (by kdecide) (by kdecide) (by kdecide) rfl
    (fun k hk => absurd hk (Nat.not_lt_zero k)) rfl pulls_cleared rfl
  rw [new_owes] at h
  exact h

/-- The open run of `m`'s merger. -/
def mergerOpen : OpenRun :=
  { generation := 0, task := "m", place := 1, role := Merger, claim := "mer", entry := 1, retroOpen := false }

def mergerRun : Run := { (default : Run) with task := "m", place := 1, role := Merger, claim := "mer", entry := 1 }

/-- The engine's start of `m`'s merger run. -/
def started : State := startWrite tcAfter mergerOpen mergerRun []

theorem start_write : EngineWrite tcAfter started [] [("m", 1)] :=
  EngineWrite.startRun tcAfter mergerOpen mergerRun [] rfl (by decide +kernel) rfl rfl rfl rfl rfl
    (fun _ => by decide +kernel) (Or.inl (by decide +kernel))

def newActs : List Act := [.write tcAfter, .write started]

/-- The state the fact leaves with the engine's clear and the start it owes. -/
def copied : State := factOf step ghBefore newActs 101 []

/-- **The control**: with the engine's clear, the fact must give `m`'s start; given by its merger run's start, the fact
meets the registered contract and leaves `m` its run's report (M3). -/
theorem control (reaches : Notice → Prop) :
    FactActs step 101 [] ghBefore [] newActs ∧ mergingM ∈ copied.tasks ∧ copied.openRuns = [mergerOpen] ∧
      NextMove reaches copied mergingM := by
  have ht : copied.tasks = [mergingM] := by decide +kernel
  refine ⟨?_, by rw [ht]; simp, by decide +kernel, .report (by decide +kernel) (by decide +kernel)⟩
  simp only [newActs, FactActs, ActsOK, Progress.CloseOK, true_and]
  refine ⟨[("m", 1)], [], new_write, ?_⟩
  repeat' apply And.intro
  all_goals first
    | exact ⟨fun _ => 0, by kdecide⟩
    | (refine ⟨[], [("m", 1)], start_write, ?_⟩
       repeat' apply And.intro
       all_goals first | exact ⟨fun _ => 0, by kdecide⟩ | kdecide)
    | kdecide

/-- Every open task of the control's result has a next move. -/
theorem control_progress (reaches : Notice → Prop) : Progressing reaches copied := by
  intro _ t ht
  have htasks : copied.tasks = [mergingM] := by decide +kernel
  have hm := ht.1
  rw [htasks] at hm
  simp only [List.mem_cons, List.not_mem_nil, or_false] at hm
  subst hm
  exact (control reaches).2.2.2

/--
info: 'Workflow.Faults.ProgressTreeClearStall.before_inv' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms before_inv
/-- info: 'Workflow.Faults.ProgressTreeClearStall.clear_old' depends on axioms: [propext, Quot.sound] -/
#guard_msgs in #print axioms clear_old
/--
info: 'Workflow.Faults.ProgressTreeClearStall.refutes_of' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms refutes_of
/-- info: 'Workflow.Faults.ProgressTreeClearStall.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes
/--
info: 'Workflow.Faults.ProgressTreeClearStall.gitHub_admits' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms gitHub_admits
/--
info: 'Workflow.Faults.ProgressTreeClearStall.refutes_registered' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms refutes_registered
/--
info: 'Workflow.Faults.ProgressTreeClearStall.new_write' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms new_write
/--
info: 'Workflow.Faults.ProgressTreeClearStall.start_write' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms start_write
/--
info: 'Workflow.Faults.ProgressTreeClearStall.control' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms control
/--
info: 'Workflow.Faults.ProgressTreeClearStall.control_progress' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms control_progress

end Workflow.Faults.ProgressTreeClearStall
