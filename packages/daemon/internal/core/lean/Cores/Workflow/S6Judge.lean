import Cores.Workflow.ProgressReportFrame

/-!
# What the S6 requests decide, read once for every statement over them

The move back, the retry and the lost worker are each a decision (`backwardJudge`, `retryJudge`, `workerLostJudge`)
and its effect (`applyBackward`, `restartOut`). The lemmas here state what a decision that moves or owes reads of its
input; each whole-step statement reads them, so none of them unfolds a decision again.
-/

namespace Workflow.S6Judge

open Workflow

/-! ## The move back -/

/-- What a move back that nothing refuses reads of the task at `ti` it moves to `target`: a task of the input that runs
at a step of its line, of the requester's role, whose work is not on main, in a tree that does not linger, moved to an
earlier place of its line. -/
structure Moves (s : State) (b : Backward) (ti : Nat) (target : Int64) : Prop where
  index : ti < s.tasks.length
  onLine : (stepAt (s.tasks.getD ti default) (s.tasks.getD ti default).«at»).2 = true
  running : (s.tasks.getD ti default).state = TaskRunning
  role : (stepAt (s.tasks.getD ti default) (s.tasks.getD ti default).«at»).1.role = b.role
  notOnMain : onMain (s.tasks.getD ti default) = false
  lingers : s.lingers = false
  pos : 0 < target
  earlier : target < (s.tasks.getD ti default).«at»

theorem stepAt_default_ok (p : Int64) : (stepAt (default : Task) p).2 = false := by
  unfold stepAt
  split
  · rfl
  · rename_i hc
    simp only [Bool.or_eq_true, decide_eq_true_eq, not_or] at hc
    exact absurd (Int64.le_trans (Int64.not_lt.mp hc.1) (Int64.not_lt.mp hc.2)) (by decide)

theorem index_of_onLine {l : List Task} {i : Nat}
    (h : (stepAt (l.getD i default) (l.getD i default).«at»).2 = true) : i < l.length := by
  rcases Nat.lt_or_ge i l.length with hl | hl
  · exact hl
  · have hd : l.getD i default = default := by
      rw [List.getD_eq_getElem?_getD, List.getElem?_eq_none hl]
      rfl
    rw [hd, stepAt_default_ok] at h
    exact absurd h Bool.false_ne_true

theorem roles_contains {t : Task} {stands : Phase} {role : String}
    (h : (backwardRoles t stands).contains role = true) :
    (stepAt t t.«at»).2 = true ∧ t.state = TaskRunning ∧ (stepAt t t.«at»).1.role = role := by
  unfold backwardRoles at h
  split at h
  · rename_i hc
    simp only [Bool.and_eq_true, beq_iff_eq] at hc
    simp only [List.contains_cons, List.contains_nil, Bool.or_false, beq_iff_eq] at h
    exact ⟨hc.1.1, hc.1.2, h.symm⟩
  · simp at h

theorem guard_applied {s : State} {b : Backward} {ti ti' : Nat} {target target' : Int64} {two : List Int64}
    (h : backwardGuard s b ti target two = .applied ti' target') :
    ti' = ti ∧ target' = target ∧
      (backwardRoles (s.tasks.getD ti default) (actStanding (s.tasks.getD ti default))).contains b.role = true ∧
      onMain (s.tasks.getD ti default) = false ∧ s.lingers = false ∧ target ≠ 0 := by
  unfold backwardGuard at h
  dsimp only at h
  split at h
  · exact absurd h (by simp)
  split at h
  · exact absurd h (by simp)
  rename_i h2
  split at h
  · exact absurd h (by simp)
  rename_i h3
  split at h
  · exact absurd h (by simp)
  rename_i h4
  split at h
  · exact absurd h (by simp)
  rename_i h5
  split at h
  · exact absurd h (by simp)
  rename_i h6
  split at h
  · exact absurd h (by simp)
  split at h
  · exact absurd h (by simp)
  simp only [BackwardJudged.applied.injEq] at h
  have hc : (backwardRoles (s.tasks.getD ti default) (actStanding (s.tasks.getD ti default))).contains b.role = true := by
    simpa using h4
  refine ⟨h.1.symm, h.2.symm, hc, by simpa using h5, by simpa using h6, ?_⟩
  intro h0
  have hmem : b.role ∈ backwardRoles (s.tasks.getD ti default) (actStanding (s.tasks.getD ti default)) := by
    simpa using hc
  have hlen : (backwardRoles (s.tasks.getD ti default) (actStanding (s.tasks.getD ti default))).length > 0 :=
    List.length_pos_of_mem hmem
  have h3' : ¬ (two.length = 2) := by
    intro h2'
    apply h2
    simp only [Bool.and_eq_true, beq_iff_eq, decide_eq_true_eq]
    exact ⟨h2', hlen⟩
  apply h3
  simp only [Bool.and_eq_true, beq_iff_eq, bne_iff_ne, ne_eq]
  exact ⟨h0, h3'⟩

