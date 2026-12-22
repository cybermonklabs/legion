import Cores.Workflow.Fact
import Cores.Workflow.StartAgentExclusive
import Cores.Workflow.StartRunFrame

/-!
# At most one live start per agent, beyond the hand-off

`StartAgentExclusive.lean` proves that a hand-off keeps the loader's contract (`RunningSnapshot`) and the occupants of
live starts apart (`OccupantsApart`). This module carries the same two properties through the other places a step
adds an occupant, and through the events that add none:

- `entered_keeps`: each entered key has its exact row if live, each new row stands, and distinct live keys
  reserve different agents. Entry preserves the snapshot of the other tasks.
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

/-- Hide the tasks whose entries are being replaced and their occupants. Keep the queue so that owned-key
uniqueness stays global, like `HeldStartsOwned`. -/
def StartAgentStep.snapshotWithout (s : State) (xs : List String) : State :=
  { s with
    tasks := s.tasks.filter fun t => !xs.contains t.id
    runningAgents := s.runningAgents.filter fun a => !xs.contains a.task }

open StartAgentStep (snapshotWithout)

private theorem outside_snapshotMask {id : String} {xs : List String} (h : !xs.contains id = true) : id ∉ xs := by
  intro hm
  rw [List.contains_iff_mem.2 hm] at h
  contradiction

/-- Removing other tasks leaves the lookup of a retained task unchanged. -/
theorem snapshotWithout_lookup (s : State) (xs : List String) {id : String} (h : id ∉ xs) :
    taskWithId (snapshotWithout s xs) id = taskWithId s id := by
  unfold snapshotWithout taskWithId
  dsimp only
  rw [List.find?_filter]
  apply congrArg (fun p : Task → Bool => s.tasks.find? p)
  funext t
  by_cases he : t.id = id <;> simp [he, h]

private theorem snapshotWithout_missing (s : State) (xs : List String) {id : String} (h : id ∈ xs) :
    taskWithId (snapshotWithout s xs) id = none := by
  unfold snapshotWithout taskWithId
  dsimp only
  rw [List.find?_eq_none]
  intro t ht
  have ho := outside_snapshotMask (List.mem_filter.1 ht).2
  have he : t.id ≠ id := fun hi => ho (hi.symm ▸ h)
  simpa using he

/-- A retained start wait has the same validity before and after the mask. -/
theorem snapshotWithout_valid (s : State) (xs : List String) (w : AgentWaiter) (h : w.task ∉ xs) :
    invalidAgentWait (snapshotWithout s xs) w = invalidAgentWait s w := by
  simp only [← staleWait_eq, staleWait, snapshotWithout_lookup s xs h]
  cases taskWithId s w.task <;> rfl

/-- Removing other tasks also keeps the start wait's validity after clearing its task's wait. -/
theorem snapshotWithout_revivable (s : State) (xs : List String) (w : AgentWaiter) (h : w.task ∉ xs) :
    HeldRelease.RevivableAfterTaskWaitClear (snapshotWithout s xs) w ↔ HeldRelease.RevivableAfterTaskWaitClear s w := by
  cases ht : taskWithId s w.task with
  | none => simp [HeldRelease.RevivableAfterTaskWaitClear, snapshotWithout_lookup s xs h, ht]
  | some t =>
    rw [HeldRelease.revivableAfterTaskWaitClear_iff ((snapshotWithout_lookup s xs h).trans ht),
      HeldRelease.revivableAfterTaskWaitClear_iff ht]
    rfl

private theorem snapshotMemberClauses_without {s : State} (h : SnapshotMemberClauses s) (xs : List String) :
    SnapshotMemberClauses (snapshotWithout s xs) := by
  have hKept {id : String} {t : Task} (ht : t ∈ (taskWithId (snapshotWithout s xs) id).toList) : id ∉ xs := by
    intro hm
    rw [snapshotWithout_missing s xs hm] at ht
    exact List.not_mem_nil ht
  refine ⟨?_, ⟨?_, ?_⟩, h.2.2.1, ?_, ?_, ?_, ?_⟩
  · intro o ho t ht hs
    obtain ⟨ho, hp⟩ := List.mem_filter.1 ho
    rw [snapshotWithout_lookup s xs (outside_snapshotMask hp)] at ht
    exact h.1 o ho t ht hs
  · intro w hw hv t ht hs o ho hot hop
    have hh := hKept ht
    rw [snapshotWithout_valid s xs w hh] at hv
    rw [snapshotWithout_lookup s xs hh] at ht
    exact h.2.1.1 w hw hv t ht hs o ho hot hop
  · intro w hw hr o ho hot hop
    obtain ⟨t, ht, -, -⟩ := hr.2.2
    exact h.2.1.2 w hw ((snapshotWithout_revivable s xs w (hKept ht)).1 hr) o ho hot hop
  · exact fun t ht hw => h.2.2.2.1 t (List.mem_filter.1 ht).1 hw
  · intro o ho t ht
    obtain ⟨ho, hp⟩ := List.mem_filter.1 ho
    rw [snapshotWithout_lookup s xs (outside_snapshotMask hp)] at ht
    exact h.2.2.2.2.1 o ho t ht
  · exact fun t ht hh => h.2.2.2.2.2.1 t (List.mem_filter.1 ht).1 hh
  · exact fun t ht hp hi => h.2.2.2.2.2.2 t (List.mem_filter.1 ht).1 hp hi

private theorem snapshotWithout_nil (s : State) : snapshotWithout s [] = s := by
  have all {α : Type} (l : List α) : l.filter (fun _ => true) = l := List.filter_eq_self.2 (by simp)
  simp [snapshotWithout, all]

private theorem snapshotWithout_retroPlaces {s : State} (h : HeldRelease.RetroOpenOffStepPlaces s) (xs : List String) :
    HeldRelease.RetroOpenOffStepPlaces (snapshotWithout s xs) := by
  intro r hr hRetro t ht htId
  exact h r hr hRetro t (List.mem_filter.1 ht).1 htId

/-- During entry the tasks of `xs` may have left their old starts without recording their new ones.
The snapshot still covers the live keys and records the standing rows of every other task. -/
def SnapshotBut (s : State) (xs : List String) : Prop :=
  s.runningAgentsKnown = true ∧ s.runningAgents.Pairwise OccBefore ∧
    (∀ t ∈ s.tasks, t.id ∉ xs → ∀ p, LiveKey s t p → ReservesAt s t p →
      ∃ a ∈ s.runningAgents, a.task = t.id ∧ a.place = p ∧ a.childrenHeld = false ∧
        Occupies a (startIdentity s (memberView t p) (stepAt t p).1 (claimOf s t p))) ∧
    (∀ a ∈ s.runningAgents, a.task ∉ xs → RecordedRow s a) ∧
    (∀ a ∈ s.runningAgents, a.task ∉ xs → Stands s a) ∧
    (HeldStartsOwned s ∧ HeldRelease.RetroOpenOffStepPlaces (snapshotWithout s xs)) ∧
    SnapshotMemberClauses (snapshotWithout s xs)

/-- The occupants of live starts apart, but for pairs with a task of `xs`. -/
def ApartBut (s : State) (xs : List String) : Prop :=
  ∀ a ∈ s.runningAgents, ∀ b ∈ s.runningAgents, (a.task, a.place) ≠ (b.task, b.place) → a.task ∉ xs →
    b.task ∉ xs → a.childrenHeld = false → b.childrenHeld = false → LiveKeyId s a.task a.place →
      LiveKeyId s b.task b.place →
      agentsMatch ⟨a.agent, a.claimAgent⟩ ⟨b.agent, b.claimAgent⟩ = false

theorem snapshotBut_of {s : State} (h : RunningSnapshot s) (xs : List String) : SnapshotBut s xs :=
  ⟨h.1, h.2.1, fun t ht _ => h.2.2.1 t ht, fun a ha _ => h.rows a ha, fun a ha _ => h.stands a ha,
    ⟨h.owned, snapshotWithout_retroPlaces h.retroPlaces xs⟩, snapshotMemberClauses_without h.members xs⟩

theorem apartBut_of' {s : State} (h : OccupantsApart s) (xs : List String) : ApartBut s xs :=
  fun a ha b hb hab _ _ hac hbc hla hlb => h a ha b hb hab hac hbc hla hlb

theorem snapshot_of_nil {s : State} (h : SnapshotBut s []) (hm : SnapshotMemberClauses s) : RunningSnapshot s :=
  RunningSnapshot.of_parts h.1 h.2.1 (fun t ht => h.2.2.1 t ht (by simp))
    (fun a ha => h.2.2.2.1 a ha (by simp)) (fun a ha => h.2.2.2.2.1 a ha (by simp))
    h.2.2.2.2.2.1.1 hm (by simpa only [snapshotWithout_nil] using h.2.2.2.2.2.1.2)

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

/-- An entry keeps every other indexed task and the data its recorded rows read. -/
theorem EntryFrame.rowFrame {B S : State} {i : Nat} {x : String} {X : Task}
    (F : EntryFrame B S i x X) (hgen : S.generation = B.generation)
    (howed : ∀ o : Owed, o.task ≠ x → (o ∈ S.owed ↔ o ∈ B.owed))
    (hruns : ∀ r : OpenRun, r.task ≠ x → (r ∈ S.openRuns ↔ r ∈ B.openRuns))
    (hchild : ∀ u : Task, u.id ≠ x → B.childrenWait.owner ≠ u.id → S.childrenWait.owner ≠ u.id) :
    EntryRowFrame B S x := by
  refine ⟨?_, F.arch, hgen, howed, hruns, F.waits, F.valid, hchild⟩
  intro u hu hux
  obtain ⟨j, hj, hju⟩ := List.mem_iff_getElem.1 hu
  have hji : j ≠ i := by
    intro he
    subst j
    apply hux
    rw [← F.indexId, List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hj, Option.getD_some, hju]
  rw [F.tasks]
  exact List.mem_iff_getElem.2 ⟨j, by simpa using hj, by rw [List.getElem_set_ne (Ne.symm hji)]; exact hju⟩

private theorem EntryFrame.lookupOther {B S : State} {i : Nat} {x : String} {X : Task}
    (F : EntryFrame B S i x X) {y : String} (hy : y ≠ x) :
    taskWithId S y = taskWithId B y := by
  have hX := F.indexId.trans F.putId.symm
  have hi : taskIndex S.tasks y = taskIndex B.tasks y := by
    rw [F.tasks]
    exact taskIndex_map (map_id_set hX) y
  rw [taskWithId_eq S, taskWithId_eq B, hi]
  split
  · rename_i hFound
    have hne : i ≠ (taskIndex B.tasks y).1 := by
      intro he
      apply hy
      rw [← (C5Frames.taskIndex_found hFound).2.2, ← he, F.indexId]
    rw [F.tasks, List.getD_eq_getElem?_getD, List.getD_eq_getElem?_getD, List.getElem?_set_ne hne]
  · rfl

theorem EntryFrame.lookupSelf {B S : State} {i : Nat} {x : String} {X : Task}
    (F : EntryFrame B S i x X) : taskWithId S x = some X := by
  have hi : taskIndex S.tasks x = (i, true) := by
    rw [F.tasks, taskIndex_map (map_id_set (F.indexId.trans F.putId.symm)), ← F.indexId]
    exact C5Frames.taskIndex_nodup F.distinct F.index
  rw [taskWithId_eq, hi, F.tasks]
  simp [C5Frames.getD_set_self F.index]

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

private theorem EntryFrame.memberAgent {B S : State} {i : Nat} {x : String} {X : Task} (F : EntryFrame B S i x X)
    (hR : EntryAgents B.runningAgents S.runningAgents x) {u : Task} (hux : u.id ≠ x) (p : Int64) :
    startIdentity S (memberView u p) (stepAt u p).1 (claimOf S u p) =
      startIdentity B (memberView u p) (stepAt u p).1 (claimOf B u p) := by
  unfold startIdentity
  rw [claimOf_frame F.arch, F.known, hR.find? (fun y hy => by
    have h0 : (y.task == (memberView u p).id) = false := by rw [hy]; simpa [memberView] using Ne.symm hux
    simp only [h0, Bool.false_and])]

private theorem EntryFrame.liveKeyId {B S : State} {i : Nat} {x : String} {X : Task} (F : EntryFrame B S i x X)
    (FR : EntryRowFrame B S x) {z : String} {p : Int64} (hz : z ≠ x)
    (h : LiveKeyId S z p) : LiveKeyId B z p := by
  obtain ⟨u, hu, huz, hkey, hres⟩ := h
  have hux : u.id ≠ x := huz ▸ hz
  exact ⟨u, F.other hu hux, huz, (FR.keeps.liveKey hux _).1 hkey, (FR.keeps.reservesAt _ _).1 hres⟩

theorem EntryFrame.retroPlaces {B S : State} {i : Nat} {x : String} {X : Task}
    (F : EntryFrame B S i x X) (h : SnapshotBut B [x]) (hRuns : S.openRuns.Sublist B.openRuns)
    (hOwn : ∀ r ∈ S.openRuns, r.retroOpen = true → r.task = x → isStepPlace X r.place = false) :
    HeldRelease.RetroOpenOffStepPlaces S := by
  intro r hr hRetro u hu hi
  by_cases hId : u.id = x
  · rw [F.same hu hId]
    exact hOwn r hr hRetro (hi.symm.trans hId)
  · have hKept : u ∈ (snapshotWithout B [x]).tasks :=
      List.mem_filter.2 ⟨F.other hu hId, by simpa using hId⟩
    exact h.2.2.2.2.2.1.2 r (hRuns.subset hr) hRetro u hKept hi

theorem entry_member_clauses {B S : State} {i : Nat} {x : String} {X : Task}
    (F : EntryFrame B S i x X) (FR : EntryRowFrame B S x)
    (hE : EntryAgents B.runningAgents S.runningAgents x)
    (h : SnapshotMemberClauses (snapshotWithout B [x]))
    (hAgent : ∀ o ∈ S.runningAgents, o.task = x → ∀ t ∈ (taskWithId S o.task).toList,
      memberStanding t o.place = true → o.agent = (stepAt t o.place).1.agent)
    (hEmpty : ∀ o ∈ S.runningAgents, o.task = x → ∀ t ∈ (taskWithId S o.task).toList, t.wait = "")
    (hWait : ∀ w ∈ S.agentWaiters, w.task = x → invalidAgentWait S w = "" →
      ∀ t ∈ (taskWithId S w.task).toList, memberStanding t w.place = true →
        ∀ o ∈ S.owed, o.task = w.task → o.place ≠ w.place)
    (hClear : ∀ w ∈ S.agentWaiters, w.task = x → HeldRelease.RevivableAfterTaskWaitClear S w →
      ∀ o ∈ S.owed, o.task = w.task → o.place ≠ w.place)
    (hUnique : HeldRelease.CurrentOwnedKeysUnique S)
    (hTaskWait : X.wait = WaitAgent → grouped X = false)
    (hHeld : X.agentHeldByChildren = true → X.state = TaskAwaitingChildren)
    (hOwner : S.childrenWait.owner ≠ "" → S.childrenWait.owner = x → X.state = TaskAwaitingChildren)
    (hChildren : S.childrenWait.owner = B.childrenWait.owner ∨ S.childrenWait.owner = x) :
    SnapshotMemberClauses S := by
  let M := snapshotWithout B [x]
  have lookup {y : String} (hy : y ≠ x) : taskWithId S y = taskWithId M y :=
    (F.lookupOther hy).trans (snapshotWithout_lookup _ _ (by simpa using hy)).symm
  have tasks {t : Task} (ht : t ∈ S.tasks) (hy : t.id ≠ x) : t ∈ M.tasks :=
    List.mem_filter.2 ⟨F.other ht hy, by simpa using hy⟩
  have occ {o : AgentOccupant} (ho : o ∈ S.runningAgents) (hy : o.task ≠ x) : o ∈ M.runningAgents :=
    List.mem_filter.2 ⟨hE.mem ho hy, by simpa using hy⟩
  have waits {w : AgentWaiter} (hw : w ∈ S.agentWaiters) (hy : w.task ≠ x) : w ∈ M.agentWaiters :=
    (F.waits w hy).1 hw
  refine ⟨?_, ⟨?_, ?_⟩, hUnique, ?_, ?_, ?_, ?_⟩
  · intro o ho t ht hs
    by_cases he : o.task = x
    · exact hAgent o ho he t ht hs
    · rw [lookup he] at ht
      exact h.1 o (occ ho he) t ht hs
  · intro w hw hv t ht hs o ho htow
    by_cases he : w.task = x
    · exact hWait w hw he hv t ht hs o ho htow
    · have how : o.task ≠ x := htow ▸ he
      rw [lookup he] at ht
      rw [F.valid w he, ← snapshotWithout_valid B [x] w (by simpa using he)] at hv
      exact h.2.1.1 w (waits hw he) hv t ht hs o ((FR.owed o how).1 ho) htow
  · intro w hw hr o ho htow
    by_cases he : w.task = x
    · exact hClear w hw he hr o ho htow
    · have how : o.task ≠ x := htow ▸ he
      have hWitness := hr
      obtain ⟨-, -, t, ht, -, -⟩ := hWitness
      rw [lookup he] at ht
      have hLookup : taskWithId M w.task = some t := by
        cases hl : taskWithId M w.task with
        | none => simp [hl] at ht
        | some u => exact congrArg some (show t = u by simpa [hl] using ht).symm
      rw [HeldRelease.revivableAfterTaskWaitClear_iff ((lookup he).trans hLookup)] at hr
      have hrM : HeldRelease.RevivableAfterTaskWaitClear M w :=
        (HeldRelease.revivableAfterTaskWaitClear_iff hLookup).2 (by
          simpa [WantsWait, claimOf, M, snapshotWithout, FR.arch, FR.gen] using hr)
      exact h.2.1.2 w (waits hw he) hrM o ((FR.owed o how).1 ho) htow
  · intro t ht hw
    by_cases he : t.id = x
    · rw [F.same ht he] at hw ⊢
      exact hTaskWait hw
    · exact h.2.2.2.1 t (tasks ht he) hw
  · intro o ho t ht
    by_cases he : o.task = x
    · exact hEmpty o ho he t ht
    · rw [lookup he] at ht
      exact h.2.2.2.2.1 o (occ ho he) t ht
  · intro t ht hh
    by_cases he : t.id = x
    · rw [F.same ht he] at hh ⊢
      exact hHeld hh
    · exact h.2.2.2.2.2.1 t (tasks ht he) hh
  · intro t ht hn hi
    by_cases he : t.id = x
    · rw [F.same ht he]
      exact hOwner hn (hi.trans he)
    · rcases hChildren with hc | hc
      · exact h.2.2.2.2.2.2 t (tasks ht he) (hc ▸ hn) (hc ▸ hi)
      · exact (he (hi.symm.trans hc)).elim

