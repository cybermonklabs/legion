import Cores.Workflow.Step

/-!
# ReturnedWait: an attester waiting for the inputs it returned is not a task waiting at its merge's gate

LEGION's decision of 2026-12-18 03:18Z (two wait kinds): `Wait = attestation` is the merge's gate's alone
(`passAttested`); an attester waiting for the inputs it returned (`returnAttested`) waits with `WaitReturned`. Before
it, both waits wrote `WaitAttestation`, so a merging attester whose last step failed an input held the fields of a task
waiting at its gate, and `gatedPassed` (LEGION's decision of 02:08Z) counted it passed for joins, coverage, `revocable`
and `standsOnMain`.

`failCase`: on a plan that attests, `a` implements and passed at `a1`; `m` needs `a`, merges, and runs its tester's
step, which attests `a`, joined at `a1`. `failA`: `m`'s tester fails naming `a`, its read holding `a` at `a1`.

- `returned`: the copy returns `a` to its implementer, `m` waits for it with `WaitReturned`, and `m` is not counted
  passed (`gatedPassed` and `inputPassed` false).
- `refutes`: the plant (the copy with `m`'s wait written as before the decision, `WaitAttestation`) counts `m` passed.
- `control`: on the plant, `a` is returned as on the copy and `m`'s tester's row failed: the plant differs only in the
  wait value.
-/

namespace Workflow.Faults.ReturnedWait

open Workflow

def failCase : State :=
  { (default : State) with
    issue := "L-12", generation := 3, attests := true
    tasks := [
      { (default : Task) with
        id := "a", «at» := 1, state := TaskPassed, passedHead := "a1", joinedHead := "a1"
        joinedInputs := [{ key := "head:a", head := "a1" }]
        line := [{ (default : LineStep) with
                   phase := Implementing, role := Implementer, claim := "ia", implements := true }] },
      { (default : Task) with
        id := "m", «at» := 1, state := TaskRunning, needs := ["a"], joinedHead := "a1", joinAttempt := 1
        joinedInputs := [{ key := "a", head := "a1" }]
        line := [{ (default : LineStep) with phase := Testing, role := Tester, claim := "t", attests := true },
                 { (default : LineStep) with phase := Merging, role := Merger, claim := "mg" }] }]
    runs := [{ (default : Run) with task := "a", place := 1, role := Implementer, claim := "ia", entry := 1, given := true },
             { (default : Run) with task := "m", place := 1, role := Tester, claim := "t", entry := 1, given := true }]
    lastEffect := 10 }

def failA : Event := NewReport 100
  { (default : Report) with
    key := "km", claim := "t", role := Tester, task := "m", generation := 3, serving := 3, entry := 1
    commit := "a1", verdict := VerdictFail, body := "{}", write := WriteWritten, record := "rec", version := 1
    session := "s", failedTasks := ["a"]
    read := { task := "m", position := 1, entry := 1, attempt := 1, head := "a1", inputs := [{ key := "a", head := "a1" }] } }

/-- The copy, but where it writes `m`'s wait at `failA` on `failCase` it writes `WaitAttestation`, as before LEGION's
decision of 2026-12-18 03:18Z. -/
def plant (s : State) (e : Event) : State × List Effect :=
  if s = failCase ∧ e = failA then
    ({ (step s e).1 with tasks := (step s e).1.tasks.map fun t =>
        if t.id == "m" then { t with wait := WaitAttestation } else t }, (step s e).2)
  else step s e

/-- The statement: after `m`'s tester's failure, `m` is not counted passed. -/
def NotCountedPassed (f : State → Event → State × List Effect) : Prop :=
  inputPassed (taskOf (f failCase failA).1.tasks "m").1 = false

theorem returned :
    NotCountedPassed step ∧ (taskOf (step failCase failA).1.tasks "m").1.wait = WaitReturned ∧
    gatedPassed (taskOf (step failCase failA).1.tasks "m").1 = false ∧
    (taskOf (step failCase failA).1.tasks "a").1.state = TaskRunning ∧
    (taskOf (step failCase failA).1.tasks "a").1.«at» = 1 := by
  unfold NotCountedPassed
  decide +kernel

theorem control :
    (taskOf (plant failCase failA).1.tasks "a").1 = (taskOf (step failCase failA).1.tasks "a").1 ∧
    (plant failCase failA).2 = (step failCase failA).2 ∧
    ((plant failCase failA).1.rows.find? fun r => r.task == "m" && r.role == Tester).map (·.verdict) =
      some VerdictFail := by
  decide +kernel

theorem refutes : ¬ NotCountedPassed plant := by
  unfold NotCountedPassed
  decide +kernel

/-- info: 'Workflow.Faults.ReturnedWait.returned' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms returned
/-- info: 'Workflow.Faults.ReturnedWait.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control
/-- info: 'Workflow.Faults.ReturnedWait.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes

end Workflow.Faults.ReturnedWait
