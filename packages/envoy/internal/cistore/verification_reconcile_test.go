package cistore

import (
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
)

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
	if got := SummaryOf(st, true); !SettlementReady(st) || got.Failed.Count != 0 || !slices.Contains(got.CheckRuns, CheckRunRef{Name: verificationName, ID: 3, Conclusion: "failure", AppID: 5341240}) {
		t.Fatalf("recovered head cannot settle with only ci-ok grouped: %+v", got)
	}
}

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

func TestTheReconcileWriterFirstMarksNoOtherCheck(t *testing.T) {
	conn, cleanup := connectNATS(t)
	t.Cleanup(cleanup)
	store := openStore(t, conn)
	writer := dispatchWriter(t, conn, WithWriterVerificationApps([]string{windowApp}))
	legacy := windowRun(1, "failure", "2026-11-22T00:07:00Z", windowApp)
	order := windowRun(2, "failure", "2026-11-22T00:07:00Z", windowApp)
	order.CheckName = "Legion merge order"
	bot := botRun(3, "failure", "2026-11-22T00:07:00Z", windowApp)
	recordVerificationWriterRuns(t, writer, legacy, order, bot)
	st, _ := recordRunsStored(t, store)
	for _, run := range []contracts.CIObservation{legacy, order, bot} {
		got := st.Checks[run.CheckName]
		if uint64(got.CheckRunID) != run.CheckRunID || got.MergeWindow || got.MergeBot || got.Verification {
			t.Errorf("%s = %+v, want the ordinary run %d", run.CheckName, got, run.CheckRunID)
		}
	}
}

func TestTheReconcileWriterWithNoAppKeepsTodaysBehaviour(t *testing.T) {
	conn, cleanup := connectNATS(t)
	t.Cleanup(cleanup)
	store := openStore(t, conn)
	writer := dispatchWriter(t, conn)
	run := verificationObservation(4, "completed", "failure", "2026-11-22T00:08:00Z", foreignApp)
	recordVerificationWriterRuns(t, writer, run)
	st, _ := recordRunsStored(t, store)
	if got := SummaryOf(st, false).Failed; got.Count != 1 || !slices.Equal(got.Checks, []string{verificationName}) {
		t.Fatalf("without configured Apps, failed checks = %+v, want Dispatch verification", got)
	}
	before := st.Checks[verificationName]
	if before.Verification || before.VerificationUpdatedAt == 0 {
		t.Fatalf("unmarked completion = %+v, want the ordinary result with an update time", before)
	}
	// Turning the setting back on must not write a duplicate or forget the order of this run.
	restored := dispatchWriter(t, conn, WithWriterVerificationApps([]string{foreignApp}))
	if changed, err := restored.RecordRuns(t.Context(), []contracts.CIObservation{run}); err != nil || changed {
		t.Fatalf("replaying the same unmarked run after restoring its App: changed=%t, err=%v", changed, err)
	}
}

func TestAnUndatedFailureReplacesAnUnmarkedVerificationPass(t *testing.T) {
	for _, tc := range []struct {
		name   string
		apps   []string
		legacy bool
	}{
		{"unset", nil, false},
		{"restored", []string{windowApp}, false},
		{"restored_legacy", []string{windowApp}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			conn, cleanup := connectNATS(t)
			t.Cleanup(cleanup)
			store := openStore(t, conn)
			run := verificationObservation(3, "completed", "success", "2026-11-22T00:10:00Z", windowApp)
			ordinary := run
			ordinary.CheckName = "lint"
			ordinary.CheckRunID = 4
			for _, observation := range []contracts.CIObservation{run, ordinary} {
				if err := store.Record(t.Context(), observation); err != nil {
					t.Fatal(err)
				}
			}
			if tc.legacy {
				if _, err := store.update(t.Context(), run.Owner, run.Repo, run.Number, run.SHA, "", func(st *State) bool {
					check := st.Checks[verificationName]
					check.VerificationUpdatedAt = 0
					st.Checks[verificationName] = check
					return true
				}); err != nil {
					t.Fatal(err)
				}
			}
			before, _ := recordRunsStored(t, store)
			writer := dispatchWriter(t, conn, WithWriterVerificationApps(tc.apps))
			run.Conclusion, run.ObservedAt = "failure", ""
			ordinary.Conclusion, ordinary.ObservedAt = "failure", ""
			if _, err := writer.RecordRuns(t.Context(), []contracts.CIObservation{run, ordinary}); err != nil {
				t.Fatal(err)
			}
			after, _ := recordRunsStored(t, store)
			got := after.Checks[verificationName]
			if got.CheckRunID != 3 || got.Verification || got.Conclusion != "failure" || got.ObservedAt != "" ||
				got.VerificationUpdatedAt <= before.Checks[verificationName].VerificationUpdatedAt {
				t.Fatalf("undated unmarked failure was not stored as the new verification result: %+v", got)
			}
			for _, marks := range []bool{false, true} {
				if !slices.Contains(SummaryOf(after, marks).Failed.Checks, verificationName) {
					t.Errorf("unmarked result did not count as a CI failure with readMarks=%t", marks)
				}
			}
			if after.Checks["lint"] != before.Checks["lint"] {
				t.Errorf("ordinary CI replaced its dated pass: %+v", after.Checks["lint"])
			}
		})
	}
}

func recordVerificationWriterRuns(t *testing.T, writer *Writer, runs ...contracts.CIObservation) {
	t.Helper()
	if changed, err := writer.RecordRuns(t.Context(), runs); err != nil || !changed {
		t.Fatalf("record runs: changed %v, error %v", changed, err)
	}
}
