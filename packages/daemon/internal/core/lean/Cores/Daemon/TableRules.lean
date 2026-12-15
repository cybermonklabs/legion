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
- `notice` (workflow `doc.go:303-305`, `NoticeBound`): R7's row "a notice is owed". The workflow
  core answers an Open of a stop's notice, which the routed step gives no table in this slice
  (`workflow.go`, `coreEffect`); the kind and its bound stay in the leaf (`core.go`) and the table.

The sessions and delivery cores, which opened the `wait` and `deliver` kinds, are deleted
(LEGION's 2243e32a). The copy's `validOutcome` still names both kinds, as `core.ValidOutcome` does
(`deliver_has_no_opener`, `wait_has_no_opener`). -/
def OpenedKind (k : String) : Prop :=
  k = "step" ∨ k = "start" ∨ k = "notice"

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

Any other kind has no work outcome here. -/
def R7Outcome (k : String) (o : Outcome) : Prop :=
  (k = "step" ∧ (o = "delivered" ∨ o = "advanced")) ∨
  (k = "start" ∧ o = "started")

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
  rcases hk with rfl | rfl | rfl <;>
    simp only [validOutcome, R7Outcome, Bool.or_eq_true, beq_iff_eq] <;>
    simp [Started, Delivered, Advanced]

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

/-- The copy accepts a Close of a `deliver` obligation as `started`, as `core.ValidOutcome` does
(`core.go:66`), though no core opens the kind since the delivery core was deleted. -/
theorem deliver_has_no_opener :
    validOutcome "deliver" "started" = true ∧ ¬ OpenedKind "deliver" := by decide

/-- The copy accepts a Close of a `wait` obligation at each of `woken`, `task`, `news` and
`new_wait`, as `core.ValidOutcome` does (`core.go:68-69`), though no core opens the kind since the
sessions core was deleted. -/
theorem wait_has_no_opener :
    validOutcome "wait" "woken" = true ∧ validOutcome "wait" "task" = true ∧
      validOutcome "wait" "news" = true ∧ validOutcome "wait" "new_wait" = true ∧
      ¬ OpenedKind "wait" := by decide

/-- info: 'Daemon.validOutcome_iff_r7' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms validOutcome_iff_r7
/-- info: 'Daemon.withdrawing_iff_leaf' depends on axioms: [propext] -/
#guard_msgs in #print axioms withdrawing_iff_leaf
/-- info: 'Daemon.workflowWithdrawal_leaf' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms workflowWithdrawal_leaf
/-- info: 'Daemon.deliver_has_no_opener' does not depend on any axioms -/
#guard_msgs in #print axioms deliver_has_no_opener
/-- info: 'Daemon.wait_has_no_opener' does not depend on any axioms -/
#guard_msgs in #print axioms wait_has_no_opener

end Daemon
