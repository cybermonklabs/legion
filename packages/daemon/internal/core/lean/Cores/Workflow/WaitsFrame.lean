import Cores.Workflow.ProofsSettle

/-!
# A wait for an attestation comes from the input (INFRA-6532 S4)

The gate of a pass is the one write of `WaitAttestation` (`passAttested`'s hold, `waitAttestation`): every other write
of a task — a hold of its start, a wait for its agent, a merge taken, a ready entry, an entry — leaves the task's wait
as it found it, or waiting for its agent. `WaitsIn l0 l` says that of a whole list: a task of `l` that runs and waits
for its attestation stands, with its id, place and wait, in `l0`.

`moveOn_wait` reads that back for one move: a move on leaves its task waiting for its attestation only where the gate
held it, and then at the place it stood at, with its line kept. C5 reads that to place the moves of each round of the
attestation settle, the sign-off pass and then the pass (`Ok.settleAttestations`, `Ok.settleSignOffs`).

This module adds lemmas only; it changes no statement. Its `WaitIn`, `WaitsIn` and the step lemmas
`waits_holdsStart`, `waits_waitAgent`, `waits_takeMerge`, `waits_enterReady`, `waits_enterMember`,
`waits_enterMembers`, `waits_enterGroup` and `waits_enter` generalise `C5Reach`'s `WaitOK`, `Waits` and its lemmas of
the same names, whose source is a report's own task; `C5Reach` keeps its copies, which a cleanup makes corollaries
once the lines that edit it merge.
-/

namespace Workflow.WaitsFrame

open SettleFrame

/-- `T` runs and waits for its attestation only where a task of `l0` stands at its id, waiting so. -/
def WaitIn (l0 : List Task) (T : Task) : Prop :=
  T.state = TaskRunning → T.wait = WaitAttestation → ∃ t0 ∈ l0, t0.id = T.id ∧ t0.wait = WaitAttestation

/-- Every task of `l` that runs and waits for its attestation is `WaitIn l0`. -/
def WaitsIn (l0 l : List Task) : Prop := ∀ T ∈ l, WaitIn l0 T

variable {l0 : List Task}

theorem WaitIn.of_wait {T : Task} (hw : T.wait ≠ WaitAttestation) : WaitIn l0 T := fun _ h => absurd h hw

theorem WaitIn.of_state {T : Task} (hs : T.state ≠ TaskRunning) : WaitIn l0 T := fun h => absurd h hs

theorem WaitIn.fields {t u : Task} (h : WaitIn l0 t) (h1 : u.id = t.id) (h3 : u.state = t.state)
    (h4 : u.wait = t.wait) : WaitIn l0 u := by
  intro hs hw
  rw [h3] at hs
  rw [h4] at hw
  rw [h1]
  exact h hs hw

theorem waitIn_default : WaitIn l0 (default : Task) := WaitIn.of_state (by decide)

theorem WaitsIn.refl (l : List Task) : WaitsIn l l := fun T hT _ hw => ⟨T, hT, rfl, hw⟩

theorem WaitsIn.getD {l : List Task} (h : WaitsIn l0 l) (i : Nat) : WaitIn l0 (l.getD i default) := by
  rw [List.getD_eq_getElem?_getD]
  cases hi : l[i]? with
  | none => exact waitIn_default
  | some T => exact h T (List.mem_of_getElem? hi)

theorem WaitsIn.set {l : List Task} {i : Nat} {u : Task} (h : WaitsIn l0 l) (hu : WaitIn l0 u) :
    WaitsIn l0 (l.set i u) := by
  intro T hT
  rcases List.mem_or_eq_of_mem_set hT with hT | rfl
  · exact h T hT
  · exact hu

/-- The tasks of `b` are `a`'s, or made done. -/
theorem WaitsIn.whole {a b : Stepping} (h : WaitsIn l0 a.s.tasks) (hW : Whole a b) : WaitsIn l0 b.s.tasks := by
  intro T hT
  obtain ⟨j, hj, rfl⟩ := List.getElem_of_mem hT
  have hl : j < a.s.tasks.length := by rw [← hW.1.length]; exact hj
  have hd := hW.2 j
  simp only [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hj, List.getElem?_eq_getElem hl,
    Option.getD_some] at hd
  rcases hd with h0 | ⟨-, h0⟩
  · rw [h0]; exact h _ (List.getElem_mem hl)
  · rw [h0]; exact WaitIn.of_state (by dsimp only; decide)

theorem getD_mem {α : Type} [Inhabited α] {l : List α} {i : Nat} (h : i < l.length) : l.getD i default ∈ l := by
  rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem h]
  exact List.getElem_mem h

