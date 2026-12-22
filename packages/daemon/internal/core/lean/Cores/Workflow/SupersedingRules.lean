import Cores.Workflow.Step

/-!
# A superseded run, read from doc.go

LEGION's decision of 2026-12-19 04:37:14Z (INFRA-6532, #10082 design row 3): a step whose role or model is gone fails
to start, and its owed start stays with no run. The copy reads such a start through `supersedingEntry` (Stepping.lean):
the highest ordinary `Owed` entry above a run's entry for a task at a place and role. Rule 7a refuses a report read against
a run that such a start supersedes, and `runsStep` (Step.lean) counts no task whose owed start has no run.

- `supersedingEntry_eq_iff`, `supersedingEntry_gt_iff`: the copy's read, in doc.go's words: no start owed there above
  the entry, or some start owed there above it.
- `runsStep_iff`: `runsStep` is doc.go's "runs that step": the task does not wait for its agent, and no start of it at
  its place and role is owed above the entry of its run of the highest entry there.
-/

namespace Workflow

theorem supersedingEntry_nil (task : String) (place : Int64) (role : String) (e : Int64) :
    supersedingEntry [] task place role e = e := rfl

theorem supersedingEntry_cons (o : Owed) (l : List Owed) (task : String) (place : Int64) (role : String) (e : Int64) :
    supersedingEntry (o :: l) task place role e =
      supersedingEntry l task place role
        (if (!o.auxiliary && o.task == task && o.place == place && o.role == role &&
              decide (o.entry > e)) = true then o.entry else e) := by
  unfold supersedingEntry
  simp only [Id.run, List.forIn_cons]
  split <;> rfl

/-- The read never falls below the entry it starts from. -/
theorem supersedingEntry_ge (task : String) (place : Int64) (role : String) :
    ∀ (l : List Owed) (e : Int64), e ≤ supersedingEntry l task place role e
  | [], e => by rw [supersedingEntry_nil]; exact Int64.le_refl e
  | o :: l, e => by
    rw [supersedingEntry_cons]
    split
    · next h =>
      have hl := supersedingEntry_ge task place role l o.entry
      simp only [Bool.and_eq_true, beq_iff_eq, decide_eq_true_eq] at h
      have hgt := h.2
      simp only [Int64.le_iff_toInt_le, Int64.lt_iff_toInt_lt, gt_iff_lt] at hl hgt ⊢
      omega
    · exact supersedingEntry_ge task place role l e

