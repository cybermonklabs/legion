import Cores.Workflow.StartAgentStep
import Cores.Workflow.ProgressReportRound

/-!
# At most one live start per agent through a move: `moveOn`, the returns and the review round

`StartAgentStep.lean` proves a move's entry keeps the per-agent invariant (`move_entry_keeps`). This module carries the
invariant (`AgentInv`: the loader's contract, the occupants of live starts apart, distinct task ids) through the
functions a report's taken path calls around its entries:

- `waitAttestation_keeps`: the wait for an attestation withdraws the starts owed at the task's place and role, forgets
  its occupant and makes it wait, so it is no live start;
- `moveOn_keeps`: the pass is recorded, the merge's gate read and the task either held for its attestation, ended, or
  entered at its next place;
- `returnInput_keeps`, `returnInputs_keeps`, `returnAttested_keeps`, `returnWork_keeps`: a fail returns the failed
  inputs, each entered at its last implementing place, or the task itself to the place it returns to;
- `settleRound_keeps`: the review round rejects (a return), approves (a move on) or tells.

Every change in between writes no occupant and starts nothing: its tasks are the input's or alike to them
(`StartAgentMove.Alike`: the same id, line, place and owner's retro, and where it runs, it runs as before), it owes
no task that was not owed, and every held start of a task it keeps held (`MemberWaitsAt` reads the task's state, wait,
place, line and owner's retro, `invalidAgentWait_alike`).

Each entry takes the copy's id contract (`move_entry_keeps`'s `h0` and `hpos`): the counter at or above 0 where the
entry starts, and each id it mints above 0. Each theorem here takes it of its own input and output (`0 ≤
st.s.lastEffect.toInt`, `PosPast st out`: each id `out` minted past `st` is above 0), and hands it to the entries
within: the ids minted before an entry keep the counter at or above 0 (`counter`, over `ProgressEntry.Grows`).
-/

namespace Workflow

open AwaitAgentRepeat StartAgent StartAgentStep
open Progress (IdsPositive)

set_option linter.unusedSimpArgs false

namespace StartAgentMove

/-! ## The copy's id contract, handed to the entries within -/

/-- The ids a change adds keep the ids before them positive. -/
theorem idsPositive_of_grows {a b : Stepping} (g : ProgressEntry.Grows a b) (h : IdsPositive b.effects) :
    IdsPositive a.effects := by
  obtain ⟨_, he, -⟩ := g
  intro f hf
  have hm : f.id ∈ b.effects.map (·.id) := by
    rw [he]
    exact List.mem_append_left _ (List.mem_map.2 ⟨f, hf, rfl⟩)
  obtain ⟨f', hf', heq⟩ := List.mem_map.1 hm
  simpa only [heq] using h f' hf'

/-- Ids minted above 0 keep the counter at or above 0: it is the input's, or an id minted. -/
theorem counter {a b : Stepping} (g : ProgressEntry.Grows a b) (h0 : 0 ≤ a.s.lastEffect.toInt)
    (h : IdsPositive b.effects) : 0 ≤ b.s.lastEffect.toInt := by
  obtain ⟨l, e, h1 | h1⟩ := g
  · rw [h1]
    exact h0
  · have hm : b.s.lastEffect ∈ b.effects.map (·.id) := by
      rw [e]
      exact List.mem_append_right _ h1
    obtain ⟨f, hf, hid⟩ := List.mem_map.1 hm
    have h2 := Int64.lt_iff_toInt_lt.1 (h f hf)
    rw [show f.id = b.s.lastEffect from hid, Int64.toInt_zero] at h2
    omega

/-! ## Changes that write none of what the invariant reads -/

/-- The state fields that decide live keys, their agents, and whether an occupant's row can stand. -/
def Fixed (X Y : State) : Prop :=
  Y.tasks = X.tasks ∧ Y.runningAgentsKnown = X.runningAgentsKnown ∧ Y.ownArchitect = X.ownArchitect ∧
    Y.runningAgents = X.runningAgents ∧ Y.owed = X.owed ∧ Y.agentWaiters = X.agentWaiters ∧
    Y.generation = X.generation ∧ Y.openRuns = X.openRuns ∧ Y.childrenWait.owner = X.childrenWait.owner

theorem Fixed.generation {X Y : State} (h : Fixed X Y) : Y.generation = X.generation :=
  h.2.2.2.2.2.2.1

theorem Fixed.openRuns {X Y : State} (h : Fixed X Y) : Y.openRuns = X.openRuns :=
  h.2.2.2.2.2.2.2.1

theorem Fixed.childrenOwner {X Y : State} (h : Fixed X Y) : Y.childrenWait.owner = X.childrenWait.owner :=
  h.2.2.2.2.2.2.2.2

theorem Fixed.refl (X : State) : Fixed X X := ⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl⟩

theorem Fixed.trans {X Y Z : State} (h1 : Fixed X Y) (h2 : Fixed Y Z) : Fixed X Z := by
  obtain ⟨ht, hk, ha, hr, ho, hq, hg, hrun, howner⟩ := h1
  obtain ⟨ht', hk', ha', hr', ho', hq', hg', hrun', howner'⟩ := h2
  exact ⟨ht'.trans ht, hk'.trans hk, ha'.trans ha, hr'.trans hr, ho'.trans ho, hq'.trans hq,
    hg'.trans hg, hrun'.trans hrun, howner'.trans howner⟩

theorem retroPlaces_frame {B S : State} (h : HeldRelease.RetroOpenOffStepPlaces B)
    (hRuns : ∀ r ∈ S.openRuns, r ∈ B.openRuns)
    (hTasks : ∀ t ∈ S.tasks, ∃ u ∈ B.tasks, u.id = t.id ∧ u.line = t.line) :
    HeldRelease.RetroOpenOffStepPlaces S := by
  intro r hr ho t ht hid
  obtain ⟨u, hu, hId, hLine⟩ := hTasks t ht
  have he := h r (hRuns r hr) ho u hu (hId.trans hid)
  exact (isStepPlace_congr hLine _).symm.trans he

theorem retroPlaces_set {B S : State} {i : Nat} {X : Task} (h : AgentInv B)
    (hi : i < B.tasks.length) (ht : S.tasks = B.tasks.set i X)
    (hId : X.id = (B.tasks.getD i default).id) (hLine : X.line = (B.tasks.getD i default).line)
    (hRuns : ∀ r ∈ S.openRuns, r ∈ B.openRuns) : HeldRelease.RetroOpenOffStepPlaces S := by
  refine retroPlaces_frame h.1.retroPlaces hRuns ?_
  intro t hm
  rw [ht] at hm
  rcases set_cases h.2.2 hi hm with rfl | ⟨he, _⟩
  · exact ⟨_, getD_mem_of_lt hi, hId.symm, hLine.symm⟩
  · exact ⟨t, he, rfl, rfl⟩

theorem child_entry_facts {s : State} {t : Task} (h : AgentInv s) (ht : t ∈ s.tasks)
    (hNotAwaiting : t.state ≠ TaskAwaitingChildren) :
    t.agentHeldByChildren = false ∧ (s.childrenWait.owner ≠ "" → s.childrenWait.owner ≠ t.id) := by
  obtain ⟨_, _, _, _, _, hFlag, hOwner⟩ := h.1.members
  exact ⟨Bool.eq_false_iff.2 (fun hf => hNotAwaiting (hFlag t ht hf)),
    fun hn he => hNotAwaiting (hOwner t ht hn he)⟩

theorem revivableAfterTaskWaitClear_congr {X Y : State} (ht : Y.tasks = X.tasks)
    (hg : Y.generation = X.generation) (ha : Y.ownArchitect = X.ownArchitect) (w : AgentWaiter) :
    HeldRelease.RevivableAfterTaskWaitClear Y w ↔ HeldRelease.RevivableAfterTaskWaitClear X w := by
  have hw (t : Task) :
      invalidAgentWait { Y with tasks := putTask Y.tasks (taskIndex Y.tasks w.task).1 { t with wait := "" } } w =
      invalidAgentWait { X with tasks := putTask X.tasks (taskIndex X.tasks w.task).1 { t with wait := "" } } w := by
    have he : putTask Y.tasks (taskIndex Y.tasks w.task).1 { t with wait := "" } =
        putTask X.tasks (taskIndex X.tasks w.task).1 { t with wait := "" } := by rw [ht]
    exact HandGroup.invalidAgentWait_congr
      (s := { Y with tasks := putTask Y.tasks (taskIndex Y.tasks w.task).1 { t with wait := "" } })
      (s' := { X with tasks := putTask X.tasks (taskIndex X.tasks w.task).1 { t with wait := "" } }) hg he ha w
  have hLookup : taskWithId Y w.task = taskWithId X w.task := by simp only [taskWithId, ht]
  constructor
  · rintro ⟨hGen, hEpisode, t, hFound, hWait, hValid⟩
    exact ⟨hGen.trans hg, hEpisode, t, hLookup ▸ hFound, hWait, (hw t).symm.trans hValid⟩
  · rintro ⟨hGen, hEpisode, t, hFound, hWait, hValid⟩
    exact ⟨hGen.trans hg.symm, hEpisode, t, hLookup.symm ▸ hFound, hWait, (hw t).trans hValid⟩

theorem memberClauses_sublist {X Y : State} (h : SnapshotMemberClauses X)
    (ht : Y.tasks = X.tasks) (hg : Y.generation = X.generation) (ha : Y.ownArchitect = X.ownArchitect)
    (hOwn : Y.childrenWait.owner = X.childrenWait.owner)
    (hAgents : ∀ a ∈ Y.runningAgents, a ∈ X.runningAgents)
    (hWaits : Y.agentWaiters.Sublist X.agentWaiters) (hOwed : ∀ o ∈ Y.owed, o ∈ X.owed) :
    SnapshotMemberClauses Y := by
  have hRead (id : String) : taskWithId Y id = taskWithId X id := by simp only [taskWithId, ht]
  have hValid (w : AgentWaiter) : invalidAgentWait Y w = invalidAgentWait X w :=
    HandGroup.invalidAgentWait_congr hg ht ha w
  have hRev := revivableAfterTaskWaitClear_congr ht hg ha
  obtain ⟨hm, ⟨hu, hc⟩, hUnique, hn, hOccupantWait, hChild, hOwner⟩ := h
  refine ⟨?_, ⟨?_, ?_⟩, hUnique.sublist hg hWaits, ?_, ?_, ?_, ?_⟩
  · intro a hA t hT hs
    exact hm a (hAgents a hA) t (by rwa [hRead] at hT) hs
  · intro w hw hv t hT hs o ho
    exact hu w (hWaits.subset hw) (by rwa [hValid] at hv) t (by rwa [hRead] at hT) hs o (hOwed o ho)
  · intro w hw hv o ho
    exact hc w (hWaits.subset hw) ((hRev w).1 hv) o (hOwed o ho)
  · simpa only [HeldRelease.NoGroupedTaskAgentWait, ht] using hn
  · intro a ha' t ht'
    exact hOccupantWait a (hAgents a ha') t (by rwa [hRead] at ht')
  · simpa only [HeldRelease.ChildrenHeldTaskAwaits, ht] using hChild
  · simpa only [HeldRelease.ChildrenWaitOwnerAwaits, ht, hOwn] using hOwner

theorem Fixed.keeps {X Y : State} (hf : Fixed X Y) (h : AgentInv X) : AgentInv Y := by
  obtain ⟨ht, hk, ha, hr, ho, hq, hg, hrun, howner⟩ := hf
  have hv : ∀ w, invalidAgentWait Y w = invalidAgentWait X w :=
    HandGroup.invalidAgentWait_congr hg ht ha
  have hl : ∀ t, LiveTask Y t ↔ LiveTask X t := by
    intro t
    simp only [LiveTask, MemberWaitsAt, ho, hq, hv]
  have hKey : ∀ t p, LiveKey Y t p ↔ LiveKey X t p := by
    intro t p
    simp only [LiveKey, MemberLive, hl, hrun, hg, ho]
  have hClaim : ∀ t p, claimOf Y t p = claimOf X t p := claimOf_frame ha
  have hRes : ∀ t p, ReservesAt Y t p ↔ ReservesAt X t p := by
    intro t p
    simp only [ReservesAt, hClaim]
  have hId : ∀ t step claim, startIdentity Y t step claim = startIdentity X t step claim := by
    intro t step claim
    simp only [startIdentity, hk, hr]
  unfold AgentInv RunningSnapshot OccupantsApart C5Frames.DistinctTasks at h ⊢
  simpa only [ht, hk, hr, hKey, hRes, hClaim, hId, LiveKeyId, RecordedRow, RowStands, OwnerRow, MergeRow,
    UnclaimedRetroRow, HeldRow, HeldRetroRow, PlaceZeroRow, StandingMemberRow, AcceptanceRow,
    OccupantStands, Stands, HeldStartsOwned, howner, hq, hv, ho, HeldRelease.MemberAgentsMatch,
    HeldRelease.MemberWaitsUnowed, HeldRelease.MemberWaitsUnowedOnClear, HeldRelease.CurrentOwnedKeysUnique,
    HeldRelease.NoGroupedTaskAgentWait, taskWithId, revivableAfterTaskWaitClear_congr ht hg ha,
    HeldRelease.OccupantTasksWaitEmpty, hg,
    HeldRelease.ChildrenHeldTaskAwaits, HeldRelease.ChildrenWaitOwnerAwaits, HeldRelease.RetroOpenOffStepPlaces, hrun] using h

theorem keep_find_filter {α : Type} (p keep : α → Bool) :
    ∀ l : List α, (∀ x, p x = true → keep x = true) → (l.filter keep).find? p = l.find? p
  | [], _ => rfl
  | x :: xs, h => by
    cases hx : keep x
    · have hp : p x = false := Bool.eq_false_iff.2 fun hp => by
        have hbad := h x hp
        rw [hx] at hbad
        exact absurd hbad (by decide)
      simp [List.filter_cons, hx, hp, keep_find_filter p keep xs h]
    · simp [List.filter_cons, hx, List.find?_cons, keep_find_filter p keep xs h]

/-- Removing occupants of non-live places keeps the identities and reservations of the live starts. -/
theorem filterOccupants_keeps {s : State} (h : AgentInv s) (keep : AgentOccupant → Bool)
    (keepsLive : ∀ t ∈ s.tasks, ∀ p, LiveKey s t p → ReservesAt s t p →
      ∀ x : AgentOccupant, x.task = t.id → x.place = p → keep x = true) :
    AgentInv { s with runningAgents := s.runningAgents.filter keep } := by
  let s' := { s with runningAgents := s.runningAgents.filter keep }
  change AgentInv s'
  have hv : ∀ w, invalidAgentWait s' w = invalidAgentWait s w :=
    HandGroup.invalidAgentWait_congr rfl rfl rfl
  have hl : ∀ t, LiveTask s' t ↔ LiveTask s t := by
    intro t
    unfold LiveTask MemberWaitsAt
    simp only [show s'.agentWaiters = s.agentWaiters from rfl, show s'.owed = s.owed from rfl, hv]
  have hlk : ∀ t p, LiveKey s' t p ↔ LiveKey s t p := by
    intro t p
    unfold LiveKey MemberLive
    rw [hl t]
  have hli : ∀ id p, LiveKeyId s' id p → LiveKeyId s id p :=
    fun _ _ ⟨t, ht, hid, hLive, hRes⟩ => ⟨t, ht, hid, (hlk t _).1 hLive, hRes⟩
  have hOwned : HeldStartsOwned s' := RunningSnapshot.owned (s := s) h.1
  have hMember := memberClauses_sublist (X := s) (Y := s') h.1.members rfl rfl rfl rfl
    (fun a ha => (List.mem_filter.1 ha).1) (List.Sublist.refl _) (fun _ ho => ho)
  refine ⟨RunningSnapshot.of_parts h.1.1 (h.1.2.1.sublist List.filter_sublist) ?_ ?_ ?_ hOwned
    hMember h.1.retroPlaces, ?_, h.2.2⟩
  · intro t ht p hLive hRes
    have hOld := (hlk t p).1 hLive
    obtain ⟨a, ha, htask, hat, hc, ho⟩ := h.1.2.2.1 t ht p hOld hRes
    have hkeep := keepsLive t ht p hOld hRes
    refine ⟨a, List.mem_filter.2 ⟨ha, hkeep a htask hat⟩, htask, hat, hc, ?_⟩
    have hAgent : startIdentity s' (memberView t p) (stepAt t p).1 (claimOf s' t p) =
        startIdentity s (memberView t p) (stepAt t p).1 (claimOf s t p) := by
      unfold startIdentity
      rw [show s'.runningAgentsKnown = s.runningAgentsKnown from rfl,
        claimOf_frame (show s'.ownArchitect = s.ownArchitect from rfl)]
      rw [show s'.runningAgents = s.runningAgents.filter keep from rfl, keep_find_filter _ keep _]
      intro x hx
      simp only [Bool.and_eq_true, beq_iff_eq, memberView] at hx
      exact hkeep x hx.1.1 hx.1.2
    rwa [hAgent]
  · intro a ha
    obtain ⟨hc, t, ht, hid, hUnheld, hrow⟩ := RunningSnapshot.rows h.1 a (List.mem_filter.1 ha).1
    refine ⟨hc, t, ht, hid, hUnheld, ?_⟩
    rcases hrow with ⟨hlive, hRes⟩ | hrow
    · exact Or.inl ⟨(hlk t _).2 hlive, hRes⟩
    · exact Or.inr hrow
  · intro a ha
    obtain ⟨t, ht, hid, hs⟩ := RunningSnapshot.stands h.1 a (List.mem_filter.1 ha).1
    refine ⟨t, ht, hid, ?_⟩
    simpa only [show s'.agentWaiters = s.agentWaiters from rfl, hv] using hs
  · intro a ha b hb hab hca hcb hla hlb
    exact h.2.1 a (List.mem_filter.1 ha).1 b (List.mem_filter.1 hb).1 hab hca hcb (hli _ _ hla) (hli _ _ hlb)

theorem fixed_emit (st : Stepping) (e : Effect) : Fixed st.s (emit st e).2.s :=
  ⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl⟩

theorem keeps_emit {st : Stepping} (e : Effect) (h : AgentInv st.s) : AgentInv (emit st e).2.s :=
  (fixed_emit st e).keeps h

theorem fixed_tellEnded (st : Stepping) (n : Notice) : Fixed st.s (tellEnded st n).s := by
  unfold tellEnded
  split
  · exact fixed_emit _ _
  · exact Fixed.refl _

theorem fixed_tellInputHead (st : Stepping) (input source verdict head : String) :
    Fixed st.s (tellInputHead st input source verdict head).s := by
  obtain ⟨⟨told, L, h⟩, -⟩ := tellInputHead_state st input source verdict head
  rw [h]
  exact ⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl⟩

/-- A withdrawal of owed tasks is calm: it keeps the tasks, the occupants, the agents known and the architect, and owes
no task that was not owed. -/
theorem mootOwed_calm (st : Stepping) (m : Owed → Bool) (by_ : Core.Withdrawal) : Calm st.s (mootOwed st m by_).s := by
  rw [mootOwed_eq]
  exact calm_of_tasks rfl rfl rfl rfl (fun _ ho => (List.mem_filter.1 ho).1) (waits_of_eq rfl rfl rfl rfl)

/-- A task's leaving of its place (`leftFrom`) is calm. -/
theorem leftFrom_calm (st : Stepping) (t : Task) (d : Int64) : Calm st.s (leftFrom st t d).s := by
  unfold leftFrom
  split
  · exact mootOwed_calm _ _ _
  · exact calm_of_tasks rfl rfl rfl rfl (fun _ ho => ho) (waits_of_eq rfl rfl rfl rfl)

/-- Removing another task's owes or runs does not change this occupant's recorded row. -/
theorem recordedRow_withdrawOther {X Y : State} {a : AgentOccupant}
    (hTasks : Y.tasks = X.tasks) (howner : Y.childrenWait.owner = X.childrenWait.owner)
    (hgen : Y.generation = X.generation) (hqueue : Y.agentWaiters = X.agentWaiters)
    (hvalid : ∀ w, invalidAgentWait Y w = invalidAgentWait X w)
    (hOwes : ∀ o : Owed, o.task = a.task → (o ∈ Y.owed ↔ o ∈ X.owed))
    (hRuns : ∀ r : OpenRun, r.task = a.task → (r ∈ Y.openRuns ↔ r ∈ X.openRuns))
    (hr : RecordedRow X a) : RecordedRow Y a := by
  obtain ⟨hc, t, ht, hid, hUnheld, hrow⟩ := hr
  have hOwe (p : Int64) (P : Owed → Prop) :
      (∃ o ∈ Y.owed, o.task = t.id ∧ o.place = p ∧ P o) ↔
        ∃ o ∈ X.owed, o.task = t.id ∧ o.place = p ∧ P o := by
    constructor <;> rintro ⟨o, hm, ho, hp, hP⟩
    · exact ⟨o, (hOwes o (ho.trans hid)).1 hm, ho, hp, hP⟩
    · exact ⟨o, (hOwes o (ho.trans hid)).2 hm, ho, hp, hP⟩
  have hRun (p : Int64) :
      (∃ r ∈ Y.openRuns, r.task = t.id ∧ r.generation = Y.generation ∧ r.place = p) ↔
        ∃ r ∈ X.openRuns, r.task = t.id ∧ r.generation = X.generation ∧ r.place = p := by
    rw [hgen]
    constructor <;> rintro ⟨r, hm, ho, hg, hp⟩
    · exact ⟨r, (hRuns r (ho.trans hid)).1 hm, ho, hg, hp⟩
    · exact ⟨r, (hRuns r (ho.trans hid)).2 hm, ho, hg, hp⟩
  have hHead := hOwe t.«at» (fun o => o.role = (stepAt t t.«at»).1.role)
  have hLive : LiveTask Y t ↔ LiveTask X t := by
    simp only [LiveTask, MemberWaitsAt, hHead, hqueue, hvalid]
  have hKey : LiveKey Y t a.place ↔ LiveKey X t a.place := by
    have he := hOwe a.place (fun _ => True)
    simp only [and_true] at he
    simp only [LiveKey, MemberLive, hLive, hRun, he]
  refine ⟨hc, t, by rw [hTasks]; exact ht, hid, by rw [howner]; exact hUnheld, ?_⟩
  simpa only [hKey, AcceptanceRow, hHead, StandingMemberRow, OwnerRow, MergeRow, UnclaimedRetroRow, HeldRow,
    RowStands, howner, hqueue, hvalid] using hrow

/-- Withdrawing owes of the task being moved keeps the snapshot outside that task. -/
theorem mootOwed_snapshotCalmBut (st : Stepping) (m : Owed → Bool) (by_ : Core.Withdrawal) (id : String)
    (hLocal : ∀ o, m o = true → o.task = id) : SnapshotCalmBut st.s (mootOwed st m by_).s [id] := by
  rw [mootOwed_eq]
  refine snapshotCalmBut_of_tasks rfl rfl rfl rfl (fun _ ho => (List.mem_filter.1 ho).1)
    (waits_of_eq rfl rfl rfl rfl) rfl (fun _ h => h) ?_ (fun _ _ _ h => h) (fun h => h)
  intro a _ ha hR
  refine recordedRow_withdrawOther rfl rfl rfl rfl (fun _ => rfl) ?_ (fun _ _ => Iff.rfl) hR
  intro o ho
  constructor
  · exact fun hm => (List.mem_filter.1 hm).1
  · intro hm
    refine List.mem_filter.2 ⟨hm, ?_⟩
    cases he : m o
    · rfl
    · exact (ha (List.mem_singleton.2 (ho.symm.trans (hLocal o he)))).elim

theorem mootOwed_keeps_but (st : Stepping) (m : Owed → Bool) (why : Core.Withdrawal) (id : String)
    (hLocal : ∀ o, m o = true → o.task = id) (h : AgentInvBut st.s id) :
    AgentInvBut (mootOwed st m why).s id := by
  refine calm_keeps_but' (mootOwed_snapshotCalmBut st m why id hLocal) h ?_ ?_
  · rw [mootOwed_eq]
    exact memberClauses_sublist h.1.2.2.2.2.2.2 rfl rfl rfl rfl (fun _ hm => hm)
      (List.Sublist.refl _) (fun _ hm => (List.mem_filter.1 hm).1)
  · rw [mootOwed_eq]
    exact h.1.2.2.2.2.2.1.2

theorem leftFrom_keeps_but (st : Stepping) (t : Task) (d : Int64) (h : AgentInvBut st.s t.id) :
    AgentInvBut (leftFrom st t d).s t.id := by
  unfold leftFrom
  split
  · refine mootOwed_keeps_but _ _ _ _ ?_ h
    intro o ho
    simp only [Bool.and_eq_true, beq_iff_eq] at ho
    exact ho.1
  · exact h

private theorem leftFrom_childrenOwner (st : Stepping) (t : Task) (d : Int64) :
    (leftFrom st t d).s.childrenWait.owner = st.s.childrenWait.owner := by
  unfold leftFrom
  split
  · rw [mootOwed_eq] <;> rfl
  · rfl

theorem keeps_refuse (st : Stepping) (status : Int64) (code words : String) (h : AgentInv st.s) :
    AgentInv (refuse st status code words).1 :=
  (show Fixed st.s (refuse st status code words).1 from ⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl⟩).keeps h

theorem keeps_refuseSpent (st : Stepping) (r : Report) (code words : String) (h : AgentInv st.s) :
    AgentInv (refuseSpent st r code words).1 :=
  (show Fixed st.s (refuseSpent st r code words).1 from ⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl⟩).keeps h

/-- A change that keeps the tasks and every held start held, and owes more only tasks that wait for nothing and hold
no start in the agent queue at their place (each already a live start where it runs), is calm. -/
theorem calm_of_owe {X Y : State} (ht : Y.tasks = X.tasks) (hk : Y.runningAgentsKnown = X.runningAgentsKnown)
    (ha : Y.ownArchitect = X.ownArchitect) (hr : Y.runningAgents = X.runningAgents)
    (hw : ∀ u ∈ X.tasks, MemberWaitsAt X u → MemberWaitsAt Y u)
    (ho : ∀ o ∈ Y.owed, o ∈ X.owed ∨ ∀ u ∈ X.tasks, u.id = o.task → u.wait = "" ∧ ¬ MemberWaitsAt X u) : Calm X Y := by
  refine ⟨hk, ha, hr, by rw [ht], fun u hu hl _ => ⟨u, by rw [← ht]; exact hu, rfl, rfl, rfl, rfl, ?_⟩⟩
  obtain ⟨h1, h2, hg, h3⟩ := hl
  refine ⟨h1, h2, hg, ?_⟩
  rcases h3 with ⟨h3, h4⟩ | ⟨o, hoY, h4⟩
  · exact Or.inl ⟨h3, fun hX => h4 (hw u (by rw [← ht]; exact hu) hX)⟩
  · rcases ho o hoY with hoX | hfree
    · exact Or.inr ⟨o, hoX, h4⟩
    · exact Or.inl (hfree u (by rw [← ht]; exact hu) h4.1.symm)

theorem taskWithId_mem {s : State} {id : String} {t : Task} (h : t ∈ (taskWithId s id).toList) :
    t ∈ s.tasks ∧ t.id = id := by
  rw [taskWithId_eq] at h
  split at h
  · rename_i hf
    simp only [Option.toList_some, List.mem_singleton] at h
    subst t
    exact (C5Frames.taskIndex_found hf).2
  · simp at h

/-- Restore the masked task when its member waits cannot stand and cannot conflict with a retained owe. -/
theorem memberClauses_restoreInactiveTask {s : State} {x : String}
    (h : SnapshotMemberClauses (snapshotWithout s [x]))
    (hPlaces : ∀ t ∈ s.tasks, t.id = x → ∀ p, memberStanding t p = false)
    (hDormant : ∀ w ∈ s.agentWaiters, w.task = x → HeldRelease.RevivableAfterTaskWaitClear s w →
      ∀ o ∈ s.owed, o.task = x → o.place ≠ w.place)
    (hTask : ∀ t ∈ s.tasks, t.id = x →
      (t.wait = WaitAgent → grouped t = false) ∧
      ((∃ a ∈ s.runningAgents, a.task = x) → t.wait = "") ∧
      (t.agentHeldByChildren = true → t.state = TaskAwaitingChildren) ∧
      (s.childrenWait.owner ≠ "" → s.childrenWait.owner = x → t.state = TaskAwaitingChildren)) :
    SnapshotMemberClauses s := by
  let out := snapshotWithout s [x]
  have stay (id : String) (he : id ≠ x) : id ∉ [x] := fun hm => he (List.mem_singleton.1 hm)
  have noMember {t : Task} {id : String} (ht : t ∈ (taskWithId s id).toList) (he : id = x) (p : Int64) :
      memberStanding t p = false := by
    obtain ⟨hm, hid⟩ := taskWithId_mem ht
    exact hPlaces t hm (hid.trans he) p
  have hA {a : AgentOccupant} (ha : a ∈ s.runningAgents) (he : a.task ≠ x) : a ∈ out.runningAgents :=
    List.mem_filter.2 ⟨ha, by simp [he]⟩
  have hT {t : Task} (ht : t ∈ s.tasks) (he : t.id ≠ x) : t ∈ out.tasks :=
    List.mem_filter.2 ⟨ht, by simp [he]⟩
  obtain ⟨ha, ⟨hu, hc⟩, hUnique, hn, hWait, hChild, hOwner⟩ := h
  refine ⟨?_, ⟨?_, ?_⟩, hUnique, ?_, ?_, ?_, ?_⟩
  · intro a hm t ht hs
    by_cases he : a.task = x
    · exact (Bool.false_ne_true ((noMember ht he a.place).symm.trans hs)).elim
    · exact ha a (hA hm he) t (by rwa [snapshotWithout_lookup s [x] (stay _ he)]) hs
  · intro w hm hv t ht hs o ho hid hp
    by_cases he : w.task = x
    · exact Bool.false_ne_true ((noMember ht he w.place).symm.trans hs)
    · exact hu w hm ((snapshotWithout_valid s [x] w (stay _ he)).trans hv) t
        (by rwa [snapshotWithout_lookup s [x] (stay _ he)]) hs o ho hid hp
  · intro w hm hr o ho hid hp
    by_cases he : w.task = x
    · exact hDormant w hm he hr o ho (hid.trans he) hp
    · exact hc w hm ((snapshotWithout_revivable s [x] w (stay _ he)).2 hr) o ho hid hp
  · intro t ht hw
    by_cases he : t.id = x
    · exact (hTask t ht he).1 hw
    · exact hn t (hT ht he) hw
  · intro a hm t ht
    by_cases he : a.task = x
    · obtain ⟨hmT, hid⟩ := taskWithId_mem ht
      exact (hTask t hmT (hid.trans he)).2.1 ⟨a, hm, he⟩
    · exact hWait a (hA hm he) t (by rwa [snapshotWithout_lookup s [x] (stay _ he)])
  · intro t ht hFlag
    by_cases he : t.id = x
    · exact (hTask t ht he).2.2.1 hFlag
    · exact hChild t (hT ht he) hFlag
  · intro t ht hNonempty hid
    by_cases he : t.id = x
    · exact (hTask t ht he).2.2.2 hNonempty (hid.trans he)
    · exact hOwner t (hT ht he) hNonempty hid

/-- Closing runs or owed starts never creates a live key. An unreported member can still have a standing row. -/
theorem withdrawStarts_keeps (s : State) (left : List Owed) (runs : List OpenRun) (last : Core.EffectID)
    (h : AgentInv s) (hLeft : ∀ o ∈ left, o ∈ s.owed) (hRuns : ∀ r ∈ runs, r ∈ s.openRuns) :
    AgentInv { s with owed := left, openRuns := runs, lastEffect := last } := by
  let out := { s with owed := left, openRuns := runs, lastEffect := last }
  change AgentInv out
  have hBack (u : Task) (p : Int64) : LiveKey out u p → LiveKey s u p := by
    rintro (⟨hp, hs, hc, hg, hw | ⟨o, ho, hid, hat, hr⟩⟩ |
      ⟨hp, hs, ht, ⟨r, hr, hTask, hGen, hPlace⟩ | ⟨o, ho, hid, hat⟩⟩)
    · exact Or.inl ⟨hp, hs, hc, hg, Or.inl hw⟩
    · exact Or.inl ⟨hp, hs, hc, hg, Or.inr ⟨o, hLeft o ho, hid, hat, hr⟩⟩
    · exact Or.inr ⟨hp, hs, ht, Or.inl ⟨r, hRuns r hr, hTask, hGen, hPlace⟩⟩
    · exact Or.inr ⟨hp, hs, ht, Or.inr ⟨o, hLeft o ho, hid, hat⟩⟩
  have hBackId {id : String} {p : Int64} : LiveKeyId out id p → LiveKeyId s id p := by
    rintro ⟨u, hu, huid, hl, hr⟩
    exact ⟨u, hu, huid, hBack u p hl, hr⟩
  have hRetro : HeldRelease.RetroOpenOffStepPlaces out :=
    fun r hr hOpen t ht he => h.1.retroPlaces r (hRuns r hr) hOpen t ht he
  refine ⟨RunningSnapshot.of_parts h.1.1 h.1.2.1 ?_ ?_ h.1.stands h.1.owned
    (memberClauses_sublist h.1.members rfl rfl rfl rfl (fun _ ha => ha) (List.Sublist.refl _) hLeft)
    hRetro, ?_, h.2.2⟩
  · exact fun u hu p hl hr => h.1.2.2.1 u hu p (hBack u p hl) hr
  · intro a ha
    obtain ⟨haHeld, t, ht, hid, hOwner, hRow⟩ := h.1.rows a ha
    refine ⟨haHeld, t, ht, hid, hOwner, ?_⟩
    rcases hRow with ⟨hLive, hRes⟩ | hRow
    · rcases hLive with ⟨hHead, hL⟩ | ⟨hTail, hStanding, hReport, _⟩
      · obtain ⟨u, hu, huId, huStanding⟩ := h.1.stands a ha
        have huEq : u = t := C5Frames.eq_of_ids_nodup h.2.2 hu ht (huId.trans hid.symm)
        subst u
        rcases huStanding with hHeld | hChild | ⟨hWait, hNone⟩
        · exact ((by decide : TaskHeldForChildren ≠ TaskRunning) (hHeld.symm.trans hL.1)).elim
        · exact (Bool.false_ne_true (hL.2.1.symm.trans hChild)).elim
        refine Or.inl ⟨Or.inl ⟨hHead, hL.1, hL.2.1, hL.2.2.1, Or.inl ⟨hWait, ?_⟩⟩, hRes⟩
        rintro ⟨w, hw, hTask, hPlace, hValid⟩
        exact hNone ⟨w, hw, hTask, hPlace.trans hHead.symm, hValid⟩
      · obtain ⟨hState, hWait, hGroup, hMem⟩ := memberStanding_parts hStanding
        rcases hState with hRunning | hHeld
        · refine Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inl
            ⟨⟨Or.inl hRunning, hWait, hOwner⟩, hRunning, hTail, List.contains_iff_mem.2 hMem, hGroup,
              hReport, ?_⟩)))))))
          obtain ⟨u, hu, huId, huStanding⟩ := h.1.stands a ha
          have huEq : u = t := C5Frames.eq_of_ids_nodup h.2.2 hu ht (huId.trans hid.symm)
          subst u
          rcases huStanding with he | he | ⟨_, hNoWait⟩
          · exact ((by decide : TaskRunning ≠ TaskHeldForChildren) (hRunning.symm.trans he)).elim
          · have hMembers := h.1.members
            exact ((by decide : TaskRunning ≠ TaskAwaitingChildren)
              (hRunning.symm.trans (hMembers.2.2.2.2.2.1 t ht he))).elim
          · exact hNoWait
        · exact Or.inr (Or.inr (Or.inr (Or.inr (Or.inl
            ⟨⟨Or.inr (Or.inl hHeld), hWait, hOwner⟩, hHeld, Or.inr (List.contains_iff_mem.2 hMem)⟩))))
    · exact Or.inr hRow
  · exact fun a ha b hb hne hca hcb hla hlb => h.2.1 a ha b hb hne hca hcb (hBackId hla) (hBackId hlb)

