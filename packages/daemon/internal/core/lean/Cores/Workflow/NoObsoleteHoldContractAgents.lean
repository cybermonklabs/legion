import Cores.Workflow.NoObsoleteHoldContractEnter

/-!
# The loader's contract through `agentAvailable` and `awaitAgent`

`CK.agentAvailable` and `CK.awaitAgent` (the walk's `CK`, `NoObsoleteHoldContractWalk.lean`): an `AgentAvailable` and
an `AwaitAgent` keep the loader's contract from every state that meets it.

`agentAvailable` withdraws each stale held start (`CK.mootAgentWait`: a held start that fits a running task waiting
for its agent is not stale, `stale_of_fits`), then releases each ready one: it takes the held start out and writes its
task waiting for nothing, which `CK.release` reads as one write, since between the two the task waits for its agent
with no held start; then it enters the task read back (`CK.enterReady`).

`awaitAgent`, under the runner's guard (`EventGuard`), changes nothing where the task waits for its agent: the
contract gives it a held start of the core's own, current and not stale, at its place, so the waiters loop leaves at
once (`pass_some`, the converse of `AwaitAgentRepeat.pass_none`). Else the task waits for nothing, and the start is
owed at once (`CK.enterReady`) or held (`CK.waitAgent`), the three answers of `AwaitAgentRepeat.awaitAgent_cases`.

A held start of a stopped task (`TaskHeld`, LEGION 2026-12-18 15:01Z) that waits for its agent at its place is not
stale (`KeepsWaitAt`, `invalidAgentWait`), so `agentAvailable` keeps it, and it never starts, since `agentWaitReady`
starts only the held start of a running task. Kept as it is, it keeps its episode and its reservation (`episodes`,
`reserves`), and the contract reads a task waiting for its agent only where the task runs (`backed`, `waitsAtSteps`,
`apart`), so such a start breaks no part of it.
-/

namespace Workflow.NoObsoleteHold

open SettleAttest DoneOnly

set_option linter.unusedSimpArgs false

/-! ## A held start, stale or not -/

/-- A held start that is not stale names a task of the list, waiting for its agent at its place, running or stopped
(`KeepsWaitAt`). -/
theorem found_of_valid {s : State} {w : AgentWaiter} (h : invalidAgentWait s w = "") :
    (taskIndex s.tasks w.task).2 = true ∧ KeepsWaitAt (s.tasks.getD (taskIndex s.tasks w.task).1 default) w.place := by
  rw [← staleWait_eq] at h
  unfold staleWait at h
  rw [taskWithId_eq] at h
  by_cases hg : w.generation ≠ s.generation
  · rw [ite_eq_left hg] at h
    exact absurd h (by decide)
  · rw [ite_eq_right hg] at h
    by_cases hf : (taskIndex s.tasks w.task).2 = true
    · rw [ite_eq_left hf] at h
      dsimp only at h
      refine ⟨hf, Classical.byContradiction fun hk => ?_⟩
      rw [ite_eq_left hk] at h
      exact absurd h (by decide)
    · rw [ite_eq_right hf] at h
      dsimp only at h
      exact absurd h (by decide)

/-- A stale held start fits no task waiting for its agent: one that fits is not stale (`stale_of_fits`). -/
theorem not_fits_of_invalid {x : Stepping} (h : CK x) {w : AgentWaiter} (hv : invalidAgentWait x.s w ≠ "") :
    ∀ u ∈ x.s.tasks, u.state = TaskRunning → u.wait = WaitAgent → ¬ Fits x.s u w :=
  fun _ hu hr hw hf => hv ((staleWait_eq _ _).symm.trans (stale_of_fits h.ids hu hr hw hf))

/-! ## `agentAvailable` -/

/-- A released held start taken out and its task written waiting for nothing, in one record. Between the two writes
the task waits for its agent with no held start, so the two are read as one: the task written first, then the held
start, which then fits no task waiting for its agent. -/
theorem CK.release {y : Stepping} {i ti : Nat} {T : Task} (h : CK y) (hti : ti < y.s.tasks.length)
    (hsh : shape T = shape (y.s.tasks.getD ti default)) (hw : T.wait = "")
    (hs : T.state = (y.s.tasks.getD ti default).state)
    (hc : T.stopCause = (y.s.tasks.getD ti default).stopCause) (hid : (y.s.agentWaiters.getD i default).task = T.id) :
    CK { s := { (Workflow.removeAgentWait y i).s with tasks := putTask (Workflow.removeAgentWait y i).s.tasks ti T }
         effects := (Workflow.removeAgentWait y i).effects
         «at» := (Workflow.removeAgentWait y i).«at» } := by
  have hZ : CK { y with s.tasks := putTask y.s.tasks ti T } :=
    CK.put h rfl rfl rfl rfl rfl rfl rfl rfl fun hck hi => TaskW.idle hck hi hsh hw (Or.inl ⟨hs, hc⟩)
  have hN : ((putTask y.s.tasks ti T).map (·.id)).Nodup := hZ.ids
  have hm : T ∈ putTask y.s.tasks ti T := by
    rw [putTask, List.mem_iff_getElem]
    exact ⟨ti, by simpa using hti, by simp⟩
  exact CK.removeAgentWait hZ fun u hu _ hwu hf => by
    have hu' : u = T := eq_of_id hN hu hm (hf.2.1.symm.trans hid)
    rw [hu', hw] at hwu
    exact absurd hwu (by decide)

/-- The task a release reads back after it writes it: running, it waits for nothing; it is the task of its id. -/
theorem enterReadyPre_put {X : Stepping} {L : List Task} {ti : Nat} {T : Task} (hL : (L.map (·.id)).Nodup)
    (hX : X.s.tasks = putTask L ti T) (hti : ti < L.length) (hid : T.id = (L.getD ti default).id) (hw : T.wait = "") :
    EnterReadyPre X ((putTask L ti T).getD ti default) := by
  have hg : (putTask L ti T).getD ti default = T := getD_set_self' hti
  have hN : (X.s.tasks.map (·.id)).Nodup := by
    rw [hX, putTask, ids_set fun _ => hid]
    exact hL
  have hm : T ∈ X.s.tasks := by
    rw [hX, putTask, List.mem_iff_getElem]
    exact ⟨ti, by simpa using hti, by simp⟩
  rw [hg]
  exact ⟨fun u hu hid' _ => by rw [eq_of_id hN hu hm hid']; exact hw, by rw [DoneOnly.getD_taskIndex_of_mem hN hm]⟩

/-- `CK` of the state and effects an event hands back, read at the event's time. -/
def CKOut (at_ : Core.Time) (q : Id (State × List Effect)) : Prop :=
  CK { s := (Id.run q).1, effects := (Id.run q).2, «at» := at_ }

theorem ckOut_bind_fst {at_ : Core.Time} {β : Type} {m : Id (Stepping × β)}
    {k : Stepping × β → Id (State × List Effect)} (hm : CK (Id.run m).1)
    (hk : ∀ y : Stepping × β, CK y.1 → CKOut at_ (k y)) : CKOut at_ (m >>= k) := hk _ hm

theorem ckOut_pure {at_ : Core.Time} {x : Stepping} (h : CK x) : CKOut at_ (pure (x.s, x.effects)) :=
  CK.same h rfl rfl rfl rfl rfl rfl rfl rfl

set_option hygiene false in
/-- A pass of `agentAvailable`'s starting loop, from `hz : CK z.1`: a held start the event does not start changes
nothing; one it starts is released (`CK.release`) and its task, read back, entered (`CK.enterReady`). -/
local macro "release_pass" : tactic => `(tactic| (
  apply ckStepM_yield
  split
  · exact hz
  · rename_i hc
    simp only [Bool.not_eq_true, Bool.or_eq_false_iff] at hc
    obtain ⟨⟨⟨⟨-, -⟩, h3⟩, -⟩, -⟩ := hc
    have h3' : invalidAgentWait z.1.s (z.1.s.agentWaiters.getD z.2 default) = "" := by simpa using h3
    obtain ⟨hf, -⟩ := found_of_valid h3'
    have hti := SettleFrame.taskIndex_bound hf
    have hid := SettleFrame.taskIndex_found hf
    refine CK.enterReady ?_ (enterReadyPre_put hz.ids rfl hti rfl rfl)
    exact CK.release (CK.emit hz) hti rfl rfl rfl rfl hid.symm))

theorem CK.agentAvailable (s : State) (at_ : Core.Time) (g : Int64) (p : Option WorkPoint) (h : HoldContract s) :
    CK { s := (Workflow.agentAvailable s at_ g p).1, effects := (Workflow.agentAvailable s at_ g p).2, «at» := at_ } := by
  have h0 := CK.of_contract h [] at_
  ok_unfold [Workflow.agentAvailable]
  split
  · exact h0
  show CKOut at_ _
  dsimp only
  split
  · refine ckOut_bind_fst (ck_forIn_fst h0 fun _ _ y hy => ?_) fun y hy =>
      ckOut_bind_fst (ck_forIn_fst hy fun _ _ z hz => ?_) fun z hz => ckOut_pure hz
    · split
      · split
        · rename_i hc
          exact ckStepM_yield (CK.mootAgentWait hy (not_fits_of_invalid hy (by simpa using hc)))
        · exact ckStepM_yield hy
      · exact ckStepM_yield hy
    · release_pass
  · refine ckOut_bind_fst (ck_forIn_fst h0 fun _ _ z hz => ?_) fun z hz => ckOut_pure hz
    release_pass

/-! ## `awaitAgent` -/

/-- The waiters loop of `awaitAgent` leaves early with the state unchanged where a held start of the task's id, place
and generation, the core's own, is not stale: the converse of `AwaitAgentRepeat.pass_none`. -/
theorem pass_some (s : State) (t : Task) :
    ∀ (l : List AgentWaiter) (b0 : Core.Time),
      (∃ w ∈ l, w.generation = s.generation ∧ w.task = t.id ∧ w.place = t.«at» ∧ w.episode ≠ 0 ∧
        invalidAgentWait s w = "") →
      (forIn l ((none : Option (State × List Effect)), b0) (AwaitAgentRepeat.pass s t)).1 = some (s, [])
  | [], _, ⟨_, hw, _⟩ => absurd hw List.not_mem_nil
  | w :: l, b0, ⟨v, hv, hg, ht, hp, he, hi⟩ => by
    rw [List.forIn_cons]
    unfold AwaitAgentRepeat.pass
    by_cases h1 : (w.generation != s.generation || w.task != t.id || w.place != t.«at») = true
    · have hvl : v ∈ l := by
        rcases List.mem_cons.mp hv with rfl | hvl
        · simp [hg, ht, hp] at h1
        · exact hvl
      simp only [h1, ↓reduceIte]
      exact pass_some s t l _ ⟨v, hvl, hg, ht, hp, he, hi⟩
    · by_cases h2 : (w.episode != 0 && invalidAgentWait s w == "") = true
      · simp only [h1, h2, ↓reduceIte, Bool.false_eq_true] <;> rfl
      · have hvl : v ∈ l := by
          rcases List.mem_cons.mp hv with rfl | hvl
          · simp [he, hi] at h2
          · exact hvl
        simp only [h1, h2, Bool.false_eq_true, ↓reduceIte]
        split <;> exact pass_some s t l _ ⟨v, hvl, hg, ht, hp, he, hi⟩

/-- Where the task of the start's id has a held start of the core's own at its place, of the current generation and
not stale, `awaitAgent` changes nothing. -/
theorem awaitAgent_backed (s : State) (at_ : Core.Time) (start : Owe)
    (hb : ∀ ti, taskIndex s.tasks start.task = (ti, true) → ∃ w ∈ s.agentWaiters, w.generation = s.generation ∧
      w.task = (s.tasks.getD ti default).id ∧ w.place = (s.tasks.getD ti default).«at» ∧ w.episode ≠ 0 ∧
        invalidAgentWait s w = "") :
    Workflow.awaitAgent s at_ start = (s, []) := by
  unfold Workflow.awaitAgent
  dsimp only [Id.run, pure, bind]
  generalize hti : taskIndex s.tasks start.task = p
  obtain ⟨ti, ok⟩ := p
  dsimp only
  split
  · rfl
  rename_i hok
  have hok' : ok = true := by simpa using hok
  subst hok'
  generalize stepAt (s.tasks.getD ti default) start.place = q
  obtain ⟨step, ok2⟩ := q
  dsimp only
  split
  · rfl
  have hP := pass_some s (s.tasks.getD ti default) s.agentWaiters at_ (hb ti hti)
  generalize hL : (forIn s.agentWaiters ((none : Option (State × List Effect)), at_) _ :
    Id (Option (State × List Effect) × Core.Time)) = L
  have hL' : L = forIn s.agentWaiters ((none : Option (State × List Effect)), at_)
      (AwaitAgentRepeat.pass s (s.tasks.getD ti default)) :=
    hL.symm
  rw [← hL'] at hP
  rw [hP]

theorem held_fields (X : Stepping) (m : Owed → Bool) (b : Core.Withdrawal) (id : String) :
    (Workflow.forgetRunningAgent (Workflow.mootOwed X m b) id).s.tasks = X.s.tasks ∧
    (Workflow.forgetRunningAgent (Workflow.mootOwed X m b) id).s.ownArchitect = X.s.ownArchitect := by
  rw [forgetRunningAgent_spec, mootOwed_eq]
  exact ⟨rfl, rfl⟩

theorem CK.awaitAgent (s : State) (at_ : Core.Time) (start : Owe) (h : HoldContract s)
    (hg : ∀ t ∈ s.tasks, t.id = start.task → t.state = TaskRunning ∧ t.«at» = start.place ∧
      (t.wait = "" ∨ t.wait = WaitAgent) ∧ (stepAt t start.place).1.phase ≠ Merging) :
    CK { s := (Workflow.awaitAgent s at_ start).1, effects := (Workflow.awaitAgent s at_ start).2, «at» := at_ } := by
  have h0 := CK.of_contract h [] at_
  have hfacts : ∀ ti, taskIndex s.tasks start.task = (ti, true) →
      s.tasks.getD ti default ∈ s.tasks ∧ (s.tasks.getD ti default).id = start.task := by
    intro ti hti
    have hf : (taskIndex s.tasks start.task).2 = true := by rw [hti]
    have h1 := (C5Frames.taskIndex_found hf).2
    rw [hti] at h1
    exact h1
  by_cases hbk : ∃ ti, taskIndex s.tasks start.task = (ti, true) ∧ (s.tasks.getD ti default).wait = WaitAgent
  · obtain ⟨ti, hti, hw⟩ := hbk
    obtain ⟨hm, hid⟩ := hfacts ti hti
    have hr := (hg _ hm hid).1
    have hA : Workflow.awaitAgent s at_ start = (s, []) := awaitAgent_backed s at_ start fun ti' hti' => by
      have e : ti' = ti := by
        rw [hti] at hti'
        exact (Prod.mk.inj hti').1.symm
      subst e
      obtain ⟨j, hj, -, hwid, hwp, hep, hwg, hst⟩ := h.backed _ hm hr hw
      exact ⟨_, getD_mem hj, hwg, hwid, hwp, hep, (staleWait_eq _ _).symm.trans hst⟩
    rw [hA]
    exact h0
  · have hnw : ∀ ti, taskIndex s.tasks start.task = (ti, true) → (s.tasks.getD ti default).wait ≠ WaitAgent :=
      fun ti hti hw => hbk ⟨ti, hti, hw⟩
    rcases AwaitAgentRepeat.awaitAgent_cases s at_ start with he | ⟨ti, step, hT, -, -, he⟩ |
        ⟨ti, step, since, hT, hF, he⟩ <;> rw [he]
    · exact h0
    · obtain ⟨hm, hid⟩ := hfacts ti hT.1
      have hidle : (s.tasks.getD ti default).wait = "" := by
        rcases (hg _ hm hid).2.2.1 with e | e
        · exact e
        · exact absurd e (hnw ti hT.1)
      have hX : CK (AwaitAgentRepeat.owes s at_ start ti step) := by
        unfold AwaitAgentRepeat.owes
        refine CK.enterReady h0 ⟨fun u hu hid' _ => ?_, ?_⟩
        · rw [eq_of_id h.ids hu hm hid']
          exact hidle
        · dsimp only
          rw [DoneOnly.getD_taskIndex_of_mem h.ids hm]
      exact CK.same hX rfl rfl rfl rfl rfl rfl rfl rfl
    · obtain ⟨hm, hid⟩ := hfacts ti hT.1
      have hnw' := hnw ti hT.1
      obtain ⟨-, hst, hat, -, -, -, hcl⟩ := hT
      have hbusy : startBusy s (s.tasks.getD ti default) step start.claim = true := by
        unfold AwaitAgentRepeat.Free at hF
        exact Bool.not_eq_false _ |>.mp hF
      obtain ⟨b1, b2, b3, b4, -⟩ := (startBusy_iff _ _ _ _).mpr hbusy
      have hX : CK (AwaitAgentRepeat.held s at_ start ti step since) := by
        unfold AwaitAgentRepeat.held
        refine CK.waitAgent (CK.forgetRunningAgent (CK.mootOwed h0)) ⟨?_, ?_, ?_, ?_, ?_, b1, b2, b3, b4, ?_⟩
        · rw [(held_fields _ _ _ _).1]
          exact hm
        · intro u hu hid' hrw
          rw [(held_fields _ _ _ _).1] at hu
          rw [eq_of_id h.ids hu hm hid'] at hrw
          exact hnw' hrw.2
        · simp only [hat, hst]
        · simp only [hat, hst]
        · rw [hat, ← hcl]
          exact claimOf_congr (held_fields { s, effects := [], «at» := at_ } _ _ _).2.symm rfl rfl
        · exact forget_none (CK.mootOwed h0) _
      exact CK.same hX rfl rfl rfl rfl rfl rfl rfl rfl

/-- info: 'Workflow.NoObsoleteHold.found_of_valid' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms found_of_valid
/-- info: 'Workflow.NoObsoleteHold.not_fits_of_invalid' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms not_fits_of_invalid
/-- info: 'Workflow.NoObsoleteHold.CK.release' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms CK.release
/-- info: 'Workflow.NoObsoleteHold.enterReadyPre_put' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms enterReadyPre_put
/-- info: 'Workflow.NoObsoleteHold.ckOut_bind_fst' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms ckOut_bind_fst
/-- info: 'Workflow.NoObsoleteHold.ckOut_pure' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms ckOut_pure
/-- info: 'Workflow.NoObsoleteHold.CK.agentAvailable' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms CK.agentAvailable
/-- info: 'Workflow.NoObsoleteHold.pass_some' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms pass_some
/-- info: 'Workflow.NoObsoleteHold.awaitAgent_backed' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms awaitAgent_backed
/-- info: 'Workflow.NoObsoleteHold.held_fields' depends on axioms: [propext, Quot.sound] -/
#guard_msgs in #print axioms held_fields
/-- info: 'Workflow.NoObsoleteHold.CK.awaitAgent' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms CK.awaitAgent

end Workflow.NoObsoleteHold
