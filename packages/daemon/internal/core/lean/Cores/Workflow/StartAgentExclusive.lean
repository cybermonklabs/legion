import Cores.Workflow.AgentWaitRules
import Cores.Workflow.StartOneDecider
import Cores.Workflow.C5Queue
import Cores.Workflow.Fact
import Cores.Workflow.HandGroupFacts

/-!
# At most one live start per agent, over the loader's snapshot of the running steps

S2 of the one-decider plan (INFRA-3570): the engine hands the core every start it makes, and the core alone
decides whether the step's agent is free. `NoDoubleStart` (`StartOneDecider.lean`) bounds the starts one hand-off
makes of its own task. This module compares live start keys, including sibling keys of the same task. The
head-only projection, `OneLiveStartPerAgent`, reads `LiveTask` at each task's own place.

At every fact, the adapter loads `State.runningAgents` from `record.Postgres.RunningSteps`. It reads each
occupant's place on its task's line (`occupantPlace`, `corerun/workflowcore/load.go:105–113`).
`pods.RunningColumn` reads running or held tasks whose `step_wait` is empty. The adapter leaves out the
children-wait owner and a joined member whose key has a valid held start. The per-agent guarantee uses the
resulting snapshot as a contract on the state (`RunningSnapshot`):

- the state knows its running agents (`runningAgentsKnown`, which the loader sets);
- the occupants are in strictly ascending order by task, then place, one per task and place (the order Go's
  `rememberRunningAgent` keeps, `core/workflow/agent_wait.go:93-101`, and the copy's, `Step.lean:79-86`: a task holds
  one occupant at each place, so each member of a group of joined steps holds its own; the copy's `put` keeps a sorted
  list sorted, and finds a task's occupant at a place only in one);
- each live key `(task, place)` that reserves an agent has an occupant at that exact key, with the planned agent and
  claim agent read there;
- every occupant represents a recorded, standing row, held starts have nonzero episode IDs, and joined waits and
  owed starts agree with their task and place.

`LiveKey` includes the head's live start and every other standing member whose report is not taken and whose start
is owed or has a current-generation run. `OccupantsApart` compares any two distinct live keys, including siblings.
`handoff_decides_one_live_start` can exempt the one key it decides, not siblings it may leave unchanged.

`handoff_keeps_one_live_start` proves that a hand-off keeps the contract and keeps the occupants apart
(`OccupantsApart`), so `OneLiveStartPerAgent` holds of every state a hand-off leaves when both hold of the input. The
merger's hand-off is one of them, with no premise on the start's phase and no contract on how many tasks a plan
merges: on this core a merge reserves no agent, as a merge and a step its owner works reserve none in Go (`Reserves`;
`agentBusyUnder`'s guard, `core/workflow/step.go:465`), so the hand-off finds the agent free and records no occupant,
and whether it owes the start, takes a merge already made (row 5's rule) or finds the merge in the issue's base, it
changes no other task's live start (`owes_merge_keeps`).

That is the guarantee's limit on this core: it says nothing of a merger's agent. Kernel-checked in `MergerHandOff`, a
merger agent is owed two starts at once, of two merges of one plan under one merger claim (`two_starts_owed`), and a
merger's start is owed while a non-merge start of the same agent is live (`owed_beside_live_start`). Plan validation
does not stop either: it counts the merging tasks of a plan (`manyMerges`, `plan/validate.go:860-864`), a rule the
several-merges work lifts, and lets a plan name one agent for a merge and for another step (`AgentOf`,
`plan/validate.go:850`). p-several-merges (#6115) strengthens the guarantee: there a merge reserves its merger's agent.

`snapshot_without_y_breaks` is the case the contract excludes, kernel-checked: y is owed its start, the snapshot
leaves y out, and the copy owes w a start under the same agent too.
-/

namespace Workflow

open AwaitAgentRepeat
open Progress (IdsPositive)

set_option linter.unusedSimpArgs false

/-! ## The words -/

/-- The task's start at its place waits in the agent queue: a held start of it at that place that is still valid
(`invalidAgentWait`, Go's `invalidAgentWait`, `core/workflow/agent_wait.go`). A task's own wait sets its `wait` to
`WaitAgent` too (`waitAgent`, `Step.lean:170-190`); a member's of a group of joined steps leaves the task waiting for
nothing (`waitMember`, `Step.lean:201-223`), so only the queue tells that its first member waits. A stale held start
(of an earlier generation, or superseded) holds nothing: the next agent-available fact withdraws it and starts nothing
(CHECK's ruling of 2026-12-21, on ReleaseFamily's counterexample). -/
def MemberWaitsAt (s : State) (t : Task) : Prop :=
  ∃ w ∈ s.agentWaiters, w.task = t.id ∧ w.place = t.«at» ∧ invalidAgentWait s w = ""

instance (s : State) (t : Task) : Decidable (MemberWaitsAt s t) := by unfold MemberWaitsAt; infer_instance

/-- A task's start is live: the task runs, its agent is not held by its children, and it waits for nothing and its
start at its place is held in no agent queue, or the core owes it a start at its place and role. "Waits for nothing"
is the record's own reading of a running step: `pods.RunningColumn` (`pods/pods.go:385`) lists a task in the state
running or held only where its `step_wait` is empty, so a task that waits for its agent, for a join or for an
attestation is no running step, and the loader gives it no occupant. A group's first member that waits for its agent
leaves the task's `step_wait` empty (`waitMember`), and the record lists it as running all the same
(`core/workflow/group.go:319-322`), but a start held in the queue is no live start (`MemberWaitsAt`). -/
def LiveTask (s : State) (t : Task) : Prop :=
  t.state = TaskRunning ∧ t.agentHeldByChildren = false ∧
    (grouped t = true → tookReport t t.«at» = false) ∧
    ((t.wait = "" ∧ ¬ MemberWaitsAt s t) ∨ ∃ o ∈ s.owed, o.task = t.id ∧ o.place = t.«at» ∧ o.role = (stepAt t t.«at»).1.role)

instance (s : State) (t : Task) : Decidable (LiveTask s t) := by unfold LiveTask; infer_instance

/-- The liveness before groups: the task waits for nothing, or the core owes it a start at its place and role. -/
def LiveTaskOld (s : State) (t : Task) : Prop :=
  t.state = TaskRunning ∧ t.agentHeldByChildren = false ∧
    (t.wait = "" ∨ ∃ o ∈ s.owed, o.task = t.id ∧ o.place = t.«at» ∧ o.role = (stepAt t t.«at»).1.role)

instance (s : State) (t : Task) : Decidable (LiveTaskOld s t) := by unfold LiveTaskOld; infer_instance

/-- When an already reported group head and a valid start held at the task's place are excluded, liveness reads as
it did before groups. -/
theorem liveTask_iff_old {s : State} {t : Task} (hr : grouped t = true → tookReport t t.«at» = false)
    (h : t.wait = "" → ¬ MemberWaitsAt s t) : LiveTask s t ↔ LiveTaskOld s t := by
  unfold LiveTask LiveTaskOld
  constructor
  · rintro ⟨h1, h2, -, ⟨h3, -⟩ | h3⟩
    · exact ⟨h1, h2, Or.inl h3⟩
    · exact ⟨h1, h2, Or.inr h3⟩
  · rintro ⟨h1, h2, h3 | h3⟩
    · exact ⟨h1, h2, hr, Or.inl ⟨h3, h h3⟩⟩
    · exact ⟨h1, h2, hr, Or.inr h3⟩

/-- Two states hold the same waiters of every task but `x`. -/
def SameWaitsBut (a b : State) (x : String) : Prop :=
  ∀ w : AgentWaiter, w.task ≠ x → (w ∈ b.agentWaiters ↔ w ∈ a.agentWaiters)

/-- Two states read every held start of a task but `x` as equally valid. -/
def SameValidBut (a b : State) (x : String) : Prop :=
  ∀ w : AgentWaiter, w.task ≠ x → invalidAgentWait b w = invalidAgentWait a w

theorem waitsAt_iff {a b : State} {x : String} (h : SameWaitsBut a b x) (hv : SameValidBut a b x) {u : Task}
    (hu : u.id ≠ x) : MemberWaitsAt b u ↔ MemberWaitsAt a u := by
  unfold MemberWaitsAt
  constructor
  · rintro ⟨w, hw, h1, h2, h3⟩
    exact ⟨w, (h w (h1 ▸ hu)).1 hw, h1, h2, by rw [← hv w (h1 ▸ hu)]; exact h3⟩
  · rintro ⟨w, hw, h1, h2, h3⟩
    exact ⟨w, (h w (h1 ▸ hu)).2 hw, h1, h2, by rw [hv w (h1 ▸ hu)]; exact h3⟩

theorem SameValidBut.refl (a : State) (x : String) : SameValidBut a a x := fun _ _ => rfl

theorem SameValidBut.trans {a b c : State} {x : String} (h1 : SameValidBut a b x) (h2 : SameValidBut b c x) :
    SameValidBut a c x := fun w hw => (h2 w hw).trans (h1 w hw)

/-- A change that keeps the generation, the tasks and the owner's architect keeps every held start's validity. -/
theorem SameValidBut.of_eq {a b : State} (hg : b.generation = a.generation) (ht : b.tasks = a.tasks)
    (ha : b.ownArchitect = a.ownArchitect) (x : String) : SameValidBut a b x := fun w _ => by
  unfold invalidAgentWait claimOf
  rw [hg, ht, ha]

/-- A change that keeps the generation and the owner's architect, and writes at index `i` a task of the id there,
keeps the validity of every held start of another task. -/
theorem SameValidBut.set {a b : State} {i : Nat} {X : Task} (hg : b.generation = a.generation)
    (ha : b.ownArchitect = a.ownArchitect) (ht : b.tasks = a.tasks.set i X) (hX : (a.tasks.getD i default).id = X.id) :
    SameValidBut a b X.id := by
  intro w hw
  have hidx : taskIndex b.tasks w.task = taskIndex a.tasks w.task := by
    rw [ht]; exact taskIndex_map (map_id_set hX) w.task
  have hget : (taskIndex a.tasks w.task).2 = true →
      b.tasks.getD (taskIndex a.tasks w.task).1 default = a.tasks.getD (taskIndex a.tasks w.task).1 default := by
    intro hok
    have hk : i ≠ (taskIndex a.tasks w.task).1 := by
      intro he
      apply hw
      rw [← (C5Frames.taskIndex_found hok).2.2, ← he, hX]
    rw [ht, List.getD_eq_getElem?_getD, List.getD_eq_getElem?_getD, List.getElem?_set_ne hk]
  unfold invalidAgentWait claimOf
  rw [hidx]
  generalize taskIndex a.tasks w.task = p at hget
  rcases p with ⟨ti, found⟩
  cases found
  · simp only [Id.run, hg, Bool.not_false, ↓reduceIte]
  · simp only [Id.run, hg, ha, hget rfl]

theorem SameWaitsBut.refl (a : State) (x : String) : SameWaitsBut a a x := fun _ _ => Iff.rfl

theorem SameWaitsBut.of_eq {a b : State} (h : b.agentWaiters = a.agentWaiters) (x : String) : SameWaitsBut a b x :=
  fun _ _ => by rw [h]

theorem SameWaitsBut.trans {a b c : State} {x : String} (h1 : SameWaitsBut a b x) (h2 : SameWaitsBut b c x) :
    SameWaitsBut a c x := fun w hw => (h2 w hw).trans (h1 w hw)

/-- `put` keeps every element its comparator does not equate with the one put in. -/
theorem mem_put_keep {α : Type} [Inhabited α] {l : List α} {v y : α} {cmp : α → α → Ordering} (hy : y ∈ l)
    (hne : cmp y v ≠ .eq) : y ∈ put l v cmp := by
  have hf : (binarySearchFunc l v cmp).2 = true →
      (binarySearchFunc l v cmp).1 < l.length ∧ cmp (l.getD (binarySearchFunc l v cmp).1 default) v = .eq := by
    unfold binarySearchFunc
    simp only [Id.run_bind, Id.run_pure, Bool.and_eq_true, decide_eq_true_eq, beq_iff_eq, imp_self]
  unfold put
  rcases hb : binarySearchFunc l v cmp with ⟨i, found⟩
  rw [hb] at hf
  cases found
  · simp only [Bool.false_eq_true, ↓reduceIte, List.mem_append, List.mem_cons]
    rw [← List.take_append_drop i l, List.mem_append] at hy
    rcases hy with h | h
    · exact Or.inl h
    · exact Or.inr (Or.inr h)
  · simp only [forall_const] at hf
    simp only [↓reduceIte]
    obtain ⟨j, hj, rfl⟩ := List.mem_iff_getElem.mp hy
    have hij : i ≠ j := by
      rintro rfl
      apply hne
      simpa [List.getD_eq_getElem?_getD, hj] using hf.2
    exact List.mem_iff_getElem.mpr ⟨j, by simpa using hj, by simp [hij]⟩

/-- The agent queue once the waits of task `x` are taken out and a waiter of `x` put in, in any order whose equal
waiters are of one task, holds the same waiters of every other task. -/
theorem sameWaits_filter_put (l : List AgentWaiter) (x : String) (w : AgentWaiter) (hw : w.task = x)
    (cmp : AgentWaiter → AgentWaiter → Ordering) (hcmp : ∀ a b, cmp a b = .eq → a.task = b.task)
    (a b : State) (ha : a.agentWaiters = l) (hb : b.agentWaiters = put (l.filter (·.task != x)) w cmp) :
    SameWaitsBut a b x := by
  intro y hy
  rw [ha, hb]
  constructor
  · intro h
    rcases mem_put h with h | rfl
    · exact (List.mem_filter.1 h).1
    · exact absurd hw hy
  · intro h
    exact mem_put_keep (List.mem_filter.2 ⟨h, by simpa using hy⟩) fun he => hy ((hcmp y w he).trans hw)

/-- The agent queue once the waits of task `x` are taken out holds the same waiters of every other task. -/
theorem sameWaits_filter (l : List AgentWaiter) (x : String) (a b : State) (ha : a.agentWaiters = l)
    (hb : b.agentWaiters = l.filter (·.task != x)) : SameWaitsBut a b x := by
  intro y hy
  rw [ha, hb, List.mem_filter]
  exact ⟨fun h => h.1, fun h => ⟨h, by simpa using hy⟩⟩

/-- The queue's order (`waitAgent`, `waitMember`: by since, then task, then episode) equates waiters of one task only. -/
theorem waiterCmp_eq {a b : AgentWaiter}
    (h : ((compare a.since b.since).then <| (compare a.task b.task).then (compare a.episode b.episode)) = .eq) :
    a.task = b.task := by
  simp only [Ordering.then_eq_eq, Std.compare_eq_iff_eq] at h
  exact h.2.1

/-- The step a task stands at reserves an agent (`agentBusyUnder`'s guard): the task has an id and a claim, the step
stands, and it is neither the owner's nor a merge, nor an acceptance. An acceptance makes no start: the entry of an
accepting step puts its run and tells the owner, and emits no `owe_task` and reads no agent (`enter`'s accepting
branch, `Step.lean`; the architect accepts by `sign_off`, which `report` refuses as `ACCEPTANCE_IS_SIGN_OFF`). -/
def Reserves (s : State) (t : Task) : Prop :=
  t.id ≠ "" ∧ (stepAt t t.«at»).2 = true ∧ claimOf s t t.«at» ≠ "" ∧ (stepAt t t.«at»).1.owner = false ∧
    (stepAt t t.«at»).1.phase ≠ Merging ∧ (stepAt t t.«at»).1.phase ≠ Accepting

instance (s : State) (t : Task) : Decidable (Reserves s t) := by unfold Reserves; infer_instance

/-- The agent a start of `t`'s step runs as (`startIdentity`). -/
def agentOf (s : State) (t : Task) : AgentIdentity :=
  startIdentity s t (stepAt t t.«at»).1 (claimOf s t t.«at»)

/-- At most one live start per agent: two live starts of distinct tasks, each reserving an agent, never share one. -/
def OneLiveStartPerAgent (s : State) : Prop :=
  ∀ t ∈ s.tasks, ∀ u ∈ s.tasks, t.id ≠ u.id → LiveTask s t → Reserves s t → LiveTask s u → Reserves s u →
    agentsMatch (agentOf s t) (agentOf s u) = false

instance (s : State) : Decidable (OneLiveStartPerAgent s) := by unfold OneLiveStartPerAgent; infer_instance

/-- An occupant holds the agent `i` by its names. -/
def Occupies (a : AgentOccupant) (i : AgentIdentity) : Prop := a.agent = i.planned ∧ a.claimAgent = i.claim

instance (a : AgentOccupant) (i : AgentIdentity) : Decidable (Occupies a i) := by unfold Occupies; infer_instance

/-- A task reserves an agent at the member's own step. -/
def ReservesAt (s : State) (t : Task) (p : Int64) : Prop :=
  t.id ≠ "" ∧ (stepAt t p).2 = true ∧ claimOf s t p ≠ "" ∧ (stepAt t p).1.owner = false ∧
    (stepAt t p).1.phase ≠ Merging ∧ (stepAt t p).1.phase ≠ Accepting

instance (s : State) (t : Task) (p : Int64) : Decidable (ReservesAt s t p) := by unfold ReservesAt; infer_instance

theorem reserves_iff_at (s : State) (t : Task) : Reserves s t ↔ ReservesAt s t t.«at» := Iff.rfl

/-- A sibling holds a live start if its report is not taken and it has an owed start or a current-generation run. -/
def MemberLive (s : State) (t : Task) (p : Int64) : Prop :=
  p ≠ t.«at» ∧ memberStanding t p = true ∧ tookReport t p = false ∧
    ((∃ r ∈ s.openRuns, r.task = t.id ∧ r.generation = s.generation ∧ r.place = p) ∨
      ∃ o ∈ s.owed, o.task = t.id ∧ o.place = p)

instance (s : State) (t : Task) (p : Int64) : Decidable (MemberLive s t p) := by unfold MemberLive; infer_instance

/-- The key `(t.id, p)` holds the task's own live start or a sibling's live start. -/
def LiveKey (s : State) (t : Task) (p : Int64) : Prop := (p = t.«at» ∧ LiveTask s t) ∨ MemberLive s t p

instance (s : State) (t : Task) (p : Int64) : Decidable (LiveKey s t p) := by unfold LiveKey; infer_instance

/-- Some task of id `id` holds a live start at `place` that reserves an agent. -/
def LiveKeyId (s : State) (id : String) (place : Int64) : Prop :=
  ∃ t ∈ s.tasks, t.id = id ∧ LiveKey s t place ∧ ReservesAt s t place

instance (s : State) (id : String) (place : Int64) : Decidable (LiveKeyId s id place) := by
  unfold LiveKeyId; infer_instance

/-- The record reads running or held tasks with no task-wide wait, except the issue's children-wait owner
(`pods.RunningColumn`; `record.Postgres.RunningSteps`). -/
def RowStands (s : State) (t : Task) : Prop :=
  (t.state = TaskRunning ∨ t.state = TaskHeld ∨ t.state = TaskHeldForChildren) ∧ t.wait = "" ∧
    s.childrenWait.owner ≠ t.id

instance (s : State) (t : Task) : Decidable (RowStands s t) := by unfold RowStands; infer_instance

/-- The loader keeps the row of the owner's step without naming an agent (`record/record_running.go`). -/
def OwnerRow (s : State) (a : AgentOccupant) (t : Task) : Prop :=
  RowStands s t ∧ a.place = t.«at» ∧ (stepAt t t.«at»).1.owner = true ∧ a.agent = "" ∧ a.claimAgent = ""

/-- The record loads a merger row with both agent names set to `Merger`. -/
def MergeRow (s : State) (a : AgentOccupant) (t : Task) : Prop :=
  RowStands s t ∧ a.place = t.«at» ∧ (stepAt t t.«at»).1.phase = Merging ∧ a.agent = Merger ∧ a.claimAgent = Merger

/-- The record loads an unclaimed retro with no agent names. -/
def UnclaimedRetroRow (s : State) (a : AgentOccupant) (t : Task) : Prop :=
  RowStands s t ∧ a.place = t.«at» ∧ (stepAt t t.«at»).1.phase = Retro ∧ a.agent = "" ∧ a.claimAgent = ""

/-- A held task's row can stand at its own place or at a joined member. -/
def HeldRow (s : State) (a : AgentOccupant) (t : Task) : Prop :=
  RowStands s t ∧ t.state = TaskHeld ∧ (a.place = t.«at» ∨ (groupOf t).contains a.place = true)

/-- The core's own occupant of a task held for its children stands at its retro or merge's place. -/
def HeldRetroRow (_s : State) (a : AgentOccupant) (t : Task) : Prop :=
  t.state = TaskHeldForChildren ∧ a.place = t.«at»

/-- A task held for its children at a merge with no retro can have its retro row read at place zero. -/
def PlaceZeroRow (a : AgentOccupant) (t : Task) : Prop :=
  a.place = 0 ∧ t.state = TaskHeldForChildren ∧ t.wait = "" ∧ (stepAt t t.«at»).1.phase = Merging ∧
    (t.line.any fun step => step.phase == Retro) = false

/-- The record lists joined members at their own places, unless their report was taken or a valid agent wait holds
their key (`pods.RunningColumn`). This does not say that a listed member already has an owed start or open run. -/
def StandingMemberRow (s : State) (a : AgentOccupant) (t : Task) : Prop :=
  RowStands s t ∧ t.state = TaskRunning ∧ a.place ≠ t.«at» ∧ (groupOf t).contains a.place = true ∧
    grouped t = true ∧ tookReport t a.place = false ∧
    ¬ (∃ w ∈ s.agentWaiters, w.task = t.id ∧ w.place = a.place ∧ invalidAgentWait s w = "")

/-- The record lists an acceptance at its own place only when its task waits for nothing. It reserves no agent. -/
def AcceptanceRow (s : State) (a : AgentOccupant) (t : Task) : Prop :=
  t.state = TaskRunning ∧ a.place = t.«at» ∧ (stepAt t t.«at»).1.phase = Accepting ∧
    t.wait = ""

/-- `pods.RunningColumn` reads candidate rows; `record.Postgres.RunningSteps` excludes the children-wait owner
through `Issue.besidesChildrenWait`, and `workflowcore.line.state` reads that hold as `TaskAwaitingChildren`.
`TestALoadOmitsTheTaskWhoseStartWaitsForChildren` checks the exclusion. A held retro is separate: it can keep its
last implementation agent (`rememberHeldRetroAgent`). -/
def RecordedRow (s : State) (a : AgentOccupant) : Prop :=
  a.childrenHeld = false ∧ ∃ t ∈ s.tasks, t.id = a.task ∧ s.childrenWait.owner ≠ t.id ∧
    ((LiveKey s t a.place ∧ ReservesAt s t a.place) ∨ OwnerRow s a t ∨ MergeRow s a t ∨ UnclaimedRetroRow s a t ∨
      HeldRow s a t ∨ HeldRetroRow s a t ∨ PlaceZeroRow a t ∨ StandingMemberRow s a t ∨ AcceptanceRow s a t)

instance (s : State) (a : AgentOccupant) : Decidable (RecordedRow s a) := by
  unfold RecordedRow OwnerRow MergeRow UnclaimedRetroRow HeldRow HeldRetroRow PlaceZeroRow StandingMemberRow AcceptanceRow
  infer_instance

/-- The old forward contract: head starts have occupants; it says nothing about missing siblings or stale rows. -/
def RunningSnapshotFwd (s : State) : Prop :=
  s.runningAgentsKnown = true ∧ s.runningAgents.Pairwise OccBefore ∧
    ∀ t ∈ s.tasks, LiveTask s t → Reserves s t →
      ∃ a ∈ s.runningAgents, a.task = t.id ∧ a.place = t.«at» ∧ a.childrenHeld = false ∧ Occupies a (agentOf s t)

instance (s : State) : Decidable (RunningSnapshotFwd s) := by unfold RunningSnapshotFwd; infer_instance

/-- The record lists tasks whose `step_wait` is empty and leaves out a joined member with a live agent-wait
obligation (`pods.RunningColumn`). The core can also keep a retro's implementation agent during a hold. -/
def Stands (s : State) (a : AgentOccupant) : Prop :=
  ∃ t ∈ s.tasks, t.id = a.task ∧ (t.state = TaskHeldForChildren ∨ t.agentHeldByChildren = true ∨
    (t.wait = "" ∧ ¬ ∃ w ∈ s.agentWaiters, w.task = t.id ∧ w.place = a.place ∧ invalidAgentWait s w = ""))

instance (s : State) (a : AgentOccupant) : Decidable (Stands s a) := by unfold Stands; infer_instance

def OccupantStands (s : State) : Prop := ∀ a ∈ s.runningAgents, Stands s a

instance (s : State) : Decidable (OccupantStands s) := by unfold OccupantStands; infer_instance

/-- The loader keeps only owned held starts with nonzero episodes (`workflowcore/settle_inputs.go:99–157`).
`step_keeps_nonzero_episodes` proves that a step with positive effect ids preserves this clause. -/
def HeldStartsOwned (s : State) : Prop := ∀ w ∈ s.agentWaiters, w.episode ≠ 0

instance (s : State) : Decidable (HeldStartsOwned s) := by unfold HeldStartsOwned; infer_instance

/-- The loader's consistency conditions on a joined member's occupant and held start. -/
abbrev SnapshotMemberClauses (s : State) : Prop :=
  HeldRelease.MemberAgentsMatch s ∧ (HeldRelease.MemberWaitsUnowed s ∧ HeldRelease.MemberWaitsUnowedOnClear s) ∧
  HeldRelease.CurrentOwnedKeysUnique s ∧ HeldRelease.NoGroupedTaskAgentWait s ∧
  HeldRelease.OccupantTasksWaitEmpty s ∧ HeldRelease.ChildrenHeldTaskAwaits s ∧ HeldRelease.ChildrenWaitOwnerAwaits s

/-- The loader's snapshot is ordered by task and place, covers every live reserving member at its own key, and
contains only rows that can stand. Every held start is owned by the core. Retro places constrain the run projection,
not the member clauses. -/
def RunningSnapshot (s : State) : Prop :=
  s.runningAgentsKnown = true ∧ s.runningAgents.Pairwise OccBefore ∧
    (∀ t ∈ s.tasks, ∀ p, LiveKey s t p → ReservesAt s t p →
      ∃ a ∈ s.runningAgents, a.task = t.id ∧ a.place = p ∧ a.childrenHeld = false ∧
        Occupies a (startIdentity s (memberView t p) (stepAt t p).1 (claimOf s t p))) ∧
    (∀ a ∈ s.runningAgents, RecordedRow s a) ∧ OccupantStands s ∧ HeldStartsOwned s ∧
    HeldRelease.MemberAgentsMatch s ∧ (HeldRelease.MemberWaitsUnowed s ∧ HeldRelease.MemberWaitsUnowedOnClear s) ∧
    HeldRelease.CurrentOwnedKeysUnique s ∧ HeldRelease.NoGroupedTaskAgentWait s ∧
    HeldRelease.OccupantTasksWaitEmpty s ∧ HeldRelease.ChildrenHeldTaskAwaits s ∧ HeldRelease.ChildrenWaitOwnerAwaits s ∧
    HeldRelease.RetroOpenOffStepPlaces s

private instance decidable_forall_liveKey (s : State) (t : Task) (P : Int64 → Prop)
    [∀ p, Decidable (P p)] : Decidable (∀ p, LiveKey s t p → P p) :=
  decidable_of_iff (∀ p ∈ t.«at» :: groupOf t, LiveKey s t p → P p) (by
    constructor
    · intro h p hk
      apply h p ?_ hk
      rcases hk with ⟨rfl, -⟩ | hm
      · exact List.mem_cons_self
      · exact List.mem_cons_of_mem _ (memberStanding_parts hm.2.1).2.2.2
    · exact fun h p _ => h p)

instance (s : State) : Decidable (RunningSnapshot s) := by unfold RunningSnapshot; infer_instance

theorem RunningSnapshot.fwd {s : State} (h : RunningSnapshot s) : RunningSnapshotFwd s := by
  refine ⟨h.1, h.2.1, fun t ht hl hr => ?_⟩
  have hview : memberView t t.«at» = t := by cases t; rfl
  simpa only [hview, agentOf] using h.2.2.1 t ht t.«at» (Or.inl ⟨rfl, hl⟩) ((reserves_iff_at s t).1 hr)

theorem RunningSnapshot.rows {s : State} (h : RunningSnapshot s) : ∀ a ∈ s.runningAgents, RecordedRow s a :=
  h.2.2.2.1

theorem RunningSnapshot.stands {s : State} (h : RunningSnapshot s) : OccupantStands s := h.2.2.2.2.1

theorem RunningSnapshot.owned {s : State} (h : RunningSnapshot s) : HeldStartsOwned s := h.2.2.2.2.2.1

theorem RunningSnapshot.members {s : State} (h : RunningSnapshot s) : SnapshotMemberClauses s := by
  obtain ⟨-, -, -, -, -, -, ha, hw, hu, hn, he, hh, ho, -⟩ := h
  exact ⟨ha, hw, hu, hn, he, hh, ho⟩

theorem RunningSnapshot.retroPlaces {s : State} (h : RunningSnapshot s) : HeldRelease.RetroOpenOffStepPlaces s := by
  obtain ⟨-, -, -, -, -, -, -, -, -, -, -, -, -, hr⟩ := h
  exact hr

theorem RunningSnapshot.of_parts {s : State}
    (hk : s.runningAgentsKnown = true) (hsorted : s.runningAgents.Pairwise OccBefore)
    (hcov : ∀ t ∈ s.tasks, ∀ p, LiveKey s t p → ReservesAt s t p →
      ∃ a ∈ s.runningAgents, a.task = t.id ∧ a.place = p ∧ a.childrenHeld = false ∧
        Occupies a (startIdentity s (memberView t p) (stepAt t p).1 (claimOf s t p)))
    (hrows : ∀ a ∈ s.runningAgents, RecordedRow s a) (hstands : OccupantStands s) (howned : HeldStartsOwned s)
    (hm : SnapshotMemberClauses s) (hr : HeldRelease.RetroOpenOffStepPlaces s) : RunningSnapshot s := by
  obtain ⟨ha, hw, hu, hn, he, hh, ho⟩ := hm
  exact ⟨hk, hsorted, hcov, hrows, hstands, howned, ha, hw, hu, hn, he, hh, ho, hr⟩

/-- The core owes `t` a start at its place and role. -/
def OwedAt (s : State) (t : Task) : Prop :=
  ∃ o ∈ s.owed, o.task = t.id ∧ o.place = t.«at» ∧ o.role = (stepAt t t.«at»).1.role

theorem liveTask_iff (s : State) (t : Task) :
    LiveTask s t ↔ t.state = TaskRunning ∧ t.agentHeldByChildren = false ∧
      (grouped t = true → tookReport t t.«at» = false) ∧
      ((t.wait = "" ∧ ¬ MemberWaitsAt s t) ∨ OwedAt s t) := Iff.rfl

/-- The fields a recorded row of another task can read during an entry. -/
structure EntryRowFrame (B S : State) (x : String) : Prop where
  keep : ∀ u ∈ B.tasks, u.id ≠ x → u ∈ S.tasks
  arch : S.ownArchitect = B.ownArchitect
  gen : S.generation = B.generation
  owed : ∀ o : Owed, o.task ≠ x → (o ∈ S.owed ↔ o ∈ B.owed)
  runs : ∀ r : OpenRun, r.task ≠ x → (r ∈ S.openRuns ↔ r ∈ B.openRuns)
  waits : SameWaitsBut B S x
  valid : SameValidBut B S x
  child : ∀ u : Task, u.id ≠ x → B.childrenWait.owner ≠ u.id → S.childrenWait.owner ≠ u.id

private theorem EntryRowFrame.owedAt {B S : State} {x : String} (F : EntryRowFrame B S x) {u : Task}
    (hux : u.id ≠ x) : OwedAt S u ↔ OwedAt B u := by
  unfold OwedAt
  constructor
  · rintro ⟨o, ho, ht, hp, hr⟩
    exact ⟨o, (F.owed o (ht ▸ hux)).1 ho, ht, hp, hr⟩
  · rintro ⟨o, ho, ht, hp, hr⟩
    exact ⟨o, (F.owed o (ht ▸ hux)).2 ho, ht, hp, hr⟩

private theorem EntryRowFrame.reservesAt {B S : State} {x : String} (F : EntryRowFrame B S x) (u : Task) (p : Int64) :
    ReservesAt S u p ↔ ReservesAt B u p := by
  unfold ReservesAt claimOf
  rw [F.arch]

private theorem EntryRowFrame.memberLive {B S : State} {x : String} (F : EntryRowFrame B S x) {u : Task}
    (hux : u.id ≠ x) (p : Int64) : MemberLive S u p ↔ MemberLive B u p := by
  have hr : (∃ r ∈ S.openRuns, r.task = u.id ∧ r.generation = S.generation ∧ r.place = p) ↔
      (∃ r ∈ B.openRuns, r.task = u.id ∧ r.generation = B.generation ∧ r.place = p) := by
    rw [F.gen]
    constructor
    · rintro ⟨r, hm, h1, h2, h3⟩
      exact ⟨r, (F.runs r (h1 ▸ hux)).1 hm, h1, h2, h3⟩
    · rintro ⟨r, hm, h1, h2, h3⟩
      exact ⟨r, (F.runs r (h1 ▸ hux)).2 hm, h1, h2, h3⟩
  have ho : (∃ o ∈ S.owed, o.task = u.id ∧ o.place = p) ↔ (∃ o ∈ B.owed, o.task = u.id ∧ o.place = p) := by
    constructor
    · rintro ⟨o, hm, h1, h2⟩
      exact ⟨o, (F.owed o (h1 ▸ hux)).1 hm, h1, h2⟩
    · rintro ⟨o, hm, h1, h2⟩
      exact ⟨o, (F.owed o (h1 ▸ hux)).2 hm, h1, h2⟩
  unfold MemberLive
  rw [hr, ho]

private theorem EntryRowFrame.liveKey {B S : State} {x : String} (F : EntryRowFrame B S x) {u : Task} (hux : u.id ≠ x)
    (p : Int64) : LiveKey S u p ↔ LiveKey B u p := by
  have hl : LiveTask S u ↔ LiveTask B u := by
    rw [liveTask_iff, liveTask_iff, F.owedAt hux, waitsAt_iff F.waits F.valid hux]
  unfold LiveKey
  rw [hl, F.memberLive hux p]

private theorem EntryRowFrame.validAt {B S : State} {x : String} (F : EntryRowFrame B S x) {u : Task} (hux : u.id ≠ x)
    (p : Int64) :
    (∃ w ∈ S.agentWaiters, w.task = u.id ∧ w.place = p ∧ invalidAgentWait S w = "") ↔
      (∃ w ∈ B.agentWaiters, w.task = u.id ∧ w.place = p ∧ invalidAgentWait B w = "") := by
  constructor
  · rintro ⟨w, hw, ht, hp, hv⟩
    have hwx : w.task ≠ x := ht ▸ hux
    exact ⟨w, (F.waits w hwx).1 hw, ht, hp, by rw [← F.valid w hwx]; exact hv⟩
  · rintro ⟨w, hw, ht, hp, hv⟩
    have hwx : w.task ≠ x := ht ▸ hux
    exact ⟨w, (F.waits w hwx).2 hw, ht, hp, by rw [F.valid w hwx]; exact hv⟩

private theorem EntryRowFrame.recorded {B S : State} {x : String} (F : EntryRowFrame B S x) {a : AgentOccupant}
    (hax : a.task ≠ x) (h : RecordedRow B a) : RecordedRow S a := by
  obtain ⟨hc, t, ht, hid, hh, hcase⟩ := h
  have htx : t.id ≠ x := hid ▸ hax
  have hRS : RowStands B t → RowStands S t := fun ⟨h1, h2, h3⟩ => ⟨h1, h2, F.child t htx h3⟩
  refine ⟨hc, t, F.keep t ht htx, hid, F.child t htx hh, ?_⟩
  rcases hcase with ⟨h1, h2⟩ | ⟨h1, h2⟩ | ⟨h1, h2⟩ | ⟨h1, h2⟩ | ⟨h1, h2⟩ | ⟨h1, h2⟩ | h1 |
    ⟨h1, h2, h3, h4, h5, h6, h7⟩ | ⟨h1, h2, h3, h4⟩
  · exact Or.inl ⟨(F.liveKey htx _).2 h1, (F.reservesAt t _).2 h2⟩
  · exact Or.inr (Or.inl ⟨hRS h1, h2⟩)
  · exact Or.inr (Or.inr (Or.inl ⟨hRS h1, h2⟩))
  · exact Or.inr (Or.inr (Or.inr (Or.inl ⟨hRS h1, h2⟩)))
  · exact Or.inr (Or.inr (Or.inr (Or.inr (Or.inl ⟨hRS h1, h2⟩))))
  · exact Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inl ⟨h1, h2⟩)))))
  · exact Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inl h1))))))
  · exact Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inl
      ⟨hRS h1, h2, h3, h4, h5, h6, fun hw => h7 ((F.validAt htx _).1 hw)⟩)))))))
  · exact Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr ⟨h1, h2, h3, h4⟩)))))))

