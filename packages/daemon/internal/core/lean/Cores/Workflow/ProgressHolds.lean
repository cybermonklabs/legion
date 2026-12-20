import Cores.Workflow.ProgressWrites

/-!
# ProgressHolds: each hold `NoHolds` excludes, against progress (INFRA-6532)

`NoHolds` (`Progress.lean`) excludes the holds R29, R41 and R42 forbid and the s2 copy still has (#10082). For holds
(1) to (3) this file gives, on the unchanged copy's `step`, a state `s` that meets `Contract`, `Ledger []` and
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
  `beneath`, `resting` and `openChildren`. No engine write from a state that keeps the invariant within a fact puts a
  task in one of those states (`write_keeps_unheld`); the review handler and the settle of a review round follow Go's
  `transition`, which writes no retro's or children's hold, so they hold no task even where `beneath` stands
  (`review_holds_none`). No rule file of the copy writes `held`; they only read it (`Step.lean:55, 95, 774`,
  `Stepping.lean:152, 301`). A held task has no next move (`stopped_no_move`), shown on a state outside `Ledger []`:
  `held_cx`, control `held_control`.
- (5) An agent held by children (R29): the held start of a task whose agent is held by children stays held after every
  fact (`agentWaitReady`, `Step.lean:163-164`), and nothing holds its agent (no running step, no earlier held start), so
  M2, which needs a blocker (Main, 2026-12-19), does not apply: the task has no next move (`held_free_no_move`):
  `agent_held_cx`; control `agent_free_control`, where the close's `AgentAvailable` releases it. Before M2 needed a
  blocker this hold was no counterexample (`agent_held_moves`, restated as `agent_held_cx` with its negation; ported
  from G1On10082's 8b4a8ec1).
- (6) A held start held by children (`AgentWaiter.childrenHeld`, R29): no progress counterexample. Code reading, not
  proved here: such a start is valid only while its task waits for its agent at its place in its generation, and then
  `Ledger []` gives the task a valid held start that children do not hold, with the same task, place and generation.
  The two stay valid together through every act but a re-admission, and the copy's reads (`agentWaitReady`,
  `agentBusyUnder`, `awaitAgent`, `mootAgentTask`) decide as if only the second stood. This file's route was a
  re-admission into the generation of a stored start held by children, which left that start the task's only current
  one, the task still waiting for its agent, with no next move (`stale_children_excluded`). The engine's re-admission
  (`EngineWrite.readmitCarried`) ends a wait for an agent and the start it kept (`CarryPlan`,
  `record/plan.go:1579-1583`, asserted by `record/plan_held_test.go:316`): the written state holds no held start
  (`agentWaiters := []`), the hand-off owes the task's start, and the same fact from `staleChildren` leaves the task
  M1 (`stale_children_moves`), as from `staleFree` (`stale_free_control`); `stale_children_excluded` was deleted.
  `NoHolds`' part `childrenHeld = false` still fails before the write, and the write itself now meets `NoHolds`: the
  re-admission clears the stale held start, so nothing of this hold is left after it.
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
instance (l : List Effect) : Decidable (IdsPositive l) := by unfold IdsPositive; infer_instance
instance (s : State) (t : Task) : Decidable (IdleCarried s t) := by unfold IdleCarried; infer_instance
instance (s : State) (t : Task) : Decidable (Carried s t) := by unfold Carried; infer_instance
instance (P : List (String × Int64)) (s : State) : Decidable (Ledger P s) := by unfold Ledger; infer_instance
instance (s : State) : Decidable (Occupants s) := by unfold Occupants; infer_instance
instance (s : State) : Decidable (NoHolds s) := by unfold NoHolds; infer_instance
instance (s : State) (t : Task) : Decidable (OpenTask s t) := by unfold OpenTask; infer_instance
instance (rs rs' : List OpenRun) : Decidable (OpenRunsRemapped rs rs') := by unfold OpenRunsRemapped; infer_instance
instance (rows rows' : List Row) : Decidable (RowsCarried rows rows') := by unfold RowsCarried; infer_instance

/-- `Contract` of a concrete state whose tasks need nothing: the needs are acyclic under the rank 0, and every other part
is decided. -/
macro "contract_dec" : tactic =>
  `(tactic| (unfold Contract; refine ⟨?_, ?_, ?_, ⟨fun _ => 0, ?_⟩, ?_⟩ <;> decide +kernel))

/-- `Inv` of a concrete state whose tasks need nothing. -/
macro "inv_dec" : tactic =>
  `(tactic| (unfold Inv; exact ⟨by contract_dec, by decide +kernel, by decide +kernel, by decide +kernel⟩))

/-! ## Reading no next move -/

/-- A task neither running nor passed has no next move: every case needs it running or passed. -/
theorem stopped_no_move {reaches : Notice → Prop} {s : State} {t : Task} (hr : t.state ≠ TaskRunning)
    (hp : t.state ≠ TaskPassed) : ¬ NextMove reaches s t := by
  intro h
  cases h with
  | owed hi _ => exact hr hi.1
  | held _ hs _ _ _ _ _ _ => exact hr hs
  | report hi _ _ => exact hr hi.1
  | read ha _ =>
    rcases ha with ha | ha
    · exact hp ha
    · exact hr ha.1
  | join hs _ => exact hr hs
  | waitsOn ha _ _ =>
    rcases ha with ha | ha
    · exact hp ha
    · exact hr ha.1
  | waitsOnInput hi => exact hr hi.1
  | notice _ hn _ => cases hn <;> exact hr ‹Idle t›.1
  | mergeQueued hm => exact hr hm.1.1
  | needsWait hu _ _ _ _ => exact hr hu.1
  | startReady hu _ => exact hr hu.1

/-- A running task that waits for nothing has no next move where it has started (its place is not 0), nothing is owed
to it, no run of its step is open, it stands at neither an acceptance nor a merge, the issue's pull request is not its
own and closed (M7's close notice, LEGION 2026-12-20 13:02:12Z (1)), and its step attests nothing (M6 for an idle
attester, `waitsOnInput`, LEGION 13:02:12Z (3)). -/
theorem idle_no_move {reaches : Notice → Prop} {s : State} {t : Task} (hI : Idle t) (h0 : t.«at» ≠ 0)
    (hO : ¬ StartOwed s t) (hR : ¬ OpenRunAt s t) (hAcc : phaseAt t ≠ Accepting) (hM : phaseAt t ≠ Merging)
    (hC : ¬ (s.pullRequest.state = PullRequestClosed ∧ s.pullRequest.task = t.id))
    (hA : (stepAt t t.«at»).1.attests = false) :
    ¬ NextMove reaches s t := by
  have hw : t.wait = "" := hI.2
  have hs : t.state = TaskRunning := hI.1
  intro h
  cases h with
  | owed _ ho => exact hO ho
  | held _ _ hw' _ _ _ _ _ => rw [hw] at hw'; exact absurd hw' (by decide)
  | report _ _ hr =>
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
  | waitsOnInput _ _ _ _ ha => rw [hA] at ha; exact absurd ha (by decide)
  | notice _ hn _ =>
    cases hn with
    | acceptance _ hp => exact hAcc hp
    | pullRequestElsewhere _ _ hr =>
      obtain ⟨r, hr, h1, h2, h3, _⟩ := hr
      exact hR ⟨r, hr, h1, h2, h3⟩
    | mergedIntoIssueBase _ hp _ _ => exact hM hp
    | closeHeld _ hp _ _ _ => exact hM hp
    | pullRequestClosed _ hp hc => exact hp.elim hM (fun ht => hC ⟨hc, ht⟩)
    | reviewRound _ _ hr =>
      obtain ⟨r, hr, h1, h2, h3, _⟩ := hr
      exact hR ⟨r, hr, h1, h2, h3⟩
  | mergeQueued hm => exact hM hm.2.1
  | needsWait hu _ _ _ _ => exact h0 hu.2.2
  | startReady hu _ => exact h0 hu.2.2

/-- A running task that waits for its agent has no next move where no held start of it stands (M2 needs one). -/
theorem waiting_no_move {reaches : Notice → Prop} {s : State} {t : Task} (hs : t.state = TaskRunning)
    (hw : t.wait = WaitAgent) (hH : ¬ ∃ i, HeldStart s t i) : ¬ NextMove reaches s t := by
  have hne : t.wait ≠ "" := by rw [hw]; decide
  have hnj : t.wait ≠ WaitJoin := by rw [hw]; decide
  have hna : t.wait ≠ WaitAttestation := by rw [hw]; decide
  have hnp : t.state ≠ TaskPassed := by rw [hs]; decide
  intro h
  cases h with
  | owed hi _ => exact hne hi.2
  | held i _ _ hh _ _ _ _ => exact hH ⟨i, hh⟩
  | report hi _ _ => exact hne hi.2
  | read ha _ =>
    rcases ha with ha | ha
    · exact hnp ha
    · exact hna ha.2
  | join _ hw' => exact hnj hw'
  | waitsOn ha _ _ =>
    rcases ha with ha | ha
    · exact hnp ha
    · exact hna ha.2
  | waitsOnInput hi => exact hne hi.2
  | notice _ hn _ => cases hn <;> exact hne ‹Idle t›.2
  | mergeQueued hm => exact hne hm.1.2
  | needsWait hu _ _ _ _ => exact hne hu.2.1
  | startReady hu _ => exact hne hu.2.1

/-- A task that waits for its agent has no next move where no held start of it is blocked (`Blocked`): its only move
would be M2, which needs a blocker (Main, 2026-12-19). -/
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
  | report hi _ _ => exact hni hi
  | read ha _ => exact hna ha
  | join _ hj => exact absurd (hw.symm.trans hj) (by decide)
  | waitsOn ha _ _ => exact hna ha
  | waitsOnInput hi => exact hni hi
  | needsWait hu' _ _ _ _ => exact hu hu'
  | notice _ hn _ => cases hn <;> exact hni ‹Idle t›
  | mergeQueued hm => exact hni hm.1
  | startReady hu' _ => exact hu hu'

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
    commit := "h1", body := "{}", write := WriteWritten, record := "rec", version := 1, session := "s" }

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
        (by decide +kernel) (by decide +kernel) (by decide +kernel) (by decide +kernel))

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

