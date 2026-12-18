import Cores.Workflow.Proofs

/-!
# A repeated `AwaitAgent`

doc.go "AwaitAgent at time t" (lines 389-398): an `AwaitAgent` that takes its start holds it in a wait whose Episode is
its `await_agent` effect's id, of that task, place and Generation. Where a core-owned wait (Episode above 0) of that
task, place and Generation stands and is still valid, an `AwaitAgent` changes nothing; a wait of no episode is one the
next `AwaitAgent` takes the start from again. `await_agent_again` states the same `AwaitAgent` twice: where the first
gave its `await_agent` an id other than 0, the second changes nothing; where the first gave it id 0, the second takes
the start again.
-/

namespace Workflow

namespace AwaitAgentRepeat

set_option linter.unusedSimpArgs false

/-- The copy's guard of an `AwaitAgent` passes: `start`'s task, the first of its id, at index `ti`, runs at `start`'s
place, whose step `step` is of `start`'s Role and Phase on its Claim. -/
def Takes (s : State) (start : Owe) (ti : Nat) (step : LineStep) : Prop :=
  taskIndex s.tasks start.task = (ti, true) ∧ stepAt (s.tasks.getD ti default) start.place = (step, true) ∧
  (s.tasks.getD ti default).«at» = start.place ∧ (s.tasks.getD ti default).state = TaskRunning ∧
  step.role = start.role ∧ step.phase = start.phase ∧ claimOf s (s.tasks.getD ti default) start.place = start.claim

/-- The copy's path of an `AwaitAgent` that takes its start, waiting from `since`. -/
def held (s : State) (at_ : Core.Time) (start : Owe) (ti : Nat) (step : LineStep) (since : Core.Time) : Stepping :=
  waitAgent (forgetRunningAgent (mootOwed { s, effects := [], «at» := at_ }
      (fun o => o.task == (s.tasks.getD ti default).id && o.place == (s.tasks.getD ti default).«at» &&
        o.role == step.role) Core.EntrySuperseded) (s.tasks.getD ti default).id)
    (s.tasks.getD ti default) step start since

