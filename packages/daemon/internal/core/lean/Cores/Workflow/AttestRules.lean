import Cores.Workflow.RoundRules

/-!
# The inputs a report attests, read from doc.go

doc.go rule 14c (lines 494-509) states which code refuses a report over the inputs its step attests, in order. This
module states that order from those words (`attestCode`) and proves the copy's `attestationOf` refuses with the code it
gives (`attestationOf_code`), so the attestation cases of `valid_report_advances` read the rule rather than the copy.
-/

namespace Workflow.AttestRules

open RoundRules (ite_t ite_f)

private theorem bind_id {α β : Type} (x : Id α) (f : α → Id β) : (x >>= f) = f x := rfl

/-- doc.go lines 495-496: `r` fails the inputs it attests where its Verdict is fail, or where it is the reviewer's
and names failed tasks or its row requested changes. -/
def Fails (row : Row) (r : Report) : Prop :=
  r.verdict = VerdictFail ∨
    r.role = Reviewer ∧ (r.failedTasks ≠ [] ∨ row.decision.state = DecisionChangesRequested)

instance (row : Row) (r : Report) : Decidable (Fails row r) := by unfold Fails; infer_instance

/-- doc.go line 497: each failed task named is an input, and none is named twice. -/
def Distinct (inputs failed : List String) : Prop := (∀ id ∈ failed, id ∈ inputs) ∧ failed.Nodup

instance (inputs failed : List String) : Decidable (Distinct inputs failed) := by
  unfold Distinct; infer_instance

/-- doc.go lines 497-498 and 501, `failed` holds an input: `r` names failed tasks, or fails the one input it
attests without naming it.

doc.go line 501 says FAILED_TASKS_NEED_REJECTION refuses "an approval [that] names failed tasks", and `attest.go:494`
refuses an approval whose `failed` holds an input, which also counts the one input of a failure that names none. The
two part where a reviewer's approved round reports Verdict fail, names no task and attests one input. This states the
code's reading; LEGION is to reword doc.go:497-501 to "an approval whose report fails an input (failed holds)" rather
than change the code, and if LEGION decides the other way, `FailedHolds` changes with it. -/
def FailedHolds (inputs : List String) (row : Row) (r : Report) : Prop :=
  r.failedTasks ≠ [] ∨ Fails row r ∧ inputs.length = 1

instance (inputs : List String) (row : Row) (r : Report) : Decidable (FailedHolds inputs row r) := by
  unfold FailedHolds; infer_instance