theorem passed_unheld {t : Task} (h : t.state = TaskPassed) : Unheld t := by
  unfold Unheld
  rw [h]
  decide

/-- `Ledger []` already excludes every held task: a task carries a state the core writes, running, passed, verifying
or done. So no state meeting `Ledger []` fails `NoHolds` in its `held`, `held_for_children` or `awaiting_children`
part. -/
theorem ledger_unheld {s : State} (h : Ledger [] s) : ∀ t ∈ s.tasks, Unheld t := by
  intro t ht
  rcases ((h t ht).2 List.not_mem_nil).1 with hs | hs | hs | hs <;>
    (unfold Unheld; rw [hs]; decide)

/-- A task a review write leaves (`Writes.MovedTask`) is unheld where the task it was is: the same state, a state the
core writes outside a hold (`Settled`), or running. -/
theorem unheld_moved {a : Bool} {t' t : Task} (hm : Writes.MovedTask a t' t) (hu : Unheld t) : Unheld t' := by
  rcases hm.2.2 with hS | hS | hS
  · exact unheld_of_state hS.2.2.2.1 hu
  · rcases hS.1.1 with h | h | h | h <;> (unfold Unheld; rw [h]; decide)
  · exact running_unheld hS.1.1

/-- No engine write from a state that keeps the invariant within a fact puts a task in a held state: each keeps every
task's state, moves one task to running, passed, verifying or done, or leaves its new tasks running or done (a new
generation, a version of the plan, the default plan); the review handler and the settle of a review round leave each
task as it was, settled or running (`Writes.moves_reviewHandler`, `Writes.moves_roundSettle`, `unheld_moved`). -/
theorem write_keeps_unheld {s s' : State} {P Q R : List (String × Int64)} (hw : EngineWrite s s' Q R)
    (hI : InvAt P s) : ∀ t ∈ s'.tasks, Unheld t := by
  have h : ∀ t ∈ s.tasks, Unheld t := fun t ht =>
    ⟨(hI.2.1.2.2.2.2.1 t ht).1, (hI.2.1.2.2.2.2.1 t ht).2.1, (hI.2.1.2.2.2.2.1 t ht).2.2.1⟩
  have hone : ∀ (i : Nat) (x : Task), x.state = (s.tasks.getD i default).state → ∀ t ∈ (withTask s i x).tasks,
      Unheld t := fun i _ hx => unheld_set h (unheld_of_state hx (unheld_getD h i))
  cases hw with
  | readAnswer i => exact hone i _ (by rfl)
  | joinAnswer i => exact hone i _ (by rfl)
  | passHead i => exact hone i _ (by rfl)
  | joinAgain i => exact hone i _ (by rfl)
  | joinUnqueue i => exact hone i _ (by rfl)
  | waitAttest i => exact hone i _ (by rfl)
  | readyJoin i =>
    rw [joinStart, (Writes.clearHandoff_frame _ i).2]
    exact hone i _ (by rfl)
  | endTasks ts leave hlen ht =>
    intro t htm
    obtain ⟨k, hk, rfl⟩ := Writes.mem_getD (show t ∈ ts from htm)
    rw [ht k (hlen ▸ hk)]
    refine isDone_unheld ?_
    unfold isDone
    dsimp only
    by_cases hm : leave = false ∧ merges (taskAt s k) = true
    · rw [if_pos hm]; decide
    · rw [if_neg hm]; decide
  | gitHub s' _ hg =>
    refine unheld_pointwise h hg.2.2.1 fun k hk => ?_
    have he := congrArg Task.state (hg.2.2.2.1 k (hg.2.2.1 ▸ hk)).1
    exact he
  | ancestry tasks ha =>
    refine unheld_pointwise h ha.1 fun k hk => ?_
    have he := congrArg Task.state (ha.2 k hk).1
    exact he
  | engineMove i t merger ra _ _ _ _ _ _ _ _ _ _ hcase =>
    show ∀ u ∈ (moveWrite s i t merger).tasks, Unheld u
    rw [(Writes.moveWrite_frame s i t merger).2]
    rcases hcase with ⟨hf, _⟩ | ⟨hr, _⟩ | ⟨hp, _⟩
    · exact unheld_set h (isDone_unheld hf)
    · exact unheld_set h (running_unheld hr)
    · exact unheld_set h (passed_unheld hp)
  | runStarted tasks _ hlen ht =>
    refine unheld_pointwise h hlen fun k hk => ?_
    have he := congrArg Task.state (ht k (hlen ▸ hk)).1
    exact he
  | versionChange v _ _ _ _ hfin _ _ =>
    intro t ht
    obtain ⟨u, hu, rfl⟩ := List.mem_map.mp ht
    rcases written_mem_or_unstarted hu with hx | hs
    · rcases (hfin u hx).1 with hp | hd
      · refine passed_unheld ?_
        show (if u.state == TaskVerifying then TaskDone else u.state) = TaskPassed
        rw [hp]; decide
      · exact isDone_unheld (show isDone (carriedOf u) = true by rw [isDone_carriedOf]; exact hd)
    · exact running_unheld (carriedOf_unstarted hs).1
  | versionKept v _ _ _ hfin _ _ =>
    intro t ht
    rcases written_mem_or_unstarted ht with hx | hs
    · exact h t hx
    · exact running_unheld hs.1
  | keptChange _ _ _ _ hfin =>
    intro t ht
    obtain ⟨u, hu, rfl⟩ := List.mem_map.mp ht
    rcases (hfin u hu).1 with hp | hd | hs
    · refine passed_unheld ?_
      show (if u.state == TaskVerifying then TaskDone else u.state) = TaskPassed
      rw [hp]; decide
    · exact isDone_unheld (show isDone (carriedOf u) = true by rw [isDone_carriedOf]; exact hd)
    · exact running_unheld (carriedOf_unstarted hs).1
  | replan tasks rows planRoles _ _ hstart hnew hnd =>
    intro t' ht'
    by_cases hex : ∃ t ∈ s.tasks, t.id = t'.id ∧ ¬ Unstarted t
    · obtain ⟨t, ht, hid, hnu⟩ := hex
      obtain ⟨t'', ht'', he, -, -, -⟩ := hstart t ht hnu
      have hid'' : t'.id = t''.id := hid.symm.trans (congrArg Task.id he).symm
      have heq : t' = t'' := C5Frames.eq_of_ids_nodup hnd ht' ht'' hid''
      subst heq
      exact unheld_of_state (congrArg Task.state he) (h t ht)
    · exact running_unheld (hnew t' ht' fun t ht hid => Classical.byContradiction fun hnu => hex ⟨t, ht, hid, hnu⟩).1
  | newRun s' st a line rs _ htasks hcase =>
    intro t ht
    rw [htasks, List.mem_singleton] at ht
    subst ht
    rcases hcase with ⟨rfl, -⟩ | ⟨rfl, -⟩
    · exact running_unheld rfl
    · refine isDone_unheld ?_
      show isDone (noPlanTask TaskDone a line) = true
      simp [isDone, noPlanTask]
  | readmitCarried s' rs _ _ hlen htasks =>
    refine unheld_pointwise h hlen fun k hk => ?_
    have he := congrArg Task.state (htasks k (hlen ▸ hk))
    exact he
  | treeClear s' _ _ _ _ _ hlen hpull =>
    refine unheld_pointwise h hlen fun k hk => ?_
    rcases hpull k (hlen ▸ hk) with he | ⟨-, he⟩
    · have h2 := congrArg Task.state he
      exact h2
    · have h2 := congrArg Task.state he
      exact h2
  | defaultPlanAtClose =>
    intro t ht
    rw [List.mem_singleton] at ht
    subst ht
    exact running_unheld rfl
  | reviewHandler «at» v hl =>
    intro t' ht'
    obtain ⟨t, ht, hm⟩ := (Writes.moves_reviewHandler hI.1.1.2.2 hl).mem ht'
    exact unheld_moved hm (h t ht)
  | roundSettle «at» task before said answered hl =>
    intro t' ht'
    obtain ⟨t, ht, hm⟩ := (Writes.moves_roundSettle hI.1.1.2.2 hl).mem ht'
    exact unheld_moved hm (h t ht)
  | _ => exact h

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
moves on to its retro and runs there, idle, its start handed off. Go's `transition` writes no retro's or children's hold
(LEGION 2026-12-17 22:45Z, `engineEnter`), so the state that held `a` for its children on the earlier model of the
handler now moves. -/
theorem review_holds_none :
    (∀ t ∈ reviewBeneath.tasks, Unheld t) ∧ ¬ NoHolds reviewBeneath ∧
    EngineWrite reviewBeneath (Workflow.reviewHandler reviewBeneath 300 approval).1
      (handedOff reviewBeneath (Workflow.reviewHandler reviewBeneath 300 approval).1) [] ∧
    ((Workflow.reviewHandler reviewBeneath 300 approval).1.tasks.getD 0 default).«at» = 2 ∧
    ((Workflow.reviewHandler reviewBeneath 300 approval).1.tasks.getD 0 default).state = TaskRunning := by
  refine ⟨?_, by decide +kernel, EngineWrite.reviewHandler _ _ _ (by decide +kernel)
    (by unfold RoundFresh; dsimp only; intro h; exact absurd h (by decide +kernel)) (by decide +kernel),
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
  { waitingAgent with tasks := waitingAgent.tasks.map fun t => { t with agentHeldByChildren := true } }

