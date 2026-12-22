import Cores.Workflow.LegacyWaits
import Cores.Workflow.MemberClausesKeep
import Cores.Workflow.StartAgentRelease

/-!
# A fact's close leaves no held start whose agent is free (INFRA-6532's held release)

The close of a fact is the engine's settle of each issue the fact touched (`SettleFact`,
`workflow/run_end.go`): the core's `Settle` of the issue, whose carriers write the engine's moves it decides, among
them the start of each task its settle made ready (`runReady` → `StartReady`, `corerun/workflowcore/carry.go`); then
each start the settle handed the core is given (`giveStarts`): the `SettleStart` of its place, then the `Start`, which
the core decides as an `AwaitAgent`; and the hand-on of the agents the fact freed, `AgentAvailable` at the issue's
generation.

At #10082's head 1b239bf6 the hand-on runs between the settle and the hand-offs: `Events.Settle`
(`corerun/workflowcore/events.go:65-81`) applies the settle (`:74`) and then `agent_available` (`:77`), and
`SettleFact` gives the starts the settle made after it (`run_end.go:187` the `Settle`, `:194` `giveStarts("")`). A task
the settle starts stands at its step running, waiting for nothing, until its start is given, so the next load reads its
step among the running steps (`pods/pods.go:390`): the hand-on finds its agent held, and keeps a held start of that
agent waiting. The start, given after it, finds that held start an earlier waiter of its agent and waits behind it
(`awaitAgent`, `core/workflow/agent_wait.go`), which frees the agent; no hand-on follows, so the held start waits for an
agent no running step holds until its own work point (G1On10082's `held_release_test.go:180` on #10082).
`Faults/HeldReleaseEarly.lean` plants that order and refutes it.

This step moves the hand-on after the hand-offs, as main's settle hands agents on after its starts (`handOnAgents`
after `settleAttestations`, `run_end.go:134-140` at main 6ad3bb3e): `closeFact` is the settle, the engine's writes,
each hand-off, then the hand-on. A start handed in the settle still waits behind every held start of its agent
(`startBusy` reads every wait of the current generation that is not stale, `Step.lean`'s `agentBusyUnder`), so it
overtakes none of them.

- `agent_available_none_ready`: an agent-available fact of the state's generation, over an issue that does not linger
  and a state that keeps the loader's contracts (`LoadContract`), leaves no held start that may start (`StartReady`):
  no held start waits for an agent that no running step holds while no earlier held start waits for it.
- `close_releases_held` (`ReleasesHeld closeFact`): at the close of every fact whose hand-offs leave such a record, no
  held start is left that may start.
- `close_starts_earliest`: the close starts the first held start that may start, in the queue of the record the
  hand-offs leave (`Close` `started` among the close's effects).
- `Witness.fixed_releases`, `Witness.fixed_starts_a`: the case of G1On10082's test, closed in this order: `a`'s held
  start for `x` starts, and `u`, which the settle started, waits behind it.

The contracts are the loader's (`corerun/workflowcore/load.go`, `settle_inputs.go`): every event loads the record
afresh, so the hand-on reads a loaded state. `WaitersRunNothing`: the running agents are the running steps that wait
for nothing (`load.go:101-109`, `pods.go:377-390`), so no task that waits for its agent occupies one.
`HeldStartsOwned`: every held start the state keeps is the core's own (`episode ≠ 0`), so it records the agents its
step gives (`WantsWait`); the loader reads the core's own start obligations, each with the episode that opened it
(`settle_inputs.go:105-160`). The member clauses follow from the queue's Go writers and the running
projection; the loader does not reject arbitrary stored rows that violate them.
Two holds at the same place of an ungrouped task are still allowed: the later one waits behind the earlier one
(`waitAgentOf_twin`, `not_ready_of_twin`).
-/

namespace Workflow.HeldRelease

open Workflow StartAgent StartAgentStep StartAgentRelease LegacyWaits

set_option linter.unusedSimpArgs false

/-! ## The close of a fact -/

/-- The core's `Settle` of the issue, then `mid`, the engine's writes the next event loads: the starts the settle's
carriers make of the tasks it made ready (`runReady`), and the start of the next change (`changeAfterRunEnds`). -/
def settled (s : State) («at» : Core.Time) (mid : State → State) : State × List Effect :=
  let a := step s (NewSettle «at»)
  (mid a.1, a.2)

/-- One start the fact handed the core, given (`giveStarts`): the settle of its place (`SettleStart`, entry 0 and no
role, `run_end.go:345`), then the start (`Start`, the core's `AwaitAgent`, `:351-352`). -/
def give (o : State × List Effect) («at» : Core.Time) (h : Owe) : State × List Effect :=
  let a := step o.1 (NewSettleStartAgain «at» h.task h.place 0 "")
  let b := step a.1 (NewAwaitAgent «at» h)
  (b.1, o.2 ++ a.2 ++ b.2)

/-- Each start the fact handed the core, given in the order the fact made them. -/
def gives (o : State × List Effect) («at» : Core.Time) : List Owe → State × List Effect
  | [] => o
  | h :: hs => gives (give o «at» h) «at» hs

/-- The hand-on of the agents the fact freed: `AgentAvailable` at the issue's generation as the record holds it. -/
def handOn (o : State × List Effect) («at» : Core.Time) : State × List Effect :=
  let a := step o.1 (NewAgentAvailable «at» o.1.generation)
  (a.1, o.2 ++ a.2)

/-- The record the fact's hand-offs leave: its settle, the engine's writes, then each start it handed, given. -/
def handed (s : State) («at» : Core.Time) (mid : State → State) (hs : List Owe) : State × List Effect :=
  gives (settled s «at» mid) «at» hs

/-- The close of a fact in this step's order: the settle, the engine's writes, each hand-off, then the hand-on. -/
def closeFact (s : State) («at» : Core.Time) (mid : State → State) (hs : List Owe) : State × List Effect :=
  handOn (handed s «at» mid hs) «at»

/-! ## The loader's contracts -/

/-- No running agent is of a task whose step waits for its agent. -/
def WaitersRunNothing (s : State) : Prop :=
  ∀ o ∈ s.runningAgents, (taskWithId s o.task).all (fun t => t.wait != WaitAgent) = true

instance (s : State) : Decidable (WaitersRunNothing s) := by unfold WaitersRunNothing; infer_instance

/-- One row per task and place: the running-step query sorts task ids by byte order and places by number
(`pods.go:460-477`), and `plan_steps` has a primary key with task and position. `put` needs that order to
replace the same occupant `startIdentity` reads. -/
def OrderedOccupants (s : State) : Prop := s.runningAgents.Pairwise OccBefore

instance (s : State) : Decidable (OrderedOccupants s) := by unfold OrderedOccupants; infer_instance

private abbrev HandOnContract (s : State) : Prop :=
  WaitersRunNothing s ∧ HeldStartsOwned s ∧ MemberAgentsMatch s ∧ MemberWaitsUnowed s ∧ OrderedOccupants s ∧
    CurrentOwnedKeysUnique s ∧ NoGroupedTaskAgentWait s

/-- A loaded snapshot also constrains the state of tasks with running rows or a children wait. -/
def LoadContract (s : State) : Prop :=
  HandOnContract s ∧ OccupantTasksWaitEmpty s ∧ ChildrenHeldTaskAwaits s ∧ ChildrenWaitOwnerAwaits s

instance (s : State) : Decidable (LoadContract s) := by unfold LoadContract; infer_instance

/-- The guarantee over a close: at the close of every fact whose hand-offs leave a record of an issue that does not
linger and that keeps the loader's contracts, no held start is left that may start. -/
def ReleasesHeld (close : State → Core.Time → (State → State) → List Owe → State × List Effect) : Prop :=
  ∀ (s : State) («at» : Core.Time) (mid : State → State) (hs : List Owe),
    (handed s «at» mid hs).1.lingers = false → LoadContract (handed s «at» mid hs).1 →
      ∀ j, ¬ StartReady (close s «at» mid hs).1 j

/-! ## The tasks a start leaves -/

theorem taskWithId_id {s : State} {id : String} {t : Task} (h : taskWithId s id = some t) : t.id = id := by
  unfold taskWithId at h
  have hp := _root_.List.find?_some h
  exact beq_iff_eq.mp hp

theorem tasks_map_id {s s' : State} {x : String} {X : Task} (hf : (taskIndex s.tasks x).2 = true)
    (ht : s'.tasks = s.tasks.set (taskIndex s.tasks x).1 X) (hX : X.id = x) :
    s'.tasks.map (·.id) = s.tasks.map (·.id) := by
  obtain ⟨-, hid⟩ := taskIndex_found_proof hf
  rw [ht]
  exact map_id_set (by rw [hid, hX])

/-- The task put in at the index of the first task of id `x`, of that id, is the task of `x`. -/
theorem taskWithId_set_self {s s' : State} {x : String} {X : Task} (hf : (taskIndex s.tasks x).2 = true)
    (ht : s'.tasks = s.tasks.set (taskIndex s.tasks x).1 X) (hX : X.id = x) : taskWithId s' x = some X := by
  obtain ⟨hlt, -⟩ := taskIndex_found_proof hf
  rw [taskWithId_eq, taskIndex_map (tasks_map_id hf ht hX), hf, ite_eq_left rfl, ht]
  simp [List.getD_eq_getElem?_getD, hlt]

/-- The task of every other id is as it was. -/
theorem taskWithId_set_ne {s s' : State} {x id : String} {X : Task} (hf : (taskIndex s.tasks x).2 = true)
    (ht : s'.tasks = s.tasks.set (taskIndex s.tasks x).1 X) (hX : X.id = x) (hne : id ≠ x) :
    taskWithId s' id = taskWithId s id := by
  obtain ⟨-, hid⟩ := taskIndex_found_proof hf
  rw [taskWithId_eq, taskWithId_eq, taskIndex_map (tasks_map_id hf ht hX)]
  cases hg : (taskIndex s.tasks id).2
  · rfl
  · obtain ⟨-, hid'⟩ := taskIndex_found_proof hg
    have hne' : (taskIndex s.tasks x).1 ≠ (taskIndex s.tasks id).1 := by
      intro he
      rw [he, hid'] at hid
      exact hne hid
    simp only [ite_eq_left rfl, ht, List.getD_eq_getElem?_getD, List.getElem?_set_ne hne']

theorem mem_set_of_ne {l : List Task} {u X : Task} {ti : Nat} (hu : u ∈ l) (hne : u ≠ l.getD ti default) :
    u ∈ l.set ti X := by
  obtain ⟨j, hj, rfl⟩ := List.getElem_of_mem hu
  have hji : ti ≠ j := by
    intro he
    subst he
    exact hne (by simp [List.getD_eq_getElem?_getD, hj])
  exact List.mem_iff_getElem.mpr ⟨j, by simpa using hj, by simp [List.getElem_set_ne hji]⟩

/-! ## What a start reads, beside its own task -/

theorem wantsWait_congr {s s' : State} (ha : s'.ownArchitect = s.ownArchitect) (t : Task) (w : AgentWaiter) :
    WantsWait s' t w = WantsWait s t w := by
  unfold WantsWait claimOf
  rw [ha]

/-- A fresh held start either belongs to a standing member or is its task's own agent wait. -/
theorem wait_or_member_of_fresh {s : State} {w : AgentWaiter} {t : Task} (h : staleWait s w = "")
    (ht : taskWithId s w.task = some t) : KeepsWaitAt t w.place ∨ memberStanding t w.place = true := by
  unfold staleWait at h
  rw [ht] at h
  split at h
  · exact absurd h (by decide)
  · split at h
    · exact absurd h (by decide)
    · rename_i hStand
      exact Classical.byContradiction fun hn => hStand (Or.inr hn)

theorem keepsWait_of_fresh {s : State} {w : AgentWaiter} {t : Task} (h : staleWait s w = "")
    (ht : taskWithId s w.task = some t) (hm : memberStanding t w.place = false) : KeepsWaitAt t w.place :=
  (wait_or_member_of_fresh h ht).resolve_right (by simp [hm])

private theorem not_member_of_ungrouped {t : Task} (h : grouped t = false) (p : Int64) :
    memberStanding t p = false := by
  cases hm : memberStanding t p
  · rfl
  · simp [memberStanding, h] at hm

theorem staleWait_congr {s s' : State} {w : AgentWaiter} (hg : s'.generation = s.generation)
    (ht : taskWithId s' w.task = taskWithId s w.task) (ha : s'.ownArchitect = s.ownArchitect) :
    staleWait s' w = staleWait s w := by
  unfold staleWait
  rw [hg, ht]
  cases taskWithId s w.task with
  | none => rfl
  | some t => simp only [wantsWait_congr ha t w]

theorem waitAgentOf_congr {s s' : State} {x : String} {w : AgentWaiter}
    (ht : taskWithId s' w.task = taskWithId s w.task) (hk : s'.runningAgentsKnown = s.runningAgentsKnown)
    (hR : PutAgents s.runningAgents s'.runningAgents x) (hne : w.task ≠ x) : WaitAgentOf s' w = WaitAgentOf s w := by
  unfold WaitAgentOf
  rw [ht]
  cases hw : taskWithId s w.task with
  | none => rfl
  | some t =>
    have hid : t.id = w.task := taskWithId_id hw
    simp only
    unfold startIdentity
    rw [hk, hR.find? (p := fun o => o.task == t.id && o.place == (waitView t w.place).«at» &&
      o.claimAgent != "") (fun y hy => by simp [hy, hid, Ne.symm hne])]

/-- Replacing the member's own sorted slot keeps both the logical agent and any claim agent it named. An empty
claim name was not a blocker. -/
private theorem startedAgents_keepMatch (s : State) (t : Task) (step : LineStep) (claim : String)
    (hord : OrderedOccupants s)
    (hal : ∀ o ∈ s.runningAgents, o.task = t.id → o.place = t.«at» → o.agent = step.agent)
    {o : AgentOccupant} (ho : o ∈ s.runningAgents) (hc : o.childrenHeld = false) {a : AgentIdentity}
    (hm : SameAgent a ⟨o.agent, o.claimAgent⟩) :
    ∃ v ∈ startedAgents s t step claim, v.task = o.task ∧ v.place = o.place ∧ v.childrenHeld = false ∧
      SameAgent a ⟨v.agent, v.claimAgent⟩ := by
  unfold startedAgents
  split
  · rename_i hstart
    let id := startIdentity s t step claim
    let v : AgentOccupant := {
      task := t.id, place := t.«at», agent := id.planned, claimAgent := id.claim, childrenHeld := false }
    by_cases he : o.task = t.id ∧ o.place = t.«at»
    · refine ⟨v, mem_put_self _ _ _, he.1.symm, he.2.symm, rfl, ?_⟩
      rcases hm with ⟨hName, hEq⟩ | ⟨hName, hEq⟩
      · exact Or.inl ⟨hName, hEq.trans ((hal o ho he.1 he.2).trans (startIdentity_planned s t step claim).symm)⟩
      · have hclaim : o.claimAgent ≠ "" := hEq ▸ hName
        have hFound := find?_unique hord ho
          (p := fun x => x.task == t.id && x.place == t.«at» && x.claimAgent != "")
          (by simp [he.1, he.2, hclaim])
          (fun x hx => by
            simp only [Bool.and_eq_true, beq_iff_eq] at hx
            exact ⟨hx.1.1.trans he.1.symm, hx.1.2.trans he.2.symm⟩)
        have heq : id.claim = o.claimAgent := by
          unfold id startIdentity
          simp [hstart.1, hFound]
        exact Or.inr ⟨hName, hEq.trans heq.symm⟩
    · exact ⟨o, mem_put_of_ne (v := v) ho he, rfl, rfl, hc, hm⟩
  · exact ⟨o, ho, rfl, rfl, hc, hm⟩

private theorem runsUnder_member_mono {s s' : State} {t : Task} {step : LineStep} {claim except : String}
    {a : AgentIdentity} (hk : s'.runningAgentsKnown = s.runningAgentsKnown)
    (ht : s'.tasks = s.tasks) (ha : s'.ownArchitect = s.ownArchitect)
    (hR : s'.runningAgents = startedAgents s t step claim) (hord : OrderedOccupants s)
    (hal : ∀ o ∈ s.runningAgents, o.task = t.id → o.place = t.«at» → o.agent = step.agent)
    (h : RunsUnder s except a) : RunsUnder s' except a := by
  unfold RunsUnder at h ⊢
  rw [hk]
  by_cases hkn : s.runningAgentsKnown = true
  · rw [if_pos hkn] at h ⊢
    obtain ⟨o, ho, hne, hc, hm⟩ := h
    obtain ⟨v, hv, hvt, -, hvc, hvm⟩ := startedAgents_keepMatch s t step claim hord hal ho hc hm
    exact ⟨v, by rw [hR]; exact hv, by rw [hvt]; exact hne, hvc, hvm⟩
  · rw [if_neg hkn] at h ⊢
    simpa only [ht, claimOf_frame ha] using h

/-- A start adds a running step and frees none: every task another task runs under before it still runs under it. -/
theorem runsUnder_mono {s s' : State} {x except : String} {a : AgentIdentity} {ti : Nat} {X : Task}
    (hk : s'.runningAgentsKnown = s.runningAgentsKnown) (ha : s'.ownArchitect = s.ownArchitect)
    (ht : s'.tasks = s.tasks.set ti X) (hT : (s.tasks.getD ti default).wait = WaitAgent)
    (hR : PutAgents s.runningAgents s'.runningAgents x) (hfree : ∀ o ∈ s.runningAgents, o.task ≠ x)
    (h : RunsUnder s except a) : RunsUnder s' except a := by
  have hc : ∀ (u : Task) (p : Int64), claimOf s' u p = claimOf s u p := by
    intro u p
    unfold claimOf
    rw [ha]
  unfold RunsUnder at h ⊢
  rw [hk]
  by_cases hkn : s.runningAgentsKnown = true
  · rw [ite_eq_left hkn] at h ⊢
    obtain ⟨o, ho, h1, h2, h3⟩ := h
    exact ⟨o, hR.keep ho (hfree o ho), h1, h2, h3⟩
  · rw [ite_eq_right hkn] at h ⊢
    obtain ⟨u, hu, h1, h2, h3, h4, h5, h6, h7, h8⟩ := h
    refine ⟨u, ?_, h1, h2, h3, h4, h5, h6, h7, by rw [hc]; exact h8⟩
    rw [ht]
    refine mem_set_of_ne hu fun he => ?_
    rw [← he, h4] at hT
    exact absurd hT (by decide)

/-! ## A start keeps every held start before it from starting -/

/-- What a start of the held start `i` of `s` leaves (`StartFrom`): the waits but its own, the issue's generation, its
architect and snapshot flag as they were; the task of `x`, the start's, put in at its index with that id and waiting
for nothing; and the running agents with at most one occupant of `x` put in. -/
structure StartFrame (s s' : State) (i : Nat) (x : String) (X : Task) : Prop where
  gen : s'.generation = s.generation
  arch : s'.ownArchitect = s.ownArchitect
  known : s'.runningAgentsKnown = s.runningAgentsKnown
  waiters : s'.agentWaiters = s.agentWaiters.take i ++ s.agentWaiters.drop (i + 1)
  found : (taskIndex s.tasks x).2 = true
  tasks : s'.tasks = s.tasks.set (taskIndex s.tasks x).1 X
  id : X.id = x
  wait : X.wait = ""
  agents : PutAgents s.runningAgents s'.runningAgents x
  grouped : grouped X = grouped (s.tasks.getD (taskIndex s.tasks x).1 default)
  openRuns : s'.openRuns = s.openRuns
  owed : ∀ o ∈ s.owed, o.task ≠ x → o ∈ s'.owed

theorem ready_lt {s : State} {i : Nat} (h : StartReady s i) : i < s.agentWaiters.length := by
  refine Nat.lt_of_not_le fun hge => h.1 ?_
  rw [List.getD_eq_getElem?_getD, List.getElem?_eq_none hge]
  rfl

theorem ready_found {s : State} {i : Nat} (h : StartReady s i) :
    (taskIndex s.tasks (s.agentWaiters.getD i default).task).2 = true :=
  invalidAgentWait_found ((staleWait_eq _ _).symm.trans h.2.2.1)

private theorem fromMember_active_fields {B : Stepping} {i : Nat} {s' : State} {effs : List Effect}
    (h : StartFromMember B i s' effs)
    (hm : memberStanding (B.s.tasks.getD (taskIndex B.s.tasks (B.s.agentWaiters.getD i default).task).1 default)
      (B.s.agentWaiters.getD i default).place = true) :
    let w := B.s.agentWaiters.getD i default
    let t := B.s.tasks.getD (taskIndex B.s.tasks w.task).1 default
    let step := (stepAt t w.place).1
    s'.tasks = B.s.tasks ∧ s'.generation = B.s.generation ∧ s'.ownArchitect = B.s.ownArchitect ∧
      s'.runningAgentsKnown = B.s.runningAgentsKnown ∧ s'.openRuns = B.s.openRuns ∧
      s'.runningAgents = startedAgents B.s (memberView t w.place) step w.claim ∧
      s'.agentWaiters = B.s.agentWaiters.take i ++ B.s.agentWaiters.drop (i + 1) ∧
      (∀ o ∈ B.s.owed, ¬ (o.task = t.id ∧ o.place = w.place ∧ o.role = step.role) → o ∈ s'.owed) := by
  obtain ⟨_, _, hgroup, hp⟩ := memberStanding_parts hm
  have hn := (isStepPlace_eq_true (mem_groupOf_isStepPlace (isStepPlace_of_grouped hgroup) hp)).2.2
  have hnot : ((stepAt (B.s.tasks.getD (taskIndex B.s.tasks (B.s.agentWaiters.getD i default).task).1 default)
      (B.s.agentWaiters.getD i default).place).1.phase == Merging) = false := by simpa using hn
  unfold StartFromMember at h
  dsimp only at h ⊢
  obtain ⟨hs, -⟩ := h.2.2 (by rw [hnot]; rfl) (by rw [hnot]; rfl)
  rw [hs]
  refine ⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl, ?_⟩
  intro o ho he
  refine List.mem_append_left _ (List.mem_filter.2 ⟨ho, ?_⟩)
  simpa [memberView, Bool.and_eq_true, beq_iff_eq] using he

private theorem groupAgentRunning_mono {s s' : State} {t : Task} {place : Int64} {identity : AgentIdentity}
    (hk : s'.runningAgentsKnown = s.runningAgentsKnown) (hg : s'.generation = s.generation)
    (hr : s'.openRuns = s.openRuns) (ho : ∀ o ∈ s.owed, o.task = t.id → o ∈ s'.owed)
    (hAgents : ∀ a ∈ s.runningAgents, a.task = t.id → a.childrenHeld = false →
      agentsMatch identity ⟨a.agent, a.claimAgent⟩ = true →
      ∃ b ∈ s'.runningAgents, b.task = t.id ∧ b.place = a.place ∧ b.childrenHeld = false ∧
        agentsMatch identity ⟨b.agent, b.claimAgent⟩ = true)
    (h : groupAgentRunning s t place identity = true) : groupAgentRunning s' t place identity = true := by
  let recorded := fun (a : AgentOccupant) =>
    a.task == t.id && !a.childrenHeld && agentsMatch identity { planned := a.agent, claim := a.claimAgent }
  have hAny {matchesPlace : Int64 → Bool}
      (hm : s.runningAgents.any (fun a => matchesPlace a.place && recorded a) = true) :
      s'.runningAgents.any (fun a => matchesPlace a.place && recorded a) = true := by
    obtain ⟨a, ha, hmatch⟩ := List.any_eq_true.1 hm
    simp only [recorded, Bool.and_eq_true, beq_iff_eq, Bool.not_eq_true'] at hmatch
    obtain ⟨b, hb, hbTask, hbPlace, hbChild, hbAgent⟩ :=
      hAgents a ha hmatch.2.1.1 hmatch.2.1.2 hmatch.2.2
    exact List.any_eq_true.2 ⟨b, hb, by simp [recorded, hbTask, hbPlace, hbChild, hbAgent, hmatch.1]⟩
  let other := fun p => p != place && (wholeGroupOf t).contains p && !tookReport t p
  have hAt (p : Int64) (claim : String)
      (hp : (other p && (stepAt t p).2 &&
        (agentsMatch identity (agentOfStep (stepAt t p).1 claim) ||
          s.runningAgentsKnown && s.runningAgents.any (fun a => a.place == p && recorded a))) = true) :
      (other p && (stepAt t p).2 &&
        (agentsMatch identity (agentOfStep (stepAt t p).1 claim) ||
          s.runningAgentsKnown && s'.runningAgents.any (fun a => a.place == p && recorded a))) = true := by
    simp only [Bool.and_eq_true, Bool.or_eq_true] at hp ⊢
    rcases hp with ⟨hp, hm | ⟨hK, hm⟩⟩
    · exact ⟨hp, Or.inl hm⟩
    · exact ⟨hp, Or.inr ⟨hK, hAny (matchesPlace := (· == p)) hm⟩⟩
  unfold groupAgentRunning at h ⊢
  simp only [hk, hg, hr, Bool.or_eq_true] at h ⊢
  rcases h with (hRun | hOwe) | hRecorded
  · obtain ⟨r, hMem, hTest⟩ := List.any_eq_true.1 hRun
    refine Or.inl (Or.inl (List.any_eq_true.2 ⟨r, hMem, ?_⟩))
    simp only [Bool.and_eq_true] at hTest ⊢
    refine ⟨hTest.1, ?_⟩
    simpa only [Bool.and_eq_true, other, recorded] using
      hAt r.place r.claim (by simpa only [Bool.and_eq_true, other, recorded] using hTest.2)
  · obtain ⟨o, hMem, hTest⟩ := List.any_eq_true.1 hOwe
    simp only [Bool.and_eq_true] at hTest
    refine Or.inl (Or.inr (List.any_eq_true.2 ⟨o, ho o hMem (beq_iff_eq.1 hTest.1), ?_⟩))
    simp only [Bool.and_eq_true]
    refine ⟨hTest.1, ?_⟩
    simpa only [Bool.and_eq_true, other, recorded] using
      hAt o.place o.claim (by simpa only [Bool.and_eq_true, other, recorded] using hTest.2)
  · apply Or.inr
    simp only [Bool.and_eq_true] at hRecorded ⊢
    refine ⟨hRecorded.1, ?_⟩
    exact hAny (matchesPlace := fun p => p < place && other p) hRecorded.2

private theorem memberHolds_mono {s s' : State} {w : AgentWaiter}
    (hT : taskWithId s' w.task = taskWithId s w.task) (hg : s'.generation = s.generation)
    (hr : s'.openRuns = s.openRuns) (hk : s'.runningAgentsKnown = s.runningAgentsKnown)
    (ho : ∀ o ∈ s.owed, o.task = w.task → o ∈ s'.owed) (hi : WaitAgentOf s' w = WaitAgentOf s w)
    (hAgents : ∀ a ∈ s.runningAgents, a.task = w.task → a.childrenHeld = false →
      agentsMatch (WaitAgentOf s w) ⟨a.agent, a.claimAgent⟩ = true →
      ∃ b ∈ s'.runningAgents, b.task = w.task ∧ b.place = a.place ∧ b.childrenHeld = false ∧
        agentsMatch (WaitAgentOf s w) ⟨b.agent, b.claimAgent⟩ = true)
    (h : MemberHolds s w) : MemberHolds s' w := by
  unfold MemberHolds at h ⊢
  rw [hT, hi]
  cases ht : taskWithId s w.task with
  | none => exact h
  | some t =>
    have hid : (waitView t w.place).id = w.task := by
      unfold waitView
      split <;> exact taskWithId_id ht
    refine ⟨h.1, groupAgentRunning_mono hk hg hr (fun o hm he => ho o hm (he.trans hid)) ?_ h.2⟩
    intro a ha htask hChild hmatch
    obtain ⟨b, hb, hbTask, hbPlace, hbChild, hbMatch⟩ := hAgents a ha (htask.trans hid) hChild hmatch
    exact ⟨b, hb, hbTask.trans hid.symm, hbPlace, hbChild, hbMatch⟩

set_option maxHeartbeats 4000000 in
/-- Starting a task's own wait leaves its line and place, clears its wait and changes no other task's owe. -/
theorem StartFromOwn.startFrame {B : Stepping} {i : Nat} {s' : State} {effs : List Effect} (h : StartFromOwn B i s' effs)
    (hi : StartReady B.s i) : ∃ X, StartFrame B.s s' i (B.s.agentWaiters.getD i default).task X := by
  have hf := ready_found hi
  obtain ⟨_, hid⟩ := taskIndex_found_proof hf
  let w := B.s.agentWaiters.getD i default
  let T := B.s.tasks.getD (taskIndex B.s.tasks w.task).1 default
  let zero := { T with wait := "" }
  let waiting := if HoldPoint zero then { zero with retroHeldTold := [] } else zero
  have hId : waiting.id = w.task := by unfold waiting; split <;> exact hid
  have hWait : waiting.wait = "" := by unfold waiting; split <;> rfl
  have hGroup : grouped waiting = grouped T := by
    unfold waiting
    split <;> exact grouped_congr rfl rfl
  have hKeeps (o : Owed) (ho : o ∈ B.s.owed) (hne : o.task ≠ w.task) :
      o ∈ B.s.owed.filter (fun o => !(o.task == T.id && o.place == T.«at» &&
        o.role == (stepAt T T.«at»).1.role)) := by
    refine List.mem_filter.2 ⟨ho, ?_⟩
    have hne' : o.task ≠ T.id := hne ∘ (·.trans hid)
    simp [hne']
  obtain ⟨h1, h2, h3, h4⟩ := h
  rcases hr : (retroHoldOf B.s zero).2 with _ | _
  · rcases ht : ((stepAt T T.«at»).1.phase == Merging && takesMergeAtMove B.s waiting) with _ | _
    · rcases hm : ((stepAt T T.«at»).1.phase == Merging && waiting.pullState == PullRequestMerged &&
          waiting.pullMergedIntoIssueBase) with _ | _
      · obtain ⟨hs, -⟩ := h4 hr ht hm
        subst hs
        refine ⟨waiting, rfl, rfl, rfl, rfl, hf, rfl, hId, hWait, ?_, hGroup, rfl,
          fun o ho hne => List.mem_append_left _ (hKeeps o ho hne)⟩
        rcases startedAgents_cases B.s T (stepAt T T.«at»).1 w.claim with he | ⟨v, hv, he⟩
        · exact Or.inl he
        · exact Or.inr ⟨v, hv.trans hid, he⟩
      · obtain ⟨hs, -⟩ := h3 hr ht hm
        subst hs
        exact ⟨waiting, rfl, rfl, rfl, rfl, hf, rfl, hId, hWait, Or.inl rfl, hGroup, rfl, hKeeps⟩
    · obtain ⟨hs, -⟩ := h2 hr ht
      subst hs
      exact ⟨{ waiting with state := TaskVerifying }, rfl, rfl, rfl, rfl, hf, rfl, hId, hWait, Or.inl rfl,
        (grouped_congr rfl rfl).trans hGroup, rfl, hKeeps⟩
  · obtain ⟨hs, -⟩ := h1 hr
    subst hs
    refine ⟨_, rfl, rfl, rfl, rfl, hf, rfl, hid, rfl, ?_, grouped_congr rfl rfl, rfl, fun _ ho _ => ho⟩
    rcases heldRetroAgents_cases B.s T with he | ⟨v, hv, he⟩
    · exact Or.inl he
    · exact Or.inr ⟨v, hv.trans hid, he⟩

theorem getD_erase_lt {l : List AgentWaiter} {i k : Nat} (hk : k < i) (hi : i < l.length) :
    (l.take i ++ l.drop (i + 1)).getD k default = l.getD k default := by
  have hlt : k < (l.take i).length := by rw [List.length_take]; omega
  rw [List.getD_eq_getElem?_getD, List.getElem?_append_left hlt, List.getElem?_take_of_lt hk,
    ← List.getD_eq_getElem?_getD]

theorem take_erase_le {l : List AgentWaiter} {i k : Nat} (hk : k ≤ i) (hi : i < l.length) :
    (l.take i ++ l.drop (i + 1)).take k = l.take k := by
  rw [List.take_append_of_le_length (by rw [List.length_take]; omega), List.take_take, Nat.min_eq_left hk]

/-- The task of a ready held start waits for its agent. -/
theorem ready_waits {s : State} {i : Nat} {x : String} (hi : StartReady s i)
    (hx : (s.agentWaiters.getD i default).task = x)
    (hm : memberStanding (s.tasks.getD (taskIndex s.tasks x).1 default) (s.agentWaiters.getD i default).place = false) :
    taskWithId s x = some (s.tasks.getD (taskIndex s.tasks x).1 default) ∧
      (s.tasks.getD (taskIndex s.tasks x).1 default).wait = WaitAgent := by
  have hf : (taskIndex s.tasks x).2 = true := hx ▸ ready_found hi
  have hT : taskWithId s x = some (s.tasks.getD (taskIndex s.tasks x).1 default) := by
    rw [taskWithId_eq, ite_eq_left hf]
  exact ⟨hT, (keepsWait_of_fresh hi.2.2.1 (by rw [hx]; exact hT) hm).1⟩

/-- No running agent is of the task a ready held start waits for. -/
theorem free_of_ready {s : State} {i : Nat} {x : String} (hi : StartReady s i)
    (hx : (s.agentWaiters.getD i default).task = x)
    (hm : memberStanding (s.tasks.getD (taskIndex s.tasks x).1 default) (s.agentWaiters.getD i default).place = false)
    (hW : WaitersRunNothing s) : ∀ o ∈ s.runningAgents, o.task ≠ x := by
  intro o ho he
  obtain ⟨hT, hw⟩ := ready_waits hi hx hm
  have := hW o ho
  rw [he, hT] at this
  simp only [Option.all_some] at this
  rw [hw] at this
  exact absurd this (by decide)

/-- A held start of the started task is stale after the start: its task waits for nothing. -/
theorem stale_of_started {s s' : State} {i : Nat} {x : String} {X : Task} (F : StartFrame s s' i x X)
    (hG : grouped X = false) {e : AgentWaiter} (he : e.task = x) : staleWait s' e ≠ "" := by
  intro hs
  have := (keepsWait_of_fresh hs (by rw [he]; exact taskWithId_set_self F.found F.tasks F.id)
    (not_member_of_ungrouped hG e.place)).1
  rw [F.wait] at this
  exact absurd this (by decide)

/-- A held start that is not stale: the step of its task at its place still wants it. -/
theorem wantsWait_of_fresh {s : State} {w : AgentWaiter} {t : Task} (h : staleWait s w = "")
    (ht : taskWithId s w.task = some t) : WantsWait s t w := by
  unfold staleWait at h
  rw [ht] at h
  split at h
  · exact absurd h (by decide)
  · split at h
    · exact absurd h (by decide)
    · split at h
      · exact absurd h (by decide)
      · rename_i hWant
        exact Classical.byContradiction hWant

/-- **Two held starts of one ungrouped task, neither stale, record one agent**: the core's own start of a task records the agents
its step gives (`WantsWait` at `episode ≠ 0`), and both stand at the task's place (`KeepsWaitAt`), so the agent the
later waits for is the one the earlier recorded. Where no running agent is of that task, the agent a held start waits
for is its step's (`startIdentity_none`). -/
theorem waitAgentOf_twin {s : State} {w u : AgentWaiter} (hv : staleWait s w = "") (hu : staleWait s u = "")
    (hep : u.episode ≠ 0) (hsame : u.task = w.task) (hn : ∀ o ∈ s.runningAgents, o.task ≠ w.task)
    (hg : ∀ t ∈ (taskWithId s w.task).toList, grouped t = false) :
    WaitAgentOf s w = ⟨u.agent, u.claimAgent⟩ := by
  cases ht : taskWithId s w.task with
  | none =>
    exfalso
    have hcase : staleWait s w = Core.RunEnd ∨ staleWait s w = Core.TaskWithdrawn := by
      unfold staleWait
      rw [ht]
      split
      · exact Or.inl rfl
      · exact Or.inr rfl
    rcases hcase with h | h <;> rw [h] at hv <;> exact absurd hv (by decide)
  | some t =>
    have htu : taskWithId s u.task = some t := by rw [hsame]; exact ht
    have hid : t.id = w.task := taskWithId_id ht
    have hUng := hg t (by simp [ht])
    obtain ⟨-, hatw, -⟩ := keepsWait_of_fresh hv ht (not_member_of_ungrouped hUng w.place)
    obtain ⟨-, hatu, -⟩ := keepsWait_of_fresh hu htu (not_member_of_ungrouped hUng u.place)
    obtain ⟨hstw, -, hclw, -⟩ := wantsWait_of_fresh hv ht
    obtain ⟨-, -, hclu, hagu⟩ := wantsWait_of_fresh hu htu
    have hp : u.place = w.place := hatu.symm.trans hatw
    have hc : u.claim = w.claim := by rw [← hclu, ← hclw, hp]
    obtain ⟨h1, h2, -⟩ := hagu hep
    unfold WaitAgentOf
    rw [ht]
    simp only [waitView, not_member_of_ungrouped hUng, Bool.false_eq_true, ↓reduceIte, hstw,
      startIdentity_none (by rw [hid]; exact hn)]
    rw [h1, h2, hp, hc]

/-- One identity that is some identity's agent is its own agent. -/
theorem sameAgent_right_self {a b : AgentIdentity} (h : SameAgent a b) : SameAgent b b := by
  rcases h with ⟨h1, h2⟩ | ⟨h1, h2⟩
  · exact Or.inl ⟨h2 ▸ h1, rfl⟩
  · exact Or.inr ⟨h2 ▸ h1, rfl⟩

/-- **A ready held start has no earlier held start of its own task that records an agent**: the two would record one
agent (`waitAgentOf_twin`), which the ready one's rule refuses (`WaitReady`'s earlier-waiter clause). -/
theorem not_ready_of_twin {s : State} {i : Nat} {x : String} (hi : StartReady s i)
    (hx : (s.agentWaiters.getD i default).task = x) (hW : WaitersRunNothing s)
    (hG : grouped (s.tasks.getD (taskIndex s.tasks x).1 default) = false) {e : AgentWaiter}
    (he : e ∈ s.agentWaiters.take i) (hgen : e.generation = s.generation) (hch : e.childrenHeld = false)
    (hfresh : staleWait s e = "")
    (hrun : (taskWithId s e.task).any (fun u => u.state == TaskRunning && !u.agentHeldByChildren) = true)
    (hep : e.episode ≠ 0) (hname : SameAgent ⟨e.agent, e.claimAgent⟩ ⟨e.agent, e.claimAgent⟩) : e.task ≠ x := by
  intro hex
  have hfree : ∀ o ∈ s.runningAgents, o.task ≠ (s.agentWaiters.getD i default).task := by
    rw [hx]; exact free_of_ready hi hx (not_member_of_ungrouped hG _) hW
  have hf : (taskIndex s.tasks x).2 = true := hx ▸ ready_found hi
  have hw := waitAgentOf_twin hi.2.2.1 hfresh hep (hex.trans hx.symm) hfree (by
    rw [hx, taskWithId_eq, if_pos hf]
    simpa using hG)
  have hne := hi.2.2.2.2.2.2.2 e he hgen hch hfresh hrun
  rw [hw] at hne
  exact hne hname

/-- The start of the ready held start `i` leaves every held start before it that could not start unable to start. -/
theorem notReady_before {s s' : State} {i k : Nat} {x : String} {X : Task}
    (hx : (s.agentWaiters.getD i default).task = x) (F : StartFrame s s' i x X) (hi : StartReady s i)
    (hO : HeldStartsOwned s) (hW : WaitersRunNothing s)
    (hG : grouped (s.tasks.getD (taskIndex s.tasks x).1 default) = false) (hk : k < i) (hn : ¬ StartReady s k) :
    ¬ StartReady s' k := by
  intro hr
  apply hn
  have hlen := ready_lt hi
  have hm := not_member_of_ungrouped hG (s.agentWaiters.getD i default).place
  have hfree := free_of_ready hi hx hm hW
  have hT := (ready_waits hi hx hm).2
  have hwk : s'.agentWaiters.getD k default = s.agentWaiters.getD k default := by
    rw [F.waiters]; exact getD_erase_lt hk hlen
  have htask : ∀ id, id ≠ x → taskWithId s' id = taskWithId s id :=
    fun id hne => taskWithId_set_ne F.found F.tasks F.id hne
  obtain ⟨h1, h2, h3, h4, h5, h6, h7, h8⟩ := hr
  rw [hwk] at h1 h2 h3 h4 h5 h6 h7 h8
  have hwx : (s.agentWaiters.getD k default).task ≠ x := fun he => stale_of_started F (F.grouped.trans hG) he h3
  have hst := staleWait_congr F.gen (htask _ hwx) F.arch
  have hag := waitAgentOf_congr (htask _ hwx) F.known F.agents hwx
  refine ⟨h1, h2.trans F.gen, hst.symm.trans h3, ?_, h5, fun hrun => h6 ?_, fun hh => h7 ?_, ?_⟩
  · rw [htask _ hwx] at h4; exact h4
  · rw [hag]
    exact runsUnder_mono F.known F.arch F.tasks hT F.agents hfree hrun
  · refine memberHolds_mono (htask _ hwx) F.gen F.openRuns F.known (fun o ho eq => F.owed o ho (eq ▸ hwx)) hag ?_ hh
    intro a ha ht hchild hmatch
    exact ⟨a, F.agents.keep ha (ht ▸ hwx), ht, rfl, hchild, hmatch⟩
  · intro e he hgen hch hfresh hrun hsame
    have hmem : e ∈ s.agentWaiters := List.mem_of_mem_take he
    have hiTake : e ∈ s.agentWaiters.take i :=
      (List.take_prefix_take_left (Nat.le_of_lt hk)).subset he
    have hex : e.task ≠ x :=
      not_ready_of_twin hi hx hW hG hiTake hgen hch hfresh hrun (hO e hmem) (sameAgent_right_self hsame)
    have he' : e ∈ s'.agentWaiters.take k := by
      rw [F.waiters, take_erase_le (Nat.le_of_lt hk) hlen]; exact he
    refine h8 e he' (hgen.trans F.gen.symm) hch ?_ ?_ ?_
    · rw [staleWait_congr F.gen (htask _ hex) F.arch]; exact hfresh
    · rw [htask _ hex]; exact hrun
    · rw [hag]; exact hsame

private theorem memberWaitUnique_before {s : State} {i : Nat} {w e : AgentWaiter}
    (h : MemberWaitsUnique s) (hi : i < s.agentWaiters.length)
    (hw : w = s.agentWaiters.getD i default) (he : e ∈ s.agentWaiters.take i)
    (hwv : invalidAgentWait s w = "") (hev : invalidAgentWait s e = "")
    (hwm : (taskWithId s w.task).any (fun t => memberStanding t w.place) = true)
    (hem : (taskWithId s e.task).any (fun t => memberStanding t e.place) = true) :
    ¬ (e.task = w.task ∧ e.place = w.place ∧ e.role = w.role) := by
  let p := fun w : AgentWaiter =>
    invalidAgentWait s w == "" && (taskWithId s w.task).any (fun t => memberStanding t w.place)
  have hdrop : s.agentWaiters.drop i = w :: s.agentWaiters.drop (i + 1) := by
    rw [List.drop_eq_getElem_cons hi, hw, List.getD_eq_getElem _ _ hi]
  have hwD : w ∈ s.agentWaiters.drop i := by rw [hdrop]; exact List.mem_cons_self
  have hs : (s.agentWaiters.filter p).Pairwise (fun a b => ¬ (a.task = b.task ∧ a.place = b.place ∧ a.role = b.role)) := h
  have hs' :
      (((s.agentWaiters.take i).filter p) ++ ((s.agentWaiters.drop i).filter p)).Pairwise
        (fun a b => ¬ (a.task = b.task ∧ a.place = b.place ∧ a.role = b.role)) := by
    rw [← List.filter_append, List.take_append_drop]
    exact hs
  exact (List.pairwise_append.1 hs').2.2 e (List.mem_filter.2 ⟨he, by simp [p, hev, hem]⟩)
    w (List.mem_filter.2 ⟨hwD, by simp [p, hwv, hwm]⟩)

private theorem waitAgentOf_member_congr {s s' : State} {w : AgentWaiter} {t : Task}
    {step : LineStep} {claim : String} (ht : s'.tasks = s.tasks) (hkn : s'.runningAgentsKnown = s.runningAgentsKnown)
    (hR : s'.runningAgents = startedAgents s t step claim)
    (hn : ∀ u, taskWithId s w.task = some u → ¬ (u.id = t.id ∧ (waitView u w.place).«at» = t.«at»)) :
    WaitAgentOf s' w = WaitAgentOf s w := by
  have hT : taskWithId s' w.task = taskWithId s w.task := by unfold taskWithId; rw [ht]
  unfold WaitAgentOf
  rw [hT]
  cases hU : taskWithId s w.task with
  | none => rfl
  | some u =>
    dsimp only
    unfold startIdentity
    rw [hkn, hR]
    have hno (o : AgentOccupant) (hid : o.task = t.id) (hpl : o.place = t.«at») :
        (o.task == u.id && o.place == (waitView u w.place).«at» && o.claimAgent != "") = false := by
      apply Bool.eq_false_iff.2
      intro hp
      simp only [Bool.and_eq_true, beq_iff_eq] at hp
      exact hn u hU ⟨hp.1.1.symm.trans hid, hp.1.2.symm.trans hpl⟩
    unfold startedAgents
    split
    · rw [find?_put (hno _ rfl rfl) hno]
    · rfl

private theorem notReady_before_member {B : Stepping} {s' : State} {effs : List Effect} {i k : Nat}
    (hStart : StartFromMember B i s' effs) (hi : StartReady B.s i)
    (hm : memberStanding (B.s.tasks.getD (taskIndex B.s.tasks (B.s.agentWaiters.getD i default).task).1 default)
      (B.s.agentWaiters.getD i default).place = true)
    (hC : HandOnContract B.s) (hk : k < i) (hn : ¬ StartReady B.s k) : ¬ StartReady s' k := by
  let w := B.s.agentWaiters.getD i default
  let t := B.s.tasks.getD (taskIndex B.s.tasks w.task).1 default
  let e := B.s.agentWaiters.getD k default
  have hi' := ready_lt hi
  have hFound := ready_found hi
  have hT : taskWithId B.s w.task = some t := by rw [taskWithId_eq, if_pos hFound]
  have htId : t.id = w.task := taskWithId_id hT
  have hwValid : invalidAgentWait B.s w = "" := (staleWait_eq _ _).symm.trans hi.2.2.1
  have hRole := (wantsWait_of_fresh hi.2.2.1 hT).2.1
  have hTasksWait := (memberStanding_parts hm).2.1
  obtain ⟨ht, hg, ha, hkn, hRun, hR, hWait, hO⟩ := fromMember_active_fields hStart hm
  have hSameTask : ∀ id, taskWithId s' id = taskWithId B.s id := by intro id; unfold taskWithId; rw [ht]
  have hOwe : ∀ o ∈ B.s.owed, o ∈ s'.owed := by
    intro o ho
    refine hO o ho ?_
    rintro ⟨ho1, ho2, _⟩
    exact hC.2.2.2.1 w (getD_mem_of_lt hi') hwValid t (by simp [hT]) hm o ho
      (ho1.trans htId) ho2
  have hal : ∀ o ∈ B.s.runningAgents, o.task = t.id → o.place = w.place → o.agent = (stepAt t w.place).1.agent := by
    intro o ho hx hp
    have hg := hC.2.2.1 o ho t (by simp [hx, htId, hT]) (by rw [hp]; exact hm)
    rwa [hp] at hg
  have hGet : s'.agentWaiters.getD k default = e := by rw [hWait]; exact getD_erase_lt hk hi'
  intro hAfter
  apply hn
  obtain ⟨h1, h2, h3, h4, h5, h6, h7, h8⟩ := hAfter
  rw [hGet] at h1 h2 h3 h4 h5 h6 h7 h8
  have hs := staleWait_congr hg (hSameTask e.task) ha
  have hBefore : staleWait B.s e = "" := hs.symm.trans h3
  have hag : WaitAgentOf s' e = WaitAgentOf B.s e := by
    refine waitAgentOf_member_congr ht hkn hR fun u hu ⟨hId, hPlace⟩ => ?_
    have heTask := (taskWithId_id hu).symm.trans (hId.trans htId)
    have hu' : taskWithId B.s e.task = some t := by rw [heTask]; exact hT
    have hEq : u = t := Option.some.inj (hu.symm.trans hu')
    subst u
    have hem := (wait_or_member_of_fresh hBefore hu').resolve_left fun hOwn => by
      have hx := hOwn.1
      rw [hTasksWait] at hx
      exact absurd hx (by decide)
    have hePlace : e.place = w.place := by simpa [waitView, hem, memberView] using hPlace
    have heRole := (wantsWait_of_fresh hBefore hu').2.1
    rw [hePlace] at heRole
    have heMem : e ∈ B.s.agentWaiters.take i := by
      have hlt : k < (B.s.agentWaiters.take i).length := by rw [List.length_take]; omega
      rw [show e = (B.s.agentWaiters.take i).getD k default from by
        unfold e
        rw [List.getD_eq_getElem _ _ hlt, List.getElem_take, List.getD_eq_getElem _ _ (by omega)]]
      exact getD_mem_of_lt hlt
    exact memberWaitUnique_before (hC.2.2.2.2.2.1.memberWaitsUnique hC.2.1) hi' rfl heMem hwValid
      ((staleWait_eq _ _).symm.trans hBefore) (by simp [hT, hm]) (by simp [hu', hem])
      ⟨heTask, hePlace, heRole.symm.trans hRole⟩
  refine ⟨h1, h2.trans hg, hBefore, ?_, h5, fun hr => h6 ?_, fun hh => h7 ?_, ?_⟩
  · rwa [hSameTask] at h4
  · rw [hag]
    exact runsUnder_member_mono hkn ht ha hR hC.2.2.2.2.1 hal hr
  · refine memberHolds_mono (hSameTask _) hg hRun hkn (fun o ho _ => hOwe o ho) hag ?_ hh
    intro a ha htask hchild hmatch
    obtain ⟨b, hb, hbTask, hbPlace, hbChild, hbMatch⟩ := startedAgents_keepMatch B.s (memberView t w.place)
      (stepAt t w.place).1 w.claim hC.2.2.2.2.1 hal ha hchild ((sameAgent_iff _ _).2 hmatch)
    exact ⟨b, by rw [hR]; exact hb, hbTask.trans htask, hbPlace, hbChild, (sameAgent_iff _ _).1 hbMatch⟩
  · intro u hu huGen huHeld huFresh huRun huMatch
    apply h8 u (by rw [hWait, take_erase_le (Nat.le_of_lt hk) hi']; exact hu) (huGen.trans hg.symm) huHeld
    · rwa [staleWait_congr hg (hSameTask _) ha]
    · rwa [hSameTask]
    · rwa [hag]

/-- A start keeps the loader's contracts. -/
theorem contract_after {s s' : State} {i : Nat} {x : String} {X : Task} (F : StartFrame s s' i x X)
    (hO : HeldStartsOwned s) (hW : WaitersRunNothing s) : HeldStartsOwned s' ∧ WaitersRunNothing s' := by
  have htask : ∀ id, id ≠ x → taskWithId s' id = taskWithId s id :=
    fun id hne => taskWithId_set_ne F.found F.tasks F.id hne
  have hself : taskWithId s' x = some X := taskWithId_set_self F.found F.tasks F.id
  constructor
  · intro w hw
    refine hO w ?_
    rw [F.waiters] at hw
    exact (List.mem_append.mp hw).elim List.mem_of_mem_take List.mem_of_mem_drop
  · intro o ho
    by_cases hox : o.task = x
    · rw [hox, hself]
      simp [F.wait, WaitAgent]
    · rw [htask _ hox]
      exact hW o (F.agents.mem ho hox)

private theorem HandOnContract.memberInv {s : State} (h : HandOnContract s) : MemberInv s :=
  ⟨h.2.2.1, h.2.2.2.1, currentWaitKeysUnique_of_owned h.2.2.2.2.2.1 h.2.1,
    h.2.2.2.2.2.2, h.2.2.2.2.1⟩

private theorem handOnContract_of_memberInv {s : State} (hW : WaitersRunNothing s) (hO : HeldStartsOwned s)
    (h : MemberInv s) : HandOnContract s :=
  ⟨hW, hO, h.agents, h.unowed, h.order, h.ownedKeysUnique, h.taskWait⟩

private theorem member_contract_after {B : Stepping} {s' : State} {effs : List Effect} {i : Nat}
    (hStart : StartFromMember B i s' effs) (hi : StartReady B.s i)
    (hm : memberStanding (B.s.tasks.getD (taskIndex B.s.tasks (B.s.agentWaiters.getD i default).task).1 default)
      (B.s.agentWaiters.getD i default).place = true)
    (h : HandOnContract B.s) : HandOnContract s' := by
  let w := B.s.agentWaiters.getD i default
  let t := B.s.tasks.getD (taskIndex B.s.tasks w.task).1 default
  have hT : taskWithId B.s w.task = some t := by rw [taskWithId_eq, if_pos (ready_found hi)]
  have hId := taskWithId_id hT
  obtain ⟨ht, _, _, _, _, hR, hw, _⟩ := fromMember_active_fields hStart hm
  have htask : ∀ id, taskWithId s' id = taskWithId B.s id := by intro id; unfold taskWithId; rw [ht]
  have hA : PutAgents B.s.runningAgents s'.runningAgents w.task := by
    rw [hR]
    rcases startedAgents_cases B.s (memberView t w.place) (stepAt t w.place).1 w.claim with he | ⟨o, ho, he⟩
    · exact Or.inl he
    · exact Or.inr ⟨o, ho.trans hId, he⟩
  refine handOnContract_of_memberInv ?_ ?_ (startFromMember_keeps hi hm hStart h.memberInv)
  · intro o ho
    rw [htask]
    by_cases he : o.task = w.task
    · rw [he, hT]
      simp [(memberStanding_parts hm).2.1, WaitAgent]
    · exact h.1 o (hA.mem ho he)
  · intro e he
    rw [hw] at he
    exact h.2.1 e ((List.mem_append.1 he).elim List.mem_of_mem_take List.mem_of_mem_drop)

private theorem pass_length_after {s s' : State} {i n : Nat}
    (h : s'.agentWaiters = s.agentWaiters.take i ++ s.agentWaiters.drop (i + 1))
    (hi : i < s.agentWaiters.length) (hl : s.agentWaiters.length ≤ i + (n + 1)) :
    s'.agentWaiters.length ≤ i + n := by
  rw [h]
  simp only [List.length_append, List.length_take, List.length_drop]
  omega

/-- The starting pass of an agent-available fact, from index `i` with `n` passes left, over a queue it reaches the end
of, from a stepping none of whose held starts before `i` may start, leaves no held start that may start. -/
theorem pass_none_ready :
    ∀ (n i : Nat) (B R : Stepping), StartPass none n i B R → B.s.agentWaiters.length ≤ i + n →
      (∀ k < i, ¬ StartReady B.s k) → HandOnContract B.s → ∀ j, ¬ StartReady R.s j
  | 0, i, B, R, h, hlen, hk, _ => by
    have hR : R = B := h
    subst hR
    intro j hj
    by_cases hji : j < i
    · exact hk j hji hj
    · exact absurd (ready_lt hj) (by omega)
  | n + 1, i, B, R, h, hlen, hk, hc => by
    have hnames : Names none B.s i := fun _ p => absurd p (by simp)
    by_cases hr : StartReady B.s i
    · obtain ⟨s', effs, hs, hp⟩ := h.1 ⟨hr, hnames⟩
      let w := B.s.agentWaiters.getD i default
      let t := B.s.tasks.getD (taskIndex B.s.tasks w.task).1 default
      have hlt := ready_lt hr
      cases hm : memberStanding t w.place with
      | false =>
        have ho := hs.1 hm
        obtain ⟨X, F⟩ := StartFromOwn.startFrame ho hr
        obtain ⟨hO', hW'⟩ := contract_after F hc.2.1 hc.1
        have hG : grouped t = false := hc.2.2.2.2.2.2 t
          (C5Frames.taskIndex_found (ready_found hr)).2.1 (ready_waits hr rfl hm).2
        have hc' := handOnContract_of_memberInv hW' hO' (startFromOwn_keeps hr hm ho hc.memberInv)
        exact pass_none_ready n i { s := s', effects := effs, «at» := B.«at» } R hp (pass_length_after F.waiters hlt hlen)
          (fun k hki => notReady_before rfl F hr hc.2.1 hc.1 hG hki (hk k hki)) hc'
      | true =>
        have hM := hs.2 hm
        obtain ⟨_, _, _, _, _, _, hWait, _⟩ := fromMember_active_fields hM hm
        exact pass_none_ready n i { s := s', effects := effs, «at» := B.«at» } R hp (pass_length_after hWait hlt hlen)
          (fun k hki => notReady_before_member hM hr hm hc hki (hk k hki)) (member_contract_after hM hr hm hc)
    · refine pass_none_ready n (i + 1) B R (h.2 fun h' => hr h'.1) (by omega) ?_ hc
      intro k hki
      by_cases hki' : k < i
      · exact hk k hki'
      · have : k = i := by omega
        subst this
        exact hr

/-! ## The guarantee -/

/-- **An agent-available fact leaves no held start that may start.** Of the state's generation, over an issue that does
not linger and a state that keeps the loader's contracts: no held start waits for an agent that no running step
holds while no earlier held start of the generation waits for it. -/
theorem agent_available_none_ready (s : State) («at» : Core.Time) (hl : s.lingers = false) (hC : LoadContract s) :
    ∀ j, ¬ StartReady (step s (NewAgentAvailable «at» s.generation)).1 j := by
  have hp := (agent_available s (NewAgentAvailable «at» s.generation) rfl rfl).2 hl
  refine pass_none_ready _ 0 _ _ hp (by omega) (fun k hk => absurd hk (Nat.not_lt_zero k)) ?_
  exact handOnContract_of_memberInv hC.1.1 (fun w hw => hC.1.2.1 w (List.filter_sublist.subset hw))
    (reconciled_keeps s «at» hC.1.memberInv)

/-- **At a fact's close no held start is left that may start** (`ReleasesHeld`): the hand-on runs after every
hand-off of the close, over the record they leave. -/
theorem close_releases_held : ReleasesHeld closeFact := fun _ «at» _ _ hl hC =>
  agent_available_none_ready _ «at» hl hC

/-- The close starts the first held start that may start in the queue the hand-on reconciles from the record the
hand-offs leave: its `Close` `started` is among the close's effects. -/
theorem close_starts_earliest (s : State) («at» : Core.Time) (mid : State → State) (hs : List Owe)
    (hl : (handed s «at» mid hs).1.lingers = false) (j : Nat)
    (hj : StartReady (reconciled (handed s «at» mid hs).1 «at»).s j)
    (hfirst : ∀ k < j, ¬ StartReady (reconciled (handed s «at» mid hs).1 «at»).s k) :
    startedClose (reconciled (handed s «at» mid hs).1 «at») j ∈ (closeFact s «at» mid hs).2 := by
  have hp := (agent_available (handed s «at» mid hs).1
    (NewAgentAvailable «at» (handed s «at» mid hs).1.generation) rfl rfl).2 hl
  exact List.mem_append_right _ (startPass_reaches _ 0 _ _ j hp (Nat.zero_le j)
    (by rw [Nat.zero_add]; exact ready_lt hj) (fun k _ hk => hfirst k hk) hj)

/-! ## G1On10082's case, closed in this order -/

namespace Witness

/-- One implementer step, of logical agent `x`, under `claim`. -/
def xLine (claim : String) : List LineStep :=
  [{ (default : LineStep) with phase := Implementing, role := Implementer, claim, implements := true, agent := "x" }]

def xTask (id claim : String) (state : TaskState) («at» : Int64) : Task :=
  { (default : Task) with id, line := xLine claim, «at», state }

/-- The start of task `task`'s implementer step at place 1, under `claim`. -/
def startOf (task claim : String) : Owe :=
  { (default : Owe) with claim, role := Implementer, task, place := 1, phase := Implementing }

/-- `a` and `h` at their steps, `h`'s holding `x` in the loader's snapshot; `u` waits, not started. -/
def hHolds : State :=
  { (default : State) with
    issue := "L-208", tree := "L-208", generation := 3, owner := "L-208/architect", runningAgentsKnown := true,
    tasks := [xTask "a" "ia" TaskRunning 1, xTask "h" "ih" TaskRunning 1, xTask "u" "iu" "waiting" 0],
    runningAgents := [{ task := "h", place := 1, agent := "x", claimAgent := "ih", childrenHeld := false }] }

/-- `a`'s start, found busy at 100 while `h`'s step holds `x`: the core holds it (episode 1). -/
def heldA : State := (step hHolds (NewAwaitAgent 100 (startOf "a" "ia"))).1

/-- `h`'s step has left `x` with no fact of the issue: `h` done, and the snapshot holds no running step. -/
def before : State :=
  { heldA with
    tasks := heldA.tasks.map fun t => if t.id == "h" then { t with state := TaskDone } else t,
    runningAgents := [] }

/-- The start the settle makes of `u` (`runReady` → `StartReady`): `u` at its step, running, waiting for nothing, which
the next load reads among the running steps (`pods.go:390`). Its start is handed to the core (`uStart`). -/
def startU (s : State) : State :=
  { s with
    tasks := s.tasks.map fun t => if t.id == "u" then { t with state := TaskRunning, «at» := 1, wait := "" } else t,
    runningAgents := put s.runningAgents
      { task := "u", place := 1, agent := "x", claimAgent := "iu", childrenHeld := false } byTask }

/-- `u`'s start, as the settle hands it to the core. -/
def uStart : Owe := startOf "u" "iu"

/-- The control's write: `u` at its step waiting for the join of its needs, which the next load reads as no running
step, and which hands no start (`effects_starts.go:137-138`: a step that waits for its join waits before its
hand-off). -/
def joinU (s : State) : State :=
  { s with tasks := s.tasks.map fun t => if t.id == "u" then { t with state := TaskRunning, «at» := 1, wait := WaitJoin } else t }

/-- Whether `effs` close the held start of episode `episode` `started`. -/
def startsEpisode (effs : List Effect) (episode : Int64) : Bool :=
  effs.any fun f => f.kind == EffectClose && f.close.kind == "start" && f.close.episode == episode &&
    f.close.outcome == Core.Started

end Witness

open Witness

/-- The case: `a` holds its start for `x` (episode 1) before the fact; the record the close's hand-off leaves holds
`a`'s and `u`'s held starts, `a` first, no running step, and keeps the loader's contracts. Closed in this order, the
close starts `a` (its `Close` `started`, its owe), and `u` waits behind it. -/
theorem fixed_starts_a :
    before.agentWaiters.map (fun w => (w.task, w.episode)) = [("a", 1)] ∧
    (handed before 300 startU [uStart]).1.agentWaiters.map (·.task) = ["a", "u"] ∧
    (handed before 300 startU [uStart]).1.runningAgents = [] ∧
    (handed before 300 startU [uStart]).1.lingers = false ∧ LoadContract (handed before 300 startU [uStart]).1 ∧
    startsEpisode (closeFact before 300 startU [uStart]).2 1 = true ∧
    ((closeFact before 300 startU [uStart]).2.filter (·.kind == EffectOweTask)).map (·.owe.task) = ["a"] ∧
    (closeFact before 300 startU [uStart]).1.agentWaiters.map (·.task) = ["u"] := by
  decide +kernel

/-- The same case by the theorem: no held start is left that may start. -/
theorem fixed_releases : ∀ j, ¬ StartReady (closeFact before 300 startU [uStart]).1 j :=
  close_releases_held before 300 startU [uStart] (by decide +kernel) (by decide +kernel)

namespace GroupOccupantReplaced

def earlier : AgentWaiter :=
  { (default : AgentWaiter) with
    generation := 3, task := "a", place := 1, role := Implementer, claim := "ia", agent := "x", claimAgent := "ia",
    episode := 1, start := startOf "a" "ia" }

def later : AgentWaiter :=
  { C5Witness.checkerWait "y" with task := "b", start := { (C5Witness.checkerWait "y").start with task := "b" } }

def before : State :=
  { (default : State) with
    issue := "L-7", generation := 3, lastEffect := 5, runningAgentsKnown := true,
    tasks := [{ xTask "a" "ia" TaskRunning 1 with wait := WaitAgent },
      { (default : Task) with id := "b", line := C5Witness.turnLineY, «at» := 2, state := TaskRunning }],
    runningAgents := [{ task := "b", place := 3, agent := "x", claimAgent := "c", childrenHeld := false }],
    agentWaiters := [earlier, later] }

theorem witness :
    before.lingers = false ∧ WaitersRunNothing before ∧ HeldStartsOwned before ∧ ¬ LoadContract before ∧
    ¬ StartReady before 0 ∧ StartReady before 1 ∧
    ((step before (NewAgentAvailable 200 3)).1.agentWaiters.map (·.episode)) = [1] ∧
    StartReady (step before (NewAgentAvailable 200 3)).1 0 := by
  decide +kernel

def solo : State :=
  { before with
    tasks := [before.tasks.getD 0 default,
      { (default : Task) with
        id := "b", line := [(C5Witness.turnLineY.getD 2 default)], «at» := 1, state := TaskRunning, wait := WaitAgent }],
    runningAgents := [],
    agentWaiters := [earlier, { later with place := 1, start := { later.start with place := 1 } }] }

theorem control :
    LoadContract solo ∧ grouped (solo.tasks.getD 1 default) = false ∧
    (step solo (NewAgentAvailable 200 3)).1.agentWaiters.length = 0 := by
  decide +kernel

end GroupOccupantReplaced

/-- info: 'Workflow.HeldRelease.GroupOccupantReplaced.witness' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms GroupOccupantReplaced.witness
/-- info: 'Workflow.HeldRelease.GroupOccupantReplaced.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms GroupOccupantReplaced.control

namespace UnsortedMemberOccupants

open GroupOccupantReplaced

def front : AgentOccupant :=
  { task := "b", place := 3, agent := "y", claimAgent := "c", childrenHeld := false }

def steady : State :=
  { before with
    tasks := [{ xTask "a" "x" TaskRunning 1 with wait := WaitAgent }, before.tasks.getD 1 default],
    agentWaiters := [{ earlier with claim := "x", claimAgent := "x", start := startOf "a" "x" }, later],
    runningAgents := [front] }

def unsorted : State :=
  { steady with runningAgents := [front,
    { task := "ab", place := 1, agent := "other", claimAgent := "other", childrenHeld := false },
    { front with claimAgent := "x" }] }

theorem witness :
    WaitersRunNothing unsorted ∧ HeldStartsOwned unsorted ∧ MemberAgentsMatch unsorted ∧
    MemberWaitsUnowed unsorted ∧ ¬ LoadContract unsorted ∧
    unsorted.lingers = false ∧ ¬ StartReady unsorted 0 ∧ StartReady unsorted 1 ∧
    (step unsorted (NewAgentAvailable 200 3)).1.agentWaiters.map (·.episode) = [1] ∧
    StartReady (step unsorted (NewAgentAvailable 200 3)).1 0 := by
  decide +kernel

theorem control :
    LoadContract steady ∧ (step steady (NewAgentAvailable 200 3)).1.agentWaiters.isEmpty = true := by
  decide +kernel

end UnsortedMemberOccupants

/-- info: 'Workflow.HeldRelease.UnsortedMemberOccupants.witness' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms UnsortedMemberOccupants.witness
/-- info: 'Workflow.HeldRelease.UnsortedMemberOccupants.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms UnsortedMemberOccupants.control

namespace MemberOwedAndWaiting

def member (role claim : String) (together : Bool) : LineStep :=
  { (default : LineStep) with phase := StepPhase, role, claim, together }

def wait (role claim : String) (place episode : Int64) : AgentWaiter :=
  { (default : AgentWaiter) with
    generation := 3, task := "a", place, role, claim, claimAgent := claim, episode,
    start := { (default : Owe) with task := "a", place, role, claim, phase := StepPhase } }

def before : State :=
  { (default : State) with
    issue := "L-7", generation := 3, lastEffect := 3, runningAgentsKnown := true,
    tasks := [{ (default : Task) with
      id := "a", «at» := 1, state := TaskRunning, line := [member "first" "x" false, member "second" "y" true] }],
    agentWaiters := [wait "first" "x" 1 1, wait "second" "y" 2 2],
    owed := [{ (default : Owed) with task := "a", place := 2, role := "second", claim := "x", effect := 3, entry := 1 }] }

theorem witness :
    WaitersRunNothing before ∧ HeldStartsOwned before ∧ MemberAgentsMatch before ∧ ¬ LoadContract before ∧
    before.lingers = false ∧ ¬ StartReady before 0 ∧ StartReady before 1 ∧
    (step before (NewAgentAvailable 200 3)).1.agentWaiters.map (·.episode) = [1] ∧
    StartReady (step before (NewAgentAvailable 200 3)).1 0 := by
  decide +kernel

def startAlone : State := { before with owed := [] }

theorem control :
    LoadContract startAlone ∧ (step startAlone (NewAgentAvailable 200 3)).1.agentWaiters.isEmpty = true := by
  decide +kernel

end MemberOwedAndWaiting

/-- info: 'Workflow.HeldRelease.MemberOwedAndWaiting.witness' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms MemberOwedAndWaiting.witness
/-- info: 'Workflow.HeldRelease.MemberOwedAndWaiting.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms MemberOwedAndWaiting.control

/-! ## The axioms check -/

/-- info: 'Workflow.HeldRelease.agent_available_none_ready' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms agent_available_none_ready
/-- info: 'Workflow.HeldRelease.close_releases_held' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms close_releases_held
/-- info: 'Workflow.HeldRelease.close_starts_earliest' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms close_starts_earliest
/-- info: 'Workflow.HeldRelease.fixed_starts_a' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms fixed_starts_a
/-- info: 'Workflow.HeldRelease.fixed_releases' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms fixed_releases
/-- info: 'Workflow.HeldRelease.waitAgentOf_twin' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms waitAgentOf_twin
/-- info: 'Workflow.HeldRelease.not_ready_of_twin' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms not_ready_of_twin
/-- info: 'Workflow.HeldRelease.notReady_before' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms notReady_before
/-- info: 'Workflow.HeldRelease.contract_after' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms contract_after
/-- info: 'Workflow.HeldRelease.pass_none_ready' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms pass_none_ready

end Workflow.HeldRelease
