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

set_option linter.unusedSimpArgs false

/-! ## The words, with the tasks a step has not yet decided -/

/-- The core owes `t` a start at its place and role. -/
def OwedAt (s : State) (t : Task) : Prop :=
  ∃ o ∈ s.owed, o.task = t.id ∧ o.place = t.«at» ∧ o.role = (stepAt t t.«at»).1.role

theorem liveTask_iff (s : State) (t : Task) :
    LiveTask s t ↔ t.state = TaskRunning ∧ t.agentHeldByChildren = false ∧
      (grouped t = true → tookReport t t.«at» = false) ∧ ((t.wait = "" ∧ ¬ WaitsAt s t) ∨ OwedAt s t) := Iff.rfl

/-- The loader's contract, but for the tasks of `xs`: a step entering a task has ended its old start and not yet
recorded its new one. Every occupant of another task is a row the loader may record, and stands; every held start is
the core's own. -/
def SnapshotBut (s : State) (xs : List String) : Prop :=
  s.runningAgentsKnown = true ∧ s.runningAgents.Pairwise OccBefore ∧
    (∀ t ∈ s.tasks, t.id ∉ xs → LiveTask s t → Reserves s t →
      ∃ a ∈ s.runningAgents, a.task = t.id ∧ a.place = t.«at» ∧ a.childrenHeld = false ∧ Occupies a (agentOf s t)) ∧
    (∀ a ∈ s.runningAgents, a.task ∉ xs → RecordedRow s a) ∧ (∀ a ∈ s.runningAgents, a.task ∉ xs → Stands s a) ∧
    HeldStartsOwned s

/-- The occupants of live keys apart, but for pairs with a task of `xs`. -/
def ApartBut (s : State) (xs : List String) : Prop :=
  ∀ a ∈ s.runningAgents, ∀ b ∈ s.runningAgents, (a.task, a.place) ≠ (b.task, b.place) → a.task ∉ xs → b.task ∉ xs →
    a.childrenHeld = false → b.childrenHeld = false → LiveKeyId s a.task a.place → LiveKeyId s b.task b.place →
      agentsMatch ⟨a.agent, a.claimAgent⟩ ⟨b.agent, b.claimAgent⟩ = false

theorem snapshotBut_of {s : State} (h : RunningSnapshot s) (xs : List String) : SnapshotBut s xs :=
  ⟨h.1, h.2.1, fun t ht _ hl hr => h.2.2.1 t ht hl hr, fun a ha _ => h.rows a ha, fun a ha _ => h.stands a ha,
    h.owned⟩

theorem apartBut_of' {s : State} (h : OccupantsApart s) (xs : List String) : ApartBut s xs :=
  fun a ha b hb hab _ _ hac hbc hla hlb => h a ha b hb hab hac hbc hla hlb

theorem snapshot_of_nil {s : State} (h : SnapshotBut s []) : RunningSnapshot s :=
  ⟨h.1, h.2.1, fun t ht hl hr => h.2.2.1 t ht (by simp) hl hr, fun a ha => h.2.2.2.1 a ha (by simp),
    fun a ha => h.2.2.2.2.1 a ha (by simp), h.2.2.2.2.2⟩

theorem apart_of_nil {s : State} (h : ApartBut s []) : OccupantsApart s :=
  fun a ha b hb hab hac hbc hla hlb => h a ha b hb hab (by simp) (by simp) hac hbc hla hlb

/-! ## The rows the loader may record, carried through a step that keeps every task but one

`RowFrame` and its lemmas stand in `StartAgentExclusive.lean`, which the hand-off proofs share. -/

theorem RowFrame.owedAt {B S : State} {x : String} (F : RowFrame B S x) {u : Task} (hux : u.id ≠ x) :
    OwedAt S u ↔ OwedAt B u := by
  unfold OwedAt
  constructor
  · rintro ⟨o, ho, h1, h2, h3⟩
    exact ⟨o, (F.owed o (h1 ▸ hux)).1 ho, h1, h2, h3⟩
  · rintro ⟨o, ho, h1, h2, h3⟩
    exact ⟨o, (F.owed o (h1 ▸ hux)).2 ho, h1, h2, h3⟩


namespace StartAgentStep

/-! ## The shape every entry leaves -/

/-- What an entry of the task of id `x`, put as `X` at index `i`, leaves of everything but its own occupants: the
other tasks, their owed starts, open runs and held starts, the generation, the agents known and the architect are the
input's, the wait on children becomes no other task's, and the running agents are the input's with `x`'s occupants
forgotten, then perhaps some of `x` put in. -/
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
  gen : S.generation = B.generation
  owedAll : ∀ o : Owed, o.task ≠ x → (o ∈ S.owed ↔ o ∈ B.owed)
  runs : ∀ r : OpenRun, r.task ≠ x → (r ∈ S.openRuns ↔ r ∈ B.openRuns)
  child : ∀ u : Task, u.id ≠ x → B.childrenWait.owner ≠ u.id → S.childrenWait.owner ≠ u.id

theorem EntryFrame.keep {B S : State} {i : Nat} {x : String} {X : Task} (F : EntryFrame B S i x X) {u : Task}
    (hu : u ∈ B.tasks) (hux : u.id ≠ x) : u ∈ S.tasks := by
  rw [F.tasks]
  obtain ⟨j, hj, hju⟩ := List.mem_iff_getElem.1 hu
  have hji : j ≠ i := by
    rintro rfl
    apply hux
    rw [← F.indexId, List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hj, Option.getD_some, hju]
  exact List.mem_iff_getElem.2 ⟨j, by simpa using hj, by rw [List.getElem_set_ne (Ne.symm hji)]; exact hju⟩

theorem EntryFrame.rowFrame {B S : State} {i : Nat} {x : String} {X : Task} (F : EntryFrame B S i x X) :
    RowFrame B S x :=
  ⟨fun _ hu hux => F.keep hu hux, F.arch, F.gen, F.owedAll, F.runs, F.waits, F.valid, F.child⟩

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

theorem EntryFrame.liveKeyId {B S : State} {i : Nat} {x : String} {X : Task} (F : EntryFrame B S i x X)
    {z : String} {p : Int64} (hz : z ≠ x) (h : LiveKeyId S z p) : LiveKeyId B z p := by
  obtain ⟨u, hu, huz, hk, hr⟩ := h
  have hux : u.id ≠ x := huz ▸ hz
  exact ⟨u, F.other hu hux, huz, (F.rowFrame.liveKey hux p).1 hk, (F.rowFrame.reservesAt u p).1 hr⟩

/-- Every entry keeps the contract and the occupants of live keys apart, from a state where they hold but for the
entering task, given what the entry leaves of that task's own occupants: an occupant at its place where it is a live
start that reserves an agent, every occupant of it a row the loader may record that stands, and every one of them that
is a live key apart from every other live key, the task's other members' among them. -/
theorem entered_keeps {B S : State} {i : Nat} {x : String} {X : Task} (F : EntryFrame B S i x X)
    (hE : EntryAgents B.runningAgents S.runningAgents x) (hsnap : SnapshotBut B [x]) (hap : ApartBut B [x])
    (hfwd : LiveTask S X → Reserves S X → ∃ a ∈ S.runningAgents, a.task = x ∧ a.place = X.«at» ∧
      a.childrenHeld = false ∧ Occupies a (agentOf S X))
    (hrows : ∀ a ∈ S.runningAgents, a.task = x → RecordedRow S a)
    (hstands : ∀ a ∈ S.runningAgents, a.task = x → Stands S a) (hown : HeldStartsOwned S)
    (hfree : ∀ v ∈ S.runningAgents, v.task = x → v.childrenHeld = false → LiveKeyId S x v.place →
      ∀ b ∈ S.runningAgents, (v.task, v.place) ≠ (b.task, b.place) → b.childrenHeld = false →
        LiveKeyId S b.task b.place → agentsMatch ⟨v.agent, v.claimAgent⟩ ⟨b.agent, b.claimAgent⟩ = false) :
    RunningSnapshot S ∧ OccupantsApart S := by
  obtain ⟨hk, hsorted, hcov, hrec, hst, -⟩ := hsnap
  refine ⟨⟨by rw [F.known]; exact hk, hE.sorted hsorted, ?_, ?_, ?_, hown⟩, ?_⟩
  · intro u hu hlu hru
    by_cases hux : u.id = x
    · have huX : u = X := F.same hu hux
      rw [huX] at hlu hru ⊢
      obtain ⟨a, ha, hat, hap, hac, hao⟩ := hfwd hlu hru
      exact ⟨a, ha, hat.trans F.putId.symm, hap, hac, hao⟩
    · obtain ⟨a, ha, hat, hap, hac, hao⟩ :=
        hcov u (F.other hu hux) (by simpa using hux) ((F.live hux).1 hlu) ((F.reserves u).1 hru)
      exact ⟨a, hE.keep ha (by rw [hat]; exact hux), hat, hap, hac, by rw [F.agent hE hux]; exact hao⟩
  · intro a ha
    by_cases hax : a.task = x
    · exact hrows a ha hax
    · exact F.rowFrame.recorded hax (hrec a (hE.mem ha hax) (by simpa using hax))
  · intro a ha
    by_cases hax : a.task = x
    · exact hstands a ha hax
    · exact F.rowFrame.stands hax (hst a (hE.mem ha hax) (by simpa using hax))
  · intro a ha b hb hab hac hbc hla hlb
    by_cases hax : a.task = x
    · exact hfree a ha hax hac (by rw [← hax]; exact hla) b hb hab hbc hlb
    · by_cases hbx : b.task = x
      · rw [agentsMatch_comm]
        exact hfree b hb hbx hbc (by rw [← hbx]; exact hlb) a ha (fun h => hab h.symm) hac hla
      · exact hap a (hE.mem ha hax) b (hE.mem hb hbx) hab (by simpa using hax) (by simpa using hbx) hac hbc
          (F.liveKeyId hax hla) (F.liveKeyId hbx hlb)

/-- An entry that leaves its task no live start at its place, and no occupant of it a live key, keeps the contract and
the occupants apart, where every occupant of the task it leaves is a row the loader may record that stands. -/
theorem entered_quiet {B S : State} {i : Nat} {x : String} {X : Task} (F : EntryFrame B S i x X)
    (hR : EntryAgents B.runningAgents S.runningAgents x) (hsnap : SnapshotBut B [x]) (hap : ApartBut B [x])
    (hX : ¬ (LiveTask S X ∧ Reserves S X)) (hrows : ∀ a ∈ S.runningAgents, a.task = x → RecordedRow S a)
    (hstands : ∀ a ∈ S.runningAgents, a.task = x → Stands S a) (hown : HeldStartsOwned S)
    (hnolive : ∀ a ∈ S.runningAgents, a.task = x → ¬ LiveKeyId S x a.place) :
    RunningSnapshot S ∧ OccupantsApart S :=
  entered_keeps F hR hsnap hap (fun hl hr => absurd ⟨hl, hr⟩ hX) hrows hstands hown
    (fun v hv hvx _ hlv => absurd hlv (hnolive v hv hvx))

/-- `entered_quiet` where the entry leaves its task no occupant at all. -/
theorem entered_quiet_none {B S : State} {i : Nat} {x : String} {X : Task} (F : EntryFrame B S i x X)
    (hR : EntryAgents B.runningAgents S.runningAgents x) (hsnap : SnapshotBut B [x]) (hap : ApartBut B [x])
    (hX : ¬ (LiveTask S X ∧ Reserves S X)) (hnone : ∀ a ∈ S.runningAgents, a.task ≠ x) (hown : HeldStartsOwned S) :
    RunningSnapshot S ∧ OccupantsApart S :=
  entered_quiet F hR hsnap hap hX (fun a ha hax => absurd hax (hnone a ha)) (fun a ha hax => absurd hax (hnone a ha))
    hown (fun a ha hax => absurd hax (hnone a ha))