/-- (5)'s control: from `waitingAgent`, which keeps the invariant, the close's `AgentAvailable` releases the held start
(`close`, `started`) and owes task `a`'s start. Task `a` has M1. -/
theorem agent_free_control :
    Inv waitingAgent ∧ FactActs step 300 [] [] waitingAgent [] [] ∧
    ∀ reaches, Progressing reaches (factOf step waitingAgent [] 300 [] []) := by
  refine ⟨by inv_dec, ?_, fun reaches => ?_⟩
  · simp only [FactActs, ActsOK, CloseOK]
    decide +kernel
  · exact progressing_one (by decide +kernel) (NextMove.owed (by decide +kernel) (by decide +kernel))

/-- **(5) An agent held by children**: from `agentHeld`, which meets `Contract`, `Ledger []` and `Occupants` and fails
`NoHolds` in that part, the close changes nothing (`agentWaitReady` is false for a task whose agent is held by
children), so the start stays held after this fact and every later one; nothing holds its agent (no running step, no
earlier held start), so task `a` has no next move (`held_free_no_move`).

Restated with M2's blocker (Main's decision of 2026-12-19; G1On10082's `agent_held_cx`, 8b4a8ec1). The old statement,
`agent_held_moves`, ended `∀ reaches, Progressing reaches (factOf step agentHeld [] 300 [])` (M2 held of `a` with
nothing holding its agent); it is now false, and its last conjunct here is that statement's negation, kernel-checked on
the same fact. -/
theorem agent_held_cx :
    Contract agentHeld ∧ Ledger [] agentHeld ∧ Occupants agentHeld ∧ ¬ NoHolds agentHeld ∧
    agentHeld = { waitingAgent with tasks := waitingAgent.tasks.map fun t => { t with agentHeldByChildren := true } } ∧
    FactActs step 300 [] [] agentHeld [] [] ∧ factOf step agentHeld [] 300 [] [] = agentHeld ∧
    ∀ reaches, ¬ Progressing reaches (factOf step agentHeld [] 300 [] []) := by
  have hf : factOf step agentHeld [] 300 [] [] = agentHeld := by decide +kernel
  refine ⟨by contract_dec, by decide +kernel, by decide +kernel, by decide +kernel, rfl, ?_, hf, fun reaches => ?_⟩
  · simp only [FactActs, ActsOK, CloseOK]
    decide +kernel
  · rw [hf]
    refine not_progressing (by decide +kernel) (by decide +kernel)
      (held_free_no_move (by decide +kernel) (by decide +kernel) fun i hH hb => ?_)
    have hi : i = 0 := by have := hH.1; simp [agentHeld, waitingAgent] at this; omega
    subst hi
    rcases hb with ⟨a, ha⟩ | ⟨j, hj⟩
    · have h0 : agentHeld.runningAgents = [] := rfl
      have hm := ha.1
      rw [h0] at hm
      cases hm
    · exact absurd hj.1 (Nat.not_lt_zero j)

