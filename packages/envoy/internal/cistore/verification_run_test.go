package cistore

import (
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logtest"
)

const verificationName = "Dispatch verification"

func verificationObservation(id uint64, status, conclusion, at, app string) contracts.CIObservation {
	run := recordRunsCheck(verificationName, id, status, conclusion, at)
	run.AppID = app
	return run
}

func claimVerificationHead(t *testing.T, options ...Option) *windowHead {
	t.Helper()
	h := claimWindowHead(t, windowApp, options...)
	h.window = windowRun(2, "success", "2026-11-22T00:07:00Z", windowApp)
	if err := h.s.Record(t.Context(), h.window); err != nil {
		t.Fatal(err)
	}
	waitHeadCached(t, func(st State) bool { return st.Checks[h.window.CheckName].Conclusion == "success" }, h.s)
	return h
}

func TestADispatchVerificationRunOfItsAppIsMarked(t *testing.T) {
	for _, app := range []string{windowApp, botApp} {
		t.Run(app, func(t *testing.T) {
			h := claimVerificationHead(t, WithVerificationApps([]string{windowApp, botApp}))
			run := verificationObservation(3, "completed", "failure", "2026-11-22T00:08:00Z", app)
			h.observe(t, run)
			h.answer(t, h.request, h.ciOK, h.window, run)
			if wire := storedChecksWire(t, h.s)[verificationName]; wire["verification"] != true {
				t.Fatalf("stored check = %v, want verification true after the reconciliation write", wire)
			}
			if err := h.s.Record(t.Context(), run); err != nil {
				t.Fatal(err)
			}
			var count int
			for _, line := range logtest.JSONLines(t, h.logs.String()) {
				if line["msg"] != "dispatch verification run marked" {
					continue
				}
				count++
				if line["owner"] != recordRunsOwner || line["repo"] != recordRunsRepo || line["number"] != recordRunsNumber ||
					line["sha"] != recordRunsSHA || line["check_run_id"] != float64(run.CheckRunID) {
					t.Fatalf("mark log does not identify the run: %v", line)
				}
			}
			if count != 1 {
				t.Fatalf("mark log count = %d, want 1", count)
			}
		})
	}
}

func TestADispatchVerificationRunOfAnotherAppIsDropped(t *testing.T) {
	h := claimVerificationHead(t, WithVerificationApps([]string{windowApp}))
	foreign := verificationObservation(4, "completed", "failure", "2026-11-22T00:08:00Z", foreignApp)
	for range 2 {
		if err := h.s.Record(t.Context(), foreign); err != nil {
			t.Fatal(err)
		}
	}
	stored, _ := recordRunsStored(t, h.s)
	if _, ok := stored.Checks[verificationName]; ok {
		t.Fatalf("stored another App's Dispatch verification: %+v", stored.Checks[verificationName])
	}
	h.requireClaimStands(t, h.claimed, h.request, "the foreign run")
	h.answer(t, h.request, h.ciOK, h.window)
	h.pass()
	if got := h.settlement(t); got.Failed.Count != 0 || len(got.FailingChecks) != 0 || slices.ContainsFunc(got.CheckRuns, func(run CheckRunRef) bool { return run.Name == verificationName }) {
		t.Fatalf("foreign run leaked into the settlement: %+v", got)
	}
	var count int
	for _, line := range logtest.JSONLines(t, h.logs.String()) {
		if line["msg"] == "dispatch verification run of another app dropped" {
			count++
		}
	}
	if count != 1 {
		t.Fatalf("drop log count = %d, want 1 for the same run id", count)
	}
}

