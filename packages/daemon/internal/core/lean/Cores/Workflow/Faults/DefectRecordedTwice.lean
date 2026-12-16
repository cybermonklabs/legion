import Cores.Workflow.Rows.ReportPath

/-!
# Row 1a's defect is recorded once: the planted fault records it again

LEGION's ruling of 22:33Z makes `record_defect` idempotent on `{Task, Place, Why}` while that defect's next change
has not started (`State.openDefects`). Before commit 8eb57361 the copy's `returnWork` emitted `record_defect` at every
failure no return could take back; `returnWorkTwice` is today's `returnWork` with that defect branch.

The reachable sequence runs the copy's `step` on the integration task `f` of `gateIssue`, which tests `a` (on main)
and `x`, then merges. `f`'s tester fails `a`: the defect is recorded and opened. The report's step ends with the
attestation settle (doc.go:553), which joins `f` again at its first attesting place, its join attempt raised; a later
`Settle` leaves it so. The runner makes that join and gives the tester the run of entry 2 (`joined`, the state the
adapter loads), and the tester fails `a` again with the same summary, so with the same `{Task, Place, Why}`: the copy
records nothing new. `refutes` shows that `ReportPathRule` refuses `returnWorkTwice` at that second failure, and
`refutes_first` at the first, where the fault records the defect without opening it.
-/

namespace Workflow.Faults.DefectRecordedTwice

open Workflow Workflow.Rows Workflow.Rows.Fixtures Workflow.Rows.FailedFix Workflow.Rows.HeadFailed
  Workflow.Rows.ReportPath

/-- The copy's `returnWork` before 8eb57361: its defect branch records the defect whether or not it is open. -/
def returnWorkTwice (st : Stepping) (ti : Nat) (returnTo : Int64) (carried : Handoff) (reason : String) (round : Bool)
    (ended : Notice) (worked : StepRecord) : Stepping := Id.run do
  let (why, isDefect) := defectOf st.s (st.s.tasks.getD ti default) returnTo
  if isDefect then
    let t := st.s.tasks.getD ti default
    let st := (emit st { (default : Effect) with
      kind := EffectRecordDefect, defect := { task := t.id, place := t.«at», why } }).2
    return moveOn st ti carried ended { worked with result := ResultFailed }
  let waited := (st.s.tasks.getD ti default).wait == WaitAttestation
  let (returned, st) := returnAttested st ti carried round
  if returned then
    if !waited then
      return (emit st { (default : Effect) with kind := EffectEndStep, step := { worked with result := ResultFailed } }).2
    return st
  let mut st := st
  let mut t := st.s.tasks.getD ti default
  let (target, counts) := returnPlace t returnTo
  if target == 0 then
    return st
  t := { t with wait := "" }
  let worked := { worked with result := ResultFailed, returnedTo := target }
  let «from» := t.«at»
  let again := target == «from»
  t := { t with «at» := target, pass := t.pass + 1, reruns := if again then t.reruns + 1 else 0 }
  let mut tells : List Effect := []
  if round || counts then
    let (counted, told) := countRound st.s t st.s.pullRequest «from»
    t := counted
    tells := told
  st := { st with s.tasks := putTask st.s.tasks ti t }
  let owed := st.effects.length
  st := enter st t true carried reason ended
  let (fresh, rerunTold) := rerunTells st.s t again
  if fresh then
    let (effects, waited, held) := oweFreshFrom st.effects owed t.id
    st := { st with effects }
    if let some episode := waited then st := setAgentWaitFresh st episode
    if held then st := setChildrenWaitFresh st t.id
  for e in tells ++ rerunTold do
    st := (emit st e).2
  st := (emit st { (default : Effect) with kind := EffectEndStep, step := worked }).2
  return st

/-- `f`'s tester passed `x` in the run that failed `a`. -/
def passX : Attestation := { failA with task := "x", sourceHead := "x1", verdict := VerdictPass }

/-- The row of `f`'s tester as its fail report completes it. -/
def reportedF : Row :=
  { (default : Row) with
    task := "f", place := 1, role := Tester, claim := "LEG-7/tester", commit := "f1", verdict := VerdictFail,
    summary := "a breaks", report := "{}", completed := 200, failedTasks := ["a"] }

/-- The first failure as `report` hands it to `returnWork`: `gateIssue` with the row completed and the evidence
kept. -/
def firstFail : Stepping := { s := { gateIssue with evidence := [failA, passX], rows := [reportedF] }, effects := [], «at» := 200 }

/-- The defect the first failure records. -/
def theDefect : Defect := defectFor firstFail.s (firstFail.s.tasks.getD 2 default)

/-- After the first failure and a `Settle`. -/
def settled : State := (step (step gateIssue (NewReport 200 failsA)).1 (NewSettle 300)).1

