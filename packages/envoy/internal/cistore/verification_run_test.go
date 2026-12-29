package cistore

import (
	"slices"
	"testing"

	"github.com/sjawhar/envoy/checknames"
	"github.com/sjawhar/envoy/internal/contracts"
)

// INFRA-4843 t-v-record-mark: the listener's CI record marks Dispatch's own check runs, which never
// hold, re-arm as the window's run does, and never redden a settlement (spec R23, R25b, R32, R40).

const verificationName = checknames.DispatchVerificationCheck

func verificationObservation(id uint64, status, conclusion, at, app string) contracts.CIObservation {
	run := recordRunsCheck(verificationName, id, status, conclusion, at)
	run.AppID = app
	return run
}

func recordVerificationWriterRuns(t *testing.T, writer *Writer, runs ...contracts.CIObservation) {
	t.Helper()
	if changed, err := writer.RecordRuns(t.Context(), runs); err != nil || !changed {
		t.Fatalf("record runs: changed %v, error %v", changed, err)
	}
}

// A Dispatch verification run of a configured App is stored with Verification true.
func TestADispatchVerificationRunOfItsAppIsMarked(t *testing.T) {
	conn, cleanup := connectNATS(t)
	t.Cleanup(cleanup)
	store := openStore(t, conn, WithVerificationApps([]string{windowApp}))
	if err := store.Record(t.Context(), verificationObservation(3, "completed", "failure", "2026-11-22T00:06:00Z", windowApp)); err != nil {
		t.Fatal(err)
	}
	st, _ := recordRunsStored(t, store)
	if got := st.Checks[verificationName]; got.CheckRunID != 3 || !got.Verification {
		t.Fatalf("stored run = %+v, want run 3 marked Verification", got)
	}
}

// The same name from another App leaves no check_runs entry and no failure.
func TestADispatchVerificationRunOfAnotherAppIsDropped(t *testing.T) {
	conn, cleanup := connectNATS(t)
	t.Cleanup(cleanup)
	store := openStore(t, conn, WithVerificationApps([]string{windowApp}))
	ciOK := recordRunsCheck("ci-ok", 1, "completed", "success", "2026-11-22T00:05:00Z")
	foreign := verificationObservation(4, "completed", "failure", "2026-11-22T00:06:00Z", foreignApp)
	for _, observation := range []contracts.CIObservation{ciOK, foreign} {
		if err := store.Record(t.Context(), observation); err != nil {
			t.Fatal(err)
		}
	}
	st, _ := recordRunsStored(t, store)
	if _, held := st.Checks[verificationName]; held || len(st.ChecksByApp[verificationName]) != 0 {
		t.Fatalf("checks = %+v, by App %+v; want no Dispatch verification run of another App", st.Checks, st.ChecksByApp)
	}
	if sum := SummaryOf(st, true); sum.Failed.Count != 0 {
		t.Fatalf("summary failed = %+v, want no failure", sum.Failed)
	}
}

// A run named Legion merge order of the window's App counts as the window's run (spec R40 step 1).
func TestALegionMergeOrderRunOfTheWindowsAppIsMarked(t *testing.T) {
	conn, cleanup := connectNATS(t)
	t.Cleanup(cleanup)
	store := openStore(t, conn, WithMergeWindowApp(windowApp))
	order := windowRun(5, "failure", "2026-11-22T00:06:00Z", windowApp)
	order.CheckName = checknames.MergeOrderCheck
	if err := store.Record(t.Context(), order); err != nil {
		t.Fatal(err)
	}
	st, _ := recordRunsStored(t, store)
	if got := st.Checks[checknames.MergeOrderCheck]; got.CheckRunID != 5 || !got.MergeWindow {
		t.Fatalf("stored run = %+v, want run 5 marked MergeWindow", got)
	}
}

// The summary of a head with ci-ok passed and a marked failed run lists the run in check_runs with
// conclusion failure, and has no failure and no failing check.
func TestAMarkedVerificationFailureIsInNoGroup(t *testing.T) {
	conn, cleanup := connectNATS(t)
	t.Cleanup(cleanup)
	store := openStore(t, conn, WithVerificationApps([]string{windowApp}))
	ciOK := recordRunsCheck("ci-ok", 1, "completed", "success", "2026-11-22T00:05:00Z")
	marked := verificationObservation(2, "completed", "failure", "2026-11-22T00:06:00Z", windowApp)
	for _, observation := range []contracts.CIObservation{ciOK, marked} {
		if err := store.Record(t.Context(), observation); err != nil {
			t.Fatal(err)
		}
	}
	st, _ := recordRunsStored(t, store)
	sum := SummaryOf(st, true)
	if sum.Failed.Count != 0 || len(sum.FailingChecks) != 0 {
		t.Fatalf("failed = %+v, failing = %+v; want none", sum.Failed, sum.FailingChecks)
	}
	if !slices.ContainsFunc(sum.CheckRuns, func(run CheckRunRef) bool {
		return run.Name == verificationName && run.ID == 2 && run.Conclusion == "failure"
	}) {
		t.Fatalf("check runs = %+v, want the marked run 2 with conclusion failure", sum.CheckRuns)
	}
}

