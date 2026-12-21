import Cores.ProgressLine.Workflow.ProgressRelease2

namespace ProgressLine
open _root_.Workflow

/-!
# The close's `AgentAvailable` leaves every held start blocked (`HeldBlocked`)

INFRA-6532, M2 (Main's decision of 2026-12-19: a held start whose agent is free is no move). Ported from G1On10082's
copy (`origin/infra-6532/g1-on-head` 67137161, `ProgressHeldBlocked.lean`); this copy's `Release.Kept` also keeps the
pull request. `agentAvailable_blocked`: where `Inv` holds, after `AgentAvailable` at the issue's generation
(`Step.lean:695-734`) every held start of a task that runs and waits for its agent has a blocker (`Blocked`): an
occupant of the running steps (`OccupantHolds`) or an earlier held start (`EarlierHolds`) holds its agent.

The proof reads the two loops as iterations (`ProgressRelease2.lean`: `agentAvailable_iter`, `moot_result`,
`startStep`). The first keeps the held starts of no episode or valid, and changes nothing else but `lastEffect`. The
second keeps `BInv`: each held start it has passed (index below its counter), of the generation, the core's, valid and
of a running task, has a blocker in the current state (`Covered`).

- **A skip** (`bInv_skip`): the held start it skips, where `Covered`'s hypotheses hold, was skipped because
  `agentWaitReady` is false; under `NoHolds` neither it nor its task is held by children, so an occupant or an earlier
  held start holds its agent (`blocked_of_unready`).
- **A release** (`bInv_release`, `releaseFree_spec`; the hold branch is false, `heldHold_eq`) removes only the held start
  at the counter, sets only the released task (waiting for nothing after), and at most puts the released task's
  occupant, which had none (`Occupants`, kept as `BInv.occ`), so every occupant stays. A held start passed before that
  is still valid waits on a task the release did not touch; no occupant names that task, so the agent it waits for is
  unchanged (`heldIdentity_eq`). An earlier held start that blocked it stays valid unless its task is the one released.
  That case cannot happen (`not_ready_of_twin`): two valid held starts of one task record the same agent (`WantsWait`),
  and the release reads the earlier one by the names it recorded, so an earlier one whose names match some agent holds
  the agent of the later one, and the later one is not ready.

At the second loop's end the counter is the list's length, so every held start is passed (`heldBlocked_of_bInv`).
-/

namespace Workflow
namespace Progress
namespace HeldBlockedProof

open Release Close

set_option linter.unusedSimpArgs false

/-- What the proof reads of `Inv`. -/
structure Base (x : State) : Prop where
  nodup : (x.tasks.map (·.id)).Nodup
  known : x.runningAgentsKnown = true
  beneath : x.beneath = []
  resting : x.resting = []
  children : x.openChildren = []
  unheld : ∀ u ∈ x.tasks, u.agentHeldByChildren = false

theorem base_of_inv {x : State} (hI : Inv x) : Base x := by sorry

/-- The held start at index `m` of `s`, where it is of the generation, the core's, valid, and its task runs, has a
blocker. -/
def Covered (s : State) (m : Nat) : Prop :=
  (s.agentWaiters.getD m default).generation = s.generation →
  (s.agentWaiters.getD m default).episode ≠ 0 →
  invalidAgentWait s (s.agentWaiters.getD m default) = "" →
  (s.tasks.getD (taskIndex s.tasks (s.agentWaiters.getD m default).task).1 default).state = TaskRunning →
  Blocked s m

/-- What the second pass keeps after `k` of its `N` passes. -/
structure BInv (x : State) (N k : Nat) (b : Stepping × Nat) : Prop where
  count : b.2 + N = b.1.s.agentWaiters.length + k
  kept : Release.Kept x b.1.s
  ids : b.1.s.tasks.map (·.id) = x.tasks.map (·.id)
  tasks : ∀ j, b.1.s.tasks.getD j default = x.tasks.getD j default ∨ (b.1.s.tasks.getD j default).wait = ""
  occ : ∀ a ∈ b.1.s.runningAgents,
    ∀ j < b.1.s.tasks.length, (b.1.s.tasks.getD j default).id = a.task → (b.1.s.tasks.getD j default).wait ≠ WaitAgent
  free : ∀ w ∈ b.1.s.agentWaiters, w.childrenHeld = false ∧ w.episode ≠ 0
  covered : ∀ m < b.2, Covered b.1.s m

/-! ## Lists -/

theorem getD_mem {α : Type} [Inhabited α] {l : List α} {i : Nat} (h : i < l.length) : l.getD i default ∈ l := by sorry

theorem mem_take_index {α : Type} [Inhabited α] {l : List α} {c : Nat} {e : α} (h : e ∈ l.take c) :
    ∃ j, j < c ∧ j < l.length ∧ l.getD j default = e := by sorry

theorem getD_mem_take {α : Type} [Inhabited α] {l : List α} {c j : Nat} (hj : j < c) (hjl : j < l.length) :
    l.getD j default ∈ l.take c := by sorry

theorem getD_remove_lt {α : Type} [Inhabited α] {l : List α} {c m : Nat} (hm : m < c) (hc : c ≤ l.length) :
    (l.take c ++ l.drop (c + 1)).getD m default = l.getD m default := by sorry

/-! ## The agent a held start waits for -/

theorem waitAgentOf_held {s : State} {c : Nat}
    (hf : (taskIndex s.tasks (s.agentWaiters.getD c default).task).2 = true) :
    WaitAgentOf s (s.agentWaiters.getD c default) = heldIdentity s c := by sorry

theorem heldIdentity_eq {s s' : State} {m : Nat}
    (hw : s'.agentWaiters.getD m default = s.agentWaiters.getD m default)
    (hids : s'.tasks.map (·.id) = s.tasks.map (·.id))
    (ht : s'.tasks.getD (taskIndex s.tasks (s.agentWaiters.getD m default).task).1 default =
      s.tasks.getD (taskIndex s.tasks (s.agentWaiters.getD m default).task).1 default)
    (hn : ∀ a ∈ s.runningAgents,
      a.task ≠ (s.tasks.getD (taskIndex s.tasks (s.agentWaiters.getD m default).task).1 default).id)
    (hn' : ∀ a ∈ s'.runningAgents,
      a.task ≠ (s.tasks.getD (taskIndex s.tasks (s.agentWaiters.getD m default).task).1 default).id) :
    heldIdentity s' m = heldIdentity s m := by sorry

/-- A valid held start of a task no occupant names waits for the agent another valid held start of that task
recorded. -/
theorem waitAgentOf_valid {s : State} {w u : AgentWaiter} (hv : invalidAgentWait s w = "")
    (hu : invalidAgentWait s u = "") (hepu : u.episode ≠ 0)
    (hidx : (taskIndex s.tasks u.task).1 = (taskIndex s.tasks w.task).1)
    (hn : ∀ a ∈ s.runningAgents, a.task ≠ (s.tasks.getD (taskIndex s.tasks w.task).1 default).id) :
    WaitAgentOf s w = ⟨u.agent, u.claimAgent⟩ := by sorry

theorem sameAgent_self_of_match {Y X : AgentIdentity} (h : agentsMatch Y X = true) : SameAgent X X := by sorry

/-- A held start that may not start has a blocker: `agentWaitReady`'s false is an occupant or an earlier held start
that holds its agent, where its task is found, runs and is not held by its children, and it is not held by
children. -/
theorem blocked_of_unready {s : State} {c : Nat} (hk : s.runningAgentsKnown = true)
    (hch : (s.agentWaiters.getD c default).childrenHeld = false)
    (hf : (taskIndex s.tasks (s.agentWaiters.getD c default).task).2 = true)
    (hrun : (s.tasks.getD (taskIndex s.tasks (s.agentWaiters.getD c default).task).1 default).state = TaskRunning)
    (hu : (s.tasks.getD (taskIndex s.tasks (s.agentWaiters.getD c default).task).1 default).agentHeldByChildren =
      false)
    (hre : agentWaitReady s c = false) : Blocked s c := by sorry

/-- Two valid held starts of one task: where the earlier records an agent some identity matches, the later may not
start, for the earlier holds the agent it waits for. -/
theorem not_ready_of_twin {s : State} {c j : Nat} (hjc : j < c) (hjl : j < s.agentWaiters.length)
    (hv : invalidAgentWait s (s.agentWaiters.getD c default) = "")
    (hvu : invalidAgentWait s (s.agentWaiters.getD j default) = "")
    (hepu : (s.agentWaiters.getD j default).episode ≠ 0)
    (hidx : (taskIndex s.tasks (s.agentWaiters.getD j default).task).1 =
      (taskIndex s.tasks (s.agentWaiters.getD c default).task).1)
    (hn : ∀ a ∈ s.runningAgents,
      a.task ≠ (s.tasks.getD (taskIndex s.tasks (s.agentWaiters.getD c default).task).1 default).id)
    (hg : (s.agentWaiters.getD j default).generation = s.generation)
    (hch : (s.agentWaiters.getD j default).childrenHeld = false)
    (hrun : (s.tasks.getD (taskIndex s.tasks (s.agentWaiters.getD j default).task).1 default).state = TaskRunning)
    (hheld : (s.tasks.getD (taskIndex s.tasks (s.agentWaiters.getD j default).task).1 default).agentHeldByChildren =
      false)
    {Y : AgentIdentity}
    (hm : agentsMatch Y ⟨(s.agentWaiters.getD j default).agent, (s.agentWaiters.getD j default).claimAgent⟩ = true) :
    agentWaitReady s c = false := by sorry

/-! ## The second pass -/

section Pass

variable {x : State} {N k : Nat} {b : Stepping × Nat}

theorem BInv.lt (h : BInv x N k b) (hk : k < N) : b.2 < b.1.s.agentWaiters.length := by sorry

theorem BInv.unheld (hB : Base x) (h : BInv x N k b) {j : Nat} (hj : j < b.1.s.tasks.length)
    (hw : (b.1.s.tasks.getD j default).wait = WaitAgent) : (b.1.s.tasks.getD j default).agentHeldByChildren = false := by sorry

/-- A pass that skips its held start, which has a blocker where the second pass reads it. -/
theorem bInv_skip (h : BInv x N k b) (hc : Covered b.1.s b.2) : BInv x N (k + 1) (b.1, b.2 + 1) := by sorry

/-- A pass that releases its held start: every blocker of an earlier held start stays one. -/
theorem bInv_release (hB : Base x) (h : BInv x N k b) (hk : k < N)
    (hv : invalidAgentWait b.1.s (heldW b.1 b.2) = "") (hre : agentWaitReady b.1.s b.2 = true) :
    BInv x N (k + 1) (releaseFree b.1 b.2, b.2) := by sorry

/-- Each pass of the second loop keeps the invariant. -/
theorem bInv_step (hB : Base x) (h : BInv x N k b) (hk : k < N) :
    BInv x N (k + 1) (startStep x.generation b) := by sorry

theorem bInv_iter (hB : Base x) {b0 : Stepping × Nat} (h0 : BInv x N 0 b0) :
    ∀ k, k ≤ N → BInv x N k (iter (startStep x.generation) k b0)
  := by sorry

/-- The second pass starts from what the first left. -/
theorem bInv_zero (hI : Inv x) (b : Stepping × Nat)
    (hb : ∃ e, b.1.s = { x with agentWaiters := x.agentWaiters.filter (keepW x), lastEffect := e }) (h2 : b.2 = 0) :
    BInv x b.1.s.agentWaiters.length 0 b := by sorry

/-- At the second pass's end every held start is covered. -/
theorem heldBlocked_of_bInv (hB : Base x) (h : BInv x N N b) : HeldBlocked b.1.s := by sorry

end Pass

end HeldBlockedProof

open HeldBlockedProof Release in
theorem agentAvailable_blocked (x : State) (at_ : Core.Time) (hI : Inv x) :
    HeldBlocked (agentAvailable x at_ x.generation none).1 := by sorry

end Progress
end Workflow

end ProgressLine