/-- The copy's path of an `AwaitAgent` whose agent is free: the start owed at once, by the call the release of its
wait makes (`agentAvailable`'s `enterReady`, `fromAgentWait` true). -/
def owes (s : State) (at_ : Core.Time) (start : Owe) (ti : Nat) (step : LineStep) : Stepping :=
  enterReady { s, effects := [], «at» := at_ } (s.tasks.getD ti default) step start.claim start.movedBack
    start.report start.reason default true start.failed

/-- No claim of the step's agent holds it and no earlier waiter does: the copy's `startBusy` is false. -/
def Free (s : State) (start : Owe) (ti : Nat) (step : LineStep) : Prop :=
  startBusy s (s.tasks.getD ti default) step start.claim = false

/-- The core owes this start already: a task owed at that place and role, on the start's claim. -/
def Owing (s : State) (start : Owe) (ti : Nat) (step : LineStep) : Prop :=
  (s.owed.any fun o => o.task == (s.tasks.getD ti default).id && o.place == (s.tasks.getD ti default).«at» &&
    o.role == step.role && o.claim == start.claim) = true

/-- The awaitAgent loop's pass: what the copy's `forIn` body does with one wait. -/
abbrev pass (s : State) (t : Task) (w : AgentWaiter) (p : Option (State × List Effect) × Core.Time) :
    Id (ForInStep (Option (State × List Effect) × Core.Time)) :=
  if (w.generation != s.generation || w.task != t.id || w.place != t.«at») = true then pure (ForInStep.yield (none, p.2))
  else if (w.episode != 0 && invalidAgentWait s w == "") = true then pure (ForInStep.done (some (s, []), p.2))
  else if (w.episode == 0) = true then pure (ForInStep.yield (none, w.since))
  else pure (ForInStep.yield (none, p.2))


theorem pass_none_or (s : State) (t : Task) (l : List AgentWaiter) (b0 : Core.Time) :
    (forIn l ((none : Option (State × List Effect)), b0) (pass s t)).1 = none ∨
      (forIn l ((none : Option (State × List Effect)), b0) (pass s t)).1 = some (s, []) := by
  induction l generalizing b0 with
  | nil => exact Or.inl rfl
  | cons w l ih =>
    rw [List.forIn_cons]
    unfold pass
    repeat' split
    all_goals first | exact Or.inr rfl | exact ih _

theorem pass_none (s : State) (t : Task) :
    ∀ (l : List AgentWaiter) (b0 : Core.Time),
      (∀ w ∈ l, w.generation = s.generation → w.task = t.id → w.place = t.«at» → w.episode ≠ 0 →
        invalidAgentWait s w ≠ "") →
      (forIn l ((none : Option (State × List Effect)), b0) (pass s t)).1 = none
  | [], _, _ => rfl
  | w :: l, b0, h => by
    rw [List.forIn_cons]
    have hl := pass_none s t l
    have hw := h w List.mem_cons_self
    have hr : ∀ x ∈ l, x.generation = s.generation → x.task = t.id → x.place = t.«at» → x.episode ≠ 0 →
        invalidAgentWait s x ≠ "" := fun x hx => h x (List.mem_cons_of_mem _ hx)
    unfold pass
    by_cases h1 : (w.generation != s.generation || w.task != t.id || w.place != t.«at») = true
    · simp only [h1, ↓reduceIte]; exact hl _ hr
    · simp only [Bool.or_eq_true, bne_iff_ne, ne_eq, not_or, Decidable.not_not] at h1
      obtain ⟨⟨hg, ht⟩, hp⟩ := h1
      have h2 : (w.episode != 0 && invalidAgentWait s w == "") = false := by
        by_cases he : w.episode = 0
        · simp [he]
        · simp [hw hg ht hp he]
      simp only [hg, ht, hp, bne_self_eq_false, Bool.or_false, Bool.false_eq_true, ↓reduceIte, h2]
      split <;> exact hl _ hr

/-- Where the core owes the start already, an `AwaitAgent` whose guard passes and whose agent is free changes
nothing: the owe is the live start. -/
theorem awaitAgent_owing (s : State) (at_ : Core.Time) (start : Owe) (ti : Nat) (step : LineStep)
    (hT : Takes s start ti step) (hf : Free s start ti step) (hO : Owing s start ti step)
    (hn : ∀ w ∈ s.agentWaiters, w.generation = s.generation → w.task = start.task → w.place = start.place →
      w.episode ≠ 0 → invalidAgentWait s w ≠ "") :
    awaitAgent s at_ start = (s, []) := by
  obtain ⟨hti, hst, hat, hrun, hrole, hph, hcl⟩ := hT
  have hid : (s.tasks.getD ti default).id = start.task := by
    have h := SettleFrame.taskIndex_found (show (taskIndex s.tasks start.task).2 = true by rw [hti])
    rw [hti] at h
    exact h
  unfold awaitAgent
  dsimp only [Id.run, pure, bind]
  rw [hti]
  dsimp only
  split
  · rename_i hg; simp at hg
  rw [hst]
  dsimp only
  split
  · rename_i hg
    simp only [hat, hrun, hrole, hph, hcl, bne_self_eq_false, Bool.not_true, Bool.or_false, Bool.false_eq_true] at hg
  have hP := pass_none s (s.tasks.getD ti default) s.agentWaiters at_ (fun w hw hg ht hp he =>
    hn w hw hg (ht.trans hid) (hp.trans hat) he)
  generalize hL : (forIn s.agentWaiters ((none : Option (State × List Effect)), at_) _ :
    Id (Option (State × List Effect) × Core.Time)) = L
  have hL' : L = forIn s.agentWaiters ((none : Option (State × List Effect)), at_) (pass s (s.tasks.getD ti default)) :=
    hL.symm
  rw [← hL'] at hP
  rw [hP]
  dsimp only
  have hfree : startBusy s (s.tasks.getD ti default) step start.claim = false := hf
  have howed : (s.owed.any fun o => o.task == (s.tasks.getD ti default).id &&
      o.place == (s.tasks.getD ti default).«at» && o.role == step.role && o.claim == start.claim) = true := hO
  simp only [hfree, Bool.not_false, ↓reduceIte, howed, ↓reduceIte]

/-- An `AwaitAgent` changes nothing, owes its start at once where the agent is free and the core owes it no start
there, or holds it in a wait where the agent is busy; the last two with the guard passed. -/
theorem awaitAgent_cases (s : State) (at_ : Core.Time) (start : Owe) :
    awaitAgent s at_ start = (s, []) ∨
      (∃ (ti : Nat) (step : LineStep), Takes s start ti step ∧ Free s start ti step ∧ ¬ Owing s start ti step ∧
        awaitAgent s at_ start = ((owes s at_ start ti step).s, (owes s at_ start ti step).effects)) ∨
      (∃ (ti : Nat) (step : LineStep) (since : Core.Time), Takes s start ti step ∧ ¬ Free s start ti step ∧
        awaitAgent s at_ start = ((held s at_ start ti step since).s, (held s at_ start ti step since).effects)) := by
  unfold awaitAgent
  dsimp only [Id.run, pure, bind]
  generalize hti : taskIndex s.tasks start.task = p
  obtain ⟨ti, ok⟩ := p
  dsimp only
  split
  · exact Or.inl rfl
  rename_i hok
  have hok' : ok = true := by simpa using hok
  subst hok'
  generalize hst : stepAt (s.tasks.getD ti default) start.place = q
  obtain ⟨step, ok2⟩ := q
  dsimp only
  split
  · exact Or.inl rfl
  rename_i hg
  simp only [Bool.or_eq_true, bne_iff_ne, ne_eq, Bool.not_eq_true', not_or, Decidable.not_not] at hg
  obtain ⟨⟨⟨⟨⟨hok2, hat⟩, hrun⟩, hrole⟩, hph⟩, hcl⟩ := hg
  have hok2' : ok2 = true := by simpa using hok2
  subst hok2'
  have hT : Takes s start ti step := ⟨hti, hst, hat, hrun, hrole, hph, hcl⟩
  have hP := pass_none_or s (s.tasks.getD ti default) s.agentWaiters at_
  generalize hL : (forIn s.agentWaiters ((none : Option (State × List Effect)), at_) _ :
    Id (Option (State × List Effect) × Core.Time)) = L
  have hL' : L = forIn s.agentWaiters ((none : Option (State × List Effect)), at_) (pass s (s.tasks.getD ti default)) :=
    hL.symm
  rw [← hL'] at hP
  rcases hP with h | h
  · rw [h]
    dsimp only
    by_cases hb : startBusy s (s.tasks.getD ti default) step start.claim = true
    · refine Or.inr (Or.inr ⟨ti, step, L.2, hT, ?_, ?_⟩)
      · unfold Free; rw [hb]; exact Bool.noConfusion
      · simp only [hb, Bool.not_true, Bool.false_eq_true, ↓reduceIte]
        rfl
    · simp only [Bool.not_eq_true] at hb
      simp only [hb, Bool.not_false, ↓reduceIte]
      by_cases ho : (s.owed.any fun o => o.task == (s.tasks.getD ti default).id &&
          o.place == (s.tasks.getD ti default).«at» && o.role == step.role && o.claim == start.claim) = true
      · simp only [ho, ↓reduceIte]
        exact Or.inl trivial
      · simp only [Bool.not_eq_true] at ho
        refine Or.inr (Or.inl ⟨ti, step, hT, hb, ?_, ?_⟩)
        · unfold Owing; rw [ho]; exact Bool.noConfusion
        · simp only [ho, Bool.false_eq_true, ↓reduceIte]
          rfl
  · left
    rw [h]

/-- Where the guard passes, no valid core-owned wait of that task, place and Generation stands, and the step's
agent is busy, an `AwaitAgent` takes its start along the copy's wait path. -/
theorem awaitAgent_takes (s : State) (at_ : Core.Time) (start : Owe) (ti : Nat) (step : LineStep)
    (hT : Takes s start ti step)
    (hb : ¬ Free s start ti step)
    (hn : ∀ w ∈ s.agentWaiters, w.generation = s.generation → w.task = start.task → w.place = start.place →
      w.episode ≠ 0 → invalidAgentWait s w ≠ "") :
    ∃ since, awaitAgent s at_ start = ((held s at_ start ti step since).s, (held s at_ start ti step since).effects) := by
  have hbusy : startBusy s (s.tasks.getD ti default) step start.claim = true := by
    unfold Free at hb
    exact Bool.not_eq_false _ |>.mp hb
  obtain ⟨hti, hst, hat, hrun, hrole, hph, hcl⟩ := hT
  have hid : (s.tasks.getD ti default).id = start.task := by
    have h := SettleFrame.taskIndex_found (show (taskIndex s.tasks start.task).2 = true by rw [hti])
    rw [hti] at h
    exact h
  unfold awaitAgent
  dsimp only [Id.run, pure, bind]
  rw [hti]
  dsimp only
  split
  · rename_i hg; simp at hg
  rw [hst]
  dsimp only
  split
  · rename_i hg
    simp only [hat, hrun, hrole, hph, hcl, bne_self_eq_false, Bool.not_true, Bool.or_false, Bool.false_eq_true] at hg
  have hP := pass_none s (s.tasks.getD ti default) s.agentWaiters at_ (fun w hw hg ht hp he =>
    hn w hw hg (ht.trans hid) (hp.trans hat) he)
  generalize hL : (forIn s.agentWaiters ((none : Option (State × List Effect)), at_) _ :
    Id (Option (State × List Effect) × Core.Time)) = L
  have hL' : L = forIn s.agentWaiters ((none : Option (State × List Effect)), at_) (pass s (s.tasks.getD ti default)) :=
    hL.symm
  rw [← hL'] at hP
  rw [hP]
  dsimp only
  simp only [hbusy, Bool.not_true, Bool.false_eq_true, ↓reduceIte]
  exact ⟨L.2, rfl⟩

/-- Where the guard passes, no valid core-owned wait stands, the agent is free and the core owes no start of that
task at that place and role on that claim, an `AwaitAgent` owes the start at once. -/
theorem awaitAgent_owes (s : State) (at_ : Core.Time) (start : Owe) (ti : Nat) (step : LineStep)
    (hT : Takes s start ti step) (hf : Free s start ti step) (ho : ¬ Owing s start ti step)
    (hn : ∀ w ∈ s.agentWaiters, w.generation = s.generation → w.task = start.task → w.place = start.place →
      w.episode ≠ 0 → invalidAgentWait s w ≠ "") :
    awaitAgent s at_ start = ((owes s at_ start ti step).s, (owes s at_ start ti step).effects) := by
  have hfree : startBusy s (s.tasks.getD ti default) step start.claim = false := hf
  have howed : (s.owed.any fun o => o.task == (s.tasks.getD ti default).id &&
      o.place == (s.tasks.getD ti default).«at» && o.role == step.role && o.claim == start.claim) = false := by
    unfold Owing at ho
    exact Bool.not_eq_true _ |>.mp ho
  obtain ⟨hti, hst, hat, hrun, hrole, hph, hcl⟩ := hT
  have hid : (s.tasks.getD ti default).id = start.task := by
    have h := SettleFrame.taskIndex_found (show (taskIndex s.tasks start.task).2 = true by rw [hti])
    rw [hti] at h
    exact h
  unfold awaitAgent
  dsimp only [Id.run, pure, bind]
  rw [hti]
  dsimp only
  split
  · rename_i hg; simp at hg
  rw [hst]
  dsimp only
  split
  · rename_i hg
    simp only [hat, hrun, hrole, hph, hcl, bne_self_eq_false, Bool.not_true, Bool.or_false, Bool.false_eq_true] at hg
  have hP := pass_none s (s.tasks.getD ti default) s.agentWaiters at_ (fun w hw hg ht hp he =>
    hn w hw hg (ht.trans hid) (hp.trans hat) he)
  generalize hL : (forIn s.agentWaiters ((none : Option (State × List Effect)), at_) _ :
    Id (Option (State × List Effect) × Core.Time)) = L
  have hL' : L = forIn s.agentWaiters ((none : Option (State × List Effect)), at_) (pass s (s.tasks.getD ti default)) :=
    hL.symm
  rw [← hL'] at hP
  rw [hP]
  dsimp only
  simp only [hfree, Bool.not_false, ↓reduceIte, howed, Bool.false_eq_true]
  rfl

/-! ## The wait a taken start leaves -/

theorem lastAfter_eq : ∀ (L : Int64) (l : List Owed), lastAfter L l = L + Int64.ofNat l.length
  | L, [] => by simp [lastAfter]
  | L, _ :: os => by
    rw [lastAfter, lastAfter_eq (L + 1) os, List.length_cons, Int64.ofNat_add, Int64.add_assoc, Int64.add_comm 1]
    rfl

theorem startWithdrawals_length (issue : String) (gen : Int64) (task : String) (by_ : Core.Withdrawal) :
    ∀ (last : Core.EffectID) (ws : List AgentWaiter),
      (startWithdrawals issue gen task by_ last ws).length ≤ ws.length
  | _, [] => by simp [startWithdrawals]
  | last, w :: ws => by
    unfold startWithdrawals
    split
    · have := startWithdrawals_length issue gen task by_ (last + 1) ws
      simp only [List.length_cons]
      omega
    · have := startWithdrawals_length issue gen task by_ last ws
      simp only [List.length_cons]
      omega

theorem startWithdrawals_moot (issue : String) (gen : Int64) (task : String) (by_ : Core.Withdrawal) :
    ∀ (last : Core.EffectID) (ws : List AgentWaiter) (f : Effect),
      f ∈ startWithdrawals issue gen task by_ last ws → f.kind = EffectMoot
  | _, [], f, h => by simp [startWithdrawals] at h
  | last, w :: ws, f, h => by
    unfold startWithdrawals at h
    split at h
    · rcases List.mem_cons.mp h with rfl | h
      · rfl
      · exact startWithdrawals_moot issue gen task by_ _ ws f h
    · exact startWithdrawals_moot issue gen task by_ _ ws f h

/-- An id the allocator gives after `n` more ids, from a last id at or above 0 that does not wrap, is not 0. -/
theorem id_ne_zero (L : Int64) (n : Nat) (h0 : 0 ≤ L.toInt) (h1 : L.toInt + n < 2 ^ 63 - 1) :
    L + Int64.ofNat n + 1 ≠ 0 := by
  intro h
  have h2 := congrArg Int64.toInt h
  rw [Int64.toInt_add, Int64.toInt_add, Int64.toInt_ofNat_of_lt (by omega)] at h2
  simp at h2
  unfold Int.bmod at h2
  dsimp only at h2
  split at h2 <;> omega

/-- The wait `waitAgent q t step start since` holds. -/
def newWait (q : Stepping) (t : Task) (step : LineStep) (start : Owe) (since : Core.Time) : AgentWaiter :=
  { generation := q.s.generation, task := t.id, place := t.«at», role := step.role, claim := start.claim,
    agent := (agentOfStep step start.claim).planned, claimAgent := (agentOfStep step start.claim).claim, since,
    episode := q.s.lastEffect + Int64.ofNat (startWithdrawals q.s.issue q.s.generation t.id Core.EntrySuperseded
      q.s.lastEffect q.s.agentWaiters).length + 1,
    childrenHeld := false,
    start := { (default : Owe) with
      claim := start.claim, role := step.role, task := t.id, place := t.«at», phase := step.phase,
      movedBack := start.movedBack, report := start.report, reason := start.reason, failed := start.failed } }

theorem waitAgent_waiters (q : Stepping) (t : Task) (step : LineStep) (start : Owe) (since : Core.Time) :
    (waitAgent q t step start since).s.agentWaiters =
      put (q.s.agentWaiters.filter (·.task != t.id)) (newWait q t step start since)
        (fun a b => (compare a.since b.since).then <| (compare a.task b.task).then (compare a.episode b.episode)) := by
  unfold waitAgent
  simp only [Id.run_bind, Id.run_pure, mootAgentTask_spec, emit_eq]
  rfl

/-- What the taken start leaves: one wait of the task, of the state's Generation at the start's place, valid by the
stale rule, its Episode the id of the step's one `await_agent`, which the allocator gives after at most one id per
owed task and per held start; and the guard still passes. -/
theorem held_holds (s : State) (at_ : Core.Time) (start : Owe) (ti : Nat) (step : LineStep) (since : Core.Time)
    (hT : Takes s start ti step) :
    ∃ w ∈ (held s at_ start ti step since).s.agentWaiters,
      w.generation = (held s at_ start ti step since).s.generation ∧ w.task = start.task ∧ w.place = start.place ∧
      staleWait (held s at_ start ti step since).s w = "" ∧
      (∀ f ∈ (held s at_ start ti step since).effects, f.kind = EffectAwaitAgent → f.id = w.episode) ∧
      (∃ f ∈ (held s at_ start ti step since).effects, f.kind = EffectAwaitAgent) ∧
      (∀ x ∈ (held s at_ start ti step since).s.agentWaiters, x.task = start.task → x = w) ∧
      (∃ n ≤ s.owed.length + s.agentWaiters.length, w.episode = s.lastEffect + Int64.ofNat n + 1) ∧
      Takes (held s at_ start ti step since).s start ti step := by
  obtain ⟨hti, hst, hat, hrun, hrole, hph, hcl⟩ := hT
  have hlt : ti < s.tasks.length := by
    have h := SettleFrame.taskIndex_bound (show (taskIndex s.tasks start.task).2 = true by rw [hti])
    rw [hti] at h
    exact h
  have hid : (s.tasks.getD ti default).id = start.task := by
    have h := SettleFrame.taskIndex_found (show (taskIndex s.tasks start.task).2 = true by rw [hti])
    rw [hti] at h
    exact h
  generalize hT : s.tasks.getD ti default = t at hst hat hrun hcl hid
  let m : Owed → Bool := fun o => o.task == t.id && o.place == t.«at» && o.role == step.role
  obtain ⟨ra, hra⟩ := forgetRunningAgent_eq (mootOwed { s, effects := [], «at» := at_ } m Core.EntrySuperseded) t.id
  have hH : held s at_ start ti step since = waitAgent { mootOwed { s, effects := [], «at» := at_ } m
      Core.EntrySuperseded with s.runningAgents := ra } t step start since := by
    unfold held
    rw [hT, ← hra]
  rw [hH]
  generalize hq : ({ mootOwed { s, effects := [], «at» := at_ } m Core.EntrySuperseded with s.runningAgents := ra } :
    Stepping) = q
  have hqt : q.s.tasks = s.tasks := by rw [← hq, mootOwed_eq]
  have hqg : q.s.generation = s.generation := by rw [← hq, mootOwed_eq]
  have hqw : q.s.agentWaiters = s.agentWaiters := by rw [← hq, mootOwed_eq]
  have hqa : q.s.ownArchitect = s.ownArchitect := by rw [← hq, mootOwed_eq]
  have hql : q.s.lastEffect = s.lastEffect + Int64.ofNat (s.owed.filter m).length := by
    rw [← hq, mootOwed_eq, lastAfter_eq]
  have hqe : ∀ f ∈ q.effects, f.kind = EffectMoot := by
    rw [← hq, mootOwed_eq]
    intro f hf
    exact (mem_emitted_moot (by simpa using hf)).1
  have hti' : taskIndex q.s.tasks t.id = (ti, true) := by rw [hqt, hid]; exact hti
  have hids : (putTask q.s.tasks ti { t with wait := WaitAgent }).map (·.id) = s.tasks.map (·.id) := by
    rw [hqt]; exact SettleFrame.map_id_set (by rw [hT])
  have hW := waitAgent_eq q t step start since
  dsimp only at hW
  rw [hti'] at hW
  have htasks : (waitAgent q t step start since).s.tasks = putTask q.s.tasks ti { t with wait := WaitAgent } := by
    rw [hW]
  have hgen : (waitAgent q t step start since).s.generation = s.generation := by rw [hW]; exact hqg
  have harch : (waitAgent q t step start since).s.ownArchitect = s.ownArchitect := by rw [hW]; exact hqa
  have hti2 : taskIndex (waitAgent q t step start since).s.tasks start.task = (ti, true) := by
    rw [htasks, taskIndex_map hids]; exact hti
  have hget : (waitAgent q t step start since).s.tasks.getD ti default = { t with wait := WaitAgent } := by
    rw [htasks, hqt]; exact SettleFrame.getD_set_self hlt
  have hcl2 : claimOf (waitAgent q t step start since).s { t with wait := WaitAgent } start.place = start.claim := by
    rw [← hcl]
    unfold claimOf
    rw [harch]
    rfl
  refine ⟨newWait q t step start since, by rw [waitAgent_waiters]; exact mem_put_self _ _ _, ?_, hid, hat, ?_, ?_, ?_,
    ?_, ?_, ⟨hti2, ?_, by rw [hget]; exact hat, by rw [hget]; exact hrun, hrole, hph, by rw [hget]; exact hcl2⟩⟩
  · show q.s.generation = _
    rw [hgen, hqg]
  · have hti3 : taskIndex (waitAgent q t step start since).s.tasks t.id = (ti, true) := by rw [hid]; exact hti2
    have hsa : stepAt { t with wait := WaitAgent, state := TaskRunning } t.«at» = (step, true) := by
      rw [hat]; exact hst
    have hcl3 : claimOf (waitAgent q t step start since).s { t with wait := WaitAgent, state := TaskRunning } t.«at» =
        start.claim := by
      rw [← hrun]; rw [← hat] at hcl2; exact hcl2
    unfold staleWait
    rw [taskWithId_eq]
    simp only [newWait, hgen, hqg, ne_eq, not_true_eq_false, ↓reduceIte, hti3, hget]
    simp only [KeepsWaitAt, WantsWait, hrun, hsa, hcl3, true_or, not_true_eq_false, ↓reduceIte, and_self,
      implies_true, true_and, and_true, not_false_eq_true, Bool.not_true, Bool.false_eq_true]
  · intro f hf hk
    rw [hW] at hf
    simp only [List.mem_append, List.mem_cons, List.mem_nil_iff, or_false] at hf
    rcases hf with (hf | hf) | rfl | rfl
    · rw [hqe f hf] at hk; exact absurd hk (by decide)
    · rw [startWithdrawals_moot _ _ _ _ _ _ f hf] at hk; exact absurd hk (by decide)
    · rfl
    · exact absurd hk (by show EffectOpen ≠ EffectAwaitAgent; decide)
  · rw [hW]
    first
      | exact ⟨_, List.mem_append_right _ List.mem_cons_self, rfl⟩
      | exact ⟨_, List.mem_append_right _ (List.mem_append_right _ List.mem_cons_self), rfl⟩
  · intro x hx hxt
    rw [waitAgent_waiters] at hx
    rcases mem_put hx with hx | hx
    · simp only [List.mem_filter, bne_iff_ne, ne_eq] at hx
      exact absurd (hxt.trans hid.symm) hx.2
    · exact hx
  · refine ⟨(s.owed.filter m).length + (startWithdrawals q.s.issue q.s.generation t.id Core.EntrySuperseded
      q.s.lastEffect q.s.agentWaiters).length, ?_, ?_⟩
    · have h1 := List.length_filter_le m s.owed
      have h2 := startWithdrawals_length q.s.issue q.s.generation t.id Core.EntrySuperseded q.s.lastEffect
        q.s.agentWaiters
      have h3 : q.s.agentWaiters.length = s.agentWaiters.length := by rw [hqw]
      omega
    · simp only [newWait, hql, Int64.ofNat_add, Int64.add_assoc]
  · rw [hget]; exact hst

end AwaitAgentRepeat

open AwaitAgentRepeat

/-! ## The same `AwaitAgent` again -/

/-- doc.go "AwaitAgent at time t", applied twice: the same `AwaitAgent` again changes nothing. `hId` is the copy's
id contract on the input: LastEffect is at or above 0 and the ids this step gives (at most one per owed task, one per
held start, and the `await_agent`'s own) do not wrap past the largest Int64. Under it the first `AwaitAgent` that
takes its start gives its `await_agent`, the wait's Episode, an id above 0, so the wait is core-owned (doc.go
lines 301-303) and still valid when the second comes.

Where the contract comes from, outside this core: a subject's minted id starts at 0 and is only ever written back
from the state the step leaves (`packages/daemon/internal/corerun/apply.go:326-332,389,401-402`), and
`mintedInOrder` (called at `apply.go:389-392`, defined at `apply.go:448-465`) refuses a step whose effect ids do not
rise above the id the subject minted before it, or whose next state's last id falls below one it emitted, because a
reused id would name two effects. `TestAReloadsMintedIsNeverBelowTheHighestCommittedId`
(`packages/daemon/internal/corerun/workflowcore/minted_test.go:10-34`) is its test: it plants a reload whose minted id
is below an open obligation's and fails. So LastEffect at or above 0, and rising, is the runner's rule, not an
assumption of this proof; the Int64 bound is this step's own arithmetic.

S2 restates it to the hand-off that opens a wait (`hw`), since a hand-off whose agent is free owes the start
instead, and the second hand-off of an owed start is `OwedStartNotCheckedAgain` (`awaitAgent_owing`,
`StartHandedOff.owed_not_checked_again`). -/
def AwaitAgentAgainChangesNothing (stepFn : State → Event → State × List Effect) : Prop :=
  ∀ (s : State) (e : Event), e.kind = EventAwaitAgent →
    0 ≤ s.lastEffect.toInt ∧ s.lastEffect.toInt + s.owed.length + s.agentWaiters.length < 2 ^ 63 - 1 →
    (∃ f ∈ (stepFn s e).2, f.kind = EffectAwaitAgent) →
    stepFn (stepFn s e).1 e = ((stepFn s e).1, [])

/-- The entry a free agent's start makes leaves the start owed, and leaves the tasks and the held starts as they
were, so the same hand-off again finds it owed. -/
theorem owes_owing (s : State) (at_ : Core.Time) (start : Owe) (ti : Nat) (step : LineStep)
    (hm : step.phase ≠ Merging) :
    (AwaitAgentRepeat.owes s at_ start ti step).s.tasks = s.tasks ∧
    (AwaitAgentRepeat.owes s at_ start ti step).s.agentWaiters = s.agentWaiters ∧
    ((AwaitAgentRepeat.owes s at_ start ti step).s.owed.any fun o => o.task == (s.tasks.getD ti default).id &&
      o.place == (s.tasks.getD ti default).«at» && o.role == step.role &&
      o.claim == start.claim) = true := by
  have hm' : (step.phase == Merging) = false := by simpa using hm
  have hte : ∀ x : Stepping, (tellEnded x default).s.owed = x.s.owed := by
    intro x; unfold tellEnded; split <;> rfl
  have hre : ∀ (x : Stepping) (u : Task) (st' : LineStep) (c : String),
      (rememberRunningAgent x u st' c).s.owed = x.s.owed := by
    intro x u st' c; unfold rememberRunningAgent; split <;> rfl
  refine ⟨Rows.enterReady_tasks_eq _ _ _ _ _ _ _ _ _ _ hm, enterReady_agentWaiters _ _ _ _ _ _ _ _ _, ?_⟩
  unfold AwaitAgentRepeat.owes
  rw [enterReady_agent_owe { s, effects := [], «at» := at_ } (s.tasks.getD ti default) step start.claim
    start.movedBack start.report start.reason default start.failed (by rw [hm']; rfl) (by rw [hm']; rfl)]
  simp only [hm', Bool.false_and, Bool.false_eq_true, ↓reduceIte]
  rw [hte, hre]
  simp [List.any_append]

/-- The entry a free agent's start makes writes no `await_agent`: it owes the start, it does not hold it. -/
theorem owes_no_await (s : State) (at_ : Core.Time) (start : Owe) (ti : Nat) (step : LineStep) :
    ∀ g ∈ (AwaitAgentRepeat.owes s at_ start ti step).effects, g.kind ≠ EffectAwaitAgent := by
  have h := Rows.awaits_enterReady { s, effects := [], «at» := at_ } (s.tasks.getD ti default) step start.claim
    start.movedBack start.report start.reason default true start.failed
  simp only [Rows.count] at h
  intro g hg hk
  have hz : ((AwaitAgentRepeat.owes s at_ start ti step).effects.countP fun e => e.kind == EffectAwaitAgent) = 0 := by
    unfold AwaitAgentRepeat.owes
    rw [h]
    rfl
  rw [List.countP_eq_zero] at hz
  exact absurd (hz g hg) (by simp [hk])

/-- The entry of a merging step whose agent was free takes the merge already made (`take_merge`), else owes its
merger (`owe_task`): either way the hand-off leaves an effect of its own. The copy once held `not_free_not_merging`
("a busy agent is a step that reserves one: never a merge"), which LEGION's merger-agent rule of 2026-12-18 (agreed
03:02Z) makes false: a merge reserves its merger's agent as any step reserves its own, so a busy agent may be a
merge. LEGION's decision of 2026-12-18 on this restatement reads the take as the step's next move, under its take
rule of 01:51Z, so a take meets the repeat rule as an owe does.

The one merging entry that leaves no effect of its own is the merge whose own pull request merged into another
issue's branch, which is no merge of the task's work (R24): the entry tells the phase finished and nothing else
(`enterReady`'s merged-base branch). The rule names that case as its input, `hmb`. -/
theorem owes_merging (s : State) (at_ : Core.Time) (start : Owe) (ti : Nat) (step : LineStep)
    (hmb : (step.phase == Merging && (s.tasks.getD ti default).pullState == PullRequestMerged &&
      (s.tasks.getD ti default).pullMergedIntoIssueBase) = false) :
    ∃ g ∈ (AwaitAgentRepeat.owes s at_ start ti step).effects,
      g.kind = EffectOweTask ∨ g.kind = EffectTakeMerge := by
  unfold AwaitAgentRepeat.owes
  by_cases ht : (step.phase == Merging && takesMergeAtMove s (s.tasks.getD ti default)) = true
  · rw [enterReady_agent_take { s, effects := [], «at» := at_ } (s.tasks.getD ti default) step start.claim
      start.movedBack start.report start.reason default start.failed ht, takeMerge_eq, emit_eq]
    exact ⟨_, List.mem_append_right _ (List.mem_singleton_self _), Or.inr rfl⟩
  · have htf : (step.phase == Merging && takesMergeAtMove s (s.tasks.getD ti default)) = false := by
      simpa using ht
    have hcount := owes_enterReady_merging { s, effects := [], «at» := at_ } (s.tasks.getD ti default) step
      start.claim start.movedBack start.report start.reason default true start.failed htf hmb
    simp only [Rows.count] at hcount
    have hpos : 0 < (AwaitAgentRepeat.owes s at_ start ti step).effects.countP
        (fun e => e.kind == EffectOweTask) := by
      unfold AwaitAgentRepeat.owes
      rw [hcount]
      simp
    rcases hd : (AwaitAgentRepeat.owes s at_ start ti step).effects.find?
      (fun e => e.kind == EffectOweTask) with _ | g
    · exfalso
      have hz : (AwaitAgentRepeat.owes s at_ start ti step).effects.countP
          (fun e => e.kind == EffectOweTask) = 0 := by
        rw [List.countP_eq_zero]
        exact fun g hg => by
          have := List.find?_eq_none.1 hd g hg
          simpa using this
      omega
    · exact ⟨g, List.mem_of_find?_eq_some hd, Or.inl (by simpa using List.find?_some hd)⟩

/-- The entry a free agent's start makes owes the start: one `owe_task` among its effects. -/
theorem owes_owe_task (s : State) (at_ : Core.Time) (start : Owe) (ti : Nat) (step : LineStep)
    (hm : step.phase ≠ Merging) :
    ∃ g ∈ (AwaitAgentRepeat.owes s at_ start ti step).effects, g.kind = EffectOweTask := by
  have h := Rows.owes_enterReady { s, effects := [], «at» := at_ } (s.tasks.getD ti default) step start.claim
    start.movedBack start.report start.reason default true start.failed hm
  simp only [Rows.count] at h
  have hpos : 0 < (AwaitAgentRepeat.owes s at_ start ti step).effects.countP
      (fun e => e.kind == EffectOweTask) := by
    unfold AwaitAgentRepeat.owes
    rw [h]
    simp
  rcases hd : (AwaitAgentRepeat.owes s at_ start ti step).effects.find? (fun e => e.kind == EffectOweTask) with
    _ | g
  · exfalso
    have hz : (AwaitAgentRepeat.owes s at_ start ti step).effects.countP (fun e => e.kind == EffectOweTask) = 0 := by
      rw [List.countP_eq_zero]
      exact fun g hg => by
        have := List.find?_eq_none.1 hd g hg
        simpa using this
    omega
  · exact ⟨g, List.mem_of_find?_eq_some hd, by simpa using List.find?_some hd⟩


theorem await_agent_again_changes_nothing : AwaitAgentAgainChangesNothing step := by
  intro s e he hId hw0
  rw [step_awaitAgent_eq he, step_awaitAgent_eq he]
  rw [step_awaitAgent_eq he] at hw0
  rcases awaitAgent_cases s e.«at» e.agentStart with h | ⟨ti, stp, hT, hF, hO, h⟩ | ⟨ti, stp, since, hT, hb, h⟩
  · rw [h]
    exact h
  · -- The agent was free: the step owed the start and wrote no `await_agent`, so `hw0` cannot hold.
    exfalso
    rw [h] at hw0
    obtain ⟨f, hfm, hfk⟩ := hw0
    have hno : ∀ g ∈ (AwaitAgentRepeat.owes s e.«at» e.agentStart ti stp).effects, g.kind ≠ EffectAwaitAgent := by
      intro g hg
      exact owes_no_await s e.«at» e.agentStart ti stp g hg
    exact hno f hfm hfk
  · rw [h]
    dsimp only
    obtain ⟨w, hw, hg, ht, hp, hst, hf, ⟨f, hfm, hfk⟩, -, ⟨n, hn, hep⟩, -⟩ := held_holds s e.«at» e.agentStart ti stp since hT
    refine (step_awaitAgent_eq he).symm.trans (await_agent_held_changes_nothing _ e he ⟨w, hw, ?_, hg, ht, hp, hst⟩)
    rw [hep]
    exact id_ne_zero _ _ hId.1 (by omega)

/-- The owed tasks a taken start leaves: the input's, with the ones owed at its place and role withdrawn, so the
start it held is owed no longer. -/
theorem held_owed (s : State) (at_ : Core.Time) (start : Owe) (ti : Nat) (step : LineStep) (since : Core.Time) :
    (held s at_ start ti step since).s.owed =
      s.owed.filter (fun o => !(o.task == (s.tasks.getD ti default).id &&
        o.place == (s.tasks.getD ti default).«at» && o.role == step.role)) := by
  unfold held
  rw [waitAgent_eq]
  dsimp only
  obtain ⟨ra, hra⟩ := forgetRunningAgent_eq (mootOwed { s, effects := [], «at» := at_ }
    (fun o => o.task == (s.tasks.getD ti default).id && o.place == (s.tasks.getD ti default).«at» &&
      o.role == step.role) Core.EntrySuperseded) (s.tasks.getD ti default).id
  rw [hra, mootOwed_eq]

/-- A taken start writes only the task's wait, so each task of the state it leaves keeps its step's phase, its own
pull request's state and whether that merged into another issue's branch: the facts the merge's entry reads. -/
theorem held_merge_facts (s : State) (at_ : Core.Time) (start : Owe) (ti : Nat) (step : LineStep)
    (since : Core.Time)
    (h : ∀ t ∈ s.tasks, ((stepAt t t.«at»).1.phase == Merging && t.pullState == PullRequestMerged &&
      t.pullMergedIntoIssueBase) = false) (j : Nat) :
    ((stepAt ((held s at_ start ti step since).s.tasks.getD j default)
        ((held s at_ start ti step since).s.tasks.getD j default).«at»).1.phase == Merging &&
      ((held s at_ start ti step since).s.tasks.getD j default).pullState == PullRequestMerged &&
      ((held s at_ start ti step since).s.tasks.getD j default).pullMergedIntoIssueBase) = false := by
  have hT : ∃ i v, (held s at_ start ti step since).s.tasks = s.tasks.set i v ∧
      (v.pullState = (s.tasks.getD ti default).pullState ∧
        v.pullMergedIntoIssueBase = (s.tasks.getD ti default).pullMergedIntoIssueBase ∧
        stepAt v v.«at» = stepAt (s.tasks.getD ti default) (s.tasks.getD ti default).«at») := by
    refine ⟨(taskIndex s.tasks (s.tasks.getD ti default).id).1,
      { s.tasks.getD ti default with wait := WaitAgent }, ?_, rfl, rfl, rfl⟩
    unfold held
    rw [waitAgent_eq]
    dsimp only
    obtain ⟨ra, hra⟩ := forgetRunningAgent_eq (mootOwed { s, effects := [], «at» := at_ }
      (fun o => o.task == (s.tasks.getD ti default).id && o.place == (s.tasks.getD ti default).«at» &&
        o.role == step.role) Core.EntrySuperseded) (s.tasks.getD ti default).id
    rw [hra, mootOwed_eq]
    rfl
  obtain ⟨i, v, hTs, hps, hpb, hst⟩ := hT
  by_cases hj : j < (held s at_ start ti step since).s.tasks.length
  · have hm : (held s at_ start ti step since).s.tasks.getD j default ∈
        (held s at_ start ti step since).s.tasks := by
      rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hj, Option.getD_some]
      exact List.getElem_mem hj
    rw [hTs] at hm
    rcases List.mem_or_eq_of_mem_set hm with hx | hx
    · rw [hTs]
      exact h _ hx
    · rw [hTs, hx, hps, hpb, hst]
      by_cases hlt : ti < s.tasks.length
      · exact h (s.tasks.getD ti default) (by
          rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hlt, Option.getD_some]
          exact List.getElem_mem hlt)
      · rw [List.getD_eq_getElem?_getD, List.getElem?_eq_none (by omega), Option.getD_none]
        decide
  · rw [List.getD_eq_getElem?_getD, List.getElem?_eq_none (by omega), Option.getD_none]
    decide

/-- The rule's other case: where the first `AwaitAgent` gave its `await_agent` id 0, the wait it left has no
episode, so it is not the core's own and does not stop the next hand-off: the same `AwaitAgent` again judges the
start again, holding it in another wait where its agent is busy, or owing it where the agent is free (S2's rule;
the first hand-off held it, and the wait it left reserves the agent for its own task alone). Where the step is the
merge and the merge was made already, the hand-off takes it (`take_merge`) instead of owing its merger: the step's
next move under LEGION's take rule of 2026-12-18 01:51Z, with its merger-agent rule of 03:02Z, which lets a merge
wait for its agent. The input `hmb` names the one case outside the rule: a merge whose own pull request merged into
another issue's branch, which is no merge of the task's work (R24), whose entry tells the phase finished alone. -/
theorem await_agent_again_takes_at_episode0 (s : State) (e : Event) (he : e.kind = EventAwaitAgent)
    (hmb : ∀ t ∈ s.tasks, ((stepAt t t.«at»).1.phase == Merging && t.pullState == PullRequestMerged &&
      t.pullMergedIntoIssueBase) = false)
    (h0 : ∃ f ∈ (step s e).2, f.kind = EffectAwaitAgent ∧ f.id = 0) :
    ∃ f ∈ (step (step s e).1 e).2,
      f.kind = EffectAwaitAgent ∨ f.kind = EffectOweTask ∨ f.kind = EffectTakeMerge := by
  rw [step_awaitAgent_eq (s := s) he] at h0 ⊢
  rcases awaitAgent_cases s e.«at» e.agentStart with h | ⟨ti, stp, hT, hF, hO, h⟩ | ⟨ti, stp, since, hT, hb, h⟩
  · rw [h] at h0
    obtain ⟨f, hf, -⟩ := h0
    simp at hf
  · exfalso
    rw [h] at h0
    obtain ⟨f, hfm, hfk, -⟩ := h0
    exact owes_no_await s e.«at» e.agentStart ti stp f hfm hfk
  · rw [h] at h0 ⊢
    dsimp only at h0 ⊢
    rw [step_awaitAgent_eq he]
    obtain ⟨f, hfm, hfk, hfi⟩ := h0
    obtain ⟨w, -, -, -, -, -, hf, -, hone, -, hT2⟩ := held_holds s e.«at» e.agentStart ti stp since hT
    have hw0 : w.episode = 0 := (hf f hfm hfk).symm.trans hfi
    have hno : ∀ x ∈ (held s e.«at» e.agentStart ti stp since).s.agentWaiters,
        x.generation = (held s e.«at» e.agentStart ti stp since).s.generation → x.task = e.agentStart.task →
        x.place = e.agentStart.place → x.episode ≠ 0 →
        invalidAgentWait (held s e.«at» e.agentStart ti stp since).s x ≠ "" :=
      fun x hx _ hxt _ hne => by rw [hone x hx hxt, hw0] at hne; exact absurd rfl hne
    have hoo : ¬ Owing (held s e.«at» e.agentStart ti stp since).s e.agentStart ti stp := by
      unfold Owing
      rw [held_owed]
      intro hany
      obtain ⟨o, ho, hp⟩ := List.any_eq_true.1 hany
      rw [List.mem_filter] at ho
      obtain ⟨-, hkeep⟩ := ho
      simp only [Bool.and_eq_true, beq_iff_eq, Bool.not_eq_true'] at hp hkeep
      have hid1 : (s.tasks.getD ti default).id = e.agentStart.task := by
        have hx := SettleFrame.taskIndex_found
          (show (taskIndex s.tasks e.agentStart.task).2 = true by rw [hT.1])
        rw [hT.1] at hx
        exact hx
      have hid2 : ((held s e.«at» e.agentStart ti stp since).s.tasks.getD ti default).id = e.agentStart.task := by
        have hx := SettleFrame.taskIndex_found
          (show (taskIndex (held s e.«at» e.agentStart ti stp since).s.tasks e.agentStart.task).2 = true by
            rw [hT2.1])
        rw [hT2.1] at hx
        exact hx
      refine absurd hkeep ?_
      rw [hp.1.1.1, hp.1.1.2, hp.1.2, hid2, hid1, hT2.2.2.1, hT.2.2.1]
      simp
    by_cases hbb : Free (held s e.«at» e.agentStart ti stp since).s e.agentStart ti stp
    · rw [awaitAgent_owes _ e.«at» e.agentStart ti stp hT2 hbb hoo hno]
      have hstep : (stepAt ((held s e.«at» e.agentStart ti stp since).s.tasks.getD ti default)
          ((held s e.«at» e.agentStart ti stp since).s.tasks.getD ti default).«at»).1 = stp := by
        rw [hT2.2.2.1, hT2.2.1]
      obtain ⟨g, hgm, hgk⟩ := owes_merging (held s e.«at» e.agentStart ti stp since).s e.«at» e.agentStart ti stp
        (by
          have h := held_merge_facts s e.«at» e.agentStart ti stp since hmb ti
          rw [hstep] at h
          exact h)
      exact ⟨g, hgm, Or.inr hgk⟩
    · obtain ⟨since2, h2⟩ := awaitAgent_takes (held s e.«at» e.agentStart ti stp since).s e.«at» e.agentStart ti stp
        hT2 hbb hno
      obtain ⟨-, -, -, -, -, -, -, ⟨g, hgm, hgk⟩, -⟩ := held_holds (held s e.«at» e.agentStart ti stp since).s e.«at»
        e.agentStart ti stp since2 hT2
      simp only [h2]
      exact ⟨g, hgm, Or.inl hgk⟩

/-- Task `a`'s implementer start handed over at place 2 of `C5Witness.busyAt2`, where another task's claim runs
under its agent, twice: the input meets the id contract, the first `AwaitAgent` holds the start in a wait whose
`await_agent` has id 1, and the second changes nothing. The same start on a free agent (`C5Witness.at_ 2`) is owed
at once instead (`C5.await_agent_free_coverage`), and the second hand-off of that owed start changes nothing
(`StartHandedOff.owed_not_checked_again`). -/
theorem await_agent_twice_coverage :
    0 ≤ C5Witness.busyAt2.lastEffect.toInt ∧
    C5Witness.busyAt2.lastEffect.toInt + C5Witness.busyAt2.owed.length + C5Witness.busyAt2.agentWaiters.length <
      2 ^ 63 - 1 ∧
    (step C5Witness.busyAt2 (NewAwaitAgent 300 C5Witness.implStart)).2.map (·.kind) =
      [EffectAwaitAgent, EffectOpen] ∧
    ((step C5Witness.busyAt2 (NewAwaitAgent 300 C5Witness.implStart)).2.getD 0 default).id = 1 ∧
    step (step C5Witness.busyAt2 (NewAwaitAgent 300 C5Witness.implStart)).1 (NewAwaitAgent 300 C5Witness.implStart) =
      ((step C5Witness.busyAt2 (NewAwaitAgent 300 C5Witness.implStart)).1, []) := by
  decide +kernel

/-- info: 'Workflow.await_agent_again_changes_nothing' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms await_agent_again_changes_nothing
/-- info: 'Workflow.await_agent_again_takes_at_episode0' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms await_agent_again_takes_at_episode0
/-- info: 'Workflow.await_agent_twice_coverage' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms await_agent_twice_coverage

end Workflow
