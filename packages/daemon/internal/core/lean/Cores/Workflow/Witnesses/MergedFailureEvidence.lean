import Cores.Workflow.Witnesses.Main9982
import Cores.Workflow.ProofsBase
import Cores.Workflow.Rows.Inputs
import Cores.Workflow.Witnesses.OwnMainFailure
import Cores.Workflow.MergedNeverBack
import Cores.Workflow.EntryZeroRuns

/-!
# Witnesses and controls of `MergedFailureStands` (R7)

Each theorem kernel-checks one trace of the copy's `step`. Controls of the guarantee's clauses: `newer_evidence_kept`
(newer evidence is kept, as `putAttestation` keeps it), `stale_join_control`, `moved_marker_control`,
`old_later_row_keeps_marker` and `mixed_next_failure_recovers` (the defect marker's life), `missing_source_run_taken` and
`started_run_ends_no_run_marker` (the no-run case), `held_failure_has_no_end` (a task already held at its gate emits no
second end). `stale_join_clears_report` is the planted rejoin's fault. Witnesses of excluded premises:
`duplicate_row_shadows_report` and `duplicate_evidence_shadows_failure` (the loader's sorted, unique rows and
evidence). `other_place_report_cleared` and `custom_place_report_cleared` are open counterexamples to clause (a) where
a report of a later place is judged current at an earlier one.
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

def staleState : State :=
  let s := integration PullRequestMerged
  { s with tasks := [s.tasks.getD 0 default, s.tasks.getD 1 default, s.tasks.getD 2 default,
    { s.tasks.getD 3 default with
      line := [staleStep], passedHead := "t1", passedHeadOnMain := true }] }

def staleFailure : Report := { tFails with failedTasks := [], read := default }
def staleOut : State × List Effect := step staleState (NewReport 200 staleFailure)

/-- The old settle's fault: it rejoins the attester despite its recorded current failure. -/
def staleFaultOut : State × List Effect :=
  let st := rejoinAttester { s := staleOut.1, effects := staleOut.2, «at» := 200 }
    (taskIndex staleOut.1.tasks "t").1
  (st.s, st.effects)

/-- The planted rejoin clears the recorded report even though its failure and defect stand. -/
theorem stale_join_clears_report :
    Taken staleState staleFailure ∧ Current staleState staleFailure ∧ Case.late staleState staleFailure = false ∧
    namedFailed staleState (Case.task staleState staleFailure)
      { Case.row staleState staleFailure with
        verdict := staleFailure.verdict, failedTasks := staleFailure.failedTasks } = ["t"] ∧
    onMain (Case.task staleState staleFailure) = true ∧
    (staleFaultOut.2.filter (fun e => e.kind == EffectRecordDefect)).map (fun e => e.defect.task) = ["t"] ∧
    (rowAt staleFaultOut.1.rows "t" 1 Tester).verdict = VerdictFail ∧
    (rowAt staleFaultOut.1.rows "t" 1 Tester).record = "" ∧
    (rowAt staleFaultOut.1.rows "t" 1 Tester).report = "" ∧
    (taskOf staleFaultOut.1.tasks "t").1.wait = WaitJoin ∧
    (taskOf staleFaultOut.1.tasks "t").1.pass = (Case.task staleState staleFailure).pass + 1 := by
  decide +kernel

/-- The copy keeps the failure, its report and the task's return count; it records a current-run marker. -/
theorem stale_join_control :
    (rowAt staleOut.1.rows "t" 1 Tester).verdict = VerdictFail ∧
    (rowAt staleOut.1.rows "t" 1 Tester).record = staleFailure.record ∧
    (rowAt staleOut.1.rows "t" 1 Tester).report = staleFailure.body ∧
    (rowAt staleOut.1.rows "t" 1 Tester).mainFailureRecorded = true ∧
    (taskOf staleOut.1.tasks "t").1.pass = (Case.task staleState staleFailure).pass ∧
    mayRejoinAttester staleOut.1 (taskOf staleOut.1.tasks "t").1 = false := by
  decide +kernel

def nextStep : LineStep :=
  { (default : LineStep) with phase := StepPhase, role := "next", claim := "next-agent", type := TypeTesting }

def movedState : State :=
  { staleState with tasks := [staleState.tasks.getD 0 default, staleState.tasks.getD 1 default,
    staleState.tasks.getD 2 default, { staleState.tasks.getD 3 default with line := [staleStep, nextStep] }] }

def movedOut : State × List Effect := step movedState (NewReport 200 staleFailure)
def movedTask : Task := (taskOf movedOut.1.tasks "t").1
def laterRow : Row := { (default : Row) with task := "t", place := 2, role := "next", completed := 201 }

/-- The marker follows the task past the failed step; a completed row at another place does not supersede it. -/
theorem moved_marker_control :
    movedTask.«at» = 2 ∧ movedTask.pass = (Case.task movedState staleFailure).pass ∧
    mayRejoinAttester movedOut.1 movedTask = false ∧
    mayRejoinAttester { movedOut.1 with rows := movedOut.1.rows ++ [laterRow] } movedTask = false := by
  decide +kernel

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

def nextAttestingStep : LineStep := { nextStep with attests := true }
def mixedState : State :=
  { staleState with tasks := [staleState.tasks.getD 0 default, staleState.tasks.getD 1 default,
    staleState.tasks.getD 2 default, { staleState.tasks.getD 3 default with line := [staleStep, nextAttestingStep] }] }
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


/-- A later failure returns an unmerged input; after its fix the attester rejoins, rather than being held by an
earlier defect marker. -/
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

def otherTester : LineStep :=
  { (default : LineStep) with phase := Testing, role := "other", claim := "other-worker", type := TypeTesting }
def otherPlaceState : State :=
  let s := Workflow.Witnesses.OwnMainFailure.state
  { s with
    tasks := [{ s.tasks.getD 0 default with line := [otherTester, Workflow.Witnesses.OwnMainFailure.testStep] }],
    runs := [{ (default : Run) with task := "a", place := 2, role := Tester, claim := "tester", entry := 1, given := true }] }
def otherPlaceOut : State × List Effect := step otherPlaceState (NewReport 200 noRunReport)

/-- Two places with the same phase let a report of the later place be judged current at the earlier one; entering the
later place then clears the report it just wrote. -/
theorem other_place_report_cleared :
    Rows.Contract otherPlaceState ∧ MergedNeverBack.SortedUniqueRows otherPlaceState ∧
    MergedNeverBack.SortedUniqueEvidence otherPlaceState ∧ Taken otherPlaceState noRunReport ∧
    Current otherPlaceState noRunReport ∧ Case.late otherPlaceState noRunReport = false ∧
    namedFailed otherPlaceState (Case.task otherPlaceState noRunReport)
      { Case.row otherPlaceState noRunReport with
        verdict := noRunReport.verdict, failedTasks := noRunReport.failedTasks } = ["a"] ∧
    onMain (Case.task otherPlaceState noRunReport) = true ∧
    (otherPlaceOut.2.filter (fun e => e.kind == EffectRecordDefect)).map (fun e => e.defect.task) = ["a"] ∧
    (rowAt otherPlaceOut.1.rows "a" 2 Tester).record = "" := by
  unfold Rows.Contract Rows.ImplementsAtSteps MergedNeverBack.SortedUniqueRows MergedNeverBack.SortedUniqueEvidence
  decide +kernel

/--
info: 'Workflow.Witnesses.MergedFailureEvidence.other_place_report_cleared' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms other_place_report_cleared

def customOther : LineStep :=
  { (default : LineStep) with phase := StepPhase, role := "other", claim := "other-worker", type := TypeTesting }
def customNext : LineStep :=
  { (default : LineStep) with phase := StepPhase, role := "next", claim := "next-agent", type := TypeTesting }
def customNextOther : LineStep := { customNext with claim := "z-next" }
def customPlaceState : State :=
  let s := Workflow.Witnesses.OwnMainFailure.state
  { s with
    tasks := [{ s.tasks.getD 0 default with line := [customOther, customNext] },
      { (default : Task) with id := "z", line := [customNextOther], «at» := 1, state := TaskRunning }],
    runs := [{ (default : Run) with
      task := "a", place := 2, role := "next", claim := "next-agent", entry := 1, phase := StepPhase, given := true }] }
def customPlaceReport : Report :=
  { noRunReport with role := "next", claim := "next-agent", body := "" }
def customPlaceOut : State × List Effect := step customPlaceState (NewReport 200 customPlaceReport)

/-- A second running task can make the later custom role appear current while the reporting task is at another place. -/
theorem custom_place_report_cleared :
    Rows.Contract customPlaceState ∧ MergedNeverBack.SortedUniqueRows customPlaceState ∧
    MergedNeverBack.SortedUniqueEvidence customPlaceState ∧ Taken customPlaceState customPlaceReport ∧
    Current customPlaceState customPlaceReport ∧ Case.late customPlaceState customPlaceReport = false ∧
    namedFailed customPlaceState (Case.task customPlaceState customPlaceReport)
      { Case.row customPlaceState customPlaceReport with
        verdict := customPlaceReport.verdict, failedTasks := customPlaceReport.failedTasks } = ["a"] ∧
    onMain (Case.task customPlaceState customPlaceReport) = true ∧
    (customPlaceOut.2.filter (fun e => e.kind == EffectRecordDefect)).map (fun e => e.defect.task) = ["a"] ∧
    (rowAt customPlaceOut.1.rows "a" 2 "next").record = "" := by
  unfold Rows.Contract Rows.ImplementsAtSteps MergedNeverBack.SortedUniqueRows MergedNeverBack.SortedUniqueEvidence
  decide +kernel

/--
info: 'Workflow.Witnesses.MergedFailureEvidence.custom_place_report_cleared' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms custom_place_report_cleared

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

end Workflow.Witnesses.MergedFailureEvidence