/-- An entry that starts its task keeps the contract and the occupants apart, where the one occupant of the task it
leaves stands at the task's place, holds the agent the start runs as, is a row the loader may record that stands, and
shares its agent with no other task's occupant not held by its children. -/
theorem entered_started {B S : State} {i : Nat} {x : String} {X : Task} (F : EntryFrame B S i x X) {v : AgentOccupant}
    (hv : v.task = x) (hvp : v.place = X.«at») (hE : EntryAgents B.runningAgents S.runningAgents x)
    (hvmem : v ∈ S.runningAgents) (hvc : v.childrenHeld = false) (hvo : Occupies v (agentOf S X))
    (hfree : ∀ b ∈ B.runningAgents, b.task ≠ x → b.childrenHeld = false →
      agentsMatch ⟨v.agent, v.claimAgent⟩ ⟨b.agent, b.claimAgent⟩ = false)
    (hsnap : SnapshotBut B [x]) (hap : ApartBut B [x]) (hvrow : RecordedRow S v) (hvst : Stands S v)
    (hown : HeldStartsOwned S)
    (honlyv : ∀ y ∈ S.runningAgents, y.task = x → y = v) : RunningSnapshot S ∧ OccupantsApart S :=
  entered_keeps F hE hsnap hap (fun _ _ => ⟨v, hvmem, hv, hvp, hvc, hvo⟩)
    (fun a ha hax => by rw [honlyv a ha hax]; exact hvrow)
    (fun a ha hax => by rw [honlyv a ha hax]; exact hvst) hown
    (fun w hw hwx _ _ b hb hwb hbc _ => by
      have hwv : w = v := honlyv w hw hwx
      have hbx : b.task ≠ x := fun hbx => hwb (by rw [hwv, honlyv b hb hbx])
      rw [hwv]
      exact hfree b (hE.mem hb hbx) hbx hbc)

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
input's, the tasks keep their ids, every task that is a live start reserving an agent after it was one before, with
the line, place and owner's retro its agent is read from, every member's live key after it was one before, and every
occupant that was a row the loader may record, or stood, is one after, or stands. -/
structure Calm (X Y : State) : Prop where
  known : Y.runningAgentsKnown = X.runningAgentsKnown
  arch : Y.ownArchitect = X.ownArchitect
  agents : Y.runningAgents = X.runningAgents
  ids : Y.tasks.map (·.id) = X.tasks.map (·.id)
  live : ∀ u ∈ Y.tasks, LiveTask Y u → Reserves Y u → ∃ u0 ∈ X.tasks, u0.id = u.id ∧ u0.line = u.line ∧
    u0.«at» = u.«at» ∧ u0.ownersRetro = u.ownersRetro ∧ LiveTask X u0
  members : ∀ u ∈ Y.tasks, ∀ p, MemberLive Y u p → ReservesAt Y u p → ∃ u0 ∈ X.tasks, u0.id = u.id ∧
    u0.line = u.line ∧ u0.ownersRetro = u.ownersRetro ∧ MemberLive X u0 p
  rows : ∀ a ∈ X.runningAgents, RecordedRow X a → RecordedRow Y a
  stands : ∀ a ∈ X.runningAgents, Stands X a → Stands Y a
  owned : HeldStartsOwned X → HeldStartsOwned Y

theorem Calm.refl (X : State) : Calm X X :=
  ⟨rfl, rfl, rfl, rfl, fun u hu hl _ => ⟨u, hu, rfl, rfl, rfl, rfl, hl⟩, fun u hu _ hm _ => ⟨u, hu, rfl, rfl, rfl, hm⟩,
    fun _ _ h => h, fun _ _ h => h, id⟩

/-- The facts a task carries to its earlier self under a calm change. -/
theorem Calm.reserves {X Y : State} (h : Calm X Y) {u u0 : Task} (i0 : u0.id = u.id) (l0 : u0.line = u.line)
    (a0 : u0.«at» = u.«at») (o0 : u0.ownersRetro = u.ownersRetro) : Reserves Y u ↔ Reserves X u0 := by
  have hs : stepAt u0 u0.«at» = stepAt u u.«at» := by unfold stepAt; rw [l0, a0]
  have hc : claimOf X u0 u0.«at» = claimOf Y u u.«at» := by unfold claimOf; rw [hs, o0, h.arch]
  unfold Reserves
  rw [hs, hc, i0]

theorem Calm.reservesAt {X Y : State} (h : Calm X Y) {u u0 : Task} (i0 : u0.id = u.id) (l0 : u0.line = u.line)
    (o0 : u0.ownersRetro = u.ownersRetro) (p : Int64) : ReservesAt Y u p ↔ ReservesAt X u0 p := by
  have hs : stepAt u0 p = stepAt u p := by unfold stepAt; rw [l0]
  have hc : claimOf X u0 p = claimOf Y u p := by unfold claimOf; rw [hs, o0, h.arch]
  unfold ReservesAt
  rw [hs, hc, i0]

theorem Calm.trans {X Y Z : State} (h1 : Calm X Y) (h2 : Calm Y Z) : Calm X Z := by
  refine ⟨h2.known.trans h1.known, h2.arch.trans h1.arch, h2.agents.trans h1.agents, h2.ids.trans h1.ids, ?_, ?_,
    fun a ha hX => h2.rows a (by rw [h1.agents]; exact ha) (h1.rows a ha hX),
    fun a ha hX => h2.stands a (by rw [h1.agents]; exact ha) (h1.stands a ha hX), fun h => h2.owned (h1.owned h)⟩
  · intro u hu hl hr
    obtain ⟨u1, hu1, i1, l1, a1, o1, hl1⟩ := h2.live u hu hl hr
    obtain ⟨u0, hu0, i0, l0, a0, o0, hl0⟩ := h1.live u1 hu1 hl1 ((h2.reserves i1 l1 a1 o1).1 hr)
    exact ⟨u0, hu0, i0.trans i1, l0.trans l1, a0.trans a1, o0.trans o1, hl0⟩
  · intro u hu p hm hr
    obtain ⟨u1, hu1, i1, l1, o1, hm1⟩ := h2.members u hu p hm hr
    obtain ⟨u0, hu0, i0, l0, o0, hm0⟩ := h1.members u1 hu1 p hm1 ((h2.reservesAt i1 l1 o1 p).1 hr)
    exact ⟨u0, hu0, i0.trans i1, l0.trans l1, o0.trans o1, hm0⟩

theorem Calm.agent {X Y : State} (h : Calm X Y) {u u0 : Task} (i0 : u0.id = u.id) (l0 : u0.line = u.line)
    (a0 : u0.«at» = u.«at») (o0 : u0.ownersRetro = u.ownersRetro) : agentOf Y u = agentOf X u0 := by
  have hs : stepAt u0 u0.«at» = stepAt u u.«at» := by unfold stepAt; rw [l0, a0]
  have hc : claimOf X u0 u0.«at» = claimOf Y u u.«at» := by unfold claimOf; rw [hs, o0, h.arch]
  unfold agentOf startIdentity
  rw [← hs, ← hc, h.known, h.agents, i0, a0]

/-- A live key after a calm change was one before, of the task's earlier self. -/
theorem Calm.liveKeyId {X Y : State} (hc : Calm X Y) {z : String} {p : Int64} (h : LiveKeyId Y z p) :
    LiveKeyId X z p := by
  obtain ⟨u, hu, huz, hk, hr⟩ := h
  rcases hk with ⟨hp, hl⟩ | hm
  · obtain ⟨u0, hu0, i0, l0, a0, o0, hl0⟩ := hc.live u hu hl (by rw [reserves_iff_at, ← hp]; exact hr)
    exact ⟨u0, hu0, i0.trans huz, Or.inl ⟨hp.trans a0.symm, hl0⟩, (hc.reservesAt i0 l0 o0 p).1 hr⟩
  · obtain ⟨u0, hu0, i0, l0, o0, hm0⟩ := hc.members u hu p hm hr
    exact ⟨u0, hu0, i0.trans huz, Or.inr hm0, (hc.reservesAt i0 l0 o0 p).1 hr⟩

/-- A calm change keeps the invariant, but for the tasks of `xs` where the input left them out. -/
theorem calm_keeps_but {X Y : State} {xs : List String} (hc : Calm X Y) (hsnap : SnapshotBut X xs)
    (hap : ApartBut X xs) (hd : C5Frames.DistinctTasks X) :
    SnapshotBut Y xs ∧ ApartBut Y xs ∧ C5Frames.DistinctTasks Y := by
  obtain ⟨hk, hsorted, hcov, hrec, hst, hown⟩ := hsnap
  refine ⟨⟨by rw [hc.known]; exact hk, by rw [hc.agents]; exact hsorted, ?_, ?_, ?_, hc.owned hown⟩, ?_, ?_⟩
  · intro u hu hux hl hr
    obtain ⟨u0, hu0, i0, l0, a0, o0, hl0⟩ := hc.live u hu hl hr
    obtain ⟨a, ha, hat, hap, hac, hao⟩ :=
      hcov u0 hu0 (by rw [i0]; exact hux) hl0 ((hc.reserves i0 l0 a0 o0).1 hr)
    exact ⟨a, by rw [hc.agents]; exact ha, hat.trans i0, hap.trans a0, hac, by rw [hc.agent i0 l0 a0 o0]; exact hao⟩
  · intro a ha hax
    rw [hc.agents] at ha
    exact hc.rows a ha (hrec a ha hax)
  · intro a ha hax
    rw [hc.agents] at ha
    exact hc.stands a ha (hst a ha hax)
  · intro a ha b hb hab hax hbx hac hbc hla hlb
    rw [hc.agents] at ha hb
    exact hap a ha b hb hab hax hbx hac hbc (hc.liveKeyId hla) (hc.liveKeyId hlb)
  · unfold C5Frames.DistinctTasks
    rw [hc.ids]
    exact hd

