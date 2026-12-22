import Cores.Workflow.StartAgentMove

/-!
# The per-agent invariant through a release, a delivery and a pull request event

S2 of the one-decider plan (INFRA-6532): `AgentInv` (the loader's contract `RunningSnapshot`, the occupants of live
starts apart `OccupantsApart`, and distinct task ids) holds after these events of the copy's `step`:

- `delivered_keeps`: a delivery closes the owed starts it names (`closeOwed`), which starts nothing.
- `agentAvailable_keeps`: an agent-available fact, or a held start's work point. The reconciling pass withdraws each
  stale held start (`reconcile_keeps`): a stale wait holds nothing (`MemberWaitsAt` reads only valid waits, CHECK's ruling of
  2026-12-21), so no task's liveness changes. The starting pass (`StartPass`, read off the copy by `startPass_loop`)
  starts each held start the event names whose agent is free (`startFrom_keeps`):
  - its task's own wait (`StartFromOwn`, `fromOwn_keeps`) holds the task at its retro, takes a merge already made,
    or enters its place. A new occupant uses the agent the start read free (`wait_free`).
  - a standing member's own wait (`StartFromMember`, `fromMember_keeps`) enters the member's place and leaves the
    group's head in place.
    The busy read counts the group's other live keys, not just occupants of other tasks.
- `pullRequest_keeps_of`: a pull request event changes only the pull request, tells the owner, moves the implementing
  task on, ends its hold or applies its step as work on main, or settles the group its task stands at (`settleGroup`,
  whose invariant `StartAgentGroup.lean` proves).

`ownStart_clears`: the start of a held start of a task in no group takes that wait out and leaves the task waiting for
nothing.

Kernel-checked: `StaleWait` (the membership-only reading of a held start that CHECK replaced: under it the reconciling
pass makes a task a live start with no occupant), `SharedMemberAgent` (two members of one task share an agent in the
loader's snapshot, so occupants are kept apart only across tasks), and `TwoOccupants` (a member's start leaves two
occupants of one task, which the contract before groups refused).
-/

namespace Workflow

open AwaitAgentRepeat StartAgent StartAgentStep
open Progress (IdsPositive)

set_option linter.unusedSimpArgs false

namespace StartAgentRelease

/-! ## A wait the start reads -/

/-- A held start `invalidAgentWait` keeps is still wanted by its task's step at its place. -/
theorem invalidAgentWait_wants {s : State} {w : AgentWaiter} (h : invalidAgentWait s w = "") :
    WantsWait s (s.tasks.getD (taskIndex s.tasks w.task).1 default) w := by
  have hf := invalidAgentWait_found h
  have hNot := StartAgentMove.validWait_not_taken h
  rw [← staleWait_eq] at h
  unfold staleWait at h
  rw [taskWithId_eq, ite_eq_left hf] at h
  by_cases hg : w.generation ≠ s.generation
  · rw [ite_eq_left hg] at h
    exact absurd h (by decide)
  rw [ite_eq_right hg] at h
  dsimp only at h
  simp only [hNot, Bool.false_eq_true, false_or] at h
  by_cases hk : KeepsWaitAt (s.tasks.getD (taskIndex s.tasks w.task).1 default) w.place ∨
      memberStanding (s.tasks.getD (taskIndex s.tasks w.task).1 default) w.place = true
  · rw [ite_eq_right (not_not_intro hk)] at h
    by_cases hw : WantsWait s (s.tasks.getD (taskIndex s.tasks w.task).1 default) w
    · exact hw
    · rw [ite_eq_left hw] at h
      exact absurd h (by decide)
  · rw [ite_eq_left hk] at h
    exact absurd h (by decide)

/-- What the start of the held start `i` reads where its agent is free (`agentWaitReady`): the start's claim is its
task's step's at the wait's place, and no other task's occupant, not held by its children, shares the agent the start
runs as, read at the member's place for a standing member (`waitView`). -/
theorem wait_free {s : State} {i : Nat} {w : AgentWaiter} {t : Task} (hk : s.runningAgentsKnown = true)
    (hw : s.agentWaiters.getD i default = w) (ht : s.tasks.getD (taskIndex s.tasks w.task).1 default = t)
    (hv : invalidAgentWait s w = "") (hr : agentWaitReady s i = true) :
    claimOf s t w.place = w.claim ∧
      ∀ b ∈ s.runningAgents, b.task ≠ t.id → b.childrenHeld = false →
        agentsMatch (startIdentity s (waitView t w.place) (stepAt t w.place).1 w.claim) ⟨b.agent, b.claimAgent⟩ =
          false := by
  have hf := invalidAgentWait_found hv
  obtain ⟨-, -, hid⟩ := C5Frames.taskIndex_found hf
  rw [ht] at hid
  obtain ⟨hst, -, hcl, -⟩ := invalidAgentWait_wants hv
  rw [ht] at hst hcl
  refine ⟨hcl, ?_⟩
  obtain ⟨-, -, hnr, -⟩ := (waitReady_iff s i).2 hr
  rw [hw] at hnr
  have hsv : stepAt (waitView t w.place) w.place = stepAt t w.place := by
    unfold waitView
    split
    · exact stepAt_congr rfl _
    · rfl
  have hag : WaitAgentOf s w = startIdentity s (waitView t w.place) (stepAt t w.place).1 w.claim := by
    unfold WaitAgentOf
    rw [taskWithId_eq, ite_eq_left hf, ht]
    dsimp only
    rw [hsv, ite_eq_left hst]
  rw [hag] at hnr
  unfold RunsUnder at hnr
  rw [ite_eq_left hk] at hnr
  intro b hb hbt hbc
  cases hm : agentsMatch (startIdentity s (waitView t w.place) (stepAt t w.place).1 w.claim) ⟨b.agent, b.claimAgent⟩
  · rfl
  · exact (hnr ⟨b, hb, fun h => hbt (h.trans hid.symm), hbc, (sameAgent_iff _ _).2 hm⟩).elim

/-! ## The queue a start leaves -/

/-- A list with the element at `j` taken out keeps every other element. -/
theorem mem_remove_of_ne {α : Type} [Inhabited α] {l : List α} {j : Nat} {y : α} (hy : y ∈ l)
    (hne : y ≠ l.getD j default) : y ∈ l.take j ++ l.drop (j + 1) := by
  rw [← List.eraseIdx_eq_take_drop_succ, List.mem_eraseIdx_iff_getElem]
  obtain ⟨k, hk, rfl⟩ := List.mem_iff_getElem.1 hy
  refine ⟨k, hk, fun hkj => hne ?_, rfl⟩
  subst hkj
  rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hk, Option.getD_some]

/-- A start takes the held start at `j`, of the task `x`, out of the queue: the waits of every other task stay. -/
theorem sameWaits_remove {a b : State} {j : Nat} {x : String} (hx : (a.agentWaiters.getD j default).task = x)
    (hb : b.agentWaiters = a.agentWaiters.take j ++ a.agentWaiters.drop (j + 1)) : SameWaitsBut a b x := by
  intro w hw
  rw [hb]
  constructor
  · intro h
    rcases List.mem_append.1 h with h | h
    · exact List.mem_of_mem_take h
    · exact List.mem_of_mem_drop h
  · intro h
    exact mem_remove_of_ne h fun he => hw (by rw [he]; exact hx)

/-- The remaining waits at a started member's key are stale, including a repeated copy of the selected episode. -/
theorem memberWait_removed {s : State} {i : Nat} (hi : i < s.agentWaiters.length)
    (hU : HeldRelease.MemberWaitsUnique s)
    (hv : invalidAgentWait s (s.agentWaiters.getD i default) = "")
    (hs : memberStanding (s.tasks.getD (taskIndex s.tasks (s.agentWaiters.getD i default).task).1 default)
      (s.agentWaiters.getD i default).place = true) :
    let w := s.agentWaiters.getD i default
    ∀ v ∈ s.agentWaiters.eraseIdx i, v.task = w.task → v.place = w.place → invalidAgentWait s v ≠ "" := by
  let w := s.agentWaiters.getD i default
  let t := s.tasks.getD (taskIndex s.tasks w.task).1 default
  have hLookup : taskWithId s w.task = some t := by
    rw [taskWithId_eq, if_pos (invalidAgentWait_found hv)]
  have hSel : HeldRelease.validMemberWait s w = true := by
    simp only [HeldRelease.validMemberWait, hLookup, hv, beq_self_eq_true, Option.any_some, Bool.true_and]
    exact hs
  intro v hm ht hp hValid
  have hVLookup : taskWithId s v.task = some t := ht ▸ hLookup
  have hVStand : memberStanding t v.place = true := hp ▸ hs
  have hV : HeldRelease.validMemberWait s v = true := by
    simp only [HeldRelease.validMemberWait, hVLookup, hValid, beq_self_eq_true, Option.any_some, Bool.true_and]
    exact hVStand
  have hRole := (invalidAgentWait_wants hValid).2.1
  rw [ht, hp] at hRole
  exact HeldRelease.removeUniqueMemberWait hi hU hSel v hm hV
    ⟨ht, hp, hRole.symm.trans (invalidAgentWait_wants hv).2.1⟩

/-! ## Occupants put in -/

/-- The running agents a start leaves: the input's, or the input's with one occupant of `x` put in, in the copy's
order by task, then place (`startedAgents`, `heldRetroAgents`). -/
def PutAgents (L R : List AgentOccupant) (x : String) : Prop :=
  R = L ∨ ∃ v : AgentOccupant, v.task = x ∧ R = put L v byTaskPlace

theorem PutAgents.find? {L R : List AgentOccupant} {x : String} (h : PutAgents L R x)
    {p : AgentOccupant → Bool} (hp : ∀ y, y.task = x → p y = false) : R.find? p = L.find? p := by
  rcases h with rfl | ⟨v, hv, rfl⟩
  · rfl
  · exact find?_put (hp v hv) (fun y hy _ => hp y (hy.trans hv))

theorem PutAgents.mem {L R : List AgentOccupant} {x : String} (h : PutAgents L R x) {a : AgentOccupant}
    (ha : a ∈ R) (hax : a.task ≠ x) : a ∈ L := by
  rcases h with rfl | ⟨v, hv, rfl⟩
  · exact ha
  · rcases mem_put ha with h | rfl
    · exact h
    · exact absurd hv hax

theorem PutAgents.keep {L R : List AgentOccupant} {x : String} (h : PutAgents L R x) {a : AgentOccupant}
    (ha : a ∈ L) (hax : a.task ≠ x) : a ∈ R := by
  rcases h with rfl | ⟨v, hv, rfl⟩
  · exact ha
  · exact mem_put_of_task_ne ha (by rw [hv]; exact hax)

/-- A change that keeps the running agents is an entry's shape of them. -/
theorem entryAgents_self (L : List AgentOccupant) (x : String) : EntryAgents L L x :=
  ⟨fun _ ha _ => ha, fun _ ha _ => ha, id, fun _ _ => rfl⟩

theorem PutAgents.entry {L R : List AgentOccupant} {x : String} (h : PutAgents L R x) : EntryAgents L R x := by
  rcases h with rfl | ⟨v, hv, rfl⟩
  · exact entryAgents_self _ _
  · exact (entryAgents_self L x).put hv

/-! ## The frames a start leaves -/

theorem inv_of_frame {B S : State} {i : Nat} {x : String} {X : Task} (F : EntryFrame B S i x X)
    (h : RunningSnapshot S ∧ OccupantsApart S) : AgentInv S := by
  refine ⟨h.1, h.2, ?_⟩
  unfold C5Frames.DistinctTasks
  rw [F.tasks, C5Frames.map_id_set (F.indexId.trans F.putId.symm)]
  exact F.distinct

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

/-- Two tasks of one line and one owner's retro read one claim at each place. -/
theorem claimOf_congr {s : State} {u t : Task} (hl : u.line = t.line) (ho : u.ownersRetro = t.ownersRetro)
    (p : Int64) : claimOf s u p = claimOf s t p := by
  unfold claimOf
  rw [stepAt_congr hl p, ho]

