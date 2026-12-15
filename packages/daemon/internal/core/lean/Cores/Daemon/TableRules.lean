import Cores.Daemon.Table

/-!
# The kinds, work outcomes and withdrawals that end an obligation, from the rules

Each definition here is written from INFRA-6532's R7 (its table of kinds and its paragraph
"Discharge") and from the `doc.go` of the core that opens the kind, never from the copy. The
theorems at the end prove that the copy's `validOutcome` and `withdrawing` agree with them on every
kind a core opens, so a statement that reads these definitions states the rule, and the copy's
agreement is a proof, not an assumption.
-/

namespace Daemon

open Core

/-- The kinds a core opens at this head, each with the R7 row it serves:

- `step` (workflow `doc.go:299-301`, `DeliverBound`): R7's row "a task is owed to a worker whose
  session runs".
- `start` (workflow `doc.go:301-303`, `StartBound`): a busy agent's held start. While the agent is
  busy the task is held, not yet owed, so no R7 row is open; the workflow core keeps an obligation
  beyond R7's floor for that wait, owed by the issue's architect, and R7's `step` row opens when the
  task is owed.
- `notice` (workflow `doc.go:303-305`, delivery `doc.go:58-60`, `NoticeBound`): R7's row "a notice
  is owed".
- `wait` (sessions `doc.go:99-100`): R7's row "a worker declares a wait".
- `deliver` (delivery `doc.go:56-58`): R7's row "a task is owed to a worker whose session runs", the
  delivery core's own obligation of it.

No core opens a `save` obligation: the copy's `validOutcome` names one (`save_has_no_opener`). -/
def OpenedKind (k : String) : Prop :=
  k = "step" ∨ k = "start" ∨ k = "notice" ∨ k = "wait" ∨ k = "deliver"

instance (k : String) : Decidable (OpenedKind k) := by unfold OpenedKind; infer_instance

/-- The work outcomes that end an obligation of each opened kind (R7, "Discharge": "The obligation
closes at one of its work outcomes"):

- `step`: R7's outcome "the task is delivered". The workflow core says it as `delivered`, its
  delivery applied, or `advanced`, a report of the owed run itself taken first (`doc.go:308-310`,
  `step.go:217-220`, test `step_attest_test.go:582`). That run exists only because the task reached
  its worker, so the report shows the delivery at least as well as the delivered event does.
- `start`: `started`, the held start's agent became free and its entry was raised
  (`doc.go:308-310`).
- `notice`: none. R7: "only telling closes it"; no event of this slice carries a notice, so a notice
  ends only by a withdrawal (`table.go:27-30`).
- `wait`: INFRA-2040 R3's ending events that end it in its work, as the sessions core says them:
  `woken` (the wait's time came), `task` (the daemon sent new work), `news` (news reached the
  session), `new_wait` (a new wait was declared) (`sessions/waits.go:37-38,84-87,149`). The claim's
  run ending is a withdrawal (`RunEnd`), and a fresh session marks the wait due.
- `deliver`: R7's "the task is delivered", which the delivery core says as `started`: a turn of the
  task started for the prompt it was sent (`delivery/tasks.go:358-363`).

Any other kind has no work outcome here. -/
def R7Outcome (k : String) (o : Outcome) : Prop :=
  (k = "step" ∧ (o = "delivered" ∨ o = "advanced")) ∨
  (k = "start" ∧ o = "started") ∨
  (k = "wait" ∧ (o = "woken" ∨ o = "task" ∨ o = "news" ∨ o = "new_wait")) ∨
  (k = "deliver" ∧ o = "started")

instance (k : String) (o : Outcome) : Decidable (R7Outcome k o) := by
  unfold R7Outcome; infer_instance

/-- The withdrawals the shared leaf names (`core.go:98-119`): "The composed step ends a Moot's entry
by it, so each core maps its own reasons onto these words and on no other." R7: "A backlog move or
a project pause ... closes the obligations of that issue or project", and "a named withdrawing event
of its producer". -/
def LeafWithdrawal (w : Withdrawal) : Prop :=
  w = "task_stopped" ∨ w = "entry_superseded" ∨ w = "task_withdrawn" ∨ w = "no_longer_wanted" ∨
    w = "backlog" ∨ w = "project_pause" ∨ w = "run_end" ∨ w = "nothing_to_tell"

instance (w : Withdrawal) : Decidable (LeafWithdrawal w) := by unfold LeafWithdrawal; infer_instance

/-- The withdrawing events the workflow core lists for the obligations it opens (workflow
`doc.go:311-312`): its task stopped, a later entry took its place, the task withdrawn, its agent no
longer wanted, its run ended, its issue moved to backlog, or its project paused. R7: "Each core lists
its withdrawing events, and the proof of R9 shows that no other event closes an obligation as
moot." -/
def WorkflowWithdrawal (w : Withdrawal) : Prop :=
  w = "task_stopped" ∨ w = "entry_superseded" ∨ w = "task_withdrawn" ∨ w = "no_longer_wanted" ∨
    w = "run_end" ∨ w = "backlog" ∨ w = "project_pause"

instance (w : Withdrawal) : Decidable (WorkflowWithdrawal w) := by
  unfold WorkflowWithdrawal; infer_instance

/-! ## The copy agrees -/

/-- On every kind a core opens, the copy's `validOutcome` accepts exactly R7's outcomes. -/
theorem validOutcome_iff_r7 (k : String) (o : Outcome) (hk : OpenedKind k) :
    validOutcome k o = true ↔ R7Outcome k o := by
  rcases hk with rfl | rfl | rfl | rfl | rfl <;>
    simp only [validOutcome, R7Outcome, Bool.or_eq_true, beq_iff_eq] <;>
    simp [Started, Delivered, Advanced, Woken, Core.Task, News, NewWait, or_assoc]

/-- The copy's `withdrawing` accepts exactly the leaf's withdrawals. -/
theorem withdrawing_iff_leaf (w : Withdrawal) : withdrawing w = true ↔ LeafWithdrawal w := by
  simp only [withdrawing, LeafWithdrawal, Bool.or_eq_true, decide_eq_true_eq, or_assoc]
  simp only [TaskStopped, EntrySuperseded, TaskWithdrawn, NoLongerWanted, Backlog, ProjectPause,
    RunEnd, NothingToTell]

/-- The workflow core's withdrawals are the leaf's, `nothing_to_tell` left out. -/
theorem workflowWithdrawal_leaf (w : Withdrawal) (h : WorkflowWithdrawal w) : LeafWithdrawal w := by
  unfold WorkflowWithdrawal at h
  unfold LeafWithdrawal
  rcases h with h | h | h | h | h | h | h <;> simp [h]

/-- The copy accepts a Close of a `save` obligation as `saved`, a kind no core opens at this head. -/
theorem save_has_no_opener : validOutcome "save" "saved" = true ∧ ¬ OpenedKind "save" := by decide

/-- info: 'Daemon.validOutcome_iff_r7' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms validOutcome_iff_r7
/-- info: 'Daemon.withdrawing_iff_leaf' depends on axioms: [propext] -/
#guard_msgs in #print axioms withdrawing_iff_leaf
/-- info: 'Daemon.workflowWithdrawal_leaf' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms workflowWithdrawal_leaf
/-- info: 'Daemon.save_has_no_opener' does not depend on any axioms -/
#guard_msgs in #print axioms save_has_no_opener

end Daemon
