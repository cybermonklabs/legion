import Cores.Workflow.MergedFailureRecorded
import Cores.Workflow.MergedFailureKept
import Cores.Workflow.MergedFailureJoin

/-!
# MergedFailureStandsStep: R7's taking of a failure of work on main, over every report (INFRA-6532)

`MergedNeverBack.MergedFailureStands` over the copy's `step` (`step_merged_failure_stands`), and with
`MergedNeverBackStep.step_none_sent_back` the guarantee at one step, `step_merged_never_back`.

Under the premises (`MergedFailureReads.Prem`: the rows' contract, its distinct ids carried from the input state, a
taken, current report that is not a late review, the loader's sorted, unique rows and evidence, and a failure that names
tasks, each on main), `report` is the settle of `preSettle`: the failure's defects recorded and its row marked
(`failSt`), the task moved on as after a pass, its run ending failed (`failMove`), and the technical reads
(`MergedFailureReads.report_eq`). Then:

- (a) no refusal (`MergedFailureRecorded.no_refuse`), the key applied (`C5.taken_applied`), the marked row kept by the
  move on and the settle (`MergedFailureFrames.rowAt_moveOn`, `rowAt_settleAttestations`), and the evidence
  (`MergedFailureKept.evidence_kept`);
- (b) one defect of each named task, holding the report's words and its step's run (`MergedFailureRecorded`);
- (c) the move on goes on as after a pass (`MergedFailureFrames.task_moveOn`); the settle leaves the task, moves it on,
  or rejoins it for a join that, as the move left it, is no longer current against the report's tasks
  (`task_settleAttestations`, `MergedFailureJoin.joinedCurrent_report`), the failure's own rejoin excluded by its mark
  (`preSettle_marked`); the only end of its run at its place is failed (`endSteps_moveOn`,
  `endSteps_settleAttestations`).
-/

namespace Workflow
namespace MergedFailureStandsStep

open MergedNeverBack MergedFailureReads MergedFailureRecorded

/-! ## Moves that go on as after a pass -/

theorem GoesOnAsPass.trans {T M N : Task} (h1 : GoesOnAsPass T M) (h2 : GoesOnAsPass M N) : GoesOnAsPass T N := by
  obtain ⟨p1, l1, c1⟩ := h1
  obtain ⟨p2, l2, c2⟩ := h2
  refine ⟨p2.trans p1, Int64.le_trans l1 l2, ?_⟩
  rcases c1 with c1 | c1 | c1
  · exact Or.inl (Int64.lt_of_lt_of_le c1 l2)
  · rcases Int64.lt_or_eq_of_le l1 with h | h
    · exact Or.inl (Int64.lt_of_lt_of_le h l2)
    · rw [h]; exact c2
  · rcases Int64.lt_or_eq_of_le l1 with h | h
    · exact Or.inl (Int64.lt_of_lt_of_le h l2)
    · rw [h]; exact c2

/-! ## The technical reads only add an effect -/

section
variable {s : State} {t : Core.Time} {r : Report}

theorem rateStep_s (x : Stepping) :
    (rateStep s t r x).s.rows = x.s.rows ∧ (rateStep s t r x).s.runs = x.s.runs ∧
      (rateStep s t r x).s.tasks = x.s.tasks ∧ (rateStep s t r x).s.attests = x.s.attests ∧
      (∀ f ∈ (rateStep s t r x).effects, f ∈ x.effects ∨ f.kind = EffectRateRetro) := by
  unfold rateStep
  split
  · refine ⟨rfl, rfl, rfl, rfl, fun f hf => ?_⟩
    simp only [emit, List.mem_append, List.mem_singleton] at hf
    rcases hf with hf | hf
    · exact Or.inl hf
    · exact Or.inr (by rw [hf])
  · exact ⟨rfl, rfl, rfl, rfl, fun f hf => Or.inl hf⟩

