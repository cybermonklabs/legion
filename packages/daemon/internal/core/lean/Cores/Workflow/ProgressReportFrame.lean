import Cores.Workflow.C5Reach
import Cores.Workflow.CaseRules

/-!
# The run a report reads

`report` reads the run of the reporting role at its task's place (`entryRun`), or, where the role has no place in the
task's line, the report's own run where it is a run of that task and role (`ownRunOn`): `Case.entry`. Rules 7 to 8
check the report against the same run, or, where the role has no place, the role's run of the highest entry on the
issue (`roleEntryRun`): `Case.checked`. Where either found one, that run is a run of the record, of the reporting role,
and its entry is at most the role's highest (`highestEntry`); where it found none, it is the zero run, of entry 0. A
report behind the checked entry owes that run's entry again (`Step.lean:644-661` on #10082's core), so these are what
the owe keeps of `Contract` (`OwesApart`, `EntriesBelow`, `RunsApart`).
-/

namespace Workflow.ProgressReport

open Workflow

theorem entryRun_spec (runs : List Run) (task : String) (place : Int64) (role : String) :
    ((entryRun runs task place role).2 = false → (entryRun runs task place role).1 = default) ∧
    ((entryRun runs task place role).2 = true → (entryRun runs task place role).1 ∈ runs ∧
      (entryRun runs task place role).1.task = task ∧ (entryRun runs task place role).1.place = place ∧
      (entryRun runs task place role).1.role = role) := by
  unfold entryRun
  simp only [Id.run_bind]
  generalize hres : (forIn runs ((default : Run), false) _ : Id (Run × Bool)) = res
  suffices h : (res.2 = false → res.1 = default) ∧
      (res.2 = true → res.1 ∈ runs ∧ res.1.task = task ∧ res.1.place = place ∧ res.1.role = role) by
    exact h
  rw [← hres]
  refine C5Reach.forIn_keep (fun p : Run × Bool => (p.2 = false → p.1 = default) ∧
      (p.2 = true → p.1 ∈ runs ∧ p.1.task = task ∧ p.1.place = place ∧ p.1.role = role))
    ⟨fun _ => rfl, fun h => absurd h (by decide)⟩ ?_
  intro x hx b hb
  try dsimp only
  split
  · rename_i hc
    simp only [Bool.and_eq_true, beq_iff_eq, Bool.or_eq_true, Bool.not_eq_true'] at hc
    exact ⟨fun h => by simp at h, fun _ => ⟨hx, hc.1.1.1, hc.1.1.2, hc.1.2⟩⟩
  · exact hb

theorem roleEntryRun_spec (runs : List Run) (role : String) :
    ((roleEntryRun runs role).2 = false → (roleEntryRun runs role).1 = default) ∧
    ((roleEntryRun runs role).2 = true → (roleEntryRun runs role).1 ∈ runs ∧
      (roleEntryRun runs role).1.role = role) := by
  unfold roleEntryRun
  simp only [Id.run_bind]
  generalize hres : (forIn runs ((default : Run), false) _ : Id (Run × Bool)) = res
  suffices h : (res.2 = false → res.1 = default) ∧ (res.2 = true → res.1 ∈ runs ∧ res.1.role = role) by
    exact h
  rw [← hres]
  refine C5Reach.forIn_keep (fun p : Run × Bool => (p.2 = false → p.1 = default) ∧
      (p.2 = true → p.1 ∈ runs ∧ p.1.role = role))
    ⟨fun _ => rfl, fun h => absurd h (by decide)⟩ ?_
  intro x hx b hb
  try dsimp only
  split
  · rename_i hc
    simp only [Bool.and_eq_true, beq_iff_eq] at hc
    exact ⟨fun h => by simp at h, fun _ => ⟨hx, hc.1⟩⟩
  · exact hb

/-- The role's highest entry is at least the entry of each of its runs. -/
theorem le_highestEntry {runs : List Run} {u : Run} (hu : u ∈ runs) (role : String) (hr : u.role = role) :
    u.entry ≤ highestEntry runs role := by
  unfold highestEntry
  simp only [Id.run_bind]
  suffices h : ∀ (l : List Run) (init : Int64), u ∈ l →
      u.entry ≤ (forIn l init fun run r => if (run.role == role && decide (run.entry > r)) = true then
        pure (ForInStep.yield run.entry) else pure (ForInStep.yield r) : Id Int64).run ∧
      ∀ (l' : List Run) (i : Int64), i ≤ (forIn l' i fun run r =>
        if (run.role == role && decide (run.entry > r)) = true then
        pure (ForInStep.yield run.entry) else pure (ForInStep.yield r) : Id Int64).run by
    exact (h runs 0 hu).1
  have mono : ∀ (l' : List Run) (i : Int64), i ≤ (forIn l' i fun run r =>
      if (run.role == role && decide (run.entry > r)) = true then
      pure (ForInStep.yield run.entry) else pure (ForInStep.yield r) : Id Int64).run := by
    intro l'
    induction l' with
    | nil => intro i; exact Int64.le_refl _
    | cons x l' ih =>
      intro i
      rw [List.forIn_cons]
      split
      · rename_i hc
        simp only [Bool.and_eq_true, decide_eq_true_eq] at hc
        exact Int64.le_trans (Int64.le_of_lt hc.2) (ih _)
      · exact ih _
  intro l
  induction l with
  | nil => intro _ h; exact absurd h List.not_mem_nil
  | cons x l ih =>
    intro init hm
    refine ⟨?_, mono⟩
    rw [List.forIn_cons]
    rcases List.mem_cons.mp hm with rfl | hm
    · split
      · exact mono _ _
      · rename_i hc
        simp only [hr, beq_self_eq_true, Bool.true_and, decide_eq_true_eq] at hc
        exact Int64.le_trans (Int64.not_lt.mp hc) (mono _ _)
    · split
      · exact (ih _ hm).1
      · exact (ih _ hm).1

/-- The run a report reads, where it has an entry, is a run of the record of the reporting role. -/
theorem entry_spec (s : State) (r : Report) (h : (Case.entry s r).entry ≠ 0) :
    Case.entry s r ∈ s.runs ∧ (Case.entry s r).role = r.role := by
  unfold Case.entry Case.entryOf
  split
  · rename_i hp
    rcases hv : CaseRules.ownRunOf s r (Case.task s r) with _ | v
    · exfalso
      simp only [Case.entry, Case.entryOf, hp, ↓reduceIte, CaseRules.ownRunOn_rule, hv, Option.getD_none] at h
      exact h rfl
    · rw [CaseRules.ownRunOn_rule, hv]
      obtain ⟨hm, -, hr⟩ := CaseRules.ownRunOf_spec hv
      exact ⟨hm, hr⟩
  · obtain ⟨h0, h1⟩ := entryRun_spec s.runs (Case.task s r).id (Case.place s r) r.role
    by_cases hr : (entryRun s.runs (Case.task s r).id (Case.place s r) r.role).2 = true
    · exact ⟨(h1 hr).1, (h1 hr).2.2.2⟩
    · have := h0 (by simpa using hr)
      simp only [Case.entry, Case.entryOf] at h
      rename_i hp
      simp only [hp, Bool.false_eq_true, ↓reduceIte, this] at h
      exact absurd rfl h

/-- The run rules 7 to 8 check a report against, where it has an entry, is a run of the record of the reporting role. -/
theorem checked_spec (s : State) (r : Report) (h : (Case.checked s r).entry ≠ 0) :
    Case.checked s r ∈ s.runs ∧ (Case.checked s r).role = r.role := by
  unfold Case.checked Case.checkedOf
  split
  · obtain ⟨h0, h1⟩ := roleEntryRun_spec s.runs r.role
    by_cases hr : (roleEntryRun s.runs r.role).2 = true
    · exact h1 hr
    · have := h0 (by simpa using hr)
      simp only [Case.checked, Case.checkedOf] at h
      rename_i hp
      simp only [hp, ↓reduceIte, this] at h
      exact absurd rfl h
  · obtain ⟨h0, h1⟩ := entryRun_spec s.runs (Case.task s r).id (Case.place s r) r.role
    by_cases hr : (entryRun s.runs (Case.task s r).id (Case.place s r) r.role).2 = true
    · exact ⟨(h1 hr).1, (h1 hr).2.2.2⟩
    · have := h0 (by simpa using hr)
      simp only [Case.checked, Case.checkedOf] at h
      rename_i hp
      simp only [hp, Bool.false_eq_true, ↓reduceIte, this] at h
      exact absurd rfl h

/-! ## The return a report names -/

private theorem returnTo_is_ne : toString "returnTo is " ≠ "" := by decide

theorem returnNoPlanWords_ne (n : Int64) (issue : String) : returnNoPlanWords n issue ≠ "" := by
  intro h
  have := congrArg String.length h
  simp [returnNoPlanWords, returnTo_is_ne] at this

theorem returnNoStepWords_ne (n : Int64) (task issue : String) (reported : Phase) (roles : String) :
    returnNoStepWords n task issue reported roles ≠ "" := by
  intro h
  have := congrArg String.length h
  simp [returnNoStepWords, returnTo_is_ne] at this

theorem returnPastWords_ne (n : Int64) (task issue : String) (steps : Int64) (sent : String) :
    returnPastWords n task issue steps sent ≠ "" := by
  intro h
  have := congrArg String.length h
  simp [returnPastWords, returnTo_is_ne] at this

theorem returnNotBeforeWords_ne (n : Int64) (role task issue sent : String) :
    returnNotBeforeWords n role task issue sent ≠ "" := by
  intro h
  have := congrArg String.length h
  simp [returnNotBeforeWords, returnTo_is_ne] at this

private theorem pure_ne {x : String} (hx : x ≠ "") : (pure x : Id String) ≠ "" := hx

/-- A return the copy does not refuse names a place before the site that failed. -/
theorem returnRefusal_lt (t : Task) (site : Int64) (issue : String) (rep : Phase) (n : Int64)
    (h : returnRefusal issue t site rep n = "") : n < site := by
  refine Classical.byContradiction fun hlt => ?_
  have hge : n ≥ site := Int64.not_lt.mp hlt
  unfold returnRefusal at h
  simp only [Id.run] at h
  by_cases h1 : (t.id == "") = true
  · simp only [h1, ↓reduceIte] at h
    exact returnNoPlanWords_ne _ _ h
  simp only [h1, Bool.false_eq_true, ↓reduceIte] at h
  by_cases h2 : (site == 0) = true
  · simp only [h2, ↓reduceIte] at h
    generalize (forIn t.line (([] : List String), (1 : Int64)) _ : Id (List String × Int64)) = X at h
    exact returnNoStepWords_ne n t.id issue rep _ h
  simp only [h2, Bool.false_eq_true, ↓reduceIte, hge] at h
  repeat' split at h
  all_goals first
    | with_reducible exact absurd h (pure_ne (returnPastWords_ne _ _ _ _ _))
    | with_reducible exact absurd h (pure_ne (returnNotBeforeWords_ne _ _ _ _ _))

/-- A place after 0 and before a task's place at a step is a step of its line. -/
theorem stepAt_before {t : Task} {p : Int64} (hok : (stepAt t t.«at»).2 = true) (hp : 0 < p)
    (hlt : p < t.«at») : (stepAt t p).2 = true := by
  unfold stepAt at hok ⊢
  by_cases h1 : t.«at» < 1 ∨ t.«at» > Int64.ofNat t.line.length
  · simp [h1] at hok
  · simp only [not_or] at h1
    have : ¬ (p < 1 ∨ p > Int64.ofNat t.line.length) := by
      rintro (h | h)
      · rw [Int64.lt_iff_toInt_lt] at hp h
        simp at hp h
        omega
      · apply h1.2
        show Int64.ofNat t.line.length < t.«at»
        have h' : Int64.ofNat t.line.length < p := h
        rw [Int64.lt_iff_toInt_lt] at hlt h' ⊢
        omega
    simp [this]

/-- A taken report's explicit return is strictly before its reporting site. -/
theorem returnTo_lt {s : State} {r : Report} (h : Taken s r) (hp : 0 < r.returnTo) :
    r.returnTo < site s r := by
  have hn : ¬ ReturnRefused s r := fun hr => h.2 (Or.inr (Or.inr (Or.inr (Or.inl hr))))
  have he : returnRefusal s.issue (Case.task s r) (site s r) (Case.reported s r) r.returnTo = "" :=
    Classical.byContradiction fun hw => hn ⟨hp, hw⟩
  exact returnRefusal_lt _ _ _ _ _ he

/-- At an active step, rule 9a makes a current report's site the task's place. -/
theorem returnTo_lt_active {s : State} {r : Report} (h : Taken s r) (hC : Current s r)
    (hok : (stepAt (Case.task s r) (Case.task s r).«at»).2 = true) (hp : 0 < r.returnTo) :
    r.returnTo < (Case.task s r).«at» := by
  have hat : 1 ≤ (Case.task s r).«at» := by
    by_cases hlt : (Case.task s r).«at» < 1
    · have hof : (decide ((Case.task s r).«at» < 1) ||
          decide ((Case.task s r).«at» > Int64.ofNat (Case.task s r).line.length)) = true := by
        simp only [hlt, decide_true, Bool.true_or]
      unfold stepAt at hok
      rw [if_pos hof] at hok
      cases hok
    · exact Int64.not_lt.mp hlt
  have hplaced : Case.placed s r = true := by
    by_cases he : Case.placed s r = true
    · exact he
    · exact (h.1.2.2.2 ⟨beq_iff_eq.mp hC, Bool.eq_false_iff.mpr he⟩).elim
  have hsite : site s r = (Case.task s r).«at» := CaseRules.active_of_reportPlaced hplaced hat
  rw [← hsite]
  exact returnTo_lt h hp

private def placeZero : State :=
  { (default : State) with
    issue := "LEG-7"
    generation := 3
    tasks := [{ (default : Task) with
      id := "a"
      state := TaskRunning
      line := [{ (default : LineStep) with phase := Implementing, role := Implementer, implements := true },
               { (default : LineStep) with phase := Testing, role := Tester, claim := "tester" }] }]
    runs := [{ (default : Run) with
      task := "a"
      place := 2
      role := Tester
      claim := "tester"
      entry := 1
      given := true
      phase := Admitted }] }

private def placeZeroReport (target : Int64) : Report :=
  { (default : Report) with
    key := "fail"
    task := "a"
    role := Tester
    claim := "tester"
    generation := 3
    serving := 3
    entry := 1
    verdict := VerdictFail
    returnTo := target }

/-- Rule 9a exempts place zero, so a current report at that place can name a positive target
before its run's place, or be refused for naming the run's place itself.
Go: `TestCurrentReportAtPlaceZeroValidatesReturnFromItsRun` (job `daemon-go-2gvps`). -/
theorem place_zero_return :
    let r := placeZeroReport 1
    Taken placeZero r ∧ Current placeZero r ∧
      (Case.task placeZero r).«at» = 0 ∧ 0 < r.returnTo ∧ ¬ r.returnTo < (Case.task placeZero r).«at» ∧
      site placeZero r = 2 ∧
      ((report placeZero 200 r).1.tasks.getD 0 default).«at» = 0 ∧
      (rowAt (report placeZero 200 r).1.rows "a" 2 Tester).verdict = VerdictFail ∧
      ReturnRefused placeZero (placeZeroReport 2) ∧ (report placeZero 200 (placeZeroReport 2)).1.rows = [] := by
  decide +kernel

/-- info: 'Workflow.ProgressReport.entry_spec' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms entry_spec
/-- info: 'Workflow.ProgressReport.returnTo_lt' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms returnTo_lt

end Workflow.ProgressReport
