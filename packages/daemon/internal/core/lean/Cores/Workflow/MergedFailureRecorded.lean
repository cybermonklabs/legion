import Cores.Workflow.MergedFailureReads

/-!
# MergedFailureRecorded: the failure's own writes under `MergedFailureStands`' premises (INFRA-6532)

What a report that `MergedNeverBack.MergedFailureStands` reads writes before the move on, and what the steps after it keep:

- the report's place and role: its task's place, whose step is of the report's role (`place_eq`, `role_eq`);
- the effects: the closes, then one defect of each named task, holding the report's role, commit and words and its
  step's run, then effects of which none is a refusal or a recorded defect (`defects_of`, `effects_split`);
- the row: the completed row, marked as recorded (`failSt_row`), kept by the move on and the reads (`pre_row`).
-/

namespace Workflow
namespace MergedFailureRecorded

open MergedNeverBack MergedFailureReads

/-! ## What the tell that a fail stands writes, and the fold of the defects -/

/-- A tell once keeps the runs, the rows and whether the plan attests. -/
theorem tellOnce_fields (st : Stepping) (T : Task) (kind : String) (entry : Int64) (pull head claim role body : String) :
    (tellOnce st T kind entry pull head claim role body).s.runs = st.s.runs ∧
    (tellOnce st T kind entry pull head claim role body).s.rows = st.s.rows ∧
    (tellOnce st T kind entry pull head claim role body).s.attests = st.s.attests := by
  obtain ⟨_, _, h, -⟩ := tellOnce_state st T kind entry pull head claim role body
  rw [h]
  exact ⟨rfl, rfl, rfl⟩

theorem tellFailStands_runs (st : Stepping) (T : Task) (role head claim : String) (failed : List String) :
    (tellFailStands st T role head claim failed).s.runs = st.s.runs := by
  unfold Workflow.tellFailStands
  exact (tellOnce_fields _ _ _ _ _ _ _ _ _).1

theorem tellFailStands_rows (st : Stepping) (T : Task) (role head claim : String) (failed : List String) :
    (tellFailStands st T role head claim failed).s.rows = st.s.rows := by
  unfold Workflow.tellFailStands
  exact (tellOnce_fields _ _ _ _ _ _ _ _ _).2.1

theorem tellFailStands_attests (st : Stepping) (T : Task) (role head claim : String) (failed : List String) :
    (tellFailStands st T role head claim failed).s.attests = st.s.attests := by
  unfold Workflow.tellFailStands
  exact (tellOnce_fields _ _ _ _ _ _ _ _ _).2.2

/-- The fold `recordMergedDefects` runs over the named tasks on main emits their defects (`defectFold_emitAll`, each
found by its id, `namedOnMain_id`). -/
theorem mergedFold_emitAll (st : Stepping) (T : Task) (row : Row) (r : Report) (k : String) (b : Bool) :
    ((namedFailed st.s T row).filter fun id => onMain (taskOf st.s.tasks id).1).foldl
        (fun x id => recordDefect x T (taskOf st.s.tasks id).1 r.role r.commit row.summary row.record k b) st =
      emitAll st (defectEffects st.s T row r k b
        ((namedFailed st.s T row).filter fun id => onMain (taskOf st.s.tasks id).1)) :=
  defectFold_emitAll T row r k b st.s.tasks _ st rfl (namedOnMain_id _ _ _)

/-! ## The report's place and the role of its step -/

theorem standing_step {T : Task}
    (h : standing T = Testing ∨ standing T = StepPhase ∨ standing T = Reviewing) :
    (stepAt T T.«at»).2 = true ∧ (T.state = TaskRunning ∨ T.state = TaskPassed) := by
  unfold standing at h
  by_cases hs : (T.state == TaskRunning || T.state == TaskPassed) = true
  · rw [if_pos hs] at h
    rcases hst : stepAt T T.«at» with ⟨step, ok⟩
    rw [hst] at h
    cases ok
    · simp only [Bool.false_eq_true, ↓reduceIte] at h
      rcases h with h | h | h <;> exact absurd h (by decide)
    · refine ⟨rfl, ?_⟩
      simpa [Bool.or_eq_true, beq_iff_eq] using hs
  · rw [if_neg hs] at h
    split at h
    · rcases h with h | h | h <;> exact absurd h (by decide)
    · split at h
      · rcases h with h | h | h <;> exact absurd h (by decide)
      · split at h <;> rcases h with h | h | h <;> exact absurd h (by decide)

theorem stepAt_bounds {T : Task} {p : Int64} (h : (stepAt T p).2 = true) :
    1 ≤ p ∧ p ≤ Int64.ofNat T.line.length := by
  unfold stepAt at h
  by_cases hc : (decide (p < 1) || decide (p > Int64.ofNat T.line.length)) = true
  · rw [if_pos hc] at h; exact absurd h (by decide)
  · simp only [Bool.or_eq_true, decide_eq_true_eq, not_or] at hc
    exact ⟨Int64.not_lt.1 hc.1, Int64.not_lt.1 hc.2⟩

/-- Each step of a line with its place: the step at index `k`, at the first place plus `k`. -/
theorem mem_placed : ∀ (l : List LineStep) (p : Int64) (sp : LineStep × Int64), sp ∈ CaseRules.placed l p →
    ∃ k, k < l.length ∧ sp.1 = l.getD k default ∧ sp.2 = p + Int64.ofNat k
  | [], _, _, h => by simp [CaseRules.placed] at h
  | step :: l, p, sp, h => by
    simp only [CaseRules.placed, List.mem_cons] at h
    rcases h with rfl | h
    · exact ⟨0, by simp, rfl, by simp⟩
    · obtain ⟨k, hk, h1, h2⟩ := mem_placed l (p + 1) sp h
      refine ⟨k + 1, by simp; omega, by simpa using h1, ?_⟩
      rw [h2, Int64.ofNat_add, Int64.add_assoc, Int64.add_comm (Int64.ofNat k)]
      rfl

