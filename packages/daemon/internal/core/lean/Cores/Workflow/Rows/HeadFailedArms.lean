import Cores.Workflow.Rows.PlanContract
import Cores.Workflow.Rows.RunEnd
import Cores.Workflow.Rows.EnterExact
import Cores.Workflow.Rows.ReturnWhole

/-!
# The arms of a current `head_failed`, exactly

What `HeadFailedWhole` (`Rows/HeadFailedWhole.lean`) states of the arms beyond `head_failed_rule`, proved of the
copy's arms (`branches`):

- `cancel_exact`: the defect recorded once, none where it already waits for its next change (LEGION, 22:33Z),
  the cancel naming the same defect, and the task cancelled with no wait, no passed head and no join, every other
  field kept;
- `impl_exact`: the task that implements back at its first implementation step, every field the return does not
  name kept; its start is an `await_agent`, with the agent's wait stored, where the agent of its step's claim is
  busy (`Busy`, `Rows/EnterExact.lean`), else an `owe_task` carrying the role's next entry. No children hold it:
  a failed head finishes no phase, and doc.go (647-649) holds only the start a finished phase reaches;
- `branches_opens`: each `owe_task` and `await_agent` of a current `head_failed` is followed at once by the open
  doc.go words for it (`OpensRight`).
-/

namespace Workflow.Rows.HeadFailed

open Workflow Workflow.Rows Workflow.Rows.EnterExact Workflow.Rows.ReturnRule

set_option linter.unusedSimpArgs false

/-! ## The common start -/

/-- The common start of a current `head_failed` withdraws the task's owed starts and forgets its running agent:
it writes only the owed starts, the running agents (only the task's own leaves) and moots. -/
theorem prefix_eq (s : State) (at_ : Core.Time) (T : Task) :
    ∃ ow L ms ra, prefixOf s at_ T =
      { s := { s with owed := ow, lastEffect := L, runningAgents := ra }, effects := ms, «at» := at_ } ∧
      (∀ x ∈ ms, x.kind = EffectMoot) ∧ (∀ o ∈ ra, o ∈ s.runningAgents) ∧
      (∀ o ∈ s.runningAgents, o.task ≠ T.id → o ∈ ra) := by
  obtain ⟨ow, L, ms, hm, hms⟩ := mootOwed_eq { s := s, effects := [], «at» := at_ } (fun o => o.task == T.id)
    Core.EntrySuperseded
  obtain ⟨ra, hra, h1, h2⟩ := forget_eq (mootOwed { s := s, effects := [], «at» := at_ } (fun o => o.task == T.id)
    Core.EntrySuperseded) T.id
  rw [hm] at h1 h2 hra
  refine ⟨ow, L, ms, ra, ?_, fun x hx => by obtain ⟨o, -, -, hx'⟩ := hms x hx; rw [hx'], h1, h2⟩
  show forgetRunningAgent (mootOwed _ _ _) T.id = _
  rw [hm, hra]
  rfl


theorem prefix_runs (s : State) (at_ : Core.Time) (T : Task) :
    (prefixOf s at_ T).s.runs = s.runs ∧ (prefixOf s at_ T).s.entries = s.entries := by
  obtain ⟨ow, L, ms, ra, hP, -, -, -⟩ := prefix_eq s at_ T
  rw [hP]
  exact ⟨rfl, rfl⟩
