import Cores.Workflow.HeldCompletion
import Cores.Workflow.Faults.RefusingAttestation

/-!
# NoPullRefused: today's refusal of a completion with no pull request known yet

The copy at `origin/infra-6532/row7-row8-fix` c777f042 refused an implementer's completion with
HANDOFF_NO_PULL_REQUEST wherever its task's pull request let no implementation move: missing, closed, or merged into
another issue's branch (progress site (i), LEGION's decision of 2026-12-17 23:07Z). LEGION ruled at 2026-12-18
09:36Z that a completion with no pull request known yet is held as on main, and only one on a pull request closed
without merging is refused. The Go of #10082 took the refusal in patch (a), and six of main's tests went red.

- `todayAttestationOf` is that copy's rule 14c, verbatim but for the names of its site (i) clause and its words. It
  refuses HANDOFF_NO_PULL_REQUEST at `noPullCase`, where the state holds no pull request, so it breaks
  `HeldCompletion.SettledRefusalRule` (`refutes_attestation`).
- `todayStep` is `Workflow.step` except at `noPullCase` and the implementer's completion at `h2`, where it answers as
  c777f042's `step` did: that one refusal, with nothing recorded. The completion is valid and still there, so it
  breaks `HeldCompletion.HeldRule` (`refutes_held`) and clause 16 of `valid_report_advances` (`refutes_report`): both
  want the implementer's row recorded.

`controls` shows each instrument fires for the reason the plant is wrong and stays quiet where it should: the copy
takes the same completion with no refusal and records the row, the plant refuses it, and at a closed pull request the
copy refuses as today did; today's rule 14c agrees with the copy's on a closed and on an open pull request.
-/

namespace Workflow.Faults.NoPullRefused

open Workflow Workflow.Witness HeldCompletion

/-- c777f042's site (i): an implementation that no pull request lets move. -/
def todayImplementsWithNoPullRequest (s : State) (t : Task) : Bool :=
  standing t == Implementing && !letsImplementationMove s.pullRequest

/-- c777f042's words of that refusal. -/
def todayWords (task : String) (pr : PullRequest) : String :=
  if pr.state == "" then
    s!"no pull request of task {task}'s branch is recorded, so this completion cannot move the task; nothing was recorded. Open the pull request and complete again."
  else
    s!"pull request {pr.repo}#{pr.number} of task {task} is {pr.state}{if pr.mergedIntoIssueBase then " into another issue's branch" else ""}, so this completion cannot move the task; nothing was recorded. " ++
      "Open a pull request of the task's branch to its base and complete again."

/-- c777f042's `attestationOf`. -/
def todayAttestationOf (s : State) (t : Task) (row : Row) (entry : Run) (r : Report) (current late : Bool) :
    List Attestation × String × String := Id.run do
  if current && Faults.RefusingAttestation.refusingOwnOnMainFailure t row r then
    return ([], "FAILED_INPUTS_ON_MAIN", Faults.RefusingAttestation.refusingOwnOnMainWords t.id)
  if current && todayImplementsWithNoPullRequest s t then
    return ([], "HANDOFF_NO_PULL_REQUEST", todayWords t.id s.pullRequest)
  if !current || !s.attests || !isStepPlace t t.«at» then
    if r.failedTasks.length > 0 then
      return ([], "FAILED_TASKS_UNEXPECTED", failedTasksUnexpectedWords)
    return ([], "", "")
  let inputs := attestedInputs s t t.«at»
  let fails := r.verdict == VerdictFail ||
    r.role == Reviewer && (r.failedTasks.length > 0 || row.decision.state == DecisionChangesRequested)
  let (failed, code, words) := attestationReport t.id inputs r.failedTasks fails
  if code != "" then
    return ([], code, words)
  else if r.role == Reviewer && failed.length > 0 && row.decision.state == DecisionApproved then
    return ([], "FAILED_TASKS_NEED_REJECTION", failedNeedRejectionWords)
  else if onMainFailure s failed then
    return ([], "FAILED_INPUTS_ON_MAIN", Faults.RefusingAttestation.refusingOnMainWords t.id failed)
  else if inputs.length == 0 && !(stepAt t t.«at»).1.implements || late then
    return ([], "", "")
  else if t.wait != "" then
    return ([], "ATTESTATION_WAITING", attestationWaitingWords)
  let (expected, ready) := completionInputs s t t.«at»
  if !ready then
    return ([], "ATTESTATION_INPUT_RUNNING", inputRunningWords)
  let read := r.read
  let proved := read.head != ""
  if proved && (read.task != t.id || read.position != t.«at» || read.entry != entry.entry || read.entry != r.entry ||
      read.attempt != t.joinAttempt || read.head != r.commit || read.inputs != expected) then
    return ([], "ATTESTATION_STALE_READ", staleReadWords)
  for «in» in expected do
    if r.commit == "" || !(r.commit == «in».head || t.joinedHead == r.commit && headOf t.joinedInputs «in».key == «in».head ||
        proved) then
      return ([], "ATTESTATION_OLD_HEAD", oldHeadWords r.commit «in».key «in».head)
  return (attestationsKept s t row entry r, "", "")

/-- Task `a` at its implementing step, the state holding no pull request of it. -/
def noPullCase : State := { at_ 2 with pullRequest := default }

/-- c777f042's answer to the implementer's completion at `noPullCase`: its rule 14c's refusal, before anything is
recorded. -/
def todayOut : State × List Effect :=
  refuse { s := noPullCase, effects := [], «at» := 200 } 409 "HANDOFF_NO_PULL_REQUEST" (todayWords "a" noPullCase.pullRequest)

