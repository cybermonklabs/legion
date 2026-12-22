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
  - its task's own wait (`StartFromOwn`, `fromOwn_keeps`) holds the task at its retro, or enters its place: the merge
    taken or already in the issue's base (`quiet_keeps`), or the start owed, its occupant put in under the agent the
    release read free (`owe_keeps`; `wait_free`: `agentWaitReady` found no other task's occupant under it);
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

/-- Starting a non-head wait removes that wait, and changes just that member's owe and occupant. -/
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
  refine aside_keeps_frame hB hi hT hp hS hk ha hg ?_ ?_ hra
  · intro w hwS hne
    rw [hwq]
    exact mem_remove_of_ne hwS fun he => hne (by rw [he]; exact hwj)
  · intro o hoS hne
    rw [hSo, List.mem_append, List.mem_filter, List.mem_singleton] at hoS
    rcases hoS with ⟨ho, -⟩ | rfl
    · exact ho
    · exact absurd hn hne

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

/-- The reconciling pass withdraws only stale held starts: a stale held start holds nothing (`MemberWaitsAt`), so every
task's held start at its place stays held, and the invariant holds after it. -/
theorem reconcile_keeps (s : State) (at_ : Core.Time) (h : AgentInv s) : AgentInv (reconciled s at_).s := by
  let out := (reconciled s at_).s
  have hw : out.agentWaiters = s.agentWaiters.filter (fun w => w.episode == 0 || staleWait s w == "") := rfl
  have hs : out.agentWaiters.Sublist s.agentWaiters := by
    rw [hw]
    exact List.filter_sublist
  have hv (w : AgentWaiter) : invalidAgentWait out w = invalidAgentWait s w :=
    HandGroup.invalidAgentWait_congr rfl rfl rfl w
  have hAt (id : String) (p : Int64) :
      (∃ w ∈ out.agentWaiters, w.task = id ∧ w.place = p ∧ invalidAgentWait out w = "") ↔
      ∃ w ∈ s.agentWaiters, w.task = id ∧ w.place = p ∧ invalidAgentWait s w = "" := by
    constructor
    · rintro ⟨w, hm, hi, hp, hValid⟩
      exact ⟨w, hs.subset hm, hi, hp, (hv w).symm.trans hValid⟩
    · rintro ⟨w, hm, hi, hp, hValid⟩
      refine ⟨w, ?_, hi, hp, (hv w).trans hValid⟩
      rw [hw, List.mem_filter]
      exact ⟨hm, by simp only [staleWait_eq, hValid, beq_self_eq_true, Bool.or_true]⟩
  have hKey (t : Task) (p : Int64) : LiveKey out t p ↔ LiveKey s t p := by
    simp only [LiveKey, LiveTask, MemberWaitsAt, MemberLive, hAt,
      show out.openRuns = s.openRuns from rfl, show out.generation = s.generation from rfl,
      show out.owed = s.owed from rfl]
  refine ⟨⟨h.1.1, h.1.2.1, ?_, ?_, ?_, fun w hw' => h.1.owned w (hs.subset hw'), ?_⟩, ?_, h.2.2⟩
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
  · exact StartAgentMove.memberClauses_sublist h.1.2.2.2.2.2.2 rfl rfl rfl rfl (fun _ ha => ha) hs (fun _ ho => ho)
  · intro a ha b hb hab hca hcb hla hlb
    have hBack {id : String} {p : Int64} (hh : LiveKeyId out id p) : LiveKeyId s id p := by
      obtain ⟨t, ht, hid, hl, hr⟩ := hh
      exact ⟨t, ht, hid, (hKey t p).1 hl, hr⟩
    exact h.2.1 a ha b hb hab hca hcb (hBack hla) (hBack hlb)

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
