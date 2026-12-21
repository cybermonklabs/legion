package api

import (
	"context"
	"slices"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/dispatch/cireports"
	"github.com/sjawhar/envoy/internal/dispatch/citarget"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// countedCIRecords is the settler's reader of the CI record, counting each head it is asked for.
type countedCIRecords struct {
	inner delivery.CIRecords
	reads atomic.Int64
}

func (c *countedCIRecords) Head(ctx context.Context, owner, repo, number, sha string) (cistore.State, bool, error) {
	c.reads.Add(1)
	return c.inner.Head(ctx, owner, repo, number, sha)
}

// TestTargetCheckStatesFollowStoredReports: ACME-1's check t1 names a Bazel target, and #70, #71
// and #72 are open at H1, H2 and H3. With nothing stored, each head stores (no, no_result,
// target_no_result). A pass stored at H1 marks the issue, and the settle that mark runs stores
// (yes, "", target_pass) there; a newer failing report stores (no, fail, target_fail); a
// non-selection at H2 stores (yes, "", target_not_selected). The settler never reads the CI record
// for t1.
func TestTargetCheckStatesFollowStoredReports(t *testing.T) {
	// Not parallel: pmdoc.CreateStagedForTest sets the process-wide permission to create staged elements.
	restore := pmdoc.CreateStagedForTest()
	defer restore()
	rig := newCheckStatesRig(t, checkStatesBlock("t1", `ci_target="`+targetLabel+`" negative_control="Fail the target."`, "CI's reports of the target prove the server."))
	counted := &countedCIRecords{inner: rig.settler.ciRecords}
	rig.settler.ciRecords = counted
	heads := map[int]string{70: eachHeadH1, 71: eachHeadH2, 72: eachHeadH3}
	for number, head := range heads {
		writeHead(t, rig.database, ciJobRepository, number, head, "open", rig.issue)
	}
	settleOwed(t, rig)
	want := func(head string, state publishedState) {
		t.Helper()
		row, held := publishedRow(t, rig.database, rig.issue, ciJobRepository, head, "t1")
		if !held || row.state != state.state || row.reason != state.reason || row.ciCase != state.ciCase {
			t.Fatalf("t1 at %.6s holds %+v (held %t), want %+v", head, row, held, state)
		}
	}
	noResult := publishedState{state: "no", reason: "no_result", ciCase: "target_no_result"}
	for _, head := range heads {
		want(head, noResult)
	}
	// appendAndSettle stores a report through store, which marks the issue in its own
	// transaction, and settles that mark alone: no mark was due before it.
	appendAndSettle := func(store func() error) {
		t.Helper()
		if due := dueCheckStateMarks(t, rig.database); due != 0 {
			t.Fatalf("%d marks were due before the report", due)
		}
		if err := store(); err != nil {
			t.Fatalf("store the report: %v", err)
		}
		if due := dueCheckStateMarks(t, rig.database); due == 0 {
			t.Fatal("storing the report marked nothing")
		}
		settleOwed(t, rig)
	}
	report := func(checkRun int64, status string) citarget.Report {
		stored := targetReport(eachHeadH1, "tests", checkRun, status, "executed")
		stored.Repository = ciJobRepository
		return stored
	}
	appendAndSettle(func() error {
		_, err := cireports.AppendTarget(t.Context(), rig.database.Pool, ciJobProject, report(10, "PASSED"))
		return err
	})
	want(eachHeadH1, publishedState{state: "yes", reason: "", ciCase: "target_pass"})
	appendAndSettle(func() error {
		_, err := cireports.AppendTarget(t.Context(), rig.database.Pool, ciJobProject, report(11, "FAILED"))
		return err
	})
	want(eachHeadH1, publishedState{state: "no", reason: "fail", ciCase: "target_fail"})
	appendAndSettle(func() error {
		header := citarget.Header{Repository: ciJobRepository, Commit: eachHeadH2, CheckRunID: 20}
		_, err := cireports.AppendSelection(t.Context(), rig.database.Pool, ciJobProject, header, eachHeadH3,
			[]citarget.SelectedTarget{{Label: targetLabel, Selected: false, Tags: []string{}}})
		return err
	})
	want(eachHeadH2, publishedState{state: "yes", reason: "", ciCase: "target_not_selected"})
	want(eachHeadH3, noResult)
	if reads := counted.reads.Load(); reads != 0 {
		t.Fatalf("the settler read the CI record %d times for a check a Bazel target proves", reads)
	}
}

// TestATargetResultIDNamesTheRepositoryLowerCased: ACME-1's check t1 names a Bazel target, and
// #70 is open at H1 in a repository stored as Acme/Widgets, where a pass of the target is stored.
// The results route and the settler name one derived result,
// ci-run:target:10:<document>:t1:acme/widgets:H1: the settler reads its subject's repository
// lower-cased, so an id in the stored spelling would name in check.state_changed a result no
// results read serves.
func TestATargetResultIDNamesTheRepositoryLowerCased(t *testing.T) {
	// Not parallel: pmdoc.CreateStagedForTest sets the process-wide permission to create staged elements.
	restore := pmdoc.CreateStagedForTest()
	defer restore()
	rig := newCheckStatesRig(t, checkStatesBlock("t1", `ci_target="`+targetLabel+`" negative_control="Fail the target."`, "CI's reports of the target prove the server."))
	writeHead(t, rig.database, "Acme/Widgets", 70, eachHeadH1, "open", rig.issue)
	if _, err := cireports.AppendTarget(t.Context(), rig.database.Pool, ciJobProject, targetReport(eachHeadH1, "tests", 10, "PASSED", "executed")); err != nil {
		t.Fatalf("store the target report: %v", err)
	}
	want := ciResultIDPrefix + "target:10:" + rig.verification + ":t1:acme/widgets:" + eachHeadH1
	served := checkOf(t, readResults(t, rig.handler, rig.issue), "t1")
	if served.CI == nil || served.CI.Result != want || !slices.ContainsFunc(served.Results, func(result displaymodel.CheckResult) bool { return result.ID == want }) {
		t.Fatalf("the results route serves ci=%+v and results %+v, want the derived result %s", served.CI, served.Results, want)
	}
	events := eventsOfCheck(settleOwed(t, rig), "t1", eachHeadH1)
	if len(events) != 1 {
		t.Fatalf("the settler published %v for t1 at H1, want one event", eventLines(events))
	}
	if results := events[0].Payload.Results; events[0].state() != "yes" || !slices.Equal(results, []string{want}) {
		t.Fatalf("the settler published t1 %s at H1 by results %v, want yes by %s alone", events[0].state(), results, want)
	}
}