/-! ## (6) A held start held by children (R29) -/

/-- A held start of `implStart` held by children, of generation 4 (episode 2): stale in generation 3. -/
def staleHeld : AgentWaiter := { heldStart with generation := 4, since := 50, episode := 2, childrenHeld := true }

/-- (6): `waitingAgent` with `staleHeld` stored after its held start. -/
def staleChildren : State := { waitingAgent with agentWaiters := [heldStart, staleHeld] }

/-- (6)'s control: `staleChildren` with the stale held start not held by children. -/
def staleFree : State := { waitingAgent with agentWaiters := [heldStart, { staleHeld with childrenHeld := false }] }

/-- The re-admission of `s` into generation 4 that carries its run (`EngineWrite.readmitCarried`; Go's re-admission
enters `Generation + 1`, `admit/admit.go:2303`): each task where it stood, a wait for its agent ended and the start it
kept dropped (`CarryPlan`, `record/plan.go:1579-1583`); the issue roots its own tree; no run or told mark of
generation 3 (`s` holds no open run and no owe to carry). -/
def readmitted (s : State) : State :=
  { s with
    generation := 4, runs := [], told := [], tree := s.issue, agentWaiters := [],
    tasks := s.tasks.map fun t => { t with wait := if t.wait = WaitAgent then "" else t.wait } }

