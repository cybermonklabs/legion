import Cores.Workflow.NoObsoleteHoldCompose
import Cores.Workflow.DoneOnlyStep

/-!
# The loader's contract through the copy's functions: the walk

`ContractKept` (`NoObsoleteHoldCompose.lean`) says every event keeps `HoldContract`. This module states the contract
of a stepping (`CK`): `HoldContract` of its state, with two parts read so a function's body keeps them step by step.
A held start's episode is above 0 or the id of an effect the stepping emitted (`episodes`; the event's ids are above 0,
`Progress.IdsPositive`), and a task waiting for its agent has a held start that fits it (`Fits`: its generation, task,
place, and what its step wants, `WantsWait`), which is the stale rule's answer read for that task (`fits_iff`).
Each function of the copy keeps `CK`, under what its callers give it (`CK.f` for each function `f`).
-/

namespace Workflow.NoObsoleteHold

open SettleAttest DoneOnly

set_option linter.unusedSimpArgs false

/-! ## The parts of a task and a held start -/

/-- A task's own parts of the contract, on a plan that attests or not: its state, its wait, the step its join is asked
at, and that it is passed or waits for its attestation only on a plan that attests. -/
def Good (attests : Bool) (t : Task) : Prop :=
  (t.state = TaskRunning ∨ t.state = TaskPassed ∨ t.state = TaskVerifying ∨ t.state = TaskDone ∨
    t.state = TaskHeld) ∧
  (t.state = TaskRunning → t.wait = "" ∨ t.wait = WaitAgent ∨ t.wait = WaitJoin ∨ t.wait = WaitAttestation) ∧
  (t.state = TaskRunning → t.wait = WaitJoin → (stepAt t t.«at»).2 = true) ∧
  ((t.state = TaskPassed ∨ t.state = TaskRunning ∧ t.wait = WaitAttestation) → attests = true) ∧
  (t.state = TaskHeld → t.stopCause = StopOwner ∨ t.stopCause = StopLostRole)

/-- The held start `w` fits the task `t`: of the current generation, at `t`'s place, and wanted by `t`'s step there. -/
def Fits (s : State) (t : Task) (w : AgentWaiter) : Prop :=
  w.generation = s.generation ∧ w.task = t.id ∧ w.place = t.«at» ∧ WantsWait s t w

/-- A held start of the contract: its task named, its claim named, not the merge, at a step that is not the owner's. -/
def Reserves (tasks : List Task) (w : AgentWaiter) : Prop :=
  w.task ≠ "" ∧ w.claim ≠ "" ∧ w.start.phase ≠ Merging ∧ ∀ t ∈ tasks, t.id = w.task → (stepAt t w.place).1.owner = false

/-- A task's line, as the contract bounds it. -/
def Shaped (t : Task) : Prop := 0 < t.line.length ∧ t.line.length < 2 ^ 62 ∧ Rows.ImplementsAtSteps t

/-- `HoldContract` of a stepping's state, its held starts' episodes above 0 or the ids of effects it emitted, and each
task waiting for its agent with a held start that fits it. -/
structure CK (x : Stepping) : Prop where
  ids : (x.s.tasks.map (·.id)).Nodup
  good : ∀ t ∈ x.s.tasks, Good x.s.attests t
  backed : ∀ t ∈ x.s.tasks, t.state = TaskRunning → t.wait = WaitAgent → ∃ w ∈ x.s.agentWaiters, Fits x.s t w
  stands : ∀ t ∈ x.s.tasks, t.state = TaskRunning → t.wait = WaitAttestation →
    (stepAt t t.«at»).2 = true ∧ WorkStandsDoc x.s t
  merge : ∀ u ∈ x.s.tasks, merges u = true → (∀ v ∈ x.s.tasks, merges v = true → v.id = u.id) ∧
    ∀ v ∈ x.s.tasks, u.id ∉ v.needs
  episodes : ∀ w ∈ x.s.agentWaiters, w.episode ≠ 0 ∨ w.episode ∈ x.effects.map (·.id)
  reserves : ∀ w ∈ x.s.agentWaiters, Reserves x.s.tasks w
  apart : ∀ o ∈ x.s.runningAgents, ∀ t ∈ x.s.tasks, t.id = o.task → ¬ (t.state = TaskRunning ∧ t.wait = WaitAgent)
  lines : ∀ t ∈ x.s.tasks, Shaped t
  occupants : x.s.runningAgents.Pairwise (fun a b => a.task < b.task) ∧
    (x.s.runningAgentsKnown = false → x.s.runningAgents = [])
  completed : ∀ r ∈ x.s.rows, (r.commit ≠ "" ∨ r.record ≠ "") → r.completed ≠ 0
  sorted : x.s.rows.Pairwise (fun a b =>
    ((compare a.task b.task).then ((compare a.place b.place).then (compare a.role b.role))) = .lt)

/-! ## The task of an id, with distinct ids -/

theorem find_id {l : List Task} (hN : (l.map (·.id)).Nodup) {t : Task} (ht : t ∈ l) :
    l.find? (·.id == t.id) = some t := by
  induction l with
  | nil => cases ht
  | cons a l ih =>
    simp only [List.map_cons, List.nodup_cons, List.mem_map] at hN
    rw [List.find?_cons]
    rcases List.mem_cons.mp ht with rfl | ht'
    · simp
    · have hne : (a.id == t.id) = false := by
        rw [beq_eq_false_iff_ne]
        intro h
        exact hN.1 ⟨t, ht', h.symm⟩
      rw [hne]
      exact ih hN.2 ht'