private theorem EntryRowFrame.stands {B S : State} {x : String} (F : EntryRowFrame B S x) {a : AgentOccupant}
    (hax : a.task ≠ x) (h : Stands B a) : Stands S a := by
  obtain ⟨t, ht, hid, hc⟩ := h
  have htx : t.id ≠ x := hid ▸ hax
  refine ⟨t, F.keep t ht htx, hid, hc.imp id ?_⟩
  exact fun h => h.imp id fun ⟨hw, hnw⟩ => ⟨hw, fun hv => hnw ((F.validAt htx _).1 hv)⟩

structure EntryRowFacts (B S : State) (x : String) : Prop where
  reservesAt : ∀ (u : Task) (p : Int64), ReservesAt S u p ↔ ReservesAt B u p
  liveKey : ∀ {u : Task}, u.id ≠ x → ∀ p : Int64, LiveKey S u p ↔ LiveKey B u p
  recorded : ∀ {a : AgentOccupant}, a.task ≠ x → RecordedRow B a → RecordedRow S a
  stands : ∀ {a : AgentOccupant}, a.task ≠ x → Stands B a → Stands S a

theorem EntryRowFrame.keeps {B S : State} {x : String} (F : EntryRowFrame B S x) : EntryRowFacts B S x :=
  ⟨F.reservesAt, F.liveKey, F.recorded, F.stands⟩

namespace StartAgentRelease

private theorem groupBackLoop_fuel_succ (t : Task) :
    ∀ (n : Nat) (p : Int64), p.toInt ≤ (n : Int) + 1 → groupBackLoop t (n + 1) p = groupBackLoop t n p
  | 0, p, hp => by
    have hOne : ¬ p > 1 := by
      rw [gt_iff_lt, Int64.lt_iff_toInt_lt, Int64.toInt_one]
      omega
    simp [groupBackLoop, hOne]
  | n + 1, p, hp => by
    unfold groupBackLoop
    split
    · rename_i hGate
      have hHere : isStepPlace t ((p - 1) + 1) = true := by
        rw [Int64.sub_add_cancel]
        simp only [Bool.and_eq_true] at hGate
        exact hGate.1.1.2
      have hPrev := next_toInt hHere
      rw [Int64.sub_add_cancel] at hPrev
      exact groupBackLoop_fuel_succ t n (p - 1) (by omega)
    · rfl

private theorem groupBackLoop_chain (t : Task) :
    ∀ n (p q : Int64), isStepPlace t p = true → q ∈ groupAfterLoop t n (p + 1) →
      groupBackLoop t t.line.length q = groupBackLoop t t.line.length p
  | 0, _, _, _, hm => by simp [groupAfterLoop] at hm
  | n + 1, p, q, hp, hm => by
    unfold groupAfterLoop at hm
    split at hm
    · rename_i hGate
      obtain ⟨hStep, hTogether⟩ := (Bool.and_eq_true _ _).mp hGate
      have hNext := next_toInt hStep
      have hMin := (isStepPlace_toInt hp).1
      have hAfter : p + 1 > 1 := by
        rw [gt_iff_lt, Int64.lt_iff_toInt_lt, Int64.toInt_one]
        omega
      have hBack : ((p + 1) > 1 && isStepPlace t (p + 1) && isStepPlace t ((p + 1) - 1) &&
          (stepAt t (p + 1)).1.together) = true := by
        simp only [Int64.add_sub_cancel, hAfter, decide_true, hStep, hp, hTogether, Bool.and_self]
      have hb : groupBackLoop t t.line.length (p + 1) = groupBackLoop t t.line.length p := by
        obtain ⟨k, hk⟩ := HandGroup.length_succ_of_stepPlace hStep
        rw [hk]
        conv => lhs; rw [groupBackLoop, if_pos hBack, Int64.add_sub_cancel]
        have hUpper := (isStepPlace_toInt hp).2
        have hLen := ofNat_length_toInt_le t.line.length
        rw [hk] at hUpper hLen
        exact (groupBackLoop_fuel_succ t k p (by omega)).symm
      rcases List.mem_cons.1 hm with rfl | hm
      · exact hb
      · exact (groupBackLoop_chain t n (p + 1) q hStep hm).trans hb
    · simp at hm

/-- Reading a member at its own place does not change the complete group used by the sibling busy test. -/
theorem wholeGroupOf_memberView {t : Task} {p : Int64} (hp : p ∈ groupOf t) :
    wholeGroupOf (memberView t p) = wholeGroupOf t := by
  have hBack : groupBackLoop t t.line.length p = groupStart t := by
    unfold groupOf at hp
    by_cases hs : isStepPlace t t.«at» = true
    · simp only [hs, Bool.not_true, Bool.false_eq_true, ↓reduceIte, List.mem_cons] at hp
      rcases hp with rfl | hp
      · rfl
      · exact groupBackLoop_chain t t.line.length t.«at» p hs hp
    · simp [Bool.eq_false_iff.mpr hs] at hp
      subst p
      rfl
  unfold wholeGroupOf
  refine groupOf_congr (u := memberView (memberView t p) (groupStart (memberView t p)))
    (t := memberView t (groupStart t)) rfl ?_
  change groupBackLoop (memberView t p) t.line.length p = groupStart t
  rw [groupBackLoop_congr (u := memberView t p) (t := t) rfl]
  exact hBack

/-- The member busy read covers both the live head's stored occupant and any other live member's occupant. -/
theorem groupAgentRunning_live_apart {s : State} {t : Task} {p : Int64} {a : AgentOccupant}
    {agent : AgentIdentity} (hk : s.runningAgentsKnown = true) (hm : memberStanding t p = true)
    (ha : a ∈ s.runningAgents) (hTask : a.task = t.id) (hp : a.place ≠ p) (hc : a.childrenHeld = false)
    (hLive : LiveKey s t a.place) (hRes : ReservesAt s t a.place)
    (hFree : groupAgentRunning s (memberView t p) p agent = false) :
    agentsMatch agent ⟨a.agent, a.claimAgent⟩ = false := by
  cases hMatch : agentsMatch agent ⟨a.agent, a.claimAgent⟩ with
  | false => rfl
  | true =>
    have hg := (memberStanding_parts hm).2.2.1
    have hMem := (memberStanding_parts hm).2.2.2
    have hw := (memberStanding_parts hm).2.1
    have hGroup := wholeGroupOf_memberView hMem
    have hMember (q : Int64) (hq : q ∈ groupOf t) : q ∈ wholeGroupOf (memberView t p) := by
      rw [hGroup]
      exact mem_wholeGroupOf_of_mem_groupOf hq
    have hOcc : s.runningAgents.any (fun b => b.place == a.place && (b.task == t.id && !b.childrenHeld &&
        agentsMatch agent ⟨b.agent, b.claimAgent⟩)) = true := by
      exact List.any_eq_true.2 ⟨a, ha, by simp [hTask, hc, hMatch]⟩
    have hBusy : groupAgentRunning s (memberView t p) p agent = true := by
      rcases hLive with ⟨hHead, hL⟩ | hL
      · have hLe : a.place ≤ p := by rw [hHead]; exact at_le_of_mem_groupOf hMem
        have hEarlier : a.place < p := by
          rw [Int64.le_iff_toInt_le] at hLe
          rw [Int64.lt_iff_toInt_lt]
          have hn : a.place.toInt ≠ p.toInt := fun he => hp (Int64.toInt_inj.1 he)
          omega
        have hNot : tookReport t a.place = false := by rw [hHead]; exact hL.2.2.1 hg
        have hHeadMem : a.place ∈ groupOf t := by
          obtain ⟨ps, hs⟩ := groupOf_head t
          rw [hs, hHead]
          exact List.mem_cons_self
        have hAny : s.runningAgents.any (fun b => b.place < p &&
            (b.place != p && (wholeGroupOf (memberView t p)).contains b.place && !tookReport t b.place) &&
            (b.task == t.id && !b.childrenHeld && agentsMatch agent ⟨b.agent, b.claimAgent⟩)) = true := by
          exact List.any_eq_true.2 ⟨a, ha, by
            simp [hEarlier, hp, hMember a.place hHeadMem, hNot, hTask, hc, hMatch]⟩
        unfold groupAgentRunning
        simp only [memberView, tookReport, hk, hL.1, hL.2.1, hw, beq_self_eq_true,
          Bool.true_and, Bool.not_false] at hAny ⊢
        simp only [hAny, Bool.or_true]
      · obtain ⟨_, hS, hReport, hWitness⟩ := hL
        have hpMem := hMember a.place (memberStanding_parts hS).2.2.2
        have hStep := stepAt_congr (u := memberView t p) (t := t) rfl a.place
        have hRpt : tookReport (memberView t p) a.place = false := hReport
        have hHolds (claim : String) :
            (a.place != p && (wholeGroupOf (memberView t p)).contains a.place && !tookReport (memberView t p) a.place) &&
              (stepAt (memberView t p) a.place).2 &&
              (agentsMatch agent (agentOfStep (stepAt (memberView t p) a.place).1 claim) || s.runningAgentsKnown &&
                s.runningAgents.any (fun b => b.place == a.place && (b.task == t.id && !b.childrenHeld &&
                  agentsMatch agent ⟨b.agent, b.claimAgent⟩))) = true := by
          simp [hp, hpMem, hRpt, hStep, hRes.2.1, hk, hOcc]
        unfold groupAgentRunning
        apply (Bool.or_eq_true _ _).mpr
        left
        apply (Bool.or_eq_true _ _).mpr
        rcases hWitness with ⟨r, hr, hId, hGen, hPlace⟩ | ⟨o, ho, hId, hPlace⟩
        · left
          exact List.any_eq_true.2 ⟨r, hr, by simpa [memberView, hId, hGen, hPlace] using hHolds r.claim⟩
        · right
          exact List.any_eq_true.2 ⟨o, ho, by simpa [memberView, hId, hPlace] using hHolds o.claim⟩
    exact (Bool.false_ne_true (hFree.symm.trans hBusy)).elim

end StartAgentRelease

/-- Some task of `s` with the id `id` stands at `place` with a live start that reserves an agent: an occupant of `id`
at `place` is a live start of its task. A member's occupant at another place than its task's is none. -/
def LiveId (s : State) (id : String) (place : Int64) : Prop :=
  ∃ t ∈ s.tasks, t.id = id ∧ t.«at» = place ∧ LiveTask s t ∧ Reserves s t

instance (s : State) (id : String) (place : Int64) : Decidable (LiveId s id place) := by
  unfold LiveId; infer_instance

theorem liveKeyId_of_liveId {s : State} {id : String} {p : Int64} (h : LiveId s id p) : LiveKeyId s id p := by
  obtain ⟨t, ht, hid, hp, hl, hr⟩ := h
  exact ⟨t, ht, hid, Or.inl ⟨hp.symm, hl⟩, by rw [← hp]; exact (reserves_iff_at s t).1 hr⟩

/-- Occupants of distinct live keys, including two siblings, share no agent. -/
def OccupantsApart (s : State) : Prop :=
  ∀ a ∈ s.runningAgents, ∀ b ∈ s.runningAgents, (a.task, a.place) ≠ (b.task, b.place) → a.childrenHeld = false →
    b.childrenHeld = false → LiveKeyId s a.task a.place → LiveKeyId s b.task b.place →
      agentsMatch ⟨a.agent, a.claimAgent⟩ ⟨b.agent, b.claimAgent⟩ = false

instance (s : State) : Decidable (OccupantsApart s) := by unfold OccupantsApart; infer_instance

/-- The occupants of live starts are apart, but for pairs with the task `x`: at a hand-off the record already lists
the handed task as a running step (`RunningColumn` reads a task at its step whose `step_wait` is empty), before the
core decides whether it starts or waits, so its occupant is not yet a decided start. -/
def OccupantsApartBut (s : State) (x : String) : Prop :=
  ∀ a ∈ s.runningAgents, ∀ b ∈ s.runningAgents, a.task ≠ b.task → a.task ≠ x → b.task ≠ x →
    a.childrenHeld = false → b.childrenHeld = false → LiveId s a.task a.place → LiveId s b.task b.place →
      agentsMatch ⟨a.agent, a.claimAgent⟩ ⟨b.agent, b.claimAgent⟩ = false

instance (s : State) (x : String) : Decidable (OccupantsApartBut s x) := by unfold OccupantsApartBut; infer_instance

theorem apartBut_of {s : State} (h : OccupantsApart s) (x : String) : OccupantsApartBut s x :=
  fun a ha b hb hab _ _ hac hbc hla hlb =>
    h a ha b hb (fun he => hab (Prod.mk.inj he).1) hac hbc (liveKeyId_of_liveId hla) (liveKeyId_of_liveId hlb)

/-- A pending hand-off may conflict at its own key, but not at a sibling key the hand-off can leave untouched. -/
def OccupantsApartExcept (s : State) (key : String × Int64) : Prop :=
  ∀ a ∈ s.runningAgents, ∀ b ∈ s.runningAgents, (a.task, a.place) ≠ (b.task, b.place) →
    (a.task, a.place) ≠ key → (b.task, b.place) ≠ key → a.childrenHeld = false → b.childrenHeld = false →
      LiveKeyId s a.task a.place → LiveKeyId s b.task b.place →
      agentsMatch ⟨a.agent, a.claimAgent⟩ ⟨b.agent, b.claimAgent⟩ = false

instance (s : State) (key : String × Int64) : Decidable (OccupantsApartExcept s key) := by
  unfold OccupantsApartExcept
  infer_instance

private theorem apartExcept_of {s : State} (h : OccupantsApart s) (key : String × Int64) :
    OccupantsApartExcept s key :=
  fun a ha b hb hab _ _ hac hbc hla hlb => h a ha b hb hab hac hbc hla hlb

private theorem OccupantsApartExcept.byTask {s : State} {x : String} {p : Int64}
    (h : OccupantsApartExcept s (x, p)) : OccupantsApartBut s x :=
  fun a ha b hb hab hax hbx hac hbc hla hlb =>
    h a ha b hb (fun he => hab (Prod.mk.inj he).1)
      (fun he => hax (Prod.mk.inj he).1) (fun he => hbx (Prod.mk.inj he).1) hac hbc
      (liveKeyId_of_liveId hla) (liveKeyId_of_liveId hlb)

/-- Over a whole snapshot, occupants apart are live starts apart. -/
theorem oneLiveStart_of {s : State} (h1 : RunningSnapshot s) (h2 : OccupantsApart s) : OneLiveStartPerAgent s := by
  intro t ht u hu hne hlt hrt hlu hru
  obtain ⟨a, ha, hat, hap, hac, hap', hac'⟩ := h1.fwd.2.2 t ht hlt hrt
  obtain ⟨b, hb, hbt, hbp, hbc, hbp', hbc'⟩ := h1.fwd.2.2 u hu hlu hru
  have h := h2 a ha b hb (fun he => hne (hat.symm.trans ((Prod.mk.inj he).1.trans hbt))) hac hbc
    (liveKeyId_of_liveId ⟨t, ht, hat.symm, hap.symm, hlt, hrt⟩)
    (liveKeyId_of_liveId ⟨u, hu, hbt.symm, hbp.symm, hlu, hru⟩)
  simp only [agentsMatch] at h ⊢
  rw [← hap', ← hac', ← hbp', ← hbc']
  exact h

/-! ## The contract before groups of joined steps

Before a task could stand in a group of joined steps, the contract read one occupant per task (`RunningSnapshotOld`,
`OccupantsApartOld`). Where every occupant stands at its task's place, as each task's one occupant did, the contract by
task and place is no weaker (`snapshot_old_of`, `apart_iff_old`). -/

/-- The contract before groups: occupants in strictly ascending task order, one per task, and an occupant of each live
start's task, at any place. -/
def RunningSnapshotOld (s : State) : Prop :=
  s.runningAgentsKnown = true ∧ s.runningAgents.Pairwise (fun a b => a.task < b.task) ∧
    ∀ t ∈ s.tasks, LiveTask s t → Reserves s t →
      ∃ a ∈ s.runningAgents, a.task = t.id ∧ a.childrenHeld = false ∧ Occupies a (agentOf s t)

/-- Some task of `s` with the id `id` has a live start that reserves an agent, wherever it stands. -/
def LiveIdOld (s : State) (id : String) : Prop := ∃ t ∈ s.tasks, t.id = id ∧ LiveTask s t ∧ Reserves s t

instance (s : State) (id : String) : Decidable (LiveIdOld s id) := by unfold LiveIdOld; infer_instance

/-- The apartness before groups: two occupants of distinct tasks, neither held by its children, each of a task with a
live start, share no agent. -/
def OccupantsApartOld (s : State) : Prop :=
  ∀ a ∈ s.runningAgents, ∀ b ∈ s.runningAgents, a.task ≠ b.task → a.childrenHeld = false →
    b.childrenHeld = false → LiveIdOld s a.task → LiveIdOld s b.task →
      agentsMatch ⟨a.agent, a.claimAgent⟩ ⟨b.agent, b.claimAgent⟩ = false

instance (s : State) : Decidable (OccupantsApartOld s) := by unfold OccupantsApartOld; infer_instance

/-- Every occupant stands at its task's place: one occupant per task, as before groups. -/
def AtTaskPlaces (s : State) : Prop :=
  s.runningAgents.Pairwise (fun a b => a.task ≠ b.task) ∧
    ∀ a ∈ s.runningAgents, ∀ t ∈ s.tasks, t.id = a.task → t.«at» = a.place

/-- Where each task has one occupant, the contract by task and place implies the contract by task. -/
theorem snapshot_old_of {s : State} (hone : s.runningAgents.Pairwise (fun a b => a.task ≠ b.task))
    (h : RunningSnapshot s) : RunningSnapshotOld s := by
  obtain ⟨hk, hs, hc⟩ := h.fwd
  refine ⟨hk, ?_, fun t ht hl hr => ?_⟩
  · refine (List.pairwise_and_iff.2 ⟨hs, hone⟩).imp ?_
    rintro a b ⟨h1 | ⟨h1, -⟩, h2⟩
    · exact h1
    · exact absurd h1 h2
  · obtain ⟨a, ha, hat, -, hac, hao⟩ := hc t ht hl hr
    exact ⟨a, ha, hat, hac, hao⟩

/-- Where every occupant stands at its task's place, an occupant is a live start of its task at its place just where
its task has a live start. -/
theorem liveId_iff_old {s : State} (hp : AtTaskPlaces s) {a : AgentOccupant}
    (ha : a ∈ s.runningAgents) : LiveId s a.task a.place ↔ LiveIdOld s a.task := by
  constructor
  · rintro ⟨t, ht, hid, -, hl, hr⟩
    exact ⟨t, ht, hid, hl, hr⟩
  · rintro ⟨t, ht, hid, hl, hr⟩
    exact ⟨t, ht, hid, hp.2 a ha t ht hid, hl, hr⟩

theorem liveKeyId_iff_old {s : State} (hp : AtTaskPlaces s) {a : AgentOccupant}
    (ha : a ∈ s.runningAgents) : LiveKeyId s a.task a.place ↔ LiveIdOld s a.task := by
  constructor
  · rintro ⟨t, ht, hid, hk, hr⟩
    have hat : t.«at» = a.place := hp.2 a ha t ht hid
    rcases hk with ⟨-, hl⟩ | ⟨hne, -⟩
    · exact ⟨t, ht, hid, hl, (reserves_iff_at s t).2 (hat.symm ▸ hr)⟩
    · exact absurd hat.symm hne
  · exact fun h => liveKeyId_of_liveId ((liveId_iff_old hp ha).2 h)

/-- Where every occupant stands at its task's place, the apartness by task and place is the apartness by task. -/
theorem apart_iff_old {s : State} (hp : AtTaskPlaces s) :
    OccupantsApart s ↔ OccupantsApartOld s := by
  constructor
  · intro h a ha b hb hab hac hbc hla hlb
    exact h a ha b hb (fun he => hab (Prod.mk.inj he).1) hac hbc ((liveKeyId_iff_old hp ha).2 hla)
      ((liveKeyId_iff_old hp hb).2 hlb)
  · intro h a ha b hb hab hac hbc hla hlb
    have htask : a.task ≠ b.task := by
      intro he
      obtain ⟨t, ht, hid, -, -⟩ := hla
      have h1 : t.«at» = a.place := hp.2 a ha t ht hid
      have h2 : t.«at» = b.place := hp.2 b hb t ht (hid.trans he)
      exact hab (by rw [he, ← h1, h2])
    exact h a ha b hb htask hac hbc ((liveKeyId_iff_old hp ha).1 hla) ((liveKeyId_iff_old hp hb).1 hlb)