theorem readStep_s (x : Stepping) :
    (readStep s t r x).s.rows = x.s.rows ∧ (readStep s t r x).s.runs = x.s.runs ∧
      (readStep s t r x).s.tasks = x.s.tasks ∧ (readStep s t r x).s.attests = x.s.attests ∧
      (∀ f ∈ (readStep s t r x).effects, f ∈ x.effects ∨ f.kind = EffectReadMergeState) := by
  unfold readStep
  split
  · refine ⟨rfl, rfl, rfl, rfl, fun f hf => ?_⟩
    simp only [emit, List.mem_append, List.mem_singleton] at hf
    rcases hf with hf | hf
    · exact Or.inl hf
    · exact Or.inr (by rw [hf])
  · exact ⟨rfl, rfl, rfl, rfl, fun f hf => Or.inl hf⟩

theorem pre_fields :
    (MergedFailureReads.preSettle s t r).s.rows = (failMove s t r).s.rows ∧
    (MergedFailureReads.preSettle s t r).s.runs = (failMove s t r).s.runs ∧
    (MergedFailureReads.preSettle s t r).s.tasks = (failMove s t r).s.tasks ∧
    (MergedFailureReads.preSettle s t r).s.attests = (failMove s t r).s.attests := by
  obtain ⟨a1, a2, a3, a4, -⟩ := readStep_s (s := s) (t := t) (r := r) (rateStep s t r (failMove s t r))
  obtain ⟨b1, b2, b3, b4, -⟩ := rateStep_s (s := s) (t := t) (r := r) (failMove s t r)
  exact ⟨a1.trans b1, a2.trans b2, a3.trans b3, a4.trans b4⟩

/-! ## The failure's stepping, its move on and the stepping before the settle -/

theorem failSt_runs (h : Prem s r) : (failSt s t r).s.runs = s.runs := by
  rw [failSt_eq]
  unfold recordMergedDefects
  dsimp only
  split
  · simp only [mergedFold_emitAll, emitAll_s_eq, tellFailStands_runs]
    exact (baseSt_frame (t := t) h).1
  · simp only [mergedFold_emitAll, emitAll_s_eq, tellFailStands_runs]
    exact (baseSt_frame (t := t) h).1

theorem at_pos (h : Prem s r) : 1 ≤ (Case.task s r).«at» :=
  (MergedFailureRecorded.stepAt_bounds (step_ok h).1).1

theorem at_ne_min (h : Prem s r) : (Case.task s r).«at» ≠ Int64.minValue := by
  intro e
  have h1 := at_pos h
  rw [e] at h1
  exact absurd h1 (by decide)

theorem ti_lt (h : Prem s r) : Case.index s r < (failSt s t r).s.tasks.length := by
  rw [failSt_length (t := t) h]; exact MergedFailureRecorded.index_lt h

/-- The task as the move on left it. -/
def taskM (s : State) (t : Core.Time) (r : Report) : Task :=
  (MergedFailureReads.preSettle s t r).s.tasks.getD (Case.index s r) default

theorem stepAt_line {u v : Task} (hl : u.line = v.line) (p : Int64) : stepAt u p = stepAt v p := by
  unfold stepAt; rw [hl]

