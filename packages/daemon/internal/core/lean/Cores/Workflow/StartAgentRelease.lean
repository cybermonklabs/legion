import Cores.Workflow.StartAgentMove

/-!
# The per-agent invariant through a release, a delivery and a pull request event

S2 of the one-decider plan (INFRA-6532): `AgentInv` (the loader's contract `RunningSnapshot`, the occupants of live
starts apart `OccupantsApart`, and distinct task ids) holds after three events of the copy's `step`:

- `delivered_keeps`: a delivery closes the owed starts it names (`closeOwed`), which starts nothing.
- `agentAvailable_keeps`: an agent-available fact, or a held start's work point. Each stale held start is mooted;
  each held start the event starts is held again (`holdsStart`, its task in a state other than running) or entered
  ready (`enterReady … true …`). The ready entry puts in the occupant `rememberRunningAgent` records, whose names are
  the agent the release read free: `agentWaitReady` found no other occupant, not held by its children, under the
  agent the start runs as (`ready_facts`). Each release changes the occupants the next waiter reads, so the loop
  carries `AgentInv` from one waiter to the next.
- `pullRequest_keeps`: a pull request event changes only the pull request, tells the owner, or moves the
  implementing task on, which `moveOn_keeps` (`StartAgentMove.lean`) covers.

A release puts its task's occupant in by task (`put`), with no forget before it, so its shape is `PutAgents`, not the
entry's `EntryAgents`; `put_quiet` and `put_started` are `entered_quiet` and `entered_started` for that shape.
-/

namespace Workflow

open AwaitAgentRepeat StartAgent StartAgentStep

set_option linter.unusedSimpArgs false

namespace StartAgentRelease

/-! ## The fields the invariant reads -/

/-- The fields the invariant reads beside the tasks. -/
structure Kept (X Y : State) : Prop where
  owed : Y.owed = X.owed
  agents : Y.runningAgents = X.runningAgents
  known : Y.runningAgentsKnown = X.runningAgentsKnown
  arch : Y.ownArchitect = X.ownArchitect

theorem tellEnded_default (st : Stepping) : tellEnded st default = st := by
  unfold tellEnded
  have : ((default : Notice).kind != "") = false := by decide
  simp only [this, Bool.false_eq_true, ↓reduceIte]

theorem holdRetro_fields (st : Stepping) (ti : Nat) (t : Task) (hold : RetroHold) :
    ∃ t' : Task, (holdRetro st ti t hold default).s.tasks = st.s.tasks.set ti t' ∧ t'.id = t.id ∧
      t'.state = TaskHeldForChildren ∧ Kept st.s (holdRetro st ti t hold default).s := by
  unfold holdRetro
  simp only [Id.run_bind, Id.run_pure, putTask, tellEnded_default]
  split
  · exact ⟨_, rfl, rfl, rfl, rfl, rfl, rfl, rfl⟩
  · exact ⟨_, rfl, rfl, rfl, rfl, rfl, rfl, rfl⟩

theorem awaitChildren_fields (st : Stepping) (ti : Nat) (t : Task) (mb : Bool) (c : Handoff) (n : Notice) :
    (awaitChildren st ti t mb c n).s.tasks = st.s.tasks.set ti { t with state := TaskAwaitingChildren } ∧
      Kept st.s (awaitChildren st ti t mb c n).s := by
  obtain ⟨cs, h⟩ := awaitChildren_eq st ti t mb c n
  rw [h]
  exact ⟨rfl, rfl, rfl, rfl, rfl⟩

/-- A start `holdsStart` holds: the task at its index is put, of its id, in a state other than running. -/
theorem holdsStart_held {st : Stepping} {t : Task} {mb : Bool} {c : Handoff}
    (hh : (holdsStart st t mb c default).1 = true) :
    ∃ t' : Task, (holdsStart st t mb c default).2.s.tasks = st.s.tasks.set (taskIndex st.s.tasks t.id).1 t' ∧
      t'.id = t.id ∧ t'.state ≠ TaskRunning ∧ Kept st.s (holdsStart st t mb c default).2.s := by
  cases hr : (retroHoldOf st.s t).2
  · cases hc : childrenHold st t (default : Notice).phase
    · rw [holdsStart_none rfl hr hc] at hh
      simp at hh
    · rw [holdsStart_children rfl hr hc]
      obtain ⟨h1, h2⟩ := awaitChildren_fields st (taskIndex st.s.tasks t.id).1 t mb c default
      exact ⟨_, h1, rfl, awaitingChildren_ne_running, h2⟩
  · rw [holdsStart_retro rfl hr]
    obtain ⟨t', h1, h2, h3, h4⟩ := holdRetro_fields st (taskIndex st.s.tasks t.id).1 t (retroHoldOf st.s t).1
    exact ⟨t', h1, h2, by rw [h3]; exact heldForChildren_ne_running, h4⟩

/-- A start `holdsStart` does not hold: at most the told record of the task's retro hold is reset. -/
theorem holdsStart_free {st : Stepping} {t : Task} {mb : Bool} {c : Handoff}
    (hh : (holdsStart st t mb c default).1 = false) :
    (holdsStart st t mb c default).2 = st ∨
      (holdsStart st t mb c default).2 =
        { st with s.tasks := st.s.tasks.set (taskIndex st.s.tasks t.id).1 { t with retroHeldTold := [] } } := by
  cases hr : (retroHoldOf st.s t).2
  · cases hc : childrenHold st t (default : Notice).phase
    · rw [holdsStart_none rfl hr hc]
      split
      · exact Or.inr rfl
      · exact Or.inl rfl
    · rw [holdsStart_children rfl hr hc] at hh
      simp at hh
  · rw [holdsStart_retro rfl hr] at hh
    simp at hh

/-- A held start's ready entry at a merge the issue may take with no stale step owed again (`takesMergeNow`, LEGION
2026-12-18 16:27Z): the task verifies, and no occupant is put in. -/
theorem enterReady_take_fields (st : Stepping) (t : Task) (step : LineStep) (claim : String) (mb : Bool)
    (c : Handoff) (reason : String) (failed : FailedInput)
<<<<<<< HEAD
    (ht : (step.phase == Merging && takesMergeNow st.s t) = true) :
||||||| merged common ancestors
    (ht : (step.phase == Merging && takesMergeAtMove st.s) = true) :
=======
    (ht : (step.phase == Merging && takesMergeAtMove st.s t) = true) :
>>>>>>> 878283a50af5fc793522643ba590656f08b0221d
    (enterReady st t step claim mb c reason default true failed).s.tasks =
        st.s.tasks.set (taskIndex st.s.tasks t.id).1 { t with state := TaskVerifying } ∧
      (enterReady st t step claim mb c reason default true failed).s.owed =
        st.s.owed.filter (fun o => !(o.task == t.id && o.place == t.«at» && o.role == step.role)) ∧
      (enterReady st t step claim mb c reason default true failed).s.runningAgents = st.s.runningAgents ∧
      (enterReady st t step claim mb c reason default true failed).s.runningAgentsKnown =
        st.s.runningAgentsKnown ∧
      (enterReady st t step claim mb c reason default true failed).s.ownArchitect = st.s.ownArchitect := by
  rw [enterReady_agent_take st t step claim mb c reason default failed ht]
  unfold takeMerge
  simp only [Id.run_bind, Id.run_pure, putTask, tellEnded_default, emit_eq]
  refine ⟨?_, ?_, ?_, ?_, ?_⟩ <;> first | trivial | rfl

/-- A held start's ready entry at a merge already in the issue's base: the task stays, and no occupant is put in. -/
theorem enterReady_base_fields (st : Stepping) (t : Task) (step : LineStep) (claim : String) (mb : Bool)
    (c : Handoff) (reason : String) (failed : FailedInput)
<<<<<<< HEAD
    (ht : (step.phase == Merging && takesMergeNow st.s t) = false)
    (hmb : (step.phase == Merging && st.s.pullRequest.state == PullRequestMerged &&
      st.s.pullRequest.mergedIntoIssueBase) = true) :