theorem taskWithId_of {s : State} (hN : (s.tasks.map (·.id)).Nodup) {t : Task} (ht : t ∈ s.tasks) :
    taskWithId s t.id = some t :=
  find_id hN ht

theorem eq_of_id {l : List Task} (hN : (l.map (·.id)).Nodup) {t u : Task} (ht : t ∈ l) (hu : u ∈ l)
    (h : t.id = u.id) : t = u := by
  have h1 := find_id hN ht
  have h2 := find_id hN hu
  rw [h] at h1
  rw [h1] at h2
  exact Option.some.inj h2

theorem claimOf_congr {s s' : State} {t t' : Task} {p : Int64} (ha : s.ownArchitect = s'.ownArchitect)
    (hl : t.line = t'.line) (ho : t.ownersRetro = t'.ownersRetro) : claimOf s t p = claimOf s' t' p := by
  unfold claimOf stepAt
  rw [ha, hl, ho]

theorem stepAt_congr {t t' : Task} (hl : t.line = t'.line) (p : Int64) : stepAt t p = stepAt t' p := by
  unfold stepAt; rw [hl]

theorem wantsWait_congr {s s' : State} {t t' : Task} {w : AgentWaiter} (ha : s.ownArchitect = s'.ownArchitect)
    (hl : t.line = t'.line) (ho : t.ownersRetro = t'.ownersRetro) (h : WantsWait s t w) : WantsWait s' t' w := by
  unfold WantsWait at h ⊢
  rw [← stepAt_congr hl, ← claimOf_congr ha hl ho]
  exact h

theorem Fits.congr {s s' : State} {t t' : Task} {w : AgentWaiter} (hg : s.generation = s'.generation)
    (ha : s.ownArchitect = s'.ownArchitect) (hi : t.id = t'.id) (hat : t.«at» = t'.«at») (hl : t.line = t'.line)
    (ho : t.ownersRetro = t'.ownersRetro) (h : Fits s t w) : Fits s' t' w :=
  ⟨h.1.trans hg, h.2.1.trans hi, h.2.2.1.trans hat, wantsWait_congr ha hl ho h.2.2.2⟩

/-- The stale rule, read for the task of the held start's id: a held start of a running task waiting for its agent
at its place is not stale exactly where it fits the task. -/
theorem stale_of_fits {s : State} (hN : (s.tasks.map (·.id)).Nodup) {t : Task} (ht : t ∈ s.tasks)
    (hr : t.state = TaskRunning) (hw : t.wait = WaitAgent) {w : AgentWaiter} (hf : Fits s t w) : staleWait s w = "" := by
  obtain ⟨hg, hid, hp, hW⟩ := hf
  unfold staleWait
  rw [ite_eq_right (by rw [hg]; exact fun h => h rfl), hid, taskWithId_of hN ht]
  dsimp only
  rw [ite_eq_right (by unfold KeepsWaitAt; exact fun h => h ⟨hw, hp.symm, hr⟩), ite_eq_right (fun h => h hW)]

theorem fits_of_stale {s : State} (hN : (s.tasks.map (·.id)).Nodup) {t : Task} (ht : t ∈ s.tasks) {w : AgentWaiter}
    (hid : w.task = t.id) (hp : w.place = t.«at») (hg : w.generation = s.generation) (h : staleWait s w = "") :
    Fits s t w := by
  refine ⟨hg, hid, hp, ?_⟩
  unfold staleWait at h
  rw [ite_eq_right (by rw [hg]; exact fun h => h rfl), hid, taskWithId_of hN ht] at h
  dsimp only at h
  split at h
  · exact absurd h (by decide)
  · split at h
    · exact absurd h (by decide)
    · rename_i h2
      exact Classical.not_not.mp h2

/-! ## The contract and `CK` -/

theorem getD_mem {l : List AgentWaiter} {j : Nat} (h : j < l.length) : l.getD j default ∈ l := by
  rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem h, Option.getD_some]
  exact List.getElem_mem h

/-- A state that meets the contract is a stepping's state that meets `CK`, whatever it emitted. -/
theorem CK.of_contract {s : State} (h : HoldContract s) (E : List Effect) (t : Core.Time) :
    CK { s, effects := E, «at» := t } where
  ids := h.ids
  good := fun u hu => ⟨h.states u hu, h.waits u hu, h.joins u hu, h.attesting u hu, h.stopped u hu⟩
  backed := fun u hu hr hw => by
    obtain ⟨j, hj, hj', hid, hp, -, hg, hst⟩ := h.backed u hu hr hw
    exact ⟨_, getD_mem hj, fits_of_stale h.ids hu hid hp hg hst⟩
  stands := h.stands
  merge := h.merge
  episodes := fun w hw => Or.inl (h.episodes w hw)
  reserves := h.reserves
  apart := h.apart
  lines := h.lines
  occupants := h.occupants
  completed := h.completed
  sorted := h.sorted

theorem ne_zero_of_pos {i : Core.EffectID} (h : 0 < i) : i ≠ 0 := by
  intro he; rw [he] at h; exact absurd h (by decide)

/-- A stepping that meets `CK`, whose effects all have ids above 0, has a state that meets the contract. -/
theorem CK.contract {x : Stepping} (h : CK x) (hpos : ∀ f ∈ x.effects, 0 < f.id) : HoldContract x.s where
  ids := h.ids
  states := fun u hu => (h.good u hu).1
  waits := fun u hu => (h.good u hu).2.1
  backed := fun u hu hr hw => by
    obtain ⟨w, hw', hf⟩ := h.backed u hu hr hw
    obtain ⟨j, hj, rfl⟩ := List.getElem_of_mem hw'
    have hgd : x.s.agentWaiters.getD j default = x.s.agentWaiters[j] := by
      rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hj, Option.getD_some]
    have hep : x.s.agentWaiters[j].episode ≠ 0 := by
      rcases h.episodes _ hw' with he | he
      · exact he
      · obtain ⟨f, hf', hfe⟩ := List.mem_map.mp he
        rw [← hfe]; exact ne_zero_of_pos (hpos f hf')
    refine ⟨j, hj, hj, ?_⟩
    rw [hgd]
    exact ⟨hf.2.1, hf.2.2.1, hep, hf.1, stale_of_fits h.ids hu hr hw hf⟩
  joins := fun u hu => (h.good u hu).2.2.1
  stands := h.stands
  attesting := fun u hu => (h.good u hu).2.2.2.1
  stopped := fun u hu => (h.good u hu).2.2.2.2
  merge := h.merge
  episodes := fun w hw => by
    rcases h.episodes w hw with he | he
    · exact he
    · obtain ⟨f, hf', hfe⟩ := List.mem_map.mp he
      rw [← hfe]; exact ne_zero_of_pos (hpos f hf')
  reserves := h.reserves
  apart := h.apart
  lines := h.lines
  occupants := h.occupants
  completed := h.completed
  sorted := h.sorted
  waitsAtSteps := fun u hu hr hw => by
    obtain ⟨w, -, hf⟩ := h.backed u hu hr hw
    obtain ⟨-, -, hp, hW, -⟩ := hf
    rw [← hp]
    exact hW

/-! ## Lists of tasks written in place -/

theorem mem_set_cases {α : Type} {l : List α} {i : Nat} {T u : α} (hu : u ∈ l.set i T) :
    u ∈ l ∨ (i < l.length ∧ u = T) := by
  by_cases hi : i < l.length
  · rcases List.mem_or_eq_of_mem_set hu with h | h
    · exact Or.inl h
    · exact Or.inr ⟨hi, h⟩
  · rw [List.set_eq_of_length_le (by omega)] at hu
    exact Or.inl hu

theorem getD_mem_task {l : List Task} {i : Nat} (h : i < l.length) : l.getD i default ∈ l := by
  rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem h, Option.getD_some]
  exact List.getElem_mem h

/-- Each task of a list written in place, at a task of its shape, has a task of its shape in the list it was written
from. -/
theorem twin_set {l : List Task} {i : Nat} {T : Task} (hT : i < l.length → shape T = shape (l.getD i default)) :
    ∀ u ∈ l.set i T, ∃ u0 ∈ l, shape u0 = shape u := by
  intro u hu
  rcases mem_set_cases hu with h | ⟨hi, rfl⟩
  · exact ⟨u, h, rfl⟩
  · exact ⟨_, getD_mem_task hi, (hT hi).symm⟩

theorem ids_set {l : List Task} {i : Nat} {T : Task} (hT : i < l.length → T.id = (l.getD i default).id) :
    (l.set i T).map (·.id) = l.map (·.id) := by
  by_cases hi : i < l.length
  · exact SettleFrame.map_id_set (hT hi).symm
  · rw [List.set_eq_of_length_le (by omega)]

theorem workStands_congr {s s' : State} (hr : s'.rows = s.rows) {t : Task} (h : WorkStandsDoc s t) :
    WorkStandsDoc s' t := by
  unfold WorkStandsDoc stepRow at *
  rw [hr]
  exact h

theorem Shaped.congr {t u : Task} (hl : t.line = u.line) (h : Shaped t) : Shaped u := by
  unfold Shaped Rows.ImplementsAtSteps at *
  rw [← hl]
  exact h

theorem merge_twin {L l : List Task} (h : ∀ u ∈ L, merges u = true → (∀ v ∈ L, merges v = true → v.id = u.id) ∧
    ∀ v ∈ L, u.id ∉ v.needs) (ht : ∀ u ∈ l, ∃ u0 ∈ L, shape u0 = shape u) :
    ∀ u ∈ l, merges u = true → (∀ v ∈ l, merges v = true → v.id = u.id) ∧ ∀ v ∈ l, u.id ∉ v.needs := by
  intro u hu hm
  obtain ⟨u0, hu0, hs⟩ := ht u hu
  have hm0 : merges u0 = true := (merges_shape hs).trans hm
  refine ⟨fun v hv hmv => ?_, fun v hv => ?_⟩
  · obtain ⟨v0, hv0, hvs⟩ := ht v hv
    rw [← (shape_eq hs).1, ← (shape_eq hvs).1]
    exact (h u0 hu0 hm0).1 v0 hv0 ((merges_shape hvs).trans hmv)
  · obtain ⟨v0, hv0, hvs⟩ := ht v hv
    rw [← (shape_eq hs).1, ← (shape_eq hvs).2.1]
    exact (h u0 hu0 hm0).2 v0 hv0

theorem reserves_twin {L l : List Task} {w : AgentWaiter} (h : Reserves L w) (ht : ∀ u ∈ l, ∃ u0 ∈ L, shape u0 = shape u) :
    Reserves l w := by
  refine ⟨h.1, h.2.1, h.2.2.1, fun u hu hid => ?_⟩
  obtain ⟨u0, hu0, hs⟩ := ht u hu
  rw [← stepAt_congr (shape_eq hs).2.2]
  exact h.2.2.2 u0 hu0 ((shape_eq hs).1.trans hid)

/-! ## Record updates that keep `CK` -/

/-- A record update that keeps every field the contract reads, and adds effects. -/
theorem CK.frame {x : Stepping} {S : State} {E : List Effect} {at' : Core.Time} (h : CK x)
    (ht : S.tasks = x.s.tasks) (hw : S.agentWaiters = x.s.agentWaiters) (hr : S.rows = x.s.rows)
    (hra : S.runningAgents = x.s.runningAgents) (hk : S.runningAgentsKnown = x.s.runningAgentsKnown)
    (hg : S.generation = x.s.generation) (ha : S.ownArchitect = x.s.ownArchitect) (hat : S.attests = x.s.attests)
    (he : ∀ f ∈ x.effects, f ∈ E) : CK { s := S, effects := E, «at» := at' } := by
  obtain ⟨h1, h2, h3, h4, h5, h6, h7, h8, h9, h10, h11, h12⟩ := h
  refine ⟨?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_⟩ <;> dsimp only <;> (try rw [ht]) <;> (try rw [hw])
  · exact h1
  · rw [hat]; exact h2
  · intro t ht' hr' hw'
    obtain ⟨w, hw'', hf⟩ := h3 t ht' hr' hw'
    exact ⟨w, hw'', Fits.congr hg.symm ha.symm rfl rfl rfl rfl hf⟩
  · intro t ht' hr' hw'
    obtain ⟨a, b⟩ := h4 t ht' hr' hw'
    exact ⟨a, workStands_congr hr b⟩
  · exact h5
  · intro w hw'
    rcases h6 w hw' with e | e
    · exact Or.inl e
    · obtain ⟨f, hf, hfe⟩ := List.mem_map.mp e
      exact Or.inr (List.mem_map.mpr ⟨f, he f hf, hfe⟩)
  · exact h7
  · rw [hra]; exact h8
  · exact h9
  · rw [hra, hk]; exact h10
  · rw [hr]; exact h11
  · rw [hr]; exact h12

theorem CK.same {x : Stepping} {S : State} {at' : Core.Time} (h : CK x)
    (ht : S.tasks = x.s.tasks) (hw : S.agentWaiters = x.s.agentWaiters) (hr : S.rows = x.s.rows)
    (hra : S.runningAgents = x.s.runningAgents) (hk : S.runningAgentsKnown = x.s.runningAgentsKnown)
    (hg : S.generation = x.s.generation) (ha : S.ownArchitect = x.s.ownArchitect) (hat : S.attests = x.s.attests) :
    CK { s := S, effects := x.effects, «at» := at' } :=
  CK.frame h ht hw hr hra hk hg ha hat fun _ hf => hf

theorem CK.emit {x : Stepping} {f : Effect} (h : CK x) : CK (Workflow.emit x f).2 :=
  CK.frame h rfl rfl rfl rfl rfl rfl rfl rfl fun _ hf => List.mem_append_left _ hf

theorem CK.oweFailedFrom {x : Stepping} {«from» : Nat} {id : String} {why : FailedInput} (h : CK x) :
    CK { x with effects := Workflow.oweFailedFrom x.effects «from» id why } := by
  have hm := oweFailedFrom_strip x.effects «from» id why
  have hi : (Workflow.oweFailedFrom x.effects «from» id why).map (·.id) = x.effects.map (·.id) := by
    have := congrArg (List.map (·.id)) hm
    simpa [List.map_map, Function.comp_def, strip] using this
  obtain ⟨h1, h2, h3, h4, h5, h6, h7, h8, h9, h10, h11, h12⟩ := h
  refine ⟨h1, h2, h3, h4, h5, ?_, h7, h8, h9, h10, h11, h12⟩
  dsimp only
  rw [hi]
  exact h6

/-- What a task written at index `i` must be for the write to keep `CK`: of the shape of the task there, its own parts
kept, and, waiting for its agent, a held start that fits it and no occupant; waiting for its attestation, at a step of
its line whose work stands. -/
def TaskW (x : Stepping) (i : Nat) (T : Task) : Prop :=
  shape T = shape (x.s.tasks.getD i default) ∧ Good x.s.attests T ∧
  (T.state = TaskRunning → T.wait = WaitAgent →
    (∃ w ∈ x.s.agentWaiters, Fits x.s T w) ∧ ∀ o ∈ x.s.runningAgents, o.task ≠ T.id) ∧
  (T.state = TaskRunning → T.wait = WaitAttestation → (stepAt T T.«at»).2 = true ∧ WorkStandsDoc x.s T)

theorem CK.put {x : Stepping} {S : State} {at' : Core.Time} {i : Nat} {T : Task} (h : CK x)
    (ht : S.tasks = putTask x.s.tasks i T) (hw : S.agentWaiters = x.s.agentWaiters) (hr : S.rows = x.s.rows)
    (hra : S.runningAgents = x.s.runningAgents) (hk : S.runningAgentsKnown = x.s.runningAgentsKnown)
    (hg : S.generation = x.s.generation) (ha : S.ownArchitect = x.s.ownArchitect) (hat : S.attests = x.s.attests)
    (hT' : CK x → i < x.s.tasks.length → TaskW x i T) : CK { s := S, effects := x.effects, «at» := at' } := by
  have hT := hT' h
  have htw := twin_set (l := x.s.tasks) (i := i) (T := T) fun hi => (hT hi).1
  obtain ⟨h1, h2, h3, h4, h5, h6, h7, h8, h9, h10, h11, h12⟩ := h
  refine ⟨?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_⟩ <;> dsimp only <;> (try rw [ht]) <;> (try rw [hw])
  · rw [putTask, ids_set fun hi => (shape_eq (hT hi).1).1]; exact h1
  · rw [hat]
    intro u hu
    rcases mem_set_cases hu with hu | ⟨hi, rfl⟩
    · exact h2 u hu
    · exact (hT hi).2.1
  · intro u hu hr' hw'
    rcases mem_set_cases hu with hu | ⟨hi, rfl⟩
    · obtain ⟨w, hw'', hf⟩ := h3 u hu hr' hw'
      exact ⟨w, hw'', Fits.congr hg.symm ha.symm rfl rfl rfl rfl hf⟩
    · obtain ⟨w, hw'', hf⟩ := ((hT hi).2.2.1 hr' hw').1
      exact ⟨w, hw'', Fits.congr hg.symm ha.symm rfl rfl rfl rfl hf⟩
  · intro u hu hr' hw'
    rcases mem_set_cases hu with hu | ⟨hi, rfl⟩
    · obtain ⟨a, b⟩ := h4 u hu hr' hw'
      exact ⟨a, workStands_congr hr b⟩
    · obtain ⟨a, b⟩ := (hT hi).2.2.2 hr' hw'
      exact ⟨a, workStands_congr hr b⟩
  · exact merge_twin h5 htw
  · exact h6
  · exact fun w hw' => reserves_twin (h7 w hw') htw
  · rw [hra]
    intro o ho u hu hid
    rcases mem_set_cases hu with hu | ⟨hi, rfl⟩
    · exact h8 o ho u hu hid
    · intro hrw
      exact ((hT hi).2.2.1 hrw.1 hrw.2).2 o ho hid.symm
  · intro u hu
    obtain ⟨u0, hu0, hs⟩ := htw u hu
    exact (h9 u0 hu0).congr (shape_eq hs).2.2
  · rw [hra, hk]; exact h10
  · rw [hr]; exact h11
  · rw [hr]; exact h12

/-! ### Tasks the copy writes -/

theorem good_waits {attests : Bool} {t : Task} (h : Good attests t) : t.state = TaskRunning →
    t.wait = "" ∨ t.wait = WaitAgent ∨ t.wait = WaitJoin ∨ t.wait = WaitAttestation := h.2.1

/-- A task written with the fields the contract reads as they were. -/
theorem TaskW.same {x : Stepping} (h : CK x) {i : Nat} {T : Task} (hi : i < x.s.tasks.length)
    (h1 : T.id = (x.s.tasks.getD i default).id) (h2 : T.needs = (x.s.tasks.getD i default).needs)
    (h3 : T.line = (x.s.tasks.getD i default).line) (h4 : T.«at» = (x.s.tasks.getD i default).«at»)
    (h5 : T.state = (x.s.tasks.getD i default).state) (h6 : T.wait = (x.s.tasks.getD i default).wait)
    (h7 : T.ownersRetro = (x.s.tasks.getD i default).ownersRetro)
    (h8 : T.stopCause = (x.s.tasks.getD i default).stopCause) : TaskW x i T := by
  have hm := getD_mem_task hi
  unfold TaskW
  generalize x.s.tasks.getD i default = U at hm h1 h2 h3 h4 h5 h6 h7 h8 ⊢
  have hst : stepAt T T.«at» = stepAt U U.«at» := by rw [h4]; exact stepAt_congr h3 _
  refine ⟨by unfold shape; rw [h1, h2, h3], ?_, ?_, ?_⟩
  · obtain ⟨g1, g2, g3, g4, g5⟩ := h.good U hm
    refine ⟨h5 ▸ g1, fun hr => h6 ▸ g2 (h5 ▸ hr), fun hr hw => hst ▸ g3 (h5 ▸ hr) (h6 ▸ hw), fun hp => g4 ?_,
      fun hh => h8 ▸ g5 (h5 ▸ hh)⟩
    rw [← h5, ← h6]; exact hp
  · intro hr hw
    obtain ⟨w, hw', hf⟩ := h.backed U hm (h5 ▸ hr) (h6 ▸ hw)
    refine ⟨⟨w, hw', Fits.congr rfl rfl h1.symm h4.symm h3.symm h7.symm hf⟩, fun o ho hid => ?_⟩
    exact h.apart o ho U hm (h1 ▸ hid.symm) ⟨h5 ▸ hr, h6 ▸ hw⟩
  · intro hr hw
    obtain ⟨a, b⟩ := h.stands U hm (h5 ▸ hr) (h6 ▸ hw)
    refine ⟨hst ▸ a, ?_⟩
    unfold WorkStandsDoc stepRow at b ⊢
    rw [hst, h1, h4]
    exact b

/-- A task written waiting for nothing, in the state it had, with the cause it had, or running. -/
theorem TaskW.idle {x : Stepping} (h : CK x) {i : Nat} {T : Task} (hi : i < x.s.tasks.length)
    (hsh : shape T = shape (x.s.tasks.getD i default)) (hw : T.wait = "")
    (hs : T.state = (x.s.tasks.getD i default).state ∧
        T.stopCause = (x.s.tasks.getD i default).stopCause ∨ T.state = TaskRunning) : TaskW x i T := by
  have hm := getD_mem_task hi
  obtain ⟨g1, -, -, g4, g5⟩ := h.good _ hm
  refine ⟨hsh, ⟨?_, fun _ => Or.inl hw, fun _ hj => absurd (hw.symm.trans hj) (by decide), fun hp => ?_, ?_⟩,
    fun _ hj => absurd (hw.symm.trans hj) (by decide), fun _ hj => absurd (hw.symm.trans hj) (by decide)⟩
  · rcases hs with ⟨hs, -⟩ | hs
    · rw [hs]; exact g1
    · exact Or.inl hs
  · rcases hp with hp | ⟨-, hp⟩
    · rcases hs with ⟨hs, -⟩ | hs
      · exact g4 (Or.inl (hs ▸ hp))
      · rw [hs] at hp; exact absurd hp (by decide)
    · exact absurd (hw.symm.trans hp) (by decide)
  · intro hh
    rcases hs with ⟨hs, hc⟩ | hs
    · rw [hc]; exact g5 (hs ▸ hh)
    · rw [hs] at hh; exact absurd hh (by decide)

/-- A task written done or verifying. -/
theorem TaskW.finished {x : Stepping} {i : Nat} {T : Task} (hsh : shape T = shape (x.s.tasks.getD i default))
    (hs : T.state = TaskDone ∨ T.state = TaskVerifying) : TaskW x i T := by
  have hr : T.state ≠ TaskRunning := by rcases hs with hs | hs <;> rw [hs] <;> decide
  refine ⟨hsh, ⟨?_, fun h => absurd h hr, fun h => absurd h hr, fun hp => ?_, fun hh => ?_⟩,
    fun h => absurd h hr, fun h => absurd h hr⟩
  · rcases hs with hs | hs
    · exact Or.inr (Or.inr (Or.inr (Or.inl hs)))
    · exact Or.inr (Or.inr (Or.inl hs))
  · rcases hp with hp | ⟨hp, -⟩
    · rcases hs with hs | hs <;> rw [hs] at hp <;> exact absurd hp (by decide)
    · exact absurd hp hr
  · rcases hs with hs | hs <;> rw [hs] at hh <;> exact absurd hh (by decide)

/-- A task written passed on a plan that attests, waiting for nothing. -/
theorem TaskW.passed {x : Stepping} {i : Nat} {T : Task} (hsh : shape T = shape (x.s.tasks.getD i default))
    (hs : T.state = TaskPassed) (ha : x.s.attests = true) : TaskW x i T := by
  have hr : T.state ≠ TaskRunning := by rw [hs]; decide
  exact ⟨hsh, ⟨Or.inr (Or.inl hs), fun h => absurd h hr, fun h => absurd h hr, fun _ => ha,
      fun hh => absurd (hs.symm.trans hh) (by decide)⟩,
    fun h => absurd h hr, fun h => absurd h hr⟩

/-- A task written in the state `doneState` gives it. -/
theorem TaskW.doneState {x : Stepping} {i : Nat} {T : Task} {s' : State} {u : Task}
    (hsh : shape T = shape (x.s.tasks.getD i default)) (hs : T.state = doneState s' u) (ha : s'.attests = x.s.attests) :
    TaskW x i T := by
  unfold Workflow.doneState at hs
  split at hs
  · rename_i hc
    simp only [Bool.and_eq_true] at hc
    exact TaskW.passed hsh hs (ha ▸ hc.1)
  · exact TaskW.finished hsh (Or.inl hs)

/-! ### Rows -/

theorem rowOf_find (id : String) (p : Int64) (r : String) : ∀ rows : List Row,
    rowOf rows id p r = match rows.find? (fun x => x.task == id && x.place == p && x.role == r) with
      | some x => (x, true)
      | none => (default, false)
  | [] => rfl
  | x :: rows => by
    rw [rowOf_cons, List.find?_cons]
    split
    · rename_i hx; simp [hx]
    · rename_i hx
      simp only [Bool.not_eq_true] at hx
      simp only [hx]
      exact rowOf_find id p r rows

theorem find?_set_same {α : Type} (P : α → Bool) {v : α} : ∀ (l : List α) (i : Nat),
    (∀ h : i < l.length, P l[i] = P v) → (l.set i v).find? P = l.find? P ∨ (l.set i v).find? P = some v
  | [], _, _ => Or.inl rfl
  | a :: l, 0, h => by
    have ha : P a = P v := h (by simp)
    simp only [List.set_cons_zero, List.find?_cons, ha]
    split
    · exact Or.inr rfl
    · exact Or.inl rfl
  | a :: l, i + 1, h => by
    simp only [List.set_cons_succ, List.find?_cons]
    split
    · exact Or.inl rfl
    · exact find?_set_same P l i fun hi => h (by simp; omega)

theorem find?_insert {α : Type} (P : α → Bool) (v : α) (l : List α) (i : Nat) :
    (l.take i ++ v :: l.drop i).find? P = l.find? P ∨ (l.take i ++ v :: l.drop i).find? P = some v := by
  have hl : l.find? P = (l.take i ++ l.drop i).find? P := by rw [List.take_append_drop]
  rw [hl, List.find?_append, List.find?_append, List.find?_cons]
  cases (l.take i).find? P with
  | some y => exact Or.inl rfl
  | none =>
    simp only [Option.none_or]
    cases P v
    · exact Or.inl rfl
    · exact Or.inr rfl

/-- A row written at the key of every task's step either leaves that step's row as it was, or is that row. -/
theorem rowAt_putRow (rows : List Row) (R : Row) (id : String) (p : Int64) (r : String) :
    rowAt (putRow rows R) id p r = rowAt rows id p r ∨ rowAt (putRow rows R) id p r = R := by
  have key : (putRow rows R).find? (fun x => x.task == id && x.place == p && x.role == r) =
      rows.find? (fun x => x.task == id && x.place == p && x.role == r) ∨
      (putRow rows R).find? (fun x => x.task == id && x.place == p && x.role == r) = some R := by
    unfold putRow put
    have hf := @binarySearchFunc_found _ _ _ rows R
      (fun x y => (compare x.task y.task).then <| (compare x.place y.place).then (compare x.role y.role))
    generalize binarySearchFunc rows R
      (fun x y => (compare x.task y.task).then <| (compare x.place y.place).then (compare x.role y.role)) = q at hf
    obtain ⟨i, found⟩ := q
    cases found
    · exact find?_insert _ _ _ _
    · obtain ⟨hi, hc⟩ := hf rfl
      simp only [↓reduceIte]
      refine find?_set_same _ rows i fun hi' => ?_
      have hk := rowOrder_eq hc
      simp only [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hi', Option.getD_some] at hk
      rw [hk.1, hk.2.1, hk.2.2]
  unfold rowAt
  rw [rowOf_find, rowOf_find]
  rcases key with h | h
  · rw [h]; exact Or.inl rfl
  · rw [h]
    dsimp only
    exact Or.inr rfl

/-- The order of the rows: task, then place, then role (`putRow`). -/
abbrev rowCmp (a b : Row) : Ordering :=
  (compare a.task b.task).then ((compare a.place b.place).then (compare a.role b.role))

instance : Std.TransCmp rowCmp :=
  inferInstanceAs (Std.TransCmp (compareLex (compareOn fun r : Row => r.task)
    (compareLex (compareOn fun r : Row => r.place) (compareOn fun r : Row => r.role))))

theorem rowCmp_congr {a b : Row} (h : rowCmp a b = .eq) (c : Row) : rowCmp c a = rowCmp c b ∧ rowCmp a c = rowCmp b c := by
  obtain ⟨h1, h2, h3⟩ := rowOrder_eq h
  unfold rowCmp
  rw [h1, h2, h3]
  exact ⟨rfl, rfl⟩

/-- `putRow` keeps the rows in their order. -/
theorem putRow_sorted {rows : List Row} (hl : rows.Pairwise (fun a b => rowCmp a b = .lt)) (R : Row) :
    (putRow rows R).Pairwise (fun a b => rowCmp a b = .lt) := by
  show (Workflow.put rows R rowCmp).Pairwise _
  refine put_pairwise (R := fun a b => rowCmp a b = .lt) (cmp := rowCmp) (fun _ _ => Iff.rfl)
    (fun _ _ _ h1 h2 => Std.TransCmp.lt_trans h1 h2) (fun a b hlt hne => ?_) (fun a b h c => ?_) hl R
  · have hg : rowCmp a b = .gt := by
      revert hlt hne
      cases rowCmp a b <;> simp
    exact Std.OrientedCmp.gt_iff_lt.mp hg
  · obtain ⟨e1, e2⟩ := rowCmp_congr h c
    exact ⟨fun hc => e1 ▸ hc, fun hc => e2 ▸ hc⟩

/-- In rows in their order, the row of a key is the one row with that key. -/
theorem rowAt_sorted {rows : List Row} (hl : rows.Pairwise (fun a b => rowCmp a b = .lt)) {R : Row} (hR : R ∈ rows) :
    rowAt rows R.task R.place R.role = R := by
  have key : rows.find? (fun x => x.task == R.task && x.place == R.place && x.role == R.role) = some R := by
    induction rows with
    | nil => cases hR
    | cons a l ih =>
      rw [List.find?_cons]
      rw [List.pairwise_cons] at hl
      by_cases ha : (a.task == R.task && a.place == R.place && a.role == R.role) = true
      · rw [ha]
        rcases List.mem_cons.mp hR with rfl | hR'
        · rfl
        · exfalso
          simp only [Bool.and_eq_true, beq_iff_eq] at ha
          have hlt := hl.1 R hR'
          unfold rowCmp at hlt
          rw [ha.1.1, ha.1.2, ha.2] at hlt
          simp [Std.ReflCmp.compare_self] at hlt
      · rw [Bool.not_eq_true] at ha
        rw [ha]
        rcases List.mem_cons.mp hR with rfl | hR'
        · simp at ha
        · exact ih hl.2 hR'
  unfold rowAt
  rw [rowOf_find, key]
  rfl

/-- A row with a commit or record has a completion time. -/
def RowC (R : Row) : Prop := (R.commit ≠ "" ∨ R.record ≠ "") → R.completed ≠ 0

/-- What a row written must be for the write to keep `CK`: with a completion time where it names a commit or record,
and completed, or of a task that waits for no attestation. -/
def RowW (x : Stepping) (R : Row) : Prop :=
  RowC R ∧ (R.completed ≠ 0 ∨ ∀ t ∈ x.s.tasks, t.id = R.task → ¬ (t.state = TaskRunning ∧ t.wait = WaitAttestation))

theorem CK.row {x : Stepping} {S : State} {at' : Core.Time} {R : Row} (h : CK x)
    (ht : S.tasks = x.s.tasks) (hw : S.agentWaiters = x.s.agentWaiters) (hr : S.rows = putRow x.s.rows R)
    (hra : S.runningAgents = x.s.runningAgents) (hk : S.runningAgentsKnown = x.s.runningAgentsKnown)
    (hg : S.generation = x.s.generation) (ha : S.ownArchitect = x.s.ownArchitect) (hat : S.attests = x.s.attests)
    (hR' : CK x → RowW x R) : CK { s := S, effects := x.effects, «at» := at' } := by
  have hR := hR' h
  have base : CK { s := { S with rows := x.s.rows }, effects := x.effects, «at» := at' } :=
    CK.same h ht hw rfl hra hk hg ha hat
  obtain ⟨h1, h2, h3, h4, h5, h6, h7, h8, h9, h10, h11, h12⟩ := base
  refine ⟨h1, h2, h3, ?_, h5, h6, h7, h8, h9, h10, ?_, ?_⟩
  · dsimp only at h4 ⊢
    intro t hm hr' hw'
    obtain ⟨a, b⟩ := h4 t hm hr' hw'
    refine ⟨a, ?_⟩
    unfold WorkStandsDoc stepRow at b ⊢
    rw [hr]
    rcases hR.2 with hc | hno
    · rcases rowAt_putRow x.s.rows R t.id t.«at» (stepAt t t.«at»).1.role with e | e
      · rw [e]; exact b
      · rw [e]; exact Or.inl hc
    · have hne : R.task ≠ t.id := fun he => hno t (ht ▸ hm) he.symm ⟨hr', hw'⟩
      unfold rowAt
      rw [rowOf_putRow_ne hne]
      exact b
  · dsimp only at h11 ⊢
    rw [hr]
    intro q hq
    rcases mem_put_cases hq with rfl | hq
    · exact hR.1
    · exact h11 q hq
  · dsimp only at h12 ⊢
    rw [hr]
    exact putRow_sorted h12 R


/-! ## The axioms check -/

/--
info: 'Workflow.NoObsoleteHold.find_id' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms find_id
/--
info: 'Workflow.NoObsoleteHold.taskWithId_of' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms taskWithId_of
/--
info: 'Workflow.NoObsoleteHold.eq_of_id' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms eq_of_id
/--
info: 'Workflow.NoObsoleteHold.claimOf_congr' depends on axioms: [propext]
-/
#guard_msgs in #print axioms claimOf_congr
/--
info: 'Workflow.NoObsoleteHold.stepAt_congr' depends on axioms: [propext]
-/
#guard_msgs in #print axioms stepAt_congr
/--
info: 'Workflow.NoObsoleteHold.wantsWait_congr' depends on axioms: [propext]
-/
#guard_msgs in #print axioms wantsWait_congr
/--
info: 'Workflow.NoObsoleteHold.Fits.congr' depends on axioms: [propext]
-/
#guard_msgs in #print axioms Fits.congr
/--
info: 'Workflow.NoObsoleteHold.stale_of_fits' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms stale_of_fits
/--
info: 'Workflow.NoObsoleteHold.fits_of_stale' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms fits_of_stale
/--
info: 'Workflow.NoObsoleteHold.getD_mem' depends on axioms: [propext]
-/
#guard_msgs in #print axioms getD_mem
/--
info: 'Workflow.NoObsoleteHold.CK.of_contract' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms CK.of_contract
/--
info: 'Workflow.NoObsoleteHold.ne_zero_of_pos' does not depend on any axioms
-/
#guard_msgs in #print axioms ne_zero_of_pos
/--
info: 'Workflow.NoObsoleteHold.CK.contract' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms CK.contract
/--
info: 'Workflow.NoObsoleteHold.mem_set_cases' depends on axioms: [propext, Quot.sound]
-/
#guard_msgs in #print axioms mem_set_cases
/--
info: 'Workflow.NoObsoleteHold.getD_mem_task' depends on axioms: [propext]
-/
#guard_msgs in #print axioms getD_mem_task
/--
info: 'Workflow.NoObsoleteHold.twin_set' depends on axioms: [propext, Quot.sound]
-/
#guard_msgs in #print axioms twin_set
/--
info: 'Workflow.NoObsoleteHold.ids_set' depends on axioms: [propext, Quot.sound]
-/
#guard_msgs in #print axioms ids_set
/--
info: 'Workflow.NoObsoleteHold.workStands_congr' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms workStands_congr
/--
info: 'Workflow.NoObsoleteHold.Shaped.congr' does not depend on any axioms
-/
#guard_msgs in #print axioms Shaped.congr
/--
info: 'Workflow.NoObsoleteHold.merge_twin' depends on axioms: [propext]
-/
#guard_msgs in #print axioms merge_twin
/--
info: 'Workflow.NoObsoleteHold.reserves_twin' depends on axioms: [propext]
-/
#guard_msgs in #print axioms reserves_twin
/--
info: 'Workflow.NoObsoleteHold.CK.frame' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms CK.frame
/--
info: 'Workflow.NoObsoleteHold.CK.same' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms CK.same
/--
info: 'Workflow.NoObsoleteHold.CK.emit' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms CK.emit
/--
info: 'Workflow.NoObsoleteHold.CK.oweFailedFrom' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms CK.oweFailedFrom
/--
info: 'Workflow.NoObsoleteHold.CK.put' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms CK.put
/--
info: 'Workflow.NoObsoleteHold.good_waits' depends on axioms: [propext]
-/
#guard_msgs in #print axioms good_waits
/--
info: 'Workflow.NoObsoleteHold.TaskW.same' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms TaskW.same
/--
info: 'Workflow.NoObsoleteHold.TaskW.idle' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms TaskW.idle
/--
info: 'Workflow.NoObsoleteHold.TaskW.finished' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms TaskW.finished
/--
info: 'Workflow.NoObsoleteHold.TaskW.passed' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms TaskW.passed
/--
info: 'Workflow.NoObsoleteHold.TaskW.doneState' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms TaskW.doneState
/--
info: 'Workflow.NoObsoleteHold.rowOf_find' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms rowOf_find
/--
info: 'Workflow.NoObsoleteHold.find?_set_same' depends on axioms: [propext]
-/
#guard_msgs in #print axioms find?_set_same
/--
info: 'Workflow.NoObsoleteHold.find?_insert' depends on axioms: [propext, Quot.sound]
-/
#guard_msgs in #print axioms find?_insert
/--
info: 'Workflow.NoObsoleteHold.rowAt_putRow' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms rowAt_putRow
/--
info: 'Workflow.NoObsoleteHold.rowCmp_congr' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms rowCmp_congr
/--
info: 'Workflow.NoObsoleteHold.putRow_sorted' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms putRow_sorted
/--
info: 'Workflow.NoObsoleteHold.rowAt_sorted' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms rowAt_sorted
/--
info: 'Workflow.NoObsoleteHold.CK.row' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms CK.row

end Workflow.NoObsoleteHold
