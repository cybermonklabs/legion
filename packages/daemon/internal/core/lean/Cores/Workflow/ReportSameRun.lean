import Cores.Workflow.Progress
import Cores.Workflow.CaseRules
import Cores.Workflow.C5Frames
import Cores.Workflow.Rows.InputsOf

/-!
# What the core reads of a completion its run sends (INFRA-6532)

M3 (`Progress.NextMove.report`) counts an owed report only where the core's report step takes some completion its run
can send (`Progress.ReportOpen`, `Progress.RunSends`, LEGION 2026-12-20 11:08:59Z). A completion's task, role, claim
and entry are the daemon's (`api/handoff.go:576-581`); every other field is the worker's. This module states that the
core's case readings of a completion read those four fields alone (`case_same`), so a refusal that reads only the case
readings and the state refuses every completion of the run, and it refutes `NextMove` for a started task that waits for
nothing by its cases (`not_nextMove_idle`). The witnesses that use it are in `Witnesses/ReportRefusals.lean`.
-/

namespace Workflow.Progress.SameRun

/-- The completion of the open run `o` that names only what the daemon stamps (`RunSends`): its task, role, claim and
entry, and the generation its claim serves. -/
def sendOf (o : OpenRun) : Report :=
  { (default : Report) with
    task := o.task, role := o.role, claim := o.claim, entry := o.entry, generation := o.generation,
    serving := o.generation }

theorem sendOf_sends (o : OpenRun) : RunSends o (sendOf o) := ⟨rfl, rfl, rfl, rfl, rfl, rfl⟩

/-- info: 'Workflow.Progress.SameRun.sendOf_sends' does not depend on any axioms -/
#guard_msgs in #print axioms sendOf_sends

