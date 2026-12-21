import Cores.Workflow.Fact
import Cores.Workflow.StartAgentExclusive

/-!
# At most one live start per agent, beyond the hand-off

`StartAgentExclusive.lean` proves that a hand-off keeps the loader's contract (`RunningSnapshot`) and the occupants of
live starts apart (`OccupantsApart`). This module carries the same two properties through the other places a step
adds an occupant, and through the events that add none:

- `entered_keeps`: the shape every entry leaves, whatever event makes it. The entering task is put at its index, its
  first occupant is forgotten, and it is either no live start (it holds, waits, accepts or merges) or a live start
  whose new occupant is apart from every other occupant (the busy read found its agent free).
- `move_entry_keeps`: a move's entry (`enter`, from the `Entry` spec `enters` proves of it).
- the release of a held start at a freed agent (`agentAvailable`), and the events that add no occupant.

The whole-step statement is not made here: a late report behind its role's entry, at a task that waits for its
agent, makes the copy owe a second start of a busy agent (`StaleEntry.stale_entry_double_start`). LEGION decides how
`report`'s stale-entry branch changes; the statement waits for that decision.
-/

namespace Workflow

open AwaitAgentRepeat StartAgent
open Progress (IdsPositive)

set_option linter.unusedSimpArgs false

/-! ## The words, with the tasks a step has not yet decided -/

/-- The core owes `t` a start at its place and role. -/
def OwedAt (s : State) (t : Task) : Prop :=
  ∃ o ∈ s.owed, o.task = t.id ∧ o.place = t.«at» ∧ o.role = (stepAt t t.«at»).1.role

theorem liveTask_iff (s : State) (t : Task) :
    LiveTask s t ↔ t.state = TaskRunning ∧ t.agentHeldByChildren = false ∧
      (grouped t = true → tookReport t t.«at» = false) ∧
      ((t.wait = "" ∧ ¬ WaitsAt s t) ∨ OwedAt s t) := Iff.rfl

/-- The loader's contract, but for the tasks of `xs`: a step entering a task has ended its old start and not yet
recorded its new one. -/
def SnapshotBut (s : State) (xs : List String) : Prop :=
  s.runningAgentsKnown = true ∧ s.runningAgents.Pairwise OccBefore ∧
    ∀ t ∈ s.tasks, t.id ∉ xs → LiveTask s t → Reserves s t →
      ∃ a ∈ s.runningAgents, a.task = t.id ∧ a.place = t.«at» ∧ a.childrenHeld = false ∧ Occupies a (agentOf s t)

/-- The occupants of live starts apart, but for pairs with a task of `xs`. -/
def ApartBut (s : State) (xs : List String) : Prop :=
  ∀ a ∈ s.runningAgents, ∀ b ∈ s.runningAgents, a.task ≠ b.task → a.task ∉ xs → b.task ∉ xs →
    a.childrenHeld = false → b.childrenHeld = false → LiveId s a.task a.place → LiveId s b.task b.place →
      agentsMatch ⟨a.agent, a.claimAgent⟩ ⟨b.agent, b.claimAgent⟩ = false

theorem snapshotBut_of {s : State} (h : RunningSnapshot s) (xs : List String) : SnapshotBut s xs :=
  ⟨h.1, h.2.1, fun t ht _ hl hr => h.2.2 t ht hl hr⟩

theorem apartBut_of' {s : State} (h : OccupantsApart s) (xs : List String) : ApartBut s xs :=
  fun a ha b hb hab _ _ hac hbc hla hlb => h a ha b hb hab hac hbc hla hlb

theorem snapshot_of_nil {s : State} (h : SnapshotBut s []) : RunningSnapshot s :=
  ⟨h.1, h.2.1, fun t ht hl hr => h.2.2 t ht (by simp) hl hr⟩

theorem apart_of_nil {s : State} (h : ApartBut s []) : OccupantsApart s :=
  fun a ha b hb hab hac hbc hla hlb => h a ha b hb hab (by simp) (by simp) hac hbc hla hlb

namespace StartAgentStep

/-! ## The shape every entry leaves -/

/-- What an entry of the task of id `x`, put as `X` at index `i`, leaves of everything but its own occupants: the
other tasks, their owed starts and held starts, the agents known and the architect are the input's, and the running
agents are the input's with `x`'s occupants forgotten, then perhaps some of `x` put in. -/
structure EntryFrame (B S : State) (i : Nat) (x : String) (X : Task) : Prop where
  distinct : C5Frames.DistinctTasks B
  index : i < B.tasks.length
  indexId : (B.tasks.getD i default).id = x
  putId : X.id = x
  tasks : S.tasks = B.tasks.set i X
  known : S.runningAgentsKnown = B.runningAgentsKnown
  arch : S.ownArchitect = B.ownArchitect
  owed : ∀ u : Task, u.id ≠ x → (OwedAt S u ↔ OwedAt B u)
  waits : SameWaitsBut B S x
  valid : SameValidBut B S x

theorem EntryFrame.other {B S : State} {i : Nat} {x : String} {X : Task} (F : EntryFrame B S i x X) {u : Task}
    (hu : u ∈ S.tasks) (hux : u.id ≠ x) : u ∈ B.tasks := by
  rw [F.tasks] at hu
  rcases set_cases F.distinct F.index hu with rfl | ⟨hu', -⟩
  · exact absurd F.putId hux
  · exact hu'

theorem EntryFrame.same {B S : State} {i : Nat} {x : String} {X : Task} (F : EntryFrame B S i x X) {u : Task}
    (hu : u ∈ S.tasks) (hux : u.id = x) : u = X := by
  rw [F.tasks] at hu
  rcases set_cases F.distinct F.index hu with rfl | ⟨-, hne⟩
  · rfl
  · exact absurd (hux.trans F.indexId.symm) hne

theorem EntryFrame.live {B S : State} {i : Nat} {x : String} {X : Task} (F : EntryFrame B S i x X) {u : Task}
    (hux : u.id ≠ x) : LiveTask S u ↔ LiveTask B u := by
  rw [liveTask_iff, liveTask_iff, F.owed u hux, waitsAt_iff F.waits F.valid hux]

theorem EntryFrame.reserves {B S : State} {i : Nat} {x : String} {X : Task} (F : EntryFrame B S i x X) (u : Task) :
    Reserves S u ↔ Reserves B u := by
  unfold Reserves
  rw [claimOf_frame F.arch]

/-- The occupants an entry leaves of the task `x`'s running agents `L`: every other task's occupants as they were, in
the copy's order where `L` was, and found as they were by a test that holds of no occupant of `x`. `x`'s occupants
are forgotten, then any of `x`'s put in: the task's own at its place, and each member's of a group at its own. -/
def EntryAgents (L R : List AgentOccupant) (x : String) : Prop :=
  (∀ a ∈ R, a.task ≠ x → a ∈ L) ∧ (∀ a ∈ L, a.task ≠ x → a ∈ R) ∧
    (L.Pairwise OccBefore → R.Pairwise OccBefore) ∧
    ∀ p : AgentOccupant → Bool, (∀ y, y.task = x → p y = false) → R.find? p = L.find? p

/-- An entry forgets its task's occupants. -/
theorem EntryAgents.forget (L : List AgentOccupant) (x : String) : EntryAgents L (forgotten L x) x :=
  ⟨fun _ ha _ => mem_forgotten ha, fun _ ha hax => mem_forgotten_of_ne ha hax,
    fun hl => hl.sublist (forgotten_sublist _ _), fun _ hp => find?_forgotten hp⟩

/-- Then it may put in occupants of its task. -/
theorem EntryAgents.put {L R : List AgentOccupant} {x : String} (h : EntryAgents L R x) {v : AgentOccupant}
    (hv : v.task = x) : EntryAgents L (Workflow.put R v byTaskPlace) x := by
  obtain ⟨h1, h2, h3, h4⟩ := h
  refine ⟨fun a ha hax => ?_, fun a ha hax => mem_put_of_task_ne (h2 a ha hax) (by rw [hv]; exact hax),
    fun hl => put_pairwise_occ (h3 hl) v, fun p hp => ?_⟩
  · rcases mem_put ha with h | rfl
    · exact h1 a h hax
    · exact absurd hv hax
  · rw [find?_put (hp v hv) (fun y hy _ => hp y (hy.trans hv)), h4 p hp]

theorem EntryAgents.find? {L R : List AgentOccupant} {x : String} (h : EntryAgents L R x)
    {p : AgentOccupant → Bool} (hp : ∀ y, y.task = x → p y = false) : R.find? p = L.find? p := h.2.2.2 p hp

theorem EntryAgents.mem {L R : List AgentOccupant} {x : String} (h : EntryAgents L R x) {a : AgentOccupant}
    (ha : a ∈ R) (hax : a.task ≠ x) : a ∈ L := h.1 a ha hax

