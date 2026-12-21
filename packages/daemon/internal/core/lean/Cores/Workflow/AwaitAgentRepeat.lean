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
wait makes (`agentAvailable`'s `enterReady`, `fromAgentWait` true), carrying the group's reports the start carries
(`awaitAgent`, `Step.lean:1616-1618`). -/
def owes (s : State) (at_ : Core.Time) (start : Owe) (ti : Nat) (step : LineStep) : Stepping :=
  enterReady { s, effects := [], «at» := at_, carry := start.groupReports } (s.tasks.getD ti default) step start.claim
    start.movedBack start.report start.reason default true start.failed start.fresh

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

theorem pass_some (s : State) (t : Task) :
    ∀ (l : List AgentWaiter) (b0 : Core.Time),
      (∃ w ∈ l, w.generation = s.generation ∧ w.task = t.id ∧ w.place = t.«at» ∧ w.episode ≠ 0 ∧
        invalidAgentWait s w = "") →
      (forIn l ((none : Option (State × List Effect)), b0) (pass s t)).1 = some (s, [])
  | [], _, ⟨_, hw, _⟩ => absurd hw List.not_mem_nil
  | w :: l, b0, ⟨x, hx, hg, ht, hp, he, hv⟩ => by
    rw [List.forIn_cons]
    have hl := pass_some s t l
    unfold pass
    by_cases h1 : (w.generation != s.generation || w.task != t.id || w.place != t.«at») = true
    · simp only [h1, ↓reduceIte]
      rcases List.mem_cons.1 hx with rfl | hx'
      · simp [hg, ht, hp] at h1
      · exact hl _ ⟨x, hx', hg, ht, hp, he, hv⟩
    · simp only [Bool.or_eq_true, bne_iff_ne, ne_eq, not_or, Decidable.not_not] at h1
      obtain ⟨⟨hg', ht'⟩, hp'⟩ := h1
      by_cases h2 : (w.episode != 0 && invalidAgentWait s w == "") = true
      · simp only [hg', ht', hp', bne_self_eq_false, Bool.or_false, Bool.false_eq_true, ↓reduceIte, h2]
        rfl
      · simp only [hg', ht', hp', bne_self_eq_false, Bool.or_false, Bool.false_eq_true, ↓reduceIte, h2]
        rcases List.mem_cons.1 hx with rfl | hx'
        · simp [he, hv] at h2
        · split <;> exact hl _ ⟨x, hx', hg, ht, hp, he, hv⟩

/-- Where the core owes the start already, an `AwaitAgent` whose guard passes and whose agent is free changes
nothing: the owe is the live start. -/
theorem awaitAgent_owing (s : State) (at_ : Core.Time) (start : Owe) (ti : Nat) (step : LineStep)
    (hT : Takes s start ti step) (hg : grouped (s.tasks.getD ti default) = false) (hf : Free s start ti step)
    (hO : Owing s start ti step)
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
  simp only [hg, Bool.false_eq_true, ↓reduceIte, hfree, Bool.not_false, howed]

/-- Where a valid held start of the handed task at its place, of the state's generation, with an episode, stands, an
`AwaitAgent` whose guard passes changes nothing: the core holds that start already. -/
theorem awaitAgent_held_valid (s : State) (at_ : Core.Time) (start : Owe) (ti : Nat) (step : LineStep)
    (hT : Takes s start ti step)
    (hv : ∃ w ∈ s.agentWaiters, w.generation = s.generation ∧ w.task = (s.tasks.getD ti default).id ∧
      w.place = (s.tasks.getD ti default).«at» ∧ w.episode ≠ 0 ∧ invalidAgentWait s w = "") :
    awaitAgent s at_ start = (s, []) := by
  obtain ⟨hti, hst, -, -, -, -, -⟩ := hT
  unfold awaitAgent
  dsimp only [Id.run, pure, bind]
  rw [hti]
  dsimp only
  split
  · rfl
  rw [hst]
  dsimp only
  split
  · rfl
  have hP := pass_some s (s.tasks.getD ti default) s.agentWaiters at_ hv
  generalize hL : (forIn s.agentWaiters ((none : Option (State × List Effect)), at_) _ :
    Id (Option (State × List Effect) × Core.Time)) = L
  have hL' : L = forIn s.agentWaiters ((none : Option (State × List Effect)), at_) (pass s (s.tasks.getD ti default)) :=
    hL.symm
  rw [← hL'] at hP
  rw [hP]

/-- An `AwaitAgent` changes nothing, owes its start at once where the agent is free and the core owes it no start
there, or holds it in a wait where the agent is busy, both at a task in no group of joined steps; or, at a task in a
group, hands the start to each member the group has not started this round (`handGroup`); the last three with the
guard passed. -/
theorem awaitAgent_cases (s : State) (at_ : Core.Time) (start : Owe) :
    awaitAgent s at_ start = (s, []) ∨
      (∃ (ti : Nat) (step : LineStep), Takes s start ti step ∧ grouped (s.tasks.getD ti default) = false ∧
        Free s start ti step ∧ ¬ Owing s start ti step ∧
        awaitAgent s at_ start = ((owes s at_ start ti step).s, (owes s at_ start ti step).effects)) ∨
      (∃ (ti : Nat) (step : LineStep) (since : Core.Time), Takes s start ti step ∧
        grouped (s.tasks.getD ti default) = false ∧ ¬ Free s start ti step ∧
        awaitAgent s at_ start = ((held s at_ start ti step since).s, (held s at_ start ti step since).effects)) ∨
      (∃ (ti : Nat) (step : LineStep), Takes s start ti step ∧ grouped (s.tasks.getD ti default) = true ∧
        awaitAgent s at_ start = (handGroup { s, effects := [], «at» := at_ } ti start).out) := by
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
    by_cases hgr : grouped (s.tasks.getD ti default) = true
    · refine Or.inr (Or.inr (Or.inr ⟨ti, step, hT, hgr, ?_⟩))
      simp only [hgr, ↓reduceIte]
      rfl
    have hgr' : grouped (s.tasks.getD ti default) = false := by simpa using hgr
    simp only [hgr', Bool.false_eq_true, ↓reduceIte]
    by_cases hb : startBusy s (s.tasks.getD ti default) step start.claim = true
    · refine Or.inr (Or.inr (Or.inl ⟨ti, step, L.2, hT, hgr', ?_, ?_⟩))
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
        refine Or.inr (Or.inl ⟨ti, step, hT, hgr', hb, ?_, ?_⟩)
        · unfold Owing; rw [ho]; exact Bool.noConfusion
        · simp only [ho, Bool.false_eq_true, ↓reduceIte]
          rfl
  · left
    rw [h]

/-- Where the guard passes, no valid core-owned wait of that task, place and Generation stands, and the step's
agent is busy, an `AwaitAgent` takes its start along the copy's wait path. -/
theorem awaitAgent_takes (s : State) (at_ : Core.Time) (start : Owe) (ti : Nat) (step : LineStep)
    (hT : Takes s start ti step) (hg : grouped (s.tasks.getD ti default) = false)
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
  simp only [hg, Bool.false_eq_true, ↓reduceIte, hbusy, Bool.not_true]
  exact ⟨L.2, rfl⟩

/-- Where the guard passes, no valid core-owned wait stands, the agent is free and the core owes no start of that
task at that place and role on that claim, an `AwaitAgent` owes the start at once. -/
theorem awaitAgent_owes (s : State) (at_ : Core.Time) (start : Owe) (ti : Nat) (step : LineStep)
    (hT : Takes s start ti step) (hg : grouped (s.tasks.getD ti default) = false) (hf : Free s start ti step)
    (ho : ¬ Owing s start ti step)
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
  simp only [hg, Bool.false_eq_true, ↓reduceIte, hfree, Bool.not_false, howed]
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
    start := { (default : Owe) with
      claim := start.claim, role := step.role, task := t.id, place := t.«at», phase := step.phase,
      movedBack := start.movedBack, report := start.report, reason := start.reason, failed := start.failed,
      fresh := start.fresh,
      groupReports := start.groupReports } }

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

/-- A hand-off at a task in no group of joined steps is one of the three answers of a step of its own: the hand-off
changes nothing, owes the start, or holds it; never a group's (`awaitAgent_cases`' fourth case). -/
theorem awaitAgent_cases_of_ungrouped (s : State) (at_ : Core.Time) (start : Owe)
    (hg : grouped (s.tasks.getD (taskIndex s.tasks start.task).1 default) = false) :
    awaitAgent s at_ start = (s, []) ∨
      (∃ (ti : Nat) (step : LineStep), Takes s start ti step ∧ grouped (s.tasks.getD ti default) = false ∧
        Free s start ti step ∧ ¬ Owing s start ti step ∧
        awaitAgent s at_ start = ((owes s at_ start ti step).s, (owes s at_ start ti step).effects)) ∨
      (∃ (ti : Nat) (step : LineStep) (since : Core.Time), Takes s start ti step ∧
        grouped (s.tasks.getD ti default) = false ∧ ¬ Free s start ti step ∧
        awaitAgent s at_ start = ((held s at_ start ti step since).s, (held s at_ start ti step since).effects)) := by
  rcases awaitAgent_cases s at_ start with h | h | h | ⟨ti, stp, hT, hg', -⟩
  · exact Or.inl h
  · exact Or.inr (Or.inl h)
  · exact Or.inr (Or.inr h)
  · exfalso
    have hg2 : grouped (s.tasks.getD ti default) = false := by rw [hT.1] at hg; exact hg
    rw [hg2] at hg'
    exact Bool.noConfusion hg'

/-- A group's hand-off writes no task: each member it enters stands at a step place of the task's line
(`Rows.handMembers_tasks`). -/
theorem handGroup_tasks (s : State) (at_ : Core.Time) (ti : Nat) (start : Owe)
    (hg : grouped (s.tasks.getD ti default) = true) :
    (handGroup { s, effects := [], «at» := at_ } ti start).s.tasks = s.tasks := by
  unfold handGroup
  dsimp only
  exact Rows.handMembers_tasks ti _ _ _ fun p hp =>
    mem_groupOf_isStepPlace (C5Frames.isStepPlace_of_grouped hg) hp

/-- The busy answer leaves the handed task, at its index, waiting for its agent. -/
theorem held_task (s : State) (at_ : Core.Time) (start : Owe) (ti : Nat) (step : LineStep) (since : Core.Time)
    (hT : Takes s start ti step) :
    (held s at_ start ti step since).s.tasks.getD ti default = { s.tasks.getD ti default with wait := WaitAgent } := by
  have hlt : ti < s.tasks.length := by
    have h := SettleFrame.taskIndex_bound (show (taskIndex s.tasks start.task).2 = true by rw [hT.1])
    rw [hT.1] at h
    exact h
  have hid : (s.tasks.getD ti default).id = start.task := by
    have h := SettleFrame.taskIndex_found (show (taskIndex s.tasks start.task).2 = true by rw [hT.1])
    rw [hT.1] at h
    exact h
  obtain ⟨ra, hra⟩ := forgetRunningAgent_eq (mootOwed { s, effects := [], «at» := at_ }
    (fun o => o.task == (s.tasks.getD ti default).id && o.place == (s.tasks.getD ti default).«at» &&
      o.role == step.role) Core.EntrySuperseded) (s.tasks.getD ti default).id
  have h1 : (held s at_ start ti step since).s.tasks =
      s.tasks.set ti { s.tasks.getD ti default with wait := WaitAgent } := by
    unfold held
    rw [waitAgent_eq, hra, mootOwed_eq]
    dsimp only
    rw [hid, hT.1]
    rfl
  rw [h1]
  exact SettleFrame.getD_set_self hlt

/-! ## Where a hand-off answers -/

/-- Every answer among `effs`, an `owe_task` or an `await_agent`, is a start of the task `task` at the place
`place`. -/
def AnswersAt (effs : List Effect) (task : String) (place : Int64) : Prop :=
  ∀ f ∈ effs, (f.kind = EffectOweTask ∨ f.kind = EffectAwaitAgent) → f.owe.task = task ∧ f.owe.place = place

/-- An effect of another kind is no answer. -/
theorem not_answer_of {f : Effect} {k : EffectKind} (hf : f.kind = k) (h1 : k ≠ EffectOweTask)
    (h2 : k ≠ EffectAwaitAgent) : ¬ (f.kind = EffectOweTask ∨ f.kind = EffectAwaitAgent) := by
  rintro (h | h)
  · exact h1 (hf.symm.trans h)
  · exact h2 (hf.symm.trans h)

theorem emit_effects (st : Stepping) (e : Effect) :
    (emit st e).2.effects = st.effects ++ [{ e with id := st.s.lastEffect + 1 }] := rfl

/-- The busy answer's one answer is its `await_agent`, a start of the handed task at its place. -/
theorem held_answers (s : State) (at_ : Core.Time) (start : Owe) (ti : Nat) (step : LineStep) (since : Core.Time) :
    AnswersAt (held s at_ start ti step since).effects (s.tasks.getD ti default).id
      (s.tasks.getD ti default).«at» := by
  let m : Owed → Bool := fun o => o.task == (s.tasks.getD ti default).id &&
    o.place == (s.tasks.getD ti default).«at» && o.role == step.role
  obtain ⟨ra, hra⟩ := forgetRunningAgent_eq (mootOwed { s, effects := [], «at» := at_ } m Core.EntrySuperseded)
    (s.tasks.getD ti default).id
  have hH : held s at_ start ti step since = waitAgent { mootOwed { s, effects := [], «at» := at_ } m
      Core.EntrySuperseded with s.runningAgents := ra } (s.tasks.getD ti default) step start since := by
    unfold held
    rw [← hra]
  rw [hH]
  generalize hq : ({ mootOwed { s, effects := [], «at» := at_ } m Core.EntrySuperseded with s.runningAgents := ra } :
    Stepping) = q
  have hqe : ∀ f ∈ q.effects, f.kind = EffectMoot := by
    rw [← hq, mootOwed_eq]
    intro f hf
    exact (mem_emitted_moot (by simpa using hf)).1
  have hW := waitAgent_eq q (s.tasks.getD ti default) step start since
  dsimp only at hW
  intro f hf hk
  rw [hW] at hf
  simp only [List.mem_append, List.mem_cons, List.mem_nil_iff, or_false] at hf
  rcases hf with (hf | hf) | rfl | rfl
  · exact absurd hk (not_answer_of (hqe f hf) (by decide) (by decide))
  · exact absurd hk (not_answer_of (startWithdrawals_moot _ _ _ _ _ _ f hf) (by decide) (by decide))
  · exact ⟨rfl, rfl⟩
  · exact absurd hk (not_answer_of (k := EffectOpen) rfl (by decide) (by decide))

/-- The free answer's answers are starts of the handed task at its place: its one `owe_task`, or none where it takes
a merge already made or finds the merge in the issue's base. -/
theorem owes_answers (s : State) (at_ : Core.Time) (start : Owe) (ti : Nat) (step : LineStep) :
    AnswersAt (owes s at_ start ti step).effects (s.tasks.getD ti default).id (s.tasks.getD ti default).«at» := by
  have hte : ∀ x : Stepping, tellEnded x default = x := by
    intro x
    unfold tellEnded
    have : ((default : Notice).kind != "") = false := by decide
    simp only [this, Bool.false_eq_true, ↓reduceIte]
  have hrem : ∀ (x : Stepping) (u : Task) (st' : LineStep) (c : String),
      (rememberRunningAgent x u st' c).effects = x.effects := by
    intro x u st' c; unfold rememberRunningAgent; split <;> rfl
  unfold owes
  cases hmt : (step.phase == Merging && takesMergeAtMove s (s.tasks.getD ti default))
  · cases hmb : (step.phase == Merging && (s.tasks.getD ti default).pullState == PullRequestMerged &&
        (s.tasks.getD ti default).pullMergedIntoIssueBase)
    · -- the start owed
      rw [enterReady_agent_owe { s, effects := [], «at» := at_, carry := start.groupReports }
        (s.tasks.getD ti default) step start.claim start.movedBack start.report start.reason default start.failed
        hmt hmb, hte]
      intro f hf hk
      split at hf
      · rw [emit_effects, hrem] at hf
        simp only [owedEffects, List.nil_append, List.mem_append, List.mem_cons, List.mem_nil_iff,
          or_false] at hf
        rcases hf with (hf | rfl | rfl) | rfl
        · exact absurd hk (not_answer_of (mem_emitted_moot hf).1 (by decide) (by decide))
        · exact ⟨rfl, rfl⟩
        · exact absurd hk (not_answer_of (k := EffectOpen) rfl (by decide) (by decide))
        · exact absurd hk (not_answer_of (k := EffectTellCloseHolds) rfl (by decide) (by decide))
      · rw [hrem] at hf
        simp only [owedEffects, List.nil_append, List.mem_append, List.mem_cons, List.mem_nil_iff,
          or_false] at hf
        rcases hf with hf | rfl | rfl
        · exact absurd hk (not_answer_of (mem_emitted_moot hf).1 (by decide) (by decide))
        · exact ⟨rfl, rfl⟩
        · exact absurd hk (not_answer_of (k := EffectOpen) rfl (by decide) (by decide))
    · -- the merge already in the issue's base
      rw [enterReady_agent_mergedBase { s, effects := [], «at» := at_, carry := start.groupReports }
        (s.tasks.getD ti default) step start.claim start.movedBack start.report start.reason default start.failed
        hmt hmb, hte]
      intro f hf hk
      simp only [List.nil_append] at hf
      exact absurd hk (not_answer_of (mem_emitted_moot hf).1 (by decide) (by decide))
  · -- the merge already made taken (row 5's rule)
    rw [enterReady_agent_take { s, effects := [], «at» := at_, carry := start.groupReports }
      (s.tasks.getD ti default) step start.claim start.movedBack start.report start.reason default start.failed hmt,
      takeMerge_eq, hte]
    intro f hf hk
    rw [emit_effects] at hf
    simp only [List.nil_append, List.mem_append, List.mem_cons, List.mem_nil_iff, or_false] at hf
    rcases hf with hf | rfl
    · exact absurd hk (not_answer_of (mem_emitted_moot hf).1 (by decide) (by decide))
    · exact absurd hk (not_answer_of (k := EffectTakeMerge) rfl (by decide) (by decide))

/-- The hand-off of a task in no group of joined steps answers only the start it is handed: each `owe_task` and
`await_agent` it emits is a start of that start's task at that start's place. -/
theorem answers_at_of_ungrouped (s : State) (at_ : Core.Time) (start : Owe)
    (hg : grouped (s.tasks.getD (taskIndex s.tasks start.task).1 default) = false) :
    AnswersAt (awaitAgent s at_ start).2 start.task start.place := by
  have hid : ∀ ti, taskIndex s.tasks start.task = (ti, true) → (s.tasks.getD ti default).id = start.task := by
    intro ti hti
    have h := SettleFrame.taskIndex_found (show (taskIndex s.tasks start.task).2 = true by rw [hti])
    rw [hti] at h
    exact h
  rcases awaitAgent_cases_of_ungrouped s at_ start hg with h | ⟨ti, stp, hT, -, -, -, h⟩ |
      ⟨ti, stp, since, hT, -, -, h⟩
  · rw [h]
    intro f hf
    exact absurd hf List.not_mem_nil
  · have hp := owes_answers s at_ start ti stp
    rw [hid ti hT.1, hT.2.2.1] at hp
    rw [h]
    exact hp
  · have hp := held_answers s at_ start ti stp since
    rw [hid ti hT.1, hT.2.2.1] at hp
    rw [h]
    exact hp

end AwaitAgentRepeat

open AwaitAgentRepeat

/-! ## The same `AwaitAgent` again -/

/-- doc.go "AwaitAgent at time t", applied twice: the same `AwaitAgent` again changes nothing. `hId` is the copy's
id contract on the input: LastEffect is at or above 0 and the ids this step gives do not wrap past the largest Int64:
at most one per owed task, one per held start, and, for each member of the handed task's active group (`groupOf`), the
start it holds or owes and that start's open (a task in no group is a group of its own place, its `await_agent`
and its open among them). Under it each `await_agent` the first `AwaitAgent` gives, the Episode of the wait it
opens, has an id above 0, so the wait is core-owned (doc.go lines 301-303) and still valid when the second comes,
and no two of a group's waits share an Episode.

Where the contract comes from, outside this core: a subject's minted id starts at 0 and is only ever written back
from the state the step leaves (`packages/daemon/internal/corerun/apply.go:326-332,389,401-402`), and
`mintedInOrder` (called at `apply.go:389-392`, defined at `apply.go:448-465`) refuses a step whose effect ids do not
rise above the id the subject minted before it, or whose next state's last id falls below one it emitted, because a
reused id would name two effects. `TestAReloadsMintedIsNeverBelowTheHighestCommittedId`
(`packages/daemon/internal/corerun/workflowcore/minted_test.go:10-34`) is its test: it plants a reload whose minted id
is below an open obligation's and fails. So LastEffect at or above 0, and rising, is the runner's rule, not an
assumption of this proof; the Int64 bound is this step's own arithmetic. CHECK's ruling of 2026-12-21: the bound
counts what the hand-off mints, two ids per member of a group, and no other kind of premise.

The last conjunct is the same contract read on the held starts of the handed task: each one's Episode is an id
already given, at or below LastEffect (`Rows.IdsBelowOf`). A group's hand-off holds a busy member's start in the queue
by (Since, task, episode), so a new wait whose episode equals an earlier wait's of the same task, with the same Since,
replaces that wait; where that wait showed a member started, the second hand-off enters that member again
(`GroupIdsBelow.witness`). A task in no group withdraws all its waits before it holds a start (`waitAgent`).

S2 restates it to the hand-off that opens a wait (`hw`), since a hand-off whose agent is free owes the start
instead, and the second hand-off of an owed start is `OwedStartNotCheckedAgain` (`awaitAgent_owing`,
`StartHandedOff.owed_not_checked_again`). -/
def AwaitAgentAgainChangesNothing (stepFn : State → Event → State × List Effect) : Prop :=
  ∀ (s : State) (e : Event), e.kind = EventAwaitAgent →
    0 ≤ s.lastEffect.toInt ∧ s.lastEffect.toInt + s.owed.length + s.agentWaiters.length +
      2 * (groupOf (s.tasks.getD (taskIndex s.tasks e.agentStart.task).1 default)).length < 2 ^ 63 - 1 ∧
      (∀ w ∈ s.agentWaiters, w.task = e.agentStart.task → w.episode ≤ s.lastEffect) →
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
  refine ⟨Rows.enterReady_tasks_eq _ _ _ _ _ _ _ _ _ _ hm start.fresh, enterReady_agentWaiters _ _ _ _ _ _ _ _ _, ?_⟩
  unfold AwaitAgentRepeat.owes
  rw [enterReady_agent_owe { s, effects := [], «at» := at_, carry := start.groupReports } (s.tasks.getD ti default)
    step start.claim
    start.movedBack start.report start.reason default start.failed (by rw [hm']; rfl) (by rw [hm']; rfl)]
  simp only [hm', Bool.false_and, Bool.false_eq_true, ↓reduceIte]
  rw [hte, hre]
  simp [List.any_append]

/-- The entry a free agent's start makes writes no `await_agent`: it owes the start, it does not hold it. -/
theorem owes_no_await (s : State) (at_ : Core.Time) (start : Owe) (ti : Nat) (step : LineStep) :
    ∀ g ∈ (AwaitAgentRepeat.owes s at_ start ti step).effects, g.kind ≠ EffectAwaitAgent := by
  have h := Rows.awaits_enterReady { s, effects := [], «at» := at_, carry := start.groupReports }
    (s.tasks.getD ti default) step start.claim
    start.movedBack start.report start.reason default true start.failed start.fresh
  simp only [Rows.count] at h
  intro g hg hk
  have hz : ((AwaitAgentRepeat.owes s at_ start ti step).effects.countP fun e => e.kind == EffectAwaitAgent) = 0 := by
    unfold AwaitAgentRepeat.owes
    rw [h]
    rfl
  rw [List.countP_eq_zero] at hz
  exact absurd (hz g hg) (by simp [hk])

/-- A busy agent is a step that reserves one: never a merge. -/
theorem not_free_not_merging {s : State} {start : Owe} {ti : Nat} {step : LineStep}
    (hb : ¬ Free s start ti step) : step.phase ≠ Merging := by
  intro hM
  refine hb ?_
  unfold Free startBusy agentBusyUnder
  simp [hM]

/-- The entry a free agent's start makes owes the start: one `owe_task` among its effects. -/
theorem owes_owe_task (s : State) (at_ : Core.Time) (start : Owe) (ti : Nat) (step : LineStep)
    (hm : step.phase ≠ Merging) :
    ∃ g ∈ (AwaitAgentRepeat.owes s at_ start ti step).effects, g.kind = EffectOweTask := by
  have h := Rows.owes_enterReady { s, effects := [], «at» := at_, carry := start.groupReports }
    (s.tasks.getD ti default) step start.claim
    start.movedBack start.report start.reason default true start.failed hm start.fresh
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
  rcases awaitAgent_cases s e.«at» e.agentStart with h | ⟨ti, stp, hT, hg, hF, hO, h⟩ |
      ⟨ti, stp, since, hT, hg, hb, h⟩ | ⟨ti, stp, hT, hg, h⟩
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
    obtain ⟨hL0, hLb, -⟩ := hId
    obtain ⟨w, hw, hg, ht, hp, hst, hf, ⟨f, hfm, hfk⟩, -, ⟨n, hn, hep⟩, -⟩ := held_holds s e.«at» e.agentStart ti stp since hT
    refine (step_awaitAgent_eq he).symm.trans (await_agent_held_changes_nothing _ e he ⟨w, hw, ?_, hg, ht, hp, hst⟩)
    rw [hep]
    exact id_ne_zero _ _ hL0 (by omega)
  · -- A group's hand-off (`handGroup`): its proof reads `HandGroupFacts` (`handMembers_started`,
    -- `handMembers_started_id`), which is being written.
    fail "a group's hand-off: waits for Cores/Workflow/HandGroupFacts.lean"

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

/-- The rule's other case: where the first `AwaitAgent` gave the `await_agent` of the start it was handed id 0, the
wait it left has no episode, so it is not the core's own and does not stop the next hand-off: the same `AwaitAgent`
again judges the start again, holding it in another wait where its agent is busy, or owing it where the agent is free
(S2's rule; the first hand-off held it, and the wait it left reserves the agent for its own task alone).

The `await_agent` read is the one at the start's own task and place. A task in no group gives only that one
(`AwaitAgentRepeat.answers_at_of_ungrouped`). The hand-off of a task in a group holds each busy member's start in a
wait of its own; where a later member's `await_agent` has id 0 and the head's has another, the head's wait is the core's
own and stops the next hand-off (`GroupEpisode0.witness`). CHECK accepted this restatement on 2026-12-21. -/
theorem await_agent_again_takes_at_episode0 (s : State) (e : Event) (he : e.kind = EventAwaitAgent)
    (h0 : ∃ f ∈ (step s e).2, f.kind = EffectAwaitAgent ∧ f.id = 0 ∧ f.owe.task = e.agentStart.task ∧
      f.owe.place = e.agentStart.place) :
    ∃ f ∈ (step (step s e).1 e).2, f.kind = EffectAwaitAgent ∨ f.kind = EffectOweTask := by
  rw [step_awaitAgent_eq (s := s) he] at h0 ⊢
  rcases awaitAgent_cases s e.«at» e.agentStart with h | ⟨ti, stp, hT, hg, hF, hO, h⟩ |
      ⟨ti, stp, since, hT, hg, hb, h⟩ | ⟨ti, stp, hT, hg, h⟩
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
    obtain ⟨f, hfm, hfk, hfi, -⟩ := h0
    have hg2 : grouped ((held s e.«at» e.agentStart ti stp since).s.tasks.getD ti default) = false := by
      have hc : grouped ({ s.tasks.getD ti default with wait := WaitAgent } : Task) =
          grouped (s.tasks.getD ti default) := grouped_congr rfl rfl
      rw [held_task s e.«at» e.agentStart ti stp since hT, hc]
      exact hg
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
    · rw [awaitAgent_owes _ e.«at» e.agentStart ti stp hT2 hg2 hbb hoo hno]
      obtain ⟨g, hgm, hgk⟩ := owes_owe_task (held s e.«at» e.agentStart ti stp since).s e.«at» e.agentStart ti stp
        (not_free_not_merging hb)
      exact ⟨g, hgm, Or.inr hgk⟩
    · obtain ⟨since2, h2⟩ := awaitAgent_takes (held s e.«at» e.agentStart ti stp since).s e.«at» e.agentStart ti stp
        hT2 hg2 hbb hno
      obtain ⟨-, -, -, -, -, -, -, ⟨g, hgm, hgk⟩, -⟩ := held_holds (held s e.«at» e.agentStart ti stp since).s e.«at»
        e.agentStart ti stp since2 hT2
      simp only [h2]
      exact ⟨g, hgm, Or.inl hgk⟩
  · -- A group's hand-off (`handGroup`): its proof reads `HandGroupFacts` (`handMembers_only`, `enterMember_at`),
    -- which is being written.
    fail "a group's hand-off: waits for Cores/Workflow/HandGroupFacts.lean"

/-- Task `a`'s implementer start handed over at place 2 of `C5Witness.busyAt2`, where another task's claim runs
under its agent, twice: the input meets the id contract, the first `AwaitAgent` holds the start in a wait whose
`await_agent` has id 1, and the second changes nothing. The same start on a free agent (`C5Witness.at_ 2`) is owed
at once instead (`C5.await_agent_free_coverage`), and the second hand-off of that owed start changes nothing
(`StartHandedOff.owed_not_checked_again`). -/
theorem await_agent_twice_coverage :
    0 ≤ C5Witness.busyAt2.lastEffect.toInt ∧
    C5Witness.busyAt2.lastEffect.toInt + C5Witness.busyAt2.owed.length + C5Witness.busyAt2.agentWaiters.length +
      2 * (groupOf (C5Witness.busyAt2.tasks.getD 0 default)).length < 2 ^ 63 - 1 ∧
    (step C5Witness.busyAt2 (NewAwaitAgent 300 C5Witness.implStart)).2.map (·.kind) =
      [EffectAwaitAgent, EffectOpen] ∧
    ((step C5Witness.busyAt2 (NewAwaitAgent 300 C5Witness.implStart)).2.getD 0 default).id = 1 ∧
    step (step C5Witness.busyAt2 (NewAwaitAgent 300 C5Witness.implStart)).1 (NewAwaitAgent 300 C5Witness.implStart) =
      ((step C5Witness.busyAt2 (NewAwaitAgent 300 C5Witness.implStart)).1, []) := by
  decide +kernel

/-! ## A group's `await_agent` of id 0 that is not the head's

Task `a` stands at its tester (place 2), joined to a checker (place 3), both under the planned agent `x`; task `b`
runs its implementer under `x`. With the last id at -3, a's hand-off holds both members' starts, the head's
`await_agent` of id -2 and the checker's of id 0. The second hand-off finds the head's wait, the core's own and valid
while the member stands (`invalidAgentWait`, `memberStanding`), and changes nothing: an `await_agent` of id 0 that is
not at the start's place does not reopen the start (`witness`). The control: `a` in no group, from the last id -1,
gives its one `await_agent` id 0 at its place, and the second hand-off holds the start again (`control`). -/

namespace GroupEpisode0

def planner : LineStep := { (default : LineStep) with phase := Planning, role := Planner, claim := "p" }

def tester : LineStep := { (default : LineStep) with phase := Testing, role := Tester, claim := "t", agent := "x" }

/-- The checker, joined to the tester before it, under `x`. -/
def checker : LineStep :=
  { (default : LineStep) with phase := StepPhase, role := "checker", claim := "c", agent := "x", together := true }

def implementer : LineStep :=
  { (default : LineStep) with phase := Implementing, role := Implementer, claim := "i", agent := "x", implements := true }

/-- `a` at its tester on `line`, `b` running its implementer under `x`, the last id `last`. -/
def state (line : List LineStep) (last : Int64) : State :=
  { (default : State) with
    issue := "L-7", generation := 3, runningAgentsKnown := true, lastEffect := last,
    tasks := [{ (default : Task) with id := "a", line, «at» := 2, state := TaskRunning },
              { (default : Task) with id := "b", line := [planner, implementer], «at» := 2, state := TaskRunning }],
    runningAgents := [{ task := "b", place := 2, agent := "x", claimAgent := "i" }] }

/-- `a` in a group of the tester and the checker, from the last id -3. -/
def grouped3 : State := state [planner, tester, checker] (-3)

/-- `a` in no group, from the last id -1. -/
def alone1 : State := state [planner, tester] (-1)

/-- `a`'s tester start handed over. -/
def hand : Event :=
  NewAwaitAgent 300 { (default : Owe) with claim := "t", role := Tester, task := "a", place := 2, phase := Testing }

/-- In the group, an `await_agent` of id 0 is the checker's: the head's has id -2. The old premise holds, the new one
fails, and the second hand-off changes nothing. -/
theorem witness :
    (∃ f ∈ (step grouped3 hand).2, f.kind = EffectAwaitAgent ∧ f.id = 0) ∧
    (∃ f ∈ (step grouped3 hand).2, f.kind = EffectAwaitAgent ∧ f.owe.place = 2 ∧ f.id ≠ 0) ∧
    ¬ (∃ f ∈ (step grouped3 hand).2, f.kind = EffectAwaitAgent ∧ f.id = 0 ∧ f.owe.task = hand.agentStart.task ∧
      f.owe.place = hand.agentStart.place) ∧
    (step (step grouped3 hand).1 hand).2 = [] := by
  decide +kernel

/-- The control: in no group the old and the new premise both hold, and the second hand-off holds the start again. -/
theorem control :
    (∃ f ∈ (step alone1 hand).2, f.kind = EffectAwaitAgent ∧ f.id = 0) ∧
    (∃ f ∈ (step alone1 hand).2, f.kind = EffectAwaitAgent ∧ f.id = 0 ∧ f.owe.task = hand.agentStart.task ∧
      f.owe.place = hand.agentStart.place) ∧
    (∃ f ∈ (step (step alone1 hand).1 hand).2, f.kind = EffectAwaitAgent ∨ f.kind = EffectOweTask) := by
  decide +kernel

end GroupEpisode0

/-! ## A held start of the handed task above LastEffect

Task `a` stands at its tester (place 2), joined to two members: a checker at 3 under `k` and a verifier at 4 under `y`;
task `b` runs its implementer under `y`. The checker holds a wait from the event's time whose Episode, 8, is above
LastEffect, 5. The hand-off owes the tester (ids 6 and 7), skips the checker (started: its wait has an episode), and
holds the verifier's start, busy behind `b`, with the `await_agent` of id 8: the queue's `put` meets the checker's wait
of the same Since, task and episode and replaces it. Every conjunct of `AwaitAgentAgainChangesNothing`'s id contract
holds but the last, and the second hand-off finds the checker not started and enters it again (`witness`). The
control: the checker's wait of Episode 3, at or below LastEffect; the second hand-off changes nothing (`control`). -/

namespace GroupIdsBelow

def planner : LineStep := { (default : LineStep) with phase := Planning, role := Planner, claim := "p" }

def tester : LineStep := { (default : LineStep) with phase := Testing, role := Tester, claim := "t", agent := "z" }

def checker : LineStep :=
  { (default : LineStep) with phase := StepPhase, role := "checker", claim := "c", agent := "k", together := true }

def verifier : LineStep :=
  { (default : LineStep) with phase := StepPhase, role := "verifier", claim := "v", agent := "y", together := true }

def implementer : LineStep :=
  { (default : LineStep) with phase := Implementing, role := Implementer, claim := "i", agent := "y", implements := true }

/-- The checker's wait, from the event's time 300, of Episode `ep`. -/
def checkerWait (ep : Int64) : AgentWaiter :=
  { (default : AgentWaiter) with
    generation := 3, task := "a", place := 3, role := "checker", claim := "c", agent := "k", claimAgent := "c",
    since := 300, episode := ep,
    start := { (default : Owe) with claim := "c", role := "checker", task := "a", place := 3, phase := StepPhase } }

/-- `a` at its tester, its checker waiting with Episode `ep`; `b` running its implementer under `y`; LastEffect 5. -/
def state (ep : Int64) : State :=
  { (default : State) with
    issue := "L-7", generation := 3, runningAgentsKnown := true, lastEffect := 5,
    tasks := [{ (default : Task) with id := "a", line := [planner, tester, checker, verifier], «at» := 2,
                state := TaskRunning },
              { (default : Task) with id := "b", line := [planner, implementer], «at» := 2, state := TaskRunning }],
    agentWaiters := [checkerWait ep],
    runningAgents := [{ task := "b", place := 2, agent := "y", claimAgent := "i" }] }

/-- `a`'s tester start handed over. -/
def hand : Event :=
  NewAwaitAgent 300 { (default : Owe) with claim := "t", role := Tester, task := "a", place := 2, phase := Testing }

/-- The checker's Episode 8 above LastEffect 5: the rest of the id contract holds, the hand-off holds a start, and
the second hand-off writes effects. -/
theorem witness :
    0 ≤ (state 8).lastEffect.toInt ∧
    (state 8).lastEffect.toInt + (state 8).owed.length + (state 8).agentWaiters.length +
      2 * (groupOf ((state 8).tasks.getD (taskIndex (state 8).tasks hand.agentStart.task).1 default)).length <
        2 ^ 63 - 1 ∧
    ¬ (∀ w ∈ (state 8).agentWaiters, w.task = hand.agentStart.task → w.episode ≤ (state 8).lastEffect) ∧
    (∃ f ∈ (step (state 8) hand).2, f.kind = EffectAwaitAgent) ∧
    (step (step (state 8) hand).1 hand).2 ≠ [] := by
  decide +kernel

/-- The control: the checker's Episode 3, the whole id contract holds, and the second hand-off changes nothing. -/
theorem control :
    0 ≤ (state 3).lastEffect.toInt ∧
    (state 3).lastEffect.toInt + (state 3).owed.length + (state 3).agentWaiters.length +
      2 * (groupOf ((state 3).tasks.getD (taskIndex (state 3).tasks hand.agentStart.task).1 default)).length <
        2 ^ 63 - 1 ∧
    (∀ w ∈ (state 3).agentWaiters, w.task = hand.agentStart.task → w.episode ≤ (state 3).lastEffect) ∧
    (∃ f ∈ (step (state 3) hand).2, f.kind = EffectAwaitAgent) ∧
    step (step (state 3) hand).1 hand = ((step (state 3) hand).1, []) := by
  decide +kernel

end GroupIdsBelow

/-- info: 'Workflow.await_agent_again_changes_nothing' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms await_agent_again_changes_nothing
/-- info: 'Workflow.await_agent_again_takes_at_episode0' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms await_agent_again_takes_at_episode0
/-- info: 'Workflow.await_agent_twice_coverage' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms await_agent_twice_coverage
/-- info: 'Workflow.GroupEpisode0.witness' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms GroupEpisode0.witness
/-- info: 'Workflow.GroupIdsBelow.witness' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms GroupIdsBelow.witness
/-- info: 'Workflow.GroupIdsBelow.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms GroupIdsBelow.control
/-- info: 'Workflow.GroupEpisode0.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms GroupEpisode0.control
/-- info: 'Workflow.AwaitAgentRepeat.answers_at_of_ungrouped' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms AwaitAgentRepeat.answers_at_of_ungrouped
/-- info: 'Workflow.AwaitAgentRepeat.awaitAgent_cases_of_ungrouped' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms AwaitAgentRepeat.awaitAgent_cases_of_ungrouped
/-- info: 'Workflow.AwaitAgentRepeat.handGroup_tasks' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms AwaitAgentRepeat.handGroup_tasks

end Workflow
