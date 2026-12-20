import Cores.Workflow.NoObsoleteHoldContractFns

/-!
# The loader's contract through a move's entry, and the moves

`enter`, `enterReady`, `moveOn`, the returns and the review round keep `CK` (`NoObsoleteHoldContractWalk.lean`), under
what their callers give them: an entered task waits for nothing where it runs (`EnterPre`), and a task moved on or
returned stands at a step whose work stands (`MoveStands`), which is what the merge's gate or the return of failed
inputs reads where it holds the task for its attestation. A task leaving its place first moots the starts still owed
to it there (`leftFrom`, LEGION 2026-12-19 04:37:14Z), which writes no task, row or held start.
-/

namespace Workflow.NoObsoleteHold

open SettleAttest DoneOnly

set_option linter.unusedSimpArgs false

/-- What `enterReady` asks of the task it enters: running, it waits for nothing; it is the task of its id. -/
structure EnterReadyPre (x : Stepping) (t : Task) : Prop where
  idle : ∀ u ∈ x.s.tasks, u.id = t.id → u.state = TaskRunning → u.wait = ""
  shape : shape t = shape (x.s.tasks.getD (taskIndex x.s.tasks t.id).1 default)

theorem EnterReadyPre.notWaiting {x : Stepping} {t : Task} (h : EnterReadyPre x t) : NotWaiting x.s.tasks t.id :=
  fun u hu hid hw => absurd ((h.idle u hu hid hw.1).symm.trans hw.2) (by decide)

theorem rowOf_mem {rows : List Row} {id : String} {p : Int64} {r : String} (h : (rowOf rows id p r).2 = true) :
    (rowOf rows id p r).1 ∈ rows := by
  rw [rowOf_find] at h ⊢
  cases hf : rows.find? (fun x => x.task == id && x.place == p && x.role == r) with
  | none => rw [hf] at h; simp at h
  | some y => exact List.mem_of_find?_eq_some hf

theorem enteredRow_blank (s : State) (t : Task) (step : LineStep) :
    (enteredRow s t step).1.commit = "" ∧ (enteredRow s t step).1.record = "" := by
  unfold enteredRow
  generalize rowOf s.rows t.id t.«at» step.role = p
  obtain ⟨found, kept⟩ := p
  dsimp only
  have hbind : ∀ (x : Id ReviewRead) (f : ReviewRead → Id (Row × Bool)), (x >>= f) = f x := fun _ _ => rfl
  cases kept
  all_goals
    simp only [Bool.false_eq_true, ↓reduceIte, Id.run_bind, Id.run_pure, hbind]
    repeat' split
    all_goals exact ⟨rfl, rfl⟩

/-- The row an entry writes names no commit or record, and is of a task that waits for no attestation. -/
theorem rowW_entered {X : Stepping} {s : State} {t : Task} {step : LineStep}
    (ht : ∀ u ∈ X.s.tasks, u.id = t.id → u.state = TaskRunning → u.wait = "") : RowW X (enteredRow s t step).1 := by
  obtain ⟨hc, hr⟩ := enteredRow_blank s t step
  refine ⟨fun h => ?_, Or.inr fun u hu hid hw => ?_⟩
  · rcases h with h | h
    · exact absurd hc h
    · exact absurd hr h
  · rw [enteredRow_task] at hid
    exact absurd ((ht u hu hid hw.1).symm.trans hw.2) (by decide)

/-- A row of the record with its decision cleared, of a task that waits for no attestation. -/
theorem rowW_reset {x : Stepping} (h : CK x) {id : String} {p : Int64} {r : String} {d : ReviewDecision}
    (hf : (rowOf x.s.rows id p r).2 = true) (ht : ∀ u ∈ x.s.tasks, u.id = id → u.state = TaskRunning → u.wait = "") :
    RowW x { (rowOf x.s.rows id p r).1 with decision := d } := by
  refine ⟨fun hc => h.completed (rowOf x.s.rows id p r).1 (rowOf_mem hf) hc, Or.inr fun u hu hid hw => ?_⟩
  have hk := (rowOf_key hf).1
  exact absurd ((ht u hu (hid.trans hk) hw.1).symm.trans hw.2) (by decide)

theorem and3_left {a b c : Bool} (h : (a && b && c) = true) : a = true := by
  simp only [Bool.and_eq_true] at h
  exact h.1.1

