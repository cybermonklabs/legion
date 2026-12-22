import Cores.Workflow.Witnesses.Round

/-!
# SettleBindsTaskPull: the settle binds an approval to a pull request the review run never named

The planted fault of the settle's binding before c2101c3a: the loader's `saveTasks` (`movedOnFromReview`, deleted at
c2101c3a) bound the reviewer's approved head on every move on from a review step, whatever pull request the review run
named; the copy's settle names no pull request of its own, so the planted rule binds the task's preferred pull request
(`Task.pullNumber`) on every such move. Since c2101c3a the settle binds the pull request the selected review run names
(`Run.pullRequest`); a run found that names none (0) binds nothing, and only where no run is found does the task's
preferred pull request stand in (Go `core/workflow/attest.go:1095-1107` at c2101c3a; the loader loads
`Run.PullRequest` from the recorded run, `corerun/workflowcore/load.go`'s `runOf`).

Go's own fixture of `TestReviewBindsApprovalOnlyWhenTheGateLetsItMove` (`core/workflow/gate_read_asked_test.go` at
c2101c3a), the gate open: issue `LEG-7` on a plan that attests; task `m` waits for attestation at its review step (1),
which implements, before its merge (2); its pull request merged at `approved-head` and preferred as `#42`, the state's
focused pull request `#41`; the reviewer's row reports `reported-head` and approves `approved-head` by the review App;
the reviewer's run of entry 7 names the pull request `pull`. Task `o` is done.

- `BindsRunsPull`: with the run naming no pull request the settle binds nothing; with the run naming `#43` it binds
  `#43`.
- `fires`: the old settle binds `#42` where the run named none. `refutes`: it breaks `BindsRunsPull`.
- `control`: the copy meets it; `control_here`: with no reviewer's run found, the copy binds the preferred `#42`, entry 0.
-/

namespace Workflow.Faults.SettleBindsTaskPull

open Workflow Workflow.Witnesses.Round
open Workflow.Rows.Fixtures (implementer)

/-- The copy's `settlePass` binding the task's preferred pull request on every move on from a review step. -/
def settlePassOld (st : Stepping) : Stepping := Id.run do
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
    if step.phase == Merging && !t.reruns.isEmpty then
      continue
    let (word, writer) := handoffOf step.phase
    let word := if writer != row.role then "" else word
    let (entry, _) := entryRun st.s.runs t.id t.«at» step.role
    let (ended, worked) := endingOf st.s t step.phase row entry
    let pull := t.pullNumber
    let approvedHead :=
      if step.phase == Reviewing && !rejected && row.decision.state == DecisionApproved && pull > 0 then row.decision.head
      else ""
    st := moveOnWithApproval st ti { word, version := row.version, role := row.role, session := row.session,
                                     head := row.commit, verdict := row.verdict, summary := row.summary,
                                     body := row.report } ended worked approvedHead pull
  return st

/-- The review step of `m`, which implements. -/
def reviewImpl : LineStep := { (default : LineStep) with phase := Reviewing, role := Reviewer, implements := true }

/-- Task `m`: review (1, implementing) then merge (2), waiting for attestation at its review, its pull request merged
at `approved-head` and preferred as `#42`. -/
def waiting : Task :=
  { (default : Task) with
    id := "m", line := [reviewImpl, merger], «at» := 1, state := TaskRunning, wait := WaitAttestation,
    pullState := PullRequestMerged, pullHead := "approved-head", pullNumber := 42 }

/-- Task `o`, done. -/
def doneO : Task := { (default : Task) with id := "o", line := [implementer], «at» := 1, state := TaskDone }

/-- The reviewer's row: reported at `reported-head`, approving `approved-head` by the review App. -/
def approvedRow : Row :=
  { (default : Row) with
    task := "m", place := 1, role := Reviewer, commit := "reported-head", completed := 1,
    decision := { (default : ReviewDecision) with state := DecisionApproved, head := "approved-head" } }

/-- The plan with the reviewer's runs `runs`. -/
def plan (runs : List Run) : Stepping :=
  stepping { (default : State) with
    issue := "LEG-7", generation := 1, attests := true, tasks := [waiting, doneO], runs, rows := [approvedRow],
    pullRequest := { (default : PullRequest) with number := 41 } }

/-- The reviewer's run of entry 7 naming the pull request `pull`. -/
def reviewRun (pullRequest : Int64) : Run :=
  { (default : Run) with task := "m", place := 1, role := Reviewer, entry := 7, given := true, pullRequest }

/-- The approvals the pass binds. -/
def binds (st : Stepping) : List ApprovalBinding :=
  (st.effects.filter (·.kind == EffectBindApproval)).map (·.bind)

/-- c2101c3a: the settle binds the pull request the review run names, and nothing where it names none. -/
def BindsRunsPull (pass : Stepping → Stepping) : Prop :=
  binds (pass (plan [reviewRun 0])) = [] ∧
    binds (pass (plan [reviewRun 43])) = [{ task := "m", head := "approved-head", entry := 7, pullRequest := 43 }]

/-- The fault fires: where the run names no pull request the old settle binds the preferred `#42`. -/
theorem fires :
    binds (settlePassOld (plan [reviewRun 0])) ≠ [] ∧
      binds (settlePassOld (plan [reviewRun 0])) =
        [{ task := "m", head := "approved-head", entry := 7, pullRequest := 42 }] := by
  decide +kernel

/-- CLOSED: `BindsRunsPull` refuses the old settle. -/
theorem refutes : ¬ BindsRunsPull settlePassOld := fun h => fires.1 h.1

/-- The control: the copy meets `BindsRunsPull`. -/
theorem control : BindsRunsPull settlePass := by
  unfold BindsRunsPull
  decide +kernel

/-- The control: with no reviewer's run found the copy binds the task's preferred `#42`, entry 0. -/
theorem control_here :
    binds (settlePass (plan [])) = [{ task := "m", head := "approved-head", entry := 0, pullRequest := 42 }] := by
  decide +kernel

/-- info: 'Workflow.Faults.SettleBindsTaskPull.fires' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms fires
/-- info: 'Workflow.Faults.SettleBindsTaskPull.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes
/-- info: 'Workflow.Faults.SettleBindsTaskPull.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control
/-- info: 'Workflow.Faults.SettleBindsTaskPull.control_here' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control_here

end Workflow.Faults.SettleBindsTaskPull