/-- The hand-off of task `a`'s start, which the re-admission leaves owed. -/
def handOff : Event := NewAwaitAgent 250 implStart

/-- The fact of (6): the re-admission into generation 4, then the hand-off; the close at 300. -/
def readmitFact (s : State) : List Act := [.write (readmitted s), .event handOff]

theorem readmit_free : EngineWrite staleFree (readmitted staleFree) (handOffs (readmitted staleFree)) [] :=
  EngineWrite.readmitCarried staleFree (readmitted staleFree) staleFree.openRuns (by decide +kernel)
    (by decide +kernel) (by decide +kernel) (by decide +kernel) (by decide +kernel) (by decide +kernel)
    (by decide +kernel) (by decide +kernel) (by decide +kernel)

theorem readmit_children :
    EngineWrite staleChildren (readmitted staleChildren) (handOffs (readmitted staleChildren)) [] :=
  EngineWrite.readmitCarried staleChildren (readmitted staleChildren) staleChildren.openRuns (by decide +kernel)
    (by decide +kernel) (by decide +kernel) (by decide +kernel) (by decide +kernel) (by decide +kernel)
    (by decide +kernel) (by decide +kernel) (by decide +kernel)

/-- (6)'s control: from `staleFree`, which keeps the invariant, the re-admission ends task `a`'s wait for its agent
and drops both held starts; the hand-off owes its start. Task `a` has M1. -/
theorem stale_free_control :
    Inv staleFree ∧ FactActs step 300 [] [] staleFree [] (readmitFact staleFree) ∧
    ∀ reaches, Progressing reaches (factOf step staleFree (readmitFact staleFree) 300 [] []) := by
  refine ⟨by inv_dec, ?_, fun reaches => ?_⟩
  · simp only [readmitFact, FactActs, ActsOK, CloseOK, true_and]
    exact ⟨handOffs (readmitted staleFree), [], readmit_free, by contract_dec,
      by decide +kernel, by decide +kernel, by decide +kernel⟩
  · exact progressing_one (by decide +kernel) (NextMove.owed (by decide +kernel) (by decide +kernel))

