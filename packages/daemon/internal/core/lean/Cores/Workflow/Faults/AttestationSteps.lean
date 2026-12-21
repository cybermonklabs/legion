import Cores.Workflow.Review

namespace Workflow.Faults.AttestationSteps

private def input : Task :=
  { (default : Task) with id := "a", «at» := 1, state := TaskPassed, passedHead := "input",
    line := [{ (default : LineStep) with phase := Implementing, role := Implementer, implements := true }] }

private def reviewer : Task :=
  { (default : Task) with id := "c", «at» := 1, state := TaskRunning, needs := ["a"], joinAttempt := 1,
    line := [{ (default : LineStep) with phase := Reviewing, role := Reviewer, attests := true }] }

private def savedRead : Attestation :=
  { task := "a", attester := "c", position := 1, entry := 1, stepID := "first-run", attempt := 1,
    sourceHead := "input", readHead := "reviewed", verdict := VerdictRead, report := "read" }

private def replacement : Run :=
  { (default : Run) with task := "c", place := 1, role := Reviewer, entry := 1,
    stepID := "replacement-run", given := true }

private def approvalStart (a : Attestation) : Stepping :=
  { s := { (default : State) with attests := true, tasks := [input, reviewer], runs := [replacement], evidence := [a] },
    effects := [], «at» := 200 }

private def approvalRow (head : String) : Row :=
  { (default : Row) with decision := { (default : ReviewDecision) with state := DecisionApproved, head },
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

end Workflow.Faults.AttestationSteps
