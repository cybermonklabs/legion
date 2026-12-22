import Cores.Workflow.Witnesses.Main9982
import Cores.Workflow.Witnesses.UnreadReturn
import Cores.Workflow.ProofsBase
import Cores.Workflow.Rows.Inputs
import Cores.Workflow.Witnesses.OwnMainFailure
import Cores.Workflow.MergedNeverBack
import Cores.Workflow.EntryZeroRuns

/-!
# Witnesses and controls of `MergedFailureStands` (R7)

Each theorem kernel-checks one trace of the copy's `step`. Controls of the guarantee's clauses: `newer_evidence_kept`
(newer evidence is kept, as `putAttestation` keeps it), `stale_join_control` and `moved_join_control` (a rejoin reads
the join as the move on left it, as after a pass), `moved_marker_control`,
`old_later_row_keeps_marker`, `mixed_next_failure_recovers`, `left_main_rejoins` (a mark holds only while each other
task it names is on main) and `own_leaves_main_control` (an own-work failure keeps its mark when its move on clears the
task's own ancestry fact, as a pass would) (the defect marker's life), `missing_source_run_taken` and
`started_run_ends_no_run_marker` (the no-run case), `no_commit_defect_head` (a completion that names no commit: its
defect holds the head of the work on main the state records), `held_failure_has_no_end` (a task already held at its gate emits no
second end), `gate_opened_failure_ends_failed` (the settle that opens that gate ends the held run failed).
`stale_join_clears_report` is the planted rejoin's fault. Witnesses of excluded premises:
`duplicate_row_shadows_report` and `duplicate_evidence_shadows_failure` (the loader's sorted, unique rows and
evidence). A report of another place than its task's active place, which phase alone reads as current, is refused by
rule 9a (`Faults/OtherPlaceReport`), so it reaches no clause of the guarantee.
-/

namespace Workflow.Witnesses.MergedFailureEvidence

open Workflow Workflow.Witnesses.Main9982

def newerPass : Attestation :=
  { (default : Attestation) with
    task := "a", attester := "t", position := 1, entry := 1, attempt := 2, sourceHead := "a1",
    readHead := "t2", verdict := VerdictPass, report := "newer" }

def state : State := { integration PullRequestMerged with evidence := [newerPass] }
def failure : Report := { tFails with failedTasks := ["a"] }
def out : State × List Effect := step state (NewReport 200 failure)

/-- The current taken failure names `a` on main, records its defect, but keeps the newer pass in evidence. -/
theorem newer_evidence_kept :
    Taken state failure ∧ Current state failure ∧ Case.late state failure = false ∧
    namedFailed state (Case.task state failure)
      { Case.row state failure with verdict := failure.verdict, failedTasks := failure.failedTasks } = ["a"] ∧
    onMain (taskOf state.tasks "a").1 = true ∧
    (out.2.filter (fun e => e.kind == EffectRecordDefect)).map (fun e => e.defect.task) = ["a"] ∧
    evidenceOf out.1.evidence "a" "t" 1 = (newerPass, true) := by
  decide +kernel

def staleStep : LineStep :=
  { (default : LineStep) with phase := Testing, role := Tester, claim := "LEG-7/tester", type := TypeTesting }

/-- `t`, a tester that attests nothing, on main by the ancestry fact, its join no longer current. -/
def staleState : State :=
  let s := integration PullRequestMerged
  { s with tasks := [s.tasks.getD 0 default, s.tasks.getD 1 default, s.tasks.getD 2 default,
    { s.tasks.getD 3 default with
      line := [staleStep], passedHead := "t1", passedHeadOnMain := true }] }

def staleFailure : Report := { tFails with failedTasks := [], read := default }
def stalePass : Report := { staleFailure with verdict := VerdictPass }
def staleOut : State × List Effect := step staleState (NewReport 200 staleFailure)
def stalePassOut : State × List Effect := step staleState (NewReport 200 stalePass)

/-- `rejoinedRow` before R7's mark: every rejoined row cleared of its report. -/
def oldRejoinedRow (row : Row) : Row :=
  { (default : Row) with task := row.task, place := row.place, role := row.role, claim := row.claim,
                         verdict := row.verdict, completed := row.completed, reviewedHead := row.reviewedHead,
                         reviews := row.reviews,
                         decision := if unreported row && row.decision.state == DecisionApproved then row.decision
                                     else default }

/-- The settle's rejoin of the moved join with that row: the copy's output, the rejoined row cleared. -/
def staleFaultOut : State × List Effect :=
  ({ staleOut.1 with rows := staleOut.1.rows.map fun row =>
      if row.task == "t" && row.place == 1 && row.role == Tester then oldRejoinedRow row else row }, staleOut.2)

