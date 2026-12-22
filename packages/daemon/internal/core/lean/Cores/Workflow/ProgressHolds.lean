import Cores.Workflow.ProgressWrites
import Cores.Workflow.ProgressStated

/-!
# ProgressHolds: each hold of the copy, against progress (INFRA-6532)

The copy still has the holds R29, R41 and R42 forbid, which the plan's p-core-holds removes after the cutover. The
proof's invariant keeps none (`NoHolds`, `Progress.lean`); the statement does not assume that (`ProgressStated.lean`),
and `fact_keeps_progress_step` (`ProgressFinal.lean`) splits on a hold at the fact's first state or after one of its
writes: that branch is a `sorry` naming p-core-holds, and `holds_stalls` is its control on the statement's own terms
(`InvL`, `Kept`, `FactActsL`): the lingering tree, a state the loader gives (the issue row's linger, which the engine
writes), from which one fact leaves an open task with no next move. Here on #10082's core (re-checked 2026-12-19: each
counterexample and control below holds on that core). For holds
(1) to (3) this file gives, on the copy's `step`, a state `s` that meets `Contract`, `Ledger []` and
`Occupants` and fails `NoHolds` in that one part (the same state without the hold meets `Inv`), and a fact whose acts
meet `FactActs` after which the issue, which wants agents, has an open task with no next move for any `reaches`; and the
control: the same fact from the state without the hold meets `FactActs` and leaves that task a next move (M1, its start
owed), so the issue progresses. Hold (6) gives the same, but its fact has a write after which the hold still stands, so
it meets every contract of `FactActs` but that write's `NoHolds`. Hold (5) gives a counterexample from a state that
fails `NoHolds` in that part, as (1) to (3) do. Hold (4) gives no such counterexample; it says what excludes it instead.
`Occupants`, which M2's release reads through `Inv` (`ProgressRelease2.lean`, `HeldOccupantCx`), reads every occupant,
one held for its children too (LEGION 2026-12-18 08:34Z, decision 11). No state here records an occupant held for its
children (the one occupant, of `planning`, names task `a`, idle at its step), so each `Occupants` part below holds under
the old reading and the new.

- (1) The tree lingers (R41): `lingers_cx`, control `planning_impl_control`.
- (2) A retro held for children (R29, R13; R5 and R37 for a resting root): issues beneath (`beneath_cx`), a resting root
  (`resting_cx`), an open Dispatch child (`child_retro_cx`); control `planning_retro_control`.
- (3) `awaiting_children` (R29): `awaiting_cx`, control `planning_impl_control`.
- (4) `held` (R42): no state that meets `Ledger []` has a task in `held`, `held_for_children` or `awaiting_children`
  (`ledger_unheld`), so these three parts of `NoHolds` add nothing to `Inv`; (2) and (3) reach the last two through
  `beneath`, `resting` and `openChildren`. The engine's holds of a ready task's start in `startReady` (`HoldWrite`: the
  stop of a lost role, `EngineWrite.stopTask`, `workflow/engine_phase_start.go:454`, loaded as `held`; a children hold,
  `EngineWrite.childrenHold`, `workflow/tasks.go:170-183`, loaded as `awaiting_children`) are the writes that put a
  task in a held state, which no state meeting `NoHolds` admits and the statement's `AtWrites NoHolds` split takes
  (`ProgressFinal.lean`). No other engine write a constructor models, from a state that keeps the invariant within a
  fact, puts a task in one of those states (`write_keeps_unheld`): the engine's review handler and its settle of a
  review round leave each task as it was, settled or running (`reviewHandler_unheld`, `roundSettle_unheld`), and hold
  no task even from a state with an issue beneath (`review_holds_none`); the writes no constructor models
  (`EngineWrite.unlisted`) admit any state, so that case is a `sorry` naming the gap, as in `writeKeeps`. No rule file
  of the copy writes `held`; they only read it. A held task has no next move (`stopped_no_move`), shown on a
  state outside `Ledger []`: `held_cx`, control `held_control`.
- (5) An agent held by children (R29): the held start of a task whose agent is held by children stays held after every
  fact (`agentWaitReady`, `Step.lean:163-164`), and nothing holds its agent (no running step, no earlier held start), so
  M2, which needs a blocker (Main, 2026-12-19), does not apply: the task has no next move (`held_free_no_move`):
  `agent_held_cx`; control `agent_free_control`, where the close's `AgentAvailable` releases it.
- (6) A held start held by children (`AgentWaiter.childrenHeld`, R29): no progress counterexample on #10082.
  Code reading, not proved here: such a start is valid only while its task waits for its agent at its place in its
  generation, and then `Ledger []` gives the task a valid held start that children do not hold, with the same task,
  place and generation; the core's acts keep the two valid together, and the copy's reads (`agentWaitReady`,
  `agentBusyUnder`, `awaitAgent`, `mootAgentTask`) decide as if only the second stood. On b66fed97's model a
  re-admission made a stored start held by children of the next generation its task's only current one. #10082's
  re-admission ends every wait for an agent and leaves no held start of its generation (`Readmitted`,
  `record/plan.go:1579-1583`, `corerun/workflowcore/settle_inputs.go:99-160`): after it no task waits for its agent and
  no held start is current (`readmit_ends_waits`), so it makes no held start held by children current
  (`stale_children_excluded`; control `stale_free_control`, where such a held start stands before it). What refutes
  this hold is the no-obsolete-hold invariant.
-/

namespace Workflow
namespace Progress
namespace Holds

/-! ## Deciding the statement's parts -/

instance heldStartExists (s : State) (t : Task) : Decidable (∃ i, HeldStart s t i) :=
  decidable_of_iff (∃ i, i < s.agentWaiters.length ∧ HeldStart s t i)
    ⟨fun ⟨i, _, h⟩ => ⟨i, h⟩, fun ⟨i, h⟩ => ⟨i, h.1, h⟩⟩

instance (u : Task) : Decidable (Rows.ImplementsAtSteps u) := by unfold Rows.ImplementsAtSteps; infer_instance
instance (s : State) : Decidable (Rows.Contract s) := by unfold Rows.Contract; infer_instance
instance (s : State) : Decidable (OneMerge s) := by unfold OneMerge; infer_instance
instance (s : State) : Decidable (OwesApart s) := by unfold OwesApart; infer_instance
instance (s : State) : Decidable (EntriesBelow s) := by unfold EntriesBelow; infer_instance
instance (s : State) : Decidable (RunsApart s) := by unfold RunsApart; infer_instance
instance (s : State) (o : Owe) : Decidable (StartMatches s o) := by unfold StartMatches; infer_instance
instance (s : State) (e : Event) : Decidable (EventOK s e) := by unfold EventOK; infer_instance
instance (l : List Effect) : Decidable (IdsPositive l) := by unfold IdsPositive; infer_instance
instance (s : State) (t : Task) : Decidable (IdleCarried s t) := by unfold IdleCarried; infer_instance
instance (s : State) (t : Task) : Decidable (Carried s t) := by unfold Carried; infer_instance
instance (P : List (String × Int64)) (s : State) : Decidable (Ledger P s) := by unfold Ledger; infer_instance
instance (s : State) : Decidable (Occupants s) := by unfold Occupants; infer_instance
instance (s : State) : Decidable (NoHolds s) := by unfold NoHolds; infer_instance
instance (s : State) (t : Task) : Decidable (OpenTask s t) := by unfold OpenTask; infer_instance
instance (s s' : State) : Decidable (Readmitted s s') := by unfold Readmitted; infer_instance

