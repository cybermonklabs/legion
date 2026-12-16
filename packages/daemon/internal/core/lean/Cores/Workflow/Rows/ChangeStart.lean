import Cores.Workflow.Faults.HeadFailedIgnored

/-!
# The defect's next change starts in any phase once no open run exists, unless the issue is out of the workflow

LEGION's decision of 21:34Z (rule 2's change guard): the open-run guard decides in any phase of the
issue. The defect's next change starts wherever the issue stands once no open run exists, of any
generation; a task that needs a cancelled task waits, and the next change's plan version decides it; a
cancelled task stays not done. An issue out of the workflow (`State.outOfWorkflow`, doc.go:49-50: its
Dispatch status is triage, icebox, backlog or done, `record.OutOfWorkflow`, `record/project.go:58-67`)
runs nothing, so the change does not start there; the runner keeps that gate (LEGION's lane,
cutover-head-failed `d98526ad`). The workflow's own `Done` phase is not out of the workflow.

The runner judges it (`startChangeIfDue`, `internal/workflow/next_change.go:655`), which today acts only
where the issue stands in verifying (`:657`). The issue's phases are the copy's `Phase` values; the issue
stands in verifying only once a task waits on its merge (`standing`: `TaskVerifying`). A `head_failed` that
cancels an integration task before any merge leaves no task there, so under today's gate the change never
starts.

`changeStarts` is the decided rule, `startsToday` today's gate, `ignoresHold` the gate that reads only the
open runs. `PhaseGuardRule` says a gate starts the change, in every phase, exactly when no open run exists
and the issue is not out of the workflow. `changeStarts_rule` proves it of the rule, for every state, so for
every reachable one; `today_refuted` refutes today's gate on the state a cancel before any merge reaches,
`today_never_starts` shows that under today's gate the change starts in no phase but verifying, whatever the
state, and `ignoresHold_refuted` refutes the open-runs-only gate on a held issue with no open run.
-/

namespace Workflow.Rows.ChangeStart

open Workflow Workflow.Rows Workflow.Faults.HeadFailedIgnored

/-- The issue's phases, as the copy has them. -/
def phases : List Phase :=
  [Admitted, Planning, Implementing, Testing, Reviewing, StepPhase, Accepting, Retro, Merging, Verifying, Done, Held]

/-- The decided rule: in any phase, the change starts once no open run exists, unless the issue is out of
the workflow. -/
def changeStarts (_ : Phase) (s : State) : Bool := s.openRuns.isEmpty && !s.outOfWorkflow

/-- Today's gate (`next_change.go:657`): only in verifying, once no open run exists. -/
def startsToday (p : Phase) (s : State) : Bool := p == Verifying && s.openRuns.isEmpty

/-- The planted fault: the gate that reads only the open runs, and starts the change in a held issue. -/
def ignoresHold (_ : Phase) (s : State) : Bool := s.openRuns.isEmpty

/-- A gate starts the defect's next change, in every phase, exactly when no open run exists and the issue
is not out of the workflow. -/
def PhaseGuardRule (g : Phase → State → Bool) : Prop :=
  ∀ (p : Phase) (s : State), g p s = true ↔ s.openRuns = [] ∧ s.outOfWorkflow = false

theorem changeStarts_rule : PhaseGuardRule changeStarts := by
  intro p s
  simp [changeStarts, List.isEmpty_iff]

/-- The issue stands in verifying: a task waits on its merge. -/
def standsVerifying (s : State) : Bool := s.tasks.any fun t => standing t == Verifying

/-- The state a cancel before any merge reaches: the cancel ends the task's open run itself (`endOpenRuns`;
LEGION, 22:33Z). -/
def cancelled : State :=
  (step (integration aOnMain) (NewHeadFailed 200 (ciAt "f" "f1"))).1

/-- The cancel was before any merge: no task of that state waits on its merge, and it has no open run. -/
theorem cancelled_before_merge :
    (cancelled.tasks.getD 1 default).state = TaskCancelled ∧ standsVerifying cancelled = false ∧
      cancelled.openRuns = [] ∧ cancelled.outOfWorkflow = false := by
  decide +kernel

/-- Today's gate does not meet the rule: on the cancelled state, in the phase the issue stands in (not
verifying), no open run exists and the change does not start. -/
theorem today_refuted : ¬ PhaseGuardRule startsToday := by
  intro h
  have := (h Testing cancelled).mpr cancelled_before_merge.2.2
  exact absurd this (by decide)

/-- Under today's gate, in no phase but verifying does the change ever start, whatever the state; with no
merge, nothing brings the issue to verifying, and the change never starts. -/
theorem today_never_starts (p : Phase) (hp : p ≠ Verifying) (s : State) : startsToday p s = false := by
  have : (p == Verifying) = false := by simpa using hp
  simp [startsToday, this]

/-- Under the rule, the change starts on the cancelled state in every phase of the issue. -/
theorem rule_starts_after_cancel : ∀ p ∈ phases, changeStarts p cancelled = true := by
  intro p _
  exact (changeStarts_rule p cancelled).mpr cancelled_before_merge.2.2

/-- The cancelled state with the issue held (out of the workflow): no open run, and still nothing may start. -/
def heldCancelled : State := { cancelled with outOfWorkflow := true }

/-- The open-runs-only gate does not meet the rule: on the held issue with no open run it starts the change,
in every phase, where the rule starts none. -/
theorem ignoresHold_refuted : ¬ PhaseGuardRule ignoresHold := by
  intro h
  have hs : ignoresHold Done heldCancelled = true := by
    simp [ignoresHold, heldCancelled, cancelled_before_merge.2.2.1]
  exact absurd ((h Done heldCancelled).mp hs).2 (by simp [heldCancelled])

/-- The control: the rule starts nothing on the held issue, and the open-runs-only gate starts the change
there, in the workflow's own `Done` phase too. -/
theorem held_control : changeStarts Done heldCancelled = false ∧ ignoresHold Done heldCancelled = true := by
  simp [changeStarts, ignoresHold, heldCancelled, cancelled_before_merge.2.2.1]

/-- info: 'Workflow.Rows.ChangeStart.changeStarts_rule' depends on axioms: [propext] -/
#guard_msgs in #print axioms changeStarts_rule
/-- info: 'Workflow.Rows.ChangeStart.today_refuted' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms today_refuted
/-- info: 'Workflow.Rows.ChangeStart.ignoresHold_refuted' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms ignoresHold_refuted

end Workflow.Rows.ChangeStart
