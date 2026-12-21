import Cores.Daemon.Table

/-!
# The kinds, work outcomes and withdrawals that end an obligation, from the rules

Each definition here is written from INFRA-6532's R7 (its table of kinds and its paragraph
"Discharge") and from the `doc.go` of the core that opens the kind, never from the copy. The
theorems at the end prove that the copy's `validOutcome` and `withdrawing` agree with them, so a
statement that reads these definitions states the rule, and the copy's agreement is a proof, not an
assumption.
-/

namespace Daemon

open Core

/-- The kinds a core's obligations take at this head, each with the R7 row it serves:

- `step` (workflow `doc.go:304-306`, `DeliverBound`): R7's row "a task is owed to a worker whose
  session runs".
- `start` (workflow `doc.go:306-308`, `StartBound`): R7's row "a task comes due while its worker is
  busy with another task: the held start", with the start limit, owed by the issue's architect
  (dispatch://INFRA-6532/ask/bbf64aa1-900e-47bb-9c09-b7d4782148d2). When the worker is free the task
  starts at its place, which opens the `step` row.
- `round` (workflow `doc.go`, round; the composed route's `roundOpen`, LEGION 2026-12-19 07:21:25Z): R7's row "A
  reviewer's completion leaves a review round that answers nothing: no task moves, the task runs, waits for nothing and
  is owed to no one", with the start limit ("s + 1 minute, the start limit"), owed by the issue's architect. The route
  opens it on the core's round effect, not on an Open.

`step`, `start` and `round` are the normal obligations. `technical_read` is the only work-only
obligation. It delays an undecided notice for a bounded merge-state read, without reinstating
an escalated GitHub wait: it has no deadline, owner check, alert point or outage point.

The workflow core opens no other kind (`doc.go:304-309`; C5's `Workflow.expects`), and since INFRA-3570 spec v117 R13
(the owner's answer to D7) no comparison of a forward merge either: with no stopped task
(dispatch://INFRA-9097/comment/38bcdbc5-962c-4c40-90ae-91e1eb7ac639) it opens no stop's `notice`. Neither the leaf's
bounds (`core.go:21-26`) nor the table's `Limits.Work` name a notice bound, and the table ends a notice it holds only by
withdrawal (`table.go:27-29`). The sessions and delivery cores, which opened the `wait` and `deliver` kinds, are
deleted (LEGION's 2243e32a), and `core.ValidOutcome` takes no Close of either since 71c705ae (`core.go:49-62`). -/
def OpenedKind (k : String) : Prop :=
  k = "step" ∨ k = "start" ∨ k = "round" ∨ k = "technical_read"

instance (k : String) : Decidable (OpenedKind k) := by unfold OpenedKind; infer_instance

def WorkOnlyKind (k : String) : Prop :=
  k = "technical_read"

instance (k : String) : Decidable (WorkOnlyKind k) := by unfold WorkOnlyKind; infer_instance

/-- The work outcomes that end an obligation of each opened kind (R7, "Discharge": "The obligation
closes at one of its work outcomes"):

- `step`: R7's outcome "the task is delivered; a report of the owed run counts, since that run
  exists only by the task reaching its worker". The workflow core says it as `delivered`, its
  delivery applied, or `advanced`, a report of the owed run itself taken first (`doc.go:310-312`,
  `step.go:209-211`, test `step_attest_test.go:582`).
- `start`: R7's outcome "the worker is free and the task starts at its place": `started`, the held
  start's agent became free and its entry was raised (`doc.go:310-312`).
- `round`: `answered`, the reviewer's next report of the task, which the composed route takes where the core's step
  clears the episode the task held (LEGION 2026-12-19 07:21:25Z: "closes it on the next report of that task by that
  role"). R7's other ends of the row, a decision at the head and the wait on GitHub's merge state, are moot closes:
  the core's round moot by `NoLongerWanted`.

Any other kind has no work outcome here. No core opens a `notice` at this head, and no event of this
slice carries a notice or does the work it asks for, so a notice the table holds ends only by a
withdrawal (`table.go:27-29`; `core.ValidOutcome` refuses every Close of it, `core.go:53-62`). -/
def R7Outcome (k : String) (o : Outcome) : Prop :=
  (k = "step" ∧ (o = "delivered" ∨ o = "advanced")) ∨
  (k = "start" ∧ o = "started") ∨
  (k = "round" ∧ o = "answered") ∨
  (k = "technical_read" ∧ o = "answered")

instance (k : String) (o : Outcome) : Decidable (R7Outcome k o) := by unfold R7Outcome; infer_instance

/-- The withdrawals the shared leaf names (`core.go:81-100`): "The composed step ends a Moot's entry
by it, so each core maps its own reasons onto these words and on no other." R7: "A backlog move or
a project pause ... closes the obligations of that issue or project", and "a named withdrawing event
of its producer". The leaf names no stopped task (R7: "Since 2026-12-15 there is no stopped task").
-/
def LeafWithdrawal (w : Withdrawal) : Prop :=
  w = "entry_superseded" ∨ w = "task_withdrawn" ∨ w = "no_longer_wanted" ∨ w = "backlog" ∨
    w = "project_pause" ∨ w = "run_end" ∨ w = "nothing_to_tell"

instance (w : Withdrawal) : Decidable (LeafWithdrawal w) := by unfold LeafWithdrawal; infer_instance

/-- The withdrawing events the workflow core lists for the obligations it opens (workflow
`doc.go:313-314`, "Moot withdraws an obligation with the shared leaf's reason": EntrySuperseded,
TaskWithdrawn, NoLongerWanted and RunEnd; Backlog and ProjectPause were the words of
`agent_waits_withdrawn` alone, which left the core): a later entry took its place, the task
withdrawn, its agent no longer wanted, or its run ended. R7: "Each core lists its withdrawing
events, and the proof of R9 shows that no other event closes an obligation as moot." -/
def WorkflowWithdrawal (w : Withdrawal) : Prop :=
  w = "entry_superseded" ∨ w = "task_withdrawn" ∨ w = "no_longer_wanted" ∨ w = "run_end"

instance (w : Withdrawal) : Decidable (WorkflowWithdrawal w) := by
  unfold WorkflowWithdrawal; infer_instance

/-! ## The copy agrees -/

/-- The copy's `validOutcome` accepts exactly R7's outcomes, for every kind: the kinds a core opens
have theirs, and a Close of any other kind, `deliver`, `wait` and `save` among them, has none. -/
theorem validOutcome_iff_r7 (k : String) (o : Outcome) :
    validOutcome k o = true ↔ R7Outcome k o := by
  unfold validOutcome R7Outcome
  by_cases hs : k = "start"
  · subst hs; simp [Started]
  · by_cases ht : k = "step"
    · subst ht; simp [Delivered, Advanced]
    · by_cases hr : k = "round"
      · subst hr; simp [Answered]
      · by_cases hw : k = "technical_read"
        · subst hw; simp [TechnicalReadBound, Answered]
        · simp [hs, ht, hr, hw, TechnicalReadBound]

/-- The copy's `withdrawing` accepts exactly the leaf's withdrawals. -/
theorem withdrawing_iff_leaf (w : Withdrawal) : withdrawing w = true ↔ LeafWithdrawal w := by
  simp only [withdrawing, LeafWithdrawal, Bool.or_eq_true, decide_eq_true_eq, or_assoc]
  simp only [EntrySuperseded, TaskWithdrawn, NoLongerWanted, Backlog, ProjectPause, RunEnd,
    NothingToTell]

/-- The workflow core's withdrawals are the leaf's, `nothing_to_tell` left out. -/
theorem workflowWithdrawal_leaf (w : Withdrawal) (h : WorkflowWithdrawal w) : LeafWithdrawal w := by
  unfold WorkflowWithdrawal at h
  unfold LeafWithdrawal
  rcases h with h | h | h | h <;> simp [h]

/-- info: 'Daemon.validOutcome_iff_r7' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms validOutcome_iff_r7
/-- info: 'Daemon.withdrawing_iff_leaf' depends on axioms: [propext] -/
#guard_msgs in #print axioms withdrawing_iff_leaf
/-- info: 'Daemon.workflowWithdrawal_leaf' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms workflowWithdrawal_leaf

end Daemon