theorem earlierFrom_bounds («at» : Int64) (to : Phase) :
    ∀ (l : List LineStep) (p q : Int64), q ∈ earlierFrom «at» to l p → 0 < q ∧ q < «at»
  | [], _, _, h => by simp [earlierFrom] at h
  | step :: rest, p, q, h => by
    unfold earlierFrom at h
    rcases List.mem_append.mp h with h | h
    · split at h
      · rename_i hc
        simp only [Bool.and_eq_true, beq_iff_eq, decide_eq_true_eq] at hc
        simp only [List.mem_singleton] at h
        subst h
        exact ⟨hc.1.2, hc.2⟩
      · simp at h
    · exact earlierFrom_bounds «at» to rest (p + 1) q h

theorem backwardPlace_bounds (t : Task) (stands to : Phase) (h : (backwardPlace t stands to).1 ≠ 0) :
    0 < (backwardPlace t stands to).1 ∧ (backwardPlace t stands to).1 < t.«at» := by
  unfold backwardPlace at h ⊢
  split at h
  · exact absurd rfl h
  rename_i hok
  simp only [hok, Bool.false_eq_true, ↓reduceIte] at ⊢
  dsimp only at h ⊢
  split at h
  · rename_i h1
    simp only [h1, ↓reduceIte]
    have hlen : (earlierFrom t.«at» to t.line 1).length = 1 := by simpa using h1
    obtain ⟨x, hx⟩ := List.length_eq_one_iff.mp hlen
    rw [hx]
    exact earlierFrom_bounds t.«at» to t.line 1 x (by rw [hx]; simp)
  · split at h
    · exact absurd rfl h
    · exact absurd rfl h

theorem returnFits_bounds {t : Task} {n : Int64} (h : backwardReturnFits t n = true) : n < t.«at» := by
  unfold backwardReturnFits at h
  simp only [Bool.and_eq_true, decide_eq_true_eq] at h
  exact h.2

/-- A move back nothing refuses moves a task of the input at a step of its line, of the requester's role, not on main,
in a tree that does not linger, to an earlier place of its line. -/
theorem backwardJudge_applied {s : State} {b : Backward} {ti : Nat} {target : Int64}
    (h : backwardJudge s b = .applied ti target) : Moves s b ti target := by
  have fin : ∀ tg two, backwardGuard s b (backwardScope s b).1 tg two = .applied ti target →
      (tg ≠ 0 → 0 < tg ∧ tg < (s.tasks.getD (backwardScope s b).1 default).«at») → Moves s b ti target := by
    intro tg two hg hb
    obtain ⟨hti, htg, hc, hm, hl, h0⟩ := guard_applied hg
    subst hti
    subst htg
    obtain ⟨hon, hrun, hrole⟩ := roles_contains hc
    exact ⟨index_of_onLine hon, hon, hrun, hrole, hm, hl, (hb h0).1, (hb h0).2⟩
  unfold backwardJudge at h
  dsimp only at h
  split at h
  · exact absurd h (by simp)
  split at h
  · exact absurd h (by simp)
  split at h
  · exact absurd h (by simp)
  split at h
  · exact absurd h (by simp)
  split at h
  · rename_i hr
    split at h
    · exact absurd h (by simp)
    rename_i hfit
    split at h
    · exact absurd h (by simp)
    simp only [Bool.and_eq_true, decide_eq_true_eq, bne_iff_ne, ne_eq] at hr
    have hf : backwardReturnFits (s.tasks.getD (backwardScope s b).1 default) b.returnTo = true := by
      simpa using hfit
    exact fin _ _ h fun _ => ⟨hr.1, returnFits_bounds hf⟩
  · exact fin _ _ h fun h0 => backwardPlace_bounds _ _ _ h0

/-! ## The retry and the lost worker -/

theorem retryScoped_shape (s : State) (r : Retry) :
    (∃ status code words, retryScoped s r = .refused status code words) ∨
    (∃ o, retryScoped s r = .reowe o none) ∨ (∃ o, retryScoped s r = .resend o) := by
  unfold retryScoped
  dsimp only
  split
  · exact Or.inl ⟨_, _, _, rfl⟩
  · split
    · exact Or.inl ⟨_, _, _, rfl⟩
    · unfold retryEntered
      dsimp only
      split
      · exact Or.inr (Or.inr ⟨_, rfl⟩)
      · exact Or.inr (Or.inl ⟨_, rfl⟩)

