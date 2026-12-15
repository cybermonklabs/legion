import Cores.Workflow.Faults.L15
import Cores.Workflow.C5

/-!
# S1 (L15): what the planted rule reads on its own counterexample

Today's call 2 (`origin/main` d6f876b1, `workflow/engine.go:1690-1708`) judges
`intake.EntryFence(*issue, fact.Role, fact.Entry, row.Entry, row.EntryMovedBack, ...)` where `row` is
`e.stepRowOn(ctx, tx, *issue, s.walk, fact.Role)`: `record.RoleRowAt` on the completion's own task, which for a task
of a plan is `StepRowOf(rows, role, task, place)` (`record/phase_rows.go:34-46,74-89`): "each step a role runs keeps
a row of its own". `EntryFence` compares only where `record.EntriesDiffer(entry, current)` (`intake/facts.go:3500`).

The copy's rule 8 (`Step.lean:531-547`) compares the report's entry with the run of the role at the report's own task
and place, as today's row does. The planted fault instead compares it with the role's run of the highest entry across
all tasks (`Faults/L15.lean:73`, `roleEntryRun`). On the fault's own counterexample `twoTesters` the two readings
differ: task `a`'s own tester run is at entry 1, the report's entry is 1 (no difference, so today's fence does not
fire), and the role's highest run is task `b`'s, at entry 2, raised by a move back (the fault fires). So the
refutation's counterexample comes from the cross-task read, not from today's rule.
-/

namespace AccWf.L15Reading

open Workflow Workflow.Witness

theorem readings_differ :
    let r := tester VerdictPass
    let t := Workflow.Faults.L15.twoTesters.tasks.getD 0 default
    -- today's row: the run of the role at the report's own task and place
    (entryRun Workflow.Faults.L15.twoTesters.runs t.id (rolePlace t r.role) r.role).1.entry = 1 ∧
    r.entry = 1 ∧
    -- the fault's reading: the role's run of the highest entry, of another task, raised by a move back
    (roleEntryRun Workflow.Faults.L15.twoTesters.runs r.role).1.entry = 2 ∧
    (roleEntryRun Workflow.Faults.L15.twoTesters.runs r.role).1.task = "b" ∧
    (roleEntryRun Workflow.Faults.L15.twoTesters.runs r.role).1.movedBack = true ∧
    -- the copy, which reads today's row (and adds rule 8c's owe), takes the pass and moves `a` to reviewing
    ((step Workflow.Faults.L15.twoTesters (NewReport 200 r)).1.tasks.getD 0 default).«at» = 4 := by
  decide +kernel

/-- The faulted `step` is not the copy with one change: it keeps only the report, delivered and pull-request branches
of an older dispatch (`Faults/L15.lean:200-206`), so an `AwaitAgent` that the copy holds (`await_agent` and its
`open`) does nothing under it. The refutation uses a report only, so this does not touch `refutes`. -/
theorem faulted_step_drops_other_events :
    (step (C5Witness.at_ 2) (NewAwaitAgent 300 C5Witness.implStart)).2.map (·.kind) = [EffectAwaitAgent, EffectOpen] ∧
    Workflow.Faults.L15.step (C5Witness.at_ 2) (NewAwaitAgent 300 C5Witness.implStart) = (C5Witness.at_ 2, []) := by
  decide +kernel

#print axioms readings_differ
#print axioms faulted_step_drops_other_events

end AccWf.L15Reading