/-- doc.go lines 552-556, ATTESTATION_STALE_READ: `r.Read` read a head, and of another task, place, entry of the run
(`entry`'s), attempt, head or inputs. The read's entry is the entry of the run the completion is of, not the entry the
claim serves (`r.entry`; Go cf729ac2, INFRA-9239). Restated for Go cf729ac2 (old form: also `r.read.entry ≠ r.entry`). -/
def StaleRead (t : Task) (entry : Run) (r : Report) (expected : List Input) : Prop :=
  r.read.head ≠ "" ∧
    (r.read.task ≠ t.id ∨ r.read.position ≠ t.«at» ∨ r.read.entry ≠ entry.entry ∨
      r.read.attempt ≠ t.joinAttempt ∨ r.read.head ≠ r.commit ∨ r.read.inputs ≠ expected)

instance (t : Task) (entry : Run) (r : Report) (expected : List Input) : Decidable (StaleRead t entry r expected) := by
  unfold StaleRead; infer_instance

/-- doc.go lines 506-507 for the input `i`: `r.Commit` is no head, or is not `i`'s head, is not `T`'s join holding it,
and no read proves it. An empty Commit names no head. -/
def OldAt (t : Task) (r : Report) (i : Input) : Prop :=
  r.commit = "" ∨
    ¬ (r.commit = i.head ∨ t.joinedHead = r.commit ∧ headOf t.joinedInputs i.key = i.head ∨ r.read.head ≠ "")

instance (t : Task) (r : Report) (i : Input) : Decidable (OldAt t r i) := by unfold OldAt; infer_instance

/-- doc.go lines 498-501, the refusals of the failed tasks `r` names against the inputs its step attests, in order;
"" where none refuses. -/
def namedCode (inputs : List String) (row : Row) (r : Report) : String :=
  if inputs = [] ∧ r.failedTasks ≠ [] then "FAILED_TASKS_UNEXPECTED"
  else if ¬ Fails row r ∧ r.failedTasks ≠ [] then "FAILED_TASKS_NEED_FAILURE"
  else if ¬ Distinct inputs r.failedTasks then "FAILED_TASK_INVALID"
  else if Fails row r ∧ r.failedTasks = [] ∧ 2 ≤ inputs.length then "FAILED_TASKS_REQUIRED"
  else ""

/-- doc.go line 496, the tasks a report that refuses nothing over its named tasks fails: the tasks it names, or the one
input of a failure that names none; none otherwise. -/
def Names (inputs : List String) (row : Row) (r : Report) : List String :=
  if r.failedTasks ≠ [] then r.failedTasks
  else if Fails row r ∧ inputs.length = 1 then inputs
  else []

/-- The tasks `ids` are some, and each is on main by its own pull request (`onMain`, a merge into
another issue's branch is none). -/
def AllOnMain (s : State) (ids : List String) : Prop :=
  ids ≠ [] ∧ ∀ id ∈ ids, onMain (taskOf s.tasks id).1 = true

instance (s : State) (ids : List String) : Decidable (AllOnMain s ids) := by unfold AllOnMain; infer_instance

<<<<<<< HEAD
/-- A direct failure from a test or configured step cannot return work already on main. -/
def OwnOnMain (t : Task) (_row : Row) (r : Report) : Prop :=
  onMain t = true ∧ (standing t = Testing ∨ standing t = StepPhase) ∧ r.verdict = VerdictFail
||||||| merged common ancestors
/-- `r`, of `T`'s current step, would send `T` back, and `T`'s own pull request merged to main: a test or step that
fails, or, at `T`'s review, the reviewer's row requests changes on `T`'s own pull request, which rejects its round. -/
def OwnOnMain (t : Task) (row : Row) (r : Report) : Prop :=
  onMain t = true ∧
    ((standing t = Testing ∨ standing t = StepPhase) ∧ r.verdict = VerdictFail ∨
      standing t = Reviewing ∧ row.decision.state = DecisionChangesRequested)
=======
/-- `r` would send `T` back when `T`'s work is already on main (`onMain`): a test or custom step fails, or `T`
stands at review and the reviewer's row requests changes on `T`'s own pull request, rejecting its round. -/
def OwnOnMain (t : Task) (row : Row) (r : Report) : Prop :=
  onMain t = true ∧
    ((standing t = Testing ∨ standing t = StepPhase) ∧ r.verdict = VerdictFail ∨
      standing t = Reviewing ∧ row.decision.state = DecisionChangesRequested)
>>>>>>> 547127feac86971aed9b1fa7562948293e53745d

instance (t : Task) (row : Row) (r : Report) : Decidable (OwnOnMain t row r) := by unfold OwnOnMain; infer_instance

/-- LEGION's rulings of 2026-12-18 09:36Z and 15:40Z: the pull request `pr` can change no more and does not hold the
commit `r` reports: it is closed without merging, or merged, into any branch, at another head. -/
def Settled (pr : PullRequest) (r : Report) : Prop :=
  pr.state = PullRequestClosed ∨ pr.state = PullRequestMerged ∧ pr.head ≠ r.commit

instance (pr : PullRequest) (r : Report) : Decidable (Settled pr r) := by unfold Settled; infer_instance

/-- doc.go lines 494-507, the code rule 14c refuses `r` with, "" where it refuses nothing: `r` reports on `T` at the
row `row` and the run `entry`, `current` where `r` is of `T`'s current step, `late` where it is a late review.

Of the two codes FAILED_INPUTS_ON_MAIN, the first is LEGION's rule of 2026-12-17 22:52Z (INFRA-3570): no step changes
a task whose own pull request merged to main except to close it, so a report that would send it back is refused,
first and whether or not the plan attests, also for an integration task whose failure names inputs not merged, their
work being on main through its merged head (confirmed 2026-12-18 00:00Z). The second is the refusal of a failure that
names only work on main (22:48Z, (i)(a); 16:46Z for a task that implements nothing), before the no-input case, so
whatever evidence it would keep; it does NOT refuse a LATE report, which is taken as main takes it (LEGION 2026-12-18
17:14Z; main 689380f4 `workflow/attestation.go:43-45` keeps no evidence for a late report, and `:510-529` with
<<<<<<< HEAD
`:182-188` reads that evidence). HANDOFF_NO_PULL_REQUEST is LEGION's rulings of 2026-12-18 09:36Z and 15:40Z on its
progress decision of 2026-12-17 23:07Z: an implementer's completion while `T`'s own pull request can change no more
and does not hold its commit (`Settled`) is refused, with its reason, and the issue stays in implementing; one with no
pull request known yet is held, as on main, and not refused. Each records nothing. -/
def attestCodeAt (s : State) (t : Task) (row : Row) (entry : Run) (r : Report) (place : Int64) (current late : Bool) : String :=
||||||| merged common ancestors
`:182-188` reads that evidence). HANDOFF_NO_PULL_REQUEST is LEGION's rulings of 2026-12-18 09:36Z and 15:40Z on its
progress decision of 2026-12-17 23:07Z: an implementer's completion while `T`'s own pull request can change no more
and does not hold its commit (`Settled`) is refused, with its reason, and the issue stays in implementing; one with no
pull request known yet is held, as on main, and not refused. Each records nothing. -/
def attestCode (s : State) (t : Task) (row : Row) (entry : Run) (r : Report) (current late : Bool) : String :=
=======
`:182-188` reads that evidence). HANDOFF_NO_PULL_REQUEST is the settled-pull-request refusal (`attest.go`):
an implementation completion, built-in or a passing custom implementation step, is refused if its pull request can
change no more and does not hold its commit (`Settled`); the task stays at its step. A completion with no known pull
request is held, not refused. Neither the refusal nor the hold advances the task. The refusal records nothing. -/
def attestCode (s : State) (t : Task) (row : Row) (entry : Run) (r : Report) (current late : Bool) : String :=
>>>>>>> 547127feac86971aed9b1fa7562948293e53745d
  if current = true ∧ OwnOnMain t row r then "FAILED_INPUTS_ON_MAIN"
