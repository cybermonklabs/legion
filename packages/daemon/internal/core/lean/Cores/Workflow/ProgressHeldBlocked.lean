import Cores.Workflow.ProgressRelease2

/-!
# The close's `AgentAvailable` leaves every held start blocked (`HeldBlocked`)

INFRA-6532, M2 (Main's decision of 2026-12-19: a held start whose agent is free is no move). `agentAvailable_blocked`:
where `Inv` holds, after `AgentAvailable` at the issue's generation (`Step.lean:778-817`) every held start of a task that
runs and waits for its agent has a blocker (`Blocked`): an occupant of the running steps (`OccupantHolds`) or an earlier
held start (`EarlierHolds`) holds its agent.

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
  oneMerge : OneMerge x
  beneath : x.beneath = []
  resting : x.resting = []
  children : x.openChildren = []
  unheld : ∀ u ∈ x.tasks, u.agentHeldByChildren = false

theorem base_of_inv {x : State} (hI : Inv x) : Base x := by
  have hM : OneMerge x := hI.1.2.2.2.2.1
  obtain ⟨⟨⟨hN, -, -⟩, hk, -⟩, ⟨-, hb, hr, hc, hu, -⟩, -, -⟩ := hI
  exact ⟨hN, hk, hM, hb, hr, hc, fun v hv => (hu v hv).2.2.2⟩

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
  mergeKeys : b.1.s.tasks.map mergeKey = x.tasks.map mergeKey
  tasks : ∀ j, b.1.s.tasks.getD j default = x.tasks.getD j default ∨ (b.1.s.tasks.getD j default).wait = ""
  occ : ∀ a ∈ b.1.s.runningAgents,
    ∀ j < b.1.s.tasks.length, (b.1.s.tasks.getD j default).id = a.task → (b.1.s.tasks.getD j default).wait ≠ WaitAgent
  free : ∀ w ∈ b.1.s.agentWaiters, w.childrenHeld = false ∧ w.episode ≠ 0
  covered : ∀ m < b.2, Covered b.1.s m

/-! ## Lists -/

theorem getD_mem {α : Type} [Inhabited α] {l : List α} {i : Nat} (h : i < l.length) : l.getD i default ∈ l := by
  rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem h]
  exact List.getElem_mem h

theorem mem_take_index {α : Type} [Inhabited α] {l : List α} {c : Nat} {e : α} (h : e ∈ l.take c) :
    ∃ j, j < c ∧ j < l.length ∧ l.getD j default = e := by
  obtain ⟨j, hj, hje⟩ := List.mem_iff_getElem.mp h
  simp only [List.length_take] at hj
  refine ⟨j, by omega, by omega, ?_⟩
  simp only [List.getElem_take] at hje
  rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem (by omega)]
  simpa using hje

theorem getD_mem_take {α : Type} [Inhabited α] {l : List α} {c j : Nat} (hj : j < c) (hjl : j < l.length) :
    l.getD j default ∈ l.take c :=
  List.mem_iff_getElem.mpr ⟨j, by simp; omega, by simp [List.getD_eq_getElem?_getD, hjl]⟩

theorem getD_remove_lt {α : Type} [Inhabited α] {l : List α} {c m : Nat} (hm : m < c) (hc : c ≤ l.length) :
    (l.take c ++ l.drop (c + 1)).getD m default = l.getD m default := by
  rw [List.getD_eq_getElem?_getD, List.getD_eq_getElem?_getD, List.getElem?_append_left (by simp; omega)]
  simp [List.getElem?_take, hm]

/-! ## The agent a held start waits for -/

theorem waitAgentOf_held {s : State} {c : Nat}
    (hf : (taskIndex s.tasks (s.agentWaiters.getD c default).task).2 = true) :
    WaitAgentOf s (s.agentWaiters.getD c default) = heldIdentity s c := by
  unfold WaitAgentOf heldIdentity
  rw [taskWithId_eq]
  simp only [hf, ↓reduceIte]

