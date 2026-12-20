import Cores.Workflow.Progress

/-!
# Facts of the copy that left an open task with no next move, and the rulings that closed them

This file held findings of the copy's events: each a whole fact from a state that keeps the invariant, meeting every
contract `FactActs` states but one, that left an open task with no next move. Each is fixed; the file keeps the fact
whose finding it held, now shown to move.

- **The owe beside an old run** (`OwesApart`): a task carried by a re-admission stood owed, its owe beside the open run
  of the old generation that carries its entry (`admit/admit.go:2234-2420` keeps both). The hand-off of its start found
  the owe and changed nothing (`Step.lean:800-804`: the task already waits for nothing); the close's `Settle` ended the
  old run and withdrew the owe with it (`endOverRuns`), and the task stood idle with nothing owed and no run. LEGION's
  ruling of 2026-12-18 22:40Z (OwesApart (a), remap form) moves the old generation's open runs and owes into the new
  generation where it carries their task at their place (`EngineWrite.readmitCarried`, `carriedRuns`, `carriedOwes`,
  `Fact.lean`), so `OwesApart` holds after the write (`owesApart_of_carried`) and the same fact meets `FactActs` and
  leaves the task its owed start (M1): `apart_moves`. The copy before that ruling is planted as
  `Faults/ProgressReadmitOwes.lean`. The finding's theorems (`apart_readmitted`, `apart_fact_iff`, `apart_not`,
  `apart_hand_still`, `apart_end`, `apart_no_progress`) are false of the fixed copy and were deleted.
- **The stale hand-off** (the exclusion `HandOffNotStale`, held here until LEGION's rule of 2026-12-18 08:34Z): a task
  carried by a re-admission waited for its agent on a wait of the old generation, the engine handed its start
  (`adoptWaits`, `corerun/workflowcore/events.go:120-160`), and the copy's `awaitAgent` took its free branch, owing the
  start but leaving the task waiting for its agent; the close withdrew the old wait and the task had no next move. The
  free branch of `awaitAgent` now ends the task's wait (`HandOffEndsWait.lean`: `handOff_ends_wait`, `handOff_backed`,
  and the same trace now ending in M1, `stale_moves`, `owed_moves`), and the copy before the fix is planted as
  `Faults/HandOffKeepsWait.lean` and `Faults/OwedKeepsWait.lean` (branch `infra-6532/handoff-free-ends-wait`), each
  refuted by `handOff_backed`. `HandOffNotStale` left `EventOK`, and the theorems of that finding (`stale_eventOK_iff`,
  `stale_not_held`, `stale_fact_iff`, `stale_event_breaks`, `stale_no_progress`, with their fixtures) were deleted.
-/

namespace Workflow.ProgressEventsFindings

open Workflow Progress

/-- Unfold the statement's predicates the kernel decides, then decide. -/
macro "kdecide" : tactic => `(tactic| (
  try dsimp only [Rows.Contract, Rows.ImplementsAtSteps, OneMerge, OwesApart, EntriesBelow, RunsApart, NoHolds,
    Occupants, StartMatches, IdleCarried, IdsPositive, RowsCarried, OpenRunsRemapped]
  decide +kernel))

def implStep : LineStep :=
  { (default : LineStep) with
    phase := Implementing, role := Implementer, claim := "i", implements := true, type := TypeImplementation }

def testStep : LineStep :=
  { (default : LineStep) with phase := Testing, role := Tester, claim := "t", type := TypeTesting }

def base : State :=
  { (default : State) with
    issue := "L-7", generation := 2, owner := "L-1/architect", runningAgentsKnown := true, lastEffect := 10 }

/-- The start of task `a`'s test step, as the engine hands it. -/
def startA : Owe := { (default : Owe) with claim := "t", role := Tester, task := "a", place := 2, phase := Testing }

def hand : Event := NewAwaitAgent 100 startA

/-! ## The owe beside an old run -/

/-- Task `a` runs its test step, waiting for nothing. -/
def idleTask : Task :=
  { (default : Task) with id := "a", line := [implStep, testStep], «at» := 2, state := TaskRunning, wait := "" }

/-- `a` stands owed at its test step, the run of that owe open, of generation 2. -/
def apart0 : State :=
  { base with
    tasks := [idleTask],
    owed := [{ effect := 5, claim := "t", task := "a", place := 2, role := Tester, entry := 1 }],
    openRuns := [{ generation := 2, task := "a", place := 2, role := Tester, claim := "t", entry := 1, retroOpen := false }],
    entries := [{ role := Tester, entry := 1 }] }

/-- The re-admission into generation 3 (`EngineWrite.readmitCarried`): `a` carried where it stood, the run of its owe
moved into generation 3 (`carriedRuns`), its owe kept (`carriedOwes`), the issue rooting its own tree. -/
def apart1 : State :=
  { apart0 with
    generation := 3, tree := "L-7",
    openRuns := [{ generation := 3, task := "a", place := 2, role := Tester, claim := "t", entry := 1,
                   retroOpen := false }] }

def apartActs : List Act := [.write apart1, .event hand]

theorem apart0_ledger : Ledger [] apart0 := by
  intro t ht
  simp only [apart0, base, List.mem_cons, List.not_mem_nil, or_false] at ht
  subst ht
  refine ⟨by kdecide, fun _ => ?_⟩
  refine ⟨?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, fun _ hw => absurd hw (by kdecide)⟩ <;> kdecide

theorem apart0_inv : Inv apart0 :=
  ⟨⟨by kdecide, rfl, by kdecide, ⟨fun _ => 0, by kdecide⟩, by kdecide,
      by kdecide, by kdecide, by kdecide, by kdecide, by kdecide⟩,
    by kdecide, apart0_ledger, by kdecide⟩

theorem apart_write : EngineWrite apart0 apart1 (handOffs apart1) [] :=
  EngineWrite.readmitCarried apart0 apart1 apart0.openRuns (by decide +kernel) (by decide +kernel) (by decide +kernel)
    (by decide +kernel) (by kdecide) (by kdecide) (by decide +kernel) (by decide +kernel) (by decide +kernel)

theorem apart_apart : OwesApart apart1 :=
  owesApart_of_carried apart1 apart0.openRuns apart0.owed (by decide +kernel) (by decide +kernel) (by decide +kernel)

/-- **The owe beside an old run now moves.** From `apart0`, which keeps the invariant, the re-admission LEGION ruled at
22:40Z keeps `OwesApart`; the fact (the re-admission, the hand-off, the close) meets `FactActs`, and every open task of
its result has a next move: `a` keeps its owed start (M1). -/
theorem apart_moves (reaches : Notice → Prop) :
    FactActs step 101 [] [] apart0 [] apartActs ∧ Progressing reaches (factOf step apart0 apartActs 101 [] []) := by
  have ht : (factOf step apart0 apartActs 101 [] []).tasks = [idleTask] := by decide +kernel
  refine ⟨?_, fun _ t hto => ?_⟩
  · simp only [apartActs, FactActs, ActsOK, Progress.CloseOK, true_and]
    refine ⟨handOffs apart1, [], apart_write, ?_⟩
    repeat' apply And.intro
    all_goals first | exact apart_apart | exact True.intro | exact rfl | exact ⟨fun _ => 0, by kdecide⟩ | kdecide
  · have hm := hto.1
    rw [ht] at hm
    simp only [List.mem_cons, List.not_mem_nil, or_false] at hm
    subst hm
    exact .owed (by decide +kernel) (by decide +kernel)

/-- info: 'Workflow.ProgressEventsFindings.apart_moves' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms apart_moves

end Workflow.ProgressEventsFindings