/-- The rejoin of the old row clears the recorded report even though its failure and defect stand. -/
theorem stale_join_clears_report :
    Taken staleState staleFailure ∧ Current staleState staleFailure ∧ Case.late staleState staleFailure = false ∧
    namedFailed staleState (Case.task staleState staleFailure)
      { Case.row staleState staleFailure with
        verdict := staleFailure.verdict, failedTasks := staleFailure.failedTasks } = ["t"] ∧
    onMain (Case.task staleState staleFailure) = true ∧
    joinedCurrent staleState.tasks (Case.task staleState staleFailure) = false ∧
    (staleFaultOut.2.filter (fun e => e.kind == EffectRecordDefect)).map (fun e => e.defect.task) = ["t"] ∧
    (rowAt staleFaultOut.1.rows "t" 1 Tester).verdict = VerdictFail ∧
    (rowAt staleFaultOut.1.rows "t" 1 Tester).record = "" ∧
    (rowAt staleFaultOut.1.rows "t" 1 Tester).report = "" := by
  decide +kernel

/-- The copy rejoins the moved join as it rejoins a pass of that step, and keeps the failure's report and mark. -/
theorem stale_join_control :
    (taskOf staleOut.1.tasks "t").1 = (taskOf stalePassOut.1.tasks "t").1 ∧
    (taskOf staleOut.1.tasks "t").1.pass = (Case.task staleState staleFailure).pass + 1 ∧
    (taskOf staleOut.1.tasks "t").1.wait = WaitJoin ∧
    (rowAt staleOut.1.rows "t" 1 Tester).verdict = VerdictFail ∧
    (rowAt staleOut.1.rows "t" 1 Tester).record = staleFailure.record ∧
    (rowAt staleOut.1.rows "t" 1 Tester).report = staleFailure.body ∧
    (rowAt staleOut.1.rows "t" 1 Tester).mainFailureRecorded = true := by
  decide +kernel

/-- `t` of `staleState`, its join current at the report: `a` covered by its joined inputs, `c` by its joined head. -/
def movedJoinState : State :=
  let s := staleState
  { s with tasks := [s.tasks.getD 0 default, s.tasks.getD 1 default, s.tasks.getD 2 default,
    { s.tasks.getD 3 default with joinedHead := "c1", joinedInputs := [{ key := "a", head := "a1" }] }] }

def movedJoinOut : State × List Effect := step movedJoinState (NewReport 200 staleFailure)
def movedJoinPassOut : State × List Effect := step movedJoinState (NewReport 200 stalePass)

/-- The join current at the report, made stale by the move's own write: the failure's move on, as a pass's, writes
`t`'s joined head at its last step (`passAttested`), so `c` is no longer covered and the settle rejoins `t`, as it
rejoins the pass of that step. So clause (c) reads the join as the move left it, not as the report found it: the
report's join is current, the rejoined task's is not, and the pass gives the identical task. The failure's report and
mark stay. -/
theorem moved_join_control :
    Taken movedJoinState staleFailure ∧ Current movedJoinState staleFailure ∧
    Case.late movedJoinState staleFailure = false ∧
    MergedNeverBack.reportedFailureNames movedJoinState staleFailure = ["t"] ∧
    onMain (taskOf movedJoinState.tasks "t").1 = true ∧
    implements (Case.task movedJoinState staleFailure) = false ∧
    joinedCurrent movedJoinState.tasks (Case.task movedJoinState staleFailure) = true ∧
    joinedCurrent movedJoinState.tasks (taskOf movedJoinOut.1.tasks "t").1 = false ∧
    (taskOf movedJoinOut.1.tasks "t").1 = (taskOf movedJoinPassOut.1.tasks "t").1 ∧
    (taskOf movedJoinOut.1.tasks "t").1.pass = (Case.task movedJoinState staleFailure).pass + 1 ∧
    (taskOf movedJoinOut.1.tasks "t").1.wait = WaitJoin ∧
    (rowAt movedJoinOut.1.rows "t" 1 Tester).verdict = VerdictFail ∧
    (rowAt movedJoinOut.1.rows "t" 1 Tester).record = staleFailure.record ∧
    (rowAt movedJoinOut.1.rows "t" 1 Tester).report = staleFailure.body ∧
    (rowAt movedJoinOut.1.rows "t" 1 Tester).mainFailureRecorded = true := by
  decide +kernel

def nextStep : LineStep :=
  { (default : LineStep) with phase := StepPhase, role := "next", claim := "next-agent", type := TypeTesting }
def nextAttestingStep : LineStep := { nextStep with attests := true }

/-- `t` of `staleState` on `line`, its join current. -/
def joinedOn (line : List LineStep) : State :=
  let s := integration PullRequestMerged
  let t0 := { s.tasks.getD 3 default with line, passedHead := "t1", passedHeadOnMain := true }
  { s with tasks := [s.tasks.getD 0 default, s.tasks.getD 1 default, s.tasks.getD 2 default,
    { t0 with joinedInputs := (joinInputs s.tasks t0).1 }] }

def joinedState : State := joinedOn [staleStep]
def joinedOut : State × List Effect := step joinedState (NewReport 200 staleFailure)
def joinedPassOut : State × List Effect := step joinedState (NewReport 200 stalePass)

