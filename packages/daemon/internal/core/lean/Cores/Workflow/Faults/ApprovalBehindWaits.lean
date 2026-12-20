import Cores.Workflow.Witnesses.PullHead

/-!
# ApprovalBehindWaits: a task waiting at a review approved behind its pull request's head waits forever

LEGION's decision of 2026-12-18 08:34Z on #10082 (R13's stale-pass rerun): a task waiting for its attestation at a
review, its own pull request not merged to main, whose row holds no approval of its pull request's head, enters that
review again: its wait ends, and the reviewer's start is owed or held. Before it, the settle's pass skipped such a task
at the review guard (`passBefore`, the copy at e35f4e35): only a review of the new head can approve it, and no step asked
one, since the review step does not run while the task waits.

On `behindCase` (`Witnesses.PullHead.approvalBehind`: the merge task `m` waits at its gate at its review, approved at
`h1`, its pull request at `h2`) the plant leaves `m` waiting for its attestation and changes nothing.

`refutes` reads `ReentersIn settlePass`'s statement (`PullHeadRules.stale_review_leaves_wait`); `control`: `m` is in
the decided case, the copy's pass ends its wait and emits its reviewer's start, and the plant leaves the state and emits
nothing.
-/

namespace Workflow.Faults.ApprovalBehindWaits

open Workflow Workflow.SettleAttest Workflow.Rows Workflow.PullHeadRules Workflow.Witnesses.PullHead

/-- The baseline pass skips a review whose approval does not decide its current head. -/
def passBefore (st : Stepping) : Stepping := Id.run do
  if !st.s.attests || st.s.lingers then
    return st
  let mut st := finishAttested st
  let settled := st.s
  for t in settled.tasks do
    let (ti, _) := taskIndex st.s.tasks t.id
    let (_, ready) := joinInputs settled.tasks t
    if !implements t && ready &&
        (t.state == TaskPassed || t.state == TaskRunning && t.wait == "" && !t.joinBlocked) &&
        !joinedCurrent settled.tasks t && t.«at» != 0 then
      st := rejoinAttester st ti
      continue
    let (step, ok) := stepAt t t.«at»
    if t.state != TaskRunning || t.wait != WaitAttestation || !ready || !ok then
      continue
    let row := rowAt st.s.rows t.id t.«at» step.role
    if row.completed == 0 && (row.decision.state != DecisionApproved || row.decision.person) then
      continue
    let rejected := row.verdict == VerdictFail || row.decision.state == DecisionChangesRequested
    if !implements t && (rejected || unreported row || !joinedCurrent settled.tasks t) then
      st := rejoinAttester st ti
      continue
    if step.phase == Reviewing && !onMain t &&
        !(row.decision.state == DecisionApproved && row.decision.head == t.pullHead &&
          (!row.decision.person || row.commit != "" || row.record != "")) then
      continue
    let (word, writer) := handoffOf step.phase
    let word := if writer != row.role then "" else word
    let (entry, _) := entryRun st.s.runs t.id t.«at» step.role
    let (ended, worked) := endingOf st.s t step.phase row entry
    st := moveOn st ti { word, version := row.version, role := row.role, session := row.session, head := row.commit,
                         verdict := row.verdict, summary := row.summary, body := row.report } ended worked
  return st

def behindCase : Stepping := { s := approvalBehind, effects := [], «at» := 300 }

/-- The control: `m` is in the decided case; the copy's pass ends its wait and emits a start of its review; the plant
leaves the state as it was, `m` waiting for its attestation, and emits nothing. -/
theorem control :
    ReentersReview behindCase.s (behindCase.s.tasks.getD 1 default) ∧
    ((settlePass behindCase).s.tasks.getD 1 default).wait = "" ∧
    (settlePass behindCase).effects.any (fun f => f.kind == EffectOweTask && f.owe.task == "m") = true ∧
    (passBefore behindCase).s = behindCase.s ∧ (passBefore behindCase).effects = [] ∧
    ((passBefore behindCase).s.tasks.getD 1 default).wait = WaitAttestation := by
  decide +kernel

/-- `stale_review_leaves_wait` refuses the plant: `m` is in the decided case and the plant leaves it waiting for its
attestation. -/
theorem refutes : ¬ ReentersIn passBefore := by
  intro h
  obtain ⟨hu, -, -, -, -, hw⟩ := control
  exact h behindCase approvalBehind_contract (by decide) (by decide) 1 (by decide) hu hw

/-- info: 'Workflow.Faults.ApprovalBehindWaits.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control
/-- info: 'Workflow.Faults.ApprovalBehindWaits.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes

end Workflow.Faults.ApprovalBehindWaits
