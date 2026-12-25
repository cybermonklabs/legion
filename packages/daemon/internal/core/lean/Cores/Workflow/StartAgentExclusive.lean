import Cores.Workflow.StartOneDecider
import Cores.Workflow.C5Queue
import Cores.Workflow.Fact
import Cores.Workflow.HandGroupFacts

/-!
# At most one live start per agent, over the loader's snapshot of the running steps

S2 of the one-decider plan (INFRA-3570): the engine hands the core every start it makes, and the core alone
decides whether the step's agent is free. `NoDoubleStart` (`StartOneDecider.lean`) bounds the starts one hand-off
makes of its own task. This module states the per-agent property: **no two live starts share an agent**, where a
live start is a task that runs at a step reserving an agent and either is not waiting for its agent or is owed a
start at its place by the core (`LiveTask`, `Reserves`, `OneLiveStartPerAgent`).

The core reads which agents are at work from one field, `State.runningAgents`, which the adapter loads at every
fact from the record's running steps (`corerun/workflowcore/load.go:105-113`: one `AgentOccupant` per
`record.RunningStep`, at its place on its task's line (`occupantPlace`), read by `record.Postgres.RunningSteps`,
`record/store.go:636`, from the plan rows alone: `pods.RunningColumn`, every task in the state running or held whose
`step_wait` is empty, and every member of a group of joined steps that has not reported, the one waiting for its agent
among them, `core/workflow/group.go:319-322`). The per-agent property holds only where that snapshot is whole, so the
statement names it as a contract on the state (`RunningSnapshot`):

