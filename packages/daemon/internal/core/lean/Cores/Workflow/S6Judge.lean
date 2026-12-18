import Cores.Workflow.C5Frames

/-!
# What the S6 requests decide, read once for every statement over them

The move back, the retry and the lost worker (INFRA-6532 S6, LEGION's decisions of 2026-12-17 23:01Z, 23:11Z and
23:49Z) are each a decision (`backwardJudge`, `retryJudge`, `workerLostJudge`) and its effect (`applyBackward`,
`restartOut`). The lemmas here state what a decision that moves or owes reads of its input; each whole-step statement
reads them, so none of them unfolds a decision again.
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
  notOnMain : onMainByOwnPullRequest (s.tasks.getD ti default) = false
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
      onMainByOwnPullRequest (s.tasks.getD ti default) = false ∧ s.lingers = false ∧ target ≠ 0 := by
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
  · split at h
    · exact absurd h (by simp)
    split at h
    · exact absurd h (by simp)
    · exact absurd h (by simp)

/-- What an owe or a re-send of a retry reads: the task the owe names runs free at the owe's place, and the owe is one
the core makes, of the retry's role and Fresh. -/
theorem retryJudge_owes {s : State} {at_ : Core.Time} {r : Retry} {o : Owe}
    (h : retryJudge s at_ r = .reowe o ∨ retryJudge s at_ r = .resend o) :
    runsFreeAt s.tasks o.task o.place = true ∧ o.resent = false ∧ o.fresh = r.fresh ∧ o.role = r.role ∧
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
  simp only [Bool.or_eq_true, Bool.not_eq_true', not_or, Bool.not_eq_false] at hfree
  split at h <;>
  · simp only [Restart.reowe.injEq, Restart.resend.injEq, reduceCtorEq, or_false, false_or] at h
    subst h
    exact ⟨hfree.1.1, rfl, rfl, rfl, rfl⟩

/-- A lost worker owes the entry again or changes nothing. -/
theorem workerLostJudge_shape (s : State) (w : WorkerLost) :
    workerLostJudge s w = .nothing ∨ ∃ o, workerLostJudge s w = .reowe o := by
  unfold workerLostJudge
  split
  · exact Or.inl rfl
  · split
    · exact Or.inl rfl
    · dsimp only
      split
      · exact Or.inl rfl
      · exact Or.inr ⟨_, rfl⟩

/-- What a lost worker's owe reads: the task it names runs free at its place, and the owe is one the core makes. -/
theorem workerLostJudge_reowe {s : State} {w : WorkerLost} {o : Owe} (h : workerLostJudge s w = .reowe o) :
    runsFreeAt s.tasks o.task o.place = true ∧ o.resent = false ∧ o.fresh = false := by
  unfold workerLostJudge at h
  split at h
  · exact absurd h (by simp)
  split at h
  · exact absurd h (by simp)
  dsimp only at h
  split at h
  · exact absurd h (by simp)
  rename_i hc
  simp only [Restart.reowe.injEq] at h
  subst h
  simp only [Bool.or_eq_true, Bool.not_eq_true', not_or, Bool.not_eq_false, bne_iff_ne, ne_eq,
    Decidable.not_not] at hc
  obtain ⟨⟨⟨⟨-, hC⟩, -⟩, -⟩, -⟩ := hc
  exact ⟨by simpa using hC, rfl, rfl⟩

end Workflow.S6Judge
