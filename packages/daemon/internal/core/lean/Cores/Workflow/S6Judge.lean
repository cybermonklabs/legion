import Cores.Workflow.C5Frames

/-!
# What the S6 requests decide, read once for every statement over them

The move back, the retry and the lost worker are each a decision (`backwardJudge`, `retryJudge`, `workerLostJudge`)
and its effect (`applyBackward`, `restartOut`). The lemmas here state what a decision that moves or owes reads of its
input; each whole-step statement reads them, so none of them unfolds a decision again.
-/

namespace Workflow.S6Judge

open Workflow

/-! ## The move back -/

/-- The extra live evidence the two CI return branches require before accepting the move. -/
structure BackwardCIRead (s : State) (b : Backward) (task : Task) (target : Int64) : Prop where
  merger : backwardToAttester s.attests task b = true →
    s.pullRequest.state = PullRequestOpen ∧ s.pullRequest.head ≠ "" ∧
    currentBackwardMerger s task b (backwardEntry s task b.role).1 = true ∧
    task.pullState = PullRequestOpen ∧ 0 < s.pullRequest.number ∧
    s.pullRequest.number = task.pullNumber ∧ s.pullRequest.repo = task.pullRepo ∧
    s.pullRequest.head = task.pullHead
  repair : backwardToAttester s.attests task b = false → backwardWaitsForFix task target = true →
    0 < (backwardEntry s task b.role).1.entry ∧ s.outOfWorkflow = false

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
  ci : BackwardCIRead s b (s.tasks.getD ti default) target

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
      onMain (s.tasks.getD ti default) = false ∧ s.lingers = false ∧ target ≠ 0 ∧
      BackwardCIRead s b (s.tasks.getD ti default) target := by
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
  have hc : (backwardRoles (s.tasks.getD ti default) (actStanding (s.tasks.getD ti default))).contains b.role = true := by
    simpa using h4
  have h0 : target ≠ 0 := by
    intro hzero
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
    exact ⟨hzero, h3'⟩
  have finish (hApp : BackwardJudged.applied ti target = .applied ti' target')
      (hCI : BackwardCIRead s b (s.tasks.getD ti default) target) :
      ti' = ti ∧ target' = target ∧
        (backwardRoles (s.tasks.getD ti default) (actStanding (s.tasks.getD ti default))).contains b.role = true ∧
        onMain (s.tasks.getD ti default) = false ∧ s.lingers = false ∧ target ≠ 0 ∧
        BackwardCIRead s b (s.tasks.getD ti default) target := by
    simp only [BackwardJudged.applied.injEq] at hApp
    exact ⟨hApp.1.symm, hApp.2.symm, hc, by simpa using h5, by simpa using h6, h0, hCI⟩
  split at h
  · rename_i hmerger
    split at h
    · simp at h
    rename_i hOpen
    split at h
    · simp at h
    rename_i hEntry
    split at h
    · simp at h
    rename_i hPull
    apply finish h
    constructor
    · intro _
      simp only [Bool.or_eq_true, bne_iff_ne, beq_iff_eq, decide_eq_true_eq, not_or,
        Decidable.not_not, Bool.not_eq_true', Bool.not_eq_false, Int64.not_le] at hOpen hEntry hPull
      exact ⟨hOpen.1, hOpen.2, hEntry, hPull.1.1.1.1, hPull.1.1.1.2, hPull.1.1.2, hPull.1.2, hPull.2⟩
    · intro hn _
      rw [hn] at hmerger
      contradiction
  · rename_i hNotMerger
    split at h
    · simp at h
    rename_i hEntry
    apply finish h
    constructor
    · exact fun hm => False.elim (hNotMerger hm)
    · intro _ hr
      simp only [hr, Bool.true_and, Bool.or_eq_true, decide_eq_true_eq, not_or, Int64.not_le] at hEntry
      exact ⟨hEntry.1, Bool.eq_false_iff.mpr hEntry.2⟩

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
    obtain ⟨hti, htg, hc, hm, hl, h0, hCI⟩ := guard_applied hg
    subst hti
    subst htg
    obtain ⟨hon, hrun, hrole⟩ := roles_contains hc
    exact ⟨index_of_onLine hon, hon, hrun, hrole, hm, hl, (hb h0).1, (hb h0).2, hCI⟩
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
  · split at h
    · rename_i hci
      simp only [Bool.and_eq_true, decide_eq_true_eq] at hci
      exact fin _ _ h fun _ => hci
    · exact fin _ _ h fun h0 => backwardPlace_bounds _ _ _ h0

/-! ## The retry and the lost worker -/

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
  · exact absurd h (by simp)
  rename_i h1
  split at h
  · exact absurd h (by simp)
  rename_i h2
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
    simp only [Bool.or_eq_true, Bool.not_eq_true', not_or, Bool.not_eq_false] at h1
    simp only [Bool.and_eq_true, beq_iff_eq, Bool.or_eq_true] at h1
    obtain ⟨-, ⟨⟨hon, hrole⟩, hrun⟩⟩ := h1
    have hrun' : (s.tasks.getD (retryScope s r) default).state = TaskRunning := by
      rcases hrun with hrun | hrun
      · exact hrun
      · exact absurd (by simpa using hrun) h2
    simp only [Bool.or_eq_true, Bool.not_eq_true', not_or, Bool.not_eq_false] at hf
    have hrole' : (stepAt (s.tasks.getD (retryScope s r) default)
        (s.tasks.getD (retryScope s r) default).«at»).1.role = r.role := by
      have hne : (TaskRunning == TaskHeldForChildren) = false := by decide
      unfold retryRole at hrole
      simp only [hrun', hne, Bool.false_eq_true, ↓reduceIte] at hrole
      exact hrole
    exact ⟨index_of_onLine hon, hon, hrun', by simpa using hw, hrole', rfl, hf.1, rfl, rfl, rfl, rfl, rfl, rfl⟩
  · repeat' (split at h)
    all_goals exact absurd h (by simp)

/-- What an owe or a re-send of a retry reads: the task the owe names runs free at the owe's place, and the owe is one
the core makes, of the retry's role and Fresh. -/
theorem retryJudge_owes {s : State} {at_ : Core.Time} {r : Retry} {o : Owe} {lost : Option LostWorker}
    (h : retryJudge s at_ r = .reowe o lost ∨ retryJudge s at_ r = .resend o) :
    freeTaskAt s.tasks o.task o.place = true ∧ o.resent = false ∧ o.fresh = r.fresh ∧ o.role = r.role ∧
      o.task = (s.tasks.getD (retryScope s r) default).id := by
  unfold retryJudge at h
  dsimp only at h
  split at h
  · simp at h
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
  have hfree' : freeTaskAt s.tasks (s.tasks.getD (retryScope s r) default).id
      (s.tasks.getD (retryScope s r) default).«at» = true := by simpa using hfree
  split at h
  · simp at h
  split at h
  · simp at h
  split at h
  · simp only [Restart.resend.injEq, reduceCtorEq, false_or] at h
    subst h
    exact ⟨hfree', rfl, rfl, rfl, rfl⟩
  · simp only [Restart.reowe.injEq, reduceCtorEq, or_false] at h
    obtain ⟨rfl, -⟩ := h
    exact ⟨hfree', rfl, rfl, rfl, rfl⟩

/-- What a retry that enters its task's step reads: a task of the input at `ti`, running at a step of its line whose
role the retry names, free at its place; the entry is fresh as the retry asks, for the retry's reason. -/
structure Enters (s : State) (r : Retry) (ti : Nat) (fresh : Bool) (reason : String) : Prop where
  index : ti < s.tasks.length
  onLine : (stepAt (s.tasks.getD ti default) (s.tasks.getD ti default).«at»).2 = true
  running : (s.tasks.getD ti default).state = TaskRunning
  free : freeTaskAt s.tasks (s.tasks.getD ti default).id (s.tasks.getD ti default).«at» = true
  role : (stepAt (s.tasks.getD ti default) (s.tasks.getD ti default).«at»).1.role = r.role
  asked : fresh = r.fresh
  why : reason = r.reason
  scope : ti = retryScope s r

theorem retryJudge_enter {s : State} {at_ : Core.Time} {r : Retry} {ti : Nat} {fresh : Bool} {reason : String}
    (h : retryJudge s at_ r = .enter ti fresh reason) : Enters s r ti fresh reason := by
  unfold retryJudge at h
  dsimp only at h
  split at h
  · exact absurd h (by simp)
  rename_i h1
  split at h
  · exact absurd h (by simp)
  rename_i h2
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
    simp only [Bool.or_eq_true, Bool.not_eq_true', not_or, Bool.not_eq_false] at h1
    simp only [Bool.and_eq_true, beq_iff_eq, Bool.or_eq_true] at h1
    obtain ⟨-, ⟨⟨hon, hrole⟩, hrun⟩⟩ := h1
    have hrun' : (s.tasks.getD (retryScope s r) default).state = TaskRunning := by
      rcases hrun with hrun | hrun
      · exact hrun
      · exact absurd (by simpa using hrun) h2
    have hrole' : (stepAt (s.tasks.getD (retryScope s r) default)
        (s.tasks.getD (retryScope s r) default).«at»).1.role = r.role := by
      have hne : (TaskRunning == TaskHeldForChildren) = false := by decide
      unfold retryRole at hrole
      simp only [hrun', hne, Bool.false_eq_true, ↓reduceIte] at hrole
      exact hrole
    exact ⟨index_of_onLine hon, hon, hrun', by simpa using hfree, hrole', hfr.symm, hre.symm, rfl⟩
  · repeat' (split at h)
    all_goals exact absurd h (by simp)

/-- What a retry that holds its task's start for the children reads: a task of the input at `ti`, running at a step of
its line whose role the retry names, free at its place, whose step an open child holds (`childrenHold`); the hold's
reason is the retry's. -/
structure AwaitsChildren (s : State) (at_ : Core.Time) (r : Retry) (ti : Nat) (reason : String) : Prop where
  index : ti < s.tasks.length
  onLine : (stepAt (s.tasks.getD ti default) (s.tasks.getD ti default).«at»).2 = true
  running : (s.tasks.getD ti default).state = TaskRunning
  free : freeTaskAt s.tasks (s.tasks.getD ti default).id (s.tasks.getD ti default).«at» = true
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
  · exact absurd h (by simp)
  rename_i h1
  split at h
  · exact absurd h (by simp)
  rename_i h2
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
    simp only [Bool.or_eq_true, Bool.not_eq_true', not_or, Bool.not_eq_false] at h1
    simp only [Bool.and_eq_true, beq_iff_eq, Bool.or_eq_true] at h1
    obtain ⟨-, ⟨⟨hon, hrole⟩, hrun⟩⟩ := h1
    have hrun' : (s.tasks.getD (retryScope s r) default).state = TaskRunning := by
      rcases hrun with hrun | hrun
      · exact hrun
      · exact absurd (by simpa using hrun) h2
    have hrole' : (stepAt (s.tasks.getD (retryScope s r) default)
        (s.tasks.getD (retryScope s r) default).«at»).1.role = r.role := by
      have hne : (TaskRunning == TaskHeldForChildren) = false := by decide
      unfold retryRole at hrole
      simp only [hrun', hne, Bool.false_eq_true, ↓reduceIte] at hrole
      exact hrole
    exact ⟨index_of_onLine hon, hon, hrun', by simpa using hfree, hrole', hch, hre.symm, rfl⟩
  · repeat' (split at h)
    all_goals exact absurd h (by simp)

/-- Over tasks of distinct ids, the task a retry enters is the one `freeTaskAt` reads: it waits for nothing. -/
theorem Enters.wait {s : State} {r : Retry} {ti : Nat} {fresh : Bool} {reason : String}
    (h : Enters s r ti fresh reason) (hN : (s.tasks.map (·.id)).Nodup) : (s.tasks.getD ti default).wait = "" := by
  have hfree := h.free
  unfold freeTaskAt at hfree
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
    freeTaskAt s.tasks o.task o.place = true ∧ o.resent = false ∧ o.fresh = false := by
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
          (childrenNotice s ti reason) reason).s,
        (Workflow.awaitChildren { s, effects := [], «at» := at_ } ti (s.tasks.getD ti default) false default
          (childrenNotice s ti reason) reason).effects) := rfl

end Workflow.S6Judge
