import Cores.Workflow.Progress

/-!
# The run clauses that core events do not keep (INFRA-6532)

Three forms of "the run the core reads" were tried as invariants that every core event keeps, under the event
contracts P2 and P3 (`OweRunOpen` in `Progress.EventOK`) and every clause of `Progress.Contract`. Each fixture below
is a state that keeps the invariant within a fact (`InvAt`), an event that meets `EventOK` and mints ids above 0, and
the form held before the event and broken after it. Each is decided by the kernel.

- `OweCurrent` (each owe's run is the run `entryRun` reads at its place, with the owe's entry and claim):
  - `cx1_breaks`: a hand-off's free branch owes a fresh entry one above a role entry at the top of `Int64`
    (`enterReady`, `Step.lean:249-256`), which wraps below every run of the place, so `entryRun` reads an older run.
    Go's entries are `bigint`, raised one above every entry the record holds (`workflow/effects_handoffs.go:275-280`).
  - `cx2_breaks`: a report behind its entry that names no claim re-owes its run's entry on the report's empty claim
    (`report`, `Step.lean:711-729`: the worker check skips an empty claim), while the run holds the claim `ci`.
- `RunsCurrentHeld` (task-independent: an open run of the generation is current unless its place holds an owe or a
  held start whose run is not open): `cx3_breaks`: the `AgentAvailable` withdraws a held start whose task left its
  place (`agentAvailable`'s first loop, `Step.lean:860-869`; `invalidAgentWait`, `:88-103`), and nothing ends the
  older open run of that place, which `runs` holds below the held start's run.
- `RunsCurrentOwed` (task-independent, the owe exemption alone): `cx4_breaks`: a tester's pass moves its task on to
  a step whose agent another task's running step holds (`moveOn`, `Step.lean:303-305`; `enter`'s busy branch,
  `:277-282`), which withdraws the owe that exempted the place and leaves its stale open run. No hand-off is in it, so
  no hand-off premise in `StartRunOnce.HandOffUnopened`'s shape excludes it.
-/

namespace Workflow.RunsCurrentFindings

open Workflow Progress

instance heldStartExists (s : State) (t : Task) : Decidable (∃ i, HeldStart s t i) :=
  decidable_of_iff (∃ i, i < s.agentWaiters.length ∧ HeldStart s t i)
    ⟨fun ⟨i, _, h⟩ => ⟨i, h⟩, fun ⟨i, h⟩ => ⟨i, h.1, h⟩⟩
instance (u : Task) : Decidable (Rows.ImplementsAtSteps u) := by unfold Rows.ImplementsAtSteps; infer_instance
instance (s : State) : Decidable (Rows.Contract s) := by unfold Rows.Contract; infer_instance
instance (s : State) : Decidable (OneMerge s) := by unfold OneMerge; infer_instance
instance (s : State) : Decidable (OwesApart s) := by unfold OwesApart; infer_instance
instance (s : State) : Decidable (EntriesBelow s) := by unfold EntriesBelow; infer_instance
instance (s : State) : Decidable (RunsApart s) := by unfold RunsApart; infer_instance
instance (l : List Effect) : Decidable (IdsPositive l) := by unfold IdsPositive; infer_instance
instance (s : State) (t : Task) : Decidable (IdleCarried s t) := by unfold IdleCarried; infer_instance
instance (s : State) (t : Task) : Decidable (Carried s t) := by unfold Carried; infer_instance
instance (P : List (String × Int64)) (s : State) : Decidable (Ledger P s) := by unfold Ledger; infer_instance
instance (s : State) : Decidable (Occupants s) := by unfold Occupants; infer_instance
instance (s : State) : Decidable (NoHolds s) := by unfold NoHolds; infer_instance