/-- `Contract` of a concrete state whose tasks need nothing: the needs are acyclic under the rank 0, and every other part
is decided. -/
macro "contract_dec" : tactic =>
  `(tactic| (unfold Contract; refine ⟨?_, ?_, ?_, ⟨fun _ => 0, ?_⟩, ?_⟩ <;>
    (try unfold MemberContract) <;> decide +kernel))

/-- `Inv` of a concrete state whose tasks need nothing. -/
macro "inv_dec" : tactic =>
  `(tactic| (unfold Inv; exact ⟨by contract_dec, by decide +kernel, by decide +kernel, by decide +kernel⟩))

/-! ## Reading no next move -/

/-- A task neither running nor passed has no next move where no verifying holds it: every other case needs it running
or passed. The last premise `hV` excludes the case `heldByVerifying` (the task waits for a verifying while a task of `s`
verifies); where it is not given, `decide +kernel` decides it on the concrete state. -/
theorem stopped_no_move {reaches : Notice → Prop} {s : State} {t : Task} (hr : t.state ≠ TaskRunning)
    (hp : t.state ≠ TaskPassed)
    (hV : ¬ (t.wait = WaitVerifying ∧ ∃ u ∈ s.tasks, u.state = TaskVerifying) := by decide +kernel) :
    ¬ NextMove reaches s t := by
  intro h
  cases h with
  | owed hi _ => exact hr hi.1
  | held _ hs _ _ _ _ _ => exact hr hs
  | report hi _ => exact hr hi.1
  | read ha _ =>
    rcases ha with ha | ha
    · exact hp ha
    · exact hr ha.1
  | join hs _ => exact hr hs
  | waitsOn ha _ _ =>
    rcases ha with ha | ha
    · exact hp ha
    · exact hr ha.1
  | notice _ hn _ => cases hn <;> exact hr ‹Idle t›.1
  | mergeQueued hm => exact hr hm.1.1
  | needsWait hu _ _ _ _ => exact hr hu.1
  | startReady _ hu _ => exact hr hu.1
  | heldByVerifying hw hv => exact hV ⟨hw, hv⟩

/-- A running task that waits for nothing has no next move where it has started (its place is not 0), nothing is owed
to it, no run of its step is open, and it stands at neither an acceptance nor a merge. -/
theorem idle_no_move {reaches : Notice → Prop} {s : State} {t : Task} (hI : Idle t) (h0 : t.«at» ≠ 0)
    (hO : ¬ StartOwed s t) (hR : ¬ OpenRunAt s t) (hAcc : phaseAt t ≠ Accepting) (hM : phaseAt t ≠ Merging) :
    ¬ NextMove reaches s t := by
  have hw : t.wait = "" := hI.2
  have hs : t.state = TaskRunning := hI.1
  intro h
  cases h with
  | owed _ ho => exact hO ho
  | held _ _ hw' _ _ _ _ => rw [hw] at hw'; exact absurd hw' (by decide)
  | report _ hr =>
    obtain ⟨r, hr, h1, h2, h3, _⟩ := hr
    exact hR ⟨r, hr, h1, h2, h3⟩
  | read ha _ =>
    rcases ha with ha | ha
    · rw [hs] at ha; exact absurd ha (by decide)
    · rw [hw] at ha; exact absurd ha.2 (by decide)
  | join _ hw' => rw [hw] at hw'; exact absurd hw' (by decide)
  | waitsOn ha _ _ =>
    rcases ha with ha | ha
    · rw [hs] at ha; exact absurd ha (by decide)
    · rw [hw] at ha; exact absurd ha.2 (by decide)
  | notice _ hn _ =>
    cases hn with
    | acceptance _ hp => exact hAcc hp
    | pullRequestElsewhere _ _ hr =>
      obtain ⟨r, hr, h1, h2, h3, _⟩ := hr
      exact hR ⟨r, hr, h1, h2, h3⟩
    | mergedIntoIssueBase _ hp _ _ => exact hM hp
    | closeHeld _ hp _ _ => exact hM hp
    | pullRequestClosed _ hp _ => exact hM hp
  | mergeQueued hm => exact hM hm.2.1
  | needsWait hu _ _ _ _ => exact h0 hu.2.2
  | startReady _ hu _ => exact h0 hu.2.2
  | heldByVerifying hv _ => rw [hw] at hv; exact absurd hv (by decide)

/-- A task that waits for its agent has no next move where no held start of it is blocked (`Blocked`): its only move
would be M2, which needs a blocker. -/
theorem held_free_no_move {reaches : Notice → Prop} {s : State} {t : Task} (hs : t.state = TaskRunning)
    (hw : t.wait = WaitAgent) (hB : ∀ i, HeldStart s t i → ¬ Blocked s i) : ¬ NextMove reaches s t := by
  have hni : ¬ Idle t := fun h => absurd (hw.symm.trans h.2) (by decide)
  have hu : ¬ Unstarted t := fun h => absurd (hw.symm.trans h.2.1) (by decide)
  have hna : ¬ Attesting t := fun h => by
    rcases h with h | h
    · rw [hs] at h; exact absurd h (by decide)
    · exact absurd (hw.symm.trans h.2) (by decide)
  intro h
  cases h with
  | owed hi _ => exact hni hi
  | held i _ _ hH hb _ _ _ => exact hB i hH hb
  | report hi _ => exact hni hi
  | read ha _ => exact hna ha
  | join _ hj => exact absurd (hw.symm.trans hj) (by decide)
  | waitsOn ha _ _ => exact hna ha
  | needsWait hu' _ _ _ _ => exact hu hu'
  | notice _ hn _ => cases hn <;> exact hni ‹Idle t›
  | mergeQueued hm => exact hni hm.1
  | startReady _ hu' _ => exact hu hu'
  | heldByVerifying hv _ => exact absurd (hw.symm.trans hv) (by decide)

/-- The only task of a state. -/
def onlyTask (s : State) : Task := s.tasks.getD 0 default

/-- An issue that wants agents whose only task is open with no next move does not progress. -/
theorem not_progressing {reaches : Notice → Prop} {s : State} (hout : s.outOfWorkflow = false)
    (ho : OpenTask s (onlyTask s)) (h : ¬ NextMove reaches s (onlyTask s)) : ¬ Progressing reaches s :=
  fun hp => h (hp hout _ ho)

