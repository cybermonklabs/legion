import Cores.Workflow.StartOneDecider
import Cores.Workflow.C5Queue

/-!
# At most one live start per agent, over the loader's snapshot of the running steps

S2 of the one-decider plan (INFRA-3570): the engine hands the core every start it makes, and the core alone
decides whether the step's agent is free. `NoDoubleStart` (`StartOneDecider.lean`) bounds the starts one hand-off
makes of its own task. This module states the per-agent property: **no two live starts share an agent**, where a
live start is a task that runs at a step reserving an agent and either is not waiting for its agent or is owed a
start at its place by the core (`LiveTask`, `Reserves`, `OneLiveStartPerAgent`).

The core reads which agents are at work from one field, `State.runningAgents`, which the adapter loads at every
fact from the record's running steps (`corerun/workflowcore/load.go:99-107`: one `AgentOccupant` per
`record.RunningStep`, read by `record.Postgres.RunningSteps`, `record/store.go:1212`, from the plan rows alone:
`pods.RunningColumn`, every task in the state running or held whose `step_wait` is empty, in task id order). The
per-agent property holds only where that snapshot is whole, so the statement names it as a contract on the state
(`RunningSnapshot`):

- the state knows its running agents (`runningAgentsKnown`, which the loader sets);
- the occupants are in strictly ascending task order, one per task (the order of `RunningColumn`, `t.task`; the
  copy's `put` keeps a sorted list sorted, and finds a task's occupant only in one);
