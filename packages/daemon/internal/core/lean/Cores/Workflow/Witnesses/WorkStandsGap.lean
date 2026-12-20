import Cores.Workflow.SettleAttest

/-!
# `WorkStands`: where the old guard and doc.go:653 parted

doc.go:653 says a step's work stands "once its row completed, or on a reviewer's own approval", and doc.go:16 says a
Completed time of 0 reads as not completed. Before LEGION's `81211bb4`, `attest.go:851` skipped a task only where the
row was a reviewer's, not completed, and carried no approval of the reviewer's own (`WorkStands`); for every other role
it treated the work as standing even where the row was not completed, and settled the task. LEGION dropped the
`row.Role == Reviewer` condition (`81211bb4`, copied in by the join's `6840e24b8aca`), so the copy's guard is now
doc.go:653's rule (`WorkStandsDoc`).

`old_guard_settles_uncompleted` keeps the record: on `uncompleted`, task `x` waiting for attestation at its implementing
place with its implementer row claimed and not completed, and on `noRow`, where `x` has no row, the old guard held and
the rule does not; the fixed copy now leaves `x` waiting in both, with no `end_step`.
-/

namespace Workflow.Witnesses.WorkStandsGap

open Workflow Workflow.SettleAttest SettleFrame

/-- `x` waits for attestation at its implementing place, its implementer row claimed, not completed. -/
def uncompleted : Stepping :=
  { soloCase with s.rows := [{ (default : Row) with task := "x", place := 1, role := Implementer, claim := "c" }] }

/-- `x` waits for attestation at its implementing place, with no row there. -/
def noRow : Stepping := { soloCase with s.rows := [] }

/-- The old guard counted `x`'s work as standing where doc.go:653 does not, on both; the fixed copy leaves `x` waiting
with no `end_step`. -/
theorem old_guard_settles_uncompleted :
    WorkStands uncompleted.s (uncompleted.s.tasks.getD 0 default) ∧
    ¬ WorkStandsDoc uncompleted.s (settleAt uncompleted 0).s (uncompleted.s.tasks.getD 0 default) ∧
    (stepRow uncompleted.s (uncompleted.s.tasks.getD 0 default)).claim = "c" ∧
    (settleAttestations uncompleted).effects.any (fun f => f.kind == EffectEndStep && f.step.task == "x") = false ∧
    ((settleAttestations uncompleted).s.tasks.getD 0 default).wait = WaitAttestation ∧
    WorkStands noRow.s (noRow.s.tasks.getD 0 default) ∧
    ¬ WorkStandsDoc noRow.s (settleAt noRow 0).s (noRow.s.tasks.getD 0 default) ∧
    (settleAttestations noRow).effects.any (fun f => f.kind == EffectEndStep && f.step.task == "x") = false := by
  decide +kernel

/--
info: 'Workflow.Witnesses.WorkStandsGap.old_guard_settles_uncompleted' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms old_guard_settles_uncompleted

end Workflow.Witnesses.WorkStandsGap