/-- An issue whose only task has a next move progresses. -/
theorem progressing_one {reaches : Notice → Prop} {s : State} (hs : s.tasks = [onlyTask s])
    (h : NextMove reaches s (onlyTask s)) : Progressing reaches s := by
  intro _ u hu
  have hm := hu.1
  rw [hs, List.mem_singleton] at hm
  rw [hm]
  exact h

/-! ## The states -/

def planStep : LineStep := { (default : LineStep) with phase := Planning, role := Planner, claim := "p" }

def implementStep : LineStep :=
  { (default : LineStep) with phase := Implementing, role := Implementer, claim := "i", implements := true }

def retroStep : LineStep := { (default : LineStep) with phase := Retro, role := Implementer, claim := "i" }

/-- Task `a` of issue `L-7` (tree `L-1`, generation 3; the plan does not attest) runs the first step of
`[planStep, next]`, its planner's: the run of that step is open in generation 3, its start is owed (`owe_task` 1 and its
`open` 2), and the record's running steps hold its agent. -/
def planning (next : LineStep) : State :=
  { (default : State) with
    issue := "L-7", tree := "L-1", generation := 3, owner := "L-1/architect",
    pullRequest := { (default : PullRequest) with state := PullRequestOpen, head := "h1" },
    tasks := [{ (default : Task) with id := "a", line := [planStep, next], «at» := 1, state := TaskRunning }],
    runs := [{ (default : Run) with task := "a", place := 1, role := Planner, claim := "p", entry := 1, given := true }],
    owed := [{ effect := 1, claim := "p", task := "a", place := 1, role := Planner, entry := 1 }],
    lastEffect := 2, runningAgentsKnown := true,
    runningAgents := [{ task := "a", place := 1, agent := "", claimAgent := "p", childrenHeld := false }],
    openRuns := [{ generation := 3, task := "a", place := 1, role := Planner, claim := "p", entry := 1,
                   retroOpen := false }] }

/-- The planner's completion of task `a`'s planning step, entry 1 of generation 3, with its plan. -/
def planned : Report :=
  { (default : Report) with
    key := "planner-1", claim := "p", role := Planner, task := "a", generation := 3, serving := 3, entry := 1,
    commit := "h1", body := "{}", record := "rec", version := 1, session := "s" }

/-- The fact of (1) to (3): the planner's completion at 200, and the close at 300. -/
def plannedFact : List Act := [.event (NewReport 200 planned)]

/-- (1) `planning implementStep` in a tree that lingers. -/
def lingering : State := { planning implementStep with lingers := true }

/-- (2) `planning retroStep` while an issue beneath is in the workflow. -/
def beneathHeld : State := { planning retroStep with beneath := ["L-8"] }

/-- A root resting on `L-7`'s approval. -/
def restingRoot : RestingRoot := { key := "L-5", steps := ["design-gate"], phase := Reviewing }

/-- (2) `planning retroStep` while a root rests on its approval. -/
def restingHeld : State := { planning retroStep with resting := [restingRoot] }

/-- An open Dispatch child of `L-7`. -/
def openChild : OpenChild := { key := "L-9", status := "todo", cycle := "" }

/-- (2) `planning retroStep` while a Dispatch child is open. -/
def childOpenRetro : State := { planning retroStep with openChildren := [openChild] }

/-- (3) `planning implementStep` while a Dispatch child is open. -/
def awaiting : State := { planning implementStep with openChildren := [openChild] }

/-! ## (1) The tree lingers (R41) -/

/-- The control of (1) and (3): from `planning implementStep`, which keeps the invariant, the planner's completion moves
task `a` to its implementing step and owes its start; the close ends the planning run. Task `a` has M1. -/
theorem planning_impl_control :
    Inv (planning implementStep) ∧ FactActs step 300 [] [] (planning implementStep) [] plannedFact ∧
    ∀ reaches, Progressing reaches (factOf step (planning implementStep) plannedFact 300 [] []) := by
  refine ⟨by inv_dec, ?_, fun reaches => ?_⟩
  · simp only [plannedFact, FactActs, ActsOK, CloseOK]
    decide +kernel
  · exact progressing_one (by decide +kernel) (NextMove.owed (by decide +kernel) (by decide +kernel))

/-- (1): the tree lingers. The planner's completion is refused `TREE_LINGERING` (spent); the close's settle finds the
planning run over (`runOver`: the tree lingers and the step is no merge), withdraws its owed start (`moot`, `run_end`)
and ends the run (`end_step`, stopped), and its other passes stop. Task `a` stays running at its planning step, waiting
for nothing, with nothing owed and no run open: no next move. -/
theorem lingers_cx :
    Contract lingering ∧ Ledger [] lingering ∧ Occupants lingering ∧ ¬ NoHolds lingering ∧
    lingering = { planning implementStep with lingers := true } ∧
    FactActs step 300 [] [] lingering [] plannedFact ∧
    ∀ reaches, ¬ Progressing reaches (factOf step lingering plannedFact 300 [] []) := by
  refine ⟨by contract_dec, by decide +kernel, by decide +kernel, by decide +kernel, rfl, ?_, fun reaches => ?_⟩
  · simp only [plannedFact, FactActs, ActsOK, CloseOK]
    decide +kernel
  · exact not_progressing (by decide +kernel) (by decide +kernel)
      (idle_no_move (by decide +kernel) (by decide +kernel) (by decide +kernel) (by decide +kernel)
        (by decide +kernel) (by decide +kernel))

/-! ## (2) A retro held for children (R29, R13, R5, R37) -/

/-- The control of (2): from `planning retroStep`, which keeps the invariant, the planner's completion moves task `a` to
its retro and owes its start. Task `a` has M1. -/
theorem planning_retro_control :
    Inv (planning retroStep) ∧ FactActs step 300 [] [] (planning retroStep) [] plannedFact ∧
    ∀ reaches, Progressing reaches (factOf step (planning retroStep) plannedFact 300 [] []) := by
  refine ⟨by inv_dec, ?_, fun reaches => ?_⟩
  · simp only [plannedFact, FactActs, ActsOK, CloseOK]
    decide +kernel
  · exact progressing_one (by decide +kernel) (NextMove.owed (by decide +kernel) (by decide +kernel))

/-- (2), an issue beneath in the workflow: the planner's completion moves task `a` to its retro, which `holdsStart`
holds (`retroHoldOf`, `SIGNOFF_CHILD_IN_WORKFLOW`): task `a` is `held_for_children` and the owner is told `retro-held`;
the close's `releaseHeldRetro` holds it again. No next move. -/
theorem beneath_cx :
    Contract beneathHeld ∧ Ledger [] beneathHeld ∧ Occupants beneathHeld ∧ ¬ NoHolds beneathHeld ∧
    beneathHeld = { planning retroStep with beneath := ["L-8"] } ∧
    FactActs step 300 [] [] beneathHeld [] plannedFact ∧
    ∀ reaches, ¬ Progressing reaches (factOf step beneathHeld plannedFact 300 [] []) := by
  refine ⟨by contract_dec, by decide +kernel, by decide +kernel, by decide +kernel, rfl, ?_, fun reaches => ?_⟩
  · simp only [plannedFact, FactActs, ActsOK, CloseOK]
    decide +kernel
  · exact not_progressing (by decide +kernel) (by decide +kernel)
      (stopped_no_move (by decide +kernel) (by decide +kernel))