/-- The tasks of a stepping the functions that write no task leave, as the input's. -/
macro "tasks_norm" : tactic => `(tactic| simp only [SettleFrame.mootOwed_tasks, SettleFrame.mootAgentTask_tasks,
  SettleFrame.forgetRunningAgent_tasks, SettleFrame.leftFrom_tasks, C5Reach.owe_tasks, C5Reach.emit_tasks,
  C5Reach.tellEnded_tasks, C5Reach.remember_tasks])

theorem CK.enterReady {x : Stepping} {t : Task} {step : LineStep} {claim reason : String}
    {movedBack fromAgent : Bool} {carried : Handoff} {ended : Notice} {failed : FailedInput} (h : CK x)
    (hp : EnterReadyPre x t) :
    CK (Workflow.enterReady x t step claim movedBack carried reason ended fromAgent failed) := by
  ok_unfold [Workflow.enterReady]
  repeat' ck_step
  all_goals first
    | exact hp.notWaiting
    | (tasks_norm; exact hp.notWaiting)
    | (tasks_norm; exact hp.shape)
    | (refine rowW_entered ?_; tasks_norm; exact hp.idle)
    | exact rowW_reset (by assumption) (and3_left (by assumption)) hp.idle
    | exact CK.mootAgentTask (by assumption) hp.notWaiting
    | (tasks_norm; exact hp.idle)
    | fail "CK.enterReady: a side goal no alternative closes"

/-- What `enter` asks of the task it enters: a task of its id, waiting for nothing where it runs. -/
structure EnterPre (x : Stepping) (id : String) : Prop where
  found : (taskIndex x.s.tasks id).2 = true
  idle : ∀ u ∈ x.s.tasks, u.id = id → u.state = TaskRunning → u.wait = ""

theorem ok_of_claim {s : State} {t : Task} {p : Int64} (h : claimOf s t p ≠ "") : (stepAt t p).2 = true := by
  cases hc : (stepAt t p).2
  · have e : stepAt t p = (default, false) := by
      unfold stepAt at hc ⊢
      split
      · rfl
      · rename_i hs; simp [hs] at hc
    unfold claimOf at h
    rw [e] at h
    dsimp only at h
    rw [ite_eq_right (by intro hh; simp only [Bool.and_eq_true] at hh; exact absurd hh.1 (by decide))] at h
    exact absurd rfl h
  · rfl

theorem forget_fields (x : Stepping) (id : String) :
    (Workflow.forgetRunningAgent x id).s.tasks = x.s.tasks ∧
    (Workflow.forgetRunningAgent x id).s.ownArchitect = x.s.ownArchitect ∧
    (Workflow.forgetRunningAgent x id).s.attests = x.s.attests ∧
    (Workflow.forgetRunningAgent x id).s.rows = x.s.rows ∧
    (Workflow.forgetRunningAgent x id).s.generation = x.s.generation := by
  rw [forgetRunningAgent_spec]
  exact ⟨rfl, rfl, rfl, rfl, rfl⟩

/-- The task `enter` reads, of the id it enters. -/
abbrev entered (x : Stepping) (id : String) : Task :=
  (Workflow.forgetRunningAgent x id).s.tasks.getD (taskIndex (Workflow.forgetRunningAgent x id).s.tasks id).1 default

theorem entered_facts {x : Stepping} {id : String} (_h : CK x) (hp : EnterPre x id) :
    entered x id ∈ x.s.tasks ∧ (entered x id).id = id ∧
      x.s.tasks.getD (taskIndex x.s.tasks (entered x id).id).1 default = entered x id := by
  obtain ⟨e1, -⟩ := forget_fields x id
  unfold entered
  rw [e1]
  have hlt := SettleFrame.taskIndex_bound hp.found
  have hid := SettleFrame.taskIndex_found hp.found
  refine ⟨getD_mem_task hlt, hid, ?_⟩
  rw [hid]

theorem enter_readyPre {x : Stepping} {id : String} (h : CK x) (hp : EnterPre x id) :
    EnterReadyPre (Workflow.forgetRunningAgent x id) (entered x id) := by
  obtain ⟨hm, hid, hg⟩ := entered_facts h hp
  obtain ⟨e1, -⟩ := forget_fields x id
  refine ⟨?_, ?_⟩
  · rw [e1, hid]; exact hp.idle
  · rw [e1, hg]

theorem enter_waitPre {x X : Stepping} {id : String} {start : Owe} (h : CK x) (hp : EnterPre x id)
    (ht : X.s.tasks = x.s.tasks) (ha : X.s.ownArchitect = x.s.ownArchitect)
    (hra : X.s.runningAgents = (Workflow.forgetRunningAgent x id).s.runningAgents)
    (hc : start.claim = claimOf (Workflow.forgetRunningAgent x id).s (entered x id) (entered x id).«at»)
    (hb : agentBusy (Workflow.forgetRunningAgent x id).s (entered x id) (stepAt (entered x id) (entered x id).«at»).1
      (claimOf (Workflow.forgetRunningAgent x id).s (entered x id) (entered x id).«at») = true) :
    WaitAgentPre X (entered x id) (stepAt (entered x id) (entered x id).«at»).1 start := by
  obtain ⟨hm, hid, -⟩ := entered_facts h hp
  obtain ⟨-, e2, -⟩ := forget_fields x id
  obtain ⟨b1, b2, b3, b4, -⟩ := (agentBusy_iff _ _ _ _).mpr hb
  refine ⟨by rw [ht]; exact hm, ?_, rfl, ok_of_claim b2, ?_, b1, by rw [hc]; exact b2, b3, b4, ?_⟩
  · rw [ht, hid]
    intro u hu hu' hw
    exact absurd ((hp.idle u hu hu' hw.1).symm.trans hw.2) (by decide)
  · rw [hc]
    exact claimOf_congr (by rw [ha, e2]) rfl rfl
  · rw [hra, hid]
    exact forget_none h id

theorem CK.enter {x : Stepping} {t : Task} {mb : Bool} {c : Handoff} {reason : String} {n : Notice} (h : CK x)
    (hp : EnterPre x t.id) : CK (Workflow.enter x t mb c reason n) := by
  have hF : CK (Workflow.forgetRunningAgent x t.id) := CK.forgetRunningAgent h
  obtain ⟨hm, hid, -⟩ := entered_facts h hp
  obtain ⟨e1, e2, -, -, -⟩ := forget_fields x t.id
  ok_unfold [Workflow.enter]
  repeat' ck_step
  all_goals first
    | exact enter_readyPre h hp
    | (refine rowW_entered ?_; rw [hid, e1]; exact hp.idle)
    | (refine enter_waitPre h hp ?_ ?_ ?_ ?_ ?_
       · rw [SettleFrame.mootOwed_tasks]; split <;> exact e1
       · rw [mootOwed_eq]; split <;> exact e2
       · rw [mootOwed_eq]; split <;> rfl
       · rfl
       · assumption)

/-- A task's leaving of its place writes only the owed starts and their moots. -/
theorem CK.leftFrom {x : Stepping} {t : Task} {d : Int64} (h : CK x) : CK (Workflow.leftFrom x t d) := by
  unfold Workflow.leftFrom
  split
  · exact CK.mootOwed h
  · exact h

/-! ## A move on -/

/-- What a move on or a return asks of the task it moves: running, its step's work stands. The merge's gate, and the
return of the failed inputs, hold it for its attestation there. -/
def MoveStands (x : Stepping) (ti : Nat) : Prop :=
  (x.s.tasks.getD ti default).state = TaskRunning → WorkStandsDoc x.s (x.s.tasks.getD ti default)

/-- The pass a move records writes the task's passed head, whether that head is on main, and its joined head. -/
theorem passRecorded_form (st : Stepping) (ti : Nat) :
    ∃ ph pm jh, (SettleFrame.passRecorded st ti).1 =
      { st.s.tasks.getD ti default with passedHead := ph, passedHeadOnMain := pm, joinedHead := jh } := by
  unfold SettleFrame.passRecorded
  dsimp only
  split
  · split <;> split <;> split <;> exact ⟨_, _, _, rfl⟩
  · exact ⟨(st.s.tasks.getD ti default).passedHead, (st.s.tasks.getD ti default).passedHeadOnMain,
      (st.s.tasks.getD ti default).joinedHead, rfl⟩

theorem getD_set_self' {l : List Task} {i : Nat} {T : Task} (hi : i < l.length) : (l.set i T).getD i default = T := by
  rw [List.getD_eq_getElem?_getD, List.getElem?_set_self hi, Option.getD_some]

theorem stands_congr {s : State} {t u : Task} (hi : t.id = u.id) (ha : t.«at» = u.«at») (hl : t.line = u.line)
    (h : WorkStandsDoc s t) : WorkStandsDoc s u := by
  unfold WorkStandsDoc stepRow at *
  rw [← hi, ← ha, ← stepAt_congr hl]
  exact h

theorem CK.passAttested {x : Stepping} {ti : Nat} (h : CK x) (hm : MoveStands x ti) (hti : ti < x.s.tasks.length) :
    CK (Workflow.passAttested x ti).2 := by
  obtain ⟨ph, pm, jh, hrec⟩ := passRecorded_form x ti
  rw [SettleFrame.passAttested_eq, SettleFrame.recordThen_eq, SettleFrame.passGate_eq, hrec]
  unfold MoveStands at hm
  generalize hU : x.s.tasks.getD ti default = U at hm hrec ⊢
  have hUm : U ∈ x.s.tasks := hU ▸ getD_mem_task hti
  have hP : CK { x with
      s.tasks := putTask x.s.tasks ti { U with passedHead := ph, passedHeadOnMain := pm, joinedHead := jh } } :=
    CK.put h rfl rfl rfl rfl rfl rfl rfl rfl fun hck hi => by
      have := TaskW.same (i := ti) (T := { U with passedHead := ph, passedHeadOnMain := pm, joinedHead := jh })
        hck hi
      rw [hU] at this
      exact this rfl rfl rfl rfl rfl rfl rfl rfl
  generalize hY : { x with
      s.tasks := putTask x.s.tasks ti { U with passedHead := ph, passedHeadOnMain := pm, joinedHead := jh } } = Y at hP
  have hYt : Y.s.tasks.getD ti default = { U with passedHead := ph, passedHeadOnMain := pm, joinedHead := jh } := by
    rw [← hY]; exact getD_set_self' hti
  have hYl : ti < Y.s.tasks.length := by rw [← hY]; simpa [putTask] using hti
  have hYa : Y.s.attests = x.s.attests := by rw [← hY]
  have hYr : Y.s.rows = x.s.rows := by rw [← hY]
  have hM : CK (Workflow.mergeAttested Y ti).2 := CK.mergeAttested hP
  have hW := SettleFrame.whole_mergeAttested Y ti
  have hMa : (Workflow.mergeAttested Y ti).2.s.attests = x.s.attests :=
    (KeepsDone.mergeAttested (a := Y) (KeepsDone.refl Y hP.ids)).2.1.trans hYa
  have hMr : (Workflow.mergeAttested Y ti).2.s.rows = x.s.rows := (mergeAttested_rows Y ti).trans hYr
  generalize Workflow.mergeAttested Y ti = M at hM hW hMa hMr ⊢
  have hMl : ti < M.2.s.tasks.length := by rw [SettleFrame.length_of_ids hW.1.2.2.1]; exact hYl
  split
  · rename_i hg
    have hatt : x.s.attests = true := by
      simp only [Bool.and_eq_true, decide_eq_true_eq] at hg
      exact hg.1.1.1
    have hls : (stepAt U U.«at»).2 = true := by
      simp only [Bool.and_eq_true, decide_eq_true_eq] at hg
      have h1 := hg.1.2
      unfold SettleFrame.lastStepOf isStepPlace at h1
      simp only [Bool.and_eq_true] at h1
      exact h1.1.1.1
    split
    · refine CK.waitAttestation hM fun hr => ?_
      rcases hW.2 ti with he | ⟨hp, he⟩
      · rw [hYt] at he
        rw [he] at hr ⊢
        refine ⟨hls, ?_, hMa ▸ hatt⟩
        exact workStands_congr hMr (stands_congr rfl rfl rfl (hm hr))
      · rw [he] at hr; exact absurd hr (by show TaskDone ≠ TaskRunning; decide)
    · split
      · exact CK.put hM rfl rfl rfl rfl rfl rfl rfl rfl fun hck hi => TaskW.idle hck hi rfl rfl (Or.inl ⟨rfl, rfl⟩)
      · exact hM
  · split
    · refine CK.put h rfl rfl rfl rfl rfl rfl rfl rfl fun hck hi => ?_
      refine TaskW.idle hck hi ?_ rfl (Or.inl ⟨?_, ?_⟩)
      · rw [hU]; try rfl
      · rw [hU]
      · rw [hU]
    · exact h

theorem passAttested_length (x : Stepping) (ti : Nat) (_hN : (x.s.tasks.map (·.id)).Nodup) :
    (Workflow.passAttested x ti).2.s.tasks.length = x.s.tasks.length :=
  SettleFrame.length_of_ids (SettleFrame.passAttested_frame x ti).1.1.2.2.1

theorem enterPre_put {x : Stepping} (h : CK x) {i : Nat} {T : Task} (hi : i < x.s.tasks.length)
    (hid : T.id = (x.s.tasks.getD i default).id) (hw : T.state = TaskRunning → T.wait = "") :
    EnterPre { x with s.tasks := putTask x.s.tasks i T } T.id := by
  have hN : ((putTask x.s.tasks i T).map (·.id)).Nodup := by
    rw [putTask, ids_set fun _ => hid]; exact h.ids
  have hm : T ∈ putTask x.s.tasks i T := by
    rw [putTask, List.mem_iff_getElem]; exact ⟨i, by simpa using hi, by simp⟩
  exact ⟨(getD_taskIndex_mem hN hm).2.1, fun u hu hid' hr => by
    rw [eq_of_id hN hu hm hid'] at hr ⊢; exact hw hr⟩

/-- A move on keeps the contract: the pass and the merge's gate (`CK.passAttested`), the moots of the starts owed at
the place it leaves, and the task made finished, or entered at its next place. -/
theorem CK.moveOn {x : Stepping} {ti : Nat} {c : Handoff} {n : Notice} {w : StepRecord} (h : CK x)
    (hm : MoveStands x ti) (hti : ti < x.s.tasks.length) : CK (Workflow.moveOn x ti c n w) := by
  have hP : CK (Workflow.passAttested x ti).2 := CK.passAttested h hm hti
  have hPl : ti < (Workflow.passAttested x ti).2.s.tasks.length := by rw [passAttested_length x ti h.ids]; exact hti
  have hcl := C5Reach.passAttested_clears x ti
  ok_unfold [Workflow.moveOn]
  repeat' ck_step
  all_goals first
    | assumption
    | exact TaskW.doneState (by rw [SettleFrame.forgetRunningAgent_tasks, SettleFrame.mootOwed_tasks]; try rfl) rfl
        (forget_fields _ _).2.2.1.symm
    | exact TaskW.idle (by assumption) (by assumption) (by rw [SettleFrame.mootOwed_tasks]; try rfl)
        (hcl (Bool.eq_false_iff.mpr (by assumption)))
        (Or.inl ⟨by rw [SettleFrame.mootOwed_tasks]; try rfl, by rw [SettleFrame.mootOwed_tasks]; try rfl⟩)
    | exact enterPre_put (CK.mootOwed hP) (by rw [SettleFrame.mootOwed_tasks]; exact hPl)
        (by rw [SettleFrame.mootOwed_tasks]; try rfl) (fun _ => hcl (Bool.eq_false_iff.mpr (by assumption)))

/-! ## The returns -/

theorem idx_lt_of_lastImpl {l : List Task} {i : Nat} (h : lastImplementation (l.getD i default) ≠ 0) :
    i < l.length := by
  by_cases hi : i < l.length
  · exact hi
  · rw [List.getD_eq_getElem?_getD, List.getElem?_eq_none (by omega)] at h
    exact absurd rfl h

/-- The return of task `id` to its last implementing place, carrying `c` and `why`: the moots of the place it leaves,
the moved task written running and waiting for nothing, its entry, the failure written into its owe, and the search
for its held start. `returnMoved` and `returnInputStep` are this return. -/
theorem CK.returnBody {x : Stepping} {id : String} {c : Handoff} {why : FailedInput} (h : CK x)
    (hl : lastImplementation (x.s.tasks.getD (taskIndex x.s.tasks id).1 default) ≠ 0) :
    CK (let q := Workflow.leftFrom x (x.s.tasks.getD (taskIndex x.s.tasks id).1 default)
          (lastImplementation (x.s.tasks.getD (taskIndex x.s.tasks id).1 default))
        let moved := returnedInput x.s id
        let p := Workflow.enter { q with s.tasks := putTask q.s.tasks (taskIndex x.s.tasks id).1 moved } moved true
          c "" default
        Workflow.markAgentWait { p with effects := Workflow.oweFailedFrom p.effects q.effects.length id why }
          q.effects.length id why) := by
  have hi := idx_lt_of_lastImpl hl
  have hq : CK (Workflow.leftFrom x (x.s.tasks.getD (taskIndex x.s.tasks id).1 default)
      (lastImplementation (x.s.tasks.getD (taskIndex x.s.tasks id).1 default))) := CK.leftFrom h
  dsimp only
  generalize hQ : Workflow.leftFrom x (x.s.tasks.getD (taskIndex x.s.tasks id).1 default)
    (lastImplementation (x.s.tasks.getD (taskIndex x.s.tasks id).1 default)) = q at hq ⊢
  have hqt : q.s.tasks = x.s.tasks := by rw [← hQ]; exact SettleFrame.leftFrom_tasks _ _ _
  have hput : CK { q with s.tasks := putTask q.s.tasks (taskIndex x.s.tasks id).1 (returnedInput x.s id) } :=
    CK.put hq rfl rfl rfl rfl rfl rfl rfl rfl fun hck hi' =>
      TaskW.idle hck hi' (by rw [hqt]; try rfl) rfl (Or.inr rfl)
  exact CK.markAgentWait (CK.oweFailedFrom (CK.enter hput
    (enterPre_put hq (by rw [hqt]; exact hi) (by rw [hqt]; try rfl) fun _ => rfl)))

/-- The settle's return of a task with an implementing place keeps the contract. -/
theorem CK.returnMoved {x : Stepping} {id : String} {why : FailedInput} (h : CK x)
    (hl : lastImplementation (x.s.tasks.getD (taskIndex x.s.tasks id).1 default) ≠ 0) :
    CK (Workflow.returnMoved x id why) := by
  unfold Workflow.returnMoved
  exact CK.returnBody (c := default) h hl

/-- One failed input's return keeps the contract. -/
theorem CK.returnInputStep {x : Stepping} {t : Task} {row : Row} {c : Handoff} {id : String} (h : CK x) :
    CK (Workflow.returnInputStep x t row c id) := by
  unfold Workflow.returnInputStep
  dsimp only
  split
  · exact h
  · rename_i hc
    have hl : lastImplementation (x.s.tasks.getD (taskIndex x.s.tasks id).1 default) ≠ 0 := by
      intro he; apply hc; rw [he]; simp
    exact CK.returnBody (c := c) h hl

theorem ok_of_attested {s : State} {t : Task} {p : Int64} (h : attestedInputs s t p ≠ []) : (stepAt t p).2 = true := by
  cases hk : (stepAt t p).2
  · exfalso
    apply h
    unfold attestedInputs
    split
    · rfl
    · dsimp only
      rw [hk]
      rfl
  · rfl

theorem CK.returnAttested {x : Stepping} {ti : Nat} {c : Handoff} (h : CK x) (hm : MoveStands x ti) :
    CK (Workflow.returnAttested x ti c).2 := by
  by_cases hg : (!x.s.attests || implements (x.s.tasks.getD ti default) ||
      (attestedInputs x.s (x.s.tasks.getD ti default) (x.s.tasks.getD ti default).«at»).length == 0) = true
  · unfold Workflow.returnAttested
    simp only [Id.run_pure, hg, ↓reduceIte]
    exact h
  by_cases hf : (failedFor x ti).length == 0
  · unfold Workflow.returnAttested
    simp only [hg, Bool.false_eq_true, ↓reduceIte]
    simp only [failedFor] at hf
    simp only [hf, ↓reduceIte]
    exact h
  have hg' := Bool.of_not_eq_true hg
  simp only [Bool.or_eq_false_iff, Bool.not_eq_false', beq_eq_false_iff_ne, ne_eq, List.length_eq_zero_iff] at hg'
  obtain ⟨⟨ha, himp⟩, hins⟩ := hg'
  have hf' : failedFor x ti ≠ [] := by
    intro hn
    rw [hn] at hf
    exact hf rfl
  rw [returnAttested_input_trace x ti c ha himp hins hf', returnInputTrace_loop]
  refine forIn_inv CK ?_ fun _ _ p hp => CK.returnInputStep hp
  unfold failedTells
  exact forIn_inv CK (CK.waitAttestation h fun hr => ⟨ok_of_attested hins, hm hr, ha⟩)
    fun _ _ p hp => CK.tellInputHead hp

theorem CK.returnWork {x : Stepping} {ti : Nat} {rt : Int64} {c : Handoff} {reason : String} {n : Notice}
    {w : StepRecord} (h : CK x) (hm : MoveStands x ti) (hti : ti < x.s.tasks.length) :
    CK (Workflow.returnWork x ti rt c reason n w) := by
  have hr : CK (Workflow.returnAttested x ti c).2 := CK.returnAttested h hm
  have hf := C5Reach.returnAttested_false (st := x) (ti := ti) (c := c)
  ok_unfold [Workflow.returnWork]
  repeat' ck_step
  all_goals first
    | assumption
    | exact TaskW.idle (by assumption) (by assumption) (by rw [SettleFrame.leftFrom_tasks]; try rfl) rfl
        (Or.inl ⟨by rw [SettleFrame.leftFrom_tasks]; try rfl, by rw [SettleFrame.leftFrom_tasks]; try rfl⟩)
    | exact enterPre_put (CK.leftFrom hr)
        (by rw [SettleFrame.leftFrom_tasks, hf (Bool.eq_false_iff.mpr (by assumption))]; exact hti)
        (by rw [SettleFrame.leftFrom_tasks]; try rfl) (fun _ => rfl)

theorem MoveStands.evidence {x p : Stepping} {ti : Nat} (hE : EvidenceOnly x p) (hm : MoveStands x ti) :
    MoveStands p ti := by
  unfold MoveStands WorkStandsDoc stepRow at *
  rw [hE.2]
  exact hm

theorem withoutDeferred_completed (row : Row) : (withoutDeferred row).completed = row.completed := by
  unfold withoutDeferred
  dsimp only
  split <;> rfl

theorem CK.tellStuckMergeState {x : Stepping} {t : Task} {row : Row} {r : Round} (h : CK x) (hrow : row.completed ≠ 0) :
    CK (Workflow.tellStuckMergeState x t row r) := by
  ok_unfold [Workflow.tellStuckMergeState]
  repeat' ck_step
  all_goals exact ⟨fun _ => hrow, Or.inl hrow⟩

theorem CK.tellReviewerOnce {x : Stepping} {t : Task} {row : Row} {other : Nat} {kind : String}
    {words : String → String → String} (h : CK x) : CK (Workflow.tellReviewerOnce x t row other kind words) := by
  ok_unfold [Workflow.tellReviewerOnce]
  repeat' ck_step

theorem CK.tellRejection {x : Stepping} {t : Task} {row : Row} {other : Nat} (h : CK x) :
    CK (Workflow.tellRejection x t row other) := by
  unfold Workflow.tellRejection
  split
  · exact CK.tellReviewerOnce h
  · exact h

/-- LEGION's decision of 2026-12-17 23:07Z: the round a review round that answers nothing opens is an effect alone. -/
theorem CK.openRound {x : Stepping} {ti : Nat} {w : StepRecord} (h : CK x) : CK (Workflow.openRound x ti w) := by
  unfold Workflow.openRound
  split
  · exact CK.emit h
  · exact h

theorem CK.stuckRound {x : Stepping} {t : Task} {row : Row} {before r : Round} (h : CK x) (hrow : row.completed ≠ 0) :
    CK (Workflow.stuckRound x t row before r) := by
  have hrw : (withoutDeferred row).completed ≠ 0 := by rw [withoutDeferred_completed]; exact hrow
  ok_unfold [Workflow.stuckRound]
  repeat' ck_step
  all_goals exact ⟨fun _ => hrw, Or.inl hrw⟩

theorem CK.settleRound {x : Stepping} {ti : Nat} {row : Row} {before : Round} {at' : Core.Time} {c : Handoff}
    {n : Notice} {w : StepRecord} (h : CK x) (hm : MoveStands x ti) (hti : ti < x.s.tasks.length)
    (hrow : row.completed ≠ 0) : CK (Workflow.settleRound x ti row before at' c n w) := by
  have hrw : (withoutDeferred row).completed ≠ 0 := by rw [withoutDeferred_completed]; exact hrow
  ok_unfold [Workflow.settleRound]
  repeat' ck_step
  all_goals first
    | assumption
    | exact MoveStands.evidence (rejectedAttestation_shape _ _ _).1 hm
    | exact MoveStands.evidence (approveAttestation_shape _ _ _).1 hm
    | (rw [(rejectedAttestation_shape _ _ _).1.2]; exact hti)
    | (rw [(approveAttestation_shape _ _ _).1.2]; exact hti)
    | exact ⟨fun _ => hrw, Or.inl hrw⟩

/-! ## The axioms check -/

/-- info: 'Workflow.NoObsoleteHold.EnterReadyPre.notWaiting' depends on axioms: [propext] -/
#guard_msgs in #print axioms EnterReadyPre.notWaiting
/-- info: 'Workflow.NoObsoleteHold.rowOf_mem' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms rowOf_mem
/-- info: 'Workflow.NoObsoleteHold.enteredRow_blank' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms enteredRow_blank
/-- info: 'Workflow.NoObsoleteHold.rowW_entered' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms rowW_entered
/-- info: 'Workflow.NoObsoleteHold.rowW_reset' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms rowW_reset
/-- info: 'Workflow.NoObsoleteHold.and3_left' depends on axioms: [propext] -/
#guard_msgs in #print axioms and3_left
/-- info: 'Workflow.NoObsoleteHold.CK.enterReady' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms CK.enterReady
/-- info: 'Workflow.NoObsoleteHold.ok_of_claim' depends on axioms: [propext] -/
#guard_msgs in #print axioms ok_of_claim
/-- info: 'Workflow.NoObsoleteHold.forget_fields' depends on axioms: [propext, Quot.sound] -/
#guard_msgs in #print axioms forget_fields
/-- info: 'Workflow.NoObsoleteHold.entered_facts' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms entered_facts
/-- info: 'Workflow.NoObsoleteHold.enter_readyPre' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms enter_readyPre
/-- info: 'Workflow.NoObsoleteHold.enter_waitPre' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms enter_waitPre
/-- info: 'Workflow.NoObsoleteHold.CK.enter' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms CK.enter
/-- info: 'Workflow.NoObsoleteHold.CK.leftFrom' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms CK.leftFrom
/-- info: 'Workflow.NoObsoleteHold.passRecorded_form' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms passRecorded_form
/-- info: 'Workflow.NoObsoleteHold.getD_set_self'' depends on axioms: [propext] -/
#guard_msgs in #print axioms getD_set_self'
/-- info: 'Workflow.NoObsoleteHold.stands_congr' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms stands_congr
/-- info: 'Workflow.NoObsoleteHold.CK.passAttested' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms CK.passAttested
/-- info: 'Workflow.NoObsoleteHold.passAttested_length' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms passAttested_length
/-- info: 'Workflow.NoObsoleteHold.enterPre_put' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms enterPre_put
/-- info: 'Workflow.NoObsoleteHold.CK.moveOn' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms CK.moveOn
/-- info: 'Workflow.NoObsoleteHold.idx_lt_of_lastImpl' depends on axioms: [propext, Quot.sound] -/
#guard_msgs in #print axioms idx_lt_of_lastImpl
/-- info: 'Workflow.NoObsoleteHold.CK.returnBody' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms CK.returnBody
/-- info: 'Workflow.NoObsoleteHold.CK.returnMoved' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms CK.returnMoved
/-- info: 'Workflow.NoObsoleteHold.CK.returnInputStep' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms CK.returnInputStep
/-- info: 'Workflow.NoObsoleteHold.ok_of_attested' depends on axioms: [propext] -/
#guard_msgs in #print axioms ok_of_attested
/-- info: 'Workflow.NoObsoleteHold.CK.returnAttested' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms CK.returnAttested
/-- info: 'Workflow.NoObsoleteHold.CK.returnWork' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms CK.returnWork
/-- info: 'Workflow.NoObsoleteHold.MoveStands.evidence' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms MoveStands.evidence
/-- info: 'Workflow.NoObsoleteHold.withoutDeferred_completed' does not depend on any axioms -/
#guard_msgs in #print axioms withoutDeferred_completed
/-- info: 'Workflow.NoObsoleteHold.CK.tellStuckMergeState' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms CK.tellStuckMergeState
/-- info: 'Workflow.NoObsoleteHold.CK.tellReviewerOnce' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms CK.tellReviewerOnce
/-- info: 'Workflow.NoObsoleteHold.CK.tellRejection' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms CK.tellRejection
/-- info: 'Workflow.NoObsoleteHold.CK.openRound' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms CK.openRound
/-- info: 'Workflow.NoObsoleteHold.CK.stuckRound' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms CK.stuckRound
/-- info: 'Workflow.NoObsoleteHold.CK.settleRound' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms CK.settleRound

end Workflow.NoObsoleteHold