theorem emit_tasks (st : Stepping) (f : Effect) : (emit st f).2.s.tasks = st.s.tasks := rfl

theorem tellEnded_tasks (st : Stepping) (n : Notice) : (tellEnded st n).s.tasks = st.s.tasks :=
  (same_tellEnded st n).1

theorem mootOwed_tasks' (st : Stepping) (m : Owed → Bool) (by_ : Core.Withdrawal) :
    (mootOwed st m by_).s.tasks = st.s.tasks := (same_mootOwed st m by_).1

theorem owe_tasks (st : Stepping) (k : EffectKind) (o : Owe) : (owe st k o).s.tasks = st.s.tasks :=
  (same_owe st k o).1

theorem forget_tasks (st : Stepping) (task : String) : (forgetRunningAgent st task).s.tasks = st.s.tasks :=
  (same_forgetRunningAgent st task).1

theorem remember_tasks (st : Stepping) (t : Task) (step : LineStep) (claim : String) :
    (rememberRunningAgent st t step claim).s.tasks = st.s.tasks :=
  (same_rememberRunningAgent st t step claim).1

theorem mootAgentMember_tasks' (st : Stepping) (task : String) (place : Int64) (by_ : Core.Withdrawal) :
    (mootAgentMember st task place by_).s.tasks = st.s.tasks := (same_mootAgentMember st task place by_).1

theorem waitMember_tasks (st : Stepping) (t : Task) (place : Int64) (step : LineStep) (start : Owe)
    (since : Core.Time) : (waitMember st t place step start since).s.tasks = st.s.tasks :=
  (same_waitMember st t place step start since).1

theorem mootAgentTask_tasks' (st : Stepping) (task : String) (by_ : Core.Withdrawal) :
    (mootAgentTask st task by_).s.tasks = st.s.tasks := (same_mootAgentTask st task by_).1

theorem doneState_ne' (s' : State) (t : Task) : doneState s' t ≠ TaskRunning := by
  unfold doneState
  split <;> decide

