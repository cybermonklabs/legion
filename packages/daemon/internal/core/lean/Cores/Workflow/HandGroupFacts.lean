import Cores.Workflow.Rows.EnterExact

/-!
# The members of a group of joined steps: what each member's entry writes

`enterMember` (`Step.lean`) enters one member of a task's group at its own place: an accepting member puts a run and
tells the owner unless the hand-off already put that run. A busy member holds its start in the queue (`memberBusyBlock`).
Any other member starts (`enterReady`, read at its place). `enterMembers` enters a list of members (`enterGroup`), and
`handMembers` enters each member a hand-off of the group's start has not started (`handGroup`, the group branch of
`awaitAgent`). The lemmas here say what those entries leave:

- `Adds`: the entries add held starts and owed tasks only at the members' own places, keep every other run, and write
  no task (`enterMember_adds`, `enterMembers_adds`, `handMembers_adds`);
- `Only`: the entries change held starts, owed tasks and running agents only at the members' own places
  (`enterMember_only`, `enterMembers_only`, `handMembers_only`). A member's held start is put in the agent queue by
  `(Since, Task, Episode)`, and two waits of one task in one stepping have the same Since, so the new wait would
  replace another wait of the same task and episode: these lemmas take the ids fresh for the entered task
  (`Rows.IdsBelowOf`, a last id at or above 0, and room below the largest `Int64` for the ids the entries mint);
- `enterMember_at`: what a member's entry leaves at its own place, by its cause;
- `handMembers_started`, `handMembers_started_id`, `handGroup_out`: a hand-off retires old work before starting
  members; if every member still has its start, the member pass does nothing.

The module imports only `Rows` modules, below `C5`, so `C5` and the `StartAgent*` family can import it.
-/

namespace Workflow.HandGroup

set_option linter.unusedSimpArgs false

/-! ## Orders and small facts -/

/-- The order `rememberRunningAgent` keeps the running agents in: by task, then place. -/
abbrev cmpTP : AgentOccupant → AgentOccupant → Ordering :=
  fun a b => (compare a.task b.task).then (compare a.place b.place)

/-- The order `waitAgent` and `waitMember` keep the agent queue in: by Since, then task, then episode. -/
abbrev waitCmp : AgentWaiter → AgentWaiter → Ordering :=
  fun a b => (compare a.since b.since).then <| (compare a.task b.task).then (compare a.episode b.episode)

theorem foldl_app {α β : Type} (f : β → α → β) : ∀ (l1 l2 : List α) (b : β),
    (l1 ++ l2).foldl f b = l2.foldl f (l1.foldl f b)
  | [], _, _ => rfl
  | a :: l, l2, b => foldl_app f l l2 (f b a)

theorem any_congr_mem {α : Type} {l1 l2 : List α} {f : α → Bool} (h : ∀ a, f a = true → (a ∈ l1 ↔ a ∈ l2)) :
    l1.any f = l2.any f := by
  apply Bool.eq_iff_iff.2
  rw [List.any_eq_true, List.any_eq_true]
  exact ⟨fun ⟨a, ha, hf⟩ => ⟨a, (h a hf).1 ha, hf⟩, fun ⟨a, ha, hf⟩ => ⟨a, (h a hf).2 ha, hf⟩⟩

/-- `putRun` keeps every run of another task or place. -/
theorem mem_putRun_of {runs : List Run} {run r : Run} (hr : r ∈ runs)
    (hne : ¬ (r.task = run.task ∧ r.place = run.place)) : r ∈ putRun runs run := by
  unfold putRun
  refine Rows.EnterExact.mem_put_of_ne hr ?_
  intro he
  simp only [Ordering.then_eq_eq] at he
  exact hne ⟨Std.LawfulEqOrd.eq_of_compare he.1, Std.LawfulEqOrd.eq_of_compare he.2.1⟩

/-- `mootOwed` keeps exactly the tasks owed its test does not name. -/
theorem mootOwed_owed (q : Stepping) (m : Owed → Bool) (by_ : Core.Withdrawal) :
    (mootOwed q m by_).s.owed = q.s.owed.filter (fun o => !m o) := by
  let P : List Owed → Stepping × List Owed → Prop := fun done r =>
    r.1.s.owed = q.s.owed ∧ r.2 = done.filter (fun o => !m o)
  unfold mootOwed
  simp only [Id.run_bind]
  generalize hr : (forIn q.s.owed (q, ([] : List Owed)) _ : Id (Stepping × List Owed)) = r
  have hP : P q.s.owed r := by
    rw [← hr]
    refine Rows.forIn_prefix _ _ _ P ⟨rfl, rfl⟩ ?_
    intro done o rest b _ hb
    obtain ⟨b1, b2⟩ := b
    obtain ⟨h1, h2⟩ := hb
    change b1.s.owed = q.s.owed at h1
    change b2 = done.filter (fun o => !m o) at h2
    split
    · rename_i hm
      refine ⟨_, rfl, h1, ?_⟩
      show b2 ++ [o] = (done ++ [o]).filter (fun o => !m o)
      rw [h2, List.filter_append, List.filter_cons_of_pos (p := fun o => !m o) hm, List.filter_nil]
    · rename_i hm
      refine ⟨_, rfl, h1, ?_⟩
      show b2 = (done ++ [o]).filter (fun o => !m o)
      rw [h2, List.filter_append, List.filter_cons_of_neg (p := fun o => !m o) hm, List.filter_nil,
        List.append_nil]
  obtain ⟨h1, h2⟩ := hP
  rcases r with ⟨r1, r2⟩
  change r1.s.owed = q.s.owed at h1
  change r2 = q.s.owed.filter (fun o => !m o) at h2
  split
  · exact h2
  · rename_i hlen
    change ¬ ((r2.length != r1.s.owed.length) = true) at hlen
    have hk : r2.length = r1.s.owed.length := by simpa using hlen
    rw [h1, h2] at hk
    show r1.s.owed = q.s.owed.filter (fun o => !m o)
    rw [h1]
    exact (List.filter_eq_self.2 (List.length_filter_eq_length_iff.1 hk)).symm

theorem mootOwed_fields (st : Stepping) (m : Owed → Bool) (by_ : Core.Withdrawal) :
    (mootOwed st m by_).s.agentWaiters = st.s.agentWaiters ∧
      (mootOwed st m by_).s.runningAgents = st.s.runningAgents ∧
      (mootOwed st m by_).s.runningAgentsKnown = st.s.runningAgentsKnown := by
  obtain ⟨ow, L, ms, h, -⟩ := Rows.EnterExact.mootOwed_eq st m by_
  rw [h]
  exact ⟨rfl, rfl, rfl⟩

theorem tell_owed (st : Stepping) (n : Notice) : (tellEnded st n).s.owed = st.s.owed := by
  unfold tellEnded
  split <;> rfl

theorem tell_waiters (st : Stepping) (n : Notice) : (tellEnded st n).s.agentWaiters = st.s.agentWaiters := by
  unfold tellEnded
  split <;> rfl

theorem tell_agents (st : Stepping) (n : Notice) : (tellEnded st n).s.runningAgents = st.s.runningAgents := by
  unfold tellEnded
  split <;> rfl

theorem tell_fields (st : Stepping) (n : Notice) :
    (tellEnded st n).s.generation = st.s.generation ∧ (tellEnded st n).s.tasks = st.s.tasks ∧
      (tellEnded st n).s.ownArchitect = st.s.ownArchitect := by
  unfold tellEnded
  split <;> exact ⟨rfl, rfl, rfl⟩

theorem remember_owed (st : Stepping) (t : Task) (step : LineStep) (claim : String) :
    (rememberRunningAgent st t step claim).s.owed = st.s.owed := by
  obtain ⟨ra, h⟩ := Rows.EnterExact.remember_eq st t step claim
  rw [h]

theorem remember_waiters (st : Stepping) (t : Task) (step : LineStep) (claim : String) :
    (rememberRunningAgent st t step claim).s.agentWaiters = st.s.agentWaiters := by
  obtain ⟨ra, h⟩ := Rows.EnterExact.remember_eq st t step claim
  rw [h]

theorem rowsIf_agents (X : Stepping) (t : Task) (step : LineStep) :
    (Rows.EnterExact.rowsIf X t step).s.runningAgents = X.s.runningAgents := by
  obtain ⟨rows, h⟩ := Rows.EnterExact.rowsIf_eq X t step
  rw [h]

theorem rowsIf_waiters (X : Stepping) (t : Task) (step : LineStep) :
    (Rows.EnterExact.rowsIf X t step).s.agentWaiters = X.s.agentWaiters := by
  obtain ⟨rows, h⟩ := Rows.EnterExact.rowsIf_eq X t step
  rw [h]

/-- The stepping a busy member's entry waits from: its row written and the tasks owed at its place withdrawn, with
`q`'s generation, tasks and own architect. -/
theorem busyX_fields (q : Stepping) (t : Task) (step : LineStep) (m : Owed → Bool) :
    (mootOwed (Rows.EnterExact.rowsIf q t step) m Core.EntrySuperseded).s.generation = q.s.generation ∧
      (mootOwed (Rows.EnterExact.rowsIf q t step) m Core.EntrySuperseded).s.tasks = q.s.tasks ∧
      (mootOwed (Rows.EnterExact.rowsIf q t step) m Core.EntrySuperseded).s.ownArchitect = q.s.ownArchitect := by
  obtain ⟨rows, hR⟩ := Rows.EnterExact.rowsIf_eq q t step
  obtain ⟨ow, L, ms, hM, -⟩ := Rows.EnterExact.mootOwed_eq (Rows.EnterExact.rowsIf q t step) m Core.EntrySuperseded
  rw [hM, hR]
  exact ⟨rfl, rfl, rfl⟩

/-- `owe` appends one task owed, of the owe's task, place and role. -/
theorem owe_owed_eq (st : Stepping) (kind : EffectKind) (o : Owe) :
    ∃ n : Owed, (owe st kind o).s.owed = st.s.owed ++ [n] ∧ n.task = o.task ∧ n.place = o.place ∧
      n.role = o.role := by
  first
    | exact ⟨_, rfl, rfl, rfl, rfl⟩
    | (unfold owe; dsimp only [emit]; exact ⟨_, rfl, rfl, rfl, rfl⟩)
    | (unfold owe; simp only [emit]; exact ⟨_, rfl, rfl, rfl, rfl⟩)

theorem mem_owe (st : Stepping) (kind : EffectKind) (o : Owe) :
    ∃ n ∈ (owe st kind o).s.owed, n.task = o.task ∧ n.place = o.place ∧ n.role = o.role := by
  obtain ⟨n, h, h1, h2, h3⟩ := owe_owed_eq st kind o
  exact ⟨n, by rw [h]; simp, h1, h2, h3⟩

/-- Ids minted after `q`'s last id, at or above 0 and with no wrap, are no episode of a held start of `x`. -/
theorem fresh_of_le {q : Stepping} {x : String} (hI : Rows.IdsBelowOf q x) (h0 : 0 ≤ q.s.lastEffect.toInt) {k : Nat}
    (hk1 : 1 ≤ k) (hk : q.s.lastEffect.toInt + (k : Int) ≤ 2 ^ 63 - 1) :
    ∀ y ∈ q.s.agentWaiters, y.task = x → y.episode ≠ q.s.lastEffect + Int64.ofNat k := by
  intro y hy hx he
  have h1 := Int64.le_iff_toInt_le.1 (hI y hy hx)
  rw [he, Rows.EnterExact.toInt_add_ofNat _ _ h0 (by omega)] at h1
  omega

/-- `IdsBelowOf` after a run of steps that mints its ids through `emit` and whose held starts are its input's or have
minted ids as episodes, where no id wraps. -/
theorem idsBelowOf_step {a b : Stepping} {x : String} (hI : Rows.IdsBelowOf a x) (hM : Rows.EnterExact.Mints a b)
    (hW : ∀ w ∈ b.s.agentWaiters, w ∈ a.s.agentWaiters ∨
      ∃ k, 1 ≤ k ∧ k ≤ b.effects.length - a.effects.length ∧ w.episode = a.s.lastEffect + Int64.ofNat k)
    (h0 : 0 ≤ a.s.lastEffect.toInt)
    (hb : a.s.lastEffect.toInt + ((b.effects.length - a.effects.length : Nat) : Int) ≤ 2 ^ 63 - 1) :
    Rows.IdsBelowOf b x := by
  obtain ⟨more, e1, l1, -, -⟩ := hM
  have hlen : b.effects.length - a.effects.length = more.length := by rw [e1, List.length_append]; omega
  rw [hlen] at hb hW
  have hl : b.s.lastEffect.toInt = a.s.lastEffect.toInt + more.length := by
    rw [l1]; exact Rows.EnterExact.toInt_add_ofNat _ _ h0 (by omega)
  intro w hw hx
  rw [Int64.le_iff_toInt_le, hl]
  rcases hW w hw with h | ⟨k, k1, k2, hk⟩
  · have := Int64.le_iff_toInt_le.1 (hI w h hx)
    omega
  · rw [hk, Rows.EnterExact.toInt_add_ofNat _ _ h0 (by omega)]
    omega

/-- The room below the largest `Int64` for the ids a run of steps `a` to `c` mints, split at `b`. -/
theorem room_split {a b c : Stepping} (hab : Rows.EnterExact.Mints a b) (hbc : Rows.EnterExact.Mints b c)
    (h0 : 0 ≤ a.s.lastEffect.toInt)
    (hb : a.s.lastEffect.toInt + ((c.effects.length - a.effects.length : Nat) : Int) ≤ 2 ^ 63 - 1) :
    a.s.lastEffect.toInt + ((b.effects.length - a.effects.length : Nat) : Int) ≤ 2 ^ 63 - 1 ∧
      0 ≤ b.s.lastEffect.toInt ∧
      b.s.lastEffect.toInt + ((c.effects.length - b.effects.length : Nat) : Int) ≤ 2 ^ 63 - 1 := by
  obtain ⟨m1, e1, l1, -, -⟩ := hab
  obtain ⟨m2, e2, -, -, -⟩ := hbc
  have hab' : b.effects.length - a.effects.length = m1.length := by
    rw [e1]; simp only [List.length_append]; omega
  have hbc' : c.effects.length - b.effects.length = m2.length := by
    rw [e2]; simp only [List.length_append]; omega
  have hac : c.effects.length - a.effects.length = m1.length + m2.length := by
    rw [e2, e1]; simp only [List.length_append]; omega
  rw [hac] at hb
  rw [hab', hbc']
  have hl : b.s.lastEffect.toInt = a.s.lastEffect.toInt + m1.length := by
    rw [l1]; exact Rows.EnterExact.toInt_add_ofNat _ _ h0 (by omega)
  refine ⟨by omega, by omega, by omega⟩

/-! ## The places of a group -/

/-- A group at a step place is its place, then the places joined after it. -/
theorem groupOf_eq_cons {t : Task} (hs : isStepPlace t t.«at» = true) :
    groupOf t = t.«at» :: groupAfter t t.«at» := by
  unfold groupOf
  simp only [hs, Bool.not_true, Bool.false_eq_true, ↓reduceIte]

/-- The places joined after a task's place do not hold its place. -/
theorem at_not_mem_groupAfter (t : Task) : t.«at» ∉ groupAfter t t.«at» :=
  fun h => Rows.mem_groupAfter_ne h rfl

/-! ## The running agent a start puts -/

/-- The running agents once the step `step` of `t` starts under `claim` (`rememberRunningAgent`): where the state
knows its running agents and the step waits for its own agent, `t`'s occupant at its place is put by task and place. -/
def startedAt (s : State) (t : Task) (step : LineStep) (claim : String) : List AgentOccupant :=
  if s.runningAgentsKnown = true ∧ t.id ≠ "" ∧ claim ≠ "" ∧ step.owner = false ∧ step.phase ≠ Merging then
    put s.runningAgents
      { task := t.id, place := t.«at», agent := (startIdentity s t step claim).planned,
        claimAgent := (startIdentity s t step claim).claim, childrenHeld := false } cmpTP
  else s.runningAgents

/-- The running agents once the member of `t` at `p` starts: `startedAt`, read at the member's place. -/
def memberAgents (s : State) (t : Task) (p : Int64) : List AgentOccupant :=
  if s.runningAgentsKnown = true ∧ t.id ≠ "" ∧ claimOf s (memberView t p) p ≠ "" ∧ (stepAt t p).1.owner = false ∧
      (stepAt t p).1.phase ≠ Merging then
    put s.runningAgents
      { task := t.id, place := p,
        agent := (startIdentity s (memberView t p) (stepAt t p).1 (claimOf s (memberView t p) p)).planned,
        claimAgent := (startIdentity s (memberView t p) (stepAt t p).1 (claimOf s (memberView t p) p)).claim,
        childrenHeld := false } cmpTP
  else s.runningAgents

theorem memberAgents_eq (s : State) (t : Task) (p : Int64) :
    memberAgents s t p = startedAt s (memberView t p) (stepAt t p).1 (claimOf s (memberView t p) p) := rfl

theorem remember_agents (st : Stepping) (t : Task) (step : LineStep) (claim : String) :
    (rememberRunningAgent st t step claim).s.runningAgents = startedAt st.s t step claim := by
  unfold rememberRunningAgent startedAt
  cases hk : st.s.runningAgentsKnown <;> cases ho : step.owner <;>
    by_cases hi : t.id = "" <;> by_cases hc : claim = "" <;> by_cases hm : step.phase = Merging <;>
    simp [hk, hi, hc, hm, cmpTP]

