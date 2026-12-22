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

set_option linter.unusedSimpArgs false

/-! ## The words, with the tasks a step has not yet decided -/

/-- The core owes `t` a start at its place and role. -/
def OwedAt (s : State) (t : Task) : Prop :=
  ∃ o ∈ s.owed, o.task = t.id ∧ o.place = t.«at» ∧ o.role = (stepAt t t.«at»).1.role

theorem liveTask_iff (s : State) (t : Task) :
    LiveTask s t ↔ t.state = TaskRunning ∧ t.agentHeldByChildren = false ∧ (t.wait = "" ∨ OwedAt s t) := Iff.rfl

/-- The loader's contract, but for the tasks of `xs`: a step entering a task has ended its old start and not yet
recorded its new one. -/
def SnapshotBut (s : State) (xs : List String) : Prop :=
  s.runningAgentsKnown = true ∧ s.runningAgents.Pairwise (fun a b => a.task < b.task) ∧
    ∀ t ∈ s.tasks, t.id ∉ xs → LiveTask s t → Reserves s t →
      ∃ a ∈ s.runningAgents, a.task = t.id ∧ a.childrenHeld = false ∧ Occupies a (agentOf s t)

/-- The occupants of live starts apart, but for pairs with a task of `xs`. -/
def ApartBut (s : State) (xs : List String) : Prop :=
  ∀ a ∈ s.runningAgents, ∀ b ∈ s.runningAgents, a.task ≠ b.task → a.task ∉ xs → b.task ∉ xs →
    a.childrenHeld = false → b.childrenHeld = false → LiveId s a.task → LiveId s b.task →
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

/-- What an entry of the task of id `x`, put as `X` at index `i`, leaves of everything but its own occupant: the
other tasks, their owed starts, the agents known and the architect are the input's, and the running agents are the
input's with `x`'s first occupant forgotten, then perhaps one occupant of `x` put in. -/
structure EntryFrame (B S : State) (i : Nat) (x : String) (X : Task) : Prop where
  distinct : C5Frames.DistinctTasks B
  index : i < B.tasks.length
  indexId : (B.tasks.getD i default).id = x
  putId : X.id = x
  tasks : S.tasks = B.tasks.set i X
  known : S.runningAgentsKnown = B.runningAgentsKnown
  arch : S.ownArchitect = B.ownArchitect
  owed : ∀ u : Task, u.id ≠ x → (OwedAt S u ↔ OwedAt B u)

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
  rw [liveTask_iff, liveTask_iff, F.owed u hux]

theorem EntryFrame.reserves {B S : State} {i : Nat} {x : String} {X : Task} (F : EntryFrame B S i x X) (u : Task) :
    Reserves S u ↔ Reserves B u := by
  unfold Reserves
  rw [claimOf_frame F.arch]

/-- The occupants an entry leaves: `x`'s first one forgotten, then perhaps one of `x` put in. -/
def EntryAgents (L R : List AgentOccupant) (x : String) : Prop :=
  R = forgotten L x ∨ ∃ v : AgentOccupant, v.task = x ∧ R = put (forgotten L x) v byTask

theorem EntryAgents.find? {L R : List AgentOccupant} {x : String} (h : EntryAgents L R x)
    {p : AgentOccupant → Bool} (hp : ∀ y, y.task = x → p y = false) : R.find? p = L.find? p := by
  rcases h with rfl | ⟨v, hv, rfl⟩
  · exact find?_forgotten hp
  · rw [find?_put (hp v hv) (fun y hy => hp y (hy.trans hv)), find?_forgotten hp]

theorem EntryAgents.mem {L R : List AgentOccupant} {x : String} (h : EntryAgents L R x) {a : AgentOccupant}
    (ha : a ∈ R) (hax : a.task ≠ x) : a ∈ L := by
  rcases h with rfl | ⟨v, hv, rfl⟩
  · exact mem_forgotten ha
  · rcases mem_put ha with h | rfl
    · exact mem_forgotten h
    · exact absurd hv hax

theorem EntryAgents.keep {L R : List AgentOccupant} {x : String} (h : EntryAgents L R x) {a : AgentOccupant}
    (ha : a ∈ L) (hax : a.task ≠ x) : a ∈ R := by
  rcases h with rfl | ⟨v, hv, rfl⟩
  · exact mem_forgotten_of_ne ha hax
  · exact mem_put_of_ne (mem_forgotten_of_ne ha hax) (by rw [hv]; exact hax)

theorem EntryAgents.sorted {L R : List AgentOccupant} {x : String} (h : EntryAgents L R x)
    (hl : L.Pairwise (fun a b => a.task < b.task)) : R.Pairwise (fun a b => a.task < b.task) := by
  rcases h with rfl | ⟨v, -, rfl⟩
  · exact hl.sublist (forgotten_sublist _ _)
  · exact put_pairwise_task (hl.sublist (forgotten_sublist _ _)) v

theorem EntryFrame.agent {B S : State} {i : Nat} {x : String} {X : Task} (F : EntryFrame B S i x X)
    (hR : EntryAgents B.runningAgents S.runningAgents x) {u : Task} (hux : u.id ≠ x) : agentOf S u = agentOf B u := by
  unfold agentOf startIdentity
  rw [claimOf_frame F.arch, F.known, hR.find? (fun y hy => by
    have h0 : (y.task == u.id) = false := by rw [hy]; simpa using Ne.symm hux
    simp only [h0, Bool.false_and])]

theorem EntryFrame.liveId {B S : State} {i : Nat} {x : String} {X : Task} (F : EntryFrame B S i x X) {z : String}
    (hz : z ≠ x) (h : LiveId S z) : LiveId B z := by
  obtain ⟨u, hu, huz, hlu, hru⟩ := h
  have hux : u.id ≠ x := huz ▸ hz
  exact ⟨u, F.other hu hux, huz, (F.live hux).1 hlu, (F.reserves u).1 hru⟩

/-- An entry that leaves its task no live start keeps the contract and the occupants apart. -/
theorem entered_quiet {B S : State} {i : Nat} {x : String} {X : Task} (F : EntryFrame B S i x X)
    (hR : EntryAgents B.runningAgents S.runningAgents x) (hsnap : SnapshotBut B [x]) (hap : ApartBut B [x])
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
    exact ⟨a, hR.keep ha (by rw [hat]; exact hux), hat, hac, by rw [F.agent hR hux]; exact hao⟩
  · intro a ha b hb hab hac hbc hla hlb
    have hax := hnotx _ hla
    have hbx := hnotx _ hlb
    exact hap a (hR.mem ha hax) b (hR.mem hb hbx) hab (by simpa using hax) (by simpa using hbx) hac hbc
      (F.liveId hax hla) (F.liveId hbx hlb)

