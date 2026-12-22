import Cores.Workflow.Proofs
import Cores.Workflow.HandGroupFacts
import Cores.Workflow.C5Queue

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
place, whose step `step` is of `start`'s Role and Phase on its Claim. The task is not waiting for its join. -/
def Takes (s : State) (start : Owe) (ti : Nat) (step : LineStep) : Prop :=
  taskIndex s.tasks start.task = (ti, true) ∧ stepAt (s.tasks.getD ti default) start.place = (step, true) ∧
  (s.tasks.getD ti default).«at» = start.place ∧ (s.tasks.getD ti default).state = TaskRunning ∧
  step.role = start.role ∧ step.phase = start.phase ∧ claimOf s (s.tasks.getD ti default) start.place = start.claim ∧
  (s.tasks.getD ti default).wait ≠ WaitJoin

/-- A task waiting for its join cannot take a hand-off, whether it stands in a group or at a step of its own.
`EngineWrite.joinAnswer` first clears the wait and records the joined inputs, then gives the start that this event
can take (`workflow/task_copy.go`: `TaskJoined` checks the current attempt at :86, clears the wait at :123 and calls
`startWaited` at :136; `workflow/effects_starts.go:152–153` hands off to `workflowcore/events.go:203`). -/
theorem awaitAgent_refuses_join_wait (s : State) (at_ : Core.Time) (start : Owe) (ti : Nat)
    (hti : taskIndex s.tasks start.task = (ti, true)) (hw : (s.tasks.getD ti default).wait = WaitJoin) :
    awaitAgent s at_ start = (s, []) := by
  unfold awaitAgent
  dsimp only [Id.run, pure, bind]
  rw [hti]
  dsimp only
  cases hs : stepAt (s.tasks.getD ti default) start.place with
  | mk line ok =>
    simp only [hs, hw, beq_self_eq_true, Bool.or_true, Bool.not_true, Bool.false_eq_true, ↓reduceIte]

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
  obtain ⟨hti, hst, hat, hrun, hrole, hph, hcl, hjoin⟩ := hT
  have hj : ((s.tasks.getD ti default).wait == WaitJoin) = false :=
    Bool.eq_false_iff.2 fun h => hjoin (beq_iff_eq.1 h)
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
    simp only [hat, hrun, hrole, hph, hcl, hj, bne_self_eq_false, Bool.not_true, Bool.or_false, Bool.false_eq_true] at hg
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

/-- The grouped hand-off is reached only after the guard and the held-start check. -/
theorem awaitAgent_group (s : State) (at_ : Core.Time) (start : Owe) (ti : Nat) (step : LineStep)
    (hT : Takes s start ti step) (hg : grouped (s.tasks.getD ti default) = true)
    (hn : ∀ w ∈ s.agentWaiters, w.generation = s.generation → w.task = (s.tasks.getD ti default).id →
      w.place = (s.tasks.getD ti default).«at» → w.episode ≠ 0 → invalidAgentWait s w ≠ "") :
    awaitAgent s at_ start = (handGroup { s, effects := [], «at» := at_ } ti start).out := by
  obtain ⟨hti, hst, hat, hrun, hrole, hph, hcl, hjoin⟩ := hT
  have hj : ((s.tasks.getD ti default).wait == WaitJoin) = false :=
    Bool.eq_false_iff.2 fun h => hjoin (beq_iff_eq.1 h)
  unfold awaitAgent
  dsimp only [Id.run, pure, bind]
  rw [hti]
  dsimp only
  split
  · rename_i h; simp at h
  rw [hst]
  dsimp only
  split
  · rename_i h
    simp only [hat, hrun, hrole, hph, hcl, hj, bne_self_eq_false, Bool.not_true, Bool.or_false, Bool.false_eq_true] at h
  have hp := pass_none s (s.tasks.getD ti default) s.agentWaiters at_ hn
  generalize hL : (forIn s.agentWaiters ((none : Option (State × List Effect)), at_) _ :
    Id (Option (State × List Effect) × Core.Time)) = L
  have hL' : L = forIn s.agentWaiters ((none : Option (State × List Effect)), at_) (pass s (s.tasks.getD ti default)) :=
    hL.symm
  rw [← hL'] at hp
  rw [hp] <;> simp only [hg, ↓reduceIte]

private theorem Takes.frame {s S : State} {start : Owe} {ti : Nat} {stp : LineStep}
    (h : Takes s start ti stp) (ht : S.tasks = s.tasks) (ha : S.ownArchitect = s.ownArchitect) :
    Takes S start ti stp := by
  unfold Takes at h ⊢
  simpa only [ht, claimOf, ha] using h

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
  simp only [Bool.or_eq_true, bne_iff_ne, beq_iff_eq, ne_eq, Bool.not_eq_true', not_or, Decidable.not_not] at hg
  obtain ⟨⟨⟨⟨⟨⟨hok2, hat⟩, hrun⟩, hrole⟩, hph⟩, hcl⟩, hjoin⟩ := hg
  have hok2' : ok2 = true := by simpa using hok2
  subst hok2'
  have hT : Takes s start ti step := ⟨hti, hst, hat, hrun, hrole, hph, hcl, hjoin⟩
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
  obtain ⟨hti, hst, hat, hrun, hrole, hph, hcl, hjoin⟩ := hT
  have hj : ((s.tasks.getD ti default).wait == WaitJoin) = false :=
    Bool.eq_false_iff.2 fun h => hjoin (beq_iff_eq.1 h)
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
    simp only [hat, hrun, hrole, hph, hcl, hj, bne_self_eq_false, Bool.not_true, Bool.or_false, Bool.false_eq_true] at hg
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
  obtain ⟨hti, hst, hat, hrun, hrole, hph, hcl, hjoin⟩ := hT
  have hj : ((s.tasks.getD ti default).wait == WaitJoin) = false :=
    Bool.eq_false_iff.2 fun h => hjoin (beq_iff_eq.1 h)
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
    simp only [hat, hrun, hrole, hph, hcl, hj, bne_self_eq_false, Bool.not_true, Bool.or_false, Bool.false_eq_true] at hg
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
    childrenHeld := false,
    start := { (default : Owe) with
      claim := start.claim, role := step.role, task := t.id, place := t.«at», phase := step.phase,
      movedBack := start.movedBack, report := start.report, reason := start.reason, failed := start.failed,
      groupReports := start.groupReports, fresh := start.fresh } }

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
  obtain ⟨hti, hst, hat, hrun, hrole, hph, hcl, -⟩ := hT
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
    ?_, ?_, ⟨hti2, ?_, by rw [hget]; exact hat, by rw [hget]; exact hrun, hrole, hph,
      by rw [hget]; exact hcl2, by rw [hget]; exact (by decide : WaitAgent ≠ WaitJoin)⟩⟩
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
    mem_groupOf_isStepPlace (isStepPlace_of_grouped hg) hp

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

/-! ## Runs in the loader's order -/

private def runKeyCmp : Run → Run → Ordering :=
  compareLex (compareOn (·.task)) (compareLex (compareOn (·.place))
    (compareLex (compareOn (·.role)) (compareOn (·.entry))))

private instance : Std.TransCmp runKeyCmp :=
  inferInstanceAs (Std.TransCmp (compareLex (compareOn fun r : Run => r.task)
    (compareLex (compareOn fun r : Run => r.place) (compareLex (compareOn fun r : Run => r.role)
      (compareOn fun r : Run => r.entry)))))

/-- Runs are ordered by task, place, role and entry, the loader's order (`workflowcore/load.go`, `Core.runs`). -/
def RunsOrdered (runs : List Run) : Prop := runs.Pairwise (fun a b => (runKeyCmp a b).isLE)

instance (runs : List Run) : Decidable (RunsOrdered runs) := by unfold RunsOrdered; infer_instance

private def insertRun (v : Run) : List Run → List Run
  | [] => [v]
  | r :: rs => match runKeyCmp r v with
    | .lt => r :: insertRun v rs
    | .eq => v :: rs
    | .gt => v :: r :: rs

private theorem insertRun_at (v : Run) :
    ∀ (i : Nat) (l : List Run), i ≤ l.length →
      (∀ j, j < i → runKeyCmp (l.getD j default) v = .lt) →
      (i < l.length → runKeyCmp (l.getD i default) v ≠ .lt) →
      insertRun v l =
        if (decide (i < l.length) && runKeyCmp (l.getD i default) v == .eq) = true
        then l.set i v else l.take i ++ v :: l.drop i
  | 0, [], _, _, _ => rfl
  | 0, r :: rs, _, _, hn => by
    cases h : runKeyCmp r v
    · exact (hn (by simp) h).elim
    · simp [insertRun, h]
    · simp [insertRun, h]
  | i + 1, [], hi, _, _ => by simp at hi
  | i + 1, r :: rs, hi, hlo, hhi => by
    have h : runKeyCmp r v = .lt := hlo 0 (by omega)
    simp only [List.length_cons] at hi hhi
    have ih := insertRun_at v i rs (by omega)
      (fun j hj => hlo (j + 1) (by omega))
      (fun hi => hhi (by omega))
    simpa only [insertRun, h, List.length_cons, Nat.succ_lt_succ_iff, List.getD_cons_succ,
      List.take_succ_cons, List.drop_succ_cons, List.set_cons_succ, List.cons_append, apply_ite (List.cons r)]
      using congrArg (List.cons r) ih

private theorem putRun_insert {l : List Run} (hl : RunsOrdered l) (v : Run) :
    putRun l v = insertRun v l := by
  have hmono : ∀ q r, q ≤ r → r < l.length → runKeyCmp (l.getD r default) v = .lt →
      runKeyCmp (l.getD q default) v = .lt := by
    intro q r hqr hr h
    rcases Nat.lt_or_eq_of_le hqr with hqr | rfl
    · have hq : q < l.length := by omega
      have hbefore := List.pairwise_iff_getElem.1 hl q r hq hr hqr
      rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hq, Option.getD_some]
      rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hr, Option.getD_some] at h
      exact Std.TransCmp.lt_of_isLE_of_lt hbefore h
    · exact h
  obtain ⟨hi, hlo, hhi, hf⟩ := Queue.spec l v runKeyCmp hmono
  change put l v runKeyCmp = _
  unfold put
  generalize binarySearchFunc l v runKeyCmp = result at hi hlo hhi hf ⊢
  obtain ⟨i, found⟩ := result
  dsimp only at hi hlo hhi hf ⊢
  rw [hf]
  exact (insertRun_at v _ l hi hlo (hhi _ (Nat.le_refl _))).symm