<<<<<<< HEAD
  else if current = true ∧ standing t = Implementing ∧ Settled s.pullRequest r then
    "HANDOFF_NO_PULL_REQUEST"
  else if ¬ (current = true ∧ s.attests = true ∧ isStepPlace t place = true) then
||||||| merged common ancestors
  else if current = true ∧ standing t = Implementing ∧ Settled s.pullRequest r then
    "HANDOFF_NO_PULL_REQUEST"
  else if ¬ (current = true ∧ s.attests = true ∧ isStepPlace t t.«at» = true) then
=======
  else if current = true ∧ implementationCompletion t (standing t) r.verdict = true ∧
      Settled s.pullRequest r then "HANDOFF_NO_PULL_REQUEST"
  else if ¬ (current = true ∧ s.attests = true ∧ isStepPlace t t.«at» = true) then
>>>>>>> 547127feac86971aed9b1fa7562948293e53745d
    if r.failedTasks ≠ [] then "FAILED_TASKS_UNEXPECTED" else ""
  else if namedCode (attestedInputs s t place) row r ≠ "" then namedCode (attestedInputs s t place) row r
  else if r.role = Reviewer ∧ FailedHolds (attestedInputs s t place) row r ∧
      row.decision.state = DecisionApproved then "FAILED_TASKS_NEED_REJECTION"
  else if r.role = Reviewer ∧ Fails row r ∧ onMain t = true then ""
  else if late = false ∧ AllOnMain s (Names (attestedInputs s t place) row r) then "FAILED_INPUTS_ON_MAIN"
  else if attestedInputs s t place = [] ∧ (stepAt t place).1.implements = false ∨ late = true then ""
  else if t.wait ≠ "" then "ATTESTATION_WAITING"
  else if (completionInputs s t place).2 = false then "ATTESTATION_INPUT_RUNNING"
  else if StaleRead { t with «at» := place } entry r (completionInputs s t place).1 then "ATTESTATION_STALE_READ"
  else if ∃ i ∈ (completionInputs s t place).1, OldAt t r i then "ATTESTATION_OLD_HEAD"
  else ""

def attestCode (s : State) (t : Task) (row : Row) (entry : Run) (r : Report) (current late : Bool) : String :=
  attestCodeAt s t row entry r t.«at» current late

/-! ## The copy's two loops -/

/-- The copy's loop over the named failed tasks, stepped from its accumulator `b` of the tasks already named. -/
abbrev NamedSteps (inputs : List String) (task : String)
    (body : String → Option (List String × String × String) × List String →
      Id (ForInStep (Option (List String × String × String) × List String))) : Prop :=
  ∀ id o b, body id (o, b) =
    if id ∉ inputs ∨ id ∈ b then .done (some ([], "FAILED_TASK_INVALID", failedTaskInvalidWords id task), b)
    else .yield (none, b ++ [id])

/-- The named tasks `l`, after the tasks `b`, are inputs none named before or twice. -/
def NamedOk (inputs l b : List String) : Prop := (∀ id ∈ l, id ∈ inputs) ∧ (∀ id ∈ l, id ∉ b) ∧ l.Nodup

instance (inputs l b : List String) : Decidable (NamedOk inputs l b) := by unfold NamedOk; infer_instance

theorem namedOk_cons (inputs b : List String) (x : String) (xs : List String) (hx : ¬ (x ∉ inputs ∨ x ∈ b)) :
    NamedOk inputs (x :: xs) b ↔ NamedOk inputs xs (b ++ [x]) := by
  have hx1 : x ∈ inputs := Classical.not_not.mp (not_or.mp hx).1
  have hx2 : x ∉ b := (not_or.mp hx).2
  simp only [NamedOk, List.mem_cons, forall_eq_or_imp, List.nodup_cons, List.mem_append, List.not_mem_nil, or_false,
    not_or]
  constructor
  · rintro ⟨⟨-, h1⟩, ⟨-, h2⟩, h3, h4⟩
    exact ⟨h1, fun y hy => ⟨h2 y hy, fun he => h3 (he ▸ hy)⟩, h4⟩
  · rintro ⟨h1, h2, h4⟩
    exact ⟨⟨hx1, h1⟩, ⟨hx2, fun y hy => (h2 y hy).1⟩, fun hm => (h2 x hm).2 rfl, h4⟩