/-- With its join current the mark holds the settle's rejoin: `t` goes past its step as a pass does, its count of
returns kept, its run ended failed, and its row keeps the report and the mark. -/
theorem joined_mark_holds :
    joinedCurrent joinedState.tasks (Case.task joinedState staleFailure) = true ∧
    Taken joinedState staleFailure ∧ MergedNeverBack.reportedFailureNames joinedState staleFailure = ["t"] ∧
    (taskOf joinedOut.1.tasks "t").1 = (taskOf joinedPassOut.1.tasks "t").1 ∧
    (taskOf joinedOut.1.tasks "t").1.pass = 0 ∧ (taskOf joinedOut.1.tasks "t").1.state = TaskPassed ∧
    ((joinedOut.2.filter (fun e => e.kind == EffectEndStep)).map (fun e => (e.step.task, e.step.result))) =
      [("t", ResultFailed)] ∧
    (rowAt joinedOut.1.rows "t" 1 Tester).record = staleFailure.record ∧
    (rowAt joinedOut.1.rows "t" 1 Tester).mainFailureRecorded = true ∧
    mayRejoinAttester joinedOut.1 (taskOf joinedOut.1.tasks "t").1 = false := by
  decide +kernel

def movedState : State := joinedOn [staleStep, nextStep]
def movedOut : State × List Effect := step movedState (NewReport 200 staleFailure)
def movedTask : Task := (taskOf movedOut.1.tasks "t").1

/-- The task goes on past the failed step; the next step's row, not the marked one, is the row the guard reads. -/
theorem moved_marker_control :
    movedTask.«at» = 2 ∧ movedTask.pass = (Case.task movedState staleFailure).pass ∧
    (rowAt movedOut.1.rows "t" 1 Tester).record = staleFailure.record ∧
    mayRejoinAttester movedOut.1 movedTask = true := by
  decide +kernel

def laterRow : Row := { (default : Row) with task := "t", place := 2, role := "next", completed := 201 }
def oldLaterRow : Row := { laterRow with role := "old-role", completed := 150 }
def oldLaterState : State := { movedState with rows := [oldLaterRow] }
def oldLaterOut : State × List Effect := step oldLaterState (NewReport 200 staleFailure)

/-- A completed older row at the next place does not erase the current failure or cause a rejoin. -/
theorem old_later_row_keeps_marker :
    Rows.Contract oldLaterState ∧ Taken oldLaterState staleFailure ∧ Current oldLaterState staleFailure ∧
    Case.late oldLaterState staleFailure = false ∧
    namedFailed oldLaterState (Case.task oldLaterState staleFailure)
      { Case.row oldLaterState staleFailure with
        verdict := staleFailure.verdict, failedTasks := staleFailure.failedTasks } = ["t"] ∧
    onMain (Case.task oldLaterState staleFailure) = true ∧
    (oldLaterOut.2.filter (fun e => e.kind == EffectRecordDefect)).map (fun e => e.defect.task) = ["t"] ∧
    (rowAt oldLaterOut.1.rows "t" 1 Tester).record = staleFailure.record ∧
    (taskOf oldLaterOut.1.tasks "t").1.pass = 0 := by
  unfold Rows.Contract Rows.ImplementsAtSteps
  decide +kernel

def mixedState : State := joinedOn [staleStep, nextAttestingStep]
def mixedFirst : State × List Effect := step mixedState (NewReport 200 staleFailure)
def mixedFailure : Report :=
  { tFails with
    key := "later-fail", role := "next", claim := "next-agent", body := "", failedTasks := ["c"],
    read := {
      task := "t", position := 2, entry := 1, attempt := 1, head := "t1",
      inputs := [{ key := "a", head := "a1" }, { key := "c", head := "c1" }] } }
def mixedSecond : State × List Effect := step mixedFirst.1 (NewReport 300 mixedFailure)
def fixedInputState : State :=
  let c := (taskOf mixedSecond.1.tasks "c").1
  { mixedSecond.1 with tasks := mixedSecond.1.tasks.set 1 { c with
    state := TaskDone, passedHead := "c2", joinedHead := "c2" } }
def mixedRecovered : State × List Effect := step fixedInputState (NewSettle 400)

/-- A later failure returns an unmerged input; after its fix the attester rejoins, the earlier mark cleared by the
later report and its report kept. -/
theorem mixed_next_failure_recovers :
    (taskOf mixedFirst.1.tasks "t").1.«at» = 2 ∧ Taken mixedFirst.1 mixedFailure ∧
    (taskOf mixedSecond.1.tasks "c").1.state = TaskRunning ∧
    (taskOf mixedSecond.1.tasks "t").1.wait = WaitAttestation ∧
    (rowAt mixedSecond.1.rows "t" 1 Tester).record = staleFailure.record ∧
    (rowAt mixedSecond.1.rows "t" 1 Tester).report = staleFailure.body ∧
    (rowAt mixedSecond.1.rows "t" 1 Tester).mainFailureRecorded = false ∧
    mayRejoinAttester mixedSecond.1 (taskOf mixedSecond.1.tasks "t").1 = true ∧
    (taskOf mixedRecovered.1.tasks "t").1.wait = WaitJoin := by
  decide +kernel

def duplicateState : State :=
  { Workflow.Witnesses.OwnMainFailure.state with
    rows := [{ (default : Row) with task := "a", place := 1, role := Tester, verdict := VerdictPass, record := "old" },
      { (default : Row) with task := "", place := 1, role := Tester }] }