private theorem mem_insertRun (v : Run) :
    ∀ l y, y ∈ insertRun v l → y ∈ l ∨ y = v
  | [], y, hy => Or.inr (by simpa [insertRun] using hy)
  | r :: rs, y, hy => by
    unfold insertRun at hy
    split at hy
    · rcases List.mem_cons.1 hy with rfl | hm
      · exact Or.inl List.mem_cons_self
      · exact (mem_insertRun v rs y hm).imp (List.mem_cons_of_mem _) id
    · exact (List.mem_cons.1 hy).elim Or.inr (fun h => Or.inl (List.mem_cons_of_mem _ h))
    · exact (List.mem_cons.1 hy).elim Or.inr Or.inl

/-- A run insertion uses the same comparator as the loader and keeps its order. -/
theorem putRun_ordered {l : List Run} (hl : RunsOrdered l) (v : Run) : RunsOrdered (putRun l v) := by
  rw [putRun_insert hl]
  induction l with
  | nil => simp [RunsOrdered, insertRun]
  | cons r rs ih =>
    obtain ⟨hr, hrs⟩ := List.pairwise_cons.1 hl
    unfold insertRun
    split
    · rename_i h
      apply List.pairwise_cons.2
      refine ⟨fun y hy => ?_, ih hrs⟩
      rcases mem_insertRun v rs y hy with hY | rfl
      · exact hr y hY
      · exact Ordering.isLE_of_eq_lt h
    · rename_i h
      exact List.pairwise_cons.2 ⟨fun y hy => by rw [← Std.TransCmp.congr_left (c := y) h]; exact hr y hy, hrs⟩
    · rename_i h
      have hv : (runKeyCmp v r).isLE := Ordering.isLE_of_eq_lt (Std.OrientedCmp.lt_of_gt h)
      exact List.pairwise_cons.2 ⟨fun y hy => (List.mem_cons.1 hy).elim
        (fun he => he.symm ▸ hv) (fun hm => Std.TransCmp.isLE_trans hv (hr y hm)), hl⟩

private theorem tell_default (q : Stepping) : tellEnded q default = q := by unfold tellEnded; rfl

private def acceptanceRun (s : State) (t : Task) (p : Int64) : Run :=
  { (default : Run) with task := t.id, place := p, role := (stepAt t p).1.role, claim := claimOf s (memberView t p) p }

private def ownerStartNotice (s : State) (t : Task) (p : Int64) (reason : String) : Notice :=
  { (default : Notice) with
    to := s.owner, kind := "owner-step-start", task := t.id, place := p, role := (stepAt t p).1.role,
    phase := (stepAt t p).1.phase, why := reason }

/-- An accepting owner starts by notice, not through an engine obligation. -/
def isOwnerNotice (f : Effect) : Bool := f.kind == EffectNotice && f.notice.kind == "owner-step-start"

private def MemberNotices (t : Task) (ps : List Int64) (effects : List Effect) : Prop :=
  ∀ f ∈ effects, isOwnerNotice f = true →
    ∃ p ∈ ps, (stepAt t p).1.phase = Accepting ∧ f.notice.task = t.id ∧ f.notice.place = p

private theorem MemberNotices.consPlace {t : Task} {p : Int64} {ps : List Int64} {xs : List Effect}
    (h : MemberNotices t ps xs) : MemberNotices t (p :: ps) xs := by
  intro f hf hn
  obtain ⟨r, hr, ha, ht, hp⟩ := h f hf hn
  exact ⟨r, List.mem_cons_of_mem _ hr, ha, ht, hp⟩

private theorem accepting_from_agent (q : Stepping) (t : Task) (p : Int64) (start : Owe)
    (ha : (stepAt t p).1.phase = Accepting) :
    enterMember q t p start.movedBack start.report start.reason default true start.failed start.fresh =
      if acceptanceRun q.s t p ∈ q.s.runs then q
      else (emit { q with s.runs := putRun q.s.runs (acceptanceRun q.s t p) }
        { (default : Effect) with kind := EffectNotice, notice := ownerStartNotice q.s t p start.reason }).2 := by
  rw [Rows.EnterExact.enterMember_cases, if_pos (beq_iff_eq.2 ha)]
  dsimp only
  by_cases hr : acceptanceRun q.s t p ∈ q.s.runs
  · rw [if_pos hr]
    have hd := decide_eq_true hr
    unfold acceptanceRun at hd
    simp only [Bool.true_and, hd, ↓reduceIte, tell_default]
  · rw [if_neg hr]
    have hd := decide_eq_false hr
    unfold acceptanceRun at hd
    simp only [Bool.true_and, hd, Bool.false_eq_true, ↓reduceIte, tell_default, acceptanceRun, ownerStartNotice]

private theorem enterMember_architect (q : Stepping) (t : Task) (p : Int64) (start : Owe)
    (hp : isStepPlace t p = true) :
    (enterMember q t p start.movedBack start.report start.reason default true start.failed start.fresh).s.ownArchitect =
      q.s.ownArchitect := by
  by_cases ha : (stepAt t p).1.phase = Accepting
  · rw [accepting_from_agent q t p start ha]
    split <;> rfl
  · rw [Rows.EnterExact.enterMember_cases, if_neg (fun h => ha (beq_iff_eq.1 h))]
    split
    · unfold Rows.EnterExact.memberBusyBlock
      dsimp only
      obtain ⟨_, hr⟩ := Rows.EnterExact.rowsIf_eq q (memberView t p) (stepAt t p).1
      simp only [tell_default, waitMember, Id.run_bind, Id.run_pure, Rows.EnterExact.mootAgentMember_spec,
        mootOwed_eq, hr, emit_eq]
    · rw [HandGroup.enterReady_split _ _ _ _ _ _ _ _ _ _ (isStepPlace_eq_true hp).2.2 (fresh := start.fresh)]
      generalize hx : mootOwed (HandGroup.readyHead q (memberView t p) (stepAt t p).1 true)
        (fun o => o.task == (memberView t p).id && o.place == (memberView t p).«at» &&
          o.role == (stepAt t p).1.role) Core.EntrySuperseded = X
      have hX : X.s.ownArchitect = q.s.ownArchitect := by
        rw [← hx]
        simp only [mootOwed_eq, HandGroup.readyHead]
      have hr : ∀ z t ln cl, (rememberRunningAgent z t ln cl).s.ownArchitect = z.s.ownArchitect := by
        intro z t ln cl
        obtain ⟨_, he⟩ := Rows.EnterExact.remember_eq z t ln cl
        rw [he] <;> rfl
      unfold HandGroup.readyRest
      dsimp only
      simp only [tell_default, hr, owe_eq]
      split <;> exact hX