/-- The runner makes `f`'s join of attempt 2, at head `f2`, and gives its tester the run of entry 2. -/
def joined : State :=
  { settled with
    tasks := settled.tasks.set 2 { settled.tasks.getD 2 default with wait := "", joinedHead := "f2" },
    runs := putRun settled.runs (run "f" 1 Tester 2) }

/-- `f`'s tester fails `a` again, in the run of entry 2, at the join's head, with the same summary. -/
def failsA2 : Report :=
  { reportOf "f-fail-2" Tester "f" 2 VerdictFail "a breaks" with commit := "f2", failedTasks := ["a"], body := "{}" }

def failA2 : Attestation := { failA with entry := 2, attempt := 2, readHead := "f2" }

def passX2 : Attestation := { passX with entry := 2, attempt := 2, readHead := "f2" }

def reportedF2 : Row := { reportedF with commit := "f2", completed := 400 }

/-- The second failure as `report` hands it to `returnWork`: `joined` with the row completed and the evidence kept. -/
def secondFail : Stepping :=
  { s := { joined with evidence := [failA2, passX2], rows := [reportedF2] }, effects := [], «at» := 400 }

/-- Reachable, over the copy's `step`: the first failure records the defect once and opens it; the step's settle joins
`f` again, and a `Settle` leaves it so; the second failure, with the same `{Task, Place, Why}`, records nothing new and
leaves the defect open. Where the defect were not open the same failure would record it: the open defect is why. The
second failure's row and evidence are those of `secondFail`. -/
theorem copy_records_once :
    let r1 := step gateIssue (NewReport 200 failsA)
    let r2 := step r1.1 (NewSettle 300)
    let r3 := step joined (NewReport 400 failsA2)
    countDefects r1.2 = 1 ∧ r1.1.openDefects = [theDefect] ∧
      (r1.1.tasks.getD 2 default).wait = WaitJoin ∧ (r1.1.tasks.getD 2 default).joinAttempt = 2 ∧
      r2.1.tasks.getD 2 default = r1.1.tasks.getD 2 default ∧ countDefects r2.2 = 0 ∧
      defectFor secondFail.s (secondFail.s.tasks.getD 2 default) = theDefect ∧
      countDefects r3.2 = 0 ∧ r3.1.openDefects = [theDefect] ∧
      r3.1.evidence = secondFail.s.evidence ∧ r3.1.rows = secondFail.s.rows ∧
      countDefects (step { joined with openDefects := [] } (NewReport 400 failsA2)).2 = 1 := by
  decide +kernel

/-- The fault records the defect at both failures; the copy records it at the first alone. -/
theorem fault_records_twice :
    countDefects (returnWorkTwice firstFail 2 0 default "" false fEnded fWorked).effects = 1 ∧
      countDefects (returnWorkTwice secondFail 2 0 default "" false fEnded fWorked).effects = 1 ∧
      countDefects (returnWork firstFail 2 0 default "" false fEnded fWorked).effects = 1 ∧
      countDefects (returnWork secondFail 2 0 default "" false fEnded fWorked).effects = 0 := by
  decide +kernel

/-- At the reachable second failure the defect is open, so row 1a allows no record of it; the fault records it. -/
theorem refutes : ¬ ReportPathRule returnWorkTwice := by
  intro h
  have hc : Contract secondFail.s := by unfold Contract ImplementsAtSteps; decide +kernel
  have ha : Attesting secondFail.s 2 := by decide +kernel
  obtain ⟨⟨l, hl, -, hopen⟩, -⟩ := (h secondFail 2 default "" false fEnded fWorked hc ha).1 (by decide +kernel)
    (by decide +kernel)
  have h0 := (hopen (by decide +kernel)).1
  have hl' : (returnWorkTwice secondFail 2 0 default "" false fEnded fWorked).effects = l := by
    rw [hl]; rfl
  rw [← hl'] at h0
  exact absurd h0 (by decide +kernel)

/-- The rule refuses the fault at the first failure too: a record opens the defect it records (so the second failure
finds it open), and the fault opens nothing. -/
theorem refutes_first : ¬ ReportPathRule returnWorkTwice := by
  intro h
  have hc : Contract firstFail.s := by unfold Contract ImplementsAtSteps; decide +kernel
  have ha : Attesting firstFail.s 2 := by decide +kernel
  obtain ⟨⟨l, -, hnew, -⟩, -⟩ := (h firstFail 2 default "" false fEnded fWorked hc ha).1 (by decide +kernel)
    (by decide +kernel)
  exact absurd (hnew (by decide +kernel)).2.2 (by decide +kernel)

/--
info: 'Workflow.Faults.DefectRecordedTwice.copy_records_once' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms copy_records_once
/--
info: 'Workflow.Faults.DefectRecordedTwice.fault_records_twice' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms fault_records_twice
/-- info: 'Workflow.Faults.DefectRecordedTwice.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes
/--
info: 'Workflow.Faults.DefectRecordedTwice.refutes_first' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms refutes_first

end Workflow.Faults.DefectRecordedTwice