func TestVerificationRunsRecoveredByDispatchRespectTheAppList(t *testing.T) {
	conn, cleanup := connectNATS(t)
	t.Cleanup(cleanup)
	store := openStore(t, conn)
	writer := dispatchWriter(t, conn, WithWriterVerificationApps([]string{windowApp, botApp}))
	ci := recordRunsCheck("ci-ok", 1, "completed", "success", "2026-11-22T00:05:00Z")
	foreign := verificationObservation(4, "completed", "failure", "2026-11-22T00:08:00Z", foreignApp)
	if changed, err := writer.RecordRuns(t.Context(), []contracts.CIObservation{ci, foreign}); err != nil || !changed {
		t.Fatalf("recover regular CI and a foreign run: changed %v, error %v", changed, err)
	}
	if _, held := storedChecksWire(t, store)[verificationName]; held {
		t.Fatal("recovery stored the wrong App's run")
	}
	trusted := verificationObservation(3, "completed", "failure", "2026-11-22T00:07:00Z", botApp)
	if changed, err := writer.RecordRuns(t.Context(), []contracts.CIObservation{foreign, trusted}); err != nil || !changed {
		t.Fatalf("recover trusted and foreign runs: changed %v, error %v", changed, err)
	}
	st, _ := recordRunsStored(t, store)
	if got := st.Checks[verificationName]; !got.Verification || uint64(got.CheckRunID) != trusted.CheckRunID {
		t.Fatalf("recovered verification = %+v, want the marked trusted run", got)
	}
	if got := SummaryOf(st); !SettlementReady(st) || got.Failed.Count != 0 || !slices.Contains(got.CheckRuns, CheckRunRef{Name: verificationName, ID: 3, Conclusion: "failure", AppID: 5341240}) {
		t.Fatalf("recovered head cannot settle with only ci-ok grouped: %+v", got)
	}
}

func TestALegionMergeOrderRunOfTheWindowsAppIsMarked(t *testing.T) {
	h := claimVerificationHead(t)
	h.answer(t, h.request, h.ciOK, h.window)
	h.pass()
	run := windowRun(3, "failure", "2026-11-22T00:08:00Z", windowApp)
	run.CheckName = "Legion merge order"
	h.observe(t, run)
	stored, _ := recordRunsStored(t, h.s)
	if check := stored.Checks[run.CheckName]; !check.MergeWindow || stored.Hash() != h.claimed.Hash() {
		t.Fatalf("new window run = %+v under hash %q, want marked with hash %q", check, stored.Hash(), h.claimed.Hash())
	}
	h.pass()
	if got := h.pub.count(); got != 2 {
		t.Fatalf("settlements = %d, want 2 after the new window run", got)
	}
	if got := h.settlement(t); got.Failed.Count != 0 || len(got.FailingChecks) != 0 || !slices.Contains(got.CheckRuns, CheckRunRef{Name: run.CheckName, ID: run.CheckRunID, Conclusion: "failure", AppID: 5341305}) {
		t.Fatalf("the window's hold should be visible as a run but not a CI failure: %+v", got)
	}
}

func TestAMarkedVerificationRunLeavesTheSnapshotAlone(t *testing.T) {
	h := claimVerificationHead(t, WithVerificationApps([]string{windowApp}))
	run := verificationObservation(3, "in_progress", "", "2026-11-22T00:08:00Z", windowApp)
	h.observe(t, run)
	stored, _ := recordRunsStored(t, h.s)
	if after, before := stored.Hash(), h.claimed.Hash(); after != before {
		t.Fatalf("snapshot after verification run = %q, want unchanged %q", after, before)
	}
	h.requireClaimStands(t, h.claimed, h.request, "a running verification check")
	h.answer(t, h.request, h.ciOK, h.window, run)
	h.pass()
	if got := h.pub.count(); got != 1 {
		t.Fatalf("settlements with the verification run still running = %d, want 1", got)
	}
}

func TestAMarkedVerificationFailureIsInNoGroup(t *testing.T) {
	h := claimVerificationHead(t, WithVerificationApps([]string{windowApp}))
	run := verificationObservation(3, "completed", "failure", "2026-11-22T00:08:00Z", windowApp)
	h.observe(t, run)
	stored, _ := recordRunsStored(t, h.s)
	got := SummaryOf(stored)
	if !slices.Contains(got.CheckRuns, CheckRunRef{Name: verificationName, ID: 3, Conclusion: "failure", AppID: 5341305}) {
		t.Fatalf("check runs = %+v, want the failed verification run visible", got.CheckRuns)
	}
	if got.Failed.Count != 0 || len(got.FailingChecks) != 0 {
		t.Fatalf("verification failure entered a failed group: %+v, %+v", got.Failed, got.FailingChecks)
	}
	if got.Passed.Count != 2 || !slices.Equal(got.Passed.Checks, []string{"ci-ok", "merge-window"}) || got.Running.Count+got.Queued.Count+got.Cancelled.Count+got.Skipped.Count != 0 {
		t.Fatalf("only ci-ok and the legacy window run should be grouped: %+v", got)
	}
}