/-- (2), a root resting on the issue's approval: as `beneath_cx`, the hold `SIGNOFF_RESTING_ROOT_IN_WORKFLOW`. -/
theorem resting_cx :
    Contract restingHeld ∧ Ledger [] restingHeld ∧ Occupants restingHeld ∧ ¬ NoHolds restingHeld ∧
    restingHeld = { planning retroStep with resting := [restingRoot] } ∧
    FactActs step 300 [] [] restingHeld [] plannedFact ∧
    ∀ reaches, ¬ Progressing reaches (factOf step restingHeld plannedFact 300 [] []) := by
  refine ⟨by contract_dec, by decide +kernel, by decide +kernel, by decide +kernel, rfl, ?_, fun reaches => ?_⟩
  · simp only [plannedFact, FactActs, ActsOK, CloseOK]
    decide +kernel
  · exact not_progressing (by decide +kernel) (by decide +kernel)
      (stopped_no_move (by decide +kernel) (by decide +kernel))

/-- (2), an open Dispatch child: as `beneath_cx`, the hold `SIGNOFF_CHILD_OPEN`. -/
theorem child_retro_cx :
    Contract childOpenRetro ∧ Ledger [] childOpenRetro ∧ Occupants childOpenRetro ∧ ¬ NoHolds childOpenRetro ∧
    childOpenRetro = { planning retroStep with openChildren := [openChild] } ∧
    FactActs step 300 [] [] childOpenRetro [] plannedFact ∧
    ∀ reaches, ¬ Progressing reaches (factOf step childOpenRetro plannedFact 300 [] []) := by
  refine ⟨by contract_dec, by decide +kernel, by decide +kernel, by decide +kernel, rfl, ?_, fun reaches => ?_⟩
  · simp only [plannedFact, FactActs, ActsOK, CloseOK]
    decide +kernel
  · exact not_progressing (by decide +kernel) (by decide +kernel)
      (stopped_no_move (by decide +kernel) (by decide +kernel))

/-! ## (3) `awaiting_children` (R29) -/

/-- (3): an open Dispatch child holds the start of the implementing step (`childrenHold`, `awaitChildren`): the planner's
completion leaves task `a` in `awaiting_children` (`await_children`, notice `awaiting-children`); nothing in the close
releases it. No next move. -/
theorem awaiting_cx :
    Contract awaiting ∧ Ledger [] awaiting ∧ Occupants awaiting ∧ ¬ NoHolds awaiting ∧
    awaiting = { planning implementStep with openChildren := [openChild] } ∧
    FactActs step 300 [] [] awaiting [] plannedFact ∧
    ∀ reaches, ¬ Progressing reaches (factOf step awaiting plannedFact 300 [] []) := by
  refine ⟨by contract_dec, by decide +kernel, by decide +kernel, by decide +kernel, rfl, ?_, fun reaches => ?_⟩
  · simp only [plannedFact, FactActs, ActsOK, CloseOK]
    decide +kernel
  · exact not_progressing (by decide +kernel) (by decide +kernel)
      (stopped_no_move (by decide +kernel) (by decide +kernel))

/-! ## (4) `held` (R42) -/

/-- A task in none of the held states the copy has. -/
def Unheld (t : Task) : Prop :=
  t.state ≠ TaskHeld ∧ t.state ≠ TaskHeldForChildren ∧ t.state ≠ TaskAwaitingChildren

theorem unheld_of_state {t u : Task} (h : u.state = t.state) (ht : Unheld t) : Unheld u := by
  unfold Unheld at *
  rw [h]
  exact ht

theorem unheld_default : Unheld (default : Task) := by
  unfold Unheld
  decide

theorem unheld_getD {l : List Task} (h : ∀ t ∈ l, Unheld t) (i : Nat) : Unheld (l.getD i default) := by
  rw [List.getD_eq_getElem?_getD]
  cases hi : l[i]? with
  | none => exact unheld_default
  | some t => exact h t (List.mem_of_getElem? hi)

theorem unheld_set {l : List Task} {i : Nat} {x : Task} (h : ∀ t ∈ l, Unheld t) (hx : Unheld x) :
    ∀ t ∈ l.set i x, Unheld t := by
  intro t ht
  rcases List.mem_or_eq_of_mem_set ht with ht | ht
  · exact h t ht
  · rw [ht]
    exact hx

theorem unheld_pointwise {l l' : List Task} (h : ∀ t ∈ l, Unheld t) (hlen : l'.length = l.length)
    (hk : ∀ k, k < l'.length → (l'.getD k default).state = (l.getD k default).state) : ∀ t ∈ l', Unheld t := by
  intro t ht
  obtain ⟨k, hk', rfl⟩ := List.getElem_of_mem ht
  have he := hk k hk'
  have hk'' : k < l.length := hlen ▸ hk'
  rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hk', Option.getD_some,
    List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hk'', Option.getD_some] at he
  exact unheld_of_state he (h _ (List.getElem_mem hk''))

theorem isDone_unheld {t : Task} (h : isDone t = true) : Unheld t := by
  unfold isDone at h
  refine ⟨fun hs => ?_, fun hs => ?_, fun hs => ?_⟩ <;> rw [hs] at h <;> revert h <;> decide

theorem running_unheld {t : Task} (h : t.state = TaskRunning) : Unheld t := by
  unfold Unheld
  rw [h]
  decide

/-- `Ledger []` already excludes every held task: a task carries a state the core writes, running, passed, verifying
or done. So no state meeting `Ledger []` fails `NoHolds` in its `held`, `held_for_children` or `awaiting_children`
part. -/
theorem ledger_unheld {s : State} (h : Ledger [] s) : ∀ t ∈ s.tasks, Unheld t := by
  intro t ht
  rcases ((h t ht).2.2 List.not_mem_nil).1 with hs | hs | hs | hs <;>
    (unfold Unheld; rw [hs]; decide)

/-- A task a review write leaves (`Writes.MovedTask`) is unheld where the task it was is: the same state, a state the
core writes outside a hold (`Settled`), or running. -/
theorem unheld_moved {a : Bool} {t' t : Task} (hm : Writes.MovedTask a t' t) (hu : Unheld t) : Unheld t' := by
  rcases hm.2.2.2 with hS | hS | hS
  · exact unheld_of_state hS.2.2.2.1 hu
  · rcases hS.1.1 with h | h | h | h <;> (unfold Unheld; rw [h]; decide)
  · exact running_unheld hS.1.1

