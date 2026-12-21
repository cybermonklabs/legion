import Cores.Workflow.Review

namespace Workflow.Faults.AttestationSteps

private def input : Task :=
  { (default : Task) with
    id := "a", «at» := 1, state := TaskPassed, passedHead := "input",
    line := [{ (default : LineStep) with phase := Implementing, role := Implementer, implements := true }] }

private def reviewer : Task :=
  { (default : Task) with
    id := "c", «at» := 1, state := TaskRunning, needs := ["a"], joinAttempt := 1,
    line := [{ (default : LineStep) with phase := Reviewing, role := Reviewer, attests := true }] }

private def savedRead : Attestation :=
  { task := "a", attester := "c", position := 1, entry := 1, stepID := "first-run", attempt := 1,
    sourceHead := "input", readHead := "reviewed", verdict := VerdictRead, report := "read" }

private def replacement : Run :=
  { (default : Run) with
    task := "c", place := 1, role := Reviewer, entry := 1,
    stepID := "replacement-run", given := true }

private def approvalStart (a : Attestation) : Stepping :=
  { s := { (default : State) with attests := true, tasks := [input, reviewer], runs := [replacement], evidence := [a] },
    effects := [], «at» := 200 }

private def approvalRow (head : String) : Row :=
  { (default : Row) with
    decision := { (default : ReviewDecision) with state := DecisionApproved, head },
    record := "approval" }

/-- The previous approval always assigned the standing run's step, even when it used a saved read. -/
def approveWithStandingStep (st : Stepping) (t : Task) (row : Row) : Bool × Stepping := Id.run do
  let inputs := attestedInputs st.s t t.«at»
  if inputs.length == 0 then
    return (true, st)
  let head := row.decision.head
  if head == "" || t.wait != "" then
    return (false, st)
  let (entry, _) := entryRun st.s.runs t.id (rolePlace t Reviewer) Reviewer
  let mut approvals : List Attestation := []
  for id in inputs do
    let (input, _) := taskOf st.s.tasks id
    let (a, read) := evidenceOf st.s.evidence id t.id t.«at»
    let «of» := a.entry == entry.entry && a.attempt == t.joinAttempt
    if read && «of» && a.verdict == VerdictFail then
      return (false, st)
    let read := read && «of» && a.sourceHead == input.passedHead && a.readHead == head && a.verdict == VerdictRead
    let constructed := head == input.passedHead || t.joinedHead == head && headOf t.joinedInputs id == input.passedHead
    if input.passedHead == "" || id != t.id && !stepsPassed input || !constructed && !read then
      return (false, st)
    approvals := approvals ++ [{ task := id, attester := t.id, position := t.«at», entry := entry.entry,
                                 stepID := entry.stepID, attempt := t.joinAttempt, sourceHead := input.passedHead,
                                 readHead := head, verdict := VerdictPass, report := row.record }]
  let mut st := st
  for a in approvals do
    st := { st with s.evidence := putAttestation st.s.evidence a }
  return (true, st)

private def approvalEvidence (f : Stepping → Task → Row → Bool × Stepping) (readHead head : String) :
    Bool × List (String × String × Int64) :=
  let (ok, st) := f (approvalStart { savedRead with readHead }) reviewer (approvalRow head)
  (ok, st.s.evidence.map fun a => (a.verdict, a.stepID, a.entry))

/-- A matching saved read gives the pass its step even when the approval could use the input head directly.
An approval at that head with a nonmatching read keeps the standing step instead. -/
theorem saved_read_approval_step :
    approvalEvidence approveAttestation "reviewed" "reviewed" = (true, [(VerdictPass, "first-run", 1)]) ∧
    approvalEvidence approveAttestation "input" "input" = (true, [(VerdictPass, "first-run", 1)]) ∧
    approvalEvidence approveAttestation "reviewed" "input" = (true, [(VerdictPass, "replacement-run", 1)]) := by
  decide +kernel

/-- The old stamp takes the same approval but gives the pass the replacement run's step. -/
theorem standing_step_breaks_saved_read_approval :
    approvalEvidence approveWithStandingStep "reviewed" "reviewed" = (true, [(VerdictPass, "replacement-run", 1)]) ∧
    approvalEvidence approveWithStandingStep "reviewed" "reviewed" ≠ (true, [(VerdictPass, "first-run", 1)]) := by
  decide +kernel

private def tester : Task :=
  { reviewer with line := [{ (default : LineStep) with phase := Testing, role := Tester, attests := true }] }

private def reportingRun : Run :=
  { replacement with role := Tester, claim := "L-7/tester", stepID := "reporting-run" }

private def standingRun : Run := { reportingRun with entry := 2, stepID := "standing-run" }

private def report : Report :=
  { (default : Report) with
    task := "c", role := Tester, claim := "L-7/tester", entry := 1, verdict := VerdictPass,
    commit := "tested", record := "test-report",
    read := { task := "c", position := 1, entry := 2, attempt := 1, head := "tested",
              inputs := [{ key := "a", head := "input" }] } }

private def reportState : State :=
  { (default : State) with attests := true, tasks := [input, tester], runs := [standingRun] }

private def competingRuns : State :=
  { reportState with
    runs := [standingRun, { reportingRun with claim := "other" },
             reportingRun, { reportingRun with stepID := "second-match" }] }

private def loadedRunState : State :=
  { competingRuns with attestationRun := { reportingRun with stepID := "loaded-run" } }

/-- Restore the old stamp on the same rows, without changing which reports are accepted. -/
def reportWithStandingStep (s : State) (t : Task) (row : Row) (entry : Run) (r : Report) (current late : Bool) :
    List Attestation × String × String :=
  let (kept, code, words) := attestationOf s t row entry r current late
  (kept.map (fun a => { a with stepID := entry.stepID }), code, words)

private def reportEvidence
    (f : State → Task → Row → Run → Report → Bool → Bool → List Attestation × String × String)
    (s : State) (r : Report) : List (String × String × Int64) × String :=
  let (kept, code, _) := f s tester default standingRun r true false
  (kept.map (fun a => (a.verdict, a.stepID, a.entry)), code)

/-- The older report is accepted against entry 2, but it names its reporting step. The separately loaded run
takes priority over matching rows in `runs`; without it, the first matching row wins. A nonmatch does not
borrow the standing step, while a report from the standing entry still names it. -/
theorem earlier_entry_report_step :
    reportEvidence attestationOf loadedRunState report = ([(VerdictPass, "loaded-run", 2)], "") ∧
    reportEvidence attestationOf competingRuns report = ([(VerdictPass, "reporting-run", 2)], "") ∧
    reportEvidence attestationOf reportState report = ([(VerdictPass, "", 2)], "") ∧
    reportEvidence attestationOf reportState { report with entry := 2 } = ([(VerdictPass, "standing-run", 2)], "") := by
  decide +kernel

/-- The old stamp accepts the earlier report but names the newer, standing run. -/
theorem standing_step_breaks_earlier_entry_report :
    reportEvidence reportWithStandingStep loadedRunState report = ([(VerdictPass, "standing-run", 2)], "") ∧
    reportEvidence reportWithStandingStep loadedRunState report ≠ ([(VerdictPass, "loaded-run", 2)], "") := by
  decide +kernel

end Workflow.Faults.AttestationSteps