theorem calm_keeps {X Y : State} (hc : Calm X Y) (h : AgentInv X) : AgentInv Y := by
  obtain ⟨h1, h2, h3⟩ := calm_keeps_but hc (snapshotBut_of h.1 []) (apartBut_of' h.2.1 []) h.2.2
  exact ⟨snapshot_of_nil h1, apart_of_nil h2, h3⟩

theorem calm_keeps_but' {X Y : State} {x : String} (hc : Calm X Y) (h : AgentInvBut X x) : AgentInvBut Y x :=
  calm_keeps_but hc h.1 h.2.1 h.2.2

/-- A change that keeps the tasks, the occupants, the agents known, the architect and the generation, owes no task
that was not owed, opens no run, keeps every task's held start at its place held, keeps every recorded row recorded
and every standing occupant standing, and keeps every held start the core's own, is calm. -/
theorem calm_of_tasks {X Y : State} (ht : Y.tasks = X.tasks) (hk : Y.runningAgentsKnown = X.runningAgentsKnown)
    (ha : Y.ownArchitect = X.ownArchitect) (hr : Y.runningAgents = X.runningAgents)
    (ho : ∀ o ∈ Y.owed, o ∈ X.owed) (hw : ∀ u ∈ X.tasks, WaitsAt X u → WaitsAt Y u)
    (hg : Y.generation = X.generation) (hru : ∀ r ∈ Y.openRuns, r ∈ X.openRuns)
    (hrows : ∀ a ∈ X.runningAgents, RecordedRow X a → RecordedRow Y a)
    (hst : ∀ a ∈ X.runningAgents, Stands X a → Stands Y a) (hown : HeldStartsOwned X → HeldStartsOwned Y) :
    Calm X Y := by
  refine ⟨hk, ha, hr, by rw [ht], fun u hu hl _ => ⟨u, by rw [← ht]; exact hu, rfl, rfl, rfl, rfl, ?_⟩,
    fun u hu p hm _ => ⟨u, by rw [← ht]; exact hu, rfl, rfl, rfl, ?_⟩, hrows, hst, hown⟩
  · obtain ⟨h1, h2, h3, h4⟩ := hl
    refine ⟨h1, h2, h3, ?_⟩
    rcases h4 with ⟨h4, h5⟩ | ⟨o, hoY, h5⟩
    · exact Or.inl ⟨h4, fun hX => h5 (hw u (by rw [← ht]; exact hu) hX)⟩
    · exact Or.inr ⟨o, ho o hoY, h5⟩
  · obtain ⟨h1, h2, h3, h4⟩ := hm
    refine ⟨h1, h2, h3, ?_⟩
    rcases h4 with ⟨r, hrY, r1, r2, r3⟩ | ⟨o, hoY, o1, o2⟩
    · exact Or.inl ⟨r, hru r hrY, r1, by rw [r2, hg], r3⟩
    · exact Or.inr ⟨o, ho o hoY, o1, o2⟩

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

/-- `heldRetroAgents` puts in at most one occupant, of its task at its place, not held by its children. -/
theorem heldRetroAgents_occ (s : State) (t : Task) :
    heldRetroAgents s t = s.runningAgents ∨
      ∃ v : AgentOccupant, heldRetroAgents s t = put s.runningAgents v byTaskPlace ∧ v.task = t.id ∧
        v.place = t.«at» ∧ v.childrenHeld = false := by
  unfold heldRetroAgents
  split
  · unfold startedAgents
    split
    · exact Or.inr ⟨_, rfl, rfl, rfl, rfl⟩
    · exact Or.inl rfl
  · exact Or.inl rfl

/-- Where no occupant of `t`'s task stands at `t`'s place, a start of `t` runs as its line names it. -/
theorem startIdentity_fresh {s : State} {t : Task}
    (hn : ∀ y ∈ s.runningAgents, y.task = t.id → y.place ≠ t.«at») (step : LineStep) (claim : String) :
    startIdentity s t step claim = agentOfStep step claim := by
  unfold startIdentity
  split
  · rfl
  · have : s.runningAgents.find? (fun o => o.task == t.id && o.place == t.«at» && o.claimAgent != "") = none := by
      rw [List.find?_eq_none]
      intro y hy
      by_cases hyt : y.task = t.id
      · have h0 : (y.place == t.«at») = false := by simpa using hn y hy hyt
        simp only [h0, Bool.and_false, Bool.false_and, Bool.false_eq_true, not_false_eq_true]
      · have h0 : (y.task == t.id) = false := by simpa using hyt
        simp only [h0, Bool.false_and, Bool.false_eq_true, not_false_eq_true]
    rw [this]

/-- A step that names a claim stands at a place of its line. -/
theorem stepAt_ok_of_claim {s : State} {t : Task} {p : Int64} (h : claimOf s t p ≠ "") : (stepAt t p).2 = true := by
  cases hok : (stepAt t p).2
  · exfalso
    apply h
    have hst : stepAt t p = (default, false) := by
      revert hok
      unfold stepAt
      split <;> intro hok <;> first | rfl | simp at hok
    have hd : ((default : LineStep).phase == Retro) = false := by decide
    have hc : (default : LineStep).claim = "" := rfl
    unfold claimOf
    rw [hst]
    simp [hd, hc]
  · rfl

theorem heldForChildren_ne_held : TaskHeldForChildren ≠ TaskHeld := by
  unfold TaskHeldForChildren TaskHeld; decide

/-- A task held for its children is no live key at any place: it neither runs nor stands in a group. -/
theorem notLive_of_heldForChildren {s : State} {t : Task} (h : t.state = TaskHeldForChildren) (p : Int64) :
    ¬ LiveKey s t p := by
  rintro (⟨-, hl⟩ | ⟨-, hm, -, -⟩)
  · exact heldForChildren_ne_running (h.symm.trans hl.1)
  · rcases (memberStanding_parts hm).1 with h1 | h1
    · exact heldForChildren_ne_running (h.symm.trans h1)
    · exact heldForChildren_ne_held (h.symm.trans h1)

/-- The task an entry writes stands in the tasks it leaves. -/
theorem EntryFrame.put_mem {B S : State} {i : Nat} {x : String} {X : Task} (F : EntryFrame B S i x X) :
    X ∈ S.tasks := by
  rw [F.tasks]
  have hl : i < (B.tasks.set i X).length := by simpa using F.index
  have he : (B.tasks.set i X)[i]'hl = X := by simp
  exact he ▸ List.getElem_mem hl

/-- A queue that holds only held starts of another queue holds only the core's own where that one does. -/
theorem owned_of_sub {a b : State} (h : ∀ w ∈ b.agentWaiters, w ∈ a.agentWaiters) (ha : HeldStartsOwned a) :
    HeldStartsOwned b := by
  intro w hw
  exact ha w (h w hw)

/-- Steps that mint their ids one after another from a last id at or above 0, with no wrap, leave every held start the
core's own where it was before: each held start after has an earlier one's episode, or a minted id. -/
theorem owned_of_mints {a b : Stepping} (hM : Rows.EnterExact.Mints a b) (ha : HeldStartsOwned a.s)
    (h0 : 0 ≤ a.s.lastEffect.toInt)
    (hb : a.s.lastEffect.toInt + ((b.effects.length - a.effects.length : Nat) : Int) ≤ 2 ^ 63 - 1) :
    HeldStartsOwned b.s := by
  obtain ⟨more, e1, -, -, hw⟩ := hM
  have hlen : b.effects.length - a.effects.length = more.length := by rw [e1, List.length_append]; omega
  rw [hlen] at hb
  intro w hw'
  rcases hw w hw' with ⟨w0, hw0, he⟩ | ⟨k, hk1, hk2, he⟩
  · rw [he]
    exact ha w0 hw0
  · intro hz
    have ht := Rows.EnterExact.toInt_add_ofNat a.s.lastEffect k h0 (by omega)
    rw [← he, hz, Int64.toInt_zero] at ht
    omega

/-- An entry that holds its task for its children at its retro (`holdRetro`) keeps the contract and the occupants
apart: the occupant it may put (`heldRetroAgents`) stands at the task's place, a row the loader records of a task held
for its children (`HeldRetroRow`) that stands as such, and is no live key. -/
theorem entered_held {B S : State} {i : Nat} {x : String} {X : Task} (F : EntryFrame B S i x X)
    (hXs : X.state = TaskHeldForChildren) (hsnap : SnapshotBut B [x]) (hap : ApartBut B [x])
    {L : List AgentOccupant} (hL : EntryAgents B.runningAgents L x) (hLn : ∀ y ∈ L, y.task ≠ x)
    (hS : S.runningAgents = L ∨ ∃ v : AgentOccupant, S.runningAgents = put L v byTaskPlace ∧ v.task = x ∧
      v.place = X.«at» ∧ v.childrenHeld = false) (hown : HeldStartsOwned S) :
    RunningSnapshot S ∧ OccupantsApart S := by
  have hX : ¬ (LiveTask S X ∧ Reserves S X) := fun h => heldForChildren_ne_running (hXs.symm.trans h.1.1)
  rcases hS with hS | ⟨v, hS, hv, hvp, hvc⟩
  · exact entered_quiet_none F (by rw [hS]; exact hL) hsnap hap hX (by rw [hS]; exact hLn) hown
  · refine entered_quiet F (by rw [hS]; exact hL.put hv) hsnap hap hX ?_ ?_ hown ?_
    · intro a ha hax
      rw [hS] at ha
      rcases mem_put ha with ha | rfl
      · exact absurd hax (hLn a ha)
      · exact ⟨hvc, X, F.put_mem, F.putId.trans hv.symm,
          Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inl ⟨hXs, hvp⟩)))))⟩
    · intro a ha hax
      rw [hS] at ha
      rcases mem_put ha with ha | rfl
      · exact absurd hax (hLn a ha)
      · exact ⟨X, F.put_mem, F.putId.trans hv.symm, Or.inl hXs⟩
    · rintro a - - ⟨u, hu, huid, hk, -⟩
      rw [F.same hu huid] at hk
      exact notLive_of_heldForChildren hXs _ hk

/-- A member's wait (`forgetMember`) leaves no occupant that was not there. -/
theorem forgetMember_sub (q : Stepping) (task : String) (place : Int64) :
    ∀ y ∈ (forgetMember q task place).s.runningAgents, y ∈ q.s.runningAgents := by
  intro y hy
  unfold forgetMember at hy
  split at hy
  · exact hy
  · exact (List.mem_filter.1 hy).1

/-- A filter that keeps every occupant a test finds is not seen by the test. -/
theorem find?_filter_of {l : List AgentOccupant} {p q : AgentOccupant → Bool} (h : ∀ y, p y = true → q y = true) :
    (l.filter q).find? p = l.find? p := by
  induction l with
  | nil => rfl
  | cons a l ih =>
    by_cases hqa : q a = true
    · simp only [List.filter_cons, hqa, ↓reduceIte, List.find?_cons, ih]
    · have hpa : p a = false := by
        cases hpa : p a
        · rfl
        · exact absurd (h a hpa) hqa
      have hqa' : q a = false := by simpa using hqa
      simp only [List.filter_cons, hqa', Bool.false_eq_true, ↓reduceIte, List.find?_cons, hpa, ih]

/-- One change a member's entry makes to the running agents (an occupant of the task put in, or the task's occupants
at one place taken out) keeps the shape an entry leaves. -/
theorem EntryAgents.change {L R : List AgentOccupant} {x : String} (h : EntryAgents L R x) {P : Int64 → Prop}
    (c : HandGroup.OccChange) (hc : c.Of x P) : EntryAgents L (c.run R) x := by
  cases c with
  | put v =>
    obtain ⟨hv, -, -⟩ : v.task = x ∧ P v.place ∧ v.childrenHeld = false := hc
    show EntryAgents L (Workflow.put R v byTaskPlace) x
    exact h.put hv
  | drop task place =>
    obtain ⟨ht, -⟩ : task = x ∧ P place := hc
    obtain ⟨h1, h2, h3, h4⟩ := h
    have hkeep : ∀ y : AgentOccupant, y.task ≠ x → (!(y.task == task && y.place == place)) = true := by
      intro y hy
      have h0 : (y.task == task) = false := by rw [ht]; simpa using hy
      simp only [h0, Bool.false_and, Bool.not_false]
    show EntryAgents L (R.filter fun o => !(o.task == task && o.place == place)) x
    refine ⟨fun a ha hax => h1 a (List.mem_filter.1 ha).1 hax,
      fun a ha hax => List.mem_filter.2 ⟨h2 a ha hax, hkeep a hax⟩,
      fun hl => (h3 hl).sublist List.filter_sublist, fun p hp => ?_⟩
    have hq : ∀ y, p y = true → (!(y.task == task && y.place == place)) = true := by
      intro y hy
      refine hkeep y fun hyx => ?_
      rw [hp y hyx] at hy
      exact Bool.noConfusion hy
    rw [find?_filter_of (q := fun o => !(o.task == task && o.place == place)) hq, h4 p hp]

/-- Changes a member's entries make to the running agents keep the shape an entry leaves. -/
theorem EntryAgents.changes {L : List AgentOccupant} {x : String} {P : Int64 → Prop} :
    ∀ (cs : List HandGroup.OccChange) {R : List AgentOccupant}, (∀ c ∈ cs, c.Of x P) → EntryAgents L R x →
      EntryAgents L (cs.foldl (fun l c => c.run l) R) x
  | [], _, _, h => h
  | c :: cs, _, hc, h => EntryAgents.changes cs (fun d hd => hc d (List.mem_cons_of_mem _ hd))
      (h.change c (hc c List.mem_cons_self))

/-- A change of the occupants of `t` at places where `P` holds keeps every occupant at a place where `P` fails. -/
theorem mem_change {y : AgentOccupant} {t : String} {P : Int64 → Prop} (hy : ¬ P y.place)
    {c : HandGroup.OccChange} (hc : c.Of t P) {R : List AgentOccupant} (h : y ∈ R) : y ∈ c.run R := by
  cases c with
  | put v =>
    obtain ⟨-, hvp, -⟩ : v.task = t ∧ P v.place ∧ v.childrenHeld = false := hc
    show y ∈ Workflow.put R v byTaskPlace
    exact mem_put_of_ne h fun he => hy (by rw [he.2]; exact hvp)
  | drop task place =>
    obtain ⟨-, hp⟩ : task = t ∧ P place := hc
    show y ∈ R.filter fun o => !(o.task == task && o.place == place)
    have hne : y.place ≠ place := fun he => hy (by rw [he]; exact hp)
    have h0 : (y.place == place) = false := by simpa using hne
    exact List.mem_filter.2 ⟨h, by simp only [h0, Bool.and_false, Bool.not_false]⟩

theorem mem_changes {y : AgentOccupant} {t : String} {P : Int64 → Prop} (hy : ¬ P y.place) :
    ∀ (cs : List HandGroup.OccChange) {R : List AgentOccupant}, (∀ c ∈ cs, c.Of t P) → y ∈ R →
      y ∈ cs.foldl (fun l c => c.run l) R
  | [], _, _, h => h
  | c :: cs, _, hc, h => mem_changes hy cs (fun d hd => hc d (List.mem_cons_of_mem _ hd))
      (mem_change hy (hc c List.mem_cons_self) h)