theorem inactive_entry_member_clauses {B S : State} {i : Nat} {x : String} {X : Task}
    (F : EntryFrame B S i x X) (FR : EntryRowFrame B S x)
    (hE : EntryAgents B.runningAgents S.runningAgents x)
    (hs : SnapshotBut B [x])
    (hStand : ∀ p, memberStanding X p = false)
    (hClear : ∀ p, memberStanding { X with wait := "" } p = false)
    (hUnique : HeldRelease.CurrentOwnedKeysUnique S) (hTaskWait : X.wait = WaitAgent → grouped X = false)
    (hEmpty : X.wait = "" ∨ ∀ o ∈ S.runningAgents, o.task ≠ x)
    (hHeld : X.agentHeldByChildren = true → X.state = TaskAwaitingChildren)
    (hOwner : S.childrenWait.owner ≠ "" → S.childrenWait.owner = x → X.state = TaskAwaitingChildren)
    (hChildren : S.childrenWait.owner = B.childrenWait.owner ∨ S.childrenWait.owner = x) :
    SnapshotMemberClauses S := by
  have hTask : ∀ {id : String} {t : Task}, id = x → t ∈ (taskWithId S id).toList → t = X := by
    intro id t hid ht
    rw [hid, F.lookupSelf, Option.toList_some, List.mem_singleton] at ht
    exact ht
  refine entry_member_clauses F FR hE hs.2.2.2.2.2.2 ?_ ?_ ?_ ?_
    hUnique hTaskWait hHeld hOwner hChildren
  · intro o _ ho t ht hst
    rw [hTask ho ht, hStand] at hst
    contradiction
  · intro o ho he t ht
    rcases hEmpty with hw | hn
    · rwa [hTask he ht]
    · exact (hn o ho he).elim
  · intro w _ he _ t ht hst
    rw [hTask he ht, hStand] at hst
    contradiction
  · intro w _ he hReady
    have hLookup : taskWithId S w.task = some X := by rw [he, F.lookupSelf]
    have hStanding := ((HeldRelease.revivableAfterTaskWaitClear_iff hLookup).1 hReady).2.2.2.2.1
    rw [hClear] at hStanding
    contradiction

/-- Compose per-key entry facts with the unaffected tasks' snapshot. -/
theorem entered_keeps {B S : State} {i : Nat} {x : String} {X : Task} (F : EntryFrame B S i x X)
    (FR : EntryRowFrame B S x) (hE : EntryAgents B.runningAgents S.runningAgents x)
    (hsnap : SnapshotBut B [x]) (hap : ApartBut B [x])
    (hcover : ∀ p, LiveKey S X p → ReservesAt S X p → ∃ a ∈ S.runningAgents, a.task = x ∧ a.place = p ∧
      a.childrenHeld = false ∧ Occupies a (startIdentity S (memberView X p) (stepAt X p).1 (claimOf S X p)))
    (hrows : ∀ a ∈ S.runningAgents, a.task = x → RecordedRow S a)
    (hstands : ∀ a ∈ S.runningAgents, a.task = x → Stands S a) (hown : HeldStartsOwned S)
    (hmembers : SnapshotMemberClauses S) (hretro : HeldRelease.RetroOpenOffStepPlaces S)
    (hfree : ∀ v ∈ S.runningAgents, v.task = x → v.childrenHeld = false → LiveKeyId S x v.place →
      ∀ b ∈ S.runningAgents, (v.task, v.place) ≠ (b.task, b.place) → b.childrenHeld = false →
        LiveKeyId S b.task b.place → agentsMatch ⟨v.agent, v.claimAgent⟩ ⟨b.agent, b.claimAgent⟩ = false) :
    RunningSnapshot S ∧ OccupantsApart S := by
  obtain ⟨hk, hsorted, hcov, hrec, hst, -, -⟩ := hsnap
  refine ⟨RunningSnapshot.of_parts (by rw [F.known]; exact hk) (hE.sorted hsorted) ?_ ?_ ?_ hown hmembers hretro, ?_⟩
  · intro u hu p hkey hres
    by_cases hux : u.id = x
    · have huX : u = X := F.same hu hux
      rw [huX] at hkey hres ⊢
      obtain ⟨a, ha, hat, hap, hac, hao⟩ := hcover p hkey hres
      exact ⟨a, ha, hat.trans F.putId.symm, hap, hac, hao⟩
    · obtain ⟨a, ha, hat, hap, hac, hao⟩ :=
        hcov u (F.other hu hux) (by simpa using hux) p ((FR.keeps.liveKey hux p).1 hkey)
          ((FR.keeps.reservesAt u p).1 hres)
      exact ⟨a, hE.keep ha (by rw [hat]; exact hux), hat, hap, hac, by rw [F.memberAgent hE hux]; exact hao⟩
  · intro a ha
    by_cases hax : a.task = x
    · exact hrows a ha hax
    · exact FR.keeps.recorded hax (hrec a (hE.mem ha hax) (by simpa using hax))
  · intro a ha
    by_cases hax : a.task = x
    · exact hstands a ha hax
    · exact FR.keeps.stands hax (hst a (hE.mem ha hax) (by simpa using hax))
  · intro a ha b hb hab hac hbc hla hlb
    by_cases hax : a.task = x
    · exact hfree a ha hax hac (by rw [← hax]; exact hla) b hb hab hbc hlb
    · by_cases hbx : b.task = x
      · rw [agentsMatch_comm]
        exact hfree b hb hbx hbc (by rw [← hbx]; exact hlb) a ha (fun h => hab h.symm) hac hla
      · exact hap a (hE.mem ha hax) b (hE.mem hb hbx) hab (by simpa using hax) (by simpa using hbx) hac hbc
          (F.liveKeyId FR hax hla) (F.liveKeyId FR hbx hlb)


private theorem entry_no_own_rows {B S : State} {i : Nat} {x : String} {X : Task}
    (F : EntryFrame B S i x X) (FR : EntryRowFrame B S x)
    (hE : EntryAgents B.runningAgents S.runningAgents x)
    (hsnap : SnapshotBut B [x]) (hap : ApartBut B [x])
    (hNoRow : ∀ a ∈ S.runningAgents, a.task ≠ x)
    (hNoLive : ∀ p, LiveKey S X p → ¬ ReservesAt S X p)
    (hOwned : HeldStartsOwned S) (hMembers : SnapshotMemberClauses S)
    (hRetro : HeldRelease.RetroOpenOffStepPlaces S) :
    RunningSnapshot S ∧ OccupantsApart S :=
  entered_keeps F FR hE hsnap hap (fun p hk hr => (hNoLive p hk hr).elim)
    (fun a ha hx => (hNoRow a ha hx).elim) (fun a ha hx => (hNoRow a ha hx).elim)
    hOwned hMembers hRetro (fun a ha hx => (hNoRow a ha hx).elim)

private theorem entry_drops_own_queue {B S : State} {i : Nat} {x : String} {X : Task}
    (F : EntryFrame B S i x X) (FR : EntryRowFrame B S x)
    (hE : EntryAgents B.runningAgents S.runningAgents x)
    (hsnap : SnapshotBut B [x]) (hap : ApartBut B [x])
    (hNoRow : ∀ a ∈ S.runningAgents, a.task ≠ x)
    (hNoLive : ∀ p, LiveKey S X p → ¬ ReservesAt S X p)
    (hw : S.agentWaiters = B.agentWaiters.filter (·.task != x))
    (hTaskWait : X.wait ≠ WaitAgent) (hFlag : X.agentHeldByChildren = false)
    (hOwner : S.childrenWait.owner ≠ "" → S.childrenWait.owner ≠ x)
    (hChildren : S.childrenWait.owner = B.childrenWait.owner) (hRetro : HeldRelease.RetroOpenOffStepPlaces S) :
    RunningSnapshot S ∧ OccupantsApart S := by
  have hNoWait : ∀ w ∈ S.agentWaiters, w.task ≠ x := by
    intro w hw'
    rw [hw, List.mem_filter] at hw'
    exact fun he => by simp [he] at hw'
  have hHeld : HeldStartsOwned S := by
    intro w hw'
    rw [hw, List.mem_filter] at hw'
    exact hsnap.2.2.2.2.2.1.1 w hw'.1
  have hU : HeldRelease.CurrentOwnedKeysUnique S :=
    HeldRelease.CurrentOwnedKeysUnique.sublist hsnap.2.2.2.2.2.2.2.2.1 FR.gen (by
      rw [hw]
      exact List.filter_sublist)
  have hMem := entry_member_clauses F FR hE hsnap.2.2.2.2.2.2
    (fun a ha hx => (hNoRow a ha hx).elim) (fun a ha hx => (hNoRow a ha hx).elim)
    (fun w hw' hx => (hNoWait w hw' hx).elim) (fun w hw' hx => (hNoWait w hw' hx).elim)
    hU (fun he => (hTaskWait he).elim)
    (fun he => (Bool.false_ne_true (hFlag.symm.trans he)).elim)
    (fun hn he => (hOwner hn he).elim) (Or.inl hChildren)
  exact entry_no_own_rows F FR hE hsnap hap hNoRow hNoLive hHeld hMem hRetro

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

/-- A calm change away from tasks whose starts are being replaced. -/
structure CalmBut (X Y : State) (xs : List String) : Prop where
  known : Y.runningAgentsKnown = X.runningAgentsKnown
  arch : Y.ownArchitect = X.ownArchitect
  agents : Y.runningAgents = X.runningAgents
  ids : Y.tasks.map (·.id) = X.tasks.map (·.id)
  live : ∀ u ∈ Y.tasks, u.id ∉ xs → LiveTask Y u → Reserves Y u → ∃ u0 ∈ X.tasks, u0.id = u.id ∧
    u0.line = u.line ∧ u0.«at» = u.«at» ∧ u0.ownersRetro = u.ownersRetro ∧ LiveTask X u0

def Calm.but {X Y : State} (hc : Calm X Y) (xs : List String) : CalmBut X Y xs :=
  ⟨hc.known, hc.arch, hc.agents, hc.ids, fun u hu _ => hc.live u hu⟩

/-- A calm edit also transports the live member keys and the recorded rows not being replaced. -/
structure SnapshotCalmBut (X Y : State) (xs : List String) : Prop where
  frame : CalmBut X Y xs
  members : ∀ u ∈ Y.tasks, u.id ∉ xs → ∀ p, MemberLive Y u p → ReservesAt Y u p →
    ∃ u0 ∈ X.tasks, u0.id = u.id ∧ u0.line = u.line ∧ u0.ownersRetro = u.ownersRetro ∧ MemberLive X u0 p
  rows : ∀ a ∈ X.runningAgents, a.task ∉ xs → RecordedRow X a → RecordedRow Y a
  stands : ∀ a ∈ X.runningAgents, a.task ∉ xs → Stands X a → Stands Y a
  owned : HeldStartsOwned X → HeldStartsOwned Y

abbrev SnapshotCalm (X Y : State) := SnapshotCalmBut X Y []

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

private theorem reservesAt_calm {X Y : State} {xs : List String} (h : CalmBut X Y xs) {u u0 : Task} (i0 : u0.id = u.id)
    (l0 : u0.line = u.line) (o0 : u0.ownersRetro = u.ownersRetro) (p : Int64) :
    ReservesAt Y u p ↔ ReservesAt X u0 p := by
  have hs : stepAt u0 p = stepAt u p := by unfold stepAt; rw [l0]
  have hc : claimOf X u0 p = claimOf Y u p := by unfold claimOf; rw [hs, o0, h.arch]
  unfold ReservesAt
  rw [hs, hc, i0]

private theorem memberAgent_calm {X Y : State} {xs : List String} (h : CalmBut X Y xs) {u u0 : Task}
    (i0 : u0.id = u.id)
    (l0 : u0.line = u.line) (o0 : u0.ownersRetro = u.ownersRetro) (p : Int64) :
    startIdentity Y (memberView u p) (stepAt u p).1 (claimOf Y u p) =
      startIdentity X (memberView u0 p) (stepAt u0 p).1 (claimOf X u0 p) := by
  have hs : stepAt u0 p = stepAt u p := by unfold stepAt; rw [l0]
  have hc : claimOf X u0 p = claimOf Y u p := by unfold claimOf; rw [hs, o0, h.arch]
  unfold startIdentity
  simp only [memberView, hs, hc, h.known, h.agents, i0]

private theorem SnapshotCalmBut.key {X Y : State} {xs : List String} (hc : SnapshotCalmBut X Y xs)
    {u : Task} (hu : u ∈ Y.tasks) (hux : u.id ∉ xs) {p : Int64} (hk : LiveKey Y u p)
    (hr : ReservesAt Y u p) :
    ∃ u0 ∈ X.tasks, u0.id = u.id ∧ u0.line = u.line ∧ u0.ownersRetro = u.ownersRetro ∧
      LiveKey X u0 p ∧ ReservesAt X u0 p := by
  rcases hk with ⟨hp, hl⟩ | hm
  · obtain ⟨u0, hu0, i0, l0, a0, o0, hl0⟩ :=
      hc.frame.live u hu hux hl (by rw [reserves_iff_at, ← hp]; exact hr)
    exact ⟨u0, hu0, i0, l0, o0, Or.inl ⟨hp.trans a0.symm, hl0⟩, (reservesAt_calm hc.frame i0 l0 o0 p).1 hr⟩
  · obtain ⟨u0, hu0, i0, l0, o0, hm0⟩ := hc.members u hu hux p hm hr
    exact ⟨u0, hu0, i0, l0, o0, Or.inr hm0, (reservesAt_calm hc.frame i0 l0 o0 p).1 hr⟩

private theorem SnapshotCalmBut.keyId {X Y : State} {xs : List String} (hc : SnapshotCalmBut X Y xs)
    {z : String} {p : Int64} (hz : z ∉ xs) (h : LiveKeyId Y z p) : LiveKeyId X z p := by
  obtain ⟨u, hu, huz, hk, hr⟩ := h
  obtain ⟨u0, hu0, h0, -, -, hk0, hr0⟩ := hc.key hu (huz ▸ hz) hk hr
  exact ⟨u0, hu0, h0.trans huz, hk0, hr0⟩

/-- A calm change preserves the snapshot and apartness away from the tasks being replaced. -/
theorem calm_keeps_but {X Y : State} {xs : List String} (hc : SnapshotCalmBut X Y xs) (hsnap : SnapshotBut X xs)
    (hap : ApartBut X xs) (hd : C5Frames.DistinctTasks X) (hm : SnapshotMemberClauses (snapshotWithout Y xs))
    (hr : HeldRelease.RetroOpenOffStepPlaces (snapshotWithout Y xs)) :
    SnapshotBut Y xs ∧ ApartBut Y xs ∧ C5Frames.DistinctTasks Y := by
  obtain ⟨hk, hsorted, hcov, hrec, hst, ⟨hown, -⟩, -⟩ := hsnap
  refine ⟨⟨by rw [hc.frame.known]; exact hk, by rw [hc.frame.agents]; exact hsorted, ?_, ?_, ?_,
    ⟨hc.owned hown, hr⟩, hm⟩, ?_, ?_⟩
  · intro u hu hux p hl hr
    obtain ⟨u0, hu0, i0, l0, o0, hk0, hr0⟩ := hc.key hu hux hl hr
    obtain ⟨a, ha, hat, hap, hac, hao⟩ := hcov u0 hu0 (i0 ▸ hux) p hk0 hr0
    exact ⟨a, hc.frame.agents.symm ▸ ha, hat.trans i0, hap, hac, by rw [memberAgent_calm hc.frame i0 l0 o0]; exact hao⟩
  · intro a ha hax
    rw [hc.frame.agents] at ha
    exact hc.rows a ha hax (hrec a ha hax)
  · intro a ha hax
    rw [hc.frame.agents] at ha
    exact hc.stands a ha hax (hst a ha hax)
  · intro a ha b hb hab hax hbx hac hbc hla hlb
    rw [hc.frame.agents] at ha hb
    exact hap a ha b hb hab hax hbx hac hbc (hc.keyId hax hla) (hc.keyId hbx hlb)
  · unfold C5Frames.DistinctTasks
    rw [hc.frame.ids]
    exact hd