theorem EntryAgents.keep {L R : List AgentOccupant} {x : String} (h : EntryAgents L R x) {a : AgentOccupant}
    (ha : a ∈ L) (hax : a.task ≠ x) : a ∈ R := h.2.1 a ha hax

theorem EntryAgents.sorted {L R : List AgentOccupant} {x : String} (h : EntryAgents L R x)
    (hl : L.Pairwise OccBefore) : R.Pairwise OccBefore := h.2.2.1 hl

theorem EntryAgents.trans {L R S : List AgentOccupant} {x : String}
    (h1 : EntryAgents L R x) (h2 : EntryAgents R S x) : EntryAgents L S x :=
  ⟨fun _ ha hx => h1.mem (h2.mem ha hx) hx, fun _ ha hx => h2.keep (h1.keep ha hx) hx,
    fun ho => h2.sorted (h1.sorted ho), fun _ hp => (h2.find? hp).trans (h1.find? hp)⟩

theorem EntryAgents.of_memberOccupants {L R : List AgentOccupant} {x : String} {P : Int64 → Prop}
    (h : HandGroup.OnlyMemberOccupants L R x P) : EntryAgents L R x :=
  ⟨fun a ha hx => (h.mem_iff a fun hxp => hx hxp.1).1 ha,
    fun a ha hx => (h.mem_iff a fun hxp => hx hxp.1).2 ha,
    h.pairwise, fun _ hp => h.find?_eq fun a hax _ => hp a hax⟩

theorem EntryFrame.agent {B S : State} {i : Nat} {x : String} {X : Task} (F : EntryFrame B S i x X)
    (hR : EntryAgents B.runningAgents S.runningAgents x) {u : Task} (hux : u.id ≠ x) : agentOf S u = agentOf B u := by
  unfold agentOf startIdentity
  rw [claimOf_frame F.arch, F.known, hR.find? (fun y hy => by
    have h0 : (y.task == u.id) = false := by rw [hy]; simpa using Ne.symm hux
    simp only [h0, Bool.false_and])]

theorem EntryFrame.liveId {B S : State} {i : Nat} {x : String} {X : Task} (F : EntryFrame B S i x X) {z : String}
    {p : Int64} (hz : z ≠ x) (h : LiveId S z p) : LiveId B z p := by
  obtain ⟨u, hu, huz, hup, hlu, hru⟩ := h
  have hux : u.id ≠ x := huz ▸ hz
  exact ⟨u, F.other hu hux, huz, hup, (F.live hux).1 hlu, (F.reserves u).1 hru⟩

/-- An entry that leaves its task no live start keeps the contract and the occupants apart. -/
theorem entered_quiet {B S : State} {i : Nat} {x : String} {X : Task} (F : EntryFrame B S i x X)
    (hR : EntryAgents B.runningAgents S.runningAgents x) (hsnap : SnapshotBut B [x]) (hap : ApartBut B [x])
    (hX : ¬ (LiveTask S X ∧ Reserves S X)) : RunningSnapshot S ∧ OccupantsApart S := by
  obtain ⟨hk, hsorted, hcov⟩ := hsnap
  have hnotx : ∀ z p, LiveId S z p → z ≠ x := by
    rintro z p ⟨u, hu, huz, -, hlu, hru⟩ hzx
    exact hX (F.same hu (huz.trans hzx) ▸ ⟨hlu, hru⟩)
  refine ⟨⟨by rw [F.known]; exact hk, hR.sorted hsorted, ?_⟩, ?_⟩
  · intro u hu hlu hru
    have hux : u.id ≠ x := fun h => hnotx _ _ ⟨u, hu, rfl, rfl, hlu, hru⟩ h
    obtain ⟨a, ha, hat, hap, hac, hao⟩ :=
      hcov u (F.other hu hux) (by simpa using hux) ((F.live hux).1 hlu) ((F.reserves u).1 hru)
    exact ⟨a, hR.keep ha (by rw [hat]; exact hux), hat, hap, hac, by rw [F.agent hR hux]; exact hao⟩
  · intro a ha b hb hab hac hbc hla hlb
    have hax := hnotx _ _ hla
    have hbx := hnotx _ _ hlb
    exact hap a (hR.mem ha hax) b (hR.mem hb hbx) hab (by simpa using hax) (by simpa using hbx) hac hbc
      (F.liveId hax hla) (F.liveId hbx hlb)

/-- An entry that starts its task keeps the contract and the occupants apart, where the occupant it puts in at the
task's place holds the agent the start runs as and shares it with no other task's occupant not held by its children.
The members of a group the entry also puts in, each at its own place, are no live start of the task. -/
theorem entered_started {B S : State} {i : Nat} {x : String} {X : Task} (F : EntryFrame B S i x X) {v : AgentOccupant}
    (hv : v.task = x) (hvp : v.place = X.«at») (hE : EntryAgents B.runningAgents S.runningAgents x)
    (hvmem : v ∈ S.runningAgents) (hvc : v.childrenHeld = false) (hvo : Occupies v (agentOf S X))
    (hfree : ∀ b ∈ B.runningAgents, b.task ≠ x → b.childrenHeld = false →
      agentsMatch ⟨v.agent, v.claimAgent⟩ ⟨b.agent, b.claimAgent⟩ = false)
    (hsnap : SnapshotBut B [x]) (hap : ApartBut B [x]) : RunningSnapshot S ∧ OccupantsApart S := by
  obtain ⟨hk, hsorted, hcov⟩ := hsnap
  have hsorted' := hE.sorted hsorted
  have honly : ∀ y ∈ S.runningAgents, y.task = x → y.place = X.«at» → y = v :=
    fun y hy hyx hyp => unique_of_pairwise hsorted' hy hvmem (hyx.trans hv.symm) (hyp.trans hvp.symm)
  -- an occupant of `x` that is a live start stands at `X`'s place
  have hatPlace : ∀ z p, z = x → LiveId S z p → p = X.«at» := by
    rintro z p hzx ⟨u, hu, huz, hup, -, -⟩
    rw [← hup, F.same hu (huz.trans hzx)]
  refine ⟨⟨by rw [F.known]; exact hk, hsorted', ?_⟩, ?_⟩
  · intro u hu hlu hru
    by_cases hux : u.id = x
    · rw [F.same hu hux]
      exact ⟨v, hvmem, hv.trans F.putId.symm, hvp, hvc, hvo⟩
    · obtain ⟨a, ha, hat, hap, hac, hao⟩ :=
        hcov u (F.other hu hux) (by simpa using hux) ((F.live hux).1 hlu) ((F.reserves u).1 hru)
      exact ⟨a, hE.keep ha (by rw [hat]; exact hux), hat, hap, hac, by rw [F.agent hE hux]; exact hao⟩
  · intro a ha b hb hab hac hbc hla hlb
    by_cases hax : a.task = x
    · rw [honly a ha hax (hatPlace _ _ hax hla)]
      have hbx : b.task ≠ x := fun h => hab (hax.trans h.symm)
      exact hfree b (hE.mem hb hbx) hbx hbc
    · by_cases hbx : b.task = x
      · rw [honly b hb hbx (hatPlace _ _ hbx hlb), agentsMatch_comm]
        exact hfree a (hE.mem ha hax) hax hac
      · exact hap a (hE.mem ha hax) b (hE.mem hb hbx) hab (by simpa using hax) (by simpa using hbx) hac hbc
          (F.liveId hax hla) (F.liveId hbx hlb)

/-! ## The invariant, and the changes that keep it without starting anything -/

end StartAgentStep

/-- What every state the step leaves holds: the loader's contract, the occupants of live starts apart, and tasks of
distinct ids. -/
def AgentInv (s : State) : Prop := RunningSnapshot s ∧ OccupantsApart s ∧ C5Frames.DistinctTasks s

/-- The invariant but for the task of id `x`, whose old start a step has ended and whose new one it has not yet
decided. -/
def AgentInvBut (s : State) (x : String) : Prop :=
  SnapshotBut s [x] ∧ ApartBut s [x] ∧ C5Frames.DistinctTasks s

theorem AgentInv.but {s : State} (h : AgentInv s) (x : String) : AgentInvBut s x :=
  ⟨snapshotBut_of h.1 _, apartBut_of' h.2.1 _, h.2.2⟩

theorem AgentInv.one {s : State} (h : AgentInv s) : OneLiveStartPerAgent s := oneLiveStart_of h.1 h.2.1

namespace StartAgentStep

