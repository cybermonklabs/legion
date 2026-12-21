import Cores.Workflow.HeldCompletion
import Cores.Workflow.Faults.RefusingAttestation

/-!
# MergedHeld: a completion held forever at another head than its merged pull request's

The copy at `origin/infra-6532/held-completion` 1bf2e43c read LEGION's ruling of 2026-12-18 09:36Z literally: only a
pull request closed without merging refused a completion, so a completion on a pull request merged into another
issue's branch was taken and held, at whatever head. A merged pull request can change no more, so that hold never
ended. LEGION ruled at 15:40Z that a completion is held only while its pull request can still change: on a pull
request merged, into any branch, at another head than its commit, it is refused with words naming the merged head,
and the issue stays in implementing.

- `literalAttestationOf` is 1bf2e43c's rule 14c, verbatim but for the name of its site (i) clause. It refuses nothing
  at `otherHead`, where #42 merged into another issue's branch at `h7` and the completion is at `h2`, so it breaks
  `HeldCompletion.SettledRefusalRule` (`refutes_attestation`).
- `literalStep` is `Workflow.step` except at `otherHead` and the implementer's completion at `h2`, where it answers as
  1bf2e43c's `step` did: the completion taken and held. 1bf2e43c's `report` reads the pull request only in rule 14c and
  in the implementing case's move, neither of which fires there, so its answer is the copy's answer with no pull request
  known, the pull request then put back (`literalOut`). It breaks `HeldCompletion.SettledRefusedRule`
  (`refutes_settled`), whose answer is the state as it was but for the allocator, and clause 12 of
  `valid_report_advances` (`refutes_report`), whose answer is one refusal.

`controls` shows each instrument fires for the reason the plant is wrong and stays quiet where it should: the copy
refuses the completion at `otherHead` with words naming `h7` while the plant refuses nothing and leaves `a` where it
was; at the merged head `h2` the copy moves `a` on; and 1bf2e43c's rule 14c gives the copy's code on a closed and on an
open pull request.
-/

namespace Workflow.Faults.MergedHeld

open Workflow Workflow.Witness HeldCompletion HeldCompletion.Cases

/-- 1bf2e43c's site (i): an implementation whose pull request is closed. -/
def literalImplementsOnClosedPullRequest (s : State) (t : Task) : Bool :=
  standing t == Implementing && s.pullRequest.state == PullRequestClosed

/-- 1bf2e43c's `attestationOf`. -/
def literalAttestationOf (s : State) (t : Task) (row : Row) (entry : Run) (r : Report) (current late : Bool) :
    List Attestation × String × String := Id.run do
  if current && Faults.RefusingAttestation.refusingOwnOnMainFailure t row r then
    return ([], "FAILED_INPUTS_ON_MAIN", Faults.RefusingAttestation.refusingOwnOnMainWords t.id)
  if current && literalImplementsOnClosedPullRequest s t then
    return ([], "HANDOFF_NO_PULL_REQUEST", closedPullRequestWords t.id s.pullRequest)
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

/-- Task `a` at its implementing step, its own pull request #42 merged into another issue's branch at `h7`. -/
def otherHead : State := mergedPull "h7" true

/-- 1bf2e43c's answer to the implementer's completion at `h2` at `otherHead`: taken and held. -/
def literalOut : State × List Effect :=
  let o := step { otherHead with pullRequest := default } (NewReport 200 implementer)
  ({ o.1 with pullRequest := otherHead.pullRequest }, o.2)

def literalStep (s : State) (e : Event) : State × List Effect :=
  if s = otherHead ∧ e = NewReport 200 implementer then literalOut else step s e

theorem literal_at : literalStep otherHead (NewReport 200 implementer) = literalOut := by
  simp only [literalStep, and_self, ↓reduceIte]