- every live start that reserves an agent has an occupant of its task, not held by its children, whose names are
  the agent that start runs as (`agentOf`: the line's planned agent, and the claim agent the task's own running step
  at its place is stored under, else the line's).

`handoff_keeps_one_live_start` proves that a hand-off keeps the contract and keeps the occupants apart
(`OccupantsApart`), so `OneLiveStartPerAgent` holds of every state a hand-off leaves when both hold of the input. The
merger's hand-off is one of them, with no premise on the start's phase and no contract on how many tasks a plan
merges: on this core a merge reserves no agent, as a merge and a step its owner works reserve none in Go (`Reserves`;
`agentBusyUnder`'s guard, `core/workflow/step.go:465`), so the hand-off finds the agent free and records no occupant,
and whether it owes the start, takes a merge already made (row 5's rule) or finds the merge in the issue's base, it
changes no other task's live start (`owes_merge_keeps`).

That is the guarantee's limit on this core: it says nothing of a merger's agent. Kernel-checked in `MergerHandOff`, a
merger agent is owed two starts at once, of two merges of one plan under one merger claim (`two_starts_owed`), and a
merger's start is owed while a non-merge start of the same agent is live (`owed_beside_live_start`). Plan validation
does not stop either: it counts the merging tasks of a plan (`manyMerges`, `plan/validate.go:860-864`), a rule the
several-merges work lifts, and lets a plan name one agent for a merge and for another step (`AgentOf`,
`plan/validate.go:850`). p-several-merges (#6115) strengthens the guarantee: there a merge reserves its merger's agent.

`snapshot_without_y_breaks` is the case the contract excludes, kernel-checked: y is owed its start, the snapshot
leaves y out, and the copy owes w a start under the same agent too.
-/

namespace Workflow

open AwaitAgentRepeat

set_option linter.unusedSimpArgs false

/-! ## The words -/

/-- A task's start is live: the task runs, its agent is not held by its children, and it waits for nothing, or the
core owes it a start at its place and role. "Waits for nothing" is the record's own reading of a running step:
`pods.RunningColumn` (`pods/pods.go:385`) lists a task in the state running or held only where its `step_wait` is
empty, so a task that waits for its agent, for a join or for an attestation is no running step, and the loader gives
it no occupant. -/
def LiveTask (s : State) (t : Task) : Prop :=
  t.state = TaskRunning ∧ t.agentHeldByChildren = false ∧
    (t.wait = "" ∨ ∃ o ∈ s.owed, o.task = t.id ∧ o.place = t.«at» ∧ o.role = (stepAt t t.«at»).1.role)

instance (s : State) (t : Task) : Decidable (LiveTask s t) := by unfold LiveTask; infer_instance

/-- The step a task stands at reserves an agent (`agentBusyUnder`'s guard): the task has an id and a claim, the step
stands, and it is neither the owner's nor a merge, nor an acceptance. An acceptance makes no start: the entry of an
accepting step puts its run and tells the owner, and emits no `owe_task` and reads no agent (`enter`'s accepting
branch, `Step.lean`; the architect accepts by `sign_off`, which `report` refuses as `ACCEPTANCE_IS_SIGN_OFF`). -/
def Reserves (s : State) (t : Task) : Prop :=
  t.id ≠ "" ∧ (stepAt t t.«at»).2 = true ∧ claimOf s t t.«at» ≠ "" ∧ (stepAt t t.«at»).1.owner = false ∧
    (stepAt t t.«at»).1.phase ≠ Merging ∧ (stepAt t t.«at»).1.phase ≠ Accepting

instance (s : State) (t : Task) : Decidable (Reserves s t) := by unfold Reserves; infer_instance

/-- The agent a start of `t`'s step runs as (`startIdentity`). -/
def agentOf (s : State) (t : Task) : AgentIdentity :=
  startIdentity s t (stepAt t t.«at»).1 (claimOf s t t.«at»)

/-- At most one live start per agent: two live starts of distinct tasks, each reserving an agent, never share one. -/
def OneLiveStartPerAgent (s : State) : Prop :=
  ∀ t ∈ s.tasks, ∀ u ∈ s.tasks, t.id ≠ u.id → LiveTask s t → Reserves s t → LiveTask s u → Reserves s u →
    agentsMatch (agentOf s t) (agentOf s u) = false

instance (s : State) : Decidable (OneLiveStartPerAgent s) := by unfold OneLiveStartPerAgent; infer_instance

/-- An occupant holds the agent `i` by its names. -/
def Occupies (a : AgentOccupant) (i : AgentIdentity) : Prop := a.agent = i.planned ∧ a.claimAgent = i.claim

instance (a : AgentOccupant) (i : AgentIdentity) : Decidable (Occupies a i) := by unfold Occupies; infer_instance

/-- The loader's contract on the state (`corerun/workflowcore/load.go:99-107`, `record/store.go:1212`): the running
agents are known, one occupant per task in ascending task order, and every live start that reserves an agent has an
occupant of its task, not held by its children, holding the agent that start runs as. -/
def RunningSnapshot (s : State) : Prop :=
  s.runningAgentsKnown = true ∧ s.runningAgents.Pairwise (fun a b => a.task < b.task) ∧
    ∀ t ∈ s.tasks, LiveTask s t → Reserves s t →
      ∃ a ∈ s.runningAgents, a.task = t.id ∧ a.childrenHeld = false ∧ Occupies a (agentOf s t)

instance (s : State) : Decidable (RunningSnapshot s) := by unfold RunningSnapshot; infer_instance

/-- Some task of `s` with the id `id` has a live start that reserves an agent. -/
def LiveId (s : State) (id : String) : Prop := ∃ t ∈ s.tasks, t.id = id ∧ LiveTask s t ∧ Reserves s t

instance (s : State) (id : String) : Decidable (LiveId s id) := by unfold LiveId; infer_instance

/-- The occupants of live starts are apart: two of distinct tasks, neither held by its children, share no agent. -/
def OccupantsApart (s : State) : Prop :=
  ∀ a ∈ s.runningAgents, ∀ b ∈ s.runningAgents, a.task ≠ b.task → a.childrenHeld = false →
    b.childrenHeld = false → LiveId s a.task → LiveId s b.task →
      agentsMatch ⟨a.agent, a.claimAgent⟩ ⟨b.agent, b.claimAgent⟩ = false

instance (s : State) : Decidable (OccupantsApart s) := by unfold OccupantsApart; infer_instance

/-- The occupants of live starts are apart, but for pairs with the task `x`: at a hand-off the record already lists
the handed task as a running step (`RunningColumn` reads a task at its step whose `step_wait` is empty), before the
core decides whether it starts or waits, so its occupant is not yet a decided start. -/
def OccupantsApartBut (s : State) (x : String) : Prop :=
  ∀ a ∈ s.runningAgents, ∀ b ∈ s.runningAgents, a.task ≠ b.task → a.task ≠ x → b.task ≠ x →
    a.childrenHeld = false → b.childrenHeld = false → LiveId s a.task → LiveId s b.task →
      agentsMatch ⟨a.agent, a.claimAgent⟩ ⟨b.agent, b.claimAgent⟩ = false

instance (s : State) (x : String) : Decidable (OccupantsApartBut s x) := by unfold OccupantsApartBut; infer_instance

theorem apartBut_of {s : State} (h : OccupantsApart s) (x : String) : OccupantsApartBut s x :=
  fun a ha b hb hab _ _ hac hbc hla hlb => h a ha b hb hab hac hbc hla hlb

/-- Over a whole snapshot, occupants apart are live starts apart. -/
theorem oneLiveStart_of {s : State} (h1 : RunningSnapshot s) (h2 : OccupantsApart s) : OneLiveStartPerAgent s := by
  intro t ht u hu hne hlt hrt hlu hru
  obtain ⟨a, ha, hat, hac, hap, hac'⟩ := h1.2.2 t ht hlt hrt
  obtain ⟨b, hb, hbt, hbc, hbp, hbc'⟩ := h1.2.2 u hu hlu hru
  have h := h2 a ha b hb (by rw [hat, hbt]; exact hne) hac hbc ⟨t, ht, hat.symm, hlt, hrt⟩ ⟨u, hu, hbt.symm, hlu, hru⟩
  simp only [agentsMatch] at h ⊢
  rw [← hap, ← hac', ← hbp, ← hbc']
  exact h

/-! ## Lists -/

namespace StartAgent

theorem agentsMatch_comm (a b : AgentIdentity) : agentsMatch a b = agentsMatch b a := by
  unfold agentsMatch
  apply Bool.eq_iff_iff.2
  simp only [Bool.or_eq_true, Bool.and_eq_true, bne_iff_ne, ne_eq, beq_iff_eq]
  constructor <;> intro h <;> rcases h with ⟨h1, h2⟩ | ⟨h1, h2⟩
  · exact Or.inl ⟨h2 ▸ h1, h2.symm⟩
  · exact Or.inr ⟨h2 ▸ h1, h2.symm⟩
  · exact Or.inl ⟨h2 ▸ h1, h2.symm⟩
  · exact Or.inr ⟨h2 ▸ h1, h2.symm⟩

/-- The comparator `rememberRunningAgent` puts occupants in order with. -/
abbrev byTask : AgentOccupant → AgentOccupant → Ordering := fun a b => compare a.task b.task

theorem byTask_eq {a b : AgentOccupant} : byTask a b = .eq ↔ a.task = b.task := by
  simp only [byTask, Std.compare_eq_iff_eq]

/-- In a list in strictly ascending task order, an occupant is named by its task. -/
theorem unique_of_pairwise {l : List AgentOccupant} (hl : l.Pairwise (fun a b => a.task < b.task))
    {x y : AgentOccupant} (hx : x ∈ l) (hy : y ∈ l) (h : x.task = y.task) : x = y := by
  induction l with
  | nil => simp at hx
  | cons c l ih =>
    rw [List.pairwise_cons] at hl
    rcases List.mem_cons.1 hx with rfl | hx' <;> rcases List.mem_cons.1 hy with rfl | hy'
    · rfl
    · exact absurd (h ▸ hl.1 y hy') (String.lt_irrefl _)
    · exact absurd (h ▸ hl.1 x hx') (String.lt_irrefl _)
    · exact ih hl.2 hx' hy'

theorem put_pairwise_task {l : List AgentOccupant} (hl : l.Pairwise (fun a b => a.task < b.task))
    (v : AgentOccupant) : (put l v byTask).Pairwise (fun a b => a.task < b.task) := by
  refine put_pairwise (R := fun a b : AgentOccupant => a.task < b.task) ?_ ?_ ?_ ?_ hl v
  · intro a b
    exact string_compare_lt a.task b.task
  · intro a b c hab hbc
    exact String.lt_trans hab hbc
  · intro a b hlt hne
    have hlt' : compare a.task b.task ≠ .lt := hlt
    have hne' : compare a.task b.task ≠ .eq := hne
    have hgt : compare a.task b.task = .gt := by
      cases h : compare a.task b.task
      · exact absurd h hlt'
      · exact absurd h hne'
      · rfl
    exact (string_compare_gt a.task b.task).1 hgt
  · intro a b h c
    have hab : a.task = b.task := byTask_eq.1 h
    exact ⟨fun hc => hab ▸ hc, fun hc => hab ▸ hc⟩

/-- `put` keeps every occupant of another task. -/
theorem mem_put_of_ne {l : List AgentOccupant} {v x : AgentOccupant} (hx : x ∈ l) (hne : x.task ≠ v.task) :
    x ∈ put l v byTask := by
  unfold put
  rcases hb : binarySearchFunc l v byTask with ⟨i, found⟩
  have hf := @binarySearchFunc_found _ _ _ l v byTask
  rw [hb] at hf
  dsimp only
  cases found
  · simp only [Bool.false_eq_true, ↓reduceIte, List.mem_append, List.mem_cons]
    have : x ∈ l.take i ++ l.drop i := by rw [List.take_append_drop]; exact hx
    rcases List.mem_append.1 this with h | h
    · exact Or.inl h
    · exact Or.inr (Or.inr h)
  · simp only [↓reduceIte]
    obtain ⟨hi, heq⟩ := hf rfl
    obtain ⟨j, hj, rfl⟩ := List.mem_iff_getElem.1 hx
    by_cases hji : j = i
    · subst hji
      exfalso
      apply hne
      have := byTask_eq.1 heq
      rwa [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hj, Option.getD_some] at this
    · rw [List.mem_iff_getElem]
      exact ⟨j, by simpa using hj, by rw [List.getElem_set_ne (Ne.symm hji)]⟩

/-- `put` changes the first occupant a test finds only where the test holds of the put occupant or of one of its
task. -/
theorem find?_put {l : List AgentOccupant} {v : AgentOccupant} {p : AgentOccupant → Bool}
    (hv : p v = false) (hp : ∀ x, x.task = v.task → p x = false) :
    (put l v byTask).find? p = l.find? p := by
  unfold put
  rcases hb : binarySearchFunc l v byTask with ⟨i, found⟩
  have hf := @binarySearchFunc_found _ _ _ l v byTask
  rw [hb] at hf
  dsimp only
  cases found
  · simp only [Bool.false_eq_true, ↓reduceIte]
    conv => rhs; rw [← List.take_append_drop i l]
    rw [List.find?_append, List.find?_append, List.find?_cons, hv]
  · simp only [↓reduceIte]
    obtain ⟨hi, heq⟩ := hf rfl
    have hli : p l[i] = false := by
      apply hp
      have := byTask_eq.1 heq
      rwa [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hi, Option.getD_some] at this
    rw [List.set_eq_take_append_cons_drop, if_pos hi]
    conv => rhs; rw [← List.take_append_drop i l, List.drop_eq_getElem_cons hi]
    rw [List.find?_append, List.find?_append, List.find?_cons, List.find?_cons, hv, hli]

/-- The first occupant a test finds in a list in task order, where the test holds of `v` and only of occupants of
`v`'s task, is `v`. -/
theorem find?_unique {l : List AgentOccupant} (hl : l.Pairwise (fun a b => a.task < b.task)) {v : AgentOccupant}
    (hv : v ∈ l) {p : AgentOccupant → Bool} (hpv : p v = true) (hp : ∀ x, p x = true → x.task = v.task) :
    l.find? p = some v := by
  rcases h : l.find? p with _ | y
  · exact absurd hpv (by simpa using List.find?_eq_none.1 h v hv)
  · have hy := List.mem_of_find?_eq_some h
    have hpy := List.find?_some h
    rw [unique_of_pairwise hl hy hv (hp y hpy)]

/-- The list `forgetRunningAgent` leaves: the first occupant of the task taken out. -/
def forgotten (l : List AgentOccupant) (task : String) : List AgentOccupant :=
  let (i, found) := taskIndex (l.map fun a => { (default : Task) with id := a.task }) task
  if found then l.take i ++ l.drop (i + 1) else l

theorem forget_runningAgents (q : Stepping) (task : String) (hk : q.s.runningAgentsKnown = true) :
    (forgetRunningAgent q task).s.runningAgents = forgotten q.s.runningAgents task := by
  unfold forgetRunningAgent forgotten
  simp only [hk, Bool.not_true, Bool.false_eq_true, ↓reduceIte]
  split <;> rfl

/-- What `forgotten` takes out is an occupant of the task: its index names one. -/
theorem forgotten_cases (l : List AgentOccupant) (task : String) :
    forgotten l task = l ∨
      ∃ i, ∃ hi : i < l.length, l[i].task = task ∧ forgotten l task = l.take i ++ l.drop (i + 1) := by
  unfold forgotten
  generalize hti : taskIndex (l.map fun a => { (default : Task) with id := a.task }) task = r
  obtain ⟨i, found⟩ := r
  cases found
  · exact Or.inl rfl
  · right
    have h := C5Frames.taskIndex_found (show (taskIndex (l.map fun a => { (default : Task) with id := a.task })
      task).2 = true by rw [hti])
    rw [hti] at h
    obtain ⟨hlt, -, hid⟩ := h
    simp only [List.length_map] at hlt
    refine ⟨i, hlt, ?_, rfl⟩
    rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem (by simpa using hlt), Option.getD_some,
      List.getElem_map] at hid
    exact hid

theorem forgotten_sublist (l : List AgentOccupant) (task : String) : (forgotten l task).Sublist l := by
  rcases forgotten_cases l task with h | ⟨i, hi, -, h⟩
  · rw [h]; exact List.Sublist.refl l
  · rw [h, ← List.eraseIdx_eq_take_drop_succ]
    exact List.eraseIdx_sublist l i

theorem mem_forgotten {l : List AgentOccupant} {task : String} {x : AgentOccupant} (h : x ∈ forgotten l task) :
    x ∈ l := (forgotten_sublist l task).subset h

theorem mem_forgotten_of_ne {l : List AgentOccupant} {task : String} {x : AgentOccupant} (hx : x ∈ l)
    (hne : x.task ≠ task) : x ∈ forgotten l task := by
  rcases forgotten_cases l task with h | ⟨i, hi, hit, h⟩
  · rw [h]; exact hx
  · rw [h]
    obtain ⟨j, hj, rfl⟩ := List.mem_iff_getElem.1 hx
    rcases Nat.lt_or_ge j i with hji | hji
    · exact List.mem_append_left _ (List.mem_iff_getElem.2 ⟨j, by simp; omega, by simp⟩)
    · rcases Nat.lt_or_ge i j with hij | hij
      · refine List.mem_append_right _ (List.mem_iff_getElem.2 ⟨j - (i + 1), by simp; omega, ?_⟩)
        rw [List.getElem_drop]
        congr 1
        omega
      · have : j = i := by omega
        subst this
        exact absurd hit hne

theorem find?_forgotten {l : List AgentOccupant} {task : String} {p : AgentOccupant → Bool}
    (hp : ∀ x, x.task = task → p x = false) : (forgotten l task).find? p = l.find? p := by
  rcases forgotten_cases l task with h | ⟨i, hi, hit, h⟩
  · rw [h]
  · rw [h]
    conv => rhs; rw [← List.take_append_drop i l, List.drop_eq_getElem_cons hi]
    rw [List.find?_append, List.find?_append, List.find?_cons, hp _ hit]

/-! ## The two answers' states -/

theorem claimOf_frame {s s' : State} (h : s'.ownArchitect = s.ownArchitect) (t : Task) (p : Int64) :
    claimOf s' t p = claimOf s t p := by
  unfold claimOf
  rw [h]

theorem startIdentity_frame {s s' : State} (hk : s'.runningAgentsKnown = s.runningAgentsKnown)
    (hr : s'.runningAgents = s.runningAgents) (t : Task) (step : LineStep) (claim : String) :
    startIdentity s' t step claim = startIdentity s t step claim := by
  unfold startIdentity
  rw [hk, hr]

/-- The occupant a free hand-off records: its task, at its place, under the agent its start runs as. -/
def handed (s : State) (t : Task) (step : LineStep) (claim : String) : AgentOccupant :=
  { task := t.id, place := t.«at», agent := (startIdentity s t step claim).planned,
    claimAgent := (startIdentity s t step claim).claim, childrenHeld := false }

/-- The busy answer's state: the task waits for its agent, its first occupant is forgotten, and the tasks owed at its
place and role are withdrawn. -/
theorem held_fields (s : State) (at_ : Core.Time) (start : Owe) (ti : Nat) (step : LineStep) (since : Core.Time)
    (hT : AwaitAgentRepeat.Takes s start ti step) (hk : s.runningAgentsKnown = true) :
    let t := s.tasks.getD ti default
    (AwaitAgentRepeat.held s at_ start ti step since).s.tasks = s.tasks.set ti { t with wait := WaitAgent } ∧
    (AwaitAgentRepeat.held s at_ start ti step since).s.runningAgents = forgotten s.runningAgents t.id ∧
    (AwaitAgentRepeat.held s at_ start ti step since).s.runningAgentsKnown = s.runningAgentsKnown ∧
    (AwaitAgentRepeat.held s at_ start ti step since).s.ownArchitect = s.ownArchitect ∧
    (AwaitAgentRepeat.held s at_ start ti step since).s.owed =
      s.owed.filter (fun o => !(o.task == t.id && o.place == t.«at» && o.role == step.role)) := by
  intro t
  have hid : t.id = start.task := by
    have h := C5Frames.taskIndex_found (show (taskIndex s.tasks start.task).2 = true by rw [hT.1])
    rw [hT.1] at h
    exact h.2.2
  have hq := forget_runningAgents (mootOwed { s, effects := [], «at» := at_ }
    (fun o => o.task == t.id && o.place == t.«at» && o.role == step.role) Core.EntrySuperseded) t.id
    (by rw [mootOwed_eq]; exact hk)
  obtain ⟨ra, hra⟩ := forgetRunningAgent_eq (mootOwed { s, effects := [], «at» := at_ }
    (fun o => o.task == t.id && o.place == t.«at» && o.role == step.role) Core.EntrySuperseded) t.id
  rw [hra, mootOwed_eq] at hq
  refine ⟨?_, ?_, ?_, ?_, held_owed s at_ start ti step since⟩
  · unfold AwaitAgentRepeat.held
    rw [waitAgent_eq, hra, mootOwed_eq]
    dsimp only
    rw [hid, hT.1]
    rfl
  · unfold AwaitAgentRepeat.held
    rw [waitAgent_eq, hra, mootOwed_eq]
    exact hq
  · unfold AwaitAgentRepeat.held
    rw [waitAgent_eq, hra, mootOwed_eq]
  · unfold AwaitAgentRepeat.held
    rw [waitAgent_eq, hra, mootOwed_eq]

/-- The free answer's state, at a step that is no merge: the tasks are the input's with the task's wait ended
(`AwaitAgentRepeat.endWait`), the start is owed, and where the step reserves an agent its occupant is recorded. -/
theorem owes_fields (s : State) (at_ : Core.Time) (start : Owe) (ti : Nat) (step : LineStep)
    (hm : step.phase ≠ Merging) :
    let t := s.tasks.getD ti default
    let m := fun o : Owed => o.task == t.id && o.place == t.«at» && o.role == step.role
    (AwaitAgentRepeat.owes s at_ start ti step).s.tasks = (AwaitAgentRepeat.endWait s ti).tasks ∧
    (AwaitAgentRepeat.owes s at_ start ti step).s.runningAgentsKnown = s.runningAgentsKnown ∧
    (AwaitAgentRepeat.owes s at_ start ti step).s.ownArchitect = s.ownArchitect ∧
    (∃ n : Owed, n.task = t.id ∧ n.place = t.«at» ∧ n.role = step.role ∧
      (AwaitAgentRepeat.owes s at_ start ti step).s.owed = s.owed.filter (fun o => !m o) ++ [n]) ∧
    (AwaitAgentRepeat.owes s at_ start ti step).s.runningAgents =
      if (!s.runningAgentsKnown || t.id == "" || start.claim == "" || step.owner) = true
      then s.runningAgents else put s.runningAgents (handed s t step start.claim) byTask := by
  intro t m
  have hm' : (step.phase == Merging) = false := by simpa using hm
  have hte : ∀ x : Stepping, tellEnded x default = x := by
    intro x
    unfold tellEnded
    have : ((default : Notice).kind != "") = false := by decide
    simp only [this, Bool.false_eq_true, ↓reduceIte]
  unfold AwaitAgentRepeat.owes
  rw [enterReady_agent_owe { s := AwaitAgentRepeat.endWait s ti, effects := [], «at» := at_ } { t with wait := "" }
    step start.claim start.movedBack start.report start.reason default start.failed (by rw [hm']; rfl)
    (by rw [hm']; rfl)]
  simp only [hm', Bool.false_and, Bool.false_eq_true, ↓reduceIte]
  rw [hte]
  unfold rememberRunningAgent
  dsimp only
  split
  · rename_i hg
    have hg' : (!s.runningAgentsKnown || t.id == "" || start.claim == "" || step.owner) = true := by
      simpa [hm'] using hg
    rw [if_pos hg']
    exact ⟨rfl, rfl, rfl, ⟨_, rfl, rfl, rfl, rfl⟩, rfl⟩
  · rename_i hg
    have hg' : ¬ (!s.runningAgentsKnown || t.id == "" || start.claim == "" || step.owner) = true := by
      simpa [hm'] using hg
    rw [if_neg hg']
    exact ⟨rfl, rfl, rfl, ⟨_, rfl, rfl, rfl, rfl⟩, rfl⟩

/-- The free answer's state at a merge: a merge reserves no agent, so the running agents are the input's
(`rememberRunningAgent` records none at a merge); the tasks are the input's, or the handed task taken to verifying
where the hand-off takes a merge already made (row 5's rule, `takeMerge`); and every task owed but the handed one is
owed still. -/
theorem owes_merge_fields (s : State) (at_ : Core.Time) (start : Owe) (ti : Nat) (step : LineStep)
    (hm : step.phase = Merging) :
    let t := AwaitAgentRepeat.clearedHandoffTask s ti
    (AwaitAgentRepeat.owes s at_ start ti step).s.runningAgentsKnown = s.runningAgentsKnown ∧
    (AwaitAgentRepeat.owes s at_ start ti step).s.runningAgents = s.runningAgents ∧
    (AwaitAgentRepeat.owes s at_ start ti step).s.ownArchitect = s.ownArchitect ∧
    ((AwaitAgentRepeat.owes s at_ start ti step).s.tasks = (AwaitAgentRepeat.endWait s ti).tasks ∨
      (AwaitAgentRepeat.owes s at_ start ti step).s.tasks =
        (AwaitAgentRepeat.endWait s ti).tasks.set
          (taskIndex (AwaitAgentRepeat.endWait s ti).tasks t.id).1 { t with state := TaskVerifying }) ∧
    ∀ o ∈ (AwaitAgentRepeat.owes s at_ start ti step).s.owed, o.task ≠ t.id → o ∈ s.owed := by
  intro t
  let st : Stepping := { s := AwaitAgentRepeat.endWait s ti, effects := [], «at» := at_ }
  have hm' : (step.phase == Merging) = true := by rw [hm]; rfl
  have hr : ∀ q : Stepping, rememberRunningAgent q t step start.claim = q := by
    intro q
    unfold rememberRunningAgent
    simp only [hm', Bool.or_true, ↓reduceIte]
  have hkept : ∀ (l : List Owed) (n : Owed),
      ∀ o ∈ l.filter (fun o => !(o.task == t.id && o.place == t.«at» && o.role == step.role)) ++ [n],
        o.task ≠ n.task → o ∈ l := by
    intro l n o ho hne
    rcases List.mem_append.1 ho with h | h
    · exact (List.mem_filter.1 h).1
    · rw [List.mem_singleton] at h
      exact absurd (congrArg Owed.task h) hne
  unfold AwaitAgentRepeat.owes
  cases htk : takesMergeAtMove s (s.tasks.getD ti default)
  · have ht : (step.phase == Merging && takesMergeAtMove st.s t) =
        false := by
      show (step.phase == Merging && takesMergeAtMove s (s.tasks.getD ti default)) = false
      rw [htk, Bool.and_false]
    cases hb : ((s.tasks.getD ti default).pullState == PullRequestMerged &&
        (s.tasks.getD ti default).pullMergedIntoIssueBase)
    · -- the start owed
      have hmb : (step.phase == Merging && t.pullState == PullRequestMerged && t.pullMergedIntoIssueBase) =
          false := by
        show (step.phase == Merging && (s.tasks.getD ti default).pullState == PullRequestMerged &&
          (s.tasks.getD ti default).pullMergedIntoIssueBase) = false
        rw [hm', Bool.true_and, hb]
      rw [enterReady_agent_owe st t step start.claim start.movedBack start.report
        start.reason default start.failed ht hmb, hr, tellEnded_spec]
      split
      · exact ⟨rfl, rfl, rfl, Or.inl rfl, fun o ho hne => hkept s.owed _ o ho hne⟩
      · exact ⟨rfl, rfl, rfl, Or.inl rfl, fun o ho hne => hkept s.owed _ o ho hne⟩
    · -- the merge already in the issue's base
      have hmb : (step.phase == Merging && t.pullState == PullRequestMerged && t.pullMergedIntoIssueBase) =
          true := by
        show (step.phase == Merging && (s.tasks.getD ti default).pullState == PullRequestMerged &&
          (s.tasks.getD ti default).pullMergedIntoIssueBase) = true
        rw [hm', Bool.true_and, hb]
      rw [enterReady_agent_mergedBase st t step start.claim start.movedBack
        start.report start.reason default start.failed ht hmb, tellEnded_spec]
      exact ⟨rfl, rfl, rfl, Or.inl rfl, fun o ho _ => (List.mem_filter.1 ho).1⟩
  · -- the merge already made taken (row 5's rule)
    have ht : (step.phase == Merging && takesMergeAtMove st.s t) =
        true := by
      show (step.phase == Merging && takesMergeAtMove s (s.tasks.getD ti default)) = true
      rw [htk, hm']; rfl
    rw [enterReady_agent_take st t step start.claim start.movedBack start.report
      start.reason default start.failed ht, takeMerge_eq, tellEnded_spec]
    exact ⟨rfl, rfl, rfl, Or.inr rfl, fun o ho _ => (List.mem_filter.1 ho).1⟩

/-! ## A free hand-off reads every occupant -/

/-- Where the busy read of a start finds the agent free, no occupant of another task, not held by its children,
holds that agent. -/
theorem free_apart {s : State} {t : Task} {step : LineStep} {claim : String} {i : AgentIdentity}
    (hk : s.runningAgentsKnown = true) (hid : t.id ≠ "") (hc : claim ≠ "") (hm : step.phase ≠ Merging)
    (ho : step.owner = false) (hf : agentBusyUnder s t step claim i = false) :
    ∀ b ∈ s.runningAgents, b.task ≠ t.id → b.childrenHeld = false →
      agentsMatch i ⟨b.agent, b.claimAgent⟩ = false := by
  intro b hb hbt hbc
  cases hm' : agentsMatch i ⟨b.agent, b.claimAgent⟩
  · rfl
  · exfalso
    have hR : RunsUnder s t.id i := by
      unfold RunsUnder
      rw [if_pos hk]
      exact ⟨b, hb, hbt, hbc, (sameAgent_iff _ _).2 hm'⟩
    have hB : AgentBusyUnder s t step claim i := ⟨hid, hc, hm, ho, Or.inl hR⟩
    rw [(agentBusyUnder_iff s t step claim i).1 hB] at hf
    exact Bool.noConfusion hf

/-! ## The answers keep the contract and the occupants apart -/

/-- Two places of a list whose ids are distinct hold tasks of distinct ids. -/
theorem nodup_id_ne {l : List Task} (hd : (l.map (·.id)).Nodup) {i j : Nat} (hi : i < l.length)
    (hj : j < l.length) (hij : i ≠ j) : l[i].id ≠ l[j].id := by
  have hp := List.pairwise_iff_getElem.1 hd
  rcases Nat.lt_or_gt_of_ne hij with h | h
  · have := hp i j (by simpa using hi) (by simpa using hj) h
    simpa using this
  · have := hp j i (by simpa using hj) (by simpa using hi) h
    simpa using Ne.symm this

/-- A task of a list with distinct ids, after the task at `ti` is replaced: the replacement, or a task of the list of
another id. -/
theorem set_cases {l : List Task} (hd : (l.map (·.id)).Nodup) {ti : Nat} (hti : ti < l.length) {x u : Task}
    (hu : u ∈ l.set ti x) : u = x ∨ (u ∈ l ∧ u.id ≠ (l.getD ti default).id) := by
  obtain ⟨j, hj, hjeq⟩ := List.mem_iff_getElem.1 hu
  have hjl : j < l.length := by simpa using hj
  by_cases hji : j = ti
  · subst hji
    left
    rw [← hjeq, List.getElem_set_self]
  · right
    rw [List.getElem_set_ne (Ne.symm hji)] at hjeq
    refine ⟨hjeq ▸ List.getElem_mem hjl, ?_⟩
    rw [← hjeq, List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hti, Option.getD_some]
    exact nodup_id_ne hd hjl hti hji

/-- In a list with distinct ids, the task of the id of the one at `ti` is that one. -/
theorem same_task {l : List Task} (hd : (l.map (·.id)).Nodup) {ti : Nat} (hti : ti < l.length) {u : Task}
    (hu : u ∈ l) (hut : u.id = (l.getD ti default).id) : u = l.getD ti default := by
  obtain ⟨j, hj, rfl⟩ := List.mem_iff_getElem.1 hu
  rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hti, Option.getD_some] at hut ⊢
  by_cases hji : j = ti
  · subst hji; rfl
  · exact absurd hut (nodup_id_ne hd hj hti hji)

theorem startIdentity_planned (s : State) (t : Task) (step : LineStep) (claim : String) :
    (startIdentity s t step claim).planned = (agentOfStep step claim).planned := by
  unfold startIdentity
  split
  · rfl
  · split <;> rfl

theorem startIdentity_claim_ne (s : State) (t : Task) (step : LineStep) {claim : String} (hc : claim ≠ "") :
    (startIdentity s t step claim).claim ≠ "" := by
  have hline : (agentOfStep step claim).claim ≠ "" := by
    unfold agentOfStep
    dsimp only
    split
    · exact hc
    · rename_i h
      simpa using h
  unfold startIdentity
  split
  · exact hline
  · split
    · rename_i o ho
      have := List.find?_some ho
      simp only [Bool.and_eq_true, bne_iff_ne, ne_eq] at this
      exact this.2
    · exact hline

/-- The busy answer keeps the contract and the occupants apart. -/
theorem held_keeps (s : State) (at_ : Core.Time) (start : Owe) (ti : Nat) (step : LineStep) (since : Core.Time)
    (hd : C5Frames.DistinctTasks s) (hT : AwaitAgentRepeat.Takes s start ti step) (hsnap : RunningSnapshot s)
    (hap : OccupantsApartBut s start.task) :
    RunningSnapshot (AwaitAgentRepeat.held s at_ start ti step since).s ∧ OccupantsApart (AwaitAgentRepeat.held s at_ start ti step since).s := by
  obtain ⟨hk, hsorted, hcov⟩ := hsnap
  have hti : ti < s.tasks.length := by
    have h := C5Frames.taskIndex_found (show (taskIndex s.tasks start.task).2 = true by rw [hT.1])
    rw [hT.1] at h
    exact h.1
  have hstep : stepAt (s.tasks.getD ti default) (s.tasks.getD ti default).«at» = (step, true) := by
    rw [hT.2.2.1]; exact hT.2.1
  have hidT : (s.tasks.getD ti default).id = start.task := by
    have h := C5Frames.taskIndex_found (show (taskIndex s.tasks start.task).2 = true by rw [hT.1])
    rw [hT.1] at h
    exact h.2.2
  obtain ⟨htasks, hra, hkk, harch, howed⟩ := held_fields s at_ start ti step since hT hk
  generalize hS : (AwaitAgentRepeat.held s at_ start ti step since).s = S at htasks hra hkk harch howed
  have hwait : ∀ u ∈ S.tasks, u.id = (s.tasks.getD ti default).id → ¬ LiveTask S u := by
    intro u hu hut hlu
    rw [htasks] at hu
    rcases set_cases hd hti hu with rfl | ⟨-, hne⟩
    · rcases hlu.2.2 with hne | ⟨o, ho, hot, hop, hor⟩
      · have hw : ({ s.tasks.getD ti default with wait := WaitAgent } : Task).wait = WaitAgent := rfl
        rw [hw] at hne
        exact absurd hne (by decide)
      · rw [howed, List.mem_filter] at ho
        have hor' : o.role = step.role := by
          rw [hor]
          show (stepAt (s.tasks.getD ti default) (s.tasks.getD ti default).«at»).1.role = step.role
          rw [hstep]
        have hot' : o.task = (s.tasks.getD ti default).id := hot
        have hop' : o.place = (s.tasks.getD ti default).«at» := hop
        rw [hot', hop', hor'] at ho
        simp at ho
    · exact hne hut
  have hother : ∀ u ∈ S.tasks, u.id ≠ (s.tasks.getD ti default).id → u ∈ s.tasks := by
    intro u hu hut
    rw [htasks] at hu
    rcases set_cases hd hti hu with rfl | ⟨hu', -⟩
    · exact absurd rfl hut
    · exact hu'
  have hlive : ∀ u : Task, u.id ≠ (s.tasks.getD ti default).id → (LiveTask S u ↔ LiveTask s u) := by
    intro u hut
    unfold LiveTask
    have : (∃ o ∈ S.owed, o.task = u.id ∧ o.place = u.«at» ∧ o.role = (stepAt u u.«at»).1.role) ↔
        (∃ o ∈ s.owed, o.task = u.id ∧ o.place = u.«at» ∧ o.role = (stepAt u u.«at»).1.role) := by
      rw [howed]
      constructor
      · rintro ⟨o, ho, h1, h2, h3⟩
        exact ⟨o, (List.mem_filter.1 ho).1, h1, h2, h3⟩
      · rintro ⟨o, ho, h1, h2, h3⟩
        refine ⟨o, List.mem_filter.2 ⟨ho, ?_⟩, h1, h2, h3⟩
        have : (o.task == (s.tasks.getD ti default).id) = false := by rw [h1]; simpa using hut
        rw [this]; rfl
    rw [this]
  have hres : ∀ u : Task, Reserves S u ↔ Reserves s u := by
    intro u
    unfold Reserves
    rw [claimOf_frame harch]
  have hagent : ∀ u : Task, u.id ≠ (s.tasks.getD ti default).id → agentOf S u = agentOf s u := by
    intro u hut
    unfold agentOf startIdentity
    rw [claimOf_frame harch, hkk, hra, find?_forgotten (fun x hx => by
      have h0 : (x.task == u.id) = false := by rw [hx]; simpa using Ne.symm hut
      simp only [h0, Bool.false_and])]
  refine ⟨⟨by rw [hkk]; exact hk, by rw [hra]; exact hsorted.sublist (forgotten_sublist _ _), ?_⟩, ?_⟩
  · intro u hu hlu hru
    by_cases hut : u.id = (s.tasks.getD ti default).id
    · exact absurd hlu (hwait u hu hut)
    · obtain ⟨a, ha, hat, hac, hao⟩ := hcov u (hother u hu hut) ((hlive u hut).1 hlu) ((hres u).1 hru)
      refine ⟨a, ?_, hat, hac, ?_⟩
      · rw [hra]; exact mem_forgotten_of_ne ha (by rw [hat]; exact hut)
      · rw [hagent u hut]; exact hao
  · intro a ha b hb hab hac hbc hla hlb
    rw [hra] at ha hb
    have back : ∀ x, LiveId S x → LiveId s x ∧ x ≠ start.task := by
      rintro x ⟨u, hu, hux, hlu, hru⟩
      have hut : u.id ≠ (s.tasks.getD ti default).id := fun h => hwait u hu h hlu
      refine ⟨⟨u, hother u hu hut, hux, (hlive u hut).1 hlu, (hres u).1 hru⟩, ?_⟩
      rw [← hux, ← hidT]
      exact hut
    exact hap a (mem_forgotten ha) b (mem_forgotten hb) hab (back _ hla).2 (back _ hlb).2 hac hbc (back _ hla).1
      (back _ hlb).1

/-- The free answer keeps the contract and the occupants apart. -/
theorem owes_keeps (s : State) (at_ : Core.Time) (start : Owe) (ti : Nat) (step : LineStep)
    (hd : C5Frames.DistinctTasks s) (hT : AwaitAgentRepeat.Takes s start ti step) (hF : AwaitAgentRepeat.Free s start ti step)
    (hm : step.phase ≠ Merging) (hsnap : RunningSnapshot s) (hap : OccupantsApartBut s start.task) :
    RunningSnapshot (AwaitAgentRepeat.owes s at_ start ti step).s ∧ OccupantsApart (AwaitAgentRepeat.owes s at_ start ti step).s := by
  obtain ⟨hk, hsorted, hcov⟩ := hsnap
  have hti : ti < s.tasks.length := by
    have h := C5Frames.taskIndex_found (show (taskIndex s.tasks start.task).2 = true by rw [hT.1])
    rw [hT.1] at h
    exact h.1
  have hstep : stepAt (s.tasks.getD ti default) (s.tasks.getD ti default).«at» = (step, true) := by
    rw [hT.2.2.1]; exact hT.2.1
  have hclaim : claimOf s (s.tasks.getD ti default) (s.tasks.getD ti default).«at» = start.claim := by
    rw [hT.2.2.1]; exact hT.2.2.2.2.2.2
  have hfree : agentBusyUnder s (s.tasks.getD ti default) step start.claim
      (startIdentity s (s.tasks.getD ti default) step start.claim) = false := hF
  have hsame : ∀ u ∈ s.tasks, u.id = (s.tasks.getD ti default).id → u = s.tasks.getD ti default :=
    fun u hu hut => same_task hd hti hu hut
  have hidT : (s.tasks.getD ti default).id = start.task := by
    have h := C5Frames.taskIndex_found (show (taskIndex s.tasks start.task).2 = true by rw [hT.1])
    rw [hT.1] at h
    exact h.2.2
  obtain ⟨htasks, hkk, harch, ⟨n, hnt, hnp, hnr, howed⟩, hra⟩ := owes_fields s at_ start ti step hm
  have hmemS : ∀ u ∈ (AwaitAgentRepeat.owes s at_ start ti step).s.tasks,
      u ∈ s.tasks ∨ u = { s.tasks.getD ti default with wait := "" } :=
    fun u hu => AwaitAgentRepeat.mem_endWait (htasks ▸ hu)
  generalize hS : (AwaitAgentRepeat.owes s at_ start ti step).s = S at htasks hkk harch howed hra hmemS
  generalize htdef : s.tasks.getD ti default = t at hstep hclaim hfree hsame hnt hnp hnr howed hra hidT hmemS
  have hmemNe : ∀ u ∈ S.tasks, u.id ≠ t.id → u ∈ s.tasks :=
    fun u hu hut => (hmemS u hu).resolve_right (fun h => hut (by subst h; rfl))
  have hlive : ∀ u : Task, u.id ≠ t.id → (LiveTask S u ↔ LiveTask s u) := by
    intro u hut
    unfold LiveTask
    have : (∃ o ∈ S.owed, o.task = u.id ∧ o.place = u.«at» ∧ o.role = (stepAt u u.«at»).1.role) ↔
        (∃ o ∈ s.owed, o.task = u.id ∧ o.place = u.«at» ∧ o.role = (stepAt u u.«at»).1.role) := by
      rw [howed]
      constructor
      · rintro ⟨o, ho, h1, h2, h3⟩
        rcases List.mem_append.1 ho with ho' | ho'
        · exact ⟨o, (List.mem_filter.1 ho').1, h1, h2, h3⟩
        · rw [List.mem_singleton] at ho'
          subst ho'
          exact absurd (h1.symm.trans hnt) hut
      · rintro ⟨o, ho, h1, h2, h3⟩
        refine ⟨o, List.mem_append_left _ (List.mem_filter.2 ⟨ho, ?_⟩), h1, h2, h3⟩
        have : (o.task == t.id) = false := by rw [h1]; simpa using hut
        show (!(o.task == t.id && o.place == t.«at» && o.role == step.role)) = true
        rw [this]; rfl
    rw [this]
  have hres : ∀ u : Task, Reserves S u ↔ Reserves s u := by
    intro u
    unfold Reserves
    rw [claimOf_frame harch]
  have hliveId : ∀ x, x ≠ t.id → LiveId S x → LiveId s x := by
    rintro x hx ⟨u, hu, hux, hlu, hru⟩
    have hut : u.id ≠ t.id := hux ▸ hx
    exact ⟨u, hmemNe u hu hut, hux, (hlive u hut).1 hlu, (hres u).1 hru⟩
  rw [hk] at hra
  by_cases hg : (t.id == "" || start.claim == "" || step.owner) = true
  · -- the step reserves no agent: no occupant is recorded
    simp only [Bool.not_true, Bool.false_or, hg, ↓reduceIte] at hra
    have hnores : ¬ Reserves S t := by
      rintro ⟨h1, -, h3, h4, h5, -⟩
      rw [hstep] at h4 h5
      simp only at h4 h5
      rw [claimOf_frame harch, hclaim] at h3
      simp [h1, h3, h4, h5] at hg
    have hagent : ∀ u : Task, agentOf S u = agentOf s u := by
      intro u
      unfold agentOf
      rw [claimOf_frame harch, startIdentity_frame hkk hra]
    refine ⟨⟨by rw [hkk]; exact hk, by rw [hra]; exact hsorted, ?_⟩, ?_⟩
    · intro u hu hlu hru
      by_cases hut : u.id = t.id
      · rcases hmemS u hu with hu' | rfl
        · exact absurd (hsame u hu' hut ▸ hru) hnores
        · exact absurd hru hnores
      · obtain ⟨a, ha, hat, hac, hao⟩ := hcov u (hmemNe u hu hut) ((hlive u hut).1 hlu) ((hres u).1 hru)
        exact ⟨a, by rw [hra]; exact ha, hat, hac, by rw [hagent u]; exact hao⟩
    · intro a ha b hb hab hac hbc hla hlb
      rw [hra] at ha hb
      have back : ∀ x, LiveId S x → LiveId s x ∧ x ≠ start.task := by
        intro x hx
        by_cases hxt : x = t.id
        · exfalso
          obtain ⟨u, hu, hux, -, hru⟩ := hx
          rcases hmemS u hu with hu' | rfl
          · exact hnores (hsame u hu' (hux.trans hxt) ▸ hru)
          · exact hnores hru
        · exact ⟨hliveId x hxt hx, hidT ▸ hxt⟩
      exact hap a ha b hb hab (back _ hla).2 (back _ hlb).2 hac hbc (back _ hla).1 (back _ hlb).1
  · -- the occupant is recorded
    simp only [Bool.not_true, Bool.false_or, hg, Bool.false_eq_true, ↓reduceIte] at hra
    simp only [Bool.or_eq_true, beq_iff_eq, not_or] at hg
    obtain ⟨⟨hid, hc⟩, ho⟩ := hg
    have ho' : step.owner = false := by simpa using ho
    have hsorted' : S.runningAgents.Pairwise (fun a b => a.task < b.task) := by
      rw [hra]; exact put_pairwise_task hsorted _
    have hvmem : handed s t step start.claim ∈ S.runningAgents := by rw [hra]; exact mem_put_self _ _ _
    have honly : ∀ x ∈ S.runningAgents, x.task = t.id → x = handed s t step start.claim :=
      fun x hx hxt => unique_of_pairwise hsorted' hx hvmem hxt
    have hmemL : ∀ x ∈ S.runningAgents, x.task ≠ t.id → x ∈ s.runningAgents := by
      intro x hx hxt
      rw [hra] at hx
      rcases mem_put hx with h | rfl
      · exact h
      · exact absurd rfl hxt
    have hagent : ∀ u : Task, u.id ≠ t.id → agentOf S u = agentOf s u := by
      intro u hut
      unfold agentOf startIdentity
      rw [claimOf_frame harch, hkk, hra]
      have hv0 : ((handed s t step start.claim).task == u.id) = false := by
        show (t.id == u.id) = false
        simpa using Ne.symm hut
      rw [find?_put (by simp only [hv0, Bool.false_and]) (fun x hx => by
        have h0 : (x.task == u.id) = false := by rw [hx]; exact hv0
        simp only [h0, Bool.false_and])]
    have hagentT : Occupies (handed s t step start.claim) (agentOf S t) := by
      unfold agentOf
      rw [hstep, claimOf_frame harch, hclaim]
      unfold startIdentity
      rw [hkk, hk]
      simp only [Bool.not_true, Bool.false_eq_true, ↓reduceIte]
      rw [find?_unique hsorted' hvmem (p := fun o => o.task == t.id && o.place == t.«at» && o.claimAgent != "")
        (by simp [handed, startIdentity_claim_ne s t step hc])
        (fun x hx => by simp only [Bool.and_eq_true, beq_iff_eq] at hx; exact hx.1.1)]
      exact ⟨startIdentity_planned s t step start.claim, rfl⟩
    have hvfree := free_apart hk hid hc hm ho' hfree
    refine ⟨⟨by rw [hkk]; exact hk, hsorted', ?_⟩, ?_⟩
    · intro u hu hlu hru
      by_cases hut : u.id = t.id
      · rcases hmemS u hu with hu' | rfl
        · rw [hsame u hu' hut]
          exact ⟨_, hvmem, rfl, rfl, hagentT⟩
        · exact ⟨_, hvmem, rfl, rfl, hagentT⟩
      · obtain ⟨a, ha, hat, hac, hao⟩ := hcov u (hmemNe u hu hut) ((hlive u hut).1 hlu) ((hres u).1 hru)
        refine ⟨a, ?_, hat, hac, by rw [hagent u hut]; exact hao⟩
        rw [hra]; exact mem_put_of_ne ha (by rw [hat]; exact hut)
    · intro a ha b hb hab hac hbc hla hlb
      by_cases hat : a.task = t.id
      · rw [honly a ha hat]
        have hbt : b.task ≠ t.id := fun h => hab (hat.trans h.symm)
        exact hvfree b (hmemL b hb hbt) hbt hbc
      · by_cases hbt : b.task = t.id
        · rw [honly b hb hbt, agentsMatch_comm]
          exact hvfree a (hmemL a ha hat) hat hac
        · exact hap a (hmemL a ha hat) b (hmemL b hb hbt) hab (hidT ▸ hat) (hidT ▸ hbt) hac hbc (hliveId _ hat hla)
            (hliveId _ hbt hlb)

/-- The free answer at a merge keeps the contract and leaves every occupant of a live start apart, whatever the other
tasks at a merge under the same agent: the handed task reserves no agent, and every other task's live start, its
reservation and its agent are the input's. -/
theorem owes_merge_keeps (s : State) (at_ : Core.Time) (start : Owe) (ti : Nat) (step : LineStep)
    (hd : C5Frames.DistinctTasks s) (hT : AwaitAgentRepeat.Takes s start ti step) (hm : step.phase = Merging)
    (hsnap : RunningSnapshot s) (hap : OccupantsApartBut s start.task) :
    RunningSnapshot (AwaitAgentRepeat.owes s at_ start ti step).s ∧
      OccupantsApart (AwaitAgentRepeat.owes s at_ start ti step).s := by
  obtain ⟨hk, hsorted, hcov⟩ := hsnap
  have hfound := C5Frames.taskIndex_found (show (taskIndex s.tasks start.task).2 = true by rw [hT.1])
  rw [hT.1] at hfound
  have hti : ti < s.tasks.length := hfound.1
  have hidT : (s.tasks.getD ti default).id = start.task := hfound.2.2
  have hstep : stepAt (s.tasks.getD ti default) (s.tasks.getD ti default).«at» = (step, true) := by
    rw [hT.2.2.1]; exact hT.2.1
  have hsame : ∀ u ∈ s.tasks, u.id = (s.tasks.getD ti default).id → u = s.tasks.getD ti default :=
    fun u hu hut => same_task hd hti hu hut
  have hclear : ∀ u ∈ (AwaitAgentRepeat.endWait s ti).tasks,
      (u.id = (s.tasks.getD ti default).id ∧ stepAt u u.«at» = (step, true)) ∨
        (u ∈ s.tasks ∧ u.id ≠ (s.tasks.getD ti default).id) := by
    intro u hu
    rcases AwaitAgentRepeat.mem_endWait hu with hu' | rfl
    · by_cases hu0 : u.id = (s.tasks.getD ti default).id
      · exact Or.inl ⟨hu0, by rw [hsame u hu' hu0]; exact hstep⟩
      · exact Or.inr ⟨hu', hu0⟩
    · exact Or.inl ⟨rfl, hstep⟩
  obtain ⟨hkk, hra, harch, htasks, howed⟩ := owes_merge_fields s at_ start ti step hm
  generalize hS : (AwaitAgentRepeat.owes s at_ start ti step).s = S at hkk hra harch htasks howed
  unfold AwaitAgentRepeat.clearedHandoffTask at htasks howed
  generalize htdef : s.tasks.getD ti default = t at hidT hstep htasks howed hclear
  -- a task of the answer is the handed one, at its merge, or a task of the input of another id
  have hcases : ∀ u ∈ S.tasks, (u.id = t.id ∧ stepAt u u.«at» = (step, true)) ∨ (u ∈ s.tasks ∧ u.id ≠ t.id) := by
    intro u hu
    rcases htasks with h | h <;> rw [h] at hu
    · exact hclear u hu
    · rcases List.mem_or_eq_of_mem_set hu with hu' | rfl
      · exact hclear u hu'
      · exact Or.inl ⟨rfl, hstep⟩
  have hnores : ∀ u ∈ S.tasks, u.id = t.id → ¬ Reserves S u := by
    rintro u hu hut ⟨-, -, -, -, h5, -⟩
    rcases hcases u hu with ⟨-, hs⟩ | ⟨-, hne⟩
    · rw [hs] at h5; exact h5 hm
    · exact hne hut
  have hlive : ∀ u : Task, u.id ≠ t.id → LiveTask S u → LiveTask s u := by
    rintro u hut ⟨h1, h2, h3 | ⟨o, ho, hot, hop, hor⟩⟩
    · exact ⟨h1, h2, Or.inl h3⟩
    · exact ⟨h1, h2, Or.inr ⟨o, howed o ho (hot ▸ hut), hot, hop, hor⟩⟩
  have hres : ∀ u : Task, Reserves S u ↔ Reserves s u := by
    intro u
    unfold Reserves
    rw [claimOf_frame harch]
  have hagent : ∀ u : Task, agentOf S u = agentOf s u := by
    intro u
    unfold agentOf
    rw [claimOf_frame harch, startIdentity_frame hkk hra]
  refine ⟨⟨by rw [hkk]; exact hk, by rw [hra]; exact hsorted, ?_⟩, ?_⟩
  · intro u hu hlu hru
    rcases hcases u hu with ⟨hut, -⟩ | ⟨hu', hut⟩
    · exact absurd hru (hnores u hu hut)
    · obtain ⟨a, ha, hat, hac, hao⟩ := hcov u hu' (hlive u hut hlu) ((hres u).1 hru)
      exact ⟨a, by rw [hra]; exact ha, hat, hac, by rw [hagent u]; exact hao⟩
  · intro a ha b hb hab hac hbc hla hlb
    rw [hra] at ha hb
    have back : ∀ x, LiveId S x → LiveId s x ∧ x ≠ start.task := by
      rintro x ⟨u, hu, hux, hlu, hru⟩
      rcases hcases u hu with ⟨hut, -⟩ | ⟨hu', hut⟩
      · exact absurd hru (hnores u hu hut)
      · exact ⟨⟨u, hu', hux, hlive u hut hlu, (hres u).1 hru⟩, by rw [← hux, ← hidT]; exact hut⟩
    exact hap a ha b hb hab (back _ hla).2 (back _ hlb).2 hac hbc (back _ hla).1 (back _ hlb).1

/-- The free answer keeps the contract and the occupants apart, at a merge or any other step. -/
theorem owes_answer_keeps (s : State) (at_ : Core.Time) (start : Owe) (ti : Nat) (step : LineStep)
    (hd : C5Frames.DistinctTasks s) (hT : AwaitAgentRepeat.Takes s start ti step)
    (hF : AwaitAgentRepeat.Free s start ti step) (hsnap : RunningSnapshot s) (hap : OccupantsApartBut s start.task) :
    RunningSnapshot (AwaitAgentRepeat.owes s at_ start ti step).s ∧
      OccupantsApart (AwaitAgentRepeat.owes s at_ start ti step).s := by
  by_cases hm : step.phase = Merging
  · exact owes_merge_keeps s at_ start ti step hd hT hm hsnap hap
  · exact owes_keeps s at_ start ti step hd hT hF hm hsnap hap

/-- The task of a hand-off whose start the core owes already is live: it runs, not held by its children, and its
start is owed at its place and role. -/
theorem owing_live (s : State) (start : Owe) (ti : Nat) (step : LineStep)
    (hT : AwaitAgentRepeat.Takes s start ti step) (hO : AwaitAgentRepeat.Owing s start ti step) :
    LiveTask s (s.tasks.getD ti default) ↔
      (s.tasks.getD ti default).state = TaskRunning ∧ (s.tasks.getD ti default).agentHeldByChildren = false := by
  constructor
  · exact fun h => ⟨h.1, h.2.1⟩
  · rintro ⟨h1, h2⟩
    refine ⟨h1, h2, Or.inr ?_⟩
    obtain ⟨o, ho, hp⟩ := List.any_eq_true.1 hO
    simp only [Bool.and_eq_true, beq_iff_eq] at hp
    refine ⟨o, ho, hp.1.1.1, hp.1.1.2, ?_⟩
    rw [hp.1.2, hT.2.2.1, hT.2.1]

/-- The answer of a hand-off whose start the core owes already only ends the task's wait
(`AwaitAgentRepeat.endWait`). Its start was live already (its owe), so the live starts are as they were, and so is
the snapshot. -/
theorem owing_keeps (s : State) (start : Owe) (ti : Nat) (step : LineStep) (hd : C5Frames.DistinctTasks s)
    (hT : AwaitAgentRepeat.Takes s start ti step) (hO : AwaitAgentRepeat.Owing s start ti step) :
    (∀ x, LiveId (AwaitAgentRepeat.endWait s ti) x ↔ LiveId s x) ∧
      (RunningSnapshot s → RunningSnapshot (AwaitAgentRepeat.endWait s ti)) := by
  have h := C5Frames.taskIndex_found (show (taskIndex s.tasks start.task).2 = true by rw [hT.1])
  rw [hT.1] at h
  obtain ⟨hti, hmemT, -⟩ := h
  have hsame : ∀ u ∈ s.tasks, u.id = (s.tasks.getD ti default).id → u = s.tasks.getD ti default :=
    fun u hu hut => same_task hd hti hu hut
  have hget : s.tasks.getD ti default = s.tasks[ti] := by
    rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hti, Option.getD_some]
  have hlt := owing_live s start ti step hT hO
  have htasks : (AwaitAgentRepeat.endWait s ti).tasks =
      s.tasks.set ti { s.tasks.getD ti default with wait := "" } := rfl
  generalize htdef : s.tasks.getD ti default = t at hlt hmemT hsame hget htasks
  have hmem1 : ∀ u ∈ (AwaitAgentRepeat.endWait s ti).tasks, u ∈ s.tasks ∨ u = { t with wait := "" } := fun u hu => by
    rw [htasks] at hu
    exact List.mem_or_eq_of_mem_set hu
  have hmem2 : { t with wait := "" } ∈ (AwaitAgentRepeat.endWait s ti).tasks := by
    rw [htasks]
    exact List.mem_iff_getElem.2 ⟨ti, by simpa using hti, by simp⟩
  have hmem3 : ∀ v ∈ s.tasks, v.id ≠ t.id → v ∈ (AwaitAgentRepeat.endWait s ti).tasks := by
    intro v hv hvt
    obtain ⟨j, hj, rfl⟩ := List.mem_iff_getElem.1 hv
    have hj' : ti ≠ j := by
      intro hij
      subst hij
      exact hvt (by rw [hget])
    rw [htasks]
    exact List.mem_iff_getElem.2 ⟨j, by simpa using hj, by simp [List.getElem_set, hj']⟩
  have hlive : ∀ x, LiveId (AwaitAgentRepeat.endWait s ti) x ↔ LiveId s x := by
    intro x
    constructor
    · rintro ⟨u, hu, hux, hlu, hru⟩
      rcases hmem1 u hu with hu' | rfl
      · exact ⟨u, hu', hux, hlu, hru⟩
      · exact ⟨t, hmemT, hux, hlt.2 ⟨hlu.1, hlu.2.1⟩, hru⟩
    · rintro ⟨v, hv, hvx, hlv, hrv⟩
      by_cases hvt : v.id = t.id
      · rw [hsame v hv hvt] at hlv hrv hvx
        exact ⟨{ t with wait := "" }, hmem2, hvx, ⟨hlv.1, hlv.2.1, Or.inl rfl⟩, hrv⟩
      · exact ⟨v, hmem3 v hv hvt, hvx, hlv, hrv⟩
  refine ⟨hlive, fun ⟨hk, hsorted, hcov⟩ => ⟨hk, hsorted, fun u hu hlu hru => ?_⟩⟩
  rcases hmem1 u hu with hu' | rfl
  · exact hcov u hu' hlu hru
  · exact hcov t hmemT (hlt.2 ⟨hlu.1, hlu.2.1⟩) hru

end StartAgent

open StartAgent in
/-- A hand-off decides the start it is handed against every other live start. Where the occupants of the live
starts but the handed task's are apart, and the snapshot is whole, the hand-off leaves the snapshot whole and those
occupants apart; and where it answers (it owes the start, or holds it in a wait), it leaves every occupant of a live
start apart, so at most one live start per agent. The merger's start among them; but on this core a merge reserves no
agent, so the guarantee says nothing of a merger's agent (`MergerHandOff.two_starts_owed`,
`MergerHandOff.owed_beside_live_start`), until p-several-merges, where a merge reserves its merger's agent. -/
theorem handoff_decides_one_live_start (s : State) (e : Event) (he : e.kind = EventAwaitAgent)
    (hd : C5Frames.DistinctTasks s) (hsnap : RunningSnapshot s) (hap : OccupantsApartBut s e.agentStart.task) :
    RunningSnapshot (step s e).1 ∧ OccupantsApartBut (step s e).1 e.agentStart.task ∧
      ((∃ f ∈ (step s e).2, f.kind = EffectOweTask ∨ f.kind = EffectAwaitAgent) →
        OccupantsApart (step s e).1 ∧ OneLiveStartPerAgent (step s e).1) := by
  rw [step_awaitAgent_eq he]
  rcases AwaitAgentRepeat.awaitAgent_cases s e.«at» e.agentStart with h | ⟨ti, stp, hT, -, hO, h⟩ |
      ⟨ti, stp, hT, hF, -, h⟩ | ⟨ti, stp, since, hT, -, h⟩ <;> rw [h]
  · exact ⟨hsnap, hap, fun ⟨f, hf, _⟩ => by simp at hf⟩
  · obtain ⟨hl, hr⟩ := owing_keeps s e.agentStart ti stp hd hT hO
    exact ⟨hr hsnap, fun a ha b hb hab hax hbx hac hbc hla hlb =>
      hap a ha b hb hab hax hbx hac hbc ((hl _).1 hla) ((hl _).1 hlb), fun ⟨f, hf, _⟩ => by simp at hf⟩
  · obtain ⟨h1, h2⟩ := owes_answer_keeps s e.«at» e.agentStart ti stp hd hT hF hsnap hap
    exact ⟨h1, apartBut_of h2 _, fun _ => ⟨h2, oneLiveStart_of h1 h2⟩⟩
  · obtain ⟨h1, h2⟩ := held_keeps s e.«at» e.agentStart ti stp since hd hT hsnap hap
    exact ⟨h1, apartBut_of h2 _, fun _ => ⟨h2, oneLiveStart_of h1 h2⟩⟩

/-- Where every occupant of a live start is apart before a hand-off, it is after: at most one live start per agent at
every hand-off, the merger's among them. On this core a merge reserves no agent, so this says nothing of a merger's
agent (`MergerHandOff`), until p-several-merges, where a merge reserves its merger's agent. -/
theorem handoff_keeps_one_live_start (s : State) (e : Event) (he : e.kind = EventAwaitAgent)
    (hd : C5Frames.DistinctTasks s) (hsnap : RunningSnapshot s) (hap : OccupantsApart s) :
    RunningSnapshot (step s e).1 ∧ OccupantsApart (step s e).1 ∧ OneLiveStartPerAgent (step s e).1 := by
  rw [step_awaitAgent_eq he]
  rcases AwaitAgentRepeat.awaitAgent_cases s e.«at» e.agentStart with h | ⟨ti, stp, hT, -, hO, h⟩ |
      ⟨ti, stp, hT, hF, -, h⟩ | ⟨ti, stp, since, hT, -, h⟩ <;> rw [h]
  · exact ⟨hsnap, hap, oneLiveStart_of hsnap hap⟩
  · obtain ⟨hl, hr⟩ := StartAgent.owing_keeps s e.«at» e.agentStart ti stp hd hT hO
    have h2 : OccupantsApart (AwaitAgentRepeat.endWait s ti) := fun a ha b hb hab hac hbc hla hlb =>
      hap a ha b hb hab hac hbc ((hl _).1 hla) ((hl _).1 hlb)
    exact ⟨hr hsnap, h2, oneLiveStart_of (hr hsnap) h2⟩
  · obtain ⟨h1, h2⟩ := StartAgent.owes_answer_keeps s e.«at» e.agentStart ti stp hd hT hF hsnap (apartBut_of hap _)
    exact ⟨h1, h2, oneLiveStart_of h1 h2⟩
  · obtain ⟨h1, h2⟩ := StartAgent.held_keeps s e.«at» e.agentStart ti stp since hd hT hsnap (apartBut_of hap _)
    exact ⟨h1, h2, oneLiveStart_of h1 h2⟩

/-! ## The case the contract excludes: a snapshot that leaves y out

Tasks y (`a`) and w (`b`) stand at their implementer steps under one claim agent (`i`). y's start is handed while
the agent is free and the core owes it. Then w's start is handed. On the snapshot the loader gives, y is an
occupant and w waits behind it (`snapshot_with_y_holds`). On a snapshot that leaves y out, every hypothesis of
`handoff_keeps_one_live_start` holds but `RunningSnapshot`, and the copy owes w a start too: two live starts of one
agent (`snapshot_without_y_breaks`). -/

namespace SnapshotFault

open StartHandedOff

/-- Tasks y = `a` and w = `b`, both at their implementer step on claim `i`. -/
def two : State := { free with tasks := free.tasks ++ [{ free.tasks.headD default with id := "b" }] }

/-- w's start handed. -/
def handW : Event := NewAwaitAgent 310 { handed with task := "b" }

/-- y handed first and owed. The snapshot the loader gives at w's hand-off holds both tasks at their steps: y, whose
start the core owes, and w, which the record lists running before the core decides its start. -/
def withY : State :=
  { (step two handOff).1 with
    runningAgents := [{ task := "a", place := 2, agent := "", claimAgent := "i", childrenHeld := false },
                      { task := "b", place := 2, agent := "", claimAgent := "i", childrenHeld := false }] }

/-- The same state on a snapshot that leaves y out. -/
def withoutY : State :=
  { (step two handOff).1 with
    runningAgents := [{ task := "b", place := 2, agent := "", claimAgent := "i", childrenHeld := false }] }

/-- The control: on the loader's snapshot the contract holds, w waits behind y, and one live start stands per
agent. -/
theorem snapshot_with_y_holds :
    (withY.tasks.map (·.id)).Nodup ∧ RunningSnapshot withY ∧ OccupantsApartBut withY "b" ∧
    (step withY handW).2.map (·.kind) = [EffectAwaitAgent, EffectOpen] ∧
    OneLiveStartPerAgent (step withY handW).1 := by
  decide +kernel

/-- The theorem's hypotheses are met by the control, so it is not vacuous. -/
theorem snapshot_with_y_by_theorem : OneLiveStartPerAgent (step withY handW).1 :=
  ((handoff_decides_one_live_start withY handW rfl snapshot_with_y_holds.1 snapshot_with_y_holds.2.1
    snapshot_with_y_holds.2.2.1).2.2 ⟨(step withY handW).2.getD 0 default, by decide +kernel,
      Or.inr (by decide +kernel)⟩).2

/-- The fault: without y in the snapshot, the occupants are apart (there are none) but the contract fails, and the
copy owes w a start under y's agent: two live starts of agent `i`. -/
theorem snapshot_without_y_breaks :
    (withoutY.tasks.map (·.id)).Nodup ∧ OccupantsApartBut withoutY "b" ∧ ¬ RunningSnapshot withoutY ∧
    (step withoutY handW).2.map (·.kind) = [EffectOweTask, EffectOpen] ∧
    ¬ OneLiveStartPerAgent (step withoutY handW).1 := by
  decide +kernel

end SnapshotFault

/-! ## The limit on this core: a merge reserves no agent

Tasks `a` and `b` of one issue stand at their merge, place 6, under the one merger claim `m`, and the record lists
both as running steps. Each merger start handed is owed at once, since a merge reserves no agent: two starts of `m`
owed together, as Go's `agentBusy` answers (`core/workflow/step.go:465`). Neither reserves an agent, so
`handoff_keeps_one_live_start` covers both hand-offs (`two_starts_by_theorem`), with no premise on the start's phase
and no contract that a plan merges one task (`plan/validate.go:860-864`, which the several-merges work lifts). In the
same way a merger's start is owed while another task's non-merge start of the merger's agent is live
(`owed_beside_live_start`). Both are the states p-several-merges's busy rule for a merge answers otherwise. -/

namespace MergerHandOff

/-- The merger's start of task `id`: its merge step at place 6, on claim `m`. -/
def mergerStart (id : String) : Owe :=
  { (default : Owe) with claim := "m", role := Merger, task := id, place := 6, phase := Merging }

/-- Tasks `a` and `b` at their merge, both running steps of the record under the claim `m`. -/
def twoMerges : State :=
  { Witness.at_ 6 with
    runningAgentsKnown := true,
    tasks := [{ Witness.task with «at» := 6 }, { Witness.task with id := "b", «at» := 6 }],
    runningAgents := [{ task := "a", place := 6, agent := "", claimAgent := "m", childrenHeld := false },
                      { task := "b", place := 6, agent := "", claimAgent := "m", childrenHeld := false }] }

def handA : Event := NewAwaitAgent 300 (mergerStart "a")

def handB : Event := NewAwaitAgent 310 (mergerStart "b")

/-- The state meets the theorem's hypotheses, and both hand-offs owe their start at once: two starts of the merger
agent `m` owed together. -/
theorem two_starts_owed :
    (twoMerges.tasks.map (·.id)).Nodup ∧ RunningSnapshot twoMerges ∧ OccupantsApart twoMerges ∧
    (step twoMerges handA).2.map (·.kind) = [EffectOweTask, EffectOpen] ∧
    ((step twoMerges handA).1.tasks.map (·.id)).Nodup ∧
    (step (step twoMerges handA).1 handB).2.map (·.kind) = [EffectOweTask, EffectOpen] ∧
    (step (step twoMerges handA).1 handB).1.owed.map (fun o => (o.task, o.place, o.role, o.claim)) =
      [("a", 6, Merger, "m"), ("b", 6, Merger, "m")] := by
  decide +kernel

/-- The theorem covers both merger hand-offs: at most one live start per agent after them. -/
theorem two_starts_by_theorem : OneLiveStartPerAgent (step (step twoMerges handA).1 handB).1 :=
  have h := two_starts_owed
  have hA := handoff_keeps_one_live_start twoMerges handA rfl h.1 h.2.1 h.2.2.1
  (handoff_keeps_one_live_start (step twoMerges handA).1 handB rfl h.2.2.2.2.1 hA.1 hA.2.1).2.2

/-- The merge step and the implementer step of one line name the one planned agent `x`, which plan validation allows
(`AgentOf`, `plan/validate.go:850`). -/
def lineX : List LineStep :=
  [Witness.stepOf Planning Planner "p", { Witness.stepOf Implementing Implementer "i" true with agent := "x" },
   Witness.stepOf Testing Tester "t", Witness.stepOf Reviewing Reviewer "v", Witness.stepOf Retro Implementer "i",
   { Witness.stepOf Merging Merger "m" with agent := "x" }]

/-- Task `a` at its merge and task `b` at its implementer step, both on the line `lineX`: `b` runs under the agent
`x` with no wait, a live start that reserves `x`. -/
def mergeBesideWork : State :=
  { Witness.at_ 6 with
    runningAgentsKnown := true,
    tasks := [{ Witness.task with line := lineX, «at» := 6 }, { Witness.task with id := "b", line := lineX, «at» := 2 }],
    runningAgents := [{ task := "a", place := 6, agent := "x", claimAgent := "m", childrenHeld := false },
                      { task := "b", place := 2, agent := "x", claimAgent := "i", childrenHeld := false }] }

/-- The merger's start of `a` is owed at once while `b`'s live start holds the agent `x` that start runs as: a merge
reads no agent. The state meets the theorem's hypotheses, and the guarantee holds after the hand-off only because
`a`'s start reserves nothing. -/
theorem owed_beside_live_start :
    (mergeBesideWork.tasks.map (·.id)).Nodup ∧ RunningSnapshot mergeBesideWork ∧ OccupantsApart mergeBesideWork ∧
    (step mergeBesideWork handA).2.map (·.kind) = [EffectOweTask, EffectOpen] ∧
    (step mergeBesideWork handA).1.owed.map (fun o => (o.task, o.role)) = [("a", Merger)] ∧
    LiveTask (step mergeBesideWork handA).1 ((step mergeBesideWork handA).1.tasks.getD 1 default) ∧
    Reserves (step mergeBesideWork handA).1 ((step mergeBesideWork handA).1.tasks.getD 1 default) ∧
    agentsMatch (agentOf (step mergeBesideWork handA).1 ((step mergeBesideWork handA).1.tasks.getD 1 default))
      (startIdentity mergeBesideWork (mergeBesideWork.tasks.getD 0 default) (lineX.getD 5 default) "m") = true ∧
    OneLiveStartPerAgent (step mergeBesideWork handA).1 := by
  decide +kernel

end MergerHandOff

/-- info: 'Workflow.handoff_decides_one_live_start' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms handoff_decides_one_live_start
/-- info: 'Workflow.handoff_keeps_one_live_start' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms handoff_keeps_one_live_start
/-- info: 'Workflow.oneLiveStart_of' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms oneLiveStart_of
/-- info: 'Workflow.SnapshotFault.snapshot_with_y_holds' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms SnapshotFault.snapshot_with_y_holds
/-- info: 'Workflow.SnapshotFault.snapshot_with_y_by_theorem' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms SnapshotFault.snapshot_with_y_by_theorem
/-- info: 'Workflow.SnapshotFault.snapshot_without_y_breaks' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms SnapshotFault.snapshot_without_y_breaks
/-- info: 'Workflow.MergerHandOff.two_starts_owed' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms MergerHandOff.two_starts_owed
/-- info: 'Workflow.MergerHandOff.two_starts_by_theorem' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms MergerHandOff.two_starts_by_theorem
/-- info: 'Workflow.MergerHandOff.owed_beside_live_start' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms MergerHandOff.owed_beside_live_start

end Workflow
