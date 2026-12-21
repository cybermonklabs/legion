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

CLOSED (W4): `Faults/L15.lean` now plants today's call 2 against the step's own row: the run of the report's role at
its own task and place, `movedBack` that run's, refused unspent with nothing owed. `twoTesters` (kept here as it
stood in `Faults/L15.lean` at 6ec23e15) is no counterexample under it: the faulted step takes `a`'s pass and moves
`a` to reviewing, as the copy does (`own_row_takes_the_pass`); the refutation is now clause 5b on `Witness.reentered`
(`Faults.L15.refutes`). The faulted step is the copy's at every event but a report (`faulted_step_keeps_other_events`).
-/

namespace AccWf.L15Reading

open Workflow Workflow.Witness

/-- Task `a` at testing, its tester's run of entry 1; task `b`, whose tester step raised the role's entry to 2 by a
move back. -/
def twoTesters : State :=
  { Witness.at_ 3 with
    tasks := (Witness.at_ 3).tasks ++
      [{ (default : Task) with id := "b", «at» := 1, state := TaskRunning, line := [Witness.stepOf Testing Tester "t"] }],
    runs := (Witness.at_ 3).runs ++ [{ Witness.run 1 Tester "t" 2 with task := "b", movedBack := true }] }

theorem readings_differ :
    let r := tester VerdictPass
    let t := twoTesters.tasks.getD 0 default
    -- today's row: the run of the role at the report's own task and place
    (entryRun twoTesters.runs t.id (rolePlace t r.role) r.role).1.entry = 1 ∧
    r.entry = 1 ∧
    -- the fault's reading: the role's run of the highest entry, of another task, raised by a move back
    (roleEntryRun twoTesters.runs r.role).1.entry = 2 ∧
    (roleEntryRun twoTesters.runs r.role).1.task = "b" ∧
    (roleEntryRun twoTesters.runs r.role).1.movedBack = true ∧
    -- the copy, which reads today's row (and adds rule 8c's owe), takes the pass and moves `a` to reviewing
    ((step twoTesters (NewReport 200 r)).1.tasks.getD 0 default).«at» = 4 := by
  decide +kernel

/-- CLOSED: the faulted step, which now reads the step's own row, takes `a`'s pass on `twoTesters` and moves `a` to
reviewing, as the copy does: the cross-task read is gone. -/
theorem own_row_takes_the_pass :
    ((Workflow.Faults.L15.step twoTesters (NewReport 200 (tester VerdictPass))).1.tasks.map (·.«at»)) = [4, 1] ∧
    ((step twoTesters (NewReport 200 (tester VerdictPass))).1.tasks.map (·.«at»)) = [4, 1] := by
  decide +kernel

/-- CLOSED: the faulted `step` is the copy's at every event but a report, so an `AwaitAgent` holds its start under it
(it kept only the report, delivered and pull-request branches at 6ec23e15). -/
theorem faulted_step_keeps_other_events :
    (step C5Witness.busyAt2 (NewAwaitAgent 300 C5Witness.implStart)).2.map (·.kind) = [EffectAwaitAgent, EffectOpen] ∧
    (Workflow.Faults.L15.step C5Witness.busyAt2 (NewAwaitAgent 300 C5Witness.implStart)).2.map (·.kind) =
      [EffectAwaitAgent, EffectOpen] := by
  decide +kernel

#print axioms readings_differ
/-- info: 'AccWf.L15Reading.own_row_takes_the_pass' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms own_row_takes_the_pass
/--
info: 'AccWf.L15Reading.faulted_step_keeps_other_events' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms faulted_step_keeps_other_events

end AccWf.L15Reading