/-- A change that adds no occupant and starts nothing: the agents known, the architect and the running agents are the
input's, the tasks keep their ids, and every task that is a live start reserving an agent after it was one before,
with the line, place and owner's retro its agent is read from. -/
structure Calm (X Y : State) : Prop where
  known : Y.runningAgentsKnown = X.runningAgentsKnown
  arch : Y.ownArchitect = X.ownArchitect
  agents : Y.runningAgents = X.runningAgents
  ids : Y.tasks.map (·.id) = X.tasks.map (·.id)
  live : ∀ u ∈ Y.tasks, LiveTask Y u → Reserves Y u → ∃ u0 ∈ X.tasks, u0.id = u.id ∧ u0.line = u.line ∧
    u0.«at» = u.«at» ∧ u0.ownersRetro = u.ownersRetro ∧ LiveTask X u0

theorem Calm.refl (X : State) : Calm X X :=
  ⟨rfl, rfl, rfl, rfl, fun u hu hl _ => ⟨u, hu, rfl, rfl, rfl, rfl, hl⟩⟩

/-- The facts a task carries to its earlier self under a calm change. -/
theorem Calm.reserves {X Y : State} (h : Calm X Y) {u u0 : Task} (i0 : u0.id = u.id) (l0 : u0.line = u.line)
    (a0 : u0.«at» = u.«at») (o0 : u0.ownersRetro = u.ownersRetro) : Reserves Y u ↔ Reserves X u0 := by
  have hs : stepAt u0 u0.«at» = stepAt u u.«at» := by unfold stepAt; rw [l0, a0]
  have hc : claimOf X u0 u0.«at» = claimOf Y u u.«at» := by unfold claimOf; rw [hs, o0, h.arch]
  unfold Reserves
  rw [hs, hc, i0]

theorem Calm.trans {X Y Z : State} (h1 : Calm X Y) (h2 : Calm Y Z) : Calm X Z := by
  refine ⟨h2.known.trans h1.known, h2.arch.trans h1.arch, h2.agents.trans h1.agents, h2.ids.trans h1.ids, ?_⟩
  intro u hu hl hr
  obtain ⟨u1, hu1, i1, l1, a1, o1, hl1⟩ := h2.live u hu hl hr
  obtain ⟨u0, hu0, i0, l0, a0, o0, hl0⟩ := h1.live u1 hu1 hl1 ((h2.reserves i1 l1 a1 o1).1 hr)
  exact ⟨u0, hu0, i0.trans i1, l0.trans l1, a0.trans a1, o0.trans o1, hl0⟩

theorem Calm.agent {X Y : State} (h : Calm X Y) {u u0 : Task} (i0 : u0.id = u.id) (l0 : u0.line = u.line)
    (a0 : u0.«at» = u.«at») (o0 : u0.ownersRetro = u.ownersRetro) : agentOf Y u = agentOf X u0 := by
  have hs : stepAt u0 u0.«at» = stepAt u u.«at» := by unfold stepAt; rw [l0, a0]
  have hc : claimOf X u0 u0.«at» = claimOf Y u u.«at» := by unfold claimOf; rw [hs, o0, h.arch]
  unfold agentOf startIdentity
  rw [← hs, ← hc, h.known, h.agents, i0, a0]

/-- A calm change keeps the invariant, but for the tasks of `xs` where the input left them out. -/
theorem calm_keeps_but {X Y : State} {xs : List String} (hc : Calm X Y) (hsnap : SnapshotBut X xs)
    (hap : ApartBut X xs) (hd : C5Frames.DistinctTasks X) :
    SnapshotBut Y xs ∧ ApartBut Y xs ∧ C5Frames.DistinctTasks Y := by
  obtain ⟨hk, hsorted, hcov⟩ := hsnap
  refine ⟨⟨by rw [hc.known]; exact hk, by rw [hc.agents]; exact hsorted, ?_⟩, ?_, ?_⟩
  · intro u hu hux hl hr
    obtain ⟨u0, hu0, i0, l0, a0, o0, hl0⟩ := hc.live u hu hl hr
    obtain ⟨a, ha, hat, hap, hac, hao⟩ :=
      hcov u0 hu0 (by rw [i0]; exact hux) hl0 ((hc.reserves i0 l0 a0 o0).1 hr)
    exact ⟨a, by rw [hc.agents]; exact ha, hat.trans i0, hap.trans a0, hac, by rw [hc.agent i0 l0 a0 o0]; exact hao⟩
  · intro a ha b hb hab hax hbx hac hbc hla hlb
    have back : ∀ z p, LiveId Y z p → LiveId X z p := by
      rintro z p ⟨u, hu, huz, hup, hl, hr⟩
      obtain ⟨u0, hu0, i0, l0, a0, o0, hl0⟩ := hc.live u hu hl hr
      exact ⟨u0, hu0, i0.trans huz, a0.trans hup, hl0, (hc.reserves i0 l0 a0 o0).1 hr⟩
    rw [hc.agents] at ha hb
    exact hap a ha b hb hab hax hbx hac hbc (back _ _ hla) (back _ _ hlb)
  · unfold C5Frames.DistinctTasks
    rw [hc.ids]
    exact hd

