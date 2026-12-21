import Cores.ProgressLine.Workflow.ProgressCloseAvail
import Cores.ProgressLine.Workflow.Progress
import Cores.ProgressLine.Workflow.Proofs
import Cores.ProgressLine.Workflow.AgentWaitRules
import Cores.ProgressLine.Workflow.C5Frames

namespace ProgressLine
open _root_.Workflow

/-!
# The release of a held start (M2): what `AgentAvailable` does with a start nothing blocks

INFRA-6532. `held_releases` is M2's release lemma (`ProgressRelease.lean` lists every release lemma): where `t` waits
for its agent on its held start `i` and nothing blocks it (no `OccupantHolds`, no `EarlierHolds`), the close's
`AgentAvailable` at the issue's generation (`Step.lean:695-734`) releases it. `held_moves` reads the result as a next
move (M1 or M7) or a finished task.

The proof reads `agentAvailable`'s two loops as iterations (`forIn_iter`, `agentAvailable_iter`): the first keeps
exactly the held starts of no episode or valid (`moot_result`), so `t`'s stays, at place `i1 s i` of those kept
(`Setup.L1_split`); the second (`startStep`) either skips a held start or releases it (`releaseFree_spec`: the task at
its index released, its start owed or its merge taken or in the issue's base, at most its occupant put, the held start
withdrawn, the fields it reads kept). `SInv` is what the second loop keeps: before `t`'s turn, `t` unreleased and no
occupant of another task, not held for its children, holding its agent (`Unblocked`): an earlier release records its
occupant under the agents its held start recorded, which no earlier held start shares with `t` (no `EarlierHolds`); no
occupant names a task that waits for its agent (`Occupants`), so no release reads another occupant's claim agent; at
`t`'s turn its held start is valid and may start (`sinv_ready`), so it is released; once released (`Final`) it stays
so. `HeldOccupantCx` is the state that breaks the release where `Occupants` skips occupants held for their children
(as it did before LEGION's decision 11): it is now outside `Inv`.
-/

namespace Workflow
namespace Progress
namespace Release

open Close

set_option linter.unusedSimpArgs false

/-! ## A loop that never stops early is an iteration -/

/-- `G` applied `n` times, the first application innermost. -/
def iter {β : Type} (G : β → β) : Nat → β → β
  | 0, b => b
  | n + 1, b => iter G n (G b)

theorem iter_add {β : Type} (G : β → β) : ∀ (m n : Nat) (b : β), iter G (m + n) b = iter G n (iter G m b)
  := by sorry

theorem iter_succ' {β : Type} (G : β → β) (n : Nat) (b : β) : iter G (n + 1) b = G (iter G n b) := by sorry

theorem forIn_iter {α β : Type} (l : List α) (b : β) (G : β → β) (f : α → β → Id (ForInStep β))
    (hf : ∀ a b, f a b = ForInStep.yield (G b)) : forIn (m := Id) l b f = iter G l.length b := by sorry

/-! ## The first pass: the stale held starts withdrawn (`Step.lean:699-708`) -/

/-- One pass of the first loop. -/
def mootStep (b : Stepping × Nat) : Stepping × Nat :=
  if ((b.1.s.agentWaiters.getD b.2 default).episode != 0) = true then
    if (invalidAgentWait b.1.s (b.1.s.agentWaiters.getD b.2 default) != "") = true then
      (mootAgentWait b.1 b.2 (invalidAgentWait b.1.s (b.1.s.agentWaiters.getD b.2 default)), b.2)
    else (b.1, b.2 + 1)
  else (b.1, b.2 + 1)

/-- A held start the first pass keeps: of no episode, or valid. -/
def keepW (s : State) (w : AgentWaiter) : Bool := !(w.episode != 0 && invalidAgentWait s w != "")

theorem invalidAgentWait_congr {a b : State} (hg : b.generation = a.generation) (ht : b.tasks = a.tasks)
    (ho : b.ownArchitect = a.ownArchitect) (w : AgentWaiter) : invalidAgentWait b w = invalidAgentWait a w := by sorry

theorem getD_append_length {α : Type} [Inhabited α] (A D : List α) (x : α) :
    (A ++ x :: D).getD A.length default = x := by sorry

theorem remove_append_length {α : Type} (A D : List α) (x : α) :
    (A ++ x :: D).take A.length ++ (A ++ x :: D).drop (A.length + 1) = A ++ D := by sorry

/-- What the first pass has done after `k` passes: the held starts it kept of the first `k`, then the rest; nothing
else of the state but the counter. -/
def MootInv (s : State) (k : Nat) (b : Stepping × Nat) : Prop :=
  (∃ e, b.1.s = { s with agentWaiters := (s.agentWaiters.take k).filter (keepW s) ++ s.agentWaiters.drop k,
                         lastEffect := e }) ∧
    b.2 = ((s.agentWaiters.take k).filter (keepW s)).length

theorem mootInv_step {s : State} {k : Nat} {b : Stepping × Nat} (h : MootInv s k b) (hk : k < s.agentWaiters.length) :
    MootInv s (k + 1) (mootStep b) := by sorry

theorem mootInv_iter {s : State} {b0 : Stepping × Nat} (h0 : MootInv s 0 b0) :
    ∀ k, k ≤ s.agentWaiters.length → MootInv s k (iter mootStep k b0)
  := by sorry

/-- After the first pass the held starts are those it keeps, and nothing else of the state but the counter changed. -/
theorem moot_result (s : State) (b0 : Stepping × Nat) (h0 : b0.1.s = s) (h1 : b0.2 = 0) :
    ∃ e, (iter mootStep s.agentWaiters.length b0).1.s =
      { s with agentWaiters := s.agentWaiters.filter (keepW s), lastEffect := e } := by sorry

/-! ## The second pass: the release of each held start that may start (`Step.lean:709-733`)

A release is `ProgressCloseAvail`'s `Close.released`, `Close.heldHold`, `Close.releaseHeld` and `Close.releaseFree`
(the held start `Close.heldW`, its task `Close.heldT` at `Close.heldIdx`). -/

/-- One pass of the second loop, with no work point (`AgentAvailable`). -/
def startStep (g : Int64) (b : Stepping × Nat) : Stepping × Nat :=
  if ((b.1.s.agentWaiters.getD b.2 default).episode == 0 || (b.1.s.agentWaiters.getD b.2 default).generation != g ||
      invalidAgentWait b.1.s (b.1.s.agentWaiters.getD b.2 default) != "" ||
      (none : Option WorkPoint).any (fun p => p.episode != (b.1.s.agentWaiters.getD b.2 default).episode ||
        p.subject != agentWaitSubject b.1.s.issue (b.1.s.agentWaiters.getD b.2 default)) ||
      !agentWaitReady b.1.s b.2) = true then (b.1, b.2 + 1)
  else if (heldHold b.1 b.2).1 = true then (releaseHeld b.1 b.2, b.2)
  else (releaseFree b.1 b.2, b.2)

theorem ite_yield_moot {β : Type} {c d : Prop} [Decidable c] [Decidable d] (x y z : β) :
    (if c then (if d then ForInStep.yield x else ForInStep.yield y) else ForInStep.yield z : Id (ForInStep β)) =
      ForInStep.yield (if c then (if d then x else y) else z) := by sorry

theorem ite_yield2 {β : Type} {c d : Prop} [Decidable c] [Decidable d] (x y z : β) :
    (if c then ForInStep.yield x else if d then ForInStep.yield y else ForInStep.yield z : Id (ForInStep β)) =
      ForInStep.yield (if c then x else if d then y else z) := by sorry

/-- `AgentAvailable` at the issue's generation, where the tree does not linger, is the first pass's iteration and then
the second's over the held starts the first kept. -/
theorem agentAvailable_iter (s : State) (at_ : Core.Time) (hl : s.lingers = false) :
    (agentAvailable s at_ s.generation none).1 =
      (iter (startStep s.generation)
        (iter mootStep s.agentWaiters.length ({ s, effects := [], «at» := at_ }, 0)).1.s.agentWaiters.length
        ((iter mootStep s.agentWaiters.length ({ s, effects := [], «at» := at_ }, 0)).1, 0)).1.s := by sorry

/-! ## What one release writes -/

/-- Where no tree hold stands, the hold of a release holds nothing: the stepping is the release's first writes, the
released task's told holds maybe reset. -/
theorem heldHold_eq {st : Stepping} {i : Nat} (hb : st.s.beneath = []) (hr : st.s.resting = [])
    (hc : st.s.openChildren = []) (hf : (taskIndex st.s.tasks (heldW st i).task).2 = true) :
    (heldHold st i).1 = false ∧ ∃ r, (heldHold st i).2 =
      { released st i with s.tasks := st.s.tasks.set (heldIdx st i) { heldT st i with wait := "", retroHeldTold := r } } := by sorry

/-- The fields of the state the second pass reads and no release writes. -/
structure Kept (a b : State) : Prop where
  generation : b.generation = a.generation
  architect : b.ownArchitect = a.ownArchitect
  known : b.runningAgentsKnown = a.runningAgentsKnown
  beneath : b.beneath = a.beneath
  resting : b.resting = a.resting
  children : b.openChildren = a.openChildren
  pr : b.pullRequest = a.pullRequest

theorem Kept.refl (a : State) : Kept a a := by sorry

theorem Kept.trans {a b c : State} (h1 : Kept a b) (h2 : Kept b c) : Kept a c := by sorry

/-- The occupant `rememberRunningAgent` records for the task `y` it starts at `step` on `claim`. -/
def occOf (s : State) (y : Task) (step : LineStep) (claim : String) : AgentOccupant :=
  { task := y.id, place := y.«at», agent := (startIdentity s y step claim).planned,
    claimAgent := (startIdentity s y step claim).claim, childrenHeld := false }

theorem startIdentity_congr {a b : State} {t u : Task} (step : LineStep) (claim : String)
    (hk : b.runningAgentsKnown = a.runningAgentsKnown) (hr : b.runningAgents = a.runningAgents) (hid : u.id = t.id)
    (hat : u.«at» = t.«at») : startIdentity b u step claim = startIdentity a t step claim := by sorry

theorem occOf_congr {a b : State} {t u : Task} (step : LineStep) (claim : String)
    (hk : b.runningAgentsKnown = a.runningAgentsKnown) (hr : b.runningAgents = a.runningAgents) (hid : u.id = t.id)
    (hat : u.«at» = t.«at») : occOf b u step claim = occOf a t step claim := by sorry

theorem ite_emit_s (c : Prop) [Decidable c] (X : Stepping) (e : Effect) :
    (if c then (emit X e).2 else X).s = { X.s with lastEffect := (if c then (emit X e).2 else X).s.lastEffect } := by sorry

theorem startedAgents_cases (s : State) (t : Task) (step : LineStep) (claim : String) :
    startedAgents s t step claim = s.runningAgents ∨
      startedAgents s t step claim = put s.runningAgents (occOf s t step claim) fun a b => compare a.task b.task := by sorry

theorem tellEnded_default (st : Stepping) : tellEnded st default = st := by sorry

/-- **What an entry from a held start writes** (`enterReady` with `fromAgent`, its tell empty): none of the fields the
pass reads, nor the held starts; the owed starts of other tasks kept; at most the task's occupant put in the running
steps; and the task verifying where its merge is taken, or the tasks as they were, with its merge already in the
issue's base or its start owed. The merge cases cover arbitrary inputs; a production merge start is not parked for a
busy agent. -/
theorem enterReady_agent_spec (H : Stepping) (Y : Task) (step : LineStep) (claim reason : String) (mb : Bool)
    (c : Handoff) (failed : FailedInput) {k : Nat} (hti : taskIndex H.s.tasks Y.id = (k, true)) :
    Kept H.s (enterReady H Y step claim mb c reason default true failed).s ∧
      (enterReady H Y step claim mb c reason default true failed).s.agentWaiters = H.s.agentWaiters ∧
      (∀ o ∈ H.s.owed, o.task ≠ Y.id → o ∈ (enterReady H Y step claim mb c reason default true failed).s.owed) ∧
      ((enterReady H Y step claim mb c reason default true failed).s.runningAgents = H.s.runningAgents ∨
        (enterReady H Y step claim mb c reason default true failed).s.runningAgents =
          put H.s.runningAgents (occOf H.s Y step claim) fun a b => compare a.task b.task) ∧
      (((enterReady H Y step claim mb c reason default true failed).s.tasks =
          H.s.tasks.set k { Y with state := TaskVerifying } ∧ step.phase = Merging) ∨
       ((enterReady H Y step claim mb c reason default true failed).s.tasks = H.s.tasks ∧ step.phase = Merging ∧
          Y.pullState = PullRequestMerged ∧ Y.pullMergedIntoIssueBase = true) ∨
       ((enterReady H Y step claim mb c reason default true failed).s.tasks = H.s.tasks ∧
          ∃ o ∈ (enterReady H Y step claim mb c reason default true failed).s.owed, o.task = Y.id ∧
            o.place = Y.«at»)) := by sorry

/-- **What a release writes** where no tree hold stands: the held start withdrawn; the task written at its index,
released from its wait for its agent, and verifying where its merge is taken; the owed starts of other tasks kept, and
the released task's start owed, unless its merge is taken or already in the issue's base; at most its occupant put in
the running steps; and none of the fields the pass reads. Its merge cases describe synthetic held starts. -/
theorem releaseFree_spec {st : Stepping} {i : Nat} (hb : st.s.beneath = []) (hr : st.s.resting = [])
    (hc : st.s.openChildren = []) (hf : (taskIndex st.s.tasks (heldW st i).task).2 = true) :
    ∃ r, Kept st.s (releaseFree st i).s ∧
      (releaseFree st i).s.agentWaiters = st.s.agentWaiters.take i ++ st.s.agentWaiters.drop (i + 1) ∧
      (∀ o ∈ st.s.owed, o.task ≠ (heldT st i).id → o ∈ (releaseFree st i).s.owed) ∧
      ((releaseFree st i).s.runningAgents = st.s.runningAgents ∨
        (releaseFree st i).s.runningAgents = put st.s.runningAgents
          (occOf st.s (heldT st i) (stepAt (heldT st i) (heldT st i).«at»).1 (heldW st i).claim)
          fun a b => compare a.task b.task) ∧
      (((releaseFree st i).s.tasks =
          st.s.tasks.set (heldIdx st i) { heldT st i with wait := "", retroHeldTold := r, state := TaskVerifying } ∧
          (stepAt (heldT st i) (heldT st i).«at»).1.phase = Merging) ∨
       ((releaseFree st i).s.tasks = st.s.tasks.set (heldIdx st i) { heldT st i with wait := "", retroHeldTold := r } ∧
          (stepAt (heldT st i) (heldT st i).«at»).1.phase = Merging ∧
          (heldT st i).pullState = PullRequestMerged ∧ (heldT st i).pullMergedIntoIssueBase = true) ∨
       ((releaseFree st i).s.tasks = st.s.tasks.set (heldIdx st i) { heldT st i with wait := "", retroHeldTold := r } ∧
          ∃ o ∈ (releaseFree st i).s.owed, o.task = (heldT st i).id ∧ o.place = (heldT st i).«at»)) := by sorry

/-! ## Reading a held start -/

/-- A valid held start (`invalidAgentWait`'s rule, `AgentWaitRules.staleWait`): of the generation, its task found by
its id, waiting for its agent at the wait's place, its step there the wait's (`WantsWait`). -/
theorem valid_wait {s : State} {w : AgentWaiter} (h : invalidAgentWait s w = "") :
    w.generation = s.generation ∧ (taskIndex s.tasks w.task).2 = true ∧
      KeepsWaitAt (s.tasks.getD (taskIndex s.tasks w.task).1 default) w.place ∧
      WantsWait s (s.tasks.getD (taskIndex s.tasks w.task).1 default) w := by sorry

/-- A held start's validity reads, of the state, its generation, the owner's architect, the tasks' ids and the task of
its id. -/
theorem invalidAgentWait_task {a b : State} (hg : b.generation = a.generation) (ho : b.ownArchitect = a.ownArchitect)
    (hids : b.tasks.map (·.id) = a.tasks.map (·.id)) (w : AgentWaiter)
    (ht : b.tasks.getD (taskIndex a.tasks w.task).1 default = a.tasks.getD (taskIndex a.tasks w.task).1 default) :
    invalidAgentWait b w = invalidAgentWait a w := by sorry

/-- With distinct ids, the task at an index with a task's id is that task. -/
theorem getD_eq_of_id {l : List Task} (hN : (l.map (·.id)).Nodup) {j : Nat} (hj : j < l.length) {u : Task}
    (hu : u ∈ l) (hid : (l.getD j default).id = u.id) : l.getD j default = u := by sorry

/-- With distinct ids, two indices of tasks of one id are one. -/
theorem index_eq_of_id {l : List Task} (hN : (l.map (·.id)).Nodup) {j m : Nat} (hj : j < l.length)
    (hm : m < l.length) (hid : (l.getD j default).id = (l.getD m default).id) : j = m := by sorry

/-- Where no occupant names the task, a start of it runs under the agents its line gives the step. -/
theorem startIdentity_none {s : State} {t : Task} (h : ∀ a ∈ s.runningAgents, a.task ≠ t.id) (step : LineStep)
    (claim : String) : startIdentity s t step claim = agentOfStep step claim := by sorry

theorem mem_take_succ {α : Type} {l : List α} {k : Nat} {a : α} (h : a ∈ l.take k) : a ∈ l.take (k + 1) := by sorry

theorem mem_put_cases {α : Type} [Inhabited α] {l : List α} {v y : α} {cmp : α → α → Ordering}
    (h : y ∈ put l v cmp) : y ∈ l ∨ y = v := by sorry

/-! ## The second pass, read from the held start `i` of `t` -/

/-- What the release lemma reads of the state (`Inv` and the case's hypotheses). -/
structure Setup (s : State) (t : Task) (i : Nat) : Prop where
  nodup : (s.tasks.map (·.id)).Nodup
  known : s.runningAgentsKnown = true
  lingers : s.lingers = false
  beneath : s.beneath = []
  resting : s.resting = []
  children : s.openChildren = []
  unheld : ∀ u ∈ s.tasks, u.agentHeldByChildren = false
  waitersFree : ∀ w ∈ s.agentWaiters, w.childrenHeld = false
  mem : t ∈ s.tasks
  running : t.state = TaskRunning
  held : HeldStart s t i
  noOcc : ∀ a, ¬ OccupantHolds s i a
  noEarlier : ∀ j, ¬ EarlierHolds s i j
  occTasks : ∀ a ∈ s.runningAgents,
    ∃ u ∈ s.tasks, u.id = a.task ∧ (Idle u ∨ u.state = TaskRunning ∧ u.wait = WaitJoin)

/-- The index of `t`'s id. -/
abbrev kt (s : State) (t : Task) : Nat := (taskIndex s.tasks t.id).1

/-- The held starts the first pass keeps. -/
def L1 (s : State) : List AgentWaiter := s.agentWaiters.filter (keepW s)

/-- The place of the held start `i` among those the first pass keeps. -/
def i1 (s : State) (i : Nat) : Nat := ((s.agentWaiters.take i).filter (keepW s)).length

/-- `t` released: running and waiting for nothing with its start owed or its merge in the issue's base, or verifying
at its merge. The merge alternatives cover synthetic held starts. -/
def Final (s : State) (t : Task) (b : State) : Prop :=
  ∃ r, (b.tasks.getD (kt s t) default = { t with wait := "", retroHeldTold := r, state := TaskVerifying } ∧
        phaseAt t = Merging) ∨
       (b.tasks.getD (kt s t) default = { t with wait := "", retroHeldTold := r } ∧
        ((∃ o ∈ b.owed, o.task = t.id ∧ o.place = t.«at») ∨
         phaseAt t = Merging ∧ t.pullState = PullRequestMerged ∧ t.pullMergedIntoIssueBase = true))

/-- No running step of another task, not held for its children, holds the agent the held start `i` waits for (an
occupant held for its children holds no agent: `agentRunning`, `Step.lean:39-45`). -/
def Unblocked (s : State) (t : Task) (i : Nat) (b : State) : Prop :=
  ∀ a ∈ b.runningAgents, a.task ≠ t.id → a.childrenHeld = false →
    agentsMatch (heldIdentity s i) ⟨a.agent, a.claimAgent⟩ = false

/-- What the second pass keeps after `k` passes. -/
structure SInv (s : State) (t : Task) (i k : Nat) (b : Stepping × Nat) : Prop where
  waiters : ∃ A, b.1.s.agentWaiters = A ++ (L1 s).drop k ∧ b.2 = A.length ∧ ∀ a ∈ A, a ∈ (L1 s).take k
  kept : Kept s b.1.s
  ids : b.1.s.tasks.map (·.id) = s.tasks.map (·.id)
  tasks : ∀ j, b.1.s.tasks.getD j default = s.tasks.getD j default ∨ (b.1.s.tasks.getD j default).wait = ""
  occ : ∀ a ∈ b.1.s.runningAgents,
    ∀ j < b.1.s.tasks.length, (b.1.s.tasks.getD j default).id = a.task → (b.1.s.tasks.getD j default).wait ≠ WaitAgent
  status : (k ≤ i1 s i ∧ b.1.s.tasks.getD (kt s t) default = t ∧ Unblocked s t i b.1.s) ∨ Final s t b.1.s

theorem Setup.found {s : State} {t : Task} {i : Nat} (hS : Setup s t i) :
    taskIndex s.tasks t.id = (kt s t, true) ∧ kt s t < s.tasks.length ∧ s.tasks.getD (kt s t) default = t := by sorry

theorem Setup.wait {s : State} {t : Task} {i : Nat} (hS : Setup s t i) :
    (s.agentWaiters.getD i default).task = t.id ∧ t.wait = WaitAgent ∧ t.«at» = (s.agentWaiters.getD i default).place ∧
      WantsWait s t (s.agentWaiters.getD i default) := by sorry

theorem Setup.keep {s : State} {t : Task} {i : Nat} (hS : Setup s t i) : keepW s (s.agentWaiters.getD i default) = true := by sorry

/-- The held starts the first pass keeps: those before the held start `i`, it, and those after. -/
theorem Setup.L1_split {s : State} {t : Task} {i : Nat} (hS : Setup s t i) :
    L1 s = (s.agentWaiters.take i).filter (keepW s) ++
      s.agentWaiters.getD i default :: (s.agentWaiters.drop (i + 1)).filter (keepW s) := by sorry

theorem Setup.i1_lt {s : State} {t : Task} {i : Nat} (hS : Setup s t i) : i1 s i < (L1 s).length := by sorry

theorem Setup.L1_at {s : State} {t : Task} {i : Nat} (hS : Setup s t i) :
    (L1 s)[i1 s i]'hS.i1_lt = s.agentWaiters.getD i default := by sorry

/-- A held start the first pass kept before the held start `i` is one of the state's before it. -/
theorem Setup.earlier {s : State} {t : Task} {i : Nat} (hS : Setup s t i) {k : Nat} (hk : k ≤ i1 s i)
    {a : AgentWaiter} (ha : a ∈ (L1 s).take k) : ∃ j, j < i ∧ s.agentWaiters.getD j default = a := by sorry

/-- The second pass starts from what the first left. -/
theorem sinv_zero {s : State} {t : Task} {i : Nat} (hS : Setup s t i) (b : Stepping × Nat)
    (hb : ∃ e, b.1.s = { s with agentWaiters := L1 s, lastEffect := e }) (h2 : b.2 = 0) : SInv s t i 0 b := by sorry

/-- No occupant of the state names `t`: an occupant's task waits for nothing or for a join. -/
theorem Setup.no_occupant {s : State} {t : Task} {i : Nat} (hS : Setup s t i) : ∀ a ∈ s.runningAgents, a.task ≠ t.id := by sorry

/-- Unreleased at its turn, the agent the held start `i` waits for, read in the pass's state, is `heldIdentity s i`. -/
theorem waitAgentOf_eq {s : State} {t : Task} {i : Nat} (hS : Setup s t i) {b : State}
    (hids : b.tasks.map (·.id) = s.tasks.map (·.id)) (ht : b.tasks.getD (kt s t) default = t)
    (hocc : ∀ a ∈ b.runningAgents,
      ∀ j < b.tasks.length, (b.tasks.getD j default).id = a.task → (b.tasks.getD j default).wait ≠ WaitAgent) :
    WaitAgentOf b (s.agentWaiters.getD i default) = heldIdentity s i := by sorry

theorem SInv.getD {s : State} {t : Task} {i k : Nat} {b : Stepping × Nat} (h : SInv s t i k b)
    (hk : k < (L1 s).length) : b.1.s.agentWaiters.getD b.2 default = (L1 s)[k] := by sorry

/-- A pass that skips its held start keeps the invariant, where the held start `i` unreleased is not the one it
skips. -/
theorem sinv_skip {s : State} {t : Task} {i k : Nat} {b : Stepping × Nat} (h : SInv s t i k b)
    (hk : k < (L1 s).length)
    (hne : (k ≤ i1 s i ∧ b.1.s.tasks.getD (kt s t) default = t ∧ Unblocked s t i b.1.s) → k < i1 s i) :
    SInv s t i (k + 1) (b.1, b.2 + 1) := by sorry

/-- A pass that releases its held start keeps the invariant: the held start `i`, unreleased, is released at its turn
or by another held start of its task; no other release puts an occupant of the agent it waits for. -/
theorem sinv_release {s : State} {t : Task} {i k : Nat} {b : Stepping × Nat} (hS : Setup s t i)
    (h : SInv s t i k b) (hk : k < (L1 s).length)
    (hg : (heldW b.1 b.2).generation = s.generation) (hep : (heldW b.1 b.2).episode ≠ 0)
    (hv : invalidAgentWait b.1.s (heldW b.1 b.2) = "") (hre : agentWaitReady b.1.s b.2 = true) :
    SInv s t i (k + 1) (releaseFree b.1 b.2, b.2) := by sorry

/-- At its turn, unreleased, the held start `i` is valid and may start. -/
theorem sinv_ready {s : State} {t : Task} {i : Nat} {b : Stepping × Nat} (hS : Setup s t i)
    (h : SInv s t i (i1 s i) b) (hkt : b.1.s.tasks.getD (kt s t) default = t) (hU : Unblocked s t i b.1.s) :
    heldW b.1 b.2 = s.agentWaiters.getD i default ∧ invalidAgentWait b.1.s (heldW b.1 b.2) = "" ∧
      agentWaitReady b.1.s b.2 = true := by sorry

/-- Each pass of the second loop keeps the invariant. -/
theorem sinv_step {s : State} {t : Task} {i k : Nat} {b : Stepping × Nat} (hS : Setup s t i) (h : SInv s t i k b)
    (hk : k < (L1 s).length) : SInv s t i (k + 1) (startStep s.generation b) := by sorry

theorem sinv_iter {s : State} {t : Task} {i : Nat} (hS : Setup s t i) {b0 : Stepping × Nat}
    (h0 : SInv s t i 0 b0) : ∀ k, k ≤ (L1 s).length → SInv s t i k (iter (startStep s.generation) k b0)
  := by sorry

/-- **The close's `AgentAvailable` releases the held start nothing blocks**: the task at its index is released, the
fields the pass reads kept, the tasks' ids kept. -/
theorem release_loop (s : State) (at_ : Core.Time) (t : Task) (i : Nat) (hS : Setup s t i) :
    Final s t (agentAvailable s at_ s.generation none).1 ∧ Kept s (agentAvailable s at_ s.generation none).1 ∧
      (agentAvailable s at_ s.generation none).1.tasks.map (·.id) = s.tasks.map (·.id) := by sorry

end Release

open Release in
/-- **M2, the release of a held start nothing blocks.** Where the invariant holds, `t` runs and waits for its agent
on its held start `i`, and no occupant of the running steps and no earlier held start holds that agent
(`OccupantHolds`, `EarlierHolds`: the case M2 with no blocker), the close's `AgentAvailable` at the issue's generation
releases `t`: the task at its index, of its id, place and line, waits for nothing, and is verifying at its merge
(finished), or runs with its start owed (M1) or with its merge already in another issue's branch
(M7 `mergedIntoIssueBase`); no held start of it stands. The release is `t`'s own held start's, or that of an earlier
held start of the same task. `Occupants` gives that no occupant names a task that waits for its agent, which the proof
needs (`HeldOccupantCx`). The merge alternatives cover synthetic held starts; production does not park a merge start
for a busy agent. -/
theorem held_releases (s : State) (at_ : Core.Time) (t : Task) (i : Nat) (hI : Inv s) (ht : t ∈ s.tasks)
    (hrun : t.state = TaskRunning) (hH : HeldStart s t i) (hO : ∀ a, ¬ OccupantHolds s i a)
    (hE : ∀ j, ¬ EarlierHolds s i j) :
    let s' := (step s (NewAgentAvailable at_ s.generation)).1
    let t' := s'.tasks.getD (taskIndex s.tasks t.id).1 default
    t' ∈ s'.tasks ∧ t'.id = t.id ∧ t'.«at» = t.«at» ∧ t'.line = t.line ∧ t'.wait = "" ∧
      (t'.state = TaskVerifying ∧ Finished t' = true ∨
        t'.state = TaskRunning ∧ (StartOwed s' t' ∨
          phaseAt t' = Merging ∧ t'.pullState = PullRequestMerged ∧
            t'.pullMergedIntoIssueBase = true)) ∧
      ∀ j, ¬ HeldStart s' t' j := by sorry

/-- **M2 is a move**: under `held_releases`' hypotheses, after the close's `AgentAvailable` the task of `t`'s id is
finished or has a next move (M1, or M7 where the notice owed reaches its recipient). This statement fails for a
synthetic merge waiter whose pull request merged into another issue's branch; see `held_moves_cx`. -/
theorem held_moves (reaches : Notice → Prop) (s : State) (at_ : Core.Time) (t : Task) (i : Nat) (hI : Inv s)
    (ht : t ∈ s.tasks) (hrun : t.state = TaskRunning) (hH : HeldStart s t i) (hO : ∀ a, ¬ OccupantHolds s i a)
    (hE : ∀ j, ¬ EarlierHolds s i j)
    (hreach : ∀ u ∈ (step s (NewAgentAvailable at_ s.generation)).1.tasks, ∀ n,
      NoticeOwed (step s (NewAgentAvailable at_ s.generation)).1 u n → reaches n) :
    let s' := (step s (NewAgentAvailable at_ s.generation)).1
    let t' := s'.tasks.getD (taskIndex s.tasks t.id).1 default
    Finished t' = true ∨ NextMove reaches s' t' := by sorry

section HeldMovesCounterexample
namespace HeldMovesFixture

def mergeStep : LineStep := { (default : LineStep) with phase := Merging, role := Merger, claim := "mer" }
def task : Task :=
  { (default : Task) with
    id := "t", line := [mergeStep], «at» := 1, state := TaskRunning, wait := WaitAgent,
    pullState := PullRequestMerged, pullMergedIntoIssueBase := true }

def waiter : AgentWaiter :=
  { (default : AgentWaiter) with
    task := "t", place := 1, role := Merger, claim := "mer", agent := "", claimAgent := "mer", episode := 1,
    start := { (default : Owe) with task := "t", place := 1, role := Merger, claim := "mer", phase := Merging } }

def state : State :=
  { (default : State) with
    tasks := [task], agentWaiters := [waiter], runningAgentsKnown := true, lastEffect := 1 }

def result : State := (step state (NewAgentAvailable 0 state.generation)).1
def resultTask : Task := result.tasks.getD (taskIndex state.tasks task.id).1 default

end HeldMovesFixture
open HeldMovesFixture

local instance heldMovesIdleCarriedDecidable (s : State) (t : Task) : Decidable (IdleCarried s t) := by
  unfold IdleCarried
  infer_instance

local instance heldMovesHeldStartDecidable (s : State) (t : Task) : Decidable (∃ i, HeldStart s t i) :=
  decidable_of_iff (∃ i, i < s.agentWaiters.length ∧ HeldStart s t i)
    ⟨fun ⟨i, _, h⟩ => ⟨i, h⟩, fun ⟨i, h⟩ => ⟨i, h.1, h⟩⟩

local instance heldMovesCarriedDecidable (s : State) (t : Task) : Decidable (Carried s t) := by
  unfold Carried
  infer_instance

/-- A synthetic merge waiter meets `held_moves`' premises but its released task has no next move. -/
theorem held_moves_cx :
    Inv state ∧ task ∈ state.tasks ∧ task.state = TaskRunning ∧ HeldStart state task 0 ∧
    (∀ a, ¬ OccupantHolds state 0 a) ∧ (∀ j, ¬ EarlierHolds state 0 j) ∧
    (∀ u ∈ result.tasks, ∀ n, NoticeOwed result u n → True) ∧
    ¬ (Finished resultTask = true ∨ NextMove (fun _ => True) result resultTask) := by sorry

end HeldMovesCounterexample

/-! ## The occupant held for its children: outside the invariant

`cx`: tasks `u` and `t` wait for their agents (`u`'s implementer on claim `cu`, `t`'s reviewer on claim `ct`), on held
starts 0 and 1, and `u`'s running step is recorded held for its children under the claim agent `ct`. `t`'s held start
has no blocker (the occupant is held for its children, and `u`'s held start records claim agent `cu`), yet the close's
`AgentAvailable` releases `u` first, whose entry records `u`'s occupant under the stored claim agent `ct`
(`startIdentity`), and that occupant holds `t`'s agent: `t` still waits for it. Before LEGION's decision 11 of
2026-12-18 08:34Z `Occupants` read only occupants not held for children, so `cx` kept `Inv` and `held_releases` needed a
hypothesis that no occupant is held for its children. `Occupants` now reads every occupant (the loader never hands one
held for its children: `record/record_holds.go:341-347`), so `cx`, which keeps every other part of `Inv` (`cx_kept`),
is outside it in `Occupants` alone (`cx_unreleased`). The control (`control`, no occupant) keeps `Inv` and releases
both (`control_released`). -/

namespace HeldOccupantCx

def stepU : LineStep := { (default : LineStep) with phase := Implementing, role := Implementer, claim := "cu" }
def stepT : LineStep := { (default : LineStep) with phase := Reviewing, role := Reviewer, claim := "ct" }
def u : Task := { (default : Task) with id := "u", line := [stepU], «at» := 1, state := TaskRunning, wait := WaitAgent }
def t : Task := { (default : Task) with id := "t", line := [stepT], «at» := 1, state := TaskRunning, wait := WaitAgent }

/-- The held start of `x` at place 1 on `step`, episode `ep`. -/
def waitOf (x : Task) (step : LineStep) (ep : Int64) : AgentWaiter :=
  { (default : AgentWaiter) with
    generation := 3, task := x.id, place := 1, role := step.role, claim := step.claim, agent := "",
    claimAgent := step.claim, episode := ep, childrenHeld := false,
    start := { (default : Owe) with task := x.id, place := 1, role := step.role, claim := step.claim,
                                    phase := step.phase } }

/-- `u`'s running step, held for its children, recorded under the claim agent `ct`, `t`'s step's claim. -/
def heldOcc : AgentOccupant := { task := "u", place := 1, agent := "", claimAgent := "ct", childrenHeld := true }

def cx : State :=
  { (default : State) with
    issue := "LEG-1", generation := 3, tasks := [u, t], runningAgentsKnown := true,
    agentWaiters := [waitOf u stepU 1, waitOf t stepT 2], runningAgents := [heldOcc] }

/-- `cx` with no occupant. -/
def control : State := { cx with runningAgents := [] }

/-- `cx` keeps every part of `Inv` but `Occupants`: the contract, no hold, and every task's history read no occupant. -/
theorem cx_kept : Contract cx ∧ NoHolds cx ∧ Ledger [] cx := by sorry

/-- The control keeps the invariant: it is `cx` without its occupant. -/
theorem control_inv : Inv control := by sorry

/-- **`cx` is outside the invariant in `Occupants` alone**: it keeps the contract, no hold and every task's history
(`cx_kept`), but its occupant names `u`, which waits for its agent, and `Occupants` now reads every occupant (before
LEGION's decision 11 it skipped this one, held for its children, and `cx` kept `Inv`). `t`'s held start has no blocker,
and after `AgentAvailable` at the generation `t` (index 1) still waits for its agent: the state `held_releases` would
fail on, which `Inv` now excludes. -/
theorem cx_unreleased :
    Contract cx ∧ NoHolds cx ∧ Ledger [] cx ∧ ¬ Occupants cx ∧ ¬ Inv cx ∧ HeldStart cx t 1 ∧
      (∀ a, ¬ OccupantHolds cx 1 a) ∧ (∀ j, ¬ EarlierHolds cx 1 j) ∧
      ((step cx (NewAgentAvailable 300 cx.generation)).1.tasks.getD 1 default).wait = WaitAgent := by sorry

/-- The control: with no occupant the state keeps the invariant, `t`'s held start has no blocker, and `AgentAvailable`
releases `t` (`held_releases` applies). -/
theorem control_released :
    Inv control ∧ HeldStart control t 1 ∧ (∀ a, ¬ OccupantHolds control 1 a) ∧
      (∀ j, ¬ EarlierHolds control 1 j) ∧
      ((step control (NewAgentAvailable 300 control.generation)).1.tasks.getD 1 default).wait = "" := by sorry

end HeldOccupantCx


end Progress
end Workflow

end ProgressLine