private theorem releaseFrame {B S : State} {i j : Nat} {T X : Task}
    (hB : AgentInv B) (hi : i < B.tasks.length) (hT : B.tasks.getD i default = T)
    (hx : X.id = T.id) (hLine : X.line = T.line) (hj : (B.agentWaiters.getD j default).task = T.id)
    (ht : S.tasks = B.tasks.set i X) (hq : S.agentWaiters = B.agentWaiters.take j ++ B.agentWaiters.drop (j + 1))
    (hk : S.runningAgentsKnown = B.runningAgentsKnown) (ha : S.ownArchitect = B.ownArchitect)
    (hg : S.generation = B.generation) (hc : S.childrenWait.owner = B.childrenWait.owner)
    (hr : S.openRuns = B.openRuns)
    (ho : ∀ o : Owed, o.task ≠ T.id → (o ∈ S.owed ↔ o ∈ B.owed)) :
    EntryFrame B S i T.id X ∧ EntryRowFrame B S T.id ∧ HeldStartsOwned S ∧
      HeldRelease.CurrentOwnedKeysUnique S ∧ HeldRelease.RetroOpenOffStepPlaces S := by
  have hId := congrArg Task.id hT
  have hv := SameValidBut.set hg ha ht (hId.trans hx.symm)
  rw [hx] at hv
  have hOwed (u : Task) (hn : u.id ≠ T.id) : OwedAt S u ↔ OwedAt B u := by
    constructor <;> rintro ⟨o, hm, hid, hp, hor⟩
    · exact ⟨o, (ho o (fun he => hn (hid.symm.trans he))).1 hm, hid, hp, hor⟩
    · exact ⟨o, (ho o (fun he => hn (hid.symm.trans he))).2 hm, hid, hp, hor⟩
  have F : EntryFrame B S i T.id X := ⟨hB.2.2, hi, hId, hx, ht, hk, ha, hOwed, sameWaits_remove hj hq, hv⟩
  have hSub : S.agentWaiters.Sublist B.agentWaiters := by
    rw [hq, ← List.eraseIdx_eq_take_drop_succ]
    exact List.eraseIdx_sublist _ _
  have hMembers := hB.1.members
  exact ⟨F, F.rowFrame hg ho (fun _ _ => by rw [hr]) (fun _ _ h => by rwa [hc]),
    fun w hw => hB.1.owned w (hSub.subset hw), hMembers.2.2.1.sublist hg hSub,
    retroPlaces_set hB hi ht (hx.trans hId.symm) (hLine.trans (congrArg Task.line hT).symm)
      (fun _ h => by rwa [hr] at h)⟩

private theorem releaseOwed {B S : State} {id : String} {m : Owed → Bool} {extra : List Owed}
    (h : S.owed = B.owed.filter (fun o => !m o) ++ extra)
    (hm : ∀ o, m o = true → o.task = id) (he : ∀ o ∈ extra, o.task = id) :
    ∀ o, o.task ≠ id → (o ∈ S.owed ↔ o ∈ B.owed) := by
  intro o hn
  rw [h, List.mem_append, List.mem_filter]
  have hOff : m o = false := Bool.eq_false_iff.2 fun hm' => hn (hm o hm')
  simp only [hOff, Bool.not_false, and_true, show o ∉ extra from fun e => hn (he o e), or_false]

private theorem releaseInput {s : State} {j : Nat} {T : Task}
    (h : AgentInv s)
    (ht : s.tasks.getD (taskIndex s.tasks (s.agentWaiters.getD j default).task).1 default = T)
    (hv : invalidAgentWait s (s.agentWaiters.getD j default) = "") (hr : agentWaitReady s j = true) :
    T.state = TaskRunning ∧ T.agentHeldByChildren = false ∧
      (s.childrenWait.owner ≠ "" → s.childrenWait.owner ≠ T.id) := by
  have hf := invalidAgentWait_found hv
  obtain ⟨_, hmem, _⟩ := C5Frames.taskIndex_found hf
  rw [ht] at hmem
  have hReady := (waitReady_iff s j).2 hr |>.1
  rw [taskWithId_eq, if_pos hf, ht] at hReady
  simp only [Option.any_some, Bool.and_eq_true, beq_iff_eq, Bool.not_eq_true'] at hReady
  refine ⟨hReady.1, hReady.2, fun hn he => ?_⟩
  have hMembers := h.1.members
  exact awaitingChildren_ne_running ((hMembers.2.2.2.2.2.2 T hmem hn he).symm.trans hReady.1)

private theorem releaseOwn_noAgents {s : State} {j : Nat} {T : Task} (h : AgentInv s)
    (ht : s.tasks.getD (taskIndex s.tasks (s.agentWaiters.getD j default).task).1 default = T)
    (hv : invalidAgentWait s (s.agentWaiters.getD j default) = "")
    (hm : memberStanding T (s.agentWaiters.getD j default).place = false) :
    (grouped T = false) ∧ (∀ a ∈ s.runningAgents, a.task ≠ T.id) := by
  have hf := invalidAgentWait_found hv
  obtain ⟨_, htMem, hId⟩ := C5Frames.taskIndex_found hf
  rw [ht] at htMem hId
  have hw := invalidAgentWait_waits hv (ht.symm ▸ hm)
  rw [ht] at hw
  have hMembers := h.1.members
  refine ⟨hMembers.2.2.2.1 T htMem hw, ?_⟩
  intro a ha hid
  have hl : taskWithId s a.task = some T := by rw [hid, hId, taskWithId_eq, if_pos hf, ht]
  have hEmpty := hMembers.2.2.2.2.1 a ha T (by simp [hl])
  exact (show WaitAgent ≠ "" by decide) (hw.symm.trans hEmpty)

private theorem soloRelease_keeps {B S : State} {i : Nat} {x : String} {X : Task}
    (hB : AgentInv B) (F : EntryFrame B S i x X) (FR : EntryRowFrame B S x)
    (hOwn : HeldStartsOwned S) (hUnique : HeldRelease.CurrentOwnedKeysUnique S)
    (hRetro : HeldRelease.RetroOpenOffStepPlaces S)
    (hPut : PutAgents B.runningAgents S.runningAgents x)
    (hNone : ∀ a ∈ B.runningAgents, a.task ≠ x)
    (hWait : X.wait = "") (hSolo : grouped X = false) (hFlag : X.agentHeldByChildren = false)
    (hChild : S.childrenWait.owner = B.childrenWait.owner)
    (hOwner : S.childrenWait.owner ≠ "" → S.childrenWait.owner ≠ x)
    (hCover : ∀ p, LiveKey S X p → ReservesAt S X p → ∃ a ∈ S.runningAgents, a.task = x ∧ a.place = p ∧
      a.childrenHeld = false ∧ Occupies a (startIdentity S (memberView X p) (stepAt X p).1 (claimOf S X p)))
    (hRow : ∀ a ∈ S.runningAgents, a.task = x → a.childrenHeld = false ∧ x ≠ "" ∧
      ((LiveKey S X a.place ∧ ReservesAt S X a.place) ∨ HeldRetroRow S a X ∨ AcceptanceRow S a X))
    (hFree : ∀ a ∈ S.runningAgents, a.task = x → LiveKeyId S x a.place →
      ∀ b ∈ B.runningAgents, b.task ≠ x → b.childrenHeld = false →
      agentsMatch ⟨a.agent, a.claimAgent⟩ ⟨b.agent, b.claimAgent⟩ = false) : AgentInv S := by
  have hSnap := snapshotBut_of hB.1 [x]
  have hEA := hPut.entry
  have hM := inactive_entry_member_clauses F FR hEA hSnap
    (fun _ => by simp [memberStanding, hSolo])
    (fun _ => by simp [memberStanding, show grouped ({ X with wait := "" } : Task) = false from hSolo])
    hUnique (fun _ => hSolo) (Or.inl hWait)
    (fun h => (Bool.false_ne_true (hFlag.symm.trans h)).elim)
    (fun hn he => (hOwner hn he).elim) (Or.inl hChild)
  have hXM : X ∈ S.tasks := by
    have hi : i < S.tasks.length := by rw [F.tasks, List.length_set]; exact F.index
    have he : S.tasks.getD i default = X := by rw [F.tasks, C5Frames.getD_set_self F.index]
    rw [← he]
    simpa [List.getD_eq_getElem?_getD, hi] using (List.getElem_mem (l := S.tasks) hi)
  refine inv_of_frame F (entered_keeps F FR hEA hSnap (apartBut_of' hB.2.1 _) hCover ?_ ?_ hOwn hM hRetro ?_)
  · intro a ha hx
    obtain ⟨hc, hid, hKind⟩ := hRow a ha hx
    have hChildNe : S.childrenWait.owner ≠ X.id := by
      intro he
      have hh := he.trans F.putId
      exact hOwner (by rw [hh]; exact hid) hh
    refine ⟨hc, X, hXM, F.putId.trans hx.symm, hChildNe, ?_⟩
    rcases hKind with h | h | h
    · exact Or.inl h
    · exact Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inl h)))))
    · exact Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr h)))))))
  · intro a _ hx
    refine ⟨X, hXM, F.putId.trans hx.symm, Or.inr (Or.inr ⟨hWait, ?_⟩)⟩
    rintro ⟨w, _, hid, _, hv⟩
    have hL : taskWithId S w.task = some X := by rw [hid, F.putId, F.lookupSelf]
    rw [taskWithId_eq, if_pos (invalidAgentWait_found hv)] at hL
    have he := Option.some.inj hL
    have hs : memberStanding (S.tasks.getD (taskIndex S.tasks w.task).1 default) w.place = false := by
      rw [he]
      simp [memberStanding, hSolo]
    exact (show ("" : String) ≠ WaitAgent by decide) (hWait.symm.trans (he ▸ invalidAgentWait_waits hv hs))
  · intro a ha hx _ hl b hb hab hbc _
    have hbNe : b.task ≠ x := by
      intro he
      rcases hPut with h | ⟨v, hv, h⟩
      · rw [h] at hb
        exact hNone b hb he
      · rw [h] at ha hb
        rcases mem_put ha with ha | rfl
        · exact hNone a ha hx
        · rcases mem_put hb with hb | rfl
          · exact hNone b hb he
          · exact hab rfl
    exact hFree a ha hx hl b (hPut.mem hb hbNe) hbNe hbc

private theorem soloRelease_quiet {B S : State} {i : Nat} {x : String} {X : Task}
    (hB : AgentInv B) (F : EntryFrame B S i x X) (FR : EntryRowFrame B S x)
    (hOwn : HeldStartsOwned S) (hUnique : HeldRelease.CurrentOwnedKeysUnique S)
    (hRetro : HeldRelease.RetroOpenOffStepPlaces S)
    (hAgents : S.runningAgents = B.runningAgents) (hNone : ∀ a ∈ B.runningAgents, a.task ≠ x)
    (hWait : X.wait = "") (hSolo : grouped X = false) (hFlag : X.agentHeldByChildren = false)
    (hChild : S.childrenWait.owner = B.childrenWait.owner)
    (hOwner : S.childrenWait.owner ≠ "" → S.childrenWait.owner ≠ x)
    (hQuiet : ¬ (LiveTask S X ∧ Reserves S X)) : AgentInv S := by
  have hAbsent : ∀ a ∈ S.runningAgents, a.task ≠ x := fun a h => hNone a (hAgents ▸ h)
  refine soloRelease_keeps hB F FR hOwn hUnique hRetro (Or.inl hAgents) hNone hWait hSolo hFlag hChild hOwner
    ?_ (fun a ha he => (hAbsent a ha he).elim) (fun a ha he => (hAbsent a ha he).elim)
  intro p hl res
  rcases hl with ⟨rfl, hl⟩ | hm
  · exact (hQuiet ⟨hl, (reserves_iff_at S X).2 res⟩).elim
  · exact (Bool.false_ne_true (hSolo.symm.trans (memberStanding_parts hm.2.1).2.2.1)).elim

private theorem startedRow_occupies {B S : State} {X T : Task} {p : Int64} {stp : LineStep} {claim : String}
    (hKnown : S.runningAgentsKnown = true) (hOrder : S.runningAgents.Pairwise OccBefore)
    (hStep : (stepAt X p).1 = stp) (hClaim : claimOf S X p = claim) (hNonempty : claim ≠ "") :
    let u : AgentOccupant :=
      { task := X.id, place := p, agent := (startIdentity B T stp claim).planned,
        claimAgent := (startIdentity B T stp claim).claim, childrenHeld := false }
    u ∈ S.runningAgents → Occupies u (startIdentity S (memberView X p) (stepAt X p).1 (claimOf S X p)) := by
  dsimp only
  intro hm
  unfold startIdentity
  rw [hKnown, hStep, hClaim]
  simp only [Bool.not_true, Bool.false_eq_true, ↓reduceIte, memberView]
  rw [find?_unique hOrder hm
    (by simp only [beq_self_eq_true, Bool.true_and, bne_iff_ne]; exact startIdentity_claim_ne _ _ _ hNonempty)
    (fun _ he => by simp only [Bool.and_eq_true, beq_iff_eq] at he; exact he.1)]
  exact ⟨startIdentity_planned _ _ _ _, rfl⟩

