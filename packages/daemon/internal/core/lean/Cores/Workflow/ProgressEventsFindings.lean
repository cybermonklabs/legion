import Cores.Workflow.Progress

/-!
# Two facts of the copy that leave an open task with no next move

Each is a whole fact (a re-admission write, the hand-off the write leaves owed, and the close) from a state that keeps
the invariant, meeting every contract `FactActs` states but one, which the statement names as its exclusion:

- **The stale hand-off** (`HandOffNotStale`): a task carried by a re-admission waits for its agent on a wait of the old
  generation, the engine hands its start (`adoptWaits`, `corerun/workflowcore/events.go:120-160`), and the copy's
  `awaitAgent` takes its free branch (`Step.lean:762-766`): it owes the start and remembers the task's occupant, but
  the task still waits for its agent, with no wait of the generation. The close withdraws the old wait. The task waits
  for its agent on no held start: no next move (`stale_fact_iff`, `stale_no_progress`). The Go at this head always
  waits there (`core/workflow/agent_wait.go:316-343`).
- **The owe beside an old run** (`OwesApart`): a task carried by a re-admission stands owed, its owe beside the open run
  of the old generation that carries its entry (`admit/admit.go:2234-2420` keeps both). The hand-off of its start finds
  the owe and changes nothing (`Step.lean:763-764`); the close's `Settle` ends the old run and withdraws the owe with it
  (`endOverRuns`, `Step.lean:817-818`). The task stands idle with nothing owed and no run: no next move
  (`apart_fact_iff`, `apart_no_progress`).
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

/-! ## The stale hand-off -/

def staleTask : Task :=
  { (default : Task) with id := "a", line := [implStep, testStep], «at» := 2, state := TaskRunning, wait := WaitAgent }

/-- The core's wait for `a`'s agent, of generation 2. -/
def staleWaiter : AgentWaiter :=
  { generation := 2, task := "a", place := 2, role := Tester, claim := "t", agent := "", claimAgent := "t",
    since := 50, episode := 7, childrenHeld := false, start := startA }

def stale0 : State := { base with tasks := [staleTask], agentWaiters := [staleWaiter] }

/-- The re-admission into generation 3. -/
def stale1 : State := { stale0 with generation := 3 }

def staleActs : List Act := [.write stale1, .event hand]

theorem stale0_ledger : Ledger [] stale0 := by
  intro t ht
  simp only [stale0, base, List.mem_cons, List.not_mem_nil, or_false] at ht
  subst ht
  refine ⟨by kdecide, fun _ => ?_⟩
  refine ⟨?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, fun _ _ => ⟨0, ?_⟩⟩ <;> kdecide

theorem stale0_inv : Inv stale0 :=
  ⟨⟨by kdecide, rfl, by kdecide, ⟨fun _ => 0, by kdecide⟩, by kdecide,
      by kdecide, by kdecide, by kdecide, by kdecide, by kdecide⟩,
    by kdecide, stale0_ledger, by kdecide⟩

theorem stale_readmitted : Readmitted stale0 stale1 := by kdecide

theorem stale1_contract : Contract stale1 :=
  ⟨by kdecide, rfl, by kdecide, ⟨fun _ => 0, by kdecide⟩, by kdecide,
    by kdecide, by kdecide, by kdecide, by kdecide, by kdecide⟩

theorem stale_matches : StartMatches stale1 startA := by kdecide

/-- The hand-off meets every contract on an event but the exclusion. -/
theorem stale_eventOK_iff : EventOK stale1 hand ↔ HandOffNotStale stale1 hand := by
  refine ⟨fun h => h.2.1, fun h => ⟨fun _ => stale_matches, h, ?_, ?_, ?_, ?_⟩⟩ <;> intro hk <;>
    simp [hand, NewAwaitAgent, EventAwaitAgent, EventDelivered, EventReport, EventPullRequest] at hk

/-- The task waits for its agent and no wait of generation 3 holds its start. -/
theorem stale_not_held : ¬ HandOffNotStale stale1 hand := by
  intro h
  obtain ⟨i, hi⟩ := h (by decide) staleTask (by kdecide) rfl rfl rfl
  have hl : i < 1 := hi.1
  have h0 : i = 0 := by omega
  subst h0
  exact absurd hi (by kdecide)