/-- Two completions of one run: one task, role, claim and entry. -/
def SameRun (r r' : Report) : Prop :=
  r.task = r'.task ∧ r.role = r'.role ∧ r.claim = r'.claim ∧ r.entry = r'.entry

theorem sameRun_of_sends {o : OpenRun} {r : Report} (h : RunSends o r) : SameRun r (sendOf o) :=
  ⟨h.1, h.2.1, h.2.2.1, h.2.2.2.1⟩

/-- info: 'Workflow.Progress.SameRun.sameRun_of_sends' does not depend on any axioms -/
#guard_msgs in #print axioms sameRun_of_sends

/-- A completion that names its task is of that task (`CaseRules.scopeOf`), whatever else it names. -/
theorem scopeTask_same (s : State) {r r' : Report} (h : SameRun r r') (hne : r.task ≠ "") :
    scopeTask s r = scopeTask s r' := by
  have hne' : r'.task ≠ "" := h.1 ▸ hne
  rw [CaseRules.scopeTask_rule, CaseRules.scopeTask_rule]
  unfold CaseRules.scopeOf
  by_cases hp : CaseRules.NoPlanRows s
  · rw [CaseRules.ite_t hp, CaseRules.ite_t hp]
  · rw [CaseRules.ite_f hp, CaseRules.ite_f hp, CaseRules.ite_t hne, CaseRules.ite_t hne', h.1]

/-- info: 'Workflow.Progress.SameRun.scopeTask_same' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms scopeTask_same

/-- A completion's run (`CaseRules.ownRun`) reads its claim, role and entry alone. -/
theorem ownRun_same (s : State) {r r' : Report} (h : SameRun r r') :
    CaseRules.ownRun s r = CaseRules.ownRun s r' := by
  unfold CaseRules.ownRun
  simp only [h.2.1, h.2.2.1, h.2.2.2]

/-- info: 'Workflow.Progress.SameRun.ownRun_same' depends on axioms: [propext, Quot.sound] -/
#guard_msgs in #print axioms ownRun_same

/-- The phase a completion reports (`reportedPhase`) reads its run alone. -/
theorem reportedPhase_same (s : State) {r r' : Report} (h : SameRun r r') (p : Phase) :
    reportedPhase s r p = reportedPhase s r' p := by
  rw [CaseRules.reportedPhase_rule, CaseRules.reportedPhase_rule]
  unfold CaseRules.reportedOf
  rw [ownRun_same s h]

/-- info: 'Workflow.Progress.SameRun.reportedPhase_same' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms reportedPhase_same

/-- **The core's case readings of a completion read its run alone**: two completions of one run, the task named, stand
at the same task, row, run, phase and currency (`Case`, `ProofsBase.lean:34-63`), whatever key, commit, verdict, failed
tasks, body, rating, read or write result each carries. -/
theorem case_same (s : State) {r r' : Report} (h : SameRun r r') (hne : r.task ≠ "") :
    Case.task s r = Case.task s r' ∧ Case.row s r = Case.row s r' ∧ Case.entry s r = Case.entry s r' ∧
      Case.stands s r = Case.stands s r' ∧ Case.current s r = Case.current s r' := by
  have hs := scopeTask_same s h hne
  have hp := reportedPhase_same s h
  have hr := h.2.1
  refine ⟨?_, ?_, ?_, ?_, ?_⟩ <;>
    simp only [Case.task, Case.index, Case.row, Case.entry, Case.entryOf, Case.entryAt, Case.place, Case.stands,
      Case.current, Case.reported, hs, hp, hr]

/-- info: 'Workflow.Progress.SameRun.case_same' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms case_same

/-- A completion of a task that waits for nothing is no late review (`lateReviewReport` reads a task waiting for its
attestation). -/
theorem late_idle {s : State} {r : Report} (h : (Case.task s r).wait = "") : Case.late s r = false := by
  have hw : ((Case.task s r).wait == WaitAttestation) = false := by rw [h]; decide
  show (Case.current s r && lateReviewReport s (Case.task s r) (Case.row s r) (Case.entry s r) r) = false
  unfold lateReviewReport
  simp only [hw, Bool.and_false, Bool.false_and]

/-- info: 'Workflow.Progress.SameRun.late_idle' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms late_idle

/-- No owed report of `t` is open where the core refuses every completion of each open run at its place, read on the
state loaded for a report of `t` (`loadFor`, as `ReportOpen` reads it). -/
theorem not_reportOpen {s : State} {t : Task}
    (h : ∀ o ∈ s.openRuns, o.task = t.id → o.place = t.«at» → o.generation = s.generation →
      ∀ r, RunSends o r → ¬ Taken (loadFor s t) r) : ¬ ReportOpen s t := by
  rintro ⟨o, ho, h1, h2, h3, -, r, hr, hT⟩
  exact h o ho h1 h2 h3 r hr hT

/-- info: 'Workflow.Progress.SameRun.not_reportOpen' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms not_reportOpen

/-- An idle started task has no next move when its direct moves are absent, its closed pull request is of another
non-merging task, and each unpassed join input has no next move. -/
theorem not_nextMove_idle {reaches : Notice → Prop} {s : State} {t : Task} (hI : Idle t) (hU : ¬ Unstarted t)
    (hS : ¬ StartOwed s t) (hR : ¬ ReportOpen s t) (hA : phaseAt t ≠ Accepting) (hM : phaseAt t ≠ Merging)
    (hT : ¬ ReportTaken s t) (hC : s.pullRequest.state = PullRequestClosed → s.pullRequest.task ≠ t.id)
    (hW : ∀ u ∈ s.tasks, u.id ∈ joinIds s.tasks t → (stepsPassed u = false ∨ u.passedHead = "") →
      ¬ NextMove reaches s u) : ¬ NextMove reaches s t := by
  have hN : ¬ Attesting t := by
    rintro (h | ⟨-, h⟩)
    · exact absurd (hI.1.symm.trans h) (by decide)
    · exact absurd (hI.2.symm.trans h) (by decide)
  intro h
  cases h with
  | owed _ hs => exact hS hs
  | held _ _ hw _ _ _ _ _ => exact absurd (hI.2.symm.trans hw) (by decide)
  | report _ _ hr => exact hR hr
  | read ha _ => exact hN ha
  | join _ hw => exact absurd (hI.2.symm.trans hw) (by decide)
  | waitsOn ha _ _ => exact hN ha
  | waitsOnInput _ _ _ _ _ _ hu hid _ hbad _ hnext => exact hW _ hu hid hbad hnext
  | needsWait hu _ _ _ _ => exact hU hu
  | notice _ hn _ =>
    cases hn with
    | acceptance _ hp => exact hA hp
    | pullRequestElsewhere _ _ ht => exact hT ht
    | mergedIntoIssueBase _ hp _ _ => exact hM hp
    | closeHeld _ hp _ _ _ => exact hM hp
    | pullRequestClosed _ hs hc =>
      rcases hs with hm | ht
      · exact hM hm
      · exact hC hc ht
    | reviewRound _ _ ht => exact hT ht
  | mergeQueued hm => exact hM hm.2.1
  | startReady hu _ => exact hU hu

/-- info: 'Workflow.Progress.SameRun.not_nextMove_idle' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms not_nextMove_idle

/-- If every join input passed at a recorded head, no unpassed input supplies a next move. -/
theorem ready_inputs_no_moves {reaches : Notice → Prop} {s : State} {t : Task}
    (h : ∀ u ∈ s.tasks, u.id ∈ joinIds s.tasks t → ¬ (stepsPassed u = false ∨ u.passedHead = "")) :
    ∀ u ∈ s.tasks, u.id ∈ joinIds s.tasks t → (stepsPassed u = false ∨ u.passedHead = "") →
      ¬ NextMove reaches s u := by
  intro u hu hid hbad _
  exact h u hu hid hbad

/-- info: 'Workflow.Progress.SameRun.ready_inputs_no_moves' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms ready_inputs_no_moves

/-! ## Input edges descend the needs rank -/

/-- A task identifier below `R` that is a need of a task in the plan. -/
def RankOK (tasks : List Task) (rank : String → Nat) (R : Nat) (x : String) : Prop :=
  rank x < R ∧ ∃ w ∈ tasks, x ∈ w.needs

theorem taskOf_found {tasks : List Task} {id : String} (h : (taskOf tasks id).2 = true) :
    (taskOf tasks id).1 ∈ tasks ∧ (taskOf tasks id).1.id = id := by
  unfold taskOf at h ⊢
  by_cases hk : (taskIndex tasks id).2 = true
  · simp only [hk, ↓reduceIte] at h ⊢
    exact ⟨(C5Frames.taskIndex_found hk).2.1, (C5Frames.taskIndex_found hk).2.2⟩
  · simp [hk] at h

/-- info: 'Workflow.Progress.SameRun.taskOf_found' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms taskOf_found

/-- Each identifier found while visiting an input stays below the original task's rank. -/
theorem visitInputs_rank (tasks : List Task) (rank : String → Nat) (R : Nat)
    (hrank : ∀ t ∈ tasks, ∀ n ∈ t.needs, rank n < rank t.id) :
    ∀ (fuel : Nat) (id : String) (acc : List String × List String), RankOK tasks rank R id →
      (∀ x ∈ acc.2, RankOK tasks rank R x) → ∀ x ∈ (visitInputs tasks fuel id acc).2, RankOK tasks rank R x
  | 0, _, _, _, h => h
  | fuel + 1, id, (seen, found), hid, h => by
    unfold visitInputs
    by_cases hs : seen.contains id = true
    · simp only [hs, ↓reduceIte]; exact h
    · simp only [hs, Bool.false_eq_true, ↓reduceIte]
      rcases hto : taskOf tasks id with ⟨u, ok⟩
      simp only
      by_cases hok : ok = true
      · have hu := taskOf_found (tasks := tasks) (id := id) (by rw [hto]; exact hok)
        rw [hto] at hu
        simp only [hok, Bool.not_true, Bool.false_eq_true, ↓reduceIte]
        split
        · intro x hx
          rcases List.mem_append.mp hx with hx | hx
          · exact h x hx
          · rw [List.mem_singleton.mp hx]; exact hid
        · have hfold : ∀ (l : List String), (∀ n ∈ l, n ∈ u.needs) → ∀ (a : List String × List String),
              (∀ x ∈ a.2, RankOK tasks rank R x) →
              ∀ x ∈ (l.foldl (fun acc need => visitInputs tasks fuel need acc) a).2, RankOK tasks rank R x := by
            intro l
            induction l with
            | nil => intro _ a ha; exact ha
            | cons n l ih =>
              intro hl a ha
              refine ih (fun m hm => hl m (List.mem_cons_of_mem _ hm)) _
                (visitInputs_rank tasks rank R hrank fuel n a ?_ ha)
              have hn := hl n (List.mem_cons_self ..)
              refine ⟨?_, u, hu.1, hn⟩
              have := hrank u hu.1 n hn
              rw [hu.2] at this
              exact Nat.lt_trans this hid.1
          exact hfold u.needs (fun _ h => h) _ h
      · simp only [Bool.not_eq_true] at hok
        simp only [hok, Bool.not_false, ↓reduceIte]
        exact h

/-- info: 'Workflow.Progress.SameRun.visitInputs_rank' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms visitInputs_rank

/-- An implementation input of a task in the plan is below it in every rank satisfying `NeedsAcyclic`. -/
theorem implementationInputs_rank {tasks : List Task} {rank : String → Nat}
    (hrank : ∀ t ∈ tasks, ∀ n ∈ t.needs, rank n < rank t.id) {t : Task} (ht : t ∈ tasks) :
    ∀ x ∈ implementationInputs tasks t, RankOK tasks rank (rank t.id) x := by
  unfold implementationInputs
  simp only [Id.run_bind]
  generalize hacc : (forIn t.needs (([], []) : List String × List String) fun need r =>
    (pure (ForInStep.yield (visitInputs tasks (needsFuel tasks t) need r)) : Id _)) = acc
  have hok : ∀ x ∈ acc.2, RankOK tasks rank (rank t.id) x := by
    rw [← hacc]
    have key : ∀ (l : List String), (∀ n ∈ l, n ∈ t.needs) → ∀ (a : List String × List String),
        (∀ x ∈ a.2, RankOK tasks rank (rank t.id) x) →
        ∀ x ∈ (Id.run (forIn l a fun need r =>
          (pure (ForInStep.yield (visitInputs tasks (needsFuel tasks t) need r)) : Id _))).2,
          RankOK tasks rank (rank t.id) x := by
      intro l
      induction l with
      | nil => intro _ a ha; exact ha
      | cons n l ih =>
        intro hl a ha
        rw [List.forIn_cons]
        refine ih (fun m hm => hl m (List.mem_cons_of_mem _ hm)) _
          (visitInputs_rank tasks rank (rank t.id) hrank _ n a ?_ ha)
        have hn := hl n (List.mem_cons_self ..)
        exact ⟨hrank t ht n hn, t, ht, hn⟩
    exact key t.needs (fun _ h => h) _ (fun x hx => by simp at hx)
  have hloop : ∀ (l : List Task) (init : List String),
      (forIn (m := Id) l init fun u r =>
        if acc.2.contains u.id = true then pure (ForInStep.yield (r ++ [u.id])) else pure (ForInStep.yield r)) =
        init ++ (l.filter (fun u => acc.2.contains u.id)).map (·.id) := by
    intro l
    induction l with
    | nil => intro init; simp; rfl
    | cons u l ih =>
      intro init
      rw [List.forIn_cons]
      by_cases hc : acc.2.contains u.id = true
      · have hc' : u.id ∈ acc.2 := by simpa using hc
        simp only [hc, ↓reduceIte, pure_bind]
        rw [ih]
        simp [hc']
      · have hc' : u.id ∉ acc.2 := by simpa using hc
        simp only [hc, Bool.false_eq_true, ↓reduceIte, pure_bind]
        rw [ih]
        simp [hc']
  simp only [Rows.id_run] at hloop ⊢
  intro x hx
  rw [hloop tasks []] at hx
  change x ∈ [] ++ (tasks.filter (fun u => acc.2.contains u.id)).map (·.id) at hx
  rw [List.nil_append] at hx
  obtain ⟨u, hu, rfl⟩ := List.mem_map.mp hx
  exact hok u.id (by simpa using (List.mem_filter.mp hu).2)

/-- info: 'Workflow.Progress.SameRun.implementationInputs_rank' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms implementationInputs_rank

/-- The need-or-implementation-input relation on tasks of an acyclic plan is well founded. -/
theorem inputEdge_wellFounded (s : State) (h : NeedsAcyclic s) :
    WellFounded (fun (u t : {t : Task // t ∈ s.tasks}) =>
      u.val.id ∈ t.val.needs ++ implementationInputs s.tasks t.val) := by
  obtain ⟨rank, hrank⟩ := h
  refine Subrelation.wf ?_ (measure (fun (t : {t : Task // t ∈ s.tasks}) => rank t.val.id)).wf
  intro u t h
  rcases List.mem_append.mp h with hn | hi
  · exact hrank t.val t.property u.val.id hn
  · exact (implementationInputs_rank hrank t.property u.val.id hi).1

/-- info: 'Workflow.Progress.SameRun.inputEdge_wellFounded' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms inputEdge_wellFounded

/-- The join-input relation is well founded too; `joinIds` removes carried unmerged needs from the input edges. -/
theorem joinInputEdge_wellFounded (s : State) (h : NeedsAcyclic s) :
    WellFounded (fun (u t : {t : Task // t ∈ s.tasks}) => u.val.id ∈ joinIds s.tasks t.val) := by
  refine Subrelation.wf ?_ (inputEdge_wellFounded s h)
  intro u t hu
  unfold joinIds at hu
  exact (List.mem_filter.mp hu).1

/-- info: 'Workflow.Progress.SameRun.joinInputEdge_wellFounded' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms joinInputEdge_wellFounded

/-- Every join id names a task when the plan contract holds. Thus an unready join cannot be caused by a missing id. -/
theorem joinInput_exists {s : State} (h : Contract s) {t : Task} (ht : t ∈ s.tasks) :
    ∀ id ∈ joinIds s.tasks t, ∃ u ∈ s.tasks, u.id = id := by
  obtain ⟨hrows, -, -, -, -, -, -, -, -, hneeds, -, -, -, -, -⟩ := h
  intro id hid
  unfold joinIds at hid
  rcases List.mem_append.mp (List.mem_filter.mp hid).1 with hn | hi
  · exact hneeds t ht id hn
  · obtain ⟨u, hu, he, -⟩ := (Rows.implementationInputs_spec s.tasks t hrows.1).2 id hi
    exact ⟨u, hu, he⟩

/-- info: 'Workflow.Progress.SameRun.joinInput_exists' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms joinInput_exists

end Workflow.Progress.SameRun
