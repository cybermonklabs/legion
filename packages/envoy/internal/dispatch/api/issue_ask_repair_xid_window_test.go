//go:build !race

package api

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/xidwindowtest"
)

// If this test fails because it is brittle, delete it.
// If this test fails because it is brittle, delete it.
//
//nolint:paralleltest // the xid rig measures only in a test that runs alone in the process.
func TestXidWindowIssueAskRepairWithdrawal(t *testing.T) {
	tracer := xidwindowtest.NewXidTracer()
	f := newRepairFixtureOn(t, 20*time.Millisecond, tracer)
	spec, _ := xidSpec(1)
	issue := createInteractionIssue(t, f.handler, xidProject, "Closed by an older release", spec+"\n"+closeDecision)
	awaitIndexedAskBlock(t, f.handler, issue.PrimaryArtifactID, "close-decision", "Ship it?")
	asks := []string{
		requireBlockAsk(t, f.handler, issue.Key, issue.PrimaryArtifactID, "close-decision"),
		createSessionAsk(t, f.handler, issue.Key, "Which region?"),
	}
	awaitSettled(t, f.database, issue.PrimaryArtifactID)
	closer := repairActor("session-closer")
	closeWithoutWithdrawing(t, f, issue.Key, &closer, time.Now().Add(-time.Hour))
	awaitQuietDatabase(t, f.database, false)

	report := measureIssueAskRepair(t, f, tracer, func(repair IssueAskRepair) bool { return repair.Withdrawn == len(asks) })
	// Each withdrawn ask's event waits for its owner's lock after the batch's first write, and
	// store.WriteBatch.Send sends each lock wait's lift in a round trip of its own.
	lockWaits := len(asks) - 1
	xidwindowtest.AssertXidWindows(t, report, xidwindowtest.XidWindowOf(xidwindowtest.XidBatchedWindow.Statements+lockWaits,
		"the write phase's batch, in one more round trip for each lock wait after its first write, and its COMMIT"))
}

// If this test fails because it is brittle, delete it.
// If this test fails because it is brittle, delete it.
//
//nolint:paralleltest // the xid rig measures only in a test that runs alone in the process.
func TestXidWindowIssueAskRepairRestoration(t *testing.T) {
	tracer := xidwindowtest.NewXidTracer()
	f := newRepairFixtureOn(t, 20*time.Millisecond, tracer)
	spec, _ := xidSpec(1)
	issue := createInteractionIssue(t, f.handler, xidProject, "Reopened by an older release", spec+"\n"+closeDecision)
	awaitIndexedAskBlock(t, f.handler, issue.PrimaryArtifactID, "close-decision", "Ship it?")
	asks := []string{
		requireBlockAsk(t, f.handler, issue.Key, issue.PrimaryArtifactID, "close-decision"),
		createSessionAsk(t, f.handler, issue.Key, "Which region?"),
	}
	awaitSettled(t, f.database, issue.PrimaryArtifactID)
	if closed := dispatchRequest(t, f.handler, http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]string{"status": "done"}, "alice"); closed.Code != http.StatusOK {
		t.Fatalf("close: status=%d body=%s", closed.Code, closed.Body.String())
	}
	if err := f.documents.SettleIssueDocuments(context.Background(), issue.Key); err != nil {
		t.Fatalf("settle the closed issue's documents: %v", err)
	}
	reopenWithoutRestoring(t, f, issue.Key, "in_progress", repairActor("session-reopener"))
	awaitQuietDatabase(t, f.database, false)

	report := measureIssueAskRepair(t, f, tracer, func(repair IssueAskRepair) bool { return repair.Restored == len(asks) })
	// Each restored ask's block state and its event's owner are locked after the batch's first
	// write, and store.WriteBatch.Send sends each lock wait's lift in a round trip of its own.
	lockWaits := 2*len(asks) - 1
	xidwindowtest.AssertXidWindows(t, report, xidwindowtest.XidWindowOf(xidwindowtest.XidBatchedWindow.Statements+lockWaits,
		"the write phase's batch, in one more round trip for each lock wait after its first write, and its COMMIT"))
}

func measureIssueAskRepair(t *testing.T, f repairFixture, tracer *xidwindowtest.XidTracer, repaired func(IssueAskRepair) bool) *xidwindowtest.XidReport {
	t.Helper()
	var repair IssueAskRepair
	var err error
	report := tracer.Measure(t, f.database.Pool, func() {
		repair, err = RepairIssueAsks(xidwindowtest.MarkXid(context.Background()), f.deps, nil)
	})
	if err != nil || !repaired(repair) {
		t.Fatalf("XID RIG PROBLEM (not a finding about the code): the measured repair = %+v, %v", repair, err)
	}
	return report
}