func TestAMarkedVerificationRunSettlesASettledHeadAgain(t *testing.T) {
	h := claimVerificationHead(t, WithVerificationApps([]string{windowApp}))
	h.answer(t, h.request, h.ciOK, h.window)
	h.pass()
	settled, _ := recordRunsStored(t, h.s)
	h.observe(t, verificationObservation(3, "completed", "success", "2026-11-22T00:08:00Z", windowApp))
	requireVerificationResettlement(t, h, settled, "success")
}

func TestAConclusionUpdateOfAMarkedVerificationRunSettlesAgain(t *testing.T) {
	h := claimVerificationHead(t, WithVerificationApps([]string{windowApp}))
	run := verificationObservation(3, "completed", "success", "2026-11-22T00:07:00Z", windowApp)
	h.observe(t, run)
	h.answer(t, h.request, h.ciOK, h.window, run)
	h.pass()
	settled, _ := recordRunsStored(t, h.s)
	// GitHub can keep completed_at when a completed check run's conclusion is patched.
	run.Conclusion = "failure"
	if err := h.s.Record(t.Context(), run); err != nil {
		t.Fatal(err)
	}
	waitHeadCached(t, func(st State) bool { return st.Checks[verificationName].Conclusion == "failure" }, h.s)
	requireVerificationResettlement(t, h, settled, "failure")
	if err := h.s.Record(t.Context(), run); err != nil {
		t.Fatal(err)
	}
	h.pass()
	if got := h.pub.count(); got != 2 {
		t.Fatalf("duplicate conclusion published %d settlements, want still 2", got)
	}
}

func requireVerificationResettlement(t *testing.T, h *windowHead, before State, conclusion string) {
	t.Helper()
	if !before.SettledEmitted || before.SettledHash == "" || h.pub.count() != 1 {
		t.Fatalf("head was not verified and settled once: %+v, %d settlements", before, h.pub.count())
	}
	h.pass()
	if got := h.pub.count(); got != 2 {
		t.Fatalf("settlements = %d, want 2 after the verification run", got)
	}
	if revision, held := heldRequest(t, h.s); held {
		t.Fatalf("verification run wrote a verify request at %d, want none", revision)
	}
	after, _ := recordRunsStored(t, h.s)
	if !after.SettledEmitted || after.Generation <= before.Generation || after.SettledHash != before.SettledHash {
		t.Fatalf("verification run moved the verified snapshot: generation %d -> %d, hash %q -> %q", before.Generation, after.Generation, before.SettledHash, after.SettledHash)
	}
	if got := h.settlement(t); !slices.Contains(got.CheckRuns, CheckRunRef{Name: verificationName, ID: 3, Conclusion: conclusion, AppID: 5341305}) || got.Failed.Count != 0 {
		t.Fatalf("new settlement does not show the verification conclusion without CI failure: %+v", got)
	}
}

func TestAnUnmarkedVerificationRunCountsAsAnyRun(t *testing.T) {
	for _, row := range []struct {
		name  string
		apps  []string
		fails []string
	}{
		{"unset", nil, []string{verificationName}},
		{"configured", []string{windowApp}, nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			h := claimVerificationHead(t, WithVerificationApps(row.apps))
			run := verificationObservation(3, "completed", "failure", "2026-11-22T00:08:00Z", foreignApp)
			if err := h.s.Record(t.Context(), run); err != nil {
				t.Fatal(err)
			}
			stored, _ := recordRunsStored(t, h.s)
			if got := SummaryOf(stored).Failed; got.Count != len(row.fails) || !slices.Equal(got.Checks, row.fails) {
				t.Fatalf("failed checks = %+v, want %v", got, row.fails)
			}
		})
	}
}
