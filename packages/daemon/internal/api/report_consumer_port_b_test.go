package api

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// portBLaunch gives the worker's open run a report launch that the
// positional report consumer judges.
func portBLaunch(t *testing.T, h *harness, worker liveClaim) record.ReportLaunch {
	t.Helper()
	generation := issueGeneration(t, h, worker.issue)
	var run record.Run
	if err := store.Transact(t.Context(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		found, ok, err := record.NewStore().RunOfClaim(ctx, tx, worker.issue, generation, worker.token)
		if err != nil || !ok {
			return fmt.Errorf("read the run of %s: found %t, %v", worker.token, ok, err)
		}
		run = found
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return giveLegacyHandoffLaunch(t, h, worker, run)
}

// portBReceipt is the accepted receipt id of the launch, with the
// handoff record and version the report names.
func portBReceipt(launch record.ReportLaunch, id, handoff string, version int, req HandoffCompleteRequest) report.Receipt {
	return report.Receipt{ID: id, Issue: launch.Issue, Run: launch.Run, Launch: launch.Launch, Session: launch.Session,
		Status: report.Accepted, Facts: req.reportFacts(), HandoffID: handoff, HandoffVersion: version}
}

// portBReportTaken tells whether the intake keeps the receipt's event as processed.
func portBReportTaken(t *testing.T, h *harness, receipt string) bool {
	t.Helper()
	applied, err := intake.Applied(t.Context(), h.store.Pool(), "api", []string{reportEventID(receipt)})
	if err != nil {
		t.Fatalf("read whether report %s was taken: %v", receipt, err)
	}
	return applied[reportEventID(receipt)]
}

// portBWaitsForEvidence fails unless the consumer answered a retrying
// REPORT_EVIDENCE_UNAVAILABLE and decided nothing.
func portBWaitsForEvidence(t *testing.T, h *harness, receipt string, status, reason string, err error) {
	t.Helper()
	var problem *completionProblem
	if status != "" || reason != "" || !errors.As(err, &problem) || !problem.tryAgain || problem.refusal.Code != "REPORT_EVIDENCE_UNAVAILABLE" {
		t.Fatalf("the report GitHub failed the pull request read for = %q, %q, %v; want no decision and a retrying REPORT_EVIDENCE_UNAVAILABLE", status, reason, err)
	}
	if portBReportTaken(t, h, receipt) {
		t.Fatalf("the report %s GitHub failed the pull request read for was taken", receipt)
	}
}