// With no App named, a failed Dispatch verification run is ordinary CI: its failure is in Failed.
func TestAnUnmarkedVerificationRunCountsAsAnyRun(t *testing.T) {
	conn, cleanup := connectNATS(t)
	t.Cleanup(cleanup)
	store := openStore(t, conn)
	if err := store.Record(t.Context(), verificationObservation(2, "completed", "failure", "2026-11-22T00:06:00Z", windowApp)); err != nil {
		t.Fatal(err)
	}
	st, _ := recordRunsStored(t, store)
	if got := st.Checks[verificationName]; got.Verification {
		t.Fatalf("stored run = %+v, want it unmarked", got)
	}
	if sum := SummaryOf(st, false); sum.Failed.Count != 1 || !slices.Equal(sum.Failed.Checks, []string{verificationName}) {
		t.Fatalf("failed = %+v, want Dispatch verification", sum.Failed)
	}
}

// A store with the App named records a marked failed run beside ci-ok passed; the summary of a
// caller that names the App has no failure, and that of a caller that names none lists the run in
// Failed (the rollback's safeguard). The plan's TestAMarkedRunIsOrdinaryCIOnceTheAppIsUnset adds the
// re-arm at start (Store.RearmMarkReads) on top of this.
func TestASummaryReadsAMarkOnlyWhenItsCallerNamesTheApp(t *testing.T) {
	conn, cleanup := connectNATS(t)
	t.Cleanup(cleanup)
	configured := openStore(t, conn, WithVerificationApps([]string{windowApp}))
	ciOK := recordRunsCheck("ci-ok", 1, "completed", "success", "2026-11-22T00:05:00Z")
	marked := verificationObservation(2, "completed", "failure", "2026-11-22T00:06:00Z", windowApp)
	for _, observation := range []contracts.CIObservation{ciOK, marked} {
		if err := configured.Record(t.Context(), observation); err != nil {
			t.Fatal(err)
		}
	}
	st, _ := recordRunsStored(t, configured)
	if got := st.Checks[verificationName]; !got.Verification {
		t.Fatalf("stored run = %+v, want it marked", got)
	}
	if sum := SummaryOf(st, true); sum.Failed.Count != 0 {
		t.Fatalf("configured summary failed = %+v, want none", sum.Failed)
	}
	if sum := SummaryOf(st, false); sum.Failed.Count != 1 || !slices.Contains(sum.FailedChecks(), verificationName) {
		t.Fatalf("summary with the App unset failed = %+v, want Dispatch verification", sum.Failed)
	}
}

// The reconcile writer drops a Dispatch verification run of an App it does not name.
func TestTheReconcileWriterDropsAVerificationRunOfAnotherApp(t *testing.T) {
	conn, cleanup := connectNATS(t)
	t.Cleanup(cleanup)
	store := openStore(t, conn)
	writer := dispatchWriter(t, conn, WithWriterVerificationApps([]string{windowApp}))
	ci := recordRunsCheck("ci-ok", 1, "completed", "success", "2026-11-22T00:05:00Z")
	foreign := verificationObservation(4, "completed", "failure", "2026-11-22T00:08:00Z", foreignApp)
	recordVerificationWriterRuns(t, writer, ci, foreign)
	st, _ := recordRunsStored(t, store)
	if _, held := st.Checks[verificationName]; held || st.Checks["ci-ok"].CheckRunID != 1 {
		t.Fatalf("recovered checks = %+v, want ci-ok and no verification run from the other App", st.Checks)
	}
}

// The reconcile writer first-marks a new Dispatch verification run of an App it names.
func TestTheReconcileWriterMarksANewVerificationRunOfItsApp(t *testing.T) {
	conn, cleanup := connectNATS(t)
	t.Cleanup(cleanup)
	store := openStore(t, conn)
	writer := dispatchWriter(t, conn, WithWriterVerificationApps([]string{windowApp, botApp}))
	ci := recordRunsCheck("ci-ok", 1, "completed", "success", "2026-11-22T00:05:00Z")
	trusted := verificationObservation(3, "completed", "failure", "2026-11-22T00:07:00Z", botApp)
	recordVerificationWriterRuns(t, writer, ci, trusted)
	st, _ := recordRunsStored(t, store)
	if got := st.Checks[verificationName]; !got.Verification || uint64(got.CheckRunID) != trusted.CheckRunID {
		t.Fatalf("recovered verification = %+v, want the marked trusted run", got)
	}
}