private theorem soloRelease_ready {B S : State} {i : Nat} {X T : Task} {claim : String}
    (hB : AgentInv B) (F : EntryFrame B S i T.id X) (FR : EntryRowFrame B S T.id)
    (hOwn : HeldStartsOwned S) (hUnique : HeldRelease.CurrentOwnedKeysUnique S)
    (hRetro : HeldRelease.RetroOpenOffStepPlaces S)
    (hNone : ∀ a ∈ B.runningAgents, a.task ≠ T.id)
    (hWait : X.wait = "") (hSolo : grouped X = false) (hFlag : X.agentHeldByChildren = false)
    (hChild : S.childrenWait.owner = B.childrenWait.owner)
    (hOwner : S.childrenWait.owner ≠ "" → S.childrenWait.owner ≠ T.id)
    (hRun : X.state = TaskRunning) (hAt : X.«at» = T.«at»)
    (hStep : stepAt X X.«at» = stepAt T T.«at») (hFound : (stepAt T T.«at»).2 = true)
    (hClaim : claimOf S X X.«at» = claim) (hOwe : OwedAt S X)
    (hAgents : S.runningAgents = startedAgents B T (stepAt T T.«at»).1 claim)
    (hFree : ∀ b ∈ B.runningAgents, b.task ≠ T.id → b.childrenHeld = false →
      agentsMatch (startIdentity B T (stepAt T T.«at»).1 claim) ⟨b.agent, b.claimAgent⟩ = false) : AgentInv S := by
  let stp := (stepAt T T.«at»).1
  have hLive : LiveTask S X :=
    ⟨hRun, hFlag, fun he => (Bool.false_ne_true (hSolo.symm.trans he)).elim, Or.inr hOwe⟩
  by_cases hRes : B.runningAgentsKnown = true ∧ T.id ≠ "" ∧ claim ≠ "" ∧ stp.owner = false ∧ stp.phase ≠ Merging
  · let v : AgentOccupant :=
      { task := X.id, place := X.«at», agent := (startIdentity B T stp claim).planned,
        claimAgent := (startIdentity B T stp claim).claim, childrenHeld := false }
    have hp : S.runningAgents = put B.runningAgents v byTaskPlace := by
      rw [hAgents, startedAgents, if_pos hRes]
      simp only [v, F.putId, hAt]
    have hPut : PutAgents B.runningAgents S.runningAgents T.id := Or.inr ⟨v, F.putId, hp⟩
    have hMem : v ∈ S.runningAgents := by rw [hp]; exact mem_put_self _ _ _
    have hOnly (a : AgentOccupant) (ha : a ∈ S.runningAgents) (hi : a.task = T.id) : a = v := by
      rw [hp] at ha
      exact (mem_put ha).resolve_left (fun hb => hNone a hb hi)
    refine soloRelease_keeps hB F FR hOwn hUnique hRetro hPut hNone hWait hSolo hFlag hChild hOwner ?_ ?_ ?_
    · intro p hl _
      rcases hl with ⟨rfl, _⟩ | hm
      · exact ⟨v, hMem, F.putId, rfl, rfl, startedRow_occupies (F.known.trans hB.1.1)
          (hPut.entry.sorted hB.1.2.1) (congrArg Prod.fst hStep) hClaim hRes.2.2.1 hMem⟩
      · exact (Bool.false_ne_true (hSolo.symm.trans (memberStanding_parts hm.2.1).2.2.1)).elim
    · intro a ha hi
      rw [hOnly a ha hi]
      refine ⟨rfl, hRes.2.1, ?_⟩
      by_cases he : (stepAt X X.«at»).1.phase = Accepting
      · exact Or.inr (Or.inr ⟨hRun, rfl, he, hWait⟩)
      · exact Or.inl ⟨Or.inl ⟨rfl, hLive⟩, by rw [F.putId]; exact hRes.2.1,
          (congrArg Prod.snd hStep).trans hFound, by rwa [hClaim], by rw [hStep]; exact hRes.2.2.2.1,
          by rw [hStep]; exact hRes.2.2.2.2, he⟩
    · intro a ha hi _ b hb hbt hbc
      rw [hOnly a ha hi]
      exact hFree b hb hbt hbc
  · have he : S.runningAgents = B.runningAgents := by rw [hAgents, startedAgents, if_neg hRes]
    refine soloRelease_quiet hB F FR hOwn hUnique hRetro he hNone hWait hSolo hFlag hChild hOwner ?_
    rintro ⟨_, hR⟩
    have hp := (reserves_iff_at S X).1 hR
    exact hRes ⟨hB.1.1, F.putId.symm ▸ hp.1, hClaim ▸ hp.2.2.1,
      by rw [← hStep]; exact hp.2.2.2.1, by rw [← hStep]; exact hp.2.2.2.2.1⟩

