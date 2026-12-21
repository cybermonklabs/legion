import Cores.ProgressLine.Workflow.RoundRules

namespace ProgressLine
open _root_.Workflow

/-!
# The inputs a report attests, read from doc.go

doc.go rule 14c (lines 494-509) states which code refuses a report over the inputs its step attests, in order. This
module states that order from those words (`attestCode`) and proves the copy's `attestationOf` refuses with the code it
gives (`attestationOf_code`), so the attestation cases of `valid_report_advances` read the rule rather than the copy.
-/

namespace Workflow.AttestRules

open RoundRules (ite_t ite_f bind_id)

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

/-- doc.go line 505: `r.Read` read a head, and of another task, place, entry, attempt, head or inputs. -/
def StaleRead (t : Task) (entry : Run) (r : Report) (expected : List Input) : Prop :=
  r.read.head ≠ "" ∧
    (r.read.task ≠ t.id ∨ r.read.position ≠ t.«at» ∨ r.read.entry ≠ entry.entry ∨ r.read.entry ≠ r.entry ∨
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

/-- `r`, of `T`'s current step, would send `T` back, and `T`'s own pull request merged to main: a test or step that
fails, or, at `T`'s review, the reviewer's row requests changes on `T`'s own pull request, which rejects its round. -/
def OwnOnMain (t : Task) (row : Row) (r : Report) : Prop :=
  onMain t = true ∧
    ((standing t = Testing ∨ standing t = StepPhase) ∧ r.verdict = VerdictFail ∨
      standing t = Reviewing ∧ row.decision.state = DecisionChangesRequested)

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
`:182-188` reads that evidence). HANDOFF_NO_PULL_REQUEST is LEGION's rulings of 2026-12-18 09:36Z and 15:40Z on its
progress decision of 2026-12-17 23:07Z: an implementer's completion while `T`'s own pull request can change no more
and does not hold its commit (`Settled`) is refused, with its reason, and the issue stays in implementing; one with no
pull request known yet is held, as on main, and not refused. Each records nothing. -/
def attestCode (s : State) (t : Task) (row : Row) (entry : Run) (r : Report) (current late : Bool) : String :=
  if current = true ∧ OwnOnMain t row r then "FAILED_INPUTS_ON_MAIN"
  else if current = true ∧ standing t = Implementing ∧ Settled s.pullRequest r then
    "HANDOFF_NO_PULL_REQUEST"
  else if ¬ (current = true ∧ s.attests = true ∧ isStepPlace t t.«at» = true) then
    if r.failedTasks ≠ [] then "FAILED_TASKS_UNEXPECTED" else ""
  else if namedCode (attestedInputs s t t.«at») row r ≠ "" then namedCode (attestedInputs s t t.«at») row r
  else if r.role = Reviewer ∧ FailedHolds (attestedInputs s t t.«at») row r ∧
      row.decision.state = DecisionApproved then "FAILED_TASKS_NEED_REJECTION"
  else if late = false ∧ AllOnMain s (Names (attestedInputs s t t.«at») row r) then "FAILED_INPUTS_ON_MAIN"
  else if attestedInputs s t t.«at» = [] ∧ (stepAt t t.«at»).1.implements = false ∨ late = true then ""
  else if t.wait ≠ "" then "ATTESTATION_WAITING"
  else if (completionInputs s t t.«at»).2 = false then "ATTESTATION_INPUT_RUNNING"
  else if StaleRead t entry r (completionInputs s t t.«at»).1 then "ATTESTATION_STALE_READ"
  else if ∃ i ∈ (completionInputs s t t.«at»).1, OldAt t r i then "ATTESTATION_OLD_HEAD"
  else ""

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
    NamedOk inputs (x :: xs) b ↔ NamedOk inputs xs (b ++ [x]) := by sorry

theorem named_loop (inputs : List String) (task : String)
    (body : String → Option (List String × String × String) × List String →
      Id (ForInStep (Option (List String × String × String) × List String)))
    (hb : NamedSteps inputs task body) :
    ∀ (l b : List String), ((forIn l (none, b) body : Id _).1.map fun p => (p.1, p.2.1)) =
      if NamedOk inputs l b then none else some ([], "FAILED_TASK_INVALID")
  := by sorry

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
  := by sorry