theorem withdrawOwes_keeps (s : State) (left : List Owed) (last : Core.EffectID) (h : AgentInv s)
    (hLeft : ∀ o ∈ left, o ∈ s.owed) :
    AgentInv { s with owed := left, lastEffect := last } :=
  withdrawStarts_keeps s left s.openRuns last h hLeft (fun _ hr => hr)

theorem memberClauses_append_owe (s : State) (row : Owed) (last : Core.EffectID) (h : RunningSnapshot s)
    (hFree : ∀ t ∈ s.tasks, t.id = row.task → t.wait = "")
    (hNoWait : ∀ w ∈ s.agentWaiters, w.task = row.task → w.place = row.place →
      ∀ t ∈ (taskWithId s w.task).toList, memberStanding t w.place = true → invalidAgentWait s w ≠ "") :
    let out := { s with owed := s.owed ++ [row], lastEffect := last }
    SnapshotMemberClauses out := by
  let out := { s with owed := s.owed ++ [row], lastEffect := last }
  obtain ⟨ha, ⟨hu, ho⟩, hUnique, hn, hWait, hChild, hOwner⟩ := h.members
  refine ⟨ha, ⟨?_, ?_⟩, hUnique, hn, hWait, hChild, hOwner⟩
  · intro w hw hv t ht hs o he hTask hPlace
    change o ∈ s.owed ++ [row] at he
    rw [List.mem_append, List.mem_singleton] at he
    rcases he with he | rfl
    · exact hu w hw hv t ht hs o he hTask hPlace
    · exact hNoWait w hw hTask.symm hPlace.symm t ht hs hv
  · intro w hw hv o he hTask hPlace
    change o ∈ s.owed ++ [row] at he
    rw [List.mem_append, List.mem_singleton] at he
    rcases he with he | rfl
    · exact ho w hw hv o he hTask hPlace
    · obtain ⟨_, _, t, ht, hNonempty, _⟩ := hv
      obtain ⟨hm, hid⟩ := taskWithId_mem ht
      exact hNonempty (hFree t hm (hid.trans hTask.symm))

