import Cores.Workflow.Progress

/-!
# A fact of the copy that leaves an open task with no next move

A whole fact (a re-admission write, the hand-off the write leaves owed, and the close) from a state that keeps the
invariant, meeting every contract `FactActs` states but one, which the statement names in the loader's contract:

- **The owe beside an old run** (`OwesApart`): a task carried by a re-admission stands owed, its owe beside the open run
  of the old generation that carries its entry (`admit/admit.go:2234-2420` keeps both). The hand-off of its start finds
  the owe and changes nothing (`Step.lean:800-804`: the task already waits for nothing); the close's `Settle` ends the
  old run and withdraws the owe with it (`endOverRuns`). The task stands idle with nothing owed and no run: no next move
  (`apart_fact_iff`, `apart_no_progress`).

This file also held, until LEGION's rule of 2026-12-18 08:34Z, the finding **the stale hand-off** (the exclusion
`HandOffNotStale`): a task carried by a re-admission waited for its agent on a wait of the old generation, the engine
handed its start (`adoptWaits`, `corerun/workflowcore/events.go:120-160`), and the copy's `awaitAgent` took its free
branch, owing the start but leaving the task waiting for its agent; the close withdrew the old wait and the task had no
next move. That finding is fixed: the free branch of `awaitAgent` now ends the task's wait (`HandOffEndsWait.lean`:
`handOff_ends_wait`, `handOff_backed`, and the same trace now ending in M1, `stale_moves`, `owed_moves`), and the copy
before the fix is planted as `Faults/HandOffKeepsWait.lean` and `Faults/OwedKeepsWait.lean` (branch
`infra-6532/handoff-free-ends-wait`), each refuted by `handOff_backed`. `HandOffNotStale` left `EventOK`, and the
theorems of that finding (`stale_eventOK_iff`, `stale_not_held`, `stale_fact_iff`, `stale_event_breaks`,
`stale_no_progress`, with their fixtures) are false of the fixed copy and were deleted.
-/

namespace Workflow.ProgressEventsFindings

open Workflow Progress

/-- Unfold the statement's predicates the kernel decides, then decide. -/
macro "kdecide" : tactic => `(tactic| (
  try dsimp only [Rows.Contract, Rows.ImplementsAtSteps, OneMerge, OwesApart, EntriesBelow, RunsApart, NoHolds,
    Occupants, Readmitted, StartMatches, IdleCarried, IdsPositive, IdsRoom]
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

/-- The re-admission into generation 3. -/
def apart1 : State := { apart0 with generation := 3 }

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

theorem apart_readmitted : Readmitted apart0 apart1 := by kdecide

/-- Every contract of the fact holds but `OwesApart` after the re-admission. -/
theorem apart_fact_iff : FactActs step 101 [] apart0 [] apartActs ↔ OwesApart apart1 := by
  simp only [apartActs, FactActs, ActsOK, CloseOK, true_and]
  constructor
  · rintro ⟨Q, R, -, hc, -⟩
    exact hc.2.2.2.2.2.2.1
  · intro h
    have hok : EventOK apart1 hand := by
      refine ⟨fun _ => by kdecide, fun _ => by kdecide, ?_, ?_, ?_, ?_⟩
      all_goals intro hk
      all_goals simp [hand, NewAwaitAgent, EventAwaitAgent, EventDelivered, EventReport, EventPullRequest] at hk
    refine ⟨handOffs apart1, [], EngineWrite.readmit _ _ apart_readmitted,
      ⟨by kdecide, rfl, by kdecide, ⟨fun _ => 0, by kdecide⟩, by kdecide,
        by kdecide, h, by kdecide, by kdecide, by kdecide⟩,
      by kdecide, by kdecide, hok, by kdecide, by kdecide, by kdecide, by kdecide⟩

theorem apart_not : ¬ OwesApart apart1 := by kdecide

/-- The hand-off finds the owe and changes nothing. -/
theorem apart_hand_still : step apart1 hand = (apart1, []) := by kdecide

theorem apart_end :
    (factOf step apart0 apartActs 101 []).tasks = [idleTask] ∧ (factOf step apart0 apartActs 101 []).owed = [] ∧
      (factOf step apart0 apartActs 101 []).openRuns = [] ∧ (factOf step apart0 apartActs 101 []).outOfWorkflow = false := by
  kdecide

/-- After the fact, the task stands idle with nothing owed and no run: it has no next move. -/
theorem apart_no_progress (reaches : Notice → Prop) : ¬ Progressing reaches (factOf step apart0 apartActs 101 []) := by
  intro h
  obtain ⟨ht, hw, hr, ho⟩ := apart_end
  have hn := h ho idleTask ⟨by rw [ht]; simp, by kdecide⟩
  have hA : ¬ Attesting idleTask := by kdecide
  have hph : phaseAt idleTask = Testing := by kdecide
  cases hn with
  | owed _ hs =>
    obtain ⟨o, hm, -⟩ := hs
    rw [hw] at hm
    exact absurd hm (List.not_mem_nil)
  | held _ _ hwa _ _ _ _ => exact absurd hwa (by kdecide)
  | report _ hs =>
    obtain ⟨r, hm, -⟩ := hs
    rw [hr] at hm
    exact absurd hm (List.not_mem_nil)
  | read ha _ => exact hA ha
  | join _ hj => exact absurd hj (by kdecide)
  | waitsOn ha _ _ => exact hA ha
  | notice _ hn _ =>
    cases hn
    all_goals first
      | exact absurd (hph.symm.trans ‹phaseAt idleTask = Accepting›) (by decide)
      | exact absurd (hph.symm.trans ‹phaseAt idleTask = Implementing›) (by decide)
      | exact absurd (hph.symm.trans ‹phaseAt idleTask = Merging›) (by decide)
      | exact absurd (hph.symm.trans ‹phaseAt idleTask = Reviewing›) (by decide)
  | mergeQueued hm => exact absurd (hph.symm.trans hm.2.1) (by decide)
  | needsWait hu _ _ _ _ => exact absurd hu.2.2 (by kdecide)
  | startReady hu _ => exact absurd hu.2.2 (by kdecide)

/-- info: 'Workflow.ProgressEventsFindings.apart_fact_iff' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms apart_fact_iff
/-- info: 'Workflow.ProgressEventsFindings.apart_no_progress' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms apart_no_progress

end Workflow.ProgressEventsFindings
