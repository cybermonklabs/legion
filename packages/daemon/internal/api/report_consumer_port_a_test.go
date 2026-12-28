package api

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// portAHandoffID names the handoff record each ported receipt carries.
const portAHandoffID = "7a1c3e5f-2b4d-4f60-8a9c-0e1f2a3b4c5d"

// portALaunch gives the worker's open run a report launch that the
// positional report consumer judges. A rig that started the run without
// a step record ID restarts it under one, as the workflow starts a run.
func portALaunch(t *testing.T, h *harness, worker liveClaim) record.ReportLaunch {
	t.Helper()
	generation := issueGeneration(t, h, worker.issue)
	records := record.NewStore()
	var run record.Run
	if err := store.Transact(t.Context(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		found, ok, err := records.RunOfClaim(ctx, tx, worker.issue, generation, worker.token)
		if err != nil || !ok {
			return fmt.Errorf("read the run of %s: found %t, %v", worker.token, ok, err)
		}
		if found.Kept.ID != "" {
			run = found
			return nil
		}
		if _, _, err := records.EndRun(ctx, tx, found.Ref, ""); err != nil {
			return err
		}
		started := time.Now().UTC().Truncate(time.Microsecond)
		run, err = records.StartRun(ctx, tx, found.Ref.Task(), found.Ref.Place().TaskPlace(), record.RunStart{
			Claim: worker.token, StartedAt: started, Entry: found.Entry,
			Record: func(ref record.StepRef) record.StepRecord {
				kept := found.Kept
				kept.ID = workflow.StepID(worker.issue, ref.Generation(), ref.Place(), ref.Starts())
				kept.Generation, kept.StartedAt = ref.Generation(), &started
				return kept
			},
		})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return giveLegacyHandoffLaunch(t, h, worker, run)
}

// portAReceipt is the accepted receipt of one report of the launch.
func portAReceipt(launch record.ReportLaunch, id string, req HandoffCompleteRequest) report.Receipt {
	return report.Receipt{ID: id, Issue: launch.Issue, Run: launch.Run, Launch: launch.Launch, Session: launch.Session,
		Status: report.Accepted, Facts: req.reportFacts(), HandoffID: portAHandoffID, HandoffVersion: 1}
}