/-- Owing a free task at its own place keeps its live keys. In particular, this cannot create a sibling key. -/
theorem keeps_owe_free {st : Stepping} {k : EffectKind} {o : Owe} (h : AgentInv st.s)
    (hw : ∀ u ∈ st.s.tasks, u.id = o.task → u.«at» = o.place ∧ u.wait = "" ∧ ¬ MemberWaitsAt st.s u) :
    AgentInv (owe st k o).s := by
  rw [owe_eq]
  let s := st.s
  let row : Owed := {
    effect := s.lastEffect + 1, claim := o.claim, task := o.task, place := o.place, role := o.role, entry := o.entry }
  let out := { s with owed := s.owed ++ [row], lastEffect := s.lastEffect + 1 + 1 }
  change AgentInv out
  have hm : ∀ v ∈ s.owed, v ∈ out.owed := fun v hv => List.mem_append_left [row] hv
  have hLive (u : Task) (hu : u ∈ s.tasks) : LiveTask out u ↔ LiveTask s u := by
    unfold LiveTask
    constructor
    · rintro ⟨hs, hchild, hGroup, h0⟩
      refine ⟨hs, hchild, hGroup, ?_⟩
      rcases h0 with hw | ⟨v, hv, hId, hp, hRole⟩
      · exact Or.inl hw
      · change v ∈ s.owed ++ [row] at hv
        rw [List.mem_append, List.mem_singleton] at hv
        rcases hv with hOld | rfl
        · exact Or.inr ⟨v, hOld, hId, hp, hRole⟩
        · exact Or.inl (hw u hu hId.symm).2
    · rintro ⟨hs, hchild, hGroup, h0⟩
      refine ⟨hs, hchild, hGroup, ?_⟩
      rcases h0 with hw | ⟨v, hv, hId, hp, hRole⟩
      · exact Or.inl hw
      · exact Or.inr ⟨v, hm v hv, hId, hp, hRole⟩
  have hMember (u : Task) (hu : u ∈ s.tasks) (p : Int64) : MemberLive out u p ↔ MemberLive s u p := by
    unfold MemberLive
    constructor
    · rintro ⟨hne, hs, ht, hr | ⟨v, hv, hId, hp⟩⟩
      · exact ⟨hne, hs, ht, Or.inl hr⟩
      · change v ∈ s.owed ++ [row] at hv
        rw [List.mem_append, List.mem_singleton] at hv
        rcases hv with hOld | rfl
        · exact ⟨hne, hs, ht, Or.inr ⟨v, hOld, hId, hp⟩⟩
        · exact (hne (hp.symm.trans (hw u hu hId.symm).1.symm)).elim
    · rintro ⟨hne, hs, ht, hr | ⟨v, hv, hId, hp⟩⟩
      · exact ⟨hne, hs, ht, Or.inl hr⟩
      · exact ⟨hne, hs, ht, Or.inr ⟨v, hm v hv, hId, hp⟩⟩
  have hClauses := memberClauses_append_owe s row out.lastEffect h.1
    (fun u hu hid => (hw u hu hid).2.1) (by
      intro w hw' ht hp u hu _ hv
      obtain ⟨hm, hid⟩ := taskWithId_mem hu
      obtain ⟨hAt, _, hn⟩ := hw u hm (hid.trans ht)
      exact hn ⟨w, hw', hid.symm, hp.trans hAt.symm, hv⟩)
  refine calm_keeps ⟨?_, ?_, ?_, fun _ _ _ hz => hz, fun hz => hz⟩ h hClauses h.1.retroPlaces
  · exact ⟨rfl, rfl, rfl, rfl, fun u hu _ hl _ => ⟨u, hu, rfl, rfl, rfl, rfl, (hLive u hu).1 hl⟩⟩
  · exact fun u hu _ p hl _ => ⟨u, hu, rfl, rfl, rfl, (hMember u hu p).1 hl⟩
  · rintro a _ _ ⟨hc, u, hu, hid, howner, hrow⟩
    have hk : LiveKey out u a.place ↔ LiveKey s u a.place := by
      simp only [LiveKey, hLive u hu, hMember u hu]
    refine ⟨hc, u, hu, hid, howner, ?_⟩
    rw [hk]
    rcases hrow with hl | ho | hmerge | hretro | hheld | hchild | hzero | hmember | haccept
    all_goals repeat' (first | assumption | exact Or.inl (by assumption) | apply Or.inr)

/-- The task `id` that `runsFreeAt` finds is the only one of its id; it waits for nothing and holds no valid start in
the agent queue at its place. -/
theorem runsFree_wait {s : State} {id : String} {place : Int64} (hd : (s.tasks.map (·.id)).Nodup)
    (h : runsFreeAt s id place = true) :
    ∀ u ∈ s.tasks, u.id = id → u.«at» = place ∧ u.wait = "" ∧ ¬ MemberWaitsAt s u := by
  intro u hu hut
  unfold runsFreeAt at h
  simp only [Bool.and_eq_true, beq_iff_eq] at h
  obtain ⟨⟨⟨⟨hf, -⟩, hw⟩, hat⟩, hq⟩ := h
  obtain ⟨hlt, -, hid⟩ := C5Frames.taskIndex_found hf
  have hu' := same_task hd hlt hu (hut.trans hid.symm)
  rw [← hu'] at hw hat
  refine ⟨hat, hw, ?_⟩
  rintro ⟨w, hwm, h1, h2, h3⟩
  rw [Bool.not_eq_true', List.any_eq_false] at hq
  exact hq w hwm (by simp only [Bool.and_eq_true, beq_iff_eq]; exact ⟨⟨h1.trans hut, h2.trans hat⟩, h3⟩)

/-! ## Tasks alike -/

/-- `v` keeps `u`'s place and identity, and when it runs it keeps the fields that say whether its start is live. -/
def Alike (u v : Task) : Prop :=
  v.id = u.id ∧ v.line = u.line ∧ v.«at» = u.«at» ∧ v.ownersRetro = u.ownersRetro ∧
    (v.state = TaskRunning → v.state = u.state ∧ v.agentHeldByChildren = u.agentHeldByChildren ∧
      v.wait = u.wait ∧ v.groupTaken = u.groupTaken)

theorem Alike.refl (u : Task) : Alike u u := ⟨rfl, rfl, rfl, rfl, fun _ => ⟨rfl, rfl, rfl, rfl⟩⟩

theorem Alike.trans {u v w : Task} (h1 : Alike u v) (h2 : Alike v w) : Alike u w := by
  obtain ⟨i1, l1, a1, o1, r1⟩ := h1
  obtain ⟨i2, l2, a2, o2, r2⟩ := h2
  refine ⟨i2.trans i1, l2.trans l1, a2.trans a1, o2.trans o1, fun hw => ?_⟩
  obtain ⟨s2, c2, w2, g2⟩ := r2 hw
  obtain ⟨s1, c1, w1, g1⟩ := r1 (by rw [← s2]; exact hw)
  exact ⟨s2.trans s1, c2.trans c1, w2.trans w1, g2.trans g1⟩

/-- `v` is `u` in every field the invariant reads. -/
def Like (u v : Task) : Prop :=
  v.id = u.id ∧ v.line = u.line ∧ v.«at» = u.«at» ∧ v.ownersRetro = u.ownersRetro ∧ v.state = u.state ∧
    v.agentHeldByChildren = u.agentHeldByChildren ∧ v.wait = u.wait ∧ v.groupTaken = u.groupTaken

theorem Like.alike {u v : Task} (h : Like u v) : Alike u v :=
  ⟨h.1, h.2.1, h.2.2.1, h.2.2.2.1, fun _ =>
    ⟨h.2.2.2.2.1, h.2.2.2.2.2.1, h.2.2.2.2.2.2.1, h.2.2.2.2.2.2.2⟩⟩

theorem done_ne_running : TaskDone ≠ TaskRunning := by unfold TaskDone TaskRunning; decide

theorem passed_ne_running : TaskPassed ≠ TaskRunning := by unfold TaskPassed TaskRunning; decide

theorem doneState_ne_running (s : State) (t : Task) : doneState s t ≠ TaskRunning := by
  unfold doneState
  split
  · exact passed_ne_running
  · exact done_ne_running

theorem doneOrSame_alike {x y : Task} (h : SettleFrame.DoneOrSame x y) : Alike x y := by
  rcases h with rfl | ⟨-, rfl⟩
  · exact Alike.refl _
  · exact ⟨rfl, rfl, rfl, rfl, fun h => absurd h done_ne_running⟩

/-- Every task of `Y` is alike to `X`'s at its index. -/
def AlikeAll (X Y : List Task) : Prop := Y.length = X.length ∧ ∀ i, Alike (X.getD i default) (Y.getD i default)

/-- Every task of `Y` keeps the id of `X`'s at its index, and is alike to it but at index `k`. -/
def AlikeAt (X Y : List Task) (k : Nat) : Prop :=
  Y.length = X.length ∧ (∀ i, (Y.getD i default).id = (X.getD i default).id) ∧
    ∀ i, i ≠ k → Alike (X.getD i default) (Y.getD i default)

theorem AlikeAll.refl (X : List Task) : AlikeAll X X := ⟨rfl, fun _ => Alike.refl _⟩

theorem AlikeAll.trans {X Y Z : List Task} (h1 : AlikeAll X Y) (h2 : AlikeAll Y Z) : AlikeAll X Z :=
  ⟨h2.1.trans h1.1, fun i => (h1.2 i).trans (h2.2 i)⟩

theorem AlikeAll.at {X Y : List Task} (h : AlikeAll X Y) (k : Nat) : AlikeAt X Y k :=
  ⟨h.1, fun i => (h.2 i).1, fun i _ => h.2 i⟩

theorem AlikeAt.trans {X Y Z : List Task} {k : Nat} (h1 : AlikeAt X Y k) (h2 : AlikeAt Y Z k) : AlikeAt X Z k :=
  ⟨h2.1.trans h1.1, fun i => (h2.2.1 i).trans (h1.2.1 i), fun i hi => (h1.2.2 i hi).trans (h2.2.2 i hi)⟩

theorem alikeAll_set (l : List Task) (i : Nat) {x : Task} (hx : Alike (l.getD i default) x) :
    AlikeAll l (l.set i x) := by
  refine ⟨by simp, fun j => ?_⟩
  by_cases hj : j = i
  · subst hj
    by_cases hl : j < l.length
    · rw [getD_set_self_proof hl]
      exact hx
    · rw [List.set_eq_of_length_le (by omega)]
      exact Alike.refl _
  · rw [getD_set_ne_proof hj]
    exact Alike.refl _

theorem alikeAt_set (l : List Task) (i : Nat) {x : Task} (hx : x.id = (l.getD i default).id) :
    AlikeAt l (l.set i x) i := by
  refine ⟨by simp, fun j => ?_, fun j hj => ?_⟩
  · by_cases hj : j = i
    · subst hj
      by_cases hl : j < l.length
      · rw [getD_set_self_proof hl]
        exact hx
      · rw [List.set_eq_of_length_le (by omega)]
    · rw [getD_set_ne_proof hj]
  · rw [getD_set_ne_proof hj]
    exact Alike.refl _

theorem alikeAll_whole {a b : Stepping} (h : SettleFrame.Whole a b) : AlikeAll a.s.tasks b.s.tasks :=
  ⟨h.1.length, fun i => doneOrSame_alike (h.2 i)⟩

/-! ## Calm changes, but for some tasks -/

theorem reserves_of {X Y : State} (ha : Y.ownArchitect = X.ownArchitect) {u u0 : Task} (i0 : u0.id = u.id)
    (l0 : u0.line = u.line) (a0 : u0.«at» = u.«at») (o0 : u0.ownersRetro = u.ownersRetro) :
    Reserves Y u ↔ Reserves X u0 := by
  have hs : stepAt u0 u0.«at» = stepAt u u.«at» := by unfold stepAt; rw [l0, a0]
  have hc : claimOf X u0 u0.«at» = claimOf Y u u.«at» := by unfold claimOf; rw [hs, o0, ha]
  unfold Reserves
  rw [hs, hc, i0]

theorem agentOf_of {X Y : State} (hk : Y.runningAgentsKnown = X.runningAgentsKnown)
    (ha : Y.ownArchitect = X.ownArchitect) (hr : Y.runningAgents = X.runningAgents) {u u0 : Task}
    (i0 : u0.id = u.id) (l0 : u0.line = u.line) (a0 : u0.«at» = u.«at») (o0 : u0.ownersRetro = u.ownersRetro) :
    agentOf Y u = agentOf X u0 := by
  have hs : stepAt u0 u0.«at» = stepAt u u.«at» := by unfold stepAt; rw [l0, a0]
  have hc : claimOf X u0 u0.«at» = claimOf Y u u.«at» := by unfold claimOf; rw [hs, o0, ha]
  unfold agentOf startIdentity
  rw [← hs, ← hc, hk, hr, i0, a0]

theorem calmBut_keeps_but {X Y : State} {xs : List String} (hc : CalmBut X Y xs) (hsnap : SnapshotBut X xs)
    (hap : ApartBut X xs) (hd : C5Frames.DistinctTasks X) :
    SnapshotBut Y xs ∧ ApartBut Y xs ∧ C5Frames.DistinctTasks Y := by
  obtain ⟨hk, hsorted, hcov⟩ := hsnap
  refine ⟨⟨by rw [hc.known]; exact hk, by rw [hc.agents]; exact hsorted, ?_⟩, ?_, ?_⟩
  · intro u hu hux hl hr
    obtain ⟨u0, hu0, i0, l0, a0, o0, hl0⟩ := hc.live u hu hux hl hr
    obtain ⟨a, ha, hat, hap', hac, hao⟩ :=
      hcov u0 hu0 (by rw [i0]; exact hux) hl0 ((reserves_of hc.arch i0 l0 a0 o0).1 hr)
    exact ⟨a, by rw [hc.agents]; exact ha, hat.trans i0, hap'.trans a0, hac,
      by rw [agentOf_of hc.known hc.arch hc.agents i0 l0 a0 o0]; exact hao⟩
  · intro a ha b hb hab hax hbx hac hbc hla hlb
    have back : ∀ z p, z ∉ xs → LiveId Y z p → LiveId X z p := by
      rintro z p hz ⟨u, hu, huz, hup, hl, hr⟩
      obtain ⟨u0, hu0, i0, l0, a0, o0, hl0⟩ := hc.live u hu (by rw [huz]; exact hz) hl hr
      exact ⟨u0, hu0, i0.trans huz, a0.trans hup, hl0, (reserves_of hc.arch i0 l0 a0 o0).1 hr⟩
    rw [hc.agents] at ha hb
    exact hap a ha b hb hab hax hbx hac hbc (back _ _ hax hla) (back _ _ hbx hlb)
  · unfold C5Frames.DistinctTasks
    rw [hc.ids]
    exact hd

theorem calmBut_keeps {X Y : State} (hc : CalmBut X Y []) (h : AgentInv X) : AgentInv Y := by
  obtain ⟨h1, h2, h3⟩ := calmBut_keeps_but hc (snapshotBut_of h.1 []) (apartBut_of' h.2.1 []) h.2.2
  exact ⟨snapshot_of_nil h1, apart_of_nil h2, h3⟩

theorem calmBut_keeps_but' {X Y : State} {x : String} (hc : CalmBut X Y [x]) (h : AgentInvBut X x) :
    AgentInvBut Y x :=
  calmBut_keeps_but hc h.1 h.2.1 h.2.2

theorem getD_eq_getElem {l : List Task} {i : Nat} (h : i < l.length) : l.getD i default = l[i] := by
  rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem h, Option.getD_some]

/-- A held start's validity reads, of the state, its generation, the owner's architect and the tasks' ids, and of the
task of its id, its state, wait, place, line, owner's retro and whether the member has reported. -/
theorem invalidAgentWait_alike {a b : State} (hg : b.generation = a.generation) (ho : b.ownArchitect = a.ownArchitect)
    (hids : b.tasks.map (·.id) = a.tasks.map (·.id)) (w : AgentWaiter) {j : Nat}
    (hj : (taskIndex a.tasks w.task).1 = j)
    (hs : (b.tasks.getD j default).state = (a.tasks.getD j default).state)
    (hw : (b.tasks.getD j default).wait = (a.tasks.getD j default).wait)
    (hat : (b.tasks.getD j default).«at» = (a.tasks.getD j default).«at»)
    (hl : (b.tasks.getD j default).line = (a.tasks.getD j default).line)
    (hr : (b.tasks.getD j default).ownersRetro = (a.tasks.getD j default).ownersRetro)
    (hReport : tookReport (b.tasks.getD j default) w.place = tookReport (a.tasks.getD j default) w.place) :
    invalidAgentWait b w = invalidAgentWait a w := by
  have hi : taskIndex b.tasks w.task = taskIndex a.tasks w.task := C5Frames.taskIndex_ids hids w.task
  unfold invalidAgentWait claimOf
  rw [hi, hg, ho]
  generalize taskIndex a.tasks w.task = p at hj ⊢
  obtain ⟨ti, ok⟩ := p
  dsimp only at hj ⊢
  subst hj
  generalize b.tasks.getD ti default = u at hs hw hat hl hr hReport ⊢
  generalize a.tasks.getD ti default = u0 at hs hw hat hl hr hReport ⊢
  have hm : ∀ p, memberStanding u p = memberStanding u0 p := fun p => by
    unfold memberStanding
    rw [hs, hw, grouped_congr hl hat, groupOf_congr hl hat]
  simp only [hm, hs, hw, hat, stepAt_congr hl, hr, hReport]

theorem validWait_not_taken {s : State} {w : AgentWaiter} (h : invalidAgentWait s w = "") :
    tookReport (s.tasks.getD (taskIndex s.tasks w.task).1 default) w.place = false := by
  have hf := invalidAgentWait_found h
  rw [← staleWait_eq] at h
  unfold staleWait at h
  by_cases hg : w.generation = s.generation
  · rw [if_neg (not_not_intro hg), taskWithId_eq, if_pos hf] at h
    by_cases hr : tookReport (s.tasks.getD (taskIndex s.tasks w.task).1 default) w.place = true
    · simp [hr, Core.EntrySuperseded] at h
    · exact Bool.eq_false_iff.2 hr
  · simp [hg, Core.RunEnd] at h

/-- A change that writes no occupant, owes no new task, keeps the agent queue, the generation and the tasks' ids and
number, and leaves every task alike but those of ids `xs`, is calm but for `xs`: a task alike to a running one holds
the same held starts (`invalidAgentWait_alike`). -/
theorem calmBut_of {X Y : State} {xs : List String} (hk : Y.runningAgentsKnown = X.runningAgentsKnown)
    (ha : Y.ownArchitect = X.ownArchitect) (hr : Y.runningAgents = X.runningAgents)
    (ho : ∀ o ∈ Y.owed, o ∈ X.owed) (hq : Y.agentWaiters = X.agentWaiters) (hg : Y.generation = X.generation)
    (hd : (X.tasks.map (·.id)).Nodup) (hlen : Y.tasks.length = X.tasks.length)
    (hid : ∀ i, (Y.tasks.getD i default).id = (X.tasks.getD i default).id)
    (hal : ∀ i, (X.tasks.getD i default).id ∉ xs → Alike (X.tasks.getD i default) (Y.tasks.getD i default)) :
    CalmBut X Y xs := by
  have hids : Y.tasks.map (·.id) = X.tasks.map (·.id) := by
    apply List.ext_getElem (by simpa using hlen)
    intro i h1 h2
    simp only [List.getElem_map]
    have := hid i
    rwa [getD_eq_getElem (by simpa using h1), getD_eq_getElem (by simpa using h2)] at this
  refine ⟨hk, ha, hr, hids, ?_⟩
  intro u hu hux hl hrs
  obtain ⟨i, hi, rfl⟩ := List.mem_iff_getElem.1 hu
  have hiX : i < X.tasks.length := by rw [← hlen]; exact hi
  have hY := getD_eq_getElem hi
  have hX := getD_eq_getElem hiX
  have hxid : (X.tasks.getD i default).id ∉ xs := by rw [← hid i, hY]; exact hux
  obtain ⟨i0, l0, a0, o0, run⟩ := hal i hxid
  rw [hY] at i0 l0 a0 o0 run
  obtain ⟨hl1, hl2, hTaken, hl3⟩ := hl
  obtain ⟨s0, c0, w0, g0⟩ := run hl1
  refine ⟨X.tasks.getD i default, by rw [hX]; exact List.getElem_mem hiX, i0.symm, l0.symm, a0.symm, o0.symm,
    ?_, ?_, ?_, ?_⟩
  · rw [← s0]; exact hl1
  · rw [← c0]; exact hl2
  · intro hGroup
    simpa only [tookReport, a0, g0] using hTaken ((grouped_congr l0 a0).trans hGroup)
  · rcases hl3 with ⟨hw, hnw⟩ | ⟨o, hoY, hot, hop, hor⟩
    · refine Or.inl ⟨by rw [← w0]; exact hw, ?_⟩
      rintro ⟨w, hwm, h1, h2, h3⟩
      apply hnw
      refine ⟨w, by rw [hq]; exact hwm, h1.trans i0.symm, h2.trans a0.symm, ?_⟩
      have hj : (taskIndex X.tasks w.task).1 = i := by
        rw [h1, C5Frames.taskIndex_nodup hd hiX]
      rw [invalidAgentWait_alike hg ha hids w hj (by rw [hY]; exact s0) (by rw [hY]; exact w0)
        (by rw [hY]; exact a0) (by rw [hY]; exact l0) (by rw [hY]; exact o0)
        (by rw [hY]; simp only [tookReport, g0])]
      exact h3
    · refine Or.inr ⟨o, ho o hoY, hot.trans i0, hop.trans a0, ?_⟩
      rw [hor]
      unfold stepAt
      rw [l0, a0]

theorem calm_of_alikeAll {X Y : State} (hk : Y.runningAgentsKnown = X.runningAgentsKnown)
    (ha : Y.ownArchitect = X.ownArchitect) (hr : Y.runningAgents = X.runningAgents)
    (ho : ∀ o ∈ Y.owed, o ∈ X.owed) (hq : Y.agentWaiters = X.agentWaiters) (hg : Y.generation = X.generation)
    (hd : (X.tasks.map (·.id)).Nodup) (hA : AlikeAll X.tasks Y.tasks) : CalmBut X Y [] :=
  calmBut_of hk ha hr ho hq hg hd hA.1 (fun i => (hA.2 i).1) (fun i _ => hA.2 i)

theorem calmBut_of_alikeAt {X Y : State} {k : Nat} (hk : Y.runningAgentsKnown = X.runningAgentsKnown)
    (ha : Y.ownArchitect = X.ownArchitect) (hr : Y.runningAgents = X.runningAgents)
    (ho : ∀ o ∈ Y.owed, o ∈ X.owed) (hq : Y.agentWaiters = X.agentWaiters) (hg : Y.generation = X.generation)
    (hd : (X.tasks.map (·.id)).Nodup) (hA : AlikeAt X.tasks Y.tasks k) :
    CalmBut X Y [(X.tasks.getD k default).id] := by
  refine calmBut_of hk ha hr ho hq hg hd hA.1 hA.2.1 fun i hi => hA.2.2 i ?_
  rintro rfl
  exact hi (List.mem_singleton.2 rfl)

theorem snapshotWithout_setTask (s : State) (i : Nat) (t : Task) (hid : t.id = (s.tasks.getD i default).id) :
    snapshotWithout { s with tasks := s.tasks.set i t } [t.id] = snapshotWithout s [t.id] := by
  have frame (l : List Task) (j : Nat) (hj : t.id = (l.getD j default).id) :
      (l.set j t).filter (fun u => ![t.id].contains u.id) =
        l.filter (fun u => ![t.id].contains u.id) := by
    induction l generalizing j with
    | nil => rfl
    | cons a as ih =>
      cases j with
      | zero =>
        have he : t.id = a.id := hj
        simp [he]
      | succ j =>
        simp only [List.set_cons_succ, List.getD_cons_succ, List.filter_cons] at hj ⊢
        rw [ih j hj]
  simp only [snapshotWithout, frame s.tasks i hid]

/-- Writing a replacement task keeps the strong snapshot frame at all other task ids. -/
theorem snapshotCalmBut_setTask (s : State) (i : Nat) (t : Task) (hi : i < s.tasks.length)
    (hid : t.id = (s.tasks.getD i default).id) (hd : C5Frames.DistinctTasks s) :
    SnapshotCalmBut s { s with tasks := s.tasks.set i t } [t.id] := by
  let out := { s with tasks := s.tasks.set i t }
  have hf : CalmBut s out [t.id] := by
    have hc := calmBut_of_alikeAt (X := s) (Y := out) (k := i) rfl rfl rfl
      (fun _ ho => ho) rfl rfl hd (alikeAt_set _ _ hid)
    simpa only [hid] using hc
  have hV : SameValidBut s out t.id := SameValidBut.set rfl rfl rfl hid.symm
  have hOther (u : Task) (hne : u.id ≠ t.id) : u ∈ out.tasks ↔ u ∈ s.tasks := by
    constructor
    · intro hu
      rcases set_cases hd hi hu with he | ⟨hm, _⟩
      · exact (hne (congrArg Task.id he)).elim
      · exact hm
    · exact fun hu => ProgressEntry.mem_set_other hu (hid ▸ hne)
  have hw (u : Task) (hne : u.id ≠ t.id) (p : Int64) :
      (∃ w ∈ out.agentWaiters, w.task = u.id ∧ w.place = p ∧ invalidAgentWait out w = "") ↔
      (∃ w ∈ s.agentWaiters, w.task = u.id ∧ w.place = p ∧ invalidAgentWait s w = "") := by
    constructor
    · rintro ⟨w, hm, ht, hp, hv⟩
      exact ⟨w, hm, ht, hp, (hV w (ht ▸ hne)).symm.trans hv⟩
    · rintro ⟨w, hm, ht, hp, hv⟩
      exact ⟨w, hm, ht, hp, (hV w (ht ▸ hne)).trans hv⟩
  have hKey (u : Task) (hne : u.id ≠ t.id) (p : Int64) :
      LiveKey out u p ↔ LiveKey s u p := by
    have hL : LiveTask out u ↔ LiveTask s u := by
      unfold LiveTask MemberWaitsAt
      rw [hw u hne]
      rfl
    unfold LiveKey
    rw [hL]
    rfl
  refine ⟨hf, ?_, ?_, ?_, fun h => h⟩
  · intro u hu hn p hm _
    exact ⟨u, (hOther u (fun he => hn (List.mem_singleton.2 he))).1 hu, rfl, rfl, rfl, hm⟩
  · rintro a _ hn ⟨hc, u, hu, hid', hOwner, hrow⟩
    have hne : u.id ≠ t.id := fun he => hn (List.mem_singleton.2 (hid'.symm.trans he))
    refine ⟨hc, u, (hOther u hne).2 hu, hid', hOwner, ?_⟩
    simpa only [hKey u hne, StandingMemberRow, hw u hne] using hrow
  · rintro a _ hn ⟨u, hu, hid', hst⟩
    have hne : u.id ≠ t.id := fun he => hn (List.mem_singleton.2 (hid'.symm.trans he))
    exact ⟨u, (hOther u hne).2 hu, hid', by simpa only [hw u hne] using hst⟩

/-- A task list that keeps each field read by the snapshot, at the same index. -/
def LikeAll (xs ys : List Task) : Prop := ys.length = xs.length ∧ ∀ i, Like (xs.getD i default) (ys.getD i default)

theorem Like.refl (t : Task) : Like t t := ⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl⟩

theorem likeAll_set (xs : List Task) (i : Nat) {t : Task} (ht : Like (xs.getD i default) t) :
    LikeAll xs (xs.set i t) := by
  refine ⟨List.length_set, fun j => ?_⟩
  by_cases he : j = i
  · subst j
    by_cases hi : i < xs.length
    · rwa [getD_set_self_proof hi]
    · rw [List.set_eq_of_length_le (by omega)]
      exact Like.refl _
  · rw [getD_set_ne_proof he]
    exact Like.refl _

/-- Updating task fields outside the wait reads preserves both live and dormant queue checks. -/
theorem memberClauses_taskReads {X Y : State} (h : RunningSnapshot X)
    (hLen : Y.tasks.length = X.tasks.length) (hIds : Y.tasks.map (·.id) = X.tasks.map (·.id))
    (hRead : ∀ j, let u := Y.tasks.getD j default; let v := X.tasks.getD j default
      u.id = v.id ∧ u.line = v.line ∧ u.«at» = v.«at» ∧ u.ownersRetro = v.ownersRetro ∧
        u.state = v.state ∧ u.agentHeldByChildren = v.agentHeldByChildren ∧ u.wait = v.wait)
    (hReport : ∀ j p, tookReport (Y.tasks.getD j default) p = false →
      tookReport (X.tasks.getD j default) p = false)
    (hg : Y.generation = X.generation) (ha : Y.ownArchitect = X.ownArchitect)
    (hOwn : Y.childrenWait.owner = X.childrenWait.owner)
    (hAgents : ∀ a ∈ Y.runningAgents, a ∈ X.runningAgents)
    (hQueue : Y.agentWaiters = X.agentWaiters) (hOwe : Y.owed = X.owed) : SnapshotMemberClauses Y := by
  let u := fun j => Y.tasks.getD j default
  let v := fun j => X.tasks.getD j default
  have hi (id : String) : taskIndex Y.tasks id = taskIndex X.tasks id := C5Frames.taskIndex_ids hIds id
  have hv (w : AgentWaiter) (hY : invalidAgentWait Y w = "") : invalidAgentWait X w = "" := by
    obtain ⟨_, hl, hp, hr, hs, _, hw⟩ := hRead (taskIndex X.tasks w.task).1
    have hY' : tookReport (u (taskIndex X.tasks w.task).1) w.place = false := by
      rw [← hi w.task]
      exact validWait_not_taken hY
    have heq := hY'.trans (hReport _ _ hY').symm
    rw [invalidAgentWait_alike hg ha hIds w rfl hs hw hp hl hr heq] at hY
    exact hY
  have hStanding (j : Nat) (p : Int64) : memberStanding (u j) p = memberStanding (v j) p := by
    obtain ⟨_, hl, hp, _, hs, _, hw⟩ := hRead j
    simp only [memberStanding, hs, hw, grouped_congr hl hp, groupOf_congr hl hp]
  have hLift {id : String} {t : Task} (ht : t ∈ (taskWithId Y id).toList) :
      ∃ j, t = u j ∧ v j ∈ (taskWithId X id).toList := by
    rw [taskWithId_eq, hi] at ht
    rw [taskWithId_eq]
    by_cases hf : (taskIndex X.tasks id).2 = true
    · simp only [hf, ↓reduceIte, Option.toList_some, List.mem_singleton] at ht ⊢
      exact ⟨_, ht, rfl⟩
    · simp [hf] at ht
  have hClear (w : AgentWaiter) :
      HeldRelease.RevivableAfterTaskWaitClear Y w → HeldRelease.RevivableAfterTaskWaitClear X w := by
    let j := (taskIndex X.tasks w.task).1
    by_cases hf : (taskIndex X.tasks w.task).2 = true
    · have hy : taskWithId Y w.task = some (u j) := by rw [taskWithId_eq, hi, if_pos hf]
      have hx : taskWithId X w.task = some (v j) := by rw [taskWithId_eq, if_pos hf]
      rw [HeldRelease.revivableAfterTaskWaitClear_iff hy, HeldRelease.revivableAfterTaskWaitClear_iff hx]
      obtain ⟨_, hl, hp, hr, hs, _, hw⟩ := hRead j
      have hs' : memberStanding { u j with wait := "" } w.place =
          memberStanding { v j with wait := "" } w.place := by
        simp only [memberStanding, hs, grouped_congr (u := { u j with wait := "" }) (t := { v j with wait := "" }) hl hp,
          groupOf_congr (u := { u j with wait := "" }) (t := { v j with wait := "" }) hl hp]
      have hw' : WantsWait Y (u j) w ↔ WantsWait X (v j) w := by
        have hc : claimOf Y (u j) w.place = claimOf X (v j) w.place := by unfold claimOf; rw [ha, stepAt_congr hl, hr]
        simp only [WantsWait, stepAt_congr hl, hc]
      rw [hg, hw, hs', hw']
      rintro ⟨hGen, he, hWait, hTook, hS, hW⟩
      exact ⟨hGen, he, hWait, hReport j w.place hTook, hS, hW⟩
    · have hy : taskWithId Y w.task = none := by rw [taskWithId_eq, hi, if_neg hf]
      have hx : taskWithId X w.task = none := by rw [taskWithId_eq, if_neg hf]
      simp [HeldRelease.RevivableAfterTaskWaitClear, hy, hx]
  obtain ⟨hm, ⟨hu, ho⟩, hUnique, hn, hOccupantWait, hChild, hOwner⟩ := h.members
  refine ⟨?_, ⟨?_, ?_⟩, (show HeldRelease.CurrentOwnedKeysUnique Y by
    simpa only [HeldRelease.CurrentOwnedKeysUnique, hQueue, hg] using hUnique), ?_, ?_, ?_, ?_⟩
  · intro a ha' t ht hs
    obtain ⟨j, rfl, hV⟩ := hLift ht
    rw [stepAt_congr (hRead j).2.1]
    exact hm a (hAgents a ha') (v j) hV ((hStanding j a.place).symm.trans hs)
  · intro w hw hl t ht hs o ho'
    obtain ⟨j, rfl, hV⟩ := hLift ht
    exact hu w (hQueue ▸ hw) (hv w hl) (v j) hV ((hStanding j w.place).symm.trans hs) o (hOwe ▸ ho')
  · exact fun w hw hc o ho' => ho w (hQueue ▸ hw) (hClear w hc) o (hOwe ▸ ho')
  · intro t ht hw
    obtain ⟨j, hj, rfl⟩ := List.mem_iff_getElem.1 ht
    have hj' : j < X.tasks.length := hLen ▸ hj
    rw [← getD_eq_getElem hj] at hw ⊢
    obtain ⟨_, hl, hp, _, _, _, hW⟩ := hRead j
    exact (grouped_congr hl hp).trans (hn _ (getD_mem_of_lt hj') (hW.symm ▸ hw))
  · intro a ha' t ht
    obtain ⟨j, rfl, hV⟩ := hLift ht
    exact (hRead j).2.2.2.2.2.2.trans (hOccupantWait a (hAgents a ha') (v j) hV)
  · intro t ht hFlag
    obtain ⟨j, hj, rfl⟩ := List.mem_iff_getElem.1 ht
    have hj' : j < X.tasks.length := hLen ▸ hj
    rw [← getD_eq_getElem hj] at hFlag ⊢
    obtain ⟨_, _, _, _, hState, hF, _⟩ := hRead j
    exact hState.trans (hChild _ (getD_mem_of_lt hj') (hF.symm ▸ hFlag))
  · intro t ht hNonempty hIsOwner
    obtain ⟨j, hj, rfl⟩ := List.mem_iff_getElem.1 ht
    have hj' : j < X.tasks.length := hLen ▸ hj
    rw [← getD_eq_getElem hj] at hIsOwner ⊢
    obtain ⟨hid, _, _, _, hState, _, _⟩ := hRead j
    exact hState.trans (hOwner _ (getD_mem_of_lt hj') (hOwn ▸ hNonempty)
      (hOwn.symm.trans (hIsOwner.trans hid)))


/-- A field-only task write keeps the snapshot, including the recorded-row reasons and the validity of the queue. -/
theorem keeps_likeAll {X Y : State} (hF : Fixed X { Y with tasks := X.tasks })
    (hL : LikeAll X.tasks Y.tasks) (h : AgentInv X) : AgentInv Y := by
  obtain ⟨_, hk, ha, hr, ho, hq, hg, hrun, howner⟩ := hF
  have hIds : Y.tasks.map (·.id) = X.tasks.map (·.id) := by
    apply List.ext_getElem
    · simpa only [List.length_map] using hL.1
    · intro i hiY hiX
      simp only [List.getElem_map]
      have hl := (hL.2 i).1
      rw [getD_eq_getElem (by simpa only [List.length_map] using hiY),
        getD_eq_getElem (by simpa only [List.length_map] using hiX)] at hl
      exact hl
  have hv (w : AgentWaiter) : invalidAgentWait Y w = invalidAgentWait X w := by
    obtain ⟨_, hl, hat, hretro, hstate, _, hwait, hTaken⟩ := hL.2 (taskIndex X.tasks w.task).1
    exact invalidAgentWait_alike hg ha hIds w rfl hstate hwait hat hl hretro (by simp only [tookReport, hTaken])
  have inX (u : Task) (hu : u ∈ Y.tasks) : ∃ v ∈ X.tasks, Like v u := by
    obtain ⟨i, hi, rfl⟩ := List.mem_iff_getElem.1 hu
    have hx : i < X.tasks.length := by rw [← hL.1]; exact hi
    exact ⟨X.tasks[i], List.getElem_mem hx, by simpa only [getD_eq_getElem hi, getD_eq_getElem hx] using hL.2 i⟩
  have inY (v : Task) (hv' : v ∈ X.tasks) : ∃ u ∈ Y.tasks, Like v u := by
    obtain ⟨i, hi, rfl⟩ := List.mem_iff_getElem.1 hv'
    have hy : i < Y.tasks.length := by rw [hL.1]; exact hi
    exact ⟨Y.tasks[i], List.getElem_mem hy, by simpa only [getD_eq_getElem hi, getD_eq_getElem hy] using hL.2 i⟩
  have taskFacts (v u : Task) (hu : Like v u) (p : Int64) :
      (LiveTask Y u ↔ LiveTask X v) ∧ (MemberLive Y u p ↔ MemberLive X v p) ∧
      (ReservesAt Y u p ↔ ReservesAt X v p) := by
    obtain ⟨hid, hline, hat, hretro, hstate, hchild, hwait, htaken⟩ := hu
    have hG := grouped_congr hline hat
    have hP := groupOf_congr hline hat
    have hS := stepAt_congr hline
    have hC : claimOf Y u p = claimOf X v p := by unfold claimOf; rw [ha, hS, hretro]
    simp only [LiveTask, MemberWaitsAt, MemberLive, ReservesAt, memberStanding, tookReport, hG, hP, hS, hC,
      hid, hat, hstate, hchild, hwait, htaken, ho, hq, hv, hrun, hg, iff_self, and_self]
  have taskWaits (v u : Task) (hu : Like v u) (p : Int64) :
      (∃ w ∈ Y.agentWaiters, w.task = u.id ∧ w.place = p ∧ invalidAgentWait Y w = "") ↔
      (∃ w ∈ X.agentWaiters, w.task = v.id ∧ w.place = p ∧ invalidAgentWait X w = "") := by
    simp only [hq, hv, hu.1]
  have hClauses : SnapshotMemberClauses Y :=
    memberClauses_taskReads h.1 hL.1 hIds (fun j => by
      obtain ⟨hid, hl, hp, hr, hs, hc, hw, _⟩ := hL.2 j
      exact ⟨hid, hl, hp, hr, hs, hc, hw⟩) (fun j _ hn => by
      simpa only [tookReport, (hL.2 j).2.2.2.2.2.2.2] using hn)
    hg ha howner (fun a hm => hr ▸ hm) hq ho
  have hRetro : HeldRelease.RetroOpenOffStepPlaces Y := by
    refine retroPlaces_frame h.1.retroPlaces (fun _ hr' => by rwa [hrun] at hr') ?_
    intro u hu
    obtain ⟨v, hv, hLike⟩ := inX u hu
    exact ⟨v, hv, hLike.1.symm, hLike.2.1.symm⟩
  refine calm_keeps ⟨?_, ?_, ?_, ?_, ?_⟩ h hClauses hRetro
  · refine ⟨hk, ha, hr, hIds, ?_⟩
    intro u hu _ hl _
    obtain ⟨v, hmem, hvu⟩ := inX u hu
    exact ⟨v, hmem, hvu.1.symm, hvu.2.1.symm, hvu.2.2.1.symm, hvu.2.2.2.1.symm,
      (taskFacts v u hvu u.«at»).1.1 hl⟩
  · intro u hu _ p hl _
    obtain ⟨v, hmem, hvu⟩ := inX u hu
    exact ⟨v, hmem, hvu.1.symm, hvu.2.1.symm, hvu.2.2.2.1.symm, (taskFacts v u hvu p).2.1.1 hl⟩
  · rintro a _ _ ⟨hc, v, hv', hid, hno, hrow⟩
    obtain ⟨u, hu, hLike⟩ := inY v hv'
    have hw := taskWaits v u hLike a.place
    have hF' := taskFacts v u hLike a.place
    obtain ⟨hId, hline, hat, _, hstate, _, hwait, htaken⟩ := hLike
    refine ⟨hc, u, hu, hId.trans hid, by rwa [howner, hId], ?_⟩
    simpa only [LiveKey, hF'.1, hF'.2.1, hF'.2.2, RowStands, OwnerRow, MergeRow, UnclaimedRetroRow,
      HeldRow, HeldRetroRow, PlaceZeroRow, StandingMemberRow, AcceptanceRow, hw, tookReport, htaken,
      (stepAt_congr hline), grouped_congr hline hat, groupOf_congr hline hat, hId, hat, hstate, hwait, hline,
      howner, ho] using hrow
  · rintro a _ _ ⟨v, hv', hid, hst⟩
    obtain ⟨u, hu, hLike⟩ := inY v hv'
    have hw := taskWaits v u hLike a.place
    obtain ⟨hId, _, _, _, hstate, hchild, hwait, _⟩ := hLike
    exact ⟨u, hu, hId.trans hid, by simpa only [hstate, hchild, hwait, hw] using hst⟩
  · intro hOwned
    simpa only [HeldStartsOwned, hq] using hOwned

theorem keeps_alikeAll {X Y : State} (hk : Y.runningAgentsKnown = X.runningAgentsKnown)
    (ha : Y.ownArchitect = X.ownArchitect) (hr : Y.runningAgents = X.runningAgents)
    (ho : ∀ o ∈ Y.owed, o ∈ X.owed) (hq : Y.agentWaiters = X.agentWaiters) (hg : Y.generation = X.generation)
    (hA : AlikeAll X.tasks Y.tasks) (h : AgentInv X) : AgentInv Y :=
  calmBut_keeps (calm_of_alikeAll hk ha hr ho hq hg h.2.2 hA) h

/-- An entry's occupants: its task's forgotten. -/
theorem entryAgents_forgot {L R : List AgentOccupant} {x : String} (h : R = forgotten L x) : EntryAgents L R x := by
  rw [h]
  exact EntryAgents.forget L x

/-! ## The wait for an attestation -/

/-- An owed task matched only by tasks of id `x` withdrawn: every other task is owed as before. -/
theorem owedAt_filter {S B : State} {x : String} {m : Owed → Bool} (hm : ∀ o, m o = true → o.task = x)
    (hS : S.owed = B.owed.filter (fun o => !m o)) (u : Task) (hu : u.id ≠ x) : OwedAt S u ↔ OwedAt B u := by
  unfold OwedAt
  rw [hS]
  constructor
  · rintro ⟨o, ho, h1, h2, h3⟩
    exact ⟨o, (List.mem_filter.1 ho).1, h1, h2, h3⟩
  · rintro ⟨o, ho, h1, h2, h3⟩
    refine ⟨o, List.mem_filter.2 ⟨ho, ?_⟩, h1, h2, h3⟩
    cases hmo : m o
    · rfl
    · exact absurd ((hm o hmo).symm.trans h1 ▸ rfl : u.id = x) hu

/-- The state the wait for an attestation leaves, where the task did not wait for it already: the task waits for it,
its first occupant is forgotten, and the starts owed at its place and role are withdrawn. -/
theorem waitAttestation_state (st : Stepping) (ti : Nat) (hk : st.s.runningAgentsKnown = true)
    (hw : ((st.s.tasks.getD ti default).wait != WaitAttestation) = true) :
    (waitAttestation st ti).s.tasks =
        st.s.tasks.set ti { st.s.tasks.getD ti default with wait := WaitAttestation } ∧
      (waitAttestation st ti).s.runningAgents = forgotten st.s.runningAgents (st.s.tasks.getD ti default).id ∧
      (waitAttestation st ti).s.runningAgentsKnown = st.s.runningAgentsKnown ∧
      (waitAttestation st ti).s.ownArchitect = st.s.ownArchitect ∧
      (waitAttestation st ti).s.owed = st.s.owed.filter (fun o => !(o.task == (st.s.tasks.getD ti default).id &&
        o.place == (st.s.tasks.getD ti default).«at» &&
        o.role == (stepAt (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»).1.role)) ∧
      (waitAttestation st ti).s.agentWaiters = st.s.agentWaiters ∧
      (waitAttestation st ti).s.generation = st.s.generation := by
  have hq := forget_runningAgents (mootOwed st (fun o => o.task == (st.s.tasks.getD ti default).id &&
    o.place == (st.s.tasks.getD ti default).«at» &&
    o.role == (stepAt (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»).1.role) Core.EntrySuperseded)
    (st.s.tasks.getD ti default).id (by rw [mootOwed_eq]; exact hk)
  obtain ⟨ra, hra⟩ := forgetRunningAgent_eq (mootOwed st (fun o => o.task == (st.s.tasks.getD ti default).id &&
    o.place == (st.s.tasks.getD ti default).«at» &&
    o.role == (stepAt (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»).1.role) Core.EntrySuperseded)
    (st.s.tasks.getD ti default).id
  rw [hra, mootOwed_eq] at hq
  have e : waitAttestation st ti = { { (mootOwed st (fun o => o.task == (st.s.tasks.getD ti default).id &&
      o.place == (st.s.tasks.getD ti default).«at» &&
      o.role == (stepAt (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»).1.role)
        Core.EntrySuperseded) with s.runningAgents := ra } with
      s.tasks := putTask st.s.tasks ti { st.s.tasks.getD ti default with wait := WaitAttestation } } := by
    unfold waitAttestation
    dsimp only
    rw [ite_eq_left_of_eq_true _ _ (eq_true hw), hra, mootOwed_eq]
    all_goals rfl
  rw [e, mootOwed_eq]
  exact ⟨rfl, hq, rfl, rfl, rfl, rfl, rfl⟩

end StartAgentMove

open StartAgentMove

/-- The wait for an attestation keeps the invariant: the task it makes wait is no live start (its owed starts at its
place and role are withdrawn), and its occupant is forgotten. -/
theorem newWaitAttestation_keeps (st : Stepping) (ti : Nat) (hti : ti < st.s.tasks.length)
    (h : AgentInvBut st.s (st.s.tasks.getD ti default).id)
    (hw : ((st.s.tasks.getD ti default).wait != WaitAttestation) = true) :
    AgentInv (waitAttestation st ti).s := by
    obtain ⟨ht, hr, hk, ha, ho, hq, hg⟩ := StartAgentMove.waitAttestation_state st ti h.1.1 hw
    have hF : EntryFrame st.s (waitAttestation st ti).s ti (st.s.tasks.getD ti default).id
        { st.s.tasks.getD ti default with wait := WaitAttestation } :=
      ⟨h.2.2, hti, rfl, rfl, ht, hk, ha, owedAt_filter (fun o hm => by
        simp only [Bool.and_eq_true, beq_iff_eq] at hm; exact hm.1.1) ho, SameWaitsBut.of_eq hq _,
        SameValidBut.set hg ha ht rfl⟩
    obtain ⟨h1, h2⟩ := entered_quiet hF (entryAgents_forgot hr) h.1 h.2.1 (by
      rintro ⟨⟨-, -, -, ⟨hwait, -⟩ | ⟨o, ho', hot, hop, hor⟩⟩, -⟩
      · exact absurd hwait (by show WaitAttestation ≠ ""; unfold WaitAttestation; decide)
      · rw [ho, List.mem_filter] at ho'
        have hm : (o.task == (st.s.tasks.getD ti default).id && o.place == (st.s.tasks.getD ti default).«at» &&
            o.role == (stepAt (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»).1.role) = true := by
          simp only [Bool.and_eq_true, beq_iff_eq]
          exact ⟨⟨hot, hop⟩, hor⟩
        rw [hm] at ho'
        exact absurd ho'.2 (by decide))
    refine ⟨h1, h2, ?_⟩
    unfold C5Frames.DistinctTasks
    rw [ht, map_id_set (show (st.s.tasks.getD ti default).id =
      ({ st.s.tasks.getD ti default with wait := WaitAttestation } : Task).id from rfl)]
    exact h.2.2

theorem waitAttestation_keeps (st : Stepping) (ti : Nat) (hti : ti < st.s.tasks.length) (h : AgentInv st.s) :
    AgentInv (waitAttestation st ti).s := by
  by_cases hw : ((st.s.tasks.getD ti default).wait != WaitAttestation) = true
  · exact newWaitAttestation_keeps st ti hti (h.but _) hw
  · have e : waitAttestation st ti = st := by
      unfold waitAttestation
      dsimp only
      rw [ite_eq_right_of_eq_false _ _ (eq_false hw)]
    rw [e]
    exact h

namespace StartAgentMove

/-! ## The merge's gate -/

/-- `b`'s state is `a`'s but for its tasks, its told messages and its last effect id. -/
def GateFrame (a b : Stepping) : Prop := ∃ tasks told L, b.s = { a.s with tasks, told, lastEffect := L }

theorem GateFrame.refl (a : Stepping) : GateFrame a a := ⟨a.s.tasks, a.s.told, a.s.lastEffect, rfl⟩

theorem GateFrame.trans {a b c : Stepping} (h1 : GateFrame a b) (h2 : GateFrame b c) : GateFrame a c := by
  obtain ⟨t1, o1, L1, e1⟩ := h1
  obtain ⟨t2, o2, L2, e2⟩ := h2
  exact ⟨t2, o2, L2, by rw [e2, e1]⟩

theorem GateFrame.emit {a b : Stepping} (h : GateFrame a b) (e : Effect) : GateFrame a (Workflow.emit b e).2 :=
  h.trans ⟨b.s.tasks, b.s.told, b.s.lastEffect + 1, by rw [emit_eq]⟩

theorem GateFrame.tasks {a b : Stepping} (h : GateFrame a b) (l : List Task) : GateFrame a { b with s.tasks := l } :=
  h.trans ⟨l, b.s.told, b.s.lastEffect, rfl⟩

theorem queueAttestationRead_gate (st : Stepping) (s : State) (T : Task) :
    GateFrame st (queueAttestationRead st s T) := by
  unfold queueAttestationRead
  dsimp only
  repeat' split
  all_goals first
    | exact GateFrame.refl _
    | exact (GateFrame.refl _).emit _

theorem tellInputHead_gate (st : Stepping) (input source verdict head : String) :
    GateFrame st (tellInputHead st input source verdict head) := by
  obtain ⟨⟨told, L, h⟩, -⟩ := tellInputHead_state st input source verdict head
  exact ⟨st.s.tasks, told, L, h⟩

theorem finishPass_gate (st : Stepping) : GateFrame st (finishPass st) := by
  unfold finishPass
  show GateFrame st (Id.run (forIn (m := Id) st.s.tasks (Id.run (forIn (m := Id) st.s.tasks st _), 0) _)).1
  refine forIn_yields (fun x : Stepping × Nat => GateFrame st x.1) _ ?_ _ _ ?_
  · intro _ x hx
    dsimp only
    split
    · exact ⟨_, rfl, hx⟩
    · split
      · exact ⟨_, rfl, hx.trans (queueAttestationRead_gate _ _ _)⟩
      · exact ⟨_, rfl, (hx.trans (queueAttestationRead_gate _ _ _)).tasks _⟩
  · show GateFrame st (Id.run (forIn (m := Id) st.s.tasks st _))
    refine forIn_yields (GateFrame st) _ ?_ _ _ (GateFrame.refl _)
    intro _ x hx
    dsimp only
    split
    · exact ⟨_, rfl, hx⟩
    · refine ⟨_, rfl, ?_⟩
      show GateFrame st (Id.run (forIn (m := Id) st.s.evidence x _))
      refine forIn_yields (GateFrame st) _ ?_ _ _ hx
      intro _ y hy
      split
      · exact ⟨_, rfl, hy.trans (tellInputHead_gate _ _ _ _ _)⟩
      · exact ⟨_, rfl, hy⟩

theorem finishRounds_gate : ∀ (fuel : Nat) (st : Stepping), GateFrame st (finishRounds fuel st)
  | 0, st => GateFrame.refl st
  | fuel + 1, st => by
    unfold finishRounds
    dsimp only
    split
    · exact finishPass_gate st
    · exact (finishPass_gate st).trans (finishRounds_gate fuel _)

/-- The read of the merge's gate writes only the tasks, the told messages and the last effect id. -/
theorem mergeAttested_gate (st : Stepping) (ti : Nat) : GateFrame st (mergeAttested st ti).2 := by
  rw [SettleAttest.mergeAttested_reads]
  dsimp only
  split
  · exact finishRounds_gate _ st
  · exact (finishRounds_gate _ st).trans (queueAttestationRead_gate _ _ _)

theorem mergeAttested_fixed (st : Stepping) (ti : Nat) :
    (mergeAttested st ti).2.s.runningAgentsKnown = st.s.runningAgentsKnown ∧
      (mergeAttested st ti).2.s.ownArchitect = st.s.ownArchitect ∧
      (mergeAttested st ti).2.s.runningAgents = st.s.runningAgents ∧
      (mergeAttested st ti).2.s.owed = st.s.owed ∧
      (mergeAttested st ti).2.s.agentWaiters = st.s.agentWaiters ∧
      (mergeAttested st ti).2.s.generation = st.s.generation := by
  obtain ⟨tasks, told, L, e⟩ := mergeAttested_gate st ti
  rw [e]
  exact ⟨rfl, rfl, rfl, rfl, rfl, rfl⟩

theorem passRecorded_like (st : Stepping) (ti : Nat) :
    Like (st.s.tasks.getD ti default) (SettleFrame.passRecorded st ti).1 := by
  unfold SettleFrame.passRecorded
  dsimp only
  split
  · split <;> split <;> split <;> exact ⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl⟩
  · exact ⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl⟩

/-- What `passAttested` leaves. Held at the merge's gate: the invariant whole. Let through: the invariant but for the
passed task, and the tasks alike to the input's but at its index, where its id stands. -/
theorem passAttested_keeps (st : Stepping) (ti : Nat) (hti : ti < st.s.tasks.length)
    (hrun : (st.s.tasks.getD ti default).state = TaskRunning)
    (hBut : AgentInvBut st.s (st.s.tasks.getD ti default).id)
    (hWait : (st.s.tasks.getD ti default).wait = WaitAttestation → AgentInv st.s) :
    ((passAttested st ti).1 = true → AgentInv (passAttested st ti).2.s) ∧
    ((passAttested st ti).1 = false → AgentInvBut (passAttested st ti).2.s (st.s.tasks.getD ti default).id ∧
      AlikeAt st.s.tasks (passAttested st ti).2.s.tasks ti) := by
  rw [SettleFrame.passAttested_eq, SettleFrame.recordThen_eq]
  have hlike := passRecorded_like st ti
  generalize SettleFrame.passRecorded st ti = p at hlike ⊢
  obtain ⟨t, ch⟩ := p
  dsimp only at hlike ⊢
  have hP : AlikeAll st.s.tasks (putTask st.s.tasks ti t) := alikeAll_set _ _ (by exact hlike.alike)
  have hW := SettleFrame.whole_mergeAttested { st with s.tasks := putTask st.s.tasks ti t } ti
  have hF := mergeAttested_fixed { st with s.tasks := putTask st.s.tasks ti t } ti
  rw [SettleFrame.passGate_eq]
  generalize mergeAttested { st with s.tasks := putTask st.s.tasks ti t } ti = M at hW hF ⊢
  have hM : AlikeAll st.s.tasks M.2.s.tasks := hP.trans (alikeAll_whole hW)
  have hMo : ∀ o ∈ M.2.s.owed, o ∈ st.s.owed := fun o ho => by rw [hF.2.2.2.1] at ho; exact ho
  have hGate : AgentInv (waitAttestation M.2 ti).s := by
    have hLen : ti < M.2.s.tasks.length := by rw [hM.1]; exact hti
    by_cases hw : ((M.2.s.tasks.getD ti default).wait != WaitAttestation) = true
    · apply newWaitAttestation_keeps M.2 ti hLen _ hw
      have h := calmBut_keeps_but' (calmBut_of_alikeAt (X := st.s) hF.1 hF.2.1 hF.2.2.1 hMo hF.2.2.2.2.1
        hF.2.2.2.2.2 hBut.2.2 (hM.at ti)) hBut
      rw [← (hM.2 ti).1] at h
      exact h
    · apply waitAttestation_keeps M.2 ti hLen
      have hMW : (M.2.s.tasks.getD ti default).wait = (st.s.tasks.getD ti default).wait := by
        have htRun : t.state = TaskRunning := hlike.2.2.2.2.1.trans hrun
        have hSet : (({ st with s.tasks := putTask st.s.tasks ti t } : Stepping).s.tasks.getD ti default) = t :=
          getD_set_self_proof hti
        have hSame := (hW.2 ti).of_ne (by rw [hSet, htRun]; exact Ne.symm passed_ne_running)
        rw [hSame, hSet]
        exact hlike.2.2.2.2.2.2.1
      have hOld : (st.s.tasks.getD ti default).wait = WaitAttestation := by
        rw [hMW, bne_iff_ne, Decidable.not_not] at hw
        exact hw
      exact keeps_alikeAll (X := st.s) hF.1 hF.2.1 hF.2.2.1 hMo hF.2.2.2.2.1 hF.2.2.2.2.2 hM (hWait hOld)
  split
  · split
    · exact ⟨fun _ => hGate, fun hf => absurd hf (by simp)⟩
    · split
      · refine ⟨fun hf => absurd hf (by simp), fun _ => ?_⟩
        have hA : AlikeAt st.s.tasks
            (putTask M.2.s.tasks ti { M.2.s.tasks.getD ti default with wait := "" }) ti :=
          (hM.at ti).trans (alikeAt_set _ _ (by rfl))
        exact ⟨calmBut_keeps_but' (calmBut_of_alikeAt (X := st.s) hF.1 hF.2.1 hF.2.2.1 hMo hF.2.2.2.2.1
          hF.2.2.2.2.2 hBut.2.2 hA) hBut, hA⟩
      · exact ⟨fun hf => absurd hf (by simp),
          fun _ => ⟨calmBut_keeps_but' (calmBut_of_alikeAt (X := st.s) hF.1 hF.2.1 hF.2.2.1 hMo hF.2.2.2.2.1
            hF.2.2.2.2.2 hBut.2.2 (hM.at ti)) hBut,
            hM.at ti⟩⟩
  · split
    · refine ⟨fun hf => absurd hf (by simp), fun _ => ?_⟩
      let next := { t with wait := "" }
      have hid : next.id = (st.s.tasks.getD ti default).id := hlike.1
      have hA : AlikeAt st.s.tasks (putTask st.s.tasks ti next) ti := alikeAt_set _ _ hid
      have hb : AgentInvBut st.s next.id := by simpa only [hid] using hBut
      have hPart : AgentInvBut { st.s with tasks := st.s.tasks.set ti next } next.id := by
        refine calm_keeps_but' (snapshotCalmBut_setTask st.s ti next hti hid hBut.2.2) hb ?_ ?_
        · rw [snapshotWithout_setTask st.s ti next hid]
          exact hb.1.2.2.2.2.2.2
        · rw [snapshotWithout_setTask st.s ti next hid]
          exact hb.1.2.2.2.2.2.1.2
      exact ⟨by simpa only [hid] using hPart, hA⟩
    · exact ⟨fun hf => absurd hf (by simp), fun _ => ⟨hBut, (AlikeAll.refl _).at ti⟩⟩

/-! ## A task ended or entered -/

/-- A task ended at index `ti`, its occupant forgotten, keeps the invariant. -/
theorem finish_keeps (B : Stepping) (ti : Nat) (T' : Task) (hti : ti < B.s.tasks.length)
    (hid : (B.s.tasks.getD ti default).id = T'.id) (hB : AgentInvBut B.s T'.id)
    (hDone : T'.state = TaskPassed ∨ T'.state = TaskDone) (hWait : T'.wait = "")
    (hFlag : T'.agentHeldByChildren = false)
    (hOwner : B.s.childrenWait.owner ≠ "" → B.s.childrenWait.owner ≠ T'.id)
    (hRetro : ∀ r ∈ B.s.openRuns, r.retroOpen = true → r.task = T'.id → isStepPlace T' r.place = false) :
    AgentInv { forgetRunningAgent B T'.id with s.tasks := putTask (forgetRunningAgent B T'.id).s.tasks ti T' }.s := by
  have hq := forget_runningAgents B T'.id hB.1.1
  obtain ⟨ra, hra⟩ := forgetRunningAgent_eq B T'.id
  rw [hra] at hq ⊢
  let out := { B.s with runningAgents := ra, tasks := putTask B.s.tasks ti T' }
  have hF : EntryFrame B.s out ti T'.id T' :=
    ⟨hB.2.2, hti, hid, rfl, rfl, rfl, rfl, fun _ _ => Iff.rfl, SameWaitsBut.of_eq rfl _,
      SameValidBut.set rfl rfl rfl hid⟩
  have hFR := hF.rowFrame rfl (fun _ _ => Iff.rfl) (fun _ _ => Iff.rfl) (fun _ _ hr => hr)
  have hMasked : snapshotWithout out [T'.id] = snapshotWithout B.s [T'.id] := by
    have ht := congrArg State.tasks (snapshotWithout_setTask B.s ti T' hid.symm)
    have hAgents : (ra.filter fun a => ![T'.id].contains a.task) =
        B.s.runningAgents.filter (fun a => ![T'.id].contains a.task) := by
      rw [hq]
      unfold forgotten
      rw [List.filter_filter]
      apply List.filter_congr
      intro a _
      by_cases he : a.task = T'.id <;> simp [he]
    simp only [out, snapshotWithout] at ht ⊢
    rw [ht, hAgents]
  have noActive {a : AgentOccupant} (ha : a ∈ out.runningAgents) (hx : a.task = T'.id) : False := by
    change a ∈ ra at ha
    rw [hq] at ha
    exact forgotten_none a ha hx
  have hNotRun : T'.state ≠ TaskRunning := by
    intro h
    rcases hDone with hs | hs
    · exact (by decide : TaskPassed ≠ TaskRunning) (hs.symm.trans h)
    · exact (by decide : TaskDone ≠ TaskRunning) (hs.symm.trans h)
  have hNotHeld : T'.state ≠ TaskHeld := by
    intro h
    rcases hDone with hs | hs
    · exact (by decide : TaskPassed ≠ TaskHeld) (hs.symm.trans h)
    · exact (by decide : TaskDone ≠ TaskHeld) (hs.symm.trans h)
  have hBlocked (u : Task) (hs : u.state = T'.state) (p : Int64) : memberStanding u p = false := by
    apply Bool.eq_false_iff.2
    intro hm
    rcases (memberStanding_parts hm).1 with hr | hh
    · exact hNotRun (hs.symm.trans hr)
    · exact hNotHeld (hs.symm.trans hh)
  have hMembers : SnapshotMemberClauses out := by
    refine memberClauses_restoreInactiveTask (hMasked.symm ▸ hB.1.2.2.2.2.2.2) ?_ ?_ ?_
    · intro t ht hi p
      rw [hF.same ht hi]
      exact hBlocked _ rfl p
    · intro w _ hx hRev
      obtain ⟨hGen, hEpisode, t, ht, hWait, hValid⟩ := hRev
      obtain ⟨hts, hId⟩ := taskWithId_mem ht
      have he : t = T' := hF.same hts (hId.trans hx)
      subst t
      have hFound : taskWithId out w.task = some T' := by
        cases hk : taskWithId out w.task with
        | none => simp [hk] at ht
        | some u =>
          have hu : T' = u := by simpa [hk] using ht
          exact congrArg some hu.symm
      have hS := ((HeldRelease.revivableAfterTaskWaitClear_iff hFound).1
        ⟨hGen, hEpisode, T', ht, hWait, hValid⟩).2.2.2.2.1
      exact (Bool.false_ne_true ((hBlocked _ rfl w.place).symm.trans hS)).elim
    · intro t ht hi
      rw [hF.same ht hi]
      refine ⟨?_, fun _ => hWait, ?_, fun hp ho => (hOwner hp ho).elim⟩
      · intro hw
        exact ((by decide : WaitAgent ≠ "") (hw.symm.trans hWait)).elim
      · intro he
        cases hFlag.symm.trans he
  have noLive (p : Int64) (hLive : LiveKey out T' p) : False := by
    rcases hLive with ⟨_, hl⟩ | hm
    · exact hNotRun hl.1
    · exact Bool.false_ne_true ((hBlocked _ rfl p).symm.trans hm.2.1)
  obtain ⟨h1, h2⟩ := entered_keeps hF hFR (entryAgents_forgot hq) hB.1 hB.2.1
    (fun p hl _ => (noLive p hl).elim) (fun _ ha hx => (noActive ha hx).elim)
    (fun _ ha hx => (noActive ha hx).elim) hB.1.2.2.2.2.2.1.1 hMembers
    (hF.retroPlaces hB.1 (List.Sublist.refl _) hRetro)
    (fun _ ha hx => (noActive ha hx).elim)
  refine ⟨h1, h2, ?_⟩
  unfold C5Frames.DistinctTasks
  show ((B.s.tasks.set ti T').map (·.id)).Nodup
  rw [map_id_set hid]
  exact hB.2.2

theorem no_waitAgent_of_empty {t : Task} (hw : t.wait = "") :
    t.wait = WaitAgent → grouped t = false :=
  fun he => ((by decide : "" ≠ WaitAgent) (hw.symm.trans he)).elim

/-- A move's entry of the task put at index `ti` keeps the invariant, from one that holds but for that task, under
the copy's id contract (`move_entry_keeps`'s `h0` and `hpos`). -/
theorem move_entry_inv (B : Stepping) (ti : Nat) (T' : Task) (hti : ti < B.s.tasks.length)
    (hid : (B.s.tasks.getD ti default).id = T'.id) (hB : AgentInvBut B.s T'.id) (mb : Bool) (c : Handoff)
    (reason : String) (ended : Notice) (h0 : 0 ≤ B.s.lastEffect.toInt)
    (hready : (retroHoldOf B.s T').2 = false → childrenHold B T' ended.phase = false → FreeEntryReady B T')
    (hretroReady : (retroHoldOf B.s T').2 = true → EntryFreeOfChildren B T')
    (hchildrenWait : (retroHoldOf B.s T').2 = false → childrenHold B T' ended.phase = true →
      T'.wait = WaitAgent → grouped T' = false)
    (hRetro : ∀ r ∈ (enter { B with s.tasks := putTask B.s.tasks ti T' } T' mb c reason ended).s.openRuns,
      r.retroOpen = true → r.task = T'.id → isStepPlace T' r.place = false)
    (hids : IdsPositive (enter { B with s.tasks := putTask B.s.tasks ti T' } T' mb c reason ended).effects) :
    AgentInv (enter { B with s.tasks := putTask B.s.tasks ti T' } T' mb c reason ended).s := by
  have hidx : (taskIndex B.s.tasks T'.id).1 = ti := by
    rw [← hid, C5Frames.taskIndex_nodup hB.2.2 hti]
  obtain ⟨h1, h2⟩ := move_entry_keeps hid hidx hti mb c reason ended hB.2.2 hB.1 hB.2.1 h0 hready hretroReady
    hchildrenWait hRetro (fun e he => hids e (List.mem_of_mem_drop he))
  refine ⟨h1, h2, ?_⟩
  have hN : ((putTask B.s.tasks ti T').map (·.id)).Nodup := by
    rw [putTask, map_id_set hid]
    exact hB.2.2
  have hf : (taskIndex (putTask B.s.tasks ti T') T'.id).2 = true := by
    have := C5Frames.taskIndex_nodup hN (by simpa [putTask] using hti)
    rw [putTask, getD_set_self_proof hti] at this
    rw [putTask, this]
  have := C5Reach.ids_enter (st := { B with s.tasks := putTask B.s.tasks ti T' }) (t := T') (mb := mb) (c := c)
    (reason := reason) (n := ended) hf hN
  unfold C5Frames.DistinctTasks
  simp only [C5Reach.ids] at this
  rw [this]
  exact hN

/-- An entry within a change keeps the invariant: the ids the change mints before it keep the counter at or above 0
(`counter`), and the ids it mints are the change's. -/
theorem entry_inv (st B out : Stepping) (ti : Nat) (T' : Task) (hti : ti < B.s.tasks.length)
    (hid : (B.s.tasks.getD ti default).id = T'.id) (hB : AgentInvBut B.s T'.id) (mb : Bool) (c : Handoff)
    (reason : String) (ended : Notice) (h0 : 0 ≤ st.s.lastEffect.toInt)
    (hready : (retroHoldOf B.s T').2 = false → childrenHold B T' ended.phase = false → FreeEntryReady B T')
    (hretroReady : (retroHoldOf B.s T').2 = true → EntryFreeOfChildren B T')
    (hchildrenWait : (retroHoldOf B.s T').2 = false → childrenHold B T' ended.phase = true →
      T'.wait = WaitAgent → grouped T' = false)
    (hRetro : ∀ r ∈ (enter { B with s.tasks := putTask B.s.tasks ti T' } T' mb c reason ended).s.openRuns,
      r.retroOpen = true → r.task = T'.id → isStepPlace T' r.place = false)
    (g1 : ProgressEntry.Grows st B)
    (g2 : ProgressEntry.Grows (enter { B with s.tasks := putTask B.s.tasks ti T' } T' mb c reason ended) out)
    (hids : IdsPositive out.effects) :
    AgentInv (enter { B with s.tasks := putTask B.s.tasks ti T' } T' mb c reason ended).s := by
  have g1' : ProgressEntry.Grows B (enter { B with s.tasks := putTask B.s.tasks ti T' } T' mb c reason ended) :=
    (ProgressEntry.grows_putTask B ti T').trans (ProgressEntry.grows_enter _ _ _ _ _ _)
  have hE := idsPositive_of_grows g2 hids
  exact move_entry_inv B ti T' hti hid hB mb c reason ended (counter g1 h0 (idsPositive_of_grows g1' hE))
    hready hretroReady hchildrenWait hRetro hE

/-- Letting a running task through the gate does not change the fields its next entry reads. -/
private theorem passAttested_entryReads {st : Stepping} {ti : Nat} (hi : ti < st.s.tasks.length)
    (hr : (st.s.tasks.getD ti default).state = TaskRunning) (h : (passAttested st ti).1 = false) :
    let s := (passAttested st ti).2.s
    (s.tasks.getD ti default).state = TaskRunning ∧
    (s.tasks.getD ti default).agentHeldByChildren = (st.s.tasks.getD ti default).agentHeldByChildren ∧
    s.childrenWait.owner = st.s.childrenWait.owner ∧
    (s.tasks.getD ti default).line = (st.s.tasks.getD ti default).line := by
  let t := (SettleFrame.passRecorded st ti).1
  let B := { st with s.tasks := putTask st.s.tasks ti t }
  have hLike := passRecorded_like st ti
  have ht : t.state = TaskRunning := hLike.2.2.2.2.1.trans hr
  have hFlag : t.agentHeldByChildren = (st.s.tasks.getD ti default).agentHeldByChildren := hLike.2.2.2.2.2.1
  have hget : B.s.tasks.getD ti default = t := getD_set_self_proof hi
  obtain ⟨hm, hlen⟩ := ProgressEntry.mergeAttested_task B ti (by
    rw [hget, ht]
    exact Ne.symm passed_ne_running)
  have hmR : ((mergeAttested B ti).2.s.tasks.getD ti default).state = TaskRunning := by
    rw [hm, hget, ht]
  have hmF : ((mergeAttested B ti).2.s.tasks.getD ti default).agentHeldByChildren =
      (st.s.tasks.getD ti default).agentHeldByChildren := by rw [hm, hget, hFlag]
  have hmLine : ((mergeAttested B ti).2.s.tasks.getD ti default).line = (st.s.tasks.getD ti default).line := by
    rw [hm, hget]
    exact hLike.2.1
  have hmQ : (mergeAttested B ti).2.s.childrenWait.owner = st.s.childrenWait.owner := by
    obtain ⟨_, _, _, he⟩ := mergeAttested_gate B ti
    rw [he]
    rfl
  have hmL : ti < (mergeAttested B ti).2.s.tasks.length := by
    rw [hlen, show B.s.tasks.length = st.s.tasks.length from List.length_set]
    exact hi
  dsimp only
  revert h
  rw [SettleFrame.passAttested_eq, SettleFrame.recordThen_eq, SettleFrame.passGate_eq]
  have hB : { st with s.tasks := putTask st.s.tasks ti (SettleFrame.passRecorded st ti).1 } = B := rfl
  rw [hB]
  generalize mergeAttested B ti = M at hmR hmF hmQ hmL hmLine ⊢
  split
  · split
    · simp
    · split
      · intro _
        rw [getD_set_self_proof hmL]
        exact ⟨hmR, hmF, hmQ, hmLine⟩
      · exact fun _ => ⟨hmR, hmF, hmQ, hmLine⟩
  · split
    · intro _
      rw [getD_set_self_proof hi]
      exact ⟨ht, hFlag, rfl, hLike.2.1⟩
    · exact fun _ => ⟨hr, rfl, rfl, rfl⟩

end StartAgentMove

/-- A move on keeps the invariant: under a member's report it marks the group reported; else the pass recorded, the
task held at the merge's gate (its wait for the attestation keeps the invariant), ended, or entered at its next place.
-/
theorem moveOn_keeps_from (st : Stepping) (ti : Nat) (carried : Handoff) (ended : Notice) (worked : StepRecord)
    (hti : ti < st.s.tasks.length) (hrun : (st.s.tasks.getD ti default).state = TaskRunning)
    (hChildren : EntryFreeOfChildren st (st.s.tasks.getD ti default))
    (hRetro : HeldRelease.RetroOpenOffStepPlaces st.s)
    (h : AgentInvBut st.s (st.s.tasks.getD ti default).id)
    (hUnchanged : st.group ≠ none ∨ (st.s.tasks.getD ti default).wait = WaitAttestation → AgentInv st.s)
    (h0 : 0 ≤ st.s.lastEffect.toInt)
    (hids : IdsPositive (moveOn st ti carried ended worked).effects) :
    AgentInv (moveOn st ti carried ended worked).s := by
  have hP := passAttested_keeps st ti hti hrun h (fun hw => hUnchanged (Or.inr hw))
  have hG := ProgressEntry.grows_passAttested st ti
  have hW (hf : (passAttested st ti).1 = false) :
      ((passAttested st ti).2.s.tasks.getD ti default).wait = "" := (passAttested_through hti hf).2.1
  have hR := passAttested_entryReads hti hrun
  have hRuns := Rf.passAttested (ti := ti)
    (show Rf st.s.openRuns st.s.generation st from ⟨List.Sublist.refl _, rfl⟩)
  revert hids
  unfold moveOn
  dsimp only [Id.run, pure, bind]
  split
  · rename_i g hg
    intro _
    exact hUnchanged (Or.inl (by rw [hg]; simp))
  generalize passAttested st ti = p at hP hG hW hR hRuns ⊢
  obtain ⟨held, st1⟩ := p
  cases held
  · obtain ⟨hB, hA⟩ := hP.2 rfl
    try dsimp only at hB hA hG
    simp only [Bool.false_eq_true, ↓reduceIte]
    have hl1 : ti < st1.s.tasks.length := by rw [hA.1]; exact hti
    have hid1 : (st1.s.tasks.getD ti default).id = (st.s.tasks.getD ti default).id := hA.2.1 ti
    rw [← hid1] at hB
    have hwT := hW rfl
    obtain ⟨hrT, hFlag, hOwner, hLine⟩ := hR rfl
    generalize hT : st1.s.tasks.getD ti default = T at hB hwT hrT hFlag hLine ⊢
    have hB2 : AgentInvBut (mootOwed st1 (fun o => o.task == T.id && o.place == T.«at») Core.NoLongerWanted).s T.id :=
      mootOwed_keeps_but _ _ _ _ (fun o ho => by
        simp only [Bool.and_eq_true, beq_iff_eq] at ho
        exact ho.1) hB
    have hMt := C5Reach.mootOwed_tasks st1 (fun o => o.task == T.id && o.place == T.«at») Core.NoLongerWanted
    have hG2 := hG.trans
      (ProgressEntry.grows_mootOwed st1 (fun o => o.task == T.id && o.place == T.«at») Core.NoLongerWanted)
    have hMReads : let s := (mootOwed st1
        (fun o => o.task == T.id && o.place == T.«at») Core.NoLongerWanted).s
        s.childrenWait.owner = st1.s.childrenWait.owner := by
      rw [mootOwed_eq]
      rfl
    have hRuns2 := Rf.mootOwed
      (m := fun o => o.task == T.id && o.place == T.«at») (by_ := Core.NoLongerWanted) hRuns
    generalize mootOwed st1 (fun o => o.task == T.id && o.place == T.«at») Core.NoLongerWanted =
      st2 at hB2 hMt hG2 hMReads hRuns2 ⊢
    have hl2 : ti < st2.s.tasks.length := by rw [hMt]; exact hl1
    have hT2 : st2.s.tasks.getD ti default = T := by rw [hMt, hT]
    have hFree (hn : st2.s.childrenWait.owner ≠ "") : st2.s.childrenWait.owner ≠ T.id := by
      intro he
      apply hChildren.2 ((hMReads.trans hOwner) ▸ hn)
      rw [← hid1, hT, ← hOwner, ← hMReads]
      exact he
    have hFlag2 : T.agentHeldByChildren = false := hFlag.trans hChildren.1
    have hOldId : (st.s.tasks.getD ti default).id = T.id := hid1.symm.trans (congrArg Task.id hT)
    have hRetroT (r : OpenRun) (hr : r ∈ st2.s.openRuns) (hf : r.retroOpen = true) (ht : r.task = T.id) :
        isStepPlace T r.place = false :=
      (isStepPlace_congr hLine _).trans (hRetro r (hRuns2.1.subset hr) hf _ (getD_mem_of_lt hti)
        (hOldId.trans ht.symm))
    split
    · intro _
      exact keeps_emit _ ((fixed_tellEnded _ _).keeps
        (finish_keeps st2 ti { T with state := doneState st2.s T } hl2 (by rw [hT2]) hB2
          (by unfold doneState; split <;> simp) hwT hFlag2 hFree hRetroT))
    · intro hids
      exact keeps_emit _ (entry_inv st st2 _ ti { T with «at» := T.«at» + 1 } hl2 (by rw [hT2]) hB2 false carried ""
        ended h0 (fun _ _ => ⟨hrT, hwT, hFlag2, hFree⟩) (fun _ => ⟨hFlag2, hFree⟩)
        (fun _ _ => no_waitAgent_of_empty hwT)
        (move_entry_retroPlaces_of hRetro hRuns2.1 (getD_mem_of_lt hti) hOldId hLine.symm)
        hG2 (ProgressEntry.grows_emit _ _) hids)
  · simp only [↓reduceIte]
    split
    · intro _
      exact keeps_emit _ (hP.1 rfl)
    · intro _
      exact hP.1 rfl

theorem moveOn_keeps (st : Stepping) (ti : Nat) (carried : Handoff) (ended : Notice) (worked : StepRecord)
    (hti : ti < st.s.tasks.length) (hrun : (st.s.tasks.getD ti default).state = TaskRunning)
    (h : AgentInv st.s) (h0 : 0 ≤ st.s.lastEffect.toInt)
    (hids : IdsPositive (moveOn st ti carried ended worked).effects) :
    AgentInv (moveOn st ti carried ended worked).s :=
  moveOn_keeps_from st ti carried ended worked hti hrun
    (child_entry_facts h (getD_mem_of_lt hti) (by rw [hrun]; decide))
    h.1.retroPlaces (h.but _) (fun _ => h) h0 hids

/-! ## The returns -/

namespace StartAgentMove

/-- The input `id` as `returnInput` writes it: at `place`, running, its wait left, its count of returns raised. -/
def returnedTask (st : Stepping) (id : String) (place : Int64) : Task :=
  { st.s.tasks.getD (taskIndex st.s.tasks id).1 default with
    «at» := place, state := TaskRunning, wait := "",
    pass := (st.s.tasks.getD (taskIndex st.s.tasks id).1 default).pass + 1 }

/-- `returnInput`'s entry of the returned input, moved back. -/
def returnEntered (st : Stepping) (id : String) (place : Int64) (carried : Handoff) : Stepping :=
  enter { st with s.tasks := putTask st.s.tasks (taskIndex st.s.tasks id).1 (returnedTask st id place) }
    (returnedTask st id place) true carried "" default

theorem returnInput_unfold (st : Stepping) (id : String) (place : Int64) (why : FailedInput) (carried : Handoff) :
    returnInput st id place why carried =
      let q := leftFrom st (st.s.tasks.getD (taskIndex st.s.tasks id).1 default) place
      markAgentWait { returnEntered q id place carried with
        effects := oweFailedFrom (returnEntered q id place carried).effects q.effects.length id place why }
        q.effects.length id place why := by
  unfold returnInput returnEntered returnedTask
  simp only [Id.run_bind, Id.run_pure, markAgentWait, markStep, C5Reach.leftFrom_tasks]

private def eraseWaitFailure (w : AgentWaiter) : AgentWaiter := { w with start.failed := default }

/-- The failure carried by a held start is not part of its validity, reservation, or position in the queue. -/
private theorem waitFailure_keeps {s : State} {ws : List AgentWaiter} (h : AgentInv s)
    (hQueue : ws.map eraseWaitFailure = s.agentWaiters.map eraseWaitFailure) :
    AgentInv { s with agentWaiters := ws } := by
  let out := { s with agentWaiters := ws }
  have old {w : AgentWaiter} (hw : w ∈ ws) : ∃ v ∈ s.agentWaiters, eraseWaitFailure w = eraseWaitFailure v := by
    have hm : eraseWaitFailure w ∈ s.agentWaiters.map eraseWaitFailure := by
      rw [← hQueue]; exact List.mem_map_of_mem hw
    obtain ⟨v, hv, he⟩ := List.mem_map.1 hm
    exact ⟨v, hv, he.symm⟩
  have new {v : AgentWaiter} (hv : v ∈ s.agentWaiters) : ∃ w ∈ ws, eraseWaitFailure w = eraseWaitFailure v := by
    have hm : eraseWaitFailure v ∈ ws.map eraseWaitFailure := by
      rw [hQueue]; exact List.mem_map_of_mem hv
    exact List.mem_map.1 hm
  have hValid {w v : AgentWaiter} (he : eraseWaitFailure w = eraseWaitFailure v) :
      invalidAgentWait out w = invalidAgentWait s v := congrArg (invalidAgentWait s) he
  have hAt (id : String) (p : Int64) :
      (∃ w ∈ out.agentWaiters, w.task = id ∧ w.place = p ∧ invalidAgentWait out w = "") ↔
      ∃ v ∈ s.agentWaiters, v.task = id ∧ v.place = p ∧ invalidAgentWait s v = "" := by
    constructor
    · rintro ⟨w, hw, ht, hp, hv⟩
      obtain ⟨v, hm, he⟩ := old hw
      exact ⟨v, hm, (congrArg AgentWaiter.task he).symm.trans ht,
        (congrArg AgentWaiter.place he).symm.trans hp, (hValid he).symm.trans hv⟩
    · rintro ⟨v, hv, ht, hp, hpv⟩
      obtain ⟨w, hm, he⟩ := new hv
      exact ⟨w, hm, (congrArg AgentWaiter.task he).trans ht,
        (congrArg AgentWaiter.place he).trans hp, (hValid he).trans hpv⟩
  have hKey (t : Task) (p : Int64) : LiveKey out t p ↔ LiveKey s t p := by
    simp only [LiveKey, LiveTask, MemberWaitsAt, MemberLive, hAt, show out.owed = s.owed from rfl,
      show out.generation = s.generation from rfl, show out.openRuns = s.openRuns from rfl]
  have hClear (w : AgentWaiter) :
      HeldRelease.RevivableAfterTaskWaitClear out w = HeldRelease.RevivableAfterTaskWaitClear s (eraseWaitFailure w) := rfl
  have hPair (R : AgentWaiter → AgentWaiter → Prop)
      (hR : ∀ w v, R (eraseWaitFailure w) (eraseWaitFailure v) ↔ R w v)
      (hp : s.agentWaiters.Pairwise R) : ws.Pairwise R := by
    have hm : (s.agentWaiters.map eraseWaitFailure).Pairwise R :=
      List.pairwise_map.2 (hp.imp fun {w v} hv => (hR w v).2 hv)
    rw [← hQueue] at hm
    exact (List.pairwise_map.1 hm).imp fun {w v} hv => (hR w v).1 hv
  have hClauses : SnapshotMemberClauses out := by
    obtain ⟨ha, ⟨hu, hc⟩, hUnique, hn, hWait, hChild, hOwner⟩ := h.1.members
    refine ⟨ha, ⟨?_, ?_⟩, ?_, hn, hWait, hChild, hOwner⟩
    · intro w hw hl t ht hs o ho hTask hPlace
      obtain ⟨v, hm, he⟩ := old hw
      have hT : w.task = v.task := congrArg AgentWaiter.task he
      have hP : w.place = v.place := congrArg AgentWaiter.place he
      exact hu v hm ((hValid he).symm.trans hl) t (hT ▸ ht) (hP ▸ hs) o ho (hTask.trans hT) (hPlace.trans hP)
    · intro w hw hl o ho hTask hPlace
      obtain ⟨v, hm, he⟩ := old hw
      exact hc v hm (by rw [hClear, he] at hl; exact hl) o ho
        (hTask.trans (congrArg AgentWaiter.task he)) (hPlace.trans (congrArg AgentWaiter.place he))
    · unfold HeldRelease.CurrentOwnedKeysUnique at hUnique ⊢
      rw [HeldRelease.pairwise_filter_iff] at hUnique ⊢
      change ws.Pairwise _
      exact hPair _ (fun _ _ => Iff.rfl) hUnique
  refine ⟨RunningSnapshot.of_parts h.1.1 h.1.2.1 ?_ ?_ ?_ ?_ hClauses h.1.retroPlaces, ?_, h.2.2⟩
  · exact fun t ht p hk hr => h.1.2.2.1 t ht p ((hKey t p).1 hk) hr
  · intro a ha
    obtain ⟨hc, t, ht, hid, hn, hRow⟩ := h.1.rows a ha
    refine ⟨hc, t, ht, hid, hn, ?_⟩
    simpa only [hKey, StandingMemberRow, hAt] using hRow
  · intro a ha
    obtain ⟨t, ht, hid, hs⟩ := h.1.stands a ha
    exact ⟨t, ht, hid, by simpa only [hAt] using hs⟩
  · intro w hw
    obtain ⟨v, hv, he⟩ := old hw
    exact fun hz => h.1.owned v hv ((congrArg AgentWaiter.episode he).symm.trans hz)
  · intro a ha b hb hab hca hcb hla hlb
    exact h.2.1 a ha b hb hab hca hcb
      (by simpa only [LiveKeyId, hKey, show out.tasks = s.tasks from rfl] using hla)
      (by simpa only [LiveKeyId, hKey, show out.tasks = s.tasks from rfl] using hlb)

private theorem setAgentWaitFailure_keeps (st : Stepping) (ep : Core.EffectID) (f : FailedInput)
    (h : AgentInv st.s) : AgentInv (setAgentWaitFailure st ep f).s := by
  rcases ProgressEntry.failure_spec st ep f with he | ⟨j, w, hw, _, he⟩
  · rwa [he]
  rw [he]
  apply waitFailure_keeps h
  rw [List.map_set]
  have hW : (st.s.agentWaiters.map eraseWaitFailure).getD j default = eraseWaitFailure w := by
    simp only [List.getD_eq_getElem?_getD, List.getElem?_map, hw, Option.map_some, Option.getD_some]
  change (st.s.agentWaiters.map eraseWaitFailure).set j (eraseWaitFailure w) = _
  rw [← hW, C5Frames.set_getD_self]

private theorem markAgentWait_keeps (q : Stepping) (from_ : Nat) (id : String) (place : Int64)
    (why : FailedInput) (h : AgentInv q.s) : AgentInv (markAgentWait q from_ id place why).s := by
  unfold markAgentWait
  refine forIn_invariant _ _ _ (fun r : Stepping => AgentInv r.s) h ?_
  intro e r hr
  simp only [markStep]
  split
  · split
    · exact setAgentWaitFailure_keeps _ _ _ hr
    · exact hr
  · exact hr

/-- Failure details do not affect whether a held start remains valid. -/
theorem setAgentWaitFailure_waits (st : Stepping) (ep : Core.EffectID) (f : FailedInput) (u : Task)
    (h : MemberWaitsAt st.s u) : MemberWaitsAt (setAgentWaitFailure st ep f).s u := by
  rcases ProgressEntry.failure_spec st ep f with he | ⟨j, w, hj, -, he⟩
  · rwa [he]
  rw [he]
  obtain ⟨y, hy, h1, h2, h3⟩ := h
  obtain ⟨_, hjw⟩ := List.getElem?_eq_some_iff.mp hj
  obtain ⟨k, hk, rfl⟩ := List.mem_iff_getElem.mp hy
  have hv : ∀ x : AgentWaiter, invalidAgentWait { st.s with agentWaiters := st.s.agentWaiters.set j
      { w with start.failed := f } } x = invalidAgentWait st.s x := fun x => invalidAgentWait_congr rfl rfl rfl x
  by_cases hkj : k = j
  · subst hkj
    refine ⟨{ w with start.failed := f }, List.mem_iff_getElem?.mpr ⟨k, List.getElem?_set_self hk⟩, ?_⟩
    rw [hjw] at h1 h2 h3
    exact ⟨h1, h2, by rw [hv, ProgressEntry.invalidAgentWait_failed]; exact h3⟩
  · refine ⟨_, List.mem_iff_getElem?.mpr ⟨k, ?_⟩, h1, h2, by rw [hv]; exact h3⟩
    rw [List.getElem?_set_ne (Ne.symm hkj)]
    exact List.getElem?_eq_getElem hk

/-- The search for a failed input's held start keeps the task's wait valid. -/
theorem markAgentWait_waits (q : Stepping) (from_ : Nat) (id : String) {place : Int64} (why : FailedInput) (u : Task)
    (h : MemberWaitsAt q.s u) : MemberWaitsAt (markAgentWait q from_ id place why).s u := by
  unfold markAgentWait
  refine forIn_invariant _ _ _ (fun r : Stepping => MemberWaitsAt r.s u) h ?_
  intro e r hr
  simp only [markStep]
  split
  · split
    · exact setAgentWaitFailure_waits _ _ _ _ hr
    · exact hr
  · exact hr

/-- A loop's passes only add effects: so does the loop. -/
theorem loop_grows {α : Type} (f : α → Stepping → Id (ForInStep Stepping))
    (hg : ∀ a b, ProgressEntry.Grows b (ForInStep.run (f a b))) (l : List α) (b : Stepping) :
    ProgressEntry.Grows b (forIn l b f) :=
  forIn_invariant l b f (fun r => ProgressEntry.Grows b r) (ProgressEntry.Grows.refl b) fun a r hr => hr.trans (hg a r)

/-- A loop whose every pass only adds effects, and keeps the invariant and `Q` under the id contract at each element
of the list that meets `A`, keeps them. -/
theorem loop_keeps_with {α : Type} (f : α → Stepping → Id (ForInStep Stepping)) (A : α → Prop) (Q : Stepping → Prop)
    (hg : ∀ a b, ProgressEntry.Grows b (ForInStep.run (f a b)))
    (hk : ∀ a b, A a → Q b → AgentInv b.s → 0 ≤ b.s.lastEffect.toInt → IdsPositive (ForInStep.run (f a b)).effects →
      Q (ForInStep.run (f a b)) ∧ AgentInv (ForInStep.run (f a b)).s) :
    ∀ (l : List α) (b : Stepping), (∀ a ∈ l, A a) → Q b → AgentInv b.s → 0 ≤ b.s.lastEffect.toInt →
      IdsPositive (forIn l b f).effects → Q (forIn l b f) ∧ AgentInv (forIn l b f).s
  | [], _, _, hq, h, _, _ => ⟨hq, h⟩
  | a :: l, b, hA, hq, h, h0, hids => by
    have hstep := hk a b (hA a List.mem_cons_self) hq h h0
    have hgr := hg a b
    rw [List.forIn_cons] at hids ⊢
    cases hfa : f a b with
    | done b' =>
      simp only [hfa, ForInStep.run, Id.run_bind, Id.run_pure, id_pure, id_run] at hids hstep ⊢
      exact hstep hids
    | yield b' =>
      simp only [hfa, ForInStep.run, Id.run_bind, Id.run_pure, id_pure, id_run] at hids hstep hgr ⊢
      have hb' : IdsPositive b'.effects := idsPositive_of_grows (loop_grows f hg l b') hids
      obtain ⟨hq', h'⟩ := hstep hb'
      exact loop_keeps_with f A Q hg hk l b' (fun x hx => hA x (List.mem_cons_of_mem _ hx)) hq' h'
        (counter hgr h0 hb') hids

/-- A loop whose every pass only adds effects and keeps the invariant under the id contract keeps it. -/
theorem loop_keeps {α : Type} (f : α → Stepping → Id (ForInStep Stepping))
    (hg : ∀ a b, ProgressEntry.Grows b (ForInStep.run (f a b)))
    (hk : ∀ a b, AgentInv b.s → 0 ≤ b.s.lastEffect.toInt → IdsPositive (ForInStep.run (f a b)).effects →
      AgentInv (ForInStep.run (f a b)).s)
    (l : List α) (b : Stepping) (h : AgentInv b.s) (h0 : 0 ≤ b.s.lastEffect.toInt)
    (hids : IdsPositive (forIn l b f).effects) : AgentInv (forIn l b f).s :=
  (loop_keeps_with f (fun _ => True) (fun _ => True) hg (fun a b _ _ h h0 hids => ⟨trivial, hk a b h h0 hids⟩) l b
    (fun _ _ => trivial) trivial h h0 hids).2

end StartAgentMove

/-- A return of the input `id` to `place` keeps the invariant: a move's entry, then only the held starts change. -/
theorem returnInput_keeps (st : Stepping) (id : String) (place : Int64) (why : FailedInput) (carried : Handoff)
    (hlt : (taskIndex st.s.tasks id).1 < st.s.tasks.length)
    (hNotAwaiting : (st.s.tasks.getD (taskIndex st.s.tasks id).1 default).state ≠ TaskAwaitingChildren)
    (h : AgentInv st.s) (h0 : 0 ≤ st.s.lastEffect.toInt)
    (hids : IdsPositive (returnInput st id place why carried).effects) :
    AgentInv (returnInput st id place why carried).s := by
  obtain ⟨hFlag, hOwner⟩ := child_entry_facts h (getD_mem_of_lt hlt) hNotAwaiting
  have g1 := ProgressEntry.grows_leftFrom st (st.s.tasks.getD (taskIndex st.s.tasks id).1 default) place
  revert hids
  rw [returnInput_unfold]
  dsimp only
  have hq := leftFrom_keeps_but st (st.s.tasks.getD (taskIndex st.s.tasks id).1 default) place
    (h.but (st.s.tasks.getD (taskIndex st.s.tasks id).1 default).id)
  have hqt := C5Reach.leftFrom_tasks st (st.s.tasks.getD (taskIndex st.s.tasks id).1 default) place
  have hqo : (leftFrom st (st.s.tasks.getD (taskIndex st.s.tasks id).1 default) place).s.childrenWait.owner =
      st.s.childrenWait.owner := by
    unfold leftFrom
    split
    · rw [mootOwed_eq] <;> rfl
    · rfl
  have hOpen := Rf.leftFrom (t := st.s.tasks.getD (taskIndex st.s.tasks id).1 default) (d := place)
    (show Rf st.s.openRuns st.s.generation st from ⟨List.Sublist.refl _, rfl⟩)
  generalize leftFrom st (st.s.tasks.getD (taskIndex st.s.tasks id).1 default) place = q at hq hqt hqo g1 hOpen ⊢
  intro hids
  have hlt' : (taskIndex q.s.tasks id).1 < q.s.tasks.length := by rw [hqt]; exact hlt
  have g2 : ProgressEntry.Grows (returnEntered q id place carried)
      (markAgentWait { returnEntered q id place carried with
        effects := oweFailedFrom (returnEntered q id place carried).effects q.effects.length id place why }
        q.effects.length id place why) :=
    (ProgressEntry.fr_oweFailed _ _ _ _).2.trans (ProgressEntry.grows_markAgentWait _ _ _ _)
  have hReady : FreeEntryReady q (returnedTask q id place) := by
    refine ⟨rfl, rfl, ?_, ?_⟩
    · change (q.s.tasks.getD (taskIndex q.s.tasks id).1 default).agentHeldByChildren = false
      rwa [hqt]
    · intro hn he
      change q.s.childrenWait.owner = (q.s.tasks.getD (taskIndex q.s.tasks id).1 default).id at he
      rw [hqo] at hn
      rw [hqo, hqt] at he
      exact hOwner hn he
  have hEk : AgentInv (returnEntered q id place carried).s :=
    entry_inv st q _ _ (returnedTask q id place) hlt' (by rfl) (by rw [hqt]; exact hq) true carried "" default
      h0 (fun _ _ => hReady) (fun _ => hReady.2.2) (fun _ _ => no_waitAgent_of_empty rfl)
      (move_entry_retroPlaces_of h.1.retroPlaces hOpen.1 (getD_mem_of_lt hlt)
        (by simp only [returnedTask, hqt]) (by simp only [returnedTask, hqt]))
      g1 g2 hids
  exact markAgentWait_keeps { returnEntered q id place carried with
    effects := oweFailedFrom (returnEntered q id place carried).effects q.effects.length id place why }
    q.effects.length id place why hEk

theorem default_not_revocable : revocable (default : Task) = false := by
  decide

/-- An input the return does not skip stands at an index of the list: past the list, the default task is not
revocable. -/
theorem index_lt_of_kept {l : List Task} {i : Nat}
    (h : ¬ ((!revocable (l.getD i default) || lastImplementation (l.getD i default) == 0) = true)) :
    i < l.length := by
  refine Classical.byContradiction fun hge => h ?_
  have hd : l.getD i default = default := by
    rw [List.getD_eq_getElem?_getD, List.getElem?_eq_none (by omega), Option.getD_none]
  rw [hd]
  simp [default_not_revocable]

private theorem not_awaiting_of_return_kept {t : Task}
    (h : ¬ ((!revocable t || lastImplementation t == 0) = true)) : t.state ≠ TaskAwaitingChildren := by
  intro hState
  exact h (by simp [revocable, stepsPassed, hState])

/-- `returnInputStep` only adds effects. -/
theorem grows_returnInputStep (q : Stepping) (t : Task) (row : Row) (carried : Handoff) (id : String) :
    ProgressEntry.Grows q (returnInputStep q t row carried id) := by
  by_cases hc : (!revocable (q.s.tasks.getD (taskIndex q.s.tasks id).1 default) ||
      lastImplementation (q.s.tasks.getD (taskIndex q.s.tasks id).1 default) == 0) = true
  · rw [returnInputStep_skipped q t row carried id hc]
    exact ProgressEntry.Grows.refl _
  · rw [← returnInput_returnInputStep q t row carried id (Bool.of_not_eq_true hc)]
    exact ProgressEntry.grows_returnInput _ _ _ _ _

/-- `returnInputStep` keeps the invariant: it skips the input, or returns it (`returnInput_keeps`). -/
theorem returnInputStep_keeps (q : Stepping) (t : Task) (row : Row) (carried : Handoff) (id : String)
    (h : AgentInv q.s) (h0 : 0 ≤ q.s.lastEffect.toInt)
    (hids : IdsPositive (returnInputStep q t row carried id).effects) :
    AgentInv (returnInputStep q t row carried id).s := by
  by_cases hc : (!revocable (q.s.tasks.getD (taskIndex q.s.tasks id).1 default) ||
      lastImplementation (q.s.tasks.getD (taskIndex q.s.tasks id).1 default) == 0) = true
  · rw [returnInputStep_skipped q t row carried id hc]
    exact h
  · rw [← returnInput_returnInputStep q t row carried id (Bool.of_not_eq_true hc)] at hids ⊢
    exact returnInput_keeps _ _ _ _ _ (index_lt_of_kept hc) (not_awaiting_of_return_kept hc) h h0 hids

/-- The returns of the inputs of `ids` keep the invariant. -/
theorem returnInputs_keeps (st : Stepping) (ids : List String) (base : FailedInput) (carried : Handoff)
    (h : AgentInv st.s) (h0 : 0 ≤ st.s.lastEffect.toInt)
    (hids : IdsPositive (returnInputs st ids base carried).effects) :
    AgentInv (returnInputs st ids base carried).s := by
  unfold returnInputs at hids ⊢
  simp only [Id.run_bind] at hids ⊢
  refine StartAgentMove.loop_keeps _ ?_ ?_ ids st h h0 hids
  · intro id q
    by_cases hc : (!revocable (q.s.tasks.getD (taskIndex q.s.tasks id).1 default) ||
        lastImplementation (q.s.tasks.getD (taskIndex q.s.tasks id).1 default) == 0) = true
    · simp only [hc, ↓reduceIte]
      exact ProgressEntry.Grows.refl _
    · simp only [hc, Bool.false_eq_true, ↓reduceIte]
      exact ProgressEntry.grows_returnInput _ _ _ _ _
  · intro id q hq hq0 hqid
    by_cases hc : (!revocable (q.s.tasks.getD (taskIndex q.s.tasks id).1 default) ||
        lastImplementation (q.s.tasks.getD (taskIndex q.s.tasks id).1 default) == 0) = true
    · simp only [hc, ↓reduceIte] at hqid ⊢
      exact hq
    · simp only [hc, Bool.false_eq_true, ↓reduceIte] at hqid ⊢
      exact returnInput_keeps _ _ _ _ _ (index_lt_of_kept hc) (not_awaiting_of_return_kept hc) hq hq0 hqid

namespace StartAgentMove

/-! ## Changes that start nothing -/

/-- A live start stays live where its task keeps its state, hold, wait, id, place, line and reports taken,
the owed starts only shrink, and each held start of its earlier self stays held. -/
theorem live_of {X Y : State} {u u0 : Task} (hs : u.state = u0.state)
    (hh : u.agentHeldByChildren = u0.agentHeldByChildren) (hw : u.wait = u0.wait) (hi : u.id = u0.id)
    (ha : u.«at» = u0.«at») (hl : u.line = u0.line) (ht : u.groupTaken = u0.groupTaken)
    (ho : ∀ o ∈ Y.owed, o ∈ X.owed) (hW : MemberWaitsAt X u0 → MemberWaitsAt Y u)
    (h : LiveTask Y u) : LiveTask X u0 := by
  obtain ⟨h1, h2, hg, h3⟩ := h
  have hstep : stepAt u u.«at» = stepAt u0 u0.«at» := by unfold stepAt; rw [hl, ha]
  refine ⟨hs ▸ h1, hh ▸ h2, ?_, ?_⟩
  · rw [← grouped_congr hl ha, ← ha, show tookReport u0 u.«at» = tookReport u u.«at» by simp [tookReport, ht]]
    exact hg
  · rcases h3 with ⟨h3, h4⟩ | ⟨o, hoY, h4, h5, h6⟩
    · exact Or.inl ⟨hw ▸ h3, fun hX => h4 (hW hX)⟩
    · exact Or.inr ⟨o, ho o hoY, h4.trans hi, h5.trans ha, h6.trans (by rw [hstep])⟩

/-- A change that puts one task at index `i`, keeping its id, adds no occupant, owes nothing new and keeps the agent
queue and the generation, is calm where the task it puts is a live start only as the task it replaces was, read from
the same line, place and owner's retro. -/
theorem calm_set {X Y : State} {i : Nat} {T : Task} (ht : Y.tasks = X.tasks.set i T)
    (hid : (X.tasks.getD i default).id = T.id) (hk : Y.runningAgentsKnown = X.runningAgentsKnown)
    (ha : Y.ownArchitect = X.ownArchitect) (hr : Y.runningAgents = X.runningAgents)
    (ho : ∀ o ∈ Y.owed, o ∈ X.owed) (hq : Y.agentWaiters = X.agentWaiters) (hg : Y.generation = X.generation)
    (hd : (X.tasks.map (·.id)).Nodup)
    (hT : i < X.tasks.length → LiveTask Y T → Reserves Y T → ∃ u0 ∈ X.tasks, u0.id = T.id ∧ u0.line = T.line ∧
      u0.«at» = T.«at» ∧ u0.ownersRetro = T.ownersRetro ∧ LiveTask X u0) : Calm X Y := by
  refine ⟨hk, ha, hr, by rw [ht]; exact SettleFrame.map_id_set hid, ?_⟩
  intro u hu hl hres
  by_cases hi : i < X.tasks.length
  · rw [ht] at hu
    rcases set_cases hd hi hu with rfl | ⟨hx, hne⟩
    · exact hT hi hl hres
    · have hv : SameValidBut X Y T.id := SameValidBut.set hg ha ht hid
      refine ⟨u, hx, rfl, rfl, rfl, rfl, live_of rfl rfl rfl rfl rfl rfl rfl ho ?_ hl⟩
      rintro ⟨w, hwm, h1, h2, h3⟩
      exact ⟨w, by rw [hq]; exact hwm, h1, h2,
        by rw [hv w fun e => hne ((h1.symm.trans e).trans hid.symm)]; exact h3⟩
  · have hY : Y.tasks = X.tasks := by rw [ht, List.set_eq_of_length_le (by omega)]
    rw [hY] at hu
    refine ⟨u, hu, rfl, rfl, rfl, rfl, live_of rfl rfl rfl rfl rfl rfl rfl ho ?_ hl⟩
    rintro ⟨w, hwm, h1, h2, h3⟩
    exact ⟨w, by rw [hq]; exact hwm, h1, h2, by rw [invalidAgentWait_congr hg hY ha]; exact h3⟩

/-- A task held for a verifying starts nothing: it keeps its state, its hold and every start owed to it, and a held
task that is a live start was one before the hold, since the verifying wait is no empty wait. This frame restores the
old occupant list only to express the unchanged reads; the real write forgets the selected task's occupants. -/
theorem waitVerifying_calm (x : Stepping) (ti : Nat) :
    Calm x.s { (waitVerifying x ti).s with runningAgents := x.s.runningAgents } := by
  rcases waitVerifying_cases x ti with e | ⟨hold, e⟩
  · rw [e]
    exact Calm.refl _
  · rw [e]
    let old := x.s.tasks.getD ti default
    let new := { old with wait := WaitVerifying }
    let Y := { x.s with tasks := x.s.tasks.set ti new }
    change Calm x.s Y
    have hids : Y.tasks.map (·.id) = x.s.tasks.map (·.id) := SettleFrame.map_id_set rfl
    have hvalid (w : AgentWaiter) : invalidAgentWait Y w = invalidAgentWait x.s w := by
      rw [← staleWait_eq, ← staleWait_eq]
      unfold staleWait
      have hg : Y.generation = x.s.generation := rfl
      rw [hg]
      by_cases hGen : w.generation = x.s.generation
      · have hNot : ¬ (w.generation ≠ x.s.generation) := fun hn => hn hGen
        rw [if_neg hNot, if_neg hNot]
        rw [taskWithId_eq Y, taskWithId_eq x.s, C5Frames.taskIndex_ids hids]
        by_cases hf : (taskIndex x.s.tasks w.task).2 = true
        · rw [if_pos hf, if_pos hf]
          let j := (taskIndex x.s.tasks w.task).1
          by_cases hj : j = ti
          · have hlt : ti < x.s.tasks.length := hj ▸ (C5Frames.taskIndex_found hf).1
            have hj' : (taskIndex x.s.tasks w.task).1 = ti := hj
            rw [hj', show Y.tasks.getD ti default = new from C5Frames.getD_set_self hlt]
            have hHold : old.state = TaskPassed ∨ old.state = TaskRunning ∧ old.wait = WaitAttestation := by
              simpa [holdable, old] using hold
            have hOwnOld : ¬ KeepsWaitAt old w.place := by
              intro hKeep
              rcases hHold with hp | ⟨_, hw⟩
              · rcases hKeep.2.2 with hs | hs | hs | hs
                · exact (by decide : TaskPassed ≠ TaskRunning) (hp.symm.trans hs)
                · exact (by decide : TaskPassed ≠ TaskAwaitingChildren) (hp.symm.trans hs)
                · exact (by decide : TaskPassed ≠ TaskHeldForChildren) (hp.symm.trans hs)
                · exact (by decide : TaskPassed ≠ TaskHeld) (hp.symm.trans hs)
              · exact (by decide : WaitAttestation ≠ WaitAgent) (hw.symm.trans hKeep.1)
            have hMemOld : ¬ memberStanding old w.place = true := by
              intro hs
              obtain ⟨hState, hw, _, _⟩ := memberStanding_parts hs
              rcases hHold with hp | ⟨_, hAtt⟩
              · rcases hState with hRun | hHeld
                · exact (by decide : TaskPassed ≠ TaskRunning) (hp.symm.trans hRun)
                · exact (by decide : TaskPassed ≠ TaskHeld) (hp.symm.trans hHeld)
              · exact (by decide : WaitAttestation ≠ "") (hAtt.symm.trans hw)
            have hOwnNew : ¬ KeepsWaitAt new w.place := fun he =>
              (by decide : WaitVerifying ≠ WaitAgent) he.1
            have hMemNew : ¬ memberStanding new w.place = true := fun he =>
              (by decide : WaitVerifying ≠ "") (memberStanding_parts he).2.1
            change (if tookReport new w.place = true ∨ ¬ (KeepsWaitAt new w.place ∨ memberStanding new w.place = true)
                then Core.EntrySuperseded else if ¬ WantsWait Y new w then Core.NoLongerWanted else "") =
              (if tookReport old w.place = true ∨ ¬ (KeepsWaitAt old w.place ∨ memberStanding old w.place = true)
                then Core.EntrySuperseded else if ¬ WantsWait x.s old w then Core.NoLongerWanted else "")
            exact (if_pos (Or.inr fun h => h.elim hOwnNew hMemNew)).trans
              (if_pos (Or.inr fun h => h.elim hOwnOld hMemOld)).symm
          · have hSame : Y.tasks.getD j default = x.s.tasks.getD j default := SettleFrame.getD_set_ne hj
            rw [hSame]
            rfl
        · rw [if_neg hf, if_neg hf]
      · rw [if_pos hGen, if_pos hGen]
    refine ⟨rfl, rfl, rfl, hids, ?_⟩
    intro u hu hl _
    change u ∈ x.s.tasks.set ti new at hu
    by_cases hti : ti < x.s.tasks.length
    · rcases List.mem_or_eq_of_mem_set hu with hx | rfl
      · refine ⟨u, hx, rfl, rfl, rfl, rfl, live_of (X := x.s) (Y := Y)
          rfl rfl rfl rfl rfl rfl rfl (fun _ h => h) ?_ hl⟩
        rintro ⟨w, hwm, h1, h2, h3⟩
        exact ⟨w, hwm, h1, h2, (hvalid w).trans h3⟩
      · refine ⟨old, ?_, rfl, rfl, rfl, rfl, ?_⟩
        · rw [show old = x.s.tasks[ti] from by simp [old, List.getD_eq_getElem?_getD, hti]]
          exact List.getElem_mem hti
        · obtain ⟨hs, hc, hg, ⟨hw, _⟩ | hO⟩ := hl
          · exact absurd hw (by decide : WaitVerifying ≠ "")
          · refine ⟨hs, hc, ?_, Or.inr hO⟩
            intro ho
            exact hg ((grouped_congr (u := new) (t := old) rfl rfl).trans ho)
    · rw [List.set_eq_of_length_le (by omega)] at hu
      refine ⟨u, hu, rfl, rfl, rfl, rfl, live_of (X := x.s) (Y := Y)
        rfl rfl rfl rfl rfl rfl rfl (fun _ h => h) ?_ hl⟩
      rintro ⟨w, hwm, h1, h2, h3⟩
      exact ⟨w, hwm, h1, h2, (hvalid w).trans h3⟩

/-- Holding a passed task or an attestation waiter for verification cannot affect another task's start. -/
theorem waitVerifying_keeps (x : Stepping) (ti : Nat) (h : AgentInv x.s) :
    AgentInv (waitVerifying x ti).s := by
  rcases waitVerifying_cases x ti with e | ⟨hold, e⟩
  · rwa [e]
  rw [e]
  let old := x.s.tasks.getD ti default
  let next := { old with wait := WaitVerifying }
  let out := { x.s with
    tasks := x.s.tasks.set ti next
    runningAgents := forgotten x.s.runningAgents old.id }
  rw [forget_runningAgents x old.id h.1.1]
  change AgentInv out
  by_cases hi : ¬ ti < x.s.tasks.length
  · have he : old = default := getD_out_of_range hi
    rw [show x.s.tasks.getD ti default = default from he] at hold
    exact ((by decide : holdable (default : Task) ≠ true) hold).elim
  have hi : ti < x.s.tasks.length := Decidable.not_not.mp hi
  have hOld : old ∈ x.s.tasks := getD_mem_of_lt hi
  have hHold : old.state = TaskPassed ∨ old.state = TaskRunning ∧ old.wait = WaitAttestation := by
    simpa [holdable, old] using hold
  have hChild := child_entry_facts h hOld (by
    intro he
    rcases hHold with hp | ⟨hr, _⟩
    · exact (by decide : TaskPassed ≠ TaskAwaitingChildren) (hp.symm.trans he)
    · exact (by decide : TaskRunning ≠ TaskAwaitingChildren) (hr.symm.trans he))
  have hB := h.but old.id
  have hF : EntryFrame x.s out ti old.id next :=
    ⟨h.2.2, hi, rfl, rfl, rfl, rfl, rfl, fun _ _ => Iff.rfl, SameWaitsBut.of_eq rfl _,
      SameValidBut.set rfl rfl rfl rfl⟩
  have hFR := hF.rowFrame rfl (fun _ _ => Iff.rfl) (fun _ _ => Iff.rfl) (fun _ _ hn => hn)
  have hAgents : EntryAgents x.s.runningAgents out.runningAgents old.id :=
    entryAgents_forgot rfl
  have hMasked : snapshotWithout out [old.id] = snapshotWithout x.s [old.id] := by
    have ht := congrArg State.tasks (snapshotWithout_setTask x.s ti next rfl)
    have ha :
        ((forgotten x.s.runningAgents old.id).filter fun a => ![old.id].contains a.task) =
          x.s.runningAgents.filter (fun a => ![old.id].contains a.task) := by
      unfold forgotten
      rw [List.filter_filter]
      apply List.filter_congr
      intro a _
      by_cases hi : a.task = old.id <;> simp [hi]
    simp only [out, snapshotWithout] at ht ⊢
    rw [ht, ha]
  have hChoice : taskWithId x.s old.id = some old := by
    rw [taskWithId_eq, C5Frames.taskIndex_nodup h.2.2 hi]
    rfl
  have hNoRow {a : AgentOccupant} (ha : a ∈ out.runningAgents) (hx : a.task = old.id) : False := by
    exact forgotten_none a ha hx
  have hNext : taskWithId out old.id = some next := by
    rw [taskWithId_eq, C5Frames.taskIndex_ids (C5Frames.map_id_set rfl), C5Frames.taskIndex_nodup h.2.2 hi]
    simp only [out, getD_set_self_proof hi]
    rfl
  have hOwnWait : next.wait ≠ "" := by decide
  have hMembers : SnapshotMemberClauses out := by
    refine memberClauses_restoreInactiveTask (hMasked.symm ▸ hB.1.2.2.2.2.2.2) ?_ ?_ ?_
    · intro t ht he p
      rw [hF.same ht he]
      exact Bool.eq_false_iff.2 (fun hm => hOwnWait (memberStanding_parts hm).2.1)
    · intro w hw hx hRev o ho hid
      have he := (HeldRelease.revivableAfterTaskWaitClear_iff (hx.symm ▸ hNext)).1 hRev
      rcases hHold with hp | ⟨_, hWait⟩
      · have hStanding := (memberStanding_parts he.2.2.2.2.1).1
        change old.state = TaskRunning ∨ old.state = TaskHeld at hStanding
        rcases hStanding with hS | hS
        · exact ((by decide : TaskPassed ≠ TaskRunning) (hp.symm.trans hS)).elim
        · exact ((by decide : TaskPassed ≠ TaskHeld) (hp.symm.trans hS)).elim
      · have hRevOld : HeldRelease.RevivableAfterTaskWaitClear x.s w :=
          (HeldRelease.revivableAfterTaskWaitClear_iff (hx.symm ▸ hChoice)).2
            ⟨he.1, he.2.1, by rw [hWait]; decide, he.2.2.2⟩
        exact h.1.members.2.1.2 w hw hRevOld o ho (hid.trans hx.symm)
    · intro t ht he
      rw [hF.same ht he]
      refine ⟨?_, ?_, ?_, fun hn he => (hChild.2 hn he).elim⟩
      · intro hw
        exact ((by decide : WaitVerifying ≠ WaitAgent) hw).elim
      · rintro ⟨a, ha, hx⟩
        exact (hNoRow ha hx).elim
      · intro ho
        cases hChild.1.symm.trans ho
  have hCover (p : Int64) (hl : LiveKey out next p) (hr : ReservesAt out next p) : False := by
    rcases hl with ⟨hp, hLive⟩ | hm
    · have hRes : Reserves out next := (reserves_iff_at out next).2 (hp ▸ hr)
      have hC := waitVerifying_calm x ti
      rw [e] at hC
      have hn : next ∈ out.tasks := by
        have hi' : ti < out.tasks.length := by change ti < (x.s.tasks.set ti next).length; rwa [List.length_set]
        have hAt : out.tasks.getD ti default = next := getD_set_self_proof hi
        exact hAt ▸ getD_mem_of_lt hi'
      obtain ⟨t, ht, hid, hLine, hAt, hRetro, hv⟩ := hC.live next hn hLive hRes
      have hT := C5Frames.eq_of_ids_nodup h.2.2 ht hOld hid
      subst t
      rcases hHold with hp | ⟨_, hw⟩
      · exact (by decide : TaskPassed ≠ TaskRunning) (hp.symm.trans hv.1)
      · obtain ⟨a, ha, haId, _⟩ := h.1.fwd.2.2 old hOld hv hRes
        have hMem := h.1.members
        have hw' := hMem.2.2.2.2.1 a ha old (by simp [haId, hChoice])
        exact (by decide : WaitAttestation ≠ "") (hw.symm.trans hw')
    · exact hOwnWait (memberStanding_parts hm.2.1).2.1
  obtain ⟨hS, hA⟩ := entered_keeps hF hFR hAgents hB.1 hB.2.1
    (fun p hl hr => (hCover p hl hr).elim) (fun _ ha he => (hNoRow ha he).elim)
    (fun _ ha he => (hNoRow ha he).elim) h.1.owned hMembers
    (retroPlaces_set h hi rfl rfl rfl (fun _ hr => hr)) (fun _ ha he => (hNoRow ha he).elim)
  exact ⟨hS, hA, by simpa only [out, C5Frames.map_id_set (x := next) rfl] using h.2.2⟩

end StartAgentMove

/-- A return of the failed inputs keeps the invariant: the task waits for its attestation, the inputs are told, and
each failed input that is revocable returns. -/
private theorem returnAttested_keeps_when (st : Stepping) (ti : Nat) (carried : Handoff) (hti : ti < st.s.tasks.length)
    (h : AgentInvBut st.s (st.s.tasks.getD ti default).id)
    (hWait : (st.s.tasks.getD ti default).wait = WaitAttestation → AgentInv st.s)
    (h0 : 0 ≤ st.s.lastEffect.toInt) (hreturned : (returnAttested st ti carried).1 = true)
    (hids : IdsPositive (returnAttested st ti carried).2.effects) : AgentInv (returnAttested st ti carried).2.s := by
  have hA := returnAttested_answers st ti carried
  by_cases hg : st.s.attests = false ∨ implements (st.s.tasks.getD ti default) = true ∨
      attestedInputs st.s (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at» = []
  · rw [hA.1 hg] at hreturned
    exact Bool.false_ne_true hreturned
  simp only [not_or, Bool.not_eq_false, Bool.not_eq_true] at hg
  obtain ⟨ha, himp, hin⟩ := hg
  by_cases hf : failedFor st ti = []
  · rw [hA.2.2 ha himp hin hf] at hreturned
    exact Bool.false_ne_true hreturned
  have hW : AgentInv (failedTells (waitAttestation st ti) (st.s.tasks.getD ti default) (toldFor st ti)).s := by
    unfold failedTells
    have hWaited : AgentInv (waitAttestation st ti).s := by
      by_cases hqw : (st.s.tasks.getD ti default).wait = WaitAttestation
      · exact waitAttestation_keeps st ti hti (hWait hqw)
      · exact newWaitAttestation_keeps st ti hti h (by simpa using hqw)
    refine C5Reach.forIn_keep (fun q : Stepping => AgentInv q.s) hWaited ?_
    intro _ _ q hq
    exact (fixed_tellInputHead _ _ _ _ _).keeps hq
  by_cases hv : aTaskVerifies st.s.tasks = true
  · rw [returnAttested_held_trace st ti carried ha himp hin hf hv]
    exact holdInputs_inv (fun q : Stepping => AgentInv q.s)
      (fun q i hq => waitVerifying_keeps q i hq) _ _ hW
  rw [returnAttested_input_trace st ti carried ha himp hin hf (by simpa using hv), returnInputTrace_loop] at hids ⊢
  have hWg : ProgressEntry.Grows st
      (failedTells (waitAttestation st ti) (st.s.tasks.getD ti default) (toldFor st ti)) := by
    unfold failedTells
    exact forIn_invariant _ _ _ (fun r : Stepping => ProgressEntry.Grows st r) (ProgressEntry.grows_waitAttestation st ti)
      fun _ r hr => hr.trans (ProgressEntry.fr_tellInputHead _ _ _ _ _).2
  let t := st.s.tasks.getD ti default
  let row := rowAt st.s.rows t.id t.«at» (stepAt t t.«at»).1.role
  let f : String → Stepping → Id (ForInStep Stepping) := fun id q =>
    pure (ForInStep.yield (returnInputStep q t row carried id))
  have hg (id : String) (q : Stepping) : ProgressEntry.Grows q (ForInStep.run (f id q)) :=
    grows_returnInputStep q t row carried id
  refine StartAgentMove.loop_keeps f hg ?_ _ _ hW
    (StartAgentMove.counter hWg h0 (StartAgentMove.idsPositive_of_grows (StartAgentMove.loop_grows f hg _ _) hids))
    hids
  intro id q hq hq0 hqid
  exact returnInputStep_keeps q t row carried id hq hq0 hqid

theorem returnAttested_keeps (st : Stepping) (ti : Nat) (carried : Handoff) (hti : ti < st.s.tasks.length)
    (h : AgentInv st.s) (h0 : 0 ≤ st.s.lastEffect.toInt)
    (hids : IdsPositive (returnAttested st ti carried).2.effects) : AgentInv (returnAttested st ti carried).2.s := by
  by_cases hr : (returnAttested st ti carried).1 = true
  · exact returnAttested_keeps_when st ti carried hti (h.but _) (fun _ => h) h0 hr hids
  · rw [C5Reach.returnAttested_false (Bool.eq_false_iff.2 hr)]
    exact h

/-- A fail's return keeps the invariant: under a member's report the group takes the fail; else the failed inputs
returned, or the task entered at the place it returns to. -/
theorem returnWork_keeps_from (st : Stepping) (ti : Nat) (returnTo : Int64) (carried : Handoff) (reason : String)
    (ended : Notice) (worked : StepRecord) (hti : ti < st.s.tasks.length)
    (hrun : (st.s.tasks.getD ti default).state = TaskRunning)
    (hChildren : EntryFreeOfChildren st (st.s.tasks.getD ti default))
    (hRetro : HeldRelease.RetroOpenOffStepPlaces st.s)
    (h : AgentInvBut st.s (st.s.tasks.getD ti default).id)
    (hUnchanged : st.group ≠ none ∨ (st.s.tasks.getD ti default).wait = WaitAttestation ∨
      returnPlace (st.s.tasks.getD ti default) returnTo = 0 → AgentInv st.s)
    (h0 : 0 ≤ st.s.lastEffect.toInt)
    (hids : IdsPositive (returnWork st ti returnTo carried reason ended worked).effects) :
    AgentInv (returnWork st ti returnTo carried reason ended worked).s := by
  have hR := returnAttested_keeps_when st ti carried hti h (fun hw => hUnchanged (Or.inr (Or.inl hw))) h0
  have hF := C5Reach.returnAttested_false (st := st) (ti := ti) (c := carried)
  revert hids
  unfold returnWork
  dsimp only [Id.run, pure, bind]
  split
  · rename_i g hg
    intro _
    exact hUnchanged (Or.inl (by rw [hg]; simp))
  generalize hra : returnAttested st ti carried = p at hR hF ⊢
  obtain ⟨returned, P⟩ := p
  cases returned
  · have hP : P = st := hF rfl
    subst hP
    simp only [Bool.false_eq_true, ↓reduceIte]
    split
    · rename_i hp
      intro _
      exact hUnchanged (Or.inr (Or.inr (beq_iff_eq.1 hp)))
    · intro hids
      let t := st.s.tasks.getD ti default
      let target := returnPlace t returnTo
      let b := leftFrom st t target
      let next := { t with wait := "", «at» := target, pass := t.pass + 1 }
      have hK : EntryFreeOfChildren b next := by
        refine ⟨hChildren.1, ?_⟩
        intro hn he
        change b.s.childrenWait.owner = t.id at he
        have hh : b.s.childrenWait.owner = st.s.childrenWait.owner := leftFrom_childrenOwner st t target
        exact hChildren.2 (hh ▸ hn) (hh.symm.trans he)
      exact keeps_emit _ (entry_inv st b _ ti next (by unfold b; rw [C5Reach.leftFrom_tasks]; exact hti)
        (by unfold b; rw [C5Reach.leftFrom_tasks]) (leftFrom_keeps_but _ _ _ h) true carried reason ended h0
        (fun _ _ => ⟨hrun, rfl, hK⟩) (fun _ => hK)
        (fun _ _ => no_waitAgent_of_empty rfl)
        (move_entry_retroPlaces_of hRetro
          (Rf.leftFrom (t := t) (d := target) (show Rf st.s.openRuns st.s.generation st from
            ⟨List.Sublist.refl _, rfl⟩)).1 (getD_mem_of_lt hti) rfl rfl)
        (ProgressEntry.grows_leftFrom _ _ _) (ProgressEntry.grows_emit _ _) hids)
  · simp only [↓reduceIte]
    split
    · intro hids
      exact keeps_emit _ (hR rfl (idsPositive_of_grows (ProgressEntry.grows_emit _ _) hids))
    · intro hids
      exact hR rfl hids

theorem returnWork_keeps (st : Stepping) (ti : Nat) (returnTo : Int64) (carried : Handoff) (reason : String)
    (ended : Notice) (worked : StepRecord) (hti : ti < st.s.tasks.length)
    (hrun : (st.s.tasks.getD ti default).state = TaskRunning) (h : AgentInv st.s)
    (h0 : 0 ≤ st.s.lastEffect.toInt) (hids : IdsPositive (returnWork st ti returnTo carried reason ended worked).effects) :
    AgentInv (returnWork st ti returnTo carried reason ended worked).s :=
  returnWork_keeps_from st ti returnTo carried reason ended worked hti hrun
    (child_entry_facts h (getD_mem_of_lt hti) (by rw [hrun]; decide))
    h.1.retroPlaces (h.but _) (fun _ => h) h0 hids

/-- A merge's end of a hold keeps the invariant: the task entered again at its place (`endHold`). -/
theorem endHold_keeps (st : Stepping) (ti : Nat) (reason : String) (worked : StepRecord)
    (hti : ti < st.s.tasks.length) (hrun : (st.s.tasks.getD ti default).state = TaskRunning)
    (hgroup : st.group = none) (h : AgentInv st.s) (h0 : 0 ≤ st.s.lastEffect.toInt)
    (hids : IdsPositive (endHold st ti reason worked).effects) : AgentInv (endHold st ti reason worked).s := by
  revert hids
  unfold endHold
  dsimp only [Id.run, pure, bind]
  simp only [hgroup, Option.isSome_none, Bool.false_eq_true, ↓reduceIte]
  intro hids
  have hK := child_entry_facts h (getD_mem_of_lt hti) (by rw [hrun]; decide)
  exact keeps_emit _ (entry_inv st st _ ti _ hti (by rfl) (h.but _) true default reason default h0
    (fun _ _ => ⟨hrun, rfl, hK⟩) (fun _ => hK) (fun _ _ => no_waitAgent_of_empty rfl)
    (move_entry_retroPlaces_of h.1.retroPlaces (List.Sublist.refl _) (getD_mem_of_lt hti) rfl rfl)
    (ProgressEntry.Grows.refl _) (ProgressEntry.grows_emit _ _) hids)

/-- A write of a task's passed head and of the loader's fact keeps the invariant: the task stays alike. -/
theorem keeps_passedHead (M : Stepping) (ti : Nat) (head : String) (flag : Bool) (h : AgentInv M.s) :
    AgentInv { M.s with
      tasks := putTask M.s.tasks ti
        { M.s.tasks.getD ti default with passedHead := head, passedHeadOnMain := flag } } := by
  exact keeps_likeAll (by exact ⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl⟩)
    (likeAll_set _ ti (t := { M.s.tasks.getD ti default with passedHead := head, passedHeadOnMain := flag })
      (Like.refl _)) h

/-- The end of a hold as work on main keeps the invariant: a move on, then the moved task's passed head written
(`applyOnMain`). -/
theorem applyOnMain_keeps (st : Stepping) (at' : Core.Time) (ti : Nat) (carried : Handoff) (ended : Notice)
    (worked : StepRecord) (head : String) (hti : ti < st.s.tasks.length)
    (hrun : (st.s.tasks.getD ti default).state = TaskRunning) (h : AgentInv st.s)
    (h0 : 0 ≤ st.s.lastEffect.toInt) (hids : IdsPositive (applyOnMain st at' ti carried ended worked head).effects) :
    AgentInv (applyOnMain st at' ti carried ended worked head).s := by
  let base := { st with s.movedAt := at' }
  let moved := moveOn base ti carried ended worked
  have hm : IdsPositive moved.effects := hids
  have hi : AgentInv base.s := (Fixed.refl st.s).keeps h
  have hf : AgentInv moved.s := moveOn_keeps base ti carried ended worked hti hrun hi h0 hm
  unfold applyOnMain
  dsimp only
  exact keeps_passedHead moved ti head _ hf

/-! ## The review round -/

theorem fixed_evidence {st p : Stepping} (h : EvidenceOnly st p) : Fixed st.s p.s := by
  rw [h.2]
  exact ⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl⟩

theorem fixed_tellStuckMergeState (st : Stepping) (t : Task) (row : Row) (rd : Round) :
    Fixed st.s (tellStuckMergeState st t row rd).s := by
  unfold tellStuckMergeState
  dsimp only [Id.run, pure, bind]
  repeat' split
  all_goals exact ⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl⟩

private theorem fixed_ite {s : State} {x y : Stepping} {p : Prop} [Decidable p]
    (hx : Fixed s x.s) (hy : Fixed s y.s) :
    Fixed s (if p then x else y).s := by
  split
  · exact hx
  · exact hy

theorem fixed_stuckRound (st : Stepping) (t : Task) (row : Row) (before rd : Round) :
    Fixed st.s (stuckRound st t row before rd).s := by
  unfold stuckRound
  dsimp only [Id.run, pure, bind]
  repeat' (first
    | with_reducible apply fixed_ite
    | exact ⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl⟩)

theorem fixed_tellRejection (st : Stepping) (t : Task) (row : Row) (other : Nat) :
    Fixed st.s (tellRejection st t row other).s := by
  obtain ⟨⟨told, last, hs⟩, -, -⟩ := tellRejection_shape st t row other
  rw [hs]
  exact ⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl⟩

set_option backward.split false in
set_option maxHeartbeats 4000000 in
/-- The review round keeps the invariant: a rejection returns the work, an approval moves on, and the rest writes
only rows, decisions of linked pull requests and effects. -/
theorem settleRound_keeps (st : Stepping) (ti : Nat) (row : Row) (before : Round) (at' : Core.Time)
    (carried : Handoff) (ended : Notice) (worked : StepRecord) (hti : ti < st.s.tasks.length)
    (hrun : (st.s.tasks.getD ti default).state = TaskRunning) (h : AgentInv st.s)
    (h0 : 0 ≤ st.s.lastEffect.toInt)
    (hids : IdsPositive (settleRound st ti row before at' carried ended worked).effects) :
    AgentInv (settleRound st ti row before at' carried ended worked).s := by
  have hrejE := (rejectedAttestation_shape st (st.s.tasks.getD ti default) row).1
  have happE := (approveAttestation_shape st (st.s.tasks.getD ti default) row).1
  have hrej := fixed_evidence hrejE
  have happ := fixed_evidence happE
  have hrejK := hrej.keeps h
  have happK := happ.keeps h
  have hrej0 : 0 ≤ (rejectedAttestation st (st.s.tasks.getD ti default) row).2.s.lastEffect.toInt := by
    rw [hrejE.2]; exact h0
  have happ0 : 0 ≤ (approveAttestation st (st.s.tasks.getD ti default) row).2.s.lastEffect.toInt := by
    rw [happE.2]; exact h0
  have hrejL : ti < (rejectedAttestation st (st.s.tasks.getD ti default) row).2.s.tasks.length := by
    rw [hrej.1]; exact hti
  have happL : ti < (approveAttestation st (st.s.tasks.getD ti default) row).2.s.tasks.length := by
    rw [happ.1]; exact hti
  have hO : ∀ (X : Stepping) (w : StepRecord), Fixed st.s X.s → AgentInv (openRound X ti w).s := by
    intro X w hf
    obtain ⟨last, he⟩ := openRound_state X ti w
    exact Fixed.keeps (by rw [he]; exact hf) h
  revert hids
  unfold settleRound
  dsimp only [Id.run, pure, bind]
  split
  · split
    · exact fun _ => hO _ _ (hrej.trans (fixed_tellRejection _ _ _ _))
    · exact returnWork_keeps _ _ _ _ _ _ _ hrejL (by rw [hrej.1]; exact hrun) hrejK hrej0
  · split
    · split
      · exact fun _ => hO _ _ happ
      · exact moveOn_keeps _ _ _ _ _ happL (by rw [happ.1]; exact hrun) happK happ0
    · split
      · split
        · exact fun _ => hO _ _ (fixed_tellStuckMergeState _ _ _ _)
        · exact fun _ => hO _ _ (fixed_stuckRound _ _ _ _ _)
      · exact fun _ => hO st worked (Fixed.refl _)

namespace StartAgentMove

theorem grows_settleRound (st : Stepping) (ti : Nat) (row : Row) (before : Round) (at' : Core.Time)
    (carried : Handoff) (ended : Notice) (worked : StepRecord) :
    ProgressEntry.Grows st (settleRound st ti row before at' carried ended worked) := by
  have hrej := ProgressReport.fr_evidenceOnly (rejectedAttestation_shape st (st.s.tasks.getD ti default) row).1
  have happ := ProgressReport.fr_evidenceOnly (approveAttestation_shape st (st.s.tasks.getD ti default) row).1
  unfold settleRound
  dsimp only [Id.run, pure, bind]
  split
  · split
    · exact (hrej.trans ((ProgressReport.fr_tellRejection _ _ _ _).trans (ProgressReport.fr_openRound _ _ _))).2
    · exact hrej.2.trans (ProgressEntry.grows_returnWork _ _ _ _ _ _ _)
  · split
    · split
      · exact (happ.trans (ProgressReport.fr_openRound _ _ _)).2
      · exact happ.2.trans (ProgressEntry.grows_moveOn _ _ _ _ _)
    · split
      · split
        · exact ((ProgressReport.fr_tellStuckMergeState _ _ _ _).trans (ProgressReport.fr_openRound _ _ _)).2
        · exact ((ProgressReport.fr_stuckRound _ _ _ _ _).trans (ProgressReport.fr_openRound _ _ _)).2
      · exact (ProgressReport.fr_openRound _ _ _).2

private theorem grows_keepAttestations (st : Stepping) (ti : Nat) (r : Report) (kept : List Attestation) :
    ProgressEntry.Grows st (keepAttestations st ti r kept) := by
  unfold keepAttestations
  simp only [Id.run_bind]
  generalize he : Id.run (forIn kept st fun a x =>
    ForInStep.yield { x with s.evidence := putAttestation x.s.evidence a }) = q
  have hg : ProgressEntry.Grows st q := by
    rw [← he]
    exact C5Reach.forIn_keep (fun x : Stepping => ProgressEntry.Grows st x) (ProgressEntry.Grows.refl _)
      fun _ _ _ hx => hx.trans (ProgressEntry.grows_of_eq rfl rfl)
  split
  · exact hg
  · exact hg.trans (ProgressEntry.grows_of_eq rfl rfl)

private theorem grows_tellLateReview (st : Stepping) (ti : Nat) (entry : Int64) (c : Handoff) (row : Row) :
    ProgressEntry.Grows st (tellLateReview st ti entry c row) := by
  unfold tellLateReview
  simp only [Id.run_bind]
  refine C5Reach.forIn_keep (fun x : Stepping => ProgressEntry.Grows st x) (ProgressEntry.Grows.refl _) ?_
  intro _ _ x hx
  repeat' split
  all_goals first | exact hx | exact hx.trans (ProgressEntry.grows_emit _ _)

theorem grows_pre {s : State} {t : Core.Time} {r : Report} {x : Stepping} (h : C5Reach.Pre s t r x) :
    ProgressEntry.Grows { s, effects := [], «at» := t } x := by
  induction h with
  | base row g h =>
    subst h
    unfold takenWith
    exact (ProgressEntry.grows_of_eq rfl rfl).trans (ProgressEntry.grows_closeOwed _ _ _)
  | keep ti kept _ ih => exact ih.trans (grows_keepAttestations _ ti r kept)
  | merger entry _ ih =>
    exact (ih.trans (ProgressEntry.grows_of_eq rfl rfl)).trans (by
      unfold mergerCompleted
      exact (ProgressEntry.grows_of_eq rfl rfl).trans (ProgressEntry.grows_emit _ _))
  | plain f _ _ ih => exact ih.trans (ProgressEntry.grows_emit _ f)
  | rows rows _ ih => exact ih.trans (ProgressEntry.grows_of_eq rfl rfl)
  | lateReview ti entry c row _ ih => exact ih.trans (grows_tellLateReview _ ti entry c row)
  | pullRequest t commit pr _ ih =>
    unfold tellPullRequestAtAnotherHead
    exact ih.trans (ProgressEntry.grows_emit _ _)
  | ite _ _ iha ihb => split <;> assumption

theorem grows_reachAt {s : State} {t : Core.Time} {r : Report} {x : Stepping} (h : C5Reach.ReachAt s t r x) :
    ProgressEntry.Grows { s, effects := [], «at» := t } x := by
  induction h with
  | pre hp => exact grows_pre hp
  | moveOn c n w hp _ => exact (grows_pre hp).trans (ProgressEntry.grows_moveOn _ _ c n w)
  | returnWork c reason n w hp _ => exact (grows_pre hp).trans (ProgressEntry.grows_returnWork _ _ _ c reason n w)
  | settleRound row before at' c n w hp _ => exact (grows_pre hp).trans (grows_settleRound _ _ row before at' c n w)
  | plain f _ _ ih => exact ih.trans (ProgressEntry.grows_emit _ f)
  | ite _ _ iha ihb => split <;> assumption

end StartAgentMove

/-! ## The axioms check -/

/-- info: 'Workflow.waitAttestation_keeps' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms waitAttestation_keeps
/-- info: 'Workflow.moveOn_keeps' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms moveOn_keeps
/-- info: 'Workflow.returnInput_keeps' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms returnInput_keeps
/-- info: 'Workflow.returnInputs_keeps' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms returnInputs_keeps
/-- info: 'Workflow.returnAttested_keeps' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms returnAttested_keeps
/-- info: 'Workflow.returnWork_keeps' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms returnWork_keeps
/-- info: 'Workflow.settleRound_keeps' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms settleRound_keeps
/-- info: 'Workflow.endHold_keeps' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms endHold_keeps
/-- info: 'Workflow.applyOnMain_keeps' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms applyOnMain_keeps

namespace EntryCallerBoundary

private def task (id : String) (phase : TaskState) (flag : Bool) : Task :=
  { (default : Task) with
    id, state := phase, «at» := 1, agentHeldByChildren := flag,
    line := [{ (default : LineStep) with role := Implementer, phase := Implementing, claim := "i", agent := "x" }] }

private def before (t : Task) : Stepping :=
  { «at» := 200, effects := [], s :=
    { (default : State) with
      runningAgentsKnown := true, lastEffect := 1, generation := 3, tasks := [t],
      runningAgents := if t.id != "" && t.state == TaskRunning then
        [{ task := t.id, place := 1, agent := "x", claimAgent := "i", childrenHeld := false }]
        else [] } }

private def enterTask (t : Task) : Stepping := enter (before t) t false default "" default

private def freeReads (t : Task) : Prop :=
  (retroHoldOf (before t).s t).2 = false ∧ childrenHold (before t) t (default : Notice).phase = false ∧
  t.state = TaskRunning ∧ t.wait = "" ∧ t.agentHeldByChildren = false

/-- An empty children-wait owner does not hold the unnamed task's entry. -/
theorem empty_owner_witness :
    let t := task "" TaskRunning false
    let st := before t
    AgentInv st.s ∧ freeReads t ∧ st.s.childrenWait.owner = t.id ∧
    (st.s.childrenWait.owner ≠ "" → st.s.childrenWait.owner ≠ t.id) ∧
    IdsPositive (enterTask t).effects ∧ (enterTask t).s.runningAgents = [] ∧ AgentInv (enterTask t).s := by
  unfold AgentInv C5Frames.DistinctTasks IdsPositive freeReads
  decide +kernel

theorem named_owner_control :
    let t := task "a" TaskRunning false
    let st := before t
    AgentInv st.s ∧ freeReads t ∧ st.s.childrenWait.owner ≠ t.id ∧
    IdsPositive (enterTask t).effects ∧ AgentInv (enterTask t).s := by
  unfold AgentInv C5Frames.DistinctTasks IdsPositive freeReads
  decide +kernel

/-- Raw return would retain the children-held flag when it sets a held input running. -/
theorem flagged_return_witness :
    let st := before (task "a" TaskAwaitingChildren true)
    let out := returnInput st "a" 1 default default
    AgentInv st.s ∧ HeldRelease.ChildrenHeldTaskAwaits st.s ∧ ¬ stepsPassed (st.s.tasks.getD 0 default) = true ∧
    0 < st.s.tasks.length ∧ 0 ≤ st.s.lastEffect.toInt ∧ IdsPositive out.effects ∧
    (out.s.tasks.getD 0 default).state = TaskRunning ∧ (out.s.tasks.getD 0 default).agentHeldByChildren = true ∧
    ¬ HeldRelease.ChildrenHeldTaskAwaits out.s ∧ ¬ AgentInv out.s := by
  unfold AgentInv C5Frames.DistinctTasks IdsPositive
  decide +kernel

theorem unflagged_return_control :
    let st := before (task "a" TaskAwaitingChildren false)
    let out := returnInput st "a" 1 default default
    AgentInv st.s ∧ 0 < st.s.tasks.length ∧ 0 ≤ st.s.lastEffect.toInt ∧ IdsPositive out.effects ∧
    (out.s.tasks.getD 0 default).state = TaskRunning ∧ AgentInv out.s := by
  unfold AgentInv C5Frames.DistinctTasks IdsPositive
  decide +kernel

end EntryCallerBoundary

/-- info: 'Workflow.EntryCallerBoundary.empty_owner_witness' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms EntryCallerBoundary.empty_owner_witness
/-- info: 'Workflow.EntryCallerBoundary.named_owner_control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms EntryCallerBoundary.named_owner_control
/-- info: 'Workflow.EntryCallerBoundary.flagged_return_witness' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms EntryCallerBoundary.flagged_return_witness
/-- info: 'Workflow.EntryCallerBoundary.unflagged_return_control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms EntryCallerBoundary.unflagged_return_control

end Workflow