theorem named_loop (inputs : List String) (task : String)
    (body : String → Option (List String × String × String) × List String →
      Id (ForInStep (Option (List String × String × String) × List String)))
    (hb : NamedSteps inputs task body) :
    ∀ (l b : List String), ((forIn l (none, b) body : Id _).1.map fun p => (p.1, p.2.1)) =
      if NamedOk inputs l b then none else some ([], "FAILED_TASK_INVALID")
  | [], b => by
    rw [ite_t (by simp [NamedOk])]
    rfl
  | x :: xs, b => by
    rw [List.forIn_cons, hb]
    by_cases hx : x ∉ inputs ∨ x ∈ b
    · rw [ite_t hx, ite_f (fun h => ?_)]
      · rfl
      · rcases hx with hx | hx
        · exact hx (h.1 x List.mem_cons_self)
        · exact h.2.1 x List.mem_cons_self hx
    · rw [ite_f hx]
      have ih := named_loop inputs task body hb xs (b ++ [x])
      by_cases hok : NamedOk inputs xs (b ++ [x])
      · rw [ite_t hok] at ih
        rw [ite_t ((namedOk_cons inputs b x xs hx).mpr hok)]
        exact ih
      · rw [ite_f hok] at ih
        rw [ite_f (fun h => hok ((namedOk_cons inputs b x xs hx).mp h))]
        exact ih

/-- The copy's loop over the inputs the read expects, refusing at the first input `r`'s commit is old for. -/
abbrev HeadSteps (t : Task) (r : Report)
    (body : Input → Option (List Attestation × String × String) × Unit →
      Id (ForInStep (Option (List Attestation × String × String) × Unit))) : Prop :=
  ∀ i u, body i (none, u) =
    if OldAt t r i then .done (some ([], "ATTESTATION_OLD_HEAD", oldHeadWords r.commit i.key i.head), ())
    else .yield (none, ())

theorem head_loop (t : Task) (r : Report)
    (body : Input → Option (List Attestation × String × String) × Unit →
      Id (ForInStep (Option (List Attestation × String × String) × Unit)))
    (hb : HeadSteps t r body) :
    ∀ (l : List Input), ((forIn l (none, ()) body : Id _).1.map (·.2.1)) =
      if ∃ i ∈ l, OldAt t r i then some "ATTESTATION_OLD_HEAD" else none
  | [] => by
    rw [ite_f (by simp)]
    rfl
  | i :: l => by
    rw [List.forIn_cons, hb]
    by_cases hi : OldAt t r i
    · rw [ite_t hi, ite_t ⟨i, List.mem_cons_self, hi⟩]
      rfl
    · rw [ite_f hi]
      have he : (∃ j ∈ i :: l, OldAt t r j) ↔ ∃ j ∈ l, OldAt t r j := by
        simp only [List.mem_cons, exists_eq_or_imp, hi, false_or]
      rw [show (if ∃ j ∈ i :: l, OldAt t r j then some "ATTESTATION_OLD_HEAD" else none) =
          (if ∃ j ∈ l, OldAt t r j then some "ATTESTATION_OLD_HEAD" else none) by simp only [he]]
      exact head_loop t r body hb l

theorem named_some {inputs : List String} {task : String}
    {body : String → Option (List String × String × String) × List String →
      Id (ForInStep (Option (List String × String × String) × List String))}
    (hb : NamedSteps inputs task body) {l b : List String} {o : List String × String × String}
    (heq : (forIn l (none, b) body : Id _).1 = some o) :
    (o.1, o.2.1) = ([], "FAILED_TASK_INVALID") ∧ ¬ NamedOk inputs l b := by
  have h := named_loop inputs task body hb l b
  rw [heq] at h
  by_cases hok : NamedOk inputs l b
  · rw [ite_t hok] at h
    cases h
  · rw [ite_f hok] at h
    exact ⟨Option.some_inj.mp h, hok⟩

theorem named_none {inputs : List String} {task : String}
    {body : String → Option (List String × String × String) × List String →
      Id (ForInStep (Option (List String × String × String) × List String))}
    (hb : NamedSteps inputs task body) {l b : List String}
    (heq : (forIn l (none, b) body : Id _).1 = none) : NamedOk inputs l b := by
  have h := named_loop inputs task body hb l b
  rw [heq] at h
  by_cases hok : NamedOk inputs l b
  · exact hok
  · rw [ite_f hok] at h
    cases h

theorem head_some {t : Task} {r : Report}
    {body : Input → Option (List Attestation × String × String) × Unit →
      Id (ForInStep (Option (List Attestation × String × String) × Unit))}
    (hb : HeadSteps t r body) {l : List Input} {o : List Attestation × String × String}
    (heq : (forIn l (none, ()) body : Id _).1 = some o) :
    o.2.1 = "ATTESTATION_OLD_HEAD" ∧ ∃ i ∈ l, OldAt t r i := by
  have h := head_loop t r body hb l
  rw [heq] at h
  by_cases ho : ∃ i ∈ l, OldAt t r i
  · rw [ite_t ho] at h
    exact ⟨Option.some_inj.mp h, ho⟩
  · rw [ite_f ho] at h
    cases h

theorem head_none {t : Task} {r : Report}
    {body : Input → Option (List Attestation × String × String) × Unit →
      Id (ForInStep (Option (List Attestation × String × String) × Unit))}
    (hb : HeadSteps t r body) {l : List Input}
    (heq : (forIn l (none, ()) body : Id _).1 = none) : ¬ ∃ i ∈ l, OldAt t r i := by
  have h := head_loop t r body hb l
  rw [heq] at h
  intro ho
  rw [ite_t ho] at h
  cases h

