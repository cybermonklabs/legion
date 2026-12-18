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

/-- The kinds the composed step opens at this head, each with the R7 row it serves:

- `step` (workflow `doc.go:304-306`, `DeliverBound`): R7's row "a task is owed to a worker whose
  session runs".
- `start` (workflow `doc.go:306-308`, `StartBound`): R7's row "a task comes due while its worker is
  busy with another task: the held start", with the start limit, owed by the issue's architect
  (dispatch://INFRA-6532/ask/bbf64aa1-900e-47bb-9c09-b7d4782148d2). When the worker is free the task
  starts at its place, which opens the `step` row.
- `read` (the composed route, `Workflow.lean` `askedOpen`, `DeliverBound`): an asked read of a
  task's own head, the workflow core's effect `read_attestations` (`Workflow.queueAttestationRead`),
  owed by the issue's owner. LEGION 2026-12-17 22:45Z: every open task has a next move, and "Every
  wait has a time limit. Each limit ends with the work starting or a named owner being told"
  (dispatch://INFRA-9097/ask/340ee00a-87c0-448d-95bc-70a9244846ad).
- `join` (the composed route, `askedOpen`, `DeliverBound`): an asked join, the workflow core's effect
  `join` (`Workflow.rejoinAttester`, `Workflow.joinCarried`), owed by the issue's owner, by the same
  decision.
- `round` (the composed route, `askedOpen`, `StartBound`): a review round the workflow core leaves
  waiting for its reviewer's next report, the core's effect `round` on a reviewer completion that
  leaves the task running at its reviewing place waiting for nothing and owed nothing, owed by the
  issue's owner (LEGION 2026-12-17 23:07Z, cybermonklabs/legion#10082 case (ii)).

The workflow core opens only `step` and `start` (`doc.go:304-309`; C5's `Workflow.expects`): with no
stopped task (dispatch://INFRA-9097/comment/38bcdbc5-962c-4c40-90ae-91e1eb7ac639) it opens no stop's
`notice`, and the `notice` kind and its bound stay only in the leaf (`core.go:26-28`) and the table
(`table.go:27-30`, `Limits.Work`). The route opens `read`, `join` and `round` for the core's asks.
The sessions and delivery cores, which opened the `wait` and `deliver` kinds, are deleted (LEGION's
2243e32a), and `core.ValidOutcome` takes no Close of either since 71c705ae. -/
def OpenedKind (k : String) : Prop :=
  k = "step" ∨ k = "start" ∨ k = "read" ∨ k = "join" ∨ k = "round"

instance (k : String) : Decidable (OpenedKind k) := by unfold OpenedKind; infer_instance

/-- The work outcomes that end an obligation of each opened kind (R7, "Discharge": "The obligation
closes at one of its work outcomes"):

- `step`: R7's outcome "the task is delivered; a report of the owed run counts, since that run
  exists only by the task reaching its worker". The workflow core says it as `delivered`, its
  delivery applied, or `advanced`, a report of the owed run itself taken first (`doc.go:310-312`,
  `step.go:209-211`, test `step_attest_test.go:582`).
- `start`: R7's outcome "the worker is free and the task starts at its place": `started`, the held
  start's agent became free and its entry was raised (`doc.go:310-312`).
- `read`: `answered`, the asked read of the task's own head was answered: its read stands
  (`Workflow.ownHeadCovered`). LEGION 2026-12-17 22:45Z.
- `join`: `joined`, the asked join was made: the task's join attempt is the one asked and it no
  longer waits for the join. LEGION 2026-12-17 22:45Z.
- `round`: `answered`, the round's reviewer reported: a later step of the issue's core takes a report
  of the round's task by its role. LEGION 2026-12-17 23:07Z.

Any other kind has no work outcome here. No core opens a `notice` at this head, and no event of this
slice carries a notice or does the work it asks for, so a notice the table holds ends only by a
withdrawal (`table.go:27-30`, `core.go:58-61`). -/
def R7Outcome (k : String) (o : Outcome) : Prop :=
  (k = "step" ∧ (o = "delivered" ∨ o = "advanced")) ∨
  (k = "start" ∧ o = "started") ∨
  (k = "read" ∧ o = "answered") ∨
  (k = "join" ∧ o = "joined") ∨
  (k = "round" ∧ o = "answered")

instance (k : String) (o : Outcome) : Decidable (R7Outcome k o) := by
  unfold R7Outcome; infer_instance

/-- The withdrawals the shared leaf names (`core.go:90-109`): "The composed step ends a Moot's entry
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

/-- The copy's `validOutcome` accepts exactly R7's outcomes, for every kind: the kinds the composed
step opens have theirs, and a Close of any other kind, `deliver`, `wait` and `save` among them, has
none. -/
theorem validOutcome_iff_r7 (k : String) (o : Outcome) :
    validOutcome k o = true ↔ R7Outcome k o := by
  unfold validOutcome R7Outcome
  by_cases hs : k = "start"
  · subst hs; simp [Started]
  · by_cases ht : k = "step"
    · subst ht; simp [Delivered, Advanced]
    · by_cases hr : k = "read"
      · subst hr; simp [Answered]
      · by_cases hj : k = "join"
        · subst hj; simp [Joined]
        · by_cases hn : k = "round"
          · subst hn; simp [Answered]
          · simp [hs, ht, hr, hj, hn]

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