/-- An entry that starts its task keeps the contract and the occupants apart, where the occupant it puts in holds the
agent the start runs as and shares it with no other occupant not held by its children. -/
theorem entered_started {B S : State} {i : Nat} {x : String} {X : Task} (F : EntryFrame B S i x X) {v : AgentOccupant}
    (hv : v.task = x) (hR : S.runningAgents = put (forgotten B.runningAgents x) v byTask) (hvc : v.childrenHeld = false)
    (hvo : Occupies v (agentOf S X))
    (hfree : ∀ b ∈ B.runningAgents, b.task ≠ x → b.childrenHeld = false →
      agentsMatch ⟨v.agent, v.claimAgent⟩ ⟨b.agent, b.claimAgent⟩ = false)
    (hsnap : SnapshotBut B [x]) (hap : ApartBut B [x]) : RunningSnapshot S ∧ OccupantsApart S := by
  obtain ⟨hk, hsorted, hcov⟩ := hsnap
  have hE : EntryAgents B.runningAgents S.runningAgents x := Or.inr ⟨v, hv, hR⟩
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
      exact ⟨a, hE.keep ha (by rw [hat]; exact hux), hat, hac, by rw [F.agent hE hux]; exact hao⟩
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

/-! ## Occupants put in by task, without a forget -/

/-- The running agents a release, or the start of a stale step at the merge (S3), leaves: the input's, or the input's
with one occupant of `x` put in. -/
def PutAgents (L R : List AgentOccupant) (x : String) : Prop :=
  R = L ∨ ∃ v : AgentOccupant, v.task = x ∧ R = put L v byTask

theorem PutAgents.find? {L R : List AgentOccupant} {x : String} (h : PutAgents L R x)
    {p : AgentOccupant → Bool} (hp : ∀ y, y.task = x → p y = false) : R.find? p = L.find? p := by
  rcases h with rfl | ⟨v, hv, rfl⟩
  · rfl
  · exact find?_put (hp v hv) (fun y hy => hp y (hy.trans hv))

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
  · exact mem_put_of_ne ha (by rw [hv]; exact hax)

theorem PutAgents.sorted {L R : List AgentOccupant} {x : String} (h : PutAgents L R x)
    (hl : L.Pairwise (fun a b => a.task < b.task)) : R.Pairwise (fun a b => a.task < b.task) := by
  rcases h with rfl | ⟨v, -, rfl⟩
  · exact hl
  · exact put_pairwise_task hl v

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
    obtain ⟨a, ha, hat, hac, hao⟩ := hcov u0 hu0 (by rw [i0]; exact hux) hl0 ((hc.reserves i0 l0 a0 o0).1 hr)
    exact ⟨a, by rw [hc.agents]; exact ha, hat.trans i0, hac, by rw [hc.agent i0 l0 a0 o0]; exact hao⟩
  · intro a ha b hb hab hax hbx hac hbc hla hlb
    have back : ∀ z, LiveId Y z → LiveId X z := by
      rintro z ⟨u, hu, huz, hl, hr⟩
      obtain ⟨u0, hu0, i0, l0, a0, o0, hl0⟩ := hc.live u hu hl hr
      exact ⟨u0, hu0, i0.trans huz, hl0, (hc.reserves i0 l0 a0 o0).1 hr⟩
    rw [hc.agents] at ha hb
    exact hap a ha b hb hab hax hbx hac hbc (back _ hla) (back _ hlb)
  · unfold C5Frames.DistinctTasks
    rw [hc.ids]
    exact hd

theorem calm_keeps {X Y : State} (hc : Calm X Y) (h : AgentInv X) : AgentInv Y := by
  obtain ⟨h1, h2, h3⟩ := calm_keeps_but hc (snapshotBut_of h.1 []) (apartBut_of' h.2.1 []) h.2.2
  exact ⟨snapshot_of_nil h1, apart_of_nil h2, h3⟩

theorem calm_keeps_but' {X Y : State} {x : String} (hc : Calm X Y) (h : AgentInvBut X x) : AgentInvBut Y x :=
  calm_keeps_but hc h.1 h.2.1 h.2.2

/-- A change that keeps the tasks, the occupants, the agents known and the architect, and owes no task that was not
owed, is calm. -/
theorem calm_of_tasks {X Y : State} (ht : Y.tasks = X.tasks) (hk : Y.runningAgentsKnown = X.runningAgentsKnown)
    (ha : Y.ownArchitect = X.ownArchitect) (hr : Y.runningAgents = X.runningAgents)
    (ho : ∀ o ∈ Y.owed, o ∈ X.owed) : Calm X Y := by
  refine ⟨hk, ha, hr, by rw [ht], fun u hu hl _ => ⟨u, by rw [← ht]; exact hu, rfl, rfl, rfl, rfl, ?_⟩⟩
  obtain ⟨h1, h2, h3⟩ := hl
  refine ⟨h1, h2, ?_⟩
  rcases h3 with h3 | ⟨o, hoY, h4⟩
  · exact Or.inl h3
  · exact Or.inr ⟨o, ho o hoY, h4⟩

/-! ## A move's entry -/

theorem left_eq {s : State} (hk : s.runningAgentsKnown = true) (x : String) :
    leftAgents s x = forgotten s.runningAgents x := by
  unfold leftAgents forgotten
  simp only [hk, Bool.not_true, Bool.false_eq_true, ↓reduceIte]

/-- In a list in strictly ascending task order, `forgotten` takes out the only occupant of the task. -/
theorem forgotten_none {L : List AgentOccupant} (hl : L.Pairwise (fun a b => a.task < b.task)) (x : String) :
    ∀ y ∈ forgotten L x, y.task ≠ x := by
  intro y hy hyx
  unfold forgotten at hy
  generalize hti : taskIndex (L.map fun a => { (default : Task) with id := a.task }) x = r at hy
  obtain ⟨i, found⟩ := r
  cases found
  · -- no occupant of `x` was found, so none stands
    rw [C5Frames.taskIndex_eq] at hti
    rcases hf : (L.map fun a => { (default : Task) with id := a.task }).findIdx? (fun t => t.id == x) with _ | j
    · rw [List.findIdx?_eq_none_iff] at hf
      have := hf ({ (default : Task) with id := y.task }) (List.mem_map.2 ⟨y, hy, rfl⟩)
      simp [hyx] at this
    · rw [hf] at hti
      cases hti
  · simp only [↓reduceIte] at hy
    have h := C5Frames.taskIndex_found (show (taskIndex (L.map fun a => { (default : Task) with id := a.task })
      x).2 = true by rw [hti])
    rw [hti] at h
    obtain ⟨hlt, -, hid⟩ := h
    simp only [List.length_map] at hlt
    rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem (by simpa using hlt), Option.getD_some,
      List.getElem_map] at hid
    have hid' : (L[i]'hlt).task = x := by
      simpa [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem, hlt] using hid
    obtain ⟨j, hj, hyj⟩ := List.mem_iff_getElem.1 hy
    have hp := List.pairwise_iff_getElem.1 hl
    simp only [List.length_append, List.length_take, List.length_drop] at hj
    rcases Nat.lt_or_ge j i with hji | hji
    · have hy' : y = L[j]'(by omega) := by
        rw [← hyj, List.getElem_append_left (by simp; omega), List.getElem_take]
      have := hp j i (by omega) hlt hji
      rw [← hy', hyx, hid'] at this
      exact String.lt_irrefl _ this
    · have hk : i + 1 + (j - min i L.length) < L.length := by omega
      have hy' : y = L[i + 1 + (j - min i L.length)]'hk := by
        rw [← hyj, List.getElem_append_right (by simp; omega), List.getElem_drop]
        congr 1
        simp only [List.length_take]
      have := hp i (i + 1 + (j - min i L.length)) hlt hk (by omega)
      rw [← hy', hyx, hid'] at this
      exact String.lt_irrefl _ this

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