def duplicateReport : Report := Workflow.Witnesses.OwnMainFailure.failure
def duplicateOut : State × List Effect := step duplicateState (NewReport 200 duplicateReport)

/-- A duplicate unsorted row may shadow the report even though the task ids satisfy the rows' contract. -/
theorem duplicate_row_shadows_report :
    Rows.Contract duplicateState ∧ ¬ MergedNeverBack.SortedUniqueRows duplicateState ∧
    Taken duplicateState duplicateReport ∧ Current duplicateState duplicateReport ∧
    Case.late duplicateState duplicateReport = false ∧
    namedFailed duplicateState (Case.task duplicateState duplicateReport)
      { Case.row duplicateState duplicateReport with
        verdict := duplicateReport.verdict, failedTasks := duplicateReport.failedTasks } = ["a"] ∧
    onMain (Case.task duplicateState duplicateReport) = true ∧
    (duplicateOut.2.filter (fun e => e.kind == EffectRecordDefect)).map (fun e => e.defect.task) = ["a"] ∧
    (rowAt duplicateOut.1.rows "a" 1 Tester).record = "old" := by
  unfold Rows.Contract Rows.ImplementsAtSteps
  decide +kernel

def olderPass : Attestation := { newerPass with attempt := 0, report := "older" }
def duplicateEvidenceState : State :=
  { integration PullRequestMerged with
    evidence := [olderPass, { (default : Attestation) with task := "", attester := "t", position := 1 }] }
def duplicateEvidenceOut : State × List Effect := step duplicateEvidenceState (NewReport 200 failure)

/-- An unsorted duplicate can also hide a newly written failure behind older evidence. -/
theorem duplicate_evidence_shadows_failure :
    Rows.Contract duplicateEvidenceState ∧ ¬ MergedNeverBack.SortedUniqueEvidence duplicateEvidenceState ∧
    Taken duplicateEvidenceState failure ∧ Current duplicateEvidenceState failure ∧
    Case.late duplicateEvidenceState failure = false ∧
    namedFailed duplicateEvidenceState (Case.task duplicateEvidenceState failure)
      { Case.row duplicateEvidenceState failure with
        verdict := failure.verdict, failedTasks := failure.failedTasks } = ["a"] ∧
    onMain (taskOf duplicateEvidenceState.tasks "a").1 = true ∧
    evidenceOf duplicateEvidenceOut.1.evidence "a" "t" 1 = (olderPass, true) ∧
    olderPass.attempt < (Case.task duplicateEvidenceState failure).joinAttempt ∧ olderPass.verdict = VerdictPass := by
  unfold Rows.Contract Rows.ImplementsAtSteps MergedNeverBack.SortedUniqueEvidence
  decide +kernel

def noRunState : State := { Workflow.Witnesses.OwnMainFailure.state with runs := [] }
def noRunReport : Report := Workflow.Witnesses.OwnMainFailure.failure
def noRunOut : State × List Effect := step noRunState (NewReport 200 noRunReport)

/-- `MergedFailureStands`'s no-run case: the copy takes a current failure of a held claim whose step has no run. Its
defect's source entry is 0, the defect is marked `noRun` and its words say no run of the step was open, and the row's
marker records the absent run (`mainFailureNoRun`). The loader's contract on runs, `EntryZeroRuns.EntryZeroCurrent`,
reads only the runs a state holds, so it holds vacuously of `runs = []` and does not exclude this case. -/
theorem missing_source_run_taken :
    Rows.Contract noRunState ∧ Taken noRunState noRunReport ∧ Current noRunState noRunReport ∧
    Case.late noRunState noRunReport = false ∧
    EntryZeroRuns.EntryZeroCurrent noRunState (NewReport 200 noRunReport) ∧
    (entryRun noRunState.runs "a" 1 Tester).2 = false ∧
    (rowAt noRunOut.1.rows "a" 1 Tester).mainFailureRecorded = true ∧
    (rowAt noRunOut.1.rows "a" 1 Tester).mainFailureNoRun = true ∧
    (rowAt noRunOut.1.rows "a" 1 Tester).mainFailureEntry = 0 ∧
    (noRunOut.2.filter (fun e => e.kind == EffectRecordDefect)).map
      (fun e => (e.defect.sourceEntry, e.defect.noRun, e.defect.why)) =
      [(0, true, mergedDefectWords noRunState.issue "a" 1 Tester "a" noRunReport.summary noRunReport.record true)] ∧
    (mergedDefectWords noRunState.issue "a" 1 Tester "a" noRunReport.summary noRunReport.record true).endsWith
      s!"(record {noRunReport.record}, no run of the step was open): {noRunReport.summary}" = true := by
  unfold Rows.Contract Rows.ImplementsAtSteps EntryZeroRuns.EntryZeroCurrent
  decide +kernel

/-- The run started at the step after the no-run failure. -/
def startedRun : Run :=
  { (default : Run) with task := "a", place := 1, role := Tester, claim := "tester", entry := 1, given := true }