/-- An occupant after a change of the occupants of `t` at places where `P` holds was there before, or is one of `t`'s
put in at such a place. -/
theorem mem_change_cases {y : AgentOccupant} {t : String} {P : Int64 → Prop} {c : HandGroup.OccChange}
    (hc : c.Of t P) {R : List AgentOccupant} (h : y ∈ c.run R) : y ∈ R ∨ (y.task = t ∧ P y.place) := by
  cases c with
  | put v =>
    obtain ⟨hvt, hvp, -⟩ : v.task = t ∧ P v.place ∧ v.childrenHeld = false := hc
    rcases mem_put (show y ∈ Workflow.put R v byTaskPlace from h) with h | rfl
    · exact Or.inl h
    · exact Or.inr ⟨hvt, hvp⟩
  | drop task place =>
    exact Or.inl (List.mem_filter.1 (show y ∈ R.filter fun o => !(o.task == task && o.place == place) from h)).1

theorem mem_changes_cases {y : AgentOccupant} {t : String} {P : Int64 → Prop} :
    ∀ (cs : List HandGroup.OccChange) {R : List AgentOccupant}, (∀ c ∈ cs, c.Of t P) →
      y ∈ cs.foldl (fun l c => c.run l) R → y ∈ R ∨ (y.task = t ∧ P y.place)
  | [], _, _, h => Or.inl h
  | c :: cs, _, hc, h => by
    rcases mem_changes_cases cs (fun d hd => hc d (List.mem_cons_of_mem _ hd)) h with h' | h'
    · exact mem_change_cases (hc c List.mem_cons_self) h'
    · exact Or.inr h'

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

/-! ### The members' occupants a group's entry puts

Members enter in the group's order (`enterMembers`). A member whose agent is free starts: it is owed its start at its
place, its own held starts there are withdrawn, and its occupant is put in there, under the agent its line names (no
occupant of the task stands at its place: `enter` forgot every one, and each earlier member put its own at its own
place). Its busy read (`memberBusy`) found no other task's occupant holding that agent (`agentRunning`) and no earlier
member's owed start under it (`groupAgentRunning`), and each earlier member's owed start stays, at a place the later
members do not touch. A busy member takes out at most its own place's occupant (`waitMember`'s `forgetMember`). So
every occupant the entry puts is owed its start, holds no start in the agent queue at its place, and is apart from
every other task's occupant and every sibling's (`MembersPut`). -/