||||||| merged common ancestors
    (ht : (step.phase == Merging && takesMergeAtMove st.s) = false)
    (hmb : (step.phase == Merging && st.s.pullRequest.state == PullRequestMerged &&
      st.s.pullRequest.mergedIntoIssueBase) = true) :
=======
    (ht : (step.phase == Merging && takesMergeAtMove st.s t) = false)
    (hmb : (step.phase == Merging && t.pullState == PullRequestMerged &&
      t.pullMergedIntoIssueBase) = true) :
>>>>>>> 878283a50af5fc793522643ba590656f08b0221d
    (enterReady st t step claim mb c reason default true failed).s.tasks = st.s.tasks ∧
      (enterReady st t step claim mb c reason default true failed).s.owed =
        st.s.owed.filter (fun o => !(o.task == t.id && o.place == t.«at» && o.role == step.role)) ∧
      (enterReady st t step claim mb c reason default true failed).s.runningAgents = st.s.runningAgents ∧
      (enterReady st t step claim mb c reason default true failed).s.runningAgentsKnown =
        st.s.runningAgentsKnown ∧
      (enterReady st t step claim mb c reason default true failed).s.ownArchitect = st.s.ownArchitect := by
  rw [enterReady_agent_mergedBase st t step claim mb c reason default failed ht hmb, tellEnded_default]
  exact ⟨rfl, rfl, rfl, rfl, rfl⟩

/-- A held start's ready entry at any other step: the task stays, it is owed, and its step's agent is put in as
`startedAgents` states. -/
theorem enterReady_owe_fields (st : Stepping) (t : Task) (step : LineStep) (claim : String) (mb : Bool)
    (c : Handoff) (reason : String) (failed : FailedInput)
<<<<<<< HEAD
    (ht : (step.phase == Merging && takesMergeNow st.s t) = false)
    (hmb : (step.phase == Merging && st.s.pullRequest.state == PullRequestMerged &&
      st.s.pullRequest.mergedIntoIssueBase) = false) :
||||||| merged common ancestors
    (ht : (step.phase == Merging && takesMergeAtMove st.s) = false)
    (hmb : (step.phase == Merging && st.s.pullRequest.state == PullRequestMerged &&
      st.s.pullRequest.mergedIntoIssueBase) = false) :
=======
    (ht : (step.phase == Merging && takesMergeAtMove st.s t) = false)
    (hmb : (step.phase == Merging && t.pullState == PullRequestMerged &&
      t.pullMergedIntoIssueBase) = false) :
>>>>>>> 878283a50af5fc793522643ba590656f08b0221d
    (enterReady st t step claim mb c reason default true failed).s.tasks = st.s.tasks ∧
      (∃ n : Owed, (enterReady st t step claim mb c reason default true failed).s.owed =
        st.s.owed.filter (fun o => !(o.task == t.id && o.place == t.«at» && o.role == step.role)) ++ [n] ∧
        n.task = t.id) ∧
      (enterReady st t step claim mb c reason default true failed).s.runningAgents =
        startedAgents st.s t step claim ∧
      (enterReady st t step claim mb c reason default true failed).s.runningAgentsKnown =
        st.s.runningAgentsKnown ∧
      (enterReady st t step claim mb c reason default true failed).s.ownArchitect = st.s.ownArchitect := by
  rw [enterReady_agent_owe st t step claim mb c reason default failed ht hmb, tellEnded_default,
    rememberRunningAgent_started]
  split <;> exact ⟨rfl, ⟨_, rfl, rfl⟩, rfl, rfl, rfl⟩

/-! ## A wait the release reads -/

/-- A held start `invalidAgentWait` keeps is still wanted by its task's step at its place. -/
theorem invalidAgentWait_wants {s : State} {w : AgentWaiter} (h : invalidAgentWait s w = "") :
    WantsWait s (s.tasks.getD (taskIndex s.tasks w.task).1 default) w := by
  have hf := invalidAgentWait_found h
  rw [← staleWait_eq] at h
  unfold staleWait at h
  rw [taskWithId_eq, ite_eq_left hf] at h
  by_cases hg : w.generation ≠ s.generation
  · rw [ite_eq_left hg] at h
    exact absurd h (by decide)
  rw [ite_eq_right hg] at h
  dsimp only at h
  by_cases hk : KeepsWaitAt (s.tasks.getD (taskIndex s.tasks w.task).1 default) w.place
  · rw [ite_eq_right (not_not_intro hk)] at h
    by_cases hw : WantsWait s (s.tasks.getD (taskIndex s.tasks w.task).1 default) w
    · exact hw
    · rw [ite_eq_left hw] at h
      exact absurd h (by decide)
  · rw [ite_eq_left hk] at h
    exact absurd h (by decide)

/-- What a release reads of the held start `i` it starts, where that start is no stale step's at the merge (S3): its
task is at a place of the list, the start's claim is the step's, and no other occupant, not held by its children,
shares the agent the start runs as. -/
theorem ready_facts {s : State} {i : Nat} {w : AgentWaiter} {t : Task} (hk : s.runningAgentsKnown = true)
    (hw : s.agentWaiters.getD i default = w) (ht : s.tasks.getD (taskIndex s.tasks w.task).1 default = t)
    (hv : invalidAgentWait s w = "") (hr : agentWaitReady s i = true) (hrr : rerunWaits t w.place = false) :
    (taskIndex s.tasks w.task).1 < s.tasks.length ∧ claimOf s t t.«at» = w.claim ∧
      ∀ b ∈ s.runningAgents, b.task ≠ t.id → b.childrenHeld = false →
        agentsMatch (startIdentity s t (stepAt t t.«at»).1 w.claim) ⟨b.agent, b.claimAgent⟩ = false := by
  have hf := invalidAgentWait_found hv
  obtain ⟨hlt, -, hid⟩ := C5Frames.taskIndex_found hf
  rw [ht] at hid
  have hat : t.«at» = w.place := by rw [← ht]; exact invalidAgentWait_at hv (by rw [ht]; exact hrr)
  obtain ⟨hst, -, hcl, -⟩ := invalidAgentWait_wants hv
  rw [ht] at hst hcl
  refine ⟨hlt, by rw [hat]; exact hcl, ?_⟩
  obtain ⟨-, -, hnr, -⟩ := (waitReady_iff s i).2 hr
  rw [hw] at hnr
  unfold WaitAgentOf at hnr
  rw [taskWithId_eq, ite_eq_left hf, ht] at hnr
  dsimp only at hnr
  rw [ite_eq_left hst, ← hat] at hnr
  unfold RunsUnder at hnr
  rw [ite_eq_left hk] at hnr
  intro b hb hbt hbc
  cases hm : agentsMatch (startIdentity s t (stepAt t t.«at»).1 w.claim) ⟨b.agent, b.claimAgent⟩
  · rfl
  · exact (hnr ⟨b, hb, fun h => hbt (h.trans hid.symm), hbc, (sameAgent_iff _ _).2 hm⟩).elim

/-! ## Occupants put in by task, without a forget -/

theorem frame_agent {B S : State} {i : Nat} {x : String} {X : Task} (F : EntryFrame B S i x X)
    (hR : PutAgents B.runningAgents S.runningAgents x) {u : Task} (hux : u.id ≠ x) : agentOf S u = agentOf B u := by
  unfold agentOf startIdentity
  rw [claimOf_frame F.arch, F.known, hR.find? (fun y hy => by
    have h0 : (y.task == u.id) = false := by rw [hy]; simpa using Ne.symm hux
    simp only [h0, Bool.false_and])]

