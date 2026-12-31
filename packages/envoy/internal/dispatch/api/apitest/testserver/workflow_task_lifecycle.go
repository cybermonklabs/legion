//go:build testhooks

package testserver

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire/report"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
)

func (f TaskSettlementFixture) ReportJoin(t *testing.T, attempt, checkout, head string) TourCaller {
	t.Helper()
	worker := f.Worker(t, "session-joiner")
	f.ReportFor(t, attempt, f.ConfirmAt(t, attempt, worker, checkout), worker,
		report.Facts{Summary: "Joined work", Verdict: "pass", Commit: head})
	return worker
}

func (f TaskSettlementFixture) ReportReview(t *testing.T, attempt, binding string, worker TourCaller, verdict string) report.Receipt {
	t.Helper()
	return f.ReportFor(t, attempt, binding, worker, report.Facts{
		Summary: "Review " + verdict, Verdict: verdict, Commit: apitest.TaskWorkflowHead, Body: "{}",
	})
}