/-- No ordinary start is owed at `task`'s `place` and `role` above `e`: the read answers `e`. -/
theorem supersedingEntry_eq_iff (task : String) (place : Int64) (role : String) :
    ∀ (l : List Owed) (e : Int64), supersedingEntry l task place role e = e ↔
      ∀ o ∈ l, o.auxiliary = false → o.task = task → o.place = place → o.role = role → o.entry ≤ e
  | [], e => by simp [supersedingEntry_nil]
  | o :: l, e => by
    rw [supersedingEntry_cons]
    split
    · next h =>
      simp only [Bool.and_eq_true, Bool.not_eq_true', beq_iff_eq, decide_eq_true_eq] at h
      obtain ⟨⟨⟨⟨ha, h1⟩, h2⟩, h3⟩, h4⟩ := h
      constructor
      · intro heq
        have hl := supersedingEntry_ge task place role l o.entry
        rw [heq] at hl
        simp only [Int64.le_iff_toInt_le, Int64.lt_iff_toInt_lt, gt_iff_lt] at hl h4
        omega
      · intro hall
        have := hall o List.mem_cons_self ha h1 h2 h3
        simp only [Int64.le_iff_toInt_le, Int64.lt_iff_toInt_lt, gt_iff_lt] at this h4
        omega
    · next h =>
      rw [supersedingEntry_eq_iff task place role l e]
      constructor
      · intro hall o' ho' ha h1 h2 h3
        rcases List.mem_cons.mp ho' with rfl | hm
        · simp only [ha, Bool.not_false, h1, h2, h3, beq_self_eq_true, Bool.true_and, decide_eq_true_eq] at h
          simp only [gt_iff_lt, Int64.not_lt] at h
          exact h
        · exact hall o' hm ha h1 h2 h3
      · intro hall o' hm ha h1 h2 h3
        exact hall o' (List.mem_cons_of_mem _ hm) ha h1 h2 h3

/-- An ordinary start is owed at `task`'s `place` and `role` above `e`: the read answers above `e`. -/
theorem supersedingEntry_gt_iff (owed : List Owed) (task : String) (place : Int64) (role : String) (e : Int64) :
    supersedingEntry owed task place role e > e ↔
      ∃ o ∈ owed, o.auxiliary = false ∧ o.task = task ∧ o.place = place ∧ o.role = role ∧ o.entry > e := by
  have hge := supersedingEntry_ge task place role owed e
  have hiff := supersedingEntry_eq_iff task place role owed e
  constructor
  · intro hgt
    have hne : supersedingEntry owed task place role e ≠ e := by
      intro heq; rw [heq] at hgt
      simp only [gt_iff_lt, Int64.lt_iff_toInt_lt] at hgt; omega
    obtain ⟨o, ho, ha, h1, h2, h3, h4⟩ :
        ∃ o ∈ owed, o.auxiliary = false ∧ o.task = task ∧ o.place = place ∧ o.role = role ∧ ¬ o.entry ≤ e :=
      Classical.byContradiction fun hn => hne (hiff.mpr fun o ho ha h1 h2 h3 =>
        Classical.byContradiction fun h4 => hn ⟨o, ho, ha, h1, h2, h3, h4⟩)
    refine ⟨o, ho, ha, h1, h2, h3, ?_⟩
    simp only [Int64.le_iff_toInt_le, gt_iff_lt, Int64.lt_iff_toInt_lt] at h4 ⊢
    omega
  · rintro ⟨o, ho, ha, h1, h2, h3, h4⟩
    have hne : supersedingEntry owed task place role e ≠ e := by
      intro heq
      have := (hiff.mp heq) o ho ha h1 h2 h3
      simp only [Int64.le_iff_toInt_le, gt_iff_lt, Int64.lt_iff_toInt_lt] at this h4
      omega
    simp only [Int64.le_iff_toInt_le, gt_iff_lt, Int64.lt_iff_toInt_lt, ne_eq] at hge hne ⊢
    have : (supersedingEntry owed task place role e).toInt ≠ e.toInt := fun h => hne (Int64.toInt_inj.mp h)
    omega

/-- `runsStep` is doc.go's "runs that step": the task does not wait for its agent, and no start of it at `place` and
the step's role is owed above the entry of its run of the highest entry there (0 where it has none). -/
theorem runsStep_iff (s : State) (t : Task) (place : Int64) (step : LineStep) :
    runsStep s t place step = true ↔ t.wait ≠ WaitAgent ∧ ∀ o ∈ s.owed,
      o.auxiliary = false → o.task = t.id → o.place = place → o.role = step.role →
      o.entry ≤ (entryRun s.runs t.id place step.role).1.entry := by
  unfold runsStep
  simp only [Bool.and_eq_true, bne_iff_ne, ne_eq, beq_iff_eq, supersedingEntry_eq_iff]

example :
    let o : Owed := { (default : Owed) with task := "t", place := 1, role := Tester, entry := 2, auxiliary := true }
    supersedingEntry [o] "t" 1 Tester 1 = 1 ∧
      supersedingEntry [{ o with auxiliary := false }] "t" 1 Tester 1 = 2 := by
  decide +kernel

/-- info: 'Workflow.supersedingEntry_eq_iff' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms supersedingEntry_eq_iff
/-- info: 'Workflow.supersedingEntry_gt_iff' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms supersedingEntry_gt_iff
/-- info: 'Workflow.runsStep_iff' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms runsStep_iff

end Workflow