/-- Every contract of the fact holds but the exclusion. -/
theorem stale_fact_iff : FactActs step 101 [] stale0 [] staleActs ↔ HandOffNotStale stale1 hand := by
  simp only [staleActs, FactActs, ActsOK, CloseOK, true_and]
  constructor
  · rintro ⟨Q, R, -, -, -, -, hok, -⟩
    exact hok.2.1
  · intro h
    refine ⟨handOffs stale1, [], EngineWrite.readmit _ _ stale_readmitted, stale1_contract, by kdecide,
      by kdecide, stale_eventOK_iff.mpr h, by kdecide, by kdecide, by kdecide, by kdecide⟩

/-- The hand-off alone breaks the invariant: from the state the re-admission left, its start owed to the fact, it leaves
an occupant for a task that waits for its agent (`Occupants`), with no held start (`Ledger`). -/
theorem stale_event_breaks :
    InvAt (handOffs stale1) stale1 ∧ pendAfter (handOffs stale1) hand = [] ∧ IdsPositive (step stale1 hand).2 ∧
      ¬ Occupants (step stale1 hand).1 := by
  refine ⟨⟨stale1_contract, by kdecide, fun t ht => ?_, by kdecide⟩, by kdecide, by kdecide, by kdecide⟩
  simp only [stale1, stale0, base, List.mem_cons, List.not_mem_nil, or_false] at ht
  subst ht
  exact ⟨by kdecide, fun hq => absurd (by kdecide) hq⟩

theorem stale_end :
    (factOf step stale0 staleActs 101 []).tasks = [staleTask] ∧ (factOf step stale0 staleActs 101 []).agentWaiters = [] ∧
      (factOf step stale0 staleActs 101 []).outOfWorkflow = false := by
  kdecide

/-- After the fact, the task waits for its agent on no held start: it has no next move. -/
theorem stale_no_progress (reaches : Notice → Prop) : ¬ Progressing reaches (factOf step stale0 staleActs 101 []) := by
  intro h
  obtain ⟨ht, hw, ho⟩ := stale_end
  have hn := h ho staleTask ⟨by rw [ht]; simp, by kdecide⟩
  have hI : ¬ Idle staleTask := by kdecide
  have hA : ¬ Attesting staleTask := by kdecide
  cases hn with
  | owed hi _ => exact hI hi
  | held i _ _ hh _ _ _ =>
    have hl : i < (factOf step stale0 staleActs 101 []).agentWaiters.length := hh.1
    rw [hw] at hl
    exact absurd hl (Nat.not_lt_zero i)
  | report hi _ => exact hI hi
  | read ha _ => exact hA ha
  | join _ hj => exact absurd hj (by kdecide)
  | waitsOn ha _ _ => exact hA ha
  | notice _ hn _ => cases hn <;> exact hI ‹Idle staleTask›
  | mergeQueued hm => exact hI hm.1
  | needsWait hu _ _ _ _ => exact hI hu.idle
  | startReady hu _ => exact hI hu.idle

/-! ## The owe beside an old run -/

def idleTask : Task := { staleTask with wait := "" }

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
      refine ⟨fun _ => by kdecide, fun _ t ht _ _ hw => ?_, ?_, ?_, ?_, ?_⟩
      · simp only [apart1, apart0, List.mem_cons, List.not_mem_nil, or_false] at ht
        subst ht
        exact absurd hw (by kdecide)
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

/-- info: 'Workflow.ProgressEventsFindings.stale_fact_iff' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms stale_fact_iff
/-- info: 'Workflow.ProgressEventsFindings.stale_event_breaks' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms stale_event_breaks
/-- info: 'Workflow.ProgressEventsFindings.stale_no_progress' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms stale_no_progress
/-- info: 'Workflow.ProgressEventsFindings.apart_fact_iff' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms apart_fact_iff
/-- info: 'Workflow.ProgressEventsFindings.apart_no_progress' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms apart_no_progress

end Workflow.ProgressEventsFindings