/-- `startedAgents` puts in at most one occupant, of its task. -/
theorem startedAgents_cases (s : State) (t : Task) (step : LineStep) (claim : String) :
    startedAgents s t step claim = s.runningAgents ∨
      ∃ v : AgentOccupant, v.task = t.id ∧ startedAgents s t step claim = put s.runningAgents v byTask := by
  unfold startedAgents
  split
  · exact Or.inr ⟨_, rfl, rfl⟩
  · exact Or.inl rfl

theorem heldRetroAgents_cases (s : State) (t : Task) :
    heldRetroAgents s t = s.runningAgents ∨
      ∃ v : AgentOccupant, v.task = t.id ∧ heldRetroAgents s t = put s.runningAgents v byTask := by
  unfold heldRetroAgents
  split
  · exact startedAgents_cases _ _ _ _
  · exact Or.inl rfl

/-! ## The start of a stale step at the merge (S3)

A task that stands at its merge runs its first stale step again in place (`oweRerun`, LEGION 2026-12-17 23:31Z,
points 1-3): the start of that step, on the task as it stood there, is owed at once or held (`rerunStart`), and every
task is kept as it stood. A merge reserves no agent, so the one occupant that start may put in, and the starts it owes
or withdraws, all of that task, change no live start (`keeps_of_puts`). The merger is told after it (`tellMerger`),
which writes the merger's mark on the pull request and a message only. -/

/-- The owed starts `R` are `L`'s but for starts of the task `x`. -/
def OwedBut (L R : List Owed) (x : String) : Prop :=
  (∀ o ∈ R, o ∈ L ∨ o.task = x) ∧ ∀ o ∈ L, o.task ≠ x → o ∈ R

theorem OwedBut.refl (L : List Owed) (x : String) : OwedBut L L x :=
  ⟨fun _ h => Or.inl h, fun _ h _ => h⟩

theorem OwedBut.filter {L R : List Owed} {x : String} (h : OwedBut L R x) {m : Owed → Bool}
    (hm : ∀ o, m o = true → o.task = x) : OwedBut L (R.filter fun o => !m o) x := by
  refine ⟨fun o ho => h.1 o (List.mem_filter.1 ho).1, fun o ho hx => List.mem_filter.2 ⟨h.2 o ho hx, ?_⟩⟩
  cases hmo : m o
  · rfl
  · exact absurd (hm o hmo) hx

theorem OwedBut.append {L R : List Owed} {x : String} (h : OwedBut L R x) {extra : List Owed}
    (hx : ∀ o ∈ extra, o.task = x) : OwedBut L (R ++ extra) x :=
  ⟨fun o ho => (List.mem_append.1 ho).elim (h.1 o) (fun he => Or.inr (hx o he)),
    fun o ho hne => List.mem_append_left _ (h.2 o ho hne)⟩

theorem owedAt_but {B S : State} {x : String} (h : OwedBut B.owed S.owed x) (u : Task) (hu : u.id ≠ x) :
    OwedAt S u ↔ OwedAt B u := by
  unfold OwedAt
  constructor
  · rintro ⟨o, ho, h1, h2, h3⟩
    rcases h.1 o ho with ho' | hx
    · exact ⟨o, ho', h1, h2, h3⟩
    · exact absurd (h1.symm.trans hx) hu
  · rintro ⟨o, ho, h1, h2, h3⟩
    exact ⟨o, h.2 o ho (by rw [h1]; exact hu), h1, h2, h3⟩