/-- A release that leaves its task no live start keeps the contract and the occupants apart. -/
theorem put_quiet {B S : State} {i : Nat} {x : String} {X : Task} (F : EntryFrame B S i x X)
    (hR : PutAgents B.runningAgents S.runningAgents x) (hsnap : SnapshotBut B [x]) (hap : ApartBut B [x])
    (hX : ¬ (LiveTask S X ∧ Reserves S X)) : RunningSnapshot S ∧ OccupantsApart S := by
  obtain ⟨hk, hsorted, hcov⟩ := hsnap
  have hnotx : ∀ z, LiveId S z → z ≠ x := by
    rintro z ⟨u, hu, huz, hlu, hru⟩ hzx
    exact hX (F.same hu (huz.trans hzx) ▸ ⟨hlu, hru⟩)
  refine ⟨⟨by rw [F.known]; exact hk, hR.sorted hsorted, ?_⟩, ?_⟩
  · intro u hu hlu hru
    have hux : u.id ≠ x := fun h => hnotx _ ⟨u, hu, rfl, hlu, hru⟩ h
    obtain ⟨a, ha, hat, hac, hao⟩ :=
      hcov u (F.other hu hux) (by simpa using hux) ((F.live hux).1 hlu) ((F.reserves u).1 hru)
    exact ⟨a, hR.keep ha (by rw [hat]; exact hux), hat, hac, by rw [frame_agent F hR hux]; exact hao⟩
  · intro a ha b hb hab hac hbc hla hlb
    have hax := hnotx _ hla
    have hbx := hnotx _ hlb
    exact hap a (hR.mem ha hax) b (hR.mem hb hbx) hab (by simpa using hax) (by simpa using hbx) hac hbc
      (F.liveId hax hla) (F.liveId hbx hlb)

/-- A release that starts its task keeps the contract and the occupants apart, where the occupant it puts in holds
the agent the start runs as and shares it with no other occupant not held by its children. -/
theorem put_started {B S : State} {i : Nat} {x : String} {X : Task} (F : EntryFrame B S i x X) {v : AgentOccupant}
    (hv : v.task = x) (hR : S.runningAgents = put B.runningAgents v byTask) (hvc : v.childrenHeld = false)
    (hvo : Occupies v (agentOf S X))
    (hfree : ∀ b ∈ B.runningAgents, b.task ≠ x → b.childrenHeld = false →
      agentsMatch ⟨v.agent, v.claimAgent⟩ ⟨b.agent, b.claimAgent⟩ = false)
    (hsnap : SnapshotBut B [x]) (hap : ApartBut B [x]) : RunningSnapshot S ∧ OccupantsApart S := by
  obtain ⟨hk, hsorted, hcov⟩ := hsnap
  have hE : PutAgents B.runningAgents S.runningAgents x := Or.inr ⟨v, hv, hR⟩
  have hsorted' := hE.sorted hsorted
  have hvmem : v ∈ S.runningAgents := by rw [hR]; exact mem_put_self _ _ _
  have honly : ∀ y ∈ S.runningAgents, y.task = x → y = v :=
    fun y hy hyx => unique_of_pairwise hsorted' hy hvmem (hyx.trans hv.symm)
  refine ⟨⟨by rw [F.known]; exact hk, hsorted', ?_⟩, ?_⟩
  · intro u hu hlu hru
    by_cases hux : u.id = x
    · rw [F.same hu hux]
      exact ⟨v, hvmem, hv.trans F.putId.symm, hvc, hvo⟩
    · obtain ⟨a, ha, hat, hac, hao⟩ :=
        hcov u (F.other hu hux) (by simpa using hux) ((F.live hux).1 hlu) ((F.reserves u).1 hru)
      exact ⟨a, hE.keep ha (by rw [hat]; exact hux), hat, hac, by rw [frame_agent F hE hux]; exact hao⟩
  · intro a ha b hb hab hac hbc hla hlb
    by_cases hax : a.task = x
    · rw [honly a ha hax]
      have hbx : b.task ≠ x := fun h => hab (hax.trans h.symm)
      exact hfree b (hE.mem hb hbx) hbx hbc
    · by_cases hbx : b.task = x
      · rw [honly b hb hbx, agentsMatch_comm]
        exact hfree a (hE.mem ha hax) hax hac
      · exact hap a (hE.mem ha hax) b (hE.mem hb hbx) hab (by simpa using hax) (by simpa using hbx) hac hbc
          (F.liveId hax hla) (F.liveId hbx hlb)

theorem inv_of_frame {B S : State} {i : Nat} {x : String} {X : Task} (F : EntryFrame B S i x X)
    (h : RunningSnapshot S ∧ OccupantsApart S) : AgentInv S := by
  refine ⟨h.1, h.2, ?_⟩
  unfold C5Frames.DistinctTasks
  rw [F.tasks, C5Frames.map_id_set (F.indexId.trans F.putId.symm)]
  exact F.distinct

theorem index_set {l : List Task} (hd : (l.map (·.id)).Nodup) {ti : Nat} (hti : ti < l.length) {x : Task}
    (hx : x.id = (l.getD ti default).id) : taskIndex (l.set ti x) x.id = (ti, true) := by
  rw [hx]
  exact C5Frames.reload hd hti (C5Frames.map_id_set hx.symm)

theorem owed_same {B S : State} (h : S.owed = B.owed) (u : Task) : OwedAt S u ↔ OwedAt B u := by
  unfold OwedAt
  rw [h]

