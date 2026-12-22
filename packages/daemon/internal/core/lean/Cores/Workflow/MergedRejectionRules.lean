import Cores.Workflow.Proofs

/-!
# A review's rejection sends no merged work back, and tells the reviewer instead

LEGION's decisions on INFRA-3570: a failure that names only work on main is refused (2026-12-17 22:48Z, (i)(a), and
2026-12-18 00:00Z: an integration task whose own pull request merged holds its inputs' work, so it is refused too);
a rejection that fails only merged work writes no fail and tells the reviewer once (22:48Z (i)(b)); the own pull
request alone decides that a task's work is on main, and a linked rejection of merged work tells the reviewer (22:48Z
(iii)); a linked rejection while the own pull request holds no decision tells the reviewer once (22:48Z (iv)); no step
changes a task whose own pull request merged to main except to close it (22:52Z).

- `RejectionRule` states the first part over any rejection function: it returns work only for a task whose own pull
  request did not merge to main and, for a task that owns no work (`ownsWork`: no existing pull request is its work and
  none of its steps implements, Go's `workflow/attest.go:184-186`), only while some input it attests is not on main by
  its own pull request. `rejectedAttestation_rule` proves it of the copy. A task whose work is an existing pull request
  owns its work as a task that implements does (INFRA-3570): its rejection returns, recording its own fail at the
  current head (`rejection_pull_request_work`, with the integration task as its control).
- `TellRule` states the tell over any tell function: where `rejectionTell` names a case, a told record of its kind
  stands afterwards, so the reviewer was told, now or before. `tellRejection_rule` proves it of the copy.

`Faults/MergedRejection.lean` plants the copy's functions at `origin/infra-6532/s2-on-cutover` 324e7d84, which
break each rule on rows 8 and site 4 of the model-coverage report of 2026-12-17.
-/

namespace Workflow.MergedRejectionRules

open Workflow AttestRules

/-- A rejection applies only away from main. If the task attests its inputs rather than its own
work, at least one input is not on main. -/
def RejectionRule (rej : Stepping → Task → Row → Bool × Stepping) : Prop :=
  ∀ st t row, (rej st t row).1 = true →
    onMain t = false ∧ (ownsWork t = true ∨ ¬ AllOnMain st.s (attestedInputs st.s t t.«at»))

/-- Where `rejectionTell` names a case, a told record of its kind stands after the tell. -/
def TellRule (tell : Stepping → Task → Row → Nat → Stepping) : Prop :=
  ∀ st t row other k, rejectionTell st.s t row other = some k → ∃ m ∈ (tell st t row other).s.told, m.kind = k.1

theorem onMain_of_all {s : State} {ids failed : List String} (hall : AllOnMain s ids)
    (hsub : ∀ x ∈ failed, x ∈ ids) (hne : failed ≠ []) : onMainFailure s failed = true :=
  (onMainFailure_iff s failed).mpr ⟨hne, fun id h => hall.2 id (hsub id h)⟩

theorem headD_mem_of_length {l : List String} (h : l.length = 1) : l.headD "" ∈ l := by
  match l, h with
  | [_], _ => simp

/-- A task `taskOf` returns that stands on main by its own pull request is the task asked for: the default task it
returns otherwise has no pull request. -/
theorem taskOf_id_of_onMain {l : List Task} {a : String} (h : onMain (taskOf l a).1 = true) :
    (taskOf l a).1.id = a := by
  unfold taskOf at h ⊢
  rcases hti : taskIndex l a with ⟨i, ok⟩
  rw [hti] at h
  cases ok
  · dsimp only at h
    simp only [Bool.false_eq_true, ↓reduceIte] at h
    exact absurd h (by decide)
  · have := (taskIndex_found_proof (l := l) (id := a) (by rw [hti])).2
    rw [hti] at this
    dsimp only
    simp only [↓reduceIte]
    exact this

theorem rejectedAttestation_rule : RejectionRule rejectedAttestation := by
  intro st t row
  unfold rejectedAttestation
  simp only [Id.run_pure, Id.run_bind]
  split
  · simp
  rename_i hm
  have hm' : onMain t = false := by simpa using hm
  split
  · rename_i hi
    exact fun _ => ⟨hm', Or.inl hi⟩
  split
  · rename_i hn
    refine fun _ => ⟨hm', Or.inr fun hall => hall.1 ?_⟩
    simpa [List.length_eq_zero_iff] using hn
  split
  · rename_i hf
    refine bind_forIn_opt (c := (false, st)) (init := (none, ()))
      (Q := fun d : Bool × Stepping => d.1 = true →
        onMain t = false ∧
          (ownsWork t = true ∨ ¬ AllOnMain st.s (attestedInputs st.s t t.«at»))) _ _ _ (Or.inl rfl) ?_ ?_
    · intro id b hb
      repeat' split
      all_goals simp only [ForInStep.run]
      all_goals first | exact Or.inr rfl | exact Or.inl rfl | exact hb
    · rintro p (hp | hp) <;> simp only [hp]
      · intro h
        refine ⟨hm', Or.inr fun hall => ?_⟩
        have hne : failedInputs st.s t t.«at» (entryRun st.s.runs t.id (rolePlace t Reviewer) Reviewer).1.entry ≠ [] := by
          intro he
          simp [he] at hf
        have := onMain_of_all hall (failedInputs_mem _ _ _ _) hne
        simp [this] at h
      · simp
  repeat' split
  all_goals first
    | (intro h; simp at h; done)
    | (rename_i hl _ hno
       intro _
       refine ⟨hm', Or.inr fun hall => hno ?_⟩
       have hlen : (attestedInputs st.s t t.«at»).length = 1 := by
         simp only [Bool.or_eq_true, bne_iff_ne, ne_eq, Bool.not_eq_true', not_or, Decidable.not_not] at hl
         exact hl.1
       have hon := hall.2 _ (headD_mem_of_length hlen)
       rw [taskOf_id_of_onMain hon]
       exact (onMainFailure_iff _ _).mpr ⟨by simp, by simpa using hon⟩)

namespace PrWork

/-- A review step that attests, of the type review. -/
def reviewStep : LineStep :=
  { (default : LineStep) with phase := Reviewing, role := Reviewer, claim := "v", attests := true, type := TypeReview }

/-- Task `m` at its review (place 1), passed at `h2`, its own pull request open at `h2`; its work that pull request
where `work`, else an integration task with no needs. -/
def task (work : Bool) : Task :=
  { (default : Task) with
    id := "m", line := [reviewStep], «at» := 1, state := TaskRunning, passedHead := "h2",
    pullState := PullRequestOpen, pullHead := "h2", pullRequestWork := work }

/-- A request for changes at `h2`. -/
def decision : ReviewDecision := { (default : ReviewDecision) with state := DecisionChangesRequested, head := "h2" }

/-- `m`'s reviewer row of place 1, completed at `h2` with the handoff record `rec`, holding that request. -/
def row : Row :=
  { (default : Row) with
    task := "m", place := 1, role := Reviewer, claim := "v", commit := "h2", record := "rec", completed := 200,
    decision := decision }

/-- `m`'s reviewer run of place 1, entry 1. -/
def run : Run :=
  { (default : Run) with task := "m", place := 1, role := Reviewer, claim := "v", entry := 1, given := true }

/-- The plan attests; `m` is its one task. -/
def stepping (work : Bool) : Stepping :=
  { s := { (default : State) with attests := true, tasks := [task work], runs := [run], rows := [row] }, effects := [],
    «at» := 300 }

end PrWork

/-- A request for changes at `h2` of an existing pull request's review (INFRA-3570): its task owns its work and
implements nothing, the rejection returns, and it records the task's own fail at `h2`, attested by the task itself at
place 1 under the review's entry and handoff record. The control, the same task as an integration task with no needs,
attests no input: the rejection returns and records no evidence. -/
theorem rejection_pull_request_work :
    ownsWork (PrWork.task true) = true ∧ implements (PrWork.task true) = false ∧
      (rejectedAttestation (PrWork.stepping true) (PrWork.task true) PrWork.row).2.s.evidence.map
          (fun a => (a.task, a.attester, a.position, a.entry, a.sourceHead, a.readHead, a.verdict, a.report)) =
        [("m", "m", 1, 1, "h2", "h2", VerdictFail, "rec")] ∧
      (rejectedAttestation (PrWork.stepping false) (PrWork.task false) PrWork.row).1 = true ∧
      (rejectedAttestation (PrWork.stepping false) (PrWork.task false) PrWork.row).2.s.evidence = [] ∧
      onMain (PrWork.task true) = false := by
  have h : (rejectedAttestation (PrWork.stepping true) (PrWork.task true) PrWork.row).1 = true := by decide +kernel
  exact ⟨by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel,
    (rejectedAttestation_rule _ _ _ h).1⟩

theorem told_emit (X : Stepping) (f : Effect) : (emit X f).2.s.told = X.s.told := by rw [emit_eq]

theorem mem_putTold_self (l : List Told) (v : Told) : v ∈ putTold l v := mem_put_self _ _ _

theorem tellReviewerOnce_told (st : Stepping) (t : Task) (row : Row) (other : Nat) (kind : String)
    (words : String → String → String) :
    ∃ m ∈ (tellReviewerOnce st t row other kind words).s.told, m.kind = kind := by
  unfold tellReviewerOnce
  dsimp only [Id.run, pure, bind]
  split
  · rename_i hc
    exact ⟨_, List.contains_iff_mem.mp hc, rfl⟩
  · split
    · rw [told_emit]
      exact ⟨_, mem_putTold_self _ _, rfl⟩
    · exact ⟨_, mem_putTold_self _ _, rfl⟩

theorem tellRejection_rule : TellRule tellRejection := by
  intro st t row other k hk
  unfold tellRejection
  rw [hk]
  exact tellReviewerOnce_told _ _ _ _ _ _

/-- info: 'Workflow.MergedRejectionRules.rejectedAttestation_rule' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms rejectedAttestation_rule
/-- info: 'Workflow.MergedRejectionRules.tellRejection_rule' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms tellRejection_rule
/--
info: 'Workflow.MergedRejectionRules.rejection_pull_request_work' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms rejection_pull_request_work

end Workflow.MergedRejectionRules
