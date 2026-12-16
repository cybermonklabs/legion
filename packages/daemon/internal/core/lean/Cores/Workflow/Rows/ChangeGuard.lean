import Cores.Workflow.Rows.HeadFailedBranches

/-!
# Row 6's guard: only an open run holds the defect's next change

A recorded defect's next change starts only when no task runs (R22). LEGION ruled (19:28Z) what "runs" means
for that guard: a task holds the next change only while one of its steps has an attempt in progress, an open
run. A task that waits on its inputs, one that waits on a declared wait with no open run, and a cancelled task
do not hold it; the change's plan version decides what becomes of them. The runner applies the guard
(`startChangeIfDue`); the core holds the open runs it reads (`State.openRuns`). The runner's gate also holds the
change while the issue is out of the workflow (`Rows/ChangeStart.lean`, doc.go:49-50), so `changeMayStart` and
`GuardRule` read both; `openRuns_guard_refuted` refutes the gate that reads only the open runs on a held issue.

`cancel_frees_change` is row 1's cancel read against this guard: the cancel owes no start, so it opens no
attempt, and once the open runs end the next change can start, whatever the cancelled task and the tasks that
need it wait on. The cancel ends its task's own open runs itself (`endOpenRuns`; LEGION, 22:33Z), which
`HeadFailedWhole` states. `Faults/WaitingHoldsChange.lean` plants the guard that counts a waiting task as running
and shows the deadlock it makes.
-/

namespace Workflow.Rows.ChangeGuard

open Workflow Workflow.Rows Workflow.Rows.HeadFailed

/-- A task holds the next change while one of its steps has an open run. -/
def holdsChange (s : State) (t : Task) : Bool := s.openRuns.any (fun r => r.task == t.id)

/-- A guard: whether a task holds the next change. -/
abbrev Guard := State → Task → Bool

/-- The next change may start under guard `g`: no task holds it. -/
def mayStart (g : Guard) (s : State) : Bool := !(s.tasks.any (g s))

/-- The rule for a guard, read against row 1's cancel: from the state a cancel reaches, once the open runs
have ended (the runner closes them on their `end_step`), the next change may start. -/
def FreesChange (g : Guard) : Prop :=
  ∀ (s : State) (at_ : Core.Time) (hf : HeadFailed), Contract s → CurrentHead s hf →
    implements (named s hf) = false → (∀ x ∈ implementationInputs s.tasks (named s hf), OnMain (taskOf s.tasks x).1) →
    ∀ s'' : State, s''.tasks = (step s (NewHeadFailed at_ hf)).1.tasks → s''.openRuns = [] → mayStart g s'' = true

theorem frees_change : FreesChange holdsChange := by
  intro s at_ hf _ _ _ _ s'' _ hruns
  simp [mayStart, holdsChange, hruns]

/-- Row 1's cancel against row 6's guard: the cancel opens no attempt (it owes no start of any task), and once
the open runs end the next change may start. -/
theorem cancel_frees_change (s : State) (at_ : Core.Time) (hf : HeadFailed) (hc : Contract s) (h : CurrentHead s hf)
    (hr : (named s hf).lastReturn.head ≠ hf.head) (himp : implements (named s hf) = false)
    (hall : ∀ x ∈ implementationInputs s.tasks (named s hf), OnMain (taskOf s.tasks x).1) :
    (∀ i, countStarts i (step s (NewHeadFailed at_ hf)).2 = 0) ∧
      ∀ s'' : State, s''.tasks = (step s (NewHeadFailed at_ hf)).1.tasks → s''.openRuns = [] →
        mayStart holdsChange s'' = true :=
  ⟨(((head_failed_rule s at_ hf hc).2 h hr).2.1 himp hall).2.2.2.2.2.1,
    frees_change s at_ hf hc h himp hall⟩

/-- info: 'Workflow.Rows.ChangeGuard.cancel_frees_change' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms cancel_frees_change

/-! ## The guard, both ways, over every open run (the review's H4) and the issue's hold -/

/-- LEGION's guard (19:28Z), with the runner's gate (`Rows/ChangeStart.lean`; doc.go:49-50): the next change
may start exactly when no attempt is in progress, that is, no open run exists, a run of a task the plan no
longer names included, and the issue is not out of the workflow. -/
def changeMayStart (s : State) : Bool := s.openRuns.isEmpty && !s.outOfWorkflow

/-- The rule for a guard over the state: it lets the next change start exactly when no open run exists and the
issue is not out of the workflow. -/
def GuardRule (g : State → Bool) : Prop := ∀ s : State, g s = true ↔ s.openRuns = [] ∧ s.outOfWorkflow = false

theorem changeMayStart_rule : GuardRule changeMayStart := by
  intro s
  simp [changeMayStart, List.isEmpty_iff]

/-- The open run of a task the plan no longer names. -/
def goneRun : OpenRun :=
  { generation := 1, task := "gone", place := 1, role := "implementer", claim := "c", entry := 1, retroOpen := false }

/-- A state whose one open run belongs to a task the plan no longer names. -/
def orphanRun : State := { (default : State) with openRuns := [goneRun] }

/-- The guard that reads only the plan's tasks lets the change start over an open run of a removed task. -/
theorem tasks_guard_refuted : ¬ GuardRule (mayStart holdsChange) := by
  intro h
  have := ((h orphanRun).mp (by decide)).1
  exact absurd this (by decide)

/-- The guard that never holds lets the change start over any open run. -/
theorem never_guard_refuted : ¬ GuardRule (fun _ => true) := by
  intro h
  exact absurd ((h orphanRun).mp rfl).1 (by decide)

/-- A held issue (out of the workflow) with no open run. -/
def heldIssue : State := { (default : State) with outOfWorkflow := true }

/-- The guard that reads only the open runs lets the change start in a held issue. -/
theorem openRuns_guard_refuted : ¬ GuardRule (fun s => s.openRuns.isEmpty) := by
  intro h
  exact absurd ((h heldIssue).mp (by decide)).2 (by decide)

/-- info: 'Workflow.Rows.ChangeGuard.changeMayStart_rule' depends on axioms: [propext] -/
#guard_msgs in #print axioms changeMayStart_rule
/-- info: 'Workflow.Rows.ChangeGuard.openRuns_guard_refuted' does not depend on any axioms -/
#guard_msgs in #print axioms openRuns_guard_refuted

end Workflow.Rows.ChangeGuard