/-- **The review handler puts no task in a held state** (`EngineWrite.reviewHandler`). A wait for a verifying is
not a held state. From the invariant, every resulting task is unheld (`Writes.moves_reviewHandler`, `unheld_moved`). -/
theorem reviewHandler_unheld {P : List (String × Int64)} {s : State} {«at» : Core.Time} {v : ReviewFact}
    (hI : InvAt P s) (hl : LoadedState (s.tasks.getD (taskIndex s.tasks v.task).1 default)) :
    ∀ t ∈ (Workflow.reviewHandler s «at» v).1.tasks, Unheld t := by
  intro t' ht'
  obtain ⟨t, ht, hm⟩ := (Writes.moves_reviewHandler hI.1.1.2.2 (Writes.passedAtEnd_of_ledger hI.2.2.1) hl).mem ht'
  exact unheld_moved hm ⟨(hI.2.1.2.2.2.2.1 t ht).1, (hI.2.1.2.2.2.2.1 t ht).2.1, (hI.2.1.2.2.2.2.1 t ht).2.2.1⟩

/-- **The engine's settle of a review round puts no task in a held state**, its task loaded
(`EngineWrite.roundSettle`, `Writes.moves_roundSettle`, `unheld_moved`). -/
theorem roundSettle_unheld {P : List (String × Int64)} {s : State} {«at» : Core.Time} {task : String}
    {before : Round} {said : String} {answered : Bool} (hI : InvAt P s)
    (hl : LoadedState (s.tasks.getD (taskIndex s.tasks task).1 default)) :
    ∀ t ∈ (roundSettle s «at» task before said answered).1.tasks, Unheld t := by
  intro t' ht'
  obtain ⟨t, ht, hm⟩ := (Writes.moves_roundSettle hI.1.1.2.2 (Writes.passedAtEnd_of_ledger hI.2.2.1) hl).mem ht'
  exact unheld_moved hm ⟨(hI.2.1.2.2.2.2.1 t ht).1, (hI.2.1.2.2.2.2.1 t ht).2.1, (hI.2.1.2.2.2.2.1 t ht).2.2.1⟩