/-- The chain after `x` that holds `f` holds the place before `f`, or `f` is `x`. -/
theorem groupAfterLoop_pred {t : Task} : ∀ (n : Nat) (x f : Int64), f ∈ groupAfterLoop t n x →
    f = x ∨ f - 1 ∈ groupAfterLoop t n x
  | 0, _, _, h => by simp [groupAfterLoop] at h
  | n + 1, x, f, h => by
    have e : groupAfterLoop t (n + 1) x =
        if (isStepPlace t x && (stepAt t x).1.together) = true then x :: groupAfterLoop t n (x + 1) else [] := rfl
    rw [e] at h ⊢
    by_cases hc : (isStepPlace t x && (stepAt t x).1.together) = true
    · rw [if_pos hc] at h ⊢
      rcases List.mem_cons.mp h with h | h
      · exact Or.inl h
      · right
        rcases groupAfterLoop_pred n (x + 1) f h with h' | h'
        · rw [h', Int64.add_sub_cancel]
          exact List.mem_cons_self
        · exact List.mem_cons_of_mem _ h'
    · rw [if_neg hc] at h
      simp at h

/-- More turns of the chain's loop keep every place fewer turns found. -/
theorem groupAfterLoop_mono {t : Task} : ∀ (n k : Nat) (x y : Int64), y ∈ groupAfterLoop t n x →
    y ∈ groupAfterLoop t (n + k) x
  | 0, _, _, _, h => by simp [groupAfterLoop] at h
  | n + 1, k, x, y, h => by
    have e : ∀ m, groupAfterLoop t (m + 1) x =
        if (isStepPlace t x && (stepAt t x).1.together) = true then x :: groupAfterLoop t m (x + 1) else [] :=
      fun _ => rfl
    rw [show n + 1 + k = n + k + 1 by omega, e]
    rw [e] at h
    by_cases hc : (isStepPlace t x && (stepAt t x).1.together) = true
    · rw [if_pos hc] at h ⊢
      rcases List.mem_cons.mp h with h | h
      · rw [h]
        exact List.mem_cons_self
      · exact List.mem_cons_of_mem _ (groupAfterLoop_mono n k (x + 1) y h)
    · rw [if_neg hc] at h
      simp at h

/-- The back loop of `groupStart` from a place of the chain after the step place `a`, with a turn for each place
between, passes `a`: it goes on from `a` with the turns left. -/
theorem groupBackLoop_through {t : Task} {a : Int64} (ha : isStepPlace t a = true) :
    ∀ (n : Nat) (f : Int64), (f = a ∨ f ∈ groupAfterLoop t t.line.length (a + 1)) → f.toInt - a.toInt ≤ n →
      ∃ k, k ≤ n ∧ groupBackLoop t n f = groupBackLoop t k a
  | 0, f, hf, hb => by
    rcases hf with hfa | hf
    · exact ⟨0, Nat.le_refl 0, by rw [hfa]⟩
    · have hs1 := next_toInt (head_of_mem_groupAfterLoop hf)
      have hle := le_of_mem_groupAfterLoop hf
      exfalso
      omega
  | n + 1, f, hf, hb => by
    rcases hf with hfa | hf
    · exact ⟨n + 1, Nat.le_refl _, by rw [hfa]⟩
    · obtain ⟨hq1, hq2, hq3⟩ := HandGroup.groupAfterLoop_prev (by rw [Int64.add_sub_cancel]; exact ha) hf
      have hb1 := isStepPlace_toInt hq1
      have hnext : f.toInt = (f - 1).toInt + 1 := by
        have h := next_toInt (t := t) (x := f - 1) (by rw [Int64.sub_add_cancel]; exact hq2)
        rwa [Int64.sub_add_cancel] at h
      have hc : (f > 1 && isStepPlace t f && isStepPlace t (f - 1) && (stepAt t f).1.together) = true := by
        simp only [Bool.and_eq_true, decide_eq_true_eq, hq1, hq2, hq3, eq_self_iff_true, and_true, gt_iff_lt]
        rw [Int64.lt_iff_toInt_lt, Int64.toInt_one]
        omega
      have hstep : groupBackLoop t (n + 1) f = groupBackLoop t n (f - 1) := by
        show (if (f > 1 && isStepPlace t f && isStepPlace t (f - 1) && (stepAt t f).1.together) = true then
          groupBackLoop t n (f - 1) else f) = _
        rw [if_pos hc]
      have hpre : f - 1 = a ∨ f - 1 ∈ groupAfterLoop t t.line.length (a + 1) := by
        rcases groupAfterLoop_pred _ _ _ hf with h | h
        · left
          rw [h, Int64.add_sub_cancel]
        · exact Or.inr h
      obtain ⟨k, hk, he⟩ := groupBackLoop_through ha n (f - 1) hpre (by omega)
      exact ⟨k, Nat.le_succ_of_le hk, hstep.trans he⟩

/-- Every member of a group at a step place is a member of the whole group read at any member's place
(`wholeGroupOf`, which a member's busy read reads its siblings from). -/
theorem mem_wholeGroupOf_member {t : Task} (hs : isStepPlace t t.«at» = true) {p z : Int64}
    (hp : p ∈ groupOf t) (hz : z ∈ groupOf t) : z ∈ wholeGroupOf (memberView t p) := by
  have hp' : p = t.«at» ∨ p ∈ groupAfterLoop t t.line.length (t.«at» + 1) := by
    have h := hp
    rw [HandGroup.groupOf_eq_cons hs] at h
    exact List.mem_cons.mp h
  have hpb := isStepPlace_toInt (mem_groupOf_isStepPlace hs hp)
  have hab := isStepPlace_toInt hs
  have hL := ofNat_length_toInt_le t.line.length
  obtain ⟨k, hk, he⟩ := groupBackLoop_through hs t.line.length p hp' (by omega)
  have hw : wholeGroupOf (memberView t p) = groupOf { t with «at» := groupBackLoop t k t.«at» } := by
    unfold wholeGroupOf groupStart memberView
    refine groupOf_congr rfl ?_
    show groupBackLoop { t with «at» := p } t.line.length p = groupBackLoop t k t.«at»
    rw [groupBackLoop_congr (u := { t with «at» := p }) (t := t) rfl, he]
  have hat : t.«at» ∈ groupOf { t with «at» := groupBackLoop t k t.«at» } := by
    have hreach := groupBackLoop_reaches (t := t) k t.«at»
    generalize groupBackLoop t k t.«at» = g at hreach ⊢
    have hq' : ∀ x, isStepPlace { t with «at» := g } x = isStepPlace t x := fun x =>
      isStepPlace_congr (u := { t with «at» := g }) (t := t) rfl x
    have lq : groupAfter { t with «at» := g } g = groupAfterLoop t t.line.length (g + 1) := by
      unfold groupAfter; exact groupAfterLoop_congr (u := { t with «at» := g }) (t := t) rfl _ _
    unfold groupOf
    simp only [hq', lq]
    rcases hreach with hb | ⟨hgs, hgm⟩
    · rw [hb]
      simp only [hs, Bool.not_true, Bool.false_eq_true, ↓reduceIte]
      exact List.mem_cons_self
    · simp only [hgs, Bool.not_true, Bool.false_eq_true, ↓reduceIte, List.mem_cons]
      obtain ⟨m, hm⟩ := Nat.exists_eq_add_of_le hk
      refine Or.inr ?_
      rw [hm]
      exact groupAfterLoop_mono k m _ _ hgm
  rw [hw]
  exact groupOf_suffix' (t := t) (q := groupBackLoop t k t.«at») (p := t.«at») hat z hz

/-- A task whose group took no report took none at any place. -/
theorem tookReport_nil {t : Task} (h : t.groupTaken = []) (p : Int64) : tookReport t p = false := by
  unfold tookReport
  rw [h]
  all_goals rfl

/-- `owe` appends one task owed, of the owe's task, place, role and claim. -/
theorem owe_owed_claim (st : Stepping) (kind : EffectKind) (o : Owe) :
    ∃ n : Owed, (owe st kind o).s.owed = st.s.owed ++ [n] ∧ n.task = o.task ∧ n.place = o.place ∧
      n.role = o.role ∧ n.claim = o.claim := by
  first
    | exact ⟨_, rfl, rfl, rfl, rfl, rfl⟩
    | (unfold owe; dsimp only [emit]; exact ⟨_, rfl, rfl, rfl, rfl, rfl⟩)
    | (unfold owe; simp only [emit]; exact ⟨_, rfl, rfl, rfl, rfl, rfl⟩)

theorem mem_owe_claim (st : Stepping) (kind : EffectKind) (o : Owe) :
    ∃ n ∈ (owe st kind o).s.owed, n.task = o.task ∧ n.place = o.place ∧ n.role = o.role ∧ n.claim = o.claim := by
  obtain ⟨n, h, h1, h2, h3, h4⟩ := owe_owed_claim st kind o
  exact ⟨n, by rw [h]; simp, h1, h2, h3, h4⟩

/-- A ready entry owes its start at its place and role, under its claim. -/
theorem readyRest_owed_claim (X : Stepping) (t : Task) (step : LineStep) (claim : String) (mb : Bool) (c : Handoff)
    (reason : String) (ended : Notice) (fa : Bool) (fd : FailedInput) :
    ∃ n ∈ (HandGroup.readyRest X t step claim mb c reason ended fa fd).s.owed,
      n.task = t.id ∧ n.place = t.«at» ∧ n.role = step.role ∧ n.claim = claim := by
  unfold HandGroup.readyRest
  dsimp only
  rw [HandGroup.tell_owed, HandGroup.remember_owed]
  exact mem_owe_claim _ _ _

/-- A member whose agent is free is owed its start at its place and role, under the claim of its place. -/
theorem enterMember_free_owed (q : Stepping) (t : Task) (p : Int64) (mb : Bool) (c : Handoff) (reason : String)
    (told : Notice) (fa : Bool) (fd : FailedInput) (hm : (stepAt t p).1.phase ≠ Merging)
    (ha : (stepAt t p).1.phase ≠ Accepting)
    (hb : memberBusy q.s (memberView t p) (stepAt t p).1 (claimOf q.s (memberView t p) p) = false) :
    ∃ o ∈ (enterMember q t p mb c reason told fa fd).s.owed, o.task = t.id ∧ o.place = p ∧
      o.role = (stepAt t p).1.role ∧ o.claim = claimOf q.s (memberView t p) p := by
  have ha' : ¬ ((stepAt t p).1.phase == Accepting) = true := fun h => ha (beq_iff_eq.1 h)
  have hb' : ¬ memberBusy q.s (memberView t p) (stepAt t p).1 (claimOf q.s (memberView t p) p) = true := by
    rw [hb]; decide
  rw [Rows.EnterExact.enterMember_cases, if_neg ha', if_neg hb', HandGroup.enterReady_split _ _ _ _ _ _ _ _ _ _ hm]
  exact readyRest_owed_claim _ _ _ _ _ _ _ _ _ _

/-- A member's busy read that finds its agent free finds no other member of its group holding it
(`groupAgentRunning`). -/
theorem groupRunning_of_memberBusy (s : State) (view : Task) (step : LineStep) (claim : String)
    (hid : view.id ≠ "") (hc : claim ≠ "") (hm : step.phase ≠ Merging) (ho : step.owner = false)
    (h : memberBusy s view step claim = false) :
    groupAgentRunning s view view.«at» (startIdentity s view step claim) = false := by
  have e1 : (view.id == "") = false := by simpa using hid
  have e2 : (claim == "") = false := by simpa using hc
  have e3 : (step.phase == Merging) = false := by simpa using hm
  have hg : ¬ (view.id == "" || claim == "" || step.phase == Merging || step.owner) = true := by
    rw [e1, e2, e3, ho]; decide
  unfold memberBusy at h
  rw [if_neg hg] at h
  exact (Bool.or_eq_false_iff.1 h).2

/-- Where no other member holds the agent `i` (`groupAgentRunning`), a start owed to another member of the whole group,
at a step whose report the group has not taken, runs as an agent `i` does not match. -/
theorem apart_of_groupRunning {s : State} {t : Task} {place : Int64} {i : AgentIdentity}
    (h : groupAgentRunning s t place i = false) {o : Owed} (ho : o ∈ s.owed) (hot : o.task = t.id)
    (hop : o.place ≠ place) (hw : o.place ∈ wholeGroupOf t) (htk : tookReport t o.place = false)
    (hs : (stepAt t o.place).2 = true) : agentsMatch i (agentOfStep (stepAt t o.place).1 o.claim) = false := by
  cases hm : agentsMatch i (agentOfStep (stepAt t o.place).1 o.claim)
  · rfl
  · exfalso
    have hne : (o.place != place) = true := by simpa using hop
    have hc : (wholeGroupOf t).contains o.place = true := List.elem_eq_true_of_mem hw
    have hot' : (o.task == t.id) = true := by simp [hot]
    unfold groupAgentRunning at h
    have h2 := (Bool.or_eq_false_iff.1 h).2
    exact List.any_eq_false.1 h2 o ho
      (by simp only [hot', hne, hc, htk, Bool.not_false, hs, hm, Bool.and_self, Bool.true_and])

/-- A member's entry leaves the issue's wait on its children as it was. -/
theorem enterMember_childrenWait (q : Stepping) (t : Task) (p : Int64) (mb : Bool) (c : Handoff) (reason : String)
    (told : Notice) (hm : (stepAt t p).1.phase ≠ Merging) :
    (enterMember q t p mb c reason told false default).s.childrenWait = q.s.childrenWait := by
  rw [Rows.EnterExact.enterMember_cases]
  by_cases ha : ((stepAt t p).1.phase == Accepting) = true
  · rw [if_pos ha]
    dsimp only
    first
      | (split <;> first | (unfold tellEnded; split <;> rfl) | rfl)
      | (unfold tellEnded; split <;> rfl)
  · rw [if_neg ha]
    by_cases hb : memberBusy q.s (memberView t p) (stepAt t p).1 (claimOf q.s (memberView t p) p) = true
    · rw [if_pos hb]
      obtain ⟨_, _, _, _, _, _, -, -, -, -, -, -, -, -, -, -, -, -, -, h⟩ :=
        Rows.EnterExact.memberBusyBlock_shape q t p mb c reason told default
      exact h
    · rw [if_neg hb]
      obtain ⟨_, _, _, _, -, -, -, -, -, -, -, -, h⟩ :=
        Rows.EnterExact.enterReady_shape q (memberView t p) (stepAt t p).1 (claimOf q.s (memberView t p) p) mb c
          reason told hm
      exact h

/-- The members' entries leave the issue's wait on its children as it was. -/
theorem enterMembers_childrenWait (t : Task) (mb : Bool) (c : Handoff) (reason : String) :
    ∀ (ps : List Int64) (q : Stepping) (told : Notice), (∀ p ∈ ps, (stepAt t p).1.phase ≠ Merging) →
      (enterMembers q t mb c reason ps told).s.childrenWait = q.s.childrenWait
  | [], _, _, _ => rfl
  | p :: ps, q, told, hm => by
    simp only [enterMembers]
    rw [enterMembers_childrenWait t mb c reason ps _ default (fun r hr => hm r (List.mem_cons_of_mem _ hr)),
      enterMember_childrenWait q t p mb c reason told (hm p List.mem_cons_self)]

/-- What the group's entry of `W` has put of its task by the stepping `q`: each occupant of the task stands at a
member's place, at a step that reserves an agent, holds no start in the agent queue there, and is owed its start
there under the claim its names are read from; any two at distinct places share no agent; and none shares an agent
with another task's occupant not held by its children. -/
def MembersPut (W : Task) (q : Stepping) : Prop :=
  (∀ y ∈ q.s.runningAgents, y.task = W.id → W.id ≠ "" ∧ y.childrenHeld = false ∧ y.place ∈ groupOf W ∧
    (stepAt W y.place).1.phase ≠ Accepting ∧ (stepAt W y.place).1.owner = false ∧ claimOf q.s W y.place ≠ "" ∧
    (¬ ∃ w ∈ q.s.agentWaiters, w.task = W.id ∧ w.place = y.place) ∧
    ∃ o ∈ q.s.owed, o.task = W.id ∧ o.place = y.place ∧ o.role = (stepAt W y.place).1.role ∧
      Occupies y (agentOfStep (stepAt W y.place).1 o.claim)) ∧
  (∀ y ∈ q.s.runningAgents, ∀ z ∈ q.s.runningAgents, y.task = W.id → z.task = W.id → y.place ≠ z.place →
    agentsMatch ⟨y.agent, y.claimAgent⟩ ⟨z.agent, z.claimAgent⟩ = false) ∧
  (∀ y ∈ q.s.runningAgents, y.task = W.id → ∀ b ∈ q.s.runningAgents, b.task ≠ W.id → b.childrenHeld = false →
    agentsMatch ⟨y.agent, y.claimAgent⟩ ⟨b.agent, b.claimAgent⟩ = false)

theorem membersPut_none {W : Task} {q : Stepping} (h : ∀ y ∈ q.s.runningAgents, y.task ≠ W.id) : MembersPut W q :=
  ⟨fun y hy hyt => absurd hyt (h y hy), fun y hy _ _ hyt => absurd hyt (h y hy), fun y hy hyt => absurd hyt (h y hy)⟩

/-- One member's entry, at a place no occupant of the task stands at, keeps `MembersPut`: an accepting member puts
nothing, a busy one takes out at most its own place's occupant, and a free one puts its occupant, owed its start, its
held starts there withdrawn, under the agent its busy read found held neither by another task's occupant nor by an
earlier member's owed start. -/
theorem membersPut_step {W : Task} (hs : isStepPlace W W.«at» = true) (hgt : W.groupTaken = [])
    {q : Stepping} {p : Int64} (hp : p ∈ groupOf W)
    (hfresh : ∀ y ∈ q.s.runningAgents, y.task = W.id → y.place ≠ p) {mb : Bool} {c : Handoff} {reason : String}
    {told : Notice} (hO : HandGroup.Only q (enterMember q W p mb c reason told false default) W.id (· = p))
    (h : MembersPut W q) : MembersPut W (enterMember q W p mb c reason told false default) := by
  have hps : isStepPlace W p = true := mem_groupOf_isStepPlace hs hp
  have hpm : (stepAt W p).1.phase ≠ Merging := (isStepPlace_eq_true hps).2.2
  obtain ⟨h1, h2, h3⟩ := h
  -- an earlier member's occupant keeps its facts: its owed start and its queue stand at a place this member leaves
  have keep : ∀ y ∈ q.s.runningAgents, y.task = W.id →
      W.id ≠ "" ∧ y.childrenHeld = false ∧ y.place ∈ groupOf W ∧ (stepAt W y.place).1.phase ≠ Accepting ∧
      (stepAt W y.place).1.owner = false ∧
      claimOf (enterMember q W p mb c reason told false default).s W y.place ≠ "" ∧
      (¬ ∃ w ∈ (enterMember q W p mb c reason told false default).s.agentWaiters, w.task = W.id ∧
        w.place = y.place) ∧
      ∃ o ∈ (enterMember q W p mb c reason told false default).s.owed, o.task = W.id ∧ o.place = y.place ∧
        o.role = (stepAt W y.place).1.role ∧ Occupies y (agentOfStep (stepAt W y.place).1 o.claim) := by
    intro y hy hyt
    obtain ⟨hid, hc, hpl, ha, ho, hcl, hnw, o, hoq, hot, hop, hor, hocc⟩ := h1 y hy hyt
    refine ⟨hid, hc, hpl, ha, ho, by rw [claimOf_frame hO.architect]; exact hcl, ?_, o,
      (hO.owed o (fun hh => hfresh y hy hyt (hop.symm.trans hh.2))).2 hoq, hot, hop, hor, hocc⟩
    rintro ⟨w, hw, hwt, hwp⟩
    exact hnw ⟨w, (hO.waiters w (fun hh => hfresh y hy hyt (hwp.symm.trans hh.2))).1 hw, hwt, hwp⟩
  have same : (∀ y ∈ (enterMember q W p mb c reason told false default).s.runningAgents, y ∈ q.s.runningAgents) →
      MembersPut W (enterMember q W p mb c reason told false default) := by
    intro hsub
    exact ⟨fun y hy hyt => keep y (hsub y hy) hyt, fun y hy z hz => h2 y (hsub y hy) z (hsub z hz),
      fun y hy hyt b hb => h3 y (hsub y hy) hyt b (hsub b hb)⟩
  rcases HandGroup.enterMember_at q W p mb c reason told false default hpm with
    ⟨-, hra⟩ | ⟨-, -, -, -, hra⟩ | ⟨hna, hfreeB, -, hnwq, hra⟩
  · exact same fun y hy => by rw [hra] at hy; exact hy
  · exact same fun y hy => forgetMember_sub q W.id p y (by rw [hra] at hy; exact hy)
  · unfold HandGroup.memberAgents at hra
    by_cases hcond : q.s.runningAgentsKnown = true ∧ W.id ≠ "" ∧ claimOf q.s (memberView W p) p ≠ "" ∧
        (stepAt W p).1.owner = false ∧ (stepAt W p).1.phase ≠ Merging
    · rw [if_pos hcond] at hra
      obtain ⟨hk, hidne, hcne, howner, -⟩ := hcond
      have hI : startIdentity q.s (memberView W p) (stepAt W p).1 (claimOf q.s (memberView W p) p) =
          agentOfStep (stepAt W p).1 (claimOf q.s (memberView W p) p) :=
        startIdentity_fresh (t := memberView W p) hfresh _ _
      rw [hI] at hra
      have hab : agentBusyUnder q.s (memberView W p) (stepAt W p).1 (claimOf q.s (memberView W p) p)
          (agentOfStep (stepAt W p).1 (claimOf q.s (memberView W p) p)) = false := by
        rw [← hI]
        exact HandGroup.startBusy_of_memberBusy _ _ _ _ hfreeB
      have hgr : groupAgentRunning q.s (memberView W p) p
          (agentOfStep (stepAt W p).1 (claimOf q.s (memberView W p) p)) = false := by
        rw [← hI]
        exact groupRunning_of_memberBusy q.s (memberView W p) (stepAt W p).1 _ hidne hcne hpm howner hfreeB
      obtain ⟨op, hopS, hopt, hopp, hopr, hopc⟩ :=
        enterMember_free_owed q W p mb c reason told false default hpm hna hfreeB
      have hnew : ∀ y ∈ (enterMember q W p mb c reason told false default).s.runningAgents,
          y ∈ q.s.runningAgents ∨ (y.task = W.id ∧ y.place = p ∧ y.childrenHeld = false ∧
            y.agent = (agentOfStep (stepAt W p).1 (claimOf q.s (memberView W p) p)).planned ∧
            y.claimAgent = (agentOfStep (stepAt W p).1 (claimOf q.s (memberView W p) p)).claim) := by
        intro y hy
        rw [hra] at hy
        rcases mem_put hy with hy | rfl
        · exact Or.inl hy
        · exact Or.inr ⟨rfl, rfl, rfl, rfl, rfl⟩
      -- the new occupant against an earlier member's: the busy read saw the earlier member's owed start
      have sib : ∀ z ∈ q.s.runningAgents, z.task = W.id →
          agentsMatch ⟨(agentOfStep (stepAt W p).1 (claimOf q.s (memberView W p) p)).planned,
            (agentOfStep (stepAt W p).1 (claimOf q.s (memberView W p) p)).claim⟩ ⟨z.agent, z.claimAgent⟩ =
            false := by
        intro z hz hzt
        obtain ⟨-, -, hzg, -, -, -, -, o, ho, hot, hop, -, hzo, hzc⟩ := h1 z hz hzt
        have hzs : isStepPlace W z.place = true := mem_groupOf_isStepPlace hs hzg
        have e := apart_of_groupRunning hgr ho hot (by rw [hop]; exact hfresh z hz hzt)
          (by rw [hop]; exact mem_wholeGroupOf_member hs hp hzg) (tookReport_nil hgt o.place)
          (by rw [hop]; exact (isStepPlace_eq_true hzs).1)
        rw [hzo, hzc]
        rw [hop] at e
        exact e
      refine ⟨fun y hy hyt => ?_, fun y hy z hz hyt hzt hne => ?_, fun y hy hyt b hb hbt hbc => ?_⟩
      · rcases hnew y hy with hy' | ⟨-, hyp, hyc, hya, hyca⟩
        · exact keep y hy' hyt
        · refine ⟨hidne, hyc, by rw [hyp]; exact hp, by rw [hyp]; exact hna, by rw [hyp]; exact howner,
            by rw [hyp, claimOf_frame hO.architect]; exact hcne,
            fun ⟨w, hw, hwt, hwp⟩ => hnwq rfl w hw ⟨hwt, hwp.trans hyp⟩, op, hopS, hopt, hopp.trans hyp.symm,
            by rw [hyp]; exact hopr, ?_⟩
          rw [hyp, hopc]
          exact ⟨hya, hyca⟩
      · rcases hnew y hy with hy' | ⟨-, hyp, -, hya, hyca⟩ <;>
          rcases hnew z hz with hz' | ⟨-, hzp, -, hza, hzca⟩
        · exact h2 y hy' z hz' hyt hzt hne
        · rw [agentsMatch_comm, hza, hzca]
          exact sib y hy' hyt
        · rw [hya, hyca]
          exact sib z hz' hzt
        · exact absurd (hyp.trans hzp.symm) hne
      · have hb' : b ∈ q.s.runningAgents := by
          rcases hnew b hb with hb' | ⟨hbt', -⟩
          · exact hb'
          · exact absurd hbt' hbt
        rcases hnew y hy with hy' | ⟨-, -, -, hya, hyca⟩
        · exact h3 y hy' hyt b hb' hbt hbc
        · rw [hya, hyca]
          exact free_apart (t := memberView W p) hk hidne hcne hpm howner hab b hb' hbt hbc
    · rw [if_neg hcond] at hra
      exact same fun y hy => by rw [hra] at hy; exact hy

/-- The members' entries, in the group's order, each at a place no occupant of the task stands at yet, keep
`MembersPut`, under the copy's id contract (`HandGroup.enterMembers_only`'s premises). -/
theorem membersPut_loop {W : Task} (hs : isStepPlace W W.«at» = true) (hgt : W.groupTaken = []) (mb : Bool)
    (c : Handoff) (reason : String) :
    ∀ (ps : List Int64) (q : Stepping) (told : Notice), ps.Nodup → (∀ p ∈ ps, p ∈ groupOf W) →
      (∀ p ∈ ps, grouped (memberView W p) = true) → Rows.IdsBelowOf q W.id → 0 ≤ q.s.lastEffect.toInt →
      q.s.lastEffect.toInt + (((enterMembers q W mb c reason ps told).effects.length - q.effects.length : Nat) : Int) ≤
        2 ^ 63 - 1 →
      (∀ y ∈ q.s.runningAgents, y.task = W.id → y.place ∉ ps) → MembersPut W q →
      MembersPut W (enterMembers q W mb c reason ps told)
  | [], _, _, _, _, _, _, _, _, _, h => h
  | p :: ps, q, told, hnd, hmem, hg, hI, h0, hb, hfresh, h => by
    simp only [enterMembers] at hb ⊢
    have hp := hmem p List.mem_cons_self
    have hsp : isStepPlace W p = true := mem_groupOf_isStepPlace hs hp
    have hX := Rows.EnterExact.mints_enterMember q W p mb c reason told (isStepPlace_eq_true hsp).2.2
    have hY := Rows.EnterExact.mints_enterMembers W mb c reason ps
      (enterMember q W p mb c reason told false default) default
      (fun r hr => (isStepPlace_eq_true (mem_groupOf_isStepPlace hs (hmem r (List.mem_cons_of_mem _ hr)))).2.2)
    obtain ⟨hbX, h0X, hbY⟩ := HandGroup.room_split hX hY h0 hb
    have hO := HandGroup.enterMember_only q W p mb c reason told false default hsp
      (Or.inr (hg p List.mem_cons_self)) hI h0 hbX
    have hstep := membersPut_step hs hgt hp
      (fun y hy hyt hyp => hfresh y hy hyt (by rw [hyp]; exact List.mem_cons_self)) hO h
    have hnd' := List.nodup_cons.1 hnd
    refine membersPut_loop hs hgt mb c reason ps _ default hnd'.2
      (fun r hr => hmem r (List.mem_cons_of_mem _ hr)) (fun r hr => hg r (List.mem_cons_of_mem _ hr))
      (HandGroup.idsBelowOf_step hI hX (HandGroup.enterMember_waits q W p mb c reason told false default
        (isStepPlace_eq_true hsp).2.2) h0 hbX) h0X hbY ?_ hstep
    intro y hy hyt hyps
    obtain ⟨cs, hcs, e⟩ := hO.agents
    rw [e] at hy
    rcases mem_changes_cases cs hcs hy with hy' | ⟨-, hyp⟩
    · exact hfresh y hy' hyt (List.mem_cons_of_mem _ hyps)
    · have hyp' : y.place = p := hyp
      exact hnd'.1 (by rw [← hyp']; exact hyps)

/-- A move's entry of a group of joined steps keeps the loader's contract and the occupants of live keys apart, from
a stepping where they hold but for the entering task, which runs and waits for nothing. Each member enters at its own
place (`HandGroup.enterGroup_split`). The head's own live start is its start at its place: the head accepts and
reserves no agent, or waits on a held start the queue keeps valid, or starts with its occupant put in
(`HandGroup.enterMember_at`, `HandGroup.enterMember_busy_valid`). Every occupant the entry puts is owed its start at its
place and holds no start in the queue there, so it is a row the loader records (the head's live start, the head's start
the issue's wait on children holds, or a member's live key) that stands, and it is apart from every other task's
occupant and every sibling's (`MembersPut`, `membersPut_loop`). `hT` and `hW` are what every caller's entered task is:
running, waiting for nothing (a member stands only so, `memberStanding`). `h0` and `hpos` are the copy's id contract on
the ids the entry mints: a last id at or above 0, and each id above 0, so none wraps. -/
theorem group_entry_keeps {B : Stepping} {i : Nat} {T' : Task} {S : State} {L : Core.EffectID} {P : Prop}
    (hidB : (B.s.tasks.getD i default).id = T'.id) (hti : (taskIndex B.s.tasks T'.id).1 = i)
    (hlt : i < B.s.tasks.length) (mb : Bool) (c : Handoff) (reason : String) (ended : Notice)
    (hd : C5Frames.DistinctTasks B.s) (hsnap : SnapshotBut B.s [T'.id]) (hap : ApartBut B.s [T'.id])
    (hgr : (grouped T' && isStepPlace T' T'.«at») = true) (hT : T'.state = TaskRunning) (hW : T'.wait = "")
    (hG : S = { (groupEntry B i T' mb c reason ended).s with lastEffect := L,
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
  have hWst : (groupEntryTask T').state = TaskRunning := by unfold groupEntryTask; split <;> exact hT
  have hWwait : (groupEntryTask T').wait = "" := by unfold groupEntryTask; split <;> exact hW
  have hWtk : (groupEntryTask T').groupTaken = [] := rfl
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
  have h1runs : (groupEntryStart B i T').s.openRuns = B.s.openRuns := by rw [hq1]
  have h1child : (groupEntryStart B i T').s.childrenWait = B.s.childrenWait := by rw [hq1]
  have hnone0 : ∀ y ∈ (groupEntryStart B i T').s.runningAgents, y.task ≠ T'.id := by
    intro y hy
    rw [h1agents, left_eq hk] at hy
    exact forgotten_none y hy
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
    rw [hS]; exact hO2.generation.trans (hO1.generation.trans h1gen)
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
  have hSruns : S.openRuns = B.s.openRuns := by
    rw [hS]; exact hO2.openRuns.trans (hO1.openRuns.trans h1runs)
  have hSchild : S.childrenWait = B.s.childrenWait := by
    rw [hS]
    exact (enterMembers_childrenWait (groupEntryTask T') mb c reason (groupOf (groupEntryTask T'))
      (groupEntryStart B i T') ended (fun r hr => (isStepPlace_eq_true (hps r hr)).2.2)).trans h1child
  have F : EntryFrame B.s S i T'.id (groupEntryTask T') :=
    ⟨hd, hlt, hidB, hWid, hStasks, hSknown, hSarch, hSowed, hSwaits, hSvalid, hSgen, hown,
      fun r _ => by rw [hSruns], fun _ _ h => by rw [hSchild]; exact h⟩
  -- the occupants: the task's forgotten, then the members' put in or taken out
  have hR : EntryAgents B.s.runningAgents S.runningAgents T'.id := by
    obtain ⟨cs1, hc1, e1⟩ := hO1.agents
    obtain ⟨cs2, hc2, e2⟩ := hO2.agents
    rw [hWid] at hc1 hc2
    have hA : EntryAgents B.s.runningAgents (groupEntryStart B i T').s.runningAgents T'.id := by
      rw [h1agents, left_eq hk]; exact EntryAgents.forget _ _
    have hB : EntryAgents B.s.runningAgents (enterMember (groupEntryStart B i T') (groupEntryTask T')
        (groupEntryTask T').«at» mb c reason ended false default).s.runningAgents T'.id := by
      rw [e1]; exact EntryAgents.changes cs1 hc1 hA
    have hC : EntryAgents B.s.runningAgents (enterMembers (groupEntryStart B i T') (groupEntryTask T') mb c reason
        (groupOf (groupEntryTask T')) ended).s.runningAgents T'.id := by
      rw [e2]; exact EntryAgents.changes cs2 hc2 hB
    rw [hS]
    exact hC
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
  -- the head's live start, where it is one, has its occupant
  have hfwd : LiveTask S (groupEntryTask T') → Reserves S (groupEntryTask T') →
      ∃ a ∈ S.runningAgents, a.task = T'.id ∧ a.place = (groupEntryTask T').«at» ∧ a.childrenHeld = false ∧
        Occupies a (agentOf S (groupEntryTask T')) := by
    intro hlS hrS
    rcases HandGroup.enterMember_at (groupEntryStart B i T') (groupEntryTask T') (groupEntryTask T').«at» mb c reason
        ended false default hmW with ⟨hacc, -⟩ | ⟨hna, hbusy, -, hnoOwe, -⟩ | ⟨hna, hfreeB, -, -, hHa⟩
    · -- an acceptance reserves no agent
      exact absurd hacc hrS.2.2.2.2.2
    · -- the head waits on a held start the queue keeps valid, and is owed nothing at its place and role
      exfalso
      obtain ⟨hrun, -, -, ⟨hw, hnw⟩ | ⟨o, ho, hot, hop, hor⟩⟩ := hlS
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
        let v : AgentOccupant := { task := (groupEntryTask T').id, place := (groupEntryTask T').«at»,
          agent := I.planned, claimAgent := I.claim, childrenHeld := false }
        have hvH : v ∈ (enterMember (groupEntryStart B i T') (groupEntryTask T') (groupEntryTask T').«at» mb c reason
            ended false default).s.runningAgents := by
          rw [hHa]
          unfold HandGroup.memberAgents
          rw [if_pos ⟨hk1, hidne, hcne, howner, hmerge⟩]
          exact mem_put_self _ _ _
        have hvS : v ∈ S.runningAgents := by
          obtain ⟨cs2, hc2, e2⟩ := hO2.agents
          rw [hS]
          show v ∈ (enterMembers (groupEntryStart B i T') (groupEntryTask T') mb c reason
            (groupOf (groupEntryTask T')) ended).s.runningAgents
          rw [e2]
          exact mem_changes (y := v) (t := (groupEntryTask T').id)
            (P := (· ∈ groupAfter (groupEntryTask T') (groupEntryTask T').«at»)) hnot cs2 hc2 hvH
        have hsortS : S.runningAgents.Pairwise OccBefore := hR.sorted hsnap.2.1
        have hcl : I.claim ≠ "" := startIdentity_claim_ne _ _ _ hcne
        refine ⟨v, hvS, hWid, rfl, rfl, ?_⟩
        -- the occupant holds the agent the start runs as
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
      · -- the head's step reserves no agent
        exfalso
        obtain ⟨hid, -, hcl, how, hm, -⟩ := hrS
        exact hcond ⟨hk1, hid, by rw [hclaimEq]; exact hcl, how, hm⟩
  -- the members' occupants: each owed its start at its place, apart from every other task's and every sibling's
  have hMP : MembersPut (groupEntryTask T') (enterMembers (groupEntryStart B i T') (groupEntryTask T') mb c reason
      (groupOf (groupEntryTask T')) ended) :=
    membersPut_loop hsW hWtk mb c reason (groupOf (groupEntryTask T')) (groupEntryStart B i T') ended
      (groupOf_nodup _) (fun _ h => h) (fun r hr => HandGroup.grouped_member hsW hgW hr) hI h0q hbq
      (fun y hy hyt => absurd (hyt.trans hWid) (hnone0 y hy))
      (membersPut_none fun y hy hyt => hnone0 y hy (hyt.trans hWid))
  obtain ⟨hP1, hP2, hP3⟩ := hMP
  have hSG : S.runningAgents = (enterMembers (groupEntryStart B i T') (groupEntryTask T') mb c reason
        (groupOf (groupEntryTask T')) ended).s.runningAgents ∧
      S.owed = (enterMembers (groupEntryStart B i T') (groupEntryTask T') mb c reason
        (groupOf (groupEntryTask T')) ended).s.owed ∧
      S.ownArchitect = (enterMembers (groupEntryStart B i T') (groupEntryTask T') mb c reason
        (groupOf (groupEntryTask T')) ended).s.ownArchitect ∧
      S.agentWaiters = (enterMembers (groupEntryStart B i T') (groupEntryTask T') mb c reason
        (groupOf (groupEntryTask T')) ended).s.agentWaiters := by
    rw [hS]; exact ⟨rfl, rfl, rfl, rfl⟩
  obtain ⟨hSa, hSo, hSa', hSw⟩ := hSG
  -- every held start is the core's own: the entry withdrew the task's, and each member's wait has a minted id
  have hownS : HeldStartsOwned S :=
    owned_of_sub (fun w hw => by rw [hSw] at hw; exact hw)
      (owned_of_mints (Rows.EnterExact.mints_trans hM1 hM2) hsnap.2.2.2.2.2 h0 hroom)
  refine entered_keeps F hR hsnap hap hfwd ?_ ?_ hownS ?_
  · -- every occupant of the task is a row the loader records: the head's live start, or a member's live key
    intro a ha hat
    rw [hSa] at ha
    obtain ⟨hidW, hac, hpl, hacc, how, hcl, -, o, ho, hot, hop, hor, -⟩ := hP1 a ha (hat.trans hWid.symm)
    rw [← hSo] at ho
    have hpls : isStepPlace (groupEntryTask T') a.place = true := mem_groupOf_isStepPlace hsW hpl
    have hres : ReservesAt S (groupEntryTask T') a.place :=
      ⟨hidW, (isStepPlace_eq_true hpls).1, by rw [claimOf_frame hSa']; exact hcl, how,
        (isStepPlace_eq_true hpls).2.2, hacc⟩
    refine ⟨hac, groupEntryTask T', F.put_mem, hWid.trans hat.symm, ?_⟩
    by_cases hpa : a.place = (groupEntryTask T').«at»
    · cases hbc : (groupEntryTask T').agentHeldByChildren
      · -- the head: its own live start, owed at its place
        refine Or.inl ⟨Or.inl ⟨hpa, hWst, hbc, fun _ => tookReport_nil hWtk _,
          Or.inr ⟨o, ho, hot, hop.trans hpa, ?_⟩⟩, hres⟩
        rw [← hpa]
        exact hor
      · -- the head whose start the issue's wait on children holds
        exact Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inl
          ⟨hWst, hbc, ⟨hpa, hmW⟩, Or.inl hWwait⟩))))))))
    · -- a member at its own place, owed its start there
      have hstand : memberStanding (groupEntryTask T') a.place = true := by
        have hc : (groupOf (groupEntryTask T')).contains a.place = true := List.elem_eq_true_of_mem hpl
        simp only [memberStanding, hWst, hWwait, hgW, hc, beq_self_eq_true, Bool.true_or, Bool.true_and,
          Bool.and_true, Bool.and_self]
      exact Or.inl ⟨Or.inr ⟨hpa, hstand, tookReport_nil hWtk _, Or.inr ⟨o, ho, hot, hop⟩⟩, hres⟩
  · -- every occupant of the task stands: its task waits for nothing, and no start waits in the queue at its place
    intro a ha hat
    rw [hSa] at ha
    obtain ⟨-, -, -, -, -, -, hnw, -⟩ := hP1 a ha (hat.trans hWid.symm)
    refine ⟨groupEntryTask T', F.put_mem, hWid.trans hat.symm, Or.inr (Or.inr ⟨hWwait, ?_⟩)⟩
    rintro ⟨w, hw, hwt, hwp, -⟩
    rw [hSw] at hw
    exact hnw ⟨w, hw, hwt, hwp⟩
  · -- every occupant of the task is apart from every other live key, its siblings' among them
    intro v hv hvt _ _ b hb hvb hbc _
    rw [hSa] at hv hb
    by_cases hbt : b.task = T'.id
    · exact hP2 v hv b hb (hvt.trans hWid.symm) (hbt.trans hWid.symm)
        (fun h => hvb (by rw [hvt, hbt, h]))
    · exact hP3 v hv (hvt.trans hWid.symm) b hb (fun h => hbt (h.trans hWid)) hbc

/-- A move's entry keeps the loader's contract and the occupants of live keys apart, from a stepping where they hold
but for the entering task, whose old start the move has ended. `hT` and `hW` are what every caller's entered task is:
running, waiting for nothing. A start the entry records is then a row the loader records that stands: the task's own
live start (or, where the issue's wait on children holds it, `ChildHeldRow`), a member's live key, or the retro hold's
occupant (`HeldRetroRow`). `h0` and `hpos` are the copy's id contract on the ids the entry mints: a last id at or above
0, and each id above 0 (a group's entry holds the waits of several members). -/
theorem move_entry_keeps {B : Stepping} {i : Nat} {T' : Task}
    (hidB : (B.s.tasks.getD i default).id = T'.id) (hti : (taskIndex B.s.tasks T'.id).1 = i)
    (hlt : i < B.s.tasks.length) (mb : Bool) (c : Handoff) (reason : String) (ended : Notice)
    (hd : C5Frames.DistinctTasks B.s) (hsnap : SnapshotBut B.s [T'.id]) (hap : ApartBut B.s [T'.id])
    (hT : T'.state = TaskRunning) (hW : T'.wait = "")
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
  have hnoneL : ∀ y ∈ leftAgents B.s T'.id, y.task ≠ T'.id := fun y hy => hnone y (by rw [← hleft]; exact hy)
  dsimp only [Entry, EntryOutput] at hE
  obtain ⟨hHold, hChildren, hAcc, hBusy, hTake, hBase, hReady, hGroup⟩ := hE
  -- the facts every case shares
  have frame : ∀ (X : Task) (hX : X.id = T'.id) (hS : S.tasks = B.s.tasks.set i X)
      (hk' : S.runningAgentsKnown = B.s.runningAgentsKnown) (ha' : S.ownArchitect = B.s.ownArchitect)
      (hg' : S.generation = B.s.generation)
      (ho' : ∀ o : Owed, o.task ≠ T'.id → (o ∈ S.owed ↔ o ∈ B.s.owed)) (hw : SameWaitsBut B.s S T'.id)
      (hr' : S.openRuns = B.s.openRuns)
      (hc' : ∀ u : Task, u.id ≠ T'.id → B.s.childrenWait.owner ≠ u.id → S.childrenWait.owner ≠ u.id),
      EntryFrame B.s S i T'.id X := by
    intro X hX hS hk' ha' hg' ho' hw hr' hc'
    have hv := SameValidBut.set hg' ha' hS (by rw [hidB, hX])
    rw [hX] at hv
    refine ⟨hd, hlt, hidB, hX, hS, hk', ha', ?_, hw, hv, hg', ho', fun r _ => by rw [hr'], hc'⟩
    intro u hu
    unfold OwedAt
    constructor
    · rintro ⟨o, ho, h1, h2, h3⟩
      exact ⟨o, (ho' o (by rw [h1]; exact hu)).1 ho, h1, h2, h3⟩
    · rintro ⟨o, ho, h1, h2, h3⟩
      exact ⟨o, (ho' o (by rw [h1]; exact hu)).2 ho, h1, h2, h3⟩
  have owedFilter : ∀ (m : Owed → Bool) (hm : ∀ o, m o = true → o.task = T'.id) (extra : List Owed)
      (hx : ∀ o ∈ extra, o.task = T'.id) (hS : S.owed = B.s.owed.filter (fun o => !m o) ++ extra) (o : Owed),
      o.task ≠ T'.id → (o ∈ S.owed ↔ o ∈ B.s.owed) := by
    intro m hm extra hx hS o ho
    rw [hS]
    constructor
    · intro h
      rcases List.mem_append.1 h with h' | h'
      · exact (List.mem_filter.1 h').1
      · exact absurd (hx o h') ho
    · intro h
      refine List.mem_append_left _ (List.mem_filter.2 ⟨h, ?_⟩)
      cases hmo : m o
      · rfl
      · exact absurd (hm o hmo) ho
  have notRunning : ∀ (X : Task), X.state ≠ TaskRunning → ¬ (LiveTask S X ∧ Reserves S X) :=
    fun X hX h => hX h.1.1
  have unchangedOwed : S.owed = B.s.owed → ∀ o : Owed, o.task ≠ T'.id → (o ∈ S.owed ↔ o ∈ B.s.owed) := by
    intro hS o _
    rw [hS]
  -- the hold of a retro: the task held for its children, its last implementer's occupant perhaps put in
  by_cases hh : (retroHoldOf B.s T').snd = true
  · obtain ⟨hs, -⟩ := hHold hh
    subst hs
    exact entered_held (frame _ (by rfl) rfl rfl rfl rfl (unchangedOwed rfl) (SameWaitsBut.of_eq rfl _) rfl
      (fun _ _ h => h)) rfl hsnap hap hLE hnoneL (heldRetroAgents_occ _ _)
      (owned_of_sub (a := B.s) (fun _ hw => hw) hsnap.2.2.2.2.2)
  have hh' : (retroHoldOf B.s T').snd = false := by simpa using hh
  -- a wait for the children: the task owns the issue's wait on its children, and holds no occupant
  by_cases hc : childrenHold B T' ended.phase = true
  · obtain ⟨hs, -⟩ := hChildren hh' hc
    subst hs
    exact entered_quiet_none (frame _ (by rfl) rfl rfl rfl rfl (unchangedOwed rfl) (SameWaitsBut.of_eq rfl _) rfl
      (fun _ hu _ => Ne.symm hu)) hLE hsnap hap (notRunning _ awaitingChildren_ne_running) hnoneL
      (owned_of_sub (a := B.s) (fun _ hw => hw) hsnap.2.2.2.2.2)
  have hc' : childrenHold B T' ended.phase = false := by simpa using hc
  -- a group of joined steps: the group's entry
  by_cases hgr : (grouped T' && isStepPlace T' T'.«at») = true
  · have hGr := hGroup hh' hc' hgr
    refine group_entry_keeps hidB hti hlt mb c reason ended hd hsnap hap hgr hT hW hGr h0 ?_
    intro e he
    apply hpos e
    rw [hGr.2, List.drop_append_eq_append_drop]
    exact List.mem_append_left _ he
  have hgr' : (grouped T' && isStepPlace T' T'.«at») = false := by simpa using hgr
  -- an acceptance
  by_cases ha : (stepAt T' T'.«at»).fst.phase = Accepting
  · obtain ⟨hs, -⟩ := hAcc hh' hc' hgr' ha
    subst hs
    exact entered_quiet_none (frame _ (by rfl) rfl rfl rfl rfl (unchangedOwed rfl) (SameWaitsBut.of_eq rfl _) rfl
      (fun _ _ h => h)) hLE hsnap hap (fun h => h.2.2.2.2.2.2 ha) hnoneL
      (owned_of_sub (a := B.s) (fun _ hw => hw) hsnap.2.2.2.2.2)
  -- the agent is busy: the task waits for it
  let waiting : Task := if HoldPoint T' then { T' with retroHeldTold := [] } else T'
  have hwid : waiting.id = T'.id := by simp only [waiting]; split <;> rfl
  have hwat : waiting.«at» = T'.«at» := by simp only [waiting]; split <;> rfl
  have hwstep : stepAt waiting waiting.«at» = stepAt T' T'.«at» := by simp only [waiting]; split <;> rfl
  have hwor : waiting.ownersRetro = T'.ownersRetro := by simp only [waiting]; split <;> rfl
  have hwline : waiting.line = T'.line := by simp only [waiting]; split <;> rfl
  have hwst : waiting.state = TaskRunning := by simp only [waiting]; split <;> exact hT
  have hwwait : waiting.wait = "" := by simp only [waiting]; split <;> exact hW
  let working : State := { B.s with tasks := B.s.tasks.set i waiting }
  by_cases hb : AgentBusy working T' (stepAt T' T'.«at»).fst (claimOf working T' T'.«at»)
  · obtain ⟨hs, heff⟩ := hBusy hh' hc' hgr' ha hb
    subst hs
    refine entered_quiet_none (frame _ (by exact hwid) rfl rfl rfl rfl
      (owedFilter (fun o : Owed => o.task == T'.id && o.place == T'.«at» && o.role == (stepAt T' T'.«at»).fst.role)
        (fun o h => by simp only [Bool.and_eq_true, beq_iff_eq] at h; exact h.1.1) [] (by simp)
        (by rw [List.append_nil]))
      (sameWaits_filter_put B.s.agentWaiters T'.id _ rfl _ (fun _ _ h => waiterCmp_eq h) B.s _ rfl rfl) rfl
      (fun _ _ h => h))
      hLE hsnap hap ?_ hnoneL ?_
    · rintro ⟨⟨-, -, -, ⟨hw, -⟩ | ⟨o, ho, hot, hop, hor⟩⟩, -⟩
      · simp only at hw
        exact absurd hw (by decide)
      · simp only [List.mem_filter, Bool.not_eq_true'] at ho
        have hor' : o.role = (stepAt T' T'.«at»).fst.role := by
          rw [hor]; show (stepAt waiting waiting.«at»).1.role = _; rw [hwstep]
        have hot' : o.task = T'.id := by rw [hot]; exact hwid
        have hop' : o.place = T'.«at» := by rw [hop]; exact hwat
        rw [hot', hop', hor'] at ho
        simp at ho
    · -- every held start is the core's own: the input's of other tasks, and the new one under the `await_agent` the
      -- entry emits, whose id is above 0 (`hpos`)
      rw [heff] at hpos
      simp only [List.append_assoc, List.drop_left] at hpos
      intro w hw
      rcases mem_put hw with hw | rfl
      · exact hsnap.2.2.2.2.2 w (List.mem_filter.1 hw).1
      · have h := hpos _ (List.mem_append_right _ (List.mem_append_right _
          (List.mem_append_left _ List.mem_cons_self)))
        simp only at h ⊢
        intro hz
        rw [hz] at h
        exact absurd h (by decide)
  have mOwed : ∀ o : Owed, (o.task == T'.id && o.place == T'.«at» && o.role == (stepAt T' T'.«at»).fst.role) = true →
      o.task = T'.id := fun o h => by simp only [Bool.and_eq_true, beq_iff_eq] at h; exact h.1.1
  -- a merge the move takes
  by_cases htk : ((stepAt T' T'.«at»).fst.phase == Merging && takesMergeAtMove working waiting) = true
  · obtain ⟨hs, -⟩ := hTake hh' hc' hgr' ha hb htk
    subst hs
    exact entered_quiet_none (frame _ (by exact hwid) rfl rfl rfl rfl (owedFilter _ mOwed [] (by simp)
      (by rw [List.append_nil])) (sameWaits_filter B.s.agentWaiters T'.id B.s _ rfl rfl) rfl (fun _ _ h => h))
      hLE hsnap hap (notRunning _ verifying_ne_running) hnoneL
      (owned_of_sub (a := B.s) (fun _ hw => (List.mem_filter.1 hw).1) hsnap.2.2.2.2.2)
  have htk' : ((stepAt T' T'.«at»).fst.phase == Merging && takesMergeAtMove working waiting) = false := by
    simpa using htk
  -- a merge already made into the issue's base
  by_cases hmb : ((stepAt T' T'.«at»).fst.phase == Merging && waiting.pullState == PullRequestMerged &&
      waiting.pullMergedIntoIssueBase) = true
  · obtain ⟨hs, -⟩ := hBase hh' hc' hgr' ha hb htk' hmb
    subst hs
    refine entered_quiet_none (frame _ (by exact hwid) rfl rfl rfl rfl (owedFilter _ mOwed [] (by simp)
      (by rw [List.append_nil])) (sameWaits_filter B.s.agentWaiters T'.id B.s _ rfl rfl) rfl (fun _ _ h => h))
      hLE hsnap hap ?_ hnoneL (owned_of_sub (a := B.s) (fun _ hw => (List.mem_filter.1 hw).1) hsnap.2.2.2.2.2)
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
  have hSr : S.openRuns = B.s.openRuns := by rw [hs]
  have hSc : S.childrenWait = B.s.childrenWait := by rw [hs]
  have hF := frame waiting (by exact hwid) hSt hSk hSarch hSg (owedFilter _ mOwed extra hx hSo)
    (sameWaits_filter B.s.agentWaiters T'.id B.s S rfl hSw) hSr (fun _ _ h => by rw [hSc]; exact h)
  have hownS : HeldStartsOwned S :=
    owned_of_sub (a := B.s) (fun w hw => by rw [hSw] at hw; exact (List.mem_filter.1 hw).1) hsnap.2.2.2.2.2
  by_cases hcond : B.s.runningAgentsKnown = true ∧ T'.id ≠ "" ∧ claimOf working T' T'.«at» ≠ "" ∧
      (stepAt T' T'.«at»).fst.owner = false ∧ (stepAt T' T'.«at»).fst.phase ≠ Merging
  · obtain ⟨-, hidne, hcne, howner, hmerge⟩ := hcond
    have hnoneS : ∀ y ∈ ({ B.s with runningAgents := leftAgents B.s T'.id } : State).runningAgents,
        y.task ≠ T'.id := by
      intro y hy
      exact hnoneL y hy
    have hI := startIdentity_none hnoneS (stepAt T' T'.«at»).fst (claimOf working T' T'.«at»)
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
    -- the start is owed at the task's place and role
    obtain ⟨on, honS, hont, honp, honr⟩ : ∃ o ∈ S.owed, o.task = T'.id ∧ o.place = T'.«at» ∧
        o.role = (stepAt T' T'.«at»).fst.role := by
      rw [hs]
      exact ⟨_, List.mem_append_right _ (List.mem_singleton_self _), rfl, rfl, rfl⟩
    have hown : ∃ o ∈ S.owed, o.task = waiting.id ∧ o.place = waiting.«at» ∧
        o.role = (stepAt waiting waiting.«at»).1.role :=
      ⟨on, honS, by rw [hwid]; exact hont, by rw [hwat]; exact honp, by rw [hwstep]; exact honr⟩
    have hres : Reserves S waiting :=
      ⟨by rw [hwid]; exact hidne, by rw [hwstep]; exact stepAt_ok_of_claim hcne, by rw [hclaimS]; exact hcne,
        by rw [hwstep]; exact howner, by rw [hwstep]; exact hmerge, by rw [hwstep]; exact ha⟩
    -- the occupant is a row the loader records: the task's live start, or its start the children's wait holds
    have hvrow : RecordedRow S vOcc := by
      refine ⟨rfl, waiting, hF.put_mem, hwid, ?_⟩
      cases hbc : waiting.agentHeldByChildren
      · refine Or.inl ⟨Or.inl ⟨hwat.symm, hwst, hbc, fun hg => ?_, Or.inr hown⟩, ?_⟩
        · have hgT : grouped T' = true := (grouped_congr hwline hwat).symm.trans hg
          exact absurd hgr' (by rw [hgT, isStepPlace_of_grouped hgT]; decide)
        · have h := (reserves_iff_at S waiting).1 hres
          rw [hwat] at h
          exact h
      · exact Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inl
          ⟨hwst, hbc, ⟨hwat.symm, by rw [hwstep]; exact hmerge⟩, Or.inr hown⟩))))))))
    -- the occupant stands: its task waits for nothing, and the entry withdrew every held start of the task
    have hvst : Stands S vOcc := by
      refine ⟨waiting, hF.put_mem, hwid, Or.inr (Or.inr ⟨hwwait, ?_⟩)⟩
      rintro ⟨w, hw, hwt, -, -⟩
      rw [hSw] at hw
      have hne := (List.mem_filter.1 hw).2
      simp only [bne_iff_ne, ne_eq] at hne
      exact hne (hwt.trans hwid)
    refine entered_started hF (v := vOcc) rfl hwat.symm hEA hvmem rfl ?_ ?_ hsnap hap hvrow hvst hownS ?_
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
    · -- the entry forgot every occupant of the task and put in this one alone
      intro y hy hyt
      rw [hra] at hy
      rcases mem_put hy with hy | hy
      · exact absurd hyt (hnoneL y hy)
      · exact hy
  · -- the step reserves no agent: no occupant is put in
    refine entered_quiet_none hF ?_ hsnap hap ?_ ?_ hownS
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
    · intro a ha
      rw [hRS] at ha
      unfold startedAgents at ha
      rw [if_neg (fun h => hcond h)] at ha
      exact hnoneL a ha

end StartAgentStep

/-! ## The per-agent statement over a step function -/

/-- At most one live start per agent at any time: every event the step takes, from a state that meets the invariant
and the reload premise (`RunsBacked`: Go's runner steps each fact on a fresh load of the record, whose open runs hold
the run of every start a fact owed, `Reloaded`, StartAgentWhole.lean), leaves at most one live start per agent. The
merger's hand-off is one of those events; a merge reserves no agent on this core, so this says nothing of a merger's
agent (`MergerHandOff`, `StartAgentExclusive.lean`). Without the reload premise a state of the copy's raw run of events
breaks it (`DeliveredSiblingAlias`, StartAgentRelease.lean).

The step's effects have ids above 0 (`IdsPositive`, the store's `check (id > 0)`) from a last id at or above 0: its ids
do not wrap. A wrap needs about 2^64 effects in one step; in a group's entry it could give a later member's held start
the episode of the first member's, whose wait the later one would then replace (`EpisodeWrap`, CHECK's ruling of
2026-12-21 03:16Z). -/
def StepKeepsOneLiveStart (stepFn : State → Event → State × List Effect) : Prop :=
  ∀ (s : State) (e : Event), AgentInv s → RunsBacked s → IdsPositive (stepFn s e).2 → 0 ≤ s.lastEffect →
    OneLiveStartPerAgent (stepFn s e).1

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
/-- info: 'Workflow.StaleEntry.stale_entry_waiting_refused' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms StaleEntry.stale_entry_waiting_refused
/-- info: 'Workflow.StaleEntry.stale_entry_attestation_refused' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms StaleEntry.stale_entry_attestation_refused
/-- info: 'Workflow.StaleEntry.stale_entry_children_refused' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms StaleEntry.stale_entry_children_refused
/-- info: 'Workflow.StaleEntry.stale_entry_running_reowes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms StaleEntry.stale_entry_running_reowes

end Workflow