/-- The move on goes on as after a pass, keeping the task's id, line, needs and join attempt, and waits for its
attestation only at its own place. -/
theorem move_task (h : Prem s r) :
    let T := Case.task s r
    let M := taskM s t r
    GoesOnAsPass T M ∧ M.id = T.id ∧ M.line = T.line ∧ M.needs = T.needs ∧ M.joinAttempt = T.joinAttempt ∧
      (M.wait = WaitAttestation → M.«at» = T.«at») ∧
      (MergedFailureReads.preSettle s t r).s.tasks.length = s.tasks.length := by
  intro T M
  have hid := failSt_task (t := t) h (·.id) (fun _ _ _ => rfl)
  have hline := failSt_task (t := t) h (·.line) (fun _ _ _ => rfl)
  have hneeds := failSt_task (t := t) h (·.needs) (fun _ _ _ => rfl)
  have hja := failSt_task (t := t) h (·.joinAttempt) (fun _ _ _ => rfl)
  have hpass := failSt_task (t := t) h (·.pass) (fun _ _ _ => rfl)
  have hat := failSt_task (t := t) h (·.«at») (fun _ _ _ => rfl)
  have hstep : (stepAt ((failSt s t r).s.tasks.getD (Case.index s r) default)
      ((failSt s t r).s.tasks.getD (Case.index s r) default).«at»).2 = true := by
    rw [stepAt_line hline, hat]; exact (step_ok h).1
  have hlen : ((failSt s t r).s.tasks.getD (Case.index s r) default).line.length < 2 ^ 62 := by
    rw [hline]; exact h.contract.2.2 _ (task_mem h)
  obtain ⟨hg, m1, m2, m3, m4, m5, m6⟩ := MergedFailureFrames.task_moveOn (failSt s t r) (Case.index s r)
    (carried s t r) (ended s t r) { worked s t r with result := ResultFailed } (failSt_nodup (t := t) h)
    (ti_lt (t := t) h) hstep hlen
  have hM : M = (moveOn (failSt s t r) (Case.index s r) (carried s t r) (ended s t r)
      { worked s t r with result := ResultFailed }).s.tasks.getD (Case.index s r) default := by
    show (MergedFailureReads.preSettle s t r).s.tasks.getD (Case.index s r) default = _
    rw [(pre_fields (s := s) (t := t) (r := r)).2.2.1]
    rfl
  rw [← hM] at hg m1 m2 m3 m4 m5
  refine ⟨?_, m1.trans hid, m2.trans hline, m3.trans hneeds, m4.trans hja, fun hw => (m5 hw).trans hat, ?_⟩
  · obtain ⟨g1, g2, g3⟩ := hg
    rw [hpass] at g1
    rw [hat] at g2 g3
    exact ⟨g1, g2, g3⟩
  · rw [(pre_fields (s := s) (t := t) (r := r)).2.2.1]
    show (moveOn (failSt s t r) (Case.index s r) (carried s t r) (ended s t r) _).s.tasks.length = _
    rw [m6, failSt_length (t := t) h]

/-- The ids of the stepping before the settle are the input's. -/
theorem pre_ids (h : Prem s r) :
    (MergedFailureReads.preSettle s t r).s.tasks.map (·.id) = s.tasks.map (·.id) :=
  (MergedFailureJoin.preSettle_frame (t := t) h).ids

theorem pre_nodup (h : Prem s r) : C5Frames.DistinctTasks (MergedFailureReads.preSettle s t r).s := by
  show ((MergedFailureReads.preSettle s t r).s.tasks.map (·.id)).Nodup
  rw [pre_ids h]; exact h.contract.1

theorem pre_ti (h : Prem s r) : Case.index s r < (MergedFailureReads.preSettle s t r).s.tasks.length := by
  rw [(move_task (t := t) h).2.2.2.2.2.2]; exact MergedFailureRecorded.index_lt h

theorem taskM_mem (h : Prem s r) : taskM s t r ∈ (MergedFailureReads.preSettle s t r).s.tasks := by
  unfold taskM
  rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem (pre_ti h), Option.getD_some]
  exact List.getElem_mem _

/-- Every task before the settle with `T`'s id is the moved task, at or past `T`'s place. -/
theorem pre_place (h : Prem s r) :
    ∀ u ∈ (MergedFailureReads.preSettle s t r).s.tasks, u.id = (Case.task s r).id →
      (Case.task s r).«at» ≤ u.«at» := by
  intro u hu hid
  have hM := move_task (t := t) h
  have e : u = taskM s t r := eq_of_mem_id (pre_nodup h) hu (taskM_mem h) (hid.trans hM.2.1.symm)
  rw [e]
  exact hM.1.2.1

/-- The marked row of the report's key, before the settle: the failure's, kept by the move on and the reads. -/
theorem pre_row (h : Prem s r) :
    rowAt (MergedFailureReads.preSettle s t r).s.rows (Case.task s r).id (Case.task s r).«at» r.role =
      rowAt (failSt s t r).s.rows (Case.task s r).id (Case.task s r).«at» r.role := by
  rw [(pre_fields (s := s) (t := t) (r := r)).1]
  obtain ⟨-, -, -, -, hm, -⟩ := failSt_row (t := t) h
  exact MergedFailureFrames.rowAt_moveOn (failSt s t r) (Case.index s r) (carried s t r) (ended s t r) _
    (Case.task s r).id (Case.task s r).«at» r.role (failSt_nodup (t := t) h) (at_ne_min h) hm
    (failSt_place (t := t) h)