/-- `InvAt` of a concrete state whose tasks need nothing. -/
local macro "invAt_dec" : tactic =>
  `(tactic| (unfold InvAt Contract; refine ⟨⟨?_, ?_, ?_, ⟨fun _ => 0, ?_⟩, ?_⟩, ?_, ?_, ?_⟩ <;> decide +kernel))

/-! ## The forms -/

/-- Each owe's run is the run the core reads at its place (`entryRun`), of the owe's entry and claim. -/
def OweCurrent (s : State) : Prop :=
  ∀ w ∈ s.owed, ∃ u, entryRun s.runs w.task w.place w.role = (u, true) ∧ u.entry = w.entry ∧ u.claim = w.claim

/-- `OweCurrent`, decidable (`oweCurrent_iff`). -/
def OweCurrentB (s : State) : Prop :=
  ∀ w ∈ s.owed, (entryRun s.runs w.task w.place w.role).2 = true ∧
    (entryRun s.runs w.task w.place w.role).1.entry = w.entry ∧ (entryRun s.runs w.task w.place w.role).1.claim = w.claim

instance (s : State) : Decidable (OweCurrentB s) := by unfold OweCurrentB; infer_instance

theorem oweCurrent_iff (s : State) : OweCurrent s ↔ OweCurrentB s := by
  unfold OweCurrent OweCurrentB
  refine ⟨fun h w hw => ?_, fun h w hw => ?_⟩
  · obtain ⟨u, hu, h1, h2⟩ := h w hw
    rw [hu]
    exact ⟨rfl, h1, h2⟩
  · obtain ⟨h0, h1, h2⟩ := h w hw
    exact ⟨_, by rw [← h0], h1, h2⟩

/-- A place is exempt: it holds an owe whose run is not open (`OweRunOpen`), or a held start whose run is not open (no
open run of the generation at its place of its start's entry). -/
def Exempt (s : State) (task : String) (place : Int64) : Prop :=
  (∃ w ∈ s.owed, w.task = task ∧ w.place = place ∧ ¬ OweRunOpen s w) ∨
    ∃ a ∈ s.agentWaiters, a.task = task ∧ a.place = place ∧
      ¬ ∃ o ∈ s.openRuns, o.task = a.task ∧ o.place = a.place ∧ o.generation = s.generation ∧ o.entry = a.start.entry

instance (s : State) (task : String) (place : Int64) : Decidable (Exempt s task place) := by
  unfold Exempt; infer_instance

/-- The task-independent form with the held-start exemption: an open run of the generation at a place that is not
exempt is of a positive entry and the run the core reads there. -/
def RunsCurrentHeld (s : State) : Prop :=
  ∀ o ∈ s.openRuns, o.generation = s.generation → ¬ Exempt s o.task o.place →
    0 < o.entry ∧ (entryRun s.runs o.task o.place o.role).2 = true ∧
      (entryRun s.runs o.task o.place o.role).1.entry = o.entry ∧
      (entryRun s.runs o.task o.place o.role).1.claim = o.claim

instance (s : State) : Decidable (RunsCurrentHeld s) := by unfold RunsCurrentHeld; infer_instance

/-- The task-independent form with the owe exemption alone. -/
def RunsCurrentOwed (s : State) : Prop :=
  ∀ o ∈ s.openRuns, o.generation = s.generation →
    ¬ (∃ w ∈ s.owed, w.task = o.task ∧ w.place = o.place ∧ ¬ OweRunOpen s w) →
    0 < o.entry ∧ (entryRun s.runs o.task o.place o.role).2 = true ∧
      (entryRun s.runs o.task o.place o.role).1.entry = o.entry ∧
      (entryRun s.runs o.task o.place o.role).1.claim = o.claim

instance (s : State) : Decidable (RunsCurrentOwed s) := by unfold RunsCurrentOwed; infer_instance

/-! ## The fixtures -/

def implStep : LineStep := { (default : LineStep) with phase := Implementing, role := Implementer, claim := "ci" }
def testStep : LineStep := { (default : LineStep) with phase := Testing, role := Tester, claim := "ct" }

/-- `t` idle at its implementation step (place 1), before a test step. -/
def idleT : Task :=
  { (default : Task) with id := "t", line := [implStep, testStep], «at» := 1, state := TaskRunning, wait := "" }

/-! ### `OweCurrent`: a role entry at the top of `Int64` -/

/-- The implementer's run of entry 3 at `t`'s place. -/
def cx1Old : Run := { (default : Run) with task := "t", place := 1, role := Implementer, claim := "ci", entry := 3 }

/-- `t` idle at place 1, its start owed to the fact (`P`); the implementer's role entry is `Int64`'s top. -/
def cx1 : State := { (default : State) with
  issue := "i", generation := 1, tasks := [idleT], runs := [cx1Old],
  entries := [{ role := Implementer, entry := 9223372036854775807 }], lastEffect := 10, runningAgentsKnown := true }

/-- The hand-off of `t`'s start (`AwaitAgent`), its agent free. -/
def cx1Event : Event :=
  NewAwaitAgent 100
    { (default : Owe) with claim := "ci", role := Implementer, task := "t", place := 1, phase := Implementing }

theorem cx1_breaks :
    InvAt [("t", 1)] cx1 ∧ EventOK cx1 cx1Event ∧ IdsPositive (step cx1 cx1Event).2 ∧ OweCurrent cx1 ∧
      ¬ OweCurrent (step cx1 cx1Event).1 := by
  rw [oweCurrent_iff, oweCurrent_iff]
  refine ⟨by invAt_dec, ?_, ?_, ?_, ?_⟩ <;> decide +kernel

/-! ### `OweCurrent`: a report behind its entry that names no claim -/

def cx2Open : OpenRun :=
  { (default : OpenRun) with generation := 1, task := "t", place := 1, role := Implementer, claim := "ci", entry := 5 }

def cx2Run : Run := { (default : Run) with task := "t", place := 1, role := Implementer, claim := "ci", entry := 5 }

/-- `t` idle at place 1, the implementer's run of entry 5 open there. -/
def cx2 : State := { (default : State) with
  issue := "i", generation := 1, tasks := [idleT], runs := [cx2Run], openRuns := [cx2Open],
  entries := [{ role := Implementer, entry := 5 }], lastEffect := 10, runningAgentsKnown := true }

/-- The implementer's completion of entry 3 at a commit, naming no claim. -/
def cx2Event : Event :=
  NewReport 100 { (default : Report) with
    key := "k", claim := "", role := Implementer, task := "t", generation := 1, serving := 1, entry := 3,
    commit := "c1", body := "done" }

theorem cx2_breaks :
    InvAt [] cx2 ∧ EventOK cx2 cx2Event ∧ IdsPositive (step cx2 cx2Event).2 ∧ OweCurrent cx2 ∧
      ¬ OweCurrent (step cx2 cx2Event).1 := by
  rw [oweCurrent_iff, oweCurrent_iff]
  refine ⟨by invAt_dec, ?_, ?_, ?_, ?_⟩ <;> decide +kernel

/-! ### `RunsCurrentHeld`: a held start withdrawn after its task left its place -/

/-- `t` waits at no act. -/
def cx3Task : Task :=
  { (default : Task) with id := "t", line := [implStep, testStep], «at» := 0, state := TaskRunning, wait := "" }

/-- The held start's start: `t`'s test (place 2), entry 5. -/
def cx3Start : Owe :=
  { (default : Owe) with claim := "ct", role := Tester, task := "t", place := 2, phase := Testing, entry := 5 }

/-- A held start of `t`'s test in the generation, which `t` no longer waits on. -/
def cx3Waiter : AgentWaiter :=
  { (default : AgentWaiter) with
    generation := 1, task := "t", place := 2, role := Tester, claim := "ct", episode := 7, start := cx3Start }

/-- The tester's run of entry 3 open at place 2. -/
def cx3Open : OpenRun :=
  { (default : OpenRun) with generation := 1, task := "t", place := 2, role := Tester, claim := "ct", entry := 3 }

/-- The open run's own run, and the held start's run above it. -/
def cx3Old : Run := { (default : Run) with task := "t", place := 2, role := Tester, claim := "ct", entry := 3 }
def cx3Held : Run := { (default : Run) with task := "t", place := 2, role := Tester, claim := "ct", entry := 5 }

def cx3 : State := { (default : State) with
  issue := "i", generation := 1, tasks := [cx3Task], runs := [cx3Old, cx3Held], openRuns := [cx3Open],
  agentWaiters := [cx3Waiter], entries := [{ role := Tester, entry := 5 }], lastEffect := 10,
  runningAgentsKnown := true }

def cx3Event : Event := NewAgentAvailable 100 1

theorem cx3_breaks :
    InvAt [] cx3 ∧ EventOK cx3 cx3Event ∧ IdsPositive (step cx3 cx3Event).2 ∧ RunsCurrentHeld cx3 ∧
      ¬ RunsCurrentHeld (step cx3 cx3Event).1 := by
  refine ⟨by invAt_dec, ?_, ?_, ?_, ?_⟩ <;> decide +kernel

/-! ### `RunsCurrentOwed`: a move into a step whose agent is busy -/

/-- An implementation step whose agent is `A`. -/
def busyStep : LineStep := { implStep with agent := "A" }

/-- `t` idle at its test (place 1), before the step of agent `A`. -/
def cx4Task : Task :=
  { (default : Task) with id := "t", line := [testStep, busyStep], «at» := 1, state := TaskRunning, wait := "" }

/-- `u` idle at its test; its running step holds agent `A`. -/
def cx4Other : Task :=
  { (default : Task) with id := "u", line := [testStep], «at» := 1, state := TaskRunning, wait := "" }

def cx4OpenT : OpenRun :=
  { (default : OpenRun) with generation := 1, task := "t", place := 1, role := Tester, claim := "ct", entry := 2 }
def cx4OpenU : OpenRun :=
  { (default : OpenRun) with generation := 1, task := "u", place := 1, role := Tester, claim := "ct", entry := 1 }

/-- An open run of `t`'s place 2, of entry 4. -/
def cx4Stale : OpenRun :=
  { (default : OpenRun) with generation := 1, task := "t", place := 2, role := Implementer, claim := "ci", entry := 4 }

def cx4RunT : Run := { (default : Run) with task := "t", place := 1, role := Tester, claim := "ct", entry := 2 }
def cx4RunU : Run := { (default : Run) with task := "u", place := 1, role := Tester, claim := "ct", entry := 1 }

/-- The stale open run's own run, and the owed start's run above it. -/
def cx4RunOld : Run := { (default : Run) with task := "t", place := 2, role := Implementer, claim := "ci", entry := 4 }
def cx4RunOwed : Run := { (default : Run) with task := "t", place := 2, role := Implementer, claim := "ci", entry := 9 }

/-- A start owed at `t`'s place 2 whose run is not open (entry 9). -/
def cx4Owe : Owed := { effect := 5, claim := "ci", task := "t", place := 2, role := Implementer, entry := 9 }

def cx4 : State := { (default : State) with
  issue := "i", generation := 1, tasks := [cx4Task, cx4Other], runs := [cx4RunT, cx4RunU, cx4RunOld, cx4RunOwed],
  openRuns := [cx4OpenT, cx4OpenU, cx4Stale], owed := [cx4Owe],
  entries := [{ role := Implementer, entry := 9 }, { role := Tester, entry := 2 }], lastEffect := 10,
  runningAgentsKnown := true,
  runningAgents := [{ task := "u", place := 1, agent := "A", claimAgent := "x", childrenHeld := false }] }

/-- `t`'s tester's pass. -/
def cx4Event : Event :=
  NewReport 100 { (default : Report) with
    key := "k", claim := "ct", role := Tester, task := "t", generation := 1, serving := 1, verdict := VerdictPass,
    body := "passed" }

theorem cx4_breaks :
    InvAt [] cx4 ∧ EventOK cx4 cx4Event ∧ IdsPositive (step cx4 cx4Event).2 ∧ RunsCurrentOwed cx4 ∧
      ¬ RunsCurrentOwed (step cx4 cx4Event).1 := by
  refine ⟨by invAt_dec, ?_, ?_, ?_, ?_⟩ <;> decide +kernel

/-- info: 'Workflow.RunsCurrentFindings.cx1_breaks' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms cx1_breaks
/-- info: 'Workflow.RunsCurrentFindings.cx2_breaks' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms cx2_breaks
/-- info: 'Workflow.RunsCurrentFindings.cx3_breaks' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms cx3_breaks
/-- info: 'Workflow.RunsCurrentFindings.cx4_breaks' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms cx4_breaks

end Workflow.RunsCurrentFindings