// On a write of the same CheckRunID the reconcile writer keeps the stored mark, whatever it names.
func TestTheReconcileWriterKeepsTheMarkOnASameIDWrite(t *testing.T) {
	for _, row := range []struct {
		name                     string
		listenerApps, writerApps []string
		marked                   bool
	}{
		{name: "configured writer", listenerApps: []string{windowApp}, writerApps: []string{windowApp}, marked: true},
		{name: "unconfigured writer", listenerApps: []string{windowApp}, marked: true},
		{name: "previously unmarked", writerApps: []string{windowApp}},
	} {
		t.Run(row.name, func(t *testing.T) {
			conn, cleanup := connectNATS(t)
			t.Cleanup(cleanup)
			store := openStore(t, conn, WithVerificationApps(row.listenerApps))
			writer := dispatchWriter(t, conn, WithWriterVerificationApps(row.writerApps))
			run := verificationObservation(3, "completed", "success", "2026-11-22T00:07:00Z", windowApp)
			if err := store.Record(t.Context(), run); err != nil {
				t.Fatal(err)
			}
			run.Conclusion = "failure"
			recordVerificationWriterRuns(t, writer, run)
			st, _ := recordRunsStored(t, store)
			if got := st.Checks[verificationName]; got.Verification != row.marked || got.Conclusion != "failure" || got.CheckRunID != 3 {
				t.Fatalf("updated check = %+v, want run 3 with conclusion failure and mark %v", got, row.marked)
			}
		})
	}
}

// The reconcile writer first-marks no other check: a new merge-window, Legion merge order or
// merge-bot run it records stays unmarked.
func TestTheReconcileWriterFirstMarksNoOtherCheck(t *testing.T) {
	conn, cleanup := connectNATS(t)
	t.Cleanup(cleanup)
	store := openStore(t, conn)
	writer := dispatchWriter(t, conn, WithWriterVerificationApps([]string{windowApp}))
	legacy := windowRun(1, "failure", "2026-11-22T00:07:00Z", windowApp)
	order := windowRun(2, "failure", "2026-11-22T00:07:00Z", windowApp)
	order.CheckName = checknames.MergeOrderCheck
	bot := botRun(3, "failure", "2026-11-22T00:07:00Z", windowApp)
	recordVerificationWriterRuns(t, writer, legacy, order, bot)
	st, _ := recordRunsStored(t, store)
	for _, run := range []contracts.CIObservation{legacy, order, bot} {
		got := st.Checks[run.CheckName]
		if uint64(got.CheckRunID) != run.CheckRunID || got.MergeWindow || got.MergeBot || got.Verification {
			t.Errorf("%s = %+v, want the ordinary run %d", run.CheckName, got, run.CheckRunID)
		}
	}
	// The control of this test: a Dispatch verification run of the named App is marked, so the
	// writer was configured and the absence of a mark above is the rule, not an unconfigured writer.
	recordVerificationWriterRuns(t, writer, verificationObservation(4, "completed", "success", "2026-11-22T00:08:00Z", windowApp))
	st, _ = recordRunsStored(t, store)
	if got := st.Checks[verificationName]; !got.Verification {
		t.Fatalf("Dispatch verification = %+v, want it marked", got)
	}
}

// With no App named the reconcile writer does what it did before: a failed run of the name is
// ordinary CI.
func TestTheReconcileWriterWithNoAppKeepsTodaysBehaviour(t *testing.T) {
	conn, cleanup := connectNATS(t)
	t.Cleanup(cleanup)
	store := openStore(t, conn)
	writer := dispatchWriter(t, conn)
	run := verificationObservation(4, "completed", "failure", "2026-11-22T00:08:00Z", foreignApp)
	recordVerificationWriterRuns(t, writer, run)
	st, _ := recordRunsStored(t, store)
	if got := st.Checks[verificationName]; got.Verification || got.CheckRunID != 4 {
		t.Fatalf("stored run = %+v, want the ordinary run 4", got)
	}
	if got := SummaryOf(st, false).Failed; got.Count != 1 || !slices.Equal(got.Checks, []string{verificationName}) {
		t.Fatalf("without configured Apps, failed checks = %+v, want Dispatch verification", got)
	}
}