- the state knows its running agents (`runningAgentsKnown`, which the loader sets);
- the occupants are in strictly ascending order by task, then place, one per task and place (the order Go's
  `rememberRunningAgent` keeps, `core/workflow/agent_wait.go:93-101`, and the copy's, `Step.lean:79-86`: a task holds
  one occupant at each place, so each member of a group of joined steps holds its own; the copy's `put` keeps a sorted
  list sorted, and finds a task's occupant at a place only in one);
- every live start that reserves an agent has an occupant of its task at its place, not held by its children, whose
  names are the agent that start runs as (`agentOf`: the line's planned agent, and the claim agent the task's own
  running step at its place is stored under, else the line's).

A task's live start is its start at its own place, the one `OneLiveStartPerAgent` reads, so an occupant counts as a live
start only where it stands at its task's place (`LiveId`): a member's occupant at another place is no live start of its
task. A group's members do not share a running agent in Go (`groupAgentRunning`, `core/workflow/group.go:323-343`, read
by `agentWaitReady`'s member branch, `core/workflow/agent_wait.go:318-329`), but the record lists a member waiting for
its agent as running beside the member that holds it, so the occupants of one task's places are not kept apart here
(`StartAgentRelease.SharedMemberAgent`); nor is a member's occupant at another place kept apart from another task's
(`MemberWaitsOnOther`).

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
does not stop either: it counts the merging tasks of a plan (`manyMerges`, `plan/validate.go:836-840`), a rule the
several-merges work lifts, and lets a plan name one agent for a merge and for another step (`AgentOf`,
`plan/validate.go:826`). p-several-merges (#6115) strengthens the guarantee: there a merge reserves its merger's agent.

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
def WaitsAt (s : State) (t : Task) : Prop :=
  ∃ w ∈ s.agentWaiters, w.task = t.id ∧ w.place = t.«at» ∧ invalidAgentWait s w = ""

instance (s : State) (t : Task) : Decidable (WaitsAt s t) := by unfold WaitsAt; infer_instance

/-- A task's start is live: the task runs, its agent is not held by its children, and it waits for nothing and its
start at its place is held in no agent queue, or the core owes it a start at its place and role. "Waits for nothing"
is the record's own reading of a running step: `pods.RunningColumn` (`pods/pods.go:385`) lists a task in the state
running or held only where its `step_wait` is empty, so a task that waits for its agent, for a join or for an
attestation is no running step, and the loader gives it no occupant. A group's first member that waits for its agent
leaves the task's `step_wait` empty (`waitMember`), and the record lists it as running all the same
(`core/workflow/group.go:319-322`), but a start held in the queue is no live start (`WaitsAt`). -/
def LiveTask (s : State) (t : Task) : Prop :=
  t.state = TaskRunning ∧ t.agentHeldByChildren = false ∧
    (grouped t = true → tookReport t t.«at» = false) ∧
    ((t.wait = "" ∧ ¬ WaitsAt s t) ∨ ∃ o ∈ s.owed, o.task = t.id ∧ o.place = t.«at» ∧ o.role = (stepAt t t.«at»).1.role)

instance (s : State) (t : Task) : Decidable (LiveTask s t) := by unfold LiveTask; infer_instance

/-- The liveness before groups: the task waits for nothing, or the core owes it a start at its place and role. -/
def LiveTaskOld (s : State) (t : Task) : Prop :=
  t.state = TaskRunning ∧ t.agentHeldByChildren = false ∧
    (t.wait = "" ∨ ∃ o ∈ s.owed, o.task = t.id ∧ o.place = t.«at» ∧ o.role = (stepAt t t.«at»).1.role)

instance (s : State) (t : Task) : Decidable (LiveTaskOld s t) := by unfold LiveTaskOld; infer_instance

/-- When an already reported group head and a valid start held at the task's place are excluded, liveness reads as
it did before groups. -/
theorem liveTask_iff_old {s : State} {t : Task} (hr : grouped t = true → tookReport t t.«at» = false)
    (h : t.wait = "" → ¬ WaitsAt s t) : LiveTask s t ↔ LiveTaskOld s t := by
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
    (hu : u.id ≠ x) : WaitsAt b u ↔ WaitsAt a u := by
  unfold WaitsAt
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

/-- The step of `t` at `p` reserves an agent: `Reserves` read at the place `p` (at `t`'s own place it is `Reserves`,
`reserves_iff_at`). A member of a group of joined steps reserves the agent of its own step. -/
def ReservesAt (s : State) (t : Task) (p : Int64) : Prop :=
  t.id ≠ "" ∧ (stepAt t p).2 = true ∧ claimOf s t p ≠ "" ∧ (stepAt t p).1.owner = false ∧
    (stepAt t p).1.phase ≠ Merging ∧ (stepAt t p).1.phase ≠ Accepting

instance (s : State) (t : Task) (p : Int64) : Decidable (ReservesAt s t p) := by unfold ReservesAt; infer_instance

theorem reserves_iff_at (s : State) (t : Task) : Reserves s t ↔ ReservesAt s t t.«at» := Iff.rfl

/-- A member of `t`'s group at `p`, other than `t`'s own place, holds a live start: it stands (`memberStanding`), the
group has not taken its report (`tookReport`, the accepted-report mask), and it holds its agent the way Go's
`groupAgentRunning` reads a member as holding one (`core/workflow/group.go:323-343`; the copy's, `Step.lean:31-37`):
an open run of it in the state's generation, or a start owed to it. A member waiting for its agent holds neither. -/
def MemberLive (s : State) (t : Task) (p : Int64) : Prop :=
  p ≠ t.«at» ∧ memberStanding t p = true ∧ tookReport t p = false ∧
    ((∃ r ∈ s.openRuns, r.task = t.id ∧ r.generation = s.generation ∧ r.place = p) ∨
      ∃ o ∈ s.owed, o.task = t.id ∧ o.place = p)

instance (s : State) (t : Task) (p : Int64) : Decidable (MemberLive s t p) := by unfold MemberLive; infer_instance

/-- The key `(t.id, p)` holds a live start: `t`'s own start at its place (`LiveTask`), or a member's at another place
of its group (`MemberLive`). -/
def LiveKey (s : State) (t : Task) (p : Int64) : Prop := (p = t.«at» ∧ LiveTask s t) ∨ MemberLive s t p

instance (s : State) (t : Task) (p : Int64) : Decidable (LiveKey s t p) := by unfold LiveKey; infer_instance

/-- Some task of id `id` holds a live start at `place` that reserves an agent. -/
def LiveKeyId (s : State) (id : String) (place : Int64) : Prop :=
  ∃ t ∈ s.tasks, t.id = id ∧ LiveKey s t place ∧ ReservesAt s t place

instance (s : State) (id : String) (place : Int64) : Decidable (LiveKeyId s id place) := by
  unfold LiveKeyId; infer_instance

/-- `t` stands as the record's running read lists a task (`pods.RunningColumn`, `pods/pods.go:388-398`): in a state
the read takes (record `running` or `held`, the copy's `TaskRunning`, `TaskHeld` and `TaskHeldForChildren`,
`corerun/workflowcore/line.go:232-238`), waiting for nothing (`t.step_wait = ''`), and not the owner of the issue's
wait on its children, whose rows the read leaves out (`record/store.go:649`, `record/record_holds.go:341-346`). -/
def RowStands (s : State) (t : Task) : Prop :=
  (t.state = TaskRunning ∨ t.state = TaskHeld ∨ t.state = TaskHeldForChildren) ∧ t.wait = "" ∧
    s.childrenWait.owner ≠ t.id

instance (s : State) (t : Task) : Decidable (RowStands s t) := by unfold RowStands; infer_instance

/-- The row of an owner's step: the record loads it with no agent names (`record/record_running.go:171-172, 196-197`;
`plan.StoredAgentName` is empty for the key `owner`, `plan/plan.go:109-111, 125`). The core never records one
(`rememberRunningAgent` refuses an owner's step, `Step.lean:80`). -/
def OwnerRow (s : State) (a : AgentOccupant) (t : Task) : Prop :=
  RowStands s t ∧ a.place = t.«at» ∧ (stepAt t t.«at»).1.owner = true ∧ a.agent = "" ∧ a.claimAgent = ""

/-- The row of a merge: the record loads it as the merger's, both names `merger` (`record/record_running.go:161-162,
172, 185`; `claim.go:29`), where the issue is not held for its children. The core never records one. -/
def MergeRow (s : State) (a : AgentOccupant) (t : Task) : Prop :=
  RowStands s t ∧ a.place = t.«at» ∧ (stepAt t t.«at»).1.phase = Merging ∧ a.agent = Merger ∧ a.claimAgent = Merger

/-- The row of a retro no step of the type implementation runs: the record loads it with no agent names
(`record/record_running.go:168-169`). -/
def UnclaimedRetroRow (s : State) (a : AgentOccupant) (t : Task) : Prop :=
  RowStands s t ∧ a.place = t.«at» ∧ (stepAt t t.«at»).1.phase = Retro ∧ a.agent = "" ∧ a.claimAgent = ""

/-- The row of a held task (record `held` for a reason other than its children, the copy's `TaskHeld`), at its place
or at a member's place of its join (`pods/pods.go:384-385, 391`; `corerun/workflowcore/line.go:237-238`). A held task
holds no live start. -/
def HeldRow (s : State) (a : AgentOccupant) (t : Task) : Prop :=
  RowStands s t ∧ t.state = TaskHeld ∧ (a.place = t.«at» ∨ (groupOf t).contains a.place = true)

/-- Legacy: the core's own occupant of a task held for its children at its retro or merge, at its own place exactly
(`rememberHeldRetroAgent`, `Step.lean:88-97`; Go's `core/workflow/agent_wait.go:104-121`). The retro hold that puts
the task there makes it the owner of the issue's wait on children (`holdRetro`, `Tree.lean:237-239`), whose rows the
record's read leaves out (`record/store.go:649`, `record/record_holds.go:341-346`), so no load lists it; the class
reads neither the wait's owner nor the task's wait. The core-holds cut deletes this class with `TaskHeldForChildren`. -/
def HeldRetroRow (_s : State) (a : AgentOccupant) (t : Task) : Prop :=
  t.state = TaskHeldForChildren ∧ a.place = t.«at»

/-- Legacy: the retro row the record reads for a task held for its children at the merge of a line with no retro,
where the issue itself is held for its children: the merge row read as the retro's (`record/record_running.go:123-127`)
at the line's retro place, which that line lacks, so the loader places it at 0 (`corerun/workflowcore/line.go:41,
93-100`). The core's own occupant of that task stands at its place instead (`HeldRetroRow`). Deleted with
`TaskHeldForChildren` on the core-holds cut. -/
def PlaceZeroRow (a : AgentOccupant) (t : Task) : Prop :=
  a.place = 0 ∧ t.state = TaskHeldForChildren ∧ t.wait = "" ∧ (stepAt t t.«at»).1.phase = Merging ∧
    (t.line.any fun step => step.phase == Retro) = false

/-- The row of a member of a running task's join at its own place, other than the task's: the record lists every
step joined to the task's place (`pods/pods.go:433-434, 474`) at its own place (`record/record_running.go:156-157,
164`; `corerun/workflowcore/load.go:236-237`), but for one the group took the report of (`t.join_reported`) and one
whose start waits in a live agent-wait obligation (`pods/pods.go:392-398`; the copy's valid member wait). It holds no
live start where it has neither an open run nor an owed start (`MemberLive`). -/
def StandingMemberRow (s : State) (a : AgentOccupant) (t : Task) : Prop :=
  RowStands s t ∧ t.state = TaskRunning ∧ a.place ≠ t.«at» ∧ (groupOf t).contains a.place = true ∧
    grouped t = true ∧ tookReport t a.place = false ∧
    ¬ (∃ w ∈ s.agentWaiters, w.task = t.id ∧ w.place = a.place ∧ invalidAgentWait s w = "")

/-- Legacy: the core's own occupant of a running task whose start the issue's wait on children holds
(`agentHeldByChildren`, the loader's `record.StartHeldByChildren`, `corerun/workflowcore/load.go:97-98`), at its
place: a free hand-off of its start owes the start and records it (`rememberRunningAgent` reads no hold, the copy's
`Step.lean:79-86`; Go's `core/workflow/agent_wait.go:89-101`; the hand-off's guard reads neither the hold nor the
task's wait, `agent_wait.go:366`), and the record's next load leaves the wait's owner out (`record/store.go:649`,
`record/record_holds.go:341-346`). Its step is no merge (`rememberRunningAgent` records none, `Step.lean:80`). The
task waits for nothing, or the start of its step at its place is owed (the form `OwedAt` names,
`StartAgentStep.lean`). It is no live key (`LiveTask` needs the start unheld). Deleted with the children-held start on
the core-holds cut. -/
def ChildHeldRow (s : State) (a : AgentOccupant) (t : Task) : Prop :=
  t.state = TaskRunning ∧ t.agentHeldByChildren = true ∧ (a.place = t.«at» ∧ (stepAt t t.«at»).1.phase ≠ Merging) ∧
    (t.wait = "" ∨ ∃ o ∈ s.owed, o.task = t.id ∧ o.place = t.«at» ∧ o.role = (stepAt t t.«at»).1.role)

/-- The row of a running task at its acceptance, at its place: the record lists a running task at its step whatever its
phase (`pods/pods.go:388-398`, `stepsColumn` `pods/pods.go:465-486` selects every ordinary plan row with a role), an
acceptance among them, under its plan identity (`record/record_running.go:156-197`); and the core's own free hand-off
of a start at an acceptance owes it and records it (`enterReady` has no acceptance branch, `rememberRunningAgent`
refuses no acceptance, the copy's `Step.lean:79-86`; Go's `core/workflow/agent_wait.go:89-101`). An acceptance
reserves no agent (`ReservesAt`), so the row is no live key. The task waits for nothing, or the start of its step at
its place is owed. -/
def AcceptanceRow (s : State) (a : AgentOccupant) (t : Task) : Prop :=
  t.state = TaskRunning ∧ a.place = t.«at» ∧ (stepAt t t.«at»).1.phase = Accepting ∧
    (t.wait = "" ∨ ∃ o ∈ s.owed, o.task = t.id ∧ o.place = t.«at» ∧ o.role = (stepAt t t.«at»).1.role)

/-- An occupant is a row the loader may record (`corerun/workflowcore/load.go:105-113` appends every row of
`record.Postgres.RunningSteps`, `record/store.go:644-650`, with no filter; Go's core adds one only through
`rememberRunningAgent`, `core/workflow/agent_wait.go:89-101`, and `rememberHeldRetroAgent`, `:104-121`), none held by
its children (`ChildrenHeld` is never true when loaded: `record/record_holds.go:164` against `:345-346`; the core
writes `false`): a live key that reserves an agent, at its exact place, or one of the exact standing classes above,
each named by its source. No other occupant is admitted: a stale one (`StaleSoleOccupant`, and the copy's own
`RejoinKeepsOccupant` and `MemberWaitKeepsOccupant`, `StartAgentRelease.lean`) is refused. -/
def RecordedRow (s : State) (a : AgentOccupant) : Prop :=
  a.childrenHeld = false ∧ ∃ t ∈ s.tasks, t.id = a.task ∧
    ((LiveKey s t a.place ∧ ReservesAt s t a.place) ∨ OwnerRow s a t ∨ MergeRow s a t ∨ UnclaimedRetroRow s a t ∨
      HeldRow s a t ∨ HeldRetroRow s a t ∨ PlaceZeroRow a t ∨ StandingMemberRow s a t ∨ ChildHeldRow s a t ∨
      AcceptanceRow s a t)

instance (s : State) (a : AgentOccupant) : Decidable (RecordedRow s a) := by
  unfold RecordedRow OwnerRow MergeRow UnclaimedRetroRow HeldRow HeldRetroRow PlaceZeroRow StandingMemberRow
    ChildHeldRow AcceptanceRow
  infer_instance

/-- The contract before reverse coverage: the running agents are known, in order by task then place, and every live
start that reserves an agent has an occupant of its task at its place, not held by its children, holding the agent
that start runs as. It says nothing of an occupant no live start names (`StaleSoleOccupant`). -/
def RunningSnapshotFwd (s : State) : Prop :=
  s.runningAgentsKnown = true ∧ s.runningAgents.Pairwise OccBefore ∧
    ∀ t ∈ s.tasks, LiveTask s t → Reserves s t →
      ∃ a ∈ s.runningAgents, a.task = t.id ∧ a.place = t.«at» ∧ a.childrenHeld = false ∧ Occupies a (agentOf s t)

instance (s : State) : Decidable (RunningSnapshotFwd s) := by unfold RunningSnapshotFwd; infer_instance

/-- An occupant stands as the record's running read lists a row (Main's G5 ruling, 2026-12-21): its task waits for
nothing (the read takes a task only where `t.step_wait = ''`, `pods/pods.go:391`), and no valid held start stands at
its key (the read leaves out a joined member with a live agent-wait obligation, `pods/pods.go:392-398`; a task in no
group has no valid held start at its key while it waits for nothing, `invalidAgentWait`). The two child-held classes are
the only exceptions: a task held for its children (`HeldRetroRow`) and a task whose start the children wait holds
(`ChildHeldRow`), both the core's own occupants, which no load lists. -/
def Stands (s : State) (a : AgentOccupant) : Prop :=
  ∃ t ∈ s.tasks, t.id = a.task ∧ (t.state = TaskHeldForChildren ∨ t.agentHeldByChildren = true ∨
    (t.wait = "" ∧ ¬ ∃ w ∈ s.agentWaiters, w.task = t.id ∧ w.place = a.place ∧ invalidAgentWait s w = ""))

instance (s : State) (a : AgentOccupant) : Decidable (Stands s a) := by unfold Stands; infer_instance

/-- Every occupant stands (`Stands`). -/
def OccupantStands (s : State) : Prop := ∀ a ∈ s.runningAgents, Stands s a

instance (s : State) : Decidable (OccupantStands s) := by unfold OccupantStands; infer_instance

/-- Every held start the state keeps is the core's own: its episode is the obligation that opened it (Main's G4
ruling, 2026-12-21: a load invariant every transition keeps). The loader reads the core's own start obligations, each
with the episode that opened it, and skips a wait row whose mark names no open obligation
(`corerun/workflowcore/settle_inputs.go:99-157`); the core adds a held start only with the id of the `await_agent` it
emits (`waitAgent`, `waitMember`), above 0 under the step's id contract (`IdsPositive`). -/
def HeldStartsOwned (s : State) : Prop := ∀ w ∈ s.agentWaiters, w.episode ≠ 0

instance (s : State) : Decidable (HeldStartsOwned s) := by unfold HeldStartsOwned; infer_instance

/-- The loader's contract on the state (`corerun/workflowcore/load.go:105-113`, `record/store.go:644-650`): the running
agents are known, one occupant per task and place in ascending order by task, then place, every live start that
reserves an agent has an occupant of its task at its place, not held by its children, holding the agent that start
runs as, every occupant is a row the loader may record (`RecordedRow`), every occupant stands (`OccupantStands`), and
every held start is the core's own (`HeldStartsOwned`). The last three are proved of every transition, not assumed;
the loader establishes them at load. -/
def RunningSnapshot (s : State) : Prop :=
  s.runningAgentsKnown = true ∧ s.runningAgents.Pairwise OccBefore ∧
    (∀ t ∈ s.tasks, LiveTask s t → Reserves s t →
      ∃ a ∈ s.runningAgents, a.task = t.id ∧ a.place = t.«at» ∧ a.childrenHeld = false ∧ Occupies a (agentOf s t)) ∧
    (∀ a ∈ s.runningAgents, RecordedRow s a) ∧ OccupantStands s ∧ HeldStartsOwned s

instance (s : State) : Decidable (RunningSnapshot s) := by unfold RunningSnapshot; infer_instance

theorem RunningSnapshot.fwd {s : State} (h : RunningSnapshot s) : RunningSnapshotFwd s := ⟨h.1, h.2.1, h.2.2.1⟩

/-- The reverse coverage of a whole snapshot. -/
theorem RunningSnapshot.rows {s : State} (h : RunningSnapshot s) : ∀ a ∈ s.runningAgents, RecordedRow s a :=
  h.2.2.2.1

/-- Every occupant of a whole snapshot stands. -/
theorem RunningSnapshot.stands {s : State} (h : RunningSnapshot s) : OccupantStands s := h.2.2.2.2.1

/-- Every held start of a whole snapshot is the core's own. -/
theorem RunningSnapshot.owned {s : State} (h : RunningSnapshot s) : HeldStartsOwned s := h.2.2.2.2.2

/-- Some task of `s` with the id `id` stands at `place` with a live start that reserves an agent: an occupant of `id`
at `place` is a live start of its task. A member's occupant at another place than its task's is none. -/
def LiveId (s : State) (id : String) (place : Int64) : Prop :=
  ∃ t ∈ s.tasks, t.id = id ∧ t.«at» = place ∧ LiveTask s t ∧ Reserves s t

instance (s : State) (id : String) (place : Int64) : Decidable (LiveId s id place) := by
  unfold LiveId; infer_instance

/-- At a task's own place a live key is its live start: `LiveKeyId` there is `LiveId`. -/
theorem liveKeyId_of_liveId {s : State} {id : String} {p : Int64} (h : LiveId s id p) : LiveKeyId s id p := by
  obtain ⟨t, ht, hid, hp, hl, hr⟩ := h
  exact ⟨t, ht, hid, Or.inl ⟨hp.symm, hl⟩, by rw [← hp]; exact hr⟩

/-- The occupants of live keys are apart: two of distinct keys `(task, place)`, two members of one task among them,
neither held by its children, each a live key that reserves an agent, share no agent under Go's match (`agentsMatch`,
`core/workflow/agent_wait.go`: the same nonempty planned agent or the same nonempty claim agent). -/
def OccupantsApart (s : State) : Prop :=
  ∀ a ∈ s.runningAgents, ∀ b ∈ s.runningAgents, (a.task, a.place) ≠ (b.task, b.place) → a.childrenHeld = false →
    b.childrenHeld = false → LiveKeyId s a.task a.place → LiveKeyId s b.task b.place →
      agentsMatch ⟨a.agent, a.claimAgent⟩ ⟨b.agent, b.claimAgent⟩ = false

instance (s : State) : Decidable (OccupantsApart s) := by unfold OccupantsApart; infer_instance

/-- The occupants of live keys are apart, but for pairs with the handed key `(x, p)`: at a hand-off the record already
lists the handed start's step as a running row (`RunningColumn` reads a task at its step whose `step_wait` is empty),
before the core decides whether it starts or waits, so the occupant at that key is not yet a decided start. Every other
key of `x`, a member of its group started earlier among them, is a decided start. Under one occupant per task, at its
task's place, leaving out the key is leaving out the task. -/
def OccupantsApartBut (s : State) (x : String) (p : Int64) : Prop :=
  ∀ a ∈ s.runningAgents, ∀ b ∈ s.runningAgents, (a.task, a.place) ≠ (b.task, b.place) →
    (a.task, a.place) ≠ (x, p) → (b.task, b.place) ≠ (x, p) →
    a.childrenHeld = false → b.childrenHeld = false → LiveKeyId s a.task a.place → LiveKeyId s b.task b.place →
      agentsMatch ⟨a.agent, a.claimAgent⟩ ⟨b.agent, b.claimAgent⟩ = false

instance (s : State) (x : String) (p : Int64) : Decidable (OccupantsApartBut s x p) := by
  unfold OccupantsApartBut; infer_instance

theorem apartBut_of {s : State} (h : OccupantsApart s) (x : String) (p : Int64) : OccupantsApartBut s x p :=
  fun a ha b hb hab _ _ hac hbc hla hlb => h a ha b hb hab hac hbc hla hlb

/-- Over a whole snapshot, occupants apart are live starts apart. -/
theorem oneLiveStart_of {s : State} (h1 : RunningSnapshot s) (h2 : OccupantsApart s) : OneLiveStartPerAgent s := by
  intro t ht u hu hne hlt hrt hlu hru
  obtain ⟨a, ha, hat, hap, hac, hap', hac'⟩ := h1.2.2.1 t ht hlt hrt
  obtain ⟨b, hb, hbt, hbp, hbc, hbp', hbc'⟩ := h1.2.2.1 u hu hlu hru
  have hkey : (a.task, a.place) ≠ (b.task, b.place) := fun h => hne (by
    rw [← hat, ← hbt]; exact (Prod.mk.inj h).1)
  have h := h2 a ha b hb hkey hac hbc (liveKeyId_of_liveId ⟨t, ht, hat.symm, hap.symm, hlt, hrt⟩)
    (liveKeyId_of_liveId ⟨u, hu, hbt.symm, hbp.symm, hlu, hru⟩)
  simp only [agentsMatch] at h ⊢
  rw [← hap', ← hac', ← hbp', ← hbc']
  exact h

/-- The premise a fact's fresh load gives the core that one state of the copy's run of events need not: every occupant
of a live key of a grouped task that reserves an agent is backed by an owed start or an open run of the generation at
its key, under the agent that start runs as where Go's member busy read reads it (`groupAgentRunning`,
`core/workflow/group.go:323-343`; the copy's `Step.lean:31-37`: `agentOfStep` of the step at the key and the start's
claim). Without it a delivered start, whose owed start the delivery closes and whose run the copy reads from the record
alone, leaves a live sibling the member busy read does not see (`DeliveredSiblingAlias`, StartAgentRelease.lean). The
reload relation that gives it per fact is stated with the run statement (StartAgentWhole.lean). -/
def RunsBacked (s : State) : Prop :=
  ∀ a ∈ s.runningAgents, ∀ t ∈ s.tasks, t.id = a.task → grouped t = true → a.childrenHeld = false →
    LiveKey s t a.place → ReservesAt s t a.place →
      (∃ o ∈ s.owed, o.task = t.id ∧ o.place = a.place ∧ Occupies a (agentOfStep (stepAt t a.place).1 o.claim)) ∨
        ∃ r ∈ s.openRuns, r.task = t.id ∧ r.generation = s.generation ∧ r.place = a.place ∧
          Occupies a (agentOfStep (stepAt t a.place).1 r.claim)

instance (s : State) : Decidable (RunsBacked s) := by unfold RunsBacked; infer_instance

/-! ## The rows the loader may record, carried through a step that keeps every task but one -/

/-- What a step keeps of every task but the one of id `x`, for the rows the loader may record of the others: the other
tasks themselves, their owed starts, open runs and held starts, the generation, the architect, and that the wait on
children is none of theirs where it was none of theirs. -/
structure RowFrame (B S : State) (x : String) : Prop where
  keep : ∀ u ∈ B.tasks, u.id ≠ x → u ∈ S.tasks
  arch : S.ownArchitect = B.ownArchitect
  gen : S.generation = B.generation
  owed : ∀ o : Owed, o.task ≠ x → (o ∈ S.owed ↔ o ∈ B.owed)
  runs : ∀ r : OpenRun, r.task ≠ x → (r ∈ S.openRuns ↔ r ∈ B.openRuns)
  waits : SameWaitsBut B S x
  valid : SameValidBut B S x
  child : ∀ u : Task, u.id ≠ x → B.childrenWait.owner ≠ u.id → S.childrenWait.owner ≠ u.id

theorem RowFrame.live {B S : State} {x : String} (F : RowFrame B S x) {u : Task} (hux : u.id ≠ x) :
    LiveTask S u ↔ LiveTask B u := by
  have ho : (∃ o ∈ S.owed, o.task = u.id ∧ o.place = u.«at» ∧ o.role = (stepAt u u.«at»).1.role) ↔
      (∃ o ∈ B.owed, o.task = u.id ∧ o.place = u.«at» ∧ o.role = (stepAt u u.«at»).1.role) := by
    constructor
    · rintro ⟨o, ho, h1, h2, h3⟩
      exact ⟨o, (F.owed o (h1 ▸ hux)).1 ho, h1, h2, h3⟩
    · rintro ⟨o, ho, h1, h2, h3⟩
      exact ⟨o, (F.owed o (h1 ▸ hux)).2 ho, h1, h2, h3⟩
  unfold LiveTask
  rw [ho, waitsAt_iff F.waits F.valid hux]

theorem RowFrame.reservesAt {B S : State} {x : String} (F : RowFrame B S x) (u : Task) (p : Int64) :
    ReservesAt S u p ↔ ReservesAt B u p := by
  unfold ReservesAt claimOf
  rw [F.arch]

theorem RowFrame.memberLive {B S : State} {x : String} (F : RowFrame B S x) {u : Task} (hux : u.id ≠ x) (p : Int64) :
    MemberLive S u p ↔ MemberLive B u p := by
  have hr : (∃ r ∈ S.openRuns, r.task = u.id ∧ r.generation = S.generation ∧ r.place = p) ↔
      (∃ r ∈ B.openRuns, r.task = u.id ∧ r.generation = B.generation ∧ r.place = p) := by
    rw [F.gen]
    constructor
    · rintro ⟨r, hr, h1, h2, h3⟩
      exact ⟨r, (F.runs r (h1 ▸ hux)).1 hr, h1, h2, h3⟩
    · rintro ⟨r, hr, h1, h2, h3⟩
      exact ⟨r, (F.runs r (h1 ▸ hux)).2 hr, h1, h2, h3⟩
  have ho : (∃ o ∈ S.owed, o.task = u.id ∧ o.place = p) ↔ (∃ o ∈ B.owed, o.task = u.id ∧ o.place = p) := by
    constructor
    · rintro ⟨o, ho, h1, h2⟩
      exact ⟨o, (F.owed o (h1 ▸ hux)).1 ho, h1, h2⟩
    · rintro ⟨o, ho, h1, h2⟩
      exact ⟨o, (F.owed o (h1 ▸ hux)).2 ho, h1, h2⟩
  unfold MemberLive
  rw [hr, ho]

theorem RowFrame.liveKey {B S : State} {x : String} (F : RowFrame B S x) {u : Task} (hux : u.id ≠ x) (p : Int64) :
    LiveKey S u p ↔ LiveKey B u p := by
  unfold LiveKey
  rw [F.live hux, F.memberLive hux p]

theorem RowFrame.validAt {B S : State} {x : String} (F : RowFrame B S x) {u : Task} (hux : u.id ≠ x) (p : Int64) :
    (∃ w ∈ S.agentWaiters, w.task = u.id ∧ w.place = p ∧ invalidAgentWait S w = "") ↔
      (∃ w ∈ B.agentWaiters, w.task = u.id ∧ w.place = p ∧ invalidAgentWait B w = "") := by
  constructor
  · rintro ⟨w, hw, h1, h2, h3⟩
    have hwx : w.task ≠ x := h1 ▸ hux
    exact ⟨w, (F.waits w hwx).1 hw, h1, h2, by rw [← F.valid w hwx]; exact h3⟩
  · rintro ⟨w, hw, h1, h2, h3⟩
    have hwx : w.task ≠ x := h1 ▸ hux
    exact ⟨w, (F.waits w hwx).2 hw, h1, h2, by rw [F.valid w hwx]; exact h3⟩

/-- A row the loader may record of a task other than `x` stays one through a step that keeps every task but `x`. -/
theorem RowFrame.recorded {B S : State} {x : String} (F : RowFrame B S x) {a : AgentOccupant} (hax : a.task ≠ x)
    (h : RecordedRow B a) : RecordedRow S a := by
  obtain ⟨hc, t, ht, hid, hcase⟩ := h
  have htx : t.id ≠ x := hid ▸ hax
  have hRS : RowStands B t → RowStands S t := fun ⟨h1, h2, h3⟩ => ⟨h1, h2, F.child t htx h3⟩
  have hOw : (t.wait = "" ∨ ∃ o ∈ B.owed, o.task = t.id ∧ o.place = t.«at» ∧ o.role = (stepAt t t.«at»).1.role) →
      (t.wait = "" ∨ ∃ o ∈ S.owed, o.task = t.id ∧ o.place = t.«at» ∧ o.role = (stepAt t t.«at»).1.role) :=
    fun h => h.imp id fun ⟨o, ho, h2, h3, h4⟩ => ⟨o, (F.owed o (h2 ▸ htx)).2 ho, h2, h3, h4⟩
  refine ⟨hc, t, F.keep t ht htx, hid, ?_⟩
  rcases hcase with ⟨h1, h2⟩ | ⟨h1, h2⟩ | ⟨h1, h2⟩ | ⟨h1, h2⟩ | ⟨h1, h2⟩ | ⟨h1, h2⟩ | h1 |
    ⟨h1, h2, h3, h4, h5, h6, h7⟩ | ⟨h1, h2, h3, h4⟩ | ⟨h1, h2, h3, h4⟩
  · exact Or.inl ⟨(F.liveKey htx _).2 h1, (F.reservesAt t _).2 h2⟩
  · exact Or.inr (Or.inl ⟨hRS h1, h2⟩)
  · exact Or.inr (Or.inr (Or.inl ⟨hRS h1, h2⟩))
  · exact Or.inr (Or.inr (Or.inr (Or.inl ⟨hRS h1, h2⟩)))
  · exact Or.inr (Or.inr (Or.inr (Or.inr (Or.inl ⟨hRS h1, h2⟩))))
  · exact Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inl ⟨h1, h2⟩)))))
  · exact Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inl h1))))))
  · exact Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inl
      ⟨hRS h1, h2, h3, h4, h5, h6, fun hw => h7 ((F.validAt htx _).1 hw)⟩)))))))
  · exact Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inl ⟨h1, h2, h3, hOw h4⟩))))))))
  · exact Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr ⟨h1, h2, h3, hOw h4⟩))))))))

/-- An occupant of a task other than `x` that stands keeps standing through a step that keeps every task but `x`. -/
theorem RowFrame.stands {B S : State} {x : String} (F : RowFrame B S x) {a : AgentOccupant} (hax : a.task ≠ x)
    (h : Stands B a) : Stands S a := by
  obtain ⟨t, ht, hid, hc⟩ := h
  have htx : t.id ≠ x := hid ▸ hax
  refine ⟨t, F.keep t ht htx, hid, ?_⟩
  rcases hc with h1 | h1 | ⟨hw, hnw⟩
  · exact Or.inl h1
  · exact Or.inr (Or.inl h1)
  · exact Or.inr (Or.inr ⟨hw, fun hv => hnw ((F.validAt htx _).1 hv)⟩)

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
  obtain ⟨hk, hs, hc, -⟩ := h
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

/-- Where every occupant stands at its task's place, an occupant is a live key of its task just where its task has a
live start: a member's key stands at another place than its task's. -/
theorem liveKeyId_iff_old {s : State} (hp : AtTaskPlaces s) {a : AgentOccupant}
    (ha : a ∈ s.runningAgents) : LiveKeyId s a.task a.place ↔ LiveIdOld s a.task := by
  constructor
  · rintro ⟨t, ht, hid, hk, hr⟩
    have hat : t.«at» = a.place := hp.2 a ha t ht hid
    rcases hk with ⟨-, hl⟩ | ⟨hne, -⟩
    · exact ⟨t, ht, hid, hl, by show ReservesAt s t t.«at»; rw [hat]; exact hr⟩
    · exact absurd hat.symm hne
  · rintro ⟨t, ht, hid, hl, hr⟩
    have hat : t.«at» = a.place := hp.2 a ha t ht hid
    exact ⟨t, ht, hid, Or.inl ⟨hat.symm, hl⟩, by rw [← hat]; exact hr⟩

/-- Where every occupant stands at its task's place, the apartness by key is the apartness by task: two live keys of
one task would stand at its one place. -/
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
      ((t.wait = "" ∧ ¬ WaitsAt s t) ∨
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

/-- The comparator `rememberRunningAgent` puts occupants in order with: by task, then place (`Step.lean:85-86`; Go's
`core/workflow/agent_wait.go:98-101`). -/
abbrev byTaskPlace : AgentOccupant → AgentOccupant → Ordering :=
  fun a b => (compare a.task b.task).then (compare a.place b.place)

theorem int64_compare_lt (a b : Int64) : compare a b = .lt ↔ a < b := compareOfLessAndEq_eq_lt

theorem int64_compare_gt (a b : Int64) : compare a b = .gt ↔ b < a := by
  rw [Std.OrientedCmp.gt_iff_lt]
  exact compareOfLessAndEq_eq_lt

theorem byTaskPlace_eq {a b : AgentOccupant} : byTaskPlace a b = .eq ↔ a.task = b.task ∧ a.place = b.place := by
  simp only [byTaskPlace, Ordering.then_eq_eq, Std.compare_eq_iff_eq]

theorem OccBefore.trans {a b c : AgentOccupant} (h1 : OccBefore a b) (h2 : OccBefore b c) : OccBefore a c := by
  unfold OccBefore at *
  rcases h1 with h1 | ⟨e1, h1⟩ <;> rcases h2 with h2 | ⟨e2, h2⟩
  · exact Or.inl (String.lt_trans h1 h2)
  · exact Or.inl (e2 ▸ h1)
  · exact Or.inl (by rw [e1]; exact h2)
  · exact Or.inr ⟨e1.trans e2, Int64.lt_trans h1 h2⟩

theorem OccBefore.irrefl (a : AgentOccupant) : ¬ OccBefore a a := by
  unfold OccBefore
  rintro (h | ⟨-, h⟩)
  · exact String.lt_irrefl _ h
  · exact Int64.lt_irrefl h

/-- In a list in the copy's order, an occupant is named by its task and place. -/
theorem unique_of_pairwise {l : List AgentOccupant} (hl : l.Pairwise OccBefore)
    {x y : AgentOccupant} (hx : x ∈ l) (hy : y ∈ l) (ht : x.task = y.task) (hp : x.place = y.place) : x = y := by
  induction l with
  | nil => simp at hx
  | cons c l ih =>
    rw [List.pairwise_cons] at hl
    rcases List.mem_cons.1 hx with rfl | hx' <;> rcases List.mem_cons.1 hy with rfl | hy'
    · rfl
    · have h := hl.1 y hy'
      unfold OccBefore at h
      rw [ht, hp] at h
      exact absurd h (OccBefore.irrefl y)
    · have h := hl.1 x hx'
      unfold OccBefore at h
      rw [← ht, ← hp] at h
      exact absurd h (OccBefore.irrefl x)
    · exact ih hl.2 hx' hy'

/-- The copy's insert of an occupant keeps the occupants in order by task, then place. -/
theorem put_pairwise_occ {l : List AgentOccupant} (hl : l.Pairwise OccBefore) (v : AgentOccupant) :
    (put l v byTaskPlace).Pairwise OccBefore := by
  refine put_pairwise (R := OccBefore) ?_ (fun a b c => OccBefore.trans) ?_ ?_ hl v
  · intro a b
    simp only [byTaskPlace, Ordering.then_eq_lt, string_compare_lt, Std.compare_eq_iff_eq, int64_compare_lt,
      OccBefore]
  · intro a b hlt hne
    have hgt : byTaskPlace a b = .gt := by
      cases h : byTaskPlace a b
      · exact absurd h hlt
      · exact absurd h hne
      · rfl
    simp only [byTaskPlace, Ordering.then_eq_gt, string_compare_gt, Std.compare_eq_iff_eq, int64_compare_gt] at hgt
    unfold OccBefore
    rcases hgt with h | ⟨e1, h⟩
    · exact Or.inl h
    · exact Or.inr ⟨e1.symm, h⟩
  · intro a b h c
    obtain ⟨h1, h2⟩ := byTaskPlace_eq.1 h
    unfold OccBefore
    rw [h1, h2]
    exact ⟨id, id⟩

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

/-- Taking out occupants a test finds nothing of changes nothing the test finds. -/
theorem find?_filter_of {l : List AgentOccupant} {f p : AgentOccupant → Bool}
    (hp : ∀ y, f y = false → p y = false) : (l.filter f).find? p = l.find? p := by
  induction l with
  | nil => rfl
  | cons a l ih =>
    cases hf : f a
    · simp only [List.filter_cons, hf, Bool.false_eq_true, ↓reduceIte, List.find?_cons, hp a hf, ih]
    · simp only [List.filter_cons, hf, ↓reduceIte, List.find?_cons, ih]

/-! ## The occupants an entry puts in or takes out (`HandGroup.OccChange`) -/

/-- One change keeps every occupant it does not name. -/
theorem mem_run_iff {a : AgentOccupant} {x : String} {P : Int64 → Prop} {c : HandGroup.OccChange}
    (hc : c.Of x P) (ha : ¬ (a.task = x ∧ P a.place)) (R : List AgentOccupant) : a ∈ c.run R ↔ a ∈ R := by
  cases c with
  | put v =>
    obtain ⟨h1, h2, -⟩ : v.task = x ∧ P v.place ∧ v.childrenHeld = false := hc
    show a ∈ put R v byTaskPlace ↔ a ∈ R
    have hne : ¬ (a.task = v.task ∧ a.place = v.place) := fun h => ha ⟨h.1.trans h1, h.2 ▸ h2⟩
    constructor
    · intro h
      rcases mem_put h with h | h
      · exact h
      · exact absurd ⟨congrArg AgentOccupant.task h, congrArg AgentOccupant.place h⟩ hne
    · exact fun h => mem_put_of_ne h hne
  | drop task place =>
    obtain ⟨h1, h2⟩ : task = x ∧ P place := hc
    show a ∈ R.filter (fun o => !(o.task == task && o.place == place)) ↔ a ∈ R
    rw [List.mem_filter]
    refine ⟨fun h => h.1, fun h => ⟨h, ?_⟩⟩
    show (!(a.task == task && a.place == place)) = true
    cases hb : (a.task == task && a.place == place)
    · rfl
    · simp only [Bool.and_eq_true, beq_iff_eq] at hb
      exact absurd ⟨hb.1.trans h1, hb.2 ▸ h2⟩ ha

/-- Changes one after another keep every occupant none of them names. -/
theorem mem_runs_iff {a : AgentOccupant} {x : String} {P : Int64 → Prop} (ha : ¬ (a.task = x ∧ P a.place)) :
    ∀ (cs : List HandGroup.OccChange) (R : List AgentOccupant), (∀ c ∈ cs, c.Of x P) →
      (a ∈ cs.foldl (fun l c => c.run l) R ↔ a ∈ R)
  | [], _, _ => Iff.rfl
  | c :: cs, R, h => (mem_runs_iff ha cs (c.run R) fun d hd => h d (List.mem_cons_of_mem _ hd)).trans
      (mem_run_iff (h c List.mem_cons_self) ha R)

/-- An occupant one change leaves is the list's, or one of `x` at a place `P` holds of, not held by its children. -/
theorem mem_run_inv {a : AgentOccupant} {x : String} {P : Int64 → Prop} {c : HandGroup.OccChange} (hc : c.Of x P)
    {R : List AgentOccupant} (h : a ∈ c.run R) : a ∈ R ∨ (a.task = x ∧ P a.place ∧ a.childrenHeld = false) := by
  cases c with
  | put v =>
    obtain ⟨h1, h2, h3⟩ : v.task = x ∧ P v.place ∧ v.childrenHeld = false := hc
    have h' : a ∈ put R v byTaskPlace := h
    rcases mem_put h' with h' | h'
    · exact Or.inl h'
    · rw [h']
      exact Or.inr ⟨h1, h2, h3⟩
  | drop task place =>
    have h' : a ∈ R.filter (fun o => !(o.task == task && o.place == place)) := h
    exact Or.inl (List.mem_filter.1 h').1

theorem mem_runs_inv {a : AgentOccupant} {x : String} {P : Int64 → Prop} :
    ∀ (cs : List HandGroup.OccChange) (R : List AgentOccupant), (∀ c ∈ cs, c.Of x P) →
      a ∈ cs.foldl (fun l c => c.run l) R → a ∈ R ∨ (a.task = x ∧ P a.place ∧ a.childrenHeld = false)
  | [], _, _, h => Or.inl h
  | c :: cs, R, hc, h => by
    rcases mem_runs_inv cs (c.run R) (fun d hd => hc d (List.mem_cons_of_mem _ hd)) h with h1 | h1
    · exact mem_run_inv (hc c List.mem_cons_self) h1
    · exact Or.inr h1

/-- A change keeps the copy's order. -/
theorem run_pairwise (c : HandGroup.OccChange) {R : List AgentOccupant} (h : R.Pairwise OccBefore) :
    (c.run R).Pairwise OccBefore := by
  cases c with
  | put v => exact put_pairwise_occ h v
  | drop task place => exact h.sublist List.filter_sublist

theorem runs_pairwise : ∀ (cs : List HandGroup.OccChange) {R : List AgentOccupant}, R.Pairwise OccBefore →
    (cs.foldl (fun l c => c.run l) R).Pairwise OccBefore
  | [], _, h => h
  | c :: cs, _, h => runs_pairwise cs (run_pairwise c h)

/-- A change of `x`'s occupants at places `P` holds of changes nothing a test finds that finds none of them. -/
theorem find?_run {p : AgentOccupant → Bool} {x : String} {P : Int64 → Prop} {c : HandGroup.OccChange}
    (hc : c.Of x P) (hp : ∀ y, y.task = x → P y.place → p y = false) (R : List AgentOccupant) :
    (c.run R).find? p = R.find? p := by
  cases c with
  | put v =>
    obtain ⟨h1, h2, -⟩ : v.task = x ∧ P v.place ∧ v.childrenHeld = false := hc
    exact find?_put (hp v h1 h2) fun y hy hyp => hp y (hy.trans h1) (hyp ▸ h2)
  | drop task place =>
    obtain ⟨h1, h2⟩ : task = x ∧ P place := hc
    show (R.filter fun o => !(o.task == task && o.place == place)).find? p = R.find? p
    refine find?_filter_of fun y hy => ?_
    have hy' : (!(y.task == task && y.place == place)) = false := hy
    have hb : (y.task == task && y.place == place) = true := by
      cases hc' : (y.task == task && y.place == place)
      · rw [hc'] at hy'
        exact absurd hy' (by decide)
      · rfl
    simp only [Bool.and_eq_true, beq_iff_eq] at hb
    exact hp y (hb.1.trans h1) (hb.2 ▸ h2)

theorem find?_runs {p : AgentOccupant → Bool} {x : String} {P : Int64 → Prop}
    (hp : ∀ y, y.task = x → P y.place → p y = false) :
    ∀ (cs : List HandGroup.OccChange) (R : List AgentOccupant), (∀ c ∈ cs, c.Of x P) →
      (cs.foldl (fun l c => c.run l) R).find? p = R.find? p
  | [], _, _ => rfl
  | c :: cs, R, h => (find?_runs hp cs (c.run R) fun d hd => h d (List.mem_cons_of_mem _ hd)).trans
      (find?_run (h c List.mem_cons_self) hp R)

/-! ## Rows and keys a step leaves -/

/-- A member stands only in a group. -/
theorem grouped_of_standing {t : Task} {p : Int64} (h : memberStanding t p = true) : grouped t = true := by
  unfold memberStanding at h
  simp only [Bool.and_eq_true] at h
  exact h.1.2

/-- A member stands only while its task waits for nothing. -/
theorem wait_of_standing {t : Task} {p : Int64} (h : memberStanding t p = true) : t.wait = "" := by
  unfold memberStanding at h
  simp only [Bool.and_eq_true, beq_iff_eq] at h
  exact h.1.1.2

/-- A task in no group holds no member's live key: its one live key is its own start at its place. -/
theorem liveKey_ungrouped {s : State} {t : Task} (hg : grouped t = false) {p : Int64} (h : LiveKey s t p) :
    p = t.«at» ∧ LiveTask s t := by
  rcases h with h | ⟨-, hm, -⟩
  · exact h
  · exact absurd ((grouped_of_standing hm).symm.trans hg) (by decide)

/-- A task that waits for nothing and stands as a member at no place has no valid held start (a held start of it is
valid only while it waits for its agent, `invalidAgentWait_waits`), so each of its occupants stands. -/
theorem stands_of_quiet {s : State} (hd : C5Frames.DistinctTasks s) {t : Task} (ht : t ∈ s.tasks)
    (hms : ∀ p, memberStanding t p = false) (hw : t.wait = "") (a : AgentOccupant) (hat : a.task = t.id) :
    Stands s a := by
  refine ⟨t, ht, hat.symm, Or.inr (Or.inr ⟨hw, ?_⟩)⟩
  rintro ⟨w, -, hwt, -, hv⟩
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
    exact hms w.place
  have hwa := invalidAgentWait_waits hv hm
  rw [hidx, hget, hw] at hwa
  exact absurd hwa (by decide)

/-- A task in no group stands as a member nowhere: a task in no group that waits for nothing has occupants that
stand. -/
theorem stands_of_idle {s : State} (hd : C5Frames.DistinctTasks s) {t : Task} (ht : t ∈ s.tasks)
    (hg : grouped t = false) (hw : t.wait = "") (a : AgentOccupant) (hat : a.task = t.id) : Stands s a :=
  stands_of_quiet hd ht (fun p => by
    cases hm : memberStanding t p
    · rfl
    · exact absurd ((grouped_of_standing hm).symm.trans hg) (by decide)) hw a hat

/-- The test of a task owed at one task's place and role fails for a task owed to another. -/
theorem not_match_of_task_ne {o : Owed} {x : String} {b c : Bool} (h : o.task ≠ x) :
    (!(o.task == x && b && c)) = true := by
  have h0 : (o.task == x) = false := by simpa using h
  rw [h0]
  rfl

/-- Replacing the task at `ti` keeps every task of another id. -/
theorem mem_set_of_id_ne {l : List Task} {ti : Nat} {x u : Task} (hu : u ∈ l)
    (hne : u.id ≠ (l.getD ti default).id) : u ∈ l.set ti x := by
  obtain ⟨j, hj, rfl⟩ := List.mem_iff_getElem.1 hu
  have hji : j ≠ ti := by
    rintro rfl
    apply hne
    rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hj, Option.getD_some]
  rw [List.mem_iff_getElem]
  exact ⟨j, by simpa using hj, by rw [List.getElem_set_ne (Ne.symm hji)]⟩

/-- A live key of a task other than `x` after a step that keeps every task but `x` was one before it. -/
theorem liveKeyId_of_frame {B S : State} {x : String} (F : RowFrame B S x)
    (hback : ∀ u ∈ S.tasks, u.id ≠ x → u ∈ B.tasks) {id : String} {p : Int64} (hid : id ≠ x)
    (h : LiveKeyId S id p) : LiveKeyId B id p := by
  obtain ⟨u, hu, hux, hk, hr⟩ := h
  have hut : u.id ≠ x := by rw [hux]; exact hid
  exact ⟨u, hback u hu hut, hux, (F.liveKey hut p).1 hk, (F.reservesAt u p).1 hr⟩

/-- A row the loader may record stays one through a step that keeps the tasks, the architect, the generation, the wait
on children and the open runs, and changes held starts and owed tasks only at the keys `(x, p)` with `P p`, where the
occupant's own key, if it is one of them, keeps its held starts and is owed its step's start. -/
theorem recorded_step {B S : State} {x : String} {P : Int64 → Prop} (ht : S.tasks = B.tasks)
    (ha : S.ownArchitect = B.ownArchitect) (hg : S.generation = B.generation) (hc : S.childrenWait = B.childrenWait)
    (hr : S.openRuns = B.openRuns)
    (ho : ∀ o : Owed, ¬ (o.task = x ∧ P o.place) → (o ∈ S.owed ↔ o ∈ B.owed))
    (hw : ∀ w : AgentWaiter, ¬ (w.task = x ∧ P w.place) → (w ∈ S.agentWaiters ↔ w ∈ B.agentWaiters))
    {a : AgentOccupant}
    (hkey : a.task = x → P a.place →
      (∀ w : AgentWaiter, w.task = x → w.place = a.place → (w ∈ S.agentWaiters ↔ w ∈ B.agentWaiters)) ∧
        ∀ u ∈ B.tasks, u.id = x →
          ∃ o ∈ S.owed, o.task = x ∧ o.place = a.place ∧ o.role = (stepAt u a.place).1.role)
    (h : RecordedRow B a) : RecordedRow S a := by
  obtain ⟨hcH, t, htm, hid, hcase⟩ := h
  have hv : ∀ w, invalidAgentWait S w = invalidAgentWait B w := fun w => HandGroup.invalidAgentWait_congr hg ht ha w
  have hwAt : ∀ w : AgentWaiter, w.task = t.id → w.place = a.place →
      (w ∈ S.agentWaiters ↔ w ∈ B.agentWaiters) := by
    intro w h1 h2
    by_cases hk : a.task = x ∧ P a.place
    · exact (hkey hk.1 hk.2).1 w (h1.trans (hid.trans hk.1)) h2
    · exact hw w fun h => hk ⟨hid.symm.trans (h1.symm.trans h.1), h2 ▸ h.2⟩
  have hO1 : (∃ o ∈ B.owed, o.task = t.id ∧ o.place = a.place) → ∃ o ∈ S.owed, o.task = t.id ∧ o.place = a.place := by
    rintro ⟨o, ho', h1, h2⟩
    by_cases hk : a.task = x ∧ P a.place
    · obtain ⟨o', ho'', h1', h2', -⟩ := (hkey hk.1 hk.2).2 t htm (hid.trans hk.1)
      exact ⟨o', ho'', h1'.trans (hid.trans hk.1).symm, h2'⟩
    · exact ⟨o, (ho o fun h => hk ⟨hid.symm.trans (h1.symm.trans h.1), h2 ▸ h.2⟩).2 ho', h1, h2⟩
  have hO2 : a.place = t.«at» →
      (∃ o ∈ B.owed, o.task = t.id ∧ o.place = t.«at» ∧ o.role = (stepAt t t.«at»).1.role) →
        ∃ o ∈ S.owed, o.task = t.id ∧ o.place = t.«at» ∧ o.role = (stepAt t t.«at»).1.role := by
    rintro hp ⟨o, ho', h1, h2, h3⟩
    by_cases hk : a.task = x ∧ P a.place
    · obtain ⟨o', ho'', h1', h2', h3'⟩ := (hkey hk.1 hk.2).2 t htm (hid.trans hk.1)
      refine ⟨o', ho'', h1'.trans (hid.trans hk.1).symm, h2'.trans hp, ?_⟩
      rw [h3', hp]
    · exact ⟨o, (ho o fun h => hk ⟨hid.symm.trans (h1.symm.trans h.1), (h2.trans hp.symm) ▸ h.2⟩).2 ho', h1, h2, h3⟩
  have hRS : RowStands B t → RowStands S t := fun ⟨h1, h2, h3⟩ => ⟨h1, h2, by rw [hc]; exact h3⟩
  have hres : ∀ p, ReservesAt B t p → ReservesAt S t p := by
    intro p h
    unfold ReservesAt claimOf at h ⊢
    rw [ha]
    exact h
  have hvalid : (∃ w ∈ S.agentWaiters, w.task = t.id ∧ w.place = a.place ∧ invalidAgentWait S w = "") →
      ∃ w ∈ B.agentWaiters, w.task = t.id ∧ w.place = a.place ∧ invalidAgentWait B w = "" :=
    fun ⟨w, hw', h1, h2, h3⟩ => ⟨w, (hwAt w h1 h2).1 hw', h1, h2, by rw [← hv]; exact h3⟩
  have hOw : a.place = t.«at» →
      (t.wait = "" ∨ ∃ o ∈ B.owed, o.task = t.id ∧ o.place = t.«at» ∧ o.role = (stepAt t t.«at»).1.role) →
        (t.wait = "" ∨ ∃ o ∈ S.owed, o.task = t.id ∧ o.place = t.«at» ∧ o.role = (stepAt t t.«at»).1.role) :=
    fun hp h => h.imp id (hO2 hp)
  refine ⟨hcH, t, by rw [ht]; exact htm, hid, ?_⟩
  rcases hcase with ⟨hk, hr'⟩ | ⟨h1, h2⟩ | ⟨h1, h2⟩ | ⟨h1, h2⟩ | ⟨h1, h2⟩ | h1 | h1 |
    ⟨h1, h2, h3, h4, h5, h6, h7⟩ | ⟨h1, h2, h3, h4⟩ | ⟨h1, h2, h3, h4⟩
  · refine Or.inl ⟨?_, hres _ hr'⟩
    rcases hk with ⟨hp, hl1, hl2, hl3, hl4⟩ | ⟨m1, m2, m3, m4⟩
    · refine Or.inl ⟨hp, hl1, hl2, hl3, ?_⟩
      rcases hl4 with ⟨hw0, hnw⟩ | hown
      · exact Or.inl ⟨hw0, fun ⟨w, hw', h1, h2, h3⟩ =>
          hnw ⟨w, (hwAt w h1 (h2.trans hp.symm)).1 hw', h1, h2, by rw [← hv]; exact h3⟩⟩
      · exact Or.inr (hO2 hp hown)
    · refine Or.inr ⟨m1, m2, m3, ?_⟩
      rcases m4 with ⟨r, hr0, r1, r2, r3⟩ | hown
      · exact Or.inl ⟨r, by rw [hr]; exact hr0, r1, by rw [hg]; exact r2, r3⟩
      · exact Or.inr (hO1 hown)
  · exact Or.inr (Or.inl ⟨hRS h1, h2⟩)
  · exact Or.inr (Or.inr (Or.inl ⟨hRS h1, h2⟩))
  · exact Or.inr (Or.inr (Or.inr (Or.inl ⟨hRS h1, h2⟩)))
  · exact Or.inr (Or.inr (Or.inr (Or.inr (Or.inl ⟨hRS h1, h2⟩))))
  · exact Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inl h1)))))
  · exact Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inl h1))))))
  · exact Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inl
      ⟨hRS h1, h2, h3, h4, h5, h6, fun hw' => h7 (hvalid hw')⟩)))))))
  · exact Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inl
      ⟨h1, h2, h3, hOw h3.1 h4⟩))))))))
  · exact Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr
      ⟨h1, h2, h3, hOw h2 h4⟩))))))))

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

/-- The busy answer's state: the task waits for its agent, its occupants are forgotten, and the tasks owed at its
place and role are withdrawn; the generation, the open runs and the wait on children stay. -/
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
  refine ⟨?_, ?_, ?_, ?_, held_owed s at_ start ti step since, ?_, ?_, ?_⟩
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
  · unfold AwaitAgentRepeat.held
    rw [waitAgent_eq, hra, mootOwed_eq]
  · unfold AwaitAgentRepeat.held
    rw [waitAgent_eq, hra, mootOwed_eq]

/-- The free answer's state, at a step that is no merge: the tasks are the input's, the start is owed, and where the
step reserves an agent its occupant is recorded; the generation, the agent queue, the open runs and the wait on
children stay. -/
theorem owes_fields (s : State) (at_ : Core.Time) (start : Owe) (ti : Nat) (step : LineStep)
    (hm : step.phase ≠ Merging) :
    let t := s.tasks.getD ti default
    let m := fun o : Owed => o.task == t.id && o.place == t.«at» && o.role == step.role
    (AwaitAgentRepeat.owes s at_ start ti step).s.tasks = s.tasks ∧
    (AwaitAgentRepeat.owes s at_ start ti step).s.runningAgentsKnown = s.runningAgentsKnown ∧
    (AwaitAgentRepeat.owes s at_ start ti step).s.ownArchitect = s.ownArchitect ∧
    (∃ n : Owed, n.task = t.id ∧ n.place = t.«at» ∧ n.role = step.role ∧
      (AwaitAgentRepeat.owes s at_ start ti step).s.owed = s.owed.filter (fun o => !m o) ++ [n]) ∧
    (AwaitAgentRepeat.owes s at_ start ti step).s.runningAgents =
      (if (!s.runningAgentsKnown || t.id == "" || start.claim == "" || step.owner) = true
      then s.runningAgents else put s.runningAgents (handed s t step start.claim) byTaskPlace) ∧
    (AwaitAgentRepeat.owes s at_ start ti step).s.generation = s.generation ∧
    (AwaitAgentRepeat.owes s at_ start ti step).s.agentWaiters = s.agentWaiters ∧
    (AwaitAgentRepeat.owes s at_ start ti step).s.openRuns = s.openRuns ∧
    (AwaitAgentRepeat.owes s at_ start ti step).s.childrenWait = s.childrenWait := by
  intro t m
  have hm' : (step.phase == Merging) = false := by simpa using hm
  have hte : ∀ x : Stepping, tellEnded x default = x := by
    intro x
    unfold tellEnded
    have : ((default : Notice).kind != "") = false := by decide
    simp only [this, Bool.false_eq_true, ↓reduceIte]
  unfold AwaitAgentRepeat.owes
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
    exact ⟨rfl, rfl, rfl, ⟨_, rfl, rfl, rfl, rfl⟩, rfl, rfl, rfl, rfl, rfl⟩
  · rename_i hg
    have hg' : ¬ (!s.runningAgentsKnown || t.id == "" || start.claim == "" || step.owner) = true := by
      simpa [hm'] using hg
    rw [if_neg hg']
    exact ⟨rfl, rfl, rfl, ⟨_, rfl, rfl, rfl, rfl⟩, rfl, rfl, rfl, rfl, rfl⟩

/-- The free answer's state at a merge: a merge reserves no agent, so the running agents are the input's
(`rememberRunningAgent` records none at a merge); the tasks are the input's, or the handed task taken to verifying
where the hand-off takes a merge already made (row 5's rule, `takeMerge`); every task owed is owed still but the
handed one's; and the generation, the agent queue, the open runs and the wait on children stay. -/
theorem owes_merge_fields (s : State) (at_ : Core.Time) (start : Owe) (ti : Nat) (step : LineStep)
    (hm : step.phase = Merging) :
    let t := s.tasks.getD ti default
    (AwaitAgentRepeat.owes s at_ start ti step).s.runningAgentsKnown = s.runningAgentsKnown ∧
    (AwaitAgentRepeat.owes s at_ start ti step).s.runningAgents = s.runningAgents ∧
    (AwaitAgentRepeat.owes s at_ start ti step).s.ownArchitect = s.ownArchitect ∧
    ((AwaitAgentRepeat.owes s at_ start ti step).s.tasks = s.tasks ∨
      (AwaitAgentRepeat.owes s at_ start ti step).s.tasks =
        s.tasks.set (taskIndex s.tasks t.id).1 { t with state := TaskVerifying }) ∧
    (∀ o ∈ (AwaitAgentRepeat.owes s at_ start ti step).s.owed, o.task ≠ t.id → o ∈ s.owed) ∧
    (AwaitAgentRepeat.owes s at_ start ti step).s.generation = s.generation ∧
    (∀ o ∈ s.owed, o.task ≠ t.id → o ∈ (AwaitAgentRepeat.owes s at_ start ti step).s.owed) ∧
    (AwaitAgentRepeat.owes s at_ start ti step).s.agentWaiters = s.agentWaiters ∧
    (AwaitAgentRepeat.owes s at_ start ti step).s.openRuns = s.openRuns ∧
    (AwaitAgentRepeat.owes s at_ start ti step).s.childrenWait = s.childrenWait := by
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
  have hkeep : ∀ o ∈ s.owed, o.task ≠ t.id →
      o ∈ s.owed.filter (fun o => !(o.task == t.id && o.place == t.«at» && o.role == step.role)) :=
    fun o ho hne => List.mem_filter.2 ⟨ho, not_match_of_task_ne hne⟩
  unfold AwaitAgentRepeat.owes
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
      rw [enterReady_agent_owe { s, effects := [], «at» := at_, carry := start.groupReports } t step start.claim
        start.movedBack start.report start.reason default start.failed ht hmb, hr, tellEnded_spec]
      split
      · exact ⟨rfl, rfl, rfl, Or.inl rfl, fun o ho hne => hkept s.owed _ o ho hne, rfl,
          fun o ho hne => List.mem_append_left _ (hkeep o ho hne), rfl, rfl, rfl⟩
      · exact ⟨rfl, rfl, rfl, Or.inl rfl, fun o ho hne => hkept s.owed _ o ho hne, rfl,
          fun o ho hne => List.mem_append_left _ (hkeep o ho hne), rfl, rfl, rfl⟩
    · -- the merge already in the issue's base
      have hmb : (step.phase == Merging && t.pullState == PullRequestMerged && t.pullMergedIntoIssueBase) =
          true := by
        show (step.phase == Merging && (s.tasks.getD ti default).pullState == PullRequestMerged &&
          (s.tasks.getD ti default).pullMergedIntoIssueBase) = true
        rw [hm', Bool.true_and, hb]
      rw [enterReady_agent_mergedBase { s, effects := [], «at» := at_, carry := start.groupReports } t step
        start.claim start.movedBack start.report start.reason default start.failed ht hmb, tellEnded_spec]
      exact ⟨rfl, rfl, rfl, Or.inl rfl, fun o ho _ => (List.mem_filter.1 ho).1, rfl, hkeep, rfl, rfl, rfl⟩
  · -- the merge already made taken (row 5's rule)
    have ht : (step.phase == Merging && takesMergeAtMove s t) = true := by
      show (step.phase == Merging && takesMergeAtMove s (s.tasks.getD ti default)) = true
      rw [htk, hm']; rfl
    rw [enterReady_agent_take { s, effects := [], «at» := at_, carry := start.groupReports } t step start.claim
      start.movedBack start.report start.reason default start.failed ht, takeMerge_eq, tellEnded_spec]
    exact ⟨rfl, rfl, rfl, Or.inr rfl, fun o ho _ => (List.mem_filter.1 ho).1, rfl, hkeep, rfl, rfl, rfl⟩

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
    SameWaitsBut s (AwaitAgentRepeat.owes s at_ start ti step).s (s.tasks.getD ti default).id :=
  SameWaitsBut.of_eq (enterReady_agentWaiters _ _ _ _ _ _ _ _ _) _

/-- `waitAgent` adds one held start, whose episode is the id of the `await_agent` it emits: above 0 where the effects
are, so every held start keeps an episode. -/
theorem waitAgent_owned (q : Stepping) (t : Task) (step : LineStep) (start : Owe) (since : Core.Time)
    (hown : HeldStartsOwned q.s) (hpos : ∀ f ∈ (waitAgent q t step start since).effects, 0 < f.id) :
    HeldStartsOwned (waitAgent q t step start since).s := by
  obtain ⟨ms, aa, op, w, cmp, he, -, -, -, -, hw, -, -, hwe, -⟩ :=
    Rows.EnterExact.waitAgent_shape q t step start since
  intro y hy
  rw [hw] at hy
  rcases mem_put hy with h | h
  · exact hown y (List.mem_filter.1 h).1
  · rw [h, hwe]
    have hpa := hpos aa (by rw [he]; simp)
    intro h0
    rw [h0] at hpa
    exact Int64.lt_irrefl hpa

/-- The busy answer keeps the contract and the occupants apart: it forgets every occupant of the handed task, and
every other task's rows and keys stand as they stood (`RowFrame`). `hpos` is the copy's id contract on the ids it
mints, which gives the held start it adds an episode. -/
theorem held_keeps (s : State) (at_ : Core.Time) (start : Owe) (ti : Nat) (step : LineStep) (since : Core.Time)
    (hd : C5Frames.DistinctTasks s) (hT : AwaitAgentRepeat.Takes s start ti step) (hsnap : RunningSnapshot s)
    (hap : OccupantsApartBut s start.task start.place)
    (hpos : ∀ f ∈ (AwaitAgentRepeat.held s at_ start ti step since).effects, 0 < f.id) :
    RunningSnapshot (AwaitAgentRepeat.held s at_ start ti step since).s ∧
      OccupantsApart (AwaitAgentRepeat.held s at_ start ti step since).s := by
  obtain ⟨hk, hsorted, hcov, hrows, hst, hown⟩ := hsnap
  have hownS : HeldStartsOwned (AwaitAgentRepeat.held s at_ start ti step since).s := by
    unfold AwaitAgentRepeat.held at hpos ⊢
    refine waitAgent_owned _ _ _ _ _ ?_ hpos
    obtain ⟨ra, hra'⟩ := forgetRunningAgent_eq (mootOwed { s, effects := [], «at» := at_ }
      (fun o => o.task == (s.tasks.getD ti default).id && o.place == (s.tasks.getD ti default).«at» &&
        o.role == step.role) Core.EntrySuperseded) (s.tasks.getD ti default).id
    rw [hra', mootOwed_eq]
    exact hown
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
  obtain ⟨htasks, hra, hkk, harch, howed, hgen, hruns, hcw⟩ := held_fields s at_ start ti step since hT hk
  have hwt := held_waits s at_ start ti step since
  generalize hS : (AwaitAgentRepeat.held s at_ start ti step since).s = S
    at htasks hra hkk harch howed hwt hgen hruns hcw hownS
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
  -- every task but the handed one keeps its rows and keys
  have F : RowFrame s S (s.tasks.getD ti default).id :=
    { keep := fun u hu hux => by rw [htasks]; exact mem_set_of_id_ne hu hux
      arch := harch
      gen := hgen
      owed := fun o hox => by
        rw [howed]
        exact ⟨fun h => (List.mem_filter.1 h).1, fun h => List.mem_filter.2 ⟨h, not_match_of_task_ne hox⟩⟩
      runs := fun r _ => by rw [hruns]
      waits := hwt
      valid := hv
      child := fun u _ hu => by rw [hcw]; exact hu }
  have hagent : ∀ u : Task, u.id ≠ (s.tasks.getD ti default).id → agentOf S u = agentOf s u := by
    intro u hut
    unfold agentOf startIdentity
    rw [claimOf_frame harch, hkk, hra, find?_forgotten (fun x hx => by
      have h0 : (x.task == u.id) = false := by rw [hx]; simpa using Ne.symm hut
      simp only [h0, Bool.false_and])]
  refine ⟨⟨by rw [hkk]; exact hk, by rw [hra]; exact hsorted.sublist (forgotten_sublist _ _), ?_, ?_, ?_, hownS⟩,
    ?_⟩
  · intro u hu hlu hru
    by_cases hut : u.id = (s.tasks.getD ti default).id
    · exact absurd hlu (hwait u hu hut)
    · obtain ⟨a, ha, hat, hap', hac, hao⟩ :=
        hcov u (hother u hu hut) ((F.live hut).1 hlu) ((F.reservesAt u u.«at»).1 hru)
      refine ⟨a, ?_, hat, hap', hac, ?_⟩
      · rw [hra]; exact mem_forgotten_of_ne ha (by rw [hat]; exact hut)
      · rw [hagent u hut]; exact hao
  · intro a ha
    rw [hra] at ha
    exact F.recorded (forgotten_none a ha) (hrows a (mem_forgotten ha))
  · intro a ha
    rw [hra] at ha
    exact F.stands (forgotten_none a ha) (hst a (mem_forgotten ha))
  · intro a ha b hb hab hac hbc hla hlb
    rw [hra] at ha hb
    have hax := forgotten_none a ha
    have hbx := forgotten_none b hb
    have hax' : (a.task, a.place) ≠ (start.task, start.place) := fun h => hax ((Prod.mk.inj h).1.trans hidT.symm)
    have hbx' : (b.task, b.place) ≠ (start.task, start.place) := fun h => hbx ((Prod.mk.inj h).1.trans hidT.symm)
    exact hap a (mem_forgotten ha) b (mem_forgotten hb) hab hax' hbx' hac hbc
      (liveKeyId_of_frame F hother hax hla) (liveKeyId_of_frame F hother hbx hlb)

/-- The free answer at a step that is no merge, for a task in no group (the only one it is given,
`AwaitAgentRepeat.awaitAgent_cases`) that waits for nothing (`hwait`: a start the engine hands the core of a task that
waits for its agent finds the core's held start and changes nothing, `AwaitAgentRepeat.awaitAgent_held_valid`; see
`handoff_keeps_one_live_start`'s `hidle`), keeps the contract and the occupants apart: every row stays one (the handed
task's key is owed its start, and nothing else changes at it), its new occupant is its live start under the agent the
start runs as, or the row of a start its children hold or of an acceptance, free of every other task's occupant (the
busy read), every occupant stands (a task in no group that waits for nothing has no valid held start), and every other
task's rows and keys stand. A task in no group has no other live key. -/
theorem owes_keeps (s : State) (at_ : Core.Time) (start : Owe) (ti : Nat) (step : LineStep)
    (hd : C5Frames.DistinctTasks s) (hT : AwaitAgentRepeat.Takes s start ti step)
    (hF : AwaitAgentRepeat.Free s start ti step) (hgr : grouped (s.tasks.getD ti default) = false)
    (hwait : (s.tasks.getD ti default).wait = "")
    (hm : step.phase ≠ Merging) (hsnap : RunningSnapshot s) (hap : OccupantsApartBut s start.task start.place) :
    RunningSnapshot (AwaitAgentRepeat.owes s at_ start ti step).s ∧
      OccupantsApart (AwaitAgentRepeat.owes s at_ start ti step).s := by
  obtain ⟨hk, hsorted, hcov, hrows, hst, hown0⟩ := hsnap
  have hti : ti < s.tasks.length := by
    have h := C5Frames.taskIndex_found (show (taskIndex s.tasks start.task).2 = true by rw [hT.1])
    rw [hT.1] at h
    exact h.1
  have hstep : stepAt (s.tasks.getD ti default) (s.tasks.getD ti default).«at» = (step, true) := by
    rw [hT.2.2.1]; exact hT.2.1
  have hclaim : claimOf s (s.tasks.getD ti default) (s.tasks.getD ti default).«at» = start.claim := by
    rw [hT.2.2.1]; exact hT.2.2.2.2.2.2
  have hfree : agentBusyUnder s (s.tasks.getD ti default) step start.claim
      (startIdentity s (s.tasks.getD ti default) step start.claim) = false := hF
  have hsame : ∀ u ∈ s.tasks, u.id = (s.tasks.getD ti default).id → u = s.tasks.getD ti default :=
    fun u hu hut => same_task hd hti hu hut
  have hidT : (s.tasks.getD ti default).id = start.task := by
    have h := C5Frames.taskIndex_found (show (taskIndex s.tasks start.task).2 = true by rw [hT.1])
    rw [hT.1] at h
    exact h.2.2
  have htmem : s.tasks.getD ti default ∈ s.tasks := by
    rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hti, Option.getD_some]
    exact List.getElem_mem hti
  have hrun : (s.tasks.getD ti default).state = TaskRunning := hT.2.2.2.1
  obtain ⟨htasks, hkk, harch, ⟨n, hnt, hnp, hnr, howed⟩, hra, hgen, hwq, hruns, hcw⟩ :=
    owes_fields s at_ start ti step hm
  have hwo := owes_waits s at_ start ti step
  generalize hS : (AwaitAgentRepeat.owes s at_ start ti step).s = S
    at htasks hkk harch howed hra hwo hgen hwq hruns hcw
  generalize htdef : s.tasks.getD ti default = t
    at hstep hclaim hfree hsame hnt hnp hnr howed hra hidT hwo hgr htmem hrun hwait
  -- the handed task waits for nothing and stands in no group: every occupant of it stands
  have hdS : C5Frames.DistinctTasks S := by
    unfold C5Frames.DistinctTasks
    rw [htasks]
    exact hd
  have hstandsT : ∀ a : AgentOccupant, a.task = t.id → Stands S a :=
    fun a hat => stands_of_idle hdS (by rw [htasks]; exact htmem) hgr hwait a hat
  have hv : SameValidBut s S t.id := SameValidBut.of_eq hgen htasks harch t.id
  have hownS : HeldStartsOwned S := fun w hw => hown0 w (by rw [← hwq]; exact hw)
  -- the owed tasks change only at the handed task's place, where its start is owed
  have hown : ∀ o : Owed, ¬ (o.task = t.id ∧ o.place = t.«at») → (o ∈ S.owed ↔ o ∈ s.owed) := by
    intro o ho
    rw [howed]
    constructor
    · intro h
      rcases List.mem_append.1 h with h | h
      · exact (List.mem_filter.1 h).1
      · rw [List.mem_singleton] at h
        rw [h] at ho
        exact absurd ⟨hnt, hnp⟩ ho
    · intro h
      refine List.mem_append_left _ (List.mem_filter.2 ⟨h, ?_⟩)
      show (!(o.task == t.id && o.place == t.«at» && o.role == step.role)) = true
      cases hb : (o.task == t.id && o.place == t.«at»)
      · simp only [Bool.false_and, Bool.not_false]
      · simp only [Bool.and_eq_true, beq_iff_eq] at hb
        exact absurd hb ho
  have hkeyS : ∀ u ∈ s.tasks, u.id = t.id →
      ∃ o ∈ S.owed, o.task = t.id ∧ o.place = t.«at» ∧ o.role = (stepAt u t.«at»).1.role := by
    intro u hu hut
    rw [hsame u hu hut]
    exact ⟨n, by rw [howed]; exact List.mem_append.2 (Or.inr (List.mem_singleton.2 rfl)), hnt, hnp,
      by rw [hstep]; exact hnr⟩
  -- every row of the input stays one
  have hold : ∀ a ∈ s.runningAgents, RecordedRow S a := by
    intro a ha
    refine recorded_step (x := t.id) (P := fun p => p = t.«at») htasks harch hgen hcw hruns hown
      (fun w _ => by rw [hwq]) ?_ (hrows a ha)
    intro _ hp
    have hp' : a.place = t.«at» := hp
    refine ⟨fun w _ _ => by rw [hwq], fun u hu hut => ?_⟩
    rw [hp']
    exact hkeyS u hu hut
  -- every other task keeps its rows and keys
  have F : RowFrame s S t.id :=
    { keep := fun u hu _ => by rw [htasks]; exact hu
      arch := harch
      gen := hgen
      owed := fun o hox => hown o fun h => hox h.1
      runs := fun r _ => by rw [hruns]
      waits := hwo
      valid := hv
      child := fun u _ hu => by rw [hcw]; exact hu }
  have hback : ∀ u ∈ S.tasks, u.id ≠ t.id → u ∈ s.tasks := fun u hu _ => by rw [← htasks]; exact hu
  -- a live key of the handed task is its start at its place: it stands in no group
  have hatPlace : ∀ y : AgentOccupant, y.task = t.id → LiveKeyId S y.task y.place →
      y.place = t.«at» ∧ Reserves S t := by
    rintro y hyt ⟨u, hu, hux, hk', hr'⟩
    rw [htasks] at hu
    have hu' := hsame u hu (hux.trans hyt)
    rw [hu'] at hk' hr'
    have hp := (liveKey_ungrouped hgr hk').1
    rw [hp] at hr'
    exact ⟨hp, hr'⟩
  rw [hk] at hra
  by_cases hres0 : (t.id == "" || start.claim == "" || step.owner) = true
  · -- the step reserves no agent: no occupant is recorded
    simp only [Bool.not_true, Bool.false_or, hres0, ↓reduceIte] at hra
    have hnores : ¬ Reserves S t := by
      rintro ⟨h1, -, h3, h4, h5, -⟩
      rw [hstep] at h4 h5
      simp only at h4 h5
      rw [claimOf_frame harch, hclaim] at h3
      simp [h1, h3, h4, h5] at hres0
    have hagent : ∀ u : Task, agentOf S u = agentOf s u := by
      intro u
      unfold agentOf
      rw [claimOf_frame harch, startIdentity_frame hkk hra]
    have hnot : ∀ y : AgentOccupant, LiveKeyId S y.task y.place → y.task ≠ t.id :=
      fun y hly hyt => hnores (hatPlace y hyt hly).2
    refine ⟨⟨by rw [hkk]; exact hk, by rw [hra]; exact hsorted, ?_, ?_, ?_, hownS⟩, ?_⟩
    · intro u hu hlu hru
      rw [htasks] at hu
      by_cases hut : u.id = t.id
      · exact absurd (hsame u hu hut ▸ hru) hnores
      · obtain ⟨a, ha, hat, hap', hac, hao⟩ := hcov u hu ((F.live hut).1 hlu) ((F.reservesAt u u.«at»).1 hru)
        exact ⟨a, by rw [hra]; exact ha, hat, hap', hac, by rw [hagent u]; exact hao⟩
    · intro a ha
      rw [hra] at ha
      exact hold a ha
    · intro a ha
      rw [hra] at ha
      by_cases hat : a.task = t.id
      · exact hstandsT a hat
      · exact F.stands hat (hst a ha)
    · intro a ha b hb hab hac hbc hla hlb
      rw [hra] at ha hb
      have hax := hnot a hla
      have hbx := hnot b hlb
      exact hap a ha b hb hab (fun h => hax ((Prod.mk.inj h).1.trans hidT.symm))
        (fun h => hbx ((Prod.mk.inj h).1.trans hidT.symm)) hac hbc
        (liveKeyId_of_frame F hback hax hla) (liveKeyId_of_frame F hback hbx hlb)
  · -- the occupant is recorded
    simp only [Bool.not_true, Bool.false_or, hres0, Bool.false_eq_true, ↓reduceIte] at hra
    simp only [Bool.or_eq_true, beq_iff_eq, not_or] at hres0
    obtain ⟨⟨hid, hc⟩, ho⟩ := hres0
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
    -- the new occupant is a row: the task's live start, or the row of a start its children hold, or of an acceptance
    have hvrow : RecordedRow S (handed s t step start.claim) := by
      have hn : ∃ o ∈ S.owed, o.task = t.id ∧ o.place = t.«at» ∧ o.role = (stepAt t t.«at»).1.role :=
        hkeyS t htmem rfl
      refine ⟨rfl, t, by rw [htasks]; exact htmem, rfl, ?_⟩
      by_cases hacc : step.phase = Accepting
      · exact Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr
          ⟨hrun, rfl, by rw [hstep]; exact hacc, Or.inr hn⟩))))))))
      · cases hhc : t.agentHeldByChildren
        · refine Or.inl ⟨Or.inl ⟨rfl, hrun, hhc, fun h => Bool.noConfusion (hgr.symm.trans h), Or.inr hn⟩, ?_⟩
          show ReservesAt S t t.«at»
          exact ⟨hid, by rw [hstep], by rw [claimOf_frame harch, hclaim]; exact hc, by rw [hstep]; exact ho',
            by rw [hstep]; exact hm, by rw [hstep]; exact hacc⟩
        · exact Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inl
            ⟨hrun, hhc, ⟨rfl, by rw [hstep]; exact hm⟩, Or.inr hn⟩))))))))
    refine ⟨⟨by rw [hkk]; exact hk, hsorted', ?_, ?_, ?_, hownS⟩, ?_⟩
    · intro u hu hlu hru
      rw [htasks] at hu
      by_cases hut : u.id = t.id
      · rw [hsame u hu hut]
        exact ⟨_, hvmem, rfl, rfl, rfl, hagentT⟩
      · obtain ⟨a, ha, hat, hap', hac, hao⟩ := hcov u hu ((F.live hut).1 hlu) ((F.reservesAt u u.«at»).1 hru)
        refine ⟨a, ?_, hat, hap', hac, by rw [hagent u hut]; exact hao⟩
        rw [hra]; exact mem_put_of_task_ne ha (by rw [hat]; exact hut)
    · intro a ha
      have ha' := ha
      rw [hra] at ha'
      rcases mem_put ha' with h | h
      · exact hold a h
      · rw [h]; exact hvrow
    · intro a ha
      by_cases hat : a.task = t.id
      · exact hstandsT a hat
      · exact F.stands hat (hst a (hmemL a ha hat))
    · intro a ha b hb hab hac hbc hla hlb
      by_cases hat : a.task = t.id
      · have hap1 := (hatPlace a hat hla).1
        rw [honly a ha hat hap1]
        have hbt : b.task ≠ t.id := fun h => hab (by rw [hat, h, hap1, (hatPlace b h hlb).1])
        exact hvfree b (hmemL b hb hbt) hbt hbc
      · by_cases hbt : b.task = t.id
        · rw [honly b hb hbt (hatPlace b hbt hlb).1, agentsMatch_comm]
          exact hvfree a (hmemL a ha hat) hat hac
        · exact hap a (hmemL a ha hat) b (hmemL b hb hbt) hab
            (fun h => hat ((Prod.mk.inj h).1.trans hidT.symm)) (fun h => hbt ((Prod.mk.inj h).1.trans hidT.symm))
            hac hbc (liveKeyId_of_frame F hback hat hla) (liveKeyId_of_frame F hback hbt hlb)

/-- The free answer at a merge keeps the contract and leaves every occupant of a live start apart, whatever the other
tasks at a merge under the same agent: the handed task reserves no agent and, at a merge, stands in no group, so it
holds no live key; every other task's live start, its reservation, its agent and its rows are the input's; and the
handed task's own rows (its merge row, an owner's row) stand where the task stands as it stood.

OPEN (M1): where the hand-off takes a merge already made (row 5's rule, `takeMerge`), the task goes to
`TaskVerifying` and keeps the occupant the record listed at its merge (Go's `takeMerge` forgets none either); no row
class admits it (`RowStands` reads a running or held task), so the reverse half of the contract fails there. The one
step that does not check is `hRSv` below. -/
theorem owes_merge_keeps (s : State) (at_ : Core.Time) (start : Owe) (ti : Nat) (step : LineStep)
    (hd : C5Frames.DistinctTasks s) (hT : AwaitAgentRepeat.Takes s start ti step) (hm : step.phase = Merging)
    (hsnap : RunningSnapshot s) (hap : OccupantsApartBut s start.task start.place) :
    RunningSnapshot (AwaitAgentRepeat.owes s at_ start ti step).s ∧
      OccupantsApart (AwaitAgentRepeat.owes s at_ start ti step).s := by
  obtain ⟨hk, hsorted, hcov, hrows, hst, hown0⟩ := hsnap
  have hfound := C5Frames.taskIndex_found (show (taskIndex s.tasks start.task).2 = true by rw [hT.1])
  rw [hT.1] at hfound
  have hti : ti < s.tasks.length := hfound.1
  have hidT : (s.tasks.getD ti default).id = start.task := hfound.2.2
  have hstep : stepAt (s.tasks.getD ti default) (s.tasks.getD ti default).«at» = (step, true) := by
    rw [hT.2.2.1]; exact hT.2.1
  have hsame : ∀ u ∈ s.tasks, u.id = (s.tasks.getD ti default).id → u = s.tasks.getD ti default :=
    fun u hu hut => same_task hd hti hu hut
  have htmem : s.tasks.getD ti default ∈ s.tasks := by
    rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hti, Option.getD_some]
    exact List.getElem_mem hti
  have hidx : (taskIndex s.tasks (s.tasks.getD ti default).id).1 = ti := by rw [hidT, hT.1]
  have hrunT : (s.tasks.getD ti default).state = TaskRunning := hT.2.2.2.1
  obtain ⟨hkk, hra, harch, htasks, howed, hgen, howed2, hwq, hruns, hcw⟩ := owes_merge_fields s at_ start ti step hm
  have hwo := owes_waits s at_ start ti step
  generalize hS : (AwaitAgentRepeat.owes s at_ start ti step).s = S
    at hkk hra harch htasks howed hwo hgen howed2 hwq hruns hcw
  rw [hidx] at htasks
  generalize htdef : s.tasks.getD ti default = t at hidT hstep hsame htasks howed hwo howed2 htmem hrunT
  have hownS : HeldStartsOwned S := fun w hw => hown0 w (by rw [← hwq]; exact hw)
  have hv : SameValidBut s S t.id := by
    rcases htasks with h | h
    · exact SameValidBut.of_eq hgen h harch t.id
    · have hX : (s.tasks.getD ti default).id = ({ t with state := TaskVerifying } : Task).id := by rw [htdef]
      have h' := SameValidBut.set hgen harch h hX
      exact h'
  -- a task at its merge stands in no group: a group's place is a step place, no merge
  have hgr : grouped t = false := by
    cases hgt : grouped t
    · rfl
    · exfalso
      have h := (isStepPlace_eq_true (isStepPlace_of_grouped hgt)).2.2
      rw [hstep] at h
      exact h hm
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
  have hother : ∀ u ∈ S.tasks, u.id ≠ t.id → u ∈ s.tasks := by
    intro u hu hut
    rcases hcases u hu with ⟨h, -⟩ | ⟨h, -⟩
    · exact absurd h hut
    · exact h
  -- the handed task holds no live key: at its merge it reserves no agent, and it stands in no group
  have hnokey : ∀ (y : String) (p : Int64), y = t.id → ¬ LiveKeyId S y p := by
    rintro y p hyt ⟨u, hu, hux, hk', hr'⟩
    rcases hcases u hu with ⟨-, hs⟩ | ⟨-, hne⟩
    · rcases hk' with ⟨hp, -⟩ | ⟨-, hms, -⟩
      · rw [hp] at hr'
        obtain ⟨-, -, -, -, h5, -⟩ := hr'
        rw [hs] at h5
        exact h5 hm
      · have h := (isStepPlace_eq_true (isStepPlace_of_grouped (grouped_of_standing hms))).2.2
        rw [hs] at h
        exact h hm
    · exact hne (hux.trans hyt)
  have hnores : ∀ u ∈ S.tasks, u.id = t.id → ¬ Reserves S u := by
    rintro u hu hut ⟨-, -, -, -, h5, -⟩
    rcases hcases u hu with ⟨-, hs⟩ | ⟨-, hne⟩
    · rw [hs] at h5; exact h5 hm
    · exact hne hut
  -- every other task keeps its rows and keys
  have F : RowFrame s S t.id :=
    { keep := fun u hu hux => by
        rcases htasks with h | h
        · rw [h]; exact hu
        · rw [h]; exact mem_set_of_id_ne hu (by rw [htdef]; exact hux)
      arch := harch
      gen := hgen
      owed := fun o hox => ⟨fun h => howed o h hox, fun h => howed2 o h hox⟩
      runs := fun r _ => by rw [hruns]
      waits := hwo
      valid := hv
      child := fun u _ hu => by rw [hcw]; exact hu }
  have hagent : ∀ u : Task, agentOf S u = agentOf s u := by
    intro u
    unfold agentOf
    rw [claimOf_frame harch, startIdentity_frame hkk hra]
  have hnoresT : ¬ ReservesAt s t t.«at» := by
    rintro ⟨-, -, -, -, h5, -⟩
    rw [hstep] at h5
    exact h5 hm
  refine ⟨⟨by rw [hkk]; exact hk, by rw [hra]; exact hsorted, ?_, ?_, ?_, hownS⟩, ?_⟩
  · intro u hu hlu hru
    rcases hcases u hu with ⟨hut, -⟩ | ⟨hu', hut⟩
    · exact absurd hru (hnores u hu hut)
    · obtain ⟨a, ha, hat, hap', hac, hao⟩ := hcov u hu' ((F.live hut).1 hlu) ((F.reservesAt u u.«at»).1 hru)
      exact ⟨a, by rw [hra]; exact ha, hat, hap', hac, by rw [hagent u]; exact hao⟩
  · intro a ha
    rw [hra] at ha
    by_cases hat : a.task = t.id
    · -- the handed task's own rows: at its merge only its merge row or an owner's row stands
      obtain ⟨hcH, u, hu, hid, hcase⟩ := hrows a ha
      have hut : u = t := hsame u hu (hid.trans hat)
      rw [hut] at hcase hid
      rcases htasks with htk | htk
      · -- the start owed, or the merge found in the issue's base: the task stands as it stood
        have hRS : RowStands s t → RowStands S t := fun ⟨h1, h2, h3⟩ => ⟨h1, h2, by rw [hcw]; exact h3⟩
        refine ⟨hcH, t, by rw [htk]; exact htmem, hid, ?_⟩
        rcases hcase with ⟨hk', hr'⟩ | ⟨h1, h2⟩ | ⟨h1, h2⟩ | ⟨h1, h2⟩ | ⟨h1, h2⟩ | h1 | h1 |
          ⟨-, -, -, -, h5, -, -⟩ | ⟨-, -, h3, -⟩ | ⟨-, -, h3, -⟩
        · exfalso
          rcases hk' with ⟨hp, -⟩ | ⟨-, hms, -⟩
          · rw [hp] at hr'
            exact hnoresT hr'
          · exact absurd ((grouped_of_standing hms).symm.trans hgr) (by decide)
        · exact Or.inr (Or.inl ⟨hRS h1, h2⟩)
        · exact Or.inr (Or.inr (Or.inl ⟨hRS h1, h2⟩))
        · exact Or.inr (Or.inr (Or.inr (Or.inl ⟨hRS h1, h2⟩)))
        · exact Or.inr (Or.inr (Or.inr (Or.inr (Or.inl ⟨hRS h1, h2⟩))))
        · exact Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inl h1)))))
        · exact Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inl h1))))))
        · exact absurd (h5.symm.trans hgr) (by decide)
        · exfalso
          rw [hstep] at h3
          exact h3.2 hm
        · exfalso
          rw [hstep] at h3
          exact absurd (h3.symm.trans hm) (by decide)
      · -- OPEN (M1): the merge already made taken: the task is verifying, and its merge row stands no more
        have hmemV : ({ t with state := TaskVerifying } : Task) ∈ S.tasks := by
          rw [htk, List.mem_iff_getElem]
          exact ⟨ti, by simpa using hti, by rw [List.getElem_set_self]⟩
        have hRSv : RowStands s t → RowStands S { t with state := TaskVerifying } :=
          fun ⟨h1, h2, h3⟩ => ⟨h1, h2, by rw [hcw]; exact h3⟩
        refine ⟨hcH, { t with state := TaskVerifying }, hmemV, hid, ?_⟩
        have hrun : t.state = TaskRunning := by rw [← htdef]; exact hT.2.2.2.1
        rcases hcase with ⟨hk', hr'⟩ | ⟨h1, h2⟩ | ⟨h1, h2⟩ | ⟨h1, h2⟩ | ⟨-, h2, -⟩ | ⟨h1, -⟩ | ⟨-, h1, -⟩ |
          ⟨-, -, -, -, h5, -, -⟩ | ⟨-, -, h3, -⟩ | ⟨-, -, h3, -⟩
        · exfalso
          rcases hk' with ⟨hp, -⟩ | ⟨-, hms, -⟩
          · rw [hp] at hr'
            exact hnoresT hr'
          · exact absurd ((grouped_of_standing hms).symm.trans hgr) (by decide)
        · exact Or.inr (Or.inl ⟨hRSv h1, h2⟩)
        · exact Or.inr (Or.inr (Or.inl ⟨hRSv h1, h2⟩))
        · exfalso
          obtain ⟨-, h2r, -⟩ := h2
          rw [hstep] at h2r
          exact absurd (h2r.symm.trans hm) (by decide)
        · exact absurd (h2.symm.trans hrun) (by decide)
        · exact absurd (h1.symm.trans hrun) (by decide)
        · exact absurd (h1.symm.trans hrun) (by decide)
        · exact absurd (h5.symm.trans hgr) (by decide)
        · exfalso
          rw [hstep] at h3
          exact h3.2 hm
        · exfalso
          rw [hstep] at h3
          exact absurd (h3.symm.trans hm) (by decide)
    · exact F.recorded hat (hrows a ha)
  · intro a ha
    rw [hra] at ha
    by_cases hat : a.task = t.id
    · -- the handed task's occupants stand where its wait and the queue stand as they stood
      obtain ⟨u, hu, hid, hc⟩ := hst a ha
      have hut : u = t := hsame u hu (hid.trans hat)
      rw [hut] at hc hid
      rcases htasks with htk | htk
      · refine ⟨t, by rw [htk]; exact htmem, hid, ?_⟩
        rcases hc with h1 | h1 | ⟨h1, h2⟩
        · exact Or.inl h1
        · exact Or.inr (Or.inl h1)
        · refine Or.inr (Or.inr ⟨h1, ?_⟩)
          rintro ⟨w, hw', w1, w2, w3⟩
          apply h2
          refine ⟨w, by rw [← hwq]; exact hw', w1, w2, ?_⟩
          rw [← HandGroup.invalidAgentWait_congr hgen htk harch w]
          exact w3
      · -- the merge taken: the task is verifying, stands as a member nowhere, and waits as it waited
        have hmemV : ({ t with state := TaskVerifying } : Task) ∈ S.tasks := by
          rw [htk, List.mem_iff_getElem]
          exact ⟨ti, by simpa using hti, by rw [List.getElem_set_self]⟩
        have hdS : C5Frames.DistinctTasks S := by
          unfold C5Frames.DistinctTasks
          rw [htk, C5Frames.map_id_set (by rw [htdef])]
          exact hd
        rcases hc with h1 | h1 | ⟨h1, -⟩
        · exact absurd (h1.symm.trans hrunT) (by decide)
        · exact ⟨{ t with state := TaskVerifying }, hmemV, hid, Or.inr (Or.inl h1)⟩
        · refine stands_of_quiet hdS hmemV (fun p => ?_) h1 a hat
          show ((TaskVerifying == TaskRunning || TaskVerifying == TaskHeld) && t.wait == "" &&
            grouped { t with state := TaskVerifying } &&
            (groupOf { t with state := TaskVerifying }).contains p) = false
          have h0 : (TaskVerifying == TaskRunning || TaskVerifying == TaskHeld) = false := by decide
          rw [h0]
          rfl
    · exact F.stands hat (hst a ha)
  · intro a ha b hb hab hac hbc hla hlb
    rw [hra] at ha hb
    have hax : a.task ≠ t.id := fun h => hnokey _ _ h hla
    have hbx : b.task ≠ t.id := fun h => hnokey _ _ h hlb
    exact hap a ha b hb hab (fun h => hax ((Prod.mk.inj h).1.trans hidT.symm))
      (fun h => hbx ((Prod.mk.inj h).1.trans hidT.symm)) hac hbc
      (liveKeyId_of_frame F hother hax hla) (liveKeyId_of_frame F hother hbx hlb)

/-- The free answer keeps the contract and the occupants apart, at a merge or any other step, for a task in no group
(the only one it is given, `AwaitAgentRepeat.awaitAgent_cases`) that waits for nothing (`hwait`, as `owes_keeps`). -/
theorem owes_answer_keeps (s : State) (at_ : Core.Time) (start : Owe) (ti : Nat) (step : LineStep)
    (hd : C5Frames.DistinctTasks s) (hT : AwaitAgentRepeat.Takes s start ti step)
    (hF : AwaitAgentRepeat.Free s start ti step) (hgr : grouped (s.tasks.getD ti default) = false)
    (hwait : (s.tasks.getD ti default).wait = "")
    (hsnap : RunningSnapshot s) (hap : OccupantsApartBut s start.task start.place) :
    RunningSnapshot (AwaitAgentRepeat.owes s at_ start ti step).s ∧
      OccupantsApart (AwaitAgentRepeat.owes s at_ start ti step).s := by
  by_cases hm : step.phase = Merging
  · exact owes_merge_keeps s at_ start ti step hd hT hm hsnap hap
  · exact owes_keeps s at_ start ti step hd hT hF hgr hwait hm hsnap hap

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

/-- Occupants put in one after another, none of `x`'s task and place, keep `x`. -/
theorem mem_foldl_put {x : AgentOccupant} :
    ∀ (vs : List AgentOccupant) {R : List AgentOccupant}, x ∈ R →
      (∀ v ∈ vs, ¬ (x.task = v.task ∧ x.place = v.place)) →
      x ∈ vs.foldl (fun l v => put l v byTaskPlace) R
  | [], _, h, _ => h
  | v :: vs, _, h, hv => mem_foldl_put vs (mem_put_of_ne h (hv v List.mem_cons_self))
      (fun u hu => hv u (List.mem_cons_of_mem _ hu))

/-- An occupant of a list occupants were put in one after another is of the list or one put in. -/
theorem mem_foldl_put_inv {x : AgentOccupant} :
    ∀ (vs : List AgentOccupant) {R : List AgentOccupant}, x ∈ vs.foldl (fun l v => put l v byTaskPlace) R →
      x ∈ R ∨ x ∈ vs
  | [], _, h => Or.inl h
  | v :: vs, R, h => by
    have h' : x ∈ vs.foldl (fun l v => put l v byTaskPlace) (put R v byTaskPlace) := h
    rcases mem_foldl_put_inv vs h' with h1 | h1
    · rcases mem_put h1 with h2 | rfl
      · exact Or.inl h2
      · exact Or.inr List.mem_cons_self
    · exact Or.inr (List.mem_cons_of_mem _ h1)

/-- Occupants put in one after another keep the copy's order. -/
theorem foldl_put_pairwise :
    ∀ (vs : List AgentOccupant) {R : List AgentOccupant}, R.Pairwise OccBefore →
      (vs.foldl (fun l v => put l v byTaskPlace) R).Pairwise OccBefore
  | [], _, h => h
  | v :: vs, _, h => foldl_put_pairwise vs (put_pairwise_occ h v)

/-- Occupants put in one after another, each of which a test finds nothing of, change nothing the test finds. -/
theorem find?_foldl_put {p : AgentOccupant → Bool} :
    ∀ (vs : List AgentOccupant) {R : List AgentOccupant},
      (∀ v ∈ vs, p v = false ∧ ∀ x, x.task = v.task → x.place = v.place → p x = false) →
      (vs.foldl (fun l v => put l v byTaskPlace) R).find? p = R.find? p
  | [], _, _ => rfl
  | v :: vs, R, h => by
    have e := find?_foldl_put vs (R := put R v byTaskPlace) (fun u hu => h u (List.mem_cons_of_mem _ hu))
    rw [find?_put (h v List.mem_cons_self).1 (h v List.mem_cons_self).2] at e
    exact e

/-- A held start `invalidAgentWait` keeps is of the state's generation. -/
theorem generation_of_valid {s : State} {w : AgentWaiter} (h : invalidAgentWait s w = "") :
    w.generation = s.generation := by
  unfold invalidAgentWait at h
  simp only [Id.run] at h
  split at h
  · exact absurd h (by decide)
  · next hc => simpa using hc

/-- What a group's hand-off changes from `q` to `out`: only the places `p` of the task `x` with `P p`, where it puts
occupants in or takes them out (`HandGroup.OccChange`). -/
structure HandAny (q out : Stepping) (x : String) (P : Int64 → Prop) : Prop where
  tasks : out.s.tasks = q.s.tasks
  known : out.s.runningAgentsKnown = q.s.runningAgentsKnown
  architect : out.s.ownArchitect = q.s.ownArchitect
  generation : out.s.generation = q.s.generation
  openRuns : out.s.openRuns = q.s.openRuns
  childrenWait : out.s.childrenWait = q.s.childrenWait
  grows : ∃ new : List Effect, out.effects = q.effects ++ new
  other : ∀ w : AgentWaiter, w.task ≠ x → (w ∈ out.s.agentWaiters ↔ w ∈ q.s.agentWaiters)
  keep : ∀ w ∈ q.s.agentWaiters, ¬ P w.place →
    (∀ f ∈ out.effects.drop q.effects.length, f.id ≠ w.episode) → w ∈ out.s.agentWaiters
  owed : ∀ o : Owed, ¬ (o.task = x ∧ P o.place) → (o ∈ out.s.owed ↔ o ∈ q.s.owed)
  agents : ∃ cs : List HandGroup.OccChange, (∀ c ∈ cs, c.Of x P) ∧
    out.s.runningAgents = cs.foldl (fun l c => c.run l) q.s.runningAgents
  answers : ∀ f ∈ out.effects.drop q.effects.length, (f.kind = EffectOweTask ∨ f.kind = EffectAwaitAgent) →
    f.owe.task = x ∧ P f.owe.place

theorem HandAny.of_only {q out : Stepping} {x : String} {P : Int64 → Prop} (h : HandGroup.Only q out x P)
    (new : List Effect) (he : out.effects = q.effects ++ new)
    (ha : ∀ f ∈ new, (f.kind = EffectOweTask ∨ f.kind = EffectAwaitAgent) → f.owe.task = x ∧ P f.owe.place) :
    HandAny q out x P := by
  have hd : out.effects.drop q.effects.length = new := by rw [he]; exact drop_append_length _ _
  refine ⟨h.tasks, h.known, h.architect, h.generation, h.openRuns, h.childrenWait, ⟨new, he⟩,
    fun w hw => h.waiters w fun h' => hw h'.1, fun w hw hp _ => (h.waiters w fun h' => hp h'.2).2 hw, h.owed,
    h.agents, ?_⟩
  rw [hd]
  exact ha

theorem HandAny.refl (q : Stepping) (x : String) (P : Int64 → Prop) : HandAny q q x P :=
  HandAny.of_only (HandGroup.Only.refl q x P) [] (List.append_nil _).symm fun _ hf => absurd hf List.not_mem_nil

theorem HandAny.mono {q out : Stepping} {x : String} {P Q : Int64 → Prop} (h : HandAny q out x P)
    (hPQ : ∀ p, P p → Q p) : HandAny q out x Q := by
  obtain ⟨cs, hc, e⟩ := h.agents
  exact ⟨h.tasks, h.known, h.architect, h.generation, h.openRuns, h.childrenWait, h.grows, h.other,
    fun w hw hq hf => h.keep w hw (fun hp => hq (hPQ _ hp)) hf,
    fun o ho => h.owed o fun h' => ho ⟨h'.1, hPQ _ h'.2⟩,
    ⟨cs, fun c hc' => HandGroup.OccChange.of_mono hPQ c (hc c hc'), e⟩,
    fun f hf hk => ⟨(h.answers f hf hk).1, hPQ _ (h.answers f hf hk).2⟩⟩

theorem HandAny.trans {q r out : Stepping} {x : String} {P Q : Int64 → Prop} (h1 : HandAny q r x P)
    (h2 : HandAny r out x Q) : HandAny q out x (fun p => P p ∨ Q p) := by
  obtain ⟨n1, e1⟩ := h1.grows
  obtain ⟨n2, e2⟩ := h2.grows
  obtain ⟨cs1, hc1, a1⟩ := h1.agents
  obtain ⟨cs2, hc2, a2⟩ := h2.agents
  have d1 : r.effects.drop q.effects.length = n1 := by rw [e1]; exact drop_append_length _ _
  have d2 : out.effects.drop r.effects.length = n2 := by rw [e2]; exact drop_append_length _ _
  have d : out.effects.drop q.effects.length = n1 ++ n2 := by
    rw [e2, e1, List.append_assoc]; exact drop_append_length _ _
  refine ⟨h2.tasks.trans h1.tasks, h2.known.trans h1.known, h2.architect.trans h1.architect,
    h2.generation.trans h1.generation, h2.openRuns.trans h1.openRuns, h2.childrenWait.trans h1.childrenWait,
    ⟨n1 ++ n2, by rw [e2, e1, List.append_assoc]⟩,
    fun w hw => (h2.other w hw).trans (h1.other w hw), ?_,
    fun o ho => (h2.owed o fun h => ho ⟨h.1, Or.inr h.2⟩).trans (h1.owed o fun h => ho ⟨h.1, Or.inl h.2⟩),
    ⟨cs1 ++ cs2, fun c hc => ?_, by rw [a2, a1, HandGroup.foldl_app]⟩, ?_⟩
  · intro w hw hp hf
    rw [d] at hf
    refine h2.keep w (h1.keep w hw (fun h => hp (Or.inl h)) ?_) (fun h => hp (Or.inr h)) ?_
    · rw [d1]; exact fun f hf' => hf f (List.mem_append_left _ hf')
    · rw [d2]; exact fun f hf' => hf f (List.mem_append_right _ hf')
  · rcases List.mem_append.1 hc with hc | hc
    · exact HandGroup.OccChange.of_mono (fun _ h => Or.inl h) c (hc1 c hc)
    · exact HandGroup.OccChange.of_mono (fun _ h => Or.inr h) c (hc2 c hc)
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

/-- The occupants a hand-off leaves of any task but `x`, or of `x` at a place `P` does not hold of, are the input's. -/
theorem HandAny.mem_iff {q out : Stepping} {x : String} {P : Int64 → Prop} (h : HandAny q out x P)
    {a : AgentOccupant} (ha : ¬ (a.task = x ∧ P a.place)) : a ∈ out.s.runningAgents ↔ a ∈ q.s.runningAgents := by
  obtain ⟨cs, hc, e⟩ := h.agents
  rw [e]
  exact mem_runs_iff ha cs q.s.runningAgents hc

/-- An occupant a hand-off leaves is the input's, or one of `x` at a place `P` holds of, not held by its children. -/
theorem HandAny.mem_inv {q out : Stepping} {x : String} {P : Int64 → Prop} (h : HandAny q out x P)
    {a : AgentOccupant} (ha : a ∈ out.s.runningAgents) :
    a ∈ q.s.runningAgents ∨ (a.task = x ∧ P a.place ∧ a.childrenHeld = false) := by
  obtain ⟨cs, hc, e⟩ := h.agents
  rw [e] at ha
  exact mem_runs_inv cs q.s.runningAgents hc ha

/-- A hand-off keeps the copy's order of the occupants. -/
theorem HandAny.sorted {q out : Stepping} {x : String} {P : Int64 → Prop} (h : HandAny q out x P)
    (hs : q.s.runningAgents.Pairwise OccBefore) : out.s.runningAgents.Pairwise OccBefore := by
  obtain ⟨cs, -, e⟩ := h.agents
  rw [e]
  exact runs_pairwise cs hs

/-- A lookup that finds no occupant of `x` at a place `P` holds of finds after a hand-off what it found before. -/
theorem HandAny.find_eq {q out : Stepping} {x : String} {P : Int64 → Prop} (h : HandAny q out x P)
    {p : AgentOccupant → Bool} (hp : ∀ y, y.task = x → P y.place → p y = false) :
    out.s.runningAgents.find? p = q.s.runningAgents.find? p := by
  obtain ⟨cs, hc, e⟩ := h.agents
  rw [e]
  exact find?_runs hp cs q.s.runningAgents hc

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
`await_agent` it emits: every other held start whose episode no id it mints is stays. It takes out the member's own
occupant at its place (`forgetMember`). -/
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
  have hcs : ∀ c ∈ (if q.s.runningAgentsKnown = true then [HandGroup.OccChange.drop t.id place] else []),
      c.Of t.id (· = place) := by
    intro c hc
    split at hc
    · rw [List.mem_singleton] at hc
      subst hc
      exact And.intro rfl rfl
    · exact absurd hc List.not_mem_nil
  obtain ⟨ms, aa, op, w, he, -, hs, hw, hwt, -, -, haa⟩ := HandGroup.waitMember_parts q t place step start since
  have hdrop : (waitMember q t place step start since).effects.drop q.effects.length = ms ++ [aa] ++ [op] := by
    rw [he]; simp only [List.append_assoc]; exact drop_append_length _ _
  refine ⟨by rw [hs], by rw [hs], by rw [hs], by rw [hs], by rw [hs], by rw [hs],
    ⟨ms ++ [aa] ++ [op], by rw [he]; simp only [List.append_assoc]⟩, ?_, ?_, fun o _ => by rw [hs],
    ⟨_, hcs, (HandGroup.waitMember_agents q t place step start since).trans
      (HandGroup.forgetMember_agents q t.id place)⟩, hans⟩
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

/-- A group's hand-off keeps the loader's contract, and the occupants of live starts but the handed task's apart. It
leaves every occupant of a live start apart where they were apart before, and where it answers the start it is handed
(an `owe_task` or an `await_agent` at the task's place). `hnone` is `awaitAgent`'s check before the hand-off: no held
start of the task at its place, of the state's generation, with an episode, is valid. `hpos` is the copy's id contract
on the ids the hand-off mints. -/
theorem group_keeps (q : Stepping) (hq : q.effects = []) (start : Owe) (ti : Nat)
    (hd : C5Frames.DistinctTasks q.s) (hti : ti < q.s.tasks.length) (hg : grouped (q.s.tasks.getD ti default) = true)
    (hnone : ∀ w ∈ q.s.agentWaiters, w.generation = q.s.generation → w.task = (q.s.tasks.getD ti default).id →
      w.place = (q.s.tasks.getD ti default).«at» → w.episode ≠ 0 → invalidAgentWait q.s w ≠ "")
    (hsnap : RunningSnapshot q.s) (hap : OccupantsApartBut q.s (q.s.tasks.getD ti default).id)
    (hpos : ∀ f ∈ (handMembers ti start (groupOf (q.s.tasks.getD ti default)) q).effects, 0 < f.id) :
    RunningSnapshot (handMembers ti start (groupOf (q.s.tasks.getD ti default)) q).s ∧
      OccupantsApartBut (handMembers ti start (groupOf (q.s.tasks.getD ti default)) q).s
        (q.s.tasks.getD ti default).id ∧
      ((∃ f ∈ (handMembers ti start (groupOf (q.s.tasks.getD ti default)) q).effects,
          (f.kind = EffectOweTask ∨ f.kind = EffectAwaitAgent) ∧ f.owe.task = (q.s.tasks.getD ti default).id ∧
          f.owe.place = (q.s.tasks.getD ti default).«at») →
        OccupantsApart (handMembers ti start (groupOf (q.s.tasks.getD ti default)) q).s) ∧
      (OccupantsApart q.s → OccupantsApart (handMembers ti start (groupOf (q.s.tasks.getD ti default)) q).s) := by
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
  obtain ⟨vs, hvs, hSr⟩ := hA.agents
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
    rw [claimOf_frame hSa, hSk, hSr, find?_foldl_put vs
      (p := fun o => o.task == u.id && o.place == u.«at» && o.claimAgent != "") (fun v hv' => by
        have h0 : (v.task == u.id) = false := by rw [(hvs v hv').1]; simpa using Ne.symm hut
        refine ⟨by simp only [h0, Bool.false_and], fun x hx _ => ?_⟩
        have h1 : (x.task == u.id) = false := by rw [hx]; exact h0
        simp only [h1, Bool.false_and])]
  have hkeepA : ∀ a ∈ q.s.runningAgents, a.task ≠ t.id → a ∈ out.s.runningAgents := by
    intro a ha hat
    rw [hSr]
    exact mem_foldl_put vs ha fun v hv' h => hat (h.1.trans (hvs v hv').1)
  have hbackA : ∀ a ∈ out.s.runningAgents, a.task ≠ t.id → a ∈ q.s.runningAgents := by
    intro a ha hat
    rw [hSr] at ha
    rcases mem_foldl_put_inv vs ha with h | h
    · exact h
    · exact absurd (hvs a h).1 hat
  have hsortS : out.s.runningAgents.Pairwise OccBefore := by rw [hSr]; exact foldl_put_pairwise vs hsorted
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
  obtain ⟨vs2, hvs2, hSr2⟩ := hA2.agents
  obtain ⟨-, -, hDw, -⟩ := hD2
  have hpl : ∀ {p : Int64}, p ∈ groupAfter t t.«at» → p ≠ t.«at» := fun hp he => hnot (he ▸ hp)
  have hownH : ∀ o : Owed, o.place = t.«at» → (o ∈ out.s.owed ↔ o ∈ st1.s.owed) :=
    fun o hop => hA2.owed o fun h => hpl h.2 hop
  have hagentsH : ∀ a : AgentOccupant, a.task = t.id → a.place = t.«at» →
      (a ∈ out.s.runningAgents ↔ a ∈ st1.s.runningAgents) := by
    intro a _ hap'
    rw [hSr2]
    constructor
    · intro h
      rcases mem_foldl_put_inv vs2 h with h | h
      · exact h
      · exact absurd hap' (hpl (hvs2 a h).2)
    · intro h
      exact mem_foldl_put vs2 h fun v hv' hh => hpl (hvs2 v hv').2 (hh.2.symm.trans hap')
  have hagentH : agentOf out.s t = agentOf st1.s t := by
    unfold agentOf startIdentity
    rw [claimOf_frame hA2.architect, hA2.known, hSr2, find?_foldl_put vs2
      (p := fun o => o.task == t.id && o.place == t.«at» && o.claimAgent != "") (fun v hv' => by
        have h0 : (v.place == t.«at») = false := by simpa using hpl (hvs2 v hv').2
        refine ⟨by simp only [h0, Bool.and_false, Bool.false_and], fun x _ hx => ?_⟩
        have h1 : (x.place == t.«at») = false := by rw [hx]; exact h0
        simp only [h1, Bool.and_false, Bool.false_and])]
  have hvalid2 : ∀ w, invalidAgentWait out.s w = invalidAgentWait st1.s w :=
    fun w => HandGroup.invalidAgentWait_congr hA2.generation hA2.tasks hA2.architect w
  have hwaitsDown : WaitsAt out.s t → WaitsAt st1.s t := by
    rintro ⟨w, hw, hwt', hwp, hwv⟩
    rcases hDw w hw with h | h
    · exact ⟨w, h, hwt', hwp, by rw [← hvalid2]; exact hwv⟩
    · exact absurd hwp (hpl h.2)
  have hwaitsUp : ∀ w ∈ st1.s.agentWaiters, w.task = t.id → w.place = t.«at» → invalidAgentWait st1.s w = "" →
      (∀ g ∈ n2, g.id ≠ w.episode) → WaitsAt out.s t := by
    intro w hw hwt' hwp hwv hfresh
    exact ⟨w, hA2.keep w hw (fun h => hpl h hwp) (by rw [hd2]; exact hfresh), hwt', hwp,
      by rw [hvalid2]; exact hwv⟩
  by_cases hms : memberStarted q.s t t.«at» = true
  · -- the first member was started: the hand-off passes it, and its start stands as it stood
    rw [if_pos hms] at hX
    subst st1
    have hWaits : WaitsAt out.s t ↔ WaitsAt q.s t := by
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
    (hd : C5Frames.DistinctTasks s) (hsnap : RunningSnapshot s) (hap : OccupantsApartBut s e.agentStart.task)
    (hpos : IdsPositive (step s e).2) (h0 : 0 ≤ s.lastEffect) :
    RunningSnapshot (step s e).1 ∧ OccupantsApartBut (step s e).1 e.agentStart.task ∧
      ((∃ f ∈ (step s e).2, (f.kind = EffectOweTask ∨ f.kind = EffectAwaitAgent) ∧
          f.owe.task = e.agentStart.task ∧ f.owe.place = e.agentStart.place) →
        OccupantsApart (step s e).1 ∧ OneLiveStartPerAgent (step s e).1) := by
  rw [step_awaitAgent_eq he] at hpos ⊢
  rcases AwaitAgentRepeat.awaitAgent_cases s e.«at» e.agentStart with h | ⟨ti, stp, hT, hg, hF, -, h⟩ |
      ⟨ti, stp, since, hT, hg, -, h⟩ | ⟨ti, stp, hT, hg, h⟩ <;> rw [h] at hpos ⊢
  · exact ⟨hsnap, hap, fun ⟨f, hf, _⟩ => by simp at hf⟩
  · obtain ⟨h1, h2⟩ := owes_answer_keeps s e.«at» e.agentStart ti stp hd hT hF hsnap hap
    exact ⟨h1, apartBut_of h2 _, fun _ => ⟨h2, oneLiveStart_of h1 h2⟩⟩
  · obtain ⟨h1, h2⟩ := held_keeps s e.«at» e.agentStart ti stp since hd hT hsnap hap
    exact ⟨h1, apartBut_of h2 _, fun _ => ⟨h2, oneLiveStart_of h1 h2⟩⟩
  · -- A group's hand-off (`handGroup`): a valid held start of the task at its place stops it (`awaitAgent`'s check),
    -- else it enters each member the group has not started (`group_keeps`).
    have hfound := C5Frames.taskIndex_found (show (taskIndex s.tasks e.agentStart.task).2 = true by rw [hT.1])
    rw [hT.1] at hfound
    by_cases hval : ∃ w ∈ s.agentWaiters, w.generation = s.generation ∧ w.task = (s.tasks.getD ti default).id ∧
        w.place = (s.tasks.getD ti default).«at» ∧ w.episode ≠ 0 ∧ invalidAgentWait s w = ""
    · rw [← h, AwaitAgentRepeat.awaitAgent_held_valid s e.«at» e.agentStart ti stp hT hval]
      exact ⟨hsnap, hap, fun ⟨f, hf, _⟩ => by simp at hf⟩
    · let start := HandGroup.handStart s ti e.agentStart
      let q : Stepping := { s, effects := [], «at» := e.«at», carry := start.groupReports }
      have hnone : ∀ w ∈ s.agentWaiters, w.generation = s.generation → w.task = (s.tasks.getD ti default).id →
          w.place = (s.tasks.getD ti default).«at» → w.episode ≠ 0 → invalidAgentWait s w ≠ "" :=
        fun w hw hg' ht hp hep hv => hval ⟨w, hw, hg', ht, hp, hep, hv⟩
      have hApart : OccupantsApartBut s (s.tasks.getD ti default).id := by rw [hfound.2.2]; exact hap
      rw [HandGroup.handGroup_out] at hpos ⊢
      change IdsPositive (handMembers ti start (groupOf (s.tasks.getD ti default)) q).effects at hpos
      have G := group_keeps q rfl start ti hd hfound.1 hg hnone hsnap hApart hpos
      dsimp only at G ⊢
      rw [hfound.2.2, hT.2.2.1] at G
      exact ⟨G.1, G.2.1, fun hf => ⟨G.2.2.1 hf, oneLiveStart_of G.1 (G.2.2.1 hf)⟩⟩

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
  · obtain ⟨h1, h2⟩ := StartAgent.held_keeps s e.«at» e.agentStart ti stp since hd hT hsnap (apartBut_of hap _)
    exact ⟨h1, h2, oneLiveStart_of h1 h2⟩
  · -- A group's hand-off (`handGroup`): see `handoff_decides_one_live_start`.
    have hfound := C5Frames.taskIndex_found (show (taskIndex s.tasks e.agentStart.task).2 = true by rw [hT.1])
    rw [hT.1] at hfound
    by_cases hval : ∃ w ∈ s.agentWaiters, w.generation = s.generation ∧ w.task = (s.tasks.getD ti default).id ∧
        w.place = (s.tasks.getD ti default).«at» ∧ w.episode ≠ 0 ∧ invalidAgentWait s w = ""
    · rw [← h, AwaitAgentRepeat.awaitAgent_held_valid s e.«at» e.agentStart ti stp hT hval]
      exact ⟨hsnap, hap, oneLiveStart_of hsnap hap⟩
    · let start := HandGroup.handStart s ti e.agentStart
      let q : Stepping := { s, effects := [], «at» := e.«at», carry := start.groupReports }
      have hnone : ∀ w ∈ s.agentWaiters, w.generation = s.generation → w.task = (s.tasks.getD ti default).id →
          w.place = (s.tasks.getD ti default).«at» → w.episode ≠ 0 → invalidAgentWait s w ≠ "" :=
        fun w hw hg' ht hp hep hv => hval ⟨w, hw, hg', ht, hp, hep, hv⟩
      have hApart : OccupantsApartBut s (s.tasks.getD ti default).id := apartBut_of hap _
      rw [HandGroup.handGroup_out] at hpos ⊢
      change IdsPositive (handMembers ti start (groupOf (s.tasks.getD ti default)) q).effects at hpos
      have G := StartAgent.group_keeps q rfl start ti hd hfound.1 hg hnone hsnap hApart hpos
      dsimp only at G ⊢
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
    snapshot_with_y_holds.2.2.1 (by unfold IdsPositive; decide +kernel) (by decide +kernel)).2.2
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
both as running steps, each a merge row under the merger's names (`MergeRow`; `record/record_running.go:161-162, 172,
185`). Each merger start handed is owed at once, since a merge reserves no agent: two starts of `m`
owed together, as Go's `agentBusy` answers (`core/workflow/step.go:465`). Neither reserves an agent, so
`handoff_keeps_one_live_start` covers both hand-offs (`two_starts_by_theorem`), with no premise on the start's phase
and no contract that a plan merges one task (`plan/validate.go:836-840`, which the several-merges work lifts). In the
same way a merger's start is owed while another task's non-merge start of the merger's agent is live
(`owed_beside_live_start`). Both are the states p-several-merges's busy rule for a merge answers otherwise. -/

namespace MergerHandOff

/-- The merger's start of task `id`: its merge step at place 6, on claim `m`. -/
def mergerStart (id : String) : Owe :=
  { (default : Owe) with claim := "m", role := Merger, task := id, place := 6, phase := Merging }

/-- Tasks `a` and `b` at their merge, both running steps of the record, each loaded as the merger's row. -/
def twoMerges : State :=
  { Witness.at_ 6 with
    runningAgentsKnown := true,
    tasks := [{ Witness.task with «at» := 6 }, { Witness.task with id := "b", «at» := 6 }],
    runningAgents := [{ task := "a", place := 6, agent := Merger, claimAgent := Merger, childrenHeld := false },
                      { task := "b", place := 6, agent := Merger, claimAgent := Merger, childrenHeld := false }] }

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
(`AgentOf`, `plan/validate.go:826`). -/
def lineX : List LineStep :=
  [Witness.stepOf Planning Planner "p", { Witness.stepOf Implementing Implementer "i" true with agent := "x" },
   Witness.stepOf Testing Tester "t", Witness.stepOf Reviewing Reviewer "v", Witness.stepOf Retro Implementer "i",
   { Witness.stepOf Merging Merger "m" with agent := "x" }]

/-- Task `a` at its merge, loaded as the merger's row, and task `b` at its implementer step, both on the line `lineX`:
`b` runs under the agent `x` with no wait, a live start that reserves `x`. -/
def mergeBesideWork : State :=
  { Witness.at_ 6 with
    runningAgentsKnown := true,
    tasks := [{ Witness.task with line := lineX, «at» := 6 }, { Witness.task with id := "b", line := lineX, «at» := 2 }],
    runningAgents := [{ task := "a", place := 6, agent := Merger, claimAgent := Merger, childrenHeld := false },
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
groups (`LiveTaskOld`), `a` is live and holds `x` beside `b`. Read by the agent queue (`LiveTask`, `WaitsAt`), `a` is no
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
    WaitsAt (after "x") ((after "x").tasks.getD 0 default) ∧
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

Task `a` stands at its tester (place 2, claim `t`, no planned agent) in a group with a checker at 3, and waits for its
agent, so it is no live start; the state stores its occupant at 2 under the claim agent `claim`. Task `b` runs its
implementer under the claim `z`. With `claim` = `z` the member's busy read takes the agent its start runs under
(`memberBusy`, `startIdentity`: CHECK's ruling of 2026-12-21 03:40Z, after `handoff_decides_one_live_start` failed for
a member read under the line's claim). The tester is busy behind `b` and its start is held at its place, and at most one
live start per agent holds after (`waits`). The control: stored under `t`, the tester is free, owed at its place, and
apart from `b` (`control`). The record lists no row of a task whose step waits for its agent (`pods/pods.go:391`, the
loader test `TestLoadOmitsPlannedStepsWaitingForAgentFromRunningSnapshot`), so `a`'s occupant is no recorded row:
each input meets the contract before reverse coverage (`RunningSnapshotFwd`) and the contract refuses it. -/

namespace GroupStoredClaim

def planner : LineStep := { (default : LineStep) with phase := Planning, role := Planner, claim := "p" }

def tester : LineStep := { (default : LineStep) with phase := Testing, role := Tester, claim := "t" }

/-- The checker, joined to the tester before it, under `k`. -/
def checker : LineStep :=
  { (default : LineStep) with phase := StepPhase, role := "checker", claim := "c", agent := "k", together := true }

def implementer : LineStep :=
  { (default : LineStep) with phase := Implementing, role := Implementer, claim := "z", implements := true }

/-- `a` waiting for its agent at its tester, its occupant at 2 stored under `claim`; `b` running under `z`. -/
def stored (claim : String) : State :=
  { (default : State) with
    issue := "L-7", generation := 3, runningAgentsKnown := true, lastEffect := 5,
    tasks := [
      { (default : Task) with
        id := "a", line := [planner, tester, checker], «at» := 2, state := TaskRunning, wait := WaitAgent },
      { (default : Task) with
        id := "b", line := [planner, implementer], «at» := 2, state := TaskRunning }],
    runningAgents := [{ task := "a", place := 2, agent := "", claimAgent := claim, childrenHeld := false },
                      { task := "b", place := 2, agent := "", claimAgent := "z", childrenHeld := false }] }

/-- `a`'s tester start handed over. -/
def hand : Event :=
  NewAwaitAgent 300 { (default : Owe) with claim := "t", role := Tester, task := "a", place := 2, phase := Testing }

/-- Stored under `z`: the hand-off holds the tester's start at its place, and at most one live start per agent holds. -/
theorem waits :
    RunningSnapshotFwd (stored "z") ∧ ¬ RunningSnapshot (stored "z") ∧ OccupantsApart (stored "z") ∧
    (∃ f ∈ (step (stored "z") hand).2, f.kind = EffectAwaitAgent ∧ f.owe.task = "a" ∧ f.owe.place = 2) ∧
    OccupantsApart (step (stored "z") hand).1 ∧ OneLiveStartPerAgent (step (stored "z") hand).1 := by
  decide +kernel

/-- The control: stored under `t`, the hand-off owes the tester at its place, apart from `b`. -/
theorem control :
    RunningSnapshotFwd (stored "t") ∧ ¬ RunningSnapshot (stored "t") ∧ OccupantsApart (stored "t") ∧
    (∃ f ∈ (step (stored "t") hand).2, f.kind = EffectOweTask ∧ f.owe.task = "a" ∧ f.owe.place = 2) ∧
    OccupantsApart (step (stored "t") hand).1 ∧ OneLiveStartPerAgent (step (stored "t") hand).1 := by
  decide +kernel

end GroupStoredClaim

/-- info: 'Workflow.handoff_decides_one_live_start' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms handoff_decides_one_live_start
/-- info: 'Workflow.handoff_keeps_one_live_start' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms handoff_keeps_one_live_start
/-- info: 'Workflow.oneLiveStart_of' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms oneLiveStart_of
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

end Workflow
