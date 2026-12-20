import Cores.Workflow.Progress
import Cores.Workflow.C5Frames
import Cores.Workflow.Rows.InputsOf
import Cores.Workflow.ProgressReportOpen

/-!
# The close of a fact leaves a next move for each open task: the reading of the result (INFRA-6532)

`CloseProgress` (`ProgressWhole.lean`) asks, after the close of a fact (`closeFact`: `Settle`, the engine's acts inside
the close, then `AgentAvailable` at the issue's generation), a next move (`NextMove`) for every open task of an issue
that wants agents, where the result keeps the invariant (`Inv`). This file reads that result: from its invariant and
what the close leaves of the attesting tasks (`AttestSettled`), every open task has a next move
(`progressing_of_settled`).

* A task that waits for nothing at a step (`idle_direct`): its history (`IdleCarried`) is an owed start (M1), an open
  run whose report is owed (M3) or taken (M7 at a review or an implementation, M8 at a merge whose pull request is
  open), an acceptance (M7), a merge into another issue's branch (M7), a merge to main whose close the set holds (M7),
  or a merge whose pull request closed unmerged (M7, the engine's close notice). A merge whose report was taken while
  the issue holds no pull request has no move: the finding `MergeAtClosedPull`, excluded by `NoMergeAtClosedPull`.
* A task that waits for its agent (`held_next`): its held start (M2); each occupant that holds the agent names a task
  that waits for nothing at a step or for a join (`Occupants`), and each earlier held start of the agent is the core's
  (`Contract`'s episodes), so it is its own task's held start, read by induction on the queue's index.
* A task that waits for a join: M5.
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

/-! ## The exclusions this part names -/

/-- **Finding (the merge at rest on a pull request the record does not hold).** The task stands idle at its merge, the
merger's report of its run is taken (`ReportTaken`), and the issue's own pull request is neither open, nor merged, nor
closed: the record holds no pull request of the issue. `report` takes a merger's completion at the merge and moves
nothing (`Step.lean:673-690` has no branch for `Merging`), the settle and `agentAvailable` do not move a task idle at
its merge, and no case of `NextMove` reads that configuration: M8 needs the pull request open, M7's
`mergedIntoIssueBase` and `closeHeld` need it merged, and M7's `pullRequestClosed` needs it closed. The fix that covers
the rest: the engine's close notice (`NoticeOwed.pullRequestClosed`, LEGION 2026-12-18 08:34Z, decision 7) for a closed
pull request; the case it leaves is a missing one (`ProgressCloseCx.cx_mergeAtClosedPull`). Whether the engine can
leave a task at its merge with no pull request of the issue at all is unread (`corerun/workflowcore/load.go:622-635`
at daemon-cutover 3e5132c7). -/
def MergeAtClosedPull (s : State) (t : Task) : Prop :=
  Idle t ∧ ReportTaken s t ∧ phaseAt t = Merging ∧ s.pullRequest.state ≠ PullRequestOpen ∧
    s.pullRequest.state ≠ PullRequestMerged ∧ s.pullRequest.state ≠ PullRequestClosed

/-- The exclusion of the finding `MergeAtClosedPull`. -/
def NoMergeAtClosedPull (s : State) : Prop := ∀ t ∈ s.tasks, ¬ MergeAtClosedPull s t

/-- An open task that passed or waits for its attestation. -/
def OpenAttesting (s : State) (t : Task) : Prop := t ∈ s.tasks ∧ Finished t = false ∧ Attesting t

/-- The row of the step the task stands at, as the settle of the attestations reads it (`Step.lean:499`). -/
def rowHere (s : State) (t : Task) : Row := rowAt s.rows t.id t.«at» (stepAt t t.«at»).1.role

/-- The work of the step the task waits at does not stand: its row is not completed and holds no reviewer's own
approval (`unstood`, `Step.lean:502`). -/
def WorkUnstood (s : State) (t : Task) : Prop :=
  (rowHere s t).completed = 0 ∧ ((rowHere s t).decision.state ≠ DecisionApproved ∨ (rowHere s t).decision.person = true)

/-- The ids an attesting step of `t` attests at some place (`attestedInputs`, `Attest.lean`): `t` itself where it
implements, else its implementation inputs but a task carried from an ended change whose work did not merge
(`endedUnmerged`; LEGION 2026-12-19 07:25:55Z, rule (B), `VersionRules.attested_not_carried`). -/
def attestedIds (s : State) (t : Task) : List String :=
  if implements t then [t.id] else (implementationInputs s.tasks t).filter fun id => !(taskOf s.tasks id).1.endedUnmerged

/-- The inputs a task's own attestation reads (`attestedIds`: what `attesterCovered` checks, `Attest.lean`) are tasks
that passed at a recorded head; the task's own id needs only its head (`attesterCovered`, `Attest.lean:635-636`).
Restated 2026-12-19 (kind: copy change by a decided rule, LEGION 07:25:55Z, rule (B)): a task carried from an ended
change whose work did not merge is attested by no attesting step, so it is read here no more. -/
def InputsHeaded (s : State) (t : Task) : Prop :=
  ∀ id ∈ attestedIds s t, (taskOf s.tasks id).1.passedHead ≠ "" ∧
    (id ≠ t.id → stepsPassed (taskOf s.tasks id).1 = true)

/-- The settle's rejoin of a passed attester (`Step.lean`, `settlePass`'s first case; `SettleAttest.RejoinsIdle` for a
passed task): it implements nothing, its join is ready, its join is stale or its own evidence for an input it reads is
stale, and it stands past place 0, on main or not (LEGION 2026-12-18 07:39Z and 20:16Z). -/
def RejoinsPassed (s : State) (u : Task) : Prop :=
  u.state = TaskPassed ∧ implements u = false ∧ (joinInputs s.tasks u).2 = true ∧
    (joinedCurrent s.tasks u = false ∨ ownEvidenceStale s u = true) ∧ u.«at» ≠ 0

/-- **Finding (a finished attester whose inputs passed, uncovered, that neither the done-attester rerun nor the passed
attester's rejoin takes).** An open attesting task's attestation reaches (`AttestReach`) an attester that is finished
(done, verifying, or standing as on main), does not cover its inputs at their passed heads, whose every input other
than itself passed its steps, that the settle's rerun of the done attesters does not take (`rerunsDone` false) and that
its rejoin of a passed attester does not take (`RejoinsPassed`): `taskAttested` stays false, so the task is never made
done. Every pass first reruns each done attester that implements nothing, its join ready and its own evidence stale,
on main or not (`rerunDone`, LEGION 2026-12-18 08:34Z, 15:08Z and 20:55Z; `OnMainRerun.rerun_on_main`), and rejoins
each passed attester whose join or own evidence is stale, on main or not (20:16Z), so the settle's fixpoint holds none
(`SettleFixpoint.settle_fixpoint_parts`, `ProgressCloseSettle.rerun_back`, `ProgressCloseSettle.rejoin_back`). Where
an input of the attester has not passed its steps, the task waits for that input (`WaitsFor.throughFinished`), so this
finding names only the rest. The case left: a done attester while a task of the issue verifies, which is guard (a) of
the rerun (LEGION 15:08Z: once a task is verifying, R22 hands defects to the next change;
`ProgressCloseCx.cx_finishedAttesterVerifying`). A done attester on main is rerun now
(`ProgressCloseCx.testerOnMain_control`; planted in `Faults/FinishedOnMainRerun.lean`), and a passed attester on main
is rejoined (`ProgressCloseCx.passedOnMain_control`, the end of `Witnesses/ReachFinishedOnMain.lean`'s route). -/
def FinishedAttesterUncovered (s : State) : Prop :=
  ∃ t u x, OpenAttesting s t ∧ u ∈ s.tasks ∧ u.id ≠ t.id ∧ u.line.any (fun step => step.attests) = true ∧
    AttestReach s t.id x ∧ x ∈ attesterInputs s u ∧ attesterCovered s u = false ∧ Finished u = true ∧
    (∀ w ∈ s.tasks, w.id ∈ attesterInputs s u → w.id ≠ u.id → stepsPassed w = true) ∧ rerunsDone s u = false ∧
    ¬ RejoinsPassed s u

/-- The check `attesterCovered` makes of `t`'s own evidence for the input `id` at the place `p` (`Attest.lean:637-641`):
true where it fails. -/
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

/-- **Finding (an attestation that went stale in a task that implements).** An open attesting task that implements,
each input its attestation reads passed at a recorded head (`InputsHeaded`), whose own evidence for one of them is
stale (`EvidenceStale`: missing, or of another source head than the input's current passed head). Its coverage needs a
current pass, which only its attesting step run again writes, and nothing runs it again: the settle's stale-evidence
rejoin (LEGION 2026-12-18 07:39Z, 20:16Z and 2026-12-19 02:28:59Z) takes an attester that implements nothing, on main
or not, and `rejoinAttester` returns at once for a task that implements. A current pass with read head `""` is excluded
by `Kept` (`PassReadHead`, `ProgressPassHead.not_noReadHead`). The case left: `ProgressCloseCx.cx_ownAttestationStale`,
which the invariant
`SelfCovered` excludes once it is proved (`ProgressSelfCovered.lean`). -/
def OwnAttestationStale (s : State) : Prop :=
  ∃ t ∈ s.tasks, OpenAttesting s t ∧ InputsHeaded s t ∧ implements t = true ∧ AtAttestedInput s t (EvidenceStale s t)

/-- **Finding (an attester that implements failed the input's current work).** An open attesting task that implements,
each input its attestation reads passed at a recorded head (`InputsHeaded`), whose own evidence for one of them is a
verdict other than a pass at that input's current passed head (`FailAtHead`). Its coverage needs a pass there, which
only its attesting step run again writes, and nothing runs it again (as `OwnAttestationStale`: the stale-evidence
rejoin takes no task that implements, and takes one that implements nothing on main or not). The case left:
`ProgressCloseCx3.cx_selfFail`, which the invariant `SelfCovered` excludes once it is proved
(`ProgressSelfCovered.lean`). -/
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

/-- **Finding (a wait for attestation, at a step whose work does not stand, of a task that implements).** An open task
waits for its attestation at a step whose row is not completed and holds no reviewer's own approval (`WorkUnstood`),
while it implements: the settle rejoins such a wait only of an attester that implements nothing, on main or not
(`settlePass`'s waiting clause, LEGION 2026-12-18 08:34Z, item (9), and 2026-12-19 02:28:59Z;
`ReviewHandler.sheet_state_moves`), skips the rest, and no case of `NextMove` reads it but through its inputs. The
case left: `ProgressCloseCx.cx_workNotStandingImpl`. The same wait of a task on main that implements nothing is rejoined
now (`ProgressCloseCx.mainUnstood_control`). -/
def WorkNotStanding (s : State) : Prop :=
  ∃ t ∈ s.tasks, Finished t = false ∧ t.state = TaskRunning ∧ t.wait = WaitAttestation ∧ WorkUnstood s t ∧
    implements t = true

/-- **Finding (a pass at no head).** An open attesting task reads as passed a task that carries no passed head: a need
or implementation input its join reads that passed, or an input of its own attestation (itself, where it implements).
`passAttested` records the row's commit, the review's approved head, or the task's pull request head
(`Attest.lean:824-834`); a step that passes at no commit with no pull request records "". Then `joinInputs` is never
ready, so the task's finish, its join and its gate wait forever, and a finished input with no head gives no `WaitsFor`
edge. ProgressProof keeps it a finding (2026-12-17): a step may pass at no commit and no pull request. Restated
2026-12-19 (kind: copy change by a decided rule, LEGION 06:25:46Z and 07:25:55Z, `VersionRules.in_change_join`,
`VersionRules.attested_agrees_join`): it reads the ids the join reads (`joinIds`) and those an attesting step attests
(`attestedIds`), so a task carried from an ended change whose work did not merge, which neither reads, is asked no
head. -/
def HeadsRecorded (s : State) : Prop :=
  ∀ t, OpenAttesting s t → ∀ u ∈ s.tasks,
    (u.id ∈ joinIds s.tasks t ∧ stepsPassed u = true ∨ u.id ∈ attestedIds s t ∧
      (stepsPassed u = true ∨ u.id = t.id)) → u.passedHead ≠ ""

/-- `HeadsRecorded` reads only a task of the state (`OpenAttesting` names one), so it is decided over the state's
tasks. -/
instance (s : State) : Decidable (HeadsRecorded s) :=
  decidable_of_iff (∀ t ∈ s.tasks, OpenAttesting s t → ∀ u ∈ s.tasks,
      (u.id ∈ joinIds s.tasks t ∧ stepsPassed u = true ∨ u.id ∈ attestedIds s t ∧
        (stepsPassed u = true ∨ u.id = t.id)) → u.passedHead ≠ "")
    ⟨fun h t hO => h t hO.1 hO, fun h t _ hO => h t hO⟩

/-- The rulings of LEGION (2026-12-20 13:02:12Z) this branch has yet to carry out, each excluded until it does: (1) an
implementer's report refused while the issue's pull request is another task's and closed, or merged at no head
(`ImplementationPullStall`; of its own closed pull request M7's close notice moves it, widened to every phase);
(3) an attester whose input has not passed moves by M6, widened (`AttestingInputStall`). Ruling (4), a recorded
approval names its head, went with rule 16b (withdrawn by the owner, LEGION 2026-12-20 18:28Z): the copy takes the
reviewer's report on an approval of no head, as Go does (`Witnesses/ReportRefusals.lean`, `Headless.taken`). No field
of this structure survives the branch. -/
structure PendingRulings (s : State) : Prop where
  implementationPull : NoImplementationPullStall s
  attestingInput : NoAttestingInputStall s

instance (s : State) : Decidable (PendingRulings s) :=
  decidable_of_iff (NoImplementationPullStall s ∧ NoAttestingInputStall s)
    ⟨fun ⟨a, b⟩ => ⟨a, b⟩, fun ⟨a, b⟩ => ⟨a, b⟩⟩

/-- The exclusions this part needs of the close's result: the findings, each a configuration the copy leaves with no
next move (`ProgressCloseCx.lean`, `ProgressCloseCx2.lean` and `ProgressCloseCx3.lean` build each). The settle's
fixpoint (`settle_fixpoint`, LEGION 2026-12-18 01:41Z) with the done-attester rerun first in each pass (15:08Z) and the
stale-evidence rerun (07:39Z) leave no finish, no rejoin, no review to enter again and no release owed:
`ProgressCloseSettle.lean` reads them from the copy, so no exclusion names them. The pass's returns and rejoins of a
pull request that moved after the pass and of an unreadable merge (08:34Z), its re-entry of a review whose approval is
not at the head (08:34Z), its rejoin of a wait whose work does not stand (08:34Z, item (9); on main too, 2026-12-19
02:28:59Z) and the merge's gate on main (15:49Z, which LEGION's ruling (B) of 2026-12-19 21:37:45Z superseded with Go's
gate) removed `PullMovedAfterPass`, `GateUnreadable` and `ApprovalNotAtHead`, and narrowed `WorkNotStanding`,
`OwnAttestationStale`, `FailedAtHead` and `FinishedAttesterUncovered`. The
attestation-head fence's scope (08:34Z, `AttestHeadScope.lean`) narrowed the missing attestation head to the merge task
that implements nothing, and the rejoin of a merge task whose read lacks a head its gate needs (19:40Z,
`gateReadLacksHead`) to a passed merge task, which `Kept` excludes (`PassedNoMerge`, `no_passed_merge`,
`ProgressPassedNoMerge.lean`), so no exclusion names it; the rerun of a done attester on main (20:55Z) narrowed
`FinishedAttesterUncovered`. -/
structure Excluded (s : State) : Prop where
  mergeAtClosedPull : NoMergeAtClosedPull s
  ownAttestationStale : ¬ OwnAttestationStale s
  failedAtHead : ¬ FailedAtHead s
  finishedAttesterUncovered : ¬ FinishedAttesterUncovered s
  workNotStanding : ¬ WorkNotStanding s
  headsRecorded : HeadsRecorded s
  nothingToMerge : NoNothingToMerge s
  onMain : NoReviewOnMainRefused s ∧ NoReviewInputsOnMainStall s
  runsCurrent : OpenRunCurrent s
  pending : PendingRulings s

/-- **The exclusions the guarantee states** (`ProgressStated.lean`): `Excluded` without the three fields the invariants
of the evidence and the plan give on a state that keeps them (`KeptAll`, `ProgressKeptAll.excluded_of_stated`):
`mergeAtClosedPull` (`noMergeAtClosedPull_of_pullKept`: a merge whose merger reported stands on a recorded pull request,
`PullKept`, `ProgressPullKept.lean`), `ownAttestationStale` and `failedAtHead` (`SelfCovStep.excludes_of_frame`). Each
field left names a configuration the copy leaves with no next move: `finishedAttesterUncovered`, the rerun's guard (a)
as LEGION decided it (2026-12-18 15:08Z, `Cx.cx_finishedAttesterVerifying`); `workNotStanding`, a wait for attestation
of a task that implements at a step whose work does not stand (`Cx.cx_workNotStandingImpl`); `headsUnrecorded`, an open
attester reading an input that passed at no head (`HeadsRecorded`): the owner withdrew rule 16b on 2026-12-20 (LEGION
18:28Z), so a task that implements nothing and has no pull request of its own passes at the head "" where its last step
names no commit, as Go takes it, and an attester whose join reads it waits forever, a stall `Progressing` does not see
since M4 counts the passed task's read, which never stands at the head "" (`Witnesses/HeadsUnrecordedStall.lean`,
`headsUnrecorded_stalls`; LEGION's yes to the stated exclusion, 18:36Z);
pending the finish of a task with no work (t-g1-mnp): LEGION 2026-12-20 18:32Z, a task with no work finishes and a
dependent's join treats its input as finished, contributing no head; MergerNoPullMain builds it; this field and
`nothingToMerge` come out together when it lands; `nothingToMerge`, the merger at a merge the record holds no pull
request of, every completion refused 409 MERGE_NO_PULL_REQUEST (LEGION 2026-12-20 11:08:59Z; a real stall on main
today, closed later by plan task t-g1-mnp, which lands the finish Sami and LEGION decided at 17:31Z, the merge
finishing on the merger's report or when its linked pull requests merge, and removes rule 16a with it;
`Witnesses/ReportRefusals.lean`, `NothingToMerge`); `onMain`, temporary, a reviewer's owed report refused 409
FAILED_INPUTS_ON_MAIN where its task's own work, or every input its step attests, is on main (LEGION 2026-12-20
13:02:12Z (2); deleted when t-g1-f3's rule, `infra-6532/g1-f3-on-r2-wip` d9909934, is in the copy). One field is a
premise, not a stall: `runsCurrent`, the open run of an idle task's step is the run the core reads there, with its
stored phase (`OpenRunCurrent`, LEGION 2026-12-20 14:12:38Z (A)): no core event keeps it, since the copy keeps the run
of a start it withdrew (`RunsCurrentFindings.lean`, `cx3_breaks`, `cx4_breaks`), while Go's loader gives it at every
load, the open run of a place being its newest (`corerun/workflowcore/load.go:489-533`, the unique index
`step_starts_open_run`; its loader test is pending its name). -/
structure StatedExcluded (s : State) : Prop where
  finishedAttesterUncovered : ¬ FinishedAttesterUncovered s
  workNotStanding : ¬ WorkNotStanding s
  /-- An open attester reads no input that passed at no head (`HeadsRecorded`). Pending the finish of a task with no
  work (t-g1-mnp): LEGION 2026-12-20 18:32Z, a task with no work finishes and a dependent's join treats its input as
  finished, contributing no head; MergerNoPullMain builds it; this field and `nothingToMerge` come out together when it
  lands. The stall it names: `Witnesses/HeadsUnrecordedStall.lean`, `headsUnrecorded_stalls`. -/
  headsUnrecorded : HeadsRecorded s
  nothingToMerge : NoNothingToMerge s
  onMain : NoReviewOnMainRefused s ∧ NoReviewInputsOnMainStall s
  runsCurrent : OpenRunCurrent s
  pending : PendingRulings s

/-! ## What the close leaves of the attesting tasks -/

/-- `u` is lower than `t` for the merge's gate or the plan's needs: one of `t`'s needs or implementation inputs, or,
where `t` merges, any other task. -/
def DownEdge (s : State) (t u : Task) : Prop :=
  u.id ∈ t.needs ++ implementationInputs s.tasks t ∨ (merges t = true ∧ u.id ≠ t.id)

/-- What the close leaves of each open task that passed or waits for its attestation: its read is due (M4), or it waits
(`WaitsFor`) for a task that neither attests nor has yet to start, or for a need or implementation input that has not
passed, or, where it passed or merges, for a task that does not attest, for one lower than it (`DownEdge`), or for an
attesting task whose own read is due or that waits for a task that does not attest or that waits for its attestation
and does not merge. -/
def AttestSettled (s : State) : Prop :=
  ∀ t ∈ s.tasks, Finished t = false → Attesting t →
    ReadDue s t ∨ ∃ u, WaitsFor s t u ∧
      ((¬ Attesting u ∧ ¬ Unstarted u) ∨
        (u.id ∈ t.needs ++ implementationInputs s.tasks t ∧ u.state ≠ TaskPassed) ∨
        ((t.state = TaskPassed ∨ merges t = true) ∧
          (¬ Attesting u ∨ DownEdge s t u ∨ ReadDue s u ∨ ∃ w, WaitsFor s u w ∧
            (¬ Attesting w ∨ (w.state = TaskRunning ∧ w.wait = WaitAttestation ∧ merges w = false)))))

/-! ## Reading the invariant -/

theorem carried_of_inv {s : State} (h : Inv s) {t : Task} (ht : t ∈ s.tasks) : Carried s t :=
  (h.2.2.1 t ht).2 (by simp)

theorem nodup_of_inv {s : State} (h : Inv s) : (s.tasks.map (·.id)).Nodup := h.1.1.1

theorem waitsFor_open {s : State} {t u : Task} (h : WaitsFor s t u) : Finished u = false := by
  cases h <;> assumption

/-- A wait for an agent that `invalidAgentWait` keeps is of the issue's generation and names a task of the state that
waits for its agent at the wait's place. -/
theorem invalidAgentWait_keeps {s : State} {w : AgentWaiter} (h : invalidAgentWait s w = "") :
    w.generation = s.generation ∧ (taskIndex s.tasks w.task).2 = true ∧
      (s.tasks.getD (taskIndex s.tasks w.task).1 default).wait = WaitAgent ∧
      (s.tasks.getD (taskIndex s.tasks w.task).1 default).«at» = w.place := by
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
        simp only [Bool.or_eq_true, bne_iff_ne, ne_eq, not_or, Decidable.not_not] at hw
        exact ⟨hg, hf, hw.1, hw.2⟩

/-! ## A task that waits for nothing and has started -/

theorem idle_direct {reaches : Notice → Prop} {s : State} (hI : Inv s) (hC : Excluded s)
    (hR : ∀ t n, NoticeOwed s t n → reaches n) {t : Task} (ht : t ∈ s.tasks)
    (hi : Idle t) (hu : ¬ Unstarted t) : NextMove reaches s t := by
  obtain ⟨-, -, hstp, -, -, -, hMg, hIC, -⟩ := carried_of_inv hI ht
  have merged : phaseAt t = Merging → s.pullRequest.state = PullRequestMerged → NextMove reaches s t := by
    intro hp hmg
    rcases hMg hi hp hmg with hb | hh
    · exact NextMove.notice _ (NoticeOwed.mergedIntoIssueBase hi hp hmg hb)
        (hR _ _ (NoticeOwed.mergedIntoIssueBase hi hp hmg hb))
    · cases hb : s.pullRequest.mergedIntoIssueBase
      · exact NextMove.notice _ (NoticeOwed.closeHeld hi hp hmg hb hh) (hR _ _ (NoticeOwed.closeHeld hi hp hmg hb hh))
      · exact NextMove.notice _ (NoticeOwed.mergedIntoIssueBase hi hp hmg hb)
          (hR _ _ (NoticeOwed.mergedIntoIssueBase hi hp hmg hb))
  rcases hIC hi with ho | ⟨r, hr, h1, h2, h3⟩ | ha | ⟨hm, hpm, -⟩ | hz
  · exact NextMove.owed hi ho
  · by_cases hc : (rowAt s.rows t.id t.«at» r.role).completed = 0 ∨ ¬ WaitsAfterReport t
    · by_cases hso : StartOwed s t
      · exact NextMove.owed hi hso
      by_cases hacc : phaseAt t = Accepting
      · exact NextMove.notice _ (NoticeOwed.acceptance hi hacc) (hR _ _ (NoticeOwed.acceptance hi hacc))
      have hs : (stepAt t t.«at»).2 = true := (hstp hi.1).resolve_right fun h => hu ⟨hi.1, hi.2, h.1⟩
      by_cases hown : s.pullRequest.state = PullRequestClosed ∧ s.pullRequest.task = t.id
      · exact NextMove.notice _ (NoticeOwed.pullRequestClosed hi (Or.inr hown.2) hown.1)
          (hR _ _ (NoticeOwed.pullRequestClosed hi (Or.inr hown.2) hown.1))
      exact NextMove.report hi hu (report_open (nodup_of_inv hI) hI.2.1.1 ht hi hs hso hacc hown hr h1 h2 h3 hc
        (runsLoaded_of_inv hI hC.runsCurrent) ⟨hC.nothingToMerge, hC.onMain.1, hC.pending.implementationPull,
          hC.onMain.2, hC.pending.attestingInput⟩)
    · have hc0 : (rowAt s.rows t.id t.«at» r.role).completed ≠ 0 := fun h => hc (Or.inl h)
      have hw : WaitsAfterReport t := Classical.byContradiction fun h => hc (Or.inr h)
      have hTk : ReportTaken s t := ⟨r, hr, h1, h2, h3, hc0, hw⟩
      rcases hw with hp | hp | hp
      · exact NextMove.notice _ (NoticeOwed.reviewRound hi hp hTk) (hR _ _ (NoticeOwed.reviewRound hi hp hTk))
      · exact NextMove.notice _ (NoticeOwed.pullRequestElsewhere hi hp hTk)
          (hR _ _ (NoticeOwed.pullRequestElsewhere hi hp hTk))
      · by_cases ho : s.pullRequest.state = PullRequestOpen
        · exact NextMove.mergeQueued ⟨hi, hp, ho⟩
        · by_cases hmg : s.pullRequest.state = PullRequestMerged
          · exact merged hp hmg
          · by_cases hcl : s.pullRequest.state = PullRequestClosed
            · exact NextMove.notice _ (NoticeOwed.pullRequestClosed hi (Or.inl hp) hcl)
                (hR _ _ (NoticeOwed.pullRequestClosed hi (Or.inl hp) hcl))
            · exact absurd ⟨hi, hTk, hp, ho, hmg, hcl⟩ (hC.mergeAtClosedPull t ht)
  · exact NextMove.notice _ (NoticeOwed.acceptance hi ha) (hR _ _ (NoticeOwed.acceptance hi ha))
  · exact merged hm hpm
  · exact absurd ⟨hi.1, hi.2, hz⟩ hu

/-- A task at a step has started. -/
theorem not_unstarted_of_step {t : Task} (h : (stepAt t t.«at»).2 = true) : ¬ Unstarted t := by
  rintro ⟨-, -, hz⟩
  rw [hz] at h
  unfold stepAt at h
  simp at h

/-! ## A task that waits for its agent -/

/-- M2, by induction on the index of the held start in the queue: its agent is held (`HeldBlocked`, which the close's
`AgentAvailable` leaves); an occupant that holds the agent names a task that waits for nothing at a step or for a join
(`Occupants`), and an earlier held start of the agent, at a lower index, is its own task's held start. -/
theorem held_next {reaches : Notice → Prop} {s : State} (hI : Inv s) (hC : Excluded s)
    (hR : ∀ t n, NoticeOwed s t n → reaches n) (hB : HeldBlocked s) :
    ∀ i, ∀ t ∈ s.tasks, t.state = TaskRunning → t.wait = WaitAgent → HeldStart s t i → NextMove reaches s t := by
  have hN := nodup_of_inv hI
  intro i
  induction i using Nat.strongRecOn with
  | _ i ih =>
    intro t ht hs hw hh
    refine NextMove.held i hs hw hh (hB t ht hs hw i hh) (fun a ha => ?_) (fun a ha u hu hua => ?_)
      (fun j hj u hu hju => ?_)
    · obtain ⟨u, hu, hid, -⟩ := hI.2.2.2.2 a ha.1
      exact ⟨u, hu, hid⟩
    · obtain ⟨v, hv, hid, hvs⟩ := hI.2.2.2.2 a ha.1
      have : u = v := eq_of_ids_nodup hN hu hv (hua.trans hid.symm)
      subst this
      rcases hvs with ⟨hidle, hstep⟩ | ⟨hs', hw'⟩
      · exact idle_direct hI hC hR hu hidle (not_unstarted_of_step hstep)
      · exact NextMove.join hs' hw'
    · obtain ⟨hji, hg, hch, hinv, hf, hrun, -, -⟩ := hj
      obtain ⟨-, -, hwait, hat⟩ := invalidAgentWait_keeps hinv
      obtain ⟨hb, hm, hid⟩ := C5Frames.taskIndex_found hf
      have : u = s.tasks.getD (taskIndex s.tasks (s.agentWaiters.getD j default).task).1 default :=
        eq_of_ids_nodup hN hu hm (hju.trans hid.symm)
      subst this
      have hjl : j < s.agentWaiters.length := Nat.lt_trans hji hh.1
      have hep : (s.agentWaiters.getD j default).episode ≠ 0 := by
        refine hI.1.2.2.2.2.2.1 _ ?_
        simp only [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hjl, Option.getD_some]
        exact List.getElem_mem hjl
      exact ih j hji _ hm hrun hwait ⟨hjl, hid.symm, hat.symm, hg, hep, hinv, hch⟩

/-! ## A task that neither attests nor has yet to start -/

/-- An open task that neither attests nor has yet to start has a next move without reading any other task's move but
through M2: it waits for nothing at a step, for its agent, or for a join. -/
theorem free_next {reaches : Notice → Prop} {s : State} (hI : Inv s) (hC : Excluded s)
    (hR : ∀ t n, NoticeOwed s t n → reaches n) (hB : HeldBlocked s) {t : Task} (ht : t ∈ s.tasks)
    (hF : Finished t = false) (hA : ¬ Attesting t) (hU : ¬ Unstarted t) : NextMove reaches s t := by
  obtain ⟨hst, hwt, -, -, -, -, -, -, hheld⟩ := carried_of_inv hI ht
  have hrun : t.state = TaskRunning := by
    rcases hst with h | h | h | h
    · exact h
    · exact absurd (Or.inl h) hA
    · have : Finished t = true := by simp [Finished, inputDone, isDone, h]
      rw [hF] at this; exact absurd this (by decide)
    · have : Finished t = true := by simp [Finished, inputDone, isDone, h]
      rw [hF] at this; exact absurd this (by decide)
  rcases hwt with h | ⟨-, h | h | h⟩
  · exact idle_direct hI hC hR ht ⟨hrun, h⟩ hU
  · obtain ⟨i, hi⟩ := hheld hrun h
    exact held_next hI hC hR hB i t ht hrun h hi
  · exact NextMove.join hrun h
  · exact absurd (Or.inr ⟨hrun, h⟩) hA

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
  have hM := hI.1.2.2.2.2.1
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
    (hA : AttestSettled s) (hR : ∀ t n, NoticeOwed s t n → reaches n) (hB : HeldBlocked s) :
    ∀ t ∈ s.tasks, Finished t = false → ByRank t → NextMove reaches s t := by
  obtain ⟨rank, hrank⟩ := hI.1.2.2.2.1
  have hNK : ∀ t ∈ s.tasks, ∀ n ∈ t.needs, ∃ u ∈ s.tasks, u.id = n := hI.1.2.2.2.2.2.2.2.2.2.2.1
  have hM := hI.1.2.2.2.2.1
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
        · exact free_next hI hC hR hB hu huF hau huu
    rcases hb with hun | ⟨hrun, hwt, hmt⟩
    · by_cases hall : ∀ m ∈ t.needs, ∃ u ∈ s.tasks, u.id = m ∧ NeedDone s u
      · exact NextMove.startReady hun hall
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
      rcases hA t ht hF ha with hrd | ⟨u, hw, hu⟩
      · exact NextMove.read ha hrd
      · refine NextMove.waitsOn ha hw ?_
        have hum := hw.mem
        have huF := waitsFor_open hw
        rcases hu with ⟨hau, huu⟩ | ⟨hin, hnp⟩ | ⟨hpm, -⟩
        · exact free_next hI hC hR hB hum huF hau huu
        · obtain ⟨hmu, hr⟩ := downEdge_lower hI hrank ht hum (Or.inl hin)
          rcases hr with hr | hr
          · exact lower u hum (hn ▸ hr) huF hnp hmu
          · rw [hmt] at hr; exact absurd hr (by decide)
        · rcases hpm with hp | hp
          · rw [hrun] at hp; exact absurd hp (by decide)
          · rw [hmt] at hp; exact absurd hp (by decide)

/-- M4 and M6 over what the close leaves of the attesting tasks: a waiting task that does not merge by rank
(`byRank_next`); then the passed tasks that do not merge, by induction on the rank the needs lower; then the task that
merges, whose lower tasks do not merge. A task that does not attest is read by rank (has yet to start) or directly. -/
theorem attest_next {reaches : Notice → Prop} {s : State} (hI : Inv s) (hC : Excluded s)
    (hA : AttestSettled s) (hR : ∀ t n, NoticeOwed s t n → reaches n) (hB : HeldBlocked s) :
    ∀ t ∈ s.tasks, Finished t = false → Attesting t → NextMove reaches s t := by
  obtain ⟨rank, hrank⟩ := hI.1.2.2.2.1
  have nonAtt : ∀ u ∈ s.tasks, Finished u = false → ¬ Attesting u → NextMove reaches s u := fun u hu huF hau => by
    by_cases huu : Unstarted u
    · exact byRank_next hI hC hA hR hB u hu huF (Or.inl huu)
    · exact free_next hI hC hR hB hu huF hau huu
  -- one step: from the moves of the lower attesting tasks
  have step : ∀ t ∈ s.tasks, Finished t = false → Attesting t →
      (∀ u ∈ s.tasks, Finished u = false → Attesting u → merges u = false →
        (rank u.id < rank t.id ∨ merges t = true) → NextMove reaches s u) → NextMove reaches s t := by
    intro t ht hF ha ih
    by_cases hwn : t.state = TaskRunning ∧ t.wait = WaitAttestation ∧ merges t = false
    · exact byRank_next hI hC hA hR hB t ht hF (Or.inr hwn)
    rcases hA t ht hF ha with hr | ⟨u, hwu, hu⟩
    · exact NextMove.read ha hr
    · have hum := hwu.mem
      have huF := waitsFor_open hwu
      refine NextMove.waitsOn ha hwu ?_
      rcases hu with ⟨hau, huu⟩ | ⟨hin, -⟩ | ⟨-, hu⟩
      · exact free_next hI hC hR hB hum huF hau huu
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
            · exact byRank_next hI hC hA hR hB w hw'.mem (waitsFor_open hw') (Or.inr hbr)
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

/-- **The reading of the close's result.** A state that keeps the invariant, outside the exclusions (`Excluded`: among
them the merge at rest on a closed pull request and the states of a refused report), whose attesting tasks are settled
(`AttestSettled`) and whose held starts' agents are held (`HeldBlocked`, what the close's `AgentAvailable` leaves), has a
next move for each of its open tasks, where each notice it owes reaches its recipient: an attesting task by
`attest_next`, a task that has yet to start by `byRank_next` (M9, or M6 on a need), any other by `free_next`. -/
theorem progressing_of_settled (reaches : Notice → Prop) (s : State) (hI : Inv s) (hC : Excluded s)
    (hA : AttestSettled s) (hR : ∀ t n, NoticeOwed s t n → reaches n) (hB : HeldBlocked s) :
    Progressing reaches s := by
  intro _ t ⟨ht, hF⟩
  by_cases ha : Attesting t
  · exact attest_next hI hC hA hR hB t ht hF ha
  · by_cases hu : Unstarted t
    · exact byRank_next hI hC hA hR hB t ht hF (Or.inl hu)
    · exact free_next hI hC hR hB ht hF ha hu

/-- info: 'Workflow.Progress.Close.progressing_of_settled' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms progressing_of_settled
/-- info: 'Workflow.Progress.Close.held_next' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms held_next
/-- info: 'Workflow.Progress.Close.byRank_next' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms byRank_next
/-- info: 'Workflow.Progress.Close.attest_next' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms attest_next

end Close
end Progress
end Workflow
