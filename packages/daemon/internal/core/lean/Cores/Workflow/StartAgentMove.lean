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
no task that was not owed, and every held start of a task it keeps held (`WaitsAt` reads the task's state, wait,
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
  exact h f (he.symm ▸ List.mem_append_left _ hf)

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

/-- The tasks, the agents known, the architect, the running agents, the owed tasks, the agent queue and the generation
are the input's. -/
def Fixed (X Y : State) : Prop :=
  Y.tasks = X.tasks ∧ Y.runningAgentsKnown = X.runningAgentsKnown ∧ Y.ownArchitect = X.ownArchitect ∧
    Y.runningAgents = X.runningAgents ∧ Y.owed = X.owed ∧ Y.agentWaiters = X.agentWaiters ∧
    Y.generation = X.generation

theorem Fixed.refl (X : State) : Fixed X X := ⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl⟩

theorem Fixed.trans {X Y Z : State} (h1 : Fixed X Y) (h2 : Fixed Y Z) : Fixed X Z :=
  ⟨h2.1.trans h1.1, h2.2.1.trans h1.2.1, h2.2.2.1.trans h1.2.2.1, h2.2.2.2.1.trans h1.2.2.2.1,
    h2.2.2.2.2.1.trans h1.2.2.2.2.1, h2.2.2.2.2.2.1.trans h1.2.2.2.2.2.1, h2.2.2.2.2.2.2.trans h1.2.2.2.2.2.2⟩

theorem Fixed.keeps {X Y : State} (hf : Fixed X Y) (h : AgentInv X) : AgentInv Y :=
  calm_keeps (calm_of_tasks hf.1 hf.2.1 hf.2.2.1 hf.2.2.2.1 (fun o ho => by rw [hf.2.2.2.2.1] at ho; exact ho)
    (waits_of_eq hf.2.2.2.2.2.1 hf.2.2.2.2.2.2 hf.1 hf.2.2.1)) h

private theorem keep_find_filter {α : Type} (p keep : α → Bool) :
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
    (keepsLive : ∀ t ∈ s.tasks, LiveTask s t → Reserves s t →
      ∀ x : AgentOccupant, x.task = t.id → x.place = t.«at» → keep x = true) :
    AgentInv { s with runningAgents := s.runningAgents.filter keep } := by
  let s' := { s with runningAgents := s.runningAgents.filter keep }
  change AgentInv s'
  have hv : ∀ w, invalidAgentWait s' w = invalidAgentWait s w :=
    HandGroup.invalidAgentWait_congr rfl rfl rfl
  have hl : ∀ t, LiveTask s' t ↔ LiveTask s t := by
    intro t
    unfold LiveTask WaitsAt
    simp only [show s'.agentWaiters = s.agentWaiters from rfl, show s'.owed = s.owed from rfl, hv]
  have hli : ∀ id p, LiveId s' id p → LiveId s id p :=
    fun _ _ ⟨t, ht, hid, hat, hLive, hRes⟩ => ⟨t, ht, hid, hat, (hl t).1 hLive, hRes⟩
  refine ⟨⟨h.1.1, h.1.2.1.sublist List.filter_sublist, ?_⟩, ?_, h.2.2⟩
  · intro t ht hLive hRes
    have hOld := (hl t).1 hLive
    obtain ⟨a, ha, htask, hat, hc, ho⟩ := h.1.2.2 t ht hOld hRes
    have hkeep := keepsLive t ht hOld hRes
    refine ⟨a, List.mem_filter.2 ⟨ha, hkeep a htask hat⟩, htask, hat, hc, ?_⟩
    have hAgent : agentOf s' t = agentOf s t := by
      unfold agentOf startIdentity
      rw [show s'.runningAgentsKnown = s.runningAgentsKnown from rfl,
        claimOf_frame (show s'.ownArchitect = s.ownArchitect from rfl)]
      rw [show s'.runningAgents = s.runningAgents.filter keep from rfl, keep_find_filter _ keep _]
      intro x hx
      simp only [Bool.and_eq_true, beq_iff_eq] at hx
      exact hkeep x hx.1.1 hx.1.2
    rwa [hAgent]
  · intro a ha b hb hab hca hcb hla hlb
    exact h.2.1 a (List.mem_filter.1 ha).1 b (List.mem_filter.1 hb).1 hab hca hcb (hli _ _ hla) (hli _ _ hlb)

theorem fixed_emit (st : Stepping) (e : Effect) : Fixed st.s (emit st e).2.s := ⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl⟩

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
  exact ⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl⟩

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

theorem keeps_refuse (st : Stepping) (status : Int64) (code words : String) (h : AgentInv st.s) :
    AgentInv (refuse st status code words).1 :=
  (show Fixed st.s (refuse st status code words).1 from ⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl⟩).keeps h

theorem keeps_refuseSpent (st : Stepping) (r : Report) (code words : String) (h : AgentInv st.s) :
    AgentInv (refuseSpent st r code words).1 :=
  (show Fixed st.s (refuseSpent st r code words).1 from ⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl⟩).keeps h

/-- A change that keeps the tasks and every held start held, and owes more only tasks that wait for nothing and hold
no start in the agent queue at their place (each already a live start where it runs), is calm. -/
theorem calm_of_owe {X Y : State} (ht : Y.tasks = X.tasks) (hk : Y.runningAgentsKnown = X.runningAgentsKnown)
    (ha : Y.ownArchitect = X.ownArchitect) (hr : Y.runningAgents = X.runningAgents)
    (hw : ∀ u ∈ X.tasks, WaitsAt X u → WaitsAt Y u)
    (ho : ∀ o ∈ Y.owed, o ∈ X.owed ∨
      ∀ u ∈ X.tasks, u.id = o.task → u.«at» = o.place → u.wait = "" ∧ ¬ WaitsAt X u) : Calm X Y := by
  refine ⟨hk, ha, hr, by rw [ht], fun u hu hl _ => ⟨u, by rw [← ht]; exact hu, rfl, rfl, rfl, rfl, ?_⟩⟩
  obtain ⟨h1, h2, hTaken, h3⟩ := hl
  refine ⟨h1, h2, hTaken, ?_⟩
  rcases h3 with ⟨h3, h4⟩ | ⟨o, hoY, h4⟩
  · exact Or.inl ⟨h3, fun hX => h4 (hw u (by rw [← ht]; exact hu) hX)⟩
  · rcases ho o hoY with hoX | hfree
    · exact Or.inr ⟨o, hoX, h4⟩
    · exact Or.inl (hfree u (by rw [← ht]; exact hu) h4.1.symm h4.2.1.symm)

/-- `owe` of a task that waits for nothing and holds no start in the agent queue at its place keeps the invariant. -/
theorem keeps_owe_free {st : Stepping} {k : EffectKind} {o : Owe} (h : AgentInv st.s)
    (hw : ∀ u ∈ st.s.tasks, u.id = o.task → u.wait = "" ∧ ¬ WaitsAt st.s u) : AgentInv (owe st k o).s := by
  rw [owe_eq]
  refine calm_keeps (X := st.s) (calm_of_owe (by rfl) (by rfl) (by rfl) (by rfl) (waits_of_eq rfl rfl rfl rfl) ?_) h
  intro x hx
  simp only [List.mem_append, List.mem_singleton] at hx
  rcases hx with hx | rfl
  · exact Or.inl hx
  · exact Or.inr fun u hu hid _ => hw u hu hid

/-- The task `id` that `runsFreeAt` finds is the only one of its id; it waits for nothing and holds no valid start in
the agent queue at its place. -/
theorem runsFree_wait {s : State} {id : String} {place : Int64} (hd : (s.tasks.map (·.id)).Nodup)
    (h : runsFreeAt s id place = true) : ∀ u ∈ s.tasks, u.id = id → u.wait = "" ∧ ¬ WaitsAt s u := by
  intro u hu hut
  unfold runsFreeAt at h
  simp only [Bool.and_eq_true, beq_iff_eq] at h
  obtain ⟨⟨⟨⟨hf, -⟩, hw⟩, hat⟩, hq⟩ := h
  obtain ⟨hlt, -, hid⟩ := C5Frames.taskIndex_found hf
  have hu' := same_task hd hlt hu (hut.trans hid.symm)
  rw [← hu'] at hw hat
  refine ⟨hw, ?_⟩
  rintro ⟨w, hwm, h1, h2, h3⟩
  rw [Bool.not_eq_true', List.any_eq_false] at hq
  exact hq w hwm (by simp only [Bool.and_eq_true, beq_iff_eq]; exact ⟨⟨h1.trans hut, h2.trans hat⟩, h3⟩)

/-! ## Tasks alike -/

/-- `v` keeps `u`'s place and identity, and when it runs it keeps the fields that say whether its start is live. -/
def Alike (u v : Task) : Prop :=
  v.id = u.id ∧ v.line = u.line ∧ v.«at» = u.«at» ∧ v.ownersRetro = u.ownersRetro ∧
    (v.state = TaskRunning → v.state = u.state ∧ v.agentHeldByChildren = u.agentHeldByChildren ∧
      v.wait = u.wait ∧ (tookReport v v.«at» = false → tookReport u u.«at» = false))

theorem Alike.refl (u : Task) : Alike u u := ⟨rfl, rfl, rfl, rfl, fun _ => ⟨rfl, rfl, rfl, id⟩⟩

theorem Alike.trans {u v w : Task} (h1 : Alike u v) (h2 : Alike v w) : Alike u w := by
  obtain ⟨i1, l1, a1, o1, r1⟩ := h1
  obtain ⟨i2, l2, a2, o2, r2⟩ := h2
  refine ⟨i2.trans i1, l2.trans l1, a2.trans a1, o2.trans o1, fun hw => ?_⟩
  obtain ⟨s2, c2, w2, g2⟩ := r2 hw
  obtain ⟨s1, c1, w1, g1⟩ := r1 (by rw [← s2]; exact hw)
  exact ⟨s2.trans s1, c2.trans c1, w2.trans w1, g1 ∘ g2⟩

/-- `v` is `u` in every field the invariant reads. -/
def Like (u v : Task) : Prop :=
  v.id = u.id ∧ v.line = u.line ∧ v.«at» = u.«at» ∧ v.ownersRetro = u.ownersRetro ∧ v.state = u.state ∧
    v.agentHeldByChildren = u.agentHeldByChildren ∧ v.wait = u.wait ∧ v.groupTaken = u.groupTaken

theorem Like.alike {u v : Task} (h : Like u v) : Alike u v :=
  ⟨h.1, h.2.1, h.2.2.1, h.2.2.2.1, fun _ =>
    ⟨h.2.2.2.2.1, h.2.2.2.2.2.1, h.2.2.2.2.2.2.1, by
      simp only [tookReport, h.2.2.1, h.2.2.2.2.2.2.2, imp_self]⟩⟩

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

/-- `Calm`, but only for the tasks whose ids are none of `xs`. -/
structure CalmBut (X Y : State) (xs : List String) : Prop where
  known : Y.runningAgentsKnown = X.runningAgentsKnown
  arch : Y.ownArchitect = X.ownArchitect
  agents : Y.runningAgents = X.runningAgents
  ids : Y.tasks.map (·.id) = X.tasks.map (·.id)
  live : ∀ u ∈ Y.tasks, u.id ∉ xs → LiveTask Y u → Reserves Y u → ∃ u0 ∈ X.tasks, u0.id = u.id ∧
    u0.line = u.line ∧ u0.«at» = u.«at» ∧ u0.ownersRetro = u.ownersRetro ∧ LiveTask X u0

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
task of its id, its state, wait, place, line and owner's retro. -/
theorem invalidAgentWait_alike {a b : State} (hg : b.generation = a.generation) (ho : b.ownArchitect = a.ownArchitect)
    (hids : b.tasks.map (·.id) = a.tasks.map (·.id)) (w : AgentWaiter) {j : Nat}
    (hj : (taskIndex a.tasks w.task).1 = j)
    (hs : (b.tasks.getD j default).state = (a.tasks.getD j default).state)
    (hw : (b.tasks.getD j default).wait = (a.tasks.getD j default).wait)
    (hat : (b.tasks.getD j default).«at» = (a.tasks.getD j default).«at»)
    (hl : (b.tasks.getD j default).line = (a.tasks.getD j default).line)
    (hr : (b.tasks.getD j default).ownersRetro = (a.tasks.getD j default).ownersRetro) :
    invalidAgentWait b w = invalidAgentWait a w := by
  have hi : taskIndex b.tasks w.task = taskIndex a.tasks w.task := C5Frames.taskIndex_ids hids w.task
  unfold invalidAgentWait claimOf
  rw [hi, hg, ho]
  generalize taskIndex a.tasks w.task = p at hj ⊢
  obtain ⟨ti, ok⟩ := p
  dsimp only at hj ⊢
  subst hj
  generalize b.tasks.getD ti default = u at hs hw hat hl hr ⊢
  generalize a.tasks.getD ti default = u0 at hs hw hat hl hr ⊢
  have hm : ∀ p, memberStanding u p = memberStanding u0 p := fun p => by
    unfold memberStanding
    rw [hs, hw, grouped_congr hl hat, groupOf_congr hl hat]
  simp only [hm, hs, hw, hat, stepAt_congr hl, hr]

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
    exact g0 (hTaken ((grouped_congr l0 a0).trans hGroup))
  · rcases hl3 with ⟨hw, hnw⟩ | ⟨o, hoY, hot, hop, hor⟩
    · refine Or.inl ⟨by rw [← w0]; exact hw, ?_⟩
      rintro ⟨w, hwm, h1, h2, h3⟩
      apply hnw
      refine ⟨w, by rw [hq]; exact hwm, h1.trans i0.symm, h2.trans a0.symm, ?_⟩
      have hj : (taskIndex X.tasks w.task).1 = i := by
        rw [h1, C5Frames.taskIndex_nodup hd hiX]
      rw [invalidAgentWait_alike hg ha hids w hj (by rw [hY]; exact s0) (by rw [hY]; exact w0)
        (by rw [hY]; exact a0) (by rw [hY]; exact l0) (by rw [hY]; exact o0)]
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
    obtain ⟨ht, hr, hk, ha, ho, hq, hg⟩ := waitAttestation_state st ti h.1.1 hw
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
theorem mergeAttested_fixed (st : Stepping) (ti : Nat) :
    (mergeAttested st ti).2.s.runningAgentsKnown = st.s.runningAgentsKnown ∧
      (mergeAttested st ti).2.s.ownArchitect = st.s.ownArchitect ∧
      (mergeAttested st ti).2.s.runningAgents = st.s.runningAgents ∧
      (mergeAttested st ti).2.s.owed = st.s.owed ∧
      (mergeAttested st ti).2.s.agentWaiters = st.s.agentWaiters ∧
      (mergeAttested st ti).2.s.generation = st.s.generation := by
  have h : GateFrame st (mergeAttested st ti).2 := by
    rw [SettleAttest.mergeAttested_reads]
    dsimp only
    split
    · exact finishRounds_gate _ st
    · exact (finishRounds_gate _ st).trans (queueAttestationRead_gate _ _ _)
  obtain ⟨tasks, told, L, e⟩ := h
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
        obtain ⟨-, -, -, -, -, -, htw, -⟩ := hlike
        rcases hW.2 ti with hEq | ⟨-, hEq⟩ <;>
          (rw [hEq]; show ((st.s.tasks.set ti t).getD ti default).wait = _; rw [getD_set_self_proof hti]; exact htw)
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
      have hA : AlikeAt st.s.tasks (putTask st.s.tasks ti { t with wait := "" }) ti :=
        alikeAt_set _ _ (by exact hlike.1)
      exact ⟨calmBut_keeps_but' (calmBut_of_alikeAt (X := st.s) (by rfl) (by rfl) (by rfl) (fun _ ho => ho) (by rfl)
        (by rfl) hBut.2.2 hA) hBut,
        hA⟩
    · exact ⟨fun hf => absurd hf (by simp), fun _ => ⟨hBut, (AlikeAll.refl _).at ti⟩⟩

/-! ## A task ended or entered -/

/-- A task ended at index `ti`, its occupant forgotten, keeps the invariant. -/
theorem finish_keeps (B : Stepping) (ti : Nat) (T' : Task) (hti : ti < B.s.tasks.length)
    (hid : (B.s.tasks.getD ti default).id = T'.id) (hB : AgentInvBut B.s T'.id) (hrun : T'.state ≠ TaskRunning) :
    AgentInv { forgetRunningAgent B T'.id with s.tasks := putTask (forgetRunningAgent B T'.id).s.tasks ti T' }.s := by
  have hq := forget_runningAgents B T'.id hB.1.1
  obtain ⟨ra, hra⟩ := forgetRunningAgent_eq B T'.id
  rw [hra] at hq ⊢
  have hF : EntryFrame B.s
      { { B with s.runningAgents := ra } with s.tasks := putTask B.s.tasks ti T' }.s ti T'.id T' :=
    ⟨hB.2.2, hti, hid, rfl, rfl, rfl, rfl, fun _ _ => Iff.rfl, SameWaitsBut.of_eq rfl _,
      SameValidBut.set rfl rfl rfl hid⟩
  obtain ⟨h1, h2⟩ := entered_quiet hF (entryAgents_forgot hq) hB.1 hB.2.1 (fun hx => hrun hx.1.1)
  refine ⟨h1, h2, ?_⟩
  unfold C5Frames.DistinctTasks
  show ((B.s.tasks.set ti T').map (·.id)).Nodup
  rw [map_id_set hid]
  exact hB.2.2

/-- A move's entry of the task put at index `ti` keeps the invariant, from one that holds but for that task, under
the copy's id contract (`move_entry_keeps`'s `h0` and `hpos`). -/
theorem move_entry_inv (B : Stepping) (ti : Nat) (T' : Task) (hti : ti < B.s.tasks.length)
    (hid : (B.s.tasks.getD ti default).id = T'.id) (hB : AgentInvBut B.s T'.id) (mb : Bool) (c : Handoff)
    (reason : String) (ended : Notice) (h0 : 0 ≤ B.s.lastEffect.toInt)
    (hids : IdsPositive (enter { B with s.tasks := putTask B.s.tasks ti T' } T' mb c reason ended).effects) :
    AgentInv (enter { B with s.tasks := putTask B.s.tasks ti T' } T' mb c reason ended).s := by
  have hidx : (taskIndex B.s.tasks T'.id).1 = ti := by
    rw [← hid, C5Frames.taskIndex_nodup hB.2.2 hti]
  obtain ⟨h1, h2⟩ := move_entry_keeps hid hidx hti mb c reason ended hB.2.2 hB.1 hB.2.1 h0
    (fun e he => hids e (List.mem_of_mem_drop he))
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
    (reason : String) (ended : Notice) (h0 : 0 ≤ st.s.lastEffect.toInt) (g1 : ProgressEntry.Grows st B)
    (g2 : ProgressEntry.Grows (enter { B with s.tasks := putTask B.s.tasks ti T' } T' mb c reason ended) out)
    (hids : IdsPositive out.effects) :
    AgentInv (enter { B with s.tasks := putTask B.s.tasks ti T' } T' mb c reason ended).s := by
  have g1' : ProgressEntry.Grows B (enter { B with s.tasks := putTask B.s.tasks ti T' } T' mb c reason ended) :=
    (ProgressEntry.grows_putTask B ti T').trans (ProgressEntry.grows_enter _ _ _ _ _ _)
  have hE := idsPositive_of_grows g2 hids
  exact move_entry_inv B ti T' hti hid hB mb c reason ended (counter g1 h0 (idsPositive_of_grows g1' hE)) hE

end StartAgentMove

/-- A move on keeps the invariant: under a member's report it marks the group reported; else the pass recorded, the
task held at the merge's gate (its wait for the attestation keeps the invariant), ended, or entered at its next place.
-/
theorem moveOn_keeps_from (st : Stepping) (ti : Nat) (carried : Handoff) (ended : Notice) (worked : StepRecord)
    (hti : ti < st.s.tasks.length) (h : AgentInvBut st.s (st.s.tasks.getD ti default).id)
    (hUnchanged : st.group ≠ none ∨ (st.s.tasks.getD ti default).wait = WaitAttestation → AgentInv st.s)
    (h0 : 0 ≤ st.s.lastEffect.toInt)
    (hids : IdsPositive (moveOn st ti carried ended worked).effects) :
    AgentInv (moveOn st ti carried ended worked).s := by
  have hP := passAttested_keeps st ti hti h (fun hw => hUnchanged (Or.inr hw))
  have hG := ProgressEntry.grows_passAttested st ti
  revert hids
  unfold moveOn
  dsimp only [Id.run, pure, bind]
  split
  · rename_i g hg
    intro _
    exact hUnchanged (Or.inl (by rw [hg]; simp))
  generalize passAttested st ti = p at hP hG ⊢
  obtain ⟨held, st1⟩ := p
  cases held
  · obtain ⟨hB, hA⟩ := hP.2 rfl
    try dsimp only at hB hA hG
    simp only [Bool.false_eq_true, ↓reduceIte]
    have hl1 : ti < st1.s.tasks.length := by rw [hA.1]; exact hti
    have hid1 : (st1.s.tasks.getD ti default).id = (st.s.tasks.getD ti default).id := hA.2.1 ti
    rw [← hid1] at hB
    generalize hT : st1.s.tasks.getD ti default = T at hB ⊢
    have hB2 : AgentInvBut (mootOwed st1 (fun o => o.task == T.id && o.place == T.«at») Core.NoLongerWanted).s T.id :=
      calm_keeps_but' (StartAgentMove.mootOwed_calm _ _ _) hB
    have hMt := C5Reach.mootOwed_tasks st1 (fun o => o.task == T.id && o.place == T.«at») Core.NoLongerWanted
    have hG2 := hG.trans
      (ProgressEntry.grows_mootOwed st1 (fun o => o.task == T.id && o.place == T.«at») Core.NoLongerWanted)
    generalize mootOwed st1 (fun o => o.task == T.id && o.place == T.«at») Core.NoLongerWanted = st2 at hB2 hMt hG2 ⊢
    have hl2 : ti < st2.s.tasks.length := by rw [hMt]; exact hl1
    have hT2 : st2.s.tasks.getD ti default = T := by rw [hMt, hT]
    split
    · intro _
      exact keeps_emit _ ((fixed_tellEnded _ _).keeps
        (finish_keeps st2 ti { T with state := doneState st2.s T } hl2 (by rw [hT2]) hB2 (doneState_ne_running _ _)))
    · intro hids
      exact keeps_emit _ (entry_inv st st2 _ ti { T with «at» := T.«at» + 1 } hl2 (by rw [hT2]) hB2 false carried ""
        ended h0 hG2 (ProgressEntry.grows_emit _ _) hids)
  · simp only [↓reduceIte]
    split
    · intro _
      exact keeps_emit _ (hP.1 rfl)
    · intro _
      exact hP.1 rfl

theorem moveOn_keeps (st : Stepping) (ti : Nat) (carried : Handoff) (ended : Notice) (worked : StepRecord)
    (hti : ti < st.s.tasks.length) (h : AgentInv st.s) (h0 : 0 ≤ st.s.lastEffect.toInt)
    (hids : IdsPositive (moveOn st ti carried ended worked).effects) :
    AgentInv (moveOn st ti carried ended worked).s :=
  moveOn_keeps_from st ti carried ended worked hti (h.but _) (fun _ => h) h0 hids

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

/-- Marking a held start's failed input keeps every held start held: `invalidAgentWait` reads no `start.failed`. -/
theorem setAgentWaitFailure_waits (st : Stepping) (ep : Core.EffectID) (f : FailedInput) (u : Task)
    (h : WaitsAt st.s u) : WaitsAt (setAgentWaitFailure st ep f).s u := by
  rcases ProgressEntry.failure_spec st ep f with he | ⟨j, w, hj, -, he⟩
  · rw [he]
    exact h
  rw [he]
  obtain ⟨y, hy, h1, h2, h3⟩ := h
  obtain ⟨hjl, hjw⟩ := List.getElem?_eq_some_iff.mp hj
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

/-- The return's search for the start it owed (`markAgentWait`) keeps every held start held. -/
theorem markAgentWait_waits (q : Stepping) (from_ : Nat) (id : String) {place : Int64} (why : FailedInput) (u : Task)
    (h : WaitsAt q.s u) : WaitsAt (markAgentWait q from_ id place why).s u := by
  unfold markAgentWait
  refine forIn_invariant _ _ _ (fun r : Stepping => WaitsAt r.s u) h ?_
  intro e r hr
  simp only [markStep]
  split
  · split
    · exact setAgentWaitFailure_waits _ _ _ u hr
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
      rw [hfa] at hids hstep ⊢
      exact hstep hids
    | yield b' =>
      rw [hfa] at hids hstep hgr ⊢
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
    (hlt : (taskIndex st.s.tasks id).1 < st.s.tasks.length) (h : AgentInv st.s) (h0 : 0 ≤ st.s.lastEffect.toInt)
    (hids : IdsPositive (returnInput st id place why carried).effects) :
    AgentInv (returnInput st id place why carried).s := by
  have g1 := ProgressEntry.grows_leftFrom st (st.s.tasks.getD (taskIndex st.s.tasks id).1 default) place
  revert hids
  rw [returnInput_unfold]
  dsimp only
  have hq := calm_keeps (StartAgentMove.leftFrom_calm st (st.s.tasks.getD (taskIndex st.s.tasks id).1 default) place) h
  have hqt := C5Reach.leftFrom_tasks st (st.s.tasks.getD (taskIndex st.s.tasks id).1 default) place
  generalize leftFrom st (st.s.tasks.getD (taskIndex st.s.tasks id).1 default) place = q at hq hqt g1 ⊢
  intro hids
  have hlt' : (taskIndex q.s.tasks id).1 < q.s.tasks.length := by rw [hqt]; exact hlt
  have g2 : ProgressEntry.Grows (returnEntered q id place carried)
      (markAgentWait { returnEntered q id place carried with
        effects := oweFailedFrom (returnEntered q id place carried).effects q.effects.length id place why }
        q.effects.length id place why) :=
    (ProgressEntry.fr_oweFailed _ _ _ _).2.trans (ProgressEntry.grows_markAgentWait _ _ _ _)
  have hEk : AgentInv (returnEntered q id place carried).s :=
    entry_inv st q _ _ (returnedTask q id place) hlt' (by rfl) (hq.but _) true carried "" default h0 g1 g2 hids
  have hW := markAgentWait_waits { returnEntered q id place carried with
    effects := oweFailedFrom (returnEntered q id place carried).effects q.effects.length id place why }
    q.effects.length id (place := place) why
  obtain ⟨ws, hws⟩ := markAgentWait_eq { returnEntered q id place carried with
    effects := oweFailedFrom (returnEntered q id place carried).effects q.effects.length id place why }
    q.effects.length id (place := place) why
  rw [hws] at hW ⊢
  exact calm_keeps (X := (returnEntered q id place carried).s)
    (calm_of_tasks rfl rfl rfl rfl (fun _ ho => ho) (fun u _ hu => hW u hu)) hEk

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
    exact returnInput_keeps _ _ _ _ _ (index_lt_of_kept hc) h h0 hids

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
      exact returnInput_keeps _ _ _ _ _ (index_lt_of_kept hc) hq hq0 hqid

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
    exact absurd hreturned (by decide)
  simp only [not_or, Bool.not_eq_false, Bool.not_eq_true] at hg
  obtain ⟨ha, himp, hin⟩ := hg
  by_cases hf : failedFor st ti = []
  · rw [hA.2.2 ha himp hin hf] at hreturned
    exact absurd hreturned (by decide)
  rw [returnAttested_input_trace st ti carried ha himp hin hf, returnInputTrace_loop] at hids ⊢
  have hWg : ProgressEntry.Grows st
      (failedTells (waitAttestation st ti) (st.s.tasks.getD ti default) (toldFor st ti)) := by
    unfold failedTells
    exact forIn_invariant _ _ _ (fun r : Stepping => ProgressEntry.Grows st r) (ProgressEntry.grows_waitAttestation st ti)
      fun _ r hr => hr.trans (ProgressEntry.fr_tellInputHead _ _ _ _ _).2
  have hW : AgentInv (failedTells (waitAttestation st ti) (st.s.tasks.getD ti default) (toldFor st ti)).s := by
    unfold failedTells
    have hWaited : AgentInv (waitAttestation st ti).s := by
      by_cases hqw : (st.s.tasks.getD ti default).wait = WaitAttestation
      · exact waitAttestation_keeps st ti hti (hWait hqw)
      · exact newWaitAttestation_keeps st ti hti h (by simpa using hqw)
    refine C5Reach.forIn_keep (fun q : Stepping => AgentInv q.s) hWaited ?_
    intro _ _ q hq
    exact (fixed_tellInputHead _ _ _ _ _).keeps hq
  have hfg := fun (id : String) (q : Stepping) =>
    grows_returnInputStep q (st.s.tasks.getD ti default) (rowAt st.s.rows (st.s.tasks.getD ti default).id
      (st.s.tasks.getD ti default).«at» (stepAt (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»).1.role)
      carried id
  refine StartAgentMove.loop_keeps _ hfg (fun id q hq hq0 hqid => returnInputStep_keeps q _ _ carried id hq hq0 hqid)
    _ _ hW (StartAgentMove.counter hWg h0 (StartAgentMove.idsPositive_of_grows (StartAgentMove.loop_grows _ hfg _ _)
      hids)) hids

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
      refine keeps_emit _ (entry_inv _ _ _ ti _ ?_ ?_ ?_ true carried reason ended h0
        (ProgressEntry.grows_leftFrom _ _ _) (ProgressEntry.grows_emit _ _) hids)
      · rw [C5Reach.leftFrom_tasks]; exact hti
      · rw [C5Reach.leftFrom_tasks]
        try rfl
      · exact calm_keeps_but' (leftFrom_calm _ _ _) h
  · simp only [↓reduceIte]
    split
    · intro hids
      exact keeps_emit _ (hR rfl (idsPositive_of_grows (ProgressEntry.grows_emit _ _) hids))
    · intro hids
      exact hR rfl hids

theorem returnWork_keeps (st : Stepping) (ti : Nat) (returnTo : Int64) (carried : Handoff) (reason : String)
    (ended : Notice) (worked : StepRecord) (hti : ti < st.s.tasks.length) (h : AgentInv st.s)
    (h0 : 0 ≤ st.s.lastEffect.toInt) (hids : IdsPositive (returnWork st ti returnTo carried reason ended worked).effects) :
    AgentInv (returnWork st ti returnTo carried reason ended worked).s :=
  returnWork_keeps_from st ti returnTo carried reason ended worked hti (h.but _) (fun _ => h) h0 hids

/-- A merge's end of a hold keeps the invariant: the task entered again at its place (`endHold`). -/
theorem endHold_keeps (st : Stepping) (ti : Nat) (reason : String) (worked : StepRecord)
    (hti : ti < st.s.tasks.length) (hgroup : st.group = none) (h : AgentInv st.s) (h0 : 0 ≤ st.s.lastEffect.toInt)
    (hids : IdsPositive (endHold st ti reason worked).effects) : AgentInv (endHold st ti reason worked).s := by
  revert hids
  unfold endHold
  dsimp only [Id.run, pure, bind]
  simp only [hgroup, Option.isSome_none, Bool.false_eq_true, ↓reduceIte]
  intro hids
  exact keeps_emit _ (entry_inv st st _ ti _ hti (by rfl) (h.but _) true default reason default h0
    (ProgressEntry.Grows.refl _) (ProgressEntry.grows_emit _ _) hids)

/-- A write of a task's passed head and of the loader's fact keeps the invariant: the task stays alike. -/
theorem keeps_passedHead (M : Stepping) (ti : Nat) (head : String) (flag : Bool) (h : AgentInv M.s) :
    AgentInv { M.s with
      tasks := putTask M.s.tasks ti
        { M.s.tasks.getD ti default with passedHead := head, passedHeadOnMain := flag } } := by
  refine keeps_alikeAll (X := M.s)
    (Y := { M.s with
      tasks := putTask M.s.tasks ti
        { M.s.tasks.getD ti default with passedHead := head, passedHeadOnMain := flag } })
    rfl rfl rfl (fun _ ho => ho) rfl rfl ?_ h
  exact alikeAll_set M.s.tasks ti
    (x := { M.s.tasks.getD ti default with passedHead := head, passedHeadOnMain := flag })
    ⟨rfl, rfl, rfl, rfl, fun _ => ⟨rfl, rfl, rfl, id⟩⟩

/-- The end of a hold as work on main keeps the invariant: a move on, then the moved task's passed head written
(`applyOnMain`). -/
theorem applyOnMain_keeps (st : Stepping) (at' : Core.Time) (ti : Nat) (carried : Handoff) (ended : Notice)
    (worked : StepRecord) (head : String) (hti : ti < st.s.tasks.length) (h : AgentInv st.s)
    (h0 : 0 ≤ st.s.lastEffect.toInt) (hids : IdsPositive (applyOnMain st at' ti carried ended worked head).effects) :
    AgentInv (applyOnMain st at' ti carried ended worked head).s :=
  keeps_passedHead _ ti head _ (moveOn_keeps { st with s.movedAt := at' } ti carried ended worked hti h h0 hids)

/-! ## The review round -/

theorem fixed_evidence {st p : Stepping} (h : EvidenceOnly st p) : Fixed st.s p.s := by
  rw [h.2]
  exact ⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl⟩

theorem fixed_tellStuckMergeState (st : Stepping) (t : Task) (row : Row) (rd : Round) :
    Fixed st.s (tellStuckMergeState st t row rd).s := by
  unfold tellStuckMergeState
  dsimp only [Id.run, pure, bind]
  repeat' split
  all_goals exact ⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl⟩

theorem fixed_tellRejection (st : Stepping) (t : Task) (row : Row) (other : Nat) :
    Fixed st.s (tellRejection st t row other).s := by
  obtain ⟨⟨told, last, hs⟩, -, -⟩ := tellRejection_shape st t row other
  rw [hs]
  exact ⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl⟩

set_option backward.split false in
set_option maxHeartbeats 4000000 in
/-- The review round keeps the invariant: a rejection returns the work, an approval moves on, and the rest writes
only rows, decisions of linked pull requests and effects. -/
theorem settleRound_keeps (st : Stepping) (ti : Nat) (row : Row) (before : Round) (at' : Core.Time)
    (carried : Handoff) (ended : Notice) (worked : StepRecord) (hti : ti < st.s.tasks.length) (h : AgentInv st.s)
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
  unfold settleRound stuckRound
  dsimp only [Id.run, pure, bind]
  repeat' split
  all_goals intro hids
  all_goals first
    | exact returnWork_keeps _ _ _ _ _ _ _ hrejL hrejK hrej0 hids
    | exact moveOn_keeps _ _ _ _ _ happL happK happ0 hids
    | exact hO _ _ (hrej.trans (fixed_tellRejection _ _ _ _))
    | exact hO _ _ happ
    | exact hO _ _ (fixed_tellStuckMergeState _ _ _ _)
    | exact hO _ _ (by exact ⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl⟩)
    | exact h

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
  | moveOn c n w hp => exact (grows_pre hp).trans (ProgressEntry.grows_moveOn _ _ c n w)
  | returnWork c reason n w hp => exact (grows_pre hp).trans (ProgressEntry.grows_returnWork _ _ _ c reason n w)
  | settleRound row before at' c n w hp => exact (grows_pre hp).trans (grows_settleRound _ _ row before at' c n w)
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

end Workflow
