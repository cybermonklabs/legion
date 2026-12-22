import Cores.Workflow.Progress
import Cores.Workflow.C5Frames
import Cores.Workflow.Rows.InputsOf

/-!
# The close of a fact leaves a next move for each open task: the reading of the result (INFRA-6532)

`ProgressCloseWhole.closeProgress_step` asks, after the close of a fact (`closeFact`: `Settle`, the engine's acts inside
the close, then `AgentAvailable` at the issue's generation), a next move (`NextMove`) for every open task of an issue
that wants agents, where the result keeps the invariant (`Inv`). This file reads that result: from its invariant, the
absence of the stalls #10082's copy leaves (`Excluded`) and what the close leaves of the attesting tasks
(`AttestSettled`), every open task has a next move (`progressing_of_settled`).

The copy is #10082's workflow core (cybermonklabs/legion #10082, branch infra-3570/daemon-cutover 0d2156a2). Where it
and main both leave a task with no next move, and the fix lands after the cutover as its own pull request (a SHARED row
of `classification-2026-12-18-md`, p-after-cutover of INFRA-3570's plan), the configuration is a predicate here, its
docstring naming the row, the pull request and what the copy does there; two more name a gap of the proof
(`OwnAttestationStale`, `FailedAtHead`: the invariant `SelfCovered`). `closeProgress_step` splits on each, its stall
branch a `sorry` with that comment, and `Excluded` is the conjunction of their negations.

* A task that waits for nothing at a step (`idle_direct`): its history (`IdleCarried`) is an owed start (M1), an open
  run whose report is owed (M3) or taken (M7 at an implementation, M8 at a merge whose own pull request is open), an
  acceptance (M7), a merge into another issue's branch (M7), a merge to main whose close the set holds (M7), or a
  merge whose own pull request closed unmerged (M7, the engine's close notice). A review whose report was taken
  (`ReviewRoundOpen`) and a merge whose report was taken while the record holds no pull request of the task
  (`MergeAtClosedPull`) have no move: SHARED stalls.
* A task that waits for its agent (`held_next`): its held start (M2); each occupant that holds the agent names a task
  that waits for nothing at a step or for a join (`Occupants`), and each earlier held start of the agent is the core's
  (`Contract`'s episodes), so it is its own task's held start, read by induction on the queue's index.
* A task that waits for a join: M5. A task that waits for a verifying: the verifying holds it (`heldByVerifying`), and a
  task verifies, which the close leaves (`VerifyingStands`).
* A task that has not started, or waits for its attestation and does not merge (`byRank_next`), by induction on the
  rank the needs lower (`NeedsAcyclic`): every need done gives its start (`startReady`), else it waits on a need that is
  not done, which has not passed and is lower (`needsWait`); a waiting task's read is due (M4) or it waits (M6) for a task
  that neither attests nor has yet to start, or for a need or input that has not passed, which is lower.
* A task that passed, or waits at the merge's gate (`attest_next`): its read is due (M4), or it waits for another open
  task (M6) that is not attesting, or that is lower in the plan: a need or an implementation input, or any task the
  merge's gate waits for (the one merge, `OneMerge`, is needed by no task); or for an attester that waits for a task
  that does not attest, or for one that waits for its attestation and does not merge (`byRank_next`).
  `AttestSettled` is what the close leaves of each attesting task; `ProgressCloseSettle.lean` reads it from the copy.
-/

namespace Workflow
namespace Progress
namespace Close

open Workflow.C5Frames (eq_of_ids_nodup)

/-! ## The stalls #10082's copy leaves

Each predicate below is a configuration of the close's result where the copy leaves an open task with no next
move. Each but the gap's names a SHARED row: main has the same stall, and its fix lands after the cutover as its own
pull request. -/

/-- **SHARED stall (`classification-2026-12-18` row "Merger report with no pull request", added 2026-12-19: SHARED,
after the cutover).** The task stands idle at its merge, the
merger's report of its run is taken (`ReportTaken`), and the task's own pull request is neither open, nor merged, nor
closed: the record holds no pull request of the task. #10082's `report` takes a merger's completion at the merge and
moves nothing (`Step.lean` has no branch for `Merging`), the settle and `agentAvailable` do not move a task idle at its
merge, and no case of `NextMove` reads that configuration: M8 needs the own pull request open, M7's
`mergedIntoIssueBase` and `closeHeld` need it merged, and M7's `pullRequestClosed` needs it closed. Main leaves the same
(test `TestAMergerReportWithNoPullRequestLeavesTheMergeTaskANextMove`, `origin/infra-6532/classify-merge-closed-pull`
e7e63fbe). After the cutover: `infra-6532/merger-no-pull-refused` 1921529e and `infra-6532/merge-closed-pull`
990193e6 (its Go, `infra-6532/merge-closed-pull-go` 88ffa61d). -/
def MergeAtClosedPull (s : State) (t : Task) : Prop :=
  Idle t ∧ ReportTaken s t ∧ phaseAt t = Merging ∧ t.pullState ≠ PullRequestOpen ∧
    t.pullState ≠ PullRequestMerged ∧ t.pullState ≠ PullRequestClosed

/-- The exclusion of `MergeAtClosedPull`. -/
def NoMergeAtClosedPull (s : State) : Prop := ∀ t ∈ s.tasks, ¬ MergeAtClosedPull s t

/-- **SHARED stall (row "Review round").** The task stands idle at its review and its reviewer's report of its run is
taken (`ReportTaken`): the round is open. #10082's runner drops the round effect
(`corerun/workflowcore/round_effect_test.go`; `core/daemon/workflow.go` passes it to no table), so no notice reaches the
owner and nothing moves the task; `NoticeOwed` has no round case on this copy. Since S3 the same row holds where the
reviewer's step runs again in place at the task's merge (`reviewRerun`; Go keeps one row): the rerun's run is open at
its own place and its report taken. The row has two parts. A round that waits on GitHub's merge state is covered by
wait 5 of the owner's answer (dispatch://INFRA-3570/ask/d5dc55fd). A round that decided nothing is pending t-g1-rr
(`NoticeOwed.reviewRound`, the round obligation's runner effect). After-cutover PR: the round's runner effect
(`infra-6532/s3-round`). Restated for S3 (old form: the first disjunct alone). -/
def ReviewRoundOpen (s : State) (t : Task) : Prop :=
  Idle t ∧ phaseAt t = Reviewing ∧ ReportTaken s t ∨
    ∃ p, MergeRerunAt t p ∧ (stepAt t p).1.phase = Reviewing ∧
      ∃ r ∈ s.openRuns, r.task = t.id ∧ r.place = p ∧ r.generation = s.generation ∧
        (rowAt s.rows t.id p r.role).completed ≠ 0

/-- The exclusion of `ReviewRoundOpen`. -/
def NoReviewRoundOpen (s : State) : Prop := ∀ t ∈ s.tasks, ¬ ReviewRoundOpen s t

/-- An open task that passed or waits for its attestation. -/
def OpenAttesting (s : State) (t : Task) : Prop := t ∈ s.tasks ∧ Finished t = false ∧ Attesting t

/-- The row of the step the task stands at, as the settle of the attestations reads it (`Step.lean`, `rowAt` of the
settle's pass). -/
def rowHere (s : State) (t : Task) : Row := rowAt s.rows t.id t.«at» (stepAt t t.«at»).1.role

/-- The work of the step the task waits at does not stand: its row is not completed and holds no reviewer's own
approval (the settle's pass, `Step.lean`). -/
def WorkUnstood (s : State) (t : Task) : Prop :=
  (rowHere s t).completed = 0 ∧ ((rowHere s t).decision.state ≠ DecisionApproved ∨ (rowHere s t).decision.person = true)

/-- The inputs a task's own attestation reads (`attesterInputs`) are tasks that passed at a recorded head; the task's own
id needs only its head (`attesterCovered`, `Attest.lean`). -/
def InputsHeaded (s : State) (t : Task) : Prop :=
  ∀ id ∈ attesterInputs s t, (taskOf s.tasks id).1.passedHead ≠ "" ∧
    (id ≠ t.id → stepsPassed (taskOf s.tasks id).1 = true)

/-- **SHARED stall (row "Stale-evidence rerun, its two guards, rules 16 and 20", the done-attester rerun).** An open
attesting task's attestation reaches (`AttestReach`) an attester that is finished (done, verifying, or standing as on
main), does not cover its inputs at their passed heads, and whose every input other than itself passed its steps:
`taskAttested` stays false, so the task is never made done. #10082's settle rejoins a passed or waiting attester only,
and no step moves a finished one: the copy has no rerun of the done attesters. Where an input of the attester has not
passed its steps, the task waits for that input (`WaitsFor.throughFinished`), so this names only the rest.
After-cutover PR: stale evidence, its done-attester rerun incl. on main (`infra-6532/reach-rules` 383d1656). -/
def FinishedAttesterUncovered (s : State) : Prop :=
  ∃ t u x, OpenAttesting s t ∧ u ∈ s.tasks ∧ u.id ≠ t.id ∧ u.line.any (fun step => step.attests) = true ∧
    AttestReach s t.id x ∧ x ∈ attesterInputs s u ∧ attesterCovered s u = false ∧ Finished u = true ∧
    (∀ w ∈ s.tasks, w.id ∈ attesterInputs s u → w.id ≠ u.id → stepsPassed w = true)

/-- The check `attesterCovered` makes of `t`'s own evidence for the input `id` at the place `p` (`Attest.lean`): true
where it fails. -/
def coverFails (s : State) (t : Task) (p : Int64) (id : String) : Bool :=
  !(evidenceOf s.evidence id t.id p).2 || (taskOf s.tasks id).1.passedHead == "" ||
    id != t.id && !stepsPassed (taskOf s.tasks id).1 ||
    (evidenceOf s.evidence id t.id p).1.sourceHead != (taskOf s.tasks id).1.passedHead ||
    (evidenceOf s.evidence id t.id p).1.verdict != VerdictPass ||
    (evidenceOf s.evidence id t.id p).1.readHead == ""

/-- `t`'s own evidence for the input `id` at the place `p` is stale: missing, or of another source head than the input's
current passed head. -/
def EvidenceStale (s : State) (t : Task) (p : Int64) (id : String) : Prop :=
  (evidenceOf s.evidence id t.id p).2 = false ∨
    (evidenceOf s.evidence id t.id p).1.sourceHead ≠ (taskOf s.tasks id).1.passedHead

/-- `t`'s own evidence for the input `id` at the place `p` is a verdict other than a pass, at the input's current
passed head. -/
def FailAtHead (s : State) (t : Task) (p : Int64) (id : String) : Prop :=
  (evidenceOf s.evidence id t.id p).2 = true ∧
    (evidenceOf s.evidence id t.id p).1.sourceHead = (taskOf s.tasks id).1.passedHead ∧
    (evidenceOf s.evidence id t.id p).1.verdict ≠ VerdictPass

/-- `R` holds at an attesting place of `t` (a step place of its line, `isStepPlace`) and an input its attestation
there reads (`attestedInputs`): the pairs `attesterCovered` checks. -/
def AtAttestedInput (s : State) (t : Task) (R : Int64 → String → Prop) : Prop :=
  ∃ k < t.line.length, isStepPlace t (Int64.ofNat (k + 1)) = true ∧
    ∃ id ∈ attestedInputs s t (Int64.ofNat (k + 1)), R (Int64.ofNat (k + 1)) id

/-- **SHARED stall (row "Stale-evidence rerun, its two guards, rules 16 and 20").** An open attesting task that
implements nothing and is not on main, each input its attestation reads passed at a recorded head (`InputsHeaded`),
whose own evidence for one of them is stale (`EvidenceStale`) or a verdict other than a pass at the input's current
head (`FailAtHead`). Its coverage needs a current pass, which only its attesting step run again writes. #10082's settle
rejoins such an attester only where its join is stale, its work failed or its row requested changes, never for its own
stale evidence, so the finish and the gate wait for its coverage. After-cutover PR: stale evidence
(`infra-6532/stale-evidence`). -/
def StaleOwnEvidence (s : State) : Prop :=
  ∃ t ∈ s.tasks, OpenAttesting s t ∧ InputsHeaded s t ∧ implements t = false ∧ onMain t = false ∧
    AtAttestedInput s t (fun p id => EvidenceStale s t p id ∨ FailAtHead s t p id)

/-- **GAP: `SelfCovered` (an attestation that went stale in a task that implements).** An open attesting task that
implements, each input its attestation reads passed at a recorded head (`InputsHeaded`), whose own evidence for one of
them is stale (`EvidenceStale`). Its coverage needs a current pass, which only its attesting step run again writes, and
#10082's settle never runs it again: `rejoinAttester` returns at once for a task that implements. The invariant
`SelfCovered` (`ProgressSelfCovered.lean`) excludes it once proved over every engine write, as it is on
`infra-6532/progress` (05e22ad4: `ProgressSelfCoveredStep10.runFacts_selfCovered`, with `KeptAll.frame` in
`ProgressKeptAll.lean`), ported to #10082 after the cutover. -/
def OwnAttestationStale (s : State) : Prop :=
  ∃ t ∈ s.tasks, OpenAttesting s t ∧ InputsHeaded s t ∧ implements t = true ∧ AtAttestedInput s t (EvidenceStale s t)

/-- **GAP: `SelfCovered` (an attester that implements failed the input's current work).** An open attesting task that
implements, each input its attestation reads passed at a recorded head (`InputsHeaded`), whose own evidence for one of
them is a verdict other than a pass at that input's current passed head (`FailAtHead`). As `OwnAttestationStale`:
nothing runs its attesting step again. The invariant `SelfCovered` excludes it once proved over every engine write, as
it is on `infra-6532/progress` (05e22ad4: `ProgressSelfCoveredStep10.runFacts_selfCovered`, with `KeptAll.frame` in
`ProgressKeptAll.lean`), ported to #10082 after the cutover. -/
def FailedAtHead (s : State) : Prop :=
  ∃ t ∈ s.tasks, OpenAttesting s t ∧ InputsHeaded s t ∧ implements t = true ∧ AtAttestedInput s t (FailAtHead s t)

instance (s : State) (t : Task) : Decidable (OpenAttesting s t) := by unfold OpenAttesting; infer_instance
instance (s : State) (t : Task) : Decidable (InputsHeaded s t) := by unfold InputsHeaded; infer_instance
instance (s : State) (t : Task) (p : Int64) (id : String) : Decidable (EvidenceStale s t p id) := by
  unfold EvidenceStale; infer_instance
instance (s : State) (t : Task) (p : Int64) (id : String) : Decidable (FailAtHead s t p id) := by
  unfold FailAtHead; infer_instance
instance (s : State) (t : Task) (R : Int64 → String → Prop) [∀ p id, Decidable (R p id)] :
    Decidable (AtAttestedInput s t R) := by
  unfold AtAttestedInput; infer_instance
instance (s : State) : Decidable (OwnAttestationStale s) := by unfold OwnAttestationStale; infer_instance
instance (s : State) : Decidable (FailedAtHead s) := by unfold FailedAtHead; infer_instance

/-- **SHARED stall class (row "Pull request moved after the pass; review approved behind the head").** An open task
that passed or waits at the merge's gate, not on main, whose read of its own head stands for the inputs it needs now
(`readStands`), while its own pull request stands at another head than the one it joined. The class is wider than
the stall: where the pull request is open, the settle's last pass asks whether only merges of main lead from the
joined head to the pull request's (`forwardWaits`, `read_forward`); on the answer the gate is current where they do
(`carriedTo`, `passedHeadCurrent`), and the task is returned or rejoined where they do not (`passMoved`);
`MergesOfMain`'s witnesses show each. What stays a stall is a pull request that is not open (closed at another
head: `Stalls.pullMoved_stalls`), and an open one whose answer never comes. The whole progress theorem
(`ProgressCloseWhole`) treats the whole class as one `sorry` branch. -/
def PullMovedAfterPass (s : State) : Prop :=
  ∃ t, OpenAttesting s t ∧ onMain t = false ∧
    (t.state = TaskPassed ∨ t.state = TaskRunning ∧ t.wait = WaitAttestation ∧ merges t = true) ∧
    readStands s t = true ∧ t.pullState ≠ "" ∧ t.pullHead ≠ t.joinedHead

/-- **SHARED stall (row "Pull request moved after the pass; review approved behind the head").** An open task waits for
its attestation at a review step, not on main, its join ready, its work standing, not rejoined by the settle (it
implements, or its row neither failed nor requested changes, holds a report the rejoin did not keep alone
(`unreported`) and its join is current), and its row holds no approval, given on a report, at its own pull request's
head or at a head from which only merges of main lead to it (`carriedTo`): the settle skips it (the review's
`continue`), and nothing asks a review of the new head (the review step does not run while the task waits). -/
def ApprovalNotAtHead (s : State) : Prop :=
  ∃ t ∈ s.tasks, Finished t = false ∧ t.state = TaskRunning ∧ t.wait = WaitAttestation ∧
    (joinInputs s.tasks t).2 = true ∧ ¬ WorkUnstood s t ∧
    ¬ (implements t = false ∧ ((rowHere s t).verdict = VerdictFail ∨
      (rowHere s t).decision.state = DecisionChangesRequested ∨ unreported (rowHere s t) = true ∨
      joinedCurrent s.tasks t = false)) ∧
    (stepAt t t.«at»).1.phase = Reviewing ∧ onMain t = false ∧
    ¬ ((rowHere s t).decision.state = DecisionApproved ∧ carriedTo t (rowHere s t).decision.head = true ∧
      ((rowHere s t).decision.person = true → (rowHere s t).commit ≠ "" ∨ (rowHere s t).record ≠ ""))

/-- **SHARED stall (row "Attestation-head scope").** An open passed task that neither implements nor merges, whose
joined head does not hold the head an input was attested at by an attester that does not read it
(`containsAttestationHeads` false): #10082's finish waits for it, and only a task that implements is returned for it
(`readLacksInput`). The scope of the fence (LEGION 2026-12-18 08:34Z) applies it only to a task that implements or
merges, so such a task finishes there. After-cutover PR: attestation-head scope (`infra-6532/attest-head-scope`). -/
def TesterMissingAttestationHead (s : State) : Prop :=
  ∃ t ∈ s.tasks, OpenAttesting s t ∧ t.state = TaskPassed ∧ implements t = false ∧ merges t = false ∧
    containsAttestationHeads s t = false

/-- **SHARED stall (p-after-cutover's item, decided 2026-12-18 19:41Z).** The open attesting task that merges and
implements nothing, whose joined head does not hold the head an input was attested at by an attester that does not
read it (`containsAttestationHeads` false): #10082's finish and gate wait for it, and only a task that implements is
returned for it (`readLacksInput`). After-cutover PR: the merge task whose read lacks an attestation head rejoins. -/
def MergeMissingAttestationHead (s : State) : Prop :=
  ∃ t ∈ s.tasks, OpenAttesting s t ∧ implements t = false ∧ merges t = true ∧ containsAttestationHeads s t = false

instance (s : State) : Decidable (MergeMissingAttestationHead s) := by
  unfold MergeMissingAttestationHead; infer_instance

/-- **SHARED stall (row "Review handler: HANDOFF_HEAD_REQUIRED, the unstood rejoin, completion time max(t, 1)").** An
open task waits for its attestation, its join ready, at a step whose row is not completed and holds no reviewer's own
approval (`WorkUnstood`): the core's settle skips it (the unstood `continue`), and no case of `NextMove` reads it but
through its inputs. The class also holds a task that implements nothing and waits before its first join (no joined
head, no run at its first attesting place), which the settle rejoins in that skip (`GateRules.RejoinsUnjoined`,
`FirstJoinRules.unjoined_in`; LEGION 2026-12-19 11:30:16Z), so `Excluded.workNotStanding` excludes that part with the
rest; the stall is the rest (a task that implements, or one that joined or ran). After-cutover PR: the review handler
as an engine write
(`infra-6532/review-handler`, its unstood rejoin). -/
def WorkNotStanding (s : State) : Prop :=
  ∃ t ∈ s.tasks, Finished t = false ∧ t.state = TaskRunning ∧ t.wait = WaitAttestation ∧
    (joinInputs s.tasks t).2 = true ∧ WorkUnstood s t

/-- Every open attesting task reads its passed inputs and the inputs of its own attestation at a recorded head. Its
negation, **a pass at no head**, is a **SHARED stall (row "Review handler: HANDOFF_HEAD_REQUIRED")**: `passAttested`
records the row's commit, the review's approved head, or the task's pull request head (`Attest.lean`); a step that
passes at no commit with no pull request records "". Then `joinInputs` is never ready, so the task's finish, its join
and its gate wait forever, and a finished input with no head gives no `WaitsFor` edge. After-cutover PR: the review
handler as an engine write (`infra-6532/review-handler`: a hand-off needs a head). -/
def HeadsRecorded (s : State) : Prop :=
  ∀ t, OpenAttesting s t → ∀ u ∈ s.tasks,
    (u.id ∈ t.needs ++ implementationInputs s.tasks t ∧ stepsPassed u = true ∨ u.id ∈ attesterInputs s t ∧
      (stepsPassed u = true ∨ u.id = t.id)) → u.passedHead ≠ ""

/-- **SHARED stall (row "mainGate stall and the close over an unmerged head").** An open task whose own work is on main
waits for its attestation at its merge's gate, its own attestation not covering its inputs, while another task is not
done: #10082's gate (`mergeAttested`, `GateOpen`) waits for every other task to be done even for a task on main, and
the attesters reading it wait for it to pass. After-cutover PR: mainGate's workflow half (`infra-6532/main-gate`). -/
def MainGateWaits (s : State) : Prop :=
  ∃ t ∈ s.tasks, Finished t = false ∧ onMain t = true ∧ t.state = TaskRunning ∧ t.wait = WaitAttestation ∧
    merges t = true ∧ attesterCovered s t = false ∧ ∃ u ∈ s.tasks, u.id ≠ t.id ∧ inputDone u = false

/-- None of the stalls the reading of the close's result needs absent holds of it: the conjunction of their negations.
`ProgressCloseWhole.closeProgress_step` splits on each. -/
structure Excluded (s : State) : Prop where
  mergeAtClosedPull : NoMergeAtClosedPull s
  reviewRoundOpen : NoReviewRoundOpen s
  staleOwnEvidence : ¬ StaleOwnEvidence s
  finishedAttesterUncovered : ¬ FinishedAttesterUncovered s
  pullMovedAfterPass : ¬ PullMovedAfterPass s
  approvalNotAtHead : ¬ ApprovalNotAtHead s
  testerMissingAttestationHead : ¬ TesterMissingAttestationHead s
  mergeMissingAttestationHead : ¬ MergeMissingAttestationHead s
  workNotStanding : ¬ WorkNotStanding s
  headsRecorded : HeadsRecorded s
  mainGateWaits : ¬ MainGateWaits s
  ownAttestationStale : ¬ OwnAttestationStale s
  failedAtHead : ¬ FailedAtHead s

/-! ## What the close leaves of the attesting tasks -/

/-- `u` is lower than `t` for the merge's gate or the plan's needs: one of `t`'s needs or implementation inputs, or,
where `t` merges, any other task. -/
def DownEdge (s : State) (t u : Task) : Prop :=
  u.id ∈ t.needs ++ implementationInputs s.tasks t ∨ (merges t = true ∧ u.id ≠ t.id)

/-- The verifying holds the task: it waits for the verifying (`WaitVerifying`) and a task verifies, its move
(`NextMove.heldByVerifying`). -/
def HeldByVerifying (s : State) (t : Task) : Prop :=
  t.wait = WaitVerifying ∧ ∃ u ∈ s.tasks, u.state = TaskVerifying

/-- Every task that waits for a verifying has one: a task of the state verifies. The close leaves it (`close_verifying`,
`ProgressCloseWhole.lean`): its settle's first pass ends every wait for a verifying where no task verifies
(`releaseVerifying`), a later pass or act records one only while a task verifies, and none moves a task out of
verifying. -/
def VerifyingStands (s : State) : Prop :=
  ∀ t ∈ s.tasks, t.wait = WaitVerifying → ∃ u ∈ s.tasks, u.state = TaskVerifying

/-- What the close leaves of each open task that passed or waits for its attestation: its read is due (M4), the
verifying holds it, or it waits (`WaitsFor`) for a task that neither attests nor has yet to start, or for a need or
implementation input that has not passed, or, where it passed or merges, for a task that does not attest, for one lower
than it (`DownEdge`), or for an attesting task whose own read is due or that waits for a task that does not attest or
that waits for its attestation and does not merge. -/
def AttestSettled (s : State) : Prop :=
  ∀ t ∈ s.tasks, Finished t = false → Attesting t →
    ReadDue s t ∨ HeldByVerifying s t ∨ ∃ u, WaitsFor s t u ∧
      ((¬ Attesting u ∧ ¬ Unstarted u) ∨
        (u.id ∈ t.needs ++ implementationInputs s.tasks t ∧ u.state ≠ TaskPassed) ∨
        ((t.state = TaskPassed ∨ merges t = true) ∧
          (¬ Attesting u ∨ DownEdge s t u ∨ ReadDue s u ∨ ∃ w, WaitsFor s u w ∧
            (¬ Attesting w ∨ (w.state = TaskRunning ∧ w.wait = WaitAttestation ∧ merges w = false)))))

/-! ## Reading the invariant -/

theorem carried_of_inv {s : State} (h : Inv s) {t : Task} (ht : t ∈ s.tasks) : Carried s t :=
  ((h.2.2.1 t ht).2.2 (by simp)).carried fun _ _ => List.not_mem_nil

theorem nodup_of_inv {s : State} (h : Inv s) : (s.tasks.map (·.id)).Nodup := h.1.1.1

theorem waitsFor_open {s : State} {t u : Task} (h : WaitsFor s t u) : Finished u = false := by
  cases h <;> assumption

/-- A wait for an agent that `invalidAgentWait` keeps is of the issue's generation and names a task of the state that
waits for its agent at the wait's place, or, since S3, that stands at its merge waiting for nothing and holds the start
of its first stale step at the wait's place (`rerunWaits`). Restated for S3 (old form: the first disjunct alone). -/
theorem invalidAgentWait_keeps {s : State} {w : AgentWaiter} (h : invalidAgentWait s w = "") :
    w.generation = s.generation ∧ (taskIndex s.tasks w.task).2 = true ∧
      ((s.tasks.getD (taskIndex s.tasks w.task).1 default).wait = WaitAgent ∧
          (s.tasks.getD (taskIndex s.tasks w.task).1 default).«at» = w.place ∨
        (s.tasks.getD (taskIndex s.tasks w.task).1 default).state = TaskRunning ∧
          (s.tasks.getD (taskIndex s.tasks w.task).1 default).wait = "" ∧
          phaseAt (s.tasks.getD (taskIndex s.tasks w.task).1 default) = Merging ∧
          (s.tasks.getD (taskIndex s.tasks w.task).1 default).reruns.head? = some w.place) := by
  unfold invalidAgentWait at h
  simp only [Id.run] at h
  split at h
  · exact absurd h (by decide)
  · next hg =>
    split at h
    · exact absurd h (by decide)
    · next hf =>
      split at h
      · exact absurd h (by decide)
      · next hw =>
        simp only [bne_iff_ne, ne_eq, Decidable.not_not] at hg
        simp only [Bool.not_eq_true', Bool.not_eq_false] at hf
        simp only [Bool.not_eq_true', Bool.not_eq_false, Bool.or_eq_true, Bool.and_eq_true, beq_iff_eq] at hw
        refine ⟨hg, hf, ?_⟩
        rcases hw with hw | hw
        · exact Or.inl hw
        · right
          unfold rerunWaits at hw
          simp only [Bool.and_eq_true, beq_iff_eq] at hw
          exact ⟨hw.1.1.1, hw.1.1.2, hw.1.2, hw.2⟩

/-! ## A task that waits for nothing and has started -/

/-- M1, M3, M7, M8 or M10 of a task that waits for nothing at a step, from what it carries (`IdleCarried`, and at its
merge with stale steps `MergeRerunCarried`), outside the stalls `ReviewRoundOpen` and `MergeAtClosedPull`; the held
start of its first stale step is M10's held case, which the caller gives (`hrh`). The merge cases read the task's own
pull request (the take rule, LEGION 2026-12-18 01:51Z, which #10082 carries). -/
theorem idle_direct {reaches : Notice → Prop} {s : State} (hI : Inv s) (hC : Excluded s)
    (hR : ∀ t n, NoticeOwed s t n → reaches n) {t : Task} (ht : t ∈ s.tasks)
    (hi : Idle t) (hu : ¬ Unstarted t)
    (hrh : ∀ p i, MergeRerunAt t p → MergeRerunHeld s t p i → NextMove reaches s t) : NextMove reaches s t := by
  obtain ⟨-, -, -, -, -, -, hMg, hIC, -, hRC⟩ := carried_of_inv hI ht
  by_cases hrr : phaseAt t = Merging ∧ t.reruns ≠ []
  · obtain ⟨p, hp⟩ : ∃ p, t.reruns.head? = some p := by
      cases h : t.reruns with
      | nil => exact absurd h hrr.2
      | cons p _ => exact ⟨p, rfl⟩
    have hra : MergeRerunAt t p := ⟨hi, hrr.1, hp⟩
    rcases hRC p hra with ho | ⟨r, hr, h1, h2, h3⟩ | ⟨i, hh⟩ | hns
    · exact NextMove.rerunOwed hra ho
    · by_cases hc : (rowAt s.rows t.id p r.role).completed = 0 ∨ (stepAt t p).1.phase ≠ Reviewing
      · exact NextMove.rerunReport hra ⟨r, hr, h1, h2, h3, hc⟩
      · exfalso
        refine hC.reviewRoundOpen t ht (Or.inr ⟨p, hra, ?_, r, hr, h1, h2, h3, fun h => hc (Or.inl h)⟩)
        exact Classical.byContradiction fun h => hc (Or.inr h)
    · exact hrh p i hra hh
    · exact NextMove.rerunSettle hra hns
  have hMg' : phaseAt t = Merging → t.pullState = PullRequestMerged →
      t.pullMergedIntoIssueBase = true ∨ s.closeHeld = true ∨ replacedAtMerge t = true := fun hp hmg => by
    rcases hMg hi hp hmg with h | h | h | h
    · exact Or.inl h
    · exact Or.inr (Or.inl h)
    · exact absurd ⟨hp, h⟩ hrr
    · exact Or.inr (Or.inr h)
  have merged : phaseAt t = Merging → t.pullState = PullRequestMerged → NextMove reaches s t := by
    intro hp hmg
    cases hb : t.pullMergedIntoIssueBase
    · rcases hMg' hp hmg with h | hh | hx
      · rw [hb] at h
        exact absurd h (by decide)
      · have hown : onMainByOwnPullRequest t = true := by simp [onMainByOwnPullRequest, hmg, hb]
        exact NextMove.notice _ (NoticeOwed.closeHeld hi hp hown hh) (hR _ _ (NoticeOwed.closeHeld hi hp hown hh))
      · exact NextMove.replacement hi hp hx
    · exact NextMove.notice _ (NoticeOwed.mergedIntoIssueBase hi hp hmg hb)
        (hR _ _ (NoticeOwed.mergedIntoIssueBase hi hp hmg hb))
  rcases hIC hi with ho | ⟨r, hr, h1, h2, h3⟩ | ha | ⟨hm, hpm, -⟩ | ⟨hm, hpo | hcl | ⟨hown, hh⟩ | hx⟩ | hz
  · exact NextMove.owed hi ho
  · by_cases hc : (rowAt s.rows t.id t.«at» r.role).completed = 0 ∨ ¬ WaitsAfterReport t
    · exact NextMove.report hi ⟨r, hr, h1, h2, h3, hc⟩
    · have hc0 : (rowAt s.rows t.id t.«at» r.role).completed ≠ 0 := fun h => hc (Or.inl h)
      have hw : WaitsAfterReport t := Classical.byContradiction fun h => hc (Or.inr h)
      have hTk : ReportTaken s t := ⟨r, hr, h1, h2, h3, hc0, hw⟩
      rcases hw with hp | hp | hp
      · exact absurd (Or.inl ⟨hi, hp, hTk⟩) (hC.reviewRoundOpen t ht)
      · exact NextMove.notice _ (NoticeOwed.pullRequestElsewhere hi hp hTk)
          (hR _ _ (NoticeOwed.pullRequestElsewhere hi hp hTk))
      · by_cases ho : t.pullState = PullRequestOpen
        · exact NextMove.mergeQueued ⟨hi, hp, ho⟩
        · by_cases hmg : t.pullState = PullRequestMerged
          · exact merged hp hmg
          · by_cases hcl : t.pullState = PullRequestClosed
            · exact NextMove.notice _ (NoticeOwed.pullRequestClosed hi hp hcl)
                (hR _ _ (NoticeOwed.pullRequestClosed hi hp hcl))
            · exact absurd ⟨hi, hTk, hp, ho, hmg, hcl⟩ (hC.mergeAtClosedPull t ht)
  · exact NextMove.notice _ (NoticeOwed.acceptance hi ha) (hR _ _ (NoticeOwed.acceptance hi ha))
  · exact merged hm hpm
  · exact NextMove.mergeQueued ⟨hi, hm, hpo⟩
  · exact NextMove.notice _ (NoticeOwed.pullRequestClosed hi hm hcl) (hR _ _ (NoticeOwed.pullRequestClosed hi hm hcl))
  · exact NextMove.notice _ (NoticeOwed.closeHeld hi hm hown hh) (hR _ _ (NoticeOwed.closeHeld hi hm hown hh))
  · exact NextMove.replacement hi hm hx
  · exact absurd ⟨hi.1, hi.2, hz⟩ hu

/-- A task at a step has started. -/
theorem not_unstarted_of_step {t : Task} (h : (stepAt t t.«at»).2 = true) : ¬ Unstarted t := by
  rintro ⟨-, -, hz⟩
  rw [hz] at h
  unfold stepAt at h
  simp at h

/-! ## A task that waits for its agent -/

/-- M2 and M10's held case, by induction on the index of the held start in the queue: its agent is held
(`HeldBlocked`, which the close's last `AgentAvailable` leaves); an occupant that holds the agent names a task that
waits for nothing at a step, its start of a stale step not held (`Occupants`, the loader's rule), or for a join; and
an earlier held start of the agent, at a lower index, is its own task's held start or the
held start of its task's first stale step (`invalidAgentWait_keeps`). Restated for S3 over `ReadHeld` (old form: a
task's own held start alone). -/
theorem held_next {reaches : Notice → Prop} {s : State} (hI : Inv s) (hC : Excluded s)
    (hR : ∀ t n, NoticeOwed s t n → reaches n) (hB : HeldBlocked s) :
    ∀ i, ∀ t ∈ s.tasks, ReadHeld s t i → NextMove reaches s t := by
  have hN := nodup_of_inv hI
  intro i
  induction i using Nat.strongRecOn with
  | _ i ih =>
    intro t ht hh
    have hocc : ∀ a, OccupantHolds s i a → ∃ u ∈ s.tasks, u.id = a.task := fun a ha => by
      obtain ⟨u, hu, hid, -⟩ := hI.2.2.2.2 a ha.1
      exact ⟨u, hu, hid⟩
    have hoccM : ∀ a, OccupantHolds s i a → ∀ u ∈ s.tasks, u.id = a.task → NextMove reaches s u := by
      intro a ha u hu hua
      obtain ⟨v, hv, hid, hvs⟩ := hI.2.2.2.2 a ha.1
      have : u = v := eq_of_ids_nodup hN hu hv (hua.trans hid.symm)
      subst this
      rcases hvs with ⟨hidle, hstep, hnh⟩ | ⟨hs', hw', -⟩
      · exact idle_direct hI hC hR hu hidle (not_unstarted_of_step hstep) fun p j hra hrh => by
          obtain ⟨hm, hW⟩ := rerunW_of_held hrh
          exact absurd ⟨by rw [hW.2.1]; exact hra, by rw [hW.2.1]; exact hW⟩ (hnh _ hm)
      · exact NextMove.join hs' hw'
    have hear : ∀ j, EarlierHolds s i j → ∀ u ∈ s.tasks, u.id = (s.agentWaiters.getD j default).task →
        NextMove reaches s u := by
      intro j hj u hu hju
      obtain ⟨hji, hg, hch, hinv, hf, hrun, -, -⟩ := hj
      obtain ⟨-, -, hwr⟩ := invalidAgentWait_keeps hinv
      obtain ⟨hb, hm, hid⟩ := C5Frames.taskIndex_found hf
      have : u = s.tasks.getD (taskIndex s.tasks (s.agentWaiters.getD j default).task).1 default :=
        eq_of_ids_nodup hN hu hm (hju.trans hid.symm)
      subst this
      have hjl : j < s.agentWaiters.length := Nat.lt_trans hji hh.fields.1
      have hep : (s.agentWaiters.getD j default).episode ≠ 0 := by
        refine hI.1.2.2.2.2.2.1 _ ?_
        simp only [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hjl, Option.getD_some]
        exact List.getElem_mem hjl
      rcases hwr with ⟨hwait, hat⟩ | ⟨hrun', hw0, hmer, hhead⟩
      · exact ih j hji _ hm (Or.inl ⟨hrun, hwait, hjl, hid.symm, hat.symm, hg, hep, hinv, hch⟩)
      · exact ih j hji _ hm (Or.inr ⟨_, ⟨⟨hrun', hw0⟩, hmer, hhead⟩, hjl, hid.symm, rfl, hg, hep, hinv, hch⟩)
    rcases hh with ⟨hs, hw, hH⟩ | ⟨p, hra, hrh⟩
    · exact NextMove.held i hs hw hH (hB t ht i (Or.inl ⟨hs, hw, hH⟩)) hocc hoccM hear
    · exact NextMove.rerunHeld i hra hrh (hB t ht i (Or.inr ⟨p, hra, hrh⟩)) hocc hoccM hear

/-! ## A task that neither attests nor has yet to start -/

/-- An open task that neither attests nor has yet to start has a next move without reading any other task's move but
through M2 and M10's held case: it waits for nothing at a step, for its agent, for a join, or for a verifying, which
a task of the state verifies (`VerifyingStands`). -/
theorem free_next {reaches : Notice → Prop} {s : State} (hI : Inv s) (hC : Excluded s)
    (hR : ∀ t n, NoticeOwed s t n → reaches n) (hB : HeldBlocked s) (hV : VerifyingStands s) {t : Task}
    (ht : t ∈ s.tasks) (hF : Finished t = false) (hA : ¬ Attesting t) (hU : ¬ Unstarted t) : NextMove reaches s t := by
  obtain ⟨hst, hwt, -, -, -, -, -, -, hheld, -⟩ := carried_of_inv hI ht
  have hrun : t.state = TaskRunning := by
    rcases hst with h | h | h | h
    · exact h
    · exact absurd (Or.inl h) hA
    · have : Finished t = true := by simp [Finished, inputDone, isDone, h]
      rw [hF] at this; exact absurd this (by decide)
    · have : Finished t = true := by simp [Finished, inputDone, isDone, h]
      rw [hF] at this; exact absurd this (by decide)
  rcases hwt with h | ⟨-, h | h | h⟩ | ⟨-, h⟩
  · exact idle_direct hI hC hR ht ⟨hrun, h⟩ hU fun p i hra hh =>
      held_next hI hC hR hB i t ht (Or.inr ⟨p, hra, hh⟩)
  · obtain ⟨i, hi⟩ := hheld hrun h
    exact held_next hI hC hR hB i t ht (Or.inl ⟨hrun, h, hi⟩)
  · exact NextMove.join hrun h
  · exact absurd (Or.inr ⟨hrun, h⟩) hA
  · exact NextMove.heldByVerifying h (hV t ht h)

/-- A task that is not done as a need (`NeedDone`) is open and has not passed: a passed task is done as a need on the
attesting plan `Carried` puts it on. -/
theorem open_of_not_needDone {s : State} (hI : Inv s) {u : Task} (hu : u ∈ s.tasks) (h : ¬ NeedDone s u) :
    Finished u = false ∧ u.state ≠ TaskPassed := by
  obtain ⟨hst, hwt, -, hatt, -, -, -, -, -⟩ := carried_of_inv hI hu
  have hnp : u.state ≠ TaskPassed := fun hp => h (Or.inr (Or.inr ⟨hatt (Or.inl hp), hp⟩))
  refine ⟨?_, hnp⟩
  cases hf : Finished u
  · rfl
  · exfalso
    unfold Finished inputDone isDone standsOnMain stepsPassed at hf
    simp only [Bool.or_eq_true, Bool.and_eq_true, beq_iff_eq] at hf
    rcases hf with (hv | hd) | ⟨(hp | hv) | hd, -⟩
    · exact h (Or.inr (Or.inl hv))
    · exact h (Or.inl hd)
    · exact hnp hp
    · exact h (Or.inr (Or.inl hv))
    · exact h (Or.inl hd)

/-! ## The plan's needs: a rank they lower -/

/-- `x` is lower than the rank `R` and is some task's need. -/
def RankOK (tasks : List Task) (rank : String → Nat) (R : Nat) (x : String) : Prop :=
  rank x < R ∧ ∃ w ∈ tasks, x ∈ w.needs

theorem taskOf_found {tasks : List Task} {id : String} (h : (taskOf tasks id).2 = true) :
    (taskOf tasks id).1 ∈ tasks ∧ (taskOf tasks id).1.id = id := by
  unfold taskOf at h ⊢
  by_cases hk : (taskIndex tasks id).2 = true
  · simp only [hk, ↓reduceIte] at h ⊢
    exact ⟨(C5Frames.taskIndex_found hk).2.1, (C5Frames.taskIndex_found hk).2.2⟩
  · simp [hk] at h

theorem visitInputs_rank (tasks : List Task) (rank : String → Nat) (R : Nat)
    (hrank : ∀ t ∈ tasks, ∀ n ∈ t.needs, rank n < rank t.id) :
    ∀ (fuel : Nat) (id : String) (acc : List String × List String), RankOK tasks rank R id →
      (∀ x ∈ acc.2, RankOK tasks rank R x) → ∀ x ∈ (visitInputs tasks fuel id acc).2, RankOK tasks rank R x
  | 0, _, _, _, h => h
  | fuel + 1, id, (seen, found), hid, h => by
    unfold visitInputs
    by_cases hs : seen.contains id = true
    · simp only [hs, ↓reduceIte]; exact h
    · simp only [hs, Bool.false_eq_true, ↓reduceIte]
      rcases hto : taskOf tasks id with ⟨u, ok⟩
      simp only
      by_cases hok : ok = true
      · have hu := taskOf_found (tasks := tasks) (id := id) (by rw [hto]; exact hok)
        rw [hto] at hu
        simp only [hok, Bool.not_true, Bool.false_eq_true, ↓reduceIte]
        split
        · intro x hx
          rcases List.mem_append.mp hx with hx | hx
          · exact h x hx
          · rw [List.mem_singleton.mp hx]; exact hid
        · have hfold : ∀ (l : List String), (∀ n ∈ l, n ∈ u.needs) → ∀ (a : List String × List String),
              (∀ x ∈ a.2, RankOK tasks rank R x) →
              ∀ x ∈ (l.foldl (fun acc need => visitInputs tasks fuel need acc) a).2, RankOK tasks rank R x := by
            intro l
            induction l with
            | nil => intro _ a ha; exact ha
            | cons n l ih =>
              intro hl a ha
              refine ih (fun m hm => hl m (List.mem_cons_of_mem _ hm)) _
                (visitInputs_rank tasks rank R hrank fuel n a ?_ ha)
              have hn := hl n (List.mem_cons_self ..)
              refine ⟨?_, u, hu.1, hn⟩
              have := hrank u hu.1 n hn
              rw [hu.2] at this
              exact Nat.lt_trans this hid.1
          exact hfold u.needs (fun _ h => h) _ h
      · simp only [Bool.not_eq_true] at hok
        simp only [hok, Bool.not_false, ↓reduceIte]
        exact h

/-- Each implementation input of a task of the state is some task's need, of a rank below the task's. -/
theorem implementationInputs_rank {tasks : List Task} {rank : String → Nat}
    (hrank : ∀ t ∈ tasks, ∀ n ∈ t.needs, rank n < rank t.id) {t : Task} (ht : t ∈ tasks) :
    ∀ x ∈ implementationInputs tasks t, RankOK tasks rank (rank t.id) x := by
  unfold implementationInputs
  simp only [Id.run_bind]
  generalize hacc : (forIn t.needs (([], []) : List String × List String) fun need r =>
    (pure (ForInStep.yield (visitInputs tasks (needsFuel tasks t) need r)) : Id _)) = acc
  have hok : ∀ x ∈ acc.2, RankOK tasks rank (rank t.id) x := by
    rw [← hacc]
    have key : ∀ (l : List String), (∀ n ∈ l, n ∈ t.needs) → ∀ (a : List String × List String),
        (∀ x ∈ a.2, RankOK tasks rank (rank t.id) x) →
        ∀ x ∈ (Id.run (forIn l a fun need r =>
          (pure (ForInStep.yield (visitInputs tasks (needsFuel tasks t) need r)) : Id _))).2,
          RankOK tasks rank (rank t.id) x := by
      intro l
      induction l with
      | nil => intro _ a ha; exact ha
      | cons n l ih =>
        intro hl a ha
        rw [List.forIn_cons]
        refine ih (fun m hm => hl m (List.mem_cons_of_mem _ hm)) _
          (visitInputs_rank tasks rank (rank t.id) hrank _ n a ?_ ha)
        have hn := hl n (List.mem_cons_self ..)
        exact ⟨hrank t ht n hn, t, ht, hn⟩
    exact key t.needs (fun _ h => h) _ (fun x hx => by simp at hx)
  have hloop : ∀ (l : List Task) (init : List String),
      (forIn (m := Id) l init fun u r =>
        if acc.2.contains u.id = true then pure (ForInStep.yield (r ++ [u.id])) else pure (ForInStep.yield r)) =
        init ++ (l.filter (fun u => acc.2.contains u.id)).map (·.id) := by
    intro l
    induction l with
    | nil => intro init; simp; rfl
    | cons u l ih =>
      intro init
      rw [List.forIn_cons]
      by_cases hc : acc.2.contains u.id = true
      · have hc' : u.id ∈ acc.2 := by simpa using hc
        simp only [hc, ↓reduceIte, pure_bind]
        rw [ih]
        simp [hc']
      · have hc' : u.id ∉ acc.2 := by simpa using hc
        simp only [hc, Bool.false_eq_true, ↓reduceIte, pure_bind]
        rw [ih]
        simp [hc']
  simp only [Rows.id_run] at hloop ⊢
  intro x hx
  rw [hloop tasks []] at hx
  change x ∈ [] ++ (tasks.filter (fun u => acc.2.contains u.id)).map (·.id) at hx
  rw [List.nil_append] at hx
  obtain ⟨u, hu, rfl⟩ := List.mem_map.mp hx
  exact hok u.id (by simpa using (List.mem_filter.mp hu).2)

/-! ## A task that passed or waits for its attestation -/

/-- A task lower than `t` (`DownEdge`) is of a rank below `t`'s, or `t` merges; and it does not merge. -/
theorem downEdge_lower {s : State} (hI : Inv s) {rank : String → Nat}
    (hrank : ∀ t ∈ s.tasks, ∀ n ∈ t.needs, rank n < rank t.id) {t u : Task} (ht : t ∈ s.tasks) (hu : u ∈ s.tasks)
    (h : DownEdge s t u) : merges u = false ∧ (rank u.id < rank t.id ∨ merges t = true) := by
  have hM := hI.1.2.2.2.2.1.1
  rcases h with h | ⟨hm, hne⟩
  · rcases List.mem_append.mp h with h | h
    · refine ⟨?_, Or.inl (hrank t ht _ h)⟩
      cases hmu : merges u
      · rfl
      · exact absurd h (hM.2 t ht u hu hmu)
    · obtain ⟨hr, w, hw, hn⟩ := implementationInputs_rank hrank ht _ h
      refine ⟨?_, Or.inl hr⟩
      cases hmu : merges u
      · rfl
      · exact absurd hn (hM.2 w hw u hu hmu)
  · refine ⟨?_, Or.inr hm⟩
    cases hmu : merges u
    · rfl
    · exact absurd (hM.1 t ht u hu hm hmu).symm hne

/-- A task the reading reaches by the rank the needs lower: one that has yet to start (M6 on a need, or M9), or one
that waits for its attestation and does not merge. -/
def ByRank (t : Task) : Prop :=
  Unstarted t ∨ (t.state = TaskRunning ∧ t.wait = WaitAttestation ∧ merges t = false)

/-- M9 and M6 for a task that has yet to start, and M4 and M6 for one that waits for its attestation and does not merge,
by induction on the rank the needs lower: a need not done has not passed (`open_of_not_needDone`) and does not merge,
and a waiting task's need or input that has not passed is lower than it. -/
theorem byRank_next {reaches : Notice → Prop} {s : State} (hI : Inv s) (hC : Excluded s)
    (hA : AttestSettled s) (hR : ∀ t n, NoticeOwed s t n → reaches n) (hB : HeldBlocked s) (hV : VerifyingStands s) :
    ∀ t ∈ s.tasks, Finished t = false → ByRank t → NextMove reaches s t := by
  obtain ⟨rank, hrank⟩ := hI.1.2.2.2.1
  have hNK : ∀ t ∈ s.tasks, ∀ n ∈ t.needs, ∃ u ∈ s.tasks, u.id = n := hI.1.2.2.2.2.2.2.2.2.2
  have hM := hI.1.2.2.2.2.1.1
  suffices key : ∀ n, ∀ t ∈ s.tasks, rank t.id = n → Finished t = false → ByRank t → NextMove reaches s t from
    fun t ht hF hb => key _ t ht rfl hF hb
  intro n
  induction n using Nat.strongRecOn with
  | _ n ih =>
    intro t ht hn hF hb
    have lower : ∀ u ∈ s.tasks, rank u.id < n → Finished u = false → u.state ≠ TaskPassed → merges u = false →
        NextMove reaches s u := by
      intro u hu hr huF hnp hmu
      by_cases hau : Attesting u
      · rcases hau with hp | ⟨hrun, hwt⟩
        · exact absurd hp hnp
        · exact ih _ hr u hu rfl huF (Or.inr ⟨hrun, hwt, hmu⟩)
      · by_cases huu : Unstarted u
        · exact ih _ hr u hu rfl huF (Or.inl huu)
        · exact free_next hI hC hR hB hV hu huF hau huu
    rcases hb with hun | ⟨hrun, hwt, hmt⟩
    · by_cases hall : ∀ m ∈ t.needs, ∃ u ∈ s.tasks, u.id = m ∧ NeedDone s u
      · exact NextMove.startReady hI.2.1.1 hun hall
      · obtain ⟨m, hm, hno⟩ : ∃ m ∈ t.needs, ¬ ∃ u ∈ s.tasks, u.id = m ∧ NeedDone s u :=
          Classical.byContradiction fun h => hall fun m hm =>
            Classical.byContradiction fun hno => h ⟨m, hm, hno⟩
        obtain ⟨u, hu, rfl⟩ := hNK t ht _ hm
        have hnd : ¬ NeedDone s u := fun h => hno ⟨u, hu, rfl, h⟩
        obtain ⟨huF, hnp⟩ := open_of_not_needDone hI hu hnd
        have hmu : merges u = false := by
          cases h : merges u
          · rfl
          · exact absurd hm (hM.2 t ht u hu h)
        exact NextMove.needsWait hun hu hm hnd (lower u hu (hn ▸ hrank t ht _ hm) huF hnp hmu)
    · have ha : Attesting t := Or.inr ⟨hrun, hwt⟩
      rcases hA t ht hF ha with hrd | ⟨hv, -⟩ | ⟨u, hw, hu⟩
      · exact NextMove.read ha hrd
      · rw [hwt] at hv; exact absurd hv (by decide)
      · refine NextMove.waitsOn ha hw ?_
        have hum := hw.mem
        have huF := waitsFor_open hw
        rcases hu with ⟨hau, huu⟩ | ⟨hin, hnp⟩ | ⟨hpm, -⟩
        · exact free_next hI hC hR hB hV hum huF hau huu
        · obtain ⟨hmu, hr⟩ := downEdge_lower hI hrank ht hum (Or.inl hin)
          rcases hr with hr | hr
          · exact lower u hum (hn ▸ hr) huF hnp hmu
          · rw [hmt] at hr; exact absurd hr (by decide)
        · rcases hpm with hp | hp
          · rw [hrun] at hp; exact absurd hp (by decide)
          · rw [hmt] at hp; exact absurd hp (by decide)

/-- M4 and M6 over what the close leaves of the attesting tasks: a waiting task that does not merge by rank
(`byRank_next`); then the passed tasks that do not merge, by induction on the rank the needs lower; then the task that
merges, whose lower tasks do not merge. A task the verifying holds has that move. A task that does not attest is read by
rank (has yet to start) or directly. -/
theorem attest_next {reaches : Notice → Prop} {s : State} (hI : Inv s) (hC : Excluded s)
    (hA : AttestSettled s) (hR : ∀ t n, NoticeOwed s t n → reaches n) (hB : HeldBlocked s) (hV : VerifyingStands s) :
    ∀ t ∈ s.tasks, Finished t = false → Attesting t → NextMove reaches s t := by
  obtain ⟨rank, hrank⟩ := hI.1.2.2.2.1
  have nonAtt : ∀ u ∈ s.tasks, Finished u = false → ¬ Attesting u → NextMove reaches s u := fun u hu huF hau => by
    by_cases huu : Unstarted u
    · exact byRank_next hI hC hA hR hB hV u hu huF (Or.inl huu)
    · exact free_next hI hC hR hB hV hu huF hau huu
  -- one step: from the moves of the lower attesting tasks
  have step : ∀ t ∈ s.tasks, Finished t = false → Attesting t →
      (∀ u ∈ s.tasks, Finished u = false → Attesting u → merges u = false →
        (rank u.id < rank t.id ∨ merges t = true) → NextMove reaches s u) → NextMove reaches s t := by
    intro t ht hF ha ih
    by_cases hwn : t.state = TaskRunning ∧ t.wait = WaitAttestation ∧ merges t = false
    · exact byRank_next hI hC hA hR hB hV t ht hF (Or.inr hwn)
    rcases hA t ht hF ha with hr | ⟨hv, hu⟩ | ⟨u, hwu, hu⟩
    · exact NextMove.read ha hr
    · exact NextMove.heldByVerifying hv hu
    · have hum := hwu.mem
      have huF := waitsFor_open hwu
      refine NextMove.waitsOn ha hwu ?_
      rcases hu with ⟨hau, huu⟩ | ⟨hin, -⟩ | ⟨-, hu⟩
      · exact free_next hI hC hR hB hV hum huF hau huu
      · obtain ⟨hmu, hr⟩ := downEdge_lower hI hrank ht hum (Or.inl hin)
        by_cases hau : Attesting u
        · exact ih u hum huF hau hmu hr
        · exact nonAtt u hum huF hau
      · by_cases hau : Attesting u
        · rcases hu with hu | hd | hr | ⟨w, hw', hnw⟩
          · exact absurd hau hu
          · obtain ⟨h1, h2⟩ := downEdge_lower hI hrank ht hum hd
            exact ih u hum huF hau h1 h2
          · exact NextMove.read hau hr
          · refine NextMove.waitsOn hau hw' ?_
            rcases hnw with hnw | hbr
            · exact nonAtt w hw'.mem (waitsFor_open hw') hnw
            · exact byRank_next hI hC hA hR hB hV w hw'.mem (waitsFor_open hw') (Or.inr hbr)
        · exact nonAtt u hum huF hau
  -- the tasks that do not merge
  have nomerge : ∀ n, ∀ t ∈ s.tasks, rank t.id = n → merges t = false → Finished t = false → Attesting t →
      NextMove reaches s t := by
    intro n
    induction n using Nat.strongRecOn with
    | _ n ih =>
      intro t ht hn hm hF ha
      refine step t ht hF ha fun u hu huF hau hum h => ?_
      rcases h with h | h
      · exact ih _ (hn ▸ h) u hu rfl hum huF hau
      · rw [hm] at h; exact absurd h (by decide)
  intro t ht hF ha
  cases hm : merges t
  · exact nomerge _ t ht rfl hm hF ha
  · exact step t ht hF ha fun u hu huF hau hum _ => nomerge _ u hu rfl hum huF hau

/-! ## The guarantee from the result -/

/-- **The reading of the close's result.** A state that keeps the invariant, holds none of the stalls #10082's copy
leaves (`Excluded`), whose attesting tasks are settled (`AttestSettled`), whose held starts' agents are held
(`HeldBlocked`, what the close's last `AgentAvailable` leaves) and whose waits for a verifying each have a task that
verifies (`VerifyingStands`, what the close leaves), has a next move for each of its open tasks, where each notice it
owes reaches its recipient: an attesting task by `attest_next`, a task that has yet to start by `byRank_next` (M9, or M6
on a need), any other by `free_next`. -/
theorem progressing_of_settled (reaches : Notice → Prop) (s : State) (hI : Inv s) (hC : Excluded s)
    (hA : AttestSettled s) (hR : ∀ t n, NoticeOwed s t n → reaches n) (hB : HeldBlocked s) (hV : VerifyingStands s) :
    Progressing reaches s := by
  intro _ t ⟨ht, hF⟩
  by_cases ha : Attesting t
  · exact attest_next hI hC hA hR hB hV t ht hF ha
  · by_cases hu : Unstarted t
    · exact byRank_next hI hC hA hR hB hV t ht hF (Or.inl hu)
    · exact free_next hI hC hR hB hV ht hF ha hu

/-! ## Crossed reruns: no occupant names a task whose stale step's start is held

The loader lists no running step of a task at its merge whose stale step waits for its agent (`Occupants`, the loader's
rule; `corerun/workflowcore/load.go:116-118` at CoreDeletions-2's fa84a527), and the core forgets a task's running agent
before its stale step starts again or after one passed (`oweRerun`, `rerunPassed`). So no occupant names a task whose
rerun is held (`occupant_not_rerunHeld`), and M10's held case finds a next move at the occupant (`held_next`).

Under the rule before (`OccupantsOld`: an occupant names any task idle at a step), two tasks cross (`CrossedRerunCx.cx`,
S3OnMain's finding of 2026-12-20 10:58Z): `u` and `v` stand at their merges; `u` still holds agent `A` from its rerun at
2, which passed, and its rerun at 3 waits for agent `B`; `v` holds `B` the same way and its rerun at 3 waits for `A`. The
state meets the old rule, and an `AgentAvailable` starts neither (`cx_crossed`). The control, `cx` with the occupants the
forgets drop (`control`), meets `Occupants`, and the same `AgentAvailable` starts both (`control_released`). -/

/-- **No occupant names a task whose stale step's start is held** (`Occupants`, the loader's rule). -/
theorem occupant_not_rerunHeld {s : State} (hO : Occupants s) (hN : (s.tasks.map (·.id)).Nodup) :
    ∀ a ∈ s.runningAgents, ∀ u ∈ s.tasks, u.id = a.task → ∀ p i, MergeRerunAt u p → ¬ MergeRerunHeld s u p i := by
  intro a ha u hu hua p i hra hrh
  obtain ⟨v, hv, hid, hvs⟩ := hO.2 a ha
  have : u = v := eq_of_ids_nodup hN hu hv (hua.trans hid.symm)
  subst this
  rcases hvs with ⟨-, -, hnh⟩ | ⟨-, hw', -⟩
  · obtain ⟨hm, hW⟩ := rerunW_of_held hrh
    exact hnh _ hm ⟨by rw [hW.2.1]; exact hra, by rw [hW.2.1]; exact hW⟩
  · exact absurd (hra.1.2.symm.trans hw') (by decide)

namespace CrossedRerunCx

/-- The occupants' rule before the loader's: an occupant names a task idle at a step, or waiting for a join. -/
def OccupantsOld (s : State) : Prop :=
  s.runningAgents.Pairwise (fun a b => a.task < b.task) ∧
  ∀ a ∈ s.runningAgents, ∃ t ∈ s.tasks, t.id = a.task ∧
    (Idle t ∧ (stepAt t t.«at»).2 = true ∨ t.state = TaskRunning ∧ t.wait = WaitJoin)

instance (s : State) : Decidable (OccupantsOld s) := by unfold OccupantsOld; infer_instance
instance (s : State) : Decidable (Occupants s) := by unfold Occupants; infer_instance

def implement : LineStep :=
  { (default : LineStep) with phase := Implementing, role := Implementer, claim := "ci", implements := true }
def testA : LineStep := { (default : LineStep) with phase := Testing, role := Tester, claim := "ca", agent := "A" }
def reviewB : LineStep := { (default : LineStep) with phase := Reviewing, role := Reviewer, claim := "cb", agent := "B" }
def merge : LineStep := { (default : LineStep) with phase := Merging, role := Merger, claim := "cm" }

/-- `u` tests under `A` (2) and is reviewed under `B` (3); `v` the other way round. Each stands at its merge (4) with
its stale step at 3 to run again. -/
def u : Task :=
  { (default : Task) with
    id := "u", line := [implement, testA, reviewB, merge], «at» := 4, state := TaskRunning, reruns := [3] }
def v : Task :=
  { (default : Task) with
    id := "v", line := [implement, reviewB, testA, merge], «at» := 4, state := TaskRunning, reruns := [3] }

/-- The held start of `x`'s stale step at 3 on `step`, episode `ep`. -/
def waitOf (x : Task) (step : LineStep) (ep : Int64) : AgentWaiter :=
  { (default : AgentWaiter) with
    generation := 3, task := x.id, place := 3, role := step.role, claim := step.claim, agent := step.agent,
    claimAgent := step.claim, episode := ep, childrenHeld := false,
    start := { (default : Owe) with task := x.id, place := 3, role := step.role, claim := step.claim,
                                    phase := step.phase } }

/-- `u`'s occupant of `A` and `v`'s of `B`, kept from their reruns at 2 after those passed (the rule before the
forgets). -/
def occU : AgentOccupant := { task := "u", place := 2, agent := "A", claimAgent := "ca", childrenHeld := false }
def occV : AgentOccupant := { task := "v", place := 2, agent := "B", claimAgent := "cb", childrenHeld := false }

def cx : State :=
  { (default : State) with
    issue := "LEG-1", generation := 3, tasks := [u, v], runningAgentsKnown := true,
    agentWaiters := [waitOf u reviewB 1, waitOf v testA 2], runningAgents := [occU, occV] }

/-- `cx` with the occupants the forgets drop. -/
def control : State := { cx with runningAgents := [] }

/-- **The old rule admits the crossed reruns**: `cx` meets `OccupantsOld` but not `Occupants`; `u`'s and `v`'s stale
steps' starts are held, each blocked by the other's occupant; an `AgentAvailable` starts neither (both held starts
stay, no effect), and `u`'s occupant names a task whose rerun is held, which `occupant_not_rerunHeld` refuses. -/
theorem cx_crossed :
    OccupantsOld cx ∧ ¬ Occupants cx ∧ MergeRerunAt u 3 ∧ MergeRerunHeld cx u 3 0 ∧ MergeRerunAt v 3 ∧
      MergeRerunHeld cx v 3 1 ∧ (step cx (NewAgentAvailable 300 3)).1.agentWaiters.length = 2 ∧
      (step cx (NewAgentAvailable 300 3)).2.isEmpty = true := by
  decide +kernel

/-- The old rule does not give what `held_next` reads: an occupant of a task whose rerun is held. -/
theorem old_refuted :
    ¬ ∀ s, OccupantsOld s → (s.tasks.map (·.id)).Nodup →
      ∀ a ∈ s.runningAgents, ∀ t ∈ s.tasks, t.id = a.task → ∀ p i, MergeRerunAt t p → ¬ MergeRerunHeld s t p i :=
  fun h => by
    obtain ⟨h1, -, h3, h4, -⟩ := cx_crossed
    exact h cx h1 (by decide) occU (by decide) u (by decide) rfl 3 0 h3 h4

/-- **The control**: with the occupants the forgets drop, the state meets `Occupants`, and the same `AgentAvailable`
starts both stale steps (no held start stays, an occupant of each task). -/
theorem control_released :
    Occupants control ∧ (step control (NewAgentAvailable 300 3)).1.agentWaiters.isEmpty = true ∧
      ((step control (NewAgentAvailable 300 3)).1.runningAgents.map (·.task)) = ["u", "v"] := by
  decide +kernel

end CrossedRerunCx

/-- info: 'Workflow.Progress.Close.progressing_of_settled' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms progressing_of_settled
/-- info: 'Workflow.Progress.Close.held_next' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms held_next
/-- info: 'Workflow.Progress.Close.byRank_next' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms byRank_next
/-- info: 'Workflow.Progress.Close.attest_next' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms attest_next
/-- info: 'Workflow.Progress.Close.occupant_not_rerunHeld' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms occupant_not_rerunHeld
/-- info: 'Workflow.Progress.Close.CrossedRerunCx.cx_crossed' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms CrossedRerunCx.cx_crossed
/-- info: 'Workflow.Progress.Close.CrossedRerunCx.old_refuted' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms CrossedRerunCx.old_refuted
/--
info: 'Workflow.Progress.Close.CrossedRerunCx.control_released' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms CrossedRerunCx.control_released

end Close
end Progress
end Workflow