/-- A role whose place on the line is the task's place is the role of the task's step there. -/
theorem rolePlace_role {T : Task} {role : String} (hlen : T.line.length < 2 ^ 62)
    (h : rolePlace T role = T.«at») (hok : (stepAt T T.«at»).2 = true) : (stepAt T T.«at»).1.role = role := by
  rw [CaseRules.rolePlace_rule] at h
  unfold CaseRules.rolePlaceOf at h
  have hs := CaseRules.stepAt_rule T T.«at»
  split at h
  · rename_i hany
    rw [hs]
    rcases ho : CaseRules.stepOf T T.«at» with _ | step
    · rw [ho] at hany; simp at hany
    · rw [ho] at hany
      simpa using hany
  · rcases hf : (CaseRules.places T).find? (fun sp => sp.1.role == role) with _ | sp
    · rw [hf] at h
      have := (stepAt_bounds hok).1
      rw [← h] at this
      exact absurd this (by decide)
    · rw [hf] at h
      simp only [Option.map_some, Option.getD_some] at h
      have hrole := List.find?_some hf
      have hmem := List.mem_of_find?_eq_some hf
      obtain ⟨k, hk, h1, h2⟩ := mem_placed T.line 1 sp hmem
      have hsub : T.«at» - 1 = Int64.ofNat k := by
        rw [← h, h2, Int64.add_comm, Int64.add_sub_cancel]
      rw [hs]
      unfold CaseRules.stepOf
      rw [if_pos (stepAt_bounds hok), hsub, Int64.toNatClampNeg_ofNat_of_lt (by omega),
        List.getElem?_eq_getElem hk, Option.getD_some]
      rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hk, Option.getD_some] at h1
      rw [← h1]
      simpa using hrole

section
variable {s : State} {t : Core.Time} {r : Report}

theorem stands_of (h : Prem s r) :
    Case.stands s r = Testing ∨ Case.stands s r = StepPhase ∨ Case.stands s r = Reviewing := by
  rcases readsFailure_of h.named with ⟨hT | hT, -⟩ | hV
  · exact Or.inl hT
  · exact Or.inr (Or.inl hT)
  · exact Or.inr (Or.inr hV)

theorem step_ok (h : Prem s r) :
    (stepAt (Case.task s r) (Case.task s r).«at»).2 = true ∧
      ((Case.task s r).state = TaskRunning ∨ (Case.task s r).state = TaskPassed) :=
  standing_step (stands_of h)

theorem place_eq (h : Prem s r) : Case.place s r = (Case.task s r).«at» := by
  have hc : Case.current s r = true := h.current
  have hrep : Case.reported s r = Case.stands s r := by simpa [Case.current] using hc
  have hpl : Case.placed s r = true := by
    cases hp : Case.placed s r
    · exact absurd ⟨hrep, hp⟩ h.taken.1.2.2.2
    · rfl
  have h1 := (stepAt_bounds (step_ok h).1).1
  unfold Case.placed reportPlaced at hpl
  have hap : activePlace (Case.task s r) (Case.task s r).id (Case.task s r).«at» = true := by
    unfold activePlace
    simp only [beq_self_eq_true, Bool.and_true, Bool.true_and, decide_eq_true_eq]
    exact h1
  rw [hap] at hpl
  simp only [Bool.not_true, Bool.false_or, Bool.and_eq_true] at hpl
  have ha := hpl.1.1
  unfold activePlace at ha
  simp only [Bool.and_eq_true, beq_iff_eq] at ha
  exact ha.2

theorem task_mem (h : Prem s r) : Case.task s r ∈ s.tasks := by
  have hok := (step_ok h).1
  by_cases hi : Case.index s r < s.tasks.length
  · show s.tasks.getD (Case.index s r) default ∈ s.tasks
    rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hi, Option.getD_some]
    exact List.getElem_mem hi
  · have : Case.task s r = default := by
      show s.tasks.getD (Case.index s r) default = default
      rw [List.getD_eq_getElem?_getD, List.getElem?_eq_none (by omega), Option.getD_none]
    rw [this] at hok
    exact absurd hok (by decide)

theorem index_lt (h : Prem s r) : Case.index s r < s.tasks.length := by
  have hok := (step_ok h).1
  by_cases hi : Case.index s r < s.tasks.length
  · exact hi
  · have : Case.task s r = default := by
      show s.tasks.getD (Case.index s r) default = default
      rw [List.getD_eq_getElem?_getD, List.getElem?_eq_none (by omega), Option.getD_none]
    rw [this] at hok
    exact absurd hok (by decide)

theorem role_eq (h : Prem s r) : (stepAt (Case.task s r) (Case.task s r).«at»).1.role = r.role :=
  rolePlace_role (h.contract.2.2 _ (task_mem h)) (place_eq h) (step_ok h).1

theorem row_eq (h : Prem s r) : Case.row s r = rowAt s.rows (Case.task s r).id (Case.task s r).«at» r.role := by
  have hp := place_eq h
  have h1 := (stepAt_bounds (step_ok h).1).1
  have hp0 : (Case.place s r == 0) = false := by
    rw [hp]
    cases he : ((Case.task s r).«at» == 0)
    · rfl
    · rw [beq_iff_eq] at he; rw [he] at h1; exact absurd h1 (by decide)
  unfold Case.row
  rw [hp0, Bool.false_and]
  simp only [Bool.false_eq_true, ↓reduceIte, hp]

/-! ## The stepping the failure is read on, and its defects -/

/-- The stepping `report` reads the failure on: rule 17's taken step for a review, its row recorded where the report
decides the step (`reviewTaken`, Go ab3771a5), the step taken for a test or step. -/
def baseSt (s : State) (t : Core.Time) (r : Report) : Stepping :=
  if (Case.stands s r == Reviewing) = true then reviewTaken s t r else stepTaken s t r

theorem failSt_eq : failSt s t r = (recordMergedDefects (baseSt s t r) (Case.task s r) (completedRow s t r) r).2 := by
  unfold failSt failureSt reviewSt testFailSt baseSt
  split <;> rfl