theorem calm_keeps {X Y : State} (hc : Calm X Y) (h : AgentInv X) : AgentInv Y := by
  obtain ⟨h1, h2, h3⟩ := calm_keeps_but hc (snapshotBut_of h.1 []) (apartBut_of' h.2.1 []) h.2.2
  exact ⟨snapshot_of_nil h1, apart_of_nil h2, h3⟩

theorem calm_keeps_but' {X Y : State} {x : String} (hc : Calm X Y) (h : AgentInvBut X x) : AgentInvBut Y x :=
  calm_keeps_but hc h.1 h.2.1 h.2.2

/-- A change that keeps the tasks, the occupants, the agents known and the architect, owes no task that was not
owed, and keeps every task's held start at its place held, is calm. -/
theorem calm_of_tasks {X Y : State} (ht : Y.tasks = X.tasks) (hk : Y.runningAgentsKnown = X.runningAgentsKnown)
    (ha : Y.ownArchitect = X.ownArchitect) (hr : Y.runningAgents = X.runningAgents)
    (ho : ∀ o ∈ Y.owed, o ∈ X.owed) (hw : ∀ u ∈ X.tasks, WaitsAt X u → WaitsAt Y u) : Calm X Y := by
  refine ⟨hk, ha, hr, by rw [ht], fun u hu hl _ => ⟨u, by rw [← ht]; exact hu, rfl, rfl, rfl, rfl, ?_⟩⟩
  obtain ⟨h1, h2, h3, h4⟩ := hl
  refine ⟨h1, h2, h3, ?_⟩
  rcases h4 with ⟨hw0, hnw⟩ | ⟨o, hoY, hot⟩
  · exact Or.inl ⟨hw0, fun hX => hnw (hw u (by rw [← ht]; exact hu) hX)⟩
  · exact Or.inr ⟨o, ho o hoY, hot⟩

/-- A change that keeps the agent queue keeps every held start held. -/
theorem waits_of_eq {X Y : State} (h : Y.agentWaiters = X.agentWaiters) (hg : Y.generation = X.generation)
    (ht : Y.tasks = X.tasks) (ha : Y.ownArchitect = X.ownArchitect) :
    ∀ u ∈ X.tasks, WaitsAt X u → WaitsAt Y u := by
  rintro u - ⟨w, hw, h1, h2, h3⟩
  have hv : invalidAgentWait Y w = invalidAgentWait X w := by
    unfold invalidAgentWait claimOf
    rw [hg, ht, ha]
  exact ⟨w, by rw [h]; exact hw, h1, h2, by rw [hv]; exact h3⟩

/-! ## A move's entry -/

theorem left_eq {s : State} (hk : s.runningAgentsKnown = true) (x : String) :
    leftAgents s x = forgotten s.runningAgents x := by
  unfold leftAgents forgotten
  simp only [hk, Bool.not_true, Bool.false_eq_true, ↓reduceIte]
  split
  · rfl
  · rename_i h
    symm
    rw [List.filter_eq_self]
    intro a ha
    cases h' : (a.task == x)
    · simp [bne, h']
    · exact absurd (List.any_eq_true.2 ⟨a, ha, h'⟩) h

/-- Where the running agents hold no occupant of `t`, a start of `t` runs as its line names it. -/
theorem startIdentity_none {s : State} {t : Task} (hn : ∀ y ∈ s.runningAgents, y.task ≠ t.id) (step : LineStep)
    (claim : String) : startIdentity s t step claim = agentOfStep step claim := by
  unfold startIdentity
  split
  · rfl
  · have : s.runningAgents.find? (fun o => o.task == t.id && o.place == t.«at» && o.claimAgent != "") = none := by
      rw [List.find?_eq_none]
      intro y hy
      have h0 : (y.task == t.id) = false := by simpa using hn y hy
      simp only [h0, Bool.false_and, Bool.false_eq_true, not_false_eq_true]
    rw [this]

theorem heldForChildren_ne_running : TaskHeldForChildren ≠ TaskRunning := by
  unfold TaskHeldForChildren TaskRunning; decide

theorem awaitingChildren_ne_running : TaskAwaitingChildren ≠ TaskRunning := by
  unfold TaskAwaitingChildren TaskRunning; decide

theorem verifying_ne_running : TaskVerifying ≠ TaskRunning := by
  unfold TaskVerifying TaskRunning; decide

/-- `startedAgents` puts in at most one occupant, of its task at its place. -/
theorem startedAgents_cases (s : State) (t : Task) (step : LineStep) (claim : String) :
    startedAgents s t step claim = s.runningAgents ∨
      ∃ v : AgentOccupant, v.task = t.id ∧ startedAgents s t step claim = put s.runningAgents v byTaskPlace := by
  unfold startedAgents
  split
  · exact Or.inr ⟨_, rfl, rfl⟩
  · exact Or.inl rfl

theorem heldRetroAgents_cases (s : State) (t : Task) :
    heldRetroAgents s t = s.runningAgents ∨
      ∃ v : AgentOccupant, v.task = t.id ∧ heldRetroAgents s t = put s.runningAgents v byTaskPlace := by
  unfold heldRetroAgents
  split
  · exact startedAgents_cases _ _ _ _
  · exact Or.inl rfl

/-! ## A move's entry of a group of joined steps -/

/-- The task a move's group entry writes at its index (`Entry`'s case 8): the entering task, its retro holds told
cleared where it stands at a hold point, and what its group took cleared. -/
def groupEntryTask (T' : Task) : Task :=
  { (if HoldPoint T' then { T' with retroHeldTold := [] } else T') with groupTaken := [], groupReturnTo := 0 }

/-- The stepping a move's group entry enters its members from: the task written at its index, its occupants forgotten
and its held starts withdrawn. -/
def groupEntryStart (B : Stepping) (i : Nat) (T' : Task) : Stepping :=
  mootAgentTask { B with s.tasks := B.s.tasks.set i (groupEntryTask T'), s.runningAgents := leftAgents B.s T'.id }
    T'.id Core.EntrySuperseded

/-- A move's group entry (`Entry`'s case 8): each member of the group enters at its own place. -/
def groupEntry (B : Stepping) (i : Nat) (T' : Task) (mb : Bool) (c : Handoff) (reason : String) (ended : Notice) :
    Stepping :=
  enterMembers (groupEntryStart B i T') (groupEntryTask T') mb c reason (groupOf (groupEntryTask T')) ended

/-- A move's entry of a group of joined steps keeps the loader's contract and the occupants of live starts apart, from
a stepping where they hold but for the entering task. Each member enters at its own place, and a task's live start is
its start at its own place (`LiveId`), its group's head: the head accepts and reserves no agent, or waits on a held
start the queue keeps valid, or starts with its occupant free of every other task's (`HandGroup.enterGroup_split`,
`HandGroup.enterMember_at`, `HandGroup.enterMember_busy_valid`). `h0` and `hpos` are the copy's id contract on the
ids the entry mints: a last id at or above 0, and each id above 0, so none wraps. -/
theorem group_entry_keeps {B : Stepping} {i : Nat} {T' : Task} {S : State} {L : Core.EffectID} {P : Prop}
    (hidB : (B.s.tasks.getD i default).id = T'.id) (hti : (taskIndex B.s.tasks T'.id).1 = i)
    (hlt : i < B.s.tasks.length) (mb : Bool) (c : Handoff) (reason : String) (ended : Notice)
    (hd : C5Frames.DistinctTasks B.s) (hsnap : SnapshotBut B.s [T'.id]) (hap : ApartBut B.s [T'.id])
    (hgr : (grouped T' && isStepPlace T' T'.«at») = true)
    (hG : S = { (groupEntry B i T' mb c reason ended).s with
      lastEffect := L
      runningAgents := (groupEntry B i T' mb c reason ended).s.runningAgents } ∧ P)
    (h0 : 0 ≤ B.s.lastEffect.toInt)
    (hpos : ∀ e ∈ (groupEntry B i T' mb c reason ended).effects.drop B.effects.length, 0 < e.id) :
    RunningSnapshot S ∧ OccupantsApart S := by
  obtain ⟨hS, -⟩ := hG
  have hk : B.s.runningAgentsKnown = true := hsnap.1
  -- the task the entry writes
  have hWid : (groupEntryTask T').id = T'.id := by unfold groupEntryTask; split <;> rfl
  have hWat : (groupEntryTask T').«at» = T'.«at» := by unfold groupEntryTask; split <;> rfl
  have hWline : (groupEntryTask T').line = T'.line := by unfold groupEntryTask; split <;> rfl
  have hgr2 : grouped T' = true ∧ isStepPlace T' T'.«at» = true := by simpa using hgr
  have hgW : grouped (groupEntryTask T') = true := by rw [grouped_congr hWline hWat]; exact hgr2.1
  have hsW : isStepPlace (groupEntryTask T') (groupEntryTask T').«at» = true := by
    rw [isStepPlace_congr hWline, hWat]; exact hgr2.2
  have hmW : (stepAt (groupEntryTask T') (groupEntryTask T').«at»).1.phase ≠ Merging := (isStepPlace_eq_true hsW).2.2
  -- the stepping the members enter from
  have hq := Rows.EnterExact.mootAgentTask_spec
    ({ B with s.tasks := B.s.tasks.set i (groupEntryTask T'), s.runningAgents := leftAgents B.s T'.id } : Stepping)
    T'.id Core.EntrySuperseded
  dsimp only at hq
  have hq1 : groupEntryStart B i T' = _ := hq
  have h1tasks : (groupEntryStart B i T').s.tasks = B.s.tasks.set i (groupEntryTask T') := by rw [hq1]
  have h1known : (groupEntryStart B i T').s.runningAgentsKnown = B.s.runningAgentsKnown := by rw [hq1]
  have h1arch : (groupEntryStart B i T').s.ownArchitect = B.s.ownArchitect := by rw [hq1]
  have h1gen : (groupEntryStart B i T').s.generation = B.s.generation := by rw [hq1]
  have h1owed : (groupEntryStart B i T').s.owed = B.s.owed := by rw [hq1]
  have h1agents : (groupEntryStart B i T').s.runningAgents = leftAgents B.s T'.id := by rw [hq1]
  have h1waits : (groupEntryStart B i T').s.agentWaiters = B.s.agentWaiters.filter (·.task != T'.id) := by
    rw [hq1]
  -- the ids the entry mints do not wrap
  have hM1 : Rows.EnterExact.Mints
      ({ B with s.tasks := B.s.tasks.set i (groupEntryTask T'), s.runningAgents := leftAgents B.s T'.id } : Stepping)
      (groupEntryStart B i T') :=
    Rows.EnterExact.mints_mootAgentTask _ _ _
  have hps : ∀ r ∈ groupOf (groupEntryTask T'), isStepPlace (groupEntryTask T') r = true :=
    fun r hr => mem_groupOf_isStepPlace hsW hr
  have hM2 : Rows.EnterExact.Mints (groupEntryStart B i T') (groupEntry B i T' mb c reason ended) :=
    Rows.EnterExact.mints_enterMembers (groupEntryTask T') mb c reason (groupOf (groupEntryTask T'))
      (groupEntryStart B i T') ended (fun r hr => (isStepPlace_eq_true (hps r hr)).2.2)
  have hroom := Rows.EnterExact.Mints.room (Rows.EnterExact.mints_trans hM1 hM2) h0 hpos
  obtain ⟨-, h0q, hbq⟩ := HandGroup.room_split hM1 hM2 h0 hroom
  have hI : Rows.IdsBelowOf (groupEntryStart B i T') (groupEntryTask T').id := by
    intro w hw hwt
    rw [h1waits] at hw
    have hne := (List.mem_filter.1 hw).2
    simp only [bne_iff_ne, ne_eq] at hne
    exact absurd (hwt.trans hWid) hne
  obtain ⟨-, hO1, hO2, hnot⟩ := HandGroup.enterGroup_split (groupEntryTask T') mb c reason ended
    (groupEntryStart B i T') hsW hgW hI h0q hbq
  -- the frame: every other task as it was
  have hStasks : S.tasks = B.s.tasks.set i (groupEntryTask T') := by
    rw [hS]; exact hO2.tasks.trans (hO1.tasks.trans h1tasks)
  have hSknown : S.runningAgentsKnown = B.s.runningAgentsKnown := by
    rw [hS]; exact hO2.known.trans (hO1.known.trans h1known)
  have hSarch : S.ownArchitect = B.s.ownArchitect := by
    rw [hS]; exact hO2.architect.trans (hO1.architect.trans h1arch)
  have hSgen : S.generation = B.s.generation := by
    have hEntry : (groupEntry B i T' mb c reason ended).s.generation = B.s.generation :=
      hO2.generation.trans (hO1.generation.trans h1gen)
    have hProj : S.generation = (groupEntry B i T' mb c reason ended).s.generation :=
      congrArg State.generation hS
    exact hProj.trans hEntry
  have hown : ∀ o : Owed, o.task ≠ T'.id → (o ∈ S.owed ↔ o ∈ B.s.owed) := by
    intro o ho
    have e1 := hO2.owed o (fun h => ho (h.1.trans hWid))
    have e2 := hO1.owed o (fun h => ho (h.1.trans hWid))
    rw [h1owed] at e2
    rw [hS]
    exact e1.trans e2
  have hSowed : ∀ u : Task, u.id ≠ T'.id → (OwedAt S u ↔ OwedAt B.s u) := by
    intro u hu
    unfold OwedAt
    constructor
    · rintro ⟨o, ho, h1, h2, h3⟩
      exact ⟨o, (hown o (by rw [h1]; exact hu)).1 ho, h1, h2, h3⟩
    · rintro ⟨o, ho, h1, h2, h3⟩
      exact ⟨o, (hown o (by rw [h1]; exact hu)).2 ho, h1, h2, h3⟩
  have hSwaits : SameWaitsBut B.s S T'.id := by
    intro w hw
    have e1 := hO2.waiters w (fun h => hw (h.1.trans hWid))
    have e2 := hO1.waiters w (fun h => hw (h.1.trans hWid))
    rw [h1waits, List.mem_filter] at e2
    rw [hS]
    exact e1.trans (e2.trans ⟨fun h => h.1, fun h => ⟨h, by simpa using hw⟩⟩)
  have hSvalid : SameValidBut B.s S T'.id := by
    have h := SameValidBut.set hSgen hSarch hStasks (by rw [hidB, hWid])
    rw [hWid] at h
    exact h
  have F : EntryFrame B.s S i T'.id (groupEntryTask T') :=
    ⟨hd, hlt, hidB, hWid, hStasks, hSknown, hSarch, hSowed, hSwaits, hSvalid⟩
  -- the occupants: the task's forgotten, then the members' put in
  have hR : EntryAgents B.s.runningAgents S.runningAgents T'.id := by
    have hA : EntryAgents B.s.runningAgents (groupEntryStart B i T').s.runningAgents T'.id := by
      rw [h1agents, left_eq hk]; exact EntryAgents.forget _ _
    have h1 := EntryAgents.of_memberOccupants hO1.agents
    have h2 := EntryAgents.of_memberOccupants hO2.agents
    rw [hWid] at h1 h2
    rw [hS]
    exact hA.trans (h1.trans h2)
  -- the task is found at its index, written as the entry writes it
  have hidx1 : taskIndex (groupEntryStart B i T').s.tasks (groupEntryTask T').id = (i, true) := by
    rw [h1tasks, taskIndex_set (by rw [hidB, hWid]), hWid]
    exact Prod.ext hti (taskIndex_found_of hlt hidB)
  have hget1 : (groupEntryStart B i T').s.tasks.getD i default = groupEntryTask T' := by
    rw [h1tasks]; exact SettleFrame.getD_set_self hlt
  have hhead : (groupEntryTask T').«at» ∈ groupOf (groupEntryTask T') := by
    obtain ⟨rest, h⟩ := groupOf_head (groupEntryTask T')
    rw [h]
    exact List.mem_cons_self
  -- the head's entry
  rcases HandGroup.enterMember_at (groupEntryStart B i T') (groupEntryTask T') (groupEntryTask T').«at» mb c reason
      ended false default hmW with ⟨hacc, -⟩ | ⟨hna, hbusy, -, hnoOwe, -⟩ | ⟨hna, hfreeB, -, -, hHa⟩
  · -- an acceptance reserves no agent
    exact entered_quiet F hR hsnap hap (fun h => h.2.2.2.2.2.2 hacc)
  · -- the head waits on a held start the queue keeps valid, and is owed nothing at its place and role
    refine entered_quiet F hR hsnap hap ?_
    rintro ⟨⟨hrun, -, -, ⟨hw, hnw⟩ | ⟨o, ho, hot, hop, hor⟩⟩, -⟩
    · apply hnw
      obtain ⟨w, hwH, hwt, hwp, hwv⟩ := HandGroup.enterMember_busy_valid (groupEntryStart B i T')
        (groupEntryTask T') (groupEntryTask T').«at» mb c reason ended false default hidx1 hget1 hrun hw hgW hhead
        hsW hna hbusy
      have hcg := HandGroup.invalidAgentWait_congr (hSgen.trans (hO1.generation.trans h1gen).symm)
        (hStasks.trans (hO1.tasks.trans h1tasks).symm) (hSarch.trans (hO1.architect.trans h1arch).symm) w
      refine ⟨w, ?_, hwt, hwp, hcg.trans hwv⟩
      rw [hS]
      exact (hO2.waiters w (fun h => hnot (hwp ▸ h.2))).2 hwH
    · rw [hS] at ho
      exact hnoOwe o ((hO2.owed o (fun h => hnot (hop ▸ h.2))).1 ho) ⟨hot, hop, hor⟩
  · -- the head is free: it starts, its occupant put in where its step reserves an agent
    have hk1 : (groupEntryStart B i T').s.runningAgentsKnown = true := by rw [h1known]; exact hk
    have hclaimEq : claimOf (groupEntryStart B i T').s (memberView (groupEntryTask T') (groupEntryTask T').«at»)
        (groupEntryTask T').«at» = claimOf S (groupEntryTask T') (groupEntryTask T').«at» :=
      (rfl : claimOf (groupEntryStart B i T').s (memberView (groupEntryTask T') (groupEntryTask T').«at»)
        (groupEntryTask T').«at» = claimOf (groupEntryStart B i T').s (groupEntryTask T') (groupEntryTask T').«at»).trans
        (claimOf_frame (hSarch.trans h1arch.symm) _ _).symm
    by_cases hcond : (groupEntryStart B i T').s.runningAgentsKnown = true ∧ (groupEntryTask T').id ≠ "" ∧
        claimOf (groupEntryStart B i T').s (memberView (groupEntryTask T') (groupEntryTask T').«at»)
          (groupEntryTask T').«at» ≠ "" ∧
        (stepAt (groupEntryTask T') (groupEntryTask T').«at»).1.owner = false ∧
        (stepAt (groupEntryTask T') (groupEntryTask T').«at»).1.phase ≠ Merging
    · obtain ⟨-, hidne, hcne, howner, hmerge⟩ := hcond
      let I := startIdentity (groupEntryStart B i T').s (memberView (groupEntryTask T') (groupEntryTask T').«at»)
        (stepAt (groupEntryTask T') (groupEntryTask T').«at»).1
        (claimOf (groupEntryStart B i T').s (memberView (groupEntryTask T') (groupEntryTask T').«at»)
          (groupEntryTask T').«at»)
      let v : AgentOccupant :=
        { task := (groupEntryTask T').id, place := (groupEntryTask T').«at»,
          agent := I.planned, claimAgent := I.claim, childrenHeld := false }
      have hvH : v ∈ (enterMember (groupEntryStart B i T') (groupEntryTask T') (groupEntryTask T').«at» mb c reason
          ended false default).s.runningAgents := by
        rw [hHa]
        unfold HandGroup.memberAgents
        rw [if_pos ⟨hk1, hidne, hcne, howner, hmerge⟩]
        exact mem_put_self _ _ _
      have hvS : v ∈ S.runningAgents := by
        rw [hS]
        show v ∈ (enterMembers (groupEntryStart B i T') (groupEntryTask T') mb c reason
          (groupOf (groupEntryTask T')) ended).s.runningAgents
        exact (hO2.agents.mem_iff v fun h => hnot h.2).2 hvH
      have hsortS : S.runningAgents.Pairwise OccBefore := hR.sorted hsnap.2.1
      have hcl : I.claim ≠ "" := startIdentity_claim_ne _ _ _ hcne
      refine entered_started F (v := v) hWid rfl hR hvS rfl ?_ ?_ hsnap hap
      · -- the occupant holds the agent the start runs as
        unfold agentOf
        unfold startIdentity
        rw [hSknown, hk]
        simp only [Bool.not_true, Bool.false_eq_true, ↓reduceIte]
        rw [find?_unique hsortS hvS
          (p := fun o => o.task == (groupEntryTask T').id && o.place == (groupEntryTask T').«at» &&
            o.claimAgent != "")
          (by simp only [v, beq_self_eq_true, Bool.true_and, bne_iff_ne, ne_eq]; exact hcl)
          (fun y hy => by
            simp only [Bool.and_eq_true, beq_iff_eq] at hy
            exact ⟨hy.1.1, hy.1.2⟩)]
        exact ⟨startIdentity_planned _ _ _ _, rfl⟩
      · -- the busy read found the agent free of every other task, under the agent the start runs as
        intro b hb hbt hbc
        have hab : agentBusyUnder (groupEntryStart B i T').s (memberView (groupEntryTask T') (groupEntryTask T').«at»)
            (stepAt (groupEntryTask T') (groupEntryTask T').«at»).1
            (claimOf (groupEntryStart B i T').s (memberView (groupEntryTask T') (groupEntryTask T').«at»)
              (groupEntryTask T').«at») I = false :=
          HandGroup.startBusy_of_memberBusy _ _ _ _ hfreeB
        have hb1 : b ∈ (groupEntryStart B i T').s.runningAgents := by
          rw [h1agents, left_eq hk]; exact mem_forgotten_of_ne hb hbt
        exact free_apart hk1 hidne hcne hmerge howner hab b hb1 (fun h => hbt (h.trans hWid)) hbc
    · -- the head's step reserves no agent: no occupant is put in
      refine entered_quiet F hR hsnap hap ?_
      rintro ⟨-, hid, -, hcl, how, hm, -⟩
      exact hcond ⟨hk1, hid, by rw [hclaimEq]; exact hcl, how, hm⟩

/-- A move's entry keeps the loader's contract and the occupants of live starts apart, from a stepping where they hold
but for the entering task, whose old start the move has ended. `h0` and `hpos` are the copy's id contract on the ids
the entry mints: a last id at or above 0, and each id above 0 (a group's entry holds the waits of several members). -/
theorem move_entry_keeps {B : Stepping} {i : Nat} {T' : Task}
    (hidB : (B.s.tasks.getD i default).id = T'.id) (hti : (taskIndex B.s.tasks T'.id).1 = i)
    (hlt : i < B.s.tasks.length) (mb : Bool) (c : Handoff) (reason : String) (ended : Notice)
    (hd : C5Frames.DistinctTasks B.s) (hsnap : SnapshotBut B.s [T'.id]) (hap : ApartBut B.s [T'.id])
    (h0 : 0 ≤ B.s.lastEffect.toInt)
    (hpos : ∀ e ∈ (enter { B with s.tasks := B.s.tasks.set i T' } T' mb c reason ended).effects.drop B.effects.length,
      0 < e.id) :
    RunningSnapshot (enter { B with s.tasks := B.s.tasks.set i T' } T' mb c reason ended).s ∧
      OccupantsApart (enter { B with s.tasks := B.s.tasks.set i T' } T' mb c reason ended).s := by
  obtain ⟨-, -, -, hE⟩ := enters hidB hti hlt mb c reason ended
  generalize hSE : (enter { B with s.tasks := B.s.tasks.set i T' } T' mb c reason ended).s = S at hE ⊢
  have hk : B.s.runningAgentsKnown = true := hsnap.1
  have hleft := left_eq hk T'.id
  have hnone := forgotten_none (L := B.s.runningAgents) (x := T'.id)
  have hLE : EntryAgents B.s.runningAgents (leftAgents B.s T'.id) T'.id := by
    rw [hleft]; exact EntryAgents.forget _ _
  dsimp only [Entry, EntryOutput] at hE
  obtain ⟨hHold, hChildren, hAcc, hBusy, hTake, hBase, hReady, hGroup⟩ := hE
  -- the facts every case shares
  have frame : ∀ (X : Task) (hX : X.id = T'.id) (hS : S.tasks = B.s.tasks.set i X)
      (hk' : S.runningAgentsKnown = B.s.runningAgentsKnown) (ha' : S.ownArchitect = B.s.ownArchitect)
      (hg' : S.generation = B.s.generation)
      (ho' : ∀ u : Task, u.id ≠ T'.id → (OwedAt S u ↔ OwedAt B.s u)) (hw : SameWaitsBut B.s S T'.id),
      EntryFrame B.s S i T'.id X := by
    intro X hX hS hk' ha' hg' ho' hw
    have hv := SameValidBut.set hg' ha' hS (by rw [hidB, hX])
    rw [hX] at hv
    exact ⟨hd, hlt, hidB, hX, hS, hk', ha', ho', hw, hv⟩
  have owedFilter : ∀ (m : Owed → Bool) (hm : ∀ o, m o = true → o.task = T'.id) (extra : List Owed)
      (hx : ∀ o ∈ extra, o.task = T'.id) (hS : S.owed = B.s.owed.filter (fun o => !m o) ++ extra) (u : Task),
      u.id ≠ T'.id → (OwedAt S u ↔ OwedAt B.s u) := by
    intro m hm extra hx hS u hu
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
      · exact absurd ((hm o hmo).symm.trans h1 ▸ rfl : u.id = T'.id) hu
  have notRunning : ∀ (X : Task), X.state ≠ TaskRunning → ¬ (LiveTask S X ∧ Reserves S X) :=
    fun X hX h => hX h.1.1
  have unchangedOwed : ∀ (hS : S.owed = B.s.owed) (u : Task), u.id ≠ T'.id → (OwedAt S u ↔ OwedAt B.s u) := by
    intro hS u _
    unfold OwedAt
    rw [hS]
  -- the hold of a retro
  by_cases hh : (retroHoldOf B.s T').snd = true
  · obtain ⟨hs, -⟩ := hHold hh
    subst hs
    refine entered_quiet (frame _ (by rfl) rfl rfl rfl rfl (unchangedOwed rfl) (SameWaitsBut.of_eq rfl _)) ?_ hsnap
      hap (notRunning _ heldForChildren_ne_running)
    show EntryAgents B.s.runningAgents (heldRetroAgents _ _) T'.id
    rcases heldRetroAgents_cases _ _ with h | ⟨v, hv, h⟩
    · rw [h]; exact hLE
    · rw [h]; exact hLE.put hv
  have hh' : (retroHoldOf B.s T').snd = false := by simpa using hh
  -- a wait for the children
  by_cases hc : childrenHold B T' ended.phase = true
  · obtain ⟨hs, -⟩ := hChildren hh' hc
    subst hs
    exact entered_quiet (frame _ (by rfl) rfl rfl rfl rfl (unchangedOwed rfl) (SameWaitsBut.of_eq rfl _)) hLE hsnap
      hap (notRunning _ awaitingChildren_ne_running)
  have hc' : childrenHold B T' ended.phase = false := by simpa using hc
  -- a group of joined steps: the group's entry
  by_cases hgr : (grouped T' && isStepPlace T' T'.«at») = true
  · let G := groupEntry B i T' mb c reason ended
    have hGr : S = { G.s with lastEffect := stampedLast G.s.lastEffect [], runningAgents := G.s.runningAgents } ∧
        (enter { B with s.tasks := B.s.tasks.set i T' } T' mb c reason ended).effects =
          G.effects ++ stamped G.s.lastEffect [] := hGroup hh' hc' hgr
    have hGroupPos : ∀ e ∈ G.effects.drop B.effects.length, 0 < e.id := by
      intro e he
      apply hpos e
      rw [hGr.2, List.drop_append_eq_append_drop]
      exact List.mem_append_left _ he
    exact group_entry_keeps (B := B) (i := i) (T' := T') (S := S) (L := stampedLast G.s.lastEffect [])
      (P := True) hidB hti hlt mb c reason ended hd hsnap hap hgr ⟨hGr.1, trivial⟩ h0 hGroupPos
  have hgr' : (grouped T' && isStepPlace T' T'.«at») = false := by simpa using hgr
  -- an acceptance
  by_cases ha : (stepAt T' T'.«at»).fst.phase = Accepting
  · obtain ⟨hs, -⟩ := hAcc hh' hc' hgr' ha
    subst hs
    exact entered_quiet (frame _ (by rfl) rfl rfl rfl rfl (unchangedOwed rfl) (SameWaitsBut.of_eq rfl _)) hLE hsnap
      hap (fun h => h.2.2.2.2.2.2 ha)
  -- the agent is busy: the task waits for it
  let waiting : Task := if HoldPoint T' then { T' with retroHeldTold := [] } else T'
  have hwid : waiting.id = T'.id := by simp only [waiting]; split <;> rfl
  have hwat : waiting.«at» = T'.«at» := by simp only [waiting]; split <;> rfl
  have hwstep : stepAt waiting waiting.«at» = stepAt T' T'.«at» := by simp only [waiting]; split <;> rfl
  have hwor : waiting.ownersRetro = T'.ownersRetro := by simp only [waiting]; split <;> rfl
  let working : State := { B.s with tasks := B.s.tasks.set i waiting }
  by_cases hb : AgentBusy working T' (stepAt T' T'.«at»).fst (claimOf working T' T'.«at»)
  · obtain ⟨hs, -⟩ := hBusy hh' hc' hgr' ha hb
    subst hs
    refine entered_quiet (frame _ (by exact hwid) rfl rfl rfl rfl
      (owedFilter (fun o : Owed => o.task == T'.id && o.place == T'.«at» && o.role == (stepAt T' T'.«at»).fst.role)
        (fun o h => by simp only [Bool.and_eq_true, beq_iff_eq] at h; exact h.1.1) [] (by simp)
        (by rw [List.append_nil]))
      (sameWaits_filter_put B.s.agentWaiters T'.id _ rfl _ (fun _ _ h => waiterCmp_eq h) B.s _ rfl rfl))
      hLE hsnap hap ?_
    rintro ⟨⟨-, -, -, ⟨hw, -⟩ | ⟨o, ho, hot, hop, hor⟩⟩, -⟩
    · simp only at hw
      exact absurd hw (by decide)
    · simp only [List.mem_filter, Bool.not_eq_true'] at ho
      have hor' : o.role = (stepAt T' T'.«at»).fst.role := by
        rw [hor]; show (stepAt waiting waiting.«at»).1.role = _; rw [hwstep]
      have hot' : o.task = T'.id := by rw [hot]; exact hwid
      have hop' : o.place = T'.«at» := by rw [hop]; exact hwat
      rw [hot', hop', hor'] at ho
      simp at ho
  have mOwed : ∀ o : Owed, (o.task == T'.id && o.place == T'.«at» && o.role == (stepAt T' T'.«at»).fst.role) = true →
      o.task = T'.id := fun o h => by simp only [Bool.and_eq_true, beq_iff_eq] at h; exact h.1.1
  -- a merge the move takes
  by_cases htk : ((stepAt T' T'.«at»).fst.phase == Merging && takesMergeAtMove working waiting) = true
  · obtain ⟨hs, -⟩ := hTake hh' hc' hgr' ha hb htk
    subst hs
    exact entered_quiet (frame _ (by exact hwid) rfl rfl rfl rfl (owedFilter _ mOwed [] (by simp)
      (by rw [List.append_nil])) (sameWaits_filter B.s.agentWaiters T'.id B.s _ rfl rfl)) hLE hsnap hap
      (notRunning _ verifying_ne_running)
  have htk' : ((stepAt T' T'.«at»).fst.phase == Merging && takesMergeAtMove working waiting) = false := by
    simpa using htk
  -- a merge already made into the issue's base
  by_cases hmb : ((stepAt T' T'.«at»).fst.phase == Merging && waiting.pullState == PullRequestMerged &&
      waiting.pullMergedIntoIssueBase) = true
  · obtain ⟨hs, -⟩ := hBase hh' hc' hgr' ha hb htk' hmb
    subst hs
    refine entered_quiet (frame _ (by exact hwid) rfl rfl rfl rfl (owedFilter _ mOwed [] (by simp)
      (by rw [List.append_nil])) (sameWaits_filter B.s.agentWaiters T'.id B.s _ rfl rfl)) hLE hsnap hap ?_
    rintro ⟨-, -, -, -, -, hm, -⟩
    simp only [Bool.and_eq_true, beq_iff_eq] at hmb
    exact hm (by rw [hwstep]; exact hmb.1.1)
  have hmb' : ((stepAt T' T'.«at»).fst.phase == Merging && waiting.pullState == PullRequestMerged &&
      waiting.pullMergedIntoIssueBase) = false := by simpa using hmb
  -- the start owed at once
  obtain ⟨hs, -⟩ := hReady hh' hc' hgr' ha hb htk' hmb'
  have hSarch : S.ownArchitect = B.s.ownArchitect := by rw [hs]
  have hSk : S.runningAgentsKnown = B.s.runningAgentsKnown := by rw [hs]
  have hSt : S.tasks = B.s.tasks.set i waiting := by rw [hs]
  have hSw : S.agentWaiters = B.s.agentWaiters.filter (·.task != T'.id) := by rw [hs]
  have hRS : S.runningAgents = startedAgents { B.s with runningAgents := leftAgents B.s T'.id } T'
      (stepAt T' T'.«at»).fst (claimOf working T' T'.«at») := by rw [hs]
  have hclaimS : claimOf S waiting waiting.«at» = claimOf working T' T'.«at» := by
    unfold claimOf
    rw [hwstep, hwor, hSarch]
  obtain ⟨extra, hSo, hx⟩ : ∃ extra : List Owed,
      S.owed = B.s.owed.filter (fun o => !(o.task == T'.id && o.place == T'.«at» &&
        o.role == (stepAt T' T'.«at»).fst.role)) ++ extra ∧ ∀ o ∈ extra, o.task = T'.id :=
    ⟨_, by rw [hs], by simp⟩
  have hSg : S.generation = B.s.generation := by rw [hs]
  have hF := frame waiting (by exact hwid) hSt hSk hSarch hSg (owedFilter _ mOwed extra hx hSo)
    (sameWaits_filter B.s.agentWaiters T'.id B.s S rfl hSw)
  by_cases hcond : B.s.runningAgentsKnown = true ∧ T'.id ≠ "" ∧ claimOf working T' T'.«at» ≠ "" ∧
      (stepAt T' T'.«at»).fst.owner = false ∧ (stepAt T' T'.«at»).fst.phase ≠ Merging
  · obtain ⟨-, hidne, hcne, howner, hmerge⟩ := hcond
    have hnoneL : ∀ y ∈ ({ B.s with runningAgents := leftAgents B.s T'.id } : State).runningAgents,
        y.task ≠ T'.id := by
      intro y hy
      exact hnone y (by rw [← hleft]; exact hy)
    have hI := startIdentity_none hnoneL (stepAt T' T'.«at»).fst (claimOf working T' T'.«at»)
    let I := agentOfStep (stepAt T' T'.«at»).fst (claimOf working T' T'.«at»)
    let vOcc : AgentOccupant :=
      { task := T'.id, place := T'.«at», agent := I.planned, claimAgent := I.claim, childrenHeld := false }
    have hra : S.runningAgents = put (leftAgents B.s T'.id) vOcc byTaskPlace := by
      rw [hRS]
      unfold startedAgents
      rw [if_pos ⟨hk, hidne, hcne, howner, hmerge⟩, hI]
    have hEA : EntryAgents B.s.runningAgents S.runningAgents T'.id := by
      rw [hra]; exact hLE.put rfl
    have hsorted' : S.runningAgents.Pairwise OccBefore := hEA.sorted hsnap.2.1
    have hvmem : vOcc ∈ S.runningAgents := by rw [hra]; exact mem_put_self _ _ _
    have hcl : I.claim ≠ "" := by
      have := startIdentity_claim_ne ({ B.s with runningAgents := leftAgents B.s T'.id } : State) T'
        (stepAt T' T'.«at»).fst hcne
      rwa [hI] at this
    refine entered_started hF (v := vOcc) rfl hwat.symm hEA hvmem rfl ?_ ?_ hsnap hap
    · -- the occupant holds the agent the start runs as
      unfold agentOf
      rw [hwstep, hclaimS]
      unfold startIdentity
      rw [hSk, hk]
      simp only [Bool.not_true, Bool.false_eq_true, ↓reduceIte]
      rw [find?_unique hsorted' hvmem
        (p := fun o => o.task == waiting.id && o.place == waiting.«at» && o.claimAgent != "")
        (by simp only [vOcc, hwid, hwat, beq_self_eq_true, Bool.true_and, bne_iff_ne, ne_eq]; exact hcl)
        (fun y hy => by
          simp only [Bool.and_eq_true, beq_iff_eq] at hy
          exact ⟨hy.1.1.trans hwid, hy.1.2.trans hwat⟩)]
      exact ⟨rfl, rfl⟩
    · -- the busy read found the agent free
      intro b hb' hbt hbc
      show agentsMatch I ⟨b.agent, b.claimAgent⟩ = false
      cases hm' : agentsMatch I ⟨b.agent, b.claimAgent⟩
      · rfl
      · exfalso
        apply hb
        refine ⟨hidne, hcne, hmerge, howner, Or.inl ?_⟩
        unfold RunsUnder
        rw [if_pos hk]
        exact ⟨b, hb', hbt, hbc, (sameAgent_iff _ _).2 hm'⟩
  · -- the step reserves no agent: no occupant is put in
    refine entered_quiet hF ?_ hsnap hap ?_
    · rw [hRS]
      unfold startedAgents
      rw [if_neg (fun h => hcond h)]
      exact hLE
    · rintro ⟨-, hid, -, hcl, how, hm, -⟩
      apply hcond
      refine ⟨hk, hwid ▸ hid, ?_, ?_, ?_⟩
      · rw [← hclaimS]; exact hcl
      · rw [← hwstep]; exact how
      · rw [← hwstep]; exact hm

end StartAgentStep

/-! ## The per-agent statement over a step function -/

/-- At most one live start per agent at any time: every event the step takes, from a state that meets the invariant,
leaves at most one live start per agent. The merger's hand-off is one of those events; a merge reserves no agent on
this core, so this says nothing of a merger's agent (`MergerHandOff`, `StartAgentExclusive.lean`).

Non-wrapping ids cannot give two new waits the same episode (`EpisodeWrap`). Input episodes are at most the last
minted id, so a new wait cannot replace an earlier one with the same time and task. -/
def StepKeepsOneLiveStart (stepFn : State → Event → State × List Effect) : Prop :=
  ∀ (s : State) (e : Event), AgentInv s → IdsPositive (stepFn s e).2 → 0 ≤ s.lastEffect →
    (∀ w ∈ s.agentWaiters, w.episode ≤ s.lastEffect) → OneLiveStartPerAgent (stepFn s e).1

/-! ## What the no-wrap premise excludes: an episode wrap drops a member's held start

The agent queue keeps its waits in the order `waitAgent` and `waitMember` put them: by `since`, then task, then
episode. Two waits of one task put in one step have the same `since`; where the later one's episode wrapped round to
the earlier one's, `put` replaces the earlier wait, so the first member's start is held no more (`witness`). Its
episode then needs about 2^64 ids minted in one step, more than any state holds owed starts to withdraw, so the
witness shows only the queue's part. With no wrap the later episode is above the earlier and both waits stay
(`control`). -/

namespace EpisodeWrap

/-- The order of the agent queue (`waitAgent`, `waitMember`). -/
def waitCmp : AgentWaiter → AgentWaiter → Ordering := fun a b =>
  (compare a.since b.since).then <| (compare a.task b.task).then (compare a.episode b.episode)

/-- The first member's wait, at place 2. -/
def first : AgentWaiter :=
  { (default : AgentWaiter) with generation := 3, task := "a", place := 2, since := 7, episode := 5 }

/-- A later member's wait, at place 3, put in the same step, its episode `episode`. -/
def later (episode : Int64) : AgentWaiter := { first with place := 3, episode }

theorem witness : put [first] (later 5) waitCmp = [later 5] := by decide +kernel

theorem control : put [first] (later 6) waitCmp = [first, later 6] := by decide +kernel

end EpisodeWrap

/-! ## A late report behind its role's entry (rule 8c, "HANDOFF_STALE_ENTRY")

LEGION's decision of 2026-12-16 16:31Z: the branch sends the run's entry again only where the run's task runs at the
run's place and waits for nothing (`runsFreeAt`); a task in any wait gets the refusal alone, and the release of its
wait owes a fresh entry. The cases below are kernel-checked on the copy's `step`; the copy before the decision is the
planted fault `Faults/StaleEntryReowes.lean`.

Task `a` stands at its implementer step (place 2, claim `i`); its latest implementer run there is entry 2, and the
worker of its entry 1 reports late, at a head the pull request does not name. -/

namespace StaleEntry

open Witness

def waiterStart : Owe :=
  { (default : Owe) with claim := "i", role := Implementer, task := "a", place := 2, phase := Implementing }

/-- `a`'s core-owned wait for its agent. -/
def waiter : AgentWaiter :=
  { (default : AgentWaiter) with
    generation := 3
    task := "a"
    place := 2
    role := Implementer
    claim := "i"
    claimAgent := "i"
    since := 50
    episode := 9
    start := waiterStart }

/-- `a` waits for its agent at place 2 behind `b`, which runs under the same agent: its re-entry found the agent busy,
so no run was raised and its latest implementer run there is entry 2, from an earlier visit. -/
def waiting : State :=
  { at_ 2 with
    tasks := [{ task with «at» := 2, wait := WaitAgent }, { task with id := "b", «at» := 2 }],
    runs := runs.take 2 ++ [run 2 Implementer "i" 2],
    agentWaiters := [waiter],
    runningAgentsKnown := true,
    runningAgents := [{ task := "b", place := 2, agent := "", claimAgent := "i", childrenHeld := false }],
    lastEffect := 9 }

/-- The late report of `a`'s implementer entry 1, at a head the pull request does not name. -/
def late : Report := { implementer with entry := 1, commit := "h1" }

theorem waitingInv : AgentInv waiting := by
  refine ⟨?_, ?_, ?_⟩ <;> first | decide +kernel | (unfold C5Frames.DistinctTasks; decide +kernel)

/-- A task waiting for its agent: refused, nothing owed, and one live start stands. -/
theorem stale_entry_waiting_refused :
    invalidAgentWait waiting waiter = "" ∧
    (step waiting (NewReport 200 late)).2.map (fun f => (f.kind, f.refuse.code)) =
      [(EffectRefuse, "HANDOFF_STALE_ENTRY")] ∧
    (step waiting (NewReport 200 late)).1.owed = [] ∧
    OneLiveStartPerAgent (step waiting (NewReport 200 late)).1 := by
  decide +kernel

/-- `a` waits for an attestation at place 2, under no occupant (the record lists no running step of it). -/
def attesting : State :=
  { at_ 2 with
    tasks := [{ task with «at» := 2, wait := WaitAttestation }],
    runs := runs.take 2 ++ [run 2 Implementer "i" 2],
    runningAgentsKnown := true,
    lastEffect := 9 }

/-- A task waiting for an attestation: refused, nothing owed. -/
theorem stale_entry_attestation_refused :
    (step attesting (NewReport 200 late)).2.map (fun f => (f.kind, f.refuse.code)) =
      [(EffectRefuse, "HANDOFF_STALE_ENTRY")] ∧
    (step attesting (NewReport 200 late)).1.owed = [] := by
  decide +kernel

/-- `a` waits for its children at place 2 (`awaiting_children`). -/
def awaitingChildren : State :=
  { at_ 2 with
    tasks := [{ task with «at» := 2, state := TaskAwaitingChildren }],
    runs := runs.take 2 ++ [run 2 Implementer "i" 2],
    runningAgentsKnown := true,
    lastEffect := 9 }

/-- A task waiting for its children: refused, nothing owed. Its standing is `awaiting_children`, at which no
implementer runs, so the refusal is the phase's (`HANDOFF_NOT_CURRENT_PHASE`) before the entry is read. -/
theorem stale_entry_children_refused :
    (step awaitingChildren (NewReport 200 late)).2.map (·.kind) = [EffectRefuse] ∧
    (step awaitingChildren (NewReport 200 late)).1.owed = [] := by
  decide +kernel

/-- `a` runs at place 2 with no wait, under its own occupant, and no other task holds its agent. -/
def running : State :=
  { at_ 2 with
    tasks := [{ task with «at» := 2 }],
    runs := runs.take 2 ++ [run 2 Implementer "i" 2],
    runningAgentsKnown := true,
    runningAgents := [{ task := "a", place := 2, agent := "", claimAgent := "i", childrenHeld := false }],
    lastEffect := 9 }

/-- A task that runs with no wait: the entry is owed again, as before the decision, and one live start stands. -/
theorem stale_entry_running_reowes :
    AgentInv running ∧
    (step running (NewReport 200 late)).2.map (·.kind) = [EffectOweEntry, EffectOpen, EffectRefuse] ∧
    (step running (NewReport 200 late)).1.owed.map (fun o => (o.task, o.place, o.entry)) = [("a", 2, 2)] ∧
    AgentInv (step running (NewReport 200 late)).1 := by
  refine ⟨⟨?_, ?_, ?_⟩, ?_, ?_, ?_, ?_, ?_⟩ <;>
    first | decide +kernel | (unfold C5Frames.DistinctTasks; decide +kernel)

end StaleEntry

/-- info: 'Workflow.StartAgentStep.entered_quiet' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms StartAgentStep.entered_quiet
/-- info: 'Workflow.StartAgentStep.entered_started' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms StartAgentStep.entered_started
/-- info: 'Workflow.StartAgentStep.move_entry_keeps' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms StartAgentStep.move_entry_keeps
/-- info: 'Workflow.StartAgentStep.EntryAgents.trans' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms StartAgentStep.EntryAgents.trans
/-- info: 'Workflow.StartAgentStep.EntryAgents.of_memberOccupants' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms StartAgentStep.EntryAgents.of_memberOccupants
/-- info: 'Workflow.StaleEntry.stale_entry_waiting_refused' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms StaleEntry.stale_entry_waiting_refused
/-- info: 'Workflow.StaleEntry.stale_entry_attestation_refused' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms StaleEntry.stale_entry_attestation_refused
/-- info: 'Workflow.StaleEntry.stale_entry_children_refused' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms StaleEntry.stale_entry_children_refused
/-- info: 'Workflow.StaleEntry.stale_entry_running_reowes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms StaleEntry.stale_entry_running_reowes

end Workflow