set_option hygiene false in
/-- Closes a `WaitIn` goal of a task the step helpers write. -/
macro "waitin" : tactic => `(tactic| first
  | assumption
  | exact WaitIn.of_state (by dsimp only; decide)
  | exact WaitIn.of_wait (by dsimp only; decide)
  | exact WaitIn.fields (by assumption) rfl rfl rfl
  | exact WaitIn.fields (WaitsIn.getD (by assumption) _) rfl rfl rfl
  | exact WaitIn.of_state (by dsimp only; exact doneState_ne' _ _)
  | exact WaitsIn.getD (by assumption) _)

set_option hygiene false in
/-- Closes a `WaitsIn` goal on a list the step helpers build from a `WaitsIn` list. -/
macro "waitsin_close" : tactic => `(tactic| (
  (try simp only [emit_tasks, tellEnded_tasks, mootOwed_tasks', owe_tasks, forget_tasks, remember_tasks,
    mootAgentTask_tasks', putTask])
  repeat (first
    | assumption
    | (apply WaitsIn.set (by assumption); waitin)
    | (apply WaitsIn.set; waitin))))

/-- The hold of a start (`holdsStart`: the terminal wait of the default task on its child inputs, or the ordinary wait
on the open children, each through `awaitChildren`) writes the entered task awaiting its children, which runs no step;
a start it does not hold writes nothing. -/
theorem waits_holdsStart {x : Stepping} {t : Task} {mb : Bool} {c : Handoff} {n : Notice} {reason : String}
    (h : WaitsIn l0 x.s.tasks) (ht : WaitIn l0 t) : WaitsIn l0 (holdsStart x t mb c reason n).2.s.tasks := by
  unfold holdsStart awaitChildren
  dsimp only [Id.run, pure, bind]
  repeat' split
  all_goals waitsin_close

theorem waits_waitAgent {x : Stepping} {t : Task} {step : LineStep} {start : Owe} {since : Core.Time}
    (h : WaitsIn l0 x.s.tasks) : WaitsIn l0 (waitAgent x t step start since).s.tasks := by
  unfold waitAgent
  dsimp only [Id.run, pure, bind]
  waitsin_close

set_option maxHeartbeats 1000000 in
theorem waits_takeMerge {x : Stepping} {t : Task} {step : LineStep} {claim : String} {n : Notice}
    (h : WaitsIn l0 x.s.tasks) : WaitsIn l0 (takeMerge x t step claim n).s.tasks := by
  unfold takeMerge
  dsimp only [Id.run, pure, bind]
  waitsin_close

set_option backward.split false in
set_option maxHeartbeats 1000000 in
theorem waits_enterReady {x : Stepping} {t : Task} {step : LineStep} {claim reason : String} {mb fromAgent : Bool}
    {c : Handoff} {n : Notice} {failed : FailedInput} (h : WaitsIn l0 x.s.tasks) :
    WaitsIn l0 (enterReady x t step claim mb c reason n fromAgent failed).s.tasks := by
  unfold enterReady
  dsimp only [Id.run, pure, bind]
  repeat' split
  all_goals (try simp only [emit_tasks, tellEnded_tasks, mootOwed_tasks', owe_tasks, remember_tasks,
    mootAgentTask_tasks'])
  all_goals first
    | exact h
    | exact waits_takeMerge (by (try simp only [mootOwed_tasks', mootAgentTask_tasks']); exact h)

set_option backward.split false in
theorem waits_enterMember {x : Stepping} {t : Task} {p : Int64} {mb : Bool} {c : Handoff} {reason : String}
    {told : Notice} {fa : Bool} {fd : FailedInput} (h : WaitsIn l0 x.s.tasks) :
    WaitsIn l0 (enterMember x t p mb c reason told fa fd).s.tasks := by
  unfold enterMember
  dsimp only [Id.run, pure, bind]
  repeat' split
  all_goals (try simp only [emit_tasks, tellEnded_tasks, waitMember_tasks, mootOwed_tasks'])
  all_goals first
    | exact h
    | exact waits_enterReady h

theorem waits_enterMembers {t : Task} {mb : Bool} {c : Handoff} {reason : String} :
    ∀ (ps : List Int64) (x : Stepping) (told : Notice), WaitsIn l0 x.s.tasks →
      WaitsIn l0 (enterMembers x t mb c reason ps told).s.tasks
  | [], _, _, h => h
  | _ :: ps, _, _, h => by
    simp only [enterMembers]
    exact waits_enterMembers ps _ default (waits_enterMember h)

/-- A group's entry writes its task's group record only, and starts its members. -/
theorem waits_enterGroup {x : Stepping} {t : Task} {mb : Bool} {c : Handoff} {reason : String} {n : Notice}
    (h : WaitsIn l0 x.s.tasks) (ht : WaitIn l0 t) : WaitsIn l0 (enterGroup x t mb c reason n).s.tasks := by
  unfold enterGroup
  dsimp only
  refine waits_enterMembers _ _ _ ?_
  rw [mootAgentTask_tasks']
  exact h.set (WaitIn.fields ht rfl rfl rfl)

/-- A pass's record that changes nothing found the task waiting for nothing. -/
theorem passRecorded_unchanged {st : Stepping} {j : Nat} (h : (passRecorded st j).2 = false) :
    (st.s.tasks.getD j default).wait = "" := by
  unfold passRecorded at h
  dsimp only at h
  split at h
  · split at h <;> simp at h
  · simpa using h

/-- The gate that lets a task through leaves its wait empty: where it reads the merge, it empties the wait the merge
left; else it empties the wait where the record changed the task, and the record changes nothing only of a task that
waits for nothing (`passGate_eq`). -/
theorem passGate_wait_unheld {st : Stepping} {j : Nat} {ls : Bool} {t : Task} {ch : Bool}
    (hj : j < st.s.tasks.length) (hstw : ch = false → (st.s.tasks.getD j default).wait = "")
    (h : (passGate st j ls t ch).1 = false) : ((passGate st j ls t ch).2.s.tasks.getD j default).wait = "" := by
  have hW := whole_mergeAttested { st with s.tasks := putTask st.s.tasks j t } j
  have hMl : j < (mergeAttested { st with s.tasks := putTask st.s.tasks j t } j).2.s.tasks.length := by
    rw [hW.1.length]; simpa [putTask] using hj
  rw [passGate_eq] at h ⊢
  generalize hM : mergeAttested { st with s.tasks := putTask st.s.tasks j t } j = M at h hMl ⊢
  by_cases c1 : (st.s.attests && merges t && ls && decide (t.«at» < Int64.ofNat t.line.length)) = true
  · rw [if_pos c1] at h ⊢
    by_cases c2 : (!M.1) = true
    · rw [if_pos c2] at h
      exact absurd h (by simp)
    · rw [if_neg c2] at h ⊢
      by_cases c3 : ((M.2.s.tasks.getD j default).wait != "") = true
      · rw [if_pos c3]
        show ((putTask M.2.s.tasks j { M.2.s.tasks.getD j default with wait := "" }).getD j default).wait = ""
        simp only [putTask]
        rw [getD_set_self hMl]
      · rw [if_neg c3]
        simpa using c3
  · rw [if_neg c1] at h ⊢
    by_cases c4 : ch = true
    · rw [if_pos c4]
      show ((putTask st.s.tasks j { t with wait := "" }).getD j default).wait = ""
      simp only [putTask]
      rw [getD_set_self hj]
    · rw [if_neg c4]
      exact hstw (by simpa using c4)

/-- **The gate that lets a task through leaves its wait empty**, whatever the task waited for (`passAttested`, through
`passGate_wait_unheld`). -/
theorem passAttested_wait_unheld {st : Stepping} {j : Nat} (hj : j < st.s.tasks.length)
    (h : (passAttested st j).1 = false) : ((passAttested st j).2.s.tasks.getD j default).wait = "" := by
  rw [passAttested_eq, recordThen_eq] at h ⊢
  exact passGate_wait_unheld hj passRecorded_unchanged h

set_option maxHeartbeats 1000000 in
/-- **An entry leaves no task waiting for an attestation that did not wait so already**: a hold of the start, a wait
for the agent, a merge taken and a ready entry each leave the task's wait as they found it, or waiting for its agent. -/
theorem waits_enter {x : Stepping} {t : Task} {mb : Bool} {c : Handoff} {reason : String} {n : Notice}
    (h : WaitsIn l0 x.s.tasks) (ht : WaitIn l0 t) : WaitsIn l0 (enter x t mb c reason n).s.tasks := by
  have h1 : WaitsIn l0 (holdsStart (clearSignOff (forgetRunningAgent x t.id) t) t mb c reason n).2.s.tasks :=
    waits_holdsStart (by rw [clearSignOff_tasks, forget_tasks]; exact h) ht
  unfold enter
  simp only []
  generalize holdsStart (clearSignOff (forgetRunningAgent x t.id) t) t mb c reason n = q at h1 ⊢
  obtain ⟨b, st'⟩ := q
  cases b <;> dsimp only [Id.run, pure, bind] at h1 ⊢
  · simp only [Bool.false_eq_true, ↓reduceIte]
    repeat' split
    all_goals (try simp only [tellEnded_tasks])
    all_goals first
      | with_reducible exact h1
      | with_reducible exact waits_waitAgent (by (try simp only [mootOwed_tasks']); exact h1)
      | with_reducible exact waits_enterReady h1
      | exact waits_enterGroup h1 ht
  · simp only [↓reduceIte]
    exact h1

/-- **A move on leaves its task waiting for its attestation only where the merge's gate held it**: the gate is the one
write of `WaitAttestation` (`waits_enter`), and a gate that lets the task through empties its wait. -/
theorem moveOn_wait {x : Stepping} {j : Nat} {c : Handoff} {n : Notice} {w : StepRecord}
    (hj : j < x.s.tasks.length) (hN : (x.s.tasks.map (·.id)).Nodup)
    (hrun : ((moveOn x j c n w).s.tasks.getD j default).state = TaskRunning)
    (hw : ((moveOn x j c n w).s.tasks.getD j default).wait = WaitAttestation) : (passAttested x j).1 = true := by
  cases hp' : (passAttested x j).1
  · exfalso
    have hF := (passAttested_frame x j).1
    have hlt : j < (passAttested x j).2.s.tasks.length := by rw [hF.1.length]; exact hj
    have hNp : ((passAttested x j).2.s.tasks.map (·.id)).Nodup := by rw [hF.1.2.2.1]; exact hN
    have hwp : ((passAttested x j).2.s.tasks.getD j default).wait = "" := passAttested_wait_unheld hj hp'
    have hW : WaitsIn (passAttested x j).2.s.tasks (moveOn x j c n w).s.tasks := by
      unfold moveOn
      dsimp only [Id.run, pure, bind]
      generalize hq : passAttested x j = q at hp'
      obtain ⟨held, st1⟩ := q
      dsimp only at hp' ⊢
      subst hp'
      simp only [Bool.false_eq_true, ↓reduceIte]
      have hJ : WaitIn st1.s.tasks (st1.s.tasks.getD j default) := (WaitsIn.refl st1.s.tasks).getD j
      have hM : WaitsIn st1.s.tasks
          (mootOwed st1 (fun o => o.task == (st1.s.tasks.getD j default).id &&
            o.place == (st1.s.tasks.getD j default).«at») Core.NoLongerWanted).s.tasks := by
        rw [mootOwed_tasks']; exact WaitsIn.refl _
      split
      · simp only [emit_tasks, tellEnded_tasks, forget_tasks, putTask]
        exact hM.set (WaitIn.of_state (by dsimp only; exact doneState_ne' _ _))
      · simp only [emit_tasks]
        refine waits_enter ?_ (WaitIn.fields hJ rfl rfl rfl)
        simp only [putTask]
        exact hM.set (WaitIn.fields hJ rfl rfl rfl)
    have hlen : (moveOn x j c n w).s.tasks.length = x.s.tasks.length :=
      (SettleFrame.moveOn_frame x j c n w hj hN).1.1.length
    obtain ⟨t0, ht0, hid, hw0'⟩ := hW _ (getD_mem (by rw [hlen]; exact hj)) hrun hw
    have hids : (moveOn x j c n w).s.tasks.map (·.id) = (passAttested x j).2.s.tasks.map (·.id) := by
      rw [(SettleFrame.moveOn_frame x j c n w hj hN).1.1.2.2.1, hF.1.2.2.1]
    have hidj : ((moveOn x j c n w).s.tasks.getD j default).id =
        ((passAttested x j).2.s.tasks.getD j default).id := getD_id hids j
    obtain ⟨k, hk, hk'⟩ := List.getElem_of_mem ht0
    have hgk : (passAttested x j).2.s.tasks.getD k default = t0 := by
      rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hk, Option.getD_some, hk']
    have hkj : k = j := by
      have h1 := taskIndex_nodup hNp hk
      have h2 := taskIndex_nodup hNp hlt
      have he : ((passAttested x j).2.s.tasks.getD k default).id =
          ((passAttested x j).2.s.tasks.getD j default).id := by rw [hgk, hid, hidj]
      rw [he, h2] at h1
      exact (Prod.mk.inj h1).1.symm
    rw [hkj] at hgk
    rw [← hgk, hwp] at hw0'
    exact absurd hw0' (by decide)
  · rfl

end Workflow.WaitsFrame
