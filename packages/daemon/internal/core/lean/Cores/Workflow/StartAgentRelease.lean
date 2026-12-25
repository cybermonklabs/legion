import Cores.Workflow.StartAgentMove

/-!
# The per-agent invariant through a release, a delivery and a pull request event

S2 of the one-decider plan (INFRA-6532): `AgentInv` (the loader's contract `RunningSnapshot`, the occupants of live
starts apart `OccupantsApart`, and distinct task ids) holds after these events of the copy's `step`:

- `delivered_keeps`: a delivery closes the owed starts it names (`closeOwed`), which starts nothing.
- `agentAvailable_keeps`: an agent-available fact, or a held start's work point. The reconciling pass withdraws each
  stale held start (`reconcile_keeps`): a stale wait holds nothing (`WaitsAt` reads only valid waits, CHECK's ruling of
  2026-12-21), so no task's liveness changes. The starting pass (`StartPass`, read off the copy by `startPass_loop`)
  starts each held start the event names whose agent is free (`startFrom_keeps`):
  - its task's own wait (`StartFromOwn`, `fromOwn_keeps`) holds the task at its retro, or enters its place: the merge
    taken or already in the issue's base (`quiet_keeps`), or the start owed, its occupant put in under the agent the
    release read free (`owe_keeps`; `wait_free`: `agentWaitReady` found no other task's occupant under it);
  - a standing member's own wait (`StartFromMember`, `fromMember_keeps`) enters the member's place. At its task's own
    place that is a live start like a release (`owe_keeps`). At another place the member's occupant stands where its
    task does not, so it is no live start of the task, and the task's own start reads as before (`aside_keeps`).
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

set_option linter.unusedSimpArgs false

namespace StartAgentRelease

/-! ## A wait the start reads -/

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

/-- `startedAgents` puts in at most one occupant, of its task at its place. -/
theorem startedAgents_at (s : State) (t : Task) (step : LineStep) (claim : String) :
    startedAgents s t step claim = s.runningAgents ∨ ∃ v : AgentOccupant, v.task = t.id ∧ v.place = t.«at» ∧
      startedAgents s t step claim = put s.runningAgents v byTaskPlace := by
  unfold startedAgents
  split
  · exact Or.inr ⟨_, rfl, rfl, rfl⟩
  · exact Or.inl rfl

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

theorem startIdentity_congr {s s' : State} {t t' : Task} (hk : s'.runningAgentsKnown = s.runningAgentsKnown)
    (hr : s'.runningAgents = s.runningAgents) (hid : t'.id = t.id) (hat : t'.«at» = t.«at») (step : LineStep)
    (claim : String) : startIdentity s' t' step claim = startIdentity s t step claim := by
  unfold startIdentity
  rw [hk, hr, hid, hat]

/-- Two tasks of one line and one owner's retro read one claim at each place. -/
theorem claimOf_congr {s : State} {u t : Task} (hl : u.line = t.line) (ho : u.ownersRetro = t.ownersRetro)
    (p : Int64) : claimOf s u p = claimOf s t p := by
  unfold claimOf
  rw [stepAt_congr hl p, ho]

/-- A start that puts its task, of id `x`, at index `i` as `X` and leaves it no live start keeps the invariant. -/
theorem quiet_keeps {B S : State} {i : Nat} {x : String} {X : Task} (hB : AgentInv B)
    (hS : S.tasks = B.tasks.set i X) (hi : i < B.tasks.length) (hid : (B.tasks.getD i default).id = x)
    (hXid : X.id = x) (hk : S.runningAgentsKnown = B.runningAgentsKnown) (ha : S.ownArchitect = B.ownArchitect)
    (hg : S.generation = B.generation) (hw : SameWaitsBut B S x)
    (ho : ∀ u : Task, u.id ≠ x → (OwedAt S u ↔ OwedAt B u))
    (hR : EntryAgents B.runningAgents S.runningAgents x) (hX : ¬ (LiveTask S X ∧ Reserves S X)) : AgentInv S := by
  have hv : SameValidBut B S x := by
    have h := SameValidBut.set hg ha hS (hid.trans hXid.symm)
    rwa [hXid] at h
  have F : EntryFrame B S i x X := ⟨hB.2.2, hi, hid, hXid, hS, hk, ha, ho, hw, hv⟩
  exact inv_of_frame F (entered_quiet F hR (snapshotBut_of hB.1 _) (apartBut_of' hB.2.1 _) hX)

/-- A start owed at its task's own place keeps the invariant: the task `Y`, put at index `i` as `X` of its id, place,
line and owner's retro, is owed its step `step` under `claim`, and its occupant is put in as `startedAgents` puts it,
under an agent no other task's occupant holds (`hfree`, the busy read the start passed). -/
theorem owe_keeps {B S : State} {i : Nat} {X Y : Task} {step : LineStep} {claim : String} (hB : AgentInv B)
    (hS : S.tasks = B.tasks.set i X) (hra : S.runningAgents = startedAgents B Y step claim)
    (hi : i < B.tasks.length) (hid : (B.tasks.getD i default).id = Y.id)
    (hXY : X.id = Y.id ∧ X.«at» = Y.«at» ∧ X.line = Y.line ∧ X.ownersRetro = Y.ownersRetro)
    (hstep : (stepAt Y Y.«at»).1 = step) (hk : S.runningAgentsKnown = B.runningAgentsKnown)
    (ha : S.ownArchitect = B.ownArchitect) (hg : S.generation = B.generation) (hw : SameWaitsBut B S Y.id)
    (ho : ∀ u : Task, u.id ≠ Y.id → (OwedAt S u ↔ OwedAt B u)) (hclaim : claimOf B Y Y.«at» = claim)
    (hfree : ∀ b ∈ B.runningAgents, b.task ≠ Y.id → b.childrenHeld = false →
      agentsMatch (startIdentity B Y step claim) ⟨b.agent, b.claimAgent⟩ = false) : AgentInv S := by
  obtain ⟨hXid, hXat, hXl, hXo⟩ := hXY
  have hv : SameValidBut B S Y.id := by
    have h := SameValidBut.set hg ha hS (hid.trans hXid.symm)
    rwa [hXid] at h
  have F : EntryFrame B S i Y.id X := ⟨hB.2.2, hi, hid, hXid, hS, hk, ha, ho, hw, hv⟩
  have hsnap := snapshotBut_of hB.1 [Y.id]
  have hap := apartBut_of' hB.2.1 [Y.id]
  have hkB : B.runningAgentsKnown = true := hB.1.1
  have hXst : stepAt X X.«at» = stepAt Y Y.«at» := by rw [stepAt_congr hXl, hXat]
  have hXcl : claimOf S X X.«at» = claim := by
    rw [claimOf_frame ha, claimOf_congr hXl hXo, hXat, hclaim]
  by_cases hc : B.runningAgentsKnown = true ∧ Y.id ≠ "" ∧ claim ≠ "" ∧ step.owner = false ∧ step.phase ≠ Merging
  · -- the step reserves an agent: its occupant is put in, under the agent the start read free
    let v : AgentOccupant :=
      { task := Y.id, place := Y.«at», agent := (startIdentity B Y step claim).planned,
        claimAgent := (startIdentity B Y step claim).claim, childrenHeld := false }
    have hra' : S.runningAgents = put B.runningAgents v byTaskPlace := by
      rw [hra]
      unfold startedAgents
      exact if_pos hc
    have hE : EntryAgents B.runningAgents S.runningAgents Y.id := by
      rw [hra']
      exact (entryAgents_self _ _).put rfl
    have hsorted' : (put B.runningAgents v byTaskPlace).Pairwise OccBefore := put_pairwise_occ hsnap.2.1 v
    have hvmem : v ∈ S.runningAgents := by
      rw [hra']
      exact mem_put_self _ _ _
    have hcl : (startIdentity B Y step claim).claim ≠ "" := startIdentity_claim_ne B Y step hc.2.2.1
    refine inv_of_frame F (entered_started F (v := v) rfl hXat.symm hE hvmem rfl ?_ ?_ hsnap hap)
    · -- the occupant holds the agent the start runs as
      unfold agentOf
      rw [hXst, hstep, hXcl, startIdentity_congr (s := S) (s' := S) rfl rfl hXid hXat]
      unfold startIdentity
      rw [hk, hkB, hra']
      simp only [Bool.not_true, Bool.false_eq_true, ↓reduceIte]
      rw [find?_unique hsorted' (mem_put_self _ _ _)
        (p := fun o => o.task == Y.id && o.place == Y.«at» && o.claimAgent != "")
        (by simp only [v, beq_self_eq_true, Bool.true_and, bne_iff_ne, ne_eq]; exact hcl)
        (fun y hy => by simp only [Bool.and_eq_true, beq_iff_eq] at hy; exact hy.1)]
      exact ⟨startIdentity_planned B Y step claim, rfl⟩
    · -- the start read the agent free
      exact fun b hb hbt hbc => hfree b hb hbt hbc
  · -- the step reserves no agent: no occupant is put in
    have hra' : S.runningAgents = B.runningAgents := by
      rw [hra]
      unfold startedAgents
      exact if_neg hc
    refine inv_of_frame F (entered_quiet F (by rw [hra']; exact entryAgents_self _ _) hsnap hap ?_)
    rintro ⟨-, hrid, -, hrcl, hrow, hrmg, -⟩
    apply hc
    refine ⟨hkB, by rw [← hXid]; exact hrid, fun h => hrcl (by rw [hXcl]; exact h), ?_, ?_⟩
    · rw [← hstep, ← hXst]
      exact hrow
    · rw [← hstep, ← hXst]
      exact hrmg

/-- A start of the member of `T`'s group at the place `p`, another place than `T`'s own, keeps the invariant: `T`
stays as it stands; the queue loses the member's held start (`j`, of `T` at `p`); the owed starts change only at `T`'s
place `p`; and the occupants gain at most one of `T` at `p`. `T`'s own start, at its own place, reads as before, and an
occupant of `T` at `p` is no live start, since `T` does not stand at `p`. -/
theorem aside_keeps {B S : State} {i j : Nat} {T : Task} {p : Int64} {m : Owed → Bool} {n : Owed}
    (hB : AgentInv B) (hi : i < B.tasks.length) (hT : B.tasks.getD i default = T) (hp : p ≠ T.«at»)
    (hS : S.tasks = B.tasks) (hk : S.runningAgentsKnown = B.runningAgentsKnown)
    (ha : S.ownArchitect = B.ownArchitect) (hg : S.generation = B.generation)
    (hwq : S.agentWaiters = B.agentWaiters.take j ++ B.agentWaiters.drop (j + 1))
    (hwj : (B.agentWaiters.getD j default).task = T.id ∧ (B.agentWaiters.getD j default).place = p)
    (hSo : S.owed = B.owed.filter (fun o => !m o) ++ [n])
    (hm : ∀ o, m o = true → o.task = T.id ∧ o.place = p) (hn : n.task = T.id ∧ n.place = p)
    (hra : S.runningAgents = B.runningAgents ∨
      ∃ v : AgentOccupant, v.task = T.id ∧ v.place = p ∧ S.runningAgents = put B.runningAgents v byTaskPlace) :
    AgentInv S := by
  obtain ⟨⟨hkB, hsorted, hcov⟩, hap, hd⟩ := hB
  -- no task stands at the member's place under `T`'s id
  have hoff : ∀ u ∈ B.tasks, ¬ (u.id = T.id ∧ u.«at» = p) := by
    rintro u hu ⟨huid, huat⟩
    apply hp
    rw [← huat, same_task hd hi hu (huid.trans (congrArg Task.id hT).symm), hT]
  have hwm : ∀ w : AgentWaiter, ¬ (w.task = T.id ∧ w.place = p) → (w ∈ S.agentWaiters ↔ w ∈ B.agentWaiters) := by
    intro w hw
    rw [hwq]
    constructor
    · intro h
      rcases List.mem_append.1 h with h | h
      · exact List.mem_of_mem_take h
      · exact List.mem_of_mem_drop h
    · intro h
      exact mem_remove_of_ne h fun he => hw (by rw [he]; exact hwj)
  have hom : ∀ o : Owed, ¬ (o.task = T.id ∧ o.place = p) → (o ∈ S.owed ↔ o ∈ B.owed) := by
    intro o ho
    rw [hSo, List.mem_append, List.mem_filter, List.mem_singleton]
    constructor
    · rintro (⟨h, -⟩ | rfl)
      · exact h
      · exact absurd hn ho
    · intro h
      refine Or.inl ⟨h, ?_⟩
      cases hmo : m o
      · simp only [hmo, Bool.not_false]
      · exact absurd (hm o hmo) ho
  have hlive : ∀ u ∈ B.tasks, (LiveTask S u ↔ LiveTask B u) := by
    intro u hu
    have hnot := hoff u hu
    have hO : OwedAt S u ↔ OwedAt B u := by
      unfold OwedAt
      constructor
      · rintro ⟨o, ho, h1, h2, h3⟩
        exact ⟨o, (hom o fun h => hnot ⟨h1.symm.trans h.1, h2.symm.trans h.2⟩).1 ho, h1, h2, h3⟩
      · rintro ⟨o, ho, h1, h2, h3⟩
        exact ⟨o, (hom o fun h => hnot ⟨h1.symm.trans h.1, h2.symm.trans h.2⟩).2 ho, h1, h2, h3⟩
    have hW : WaitsAt S u ↔ WaitsAt B u := by
      unfold WaitsAt
      constructor
      · rintro ⟨w, hw, h1, h2, h3⟩
        exact ⟨w, (hwm w fun h => hnot ⟨h1.symm.trans h.1, h2.symm.trans h.2⟩).1 hw, h1, h2,
          (invalidAgentWait_congr hg hS ha w).symm.trans h3⟩
      · rintro ⟨w, hw, h1, h2, h3⟩
        exact ⟨w, (hwm w fun h => hnot ⟨h1.symm.trans h.1, h2.symm.trans h.2⟩).2 hw, h1, h2,
          (invalidAgentWait_congr hg hS ha w).trans h3⟩
    rw [liveTask_iff, liveTask_iff, hO, hW]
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
    exact ⟨⟨u, hu, huz, huq, (hlive u hu).1 hlu, (hres u).1 hru⟩,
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
    obtain ⟨a, ha', hat, hap', hac, hao⟩ := hcov u hu ((hlive u hu).1 hlu) ((hres u).1 hru)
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
  have hws : SameWaitsBut B.s s' T.id := sameWaits_remove (a := B.s) (j := j) hidT' (StartFromOwn.frame h).1
  unfold StartFromOwn at h
  dsimp only at h
  obtain ⟨h1, h2, h3, h4⟩ := h
  rcases hr0 : (retroHoldOf B.s T₀).2 with _ | _
  · rcases htk : take with _ | _
    · rcases hmb : mergedBase with _ | _
      · -- the start owed from the wait
        obtain ⟨hs, -⟩ := h4 hr0 htk hmb
        subst hs
        refine owe_keeps hB rfl rfl hlt rfl ?_ rfl rfl rfl rfl hws ?_ hcl hfree
        · split <;> exact ⟨rfl, rfl, rfl, rfl⟩
        · exact owed_filter _ (fun o h => by simp only [Bool.and_eq_true, beq_iff_eq] at h; exact h.1.1) _
            (fun o ho => by simp only [List.mem_singleton] at ho; subst ho; rfl) rfl
      · -- the merge already in the issue's base: the task stays at its merge, which reserves no agent
        obtain ⟨hs, -⟩ := h3 hr0 htk hmb
        subst hs
        refine quiet_keeps hB rfl hlt rfl ?_ rfl rfl rfl hws
          (owed_filter _ (fun o h => by simp only [Bool.and_eq_true, beq_iff_eq] at h; exact h.1.1) []
            (fun _ h => absurd h List.not_mem_nil) (List.append_nil _).symm) (entryAgents_self _ _) ?_
        · split <;> rfl
        · rintro ⟨-, -, -, -, -, hmg, -⟩
          have hmb' := hmb
          simp only [mergedBase, Bool.and_eq_true, beq_iff_eq] at hmb'
          apply hmg
          split <;> exact hmb'.1.1
    · -- the merge taken: the task verifies
      obtain ⟨hs, -⟩ := h2 hr0 htk
      subst hs
      refine quiet_keeps hB rfl hlt rfl ?_ rfl rfl rfl hws
        (owed_filter _ (fun o h => by simp only [Bool.and_eq_true, beq_iff_eq] at h; exact h.1.1) []
          (fun _ h => absurd h List.not_mem_nil) (List.append_nil _).symm) (entryAgents_self _ _)
        (fun hX => verifying_ne_running hX.1.1)
      split <;> rfl
  · -- the retro's hold: the task is held for its children
    obtain ⟨hs, -⟩ := h1 hr0
    subst hs
    exact quiet_keeps hB rfl hlt rfl rfl rfl rfl rfl hws (fun _ _ => Iff.rfl)
      (PutAgents.entry (heldRetroAgents_cases B.s T)) (fun hX => heldForChildren_ne_running hX.1.1)

/-- The start of the held start `j` that is a standing member's own wait keeps the invariant: the member's place is
entered from the wait. At its task's own place that is a live start like a release; at another place the member's
occupant is no live start of its task, and the task's own start reads as before. -/
theorem fromMember_keeps {B : Stepping} {j : Nat} {s' : State} {effs : List Effect}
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
  obtain ⟨hlt, -, hidT⟩ := C5Frames.taskIndex_found hf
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
  have hself : B.s.tasks = B.s.tasks.set (taskIndex B.s.tasks w.task).1 T := (C5Frames.set_getD_self _ _).symm
  have hws : SameWaitsBut B.s s' T.id := sameWaits_remove (a := B.s) (j := j) hidT' (StartFromMember.frame h).1
  unfold StartFromMember at h
  dsimp only at h
  obtain ⟨m1, m2, m3⟩ := h
  by_cases hp : w.place = T.«at»
  · -- the member at its task's own place: a live start like a release
    rcases htk : take with _ | _
    · rcases hmb : mergedBase with _ | _
      · obtain ⟨hs, -⟩ := m3 htk hmb
        subst hs
        refine owe_keeps hB hself rfl hlt rfl ⟨rfl, hp.symm, rfl, rfl⟩ rfl rfl rfl rfl hws ?_
          ((claimOf_congr (u := memberView T w.place) (t := T) rfl rfl _).trans hcl) hfree
        exact owed_filter _ (fun o h => by simp only [Bool.and_eq_true, beq_iff_eq] at h; exact h.1.1) _
          (fun o ho => by simp only [List.mem_singleton] at ho; subst ho; rfl) rfl
      · -- the merge already in the issue's base: the task's step is a merge, which reserves no agent
        obtain ⟨hs, -⟩ := m2 htk hmb
        subst hs
        refine quiet_keeps hB hself hlt rfl rfl rfl rfl rfl hws
          (owed_filter _ (fun o h => by simp only [Bool.and_eq_true, beq_iff_eq] at h; exact h.1.1) []
            (fun _ h => absurd h List.not_mem_nil) (List.append_nil _).symm) (entryAgents_self _ _) ?_
        rintro ⟨-, -, -, -, -, hmg, -⟩
        have hmb' := hmb
        simp only [mergedBase, Bool.and_eq_true, beq_iff_eq] at hmb'
        exact hmg (by rw [← hp]; exact hmb'.1.1)
    · -- the merge taken: the task verifies
      obtain ⟨hs, -⟩ := m1 htk
      subst hs
      exact quiet_keeps hB rfl hlt rfl rfl rfl rfl rfl hws
        (owed_filter _ (fun o h => by simp only [Bool.and_eq_true, beq_iff_eq] at h; exact h.1.1) []
          (fun _ h => absurd h List.not_mem_nil) (List.append_nil _).symm) (entryAgents_self _ _)
        (fun hX => verifying_ne_running hX.1.1)
  · -- a member at another place: its step is a step place of the group, no merge, so its start is owed
    have hmem : w.place ∈ groupOf T := (memberStanding_parts hms').2.2.2
    have hst : isStepPlace T T.«at» = true := by
      cases hs : isStepPlace T T.«at»
      · exact (hp (by simpa [groupOf, hs] using hmem)).elim
      · rfl
    have hnm : (stepAt T w.place).1.phase ≠ Merging :=
      (isStepPlace_eq_true (mem_groupOf_isStepPlace hst hmem)).2.2
    have hb : ((stepAt T w.place).1.phase == Merging) = false := by simpa using hnm
    have htk : take = false := by
      show ((stepAt T w.place).1.phase == Merging && takesMergeAtMove B.s (memberView T w.place)) = false
      rw [hb, Bool.false_and]
    have hmb : mergedBase = false := by
      show ((stepAt T w.place).1.phase == Merging && (memberView T w.place).pullState == PullRequestMerged &&
        (memberView T w.place).pullMergedIntoIssueBase) = false
      rw [hb, Bool.false_and, Bool.false_and]
    obtain ⟨hs, -⟩ := m3 htk hmb
    subst hs
    refine aside_keeps hB hlt rfl hp rfl rfl rfl rfl rfl ⟨hidT', rfl⟩ rfl ?_ ⟨rfl, rfl⟩ (startedAgents_at _ _ _ _)
    intro o h
    simp only [Bool.and_eq_true, beq_iff_eq] at h
    exact ⟨h.1.1, h.1.2⟩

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
  · exact fromMember_keeps hv hready hms (h.2 hms) hB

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

/-- The reconciling pass withdraws only stale held starts: a stale held start holds nothing (`WaitsAt`), so every
task's held start at its place stays held, and the invariant holds after it. -/
theorem reconcile_keeps (s : State) (at_ : Core.Time) (h : AgentInv s) : AgentInv (reconciled s at_).s := by
  have hw : (reconciled s at_).s.agentWaiters =
      s.agentWaiters.filter (fun w => w.episode == 0 || staleWait s w == "") := rfl
  refine calm_keeps (calm_of_tasks (X := s) (Y := (reconciled s at_).s) rfl rfl rfl rfl (fun o ho => ho) ?_) h
  rintro u - ⟨w, hwm, h1, h2, h3⟩
  refine ⟨w, ?_, h1, h2, ?_⟩
  · rw [hw, List.mem_filter]
    refine ⟨hwm, ?_⟩
    rw [staleWait_eq, h3]
    simp
  · rw [invalidAgentWait_congr (s1 := (reconciled s at_).s) (s2 := s) rfl rfl rfl w]
    exact h3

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

/-- A pull request event keeps the invariant wherever a move of the implementing task, a merge's end of its hold, the
end of a hold as work on main, and a group's settle keep it: it settles the group its task stands at (`settleGroup`),
or changes only the pull request and the time of the move, tells the owner, moves the task on (`moveOn`), enters it
again at its place (`endHold`), or moves it on as work on main (`applyOnMain`). -/
theorem pullRequest_keeps_of
    (hmove : ∀ (st : Stepping) (ti : Nat) (carried : Handoff) (ended : Notice) (worked : StepRecord),
      ti < st.s.tasks.length → AgentInv st.s → 0 ≤ st.s.lastEffect.toInt →
      IdsPositive (moveOn st ti carried ended worked).effects → AgentInv (moveOn st ti carried ended worked).s)
    (hend : ∀ (st : Stepping) (ti : Nat) (reason : String) (worked : StepRecord),
      ti < st.s.tasks.length → AgentInv st.s → 0 ≤ st.s.lastEffect.toInt →
      IdsPositive (endHold st ti reason worked).effects → AgentInv (endHold st ti reason worked).s)
    (hmain : ∀ (st : Stepping) (at' : Core.Time) (ti : Nat) (carried : Handoff) (ended : Notice) (worked : StepRecord)
      (head : String), ti < st.s.tasks.length → AgentInv st.s → 0 ≤ st.s.lastEffect.toInt →
      IdsPositive (applyOnMain st at' ti carried ended worked head).effects →
      AgentInv (applyOnMain st at' ti carried ended worked head).s)
    (hgroup : ∀ (st : Stepping) (ti : Nat), ti < st.s.tasks.length → AgentInv st.s → 0 ≤ st.s.lastEffect.toInt →
      IdsPositive (settleGroup st ti).effects → AgentInv (settleGroup st ti).s)
    (s : State) (at_ : Core.Time) (p : PullRequestEvent) (h : AgentInv s) (h0 : 0 ≤ s.lastEffect.toInt)
    (hids : IdsPositive (pullRequestEvent s at_ p).2) :
    AgentInv (pullRequestEvent s at_ p).1 := by
  revert hids
  unfold pullRequestEvent
  simp only [Id.run_bind, id_bind, id_pure, id_run]
  have hc : ∀ X : State, X.tasks = s.tasks → X.owed = s.owed → X.runningAgents = s.runningAgents →
      X.runningAgentsKnown = s.runningAgentsKnown → X.ownArchitect = s.ownArchitect →
      X.agentWaiters = s.agentWaiters → X.generation = s.generation → AgentInv X :=
    fun X h1 h2 h3 h4 h5 h6 h7 => calm_keeps (calm_of_tasks h1 h4 h5 h3 (fun o ho => by rw [h2] at ho; exact ho)
      (waits_of_eq h6 h7 h1 h5)) h
  split
  · -- the task stands at a group: the group settles on the pull request as the event leaves it
    rename_i hge
    simp only [Stepping.out]
    split
    · intro hids
      exact hgroup _ _ (groupEvent_index hge) (hc _ rfl rfl rfl rfl rfl rfl rfl) h0 hids
    · intro _
      exact hc _ rfl rfl rfl rfl rfl rfl rfl
  split
  · intro _
    exact h
  split
  · intro _
    exact hc _ rfl rfl rfl rfl rfl rfl rfl
  rename_i hfound
  have hf : (taskIndex s.tasks p.task).2 = true := by
    cases hb : (taskIndex s.tasks p.task).2
    · rw [hb] at hfound
      exact (hfound rfl).elim
    · rfl
  have hti := (C5Frames.taskIndex_found hf).1
  split
  · intro _
    exact hc _ rfl rfl rfl rfl rfl rfl rfl
  split
  · intro _
    exact hc _ rfl rfl rfl rfl rfl rfl rfl
  split
  · split
    · split
      · intro hids
        exact hmain _ _ _ _ _ _ _ hti (hc _ rfl rfl rfl rfl rfl rfl rfl) h0 hids
      · intro hids
        exact hend _ _ _ _ hti (hc _ rfl rfl rfl rfl rfl rfl rfl) h0 hids
    · intro _
      exact hc _ rfl rfl rfl rfl rfl rfl rfl
  · split
    · split
      · intro hids
        exact hmove _ _ _ _ _ hti (hc _ rfl rfl rfl rfl rfl rfl rfl) h0 hids
      · intro _
        exact hc _ rfl rfl rfl rfl rfl rfl rfl
    · split
      · intro _
        exact hc _ rfl rfl rfl rfl rfl rfl rfl
      · intro _
        exact hc _ rfl rfl rfl rfl rfl rfl rfl

end StartAgentRelease

open StartAgentRelease

/-- A delivered owed start is closed: the invariant holds after it. -/
theorem delivered_keeps (s : State) (e : Core.EffectID) (h : AgentInv s) :
    AgentInv (closeOwed { s, effects := [], «at» := 0 } (fun o => o.effect == e) Core.Delivered).s := by
  refine calm_keeps (calm_of_tasks ?_ ?_ ?_ ?_ ?_ ?_) h <;> rw [closeOwed_eq]
  · intro o ho
    exact (List.mem_filter.1 ho).1
  · exact waits_of_eq rfl rfl rfl rfl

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
      simp only [id_bind]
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

CHECK's ruling of 2026-12-21: a held start counts in `WaitsAt` only while it is valid (`invalidAgentWait` is `""`).
Under the reading it replaced, any held start of a task at its place (`WaitsAtAny`), the reconciling pass broke the
invariant: task `a` stands at its tester (place 2), the first member of a group with a checker, waiting for nothing,
and its first member's held start, of generation 2, stands in the queue, so `a` read as no live start and needed no
occupant; task `b` runs its tester under the same claim agent `t`. The agent-available fact of generation 3 withdraws
the stale held start and starts nothing: `a` is a live start with no occupant, beside `b` under `t` (`witness`). Under
`WaitsAt` the stale held start holds nothing, so that state is outside `AgentInv` from the start. The control: the held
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
nothing, and the invariant fails after it, with two live starts of the claim agent `t`. Under `WaitsAt` the state is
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

/-! ## Members of one task sharing an agent (a plant of the predicate's shape)

Task `a` stands at its tester (place 2), in a group with a checker at place 3, and both steps name the planned agent
`x`. The tester runs (an open run of the generation), so the checker waits for `x` (`memberBusy`: another member of its
group runs on it). The state lists the waiting checker's occupant beside the tester's, both under `x`, as the comment at
`core/workflow/group.go:326-327` says the record does; the record's read leaves such a member out
(`pods/pods.go:392-398`: a member with a live agent-wait obligation), so the state is no load. It meets the contract
before reverse coverage (`RunningSnapshotFwd`) and reverse coverage refuses it: the waiting checker's occupant is no
recorded row. The separation compares live keys only, and the waiting checker is none, so it holds, while a separation
over every occupant of distinct task and place (`ApartByPlace`) fails (`witness`). This plant checks the predicates'
shape, not the sibling guard of `agentWaitReady` (`SiblingGuardPlant`). The control: the checker names another
agent; the same predicates answer alike, but no two occupants share an agent (`control`). -/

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

/-- `a` at its tester, whose run is open, its checker under `agent` waiting, and the loader's occupants of both. -/
def state (agent : String) : State :=
  { (default : State) with
    issue := "L-7", generation := 3, runningAgentsKnown := true,
    tasks := [{ (default : Task) with id := "a", line := [planner, tester, checker agent], «at» := 2,
                state := TaskRunning }],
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

/-- The checker naming `x` waits for it, its held start is valid, the contract before reverse coverage holds and the
contract refuses the waiting checker's occupant; the live keys are apart, but the two occupants of `a` share `x`. -/
theorem witness :
    memberBusy (state "x") (memberView ((state "x").tasks.getD 0 default) 3) (checker "x") "c" = true ∧
    invalidAgentWait (state "x") (waiter "x") = "" ∧ C5Frames.DistinctTasks (state "x") ∧
    RunningSnapshotFwd (state "x") ∧ ¬ RunningSnapshot (state "x") ∧ OccupantsApart (state "x") ∧
    ¬ ApartByPlace (state "x") := by
  unfold C5Frames.DistinctTasks
  decide +kernel

/-- The control: the checker naming another agent is free; the predicates answer as in `witness`, and no two occupants
share an agent. -/
theorem control :
    memberBusy (state "k") (memberView ((state "k").tasks.getD 0 default) 3) (checker "k") "c" = false ∧
    invalidAgentWait (state "k") (waiter "k") = "" ∧ RunningSnapshotFwd (state "k") ∧ ¬ RunningSnapshot (state "k") ∧
    OccupantsApart (state "k") ∧ ApartByPlace (state "k") := by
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

/-! ## The sibling guard, planted out

An intentionally broken runtime: `agentWaitReadyPlanted` is `agentWaitReady` (`Step.lean:237-255`) without the
sibling test `member && groupAgentRunning …` (Go's `agentWaitReady` member branch, `core/workflow/agent_wait.go:318-329`,
over `groupAgentRunning`, `core/workflow/group.go:323-343`), and `agentAvailablePlanted` is `agentAvailable`
(`Step.lean:1656-1700`) reading it. Task `a` stands at its planner (place 1), joined to its tester (place 2), both
under the planned agent `x`; the planner runs (an open run of the generation, and its occupant), and the tester's
member wait is valid. The planted fact starts the tester under `x` beside its running sibling: two live keys of one
task share an agent, which the sibling-inclusive separation (`OccupantsApart`) refutes (`witness`). The control is the
unplanted runtime on the same state: the sibling test finds the planner's open run under `x`, so the tester stays
held, no start is owed, and the invariant holds after it (`control`). -/

namespace SiblingGuardPlant

/-- `agentWaitReady` without the sibling test. -/
def agentWaitReadyPlanted (s : State) (index : Nat) : Bool := Id.run do
  let w := s.agentWaiters.getD index default
  let (ti, ok) := taskIndex s.tasks w.task
  if !ok || (s.tasks.getD ti default).state != TaskRunning || w.childrenHeld ||
      (s.tasks.getD ti default).agentHeldByChildren then return false
  let t0 := s.tasks.getD ti default
  let member := memberStanding t0 w.place
  let t := if member then memberView t0 w.place else t0
  let (step, found) := stepAt t w.place
  let identity : AgentIdentity :=
    if found then startIdentity s t step w.claim else { planned := w.agent, claim := w.claimAgent }
  if agentRunning s w.task identity then return false
  for earlier in s.agentWaiters.take index do
    if earlier.generation != s.generation || earlier.childrenHeld || invalidAgentWait s earlier != "" then continue
    let (ti, ok) := taskIndex s.tasks earlier.task
    if ok && (s.tasks.getD ti default).state == TaskRunning && !(s.tasks.getD ti default).agentHeldByChildren &&
        agentsMatch identity { planned := earlier.agent, claim := earlier.claimAgent } then return false
  return true

/-- `agentAvailable` reading `agentWaitReadyPlanted`. -/
def agentAvailablePlanted (s : State) (at_ : Core.Time) (generation : Int64)
    (point : Option WorkPoint) : State × List Effect := Id.run do
  if generation != s.generation then return (s, [])
  let mut st : Stepping := { s, effects := [], «at» := at_ }
  if point.isNone then
    let mut i := 0
    for _ in s.agentWaiters do
      let w := st.s.agentWaiters.getD i default
      if w.episode != 0 then
        let by_ := invalidAgentWait st.s w
        if by_ != "" then
          st := mootAgentWait st i by_
          continue
      i := i + 1
  if st.s.lingers then return (st.s, st.effects)
  let mut i := 0
  for _ in st.s.agentWaiters do
    let w := st.s.agentWaiters.getD i default
    let wrongPoint := point.any fun p => p.episode != w.episode || p.subject != agentWaitSubject st.s.issue w
    if w.episode == 0 || w.generation != generation || invalidAgentWait st.s w != "" || wrongPoint ||
        !agentWaitReadyPlanted st.s i then
      i := i + 1
      continue
    let (ti, _) := taskIndex st.s.tasks w.task
    let t := st.s.tasks.getD ti default
    if memberStanding t w.place then
      st := startMemberWait st ti i
      continue
    let step := (stepAt t t.«at»).1
    let close : Core.Close := { kind := "start", subject := agentWaitSubject st.s.issue w, episode := w.episode,
                                outcome := Core.Started }
    st := (emit st { (default : Effect) with kind := EffectClose, close }).2
    st := removeAgentWait st i
    let t := { t with wait := "" }
    st := { st with s.tasks := putTask st.s.tasks ti t }
    let (holds, st') := holdsStart st t w.start.movedBack w.start.report w.start.reason default
    st := st'
    if holds then
      st := rememberHeldRetroAgent st t.id
      continue
    let t := st.s.tasks.getD ti default
    st := enterReady { st with carry := w.start.groupReports } t step w.claim w.start.movedBack w.start.report
      w.start.reason default true w.start.failed
    st := { st with carry := [] }
  return (st.s, st.effects)

/-- The planner, under the planned agent `x`. -/
def planner : LineStep := { (default : LineStep) with phase := Planning, role := Planner, claim := "p", agent := "x" }

/-- The tester, joined to the planner before it, under the same planned agent `x`. -/
def tester : LineStep :=
  { (default : LineStep) with phase := Testing, role := Tester, claim := "t", agent := "x", together := true }

/-- The tester's member wait at place 2 (`waitMember`). -/
def waiter : AgentWaiter :=
  { (default : AgentWaiter) with
    generation := 3, task := "a", place := 2, role := Tester, claim := "t",
    agent := (agentOfStep tester "t").planned, claimAgent := (agentOfStep tester "t").claim, episode := 5,
    start := { (default : Owe) with task := "a", place := 2, role := Tester, claim := "t", phase := Testing } }

/-- `a` at its planner, whose run is open and whose occupant holds `x`, its tester waiting for `x`. -/
def before : State :=
  { (default : State) with
    issue := "L-7", generation := 3, runningAgentsKnown := true,
    tasks := [{ (default : Task) with id := "a", line := [planner, tester], «at» := 1, state := TaskRunning }],
    openRuns := [{ (default : OpenRun) with
                   task := "a", place := 1, role := Planner, claim := "p", entry := 1, generation := 3 }],
    runningAgents := [{ task := "a", place := 1, agent := "x", claimAgent := "p", childrenHeld := false }],
    agentWaiters := [waiter] }

/-- The state meets the invariant, the tester's wait is valid, the runtime holds it and the planted runtime does not;
the planted fact leaves `a`'s occupants at 1 and 2 both under `x`, and the separation fails. -/
theorem witness :
    AgentInv before ∧ invalidAgentWait before waiter = "" ∧ agentWaitReady before 0 = false ∧
    agentWaitReadyPlanted before 0 = true ∧
    ((agentAvailablePlanted before 0 3 none).1.runningAgents.map fun o => (o.task, o.place, o.agent)) =
      [("a", 1, "x"), ("a", 2, "x")] ∧
    ¬ OccupantsApart (agentAvailablePlanted before 0 3 none).1 := by
  unfold AgentInv C5Frames.DistinctTasks
  decide +kernel

/-- The control: the unplanted runtime keeps the planner's occupant alone, owes the tester nothing, keeps its wait,
and the invariant holds after it. -/
theorem control :
    ((agentAvailable before 0 3 none).1.runningAgents.map fun o => (o.task, o.place)) = [("a", 1)] ∧
    (agentAvailable before 0 3 none).1.owed.length = 0 ∧
    (agentAvailable before 0 3 none).1.agentWaiters.map (·.episode) = [5] ∧
    AgentInv (agentAvailable before 0 3 none).1 := by
  unfold AgentInv C5Frames.DistinctTasks
  decide +kernel

end SiblingGuardPlant

/-! ## A stale sole occupant

Task `a` stands at its tester (place 2) and waits for its agent there, with no start owed; the snapshot still lists an
occupant of `a` at its planner (place 1). No running row of the record is that occupant: the loader copies the record's
running rows (`corerun/workflowcore/load.go:103-106`), and a planned task's row is running only where its `step_wait`
is empty (`pods/pods.go:389-391`), at its own place. The contract before reverse coverage (`RunningSnapshotFwd`) holds
of it, vacuously, since no live start stands; `RunningSnapshot` refuses it (`witness`). The control drops the stale
occupant: both hold (`control`). -/

namespace StaleSoleOccupant

def planner : LineStep := { (default : LineStep) with phase := Planning, role := Planner, claim := "p" }

def tester : LineStep := { (default : LineStep) with phase := Testing, role := Tester, claim := "t" }

/-- `a` at its tester waiting for its agent, its planner's occupant still listed. -/
def stale : State :=
  { (default : State) with
    issue := "L-7", generation := 3, runningAgentsKnown := true,
    tasks := [{ (default : Task) with id := "a", line := [planner, tester], «at» := 2, state := TaskRunning,
                wait := WaitAgent }],
    runningAgents := [{ task := "a", place := 1, agent := "", claimAgent := "p", childrenHeld := false }] }

/-- The same task, no occupant listed. -/
def clean : State := { stale with runningAgents := [] }

theorem witness : RunningSnapshotFwd stale ∧ ¬ RunningSnapshot stale := by
  decide +kernel

theorem control : RunningSnapshotFwd clean ∧ RunningSnapshot clean := by
  decide +kernel

end StaleSoleOccupant

/-! ## The rejoin's missed forget, planted back (S1)

Task `a`, an attester that implements nothing, runs its tester (place 1, planned agent `x`) waiting for nothing, its
occupant listed; its join is stale (its input `u` passed at `h2`, its join read `h1`). Task `b` waits for `x` in the
agent queue. The fixed runtime's rejoin (`rejoinAttester`, `Step.lean:1161-1179`; Go's `rejoinAttester`,
`core/workflow/attest.go`) puts `a` back at its first attesting place waiting for its join and forgets its occupants.
The plant `rejoinAttesterMissedForget` is that function without the one write of `runningAgents`: it keeps `a`'s
occupant, reverse coverage refuses the state, and the next agent-available fact refuses `b`, whose agent no live start
holds, on that occupant alone (`witness`). The fixed rejoin forgets it, the snapshot is whole, the same fact starts
`b`, and the fixed settle event reaches the rejoin and forgets the occupant (`control`). The record's next load drops
such an occupant too (`step_wait = 'join'` fails `pods/pods.go:391`; loader test Jobs `daemon-go-zsv96` and
`daemon-go-b7c2w`). The plant is at the function the settle calls, not the whole settle event: the event-level witness
of the old runtime ran `step before (NewSettle 300)`, which on the fixed runtime is the control. -/

namespace RejoinKeepsOccupant

/-- The fixed `rejoinAttester` with its forget of the task's running agents missed. -/
def rejoinAttesterMissedForget (st : Stepping) (ti : Nat) : Stepping := Id.run do
  let mut st := st
  let mut t := st.s.tasks.getD ti default
  let place := firstAttesting t
  let (step, ok) := stepAt t place
  if implements t || !ok then
    return st
  let «from» := standing t
  st := mootOwed st (fun o => o.task == t.id) Core.EntrySuperseded
  t := { t with «at» := place, state := TaskRunning, wait := WaitJoin, pass := t.pass + 1, joinAttempt := t.joinAttempt + 1 }
  st := { st with s.tasks := putTask st.s.tasks ti t }
  st := clearRejoinedRound st t place step
  st := (emit st { (default : Effect) with
    kind := EffectJoin
    join := { task := t.id, attempt := t.joinAttempt, role := step.role, place, phase := step.phase, «from»,
              reason := rejoinReason } }).2
  return st

def implStep : LineStep :=
  { (default : LineStep) with phase := Implementing, role := Implementer, claim := "i", implements := true }

def testStep : LineStep :=
  { (default : LineStep) with phase := Testing, role := Tester, claim := "c", agent := "x", attests := true }

def bStep : LineStep := { (default : LineStep) with phase := Testing, role := Tester, claim := "d", agent := "x" }

def waiterB : AgentWaiter :=
  { (default : AgentWaiter) with
    generation := 3, task := "b", place := 1, role := Tester, claim := "d", since := 100,
    agent := (agentOfStep bStep "d").planned, claimAgent := (agentOfStep bStep "d").claim, episode := 7,
    start := { (default : Owe) with task := "b", place := 1, role := Tester, claim := "d", phase := Testing } }

def before : State :=
  { (default : State) with
    issue := "L-7", generation := 3, runningAgentsKnown := true, attests := true,
    tasks := [{ (default : Task) with id := "u", line := [implStep], «at» := 1, state := TaskDone, passedHead := "h2" },
              { (default : Task) with id := "a", line := [testStep], «at» := 1, state := TaskRunning, needs := ["u"],
                joinedInputs := [{ key := "u", head := "h1" }] },
              { (default : Task) with id := "b", line := [bStep], «at» := 1, state := TaskRunning, wait := WaitAgent }],
    runningAgents := [{ task := "a", place := 1, agent := "x", claimAgent := "c", childrenHeld := false }],
    agentWaiters := [waiterB] }

/-- The settle's stepping at `a`'s rejoin. -/
def st0 : Stepping := { s := before, effects := [], «at» := 300 }

def planted : State := (rejoinAttesterMissedForget st0 1).s

def fixed : State := (rejoinAttester st0 1).s

theorem witness :
    AgentInv before ∧
    (planted.tasks.map fun t => (t.id, t.«at», t.wait)) = [("u", 1, ""), ("a", 1, WaitJoin), ("b", 1, WaitAgent)] ∧
    (planted.runningAgents.map fun o => (o.task, o.place)) = [("a", 1)] ∧ ¬ RunningSnapshot planted ∧
    (agentAvailable planted 310 3 none).1.agentWaiters.map (·.episode) = [7] ∧
    (agentAvailable planted 310 3 none).1.owed.length = 0 := by
  unfold AgentInv C5Frames.DistinctTasks
  decide +kernel

/-- The control: the fixed rejoin forgets `a`'s occupant, the snapshot is whole, the same fact starts `b`, and the
fixed settle event rejoins `a` and forgets it as well. -/
theorem control :
    (fixed.tasks.map fun t => (t.id, t.«at», t.wait)) = [("u", 1, ""), ("a", 1, WaitJoin), ("b", 1, WaitAgent)] ∧
    fixed.runningAgents.length = 0 ∧ RunningSnapshot fixed ∧
    (agentAvailable fixed 310 3 none).1.agentWaiters.length = 0 ∧
    ((agentAvailable fixed 310 3 none).1.owed.map (·.task)) = ["b"] ∧
    ((step before (NewSettle 300)).1.tasks.map fun t => (t.id, t.wait)) =
      [("u", ""), ("a", WaitJoin), ("b", WaitAgent)] ∧
    (step before (NewSettle 300)).1.runningAgents.length = 0 := by
  decide +kernel

end RejoinKeepsOccupant

/-! ## A member's own wait, its missed forget planted back (S5)

Task `a` runs its tester (place 1, agent `x`, claim `s`, an open run), joined to its checker (place 2, agent `x`,
claim `m`), whose row the record lists (no run, no owed start, no wait: `StandingMemberRow`). Task `b` waits in the
agent queue for the claim agent `m`. A hand-off of `a`'s lead (`awaitAgent` → `handGroup` → `handMembers`) enters the
checker (`enterMember`), whose agent is busy, so it waits (`waitMember`, `Step.lean:206-230`), and the fixed runtime's
wait forgets the member's occupant (`forgetMember`; Go's read leaves out a member with a live agent-wait obligation,
`pods/pods.go:392-398`). The plant `waitMemberMissedForget` is that function without the one write of
`runningAgents`: applied to the stepping the hand-off reaches it with, it keeps the checker's occupant, reverse coverage
refuses the state, and the next agent-available fact refuses `b` on that occupant's claim agent alone (`witness`). The
fixed wait forgets it, the snapshot is whole, the same fact starts `b`, and the fixed hand-off event leaves the lead's
occupant alone with the checker queued (`control`). The plant is at the function the hand-off calls, not the whole
event: the old runtime's event-level witness ran `step before handA`, which on the fixed runtime is the control. -/

namespace MemberWaitKeepsOccupant

/-- The fixed `waitMember` with its forget of the member's occupant missed. -/
def waitMemberMissedForget (st : Stepping) (t : Task) (place : Int64) (step : LineStep) (start : Owe)
    (since : Core.Time) : Stepping := Id.run do
  let mut st := mootAgentMember st t.id place Core.EntrySuperseded
  let claim := start.claim
  let o : Owe := { (default : Owe) with
    claim, role := step.role, task := t.id, place, phase := step.phase, movedBack := start.movedBack,
    report := start.report, reason := start.reason, failed := start.failed, groupReports := start.groupReports }
  let a := agentOfStep step claim
  let identity : AgentWaitIdentity :=
    { generation := st.s.generation, since, agent := a.planned, claimAgent := a.claim }
  let (id, next) := emit st { (default : Effect) with kind := EffectAwaitAgent, owe := o, agentWait := identity }
  st := next
  let w := waiterOfAwait { (default : Effect) with id, kind := EffectAwaitAgent, owe := o, agentWait := identity }
  st := { st with s.agentWaiters := put st.s.agentWaiters w fun a b =>
    (compare a.since b.since).then <| (compare a.task b.task).then (compare a.episode b.episode) }
  let opened : Core.Open := { kind := "start", subject := agentWaitSubject st.s.issue w, episode := id,
                              owner := st.s.owner, workLimit := Core.StartBound, «until» := 0 }
  return (emit st { (default : Effect) with kind := EffectOpen, «open» := opened }).2

def tester : LineStep := { (default : LineStep) with phase := Testing, role := Tester, claim := "s", agent := "x" }

def checker : LineStep :=
  { (default : LineStep) with phase := StepPhase, role := "checker", claim := "m", agent := "x", together := true }

def critic : LineStep := { (default : LineStep) with phase := Reviewing, role := "critic", claim := "m", agent := "y" }

def waiterB : AgentWaiter :=
  { (default : AgentWaiter) with
    generation := 3, task := "b", place := 1, role := "critic", claim := "m", since := 100,
    agent := (agentOfStep critic "m").planned, claimAgent := (agentOfStep critic "m").claim, episode := 7,
    start := { (default : Owe) with task := "b", place := 1, role := "critic", claim := "m", phase := Reviewing } }

def before : State :=
  { (default : State) with
    issue := "L-7", generation := 3, runningAgentsKnown := true,
    tasks := [{ (default : Task) with id := "a", line := [tester, checker], «at» := 1, state := TaskRunning },
              { (default : Task) with id := "b", line := [critic], «at» := 1, state := TaskRunning, wait := WaitAgent }],
    openRuns := [{ (default : OpenRun) with task := "a", place := 1, role := Tester, claim := "s", entry := 1,
                   generation := 3 }],
    runningAgents := [{ task := "a", place := 1, agent := "x", claimAgent := "s", childrenHeld := false },
                      { task := "a", place := 2, agent := "x", claimAgent := "m", childrenHeld := false }],
    agentWaiters := [waiterB] }

/-- The stepping the hand-off's entry of the checker reaches its wait with, and the start it holds there (the start
`enterMember` builds: the checker's claim `m`). -/
def st0 : Stepping := { s := before, effects := [], «at» := 300 }

def heldStart : Owe := { (default : Owe) with claim := "m" }

def planted : State := (waitMemberMissedForget st0 (before.tasks.getD 0 default) 2 checker heldStart 300).s

def fixed : State := (waitMember st0 (before.tasks.getD 0 default) 2 checker heldStart 300).s

/-- The hand-off of `a`'s lead. -/
def handA : Event :=
  NewAwaitAgent 300 { (default : Owe) with task := "a", place := 1, role := Tester, claim := "s", phase := Testing }

theorem witness :
    AgentInv before ∧
    (planted.agentWaiters.map fun w => (w.task, w.place)) = [("b", 1), ("a", 2)] ∧
    (planted.runningAgents.map fun o => (o.task, o.place)) = [("a", 1), ("a", 2)] ∧ ¬ RunningSnapshot planted ∧
    ((agentAvailable planted 310 3 none).1.agentWaiters.map fun w => (w.task, w.place)) = [("b", 1), ("a", 2)] ∧
    (agentAvailable planted 310 3 none).1.owed.length = 0 := by
  unfold AgentInv C5Frames.DistinctTasks
  decide +kernel

/-- The control: the fixed wait forgets the checker's occupant, the snapshot is whole, the same fact starts `b`, and
the fixed hand-off event queues the checker and keeps the lead's occupant alone. -/
theorem control :
    (fixed.runningAgents.map fun o => (o.task, o.place)) = [("a", 1)] ∧ RunningSnapshot fixed ∧
    ((agentAvailable fixed 310 3 none).1.owed.map (·.task)) = ["b"] ∧
    (((step before handA).1.agentWaiters.map fun w => (w.task, w.place)) = [("b", 1), ("a", 2)]) ∧
    (((step before handA).1.runningAgents.map fun o => (o.task, o.place)) = [("a", 1)]) ∧
    RunningSnapshot (step before handA).1 := by
  decide +kernel

end MemberWaitKeepsOccupant

/-! ## A delivered lead and its member's release share an agent in the copy's raw run of events

An unrestricted counterexample, outside the contract: the copy's raw run of events, which steps each state the last
step left, is not Go's runner. Task `a` stands at its planner (place 1, agent `x`), joined to its tester (place 2,
agent `x`); the planner is owed its start (effect 1) and listed, and the tester's member wait is valid, held behind that
owed start (`groupAgentRunning` reads owed starts and open runs). The delivery of effect 1 closes the owed start
(`step`'s delivered arm, `Step.lean:1927-1929`) and opens no run: the copy reads open runs from the record alone. The
planner stays a live start (running, waiting for nothing). The next agent-available fact then finds the tester free (no
sibling run, no sibling owe) and starts it under `x`: two live keys of `a` share `x`, so the sibling-inclusive
separation fails two raw steps after a state that meets the invariant and the reload premise (`witness`); the state
between them fails the reload premise. The control is the same state with the planner's run open, as the record holds
it from the fact that owed the start (the `owe_task` carrier, `corerun/workflowcore/save.go:29-30`): the tester stays
held and the invariant holds (`control`). Go's runner reloads between the two facts (`corerun/apply.go:186-202`), and
the load holds the delivered start's run; the statement over the runner's run is `run_keeps_one_live_start` over
`FactRun` (StartAgentWhole.lean). -/

namespace DeliveredSiblingAlias

def planner : LineStep := { (default : LineStep) with phase := Planning, role := Planner, claim := "p", agent := "x" }

def tester : LineStep :=
  { (default : LineStep) with phase := Testing, role := Tester, claim := "t", agent := "x", together := true }

def waiter : AgentWaiter :=
  { (default : AgentWaiter) with
    generation := 3, task := "a", place := 2, role := Tester, claim := "t", since := 100,
    agent := (agentOfStep tester "t").planned, claimAgent := (agentOfStep tester "t").claim, episode := 5,
    start := { (default : Owe) with task := "a", place := 2, role := Tester, claim := "t", phase := Testing } }

/-- `a` at its planner, owed its start (effect 1), its tester waiting, and, where `run`, the planner's run open. -/
def before (run : Bool) : State :=
  { (default : State) with
    issue := "L-7", generation := 3, runningAgentsKnown := true, lastEffect := 5,
    tasks := [{ (default : Task) with id := "a", line := [planner, tester], «at» := 1, state := TaskRunning }],
    owed := [{ (default : Owed) with effect := 1, claim := "p", task := "a", place := 1, role := Planner, entry := 1 }],
    openRuns := if run then [{ (default : OpenRun) with task := "a", place := 1, role := Planner, claim := "p",
                                entry := 1, generation := 3 }] else [],
    runningAgents := [{ task := "a", place := 1, agent := "x", claimAgent := "p", childrenHeld := false }],
    agentWaiters := [waiter] }

def delivered (run : Bool) : State := (step (before run) (NewDelivered 300 1)).1

def released (run : Bool) : State := (step (delivered run) (NewAgentAvailable 310 3)).1

theorem witness :
    AgentInv (before false) ∧ RunsBacked (before false) ∧ AgentInv (delivered false) ∧ ¬ RunsBacked (delivered false) ∧
    ((released false).runningAgents.map fun o => (o.task, o.place, o.agent)) = [("a", 1, "x"), ("a", 2, "x")] ∧
    ¬ OccupantsApart (released false) := by
  unfold AgentInv C5Frames.DistinctTasks
  decide +kernel

theorem control :
    AgentInv (before true) ∧ AgentInv (delivered true) ∧ RunsBacked (delivered true) ∧
    ((released true).runningAgents.map fun o => (o.task, o.place)) = [("a", 1)] ∧ AgentInv (released true) := by
  unfold AgentInv C5Frames.DistinctTasks
  decide +kernel

end DeliveredSiblingAlias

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
/-- info: 'Workflow.TwoOccupants.witness' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms TwoOccupants.witness
/-- info: 'Workflow.TwoOccupants.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms TwoOccupants.control
/-- info: 'Workflow.SiblingGuardPlant.witness' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms SiblingGuardPlant.witness
/-- info: 'Workflow.SiblingGuardPlant.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms SiblingGuardPlant.control
/-- info: 'Workflow.StaleSoleOccupant.witness' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms StaleSoleOccupant.witness
/-- info: 'Workflow.StaleSoleOccupant.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms StaleSoleOccupant.control
/-- info: 'Workflow.RejoinKeepsOccupant.witness' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms RejoinKeepsOccupant.witness
/-- info: 'Workflow.RejoinKeepsOccupant.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms RejoinKeepsOccupant.control
/-- info: 'Workflow.MemberWaitKeepsOccupant.witness' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms MemberWaitKeepsOccupant.witness
/-- info: 'Workflow.MemberWaitKeepsOccupant.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms MemberWaitKeepsOccupant.control

end Workflow
