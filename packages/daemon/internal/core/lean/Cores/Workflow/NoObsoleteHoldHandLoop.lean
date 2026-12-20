import Cores.Workflow.NoObsoleteHoldHandReads
import Cores.Workflow.StartAgentRelease

/-!
# No obsolete hold: the hand-on's loop over the held starts

`agentAvailable … none` withdraws each stale held start, then walks the queue in order: a held start that is not
ready stays and the walk moves past it; a ready one is released (closed, removed, its task's wait cleared, its task
entered ready). `LoopInv` is what holds after each pass: the tasks are the input's, each one released running and
waiting for nothing; the held starts are the input's; no occupant is of a task waiting for its agent; what the reasons
of a task not released read is as it was; and every held start the walk passed is not ready (`Skip`).

The last holds because a release only adds blockers (`Release.skip_stays`): the released task runs its agent, under
the names every live held start of that task recorded, so a held start one of those blocked stays blocked.
-/

namespace Workflow.NoObsoleteHold.Hand

open Workflow SettleAttest

set_option linter.unusedSimpArgs false

/-! ## A held start's ready entry -/

/-- The entry of a held start at a step that is no merge (`enterReady … true …`) writes the rows of its task's id,
puts in a run of that task, and writes the linked pull requests, the owed starts, the effect counter and the running
agents (`startedAgents`); every other field is as it was. -/
theorem enterReady_held (st : Stepping) (t : Task) (step : LineStep) (claim : String) (mb : Bool) (c : Handoff)
    (reason : String) (failed : FailedInput) (hm : step.phase ≠ Merging) :
    ∃ (R : Run) (L : List PullRequest) (O : List Owed) (E : Core.EffectID), R.task = t.id ∧
      (enterReady st t step claim mb c reason default true failed).s =
        { st.s with rows := agentRows st.s.rows t step, runs := putRun st.s.runs R, linked := L, owed := O,
                    lastEffect := E, runningAgents := startedAgents st.s t step claim } := by
  have hm' : (step.phase == Merging) = false := by simpa using hm
  rw [enterReady_agent_owe st t step claim mb c reason default failed (by rw [hm']; rfl) (by rw [hm']; rfl)]
  simp only [hm', Bool.false_and, Bool.false_eq_true, ↓reduceIte, StartAgentRelease.tellEnded_default,
    rememberRunningAgent_started]
  exact ⟨_, _, _, _, rfl, rfl⟩

/-! ## Lists -/