/-- The control: the no-run marker suppresses a rejoin while the step still has no run; a run started at that step is
no longer that failure's run, so `mergedFailure` is false there and the rejoin is allowed again. -/
theorem started_run_ends_no_run_marker :
    mergedFailure noRunOut.1 (taskOf noRunOut.1.tasks "a").1 (rowAt noRunOut.1.rows "a" 1 Tester) = true ∧
    mergedFailure { noRunOut.1 with runs := [startedRun] } (taskOf noRunOut.1.tasks "a").1
      (rowAt noRunOut.1.rows "a" 1 Tester) = false := by
  decide +kernel

/-- `OwnMainFailure`'s failure with no commit, which the contract lets a tester's completion name none of. -/
def noCommitReport : Report := { Workflow.Witnesses.OwnMainFailure.failure with commit := "" }
/-- `a` on main by its own pull request, merged at `a2`, its ancestry fact unset. -/
def ownMergedState : State :=
  let s := Workflow.Witnesses.OwnMainFailure.state
  { s with tasks := s.tasks.map fun u =>
    { u with passedHeadOnMain := false, pullState := PullRequestMerged, pullHead := "a2" } }
def noCommitOut : State × List Effect := step Workflow.Witnesses.OwnMainFailure.state (NewReport 200 noCommitReport)
def ownMergedNoCommitOut : State × List Effect := step ownMergedState (NewReport 200 noCommitReport)
def namedCommitOut : State × List Effect :=
  step Workflow.Witnesses.OwnMainFailure.state (NewReport 200 { noCommitReport with commit := "a9" })