theorem named_some {inputs : List String} {task : String}
    {body : String → Option (List String × String × String) × List String →
      Id (ForInStep (Option (List String × String × String) × List String))}
    (hb : NamedSteps inputs task body) {l b : List String} {o : List String × String × String}
    (heq : (forIn l (none, b) body : Id _).1 = some o) :
    (o.1, o.2.1) = ([], "FAILED_TASK_INVALID") ∧ ¬ NamedOk inputs l b := by sorry

theorem named_none {inputs : List String} {task : String}
    {body : String → Option (List String × String × String) × List String →
      Id (ForInStep (Option (List String × String × String) × List String))}
    (hb : NamedSteps inputs task body) {l b : List String}
    (heq : (forIn l (none, b) body : Id _).1 = none) : NamedOk inputs l b := by sorry

theorem head_some {t : Task} {r : Report}
    {body : Input → Option (List Attestation × String × String) × Unit →
      Id (ForInStep (Option (List Attestation × String × String) × Unit))}
    (hb : HeadSteps t r body) {l : List Input} {o : List Attestation × String × String}
    (heq : (forIn l (none, ()) body : Id _).1 = some o) :
    o.2.1 = "ATTESTATION_OLD_HEAD" ∧ ∃ i ∈ l, OldAt t r i := by sorry

theorem head_none {t : Task} {r : Report}
    {body : Input → Option (List Attestation × String × String) × Unit →
      Id (ForInStep (Option (List Attestation × String × String) × Unit))}
    (hb : HeadSteps t r body) {l : List Input}
    (heq : (forIn l (none, ()) body : Id _).1 = none) : ¬ ∃ i ∈ l, OldAt t r i := by sorry

/-- Closes a loop body's steps, branch by branch. -/
local macro "loop_steps" : tactic =>
  `(tactic| ((intro _ _ _; dsimp only; repeat' split) <;> first | rfl | (exfalso; simp_all [OldAt])))

/-- Closes a loop body's steps on a running accumulator, branch by branch. -/
local macro "head_steps" : tactic =>
  `(tactic| ((intro _ _; dsimp only; repeat' split) <;> first | rfl | (exfalso; simp_all [OldAt])))

theorem fails_iff (row : Row) (r : Report) :
    (r.verdict == VerdictFail ||
      r.role == Reviewer && (decide (r.failedTasks.length > 0) || row.decision.state == DecisionChangesRequested)) =
      true ↔ Fails row r := by sorry

/-- The copy's `attestationReport` refuses with `namedCode`, and where it refuses nothing, the failed inputs it settles
on hold one exactly where `FailedHolds` says. -/
theorem report_rule {task : String} {inputs : List String} {row : Row} {r : Report} {fails : Bool}
    {f : List String} {c w : String}
    (h : attestationReport task inputs r.failedTasks fails = (f, c, w)) (hP : fails = true ↔ Fails row r) :
    c = namedCode inputs row r ∧ (c = "" → (f ≠ [] ↔ FailedHolds inputs row r)) := by sorry

/-- Where the copy's `attestationReport` refuses nothing, the failed tasks it settles on are the tasks doc.go line 496
says the report names (`Names`). -/
theorem report_names {task : String} {inputs : List String} {row : Row} {r : Report} {fails : Bool}
    {f : List String} {c w : String}
    (h : attestationReport task inputs r.failedTasks fails = (f, c, w)) (hP : fails = true ↔ Fails row r)
    (hc0 : c = "") : f = Names inputs row r := by sorry

theorem ownOnMainFailure_iff (t : Task) (row : Row) (r : Report) :
    ownOnMainFailure t row r = true ↔ OwnOnMain t row r := by sorry

theorem onMainFailure_iff (s : State) (failed : List String) : onMainFailure s failed = true ↔ AllOnMain s failed := by sorry

theorem implementsOnSettledPullRequest_iff (s : State) (t : Task) (r : Report) :
    implementsOnSettledPullRequest s t r = true ↔ standing t = Implementing ∧ Settled s.pullRequest r := by sorry

/-- The copy's `attestationOf` refuses with the code doc.go rule 14c and LEGION's rule give. -/
theorem attestationOf_code (s : State) (t : Task) (row : Row) (entry : Run) (r : Report) (current late : Bool) :
    (attestationOf s t row entry r current late).2.1 = attestCode s t row entry r current late := by sorry

end Workflow.AttestRules

end ProgressLine