/-- (6) now moves: the same fact from `staleChildren` (which meets `Contract`, `Ledger []` and `Occupants` and fails
`NoHolds` in its part `∀ w ∈ s.agentWaiters, w.childrenHeld = false` alone), the re-admission written as the engine
writes it, leaves task `a` its owed start (M1): the re-admission ends the task's wait for its agent and drops every
held start, the one held by children with it, and the hand-off owes the start. The written state meets `NoHolds`. -/
theorem stale_children_moves :
    Contract staleChildren ∧ Ledger [] staleChildren ∧ Occupants staleChildren ∧ ¬ NoHolds staleChildren ∧
    EngineWrite staleChildren (readmitted staleChildren) (handOffs (readmitted staleChildren)) [] ∧
    NoHolds (readmitted staleChildren) ∧
    ∀ reaches, Progressing reaches (factOf step staleChildren (readmitFact staleChildren) 300 [] []) := by
  refine ⟨by contract_dec, by decide +kernel, by decide +kernel, by decide +kernel, readmit_children,
    by decide +kernel, fun reaches => ?_⟩
  exact progressing_one (by decide +kernel) (NextMove.owed (by decide +kernel) (by decide +kernel))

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
/-- info: 'Workflow.Progress.Holds.write_keeps_unheld' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms write_keeps_unheld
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
/-- info: 'Workflow.Progress.Holds.held_free_no_move' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms held_free_no_move
/-- info: 'Workflow.Progress.Holds.stale_free_control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms stale_free_control
/-- info: 'Workflow.Progress.Holds.stale_children_moves' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms stale_children_moves

end Holds
end Progress
end Workflow