/-- Where every occupant stands at its task's place, one per task, the contract by task and place implies the contract
before groups, and its apartness is the apartness before groups. -/
theorem inv_old_of {s : State} (hp : AtTaskPlaces s) (h1 : RunningSnapshot s) :
    RunningSnapshotOld s ∧ (OccupantsApart s ↔ OccupantsApartOld s) :=
  ⟨snapshot_old_of hp.1 h1, apart_iff_old hp⟩

/-! ## A task in no group of joined steps

A task in no group holds a start in the agent queue only by its own wait (`waitAgent`), which sets its `wait` to
`WaitAgent` at its place, and a held start of it is valid only while it waits so (`invalidAgentWait`). So while it waits
for nothing no valid held start of it stands at its place, and its liveness reads as it did before groups
(`liveTask_iff_old_of_ungrouped`); and a hand-off of it answers only at the start's own task and place
(`handoff_answer_iff_of_ungrouped`). -/

/-- A held start `invalidAgentWait` keeps, of a task that is no standing member at the wait's place, is one its task
waits for: the task's `wait` is `WaitAgent`. -/
theorem invalidAgentWait_waits {s : State} {w : AgentWaiter} (h : invalidAgentWait s w = "")
    (hm : memberStanding (s.tasks.getD (taskIndex s.tasks w.task).1 default) w.place = false) :
    (s.tasks.getD (taskIndex s.tasks w.task).1 default).wait = WaitAgent := by
  unfold invalidAgentWait at h
  rcases hti : taskIndex s.tasks w.task with ⟨ti, ok⟩
  simp only [hti] at hm
  simp only [Id.run, hti] at h ⊢
  split at h
  · exact absurd h (by decide)
  split at h
  · exact absurd h (by decide)
  split at h
  · exact absurd h (by decide)
  · next hc =>
    rw [hm] at hc
    simp only [Bool.not_false, Bool.true_and, Bool.or_eq_true, bne_iff_ne, ne_eq, not_or, Decidable.not_not] at hc
    exact hc.1

/-- In no group, a task that waits for nothing has no valid held start at its place (every wait of it there is
superseded or of another generation), so its liveness reads as before groups. -/
theorem liveTask_iff_old_of_ungrouped {s : State} {t : Task} (hd : C5Frames.DistinctTasks s) (ht : t ∈ s.tasks)
    (hg : grouped t = false) : LiveTask s t ↔ LiveTaskOld s t := by
  apply liveTask_iff_old (by simp [hg])
  rintro hw ⟨w, -, hwt, -, hv⟩
  obtain ⟨n, hn, htn⟩ := List.getElem_of_mem ht
  have hget : s.tasks.getD n default = t := by
    rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hn, htn]
    rfl
  have hidx : (taskIndex s.tasks w.task).1 = n := by
    have hx := C5Frames.taskIndex_nodup hd hn
    rw [hget, ← hwt] at hx
    rw [hx]
  have hm : memberStanding (s.tasks.getD (taskIndex s.tasks w.task).1 default) w.place = false := by
    rw [hidx, hget]
    unfold memberStanding
    rw [hg]
    simp
  have hwa := invalidAgentWait_waits hv hm
  rw [hidx, hget, hw] at hwa
  exact absurd hwa (by decide)

theorem liveTask_iff_before_reported_head_of_ungrouped {s : State} {t : Task} (hg : grouped t = false) :
    LiveTask s t ↔ t.state = TaskRunning ∧ t.agentHeldByChildren = false ∧
      ((t.wait = "" ∧ ¬ MemberWaitsAt s t) ∨
        ∃ o ∈ s.owed, o.task = t.id ∧ o.place = t.«at» ∧ o.role = (stepAt t t.«at»).1.role) := by
  constructor
  · rintro ⟨hr, hh, -, hs⟩
    exact ⟨hr, hh, hs⟩
  · rintro ⟨hr, hh, hs⟩
    exact ⟨hr, hh, fun h => Bool.noConfusion (hg.symm.trans h), hs⟩

/-- info: 'Workflow.liveTask_iff_before_reported_head_of_ungrouped' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms liveTask_iff_before_reported_head_of_ungrouped

/-- For a task in no group, the two readings of the hand-off clause's premise agree: every answer the hand-off emits is
at the handed start's task and place (`AwaitAgentRepeat.answers_at_of_ungrouped`). CHECK's condition on the
restatement of `handoff_decides_one_live_start`'s third clause. -/
theorem handoff_answer_iff_of_ungrouped (s : State) (e : Event) (he : e.kind = EventAwaitAgent)
    (hg : grouped (s.tasks.getD (taskIndex s.tasks e.agentStart.task).1 default) = false) :
    (∃ f ∈ (step s e).2, f.kind = EffectOweTask ∨ f.kind = EffectAwaitAgent) ↔
      ∃ f ∈ (step s e).2, (f.kind = EffectOweTask ∨ f.kind = EffectAwaitAgent) ∧
        f.owe.task = e.agentStart.task ∧ f.owe.place = e.agentStart.place := by
  rw [step_awaitAgent_eq he]
  constructor
  · rintro ⟨f, hf, hk⟩
    exact ⟨f, hf, hk, answers_at_of_ungrouped s e.«at» e.agentStart hg f hf hk⟩
  · rintro ⟨f, hf, hk, -⟩
    exact ⟨f, hf, hk⟩

/-- At most one live start per agent, read with the liveness before groups (`LiveTaskOld`). -/
def OneLiveStartPerAgentOld (s : State) : Prop :=
  ∀ t ∈ s.tasks, ∀ u ∈ s.tasks, t.id ≠ u.id → LiveTaskOld s t → Reserves s t → LiveTaskOld s u → Reserves s u →
    agentsMatch (agentOf s t) (agentOf s u) = false

instance (s : State) : Decidable (OneLiveStartPerAgentOld s) := by unfold OneLiveStartPerAgentOld; infer_instance

/-! ## Lists -/

namespace StartAgent

theorem agentsMatch_comm (a b : AgentIdentity) : agentsMatch a b = agentsMatch b a := by
  unfold agentsMatch
  apply Bool.eq_iff_iff.2
  simp only [Bool.or_eq_true, Bool.and_eq_true, bne_iff_ne, ne_eq, beq_iff_eq]
  constructor <;> intro h <;> rcases h with ⟨h1, h2⟩ | ⟨h1, h2⟩
  · exact Or.inl ⟨h2 ▸ h1, h2.symm⟩
  · exact Or.inr ⟨h2 ▸ h1, h2.symm⟩
  · exact Or.inl ⟨h2 ▸ h1, h2.symm⟩
  · exact Or.inr ⟨h2 ▸ h1, h2.symm⟩

/-- `put` keeps every occupant of another task or place. -/
theorem mem_put_of_ne {l : List AgentOccupant} {v x : AgentOccupant} (hx : x ∈ l)
    (hne : ¬ (x.task = v.task ∧ x.place = v.place)) : x ∈ put l v byTaskPlace := by
  unfold put
  rcases hb : binarySearchFunc l v byTaskPlace with ⟨i, found⟩
  have hf := @binarySearchFunc_found _ _ _ l v byTaskPlace
  rw [hb] at hf
  dsimp only
  cases found
  · simp only [Bool.false_eq_true, ↓reduceIte, List.mem_append, List.mem_cons]
    have : x ∈ l.take i ++ l.drop i := by rw [List.take_append_drop]; exact hx
    rcases List.mem_append.1 this with h | h
    · exact Or.inl h
    · exact Or.inr (Or.inr h)
  · simp only [↓reduceIte]
    obtain ⟨hi, heq⟩ := hf rfl
    obtain ⟨j, hj, rfl⟩ := List.mem_iff_getElem.1 hx
    by_cases hji : j = i
    · subst hji
      exfalso
      apply hne
      have := byTaskPlace_eq.1 heq
      rwa [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hj, Option.getD_some] at this
    · rw [List.mem_iff_getElem]
      exact ⟨j, by simpa using hj, by rw [List.getElem_set_ne (Ne.symm hji)]⟩

/-- `put` keeps every occupant of another task. -/
theorem mem_put_of_task_ne {l : List AgentOccupant} {v x : AgentOccupant} (hx : x ∈ l) (hne : x.task ≠ v.task) :
    x ∈ put l v byTaskPlace :=
  mem_put_of_ne hx fun h => hne h.1

/-- `put` changes the first occupant a test finds only where the test holds of the put occupant or of one of its
task and place. -/
theorem find?_put {l : List AgentOccupant} {v : AgentOccupant} {p : AgentOccupant → Bool}
    (hv : p v = false) (hp : ∀ x, x.task = v.task → x.place = v.place → p x = false) :
    (put l v byTaskPlace).find? p = l.find? p := by
  unfold put
  rcases hb : binarySearchFunc l v byTaskPlace with ⟨i, found⟩
  have hf := @binarySearchFunc_found _ _ _ l v byTaskPlace
  rw [hb] at hf
  dsimp only
  cases found
  · simp only [Bool.false_eq_true, ↓reduceIte]
    conv => rhs; rw [← List.take_append_drop i l]
    rw [List.find?_append, List.find?_append, List.find?_cons, hv]
  · simp only [↓reduceIte]
    obtain ⟨hi, heq⟩ := hf rfl
    have hli : p l[i] = false := by
      have := byTaskPlace_eq.1 heq
      rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hi, Option.getD_some] at this
      exact hp _ this.1 this.2
    rw [List.set_eq_take_append_cons_drop, if_pos hi]
    conv => rhs; rw [← List.take_append_drop i l, List.drop_eq_getElem_cons hi]
    rw [List.find?_append, List.find?_append, List.find?_cons, List.find?_cons, hv, hli]

/-- The first occupant a test finds in a list in the copy's order, where the test holds of `v` and only of occupants
of `v`'s task and place, is `v`. -/
theorem find?_unique {l : List AgentOccupant} (hl : l.Pairwise OccBefore) {v : AgentOccupant}
    (hv : v ∈ l) {p : AgentOccupant → Bool} (hpv : p v = true)
    (hp : ∀ x, p x = true → x.task = v.task ∧ x.place = v.place) : l.find? p = some v := by
  rcases h : l.find? p with _ | y
  · exact absurd hpv (by simpa using List.find?_eq_none.1 h v hv)
  · have hy := List.mem_of_find?_eq_some h
    have hpy := List.find?_some h
    obtain ⟨h1, h2⟩ := hp y hpy
    rw [unique_of_pairwise hl hy hv h1 h2]

/-- The list `forgetRunningAgent` leaves: every occupant of the task taken out, the members of a group among them
(`Stepping.lean`'s `forgetRunningAgent`; Go's, `core/workflow/agent_wait.go:77-87`). -/
def forgotten (l : List AgentOccupant) (task : String) : List AgentOccupant :=
  l.filter fun a => a.task != task