/-- F3Check's finding 1 (INFRA-6532 t-g1-f3): a current failure of work on main whose completion names no commit is
taken and stands, and its one defect holds the head of that work on main the state records (`defectHead`): the passed
head its base holds, `a1`, or, with `a` on main by its own pull request, that pull request's head, `a2`. A defect names
a full commit ID (the defects table's check), which the empty commit is not. The control: a completion that names a
commit, `a9`, gives the defect that commit. Before the fix the defect held the empty commit, and `decide` refutes the
first and second heads. -/
theorem no_commit_defect_head :
    Taken Workflow.Witnesses.OwnMainFailure.state noCommitReport ∧
    Current Workflow.Witnesses.OwnMainFailure.state noCommitReport ∧
    Case.late Workflow.Witnesses.OwnMainFailure.state noCommitReport = false ∧
    (noCommitOut.2.filter (fun e => e.kind == EffectRecordDefect)).map (·.defect.head) = ["a1"] ∧
    (taskOf noCommitOut.1.tasks "a").1.«at» = 2 ∧
    Taken ownMergedState noCommitReport ∧
    (ownMergedNoCommitOut.2.filter (fun e => e.kind == EffectRecordDefect)).map (·.defect.head) = ["a2"] ∧
    (namedCommitOut.2.filter (fun e => e.kind == EffectRecordDefect)).map (·.defect.head) = ["a9"] := by
  decide +kernel

/-- `t` of `Witnesses.UnreadReturn.attesterNoRun` (passed, implementing nothing, no run at its place, unreadable), its
step's row holding a no-run mark of a failure of work on main: the input `a` it names on main by its ancestry fact, so
the mark holds (`mergedFailure`). -/
def markedNoRunRow : Row :=
  let t := Workflow.Witnesses.UnreadReturn.tTask
  { (default : Row) with
    task := t.id, place := t.«at», role := stepRole t, completed := 50, verdict := VerdictFail, record := "rec",
    mainFailureRecorded := true, mainFailureNoRun := true, mainFailureEntry := 0, mainFailureAttempt := t.joinAttempt }
/-- `attesterNoRun` with `a` on main by its ancestry fact, and no mark. -/
def aOnMainState : State :=
  let s := Workflow.Witnesses.UnreadReturn.attesterNoRun
  { s with tasks := s.tasks.map fun u => if u.id == "a" then { u with passedHeadOnMain := true } else u }
def markedNoRunState : State := { aOnMainState with rows := [markedNoRunRow] }
def markedNoRunOut : State × List Effect := step markedNoRunState (NewSettle 100)

/-- The settle's last pass rejoins a task it cannot read though its step's row holds a no-run mark: the mark holds no
rejoin there, so the task asks its join, its count of returns raised as without the mark, and the rejoin's new attempt
retires the mark. -/
theorem unread_no_run_mark_rejoins :
    onMain (taskOf markedNoRunState.tasks "a").1 = true ∧
    mergedFailure markedNoRunState (markedNoRunState.tasks.getD 1 default) markedNoRunRow = true ∧
    rejoinsUnread markedNoRunState (markedNoRunState.tasks.getD 1 default) = true ∧
    markedNoRunOut.1.tasks.getD 1 default = (step aOnMainState (NewSettle 100)).1.tasks.getD 1 default ∧
    (markedNoRunOut.1.tasks.getD 1 default).pass = (markedNoRunState.tasks.getD 1 default).pass + 1 ∧
    markedNoRunOut.2.map (·.kind) = [EffectJoin] ∧
    mayRejoinAttester markedNoRunOut.1 (markedNoRunOut.1.tasks.getD 1 default) = true := by
  decide +kernel

/-- `t` of `integration aPull` waiting for its attestation at its tester's place, its join current, its row a failure
naming `a`, marked as recorded for its run and join attempt. -/
def markedWaitRow : Row :=
  { (default : Row) with
    task := "t", place := 1, role := Tester, claim := "LEG-7/tester", commit := "t1", completed := 50,
    verdict := VerdictFail, failedTasks := ["a"], record := "rec-t",
    mainFailureRecorded := true, mainFailureEntry := 1, mainFailureAttempt := 1 }
def markedWaitState (aPull : String) : State :=
  let s := integration aPull
  { s with
    tasks := [s.tasks.getD 0 default, s.tasks.getD 1 default, s.tasks.getD 2 default,
      { s.tasks.getD 3 default with
        wait := WaitAttestation, joinedInputs := [{ key := "a", head := "a1" }, { key := "c", head := "c1" }] }],
    rows := [markedWaitRow] }
def markedWaitOnOut : State × List Effect := step (markedWaitState PullRequestMerged) (NewSettle 100)
def markedWaitOffOut : State × List Effect := step (markedWaitState "") (NewSettle 100)

/-- The mark holds only while every task its failure holds is on main (`mergedFailure`, OnMainRead's red trace): with
`a` on main by its own pull request the mark holds the settle's rejoin and `t` moves on; with `a` off main (its merge
no longer read on main) the same marked failure is one of work not on main, and the settle rejoins `t`. -/
theorem left_main_rejoins :
    onMain (taskOf (markedWaitState PullRequestMerged).tasks "a").1 = true ∧
    onMain (taskOf (markedWaitState "").tasks "a").1 = false ∧
    mayRejoinAttester (markedWaitState PullRequestMerged) ((markedWaitState PullRequestMerged).tasks.getD 3 default) =
      false ∧
    (taskOf markedWaitOnOut.1.tasks "t").1.pass = 0 ∧ (taskOf markedWaitOnOut.1.tasks "t").1.wait ≠ WaitJoin ∧
    mayRejoinAttester (markedWaitState "") ((markedWaitState "").tasks.getD 3 default) = true ∧
    (taskOf markedWaitOffOut.1.tasks "t").1.pass = 1 ∧ (taskOf markedWaitOffOut.1.tasks "t").1.wait = WaitJoin := by
  decide +kernel

/-- `t`: a tester that attests nothing, then its merge, on main only by the ancestry fact of its passed head `t0`, its
join current; its tester fails it at `t1`. -/
def ownLeavesState : State :=
  let s := integration PullRequestMerged
  { s with tasks := [s.tasks.getD 0 default, s.tasks.getD 1 default, s.tasks.getD 2 default,
    { s.tasks.getD 3 default with
      line := [staleStep, { (default : LineStep) with phase := Merging, role := Merger, claim := "LEG-7/merger" }],
      passedHead := "t0", passedHeadOnMain := true,
      joinedInputs := [{ key := "a", head := "a1" }, { key := "c", head := "c1" }] }] }
def ownLeavesOut : State × List Effect := step ownLeavesState (NewReport 200 staleFailure)
def ownLeavesPassOut : State × List Effect := step ownLeavesState (NewReport 200 stalePass)

/-- An own-work failure keeps its mark when the move on clears the task's own ancestry fact (`mergedFailure` reads no
fact of `t` itself): the failure's move, as a pass's, writes `t`'s passed head `t1`, so `t` is no longer on main, and
the gate holds it; the settle in the same step leaves `t` held as it leaves the pass, not rejoined for its own failure. -/
theorem own_leaves_main_control :
    Taken ownLeavesState staleFailure ∧ Current ownLeavesState staleFailure ∧
    Case.late ownLeavesState staleFailure = false ∧
    MergedNeverBack.reportedFailureNames ownLeavesState staleFailure = ["t"] ∧
    onMain (taskOf ownLeavesState.tasks "t").1 = true ∧
    (taskOf ownLeavesOut.1.tasks "t").1.passedHeadOnMain = false ∧
    (taskOf ownLeavesOut.1.tasks "t").1 = (taskOf ownLeavesPassOut.1.tasks "t").1 ∧
    (taskOf ownLeavesOut.1.tasks "t").1.pass = (Case.task ownLeavesState staleFailure).pass ∧
    (taskOf ownLeavesOut.1.tasks "t").1.wait = WaitAttestation ∧
    (rowAt ownLeavesOut.1.rows "t" 1 Tester).mainFailureRecorded = true := by
  decide +kernel

def gateMerge : LineStep := { (default : LineStep) with phase := Merging, role := Merger }
def heldAtGateState : State :=
  let s := Workflow.Witnesses.OwnMainFailure.state
  { s with attests := true, tasks := [
    { s.tasks.getD 0 default with
      line := [Workflow.Witnesses.OwnMainFailure.testStep, gateMerge], wait := WaitAttestation },
    { (default : Task) with id := "z", state := TaskRunning }] }
def heldAtGateOut : State × List Effect := step heldAtGateState (NewReport 200 noRunReport)

