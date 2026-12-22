import Cores.Workflow.Progress
import Cores.Workflow.ProgressStated

/-!
# A fact of the copy that leaves an open task with no next move

A whole fact (a re-admission write, a hand-off of the task's start, and the close) from a state that keeps the
invariant, meeting every contract the statement reads (`FactActsL`, `ProgressStated.lean`) and every contract of the
proof's `FactActs` but one:

- **The owe beside an old run** (`OwesApart`; the classification's SHARED row "Re-admission carrying open runs"): a
  task carried by a re-admission stands owed, its owe beside the open run of the old generation that carries its entry
  (`admit/admit.go:2234-2420` keeps both). The hand-off of its start finds the owe and changes nothing (`awaitAgent`'s
  free branch, `Step.lean`: the task already waits for nothing); the close's `Settle` ends the old run and withdraws the
  owe with it (`endOverRuns`). The task stands idle with nothing owed and no run: no next move (`apart_fact_iff`,
  `apart_no_progress`). `apart_stalls` is the control of `fact_keeps_progress_step`'s split on `OwesApart`
  (`ProgressFinal.lean`): guarantee 1 is false there, so its branch is a `sorry` naming that row.

On b66fed97's copy this file also held the finding **the stale hand-off**, which LEGION's rule of 2026-12-18 08:34Z
fixed there by ending the task's wait in `awaitAgent`'s free branch. #10082's free branch leaves the wait, and the
classification's row "Hand-off ends the wait" says #10082 reaches no hand-off of a task waiting for its agent with no
held start of the generation: `Ledger` keeps that held start for every task, exempt or not (`Progress.lean`), so the
hand-off of such a task meets its held start and changes nothing (`ProgressEvents.awaitAgent_keeps_of`).
-/

namespace Workflow.ProgressEventsFindings

open Workflow Progress

/-- Unfold the statement's predicates the kernel decides, then decide. -/
macro "kdecide" : tactic => `(tactic| (
  try dsimp only [Rows.Contract, Rows.ImplementsAtSteps, OneMerge, OwesApart, EntriesBelow, RunsApart, NoHolds,
    Occupants, Readmitted, StartMatches, IdleCarried, IdsPositive]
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
  refine ⟨by kdecide, fun _ hw => absurd hw (by kdecide), fun _ => ?_⟩
  refine ⟨?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, fun _ hw => absurd hw (by kdecide),
    fun _ hra => absurd hra.2.1 (by kdecide)⟩ <;> kdecide

theorem apart0_inv : Inv apart0 :=
  ⟨⟨by kdecide, rfl, by kdecide, ⟨fun _ => 0, by kdecide⟩, by kdecide,
      by kdecide, by kdecide, by kdecide, by kdecide, by kdecide⟩,
    by kdecide, apart0_ledger, by kdecide⟩

theorem apart_readmitted : Readmitted apart0 apart1 := by kdecide

/-- Every contract of the fact holds but `OwesApart` after the re-admission. -/
theorem apart_fact_iff : FactActs step 101 [] [] apart0 [] apartActs ↔ OwesApart apart1 := by
  simp only [apartActs, FactActs, ActsOK, Progress.CloseOK, true_and]
  constructor
  · rintro ⟨Q, R, -, hc, -⟩
    exact hc.2.2.2.2.2.2.1
  · intro h
    have hok : EventOK apart1 hand := by
      refine ⟨fun _ => by kdecide, ?_, ?_, ?_, ?_⟩
      all_goals intro hk
      all_goals simp [hand, NewAwaitAgent, EventAwaitAgent, EventDelivered, EventReport, EventPullRequest] at hk
    refine ⟨[], [], EngineWrite.readmit _ _ apart_readmitted,
      ⟨by kdecide, rfl, by kdecide, ⟨fun _ => 0, by kdecide⟩, by kdecide,
        by kdecide, h, by kdecide, by kdecide, by kdecide⟩,
      by kdecide, by kdecide, hok, by kdecide, by kdecide, by kdecide, by kdecide⟩

theorem apart_not : ¬ OwesApart apart1 := by kdecide

/-- The hand-off finds the owe and changes nothing. -/
theorem apart_hand_still : step apart1 hand = (apart1, []) := by kdecide

theorem apart_end :
    (factOf step apart0 apartActs 101 [] []).tasks = [idleTask] ∧ (factOf step apart0 apartActs 101 [] []).owed = [] ∧
      (factOf step apart0 apartActs 101 [] []).openRuns = [] ∧
      (factOf step apart0 apartActs 101 [] []).outOfWorkflow = false := by
  kdecide

/-- After the fact, the task stands idle with nothing owed and no run: it has no next move. -/
theorem apart_no_progress (reaches : Notice → Prop) :
    ¬ Progressing reaches (factOf step apart0 apartActs 101 [] []) := by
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
  | startReady _ hu _ => exact absurd hu.2.2 (by kdecide)
  | heldByVerifying hv _ => exact absurd hv (by kdecide)
  | rerunOwed hm _ => exact absurd (hph.symm.trans hm.2.1) (by decide)
  | rerunReport hm _ => exact absurd (hph.symm.trans hm.2.1) (by decide)
  | rerunHeld _ hm => exact absurd (hph.symm.trans hm.2.1) (by decide)
  | rerunSettle hm _ => exact absurd (hph.symm.trans hm.2.1) (by decide)
  | replacement _ hm _ => exact absurd (hph.symm.trans hm) (by decide)

/-- **The `OwesApart` split's control** (`fact_keeps_progress_step`, `ProgressFinal.lean`; the SHARED row
"Re-admission carrying open runs (OwesApart)"): `apart0` meets the statement's premises (`InvL`, `Kept`: no evidence),
the fact meets `FactActsL`, no hold stands at its first state or after its write, the re-admission leaves an owe beside
the old generation's open run, and the task has no next move after the fact. -/
theorem apart_stalls :
    InvL apart0 ∧ Progress.Kept apart0 ∧ FactActsL step 101 [] [] apart0 [] apartActs ∧ NoHolds apart0 ∧
    NoHolds apart1 ∧ ¬ OwesApart apart1 ∧
      ∀ reaches, ¬ Progressing reaches (factOf step apart0 apartActs 101 [] []) := by
  have hok : EventOK apart1 hand := by
    refine ⟨fun _ => by kdecide, ?_, ?_, ?_, ?_⟩
    all_goals intro hk
    all_goals simp [hand, NewAwaitAgent, EventAwaitAgent, EventDelivered, EventReport, EventPullRequest] at hk
  refine ⟨invL_of apart0_inv, Progress.kept_empty rfl, ?_, by kdecide, by kdecide, apart_not, apart_no_progress⟩
  simp only [apartActs, FactActsL, ActsL, CloseOKL, true_and]
  exact ⟨[], [], EngineWrite.readmit _ _ apart_readmitted,
    ⟨by kdecide, rfl, by kdecide, ⟨fun _ => 0, by kdecide⟩, by kdecide, by kdecide, by kdecide, by kdecide, by kdecide⟩,
    fun _ => by kdecide, hok, by kdecide, by kdecide, by kdecide, by kdecide⟩

/-- The `OwesApart` split's control refutes guarantee 1 for the copy's `step`. -/
theorem apart_refutes : ¬ FactKeepsProgress step := fun h => by
  obtain ⟨hI, hK, hF, -, -, -, hP⟩ := apart_stalls
  exact hP (fun _ => True) (h (fun _ => True) _ _ _ _ _ hI hK hF (fun _ _ _ => trivial)).2.2

/-- info: 'Workflow.ProgressEventsFindings.apart_fact_iff' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms apart_fact_iff
/-- info: 'Workflow.ProgressEventsFindings.apart_no_progress' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms apart_no_progress
/-- info: 'Workflow.ProgressEventsFindings.apart_stalls' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms apart_stalls
/-- info: 'Workflow.ProgressEventsFindings.apart_refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms apart_refutes

end Workflow.ProgressEventsFindings