def todayStep (s : State) (e : Event) : State × List Effect :=
  if s = noPullCase ∧ e = NewReport 200 implementer then todayOut else step s e

theorem today_at : todayStep noPullCase (NewReport 200 implementer) = todayOut := by
  simp only [todayStep, and_self, ↓reduceIte]

/-- The facts the refutations read: the completion is valid and still on a plan that does not attest, no pull request
applies it and its pull request is neither open nor settled against it; today's answer leaves the rows as they were,
which are not the rows the completion's taking writes; today's rule 14c refuses it HANDOFF_NO_PULL_REQUEST, and today's
answer is the refusal that code and words make. -/
theorem facts :
    Valid noPullCase implementer ∧ Case.stands noPullCase implementer = Implementing ∧
      appliesImplementation noPullCase.pullRequest = false ∧ noPullCase.pullRequest.state ≠ PullRequestOpen ∧
      noPullCase.attests = false ∧ Still noPullCase 200 implementer ∧
      todayOut.1.rows ≠ takenRows noPullCase 200 implementer ∧
      ¬ AttestRules.Settled noPullCase.pullRequest implementer ∧
      todayAttestationOf noPullCase (Case.task noPullCase implementer) (Case.row noPullCase implementer)
          (Case.entry noPullCase implementer) implementer (Case.current noPullCase implementer)
          (Case.late noPullCase implementer) =
        ([], "HANDOFF_NO_PULL_REQUEST", todayWords "a" noPullCase.pullRequest) ∧
      Case.current noPullCase implementer = true := by
  decide +kernel

/-- Today's rule 14c refuses a completion whose pull request is not settled against it. -/
theorem refutes_attestation : ¬ SettledRefusalRule todayAttestationOf := by
  intro h
  obtain ⟨-, -, -, -, -, -, -, hnc, hcode, -⟩ := facts
  have := (h noPullCase (Case.task noPullCase implementer) (Case.row noPullCase implementer)
    (Case.entry noPullCase implementer) implementer (Case.current noPullCase implementer)
    (Case.late noPullCase implementer)).mp (by rw [hcode])
  exact hnc this.2.2

/-- Today's step refuses the completion the hold takes. -/
theorem refutes_held : ¬ HeldRule todayStep := by
  intro h
  obtain ⟨hv, hI, hm, ho, ha, -, hrows, -⟩ := facts
  have hP := (h noPullCase 200 implementer hv hI hm ho).1 ha
  rw [today_at] at hP
  exact hrows hP.2.2.2.1

/-- Clause 16 of `valid_report_advances` refuses today's step too. -/
theorem refutes_report : ¬ ValidReportAdvances todayStep := by
  intro h
  obtain ⟨hv, -, -, -, ha, hS, hrows, -⟩ := facts
  obtain ⟨-, -, -, -, -, -, -, -, -, -, -, -, -, -, -, h16, -⟩ := h.at noPullCase 200 implementer
  have hP := (h16 hv hS).1 ha
  rw [today_at] at hP
  exact hrows hP.2.2.2.1

/-- Task `a` at its implementing step, its own pull request closed without merging. -/
def closedCase : State := { at_ 2 with pullRequest := { (at_ 2).pullRequest with state := PullRequestClosed } }

/-- The controls: at `noPullCase` the copy takes the completion with no refusal, records the implementer's row and
leaves `a` at its implementing step, while the plant answers with today's one refusal; at a closed pull request the copy
refuses HANDOFF_NO_PULL_REQUEST as today did; and today's rule 14c gives the copy's code on a closed pull request and
the copy's whole answer on an open one. -/
theorem controls :
    ((step noPullCase (NewReport 200 implementer)).2.all fun f => f.kind != EffectRefuse) = true ∧
      (step noPullCase (NewReport 200 implementer)).1.rows = takenRows noPullCase 200 implementer ∧
      (step noPullCase (NewReport 200 implementer)).1.tasks.map (·.«at») = [2] ∧
      ((todayStep noPullCase (NewReport 200 implementer)).2.map fun f => (f.kind, f.refuse.code)) =
        [(EffectRefuse, "HANDOFF_NO_PULL_REQUEST")] ∧
      ((step closedCase (NewReport 200 implementer)).2.map fun f => (f.kind, f.refuse.code)) =
        [(EffectRefuse, "HANDOFF_NO_PULL_REQUEST")] ∧
      (todayAttestationOf closedCase (Case.task closedCase implementer) (Case.row closedCase implementer)
          (Case.entry closedCase implementer) implementer true false).2.1 =
        (attestationOf closedCase (Case.task closedCase implementer) (Case.row closedCase implementer)
          (Case.entry closedCase implementer) implementer true false).2.1 ∧
      todayAttestationOf (at_ 2) (Case.task (at_ 2) implementer) (Case.row (at_ 2) implementer)
          (Case.entry (at_ 2) implementer) implementer true false =
        attestationOf (at_ 2) (Case.task (at_ 2) implementer) (Case.row (at_ 2) implementer)
          (Case.entry (at_ 2) implementer) implementer true false := by
  decide +kernel

/-- info: 'Workflow.Faults.NoPullRefused.facts' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms facts
/-- info: 'Workflow.Faults.NoPullRefused.controls' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms controls
/-- info: 'Workflow.Faults.NoPullRefused.refutes_attestation' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes_attestation
/-- info: 'Workflow.Faults.NoPullRefused.refutes_held' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes_held
/-- info: 'Workflow.Faults.NoPullRefused.refutes_report' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes_report

end Workflow.Faults.NoPullRefused