/-- A loop whose every pass yields keeps an invariant indexed by the passes made. -/
theorem forIn_yield {α β : Type} (l : List α) (init : β) (f : α → β → Id (ForInStep β)) (P : Nat → β → Prop)
    (h0 : P 0 init) (hs : ∀ n, n < l.length → ∀ a b, P n b → ∃ b', f a b = ForInStep.yield b' ∧ P (n + 1) b') :
    P l.length (forIn l init f) := by
  suffices key : ∀ (l : List α) (k : Nat) (init : β), P k init →
      (∀ n, k ≤ n → n < k + l.length → ∀ a b, P n b → ∃ b', f a b = ForInStep.yield b' ∧ P (n + 1) b') →
      P (k + l.length) (forIn l init f) by
    simpa using key l 0 init h0 (fun n _ hn => hs n (by omega))
  intro l
  induction l with
  | nil => intro k init h _; exact h
  | cons a l ih =>
    intro k init h hs'
    obtain ⟨b', hf, hb'⟩ := hs' k (Nat.le_refl k) (by simp) a init h
    rw [List.forIn_cons, hf]
    have := ih (k + 1) b' hb' (fun n h1 h2 => hs' n (by omega) (by simp only [List.length_cons]; omega))
    show P (k + (l.length + 1)) (forIn l b' f)
    rw [show k + (l.length + 1) = k + 1 + l.length by omega]
    exact this

theorem getD_mem_of_lt {α : Type} [Inhabited α] {l : List α} {k : Nat} (hk : k < l.length) : l.getD k default ∈ l := by
  rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hk, Option.getD_some]
  exact List.getElem_mem hk

theorem getD_set_of_ne {α : Type} [Inhabited α] {l : List α} {i j : Nat} {u : α} (h : j ≠ i) :
    (l.set i u).getD j default = l.getD j default := by
  simp [List.getD_eq_getElem?_getD, List.getElem?_set_ne (Ne.symm h)]

theorem map_eq_of_getD {β : Type} {f : Task → β} {a b : List Task} (hl : b.length = a.length)
    (h : ∀ k, f (b.getD k default) = f (a.getD k default)) : b.map f = a.map f := by
  apply List.ext_getElem (by simp [hl])
  intro n h1 h2
  have := h n
  simp only [List.length_map] at h1 h2
  simp only [List.getElem_map]
  simpa [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem h1, List.getElem?_eq_getElem h2] using this

/-- With distinct ids, tasks at two places have two ids. -/
theorem id_ne_of_ne {l : List Task} (hN : (l.map (·.id)).Nodup) {k m : Nat} (hk : k < l.length) (hm : m < l.length)
    (hne : k ≠ m) : (l.getD k default).id ≠ (l.getD m default).id := by
  intro he
  have h1 := C5Frames.taskIndex_nodup hN hk
  have h2 := C5Frames.taskIndex_nodup hN hm
  rw [he, h2] at h1
  exact hne (congrArg Prod.fst h1).symm

theorem getD_waiters_removed {l : List AgentWaiter} {i j : Nat} (hj : j < i) (hi : i < l.length) :
    (l.take i ++ l.drop (i + 1)).getD j default = l.getD j default := by
  have hjt : j < (l.take i).length := by simp; omega
  rw [List.getD_eq_getElem?_getD, List.getD_eq_getElem?_getD, List.getElem?_append_left hjt,
    List.getElem?_take_of_lt hj]

theorem take_waiters_removed {l : List AgentWaiter} {i j : Nat} (hj : j ≤ i) (hi : i < l.length) :
    (l.take i ++ l.drop (i + 1)).take j = l.take j := by
  rw [List.take_append_of_le_length (by simp; omega), List.take_take, Nat.min_eq_left hj]

/-! ## A held start that is not stale -/

theorem withdrawals_ne : Core.RunEnd ≠ "" ∧ Core.TaskWithdrawn ≠ "" ∧ Core.EntrySuperseded ≠ "" ∧
    Core.NoLongerWanted ≠ "" := by decide

/-- A held start that is not stale is of the state's generation, and its task, found by its id, still waits for its
agent at its place, running, and its step there still wants it. -/
theorem valid_of {s : State} {w : AgentWaiter} (h : staleWait s w = "") :
    w.generation = s.generation ∧ (taskIndex s.tasks w.task).2 = true ∧
      KeepsWaitAt (s.tasks.getD (taskIndex s.tasks w.task).1 default) w.place ∧
      WantsWait s (s.tasks.getD (taskIndex s.tasks w.task).1 default) w := by
  unfold staleWait at h
  rw [taskWithId_eq] at h
  by_cases hg : w.generation ≠ s.generation
  · rw [ite_eq_left hg] at h; exact absurd h withdrawals_ne.1
  rw [ite_eq_right hg] at h
  refine ⟨Decidable.not_not.1 hg, ?_⟩
  cases hf : (taskIndex s.tasks w.task).2
  · rw [hf] at h; exact absurd h withdrawals_ne.2.1
  rw [hf, ite_eq_left rfl] at h
  dsimp only at h
  by_cases hk : KeepsWaitAt (s.tasks.getD (taskIndex s.tasks w.task).1 default) w.place
  · rw [ite_eq_right (not_not_intro hk)] at h
    by_cases hw : WantsWait s (s.tasks.getD (taskIndex s.tasks w.task).1 default) w
    · exact ⟨rfl, hk, hw⟩
    · rw [ite_eq_left hw] at h; exact absurd h withdrawals_ne.2.2.2
  · rw [ite_eq_left hk] at h; exact absurd h withdrawals_ne.2.2.1

/-- The stale rule reads of the state its generation, the task of the held start's id, and the architect. -/
theorem invalid_congr {s s' : State} {w : AgentWaiter} (hg : s'.generation = s.generation)
    (ha : s'.ownArchitect = s.ownArchitect) (hidx : taskIndex s'.tasks w.task = taskIndex s.tasks w.task)
    (hget : s'.tasks.getD (taskIndex s.tasks w.task).1 default = s.tasks.getD (taskIndex s.tasks w.task).1 default) :
    invalidAgentWait s' w = invalidAgentWait s w := by
  unfold invalidAgentWait claimOf
  rw [hg, hidx]
  rcases hk : taskIndex s.tasks w.task with ⟨k, ok⟩
  rw [hk] at hget
  dsimp only
  rw [hget, ha]

theorem taskWithId_set {s s' : State} {ti : Nat} {u : Task} (hT : s'.tasks = s.tasks.set ti u)
    (hid : u.id = (s.tasks.getD ti default).id) {id : String} (hne : (taskIndex s.tasks id).1 ≠ ti) :
    taskWithId s' id = taskWithId s id := by
  have hix : taskIndex s'.tasks id = taskIndex s.tasks id := by
    rw [hT]; exact taskIndex_ids (C5Frames.map_id_set hid.symm) id
  rw [taskWithId_eq, taskWithId_eq, hix, hT, getD_set_of_ne hne]

/-! ## A release adds blockers -/

/-- A held start the walk passed: no episode, of another generation, stale, or not ready. -/
def Skip (g : Int64) (s : State) (j : Nat) : Prop :=
  (s.agentWaiters.getD j default).episode = 0 ∨ (s.agentWaiters.getD j default).generation ≠ g ∨
    staleWait s (s.agentWaiters.getD j default) ≠ "" ∨ ¬ WaitReady s j

/-- `S'` is `S` after the release of the held start `i`, of the task `t` at index `ti`: the task's wait cleared, the
held start removed, and, where the state knows its running agents, an occupant of `t` put in under the agent every
live held start of `t` records. -/
structure Release (S S' : State) (i ti : Nat) (t : Task) : Prop where
  gen : S'.generation = S.generation
  arch : S'.ownArchitect = S.ownArchitect
  known : S'.runningAgentsKnown = S.runningAgentsKnown
  ids : (S.tasks.map (·.id)).Nodup
  ti_lt : ti < S.tasks.length
  task : S.tasks.getD ti default = t
  waits : t.wait = WaitAgent
  tasks : S'.tasks = S.tasks.set ti { t with wait := "" }
  i_lt : i < S.agentWaiters.length
  waiters : S'.agentWaiters = S.agentWaiters.take i ++ S.agentWaiters.drop (i + 1)
  agents : StartAgentRelease.PutAgents S.runningAgents S'.runningAgents t.id
  apart : ∀ o ∈ S.runningAgents, o.task ≠ t.id
  occ : S.runningAgentsKnown = true → ∃ o ∈ S'.runningAgents, o.task = t.id ∧
    (⟨o.agent, o.claimAgent⟩ : AgentIdentity) = agentOfStep (stepAt t t.«at»).1 (claimOf S t t.«at»)
  step : (stepAt t t.«at»).2 = true ∧ (stepAt t t.«at»).1.owner = false ∧ (stepAt t t.«at»).1.phase ≠ Merging
  running : t.state = TaskRunning
  episodes : ∀ e ∈ S.agentWaiters, e.episode ≠ 0

namespace Release

variable {S S' : State} {i ti : Nat} {t : Task}

theorem idx (h : Release S S' i ti t) (id : String) : taskIndex S'.tasks id = taskIndex S.tasks id := by
  rw [h.tasks]
  exact taskIndex_ids (C5Frames.map_id_set (by rw [h.task])) id

theorem getD_ti (h : Release S S' i ti t) : S'.tasks.getD ti default = { t with wait := "" } := by
  rw [h.tasks]; exact C5Frames.getD_set_self h.ti_lt

/-- A held start not stale after the release is of a task other than the released one. -/
theorem index_ne (h : Release S S' i ti t) {e : AgentWaiter} (hv : staleWait S' e = "") :
    (taskIndex S.tasks e.task).1 ≠ ti := by
  intro he
  obtain ⟨-, -, hk, -⟩ := valid_of hv
  have hw := hk.1
  rw [h.idx, he, h.getD_ti] at hw
  have hw' : ("" : String) = WaitAgent := hw
  exact absurd hw' (by decide)

theorem twi (h : Release S S' i ti t) {id : String} (hne : (taskIndex S.tasks id).1 ≠ ti) :
    taskWithId S' id = taskWithId S id :=
  taskWithId_set h.tasks (by rw [h.task]) hne

/-- A held start of a task other than the released one is as stale as it was. -/
theorem stale_eq (h : Release S S' i ti t) {e : AgentWaiter} (hne : (taskIndex S.tasks e.task).1 ≠ ti) :
    staleWait S' e = staleWait S e := by
  rw [staleWait_eq, staleWait_eq]
  exact invalid_congr h.gen h.arch (h.idx e.task) (by rw [h.tasks, getD_set_of_ne hne])

theorem found_ne (h : Release S S' i ti t) {id : String} (hf : (taskIndex S.tasks id).2 = true)
    (hne : (taskIndex S.tasks id).1 ≠ ti) : id ≠ t.id := by
  obtain ⟨hlt, -, hid⟩ := C5Frames.taskIndex_found hf
  rw [← hid, ← h.task]
  exact id_ne_of_ne h.ids hlt h.ti_lt hne

/-- A task other than the released one runs under an agent after the release where it did before. -/
theorem runsUnder (h : Release S S' i ti t) {x : String} {a : AgentIdentity} (hr : RunsUnder S x a) :
    RunsUnder S' x a := by
  unfold RunsUnder at hr ⊢
  rw [h.known]
  split
  · rename_i hk
    rw [ite_eq_left hk] at hr
    obtain ⟨o, ho, hx, hs⟩ := hr
    exact ⟨o, h.agents.keep ho (h.apart o ho), hx, hs⟩
  · rename_i hk
    rw [ite_eq_right hk] at hr
    obtain ⟨u, hu, h1, h2, h3, h4, h5, h6, h7⟩ := hr
    obtain ⟨m, hm, rfl⟩ := List.getElem_of_mem hu
    have hne : m ≠ ti := by
      rintro rfl
      have : S.tasks.getD m default = S.tasks[m] := by
        rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hm, Option.getD_some]
      rw [h.task] at this
      rw [← this, h.waits] at h4
      exact absurd h4 (by decide)
    have hmem : S.tasks[m] ∈ S'.tasks := by
      rw [h.tasks]
      exact List.mem_iff_getElem.2 ⟨m, by simpa using hm, by rw [List.getElem_set_ne (Ne.symm hne)]⟩
    have hcl : claimOf S' S.tasks[m] S.tasks[m].«at» = claimOf S S.tasks[m] S.tasks[m].«at» := by
      unfold claimOf; rw [h.arch]
    exact ⟨S.tasks[m], hmem, h1, h2, h3, h4, h5, h6, by rw [hcl]; exact h7⟩

/-- The agent a held start of a task other than the released one waits for is as it was. -/
theorem waitAgentOf (h : Release S S' i ti t) {e : AgentWaiter} (hf : (taskIndex S.tasks e.task).2 = true)
    (hne : (taskIndex S.tasks e.task).1 ≠ ti) : WaitAgentOf S' e = WaitAgentOf S e := by
  have het := h.found_ne hf hne
  unfold WaitAgentOf
  rw [h.twi hne, taskWithId_eq, ite_eq_left hf]
  dsimp only
  obtain ⟨-, -, hid⟩ := C5Frames.taskIndex_found hf
  generalize S.tasks.getD (taskIndex S.tasks e.task).1 default = v at hid
  split
  · unfold startIdentity
    rw [h.known]
    rw [h.agents.find? (p := fun o => o.task == v.id && o.place == v.«at» && o.claimAgent != "") (fun y hy => by
      have : (y.task == v.id) = false := by rw [hy, hid]; simpa using Ne.symm het
      simp only [this, Bool.false_and])]
  · rfl

/-- Each held start before the released one that was not ready stays not ready. -/
theorem skip_stays (h : Release S S' i ti t) {g : Int64} : ∀ j < i, Skip g S j → Skip g S' j := by
  intro j hj hs
  have hwj : S'.agentWaiters.getD j default = S.agentWaiters.getD j default := by
    rw [h.waiters]; exact getD_waiters_removed hj h.i_lt
  have htake : S'.agentWaiters.take j = S.agentWaiters.take j := by
    rw [h.waiters]; exact take_waiters_removed (Nat.le_of_lt hj) h.i_lt
  unfold Skip at hs ⊢
  rw [hwj]
  rcases hs with h0 | hg | hst | hnr
  · exact Or.inl h0
  · exact Or.inr (Or.inl hg)
  · refine Or.inr (Or.inr (Or.inl fun hst' => hst ?_))
    rw [← h.stale_eq (h.index_ne hst')]
    exact hst'
  · by_cases hst' : staleWait S' (S.agentWaiters.getD j default) = ""
    · refine Or.inr (Or.inr (Or.inr fun hready => hnr ?_))
      generalize he : S.agentWaiters.getD j default = e at hst' hwj
      have hne := h.index_ne hst'
      have hfS : (taskIndex S.tasks e.task).2 = true := by
        have := (valid_of hst').2.1
        rwa [h.idx] at this
      have het := h.found_ne hfS hne
      have hA := h.waitAgentOf hfS hne
      unfold WaitReady at hready ⊢
      rw [hwj, htake, h.gen, hA, h.twi hne] at hready
      rw [he]
      obtain ⟨hr1, hr2, hr3⟩ := hready
      refine ⟨hr1, fun hru => hr2 (h.runsUnder hru), ?_⟩
      intro e' he' hg' hst'' hrun' hsame
      by_cases hk' : (taskIndex S.tasks e'.task).1 = ti
      · -- `e'` is a held start of the released task: the task now runs its agent
        obtain ⟨-, hf', hkw, hwants⟩ := valid_of hst''
        rw [hk', h.task] at hkw hwants
        obtain ⟨-, hat, -⟩ := hkw
        obtain ⟨-, -, hcl, hnames⟩ := hwants
        have hep : e'.episode ≠ 0 := h.episodes e' (List.mem_of_mem_take he')
        obtain ⟨ha, hc, -⟩ := hnames hep
        rw [← hat] at ha hc hcl
        have hA0 : (⟨e'.agent, e'.claimAgent⟩ : AgentIdentity) =
            agentOfStep (stepAt t t.«at»).1 (claimOf S t t.«at») := by
          rw [hcl]
          cases hag : agentOfStep (stepAt t t.«at»).1 e'.claim
          rw [hag] at ha hc
          simp only [ha, hc]
        apply hr2
        unfold RunsUnder
        split
        · rename_i hk
          obtain ⟨o, ho, hot, hon⟩ := h.occ (h.known ▸ hk)
          exact ⟨o, ho, by rw [hot]; exact Ne.symm het, by rw [hon, ← hA0]; exact hsame⟩
        · refine ⟨{ t with wait := "" }, by rw [← h.getD_ti]; exact getD_mem_of_lt (by
            rw [h.tasks, List.length_set]; exact h.ti_lt), h.step.1, Ne.symm het, Or.inl h.running, rfl, h.step.2.1,
            h.step.2.2, ?_⟩
          have hcl' : claimOf S' { t with wait := "" } t.«at» = claimOf S t t.«at» := by
            unfold claimOf; rw [h.arch]; rfl
          show SameAgent _ (agentOfStep (stepAt t t.«at»).1 (claimOf S' { t with wait := "" } t.«at»))
          rw [hcl', ← hA0]
          exact hsame
      · -- `e'` is a held start of another task, as it was
        have htw := h.twi hk'
        exact hr3 e' he' hg' (by rw [h.stale_eq hk']; exact hst'') (by rw [htw]; exact hrun') hsame
    · exact Or.inr (Or.inr (Or.inl hst'))

end Release

/-! ## What each pass of the hand-on keeps -/

/-- After the walk passed `n` of the `n0` held starts and stands at index `i`, from the input `x`: the fields the
guarantee reads are `x`'s, each task is `x`'s or `x`'s released, the held starts are `x`'s, no occupant is of a task
waiting for its agent, every held start before `i` is not ready, and what the reasons of a task not released read of
its rows and runs is `x`'s. -/
structure LoopInv (x : State) (n0 n : Nat) (B : State) (i : Nat) : Prop where
  count : B.agentWaiters.length + n = n0 + i
  gen : B.generation = x.generation
  arch : B.ownArchitect = x.ownArchitect
  known : B.runningAgentsKnown = x.runningAgentsKnown
  out : B.outOfWorkflow = x.outOfWorkflow
  attests : B.attests = x.attests
  evidence : B.evidence = x.evidence
  len : B.tasks.length = x.tasks.length
  tasks : ∀ k, B.tasks.getD k default = x.tasks.getD k default ∨
    ((x.tasks.getD k default).state = TaskRunning ∧ (x.tasks.getD k default).wait = WaitAgent ∧
      B.tasks.getD k default = { x.tasks.getD k default with wait := "" })
  waiters : ∀ w ∈ B.agentWaiters, w ∈ x.agentWaiters
  apart : ∀ o ∈ B.runningAgents, ∀ u ∈ B.tasks, u.id = o.task → ¬ (u.state = TaskRunning ∧ u.wait = WaitAgent)
  skip : ∀ j < i, Skip x.generation B j
  keep : ∀ k < x.tasks.length, B.tasks.getD k default = x.tasks.getD k default →
    (∀ pl r, rowOf B.rows (x.tasks.getD k default).id pl r = rowOf x.rows (x.tasks.getD k default).id pl r) ∧
      ∀ pl, (latestRunAt B.runs (x.tasks.getD k default).id pl).2 = (latestRunAt x.runs (x.tasks.getD k default).id pl).2

theorem LoopInv.ids {x B : State} {n0 n i : Nat} (h : LoopInv x n0 n B i) :
    B.tasks.map (·.id) = x.tasks.map (·.id) :=
  map_eq_of_getD h.len fun k => by
    rcases h.tasks k with h1 | ⟨-, -, h1⟩
    · rw [h1]
    · exact (congrArg (·.id) h1).trans rfl

theorem LoopInv.forms {x B : State} {n0 n i : Nat} (h : LoopInv x n0 n B i) : B.tasks.map form = x.tasks.map form :=
  map_eq_of_getD h.len fun k => by
    rcases h.tasks k with h1 | ⟨-, -, h1⟩
    · rw [h1]
    · exact (congrArg form h1).trans rfl

/-- A pass that moves past the held start at `i`, which is not ready. -/
theorem LoopInv.next {x B : State} {n0 n i : Nat} (h : LoopInv x n0 n B i) (hs : Skip x.generation B i) :
    LoopInv x n0 (n + 1) B (i + 1) := by
  refine { h with count := by have := h.count; omega, skip := fun j hj => ?_ }
  rcases Nat.lt_succ_iff_lt_or_eq.1 hj with hj | rfl
  · exact h.skip j hj
  · exact hs

/-- A pass that releases the held start at `i`, of the task `t` at index `ti`. -/
theorem release_step {x : State} (hx : HoldContract x) {n0 n i : Nat} {B st3 : Stepping} {ti : Nat} {t : Task}
    {mb : Bool} {c : Handoff} {reason : String} {failed : FailedInput}
    (hI : LoopInv x n0 n B.s i) (hn : n < n0)
    (hep : (B.s.agentWaiters.getD i default).episode ≠ 0)
    (hv : invalidAgentWait B.s (B.s.agentWaiters.getD i default) = "")
    (hready : agentWaitReady B.s i = true)
    (hti : (taskIndex B.s.tasks (B.s.agentWaiters.getD i default).task).1 = ti) (ht : B.s.tasks.getD ti default = t)
    (h3t : st3.s.tasks = B.s.tasks.set ti { t with wait := "" })
    (h3w : st3.s.agentWaiters = B.s.agentWaiters.take i ++ B.s.agentWaiters.drop (i + 1))
    (h3k : st3.s = { B.s with
      tasks := st3.s.tasks, agentWaiters := st3.s.agentWaiters, lastEffect := st3.s.lastEffect }) :
    LoopInv x n0 (n + 1) (enterReady st3 (st3.s.tasks.getD ti default) (stepAt t t.«at»).1
      (B.s.agentWaiters.getD i default).claim mb c reason default true failed).s i := by
  generalize hwdef : B.s.agentWaiters.getD i default = w at hep hv hti ⊢
  have hi : i < B.s.agentWaiters.length := by have := hI.count; omega
  have hwmem : w ∈ x.agentWaiters := hI.waiters w (hwdef ▸ getD_mem_of_lt hi)
  obtain ⟨-, hres2, hres3, hres4⟩ := hx.reserves w hwmem
  have hv' : staleWait B.s w = "" := by rw [staleWait_eq]; exact hv
  obtain ⟨-, hf, hkw, hwants⟩ := valid_of hv'
  obtain ⟨hlt, -, hid⟩ := C5Frames.taskIndex_found hf
  rw [hti, ht] at hkw hwants hid
  rw [hti] at hlt
  obtain ⟨htw, hat, -⟩ := hkw
  have hrun : t.state = TaskRunning := by
    have hr := ((waitReady_iff B.s i).2 hready).1
    rw [taskWithId_any, hwdef, hf, hti, ht] at hr
    simpa using hr
  obtain ⟨hfound, -, hcl, hnames⟩ := hwants
  obtain ⟨-, -, -, -, -, -, hph⟩ := hnames hep
  have hwne : ("" : String) ≠ WaitAgent := by decide
  have hxt : x.tasks.getD ti default = t := by
    rcases hI.tasks ti with h1 | ⟨-, -, h1⟩
    · rw [← h1, ht]
    · rw [ht] at h1
      rw [h1] at htw
      exact absurd htw hwne
  have hltx : ti < x.tasks.length := hI.len ▸ hlt
  have htmem : t ∈ x.tasks := hxt ▸ getD_mem_of_lt hltx
  have howner : (stepAt t t.«at»).1.owner = false := by rw [hat]; exact hres4 t htmem hid
  have hmerge : (stepAt t t.«at»).1.phase ≠ Merging := by rw [hat, ← hph]; exact hres3
  have hfound' : (stepAt t t.«at»).2 = true := by rw [hat]; exact hfound
  have hcl' : claimOf B.s t t.«at» = w.claim := by rw [hat]; exact hcl
  have hst3t : st3.s.tasks.getD ti default = { t with wait := "" } := by
    rw [h3t]; exact C5Frames.getD_set_self hlt
  rw [hst3t]
  obtain ⟨R, L, O, E, hR, heq⟩ := enterReady_held st3 { t with wait := "" } (stepAt t t.«at»).1 w.claim mb c reason
    failed hmerge
  revert heq
  generalize (enterReady st3 { t with wait := "" } (stepAt t t.«at»).1 w.claim mb c reason default true failed).s = S'
  intro hS'
  have hids : (B.s.tasks.map (·.id)).Nodup := by rw [hI.ids]; exact hx.ids
  have h3gen : st3.s.generation = B.s.generation := by rw [h3k]
  have h3arch : st3.s.ownArchitect = B.s.ownArchitect := by rw [h3k]
  have h3known : st3.s.runningAgentsKnown = B.s.runningAgentsKnown := by rw [h3k]
  have h3out : st3.s.outOfWorkflow = B.s.outOfWorkflow := by rw [h3k]
  have h3att : st3.s.attests = B.s.attests := by rw [h3k]
  have h3ev : st3.s.evidence = B.s.evidence := by rw [h3k]
  have h3rows : st3.s.rows = B.s.rows := by rw [h3k]
  have h3runs : st3.s.runs = B.s.runs := by rw [h3k]
  have h3ra : st3.s.runningAgents = B.s.runningAgents := by rw [h3k]
  have htB : t ∈ B.s.tasks := ht ▸ getD_mem_of_lt hlt
  have hapart : ∀ o ∈ B.s.runningAgents, o.task ≠ t.id := fun o ho he => hI.apart o ho t htB he.symm ⟨hrun, htw⟩
  have hS't : S'.tasks = B.s.tasks.set ti { t with wait := "" } := by rw [hS']; exact h3t
  have hS'w : S'.agentWaiters = B.s.agentWaiters.take i ++ B.s.agentWaiters.drop (i + 1) := by rw [hS']; exact h3w
  have hS'ra : S'.runningAgents = startedAgents st3.s { t with wait := "" } (stepAt t t.«at»).1 w.claim := by
    rw [hS']
  have hguard : ∀ hk : B.s.runningAgentsKnown = true,
      st3.s.runningAgentsKnown = true ∧ ({ t with wait := "" } : Task).id ≠ "" ∧ w.claim ≠ "" ∧
        (stepAt t t.«at»).1.owner = false ∧ (stepAt t t.«at»).1.phase ≠ Merging :=
    fun hk => ⟨h3known.trans hk, by show t.id ≠ ""; rw [hid]; exact (hx.reserves w hwmem).1, hres2, howner, hmerge⟩
  have hagents : StartAgentRelease.PutAgents B.s.runningAgents S'.runningAgents t.id := by
    rw [hS'ra]
    unfold startedAgents
    split
    · exact Or.inr ⟨_, rfl, by rw [h3ra]⟩
    · exact Or.inl h3ra
  have hrel : Release B.s S' i ti t := by
    refine ⟨by rw [hS']; exact h3gen, by rw [hS']; exact h3arch, by rw [hS']; exact h3known, hids, hlt, ht, htw, hS't, hi, hS'w,
      hagents, hapart, fun hk => ?_, ⟨hfound', howner, hmerge⟩, hrun,
      fun e he => hx.episodes e (hI.waiters e he)⟩
    rw [hS'ra]
    unfold startedAgents
    rw [ite_eq_left (hguard hk)]
    refine ⟨_, mem_put_self _ _ _, rfl, ?_⟩
    have hfind : st3.s.runningAgents.find? (fun o => o.task == ({ t with wait := "" } : Task).id &&
        o.«place» == ({ t with wait := "" } : Task).«at» && o.claimAgent != "") = none := by
      rw [List.find?_eq_none]
      intro o ho
      rw [h3ra] at ho
      have : (o.task == t.id) = false := by simpa using hapart o ho
      simp only [this, Bool.false_and, Bool.false_eq_true, not_false_eq_true]
    have hsi : startIdentity st3.s { t with wait := "" } (stepAt t t.«at»).1 w.claim =
        agentOfStep (stepAt t t.«at»).1 w.claim := by
      unfold startIdentity
      rw [h3known, hk]
      simp only [Bool.not_true, Bool.false_eq_true, ↓reduceIte]
      rw [hfind]
    rw [hsi, hcl']
  have hS'ids : (S'.tasks.map (·.id)).Nodup := by
    rw [hS't, C5Frames.map_id_set (by rw [ht])]; exact hids
  refine ⟨?_, by rw [hS']; exact h3gen.trans hI.gen, by rw [hS']; exact h3arch.trans hI.arch,
    by rw [hS']; exact h3known.trans hI.known, by rw [hS']; exact h3out.trans hI.out,
    by rw [hS']; exact h3att.trans hI.attests, by rw [hS']; exact h3ev.trans hI.evidence,
    by rw [hS't, List.length_set, hI.len], fun k => ?_, fun w' hw' => ?_, fun o ho u hu hou => ?_,
    fun j hj => hrel.skip_stays j hj (hI.skip j hj), fun k hk hkx => ?_⟩
  · rw [hS'w, List.length_append, List.length_take, List.length_drop]
    have := hI.count
    omega
  · by_cases hkt : k = ti
    · subst hkt
      refine Or.inr ⟨by rw [hxt]; exact hrun, by rw [hxt]; exact htw, ?_⟩
      rw [hS't, C5Frames.getD_set_self hlt, hxt]
    · rw [hS't, getD_set_of_ne hkt]
      exact hI.tasks k
  · rw [hS'w] at hw'
    exact hI.waiters w' ((List.mem_append.1 hw').elim List.mem_of_mem_take List.mem_of_mem_drop)
  · by_cases hot : o.task = t.id
    · have hut : u = { t with wait := "" } := by
        refine eq_of_id hS'ids hu ?_ (hou.trans hot)
        rw [← hrel.getD_ti]
        exact getD_mem_of_lt (by rw [hS't, List.length_set]; exact hlt)
      rw [hut]
      exact fun h2 => hwne h2.2
    · have ho' := hagents.mem ho hot
      rw [hS't] at hu
      rcases List.mem_or_eq_of_mem_set hu with hu | rfl
      · exact hI.apart o ho' u hu hou
      · exact fun h2 => hwne h2.2
  · have hkt : k ≠ ti := by
      rintro rfl
      rw [hS't, C5Frames.getD_set_self hlt, hxt] at hkx
      have := congrArg Task.wait hkx
      exact hwne (this.trans htw)
    have hB : B.s.tasks.getD k default = x.tasks.getD k default := by
      rw [← hkx, hS't, getD_set_of_ne hkt]
    obtain ⟨hr1, hr2⟩ := hI.keep k hk hB
    have hne : t.id ≠ (x.tasks.getD k default).id := by
      rw [← hxt]; exact Ne.symm (id_ne_of_ne hx.ids hk hltx hkt)
    refine ⟨fun pl r => ?_, fun pl => ?_⟩
    · rw [hS']
      show rowOf (agentRows st3.s.rows { t with wait := "" } (stepAt t t.«at»).1) _ pl r = _
      rw [rowOf_agentRows_ne (u := { t with wait := "" }) hne, h3rows, hr1]
    · rw [hS']
      show (latestRunAt (putRun st3.s.runs R) _ pl).2 = _
      rw [ran_putRun_ne (by rw [hR]; exact hne), h3runs, hr2]

/-! ## The withdrawal of stale held starts -/

/-- The withdrawal pass changes only the held starts, which stay the input's, and the effect counter. -/
def MootInv (x : State) (b : Stepping × Nat) : Prop :=
  ∃ W L, b.1.s = { x with agentWaiters := W, lastEffect := L } ∧ ∀ w ∈ W, w ∈ x.agentWaiters

theorem mootInv_init (x : State) (at_ : Core.Time) : MootInv x ({ s := x, effects := [], «at» := at_ }, 0) :=
  ⟨x.agentWaiters, x.lastEffect, rfl, fun _ h => h⟩

theorem mootInv_moot {x : State} {b : Stepping × Nat} (h : MootInv x b) (by_ : Core.Withdrawal) :
    MootInv x (mootAgentWait b.1 b.2 by_, b.2) := by
  obtain ⟨W, L, hs, hW⟩ := h
  have hW' : b.1.s.agentWaiters = W := by rw [hs]
  refine ⟨b.1.s.agentWaiters.take b.2 ++ b.1.s.agentWaiters.drop (b.2 + 1), b.1.s.lastEffect + 1, ?_, ?_⟩
  · show { b.1.s with
        lastEffect := b.1.s.lastEffect + 1,
        agentWaiters := b.1.s.agentWaiters.take b.2 ++ b.1.s.agentWaiters.drop (b.2 + 1) } = _
    rw [hs]
  · intro w hw
    rw [hW'] at hw
    exact hW w ((List.mem_append.1 hw).elim List.mem_of_mem_take List.mem_of_mem_drop)

/-- The walk starts from the withdrawal's state. -/
theorem loopInv_init {x : State} (hx : HoldContract x) {b : Stepping × Nat} (h : MootInv x b) :
    LoopInv x b.1.s.agentWaiters.length 0 b.1.s 0 := by
  obtain ⟨W, L, hs, hW⟩ := h
  rw [hs]
  exact ⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, fun _ => Or.inl rfl, hW, hx.apart,
    fun _ hj => absurd hj (Nat.not_lt_zero _), fun _ _ _ => ⟨fun _ _ => rfl, fun _ => rfl⟩⟩

/-! ## The whole hand-on -/

theorem step_agentAvailable (x : State) (at_ : Core.Time) (g : Int64) :
    step x (NewAgentAvailable at_ g) = agentAvailable x at_ g none := by
  simp [step, NewAgentAvailable, EventReport, EventDelivered, EventPullRequest, EventAgentAvailable]

/-- The hand-on of the issue's generation ends with every held start passed. -/
theorem hand_on_inv (x : State) (at_ : Core.Time) (hx : HoldContract x) :
    ∃ n0 i, LoopInv x n0 n0 (agentAvailable x at_ x.generation none).1 i := by
  unfold agentAvailable
  simp only [bne_self_eq_false, Bool.false_eq_true, ↓reduceIte, Option.isNone_none, Id.run_bind, Option.any_none,
    Bool.or_false]
  refine ⟨_, _, forIn_yield (P := fun n (b : Stepping × Nat) => LoopInv x _ n b.1.s b.2) _ _ _
    (loopInv_init hx (forIn_yield (P := fun _ b => MootInv x b) _ _ _ (mootInv_init x at_) ?_)) ?_⟩
  · intro n _ a b hb
    split
    · split
      · exact ⟨_, rfl, mootInv_moot hb _⟩
      · obtain ⟨W, L, hs, hW⟩ := hb
        exact ⟨_, rfl, W, L, hs, hW⟩
    · obtain ⟨W, L, hs, hW⟩ := hb
      exact ⟨_, rfl, W, L, hs, hW⟩
  · intro n hn a b hb
    split
    · rename_i hc
      refine ⟨_, rfl, hb.next ?_⟩
      simp only [Bool.or_eq_true, beq_iff_eq, bne_iff_ne, ne_eq, Bool.not_eq_true'] at hc
      unfold Skip
      rcases hc with ((h1 | h2) | h3) | h4
      · exact Or.inl h1
      · exact Or.inr (Or.inl h2)
      · exact Or.inr (Or.inr (Or.inl (by rw [staleWait_eq]; exact h3)))
      · exact Or.inr (Or.inr (Or.inr fun hr => by rw [(waitReady_iff _ _).1 hr] at h4; exact Bool.noConfusion h4))
    · rename_i hc
      simp only [Bool.or_eq_true, beq_iff_eq, bne_iff_ne, ne_eq, Bool.not_eq_true', not_or, Decidable.not_not] at hc
      obtain ⟨⟨⟨hep, -⟩, hv⟩, hready⟩ := hc
      exact ⟨_, rfl, release_step hx hb hn hep hv (by simpa using hready) rfl rfl rfl rfl rfl⟩

/-! ## The axioms check -/

/-- info: 'Workflow.NoObsoleteHold.Hand.enterReady_held' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms enterReady_held
/-- info: 'Workflow.NoObsoleteHold.Hand.forIn_yield' depends on axioms: [propext, Quot.sound] -/
#guard_msgs in #print axioms forIn_yield
/-- info: 'Workflow.NoObsoleteHold.Hand.getD_mem_of_lt' depends on axioms: [propext] -/
#guard_msgs in #print axioms getD_mem_of_lt
/-- info: 'Workflow.NoObsoleteHold.Hand.getD_set_of_ne' depends on axioms: [propext] -/
#guard_msgs in #print axioms getD_set_of_ne
/-- info: 'Workflow.NoObsoleteHold.Hand.map_eq_of_getD' depends on axioms: [propext, Quot.sound] -/
#guard_msgs in #print axioms map_eq_of_getD
/-- info: 'Workflow.NoObsoleteHold.Hand.id_ne_of_ne' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms id_ne_of_ne
/-- info: 'Workflow.NoObsoleteHold.Hand.getD_waiters_removed' depends on axioms: [propext, Quot.sound] -/
#guard_msgs in #print axioms getD_waiters_removed
/-- info: 'Workflow.NoObsoleteHold.Hand.take_waiters_removed' depends on axioms: [propext, Quot.sound] -/
#guard_msgs in #print axioms take_waiters_removed
/-- info: 'Workflow.NoObsoleteHold.Hand.withdrawals_ne' does not depend on any axioms -/
#guard_msgs in #print axioms withdrawals_ne
/-- info: 'Workflow.NoObsoleteHold.Hand.valid_of' depends on axioms: [propext, Quot.sound] -/
#guard_msgs in #print axioms valid_of
/-- info: 'Workflow.NoObsoleteHold.Hand.invalid_congr' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms invalid_congr
/-- info: 'Workflow.NoObsoleteHold.Hand.taskWithId_set' depends on axioms: [propext, Quot.sound] -/
#guard_msgs in #print axioms taskWithId_set
/-- info: 'Workflow.NoObsoleteHold.Hand.Release.idx' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Release.idx
/-- info: 'Workflow.NoObsoleteHold.Hand.Release.getD_ti' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Release.getD_ti
/-- info: 'Workflow.NoObsoleteHold.Hand.Release.index_ne' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Release.index_ne
/-- info: 'Workflow.NoObsoleteHold.Hand.Release.twi' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Release.twi
/-- info: 'Workflow.NoObsoleteHold.Hand.Release.stale_eq' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Release.stale_eq
/-- info: 'Workflow.NoObsoleteHold.Hand.Release.found_ne' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Release.found_ne
/-- info: 'Workflow.NoObsoleteHold.Hand.Release.runsUnder' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Release.runsUnder
/--
info: 'Workflow.NoObsoleteHold.Hand.Release.waitAgentOf' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms Release.waitAgentOf
/--
info: 'Workflow.NoObsoleteHold.Hand.Release.skip_stays' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms Release.skip_stays
/-- info: 'Workflow.NoObsoleteHold.Hand.LoopInv.ids' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms LoopInv.ids
/-- info: 'Workflow.NoObsoleteHold.Hand.LoopInv.forms' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms LoopInv.forms
/-- info: 'Workflow.NoObsoleteHold.Hand.LoopInv.next' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms LoopInv.next
/-- info: 'Workflow.NoObsoleteHold.Hand.release_step' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms release_step
/-- info: 'Workflow.NoObsoleteHold.Hand.mootInv_init' does not depend on any axioms -/
#guard_msgs in #print axioms mootInv_init
/-- info: 'Workflow.NoObsoleteHold.Hand.mootInv_moot' depends on axioms: [propext] -/
#guard_msgs in #print axioms mootInv_moot
/-- info: 'Workflow.NoObsoleteHold.Hand.loopInv_init' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms loopInv_init
/-- info: 'Workflow.NoObsoleteHold.Hand.step_agentAvailable' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms step_agentAvailable
/-- info: 'Workflow.NoObsoleteHold.Hand.hand_on_inv' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms hand_on_inv

end Workflow.NoObsoleteHold.Hand
