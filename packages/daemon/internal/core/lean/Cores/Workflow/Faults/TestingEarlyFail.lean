import Cores.Workflow.TestingLaws
import Cores.Workflow.Witnesses.Testing

/-!
# TestingEarlyFail: a testing decision that acts before the tester's report

`plant` is the copy's `decideTesting` with a tester's row that has no report yet read as taken at the step's time,
with a serial and the pull request's head as its tested head. On `Witnesses.Testing.earlyFail` `a`'s tester has not
reported and a failing state is held at `h9`: no report of `a` waits, so the copy moves nothing, and the plant sends
the work back (`controls`). `early_fail_moves_nothing` stated over the plant is false (`refutes`).
-/

namespace Workflow.Faults.TestingEarlyFail

open Workflow Workflow.TestingRules Workflow.Witnesses.Testing

def plant (st : Stepping) (ti : Nat) (cause : String) : Bool × Stepping :=
  let t := st.s.tasks.getD ti default
  decideTesting
    { st with s.rows := st.s.rows.map fun r =>
        if r.task = t.id ∧ r.completed = 0 then
          { r with completed := st.«at», serialKnown := true, testedHead := t.pullHead }
        else r } ti cause

/-- No report of `a` waits; the copy moves nothing, and the plant returns the work. -/
theorem controls : ¬ Waits earlyFail.s (earlyFail.s.tasks.getD 0 default) ∧
    (decideTesting earlyFail 0 CauseState).1 = false ∧ (plant earlyFail 0 CauseState).1 = true := by
  decide +kernel

theorem refutes : ¬ EarlyFailMovesNothing plant := by
  intro h
  have := congrArg Prod.fst (h earlyFail 0 CauseState (by decide +kernel))
  revert this
  decide +kernel

/-- info: 'Workflow.Faults.TestingEarlyFail.controls' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms controls
/-- info: 'Workflow.Faults.TestingEarlyFail.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes

end Workflow.Faults.TestingEarlyFail