theorem forget_runningAgents (q : Stepping) (task : String) (hk : q.s.runningAgentsKnown = true) :
    (forgetRunningAgent q task).s.runningAgents = forgotten q.s.runningAgents task := by
  unfold forgetRunningAgent forgotten
  simp only [hk, Bool.not_true, Bool.false_eq_true, ↓reduceIte]
  split
  · rfl
  · rename_i h
    symm
    rw [List.filter_eq_self]
    intro a ha
    cases h' : (a.task == task)
    · simp [bne, h']
    · exact absurd (List.any_eq_true.2 ⟨a, ha, h'⟩) h

theorem forgotten_sublist (l : List AgentOccupant) (task : String) : (forgotten l task).Sublist l :=
  List.filter_sublist

theorem mem_forgotten {l : List AgentOccupant} {task : String} {x : AgentOccupant} (h : x ∈ forgotten l task) :
    x ∈ l := (forgotten_sublist l task).subset h

/-- `forgotten` holds no occupant of the task. -/
theorem forgotten_none {L : List AgentOccupant} {x : String} : ∀ y ∈ forgotten L x, y.task ≠ x := by
  intro y hy
  have := (List.mem_filter.1 hy).2
  simpa using this

theorem mem_forgotten_of_ne {l : List AgentOccupant} {task : String} {x : AgentOccupant} (hx : x ∈ l)
    (hne : x.task ≠ task) : x ∈ forgotten l task :=
  List.mem_filter.2 ⟨hx, by simpa using hne⟩

theorem find?_forgotten {l : List AgentOccupant} {task : String} {p : AgentOccupant → Bool}
    (hp : ∀ x, x.task = task → p x = false) : (forgotten l task).find? p = l.find? p := by
  unfold forgotten
  induction l with
  | nil => rfl
  | cons a l ih =>
    by_cases ha : a.task = task
    · have h1 : (a.task != task) = false := by simp [ha]
      simp only [List.filter_cons, h1, Bool.false_eq_true, ↓reduceIte, List.find?_cons, hp a ha, ih]
    · have h1 : (a.task != task) = true := by simpa using ha
      simp only [List.filter_cons, h1, ↓reduceIte, List.find?_cons, ih]

/-! ## The two answers' states -/

theorem claimOf_frame {s s' : State} (h : s'.ownArchitect = s.ownArchitect) (t : Task) (p : Int64) :
    claimOf s' t p = claimOf s t p := by
  unfold claimOf
  rw [h]

theorem startIdentity_frame {s s' : State} (hk : s'.runningAgentsKnown = s.runningAgentsKnown)
    (hr : s'.runningAgents = s.runningAgents) (t : Task) (step : LineStep) (claim : String) :
    startIdentity s' t step claim = startIdentity s t step claim := by
  unfold startIdentity
  rw [hk, hr]

/-- The occupant a free hand-off records: its task, at its place, under the agent its start runs as. -/
def handed (s : State) (t : Task) (step : LineStep) (claim : String) : AgentOccupant :=
  { task := t.id, place := t.«at», agent := (startIdentity s t step claim).planned,
    claimAgent := (startIdentity s t step claim).claim, childrenHeld := false }

/-- The busy answer's state: the task waits for its agent, its first occupant is forgotten, and the tasks owed at its
place and role are withdrawn. -/
theorem held_fields (s : State) (at_ : Core.Time) (start : Owe) (ti : Nat) (step : LineStep) (since : Core.Time)
    (hT : AwaitAgentRepeat.Takes s start ti step) (hk : s.runningAgentsKnown = true) :
    let t := s.tasks.getD ti default
    (AwaitAgentRepeat.held s at_ start ti step since).s.tasks = s.tasks.set ti { t with wait := WaitAgent } ∧
    (AwaitAgentRepeat.held s at_ start ti step since).s.runningAgents = forgotten s.runningAgents t.id ∧
    (AwaitAgentRepeat.held s at_ start ti step since).s.runningAgentsKnown = s.runningAgentsKnown ∧
    (AwaitAgentRepeat.held s at_ start ti step since).s.ownArchitect = s.ownArchitect ∧
    (AwaitAgentRepeat.held s at_ start ti step since).s.owed =
      s.owed.filter (fun o => !(o.task == t.id && o.place == t.«at» && o.role == step.role)) ∧
    (AwaitAgentRepeat.held s at_ start ti step since).s.generation = s.generation ∧
    (AwaitAgentRepeat.held s at_ start ti step since).s.openRuns = s.openRuns ∧
    (AwaitAgentRepeat.held s at_ start ti step since).s.childrenWait = s.childrenWait := by
  intro t
  have hid : t.id = start.task := by
    have h := C5Frames.taskIndex_found (show (taskIndex s.tasks start.task).2 = true by rw [hT.1])
    rw [hT.1] at h
    exact h.2.2
  have hq := forget_runningAgents (mootOwed { s, effects := [], «at» := at_ }
    (fun o => o.task == t.id && o.place == t.«at» && o.role == step.role) Core.EntrySuperseded) t.id
    (by rw [mootOwed_eq]; exact hk)
  obtain ⟨ra, hra⟩ := forgetRunningAgent_eq (mootOwed { s, effects := [], «at» := at_ }
    (fun o => o.task == t.id && o.place == t.«at» && o.role == step.role) Core.EntrySuperseded) t.id
  rw [hra, mootOwed_eq] at hq
  refine ⟨?_, ?_, ?_, ?_, held_owed s at_ start ti step since, ?_⟩
  · unfold AwaitAgentRepeat.held
    rw [waitAgent_eq, hra, mootOwed_eq]
    dsimp only
    rw [hid, hT.1]
    rfl
  · unfold AwaitAgentRepeat.held
    rw [waitAgent_eq, hra, mootOwed_eq]
    exact hq
  · unfold AwaitAgentRepeat.held
    rw [waitAgent_eq, hra, mootOwed_eq]
  · unfold AwaitAgentRepeat.held
    rw [waitAgent_eq, hra, mootOwed_eq]
  · unfold AwaitAgentRepeat.held
    rw [waitAgent_eq, hra, mootOwed_eq]
    exact ⟨rfl, rfl, rfl⟩

/-- The free non-merge answer clears the handed task's wait, owes the start, and records its occupant where it
reserves an agent. -/
theorem owes_fields (s : State) (at_ : Core.Time) (start : Owe) (ti : Nat) (step : LineStep)
    (hm : step.phase ≠ Merging) :
    let t := s.tasks.getD ti default
    let m := fun o : Owed => o.task == t.id && o.place == t.«at» && o.role == step.role
    (AwaitAgentRepeat.owes s at_ start ti step).s.tasks = putTask s.tasks ti { t with wait := "" } ∧
    (AwaitAgentRepeat.owes s at_ start ti step).s.runningAgentsKnown = s.runningAgentsKnown ∧
    (AwaitAgentRepeat.owes s at_ start ti step).s.ownArchitect = s.ownArchitect ∧
    (∃ n : Owed, n.task = t.id ∧ n.place = t.«at» ∧ n.role = step.role ∧
      (AwaitAgentRepeat.owes s at_ start ti step).s.owed = s.owed.filter (fun o => !m o) ++ [n]) ∧
    (AwaitAgentRepeat.owes s at_ start ti step).s.runningAgents =
      (if (!s.runningAgentsKnown || t.id == "" || start.claim == "" || step.owner) = true
      then s.runningAgents else put s.runningAgents (handed s t step start.claim) byTaskPlace) ∧
    (AwaitAgentRepeat.owes s at_ start ti step).s.generation = s.generation := by
  intro t m
  have hm' : (step.phase == Merging) = false := by simpa using hm
  have hte : ∀ x : Stepping, tellEnded x default = x := by
    intro x
    unfold tellEnded
    have : ((default : Notice).kind != "") = false := by decide
    simp only [this, Bool.false_eq_true, ↓reduceIte]
  let r := enterReady { s, effects := [], «at» := at_, carry := start.groupReports } t step start.claim
    start.movedBack start.report start.reason default true start.failed
  have hc : (AwaitAgentRepeat.owes s at_ start ti step).s =
      { r.s with tasks := (AwaitAgentRepeat.owes s at_ start ti step).s.tasks } := by
    change (clearOwedHandOffWait { r with carry := [] } ti 0).s = _
    unfold clearOwedHandOffWait
    dsimp only
    split <;> rfl
  refine ⟨(owes_owing s at_ start ti step hm).1, ?_⟩
  rw [hc]
  unfold r
  rw [enterReady_agent_owe { s, effects := [], «at» := at_, carry := start.groupReports } t step start.claim
    start.movedBack start.report start.reason default start.failed (by rw [hm']; rfl) (by rw [hm']; rfl)]
  simp only [hm', Bool.false_and, Bool.false_eq_true, ↓reduceIte]
  rw [hte]
  unfold rememberRunningAgent
  dsimp only
  split
  · rename_i hg
    have hg' : (!s.runningAgentsKnown || t.id == "" || start.claim == "" || step.owner) = true := by
      simpa [hm'] using hg
    rw [if_pos hg']
    exact ⟨rfl, rfl, ⟨_, rfl, rfl, rfl, rfl⟩, rfl, rfl⟩
  · rename_i hg
    have hg' : ¬ (!s.runningAgentsKnown || t.id == "" || start.claim == "" || step.owner) = true := by
      simpa [hm'] using hg
    rw [if_neg hg']
    exact ⟨rfl, rfl, ⟨_, rfl, rfl, rfl, rfl⟩, rfl, rfl⟩

/-- A free merge hand-off records no new occupant. Taking a merge drops that task's old occupant and puts it into
verifying; owing a start instead clears its wait. The other tasks and their owes stay. -/
theorem owes_merge_fields (s : State) (at_ : Core.Time) (start : Owe) (ti : Nat) (step : LineStep)
    (hm : step.phase = Merging) :
    let t := s.tasks.getD ti default
    (AwaitAgentRepeat.owes s at_ start ti step).s.runningAgentsKnown = s.runningAgentsKnown ∧
    (AwaitAgentRepeat.owes s at_ start ti step).s.runningAgents =
      (if takesMergeAtMove s t then (forgetRunningAgent { s, effects := [], «at» := at_ } t.id).s.runningAgents
       else s.runningAgents) ∧
    (AwaitAgentRepeat.owes s at_ start ti step).s.ownArchitect = s.ownArchitect ∧
    ((AwaitAgentRepeat.owes s at_ start ti step).s.tasks =
      (if (AwaitAgentRepeat.owes s at_ start ti step).effects.any (fun f => f.kind == EffectOweTask && f.owe.task == t.id)
       then putTask s.tasks ti { t with wait := "" } else s.tasks) ∨
      (AwaitAgentRepeat.owes s at_ start ti step).s.tasks =
        s.tasks.set (taskIndex s.tasks t.id).1 { t with state := TaskVerifying }) ∧
    (∀ o ∈ (AwaitAgentRepeat.owes s at_ start ti step).s.owed, o.task ≠ t.id → o ∈ s.owed) ∧
    (AwaitAgentRepeat.owes s at_ start ti step).s.generation = s.generation := by
  intro t
  have hm' : (step.phase == Merging) = true := by rw [hm]; rfl
  have hr : ∀ q : Stepping, rememberRunningAgent q t step start.claim = q := by
    intro q
    unfold rememberRunningAgent
    simp only [hm', Bool.or_true, ↓reduceIte]
  have hkept : ∀ (l : List Owed) (n : Owed),
      ∀ o ∈ l.filter (fun o => !(o.task == t.id && o.place == t.«at» && o.role == step.role)) ++ [n],
        o.task ≠ n.task → o ∈ l := by
    intro l n o ho hne
    rcases List.mem_append.1 ho with h | h
    · exact (List.mem_filter.1 h).1
    · rw [List.mem_singleton] at h
      exact absurd (congrArg Owed.task h) hne
  let r := enterReady { s, effects := [], «at» := at_, carry := start.groupReports } t step start.claim
    start.movedBack start.report start.reason default true start.failed
  let q : Stepping := { r with carry := [] }
  have hEff : (AwaitAgentRepeat.owes s at_ start ti step).effects = r.effects :=
    HandGroup.clearOwedHandOffWait_effects q ti 0
  have hTasks := HandGroup.clearOwedHandOffWait_tasks q ti 0
  change (AwaitAgentRepeat.owes s at_ start ti step).s.tasks =
    (if (r.effects.drop 0).any _ then putTask r.s.tasks ti _ else r.s.tasks) at hTasks
  simp only [List.drop_zero] at hTasks
  have hc : (AwaitAgentRepeat.owes s at_ start ti step).s =
      { r.s with tasks := (AwaitAgentRepeat.owes s at_ start ti step).s.tasks } := by
    change (clearOwedHandOffWait q ti 0).s = _
    unfold clearOwedHandOffWait
    dsimp only
    split <;> rfl
  rw [hc, hEff]
  dsimp only
  cases htk : takesMergeAtMove s (s.tasks.getD ti default)
  · have ht : (step.phase == Merging && takesMergeAtMove s t) = false := by
      show (step.phase == Merging && takesMergeAtMove s (s.tasks.getD ti default)) = false
      rw [htk, Bool.and_false]
    cases hb : ((s.tasks.getD ti default).pullState == PullRequestMerged &&
        (s.tasks.getD ti default).pullMergedIntoIssueBase)
    · -- the start owed
      have hmb : (step.phase == Merging && t.pullState == PullRequestMerged && t.pullMergedIntoIssueBase) =
          false := by
        show (step.phase == Merging && (s.tasks.getD ti default).pullState == PullRequestMerged &&
          (s.tasks.getD ti default).pullMergedIntoIssueBase) = false
        rw [hm', Bool.true_and, hb]
      have hE := enterReady_agent_owe { s, effects := [], «at» := at_, carry := start.groupReports } t step start.claim
        start.movedBack start.report start.reason default start.failed ht hmb
      have ht0 : r.s.tasks = s.tasks := by
        unfold r
        rw [hE, hr, tellEnded_spec]
        split <;> rfl
      have hTask := hTasks
      rw [ht0] at hTask
      unfold r
      rw [hE, hr, tellEnded_spec]
      simp only [htk, Bool.false_eq_true, ↓reduceIte]
      split <;> exact ⟨rfl, rfl, rfl, Or.inl hTask, fun o ho hne => hkept s.owed _ o ho hne, rfl⟩
    · -- the merge already in the issue's base
      have hmb : (step.phase == Merging && t.pullState == PullRequestMerged && t.pullMergedIntoIssueBase) =
          true := by
        show (step.phase == Merging && (s.tasks.getD ti default).pullState == PullRequestMerged &&
          (s.tasks.getD ti default).pullMergedIntoIssueBase) = true
        rw [hm', Bool.true_and, hb]
      have hE := enterReady_agent_mergedBase { s, effects := [], «at» := at_, carry := start.groupReports } t step
        start.claim start.movedBack start.report start.reason default start.failed ht hmb
      have ht0 : r.s.tasks = s.tasks := by unfold r; rw [hE, tellEnded_spec]
      have hTask := hTasks
      rw [ht0] at hTask
      unfold r
      rw [hE, tellEnded_spec]
      simp only [htk, Bool.false_eq_true, ↓reduceIte]
      exact ⟨rfl, rfl, rfl, Or.inl hTask, fun o ho _ => (List.mem_filter.1 ho).1, rfl⟩
  · -- the merge already made taken (row 5's rule)
    have ht : (step.phase == Merging && takesMergeAtMove s t) = true := by
      show (step.phase == Merging && takesMergeAtMove s (s.tasks.getD ti default)) = true
      rw [htk, hm']; rfl
    have hE := enterReady_agent_take { s, effects := [], «at» := at_, carry := start.groupReports } t step start.claim
      start.movedBack start.report start.reason default start.failed ht
    have hfr (x : Stepping) : (forgetRunningAgent x t.id).effects = x.effects := by
      obtain ⟨_, h⟩ := forgetRunningAgent_eq x t.id
      rw [h]
    have hNo : r.effects.any (fun f => f.kind == EffectOweTask && f.owe.task == (r.s.tasks.getD ti default).id) =
        false := by
      apply Bool.eq_false_iff.2
      intro h
      obtain ⟨f, hf, hk⟩ := List.any_eq_true.1 h
      have hkind : f.kind = EffectOweTask := beq_iff_eq.1 (Bool.and_eq_true.1 hk).1
      unfold r at hf
      rw [hE, takeMerge_eq, tellEnded_spec, emit_effects, hfr] at hf
      simp only [toldAt, List.nil_append, List.append_nil, List.mem_append, List.mem_singleton] at hf
      rcases hf with hm | rfl
      · exact (show EffectMoot ≠ EffectOweTask by decide) ((mem_emitted_moot hm).1.symm.trans hkind)
      · exact (show EffectTakeMerge ≠ EffectOweTask by decide) hkind
    rw [if_neg (fun h => Bool.noConfusion (hNo.symm.trans h))] at hTasks
    have hTask : (AwaitAgentRepeat.owes s at_ start ti step).s.tasks =
        s.tasks.set (taskIndex s.tasks t.id).1 { t with state := TaskVerifying } := by
      rw [hTasks]
      unfold r
      rw [hE, takeMerge_eq, tellEnded_spec, emit_eq]
      unfold forgetRunningAgent
      split <;> (try split) <;> rfl
    unfold r
    rw [hE, takeMerge_eq, tellEnded_spec, emit_eq]
    simp only [htk, ↓reduceIte]
    unfold forgetRunningAgent
    split <;> (try split) <;>
      exact ⟨rfl, rfl, rfl, Or.inr hTask, fun o ho _ => (List.mem_filter.1 ho).1, rfl⟩

/-! ## A free hand-off reads every occupant -/

/-- Where the busy read of a start finds the agent free, no occupant of another task, not held by its children,
holds that agent. -/
theorem free_apart {s : State} {t : Task} {step : LineStep} {claim : String} {i : AgentIdentity}
    (hk : s.runningAgentsKnown = true) (hid : t.id ≠ "") (hc : claim ≠ "") (hm : step.phase ≠ Merging)
    (ho : step.owner = false) (hf : agentBusyUnder s t step claim i = false) :
    ∀ b ∈ s.runningAgents, b.task ≠ t.id → b.childrenHeld = false →
      agentsMatch i ⟨b.agent, b.claimAgent⟩ = false := by
  intro b hb hbt hbc
  cases hm' : agentsMatch i ⟨b.agent, b.claimAgent⟩
  · rfl
  · exfalso
    have hR : RunsUnder s t.id i := by
      unfold RunsUnder
      rw [if_pos hk]
      exact ⟨b, hb, hbt, hbc, (sameAgent_iff _ _).2 hm'⟩
    have hB : AgentBusyUnder s t step claim i := ⟨hid, hc, hm, ho, Or.inl hR⟩
    rw [(agentBusyUnder_iff s t step claim i).1 hB] at hf
    exact Bool.noConfusion hf

/-! ## The answers keep the contract and the occupants apart -/

/-- Two places of a list whose ids are distinct hold tasks of distinct ids. -/
theorem nodup_id_ne {l : List Task} (hd : (l.map (·.id)).Nodup) {i j : Nat} (hi : i < l.length)
    (hj : j < l.length) (hij : i ≠ j) : l[i].id ≠ l[j].id := by
  have hp := List.pairwise_iff_getElem.1 hd
  rcases Nat.lt_or_gt_of_ne hij with h | h
  · have := hp i j (by simpa using hi) (by simpa using hj) h
    simpa using this
  · have := hp j i (by simpa using hj) (by simpa using hi) h
    simpa using Ne.symm this

/-- A task of a list with distinct ids, after the task at `ti` is replaced: the replacement, or a task of the list of
another id. -/
theorem set_cases {l : List Task} (hd : (l.map (·.id)).Nodup) {ti : Nat} (hti : ti < l.length) {x u : Task}
    (hu : u ∈ l.set ti x) : u = x ∨ (u ∈ l ∧ u.id ≠ (l.getD ti default).id) := by
  obtain ⟨j, hj, hjeq⟩ := List.mem_iff_getElem.1 hu
  have hjl : j < l.length := by simpa using hj
  by_cases hji : j = ti
  · subst hji
    left
    rw [← hjeq, List.getElem_set_self]
  · right
    rw [List.getElem_set_ne (Ne.symm hji)] at hjeq
    refine ⟨hjeq ▸ List.getElem_mem hjl, ?_⟩
    rw [← hjeq, List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hti, Option.getD_some]
    exact nodup_id_ne hd hjl hti hji

/-- In a list with distinct ids, the task of the id of the one at `ti` is that one. -/
theorem same_task {l : List Task} (hd : (l.map (·.id)).Nodup) {ti : Nat} (hti : ti < l.length) {u : Task}
    (hu : u ∈ l) (hut : u.id = (l.getD ti default).id) : u = l.getD ti default := by
  obtain ⟨j, hj, rfl⟩ := List.mem_iff_getElem.1 hu
  rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hti, Option.getD_some] at hut ⊢
  by_cases hji : j = ti
  · subst hji; rfl
  · exact absurd hut (nodup_id_ne hd hj hti hji)

theorem startIdentity_planned (s : State) (t : Task) (step : LineStep) (claim : String) :
    (startIdentity s t step claim).planned = (agentOfStep step claim).planned := by
  unfold startIdentity
  split
  · rfl
  · split <;> rfl

theorem startIdentity_claim_ne (s : State) (t : Task) (step : LineStep) {claim : String} (hc : claim ≠ "") :
    (startIdentity s t step claim).claim ≠ "" := by
  have hline : (agentOfStep step claim).claim ≠ "" := by
    unfold agentOfStep
    dsimp only
    split
    · exact hc
    · rename_i h
      simpa using h
  unfold startIdentity
  split
  · exact hline
  · split
    · rename_i o ho
      have := List.find?_some ho
      simp only [Bool.and_eq_true, bne_iff_ne, ne_eq] at this
      exact this.2
    · exact hline

/-- `waitAgent` changes the agent queue only in the waits of the task it holds. -/
theorem waitAgent_waits (q : Stepping) (t : Task) (step : LineStep) (start : Owe) (since : Core.Time) :
    SameWaitsBut q.s (waitAgent q t step start since).s t.id :=
  sameWaits_filter_put q.s.agentWaiters t.id _ rfl _ (fun _ _ h => waiterCmp_eq h) q.s _ rfl
    (waitAgent_agentWaiters q t step start since)

/-- The busy answer changes the agent queue only in the handed task's waits. -/
theorem held_waits (s : State) (at_ : Core.Time) (start : Owe) (ti : Nat) (step : LineStep) (since : Core.Time) :
    SameWaitsBut s (AwaitAgentRepeat.held s at_ start ti step since).s (s.tasks.getD ti default).id := by
  unfold AwaitAgentRepeat.held
  refine (SameWaitsBut.of_eq ?_ _).trans (waitAgent_waits _ _ _ _ _)
  obtain ⟨ra, hra⟩ := forgetRunningAgent_eq (mootOwed { s, effects := [], «at» := at_ }
    (fun o => o.task == (s.tasks.getD ti default).id && o.place == (s.tasks.getD ti default).«at» &&
      o.role == step.role) Core.EntrySuperseded) (s.tasks.getD ti default).id
  rw [hra, mootOwed_eq]

/-- The free answer leaves the agent queue as it was: an entry from an agent wait holds no start and withdraws none. -/
theorem owes_waits (s : State) (at_ : Core.Time) (start : Owe) (ti : Nat) (step : LineStep) :
    SameWaitsBut s (AwaitAgentRepeat.owes s at_ start ti step).s (s.tasks.getD ti default).id := by
  let r := enterReady { s, effects := [], «at» := at_, carry := start.groupReports } (s.tasks.getD ti default)
    step start.claim start.movedBack start.report start.reason default true start.failed
  have hw : r.s.agentWaiters = s.agentWaiters := enterReady_agentWaiters _ _ _ _ _ _ _ _ _
  refine SameWaitsBut.of_eq ?_ _
  change (clearOwedHandOffWait { r with carry := [] } ti 0).s.agentWaiters = s.agentWaiters
  unfold clearOwedHandOffWait
  dsimp only
  split <;> exact hw

/-- The busy answer keeps the contract and the occupants apart. Grouped hand-offs take the member queue branch,
not the task-wide wait (`core/workflow/agent_wait.go:361–382`). -/
theorem held_keeps (s : State) (at_ : Core.Time) (start : Owe) (ti : Nat) (step : LineStep) (since : Core.Time)
    (hd : C5Frames.DistinctTasks s) (hT : AwaitAgentRepeat.Takes s start ti step)
    (hSolo : grouped (s.tasks.getD ti default) = false) (hsnap : RunningSnapshot s)
    (hap : OccupantsApartExcept s (start.task, start.place))
    (hp : IdsPositive (AwaitAgentRepeat.held s at_ start ti step since).effects) :
    RunningSnapshot (AwaitAgentRepeat.held s at_ start ti step since).s ∧ OccupantsApart (AwaitAgentRepeat.held s at_ start ti step since).s := by
  have hk := hsnap.1
  have hsorted := hsnap.2.1
  have hti : ti < s.tasks.length := by
    have h := C5Frames.taskIndex_found (show (taskIndex s.tasks start.task).2 = true by rw [hT.1])
    rw [hT.1] at h
    exact h.1
  have hstep : stepAt (s.tasks.getD ti default) (s.tasks.getD ti default).«at» = (step, true) := by
    rw [hT.2.2.1]; exact hT.2.1
  have hidT : (s.tasks.getD ti default).id = start.task := by
    have h := C5Frames.taskIndex_found (show (taskIndex s.tasks start.task).2 = true by rw [hT.1])
    rw [hT.1] at h
    exact h.2.2
  obtain ⟨htasks, hra, hkk, harch, howed, hgen, hRuns, hChildren⟩ := held_fields s at_ start ti step since hT hk
  have hwt := held_waits s at_ start ti step since
  generalize hS : (AwaitAgentRepeat.held s at_ start ti step since).s = S at
    htasks hra hkk harch howed hwt hgen hRuns hChildren ⊢
  have hv0 := SameValidBut.set hgen harch htasks rfl
  have hv : SameValidBut s S (s.tasks.getD ti default).id := hv0
  have hwait : ∀ u ∈ S.tasks, u.id = (s.tasks.getD ti default).id → ¬ LiveTask S u := by
    intro u hu hut hlu
    rw [htasks] at hu
    rcases set_cases hd hti hu with rfl | ⟨-, hne⟩
    · rcases hlu.2.2.2 with ⟨hne, -⟩ | ⟨o, ho, hot, hop, hor⟩
      · have hw : ({ s.tasks.getD ti default with wait := WaitAgent } : Task).wait = WaitAgent := rfl
        rw [hw] at hne
        exact absurd hne (by decide)
      · rw [howed, List.mem_filter] at ho
        have hor' : o.role = step.role := by
          rw [hor]
          show (stepAt (s.tasks.getD ti default) (s.tasks.getD ti default).«at»).1.role = step.role
          rw [hstep]
        have hot' : o.task = (s.tasks.getD ti default).id := hot
        have hop' : o.place = (s.tasks.getD ti default).«at» := hop
        rw [hot', hop', hor'] at ho
        simp at ho
    · exact hne hut
  have hother : ∀ u ∈ S.tasks, u.id ≠ (s.tasks.getD ti default).id → u ∈ s.tasks := by
    intro u hu hut
    rw [htasks] at hu
    rcases set_cases hd hti hu with rfl | ⟨hu', -⟩
    · exact absurd rfl hut
    · exact hu'
  let id := (s.tasks.getD ti default).id
  have hkeep : ∀ u ∈ s.tasks, u.id ≠ id → u ∈ S.tasks := by
    intro u hu hne
    obtain ⟨j, hj, hju⟩ := List.mem_iff_getElem.1 hu
    have hji : j ≠ ti := by
      intro he
      subst j
      apply hne
      dsimp only [id]
      rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hj, Option.getD_some, hju]
    rw [htasks]
    exact List.mem_iff_getElem.2 ⟨j, by simpa using hj, by rw [List.getElem_set_ne (Ne.symm hji)]; exact hju⟩
  have F : EntryRowFrame s S id := by
    refine ⟨hkeep, harch, hgen, ?_, fun r _ => by rw [hRuns], hwt, hv, fun u _ h => by rwa [hChildren]⟩
    intro o ho
    rw [howed, List.mem_filter]
    change o.task ≠ (s.tasks.getD ti default).id at ho
    simp [ho]
  have hquiet : ∀ u ∈ S.tasks, u.id = id → ∀ p, ¬ LiveKey S u p := by
    intro u hu hut p hl
    rcases hl with ⟨-, hl⟩ | hm
    · exact hwait u hu hut hl
    · rw [htasks] at hu
      rcases set_cases hd hti hu with rfl | ⟨-, hne⟩
      · have hfalse : memberStanding ({ s.tasks.getD ti default with wait := WaitAgent } : Task) p = false :=
          by simp [memberStanding, WaitAgent, beq_iff_eq]
        exact Bool.noConfusion (hfalse.symm.trans hm.2.1)
      · exact hne hut
  have hagent (u : Task) (hut : u.id ≠ id) (p : Int64) :
      startIdentity S (memberView u p) (stepAt u p).1 (claimOf S u p) =
        startIdentity s (memberView u p) (stepAt u p).1 (claimOf s u p) := by
    unfold startIdentity
    rw [claimOf_frame harch, hkk, hra, find?_forgotten (fun x hx => by
      have h0 : (x.task == (memberView u p).id) = false := by
        rw [hx]
        simpa [memberView] using Ne.symm hut
      simp only [h0, Bool.false_and])]
  have hown : HeldStartsOwned S := by
    obtain ⟨w, -, -, -, -, -, he, ⟨f, hf, hfk⟩, hone, -, -⟩ :=
      AwaitAgentRepeat.held_holds s at_ start ti step since hT
    have hw0 : w.episode ≠ 0 := by rw [← he f hf hfk]; exact ne_of_gt (hp f hf)
    intro w' hw'
    by_cases hsame : w'.task = start.task
    · rw [← hS] at hw'
      rw [hone w' hw' hsame]
      exact hw0
    · have hne : w'.task ≠ id := fun he => hsame (he.trans hidT)
      exact hsnap.owned w' ((hwt w' hne).1 hw')
  have hIn (a : AgentOccupant) (ha : a ∈ S.runningAgents) : a ∈ s.runningAgents ∧ a.task ≠ id := by
    rw [hra] at ha
    exact ⟨mem_forgotten ha, forgotten_none a ha⟩
  let X : Task := { s.tasks.getD ti default with wait := WaitAgent }
  have hOldTask : s.tasks.getD ti default ∈ s.tasks := by
    rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hti, Option.getD_some]
    exact List.getElem_mem hti
  have hTaskFields {u : Task} (hu : u ∈ S.tasks) :
      ∃ v ∈ s.tasks, v.id = u.id ∧ v.line = u.line ∧ v.state = u.state ∧ v.agentHeldByChildren = u.agentHeldByChildren := by
    rw [htasks] at hu
    rcases set_cases hd hti hu with rfl | ⟨hu, _⟩
    · exact ⟨_, hOldTask, rfl, rfl, rfl, rfl⟩
    · exact ⟨u, hu, rfl, rfl, rfl, rfl⟩
  have hRetro : HeldRelease.RetroOpenOffStepPlaces S := by
    intro r hr hh t ht hi
    obtain ⟨v, hv, hId, hLine, -, -⟩ := hTaskFields ht
    rw [← isStepPlace_congr hLine]
    exact hsnap.retroPlaces r (hRuns ▸ hr) hh v hv (hId.trans hi)
  have hIds : S.tasks.map (·.id) = s.tasks.map (·.id) := by
    rw [htasks]
    exact map_id_set rfl
  have hSameLookup {x : String} (hn : x ≠ id) : taskWithId S x = taskWithId s x := by
    rw [taskWithId_eq S, taskWithId_eq s, taskIndex_map hIds]
    split
    · rename_i hf
      have hi : ti ≠ (taskIndex s.tasks x).1 := by
        intro hi
        exact hn ((C5Frames.taskIndex_found hf).2.2.symm.trans (congrArg (fun j => (s.tasks.getD j default).id) hi).symm)
      rw [htasks, List.getD_eq_getElem?_getD, List.getD_eq_getElem?_getD, List.getElem?_set_ne hi]
    · rfl
  have hOwnLookup : taskWithId S id = some X := by
    rw [taskWithId_eq, taskIndex_map hIds, show taskIndex s.tasks id = (ti, true) from C5Frames.taskIndex_nodup hd hti]
    simp only [ite_true, htasks, C5Frames.getD_set_self hti, X]
  have hOwnNotMember (p : Int64) : memberStanding X p = false := by
    simp [X, memberStanding, WaitAgent]
  have hOwnNotRevivable (p : Int64) : memberStanding { X with wait := "" } p = false := by
    have h := show grouped ({ X with wait := "" } : Task) = false from hSolo
    simp [memberStanding, h]
  let q := forgetRunningAgent (mootOwed { s, effects := [], «at» := at_ }
    (fun o => o.task == id && o.place == (s.tasks.getD ti default).«at» && o.role == step.role)
    Core.EntrySuperseded) id
  let cmp := fun a b : AgentWaiter =>
    (compare a.since b.since).then <| (compare a.task b.task).then (compare a.episode b.episode)
  have hQueueBefore : q.s.agentWaiters = s.agentWaiters := by
    unfold q
    obtain ⟨_, he⟩ := forgetRunningAgent_eq _ id
    rw [he, mootOwed_eq]
  have hUnique : HeldRelease.CurrentOwnedKeysUnique S := by
    obtain ⟨w, hQ, hKey⟩ :
        ∃ w, S.agentWaiters = put (s.agentWaiters.filter (·.task != id)) w cmp ∧ w.task = id := by
      rw [← hS]
      change ∃ w, (waitAgent q (s.tasks.getD ti default) step start since).s.agentWaiters = _ ∧ w.task = id
      refine ⟨_, ?_, ?_⟩
      · simpa only [hQueueBefore, cmp] using waitAgent_agentWaiters q (s.tasks.getD ti default) step start since
      · rfl
    have hBefore := hsnap.members.2.2.1
    unfold HeldRelease.CurrentOwnedKeysUnique at hBefore ⊢
    rw [HeldRelease.pairwise_filter_iff] at hBefore ⊢
    rw [hgen, hQ]
    apply put_pairwise_fresh cmp (hBefore.sublist List.filter_sublist)
    intro v hv
    have hn : v.task ≠ id := bne_iff_ne.1 (List.mem_filter.1 hv).2
    exact ⟨fun _ _ he => hn (he.1.trans hKey), fun _ _ he => hn (he.1.symm.trans hKey)⟩
  have hMem : SnapshotMemberClauses S := by
    have hOld := hsnap.members
    refine ⟨?_, ⟨?_, ?_⟩, hUnique, ?_, ?_, ?_, ?_⟩
    · intro a ha t ht hs
      obtain ⟨ha0, hn⟩ := hIn a ha
      rw [hSameLookup hn] at ht
      exact hOld.1 a ha0 t ht hs
    · intro w hw hvalid t ht hs o ho hot
      by_cases he : w.task = id
      · rw [he, hOwnLookup, Option.mem_toList] at ht
        rw [← Option.some.inj ht] at hs
        exact Bool.noConfusion ((hOwnNotMember w.place).symm.trans hs)
      · rw [hSameLookup he] at ht
        have ho0 : o ∈ s.owed := by rw [howed] at ho; exact (List.mem_filter.1 ho).1
        exact hOld.2.1.1 w ((hwt w he).1 hw) ((hv w he).symm ▸ hvalid) t ht hs o ho0 hot
    · intro w hw hRev o ho hot
      have ⟨_, _, t, ht, _, _⟩ := hRev
      have hl := Option.mem_toList.1 ht
      by_cases he : w.task = id
      · have hlOwn : taskWithId S w.task = some X := by rw [he, hOwnLookup]
        have htX : t = X := Option.some.inj (hl.symm.trans hlOwn)
        subst t
        have hs := (HeldRelease.revivableAfterTaskWaitClear_iff hl).1 hRev
        exact Bool.noConfusion ((hOwnNotRevivable w.place).symm.trans hs.2.2.2.2.1)
      · have hl0 : taskWithId s w.task = some t := (hSameLookup he).symm.trans hl
        have hRev0 : HeldRelease.RevivableAfterTaskWaitClear s w :=
          (HeldRelease.revivableAfterTaskWaitClear_iff hl0).2 (by
            simpa only [HeldRelease.WantsWait, claimOf_frame harch, hgen] using
              (HeldRelease.revivableAfterTaskWaitClear_iff hl).1 hRev)
        have ho0 : o ∈ s.owed := by rw [howed] at ho; exact (List.mem_filter.1 ho).1
        exact hOld.2.1.2 w ((hwt w he).1 hw) hRev0 o ho0 hot
    · intro t ht hw
      rw [htasks] at ht
      rcases set_cases hd hti ht with rfl | ⟨ho, _⟩
      · exact hSolo
      · exact hOld.2.2.2.1 t ho hw
    · intro a ha t ht
      obtain ⟨ha0, hn⟩ := hIn a ha
      rw [hSameLookup hn] at ht
      exact hOld.2.2.2.2.1 a ha0 t ht
    · intro u hu hf
      obtain ⟨v, hv, _, _, hs, he⟩ := hTaskFields hu
      exact hs ▸ hOld.2.2.2.2.2.1 v hv (he.trans hf)
    · intro u hu hn hi
      obtain ⟨v, hv, hId, _, hs, _⟩ := hTaskFields hu
      exact hs ▸ hOld.2.2.2.2.2.2 v hv (hChildren ▸ hn) (hChildren ▸ hi.trans hId.symm)
  refine ⟨RunningSnapshot.of_parts (hkk.symm ▸ hk) (by rw [hra]; exact hsorted.sublist (forgotten_sublist _ _))
    ?_ ?_ ?_ hown hMem hRetro, ?_⟩
  · intro u hu p hlu hru
    have hut : u.id ≠ id := fun h => hquiet u hu h p hlu
    obtain ⟨a, ha, hat, hap, hac, hao⟩ :=
      hsnap.2.2.1 u (hother u hu hut) p ((F.keeps.liveKey hut p).1 hlu) ((F.keeps.reservesAt u p).1 hru)
    refine ⟨a, ?_, hat, hap, hac, ?_⟩
    · rw [hra]
      exact mem_forgotten_of_ne ha (by rw [hat]; exact hut)
    · rw [hagent u hut]
      exact hao
  · intro a ha
    exact F.keeps.recorded (hIn a ha).2 (hsnap.rows a (hIn a ha).1)
  · intro a ha
    exact F.keeps.stands (hIn a ha).2 (hsnap.stands a (hIn a ha).1)
  · intro a ha b hb hab hac hbc hla hlb
    have back (x : String) (p : Int64) (h : LiveKeyId S x p) (hx : x ≠ id) : LiveKeyId s x p := by
      obtain ⟨u, hu, hux, hlu, hru⟩ := h
      have hut : u.id ≠ id := hux ▸ hx
      exact ⟨u, hother u hu hut, hux, (F.keeps.liveKey hut p).1 hlu, (F.keeps.reservesAt u p).1 hru⟩
    obtain ⟨ha₀, hax⟩ := hIn a ha
    obtain ⟨hb₀, hbx⟩ := hIn b hb
    exact hap a ha₀ b hb₀ hab (fun he => hax ((Prod.mk.inj he).1.trans hidT.symm))
      (fun he => hbx ((Prod.mk.inj he).1.trans hidT.symm)) hac hbc
      (back _ _ hla hax) (back _ _ hlb hbx)

/-- The free answer keeps the contract and the occupants apart. -/
theorem owes_keeps (s : State) (at_ : Core.Time) (start : Owe) (ti : Nat) (step : LineStep)
    (hd : C5Frames.DistinctTasks s) (hT : AwaitAgentRepeat.Takes s start ti step) (hF : AwaitAgentRepeat.Free s start ti step)
    (hm : step.phase ≠ Merging) (hsnap : RunningSnapshot s) (hap : OccupantsApartBut s start.task) :
    RunningSnapshot (AwaitAgentRepeat.owes s at_ start ti step).s ∧ OccupantsApart (AwaitAgentRepeat.owes s at_ start ti step).s := by
  obtain ⟨hk, hsorted, hcov⟩ := hsnap
  have hti : ti < s.tasks.length := by
    have h := C5Frames.taskIndex_found (show (taskIndex s.tasks start.task).2 = true by rw [hT.1])
    rw [hT.1] at h
    exact h.1
  have hstep : stepAt (s.tasks.getD ti default) (s.tasks.getD ti default).«at» = (step, true) := by
    rw [hT.2.2.1]; exact hT.2.1
  have hclaim : claimOf s (s.tasks.getD ti default) (s.tasks.getD ti default).«at» = start.claim := by
    rw [hT.2.2.1]; exact hT.2.2.2.2.2.2.1
  have hfree : agentBusyUnder s (s.tasks.getD ti default) step start.claim
      (startIdentity s (s.tasks.getD ti default) step start.claim) = false := hF
  have hsame : ∀ u ∈ s.tasks, u.id = (s.tasks.getD ti default).id → u = s.tasks.getD ti default :=
    fun u hu hut => same_task hd hti hu hut
  have hidT : (s.tasks.getD ti default).id = start.task := by
    have h := C5Frames.taskIndex_found (show (taskIndex s.tasks start.task).2 = true by rw [hT.1])
    rw [hT.1] at h
    exact h.2.2
  obtain ⟨htasks, hkk, harch, ⟨n, hnt, hnp, hnr, howed⟩, hra, hgen⟩ := owes_fields s at_ start ti step hm
  have hwo := owes_waits s at_ start ti step
  generalize hS : (AwaitAgentRepeat.owes s at_ start ti step).s = S at htasks hkk harch howed hra hwo hgen
  generalize htdef : s.tasks.getD ti default = t at hstep hclaim hfree hsame hnt hnp hnr howed hra hidT hwo
  have hv : SameValidBut s S t.id := SameValidBut.of_eq hgen htasks harch t.id
  have hlive : ∀ u : Task, u.id ≠ t.id → (LiveTask S u ↔ LiveTask s u) := by
    intro u hut
    unfold LiveTask
    have : (∃ o ∈ S.owed, o.task = u.id ∧ o.place = u.«at» ∧ o.role = (stepAt u u.«at»).1.role) ↔
        (∃ o ∈ s.owed, o.task = u.id ∧ o.place = u.«at» ∧ o.role = (stepAt u u.«at»).1.role) := by
      rw [howed]
      constructor
      · rintro ⟨o, ho, h1, h2, h3⟩
        rcases List.mem_append.1 ho with ho' | ho'
        · exact ⟨o, (List.mem_filter.1 ho').1, h1, h2, h3⟩
        · rw [List.mem_singleton] at ho'
          subst ho'
          exact absurd (h1.symm.trans hnt) hut
      · rintro ⟨o, ho, h1, h2, h3⟩
        refine ⟨o, List.mem_append_left _ (List.mem_filter.2 ⟨ho, ?_⟩), h1, h2, h3⟩
        have : (o.task == t.id) = false := by rw [h1]; simpa using hut
        show (!(o.task == t.id && o.place == t.«at» && o.role == step.role)) = true
        rw [this]; rfl
    rw [this, waitsAt_iff hwo hv hut]
  have hres : ∀ u : Task, Reserves S u ↔ Reserves s u := by
    intro u
    unfold Reserves
    rw [claimOf_frame harch]
  have hliveId : ∀ x p, x ≠ t.id → LiveId S x p → LiveId s x p := by
    rintro x p hx ⟨u, hu, hux, hup, hlu, hru⟩
    rw [htasks] at hu
    have hut : u.id ≠ t.id := hux ▸ hx
    exact ⟨u, hu, hux, hup, (hlive u hut).1 hlu, (hres u).1 hru⟩
  rw [hk] at hra
  by_cases hg : (t.id == "" || start.claim == "" || step.owner) = true
  · -- the step reserves no agent: no occupant is recorded
    simp only [Bool.not_true, Bool.false_or, hg, ↓reduceIte] at hra
    have hnores : ¬ Reserves S t := by
      rintro ⟨h1, -, h3, h4, h5, -⟩
      rw [hstep] at h4 h5
      simp only at h4 h5
      rw [claimOf_frame harch, hclaim] at h3
      simp [h1, h3, h4, h5] at hg
    have hagent : ∀ u : Task, agentOf S u = agentOf s u := by
      intro u
      unfold agentOf
      rw [claimOf_frame harch, startIdentity_frame hkk hra]
    refine ⟨⟨by rw [hkk]; exact hk, by rw [hra]; exact hsorted, ?_⟩, ?_⟩
    · intro u hu hlu hru
      rw [htasks] at hu
      by_cases hut : u.id = t.id
      · exact absurd (hsame u hu hut ▸ hru) hnores
      · obtain ⟨a, ha, hat, hap, hac, hao⟩ := hcov u hu ((hlive u hut).1 hlu) ((hres u).1 hru)
        exact ⟨a, by rw [hra]; exact ha, hat, hap, hac, by rw [hagent u]; exact hao⟩
    · intro a ha b hb hab hac hbc hla hlb
      rw [hra] at ha hb
      have back : ∀ x p, LiveId S x p → LiveId s x p ∧ x ≠ start.task := by
        intro x p hx
        by_cases hxt : x = t.id
        · exfalso
          obtain ⟨u, hu, hux, -, -, hru⟩ := hx
          rw [htasks] at hu
          exact hnores (hsame u hu (hux.trans hxt) ▸ hru)
        · exact ⟨hliveId x p hxt hx, hidT ▸ hxt⟩
      exact hap a ha b hb hab (back _ _ hla).2 (back _ _ hlb).2 hac hbc (back _ _ hla).1 (back _ _ hlb).1
  · -- the occupant is recorded
    simp only [Bool.not_true, Bool.false_or, hg, Bool.false_eq_true, ↓reduceIte] at hra
    simp only [Bool.or_eq_true, beq_iff_eq, not_or] at hg
    obtain ⟨⟨hid, hc⟩, ho⟩ := hg
    have ho' : step.owner = false := by simpa using ho
    have hsorted' : S.runningAgents.Pairwise OccBefore := by
      rw [hra]; exact put_pairwise_occ hsorted _
    have hvmem : handed s t step start.claim ∈ S.runningAgents := by rw [hra]; exact mem_put_self _ _ _
    have honly : ∀ x ∈ S.runningAgents, x.task = t.id → x.place = t.«at» → x = handed s t step start.claim :=
      fun x hx hxt hxp => unique_of_pairwise hsorted' hx hvmem hxt hxp
    have hmemL : ∀ x ∈ S.runningAgents, x.task ≠ t.id → x ∈ s.runningAgents := by
      intro x hx hxt
      rw [hra] at hx
      rcases mem_put hx with h | rfl
      · exact h
      · exact absurd rfl hxt
    -- an occupant of `t` that is a live start stands at `t`'s place
    have hatPlace : ∀ x p, x = t.id → LiveId S x p → p = t.«at» := by
      rintro x p hxt ⟨u, hu, hux, hup, -, -⟩
      rw [htasks] at hu
      rw [← hup, hsame u hu (hux.trans hxt)]
    have hagent : ∀ u : Task, u.id ≠ t.id → agentOf S u = agentOf s u := by
      intro u hut
      unfold agentOf startIdentity
      rw [claimOf_frame harch, hkk, hra]
      have hv0 : ((handed s t step start.claim).task == u.id) = false := by
        show (t.id == u.id) = false
        simpa using Ne.symm hut
      rw [find?_put (by simp only [hv0, Bool.false_and]) (fun x hx _ => by
        have h0 : (x.task == u.id) = false := by rw [hx]; exact hv0
        simp only [h0, Bool.false_and])]
    have hagentT : Occupies (handed s t step start.claim) (agentOf S t) := by
      unfold agentOf
      rw [hstep, claimOf_frame harch, hclaim]
      unfold startIdentity
      rw [hkk, hk]
      simp only [Bool.not_true, Bool.false_eq_true, ↓reduceIte]
      rw [find?_unique hsorted' hvmem (p := fun o => o.task == t.id && o.place == t.«at» && o.claimAgent != "")
        (by simp [handed, startIdentity_claim_ne s t step hc])
        (fun x hx => by simp only [Bool.and_eq_true, beq_iff_eq] at hx; exact hx.1)]
      exact ⟨startIdentity_planned s t step start.claim, rfl⟩
    have hvfree := free_apart hk hid hc hm ho' hfree
    refine ⟨⟨by rw [hkk]; exact hk, hsorted', ?_⟩, ?_⟩
    · intro u hu hlu hru
      rw [htasks] at hu
      by_cases hut : u.id = t.id
      · rw [hsame u hu hut]
        exact ⟨_, hvmem, rfl, rfl, rfl, hagentT⟩
      · obtain ⟨a, ha, hat, hap, hac, hao⟩ := hcov u hu ((hlive u hut).1 hlu) ((hres u).1 hru)
        refine ⟨a, ?_, hat, hap, hac, by rw [hagent u hut]; exact hao⟩
        rw [hra]; exact mem_put_of_task_ne ha (by rw [hat]; exact hut)
    · intro a ha b hb hab hac hbc hla hlb
      by_cases hat : a.task = t.id
      · rw [honly a ha hat (hatPlace _ _ hat hla)]
        have hbt : b.task ≠ t.id := fun h => hab (hat.trans h.symm)
        exact hvfree b (hmemL b hb hbt) hbt hbc
      · by_cases hbt : b.task = t.id
        · rw [honly b hb hbt (hatPlace _ _ hbt hlb), agentsMatch_comm]
          exact hvfree a (hmemL a ha hat) hat hac
        · exact hap a (hmemL a ha hat) b (hmemL b hb hbt) hab (hidT ▸ hat) (hidT ▸ hbt) hac hbc
            (hliveId _ _ hat hla) (hliveId _ _ hbt hlb)

/-- The free answer at a merge keeps the contract and leaves every occupant of a live start apart, whatever the other
tasks at a merge under the same agent: the handed task reserves no agent, and every other task's live start, its
reservation and its agent are the input's. -/
theorem owes_merge_keeps (s : State) (at_ : Core.Time) (start : Owe) (ti : Nat) (step : LineStep)
    (hd : C5Frames.DistinctTasks s) (hT : AwaitAgentRepeat.Takes s start ti step) (hm : step.phase = Merging)
    (hsnap : RunningSnapshot s) (hap : OccupantsApartBut s start.task) :
    RunningSnapshot (AwaitAgentRepeat.owes s at_ start ti step).s ∧
      OccupantsApart (AwaitAgentRepeat.owes s at_ start ti step).s := by
  obtain ⟨hk, hsorted, hcov⟩ := hsnap
  have hfound := C5Frames.taskIndex_found (show (taskIndex s.tasks start.task).2 = true by rw [hT.1])
  rw [hT.1] at hfound
  have hti : ti < s.tasks.length := hfound.1
  have hidT : (s.tasks.getD ti default).id = start.task := hfound.2.2
  have hstep : stepAt (s.tasks.getD ti default) (s.tasks.getD ti default).«at» = (step, true) := by
    rw [hT.2.2.1]; exact hT.2.1
  have hsame : ∀ u ∈ s.tasks, u.id = (s.tasks.getD ti default).id → u = s.tasks.getD ti default :=
    fun u hu hut => same_task hd hti hu hut
  have hidx : (taskIndex s.tasks (s.tasks.getD ti default).id).1 = ti := by rw [hidT, hT.1]
  obtain ⟨hkk, hra, harch, htasks, howed, hgen⟩ := owes_merge_fields s at_ start ti step hm
  have hwo := owes_waits s at_ start ti step
  generalize hS : (AwaitAgentRepeat.owes s at_ start ti step).s = S at hkk hra harch htasks howed hwo hgen
  rw [hidx] at htasks
  generalize htdef : s.tasks.getD ti default = t at hidT hstep hsame htasks howed hwo
  have hv : SameValidBut s S t.id := by
    rcases htasks with h | h
    · exact SameValidBut.of_eq hgen h harch t.id
    · have hX : (s.tasks.getD ti default).id = ({ t with state := TaskVerifying } : Task).id := by rw [htdef]
      have h' := SameValidBut.set hgen harch h hX
      exact h'
  -- a task of the answer is the handed one, at its merge, or a task of the input of another id
  have hcases : ∀ u ∈ S.tasks, (u.id = t.id ∧ stepAt u u.«at» = (step, true)) ∨ (u ∈ s.tasks ∧ u.id ≠ t.id) := by
    intro u hu
    rcases htasks with h | h <;> rw [h] at hu
    · by_cases hut : u.id = t.id
      · exact Or.inl ⟨hut, by rw [hsame u hu hut]; exact hstep⟩
      · exact Or.inr ⟨hu, hut⟩
    · rcases set_cases hd hti hu with rfl | ⟨hu', hne⟩
      · exact Or.inl ⟨rfl, hstep⟩
      · exact Or.inr ⟨hu', htdef ▸ hne⟩
  have hnores : ∀ u ∈ S.tasks, u.id = t.id → ¬ Reserves S u := by
    rintro u hu hut ⟨-, -, -, -, h5, -⟩
    rcases hcases u hu with ⟨-, hs⟩ | ⟨-, hne⟩
    · rw [hs] at h5; exact h5 hm
    · exact hne hut
  have hlive : ∀ u : Task, u.id ≠ t.id → LiveTask S u → LiveTask s u := by
    rintro u hut ⟨h1, h2, hr, ⟨h3, h4⟩ | ⟨o, ho, hot, hop, hor⟩⟩
    · exact ⟨h1, h2, hr, Or.inl ⟨h3, fun hw => h4 ((waitsAt_iff hwo hv hut).2 hw)⟩⟩
    · exact ⟨h1, h2, hr, Or.inr ⟨o, howed o ho (hot ▸ hut), hot, hop, hor⟩⟩
  have hres : ∀ u : Task, Reserves S u ↔ Reserves s u := by
    intro u
    unfold Reserves
    rw [claimOf_frame harch]
  have hagent : ∀ u : Task, agentOf S u = agentOf s u := by
    intro u
    unfold agentOf
    rw [claimOf_frame harch, startIdentity_frame hkk hra]
  refine ⟨⟨by rw [hkk]; exact hk, by rw [hra]; exact hsorted, ?_⟩, ?_⟩
  · intro u hu hlu hru
    rcases hcases u hu with ⟨hut, -⟩ | ⟨hu', hut⟩
    · exact absurd hru (hnores u hu hut)
    · obtain ⟨a, ha, hat, hap, hac, hao⟩ := hcov u hu' (hlive u hut hlu) ((hres u).1 hru)
      exact ⟨a, by rw [hra]; exact ha, hat, hap, hac, by rw [hagent u]; exact hao⟩
  · intro a ha b hb hab hac hbc hla hlb
    rw [hra] at ha hb
    have back : ∀ x p, LiveId S x p → LiveId s x p ∧ x ≠ start.task := by
      rintro x p ⟨u, hu, hux, hup, hlu, hru⟩
      rcases hcases u hu with ⟨hut, -⟩ | ⟨hu', hut⟩
      · exact absurd hru (hnores u hu hut)
      · exact ⟨⟨u, hu', hux, hup, hlive u hut hlu, (hres u).1 hru⟩, by rw [← hux, ← hidT]; exact hut⟩
    exact hap a ha b hb hab (back _ _ hla).2 (back _ _ hlb).2 hac hbc (back _ _ hla).1 (back _ _ hlb).1

/-- The free answer keeps the contract and the occupants apart, at a merge or any other step. -/
theorem owes_answer_keeps (s : State) (at_ : Core.Time) (start : Owe) (ti : Nat) (step : LineStep)
    (hd : C5Frames.DistinctTasks s) (hT : AwaitAgentRepeat.Takes s start ti step)
    (hF : AwaitAgentRepeat.Free s start ti step) (hsnap : RunningSnapshot s) (hap : OccupantsApartBut s start.task) :
    RunningSnapshot (AwaitAgentRepeat.owes s at_ start ti step).s ∧
      OccupantsApart (AwaitAgentRepeat.owes s at_ start ti step).s := by
  by_cases hm : step.phase = Merging
  · exact owes_merge_keeps s at_ start ti step hd hT hm hsnap hap
  · exact owes_keeps s at_ start ti step hd hT hF hm hsnap hap

/-! ## A group's hand-off, read with no premise on the ids held before it

A group's hand-off (`handGroup`) enters each member it has not started (`handMembers`). `HandAny` reads what the
entries change as `HandGroupFacts`' `Only` does, without `Only`'s premise that every held start of the task has an id
already given (`Rows.IdsBelowOf`): a held start of the task at a place no entry writes stays where no id the entries
mint is its episode; and every start the entries answer (`owe_task`, `await_agent`) is a start of the task at a place
they write. The names ending `_any` are these readings. -/

theorem drop_append_length {α : Type} (l1 l2 : List α) : (l1 ++ l2).drop l1.length = l2 := by
  induction l1 with
  | nil => rfl
  | cons a l ih => exact ih

/-- Effects numbered one after another (`Numbered`), each with an id above 0, have distinct ids: the first id above
0 puts the last id before them at or above 0, and then none wraps (`room_of_positive`). The statement and proof of
`SettleAttest.numbered_pairwise`, which this file does not import. -/
theorem ids_apart {L : Int64} {m : List Effect} (h : Rows.EnterExact.Numbered L m) (hp : ∀ e ∈ m, 0 < e.id) :
    m.Pairwise (fun f g => f.id ≠ g.id) := by
  rcases m with _ | ⟨e0, rest⟩
  · exact List.Pairwise.nil
  have hid : e0.id = L + 1 := h 0 (by simp)
  have h0 : 0 ≤ L.toInt := by
    have hpos := Int64.lt_iff_toInt_lt.1 (hp e0 List.mem_cons_self)
    rw [hid] at hpos
    simp only [Int64.toInt_zero] at hpos
    rcases toInt_add_one_cases L with h2 | ⟨-, h2⟩ <;> omega
  have hb := Rows.EnterExact.room_of_positive h0 h hp
  rw [List.pairwise_iff_getElem]
  intro i j hi hj hij he
  have e1 := h i hi
  have e2 := h j hj
  rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hi, Option.getD_some] at e1
  rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hj, Option.getD_some] at e2
  have t1 := Rows.EnterExact.toInt_add_ofNat L (i + 1) h0 (by omega)
  have t2 := Rows.EnterExact.toInt_add_ofNat L (j + 1) h0 (by omega)
  have he' := congrArg Int64.toInt (e1.symm.trans (he.trans e2))
  rw [t1, t2] at he'
  omega

theorem _root_.Workflow.HandGroup.OnlyMemberOccupants.find?_eq
    {before after : List AgentOccupant} {x : String} {P : Int64 → Prop}
    (h : HandGroup.OnlyMemberOccupants before after x P) {pred : AgentOccupant → Bool}
    (hp : ∀ a, a.task = x → P a.place → pred a = false) : after.find? pred = before.find? pred := by
  obtain ⟨edits, hEdits, rfl⟩ := h
  induction edits generalizing before with
  | nil => rfl
  | cons edit tail ih =>
    obtain ⟨hPlace, hOccupant⟩ := hEdits edit List.mem_cons_self
    have hHead : (HandGroup.applyMemberOccupantEdit x before edit).find? pred = before.find? pred := by
      unfold HandGroup.applyMemberOccupantEdit
      cases hEdit : edit.2 with
      | none =>
        rw [List.find?_filter]
        apply congrArg (fun f : AgentOccupant → Bool => before.find? f)
        funext a
        cases hKey : (a.task == x && a.place == edit.1)
        · rfl
        · simp only [Bool.and_eq_true, beq_iff_eq] at hKey
          rw [hp a hKey.1 (hKey.2.symm ▸ hPlace)]
          rfl
      | some v =>
        obtain ⟨ht, hAt, -⟩ := hOccupant _ hEdit
        change (put before v byTaskPlace).find? pred = before.find? pred
        exact find?_put (hp v ht (hAt.symm ▸ hPlace)) fun a ha hp' =>
          hp a (ha.trans ht) ((hp'.trans hAt).symm ▸ hPlace)
    exact (ih (fun e he => hEdits e (List.mem_cons_of_mem _ he))).trans hHead

theorem _root_.Workflow.HandGroup.OnlyMemberOccupants.pairwise
    {before after : List AgentOccupant} {x : String} {P : Int64 → Prop}
    (h : HandGroup.OnlyMemberOccupants before after x P) (ho : before.Pairwise OccBefore) :
    after.Pairwise OccBefore := by
  obtain ⟨edits, hEdits, rfl⟩ := h
  clear hEdits
  induction edits generalizing before with
  | nil => exact ho
  | cons edit tail ih =>
    apply ih
    unfold HandGroup.applyMemberOccupantEdit
    cases edit.2 with
    | none => exact ho.sublist List.filter_sublist
    | some v => exact put_pairwise_occ ho v

/-- A held start `invalidAgentWait` keeps is of the state's generation. -/
theorem generation_of_valid {s : State} {w : AgentWaiter} (h : invalidAgentWait s w = "") :
    w.generation = s.generation := by
  unfold invalidAgentWait at h
  simp only [Id.run] at h
  split at h
  · exact absurd h (by decide)
  · next hc => simpa using hc

/-- What a group's hand-off changes from `q` to `out`: only the places `p` of the task `x` with `P p`. -/
structure HandAny (q out : Stepping) (x : String) (P : Int64 → Prop) : Prop where
  tasks : out.s.tasks = q.s.tasks
  known : out.s.runningAgentsKnown = q.s.runningAgentsKnown
  architect : out.s.ownArchitect = q.s.ownArchitect
  generation : out.s.generation = q.s.generation
  grows : ∃ new : List Effect, out.effects = q.effects ++ new
  other : ∀ w : AgentWaiter, w.task ≠ x → (w ∈ out.s.agentWaiters ↔ w ∈ q.s.agentWaiters)
  keep : ∀ w ∈ q.s.agentWaiters, ¬ P w.place →
    (∀ f ∈ out.effects.drop q.effects.length, f.id ≠ w.episode) → w ∈ out.s.agentWaiters
  owed : ∀ o : Owed, ¬ (o.task = x ∧ P o.place) → (o ∈ out.s.owed ↔ o ∈ q.s.owed)
  agents : HandGroup.OnlyMemberOccupants q.s.runningAgents out.s.runningAgents x P
  answers : ∀ f ∈ out.effects.drop q.effects.length, (f.kind = EffectOweTask ∨ f.kind = EffectAwaitAgent) →
    f.owe.task = x ∧ P f.owe.place

theorem HandAny.of_only {q out : Stepping} {x : String} {P : Int64 → Prop} (h : HandGroup.Only q out x P)
    (new : List Effect) (he : out.effects = q.effects ++ new)
    (ha : ∀ f ∈ new, (f.kind = EffectOweTask ∨ f.kind = EffectAwaitAgent) → f.owe.task = x ∧ P f.owe.place) :
    HandAny q out x P := by
  have hd : out.effects.drop q.effects.length = new := by rw [he]; exact drop_append_length _ _
  refine ⟨h.tasks, h.known, h.architect, h.generation, ⟨new, he⟩, fun w hw => h.waiters w fun h' => hw h'.1,
    fun w hw hp _ => (h.waiters w fun h' => hp h'.2).2 hw, h.owed, h.agents, ?_⟩
  rw [hd]
  exact ha

theorem HandAny.refl (q : Stepping) (x : String) (P : Int64 → Prop) : HandAny q q x P :=
  HandAny.of_only (HandGroup.Only.refl q x P) [] (List.append_nil _).symm fun _ hf => absurd hf List.not_mem_nil

theorem HandAny.mono {q out : Stepping} {x : String} {P Q : Int64 → Prop} (h : HandAny q out x P)
    (hPQ : ∀ p, P p → Q p) : HandAny q out x Q := by
  exact ⟨h.tasks, h.known, h.architect, h.generation, h.grows, h.other,
    fun w hw hq hf => h.keep w hw (fun hp => hq (hPQ _ hp)) hf,
    fun o ho => h.owed o fun h' => ho ⟨h'.1, hPQ _ h'.2⟩,
    h.agents.mono hPQ,
    fun f hf hk => ⟨(h.answers f hf hk).1, hPQ _ (h.answers f hf hk).2⟩⟩

theorem HandAny.trans {q r out : Stepping} {x : String} {P Q : Int64 → Prop} (h1 : HandAny q r x P)
    (h2 : HandAny r out x Q) : HandAny q out x (fun p => P p ∨ Q p) := by
  obtain ⟨n1, e1⟩ := h1.grows
  obtain ⟨n2, e2⟩ := h2.grows
  have d1 : r.effects.drop q.effects.length = n1 := by rw [e1]; exact drop_append_length _ _
  have d2 : out.effects.drop r.effects.length = n2 := by rw [e2]; exact drop_append_length _ _
  have d : out.effects.drop q.effects.length = n1 ++ n2 := by
    rw [e2, e1, List.append_assoc]; exact drop_append_length _ _
  refine ⟨h2.tasks.trans h1.tasks, h2.known.trans h1.known, h2.architect.trans h1.architect,
    h2.generation.trans h1.generation, ⟨n1 ++ n2, by rw [e2, e1, List.append_assoc]⟩,
    fun w hw => (h2.other w hw).trans (h1.other w hw), ?_,
    fun o ho => (h2.owed o fun h => ho ⟨h.1, Or.inr h.2⟩).trans (h1.owed o fun h => ho ⟨h.1, Or.inl h.2⟩),
    h1.agents.trans h2.agents, ?_⟩
  · intro w hw hp hf
    rw [d] at hf
    refine h2.keep w (h1.keep w hw (fun h => hp (Or.inl h)) ?_) (fun h => hp (Or.inr h)) ?_
    · rw [d1]; exact fun f hf' => hf f (List.mem_append_left _ hf')
    · rw [d2]; exact fun f hf' => hf f (List.mem_append_right _ hf')
  · intro f hf hk
    rw [d] at hf
    rcases List.mem_append.1 hf with hf | hf
    · have h := h1.answers f (by rw [d1]; exact hf) hk
      exact ⟨h.1, Or.inl h.2⟩
    · have h := h2.answers f (by rw [d2]; exact hf) hk
      exact ⟨h.1, Or.inr h.2⟩

theorem HandAny.trans' {q r out : Stepping} {x : String} {P : Int64 → Prop} (h1 : HandAny q r x P)
    (h2 : HandAny r out x P) : HandAny q out x P :=
  (h1.trans h2).mono fun _ h => h.elim id id

private theorem handAny_notice (st : Stepping) (n : Notice) {x : String} {P : Int64 → Prop} :
    HandAny st (emit st { (default : Effect) with kind := EffectNotice, notice := n }).2 x P := by
  refine HandAny.of_only (HandGroup.only_emit _ _) _ (emit_effects _ _) fun f hf hk => ?_
  rw [List.mem_singleton] at hf
  subst f
  exact absurd hk (not_answer_of (k := EffectNotice) rfl (by decide) (by decide))

theorem handAny_tellEnded (st : Stepping) (n : Notice) {x : String} {P : Int64 → Prop} :
    HandAny st (tellEnded st n) x P := by
  unfold tellEnded
  split
  · exact handAny_notice _ _
  · exact HandAny.refl _ _ _

theorem handAny_rowsIf (X : Stepping) (t : Task) (step : LineStep) {x : String} {P : Int64 → Prop} :
    HandAny X (Rows.EnterExact.rowsIf X t step) x P := by
  obtain ⟨rows, h⟩ := Rows.EnterExact.rowsIf_eq X t step
  exact HandAny.of_only (HandGroup.only_rowsIf X t step) [] (by rw [h, List.append_nil])
    fun _ hf => absurd hf List.not_mem_nil

theorem handAny_mootOwed (st : Stepping) (m : Owed → Bool) (by_ : Core.Withdrawal) {x : String} {P : Int64 → Prop}
    (hm : ∀ o, m o = true → o.task = x ∧ P o.place) : HandAny st (mootOwed st m by_) x P :=
  HandAny.of_only (HandGroup.only_mootOwed st m by_ hm)
    (emitted (mootOf st.s.issue by_) st.s.lastEffect (st.s.owed.filter m)) (by rw [mootOwed_eq])
    fun _ hf hk => absurd hk (not_answer_of (mem_emitted_moot hf).1 (by decide) (by decide))

theorem handAny_owe (st : Stepping) (kind : EffectKind) (o : Owe) :
    HandAny st (owe st kind o) o.task (· = o.place) :=
  HandAny.of_only (HandGroup.only_owe st kind o) (owedEffects st.s kind (st.s.lastEffect + 1) o) (by rw [owe_eq])
    fun f hf hk => by
      simp only [owedEffects, List.mem_cons, List.mem_nil_iff, or_false] at hf
      rcases hf with rfl | rfl
      · exact ⟨rfl, rfl⟩
      · exact absurd hk (not_answer_of (k := EffectOpen) rfl (by decide) (by decide))

theorem handAny_remember (st : Stepping) (t : Task) (step : LineStep) (claim : String) :
    HandAny st (rememberRunningAgent st t step claim) t.id (· = t.«at») := by
  obtain ⟨ra, h⟩ := Rows.EnterExact.remember_eq st t step claim
  exact HandAny.of_only (HandGroup.only_remember st t step claim) [] (by rw [h, List.append_nil])
    fun _ hf => absurd hf List.not_mem_nil

/-- `waitMember` holds the member's start in the agent queue by (Since, task, episode), its episode the id of the
`await_agent` it emits: every other held start whose episode no id it mints is stays. -/
theorem handAny_waitMember (q : Stepping) (t : Task) (place : Int64) (step : LineStep) (start : Owe)
    (since : Core.Time) : HandAny q (waitMember q t place step start since) t.id (· = place) := by
  have hans : ∀ f ∈ (waitMember q t place step start since).effects.drop q.effects.length,
      (f.kind = EffectOweTask ∨ f.kind = EffectAwaitAgent) → f.owe.task = t.id ∧ f.owe.place = place := by
    intro f hf hk
    unfold waitMember at hf
    simp only [Id.run_pure] at hf
    rw [Rows.EnterExact.mootAgentMember_spec] at hf
    dsimp only [emit] at hf
    simp only [List.append_assoc] at hf
    rw [drop_append_length] at hf
    simp only [List.mem_append, List.mem_cons, List.mem_nil_iff, or_false] at hf
    rcases hf with hf | rfl | rfl
    · obtain ⟨w, -, -, -, hfe⟩ := Rows.EnterExact.waitWithdrawals_spec _ _ _ _ _ _ f hf
      have hfk : f.kind = EffectMoot := by rw [hfe]
      exact absurd hk (not_answer_of hfk (by decide) (by decide))
    · exact ⟨rfl, rfl⟩
    · exact absurd hk (not_answer_of (k := EffectOpen) rfl (by decide) (by decide))
  obtain ⟨ms, aa, op, w, he, -, hs, hw, hwt, -, -, haa⟩ := HandGroup.waitMember_parts q t place step start since
  have hdrop : (waitMember q t place step start since).effects.drop q.effects.length = ms ++ [aa] ++ [op] := by
    rw [he]; simp only [List.append_assoc]; exact drop_append_length _ _
  refine ⟨by rw [hs], by rw [hs], by rw [hs], by rw [hs], ⟨ms ++ [aa] ++ [op], by rw [he]; simp only [List.append_assoc]⟩,
    ?_, ?_, fun o _ => by rw [hs],
    by rw [hs]; exact HandGroup.forgetMember_onlyOccupants q t.id place, hans⟩
  · intro w' hw'
    rw [hw]
    constructor
    · intro h
      rcases mem_put h with h | rfl
      · exact (List.mem_filter.1 h).1
      · exact absurd hwt hw'
    · intro h
      refine mem_put_keep (List.mem_filter.2 ⟨h, by simp [hw']⟩) fun he' => hw' ((waiterCmp_eq he').trans hwt)
  · intro w' hw' hp hf
    rw [hw]
    have hp' : (w'.place == place) = false := by simpa using hp
    refine mem_put_keep (List.mem_filter.2 ⟨hw', by simp [hp']⟩) fun he' => ?_
    have hep : w'.episode = w.episode := by
      simp only [HandGroup.waitCmp, Ordering.then_eq_eq, Std.compare_eq_iff_eq] at he'
      exact he'.2.2
    exact hf aa (by rw [hdrop]; simp) (by rw [haa, hep])

theorem handAny_readyRest (X : Stepping) (t : Task) (step : LineStep) (claim : String) (mb : Bool) (c : Handoff)
    (reason : String) (ended : Notice) (fa : Bool) (fd : FailedInput) :
    HandAny X (HandGroup.readyRest X t step claim mb c reason ended fa fd) t.id (· = t.«at») := by
  unfold HandGroup.readyRest
  dsimp only
  refine HandAny.trans' ?_ (handAny_tellEnded _ _)
  refine HandAny.trans' ?_ (handAny_remember _ _ _ _)
  refine HandAny.trans' ?_ (handAny_owe _ _ _)
  split
  · exact HandAny.of_only (HandGroup.Only.of_eq rfl rfl rfl rfl rfl rfl rfl rfl rfl) [] (List.append_nil _).symm
      fun _ hf => absurd hf List.not_mem_nil
  · exact HandAny.of_only (HandGroup.Only.of_eq rfl rfl rfl rfl rfl rfl rfl rfl rfl) [] (List.append_nil _).symm
      fun _ hf => absurd hf List.not_mem_nil

theorem handAny_memberBusy (q : Stepping) (t : Task) (p : Int64) (mb : Bool) (c : Handoff) (reason : String)
    (told : Notice) (fd : FailedInput) :
    HandAny q (Rows.EnterExact.memberBusyBlock q t p mb c reason told fd) t.id (· = p) := by
  unfold Rows.EnterExact.memberBusyBlock
  dsimp only
  refine HandAny.trans' ?_ (handAny_tellEnded _ _)
  refine HandAny.trans' ?_ (handAny_waitMember _ _ _ _ _ _)
  refine HandAny.trans' (handAny_rowsIf _ _ _) (handAny_mootOwed _ _ _ ?_)
  intro o ho
  simp only [Bool.and_eq_true, beq_iff_eq] at ho
  exact ⟨ho.1.1, ho.1.2⟩

/-- A member's entry from a hand-off changes only its own place. -/
theorem handAny_enterMember (q : Stepping) (t : Task) (p : Int64) (mb : Bool) (c : Handoff) (reason : String)
    (told : Notice) (fd : FailedInput) (hp : isStepPlace t p = true) :
    HandAny q (enterMember q t p mb c reason told true fd) t.id (· = p) := by
  have hm := (isStepPlace_eq_true hp).2.2
  rw [Rows.EnterExact.enterMember_cases]
  by_cases ha : ((stepAt t p).1.phase == Accepting) = true
  · rw [if_pos ha]
    dsimp only
    split
    · exact handAny_tellEnded _ _
    · refine HandAny.trans' ?_ (handAny_notice _ _)
      refine HandAny.trans' ?_ (handAny_tellEnded _ _)
      exact HandAny.of_only (HandGroup.Only.of_eq rfl rfl rfl rfl rfl rfl rfl rfl rfl) [] (List.append_nil _).symm
        fun _ hf => absurd hf List.not_mem_nil
  · rw [if_neg ha]
    by_cases hbz : memberBusy q.s (memberView t p) (stepAt t p).1 (claimOf q.s (memberView t p) p) = true
    · rw [if_pos hbz]
      exact handAny_memberBusy q t p mb c reason told fd
    · rw [if_neg hbz, HandGroup.enterReady_split _ _ _ _ _ _ _ _ _ _ hm]
      refine HandAny.trans' ?_ (handAny_readyRest _ _ _ _ _ _ _ _ _ _)
      refine HandAny.trans' (HandAny.of_only (HandGroup.only_readyHead q (memberView t p) (stepAt t p).1 true
        (Or.inl rfl)) [] (List.append_nil _).symm fun _ hf => absurd hf List.not_mem_nil) (handAny_mootOwed _ _ _ ?_)
      intro o ho
      simp only [Bool.and_eq_true, beq_iff_eq] at ho
      exact ⟨ho.1.1, ho.1.2⟩

/-- A group's hand-off over the places `ps` changes only those places. -/
theorem handAny_handMembers (ti : Nat) (start : Owe) :
    ∀ (ps : List Int64) (st : Stepping), (∀ p ∈ ps, isStepPlace (st.s.tasks.getD ti default) p = true) →
      HandAny st (handMembers ti start ps st) (st.s.tasks.getD ti default).id (· ∈ ps)
  | [], st, _ => HandAny.refl _ _ _
  | p :: ps, st, hs => by
    simp only [handMembers]
    split
    · exact (handAny_handMembers ti start ps st fun r hr => hs r (List.mem_cons_of_mem _ hr)).mono
        fun r hr => List.mem_cons_of_mem _ hr
    · have hsp := hs p List.mem_cons_self
      have h1 := handAny_enterMember st (st.s.tasks.getD ti default) p start.movedBack start.report start.reason
        default start.failed hsp
      have ht := h1.tasks
      have h2 := handAny_handMembers ti start ps (enterMember st (st.s.tasks.getD ti default) p start.movedBack
        start.report start.reason default true start.failed) fun r hr => by
          rw [ht]; exact hs r (List.mem_cons_of_mem _ hr)
      rw [ht] at h2
      exact (h1.trans h2).mono fun r hr => by
        rcases hr with rfl | hr
        · exact List.mem_cons_self
        · exact List.mem_cons_of_mem _ hr

/-- The first member a hand-off reaches, then the rest. -/
theorem handMembers_cons (ti : Nat) (start : Owe) (p : Int64) (ps : List Int64) (st : Stepping) :
    handMembers ti start (p :: ps) st = handMembers ti start ps
      (if memberStarted st.s (st.s.tasks.getD ti default) p = true then st
      else enterMember st (st.s.tasks.getD ti default) p start.movedBack start.report start.reason default true
        start.failed) := by
  by_cases h : memberStarted st.s (st.s.tasks.getD ti default) p = true
  · rw [if_pos h]
    simp only [handMembers, h, ↓reduceIte]
  · have h' : memberStarted st.s (st.s.tasks.getD ti default) p = false := by simpa using h
    rw [if_neg h]
    simp only [handMembers, h', Bool.false_eq_true, ↓reduceIte]

/-- A busy member's entry from a hand-off holds at most one start at the member's place: the one whose `await_agent`
it emits. -/
theorem busy_wait_id (q : Stepping) (t : Task) (p : Int64) (mb : Bool) (c : Handoff) (reason : String)
    (told : Notice) (fd : FailedInput) (ha : (stepAt t p).1.phase ≠ Accepting)
    (hbusy : memberBusy q.s (memberView t p) (stepAt t p).1 (claimOf q.s (memberView t p) p) = true) :
    ∀ w0 ∈ (enterMember q t p mb c reason told true fd).s.agentWaiters, w0.task = t.id → w0.place = p →
      ∃ f ∈ (enterMember q t p mb c reason told true fd).effects.drop q.effects.length, f.id = w0.episode := by
  have ha' : ¬ ((stepAt t p).1.phase == Accepting) = true := fun h => ha (beq_iff_eq.1 h)
  rw [Rows.EnterExact.enterMember_cases, if_neg ha', if_pos hbusy]
  unfold Rows.EnterExact.memberBusyBlock
  dsimp only
  have hMX := Rows.EnterExact.mints_trans (Rows.EnterExact.mints_rowsIf q (memberView t p) (stepAt t p).1)
    (Rows.EnterExact.mints_mootOwed (Rows.EnterExact.rowsIf q (memberView t p) (stepAt t p).1)
      (fun o => o.task == t.id && o.place == p && o.role == (stepAt t p).1.role) Core.EntrySuperseded)
  generalize mootOwed (Rows.EnterExact.rowsIf q (memberView t p) (stepAt t p).1)
      (fun o => o.task == t.id && o.place == p && o.role == (stepAt t p).1.role) Core.EntrySuperseded = X
    at hMX ⊢
  obtain ⟨nX, hXe, -⟩ := hMX
  obtain ⟨ms, aa, op, w, hWe, -, -, hWw, -, -, -, haa⟩ := HandGroup.waitMember_parts X t p (stepAt t p).1
    (Rows.EnterExact.memberWaitOwe q t p mb c reason fd X.carry) X.«at»
  intro w0 hw0 h0t h0p
  rw [HandGroup.tell_waiters, hWw] at hw0
  rcases mem_put hw0 with h | rfl
  · have h2 := (List.mem_filter.1 h).2
    simp [h0t, h0p] at h2
  · refine ⟨aa, ?_, haa⟩
    rw [tellEnded_spec]
    dsimp only
    rw [hWe, hXe]
    simp only [List.append_assoc]
    rw [drop_append_length]
    simp

private theorem forIn_map_acc {α β : Type} (g : β → β) (f : α → β → Id (ForInStep β))
    (h : ∀ a b, f a (g b) = match f a b with
      | .done v => .done (g v)
      | .yield v => .yield (g v)) :
    ∀ (xs : List α) (b : β), forIn xs (g b) f = g (forIn xs b f)
  | [], _ => rfl
  | a :: xs, b => by
    rw [List.forIn_cons, List.forIn_cons, h]
    cases he : f a b with
    | done => rfl
    | yield v => exact forIn_map_acc g f h xs v

private theorem endOverRuns_carry (q : Stepping) (scope : OpenRun → Bool) (c : List GroupReport) :
    endOverRuns { q with carry := c } none scope = { endOverRuns q none scope with carry := c } := by
  let putCarry := fun (b : Stepping × List OpenRun) => ({ b.1 with carry := c }, b.2)
  unfold endOverRuns
  simp only [Id.run_bind]
  have hLoop : (forIn q.s.openRuns (putCarry (q, [])) _ : Id (Stepping × List OpenRun)) =
      putCarry (forIn q.s.openRuns (q, []) _) := by
    apply forIn_map_acc
    rintro r ⟨b, kept⟩
    dsimp only [putCarry, Id.run, pure, bind]
    split
    · rfl
    split
    · rfl
    split <;> simp only [mootOwed_eq, emit_eq, putCarry] <;> rfl
  rw [hLoop]
  dsimp only [putCarry]
  split <;> rfl

private theorem handGroupPreflight_carry (q : Stepping) (t : Task) (ps : List Int64) (c : List GroupReport) :
    handGroupPreflight { q with carry := c } t ps = { handGroupPreflight q t ps with carry := c } := by
  unfold handGroupPreflight
  dsimp only
  rw [endOverRuns_carry]
  split
  · simp only [mootOwed_eq]
  · rfl

private theorem handGroup_prepared_out (q : Stepping) (ti : Nat) (start : Owe) :
    let t := q.s.tasks.getD ti default
    let ps := groupOf t
    let pre := handGroupPreflight q t ps
    let a := if start.report == default && start.groupReports.isEmpty then
      { start with report := completedWork pre.s t } else start
    let prepared := handGroupPreflight { q with carry := a.groupReports } t ps
    (handGroup q ti start).out =
      (clearOwedHandOffWait { handMembers ti a ps prepared with carry := [] } ti prepared.effects.length).out := by
  dsimp only
  rw [HandGroup.handGroup_out, handGroupPreflight_carry]

private theorem preflight_no_worker_answer (q : Stepping) (t : Task) (ps : List Int64) (hq : q.effects = [])
    {f : Effect} (hf : f ∈ (handGroupPreflight q t ps).effects) :
    ¬ (f.kind = EffectOweTask ∨ f.kind = EffectAwaitAgent) := by
  let isAnswer := fun g : Effect => g.kind == EffectOweTask || g.kind == EffectAwaitAgent
  have he := (HandGroup.handGroupPreflight_retires q t ps).count isAnswer
    (fun g hg => by simp [isAnswer, hg, EffectMoot, EffectOweTask, EffectAwaitAgent])
    (fun g hg => by simp [isAnswer, hg, EffectEndStep, EffectOweTask, EffectAwaitAgent])
  change (handGroupPreflight q t ps).effects.countP isAnswer = q.effects.countP isAnswer at he
  rw [hq, List.countP_nil] at he
  have hn := List.countP_eq_zero.1 he f hf
  rintro (h | h) <;> simp [isAnswer, h] at hn

/-- A group's hand-off keeps the loader's contract after clearing an owed worker's task wait. It keeps the occupants
of live starts but the handed task's apart, and
leaves every occupant of a live start apart where they were apart before, and where it answers the start it is handed
(an `owe_task` or an `await_agent` at the task's place). `hnone` is `awaitAgent`'s check before the hand-off: no held
start of the task at its place, of the state's generation, with an episode, is valid. `hpos` is the copy's id contract
on the ids the hand-off mints. The hand-off admits only a running task (`core/workflow/agent_wait.go:361–365`). -/
theorem group_keeps (q : Stepping) (hq : q.effects = []) (start : Owe) (ti : Nat)
    (hd : C5Frames.DistinctTasks q.s) (hti : ti < q.s.tasks.length) (hg : grouped (q.s.tasks.getD ti default) = true)
    (hrun : (q.s.tasks.getD ti default).state = TaskRunning)
    (hnone : ∀ w ∈ q.s.agentWaiters, w.generation = q.s.generation → w.task = (q.s.tasks.getD ti default).id →
      w.place = (q.s.tasks.getD ti default).«at» → w.episode ≠ 0 → invalidAgentWait q.s w ≠ "")
    (hsnap : RunningSnapshot q.s)
    (hapKey : OccupantsApartExcept q.s ((q.s.tasks.getD ti default).id, (q.s.tasks.getD ti default).«at»))
    (hpos : let t := q.s.tasks.getD ti default
      let ps := groupOf t
      let pre := handGroupPreflight q t ps
      ∀ f ∈ (handMembers ti start ps pre).effects.drop pre.effects.length, 0 < f.id) :
    let t := q.s.tasks.getD ti default
    let ps := groupOf t
    let pre := handGroupPreflight q t ps
    let out := clearOwedHandOffWait { handMembers ti start ps pre with carry := [] } ti pre.effects.length
    RunningSnapshot out.s ∧ OccupantsApartBut out.s (q.s.tasks.getD ti default).id ∧
      ((∃ f ∈ out.effects.drop pre.effects.length, (f.kind = EffectOweTask ∨ f.kind = EffectAwaitAgent) ∧
          f.owe.task = (q.s.tasks.getD ti default).id ∧ f.owe.place = (q.s.tasks.getD ti default).«at») →
        OccupantsApart out.s) ∧
      (OccupantsApart q.s → OccupantsApart out.s) := by
  have hap := hapKey.byTask
  obtain ⟨hk, hsorted, hcov⟩ := hsnap
  have hidx : taskIndex q.s.tasks (q.s.tasks.getD ti default).id = (ti, true) := C5Frames.taskIndex_nodup hd hti
  have htmem : q.s.tasks.getD ti default ∈ q.s.tasks := by
    rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hti, Option.getD_some]
    exact List.getElem_mem hti
  have hsame : ∀ u ∈ q.s.tasks, u.id = (q.s.tasks.getD ti default).id → u = q.s.tasks.getD ti default :=
    fun u hu hut => same_task hd hti hu hut
  have hs0 : isStepPlace (q.s.tasks.getD ti default) (q.s.tasks.getD ti default).«at» = true :=
    isStepPlace_of_grouped hg
  have hspAll : ∀ p ∈ groupOf (q.s.tasks.getD ti default), isStepPlace (q.s.tasks.getD ti default) p = true :=
    fun p hp => mem_groupOf_isStepPlace hs0 hp
  -- the ids the hand-off mints are distinct
  obtain ⟨more, hmore, -, hnum, -⟩ := HandGroup.mints_handMembers ti start _ q hspAll
  rw [hq, List.nil_append] at hmore
  have hpw : more.Pairwise (fun f g => f.id ≠ g.id) := ids_apart hnum (by rw [← hmore]; exact hpos)
  -- the first member, then the rest
  rw [HandGroup.groupOf_eq_cons hs0, handMembers_cons] at hpos hmore ⊢
  generalize htdef : q.s.tasks.getD ti default = t at hg hnone hap hpos hmore hidx htmem hsame hs0 hspAll ⊢
  generalize hX : (if memberStarted q.s t t.«at» = true then q
    else enterMember q t t.«at» start.movedBack start.report start.reason default true start.failed) = st1
    at hpos hmore ⊢
  have hA1 : HandAny q st1 t.id (· = t.«at») := by
    rw [← hX]
    split
    · exact HandAny.refl _ _ _
    · exact handAny_enterMember q t t.«at» _ _ _ _ _ hs0
  have ht1 : st1.s.tasks = q.s.tasks := hA1.tasks
  have hnot : t.«at» ∉ groupAfter t t.«at» := HandGroup.at_not_mem_groupAfter t
  have hrest : ∀ p ∈ groupAfter t t.«at», isStepPlace (st1.s.tasks.getD ti default) p = true := by
    intro p hp
    rw [ht1, htdef]
    exact hspAll p (by rw [HandGroup.groupOf_eq_cons hs0]; exact List.mem_cons_of_mem _ hp)
  have hA2 := handAny_handMembers ti start (groupAfter t t.«at») st1 hrest
  have hD2 := HandGroup.handMembers_adds ti start (groupAfter t t.«at») st1 hrest
  rw [ht1, htdef] at hA2 hD2
  generalize handMembers ti start (groupAfter t t.«at») st1 = out at hA2 hD2 hpos hmore ⊢
  have hA := hA1.trans hA2
  obtain ⟨n1, e1⟩ := hA1.grows
  obtain ⟨n2, e2⟩ := hA2.grows
  rw [hq, List.nil_append] at e1
  have hd2 : out.effects.drop st1.effects.length = n2 := by rw [e2]; exact drop_append_length _ _
  have hmn : more = n1 ++ n2 := by rw [← hmore, e2, e1]
  have hcross : ∀ f ∈ n1, ∀ g ∈ n2, f.id ≠ g.id := by
    have h := hpw
    rw [hmn] at h
    exact (List.pairwise_append.1 h).2.2
  have hpos2 : ∀ g ∈ n2, 0 < g.id := fun g hg' => hpos g (by rw [e2]; exact List.mem_append_right _ hg')
  -- every other task as it was
  have hSt : out.s.tasks = q.s.tasks := hA.tasks
  have hSk : out.s.runningAgentsKnown = q.s.runningAgentsKnown := hA.known
  have hSa : out.s.ownArchitect = q.s.ownArchitect := hA.architect
  have hSg : out.s.generation = q.s.generation := hA.generation
  have hAgents := hA.agents
  have hwt : SameWaitsBut q.s out.s t.id := fun w hw => hA.other w hw
  have hv : SameValidBut q.s out.s t.id := SameValidBut.of_eq hSg hSt hSa t.id
  have hlive : ∀ u : Task, u.id ≠ t.id → (LiveTask out.s u ↔ LiveTask q.s u) := by
    intro u hut
    unfold LiveTask
    have : (∃ o ∈ out.s.owed, o.task = u.id ∧ o.place = u.«at» ∧ o.role = (stepAt u u.«at»).1.role) ↔
        (∃ o ∈ q.s.owed, o.task = u.id ∧ o.place = u.«at» ∧ o.role = (stepAt u u.«at»).1.role) := by
      constructor
      · rintro ⟨o, ho, h1, h2, h3⟩
        exact ⟨o, (hA.owed o fun h => hut (h1.symm.trans h.1)).1 ho, h1, h2, h3⟩
      · rintro ⟨o, ho, h1, h2, h3⟩
        exact ⟨o, (hA.owed o fun h => hut (h1.symm.trans h.1)).2 ho, h1, h2, h3⟩
    rw [this, waitsAt_iff hwt hv hut]
  have hres : ∀ u : Task, Reserves out.s u ↔ Reserves q.s u := by
    intro u
    unfold Reserves
    rw [claimOf_frame hSa]
  have hagent : ∀ u : Task, u.id ≠ t.id → agentOf out.s u = agentOf q.s u := by
    intro u hut
    unfold agentOf startIdentity
    rw [claimOf_frame hSa, hSk, hAgents.find?_eq
      (pred := fun o => o.task == u.id && o.place == u.«at» && o.claimAgent != "") (fun a ha _ => by
        have hk : (a.task == u.id) = false := by rw [ha]; simpa using Ne.symm hut
        simp only [hk, Bool.false_and])]
  have hkeepA : ∀ a ∈ q.s.runningAgents, a.task ≠ t.id → a ∈ out.s.runningAgents :=
    fun a ha hat => (hAgents.mem_iff a fun h => hat h.1).2 ha
  have hbackA : ∀ a ∈ out.s.runningAgents, a.task ≠ t.id → a ∈ q.s.runningAgents :=
    fun a ha hat => (hAgents.mem_iff a fun h => hat h.1).1 ha
  have hsortS : out.s.runningAgents.Pairwise OccBefore := hAgents.pairwise hsorted
  have hother : ∀ u ∈ out.s.tasks, u.id ≠ t.id → u ∈ q.s.tasks := fun u hu _ => by rw [← hSt]; exact hu
  have hself : ∀ u ∈ out.s.tasks, u.id = t.id → u = t := fun u hu hut => hsame u (by rw [← hSt]; exact hu) hut
  have hliveId : ∀ x p, x ≠ t.id → (LiveId out.s x p ↔ LiveId q.s x p) := by
    intro x p hx
    constructor
    · rintro ⟨u, hu, hux, hup, hlu, hru⟩
      have hut : u.id ≠ t.id := by rw [hux]; exact hx
      exact ⟨u, hother u hu hut, hux, hup, (hlive u hut).1 hlu, (hres u).1 hru⟩
    · rintro ⟨u, hu, hux, hup, hlu, hru⟩
      have hut : u.id ≠ t.id := by rw [hux]; exact hx
      exact ⟨u, by rw [hSt]; exact hu, hux, hup, (hlive u hut).2 hlu, (hres u).2 hru⟩
  have hLiveT : ∀ p, LiveId out.s t.id p → p = t.«at» ∧ LiveTask out.s t ∧ Reserves out.s t := by
    rintro p ⟨u, hu, hux, hup, hlu, hru⟩
    have hu' := hself u hu hux
    rw [hu'] at hup hlu hru
    exact ⟨hup.symm, hlu, hru⟩
  have hapBut : OccupantsApartBut out.s t.id := by
    intro a ha b hb hab hax hbx hac hbc hla hlb
    exact hap a (hbackA a ha hax) b (hbackA b hb hbx) hab hax hbx hac hbc ((hliveId _ _ hax).1 hla)
      ((hliveId _ _ hbx).1 hlb)
  -- the contract and the apartness, from what holds of the task's own start
  have hsnapOf : (LiveTask out.s t → Reserves out.s t → ∃ a ∈ out.s.runningAgents, a.task = t.id ∧
      a.place = t.«at» ∧ a.childrenHeld = false ∧ Occupies a (agentOf out.s t)) → RunningSnapshot out.s := by
    intro hT
    refine ⟨by rw [hSk]; exact hk, hsortS, fun u hu hlu hru => ?_⟩
    by_cases hut : u.id = t.id
    · rw [hself u hu hut] at hlu hru ⊢
      exact hT hlu hru
    · obtain ⟨a, ha, hat, hap', hac, hao⟩ := hcov u (hother u hu hut) ((hlive u hut).1 hlu) ((hres u).1 hru)
      exact ⟨a, hkeepA a ha (by rw [hat]; exact hut), hat, hap', hac, by rw [hagent u hut]; exact hao⟩
  have hapartOf : (∀ a ∈ out.s.runningAgents, a.task = t.id → a.childrenHeld = false →
      LiveId out.s a.task a.place → ∀ b ∈ out.s.runningAgents, b.task ≠ t.id → b.childrenHeld = false →
        LiveId out.s b.task b.place → agentsMatch ⟨a.agent, a.claimAgent⟩ ⟨b.agent, b.claimAgent⟩ = false) →
      OccupantsApart out.s := by
    intro hH a ha b hb hab hac hbc hla hlb
    by_cases hat : a.task = t.id
    · exact hH a ha hat hac hla b hb (fun h => hab (hat.trans h.symm)) hbc hlb
    · by_cases hbt : b.task = t.id
      · rw [agentsMatch_comm]
        exact hH b hb hbt hbc hlb a ha (fun h => hab (h.trans hbt.symm)) hac hla
      · exact hapBut a ha b hb hab hat hbt hac hbc hla hlb
  -- the rest of the group leaves the task's own place as the first member's entry left it
  obtain ⟨-, -, hDw, -⟩ := hD2
  have hpl : ∀ {p : Int64}, p ∈ groupAfter t t.«at» → p ≠ t.«at» := fun hp he => hnot (he ▸ hp)
  have hownH : ∀ o : Owed, o.place = t.«at» → (o ∈ out.s.owed ↔ o ∈ st1.s.owed) :=
    fun o hop => hA2.owed o fun h => hpl h.2 hop
  have hagentsH : ∀ a : AgentOccupant, a.task = t.id → a.place = t.«at» →
      (a ∈ out.s.runningAgents ↔ a ∈ st1.s.runningAgents) :=
    fun a _ ha => hA2.agents.mem_iff a fun h => hpl h.2 ha
  have hagentH : agentOf out.s t = agentOf st1.s t := by
    unfold agentOf startIdentity
    rw [claimOf_frame hA2.architect, hA2.known, hA2.agents.find?_eq
      (pred := fun o => o.task == t.id && o.place == t.«at» && o.claimAgent != "") (fun a _ ha => by
        have hk : (a.place == t.«at») = false := by simpa using hpl ha
        simp only [hk, Bool.and_false, Bool.false_and])]
  have hvalid2 : ∀ w, invalidAgentWait out.s w = invalidAgentWait st1.s w :=
    fun w => HandGroup.invalidAgentWait_congr hA2.generation hA2.tasks hA2.architect w
  have hwaitsDown : MemberWaitsAt out.s t → MemberWaitsAt st1.s t := by
    rintro ⟨w, hw, hwt', hwp, hwv⟩
    rcases hDw w hw with h | h
    · exact ⟨w, h, hwt', hwp, by rw [← hvalid2]; exact hwv⟩
    · exact absurd hwp (hpl h.2)
  have hwaitsUp : ∀ w ∈ st1.s.agentWaiters, w.task = t.id → w.place = t.«at» → invalidAgentWait st1.s w = "" →
      (∀ g ∈ n2, g.id ≠ w.episode) → MemberWaitsAt out.s t := by
    intro w hw hwt' hwp hwv hfresh
    exact ⟨w, hA2.keep w hw (fun h => hpl h hwp) (by rw [hd2]; exact hfresh), hwt', hwp,
      by rw [hvalid2]; exact hwv⟩
  by_cases hms : memberStarted q.s t t.«at» = true
  · -- the first member was started: the hand-off passes it, and its start stands as it stood
    rw [if_pos hms] at hX
    subst st1
    have hWaits : MemberWaitsAt out.s t ↔ MemberWaitsAt q.s t := by
      refine ⟨hwaitsDown, fun ⟨w, hw, hwt', hwp, hwv⟩ => hwaitsUp w hw hwt' hwp hwv fun g hg' he => ?_⟩
      have he0 : w.episode = 0 := by
        by_cases hne : w.episode = 0
        · exact hne
        · exact absurd hwv (hnone w hw (generation_of_valid hwv) hwt' hwp hne)
      have h := hpos2 g hg'
      rw [he, he0] at h
      exact Int64.lt_irrefl h
    have hLive : LiveTask out.s t ↔ LiveTask q.s t := by
      unfold LiveTask
      have ho : (∃ o ∈ out.s.owed, o.task = t.id ∧ o.place = t.«at» ∧ o.role = (stepAt t t.«at»).1.role) ↔
          (∃ o ∈ q.s.owed, o.task = t.id ∧ o.place = t.«at» ∧ o.role = (stepAt t t.«at»).1.role) := by
        constructor
        · rintro ⟨o, ho, h1, h2, h3⟩
          exact ⟨o, (hownH o h2).1 ho, h1, h2, h3⟩
        · rintro ⟨o, ho, h1, h2, h3⟩
          exact ⟨o, (hownH o h2).2 ho, h1, h2, h3⟩
      rw [ho, hWaits]
    refine ⟨hsnapOf fun hlt hrt => ?_, hapBut, ?_, fun hapF => hapartOf ?_⟩
    · obtain ⟨a, ha, hat, hap', hac, hao⟩ := hcov t htmem (hLive.1 hlt) ((hres t).1 hrt)
      exact ⟨a, (hagentsH a hat hap').2 ha, hat, hap', hac, by rw [hagentH]; exact hao⟩
    · rintro ⟨f, hf, hk', -, hfp⟩
      rw [e2, hq, List.nil_append] at hf
      exact absurd hfp (hpl (hA2.answers f (by rw [hd2]; exact hf) hk').2)
    · intro a ha hat hac hla b hb hbt hbc hlb
      rw [hat] at hla
      obtain ⟨hpa, hlt, hrt⟩ := hLiveT _ hla
      exact hapF a ((hagentsH a hat hpa).1 ha) b (hbackA b hb hbt) (fun h => hbt (h.symm.trans hat)) hac hbc
        ⟨t, htmem, hat.symm, hpa.symm, hLive.1 hlt, (hres t).1 hrt⟩ ((hliveId _ _ hbt).1 hlb)
  · -- the first member is entered
    rw [if_neg hms] at hX
    have hm : (stepAt t t.«at»).1.phase ≠ Merging := (isStepPlace_eq_true hs0).2.2
    have hmem : t.«at» ∈ groupOf t := by rw [HandGroup.groupOf_eq_cons hs0]; exact List.mem_cons_self
    have hquiet : ¬ (LiveTask out.s t ∧ Reserves out.s t) →
        RunningSnapshot out.s ∧ OccupantsApartBut out.s t.id ∧
          ((∃ f ∈ out.effects, (f.kind = EffectOweTask ∨ f.kind = EffectAwaitAgent) ∧ f.owe.task = t.id ∧
            f.owe.place = t.«at») → OccupantsApart out.s) ∧ (OccupantsApart q.s → OccupantsApart out.s) := by
      intro hX
      have hH : ∀ a ∈ out.s.runningAgents, a.task = t.id → a.childrenHeld = false →
          LiveId out.s a.task a.place → ∀ b ∈ out.s.runningAgents, b.task ≠ t.id → b.childrenHeld = false →
            LiveId out.s b.task b.place → agentsMatch ⟨a.agent, a.claimAgent⟩ ⟨b.agent, b.claimAgent⟩ = false := by
        intro a _ hat _ hla
        rw [hat] at hla
        exact absurd ⟨(hLiveT _ hla).2.1, (hLiveT _ hla).2.2⟩ hX
      exact ⟨hsnapOf fun hlt hrt => absurd ⟨hlt, hrt⟩ hX, hapBut, fun _ => hapartOf hH, fun _ => hapartOf hH⟩
    rcases HandGroup.enterMember_at q t t.«at» start.movedBack start.report start.reason default true start.failed hm
      with ⟨hacc, -⟩ | ⟨hna, hbusy, -, hnoOwe, -⟩ | ⟨hna, hfreeB, -, -, hag1⟩
    · -- an acceptance reserves no agent
      exact hquiet fun h => h.2.2.2.2.2.2 hacc
    · -- the agent is busy: the first member's start waits in the agent queue, and nothing owes it
      apply hquiet
      rintro ⟨⟨hrun, -, -, ⟨hw, hnw⟩ | ⟨o, ho, hot, hop, hor⟩⟩, -⟩
      · obtain ⟨w0, hw0, h0t, h0p, h0v⟩ := HandGroup.enterMember_busy_valid q t t.«at» start.movedBack start.report
          start.reason default true start.failed hidx htdef hrun hw hg hmem hs0 hna hbusy
        obtain ⟨f, hf, hfe⟩ := busy_wait_id q t t.«at» start.movedBack start.report start.reason default start.failed
          hna hbusy w0 hw0 h0t h0p
        rw [hX] at hw0 h0v
        simp only [hX, e1, hq, List.length_nil, List.drop_zero] at hf
        exact hnw (hwaitsUp w0 hw0 h0t h0p h0v fun g hg' he => hcross f hf g hg' (hfe.trans he.symm))
      · exact hnoOwe o (by rw [hX]; exact (hownH o hop).1 ho) ⟨hot, hop, hor⟩
    · -- the agent is free: the first member's start is owed, its occupant recorded where its step reserves one
      by_cases hcond : q.s.runningAgentsKnown = true ∧ t.id ≠ "" ∧ claimOf q.s (memberView t t.«at») t.«at» ≠ "" ∧
          (stepAt t t.«at»).1.owner = false ∧ (stepAt t t.«at»).1.phase ≠ Merging
      · obtain ⟨-, hidne, hcne, howner, hmerge⟩ := hcond
        let I := startIdentity q.s (memberView t t.«at») (stepAt t t.«at»).1
          (claimOf q.s (memberView t t.«at») t.«at»)
        let v : AgentOccupant :=
          { task := t.id, place := t.«at», agent := I.planned, claimAgent := I.claim, childrenHeld := false }
        have hv1 : v ∈ st1.s.runningAgents := by
          rw [← hX, hag1]
          unfold HandGroup.memberAgents
          rw [if_pos ⟨hk, hidne, hcne, howner, hmerge⟩]
          exact mem_put_self _ _ _
        have hvS : v ∈ out.s.runningAgents := (hagentsH v rfl rfl).2 hv1
        have hcl : I.claim ≠ "" := startIdentity_claim_ne _ _ _ hcne
        have hagentT : Occupies v (agentOf out.s t) := by
          unfold agentOf
          rw [claimOf_frame hSa]
          unfold startIdentity
          rw [hSk, hk]
          simp only [Bool.not_true, Bool.false_eq_true, ↓reduceIte]
          rw [find?_unique hsortS hvS
            (p := fun o => o.task == t.id && o.place == t.«at» && o.claimAgent != "")
            (by simp only [v, beq_self_eq_true, Bool.true_and, bne_iff_ne, ne_eq]; exact hcl)
            (fun x hx => by
              simp only [Bool.and_eq_true, beq_iff_eq] at hx
              exact ⟨hx.1.1, hx.1.2⟩)]
          exact ⟨startIdentity_planned _ _ _ _, rfl⟩
        have hab : agentBusyUnder q.s (memberView t t.«at») (stepAt t t.«at»).1
            (claimOf q.s (memberView t t.«at») t.«at») I = false :=
          HandGroup.startBusy_of_memberBusy _ _ _ _ hfreeB
        have hvfree := free_apart hk hidne hcne hmerge howner hab
        have hH : ∀ a ∈ out.s.runningAgents, a.task = t.id → a.childrenHeld = false →
            LiveId out.s a.task a.place → ∀ b ∈ out.s.runningAgents, b.task ≠ t.id → b.childrenHeld = false →
              LiveId out.s b.task b.place → agentsMatch ⟨a.agent, a.claimAgent⟩ ⟨b.agent, b.claimAgent⟩ = false := by
          intro a ha hat _ hla b hb hbt hbc _
          rw [hat] at hla
          rw [unique_of_pairwise hsortS ha hvS hat (hLiveT _ hla).1]
          exact hvfree b (hbackA b hb hbt) hbt hbc
        exact ⟨hsnapOf fun _ _ => ⟨v, hvS, rfl, rfl, rfl, hagentT⟩, hapBut, fun _ => hapartOf hH,
          fun _ => hapartOf hH⟩
      · apply hquiet
        rintro ⟨-, ⟨h1, -, h3, h4, h5, -⟩⟩
        exact hcond ⟨hk, h1, by rw [claimOf_frame hSa] at h3; exact h3, h4, h5⟩

end StartAgent

open StartAgent in
/-- A hand-off decides the start it is handed against every other live start. Where the occupants of the live
starts but the handed task's are apart, and the snapshot is whole, the hand-off leaves the snapshot whole and those
occupants apart; and where it answers the start it is handed (it owes that start, or holds it in a wait, at the
start's task and place), it leaves every occupant of a live start apart, so at most one live start per agent. The
merger's start among them; but on this core a merge reserves no agent, so the guarantee says nothing of a merger's
agent (`MergerHandOff.two_starts_owed`, `MergerHandOff.owed_beside_live_start`), until p-several-merges, where a merge
reserves its merger's agent.

The answer read is the one at the start's own task and place. A task in no group answers only there
(`AwaitAgentRepeat.answers_at_of_ungrouped`), so for it this is any answer. The hand-off of a task in a group of joined
steps enters each member the group has not started (`handGroup`), each at its own place: it answers later members, and
leaves the start it was handed, the head's, as it was where the head was started already (`memberStarted`). Such a
hand-off does not decide the head's start, so it does not settle a conflict of the head's that it found
(`GroupHandoffAnswer`). CHECK accepted this restatement on 2026-12-21.

`hpos` and `h0` are the copy's id contract (CHECK's form): every id the step mints is above 0, from a last id at or
above 0, so no id wraps. A group's hand-off holds the waits of several members, and the head's wait must stay where
a later member's is put. -/
theorem handoff_decides_one_live_start (s : State) (e : Event) (he : e.kind = EventAwaitAgent)
    (hd : C5Frames.DistinctTasks s) (hsnap : RunningSnapshot s)
    (hap : OccupantsApartExcept s (e.agentStart.task, e.agentStart.place))
    (hpos : IdsPositive (step s e).2) (h0 : 0 ≤ s.lastEffect) :
    RunningSnapshot (step s e).1 ∧ OccupantsApartBut (step s e).1 e.agentStart.task ∧
      ((∃ f ∈ (step s e).2, (f.kind = EffectOweTask ∨ f.kind = EffectAwaitAgent) ∧
          f.owe.task = e.agentStart.task ∧ f.owe.place = e.agentStart.place) →
        OccupantsApart (step s e).1 ∧ OneLiveStartPerAgent (step s e).1) := by
  have hTask := hap.byTask
  rw [step_awaitAgent_eq he] at hpos ⊢
  rcases AwaitAgentRepeat.awaitAgent_cases s e.«at» e.agentStart with h | ⟨ti, stp, hT, hg, hF, -, h⟩ |
      ⟨ti, stp, since, hT, hg, -, h⟩ | ⟨ti, stp, hT, hg, h⟩ <;> rw [h] at hpos ⊢
  · exact ⟨hsnap, hTask, fun ⟨f, hf, _⟩ => by simp at hf⟩
  · obtain ⟨h1, h2⟩ := owes_answer_keeps s e.«at» e.agentStart ti stp hd hT hF hsnap hTask
    exact ⟨h1, apartBut_of h2 _, fun _ => ⟨h2, oneLiveStart_of h1 h2⟩⟩
  · obtain ⟨h1, h2⟩ := held_keeps s e.«at» e.agentStart ti stp since hd hT hg hsnap hap hpos
    exact ⟨h1, apartBut_of h2 _, fun _ => ⟨h2, oneLiveStart_of h1 h2⟩⟩
  · -- A group's hand-off (`handGroup`): a valid held start of the task at its place stops it (`awaitAgent`'s check),
    -- else it enters each member the group has not started (`group_keeps`).
    have hfound := C5Frames.taskIndex_found (show (taskIndex s.tasks e.agentStart.task).2 = true by rw [hT.1])
    rw [hT.1] at hfound
    by_cases hval : ∃ w ∈ s.agentWaiters, w.generation = s.generation ∧ w.task = (s.tasks.getD ti default).id ∧
        w.place = (s.tasks.getD ti default).«at» ∧ w.episode ≠ 0 ∧ invalidAgentWait s w = ""
    · rw [← h, AwaitAgentRepeat.awaitAgent_held_valid s e.«at» e.agentStart ti stp hT hval]
      exact ⟨hsnap, hTask, fun ⟨f, hf, _⟩ => by simp at hf⟩
    · let t := s.tasks.getD ti default
      let raw : Stepping := { s, effects := [], «at» := e.«at» }
      let pre := handGroupPreflight raw t (groupOf t)
      let start := if e.agentStart.report == default && e.agentStart.groupReports.isEmpty then
        { e.agentStart with report := completedWork pre.s t } else e.agentStart
      let q : Stepping := { s, effects := [], «at» := e.«at», carry := start.groupReports }
      have hnone : ∀ w ∈ s.agentWaiters, w.generation = s.generation → w.task = (s.tasks.getD ti default).id →
          w.place = (s.tasks.getD ti default).«at» → w.episode ≠ 0 → invalidAgentWait s w ≠ "" :=
        fun w hw hg' ht hp hep hv => hval ⟨w, hw, hg', ht, hp, hep, hv⟩
      have hApart : OccupantsApartExcept s ((s.tasks.getD ti default).id, (s.tasks.getD ti default).«at») := by
        rw [hfound.2.2, hT.2.2.1]
        exact hap
      let ready := handGroupPreflight q t (groupOf t)
      let u := handMembers ti start (groupOf t) ready
      let out := clearOwedHandOffWait { u with carry := [] } ti ready.effects.length
      have hOut : (handGroup raw ti e.agentStart).out = out.out := handGroup_prepared_out raw ti e.agentStart
      rw [hOut] at hpos ⊢
      have hEffects : out.effects = u.effects := HandGroup.clearOwedHandOffWait_effects _ _ _
      have hPos : ∀ f ∈ u.effects.drop ready.effects.length, 0 < f.id :=
        fun f hf => hpos f (by rw [hEffects]; exact List.mem_of_mem_drop hf)
      have G := group_keeps q rfl start ti hd hfound.1 hg hT.2.2.2.1 hnone hsnap hApart hPos
      have ht : ready.s.tasks.getD ti default = t := by
        simpa only using congrArg (fun s : State => s.tasks.getD ti default)
          (HandGroup.handGroupPreflight_retires q t (groupOf t)).state
      have hsp : ∀ p ∈ groupOf t, isStepPlace (ready.s.tasks.getD ti default) p = true := by
        rw [ht]
        exact fun p hp => mem_groupOf_isStepPlace (isStepPlace_of_grouped hg) hp
      obtain ⟨suffix, hSuffix, _, _, _⟩ := HandGroup.mints_handMembers ti start (groupOf t) ready hsp
      change u.effects = ready.effects ++ suffix at hSuffix
      have hTrace : out.effects = ready.effects ++ suffix := hEffects.trans hSuffix
      dsimp only at G ⊢
      rw [hfound.2.2, hT.2.2.1] at G
      refine ⟨G.1, G.2.1, ?_⟩
      rintro ⟨f, hf, hk, hi, hp⟩
      have hDrop : f ∈ out.effects.drop ready.effects.length := by
        rw [hTrace, List.drop_left]
        exact (List.mem_append.1 (hTrace ▸ hf)).resolve_left fun he =>
          preflight_no_worker_answer q t (groupOf t) rfl he hk
      have hFull := G.2.2.1 ⟨f, hDrop, hk, hi, hp⟩
      exact ⟨hFull, oneLiveStart_of G.1 hFull⟩

/-- Where every occupant of a live start is apart before a hand-off, it is after: at most one live start per agent at
every hand-off, the merger's among them. On this core a merge reserves no agent, so this says nothing of a merger's
agent (`MergerHandOff`), until p-several-merges, where a merge reserves its merger's agent. `hpos` and `h0` are the
copy's id contract (`handoff_decides_one_live_start`). -/
theorem handoff_keeps_one_live_start (s : State) (e : Event) (he : e.kind = EventAwaitAgent)
    (hd : C5Frames.DistinctTasks s) (hsnap : RunningSnapshot s) (hap : OccupantsApart s)
    (hpos : IdsPositive (step s e).2) (h0 : 0 ≤ s.lastEffect) :
    RunningSnapshot (step s e).1 ∧ OccupantsApart (step s e).1 ∧ OneLiveStartPerAgent (step s e).1 := by
  rw [step_awaitAgent_eq he] at hpos ⊢
  rcases AwaitAgentRepeat.awaitAgent_cases s e.«at» e.agentStart with h | ⟨ti, stp, hT, hg, hF, -, h⟩ |
      ⟨ti, stp, since, hT, hg, -, h⟩ | ⟨ti, stp, hT, hg, h⟩ <;> rw [h] at hpos ⊢
  · exact ⟨hsnap, hap, oneLiveStart_of hsnap hap⟩
  · obtain ⟨h1, h2⟩ := StartAgent.owes_answer_keeps s e.«at» e.agentStart ti stp hd hT hF hsnap (apartBut_of hap _)
    exact ⟨h1, h2, oneLiveStart_of h1 h2⟩
  · obtain ⟨h1, h2⟩ := StartAgent.held_keeps s e.«at» e.agentStart ti stp since hd hT hg hsnap (apartExcept_of hap _) hpos
    exact ⟨h1, h2, oneLiveStart_of h1 h2⟩
  · -- A group's hand-off (`handGroup`): see `handoff_decides_one_live_start`.
    have hfound := C5Frames.taskIndex_found (show (taskIndex s.tasks e.agentStart.task).2 = true by rw [hT.1])
    rw [hT.1] at hfound
    by_cases hval : ∃ w ∈ s.agentWaiters, w.generation = s.generation ∧ w.task = (s.tasks.getD ti default).id ∧
        w.place = (s.tasks.getD ti default).«at» ∧ w.episode ≠ 0 ∧ invalidAgentWait s w = ""
    · rw [← h, AwaitAgentRepeat.awaitAgent_held_valid s e.«at» e.agentStart ti stp hT hval]
      exact ⟨hsnap, hap, oneLiveStart_of hsnap hap⟩
    · let t := s.tasks.getD ti default
      let raw : Stepping := { s, effects := [], «at» := e.«at» }
      let pre := handGroupPreflight raw t (groupOf t)
      let start := if e.agentStart.report == default && e.agentStart.groupReports.isEmpty then
        { e.agentStart with report := completedWork pre.s t } else e.agentStart
      let q : Stepping := { s, effects := [], «at» := e.«at», carry := start.groupReports }
      have hnone : ∀ w ∈ s.agentWaiters, w.generation = s.generation → w.task = (s.tasks.getD ti default).id →
          w.place = (s.tasks.getD ti default).«at» → w.episode ≠ 0 → invalidAgentWait s w ≠ "" :=
        fun w hw hg' ht hp hep hv => hval ⟨w, hw, hg', ht, hp, hep, hv⟩
      have hApart : OccupantsApartExcept s ((s.tasks.getD ti default).id, (s.tasks.getD ti default).«at») :=
        apartExcept_of hap _
      let ready := handGroupPreflight q t (groupOf t)
      let u := handMembers ti start (groupOf t) ready
      let out := clearOwedHandOffWait { u with carry := [] } ti ready.effects.length
      have hOut : (handGroup raw ti e.agentStart).out = out.out := handGroup_prepared_out raw ti e.agentStart
      rw [hOut] at hpos ⊢
      have hEffects : out.effects = u.effects := HandGroup.clearOwedHandOffWait_effects _ _ _
      have hPos : ∀ f ∈ u.effects.drop ready.effects.length, 0 < f.id :=
        fun f hf => hpos f (by rw [hEffects]; exact List.mem_of_mem_drop hf)
      have G := StartAgent.group_keeps q rfl start ti hd hfound.1 hg hT.2.2.2.1 hnone hsnap hApart hPos
      exact ⟨G.1, G.2.2.2 hap, oneLiveStart_of G.1 (G.2.2.2 hap)⟩

/-! ## The case the contract excludes: a snapshot that leaves y out

Tasks y (`a`) and w (`b`) stand at their implementer steps under one claim agent (`i`). y's start is handed while
the agent is free and the core owes it. Then w's start is handed. On the snapshot the loader gives, y is an
occupant and w waits behind it (`snapshot_with_y_holds`). On a snapshot that leaves y out, every hypothesis of
`handoff_keeps_one_live_start` holds but `RunningSnapshot`, and the copy owes w a start too: two live starts of one
agent (`snapshot_without_y_breaks`). -/

namespace SnapshotFault

open StartHandedOff

/-- Tasks y = `a` and w = `b`, both at their implementer step on claim `i`. -/
def two : State := { free with tasks := free.tasks ++ [{ free.tasks.headD default with id := "b" }] }

/-- w's start handed. -/
def handW : Event := NewAwaitAgent 310 { handed with task := "b" }

/-- y handed first and owed. The snapshot the loader gives at w's hand-off holds both tasks at their steps: y, whose
start the core owes, and w, which the record lists running before the core decides its start. -/
def withY : State :=
  { (step two handOff).1 with
    runningAgents := [{ task := "a", place := 2, agent := "", claimAgent := "i", childrenHeld := false },
                      { task := "b", place := 2, agent := "", claimAgent := "i", childrenHeld := false }] }

/-- The same state on a snapshot that leaves y out. -/
def withoutY : State :=
  { (step two handOff).1 with
    runningAgents := [{ task := "b", place := 2, agent := "", claimAgent := "i", childrenHeld := false }] }

/-- The control: on the loader's snapshot the contract holds, w waits behind y, and one live start stands per
agent. -/
theorem snapshot_with_y_holds :
    (withY.tasks.map (·.id)).Nodup ∧ RunningSnapshot withY ∧ OccupantsApartBut withY "b" ∧
    (step withY handW).2.map (·.kind) = [EffectAwaitAgent, EffectOpen] ∧
    OneLiveStartPerAgent (step withY handW).1 := by
  decide +kernel

/-- The theorem's hypotheses are met by the control, so it is not vacuous. -/
theorem snapshot_with_y_by_theorem : OneLiveStartPerAgent (step withY handW).1 :=
  ((handoff_decides_one_live_start withY handW rfl snapshot_with_y_holds.1 snapshot_with_y_holds.2.1
    (by decide +kernel) (by unfold IdsPositive; decide +kernel) (by decide +kernel)).2.2
      ⟨(step withY handW).2.getD 0 default, by decide +kernel, Or.inr (by decide +kernel), by decide +kernel,
        by decide +kernel⟩).2

/-- The fault: without y in the snapshot, the occupants are apart (there are none) but the contract fails, and the
copy owes w a start under y's agent: two live starts of agent `i`. -/
theorem snapshot_without_y_breaks :
    (withoutY.tasks.map (·.id)).Nodup ∧ OccupantsApartBut withoutY "b" ∧ ¬ RunningSnapshot withoutY ∧
    (step withoutY handW).2.map (·.kind) = [EffectOweTask, EffectOpen] ∧
    ¬ OneLiveStartPerAgent (step withoutY handW).1 := by
  decide +kernel

end SnapshotFault

/-! ## The limit on this core: a merge reserves no agent

Tasks `a` and `b` of one issue stand at their merge, place 6, under the one merger claim `m`, and the record lists
both as running steps. Each merger start handed is owed at once, since a merge reserves no agent: two starts of `m`
owed together, as Go's `agentBusy` answers (`core/workflow/step.go:465`). Neither reserves an agent, so
`handoff_keeps_one_live_start` covers both hand-offs (`two_starts_by_theorem`), with no premise on the start's phase
and no contract that a plan merges one task (`plan/validate.go:860-864`, which the several-merges work lifts). In the
same way a merger's start is owed while another task's non-merge start of the merger's agent is live
(`owed_beside_live_start`). Both are the states p-several-merges's busy rule for a merge answers otherwise. -/

namespace MergerHandOff

/-- The merger's start of task `id`: its merge step at place 6, on claim `m`. -/
def mergerStart (id : String) : Owe :=
  { (default : Owe) with claim := "m", role := Merger, task := id, place := 6, phase := Merging }

/-- Tasks `a` and `b` at their merge, both running steps of the record under the claim `m`. -/
def twoMerges : State :=
  { Witness.at_ 6 with
    runningAgentsKnown := true,
    tasks := [{ Witness.task with «at» := 6 }, { Witness.task with id := "b", «at» := 6 }],
    runningAgents := [{ task := "a", place := 6, agent := "", claimAgent := "m", childrenHeld := false },
                      { task := "b", place := 6, agent := "", claimAgent := "m", childrenHeld := false }] }

def handA : Event := NewAwaitAgent 300 (mergerStart "a")

def handB : Event := NewAwaitAgent 310 (mergerStart "b")

/-- The state meets the theorem's hypotheses, and both hand-offs owe their start at once: two starts of the merger
agent `m` owed together. -/
theorem two_starts_owed :
    (twoMerges.tasks.map (·.id)).Nodup ∧ RunningSnapshot twoMerges ∧ OccupantsApart twoMerges ∧
    (step twoMerges handA).2.map (·.kind) = [EffectOweTask, EffectOpen] ∧
    ((step twoMerges handA).1.tasks.map (·.id)).Nodup ∧
    (step (step twoMerges handA).1 handB).2.map (·.kind) = [EffectOweTask, EffectOpen] ∧
    (step (step twoMerges handA).1 handB).1.owed.map (fun o => (o.task, o.place, o.role, o.claim)) =
      [("a", 6, Merger, "m"), ("b", 6, Merger, "m")] := by
  decide +kernel

/-- The theorem covers both merger hand-offs: at most one live start per agent after them. -/
theorem two_starts_by_theorem : OneLiveStartPerAgent (step (step twoMerges handA).1 handB).1 :=
  have h := two_starts_owed
  have hA := handoff_keeps_one_live_start twoMerges handA rfl h.1 h.2.1 h.2.2.1 (by unfold IdsPositive; decide +kernel)
    (by decide +kernel)
  (handoff_keeps_one_live_start (step twoMerges handA).1 handB rfl h.2.2.2.2.1 hA.1 hA.2.1
    (by unfold IdsPositive; decide +kernel) (by decide +kernel)).2.2

/-- The merge step and the implementer step of one line name the one planned agent `x`, which plan validation allows
(`AgentOf`, `plan/validate.go:850`). -/
def lineX : List LineStep :=
  [Witness.stepOf Planning Planner "p", { Witness.stepOf Implementing Implementer "i" true with agent := "x" },
   Witness.stepOf Testing Tester "t", Witness.stepOf Reviewing Reviewer "v", Witness.stepOf Retro Implementer "i",
   { Witness.stepOf Merging Merger "m" with agent := "x" }]

/-- Task `a` at its merge and task `b` at its implementer step, both on the line `lineX`: `b` runs under the agent
`x` with no wait, a live start that reserves `x`. -/
def mergeBesideWork : State :=
  { Witness.at_ 6 with
    runningAgentsKnown := true,
    tasks := [{ Witness.task with line := lineX, «at» := 6 }, { Witness.task with id := "b", line := lineX, «at» := 2 }],
    runningAgents := [{ task := "a", place := 6, agent := "x", claimAgent := "m", childrenHeld := false },
                      { task := "b", place := 2, agent := "x", claimAgent := "i", childrenHeld := false }] }

/-- The merger's start of `a` is owed at once while `b`'s live start holds the agent `x` that start runs as: a merge
reads no agent. The state meets the theorem's hypotheses, and the guarantee holds after the hand-off only because
`a`'s start reserves nothing. -/
theorem owed_beside_live_start :
    (mergeBesideWork.tasks.map (·.id)).Nodup ∧ RunningSnapshot mergeBesideWork ∧ OccupantsApart mergeBesideWork ∧
    (step mergeBesideWork handA).2.map (·.kind) = [EffectOweTask, EffectOpen] ∧
    (step mergeBesideWork handA).1.owed.map (fun o => (o.task, o.role)) = [("a", Merger)] ∧
    LiveTask (step mergeBesideWork handA).1 ((step mergeBesideWork handA).1.tasks.getD 1 default) ∧
    Reserves (step mergeBesideWork handA).1 ((step mergeBesideWork handA).1.tasks.getD 1 default) ∧
    agentsMatch (agentOf (step mergeBesideWork handA).1 ((step mergeBesideWork handA).1.tasks.getD 1 default))
      (startIdentity mergeBesideWork (mergeBesideWork.tasks.getD 0 default) (lineX.getD 5 default) "m") = true ∧
    OneLiveStartPerAgent (step mergeBesideWork handA).1 := by
  decide +kernel

end MergerHandOff

/-! ## A member waiting on another task's agent

Task `a` stands at its tester (place 2), in a group with a checker step at place 3; task `b` runs its implementer at
place 2 under the planned agent `x`. Where the checker's step also names `x`, the member at 3 waits for its agent
(`memberBusy`: another task's occupant holds `x`), and the record lists it as running all the same
(`core/workflow/group.go:319-322`), so the loader gives `a` an occupant at 3 under `x` beside `b`'s. The apartness by
task alone reads that occupant as a live start of `a` and fails; by task and place it is no live start, since `a`
stands at 2 (`witness`). The control: where the checker names another agent, the member is free and both read apart
(`control`). -/

namespace MemberWaitsOnOther

def planner : LineStep := { (default : LineStep) with phase := Planning, role := Planner, claim := "p" }

def tester : LineStep := { (default : LineStep) with phase := Testing, role := Tester, claim := "t", agent := "t" }

/-- The checker, joined to the tester before it, under the planned agent `agent`. -/
def checker (agent : String) : LineStep :=
  { (default : LineStep) with phase := StepPhase, role := "checker", claim := "c", agent, together := true }

def implementer : LineStep :=
  { (default : LineStep) with phase := Implementing, role := Implementer, claim := "i", agent := "x", implements := true }

/-- `a` at its tester, its checker under `agent` listed running at 3; `b` running its implementer under `x`. -/
def state (agent : String) : State :=
  { (default : State) with
    issue := "L-7", generation := 3, runningAgentsKnown := true,
    tasks := [
      { (default : Task) with
        id := "a", line := [planner, tester, checker agent], «at» := 2, state := TaskRunning },
      { (default : Task) with
        id := "b", line := [planner, implementer], «at» := 2, state := TaskRunning }],
    runningAgents := [{ task := "a", place := 2, agent := "t", claimAgent := "t", childrenHeld := false },
                      { task := "a", place := 3, agent, claimAgent := "c", childrenHeld := false },
                      { task := "b", place := 2, agent := "x", claimAgent := "i", childrenHeld := false }] }

/-- The checker naming `x` waits for it, and the occupants are apart by task and place but not by task alone. -/
theorem witness :
    memberBusy (state "x") (memberView ((state "x").tasks.getD 0 default) 3) (checker "x") "c" = true ∧
    C5Frames.DistinctTasks (state "x") ∧ RunningSnapshot (state "x") ∧ OccupantsApart (state "x") ∧
    ¬ OccupantsApartOld (state "x") := by
  unfold C5Frames.DistinctTasks
  decide +kernel

/-- The control: the checker naming another agent is free, and the occupants are apart either way. -/
theorem control :
    memberBusy (state "k") (memberView ((state "k").tasks.getD 0 default) 3) (checker "k") "c" = false ∧
    RunningSnapshot (state "k") ∧ OccupantsApart (state "k") ∧ OccupantsApartOld (state "k") := by
  decide +kernel

end MemberWaitsOnOther

/-! ## A group's hand-off answers a later member, not the head

Task `a` stands at its tester (place 2), joined to a checker at place 3 under the planned agent `k`; the core owes `a`
its tester start, and its occupant at 2 holds `x`. Task `b` runs its implementer under `x`, live, beside it: the input
meets `handoff_decides_one_live_start`'s hypotheses, whose apartness leaves out pairs with `a`. The hand-off of `a`'s
tester start finds the head started (`memberStarted`: owed) and skips it, and owes the checker at 3, free. It answers,
so the old clause's premise holds; but the head's conflict with `b` stands, so its conclusion fails. The answer is not
at the start's place, so the restated premise fails (`witness`). The control: `a` in no group. The hand-off reads the
agent busy and holds the start at its place, and both premises hold with the conclusion (`control`). -/

namespace GroupHandoffAnswer

def planner : LineStep := { (default : LineStep) with phase := Planning, role := Planner, claim := "p" }

def tester : LineStep := { (default : LineStep) with phase := Testing, role := Tester, claim := "t", agent := "x" }

/-- The checker, joined to the tester before it, under `k`. -/
def checker : LineStep :=
  { (default : LineStep) with phase := StepPhase, role := "checker", claim := "c", agent := "k", together := true }

def implementer : LineStep :=
  { (default : LineStep) with phase := Implementing, role := Implementer, claim := "i", agent := "x", implements := true }

/-- `a` at its tester on `line`, owed its start there, its occupant holding `x`; `b` running its implementer
under `x`. -/
def state (line : List LineStep) : State :=
  { (default : State) with
    issue := "L-7", generation := 3, runningAgentsKnown := true, lastEffect := 5,
    tasks := [{ (default : Task) with id := "a", line, «at» := 2, state := TaskRunning },
              { (default : Task) with id := "b", line := [planner, implementer], «at» := 2, state := TaskRunning }],
    owed := [{ effect := 5, claim := "t", task := "a", place := 2, role := Tester, entry := 1 }],
    runningAgents := [{ task := "a", place := 2, agent := "x", claimAgent := "t", childrenHeld := false },
                      { task := "b", place := 2, agent := "x", claimAgent := "i", childrenHeld := false }] }

/-- `a` in a group of the tester and the checker. -/
def grouped2 : State := state [planner, tester, checker]

/-- `a` in no group. -/
def alone2 : State := state [planner, tester]

/-- `a`'s tester start handed over. -/
def hand : Event :=
  NewAwaitAgent 300 { (default : Owe) with claim := "t", role := Tester, task := "a", place := 2, phase := Testing }

/-- The group: the hypotheses hold, the head is started, the hand-off owes the checker at 3; the old premise holds and
the conclusion fails, and the restated premise fails. -/
theorem witness :
    C5Frames.DistinctTasks grouped2 ∧ RunningSnapshot grouped2 ∧ OccupantsApartBut grouped2 "a" ∧
    IdsPositive (step grouped2 hand).2 ∧ 0 ≤ grouped2.lastEffect ∧
    memberStarted grouped2 (grouped2.tasks.getD 0 default) 2 = true ∧
    (∃ f ∈ (step grouped2 hand).2, f.kind = EffectOweTask ∧ f.owe.task = "a" ∧ f.owe.place = 3) ∧
    (∃ f ∈ (step grouped2 hand).2, f.kind = EffectOweTask ∨ f.kind = EffectAwaitAgent) ∧
    ¬ OccupantsApart (step grouped2 hand).1 ∧ ¬ OneLiveStartPerAgent (step grouped2 hand).1 ∧
    ¬ (∃ f ∈ (step grouped2 hand).2, (f.kind = EffectOweTask ∨ f.kind = EffectAwaitAgent) ∧
        f.owe.task = hand.agentStart.task ∧ f.owe.place = hand.agentStart.place) := by
  unfold C5Frames.DistinctTasks IdsPositive
  decide +kernel

/-- The control: in no group the two premises agree, and the conclusion holds. -/
theorem control :
    C5Frames.DistinctTasks alone2 ∧ RunningSnapshot alone2 ∧ OccupantsApartBut alone2 "a" ∧
    IdsPositive (step alone2 hand).2 ∧ 0 ≤ alone2.lastEffect ∧
    (∃ f ∈ (step alone2 hand).2, f.kind = EffectOweTask ∨ f.kind = EffectAwaitAgent) ∧
    (∃ f ∈ (step alone2 hand).2, (f.kind = EffectOweTask ∨ f.kind = EffectAwaitAgent) ∧
        f.owe.task = hand.agentStart.task ∧ f.owe.place = hand.agentStart.place) ∧
    OccupantsApart (step alone2 hand).1 ∧ OneLiveStartPerAgent (step alone2 hand).1 := by
  unfold C5Frames.DistinctTasks IdsPositive
  decide +kernel

end GroupHandoffAnswer

/-! ## A group's first member waits: the liveness by the agent queue

Task `a` enters place 2 (`enter`), its tester (agent `x`) joined to a checker at 3 (agent `k`); task `b` runs its
implementer at 2 under `agent`. With `agent` = `x` the tester's agent is busy (`memberBusy`): its start is held in the
agent queue at `(a, 2)`, and `a` keeps waiting for nothing; the checker starts, its occupant `(a, 3, k)`. Read before
groups (`LiveTaskOld`), `a` is live and holds `x` beside `b`. Read by the agent queue (`LiveTask`, `MemberWaitsAt`), `a` is no
live start, and at most one live start per agent holds (`witness`). The control: `b` under `y`, so the tester starts,
`a` is live, and at most one live start per agent holds in both readings (`control`). -/

namespace GroupFirstWaits

def planner : LineStep := { (default : LineStep) with phase := Planning, role := Planner, claim := "p" }

def tester : LineStep := { (default : LineStep) with phase := Testing, role := Tester, claim := "t", agent := "x" }

/-- The checker, joined to the tester before it, under `k`. -/
def checker : LineStep :=
  { (default : LineStep) with phase := StepPhase, role := "checker", claim := "c", agent := "k", together := true }

/-- `b`'s implementer under `agent`. -/
def implementer (agent : String) : LineStep :=
  { (default : LineStep) with phase := Implementing, role := Implementer, claim := "i", agent, implements := true }

/-- `a` at its tester, about to be entered; `b` running its implementer under `agent`. -/
def before (agent : String) : State :=
  { (default : State) with
    issue := "L-7", generation := 3, runningAgentsKnown := true,
    tasks := [
      { (default : Task) with
        id := "a", line := [planner, tester, checker], «at» := 2, state := TaskRunning },
      { (default : Task) with
        id := "b", line := [planner, implementer agent], «at» := 2, state := TaskRunning }],
    runningAgents := [{ task := "b", place := 2, agent, claimAgent := "i", childrenHeld := false }] }

/-- The state `a`'s entry at place 2 leaves. -/
def after (agent : String) : State :=
  (enter { s := before agent, effects := [], «at» := 300 } ((before agent).tasks.getD 0 default) false default ""
    default).s

/-- `b` under `x`: the tester waits, the checker starts; `a` is live before groups, two live starts share `x` in that
reading; by the agent queue `a` is no live start and at most one live start per agent holds. -/
theorem witness :
    memberBusy (before "x") ((before "x").tasks.getD 0 default) tester "t" = true ∧
    ((after "x").tasks.getD 0 default).state = TaskRunning ∧ ((after "x").tasks.getD 0 default).wait = "" ∧
    MemberWaitsAt (after "x") ((after "x").tasks.getD 0 default) ∧
    (∃ o ∈ (after "x").owed, o.task = "a" ∧ o.place = 3) ∧
    ({ task := "a", place := 3, agent := "k", claimAgent := "c", childrenHeld := false } : AgentOccupant) ∈
      (after "x").runningAgents ∧
    LiveTaskOld (after "x") ((after "x").tasks.getD 0 default) ∧
    ¬ OneLiveStartPerAgentOld (after "x") ∧
    ¬ LiveTask (after "x") ((after "x").tasks.getD 0 default) ∧
    OneLiveStartPerAgent (after "x") := by
  decide +kernel

/-- The control: `b` under `y`, the tester starts, `a` is live in both readings, and at most one live start per agent
holds in both. -/
theorem control :
    memberBusy (before "y") ((before "y").tasks.getD 0 default) tester "t" = false ∧
    LiveTask (after "y") ((after "y").tasks.getD 0 default) ∧
    LiveTaskOld (after "y") ((after "y").tasks.getD 0 default) ∧
    OneLiveStartPerAgent (after "y") ∧ OneLiveStartPerAgentOld (after "y") := by
  decide +kernel

end GroupFirstWaits

/-! ## A group's hand-off reads the claim agent stored for its member's run

Task `a` stands at a tester joined to a checker. Its stored row names a claim agent, though the tester's line names
no planned agent. Task `b` runs its implementer under claim `z`. At `a/2`, a row stored under `z` makes the hand-off
wait behind `b`; the control row stored under `t` lets it owe that start. Both outputs keep the live keys apart. -/

namespace GroupStoredClaim

def planner : LineStep := { (default : LineStep) with phase := Planning, role := Planner, claim := "p" }

def tester : LineStep := { (default : LineStep) with phase := Testing, role := Tester, claim := "t" }

/-- The checker, joined to the tester before it, under `k`. -/
def checker : LineStep :=
  { (default : LineStep) with phase := StepPhase, role := "checker", claim := "c", agent := "k", together := true }

def implementer : LineStep :=
  { (default : LineStep) with phase := Implementing, role := Implementer, claim := "z", implements := true }

/-- Task `a`'s tester has a row stored under `claim`; task `b` runs under `z`. -/
def stored (claim : String) : State :=
  { (default : State) with
    issue := "L-7", generation := 3, runningAgentsKnown := true, lastEffect := 5,
    tasks := [
      { (default : Task) with
        id := "a", line := [planner, tester, checker], «at» := 2, state := TaskRunning },
      { (default : Task) with
        id := "b", line := [planner, implementer], «at» := 2, state := TaskRunning }],
    runningAgents := [{ task := "a", place := 2, agent := "", claimAgent := claim, childrenHeld := false },
                      { task := "b", place := 2, agent := "", claimAgent := "z", childrenHeld := false }] }

/-- `a`'s tester start handed over. -/
def hand : Event :=
  NewAwaitAgent 300 { (default : Owe) with claim := "t", role := Tester, task := "a", place := 2, phase := Testing }

/-- Stored under `z`: the hand-off holds the tester's start at its place, and at most one live start per agent holds. -/
theorem waits :
    RunningSnapshot (stored "z") ∧ OccupantsApartExcept (stored "z") ("a", 2) ∧
    (∃ f ∈ (step (stored "z") hand).2, f.kind = EffectAwaitAgent ∧ f.owe.task = "a" ∧ f.owe.place = 2) ∧
    OccupantsApart (step (stored "z") hand).1 ∧ OneLiveStartPerAgent (step (stored "z") hand).1 := by
  decide +kernel

/-- The control: stored under `t`, the hand-off owes the tester at its place, apart from `b`. -/
theorem control :
    RunningSnapshot (stored "t") ∧ OccupantsApartExcept (stored "t") ("a", 2) ∧
    (∃ f ∈ (step (stored "t") hand).2, f.kind = EffectOweTask ∧ f.owe.task = "a" ∧ f.owe.place = 2) ∧
    OccupantsApart (step (stored "t") hand).1 ∧ OneLiveStartPerAgent (step (stored "t") hand).1 := by
  decide +kernel

private def oldStored (claim : String) : State :=
  let s := stored claim
  { s with tasks := s.tasks.set 0 { s.tasks.getD 0 default with wait := WaitAgent } }

/-- A task-wide wait with a joined member row is not a loaded snapshot. -/
theorem old_inputs_rejected : ¬ RunningSnapshot (oldStored "z") ∧ ¬ RunningSnapshot (oldStored "t") := by
  decide +kernel

theorem idle_busy :
    RunningSnapshot (stored "z") ∧ OccupantsApartExcept (stored "z") ("a", 2) ∧
    (∃ f ∈ (step (stored "z") hand).2, f.kind = EffectAwaitAgent ∧ f.owe.task = "a" ∧ f.owe.place = 2) ∧
    OccupantsApart (step (stored "z") hand).1 ∧ OneLiveStartPerAgent (step (stored "z") hand).1 := waits

theorem idle_free :
    RunningSnapshot (stored "t") ∧ OccupantsApartExcept (stored "t") ("a", 2) ∧
    (∃ f ∈ (step (stored "t") hand).2, f.kind = EffectOweTask ∧ f.owe.task = "a" ∧ f.owe.place = 2) ∧
    OccupantsApart (step (stored "t") hand).1 ∧ OneLiveStartPerAgent (step (stored "t") hand).1 := control

end GroupStoredClaim

namespace StrongHandoffPreservedSibling

private def planner : LineStep :=
  { (default : LineStep) with role := Planner, phase := Planning, claim := "p", agent := "y" }

private def tester : LineStep :=
  { (default : LineStep) with role := Tester, phase := Testing, claim := "t", agent := "x", together := true }

private def implementer : LineStep :=
  { (default : LineStep) with role := Implementer, phase := Implementing, claim := "i", agent := "x" }

private def before (join : Bool) : State :=
  { (default : State) with
    issue := "L-7", generation := 3, lastEffect := 5, runningAgentsKnown := true,
    tasks := [
      { (default : Task) with
        id := "a", state := TaskRunning, «at» := 1, line := if join then [planner, tester] else [planner] },
      { (default : Task) with id := "b", state := TaskRunning, «at» := 1, line := [implementer] }],
    owed := if join then [{ (default : Owed) with
      task := "a", place := 2, role := Tester, claim := "t", effect := 5, entry := 1 }] else [],
    runningAgents := [{ task := "a", place := 1, agent := "y", claimAgent := "p", childrenHeld := false }] ++
      (if join then [{ task := "a", place := 2, agent := "x", claimAgent := "t", childrenHeld := false }] else []) ++
      [{ task := "b", place := 1, agent := "x", claimAgent := "i", childrenHeld := false }] }

private def hand : Event := NewAwaitAgent 300
  { (default : Owe) with task := "a", place := 1, role := Planner, phase := Planning, claim := "p" }

private def answersLead (out : State × List Effect) : Prop :=
  ∃ f ∈ out.2, (f.kind = EffectOweTask ∨ f.kind = EffectAwaitAgent) ∧ f.owe.task = "a" ∧ f.owe.place = 1

/-- Answering the head does not settle a conflict between an already-started sibling and another task. -/
theorem witness :
    let s := before true
    let out := step s hand
    (s.tasks.map (·.id)).Nodup ∧ RunningSnapshot s ∧ OccupantsApartBut s "a" ∧
      ¬ OccupantsApartExcept s ("a", 1) ∧ IdsPositive out.2 ∧ 0 ≤ s.lastEffect ∧ answersLead out ∧
      RunningSnapshot out.1 ∧ ¬ OccupantsApart out.1 := by
  unfold IdsPositive answersLead
  decide +kernel

theorem control :
    let s := before false
    let out := step s hand
    RunningSnapshot s ∧ OccupantsApartBut s "a" ∧ OccupantsApartExcept s ("a", 1) ∧
      answersLead out ∧ RunningSnapshot out.1 ∧ OccupantsApart out.1 := by
  unfold answersLead
  decide +kernel

end StrongHandoffPreservedSibling

namespace GroupPreservationBoundary

private def lead : LineStep :=
  { (default : LineStep) with role := Tester, phase := Testing, claim := "t", agent := "x" }

private def peer : LineStep :=
  { (default : LineStep) with role := Reviewer, phase := Reviewing, claim := "r", agent := "y", together := true }

private def input (siblingOwed : Bool) : State :=
  { (default : State) with
    issue := "L-7", generation := 3, lastEffect := 5, runningAgentsKnown := true
    tasks := [{ (default : Task) with
      id := "a", «at» := 1, line := [lead, peer], state := TaskRunning, wait := WaitAttestation }]
    owed := if siblingOwed then [{ (default : Owed) with
      task := "a", place := 2, claim := "r", role := Reviewer, entry := 1, effect := 5 }] else [] }

private def start : Owe :=
  { (default : Owe) with task := "a", place := 1, role := Tester, phase := Testing, claim := "t" }

private def members (s : State) :=
  handMembers 0 start (groupOf (s.tasks.getD 0 default)) { s, effects := [], «at» := 200 }

private def actual (s : State) := step s (NewAwaitAgent 200 start)

/-- The intermediate member fold records worker rows before the hand-off clears their task's wait. -/
theorem intermediate_witness :
    let s := input false
    let q := members s
    RunningSnapshot s ∧ (s.tasks.map (·.id)).Nodup ∧ 0 < s.tasks.length ∧
      grouped (s.tasks.getD 0 default) = true ∧ OccupantsApartExcept s ("a", 1) ∧
      (∀ w ∈ s.agentWaiters, w.generation = s.generation → w.task = "a" → w.place = 1 →
        w.episode ≠ 0 → invalidAgentWait s w ≠ "") ∧
      IdsPositive q.effects ∧ q.s.runningAgents.map (·.place) = [1, 2] ∧ ¬ RunningSnapshot q.s := by
  unfold IdsPositive
  decide +kernel

theorem intermediate_control :
    let s := input false
    let q := members s
    let cleared := clearOwedHandOffWait { q with carry := [] } 0 0
    RunningSnapshot s ∧ cleared.effects = q.effects ∧
      (cleared.s.tasks.getD 0 default).wait = "" ∧ cleared.s.runningAgents.map (·.place) = [1, 2] ∧
      RunningSnapshot cleared.s ∧ OccupantsApart cleared.s := by
  decide +kernel

/-- Without hand-off preparation, clearing a task-wide wait revives an old owed sibling's key without its row. -/
theorem sibling_witness :
    let s := input true
    let q := (clearOwedHandOffWait { members s with carry := [] } 0 0).out
    RunningSnapshot s ∧ OccupantsApart s ∧
      0 ≤ s.lastEffect ∧ (∀ w ∈ s.agentWaiters, w.episode ≤ s.lastEffect) ∧ IdsPositive q.2 ∧
      ¬ LiveKeyId s "a" 2 ∧ LiveKeyId q.1 "a" 2 ∧ q.1.runningAgents.map (·.place) = [1] ∧ ¬ RunningSnapshot q.1 := by
  unfold IdsPositive
  decide +kernel

theorem sibling_control :
    let s := input false
    let q := actual s
    RunningSnapshot s ∧ s.owed = [] ∧
      LiveKeyId q.1 "a" 2 ∧ q.1.runningAgents.map (·.place) = [1, 2] ∧ RunningSnapshot q.1 ∧ OccupantsApart q.1 := by
  decide +kernel

private def stoppedGroup : State :=
  let s := input false
  { s with tasks := s.tasks.set 0 { s.tasks.getD 0 default with state := TaskDone } }

private def closedFold (s : State) : Stepping :=
  clearOwedHandOffWait { members s with carry := [] } 0 0

/-- A completed task's raw member fold starts workers that the hand-off refuses. -/
theorem completed_fold_witness :
    let s := stoppedGroup
    let out := closedFold s
    RunningSnapshot s ∧ OccupantsApart s ∧ C5Frames.DistinctTasks s ∧
      0 < s.tasks.length ∧ grouped (s.tasks.getD 0 default) = true ∧ OccupantsApartExcept s ("a", 1) ∧
      (∀ w ∈ s.agentWaiters, w.generation = s.generation → w.task = "a" → w.place = 1 →
        w.episode ≠ 0 → invalidAgentWait s w ≠ "") ∧
      IdsPositive (members s).effects ∧ out.s.runningAgents.map (·.place) = [1, 2] ∧ ¬ RunningSnapshot out.s ∧
      actual s = (s, []) := by
  unfold C5Frames.DistinctTasks IdsPositive
  decide +kernel

/-- An idle running head with no row would not satisfy the input snapshot. Keep its attestation wait in the control. -/
theorem running_fold_control :
    let s := input false
    let out := closedFold s
    (RunningSnapshot s ∧ OccupantsApart s ∧ C5Frames.DistinctTasks s) ∧
      out.s.runningAgents.map (·.place) = [1, 2] ∧
      (RunningSnapshot out.s ∧ OccupantsApart out.s ∧ C5Frames.DistinctTasks out.s) ∧
      (actual s).1.runningAgents.map (·.place) = [1, 2] ∧
      (RunningSnapshot (actual s).1 ∧ OccupantsApart (actual s).1 ∧ C5Frames.DistinctTasks (actual s).1) := by
  unfold C5Frames.DistinctTasks
  decide +kernel

private def prefixInput (retire : Bool) : State :=
  let s := input true
  { s with openRuns := if retire then [
      { (default : OpenRun) with task := "a", place := 2, role := Reviewer, claim := "r", entry := 1, generation := 3 },
      { (default : OpenRun) with task := "a", place := 2, role := Reviewer, claim := "r", entry := 2, generation := 2 },
      { (default : OpenRun) with task := "a", place := 2, role := Reviewer, claim := "r", entry := 3, generation := 2 } ] else [] }

private def effectMark (f : Effect) := (f.kind, f.id, f.moot.by_, f.step.task, f.step.place)

theorem preflight_prefix :
    let s := prefixInput true
    let out := actual s
    (RunningSnapshot s ∧ OccupantsApart s ∧ C5Frames.DistinctTasks s) ∧
      (RunningSnapshot out.1 ∧ OccupantsApart out.1 ∧ C5Frames.DistinctTasks out.1) ∧
      (groupOf (s.tasks.getD 0 default)).length = 2 ∧
      out.2.length = 8 ∧ out.1.runningAgents.map (·.place) = [1, 2] ∧
      (out.2.take 4).map effectMark = [
        (EffectMoot, 6, Core.RunEnd, "", 0), (EffectEndStep, 7, default, "a", 2),
        (EffectEndStep, 8, default, "a", 2), (EffectEndStep, 9, default, "a", 2) ] ∧
      (out.2.drop 4).map (·.kind) = [EffectOweTask, EffectOpen, EffectOweTask, EffectOpen] := by
  unfold C5Frames.DistinctTasks
  decide +kernel

theorem preflight_control :
    let s := prefixInput false
    let out := actual s
    (RunningSnapshot s ∧ OccupantsApart s ∧ C5Frames.DistinctTasks s) ∧
      (RunningSnapshot out.1 ∧ OccupantsApart out.1 ∧ C5Frames.DistinctTasks out.1) ∧
      (out.2.take 1).map effectMark = [(EffectMoot, 6, Core.EntrySuperseded, "", 0)] ∧
      (out.2.drop 1).map (·.kind) = [EffectOweTask, EffectOpen, EffectOweTask, EffectOpen] ∧
      out.1.runningAgents.map (·.place) = [1, 2] := by
  unfold C5Frames.DistinctTasks
  decide +kernel

private def retroSibling (isRetro : Bool) : State :=
  let s := input false
  let r : OpenRun := { (default : OpenRun) with
    task := "a", place := 2, role := Reviewer, claim := "r", entry := 1, generation := 3, retroOpen := isRetro }
  { s with openRuns := [r] }

/-- A retro-open marker at a numbered sibling would suppress its start while the hand-off clears the task wait. -/
theorem retro_survives :
    let s := retroSibling true
    let out := actual s
    ¬ HeldRelease.RetroOpenOffStepPlaces s ∧ ¬ RunningSnapshot s ∧
      out.1.openRuns = s.openRuns ∧ (out.1.tasks.getD 0 default).wait = "" ∧
      out.1.runningAgents.map (·.place) = [1] ∧ LiveKeyId out.1 "a" 2 ∧ ¬ RunningSnapshot out.1 := by
  decide +kernel

/-- The same numbered run without the retro marker can be ended by the hand-off. -/
theorem retro_control :
    let s := retroSibling false
    let out := actual s
    HeldRelease.RetroOpenOffStepPlaces s ∧ RunningSnapshot s ∧ OccupantsApart s ∧
      out.1.openRuns = [] ∧ out.1.runningAgents.map (·.place) = [1, 2] ∧
      RunningSnapshot out.1 ∧ OccupantsApart out.1 := by
  decide +kernel

private def serialInput (together : Bool) : State :=
  let s := input true
  { s with owed := [], tasks := [{ s.tasks.getD 0 default with line := [lead, { peer with together }] }] }

private def serialInputs (s : State) : Prop :=
  AwaitAgentRepeat.Takes s start 0 lead ∧ RunningSnapshot s ∧ C5Frames.DistinctTasks s ∧
    OccupantsApartExcept s (start.task, start.place) ∧ IdsPositive (AwaitAgentRepeat.held s 200 start 0 lead 199).effects

/-- The serial helper writes a task-wide wait even if a raw caller passes it a grouped task. -/
theorem serial_hold_on_group :
    let s := serialInput true
    let out := AwaitAgentRepeat.held s 200 start 0 lead 199
    serialInputs s ∧ out.s.agentWaiters.length = 1 ∧ ¬ HeldRelease.NoGroupedTaskAgentWait out.s ∧
      ¬ RunningSnapshot out.s := by
  unfold serialInputs AwaitAgentRepeat.Takes C5Frames.DistinctTasks IdsPositive
  decide +kernel

theorem serial_hold_control :
    let s := serialInput false
    let out := AwaitAgentRepeat.held s 200 start 0 lead 199
    serialInputs s ∧ out.s.agentWaiters.length = 1 ∧ RunningSnapshot out.s ∧ OccupantsApart out.s ∧
      C5Frames.DistinctTasks out.s := by
  unfold serialInputs AwaitAgentRepeat.Takes C5Frames.DistinctTasks IdsPositive
  decide +kernel

end GroupPreservationBoundary

/-- info: 'Workflow.StrongHandoffPreservedSibling.witness' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms StrongHandoffPreservedSibling.witness
/-- info: 'Workflow.StrongHandoffPreservedSibling.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms StrongHandoffPreservedSibling.control
/-- info: 'Workflow.GroupPreservationBoundary.intermediate_witness' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms GroupPreservationBoundary.intermediate_witness
/-- info: 'Workflow.GroupPreservationBoundary.intermediate_control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms GroupPreservationBoundary.intermediate_control
/-- info: 'Workflow.GroupPreservationBoundary.sibling_witness' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms GroupPreservationBoundary.sibling_witness
/-- info: 'Workflow.GroupPreservationBoundary.sibling_control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms GroupPreservationBoundary.sibling_control
/-- info: 'Workflow.GroupPreservationBoundary.completed_fold_witness' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms GroupPreservationBoundary.completed_fold_witness
/-- info: 'Workflow.GroupPreservationBoundary.running_fold_control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms GroupPreservationBoundary.running_fold_control
/-- info: 'Workflow.GroupPreservationBoundary.preflight_prefix' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms GroupPreservationBoundary.preflight_prefix
/-- info: 'Workflow.GroupPreservationBoundary.preflight_control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms GroupPreservationBoundary.preflight_control
/-- info: 'Workflow.GroupPreservationBoundary.retro_survives' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms GroupPreservationBoundary.retro_survives
/-- info: 'Workflow.GroupPreservationBoundary.retro_control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms GroupPreservationBoundary.retro_control
/-- info: 'Workflow.GroupPreservationBoundary.serial_hold_on_group' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms GroupPreservationBoundary.serial_hold_on_group
/-- info: 'Workflow.GroupPreservationBoundary.serial_hold_control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms GroupPreservationBoundary.serial_hold_control
/-- info: 'Workflow.handoff_decides_one_live_start' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms handoff_decides_one_live_start
/-- info: 'Workflow.handoff_keeps_one_live_start' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms handoff_keeps_one_live_start
/-- info: 'Workflow.oneLiveStart_of' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms oneLiveStart_of
/-- info: 'Workflow.StartAgentRelease.wholeGroupOf_memberView' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms StartAgentRelease.wholeGroupOf_memberView
/-- info: 'Workflow.StartAgentRelease.groupAgentRunning_live_apart' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms StartAgentRelease.groupAgentRunning_live_apart
/-- info: 'Workflow.EntryRowFrame.keeps' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms EntryRowFrame.keeps
/-- info: 'Workflow.snapshot_old_of' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms snapshot_old_of
/-- info: 'Workflow.apart_iff_old' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms apart_iff_old
/-- info: 'Workflow.inv_old_of' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms inv_old_of
/-- info: 'Workflow.MemberWaitsOnOther.witness' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms MemberWaitsOnOther.witness
/-- info: 'Workflow.MemberWaitsOnOther.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms MemberWaitsOnOther.control
/-- info: 'Workflow.SnapshotFault.snapshot_with_y_holds' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms SnapshotFault.snapshot_with_y_holds
/-- info: 'Workflow.SnapshotFault.snapshot_with_y_by_theorem' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms SnapshotFault.snapshot_with_y_by_theorem
/-- info: 'Workflow.SnapshotFault.snapshot_without_y_breaks' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms SnapshotFault.snapshot_without_y_breaks
/-- info: 'Workflow.MergerHandOff.two_starts_owed' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms MergerHandOff.two_starts_owed
/-- info: 'Workflow.MergerHandOff.two_starts_by_theorem' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms MergerHandOff.two_starts_by_theorem
/-- info: 'Workflow.MergerHandOff.owed_beside_live_start' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms MergerHandOff.owed_beside_live_start
/-- info: 'Workflow.invalidAgentWait_waits' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms invalidAgentWait_waits
/-- info: 'Workflow.liveTask_iff_old_of_ungrouped' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms liveTask_iff_old_of_ungrouped
/-- info: 'Workflow.handoff_answer_iff_of_ungrouped' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms handoff_answer_iff_of_ungrouped
/-- info: 'Workflow.StartAgent.group_keeps' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms StartAgent.group_keeps
/-- info: 'Workflow.HandGroup.OnlyMemberOccupants.find?_eq' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms HandGroup.OnlyMemberOccupants.find?_eq
/-- info: 'Workflow.HandGroup.OnlyMemberOccupants.pairwise' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms HandGroup.OnlyMemberOccupants.pairwise
/-- info: 'Workflow.GroupHandoffAnswer.witness' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms GroupHandoffAnswer.witness
/-- info: 'Workflow.GroupHandoffAnswer.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms GroupHandoffAnswer.control
/-- info: 'Workflow.GroupFirstWaits.witness' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms GroupFirstWaits.witness
/-- info: 'Workflow.GroupFirstWaits.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms GroupFirstWaits.control
/-- info: 'Workflow.GroupStoredClaim.waits' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms GroupStoredClaim.waits
/-- info: 'Workflow.GroupStoredClaim.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms GroupStoredClaim.control
/-- info: 'Workflow.GroupStoredClaim.old_inputs_rejected' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms GroupStoredClaim.old_inputs_rejected
/-- info: 'Workflow.GroupStoredClaim.idle_busy' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms GroupStoredClaim.idle_busy
/-- info: 'Workflow.GroupStoredClaim.idle_free' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms GroupStoredClaim.idle_free

/-- info: 'Workflow.reserves_iff_at' depends on axioms: [propext] -/
#guard_msgs in #print axioms reserves_iff_at
/-- info: 'Workflow.RunningSnapshot.fwd' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms RunningSnapshot.fwd
/-- info: 'Workflow.RunningSnapshot.rows' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms RunningSnapshot.rows
/-- info: 'Workflow.RunningSnapshot.stands' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms RunningSnapshot.stands
/-- info: 'Workflow.RunningSnapshot.owned' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms RunningSnapshot.owned
/-- info: 'Workflow.RunningSnapshot.members' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms RunningSnapshot.members
/-- info: 'Workflow.RunningSnapshot.retroPlaces' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms RunningSnapshot.retroPlaces
/-- info: 'Workflow.RunningSnapshot.of_parts' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms RunningSnapshot.of_parts
/-- info: 'Workflow.liveKeyId_of_liveId' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms liveKeyId_of_liveId
/-- info: 'Workflow.liveKeyId_iff_old' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms liveKeyId_iff_old

end Workflow