theorem owed_filter {B S : State} {x : String} (m : Owed → Bool) (hm : ∀ o, m o = true → o.task = x)
    (extra : List Owed) (hx : ∀ o ∈ extra, o.task = x) (hS : S.owed = B.owed.filter (fun o => !m o) ++ extra)
    (u : Task) (hu : u.id ≠ x) : OwedAt S u ↔ OwedAt B u := by
  unfold OwedAt
  rw [hS]
  constructor
  · rintro ⟨o, ho, h1, h2, h3⟩
    rcases List.mem_append.1 ho with ho' | ho'
    · exact ⟨o, (List.mem_filter.1 ho').1, h1, h2, h3⟩
    · exact absurd (h1.symm.trans (hx o ho')) hu
  · rintro ⟨o, ho, h1, h2, h3⟩
    refine ⟨o, List.mem_append_left _ (List.mem_filter.2 ⟨ho, ?_⟩), h1, h2, h3⟩
    cases hmo : m o
    · rfl
    · exact absurd ((hm o hmo).symm.trans h1).symm hu

theorem startIdentity_congr {s s' : State} {t t' : Task} (hk : s'.runningAgentsKnown = s.runningAgentsKnown)
    (hr : s'.runningAgents = s.runningAgents) (hid : t'.id = t.id) (hat : t'.«at» = t.«at») (step : LineStep)
    (claim : String) : startIdentity s' t' step claim = startIdentity s t step claim := by
  unfold startIdentity
  rw [hk, hr, hid, hat]

/-! ## One release -/

/-- The ready entry of a released start keeps the invariant: `H` is the loop's state `B` with the released task `t`
put at its index as `t2`, of the same id, place, line and owner's retro. -/
theorem ready_keeps {B : State} {H : Stepping} {ti : Nat} {t t2 : Task} {claim : String} {mb : Bool}
    {c : Handoff} {reason : String} {failed : FailedInput}
    (hB : AgentInv B) (hti : ti < B.tasks.length) (ht : B.tasks.getD ti default = t)
    (hHt : H.s.tasks = B.tasks.set ti t2) (hHk : Kept B H.s)
    (h2id : t2.id = t.id) (h2at : t2.«at» = t.«at») (h2line : t2.line = t.line)
    (h2or : t2.ownersRetro = t.ownersRetro) (hclaim : claimOf B t t.«at» = claim)
    (hfree : ∀ b ∈ B.runningAgents, b.task ≠ t.id → b.childrenHeld = false →
      agentsMatch (startIdentity B t (stepAt t t.«at»).1 claim) ⟨b.agent, b.claimAgent⟩ = false) :
    AgentInv (enterReady H t2 (stepAt t t.«at»).1 claim mb c reason default true failed).s := by
  have hd : C5Frames.DistinctTasks B := hB.2.2
  have hsnap := snapshotBut_of hB.1 [t.id]
  have hap := apartBut_of' hB.2.1 [t.id]
  have hk : B.runningAgentsKnown = true := hB.1.1
  have hidB : (B.tasks.getD ti default).id = t.id := by rw [ht]
  have hstep : stepAt t2 t2.«at» = stepAt t t.«at» := by unfold stepAt; rw [h2line, h2at]
  have hclaim2 : ∀ S : State, S.ownArchitect = B.ownArchitect → claimOf S t2 t2.«at» = claim := by
    intro S hS
    rw [← hclaim]
    unfold claimOf
    rw [hstep, h2or, hS]
  have hindex : (taskIndex H.s.tasks t2.id).1 = ti := by
    rw [hHt, index_set hd hti (h2id.trans hidB.symm)]
  have frame : ∀ (S : State) (X : Task), X.id = t.id → S.tasks = B.tasks.set ti X →
      S.runningAgentsKnown = B.runningAgentsKnown → S.ownArchitect = B.ownArchitect →
      (∀ u : Task, u.id ≠ t.id → (OwedAt S u ↔ OwedAt B u)) → EntryFrame B S ti t.id X :=
    fun S X hX hS hk' ha' ho' => ⟨hd, hti, hidB, hX, hS, hk', ha', ho'⟩
  have hm : ∀ o : Owed, (o.task == t2.id && o.place == t2.«at» && o.role == (stepAt t t.«at»).1.role) = true →
      o.task = t.id := fun o h => by
    simp only [Bool.and_eq_true, beq_iff_eq] at h
    exact h.1.1.trans h2id
<<<<<<< HEAD
  by_cases htk : ((stepAt t t.«at»).1.phase == Merging && takesMergeNow H.s t2) = true
||||||| merged common ancestors
  by_cases htk : ((stepAt t t.«at»).1.phase == Merging && takesMergeAtMove H.s) = true
=======
  by_cases htk : ((stepAt t t.«at»).1.phase == Merging && takesMergeAtMove H.s t2) = true
>>>>>>> 878283a50af5fc793522643ba590656f08b0221d
  · -- the merge is taken: the task verifies, and no occupant is put in
    obtain ⟨hSt, hSo, hSr, hSk, hSa⟩ := enterReady_take_fields H t2 _ claim mb c reason failed htk
    generalize (enterReady H t2 (stepAt t t.«at»).1 claim mb c reason default true failed).s = S
      at hSt hSo hSr hSk hSa ⊢
    rw [hindex, hHt, List.set_set] at hSt
    have F := frame S { t2 with state := TaskVerifying } h2id hSt (hSk.trans hHk.known) (hSa.trans hHk.arch)
      (owed_filter (fun o => o.task == t2.id && o.place == t2.«at» && o.role == (stepAt t t.«at»).1.role) hm []
        (fun _ h => absurd h List.not_mem_nil) (by rw [hSo, hHk.owed, List.append_nil]))
    exact inv_of_frame F (put_quiet F (Or.inl (hSr.trans hHk.agents)) hsnap hap
      (fun h => verifying_ne_running h.1.1))
<<<<<<< HEAD
  have htk' : ((stepAt t t.«at»).1.phase == Merging && takesMergeNow H.s t2) = false := by simpa using htk
  by_cases hmb : ((stepAt t t.«at»).1.phase == Merging && H.s.pullRequest.state == PullRequestMerged &&
      H.s.pullRequest.mergedIntoIssueBase) = true
||||||| merged common ancestors
  have htk' : ((stepAt t t.«at»).1.phase == Merging && takesMergeAtMove H.s) = false := by simpa using htk
  by_cases hmb : ((stepAt t t.«at»).1.phase == Merging && H.s.pullRequest.state == PullRequestMerged &&
      H.s.pullRequest.mergedIntoIssueBase) = true
=======
  have htk' : ((stepAt t t.«at»).1.phase == Merging && takesMergeAtMove H.s t2) = false := by simpa using htk
  by_cases hmb : ((stepAt t t.«at»).1.phase == Merging && t2.pullState == PullRequestMerged &&
      t2.pullMergedIntoIssueBase) = true
>>>>>>> 878283a50af5fc793522643ba590656f08b0221d
  · -- the merge is in the issue's base already: the task stays at its merge, which reserves no agent
    obtain ⟨hSt, hSo, hSr, hSk, hSa⟩ := enterReady_base_fields H t2 _ claim mb c reason failed htk' hmb
    generalize (enterReady H t2 (stepAt t t.«at»).1 claim mb c reason default true failed).s = S
      at hSt hSo hSr hSk hSa ⊢
    have F := frame S t2 h2id (hSt.trans hHt) (hSk.trans hHk.known) (hSa.trans hHk.arch)
      (owed_filter (fun o => o.task == t2.id && o.place == t2.«at» && o.role == (stepAt t t.«at»).1.role) hm []
        (fun _ h => absurd h List.not_mem_nil) (by rw [hSo, hHk.owed, List.append_nil]))
    refine inv_of_frame F (put_quiet F (Or.inl (hSr.trans hHk.agents)) hsnap hap ?_)
    rintro ⟨-, -, -, -, -, hmg, -⟩
    simp only [Bool.and_eq_true, beq_iff_eq] at hmb
    exact hmg (by rw [hstep]; exact hmb.1.1)
  have hmb' : ((stepAt t t.«at»).1.phase == Merging && t2.pullState == PullRequestMerged &&
      t2.pullMergedIntoIssueBase) = false := by simpa using hmb
  -- the start is owed
  obtain ⟨hSt, ⟨n, hSo, hn⟩, hSr, hSk, hSa⟩ := enterReady_owe_fields H t2 _ claim mb c reason failed htk' hmb'
  generalize (enterReady H t2 (stepAt t t.«at»).1 claim mb c reason default true failed).s = S
    at hSt hSo hSr hSk hSa ⊢
  have F := frame S t2 h2id (hSt.trans hHt) (hSk.trans hHk.known) (hSa.trans hHk.arch)
    (owed_filter (fun o => o.task == t2.id && o.place == t2.«at» && o.role == (stepAt t t.«at»).1.role) hm [n]
      (fun o ho => by rw [List.mem_singleton.1 ho, hn, h2id]) (by rw [hSo, hHk.owed]))
  have hSk' : S.runningAgentsKnown = true := (hSk.trans hHk.known).trans hk
  by_cases hg : H.s.runningAgentsKnown = true ∧ t2.id ≠ "" ∧ claim ≠ "" ∧ (stepAt t t.«at»).1.owner = false ∧
      (stepAt t t.«at»).1.phase ≠ Merging
  · -- the step reserves an agent: its occupant is put in, under the agent the release read free
    have hI : startIdentity H.s t2 (stepAt t t.«at»).1 claim = startIdentity B t (stepAt t t.«at»).1 claim :=
      startIdentity_congr hHk.known hHk.agents h2id h2at _ _
    let v : AgentOccupant :=
      { task := t2.id, place := t2.«at», agent := (startIdentity B t (stepAt t t.«at»).1 claim).planned,
        claimAgent := (startIdentity B t (stepAt t t.«at»).1 claim).claim, childrenHeld := false }
    have hra : S.runningAgents = put B.runningAgents v byTask := by
      rw [hSr]
      unfold startedAgents
      rw [ite_eq_left hg, hI, hHk.agents]
    have hsorted' : (put B.runningAgents v byTask).Pairwise (fun a b => a.task < b.task) :=
      put_pairwise_task hsnap.2.1 v
    have hcl : (startIdentity B t (stepAt t t.«at»).1 claim).claim ≠ "" :=
      startIdentity_claim_ne B t _ hg.2.2.1
    refine inv_of_frame F (put_started F (v := v) h2id hra rfl ?_ ?_ hsnap hap)
    · -- the occupant holds the agent the start runs as
      unfold agentOf
      rw [hstep]
      unfold startIdentity
      rw [hSk', hra]
      simp only [Bool.not_true, Bool.false_eq_true, ↓reduceIte]
      rw [find?_unique hsorted' (mem_put_self _ _ _)
        (p := fun o => o.task == t2.id && o.place == t2.«at» && o.claimAgent != "")
        (by simp only [v, beq_self_eq_true, Bool.true_and, bne_iff_ne, ne_eq]; exact hcl)
        (fun y hy => by simp only [Bool.and_eq_true, beq_iff_eq] at hy; exact hy.1.1)]
      exact ⟨startIdentity_planned B t _ claim, rfl⟩
    · -- the release read the agent free
      exact fun b hb hbt hbc => hfree b hb hbt hbc
  · -- the step reserves no agent: no occupant is put in
    have hra : S.runningAgents = B.runningAgents := by
      rw [hSr]
      unfold startedAgents
      rw [ite_eq_right hg, hHk.agents]
    refine inv_of_frame F (put_quiet F (Or.inl hra) hsnap hap ?_)
    rintro ⟨-, hid, -, hcl, how, hmg, -⟩
    apply hg
    refine ⟨hHk.known.trans hk, hid, ?_, ?_, ?_⟩
    · rw [← hclaim2 S (hSa.trans hHk.arch)]
      exact hcl
    · rw [← hstep]
      exact how
    · rw [← hstep]
      exact hmg

/-- A release of the held start of `t`, at index `ti` of the loop's state `B`, keeps the invariant where
`holdsStart` holds the task: its retro waits for children, or it waits for its open children. -/
theorem release_hold {B : State} {st3 : Stepping} {ti : Nat} {t : Task} {mb : Bool} {c : Handoff}
    (hB : AgentInv B) (hti : ti < B.tasks.length) (ht : B.tasks.getD ti default = t)
    (h3t : st3.s.tasks = B.tasks.set ti { t with wait := "" }) (h3k : Kept B st3.s)
    (hh : (holdsStart st3 { t with wait := "" } mb c default).1 = true) :
    AgentInv (rememberHeldRetroAgent (holdsStart st3 { t with wait := "" } mb c default).2
      ({ t with wait := "" } : Task).id).s := by
  have hd : C5Frames.DistinctTasks B := hB.2.2
  have hidB : (B.tasks.getD ti default).id = t.id := by rw [ht]
  have hidx : taskIndex st3.s.tasks ({ t with wait := "" } : Task).id = (ti, true) := by
    rw [h3t]
    exact index_set hd hti hidB.symm
  obtain ⟨t', hHt, h'id0, h'st, hHk⟩ := holdsStart_held hh
  have h'id : t'.id = t.id := h'id0
  rw [hidx] at hHt
  generalize (holdsStart st3 { t with wait := "" } mb c default).2 = H at hHt hHk ⊢
  dsimp only at hHt
  rw [h3t, List.set_set] at hHt
  show AgentInv (rememberHeldRetroAgent H t.id).s
  have hHidx : taskIndex H.s.tasks t.id = (ti, true) := by
    rw [hHt, ← h'id]
    exact index_set hd hti (h'id.trans hidB.symm)
  have hget : H.s.tasks.getD (taskIndex H.s.tasks t.id).1 default = t' := by
    rw [hHidx, hHt]
    exact C5Frames.getD_set_self hti
  have hput : PutAgents H.s.runningAgents (rememberHeldRetroAgent H t.id).s.runningAgents t.id := by
    by_cases hs : t'.state = TaskHeldForChildren
    · rw [rememberHeldRetroAgent_agents H t.id t' (by rw [hHidx]) hget hs]
      rcases heldRetroAgents_cases H.s t' with h | ⟨v, hv, h⟩
      · exact Or.inl h
      · exact Or.inr ⟨v, hv.trans h'id, h⟩
    · rw [rememberHeldRetroAgent_other H t.id (by rw [hget]; exact hs)]
      exact Or.inl rfl
  obtain ⟨ra, hra⟩ := rememberHeldRetroAgent_eq H t.id
  rw [hra] at hput ⊢
  rw [hHk.agents, h3k.agents] at hput
  have F : EntryFrame B { H.s with runningAgents := ra } ti t.id t' :=
    ⟨hd, hti, hidB, h'id, hHt, hHk.known.trans h3k.known, hHk.arch.trans h3k.arch,
      fun u _ => owed_same (hHk.owed.trans h3k.owed) u⟩
  exact inv_of_frame F (put_quiet F hput (snapshotBut_of hB.1 _) (apartBut_of' hB.2.1 _) (fun h => h'st h.1.1))

/-- A release of the held start of `t`, at index `ti` of the loop's state `B`, keeps the invariant where
`holdsStart` does not hold the task: its ready entry. -/
theorem release_enter {B : State} {st3 : Stepping} {ti : Nat} {t : Task} {mb : Bool} {c : Handoff}
    {claim reason : String} {failed : FailedInput}
    (hB : AgentInv B) (hti : ti < B.tasks.length) (ht : B.tasks.getD ti default = t)
    (h3t : st3.s.tasks = B.tasks.set ti { t with wait := "" }) (h3k : Kept B st3.s)
    (hclaim : claimOf B t t.«at» = claim)
    (hfree : ∀ b ∈ B.runningAgents, b.task ≠ t.id → b.childrenHeld = false →
      agentsMatch (startIdentity B t (stepAt t t.«at»).1 claim) ⟨b.agent, b.claimAgent⟩ = false)
    (hh : (holdsStart st3 { t with wait := "" } mb c default).1 = false) :
    AgentInv (enterReady (holdsStart st3 { t with wait := "" } mb c default).2
      ((holdsStart st3 { t with wait := "" } mb c default).2.s.tasks.getD ti default) (stepAt t t.«at»).1 claim mb c
      reason default true failed).s := by
  have hd : C5Frames.DistinctTasks B := hB.2.2
  have hidB : (B.tasks.getD ti default).id = t.id := by rw [ht]
  have hidx : taskIndex st3.s.tasks ({ t with wait := "" } : Task).id = (ti, true) := by
    rw [h3t]
    exact index_set hd hti hidB.symm
  have hfacts := holdsStart_free hh
  generalize (holdsStart st3 { t with wait := "" } mb c default).2 = H at hfacts ⊢
  obtain ⟨t2, hHt, h2id, h2at, h2line, h2or, hHk⟩ : ∃ t2 : Task, H.s.tasks = B.tasks.set ti t2 ∧ t2.id = t.id ∧
      t2.«at» = t.«at» ∧ t2.line = t.line ∧ t2.ownersRetro = t.ownersRetro ∧ Kept B H.s := by
    rcases hfacts with rfl | rfl
    · exact ⟨_, h3t, rfl, rfl, rfl, rfl, h3k⟩
    · refine ⟨{ t with wait := "", retroHeldTold := [] }, ?_, rfl, rfl, rfl, rfl,
        h3k.owed, h3k.agents, h3k.known, h3k.arch⟩
      show st3.s.tasks.set (taskIndex st3.s.tasks _).1 _ = _
      rw [hidx]
      dsimp only
      rw [h3t, List.set_set]
  have hget : H.s.tasks.getD ti default = t2 := by
    rw [hHt]
    exact C5Frames.getD_set_self hti
  rw [hget]
  exact ready_keeps hB hti ht hHt hHk h2id h2at h2line h2or hclaim hfree

<<<<<<< HEAD
/-- S3 (LEGION 2026-12-17 23:31Z, point 3): the release of a stale step's held start, keyed to that step's own place
while its task stands at its merge, enters that place on the task as it stood there and keeps every task. The merge
reserves no agent, so the occupant the entry puts in and the start it owes, of that task, change no live start. -/
theorem release_rerun {st : Stepping} {w : AgentWaiter} {ti : Nat} {t : Task} {step : LineStep} {claim : String}
    {mb : Bool} {c : Handoff} {reason : String} {failed : FailedInput}
    (h : AgentInv st.s) (hti : ti < st.s.tasks.length) (ht : st.s.tasks.getD ti default = t)
    (hrr : rerunWaits t w.place = true) :
    AgentInv { enterReady st { t with «at» := w.place } step claim mb c reason default true failed with
      s.tasks := st.s.tasks }.s := by
  refine keeps_of_puts (B := st.s) (x := t.id) rfl ?_ ?_ ?_ ?_ ?_ h
  · exact (enterReady_puts _ _ _ _ _ _ _ _ _ _).1
  · exact (enterReady_puts _ _ _ _ _ _ _ _ _ _).2.1
  · exact (enterReady_puts _ _ _ _ _ _ _ _ _ _).2.2.1
  · exact (enterReady_puts _ _ _ _ _ _ _ _ _ _).2.2.2
  intro u hu hux hr
  have hu' : u = t := by rw [← ht]; exact same_task h.2.2 hti hu (by rw [ht]; exact hux)
  subst hu'
  unfold rerunWaits at hrr
  simp only [Bool.and_eq_true, beq_iff_eq] at hrr
  exact hr.2.2.2.2.1 hrr.1.2

/-- A pull request event keeps the invariant wherever a move of the implementing task keeps it: it changes only the
pull request (`gatePull`) and the time of the move, tells the merger off implementing (`tellMerger_keeps`), tells the
owner, or moves the task on (`moveOn`). -/
||||||| merged common ancestors
/-- A pull request event keeps the invariant wherever a move of the implementing task keeps it: it changes only the
pull request and the time of the move, tells the owner, or moves the task on (`moveOn`). -/
=======
/-- A pull request event keeps the invariant wherever a move of the implementing task, a merge's end of its hold, and
the end of a hold as work on main keep it: it changes only the pull request and the time of the move, tells the owner,
moves the task on (`moveOn`), enters it again at its place (`endHold`), or moves it on as work on main
(`applyOnMain`). -/
>>>>>>> 878283a50af5fc793522643ba590656f08b0221d
theorem pullRequest_keeps_of
    (hmove : ∀ (st : Stepping) (ti : Nat) (carried : Handoff) (ended : Notice) (worked : StepRecord),
      ti < st.s.tasks.length → AgentInv st.s → AgentInv (moveOn st ti carried ended worked).s)
    (hend : ∀ (st : Stepping) (ti : Nat) (reason : String) (worked : StepRecord),
      ti < st.s.tasks.length → AgentInv st.s → AgentInv (endHold st ti reason worked).s)
    (hmain : ∀ (st : Stepping) (at' : Core.Time) (ti : Nat) (carried : Handoff) (ended : Notice) (worked : StepRecord)
      (head : String), ti < st.s.tasks.length → AgentInv st.s →
      AgentInv (applyOnMain st at' ti carried ended worked head).s)
    (s : State) (at_ : Core.Time) (p : PullRequestEvent) (h : AgentInv s) :
    AgentInv (pullRequestEvent s at_ p).1 := by
  unfold pullRequestEvent
  simp only [Id.run_bind, id_bind, id_pure, id_run]
  have hc : ∀ X : State, X.tasks = s.tasks → X.owed = s.owed → X.runningAgents = s.runningAgents →
      X.runningAgentsKnown = s.runningAgentsKnown → X.ownArchitect = s.ownArchitect → AgentInv X :=
    fun X h1 h2 h3 h4 h5 => calm_keeps (calm_of_tasks h1 h4 h5 h3 (fun o ho => by rw [h2] at ho; exact ho)) h
  split
  · exact h
  split
  · exact hc _ rfl rfl rfl rfl rfl
  rename_i hfound
  have hf : (taskIndex s.tasks p.task).2 = true := by
    cases hb : (taskIndex s.tasks p.task).2
    · rw [hb] at hfound
      exact (hfound rfl).elim
    · rfl
  have hti := (C5Frames.taskIndex_found hf).1
  split
  · exact tellMerger_keeps _ _ (hc _ rfl rfl rfl rfl rfl)
  split
  · exact hc _ rfl rfl rfl rfl rfl
  split
  · exact hc _ rfl rfl rfl rfl rfl
  split
  · split
    · split
      · exact hmain _ _ _ _ _ _ _ hti (hc _ rfl rfl rfl rfl rfl)
      · -- `endHold`'s state does not read the run it ends, so any one stands for it.
        exact hend _ _ _ default hti (hc _ rfl rfl rfl rfl rfl)
    · exact hc _ rfl rfl rfl rfl rfl
  · split
    · split
      · exact hmove _ _ _ _ _ hti (hc _ rfl rfl rfl rfl rfl)
      · exact hc _ rfl rfl rfl rfl rfl
    · split
      · exact hc _ rfl rfl rfl rfl rfl
      · exact hc _ rfl rfl rfl rfl rfl

end StartAgentRelease

open StartAgentRelease

set_option hygiene false in
/-- A pass of `agentAvailable`'s reconciling loop, from `hb : AgentInv b.1.s`: a stale held start is mooted, which
changes neither the tasks, the owed starts nor the running agents. -/
local macro "moot_pass" : tactic => `(tactic| (
  split
  · split
    · exact calm_keeps (calm_of_tasks rfl rfl rfl rfl (fun o h => h)) hb
    · exact hb
  · exact hb))

set_option hygiene false in
/-- A pass of `agentAvailable`'s starting loop, from `hb : AgentInv b.1.s`: a held start the event does not start
changes nothing; one it starts is held again or entered. -/
local macro "release_pass" : tactic => `(tactic| (
  split
  · exact hb
  · rename_i hc
    simp only [Bool.not_eq_true, Bool.or_eq_false_iff] at hc
    obtain ⟨⟨⟨⟨-, -⟩, h3⟩, -⟩, h5⟩ := hc
    have h3' : invalidAgentWait b.1.s (b.1.s.agentWaiters.getD b.2 default) = "" := by simpa using h3
    have h5' : agentWaitReady b.1.s b.2 = true := by simpa using h5
    split
    · -- a stale step's held start starts at its own place, and its task stays at its merge (S3)
      rename_i hrr
      dsimp only [Id.run, ForInStep.value]
      exact release_rerun (StartAgentMove.Fixed.keeps ⟨rfl, rfl, rfl, rfl, rfl⟩ hb)
        (C5Frames.taskIndex_found (invalidAgentWait_found h3')).1 rfl (by simpa using hrr)
    · rename_i hrr
      obtain ⟨hlt, hcl, hfree⟩ := ready_facts hb.1.1 rfl rfl h3' h5' (by simpa using hrr)
      split
      · rename_i hh
        dsimp only [Id.run, ForInStep.value]
        exact release_hold hb hlt rfl rfl ⟨rfl, rfl, rfl, rfl⟩ hh
      · rename_i hh
        dsimp only [Id.run, ForInStep.value]
        exact release_enter hb hlt rfl rfl ⟨rfl, rfl, rfl, rfl⟩ hcl hfree (by simpa using hh)))

/-- A delivered owed start is closed: the invariant holds after it. -/
theorem delivered_keeps (s : State) (e : Core.EffectID) (h : AgentInv s) :
    AgentInv (closeOwed { s, effects := [], «at» := 0 } (fun o => o.effect == e) Core.Delivered).s := by
  refine calm_keeps (calm_of_tasks ?_ ?_ ?_ ?_ ?_) h <;> rw [closeOwed_eq]
  intro o ho
  exact (List.mem_filter.1 ho).1

/-- An agent-available fact, or a held start's work point, keeps the invariant: each stale held start is mooted,
and each held start it starts is held again or entered, its occupant put in under the agent its release read
free. -/
theorem agentAvailable_keeps (s : State) (at_ : Core.Time) (generation : Int64) (point : Option WorkPoint)
    (h : AgentInv s) : AgentInv (agentAvailable s at_ generation point).1 := by
  unfold agentAvailable
  split
  · exact h
  · simp only [Id.run_bind, id_bind, id_pure, id_run]
    split
    · split
      · refine forIn_inv (fun b : Stepping × Nat => AgentInv b.1.s) h ?_
        intro _ _ b hb
        moot_pass
      · refine forIn_inv (fun b : Stepping × Nat => AgentInv b.1.s)
          (forIn_inv (fun b : Stepping × Nat => AgentInv b.1.s) h ?_) ?_
        · intro _ _ b hb
          moot_pass
        · intro _ _ b hb
          release_pass
    · split
      · exact h
      · refine forIn_inv (fun b : Stepping × Nat => AgentInv b.1.s) h ?_
        intro _ _ b hb
        release_pass

/-- A pull request event keeps the invariant: it changes only the pull request and the time of the move, tells the
<<<<<<< HEAD
merger or the owner, or moves the implementing task on (`moveOn_keeps`). -/
||||||| merged common ancestors
owner, or moves the implementing task on (`moveOn_keeps`). -/
=======
owner, moves the implementing task on (`moveOn_keeps`), enters it again at its place (`endHold_keeps`), or moves it on
as work on main (`applyOnMain_keeps`). -/
>>>>>>> 878283a50af5fc793522643ba590656f08b0221d
theorem pullRequest_keeps (s : State) (at_ : Core.Time) (p : PullRequestEvent) (h : AgentInv s) :
    AgentInv (pullRequestEvent s at_ p).1 :=
  pullRequest_keeps_of moveOn_keeps endHold_keeps applyOnMain_keeps s at_ p h

/-! ## S3's pull request event: the review, the change, and the round after them -/

open StartAgentMove

namespace StartAgentRelease

theorem fixed_startApproval (st : Stepping) (d : ReviewDecision) (rv : Review) :
    Fixed st.s (startApproval st d rv).s := by
  unfold startApproval
  dsimp only
  repeat' split
  all_goals first
    | exact Fixed.refl _
    | exact ⟨rfl, rfl, rfl, rfl, rfl⟩

/-- A loop whose every pass writes none of the fields `Fixed` reads keeps them. -/
theorem fixed_loop {α : Type} (st X : Stepping) (hX : Fixed st.s X.s) (l : List α)
    (f : α → Stepping × Nat → Id (ForInStep (Stepping × Nat)))
    (hf : ∀ a ∈ l, ∀ b : Stepping × Nat, Fixed st.s b.1.s → Fixed st.s (Id.run (f a b)).value.1.s) :
    Fixed st.s (Id.run (forIn l (X, 0) f)).1.s :=
  forIn_inv (fun b : Stepping × Nat => Fixed st.s b.1.s) hX hf

/-- A review's decision written on the round's pull requests writes rows and linked pull requests only. -/
theorem fixed_decideEach (st : Stepping) (t : Task) (rv : Review) (d : ReviewDecision) (own : Bool) (li : Nat)
    (linked : Bool) (entry : Run) : Fixed st.s (decideEach st t rv d own li linked entry).s := by
  unfold decideEach
  dsimp only [Id.run, pure, bind]
  repeat' split
  all_goals
    refine fixed_loop _ _ ⟨rfl, rfl, rfl, rfl, rfl⟩ _ _ fun _ _ b hb => ?_
    dsimp only [Id.run]
    split
    · exact hb
    · exact hb

/-! The invariant walked through a function's body by the head of the state it names (`stale_walk`'s way): a choice,
a record write that keeps the fields `AgentInv` reads, an emit, an approval started, a decision written, a loop whose
passes write such records, or a lemma of the step. -/

theorem inv_ite {c : Prop} [Decidable c] {a b : Id Stepping} (ha : AgentInv (Stepping.s a))
    (hb : AgentInv (Stepping.s b)) : AgentInv (Stepping.s (@ite (Id Stepping) c _ a b)) := by
  split
  · exact ha
  · exact hb

theorem inv_ite' {c : Prop} [Decidable c] {a b : Stepping} (ha : AgentInv a.s) (hb : AgentInv b.s) :
    AgentInv (if c then a else b).s := by
  split
  · exact ha
  · exact hb

/-- A write of a stepping that keeps the tasks, the owed starts, the architect and the running agents. -/
theorem inv_upd {q : Stepping} {issue tree owner : String} {generation : Int64}
    {lingers mergerOwed : Bool} {receipts : List MergerReceipt} {attests : Bool} {evidence : List Attestation}
    {told : List Told} {pullRequest : PullRequest} {implementer : String} {movedAt : Core.Time}
    {runs : List Run} {rows : List Row} {applied : List Applied} {lastEffect : Core.EffectID}
    {planRoles : List String} {outOfWorkflow : Bool} {childrenWait : ChildrenWait} {childrenWaitedAt : Core.Time}
    {openChildren : List OpenChild} {beneath : List String} {resting : List RestingRoot} {linked : List PullRequest}
    {closeHeld : Bool} {entries : List RoleEntry} {agentWaiters : List AgentWaiter} {openRuns : List OpenRun}
    {treeWaits mergeCannotLand : Bool} {effects : List Effect} {at' : Core.Time} (h : AgentInv q.s) :
    AgentInv (Stepping.s ⟨⟨issue, tree, generation, owner, lingers, mergerOwed, receipts, attests, evidence, told,
      pullRequest, implementer, movedAt, q.s.tasks, runs, rows, applied, q.s.owed, lastEffect, planRoles,
      outOfWorkflow, q.s.ownArchitect, childrenWait, childrenWaitedAt, openChildren, beneath, resting, linked,
      closeHeld, entries, agentWaiters, q.s.runningAgentsKnown, q.s.runningAgents, openRuns, treeWaits,
      mergeCannotLand⟩, effects, at'⟩) :=
  h

theorem inv_startApproval {q : Stepping} {d : ReviewDecision} {rv : Review} (h : AgentInv q.s) :
    AgentInv (startApproval q d rv).s :=
  (fixed_startApproval q d rv).keeps h

theorem inv_decideEach {q : Stepping} {t : Task} {rv : Review} {d : ReviewDecision} {own : Bool} {li : Nat}
    {linked : Bool} {entry : Run} (h : AgentInv q.s) : AgentInv (decideEach q t rv d own li linked entry).s :=
  (fixed_decideEach q t rv d own li linked entry).keeps h

theorem inv_loop {α : Type} {X : Stepping} {l : List α} {f : α → Stepping × Nat → Id (ForInStep (Stepping × Nat))}
    (hX : AgentInv X.s) (hf : ∀ a ∈ l, ∀ b : Stepping × Nat, AgentInv b.1.s → AgentInv (Id.run (f a b)).value.1.s) :
    AgentInv (Id.run (forIn l (X, 0) f)).1.s :=
  forIn_inv (fun b : Stepping × Nat => AgentInv b.1.s) hX hf

set_option hygiene false in
/-- One step of the invariant walk (names resolved where it runs, so it reaches the lemmas after it), or a pass of a
loop, or the length a return reads, which a task write keeps. -/
macro "inv_walk" base:term "," len:term : tactic => `(tactic| repeat' (first
  | with_reducible exact $base
  | with_reducible apply inv_ite
  | with_reducible apply inv_ite'
  | with_reducible apply tellMerger_keeps
  | with_reducible apply oweRerun_keeps
  | with_reducible apply resetOn_keeps
  | with_reducible apply clearReruns_keeps
  | with_reducible apply inv_startApproval
  | with_reducible apply inv_decideEach
  | with_reducible apply keeps_emit
  | (with_reducible refine returnWork_keeps _ _ _ _ _ _ _ ?_ ?_)
  | (with_reducible refine inv_loop ?_ ?_)
  | (intro _ _ b hb
     dsimp only [Id.run]
     split
     · dsimp only [ForInStep.value]
       first | exact hb | exact inv_upd hb
     · dsimp only [ForInStep.value]
       first | exact hb | exact inv_upd hb)
  | with_reducible apply inv_upd
  | (simp only [clearReruns, putTask, List.length_set]
     rw [(fixed_startApproval _ _ _).1]
     first | exact $len | (split <;> exact $len))))

end StartAgentRelease

open StartAgentRelease

/-- A reset of the approval keeps the invariant: the approval reads no, the stale steps join the task's reruns (the task
is alike), the first runs again where none ran (`oweRerun_keeps`), and the merger is told. -/
theorem resetApproval_keeps (st : Stepping) (ti : Nat) (why : String) (stale : List Int64) (h : AgentInv st.s) :
    AgentInv (resetApproval st ti why stale).s := by
  unfold resetApproval
  dsimp only [Id.run, pure, bind]
  split
  · exact h
  · refine tellMerger_keeps _ _ ?_
    split
    · refine oweRerun_keeps _ _ _ ?_
      exact keeps_alikeAll (X := st.s) rfl rfl rfl (fun _ ho => ho)
        (alikeAll_set _ _ ⟨rfl, rfl, rfl, rfl, fun _ => ⟨rfl, rfl, rfl⟩⟩) h
    · exact keeps_alikeAll (X := st.s) rfl rfl rfl (fun _ ho => ho)
        (alikeAll_set _ _ ⟨rfl, rfl, rfl, rfl, fun _ => ⟨rfl, rfl, rfl⟩⟩) h

/-- A reset event keeps the invariant: it resets the approval (`resetApproval_keeps`), or changes nothing. -/
theorem resetOn_keeps (st : Stepping) (ti : Nat) (o : OwnEvent) (h : AgentInv st.s) : AgentInv (resetOn st ti o).s := by
  unfold resetOn
  split
  · exact resetApproval_keeps _ _ _ _ h
  · exact h

theorem changeOn_keeps (st : Stepping) (ti : Nat) (p : PullRequestEvent) (h : AgentInv st.s) :
    AgentInv (changeOn st ti p).s := by
  unfold changeOn
  dsimp only [Id.run, pure, bind]
  inv_walk h, (Nat.zero_lt_one)

/-- `Fixed X Y` for a `Y` written from `X` by records and choices (the review's `consume`): each field read through
the choices (`apply_ite`), which choose between equal fields. -/
macro "fixed_fields" : tactic => `(tactic| (
  refine ⟨?_, ?_, ?_, ?_, ?_⟩ <;>
    simp only [apply_ite Stepping.s, apply_ite State.tasks, apply_ite State.runningAgentsKnown,
      apply_ite State.ownArchitect, apply_ite State.runningAgents, apply_ite State.owed, Rows.ite_id_s_tasks,
      fixed_ite_known, fixed_ite_arch, fixed_ite_agents, fixed_ite_owed, ite_self]))

set_option maxHeartbeats 4000000 in
/-- A review event keeps the invariant: a dismissal takes back decisions and may reset the approval; a review of an
earlier run decides nothing; a request for changes after the round resets the approval before the merge
(`resetOn_keeps`), and at the merge tells the reviewer on work on main (`tellRejection`), else leaves the merge's
reruns and returns the task (`returnWork_keeps`); else the decision is written and the approval set or reset. The
choices are split first (`inv_ite`, as `C5.reviewOn_ids` splits them); each leaf is a record of the input, a loop of
such records, a decision written, an approval set or reset, a tell or a return. -/
theorem reviewOn_keeps (st : Stepping) (ti : Nat) (rv : Review) (hti : ti < st.s.tasks.length) (h : AgentInv st.s) :
    AgentInv (reviewOn st ti rv).s := by
  have hF : ∀ X : Stepping, Fixed st.s X.s → AgentInv X.s := fun X hX => hX.keeps h
  unfold reviewOn
  dsimp only [Id.run, pure, bind]
  repeat' (first | with_reducible apply inv_ite | with_reducible apply inv_ite')
  all_goals first
    | with_reducible exact h
    | (with_reducible refine resetOn_keeps _ _ _ ?_
       refine hF _ (fixed_loop _ _ ?_ _ _ fun _ _ b hb => ?_)
       · fixed_fields
       · dsimp only [Id.run]
         split
         · exact hb
         · exact hb)
    | (with_reducible refine returnWork_keeps _ _ _ _ _ _ _ ?_ ?_
       · simp only [clearReruns, putTask, List.length_set]
         rw [(fixed_startApproval _ _ _).1]
         first
           | exact hti
           | (simp only [apply_ite Stepping.s, apply_ite State.tasks, ite_self]; exact hti)
       · refine clearReruns_keeps _ _ (hF _ (Fixed.trans ?_ (fixed_startApproval _ _ _)))
         fixed_fields)
    | (with_reducible refine (fixed_startApproval _ _ _).keeps ?_
       refine hF _ (Fixed.trans ?_ (fixed_decideEach _ _ _ _ _ _ _ _))
       fixed_fields)
    | (with_reducible refine (fixed_decideEach _ _ _ _ _ _ _ _).keeps ?_
       refine hF _ ?_
       fixed_fields)
    | (with_reducible refine (fixed_tellRejection _ _ _ _).keeps ?_
       refine hF _ ?_
       fixed_fields)
    | (with_reducible refine (fixed_tellRejection _ _ _ _).keeps ?_
       refine (fixed_startApproval _ _ _).keeps ?_
       refine hF _ ?_
       fixed_fields)
    | (with_reducible refine resetOn_keeps _ _ _ ?_
       refine hF _ ?_
       fixed_fields)
    | (refine hF _ (fixed_loop _ _ ?_ _ _ fun _ _ b hb => ?_)
       · fixed_fields
       · dsimp only [Id.run]
         split
         · exact hb
         · exact hb)
    | (refine hF _ ?_
       fixed_fields)

/-- The round after a pull request event keeps the invariant: a deferred technical read ended (rows), the round
settled (`settleRound_keeps`), then its read of GitHub's merge state, the round obligation ended first
(`waitOnGitHub_keeps`). -/
theorem roundAfter_keeps (st : Stepping) (ti : Nat) (by_ : String) (hti : ti < st.s.tasks.length)
    (h : AgentInv st.s) : AgentInv (roundAfter st ti by_).s := by
  unfold roundAfter
  dsimp only [Id.run, pure, bind]
  repeat' split
  all_goals first
    | exact waitOnGitHub_keeps _ _ h
    | exact waitOnGitHub_keeps _ _ (settleRound_keeps _ _ _ _ _ _ _ _ hti h)
    | exact waitOnGitHub_keeps _ _ (settleRound_keeps _ _ _ _ _ _ _ _ hti
        (Fixed.keeps ⟨rfl, rfl, rfl, rfl, rfl⟩ h))

/-- S3's widened pull request event keeps the invariant: the implementing gate's own event, or the review or the
change, then the round after it, which a passed task on main skips (`roundEvent`'s guard). -/
theorem roundEvent_keeps (s : State) (at_ : Core.Time) (p : PullRequestEvent) (h : AgentInv s) :
    AgentInv (roundEvent s at_ p).1 := by
  unfold roundEvent
  simp only [Id.run_bind, id_bind, id_pure, id_run]
  split
  · exact h
  rename_i hfound
  have hf : (taskIndex s.tasks p.task).2 = true := by
    cases hb : (taskIndex s.tasks p.task).2
    · rw [hb] at hfound
      exact (hfound rfl).elim
    · rfl
  have hti := (C5Frames.taskIndex_found hf).1
  have h0 : AgentInv ({ s, effects := [], «at» := at_ } : Stepping).s := h
  have hlen : ∀ X : Stepping, X.s.tasks.map (·.id) = s.tasks.map (·.id) →
      (taskIndex s.tasks p.task).1 < X.s.tasks.length := fun X hX => by
    have := congrArg List.length hX
    simp only [List.length_map] at this
    rw [this]
    exact hti
  have hE : ∀ (Y : Stepping), AgentInv Y.s → Y.s.tasks.map (·.id) = s.tasks.map (·.id) → ∀ (by_ : String)
      (c : Prop) [Decidable c], AgentInv (if c then Y else roundAfter Y (taskIndex s.tasks p.task).1 by_).s := by
    intro Y hY hids by_ c _
    split
    · exact hY
    · exact roundAfter_keeps _ _ _ (hlen _ hids) hY
  split
  · exact pullRequest_keeps s at_ p h
  · refine hE _ ?_ ?_ _ _
    · split
      · exact reviewOn_keeps _ _ _ hti h0
      · exact changeOn_keeps _ _ _ h0
    · split
      · exact reviewOn_ids _ _ _ h.2.2 hti
      · exact changeOn_ids _ _ _

/-- Go's `Step` at a `pull_request` event keeps the invariant: the implementing gate's own event, or S3's widened one. -/
theorem pullRequestStep_keeps (s : State) (at_ : Core.Time) (p : PullRequestEvent) (h : AgentInv s) :
    AgentInv (pullRequestStep s at_ p).1 := by
  unfold pullRequestStep
  split
  · exact pullRequest_keeps s at_ p h
  · exact roundEvent_keeps s at_ p h

/-- info: 'Workflow.delivered_keeps' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms delivered_keeps
/-- info: 'Workflow.agentAvailable_keeps' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms agentAvailable_keeps
/-- info: 'Workflow.pullRequest_keeps' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms pullRequest_keeps
/-- info: 'Workflow.pullRequestStep_keeps' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms pullRequestStep_keeps

end Workflow