/-- Closes a loop body's steps, branch by branch. -/
local macro "loop_steps" : tactic =>
  `(tactic| ((intro _ _ _; dsimp only; repeat' split) <;> first | rfl | (exfalso; simp_all [OldAt])))

/-- Closes a loop body's steps on a running accumulator, branch by branch. -/
local macro "head_steps" : tactic =>
  `(tactic| ((intro _ _; dsimp only; repeat' split) <;> first | rfl | (exfalso; simp_all [OldAt])))

theorem fails_iff (row : Row) (r : Report) :
    (r.verdict == VerdictFail ||
      r.role == Reviewer && (decide (r.failedTasks.length > 0) || row.decision.state == DecisionChangesRequested)) =
      true ↔ Fails row r := by
  unfold Fails
  simp only [Bool.or_eq_true, beq_iff_eq, Bool.and_eq_true, decide_eq_true_eq, gt_iff_lt, List.length_pos_iff]

/-- The copy's `attestationReport` refuses with `namedCode`, and where it refuses nothing, the failed inputs it settles
on hold one exactly where `FailedHolds` says. -/
theorem report_rule {task : String} {inputs : List String} {row : Row} {r : Report} {fails : Bool}
    {f : List String} {c w : String}
    (h : attestationReport task inputs r.failedTasks fails = (f, c, w)) (hP : fails = true ↔ Fails row r) :
    c = namedCode inputs row r ∧ (c = "" → (f ≠ [] ↔ FailedHolds inputs row r)) := by
  have hfb : fails = decide (Fails row r) := by
    rw [Bool.eq_iff_iff, hP, decide_eq_true_iff]
  subst hfb
  unfold attestationReport at h
  simp only [Id.run, pure, bind_id] at h
  unfold namedCode FailedHolds
  by_cases h1 : inputs = []
  · by_cases hF : r.failedTasks = []
    · simp only [h1, hF, List.length_nil, beq_self_eq_true, ite_true, gt_iff_lt, Nat.lt_irrefl, decide_false,
        ite_false, Prod.mk.injEq] at h
      obtain ⟨rfl, rfl, -⟩ := h
      simp [h1, hF, Distinct]
    · have hl : r.failedTasks.length > 0 := List.length_pos_iff.mpr hF
      simp only [h1, List.length_nil, beq_self_eq_true, ite_true, hl, Prod.mk.injEq] at h
      obtain ⟨rfl, rfl, -⟩ := h
      simp [h1, hF]
  have hl : (inputs.length == 0) = false := by simp [h1]
  simp only [hl, Bool.false_eq_true, ite_false] at h
  by_cases hN : ¬ Fails row r ∧ r.failedTasks ≠ []
  · have hc : (!decide (Fails row r) && decide (r.failedTasks.length > 0)) = true := by
      simp [hN.1, List.length_pos_iff.mpr hN.2]
    simp only [hc, ite_true, Prod.mk.injEq] at h
    obtain ⟨rfl, rfl, -⟩ := h
    simp [h1, hN.1, hN.2]
  have hc : (!decide (Fails row r) && decide (r.failedTasks.length > 0)) = false := by
    by_cases hFl : Fails row r
    · simp [hFl]
    · have hF : r.failedTasks = [] := Classical.byContradiction fun hF => hN ⟨hFl, hF⟩
      simp [hF]
  simp only [hc, Bool.false_eq_true, ite_false] at h
  split at h
  · rename_i o heq
    obtain ⟨ho, hok⟩ := named_some (inputs := inputs) (task := task) (by loop_steps) heq
    subst h
    simp only [Prod.mk.injEq] at ho
    obtain ⟨rfl, rfl⟩ := ho
    have hD : ¬ Distinct inputs r.failedTasks := fun hd => hok ⟨hd.1, by simp, hd.2⟩
    have hN' : ¬ (¬ Fails row r ∧ r.failedTasks ≠ []) := hN
    simp only [h1, false_and, ite_false, hN', hD, not_false_eq_true, ite_true]
    exact ⟨by first | trivial | rfl, fun h => absurd h (by decide)⟩
  · rename_i heq
    have hok := named_none (inputs := inputs) (task := task) (by loop_steps) heq
    have hD : Distinct inputs r.failedTasks := ⟨hok.1, hok.2.2⟩
    have hN' : ¬ (¬ Fails row r ∧ r.failedTasks ≠ []) := hN
    have hlen : 0 < inputs.length := List.length_pos_iff.mpr h1
    by_cases hR : Fails row r ∧ r.failedTasks = []
    · have hb : (decide (Fails row r) && r.failedTasks.length == 0) = true := by simp [hR.1, hR.2]
      simp only [hb, ite_true] at h
      by_cases h2 : inputs.length = 1
      · have hb2 : (inputs.length != 1) = false := by simp [h2]
        simp only [hb2, Bool.false_eq_true, ite_false, Prod.mk.injEq] at h
        obtain ⟨rfl, rfl, -⟩ := h
        refine ⟨by simp [h1, hR.1, hR.2, h2, Distinct], fun _ => ⟨fun _ => Or.inr ⟨hR.1, h2⟩, fun _ => h1⟩⟩
      · have hb2 : (inputs.length != 1) = true := by simp [h2]
        simp only [hb2, ite_true, Prod.mk.injEq] at h
        obtain ⟨rfl, rfl, -⟩ := h
        have h2' : 2 ≤ inputs.length := by omega
        exact ⟨by simp [h1, hR.1, hR.2, h2', Distinct], fun h => absurd h (by decide)⟩
    · have hb : (decide (Fails row r) && r.failedTasks.length == 0) = false := by
        by_cases hFl : Fails row r
        · have hF : r.failedTasks ≠ [] := fun hF => hR ⟨hFl, hF⟩
          simp [hFl, hF]
        · simp [hFl]
      simp only [hb, Bool.false_eq_true, ite_false, Prod.mk.injEq] at h
      obtain ⟨rfl, rfl, -⟩ := h
      have hR' : ¬ (Fails row r ∧ r.failedTasks = [] ∧ 2 ≤ inputs.length) := fun h' => hR ⟨h'.1, h'.2.1⟩
      refine ⟨by simp only [h1, false_and, ite_false, hN', hD, not_true_eq_false, hR'], fun _ => ⟨Or.inl, ?_⟩⟩
      rintro (hf | ⟨hFl, -⟩)
      · exact hf
      · exact fun hF => hR ⟨hFl, hF⟩
/-- Where the copy's `attestationReport` refuses nothing, the failed tasks it settles on are the tasks doc.go line 496
says the report names (`Names`). -/
theorem report_names {task : String} {inputs : List String} {row : Row} {r : Report} {fails : Bool}
    {f : List String} {c w : String}
    (h : attestationReport task inputs r.failedTasks fails = (f, c, w)) (hP : fails = true ↔ Fails row r)
    (hc0 : c = "") : f = Names inputs row r := by
  have hfb : fails = decide (Fails row r) := by
    rw [Bool.eq_iff_iff, hP, decide_eq_true_iff]
  subst hfb
  unfold attestationReport at h
  simp only [Id.run, pure, bind_id] at h
  unfold Names
  by_cases h1 : inputs = []
  · by_cases hF : r.failedTasks = []
    · simp only [h1, hF, List.length_nil, beq_self_eq_true, ite_true, gt_iff_lt, Nat.lt_irrefl, decide_false,
        ite_false, Prod.mk.injEq] at h
      obtain ⟨rfl, -, -⟩ := h
      simp [h1, hF]
    · have hl : r.failedTasks.length > 0 := List.length_pos_iff.mpr hF
      simp only [h1, List.length_nil, beq_self_eq_true, ite_true, hl, Prod.mk.injEq] at h
      obtain ⟨-, rfl, -⟩ := h
      exact absurd hc0 (by decide)
  have hl : (inputs.length == 0) = false := by simp [h1]
  simp only [hl, Bool.false_eq_true, ite_false] at h
  by_cases hN : ¬ Fails row r ∧ r.failedTasks ≠ []
  · have hc : (!decide (Fails row r) && decide (r.failedTasks.length > 0)) = true := by
      simp [hN.1, List.length_pos_iff.mpr hN.2]
    simp only [hc, ite_true, Prod.mk.injEq] at h
    obtain ⟨-, rfl, -⟩ := h
    exact absurd hc0 (by decide)
  have hc : (!decide (Fails row r) && decide (r.failedTasks.length > 0)) = false := by
    by_cases hFl : Fails row r
    · simp [hFl]
    · have hF : r.failedTasks = [] := Classical.byContradiction fun hF => hN ⟨hFl, hF⟩
      simp [hF]
  simp only [hc, Bool.false_eq_true, ite_false] at h
  split at h
  · rename_i o heq
    obtain ⟨ho, -⟩ := named_some (inputs := inputs) (task := task) (by loop_steps) heq
    subst h
    simp only [Prod.mk.injEq] at ho
    obtain ⟨-, rfl⟩ := ho
    exact absurd hc0 (by decide)
  · by_cases hR : Fails row r ∧ r.failedTasks = []
    · have hb : (decide (Fails row r) && r.failedTasks.length == 0) = true := by simp [hR.1, hR.2]
      simp only [hb, ite_true] at h
      by_cases h2 : inputs.length = 1
      · have hb2 : (inputs.length != 1) = false := by simp [h2]
        simp only [hb2, Bool.false_eq_true, ite_false, Prod.mk.injEq] at h
        obtain ⟨rfl, -, -⟩ := h
        simp [hR.1, hR.2, h2]
      · have hb2 : (inputs.length != 1) = true := by simp [h2]
        simp only [hb2, ite_true, Prod.mk.injEq] at h
        obtain ⟨-, rfl, -⟩ := h
        exact absurd hc0 (by decide)
    · have hb : (decide (Fails row r) && r.failedTasks.length == 0) = false := by
        by_cases hFl : Fails row r
        · have hF : r.failedTasks ≠ [] := fun hF => hR ⟨hFl, hF⟩
          simp [hFl, hF]
        · simp [hFl]
      simp only [hb, Bool.false_eq_true, ite_false, Prod.mk.injEq] at h
      obtain ⟨rfl, -, -⟩ := h
      by_cases hF : r.failedTasks = []
      · have hFl : ¬ Fails row r := fun hFl => hR ⟨hFl, hF⟩
        simp [hF, hFl]
      · simp [hF]

theorem ownOnMainFailure_iff (t : Task) (row : Row) (r : Report) :
    ownOnMainFailure t row r = true ↔ OwnOnMain t row r := by
  unfold ownOnMainFailure returnsTask OwnOnMain
  simp only [Bool.and_eq_true, Bool.or_eq_true, beq_iff_eq, and_assoc]

theorem onMainFailure_iff (s : State) (failed : List String) : onMainFailure s failed = true ↔ AllOnMain s failed := by
  unfold onMainFailure AllOnMain
  simp only [Bool.and_eq_true, Bool.not_eq_true', List.isEmpty_eq_false_iff, List.all_eq_true, ne_eq]

theorem implementsOnSettledPullRequest_iff (s : State) (t : Task) (r : Report) :
    implementsOnSettledPullRequest s t r = true ↔
      implementationCompletion t (standing t) r.verdict = true ∧ Settled s.pullRequest r := by
  unfold implementsOnSettledPullRequest Settled
  simp [Bool.and_eq_true, Bool.or_eq_true, beq_iff_eq, bne_iff_ne]

/-- The evidence is checked at the report's run place, even for a task standing at its merge. -/
theorem attestationOfAt_code (s : State) (t : Task) (row : Row) (entry : Run) (r : Report)
    (place : Int64) (current late : Bool) :
    (attestationOfAt s t row entry r place current late).2.1 = attestCodeAt s t row entry r place current late := by
  unfold attestationOfAt attestCodeAt
  simp only [Id.run, pure, bind_id]
  by_cases hO : current = true ∧ OwnOnMain t row r
  · have hb : (current && ownOnMainFailure t row r) = true := by
      simp only [Bool.and_eq_true]
      exact ⟨hO.1, (ownOnMainFailure_iff t row r).mpr hO.2⟩
    rw [ite_t hb, ite_t hO]
  have hb : ¬ ((current && ownOnMainFailure t row r) = true) := by
    intro h
    simp only [Bool.and_eq_true] at h
    exact hO ⟨h.1, (ownOnMainFailure_iff t row r).mp h.2⟩
  rw [ite_f hb, ite_f hO]
  by_cases hP : current = true ∧ implementationCompletion t (standing t) r.verdict = true ∧
      Settled s.pullRequest r
  · have hb2 : (current && implementsOnSettledPullRequest s t r) = true := by
      simp only [Bool.and_eq_true]
      exact ⟨hP.1, (implementsOnSettledPullRequest_iff s t r).mpr hP.2⟩
    rw [ite_t hb2, ite_t hP]
  have hb2 : ¬ ((current && implementsOnSettledPullRequest s t r) = true) := by
    intro h
    simp only [Bool.and_eq_true] at h
    exact hP ⟨h.1, (implementsOnSettledPullRequest_iff s t r).mp h.2⟩
  rw [ite_f hb2, ite_f hP]
  by_cases h0 : current = true ∧ s.attests = true ∧ isStepPlace t place = true
  rotate_left
  · have hc : (!current || !s.attests || !isStepPlace t place) = true := by
      cases hcur : current <;> cases hat : s.attests <;> cases hsp : isStepPlace t place <;> simp_all
    rw [ite_t hc, ite_t h0]
    by_cases hF : r.failedTasks = []
    · rw [ite_f (show ¬ (r.failedTasks.length > 0) by simp [hF]), ite_f (fun h => h hF)]
    · rw [ite_t (show r.failedTasks.length > 0 from List.length_pos_iff.mpr hF), ite_t hF]
  have hc : ¬ ((!current || !s.attests || !isStepPlace t place) = true) := by simp [h0.1, h0.2.1, h0.2.2]
  rw [ite_f hc,
    ite_f (show ¬¬ (current = true ∧ s.attests = true ∧ isStepPlace t place = true) from fun h => h h0)]
  rcases heq : attestationReport t.id (attestedInputs s t place) r.failedTasks
    (r.verdict == VerdictFail ||
      r.role == Reviewer && (decide (r.failedTasks.length > 0) || row.decision.state == DecisionChangesRequested))
    with ⟨failed, code, words⟩
  try dsimp only
  obtain ⟨hcode, hfailed⟩ := report_rule heq (fails_iff row r)
  by_cases hn : namedCode (attestedInputs s t place) row r ≠ ""
  · rw [ite_t hn, ← hcode, ite_t (show (code != "") = true by rw [hcode]; simpa using hn)]
  have hc0 : code = "" := by rw [hcode]; exact Classical.not_not.mp hn
  rw [ite_f hn, ite_f (show ¬ ((code != "") = true) by rw [hc0]; decide)]
  have hrej : (r.role == Reviewer && decide (failed.length > 0) && row.decision.state == DecisionApproved) = true ↔
      (r.role = Reviewer ∧ FailedHolds (attestedInputs s t place) row r ∧
        row.decision.state = DecisionApproved) := by
    rw [← hfailed hc0]
    simp only [Bool.and_eq_true, beq_iff_eq, decide_eq_true_eq, gt_iff_lt, List.length_pos_iff, and_assoc]
  by_cases hR : r.role = Reviewer ∧ FailedHolds (attestedInputs s t place) row r ∧
      row.decision.state = DecisionApproved
  · rw [ite_t (hrej.mpr hR), ite_t hR]
  rw [ite_f (fun h => hR (hrej.mp h)), ite_f hR]
  have hMain : (r.role == Reviewer &&
      (r.verdict == VerdictFail ||
        r.role == Reviewer && (decide (r.failedTasks.length > 0) || row.decision.state == DecisionChangesRequested)) &&
      onMain t) = true ↔ (r.role = Reviewer ∧ Fails row r ∧ onMain t = true) := by
    rw [Bool.and_eq_true, Bool.and_eq_true, fails_iff]
    simp only [beq_iff_eq, and_assoc]
  by_cases hmain : r.role = Reviewer ∧ Fails row r ∧ onMain t = true
  · rw [ite_t (hMain.mpr hmain), ite_t hmain]
  rw [ite_f (fun h => hmain (hMain.mp h)), ite_f hmain]
  have hnames : failed = Names (attestedInputs s t place) row r := report_names heq (fails_iff row r) hc0
  by_cases hM : late = false ∧ AllOnMain s (Names (attestedInputs s t place) row r)
  · rw [ite_t (show (!late && onMainFailure s failed) = true by
      simp only [Bool.and_eq_true, Bool.not_eq_true']
      exact ⟨hM.1, by rw [hnames]; exact (onMainFailure_iff _ _).mpr hM.2⟩), ite_t hM]
  rw [ite_f (show ¬ ((!late && onMainFailure s failed) = true) by
    intro h
    simp only [Bool.and_eq_true, Bool.not_eq_true'] at h
    exact hM ⟨h.1, by rw [hnames] at h; exact (onMainFailure_iff _ _).mp h.2⟩), ite_f hM]
  have hT : ((attestedInputs s t place).length == 0 && !(stepAt t place).1.implements || late) = true ↔
      (attestedInputs s t place = [] ∧ (stepAt t place).1.implements = false ∨ late = true) := by
    simp [List.length_eq_zero_iff]
  by_cases hT1 : attestedInputs s t place = [] ∧ (stepAt t place).1.implements = false ∨ late = true
  · rw [ite_t (hT.mpr hT1), ite_t hT1]
  rw [ite_f (fun h => hT1 (hT.mp h)), ite_f hT1]
  by_cases hW : t.wait ≠ ""
  · rw [ite_t (show (t.wait != "") = true by simpa using hW), ite_t hW]
  rw [ite_f (show ¬ ((t.wait != "") = true) by simpa using hW), ite_f hW]
  rcases hci : completionInputs s t place with ⟨expected, ready⟩
  try dsimp only
  by_cases hRd : ready = false
  · rw [ite_t (show (!ready) = true by simp [hRd]), ite_t hRd]
  rw [ite_f (show ¬ ((!ready) = true) by simpa using hRd), ite_f hRd]
  have hS : (r.read.head != "" && (r.read.task != t.id || r.read.position != place || r.read.entry != entry.entry ||
      r.read.attempt != t.joinAttempt || r.read.head != r.commit ||
      r.read.inputs != expected)) = true ↔ StaleRead { t with «at» := place } entry r expected := by
    unfold StaleRead
    simp only [Bool.and_eq_true, Bool.or_eq_true, bne_iff_ne, ne_eq, or_assoc]
  by_cases hSt : StaleRead { t with «at» := place } entry r expected
  · rw [ite_t (hS.mpr hSt), ite_t hSt]
  rw [ite_f (fun h => hSt (hS.mp h)), ite_f hSt]
  split
  · rename_i o heq2
    obtain ⟨h1, h2⟩ := head_some (t := t) (r := r) (by head_steps) heq2
    rw [ite_t h2]
    exact h1
  · rename_i heq2
    rw [ite_f (head_none (t := t) (r := r) (by head_steps) heq2)]

theorem attestationOf_code (s : State) (t : Task) (row : Row) (entry : Run) (r : Report) (current late : Bool) :
    (attestationOf s t row entry r current late).2.1 = attestCode s t row entry r current late :=
  attestationOfAt_code s t row entry r t.«at» current late

/-- info: 'Workflow.AttestRules.report_names' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms report_names

/-- info: 'Workflow.AttestRules.report_rule' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms report_rule
/-- info: 'Workflow.AttestRules.attestationOf_code' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms attestationOf_code

end Workflow.AttestRules