theorem pre_run (h : Prem s r) :
    (entryRun (MergedFailureReads.preSettle s t r).s.runs (Case.task s r).id (Case.task s r).«at» r.role).1.entry =
      (entryRun s.runs (Case.task s r).id (Case.task s r).«at» r.role).1.entry ∧
    (entryRun (MergedFailureReads.preSettle s t r).s.runs (Case.task s r).id (Case.task s r).«at» r.role).2 =
      (entryRun s.runs (Case.task s r).id (Case.task s r).«at» r.role).2 := by
  rw [(pre_fields (s := s) (t := t) (r := r)).2.1]
  have := MergedFailureFrames.entryRun_moveOn (failSt s t r) (Case.index s r) (carried s t r) (ended s t r)
    { worked s t r with result := ResultFailed } (Case.task s r).id (Case.task s r).«at» r.role
    (failSt_nodup (t := t) h) (at_ne_min h) (failSt_place (t := t) h)
  rw [failSt_runs h] at this
  exact this

/-! ## The failure's mark holds before the settle -/

/-- The tasks `attestationReport` names where it refuses nothing: those named, or the one input of a failure that names
none (`AttestRules.Names`, read off a tester's report of the same failure, whose role reads no verdict away). -/
theorem report_names_of (task : String) (inputs failed : List String) (fails : Bool)
    (hc : (attestationReport task inputs failed fails).2.1 = "") :
    (attestationReport task inputs failed fails).1 =
      if failed ≠ [] then failed else if fails = true ∧ inputs.length = 1 then inputs else [] := by
  have hne : (Tester : String) ≠ Reviewer := by decide
  have hP : fails = true ↔ AttestRules.Fails default default inputs default
      { (default : Report) with role := Tester, verdict := if fails then VerdictFail else "", failedTasks := failed } := by
    cases fails <;> simp [AttestRules.Fails, hne, VerdictFail]
  rcases h : attestationReport task inputs failed fails with ⟨f, c, w⟩
  rw [h] at hc
  dsimp only at hc ⊢
  rw [AttestRules.report_names (s := default) (t := default) (row := default)
    (r := { (default : Report) with role := Tester, verdict := if fails then VerdictFail else "", failedTasks := failed })
    (task := task) (inputs := inputs) h hP hc]
  unfold AttestRules.Names
  cases fails <;> simp [AttestRules.Fails, hne, VerdictFail]

/-- What `namedFailed` names of a task with `T`'s shape and place, on a state with the input's shapes, and a row with
the same failed tasks, where the input's failure names some task: the task itself, or a task the input's failure names.
Whether the two failures fail may differ (a reviewer's verdict reads as none off main, and GitHub decides only off main,
INFRA-3570 spec v135), but what either names is its named tasks, or its one input where it names none. -/
theorem namedFailed_sub {X Y : State} {M T : Task} {R R' : Row} (ha : X.attests = Y.attests)
    (hsh : X.tasks.map DoneOnly.shape = Y.tasks.map DoneOnly.shape) (hs : DoneOnly.shape M = DoneOnly.shape T)
    (hat : M.«at» = T.«at») (hf : R.failedTasks = R'.failedTasks) (hn : namedFailed Y T R' ≠ []) :
    ∀ id ∈ namedFailed X M R, id = M.id ∨ id ∈ namedFailed Y T R' := by
  intro id hid
  obtain ⟨hid', -, hl⟩ := DoneOnly.shape_eq hs
  have hin : attestedInputs X M M.«at» = attestedInputs Y T T.«at» := by
    rw [hat]; exact DoneOnly.attestedInputs_shape ha hsh hs T.«at»
  have hstep : isStepPlace M M.«at» = isStepPlace T T.«at» := by
    unfold isStepPlace; rw [stepAt_line hl, hat]
  unfold namedFailed at hid hn ⊢
  dsimp only at hid hn ⊢
  rw [hin, hstep] at hid
  split at hid
  · left
    split at hid
    · simpa using hid
    · simp at hid
  · right
    rename_i hc
    rw [if_neg hc] at hn ⊢
    generalize reportFails X M (attestedInputs Y T T.«at») R.role R.verdict R.failedTasks R.decision = fM at hid
    generalize reportFails Y T (attestedInputs Y T T.«at») R'.role R'.verdict R'.failedTasks R'.decision = fT at hn ⊢
    rw [hf] at hid
    by_cases hcM : (attestationReport M.id (attestedInputs Y T T.«at») R'.failedTasks fM).2.1 = ""
    · rw [if_neg (by simp [hcM]), report_names_of _ _ _ _ hcM] at hid
      by_cases hcT : (attestationReport T.id (attestedInputs Y T T.«at») R'.failedTasks fT).2.1 = ""
      · rw [if_neg (by simp [hcT]), report_names_of _ _ _ _ hcT] at hn ⊢
        by_cases hF : R'.failedTasks = []
        · simp only [hF, ne_eq, not_true_eq_false, ↓reduceIte] at hid hn ⊢
          split at hn
          · rename_i hT
            rw [if_pos hT]
            split at hid
            · exact hid
            · simp at hid
          · exact absurd rfl hn
        · simp only [hF, ne_eq, not_false_eq_true, ↓reduceIte] at hid ⊢
          exact hid
      · rw [if_pos (by simpa using hcT)] at hn
        exact absurd rfl hn
    · rw [if_pos (by simpa using hcM)] at hid
      simp at hid

theorem taskOf_ne {β : Type} (f : Task → β) {a b : List Task} (hids : a.map (·.id) = b.map (·.id)) {k : Nat}
    (hf : ∀ j, j ≠ k → f (a.getD j default) = f (b.getD j default)) {id : String}
    (hk : (a.getD k default).id ≠ id) : f (taskOf a id).1 = f (taskOf b id).1 := by
  unfold taskOf
  rw [SettleAttest.taskIndex_ids hids id]
  rcases hti : taskIndex b id with ⟨i, ok⟩
  cases ok
  · rfl
  · show f (a.getD i default) = f (b.getD i default)
    have hfound := C5Frames.taskIndex_found (l := b) (id := id) (by rw [hti])
    rw [hti] at hfound
    apply hf
    rintro rfl
    apply hk
    have e : (a.getD i default).id = (b.getD i default).id := by
      rw [getD_map_eq (·.id) a, getD_map_eq (·.id) b, hids]
    rw [e]; exact hfound.2.2

/-- The other tasks keep whether their work is on main, from the input to the stepping before the settle. -/
theorem pre_onMain (h : Prem s r) (j : Nat) (hj : j ≠ Case.index s r) :
    onMain ((MergedFailureReads.preSettle s t r).s.tasks.getD j default) = onMain (s.tasks.getD j default) := by
  rw [(pre_fields (s := s) (t := t) (r := r)).2.2.1]
  have hF := (SettleFrame.moveOn_frame (failSt s t r) (Case.index s r) (carried s t r) (ended s t r)
    { worked s t r with result := ResultFailed } (ti_lt (t := t) h) (failSt_nodup (t := t) h)).1
  have h1 : onMain ((failMove s t r).s.tasks.getD j default) = onMain ((failSt s t r).s.tasks.getD j default) := by
    rcases hF.2 j hj with e | ⟨-, e⟩
    · exact congrArg onMain e
    · show onMain ((moveOn (failSt s t r) _ _ _ _).s.tasks.getD j default) = _
      rw [e]; rfl
  rw [h1, getD_map_eq onMain, failSt_map (t := t) h onMain (fun _ _ _ => rfl), ← getD_map_eq onMain]

/-- A row holds the mark of the failure of `M`'s step: recorded, of the run `entryRun` reads at its key and of `M`'s
join attempt, and each other task the failure names on main. -/
theorem mergedFailure_of {X : State} {M : Task} {R : Row} (hrec : R.mainFailureRecorded = true)
    (hnr : R.mainFailureNoRun = !(entryRun X.runs M.id R.place R.role).2)
    (hen : R.mainFailureEntry = (entryRun X.runs M.id R.place R.role).1.entry)
    (hatt : R.mainFailureAttempt = M.joinAttempt)
    (hnames : ∀ id ∈ namedFailed X M R, id ≠ M.id → onMain (taskOf X.tasks id).1 = true) :
    mergedFailure X M R = true := by
  unfold mergedFailure
  rcases hE : entryRun X.runs M.id R.place R.role with ⟨E, ok⟩
  rw [hE] at hnr hen
  simp only [hrec, hnr, hen, hatt, beq_self_eq_true, Bool.true_and, Bool.and_true, Bool.not_eq_true',
    List.any_eq_false]
  intro id hid
  by_cases he : id = M.id
  · simp [he]
  · simp [he, hnames id hid he]

theorem failSt_attests (h : Prem s r) : (failSt s t r).s.attests = s.attests := by
  rw [failSt_eq]
  unfold recordMergedDefects
  dsimp only
  split
  · simp only [mergedFold_emitAll, emitAll_s_eq, tellFailStands_attests]
    exact (baseSt_reads (t := t) h.current).1
  · simp only [mergedFold_emitAll, emitAll_s_eq, tellFailStands_attests]
    exact (baseSt_reads (t := t) h.current).1

theorem pre_attests (h : Prem s r) : (MergedFailureReads.preSettle s t r).s.attests = s.attests := by
  rw [(pre_fields (s := s) (t := t) (r := r)).2.2.2]
  show (moveOn (failSt s t r) _ _ _ _).s.attests = _
  rw [SettleAttest.moveOn_attests, failSt_attests h]

/-- The failure's mark holds before the settle wherever the moved task waits for its attestation: its row at its place
is the marked row, of the run and join attempt the mark names, and each other task the failure names is still on
main. -/
theorem preSettle_marked (h : Prem s r) :
    (taskM s t r).wait = WaitAttestation →
      mergedFailure (MergedFailureReads.preSettle s t r).s (taskM s t r)
        (rowAt (MergedFailureReads.preSettle s t r).s.rows (taskM s t r).id (taskM s t r).«at»
          (stepRole (taskM s t r))) = true := by
  intro hw
  obtain ⟨-, mid, mline, mneeds, mja, mwait, -⟩ := move_task (t := t) h
  have mat := mwait hw
  have hrole : stepRole (taskM s t r) = r.role := by
    unfold stepRole
    rw [stepAt_line mline, mat]
    have hok := (step_ok h).1
    have hro := role_eq h
    rcases hst : stepAt (Case.task s r) (Case.task s r).«at» with ⟨step, ok⟩
    rw [hst] at hok hro
    cases hok
    simpa using hro
  have hR : rowAt (MergedFailureReads.preSettle s t r).s.rows (taskM s t r).id (taskM s t r).«at»
      (stepRole (taskM s t r)) = rowAt (failSt s t r).s.rows (Case.task s r).id (Case.task s r).«at» r.role := by
    rw [mid, mat, hrole, pre_row h]
  rw [hR]
  have hf := failSt_row (t := t) h
  have hk := rowAt_key (failSt s t r).s.rows (Case.task s r).id (Case.task s r).«at» r.role
  obtain ⟨e1, e2⟩ := pre_run (t := t) h
  have hrowr : (Case.row s r).role = r.role := by rw [row_eq h]; exact (rowAt_key _ _ _ _).2.2
  have hsh : (MergedFailureReads.preSettle s t r).s.tasks.map DoneOnly.shape = s.tasks.map DoneOnly.shape :=
    (MergedFailureJoin.preSettle_frame (t := t) h).shapes
  have hshape : DoneOnly.shape (taskM s t r) = DoneOnly.shape (Case.task s r) := by
    show ((taskM s t r).id, (taskM s t r).needs, (taskM s t r).line) =
      ((Case.task s r).id, (Case.task s r).needs, (Case.task s r).line)
    rw [mid, mneeds, mline]
  refine mergedFailure_of hf.2.2.2.2.1 ?_ ?_ ?_ ?_
  · rw [hk.2.1, hk.2.2, mid, e2]; exact hf.2.2.2.2.2.1
  · rw [hk.2.1, hk.2.2, mid, e1]; exact hf.2.2.2.2.2.2.1
  · rw [mja]; exact hf.2.2.2.2.2.2.2.1
  · intro id hid hne
    have hnT : namedFailed s (Case.task s r) (reportedFailureRow s r) ≠ [] := by
      rw [← reportedFailureNames_eq (readsFailure_of h.named)]; exact h.named
    rcases namedFailed_sub (R' := reportedFailureRow s r) (pre_attests h) hsh hshape mat
      hf.2.2.2.2.2.2.2.2.1 hnT id hid with e | hn
    · exact absurd e hne
    · have hname : id ∈ reportedFailureNames s r := by
        rw [reportedFailureNames_eq (readsFailure_of h.named)]; exact hn
      have hne' : id ≠ (Case.task s r).id := by rw [← mid]; exact hne
      rw [taskOf_ne onMain (pre_ids h) (fun j hj => pre_onMain h j hj) (k := Case.index s r)
        (by show (taskM s t r).id ≠ id; rw [mid]; exact fun e => hne' e.symm)]
      exact h.onMain id hname

/-! ## The clauses -/

/-- (a): the row of the report's key after the settle is the failure's marked row. -/
theorem out_row (h : Prem s r) :
    let R := rowAt (settleAttestations (MergedFailureReads.preSettle s t r)).s.rows (Case.task s r).id
      (Case.place s r) r.role
    R.verdict = r.verdict ∧ R.record = r.record ∧ R.report = r.body ∧ R.mainFailureRecorded = true := by
  intro R
  have hf := failSt_row (t := t) h
  have e : R = rowAt (failSt s t r).s.rows (Case.task s r).id (Case.task s r).«at» r.role := by
    show rowAt (settleAttestations _).s.rows _ (Case.place s r) _ = _
    rw [MergedFailureRecorded.place_eq h, MergedFailureFrames.rowAt_settleAttestations _ _ _ _ (pre_nodup h)
      (at_ne_min h) (by rw [pre_row h]; exact hf.2.2.2.2.1) (pre_place h), pre_row h]
  rw [e]
  exact ⟨hf.2.1, hf.2.2.1, hf.2.2.2.1, hf.2.2.2.2.1⟩

theorem worked_returnedTo : (worked s t r).returnedTo = 0 := by
  unfold worked endingOf
  split
  dsimp only [Id.run]
  split <;> rfl

/-- (c): the only end of the task's run at its place is failed, returning nowhere. -/
theorem out_ends (h : Prem s r) :
    ∀ f ∈ (settleAttestations (MergedFailureReads.preSettle s t r)).effects, f.kind = EffectEndStep →
      f.step.task = (Case.task s r).id → f.step.place = (Case.task s r).«at» →
      f.step.result = ResultFailed ∧ f.step.returnedTo = 0 := by
  have hM := move_task (t := t) h
  obtain ⟨ls, hls, hl3⟩ := MergedFailureFrames.endSteps_settleAttestations (MergedFailureReads.preSettle s t r)
    (Case.index s r) (Case.task s r).«at» (pre_nodup h) (pre_ti h) hM.1.2.1
    (fun hat hw => by
      have := preSettle_marked (t := t) h hw
      unfold taskM at this
      rw [hat] at this
      exact this)
  obtain ⟨lm, hlm, hlm2⟩ := MergedFailureFrames.endSteps_moveOn (failSt s t r) (Case.index s r) (carried s t r)
    (ended s t r) { worked s t r with result := ResultFailed }
  intro f hf hk ht hp
  rw [hls] at hf
  rcases List.mem_append.1 hf with hf | hf
  · obtain ⟨-, -, -, -, hrd⟩ := readStep_s (s := s) (t := t) (r := r) (rateStep s t r (failMove s t r))
    rcases hrd f hf with hf | hf
    · obtain ⟨-, -, -, -, hrt⟩ := rateStep_s (s := s) (t := t) (r := r) (failMove s t r)
      rcases hrt f hf with hf | hf
      · have hf' : f ∈ (failSt s t r).effects ++ lm := by
          rw [← hlm]; exact hf
        rcases List.mem_append.1 hf' with hf' | hf'
        · rcases failSt_kind h hf' with e | e | e <;> rw [hk] at e <;> exact absurd e (by decide)
        · rw [hlm2 f hf' hk]
          have hne : (ResultFailed == "") = false := by decide
          simp [hne, worked_returnedTo]
      · rw [hk] at hf; exact absurd hf (by decide)
    · rw [hk] at hf; exact absurd hf (by decide)
  · exact hl3 f hf hk (by rw [ht]; exact hM.2.1.symm) hp

/-- (c): the task goes on as after a pass, or is the settle's rejoin of the moved task for a join that, as the move left
it, is no longer current against the report's tasks. -/
theorem out_task (h : Prem s r) :
    GoesOnAsPass (Case.task s r)
        ((settleAttestations (MergedFailureReads.preSettle s t r)).s.tasks.getD (Case.index s r) default) ∨
      implements (Case.task s r) = false ∧ ∃ M, GoesOnAsPass (Case.task s r) M ∧ joinedCurrent s.tasks M = false ∧
        (settleAttestations (MergedFailureReads.preSettle s t r)).s.tasks.getD (Case.index s r) default =
          rejoinedTask M := by
  have hM := move_task (t := t) h
  have hlen : ∀ u ∈ (MergedFailureReads.preSettle s t r).s.tasks, u.line.length < 2 ^ 62 := by
    intro u hu
    have hsh := (MergedFailureJoin.preSettle_frame (t := t) h).shapes
    have hmem : DoneOnly.shape u ∈ s.tasks.map DoneOnly.shape := by
      rw [← hsh]; exact List.mem_map_of_mem hu
    obtain ⟨v, hv, e⟩ := List.mem_map.1 hmem
    rw [← (DoneOnly.shape_eq e).2.2]
    exact h.contract.2.2 v hv
  rcases MergedFailureFrames.task_settleAttestations (MergedFailureReads.preSettle s t r) (Case.index s r)
    (pre_nodup h) (pre_ti h) hlen (preSettle_marked (t := t) h) with e | g | ⟨himp, hj, e⟩
  · left
    rw [e]
    exact hM.1
  · exact Or.inl (GoesOnAsPass.trans hM.1 g)
  · right
    have hi : implements (taskM s t r) = implements (Case.task s r) := by
      unfold implements; rw [hM.2.2.1]
    exact ⟨hi ▸ himp, taskM s t r, hM.1, MergedFailureJoin.joinedCurrent_report h _ hj, e⟩

end

/-- R7 over every report event of the copy's `step`, from every state whose tasks meet the rows' contract (its distinct
ids are the input contract, carried to the report's steppings, `MergedFailureJoin.preSettle_frame`). -/
theorem step_merged_failure_stands (s : State) (e : Event) (hc : Rows.Contract s) :
    MergedFailureStands s e (step s e) := by
  intro he hT hC hl hsr hse hn hall
  have h : Prem s e.report := ⟨hc, hT, hC, hl, hsr, hse, hn, hall⟩
  have happ := taken_applied hT he
  have hstep : step s e = ((settleAttestations (MergedFailureReads.preSettle s e.«at» e.report)).s,
      (settleAttestations (MergedFailureReads.preSettle s e.«at» e.report)).effects) := by
    rw [MergedFailureReads.step_report he]; exact (report_eq h).1
  rw [(report_eq h).1] at happ
  rw [hstep]
  have hr := out_row (t := e.«at») h
  exact ⟨⟨no_refuse h, happ, hr.1, hr.2.1, hr.2.2.1, hr.2.2.2, MergedFailureKept.evidence_kept h⟩,
    fun id hid => ⟨defect_count h hid, fun f hf hk ht => defect_fields h hf hk ht⟩, out_task h, out_ends h⟩

/-- info: 'Workflow.MergedFailureStandsStep.step_merged_failure_stands' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms step_merged_failure_stands

end MergedFailureStandsStep

/-- The guarantee at one step: over every event of the copy's `step`, from every state whose tasks meet the rows'
contract, no task whose work is on main is sent back (`step_none_sent_back`), and a failure that names only work on main
stands (`MergedFailureStandsStep.step_merged_failure_stands`). -/
theorem step_merged_never_back : MergedNeverBack.StepMergedNeverBack step := fun s e hc =>
  ⟨step_none_sent_back s e hc, MergedFailureStandsStep.step_merged_failure_stands s e hc⟩

/-- info: 'Workflow.step_merged_never_back' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms step_merged_never_back

end Workflow