theorem find?_set_ne {l : List Task} {i : Nat} {u : Task} {p : Task → Bool} (hu : p u = false)
    (hl : p (l.getD i default) = false) : (l.set i u).find? p = l.find? p := by
  induction l generalizing i with
  | nil => rfl
  | cons x xs ih =>
    cases i with
    | zero =>
      have hx : p x = false := hl
      simp [List.find?_cons, hu, hx]
    | succ i =>
      have hl' : p (xs.getD i default) = false := hl
      simp only [List.set_cons_succ, List.find?_cons]
      rw [ih hl']

theorem claimOf_congr {s1 s2 : State} (h : s1.ownArchitect = s2.ownArchitect) (t : Task) (p : Int64) :
    claimOf s1 t p = claimOf s2 t p := by
  unfold claimOf
  rw [h]

/-- `Busy` reads, of the state, only the running agents and agent waits of other tasks, the other tasks, the
generation and the issue's architect. -/
theorem busy_congr {s1 s2 : State} (t : Task) (hk : s1.runningAgentsKnown = s2.runningAgentsKnown)
    (hr : ∀ o, o.task ≠ t.id → (o ∈ s1.runningAgents ↔ o ∈ s2.runningAgents))
    (hw : s1.agentWaiters = s2.agentWaiters) (hg : s1.generation = s2.generation)
    (ha : s1.ownArchitect = s2.ownArchitect) (ht : ∀ u, u.id ≠ t.id → (u ∈ s1.tasks ↔ u ∈ s2.tasks))
    (hf : ∀ x, x ≠ t.id → firstWithId s1 x = firstWithId s2 x) : Busy s1 t ↔ Busy s2 t := by
  have hc := claimOf_congr ha
  have hv : ∀ w : AgentWaiter, w.task ≠ t.id → (WaitValid s1 w ↔ WaitValid s2 w) := by
    intro w hwt
    unfold WaitValid WaitWanted
    rw [hg, hf w.task hwt]
    simp only [hc]
  have hruns : ∀ a, RunsAs s1 t.id a ↔ RunsAs s2 t.id a := by
    intro a
    unfold RunsAs
    rw [hk]
    split
    · constructor
      · rintro ⟨o, ho, hne, hp⟩; exact ⟨o, (hr o hne).1 ho, hne, hp⟩
      · rintro ⟨o, ho, hne, hp⟩; exact ⟨o, (hr o hne).2 ho, hne, hp⟩
    · simp only [hc]
      constructor
      · rintro ⟨u, hu, h1, hne, hp⟩; exact ⟨u, (ht u hne).1 hu, h1, hne, hp⟩
      · rintro ⟨u, hu, h1, hne, hp⟩; exact ⟨u, (ht u hne).2 hu, h1, hne, hp⟩
  have hwaits : ∀ a, WaitsAs s1 t.id a ↔ WaitsAs s2 t.id a := by
    intro a
    unfold WaitsAs
    rw [hk, hw, hg]
    split
    · constructor
      · rintro ⟨w, hw', hne, h1, h2, h3, h4⟩; exact ⟨w, hw', hne, h1, h2, (hv w hne).1 h3, h4⟩
      · rintro ⟨w, hw', hne, h1, h2, h3, h4⟩; exact ⟨w, hw', hne, h1, h2, (hv w hne).2 h3, h4⟩
    · simp only [hc]
      constructor
      · rintro ⟨u, hu, hne, hp⟩; exact ⟨u, (ht u hne).1 hu, hne, hp⟩
      · rintro ⟨u, hu, hne, hp⟩; exact ⟨u, (ht u hne).2 hu, hne, hp⟩
  unfold Busy
  rw [hruns, hwaits]

/-- `Busy` reads, of the task, only its id, its place and its line. -/
theorem busy_task_congr (s : State) {t u : Task} (hid : t.id = u.id) (hat : t.«at» = u.«at») (hl : t.line = u.line) :
    Busy s t ↔ Busy s u := by
  have hs : stepAt t t.«at» = stepAt u u.«at» := by rw [hat]; exact stepAt_congr hl _
  unfold Busy
  rw [hid, hs]

/-- The agent of a step is busy for a task written at its index after the common start exactly where it is busy
in the state the step began from: the start forgets only the task's own running agent. -/
theorem busy_prefix (s : State) (at_ : Core.Time) (T : Task) (ti : Nat) (hti : ti < s.tasks.length)
    (hT : s.tasks.getD ti default = T) (u t : Task) (hu : u.id = T.id) (htT : t.id = T.id) :
    Busy { (prefixOf s at_ T).s with tasks := putTask (prefixOf s at_ T).s.tasks ti u } t ↔ Busy s t := by
  obtain ⟨ow, L, ms, ra, hP, -, h1, h2⟩ := prefix_eq s at_ T
  rw [hP]
  refine busy_congr t rfl (fun o ho => ⟨fun h => h1 o h, fun h => h2 o h (htT ▸ ho)⟩) rfl rfl rfl
    (fun v hv => ⟨fun h => ?_, fun h => ?_⟩) (fun x hx => ?_)
  · rcases mem_set_cases h with rfl | h
    · exact absurd (hu.trans htT.symm) hv
    · exact h
  · obtain ⟨m, hm, rfl⟩ := List.mem_iff_getElem.mp h
    have hne : m ≠ ti := by
      rintro rfl
      apply hv
      rw [htT, ← hT]
      simp [List.getD_eq_getElem?_getD, hm]
    exact List.mem_iff_getElem.mpr ⟨m, by simpa [putTask] using hm, by simp [putTask, List.getElem_set_ne (Ne.symm hne)]⟩
  · unfold firstWithId
    show (putTask s.tasks ti u).find? _ = s.tasks.find? _
    exact find?_set_ne (by simp [hu, ← htT, Ne.symm hx]) (by rw [hT]; simp [← htT, Ne.symm hx])

/-! ## What the return's tail keeps of a start and its agent's wait -/

/-- A loop that returns at the first element that `p` passes, with its position. -/
theorem forIn_first {α β : Type} [Inhabited α] (p : α → Bool) (g : α → Nat → β)
    (f : α → Option β × Nat → Id (ForInStep (Option β × Nat)))
    (hf : ∀ a s, f a s = if p a = true then ForInStep.done (some (g a s.2), s.2) else ForInStep.yield (none, s.2 + 1)) :
    ∀ (xs : List α) (i : Nat), (forIn (m := Id) xs ((none : Option β), i) f) =
      match xs.findIdx? p with
      | some j => (some (g (xs.getD j default) (j + i)), j + i)
      | none => (none, xs.length + i)
  | [], i => by simp; rfl
  | x :: xs, i => by
    rw [List.forIn_cons, hf]
    by_cases hp : p x = true
    · simp [hp, List.findIdx?_cons]
      rfl
    · simp only [hp, Bool.false_eq_true, ↓reduceIte]
      show (forIn (m := Id) xs ((none : Option β), i + 1) f) = _
      rw [forIn_first p g f hf xs (i + 1)]
      simp only [List.findIdx?_cons, hp, Bool.false_eq_true, ↓reduceIte]
      cases h : xs.findIdx? p with
      | none =>
        simp only [Option.map_none, List.length_cons]
        rw [show xs.length + (i + 1) = xs.length + 1 + i by omega]
      | some j =>
        simp only [Option.map_some, List.getD_cons_succ]
        rw [show j + (i + 1) = j + 1 + i by omega]

/-- The agent wait at `j` holds a fresh start. -/
def markWaiterAt (st : Stepping) (j : Nat) : Stepping :=
  { st with s.agentWaiters := st.s.agentWaiters.set j { st.s.agentWaiters.getD j default with start.fresh := true } }

theorem setAgentWaitFresh_find (st : Stepping) (ep : Core.EffectID) :
    setAgentWaitFresh st ep = ((st.s.agentWaiters.findIdx? (·.episode == ep)).map (markWaiterAt st)).getD st := by
  unfold setAgentWaitFresh
  simp only [Id.run]
  rw [forIn_first (fun w => w.episode == ep)
    (fun w i => ({ st with s.agentWaiters := st.s.agentWaiters.set i { w with start.fresh := true } } : Stepping))]
  · cases h : st.s.agentWaiters.findIdx? (·.episode == ep) <;> rfl
  · intro a s; rfl

/-- `setAgentWaitFresh` marks at most one waiter's start fresh and writes nothing else. -/
theorem setAgentWaitFresh_cases (st : Stepping) (ep : Core.EffectID) :
    setAgentWaitFresh st ep = st ∨ ∃ j, j < st.s.agentWaiters.length ∧ setAgentWaitFresh st ep = markWaiterAt st j := by
  rw [setAgentWaitFresh_find]
  cases h : st.s.agentWaiters.findIdx? (·.episode == ep) with
  | none => exact Or.inl rfl
  | some j => exact Or.inr ⟨j, (List.findIdx?_eq_some_iff_getElem.mp h).1, rfl⟩

/-- Two waits that differ at most in whether their start is fresh. -/
def SameWait (w w' : AgentWaiter) : Prop :=
  w'.task = w.task ∧ w'.episode = w.episode ∧ w'.start = { w.start with fresh := w'.start.fresh }

theorem sameWait_refl (w : AgentWaiter) : SameWait w w := ⟨rfl, rfl, rfl⟩

/-- Two effects that differ at most in whether their start is fresh. -/
def SameStart (x y : Effect) : Prop :=
  y.id = x.id ∧ y.kind = x.kind ∧ y.owe = { x.owe with fresh := y.owe.fresh }

theorem sameStart_refl (x : Effect) : SameStart x x := ⟨rfl, rfl, rfl⟩

theorem set_fresh_keeps {α : Type} [Inhabited α] (R : α → α → Prop) (hR : ∀ x, R x x) (l : List α) (j : Nat)
    (f : α → α) (hf : ∀ x, R x (f x)) : ∀ x ∈ l, ∃ y ∈ l.set j (f (l.getD j default)), R x y := by
  intro x hx
  obtain ⟨m, hm, rfl⟩ := List.mem_iff_getElem.mp hx
  by_cases hmj : m = j
  · subst hmj
    refine ⟨f (l.getD m default), List.mem_iff_getElem.mpr ⟨m, by simpa using hm, by simp⟩, ?_⟩
    have : l.getD m default = l[m] := by simp [List.getD_eq_getElem?_getD, hm]
    rw [this]
    exact hf _
  · exact ⟨l[m], List.mem_iff_getElem.mpr ⟨m, by simpa using hm, by simp [List.getElem_set_ne (Ne.symm hmj)]⟩,
      hR _⟩

theorem set_fresh_from {α : Type} [Inhabited α] (R : α → α → Prop) (hR : ∀ x, R x x) (l : List α) (j : Nat)
    (f : α → α) (hf : ∀ x, R x (f x)) : ∀ y ∈ l.set j (f (l.getD j default)), ∃ x ∈ l, R x y := by
  intro y hy
  rcases List.mem_or_eq_of_mem_set hy with hy | rfl
  · exact ⟨y, hy, hR y⟩
  · by_cases hj : j < l.length
    · exact ⟨l.getD j default, by simp [List.getD_eq_getElem?_getD, hj], hf _⟩
    · rw [List.set_eq_of_length_le (by omega)] at hy
      exact ⟨_, hy, hR _⟩

/-- Marking a rerun's start fresh changes only `owe.fresh` of one effect, `start.fresh` of one waiter, and the
wait on open children. -/
theorem markFresh_keeps (st : Stepping) (owed : Nat) (id : String) :
    (∀ x ∈ st.effects, ∃ y ∈ (markFresh st owed id).effects, SameStart x y) ∧
    (∀ w ∈ st.s.agentWaiters, ∃ w' ∈ (markFresh st owed id).s.agentWaiters, SameWait w w') ∧
    (∀ w' ∈ (markFresh st owed id).s.agentWaiters, ∃ w ∈ st.s.agentWaiters, SameWait w w') := by
  have hE : ∀ x ∈ st.effects, ∃ y ∈ (oweFreshFrom st.effects owed id).1, SameStart x y := by
    rcases oweFreshFrom_at st.effects owed id with h | ⟨j, -, h⟩
    · rw [h]; exact fun x hx => ⟨x, hx, sameStart_refl x⟩
    · rw [h]
      exact set_fresh_keeps SameStart sameStart_refl _ j (fun x => { x with owe.fresh := true })
        (fun x => ⟨rfl, rfl, rfl⟩)
  have hW : ∀ (x : Stepping) (ep : Core.EffectID),
      (∀ w ∈ x.s.agentWaiters, ∃ w' ∈ (setAgentWaitFresh x ep).s.agentWaiters, SameWait w w') ∧
      (∀ w' ∈ (setAgentWaitFresh x ep).s.agentWaiters, ∃ w ∈ x.s.agentWaiters, SameWait w w') := by
    intro x ep
    rcases setAgentWaitFresh_cases x ep with h | ⟨j, -, h⟩
    · rw [h]; exact ⟨fun w hw => ⟨w, hw, sameWait_refl w⟩, fun w hw => ⟨w, hw, sameWait_refl w⟩⟩
    · rw [h]
      unfold markWaiterAt
      exact ⟨set_fresh_keeps SameWait sameWait_refl _ j (fun w => { w with start.fresh := true })
          (fun w => ⟨rfl, rfl, rfl⟩),
        set_fresh_from SameWait sameWait_refl _ j (fun w => { w with start.fresh := true }) (fun w => ⟨rfl, rfl, rfl⟩)⟩
  unfold markFresh
  dsimp only
  generalize oweFreshFrom st.effects owed id = r at hE
  obtain ⟨effects, waited, held⟩ := r
  dsimp only at hE ⊢
  have hC : ∀ x : Stepping, (setChildrenWaitFresh x id).effects = x.effects ∧
      (setChildrenWaitFresh x id).s.agentWaiters = x.s.agentWaiters := by
    intro x; unfold setChildrenWaitFresh; split <;> exact ⟨rfl, rfl⟩
  cases waited with
  | none =>
    cases held
    · exact ⟨hE, fun w hw => ⟨w, hw, sameWait_refl w⟩, fun w hw => ⟨w, hw, sameWait_refl w⟩⟩
    · simp only [↓reduceIte]
      rw [(hC _).1, (hC _).2]
      exact ⟨hE, fun w hw => ⟨w, hw, sameWait_refl w⟩, fun w hw => ⟨w, hw, sameWait_refl w⟩⟩
  | some ep =>
    obtain ⟨ws, hws⟩ := setAgentWaitFresh_eq { st with effects := effects } ep
    have hW' := hW { st with effects := effects } ep
    cases held
    · simp only [Bool.false_eq_true, ↓reduceIte]
      refine ⟨?_, hW'.1, hW'.2⟩
      rw [hws]
      exact hE
    · simp only [↓reduceIte]
      rw [(hC _).1, (hC _).2]
      refine ⟨?_, hW'.1, hW'.2⟩
      rw [hws]
      exact hE

theorem tellsLoop_waiters (tells : List Effect) (x : Stepping) :
    (tellsLoop tells x).s.agentWaiters = x.s.agentWaiters ∧ x.effects <+: (tellsLoop tells x).effects := by
  obtain ⟨T, hT, -⟩ := tellsLoop_added tells x
  refine ⟨?_, ⟨T, hT.symm⟩⟩
  unfold tellsLoop
  exact forIn_inv_mem (β := Stepping) tells x _ (fun r => r.s.agentWaiters = x.s.agentWaiters) rfl
    (fun e _ r hr => hr)

/-- A return's tail after its entry keeps each start up to its freshness and each agent's wait up to the freshness of
its start, and adds no wait. -/
theorem rerunTail_keeps (E : Stepping) (owed : Nat) (id : String) (t : Task) (again : Bool) (tells : List Effect) :
    (∀ x ∈ E.effects, ∃ y ∈ (rerunTail E owed id t again tells).effects, SameStart x y) ∧
    (∀ w ∈ E.s.agentWaiters, ∃ w' ∈ (rerunTail E owed id t again tells).s.agentWaiters, SameWait w w') ∧
    (∀ w' ∈ (rerunTail E owed id t again tells).s.agentWaiters, ∃ w ∈ E.s.agentWaiters, SameWait w w') := by
  unfold rerunTail
  obtain ⟨hw, ⟨T, hT⟩⟩ := tellsLoop_waiters (tells ++ (rerunTells E.s t again).2)
    (if (rerunTells E.s t again).1 = true then markFresh E owed id else E)
  rw [hw, ← hT]
  split
  · obtain ⟨h1, h2, h3⟩ := markFresh_keeps E owed id
    exact ⟨fun x hx => by obtain ⟨y, hy, hs⟩ := h1 x hx; exact ⟨y, List.mem_append_left _ hy, hs⟩, h2, h3⟩
  · exact ⟨fun x hx => ⟨x, List.mem_append_left _ hx, sameStart_refl x⟩, fun w hw => ⟨w, hw, sameWait_refl w⟩,
      fun w hw => ⟨w, hw, sameWait_refl w⟩⟩

theorem endOpenRuns_waiters (st : Stepping) (id : String) (place target : Int64) :
    (endOpenRuns st id place target).s.agentWaiters = st.s.agentWaiters := by
  have h := (endOpenRuns_spec st id place target).1
  unfold SameBut at h
  have h' := congrArg State.agentWaiters h
  exact h'

/-! ## The task that implements -/

/-- In the arm of a task that implements, the task stands at its first implementation step, running, its Pass
raised, its passed head cleared, a round counted and its run again counted where that step is its own place
(design row 4), the return recorded (its head and failing checks; LEGION, 00:01Z), and keeps every other field;
where the agent of its step's claim is busy, it waits for the agent,
its start is an `await_agent` and a wait of it holds that start (its episode is the start's id); otherwise it waits
for nothing, its start is an `owe_task` with the role's next entry, and no wait of it is stored. -/
theorem impl_exact (s : State) (at_ : Core.Time) (hf : HeadFailed) (hc : PlanContract s) (h : CurrentHead s hf)
    (himp : implements (named s hf) = true) :
    let out := branches s at_ hf
    let T := named s hf
    let T' := out.1.tasks.getD (taskIndex s.tasks hf.task).1 default
    let target := (returnPlace T 0).1
    { T' with «at» := T.«at», state := T.state, wait := T.wait, pass := T.pass, passedHead := T.passedHead,
              rounds := T.rounds, conflictRounds := T.conflictRounds, capTold := T.capTold, reruns := T.reruns,
              lastReturn := T.lastReturn } = T ∧
    T'.«at» = target ∧ T'.state = TaskRunning ∧ T'.pass = T.pass + 1 ∧ T'.passedHead = "" ∧
    T'.rounds = T.rounds + 1 ∧ T'.reruns = (if target = T.«at» then T.reruns + 1 else 0) ∧
    T'.lastReturn = { head := hf.head, failing := hf.failing } ∧
    (Busy s { T with «at» := target } → T'.wait = WaitAgent ∧
      ∃ e ∈ out.2, isStart T.id e = true ∧ e.kind = EffectAwaitAgent ∧
        ∃ w ∈ out.1.agentWaiters, w.task = T.id ∧ w.episode = e.id ∧ { w.start with fresh := e.owe.fresh } = e.owe) ∧
    (¬ Busy s { T with «at» := target } → T'.wait = "" ∧
      ∃ e ∈ out.2, isStart T.id e = true ∧ e.kind = EffectOweTask ∧
        e.owe.entry = nextEntry s (stepAt T target).1.role ∧ ∀ w ∈ out.1.agentWaiters, w.task ≠ T.id) := by
  simp only []
  obtain ⟨⟨hnd, hsteps, hN⟩, hfirst⟩ := hc
  obtain ⟨hti, hTid⟩ := taskIndex_mem h.1
  have hTmem : named s hf ∈ s.tasks := getD_mem hti
  have hret := returnsToStep_of_contract _ (hsteps _ hTmem) (hfirst _ hTmem) himp (hN _ hTmem) h.2.2.2.2.2
  obtain ⟨hPt, -, -⟩ := prefixOf_spec s at_ (named s hf)
  obtain ⟨hPr, hPe⟩ := prefix_runs s at_ (named s hf)
  generalize hTdef : named s hf = T at himp hret hTmem hPt hPr hPe ⊢
  generalize htidef : (taskIndex s.tasks hf.task).1 = ti at hti hTid ⊢
  have hTti : s.tasks.getD ti default = T := by rw [← hTdef, ← htidef]
  let P := prefixOf s at_ T
  let why := headFailedWords s.issue T.id hf
  let target := (returnPlace T 0).1
  let again := target == T.«at»
  let T1 : Task := { T with «at» := target, state := TaskRunning, wait := "", pass := T.pass + 1, passedHead := "",
                            reruns := if again = true then T.reruns + 1 else 0, lastReturn := returnOf hf }
  let ct := countRound P.s T1 (ownPull T) T.«at»
  obtain ⟨hcid, hcat, hcpass, hcrounds, hcline⟩ := countRound_key P.s T1 (ownPull T) T.«at»
  have hcf := countRound_frame P.s T1 (ownPull T) T.«at»
  let st1 : Stepping := { P with s.tasks := putTask P.s.tasks ti ct.1 }
  let E := enter st1 ct.1 true default why default
  let L := rerunTail E P.effects.length T.id ct.1 again ct.2
  let R := endOpenRuns L T.id T.«at» target
  have hout : branches s at_ hf = (R.s, R.effects) := by
    unfold branches
    simp only [hTti, htidef, himp, ↓reduceIte]
    exact implCode_eq P ti ct.1 ct.2 again T.id why T.«at» target
  rw [hout]
  have hs : stepAt ct.1 ct.1.«at» = stepAt T target := by
    rw [hcat, stepAt_congr hcline]; exact stepAt_congr rfl _
  obtain ⟨ha, hr, hm⟩ := target_phases T (hsteps T hTmem) (hN T hTmem) hret
  have hkl : ti < st1.s.tasks.length := by
    show ti < (putTask (prefixOf s at_ T).s.tasks ti ct.1).length
    rw [putTask, List.length_set, hPt]; exact hti
  have hids : st1.s.tasks.map (·.id) = P.s.tasks.map (·.id) := ids_put (by
    show ((prefixOf s at_ T).s.tasks.getD ti default).id = ct.1.id
    rw [hPt, hcid, hTti])
  have hkk : (taskIndex st1.s.tasks ct.1.id).1 = ti := by
    rw [taskIndex_of_ids _ hids, hcid]
    show (taskIndex (prefixOf s at_ T).s.tasks T.id).1 = ti
    rw [hPt, ← hTti, hTid, htidef]
  have hget : st1.s.tasks.getD ti default = ct.1 := by
    show (putTask (prefixOf s at_ T).s.tasks ti ct.1).getD ti default = ct.1
    rw [hPt]; exact putTask_getD_self hti
  obtain ⟨-, -, -, -, -, hB, hNB⟩ := enter_exact st1 ct.1 default why default ti hkk hkl hget
    (by rw [hs]; exact ha) (by rw [hs]; exact hr) (by rw [hs]; exact hm)
  have hnch := not_childrenHold_default st1.s ct.1
  have hbusy : Busy st1.s ct.1 ↔ Busy s { T with «at» := target } :=
    (busy_prefix s at_ T ti hti hTti ct.1 ct.1 hcid hcid).trans
      (busy_task_congr s (hcid.trans rfl) (hcat.trans rfl) (hcline.trans rfl))
  have hRt : R.s.tasks = E.s.tasks := (endOpenRuns_tasks L T.id T.«at» target).trans (rerunTail_tasks _ _ _ _ _ _)
  have hRw : R.s.agentWaiters = L.s.agentWaiters := endOpenRuns_waiters L T.id T.«at» target
  obtain ⟨hLe, hLw, hLw'⟩ := rerunTail_keeps E P.effects.length T.id ct.1 again ct.2
  have hRe : ∀ x ∈ L.effects, x ∈ R.effects := endOpenRuns_keeps L T.id T.«at» target
  -- the task written, by the cause
  have hT' : R.s.tasks.getD ti default = ct.1 ∨ R.s.tasks.getD ti default = { ct.1 with wait := WaitAgent } := by
    rw [hRt]
    by_cases hb : Busy st1.s ct.1
    · exact Or.inr (hB hnch hb).1
    · exact Or.inl (hNB hnch hb).1
  have hfields : ∀ U : Task, (U = ct.1 ∨ U = { ct.1 with wait := WaitAgent }) →
      { U with «at» := T.«at», state := T.state, wait := T.wait, pass := T.pass, passedHead := T.passedHead,
               rounds := T.rounds, conflictRounds := T.conflictRounds, capTold := T.capTold, reruns := T.reruns,
               lastReturn := T.lastReturn } = T ∧
      U.«at» = target ∧ U.state = TaskRunning ∧ U.pass = T.pass + 1 ∧ U.passedHead = "" ∧ U.rounds = T.rounds + 1 ∧
      U.reruns = (if target = T.«at» then T.reruns + 1 else 0) ∧ U.lastReturn = { head := hf.head, failing := hf.failing } := by
    intro U hU
    have hrr : (if again = true then T.reruns + 1 else 0) = (if target = T.«at» then T.reruns + 1 else 0) := by
      simp only [again, beq_iff_eq]
    rcases hU with rfl | rfl
    all_goals
      rw [hcf]
      refine ⟨rfl, rfl, rfl, rfl, rfl, ?_, hrr, rfl⟩
      show (countRound P.s T1 (ownPull T) T.«at»).1.rounds = T.rounds + 1
      exact hcrounds
  obtain ⟨f1, f2, f3, f4, f5, f6, f7, f8⟩ := hfields _ (hT'.imp id id)
  refine ⟨f1, f2, f3, f4, f5, f6, f7, f8, fun hb => ?_, fun hb => ?_⟩
  · have hb' := hbusy.mpr hb
    obtain ⟨hTk, ms, aa, op, tail, w, he, -, hak, haw, -, -, hw, hws, hwe, hwt, -⟩ := hB hnch hb'
    have hwT : R.s.tasks.getD ti default = { ct.1 with wait := WaitAgent } := by rw [hRt]; exact hTk
    refine ⟨by rw [hwT], ?_⟩
    have haE : aa ∈ E.effects := by rw [he]; simp
    obtain ⟨y, hy, hy1, hy2, hy3⟩ := hLe aa haE
    obtain ⟨w', hw', hw1, hw2, hw3⟩ := hLw w hw
    have htask : y.owe.task = T.id := by
      rw [hy3]
      show aa.owe.task = T.id
      rw [haw]
      exact hcid
    refine ⟨y, hRe y hy, ?_, by rw [hy2, hak], w', by rw [hRw]; exact hw', by rw [hw1, hwt, hcid], by
      rw [hw2, hwe, hy1], ?_⟩
    · unfold isStart
      rw [hy2, hak, htask]
      simp
    · rw [hw3, hws, hy3]
  · have hb' : ¬ Busy st1.s ct.1 := fun h => hb (hbusy.mp h)
    obtain ⟨hTk, ms, ot, op, tail, he, -, hok, how, -, -, hwf, -⟩ := hNB hnch hb'
    have hwT : R.s.tasks.getD ti default = ct.1 := by rw [hRt]; exact hTk
    refine ⟨by rw [hwT]; rw [hcf], ?_⟩
    have hoE : ot ∈ E.effects := by rw [he]; simp
    obtain ⟨y, hy, hy1, hy2, hy3⟩ := hLe ot hoE
    have hyo : y.owe.task = T.id ∧ y.owe.entry = nextEntry s (stepAt T target).1.role := by
      rw [hy3]
      show ot.owe.task = T.id ∧ ot.owe.entry = _
      rw [how]
      refine ⟨hcid, ?_⟩
      show nextEntry st1.s (stepAt ct.1 ct.1.«at»).1.role = _
      rw [hs]
      unfold nextEntry
      show max (highestEntry (prefixOf s at_ T).s.runs _) (roleEntry (prefixOf s at_ T).s.entries _) + 1 = _
      rw [hPr, hPe]
    refine ⟨y, hRe y hy, ?_, by rw [hy2, hok], hyo.2, fun w' hw' => ?_⟩
    · unfold isStart
      rw [hy2, hok, hyo.1]
      simp
    · rw [hRw] at hw'
      obtain ⟨w, hw, hw1, -, -⟩ := hLw' w' hw'
      rw [hwf] at hw
      have hne := (List.mem_filter.mp hw).2
      rw [hw1]
      intro heq
      have hct : ct.1.id = T.id := hcid
      rw [hct, heq] at hne
      simp at hne


/-- The start the implementing arm owes, counted: one of the task, none of another, each carrying the spec of
its return to its first implementation step. -/
theorem impl_start (s : State) (at_ : Core.Time) (hf : HeadFailed) (hc : PlanContract s) (h : CurrentHead s hf)
    (himp : implements (named s hf) = true) :
    let out := branches s at_ hf
    let T := named s hf
    (∀ i, countStarts i out.2 = one T.id i) ∧
    out.2.countP (wrongStart (specOf s { T with «at» := (returnPlace T 0).1 } default
      (headFailedWords s.issue T.id hf))) = 0 := by
  simp only []
  obtain ⟨⟨hnd, hsteps, hN⟩, hfirst⟩ := hc
  obtain ⟨hti, hTid⟩ := taskIndex_mem h.1
  have hTmem : named s hf ∈ s.tasks := getD_mem hti
  have hret := returnsToStep_of_contract _ (hsteps _ hTmem) (hfirst _ hTmem) himp (hN _ hTmem) h.2.2.2.2.2
  obtain ⟨hPt, -, hPs⟩ := prefixOf_spec s at_ (named s hf)
  obtain ⟨hPr, hPe⟩ := prefix_runs s at_ (named s hf)
  generalize hTdef : named s hf = T at himp hret hTmem hPt hPs hPr hPe ⊢
  generalize htidef : (taskIndex s.tasks hf.task).1 = ti at hti hTid ⊢
  have hTti : s.tasks.getD ti default = T := by rw [← hTdef, ← htidef]
  let P := prefixOf s at_ T
  let why := headFailedWords s.issue T.id hf
  let target := (returnPlace T 0).1
  let again := target == T.«at»
  let T1 : Task := { T with «at» := target, state := TaskRunning, wait := "", pass := T.pass + 1, passedHead := "",
                            reruns := if again = true then T.reruns + 1 else 0, lastReturn := returnOf hf }
  let ct := countRound P.s T1 (ownPull T) T.«at»
  obtain ⟨hcid, hcat, -, -, hcline⟩ := countRound_key P.s T1 (ownPull T) T.«at»
  have hq : Quiet ct.2 := countRound_tells P.s T1 (ownPull T) T.«at»
  let st1 : Stepping := { P with s.tasks := putTask P.s.tasks ti ct.1 }
  let E := enter st1 ct.1 true default why default
  let L := rerunTail E P.effects.length T.id ct.1 again ct.2
  let R := endOpenRuns L T.id T.«at» target
  have hout : branches s at_ hf = (R.s, R.effects) := by
    unfold branches
    simp only [hTti, htidef, himp, ↓reduceIte]
    exact implCode_eq P ti ct.1 ct.2 again T.id why T.«at» target
  rw [hout]
  have hs : stepAt ct.1 ct.1.«at» = stepAt T target := by
    rw [hcat, stepAt_congr hcline]; exact stepAt_congr rfl _
  obtain ⟨ha, hr, hm⟩ := target_phases T (hsteps T hTmem) (hN T hTmem) hret
  have hids : st1.s.tasks.map (·.id) = P.s.tasks.map (·.id) := ids_put (by
    show ((prefixOf s at_ T).s.tasks.getD ti default).id = ct.1.id
    rw [hPt, hcid, hTti])
  have hkk : (taskIndex st1.s.tasks ct.1.id).1 = ti := by
    rw [taskIndex_of_ids _ hids, hcid]
    show (taskIndex (prefixOf s at_ T).s.tasks T.id).1 = ti
    rw [hPt, ← hTti, hTid, htidef]
  have hget : st1.s.tasks.getD ti default = ct.1 := by
    show (putTask (prefixOf s at_ T).s.tasks ti ct.1).getD ti default = ct.1
    rw [hPt]; exact putTask_getD_self hti
  have hk : key ct.1 = key (st1.s.tasks.getD (taskIndex st1.s.tasks ct.1.id).1 default) := by rw [hkk, hget]
  have ha' : (stepAt ct.1 ct.1.«at»).1.phase ≠ Accepting := by rw [hs]; exact ha
  have hr' : (stepAt ct.1 ct.1.«at»).1.phase ≠ Retro := by rw [hs]; exact hr
  have hm' : (stepAt ct.1 ct.1.«at»).1.phase ≠ Merging := by rw [hs]; exact hm
  have hspec : specOf s { T with «at» := target } default why = specOf st1.s ct.1 default why := by
    unfold specOf nextEntry
    rw [show st1.s.runs = s.runs from hPr, show st1.s.entries = s.entries from hPe, hcid, hcat,
      stepAt_congr (show ct.1.line = ({ T with «at» := target } : Task).line from hcline)]
  refine ⟨fun i => ?_, ?_⟩
  · show starts i R = one T.id i
    rw [show starts i R = starts i L from endOpenRuns_count (isStart i) (end_not_start i) L T.id T.«at» target]
    have h1 := starts_enter_exact i st1 ct.1 true default why default hk ha' hr' hm'
    have h2 := (rerunTail_spec (isStart i) (fun e h => quiet_start i h) (isStart_fresh i) E P.effects.length T.id
      ct.1 again ct.2 hq).2
    simp only [starts] at h1 h2 ⊢
    rw [h2, h1, hcid]
    have h0 : count (isStart i) st1 = 0 := hPs i
    rw [h0, Nat.zero_add]
  · rw [hspec]
    show count (wrongStart (specOf st1.s ct.1 default why)) R = 0
    rw [endOpenRuns_count _ (fun e he => by simp [wrongStart, end_not_start _ e he]) L T.id T.«at» target]
    have h1 := wrong_enter st1 ct.1 default why default hk ha' hr' hm'
    have h2 := (rerunTail_spec (wrongStart (specOf st1.s ct.1 default why)) (fun e h => quiet_wrong _ h) (fun _ => rfl)
      E P.effects.length T.id ct.1 again ct.2 hq).2
    rw [h2, h1]
    have h4 : count (wrongStart (specOf st1.s ct.1 default why)) st1 ≤ starts (specOf st1.s ct.1 default why).task st1 :=
      List.countP_mono_left fun e _ he => by simp only [wrongStart, Bool.and_eq_true] at he; exact he.1
    have h5 : starts (specOf st1.s ct.1 default why).task st1 = 0 := hPs _
    omega

/-! ## The cancel -/

set_option maxHeartbeats 1000000 in
/-- The cancel arm, exactly: the defect is recorded where it does not already wait for its next change, and then
waits; the cancel names the same defect; the task is cancelled with no wait, no passed head and no join, and keeps
every other field. -/
theorem cancel_exact (s : State) (at_ : Core.Time) (hf : HeadFailed) (h : CurrentHead s hf)
    (himp : implements (named s hf) = false)
    (hall : ∀ x ∈ implementationInputs s.tasks (named s hf), OnMain (taskOf s.tasks x).1) :
    let out := branches s at_ hf
    let d := cancelDefect s hf
    (out.2.filter (fun e => e.kind = EffectRecordDefect)).map (·.defect) = (if d ∈ s.openDefects then [] else [d]) ∧
    out.1.openDefects = (if d ∈ s.openDefects then s.openDefects else s.openDefects ++ [d]) ∧
    (out.2.filter (fun e => e.kind = EffectCancelTask)).map (·.defect) = [d] ∧
    out.1.tasks.getD (taskIndex s.tasks hf.task).1 default =
      { named s hf with state := TaskCancelled, wait := "", passedHead := "", joinedHead := "", joinedInputs := [] } := by
  simp only []
  obtain ⟨hti, -⟩ := taskIndex_mem h.1
  obtain ⟨ow, Lst, ms, ra, hP, hms, -, -⟩ := prefix_eq s at_ (named s hf)
  have hallb : ((implementationInputs s.tasks (named s hf)).all fun id => onMain (taskOf s.tasks id).1) = true :=
    List.all_eq_true.mpr hall
  unfold cancelDefect
  generalize hTdef : named s hf = T at himp hallb hP ⊢
  generalize htidef : (taskIndex s.tasks hf.task).1 = ti at hti ⊢
  have hTti : s.tasks.getD ti default = T := by rw [← hTdef, ← htidef]
  let P := prefixOf s at_ T
  let d : Defect := { task := T.id, place := T.«at», why := headFailedDefectWords s.issue T.id hf }
  let cancelled := { T with state := TaskCancelled, wait := "", passedHead := "", joinedHead := "", joinedInputs := [] }
  let ce : Effect := { (default : Effect) with kind := EffectCancelTask, defect := d }
  let P2 := (emit { recordDefect P d with s.tasks := putTask (recordDefect P d).s.tasks ti cancelled } ce).2
  let R := endOpenRuns P2 T.id T.«at» 0
  have hout : branches s at_ hf = (R.s, R.effects) := by
    unfold branches
    simp only [hTti, htidef, himp, hallb, Bool.false_eq_true, ↓reduceIte]
    rfl
  rw [hout]
  obtain ⟨hsame, -, l, hl, -, hlk⟩ := endOpenRuns_spec P2 T.id T.«at» 0
  unfold SameBut at hsame
  have hRd : R.s.openDefects = (recordDefect P d).s.openDefects := by
    have h' := congrArg State.openDefects hsame
    exact h'
  have hRt : R.s.tasks = putTask (recordDefect P d).s.tasks ti cancelled := by
    have h' := congrArg State.tasks hsame
    exact h'
  have hPe : P.effects = ms := by show (prefixOf s at_ T).effects = ms; rw [hP]
  have hPd : P.s.openDefects = s.openDefects := by show (prefixOf s at_ T).s.openDefects = _; rw [hP]
  have hPt : P.s.tasks = s.tasks := by show (prefixOf s at_ T).s.tasks = _; rw [hP]
  have hRe : R.effects = (recordDefect P d).effects ++ [{ ce with id := (recordDefect P d).s.lastEffect + 1 }] ++ l := hl
  have hlD : l.filter (fun e => e.kind = EffectRecordDefect) = [] :=
    List.filter_eq_nil_iff.mpr fun e he => by simp [hlk e he, EffectEndStep, EffectRecordDefect]
  have hlC : l.filter (fun e => e.kind = EffectCancelTask) = [] :=
    List.filter_eq_nil_iff.mpr fun e he => by simp [hlk e he, EffectEndStep, EffectCancelTask]
  have hmD : ms.filter (fun e => e.kind = EffectRecordDefect) = [] :=
    List.filter_eq_nil_iff.mpr fun e he => by simp [hms e he, EffectMoot, EffectRecordDefect]
  have hmC : ms.filter (fun e => e.kind = EffectCancelTask) = [] :=
    List.filter_eq_nil_iff.mpr fun e he => by simp [hms e he, EffectMoot, EffectCancelTask]
  have hcD : ([{ ce with id := (recordDefect P d).s.lastEffect + 1 }] : List Effect).filter
      (fun e => e.kind = EffectRecordDefect) = [] := by simp [ce, EffectCancelTask, EffectRecordDefect]
  have hcC : ([{ ce with id := (recordDefect P d).s.lastEffect + 1 }] : List Effect).filter
      (fun e => e.kind = EffectCancelTask) = [{ ce with id := (recordDefect P d).s.lastEffect + 1 }] := by simp [ce]
  have hlen : ti < (recordDefect P d).s.tasks.length := by rw [recordDefect_tasks, hPt]; exact hti
  refine ⟨?_, ?_, ?_, by rw [hRt, putTask_getD_self hlen]⟩
  · rw [hRe, List.filter_append, List.filter_append, hlD, hcD, List.append_nil, List.append_nil]
    rcases recordDefect_cases P d with ⟨hd, h1⟩ | ⟨hd, h1⟩
    · have hd' : ({ task := T.id, place := T.«at», why := headFailedDefectWords s.issue T.id hf } : Defect) ∈
          s.openDefects := hPd ▸ hd
      rw [h1, hPe, hmD, ite_eq_left hd']
      rfl
    · have hd' : ({ task := T.id, place := T.«at», why := headFailedDefectWords s.issue T.id hf } : Defect) ∉
          s.openDefects := hPd ▸ hd
      rw [h1, ite_eq_right hd']
      show ((P.effects ++ [{ defectEffect d with id := P.s.lastEffect + 1 }]).filter _).map _ = _
      rw [List.filter_append, hPe, hmD]
      simp [d, EffectRecordDefect]
  · rw [hRd]
    rcases recordDefect_cases P d with ⟨hd, h1⟩ | ⟨hd, h1⟩
    · have hd' : ({ task := T.id, place := T.«at», why := headFailedDefectWords s.issue T.id hf } : Defect) ∈
          s.openDefects := hPd ▸ hd
      rw [h1, ite_eq_left hd', hPd]
    · have hd' : ({ task := T.id, place := T.«at», why := headFailedDefectWords s.issue T.id hf } : Defect) ∉
          s.openDefects := hPd ▸ hd
      rw [h1, ite_eq_right hd']
      show P.s.openDefects ++ [d] = _
      rw [hPd]
  · rw [hRe, List.filter_append, List.filter_append, hlC, hcC, List.append_nil]
    have hrC : (recordDefect P d).effects.filter (fun e => e.kind = EffectCancelTask) = [] := by
      rcases recordDefect_cases P d with ⟨-, h1⟩ | ⟨-, h1⟩
      · rw [h1, hPe, hmC]
      · rw [h1]
        show (P.effects ++ [{ defectEffect d with id := P.s.lastEffect + 1 }]).filter _ = []
        rw [List.filter_append, hPe, hmC]
        simp [EffectRecordDefect, EffectCancelTask]
    rw [hrC]
    rfl

/-! ## Each owed or held start opened as doc.go words it -/

theorem opensSince_upd {issue owner : String} {pre : List Effect} {st : Stepping} (s' : State)
    (hi : s'.issue = st.s.issue) (ho : s'.owner = st.s.owner) (h : OpensSince issue owner pre st) :
    OpensSince issue owner pre { st with s := s' } :=
  ⟨hi.trans h.1, ho.trans h.2.1, h.2.2⟩

theorem opensSince_markFresh {issue owner : String} (st : Stepping) (owed : Nat) (id : String)
    (h : OpensSince issue owner [] st) : OpensSince issue owner [] (markFresh st owed id) := by
  obtain ⟨ws, cw, hm⟩ := markFresh_eq st owed id
  rw [hm]
  obtain ⟨hi, ho, m, hmm, hr⟩ := h
  refine ⟨hi, ho, (oweFreshFrom st.effects owed id).1, rfl, ?_⟩
  rw [List.nil_append] at hmm
  rcases oweFreshFrom_at st.effects owed id with h1 | ⟨j, -, h1⟩
  · rw [h1, hmm]; exact hr
  · rw [h1, hmm]
    refine opensRight_set _ _ _ _ _ hr ?_
    intro y hy
    rw [List.getD_eq_getElem?_getD, hy]
    exact ⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl⟩

theorem opensSince_rerunTail {issue owner : String} (E : Stepping) (owed : Nat) (id : String) (t : Task)
    (again : Bool) (tells : List Effect) (hq : Quiet tells) (h : OpensSince issue owner [] E) :
    OpensSince issue owner [] (rerunTail E owed id t again tells) := by
  have hQ : Quiet (tells ++ (rerunTells E.s t again).2) := fun e he => by
    rcases List.mem_append.mp he with he | he
    · exact hq e he
    · exact rerunTells_quiet E.s t again e he
  unfold rerunTail
  refine opensSince_tellsLoop _ hQ _ ?_
  split
  · exact opensSince_markFresh E owed id h
  · exact h

theorem opensPast_append_quiet {issue owner : String} {pre : List Effect} :
    ∀ (l m : List Effect), (∀ e ∈ l, ¬(e.kind = EffectOweTask ∨ e.kind = EffectAwaitAgent)) →
      OpensPast issue owner pre m → OpensPast issue owner pre (m ++ l)
  | [], m, _, h => by simpa using h
  | e :: l, m, hl, h => by
    rw [show m ++ e :: l = (m ++ [e]) ++ l by simp]
    exact opensPast_append_quiet l (m ++ [e]) (fun x hx => hl x (List.mem_cons_of_mem _ hx))
      (opensPast_append e h (hl e List.mem_cons_self))

theorem opensSince_endOpenRuns {issue owner : String} {pre : List Effect} (st : Stepping) (id : String)
    (place target : Int64) (h : OpensSince issue owner pre st) :
    OpensSince issue owner pre (endOpenRuns st id place target) := by
  obtain ⟨hsame, -, l, hl, -, hlk⟩ := endOpenRuns_spec st id place target
  unfold SameBut at hsame
  refine ⟨(congrArg State.issue hsame).trans h.1, (congrArg State.owner hsame).trans h.2.1, ?_⟩
  rw [hl]
  exact opensPast_append_quiet l _ (fun e he => by
    rw [hlk e he]; simp [EffectEndStep, EffectOweTask, EffectAwaitAgent]) h.2.2

theorem opensSince_inputTail {issue owner : String} (st : Stepping) (id : String) (input : Task)
    (tells : List Effect) (why : FailedInput) (carried : Handoff) (reason : String) (hq : Quiet tells)
    (h : OpensSince issue owner [] st) : OpensSince issue owner [] (inputTail st id input tells why carried reason) := by
  let st1 : Stepping := { st with s.tasks := putTask st.s.tasks (taskIndex st.s.tasks id).1 input }
  let st2 := enter st1 input true carried reason default
  let st3 : Stepping := { st2 with effects := oweFailedFrom st2.effects st1.effects.length id why }
  have h2 : OpensSince issue owner [] st2 := opensSince_enter _ _ _ _ _ _ (opensSince_upd _ rfl rfl h)
  have h3 : OpensSince issue owner [] st3 := by
    obtain ⟨hi, ho, m, hm, hrm⟩ := h2
    refine ⟨hi, ho, oweFailedFrom st2.effects st1.effects.length id why, rfl, ?_⟩
    rw [hm, List.nil_append] at *
    exact opensRight_oweFailedFrom _ _ _ _ _ _ hrm
  let f : Effect → Stepping → Id (ForInStep Stepping) := fun e r =>
    if ((e.kind == EffectOweTask || e.kind == EffectAwaitAgent) && e.owe.task == id) = true then
      if (e.kind == EffectAwaitAgent) = true then pure (ForInStep.done (setAgentWaitFailure r e.id why))
      else pure (ForInStep.done r)
    else pure (ForInStep.yield r)
  have hloop : ∀ L : List Effect, OpensSince issue owner [] (Id.run (forIn L st3 f)) := by
    intro L
    refine forIn_inv (β := Stepping) L st3 f (fun r => OpensSince issue owner [] r) h3 ?_
    intro e r hr
    simp only [f]
    split
    · split
      · obtain ⟨ws, hws⟩ := setAgentWaitFailure_eq r e.id why
        show OpensSince issue owner [] (setAgentWaitFailure r e.id why)
        rw [hws]
        exact hr
      · exact hr
    · exact hr
  have hout : inputTail st id input tells why carried reason =
      Id.run (forIn tells (Id.run (forIn (st3.effects.drop st1.effects.length).reverse st3 f))
        fun e r => pure (ForInStep.yield (Workflow.emit r e).2)) := by
    simp only [inputTail, Id.run_bind, id_pure, id_run, id_bind]
    rfl
  rw [hout]
  exact opensSince_tellsLoop tells hq _ (hloop _)

theorem opensSince_returnInputs {issue owner : String} (st : Stepping) (ids : List String) (base : FailedInput)
    (round : Bool) (carried : Handoff) (reason : String) (h : OpensSince issue owner [] st) :
    OpensSince issue owner [] (returnInputs st ids base round carried reason) := by
  unfold returnInputs
  simp only [Id.run_bind, id_run]
  refine forIn_inv (β := Stepping) ids st _ (fun r => OpensSince issue owner [] r) h ?_
  intro x r hr
  split
  · exact hr
  · rw [returnInput_eq]
    refine opensSince_inputTail _ _ _ _ _ _ _ ?_ hr
    split
    · exact countRound_tells _ _ _ _
    · intro e he; cases he

theorem opensSince_recordDefect {issue owner : String} (st : Stepping) (d : Defect) (h : OpensSince issue owner [] st) :
    OpensSince issue owner [] (recordDefect st d) := by
  rcases recordDefect_cases st d with ⟨-, h1⟩ | ⟨-, h1⟩
  · rw [h1]; exact h
  · rw [h1]
    exact opensSince_upd _ rfl rfl (opensSince_emit _ _ (by simp [EffectRecordDefect, EffectOweTask, EffectAwaitAgent]) h)

/-- Every `owe_task` and `await_agent` of a `head_failed` past its guard is followed at once by the open doc.go
words for it (doc.go 302-307), whichever arm the event takes. -/
theorem branches_opens (s : State) (at_ : Core.Time) (hf : HeadFailed) :
    OpensRight s.issue s.owner (branches s at_ hf).2 := by
  have h0 : OpensSince s.issue s.owner [] { s := s, effects := [], «at» := at_ } := ⟨rfl, rfl, opensPast_refl _ _ _⟩
  have hP : OpensSince s.issue s.owner [] (prefixOf s at_ (named s hf)) :=
    opensSince_forget _ _ (opensSince_mootOwed _ _ _ h0)
  generalize hTdef : named s hf = T at hP
  have hTti : s.tasks.getD (taskIndex s.tasks hf.task).1 default = T := hTdef
  suffices hgen : ∀ R : Stepping, OpensSince s.issue s.owner [] R → OpensRight s.issue s.owner R.effects by
    unfold branches
    simp only [hTti]
    split
    · rw [implCode_eq]
      exact hgen _ (opensSince_endOpenRuns _ _ _ _ (opensSince_rerunTail _ _ _ _ _ _ (countRound_tells _ _ _ _)
        (opensSince_enter _ _ _ _ _ _ (opensSince_upd _ rfl rfl hP))))
    · split
      · exact hgen _ (opensSince_endOpenRuns _ _ _ _ (opensSince_emit _ _
          (by simp [EffectCancelTask, EffectOweTask, EffectAwaitAgent])
          (opensSince_upd _ rfl rfl (opensSince_recordDefect _ _ hP))))
      · exact hgen _ (opensSince_endOpenRuns _ _ _ _ (opensSince_returnInputs _ _ _ _ _ _
          (opensSince_upd _ rfl rfl hP)))
  intro R hR
  obtain ⟨-, -, m, hm, hr⟩ := hR
  rw [hm, List.nil_append]
  exact hr

end Workflow.Rows.HeadFailed