theorem calm_keeps {X Y : State} (hc : SnapshotCalm X Y) (h : AgentInv X) (hm : SnapshotMemberClauses Y)
    (hr : HeldRelease.RetroOpenOffStepPlaces Y) :
    AgentInv Y := by
  obtain ⟨h1, h2, h3⟩ := calm_keeps_but hc (snapshotBut_of h.1 []) (apartBut_of' h.2.1 []) h.2.2
    (by rw [snapshotWithout_nil]; exact hm)
    (by rw [snapshotWithout_nil]; exact hr)
  exact ⟨snapshot_of_nil h1 hm, apart_of_nil h2, h3⟩

theorem calm_keeps_but' {X Y : State} {x : String} (hc : SnapshotCalmBut X Y [x]) (h : AgentInvBut X x)
    (hm : SnapshotMemberClauses (snapshotWithout Y [x]))
    (hr : HeldRelease.RetroOpenOffStepPlaces (snapshotWithout Y [x])) : AgentInvBut Y x :=
  calm_keeps_but hc h.1 h.2.1 h.2.2 hm hr

/-- A change that keeps the tasks, the occupants, the agents known and the architect, owes no task that was not
owed, and keeps every task's held start at its place held, is calm. -/
theorem calm_of_tasks {X Y : State} (ht : Y.tasks = X.tasks) (hk : Y.runningAgentsKnown = X.runningAgentsKnown)
    (ha : Y.ownArchitect = X.ownArchitect) (hr : Y.runningAgents = X.runningAgents)
    (ho : ∀ o ∈ Y.owed, o ∈ X.owed) (hw : ∀ u ∈ X.tasks, MemberWaitsAt X u → MemberWaitsAt Y u) : Calm X Y := by
  refine ⟨hk, ha, hr, by rw [ht], fun u hu hl _ => ⟨u, by rw [← ht]; exact hu, rfl, rfl, rfl, rfl, ?_⟩⟩
  obtain ⟨h1, h2, h3, h4⟩ := hl
  refine ⟨h1, h2, h3, ?_⟩
  rcases h4 with ⟨hw0, hnw⟩ | ⟨o, hoY, hot⟩
  · exact Or.inl ⟨hw0, fun hX => hnw (hw u (by rw [← ht]; exact hu) hX)⟩
  · exact Or.inr ⟨o, ho o hoY, hot⟩

theorem snapshotCalmBut_of_tasks {X Y : State} {xs : List String} (ht : Y.tasks = X.tasks)
    (hk : Y.runningAgentsKnown = X.runningAgentsKnown) (ha : Y.ownArchitect = X.ownArchitect)
    (hr : Y.runningAgents = X.runningAgents) (ho : ∀ o ∈ Y.owed, o ∈ X.owed)
    (hw : ∀ u ∈ X.tasks, MemberWaitsAt X u → MemberWaitsAt Y u) (hg : Y.generation = X.generation)
    (hru : ∀ r ∈ Y.openRuns, r ∈ X.openRuns)
    (hrows : ∀ a ∈ X.runningAgents, a.task ∉ xs → RecordedRow X a → RecordedRow Y a)
    (hst : ∀ a ∈ X.runningAgents, a.task ∉ xs → Stands X a → Stands Y a)
    (hown : HeldStartsOwned X → HeldStartsOwned Y) : SnapshotCalmBut X Y xs := by
  refine ⟨(calm_of_tasks ht hk ha hr ho hw).but xs, ?_, hrows, hst, hown⟩
  rintro u hu _ p ⟨h1, h2, h3, hc⟩ _
  refine ⟨u, ht ▸ hu, rfl, rfl, rfl, h1, h2, h3, ?_⟩
  rcases hc with ⟨r, hm, r1, r2, r3⟩ | ⟨o, hm, o1, o2⟩
  · exact Or.inl ⟨r, hru r hm, r1, r2.trans hg, r3⟩
  · exact Or.inr ⟨o, ho o hm, o1, o2⟩

/-- A change that keeps the agent queue keeps every held start held. -/
theorem waits_of_eq {X Y : State} (h : Y.agentWaiters = X.agentWaiters) (hg : Y.generation = X.generation)
    (ht : Y.tasks = X.tasks) (ha : Y.ownArchitect = X.ownArchitect) :
    ∀ u ∈ X.tasks, MemberWaitsAt X u → MemberWaitsAt Y u := by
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

private theorem minted_owned {B S : Stepping} (h : Rows.EnterExact.Mints B S) (hB : HeldStartsOwned B.s)
    (hp : ∀ f ∈ S.effects.drop B.effects.length, 0 < f.id) : HeldStartsOwned S.s := by
  obtain ⟨es, hes, -, hnum, hwait⟩ := h
  rw [hes, List.drop_left] at hp
  intro w hw
  rcases hwait w hw with ⟨w0, hw0, h0⟩ | ⟨k, hk0, hk, he⟩
  · rw [h0]
    exact hB w0 hw0
  · have hj : k - 1 < es.length := by omega
    have hmem : es.getD (k - 1) default ∈ es := by
      rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hj, Option.getD_some]
      exact List.getElem_mem hj
    have hn := hnum (k - 1) hj
    rw [show k - 1 + 1 = k by omega, ← he] at hn
    exact ne_of_gt (hn ▸ hp _ hmem)

private theorem endUnnamedGroupRun_mints (named : Nat) (st : Stepping) (r : OpenRun) :
    Rows.EnterExact.Mints st (endUnnamedGroupRun named st r) := by
  unfold endUnnamedGroupRun
  split
  · exact Rows.EnterExact.mints_refl _
  · unfold endRunStopped
    dsimp only
    split
    · exact Rows.EnterExact.mints_trans (Rows.EnterExact.mints_mootOwed _ _ _) (Rows.EnterExact.mints_emit _ _)
    · exact Rows.EnterExact.mints_emit _ _

private theorem endGroupEntryRuns_mints (st : Stepping) (t : Task) (last : Int64) :
    Rows.EnterExact.Mints st (endGroupEntryRuns st t last) := by
  have walk : ∀ (rs : List OpenRun) (x : Stepping),
      Rows.EnterExact.Mints x (rs.foldl (endUnnamedGroupRun st.effects.length) x) := by
    intro rs
    induction rs with
    | nil => exact Rows.EnterExact.mints_refl
    | cons r rs ih =>
      intro x
      exact Rows.EnterExact.mints_trans (endUnnamedGroupRun_mints _ x r) (ih _)
  unfold endGroupEntryRuns
  exact Rows.EnterExact.mints_trans (walk _ _) (Rows.EnterExact.mints_same rfl rfl fun w hw => ⟨w, hw, rfl⟩)

private theorem endUnnamedGroupRun_foreignOwed (named : Nat) (st : Stepping) (r : OpenRun) (o : Owed)
    (hne : o.task ≠ r.task) : o ∈ (endUnnamedGroupRun named st r).s.owed ↔ o ∈ st.s.owed := by
  unfold endUnnamedGroupRun
  split
  · exact Iff.rfl
  · unfold endRunStopped
    dsimp only
    split
    · rw [emit_eq, mootOwed_eq, List.mem_filter]
      simp [hne]
    · exact Iff.rfl

private theorem endGroupEntryRuns_foreignOwed (st : Stepping) (t : Task) (last : Int64) (o : Owed)
    (hne : o.task ≠ t.id) : o ∈ (endGroupEntryRuns st t last).s.owed ↔ o ∈ st.s.owed := by
  have walk : ∀ (rs : List OpenRun) (x : Stepping), (∀ r ∈ rs, r.task = t.id) →
      o ∈ (rs.foldl (endUnnamedGroupRun st.effects.length) x).s.owed ↔ o ∈ x.s.owed := by
    intro rs
    induction rs with
    | nil => exact fun _ _ => Iff.rfl
    | cons r rs ih =>
      intro x hrs
      have hr := hrs r List.mem_cons_self
      exact (ih _ fun r hr => hrs r (List.mem_cons_of_mem _ hr)).trans
        (endUnnamedGroupRun_foreignOwed _ _ _ _ (hr ▸ hne))
  unfold endGroupEntryRuns
  exact walk _ st fun r hr => by
    have hm := (List.mem_filter.1 hr).2
    simp only [Bool.and_eq_true, beq_iff_eq] at hm
    exact hm.1.1.1

private theorem endGroupEntryRuns_foreignRun (st : Stepping) (t : Task) (last : Int64) (r : OpenRun)
    (hne : r.task ≠ t.id) : r ∈ (endGroupEntryRuns st t last).s.openRuns ↔ r ∈ st.s.openRuns := by
  unfold endGroupEntryRuns
  simp [hne]

private theorem place_le_last {xs : List Int64} (horder : xs.Pairwise (fun a b => a.toInt < b.toInt))
    {p : Int64} (hp : p ∈ xs) (d : Int64) : p.toInt ≤ (xs.getLastD d).toInt := by
  induction xs generalizing d with
  | nil => exact (List.not_mem_nil hp).elim
  | cons q qs ih =>
    rw [List.getLastD_cons]
    obtain ⟨hhead, htail⟩ := List.pairwise_cons.1 horder
    rcases List.mem_cons.1 hp with rfl | hp
    · have hm : qs.getLastD q ∈ q :: qs := List.getLastD_mem_cons
      rcases List.mem_cons.1 hm with hq | hq
      · rw [hq]
      · exact le_of_lt (hhead _ hq)
    · exact ih htail hp q

private theorem endGroupEntryRuns_not_open (st : Stepping) (t : Task) (r : OpenRun)
    (h : r ∈ (endGroupEntryRuns st t ((groupOf t).getLastD t.«at»)).s.openRuns)
    (ht : r.task = t.id) (hg : r.generation = st.s.generation) : r.place ∉ groupOf t := by
  intro hp
  have hAt : t.«at» ∈ groupOf (memberView t (groupStart t)) := at_mem_wholeGroupOf t
  have hlo : groupStart t ≤ r.place := (at_le_of_mem_groupOf hAt).trans (at_le_of_mem_groupOf hp)
  have hhi : r.place ≤ (groupOf t).getLastD t.«at» :=
    Int64.le_iff_toInt_le.2 (place_le_last (groupOf_pairwise t) hp _)
  unfold endGroupEntryRuns at h
  have hs := (List.mem_filter.1 h).2
  simp [ht, hg, hlo, hhi] at hs

private def groupEntryWaiting (T' : Task) : Task :=
  if HoldPoint T' then { T' with retroHeldTold := [] } else T'

/-- The child-wait owner and a task whose start is held are both loaded as awaiting children
(`corerun/workflowcore/line.go:249–252`, `load.go:97–99`). Neither can enter a free start or an independent retro hold. -/
def EntryFreeOfChildren (B : Stepping) (t : Task) : Prop :=
  t.agentHeldByChildren = false ∧ (B.s.childrenWait.owner ≠ "" → B.s.childrenWait.owner ≠ t.id)

/-- A free move enters a running, nonwaiting task whose start is not held by the children wait.
The Go report, return, settle and own-PR callers select or write this state before entry
(`core/workflow/attest.go:735–769,920–928`, `step.go:404–416`, `held.go:108–119`, `group.go:645–649,713–721`).
The loader maps a children-held start and the recorded wait owner to `TaskAwaitingChildren`
(`corerun/workflowcore/line.go:249–252`); a return from children releases the wait before moving
(`workflow/awaiting_children.go:1041–1058`). -/
def FreeEntryReady (B : Stepping) (t : Task) : Prop :=
  t.state = TaskRunning ∧ t.wait = "" ∧ EntryFreeOfChildren B t