private theorem handMembers_acceptance (ti : Nat) (start : Owe) :
    ∀ (ps : List Int64) (q : Stepping), ps.Nodup → (∀ p ∈ ps, isStepPlace (q.s.tasks.getD ti default) p = true) →
      ∀ p ∈ ps, memberStarted q.s (q.s.tasks.getD ti default) p = false →
        (stepAt (q.s.tasks.getD ti default) p).1.phase = Accepting →
        acceptanceRun q.s (q.s.tasks.getD ti default) p ∈ (handMembers ti start ps q).s.runs
  | [], _, _, _, _, hp, _, _ => absurd hp List.not_mem_nil
  | p :: ps, q, hd, hs, r, hr, hstart, haccept => by
    let t := q.s.tasks.getD ti default
    have hsp := hs p List.mem_cons_self
    have hsTail : ∀ u ∈ ps, isStepPlace t u = true := fun u hu => hs u (List.mem_cons_of_mem _ hu)
    have ⟨hpTail, hdTail⟩ := List.nodup_cons.1 hd
    simp only [handMembers]
    by_cases hstarted : memberStarted q.s t p = true
    · rw [if_pos hstarted]
      have hne : r ≠ p := fun h => Bool.noConfusion (hstarted.symm.trans (h ▸ hstart))
      exact handMembers_acceptance ti start ps q hdTail hsTail r ((List.mem_cons.1 hr).resolve_left hne) hstart haccept
    · rw [if_neg hstarted]
      let X := enterMember q t p start.movedBack start.report start.reason default true start.failed start.fresh
      have hframe : HandGroup.Adds q X t.id (· = p) :=
        HandGroup.enterMember_adds _ _ _ _ _ _ _ _ _ hsp (fresh := start.fresh)
      have ht : X.s.tasks.getD ti default = t := by rw [hframe.1]
      have haX := enterMember_architect q t p start hsp
      have hsTail' : ∀ u ∈ ps, isStepPlace (X.s.tasks.getD ti default) u = true := by rw [ht]; exact hsTail
      by_cases he : r = p
      · subst r
        have hrun : acceptanceRun q.s t p ∈ X.s.runs := by
          unfold X
          rw [accepting_from_agent q t p start haccept]
          by_cases hm : acceptanceRun q.s t p ∈ q.s.runs
          · rw [if_pos hm]; exact hm
          · rw [if_neg hm, emit_eq]
            show acceptanceRun q.s t p ∈ putRun q.s.runs (acceptanceRun q.s t p)
            unfold putRun
            exact (Rows.EnterExact.mem_put _ _ _).1
        exact (HandGroup.handMembers_adds ti start ps X hsTail').2.2.2.2.2 _ hrun (fun h => hpTail h.2)
      · have h := handMembers_acceptance ti start ps X hdTail hsTail' r
          ((List.mem_cons.1 hr).resolve_left he) (by rw [ht]; exact hframe.memberStarted rfl he hstart)
          (by rw [ht]; exact haccept)
        have hr' : acceptanceRun X.s (X.s.tasks.getD ti default) r = acceptanceRun q.s t r := by
          unfold acceptanceRun claimOf
          rw [ht, haX]
        rw [hr'] at h
        exact h

private theorem replay_members (ti : Nat) (start : Owe) :
    ∀ (ps : List Int64) (q : Stepping),
      (∀ p ∈ ps, memberStarted q.s (q.s.tasks.getD ti default) p = true ∨
        (stepAt (q.s.tasks.getD ti default) p).1.phase = Accepting ∧
          acceptanceRun q.s (q.s.tasks.getD ti default) p ∈ q.s.runs) →
      handMembers ti start ps q = q
  | [], _, _ => rfl
  | p :: ps, q, h => by
    simp only [handMembers]
    by_cases hstarted : memberStarted q.s (q.s.tasks.getD ti default) p = true
    · rw [if_pos hstarted]
      exact replay_members ti start ps q fun r hr => h r (List.mem_cons_of_mem _ hr)
    · rw [if_neg hstarted]
      obtain ⟨ha, hf⟩ := (h p List.mem_cons_self).resolve_left hstarted
      rw [accepting_from_agent q _ p start ha, if_pos hf]
      exact replay_members ti start ps q fun r hr => h r (List.mem_cons_of_mem _ hr)

/-! ## The effects of entering one pending member -/

private theorem memberStarted_false {s : State} {t : Task} {p : Int64}
    (h : memberStarted s t p = false) :
    (tookReport t p = false) ∧
      (∀ o ∈ s.owed, ¬ (o.task = t.id ∧ o.place = p)) ∧
      (∀ w ∈ s.agentWaiters, w.task = t.id → w.place = p → w.episode = 0) ∧
      (s.openRuns.any fun u => u.task == t.id && u.place == p && u.generation == s.generation) = false := by
  unfold memberStarted at h
  split at h
  · contradiction
  · rename_i ho
    split at h
    · contradiction
    · rename_i hw
      have ht : tookReport t p = false := by
        cases hh : tookReport t p <;> simp_all
      refine ⟨ht, ?_, ?_, h⟩
      · rintro o hm ⟨hot, hop⟩
        have hAny : (s.owed.any fun x => x.task == t.id && x.place == p) = true :=
          List.any_eq_true.2 ⟨o, hm, by simp [hot, hop]⟩
        exact ho (by simp [hAny])
      · intro w hm hwt hwp
        by_cases hz : w.episode = 0
        · exact hz
        · exact (hw (List.any_eq_true.2 ⟨w, hm, by simp [hwt, hwp, hz]⟩)).elim

private theorem pending_mootOwed (q : Stepping) (t : Task) (p : Int64) (role : String)
    (h : ∀ o ∈ q.s.owed, ¬ (o.task = t.id ∧ o.place = p)) :
    mootOwed q (fun o => o.task == t.id && o.place == p && o.role == role) Core.EntrySuperseded = q := by
  let m : Owed → Bool := fun o => o.task == t.id && o.place == p && o.role == role
  have hmiss : ∀ o ∈ q.s.owed, m o = false := by
    intro o ho
    cases hm : m o
    · rfl
    · simp only [m, Bool.and_eq_true, beq_iff_eq] at hm
      exact (h o ho hm.1).elim
  have hnil : q.s.owed.filter m = [] := List.filter_eq_nil_iff.2 fun o ho => by simp [hmiss o ho]
  have hkeep : q.s.owed.filter (fun o => !m o) = q.s.owed :=
    List.filter_eq_self.2 fun o ho => by rw [hmiss o ho]; rfl
  change mootOwed q m Core.EntrySuperseded = q
  rw [mootOwed_eq, hnil, hkeep]
  simp only [lastAfter, emitted, List.append_nil]

private theorem waitWithdrawals_empty (issue : String) (gen : Int64) (m : AgentWaiter → Bool)
    (why : Core.Withdrawal) :
    ∀ (ws : List AgentWaiter) (last : Int64), (∀ w ∈ ws, m w = true → w.episode = 0) →
      Rows.EnterExact.waitWithdrawals issue gen m why last ws = []
  | [], _, _ => rfl
  | w :: ws, last, h => by
    by_cases hw : m w = true
    · simp only [Rows.EnterExact.waitWithdrawals, hw, h w List.mem_cons_self hw, bne_self_eq_false, Bool.and_false,
        Bool.false_eq_true, ↓reduceIte]
      exact waitWithdrawals_empty issue gen m why ws last fun w hw => h w (List.mem_cons_of_mem _ hw)
    · have hf : m w = false := Bool.eq_false_iff.2 hw
      simp only [Rows.EnterExact.waitWithdrawals, hf, Bool.false_and, Bool.false_eq_true, ↓reduceIte]
      exact waitWithdrawals_empty issue gen m why ws last fun w hw => h w (List.mem_cons_of_mem _ hw)

/-- One member's answer, followed by its obligation open. The adjacent answer identifies the member even where
effect ids wrap: an Open itself has no task or place fields. -/
def MemberAnswer (t : Task) (p : Int64) (g o : Effect) : Prop :=
  g.owe.task = t.id ∧ g.owe.place = p ∧ g.owe.role = (stepAt t p).1.role ∧
    g.owe.phase = (stepAt t p).1.phase ∧ o.kind = EffectOpen ∧ o.«open».episode = g.id ∧
    ((g.kind = EffectOweTask ∧ o.«open».kind = ObligationStep) ∨
      (g.kind = EffectAwaitAgent ∧ o.«open».kind = "start"))

private def memberBusyFor (s : State) (t : Task) (p : Int64) : Bool :=
  memberBusy s (memberView t p) (stepAt t p).1 (claimOf s (memberView t p) p)

private def memberBusyAt (q : Stepping) (ti : Nat) (start : Owe) (ps : List Int64) (t : Task) (p : Int64) : Bool :=
  memberBusyFor (handMembers ti start (ps.takeWhile (· != p)) q).s t p

/-- An earlier member's start can make the agent busy at this member's turn. -/
def handoffMemberBusy (s : State) (at_ : Core.Time) (ti : Nat) (start : Owe) (p : Int64) : Bool :=
  let t := s.tasks.getD ti default
  let start' := HandGroup.handStart s ti start
  memberBusyAt { s, effects := [], «at» := at_, carry := start'.groupReports } ti start' (groupOf t) t p

private theorem memberBusyAt_head (q : Stepping) (ti : Nat) (start : Owe) (ps : List Int64) (t : Task) (p : Int64) :
    memberBusyAt q ti start (p :: ps) t p = memberBusyFor q.s t p := by
  simp [memberBusyAt, List.takeWhile_cons, handMembers]

private theorem memberBusyAt_tail (q : Stepping) (ti : Nat) (start : Owe) (ps : List Int64) (t : Task)
    (p r : Int64) (hne : p ≠ r) :
    memberBusyAt q ti start (p :: ps) t r = memberBusyAt
      (if memberStarted q.s (q.s.tasks.getD ti default) p = true then q
       else enterMember q (q.s.tasks.getD ti default) p start.movedBack start.report start.reason default true
         start.failed start.fresh)
      ti start ps t r := by
  unfold memberBusyAt
  rw [List.takeWhile_cons_of_pos (p := fun x : Int64 => x != r) (a := p) (l := ps) (bne_iff_ne.2 hne)]
  by_cases h : memberStarted q.s (q.s.tasks.getD ti default) p = true
  · simp only [handMembers, if_pos h]
  · simp only [handMembers, if_neg h]

private theorem enter_pending_effects (q : Stepping) (t : Task) (p : Int64) (start : Owe)
    (hp : isStepPlace t p = true) (hn : memberStarted q.s t p = false) :
    let out := enterMember q t p start.movedBack start.report start.reason default true start.failed start.fresh
    if (stepAt t p).1.phase = Accepting then
      if acceptanceRun q.s t p ∈ q.s.runs then out.effects = q.effects
      else ∃ n, out.effects = q.effects ++ [n] ∧ n.kind = EffectNotice ∧ n.notice = ownerStartNotice q.s t p start.reason
    else ∃ g o, out.effects = q.effects ++ [g, o] ∧ MemberAnswer t p g o ∧
      (memberBusyFor q.s t p = true ↔ g.kind = EffectAwaitAgent) ∧
      (g.kind = EffectAwaitAgent → out.s.owed = q.s.owed ∧
        ∀ w ∈ out.s.agentWaiters, w.task = t.id → w.place = p → w.episode = g.id) := by
  have hs := memberStarted_false hn
  have hm := (isStepPlace_eq_true hp).2.2
  dsimp only
  by_cases ha : (stepAt t p).1.phase = Accepting
  · rw [accepting_from_agent q t p start ha, if_pos ha]
    split
    · rfl
    · exact ⟨_, rfl, rfl, rfl⟩
  rw [Rows.EnterExact.enterMember_cases, if_neg ha, if_neg (fun h => ha (beq_iff_eq.1 h))]
  by_cases hb : memberBusy q.s (memberView t p) (stepAt t p).1 (claimOf q.s (memberView t p) p) = true
  · rw [if_pos hb]
    unfold Rows.EnterExact.memberBusyBlock
    dsimp only
    let X := Rows.EnterExact.rowsIf q (memberView t p) (stepAt t p).1
    obtain ⟨r, hr⟩ := Rows.EnterExact.rowsIf_eq q (memberView t p) (stepAt t p).1
    have hXo : X.s.owed = q.s.owed := by dsimp only [X]; rw [hr]
    have hXw : X.s.agentWaiters = q.s.agentWaiters := HandGroup.rowsIf_waiters _ _ _
    have hXe : X.effects = q.effects := by dsimp only [X]; rw [hr]
    rw [tell_default, pending_mootOwed X t p _ (by rw [hXo]; exact hs.2.1)]
    have hz : Rows.EnterExact.waitWithdrawals X.s.issue X.s.generation
        (fun w => w.task == t.id && w.place == p) Core.EntrySuperseded X.s.lastEffect X.s.agentWaiters = [] := by
      apply waitWithdrawals_empty
      intro w hw hm
      rw [hXw] at hw
      simp only [Bool.and_eq_true, beq_iff_eq] at hm
      exact hs.2.2.1 w hw hm.1 hm.2
    let g := HandGroup.memberAwaitEffect X t p (stepAt t p).1
      (Rows.EnterExact.memberWaitOwe q t p start.movedBack start.report start.reason start.failed X.carry
        (fresh := start.fresh)) X.«at»
    let opened : Core.Open :=
      { kind := "start", subject := agentWaitSubject X.s.issue (waiterOfAwait g), episode := g.id,
        owner := X.s.owner, workLimit := Core.StartBound, «until» := 0 }
    let o : Effect := { (default : Effect) with id := g.id + 1, kind := EffectOpen, «open» := opened }
    unfold waitMember
    simp only [Id.run_bind, Id.run_pure, Rows.EnterExact.mootAgentMember_spec, hz, List.length_nil,
      List.append_nil, show Int64.ofNat 0 = 0 from rfl, Int64.add_zero, emit_eq, List.append_assoc,
      List.singleton_append]
    rw [hXe]
    refine ⟨g, o, rfl, ⟨rfl, rfl, rfl, rfl, rfl, rfl, Or.inr ⟨rfl, rfl⟩⟩, ⟨fun _ => rfl, fun _ => hb⟩, ?_⟩
    intro _
    refine ⟨hXo, ?_⟩
    intro w hw hwt hwp
    rcases (Rows.EnterExact.mem_put _ _ _).2 w hw with hm | rfl
    · have h := (List.mem_filter.1 hm).2
      simp [hwt, hwp] at h
    · rfl
  · rw [if_neg hb, HandGroup.enterReady_split _ _ _ _ _ _ _ _ _ _ hm (fresh := start.fresh)]
    have hmo := pending_mootOwed (HandGroup.readyHead q (memberView t p) (stepAt t p).1 true)
      (memberView t p) (memberView t p).«at» (stepAt t p).1.role hs.2.1
    rw [hmo]
    have hrem : ∀ X t stp c, (rememberRunningAgent X t stp c).effects = X.effects := by
      intro X t stp c
      obtain ⟨_, he⟩ := Rows.EnterExact.remember_eq X t stp c
      rw [he]
    unfold HandGroup.readyRest
    simp only [tell_default, hrem, HandGroup.readyHead, owe_eq, owedEffects]
    have hk : EffectOweTask ≠ EffectAwaitAgent := by decide
    split <;> exact ⟨_, _, rfl, ⟨rfl, rfl, rfl, rfl, rfl, rfl, Or.inl ⟨rfl, rfl⟩⟩,
      ⟨fun h => (hb h).elim, fun h => (hk h).elim⟩, fun h => (hk h).elim⟩

private theorem handMembers_architect (ti : Nat) (start : Owe) :
    ∀ (ps : List Int64) (q : Stepping), (∀ p ∈ ps, isStepPlace (q.s.tasks.getD ti default) p = true) →
      (handMembers ti start ps q).s.ownArchitect = q.s.ownArchitect
  | [], _, _ => rfl
  | p :: ps, q, hs => by
    simp only [handMembers]
    split
    · exact handMembers_architect ti start ps q fun r hr => hs r (List.mem_cons_of_mem _ hr)
    · let t := q.s.tasks.getD ti default
      let X := enterMember q t p start.movedBack start.report start.reason default true start.failed start.fresh
      have hp := hs p List.mem_cons_self
      have ht : X.s.tasks = q.s.tasks := Rows.enterMember_tasks _ _ _ _ _ _ _ _ _ hp (fresh := start.fresh)
      exact (handMembers_architect ti start ps X (by rw [ht]; exact fun r hr => hs r (List.mem_cons_of_mem _ hr))).trans
        (enterMember_architect q t p start hp)

private theorem MemberAnswer.notOwner {t : Task} {p : Int64} {g o : Effect} (h : MemberAnswer t p g o) :
    isOwnerNotice g = false ∧ isOwnerNotice o = false := by
  obtain ⟨-, -, -, -, ho, -, hg⟩ := h
  rcases hg with hg | hg <;>
    simp [isOwnerNotice, hg.1, ho, EffectNotice, EffectOweTask, EffectAwaitAgent, EffectOpen]

private theorem handMembers_answers (ti : Nat) (start : Owe) :
    ∀ (ps : List Int64) (q : Stepping), (∀ p ∈ ps, isStepPlace (q.s.tasks.getD ti default) p = true) →
      ps.Nodup →
      ∃ (tail : List Effect) (xs : List (Int64 × Effect × Effect)),
        (handMembers ti start ps q).effects = q.effects ++ tail ∧
        tail.filter (fun f => !isOwnerNotice f) = xs.flatMap (fun a => [a.2.1, a.2.2]) ∧
        MemberNotices (q.s.tasks.getD ti default) ps tail ∧ tail.length ≤ 2 * ps.length ∧
        (xs.map Prod.fst).Sublist ps ∧
        (∀ a ∈ xs, (stepAt (q.s.tasks.getD ti default) a.1).1.phase ≠ Accepting ∧
          MemberAnswer (q.s.tasks.getD ti default) a.1 a.2.1 a.2.2 ∧
          (memberBusyAt q ti start ps (q.s.tasks.getD ti default) a.1 = true ↔ a.2.1.kind = EffectAwaitAgent)) ∧
        ∀ p ∈ ps, memberStarted q.s (q.s.tasks.getD ti default) p = false →
          (stepAt (q.s.tasks.getD ti default) p).1.phase ≠ Accepting → ∃ a ∈ xs, a.1 = p
  | [], q, _, _ =>
    ⟨[], [], by simp [handMembers], rfl, by simp [MemberNotices], by simp, List.Sublist.slnil, by simp, by simp⟩
  | p :: ps, q, hs, hd => by
    obtain ⟨hnot, hnd⟩ := List.nodup_cons.1 hd
    let t := q.s.tasks.getD ti default
    have hsp := hs p List.mem_cons_self
    have hrest : ∀ r ∈ ps, isStepPlace t r = true := fun r hr => hs r (List.mem_cons_of_mem _ hr)
    simp only [handMembers]
    by_cases hstarted : memberStarted q.s t p = true
    · rw [if_pos hstarted]
      obtain ⟨tail, xs, he, hFilt, hNotice, hLen, hsub, hval, hit⟩ := handMembers_answers ti start ps q hrest hnd
      refine ⟨tail, xs, he, hFilt, hNotice.consPlace, by simp only [List.length_cons]; omega, hsub.cons _, ?_, ?_⟩
      · intro a ha
        have hne : p ≠ a.1 := fun he => hnot (by rw [he]; exact hsub.subset (List.mem_map.2 ⟨a, ha, rfl⟩))
        obtain ⟨hA, hP, hB⟩ := hval a ha
        refine ⟨hA, hP, ?_⟩
        rw [memberBusyAt_tail _ _ _ _ _ _ _ hne, if_pos hstarted]
        exact hB
      · intro r hr hf ha
        exact hit r ((List.mem_cons.1 hr).resolve_left
          (fun h => Bool.noConfusion (hstarted.symm.trans (h ▸ hf)))) hf ha
    · rw [if_neg hstarted]
      have hf := Bool.eq_false_iff.2 hstarted
      let X := enterMember q t p start.movedBack start.report start.reason default true start.failed start.fresh
      have hframe : HandGroup.Adds q X t.id (· = p) :=
        HandGroup.enterMember_adds _ _ _ _ _ _ _ _ _ hsp (fresh := start.fresh)
      have ht : X.s.tasks.getD ti default = t := by rw [hframe.1]
      obtain ⟨tail, xs, he, hFilt, hNotice, hLen, hsub, hval, hit⟩ :=
        handMembers_answers ti start ps X (by rw [ht]; exact hrest) hnd
      rw [ht] at hval hit hNotice
      have valTail : ∀ a ∈ xs, (stepAt t a.1).1.phase ≠ Accepting ∧ MemberAnswer t a.1 a.2.1 a.2.2 ∧
          (memberBusyAt q ti start (p :: ps) t a.1 = true ↔ a.2.1.kind = EffectAwaitAgent) := by
        intro a ha
        have hne : p ≠ a.1 := fun he => hnot (by rw [he]; exact hsub.subset (List.mem_map.2 ⟨a, ha, rfl⟩))
        obtain ⟨hA, hP, hB⟩ := hval a ha
        refine ⟨hA, hP, ?_⟩
        rw [memberBusyAt_tail _ _ _ _ _ _ _ hne, if_neg hstarted]
        exact hB
      have hitTail : ∀ r ∈ ps, r ≠ p → memberStarted q.s t r = false →
          (stepAt t r).1.phase ≠ Accepting → ∃ a ∈ xs, a.1 = r :=
        fun r hr hne hr0 ha => hit r hr (hframe.memberStarted rfl hne hr0) ha
      have hE := enter_pending_effects q t p start hsp hf
      by_cases ha : (stepAt t p).1.phase = Accepting
      · rw [if_pos ha] at hE
        have hit' : ∀ r ∈ p :: ps, memberStarted q.s t r = false →
            (stepAt t r).1.phase ≠ Accepting → ∃ a ∈ xs, a.1 = r := by
          intro r hr hr0 har
          have hne : r ≠ p := fun h => har (by rw [h]; exact ha)
          exact hitTail r ((List.mem_cons.1 hr).resolve_left hne) hne hr0 har
        by_cases hm : acceptanceRun q.s t p ∈ q.s.runs
        · rw [if_pos hm] at hE
          refine ⟨tail, xs, ?_, hFilt, hNotice.consPlace, by simp only [List.length_cons]; omega,
            hsub.cons _, valTail, hit'⟩
          rw [he, hE]
        · rw [if_neg hm] at hE
          obtain ⟨n, hen, hk, hn⟩ := hE
          have hIs : isOwnerNotice n = true := by rw [isOwnerNotice, hk, hn]; rfl
          refine ⟨n :: tail, xs, ?_, ?_, ?_, by simp only [List.length_cons]; omega, hsub.cons _, valTail, hit'⟩
          · rw [he, hen, List.append_assoc, List.singleton_append]
          · simp only [List.filter_cons, hIs, Bool.not_true, Bool.false_eq_true, ↓reduceIte, hFilt]
          · intro f hf hNotice'
            rcases List.mem_cons.1 hf with rfl | hf
            · exact ⟨p, List.mem_cons_self, ha, by rw [hn]; rfl, by rw [hn]; rfl⟩
            · exact hNotice.consPlace f hf hNotice'
      · rw [if_neg ha] at hE
        obtain ⟨g, o, hE, hag, hbusy, -⟩ := hE
        refine ⟨g :: o :: tail, (p, g, o) :: xs, ?_, ?_, ?_, by simp only [List.length_cons]; omega,
          hsub.cons_cons _, ?_, ?_⟩
        · rw [he, hE, List.append_assoc] <;> rfl
        · simp only [List.filter_cons, hag.notOwner.1, hag.notOwner.2, Bool.not_false, ↓reduceIte, hFilt,
            List.flatMap_cons, List.cons_append, List.nil_append]
        · intro f hf hNotice'
          rcases List.mem_cons.1 hf with rfl | hf
          · exact Bool.noConfusion (hag.notOwner.1.symm.trans hNotice')
          · rcases List.mem_cons.1 hf with rfl | hf
            · exact Bool.noConfusion (hag.notOwner.2.symm.trans hNotice')
            · exact hNotice.consPlace f hf hNotice'
        · intro a hm
          rcases List.mem_cons.1 hm with rfl | hm
          · exact ⟨ha, hag, by rw [memberBusyAt_head]; exact hbusy⟩
          · exact valTail a hm
        · intro r hr hr0 har
          rcases List.mem_cons.1 hr with rfl | hr
          · exact ⟨_, List.mem_cons_self, rfl⟩
          · by_cases hne : r = p
            · exact ⟨_, List.mem_cons_self, hne.symm⟩
            · obtain ⟨a, hm, hp⟩ := hitTail r hr hne hr0 har
              exact ⟨a, List.mem_cons_of_mem _ hm, hp⟩

/-- The two effects of each worker's start stay adjacent when acceptance notices are set aside. -/
theorem handGroup_answers (s : State) (at_ : Core.Time) (ti : Nat) (start : Owe)
    (hg : grouped (s.tasks.getD ti default) = true) :
    ∃ xs : List (Int64 × Effect × Effect),
      ((handGroup { s, effects := [], «at» := at_ } ti start).effects.filter (fun f => !isOwnerNotice f)) =
        xs.flatMap (fun a => [a.2.1, a.2.2]) ∧
      (∀ f ∈ (handGroup { s, effects := [], «at» := at_ } ti start).effects, isOwnerNotice f = true →
        ∃ p ∈ groupOf (s.tasks.getD ti default), (stepAt (s.tasks.getD ti default) p).1.phase = Accepting ∧
          f.notice.task = (s.tasks.getD ti default).id ∧ f.notice.place = p) ∧
      (xs.map Prod.fst).Sublist (groupOf (s.tasks.getD ti default)) ∧
      (∀ a ∈ xs, (stepAt (s.tasks.getD ti default) a.1).1.phase ≠ Accepting ∧
        MemberAnswer (s.tasks.getD ti default) a.1 a.2.1 a.2.2 ∧
        (handoffMemberBusy s at_ ti start a.1 = true ↔ a.2.1.kind = EffectAwaitAgent)) ∧
      ∀ p ∈ groupOf (s.tasks.getD ti default), memberStarted s (s.tasks.getD ti default) p = false →
        (stepAt (s.tasks.getD ti default) p).1.phase ≠ Accepting → ∃ a ∈ xs, a.1 = p := by
  let start' := HandGroup.handStart s ti start
  obtain ⟨tail, xs, he, hFilt, hNotice, -, hsub, hval, hit⟩ :=
    handMembers_answers ti start' (groupOf (s.tasks.getD ti default))
    { s, effects := [], «at» := at_, carry := start'.groupReports }
    (fun p hp => mem_groupOf_isStepPlace (isStepPlace_of_grouped hg) hp)
    (groupOf_nodup _)
  rw [show (handGroup { s, effects := [], «at» := at_ } ti start).effects = tail from he]
  exact ⟨xs, hFilt, hNotice, hsub, hval, hit⟩

/-- A pending worker mints two ids (answer and Open); an acceptance mints at most its one notice. -/
theorem handGroup_mint_bound (s : State) (at_ : Core.Time) (ti : Nat) (start : Owe)
    (hg : grouped (s.tasks.getD ti default) = true) :
    (handGroup { s, effects := [], «at» := at_ } ti start).effects.length ≤
      2 * (groupOf (s.tasks.getD ti default)).length := by
  let start' := HandGroup.handStart s ti start
  obtain ⟨tail, -, he, -, -, hLen, -, -, -⟩ :=
    handMembers_answers ti start' (groupOf (s.tasks.getD ti default))
      { s, effects := [], «at» := at_, carry := start'.groupReports }
      (fun p hp => mem_groupOf_isStepPlace (isStepPlace_of_grouped hg) hp) (groupOf_nodup _)
  rw [show (handGroup { s, effects := [], «at» := at_ } ti start).effects = tail from he]
  exact hLen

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

An acceptance hand-off tests exact membership of its synthetic run before inserting it or notifying the owner. The
test does not rely on run order (`GroupAcceptanceReplay.witness`).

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
  simp only [step_awaitAgent_eq he] at hw0 ⊢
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
  · rw [h]
    let t := s.tasks.getD ti default
    let q : Stepping := { s, effects := [], «at» := e.«at» }
    let a := handGroup q ti e.agentStart
    let start' := HandGroup.handStart s ti e.agentStart
    let q' := { q with carry := start'.groupReports }
    have hidx := hT.1
    have hid : t.id = e.agentStart.task := by
      obtain ⟨_, _, ht⟩ := C5Frames.taskIndex_found
        (show (taskIndex s.tasks e.agentStart.task).2 = true by rw [hidx])
      rwa [hidx] at ht
    have hsp := isStepPlace_of_grouped hg
    have hs : ∀ p ∈ groupOf t, isStepPlace t p = true :=
      fun _ hp => mem_groupOf_isStepPlace hsp hp
    obtain ⟨h0, hB, hIds⟩ := hId
    have hB' : s.lastEffect.toInt + s.owed.length + s.agentWaiters.length + 2 * (groupOf t).length <
        2 ^ 63 - 1 := by rwa [hidx] at hB
    have hbound := handGroup_mint_bound s e.«at» ti e.agentStart hg
    have hr : q'.s.lastEffect.toInt +
        (((handMembers ti start' (groupOf t) q').effects.length - q'.effects.length : Nat) : Int) ≤
        2 ^ 63 - 1 := by
      change s.lastEffect.toInt + (a.effects.length : Int) ≤ 2 ^ 63 - 1
      change a.effects.length ≤ 2 * (groupOf t).length at hbound
      omega
    have hi : Rows.IdsBelowOf q' t.id := fun w hw ht => hIds w hw (ht.trans hid)
    have ha : a.s = (handMembers ti start' (groupOf t) q').s := rfl
    have ht : a.s.tasks = s.tasks := handGroup_tasks s e.«at» ti e.agentStart hg
    have hArch : a.s.ownArchitect = s.ownArchitect := handMembers_architect ti start' (groupOf t) q' hs
    have hTA : AwaitAgentRepeat.Takes a.s e.agentStart ti stp := hT.frame ht hArch
    have hg' : grouped (a.s.tasks.getD ti default) = true := by rw [ht]; exact hg
    change awaitAgent a.s e.«at» e.agentStart = (a.s, [])
    by_cases hv : ∃ w ∈ a.s.agentWaiters, w.generation = a.s.generation ∧
        w.task = (a.s.tasks.getD ti default).id ∧ w.place = (a.s.tasks.getD ti default).«at» ∧
        w.episode ≠ 0 ∧ invalidAgentWait a.s w = ""
    · exact awaitAgent_held_valid a.s e.«at» e.agentStart ti stp hTA hv
    · rw [awaitAgent_group a.s e.«at» e.agentStart ti stp hTA hg'
        (fun w hw hg hwt hwp hwe hW => hv ⟨w, hw, hg, hwt, hwp, hwe, hW⟩), HandGroup.handGroup_out]
      let next := HandGroup.handStart a.s ti e.agentStart
      let qNext : Stepping := { s := a.s, effects := [], «at» := e.«at», carry := next.groupReports }
      let places := groupOf (a.s.tasks.getD ti default)
      have hReplay : handMembers ti next places qNext = qNext := by
        apply replay_members
        intro p hp
        change p ∈ groupOf (a.s.tasks.getD ti default) at hp
        change memberStarted a.s (a.s.tasks.getD ti default) p = true ∨
          (stepAt (a.s.tasks.getD ti default) p).1.phase = Accepting ∧
            acceptanceRun a.s (a.s.tasks.getD ti default) p ∈ a.s.runs
        rw [ht] at hp ⊢
        by_cases hstarted : memberStarted a.s t p = true
        · exact Or.inl hstarted
        · have hpA : (stepAt t p).1.phase = Accepting := by
            by_cases he : (stepAt t p).1.phase = Accepting
            · exact he
            · exact (hstarted (HandGroup.handMembers_started ti start' (groupOf t) q' hs hi h0 hr p hp he)).elim
          have hp0 : memberStarted s t p = false := by
            apply Bool.eq_false_iff.2
            exact fun hp0 => hstarted (HandGroup.handMembers_keeps ti start' (groupOf t) q' hs hi h0 hr p hp0)
          have hf := handMembers_acceptance ti start' (groupOf t) q' (groupOf_nodup t) hs p hp hp0 hpA
          have hKey : acceptanceRun a.s t p = acceptanceRun s t p := by
            unfold acceptanceRun claimOf
            rw [show a.s.ownArchitect = s.ownArchitect from hArch]
          exact Or.inr ⟨hpA, by rw [hKey, ha]; exact hf⟩
      change (handMembers ti next places qNext).out = qNext.out
      rw [hReplay]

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
  · let t := s.tasks.getD ti default
    let q : Stepping := { s, effects := [], «at» := e.«at» }
    let a := HandGroup.handStart s ti e.agentStart
    let q' := { q with carry := a.groupReports }
    let ps := groupAfter t t.«at»
    let X := if memberStarted q'.s t t.«at» = true then q'
      else enterMember q' t t.«at» a.movedBack a.report a.reason default true a.failed
    let Y := handMembers ti a ps X
    have hsp := isStepPlace_of_grouped hg
    have hga : groupOf t = t.«at» :: ps := HandGroup.groupOf_eq_cons hsp
    have hne : t.«at» ∉ ps := HandGroup.at_not_mem_groupAfter t
    have hhand : (handGroup q ti e.agentStart).out = (Y.s, Y.effects) := by
      rw [HandGroup.handGroup_out]
      change (handMembers ti a (groupOf t) q').out = _
      rw [hga]
      unfold Y X
      simp only [handMembers]
      split <;> rfl
    rw [h, hhand] at h0 ⊢
    obtain ⟨f, hf, hfk, hfi, -, hfp⟩ := h0
    have hfPlace : f.owe.place = t.«at» := hfp.trans hT.2.2.1.symm
    have hX : HandGroup.Adds q' X t.id (· = t.«at») := by
      unfold X
      split
      · exact HandGroup.Adds.refl _ _ _
      · exact HandGroup.enterMember_adds _ _ _ _ _ _ _ _ _ hsp
    have hTail : ∀ p ∈ ps, isStepPlace (X.s.tasks.getD ti default) p = true := by
      rw [hX.1]
      intro p hp
      exact mem_groupOf_isStepPlace hsp (by rw [hga]; exact List.mem_cons_of_mem _ hp)
    have hnd : ps.Nodup := by
      have hnl := groupOf_nodup t
      rw [hga] at hnl
      exact (List.nodup_cons.1 hnl).2
    obtain ⟨tail, xs, hEff, hFilt, -, -, hSub, hPairs, -⟩ := handMembers_answers ti a ps X hTail hnd
    have hfX : f ∈ X.effects := by
      change f ∈ Y.effects at hf
      rw [hEff] at hf
      rcases List.mem_append.1 hf with h | ht
      · exact h
      · have hfFilt : f ∈ tail.filter (fun x => !isOwnerNotice x) := by
          exact List.mem_filter.2 ⟨ht, by simp [isOwnerNotice, hfk, EffectAwaitAgent, EffectNotice]⟩
        rw [hFilt] at hfFilt
        obtain ⟨x, hx, hxf⟩ := List.mem_flatMap.1 hfFilt
        have hxr : x.1 ∈ ps := hSub.subset (List.mem_map.2 ⟨x, hx, rfl⟩)
        have hPair := (hPairs x hx).2.1
        simp only [List.mem_cons, List.mem_nil_iff, or_false] at hxf
        rcases hxf with rfl | rfl
        · exact (hne ((hPair.2.1.symm.trans hfPlace) ▸ hxr)).elim
        · exact ((show EffectOpen ≠ EffectAwaitAgent by decide) (hPair.2.2.2.2.1.symm.trans hfk)).elim
    have hNot : memberStarted s t t.«at» = false := by
      apply Bool.eq_false_iff.2
      intro hyes
      have he : X = q' := if_pos hyes
      rw [he] at hfX
      exact List.not_mem_nil hfX
    have hEntry : X = enterMember q' t t.«at» a.movedBack a.report a.reason default true a.failed :=
      if_neg (by rw [hNot]; decide)
    have hE := enter_pending_effects q' t t.«at» a hsp hNot
    have hAcc : (stepAt t t.«at»).1.phase ≠ Accepting := by
      intro hacc
      rw [if_pos hacc, ← hEntry] at hE
      by_cases hm : acceptanceRun q'.s t t.«at» ∈ q'.s.runs
      · rw [if_pos hm] at hE
        rw [hE] at hfX
        exact List.not_mem_nil hfX
      · rw [if_neg hm] at hE
        obtain ⟨n, hN, hk, -⟩ := hE
        rw [hN] at hfX
        change f ∈ [n] at hfX
        exact (show EffectNotice ≠ EffectAwaitAgent by decide) (hk.symm.trans (List.mem_singleton.1 hfX ▸ hfk))
    rw [if_neg hAcc, ← hEntry] at hE
    obtain ⟨g, o, hEO, hPair, -, hWait⟩ := hE
    have hgf : f = g := by
      rw [hEO] at hfX
      change f ∈ [g, o] at hfX
      rcases List.mem_cons.1 hfX with hfg | hfo
      · exact hfg
      · have hfo := List.mem_singleton.1 hfo
        exact ((show EffectOpen ≠ EffectAwaitAgent by decide) (hPair.2.2.2.2.1.symm.trans (hfo ▸ hfk))).elim
    obtain ⟨ho, hw⟩ := hWait (hgf ▸ hfk)
    have hz : g.id = 0 := hgf ▸ hfi
    obtain ⟨hnReport, hnOwe, -, hnRun⟩ := memberStarted_false hNot
    have hoAny : (X.s.owed.any fun o => o.task == t.id && o.place == t.«at») = false := by
      apply Bool.eq_false_iff.2
      intro hAny
      obtain ⟨o, hm, hh⟩ := List.any_eq_true.1 hAny
      rw [ho] at hm
      exact hnOwe o hm (by simpa only [Bool.and_eq_true, beq_iff_eq] using hh)
    have hwAny : (X.s.agentWaiters.any fun w => w.task == t.id && w.place == t.«at» && w.episode != 0) = false := by
      apply Bool.eq_false_iff.2
      intro hAny
      obtain ⟨w, hm, hh⟩ := List.any_eq_true.1 hAny
      simp only [Bool.and_eq_true, beq_iff_eq, bne_iff_ne] at hh
      exact hh.2 ((hw w hm hh.1.1 hh.1.2).trans hz)
    have hNotX : memberStarted X.s t t.«at» = false := by
      unfold memberStarted
      rw [hnReport, hoAny, hwAny, hX.2.1, hX.2.2.2.2.1]
      exact hnRun
    have hY := HandGroup.handMembers_adds ti a ps X hTail
    have htX : X.s.tasks.getD ti default = t := by rw [hX.1]
    have htY : Y.s.tasks = s.tasks := hY.1.trans hX.1
    rw [htX] at hY
    have hNotY := hY.memberStarted rfl hne hNotX
    have haX : X.s.ownArchitect = s.ownArchitect := by rw [hEntry]; exact enterMember_architect q' t t.«at» a hsp
    have haY : Y.s.ownArchitect = s.ownArchitect := (handMembers_architect ti a ps X hTail).trans haX
    have htY' : Y.s.tasks.getD ti default = t := by rw [htY]
    have hT' := hT.frame htY haY
    have hg' : grouped (Y.s.tasks.getD ti default) = true := by rw [htY']; exact hg
    have hn : ∀ w ∈ Y.s.agentWaiters, w.generation = Y.s.generation → w.task = (Y.s.tasks.getD ti default).id →
        w.place = (Y.s.tasks.getD ti default).«at» → w.episode ≠ 0 → invalidAgentWait Y.s w ≠ "" := by
      rw [htY']
      intro w hw _ hwt hwp hne _
      exact hne ((memberStarted_false hNotY).2.2.1 w hw hwt hwp)
    rw [step_awaitAgent_eq he, awaitAgent_group Y.s e.«at» e.agentStart ti stp hT' hg' hn]
    obtain ⟨xs, hE, -, _, hM, hit⟩ := handGroup_answers Y.s e.«at» ti e.agentStart hg'
    rw [htY'] at hM hit
    obtain ⟨x, hx, -⟩ := hit t.«at» (by rw [hga]; exact List.mem_cons_self) hNotY hAcc
    refine ⟨x.2.1, ?_, ?_⟩
    · have hx' : x.2.1 ∈ ((handGroup { s := Y.s, effects := [], «at» := e.«at» } ti e.agentStart).effects.filter
          fun f => !isOwnerNotice f) := by
        rw [hE]
        exact List.mem_flatMap.2 ⟨x, hx, List.mem_cons_self⟩
      exact (List.mem_filter.1 hx').1
    · exact ((hM x hx).2.1.2.2.2.2.2.2).elim (fun h => Or.inr h.1) (fun h => Or.inl h.1)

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
    runningAgents := [{ task := "b", place := 2, agent := "x", claimAgent := "i", childrenHeld := false }] }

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
    tasks := [
      { (default : Task) with
        id := "a", line := [planner, tester, checker, verifier], «at» := 2, state := TaskRunning },
      { (default : Task) with
        id := "b", line := [planner, implementer], «at» := 2, state := TaskRunning }],
    agentWaiters := [checkerWait ep],
    runningAgents := [{ task := "b", place := 2, agent := "y", claimAgent := "i", childrenHeld := false }] }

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

namespace GroupAcceptanceReplay

open GroupEpisode0 (planner tester checker state hand)

def accepting : LineStep :=
  { (default : LineStep) with phase := Accepting, role := "owner", together := true, owner := true }

def free : LineStep := { checker with role := "free", claim := "f", agent := "y" }

def input (line : List LineStep) : State :=
  { state line 5 with
    openRuns := [{ (default : OpenRun) with task := "a", place := 2, generation := 3 }]
    runs := [{ (default : Run) with task := "a", place := 1, entry := 1 },
      { (default : Run) with task := "a", place := 1, entry := 2 },
      { (default : Run) with task := "a", place := 1, entry := 3 },
      { (default : Run) with task := "a", place := 4 },
      { (default : Run) with task := "a", place := 1, entry := 4 }] }

def groupedInput : State := input [planner, tester, accepting, free, checker]

def serialInput : State := input [planner, tester]

def orderedInput : State :=
  { groupedInput with runs := groupedInput.runs.take 3 ++ groupedInput.runs.drop 4 ++
      [groupedInput.runs.getD 3 default] }

theorem witness :
    (0 ≤ groupedInput.lastEffect.toInt ∧
      groupedInput.lastEffect.toInt + groupedInput.owed.length + groupedInput.agentWaiters.length +
        2 * (groupOf (groupedInput.tasks.getD (taskIndex groupedInput.tasks hand.agentStart.task).1 default)).length <
          2 ^ 63 - 1 ∧
      (∀ w ∈ groupedInput.agentWaiters, w.task = hand.agentStart.task → w.episode ≤ groupedInput.lastEffect)) ∧
    ¬ RunsOrdered groupedInput.runs ∧
    (∃ f ∈ (step groupedInput hand).2, f.kind = EffectAwaitAgent) ∧
    (step groupedInput hand).1.runs.map (·.place) = [1, 1, 1, 4, 1, 3, 4] ∧
    (((step groupedInput hand).2.filter (fun f => f.kind == EffectNotice &&
      f.notice.kind == "owner-step-start")).map (·.notice.place)) = [3] ∧
    step (step groupedInput hand).1 hand = ((step groupedInput hand).1, []) := by
  decide +kernel

theorem control :
    (∃ f ∈ (step serialInput hand).2, f.kind = EffectAwaitAgent) ∧
    step (step serialInput hand).1 hand = ((step serialInput hand).1, []) := by
  decide +kernel

theorem ordered_control :
    RunsOrdered orderedInput.runs ∧
    (∃ f ∈ (step orderedInput hand).2, f.kind = EffectAwaitAgent) ∧
    step (step orderedInput hand).1 hand = ((step orderedInput hand).1, []) := by
  decide +kernel

end GroupAcceptanceReplay

namespace JoinWaitHandoff

def tester : LineStep := { (default : LineStep) with phase := Testing, role := Tester, claim := "t", agent := "tester" }
def reviewer : LineStep :=
  { (default : LineStep) with phase := Reviewing, role := Reviewer, claim := "r", agent := "reviewer", together := true }

def task (isGroup : Bool) (wait : String) : Task :=
  { (default : Task) with
    id := "a", line := if isGroup then [tester, reviewer] else [tester],
    «at» := 1, state := TaskRunning, wait := wait, joinAttempt := if wait == WaitJoin then 1 else 0 }

def input (isGroup : Bool) (wait : String) (busy : Bool) : State :=
  let agents : List AgentOccupant :=
    if busy then [{ (default : AgentOccupant) with task := "other", place := 1, agent := "tester" }] else []
  { (default : State) with
    issue := "LEG-7", generation := 3, owner := "owner", tasks := [task isGroup wait],
    runningAgentsKnown := true, runningAgents := agents }

def event : Event := NewAwaitAgent 200
  { (default : Owe) with task := "a", «place» := 1, phase := Testing, role := Tester, claim := "t" }

/-- Match every field the start names, with no existing wait or owe that could cause a refusal. -/
private def matchingStart (s : State) : Prop :=
  let t := s.tasks.getD 0 default
  taskIndex s.tasks event.agentStart.task = (0, true) ∧ stepAt t event.agentStart.place = (tester, true) ∧
  t.«at» = event.agentStart.place ∧ t.state = TaskRunning ∧ tester.role = event.agentStart.role ∧
  tester.phase = event.agentStart.phase ∧ claimOf s t event.agentStart.place = event.agentStart.claim ∧
  (s.tasks.map (·.id)).Nodup ∧ s.agentWaiters = [] ∧ s.owed = [] ∧ tester.phase ≠ Merging

private instance (s : State) : Decidable (matchingStart s) := by unfold matchingStart; infer_instance

theorem group_refusal :
    let s := input true WaitJoin false
    matchingStart s ∧ grouped (s.tasks.getD 0 default) = true ∧
      ((handGroup { s, effects := [], «at» := event.«at» } 0 event.agentStart).s.runningAgents.map (·.place)) = [1, 2] ∧
      step s event = (s, []) := by decide +kernel

theorem solo_refusal :
    let free := input false WaitJoin false
    let busy := input false WaitJoin true
    matchingStart free ∧ matchingStart busy ∧ grouped (free.tasks.getD 0 default) = false ∧
      grouped (busy.tasks.getD 0 default) = false ∧
      startBusy free (free.tasks.getD 0 default) tester event.agentStart.claim = false ∧
      startBusy busy (busy.tasks.getD 0 default) tester event.agentStart.claim = true ∧
      step free event = (free, []) ∧ step busy event = (busy, []) := by decide +kernel

theorem idle_control :
    ((step (input true "" false) event).1.runningAgents.map (·.place)) = [1, 2] ∧
    ((step (input false "" false) event).2.map (·.kind)) = [EffectOweTask, EffectOpen] ∧
    ((step (input false "" true) event).2.map (·.kind)) = [EffectAwaitAgent, EffectOpen] := by decide +kernel

end JoinWaitHandoff

/-- info: 'Workflow.AwaitAgentRepeat.awaitAgent_refuses_join_wait' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms AwaitAgentRepeat.awaitAgent_refuses_join_wait
/-- info: 'Workflow.JoinWaitHandoff.group_refusal' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms JoinWaitHandoff.group_refusal
/-- info: 'Workflow.JoinWaitHandoff.solo_refusal' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms JoinWaitHandoff.solo_refusal
/-- info: 'Workflow.JoinWaitHandoff.idle_control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms JoinWaitHandoff.idle_control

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
/-- info: 'Workflow.AwaitAgentRepeat.awaitAgent_group' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms AwaitAgentRepeat.awaitAgent_group
/-- info: 'Workflow.AwaitAgentRepeat.putRun_ordered' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms AwaitAgentRepeat.putRun_ordered
/-- info: 'Workflow.AwaitAgentRepeat.handGroup_answers' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms AwaitAgentRepeat.handGroup_answers
/-- info: 'Workflow.AwaitAgentRepeat.handGroup_mint_bound' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms AwaitAgentRepeat.handGroup_mint_bound
/-- info: 'Workflow.GroupAcceptanceReplay.witness' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms GroupAcceptanceReplay.witness
/-- info: 'Workflow.GroupAcceptanceReplay.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms GroupAcceptanceReplay.control
/-- info: 'Workflow.GroupAcceptanceReplay.ordered_control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms GroupAcceptanceReplay.ordered_control

end Workflow