theorem startedAt_congr {s s' : State} (t : Task) (step : LineStep) (claim : String)
    (h1 : s'.runningAgentsKnown = s.runningAgentsKnown) (h2 : s'.runningAgents = s.runningAgents) :
    startedAt s' t step claim = startedAt s t step claim := by
  simp only [startedAt, startIdentity, h1, h2]

theorem mootOwed_startedAt (st : Stepping) (m : Owed → Bool) (by_ : Core.Withdrawal) (t : Task) (step : LineStep)
    (claim : String) : startedAt (mootOwed st m by_).s t step claim = startedAt st.s t step claim :=
  startedAt_congr t step claim (mootOwed_fields st m by_).2.2 (mootOwed_fields st m by_).2.1

/-! ## `enterReady` at a step that is not the merge, in two parts -/

/-- The rows a ready entry from a hand-off writes (`enterReady` with `fromAgent`): the reviewer's decision no person
made is cleared at the step's place. -/
def handRows (rows : List Row) (t : Task) (step : LineStep) : List Row :=
  if (step.role == Reviewer && (rowOf rows t.id t.«at» step.role).2 &&
      !(rowOf rows t.id t.«at» step.role).1.decision.person &&
      (rowOf rows t.id t.«at» step.role).1.decision.state != "") = true then
    putRow rows { (rowOf rows t.id t.«at» step.role).1 with decision := default }
  else rows

/-- What `enterReady` does before it withdraws the tasks owed at its place: an entry from a move withdraws the held
starts it supersedes (a member's own wait, or every wait of the task) and writes its row; an entry from a hand-off
clears the reviewer's decision no person made. -/
def readyHead (q : Stepping) (t : Task) (step : LineStep) : Bool → Stepping
  | false => Rows.EnterExact.rowsIf (if grouped t = true then mootAgentMember q t.id t.«at» Core.EntrySuperseded
      else mootAgentTask q t.id Core.EntrySuperseded) t step
  | true => { q with s.rows := handRows q.s.rows t step }

/-- What `enterReady` does once the tasks owed at its place are withdrawn, at a step that is not the merge: the run of
the place, the reviewer's linked decisions dropped, the owed start with its open, the running agent and the notice. -/
def readyRest (X : Stepping) (t : Task) (step : LineStep) (claim : String) (mb : Bool) (c : Handoff) (reason : String)
    (ended : Notice) (fa : Bool) (fd : FailedInput) (fresh : Bool := false) : Stepping :=
  let entry := max (highestEntry X.s.runs step.role) (roleEntry X.s.entries step.role) + 1
  let X1 := { X with s.runs := putRun X.s.runs { (default : Run) with
    task := t.id, place := t.«at», role := step.role, claim, entry, movedBack := mb, given := true,
    startHead := if grouped t then c.head else "" } }
  let X2 := if step.role == Reviewer then { X1 with s.linked := withoutLinkedDecisions X1.s.linked } else X1
  tellEnded (rememberRunningAgent (owe X2 EffectOweTask { (default : Owe) with
    claim, role := step.role, task := t.id, place := t.«at», phase := step.phase, entry, movedBack := mb,
    report := c, reason, failed := fd, fromAgentWait := fa, groupReports := X.carry, fresh }) t step claim) ended

/-- `enterReady` at a step that is not the merge, for an entry from a move or from a hand-off alike. -/
theorem enterReady_split (q : Stepping) (t : Task) (step : LineStep) (claim : String) (mb : Bool) (c : Handoff)
    (reason : String) (ended : Notice) (fa : Bool) (fd : FailedInput) (hm : step.phase ≠ Merging)
    (fresh : Bool := false) :
    enterReady q t step claim mb c reason ended fa fd fresh =
      readyRest (mootOwed (readyHead q t step fa)
        (fun o => o.task == t.id && o.place == t.«at» && o.role == step.role) Core.EntrySuperseded)
        t step claim mb c reason ended fa fd fresh := by
  have hm' : (step.phase == Merging) = false := by simpa using hm
  cases fa
  · unfold enterReady readyRest
    simp only [readyHead, Rows.EnterExact.rowsIf]
    simp only [Id.run_bind, Id.run_pure, Rows.id_pure, Rows.id_run, Rows.id_bind, hm', Bool.false_and,
      Bool.false_eq_true, ↓reduceIte, Bool.not_false]
    by_cases h : (enteredRow (if grouped t = true then mootAgentMember q t.id t.«at» Core.EntrySuperseded
        else mootAgentTask q t.id Core.EntrySuperseded).s t step).2 = true
    all_goals
      simp only [h, Bool.false_eq_true, ↓reduceIte]
      by_cases hrv : (step.role == Reviewer) = true
      · simp only [hrv, ↓reduceIte]
        all_goals rfl
      · simp only [hrv, Bool.false_eq_true, ↓reduceIte]
        all_goals rfl
  · unfold enterReady readyRest
    simp only [readyHead, handRows, Bool.not_true, Bool.false_eq_true, ↓reduceIte, Id.run_pure, Id.run_bind,
      Rows.id_pure, Rows.id_run, Rows.id_bind]
    rcases hrow : rowOf q.s.rows t.id t.«at» step.role with ⟨row, stands⟩
    cases hrv : (step.role == Reviewer) <;> cases stands <;> cases hp : row.decision.person <;>
      cases hq : (row.decision.state != "") <;>
      simp only [hrv, hp, hq, hm', Bool.true_and, Bool.and_true, Bool.false_and, Bool.and_false, Bool.not_true,
        Bool.not_false, Bool.false_eq_true, ↓reduceIte, Id.run_pure, Id.run_bind, Rows.id_pure, Rows.id_run,
        Rows.id_bind] <;>
      rfl

theorem readyHead_known_agents (q : Stepping) (t : Task) (step : LineStep) (fa : Bool) :
    (readyHead q t step fa).s.runningAgentsKnown = q.s.runningAgentsKnown ∧
      (readyHead q t step fa).s.runningAgents = q.s.runningAgents := by
  cases fa
  · simp only [readyHead]
    obtain ⟨rows, h⟩ := Rows.EnterExact.rowsIf_eq (if grouped t = true then
      mootAgentMember q t.id t.«at» Core.EntrySuperseded else mootAgentTask q t.id Core.EntrySuperseded) t step
    rw [h]
    split
    · rw [Rows.EnterExact.mootAgentMember_spec]
      exact ⟨rfl, rfl⟩
    · rw [Rows.EnterExact.mootAgentTask_spec]
      exact ⟨rfl, rfl⟩
  · exact ⟨rfl, rfl⟩

theorem readyHead_startedAt (q : Stepping) (t : Task) (step : LineStep) (fa : Bool) (u : Task) (step' : LineStep)
    (claim : String) : startedAt (readyHead q t step fa).s u step' claim = startedAt q.s u step' claim :=
  startedAt_congr u step' claim (readyHead_known_agents q t step fa).1 (readyHead_known_agents q t step fa).2

/-- An entry from a move leaves no held start at its own place. -/
theorem readyHead_false_waiters (q : Stepping) (t : Task) (step : LineStep) :
    ∀ w ∈ (readyHead q t step false).s.agentWaiters, ¬ (w.task = t.id ∧ w.place = t.«at») := by
  simp only [readyHead]
  obtain ⟨rows, h⟩ := Rows.EnterExact.rowsIf_eq (if grouped t = true then
    mootAgentMember q t.id t.«at» Core.EntrySuperseded else mootAgentTask q t.id Core.EntrySuperseded) t step
  rw [h]
  split
  · rw [Rows.EnterExact.mootAgentMember_spec]
    intro w hw hwp
    have hf := (List.mem_filter.1 hw).2
    simp [hwp.1, hwp.2] at hf
  · rw [Rows.EnterExact.mootAgentTask_spec]
    intro w hw hwp
    have hf := (List.mem_filter.1 hw).2
    simp [hwp.1] at hf

theorem readyRest_waiters (X : Stepping) (t : Task) (step : LineStep) (claim : String) (mb : Bool) (c : Handoff)
    (reason : String) (ended : Notice) (fa : Bool) (fd : FailedInput) (fresh : Bool := false) :
    (readyRest X t step claim mb c reason ended fa fd fresh).s.agentWaiters = X.s.agentWaiters := by
  unfold readyRest
  dsimp only
  rw [tell_waiters, remember_waiters]
  split <;> rfl

theorem readyRest_agents (X : Stepping) (t : Task) (step : LineStep) (claim : String) (mb : Bool) (c : Handoff)
    (reason : String) (ended : Notice) (fa : Bool) (fd : FailedInput) (fresh : Bool := false) :
    (readyRest X t step claim mb c reason ended fa fd fresh).s.runningAgents = startedAt X.s t step claim := by
  unfold readyRest
  dsimp only
  rw [tell_agents, remember_agents]
  split <;> exact startedAt_congr t step claim rfl rfl

theorem readyRest_owed (X : Stepping) (t : Task) (step : LineStep) (claim : String) (mb : Bool) (c : Handoff)
    (reason : String) (ended : Notice) (fa : Bool) (fd : FailedInput) (fresh : Bool := false) :
    ∃ n ∈ (readyRest X t step claim mb c reason ended fa fd fresh).s.owed,
      n.task = t.id ∧ n.place = t.«at» ∧ n.role = step.role := by
  unfold readyRest
  dsimp only
  rw [tell_owed, remember_owed]
  exact mem_owe _ _ _

/-! ## A member's wait -/

private theorem forgetMember_agents_eq (q : Stepping) (task : String) (place : Int64) :
    (forgetMember q task place).s.runningAgents =
      if !q.s.runningAgentsKnown then q.s.runningAgents
      else q.s.runningAgents.filter (fun o => !(o.task == task && o.place == place)) := by
  unfold forgetMember
  rw [apply_ite (fun st : Stepping => st.s.runningAgents)]

/-- `waitMember` withdraws this member's old waits and agent reservation, emits an `await_agent` and an open effect,
and puts the wait in the queue by `(Since, Task, Episode)`. The `await_agent`'s id is the episode. -/
theorem waitMember_parts (q : Stepping) (t : Task) (place : Int64) (step : LineStep) (start : Owe)
    (since : Core.Time) :
    ∃ (ms : List Effect) (aa op : Effect) (w : AgentWaiter),
      (waitMember q t place step start since).effects = q.effects ++ ms ++ [aa] ++ [op] ∧
      ms.length ≤ q.s.agentWaiters.length ∧
      (waitMember q t place step start since).s = { q.s with
        agentWaiters := put (q.s.agentWaiters.filter (fun w => !(w.task == t.id && w.place == place))) w waitCmp,
        runningAgents := (forgetMember q t.id place).s.runningAgents,
        lastEffect := q.s.lastEffect + Int64.ofNat ms.length + 1 + 1 } ∧
      (waitMember q t place step start since).s.agentWaiters =
        put (q.s.agentWaiters.filter (fun w => !(w.task == t.id && w.place == place))) w waitCmp ∧
      w.task = t.id ∧ w.place = place ∧ w.episode = q.s.lastEffect + Int64.ofNat ms.length + 1 ∧
      aa.id = w.episode := by
  unfold waitMember
  simp only [Id.run_pure]
  rw [Rows.EnterExact.mootAgentMember_spec]
  dsimp only [emit]
  simp only [forgetMember_agents_eq]
  exact ⟨_, _, _, _, rfl, Rows.EnterExact.waitWithdrawals_length _ _ _ _ _ _, rfl, rfl, rfl, rfl, rfl, rfl⟩

theorem waitMember_owed (q : Stepping) (t : Task) (place : Int64) (step : LineStep) (start : Owe)
    (since : Core.Time) : (waitMember q t place step start since).s.owed = q.s.owed := by
  obtain ⟨_, _, _, _, -, -, hs, -⟩ := waitMember_parts q t place step start since
  rw [hs]

theorem waitMember_agents (q : Stepping) (t : Task) (place : Int64) (step : LineStep) (start : Owe)
    (since : Core.Time) :
    (waitMember q t place step start since).s.runningAgents = (forgetMember q t.id place).s.runningAgents := by
  obtain ⟨_, _, _, _, -, -, hs, -⟩ := waitMember_parts q t place step start since
  rw [hs]

theorem waitMember_agents_sublist (q : Stepping) (t : Task) (place : Int64) (step : LineStep) (start : Owe)
    (since : Core.Time) :
    (waitMember q t place step start since).s.runningAgents.Sublist q.s.runningAgents := by
  rw [waitMember_agents]
  unfold forgetMember
  split
  · exact List.Sublist.refl _
  · exact List.filter_sublist

theorem waitMember_fields (q : Stepping) (t : Task) (place : Int64) (step : LineStep) (start : Owe)
    (since : Core.Time) :
    (waitMember q t place step start since).s.generation = q.s.generation ∧
      (waitMember q t place step start since).s.tasks = q.s.tasks ∧
      (waitMember q t place step start since).s.ownArchitect = q.s.ownArchitect := by
  obtain ⟨_, _, _, _, -, -, hs, -⟩ := waitMember_parts q t place step start since
  rw [hs]
  exact ⟨rfl, rfl, rfl⟩

/-! ## `Adds`: an entry adds only at the members' own places -/

/-- `out` follows `q` adding held starts and owed tasks only of task `x` at places where `P` holds, writing no task
and no open run, keeping the generation, and keeping every run of another task or place. -/
def Adds (q out : Stepping) (x : String) (P : Int64 → Prop) : Prop :=
  out.s.tasks = q.s.tasks ∧ out.s.openRuns = q.s.openRuns ∧
    (∀ w ∈ out.s.agentWaiters, w ∈ q.s.agentWaiters ∨ (w.task = x ∧ P w.place)) ∧
    (∀ o ∈ out.s.owed, o ∈ q.s.owed ∨ (o.task = x ∧ P o.place)) ∧
    out.s.generation = q.s.generation ∧
    (∀ r ∈ q.s.runs, ¬ (r.task = x ∧ P r.place) → r ∈ out.s.runs)

theorem Adds.refl (q : Stepping) (x : String) (P : Int64 → Prop) : Adds q q x P :=
  ⟨rfl, rfl, fun _ hw => Or.inl hw, fun _ ho => Or.inl ho, rfl, fun _ hr _ => hr⟩

theorem Adds.trans {q r out : Stepping} {x : String} {P Q : Int64 → Prop} (h1 : Adds q r x P)
    (h2 : Adds r out x Q) : Adds q out x (fun p => P p ∨ Q p) := by
  obtain ⟨t1, o1, w1, d1, g1, r1⟩ := h1
  obtain ⟨t2, o2, w2, d2, g2, r2⟩ := h2
  refine ⟨t2.trans t1, o2.trans o1, fun w hw => ?_, fun o ho => ?_, g2.trans g1, fun u hu hn => ?_⟩
  · rcases w2 w hw with h | ⟨hx, hp⟩
    · rcases w1 w h with h' | ⟨hx', hp'⟩
      · exact Or.inl h'
      · exact Or.inr ⟨hx', Or.inl hp'⟩
    · exact Or.inr ⟨hx, Or.inr hp⟩
  · rcases d2 o ho with h | ⟨hx, hp⟩
    · rcases d1 o h with h' | ⟨hx', hp'⟩
      · exact Or.inl h'
      · exact Or.inr ⟨hx', Or.inl hp'⟩
    · exact Or.inr ⟨hx, Or.inr hp⟩
  · exact r2 u (r1 u hu fun h => hn ⟨h.1, Or.inl h.2⟩) fun h => hn ⟨h.1, Or.inr h.2⟩

theorem Adds.mono {q out : Stepping} {x : String} {P Q : Int64 → Prop} (h : Adds q out x P)
    (hPQ : ∀ p, P p → Q p) : Adds q out x Q := by
  obtain ⟨t1, o1, w1, d1, g1, r1⟩ := h
  refine ⟨t1, o1, fun w hw => ?_, fun o ho => ?_, g1, fun u hu hn => r1 u hu fun h => hn ⟨h.1, hPQ _ h.2⟩⟩
  · rcases w1 w hw with h | ⟨hx, hp⟩
    · exact Or.inl h
    · exact Or.inr ⟨hx, hPQ _ hp⟩
  · rcases d1 o ho with h | ⟨hx, hp⟩
    · exact Or.inl h
    · exact Or.inr ⟨hx, hPQ _ hp⟩

theorem adds_trans' {q r out : Stepping} {x : String} {P : Int64 → Prop} (h1 : Adds q r x P)
    (h2 : Adds r out x P) : Adds q out x P :=
  (h1.trans h2).mono fun _ h => h.elim id id

/-- What `Adds` leaves of `memberStarted`: a member not started stays not started where nothing is added at its
place. -/
theorem Adds.memberStarted {q out : Stepping} {x : String} {P : Int64 → Prop} (h : Adds q out x P) {t : Task}
    (ht : t.id = x) {p : Int64} (hp : ¬ P p) (hf : Workflow.memberStarted q.s t p = false) :
    Workflow.memberStarted out.s t p = false := by
  obtain ⟨-, hr, hw, ho, hg, -⟩ := h
  unfold Workflow.memberStarted at hf ⊢
  obtain ⟨hback, howe⟩ := Bool.or_eq_false_iff.mp hf
  apply Bool.or_eq_false_iff.mpr
  refine ⟨?_, List.any_eq_false.2 ?_⟩
  · unfold memberHasOtherStart at hback ⊢
    by_cases htaken : tookReport t p = true
    · have himpossible : true = false := by simpa only [if_pos htaken] using hback
      cases himpossible
    · rw [if_neg htaken, hg, hr]
      rw [if_neg htaken] at hback
      let hasWait := fun w : AgentWaiter =>
        w.task == t.id && w.place == p && w.generation == q.s.generation && w.episode != 0
      change (if q.s.agentWaiters.any hasWait then true else
        q.s.openRuns.any (fun u => u.task == t.id && u.place == p && u.generation == q.s.generation)) =
          false at hback
      split at hback
      · cases hback
      · rename_i hq
        have hout : out.s.agentWaiters.any hasWait = false := List.any_eq_false.2 fun w hm hk => by
          rcases hw w hm with hw | ⟨-, hp'⟩
          · exact hq (List.any_eq_true.2 ⟨w, hw, hk⟩)
          · change (w.task == t.id && w.place == p && w.generation == q.s.generation && w.episode != 0) = true at hk
            simp only [Bool.and_eq_true, beq_iff_eq] at hk
            exact hp (hk.1.1.2 ▸ hp')
        rw [if_neg (Bool.eq_false_iff.mp hout)]
        exact hback
  · intro o hm hk
    rcases ho o hm with h | ⟨-, hp'⟩
    · exact List.any_eq_false.1 howe o h hk
    · simp only [Bool.and_eq_true, beq_iff_eq] at hk
      exact hp (hk.2 ▸ hp')

theorem Adds.of_sub {q out : Stepping} {x : String} {P : Int64 → Prop} (h1 : out.s.tasks = q.s.tasks)
    (h2 : out.s.openRuns = q.s.openRuns) (h3 : ∀ w ∈ out.s.agentWaiters, w ∈ q.s.agentWaiters)
    (h4 : ∀ o ∈ out.s.owed, o ∈ q.s.owed) (h5 : out.s.generation = q.s.generation)
    (h6 : out.s.runs = q.s.runs) : Adds q out x P :=
  ⟨h1, h2, fun w hw => Or.inl (h3 w hw), fun o ho => Or.inl (h4 o ho), h5, fun r hr _ => by rw [h6]; exact hr⟩

theorem adds_emit (st : Stepping) (e : Effect) {x : String} {P : Int64 → Prop} : Adds st (emit st e).2 x P :=
  Adds.of_sub rfl rfl (fun _ hw => hw) (fun _ ho => ho) rfl rfl

theorem adds_tellEnded (st : Stepping) (n : Notice) {x : String} {P : Int64 → Prop} :
    Adds st (tellEnded st n) x P := by
  unfold tellEnded
  split
  · exact adds_emit _ _
  · exact Adds.refl _ _ _

theorem adds_mootOwed (st : Stepping) (m : Owed → Bool) (by_ : Core.Withdrawal) {x : String} {P : Int64 → Prop} :
    Adds st (mootOwed st m by_) x P := by
  have hsub := Rows.mootOwed_owed_sub st m by_
  obtain ⟨ow, L, ms, h, -⟩ := Rows.EnterExact.mootOwed_eq st m by_
  exact Adds.of_sub (by rw [h]) (by rw [h]) (fun w hw => by rw [h] at hw; exact hw) hsub (by rw [h]) (by rw [h])

theorem adds_mootAgentMember (st : Stepping) (task : String) (place : Int64) (by_ : Core.Withdrawal) {x : String}
    {P : Int64 → Prop} : Adds st (mootAgentMember st task place by_) x P := by
  rw [Rows.EnterExact.mootAgentMember_spec]
  exact Adds.of_sub rfl rfl (fun _ hw => (List.mem_filter.1 hw).1) (fun _ ho => ho) rfl rfl

theorem adds_mootAgentTask (st : Stepping) (task : String) (by_ : Core.Withdrawal) {x : String}
    {P : Int64 → Prop} : Adds st (mootAgentTask st task by_) x P := by
  rw [Rows.EnterExact.mootAgentTask_spec]
  exact Adds.of_sub rfl rfl (fun _ hw => (List.mem_filter.1 hw).1) (fun _ ho => ho) rfl rfl

theorem adds_rowsIf (X : Stepping) (t : Task) (step : LineStep) {x : String} {P : Int64 → Prop} :
    Adds X (Rows.EnterExact.rowsIf X t step) x P := by
  obtain ⟨rows, h⟩ := Rows.EnterExact.rowsIf_eq X t step
  rw [h]
  exact Adds.of_sub rfl rfl (fun _ hw => hw) (fun _ ho => ho) rfl rfl

theorem adds_remember (st : Stepping) (t : Task) (step : LineStep) (claim : String) {x : String}
    {P : Int64 → Prop} : Adds st (rememberRunningAgent st t step claim) x P := by
  obtain ⟨ra, h⟩ := Rows.EnterExact.remember_eq st t step claim
  rw [h]
  exact Adds.of_sub rfl rfl (fun _ hw => hw) (fun _ ho => ho) rfl rfl

theorem adds_owe (st : Stepping) (kind : EffectKind) (o : Owe) :
    Adds st (owe st kind o) o.task (· = o.place) := by
  obtain ⟨n, h, hnt, hnp, -⟩ := owe_owed_eq st kind o
  refine ⟨rfl, rfl, fun _ hw => Or.inl hw, fun o' ho' => ?_, rfl, fun _ hr _ => hr⟩
  rw [h, List.mem_append, List.mem_singleton] at ho'
  rcases ho' with h' | rfl
  · exact Or.inl h'
  · exact Or.inr ⟨hnt, hnp⟩

theorem adds_waitMember (q : Stepping) (t : Task) (place : Int64) (step : LineStep) (start : Owe)
    (since : Core.Time) : Adds q (waitMember q t place step start since) t.id (· = place) := by
  obtain ⟨_, _, _, w, -, -, hs, hw, hwt, hwp, -⟩ := waitMember_parts q t place step start since
  refine ⟨by rw [hs], by rw [hs], fun y hy => ?_, fun o ho => Or.inl (by rw [hs] at ho; exact ho), by rw [hs],
    fun r hr _ => by rw [hs]; exact hr⟩
  rw [hw] at hy
  rcases (Rows.EnterExact.mem_put _ _ _).2 y hy with h | h
  · exact Or.inl (List.mem_filter.1 h).1
  · subst h
    exact Or.inr ⟨hwt, hwp⟩

theorem adds_readyHead (q : Stepping) (t : Task) (step : LineStep) (fa : Bool) {x : String} {P : Int64 → Prop} :
    Adds q (readyHead q t step fa) x P := by
  cases fa
  · simp only [readyHead]
    refine adds_trans' ?_ (adds_rowsIf _ t step)
    split
    · exact adds_mootAgentMember _ _ _ _
    · exact adds_mootAgentTask _ _ _
  · simp only [readyHead]
    exact Adds.of_sub rfl rfl (fun _ hw => hw) (fun _ ho => ho) rfl rfl

theorem adds_readyRest (X : Stepping) (t : Task) (step : LineStep) (claim : String) (mb : Bool) (c : Handoff)
    (reason : String) (ended : Notice) (fa : Bool) (fd : FailedInput) (fresh : Bool := false) :
    Adds X (readyRest X t step claim mb c reason ended fa fd fresh) t.id (· = t.«at») := by
  unfold readyRest
  dsimp only
  refine adds_trans' ?_ (adds_tellEnded _ _)
  refine adds_trans' ?_ (adds_remember _ _ _ _)
  refine adds_trans' ?_ (adds_owe _ _ _)
  split
  · exact ⟨rfl, rfl, fun _ hw => Or.inl hw, fun _ ho => Or.inl ho, rfl,
      fun _ hr hn => mem_putRun_of hr fun h => hn ⟨h.1, h.2⟩⟩
  · exact ⟨rfl, rfl, fun _ hw => Or.inl hw, fun _ ho => Or.inl ho, rfl,
      fun _ hr hn => mem_putRun_of hr fun h => hn ⟨h.1, h.2⟩⟩

theorem adds_memberBusy (q : Stepping) (t : Task) (p : Int64) (mb : Bool) (c : Handoff) (reason : String)
    (told : Notice) (fd : FailedInput) (fresh : Bool := false) :
    Adds q (Rows.EnterExact.memberBusyBlock q t p mb c reason told fd fresh) t.id (· = p) := by
  unfold Rows.EnterExact.memberBusyBlock
  dsimp only
  refine adds_trans' ?_ (adds_tellEnded _ _)
  refine adds_trans' ?_ (adds_waitMember _ _ _ _ _ _)
  refine adds_trans' ?_ (adds_mootOwed _ _ _)
  exact adds_rowsIf _ _ _

private abbrev acceptingWithdrawals (q : Stepping) (t : Task) (p : Int64) : Stepping :=
  mootOwed (mootAgentMember q t.id p Core.EntrySuperseded)
    (fun o => o.task == t.id && o.place == p) Core.EntrySuperseded

private theorem adds_acceptingWithdrawals (q : Stepping) (t : Task) (p : Int64) :
    Adds q (acceptingWithdrawals q t p) t.id (· = p) :=
  adds_trans' (adds_mootAgentMember _ _ _ _) (adds_mootOwed _ _ _)

/-- A member's entry at a step place adds held starts and owed tasks only of its task at its own place, keeps every
run of another place, and writes no task. No premise on the ids: where the queue's `put` meets a held start equal to
the member's new one in Since, task and episode it replaces that start, which drops a wait and adds none. -/
theorem enterMember_adds (q : Stepping) (t : Task) (p : Int64) (mb : Bool) (c : Handoff) (reason : String)
    (told : Notice) (fa : Bool) (fd : FailedInput) (hp : isStepPlace t p = true) (fresh : Bool := false) :
    Adds q (enterMember q t p mb c reason told fa fd fresh) t.id (· = p) := by
  have hm := (isStepPlace_eq_true hp).2.2
  rw [Rows.EnterExact.enterMember_cases q t p mb c reason told fa fd fresh]
  split
  · dsimp only
    split
    · exact adds_trans' (adds_acceptingWithdrawals q t p) (adds_tellEnded _ _)
    · rw [clearSignOff_s]
      refine adds_trans' ?_ (adds_emit _ _)
      refine adds_trans' (adds_acceptingWithdrawals q t p) ?_
      refine adds_trans' ?_ (adds_tellEnded _ _)
      exact ⟨rfl, rfl, fun _ hw => Or.inl hw, fun _ ho => Or.inl ho, rfl,
        fun _ hr hn => mem_putRun_of hr fun h => hn ⟨h.1, h.2⟩⟩
  · split
    · exact adds_memberBusy _ _ _ _ _ _ _ _ fresh
    · rw [enterReady_split _ _ _ _ _ _ _ _ _ _ hm fresh]
      refine adds_trans' ?_ (adds_readyRest _ _ _ _ _ _ _ _ _ _ fresh)
      refine adds_trans' ?_ (adds_mootOwed _ _ _)
      exact adds_readyHead _ _ _ _

/-- The members' entries add only at the members' places. -/
theorem enterMembers_adds (t : Task) (mb : Bool) (c : Handoff) (reason : String)
    (ps : List Int64) (q : Stepping) (told : Notice) (hs : ∀ p ∈ ps, isStepPlace t p = true)
    (fresh : Bool := false) : Adds q (enterMembers q t mb c reason ps told fresh) t.id (· ∈ ps) := by
  induction ps generalizing q told with
  | nil => exact Adds.refl q t.id _
  | cons p ps ih =>
    simp only [enterMembers]
    exact ((enterMember_adds q t p mb c reason told false default (hs p List.mem_cons_self) fresh).trans
      (ih _ default fun r hr => hs r (List.mem_cons_of_mem _ hr))).mono fun r hr => by
        rcases hr with rfl | hr
        · exact List.mem_cons_self
        · exact List.mem_cons_of_mem _ hr

/-- A hand-off of a group's start adds only at the places of the members it enters. -/
theorem handMembers_adds (ti : Nat) (start : Owe) :
    ∀ (ps : List Int64) (st : Stepping), (∀ p ∈ ps, isStepPlace (st.s.tasks.getD ti default) p = true) →
      Adds st (handMembers ti start ps st) (st.s.tasks.getD ti default).id (· ∈ ps)
  | [], st, _ => Adds.refl st _ _
  | p :: ps, st, hs => by
    simp only [handMembers]
    split
    · exact (handMembers_adds ti start ps st fun r hr => hs r (List.mem_cons_of_mem _ hr)).mono
        fun r hr => List.mem_cons_of_mem _ hr
    · have hsp := hs p List.mem_cons_self
      have ht := Rows.enterMember_tasks_fresh st (st.s.tasks.getD ti default) p start.movedBack start.report
        start.reason default true start.failed start.fresh hsp
      have h2 := handMembers_adds ti start ps (enterMember st (st.s.tasks.getD ti default) p start.movedBack
        start.report start.reason default true start.failed start.fresh) fun r hr => by
          rw [ht]; exact hs r (List.mem_cons_of_mem _ hr)
      rw [ht] at h2
      exact ((enterMember_adds st (st.s.tasks.getD ti default) p start.movedBack start.report start.reason
        default true start.failed hsp start.fresh).trans h2).mono fun r hr => by
          rcases hr with rfl | hr
          · exact List.mem_cons_self
          · exact List.mem_cons_of_mem _ hr

/-! ## Where a member's entry gets its held starts -/

/-- A busy member's entry keeps its input's held starts or adds one whose episode is an id it mints. -/
theorem busy_waits (q : Stepping) (t : Task) (p : Int64) (mb : Bool) (c : Handoff) (reason : String)
    (told : Notice) (fd : FailedInput) (fresh : Bool := false) :
    ∀ w ∈ (Rows.EnterExact.memberBusyBlock q t p mb c reason told fd fresh).s.agentWaiters, w ∈ q.s.agentWaiters ∨
      ∃ k, 1 ≤ k ∧ k ≤ (Rows.EnterExact.memberBusyBlock q t p mb c reason told fd fresh).effects.length - q.effects.length ∧
        w.episode = q.s.lastEffect + Int64.ofNat k := by
  unfold Rows.EnterExact.memberBusyBlock
  dsimp only
  have hmX : Rows.EnterExact.Mints q (mootOwed (Rows.EnterExact.rowsIf q (memberView t p) (stepAt t p).1)
      (fun o => o.task == t.id && o.place == p) Core.EntrySuperseded) :=
    Rows.EnterExact.mints_trans (Rows.EnterExact.mints_rowsIf _ _ _) (Rows.EnterExact.mints_mootOwed _ _ _)
  have hXw : (mootOwed (Rows.EnterExact.rowsIf q (memberView t p) (stepAt t p).1)
      (fun o => o.task == t.id && o.place == p) Core.EntrySuperseded).s.agentWaiters =
      q.s.agentWaiters := by
    rw [(mootOwed_fields _ _ _).1, rowsIf_waiters]
  generalize mootOwed (Rows.EnterExact.rowsIf q (memberView t p) (stepAt t p).1)
      (fun o => o.task == t.id && o.place == p) Core.EntrySuperseded = X
    at hmX hXw ⊢
  obtain ⟨m1, e1, l1, -, -⟩ := hmX
  obtain ⟨ms, aa, op, w, he, -, -, hw, -, -, hwe, -⟩ := waitMember_parts X t p (stepAt t p).1
    (Rows.EnterExact.memberWaitOwe q t p mb c reason fd X.carry fresh) X.«at»
  obtain ⟨tail, ht1, -⟩ := Rows.EnterExact.tellEnded_shape (waitMember X t p (stepAt t p).1
    (Rows.EnterExact.memberWaitOwe q t p mb c reason fd X.carry fresh) X.«at») told
  intro y hy
  rw [tell_waiters, hw] at hy
  rcases (Rows.EnterExact.mem_put _ _ _).2 y hy with h | h
  · left
    rw [← hXw]
    exact (List.mem_filter.1 h).1
  · right
    refine ⟨m1.length + (ms.length + 1), by omega, ?_, ?_⟩
    · rw [ht1, he, e1]
      simp only [List.length_append, List.length_singleton]
      omega
    · rw [h, hwe, Rows.EnterExact.ofNat_succ_add, l1, Int64.add_assoc, ← Int64.ofNat_add]

theorem readyHead_waiters_sub (q : Stepping) (t : Task) (step : LineStep) (fa : Bool) :
    ∀ w ∈ (readyHead q t step fa).s.agentWaiters, w ∈ q.s.agentWaiters := fun w hw =>
  ((adds_readyHead q t step fa (x := "") (P := fun _ => False)).2.2.1 w hw).resolve_right fun h => h.2

/-- A member's entry at a step that is not the merge keeps its input's held starts or adds one whose episode is an id
it mints. -/
theorem enterMember_waits (q : Stepping) (t : Task) (p : Int64) (mb : Bool) (c : Handoff) (reason : String)
    (told : Notice) (fa : Bool) (fd : FailedInput) (hm : (stepAt t p).1.phase ≠ Merging) (fresh : Bool := false) :
    ∀ w ∈ (enterMember q t p mb c reason told fa fd fresh).s.agentWaiters, w ∈ q.s.agentWaiters ∨
      ∃ k, 1 ≤ k ∧ k ≤ (enterMember q t p mb c reason told fa fd fresh).effects.length - q.effects.length ∧
        w.episode = q.s.lastEffect + Int64.ofNat k := by
  rw [Rows.EnterExact.enterMember_cases q t p mb c reason told fa fd fresh]
  split
  · dsimp only
    have hwq : (acceptingWithdrawals q t p).s.agentWaiters =
        q.s.agentWaiters.filter (fun w => !(w.task == t.id && w.place == p)) := by
      unfold acceptingWithdrawals
      rw [(mootOwed_fields _ _ _).1, Rows.EnterExact.mootAgentMember_spec]
    split <;> intro w hw
    · rw [tell_waiters, hwq] at hw
      exact Or.inl (List.mem_filter.1 hw).1
    · rw [clearSignOff_s] at hw
      simp only [emit, tell_waiters] at hw
      change w ∈ (acceptingWithdrawals q t p).s.agentWaiters at hw
      rw [hwq] at hw
      exact Or.inl (List.mem_filter.1 hw).1
  · split
    · exact busy_waits q t p mb c reason told fd fresh
    · rw [enterReady_split _ _ _ _ _ _ _ _ _ _ hm fresh]
      intro w hw
      rw [readyRest_waiters (fresh := fresh), (mootOwed_fields _ _ _).1] at hw
      exact Or.inl (readyHead_waiters_sub _ _ _ _ w hw)

/-! ## What the entries mint -/

theorem mints_readyHead (q : Stepping) (t : Task) (step : LineStep) (fa : Bool) :
    Rows.EnterExact.Mints q (readyHead q t step fa) := by
  cases fa
  · simp only [readyHead]
    refine Rows.EnterExact.mints_trans ?_ (Rows.EnterExact.mints_rowsIf _ t step)
    split
    · exact Rows.EnterExact.mints_mootAgentMember _ _ _ _
    · exact Rows.EnterExact.mints_mootAgentTask _ _ _
  · simp only [readyHead]
    exact Rows.EnterExact.mints_same rfl rfl fun w hw => ⟨w, hw, rfl⟩

theorem mints_readyRest (X : Stepping) (t : Task) (step : LineStep) (claim : String) (mb : Bool) (c : Handoff)
    (reason : String) (ended : Notice) (fa : Bool) (fd : FailedInput) (fresh : Bool := false) :
    Rows.EnterExact.Mints X (readyRest X t step claim mb c reason ended fa fd fresh) := by
  unfold readyRest
  dsimp only
  split
  · refine Rows.EnterExact.mints_trans ?_ (Rows.EnterExact.mints_oweTail _ _ t step claim ended)
    exact Rows.EnterExact.mints_same rfl rfl fun w hw => ⟨w, hw, rfl⟩
  · refine Rows.EnterExact.mints_trans ?_ (Rows.EnterExact.mints_oweTail _ _ t step claim ended)
    exact Rows.EnterExact.mints_same rfl rfl fun w hw => ⟨w, hw, rfl⟩

/-- A member's entry, from a move or a hand-off, at a step that is not the merge, mints its ids only through `emit`,
one after another from the last id (`Mints`). -/
theorem mints_enterMember' (q : Stepping) (t : Task) (p : Int64) (mb : Bool) (c : Handoff) (reason : String)
    (told : Notice) (fa : Bool) (fd : FailedInput) (hm : (stepAt t p).1.phase ≠ Merging) (fresh : Bool := false) :
    Rows.EnterExact.Mints q (enterMember q t p mb c reason told fa fd fresh) := by
  rw [Rows.EnterExact.enterMember_cases q t p mb c reason told fa fd fresh]
  split
  · dsimp only
    let B := acceptingWithdrawals q t p
    have hB : Rows.EnterExact.Mints q B := Rows.EnterExact.mints_trans
      (Rows.EnterExact.mints_mootAgentMember _ _ _ _) (Rows.EnterExact.mints_mootOwed _ _ _)
    apply Rows.EnterExact.mints_trans hB
    split
    · exact Rows.EnterExact.mints_tellEnded _ told
    · let run : Run := { (default : Run) with
          task := t.id, place := p, role := (stepAt t p).1.role, claim := claimOf q.s (memberView t p) p }
      let Q := clearSignOff B (memberView t p)
      let base : Stepping := { Q with s.runs := putRun Q.s.runs run }
      have hbase : Rows.EnterExact.Mints B base := by
        dsimp only [base, Q]
        rw [clearSignOff_s]
        exact Rows.EnterExact.mints_same rfl rfl fun w hw => ⟨w, hw, rfl⟩
      exact Rows.EnterExact.mints_trans (Rows.EnterExact.mints_trans hbase (Rows.EnterExact.mints_tellEnded base told))
        (Rows.EnterExact.mints_emit (tellEnded base told) _)
  · split
    · exact Rows.EnterExact.mints_memberBusyBlock _ _ _ _ _ _ _ _ fresh
    · rw [enterReady_split _ _ _ _ _ _ _ _ _ _ hm fresh]
      exact Rows.EnterExact.mints_trans (mints_readyHead _ _ _ _)
        (Rows.EnterExact.mints_trans (Rows.EnterExact.mints_mootOwed _ _ _) (mints_readyRest _ _ _ _ _ _ _ _ _ _ fresh))

/-- A hand-off of a group's start mints its ids only through `emit` (`Mints`). -/
theorem mints_handMembers (ti : Nat) (start : Owe) :
    ∀ (ps : List Int64) (st : Stepping), (∀ p ∈ ps, isStepPlace (st.s.tasks.getD ti default) p = true) →
      Rows.EnterExact.Mints st (handMembers ti start ps st)
  | [], st, _ => Rows.EnterExact.mints_refl st
  | p :: ps, st, hs => by
    simp only [handMembers]
    split
    · exact mints_handMembers ti start ps st fun r hr => hs r (List.mem_cons_of_mem _ hr)
    · have hsp := hs p List.mem_cons_self
      have ht := Rows.enterMember_tasks_fresh st (st.s.tasks.getD ti default) p start.movedBack start.report
        start.reason default true start.failed start.fresh hsp
      exact Rows.EnterExact.mints_trans (mints_enterMember' _ _ _ _ _ _ _ _ _ (isStepPlace_eq_true hsp).2.2 start.fresh)
        (mints_handMembers ti start ps _ fun r hr => by rw [ht]; exact hs r (List.mem_cons_of_mem _ hr))

/-! ## `Only`: an entry changes only the members' own places -/

/-- Apply one edit at a member's place: delete that task and place, or put the supplied occupant in queue order. -/
def applyMemberOccupantEdit (x : String) (l : List AgentOccupant) (e : Int64 × Option AgentOccupant) :
    List AgentOccupant :=
  match e.2 with
  | none => l.filter (fun o => !(o.task == x && o.place == e.1))
  | some v => put l v cmpTP

/-- The exact sequence of occupant edits, restricted to task `x` at places where `P` holds. -/
def OnlyMemberOccupants (before after : List AgentOccupant) (x : String) (P : Int64 → Prop) : Prop :=
  ∃ edits : List (Int64 × Option AgentOccupant),
    (∀ e ∈ edits, P e.1 ∧ ∀ v, e.2 = some v → v.task = x ∧ v.place = e.1 ∧ v.childrenHeld = false) ∧
    after = edits.foldl (applyMemberOccupantEdit x) before

theorem OnlyMemberOccupants.refl (l : List AgentOccupant) (x : String) (P : Int64 → Prop) :
    OnlyMemberOccupants l l x P :=
  ⟨[], fun _ he => (List.not_mem_nil he).elim, rfl⟩

theorem OnlyMemberOccupants.mono {l r : List AgentOccupant} {x : String} {P Q : Int64 → Prop}
    (h : OnlyMemberOccupants l r x P) (hPQ : ∀ p, P p → Q p) : OnlyMemberOccupants l r x Q := by
  obtain ⟨es, he, hr⟩ := h
  exact ⟨es, fun e hem => ⟨hPQ _ (he e hem).1, (he e hem).2⟩, hr⟩

theorem OnlyMemberOccupants.trans {l m r : List AgentOccupant} {x : String} {P Q : Int64 → Prop}
    (h1 : OnlyMemberOccupants l m x P) (h2 : OnlyMemberOccupants m r x Q) :
    OnlyMemberOccupants l r x (fun p => P p ∨ Q p) := by
  obtain ⟨es, he, hm⟩ := h1
  obtain ⟨fs, hf, hr⟩ := h2
  refine ⟨es ++ fs, ?_, by rw [foldl_app, ← hm]; exact hr⟩
  intro e hem
  rcases List.mem_append.1 hem with hem | hem
  · exact ⟨Or.inl (he e hem).1, (he e hem).2⟩
  · exact ⟨Or.inr (hf e hem).1, (hf e hem).2⟩

theorem OnlyMemberOccupants.mem_iff {l r : List AgentOccupant} {x : String} {P : Int64 → Prop}
    (h : OnlyMemberOccupants l r x P) (o : AgentOccupant) (ho : ¬ (o.task = x ∧ P o.place)) :
    o ∈ r ↔ o ∈ l := by
  obtain ⟨es, he, rfl⟩ := h
  have keep (ys : List (Int64 × Option AgentOccupant)) (as : List AgentOccupant)
      (hy : ∀ e ∈ ys, P e.1 ∧ ∀ v, e.2 = some v → v.task = x ∧ v.place = e.1 ∧ v.childrenHeld = false) :
      o ∈ ys.foldl (applyMemberOccupantEdit x) as ↔ o ∈ as := by
    induction ys generalizing as with
    | nil => rfl
    | cons e ys ih =>
      have hhead := hy e List.mem_cons_self
      have hout : ¬ (o.task = x ∧ o.place = e.1) := fun h => ho ⟨h.1, h.2.symm ▸ hhead.1⟩
      change o ∈ ys.foldl (applyMemberOccupantEdit x) (applyMemberOccupantEdit x as e) ↔ o ∈ as
      rw [ih _ (fun f hf => hy f (List.mem_cons_of_mem _ hf))]
      unfold applyMemberOccupantEdit
      split
      · have hk : (!(o.task == x && o.place == e.1)) = true := by
          cases hf : (o.task == x && o.place == e.1)
          · rfl
          · simp only [Bool.and_eq_true, beq_iff_eq] at hf
            exact (hout hf).elim
        simp only [List.mem_filter, hk, and_true]
      · rename_i v hv
        obtain ⟨ht, hp, _⟩ := hhead.2 v hv
        constructor
        · intro hm
          rcases (Rows.EnterExact.mem_put _ _ _).2 o hm with hm | rfl
          · exact hm
          · exact (hout ⟨ht, hp⟩).elim
        · intro hm
          refine Rows.EnterExact.mem_put_of_ne hm fun hc => ?_
          simp only [cmpTP, Ordering.then_eq_eq] at hc
          exact hout ⟨(Std.LawfulEqOrd.eq_of_compare hc.1).trans ht,
            (Std.LawfulEqOrd.eq_of_compare hc.2).trans hp⟩
  exact keep es l he

theorem forgetMember_onlyOccupants (q : Stepping) (x : String) (p : Int64) :
    OnlyMemberOccupants q.s.runningAgents (forgetMember q x p).s.runningAgents x (· = p) := by
  unfold forgetMember
  split
  · exact OnlyMemberOccupants.refl _ _ _
  · refine ⟨[(p, none)], ?_, rfl⟩
    intro e he
    obtain rfl := List.mem_singleton.mp he
    exact ⟨rfl, fun _ h => nomatch h⟩


/-- `out` differs from `q` only at places `p` of task `x` with `P p`: tasks, agent knowledge, architect, generation,
issue and open runs are unchanged. Waits, owes and occupants outside the edited places are kept. -/
structure Only (q out : Stepping) (x : String) (P : Int64 → Prop) : Prop where
  tasks : out.s.tasks = q.s.tasks
  known : out.s.runningAgentsKnown = q.s.runningAgentsKnown
  architect : out.s.ownArchitect = q.s.ownArchitect
  generation : out.s.generation = q.s.generation
  issue : out.s.issue = q.s.issue
  openRuns : out.s.openRuns = q.s.openRuns
  waiters : ∀ w : AgentWaiter, ¬ (w.task = x ∧ P w.place) → (w ∈ out.s.agentWaiters ↔ w ∈ q.s.agentWaiters)
  owed : ∀ o : Owed, ¬ (o.task = x ∧ P o.place) → (o ∈ out.s.owed ↔ o ∈ q.s.owed)
  agents : OnlyMemberOccupants q.s.runningAgents out.s.runningAgents x P

theorem Only.refl (q : Stepping) (x : String) (P : Int64 → Prop) : Only q q x P :=
  ⟨rfl, rfl, rfl, rfl, rfl, rfl, fun _ _ => Iff.rfl, fun _ _ => Iff.rfl,
    OnlyMemberOccupants.refl _ _ _⟩

theorem Only.trans {q r out : Stepping} {x : String} {P Q : Int64 → Prop} (h1 : Only q r x P)
    (h2 : Only r out x Q) : Only q out x (fun p => P p ∨ Q p) := by
  refine ⟨h2.tasks.trans h1.tasks, h2.known.trans h1.known, h2.architect.trans h1.architect,
    h2.generation.trans h1.generation, h2.issue.trans h1.issue, h2.openRuns.trans h1.openRuns,
    fun w hw => (h2.waiters w fun h => hw ⟨h.1, Or.inr h.2⟩).trans (h1.waiters w fun h => hw ⟨h.1, Or.inl h.2⟩),
    fun o ho => (h2.owed o fun h => ho ⟨h.1, Or.inr h.2⟩).trans (h1.owed o fun h => ho ⟨h.1, Or.inl h.2⟩),
    h1.agents.trans h2.agents⟩

theorem Only.mono {q out : Stepping} {x : String} {P Q : Int64 → Prop} (h : Only q out x P)
    (hPQ : ∀ p, P p → Q p) : Only q out x Q := by
  exact ⟨h.tasks, h.known, h.architect, h.generation, h.issue, h.openRuns,
    fun w hw => h.waiters w fun h' => hw ⟨h'.1, hPQ _ h'.2⟩,
    fun o ho => h.owed o fun h' => ho ⟨h'.1, hPQ _ h'.2⟩,
    h.agents.mono hPQ⟩

theorem only_trans' {q r out : Stepping} {x : String} {P : Int64 → Prop} (h1 : Only q r x P)
    (h2 : Only r out x P) : Only q out x P :=
  (h1.trans h2).mono fun _ h => h.elim id id

/-- What `Only` leaves of `memberStarted`: at a place it does not change, a member is started exactly as before. -/
theorem Only.memberStarted {q out : Stepping} {x : String} {P : Int64 → Prop} (h : Only q out x P) {t : Task}
    (ht : t.id = x) {p : Int64} (hp : ¬ P p) :
    Workflow.memberStarted out.s t p = Workflow.memberStarted q.s t p := by
  have ho : (out.s.owed.any fun o => o.task == t.id && o.place == p) =
      (q.s.owed.any fun o => o.task == t.id && o.place == p) := by
    refine any_congr_mem fun o hf => h.owed o ?_
    intro hh
    simp only [Bool.and_eq_true, beq_iff_eq] at hf
    exact hp (by rw [← hf.2]; exact hh.2)
  have hw : (out.s.agentWaiters.any fun w =>
      w.task == t.id && w.place == p && w.generation == q.s.generation && w.episode != 0) =
      (q.s.agentWaiters.any fun w =>
        w.task == t.id && w.place == p && w.generation == q.s.generation && w.episode != 0) := by
    refine any_congr_mem fun w hf => h.waiters w ?_
    intro hh
    simp only [Bool.and_eq_true, beq_iff_eq] at hf
    exact hp (by rw [← hf.1.1.2]; exact hh.2)
  unfold Workflow.memberStarted memberHasOtherStart
  rw [h.generation, ho, hw, h.openRuns]

theorem Only.of_eq {q out : Stepping} {x : String} {P : Int64 → Prop} (h1 : out.s.tasks = q.s.tasks)
    (h2 : out.s.runningAgentsKnown = q.s.runningAgentsKnown) (h3 : out.s.ownArchitect = q.s.ownArchitect)
    (h4 : out.s.generation = q.s.generation) (h5 : out.s.issue = q.s.issue) (h6 : out.s.openRuns = q.s.openRuns)
    (h7 : out.s.agentWaiters = q.s.agentWaiters) (h8 : out.s.owed = q.s.owed)
    (h9 : out.s.runningAgents = q.s.runningAgents) : Only q out x P :=
  ⟨h1, h2, h3, h4, h5, h6, fun w _ => by rw [h7], fun o _ => by rw [h8],
    by rw [h9]; exact OnlyMemberOccupants.refl _ _ _⟩

theorem only_emit (st : Stepping) (e : Effect) {x : String} {P : Int64 → Prop} : Only st (emit st e).2 x P :=
  Only.of_eq rfl rfl rfl rfl rfl rfl rfl rfl rfl

theorem only_tellEnded (st : Stepping) (n : Notice) {x : String} {P : Int64 → Prop} :
    Only st (tellEnded st n) x P := by
  unfold tellEnded
  split
  · exact only_emit _ _
  · exact Only.refl _ _ _

theorem only_rowsIf (X : Stepping) (t : Task) (step : LineStep) {x : String} {P : Int64 → Prop} :
    Only X (Rows.EnterExact.rowsIf X t step) x P := by
  obtain ⟨rows, h⟩ := Rows.EnterExact.rowsIf_eq X t step
  rw [h]
  exact Only.of_eq rfl rfl rfl rfl rfl rfl rfl rfl rfl

theorem only_mootOwed (st : Stepping) (m : Owed → Bool) (by_ : Core.Withdrawal) {x : String} {P : Int64 → Prop}
    (hm : ∀ o, m o = true → o.task = x ∧ P o.place) : Only st (mootOwed st m by_) x P := by
  obtain ⟨ow, L, ms, h, -⟩ := Rows.EnterExact.mootOwed_eq st m by_
  refine ⟨by rw [h], by rw [h], by rw [h], by rw [h], by rw [h], by rw [h],
    fun w _ => by rw [h] <;> exact Iff.rfl, fun o hno => ?_,
    by rw [h]; exact OnlyMemberOccupants.refl _ _ _⟩
  have hmo : m o = false := by
    cases hmo' : m o
    · rfl
    · exact absurd (hm o hmo') hno
  simp [mootOwed_owed, hmo]

theorem only_mootAgentMember (st : Stepping) (task : String) (place : Int64) (by_ : Core.Withdrawal) :
    Only st (mootAgentMember st task place by_) task (· = place) := by
  rw [Rows.EnterExact.mootAgentMember_spec]
  refine ⟨rfl, rfl, rfl, rfl, rfl, rfl, fun w hw => ?_, fun _ _ => Iff.rfl,
    OnlyMemberOccupants.refl _ _ _⟩
  show w ∈ st.s.agentWaiters.filter (fun w => !(w.task == task && w.place == place)) ↔ w ∈ st.s.agentWaiters
  rw [List.mem_filter]
  refine ⟨fun h => h.1, fun h => ⟨h, ?_⟩⟩
  show (!(w.task == task && w.place == place)) = true
  cases hb : (w.task == task && w.place == place)
  · rfl
  · simp only [Bool.and_eq_true, beq_iff_eq] at hb
    exact (hw ⟨hb.1, hb.2⟩).elim

theorem only_owe (st : Stepping) (kind : EffectKind) (o : Owe) :
    Only st (owe st kind o) o.task (· = o.place) := by
  obtain ⟨n, h, hnt, hnp, -⟩ := owe_owed_eq st kind o
  refine ⟨rfl, rfl, rfl, rfl, rfl, rfl, fun _ _ => Iff.rfl, fun o' ho' => ?_,
    OnlyMemberOccupants.refl _ _ _⟩
  rw [h, List.mem_append, List.mem_singleton]
  refine ⟨fun h' => h'.resolve_right ?_, Or.inl⟩
  rintro rfl
  exact ho' ⟨hnt, hnp⟩

theorem only_remember (st : Stepping) (t : Task) (step : LineStep) (claim : String) :
    Only st (rememberRunningAgent st t step claim) t.id (· = t.«at») := by
  unfold rememberRunningAgent
  split
  · exact Only.refl _ _ _
  · let v : AgentOccupant :=
      { task := t.id, place := t.«at», agent := (startIdentity st.s t step claim).planned,
        claimAgent := (startIdentity st.s t step claim).claim, childrenHeld := false }
    refine ⟨rfl, rfl, rfl, rfl, rfl, rfl, fun _ _ => Iff.rfl, fun _ _ => Iff.rfl,
      ⟨[(t.«at», some v)], ?_, rfl⟩⟩
    intro e he
    obtain rfl := List.mem_singleton.mp he
    refine ⟨rfl, ?_⟩
    intro a ha
    cases ha
    exact ⟨rfl, rfl, rfl⟩

/-- A member's wait changes held starts only at its own place, where the queue's `put` meets no held start of the same
Since, task and episode: the new episode is the next id, above every held start's of the task (`IdsBelowOf`, no
wrap). -/
theorem only_waitMember (q : Stepping) (t : Task) (place : Int64) (step : LineStep) (start : Owe) (since : Core.Time)
    (hI : Rows.IdsBelowOf q t.id) (h0 : 0 ≤ q.s.lastEffect.toInt)
    (hb : q.s.lastEffect.toInt +
      (((waitMember q t place step start since).effects.length - q.effects.length : Nat) : Int) ≤ 2 ^ 63 - 1) :
    Only q (waitMember q t place step start since) t.id (· = place) := by
  obtain ⟨ms, aa, op, w, he, -, hs, hw, hwt, hwp, hwe, -⟩ := waitMember_parts q t place step start since
  have hn : (waitMember q t place step start since).effects.length - q.effects.length = ms.length + 2 := by
    rw [he]
    simp only [List.length_append, List.length_singleton]
    omega
  rw [hn] at hb
  have hfresh : ∀ y ∈ q.s.agentWaiters, y.task = t.id → y.episode ≠ w.episode := by
    rw [hwe, Rows.EnterExact.ofNat_succ_add]
    exact fresh_of_le hI h0 (by omega) (by omega)
  refine ⟨by rw [hs], by rw [hs], by rw [hs], by rw [hs], by rw [hs], by rw [hs], fun y hy => ?_,
    fun o _ => by rw [hs] <;> exact Iff.rfl, by rw [waitMember_agents]; exact forgetMember_onlyOccupants _ _ _⟩
  rw [hw]
  constructor
  · intro h
    rcases (Rows.EnterExact.mem_put _ _ _).2 y h with h | h
    · exact (List.mem_filter.1 h).1
    · subst h
      exact (hy ⟨hwt, hwp⟩).elim
  · intro h
    refine Rows.EnterExact.mem_put_of_ne (List.mem_filter.2 ⟨h, ?_⟩) ?_
    · show (!(y.task == t.id && y.place == place)) = true
      cases hc : (y.task == t.id && y.place == place)
      · rfl
      · simp only [Bool.and_eq_true, beq_iff_eq] at hc
        exact (hy ⟨hc.1, hc.2⟩).elim
    · intro hcmp
      simp only [waitCmp, Ordering.then_eq_eq] at hcmp
      exact hfresh y h ((Std.LawfulEqOrd.eq_of_compare hcmp.2.1).trans hwt) (Std.LawfulEqOrd.eq_of_compare hcmp.2.2)

theorem only_readyHead (q : Stepping) (t : Task) (step : LineStep) (fa : Bool)
    (hg : fa = true ∨ grouped t = true) : Only q (readyHead q t step fa) t.id (· = t.«at») := by
  cases fa
  · have hg' : grouped t = true := hg.resolve_left (by decide)
    simp only [readyHead]
    rw [if_pos hg']
    refine only_trans' ?_ (only_rowsIf _ t step)
    exact only_mootAgentMember _ _ _ _
  · simp only [readyHead]
    exact Only.of_eq rfl rfl rfl rfl rfl rfl rfl rfl rfl

theorem only_readyRest (X : Stepping) (t : Task) (step : LineStep) (claim : String) (mb : Bool) (c : Handoff)
    (reason : String) (ended : Notice) (fa : Bool) (fd : FailedInput) (fresh : Bool := false) :
    Only X (readyRest X t step claim mb c reason ended fa fd fresh) t.id (· = t.«at») := by
  unfold readyRest
  dsimp only
  refine only_trans' ?_ (only_tellEnded _ _)
  refine only_trans' ?_ (only_remember _ _ _ _)
  refine only_trans' ?_ (only_owe _ _ _)
  split
  · exact Only.of_eq rfl rfl rfl rfl rfl rfl rfl rfl rfl
  · exact Only.of_eq rfl rfl rfl rfl rfl rfl rfl rfl rfl

theorem only_memberBusy (q : Stepping) (t : Task) (p : Int64) (mb : Bool) (c : Handoff) (reason : String)
    (told : Notice) (fd : FailedInput) (hI : Rows.IdsBelowOf q t.id) (h0 : 0 ≤ q.s.lastEffect.toInt) {fresh : Bool}
    (hb : q.s.lastEffect.toInt +
      (((Rows.EnterExact.memberBusyBlock q t p mb c reason told fd fresh).effects.length - q.effects.length : Nat) : Int) ≤
        2 ^ 63 - 1) :
    Only q (Rows.EnterExact.memberBusyBlock q t p mb c reason told fd fresh) t.id (· = p) := by
  unfold Rows.EnterExact.memberBusyBlock at hb ⊢
  dsimp only at hb ⊢
  have hX : Only q (mootOwed (Rows.EnterExact.rowsIf q (memberView t p) (stepAt t p).1)
      (fun o => o.task == t.id && o.place == p) Core.EntrySuperseded) t.id
      (· = p) := by
    refine only_trans' (only_rowsIf _ _ _) (only_mootOwed _ _ _ ?_)
    intro o ho
    simp only [Bool.and_eq_true, beq_iff_eq] at ho
    exact ho
  have hmX : Rows.EnterExact.Mints q (mootOwed (Rows.EnterExact.rowsIf q (memberView t p) (stepAt t p).1)
      (fun o => o.task == t.id && o.place == p) Core.EntrySuperseded) :=
    Rows.EnterExact.mints_trans (Rows.EnterExact.mints_rowsIf _ _ _) (Rows.EnterExact.mints_mootOwed _ _ _)
  have hXw : (mootOwed (Rows.EnterExact.rowsIf q (memberView t p) (stepAt t p).1)
      (fun o => o.task == t.id && o.place == p) Core.EntrySuperseded).s.agentWaiters =
      q.s.agentWaiters := by
    rw [(mootOwed_fields _ _ _).1, rowsIf_waiters]
  generalize mootOwed (Rows.EnterExact.rowsIf q (memberView t p) (stepAt t p).1)
      (fun o => o.task == t.id && o.place == p) Core.EntrySuperseded = X
    at hX hmX hXw hb ⊢
  have hmW := Rows.EnterExact.mints_waitMember X t p (stepAt t p).1
    (Rows.EnterExact.memberWaitOwe q t p mb c reason fd X.carry fresh) X.«at»
  have hmO := Rows.EnterExact.mints_tellEnded (waitMember X t p (stepAt t p).1
    (Rows.EnterExact.memberWaitOwe q t p mb c reason fd X.carry fresh) X.«at») told
  obtain ⟨hbX, h0X, hbXO⟩ := room_split hmX (Rows.EnterExact.mints_trans hmW hmO) h0 hb
  obtain ⟨hbW, -, -⟩ := room_split hmW hmO h0X hbXO
  have hIX : Rows.IdsBelowOf X t.id :=
    idsBelowOf_step hI hmX (fun w hw => Or.inl (by rw [← hXw]; exact hw)) h0 hbX
  exact only_trans' (only_trans' hX (only_waitMember X t p (stepAt t p).1
    (Rows.EnterExact.memberWaitOwe q t p mb c reason fd X.carry fresh) X.«at» hIX h0X hbW)) (only_tellEnded _ _)

private theorem only_acceptingWithdrawals (q : Stepping) (t : Task) (p : Int64) :
    Only q (acceptingWithdrawals q t p) t.id (· = p) := by
  refine only_trans' (only_mootAgentMember _ _ _ _) (only_mootOwed _ _ _ ?_)
  intro o ho
  simpa only [Bool.and_eq_true, beq_iff_eq] using ho

/-- Item 2: a member's entry at a step place changes held starts, owed tasks and running agents only at its own place.
The caller must supply a hand-off or a move whose member view stands in a group: an ordinary start outside a group
can withdraw every wait of the task. The ids are fresh (`IdsBelowOf q t.id`, a last id at or above 0, and room
for the ids the entry mints). -/
theorem enterMember_only (q : Stepping) (t : Task) (p : Int64) (mb : Bool) (c : Handoff) (reason : String)
    (told : Notice) (fa : Bool) (fd : FailedInput) (hp : isStepPlace t p = true)
    (hg : fa = true ∨ grouped (memberView t p) = true) (hI : Rows.IdsBelowOf q t.id)
    (h0 : 0 ≤ q.s.lastEffect.toInt) {fresh : Bool}
    (hb : q.s.lastEffect.toInt +
      (((enterMember q t p mb c reason told fa fd fresh).effects.length - q.effects.length : Nat) : Int) ≤
        2 ^ 63 - 1) :
    Only q (enterMember q t p mb c reason told fa fd fresh) t.id (· = p) := by
  have hm := (isStepPlace_eq_true hp).2.2
  rw [Rows.EnterExact.enterMember_cases q t p mb c reason told fa fd fresh] at hb ⊢
  by_cases ha : ((stepAt t p).1.phase == Accepting) = true
  · rw [if_pos ha]
    dsimp only
    split
    · exact only_trans' (only_acceptingWithdrawals q t p) (only_tellEnded _ _)
    · rw [clearSignOff_s]
      refine only_trans' ?_ (only_emit _ _)
      refine only_trans' (only_acceptingWithdrawals q t p) ?_
      refine only_trans' ?_ (only_tellEnded _ _)
      exact Only.of_eq rfl rfl rfl rfl rfl rfl rfl rfl rfl
  · rw [if_neg ha] at hb ⊢
    by_cases hbz : memberBusy q.s (memberView t p) (stepAt t p).1 (claimOf q.s (memberView t p) p) = true
    · rw [if_pos hbz] at hb ⊢
      exact only_memberBusy q t p mb c reason told fd hI h0 (fresh := fresh) hb
    · rw [if_neg hbz, enterReady_split _ _ _ _ _ _ _ _ _ _ hm fresh]
      refine only_trans' ?_ (only_readyRest _ _ _ _ _ _ _ _ _ _ fresh)
      refine only_trans' ?_ (only_mootOwed _ _ _ ?_)
      · exact only_readyHead q (memberView t p) (stepAt t p).1 fa hg
      · intro o ho
        simp only [Bool.and_eq_true, beq_iff_eq] at ho
        exact ⟨ho.1.1, ho.1.2⟩

/-- Item 3: the members' entries of a move change held starts, owed tasks and running agents only at the members'
places, each member at a step place whose view stands in a group, the ids fresh. -/
theorem enterMembers_only (t : Task) (mb : Bool) (c : Handoff) (reason : String)
    (ps : List Int64) (q : Stepping) (told : Notice) (hs : ∀ p ∈ ps, isStepPlace t p = true)
    (hg : ∀ p ∈ ps, grouped (memberView t p) = true) (hI : Rows.IdsBelowOf q t.id)
    (h0 : 0 ≤ q.s.lastEffect.toInt) {fresh : Bool}
    (hb : q.s.lastEffect.toInt +
      (((enterMembers q t mb c reason ps told fresh).effects.length - q.effects.length : Nat) : Int) ≤
        2 ^ 63 - 1) :
    Only q (enterMembers q t mb c reason ps told fresh) t.id (· ∈ ps) := by
  induction ps generalizing q told with
  | nil => exact Only.refl q t.id _
  | cons p ps ih =>
    simp only [enterMembers] at hb ⊢
    have hsp := hs p List.mem_cons_self
    have hs' : ∀ r ∈ ps, isStepPlace t r = true := fun r hr => hs r (List.mem_cons_of_mem _ hr)
    have hm := (isStepPlace_eq_true hsp).2.2
    have hX := mints_enterMember' q t p mb c reason told false default hm fresh
    have hY := Rows.EnterExact.mints_enterMembers t mb c reason ps
      (enterMember q t p mb c reason told false default fresh) default
      (fun r hr => (isStepPlace_eq_true (hs' r hr)).2.2) (fresh := fresh)
    obtain ⟨hbX, h0X, hbY⟩ := room_split hX hY h0 hb
    have h1 := enterMember_only q t p mb c reason told false default hsp (Or.inr (hg p List.mem_cons_self)) hI h0
      (fresh := fresh) hbX
    have h2 := ih _ default hs' (fun r hr => hg r (List.mem_cons_of_mem _ hr))
      (idsBelowOf_step hI hX (enterMember_waits q t p mb c reason told false default hm fresh) h0 hbX) h0X hbY
    exact (h1.trans h2).mono fun r hr => by
      rcases hr with rfl | hr
      · exact List.mem_cons_self
      · exact List.mem_cons_of_mem _ hr

/-- A move's entry of a group at a step place that stands in a group, split at its first member: the first member's
entry changes only its own place, then the other members' entries change only theirs, the ids fresh for the task
(`Rows.IdsBelowOf`, a last id at or above 0, and room below the largest `Int64` for the ids the entries mint). -/
theorem enterGroup_split (t : Task) (mb : Bool) (c : Handoff) (reason : String) (told : Notice) (q : Stepping)
    (hs : isStepPlace t t.«at» = true) (hg : grouped t = true) (hI : Rows.IdsBelowOf q t.id)
    (h0 : 0 ≤ q.s.lastEffect.toInt)
    (hb : q.s.lastEffect.toInt +
      (((enterMembers q t mb c reason (groupOf t) told).effects.length - q.effects.length : Nat) : Int) ≤
        2 ^ 63 - 1) :
    enterMembers q t mb c reason (groupOf t) told =
        enterMembers (enterMember q t t.«at» mb c reason told false default) t mb c reason (groupAfter t t.«at»)
          default ∧
      Only q (enterMember q t t.«at» mb c reason told false default) t.id (· = t.«at») ∧
      Only (enterMember q t t.«at» mb c reason told false default) (enterMembers q t mb c reason (groupOf t) told)
        t.id (· ∈ groupAfter t t.«at») ∧
      t.«at» ∉ groupAfter t t.«at» := by
  have he : enterMembers q t mb c reason (groupOf t) told =
      enterMembers (enterMember q t t.«at» mb c reason told false default) t mb c reason (groupAfter t t.«at»)
        default := by
    rw [groupOf_eq_cons hs]
    simp only [enterMembers]
  have hmem : ∀ r ∈ groupOf t, isStepPlace t r = true ∧ grouped (memberView t r) = true :=
    fun r hr => ⟨mem_groupOf_isStepPlace hs hr, grouped_member hs hg hr⟩
  have hhead : t.«at» ∈ groupOf t := by
    rw [groupOf_eq_cons hs]
    exact List.mem_cons_self
  have htail : ∀ r ∈ groupAfter t t.«at», r ∈ groupOf t := fun r hr => by
    rw [groupOf_eq_cons hs]
    exact List.mem_cons_of_mem _ hr
  rw [he] at hb ⊢
  have hX := Rows.EnterExact.mints_enterMember q t t.«at» mb c reason told (isStepPlace_eq_true hs).2.2
  have hY := Rows.EnterExact.mints_enterMembers t mb c reason (groupAfter t t.«at»)
    (enterMember q t t.«at» mb c reason told false default) default
    (fun r hr => (isStepPlace_eq_true (hmem r (htail r hr)).1).2.2)
  obtain ⟨hbX, h0X, hbY⟩ := room_split hX hY h0 hb
  have hIX : Rows.IdsBelowOf (enterMember q t t.«at» mb c reason told false default) t.id :=
    idsBelowOf_step hI hX (enterMember_waits q t t.«at» mb c reason told false default (isStepPlace_eq_true hs).2.2)
      h0 hbX
  exact ⟨rfl,
    enterMember_only q t t.«at» mb c reason told false default hs (Or.inr (hmem _ hhead).2) hI h0 hbX,
    enterMembers_only t mb c reason (groupAfter t t.«at») _ default (fun r hr => (hmem r (htail r hr)).1)
      (fun r hr => (hmem r (htail r hr)).2) hIX h0X (fresh := false) hbY,
    at_not_mem_groupAfter t⟩

/-- One member a hand-off enters: the task it reads stays, and the room and fresh ids pass to the rest of the loop. -/
theorem hand_step (ti : Nat) (start : Owe) (p : Int64) (ps : List Int64) (st : Stepping)
    (hs : ∀ q ∈ p :: ps, isStepPlace (st.s.tasks.getD ti default) q = true)
    (hI : Rows.IdsBelowOf st (st.s.tasks.getD ti default).id) (h0 : 0 ≤ st.s.lastEffect.toInt) (X : Stepping)
    (hX : X = enterMember st (st.s.tasks.getD ti default) p start.movedBack start.report start.reason default true
      start.failed start.fresh)
    (hb : st.s.lastEffect.toInt + (((handMembers ti start ps X).effects.length - st.effects.length : Nat) : Int) ≤
      2 ^ 63 - 1) :
    X.s.tasks = st.s.tasks ∧ (∀ q ∈ ps, isStepPlace (X.s.tasks.getD ti default) q = true) ∧
      Rows.IdsBelowOf X (X.s.tasks.getD ti default).id ∧ 0 ≤ X.s.lastEffect.toInt ∧
      X.s.lastEffect.toInt + (((handMembers ti start ps X).effects.length - X.effects.length : Nat) : Int) ≤
        2 ^ 63 - 1 ∧
      st.s.lastEffect.toInt + ((X.effects.length - st.effects.length : Nat) : Int) ≤ 2 ^ 63 - 1 := by
  subst hX
  have hsp := hs p List.mem_cons_self
  have ht := Rows.enterMember_tasks_fresh st (st.s.tasks.getD ti default) p start.movedBack start.report
    start.reason default true start.failed start.fresh hsp
  have hs' : ∀ q ∈ ps, isStepPlace ((enterMember st (st.s.tasks.getD ti default) p start.movedBack start.report
      start.reason default true start.failed start.fresh).s.tasks.getD ti default) q = true := fun q hq => by
    rw [ht]; exact hs q (List.mem_cons_of_mem _ hq)
  have hX := mints_enterMember' st (st.s.tasks.getD ti default) p start.movedBack start.report start.reason default
    true start.failed (isStepPlace_eq_true hsp).2.2 start.fresh
  have hY := mints_handMembers ti start ps _ hs'
  obtain ⟨hbX, h0X, hbY⟩ := room_split hX hY h0 hb
  have hIX : Rows.IdsBelowOf (enterMember st (st.s.tasks.getD ti default) p start.movedBack start.report
      start.reason default true start.failed start.fresh) (st.s.tasks.getD ti default).id :=
    idsBelowOf_step hI hX (enterMember_waits _ _ _ _ _ _ _ _ _ (isStepPlace_eq_true hsp).2.2 start.fresh) h0 hbX
  exact ⟨ht, hs', by rw [ht]; exact hIX, h0X, hbY, hbX⟩

/-- Item 5(a): a hand-off of a group's start changes held starts, owed tasks and running agents only at the places of
the members it enters, each at a step place, the ids fresh. -/
theorem handMembers_only (ti : Nat) (start : Owe) :
    ∀ (ps : List Int64) (st : Stepping), (∀ p ∈ ps, isStepPlace (st.s.tasks.getD ti default) p = true) →
      Rows.IdsBelowOf st (st.s.tasks.getD ti default).id → 0 ≤ st.s.lastEffect.toInt →
      st.s.lastEffect.toInt + (((handMembers ti start ps st).effects.length - st.effects.length : Nat) : Int) ≤
        2 ^ 63 - 1 →
      Only st (handMembers ti start ps st) (st.s.tasks.getD ti default).id (· ∈ ps)
  | [], st, _, _, _, _ => Only.refl st _ _
  | p :: ps, st, hs, hI, h0, hb => by
    simp only [handMembers] at hb ⊢
    by_cases hms : Workflow.memberStarted st.s (st.s.tasks.getD ti default) p = true
    · rw [if_pos hms] at hb ⊢
      exact (handMembers_only ti start ps st (fun r hr => hs r (List.mem_cons_of_mem _ hr)) hI h0 hb).mono
        fun r hr => List.mem_cons_of_mem _ hr
    · rw [if_neg hms] at hb ⊢
      obtain ⟨ht, hs', hIX, h0X, hbY, hbX⟩ := hand_step ti start p ps st hs hI h0 _ rfl hb
      have h1 := enterMember_only st (st.s.tasks.getD ti default) p start.movedBack start.report start.reason
        default true start.failed (hs p List.mem_cons_self) (Or.inl rfl) hI h0 (fresh := start.fresh) hbX
      have h2 := handMembers_only ti start ps _ hs' hIX h0X hbY
      rw [ht] at h2
      exact (h1.trans h2).mono fun r hr => by
        rcases hr with rfl | hr
        · exact List.mem_cons_self
        · exact List.mem_cons_of_mem _ hr

/-! ## Item 4: what a member's entry leaves at its own place -/

/-- The free read of a member: where `memberBusy` is false, so is the busy read of its start under the agent it runs
as (`startBusy`, `startIdentity`). Not `agentBusy`: that reads the line's agents (`agentOfStep`), which differ from the
start's where the record stores another claim agent for the member's own run at its place. -/
theorem startBusy_of_memberBusy (s : State) (view : Task) (step : LineStep) (claim : String)
    (h : memberBusy s view step claim = false) : startBusy s view step claim = false := by
  unfold memberBusy at h
  by_cases hg : (view.id == "" || claim == "" || step.phase == Merging || step.owner) = true
  · unfold startBusy agentBusyUnder
    simp only [hg, ↓reduceIte, Id.run_pure, Id.run_bind] <;> rfl
  · rw [if_neg hg] at h
    exact (Bool.or_eq_false_iff.1 h).1

theorem busy_has_wait (q : Stepping) (t : Task) (p : Int64) (mb : Bool) (c : Handoff) (reason : String)
    (told : Notice) (fd : FailedInput) (fresh : Bool := false) :
    ∃ w ∈ (Rows.EnterExact.memberBusyBlock q t p mb c reason told fd fresh).s.agentWaiters,
      w.task = t.id ∧ w.place = p := by
  obtain ⟨_, _, _, _, w, _, -, -, -, -, -, -, hw, -, -, -, hwt, hwp, -⟩ :=
    Rows.EnterExact.memberBusyBlock_shape q t p mb c reason told fd fresh
  exact ⟨w, by rw [hw]; exact (Rows.EnterExact.mem_put _ _ _).1, hwt, hwp⟩

theorem busy_owed (q : Stepping) (t : Task) (p : Int64) (mb : Bool) (c : Handoff) (reason : String)
    (told : Notice) (fd : FailedInput) (fresh : Bool := false) :
    ∀ o ∈ (Rows.EnterExact.memberBusyBlock q t p mb c reason told fd fresh).s.owed,
      ¬ (o.task = t.id ∧ o.place = p ∧ o.role = (stepAt t p).1.role) := by
  unfold Rows.EnterExact.memberBusyBlock
  dsimp only
  intro o ho hm
  rw [tell_owed, waitMember_owed, mootOwed_owed, List.mem_filter] at ho
  obtain ⟨h1, h2, _⟩ := hm
  have := ho.2
  simp [h1, h2] at this

theorem busy_agents (q : Stepping) (t : Task) (p : Int64) (mb : Bool) (c : Handoff) (reason : String)
    (told : Notice) (fd : FailedInput) (fresh : Bool := false) :
    (Rows.EnterExact.memberBusyBlock q t p mb c reason told fd fresh).s.runningAgents =
      (forgetMember q t.id p).s.runningAgents := by
  unfold Rows.EnterExact.memberBusyBlock
  dsimp only
  rw [tell_agents, waitMember_agents]
  simp only [forgetMember_agents_eq, (mootOwed_fields _ _ _).2.1, (mootOwed_fields _ _ _).2.2]
  obtain ⟨_, he⟩ := Rows.EnterExact.rowsIf_eq q (memberView t p) (stepAt t p).1
  rw [he] <;> rfl

/-- Item 4: what a member's entry at a step that is not the merge leaves at its own place `p`, by its cause, for an
entry from a move (`fa = false`) or a hand-off (`fa = true`) alike: (a) an accepting member puts a run and no running
agent; (b) a busy member holds its start in the agent queue at `p`, owes nothing at `p` and its role, and forgets its
old agent reservation; (c) a free member is owed its start at `p` and its role, holds no start at `p` where the entry is a
move's, and puts its running agent (`memberAgents`). -/
theorem enterMember_at (q : Stepping) (t : Task) (p : Int64) (mb : Bool) (c : Handoff) (reason : String)
    (told : Notice) (fa : Bool) (fd : FailedInput) (hm : (stepAt t p).1.phase ≠ Merging) (fresh : Bool := false) :
    ((stepAt t p).1.phase = Accepting ∧
        (enterMember q t p mb c reason told fa fd fresh).s.runningAgents = q.s.runningAgents) ∨
      ((stepAt t p).1.phase ≠ Accepting ∧
        memberBusy q.s (memberView t p) (stepAt t p).1 (claimOf q.s (memberView t p) p) = true ∧
        (∃ w ∈ (enterMember q t p mb c reason told fa fd fresh).s.agentWaiters, w.task = t.id ∧ w.place = p) ∧
        (∀ o ∈ (enterMember q t p mb c reason told fa fd fresh).s.owed,
          ¬ (o.task = t.id ∧ o.place = p ∧ o.role = (stepAt t p).1.role)) ∧
        (enterMember q t p mb c reason told fa fd fresh).s.runningAgents = (forgetMember q t.id p).s.runningAgents) ∨
      ((stepAt t p).1.phase ≠ Accepting ∧
        memberBusy q.s (memberView t p) (stepAt t p).1 (claimOf q.s (memberView t p) p) = false ∧
        (∃ o ∈ (enterMember q t p mb c reason told fa fd fresh).s.owed,
          o.task = t.id ∧ o.place = p ∧ o.role = (stepAt t p).1.role) ∧
        (fa = false → ∀ w ∈ (enterMember q t p mb c reason told fa fd fresh).s.agentWaiters,
          ¬ (w.task = t.id ∧ w.place = p)) ∧
        (enterMember q t p mb c reason told fa fd fresh).s.runningAgents = memberAgents q.s t p) := by
  rw [Rows.EnterExact.enterMember_cases q t p mb c reason told fa fd fresh]
  by_cases ha : ((stepAt t p).1.phase == Accepting) = true
  · rw [if_pos ha]
    dsimp only
    have hB : (acceptingWithdrawals q t p).s.runningAgents = q.s.runningAgents := by
      unfold acceptingWithdrawals
      rw [(mootOwed_fields _ _ _).2.1, Rows.EnterExact.mootAgentMember_spec]
    split
    · exact Or.inl ⟨beq_iff_eq.1 ha, (tell_agents _ _).trans hB⟩
    · exact Or.inl ⟨beq_iff_eq.1 ha, by simpa only [emit, tell_agents, clearSignOff_runningAgents] using hB⟩
  · have ha' : (stepAt t p).1.phase ≠ Accepting := fun h => ha (beq_iff_eq.2 h)
    rw [if_neg ha]
    by_cases hb : memberBusy q.s (memberView t p) (stepAt t p).1 (claimOf q.s (memberView t p) p) = true
    · rw [if_pos hb]
      exact Or.inr (Or.inl ⟨ha', hb, busy_has_wait _ _ _ _ _ _ _ _ fresh, busy_owed _ _ _ _ _ _ _ _ fresh,
        busy_agents _ _ _ _ _ _ _ _ fresh⟩)
    · rw [if_neg hb, enterReady_split _ _ _ _ _ _ _ _ _ _ hm fresh]
      refine Or.inr (Or.inr ⟨ha', Bool.eq_false_iff.2 hb, readyRest_owed _ _ _ _ _ _ _ _ _ _ fresh, ?_, ?_⟩)
      · intro hfa w hw
        subst hfa
        rw [readyRest_waiters (fresh := fresh), (mootOwed_fields _ _ _).1] at hw
        exact readyHead_false_waiters q (memberView t p) (stepAt t p).1 w hw
      · rw [readyRest_agents (fresh := fresh), mootOwed_startedAt, readyHead_startedAt, memberAgents_eq]

/-! ## Item 4(b): the held start of a busy member is valid -/

/-- The `await_agent` `waitMember` emits for the member of `t` at `place`, after `q`, the stepping its withdrawal of
the member's earlier wait left (`JoinRules.memberAwait`, stated again below `C5`). -/
def memberAwaitEffect (q : Stepping) (t : Task) (place : Int64) (step : LineStep) (start : Owe) (since : Core.Time) :
    Effect :=
  { (default : Effect) with
    id := q.s.lastEffect + 1
    kind := EffectAwaitAgent
    owe := { (default : Owe) with
      claim := start.claim, role := step.role, task := t.id, place, phase := step.phase,
      movedBack := start.movedBack, report := start.report, reason := start.reason, failed := start.failed,
      groupReports := start.groupReports, fresh := start.fresh }
    agentWait := { generation := q.s.generation, since, agent := (agentOfStep step start.claim).planned,
                   claimAgent := (agentOfStep step start.claim).claim } }

/-- The queue after `waitMember`: the queue its withdrawal left, with the waiter its `await_agent` opens. -/
theorem waitMember_queue_eq (st : Stepping) (t : Task) (place : Int64) (step : LineStep) (start : Owe)
    (since : Core.Time) :
    (waitMember st t place step start since).s.agentWaiters =
      put (mootAgentMember st t.id place Core.EntrySuperseded).s.agentWaiters
        (waiterOfAwait (memberAwaitEffect (mootAgentMember st t.id place Core.EntrySuperseded) t place step start
          since)) waitCmp := rfl

/-- `invalidAgentWait` reads of the state its generation, its tasks and its own architect alone
(`JoinRules.invalidAgentWait_fields`, stated again below `C5`). -/
theorem invalidAgentWait_congr {s s' : State} (h1 : s.generation = s'.generation) (h2 : s.tasks = s'.tasks)
    (h3 : s.ownArchitect = s'.ownArchitect) (w : AgentWaiter) : invalidAgentWait s w = invalidAgentWait s' w := by
  unfold invalidAgentWait invalidAgentWaitAt claimOf
  rw [h1, h2, h3]

/-- A wait of a member is valid where its task, found by the wait's task, stands at a group with the wait's place an
active member (`memberStanding`) whose report has not been taken, runs, and works that place with the wait's role and
claim, and the wait names its agents and start as that step does (`JoinRules.memberWait_valid`). -/
theorem memberWait_ok (s : State) (w : AgentWaiter) (step : LineStep) {j : Nat}
    (hgen : w.generation = s.generation) (hti : taskIndex s.tasks w.task = (j, true))
    (hstand : memberStanding (s.tasks.getD j default) w.place = true)
    (hnotTaken : tookReport (s.tasks.getD j default) w.place = false)
    (hrun : (s.tasks.getD j default).state = TaskRunning)
    (hstep : stepAt (s.tasks.getD j default) w.place = (step, true)) (hrole : step.role = w.role)
    (hclaim : claimOf s (s.tasks.getD j default) w.place = w.claim)
    (hagent : w.agent = (agentOfStep step w.claim).planned) (hca : w.claimAgent = (agentOfStep step w.claim).claim)
    (hst : w.start.task = w.task) (hsp : w.start.place = w.place) (hsr : w.start.role = w.role)
    (hsc : w.start.claim = w.claim) (hsph : w.start.phase = step.phase) :
    invalidAgentWait s w = "" := by
  unfold invalidAgentWait invalidAgentWaitAt
  simp only [hgen, hti, hstand, hnotTaken, hrun, hstep, hrole, hclaim, hagent, hca, hst, hsp, hsr, hsc, hsph, bne_self_eq_false,
    Bool.not_true, Bool.not_false, Bool.false_and, Bool.and_false, Bool.false_or, Bool.or_false, Bool.or_self,
    Bool.false_eq_true, ↓reduceIte, ite_self, Id.run_pure, Id.run_bind]
  try rfl

/-- Item 4(b), valid: where `t` is the task found by its id, runs, waits for nothing and stands in a group with `p` a
member at a step place that is neither an acceptance nor already reported, and its agent is busy, the member's entry
holds its start in the queue at `p` on a wait `invalidAgentWait` keeps. -/
theorem enterMember_busy_valid (q : Stepping) (t : Task) (p : Int64) (mb : Bool) (c : Handoff) (reason : String)
    (told : Notice) (fa : Bool) (fd : FailedInput) {j : Nat} (hti : taskIndex q.s.tasks t.id = (j, true))
    (htj : q.s.tasks.getD j default = t) (hrun : t.state = TaskRunning) (hwait : t.wait = "")
    (hgrp : grouped t = true) (hmem : p ∈ groupOf t) (hsp : isStepPlace t p = true)
    (hnotTaken : tookReport t p = false)
    (ha : (stepAt t p).1.phase ≠ Accepting)
    (hbusy : memberBusy q.s (memberView t p) (stepAt t p).1 (claimOf q.s (memberView t p) p) = true)
    (fresh : Bool := false) :
    ∃ w ∈ (enterMember q t p mb c reason told fa fd fresh).s.agentWaiters, w.task = t.id ∧ w.place = p ∧
      invalidAgentWait (enterMember q t p mb c reason told fa fd fresh).s w = "" := by
  have ha' : ¬ ((stepAt t p).1.phase == Accepting) = true := fun h => ha (beq_iff_eq.1 h)
  rw [Rows.EnterExact.enterMember_cases q t p mb c reason told fa fd fresh, if_neg ha', if_pos hbusy]
  unfold Rows.EnterExact.memberBusyBlock
  dsimp only
  obtain ⟨hXg, hXt, hXo⟩ := busyX_fields q (memberView t p) (stepAt t p).1
    (fun o => o.task == t.id && o.place == p)
  generalize mootOwed (Rows.EnterExact.rowsIf q (memberView t p) (stepAt t p).1)
      (fun o => o.task == t.id && o.place == p) Core.EntrySuperseded = X
    at hXg hXt hXo ⊢
  refine ⟨waiterOfAwait (memberAwaitEffect (mootAgentMember X t.id p Core.EntrySuperseded) t p (stepAt t p).1
    (Rows.EnterExact.memberWaitOwe q t p mb c reason fd X.carry fresh) X.«at»), ?_, rfl, rfl, ?_⟩
  · rw [tell_waiters, waitMember_queue_eq]
    exact (Rows.EnterExact.mem_put _ _ _).1
  · obtain ⟨hWg, hWt, hWo⟩ := waitMember_fields X t p (stepAt t p).1
      (Rows.EnterExact.memberWaitOwe q t p mb c reason fd X.carry fresh) X.«at»
    obtain ⟨hTg, hTt, hTo⟩ := tell_fields (waitMember X t p (stepAt t p).1
      (Rows.EnterExact.memberWaitOwe q t p mb c reason fd X.carry fresh) X.«at») told
    rw [invalidAgentWait_congr (hTg.trans (hWg.trans hXg)) (hTt.trans (hWt.trans hXt)) (hTo.trans (hWo.trans hXo))]
    have hYg : (mootAgentMember X t.id p Core.EntrySuperseded).s.generation = q.s.generation := by
      rw [Rows.EnterExact.mootAgentMember_spec] <;> exact hXg
    have hstand : memberStanding (q.s.tasks.getD j default) p = true := by
      have hc : (groupOf t).contains p = true := List.elem_eq_true_of_mem hmem
      rw [htj]
      simp only [memberStanding, hrun, hwait, hgrp, hc, beq_self_eq_true, Bool.true_or, Bool.true_and,
        Bool.and_true, Bool.and_self]
    have hrun' : (q.s.tasks.getD j default).state = TaskRunning := by
      rw [htj]
      exact hrun
    have hstep : stepAt (q.s.tasks.getD j default) p = ((stepAt t p).1, true) := by
      rw [htj]
      exact Prod.ext rfl (isStepPlace_eq_true hsp).1
    have hclaim : claimOf q.s (q.s.tasks.getD j default) p = claimOf q.s (memberView t p) p := by
      rw [htj] <;> rfl
    exact memberWait_ok q.s _ (stepAt t p).1 (hgen := hYg) (hti := hti) (hstand := hstand)
      (hnotTaken := by rw [htj]; exact hnotTaken) (hrun := hrun') (hstep := hstep)
      (hrole := rfl) (hclaim := hclaim) (hagent := rfl) (hca := rfl) (hst := rfl) (hsp := rfl)
      (hsr := rfl) (hsc := rfl) (hsph := rfl)

/-! ## Item 5: the hand-off of a group's start -/

theorem memberStarted_of_wait {s : State} {t : Task} {p : Int64} {w : AgentWaiter} (hw : w ∈ s.agentWaiters)
    (ht : w.task = t.id) (hp : w.place = p) (he : w.episode ≠ 0) (hg : w.generation = s.generation) :
    Workflow.memberStarted s t p = true := by
  have hc : (s.agentWaiters.any fun w =>
      w.task == t.id && w.place == p && w.generation == s.generation && w.episode != 0) = true :=
    List.any_eq_true.2 ⟨w, hw, by simp [ht, hp, he, hg]⟩
  simp [Workflow.memberStarted, memberHasOtherStart, hc]

theorem memberStarted_of_owed {s : State} {t : Task} {p : Int64} {o : Owed} (ho : o ∈ s.owed)
    (ht : o.task = t.id) (hp : o.place = p) : Workflow.memberStarted s t p = true := by
  have hc : (s.owed.any fun o => o.task == t.id && o.place == p) = true :=
    List.any_eq_true.2 ⟨o, ho, by simp [ht, hp]⟩
  simp [Workflow.memberStarted, hc]

theorem readyRest_started (X : Stepping) (t : Task) (step : LineStep) (claim : String) (mb : Bool) (c : Handoff)
    (reason : String) (ended : Notice) (fa : Bool) (fd : FailedInput) {u : Task} {r : Int64}
    (hu : t.id = u.id) (hr : t.«at» = r) (fresh : Bool := false) :
    Workflow.memberStarted (readyRest X t step claim mb c reason ended fa fd fresh).s u r = true := by
  obtain ⟨n, hn, hnt, hnp, -⟩ := readyRest_owed X t step claim mb c reason ended fa fd fresh
  exact memberStarted_of_owed hn (hnt.trans hu) (hnp.trans hr)

/-- A busy member's new held start has the current generation and a nonzero episode when the ids do not wrap. -/
theorem busy_wait (q : Stepping) (t : Task) (p : Int64) (mb : Bool) (c : Handoff) (reason : String) (told : Notice)
    (fd : FailedInput) (h0 : 0 ≤ q.s.lastEffect.toInt) {fresh : Bool}
    (hb : q.s.lastEffect.toInt +
      (((Rows.EnterExact.memberBusyBlock q t p mb c reason told fd fresh).effects.length - q.effects.length : Nat) : Int) ≤
        2 ^ 63 - 1) :
    ∃ w ∈ (Rows.EnterExact.memberBusyBlock q t p mb c reason told fd fresh).s.agentWaiters,
      w.task = t.id ∧ w.place = p ∧ w.episode ≠ 0 ∧
        w.generation = (Rows.EnterExact.memberBusyBlock q t p mb c reason told fd fresh).s.generation := by
  unfold Rows.EnterExact.memberBusyBlock at hb ⊢
  dsimp only at hb ⊢
  have hmX : Rows.EnterExact.Mints q (mootOwed (Rows.EnterExact.rowsIf q (memberView t p) (stepAt t p).1)
      (fun o => o.task == t.id && o.place == p) Core.EntrySuperseded) :=
    Rows.EnterExact.mints_trans (Rows.EnterExact.mints_rowsIf _ _ _) (Rows.EnterExact.mints_mootOwed _ _ _)
  generalize mootOwed (Rows.EnterExact.rowsIf q (memberView t p) (stepAt t p).1)
      (fun o => o.task == t.id && o.place == p) Core.EntrySuperseded = X
    at hmX hb ⊢
  have hmW := Rows.EnterExact.mints_waitMember X t p (stepAt t p).1
    (Rows.EnterExact.memberWaitOwe q t p mb c reason fd X.carry fresh) X.«at»
  have hmO := Rows.EnterExact.mints_tellEnded (waitMember X t p (stepAt t p).1
    (Rows.EnterExact.memberWaitOwe q t p mb c reason fd X.carry fresh) X.«at») told
  obtain ⟨-, h0X, hbXO⟩ := room_split hmX (Rows.EnterExact.mints_trans hmW hmO) h0 hb
  obtain ⟨hbW, -, -⟩ := room_split hmW hmO h0X hbXO
  obtain ⟨ms, aa, op, w, he, -, -, hw, hwt, hwp, hwe, -⟩ := waitMember_parts X t p (stepAt t p).1
    (Rows.EnterExact.memberWaitOwe q t p mb c reason fd X.carry fresh) X.«at»
  refine ⟨w, ?_, hwt, hwp, ?_, ?_⟩
  · rw [tell_waiters, hw]
    exact (Rows.EnterExact.mem_put _ _ _).1
  · have hn : (waitMember X t p (stepAt t p).1 (Rows.EnterExact.memberWaitOwe q t p mb c reason fd X.carry fresh)
        X.«at»).effects.length - X.effects.length = ms.length + 2 := by
      rw [he]
      simp only [List.length_append, List.length_singleton]
      omega
    rw [hn] at hbW
    rw [hwe, Rows.EnterExact.ofNat_succ_add]
    intro hz
    have h1 := Rows.EnterExact.toInt_add_ofNat X.s.lastEffect (ms.length + 1) h0X (by omega)
    rw [hz, Int64.toInt_zero] at h1
    omega
  · let start := Rows.EnterExact.memberWaitOwe q t p mb c reason fd X.carry fresh
    let prior := mootAgentMember X t.id p Core.EntrySuperseded
    let newWait := waiterOfAwait (memberAwaitEffect prior t p (stepAt t p).1 start X.«at»)
    have hfresh : newWait ∈ (waitMember X t p (stepAt t p).1 start X.«at»).s.agentWaiters := by
      rw [waitMember_queue_eq]
      exact (Rows.EnterExact.mem_put _ _ _).1
    rw [hw] at hfresh
    have hEq : newWait = w := by
      rcases (Rows.EnterExact.mem_put _ _ _).2 newWait hfresh with hf | hf
      · have hn := (List.mem_filter.1 hf).2
        change (!(t.id == t.id && p == p)) = true at hn
        simp at hn
      · exact hf
    rw [← hEq]
    change prior.s.generation = _
    rw [(tell_fields _ _).1, (waitMember_fields _ _ _ _ _ _).1]
    unfold prior
    rw [Rows.EnterExact.mootAgentMember_spec]

/-- A member's entry at a step that is neither the merge nor an acceptance leaves the member started
(`memberStarted`): owed its start, or holding it in the agent queue with an episode, the ids not wrapping. -/
theorem enterMember_started (q : Stepping) (t : Task) (p : Int64) (mb : Bool) (c : Handoff) (reason : String)
    (told : Notice) (fa : Bool) (fd : FailedInput) (hm : (stepAt t p).1.phase ≠ Merging)
    (ha : (stepAt t p).1.phase ≠ Accepting) (h0 : 0 ≤ q.s.lastEffect.toInt) {fresh : Bool}
    (hb : q.s.lastEffect.toInt +
      (((enterMember q t p mb c reason told fa fd fresh).effects.length - q.effects.length : Nat) : Int) ≤
        2 ^ 63 - 1) :
    Workflow.memberStarted (enterMember q t p mb c reason told fa fd fresh).s t p = true := by
  have ha' : ¬ ((stepAt t p).1.phase == Accepting) = true := fun h => ha (beq_iff_eq.1 h)
  rw [Rows.EnterExact.enterMember_cases q t p mb c reason told fa fd fresh, if_neg ha'] at hb ⊢
  by_cases hbz : memberBusy q.s (memberView t p) (stepAt t p).1 (claimOf q.s (memberView t p) p) = true
  · rw [if_pos hbz] at hb ⊢
    obtain ⟨w, hw, hwt, hwp, hwe, hwg⟩ := busy_wait q t p mb c reason told fd h0 (fresh := fresh) hb
    exact memberStarted_of_wait hw hwt hwp hwe hwg
  · rw [if_neg hbz, enterReady_split _ _ _ _ _ _ _ _ _ _ hm fresh]
    exact readyRest_started _ _ _ _ _ _ _ _ _ _ rfl rfl fresh

/-- A new acceptance run cannot inherit a prior visit's sign-off. A replay that already has its run leaves it alone. -/
theorem enterMember_accepting (q : Stepping) (t : Task) (p : Int64) (mb : Bool) (c : Handoff) (reason : String)
    (told : Notice) (fa : Bool) (fd : FailedInput) (ha : (stepAt t p).1.phase = Accepting) (fresh : Bool := false) :
    enterMember q t p mb c reason told fa fd fresh =
      let run : Run := { (default : Run) with
        task := t.id, place := p, role := (stepAt t p).1.role, claim := claimOf q.s (memberView t p) p }
      let st := mootOwed (mootAgentMember q t.id p Core.EntrySuperseded)
        (fun o => o.task == t.id && o.place == p) Core.EntrySuperseded
      let notice : Notice := { (default : Notice) with
        to := q.s.owner, kind := "owner-step-start", task := t.id, place := p, role := (stepAt t p).1.role,
        phase := (stepAt t p).1.phase, why := reason }
      if fa && decide (run ∈ st.s.runs) then tellEnded st told
      else
        let entered := clearSignOff st (memberView t p)
        (emit (tellEnded { entered with s.runs := putRun entered.s.runs run } told)
          { (default : Effect) with kind := EffectNotice, notice := notice }).2 := by
  rw [Rows.EnterExact.enterMember_cases q t p mb c reason told fa fd fresh, if_pos (beq_iff_eq.2 ha)]
  dsimp only
  have ho : (clearSignOff (acceptingWithdrawals q t p) (memberView t p)).s.owner = q.s.owner := by
    rw [clearSignOff_s]
    change (acceptingWithdrawals q t p).s.owner = q.s.owner
    unfold acceptingWithdrawals
    obtain ⟨_, _, _, he, _⟩ := Rows.EnterExact.mootOwed_eq
      (mootAgentMember q t.id p Core.EntrySuperseded) (fun o => o.task == t.id && o.place == p) Core.EntrySuperseded
    rw [he, Rows.EnterExact.mootAgentMember_spec]
  split
  · rfl
  · rw [ho]

private theorem memberStarted_acceptanceTail (st : Stepping) (view : Task) (run : Run) (notice told : Notice)
    (fa : Bool) (u : Task) (r : Int64) :
    Workflow.memberStarted (if fa && decide (run ∈ st.s.runs) then tellEnded st told
      else
        let entered := clearSignOff st view
        (emit (tellEnded { entered with s.runs := putRun entered.s.runs run } told)
          { (default : Effect) with kind := EffectNotice, notice := notice }).2).s u r =
      Workflow.memberStarted st.s u r := by
  split
  · unfold tellEnded
    split <;> rfl
  · rw [clearSignOff_s]
    unfold tellEnded
    split <;> rfl

private theorem memberStarted_filtered (q : Stepping) (t : Task) (p : Int64) (u : Task) (r : Int64) :
    Workflow.memberStarted { q.s with
      owed := q.s.owed.filter (fun o => !(o.task == t.id && o.place == p))
      agentWaiters := q.s.agentWaiters.filter (fun w => !(w.task == t.id && w.place == p)) } u r =
      if u.id == t.id && r == p then
        tookReport u r || q.s.openRuns.any (fun run =>
          run.task == u.id && run.place == r && run.generation == q.s.generation)
      else Workflow.memberStarted q.s u r := by
  unfold Workflow.memberStarted memberHasOtherStart
  dsimp only
  by_cases hkey : (u.id == t.id && r == p) = true
  · rw [if_pos hkey]
    have ⟨hu, hr⟩ : u.id = t.id ∧ r = p := by
      simpa only [Bool.and_eq_true, beq_iff_eq] using hkey
    have ho : ((q.s.owed.filter fun o => !(o.task == t.id && o.place == p)).any
        fun o => o.task == u.id && o.place == r) = false := by
      apply Bool.eq_false_iff.mpr
      intro h
      obtain ⟨o, hmem, hm⟩ := List.any_eq_true.1 h
      have hn := (List.mem_filter.1 hmem).2
      rw [hu, hr] at hm
      simp [hm] at hn
    have hw : ((q.s.agentWaiters.filter fun w => !(w.task == t.id && w.place == p)).any
        fun w => w.task == u.id && w.place == r && w.generation == q.s.generation && w.episode != 0) = false := by
      apply Bool.eq_false_iff.mpr
      intro h
      obtain ⟨w, hmem, hm⟩ := List.any_eq_true.1 h
      have hn := (List.mem_filter.1 hmem).2
      simp only [Bool.and_eq_true, hu, hr] at hm
      simp [hm.1.1.1, hm.1.1.2] at hn
    simp only [ho, hw, Bool.or_false, Bool.false_eq_true, ↓reduceIte]
    cases tookReport u r <;> rfl
  · rw [if_neg hkey]
    have outside {a : String} {i : Int64} (ha : a = u.id) (hi : i = r) :
        (!(a == t.id && i == p)) = true := by
      rw [ha, hi]
      cases h : (u.id == t.id && r == p)
      · rfl
      · exact (hkey h).elim
    have ho : ((q.s.owed.filter fun o => !(o.task == t.id && o.place == p)).any
        fun o => o.task == u.id && o.place == r) =
        (q.s.owed.any fun o => o.task == u.id && o.place == r) := by
      apply any_congr_mem
      intro o hm
      simp only [Bool.and_eq_true, beq_iff_eq] at hm
      simp only [List.mem_filter, outside hm.1 hm.2, and_true]
    have hw : ((q.s.agentWaiters.filter fun w => !(w.task == t.id && w.place == p)).any
        fun w => w.task == u.id && w.place == r && w.generation == q.s.generation && w.episode != 0) =
        (q.s.agentWaiters.any fun w =>
          w.task == u.id && w.place == r && w.generation == q.s.generation && w.episode != 0) := by
      apply any_congr_mem
      intro w hm
      simp only [Bool.and_eq_true, beq_iff_eq] at hm
      simp only [List.mem_filter, outside hm.1.1.1 hm.1.1.2, and_true]
    rw [ho, hw]

/-- Acceptance withdraws the wait and owe at its key. A taken report or a current open run still marks that key
started, and every other task and place keeps its prior startedness. -/
theorem memberStarted_accepting (q : Stepping) (t : Task) (p : Int64) (mb : Bool) (c : Handoff) (reason : String)
    (told : Notice) (fa : Bool) (fd : FailedInput) (ha : (stepAt t p).1.phase = Accepting) (u : Task) (r : Int64)
    (fresh : Bool := false) :
    Workflow.memberStarted (enterMember q t p mb c reason told fa fd fresh).s u r =
      if u.id == t.id && r == p then
        tookReport u r || q.s.openRuns.any (fun run =>
          run.task == u.id && run.place == r && run.generation == q.s.generation)
      else Workflow.memberStarted q.s u r := by
  let B := acceptingWithdrawals q t p
  have hEntry : Workflow.memberStarted (enterMember q t p mb c reason told fa fd fresh).s u r =
      Workflow.memberStarted B.s u r := by
    rw [enterMember_accepting q t p mb c reason told fa fd ha fresh]
    let run : Run := { (default : Run) with
      task := t.id, place := p, role := (stepAt t p).1.role, claim := claimOf q.s (memberView t p) p }
    let notice : Notice := { (default : Notice) with
      to := q.s.owner, kind := "owner-step-start", task := t.id, place := p, role := (stepAt t p).1.role,
      phase := (stepAt t p).1.phase, why := reason }
    exact memberStarted_acceptanceTail B (memberView t p) run notice told fa u r
  have hOwed : B.s.owed = q.s.owed.filter (fun o => !(o.task == t.id && o.place == p)) := by
    change (acceptingWithdrawals q t p).s.owed = _
    unfold acceptingWithdrawals
    rw [mootOwed_owed, Rows.EnterExact.mootAgentMember_spec]
  have hWait : B.s.agentWaiters = q.s.agentWaiters.filter (fun w => !(w.task == t.id && w.place == p)) := by
    change (acceptingWithdrawals q t p).s.agentWaiters = _
    unfold acceptingWithdrawals
    rw [(mootOwed_fields _ _ _).1, Rows.EnterExact.mootAgentMember_spec]
  have hB : Only q B t.id (· = p) := only_acceptingWithdrawals q t p
  rw [hEntry]
  unfold Workflow.memberStarted memberHasOtherStart
  rw [hOwed, hWait, hB.generation, hB.openRuns]
  exact memberStarted_filtered q t p u r

/-- Item 5(b): where every member is started, a hand-off enters none and changes nothing. -/
theorem handMembers_started_id (ti : Nat) (start : Owe) :
    ∀ (ps : List Int64) (st : Stepping),
      (∀ p ∈ ps, Workflow.memberStarted st.s (st.s.tasks.getD ti default) p = true) → handMembers ti start ps st = st
  | [], _, _ => rfl
  | p :: ps, st, h => by
    simp only [handMembers]
    rw [if_pos (h p List.mem_cons_self)]
    exact handMembers_started_id ti start ps st fun r hr => h r (List.mem_cons_of_mem _ hr)

/-- A hand-off keeps every member started that was started before it, the ids fresh. -/
theorem handMembers_keeps (ti : Nat) (start : Owe) :
    ∀ (ps : List Int64) (st : Stepping), (∀ p ∈ ps, isStepPlace (st.s.tasks.getD ti default) p = true) →
      Rows.IdsBelowOf st (st.s.tasks.getD ti default).id → 0 ≤ st.s.lastEffect.toInt →
      st.s.lastEffect.toInt + (((handMembers ti start ps st).effects.length - st.effects.length : Nat) : Int) ≤
        2 ^ 63 - 1 →
      ∀ r, Workflow.memberStarted st.s (st.s.tasks.getD ti default) r = true →
        Workflow.memberStarted (handMembers ti start ps st).s (st.s.tasks.getD ti default) r = true
  | [], _, _, _, _, _, _, hr => hr
  | p :: ps, st, hs, hI, h0, hb, r, hr => by
    simp only [handMembers] at hb ⊢
    by_cases hms : Workflow.memberStarted st.s (st.s.tasks.getD ti default) p = true
    · rw [if_pos hms] at hb ⊢
      exact handMembers_keeps ti start ps st (fun q hq => hs q (List.mem_cons_of_mem _ hq)) hI h0 hb r hr
    · rw [if_neg hms] at hb ⊢
      obtain ⟨ht, hs', hIX, h0X, hbY, hbX⟩ := hand_step ti start p ps st hs hI h0 _ rfl hb
      have h1 := enterMember_only st (st.s.tasks.getD ti default) p start.movedBack start.report start.reason
        default true start.failed (hs p List.mem_cons_self) (Or.inl rfl) hI h0 (fresh := start.fresh) hbX
      have hrp : r ≠ p := fun h => hms (h ▸ hr)
      have hrX := (h1.memberStarted (t := st.s.tasks.getD ti default) rfl hrp).trans hr
      have h2 := handMembers_keeps ti start ps _ hs' hIX h0X hbY r (by rw [ht]; exact hrX)
      rw [ht] at h2
      exact h2

/-- Item 5(c): after a hand-off of a group's start, every member it was handed at a step place that is not an
acceptance is started, the ids fresh (`IdsBelowOf`, a last id at or above 0, and room below the largest `Int64` for
ids the hand-off mints). An accepting member puts a run instead of owing a worker start (`memberStarted_accepting`). -/
theorem handMembers_started (ti : Nat) (start : Owe) :
    ∀ (ps : List Int64) (st : Stepping), (∀ p ∈ ps, isStepPlace (st.s.tasks.getD ti default) p = true) →
      Rows.IdsBelowOf st (st.s.tasks.getD ti default).id → 0 ≤ st.s.lastEffect.toInt →
      st.s.lastEffect.toInt + (((handMembers ti start ps st).effects.length - st.effects.length : Nat) : Int) ≤
        2 ^ 63 - 1 →
      ∀ p ∈ ps, (stepAt (st.s.tasks.getD ti default) p).1.phase ≠ Accepting →
        Workflow.memberStarted (handMembers ti start ps st).s (st.s.tasks.getD ti default) p = true
  | [], _, _, _, _, _, _, hr, _ => absurd hr List.not_mem_nil
  | p :: ps, st, hs, hI, h0, hb, r, hr, ha => by
    have hs1 : ∀ q ∈ ps, isStepPlace (st.s.tasks.getD ti default) q = true :=
      fun q hq => hs q (List.mem_cons_of_mem _ hq)
    simp only [handMembers] at hb ⊢
    by_cases hms : Workflow.memberStarted st.s (st.s.tasks.getD ti default) p = true
    · rw [if_pos hms] at hb ⊢
      by_cases hrp : r = p
      · rw [hrp]
        exact handMembers_keeps ti start ps st hs1 hI h0 hb p hms
      · exact handMembers_started ti start ps st hs1 hI h0 hb r ((List.mem_cons.1 hr).resolve_left hrp) ha
    · rw [if_neg hms] at hb ⊢
      obtain ⟨ht, hs', hIX, h0X, hbY, hbX⟩ := hand_step ti start p ps st hs hI h0 _ rfl hb
      by_cases hrp : r = p
      · rw [hrp]
        have hX := enterMember_started st (st.s.tasks.getD ti default) p start.movedBack start.report
          start.reason default true start.failed (isStepPlace_eq_true (hs p List.mem_cons_self)).2.2
          (by rw [← hrp]; exact ha) h0 (fresh := start.fresh) hbX
        have h2 := handMembers_keeps ti start ps _ hs' hIX h0X hbY p (by rw [ht]; exact hX)
        rw [ht] at h2
        exact h2
      · have h2 := handMembers_started ti start ps _ hs' hIX h0X hbY r
          ((List.mem_cons.1 hr).resolve_left hrp) (by rw [ht]; exact ha)
        rw [ht] at h2
        exact h2

/-- Retirement can remove open runs, owed work and held starts, and mint withdrawal and run-end effects. -/
structure Retires (a b : Stepping) : Prop where
  state : b.s =
    { a.s with
      openRuns := b.s.openRuns
      owed := b.s.owed
      lastEffect := b.s.lastEffect
      agentWaiters := b.s.agentWaiters }
  runs : b.s.openRuns.Sublist a.s.openRuns
  owed : ∀ o ∈ b.s.owed, o ∈ a.s.owed
  mints : Rows.EnterExact.Mints a b
  count : ∀ p : Effect → Bool, (∀ e, e.kind = EffectMoot → p e = false) →
    (∀ e, e.kind = EffectEndStep → p e = false) → Rows.count p b = Rows.count p a
  waits : b.s.agentWaiters.Sublist a.s.agentWaiters

private theorem Retires.refl (st : Stepping) : Retires st st :=
  ⟨rfl, List.Sublist.refl _, fun _ h => h, Rows.EnterExact.mints_refl _, fun _ _ _ => rfl, List.Sublist.refl _⟩

private theorem Retires.trans {a b c : Stepping} (h₁ : Retires a b) (h₂ : Retires b c) : Retires a c := by
  refine ⟨h₂.state.trans ?_, h₂.runs.trans h₁.runs, fun o h => h₁.owed o (h₂.owed o h),
    Rows.EnterExact.mints_trans h₁.mints h₂.mints, fun p hm he => (h₂.count p hm he).trans (h₁.count p hm he),
    h₂.waits.trans h₁.waits⟩
  rw [h₁.state]

private theorem Retires.mootOwed (st : Stepping) (m : Owed → Bool) (cause : Core.Withdrawal) :
    Retires st (mootOwed st m cause) := by
  obtain ⟨ow, last, es, h, -⟩ := Rows.EnterExact.mootOwed_eq st m cause
  refine ⟨by rw [h], ?_, Rows.mootOwed_owed_sub st m cause,
    Rows.EnterExact.mints_mootOwed st m cause, fun p hm _ => Rows.count_mootOwed p hm st m cause, ?_⟩
  · simpa only [h] using List.Sublist.refl st.s.openRuns
  · simpa only [h] using List.Sublist.refl st.s.agentWaiters

private theorem Retires.mootWaits (st : Stepping) (m : AgentWaiter → Bool) (cause : Core.Withdrawal) :
    Retires st (mootAgentWaits st m cause) := by
  have he := Rows.EnterExact.mootAgentWaits_spec st m cause
  dsimp only at he
  refine ⟨by rw [he], ?_, ?_, ?_, fun p hm _ => Rows.count_mootAgentWaits p hm st m cause, ?_⟩
  · simpa only [he] using List.Sublist.refl st.s.openRuns
  · rw [he]
    exact fun _ h => h
  · rw [he]
    exact ⟨_, rfl, rfl, Rows.EnterExact.waitWithdrawals_numbered _ _ _ _ _ _,
      fun w hw => Or.inl ⟨w, (List.mem_filter.1 hw).1, rfl⟩⟩
  · rw [he]
    exact List.filter_sublist

private theorem Retires.emitEnd (st : Stepping) (e : Effect) (he : e.kind = EffectEndStep) :
    Retires st (emit st e).2 :=
  ⟨rfl, List.Sublist.refl _, fun _ h => h, Rows.EnterExact.mints_emit st e, fun p _ hp => by
    simp only [Rows.count_emit, hp { e with id := st.s.lastEffect + 1 } he,
      Bool.false_eq_true, ↓reduceIte, Nat.add_zero], List.Sublist.refl _⟩

private theorem Retires.keepRuns (st : Stepping) (kept : List OpenRun) (hk : kept.Sublist st.s.openRuns) :
    Retires st { st with s.openRuns := kept } :=
  ⟨rfl, hk, fun _ h => h, Rows.EnterExact.mints_same rfl rfl (fun w hw => ⟨w, hw, rfl⟩), fun _ _ _ => rfl,
    List.Sublist.refl _⟩

private theorem endOverRuns_frame (st : Stepping) (starting : Option StartPlace) (scope : OpenRun → Bool) :
    Retires st (endOverRuns st starting scope) ∧ (endOverRuns st starting scope).s.agentWaiters = st.s.agentWaiters := by
  let P : List OpenRun → Stepping × List OpenRun → Prop := fun done b =>
    Retires st b.1 ∧ b.1.s.openRuns = st.s.openRuns ∧ b.2.Sublist done ∧ b.1.s.agentWaiters = st.s.agentWaiters
  unfold endOverRuns
  simp only [Id.run_bind]
  generalize hres : (forIn st.s.openRuns (st, ([] : List OpenRun)) _ : Id (Stepping × List OpenRun)) = res
  have hP : P st.s.openRuns res := by
    rw [← hres]
    refine Rows.forIn_prefix _ _ _ P ⟨Retires.refl st, rfl, List.Sublist.slnil, rfl⟩ ?_
    rintro done r rest ⟨b, kept⟩ _ ⟨hb, hr, hk, hw⟩
    have skip : kept.Sublist (done ++ [r]) := by
      simpa only [List.append_nil] using hk.append (List.Sublist.slnil.cons r)
    dsimp only [Id.run, pure, bind]
    split
    · exact ⟨_, rfl, hb, hr, hk.append (List.Sublist.refl [r]), hw⟩
    split
    · exact ⟨_, rfl, hb, hr, skip, hw⟩
    split
    · let m := fun o : Owed => o.task == r.task && o.role == r.role && o.entry == r.entry
      have hm := Retires.mootOwed b m Core.RunEnd
      have hr' : (mootOwed b m Core.RunEnd).s.openRuns = b.s.openRuns := by
        obtain ⟨_, _, _, he, -⟩ := Rows.EnterExact.mootOwed_eq b m Core.RunEnd
        rw [he]
      exact ⟨_, rfl, hb.trans (hm.trans (Retires.emitEnd _ _ rfl)), hr'.trans hr, skip,
        (mootOwed_fields b m Core.RunEnd).1.trans hw⟩
    · exact ⟨_, rfl, hb.trans (Retires.emitEnd _ _ rfl), hr, skip, hw⟩
  obtain ⟨hq, hr, hk, hw⟩ := hP
  split
  · exact ⟨hq.trans (Retires.keepRuns _ _ (hr.symm ▸ hk)), hw⟩
  · exact ⟨hq, hw⟩

theorem endOverRuns_retires (st : Stepping) (starting : Option StartPlace) (scope : OpenRun → Bool) :
    Retires st (endOverRuns st starting scope) := (endOverRuns_frame st starting scope).1

theorem endOverRuns_agentWaiters (st : Stepping) (starting : Option StartPlace) (scope : OpenRun → Bool) :
    (endOverRuns st starting scope).s.agentWaiters = st.s.agentWaiters := (endOverRuns_frame st starting scope).2

theorem handGroupPreflight_retires (st : Stepping) (t : Task) (ps : List Int64) :
    Retires st (handGroupPreflight st t ps) := by
  let inGroup := fun r : OpenRun => r.task == t.id && ps.contains r.place
  let ended := endOverRuns st none inGroup
  let repaired := if repairsHeld t ps then
      mootOwed (mootAgentWaits ended (handGroupRepairsHeldWait ended.s t ps) Core.EntrySuperseded)
        (handGroupRepairsHeldOwe t ps) Core.EntrySuperseded
    else ended
  have hEnd : Retires st ended := endOverRuns_retires st none inGroup
  have hRepair : Retires st repaired := by
    unfold repaired
    split
    · exact (hEnd.trans (Retires.mootWaits _ _ _)).trans (Retires.mootOwed _ _ _)
    · exact hEnd
  change Retires st (if t.wait != "" then mootOwed repaired (handGroupSupersedesOwe repaired.s t ps)
    Core.EntrySuperseded else repaired)
  split
  · exact hRepair.trans (Retires.mootOwed _ _ _)
  · exact hRepair

/-- Only the obsolete waits selected after the run sweep are removed. -/
theorem handGroupPreflight_agentWaiters (st : Stepping) (t : Task) (ps : List Int64) :
    (handGroupPreflight st t ps).s.agentWaiters = st.s.agentWaiters.filter (fun w =>
      !handGroupRepairsHeldWait (endOverRuns st none (fun r => r.task == t.id && ps.contains r.place)).s t ps w) := by
  let inGroup := fun r : OpenRun => r.task == t.id && ps.contains r.place
  let ended := endOverRuns st none inGroup
  let drops := handGroupRepairsHeldWait ended.s t ps
  let repaired := if repairsHeld t ps then
      mootOwed (mootAgentWaits ended drops Core.EntrySuperseded) (handGroupRepairsHeldOwe t ps) Core.EntrySuperseded
    else ended
  have hEnd : ended.s.agentWaiters = st.s.agentWaiters := endOverRuns_agentWaiters st none inGroup
  have hw : repaired.s.agentWaiters = st.s.agentWaiters.filter (fun w => !drops w) := by
    unfold repaired
    split
    · rw [(mootOwed_fields _ _ _).1, Rows.EnterExact.mootAgentWaits_spec]
      change ended.s.agentWaiters.filter (fun w => !drops w) = _
      rw [hEnd]
    · rename_i hn
      rw [hEnd]
      symm
      exact List.filter_eq_self.mpr fun w _ => by
        simp [drops, handGroupRepairsHeldWait, Bool.eq_false_iff.2 hn]
  change (if t.wait != "" then mootOwed repaired (handGroupSupersedesOwe repaired.s t ps)
    Core.EntrySuperseded else repaired).s.agentWaiters = st.s.agentWaiters.filter (fun w => !drops w)
  split
  · exact (mootOwed_fields _ _ _).1.trans hw
  · exact hw

/-- Removing the records of retired work cannot change an unstarted member to started. -/
theorem Retires.notStarted {a b : Stepping} (h : Retires a b) (t : Task) (p : Int64)
    (hn : memberStarted a.s t p = false) : memberStarted b.s t p = false := by
  have hg : b.s.generation = a.s.generation := by simpa only using congrArg State.generation h.state
  unfold memberStarted memberHasOtherStart at hn ⊢
  rw [hg]
  by_cases ht : tookReport t p = true
  · simpa only [if_pos ht, Bool.true_or] using hn
  · rw [if_neg ht] at hn ⊢
    let owns := fun w : AgentWaiter => w.task == t.id && w.place == p &&
      w.generation == a.s.generation && w.episode != 0
    have hq := (Bool.or_eq_false_iff.1 hn).1
    change (if a.s.agentWaiters.any owns then true else _) = false at hq
    split at hq
    · cases hq
    · rename_i hNoWait
      have hb : b.s.agentWaiters.any owns = false := List.any_eq_false.2 fun w hw hm =>
        hNoWait (List.any_eq_true.2 ⟨w, h.waits.subset hw, hm⟩)
      change ((if b.s.agentWaiters.any owns then true else _) || _) = false
      rw [if_neg (Bool.eq_false_iff.mp hb)]
      exact Bool.or_eq_false_iff.2
        ⟨List.any_eq_false.2 (fun r hr => List.any_eq_false.1 hq r (h.runs.subset hr)),
          List.any_eq_false.2 (fun o ho => List.any_eq_false.1 (Bool.or_eq_false_iff.1 hn).2 o (h.owed o ho))⟩

/-- The start `handGroup` hands each member: `start`, or, where it carries no report of its own and no group's reports,
`start` carrying the work the group reads (`completedWork`). -/
def handStart (s : State) (ti : Nat) (start : Owe) : Owe :=
  if (start.report == default && start.groupReports.isEmpty) = true then
    { start with report := completedWork s (s.tasks.getD ti default) }
  else start

/-- An owed start clears just the handed task's wait; putting an already empty wait changes nothing. -/
theorem clearOwedHandOffWait_tasks (st : Stepping) (ti from_ : Nat) :
    (clearOwedHandOffWait st ti from_).s.tasks =
      if (st.effects.drop from_).any (fun f => f.kind == EffectOweTask && f.owe.task == (st.s.tasks.getD ti default).id)
      then putTask st.s.tasks ti { st.s.tasks.getD ti default with wait := "" } else st.s.tasks := by
  unfold clearOwedHandOffWait
  dsimp only
  by_cases h : (st.effects.drop from_).any
      (fun f => f.kind == EffectOweTask && f.owe.task == (st.s.tasks.getD ti default).id) = true
  · simp only [h, Bool.and_true, ↓reduceIte]
    by_cases hw : (st.s.tasks.getD ti default).wait = ""
    · have ht : ({ st.s.tasks.getD ti default with wait := "" } : Task) = st.s.tasks.getD ti default := by
        rw [← hw]
      have set_self : ∀ (l : List Task) (i : Nat), l.set i (l.getD i default) = l := by
        intro l
        induction l with
        | nil => intro i; rfl
        | cons t l ih =>
          intro i
          cases i with
          | zero => simp
          | succ i =>
            rw [List.set_cons_succ, List.getD_cons_succ, ih i]
      simp only [hw, bne_self_eq_false, Bool.false_eq_true, ↓reduceIte, ht, putTask, set_self]
    · rw [if_pos (bne_iff_ne.2 hw)]
  · have hf := Bool.eq_false_iff.2 h
    simp only [hf, Bool.and_false, Bool.false_eq_true, ↓reduceIte]

theorem clearOwedHandOffWait_effects (st : Stepping) (ti from_ : Nat) :
    (clearOwedHandOffWait st ti from_).effects = st.effects := by
  unfold clearOwedHandOffWait
  dsimp only
  split <;> rfl

theorem clearOwedHandOffWait_memberStarted (st : Stepping) (ti from_ : Nat) (t : Task) (p : Int64) :
    Workflow.memberStarted (clearOwedHandOffWait st ti from_).s t p = Workflow.memberStarted st.s t p := by
  unfold clearOwedHandOffWait
  dsimp only
  split <;> rfl

/-- The hand-off reads the prepared state and clears the wait only for an owe after preparation. -/
theorem handGroup_out (st : Stepping) (ti : Nat) (start : Owe) :
    let t := st.s.tasks.getD ti default
    let places := groupOf t
    let pre := handGroupPreflight st t places
    let start' := if start.report == default && start.groupReports.isEmpty then
      { start with report := completedWork pre.s t } else start
    (handGroup st ti start).out =
      (clearOwedHandOffWait
        { handMembers ti start' places { pre with carry := start'.groupReports } with carry := [] }
        ti pre.effects.length).out := rfl

/-- If all members are started after retirement, no member is entered and no task wait clears. -/
theorem handGroup_started_id (st : Stepping) (ti : Nat) (start : Owe) :
    let t := st.s.tasks.getD ti default
    let places := groupOf t
    let pre := handGroupPreflight st t places
    (∀ p ∈ places, Workflow.memberStarted pre.s t p = true) →
    (handGroup st ti start).out = pre.out := by
  intro t places pre hall
  let start' := if start.report == default && start.groupReports.isEmpty then
    { start with report := completedWork pre.s t } else start
  let launch := { pre with carry := start'.groupReports }
  have ht : launch.s.tasks = st.s.tasks := by
    simpa only using congrArg State.tasks (handGroupPreflight_retires st t places).state
  have hh := handMembers_started_id ti start' places launch (by rw [ht]; exact hall)
  have hout : (handGroup st ti start).out =
      (clearOwedHandOffWait { handMembers ti start' places launch with carry := [] } ti pre.effects.length).out :=
    handGroup_out st ti start
  rw [hout, hh]
  simp [clearOwedHandOffWait, Stepping.out, launch]

/-- After the hand-off of the start of a group at a step place, every member that is not an acceptance is started,
the ids fresh. -/
theorem handGroup_started (st : Stepping) (ti : Nat) (start : Owe)
    (hat : isStepPlace (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at» = true)
    (hI : Rows.IdsBelowOf st (st.s.tasks.getD ti default).id) (h0 : 0 ≤ st.s.lastEffect.toInt)
    (hb : st.s.lastEffect.toInt + (((handGroup st ti start).effects.length - st.effects.length : Nat) : Int) ≤
      2 ^ 63 - 1) :
    ∀ p ∈ groupOf (st.s.tasks.getD ti default), (stepAt (st.s.tasks.getD ti default) p).1.phase ≠ Accepting →
      Workflow.memberStarted (handGroup st ti start).s (st.s.tasks.getD ti default) p = true := by
  let t := st.s.tasks.getD ti default
  let places := groupOf t
  let pre := handGroupPreflight st t places
  let start' := if start.report == default && start.groupReports.isEmpty then
    { start with report := completedWork pre.s t } else start
  let launch := { pre with carry := start'.groupReports }
  let base := handMembers ti start' places launch
  have hpre := handGroupPreflight_retires st t places
  have ht : launch.s.tasks = st.s.tasks := by simpa only using congrArg State.tasks hpre.state
  have hps : ∀ p ∈ places, isStepPlace (launch.s.tasks.getD ti default) p = true := by
    rw [ht]
    exact fun _ hp => mem_groupOf_isStepPlace hat hp
  have hm : Rows.EnterExact.Mints st launch := Rows.EnterExact.mints_trans hpre.mints
    (Rows.EnterExact.mints_same rfl rfl (fun w hw => ⟨w, hw, rfl⟩))
  have hout : (handGroup st ti start).out =
      (clearOwedHandOffWait { base with carry := [] } ti pre.effects.length).out :=
    handGroup_out st ti start
  have he : (handGroup st ti start).effects = base.effects :=
    (congrArg Prod.snd hout).trans (clearOwedHandOffWait_effects _ _ _)
  have hb' := hb
  rw [he] at hb'
  obtain ⟨hbPre, hp0, hbMembers⟩ := room_split hm (mints_handMembers ti start' places launch hps) h0 hb'
  have hi : Rows.IdsBelowOf launch (launch.s.tasks.getD ti default).id := by
    rw [ht]
    exact idsBelowOf_step hI hm (fun w hw => Or.inl (hpre.waits.subset hw)) h0 hbPre
  intro p hp hn
  have hsOut : (handGroup st ti start).s = (clearOwedHandOffWait { base with carry := [] } ti pre.effects.length).s :=
    congrArg Prod.fst hout
  rw [hsOut, clearOwedHandOffWait_memberStarted]
  have hs := handMembers_started ti start' places launch hps hi hp0 hbMembers p hp (by rw [ht]; exact hn)
  rwa [ht] at hs

/-! ## Axioms -/

/-- info: '_private.Cores.Workflow.HandGroupFacts.0.Workflow.HandGroup.Retires.refl' depends on axioms: [propext] -/
#guard_msgs (whitespace := lax) in #print axioms Retires.refl

/-- info: '_private.Cores.Workflow.HandGroupFacts.0.Workflow.HandGroup.Retires.trans' depends on axioms: [propext, Quot.sound] -/
#guard_msgs (whitespace := lax) in #print axioms Retires.trans

/-- info: '_private.Cores.Workflow.HandGroupFacts.0.Workflow.HandGroup.Retires.mootOwed' depends on axioms: [propext, Quot.sound] -/
#guard_msgs (whitespace := lax) in #print axioms Retires.mootOwed

/-- info: '_private.Cores.Workflow.HandGroupFacts.0.Workflow.HandGroup.Retires.emitEnd' depends on axioms: [propext] -/
#guard_msgs (whitespace := lax) in #print axioms Retires.emitEnd

/-- info: '_private.Cores.Workflow.HandGroupFacts.0.Workflow.HandGroup.Retires.keepRuns' depends on axioms: [propext] -/
#guard_msgs (whitespace := lax) in #print axioms Retires.keepRuns

/-- info: 'Workflow.HandGroup.endOverRuns_retires' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs (whitespace := lax) in #print axioms endOverRuns_retires

/-- info: 'Workflow.HandGroup.endOverRuns_agentWaiters' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs (whitespace := lax) in #print axioms endOverRuns_agentWaiters

/-- info: 'Workflow.HandGroup.handGroupPreflight_retires' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms handGroupPreflight_retires

/-- info: 'Workflow.HandGroup.handGroupPreflight_agentWaiters' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs (whitespace := lax) in #print axioms handGroupPreflight_agentWaiters

/-- info: 'Workflow.HandGroup.Retires.notStarted' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Retires.notStarted

/-- info: 'Workflow.HandGroup.Only.refl' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Only.refl

/-- info: 'Workflow.HandGroup.Only.trans' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Only.trans

/-- info: 'Workflow.HandGroup.Only.mono' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Only.mono

/-- info: 'Workflow.HandGroup.Only.memberStarted' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Only.memberStarted

/-- info: 'Workflow.HandGroup.Adds.refl' does not depend on any axioms -/
#guard_msgs in #print axioms Adds.refl

/-- info: 'Workflow.HandGroup.Adds.trans' does not depend on any axioms -/
#guard_msgs in #print axioms Adds.trans

/-- info: 'Workflow.HandGroup.Adds.memberStarted' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Adds.memberStarted

/-- info: 'Workflow.HandGroup.enterMember_adds' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms enterMember_adds

/-- info: 'Workflow.HandGroup.enterMembers_adds' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms enterMembers_adds

/-- info: 'Workflow.HandGroup.handMembers_adds' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms handMembers_adds

/-- info: 'Workflow.HandGroup.enterMember_only' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms enterMember_only

/-- info: 'Workflow.HandGroup.enterMembers_only' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms enterMembers_only

/-- info: 'Workflow.HandGroup.startBusy_of_memberBusy' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms startBusy_of_memberBusy

/-- info: 'Workflow.HandGroup.enterMember_at' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms enterMember_at

/-- info: 'Workflow.HandGroup.handMembers_only' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms handMembers_only

/-- info: 'Workflow.HandGroup.handMembers_started_id' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms handMembers_started_id

/-- info: 'Workflow.HandGroup.handMembers_started' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms handMembers_started

/-- info: 'Workflow.HandGroup.enterMember_accepting' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms enterMember_accepting

/-- info: 'Workflow.HandGroup.memberStarted_accepting' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms memberStarted_accepting

/-- info: 'Workflow.HandGroup.handGroup_out' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms handGroup_out

/-- info: 'Workflow.HandGroup.handGroup_started_id' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms handGroup_started_id

/-- info: 'Workflow.HandGroup.handGroup_started' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms handGroup_started

/-- info: 'Workflow.HandGroup.enterGroup_split' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms enterGroup_split

/-- info: 'Workflow.HandGroup.enterMember_busy_valid' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms enterMember_busy_valid

/-- info: 'Workflow.HandGroup.groupOf_eq_cons' depends on axioms: [propext] -/
#guard_msgs in #print axioms groupOf_eq_cons

/-- info: 'Workflow.HandGroup.at_not_mem_groupAfter' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms at_not_mem_groupAfter

/-- info: 'Workflow.HandGroup.Adds.mono' does not depend on any axioms -/
#guard_msgs in #print axioms Adds.mono

/-- info: 'Workflow.HandGroup.mints_enterMember'' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms mints_enterMember'

/-- info: 'Workflow.HandGroup.mints_handMembers' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms mints_handMembers

end Workflow.HandGroup