private theorem retry_works {s : State} {t : Task} {r : Retry}
    (h : ¬ (s.outOfWorkflow || !((stepAt t t.«at»).2 && (stepAt t t.«at»).1.role == r.role &&
      t.state == TaskRunning)) = true) :
    (stepAt t t.«at»).2 = true ∧ (stepAt t t.«at»).1.role = r.role ∧ t.state = TaskRunning := by
  simp only [Bool.or_eq_true, Bool.not_eq_true', not_or, Bool.not_eq_false] at h
  simp only [Bool.and_eq_true, beq_iff_eq] at h
  exact ⟨h.2.1.1, h.2.1.2, h.2.2⟩

/-- What a retry that holds a start again reads: a task of the input at `ti`, running at a step of its line whose role
the retry names, waiting for its agent; the retry asks for a fresh session, and the start it holds again is fresh, of
that task at its place, the step's role and phase, on the claim its line gives. -/
structure Reholds (s : State) (r : Retry) (ti : Nat) (start : Owe) : Prop where
  index : ti < s.tasks.length
  onLine : (stepAt (s.tasks.getD ti default) (s.tasks.getD ti default).«at»).2 = true
  running : (s.tasks.getD ti default).state = TaskRunning
  waits : (s.tasks.getD ti default).wait = WaitAgent
  role : (stepAt (s.tasks.getD ti default) (s.tasks.getD ti default).«at»).1.role = r.role
  fresh : start.fresh = true
  asked : r.fresh = true
  task : start.task = (s.tasks.getD ti default).id
  place : start.place = (s.tasks.getD ti default).«at»
  startRole : start.role = (stepAt (s.tasks.getD ti default) (s.tasks.getD ti default).«at»).1.role
  phase : start.phase = (stepAt (s.tasks.getD ti default) (s.tasks.getD ti default).«at»).1.phase
  claim : start.claim = claimOf s (s.tasks.getD ti default) (s.tasks.getD ti default).«at»
  scope : ti = retryScope s r

theorem retryJudge_rehold {s : State} {at_ : Core.Time} {r : Retry} {ti : Nat} {start : Owe} {since : Core.Time}
    (h : retryJudge s at_ r = .rehold ti start since) : Reholds s r ti start := by
  unfold retryJudge at h
  dsimp only at h
  split at h
  · rcases retryScoped_shape s r with ⟨_, _, _, hs⟩ | ⟨_, hs⟩ | ⟨_, hs⟩ <;> rw [hs] at h <;> cases h
  split at h
  · exact absurd h (by simp)
  rename_i hworks
  split at h
  · exact absurd h (by simp)
  split at h
  · exact absurd h (by simp)
  split at h
  · rename_i hw
    split at h
    · exact absurd h (by simp)
    rename_i hf
    simp only [Restart.rehold.injEq] at h
    obtain ⟨hti, hst, -⟩ := h
    subst hti
    subst hst
    obtain ⟨hon, hrole, hrun⟩ := retry_works (s := s) (r := r) (t := s.tasks.getD (retryScope s r) default) hworks
    simp only [Bool.or_eq_true, Bool.not_eq_true', not_or, Bool.not_eq_false] at hf
    exact ⟨index_of_onLine hon, hon, hrun, by simpa using hw, hrole, rfl, hf.1, rfl, rfl, rfl, rfl, rfl, rfl⟩
  · split at h
    · cases h
    split at h
    · cases h
    split at h
    · cases h
    unfold retryEntered at h
    dsimp only at h
    split at h <;> cases h

/-- A selected scoped run is the current run at the named task's own place or its unreported member. -/
private theorem scopedRetryRun_read {s : State} {t : Task} {r : Retry} {run : Run} {phase : Phase}
    (h : scopedRetryRun s t r = some (run, phase)) :
    r.task ≠ "" ∧ t.id = r.task ∧ r.generation = s.generation ∧
      (t.«at» = r.place ∨ memberStanding t r.place = true) ∧ tookReport t r.place = false ∧
      t.state = TaskRunning ∧ t.wait = "" ∧ isStepPlace t r.place = true ∧
      run ∈ s.runs ∧ run.task = r.task ∧ run.place = r.place ∧ run.role = r.role ∧
      run.claim = r.claim ∧ run.entry = r.entry ∧ (stepAt t r.place).1.phase = phase := by
  unfold scopedRetryRun at h
  dsimp only [Id.run, pure, bind, memberView] at h
  split at h
  · cases h
  rename_i htask
  split at h
  · cases h
  rename_i hrun
  split at h
  · cases h
  simp only [Option.some.injEq, Prod.mk.injEq] at h
  obtain ⟨hr, hp⟩ := h
  subst run
  subst phase
  simp only [Bool.or_eq_true, not_or, Bool.not_eq_true', Bool.not_eq_false, Bool.and_eq_true,
    beq_iff_eq, bne_iff_ne, ne_eq, Decidable.not_not] at htask hrun
  have hf : (entryRun s.runs t.id r.place r.role).2 = true := by tauto
  obtain ⟨hm, ht, hpl, hrole⟩ := (ProgressReport.entryRun_spec _ _ _ _).2 hf
  have hid : t.id = r.task := by tauto
  have hstand : t.«at» = r.place ∨ memberStanding t r.place = true := by
    by_cases ha : t.«at» = r.place
    · exact Or.inl ha
    · cases hs : memberStanding t r.place
      · exact False.elim (by tauto)
      · exact Or.inr rfl
  exact ⟨by tauto, hid, by tauto, hstand, by tauto, by tauto, by tauto, by tauto,
    hm, ht.trans hid, hpl, hrole, by tauto, by tauto, rfl⟩

private theorem retryEntered_owe_eq {run : Run} {phase : Phase} {r : Retry} {resent : Bool} {o : Owe}
    {lost : Option LostWorker}
    (h : retryEntered run phase r resent = .reowe o lost ∨ retryEntered run phase r resent = .resend o) :
    o = { (default : Owe) with
      claim := run.claim, role := run.role, task := run.task, place := run.place, phase,
      entry := run.entry, movedBack := run.movedBack, reason := r.reason, fresh := r.fresh } := by
  unfold retryEntered at h
  dsimp only at h
  split at h <;> rcases h with h | h <;> cases h <;> rfl

/-- What an owe of an explicitly selected run names. The selected place need not be the stored task's place. -/
structure ScopedRetryOwe (s : State) (r : Retry) (o : Owe) : Prop where
  taskFound : (taskIndex s.tasks r.task).2 = true
  namedTask : r.task ≠ ""
  generation : r.generation = s.generation
  standing : (s.tasks.getD (taskIndex s.tasks r.task).1 default).«at» = r.place ∨
    memberStanding (s.tasks.getD (taskIndex s.tasks r.task).1 default) r.place = true
  unreported : tookReport (s.tasks.getD (taskIndex s.tasks r.task).1 default) r.place = false
  running : (s.tasks.getD (taskIndex s.tasks r.task).1 default).state = TaskRunning
  freeOfWait : (s.tasks.getD (taskIndex s.tasks r.task).1 default).wait = ""
  stepPlace : isStepPlace (s.tasks.getD (taskIndex s.tasks r.task).1 default) r.place = true
  task : o.task = r.task
  place : o.place = r.place
  role : o.role = r.role
  claim : o.claim = r.claim
  entry : o.entry = r.entry
  phase : o.phase = (stepAt (s.tasks.getD (taskIndex s.tasks r.task).1 default) r.place).1.phase
  selected : ∃ run ∈ s.runs,
    scopedRetryRun s (s.tasks.getD (taskIndex s.tasks r.task).1 default) r = some (run, o.phase) ∧
      run.task = o.task ∧ run.place = o.place ∧ run.role = o.role ∧ run.claim = o.claim ∧
      run.entry = o.entry ∧ run.movedBack = o.movedBack

theorem retryScoped_owes {s : State} {r : Retry} {o : Owe} {lost : Option LostWorker}
    (h : retryScoped s r = .reowe o lost ∨ retryScoped s r = .resend o) :
    ScopedRetryOwe s r o ∧ o.resent = false ∧ o.fresh = r.fresh := by
  let ti := (taskIndex s.tasks r.task).1
  let t := if (taskIndex s.tasks r.task).2 then s.tasks.getD ti default else default
  have hdef : retryScoped s r = match scopedRetryRun s t r with
    | none => .refused 409 "PHASE_NOT_RESTARTED" (phaseNotRestartedWords r.role s.issue (Workflow.standing t))
    | some (run, phase) =>
      if s.lingers then .refused 409 "TREE_LINGERING" (restartLingeringWords s.tree r.role s.issue)
      else retryEntered run phase r (s.owed.any fun o =>
        o.claim == run.claim && o.task == run.task && o.place == run.place &&
          o.role == run.role && o.entry == run.entry) := rfl
  rw [hdef] at h
  cases hs : scopedRetryRun s t r with
  | none => rcases h with h | h <;> rw [hs] at h <;> cases h
  | some selected =>
    obtain ⟨run, phase⟩ := selected
    simp only [hs] at h
    by_cases hl : s.lingers = true
    · simp only [if_pos hl] at h
      rcases h with h | h <;> cases h
    · simp only [if_neg hl] at h
      have ho := retryEntered_owe_eq h
      subst o
      obtain ⟨hn, hid, hg, hstand, hu, hrun, hw, hstep, hm, ht, hp, hr, hc, he, hphase⟩ := scopedRetryRun_read hs
      have hf : (taskIndex s.tasks r.task).2 = true := by
        cases hb : (taskIndex s.tasks r.task).2
        · have hd : t = default := by simp [t, hb]
          rw [hd] at hid
          exact (hn hid.symm).elim
        · rfl
      have hd : t = s.tasks.getD (taskIndex s.tasks r.task).1 default := by simp [t, ti, hf]
      rw [hd] at hs hstand hu hrun hw hstep hphase
      exact ⟨⟨hf, hn, hg, hstand, hu, hrun, hw, hstep, ht, hp, hr, hc, he, hphase.symm,
        ⟨run, hm, hs, rfl, rfl, rfl, rfl, rfl, rfl⟩⟩, rfl, rfl⟩

private theorem retryScope_named {s : State} {r : Retry} (hn : r.task ≠ "")
    (hf : (taskIndex s.tasks r.task).2 = true) : retryScope s r = (taskIndex s.tasks r.task).1 := by
  rcases hti : taskIndex s.tasks r.task with ⟨i, ok⟩
  have hok : ok = true := by simpa [hti] using hf
  subst ok
  have hn' : (r.task != "") = true := by simpa using hn
  simp [retryScope, hn', hti]

private theorem retryJudge_owes_read {s : State} {at_ : Core.Time} {r : Retry} {o : Owe} {lost : Option LostWorker}
    (h : retryJudge s at_ r = .reowe o lost ∨ retryJudge s at_ r = .resend o) :
    (runsFreeAt s o.task o.place = true ∨ ScopedRetryOwe s r o) ∧
      o.resent = false ∧ o.fresh = r.fresh ∧ o.role = r.role ∧
      o.task = (s.tasks.getD (retryScope s r) default).id ∧
      ∃ run ∈ s.runs, run.task = o.task ∧ run.place = o.place ∧ run.role = o.role ∧ run.entry = o.entry := by
  unfold retryJudge at h
  dsimp only at h
  split at h
  · obtain ⟨hs, hr, hf⟩ := retryScoped_owes h
    rw [retryScope_named hs.namedTask hs.taskFound]
    obtain ⟨run, hm, _, ht, hp, hrole, _, he, _⟩ := hs.selected
    exact ⟨Or.inr hs, hr, hf, hs.role, hs.task.trans (C5Frames.taskIndex_found hs.taskFound).2.2.symm,
      run, hm, ht, hp, hrole, he⟩
  split at h
  · simp at h
  split at h
  · simp at h
  split at h
  · simp at h
  split at h
  · split at h <;> simp at h
  split at h
  · simp at h
  rename_i hfree
  have hfree' : runsFreeAt s (s.tasks.getD (retryScope s r) default).id
      (s.tasks.getD (retryScope s r) default).«at» = true := by simpa using hfree
  split at h
  · simp at h
  split at h
  · simp at h
  rename_i hfound
  simp only [Bool.or_eq_true, not_or, Bool.not_eq_true', Bool.not_eq_false] at hfound
  have ho := retryEntered_owe_eq h
  subst o
  obtain ⟨hm, ht, hp, hr⟩ := (ProgressReport.entryRun_spec _ _ _ _).2 hfound.1
  exact ⟨Or.inl (by simpa only [ht, hp] using hfree'), rfl, rfl, hr, ht, _, hm, rfl, rfl, rfl, rfl⟩

/-- An ordinary retry owes the run at the task's own free place. A scoped retry may owe its active member instead.
In either case the judge's owe has the retry's role and freshness and is not yet marked as a re-send. -/
theorem retryJudge_owes {s : State} {at_ : Core.Time} {r : Retry} {o : Owe} {lost : Option LostWorker}
    (h : retryJudge s at_ r = .reowe o lost ∨ retryJudge s at_ r = .resend o) :
    (runsFreeAt s o.task o.place = true ∨ ScopedRetryOwe s r o) ∧
      o.resent = false ∧ o.fresh = r.fresh ∧ o.role = r.role ∧
      o.task = (s.tasks.getD (retryScope s r) default).id := by
  obtain ⟨hs, hr, hf, hrole, ht, _⟩ := retryJudge_owes_read h
  exact ⟨hs, hr, hf, hrole, ht⟩

/-- Either retry mode owes or re-sends an existing run of the entry it names. -/
theorem retryJudge_owe_run {s : State} {at_ : Core.Time} {r : Retry} {o : Owe} {lost : Option LostWorker}
    (h : retryJudge s at_ r = .reowe o lost ∨ retryJudge s at_ r = .resend o) :
    ∃ run ∈ s.runs, run.task = o.task ∧ run.place = o.place ∧ run.role = o.role ∧ run.entry = o.entry :=
  (retryJudge_owes_read h).2.2.2.2.2

private def memberRetryRun : Run :=
  { default with task := "a", place := 4, role := Reviewer, claim := "review-claim", entry := 1 }

private def memberRetryState : State :=
  { default with
    generation := 1
    tasks := [{ default with id := "a", «at» := 3, state := TaskRunning, line :=
      [{ default with phase := Planning, role := Planner },
       { default with phase := Implementing, role := Implementer },
       { default with phase := Testing, role := Tester },
       { default with phase := Reviewing, role := Reviewer, together := true }] }]
    runs := [{ default with task := "a", place := 3, role := Tester, claim := "test-claim", entry := 1 },
      memberRetryRun] }

private def memberRetry : Retry :=
  { default with task := "a", place := 4, role := Reviewer, claim := "review-claim", generation := 1, entry := 1,
    fresh := true, reason := "retry the reviewer" }

private def memberRetryOwe : Owe :=
  { default with task := "a", place := 4, role := Reviewer, claim := "review-claim", phase := Reviewing, entry := 1,
    fresh := true, reason := "retry the reviewer" }

private def retryRefusalCode (s : State) (r : Retry) : String :=
  match retryJudge s 0 r with
  | .refused _ code _ => code
  | _ => ""

/-- The task stands at the join's lead (3), and the retry re-owes the reviewer at 4, where `runsFreeAt` is false.
An identical outstanding owe selects re-send. A stale generation or a report already taken at 4 refuses the retry. -/
theorem scopedRetry_member_counterexample :
    (memberRetryState.tasks.getD 0 default).«at» = 3 ∧
    memberStanding (memberRetryState.tasks.getD 0 default) 4 = true ∧
    retryJudge memberRetryState 0 memberRetry = .reowe memberRetryOwe none ∧
    runsFreeAt memberRetryState memberRetryOwe.task memberRetryOwe.place = false ∧
    retryJudge { memberRetryState with owed := [memberRetryOwe] } 0 memberRetry = .resend memberRetryOwe ∧
    retryRefusalCode memberRetryState { memberRetry with generation := 2 } = "PHASE_NOT_RESTARTED" ∧
    retryRefusalCode { memberRetryState with tasks := memberRetryState.tasks.map
      fun task => { task with groupTaken := [4] } } memberRetry = "PHASE_NOT_RESTARTED" := by
  decide +kernel

/-- What a retry that enters its task's step reads: a task of the input at `ti`, running at a step of its line whose
role the retry names, free at its place; the entry is fresh as the retry asks, for the retry's reason. -/
structure Enters (s : State) (r : Retry) (ti : Nat) (fresh : Bool) (reason : String) : Prop where
  index : ti < s.tasks.length
  onLine : (stepAt (s.tasks.getD ti default) (s.tasks.getD ti default).«at»).2 = true
  running : (s.tasks.getD ti default).state = TaskRunning
  free : runsFreeAt s (s.tasks.getD ti default).id (s.tasks.getD ti default).«at» = true
  role : (stepAt (s.tasks.getD ti default) (s.tasks.getD ti default).«at»).1.role = r.role
  asked : fresh = r.fresh
  why : reason = r.reason
  scope : ti = retryScope s r

theorem retryJudge_enter {s : State} {at_ : Core.Time} {r : Retry} {ti : Nat} {fresh : Bool} {reason : String}
    (h : retryJudge s at_ r = .enter ti fresh reason) : Enters s r ti fresh reason := by
  unfold retryJudge at h
  dsimp only at h
  split at h
  · rcases retryScoped_shape s r with ⟨_, _, _, hs⟩ | ⟨_, hs⟩ | ⟨_, hs⟩ <;> rw [hs] at h <;> cases h
  split at h
  · exact absurd h (by simp)
  rename_i hworks
  split at h
  · exact absurd h (by simp)
  split at h
  · exact absurd h (by simp)
  split at h
  · split at h <;> exact absurd h (by simp)
  split at h
  · exact absurd h (by simp)
  rename_i hfree
  split at h
  · exact absurd h (by simp)
  split at h
  · simp only [Restart.enter.injEq] at h
    obtain ⟨hti, hfr, hre⟩ := h
    subst hti
    obtain ⟨hon, hrole, hrun⟩ := retry_works (s := s) (r := r) (t := s.tasks.getD (retryScope s r) default) hworks
    exact ⟨index_of_onLine hon, hon, hrun, by simpa using hfree, hrole, hfr.symm, hre.symm, rfl⟩
  · unfold retryEntered at h
    dsimp only at h
    split at h <;> cases h

/-- What a retry that holds its task's start for the children reads: a task of the input at `ti`, running at a step of
its line whose role the retry names, free at its place, whose step an open child holds (`childrenHold`); the hold's
reason is the retry's. -/
structure AwaitsChildren (s : State) (at_ : Core.Time) (r : Retry) (ti : Nat) (reason : String) : Prop where
  index : ti < s.tasks.length
  onLine : (stepAt (s.tasks.getD ti default) (s.tasks.getD ti default).«at»).2 = true
  running : (s.tasks.getD ti default).state = TaskRunning
  free : runsFreeAt s (s.tasks.getD ti default).id (s.tasks.getD ti default).«at» = true
  role : (stepAt (s.tasks.getD ti default) (s.tasks.getD ti default).«at»).1.role = r.role
  holds : childrenHold { s, effects := [], «at» := at_ } (s.tasks.getD ti default)
    (stepAt (s.tasks.getD ti default) (s.tasks.getD ti default).«at»).1.phase = true
  why : reason = r.reason
  scope : ti = retryScope s r

theorem retryJudge_awaitChildren {s : State} {at_ : Core.Time} {r : Retry} {ti : Nat} {reason : String}
    (h : retryJudge s at_ r = .awaitChildren ti reason) : AwaitsChildren s at_ r ti reason := by
  unfold retryJudge at h
  dsimp only at h
  split at h
  · rcases retryScoped_shape s r with ⟨_, _, _, hs⟩ | ⟨_, hs⟩ | ⟨_, hs⟩ <;> rw [hs] at h <;> cases h
  split at h
  · exact absurd h (by simp)
  rename_i hworks
  split at h
  · exact absurd h (by simp)
  split at h
  · exact absurd h (by simp)
  split at h
  · split at h <;> exact absurd h (by simp)
  split at h
  · exact absurd h (by simp)
  rename_i hfree
  split at h
  · rename_i hch
    simp only [Restart.awaitChildren.injEq] at h
    obtain ⟨hti, hre⟩ := h
    subst hti
    obtain ⟨hon, hrole, hrun⟩ := retry_works (s := s) (r := r) (t := s.tasks.getD (retryScope s r) default) hworks
    exact ⟨index_of_onLine hon, hon, hrun, by simpa using hfree, hrole, hch, hre.symm, rfl⟩
  · split at h
    · cases h
    · unfold retryEntered at h
      dsimp only at h
      split at h <;> cases h

/-- Over tasks of distinct ids, the task a retry enters is the one `runsFreeAt` reads: it waits for nothing. -/
theorem Enters.wait {s : State} {r : Retry} {ti : Nat} {fresh : Bool} {reason : String}
    (h : Enters s r ti fresh reason) (hN : (s.tasks.map (·.id)).Nodup) : (s.tasks.getD ti default).wait = "" := by
  have hfree := h.free
  unfold runsFreeAt at hfree
  rw [C5Frames.taskIndex_nodup hN h.index] at hfree
  simp only [Bool.and_eq_true, beq_iff_eq] at hfree
  exact hfree.1.2

/-- A lost worker owes the entry again with its point, stops at its bound with its point, or changes nothing. -/
theorem workerLostJudge_shape (s : State) (at_ : Core.Time) (w : WorkerLost) :
    workerLostJudge s at_ w = .nothing ∨ (∃ o p, workerLostJudge s at_ w = .reowe o (some p)) ∨
      ∃ o p l, workerLostJudge s at_ w = .stopped o p l := by
  unfold workerLostJudge
  split
  · exact Or.inl rfl
  · split
    · exact Or.inl rfl
    · dsimp only
      split
      · exact Or.inl rfl
      · split
        · exact Or.inr (Or.inr ⟨_, _, _, rfl⟩)
        · exact Or.inr (Or.inl ⟨_, _, rfl⟩)

/-- No lost worker holds a start again. -/
theorem workerLostJudge_ne_rehold (s : State) (at_ : Core.Time) (w : WorkerLost) (ti : Nat) (start : Owe)
    (since : Core.Time) : workerLostJudge s at_ w ≠ .rehold ti start since := by
  intro hj
  rcases workerLostJudge_shape s at_ w with h' | ⟨o, p, h'⟩ | ⟨o, p, l, h'⟩ <;> rw [h'] at hj <;>
    exact absurd hj (by simp)

/-- No lost worker enters a step. -/
theorem workerLostJudge_ne_enter (s : State) (at_ : Core.Time) (w : WorkerLost) (ti : Nat) (fresh : Bool)
    (reason : String) : workerLostJudge s at_ w ≠ .enter ti fresh reason := by
  intro hj
  rcases workerLostJudge_shape s at_ w with h' | ⟨o, p, h'⟩ | ⟨o, p, l, h'⟩ <;> rw [h'] at hj <;>
    exact absurd hj (by simp)

/-- What a lost worker's owe reads: the task it names runs free at its place, and the owe is one the core makes. -/
theorem workerLostJudge_reowe {s : State} {at_ : Core.Time} {w : WorkerLost} {o : Owe} {lost : Option LostWorker}
    (h : workerLostJudge s at_ w = .reowe o lost) :
    runsFreeAt s o.task o.place = true ∧ o.resent = false ∧ o.fresh = false := by
  unfold workerLostJudge at h
  split at h
  · exact absurd h (by simp)
  split at h
  · exact absurd h (by simp)
  dsimp only at h
  split at h
  · exact absurd h (by simp)
  rename_i hc
  split at h
  · exact absurd h (by simp)
  simp only [Restart.reowe.injEq] at h
  obtain ⟨rfl, -⟩ := h
  simp only [Bool.or_eq_true, Bool.not_eq_true', not_or, Bool.not_eq_false, bne_iff_ne, ne_eq,
    Decidable.not_not] at hc
  obtain ⟨⟨⟨⟨-, hC⟩, -⟩, -⟩, -⟩ := hc
  exact ⟨by simpa using hC, rfl, rfl⟩

/-! ## What the decisions write -/

/-- `keepLost` writes the state's lost workers alone. -/
theorem keepLost_eq (st : Stepping) (l : Option LostWorker) :
    ∃ lw, keepLost st l = { st with s.lostWorkers := lw } := by
  cases l with
  | none => exact ⟨st.s.lostWorkers, rfl⟩
  | some p => exact ⟨_, rfl⟩

/-- `keepLost` of a point appends it, numbered. -/
theorem keepLost_some (st : Stepping) (p : LostWorker) :
    ∃ n, keepLost st (some p) = { st with s.lostWorkers := st.s.lostWorkers ++ [{ p with n }] } :=
  ⟨_, rfl⟩

/-- The notice a lost worker's stop tells the issue's owner (`restartOut`). -/
def stoppedNotice (s : State) (o : Owe) (limit : Int64) : Effect :=
  { (default : Effect) with
    kind := EffectNotice
    notice := { (default : Notice) with
      to := s.owner, kind := NoticeRestartsStopped, task := o.task, place := o.place, role := o.role,
      phase := o.phase, why := restartsStoppedWords s.issue o limit } }

theorem restartOut_reowe_eq (s : State) (at_ : Core.Time) (o : Owe) (lost : Option LostWorker) :
    restartOut s at_ (.reowe o lost) =
      ((owe (keepLost { s, effects := [], «at» := at_ } lost) EffectOweEntry o).s,
        (owe (keepLost { s, effects := [], «at» := at_ } lost) EffectOweEntry o).effects) := rfl

theorem restartOut_stopped_eq (s : State) (at_ : Core.Time) (o : Owe) (lost : LostWorker) (limit : Int64) :
    restartOut s at_ (.stopped o lost limit) =
      ((emit (keepLost { s, effects := [], «at» := at_ } (some lost)) (stoppedNotice s o limit)).2.s,
        (emit (keepLost { s, effects := [], «at» := at_ } (some lost)) (stoppedNotice s o limit)).2.effects) := rfl

theorem restartOut_enter_eq (s : State) (at_ : Core.Time) (ti : Nat) (fresh : Bool) (reason : String) :
    restartOut s at_ (.enter ti fresh reason) =
      ((Workflow.enter { s, effects := [], «at» := at_ } (s.tasks.getD ti default) false default reason default
          fresh).s,
        (Workflow.enter { s, effects := [], «at» := at_ } (s.tasks.getD ti default) false default reason default
          fresh).effects) := rfl

/-- The notice a retry's hold for the children names as the step it holds (`restartOut`): the step of the task at `ti`,
the retry's reason its cause. -/
def childrenNotice (s : State) (ti : Nat) (reason : String) : Notice :=
  { (default : Notice) with
    phase := (stepAt (s.tasks.getD ti default) (s.tasks.getD ti default).«at»).1.phase,
    role := (stepAt (s.tasks.getD ti default) (s.tasks.getD ti default).«at»).1.role, why := reason }

theorem restartOut_awaitChildren_eq (s : State) (at_ : Core.Time) (ti : Nat) (reason : String) :
    restartOut s at_ (.awaitChildren ti reason) =
      ((Workflow.awaitChildren { s, effects := [], «at» := at_ } ti (s.tasks.getD ti default) false default
          reason (childrenNotice s ti reason)).s,
        (Workflow.awaitChildren { s, effects := [], «at» := at_ } ti (s.tasks.getD ti default) false default
          reason (childrenNotice s ti reason)).effects) := rfl

end Workflow.S6Judge