/-- A write of the engine's two holds of a ready task's start (`EngineWrite.stopTask`, `EngineWrite.childrenHold`). -/
def HoldWrite (s s' : State) : Prop :=
  ∃ i, i < s.tasks.length ∧ Unstarted (s.tasks.getD i default) ∧
    (s' = withTask s i { (s.tasks.getD i default) with state := TaskHeld, wait := "" } ∨
      ∃ cw since mf, s' = childrenHeld s i cw since mf)

/-- Every engine write that a constructor models, from a state that keeps the invariant within a fact, puts no task in a
held state, or is one of the engine's holds of a ready task's start in `startReady` (`HoldWrite`: the stop of a lost
role, `workflow/engine_phase_start.go:454`; a children hold, `workflow/tasks.go:170-183`). Those two are the writes that
put a task in a held state, which no state meeting `NoHolds` admits and the statement's `AtWrites NoHolds` split takes
(`ProgressFinal.lean`). Every other write keeps every task's state, moves one task to running or to verifying or done,
(a fresh re-admission) leaves every task running at place 0, or (the review handler and its settle of a round) leaves
each task as it was, settled or running. The writes no constructor models (`unlisted`) admit any state: that case is a
`sorry`, as in `writeKeeps`. -/
theorem write_keeps_unheld {s s' : State} {P Q R : List (String × Int64)} (hw : EngineWrite s s' Q R)
    (hI : InvAt P s) : (∀ t ∈ s'.tasks, Unheld t) ∨ HoldWrite s s' := by
  have h : ∀ t ∈ s.tasks, Unheld t := fun t ht =>
    ⟨(hI.2.1.2.2.2.2.1 t ht).1, (hI.2.1.2.2.2.2.1 t ht).2.1, (hI.2.1.2.2.2.2.1 t ht).2.2.1⟩
  cases hw with
  | readAnswer i inputs digest compared _ _ _ _ => exact Or.inl (unheld_set h (unheld_of_state rfl (unheld_getD h i)))
  | joinAnswer i head inputs _ => exact Or.inl (unheld_set h (unheld_of_state rfl (unheld_getD h i)))
  | startRun r _ _ => exact Or.inl h
  | runEnd r _ _ => exact Or.inl h
  | gitHub pr linked rows tasks hg =>
    refine Or.inl (unheld_pointwise h hg.2.2.2.1 fun k hk => ?_)
    have he := congrArg Task.state (hg.2.2.2.2 k hk).1
    exact he
  | snapshot ra _ => exact Or.inl h
  | readmit s' hr =>
    refine Or.inl (unheld_pointwise h hr.2.2.1 fun k hk => ?_)
    have he := hr.2.2.2.1 k (hr.2.2.1 ▸ hk)
    dsimp only at he
    have he' := congrArg Task.state he.1
    exact he'
  | readmitFresh s' hr =>
    refine Or.inl fun t ht => ?_
    exact running_unheld (hr.2.2.1 t ht).unstarted.1
  | firstPlan s' hr =>
    refine Or.inl fun t ht => ?_
    exact running_unheld (hr.2.1 t ht).1.1
  | runStarted s' hr =>
    refine Or.inl fun t ht => ?_
    exact running_unheld (Writes.runStarted_unstarted hr t ht).1
  | ancestry tasks ha =>
    refine Or.inl (unheld_pointwise h ha.1 fun k hk => ?_)
    have he := congrArg Task.state (ha.2 k hk).1
    exact he
  | engineMove i t _ _ _ hf =>
    rcases hf with ⟨hf, _⟩ | ⟨hr, _⟩
    · exact Or.inl (unheld_set h (isDone_unheld hf))
    · exact Or.inl (unheld_set h (running_unheld hr))
  | wanted out => exact Or.inl h
  | readyJoin i _ hu _ _ =>
    exact Or.inl (unheld_set h (running_unheld (t := joinWaiting (s.tasks.getD i default)) hu.1))
  | moved m _ => exact Or.inl h
  | clearHandoff id rows linked _ => exact Or.inl h
  | stopTask i hi hu => exact Or.inr ⟨i, hi, hu, Or.inl rfl⟩
  | childrenHold i cw since mf hi hu => exact Or.inr ⟨i, hi, hu, Or.inr ⟨cw, since, mf, rfl⟩⟩
  | reviewHandler «at» v hl => exact Or.inl (reviewHandler_unheld hI hl)
  | roundSettle «at» task before said answered hl => exact Or.inl (roundSettle_unheld hI hl)
  | unlisted s' =>
    -- GAP: EngineWrite.unlisted: engine writes no constructor models (engine-writes-1f57.md G1-G31, W1-W5). Closed by: the complete EngineWrite, proved on infra-6532/progress (INFRA-6532 plan task t-progress, dispatch://INFRA-6532/artifact/plan-md#b-t-progress), its own pull request after the cutover. A proof-coverage gap (assumption ledger R-1 and PG-W0: engine writes no constructor models), not a defect main shares.
    sorry

/-- A review step that attests nothing (the retro after it is `retroStep`). -/
def reviewPlain : LineStep :=
  { (default : LineStep) with phase := Reviewing, role := Reviewer, claim := "L-1/reviewer" }

/-- Task `a` at its review, before its retro, waiting for nothing; its own pull request merged; an issue beneath. -/
def reviewBeneath : State :=
  { (default : State) with
    issue := "L-7", tree := "L-1", generation := 3, owner := "L-1/architect", runningAgentsKnown := true,
    beneath := ["L-8"],
    pullRequest := { (default : PullRequest) with state := PullRequestMerged, head := "h1", task := "a" },
    tasks := [{ (default : Task) with id := "a", line := [reviewPlain, retroStep], «at» := 1, state := TaskRunning }] }

/-- The reviewer's own approval of `a`'s pull request at `h1`, fresh, deciding, not refused. -/
def approval : ReviewFact :=
  { task := "a", pull := 0, state := DecisionApproved, decides := true, head := "h1", body := "", byApp := true,
    byReviewer := true, answered := true, earlierByTime := false, hasId := true, fresh := true, refusal := "",
    refusalLasts := false, inRound := true, entryStands := true }

/-- **The review writes hold no task.** From `reviewBeneath`, where no task is held but an issue beneath stands
(`NoHolds` fails in its part `beneath = []` alone), the review handler takes the approval of `a`, loaded (running): `a`
moves on to its retro and runs there, idle, its start handed off. The handler's `transition` writes no retro's or
children's hold (LEGION 2026-12-17 22:45Z, `engineEnter`). -/
theorem review_holds_none :
    (∀ t ∈ reviewBeneath.tasks, Unheld t) ∧ ¬ NoHolds reviewBeneath ∧
    EngineWrite reviewBeneath (Workflow.reviewHandler reviewBeneath 300 approval).1
      (handedOff reviewBeneath (Workflow.reviewHandler reviewBeneath 300 approval).1) [] ∧
    ((Workflow.reviewHandler reviewBeneath 300 approval).1.tasks.getD 0 default).«at» = 2 ∧
    ((Workflow.reviewHandler reviewBeneath 300 approval).1.tasks.getD 0 default).state = TaskRunning := by
  refine ⟨?_, by decide +kernel, EngineWrite.reviewHandler _ _ _ (by decide +kernel), by decide +kernel,
    by decide +kernel⟩
  intro t ht
  simp only [reviewBeneath, List.mem_singleton] at ht
  subst ht
  exact running_unheld rfl

/-- (4)'s control: `planning implementStep` without its running step's record, which keeps the invariant. -/
def unheldStart : State := { planning implementStep with runningAgents := [] }

/-- (4): `unheldStart` with task `a` held. -/
def heldTask : State := { unheldStart with tasks := unheldStart.tasks.map fun t => { t with state := TaskHeld } }

/-- (4)'s control: the close changes nothing of task `a` in `unheldStart`, which has M1. -/
theorem held_control :
    Inv unheldStart ∧ FactActs step 300 [] [] unheldStart [] [] ∧
    ∀ reaches, Progressing reaches (factOf step unheldStart [] 300 [] []) := by
  refine ⟨by inv_dec, ?_, fun reaches => ?_⟩
  · simp only [FactActs, ActsOK, CloseOK]
    decide +kernel
  · exact progressing_one (by decide +kernel) (NextMove.owed (by decide +kernel) (by decide +kernel))

/-- (4): a held task (outside `Ledger []`, as `ledger_unheld` says any must be) stays held through the close (the run of
its step stays open: `stepStanding` reads `held` as standing), and has no next move. -/
theorem held_cx :
    Contract heldTask ∧ Occupants heldTask ∧ ¬ Ledger [] heldTask ∧ ¬ NoHolds heldTask ∧
    FactActs step 300 [] [] heldTask [] [] ∧
    ∀ reaches, ¬ Progressing reaches (factOf step heldTask [] 300 [] []) := by
  refine ⟨by contract_dec, by decide +kernel, by decide +kernel, by decide +kernel, ?_, fun reaches => ?_⟩
  · simp only [FactActs, ActsOK, CloseOK]
    decide +kernel
  · exact not_progressing (by decide +kernel) (by decide +kernel)
      (stopped_no_move (by decide +kernel) (by decide +kernel))

/-! ## (5) An agent held by children (R29) -/

/-- The start of task `a`'s implementing step, as the engine hands it and as its held start keeps it. -/
def implStart : Owe :=
  { (default : Owe) with claim := "i", role := Implementer, task := "a", place := 1, phase := Implementing }

/-- The core's held start of `implStart` (episode 1) in generation 3. -/
def heldStart : AgentWaiter :=
  { generation := 3, task := "a", place := 1, role := Implementer, claim := "i", agent := "", claimAgent := "i",
    since := 100, episode := 1, childrenHeld := false, start := implStart }

/-- Task `a` of a one-step line waits for its agent on `heldStart`, an agent no running step holds. -/
def waitingAgent : State :=
  { (default : State) with
    issue := "L-7", tree := "L-1", generation := 3, owner := "L-1/architect",
    pullRequest := { (default : PullRequest) with state := PullRequestOpen, head := "h1" },
    tasks := [{ (default : Task) with
      id := "a", line := [implementStep], «at» := 1, state := TaskRunning, wait := WaitAgent }],
    agentWaiters := [heldStart], lastEffect := 2, runningAgentsKnown := true }

/-- (5): `waitingAgent` with task `a`'s agent held by children. -/
def agentHeld : State :=
  { waitingAgent with tasks := waitingAgent.tasks.map fun t =>
      { t with state := TaskAwaitingChildren, agentHeldByChildren := true } }

/-- (5)'s control: from `waitingAgent`, which keeps the invariant, the close's `AgentAvailable` releases the held start
(`close`, `started`) and owes task `a`'s start. Task `a` has M1. -/
theorem agent_free_control :
    Inv waitingAgent ∧ FactActs step 300 [] [] waitingAgent [] [] ∧
    ∀ reaches, Progressing reaches (factOf step waitingAgent [] 300 [] []) := by
  refine ⟨by inv_dec, ?_, fun reaches => ?_⟩
  · simp only [FactActs, ActsOK, CloseOK]
    decide +kernel
  · exact progressing_one (by decide +kernel) (NextMove.owed (by decide +kernel) (by decide +kernel))

/-- The loaded hold survives the fact, but the same task may progress without the hold. -/
theorem agent_held_trace :
    factOf step agentHeld [] 300 [] [] = agentHeld ∧ ¬ Ledger [] agentHeld ∧
    (∀ reaches, ¬ Progressing reaches (factOf step agentHeld [] 300 [] [])) ∧
    (∀ reaches, Progressing reaches (factOf step waitingAgent [] 300 [] [])) := by
  have hf : factOf step agentHeld [] 300 [] [] = agentHeld := by decide +kernel
  refine ⟨hf, ?_, ?_, ?_⟩
  · intro h
    have hc := (h (onlyTask agentHeld) (by decide +kernel)).2.2 (by decide +kernel)
    have hState : ¬ ((onlyTask agentHeld).state = TaskRunning ∨ (onlyTask agentHeld).state = TaskPassed ∨
        (onlyTask agentHeld).state = TaskVerifying ∨ (onlyTask agentHeld).state = TaskDone) := by
      decide +kernel
    exact hState hc.1
  · intro reaches
    rw [hf]
    exact not_progressing (by decide +kernel) (by decide +kernel)
      (stopped_no_move (by decide +kernel) (by decide +kernel))
  · intro reaches
    exact progressing_one (by decide +kernel) (NextMove.owed (by decide +kernel) (by decide +kernel))

/-- **(5) An agent held by children**: `agentHeld` has the state the loader projects for the owner of a children wait.
The close cannot release its queued start, and the open task has no next move while it awaits children. -/
theorem agent_held_cx :
    Contract agentHeld ∧ ¬ Ledger [] agentHeld ∧ Occupants agentHeld ∧ ¬ NoHolds agentHeld ∧
    agentHeld = { waitingAgent with tasks := waitingAgent.tasks.map fun t =>
      { t with state := TaskAwaitingChildren, agentHeldByChildren := true } } ∧
    FactActs step 300 [] [] agentHeld [] [] ∧ factOf step agentHeld [] 300 [] [] = agentHeld ∧
    ∀ reaches, ¬ Progressing reaches (factOf step agentHeld [] 300 [] []) := by
  obtain ⟨hf, hl, hm, _⟩ := agent_held_trace
  refine ⟨by contract_dec, hl, by decide +kernel, by decide +kernel, rfl, ?_, hf, hm⟩
  simp only [FactActs, ActsOK, CloseOK]
  decide +kernel

/-! ## (6) A held start held by children (R29) -/

/-- A held start of `implStart` held by children, of generation 4 (episode 2): stale in generation 3. -/
def staleHeld : AgentWaiter := { heldStart with generation := 4, since := 50, episode := 2, childrenHeld := true }

/-- (6): `waitingAgent` with `staleHeld` stored after its held start. -/
def staleChildren : State := { waitingAgent with agentWaiters := [heldStart, staleHeld] }

/-- (6)'s control: `staleChildren` with the stale held start not held by children. -/
def staleFree : State := { waitingAgent with agentWaiters := [heldStart, { staleHeld with childrenHeld := false }] }

/-- The re-admission of `s` into generation 4 (`Readmitted`): each task's wait for its agent ends
(`record/plan.go:1579-1583`), and the held starts the next load reads are the open obligations, each of the generation
that opened it, an earlier one (`corerun/workflowcore/settle_inputs.go:99-160`), so no stored start of generation 4 is
read. -/
def readmitted (s : State) : State :=
  { s with generation := 4, runs := [], tasks := s.tasks.map fun t => { t with wait := carriedWait t.wait },
           agentWaiters := s.agentWaiters.filter fun w => w.generation ≠ 4 }

/-- **A re-admission leaves no held start current**: it ends every wait for an agent and leaves no held start of its
generation (`Readmitted`), so after it no task waits for its agent and no held start, held by children or not, is
current (`HeldStart`). -/
theorem readmit_ends_waits {s s' : State} (h : Readmitted s s') :
    (∀ t ∈ s'.tasks, t.wait ≠ WaitAgent) ∧ ∀ t i, ¬ HeldStart s' t i := by
  obtain ⟨-, -, hlen, ht, hw, -⟩ := h
  refine ⟨fun t htm => ?_, fun t i hh => ?_⟩
  · obtain ⟨k, hk, rfl⟩ := Writes.mem_getD htm
    have he := ht k (hlen ▸ hk)
    dsimp only at he
    rw [congrArg Task.wait he.1]
    exact Writes.carriedWait_ne _
  · obtain ⟨hi, -, -, hg, -⟩ := hh
    have hm : s'.agentWaiters.getD i default ∈ s'.agentWaiters := by
      rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hi, Option.getD_some]
      exact List.getElem_mem hi
    exact (hw _ hm).1 hg

/-- (6)'s control: before a re-admission, `readmit_ends_waits`' conclusion fails. In `staleFree`, which keeps the
invariant, and in `staleChildren`, task `a` waits for its agent on a held start of its generation (M2's read). -/
theorem stale_free_control :
    Inv staleFree ∧ HeldStart staleFree (staleFree.tasks.getD 0 default) 0 ∧
      HeldStart staleChildren (staleChildren.tasks.getD 0 default) 0 ∧
      (staleChildren.tasks.getD 0 default).wait = WaitAgent :=
  ⟨by inv_dec, by decide +kernel, by decide +kernel, rfl⟩

/-- (6), excluded on #10082: `staleChildren` meets `Contract`, `Ledger []` and `Occupants` and fails `NoHolds` in its
part `∀ w ∈ s.agentWaiters, w.childrenHeld = false` alone (`staleFree`, the same state with the second held start not
held by children, meets `Inv`), and its stored start of generation 4 is held by children. Every re-admission of it
ends task `a`'s wait and leaves no held start current (`readmit_ends_waits`), so none makes the held start held by
children `a`'s only current one; the re-admission into generation 4 (`readmitted`) is one. -/
theorem stale_children_excluded :
    Contract staleChildren ∧ Ledger [] staleChildren ∧ Occupants staleChildren ∧ ¬ NoHolds staleChildren ∧
    staleChildren = { staleFree with agentWaiters := [heldStart, staleHeld] } ∧
    Readmitted staleChildren (readmitted staleChildren) ∧
    ∀ s', Readmitted staleChildren s' → (∀ t ∈ s'.tasks, t.wait ≠ WaitAgent) ∧ ∀ t i, ¬ HeldStart s' t i :=
  ⟨by contract_dec, by decide +kernel, by decide +kernel, by decide +kernel, rfl, by decide +kernel,
    fun _ h => readmit_ends_waits h⟩

/-! ## The control of the statement's hold split -/

/-- **The hold split's control** (`fact_keeps_progress_step`, `ProgressFinal.lean`; p-core-holds): `lingering` meets
the statement's premises, the loader's contract `InvL` and `Kept` (no evidence), the planner's completion meets
`FactActsL`, a hold stands (the tree lingers), and the fact leaves task `a` open with no next move: guarantee 1 is false
there, so its branch is a `sorry`. -/
theorem holds_stalls :
    InvL lingering ∧ Kept lingering ∧ FactActsL step 300 [] [] lingering [] plannedFact ∧ ¬ NoHolds lingering ∧
    ∀ reaches, ¬ Progressing reaches (factOf step lingering plannedFact 300 [] []) := by
  obtain ⟨hC, hL, hO, hN, -, hF, hP⟩ := lingers_cx
  exact ⟨⟨contractL_of hC, fun _ => ⟨hO, fun _ => hL⟩⟩, kept_empty rfl, factActsL_of hF, hN, hP⟩

/-- The hold split's control refutes guarantee 1 for the copy's `step`. -/
theorem holds_refutes : ¬ FactKeepsProgress step := fun h => by
  obtain ⟨hI, hK, hF, -, hP⟩ := holds_stalls
  exact hP (fun _ => True) (h (fun _ => True) _ _ _ _ _ hI hK hF (fun _ _ _ => trivial)).2.2

/-! ## The axioms check -/

/-- info: 'Workflow.Progress.Holds.planning_impl_control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms planning_impl_control
/-- info: 'Workflow.Progress.Holds.lingers_cx' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms lingers_cx
/-- info: 'Workflow.Progress.Holds.planning_retro_control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms planning_retro_control
/-- info: 'Workflow.Progress.Holds.beneath_cx' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms beneath_cx
/-- info: 'Workflow.Progress.Holds.resting_cx' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms resting_cx
/-- info: 'Workflow.Progress.Holds.child_retro_cx' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms child_retro_cx
/-- info: 'Workflow.Progress.Holds.awaiting_cx' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms awaiting_cx
/-- info: 'Workflow.Progress.Holds.ledger_unheld' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms ledger_unheld
/-- info: 'Workflow.Progress.Holds.write_keeps_unheld' depends on axioms: [propext, sorryAx, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms write_keeps_unheld
/-- info: 'Workflow.Progress.Holds.reviewHandler_unheld' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms reviewHandler_unheld
/-- info: 'Workflow.Progress.Holds.roundSettle_unheld' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms roundSettle_unheld
/-- info: 'Workflow.Progress.Holds.review_holds_none' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms review_holds_none
/-- info: 'Workflow.Progress.Holds.held_control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms held_control
/-- info: 'Workflow.Progress.Holds.held_cx' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms held_cx
/-- info: 'Workflow.Progress.Holds.agent_free_control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms agent_free_control
/-- info: 'Workflow.Progress.Holds.agent_held_cx' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms agent_held_cx
/-- info: 'Workflow.Progress.Holds.agent_held_trace' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms agent_held_trace
/-- info: 'Workflow.Progress.Holds.held_free_no_move' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms held_free_no_move
/-- info: 'Workflow.Progress.Holds.readmit_ends_waits' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms readmit_ends_waits
/-- info: 'Workflow.Progress.Holds.stale_free_control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms stale_free_control
/-- info: 'Workflow.Progress.Holds.stale_children_excluded' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms stale_children_excluded
/-- info: 'Workflow.Progress.Holds.holds_stalls' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms holds_stalls
/-- info: 'Workflow.Progress.Holds.holds_refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms holds_refutes

end Holds
end Progress
end Workflow

namespace Workflow.Progress.ChildrenWaitCoverage

open Holds

private def entry : LineStep := { (default : LineStep) with
  phase := Implementing, role := Implementer, claim := "I/impl", agent := "impl", implements := true }

private def heldTask : Task := { (default : Task) with
  id := "a", line := [entry], «at» := 1, state := TaskAwaitingChildren, agentHeldByChildren := true }

private def loadedHeld : State := { (default : State) with
  issue := "I", generation := 3, lastEffect := 2, runningAgentsKnown := true, tasks := [heldTask],
  childrenWait := { owner := "a", start := Implementing, reason := "open child", since := 5, children := ["I-child"] },
  childrenWaitedAt := 5, openChildren := [{ key := "I-child", status := "todo", cycle := "" }] }

private def loadedUnheld : State :=
  let run : Run := { (default : Run) with
    task := "a", place := 1, role := Implementer, claim := "I/impl", entry := 1 }
  let openRun : OpenRun := { (default : OpenRun) with
    generation := 3, task := "a", place := 1, role := Implementer, claim := "I/impl", entry := 1 }
  let occupant : AgentOccupant :=
    { task := "a", place := 1, agent := "impl", claimAgent := "I/impl", childrenHeld := false }
  { loadedHeld with
    tasks := [{ heldTask with state := TaskRunning, agentHeldByChildren := false }],
    childrenWait := default, openChildren := [], runs := [run], openRuns := [openRun],
    runningAgents := [occupant] }

private theorem heldContract : ContractL loadedHeld := by
  unfold ContractL
  refine ⟨?_, ?_, ?_, ⟨fun _ => 0, ?_⟩, ?_⟩ <;> (try unfold MemberContract) <;> decide +kernel

private theorem unheldContract : Contract loadedUnheld := by
  unfold Contract
  refine ⟨?_, ?_, ?_, ⟨fun _ => 0, ?_⟩, ?_⟩ <;> (try unfold MemberContract) <;> decide +kernel

private theorem awaiting_children_excluded (s : State) (t : Task) (ht : t ∈ s.tasks)
    (hw : t.state = TaskAwaitingChildren) : ¬ Inv s :=
  fun h => (h.2.1.2.2.2.2.1 t ht).2.2.1 hw

/-- A loaded children wait meets the public input, so the fact reaches the existing held-state branch. -/
theorem held_public_input :
    InvL loadedHeld ∧ Kept loadedHeld ∧ ¬ Inv loadedHeld ∧ ¬ Ledger [] loadedHeld ∧
      FactActsL step 10 [] [] loadedHeld [] [] ∧ ¬ AtWrites NoHolds loadedHeld [] [] [] ∧
      ¬ Progressing (fun _ => True) (factOf step loadedHeld [] 10 [] []) := by
  have hNo : ¬ NoHolds loadedHeld := by decide +kernel
  refine ⟨⟨heldContract, fun h => (hNo h).elim⟩, kept_empty rfl,
    awaiting_children_excluded loadedHeld heldTask (by decide +kernel) rfl, by decide +kernel,
    ?_, fun h => hNo h.1, ?_⟩
  · simp only [FactActsL, ActsL, CloseOKL, HandOrder]
    decide +kernel
  · have he : factOf step loadedHeld [] 10 [] [] = loadedHeld := by decide +kernel
    rw [he]
    intro hp
    exact stopped_no_move (by decide : heldTask.state ≠ TaskRunning) (by decide : heldTask.state ≠ TaskPassed)
      (fun h => (by decide : heldTask.wait ≠ WaitVerifying) h.1)
      (hp rfl heldTask (by decide +kernel))

/-- With no children wait, the same task with a current run also meets the internal invariant. -/
theorem unheld_control :
    InvL loadedUnheld ∧ Inv loadedUnheld ∧ Ledger [] loadedUnheld ∧ AtWrites NoHolds loadedUnheld [] [] [] := by
  have hN : NoHolds loadedUnheld := by decide +kernel
  have hL : Ledger [] loadedUnheld := by decide +kernel
  have hO : Occupants loadedUnheld := by decide +kernel
  refine ⟨⟨contractL_of unheldContract, fun _ => ⟨hO, fun _ => hL⟩⟩, ⟨unheldContract, hN, hL, hO⟩, hL, ?_⟩
  exact ⟨hN, fun _ hm => by simp at hm⟩

/-- info: 'Workflow.Progress.ChildrenWaitCoverage.held_public_input' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms held_public_input
/-- info: 'Workflow.Progress.ChildrenWaitCoverage.unheld_control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms unheld_control

end Workflow.Progress.ChildrenWaitCoverage