theorem heldIdentity_eq {s s' : State} {m : Nat}
    (hw : s'.agentWaiters.getD m default = s.agentWaiters.getD m default)
    (hids : s'.tasks.map (·.id) = s.tasks.map (·.id))
    (ht : s'.tasks.getD (taskIndex s.tasks (s.agentWaiters.getD m default).task).1 default =
      s.tasks.getD (taskIndex s.tasks (s.agentWaiters.getD m default).task).1 default)
    (hn : ∀ a ∈ s.runningAgents,
      a.task ≠ (s.tasks.getD (taskIndex s.tasks (s.agentWaiters.getD m default).task).1 default).id)
    (hn' : ∀ a ∈ s'.runningAgents,
      a.task ≠ (s.tasks.getD (taskIndex s.tasks (s.agentWaiters.getD m default).task).1 default).id) :
    heldIdentity s' m = heldIdentity s m := by
  have htie := C5Frames.taskIndex_ids hids (s.agentWaiters.getD m default).task
  unfold heldIdentity
  dsimp only
  rw [hw, htie, ht, startIdentity_none hn, startIdentity_none hn']

/-- A valid held start of a task no occupant names waits for the agent another valid held start of that task
recorded. -/
theorem waitAgentOf_valid {s : State} {w u : AgentWaiter} (hv : invalidAgentWait s w = "")
    (hu : invalidAgentWait s u = "") (hepu : u.episode ≠ 0)
    (hidx : (taskIndex s.tasks u.task).1 = (taskIndex s.tasks w.task).1)
    (hn : ∀ a ∈ s.runningAgents, a.task ≠ (s.tasks.getD (taskIndex s.tasks w.task).1 default).id) :
    WaitAgentOf s w = ⟨u.agent, u.claimAgent⟩ := by
  obtain ⟨-, hf, ⟨-, hatw, -⟩, ⟨hst, -, hclw, -⟩⟩ := valid_wait hv
  obtain ⟨-, -, ⟨-, hatu, -⟩, ⟨-, -, hclu, hagu⟩⟩ := valid_wait hu
  rw [hidx] at hatu hclu hagu
  obtain ⟨h1, h2, -⟩ := hagu hepu
  have hp : u.place = w.place := hatu.symm.trans hatw
  have hc : u.claim = w.claim := by rw [← hclu, ← hclw, hp]
  unfold WaitAgentOf
  rw [taskWithId_eq]
  simp only [hf, ↓reduceIte, hst, startIdentity_none hn]
  rw [h1, h2, hp, hc]

theorem sameAgent_self_of_match {Y X : AgentIdentity} (h : agentsMatch Y X = true) : SameAgent X X := by
  unfold agentsMatch at h
  unfold SameAgent
  simp only [Bool.or_eq_true, Bool.and_eq_true, bne_iff_ne, ne_eq, beq_iff_eq] at h
  rcases h with ⟨h1, h2⟩ | ⟨h1, h2⟩
  · exact Or.inl ⟨h2 ▸ h1, rfl⟩
  · exact Or.inr ⟨h2 ▸ h1, rfl⟩

/-- A held start that may not start has a blocker: `agentWaitReady`'s false is an occupant or an earlier held start
that holds its agent, where its task is found, runs and is not held by its children, and it is not held by
children. -/
theorem blocked_of_unready {s : State} {c : Nat} (hk : s.runningAgentsKnown = true)
    (hM : ∀ t ∈ s.tasks, ∀ u ∈ s.tasks, merges t = true → merges u = true → t.id = u.id)
    (hch : (s.agentWaiters.getD c default).childrenHeld = false)
    (hf : (taskIndex s.tasks (s.agentWaiters.getD c default).task).2 = true)
    (hrun : (s.tasks.getD (taskIndex s.tasks (s.agentWaiters.getD c default).task).1 default).state = TaskRunning)
    (hu : (s.tasks.getD (taskIndex s.tasks (s.agentWaiters.getD c default).task).1 default).agentHeldByChildren =
      false)
    (hre : agentWaitReady s c = false) : Blocked s c := by
  have hid := waitAgentOf_held hf
  refine Classical.byContradiction fun hB => ?_
  obtain ⟨hO, hE⟩ := not_or.mp hB
  have hW : WaitReady s c := by
    refine ⟨?_, hch, ?_, ?_⟩
    · rw [taskWithId_any, hf, hrun, hu]
      simp
    · by_cases hm : (WaitStepOf s (s.agentWaiters.getD c default)).phase = Merging
      · simp only [HoldsForStep, hm, ↓reduceIte]
        exact no_other_merger hM hf hm _
      · simp only [HoldsForStep, hm, ↓reduceIte, RunsUnder, hk]
        rintro ⟨o, ho, hne, hcho, hsame⟩
        rw [hid, sameAgent_iff] at hsame
        exact hO ⟨o, ho, hne, hcho, hsame⟩
    · intro e he hge hche hste hany hsame
      obtain ⟨j, hjc, -, rfl⟩ := mem_take_index he
      rw [taskWithId_any] at hany
      simp only [Bool.and_eq_true, beq_iff_eq, Bool.not_eq_true'] at hany
      rw [hid, sameAgent_iff] at hsame
      rw [staleWait_eq] at hste
      exact hE ⟨j, hjc, hge, hche, hste, hany.1, hany.2.1, hany.2.2, hsame⟩
  rw [waitReady_iff, hre] at hW
  exact absurd hW (by decide)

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
    agentWaitReady s c = false := by
  cases hr : agentWaitReady s c
  · rfl
  · exfalso
    obtain ⟨-, -, -, hE⟩ := (waitReady_iff s c).mpr hr
    have hfu := (valid_wait hvu).2.1
    apply hE _ (getD_mem_take hjc hjl) hg hch (by rw [staleWait_eq]; exact hvu)
      (by rw [taskWithId_any, hfu, hrun, hheld]; simp)
    rw [waitAgentOf_valid hv hvu hepu hidx hn]
    exact sameAgent_self_of_match hm

/-! ## The second pass -/

section Pass

variable {x : State} {N k : Nat} {b : Stepping × Nat}

theorem BInv.lt (h : BInv x N k b) (hk : k < N) : b.2 < b.1.s.agentWaiters.length := by
  have := h.count
  omega

theorem BInv.unheld (hB : Base x) (h : BInv x N k b) {j : Nat} (hj : j < b.1.s.tasks.length)
    (hw : (b.1.s.tasks.getD j default).wait = WaitAgent) : (b.1.s.tasks.getD j default).agentHeldByChildren = false := by
  rcases h.tasks j with e | e
  · rw [e]
    have hj' : j < x.tasks.length := by rw [← SettleFrame.length_of_ids h.ids]; exact hj
    exact hB.unheld _ (getD_mem hj')
  · rw [hw] at e
    exact absurd e (by decide)

/-- A pass that skips its held start, which has a blocker where the second pass reads it. -/
theorem bInv_skip (h : BInv x N k b) (hc : Covered b.1.s b.2) : BInv x N (k + 1) (b.1, b.2 + 1) := by
  refine ⟨?_, h.kept, h.ids, h.mergeKeys, h.tasks, h.occ, h.free, ?_⟩
  · show b.2 + 1 + N = b.1.s.agentWaiters.length + (k + 1)
    have := h.count
    omega
  · intro m hm
    show Covered b.1.s m
    rcases Nat.lt_or_eq_of_le (Nat.le_of_lt_succ hm) with hm | rfl
    · exact h.covered m hm
    · exact hc

/-- A pass that releases its held start: every blocker of an earlier held start stays one. -/
theorem bInv_release (hB : Base x) (h : BInv x N k b) (hk : k < N)
    (hv : invalidAgentWait b.1.s (heldW b.1 b.2) = "") (hre : agentWaitReady b.1.s b.2 = true) :
    BInv x N (k + 1) (releaseFree b.1 b.2, b.2) := by
  have hlen := h.lt hk
  obtain ⟨-, hf, ⟨hTw, -, -⟩, -⟩ := valid_wait hv
  obtain ⟨hlt', -, -⟩ := C5Frames.taskIndex_found hf
  have hNb : (b.1.s.tasks.map (·.id)).Nodup := by rw [h.ids]; exact hB.nodup
  obtain ⟨r', hK, hW, -, hRA, hT⟩ := releaseFree_spec (st := b.1) (i := b.2)
    (h.kept.beneath.trans hB.beneath) (h.kept.resting.trans hB.resting) (h.kept.children.trans hB.children) hf
  have hZ : ∃ Z, (releaseFree b.1 b.2).s.tasks = b.1.s.tasks.set (heldIdx b.1 b.2) Z ∧ Z.wait = "" ∧
      Z.id = (heldT b.1 b.2).id ∧ mergeKey Z = mergeKey (heldT b.1 b.2) := by
    rcases hT with ⟨state, e, -⟩ | ⟨e, -⟩ | ⟨e, -⟩ <;> exact ⟨_, e, rfl, rfl, rfl⟩
  obtain ⟨Z, hZt, hZw, hZid, hZkey⟩ := hZ
  have hlenZ : (releaseFree b.1 b.2).s.tasks.length = b.1.s.tasks.length := by rw [hZt, List.length_set]
  have hgetZ : ∀ j, (releaseFree b.1 b.2).s.tasks.getD j default =
      if j = heldIdx b.1 b.2 then Z else b.1.s.tasks.getD j default := by
    intro j
    rw [hZt]
    split
    · rename_i e; subst e; exact C5Frames.getD_set_self hlt'
    · rename_i e; exact SettleFrame.getD_set_ne e
  have hnoT : ∀ a ∈ b.1.s.runningAgents, a.task ≠ (heldT b.1 b.2).id := fun a ha he =>
    h.occ a ha (heldIdx b.1 b.2) hlt' he.symm hTw
  have hRA' : ∀ a ∈ (releaseFree b.1 b.2).s.runningAgents,
      a ∈ b.1.s.runningAgents ∨ a.task = (heldT b.1 b.2).id := by
    intro a ha
    rcases hRA with e | e
    · rw [e] at ha; exact Or.inl ha
    · rw [e] at ha
      rcases Release.mem_put_cases ha with h1 | h1
      · exact Or.inl h1
      · exact Or.inr (by rw [h1]; rfl)
  have hRA0 : ∀ a ∈ b.1.s.runningAgents, a ∈ (releaseFree b.1 b.2).s.runningAgents := by
    intro a ha
    rcases hRA with e | e
    · rw [e]; exact ha
    · rw [e]
      exact mem_put_of_mem ha fun hc => hnoT a ha (Std.LawfulEqOrd.eq_of_compare hc)
  have hids' : (releaseFree b.1 b.2).s.tasks.map (·.id) = b.1.s.tasks.map (·.id) := by
    rw [hZt, C5Frames.map_id_set hZid.symm]
  have hocc' : ∀ a ∈ (releaseFree b.1 b.2).s.runningAgents, ∀ j < (releaseFree b.1 b.2).s.tasks.length,
      ((releaseFree b.1 b.2).s.tasks.getD j default).id = a.task →
      ((releaseFree b.1 b.2).s.tasks.getD j default).wait ≠ WaitAgent := by
    intro a ha j hj hid
    by_cases hj' : j = heldIdx b.1 b.2
    · simp only [hgetZ, hj', ↓reduceIte] at hid ⊢
      rw [hZw]; decide
    · simp only [hgetZ, hj', ↓reduceIte] at hid ⊢
      rcases hRA' a ha with ha' | ha'
      · exact h.occ a ha' j (by rw [← hlenZ]; exact hj) hid
      · exact absurd (index_eq_of_id hNb (by rw [← hlenZ]; exact hj) hlt' (hid.trans ha')) hj'
  refine ⟨?_, h.kept.trans hK, by rw [hids', h.ids], by rw [hZt, mergeKeys_set hZkey, h.mergeKeys], ?_,
    hocc', ?_, ?_⟩
  · show b.2 + N = (releaseFree b.1 b.2).s.agentWaiters.length + (k + 1)
    rw [hW, List.length_append, List.length_take, List.length_drop]
    have := h.count
    omega
  · intro j
    rw [hgetZ]
    split
    · exact Or.inr hZw
    · exact h.tasks j
  · intro w hw
    rw [hW] at hw
    rcases List.mem_append.mp hw with hw | hw
    · exact h.free w (List.mem_of_mem_take hw)
    · exact h.free w (List.mem_of_mem_drop hw)
  · intro m hm
    show Covered (releaseFree b.1 b.2).s m
    have hwm : (releaseFree b.1 b.2).s.agentWaiters.getD m default = b.1.s.agentWaiters.getD m default := by
      rw [hW]; exact getD_remove_lt hm (Nat.le_of_lt hlen)
    unfold Covered
    rw [hwm]
    intro hg' hepm hvm hrunm
    have htie := C5Frames.taskIndex_ids hids' (b.1.s.agentWaiters.getD m default).task
    obtain ⟨-, hfv', ⟨hvw', -, -⟩, -⟩ := valid_wait hvm
    rw [htie] at hfv' hvw' hrunm
    have hjv : (taskIndex b.1.s.tasks (b.1.s.agentWaiters.getD m default).task).1 ≠ heldIdx b.1 b.2 := by
      intro e
      simp only [hgetZ, e, ↓reduceIte, hZw] at hvw'
      exact absurd hvw' (by decide)
    have htv : (releaseFree b.1 b.2).s.tasks.getD (taskIndex b.1.s.tasks (b.1.s.agentWaiters.getD m default).task).1
        default = b.1.s.tasks.getD (taskIndex b.1.s.tasks (b.1.s.agentWaiters.getD m default).task).1 default := by
      simp only [hgetZ, hjv, ↓reduceIte]
    have hvs : invalidAgentWait b.1.s (b.1.s.agentWaiters.getD m default) = "" := by
      rw [← invalidAgentWait_task hK.generation hK.architect hids' _ htv]; exact hvm
    rw [htv] at hvw' hrunm
    have hBl := h.covered m hm (hg'.trans hK.generation) hepm hvs hrunm
    have hjvlt := (C5Frames.taskIndex_found hfv').1
    have hn : ∀ a ∈ b.1.s.runningAgents,
        a.task ≠ (b.1.s.tasks.getD (taskIndex b.1.s.tasks (b.1.s.agentWaiters.getD m default).task).1 default).id :=
      fun a ha he => h.occ a ha _ hjvlt he.symm hvw'
    have hn' : ∀ a ∈ (releaseFree b.1 b.2).s.runningAgents,
        a.task ≠ (b.1.s.tasks.getD (taskIndex b.1.s.tasks (b.1.s.agentWaiters.getD m default).task).1 default).id :=
      fun a ha he => hocc' a ha _ (by rw [hlenZ]; exact hjvlt) (by rw [htv]; exact he.symm) (by rw [htv]; exact hvw')
    have hid : heldIdentity (releaseFree b.1 b.2).s m = heldIdentity b.1.s m := heldIdentity_eq hwm hids' htv hn hn'
    rcases hBl with ⟨a, ha, hne, hcha, hma⟩ | ⟨j, hjm, hgj, hchj, hvj, hfj, hrj, huj, hmj⟩
    · exact Or.inl ⟨a, hRA0 a ha, by rw [hwm]; exact hne, hcha, by rw [hid]; exact hma⟩
    · have hjl : j < b.1.s.agentWaiters.length := by omega
      by_cases hju : (taskIndex b.1.s.tasks (b.1.s.agentWaiters.getD j default).task).1 = heldIdx b.1 b.2
      · have := not_ready_of_twin (by omega) hjl hv hvj (h.free _ (getD_mem hjl)).2 hju hnoT hgj hchj hrj huj hmj
        rw [hre] at this
        exact absurd this (by decide)
      · have hwj : (releaseFree b.1 b.2).s.agentWaiters.getD j default = b.1.s.agentWaiters.getD j default := by
          rw [hW]; exact getD_remove_lt (by omega) (Nat.le_of_lt hlen)
        have htiu := C5Frames.taskIndex_ids hids' (b.1.s.agentWaiters.getD j default).task
        have htu : (releaseFree b.1 b.2).s.tasks.getD (taskIndex b.1.s.tasks (b.1.s.agentWaiters.getD j default).task).1
            default = b.1.s.tasks.getD (taskIndex b.1.s.tasks (b.1.s.agentWaiters.getD j default).task).1 default := by
          simp only [hgetZ, hju, ↓reduceIte]
        have hvj' : invalidAgentWait (releaseFree b.1 b.2).s (b.1.s.agentWaiters.getD j default) = "" := by
          rw [invalidAgentWait_task hK.generation hK.architect hids' _ htu]; exact hvj
        right
        refine ⟨j, ?_⟩
        unfold EarlierHolds
        rw [hwj, htiu, htu, hid, hK.generation]
        exact ⟨hjm, hgj, hchj, hvj', hfj, hrj, huj, hmj⟩

/-- Each pass of the second loop keeps the invariant. -/
theorem bInv_step (hB : Base x) (h : BInv x N k b) (hk : k < N) :
    BInv x N (k + 1) (startStep x.generation b) := by
  have hlen := h.lt hk
  unfold startStep
  split
  · rename_i hc
    refine bInv_skip h ?_
    intro hg hep hv hrun
    have e1 : ((b.1.s.agentWaiters.getD b.2 default).episode == 0) = false := beq_eq_false_iff_ne.mpr hep
    have e2 : ((b.1.s.agentWaiters.getD b.2 default).generation != x.generation) = false := by
      rw [hg, h.kept.generation]; exact bne_self_eq_false _
    have e3 : (invalidAgentWait b.1.s (b.1.s.agentWaiters.getD b.2 default) != "") = false := by rw [hv]; rfl
    rw [e1, e2, e3] at hc
    have hre : agentWaitReady b.1.s b.2 = false := by simpa using hc
    obtain ⟨-, hf, ⟨hTw, -, -⟩, -⟩ := valid_wait hv
    exact blocked_of_unready (h.kept.known.trans hB.known) (uniqueMerger_of_keys h.mergeKeys hB.oneMerge)
      (h.free _ (getD_mem hlen)).1 hf hrun (h.unheld hB (C5Frames.taskIndex_found hf).1 hTw) hre
  · rename_i hc
    simp only [Bool.or_eq_true, beq_iff_eq, bne_iff_ne, ne_eq, Bool.not_eq_true', not_or, Decidable.not_not,
      Bool.not_eq_false] at hc
    obtain ⟨⟨⟨⟨-, -⟩, hv⟩, -⟩, hre⟩ := hc
    have hf : (taskIndex b.1.s.tasks (heldW b.1 b.2).task).2 = true := (valid_wait hv).2.1
    have hh := (heldHold_eq (h.kept.beneath.trans hB.beneath) (h.kept.resting.trans hB.resting)
      (h.kept.children.trans hB.children) hf).1
    simp only [hh, Bool.false_eq_true, ↓reduceIte]
    exact bInv_release hB h hk hv hre

theorem bInv_iter (hB : Base x) {b0 : Stepping × Nat} (h0 : BInv x N 0 b0) :
    ∀ k, k ≤ N → BInv x N k (iter (startStep x.generation) k b0)
  | 0, _ => h0
  | k + 1, hk => by
    rw [iter_succ']
    exact bInv_step hB (bInv_iter hB h0 k (Nat.le_of_succ_le hk)) hk

/-- The second pass starts from what the first left. -/
theorem bInv_zero (hI : Inv x) (b : Stepping × Nat)
    (hb : ∃ e, b.1.s = { x with agentWaiters := x.agentWaiters.filter (keepW x), lastEffect := e }) (h2 : b.2 = 0) :
    BInv x b.1.s.agentWaiters.length 0 b := by
  obtain ⟨e, he⟩ := hb
  obtain ⟨⟨⟨hN, -, -⟩, -, -, -, -, hep, -⟩, ⟨-, -, -, -, -, hw⟩, -, ⟨-, hocc⟩⟩ := hI
  have hT : b.1.s.tasks = x.tasks := by rw [he]
  have hR : b.1.s.runningAgents = x.runningAgents := by rw [he]
  refine ⟨by rw [h2]; omega, by rw [he]; exact ⟨rfl, rfl, rfl, rfl, rfl, rfl⟩, by rw [hT],
    by rw [hT], fun j => Or.inl (by rw [hT]), ?_, ?_, ?_⟩
  · intro a ha j hj hid
    rw [hR] at ha
    rw [hT] at hj hid ⊢
    obtain ⟨u, hu, huid, hidle⟩ := hocc a ha
    rw [getD_eq_of_id hN hj hu (hid.trans huid.symm)]
    rcases hidle with ⟨⟨-, hw⟩, -⟩ | ⟨-, hw⟩ <;> rw [hw] <;> decide
  · intro w hwm
    rw [he] at hwm
    have hwx := (List.mem_filter.mp hwm).1
    exact ⟨hw w hwx, hep w hwx⟩
  · intro m hm
    rw [h2] at hm
    exact absurd hm (Nat.not_lt_zero m)

/-- At the second pass's end every held start is covered. -/
theorem heldBlocked_of_bInv (hB : Base x) (h : BInv x N N b) : HeldBlocked b.1.s := by
  intro t ht hrun _ i hH
  have hc : b.2 = b.1.s.agentWaiters.length := by have := h.count; omega
  obtain ⟨hi, htask, -, hg, hep, hv, -⟩ := hH
  have hNb : (b.1.s.tasks.map (·.id)).Nodup := by rw [h.ids]; exact hB.nodup
  obtain ⟨hlt, -, hid⟩ := C5Frames.taskIndex_found (valid_wait hv).2.1
  refine h.covered i (by rw [hc]; exact hi) hg hep hv ?_
  rw [getD_eq_of_id hNb hlt ht (hid.trans htask)]
  exact hrun

end Pass

end HeldBlockedProof

open HeldBlockedProof Release in
theorem agentAvailable_blocked (x : State) (at_ : Core.Time) (hI : Inv x) :
    HeldBlocked (agentAvailable x at_ x.generation none).1 := by
  rw [agentAvailable_iter x at_ hI.2.1.1]
  obtain ⟨e, he⟩ := moot_result x ({ s := x, effects := [], «at» := at_ }, 0) rfl rfl
  exact heldBlocked_of_bInv (base_of_inv hI)
    (bInv_iter (base_of_inv hI) (bInv_zero hI (_, 0) ⟨e, he⟩ rfl) _ (Nat.le_refl _))

/--
info: 'Workflow.Progress.agentAvailable_blocked' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms agentAvailable_blocked

end Progress
end Workflow