theorem baseSt_reads (hc : Case.current s r = true) :
    (baseSt s t r).s.attests = s.attests ∧ (baseSt s t r).s.tasks.map DoneOnly.shape = s.tasks.map DoneOnly.shape ∧
    (baseSt s t r).s.tasks.map (·.id) = s.tasks.map (·.id) ∧
    (baseSt s t r).s.tasks.map onMain = s.tasks.map onMain := by
  unfold baseSt
  split
  · rename_i hV
    have hst : (Case.stands s r == StepPhase) = false := by
      have : Case.stands s r = Reviewing := by simpa using hV
      rw [this]; decide
    exact takenSt_reads hc (Or.inl hst)
  · exact stepTaken_reads hc

theorem baseSt_frame (h : Prem s r) :
    (baseSt s t r).s.runs = s.runs ∧ (baseSt s t r).s.issue = s.issue ∧ (baseSt s t r).effects = closes s r ∧
    (baseSt s t r).s.rows = if (Case.stands s r == Reviewing) = true then
      (if !githubDecides (takenSt s t r).s (Case.task s r)
          (attestedInputs (takenSt s t r).s (Case.task s r) (Case.task s r).«at») then
        putRow (takenRows s t r) (reportReviewed (completedRow s t r) (Case.entry s r) r)
      else takenRows s t r)
    else takenRows s t r := by
  have hc : Case.current s r = true := h.current
  unfold baseSt
  split
  · rename_i hV
    have hst : (Case.stands s r == StepPhase) = false := by
      have : Case.stands s r = Reviewing := by simpa using hV
      rw [this]; decide
    have hT : (takenSt s t r).s.runs = s.runs ∧ (takenSt s t r).s.issue = s.issue ∧
        (takenSt s t r).effects = closes s r ∧ (takenSt s t r).s.rows = takenRows s t r := by
      cases ha : s.attests
      · rw [takenSt_off ha hst]
        exact ⟨rfl, rfl, rfl, rfl⟩
      · obtain ⟨ev, hE⟩ := takenSt_state (t := t) hc ha
        have hf := takenSt_frame (t := t) hc ha
        refine ⟨hf.1, by rw [hE]; rfl, hf.2.2.2.2.1, ?_⟩
        rw [hE]
        show clearRows s t r = takenRows s t r
        unfold takenRows
        have : ¬ (Case.current s r = true ∧ Case.stands s r = StepPhase) := by
          rintro ⟨-, h2⟩; rw [h2] at hst; exact absurd hst (by decide)
        rw [if_neg this]
    obtain ⟨t1, t2, t3, t4⟩ := hT
    refine ⟨t1, t2, t3, ?_⟩
    rw [if_pos hV]
    unfold reviewTaken recordReport
    dsimp only
    rw [t4]
  · rename_i hV
    rw [if_neg hV]
    cases ha : s.attests
    · rw [stepTaken_off ha hc]
      exact ⟨rfl, rfl, rfl, rfl⟩
    · have hf := stepTaken_attests (t := t) hc ha
      obtain ⟨ev, hE⟩ := takenSt_state (t := t) hc ha
      have e : (stepTaken s t r).s = { (takenSt s t r).s with rows := (stepTaken s t r).s.rows } := by
        unfold stepTaken
        split <;> rfl
      refine ⟨hf.1, by rw [e, hE]; rfl, hf.2.2.2.2.1, ?_⟩
      unfold stepTaken
      dsimp only
      rw [hE]
      unfold takenRows
      by_cases hS : (Case.stands s r == StepPhase) = true
      · have hS' : Case.stands s r = StepPhase := by simpa using hS
        rw [if_pos hS, if_pos ⟨hc, hS'⟩]
        rfl
      · have hS' : ¬ (Case.current s r = true ∧ Case.stands s r = StepPhase) := by
          rintro ⟨-, h2⟩; exact hS (by rw [h2]; rfl)
        rw [if_neg hS, if_neg hS']
        rw [hE]
        rfl

theorem defectsOf_base (h : Prem s r) :
    defectsOf s t r = defectsAt (baseSt s t r) (Case.task s r) (completedRow s t r) r := by
  unfold defectsOf baseSt
  by_cases hV : (Case.stands s r == Reviewing) = true
  · rw [if_pos hV, if_pos hV]
    all_goals rfl
  · rw [if_neg hV, if_neg hV]
    have hR := readsFailure_of h.named
    rcases hR with ⟨hT, hf⟩ | hV'
    · have hc : ((Case.stands s r == Testing || Case.stands s r == StepPhase) && r.verdict == VerdictFail) = true := by
        rcases hT with hT | hT <;> simp [hT, hf]
      rw [if_pos hc]
    · exact absurd (by rw [hV']; rfl) hV

theorem names_base (h : Prem s r) :
    namedFailed (baseSt s t r).s (Case.task s r) (completedRow s t r) = reportedFailureNames s r := by
  obtain ⟨a1, a2, -, a4⟩ := baseSt_reads (t := t) h.current
  exact names_on (readsFailure_of h.named) a1 a2 a4

theorem onMain_base (h : Prem s r) (id : String) :
    onMain (taskOf (baseSt s t r).s.tasks id).1 = onMain (taskOf s.tasks id).1 := by
  obtain ⟨-, -, a3, a4⟩ := baseSt_reads (t := t) h.current
  exact taskOf_map onMain a3 a4 id

theorem allOnMain_base (h : Prem s r) :
    onMainFailure (baseSt s t r).s (reportedFailureNames s r) = true := by
  unfold onMainFailure
  simp only [Bool.and_eq_true, Bool.not_eq_true', List.isEmpty_eq_false_iff, List.all_eq_true]
  exact ⟨h.named, fun id hid => by rw [onMain_base h]; exact h.onMain id hid⟩

/-- The defects the report records: one of each named task, all on main, under the report's key. -/
theorem defects_eq (h : Prem s r) :
    defectsOf s t r = defectEffects (baseSt s t r).s (Case.task s r) (completedRow s t r) r r.key true
      (reportedFailureNames s r) := by
  rw [defectsOf_base h]
  unfold defectsAt
  rw [names_base h, allOnMain_base h]
  simp only [↓reduceIte]
  congr 1
  rw [List.filter_eq_self]
  intro id hid
  rw [onMain_base h]
  exact h.onMain id hid

end

/-! ## The names are distinct, and the run a defect reads -/

theorem nodup_one {α : Type} (a : α) : [a].Nodup := List.nodup_cons.2 ⟨by simp, List.nodup_nil⟩

/-- `attestationReport`'s loop body over the failed names. -/
def attestationStep (inputs : List String) (task : String) (id : String)
    (x : Option (List String × String × String) × List String) :
    Id (ForInStep (Option (List String × String × String) × List String)) :=
  if (!inputs.contains id || x.snd.contains id) = true then
    pure (ForInStep.done (some ([], "FAILED_TASK_INVALID", failedTaskInvalidWords id task), x.snd))
  else pure (ForInStep.yield (none, x.snd ++ [id]))

/-- `attestationReport`'s loop: a refusal names nothing, and where it ends without refusing no name is repeated. -/
theorem attestationLoop (inputs : List String) (task : String) :
    ∀ (l before : List String), before.Nodup →
      (∀ res, (forIn (m := Id) l ((none : Option (List String × String × String)), before)
          (attestationStep inputs task)).fst = some res → res.1 = []) ∧
      ((forIn (m := Id) l ((none : Option (List String × String × String)), before)
          (attestationStep inputs task)).fst = none → (before ++ l).Nodup)
  | [], before, hb => ⟨fun res h => by simp at h, fun _ => by simpa using hb⟩
  | id :: l, before, hb => by
    rw [List.forIn_cons]
    by_cases hc : (!inputs.contains id || before.contains id) = true
    · simp only [attestationStep, hc, ↓reduceIte]
      refine ⟨fun res h => ?_, fun h => ?_⟩
      · have h' : some ([], "FAILED_TASK_INVALID", failedTaskInvalidWords id task) = some res := h
        rw [← Option.some.inj h']
      · simp at h
    · simp only [attestationStep, hc, Bool.false_eq_true, ↓reduceIte, pure_bind]
      have hn : id ∉ before := by
        intro hm
        apply hc
        simp [hm]
      have hb' : (before ++ [id]).Nodup := by
        rw [List.nodup_append]
        exact ⟨hb, nodup_one id, fun a ha b hb2 => by
          rw [List.mem_singleton] at hb2; subst hb2; exact fun e => hn (e ▸ ha)⟩
      obtain ⟨h1, h2⟩ := attestationLoop inputs task l (before ++ [id]) hb'
      exact ⟨h1, fun h => by simpa using h2 h⟩

theorem attestationReport_nodup (task : String) (inputs failed : List String) (fails : Bool) :
    (attestationReport task inputs failed fails).1.Nodup := by
  obtain ⟨hsome, hnone⟩ := attestationLoop inputs task failed [] List.nodup_nil
  unfold attestationReport
  simp only [Id.run]
  split
  · split <;> exact List.nodup_nil
  · split
    · exact List.nodup_nil
    · simp only [bind]
      split
      · next res heq =>
        show res.1.Nodup
        rw [hsome res heq]
        exact List.nodup_nil
      · next heq =>
        split
        · split
          · exact List.nodup_nil
          · next h2 =>
            have hl : inputs.length = 1 := by simpa using h2
            obtain ⟨x, hx⟩ := List.length_eq_one_iff.1 hl
            rw [hx]
            exact nodup_one x
        · have := hnone heq
          rw [List.nil_append] at this
          exact this

theorem namedFailed_nodup (X : State) (T : Task) (row : Row) : (namedFailed X T row).Nodup := by
  unfold namedFailed
  dsimp only
  split
  · split
    · exact nodup_one _
    · exact List.nodup_nil
  · split
    · exact List.nodup_nil
    · exact attestationReport_nodup _ _ _ _

theorem names_nodup {s : State} {r : Report} : (reportedFailureNames s r).Nodup := by
  unfold reportedFailureNames
  split
  · exact namedFailed_nodup _ _ _
  · exact List.nodup_nil

theorem entry_of_not_ran {runs : List Run} {task : String} {place : Int64} {role : String}
    (h : (entryRun runs task place role).2 = false) : (entryRun runs task place role).1.entry = 0 := by
  rw [CaseRules.entryRun_rule] at h ⊢
  cases hq : CaseRules.runThere runs task place role
  · rfl
  · rw [hq] at h; simp at h

/-! ## The step's effects -/

/-- An effect of a list `Same` as another is one of the other's but for its id. -/
theorem mem_same {A B : List Effect} (h : Same A B) {f : Effect} (hf : f ∈ A) : ∃ g ∈ B, unId g = unId f := by
  have : unId f ∈ B.map unId := by rw [← h]; exact List.mem_map_of_mem hf
  obtain ⟨g, hg, e⟩ := List.mem_map.1 this
  exact ⟨g, hg, e⟩

/-- What a recorded defect of `defectEffects` holds. -/
theorem mem_defectEffects {x : State} {T : Task} {row : Row} {r : Report} {k : String} {b : Bool}
    {ids : List String} {g : Effect} (hg : g ∈ defectEffects x T row r k b ids) :
    g.kind = EffectRecordDefect ∧ g.defect.task ∈ ids ∧ g.defect.role = r.role ∧ g.defect.head = r.commit ∧
      g.defect.sourceTask = T.id ∧ g.defect.sourcePlace = T.«at» ∧ g.defect.sourceAttempt = T.joinAttempt ∧
      g.defect.noRun = !(entryRun x.runs T.id T.«at» r.role).2 ∧
      g.defect.sourceEntry = (entryRun x.runs T.id T.«at» r.role).1.entry ∧
      g.defect.why = mergedDefectWords x.issue T.id T.«at» r.role g.defect.task row.summary row.record
        !(entryRun x.runs T.id T.«at» r.role).2 := by
  unfold defectEffects at hg
  obtain ⟨id, hid, rfl⟩ := List.mem_map.1 hg
  exact ⟨rfl, hid, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl⟩

section
variable {s : State} {t : Core.Time} {r : Report}

theorem completedRow_fields :
    (completedRow s t r).summary = r.summary ∧ (completedRow s t r).record = r.record ∧
      (completedRow s t r).verdict = r.verdict ∧ (completedRow s t r).report = r.body ∧
      (completedRow s t r).task = (Case.row s r).task ∧ (completedRow s t r).place = (Case.row s r).place ∧
      (completedRow s t r).role = (Case.row s r).role := by
  unfold completedRow ratedRow
  split <;> (dsimp only; split <;> exact ⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl⟩)

/-- The effects of the step: the failure's stepping's, then effects of which none is a refusal or a recorded defect. -/
theorem effects_split :
    ∃ l, (settleAttestations (MergedFailureReads.preSettle s t r)).effects = (failSt s t r).effects ++ l ∧
      ∀ f ∈ l, f.kind ≠ EffectRefuse ∧ f.kind ≠ EffectRecordDefect := by
  unfold MergedFailureReads.preSettle MergedFailureReads.failMove
  exact (((MergedFailureFrames.kindsKept_moveOn _ _ _ _ _).trans (MergedFailureFrames.kindsKept_rateStep _ _ _ _)).trans
    (MergedFailureFrames.kindsKept_readStep _ _ _ _)).trans (MergedFailureFrames.kindsKept_settleAttestations _)

/-- The tell `report` emits after a failure's defects (`failTellsOf`) is a role message. -/
theorem failTells_kind {g : Effect} (hg : g ∈ failTellsOf s t r) : g.kind = EffectRoleMessage := by
  unfold failTellsOf failTellsAt failTellOf at hg
  repeat' split at hg
  all_goals first
    | exact absurd hg List.not_mem_nil
    | (rw [List.mem_singleton] at hg; rw [hg])

/-- The failure's stepping holds the closes, the defects, and the tell that the fail stands, but for ids: no refusal
and no run end. -/
theorem failSt_effect (h : Prem s r) {f : Effect} (hf : f ∈ (failSt s t r).effects) :
    f.kind = EffectClose ∨ (∃ g ∈ defectsOf s t r, unId g = unId f) ∨ f.kind = EffectRoleMessage := by
  obtain ⟨g, hg, e⟩ := mem_same (report_eq (t := t) h).2 hf
  rcases List.mem_append.1 hg with hg | ht
  · rcases List.mem_append.1 hg with hc | hd
    · left
      have := mem_emitted_close hc
      have e' := congrArg Effect.kind e
      exact e'.symm.trans this
    · exact Or.inr (Or.inl ⟨g, hd, e⟩)
  · have hk : g.kind = EffectRoleMessage := failTells_kind ht
    exact Or.inr (Or.inr ((congrArg Effect.kind e).symm.trans hk))

theorem failSt_kind (h : Prem s r) {f : Effect} (hf : f ∈ (failSt s t r).effects) :
    f.kind = EffectClose ∨ f.kind = EffectRecordDefect ∨ f.kind = EffectRoleMessage := by
  rcases failSt_effect h hf with hc | ⟨g, hg, e⟩ | hm
  · exact Or.inl hc
  · right; left
    rw [defects_eq h] at hg
    exact (congrArg Effect.kind e).symm.trans (mem_defectEffects hg).1
  · exact Or.inr (Or.inr hm)

/-- (a): no refusal among the step's effects. -/
theorem no_refuse (h : Prem s r) :
    ∀ f ∈ (settleAttestations (MergedFailureReads.preSettle s t r)).effects, f.kind ≠ EffectRefuse := by
  obtain ⟨l, hl, hk⟩ := effects_split (s := s) (t := t) (r := r)
  intro f hf
  rw [hl] at hf
  rcases List.mem_append.1 hf with hf | hf
  · rcases failSt_kind h hf with e | e | e <;> rw [e] <;> decide
  · exact (hk f hf).1

/-- (b): each named task has exactly one recorded defect among the step's effects. -/
theorem defect_count (h : Prem s r) {id : String} (hid : id ∈ reportedFailureNames s r) :
    ((settleAttestations (MergedFailureReads.preSettle s t r)).effects.filter
      fun f => f.kind == EffectRecordDefect && f.defect.task == id).length = 1 := by
  obtain ⟨l, hl, hk⟩ := effects_split (s := s) (t := t) (r := r)
  rw [hl, List.filter_append]
  have hl0 : l.filter (fun f => f.kind == EffectRecordDefect && f.defect.task == id) = [] := by
    rw [List.filter_eq_nil_iff]
    intro f hf
    simp [(hk f hf).2]
  rw [hl0, List.append_nil]
  have key : ∀ L : List Effect, (L.filter fun f => f.kind == EffectRecordDefect && f.defect.task == id).length =
      ((L.map unId).filter fun f => f.kind == EffectRecordDefect && f.defect.task == id).length := by
    intro L
    rw [List.filter_map, List.length_map]
    rfl
  rw [key, (report_eq (t := t) h).2, ← key, List.filter_append, List.filter_append]
  have ht0 : (failTellsOf s t r).filter (fun f => f.kind == EffectRecordDefect && f.defect.task == id) = [] := by
    rw [List.filter_eq_nil_iff]
    intro f hf
    have := failTells_kind hf
    simp only [this, Bool.and_eq_true, beq_iff_eq, not_and]
    intro e
    exact absurd e (by decide)
  rw [ht0, List.append_nil]
  have hc0 : (closes s r).filter (fun f => f.kind == EffectRecordDefect && f.defect.task == id) = [] := by
    rw [List.filter_eq_nil_iff]
    intro f hf
    have := mem_emitted_close hf
    simp only [this, Bool.and_eq_true, beq_iff_eq, not_and]
    intro e
    exact absurd e (by decide)
  rw [hc0, List.nil_append, defects_eq h]
  unfold defectEffects
  rw [List.filter_map, List.length_map]
  have hp : ((fun f : Effect => f.kind == EffectRecordDefect && f.defect.task == id) ∘ fun id' =>
      ({ (default : Effect) with
        kind := EffectRecordDefect
        defect := {
          task := id', role := r.role, head := r.commit,
          why := mergedDefectWords (baseSt s t r).s.issue (Case.task s r).id (Case.task s r).«at» r.role id'
            (completedRow s t r).summary (completedRow s t r).record
            !(entryRun (baseSt s t r).s.runs (Case.task s r).id (Case.task s r).«at» r.role).2,
          sourceTask := (Case.task s r).id, sourcePlace := (Case.task s r).«at»,
          sourceEntry := (entryRun (baseSt s t r).s.runs (Case.task s r).id (Case.task s r).«at» r.role).1.entry,
          sourceAttempt := (Case.task s r).joinAttempt, reportKey := r.key, allOnMain := true,
          noRun := !(entryRun (baseSt s t r).s.runs (Case.task s r).id (Case.task s r).«at» r.role).2,
          failureKey := failureKey (baseSt s t r).s (taskOf (baseSt s t r).s.tasks id').1 } } : Effect)) =
      fun id' => id' == id := by
    funext id'
    simp
  rw [hp, ← List.count_eq_length_filter]
  exact List.nodup_iff_count_of_mem.1 (names_nodup (s := s) (r := r)) id hid

/-- (b): every recorded defect of a named task holds the report's role, commit and words, and its step's run. -/
theorem defect_fields (h : Prem s r) {id : String} {f : Effect}
    (hf : f ∈ (settleAttestations (MergedFailureReads.preSettle s t r)).effects) (hk : f.kind = EffectRecordDefect)
    (ht : f.defect.task = id) :
    let T := Case.task s r
    f.defect.role = r.role ∧ f.defect.head = r.commit ∧ f.defect.sourceTask = T.id ∧
      f.defect.sourcePlace = T.«at» ∧ f.defect.sourceAttempt = T.joinAttempt ∧
      f.defect.noRun = !(entryRun s.runs T.id T.«at» r.role).2 ∧
      f.defect.sourceEntry =
        (if (entryRun s.runs T.id T.«at» r.role).2 = true then (entryRun s.runs T.id T.«at» r.role).1.entry else 0) ∧
      f.defect.why = mergedDefectWords s.issue T.id T.«at» r.role id r.summary r.record
        !(entryRun s.runs T.id T.«at» r.role).2 := by
  intro T
  obtain ⟨l, hl, hkl⟩ := effects_split (s := s) (t := t) (r := r)
  rw [hl] at hf
  rcases List.mem_append.1 hf with hf | hf
  · rcases failSt_effect h hf with hc | ⟨g, hg, e⟩ | hm
    · rw [hk] at hc; exact absurd hc (by decide)
    rotate_left
    · rw [hk] at hm; exact absurd hm (by decide)
    · rw [defects_eq h] at hg
      obtain ⟨-, -, d1, d2, d3, d4, d5, d6, d7, d8⟩ := mem_defectEffects hg
      have ed : f.defect = g.defect := (congrArg Effect.defect e).symm
      obtain ⟨hr, hi, -⟩ := baseSt_frame (t := t) h
      obtain ⟨c1, c2, -⟩ := completedRow_fields (s := s) (t := t) (r := r)
      rw [ed]
      rw [ed] at ht
      rw [hr] at d6 d7 d8
      rw [hi, c1, c2, ht] at d8
      refine ⟨d1, d2, d3, d4, d5, d6, ?_, d8⟩
      rw [d7]
      cases hran : (entryRun s.runs T.id T.«at» r.role).2
      · simp only [Bool.false_eq_true, ↓reduceIte]
        exact entry_of_not_ran hran
      · rfl
  · exact absurd hk (hkl f hf).2

end

/-! ## The report's row -/

theorem sorted_clearMarkers (T : Task) {rows : List Row} (hs : RowsSorted rows) :
    RowsSorted (clearMarkers T rows) := by
  unfold clearMarkers
  show List.Pairwise _ _
  rw [List.pairwise_map]
  refine hs.imp fun {a b} hab => ?_
  unfold rowCmp at hab ⊢
  split <;> split <;> exact hab

theorem mem_clearMarkers_self {T : Task} {rows : List Row} {x : Row} (hx : x ∈ rows) (hp : x.place = T.«at») :
    x ∈ clearMarkers T rows := by
  unfold clearMarkers
  refine List.mem_map.2 ⟨x, hx, ?_⟩
  have hlt : ¬ T.«at» < T.«at» := Int64.lt_irrefl
  simp [hp, hlt]

theorem rowAt_put_key {rows : List Row} (hs : RowsSorted rows) (row : Row) {task : String} {place : Int64}
    {role : String} (h1 : row.task = task) (h2 : row.place = place) (h3 : row.role = role) :
    rowAt (putRow rows row) task place role = row := by
  rw [← h1, ← h2, ← h3]
  exact rowAt_putRow_self hs row

theorem reviewedHead_fields (s : State) (row : Row) (e : Run) (r : Report) :
    (reviewedHead s row e r).verdict = row.verdict ∧ (reviewedHead s row e r).record = row.record ∧
      (reviewedHead s row e r).report = row.report ∧ (reviewedHead s row e r).task = row.task ∧
      (reviewedHead s row e r).place = row.place ∧ (reviewedHead s row e r).role = row.role ∧
      (reviewedHead s row e r).failedTasks = row.failedTasks ∧
      (reviewedHead s row e r).decision.state = row.decision.state := by
  unfold reviewedHead
  split
  · exact ⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl⟩
  · split
    · split <;> exact ⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl⟩
    · split <;> exact ⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl⟩

/-- A report-decided review's record (`reportReviewed`, Go ab3771a5) writes the reviewed commit and the reviews alone. -/
theorem reportReviewed_fields (row : Row) (e : Run) (r : Report) :
    (reportReviewed row e r).verdict = row.verdict ∧ (reportReviewed row e r).record = row.record ∧
      (reportReviewed row e r).report = row.report ∧ (reportReviewed row e r).task = row.task ∧
      (reportReviewed row e r).place = row.place ∧ (reportReviewed row e r).role = row.role ∧
      (reportReviewed row e r).failedTasks = row.failedTasks ∧
      (reportReviewed row e r).decision.state = row.decision.state := by
  unfold reportReviewed
  split
  · exact ⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl⟩
  · dsimp only
    split <;> exact ⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl⟩

theorem completedRow_reads {s : State} {t : Core.Time} {r : Report} :
    (completedRow s t r).failedTasks = r.failedTasks ∧
      (completedRow s t r).decision.state = (Case.row s r).decision.state := by
  unfold completedRow ratedRow
  split <;> (dsimp only; split <;> exact ⟨rfl, rfl⟩)

theorem eq_of_mem_id : ∀ {l : List Task}, (l.map (·.id)).Nodup → ∀ {u v : Task}, u ∈ l → v ∈ l → u.id = v.id → u = v
  | [], _, _, _, hu, _, _ => absurd hu List.not_mem_nil
  | x :: l, hN, u, v, hu, hv, h => by
    rw [List.map_cons, List.nodup_cons] at hN
    rcases List.mem_cons.1 hu with rfl | hu' <;> rcases List.mem_cons.1 hv with rfl | hv'
    · rfl
    · exact absurd (by rw [h]; exact List.mem_map_of_mem (f := (·.id)) hv') hN.1
    · exact absurd (by rw [← h]; exact List.mem_map_of_mem (f := (·.id)) hu') hN.1
    · exact eq_of_mem_id hN.2 hu' hv' h

section
variable {s : State} {t : Core.Time} {r : Report}

theorem completedRow_key (h : Prem s r) :
    (completedRow s t r).task = (Case.task s r).id ∧ (completedRow s t r).place = (Case.task s r).«at» ∧
      (completedRow s t r).role = r.role := by
  obtain ⟨-, -, -, -, k1, k2, k3⟩ := completedRow_fields (s := s) (t := t) (r := r)
  rw [k1, k2, k3, row_eq h]
  exact rowAt_key _ _ _ _

theorem clears_true (h : Prem s r) : clears s r = true := by
  unfold clears
  rw [show Case.current s r = true from h.current, h.late]
  rfl

/-- The row the failure is read on: rule 17's completion at the report's key, with the commit a report-decided review
read (`reportReviewed`), in rows sorted and unique by key. -/
theorem base_row (h : Prem s r) :
    RowsSorted (baseSt s t r).s.rows ∧
    (rowAt (baseSt s t r).s.rows (Case.task s r).id (Case.task s r).«at» r.role).verdict = r.verdict ∧
    (rowAt (baseSt s t r).s.rows (Case.task s r).id (Case.task s r).«at» r.role).record = r.record ∧
    (rowAt (baseSt s t r).s.rows (Case.task s r).id (Case.task s r).«at» r.role).report = r.body ∧
    (rowAt (baseSt s t r).s.rows (Case.task s r).id (Case.task s r).«at» r.role).failedTasks = r.failedTasks ∧
    (rowAt (baseSt s t r).s.rows (Case.task s r).id (Case.task s r).«at» r.role).decision.state =
      (Case.row s r).decision.state := by
  obtain ⟨c1, c2, c3, c4, -, -, -⟩ := completedRow_fields (s := s) (t := t) (r := r)
  obtain ⟨c5, c6⟩ := completedRow_reads (s := s) (t := t) (r := r)
  obtain ⟨k1, k2, k3⟩ := completedRow_key (t := t) h
  have hs : RowsSorted s.rows := h.rows
  have hs1 := sorted_putRow hs (completedRow s t r)
  have hs2 := sorted_clearMarkers (Case.task s r) hs1
  have hmem : completedRow s t r ∈ clearMarkers (Case.task s r) (putRow s.rows (completedRow s t r)) :=
    mem_clearMarkers_self (mem_put_self _ _ _) k2
  have hC : rowAt (clearMarkers (Case.task s r) (putRow s.rows (completedRow s t r))) (Case.task s r).id
      (Case.task s r).«at» r.role = completedRow s t r := by
    have := rowAt_of_mem hs2 hmem
    rwa [k1, k2, k3] at this
  have hT : RowsSorted (takenRows s t r) ∧
      (rowAt (takenRows s t r) (Case.task s r).id (Case.task s r).«at» r.role).verdict = r.verdict ∧
      (rowAt (takenRows s t r) (Case.task s r).id (Case.task s r).«at» r.role).record = r.record ∧
      (rowAt (takenRows s t r) (Case.task s r).id (Case.task s r).«at» r.role).report = r.body ∧
      (rowAt (takenRows s t r) (Case.task s r).id (Case.task s r).«at» r.role).failedTasks = r.failedTasks ∧
      (rowAt (takenRows s t r) (Case.task s r).id (Case.task s r).«at» r.role).decision.state =
        (Case.row s r).decision.state := by
    unfold takenRows clearRows
    rw [if_pos (clears_true h)]
    by_cases hS : Case.current s r = true ∧ Case.stands s r = StepPhase
    · rw [if_pos hS]
      obtain ⟨f1, f2, f3, f4, f5, f6, f7, f8⟩ := reviewedHead_fields s (completedRow s t r) (Case.entry s r) r
      refine ⟨sorted_putRow hs2 _, ?_⟩
      rw [rowAt_put_key hs2 _ (f4.trans k1) (f5.trans k2) (f6.trans k3)]
      exact ⟨f1.trans c3, f2.trans c2, f3.trans c4, f7.trans c5, f8.trans c6⟩
    · rw [if_neg hS, hC]
      exact ⟨hs2, c3, c2, c4, c5, c6⟩
  rw [(baseSt_frame (t := t) h).2.2.2]
  split
  · split
    · obtain ⟨f1, f2, f3, f4, f5, f6, f7, f8⟩ := reportReviewed_fields (completedRow s t r) (Case.entry s r) r
      refine ⟨sorted_putRow hT.1 _, ?_⟩
      rw [rowAt_put_key hT.1 _ (f4.trans k1) (f5.trans k2) (f6.trans k3)]
      exact ⟨f1.trans c3, f2.trans c2, f3.trans c4, f7.trans c5, f8.trans c6⟩
    · exact hT
  · exact hT

/-- The marked row the failure's defects leave: its verdict, record and report, and the mark of the run and join
attempt of the step. -/
theorem failSt_row (h : Prem s r) :
    let T := Case.task s r
    let R := rowAt (failSt s t r).s.rows T.id T.«at» r.role
    RowsSorted (failSt s t r).s.rows ∧ R.verdict = r.verdict ∧ R.record = r.record ∧ R.report = r.body ∧
      R.mainFailureRecorded = true ∧ R.mainFailureNoRun = !(entryRun s.runs T.id T.«at» r.role).2 ∧
      R.mainFailureEntry = (entryRun s.runs T.id T.«at» r.role).1.entry ∧ R.mainFailureAttempt = T.joinAttempt ∧
      R.failedTasks = r.failedTasks ∧ R.decision.state = (Case.row s r).decision.state := by
  intro T R
  obtain ⟨hs, b1, b2, b3, b4, b5⟩ := base_row (t := t) h
  obtain ⟨k1, k2, k3⟩ := completedRow_key (t := t) h
  obtain ⟨hruns, -, -, -⟩ := baseSt_frame (t := t) h
  have hm := allOnMain_base (t := t) h
  rw [← names_base (t := t) h] at hm
  have hF : (failSt s t r).s.rows = putRow (baseSt s t r).s.rows
      { rowAt (baseSt s t r).s.rows T.id T.«at» r.role with
        reportKey := r.key, mainFailureRecorded := true,
        mainFailureNoRun := !(entryRun s.runs T.id T.«at» r.role).2,
        mainFailureEntry := (entryRun s.runs T.id T.«at» r.role).1.entry,
        mainFailureAttempt := T.joinAttempt } := by
    rw [failSt_eq]
    unfold recordMergedDefects
    simp only [hm, ↓reduceIte, mergedFold_emitAll, emitAll_s_eq, tellFailStands_rows, k1, k2, k3]
    have hk := rowAt_key (baseSt s t r).s.rows T.id T.«at» r.role
    rw [hk.2.1, hk.2.2, hruns]
  have hk := rowAt_key (baseSt s t r).s.rows T.id T.«at» r.role
  have hR : R = { rowAt (baseSt s t r).s.rows T.id T.«at» r.role with
        reportKey := r.key, mainFailureRecorded := true,
        mainFailureNoRun := !(entryRun s.runs T.id T.«at» r.role).2,
        mainFailureEntry := (entryRun s.runs T.id T.«at» r.role).1.entry,
        mainFailureAttempt := T.joinAttempt } := by
    show rowAt (failSt s t r).s.rows T.id T.«at» r.role = _
    rw [hF]
    exact rowAt_put_key hs _ hk.1 hk.2.1 hk.2.2
  refine ⟨by rw [hF]; exact sorted_putRow hs _, ?_⟩
  rw [hR]
  exact ⟨b1, b2, b3, rfl, rfl, rfl, rfl, b4, b5⟩

/-! ## The tasks the report's steppings hold -/

/-- Rule 17 writes of the tasks only the reporting task's joined head and inputs. -/
theorem base_map (hc : Case.current s r = true) {β : Type} (f : Task → β)
    (hf : ∀ u : Task, ∀ h : String, ∀ ins : List Input, f { u with joinedHead := h, joinedInputs := ins } = f u) :
    (baseSt s t r).s.tasks.map f = s.tasks.map f := by
  unfold baseSt
  split
  · rename_i hV
    have hst : (Case.stands s r == StepPhase) = false := by
      have : Case.stands s r = Reviewing := by simpa using hV
      rw [this]; decide
    show (takenSt s t r).s.tasks.map f = s.tasks.map f
    cases ha : s.attests
    · rw [takenSt_off ha hst]; rfl
    · obtain ⟨ev, hE⟩ := takenSt_state (t := t) hc ha
      rw [hE]
      exact joinedTasks_map f hf
  · cases ha : s.attests
    · rw [stepTaken_off ha hc]; rfl
    · obtain ⟨ev, hE⟩ := takenSt_state (t := t) hc ha
      have e : (stepTaken s t r).s.tasks = (takenSt s t r).s.tasks := by
        unfold stepTaken
        split <;> rfl
      rw [e, hE]
      exact joinedTasks_map f hf

theorem failSt_tasks : (failSt s t r).s.tasks = (baseSt s t r).s.tasks := by
  rw [failSt_eq]
  unfold recordMergedDefects
  dsimp only
  split
  · simp only [mergedFold_emitAll, emitAll_s_eq, tellFailStands_tasks]
  · simp only [mergedFold_emitAll, emitAll_s_eq, tellFailStands_tasks]

theorem failSt_map (h : Prem s r) {β : Type} (f : Task → β)
    (hf : ∀ u : Task, ∀ h : String, ∀ ins : List Input, f { u with joinedHead := h, joinedInputs := ins } = f u) :
    (failSt s t r).s.tasks.map f = s.tasks.map f := by
  rw [failSt_tasks]
  exact base_map h.current f hf

theorem failSt_nodup (h : Prem s r) : ((failSt s t r).s.tasks.map (·.id)).Nodup := by
  rw [failSt_map (t := t) h (·.id) (fun _ _ _ => rfl)]
  exact h.contract.1

theorem failSt_length (h : Prem s r) : (failSt s t r).s.tasks.length = s.tasks.length := by
  have := congrArg List.length (failSt_map (t := t) h (·.id) (fun _ _ _ => rfl))
  simpa using this

/-- The task at the report's index in the failure's stepping: `T` but for its joined head and inputs. -/
theorem failSt_task (h : Prem s r) {β : Type} (f : Task → β)
    (hf : ∀ u : Task, ∀ h : String, ∀ ins : List Input, f { u with joinedHead := h, joinedInputs := ins } = f u) :
    f ((failSt s t r).s.tasks.getD (Case.index s r) default) = f (Case.task s r) := by
  rw [getD_map_eq f, failSt_map (t := t) h f hf, ← getD_map_eq f]

/-- Every task of the failure's stepping with `T`'s id stands at `T`'s place. -/
theorem failSt_place (h : Prem s r) :
    ∀ u ∈ (failSt s t r).s.tasks, u.id = (Case.task s r).id → (Case.task s r).«at» ≤ u.«at» := by
  intro u hu hid
  have hpair := failSt_map (t := t) h (fun u => (u.id, u.«at»)) (fun _ _ _ => rfl)
  have hmem : (u.id, u.«at») ∈ s.tasks.map (fun u => (u.id, u.«at»)) := by
    rw [← hpair]; exact List.mem_map_of_mem hu
  obtain ⟨v, hv, e⟩ := List.mem_map.1 hmem
  simp only [Prod.mk.injEq] at e
  have hvT : v = Case.task s r := eq_of_mem_id h.contract.1 hv (task_mem h) (e.1.trans hid)
  rw [← e.2, hvT]
  exact Int64.le_refl _

end

end MergedFailureRecorded
end Workflow