/-- The facts the refutations read: the completion passes rules 1 to 14a at implementing, its pull request is settled
against it, so rule 14c refuses it; the literal answer is no refusal, leaves more than the allocator changed, and is
not one effect; the literal rule 14c refuses nothing there. -/
theorem facts :
    Judged otherHead implementer ∧ Current otherHead implementer ∧ otherHead.lingers = false ∧
      ¬ ReturnRefused otherHead implementer ∧ ¬ ForwardFenced otherHead implementer ∧
      Case.stands otherHead implementer = Implementing ∧ AttestRules.Settled otherHead.pullRequest implementer ∧
      AttestRefused otherHead implementer ∧
      literalOut.1 ≠ { otherHead with lastEffect := otherHead.lastEffect + 1 } ∧ literalOut.2.length ≠ 1 ∧
      (literalAttestationOf otherHead (Case.task otherHead implementer) (Case.row otherHead implementer)
        (Case.entry otherHead implementer) implementer true false).2.1 = "" := by
  decide +kernel

/-- The literal rule 14c refuses nothing on a pull request merged at another head. -/
theorem refutes_attestation : ¬ SettledRefusalRule literalAttestationOf := by
  intro h
  obtain ⟨-, -, -, -, -, hI, hS, -, -, -, hcode⟩ := facts
  have := (h otherHead (Case.task otherHead implementer) (Case.row otherHead implementer)
    (Case.entry otherHead implementer) implementer true false).mpr ⟨rfl, hI, hS⟩
  rw [hcode] at this
  exact absurd this (by decide)

/-- The literal step holds what the settled rule refuses. -/
theorem refutes_settled : ¬ SettledRefusedRule literalStep := by
  intro h
  obtain ⟨hJ, hC, hl, hR, hF, hI, hS, -, hne, -, -⟩ := facts
  have hRef := h otherHead 200 implementer hJ hC hl hR hF hI hS
  rw [literal_at] at hRef
  exact hne hRef.1

/-- Clause 12 of `valid_report_advances` refuses the literal step too: its answer must be one refusal. -/
theorem refutes_report : ¬ ValidReportAdvances literalStep := by
  intro h
  obtain ⟨-, -, -, -, -, -, -, hA, -, hlen, -⟩ := facts
  obtain ⟨-, -, -, -, -, -, -, -, -, -, -, h12, -⟩ := h.at otherHead 200 implementer
  obtain ⟨-, f, hf, -⟩ := h12 hA
  rw [literal_at] at hf
  exact hlen (by rw [hf]; rfl)

/-- The controls: at `otherHead` the copy refuses with words naming `h7` and the plant refuses nothing, leaving `a` at
its implementing step; at the merged head `h2` the copy moves `a` on; the literal rule 14c gives the copy's code on a
closed pull request and the copy's whole answer on an open one. -/
theorem controls :
    ((step otherHead (NewReport 200 implementer)).2.map fun f => (f.kind, f.refuse.code, f.refuse.words)) =
      [(EffectRefuse, "HANDOFF_NO_PULL_REQUEST", mergedIntoIssueWords)] ∧
    ((literalStep otherHead (NewReport 200 implementer)).2.all fun f => f.kind != EffectRefuse) = true ∧
    (literalStep otherHead (NewReport 200 implementer)).1.tasks.map (·.«at») = [2] ∧
    (step (mergedPull "h2" true) (NewReport 200 implementer)).1.tasks.map (·.«at») = [3] ∧
    (literalAttestationOf closedPull (Case.task closedPull implementer) (Case.row closedPull implementer)
        (Case.entry closedPull implementer) implementer true false).2.1 =
      (attestationOf closedPull (Case.task closedPull implementer) (Case.row closedPull implementer)
        (Case.entry closedPull implementer) implementer true false).2.1 ∧
    literalAttestationOf (at_ 2) (Case.task (at_ 2) implementer) (Case.row (at_ 2) implementer)
        (Case.entry (at_ 2) implementer) implementer true false =
      attestationOf (at_ 2) (Case.task (at_ 2) implementer) (Case.row (at_ 2) implementer)
        (Case.entry (at_ 2) implementer) implementer true false := by
  decide +kernel

/-- info: 'Workflow.Faults.MergedHeld.facts' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms facts
/-- info: 'Workflow.Faults.MergedHeld.controls' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms controls
/-- info: 'Workflow.Faults.MergedHeld.refutes_attestation' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes_attestation
/-- info: 'Workflow.Faults.MergedHeld.refutes_settled' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes_settled
/-- info: 'Workflow.Faults.MergedHeld.refutes_report' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes_report

end Workflow.Faults.MergedHeld