/-- A task already waiting at a closed merge gate can take its own on-main failure without an end-step effect. -/
theorem held_failure_has_no_end :
    Rows.Contract heldAtGateState ∧ Taken heldAtGateState noRunReport ∧ Current heldAtGateState noRunReport ∧
    Case.late heldAtGateState noRunReport = false ∧
    namedFailed heldAtGateState (Case.task heldAtGateState noRunReport)
      { Case.row heldAtGateState noRunReport with
        verdict := noRunReport.verdict, failedTasks := noRunReport.failedTasks } = ["a"] ∧
    onMain (Case.task heldAtGateState noRunReport) = true ∧
    (heldAtGateOut.2.filter (fun e => e.kind == EffectEndStep)) = [] := by
  unfold Rows.Contract Rows.ImplementsAtSteps
  decide +kernel

def gateStep : LineStep :=
  { (default : LineStep) with phase := Implementing, role := Implementer, claim := "iu", implements := true }
def gateOpenerRow : Row :=
  { (default : Row) with task := "u", place := 1, role := Implementer, claim := "iu", commit := "h", completed := 50 }
/-- `u` waits for attestation at its last step, its row completed and its join ready; once passed its attestation is
complete. `a` is held at its merge gate, which `u` keeps shut. -/
def gateOpensState : State :=
  let s := Workflow.Witnesses.OwnMainFailure.state
  { s with
    attests := true,
    tasks := [
      { (default : Task) with
        id := "u", line := [gateStep], «at» := 1, state := TaskRunning, wait := WaitAttestation, passedHead := "h",
        joinedHead := "h", joinedInputs := [{ key := "head:u", head := "h" }], readComparedKnown := true },
      { s.tasks.getD 0 default with
        line := [Workflow.Witnesses.OwnMainFailure.testStep, gateMerge], wait := WaitAttestation }],
    runs := s.runs ++
      [{ (default : Run) with task := "u", place := 1, role := Implementer, claim := "iu", entry := 1, given := true }],
    rows := [gateOpenerRow] }
def gateOpensOut : State × List Effect := step gateOpensState (NewReport 200 noRunReport)

/-- `a`'s own on-main failure is taken while `a` is held at its merge gate. The same step's settle moves `u` on and makes
it done, which opens `a`'s gate, and moves `a` on: the end of its failed run stays failed, returning nowhere (R7;
`Faults/HeldFailureEndsPassed` plants the settle that ended it passed). -/
theorem gate_opened_failure_ends_failed :
    Rows.Contract gateOpensState ∧ MergedNeverBack.SortedUniqueRows gateOpensState ∧
    MergedNeverBack.SortedUniqueEvidence gateOpensState ∧ Taken gateOpensState noRunReport ∧
    Current gateOpensState noRunReport ∧ Case.late gateOpensState noRunReport = false ∧
    MergedNeverBack.reportedFailureNames gateOpensState noRunReport = ["a"] ∧
    onMain (taskOf gateOpensState.tasks "a").1 = true ∧
    ((gateOpensOut.2.filter (fun e => e.kind == EffectEndStep && e.step.task == "a")).map
      (fun e => (e.step.place, e.step.result, e.step.returnedTo))) = [(1, ResultFailed, 0)] ∧
    (gateOpensOut.1.tasks.map (fun t => (t.id, t.«at», t.state))) = [("u", 1, TaskDone), ("a", 2, TaskRunning)] := by
  unfold Rows.Contract Rows.ImplementsAtSteps MergedNeverBack.SortedUniqueRows MergedNeverBack.SortedUniqueEvidence
  decide +kernel

/--
info: 'Workflow.Witnesses.MergedFailureEvidence.gate_opened_failure_ends_failed' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms gate_opened_failure_ends_failed

/--
info: 'Workflow.Witnesses.MergedFailureEvidence.duplicate_row_shadows_report' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms duplicate_row_shadows_report
/--
info: 'Workflow.Witnesses.MergedFailureEvidence.duplicate_evidence_shadows_failure' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms duplicate_evidence_shadows_failure
/--
info: 'Workflow.Witnesses.MergedFailureEvidence.missing_source_run_taken' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms missing_source_run_taken
/--
info: 'Workflow.Witnesses.MergedFailureEvidence.started_run_ends_no_run_marker' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms started_run_ends_no_run_marker
/--
info: 'Workflow.Witnesses.MergedFailureEvidence.no_commit_defect_head' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms no_commit_defect_head
/--
info: 'Workflow.Witnesses.MergedFailureEvidence.held_failure_has_no_end' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms held_failure_has_no_end

/--
info: 'Workflow.Witnesses.MergedFailureEvidence.old_later_row_keeps_marker' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms old_later_row_keeps_marker

/--
info: 'Workflow.Witnesses.MergedFailureEvidence.mixed_next_failure_recovers' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms mixed_next_failure_recovers

/--
info: 'Workflow.Witnesses.MergedFailureEvidence.moved_marker_control' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms moved_marker_control

/-- info: 'Workflow.Witnesses.MergedFailureEvidence.stale_join_control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms stale_join_control

/-- info: 'Workflow.Witnesses.MergedFailureEvidence.moved_join_control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms moved_join_control

/-- info: 'Workflow.Witnesses.MergedFailureEvidence.left_main_rejoins' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms left_main_rejoins

