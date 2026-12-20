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
(`FactKeepsProgressExcludedWith W C K L`: `KeptAll` as the parameter `K`, which `ghBefore` keeps, and the fact's loads
as the parameter `L`, since `FactLoads` reads its writes as `EngineWrite`s, which the planted write is not).

The fact, from `ghBefore` (`Inv`, `before_inv`; copied from `ProgressWrites.lean`'s `ghBefore`, with `tcAfter` its
clear): the clear, then its close.

- `refutes : ∀ K L, K ghBefore → L ghBefore acts 101 [] [] → ¬ FactKeepsProgressExcludedWith PlantedWrite Contract K L
  step`, and `refutes_of` for every write relation that admits this write: after the fact `m` stands idle at its merge
  with no pull request, no owe and no run, and has no next move (`stuck`), in a result none of the close's exclusions
  names (`planted_excluded`).
- `old_gitHub_admits`, `refutes_old_github`: the GitHub write without the named gap (`OldGitHub`, `EngineWrite.gitHub`
  at 47b6ffbd: `GitHubWrite` leaves a pull request merged into another issue's branch free, and empties it here with
  no merge to take) admits the same write, so the same fact refutes the guarantee at the engine's writes with that
  GitHub write (`OldGitHubWrite`), for every `K` that holds of `ghBefore` and every `L` of the fact. `gap_blocks`: the
  engine's `gitHub` now asks
  `KeepsBranchMerge` (`Fact.lean` at 5ce6fcd8, pending LEGION's 23:31Z merger-no-pull-refused), which this write
  breaks: the named gap is what keeps the write out of the registered writes.
- `control`: the engine's `treeClear` keeps `m`'s pull request, `m` standing at its merge (LEGION 2026-12-19
  09:35:20Z), and leaves `m`'s start owed to its fact (`memberStarts`, `new_owes`); the fact that gives it by the
  engine's start of `m`'s merger run (`EngineWrite.startRun`; a merge's start is never handed to the core,
  `StartMatches`) meets the registered contract and leaves `m` its run's report (M3; no owe: the copy owes only through
  the core's events); `control_progress`: every open task of its result has a next move.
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

/-- The rows of a cleared generation before LEGION's ruling of 2026-12-19 09:35:20Z: their completion kept. -/
def OldClearedRows (rows : List Row) : Prop :=
  ∀ w ∈ rows, w.commit = "" ∧ w.verdict = "" ∧ w.summary = "" ∧ w.record = "" ∧ w.version = 0 ∧ w.report = "" ∧
    w.session = "" ∧ w.decision = default ∧ w.reviewedHead = "" ∧ w.reviews = []

/-- The issue's pull requests across a clear before LEGION's ruling of 2026-12-19 09:35:20Z: a pull request not open
deleted, whether or not a task stands at its merge. -/
def OldClearedPulls (s s' : State) : Prop :=
  PullCleared s.pullRequest s'.pullRequest ∧
    ∀ p' ∈ s'.linked, ∃ p ∈ s.linked, p' = { p with decision := p'.decision, mergeForward := p'.mergeForward,
                                                    checks := p'.checks, headChecks := p'.headChecks }

/-- A task's own pull request across a clear before LEGION's ruling of 2026-12-19 09:35:20Z. -/
def OldTaskPullCleared (t t' : Task) : Prop :=
  t' = { t with pullState := "", pullHead := "", pullMergeForward := default, pullMergedIntoIssueBase := false } ∨
    t.pullState = PullRequestOpen ∧ t' = { t with pullMergeForward := default }

/-- A tree member's clear before LEGION's ruling of 2026-12-18 23:37Z: `EngineWrite.treeClear`'s premises as they
stood then (`Fact.lean`, G25; before 2026-12-19 09:35:20Z a pull request not open was deleted and the rows kept their
completion), leaving no start to its fact. -/
def OldTreeClear (s s' : State) : Prop :=
  OldClearedRows s'.rows ∧ OldClearedPulls s s' ∧ (∀ r ∈ s'.runs, r.given = false) ∧
    s'.runs.length = s.runs.length ∧
    (∀ k, k < s.runs.length → s'.runs.getD k default = { s.runs.getD k default with given := false }) ∧
    s'.tasks.length = s.tasks.length ∧ (∀ k, k < s.tasks.length → OldTaskPullCleared (taskAt s k) (taskAt s' k)) ∧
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
    generation := 1, runningAgentsKnown := true, tasks := [mergingM],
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
theorem pulls_cleared :
    ∀ k, k < ghBefore.tasks.length → OldTaskPullCleared (taskAt ghBefore k) (taskAt tcAfter k) := by
  intro k hk
  obtain rfl : k = 0 := by have hk1 : k < 1 := hk; omega
  exact Or.inl rfl

theorem clear_old : OldTreeClear ghBefore tcAfter := by
  unfold OldTreeClear
  exact ⟨by unfold OldClearedRows; decide +kernel, by unfold OldClearedPulls PullCleared; decide +kernel, by kdecide,
    rfl, fun k hk => absurd hk (Nat.not_lt_zero k), rfl, pulls_cleared, rfl⟩

def acts : List Act := [.write tcAfter]

/-- The state the fact leaves, no engine act inside its close. -/
def planted : State := factOf step ghBefore acts 101 [] []

/-- The fact meets the registered contract over every write relation that admits the clear, leaving no start owed. -/
theorem acts_ok (W : State → State → List (String × Int64) → List (String × Int64) → Prop)
    (hW : W ghBefore tcAfter [] []) : FactActsWith W Contract step 101 [] [] ghBefore [] acts := by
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
fact from a state that keeps the invariant and `K`, its loads `L`, leaves `m` open with no next move, in a result none
of the close's exclusions names. -/
theorem refutes_of (W : State → State → List (String × Int64) → List (String × Int64) → Prop)
    (hW : W ghBefore tcAfter [] []) (K : State → Prop) (hK : K ghBefore)
    (L : State → List Act → Core.Time → List Act → List Act → Prop) (hL : L ghBefore acts 101 [] []) :
    ¬ FactKeepsProgressExcludedWith W Contract K L step := by
  intro h
  obtain ⟨hout, hm, hf, hn⟩ := stuck (fun _ => True)
  exact hn ((h (fun _ => True) ghBefore acts 101 [] [] before_inv hK (acts_ok W hW) hL).2
    ⟨planted_excluded.finishedAttesterUncovered, planted_excluded.workNotStanding, planted_excluded.headsRecorded,
      planted_excluded.nothingToMerge, planted_excluded.onMain, planted_excluded.runsCurrent, planted_excluded.pending⟩
    (fun _ _ _ => trivial) hout mergingM ⟨hm, hf⟩)

/-- **The plant refutes the guarantee**: the engine's writes with the old clear, for every invariant of the evidence
that `ghBefore` keeps (`KeptAll` among them) and every loads condition the fact meets. -/
theorem refutes (K : State → Prop) (hK : K ghBefore) (L : State → List Act → Core.Time → List Act → List Act → Prop)
    (hL : L ghBefore acts 101 [] []) : ¬ FactKeepsProgressExcludedWith PlantedWrite Contract K L step :=
  refutes_of PlantedWrite (Or.inr ⟨clear_old, rfl, rfl⟩) K hK L hL

/-! ## The same write as GitHub's state, without the named gap -/

/-- The GitHub write before the named gap `KeepsBranchMerge` (`EngineWrite.gitHub` at 47b6ffbd, `Fact.lean:564`):
GitHub's state, leaving each merge it takes owed. -/
def OldGitHub (s s' : State) (Q R : List (String × Int64)) : Prop :=
  GitHubWrite s s' ∧ Q = mergeTakes s s'.pullRequest ∧ R = []

/-- The engine's writes with the GitHub write without the gap. -/
def OldGitHubWrite (s s' : State) (Q R : List (String × Int64)) : Prop :=
  EngineWrite s s' Q R ∨ OldGitHub s s' Q R

/-- The GitHub write without the gap admits the same write: `GitHubWrite` keeps a merge to main alone, so the pull
request merged into another issue's branch may empty, and it leaves no merge to take (`mergeTakes`). -/
theorem old_gitHub_admits : OldGitHub ghBefore tcAfter [] [] := by
  have hT : mergeTakes ghBefore tcAfter.pullRequest = [] := by decide +kernel
  refine ⟨?_, hT.symm, rfl⟩
  refine ⟨fun h => absurd h.2 (by decide +kernel), fun _ _ _ => rfl, rfl, fun k hk => ⟨?_, id⟩, rfl⟩
  obtain rfl : k = 0 := by have hk1 : k < 1 := hk; omega
  rfl

/-- **The GitHub write without the gap stalls too**: the same fact, made by GitHub's state, refutes the guarantee at
the engine's writes with that GitHub write, for every invariant of the evidence that `ghBefore` keeps and every loads
condition the fact meets. -/
theorem refutes_old_github (K : State → Prop) (hK : K ghBefore)
    (L : State → List Act → Core.Time → List Act → List Act → Prop)
    (hL : L ghBefore acts 101 [] []) : ¬ FactKeepsProgressExcludedWith OldGitHubWrite Contract K L step :=
  refutes_of OldGitHubWrite (Or.inr old_gitHub_admits) K hK L hL

/-- **Control: the named gap is what excludes it.** The engine's `gitHub` asks `KeepsBranchMerge` first, which this
write breaks: `m` stands idle at its merge, its pull request merged into another issue's branch, and the write empties
that pull request. -/
theorem gap_blocks : ¬ KeepsBranchMerge ghBefore tcAfter := by
  unfold KeepsBranchMerge
  decide +kernel

/-! ## The control: the engine's clear (PR-9, member scope; LEGION 2026-12-19 09:35:20Z) -/

/-- The engine's clear refuses the plant's write: `m` stands at its merge, so its pull request is kept. -/
theorem new_refuses : ¬ ClearedPulls ghBefore tcAfter := by kdecide

/-- The engine's clear keeps `m`'s pull request, which holds no merge forward, decision or checks, so it writes
`ghBefore` again; it leaves `m`'s start owed to its fact: `m` runs at its merge with no owe and no open run. -/
theorem new_owes : memberStarts ghBefore = [("m", 1)] := by decide +kernel

theorem new_write : EngineWrite ghBefore ghBefore [("m", 1)] [] := by
  have h := EngineWrite.treeClear ghBefore ghBefore (by kdecide) (by kdecide) (by kdecide) rfl
    (fun k hk => absurd hk (Nat.not_lt_zero k)) rfl
    (fun k hk => by obtain rfl : k = 0 := (by have hk1 : k < 1 := hk; omega); exact Or.inl rfl) rfl
  rw [new_owes] at h
  exact h

/-- The open run of `m`'s merger. -/
def mergerOpen : OpenRun :=
  { generation := 1, task := "m", place := 1, role := Merger, claim := "mer", entry := 1, retroOpen := false }

def mergerRun : Run := { (default : Run) with task := "m", place := 1, role := Merger, claim := "mer", entry := 1 }

/-- The engine's start of `m`'s merger run. -/
def started : State := startWrite ghBefore mergerOpen mergerRun []

theorem start_write : EngineWrite ghBefore started [] [("m", 1)] :=
  EngineWrite.startRun ghBefore mergerOpen mergerRun [] rfl (by decide +kernel) rfl rfl rfl rfl rfl
    (fun _ => by decide +kernel) (Or.inl (by decide +kernel)) (by unfold StartsStep; decide +kernel)
    (by decide +kernel) (by decide +kernel)

def newActs : List Act := [.write ghBefore, .write started]

/-- The state the fact leaves with the engine's clear and the start it owes. -/
def copied : State := factOf step ghBefore newActs 101 [] []

/-- **The control**: with the engine's clear, the fact must give `m`'s start; given by its merger run's start, the fact
meets the registered contract and leaves `m` its run's report (M3). -/
theorem control (reaches : Notice → Prop) :
    FactActs step 101 [] [] ghBefore [] newActs ∧ mergingM ∈ copied.tasks ∧ copied.openRuns = [mergerOpen] ∧
      NextMove reaches copied mergingM := by
  have ht : copied.tasks = [mergingM] := by decide +kernel
  refine ⟨?_, by rw [ht]; simp, by decide +kernel,
    .report (by decide +kernel) (by decide +kernel) (Workflow.Progress.Close.reportOpen_of_by (by decide +kernel))⟩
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
info: 'Workflow.Faults.ProgressTreeClearStall.old_gitHub_admits' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms old_gitHub_admits
/--
info: 'Workflow.Faults.ProgressTreeClearStall.refutes_old_github' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms refutes_old_github
/-- info: 'Workflow.Faults.ProgressTreeClearStall.gap_blocks' depends on axioms: [propext] -/
#guard_msgs in #print axioms gap_blocks
/-- info: 'Workflow.Faults.ProgressTreeClearStall.new_refuses' depends on axioms: [propext] -/
#guard_msgs in #print axioms new_refuses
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