/-- Changing only one non-head member's start keeps the invariant. The head's wait may not disappear, and
no extra owe may become the head's start. -/
theorem aside_keeps_frame {B S : State} {i : Nat} {T : Task} {p : Int64}
    (hB : AgentInv B) (hi : i < B.tasks.length) (hT : B.tasks.getD i default = T) (hp : p ≠ T.«at»)
    (hS : S.tasks = B.tasks) (hk : S.runningAgentsKnown = B.runningAgentsKnown)
    (ha : S.ownArchitect = B.ownArchitect) (hg : S.generation = B.generation)
    (hwm : ∀ w ∈ B.agentWaiters, ¬ (w.task = T.id ∧ w.place = p) → w ∈ S.agentWaiters)
    (hom : ∀ o ∈ S.owed, ¬ (o.task = T.id ∧ o.place = p) → o ∈ B.owed)
    (hra : S.runningAgents = B.runningAgents ∨
      ∃ v : AgentOccupant, v.task = T.id ∧ v.place = p ∧ S.runningAgents = put B.runningAgents v byTaskPlace) :
    AgentInv S := by
  obtain ⟨⟨hkB, hsorted, hcov⟩, hap, hd⟩ := hB
  -- no task stands at the member's place under `T`'s id
  have hoff : ∀ u ∈ B.tasks, ¬ (u.id = T.id ∧ u.«at» = p) := by
    rintro u hu ⟨huid, huat⟩
    apply hp
    rw [← huat, same_task hd hi hu (huid.trans (congrArg Task.id hT).symm), hT]
  have hlive : ∀ u ∈ B.tasks, LiveTask S u → LiveTask B u := by
    rintro u hu ⟨hrun, hchild, htake, hWaits⟩
    refine ⟨hrun, hchild, htake, ?_⟩
    rcases hWaits with ⟨hw, hNot⟩ | ⟨o, ho, h1, h2, h3⟩
    · refine Or.inl ⟨hw, ?_⟩
      rintro ⟨w, hm, h1, h2, h3⟩
      exact hNot ⟨w, hwm w hm (fun h => hoff u hu ⟨h1.symm.trans h.1, h2.symm.trans h.2⟩), h1, h2,
        (invalidAgentWait_congr hg hS ha w).trans h3⟩
    · exact Or.inr ⟨o, hom o ho (fun h => hoff u hu ⟨h1.symm.trans h.1, h2.symm.trans h.2⟩), h1, h2, h3⟩
  have hres : ∀ u : Task, Reserves S u ↔ Reserves B u := fun u => by
    unfold Reserves
    rw [claimOf_frame ha]
  -- a test for an occupant of a task at its place holds of no occupant of `T` at `p`
  have hq : ∀ u ∈ B.tasks, ∀ x : AgentOccupant, x.task = T.id → x.place = p →
      (x.task == u.id && x.place == u.«at» && x.claimAgent != "") = false := by
    intro u hu x hx hx'
    rw [hx, hx']
    cases h1 : (T.id == u.id)
    · simp
    · cases h2 : (p == u.«at»)
      · simp
      · exact absurd ⟨(beq_iff_eq.1 h1).symm, (beq_iff_eq.1 h2).symm⟩ (hoff u hu)
  have hagent : ∀ u ∈ B.tasks, agentOf S u = agentOf B u := by
    intro u hu
    unfold agentOf startIdentity
    rw [claimOf_frame ha, hk]
    rcases hra with hra | ⟨v, hvt, hvp, hra⟩
    · rw [hra]
    · rw [hra, find?_put (hq u hu v hvt hvp) (fun x hx1 hx2 => hq u hu x (hx1.trans hvt) (hx2.trans hvp))]
  have hliveId : ∀ z q, LiveId S z q → LiveId B z q ∧ ¬ (z = T.id ∧ q = p) := by
    rintro z q ⟨u, hu, huz, huq, hlu, hru⟩
    rw [hS] at hu
    exact ⟨⟨u, hu, huz, huq, hlive u hu hlu, (hres u).1 hru⟩,
      fun h => hoff u hu ⟨huz.trans h.1, huq.trans h.2⟩⟩
  have hmemS : ∀ a ∈ S.runningAgents, a ∈ B.runningAgents ∨ (a.task = T.id ∧ a.place = p) := by
    intro a ha'
    rcases hra with hra | ⟨v, hvt, hvp, hra⟩
    · rw [hra] at ha'
      exact Or.inl ha'
    · rw [hra] at ha'
      rcases mem_put ha' with h | rfl
      · exact Or.inl h
      · exact Or.inr ⟨hvt, hvp⟩
  refine ⟨⟨by rw [hk]; exact hkB, ?_, ?_⟩, ?_, ?_⟩
  · rcases hra with hra | ⟨v, -, -, hra⟩
    · rw [hra]
      exact hsorted
    · rw [hra]
      exact put_pairwise_occ hsorted v
  · intro u hu hlu hru
    rw [hS] at hu
    obtain ⟨a, ha', hat, hap', hac, hao⟩ := hcov u hu (hlive u hu hlu) ((hres u).1 hru)
    refine ⟨a, ?_, hat, hap', hac, by rw [hagent u hu]; exact hao⟩
    rcases hra with hra | ⟨v, hvt, hvp, hra⟩
    · rw [hra]
      exact ha'
    · rw [hra]
      exact mem_put_of_ne ha' fun h =>
        hoff u hu ⟨hat.symm.trans (h.1.trans hvt), hap'.symm.trans (h.2.trans hvp)⟩
  · intro a ha' b hb hab hac hbc hla hlb
    obtain ⟨hla', hna⟩ := hliveId _ _ hla
    obtain ⟨hlb', hnb⟩ := hliveId _ _ hlb
    exact hap a ((hmemS a ha').resolve_right hna) b ((hmemS b hb).resolve_right hnb) hab hac hbc hla' hlb'
  · unfold C5Frames.DistinctTasks
    rw [hS]
    exact hd

/-! ## One start of a held start -/

/-- The start of the held start `j` that is its task's own wait keeps the invariant: the retro's hold holds the task,
or the task's place is entered from the wait: the merge taken or already in the issue's base, or the start owed. -/
theorem fromOwn_keeps {B : Stepping} {j : Nat} {s' : State} {effs : List Effect}
    (hv : invalidAgentWait B.s (B.s.agentWaiters.getD j default) = "") (hready : agentWaitReady B.s j = true)
    (hms : memberStanding (B.s.tasks.getD (taskIndex B.s.tasks (B.s.agentWaiters.getD j default).task).1 default)
      (B.s.agentWaiters.getD j default).place = false)
    (h : StartFromOwn B j s' effs) (hB : AgentInv B.s) : AgentInv s' := by
  let w := B.s.agentWaiters.getD j default
  let T := B.s.tasks.getD (taskIndex B.s.tasks w.task).1 default
  let T₀ : Task := { T with wait := "" }
  let waiting : Task := if HoldPoint T₀ then { T₀ with retroHeldTold := [] } else T₀
  let take := (stepAt T T.«at»).1.phase == Merging && takesMergeAtMove B.s waiting
  let mergedBase := (stepAt T T.«at»).1.phase == Merging && waiting.pullState == PullRequestMerged &&
    waiting.pullMergedIntoIssueBase
  have hf := invalidAgentWait_found hv
  obtain ⟨hlt, -, hidT⟩ := C5Frames.taskIndex_found hf
  have hidT' : w.task = T.id := hidT.symm
  have hms' : memberStanding T w.place = false := hms
  have hat : T.«at» = w.place := invalidAgentWait_at_own hv hms
  have hwv : waitView T w.place = T := by simp only [waitView, hms', Bool.false_eq_true, ↓reduceIte]
  obtain ⟨hcl0, hfree0⟩ := wait_free (i := j) (w := w) (t := T) hB.1.1 rfl rfl hv hready
  have hcl : claimOf B.s T T.«at» = w.claim := by
    rw [hat]
    exact hcl0
  have hfree : ∀ b ∈ B.s.runningAgents, b.task ≠ T.id → b.childrenHeld = false →
      agentsMatch (startIdentity B.s T (stepAt T T.«at»).1 w.claim) ⟨b.agent, b.claimAgent⟩ = false := by
    intro b hb hbt hbc
    have h0 := hfree0 b hb hbt hbc
    rw [hwv, ← hat] at h0
    exact h0
  obtain ⟨hRun, hFlag, hOwner⟩ := releaseInput (T := T) hB rfl hv hready
  obtain ⟨hSolo, hNone⟩ := releaseOwn_noAgents (T := T) hB rfl hv hms'
  have hId : waiting.id = T.id := by unfold waiting; split <;> rfl
  have hWait : waiting.wait = "" := by unfold waiting; split <;> rfl
  have hAt : waiting.«at» = T.«at» := by unfold waiting; split <;> rfl
  have hLine : waiting.line = T.line := by unfold waiting; split <;> rfl
  have hOwnRetro : waiting.ownersRetro = T.ownersRetro := by unfold waiting; split <;> rfl
  have hWaitingRun : waiting.state = TaskRunning := by unfold waiting; split <;> exact hRun
  have hWaitingFlag : waiting.agentHeldByChildren = false := by unfold waiting; split <;> exact hFlag
  have hWaitingSolo : grouped waiting = false := (grouped_congr hLine hAt).trans hSolo
  have hStep : stepAt waiting waiting.«at» = stepAt T T.«at» := by rw [stepAt_congr hLine, hAt]
  have hClaim : claimOf B.s waiting waiting.«at» = w.claim := by
    rw [claimOf_congr hLine hOwnRetro, hAt]
    exact hcl
  have hFound : (stepAt T T.«at»).2 = true := by
    rw [hat]
    exact (invalidAgentWait_wants hv).1
  let matches := fun o : Owed => o.task == T.id && o.place == T.«at» && o.role == (stepAt T T.«at»).1.role
  have hMatch : ∀ o, matches o = true → o.task = T.id := by
    intro o hm
    simp only [matches, Bool.and_eq_true, beq_iff_eq] at hm
    exact hm.1.1
  have hLeft : leftAgents B.s T.id = B.s.runningAgents := by
    rw [left_eq hB.1.1]
    exact List.filter_eq_self.2 fun a ha => bne_iff_ne.2 (hNone a ha)
  unfold StartFromOwn at h
  dsimp only at h
  obtain ⟨h1, h2, h3, h4⟩ := h
  rcases hr0 : (retroHoldOf B.s T₀).2 with _ | _
  · rcases htk : take with _ | _
    · rcases hmb : mergedBase with _ | _
      · -- the start owed from the wait
        obtain ⟨hs, -⟩ := h4 hr0 htk hmb
        subst hs
        obtain ⟨F, FR, hOwned, hUnique, hRetro⟩ :=
          releaseFrame (j := j) hB hlt rfl hId hLine hidT' rfl rfl rfl rfl rfl rfl rfl
          (releaseOwed (m := matches) rfl hMatch (by simp))
        refine soloRelease_ready hB F FR hOwned hUnique hRetro hNone hWait hWaitingSolo hWaitingFlag rfl hOwner
          hWaitingRun hAt hStep hFound hClaim ?_ rfl hfree
        exact ⟨_, List.mem_append_right _ List.mem_singleton_self, hId.symm, hAt.symm, by rw [hStep]⟩
      · -- the merge already in the issue's base: the task stays at its merge, which reserves no agent
        obtain ⟨hs, -⟩ := h3 hr0 htk hmb
        subst hs
        obtain ⟨F, FR, hOwned, hUnique, hRetro⟩ :=
          releaseFrame (j := j) hB hlt rfl hId hLine hidT' rfl rfl rfl rfl rfl rfl rfl
          (releaseOwed (m := matches) (extra := []) (by rw [List.append_nil]) hMatch (by simp))
        refine soloRelease_quiet hB F FR hOwned hUnique hRetro rfl hNone hWait hWaitingSolo hWaitingFlag rfl hOwner ?_
        rintro ⟨-, _, _, _, _, hmg, _⟩
        simp only [mergedBase, Bool.and_eq_true, beq_iff_eq] at hmb
        exact hmg (by rw [hStep]; exact hmb.1.1)
    · -- the merge taken: the task verifies
      obtain ⟨hs, -⟩ := h2 hr0 htk
      subst hs
      let X : Task := { waiting with state := TaskVerifying }
      obtain ⟨F, FR, hOwned, hUnique, hRetro⟩ := releaseFrame (j := j) hB hlt rfl (X := X) hId hLine hidT' rfl rfl
        rfl rfl rfl rfl rfl (releaseOwed (m := matches) (extra := []) (by rw [List.append_nil]) hMatch (by simp))
      exact soloRelease_quiet hB F FR hOwned hUnique hRetro hLeft hNone hWait hWaitingSolo hWaitingFlag rfl hOwner
        (fun hX => verifying_ne_running hX.1.1)
  · -- the retro's hold: the task is held for its children
    obtain ⟨hs, -⟩ := h1 hr0
    subst hs
    let fresh := !T₀.retroHeldTold.contains (retroHoldOf B.s T₀).1.code
    let X : Task := { T₀ with
      state := TaskHeldForChildren
      retroHeldTold := if fresh = true then sortStrings (T₀.retroHeldTold ++ [(retroHoldOf B.s T₀).1.code])
        else T₀.retroHeldTold }
    obtain ⟨F, FR, hOwned, hUnique, hRetro⟩ := releaseFrame (j := j) hB hlt (T := T) (X := X) rfl rfl rfl hidT'
      rfl rfl rfl rfl rfl rfl rfl (fun _ _ => Iff.rfl)
    have hShape : heldRetroAgents B.s T = B.s.runningAgents ∨
        ∃ v : AgentOccupant, v.task = T.id ∧ v.place = T.«at» ∧ v.childrenHeld = false ∧
          T.id ≠ "" ∧ heldRetroAgents B.s T = put B.s.runningAgents v byTaskPlace := by
      unfold heldRetroAgents
      split
      · unfold startedAgents
        split
        · rename_i hc
          exact Or.inr ⟨_, rfl, rfl, rfl, hc.2.1, rfl⟩
        · exact Or.inl rfl
      · exact Or.inl rfl
    have hPut : PutAgents B.s.runningAgents (heldRetroAgents B.s T) T.id :=
      hShape.imp id fun ⟨v, hid, _, _, _, hr⟩ => ⟨v, hid, hr⟩
    have hQuiet {s : State} (p : Int64) (hkey : LiveKey s X p) : False := by
      rcases hkey with ⟨_, hl⟩ | hm
      · exact heldForChildren_ne_running hl.1
      · exact (Bool.false_ne_true (hSolo.symm.trans (memberStanding_parts hm.2.1).2.2.1))
    refine soloRelease_keeps hB F FR hOwned hUnique hRetro hPut hNone rfl hSolo hFlag rfl hOwner
      (fun p hl _ => (hQuiet p hl).elim) ?_ ?_
    · intro a ha hx
      rcases hShape with hEq | ⟨v, _, hp, hc, hid, hEq⟩
      · exact (hNone a (hEq ▸ ha) hx).elim
      · rw [hEq] at ha
        rcases mem_put ha with ha | rfl
        · exact (hNone a ha hx).elim
        · exact ⟨hc, hid, Or.inr (Or.inl ⟨rfl, hp⟩)⟩
    · intro a _ _ hl
      obtain ⟨u, hu, hi, hl, _⟩ := hl
      exact (hQuiet a.place (F.same hu hi ▸ hl)).elim

private theorem memberRelease_ready {B S : State} {i j : Nat} {T : Task} {m : Owed → Bool} {n : Owed}
    (hB : AgentInv B) (hi : i < B.tasks.length) (hT : B.tasks.getD i default = T) (ht : T ∈ B.tasks)
    (hj : j < B.agentWaiters.length)
    (hIndex : (taskIndex B.tasks (B.agentWaiters.getD j default).task).1 = i)
    (hId : (B.agentWaiters.getD j default).task = T.id)
    (hv : invalidAgentWait B (B.agentWaiters.getD j default) = "")
    (hm : memberStanding T (B.agentWaiters.getD j default).place = true)
    (hrun : T.state = TaskRunning) (hFlag : T.agentHeldByChildren = false)
    (hOwner : B.childrenWait.owner ≠ "" → B.childrenWait.owner ≠ T.id)
    (hTasks : S.tasks = B.tasks) (hRuns : S.openRuns = B.openRuns)
    (hKnown : S.runningAgentsKnown = B.runningAgentsKnown) (hGen : S.generation = B.generation)
    (hArch : S.ownArchitect = B.ownArchitect) (hChild : S.childrenWait.owner = B.childrenWait.owner)
    (hQueue : S.agentWaiters = B.agentWaiters.take j ++ B.agentWaiters.drop (j + 1))
    (hOwed : S.owed = B.owed.filter (fun o => !m o) ++ [n]) :
    let w := B.agentWaiters.getD j default
    let p := w.place
    let stp := (stepAt T p).1
    (∀ o, m o = true → o.task = T.id ∧ o.place = p) →
    n.task = T.id → n.place = p → n.role = stp.role →
    claimOf B T p = w.claim →
    S.runningAgents = startedAgents B (memberView T p) stp w.claim →
    (∀ b ∈ B.runningAgents, b.task ≠ T.id → b.childrenHeld = false →
      agentsMatch (startIdentity B (memberView T p) stp w.claim) ⟨b.agent, b.claimAgent⟩ = false) →
    groupAgentRunning B (memberView T p) p (startIdentity B (memberView T p) stp w.claim) = false →
    AgentInv S := by
  intro w p stp hMatch hNTask hNPlace hNRole hClaim hAgents hFree hGroupFree
  have hTwait := (memberStanding_parts hm).2.1
  have hGroup := (memberStanding_parts hm).2.2.1
  have hPlace := (memberStanding_parts hm).2.2.2
  have hStep := isStepPlace_eq_true (mem_groupOf_isStepPlace (isStepPlace_of_grouped hGroup) hPlace)
  have hNot := StartAgentMove.validWait_not_taken hv
  rw [hIndex, hT] at hNot
  have hMembers := hB.1.members
  have hNoAt : ¬ ∃ v ∈ S.agentWaiters, v.task = T.id ∧ v.place = p ∧ invalidAgentWait S v = "" := by
    rintro ⟨v, hvMem, hvT, hvP, hvV⟩
    rw [hQueue, ← List.eraseIdx_eq_take_drop_succ] at hvMem
    have hValid := HandGroup.invalidAgentWait_congr hGen hTasks hArch v
    exact memberWait_removed hj (hMembers.2.2.1.memberWaitsUnique hB.1.owned) hv
      (by rw [hIndex, hT]; exact hm) v hvMem (hvT.trans hId.symm) hvP (hValid.symm.trans hvV)
  have hValid (v : AgentWaiter) : invalidAgentWait S v = invalidAgentWait B v :=
    HandGroup.invalidAgentWait_congr hGen hTasks hArch v
  have hSub : S.agentWaiters.Sublist B.agentWaiters := by
    rw [hQueue, ← List.eraseIdx_eq_take_drop_succ]
    exact List.eraseIdx_sublist _ _
  have hWaitAt {q : Int64} (hq : q ≠ p) :
      (∃ v ∈ S.agentWaiters, v.task = T.id ∧ v.place = q ∧ invalidAgentWait S v = "") ↔
      ∃ v ∈ B.agentWaiters, v.task = T.id ∧ v.place = q ∧ invalidAgentWait B v = "" := by
    constructor
    · rintro ⟨v, hvm, hvt, hvp, hValidV⟩
      exact ⟨v, hSub.subset hvm, hvt, hvp, (hValid v).symm.trans hValidV⟩
    · rintro ⟨v, hvm, hvt, hvp, hValidV⟩
      refine ⟨v, ?_, hvt, hvp, (hValid v).trans hValidV⟩
      rw [hQueue]
      exact mem_remove_of_ne hvm fun he => hq (hvp.symm.trans (congrArg AgentWaiter.place he))
  have hOweAt {q : Int64} (hq : q ≠ p) (P : Owed → Prop) :
      (∃ o ∈ S.owed, o.task = T.id ∧ o.place = q ∧ P o) ↔
      ∃ o ∈ B.owed, o.task = T.id ∧ o.place = q ∧ P o := by
    constructor
    · rintro ⟨o, ho, hot, hop, hP⟩
      rw [hOwed, List.mem_append, List.mem_singleton, List.mem_filter] at ho
      rcases ho with ⟨ho, _⟩ | rfl
      · exact ⟨o, ho, hot, hop, hP⟩
      · exact (hq (hop.symm.trans hNPlace)).elim
    · rintro ⟨o, ho, hot, hop, hP⟩
      have hOff : m o = false := Bool.eq_false_iff.2 fun he => hq (hop.symm.trans (hMatch _ he).2)
      refine ⟨o, ?_, hot, hop, hP⟩
      rw [hOwed]
      exact List.mem_append_left _ (List.mem_filter.2 ⟨ho, by rw [hOff]; rfl⟩)
  have hOtherKey {q : Int64} (hq : q ≠ p) : LiveKey S T q ↔ LiveKey B T q := by
    have hMemOwe := hOweAt hq (fun _ => True)
    simp only [and_true] at hMemOwe
    have hSibling : MemberLive S T q ↔ MemberLive B T q := by
      simp only [MemberLive, hRuns, hGen, hMemOwe]
    unfold LiveKey
    rw [hSibling]
    by_cases he : q = T.«at»
    · subst q
      unfold LiveTask
      rw [show MemberWaitsAt S T ↔ MemberWaitsAt B T from hWaitAt hq, hOweAt hq]
    · simp [he]
  have hSelected : LiveKey S T p := by
    have hn : n ∈ S.owed := by rw [hOwed]; exact List.mem_append_right _ List.mem_singleton_self
    by_cases he : p = T.«at»
    · refine Or.inl ⟨he, hrun, hFlag, (fun _ => he ▸ hNot), Or.inr ⟨n, hn, hNTask, hNPlace.trans he, ?_⟩⟩
      exact hNRole.trans (congrArg (fun q => (stepAt T q).1.role) he)
    · exact Or.inr ⟨he, hm, hNot, Or.inr ⟨n, hn, hNTask, hNPlace⟩⟩
  have hTask {u : Task} (hu : u ∈ B.tasks) (he : u.id = T.id) : u = T :=
    (same_task hB.2.2 hi hu (he.trans (congrArg Task.id hT).symm)).trans hT
  have htS : T ∈ S.tasks := by rwa [hTasks]
  have hNoRow (a : AgentOccupant) (ha : a ∈ B.runningAgents) (haT : a.task = T.id) : a.place ≠ p := by
    intro he
    obtain ⟨u, hu, huT, hStand⟩ := hB.1.stands a ha
    rw [hTask hu (huT.trans haT)] at hStand
    rcases hStand with h | h | ⟨_, h⟩
    · exact heldForChildren_ne_running (h.symm.trans hrun)
    · exact Bool.false_ne_true (hFlag.symm.trans h)
    · have hw : w ∈ B.agentWaiters := by simpa [w, List.getD_eq_getElem?_getD, hj] using
        (List.getElem_mem (l := B.agentWaiters) hj)
      exact h ⟨w, hw, hId, he.symm, hv⟩
  obtain ⟨F, FR, hOwn, hUnique, hRetro⟩ := releaseFrame (j := j) hB hi hT rfl rfl hId
    (by rw [hTasks, ← hT, C5Frames.set_getD_self]) hQueue hKnown hArch hGen hChild hRuns
    (releaseOwed hOwed (fun o ho => (hMatch o ho).1) (by simpa using hNTask))
  let ident := startIdentity B (memberView T p) stp w.claim
  let row : AgentOccupant := { task := T.id, place := p, agent := ident.planned, claimAgent := ident.claim }
  have hClaimS := (claimOf_frame hArch T p).trans hClaim
  have hShape :
      (¬ ReservesAt S T p ∧ S.runningAgents = B.runningAgents) ∨
      (w.claim ≠ "" ∧ stp.owner = false ∧ T.id ≠ "" ∧ S.runningAgents = put B.runningAgents row byTaskPlace) := by
    rw [hAgents]
    unfold startedAgents
    split
    · rename_i he
      exact Or.inr ⟨he.2.2.1, he.2.2.2.1, he.2.1, rfl⟩
    · rename_i he
      refine Or.inl ⟨fun hr => he ?_, rfl⟩
      exact ⟨hB.1.1, hr.1, by simpa only [hClaimS] using hr.2.2.1, hr.2.2.2.1, hr.2.2.2.2.1⟩
  have hPut : PutAgents B.runningAgents S.runningAgents T.id :=
    hShape.elim (fun h => Or.inl h.2) (fun h => Or.inr ⟨row, rfl, h.2.2.2⟩)
  have hEA := hPut.entry
  have hSnap := snapshotBut_of hB.1 [T.id]
  have hReal (a : AgentOccupant) (ha : a ∈ S.runningAgents) :
      a ∈ B.runningAgents ∨ (a = row ∧ w.claim ≠ "" ∧ stp.owner = false ∧ T.id ≠ "") := by
    rcases hShape with ⟨_, he⟩ | ⟨hc, how, hid, he⟩
    · exact Or.inl (by rwa [he] at ha)
    · rw [he] at ha
      exact (mem_put ha).imp id (fun he' => ⟨he', hc, how, hid⟩)
  have hBack (a : AgentOccupant) (ha : a ∈ B.runningAgents) (hl : LiveKeyId S a.task a.place) :
      LiveKeyId B a.task a.place := by
    obtain ⟨u, hu, hut, hl, hs⟩ := hl
    rw [hTasks] at hu
    by_cases he : a.task = T.id
    · have hEq := hTask hu (hut.trans he)
      subst u
      exact ⟨T, ht, hut, (hOtherKey (hNoRow a ha he)).1 hl, (FR.keeps.reservesAt T _).1 hs⟩
    · exact ⟨u, hu, hut, (FR.keeps.liveKey (fun hu' => he (hut.symm.trans hu')) _).1 hl,
        (FR.keeps.reservesAt u _).1 hs⟩
  have hAgentFrame (q : Int64) (hq : q ≠ p) :
      startIdentity S (memberView T q) (stepAt T q).1 (claimOf S T q) =
      startIdentity B (memberView T q) (stepAt T q).1 (claimOf B T q) := by
    rw [claimOf_frame hArch]
    unfold startIdentity
    simp only [hKnown]
    rcases hShape with ⟨_, he⟩ | ⟨_, _, _, he⟩
    · rw [he]
    · rw [he, find?_put (by simp [row, memberView, hq, Ne.symm hq])
        (fun v _ hq' => by simp [row, memberView, hq', hq, Ne.symm hq])]
  have hCross (a : AgentOccupant) (ha : a ∈ B.runningAgents) (hc : a.childrenHeld = false)
      (hl : LiveKeyId S a.task a.place) : agentsMatch ident ⟨a.agent, a.claimAgent⟩ = false := by
    by_cases he : a.task = T.id
    · obtain ⟨u, hu, huT, hk, hr⟩ := hBack a ha hl
      rw [hTask hu (huT.trans he)] at hk hr
      exact groupAgentRunning_live_apart hB.1.1 hm ha he (hNoRow a ha he) hc hk hr hGroupFree
    · exact hFree a ha he hc
  have hInputLookup {x : String} (he : x = T.id) : taskWithId B x = some T := by
    rw [he, ← hId, taskWithId_eq, if_pos (invalidAgentWait_found hv), hIndex, hT]
  have hLookup {x : String} (he : x = T.id) : taskWithId S x = some T := by rw [he, F.lookupSelf]
  have hLookupTask {x : String} {t : Task} (he : x = T.id) (ht' : t ∈ (taskWithId S x).toList) : t = T := by
    rwa [hLookup he, Option.toList_some, List.mem_singleton] at ht'
  have hNewMembers : SnapshotMemberClauses S := by
    refine entry_member_clauses F FR hEA hSnap.2.2.2.2.2.2 ?_ ?_ ?_ ?_ hUnique
      (fun hs => ((by decide : ("" : String) ≠ WaitAgent) (hTwait.symm.trans hs)).elim)
      (fun hs => (Bool.false_ne_true (hFlag.symm.trans hs)).elim)
      (fun hn he => (hOwner (by rwa [← hChild]) (hChild.symm.trans he)).elim) (Or.inl hChild)
    · intro a ha he t ht' hs
      rw [hLookupTask he ht'] at hs ⊢
      rcases hReal a ha with ha | ⟨rfl, _, _, _⟩
      · exact hMembers.1 a ha T (by simp [hInputLookup he]) hs
      · exact startIdentity_planned _ _ _ _
    · intro _ _ he t ht'
      rw [hLookupTask he ht']
      exact hTwait
    · intro v hvMem hvT hvV t ht' hStand o ho hot
      rw [hLookupTask hvT ht'] at hStand
      have hvp : v.place ≠ p := fun he => hNoAt ⟨v, hvMem, hvT, he, hvV⟩
      intro hop
      obtain ⟨o', ho', hot', hop', _⟩ :=
        (hOweAt hvp (fun _ => True)).1 ⟨o, ho, hot.trans hvT, hop, True.intro⟩
      exact hMembers.2.1.1 v (hSub.subset hvMem) ((hValid v).symm.trans hvV) T
        (by simp [hInputLookup hvT]) hStand o' ho' (hot'.trans hvT.symm) hop'
    · intro v _ he hr
      exact (((HeldRelease.revivableAfterTaskWaitClear_iff (hLookup he)).1 hr).2.2.1 hTwait).elim
  refine inv_of_frame F (entered_keeps F FR hEA hSnap (apartBut_of' hB.2.1 _) ?_ ?_ ?_ hOwn hNewMembers hRetro ?_)
  · intro q hl hs
    by_cases he : q = p
    · subst q
      rcases hShape with ⟨hn, _⟩ | ⟨hc, _, _, he⟩
      · exact (hn hs).elim
      · have hMem : row ∈ S.runningAgents := by rw [he]; exact mem_put_self _ _ _
        exact ⟨row, hMem, rfl, rfl, rfl, startedRow_occupies (hKnown.trans hB.1.1)
          (hEA.sorted hB.1.2.1) rfl hClaimS hc hMem⟩
    · obtain ⟨a, ha, hat, hap, hc, hOcc⟩ :=
        hB.1.2.2.1 T ht q ((hOtherKey he).1 hl) ((FR.keeps.reservesAt T q).1 hs)
      have ha' : a ∈ S.runningAgents := by
        rcases hShape with ⟨_, he'⟩ | ⟨_, _, _, he'⟩
        · rwa [he']
        · rw [he']
          exact mem_put_of_ne ha fun h => he (hap.symm.trans h.2)
      exact ⟨a, ha', hat, hap, hc, by rwa [hAgentFrame q he]⟩
  · intro a ha hat
    rcases hReal a ha with ha | ⟨rfl, hc, how, hid⟩
    · obtain ⟨hc, t, ht', hID, hOwner', hKind⟩ := hB.1.rows a ha
      have he := hTask ht' (hID.trans hat)
      subst t
      refine ⟨hc, T, htS, hID, by rwa [hChild], ?_⟩
      simpa only [hOtherKey (hNoRow a ha hat), (FR.keeps.reservesAt T a.place),
        OwnerRow, MergeRow, UnclaimedRetroRow, HeldRow, HeldRetroRow, StandingMemberRow, AcceptanceRow,
        RowStands, hChild, hWaitAt (hNoRow a ha hat)] using hKind
    · have hn : S.childrenWait.owner ≠ T.id := by
        rw [hChild]
        intro he
        exact hOwner (by rwa [he]) he
      refine ⟨rfl, T, htS, rfl, hn, ?_⟩
      by_cases hAcc : stp.phase = Accepting
      · by_cases he : p = T.«at»
        · exact Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr
            ⟨hrun, he, by rw [← he]; exact hAcc, hTwait⟩)))))))
        · exact Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inl
            ⟨⟨Or.inl hrun, hTwait, hn⟩, hrun, he, List.contains_iff_mem.2 hPlace,
              hGroup, hNot, hNoAt⟩)))))))
      · exact Or.inl ⟨hSelected, hid, hStep.1, by rwa [hClaimS], how, hStep.2.2, hAcc⟩
  · intro a ha hat
    refine ⟨T, htS, hat.symm, Or.inr (Or.inr ⟨hTwait, ?_⟩)⟩
    by_cases he : a.place = p
    · rw [he]
      exact hNoAt
    · have ha' := (hReal a ha).resolve_right (fun h => he (congrArg AgentOccupant.place h.1))
      obtain ⟨u, hu, hi', hs⟩ := hB.1.stands a ha'
      rw [hTask hu (hi'.trans hat)] at hs
      rcases hs with hs | hs | ⟨_, hs⟩
      · exact (heldForChildren_ne_running (hs.symm.trans hrun)).elim
      · exact (Bool.false_ne_true (hFlag.symm.trans hs)).elim
      · exact fun hv' => hs ((hWaitAt he).1 hv')
  · intro a ha hat hac hal b hb hab hbc hbl
    have hal' : LiveKeyId S a.task a.place := hat.symm ▸ hal
    rcases hReal a ha with ha | ⟨rfl, _, _, _⟩
    · rcases hReal b hb with hb | ⟨rfl, _, _, _⟩
      · exact hB.2.1 a ha b hb hab hac hbc (hBack a ha hal') (hBack b hb hbl)
      · rw [agentsMatch_comm]
        exact hCross a ha hac hal'
    · rcases hReal b hb with hb | ⟨rfl, _, _, _⟩
      · exact hCross b hb hbc hbl
      · exact (hab rfl).elim

/-- The released member owes its start at its own key; no other member loses its wait or occupant. -/
theorem fromMember_keeps {B : Stepping} {j : Nat} {s' : State} {effs : List Effect}
    (hj : j < B.s.agentWaiters.length)
    (hv : invalidAgentWait B.s (B.s.agentWaiters.getD j default) = "") (hready : agentWaitReady B.s j = true)
    (hms : memberStanding (B.s.tasks.getD (taskIndex B.s.tasks (B.s.agentWaiters.getD j default).task).1 default)
      (B.s.agentWaiters.getD j default).place = true)
    (h : StartFromMember B j s' effs) (hB : AgentInv B.s) : AgentInv s' := by
  let w := B.s.agentWaiters.getD j default
  let T := B.s.tasks.getD (taskIndex B.s.tasks w.task).1 default
  let take := (stepAt T w.place).1.phase == Merging && takesMergeAtMove B.s (memberView T w.place)
  let mergedBase := (stepAt T w.place).1.phase == Merging &&
    (memberView T w.place).pullState == PullRequestMerged && (memberView T w.place).pullMergedIntoIssueBase
  have hf := invalidAgentWait_found hv
  obtain ⟨hlt, hTask, hidT⟩ := C5Frames.taskIndex_found hf
  have hidT' : w.task = T.id := hidT.symm
  have hms' : memberStanding T w.place = true := hms
  have hwv : waitView T w.place = memberView T w.place := by simp only [waitView, hms', ↓reduceIte]
  obtain ⟨hcl, hfree0⟩ := wait_free (i := j) (w := w) (t := T) hB.1.1 rfl rfl hv hready
  have hfree : ∀ b ∈ B.s.runningAgents, b.task ≠ T.id → b.childrenHeld = false →
      agentsMatch (startIdentity B.s (memberView T w.place) (stepAt T w.place).1 w.claim) ⟨b.agent, b.claimAgent⟩ =
        false := by
    intro b hb hbt hbc
    have h0 := hfree0 b hb hbt hbc
    rw [hwv] at h0
    exact h0
  obtain ⟨hRun, hFlag, hOwner⟩ := releaseInput (T := T) hB rfl hv hready
  have hGrouped := (memberStanding_parts hms').2.2.1
  have hInGroup := (memberStanding_parts hms').2.2.2
  have hStep := isStepPlace_eq_true (mem_groupOf_isStepPlace (isStepPlace_of_grouped hGrouped) hInGroup)
  have hIdentity : WaitAgentOf B.s w = startIdentity B.s (memberView T w.place) (stepAt T w.place).1 w.claim := by
    unfold WaitAgentOf
    rw [taskWithId_eq, if_pos hf]
    dsimp only
    rw [hwv, stepAt_congr (u := memberView T w.place) (t := T) rfl w.place, if_pos hStep.1]
  have hNoGroupBusy := (waitReady_iff B.s j).2 hready |>.2.2.2.1
  unfold MemberHolds at hNoGroupBusy
  rw [taskWithId_eq, if_pos hf] at hNoGroupBusy
  have hGroupFree :
      groupAgentRunning B.s (memberView T w.place) w.place
        (startIdentity B.s (memberView T w.place) (stepAt T w.place).1 w.claim) = false := by
    apply Bool.eq_false_iff.2
    intro he
    exact hNoGroupBusy ⟨hms', by rw [hwv, hIdentity]; exact he⟩
  have hb : ((stepAt T w.place).1.phase == Merging) = false := beq_eq_false_iff_ne.2 hStep.2.2
  have htk : take = false := by simp only [take, hb, Bool.false_and]
  have hmb : mergedBase = false := by simp only [mergedBase, hb, Bool.false_and]
  obtain ⟨hs, -⟩ := h.2.2 htk hmb
  subst hs
  refine memberRelease_ready hB hlt (T := T) rfl hTask hj rfl hidT' hv hms' hRun hFlag hOwner
    rfl rfl rfl rfl rfl rfl rfl rfl ?_ rfl rfl rfl hcl rfl hfree hGroupFree
  intro o ho
  simp only [Bool.and_eq_true, beq_iff_eq] at ho
  exact ho.1

/-- A start of a held start the event may start keeps the invariant: its task's own wait (`fromOwn_keeps`) or a
standing member's (`fromMember_keeps`). -/
theorem startFrom_keeps {B : Stepping} {j : Nat} {s' : State} {effs : List Effect} (hr : StartReady B.s j)
    (h : StartFrom B j s' effs) (hB : AgentInv B.s) : AgentInv s' := by
  have hv : invalidAgentWait B.s (B.s.agentWaiters.getD j default) = "" := (staleWait_eq _ _).symm.trans hr.2.2.1
  have hready : agentWaitReady B.s j = true := (waitReady_iff _ _).1 hr.2.2.2
  unfold StartFrom at h
  dsimp only at h
  cases hms : memberStanding
      (B.s.tasks.getD (taskIndex B.s.tasks (B.s.agentWaiters.getD j default).task).1 default)
      (B.s.agentWaiters.getD j default).place
  · exact fromOwn_keeps hv hready hms (h.1 hms) hB
  · have hj : j < B.s.agentWaiters.length := by
      by_contra hn
      have hNonzero := hr.1
      rw [List.getD_eq_getElem?_getD, List.getElem?_eq_none (Nat.le_of_not_gt hn)] at hNonzero
      exact hNonzero rfl
    exact fromMember_keeps hj hv hready hms (h.2 hms) hB

/-- The start of a held start of a task in no group of joined steps (`agentAvailable`'s start of its task's own wait,
`StartFromOwn`) takes that wait, the one at its task's place, out of the queue, and puts its task back at its index, of
its id and place, waiting for nothing. -/
theorem ownStart_clears {B : Stepping} {j : Nat} {s' : State} {effs : List Effect} (hr : StartReady B.s j)
    (h : StartFrom B j s' effs)
    (hg : grouped (B.s.tasks.getD (taskIndex B.s.tasks (B.s.agentWaiters.getD j default).task).1 default) = false) :
    s'.agentWaiters = B.s.agentWaiters.take j ++ B.s.agentWaiters.drop (j + 1) ∧
      (B.s.agentWaiters.getD j default).task =
        (B.s.tasks.getD (taskIndex B.s.tasks (B.s.agentWaiters.getD j default).task).1 default).id ∧
      (B.s.agentWaiters.getD j default).place =
        (B.s.tasks.getD (taskIndex B.s.tasks (B.s.agentWaiters.getD j default).task).1 default).«at» ∧
      ∃ X : Task, s'.tasks = B.s.tasks.set (taskIndex B.s.tasks (B.s.agentWaiters.getD j default).task).1 X ∧
        X.id = (B.s.tasks.getD (taskIndex B.s.tasks (B.s.agentWaiters.getD j default).task).1 default).id ∧
        X.«at» = (B.s.tasks.getD (taskIndex B.s.tasks (B.s.agentWaiters.getD j default).task).1 default).«at» ∧
        X.wait = "" := by
  let w := B.s.agentWaiters.getD j default
  let T := B.s.tasks.getD (taskIndex B.s.tasks w.task).1 default
  let T₀ : Task := { T with wait := "" }
  let waiting : Task := if HoldPoint T₀ then { T₀ with retroHeldTold := [] } else T₀
  let take := (stepAt T T.«at»).1.phase == Merging && takesMergeAtMove B.s waiting
  let mergedBase := (stepAt T T.«at»).1.phase == Merging && waiting.pullState == PullRequestMerged &&
    waiting.pullMergedIntoIssueBase
  have hv : invalidAgentWait B.s (B.s.agentWaiters.getD j default) = "" := (staleWait_eq _ _).symm.trans hr.2.2.1
  have hf := invalidAgentWait_found hv
  obtain ⟨-, -, hidT⟩ := C5Frames.taskIndex_found hf
  have hms : memberStanding (B.s.tasks.getD (taskIndex B.s.tasks (B.s.agentWaiters.getD j default).task).1 default)
      (B.s.agentWaiters.getD j default).place = false := by
    simp only [memberStanding, hg, Bool.and_false, Bool.false_and]
  have hat := invalidAgentWait_at_own hv hms
  refine ⟨(StartFrom.frame h).1, hidT.symm, hat.symm, ?_⟩
  unfold StartFrom at h
  dsimp only at h
  have h := h.1 hms
  unfold StartFromOwn at h
  dsimp only at h
  obtain ⟨h1, h2, h3, h4⟩ := h
  rcases hr0 : (retroHoldOf B.s T₀).2 with _ | _
  · rcases htk : take with _ | _
    · rcases hmb : mergedBase with _ | _
      · obtain ⟨hs, -⟩ := h4 hr0 htk hmb
        subst hs
        refine ⟨_, rfl, ?_⟩
        split <;> exact ⟨rfl, rfl, rfl⟩
      · obtain ⟨hs, -⟩ := h3 hr0 htk hmb
        subst hs
        refine ⟨_, rfl, ?_⟩
        split <;> exact ⟨rfl, rfl, rfl⟩
    · obtain ⟨hs, -⟩ := h2 hr0 htk
      subst hs
      refine ⟨_, rfl, ?_⟩
      split <;> exact ⟨rfl, rfl, rfl⟩
  · obtain ⟨hs, -⟩ := h1 hr0
    subst hs
    exact ⟨_, rfl, rfl, rfl, rfl⟩

/-! ## The passes of an agent-available fact -/

/-- Dropping only invalid waits leaves the live keys and their occupant rows unchanged. -/
theorem filterStale_keeps (s : State) (keep : AgentWaiter → Bool) (last : Core.EffectID) (h : AgentInv s)
    (hKeep : ∀ w ∈ s.agentWaiters, invalidAgentWait s w = "" → keep w = true) :
    AgentInv { s with agentWaiters := s.agentWaiters.filter keep, lastEffect := last } := by
  let out := { s with agentWaiters := s.agentWaiters.filter keep, lastEffect := last }
  have hs : out.agentWaiters.Sublist s.agentWaiters := List.filter_sublist
  have hv (w : AgentWaiter) : invalidAgentWait out w = invalidAgentWait s w :=
    HandGroup.invalidAgentWait_congr rfl rfl rfl w
  have hAt (id : String) (p : Int64) :
      (∃ w ∈ out.agentWaiters, w.task = id ∧ w.place = p ∧ invalidAgentWait out w = "") ↔
      ∃ w ∈ s.agentWaiters, w.task = id ∧ w.place = p ∧ invalidAgentWait s w = "" := by
    constructor
    · rintro ⟨w, hm, hi, hp, hValid⟩
      exact ⟨w, hs.subset hm, hi, hp, (hv w).symm.trans hValid⟩
    · rintro ⟨w, hm, hi, hp, hValid⟩
      exact ⟨w, List.mem_filter.2 ⟨hm, hKeep w hm hValid⟩, hi, hp, (hv w).trans hValid⟩
  have hKey (t : Task) (p : Int64) : LiveKey out t p ↔ LiveKey s t p := by
    simp only [LiveKey, LiveTask, MemberWaitsAt, MemberLive, hAt,
      show out.openRuns = s.openRuns from rfl, show out.generation = s.generation from rfl,
      show out.owed = s.owed from rfl]
  refine ⟨RunningSnapshot.of_parts h.1.1 h.1.2.1 ?_ ?_ ?_
    (fun w hw' => h.1.owned w (hs.subset hw')) ?_ h.1.retroPlaces, ?_, h.2.2⟩
  · exact fun t ht p hl hr => h.1.2.2.1 t ht p ((hKey t p).1 hl) hr
  · intro a ha
    obtain ⟨hc, t, ht, hid, hUnheld, hRow⟩ := h.1.rows a ha
    refine ⟨hc, t, ht, hid, hUnheld, ?_⟩
    change (LiveKey out t a.place ∧ ReservesAt out t a.place) ∨ OwnerRow out a t ∨ MergeRow out a t ∨
      UnclaimedRetroRow out a t ∨ HeldRow out a t ∨ HeldRetroRow out a t ∨ PlaceZeroRow a t ∨
      StandingMemberRow out a t ∨ AcceptanceRow out a t
    rw [hKey]
    simpa only [StandingMemberRow, hAt, OwnerRow, MergeRow, UnclaimedRetroRow, HeldRow, HeldRetroRow,
      AcceptanceRow, RowStands, show out.childrenWait.owner = s.childrenWait.owner from rfl,
      show ReservesAt out t a.place = ReservesAt s t a.place from rfl] using hRow
  · rintro a ha
    obtain ⟨t, ht, hid, hst⟩ := h.1.stands a ha
    refine ⟨t, ht, hid, ?_⟩
    change t.state = TaskHeldForChildren ∨ t.agentHeldByChildren = true ∨
      (t.wait = "" ∧ ¬ ∃ w ∈ out.agentWaiters, w.task = t.id ∧ w.place = a.place ∧ invalidAgentWait out w = "")
    rwa [hAt]
  · exact StartAgentMove.memberClauses_sublist h.1.members rfl rfl rfl rfl (fun _ ha => ha) hs (fun _ ho => ho)
  · intro a ha b hb hab hca hcb hla hlb
    have hBack {id : String} {p : Int64} (hh : LiveKeyId out id p) : LiveKeyId s id p := by
      obtain ⟨t, ht, hid, hl, hr⟩ := hh
      exact ⟨t, ht, hid, (hKey t p).1 hl, hr⟩
    exact h.2.1 a ha b hb hab hca hcb (hBack hla) (hBack hlb)

/-- Reconciliation retains every valid wait, so each live key keeps its reservation. -/
theorem reconcile_keeps (s : State) (at_ : Core.Time) (h : AgentInv s) : AgentInv (reconciled s at_).s := by
  exact filterStale_keeps s _ _ h (fun w _ hw => by simp only [staleWait_eq, hw, beq_self_eq_true, Bool.or_true])

/-- A starting pass keeps the invariant: each start of a held start keeps it (`startFrom_keeps`), and each held start
it passes over changes nothing. -/
theorem pass_keeps {point : Option WorkPoint} :
    ∀ (n j : Nat) (B R : Stepping), StartPass point n j B R → AgentInv B.s → AgentInv R.s
  | 0, _, B, R, h, hB => by
    have hR : R = B := h
    rw [hR]
    exact hB
  | n + 1, j, B, R, h, hB => by
    by_cases hr : StartReady B.s j ∧ Names point B.s j
    · obtain ⟨s', effs, hs, hp⟩ := h.1 hr
      exact pass_keeps n j _ R hp (startFrom_keeps hr.1 hs hB)
    · exact pass_keeps n (j + 1) B R (h.2 hr) hB

/-- The copy's starting loop, from a stepping that meets the invariant, leaves one that meets it, wherever each pass
starts the held start at its index or passes over it (`startPass_loop`'s premise, which `start_hf` proves of the
copy's loop). -/
theorem pass_inv (point : Option WorkPoint) (generation : Int64) (at_ : Core.Time)
    (f : AgentWaiter → Stepping × Nat → Id (ForInStep (Stepping × Nat)))
    (hf : ∀ a (b : Stepping × Nat), b.1.s.generation = generation → ∃ b', f a b = pure (ForInStep.yield b') ∧
      b'.1.s.generation = generation ∧
      (StartReady b.1.s b.2 ∧ Names point b.1.s b.2 ∧ StartFrom b.1 b.2 b'.1.s b'.1.effects ∧ b'.2 = b.2 ∨
        ¬ (StartReady b.1.s b.2 ∧ Names point b.1.s b.2) ∧ b' = (b.1, b.2 + 1)))
    (xs : List AgentWaiter) (b : Stepping × Nat) (hg : b.1.s.generation = generation) (h : AgentInv b.1.s) :
    AgentInv (forIn xs b f).run.1.s :=
  pass_keeps _ _ _ _ (startPass_loop point generation at_ f hf xs b hg) h

/-- A pull request event of a task that stands at a group (`groupEvent`) names a task of the list. -/
theorem groupEvent_index {s : State} {p : PullRequestEvent} (h : groupEvent s p = true) :
    (taskIndex s.tasks p.task).1 < s.tasks.length := by
  simp only [groupEvent, Bool.and_eq_true] at h
  exact (C5Frames.taskIndex_found h.1.1.1).1

/-- A pull request either releases a group or releases the task that stands at an implementation step, keeping
the invariant when those transitions do. In a serial release it changes only the pull request and the move time,
or tells the owner, moves the task on (`moveOn`), enters it
again at its place (`endHold`), or moves it on as work on main (`applyOnMain`). -/
theorem pullRequest_keeps_of
    (hmove : ∀ (st : Stepping) (ti : Nat) (carried : Handoff) (ended : Notice) (worked : StepRecord),
      ti < st.s.tasks.length → (st.s.tasks.getD ti default).state = TaskRunning →
      AgentInv st.s → 0 ≤ st.s.lastEffect.toInt →
      IdsPositive (moveOn st ti carried ended worked).effects → AgentInv (moveOn st ti carried ended worked).s)
    (hend : ∀ (st : Stepping) (ti : Nat) (reason : String) (worked : StepRecord),
      ti < st.s.tasks.length → (st.s.tasks.getD ti default).state = TaskRunning →
      st.group = none → AgentInv st.s → 0 ≤ st.s.lastEffect.toInt →
      IdsPositive (endHold st ti reason worked).effects → AgentInv (endHold st ti reason worked).s)
    (hmain : ∀ (st : Stepping) (at' : Core.Time) (ti : Nat) (carried : Handoff) (ended : Notice) (worked : StepRecord)
      (head : String), ti < st.s.tasks.length → (st.s.tasks.getD ti default).state = TaskRunning →
      AgentInv st.s → 0 ≤ st.s.lastEffect.toInt →
      IdsPositive (applyOnMain st at' ti carried ended worked head).effects →
      AgentInv (applyOnMain st at' ti carried ended worked head).s)
    (hgroup : ∀ (st : Stepping) (ti : Nat) (tells : Bool) (inputWaiters : List AgentWaiter),
      ti < st.s.tasks.length → st.group = none →
      grouped (st.s.tasks.getD ti default) = true → (st.s.tasks.getD ti default).state = TaskRunning →
      AgentInv st.s → Rows.IdsBelow st → 0 ≤ st.s.lastEffect.toInt →
      IdsPositive (releaseGroupImplementation st ti tells inputWaiters).effects →
      AgentInv (releaseGroupImplementation st ti tells inputWaiters).s)
    (s : State) (at_ : Core.Time) (p : PullRequestEvent) (h : AgentInv s) (h0 : 0 ≤ s.lastEffect.toInt)
    (hminted : ∀ w ∈ s.agentWaiters, w.episode ≤ s.lastEffect)
    (hids : IdsPositive (pullRequestEvent s at_ p).2) :
    AgentInv (pullRequestEvent s at_ p).1 := by
  revert hids
  unfold pullRequestEvent
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run]
  have hc : ∀ X : State, StartAgentMove.Fixed s X → AgentInv X :=
    fun _ hFixed => hFixed.keeps h
  split
  · -- The group may release a held implementation before the group itself settles.
    rename_i hge
    simp only [Stepping.out]
    split
    · intro hids
      have htags := hge
      simp only [groupEvent, Bool.and_eq_true, beq_iff_eq] at htags
      exact hgroup _ _ p.tells s.agentWaiters (groupEvent_index hge) rfl htags.2 htags.1.2
        (hc _ ⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl⟩) hminted h0 hids
    · intro _
      exact hc _ ⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl⟩
  split
  · intro _
    exact h
  split
  · intro _
    exact hc _ ⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl⟩
  rename_i hfound
  have hf : (taskIndex s.tasks p.task).2 = true := by
    cases hb : (taskIndex s.tasks p.task).2
    · rw [hb] at hfound
      exact (hfound rfl).elim
    · rfl
  have hti := (C5Frames.taskIndex_found hf).1
  split
  · intro _
    exact hc _ ⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl⟩
  rename_i hnot
  have hr : (s.tasks.getD (taskIndex s.tasks p.task).1 default).state = TaskRunning := by
    simpa only [bne_iff_ne, not_not] using hnot
  simp only [Stepping.out]
  unfold releaseImplementation
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run]
  repeat' split
  all_goals intro hp
  all_goals first
    | exact hc _ ⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl⟩
    | exact hmain _ _ _ _ _ _ _ hti hr (hc _ ⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl⟩) h0 hp
    | exact hend _ _ _ _ hti hr rfl (hc _ ⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl⟩) h0 hp
    | exact hmove _ _ _ _ _ hti hr (hc _ ⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl⟩) h0 hp

end StartAgentRelease

open StartAgentRelease

/-- A delivered owed start is closed: the invariant holds after it. -/
theorem delivered_keeps (s : State) (e : Core.EffectID) (h : AgentInv s) :
    AgentInv (closeOwed { s, effects := [], «at» := 0 } (fun o => o.effect == e) Core.Delivered).s := by
  rw [closeOwed_eq]
  exact StartAgentMove.withdrawOwes_keeps s _ _ h (fun _ ho => (List.mem_filter.1 ho).1)

/-- An agent-available fact, or a held start's work point, keeps the invariant: the reconciling pass withdraws only
stale held starts (`reconcile_keeps`), and the starting pass keeps it start by start (`pass_inv`). -/
theorem agentAvailable_keeps (s : State) (at_ : Core.Time) (generation : Int64) (point : Option WorkPoint)
    (h : AgentInv s) : AgentInv (agentAvailable s at_ generation point).1 := by
  unfold agentAvailable
  by_cases hgen : generation = s.generation
  · have hg' : (generation != s.generation) = false := by rw [hgen]; exact bne_self_eq_false _
    cases point with
    | none =>
      simp only [hg', Bool.false_eq_true, ↓reduceIte, Option.isNone_none]
      rw [reconcile_eq s at_ _ ?hrec]
      case hrec => intro a q i; rfl
      simp only [Id.run_bind, Id.run_pure, id_pure, id_run]
      have hrl : (reconciled s at_).s.lingers = s.lingers := rfl
      rw [hrl]
      cases hl : s.lingers
      · simp only [Bool.false_eq_true, ↓reduceIte]
        refine pass_inv none generation at_ _ ?hf (reconciled s at_).s.agentWaiters (reconciled s at_, 0)
          hgen.symm (reconcile_keeps s at_ h)
        start_hf none, generation
      · simp only [↓reduceIte]
        exact reconcile_keeps s at_ h
    | some pt =>
      simp only [hg', Bool.false_eq_true, ↓reduceIte, Option.isNone_some]
      cases hl : s.lingers
      · simp only [Bool.false_eq_true, ↓reduceIte]
        refine pass_inv (some pt) generation at_ _ ?hf s.agentWaiters ({ s, effects := [], «at» := at_ }, 0)
          hgen.symm h
        start_hf (some pt), generation
      · simp only [↓reduceIte]
        exact h
  · have hg' : (generation != s.generation) = true := by simpa using hgen
    simp only [hg', ↓reduceIte]
    exact h

/-! ## A stale held start read as held

CHECK's ruling of 2026-12-21: a held start counts in `MemberWaitsAt` only while it is valid (`invalidAgentWait` is `""`).
Under the reading it replaced, any held start of a task at its place (`WaitsAtAny`), the reconciling pass broke the
invariant: task `a` stands at its tester (place 2), the first member of a group with a checker, waiting for nothing,
and its first member's held start, of generation 2, stands in the queue, so `a` read as no live start and needed no
occupant; task `b` runs its tester under the same claim agent `t`. The agent-available fact of generation 3 withdraws
the stale held start and starts nothing: `a` is a live start with no occupant, beside `b` under `t` (`witness`). Under
`MemberWaitsAt` the stale held start holds nothing, so that state is outside `AgentInv` from the start. The control: the held
start is of generation 3, valid, and stays held behind `b`; the invariant holds before and after (`control`). -/

namespace StaleWait

def planner : LineStep := { (default : LineStep) with phase := Planning, role := Planner, claim := "p" }

def tester : LineStep := { (default : LineStep) with phase := Testing, role := Tester, claim := "t" }

/-- The checker, joined to the tester before it. -/
def checker : LineStep :=
  { (default : LineStep) with phase := StepPhase, role := "checker", claim := "c", together := true }

def line : List LineStep := [planner, tester, checker]

/-- `a`'s tester's held start at place 2, of the generation `g`. -/
def waiter (g : Int64) : AgentWaiter :=
  { (default : AgentWaiter) with
    generation := g, task := "a", place := 2, role := tester.role, claim := tester.claim,
    agent := (agentOfStep tester tester.claim).planned, claimAgent := (agentOfStep tester tester.claim).claim,
    episode := 5,
    start := { (default : Owe) with
      task := "a", place := 2, role := tester.role, claim := tester.claim, phase := tester.phase } }

/-- `a` and `b` at their testers, both waiting for nothing; `a`'s first member's start held from generation `g`, `b`
running under the claim agent `t`. -/
def state (g : Int64) : State :=
  { (default : State) with
    issue := "L-7", generation := 3, runningAgentsKnown := true,
    tasks := [{ (default : Task) with id := "a", line, «at» := 2, state := TaskRunning },
              { (default : Task) with id := "b", line, «at» := 2, state := TaskRunning }],
    runningAgents := [{ task := "b", place := 2, agent := "", claimAgent := "t", childrenHeld := false }],
    agentWaiters := [waiter g] }

/-- The reading CHECK replaced: any held start of the task at its place, valid or stale. -/
def WaitsAtAny (s : State) (t : Task) : Prop := ∃ w ∈ s.agentWaiters, w.task = t.id ∧ w.place = t.«at»

instance (s : State) (t : Task) : Decidable (WaitsAtAny s t) := by unfold WaitsAtAny; infer_instance

/-- `LiveTask` under `WaitsAtAny`. -/
def LiveTaskAny (s : State) (t : Task) : Prop :=
  t.state = TaskRunning ∧ t.agentHeldByChildren = false ∧
    ((t.wait = "" ∧ ¬ WaitsAtAny s t) ∨ ∃ o ∈ s.owed, o.task = t.id ∧ o.place = t.«at» ∧ o.role = (stepAt t t.«at»).1.role)

instance (s : State) (t : Task) : Decidable (LiveTaskAny s t) := by unfold LiveTaskAny; infer_instance

/-- `RunningSnapshot` under `WaitsAtAny`. -/
def RunningSnapshotAny (s : State) : Prop :=
  s.runningAgentsKnown = true ∧ s.runningAgents.Pairwise OccBefore ∧
    ∀ t ∈ s.tasks, LiveTaskAny s t → Reserves s t →
      ∃ a ∈ s.runningAgents, a.task = t.id ∧ a.place = t.«at» ∧ a.childrenHeld = false ∧ Occupies a (agentOf s t)

instance (s : State) : Decidable (RunningSnapshotAny s) := by unfold RunningSnapshotAny; infer_instance

/-- `LiveId` under `WaitsAtAny`. -/
def LiveIdAny (s : State) (id : String) (place : Int64) : Prop :=
  ∃ t ∈ s.tasks, t.id = id ∧ t.«at» = place ∧ LiveTaskAny s t ∧ Reserves s t

instance (s : State) (id : String) (place : Int64) : Decidable (LiveIdAny s id place) := by
  unfold LiveIdAny; infer_instance

/-- `OccupantsApart` under `WaitsAtAny`. -/
def OccupantsApartAny (s : State) : Prop :=
  ∀ a ∈ s.runningAgents, ∀ b ∈ s.runningAgents, a.task ≠ b.task → a.childrenHeld = false →
    b.childrenHeld = false → LiveIdAny s a.task a.place → LiveIdAny s b.task b.place →
      agentsMatch ⟨a.agent, a.claimAgent⟩ ⟨b.agent, b.claimAgent⟩ = false

instance (s : State) : Decidable (OccupantsApartAny s) := by unfold OccupantsApartAny; infer_instance

/-- `AgentInv` under `WaitsAtAny`. -/
def AgentInvAny (s : State) : Prop := RunningSnapshotAny s ∧ OccupantsApartAny s ∧ C5Frames.DistinctTasks s

/-- Under the membership-only reading the state meets the invariant, the fact withdraws the stale held start and starts
nothing, and the invariant fails after it, with two live starts of the claim agent `t`. Under `MemberWaitsAt` the state is
outside `AgentInv`: its held start is stale. -/
theorem witness :
    AgentInvAny (state 2) ∧ invalidAgentWait (state 2) (waiter 2) ≠ "" ∧
    (agentAvailable (state 2) 0 3 none).1.agentWaiters.length = 0 ∧
    ¬ AgentInvAny (agentAvailable (state 2) 0 3 none).1 ∧
    ¬ OneLiveStartPerAgent (agentAvailable (state 2) 0 3 none).1 ∧
    ¬ AgentInv (state 2) := by
  unfold AgentInvAny AgentInv C5Frames.DistinctTasks
  decide +kernel

/-- The control: the held start is of generation 3, valid; the state meets the invariant, the fact keeps the held
start (`b` holds its agent), and the invariant holds after it. -/
theorem control :
    invalidAgentWait (state 3) (waiter 3) = "" ∧ AgentInv (state 3) ∧
    (agentAvailable (state 3) 0 3 none).1.agentWaiters.map (·.episode) = [5] ∧
    AgentInv (agentAvailable (state 3) 0 3 none).1 := by
  unfold AgentInv C5Frames.DistinctTasks
  decide +kernel

end StaleWait

/-! ## Members of one task sharing an agent

Task `a` stands at its tester (place 2), with a checker at place 3. These fixtures include a stale occupant for the
checker while its valid agent wait is in the queue. The forward snapshot sees the live tester; the full snapshot
also rejects the checker's row. Changing the checker's agent distinguishes apartness of live starts from apartness
of all rows, but does not excuse the stale occupant.
-/

namespace SharedMemberAgent

def planner : LineStep := { (default : LineStep) with phase := Planning, role := Planner, claim := "p" }

/-- The tester, under the planned agent `x`. -/
def tester : LineStep := { (default : LineStep) with phase := Testing, role := Tester, claim := "t", agent := "x" }

/-- The checker, joined to the tester before it, under the planned agent `agent`. -/
def checker (agent : String) : LineStep :=
  { (default : LineStep) with phase := StepPhase, role := "checker", claim := "c", agent, together := true }

/-- The checker's held start at place 3 (`waitMember`). -/
def waiter (agent : String) : AgentWaiter :=
  { (default : AgentWaiter) with
    generation := 3, task := "a", place := 3, role := "checker", claim := "c",
    agent := (agentOfStep (checker agent) "c").planned, claimAgent := (agentOfStep (checker agent) "c").claim,
    episode := 5,
    start := { (default : Owe) with task := "a", place := 3, role := "checker", claim := "c", phase := StepPhase } }

/-- `a` at its tester, an open tester run, and a deliberately stale occupant for its held checker. -/
def state (agent : String) : State :=
  { (default : State) with
    issue := "L-7", generation := 3, runningAgentsKnown := true,
    tasks := [{ (default : Task) with
      id := "a", line := [planner, tester, checker agent], «at» := 2, state := TaskRunning }],
    openRuns := [{ (default : OpenRun) with
                   task := "a", place := 2, role := Tester, claim := "t", entry := 1, generation := 3 }],
    runningAgents := [{ task := "a", place := 2, agent := "x", claimAgent := "t", childrenHeld := false },
                      { task := "a", place := 3, agent, claimAgent := "c", childrenHeld := false }],
    agentWaiters := [waiter agent] }

/-- Occupants of distinct task and place, neither held by its children, share no agent. -/
def ApartByPlace (s : State) : Prop :=
  ∀ a ∈ s.runningAgents, ∀ b ∈ s.runningAgents, (a.task ≠ b.task ∨ a.place ≠ b.place) → a.childrenHeld = false →
    b.childrenHeld = false → agentsMatch ⟨a.agent, a.claimAgent⟩ ⟨b.agent, b.claimAgent⟩ = false

instance (s : State) : Decidable (ApartByPlace s) := by unfold ApartByPlace; infer_instance

/-- A stale occupant for a waiting checker passes the forward snapshot, not the full snapshot. -/
theorem witness :
    memberBusy (state "x") (memberView ((state "x").tasks.getD 0 default) 3) (checker "x") "c" = true ∧
    invalidAgentWait (state "x") (waiter "x") = "" ∧ C5Frames.DistinctTasks (state "x") ∧
    RunningSnapshotFwd (state "x") ∧ ¬ RunningSnapshot (state "x") ∧ OccupantsApart (state "x") ∧
    ¬ ApartByPlace (state "x") := by
  unfold C5Frames.DistinctTasks
  decide +kernel

/-- Naming a different agent does not make an occupant of a valid held start a valid row. -/
theorem control :
    memberBusy (state "k") (memberView ((state "k").tasks.getD 0 default) 3) (checker "k") "c" = false ∧
    invalidAgentWait (state "k") (waiter "k") = "" ∧ RunningSnapshotFwd (state "k") ∧
    ¬ RunningSnapshot (state "k") ∧ OccupantsApart (state "k") ∧ ApartByPlace (state "k") := by
  decide +kernel

/-- Removing the occupant of the checker in the queue leaves both snapshot readings true. -/
theorem cleared_row_control :
    let s := { state "k" with runningAgents := (state "k").runningAgents.take 1 }
    RunningSnapshot s ∧ RunningSnapshotFwd s ∧ OccupantsApart s := by
  decide +kernel

end SharedMemberAgent

/-! ## A member's start leaves two occupants of one task

Task `a` stands at its tester (place 2), in a group with a checker at place 3, its tester running on its occupant, its
checker waiting for its agent. The agent-available fact starts the checker (`startMemberWait`), whose occupant the copy
puts in beside the tester's (`rememberRunningAgent` orders occupants by task, then place): two occupants of `a`, which
the contract before groups (`RunningSnapshotOld`: one occupant per task, in ascending task order) refuses, while
`AgentInv` holds (`witness`). The control: task `a` in no group, waiting for its tester's agent; its own wait's start
leaves one occupant, and both contracts hold (`control`). -/

namespace TwoOccupants

def planStep : LineStep := { (default : LineStep) with phase := Planning, role := Planner, claim := "p" }

/-- The checker's step of a group, joined to the tester's step before it. -/
def checkStep : LineStep :=
  { (default : LineStep) with phase := StepPhase, role := "checker", claim := "c", together := true }

def testStep : LineStep := { (default : LineStep) with phase := Testing, role := Tester, claim := "t" }

/-- Planning, then a group of the tester's step and the checker's step (places 2 and 3). -/
def line : List LineStep := [planStep, testStep, checkStep]

/-- Task `a`, running at place 2, the group's first member, waiting for nothing. -/
def task : Task := { (default : Task) with id := "a", line, «at» := 2, state := TaskRunning }

/-- The occupant of task `a` at `place`, holding the agent of `step`. -/
def occupantAt (place : Int64) (step : LineStep) : AgentOccupant :=
  { task := "a", place, agent := (agentOfStep step step.claim).planned,
    claimAgent := (agentOfStep step step.claim).claim, childrenHeld := false }

/-- The member at place 3 waits for its agent (`waitMember`). -/
def waitAt3 : AgentWaiter :=
  { (default : AgentWaiter) with
    generation := 3, task := "a", place := 3, role := checkStep.role, claim := checkStep.claim,
    agent := (agentOfStep checkStep checkStep.claim).planned,
    claimAgent := (agentOfStep checkStep checkStep.claim).claim, episode := 5,
    start := { (default : Owe) with
      task := "a", place := 3, role := checkStep.role, claim := checkStep.claim, phase := checkStep.phase } }

/-- The member at place 2 runs on the tester's agent; the member at place 3 waits for the checker's. -/
def before : State :=
  { (default : State) with
    issue := "L-7", generation := 3, runningAgentsKnown := true, tasks := [task],
    runningAgents := [occupantAt 2 testStep], agentWaiters := [waitAt3] }

/-- `before` meets the invariant, its member's wait is valid and ready, and the agent-available fact starts the member
at place 3 beside the one at place 2: the contract before groups fails after it, and `AgentInv` holds. -/
theorem witness :
    AgentInv before ∧ invalidAgentWait before waitAt3 = "" ∧ agentWaitReady before 0 = true ∧
    ((agentAvailable before 0 3 none).1.runningAgents.map fun o => (o.task, o.place)) = [("a", 2), ("a", 3)] ∧
    AgentInv (agentAvailable before 0 3 none).1 ∧ ¬ RunningSnapshotOld (agentAvailable before 0 3 none).1 := by
  unfold AgentInv C5Frames.DistinctTasks RunningSnapshotOld
  decide +kernel

/-- Task `a` in no group, at its tester, waiting for its agent. -/
def soloTask : Task :=
  { (default : Task) with id := "a", line := [planStep, testStep], «at» := 2, state := TaskRunning, wait := WaitAgent }

/-- `a`'s own wait for its tester's agent. -/
def waitAt2 : AgentWaiter :=
  { (default : AgentWaiter) with
    generation := 3, task := "a", place := 2, role := testStep.role, claim := testStep.claim,
    agent := (agentOfStep testStep testStep.claim).planned,
    claimAgent := (agentOfStep testStep testStep.claim).claim, episode := 5,
    start := { (default : Owe) with
      task := "a", place := 2, role := testStep.role, claim := testStep.claim, phase := testStep.phase } }

def solo : State :=
  { (default : State) with
    issue := "L-7", generation := 3, runningAgentsKnown := true, tasks := [soloTask], agentWaiters := [waitAt2] }

/-- The control: the start of `a`'s own wait leaves one occupant of `a`, and both contracts hold. -/
theorem control :
    AgentInv solo ∧ invalidAgentWait solo waitAt2 = "" ∧ agentWaitReady solo 0 = true ∧
    ((agentAvailable solo 0 3 none).1.runningAgents.map fun o => (o.task, o.place)) = [("a", 2)] ∧
    AgentInv (agentAvailable solo 0 3 none).1 ∧ RunningSnapshotOld (agentAvailable solo 0 3 none).1 := by
  unfold AgentInv C5Frames.DistinctTasks RunningSnapshotOld
  decide +kernel

end TwoOccupants

/-- info: 'Workflow.delivered_keeps' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms delivered_keeps
/-- info: 'Workflow.agentAvailable_keeps' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms agentAvailable_keeps
/-- info: 'Workflow.StaleWait.witness' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms StaleWait.witness
/-- info: 'Workflow.StaleWait.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms StaleWait.control
/-- info: 'Workflow.SharedMemberAgent.witness' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms SharedMemberAgent.witness
/-- info: 'Workflow.SharedMemberAgent.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms SharedMemberAgent.control
/-- info: 'Workflow.SharedMemberAgent.cleared_row_control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms SharedMemberAgent.cleared_row_control
/-- info: 'Workflow.TwoOccupants.witness' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms TwoOccupants.witness
/-- info: 'Workflow.TwoOccupants.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms TwoOccupants.control

end Workflow