/--
info: 'Workflow.Witnesses.MergedFailureEvidence.own_leaves_main_control' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms own_leaves_main_control

/--
info: 'Workflow.Witnesses.MergedFailureEvidence.stale_join_clears_report' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms stale_join_clears_report


/--
info: 'Workflow.Witnesses.MergedFailureEvidence.newer_evidence_kept' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms newer_evidence_kept

/-! ## Probe: a rejoin in the settle's second pass -/

instance (u : Task) : Decidable (Rows.ImplementsAtSteps u) := by unfold Rows.ImplementsAtSteps; infer_instance
instance (s : State) : Decidable (Rows.Contract s) := by unfold Rows.Contract; infer_instance

/-- `e` implements and passed at `e1`, not done. -/
def ePassed : Task :=
  { (default : Task) with
    id := "e", line := implementing "LEG-7/impl-e", «at» := 1, state := TaskPassed, passedHead := "e1",
    joinedHead := "e1", joinedInputs := [{ key := "head:e", head := "e1" }] }

/-- `b` implements nothing, passed at `b1`, and needs `e`; its own join is no longer current (it holds no input). -/
def bStale : Task :=
  { (default : Task) with
    id := "b", line := [gateTestStep], «at» := 1, state := TaskPassed, needs := ["e"], passedHead := "b1" }

/-- `b` of `bStale`, its join current. -/
def bCurrent : Task := { bStale with joinedInputs := [{ key := "e", head := "e1" }] }

/-- `joinedState` with `t` also needing `b`, its join current at the report. -/
def passState (b : Task) : State :=
  let s := integration PullRequestMerged
  let ts := [s.tasks.getD 0 default, b, s.tasks.getD 1 default, s.tasks.getD 2 default, ePassed]
  let t0 := { s.tasks.getD 3 default with
    line := [staleStep], passedHead := "t1", passedHeadOnMain := true, needs := ["a", "b", "c"] }
  { s with tasks := ts ++ [{ t0 with joinedInputs := (joinInputs (ts ++ [t0]) t0).1 }] }

def secondPassState : State := passState bStale
def secondPassOut : State × List Effect := step secondPassState (NewReport 200 staleFailure)
def controlOut : State × List Effect := step (passState bCurrent) (NewReport 200 staleFailure)

/-- The control: with `b`'s join current the settle rejoins nothing, and `t` goes past its step as a pass does. -/
theorem second_pass_control :
    (taskOf controlOut.1.tasks "b").1.state = TaskPassed ∧ (taskOf controlOut.1.tasks "t").1.state = TaskPassed ∧
    (taskOf controlOut.1.tasks "t").1.pass = 0 ∧
    MergedNeverBack.GoesOnAsPass (Case.task (passState bCurrent) staleFailure) (taskOf controlOut.1.tasks "t").1 := by
  decide +kernel

/-- The settle's first pass rejoins `b`; its second pass rejoins `t`, whose join was current at the report and stays
current against the report's tasks. -/
theorem second_pass_facts :
    Rows.Contract secondPassState ∧
    Taken secondPassState staleFailure ∧ Current secondPassState staleFailure ∧
    Case.late secondPassState staleFailure = false ∧
    MergedNeverBack.SortedUniqueRows secondPassState ∧ MergedNeverBack.SortedUniqueEvidence secondPassState ∧
    MergedNeverBack.reportedFailureNames secondPassState staleFailure = ["t"] ∧
    onMain (taskOf secondPassState.tasks "t").1 = true ∧
    implements (Case.task secondPassState staleFailure) = false ∧
    joinedCurrent secondPassState.tasks (Case.task secondPassState staleFailure) = true ∧
    (taskOf secondPassOut.1.tasks "b").1.wait = WaitJoin ∧
    (taskOf secondPassOut.1.tasks "t").1.wait = WaitJoin ∧
    (taskOf secondPassOut.1.tasks "t").1.pass = (Case.task secondPassState staleFailure).pass + 1 ∧
    joinedCurrent secondPassState.tasks (taskOf secondPassOut.1.tasks "t").1 = true := by
  decide +kernel

/-- So R7's clause (c) fails on the copy's step at this state. -/
theorem second_pass_refutes_stands :
    ¬ MergedNeverBack.MergedFailureStands secondPassState (NewReport 200 staleFailure) secondPassOut := by
  intro h
  have h3 := (h (by decide +kernel) (by decide +kernel) (by decide +kernel) (by decide +kernel) (by decide +kernel)
    (by decide +kernel) (by decide +kernel) (by decide +kernel)).2.2.1
  rcases h3 with hg | ⟨-, M, -, hM, hT'⟩
  · revert hg
    decide +kernel
  · have hc : joinedCurrent secondPassState.tasks (MergedNeverBack.rejoinedTask M) = true := by
      rw [← hT']
      decide +kernel
    have hcM : joinedCurrent secondPassState.tasks (MergedNeverBack.rejoinedTask M) =
        joinedCurrent secondPassState.tasks M := rfl
    rw [hcM, hM] at hc
    exact Bool.false_ne_true hc

end Workflow.Witnesses.MergedFailureEvidence