/-- A change that keeps the tasks, the agents known and the architect, puts in at most one occupant of `x`, and owes
or withdraws only starts of `x`, keeps the invariant where no task of id `x` reserves an agent. -/
theorem keeps_of_puts {B S : State} {x : String} (ht : S.tasks = B.tasks)
    (hk : S.runningAgentsKnown = B.runningAgentsKnown) (ha : S.ownArchitect = B.ownArchitect)
    (hR : PutAgents B.runningAgents S.runningAgents x) (ho : OwedBut B.owed S.owed x)
    (hx : ∀ u ∈ B.tasks, u.id = x → ¬ Reserves B u) (h : AgentInv B) : AgentInv S := by
  obtain ⟨⟨hk0, hsorted, hcov⟩, hap, hd⟩ := h
  have hres : ∀ u : Task, Reserves S u ↔ Reserves B u := fun u => by
    unfold Reserves
    rw [claimOf_frame ha]
  have hlive : ∀ u : Task, u.id ≠ x → (LiveTask S u ↔ LiveTask B u) := fun u hu => by
    rw [liveTask_iff, liveTask_iff, owedAt_but ho u hu]
  have hag : ∀ u : Task, u.id ≠ x → agentOf S u = agentOf B u := fun u hu => by
    unfold agentOf startIdentity
    rw [claimOf_frame ha, hk, hR.find? (fun y hy => by
      have h0 : (y.task == u.id) = false := by rw [hy]; simpa using Ne.symm hu
      simp only [h0, Bool.false_and])]
  have hnot : ∀ u ∈ S.tasks, Reserves S u → u.id ≠ x := fun u hu hr hux =>
    hx u (by rw [← ht]; exact hu) hux ((hres u).1 hr)
  have hid : ∀ z, LiveId S z → z ≠ x ∧ LiveId B z := by
    rintro z ⟨u, hu, huz, hl, hr⟩
    have hux := hnot u hu hr
    exact ⟨by rw [← huz]; exact hux, u, by rw [← ht]; exact hu, huz, (hlive u hux).1 hl, (hres u).1 hr⟩
  refine ⟨⟨by rw [hk]; exact hk0, hR.sorted hsorted, ?_⟩, ?_, ?_⟩
  · intro u hu hl hr
    have hux := hnot u hu hr
    obtain ⟨a, ha', hat, hac, hao⟩ := hcov u (by rw [← ht]; exact hu) ((hlive u hux).1 hl) ((hres u).1 hr)
    exact ⟨a, hR.keep ha' (by rw [hat]; exact hux), hat, hac, by rw [hag u hux]; exact hao⟩
  · intro a ha' b hb hab hac hbc hla hlb
    obtain ⟨hax, hla'⟩ := hid _ hla
    obtain ⟨hbx, hlb'⟩ := hid _ hlb
    exact hap a (hR.mem ha' hax) b (hR.mem hb hbx) hab hac hbc hla' hlb'
  · unfold C5Frames.DistinctTasks
    rw [ht]
    exact hd

/-- `keeps_of_puts` where the occupants are an entry's (`EntryAgents`): `x`'s occupant forgotten, then perhaps one of
`x` put in (the start of a stale step forgets its task's running agent first, `oweRerun`). -/
theorem keeps_of_entry {B S : State} {x : String} (ht : S.tasks = B.tasks)
    (hk : S.runningAgentsKnown = B.runningAgentsKnown) (ha : S.ownArchitect = B.ownArchitect)
    (hR : EntryAgents B.runningAgents S.runningAgents x) (ho : OwedBut B.owed S.owed x)
    (hx : ∀ u ∈ B.tasks, u.id = x → ¬ Reserves B u) (h : AgentInv B) : AgentInv S := by
  obtain ⟨⟨hk0, hsorted, hcov⟩, hap, hd⟩ := h
  have hres : ∀ u : Task, Reserves S u ↔ Reserves B u := fun u => by
    unfold Reserves
    rw [claimOf_frame ha]
  have hlive : ∀ u : Task, u.id ≠ x → (LiveTask S u ↔ LiveTask B u) := fun u hu => by
    rw [liveTask_iff, liveTask_iff, owedAt_but ho u hu]
  have hag : ∀ u : Task, u.id ≠ x → agentOf S u = agentOf B u := fun u hu => by
    unfold agentOf startIdentity
    rw [claimOf_frame ha, hk, hR.find? (fun y hy => by
      have h0 : (y.task == u.id) = false := by rw [hy]; simpa using Ne.symm hu
      simp only [h0, Bool.false_and])]
  have hnot : ∀ u ∈ S.tasks, Reserves S u → u.id ≠ x := fun u hu hr hux =>
    hx u (by rw [← ht]; exact hu) hux ((hres u).1 hr)
  have hid : ∀ z, LiveId S z → z ≠ x ∧ LiveId B z := by
    rintro z ⟨u, hu, huz, hl, hr⟩
    have hux := hnot u hu hr
    exact ⟨by rw [← huz]; exact hux, u, by rw [← ht]; exact hu, huz, (hlive u hux).1 hl, (hres u).1 hr⟩
  refine ⟨⟨by rw [hk]; exact hk0, hR.sorted hsorted, ?_⟩, ?_, ?_⟩
  · intro u hu hl hr
    have hux := hnot u hu hr
    obtain ⟨a, ha', hat, hac, hao⟩ := hcov u (by rw [← ht]; exact hu) ((hlive u hux).1 hl) ((hres u).1 hr)
    exact ⟨a, hR.keep ha' (by rw [hat]; exact hux), hat, hac, by rw [hag u hux]; exact hao⟩
  · intro a ha' b hb hab hac hbc hla hlb
    obtain ⟨hax, hla'⟩ := hid _ hla
    obtain ⟨hbx, hlb'⟩ := hid _ hlb
    exact hap a (hR.mem ha' hax) b (hR.mem hb hbx) hab hac hbc hla' hlb'
  · unfold C5Frames.DistinctTasks
    rw [ht]
    exact hd

/-- `forgetRunningAgent` changes the running agents alone. -/
theorem forget_s (q : Stepping) (task : String) :
    (forgetRunningAgent q task).s = { q.s with runningAgents := (forgetRunningAgent q task).s.runningAgents } := by
  unfold forgetRunningAgent
  split
  · rfl
  · dsimp only
    split <;> rfl

/-- What the start of a stale step of the task `x` leaves of the fields the invariant reads, from `X`, before it puts
an occupant in: the agents known, the architect and the running agents are `X`'s, and only starts of `x` are owed or
withdrawn. -/
def StaleKeeps (X : State) (x : String) (q : Stepping) : Prop :=
  q.s.runningAgentsKnown = X.runningAgentsKnown ∧ q.s.ownArchitect = X.ownArchitect ∧
    q.s.runningAgents = X.runningAgents ∧ OwedBut X.owed q.s.owed x

/-- `StaleKeeps`, with at most one occupant of `x` put in. -/
def StalePuts (X : State) (x : String) (q : Stepping) : Prop :=
  q.s.runningAgentsKnown = X.runningAgentsKnown ∧ q.s.ownArchitect = X.ownArchitect ∧
    PutAgents X.runningAgents q.s.runningAgents x ∧ OwedBut X.owed q.s.owed x

theorem StaleKeeps.base (q : Stepping) (x : String) : StaleKeeps q.s x q := ⟨rfl, rfl, rfl, OwedBut.refl _ _⟩

theorem StaleKeeps.puts {X : State} {x : String} {q : Stepping} (h : StaleKeeps X x q) : StalePuts X x q :=
  ⟨h.1, h.2.1, Or.inl h.2.2.1, h.2.2.2⟩

theorem StaleKeeps.emit {X : State} {x : String} {q : Stepping} (e : Effect) (h : StaleKeeps X x q) :
    StaleKeeps X x (Workflow.emit q e).2 := h

theorem StalePuts.emit {X : State} {x : String} {q : Stepping} (e : Effect) (h : StalePuts X x q) :
    StalePuts X x (Workflow.emit q e).2 := h

theorem StaleKeeps.tellEnded {X : State} {x : String} {q : Stepping} (n : Notice) (h : StaleKeeps X x q) :
    StaleKeeps X x (Workflow.tellEnded q n) := by
  unfold Workflow.tellEnded
  split
  · exact h
  · exact h

theorem StalePuts.tellEnded {X : State} {x : String} {q : Stepping} (n : Notice) (h : StalePuts X x q) :
    StalePuts X x (Workflow.tellEnded q n) := by
  unfold Workflow.tellEnded
  split
  · exact h
  · exact h

theorem StaleKeeps.mootAgentTask {X : State} {x : String} {q : Stepping} (task : String) (by_ : Core.Withdrawal)
    (h : StaleKeeps X x q) : StaleKeeps X x (Workflow.mootAgentTask q task by_) := by
  rw [mootAgentTask_spec]
  exact h

theorem StaleKeeps.mootOwed {X : State} {x : String} {q : Stepping} {m : Owed → Bool}
    (hm : ∀ o, m o = true → o.task = x) (by_ : Core.Withdrawal) (h : StaleKeeps X x q) :
    StaleKeeps X x (Workflow.mootOwed q m by_) := by
  rw [mootOwed_eq]
  exact ⟨h.1, h.2.1, h.2.2.1, h.2.2.2.filter hm⟩

theorem StaleKeeps.owe {X : State} {x : String} {q : Stepping} (kind : EffectKind) {o : Owe} (ho : o.task = x)
    (h : StaleKeeps X x q) : StaleKeeps X x (Workflow.owe q kind o) := by
  rw [owe_eq]
  exact ⟨h.1, h.2.1, h.2.2.1, h.2.2.2.append fun n hn => by rw [List.mem_singleton.1 hn]; exact ho⟩

theorem StaleKeeps.takeMerge {X : State} {x : String} {q : Stepping} (t : Task) (step : LineStep) (claim : String)
    (n : Notice) (h : StaleKeeps X x q) : StaleKeeps X x (Workflow.takeMerge q t step claim n) := by
  unfold Workflow.takeMerge
  exact StaleKeeps.emit _ (StaleKeeps.tellEnded _ h)

theorem StaleKeeps.waitAgent {X : State} {x : String} {q : Stepping} (t : Task) (step : LineStep) (start : Owe)
    (since : Core.Time) (h : StaleKeeps X x q) : StaleKeeps X x (Workflow.waitAgent q t step start since) := by
  unfold Workflow.waitAgent
  simp only [Id.run_bind, Id.run_pure, mootAgentTask_spec, emit_eq]
  exact h

theorem StaleKeeps.remember {X : State} {x : String} {q : Stepping} {t : Task} {step : LineStep} {claim : String}
    (ht : t.id = x) (h : StaleKeeps X x q) : StalePuts X x (Workflow.rememberRunningAgent q t step claim) := by
  rw [rememberRunningAgent_started]
  refine ⟨h.1, h.2.1, ?_, h.2.2.2⟩
  show PutAgents X.runningAgents (startedAgents q.s t step claim) x
  rcases startedAgents_cases q.s t step claim with e | ⟨v, hv, e⟩
  · rw [e, h.2.2.1]
    exact Or.inl rfl
  · rw [e, h.2.2.1]
    exact Or.inr ⟨v, hv.trans ht, rfl⟩

/-- A write of a stepping that keeps the fields `StaleKeeps` reads, whatever else it writes. -/
theorem StaleKeeps.upd {X : State} {x : String} {q : Stepping} {issue tree owner : String} {generation : Int64}
    {lingers mergerOwed : Bool} {receipts : List MergerReceipt} {attests : Bool} {evidence : List Attestation}
    {told : List Told} {pullRequest : PullRequest} {implementer : String} {movedAt : Core.Time} {tasks : List Task}
    {runs : List Run} {rows : List Row} {applied : List Applied} {lastEffect : Core.EffectID}
    {planRoles : List String} {outOfWorkflow : Bool} {childrenWait : ChildrenWait} {childrenWaitedAt : Core.Time}
    {openChildren : List OpenChild} {beneath : List String} {resting : List RestingRoot} {linked : List PullRequest}
    {closeHeld : Bool} {entries : List RoleEntry} {agentWaiters : List AgentWaiter} {openRuns : List OpenRun}
    {treeWaits mergeCannotLand : Bool} {effects : List Effect} {at' : Core.Time} (h : StaleKeeps X x q) :
    StaleKeeps X x ⟨⟨issue, tree, generation, owner, lingers, mergerOwed, receipts, attests, evidence, told,
      pullRequest, implementer, movedAt, tasks, runs, rows, applied, q.s.owed, lastEffect, planRoles, outOfWorkflow,
      q.s.ownArchitect, childrenWait, childrenWaitedAt, openChildren, beneath, resting, linked, closeHeld, entries,
      agentWaiters, q.s.runningAgentsKnown, q.s.runningAgents, openRuns, treeWaits, mergeCannotLand⟩, effects, at'⟩ :=
  h

/-- One step of `StaleKeeps` or `StalePuts` by the function the goal names, or a side condition: a start or a
withdrawal of the task `x` (`write_shape`'s walk, `ProofsReturn.lean`). -/
macro "stale_walk" : tactic => `(tactic| repeat' (first
  | with_reducible exact StaleKeeps.base _ _
  | with_reducible apply StalePuts.emit
  | with_reducible apply StalePuts.tellEnded
  | with_reducible apply StaleKeeps.remember
  | with_reducible apply StaleKeeps.puts
  | with_reducible apply StaleKeeps.emit
  | with_reducible apply StaleKeeps.tellEnded
  | with_reducible apply StaleKeeps.takeMerge
  | with_reducible apply StaleKeeps.owe
  | with_reducible apply StaleKeeps.mootOwed
  | with_reducible apply StaleKeeps.mootAgentTask
  | with_reducible apply StaleKeeps.waitAgent
  | with_reducible apply StaleKeeps.upd
  | rfl
  | (intro o ho; simp only [Bool.and_eq_true, beq_iff_eq] at ho; exact ho.1.1)))

set_option backward.split false in
/-- `enterReady` keeps the agents known and the architect, puts in at most an occupant of its task, and owes or
withdraws only starts of its task. -/
theorem enterReady_puts (st : Stepping) (t : Task) (step : LineStep) (claim : String) (mb : Bool) (c : Handoff)
    (reason : String) (ended : Notice) (fromAgent : Bool) (failed : FailedInput) :
    StalePuts st.s t.id (enterReady st t step claim mb c reason ended fromAgent failed) := by
  unfold enterReady
  dsimp only [Id.run, pure, bind]
  repeat' split
  all_goals try simp only [Id.run_pure]
  all_goals stale_walk

/-- The held start of a stale step (`holdRerun`) puts in no occupant and owes or withdraws only starts of its task. -/
theorem holdRerun_keeps (st : Stepping) (view : Task) (step : LineStep) (claim reason : String) :
    StaleKeeps st.s view.id (holdRerun st view step claim reason) := by
  unfold holdRerun
  dsimp only
  apply StaleKeeps.waitAgent
  apply StaleKeeps.mootOwed (fun o h => by simp only [Bool.and_eq_true, beq_iff_eq] at h; exact h.1.1)
  split
  · exact StaleKeeps.upd (StaleKeeps.base st view.id)
  · exact StaleKeeps.base st view.id

theorem rerunStart_puts (st : Stepping) (view : Task) (step : LineStep) (claim reason : String) :
    StalePuts st.s view.id (rerunStart st view step claim reason) := by
  unfold rerunStart
  split
  · exact (holdRerun_keeps st view step claim reason).puts
  · exact enterReady_puts st view step claim false default reason default false default

/-- A task that stands at its merge stands at a step whose phase is a merge, which reserves no agent. -/
theorem merging_of_standing {t : Task} (h : (standing t == Merging) = true) : (stepAt t t.«at»).1.phase = Merging := by
  unfold standing at h
  rcases hp : stepAt t t.«at» with ⟨step, ok⟩
  rw [hp] at h
  dsimp only at h
  split at h
  · cases ok
    · simp [Admitted, Merging] at h
    · simpa using h
  · repeat' (first | (split at h) | (simp [Held, AwaitingChildren, Verifying, Done, Merging] at h))

/-- The rerun of a stale step keeps the invariant: its task stands at its merge, every task is kept as it stood, and
its start puts in at most an occupant of that task and owes or withdraws starts of it only. -/
theorem oweRerun_keeps (st : Stepping) (ti : Nat) (why : String) (h : AgentInv st.s) :
    AgentInv (oweRerun st ti why).s := by
  unfold oweRerun
  dsimp only
  split
  · exact h
  · rename_i place hplace
    split
    · rename_i hc
      have hti : ti < st.s.tasks.length := by
        refine Classical.byContradiction fun hge => ?_
        rw [List.getD_eq_getElem?_getD, List.getElem?_eq_none (by omega), Option.getD_none] at hplace
        have hd0 : (default : Task).reruns = [] := rfl
        simp [hd0] at hplace
      have hk : st.s.runningAgentsKnown = true := h.1.1
      obtain ⟨p1, p2, p3, p4⟩ := rerunStart_puts (forgetRunningAgent st (st.s.tasks.getD ti default).id)
        { st.s.tasks.getD ti default with «at» := place } (stepAt (st.s.tasks.getD ti default) place).1
        (claimOf st.s (st.s.tasks.getD ti default) place) (rerunWords (st.s.tasks.getD ti default) why)
      refine keeps_of_entry (B := st.s) (x := (st.s.tasks.getD ti default).id) rfl ?_ ?_ ?_ ?_ ?_ h
      · exact p1.trans (by rw [forget_s])
      · exact p2.trans (by rw [forget_s])
      · rw [forget_runningAgents st _ hk] at p3
        rcases p3 with e | ⟨v, hv, e⟩
        · exact Or.inl e
        · exact Or.inr ⟨v, hv, e⟩
      · rw [forget_s] at p4
        exact p4
      intro u hu hux hr
      rw [same_task h.2.2 hti hu hux] at hr
      simp only [Bool.and_eq_true] at hc
      exact hr.2.2.2.2.1 (merging_of_standing hc.2)
    · exact h

/-- Telling the merger writes the merger's mark on the pull request and a message: the invariant stands. -/
theorem tellMerger_keeps (st : Stepping) (ti : Nat) (h : AgentInv st.s) : AgentInv (tellMerger st ti).s := by
  have hc : ∀ q : Stepping, q.s.tasks = st.s.tasks → q.s.runningAgentsKnown = st.s.runningAgentsKnown →
      q.s.ownArchitect = st.s.ownArchitect → q.s.runningAgents = st.s.runningAgents → q.s.owed = st.s.owed →
      AgentInv q.s := fun q h1 h2 h3 h4 h5 =>
    calm_keeps (calm_of_tasks h1 h2 h3 h4 fun o ho => by rw [h5] at ho; exact ho) h
  unfold tellMerger
  dsimp only [Id.run, pure, bind]
  repeat' split
  all_goals exact hc _ rfl rfl rfl rfl rfl

/-- What follows an entry keeps the invariant: off a merge, or with no stale step, nothing; else the rerun of the first
stale step, then the merger told. -/
theorem afterEntry_keeps (st : Stepping) (t : Task) (step : LineStep) (h : AgentInv st.s) :
    AgentInv (afterEntry st t step).s := by
  unfold afterEntry
  split
  · exact tellMerger_keeps _ _ (oweRerun_keeps _ _ _ h)
  · exact h

/-- An entry's output followed by `afterEntry` (R1, `AfterOutput`) keeps the loader's contract and the occupants of
live starts apart where the state before `afterEntry` keeps the invariant. -/
theorem afterOutput_inv {next : State} {last : Core.EffectID} {ra : List AgentOccupant} {before : List Effect}
    {a : Core.Time} {T' : Task} {step : LineStep} {S : State} {effs : List Effect}
    (h : AfterOutput next last ra before a T' step [] S effs)
    (hE : ∀ E : State, E = { next with lastEffect := last, runningAgents := ra } → AgentInv E) :
    RunningSnapshot S ∧ OccupantsApart S := by
  obtain ⟨hs, -⟩ := h
  have hA := afterEntry_keeps ⟨{ next with lastEffect := last, runningAgents := ra }, before, a⟩ T' step (hE _ rfl)
  rw [hs]
  exact ⟨hA.1, hA.2.1⟩

/-- A move's entry keeps the loader's contract and the occupants of live starts apart, from a stepping where they hold
but for the entering task, whose old start the move has ended. -/
theorem move_entry_keeps {B : Stepping} {i : Nat} {T' : Task}
    (hidB : (B.s.tasks.getD i default).id = T'.id) (hti : (taskIndex B.s.tasks T'.id).1 = i)
    (hlt : i < B.s.tasks.length) (mb : Bool) (c : Handoff) (reason : String) (ended : Notice)
    (hd : C5Frames.DistinctTasks B.s) (hsnap : SnapshotBut B.s [T'.id]) (hap : ApartBut B.s [T'.id])
    (fresh : Bool := false) :
    RunningSnapshot (enter { B with s.tasks := B.s.tasks.set i T' } T' mb c reason ended fresh).s ∧
      OccupantsApart (enter { B with s.tasks := B.s.tasks.set i T' } T' mb c reason ended fresh).s := by
  obtain ⟨-, -, -, hE⟩ := enters hidB hti hlt mb c reason ended fresh
  generalize hSE : (enter { B with s.tasks := B.s.tasks.set i T' } T' mb c reason ended fresh).s = S at hE ⊢
  have hk : B.s.runningAgentsKnown = true := hsnap.1
  have hleft := left_eq hk T'.id
  have hnone := forgotten_none hsnap.2.1 T'.id
  dsimp only [Entry, EntryOutput] at hE
  obtain ⟨hHold, hChildren, hAcc, hBusy, hTake, hBase, hReady⟩ := hE
  -- the facts every case shares, of the state an entry leaves (before `afterEntry`, in the two cases with one)
  have frame : ∀ (S' : State) (X : Task) (hX : X.id = T'.id) (hS : S'.tasks = B.s.tasks.set i X)
      (hk' : S'.runningAgentsKnown = B.s.runningAgentsKnown) (ha' : S'.ownArchitect = B.s.ownArchitect)
      (ho' : ∀ u : Task, u.id ≠ T'.id → (OwedAt S' u ↔ OwedAt B.s u)), EntryFrame B.s S' i T'.id X :=
    fun _ X hX hS hk' ha' ho' => ⟨hd, hlt, hidB, hX, hS, hk', ha', ho'⟩
  have owedFilter : ∀ (S' : State) (m : Owed → Bool) (hm : ∀ o, m o = true → o.task = T'.id) (extra : List Owed)
      (hx : ∀ o ∈ extra, o.task = T'.id) (hS : S'.owed = B.s.owed.filter (fun o => !m o) ++ extra) (u : Task),
      u.id ≠ T'.id → (OwedAt S' u ↔ OwedAt B.s u) := by
    intro S' m hm extra hx hS u hu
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
  have hidT : (B.s.tasks.getD i default).id = T'.id := hidB
  have notRunning : ∀ (S' : State) (X : Task), X.state ≠ TaskRunning → ¬ (LiveTask S' X ∧ Reserves S' X) :=
    fun _ X hX h => hX h.1.1
  have unchangedOwed : ∀ (S' : State) (hS : S'.owed = B.s.owed) (u : Task), u.id ≠ T'.id →
      (OwedAt S' u ↔ OwedAt B.s u) := by
    intro S' hS u _
    unfold OwedAt
    rw [hS]
  have distinctSet : ∀ X : Task, X.id = T'.id → ((B.s.tasks.set i X).map (·.id)).Nodup := fun X hX => by
    rw [map_id_set (hidB.trans hX.symm)]
    exact hd
  -- the hold of a retro
  by_cases hh : (retroHoldOf B.s T').snd = true
  · obtain ⟨hs, -⟩ := hHold hh
    subst hs
    refine entered_quiet (frame _ _ (by rfl) rfl rfl rfl (unchangedOwed _ rfl)) ?_ hsnap hap
      (notRunning _ _ heldForChildren_ne_running)
    show EntryAgents B.s.runningAgents (heldRetroAgents _ _) T'.id
    rcases heldRetroAgents_cases _ _ with h | ⟨v, hv, h⟩
    · rw [h]; exact Or.inl hleft
    · rw [h]; exact Or.inr ⟨v, hv, by rw [hleft]⟩
  have hh' : (retroHoldOf B.s T').snd = false := by simpa using hh
  -- a wait for the children
  by_cases hc : childrenHold B T' ended.phase = true
  · obtain ⟨hs, -⟩ := hChildren hh' hc
    subst hs
    exact entered_quiet (frame _ _ (by rfl) rfl rfl rfl (unchangedOwed _ rfl)) (Or.inl (by simp only; rw [hleft]))
      hsnap hap (notRunning _ _ awaitingChildren_ne_running)
  have hc' : childrenHold B T' ended.phase = false := by simpa using hc
  -- an acceptance
  by_cases ha : (stepAt T' T'.«at»).fst.phase = Accepting
  · obtain ⟨hs, -⟩ := hAcc hh' hc' ha
    subst hs
    exact entered_quiet (frame _ _ (by rfl) rfl rfl rfl (unchangedOwed _ rfl)) (Or.inl (by simp only; rw [hleft]))
      hsnap hap (fun h => h.2.2.2.2.2.2 ha)
  -- the agent is busy: the task waits for it
  let waiting : Task := if HoldPoint T' then { T' with retroHeldTold := [] } else T'
  have hwid : waiting.id = T'.id := by simp only [waiting]; split <;> rfl
  have hwat : waiting.«at» = T'.«at» := by simp only [waiting]; split <;> rfl
  have hwline : waiting.line = T'.line := by simp only [waiting]; split <;> rfl
  have hwstep : stepAt waiting waiting.«at» = stepAt T' T'.«at» := by simp only [waiting]; split <;> rfl
  have hwor : waiting.ownersRetro = T'.ownersRetro := by simp only [waiting]; split <;> rfl
  have hwstate : waiting.state = T'.state := by simp only [waiting]; split <;> rfl
  have hwheld : waiting.agentHeldByChildren = T'.agentHeldByChildren := by simp only [waiting]; split <;> rfl
  let working : State := { B.s with tasks := B.s.tasks.set i waiting }
  by_cases hb : AgentBusy working T' (stepAt T' T'.«at»).fst (claimOf working T' T'.«at»)
  · obtain ⟨hs, -⟩ := hBusy hh' hc' ha hb
    subst hs
    refine entered_quiet (frame _ _ (by exact hwid) rfl rfl rfl
      (owedFilter _ (fun o : Owed => o.task == T'.id && o.place == T'.«at» && o.role == (stepAt T' T'.«at»).fst.role)
        (fun o h => by simp only [Bool.and_eq_true, beq_iff_eq] at h; exact h.1.1) [] (by simp)
        (by rw [List.append_nil]))) (Or.inl (by simp only; rw [hleft])) hsnap hap ?_
    rintro ⟨⟨-, -, hw | ⟨o, ho, hot, hop, hor⟩⟩, -⟩
    · simp only at hw
      exact absurd hw (by decide)
    · simp only [List.mem_filter, Bool.not_eq_true'] at ho
      have hor' : o.role = (stepAt T' T'.«at»).fst.role := by rw [hor]; show (stepAt waiting waiting.«at»).1.role = _; rw [hwstep]
      have hot' : o.task = T'.id := by rw [hot]; exact hwid
      have hop' : o.place = T'.«at» := by rw [hop]; exact hwat
      rw [hot', hop', hor'] at ho
      simp at ho
  have mOwed : ∀ o : Owed, (o.task == T'.id && o.place == T'.«at» && o.role == (stepAt T' T'.«at»).fst.role) = true →
      o.task = T'.id := fun o h => by simp only [Bool.and_eq_true, beq_iff_eq] at h; exact h.1.1
  -- a merge the move takes, no stale step owed again (`takesMergeNow`, LEGION 2026-12-18 16:27Z)
  by_cases htk : ((stepAt T' T'.«at»).fst.phase == Merging && takesMergeNow working waiting) = true
  · obtain ⟨hs, -⟩ := hTake hh' hc' ha hb htk
    subst hs
    exact entered_quiet (frame _ _ (by exact hwid) rfl rfl rfl (owedFilter _ _ mOwed [] (by simp)
      (by rw [List.append_nil]))) (Or.inl (by simp only; rw [hleft])) hsnap hap
      (notRunning _ _ verifying_ne_running)
  have htk' : ((stepAt T' T'.«at»).fst.phase == Merging && takesMergeNow working waiting) = false := by
    simpa using htk
  -- a merge already made into the issue's base
  by_cases hmb : ((stepAt T' T'.«at»).fst.phase == Merging && waiting.pullState == PullRequestMerged &&
      waiting.pullMergedIntoIssueBase) = true
  · -- what follows the entry of a merge runs after it (R1, `AfterOutput`)
    refine afterOutput_inv (hBase hh' hc' ha hb htk' hmb) fun E hs => ?_
    suffices key : RunningSnapshot E ∧ OccupantsApart E from
      ⟨key.1, key.2, by rw [hs]; exact distinctSet waiting hwid⟩
    rw [hs]
    refine entered_quiet (frame _ _ (by exact hwid) rfl rfl rfl (owedFilter _ _ mOwed [] (by simp)
      (by rw [List.append_nil]))) (Or.inl (by simp only; rw [hleft])) hsnap hap ?_
    rintro ⟨-, -, -, -, -, hm, -⟩
    simp only [Bool.and_eq_true, beq_iff_eq] at hmb
    exact hm (by rw [hwstep]; exact hmb.1.1)
  have hmb' : ((stepAt T' T'.«at»).fst.phase == Merging && waiting.pullState == PullRequestMerged &&
      waiting.pullMergedIntoIssueBase) = false := by simpa using hmb
  -- the start owed at once, then what follows the entry of a merge (R1, `AfterOutput`)
  refine afterOutput_inv (hReady hh' hc' ha hb htk' hmb') fun S hs => ?_
  suffices key : RunningSnapshot S ∧ OccupantsApart S from
    ⟨key.1, key.2, by rw [hs]; exact distinctSet waiting hwid⟩
  have hSarch : S.ownArchitect = B.s.ownArchitect := by rw [hs]
  have hSk : S.runningAgentsKnown = B.s.runningAgentsKnown := by rw [hs]
  have hSt : S.tasks = B.s.tasks.set i waiting := by rw [hs]
  have hRS : S.runningAgents = startedAgents { B.s with runningAgents := leftAgents B.s T'.id } T'
      (stepAt T' T'.«at»).fst (claimOf working T' T'.«at») := by rw [hs]
  have hclaimS : claimOf S waiting waiting.«at» = claimOf working T' T'.«at» := by
    unfold claimOf
    rw [hwstep, hwor, hSarch]
  obtain ⟨extra, hSo, hx⟩ : ∃ extra : List Owed,
      S.owed = B.s.owed.filter (fun o => !(o.task == T'.id && o.place == T'.«at» &&
        o.role == (stepAt T' T'.«at»).fst.role)) ++ extra ∧ ∀ o ∈ extra, o.task = T'.id :=
    ⟨_, by rw [hs], by simp⟩
  have hF := frame _ waiting (by exact hwid) hSt hSk hSarch (owedFilter _ _ mOwed extra hx hSo)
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
    have hra : S.runningAgents = put (forgotten B.s.runningAgents T'.id) vOcc byTask := by
      rw [hRS]
      unfold startedAgents
      rw [ite_eq_left ⟨hk, hidne, hcne, howner, hmerge⟩, hI, hleft]
    have hsorted' : (put (forgotten B.s.runningAgents T'.id) vOcc byTask).Pairwise (fun a b => a.task < b.task) :=
      put_pairwise_task (hsnap.2.1.sublist (forgotten_sublist _ _)) _
    have hcl : I.claim ≠ "" := by
      have := startIdentity_claim_ne ({ B.s with runningAgents := leftAgents B.s T'.id } : State) T'
        (stepAt T' T'.«at»).fst hcne
      rwa [hI] at this
    refine entered_started hF (v := vOcc) rfl hra rfl ?_ ?_ hsnap hap
    · -- the occupant holds the agent the start runs as
      unfold agentOf
      rw [hwstep, hclaimS]
      unfold startIdentity
      rw [hSk, hk, hra]
      simp only [Bool.not_true, Bool.false_eq_true, ↓reduceIte]
      rw [find?_unique hsorted' (mem_put_self _ _ _)
        (p := fun o => o.task == waiting.id && o.place == waiting.«at» && o.claimAgent != "")
        (by simp only [vOcc, hwid, hwat, beq_self_eq_true, Bool.true_and, bne_iff_ne, ne_eq]; exact hcl)
        (fun y hy => by simp only [Bool.and_eq_true, beq_iff_eq] at hy; exact hy.1.1.trans hwid)]
      exact ⟨rfl, rfl⟩
    · -- the busy read found the agent free
      intro b hb' hbt hbc
      cases hm' : agentsMatch I ⟨b.agent, b.claimAgent⟩
      · rfl
      · exfalso
        apply hb
        refine ⟨hidne, hcne, hmerge, howner, Or.inl ?_⟩
        unfold RunsUnder
        rw [ite_eq_left hk]
        exact ⟨b, hb', hbt, hbc, (sameAgent_iff _ _).2 hm'⟩
  · -- the step reserves no agent: no occupant is put in
    refine entered_quiet hF (Or.inl ?_) hsnap hap ?_
    · rw [hRS]
      unfold startedAgents
      rw [ite_eq_right (fun h => hcond h), hleft]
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
this core, so this says nothing of a merger's agent (`MergerHandOff`, `StartAgentExclusive.lean`). -/
def StepKeepsOneLiveStart (stepFn : State → Event → State × List Effect) : Prop :=
  ∀ (s : State) (e : Event), AgentInv s → OneLiveStartPerAgent (stepFn s e).1

/-! ## A late report behind its role's entry (rule 8c, "HANDOFF_STALE_ENTRY")

LEGION's decision of 2026-12-16 16:31Z: the branch sends the run's entry again only where the run's task runs at the
run's place and waits for nothing (`freeTaskAt`); a task in any wait gets the refusal alone, and the release of its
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
/-- info: 'Workflow.StaleEntry.stale_entry_waiting_refused' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms StaleEntry.stale_entry_waiting_refused
/-- info: 'Workflow.StaleEntry.stale_entry_attestation_refused' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms StaleEntry.stale_entry_attestation_refused
/-- info: 'Workflow.StaleEntry.stale_entry_children_refused' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms StaleEntry.stale_entry_children_refused
/-- info: 'Workflow.StaleEntry.stale_entry_running_reowes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms StaleEntry.stale_entry_running_reowes

end Workflow