/-- The task a move's group entry writes at its index (`Entry`'s case 8): the entering task, its retro holds told
cleared where it stands at a hold point, and what its group took cleared. -/
def groupEntryTask (T' : Task) : Task :=
  { groupEntryWaiting T' with groupTaken := [], groupReturnTo := 0 }

private def groupEntryBeforeRetire (B : Stepping) (i : Nat) (T' : Task) : Stepping :=
  { B with s.tasks := B.s.tasks.set i (groupEntryWaiting T'), s.runningAgents := leftAgents B.s T'.id }

private def groupEntryRetired (B : Stepping) (i : Nat) (T' : Task) : Stepping :=
  let t := groupEntryWaiting T'
  endGroupEntryRuns (groupEntryBeforeRetire B i T') t ((groupOf t).getLastD t.«at»)

/-- Before a group enters its members, it retires the previous runs at its destination and withdraws its waits. -/
def groupEntryStart (B : Stepping) (i : Nat) (T' : Task) : Stepping :=
  mootAgentTask { groupEntryRetired B i T' with s.tasks := B.s.tasks.set i (groupEntryTask T') }
    T'.id Core.EntrySuperseded

/-- A move's group entry (`Entry`'s case 8): each member of the group enters at its own place. -/
def groupEntry (B : Stepping) (i : Nat) (T' : Task) (mb : Bool) (c : Handoff) (reason : String) (ended : Notice) :
    Stepping :=
  enterMembers (groupEntryStart B i T') (groupEntryTask T') mb c reason (groupOf (groupEntryTask T')) ended

private theorem enterMember_keeps_children (q : Stepping) (t : Task) (p : Int64) (mb : Bool) (c : Handoff)
    (reason : String) (note : Notice) (hp : isStepPlace t p = true) :
    (enterMember q t p mb c reason note false default).s.childrenWait = q.s.childrenWait := by
  have tell (q : Stepping) (note : Notice) : (tellEnded q note).s.childrenWait = q.s.childrenWait := by
    unfold tellEnded
    split <;> rfl
  have head (q : Stepping) (t : Task) (stp : LineStep) :
      (HandGroup.readyHead q t stp false).s.childrenWait = q.s.childrenWait := by
    unfold HandGroup.readyHead
    obtain ⟨rows, hrows⟩ := Rows.EnterExact.rowsIf_eq _ _ _
    rw [hrows]
    split
    · rw [Rows.EnterExact.mootAgentMember_spec]
    · rw [Rows.EnterExact.mootAgentTask_spec]
  rw [Rows.EnterExact.enterMember_cases]
  split
  · simp only [Bool.false_and, Bool.false_eq_true, ↓reduceIte, emit_eq, tell]
    change (mootOwed (mootAgentMember q t.id p Core.EntrySuperseded)
      (fun o => o.task == t.id && o.place == p) Core.EntrySuperseded).s.childrenWait = q.s.childrenWait
    rw [mootOwed_eq, Rows.EnterExact.mootAgentMember_spec]
  · split
    · unfold Rows.EnterExact.memberBusyBlock
      rw [tell]
      obtain ⟨_, _, _, _, -, -, hWait, -⟩ := HandGroup.waitMember_parts _ _ _ _ _ _
      rw [hWait, mootOwed_eq]
      obtain ⟨rows, hRows⟩ := Rows.EnterExact.rowsIf_eq _ _ _
      rw [hRows]
    · rw [HandGroup.enterReady_split _ _ _ _ _ _ _ _ _ _ (isStepPlace_eq_true hp).2.2]
      unfold HandGroup.readyRest
      rw [tell]
      obtain ⟨agents, hAgents⟩ := Rows.EnterExact.remember_eq _ _ _ _
      rw [hAgents, owe_eq, mootOwed_eq]
      exact head _ _ _

private theorem enterMembers_keep_children (t : Task) (mb : Bool) (c : Handoff) (reason : String) :
    ∀ (ps : List Int64) (q : Stepping) (note : Notice), (∀ p ∈ ps, isStepPlace t p = true) →
      (enterMembers q t mb c reason ps note).s.childrenWait = q.s.childrenWait
  | [], q, _, _ => rfl
  | p :: ps, q, note, hp => by
    simp only [enterMembers]
    rw [enterMembers_keep_children t mb c reason ps _ default (fun p h => hp p (List.mem_cons_of_mem _ h))]
    exact enterMember_keeps_children q t p mb c reason note (hp _ List.mem_cons_self)

private theorem group_entry_output (B : Stepping) (i : Nat) (t : Task) (mb : Bool) (c : Handoff)
    (reason : String) (ended : Notice) (suffix effects : List Effect) (s : State)
    (h : Entry B i t mb c reason ended suffix s effects)
    (hretro : (retroHoldOf B.s t).2 = false) (hchildren : childrenHold B t ended.phase = false)
    (hgroup : (grouped t && isStepPlace t t.«at») = true) :
    let G := groupEntry B i t mb c reason ended
    EntryOutput G.s G.s.lastEffect G.s.runningAgents G.effects suffix s effects := by
  have hOut := h.2.2.2.2.2.2.2 hretro hchildren hgroup
  let G := enterMembers (groupEntryStart B i t) (groupEntryTask t) mb c reason (groupOf (groupEntryWaiting t)) ended
  change EntryOutput G.s G.s.lastEffect G.s.runningAgents G.effects suffix s effects at hOut
  have hgroupOf : groupOf (groupEntryWaiting t) = groupOf (groupEntryTask t) := groupOf_congr rfl rfl
  dsimp only [G] at hOut
  rw [hgroupOf] at hOut
  exact hOut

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
    (hready : FreeEntryReady B T')
    (hG : S = { (groupEntry B i T' mb c reason ended).s with
      lastEffect := L
      runningAgents := (groupEntry B i T' mb c reason ended).s.runningAgents } ∧ P)
    (hretroPlaces : ∀ r ∈ S.openRuns, r.retroOpen = true → r.task = T'.id → isStepPlace T' r.place = false)
    (h0 : 0 ≤ B.s.lastEffect.toInt)
    (hpos : ∀ e ∈ (groupEntry B i T' mb c reason ended).effects.drop B.effects.length, 0 < e.id) :
    RunningSnapshot S ∧ OccupantsApart S := by
  obtain ⟨hS, -⟩ := hG
  simp only [groupEntry] at hS
  have hk : B.s.runningAgentsKnown = true := hsnap.1
  -- the task the entry writes
  have hWid : (groupEntryTask T').id = T'.id := by unfold groupEntryTask groupEntryWaiting; split <;> rfl
  have hWat : (groupEntryTask T').«at» = T'.«at» := by unfold groupEntryTask groupEntryWaiting; split <;> rfl
  have hWline : (groupEntryTask T').line = T'.line := by unfold groupEntryTask groupEntryWaiting; split <;> rfl
  have hgr2 : grouped T' = true ∧ isStepPlace T' T'.«at» = true := by simpa using hgr
  have hgW : grouped (groupEntryTask T') = true := by rw [grouped_congr hWline hWat]; exact hgr2.1
  have hsW : isStepPlace (groupEntryTask T') (groupEntryTask T').«at» = true := by
    rw [isStepPlace_congr hWline, hWat]; exact hgr2.2
  have hmW : (stepAt (groupEntryTask T') (groupEntryTask T').«at»).1.phase ≠ Merging := (isStepPlace_eq_true hsW).2.2
  -- the stepping the members enter from
  let R := groupEntryRetired B i T'
  let W := groupEntryWaiting T'
  let C := groupEntryBeforeRetire B i T'
  let D : Stepping := { R with s.tasks := B.s.tasks.set i (groupEntryTask T') }
  have hR : Rows.EndGroupEntryFrame C R := Rows.endGroupEntryRuns_frame C W _
  have hwid : W.id = T'.id := by unfold W groupEntryWaiting; split <;> rfl
  have hq := Rows.EnterExact.mootAgentTask_spec D T'.id Core.EntrySuperseded
  dsimp only at hq
  have hq1 : groupEntryStart B i T' = _ := hq
  have h1tasks : (groupEntryStart B i T').s.tasks = B.s.tasks.set i (groupEntryTask T') := by rw [hq1]
  have h1known : (groupEntryStart B i T').s.runningAgentsKnown = B.s.runningAgentsKnown := by
    rw [hq1]; exact congrArg (·.s.runningAgentsKnown) hR.stepping
  have h1arch : (groupEntryStart B i T').s.ownArchitect = B.s.ownArchitect := by
    rw [hq1]; exact congrArg (·.s.ownArchitect) hR.stepping
  have h1gen : (groupEntryStart B i T').s.generation = B.s.generation := by
    rw [hq1]; exact congrArg (·.s.generation) hR.stepping
  have h1owed (o : Owed) (ho : o.task ≠ T'.id) :
      o ∈ (groupEntryStart B i T').s.owed ↔ o ∈ B.s.owed := by
    rw [hq1]
    exact endGroupEntryRuns_foreignOwed C W _ o (hwid ▸ ho)
  have h1agents : (groupEntryStart B i T').s.runningAgents = leftAgents B.s T'.id := by
    rw [hq1]; exact congrArg (·.s.runningAgents) hR.stepping
  have h1waits : (groupEntryStart B i T').s.agentWaiters = B.s.agentWaiters.filter (·.task != T'.id) := by
    have hwaiters : R.s.agentWaiters = B.s.agentWaiters := congrArg (·.s.agentWaiters) hR.stepping
    rw [hq1]
    exact congrArg (fun ws => ws.filter (·.task != T'.id)) hwaiters
  have hM0 : Rows.EnterExact.Mints B C := Rows.EnterExact.mints_same rfl rfl fun w hw => ⟨w, hw, rfl⟩
  have hMR : Rows.EnterExact.Mints C R := endGroupEntryRuns_mints C W _
  have hMD : Rows.EnterExact.Mints R D := Rows.EnterExact.mints_same rfl rfl fun w hw => ⟨w, hw, rfl⟩
  have hM1 : Rows.EnterExact.Mints B (groupEntryStart B i T') :=
    Rows.EnterExact.mints_trans (Rows.EnterExact.mints_trans hM0 hMR)
      (Rows.EnterExact.mints_trans hMD (Rows.EnterExact.mints_mootAgentTask D _ _))
  have h1runs (r : OpenRun) (hr : r.task ≠ T'.id) :
      r ∈ (groupEntryStart B i T').s.openRuns ↔ r ∈ B.s.openRuns := by
    rw [hq1]
    exact endGroupEntryRuns_foreignRun C W _ r (hwid ▸ hr)
  have h1child : (groupEntryStart B i T').s.childrenWait = B.s.childrenWait := by
    rw [hq1]
    exact congrArg (·.s.childrenWait) hR.stepping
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
  generalize hFinish :
    enterMembers (groupEntryStart B i T') (groupEntryTask T') mb c reason (groupOf (groupEntryTask T')) ended =
      finished at hS hO2
  -- the frame: every other task as it was
  have hStasks : S.tasks = B.s.tasks.set i (groupEntryTask T') := by
    rw [hS]; exact hO2.tasks.trans (hO1.tasks.trans h1tasks)
  have hSknown : S.runningAgentsKnown = B.s.runningAgentsKnown := by
    rw [hS]; exact hO2.known.trans (hO1.known.trans h1known)
  have hSarch : S.ownArchitect = B.s.ownArchitect := by
    rw [hS]; exact hO2.architect.trans (hO1.architect.trans h1arch)
  have hSgen : S.generation = B.s.generation := by
    rw [hS]
    exact hO2.generation.trans (hO1.generation.trans h1gen)
  have hown : ∀ o : Owed, o.task ≠ T'.id → (o ∈ S.owed ↔ o ∈ B.s.owed) := by
    intro o ho
    have e1 := hO2.owed o (fun h => ho (h.1.trans hWid))
    have e2 := hO1.owed o (fun h => ho (h.1.trans hWid))
    rw [hS]
    exact e1.trans (e2.trans (h1owed o ho))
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
  have hAdds := HandGroup.enterMembers_adds (groupEntryTask T') mb c reason _ (groupEntryStart B i T') ended hps
  have hSrun : S.openRuns = (groupEntryStart B i T').s.openRuns := by
    rw [hS]
    exact hAdds.2.1
  have hRunsSub : S.openRuns.Sublist B.s.openRuns := by
    rw [hSrun, hq1]
    change R.s.openRuns.Sublist B.s.openRuns
    unfold R groupEntryRetired endGroupEntryRuns
    exact List.filter_sublist
  have hRetro := F.retroPlaces hsnap hRunsSub
    (fun r hr hFlag hId => by rw [isStepPlace_congr hWline]; exact hretroPlaces r hr hFlag hId)
  have hSchild : S.childrenWait = B.s.childrenWait := by
    rw [hS]
    exact (enterMembers_keep_children (groupEntryTask T') mb c reason _ (groupEntryStart B i T') ended hps).trans h1child
  have FR : EntryRowFrame B.s S T'.id := by
    refine F.rowFrame hSgen hown ?_ (fun u _ h => by rwa [hSchild])
    intro r hr
    rw [hSrun]
    exact h1runs r hr
  have hOwned : HeldStartsOwned S := by
    rw [hS]
    exact minted_owned (Rows.EnterExact.mints_trans hM1 hM2) hsnap.2.2.2.2.2.1.1 hpos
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

private theorem group_entry_keeps_from_output {B : Stepping} {i : Nat} {T' : Task} {S : State} {es : List Effect}
    (hidB : (B.s.tasks.getD i default).id = T'.id) (hti : (taskIndex B.s.tasks T'.id).1 = i)
    (hlt : i < B.s.tasks.length) (mb : Bool) (c : Handoff) (reason : String) (ended : Notice)
    (hd : C5Frames.DistinctTasks B.s) (hsnap : SnapshotBut B.s [T'.id]) (hap : ApartBut B.s [T'.id])
    (hgr : (grouped T' && isStepPlace T' T'.«at») = true)
    (hready : FreeEntryReady B T')
    (hOut : let G := groupEntry B i T' mb c reason ended
            EntryOutput G.s G.s.lastEffect G.s.runningAgents G.effects [] S es)
    (hretroPlaces : ∀ r ∈ S.openRuns, r.retroOpen = true → r.task = T'.id → isStepPlace T' r.place = false)
    (h0 : 0 ≤ B.s.lastEffect.toInt) (hpos : ∀ e ∈ es.drop B.effects.length, 0 < e.id) :
    RunningSnapshot S ∧ OccupantsApart S := by
  have he := hOut.2
  simp only [stamped, List.append_nil] at he
  rw [he] at hpos
  refine @group_entry_keeps B i T' S (stampedLast (groupEntry B i T' mb c reason ended).s.lastEffect []) True
    hidB hti hlt mb c reason ended hd hsnap hap hgr hready ?_ hretroPlaces h0 hpos
  exact And.intro hOut.1 True.intro

/-- A replacement with the same line cannot turn its retained retro runs into numbered steps. -/
theorem move_entry_retroPlaces_of {source : State} {B : Stepping} {i : Nat} {T' old : Task}
    {mb : Bool} {c : Handoff} {reason : String} {ended : Notice}
    (h : HeldRelease.RetroOpenOffStepPlaces source) (hRuns : B.s.openRuns.Sublist source.openRuns)
    (hOld : old ∈ source.tasks) (hId : old.id = T'.id) (hLine : old.line = T'.line) :
    ∀ r ∈ (enter { B with s.tasks := B.s.tasks.set i T' } T' mb c reason ended).s.openRuns,
      r.retroOpen = true → r.task = T'.id → isStepPlace T' r.place = false := by
  let q : Stepping := { B with s.tasks := B.s.tasks.set i T' }
  have hQ : Rf source.openRuns B.s.generation q := ⟨hRuns, rfl⟩
  have hOut := Rf.enter (t := T') (mb := mb) (c := c) (reason := reason) (n := ended) hQ
  intro r hr hFlag hrId
  rw [← isStepPlace_congr hLine]
  exact h r (hOut.1.subset hr) hFlag old hOld (hId.trans hrId.symm)

/-- A move's entry keeps the loader's contract and the occupants of live starts apart, from a stepping where they hold
but for the entering task, whose old start the move has ended. `h0` and `hpos` are the copy's id contract on the ids
the entry mints: a last id at or above 0, and each id above 0 (a group's entry holds the waits of several members). -/
theorem move_entry_keeps {B : Stepping} {i : Nat} {T' : Task}
    (hidB : (B.s.tasks.getD i default).id = T'.id) (hti : (taskIndex B.s.tasks T'.id).1 = i)
    (hlt : i < B.s.tasks.length) (mb : Bool) (c : Handoff) (reason : String) (ended : Notice)
    (hd : C5Frames.DistinctTasks B.s) (hsnap : SnapshotBut B.s [T'.id]) (hap : ApartBut B.s [T'.id])
    (h0 : 0 ≤ B.s.lastEffect.toInt)
    (hready : (retroHoldOf B.s T').2 = false → childrenHold B T' ended.phase = false → FreeEntryReady B T')
    (hretroReady : (retroHoldOf B.s T').2 = true → EntryFreeOfChildren B T')
    (hchildrenWait : (retroHoldOf B.s T').2 = false → childrenHold B T' ended.phase = true →
      T'.wait = WaitAgent → grouped T' = false)
    (hretroPlaces : ∀ r ∈ (enter { B with s.tasks := B.s.tasks.set i T' } T' mb c reason ended).s.openRuns,
      r.retroOpen = true → r.task = T'.id → isStepPlace T' r.place = false)
    (hpos : ∀ e ∈ (enter { B with s.tasks := B.s.tasks.set i T' } T' mb c reason ended).effects.drop B.effects.length,
      0 < e.id) :
    RunningSnapshot (enter { B with s.tasks := B.s.tasks.set i T' } T' mb c reason ended).s ∧
      OccupantsApart (enter { B with s.tasks := B.s.tasks.set i T' } T' mb c reason ended).s := by
  obtain ⟨-, -, -, hE⟩ := enters hidB hti hlt mb c reason ended
  have hQ : Rf B.s.openRuns B.s.generation { B with s.tasks := B.s.tasks.set i T' } :=
    ⟨List.Sublist.refl _, rfl⟩
  have hRuns := (Rf.enter (t := T') (mb := mb) (c := c) (reason := reason) (n := ended) hQ).1
  generalize hSE : (enter { B with s.tasks := B.s.tasks.set i T' } T' mb c reason ended).s = S at
    hE hRuns hretroPlaces ⊢
  have retroFor {X : Task} (F : EntryFrame B.s S i T'.id X) (hLine : X.line = T'.line) :
      HeldRelease.RetroOpenOffStepPlaces S :=
    F.retroPlaces hsnap hRuns (fun r hr hFlag hId => by
      rw [isStepPlace_congr hLine]
      exact hretroPlaces r hr hFlag hId)
  have hEntry : Entry B i T' mb c reason ended [] S
      (enter { B with s.tasks := B.s.tasks.set i T' } T' mb c reason ended).effects := hE
  have hk : B.s.runningAgentsKnown = true := hsnap.1
  have hleft := left_eq hk T'.id
  have hnone := forgotten_none (L := B.s.runningAgents) (x := T'.id)
  have hLE : EntryAgents B.s.runningAgents (leftAgents B.s T'.id) T'.id := by
    rw [hleft]; exact EntryAgents.forget _ _
  dsimp only [Entry, EntryOutput] at hE
  obtain ⟨hHold, hChildren, hAcc, hBusy, hTake, hBase, hReady, -⟩ := hE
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
  have noOwnRow (hra : S.runningAgents = leftAgents B.s T'.id) : ∀ a ∈ S.runningAgents, a.task ≠ T'.id := by
    rw [hra, hleft]
    exact hnone
  have sameQueue (hw : S.agentWaiters = B.s.agentWaiters) (hg : S.generation = B.s.generation) :
      HeldStartsOwned S ∧ HeldRelease.CurrentOwnedKeysUnique S := by
    have hUnique : HeldRelease.CurrentOwnedKeysUnique B.s := hsnap.2.2.2.2.2.2.2.2.1
    refine ⟨?_, hUnique.sublist hg (by rw [hw]; exact List.Sublist.refl _)⟩
    rw [HeldStartsOwned, hw]
    exact hsnap.2.2.2.2.2.1.1
  have heldNotLive (X : Task) (hr : X.state ≠ TaskRunning) (hh' : X.state ≠ TaskHeld) :
      ∀ p, LiveKey S X p → ¬ ReservesAt S X p := by
    intro p h _
    rcases h with ⟨_, hl⟩ | hm
    · exact hr hl.1
    · exact ((memberStanding_parts hm.2.1).1).elim hr hh'
  -- the hold of a retro
  by_cases hh : (retroHoldOf B.s T').snd = true
  · have ⟨hRetroUnheld, hRetroOther⟩ := hretroReady hh
    obtain ⟨hs, -⟩ := hHold hh
    let fresh := !T'.retroHeldTold.contains (retroHoldOf B.s T').1.code
    let X : Task := { T' with state := TaskHeldForChildren, wait := "",
      retroHeldTold := if fresh = true then sortStrings (T'.retroHeldTold ++ [(retroHoldOf B.s T').1.code])
        else T'.retroHeldTold }
    have hTask : S.tasks = B.s.tasks.set i X := by rw [hs]
    have F := frame X rfl hTask (by rw [hs]) (by rw [hs]) (by rw [hs])
      (unchangedOwed (by rw [hs])) (SameWaitsBut.of_eq (by rw [hs]) _)
    have hOwner : S.childrenWait.owner = B.s.childrenWait.owner := by rw [hs]
    have FR := F.rowFrame (by rw [hs]) (fun o _ => by rw [hs]) (fun r _ => by rw [hs])
      (fun u _ hu => by rwa [hOwner])
    let Q : State := { B.s with tasks := B.s.tasks.set i X, runningAgents := leftAgents B.s T'.id }
    have hRA : S.runningAgents = heldRetroAgents Q X := by rw [hs]
    have hRows : S.runningAgents = leftAgents B.s T'.id ∨
        ∃ a : AgentOccupant, a.task = T'.id ∧ a.place = X.«at» ∧ a.childrenHeld = false ∧
          T'.id ≠ "" ∧ S.runningAgents = put (leftAgents B.s T'.id) a byTaskPlace := by
      rw [hRA]
      unfold heldRetroAgents
      split
      · unfold startedAgents
        split
        · rename_i hd
          exact Or.inr ⟨_, rfl, rfl, rfl, hd.2.1, rfl⟩
        · exact Or.inl rfl
      · exact Or.inl rfl
    have hEA : EntryAgents B.s.runningAgents S.runningAgents T'.id := by
      rcases hRows with ho | ⟨a, ha, _, _, _, ho⟩
      · rw [ho]; exact hLE
      · rw [ho]; exact hLE.put ha
    have hXM : X ∈ S.tasks := by
      have hi : i < S.tasks.length := by rw [hTask, List.length_set]; exact hlt
      have he : S.tasks.getD i default = X := by rw [hTask, C5Frames.getD_set_self hlt]
      rw [← he]
      simpa [List.getD_eq_getElem?_getD, hi] using (List.getElem_mem (l := S.tasks) hi)
    have hOwnRow (o : AgentOccupant) (ho : o ∈ S.runningAgents) (hx : o.task = T'.id) :
        o.place = X.«at» ∧ o.childrenHeld = false ∧ T'.id ≠ "" := by
      rcases hRows with h | ⟨a, ha, hp, hc, hid, h⟩
      · exact (noOwnRow h o ho hx).elim
      · rw [h] at ho
        rcases mem_put ho with ho | rfl
        · exact (noOwnRow rfl o ho hx).elim
        · exact ⟨hp, hc, hid⟩
    have ⟨hOwned, hUnique⟩ := sameQueue (by rw [hs]) FR.gen
    have hMember := inactive_entry_member_clauses F FR hEA hsnap
      (fun p => by simp [X, memberStanding, TaskHeldForChildren, TaskRunning, TaskHeld])
      (fun p => by simp [X, memberStanding, TaskHeldForChildren, TaskRunning, TaskHeld])
      hUnique (fun h => (show ("" : String) ≠ WaitAgent by decide) h |>.elim) (Or.inl rfl)
      (fun h => (Bool.false_ne_true (hRetroUnheld.symm.trans h)).elim)
      (fun hn he => (hRetroOther (hOwner ▸ hn) (hOwner.symm.trans he)).elim) (Or.inl hOwner)
    have hNo := heldNotLive X heldForChildren_ne_running (by decide)
    refine entered_keeps F FR hEA hsnap hap (fun p hp hr => (hNo p hp hr).elim) ?_ ?_ hOwned hMember
      (retroFor F rfl) ?_
    · intro o ho hx
      obtain ⟨hp, hc, hid⟩ := hOwnRow o ho hx
      have hn : S.childrenWait.owner ≠ X.id := by
        rw [hOwner]
        by_cases h : B.s.childrenWait.owner = ""
        · rw [h]
          exact Ne.symm hid
        · exact hRetroOther h
      exact ⟨hc, X, hXM, hx.symm, hn, Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inl ⟨rfl, hp⟩)))))⟩
    · intro o _ hx
      exact ⟨X, hXM, hx.symm, Or.inl rfl⟩
    · intro a _ _ _ hLive
      obtain ⟨v, hv, hId, hl, hr⟩ := hLive
      rw [F.same hv hId] at hl hr
      exact (hNo _ hl hr).elim
  have hh' : (retroHoldOf B.s T').snd = false := by simpa using hh
  -- a wait for the children
  by_cases hc : childrenHold B T' ended.phase = true
  · obtain ⟨hs, -⟩ := hChildren hh' hc
    let X : Task := { T' with state := TaskAwaitingChildren }
    have F : EntryFrame B.s S i T'.id X := frame X rfl
      (by rw [hs]) (by rw [hs]) (by rw [hs]) (by rw [hs])
      (unchangedOwed (by rw [hs])) (SameWaitsBut.of_eq (by rw [hs]) _)
    have hOwner : S.childrenWait.owner = T'.id := by rw [hs]
    have hRA : S.runningAgents = leftAgents B.s T'.id := by rw [hs]
    have hEA : EntryAgents B.s.runningAgents S.runningAgents T'.id := by rw [hRA]; exact hLE
    have FR := F.rowFrame (by rw [hs]) (fun o _ => by rw [hs]) (fun r _ => by rw [hs])
      (fun u hne _ => by rw [hOwner]; exact Ne.symm hne)
    have ⟨hOwned, hUnique⟩ := sameQueue (by rw [hs]) FR.gen
    have hMember := inactive_entry_member_clauses F FR hEA hsnap
      (fun p => by simp [memberStanding, X, TaskAwaitingChildren, TaskHeld, TaskRunning])
      (fun p => by simp [memberStanding, X, TaskAwaitingChildren, TaskHeld, TaskRunning])
      hUnique (hchildrenWait hh' hc) (Or.inr (noOwnRow hRA)) (fun _ => rfl) (fun _ _ => rfl) (Or.inr hOwner)
    exact entry_no_own_rows F FR hEA hsnap hap (noOwnRow hRA)
      (heldNotLive X awaitingChildren_ne_running (by decide)) hOwned hMember (retroFor F rfl)
  have hc' : childrenHold B T' ended.phase = false := by simpa using hc
  have hEntryReady := hready hh' hc'
  obtain ⟨hEntryRunning, hEntryWait, hEntryFree⟩ := hEntryReady
  -- a group of joined steps: the group's entry
  by_cases hgr : (grouped T' && isStepPlace T' T'.«at») = true
  · have hGr := group_entry_output B i T' mb c reason ended []
      (enter { B with s.tasks := B.s.tasks.set i T' } T' mb c reason ended).effects S hEntry hh' hc' hgr
    exact group_entry_keeps_from_output hidB hti hlt mb c reason ended hd hsnap hap hgr
      ⟨hEntryRunning, hEntryWait, hEntryFree⟩ hGr hretroPlaces h0 hpos
  have hgr' : (grouped T' && isStepPlace T' T'.«at») = false := by simpa using hgr
  -- an acceptance
  by_cases ha : (stepAt T' T'.«at»).fst.phase = Accepting
  · obtain ⟨hs, -⟩ := hAcc hh' hc' hgr' ha
    have F := frame T' rfl (by rw [hs]) (by rw [hs]) (by rw [hs]) (by rw [hs])
      (unchangedOwed (by rw [hs])) (SameWaitsBut.of_eq (by rw [hs]) _)
    have hOwner : S.childrenWait.owner = B.s.childrenWait.owner := by rw [hs]
    have hRA : S.runningAgents = leftAgents B.s T'.id := by rw [hs]
    have hEA : EntryAgents B.s.runningAgents S.runningAgents T'.id := by rw [hRA]; exact hLE
    have FR := F.rowFrame (by rw [hs]) (fun o _ => by rw [hs]) (fun r _ => by rw [hs])
      (fun u _ hu => by rwa [hOwner])
    have ⟨hOwned, hUnique⟩ := sameQueue (by rw [hs]) FR.gen
    have hSolo : grouped T' = false := by
      apply Bool.eq_false_iff.2
      intro h
      rw [h, isStepPlace_of_grouped h] at hgr'
      contradiction
    have hMember := inactive_entry_member_clauses F FR hEA hsnap
      (fun p => by simp [memberStanding, hSolo])
      (fun p => by simp [memberStanding, show grouped ({ T' with wait := "" } : Task) = false from hSolo])
      hUnique (fun _ => hSolo) (Or.inr (noOwnRow hRA))
      (fun h => (Bool.false_ne_true (hEntryFree.1.symm.trans h)).elim)
      (fun hn he => (hEntryFree.2 (hOwner ▸ hn) (hOwner.symm.trans he)).elim) (Or.inl hOwner)
    refine entry_no_own_rows F FR hEA hsnap hap (noOwnRow hRA) ?_ hOwned hMember (retroFor F rfl)
    intro p hl hR
    rcases hl with ⟨rfl, _⟩ | hm
    · exact hR.2.2.2.2.2 ha
    · have hg' := (memberStanding_parts hm.2.1).2.2.1
      rw [hSolo] at hg'
      contradiction
  -- the agent is busy: the task waits for it
  let waiting : Task := if HoldPoint T' then { T' with retroHeldTold := [] } else T'
  have hwid : waiting.id = T'.id := by simp only [waiting]; split <;> rfl
  have hwat : waiting.«at» = T'.«at» := by simp only [waiting]; split <;> rfl
  have hwstep : stepAt waiting waiting.«at» = stepAt T' T'.«at» := by simp only [waiting]; split <;> rfl
  have hwor : waiting.ownersRetro = T'.ownersRetro := by simp only [waiting]; split <;> rfl
  have hwline : waiting.line = T'.line := by simp only [waiting]; split <;> rfl
  have hwWait : waiting.wait = "" := by simp only [waiting]; split <;> exact hEntryWait
  have hwFlag : waiting.agentHeldByChildren = false := by
    simp only [waiting]; split <;> exact hEntryFree.1
  have hwGroup : grouped waiting = false := by
    rw [grouped_congr hwline hwat]
    apply Bool.eq_false_iff.2
    intro h
    rw [h, isStepPlace_of_grouped h] at hgr'
    contradiction
  let working : State := { B.s with tasks := B.s.tasks.set i waiting }
  by_cases hb : AgentBusy working T' (stepAt T' T'.«at»).fst (claimOf working T' T'.«at»)
  · obtain ⟨hs, he⟩ := hBusy hh' hc' hgr' ha hb
    let X : Task := { waiting with wait := WaitAgent }
    let m := fun o : Owed => o.task == T'.id && o.place == T'.«at» && o.role == (stepAt T' T'.«at»).1.role
    let cmp := fun a b : AgentWaiter =>
      (compare a.since b.since).then <| (compare a.task b.task).then (compare a.episode b.episode)
    have hm : ∀ o, m o = true → o.task = T'.id := by
      intro o ho
      simp only [m, Bool.and_eq_true, beq_iff_eq] at ho
      exact ho.1.1
    have hOwe : S.owed = B.s.owed.filter (fun o => !m o) := by rw [hs]
    have hGen : S.generation = B.s.generation := by rw [hs]
    have hRA : S.runningAgents = leftAgents B.s T'.id := by rw [hs]
    have hChild : S.childrenWait.owner = B.s.childrenWait.owner := by rw [hs]
    obtain ⟨w, hQueue, hWTask, f, hf, heW⟩ :
        ∃ w, S.agentWaiters = put (B.s.agentWaiters.filter (·.task != T'.id)) w cmp ∧
          w.task = T'.id ∧
          ∃ f ∈ (enter { B with s.tasks := B.s.tasks.set i T' } T' mb c reason ended).effects.drop B.effects.length,
            f.id = w.episode := by
      refine ⟨_, by rw [hs], rfl, ?_⟩
      rw [he]
      simp only [stamped, List.append_nil, List.append_assoc, List.drop_left]
      exact ⟨_, List.mem_append_right _ (List.mem_append_right _ List.mem_cons_self), rfl⟩
    have F : EntryFrame B.s S i T'.id X := frame X hwid (by rw [hs]) (by rw [hs]) (by rw [hs]) hGen
      (owedFilter m hm [] (by simp) (by rwa [List.append_nil]))
      (sameWaits_filter_put _ _ w hWTask cmp (fun _ _ h => waiterCmp_eq h) B.s S rfl hQueue)
    have FR : EntryRowFrame B.s S T'.id := by
      refine F.rowFrame hGen ?_ (fun r _ => by rw [hs]) (fun u _ hu => by rwa [hChild])
      intro o ho
      rw [hOwe, List.mem_filter]
      have hNo : m o = false := Bool.eq_false_iff.2 fun hp => ho (hm o hp)
      simp [hNo]
    have hNoRow : ∀ a ∈ S.runningAgents, a.task ≠ T'.id := by
      intro a ha'
      rw [hRA, hleft] at ha'
      exact hnone a ha'
    have hEA : EntryAgents B.s.runningAgents S.runningAgents T'.id := by rw [hRA]; exact hLE
    have hOwned : HeldStartsOwned S := by
      intro v hv
      rw [hQueue] at hv
      rcases mem_put hv with hv | rfl
      · exact hsnap.2.2.2.2.2.1.1 v (List.mem_filter.1 hv).1
      · exact ne_of_gt (heW ▸ hpos f hf)
    have hU : HeldRelease.CurrentOwnedKeysUnique S := by
      have hU := hsnap.2.2.2.2.2.2.2.2.1
      change HeldRelease.CurrentOwnedKeysUnique B.s at hU
      unfold HeldRelease.CurrentOwnedKeysUnique at hU ⊢
      rw [HeldRelease.pairwise_filter_iff] at hU ⊢
      rw [hGen, hQueue]
      apply put_pairwise_fresh cmp (hU.sublist List.filter_sublist)
      intro v hv
      have hn : v.task ≠ T'.id := bne_iff_ne.1 (List.mem_filter.1 hv).2
      exact ⟨fun _ _ he' => hn (he'.1.trans hWTask), fun _ _ he' => hn (he'.1.symm.trans hWTask)⟩
    have hSolo : grouped X = false := hwGroup
    have hM := inactive_entry_member_clauses F FR hEA hsnap
      (fun p => by simp [memberStanding, hSolo])
      (fun p => by simp [memberStanding, show grouped ({ X with wait := "" } : Task) = false from hSolo])
      hU (fun _ => hSolo) (Or.inr hNoRow)
      (fun h => (Bool.false_ne_true (hwFlag.symm.trans h)).elim)
      (fun hn ho => (hEntryFree.2 (hChild ▸ hn) (hChild.symm.trans ho)).elim) (Or.inl hChild)
    refine entry_no_own_rows F FR hEA hsnap hap hNoRow ?_ hOwned hM (retroFor F hwline)
    intro p hL _
    rcases hL with ⟨_, ⟨-, -, -, ⟨hw, -⟩ | ⟨o, ho, hot, hop, hor⟩⟩⟩ | hMember
    · exact absurd hw (by decide)
    · rw [hOwe, List.mem_filter] at ho
      have h1 : o.task = T'.id := hot.trans hwid
      have h2 : o.place = T'.«at» := hop.trans hwat
      have h3 : o.role = (stepAt T' T'.«at»).1.role := hor.trans (congrArg (·.1.role) hwstep)
      simp [m, h1, h2, h3] at ho
    · have hG := (memberStanding_parts hMember.2.1).2.2.1
      rw [hSolo] at hG
      contradiction
  have mOwed : ∀ o : Owed, (o.task == T'.id && o.place == T'.«at» && o.role == (stepAt T' T'.«at»).fst.role) = true →
      o.task = T'.id := fun o h => by simp only [Bool.and_eq_true, beq_iff_eq] at h; exact h.1.1
  have hMergeQuiet (X : Task) (hXid : X.id = T'.id) (hLine : X.line = T'.line) (hTask : S.tasks = B.s.tasks.set i X)
      (hKnown : S.runningAgentsKnown = B.s.runningAgentsKnown) (hArch : S.ownArchitect = B.s.ownArchitect)
      (hGen : S.generation = B.s.generation) (hRun : S.openRuns = B.s.openRuns)
      (hOwe : S.owed = B.s.owed.filter
        (fun o => !(o.task == T'.id && o.place == T'.«at» && o.role == (stepAt T' T'.«at»).fst.role)))
      (hWait : S.agentWaiters = B.s.agentWaiters.filter (·.task != T'.id))
      (hAgents : S.runningAgents = leftAgents B.s T'.id)
      (hChild : S.childrenWait.owner = B.s.childrenWait.owner)
      (hQuiet : ∀ p, LiveKey S X p → ¬ ReservesAt S X p)
      (hWaitNe : X.wait ≠ WaitAgent) (hFlag : X.agentHeldByChildren = false) :
      RunningSnapshot S ∧ OccupantsApart S := by
    have F := frame X hXid hTask hKnown hArch hGen
      (owedFilter _ mOwed [] (by simp) (by rw [List.append_nil]; exact hOwe))
      (sameWaits_filter B.s.agentWaiters T'.id B.s S rfl hWait)
    have FR : EntryRowFrame B.s S T'.id := by
      refine F.rowFrame hGen ?_ (fun r _ => by rw [hRun]) (fun u _ hu => by rwa [hChild])
      intro o ho
      rw [hOwe, List.mem_filter]
      have he : ¬ (o.task == T'.id && o.place == T'.«at» && o.role == (stepAt T' T'.«at»).fst.role) = true :=
        fun hm => ho (mOwed o hm)
      simp [Bool.eq_false_iff.2 he]
    have hEA : EntryAgents B.s.runningAgents S.runningAgents T'.id := by rw [hAgents]; exact hLE
    refine entry_drops_own_queue F FR hEA hsnap hap ?_ hQuiet hWait hWaitNe hFlag ?_ hChild (retroFor F hLine)
    · intro a ha'
      rw [hAgents, hleft] at ha'
      exact hnone a ha'
    · rw [hChild]
      exact hEntryFree.2
  -- a merge the move takes
  by_cases htk : ((stepAt T' T'.«at»).fst.phase == Merging && takesMergeAtMove working waiting) = true
  · obtain ⟨hs, -⟩ := hTake hh' hc' hgr' ha hb htk
    subst hs
    refine hMergeQuiet { waiting with state := TaskVerifying } hwid hwline rfl rfl rfl rfl rfl rfl rfl rfl rfl ?_
      (by rw [hwWait]; decide) hwFlag
    intro p hkey _
    rcases hkey with ⟨_, h⟩ | hm
    · exact verifying_ne_running h.1
    · have hG := (memberStanding_parts hm.2.1).2.2.1
      rw [show grouped ({ waiting with state := TaskVerifying } : Task) = grouped waiting from rfl, hwGroup] at hG
      contradiction
  have htk' : ((stepAt T' T'.«at»).fst.phase == Merging && takesMergeAtMove working waiting) = false := by
    simpa using htk
  -- a merge already made into the issue's base
  by_cases hmb : ((stepAt T' T'.«at»).fst.phase == Merging && waiting.pullState == PullRequestMerged &&
      waiting.pullMergedIntoIssueBase) = true
  · obtain ⟨hs, -⟩ := hBase hh' hc' hgr' ha hb htk' hmb
    subst hs
    refine hMergeQuiet waiting hwid hwline rfl rfl rfl rfl rfl rfl rfl rfl rfl ?_ (by rw [hwWait]; decide) hwFlag
    intro p hkey hres
    rcases hkey with ⟨rfl, _⟩ | hm
    · simp only [Bool.and_eq_true, beq_iff_eq] at hmb
      exact hres.2.2.2.2.1 (by rw [hwstep]; exact hmb.1.1)
    · have hG := (memberStanding_parts hm.2.1).2.2.1
      rw [hwGroup] at hG
      contradiction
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

namespace SiblingGuardPlant

/-- Keep the actual ready check except for the same-group blocker. -/
private def ready (s : State) (index : Nat) : Bool := Id.run do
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

def planner : LineStep := { (default : LineStep) with phase := Planning, role := Planner, claim := "p", agent := "x" }

def tester (agent : String) : LineStep :=
  { (default : LineStep) with phase := Testing, role := Tester, claim := "t", agent, together := true }

def waiter (agent : String) : AgentWaiter :=
  { (default : AgentWaiter) with
    generation := 3, task := "a", place := 2, role := Tester, claim := "t", agent, claimAgent := "t", episode := 5,
    start := { (default : Owe) with task := "a", place := 2, role := Tester, claim := "t", phase := Testing } }

def before (agent : String) : State :=
  { (default : State) with
    issue := "L-7", generation := 3, runningAgentsKnown := true, lastEffect := 5,
    tasks := [{ (default : Task) with id := "a", line := [planner, tester agent], «at» := 1, state := TaskRunning }],
    openRuns := [{ (default : OpenRun) with
      task := "a", place := 1, role := Planner, claim := "p", entry := 1, generation := 3 }],
    runningAgents := [{ task := "a", place := 1, agent := "x", claimAgent := "p", childrenHeld := false }],
    agentWaiters := [waiter agent] }

private def planted : State :=
  let q : Stepping := { s := before "x", effects := [], «at» := 0 }
  if ready q.s 0 then (startMemberWait q 0 0).s else q.s

private def fixed : State := (agentAvailable (before "x") 0 3 none).1

/-- The missing member conflict allows two live keys on the same agent. -/
theorem witness :
    AgentInv (before "x") ∧ invalidAgentWait (before "x") (waiter "x") = "" ∧
    agentWaitReady (before "x") 0 = false ∧ ready (before "x") 0 = true ∧
    (planted.runningAgents.map fun o => (o.task, o.place, o.agent)) = [("a", 1, "x"), ("a", 2, "x")] ∧
    LiveKeyId planted "a" 1 ∧ LiveKeyId planted "a" 2 ∧ ¬ OccupantsApart planted := by
  unfold AgentInv C5Frames.DistinctTasks
  decide +kernel

theorem control :
    (fixed.runningAgents.map fun o => (o.task, o.place)) = [("a", 1)] ∧ fixed.owed = [] ∧
    fixed.agentWaiters.map (·.episode) = [5] ∧ AgentInv fixed := by
  unfold AgentInv C5Frames.DistinctTasks
  decide +kernel

end SiblingGuardPlant

namespace LiveSiblingsDistinct

def after : State := (agentAvailable (SiblingGuardPlant.before "y") 0 3 none).1

private def missing : State := { after with runningAgents := after.runningAgents.filter (·.place != 2) }

/-- The two keys both start when their agents differ. The head's occupant alone does not cover the second key. -/
theorem witness :
    AgentInv (SiblingGuardPlant.before "y") ∧ invalidAgentWait (SiblingGuardPlant.before "y") (SiblingGuardPlant.waiter "y") = "" ∧
    agentWaitReady (SiblingGuardPlant.before "y") 0 = true ∧
    (after.runningAgents.map fun o => (o.task, o.place, o.agent)) = [("a", 1, "x"), ("a", 2, "y")] ∧
    LiveKeyId after "a" 1 ∧ LiveKeyId after "a" 2 ∧ AgentInv after := by
  unfold AgentInv C5Frames.DistinctTasks
  decide +kernel

theorem missing_member :
    RunningSnapshotFwd missing ∧ LiveKeyId missing "a" 2 ∧ ¬ RunningSnapshot missing ∧ RunningSnapshot after := by
  decide +kernel

end LiveSiblingsDistinct

namespace StaleSoleOccupant

private def stale : State :=
  { (default : State) with
    issue := "L-7", generation := 3, runningAgentsKnown := true,
    tasks := [{ (default : Task) with
      id := "a", line := [SiblingGuardPlant.planner, { SiblingGuardPlant.tester "y" with together := false }],
      «at» := 2, state := TaskRunning, wait := WaitAgent }],
    runningAgents := [{ task := "a", place := 1, agent := "x", claimAgent := "p", childrenHeld := false }] }

private def clean : State := { stale with runningAgents := [] }

theorem witness : RunningSnapshotFwd stale ∧ ¬ RunningSnapshot stale := by decide +kernel

theorem control : RunningSnapshotFwd clean ∧ RunningSnapshot clean := by decide +kernel

end StaleSoleOccupant

namespace DeliveredSiblingAlias

private def before (hasRun : Bool) : State :=
  { SiblingGuardPlant.before "x" with
    owed := [{ (default : Owed) with effect := 1, claim := "p", task := "a", place := 1, role := Planner, entry := 1 }],
    openRuns := if hasRun then (SiblingGuardPlant.before "x").openRuns else [] }

private def delivered (hasRun : Bool) : State := (step (before hasRun) (NewDelivered 300 1)).1

private def release (hasRun : Bool) := step (delivered hasRun) (NewAgentAvailable 310 3)

private def planted : State :=
  let q : Stepping := { s := delivered false, effects := [], «at» := 310 }
  if SiblingGuardPlant.ready q.s 0 then (startMemberWait q 0 0).s else q.s

/-- Closing an owe leaves the lead's occupant. Ignoring that key lets the next member take the same agent. -/
theorem witness :
    AgentInv (delivered false) ∧ (delivered false).owed = [] ∧ (delivered false).openRuns = [] ∧
    SiblingGuardPlant.ready (delivered false) 0 = true ∧ agentWaitReady (delivered false) 0 = false ∧
    (planted.runningAgents.map fun o => (o.task, o.place, o.agent)) = [("a", 1, "x"), ("a", 2, "x")] ∧
    ¬ OccupantsApart planted := by
  unfold AgentInv C5Frames.DistinctTasks
  decide +kernel

theorem control :
    ((release false).1.runningAgents.map fun o => (o.task, o.place)) = [("a", 1)] ∧
    (release false).1.agentWaiters.map (·.episode) = [5] ∧ AgentInv (release false).1 ∧
    AgentInv (delivered true) ∧
    ((release true).1.runningAgents.map fun o => (o.task, o.place)) = [("a", 1)] ∧ AgentInv (release true).1 := by
  unfold AgentInv C5Frames.DistinctTasks
  decide +kernel

end DeliveredSiblingAlias

namespace StrongDeliveryRowProbe

private def working : LineStep :=
  { (default : LineStep) with role := Tester, phase := Testing, claim := "t", agent := "x" }

private def occupant : AgentOccupant :=
  { task := "a", place := 1, agent := "x", claimAgent := "t", childrenHeld := false }

private def input (wait : String) (held : Bool) : State :=
  { (default : State) with
    issue := "L-7", generation := 3, lastEffect := 1, runningAgentsKnown := true,
    tasks := [{ (default : Task) with
      id := "a", line := [working], «at» := 1, state := TaskRunning, agentHeldByChildren := held, wait := wait }],
    childrenWait := if held then { (default : ChildrenWait) with owner := "a", start := Testing } else default,
    owed := [{ (default : Owed) with task := "a", place := 1, role := Tester, claim := "t", effect := 1, entry := 1 }],
    runningAgents := [occupant] }

/-- Keeping a row for a start held by the children wait allowed delivery to leave an invalid occupant. -/
theorem witness :
    let s := input WaitAgent true
    let out := (step s (NewDelivered 300 1)).1
    RunningSnapshotFwd s ∧ ¬ RecordedRow s occupant ∧ ¬ RunningSnapshot s ∧
      out.owed = [] ∧ out.runningAgents = [occupant] ∧ ¬ RecordedRow out occupant := by
  decide +kernel

theorem control :
    let base := input WaitAgent true
    let held := { base with
      tasks := base.tasks.set 0 { base.tasks.getD 0 default with state := TaskAwaitingChildren }
      runningAgents := [] }
    let free := input "" false
    AgentInv held ∧ AgentInv (step held (NewDelivered 300 1)).1 ∧
      AgentInv free ∧ AgentInv (step free (NewDelivered 300 1)).1 := by
  unfold AgentInv C5Frames.DistinctTasks
  decide +kernel

end StrongDeliveryRowProbe

namespace DeliveryWaitOwner

private def head : LineStep :=
  { (default : LineStep) with role := Planner, phase := Planning, owner := true }

private def member : LineStep :=
  { (default : LineStep) with role := Tester, phase := Testing, claim := "t", agent := "x", together := true }

private def occupant : AgentOccupant :=
  { task := "a", place := 2, agent := "x", claimAgent := "t", childrenHeld := false }

private def input (owner : String) : State :=
  { (default : State) with
    issue := "L-7", generation := 3, lastEffect := 1, runningAgentsKnown := true,
    tasks := [{ (default : Task) with id := "a", line := [head, member], «at» := 1, state := TaskRunning }],
    childrenWait := { (default : ChildrenWait) with owner, start := Testing },
    owed := [{ (default : Owed) with task := "a", place := 2, role := Tester, claim := "t", effect := 1, entry := 1 }],
    runningAgents := [occupant] }

private def finished (owner : String) := (step (input owner) (NewDelivered 300 1)).1

/-- A task-level flag is not enough: the child wait's owner has no row even if a sibling's owe has not closed. -/
theorem witness :
    (input "a").tasks.all (fun t => !t.agentHeldByChildren) = true ∧ LiveKeyId (input "a") "a" 2 ∧
      ¬ RecordedRow (input "a") occupant ∧ ¬ RunningSnapshot (input "a") ∧
      (finished "a").owed = [] ∧ OccupantStands (finished "a") ∧
      (finished "a").runningAgents = [occupant] ∧ ¬ RecordedRow (finished "a") occupant := by
  decide +kernel

theorem control :
    AgentInv (input "b") ∧ (finished "b").owed = [] ∧ (finished "b").runningAgents = [occupant] ∧
      AgentInv (finished "b") := by
  unfold AgentInv C5Frames.DistinctTasks
  decide +kernel

end DeliveryWaitOwner

namespace MoveEntryWaitRowProbe

private def owner : LineStep :=
  { (default : LineStep) with role := Planner, phase := Planning, owner := true }

private def tester : LineStep :=
  { (default : LineStep) with role := Tester, phase := Testing, claim := "t", agent := "x" }

private def reviewer : LineStep :=
  { (default : LineStep) with role := Reviewer, phase := Reviewing, claim := "r", agent := "y", together := true }

private def current : Task :=
  { (default : Task) with id := "a", state := TaskRunning, «at» := 1, line := [owner, tester, reviewer] }

private def base : Stepping :=
  { «at» := 300, effects := [], s := { (default : State) with
    issue := "L-7", generation := 3, lastEffect := 1, runningAgentsKnown := true, tasks := [current] } }

private def atGroup (wait : String) : Task := { current with «at» := 2, wait := wait }

private def entered (wait : String) : Stepping :=
  let goal := atGroup wait
  enter { base with s.tasks := base.s.tasks.set 0 goal } goal false default "" default

/-- Entering a group without clearing the old attestation wait leaves occupants that do not stand. -/
theorem witness :
    AgentInv base.s ∧ (taskIndex base.s.tasks "a").1 = 0 ∧ 0 < base.s.tasks.length ∧
      (base.s.tasks.getD 0 default).id = (atGroup WaitAttestation).id ∧ 0 ≤ base.s.lastEffect.toInt ∧
      IdsPositive (entered WaitAttestation).effects ∧
      (entered WaitAttestation).s.runningAgents.map (·.place) = [2, 3] ∧
      ¬ OccupantStands (entered WaitAttestation).s ∧ ¬ RunningSnapshot (entered WaitAttestation).s := by
  unfold AgentInv C5Frames.DistinctTasks IdsPositive
  decide +kernel

theorem control :
    AgentInv base.s ∧ (entered "").s.runningAgents.map (·.place) = [2, 3] ∧ AgentInv (entered "").s := by
  unfold AgentInv C5Frames.DistinctTasks
  decide +kernel

private def solo (wait : String) : Task :=
  { atGroup wait with line := [owner, tester] }

private def enteredSolo (wait : String) : Stepping :=
  let goal := solo wait
  enter { base with s.tasks := base.s.tasks.set 0 goal } goal false default "" default

/-- The same unchecked wait also leaves a non-standing occupant when the destination is a single step. -/
theorem solo_witness :
    AgentInv base.s ∧ (taskIndex base.s.tasks "a").1 = 0 ∧ 0 < base.s.tasks.length ∧
      (base.s.tasks.getD 0 default).id = (solo WaitAttestation).id ∧ 0 ≤ base.s.lastEffect.toInt ∧
      grouped (solo WaitAttestation) = false ∧ IdsPositive (enteredSolo WaitAttestation).effects ∧
      (enteredSolo WaitAttestation).s.runningAgents.map (·.place) = [2] ∧
      ¬ OccupantStands (enteredSolo WaitAttestation).s ∧ ¬ RunningSnapshot (enteredSolo WaitAttestation).s := by
  unfold AgentInv C5Frames.DistinctTasks IdsPositive
  decide +kernel

theorem solo_control :
    AgentInv base.s ∧ (enteredSolo "").s.runningAgents.map (·.place) = [2] ∧ AgentInv (enteredSolo "").s := by
  unfold AgentInv C5Frames.DistinctTasks
  decide +kernel

end MoveEntryWaitRowProbe

namespace ChildHeldHandoffProbe

private def input (held : Bool) : State :=
  { (default : State) with
    issue := "L-7", generation := 3, lastEffect := 5, runningAgentsKnown := true
    childrenWait := if held then { (default : ChildrenWait) with owner := "a", start := Testing } else default
    tasks := [{ (default : Task) with
      id := "a", state := TaskRunning, «at» := 1, wait := WaitAttestation, agentHeldByChildren := held,
      line := [{ (default : LineStep) with role := Tester, phase := Testing, claim := "t", agent := "x" }] }] }

private def hand : Event := NewAwaitAgent 200
  { (default : Owe) with task := "a", place := 1, role := Tester, phase := Testing, claim := "t" }

/-- Raw hand-off matches the forged running task even though the loader would read it as awaiting children. -/
theorem witness :
    let s := input true
    let out := step s hand
    RunningSnapshotFwd s ∧ OccupantsApart s ∧ ¬ HeldRelease.ChildrenHeldTaskAwaits s ∧ ¬ RunningSnapshot s ∧
      0 ≤ s.lastEffect ∧ (∀ w ∈ s.agentWaiters, w.episode ≤ s.lastEffect) ∧ IdsPositive out.2 ∧
      out.1.runningAgents.map (·.place) = [1] ∧ ¬ RunningSnapshot out.1 := by
  unfold IdsPositive
  decide +kernel

theorem control :
    AgentInv (input false) ∧ AgentInv (step (input false) hand).1 ∧
      (step (input false) hand).1.runningAgents.map (·.place) = [1] := by
  unfold AgentInv C5Frames.DistinctTasks
  decide +kernel

end ChildHeldHandoffProbe

namespace MoveEntryStateProbe

private def owner : LineStep :=
  { (default : LineStep) with phase := Planning, role := Planner, owner := true }

private def tester : LineStep :=
  { (default : LineStep) with phase := Testing, role := Tester, claim := "t", agent := "x" }

private def current : Task :=
  { (default : Task) with id := "a", «at» := 1, line := [owner, tester], state := TaskRunning }

private def before : Stepping :=
  { «at» := 300, effects := [], s := { (default : State) with
    issue := "L-7", generation := 3, lastEffect := 1, runningAgentsKnown := true, tasks := [current] } }

private def dest (state : String) : Task := { current with «at» := 2, state }

private def after (state : String) : Stepping :=
  let t := dest state
  enter { before with s.tasks := before.s.tasks.set 0 t } t false default "" default

/-- A move with an empty task wait can still record an invalid row if its replacement task is already done. -/
theorem witness :
    let T' := dest TaskDone
    let e := after TaskDone
    (before.s.tasks.getD 0 default).id = T'.id ∧ (taskIndex before.s.tasks T'.id).1 = 0 ∧
    0 < before.s.tasks.length ∧ C5Frames.DistinctTasks before.s ∧ SnapshotBut before.s [T'.id] ∧
    ApartBut before.s [T'.id] ∧ 0 ≤ before.s.lastEffect.toInt ∧
    ((retroHoldOf before.s T').2 = false → childrenHold before T' (default : Notice).phase = false → T'.wait = "") ∧
    ¬ ((retroHoldOf before.s T').2 = false →
      childrenHold before T' (default : Notice).phase = false → T'.state = TaskRunning) ∧
    (∀ f ∈ e.effects.drop before.effects.length, 0 < f.id) ∧
    e.s.runningAgents.map (·.place) = [2] ∧ ¬ RunningSnapshot e.s := by
  have h : AgentInv before.s := by unfold AgentInv C5Frames.DistinctTasks; decide +kernel
  refine ⟨rfl, rfl, Nat.zero_lt_succ _, h.2.2, snapshotBut_of h.1 _, apartBut_of' h.2.1 _, by decide,
    (fun _ _ => rfl), ?_⟩
  decide +kernel

theorem control :
    (after TaskRunning).s.runningAgents.map (·.place) = [2] ∧ AgentInv (after TaskRunning).s := by
  unfold AgentInv C5Frames.DistinctTasks
  decide +kernel

private def other (wait : String) : Task :=
  { current with id := "b", line := [owner, { tester with together := true }], wait }

private def extraBase (wait : String) : Stepping :=
  { before with s.tasks := [current, other wait] }

private def extraAfter (wait : String) : Stepping :=
  let B := extraBase wait
  let t := dest TaskRunning
  enter { B with s.tasks := B.s.tasks.set 0 t } t false default "" default

private def RowFrameBeforeMask (s : State) (xs : List String) : Prop :=
  s.runningAgentsKnown = true ∧ s.runningAgents.Pairwise OccBefore ∧
    (∀ t ∈ s.tasks, t.id ∉ xs → ∀ p, LiveKey s t p → ReservesAt s t p →
      ∃ a ∈ s.runningAgents, a.task = t.id ∧ a.place = p ∧ a.childrenHeld = false ∧
        Occupies a (startIdentity s (memberView t p) (stepAt t p).1 (claimOf s t p))) ∧
    (∀ a ∈ s.runningAgents, a.task ∉ xs → RecordedRow s a) ∧
    (∀ a ∈ s.runningAgents, a.task ∉ xs → Stands s a) ∧ HeldStartsOwned s

private theorem extraFrame (wait : String) :
    RowFrameBeforeMask (extraBase wait).s ["a"] ∧ ApartBut (extraBase wait).s ["a"] := by
  refine ⟨⟨rfl, List.Pairwise.nil, ?_, ?_, ?_, ?_⟩, ?_⟩
  · intro t ht hne p hkey hr
    change t ∈ [current, other wait] at ht
    rcases List.mem_cons.1 ht with rfl | hot
    · exact (hne (List.mem_singleton_self _)).elim
    · rcases List.mem_singleton.1 hot with rfl
      rcases hkey with ⟨hat, _⟩ | ⟨_, _, _, hmember⟩
      · rw [hat] at hr
        have hno : ¬ ReservesAt (extraBase "").s (other "") (other "").«at» := by decide +kernel
        exact (hno hr).elim
      · rcases hmember with ⟨_, h, _⟩ | ⟨_, h, _⟩ <;> exact (List.not_mem_nil h).elim
  · intro _ h; exact (List.not_mem_nil h).elim
  · intro _ h; exact (List.not_mem_nil h).elim
  · intro _ h; exact (List.not_mem_nil h).elim
  · intro _ h; exact (List.not_mem_nil h).elim

/-- The raw move leaves an unrelated joined task in its old ordinary agent wait; the partial contract rejects it. -/
theorem unrelated_wait_witness :
    let B := extraBase WaitAgent
    let T' := dest TaskRunning
    let e := extraAfter WaitAgent
    (B.s.tasks.getD 0 default).id = T'.id ∧ (taskIndex B.s.tasks T'.id).1 = 0 ∧
    0 < B.s.tasks.length ∧ C5Frames.DistinctTasks B.s ∧ RowFrameBeforeMask B.s [T'.id] ∧
    ApartBut B.s [T'.id] ∧ 0 ≤ B.s.lastEffect.toInt ∧
    ((retroHoldOf B.s T').2 = false → childrenHold B T' (default : Notice).phase = false → T'.wait = "") ∧
    ((retroHoldOf B.s T').2 = false → childrenHold B T' (default : Notice).phase = false → T'.state = TaskRunning) ∧
    (∀ f ∈ e.effects.drop B.effects.length, 0 < f.id) ∧
    e.s.runningAgents.map (·.place) = [2] ∧ ¬ RunningSnapshot e.s ∧ ¬ SnapshotBut B.s [T'.id] := by
  refine ⟨rfl, rfl, Nat.zero_lt_succ _, by unfold C5Frames.DistinctTasks; decide +kernel,
    (extraFrame WaitAgent).1, (extraFrame WaitAgent).2, by decide,
    (fun _ _ => rfl), (fun _ _ => rfl), ?_, ?_, ?_, ?_⟩
  · decide +kernel
  · decide +kernel
  · decide +kernel
  · intro h
    have hbad : ¬ HeldRelease.NoGroupedTaskAgentWait (snapshotWithout (extraBase WaitAgent).s ["a"]) := by
      decide +kernel
    have hm : SnapshotMemberClauses (snapshotWithout (extraBase WaitAgent).s ["a"]) := h.2.2.2.2.2.2
    exact hbad hm.2.2.2.1

theorem unrelated_wait_control :
    (extraAfter "").s.runningAgents.map (·.place) = [2] ∧ AgentInv (extraAfter "").s := by
  unfold AgentInv C5Frames.DistinctTasks
  decide +kernel

end MoveEntryStateProbe

namespace HandoffWaitOwnerPhaseProbe

private def before (owner : String) : State :=
  { (default : State) with
    issue := "L-7", generation := 3, lastEffect := 1, runningAgentsKnown := true,
    childrenWait := { (default : ChildrenWait) with owner, start := Planning },
    tasks := [{ (default : Task) with
      id := "a", «at» := 1, state := TaskRunning, wait := WaitAttestation,
      line := [{ (default : LineStep) with phase := Testing, role := Tester, claim := "t", agent := "x" }] }] }

private def hand : Event := NewAwaitAgent 200
  { (default : Owe) with task := "a", place := 1, role := Tester, phase := Testing, claim := "t" }

/-- The flag can be false for a forged owner whose running place is not the held phase. -/
theorem witness :
    let s := before "a"
    let e := step s hand
    RunningSnapshotFwd s ∧ OccupantsApart s ∧ HeldRelease.ChildrenHeldTaskAwaits s ∧
    HeldRelease.OccupantTasksWaitEmpty s ∧ ¬ RunningSnapshot s ∧
    0 ≤ s.lastEffect ∧ (∀ w ∈ s.agentWaiters, w.episode ≤ s.lastEffect) ∧ IdsPositive e.2 ∧
    e.1.runningAgents.map (·.place) = [1] ∧ HeldRelease.OccupantTasksWaitEmpty e.1 ∧
    ¬ RunningSnapshot e.1 ∧ ¬ HeldRelease.ChildrenWaitOwnerAwaits s := by
  unfold IdsPositive
  decide +kernel

theorem control :
    AgentInv (before "b") ∧ HeldRelease.ChildrenWaitOwnerAwaits (before "b") ∧ AgentInv (step (before "b") hand).1 ∧
    (step (before "b") hand).1.runningAgents.map (·.place) = [1] := by
  unfold AgentInv C5Frames.DistinctTasks
  decide +kernel

end HandoffWaitOwnerPhaseProbe

namespace OwnerRetroSettleProbe

private def impl : LineStep :=
  { (default : LineStep) with phase := Implementing, role := Implementer, claim := "i", agent := "x", implements := true }

private def retro : LineStep := { impl with phase := Retro, implements := false }

private def input (state owner : String) : State :=
  { (default : State) with
    issue := "L-7", generation := 3, lastEffect := 1, runningAgentsKnown := true,
    childrenWait := { (default : ChildrenWait) with owner, start := Retro },
    tasks := [{ (default : Task) with id := "a", line := [impl, retro], «at» := 2, state }] }

private def out (state owner : String) := step (input state owner) (NewSettle 300)

private def ownerNotRunning (s : State) : Prop :=
  ∀ t ∈ s.tasks, s.childrenWait.owner ≠ "" → s.childrenWait.owner = t.id → t.state ≠ TaskRunning

instance (s : State) : Decidable (ownerNotRunning s) := by unfold ownerNotRunning; infer_instance

/-- Excluding only a running owner would still let settle release the owner as an independent held retro. -/
theorem witness :
    let s := input TaskHeldForChildren "a"
    let e := out TaskHeldForChildren "a"
    RunningSnapshotFwd s ∧ OccupantsApart s ∧ ownerNotRunning s ∧ HeldRelease.ChildrenHeldTaskAwaits s ∧
    HeldRelease.OccupantTasksWaitEmpty s ∧ ¬ RunningSnapshot s ∧
    0 ≤ s.lastEffect ∧ (∀ w ∈ s.agentWaiters, w.episode ≤ s.lastEffect) ∧ IdsPositive e.2 ∧
    (e.1.tasks.getD 0 default).state = TaskRunning ∧ ¬ ownerNotRunning e.1 ∧
    e.1.runningAgents.map (·.place) = [2] ∧ ¬ RunningSnapshot e.1 ∧ ¬ HeldRelease.ChildrenWaitOwnerAwaits s := by
  unfold IdsPositive
  decide +kernel

theorem control :
    let loaded := input TaskAwaitingChildren "a"
    let e := out TaskAwaitingChildren "a"
    AgentInv loaded ∧ HeldRelease.ChildrenWaitOwnerAwaits loaded ∧ e.1.runningAgents = [] ∧
    HeldRelease.ChildrenWaitOwnerAwaits e.1 ∧ AgentInv e.1 ∧
    (out TaskHeldForChildren "b").1.runningAgents.map (·.place) = [2] ∧ AgentInv (out TaskHeldForChildren "b").1 := by
  unfold AgentInv C5Frames.DistinctTasks
  decide +kernel

end OwnerRetroSettleProbe

namespace EntryLoadFactsProbe

private def lead : LineStep :=
  { (default : LineStep) with phase := Planning, role := Planner, owner := true }

private def tester : LineStep :=
  { (default : LineStep) with phase := Testing, role := Tester, claim := "t", agent := "x" }

private def source (held : Bool) : Task :=
  { (default : Task) with
    id := "a", «at» := 1, line := [lead, tester]
    state := if held then TaskAwaitingChildren else TaskRunning
    agentHeldByChildren := held }

private def before (held : Bool) : Stepping :=
  { «at» := 300, effects := [], s := { (default : State) with
    issue := "L-7", generation := 3, lastEffect := 1, runningAgentsKnown := true, tasks := [source held]
    childrenWait := if held then { (default : ChildrenWait) with owner := "a", start := Planning } else default } }

private def destination (flag : Bool) : Task := { source false with «at» := 2, agentHeldByChildren := flag }

private def after (held flag : Bool) : Stepping :=
  let B := before held
  let t := destination flag
  enter { B with s.tasks := B.s.tasks.set 0 t } t false default "" default

private def oldMovePremises (held flag : Bool) : Prop :=
  let B := before held
  let T' := destination flag
  let e := after held flag
  (B.s.tasks.getD 0 default).id = T'.id ∧ (taskIndex B.s.tasks T'.id).1 = 0 ∧
  0 < B.s.tasks.length ∧ C5Frames.DistinctTasks B.s ∧ SnapshotBut B.s [T'.id] ∧ ApartBut B.s [T'.id] ∧
  0 ≤ B.s.lastEffect.toInt ∧ T'.wait = "" ∧ T'.state = TaskRunning ∧
  (∀ f ∈ e.effects.drop B.effects.length, 0 < f.id)

private theorem premises (held flag : Bool) : oldMovePremises held flag := by
  have h : AgentInv (before held).s := by
    cases held <;> unfold AgentInv C5Frames.DistinctTasks <;> decide +kernel
  have h0 : 0 ≤ (before held).s.lastEffect.toInt := by cases held <;> decide +kernel
  refine ⟨rfl, rfl, Nat.zero_lt_succ _, h.2.2, snapshotBut_of h.1 _, apartBut_of' h.2.1 _, h0, rfl, rfl, ?_⟩
  cases held <;> cases flag <;> decide +kernel

/-- Supplying the still-held owner as a free destination violates the child-wait invariant. -/
theorem owner_witness :
    oldMovePremises true false ∧ AgentInv (before true).s ∧
    ¬ StartAgentStep.FreeEntryReady (before true) (destination false) ∧
    (after true false).s.runningAgents.map (·.place) = [2] ∧
    ¬ HeldRelease.ChildrenWaitOwnerAwaits (after true false).s ∧ ¬ RunningSnapshot (after true false).s := by
  refine ⟨premises _ _, ?_⟩
  unfold AgentInv C5Frames.DistinctTasks StartAgentStep.FreeEntryReady StartAgentStep.EntryFreeOfChildren
  decide +kernel

/-- Supplying a running destination with the hold flag still set violates the flag invariant. -/
theorem flag_witness :
    oldMovePremises false true ∧ AgentInv (before false).s ∧
    ¬ StartAgentStep.FreeEntryReady (before false) (destination true) ∧
    ¬ HeldRelease.ChildrenHeldTaskAwaits (after false true).s ∧ ¬ RunningSnapshot (after false true).s := by
  refine ⟨premises _ _, ?_⟩
  unfold AgentInv C5Frames.DistinctTasks StartAgentStep.FreeEntryReady StartAgentStep.EntryFreeOfChildren
  decide +kernel

theorem control :
    oldMovePremises false false ∧ StartAgentStep.FreeEntryReady (before false) (destination false) ∧
    (after false false).s.runningAgents.map (·.place) = [2] ∧ AgentInv (after false false).s := by
  refine ⟨premises _ _, ?_⟩
  unfold AgentInv C5Frames.DistinctTasks StartAgentStep.FreeEntryReady StartAgentStep.EntryFreeOfChildren
  decide +kernel

private def implementer : LineStep :=
  { (default : LineStep) with phase := Implementing, role := Implementer, claim := "i", agent := "x", implements := true }

private def retro : LineStep := { implementer with phase := Retro, implements := false }

private def retroBase (held : Bool) : Stepping :=
  let q := before held
  { q with s.beneath := ["L-8"], s.tasks := [{ source held with line := [lead, implementer, retro] }] }

private def retroDestination (flag : Bool) : Task :=
  { destination flag with «at» := 3, line := [lead, implementer, retro] }

private def retroAfter (held flag : Bool) : Stepping :=
  let B := retroBase held
  let t := retroDestination flag
  enter { B with s.tasks := B.s.tasks.set 0 t } t false default "" default

private def retroPremises (held flag : Bool) : Prop :=
  let B := retroBase held
  let T' := retroDestination flag
  let e := retroAfter held flag
  (B.s.tasks.getD 0 default).id = T'.id ∧ (taskIndex B.s.tasks T'.id).1 = 0 ∧
  0 < B.s.tasks.length ∧ C5Frames.DistinctTasks B.s ∧ SnapshotBut B.s [T'.id] ∧ ApartBut B.s [T'.id] ∧
  0 ≤ B.s.lastEffect.toInt ∧
  (retroHoldOf B.s T').2 = true ∧
  ((retroHoldOf B.s T').2 = false → childrenHold B T' (default : Notice).phase = false →
    StartAgentStep.FreeEntryReady B T') ∧ (∀ f ∈ e.effects.drop B.effects.length, 0 < f.id)

private theorem retro_premises (held flag : Bool) : retroPremises held flag := by
  have h : AgentInv (retroBase held).s := by
    cases held <;> unfold AgentInv C5Frames.DistinctTasks <;> decide +kernel
  have h0 : 0 ≤ (retroBase held).s.lastEffect.toInt := by cases held <;> decide +kernel
  have hHold : (retroHoldOf (retroBase held).s (retroDestination flag)).2 = true := by
    cases held <;> cases flag <;> decide +kernel
  refine ⟨rfl, rfl, Nat.zero_lt_succ _, h.2.2, snapshotBut_of h.1 _, apartBut_of' h.2.1 _, h0, hHold, ?_, ?_⟩
  · intro hf _
    exact Bool.noConfusion (hf.symm.trans hHold)
  · cases held <;> cases flag <;> decide +kernel

/-- Starting an independent retro hold for the still-named owner violates the child-wait invariant. -/
theorem retro_owner_witness :
    retroPremises true false ∧ ¬ StartAgentStep.EntryFreeOfChildren (retroBase true) (retroDestination false) ∧
      (retroAfter true false).s.runningAgents.map (·.place) = [3] ∧
      ¬ HeldRelease.ChildrenWaitOwnerAwaits (retroAfter true false).s ∧ ¬ RunningSnapshot (retroAfter true false).s := by
  refine ⟨retro_premises _ _, ?_⟩
  unfold StartAgentStep.EntryFreeOfChildren
  decide +kernel

/-- The child-wait flag cannot be copied into the destination of an independent retro hold. -/
theorem retro_flag_witness :
    retroPremises false true ∧ ¬ StartAgentStep.EntryFreeOfChildren (retroBase false) (retroDestination true) ∧
      ¬ HeldRelease.ChildrenHeldTaskAwaits (retroAfter false true).s ∧ ¬ RunningSnapshot (retroAfter false true).s := by
  refine ⟨retro_premises _ _, ?_⟩
  unfold StartAgentStep.EntryFreeOfChildren
  decide +kernel

theorem retro_control :
    retroPremises false false ∧ StartAgentStep.EntryFreeOfChildren (retroBase false) (retroDestination false) ∧
      (retroAfter false false).s.runningAgents.map (·.place) = [3] ∧ AgentInv (retroAfter false false).s := by
  refine ⟨retro_premises _ _, ?_⟩
  unfold AgentInv C5Frames.DistinctTasks StartAgentStep.EntryFreeOfChildren
  decide +kernel

end EntryLoadFactsProbe

namespace EntryHoldMask

private def lead : LineStep := { (default : LineStep) with phase := Planning, role := Planner, owner := true }
private def test : LineStep := { (default : LineStep) with phase := Testing, role := Tester, claim := "test", agent := "x" }
private def rev : LineStep := { test with phase := Reviewing, role := Reviewer, together := true, claim := "review", agent := "y" }
private def source : Task := { (default : Task) with id := "a", «at» := 1, state := TaskRunning, line := [lead, test, rev] }
private def before : Stepping := { effects := [], «at» := 2, s := { (default : State) with
  generation := 3, lastEffect := 10, runningAgentsKnown := true, tasks := [source], openChildren := [default] } }
private def target (wait : String) : Task := { source with «at» := 2, wait }
private def ended : Notice := { (default : Notice) with phase := Planning }
private def out (wait : String) : Stepping :=
  enter { before with s.tasks := before.s.tasks.set 0 (target wait) } (target wait) false default "" ended

private def premises (wait : String) : Prop :=
  let t := target wait
  (before.s.tasks.getD 0 default).id = t.id ∧ (taskIndex before.s.tasks t.id).1 = 0 ∧
  0 < before.s.tasks.length ∧ C5Frames.DistinctTasks before.s ∧ SnapshotBut before.s [t.id] ∧ ApartBut before.s [t.id] ∧
  0 ≤ before.s.lastEffect.toInt ∧
  ((retroHoldOf before.s t).2 = false → childrenHold before t ended.phase = false → StartAgentStep.FreeEntryReady before t) ∧
  ((retroHoldOf before.s t).2 = true → StartAgentStep.EntryFreeOfChildren before t) ∧
  (∀ f ∈ (out wait).effects.drop before.effects.length, 0 < f.id)

private theorem premise (wait : String) (hc : childrenHold before (target wait) ended.phase = true)
    (hr : (retroHoldOf before.s (target wait)).2 = false)
    (hp : ∀ f ∈ (out wait).effects.drop before.effects.length, 0 < f.id) :
    premises wait := by
  have h : AgentInv before.s := by
    unfold AgentInv C5Frames.DistinctTasks
    decide +kernel
  refine ⟨rfl, rfl, Nat.zero_lt_succ _, h.2.2, snapshotBut_of h.1 _, apartBut_of' h.2.1 _, ?_, ?_, ?_, hp⟩
  · decide +kernel
  · intro _ hh
    exact Bool.noConfusion (hh.symm.trans hc)
  · intro hh
    exact Bool.noConfusion (hh.symm.trans hr)

/-- The child hold changes the task's state but keeps its task-wide agent wait. -/
theorem wait_case : premises WaitAgent ∧ ¬ HeldRelease.NoGroupedTaskAgentWait (out WaitAgent).s ∧
    ¬ RunningSnapshot (out WaitAgent).s := by
  exact ⟨premise _ (by decide +kernel) (by decide +kernel) (by decide +kernel), by decide +kernel⟩

theorem wait_control : premises "" ∧ AgentInv (out "").s := by
  refine ⟨premise _ (by decide +kernel) (by decide +kernel) (by decide +kernel), ?_⟩
  unfold AgentInv C5Frames.DistinctTasks
  decide +kernel

private def queueBefore (duplicate : Bool) : Stepping :=
  let w : AgentWaiter := { (default : AgentWaiter) with task := "a", place := 1, episode := 3, generation := 3 }
  { before with s.agentWaiters := if duplicate then [w, { w with episode := 4 }] else [w] }

private def queueAfter (duplicate : Bool) : Stepping :=
  let B := queueBefore duplicate
  let t := target ""
  enter { B with s.tasks := B.s.tasks.set 0 t } t false default "" ended

private def snapshotBeforeKeepingQueue (s : State) (xs : List String) : Prop :=
  s.runningAgentsKnown = true ∧ s.runningAgents.Pairwise OccBefore ∧
    (∀ t ∈ s.tasks, t.id ∉ xs → ∀ p, LiveKey s t p → ReservesAt s t p →
      ∃ a ∈ s.runningAgents, a.task = t.id ∧ a.place = p ∧ a.childrenHeld = false ∧
        Occupies a (startIdentity s (memberView t p) (stepAt t p).1 (claimOf s t p))) ∧
    (∀ a ∈ s.runningAgents, a.task ∉ xs → RecordedRow s a) ∧
    (∀ a ∈ s.runningAgents, a.task ∉ xs → Stands s a) ∧ HeldStartsOwned s ∧
    SnapshotMemberClauses { (snapshotWithout s xs) with agentWaiters := s.agentWaiters.filter fun w => !xs.contains w.task }

private theorem queueMask : snapshotBeforeKeepingQueue (queueBefore true).s ["a"] := by
  have h0 : RunningSnapshot before.s := by decide +kernel
  have hMask : { (snapshotWithout (queueBefore true).s ["a"]) with
      agentWaiters := (queueBefore true).s.agentWaiters.filter fun w => !["a"].contains w.task } =
        snapshotWithout before.s ["a"] := by decide +kernel
  refine ⟨rfl, List.Pairwise.nil, ?_, ?_, ?_, ?_, ?_⟩
  · intro t ht hx
    have he : t = source := List.mem_singleton.1 ht
    subst t
    exact (hx (show "a" ∈ ["a"] from List.mem_cons_self)).elim
  · exact fun _ ho => (List.not_mem_nil ho).elim
  · exact fun _ ho => (List.not_mem_nil ho).elim
  · unfold HeldStartsOwned
    decide +kernel
  · rw [hMask]
    exact (snapshotBut_of h0 ["a"]).2.2.2.2.2.2

/-- Two episodes at one key do not become unique just because their task's entry hides both. -/
theorem queue_case :
    let B := queueBefore true
    let t := target ""
    let E := queueAfter true
    (B.s.tasks.getD 0 default).id = t.id ∧ (taskIndex B.s.tasks t.id).1 = 0 ∧
      0 < B.s.tasks.length ∧ C5Frames.DistinctTasks B.s ∧
      snapshotBeforeKeepingQueue B.s [t.id] ∧ ApartBut B.s [t.id] ∧
      0 ≤ B.s.lastEffect.toInt ∧ t.wait = "" ∧ (retroHoldOf B.s t).2 = false ∧
      childrenHold B t ended.phase = true ∧ (∀ f ∈ E.effects.drop B.effects.length, 0 < f.id) ∧
      E.s.agentWaiters = B.s.agentWaiters ∧ ¬ HeldRelease.CurrentOwnedKeysUnique E.s ∧ ¬ RunningSnapshot E.s := by
  refine ⟨rfl, rfl, Nat.zero_lt_succ _, ?_, queueMask, ?_, ?_⟩
  · unfold C5Frames.DistinctTasks
    decide +kernel
  · intro a ha
    exact (List.not_mem_nil ha).elim
  · decide +kernel

theorem queue_control :
    AgentInv (queueBefore false).s ∧ AgentInv (queueAfter false).s ∧
      (queueAfter false).s.agentWaiters = (queueBefore false).s.agentWaiters := by
  unfold AgentInv C5Frames.DistinctTasks
  decide +kernel

end EntryHoldMask

namespace EntryRetroPlaceBoundary

private def lead : LineStep := { (default : LineStep) with phase := Planning, role := Planner, owner := true }
private def tester : LineStep := { (default : LineStep) with phase := Testing, role := Tester, claim := "t", agent := "x" }
private def tail : LineStep := { tester with phase := Retro }
private def joined : LineStep := { tester with phase := Reviewing, role := Reviewer, together := true }
private def t : Task := { (default : Task) with id := "a", «at» := 1, state := TaskRunning, line := [lead, tester, tail] }
private def retroRun : OpenRun := { (default : OpenRun) with
  task := "a", place := 3, generation := 3, retroOpen := true }
private def B : Stepping := { effects := [], «at» := 200, s := { (default : State) with
  generation := 3, lastEffect := 10, runningAgentsKnown := true, tasks := [t], openChildren := [default], openRuns := [retroRun] } }
private def replacement (x : LineStep) : Task := { t with «at» := 2, line := [lead, tester, x] }
private def ended : Notice := { (default : Notice) with phase := Planning }
private def out (x : LineStep) : Stepping :=
  enter { B with s.tasks := B.s.tasks.set 0 (replacement x) } (replacement x) false default "" ended

private def premises (x : LineStep) : Prop :=
  let u := replacement x
  let E := out x
  (B.s.tasks.getD 0 default).id = u.id ∧ (taskIndex B.s.tasks u.id).1 = 0 ∧
  0 < B.s.tasks.length ∧ C5Frames.DistinctTasks B.s ∧ SnapshotBut B.s [u.id] ∧ ApartBut B.s [u.id] ∧
  0 ≤ B.s.lastEffect.toInt ∧ (retroHoldOf B.s u).2 = false ∧ childrenHold B u ended.phase = true ∧
  u.wait = "" ∧ (∀ f ∈ E.effects.drop B.effects.length, 0 < f.id)

private theorem input_ok : AgentInv B.s := by
  unfold AgentInv C5Frames.DistinctTasks
  decide +kernel

private theorem premise (x : LineStep)
    (h : (retroHoldOf B.s (replacement x)).2 = false ∧ childrenHold B (replacement x) ended.phase = true ∧
      (∀ f ∈ (out x).effects.drop B.effects.length, 0 < f.id)) : premises x :=
  ⟨rfl, rfl, Nat.zero_lt_succ _, input_ok.2.2, snapshotBut_of input_ok.1 _, apartBut_of' input_ok.2.1 _,
    by decide +kernel, h.1, h.2.1, rfl, h.2.2⟩

/-- A raw replacement can relabel a retained retro's place unless its line has the same projection. -/
theorem relabels_retro : premises joined ∧ (out joined).s.openRuns = B.s.openRuns ∧
    ¬ HeldRelease.RetroOpenOffStepPlaces (out joined).s ∧ ¬ RunningSnapshot (out joined).s :=
  ⟨premise _ (by decide +kernel), by decide +kernel⟩

theorem unchanged_line_control : premises tail ∧ (out tail).s.openRuns = B.s.openRuns ∧ AgentInv (out tail).s := by
  refine ⟨premise _ (by decide +kernel), ?_⟩
  unfold AgentInv C5Frames.DistinctTasks
  decide +kernel

private def remapped : State := { B.s with openRuns := [{ retroRun with place := 2 }] }

private theorem calm_change : StartAgentStep.SnapshotCalm B.s remapped := by
  refine ⟨⟨rfl, rfl, rfl, rfl, ?_⟩, ?_, ?_, ?_, fun h => h⟩
  · intro u hu _ hLive _
    exact ⟨u, hu, rfl, rfl, rfl, rfl, hLive⟩
  · intro u hu _ p hLive _
    have hEq : u = t := List.mem_singleton.1 hu
    have hSt := hLive.2.1
    rw [hEq] at hSt
    have hg : grouped t = false := by decide +kernel
    simp [memberStanding, hg] at hSt
  · exact fun _ h => (List.not_mem_nil h).elim
  · exact fun _ h => (List.not_mem_nil h).elim

theorem calm_relabels :
    AgentInv B.s ∧ StartAgentStep.SnapshotCalm B.s remapped ∧ SnapshotMemberClauses remapped ∧
      ¬ HeldRelease.RetroOpenOffStepPlaces remapped ∧ ¬ RunningSnapshot remapped :=
  ⟨input_ok, calm_change, by decide +kernel⟩

theorem calm_control :
    AgentInv B.s ∧ StartAgentStep.SnapshotCalm B.s B.s ∧ SnapshotMemberClauses B.s := by
  have h : StartAgentStep.SnapshotCalm B.s B.s :=
    ⟨⟨rfl, rfl, rfl, rfl, fun u hu _ hl _ => ⟨u, hu, rfl, rfl, rfl, rfl, hl⟩⟩,
      fun u hu _ _ hl _ => ⟨u, hu, rfl, rfl, rfl, hl⟩, fun _ _ _ h => h, fun _ _ _ h => h, fun h => h⟩
  exact ⟨input_ok, h, input_ok.1.members⟩

end EntryRetroPlaceBoundary

/-- info: 'Workflow.SiblingGuardPlant.witness' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms SiblingGuardPlant.witness
/-- info: 'Workflow.SiblingGuardPlant.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms SiblingGuardPlant.control
/-- info: 'Workflow.LiveSiblingsDistinct.witness' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms LiveSiblingsDistinct.witness
/-- info: 'Workflow.LiveSiblingsDistinct.missing_member' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms LiveSiblingsDistinct.missing_member
/-- info: 'Workflow.StaleSoleOccupant.witness' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms StaleSoleOccupant.witness
/-- info: 'Workflow.StaleSoleOccupant.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms StaleSoleOccupant.control
/-- info: 'Workflow.DeliveredSiblingAlias.witness' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms DeliveredSiblingAlias.witness
/-- info: 'Workflow.DeliveredSiblingAlias.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms DeliveredSiblingAlias.control
/-- info: 'Workflow.StrongDeliveryRowProbe.witness' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms StrongDeliveryRowProbe.witness
/-- info: 'Workflow.StrongDeliveryRowProbe.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms StrongDeliveryRowProbe.control
/-- info: 'Workflow.DeliveryWaitOwner.witness' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms DeliveryWaitOwner.witness
/-- info: 'Workflow.DeliveryWaitOwner.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms DeliveryWaitOwner.control
/-- info: 'Workflow.MoveEntryWaitRowProbe.witness' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms MoveEntryWaitRowProbe.witness
/-- info: 'Workflow.MoveEntryWaitRowProbe.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms MoveEntryWaitRowProbe.control
/-- info: 'Workflow.MoveEntryWaitRowProbe.solo_witness' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms MoveEntryWaitRowProbe.solo_witness
/-- info: 'Workflow.MoveEntryWaitRowProbe.solo_control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms MoveEntryWaitRowProbe.solo_control
/-- info: 'Workflow.ChildHeldHandoffProbe.witness' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms ChildHeldHandoffProbe.witness
/-- info: 'Workflow.ChildHeldHandoffProbe.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms ChildHeldHandoffProbe.control
/-- info: 'Workflow.MoveEntryStateProbe.witness' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms MoveEntryStateProbe.witness
/-- info: 'Workflow.MoveEntryStateProbe.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms MoveEntryStateProbe.control
/-- info: 'Workflow.MoveEntryStateProbe.unrelated_wait_witness' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms MoveEntryStateProbe.unrelated_wait_witness
/-- info: 'Workflow.MoveEntryStateProbe.unrelated_wait_control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms MoveEntryStateProbe.unrelated_wait_control
/-- info: 'Workflow.HandoffWaitOwnerPhaseProbe.witness' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms HandoffWaitOwnerPhaseProbe.witness
/-- info: 'Workflow.HandoffWaitOwnerPhaseProbe.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms HandoffWaitOwnerPhaseProbe.control
/-- info: 'Workflow.OwnerRetroSettleProbe.witness' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms OwnerRetroSettleProbe.witness
/-- info: 'Workflow.OwnerRetroSettleProbe.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms OwnerRetroSettleProbe.control

/-- info: 'Workflow.EntryLoadFactsProbe.owner_witness' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms EntryLoadFactsProbe.owner_witness
/-- info: 'Workflow.EntryLoadFactsProbe.flag_witness' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms EntryLoadFactsProbe.flag_witness
/-- info: 'Workflow.EntryLoadFactsProbe.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms EntryLoadFactsProbe.control
/-- info: 'Workflow.EntryLoadFactsProbe.retro_owner_witness' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms EntryLoadFactsProbe.retro_owner_witness
/-- info: 'Workflow.EntryLoadFactsProbe.retro_flag_witness' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms EntryLoadFactsProbe.retro_flag_witness
/-- info: 'Workflow.EntryLoadFactsProbe.retro_control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms EntryLoadFactsProbe.retro_control
/-- info: 'Workflow.EntryHoldMask.wait_case' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms EntryHoldMask.wait_case
/-- info: 'Workflow.EntryHoldMask.wait_control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms EntryHoldMask.wait_control
/-- info: 'Workflow.EntryHoldMask.queue_case' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms EntryHoldMask.queue_case
/-- info: 'Workflow.EntryHoldMask.queue_control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms EntryHoldMask.queue_control
/-- info: 'Workflow.EntryRetroPlaceBoundary.relabels_retro' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms EntryRetroPlaceBoundary.relabels_retro
/-- info: 'Workflow.EntryRetroPlaceBoundary.unchanged_line_control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms EntryRetroPlaceBoundary.unchanged_line_control
/-- info: 'Workflow.EntryRetroPlaceBoundary.calm_relabels' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms EntryRetroPlaceBoundary.calm_relabels
/-- info: 'Workflow.EntryRetroPlaceBoundary.calm_control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms EntryRetroPlaceBoundary.calm_control

/-- info: 'Workflow.snapshotWithout_lookup' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms snapshotWithout_lookup
/-- info: 'Workflow.snapshotWithout_valid' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms snapshotWithout_valid
/-- info: 'Workflow.snapshotWithout_revivable' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms snapshotWithout_revivable
/-- info: 'Workflow.StartAgentStep.EntryFrame.rowFrame' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms StartAgentStep.EntryFrame.rowFrame
/-- info: 'Workflow.StartAgentStep.EntryFrame.lookupSelf' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms StartAgentStep.EntryFrame.lookupSelf
/-- info: 'Workflow.StartAgentStep.EntryFrame.retroPlaces' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms StartAgentStep.EntryFrame.retroPlaces
/-- info: 'Workflow.StartAgentStep.entry_member_clauses' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms StartAgentStep.entry_member_clauses
/-- info: 'Workflow.StartAgentStep.inactive_entry_member_clauses' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms StartAgentStep.inactive_entry_member_clauses
/-- info: 'Workflow.StartAgentStep.entered_keeps' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms StartAgentStep.entered_keeps
/-- info: 'Workflow.StartAgentStep.move_entry_keeps' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms StartAgentStep.move_entry_keeps
/-- info: 'Workflow.StartAgentStep.move_entry_retroPlaces_of' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms StartAgentStep.move_entry_retroPlaces_of
/-- info: 'Workflow.StartAgentStep.calm_keeps' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms StartAgentStep.calm_keeps
/-- info: 'Workflow.StartAgentStep.calm_keeps_but' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms StartAgentStep.calm_keeps_but
/-- info: 'Workflow.StartAgentStep.calm_keeps_but'' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms StartAgentStep.calm_keeps_but'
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
